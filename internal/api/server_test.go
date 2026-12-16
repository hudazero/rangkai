package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

type fakeWaker struct {
	n           atomic.Int32
	paused      atomic.Value // string
	scorePaused atomic.Value // string
	pending     atomic.Bool
	retried     atomic.Int32
}

func (f *fakeWaker) Wake() { f.n.Add(1) }

func (f *fakeWaker) VisionState(int64, int64) (bool, bool) { return f.pending.Load(), false }

func (f *fakeWaker) VisionOff() bool { return false }

func (f *fakeWaker) RetryVision(ids ...int64) { f.retried.Add(int32(len(ids))) }

func (f *fakeWaker) Paused() string {
	s, _ := f.paused.Load().(string)
	return s
}

func (f *fakeWaker) ScorePaused() string {
	s, _ := f.scorePaused.Load().(string)
	return s
}

// fakeDedup mencatat proyek yang diminta dicek ulang duplikatnya.
type fakeDedup struct {
	mu       sync.Mutex
	projects []int64
}

func (f *fakeDedup) Recheck(_ context.Context, projectID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projects = append(f.projects, projectID)
	return nil
}

func (f *fakeDedup) Looks(context.Context, int64, []store.Clip) [][2]int64 { return nil }

func (f *fakeDedup) calls() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.projects)
}

type testEnv struct {
	h      http.Handler
	srv    *server // server di balik h
	st     *store.Store
	layout storage.Layout
	waker  *fakeWaker
	dedup  *fakeDedup
}

