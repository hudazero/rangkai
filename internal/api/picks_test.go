package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"rangkai/internal/store"
)

// setupOutputs membuat proyek berisi Hook H1, H2 dan Body B1, lalu
// merendernya menjadi dua output (H1-B1, H2-B1).
func (e *testEnv) setupOutputs(t *testing.T, name string) (store.Project, []store.Output) {
	t.Helper()
	rec := e.json(t, http.MethodPost, "/api/projects", `{"name":"`+name+`","width":1080,"height":1920,"fps":30}`)
	wantStatus(t, rec, http.StatusCreated)
	var p store.Project
	decode(t, rec, &p)
	wantStatus(t, e.upload(t, p.ID, "hook",
		[2]string{"h1.mp4", name + " hook satu"}, [2]string{"h2.mp4", name + " hook dua"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", name + " body"}), http.StatusCreated)
	e.markReady(t)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/render", e.allBody(t, p.ID, false)), http.StatusAccepted)
	outputs, err := e.st.ListOutputs(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 2 {
		t.Fatalf("ingin 2 output, dapat %d", len(outputs))
	}
	return p, outputs
}

// finishNextOutput mensimulasikan worker yang selesai merender output
// berikutnya di antrian, lengkap dengan file videonya.
func (e *testEnv) finishNextOutput(t *testing.T) store.Output {
	t.Helper()
	ctx := context.Background()
	o, ok, err := e.st.ClaimQueuedOutput(ctx)
	if err != nil || !ok {
		t.Fatalf("mengambil antrian output: ok=%v err=%v", ok, err)
	}
	data := []byte("video " + o.Label)
	path := e.layout.Output(o.ProjectID, o.ID)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := e.st.FinishOutput(ctx, o.ID, o.Rev, 1, int64(len(data))); err != nil || !found {
		t.Fatalf("menyelesaikan output: found=%v err=%v", found, err)
	}
	return o
}

func (e *testEnv) setPicks(t *testing.T, projectID int64, body string, want int) *http.Response {
	t.Helper()
	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(projectID)+"/picks", body)
	wantStatus(t, rec, want)
	return rec.Result()
}

func wantError(t *testing.T, res *http.Response, want string) {
	t.Helper()
	var body struct{ Error string }
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if body.Error != want {
		t.Fatalf("error = %q, ingin %q", body.Error, want)
	}
}

func wantUpdated(t *testing.T, res *http.Response, want int64) {
	t.Helper()
	var body map[string]int64
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if len(body) != 1 || body["updated"] != want {
		t.Fatalf("response = %v, ingin updated %d", body, want)
	}
}

func idsJSON(ids []int64) string {
	b, _ := json.Marshal(ids)
	return string(b)
}

func TestPicksEndpoint(t *testing.T) {
	e := newEnv(t, 1<<20, withScoring)
	p, outs := e.setupOutputs(t, "Serum Glow")
	other, otherOuts := e.setupOutputs(t, "Proyek Lain")

	// Validasi.
	rec := e.json(t, http.MethodPost, "/api/projects/abc/picks", `{"output_ids":[1],"pick":"keep"}`)
	wantStatus(t, rec, http.StatusBadRequest)
	wantError(t, rec.Result(), "ID tidak valid.")
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/picks", `{"output_ids":[1],"pick":"keep","x":1}`), http.StatusBadRequest)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/"+itoa(p.ID)+"/picks", ""), http.StatusBadRequest)
	wantError(t, e.setPicks(t, p.ID, `{"output_ids":[1],"pick":"simpan"}`, http.StatusBadRequest),
		"Pilihan tidak dikenal. Gunakan keep, drop, atau none.")
	wantError(t, e.setPicks(t, p.ID, `{"output_ids":[1]}`, http.StatusBadRequest),
		"Pilihan tidak dikenal. Gunakan keep, drop, atau none.")
	wantError(t, e.setPicks(t, p.ID, `{"output_ids":[],"pick":"keep"}`, http.StatusBadRequest), "Pilih minimal satu video.")
	wantError(t, e.setPicks(t, p.ID, `{"pick":"keep"}`, http.StatusBadRequest), "Pilih minimal satu video.")

	many := make([]int64, maxPickIDs+1)
	for i := range many {
		many[i] = int64(1_000_000 + i)
	}
	wantError(t, e.setPicks(t, p.ID, `{"output_ids":`+idsJSON(many)+`,"pick":"keep"}`, http.StatusBadRequest),
		"Terlalu banyak video sekaligus (maksimal 5000).")
	// Tepat di batas masih diterima; ID yang tidak ada diabaikan.
	wantUpdated(t, e.setPicks(t, p.ID, `{"output_ids":`+idsJSON(many[:maxPickIDs])+`,"pick":"keep"}`, http.StatusOK), 0)

	wantError(t, e.setPicks(t, 9999, `{"output_ids":[1],"pick":"keep"}`, http.StatusNotFound), "Proyek tidak ditemukan.")

	before, err := e.st.ListOutputs(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	wakes := e.waker.n.Load()

	// ID milik proyek lain dan yang tidak ada diabaikan.
	body := `{"output_ids":` + idsJSON([]int64{outs[0].ID, outs[1].ID, otherOuts[0].ID, 999999}) + `,"pick":"keep"}`
	wantUpdated(t, e.setPicks(t, p.ID, body, http.StatusOK), 2)
	wantUpdated(t, e.setPicks(t, p.ID, body, http.StatusOK), 0) // tidak ada yang berubah
	wantUpdated(t, e.setPicks(t, p.ID, `{"output_ids":[`+itoa(outs[0].ID)+`],"pick":"drop"}`, http.StatusOK), 1)
	if e.waker.n.Load() != wakes {
		t.Fatal("mengubah pilihan tidak perlu membangunkan worker")
	}

	rec = e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusOK)
	var detail struct {
		Outputs []struct {
			ID        int64
			Pick      string
			UpdatedAt string `json:"updated_at"`
		}
	}
	decode(t, rec, &detail)
	if len(detail.Outputs) != 2 || detail.Outputs[0].Pick != store.PickDrop || detail.Outputs[1].Pick != store.PickKeep {
		t.Fatalf("pilihan output: %+v", detail.Outputs)
	}
	for i, o := range detail.Outputs {
		if o.UpdatedAt != before[i].UpdatedAt {
			t.Fatalf("updated_at output %d berubah: %q → %q", o.ID, before[i].UpdatedAt, o.UpdatedAt)
		}
	}

	otherNow, err := e.st.ListOutputs(context.Background(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range otherNow {
		if o.Pick != store.PickNone {
			t.Fatalf("output proyek lain ikut berubah: %+v", o)
		}
	}

	wantUpdated(t, e.setPicks(t, p.ID, `{"output_ids":[`+itoa(outs[0].ID)+`,`+itoa(outs[1].ID)+`],"pick":"none"}`, http.StatusOK), 2)
}

// zipEntries membaca isi ZIP: nama file → isi.
func zipEntries(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("membaca ZIP: %v", err)
	}
	entries := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		if f.Method != zip.Store {
			t.Fatalf("entri %s harus tanpa kompresi", f.Name)
		}
		entries[f.Name] = buf.String()
	}
	return entries
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestDownloadZipPickKeep(t *testing.T) {
	e := newEnv(t, 1<<20)
	p, outs := e.setupOutputs(t, "Serum Glow")
	zipURL := "/api/projects/" + itoa(p.ID) + "/download.zip"

	// Nilai pick selain keep ditolak sebelum database dibaca, jadi proyek yang
	// tidak ada pun mendapat 400.
	for _, q := range []string{"?pick=drop", "?pick=none", "?pick=KEEP"} {
		rec := e.json(t, http.MethodGet, zipURL+q, "")
		wantStatus(t, rec, http.StatusBadRequest)
		wantError(t, rec.Result(), "Parameter pick hanya boleh berisi keep.")
	}
	wantStatus(t, e.json(t, http.MethodGet, "/api/projects/9999/download.zip?pick=drop", ""), http.StatusBadRequest)
	rec := e.json(t, http.MethodGet, "/api/projects/9999/download.zip?pick=keep", "")
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Proyek tidak ditemukan.")

	if o := e.finishNextOutput(t); o.ID != outs[0].ID {
		t.Fatalf("output pertama yang selesai harus %d, dapat %d", outs[0].ID, o.ID)
	}

	// Belum ada yang Disimpan.
	rec = e.json(t, http.MethodGet, zipURL+"?pick=keep", "")
	wantStatus(t, rec, http.StatusConflict)
	wantError(t, rec.Result(), "Belum ada video Disimpan yang selesai dirender.")

	// Disimpan tetapi belum selesai dirender juga belum bisa diunduh.
	e.setPicks(t, p.ID, `{"output_ids":[`+itoa(outs[1].ID)+`],"pick":"keep"}`, http.StatusOK)
	rec = e.json(t, http.MethodGet, zipURL+"?pick=keep", "")
	wantStatus(t, rec, http.StatusConflict)
	wantError(t, rec.Result(), "Belum ada video Disimpan yang selesai dirender.")

	e.finishNextOutput(t)
	e.setPicks(t, p.ID, `{"output_ids":[`+itoa(outs[0].ID)+`],"pick":"drop"}`, http.StatusOK)

	rec = e.json(t, http.MethodGet, zipURL+"?pick=keep", "")
	wantStatus(t, rec, http.StatusOK)
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "serum-glow-pilihan.zip") || !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q", ct)
	}
	got := zipEntries(t, rec.Body.Bytes())
	if len(got) != 1 || got["serum-glow_H2-B1.mp4"] != "video H2-B1" {
		t.Fatalf("ZIP pilihan harus hanya berisi H2-B1: %v", sortedKeys(got))
	}

	// Tanpa query: semua video yang selesai, nama lama.
	rec = e.json(t, http.MethodGet, zipURL, "")
	wantStatus(t, rec, http.StatusOK)
	if cd := rec.Header().Get("Content-Disposition"); cd != "attachment; filename=serum-glow.zip" {
		t.Fatalf("Content-Disposition ZIP biasa = %q", cd)
	}
	got = zipEntries(t, rec.Body.Bytes())
	if !slices.Equal(sortedKeys(got), []string{"serum-glow_H1-B1.mp4", "serum-glow_H2-B1.mp4"}) ||
		got["serum-glow_H1-B1.mp4"] != "video H1-B1" {
		t.Fatalf("ZIP biasa harus berisi semua video: %v", sortedKeys(got))
	}
}
