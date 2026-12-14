package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"rangkai/internal/store"
)

// syncBuffer adalah bytes.Buffer yang aman dipakai bersamaan oleh logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// doWithHeaders mengirim request dengan header tambahan (mis. Sec-Fetch-Site).
func (e *testEnv) doWithHeaders(t *testing.T, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestCrossOriginProtection(t *testing.T) {
	var logBuf syncBuffer
	e := newEnv(t, 1<<20, func(d *Deps) {
		d.Log = slog.New(slog.NewTextHandler(&logBuf, nil))
	})
	p, outs := e.setupOutputs(t, "Serum Glow")
	picksPath := "/api/projects/" + itoa(p.ID) + "/picks"
	body := `{"output_ids":[` + itoa(outs[0].ID) + `],"pick":"drop"}`

	pickOf := func() string {
		t.Helper()
		o, err := e.st.GetOutput(context.Background(), outs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		return o.Pick
	}

	// POST "sederhana" lintas situs (text/plain, tanpa preflight) ditolak
	// dan pilihan tidak berubah.
	denied := []map[string]string{
		{"Content-Type": "text/plain;charset=UTF-8", "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		{"Content-Type": "text/plain;charset=UTF-8", "Sec-Fetch-Site": "cross-site"},
		{"Content-Type": "text/plain;charset=UTF-8", "Sec-Fetch-Site": "same-site"},
		// Browser lama tanpa Sec-Fetch-Site: Origin dibandingkan dengan Host.
		{"Content-Type": "text/plain;charset=UTF-8", "Origin": "https://evil.example"},
	}
	for _, h := range denied {
		rec := e.doWithHeaders(t, http.MethodPost, picksPath, body, h)
		wantStatus(t, rec, http.StatusForbidden)
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type 403 = %q, ingin application/json", ct)
		}
		wantError(t, rec.Result(), "Permintaan lintas situs ditolak.")
		if got := pickOf(); got != store.PickNone {
			t.Fatalf("pilihan berubah lewat request lintas situs %v: %q", h, got)
		}
	}
	// Penolakan tetap tercatat di log request.
	logs := logBuf.String()
	if !strings.Contains(logs, "path="+picksPath) || !strings.Contains(logs, "status=403") {
		t.Fatalf("request yang ditolak harus tercatat di log, log:\n%s", logs)
	}

	// Same-origin dari UI tetap lolos.
	rec := e.doWithHeaders(t, http.MethodPost, picksPath, body,
		map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin", "Origin": "http://example.com"})
	wantStatus(t, rec, http.StatusOK)
	wantUpdated(t, rec.Result(), 1)

	// Origin sama dengan Host (browser lama tanpa Sec-Fetch-Site) tetap lolos.
	rec = e.doWithHeaders(t, http.MethodPost, picksPath, `{"output_ids":[`+itoa(outs[0].ID)+`],"pick":"keep"}`,
		map[string]string{"Content-Type": "application/json", "Origin": "http://example.com"})
	wantStatus(t, rec, http.StatusOK)
	wantUpdated(t, rec.Result(), 1)

	// Tanpa header browser (curl, skrip) tetap lolos.
	rec = e.doWithHeaders(t, http.MethodPost, picksPath, `{"output_ids":[`+itoa(outs[0].ID)+`],"pick":"none"}`, nil)
	wantStatus(t, rec, http.StatusOK)
	wantUpdated(t, rec.Result(), 1)

	// GET lintas situs tetap lolos.
	rec = e.doWithHeaders(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "",
		map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	wantStatus(t, rec, http.StatusOK)

	// DELETE lintas situs ditolak: proyek tetap ada dan worker tidak dibangunkan.
	wakes := e.waker.n.Load()
	rec = e.doWithHeaders(t, http.MethodDelete, "/api/projects/"+itoa(p.ID), "",
		map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	wantStatus(t, rec, http.StatusForbidden)
	if _, err := e.st.GetProject(context.Background(), p.ID); err != nil {
		t.Fatalf("proyek harus tetap ada setelah DELETE lintas situs: %v", err)
	}
	if e.waker.n.Load() != wakes {
		t.Fatal("request yang ditolak tidak boleh membangunkan worker")
	}
}

func TestDeleteWakesWorker(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	rec := e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "aaa"}, [2]string{"h2.mp4", "bbb"})
	wantStatus(t, rec, http.StatusCreated)
	var up struct{ Clips []store.Clip }
	decode(t, rec, &up)

	// Gagal (ID salah atau tidak ada) tidak membangunkan worker.
	before := e.waker.n.Load()
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/abc", ""), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/999999", ""), http.StatusNotFound)
	wantStatus(t, e.json(t, http.MethodDelete, "/api/projects/999999", ""), http.StatusNotFound)
	if e.waker.n.Load() != before {
		t.Fatal("hapus yang gagal tidak boleh membangunkan worker")
	}

	// Hapus klip yang berhasil membangunkan worker agar antrian AI dipindai ulang.
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(up.Clips[0].ID), ""), http.StatusNoContent)
	if e.waker.n.Load() == before {
		t.Fatal("worker harus dibangunkan setelah klip dihapus")
	}
	before = e.waker.n.Load()
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(up.Clips[0].ID), ""), http.StatusNotFound)
	if e.waker.n.Load() != before {
		t.Fatal("hapus klip yang sudah tidak ada tidak boleh membangunkan worker")
	}

	// Hapus proyek yang berhasil juga membangunkan worker.
	wantStatus(t, e.json(t, http.MethodDelete, "/api/projects/"+itoa(p.ID), ""), http.StatusNoContent)
	if e.waker.n.Load() == before {
		t.Fatal("worker harus dibangunkan setelah proyek dihapus")
	}
	before = e.waker.n.Load()
	wantStatus(t, e.json(t, http.MethodDelete, "/api/projects/"+itoa(p.ID), ""), http.StatusNotFound)
	if e.waker.n.Load() != before {
		t.Fatal("hapus proyek yang sudah tidak ada tidak boleh membangunkan worker")
	}
}