// newEnv membuat server uji. opts boleh mengubah Deps sebelum handler dibuat.
func newEnv(t *testing.T, maxUpload int64, opts ...func(*Deps)) *testEnv {
	t.Helper()
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(context.Background(), layout.DB())
	if err != nil {
		t.Fatalf("membuka store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	waker := &fakeWaker{}
	dedup := &fakeDedup{}
	deps := Deps{
		Store:          st,
		Tools:          media.Tools{Version: "ffmpeg version test"},
		Layout:         layout,
		Worker:         waker,
		Dedup:          dedup,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxUploadBytes: maxUpload,
		Static:         fstest.MapFS{"index.html": {Data: []byte("<!DOCTYPE html><p>ui</p>")}},
		// httptest.NewRequest memakai Host example.com.
		AllowedHosts: []string{"example.com"},
	}
	for _, o := range opts {
		o(&deps)
	}
	srv := newServer(deps)
	return &testEnv{h: srv.handler(), srv: srv, st: st, layout: layout, waker: waker, dedup: dedup}
}

func (e *testEnv) do(t *testing.T, method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) json(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return e.do(t, method, path, r, "application/json")
}

// upload mengirim file palsu ke segmen tertentu. files: nama → isi.
func (e *testEnv) upload(t *testing.T, projectID int64, segment string, files ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range files {
		fw, err := mw.CreateFormFile("files", f[0])
		if err != nil {
			t.Fatal(err)
		}
		fw.Write([]byte(f[1]))
	}
	mw.Close()
	return e.do(t, http.MethodPost, "/api/projects/"+itoa(projectID)+"/clips?segment="+segment, &buf, mw.FormDataContentType())
}

func (e *testEnv) createProject(t *testing.T) store.Project {
	t.Helper()
	rec := e.json(t, http.MethodPost, "/api/projects", `{"name":"Serum Glow","width":1080,"height":1920,"fps":30}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("buat proyek: status %d: %s", rec.Code, rec.Body)
	}
	var p store.Project
	decode(t, rec, &p)
	return p
}

// markReady mensimulasikan worker yang sudah menormalisasi semua klip.
func (e *testEnv) markReady(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for {
		c, ok, err := e.st.ClaimQueuedClip(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return
		}
		if _, err := e.st.FinishClip(ctx, c.ID, store.ClipMedia{DurationSec: 2, SrcWidth: 1080, SrcHeight: 1920, SrcFPS: 30, HasAudio: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.NewDecoder(rec.Body).Decode(v); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, ingin %d; body: %s", rec.Code, want, rec.Body)
	}
}

func TestHealth(t *testing.T) {
	e := newEnv(t, 1<<20)
	rec := e.do(t, http.MethodGet, "/api/health", nil, "")
	wantStatus(t, rec, http.StatusOK)
	var body map[string]any
	decode(t, rec, &body)
	if body["status"] != "ok" || body["ffmpeg"] != "ffmpeg version test" || body["queue_paused"] != "" {
		t.Fatalf("body tidak sesuai: %v", body)
	}
	if free, ok := body["disk_free_mb"].(float64); !ok || free <= 0 {
		t.Fatalf("disk_free_mb tidak ada: %v", body)
	}
	if _, ok := body["min_free_mb"].(float64); !ok {
		t.Fatalf("min_free_mb tidak ada: %v", body)
	}
	if body["assistant_enabled"] != false {
		t.Fatalf("assistant_enabled = %v, ingin false (LLM tidak diatur)", body["assistant_enabled"])
	}
}

// render_rev naik setiap kali output dirender ulang, supaya UI tahu file
// video lama di cache browser sudah basi.
func TestOutputRenderRev(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)
	p, _ := e.setupOutputs(t, "Rev")
	revOf := func(id int64) float64 {
		t.Helper()
		rec := e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
		wantStatus(t, rec, http.StatusOK)
		var v struct {
			Outputs []map[string]any `json:"outputs"`
		}
		decode(t, rec, &v)
		for _, o := range v.Outputs {
			if o["id"] == float64(id) {
				rev, ok := o["render_rev"].(float64)
				if !ok {
					t.Fatalf("render_rev tidak ada: %v", o)
				}
				return rev
			}
		}
		t.Fatalf("output %d tidak ada", id)
		return 0
	}
	o, ok, err := e.st.ClaimQueuedOutput(ctx)
	if err != nil || !ok {
		t.Fatalf("mengambil antrian: %v %v", ok, err)
	}
	if err := e.st.FailOutput(ctx, o.ID, o.Rev, "ffmpeg gagal"); err != nil {
		t.Fatal(err)
	}
	failedRev := revOf(o.ID)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", e.allBody(t, p.ID, false)), http.StatusAccepted)
	if after := revOf(o.ID); after <= failedRev {
		t.Fatalf("render_rev sesudah render ulang = %v, ingin > %v", after, failedRev)
	}
}

func TestHealthWrongMethod(t *testing.T) {
	e := newEnv(t, 1<<20)
	wantStatus(t, e.do(t, http.MethodPost, "/api/health", nil, ""), http.StatusMethodNotAllowed)
}

func TestStaticUI(t *testing.T) {
	e := newEnv(t, 1<<20)
	rec := e.do(t, http.MethodGet, "/", nil, "")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "<p>ui</p>") {
		t.Fatalf("index.html tidak dilayani: %s", rec.Body)
	}
}

func TestCreateProjectValidation(t *testing.T) {
	e := newEnv(t, 1<<20)
	bad := []string{
		`{"name":"","width":1080,"height":1920,"fps":30}`,
		`{"name":"   ","width":1080,"height":1920,"fps":30}`,
		`{"name":"` + strings.Repeat("a", 101) + `","width":1080,"height":1920,"fps":30}`,
		`{"name":"x","width":1081,"height":1920,"fps":30}`,
		`{"name":"x","width":100,"height":1920,"fps":30}`,
		`{"name":"x","width":1080,"height":1920,"fps":0}`,
		`{"name":"x","width":1080,"height":1920,"fps":30,"lain":1}`,
		`bukan json`,
	}
	for _, body := range bad {
		rec := e.json(t, http.MethodPost, "/api/projects", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %.40q: status %d, ingin 400", body, rec.Code)
		}
	}

	p := e.createProject(t)
	if p.ID == 0 || p.Name != "Serum Glow" || p.FPS != 30 || !p.TrimSilence {
		t.Fatalf("proyek tidak sesuai (trim_silence default harus true): %+v", p)
	}
	rec := e.json(t, http.MethodPost, "/api/projects", `{"name":"Tanpa pangkas","width":1080,"height":1920,"fps":30,"trim_silence":false}`)
	wantStatus(t, rec, http.StatusCreated)
	var noTrim store.Project
	decode(t, rec, &noTrim)
	if noTrim.TrimSilence {
		t.Fatalf("trim_silence:false diabaikan: %+v", noTrim)
	}

	// Proyek baru harus punya clips dan outputs berupa array kosong, bukan null,
	// karena UI langsung memanggil .filter() padanya.
	rec = e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusOK)
	if s := rec.Body.String(); !strings.Contains(s, `"clips":[]`) || !strings.Contains(s, `"outputs":[]`) {
		t.Fatalf("clips/outputs harus []: %s", s)
	}

	wantStatus(t, e.json(t, http.MethodGet, "/api/projects/999", ""), http.StatusNotFound)
	wantStatus(t, e.json(t, http.MethodGet, "/api/projects/abc", ""), http.StatusBadRequest)
}

func TestUploadRenderFlow(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)

	wantStatus(t, e.upload(t, p.ID, "intro", [2]string{"a.mp4", "x"}), http.StatusBadRequest)
	wantStatus(t, e.upload(t, p.ID, "hook"), http.StatusBadRequest) // tanpa file
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"kosong.mp4", ""}), http.StatusBadRequest)

	rec := e.upload(t, p.ID, "hook", [2]string{"hook satu.mp4", "aaa"}, [2]string{"../../hook2.mov", "bbbb"})
	wantStatus(t, rec, http.StatusCreated)
	var up struct{ Clips []store.Clip }
	decode(t, rec, &up)
	if len(up.Clips) != 2 || up.Clips[0].Label != "H1" || up.Clips[1].Label != "H2" {
		t.Fatalf("klip hook tidak sesuai: %+v", up.Clips)
	}
	if up.Clips[1].OriginalName != "hook2.mov" {
		t.Fatalf("nama file harus dibersihkan dari path: %q", up.Clips[1].OriginalName)
	}
	if up.Clips[0].Status != store.ClipQueued || up.Clips[0].SizeBytes != 3 {
		t.Fatalf("klip harus antri dengan ukuran benar: %+v", up.Clips[0])
	}
	if _, err := os.Stat(e.layout.Upload(p.ID, up.Clips[0].ID, up.Clips[0].OriginalName)); err != nil {
		t.Fatalf("file upload tidak tersimpan: %v", err)
	}
	if e.waker.n.Load() == 0 {
		t.Fatal("worker harus dibangunkan setelah upload")
	}

	// Satu segmen saja belum bisa dirender; klip juga belum siap.
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", ""), http.StatusConflict)
	e.markReady(t)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", ""), http.StatusConflict)

	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"body.mp4", "cc"}), http.StatusCreated)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", ""), http.StatusConflict) // body masih antri
	e.markReady(t)

	before := e.waker.n.Load()
	rec = e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", e.allBody(t, p.ID, false))
	wantStatus(t, rec, http.StatusAccepted)
	var res struct{ Total, Queued int }
	decode(t, rec, &res)
	if res.Total != 2 || res.Queued != 2 {
		t.Fatalf("render: %+v, ingin total 2 queued 2", res)
	}
	if e.waker.n.Load() == before {
		t.Fatal("worker harus dibangunkan setelah render")
	}

	// Render ulang tanpa perubahan tidak mengantrikan apa pun.
	rec = e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", e.allBody(t, p.ID, false))
	wantStatus(t, rec, http.StatusAccepted)
	decode(t, rec, &res)
	if res.Total != 2 || res.Queued != 0 {
		t.Fatalf("render ulang: %+v, ingin total 2 queued 0", res)
	}

	rec = e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusOK)
	var detail struct {
		Outputs []struct {
			ID       int64
			Label    string
			Status   string
			Filename string
		}
	}
	decode(t, rec, &detail)
	if len(detail.Outputs) != 2 || detail.Outputs[0].Label != "H1-B1" || detail.Outputs[0].Filename != "serum-glow_H1-B1.mp4" {
		t.Fatalf("output tidak sesuai: %+v", detail.Outputs)
	}

	// Output yang belum selesai belum bisa diunduh.
	wantStatus(t, e.json(t, http.MethodGet, "/api/outputs/"+itoa(detail.Outputs[0].ID)+"/file", ""), http.StatusConflict)
	wantStatus(t, e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID)+"/download.zip", ""), http.StatusConflict)

	// Menghapus H1 ikut menghapus output yang memakainya.
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(up.Clips[0].ID), ""), http.StatusNoContent)
	outputs, err := e.st.ListOutputs(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 1 || outputs[0].Label != "H2-B1" {
		t.Fatalf("setelah hapus H1: %+v", outputs)
	}
	if _, err := os.Stat(e.layout.Upload(p.ID, up.Clips[0].ID, up.Clips[0].OriginalName)); !os.IsNotExist(err) {
		t.Fatalf("file upload H1 harus terhapus, err = %v", err)
	}
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(up.Clips[0].ID), ""), http.StatusNotFound)

	outPath := e.layout.Output(p.ID, outputs[0].ID)
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outPath, []byte("mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.json(t, http.MethodDelete, "/api/outputs/"+itoa(outputs[0].ID), ""), http.StatusNoContent)
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("file output harus terhapus, err = %v", err)
	}
	rec = e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusOK)
	decode(t, rec, &detail)
	if len(detail.Outputs) != 0 {
		t.Fatalf("output harus hilang dari proyek: %+v", detail.Outputs)
	}
	wantStatus(t, e.json(t, http.MethodDelete, "/api/outputs/"+itoa(outputs[0].ID), ""), http.StatusNotFound)

	wantStatus(t, e.json(t, http.MethodDelete, "/api/projects/"+itoa(p.ID), ""), http.StatusNoContent)
	if _, err := os.Stat(e.layout.ProjectDir(p.ID)); !os.IsNotExist(err) {
		t.Fatalf("folder proyek harus terhapus, err = %v", err)
	}
}

func TestUploadTooLarge(t *testing.T) {
	e := newEnv(t, 4096)
	p := e.createProject(t)

	rec := e.upload(t, p.ID, "hook", [2]string{"besar.mp4", strings.Repeat("x", 10_000)})
	wantStatus(t, rec, http.StatusRequestEntityTooLarge)

	clips, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 0 {
		t.Fatalf("klip gagal upload harus dihapus: %+v", clips)
	}
}

func TestUploadDuplicateFile(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	other := e.createProject(t)

	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"asli.mp4", "isi-sama"}), http.StatusCreated)

	// File yang sama persis (nama berbeda, segmen berbeda) ditolak.
	rec := e.upload(t, p.ID, "body", [2]string{"salinan.mp4", "isi-sama"})
	wantStatus(t, rec, http.StatusConflict)
	var conflict struct {
		Error   string
		Skipped []skippedFile
	}
	decode(t, rec, &conflict)
	if !strings.Contains(conflict.Error, `"salinan.mp4"`) || !strings.Contains(conflict.Error, "H1 (asli.mp4)") ||
		len(conflict.Skipped) != 1 || conflict.Skipped[0].DuplicateOf == 0 {
		t.Fatalf("respons duplikat tidak sesuai: %+v", conflict)
	}

	// Campuran: file baru disimpan, duplikat dilewati dan dilaporkan.
	rec = e.upload(t, p.ID, "body", [2]string{"baru.mp4", "isi-baru"}, [2]string{"salinan2.mp4", "isi-sama"})
	wantStatus(t, rec, http.StatusCreated)
	var mixed struct {
		Clips   []store.Clip
		Skipped []skippedFile
	}
	decode(t, rec, &mixed)
	if len(mixed.Clips) != 1 || mixed.Clips[0].Label != "B1" || len(mixed.Skipped) != 1 || mixed.Skipped[0].Name != "salinan2.mp4" {
		t.Fatalf("upload campuran: %+v", mixed)
	}

	// Dua file dalam satu upload yang sama persis: yang kedua dilewati.
	rec = e.upload(t, p.ID, "cta", [2]string{"c.mp4", "isi-c"}, [2]string{"c-lagi.mp4", "isi-c"})
	wantStatus(t, rec, http.StatusCreated)
	decode(t, rec, &mixed)
	if len(mixed.Clips) != 1 || len(mixed.Skipped) != 1 || !strings.Contains(mixed.Skipped[0].Reason, "C1") {
		t.Fatalf("duplikat dalam satu upload: %+v", mixed)
	}

	rec = e.upload(t, p.ID, "cta", [2]string{"x.mp4", "isi-sama"}, [2]string{"y.mp4", "isi-baru"})
	wantStatus(t, rec, http.StatusConflict)
	decode(t, rec, &conflict)
	if !strings.Contains(conflict.Error, "Semua file (2)") || len(conflict.Skipped) != 2 {
		t.Fatalf("semua duplikat: %+v", conflict)
	}

	// Proyek lain boleh memakai file yang sama.
	wantStatus(t, e.upload(t, other.ID, "hook", [2]string{"asli.mp4", "isi-sama"}), http.StatusCreated)

	clips, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 3 {
		t.Fatalf("klip tersimpan = %d, ingin 3 (H1, B1, C1): %+v", len(clips), clips)
	}
	// File duplikat tidak boleh tertinggal di folder upload.
	entries, err := os.ReadDir(filepath.Join(e.layout.ProjectDir(p.ID), "uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("file di folder upload = %d, ingin 3", len(entries))
	}
}

func TestDuplicateBlocksRenderUntilResolved(t *testing.T) {
	e := newEnv(t, 1<<20)
	ctx := context.Background()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a"}, [2]string{"h1-export.mp4", "b"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "c"}), http.StatusCreated)
	e.markReady(t)
	clips, _ := e.st.ListClips(ctx, p.ID)
	h1, h2 := clips[0], clips[1]

	// Worker menemukan H2 adalah rekaman yang sama dengan H1.
	if err := e.st.SetDuplicates(ctx, p.ID, map[int64]int64{h2.ID: h1.ID}); err != nil {
		t.Fatal(err)
	}
	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", "")
	wantStatus(t, rec, http.StatusConflict)
	if body := rec.Body.String(); !strings.Contains(body, "Klip H2 mirip dengan H1") {
		t.Fatalf("pesan duplikat tidak sesuai: %s", body)
	}

	rec = e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	if body := rec.Body.String(); !strings.Contains(body, `"duplicate_of":`+itoa(h1.ID)) || !strings.Contains(body, `"queue_paused":""`) {
		t.Fatalf("detail proyek harus memuat duplicate_of dan queue_paused: %s", body)
	}

	wantStatus(t, e.json(t, http.MethodPost, "/api/clips/9999/not-duplicate", ""), http.StatusNotFound)
	rec = e.json(t, http.MethodPost, "/api/clips/"+itoa(h2.ID)+"/not-duplicate", "")
	wantStatus(t, rec, http.StatusOK)
	var c store.Clip
	decode(t, rec, &c)
	if c.DuplicateOf != nil || !c.DuplicateIgnored {
		t.Fatalf("klip setelah ditandai bukan duplikat: %+v", c)
	}
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", e.allBody(t, p.ID, false)), http.StatusAccepted)

	// Menghapus klip memicu pengecekan ulang duplikat proyeknya.
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(h1.ID), ""), http.StatusNoContent)
	if calls := e.dedup.calls(); !slices.Equal(calls, []int64{p.ID}) {
		t.Fatalf("Recheck dipanggil untuk %v, ingin [%d]", calls, p.ID)
	}
}

func TestUploadRejectedWhenDiskLow(t *testing.T) {
	e := newEnv(t, 1<<20, func(d *Deps) { d.MinFreeBytes = 1 << 62 })
	p := e.createProject(t)
	rec := e.upload(t, p.ID, "hook", [2]string{"a.mp4", "isi"})
	wantStatus(t, rec, http.StatusInsufficientStorage)
	if !strings.Contains(rec.Body.String(), "Ruang disk server tidak cukup") {
		t.Fatalf("pesan disk penuh: %s", rec.Body)
	}
	if clips, _ := e.st.ListClips(context.Background(), p.ID); len(clips) != 0 {
		t.Fatalf("tidak boleh ada klip dibuat: %+v", clips)
	}

	// Antrian yang dijeda dilaporkan di detail proyek.
	e.waker.paused.Store("Antrian dijeda: disk hampir penuh")
	rec = e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	if !strings.Contains(rec.Body.String(), `"queue_paused":"Antrian dijeda: disk hampir penuh"`) {
		t.Fatalf("queue_paused tidak dilaporkan: %s", rec.Body)
	}
}

func TestSubtitlesNeedSTT(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b"}), http.StatusCreated)
	e.markReady(t)
	clips, _ := e.st.ListClips(context.Background(), p.ID)

	render := "/api/projects/" + itoa(p.ID) + "/render"
	rec := e.json(t, http.MethodPost, render, `{"subtitles":true}`)
	wantStatus(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "RANGKAI_STT_MODEL") {
		t.Errorf("pesan harus menyebut RANGKAI_STT_MODEL: %s", rec.Body)
	}
	wantStatus(t, e.json(t, http.MethodPost, render, `{"subtitle":true}`), http.StatusBadRequest) // field salah ketik
	wantStatus(t, e.json(t, http.MethodPost, "/api/clips/"+itoa(clips[0].ID)+"/transcript/retry", ""), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodPost, render, e.allBody(t, p.ID, false)), http.StatusAccepted)

	rec = e.json(t, http.MethodGet, "/api/health", "")
	if body := rec.Body.String(); !strings.Contains(body, `"stt_enabled":false`) || !strings.Contains(body, `"llm_enabled":false`) {
		t.Errorf("health harus memuat stt_enabled dan llm_enabled: %s", body)
	}
}

func TestTranscriptEndpoints(t *testing.T) {
	e := newEnv(t, 1<<20, func(d *Deps) { d.STTEnabled = true })
	ctx := context.Background()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b"}), http.StatusCreated)
	e.markReady(t) // klip siap sebelum STT aktif: transkrip "none"
	clips, _ := e.st.ListClips(ctx, p.ID)
	h1, b1 := clips[0], clips[1]
	render := "/api/projects/" + itoa(p.ID) + "/render"
	transcript := func(c store.Clip) string { return "/api/clips/" + itoa(c.ID) + "/transcript" }

	// Render bersubtitle mengantrikan transkrip yang belum ada.
	rec := e.json(t, http.MethodPost, render, e.allBody(t, p.ID, true))
	wantStatus(t, rec, http.StatusAccepted)
	outs, _ := e.st.ListOutputs(ctx, p.ID)
	if len(outs) != 1 || !outs[0].Subtitles {
		t.Fatalf("output harus bersubtitle: %+v", outs)
	}
	if c, _ := e.st.GetClip(ctx, h1.ID); c.TranscriptStatus != store.TranscriptQueued {
		t.Fatalf("transkrip H1 %q, ingin queued", c.TranscriptStatus)
	}
	if body := e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "").Body.String(); !strings.Contains(body, `"stt_enabled":true`) {
		t.Errorf("detail proyek harus memuat stt_enabled: %s", body)
	}

	// Transkrip yang belum selesai belum bisa diedit atau diulang.
	wantStatus(t, e.json(t, http.MethodPut, transcript(h1), `{"segments":[{"text":"x"}]}`), http.StatusConflict)
	wantStatus(t, e.json(t, http.MethodPost, transcript(h1)+"/retry", ""), http.StatusConflict)

	// Worker: H1 berhasil, B1 gagal.
	for range 2 {
		c, ok, err := e.st.ClaimTranscript(ctx)
		if err != nil || !ok {
			t.Fatalf("claim transkrip: ok %v err %v", ok, err)
		}
		if c.ID == h1.ID {
			segs := []subtitle.Segment{{Start: 0, End: 1, Text: "Halo semua"}, {Start: 1, End: 2, Text: "Coba ini"}}
			if _, err := e.st.FinishTranscript(ctx, c.ID, "id", segs); err != nil {
				t.Fatal(err)
			}
		} else if err := e.st.FailTranscript(ctx, c.ID, "server STT sibuk"); err != nil {
			t.Fatal(err)
		}
	}
	rec = e.json(t, http.MethodPost, render, e.allBody(t, p.ID, true))
	wantStatus(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "Transkrip klip B1 gagal") {
		t.Errorf("pesan transkrip gagal: %s", rec.Body)
	}
	wantStatus(t, e.json(t, http.MethodPost, render, e.allBody(t, p.ID, false)), http.StatusAccepted) // tanpa subtitle tetap bisa

	// Edit transkrip.
	wantStatus(t, e.json(t, http.MethodPut, transcript(h1), `{"segments":[{"text":"satu baris"}]}`), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodPut, transcript(h1), `{"segments":[{"text":"`+strings.Repeat("a", maxSegmentChars+1)+`"},{"text":""}]}`), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodPut, "/api/clips/9999/transcript", `{"segments":[]}`), http.StatusNotFound)
	before := e.waker.n.Load()
	rec = e.json(t, http.MethodPut, transcript(h1), `{"segments":[{"text":"  Halo   semuanya "},{"text":""}]}`)
	wantStatus(t, rec, http.StatusOK)
	var c store.Clip
	decode(t, rec, &c)
	if !c.TranscriptEdited || len(c.TranscriptSegments) != 1 || c.TranscriptSegments[0].Text != "Halo semuanya" {
		t.Fatalf("hasil edit: %+v", c)
	}
	if e.waker.n.Load() == before {
		t.Error("worker harus dibangunkan setelah edit")
	}

	// Ulangi transkrip yang gagal.
	wantStatus(t, e.json(t, http.MethodPost, "/api/clips/9999/transcript/retry", ""), http.StatusNotFound)
	rec = e.json(t, http.MethodPost, transcript(b1)+"/retry", "")
	wantStatus(t, rec, http.StatusOK)
	decode(t, rec, &c)
	if c.TranscriptStatus != store.TranscriptQueued || c.TranscriptError != "" {
		t.Fatalf("setelah diulang: %+v", c)
	}

	// Menghapus klip ikut menghapus file turunannya.
	derived := []string{e.layout.SubtitledClip(p.ID, h1.ID, "abc123"), e.layout.TranscriptAudio(p.ID, h1.ID)}
	for _, f := range derived {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keep := e.layout.SubtitledClip(p.ID, b1.ID, "abc123")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(h1.ID), ""), http.StatusNoContent)
	for _, f := range derived {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s harus terhapus, err = %v", filepath.Base(f), err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("file klip lain ikut terhapus: %v", err)
	}
}

func TestRenderSubset(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}), http.StatusCreated)
	e.markReady(t)
	keys := comboKeys(e.view(t, p.ID).AICombos)
	if len(keys) != 2 {
		t.Fatalf("ingin 2 kombinasi, dapat %v", keys)
	}
	countOutputs := func() int {
		t.Helper()
		outs, err := e.st.ListOutputs(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(outs)
	}

	// Validasi combo_keys: tidak ada output yang dibuat.
	path := "/api/projects/" + itoa(p.ID) + "/render"
	wantError(t, e.renderBody(t, p.ID, `{"combo_keys":[]}`, http.StatusBadRequest).Result(), "Pilih minimal satu kombinasi.")
	many := make([]string, maxComboKeys+1)
	for i := range many {
		many[i] = keys[0]
	}
	b, _ := json.Marshal(map[string]any{"combo_keys": many})
	wantError(t, e.renderBody(t, p.ID, string(b), http.StatusBadRequest).Result(),
		"Terlalu banyak kombinasi dipilih (maksimal 5000).")
	rec := e.renderBody(t, p.ID, `{"combo_keys":["`+keys[0]+`","999-998-0"]}`, http.StatusConflict)
	if strings.Contains(rec.Body.String(), "999-998-0") {
		t.Fatalf("pesan tidak boleh memuat key kiriman: %s", rec.Body)
	}
	wantError(t, rec.Result(),
		"Sebagian kombinasi yang dipilih sudah tidak berlaku karena klip berubah. Muat ulang daftar lalu pilih lagi.")
	if n := countOutputs(); n != 0 {
		t.Fatalf("permintaan yang ditolak membuat %d output", n)
	}
	wantStatus(t, e.json(t, http.MethodPost, path, `{"combo_keys":["`+keys[0]+`"],"lain":1}`), http.StatusBadRequest)

	// Subset pertama: hanya kombinasi terpilih (duplikat diabaikan).
	res := e.renderKeys(t, p.ID, keys[0], keys[0])
	if res != (renderFull{Total: 1, Combos: 2, Queued: 1}) {
		t.Fatalf("render subset: %+v", res)
	}
	outs, err := e.st.ListOutputs(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(outs) != 1 || outs[0].ComboKey != keys[0] {
		t.Fatalf("output setelah render subset: %+v", outs)
	}
	first := e.finishNextOutput(t)
	e.setPicks(t, p.ID, `{"output_ids":[`+itoa(first.ID)+`],"pick":"keep"}`, http.StatusOK)
	before, err := e.st.GetOutput(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Subset kedua tidak menyentuh output pertama.
	if res := e.renderKeys(t, p.ID, keys[1]); res.Total != 1 || res.Queued != 1 || res.Removed != 0 {
		t.Fatalf("render subset kedua: %+v", res)
	}
	after, err := e.st.GetOutput(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != store.OutputDone || after.UpdatedAt != before.UpdatedAt || after.Pick != store.PickKeep || after.Rev != before.Rev {
		t.Fatalf("output pertama berubah: sebelum %+v, sesudah %+v", before, after)
	}

	// combo_keys absen atau null ditolak, tidak pernah berarti semua.
	for _, body := range []string{"", `{}`, `{"combo_keys":null}`, `{"subtitles":false}`} {
		wantError(t, e.renderBody(t, p.ID, body, http.StatusBadRequest).Result(), "Pilih minimal satu kombinasi.")
	}
	if n := countOutputs(); n != 2 {
		t.Fatalf("ingin 2 output, dapat %d", n)
	}
}

func TestRenderKeepsStaleKept(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withScoring)
	p, outs := e.setupOutputs(t, "Serum Glow")
	done := []store.Output{e.finishNextOutput(t), e.finishNextOutput(t)}
	kept, gone := done[0], done[1]
	e.setPicks(t, p.ID, `{"output_ids":[`+itoa(kept.ID)+`],"pick":"keep"}`, http.StatusOK)
	if len(outs) != 2 {
		t.Fatalf("setup: %+v", outs)
	}

	// Tambah CTA: kombinasi lama (H+B) tidak berlaku lagi.
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "Serum Glow cta"}), http.StatusCreated)
	e.markReady(t)
	v := e.view(t, p.ID)
	for _, o := range v.Outputs {
		if !o.Stale || o.AI != nil {
			t.Fatalf("sebelum render, output %s harus usang tanpa ai: %+v", o.Label, o)
		}
	}

	var res renderFull
	decode(t, e.renderBody(t, p.ID, e.allBody(t, p.ID, false), http.StatusAccepted), &res)
	if res.Total != 2 || res.Combos != 2 || res.Queued != 2 || res.Removed != 1 || res.KeptStale != 1 {
		t.Fatalf("render: %+v, ingin total 2, queued 2, removed 1, kept_stale 1", res)
	}
	if _, err := os.Stat(e.layout.Output(p.ID, kept.ID)); err != nil {
		t.Fatalf("file output yang disimpan ikut terhapus: %v", err)
	}
	if _, err := os.Stat(e.layout.Output(p.ID, gone.ID)); !os.IsNotExist(err) {
		t.Fatalf("file output usang harus terhapus: %v", err)
	}
	if _, err := e.st.GetOutput(ctx, gone.ID); err == nil {
		t.Fatal("output usang yang tidak disimpan harus terhapus")
	}

	v = e.view(t, p.ID)
	if len(v.Outputs) != 3 {
		t.Fatalf("ingin 3 output (1 usang + 2 baru), dapat %+v", v.Outputs)
	}
	for _, o := range v.Outputs {
		isKept := o.ID == kept.ID
		if o.Stale != isKept || (o.AI == nil) != isKept {
			t.Fatalf("output %s: stale %v, ai %+v", o.Label, o.Stale, o.AI)
		}
		if isKept && (o.Pick != store.PickKeep || o.Status != store.OutputDone) {
			t.Fatalf("output yang disimpan berubah: %+v", o)
		}
	}

	// Render lagi: output usang yang disimpan tetap dipertahankan.
	decode(t, e.renderBody(t, p.ID, e.allBody(t, p.ID, false), http.StatusAccepted), &res)
	if res.Removed != 0 || res.KeptStale != 1 || res.Queued != 0 {
		t.Fatalf("render ulang: %+v", res)
	}
}

func TestClipCard(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "aaa"}), http.StatusCreated)
	e.markReady(t)
	clips, err := e.st.ListClips(ctx, p.ID)
	if err != nil || len(clips) != 1 {
		t.Fatalf("klip: %v %v", clips, err)
	}
	c := clips[0]
	path := "/api/clips/" + itoa(c.ID) + "/card"

	wantStatus(t, e.json(t, http.MethodGet, "/api/clips/abc/card", ""), http.StatusBadRequest)
	rec := e.json(t, http.MethodGet, "/api/clips/99999/card", "")
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Klip tidak ditemukan.")
	rec = e.json(t, http.MethodGet, path, "")
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Kartu visual klip ini belum tersedia.")

	// File ada tetapi has_card belum diset: tetap 404.
	card := e.layout.ClipCard(p.ID, c.ID)
	data := []byte("\xff\xd8\xff kartu palsu")
	if err := os.WriteFile(card, data, 0o644); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.json(t, http.MethodGet, path, ""), http.StatusNotFound)

	if saved, err := e.st.SaveVisual(ctx, c.ID, store.ClipVisual{Version: 1, HasCard: true}); err != nil || !saved {
		t.Fatalf("SaveVisual: saved=%v err=%v", saved, err)
	}
	rec = e.json(t, http.MethodGet, path, "")
	wantStatus(t, rec, http.StatusOK)
	h := rec.Result().Header
	if h.Get("Content-Type") != "image/jpeg" || h.Get("Cache-Control") != "no-cache" ||
		h.Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatalf("kartu: header %v, isi %q", h, rec.Body.Bytes())
	}
	if lm := h.Get("Last-Modified"); lm != "" {
		rec = e.doWithHeaders(t, http.MethodGet, path, "", map[string]string{"If-Modified-Since": lm})
		wantStatus(t, rec, http.StatusNotModified)
	}

	// has_card tetapi file hilang: 404 yang sama.
	if err := os.Remove(card); err != nil {
		t.Fatal(err)
	}
	rec = e.json(t, http.MethodGet, path, "")
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Kartu visual klip ini belum tersedia.")

	// Menghapus klip ikut menghapus kartunya.
	if err := os.WriteFile(card, data, 0o644); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(c.ID), ""), http.StatusNoContent)
	if _, err := os.Stat(card); !os.IsNotExist(err) {
		t.Fatalf("kartu klip harus ikut terhapus: %v", err)
	}
}

// cancelReader meniru klien yang memutus upload: setelah data habis, ctx
// request dibatalkan (seperti dilakukan net/http) lalu Read mengembalikan error.
type cancelReader struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (c *cancelReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err == io.EOF {
		c.cancel()
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// Upload yang terputus di tengah jalan tidak meninggalkan klip berstatus
// uploading walau ctx request sudah batal.
func TestUploadClientDisconnect(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("files", "putus.mp4")
	if err != nil {
		t.Fatal(err)
	}
	fw.Write([]byte(strings.Repeat("x", 5000)))
	// Tanpa mw.Close(): body berhenti di tengah file.

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/clips?segment=hook",
		&cancelReader{r: &buf, cancel: cancel})
	req.Header.Set("Content-Type", mw.FormDataContentType())
	e.h.ServeHTTP(httptest.NewRecorder(), req)

	clips, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 0 {
		t.Fatalf("klip upload terputus harus dihapus: %+v", clips)
	}
}

type fakeRanker struct{ calls atomic.Int32 }

func (f *fakeRanker) RankDrafts(_ context.Context, input string) ([]ai.DraftGrade, error) {
	f.calls.Add(1)
	var stories []struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal([]byte(input), &stories); err != nil {
		return nil, err
	}
	grades := make([]ai.DraftGrade, len(stories))
	for i, s := range stories {
		grades[i] = ai.DraftGrade{Index: s.ID, Reason: "Pesan utuh.", Aspects: map[string]*int{}}
		for _, k := range []string{"hook", "cerita", "visual", "retensi", "pesan", "sinkron", "cta", "potongan"} {
			n := 70
			grades[i].Aspects[k] = &n
		}
	}
	return grades, nil
}

func TestDraftRankReuse(t *testing.T) {
	ranker := &fakeRanker{}
	e := newEnv(t, 1<<20, func(d *Deps) {
		d.LLMEnabled, d.ScoreVersion, d.DraftRanker = true, "v|uji", ranker
	})
	ctx := context.Background()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h.mp4", "isi h"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b.mp4", "isi b"}), http.StatusCreated)
	e.markReady(t)
	clips, err := e.st.ListClips(ctx, p.ID)
	if err != nil || len(clips) != 2 {
		t.Fatalf("ListClips = %d, %v", len(clips), err)
	}
	if _, err := e.st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	d := store.Draft{Name: "Uji"}
	for range clips {
		c, ok, err := e.st.ClaimTranscript(ctx)
		if err != nil || !ok {
			t.Fatalf("ClaimTranscript = %v, %v", ok, err)
		}
		if _, err := e.st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0.2, End: 1.5, Text: "kalimat " + c.Label}}); err != nil {
			t.Fatal(err)
		}
		d.Segments = append(d.Segments, store.DraftSegment{DraftCut: store.DraftCut{ClipID: c.ID, MediaRevision: c.MediaRevision, OutFrame: 60, Volume: 1}})
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/projects/" + itoa(p.ID) + "/drafts"
	rec := e.json(t, http.MethodPost, base, string(raw))
	wantStatus(t, rec, http.StatusCreated)
	decode(t, rec, &d)
	body := `{"drafts":[{"draft_id":` + itoa(d.ID) + `,"revision":` + itoa(d.Revision) + `}]}`

	e.waker.pending.Store(true)
	wantStatus(t, e.json(t, http.MethodPost, base+"/rank", body), http.StatusConflict)
	if n := ranker.calls.Load(); n != 0 {
		t.Fatalf("panggilan AI = %d saat analisis visual belum selesai", n)
	}
	e.waker.pending.Store(false)
	for range 2 {
		wantStatus(t, e.json(t, http.MethodPost, base+"/rank", body), http.StatusOK)
	}
	rec = e.json(t, http.MethodGet, base+"/rank", "")
	wantStatus(t, rec, http.StatusOK)
	var saved draftRankResult
	decode(t, rec, &saved)
	if len(saved.Ranks) != 1 || saved.Ranks[0].ID != d.ID || saved.Ranks[0].Score == nil {
		t.Fatalf("ranking tersimpan = %+v", saved.Ranks)
	}
	if n := ranker.calls.Load(); n != 1 {
		t.Fatalf("panggilan AI = %d, ingin 1", n)
	}
	wantStatus(t, e.json(t, http.MethodPost, base+"/analyze", ""), http.StatusOK)
	if n := e.waker.retried.Load(); int(n) != len(clips) {
		t.Fatalf("klip dicoba ulang = %d, ingin %d", n, len(clips))
	}
}

func TestProjectSimilarClips(t *testing.T) {
	e := newEnv(t, 1<<20, func(d *Deps) { d.STTEnabled = true })
	ctx := context.Background()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a"}, [2]string{"h2.mp4", "b"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "c"}), http.StatusCreated)
	e.markReady(t)
	rec := e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	if body := rec.Body.String(); !strings.Contains(body, `"similar":[]`) {
		t.Fatalf("proyek tanpa klip mirip harus memuat daftar kosong: %s", body)
	}

	if _, err := e.st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{
		"H1": "banyak orang salah pilih serum sampai kulitnya iritasi dan kering",
		"H2": "banyak orang salah pilih serum sampai kulit iritasi dan kering",
		"B1": "serum ini ringan dipakai setiap pagi sebelum tabir surya",
	}
	for {
		c, ok, err := e.st.ClaimTranscript(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if _, err := e.st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0.2, End: 1.8, Text: texts[c.Label]}}); err != nil {
			t.Fatal(err)
		}
	}
	clips, err := e.st.ListClips(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Similar []score.Likeness `json:"similar"`
	}
	decode(t, e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), ""), &detail)
	if want := []score.Likeness{{A: clips[0].ID, B: clips[1].ID, Basis: score.LikeSpeech}}; !slices.Equal(detail.Similar, want) {
		t.Fatalf("klip mirip = %+v, ingin %+v", detail.Similar, want)
	}
}

type fakeMatrixComposer struct {
	*fakeRanker
	calls    atomic.Int32
	genCalls atomic.Int32
}

func (f *fakeMatrixComposer) GenerateScriptBrief(_ context.Context, in ai.BriefGenInput) (ai.GeneratedBrief, error) {
	f.genCalls.Add(1)
	return ai.GeneratedBrief{
		Title:    in.Product + " Brief",
		Product:  in.Product,
		Audience: in.Audience,
		Tone:     in.Tone,
		Notes:    "Rekam dengan pencahayaan terang.",
		Hooks: []ai.GeneratedTake{
			{Script: "Coba " + in.Product + " sekarang!", Visual: "Pegang produk di dekat kamera", DurationSec: 4},
			{Script: "Masih sering bingung pilih teh herbal?", Visual: "Close up seduhan teh", DurationSec: 5},
		},
		Bodies: []ai.GeneratedTake{
			{Script: "", Visual: "Tuang air hangat ke gelas dan perlihatkan kemasan", DurationSec: 6},
		},
		CTAs: []ai.GeneratedTake{
			{Script: "Cek keranjang kuning sebelum kehabisan.", Visual: "Tunjuk pojok kiri bawah sambil tersenyum", DurationSec: 4},
		},
	}, nil
}

func (f *fakeMatrixComposer) ComposeMatrix(_ context.Context, input string) (ai.MatrixResult, error) {
	f.calls.Add(1)
	var req struct {
		Klip []struct {
			Label          string `json:"label"`
			TimelineVisual []struct {
				Fase string `json:"fase"`
			} `json:"timeline_visual"`
		} `json:"klip"`
		Kombinasi []struct {
			ID       int      `json:"id"`
			Code     string   `json:"kode"`
			Segments []string `json:"segmen"`
		} `json:"kombinasi"`
	}
	if err := json.Unmarshal([]byte(input), &req); err != nil {
		return ai.MatrixResult{}, err
	}
	res := ai.MatrixResult{
		Brief: ai.MatrixBrief{
			Title:       "Brief Seri Caladeva",
			Summary:     "18 variasi lolos formula konsisten merek Caladeva; B1 disisihkan.",
			MainProduct: "Caladeva Herbal Tea",
			TopPattern:  "H1/H2 -> B2/B3 -> C1..C3",
			VisualNote:  "Klip tanpa suara dilengkapi teks layar & naskah ber-timestamp.",
			MainCaption: "Seduh Caladeva Herbal Tea tiap hari.",
			Formulas: []ai.MatrixFormula{{
				Name:          "Formula Utama Caladeva",
				Pattern:       "H* -> B2/B3 -> C*",
				Reason:        "Semua segmen menampilkan atau membahas Caladeva.",
				ScriptConcept: "Buka hook -> demo -> ajak coba.",
			}},
			Rejections: []ai.MatrixRejection{{
				Target: "B1",
				Kind:   "klip",
				Reason: "Menampilkan merek berbeda dari seri Caladeva.",
			}},
			ClipScripts: []ai.MatrixSegmentScript{
				{Label: "B2", OnScreenText: "Seduh hangat Caladeva", VoiceScript: "Cukup seduh satu kantong di air hangat.", Position: "bottom", Style: "headline"},
				{Label: "C1", OnScreenText: "Coba Caladeva sekarang", VoiceScript: "Cek keranjang sekarang juga.", Position: "bottom", Style: "cta"},
			},
		},
	}
	for _, cb := range req.Kombinasi {
		if slices.Contains(cb.Segments, "B1") {
			continue
		}
		res.Items = append(res.Items, ai.MatrixItemPlan{
			Index:       cb.ID,
			Formula:     "Formula Utama Caladeva",
			Score:       90 - (cb.ID % 20),
			Recommended: len(res.Items) < 5,
			Title:       "Versi " + cb.Code,
			Reason:      "Alur visual konsisten dan fokus pada produk Caladeva.",
			Transitions: []string{"fade", "cut"},
			Caption:     "Cek Caladeva di keranjang.",
			SegmentScripts: []ai.MatrixSegmentScript{
				{Label: cb.Segments[0], OnScreenText: "", VoiceScript: "Hook pembuka alami."},
				{Label: cb.Segments[1], OnScreenText: "Seduh Caladeva hangat", VoiceScript: "Seduh hangat sebelum beraktivitas.", Position: "bottom", Style: "headline"},
				{Label: cb.Segments[2], OnScreenText: "Cek keranjang!", VoiceScript: "Klik keranjang sekarang.", Position: "bottom", Style: "cta"},
			},
		})
	}
	return res, nil
}

func TestComposeMatrixAndBatchRender(t *testing.T) {
	composer := &fakeMatrixComposer{fakeRanker: &fakeRanker{}}
	e := newEnv(t, 1<<20, func(d *Deps) {
		d.STTEnabled, d.LLMEnabled, d.ScoreVersion, d.DraftRanker = true, true, "v|uji", composer
	})
	ctx := context.Background()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "h1"}, [2]string{"h2.mp4", "h2"}, [2]string{"h3.mp4", "h3"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}, [2]string{"b2.mp4", "b2"}, [2]string{"b3.mp4", "b3"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "c1"}, [2]string{"c2.mp4", "c2"}, [2]string{"c3.mp4", "c3"}), http.StatusCreated)
	e.markReady(t)

	clips, err := e.st.ListClips(ctx, p.ID)
	if err != nil || len(clips) != 9 {
		t.Fatalf("ListClips = %d, %v", len(clips), err)
	}
	if _, err := e.st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	times := []float64{0.2, 0.4, 0.6, 0.8, 1.0, 1.2, 1.4, 1.6, 1.8}
	samples := make([]ai.VisualSample, 9)
	for i := range samples {
		samples[i] = ai.VisualSample{Frame: i + 1, Status: "terlihat"}
	}
	for {
		c, ok, err := e.st.ClaimTranscript(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		var segs []subtitle.Segment
		lang := ""
		if c.Label == "H1" {
			lang = "id"
			segs = []subtitle.Segment{{Start: 0.1, End: 1.5, Text: "Coba teh ini"}}
		}
		if _, err := e.st.FinishTranscript(ctx, c.ID, lang, segs); err != nil {
			t.Fatal(err)
		}
		product, kw := "Caladeva Herbal Tea", "Caladeva"
		if c.Label == "B1" {
			product, kw = "MerekLain Herbal", "MerekLain"
		}
		vraw, _ := json.Marshal(score.ClipVision{
			Visual: ai.Visual{
				Product:  product,
				Keywords: []string{kw},
				Start:    "Produk dipegang jelas",
				Action:   "Menyeduh produk perlahan",
				End:      "Produk di tengah frame",
				Times:    times,
				Samples:  samples,
				Creative: &ai.Creative{Hook: 4, Appeal: 4, Composition: 4, Retention: 4, Reason: "Jelas dan fokus produk."},
			},
		})
		if err := e.st.SaveVision(ctx, c.ID, c.MediaRevision, ai.VisionVersion("v|uji"), string(vraw), []byte("jpg")); err != nil {
			t.Fatal(err)
		}
	}

	base := "/api/projects/" + itoa(p.ID) + "/drafts"
	rec := e.json(t, http.MethodPost, base+"/compose", `{"instruction":"Utamakan visual produk"}`)
	wantStatus(t, rec, http.StatusOK)
	var out struct {
		Drafts      []store.Draft  `json:"drafts"`
		MatrixBrief ai.MatrixBrief `json:"matrix_brief"`
	}
	decode(t, rec, &out)
	if len(out.Drafts) != 18 {
		t.Fatalf("jumlah draf matriks = %d, ingin 18", len(out.Drafts))
	}
	if out.MatrixBrief.ComboCount != 18 || out.MatrixBrief.TotalPossible != 27 || out.MatrixBrief.ExcludedCount != 9 || out.MatrixBrief.Mode != "ai" || composer.calls.Load() != 1 {
		t.Fatalf("matrix_brief = %+v, calls = %d", out.MatrixBrief, composer.calls.Load())
	}
	if len(out.MatrixBrief.Formulas) != 1 || len(out.MatrixBrief.Rejections) != 1 || len(out.MatrixBrief.Scripts) != 18 {
		t.Fatalf("formulas=%d rejections=%d scripts=%d", len(out.MatrixBrief.Formulas), len(out.MatrixBrief.Rejections), len(out.MatrixBrief.Scripts))
	}
	if len(out.Drafts[0].Segments) < 3 || len(out.Drafts[0].Segments[1].Layers) == 0 {
		t.Fatalf("segmen visual tanpa narasi seharusnya mendapat layer teks: %+v", out.Drafts[0].Segments)
	}

	var detail struct {
		Drafts        []store.Draft        `json:"drafts"`
		MatrixBrief   *ai.MatrixBrief      `json:"matrix_brief"`
		ClipTimelines map[int64]clipTimeline `json:"clip_timelines"`
	}
	decode(t, e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), ""), &detail)
	if len(detail.Drafts) != 18 || len(detail.Drafts[0].Segments) != 3 || detail.MatrixBrief == nil || detail.MatrixBrief.ComboCount != 18 {
		t.Fatalf("GET project tidak memuat matriks tersaring: drafts=%d brief=%+v", len(detail.Drafts), detail.MatrixBrief)
	}
	if len(detail.ClipTimelines) != 9 {
		t.Fatalf("clip_timelines = %d, ingin 9", len(detail.ClipTimelines))
	}
	hasPhases := false
	for _, tl := range detail.ClipTimelines {
		if len(tl.VisualPhases) == 3 {
			hasPhases = true
			break
		}
	}
	if !hasPhases {
		t.Fatalf("timeline_visual 3 fase tidak terisi pada clip_timelines")
	}

	var refs []store.DraftRef
	for _, d := range detail.Drafts {
		if d.Recommended {
			refs = append(refs, store.DraftRef{ID: d.ID, Revision: d.Revision})
		}
	}
	if len(refs) == 0 {
		t.Fatal("minimal harus ada satu draf rekomendasi")
	}
	batchBody, _ := json.Marshal(map[string]any{"drafts": refs, "subtitles": true})
	rec = e.json(t, http.MethodPost, base+"/render-batch", string(batchBody))
	wantStatus(t, rec, http.StatusOK)
	var rendered struct {
		Queued int `json:"queued"`
	}
	decode(t, rec, &rendered)
	if rendered.Queued != len(refs) {
		t.Fatalf("render-batch queued = %d, ingin %d", rendered.Queued, len(refs))
	}
}

func TestBriefsAndProjectIntegration(t *testing.T) {
	composer := &fakeMatrixComposer{fakeRanker: &fakeRanker{}}
	e := newEnv(t, 1<<20, func(d *Deps) {
		d.LLMEnabled, d.ScoreVersion, d.DraftRanker = true, "v|uji", composer
	})

	rec := e.json(t, http.MethodPost, "/api/briefs/generate",
		`{"product":"DetoGreen Tea","audience":"Ibu muda","tone":"Ramah","hook_count":2,"body_count":1,"cta_count":1,"save":true}`)
	wantStatus(t, rec, http.StatusCreated)
	var genOut struct {
		Brief store.ScriptBrief `json:"brief"`
	}
	decode(t, rec, &genOut)
	if genOut.Brief.ID == 0 || composer.genCalls.Load() != 1 || len(genOut.Brief.Takes.Hooks) != 2 {
		t.Fatalf("generate brief = %+v, calls = %d", genOut.Brief, composer.genCalls.Load())
	}

	rec = e.json(t, http.MethodGet, "/api/briefs", "")
	wantStatus(t, rec, http.StatusOK)
	var listOut struct {
		Briefs     []store.ScriptBrief `json:"briefs"`
		LLMEnabled bool                `json:"llm_enabled"`
	}
	decode(t, rec, &listOut)
	if len(listOut.Briefs) != 1 || !listOut.LLMEnabled {
		t.Fatalf("list briefs = %+v", listOut)
	}

	rec = e.json(t, http.MethodPut, "/api/briefs/"+itoa(genOut.Brief.ID),
		`{"title":"DetoGreen Edit","product":"DetoGreen Tea","audience":"Pekerja","tone":"Ringkas","notes":"Pakai gelas kaca","takes":{"hooks":[{"script":"Perut terasa berat?","visual":"Pegang perut","duration_sec":5}],"bodies":[],"ctas":[{"script":"Klik keranjang sekarang.","visual":"Angkat kaleng","duration_sec":4}]}}`)
	wantStatus(t, rec, http.StatusOK)
	decode(t, rec, &genOut)
	if genOut.Brief.Title != "DetoGreen Edit" || genOut.Brief.Takes.Hooks[0].Label != "H1" {
		t.Fatalf("update brief = %+v", genOut.Brief)
	}

	rec = e.json(t, http.MethodPost, "/api/projects",
		`{"name":"Proyek Brief","width":1080,"height":1920,"fps":30,"brief_id":`+itoa(genOut.Brief.ID)+`}`)
	wantStatus(t, rec, http.StatusCreated)
	var proj store.Project
	decode(t, rec, &proj)
	if proj.BriefID == nil || *proj.BriefID != genOut.Brief.ID {
		t.Fatalf("create project dengan brief_id = %+v", proj)
	}

	var detail struct {
		Project     store.Project      `json:"project"`
		ScriptBrief *store.ScriptBrief `json:"script_brief"`
	}
	decode(t, e.json(t, http.MethodGet, "/api/projects/"+itoa(proj.ID), ""), &detail)
	if detail.ScriptBrief == nil || detail.ScriptBrief.Title != "DetoGreen Edit" {
		t.Fatalf("GET project script_brief = %+v", detail.ScriptBrief)
	}

	rec = e.json(t, http.MethodPut, "/api/projects/"+itoa(proj.ID)+"/brief", `{"brief_id":null}`)
	wantStatus(t, rec, http.StatusOK)
	var unlinkOut struct {
		Project     store.Project      `json:"project"`
		ScriptBrief *store.ScriptBrief `json:"script_brief"`
	}
	decode(t, rec, &unlinkOut)
	if unlinkOut.Project.BriefID != nil || unlinkOut.ScriptBrief != nil {
		t.Fatalf("unlink brief = %+v", unlinkOut)
	}

	rec = e.json(t, http.MethodPut, "/api/projects/"+itoa(proj.ID)+"/brief", `{"brief_id":`+itoa(genOut.Brief.ID)+`}`)
	wantStatus(t, rec, http.StatusOK)

	wantStatus(t, e.json(t, http.MethodPost, "/api/projects", `{"name":"Invalid","width":1080,"height":1920,"fps":30,"brief_id":99999}`), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodDelete, "/api/briefs/"+itoa(genOut.Brief.ID), ""), http.StatusNoContent)
	wantStatus(t, e.json(t, http.MethodGet, "/api/briefs/"+itoa(genOut.Brief.ID), ""), http.StatusNotFound)
}

type fakeSmallModelComposer struct {
	*fakeRanker
}

func (f *fakeSmallModelComposer) ComposeMatrix(_ context.Context, _ string) (ai.MatrixResult, error) {
	return ai.MatrixResult{
		Brief: ai.MatrixBrief{
			Title:       "Dari Seduhan ke DetoGreen",
			Summary:     "Formula valid H1/H2 -> B2 -> C1/C2/C3; B1, B3, dan H3 disisihkan.",
			MainProduct: "DetoGreen",
			MainCaption: "Seduh hangat DetoGreen setiap hari.",
			Formulas: []ai.MatrixFormula{{
				Name:    "Formula 1",
				Pattern: "H1/H2 -> B2 -> C1/C2/C3",
				Hooks:   []string{"H1", "H2"},
				Bodies:  []string{"B2"},
				CTAs:    []string{"C1", "C2", "C3"},
				Reason:  "Alur visual dan produk hijau konsisten.",
			}},
			Rejections: []ai.MatrixRejection{
				{Target: "B1", Kind: "klip", Reason: "Menampilkan Caladeya Herbal Tea berbeda merek."},
				{Target: "B3", Kind: "klip", Reason: "Menampilkan Caladeva Herbal Tea berbeda merek."},
				{Target: "H3", Kind: "klip", Reason: "Pria memegang perut tanpa produk teh."},
			},
			ClipScripts: []ai.MatrixSegmentScript{
				{Label: "H1", OnScreenText: "Teh keemasan hangat", VoiceScript: "Nikmati teh hangat setiap pagi.", Position: "bottom", Style: "headline"},
				{Label: "H2", OnScreenText: "Aduk teh herbal", VoiceScript: "Mulai dari secangkir teh hangat.", Position: "bottom", Style: "headline"},
				{Label: "B2", OnScreenText: "Nikmati selagi hangat", VoiceScript: "Minum bersama kotak Detox Green.", Position: "bottom", Style: "headline"},
				{Label: "C1", OnScreenText: "Cek DetoGreen", VoiceScript: "Pilih kaleng DetoGreen favoritmu.", Position: "bottom", Style: "cta"},
				{Label: "C2", OnScreenText: "Angkat cangkir", VoiceScript: "Nikmati DetoGreen sekarang.", Position: "top", Style: "badge"},
				{Label: "C3", OnScreenText: "Stok DetoGreen", VoiceScript: "Klik keranjang untuk DetoGreen.", Position: "bottom", Style: "cta"},
			},
		},
		Items: []ai.MatrixItemPlan{
			{Index: 1, Formula: "Formula 1", Score: 85, Recommended: true, Title: "Salah Indeks 1", Caption: "Coba DetoGreen."},
			{Index: 2, Formula: "Formula 1", Score: 82, Recommended: false, Title: "Salah Indeks 2", Caption: "Coba DetoGreen."},
		},
	}, nil
}

func TestComposeMatrixDeterministicFilterAndOCRFuzzyMatch(t *testing.T) {
	composer := &fakeSmallModelComposer{fakeRanker: &fakeRanker{}}
	e := newEnv(t, 1<<20, func(d *Deps) {
		d.STTEnabled, d.LLMEnabled, d.ScoreVersion, d.DraftRanker = true, true, "v|cx/gpt-6-luna", composer
	})
	ctx := context.Background()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "h1"}, [2]string{"h2.mp4", "h2"}, [2]string{"h3.mp4", "h3"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}, [2]string{"b2.mp4", "b2"}, [2]string{"b3.mp4", "b3"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "c1"}, [2]string{"c2.mp4", "c2"}, [2]string{"c3.mp4", "c3"}), http.StatusCreated)
	e.markReady(t)

	if _, err := e.st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	times := []float64{0.2, 0.4, 0.6, 0.8, 1.0, 1.2, 1.4, 1.6, 1.8}
	samples := make([]ai.VisualSample, 9)
	for i := range samples {
		samples[i] = ai.VisualSample{Frame: i + 1, Status: "terlihat"}
	}
	meta := map[string][2]string{
		"H1": {"Teh Kuning", "Teh Kuning"},
		"H2": {"Seduhan Teh", "Teh Herbal"},
		"H3": {"", ""},
		"B1": {"Caladeya Herbal Tea", "Caladeya Herbal Tea"},
		"B2": {"Detox Green", "Detox Green"},
		"B3": {"Caladeva Herbal Tea", "Caladeva Herbal Tea"},
		"C1": {"DetoGreen", "DetoGreen"},
		"C2": {"DetoGreen", "DetoGreen"},
		"C3": {"DetoGreen", "DetoGreen"},
	}
	for {
		c, ok, err := e.st.ClaimTranscript(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		var segs []subtitle.Segment
		lang := ""
		if c.Label == "C2" {
			lang = "id"
			segs = []subtitle.Segment{{Start: 0.1, End: 1.5, Text: "Pilih DetoGreen"}}
		}
		if _, err := e.st.FinishTranscript(ctx, c.ID, lang, segs); err != nil {
			t.Fatal(err)
		}
		m := meta[c.Label]
		var kws []string
		if m[1] != "" {
			kws = []string{m[1]}
		}
		vraw, _ := json.Marshal(score.ClipVision{
			Visual: ai.Visual{
				Product:  m[0],
				Keywords: kws,
				Start:    "Awal adegan jelas",
				Action:   "Aksi produk terlihat",
				End:      "Akhir adegan jelas",
				Times:    times,
				Samples:  samples,
				Creative: &ai.Creative{Hook: 4, Appeal: 4, Composition: 4, Retention: 4, Reason: "Visual jelas."},
			},
		})
		if err := e.st.SaveVision(ctx, c.ID, c.MediaRevision, ai.VisionVersion("v|cx/gpt-6-luna"), string(vraw), []byte("jpg")); err != nil {
			t.Fatal(err)
		}
	}

	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/drafts/compose", `{"instruction":""}`)
	wantStatus(t, rec, http.StatusOK)
	var out struct {
		Drafts      []store.Draft  `json:"drafts"`
		MatrixBrief ai.MatrixBrief `json:"matrix_brief"`
	}
	decode(t, rec, &out)
	if len(out.Drafts) != 6 || out.MatrixBrief.ComboCount != 6 || out.MatrixBrief.ExcludedCount != 21 {
		t.Fatalf("drafts=%d brief=%+v, ingin 6 lolos / 21 disisihkan", len(out.Drafts), out.MatrixBrief)
	}
	clips, err := e.st.ListClips(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	labelByID := make(map[int64]string, len(clips))
	for _, c := range clips {
		labelByID[c.ID] = c.Label
	}
	for _, d := range out.Drafts {
		for _, seg := range d.Segments {
			lbl := labelByID[seg.ClipID]
			if lbl == "B1" || lbl == "B3" || lbl == "H3" {
				t.Fatalf("klip ditolak %s bocor ke kombinasi %s", lbl, d.ComboKey)
			}
		}
		if labelByID[d.Segments[1].ClipID] != "B2" || len(d.Segments[1].Layers) == 0 {
			t.Fatalf("kombinasi %s tidak memakai B2 dengan layer teks naskah_klip: %+v", d.ComboKey, d.Segments[1])
		}
	}
}

func makePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 120, G: 190, B: 140, A: 200})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadMultipartFile(t *testing.T, h http.Handler, url, field, name string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	pw, err := mw.CreateFormFile(field, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProjectBrandingAndWatermarkEndpoints(t *testing.T) {
	e := newEnv(t, 10<<20)
	p := e.createProject(t)
	base := "/api/projects/" + itoa(p.ID)

	wantStatus(t, e.json(t, http.MethodPut, base+"/branding", `{"watermark_kind":"text","watermark_text":"@a","watermark_opacity":5}`), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodPut, base+"/branding", `{"watermark_kind":"logo","watermark_pos":"top-right","watermark_opacity":75}`), http.StatusBadRequest)

	rec := e.json(t, http.MethodPut, base+"/branding", `{
		"watermark_kind": "text",
		"watermark_text": " @detogreen.id{tag} ",
		"watermark_pos": "bottom-left",
		"watermark_opacity": 80,
		"brand_name": "@detogreen",
		"brand_product": "DetoGreen Teh",
		"brand_hashtags": "DetoGreen, #herbal #detogreen"
	}`)
	wantStatus(t, rec, http.StatusOK)
	var bOut struct {
		Project      store.Project `json:"project"`
		WatermarkKey string        `json:"watermark_key"`
	}
	decode(t, rec, &bOut)
	if bOut.Project.WatermarkKind != "text" || bOut.Project.WatermarkText != "@detogreen.id tag" ||
		bOut.Project.WatermarkPos != "bottom-left" || bOut.Project.WatermarkOpacity != 80 ||
		bOut.Project.BrandHashtags != "#DetoGreen #herbal" || len(bOut.WatermarkKey) != 8 {
		t.Fatalf("branding update = %+v, key=%q", bOut.Project, bOut.WatermarkKey)
	}

	var detail struct {
		Project      store.Project `json:"project"`
		WatermarkKey string        `json:"watermark_key"`
	}
	decode(t, e.json(t, http.MethodGet, base, ""), &detail)
	if detail.WatermarkKey != bOut.WatermarkKey || detail.Project.BrandProduct != "DetoGreen Teh" {
		t.Fatalf("GET project branding = %+v key=%q", detail.Project, detail.WatermarkKey)
	}

	wantStatus(t, uploadMultipartFile(t, e.h, base+"/watermark/logo", "file", "bad.txt", []byte("bukan gambar")), http.StatusBadRequest)
	wantStatus(t, uploadMultipartFile(t, e.h, base+"/watermark/logo", "file", "tiny.png", makePNGBytes(t, 8, 8)), http.StatusBadRequest)

	rec = uploadMultipartFile(t, e.h, base+"/watermark/logo", "file", "big.png", makePNGBytes(t, 600, 300))
	wantStatus(t, rec, http.StatusOK)
	decode(t, rec, &bOut)
	if bOut.Project.WatermarkKind != "logo" || bOut.Project.WatermarkLogoRev != 1 || bOut.WatermarkKey == "" {
		t.Fatalf("upload logo = %+v key=%q", bOut.Project, bOut.WatermarkKey)
	}

	getLogo := httptest.NewRequest(http.MethodGet, base+"/watermark/logo", nil)
	logoRec := httptest.NewRecorder()
	e.h.ServeHTTP(logoRec, getLogo)
	wantStatus(t, logoRec, http.StatusOK)
	if ct := logoRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type logo = %q, ingin image/png", ct)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(logoRec.Body.Bytes()))
	if err != nil || cfg.Width != 512 || cfg.Height != 256 {
		t.Fatalf("ukuran logo normalisasi = %+v, err = %v", cfg, err)
	}

	delRec := e.json(t, http.MethodDelete, base+"/watermark/logo", "")
	wantStatus(t, delRec, http.StatusOK)
	decode(t, delRec, &bOut)
	if bOut.Project.WatermarkKind != "none" || bOut.Project.WatermarkLogoRev != 0 || bOut.WatermarkKey != "" {
		t.Fatalf("delete logo = %+v key=%q", bOut.Project, bOut.WatermarkKey)
	}

	logoRec2 := httptest.NewRecorder()
	e.h.ServeHTTP(logoRec2, httptest.NewRequest(http.MethodGet, base+"/watermark/logo", nil))
	wantStatus(t, logoRec2, http.StatusNotFound)
}
