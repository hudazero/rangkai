package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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

	rec = e.doWithHeaders(t, http.MethodDelete, "/api/outputs/"+itoa(outs[0].ID), "",
		map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	wantStatus(t, rec, http.StatusForbidden)
	if _, err := e.st.GetOutput(context.Background(), outs[0].ID); err != nil {
		t.Fatalf("output harus tetap ada setelah DELETE lintas situs: %v", err)
	}
}

func TestCrossOriginRenderSubset(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)
	p, outs := e.setupOutputs(t, "Serum Glow")
	// CTA baru membuat kedua output lama usang: render yang lolos akan
	// menghapusnya dan membuat output baru.
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "Serum Glow cta"}), http.StatusCreated)
	e.markReady(t)
	keys := comboKeys(e.view(t, p.ID).AICombos)
	if len(keys) != 2 {
		t.Fatalf("ingin 2 kombinasi, dapat %v", keys)
	}
	path := "/api/projects/" + itoa(p.ID) + "/render"
	body := `{"combo_keys":["` + keys[0] + `"]}`
	outputIDs := func() []int64 {
		t.Helper()
		list, err := e.st.ListOutputs(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, len(list))
		for i, o := range list {
			ids[i] = o.ID
		}
		return ids
	}

	wakes := e.waker.n.Load()
	for _, h := range []map[string]string{
		{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		{"Content-Type": "text/plain;charset=UTF-8", "Origin": "https://evil.example"},
	} {
		wantStatus(t, e.doWithHeaders(t, http.MethodPost, path, body, h), http.StatusForbidden)
	}
	if got := outputIDs(); len(got) != 2 || got[0] != outs[0].ID || got[1] != outs[1].ID {
		t.Fatalf("render lintas situs mengubah output: %v", got)
	}
	if e.waker.n.Load() != wakes {
		t.Fatal("request yang ditolak tidak boleh membangunkan worker")
	}

	// Dari origin yang sama, render yang sama lolos.
	rec := e.doWithHeaders(t, http.MethodPost, path, body,
		map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"})
	wantStatus(t, rec, http.StatusAccepted)
	if got := outputIDs(); len(got) != 1 {
		t.Fatalf("setelah render sah ingin 1 output, dapat %v", got)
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

func TestCrossOriginArrange(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withScoring)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}), http.StatusCreated)
	e.markReady(t)
	path := "/api/projects/" + itoa(p.ID) + "/arrange"

	wakes := e.waker.n.Load()
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		{"Content-Type": "text/plain;charset=UTF-8", "Origin": "https://evil.example"},
	} {
		wantStatus(t, e.doWithHeaders(t, http.MethodPost, path, "", h), http.StatusForbidden)
	}
	if got, err := e.st.GetProject(ctx, p.ID); err != nil || got.ArrangedAt != nil {
		t.Fatalf("susun lintas situs mengubah proyek: %+v, err %v", got, err)
	}
	if e.waker.n.Load() != wakes {
		t.Fatal("request yang ditolak tidak boleh membangunkan worker")
	}

	wantStatus(t, e.doWithHeaders(t, http.MethodPost, path, "", map[string]string{"Sec-Fetch-Site": "same-origin"}),
		http.StatusOK)
	if got, err := e.st.GetProject(ctx, p.ID); err != nil || got.ArrangedAt == nil {
		t.Fatalf("susun dari origin yang sama tidak tersimpan: %+v, err %v", got, err)
	}
}

// DNS rebinding: request dengan Host domain lain (yang diarahkan ke alamat
// server) ditolak walau Origin-nya sama dengan Host.
func TestHostCheck(t *testing.T) {
	e := newEnv(t, 1<<20)
	do := func(method, host, origin string) int {
		t.Helper()
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader(`{"name":"X","width":1080,"height":1920,"fps":30}`)
		}
		req := httptest.NewRequest(method, "/api/projects", body)
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, host := range []string{"evil.example:8080", "evil.example", "localhost.evil.example", "", "example.com.evil"} {
		if code := do(http.MethodGet, host, ""); code != http.StatusForbidden {
			t.Errorf("GET Host %q = %d, ingin 403", host, code)
		}
		if code := do(http.MethodPost, host, "http://"+host); code != http.StatusForbidden {
			t.Errorf("POST Host %q = %d, ingin 403", host, code)
		}
	}
	for _, host := range []string{"127.0.0.1:8080", "localhost:8080", "LOCALHOST", "app.localhost:8080",
		"[::1]:8080", "192.168.1.5:8080", "example.com", "Example.COM:443", "example.com."} {
		if code := do(http.MethodGet, host, ""); code != http.StatusOK {
			t.Errorf("GET Host %q = %d, ingin 200", host, code)
		}
	}
	if code := do(http.MethodPost, "localhost:8080", "http://localhost:8080"); code != http.StatusCreated {
		t.Errorf("POST se-origin di localhost = %d, ingin 201", code)
	}
}

func TestHostAllowed(t *testing.T) {
	allowed := []string{"rangkai.example.com", ".dokploy.host"}
	for host, want := range map[string]bool{
		"rangkai.example.com":      true,
		"rangkai.example.com:8080": true,
		"x.rangkai.example.com":    false,
		"dokploy.host":             true,
		"app.dokploy.host:443":     true,
		"evildokploy.host":         false,
		"10.0.0.2":                 true,
		"[fe80::1]:80":             true,
		"localhost":                true,
		"a.localhost":              true,
		"localhost.evil":           false,
		"":                         false,
	} {
		if got := hostAllowed(host, allowed); got != want {
			t.Errorf("hostAllowed(%q) = %v, ingin %v", host, got, want)
		}
	}

	// "*" mematikan pemeriksaan.
	e := newEnv(t, 1<<20, func(d *Deps) { d.AllowedHosts = []string{"*"} })
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Host = "apa.saja:8080"
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("dengan *: %d, ingin 200", rec.Code)
	}
}

// Rute asisten yang mengubah data ikut dilindungi CrossOriginProtection:
// form lintas situs (text/plain) tidak bisa mengirim pesan atau menyetujui
// usulan atas nama pengguna.
func TestAgentCrossOrigin(t *testing.T) {
	fake := &scriptAI{}
	e := newEnv(t, 1<<20, withAgent(t, fake))
	p := e.createProject(t)
	e.agentClip(t, p.ID, store.SegmentHook)
	cross := map[string]string{
		"Content-Type":   "text/plain;charset=UTF-8",
		"Sec-Fetch-Site": "cross-site",
		"Origin":         "https://evil.example",
	}

	rec := e.doWithHeaders(t, http.MethodPost, agentPath(p.ID, "messages"), `{"teks":"hapus semua"}`, cross)
	wantStatus(t, rec, http.StatusForbidden)
	wantError(t, rec.Result(), "Permintaan lintas situs ditolak.")
	if st := e.agentState(t, p.ID); len(st.Giliran) != 0 {
		t.Fatalf("pesan lintas situs membuat giliran: %+v", st.Giliran)
	}

	run, eff := e.pendingProposal(t, fake, p.ID)
	for _, path := range []string{
		agentPath(p.ID, "effects/"+itoa(eff.ID)+"/answer"),
		agentPath(p.ID, "runs/"+itoa(run.ID)+"/cancel"),
		agentPath(p.ID, "conversations"),
	} {
		rec := e.doWithHeaders(t, http.MethodPost, path, `{"keputusan":"jalankan"}`, cross)
		wantStatus(t, rec, http.StatusForbidden)
	}
	if s := e.effectStatus(t, eff); s != store.EffectDiusulkan {
		t.Fatalf("usulan berubah oleh permintaan lintas situs: %s", s)
	}
	if r, err := e.st.GetRun(context.Background(), run.ID); err != nil || r.Status != store.RunMenunggu {
		t.Fatalf("giliran berubah oleh permintaan lintas situs: %+v, %v", r, err)
	}
}

// Stream SSE dan state asisten melewati pemeriksaan Host (DNS rebinding).
func TestAgentHostCheck(t *testing.T) {
	e := newEnv(t, 1<<20, withAgent(t, &scriptAI{}))
	p := e.createProject(t)
	for _, path := range []string{agentPath(p.ID, "stream"), agentPath(p.ID, "state")} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "evil.example:8080"
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET %s dengan Host asing = %d, ingin 403", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
			t.Errorf("GET %s dengan Host asing sempat membuka stream", path)
		}
	}
}

func TestDraftMediaGuard(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h.mp4", "isi"}), http.StatusCreated)
	e.markReady(t)
	clips, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil || len(clips) != 1 {
		t.Fatalf("ListClips = %d, %v", len(clips), err)
	}
	c := clips[0]
	if err := os.WriteFile(e.layout.Clip(p.ID, c.ID), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := "/api/projects/" + itoa(p.ID) + "/clips/" + itoa(c.ID) + "/media?rev="
	for _, site := range []string{"cross-site", "same-site"} {
		rec := e.doWithHeaders(t, http.MethodGet, path+itoa(c.MediaRevision), "", map[string]string{"Sec-Fetch-Site": site})
		wantStatus(t, rec, http.StatusForbidden)
	}
	same := map[string]string{"Sec-Fetch-Site": "same-origin"}
	rec := e.doWithHeaders(t, http.MethodGet, path+itoa(c.MediaRevision), "", same)
	wantStatus(t, rec, http.StatusOK)
	if rec.Body.String() != "video" {
		t.Fatalf("isi media = %q", rec.Body)
	}
	wantStatus(t, e.doWithHeaders(t, http.MethodGet, path+"x", "", same), http.StatusBadRequest)
	wantStatus(t, e.doWithHeaders(t, http.MethodGet, path+itoa(c.MediaRevision+1), "", same), http.StatusConflict)
}
