package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rangkai/internal/combo"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

// previewSetup membuat proyek H1, B1, C1 yang siap (durasi 2 dtk) dan
// mengembalikan klip per label serta key kombinasi H1-B1-C1.
func (e *testEnv) previewSetup(t *testing.T) (store.Project, map[string]store.Clip, string) {
	t.Helper()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "c1"}), http.StatusCreated)
	e.markReady(t)
	clips, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	byLabel := map[string]store.Clip{}
	for _, c := range clips {
		byLabel[c.Label] = c
	}
	key := combo.Combo{
		Hook: &combo.Item{ID: byLabel["H1"].ID},
		Body: &combo.Item{ID: byLabel["B1"].ID},
		CTA:  &combo.Item{ID: byLabel["C1"].ID},
	}.Key()
	return p, byLabel, key
}

// fakePreviewBuild mengganti perakitan ffmpeg dengan penulisan file kecil
// dan menghitung berapa kali dipanggil. delay memperlebar jendela balapan.
func (e *testEnv) fakePreviewBuild(delay time.Duration) *atomic.Int32 {
	var n atomic.Int32
	e.srv.previews.build = func(ctx context.Context, inputs []string, out string) error {
		n.Add(1)
		time.Sleep(delay)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		tmp := out + ".x.tmp"
		if err := os.WriteFile(tmp, []byte("pratinjau "+strings.Repeat("x", 200)), 0o644); err != nil {
			return err
		}
		return os.Rename(tmp, out)
	}
	return &n
}

// writeClipFiles membuat file klip ternormalisasi palsu untuk klip siap.
func (e *testEnv) writeClipFiles(t *testing.T, clips ...store.Clip) {
	t.Helper()
	for _, c := range clips {
		path := e.layout.Clip(c.ProjectID, c.ID)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("klip "+c.Label), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func previewPath(projectID int64, key string) string {
	return "/api/projects/" + itoa(projectID) + "/preview?combo=" + key
}

// previewFiles mengembalikan nama file .mp4 di cache pratinjau proyek.
func (e *testEnv) previewFiles(t *testing.T, projectID int64) []string {
	t.Helper()
	entries, err := os.ReadDir(e.layout.PreviewDir(projectID))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, en := range entries {
		if filepath.Ext(en.Name()) == ".mp4" {
			out = append(out, en.Name())
		}
	}
	return out
}

var previewName = regexp.MustCompile(`^[0-9a-f]{16}\.mp4$`)

func TestPreviewValidation(t *testing.T) {
	e := newEnv(t, 1<<20)
	builds := e.fakePreviewBuild(0)
	p, clips, key := e.previewSetup(t)

	for _, path := range []string{
		"/api/projects/" + itoa(p.ID) + "/preview",
		"/api/projects/" + itoa(p.ID) + "/preview.vtt?combo=",
	} {
		wantStatus(t, e.json(t, http.MethodGet, path, ""), http.StatusBadRequest)
	}
	wantStatus(t, e.json(t, http.MethodGet, previewPath(999, key), ""), http.StatusNotFound)

	// Key tidak dikenal: 404 tanpa menggemakan key.
	for _, bad := range []string{"999-1-1", "%3Cscript%3E", "..%2F..%2Fdata.db"} {
		for _, path := range []string{previewPath(p.ID, bad), "/api/projects/" + itoa(p.ID) + "/preview.vtt?combo=" + bad} {
			rec := e.json(t, http.MethodGet, path, "")
			wantStatus(t, rec, http.StatusNotFound)
			if body := rec.Body.String(); !strings.Contains(body, "Kombinasi tidak ditemukan.") ||
				strings.Contains(body, "999-1-1") || strings.Contains(body, "script") || strings.Contains(body, "data.db") {
				t.Fatalf("404 %s: %s", bad, body)
			}
		}
	}

	// Klip siap tetapi file ternormalisasinya belum ada: 409.
	rec := e.json(t, http.MethodGet, previewPath(p.ID, key), "")
	wantStatus(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "Klip belum selesai diproses.") {
		t.Fatalf("409: %s", rec.Body)
	}

	// Klip yang masih diproses (status queued): 409 untuk video dan VTT.
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b2.mp4", "b22"}), http.StatusCreated)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])
	all, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	var pendingKey string
	for _, ref := range score.Combos(all, score.Planned) {
		if strings.HasSuffix(ref.Label, "B2-C1") {
			pendingKey = ref.Key
		}
	}
	for _, path := range []string{previewPath(p.ID, pendingKey), "/api/projects/" + itoa(p.ID) + "/preview.vtt?combo=" + pendingKey} {
		wantStatus(t, e.json(t, http.MethodGet, path, ""), http.StatusConflict)
	}
	if builds.Load() != 0 {
		t.Fatalf("validasi gagal tidak boleh merakit pratinjau (%d build)", builds.Load())
	}
}

func TestPreviewCache(t *testing.T) {
	e := newEnv(t, 1<<20)
	builds := e.fakePreviewBuild(0)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])

	rec := e.json(t, http.MethodGet, previewPath(p.ID, key), "")
	wantStatus(t, rec, http.StatusOK)
	if ct, cc := rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"); ct != "video/mp4" ||
		cc != "private, max-age=0, must-revalidate" {
		t.Fatalf("header: Content-Type %q, Cache-Control %q", ct, cc)
	}
	files := e.previewFiles(t, p.ID)
	if len(files) != 1 || !previewName.MatchString(files[0]) || strings.Contains(files[0], key) {
		t.Fatalf("file cache %v; ingin satu file bernama hash", files)
	}
	cached := filepath.Join(e.layout.PreviewDir(p.ID), files[0])
	before, err := os.Stat(cached)
	if err != nil {
		t.Fatal(err)
	}

	// Permintaan ulang (termasuk Range) memakai file cache yang sama.
	req := e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "", map[string]string{"Range": "bytes=0-9"})
	wantStatus(t, req, http.StatusPartialContent)
	if req.Body.Len() != 10 || !strings.HasPrefix(req.Header().Get("Content-Range"), "bytes 0-9/") {
		t.Fatalf("Range: %d byte, Content-Range %q", req.Body.Len(), req.Header().Get("Content-Range"))
	}
	after, err := os.Stat(cached)
	if err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 1 || !after.ModTime().Equal(before.ModTime()) || len(e.previewFiles(t, p.ID)) != 1 {
		t.Fatalf("cache tidak dipakai ulang: %d build, mtime %v → %v", builds.Load(), before.ModTime(), after.ModTime())
	}

	// File yang lama tidak diakses diperbarui waktu ubahnya saat dilayani
	// (untuk pemangkasan cache).
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(cached, old, old); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.json(t, http.MethodGet, previewPath(p.ID, key), ""), http.StatusOK)
	if info, err := os.Stat(cached); err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("waktu ubah tidak diperbarui: %v, err %v", info.ModTime(), err)
	}

	// Normalisasi ulang mengubah file klip: kunci cache berubah, pratinjau
	// dirakit lagi di file baru.
	b1 := e.layout.Clip(p.ID, clips["B1"].ID)
	if err := os.WriteFile(b1, []byte("klip B1 hasil trim"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.json(t, http.MethodGet, previewPath(p.ID, key), ""), http.StatusOK)
	files2 := e.previewFiles(t, p.ID)
	if builds.Load() != 2 || len(files2) != 2 {
		t.Fatalf("setelah normalisasi ulang: %d build, file %v", builds.Load(), files2)
	}

	// Menghapus klip menghapus seluruh cache pratinjau proyek.
	wantStatus(t, e.json(t, http.MethodDelete, "/api/clips/"+itoa(clips["C1"].ID), ""), http.StatusNoContent)
	if _, err := os.Stat(e.layout.PreviewDir(p.ID)); !os.IsNotExist(err) {
		t.Fatalf("folder pratinjau masih ada setelah klip dihapus: %v", err)
	}
}

func TestPreviewPrune(t *testing.T) {
	e := newEnv(t, 1<<20)
	e.fakePreviewBuild(0)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])

	// Isi cache dengan previewKeep file lama; build baru memangkas yang
	// paling lama.
	dir := e.layout.PreviewDir(p.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range previewKeep {
		path := filepath.Join(dir, strconv.Itoa(1000+i)+".mp4")
		if err := os.WriteFile(path, []byte("lama"), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-time.Duration(previewKeep-i) * time.Hour)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	wantStatus(t, e.json(t, http.MethodGet, previewPath(p.ID, key), ""), http.StatusOK)
	files := e.previewFiles(t, p.ID)
	if len(files) != previewKeep || slices.Contains(files, "1000.mp4") || !slices.Contains(files, "1001.mp4") {
		t.Fatalf("setelah pangkas: %d file, %v", len(files), files)
	}
}

func TestPreviewConcurrentSingleBuild(t *testing.T) {
	e := newEnv(t, 1<<20)
	builds := e.fakePreviewBuild(150 * time.Millisecond)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])

	const n = 6
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.json(t, http.MethodGet, previewPath(p.ID, key), "").Code
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("permintaan %d: status %d", i, c)
		}
	}
	if builds.Load() != 1 {
		t.Fatalf("permintaan bersamaan merakit %d kali, ingin 1", builds.Load())
	}
	e.srv.previews.mu.Lock()
	locks := len(e.srv.previews.locks)
	e.srv.previews.mu.Unlock()
	if locks != 0 {
		t.Fatalf("kunci path tidak dibersihkan: %d", locks)
	}
}

func TestPreviewBuildError(t *testing.T) {
	e := newEnv(t, 1<<20)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])
	secret := e.layout.Root
	e.srv.previews.build = func(ctx context.Context, inputs []string, out string) error {
		return &os.PathError{Op: "open", Path: filepath.Join(secret, "rahasia.mp4"), Err: os.ErrPermission}
	}
	rec := e.json(t, http.MethodGet, previewPath(p.ID, key), "")
	wantStatus(t, rec, http.StatusInternalServerError)
	if body := rec.Body.String(); strings.Contains(body, "rahasia") || strings.Contains(body, filepath.ToSlash(secret)) ||
		strings.Contains(body, secret) {
		t.Fatalf("error pratinjau membocorkan path: %s", body)
	}
}

func TestPreviewVTT(t *testing.T) {
	e := newEnv(t, 1<<20)
	p, _, key := e.previewSetup(t)
	vtt := "/api/projects/" + itoa(p.ID) + "/preview.vtt?combo=" + key

	// Belum ada transkrip sama sekali: 204.
	rec := e.json(t, http.MethodGet, vtt, "")
	wantStatus(t, rec, http.StatusNoContent)

	clips := e.transcribeAll(t, p.ID, map[string]string{
		"H1": "Kulit kusam?",
		"B1": "Serum ini bikin cerah.",
		"C1": "Checkout sekarang.",
	})
	// Teks hasil edit (dengan karakter khusus VTT) yang dipakai, bukan
	// teks STT asli.
	body, _ := json.Marshal(map[string]any{"segments": []map[string]string{{"text": "Promo <b>A & B</b> --> hari ini"}}})
	wantStatus(t, e.json(t, http.MethodPut, "/api/clips/"+itoa(clips["C1"].ID)+"/transcript", string(body)), http.StatusOK)

	rec = e.json(t, http.MethodGet, vtt, "")
	wantStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != "text/vtt; charset=utf-8" {
		t.Fatalf("Content-Type %q", ct)
	}
	want := "WEBVTT\n" +
		"\n00:00:00.000 --> 00:00:01.000\nKulit kusam?\n" +
		"\n00:00:02.000 --> 00:00:03.000\nSerum ini bikin cerah.\n" +
		"\n00:00:04.000 --> 00:00:05.000\nPromo &lt;b&gt;A &amp; B&lt;/b&gt; --&gt; hari ini\n"
	if got := rec.Body.String(); got != want {
		t.Fatalf("VTT:\n%s\ningin:\n%s", got, want)
	}
	if strings.Count(rec.Body.String(), "-->") != 3 {
		t.Fatal("teks tidak boleh memunculkan -->")
	}
}

func TestVTTHelpers(t *testing.T) {
	for sec, want := range map[float64]string{
		0: "00:00:00.000", 1.2345: "00:00:01.235", 61: "00:01:01.000", 3723.5: "01:02:03.500", -1: "00:00:00.000",
	} {
		if got := vttTime(sec); got != want {
			t.Errorf("vttTime(%v) = %q, ingin %q", sec, got, want)
		}
	}
	if got := vttText("baris satu\n\nbaris  dua -->\r\n00:00"); got != "baris satu baris dua --&gt; 00:00" {
		t.Errorf("vttText = %q", got)
	}
	// Klip tanpa transkrip dilewati tetapi durasinya tetap menggeser.
	clips := []store.Clip{
		{ID: 1, DurationSec: 1.5, TranscriptStatus: store.TranscriptSkipped},
		{ID: 2, DurationSec: 2, TranscriptStatus: store.TranscriptDone,
			TranscriptSegments: []subtitle.Segment{{Start: 0.25, End: 3, Text: "lewat durasi klip"}}},
	}
	body, n := previewVTT(clips)
	if n != 1 || !strings.Contains(body, "00:00:01.750 --> 00:00:03.500\nlewat durasi klip") {
		t.Fatalf("VTT (%d cue):\n%s", n, body)
	}
}

func TestComboTimeline(t *testing.T) {
	h, b, c := readyClip(1, store.SegmentHook, "H1"), readyClip(2, store.SegmentBody, "B1"), readyClip(3, store.SegmentCTA, "C1")
	h.DurationSec, b.DurationSec, c.DurationSec = 1.5, 2.25, 3
	clips := []store.Clip{h, b, c}

	// Tanpa Summary: segments terisi, cuts tanpa nilai.
	rows, _ := comboView(clips, nil, nil)
	if len(rows) != 1 {
		t.Fatalf("baris: %+v", rows)
	}
	r := rows[0]
	wantSegs := []segmentJSON{
		{ClipID: 1, Label: "H1", Segment: store.SegmentHook, Start: 0, Duration: 1.5},
		{ClipID: 2, Label: "B1", Segment: store.SegmentBody, Start: 1.5, Duration: 2.25},
		{ClipID: 3, Label: "C1", Segment: store.SegmentCTA, Start: 3.75, Duration: 3},
	}
	if !slices.Equal(r.Segments, wantSegs) || len(r.Cuts) != 2 || r.Cuts[0].At != 1.5 || r.Cuts[1].At != 3.75 ||
		r.Cuts[0].Nilai != nil || r.Cuts[1].Alasan != nil {
		t.Fatalf("timeline: %+v / %+v", r.Segments, r.Cuts)
	}

	// Slot H1 sudah diurutkan: sambungan pertama membawa nilainya, yang
	// kedua (slot B1 pending) tetap null.
	sum := &score.Summary{
		Combos: map[string]score.OutputAI{},
		Slots: []score.SlotView{
			{ClipID: 1, State: score.StateRanked, Items: []score.SlotItem{
				{RankEntry: score.RankEntry{ClipID: 2, Nilai: score.NilaiKuat, Alasan: "Langsung menjawab."}, Label: "B1"},
			}},
			{ClipID: 2, State: score.StatePending},
		},
	}
	rows, _ = comboView(clips, nil, sum)
	cuts := rows[0].Cuts
	if cuts[0].Nilai == nil || *cuts[0].Nilai != score.NilaiKuat || *cuts[0].Alasan != "Langsung menjawab." || cuts[1].Nilai != nil {
		t.Fatalf("cuts: %+v", cuts)
	}

	// Ada klip yang belum siap: segments dan cuts null.
	b.Status = store.ClipProcessing
	rows, _ = comboView([]store.Clip{h, b, c}, nil, nil)
	raw, _ := json.Marshal(rows[0])
	if !strings.Contains(string(raw), `"segments":null`) || !strings.Contains(string(raw), `"cuts":null`) {
		t.Fatalf("klip belum siap: %s", raw)
	}
}

func TestAIProgressHelper(t *testing.T) {
	if aiProgress(nil) != nil {
		t.Fatal("aiProgress(nil) harus nil")
	}
	sum := &score.Summary{
		Pairs: map[string]score.PairView{
			"1-2": {State: score.StateGood}, "2-3": {State: score.StatePending}, "1-3": {State: score.StateFailed},
		},
		Slots: []score.SlotView{{State: score.StateRanked}, {State: score.StatePending}},
	}
	if got := aiProgress(sum); got == nil || *got != (aiProgressJSON{Done: 3, Total: 5}) {
		t.Fatalf("aiProgress = %+v, ingin 3/5", got)
	}
}

func TestRenderOrder(t *testing.T) {
	combos := combo.Generate(
		[]combo.Item{{ID: 1, Label: "H1"}, {ID: 2, Label: "H2"}},
		[]combo.Item{{ID: 3, Label: "B1"}}, nil)
	gen := []string{combos[0].Key(), combos[1].Key()}
	if got := renderOrder(combos, nil); !slices.Equal(got, gen) {
		t.Fatalf("tanpa AI: %v", got)
	}
	sum := &score.Summary{Order: []score.ComboRef{{Key: gen[1]}, {Key: gen[0]}}}
	if got := renderOrder(combos, sum); !slices.Equal(got, []string{gen[1], gen[0]}) {
		t.Fatalf("urutan AI: %v", got)
	}
	sum.Order[0].Key = "9-9-0"
	if got := renderOrder(combos, sum); !slices.Equal(got, gen) {
		t.Fatalf("Order basi harus kembali ke urutan Generate: %v", got)
	}
}

// TestPreviewFFmpeg merakit pratinjau sungguhan dari tiga klip
// ternormalisasi lewat media.Tools.Preview.
func TestPreviewFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx := context.Background()
	tools, err := media.FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	e := newEnv(t, 1<<20, func(d *Deps) { d.Tools = tools })
	p, clips, key := e.previewSetup(t)

	opts := media.NormalizeOptions{Width: 360, Height: 640, FPS: 30}
	src := t.TempDir()
	var total float64
	for i, label := range []string{"H1", "B1", "C1"} {
		in := filepath.Join(src, label+".mp4")
		d := strconv.FormatFloat(0.8+0.2*float64(i), 'f', 1, 64)
		cmd := exec.CommandContext(ctx, tools.FFmpeg, "-hide_banner", "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=480x854:rate=25:duration="+d,
			"-f", "lavfi", "-i", "sine=frequency=330:sample_rate=44100:duration="+d,
			"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac", in)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("membuat klip contoh %s: %v\n%s", label, err, b)
		}
		pr, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		out := e.layout.Clip(p.ID, clips[label].ID)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := tools.Normalize(ctx, in, out, pr, media.Plan{Duration: pr.Duration}, opts); err != nil {
			t.Fatalf("normalize %s: %v", label, err)
		}
		np, err := tools.Probe(ctx, out)
		if err != nil {
			t.Fatal(err)
		}
		total += np.Duration
	}

	rec := e.json(t, http.MethodGet, previewPath(p.ID, key), "")
	wantStatus(t, rec, http.StatusOK)
	if rec.Body.Len() < 1000 || !strings.Contains(rec.Body.String()[:64], "ftyp") {
		t.Fatalf("bukan MP4: %d byte", rec.Body.Len())
	}
	files := e.previewFiles(t, p.ID)
	if len(files) != 1 {
		t.Fatalf("file cache: %v", files)
	}
	pr, err := tools.Probe(ctx, filepath.Join(e.layout.PreviewDir(p.ID), files[0]))
	if err != nil {
		t.Fatal(err)
	}
	if diff := pr.Duration - total; diff > 0.1 || diff < -0.1 {
		t.Fatalf("durasi pratinjau %.3f, jumlah klip %.3f", pr.Duration, total)
	}
	rec = e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "", map[string]string{"Range": "bytes=100-199"})
	wantStatus(t, rec, http.StatusPartialContent)
	if rec.Body.Len() != 100 {
		t.Fatalf("Range: %d byte", rec.Body.Len())
	}
	if left, _ := filepath.Glob(filepath.Join(e.layout.PreviewDir(p.ID), "*.tmp")); len(left) != 0 {
		t.Fatalf("file sementara tertinggal: %v", left)
	}
}

// Pratinjau lama yang waktu ubahnya diperbarui saat dilayani tetap bisa
// di-Range dengan If-Range dari response sebelumnya (ETag maupun tanggal).
func TestPreviewIfRangeAfterTouch(t *testing.T) {
	e := newEnv(t, 1<<20)
	e.fakePreviewBuild(0)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])
	wantStatus(t, e.json(t, http.MethodGet, previewPath(p.ID, key), ""), http.StatusOK)
	files := e.previewFiles(t, p.ID)
	if len(files) != 1 {
		t.Fatalf("file cache %v", files)
	}
	cached := filepath.Join(e.layout.PreviewDir(p.ID), files[0])

	for _, useETag := range []bool{true, false} {
		old := time.Now().Add(-10 * time.Minute)
		if err := os.Chtimes(cached, old, old); err != nil {
			t.Fatal(err)
		}
		first := e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "", map[string]string{"Range": "bytes=0-"})
		wantStatus(t, first, http.StatusPartialContent)
		etag, lm := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
		if etag == "" || !strings.HasPrefix(etag, `"`+strings.TrimSuffix(files[0], ".mp4")) {
			t.Fatalf("ETag = %q", etag)
		}
		ifRange := lm
		if useETag {
			ifRange = etag
		}
		second := e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "",
			map[string]string{"Range": "bytes=10-", "If-Range": ifRange})
		if second.Code != http.StatusPartialContent || second.Header().Get("Content-Range") == "" {
			t.Fatalf("If-Range %q: status %d, Content-Range %q; ingin 206", ifRange, second.Code, second.Header().Get("Content-Range"))
		}
	}
}

// Request lintas situs (misalnya <video src> dari halaman lain) tidak
// memicu perakitan pratinjau; yang sudah ada di cache tetap dilayani tanpa
// memperbarui waktu ubahnya.
func TestPreviewCrossSiteCacheOnly(t *testing.T) {
	e := newEnv(t, 1<<20)
	builds := e.fakePreviewBuild(0)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])

	for _, site := range []string{"cross-site", "same-site"} {
		rec := e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "", map[string]string{"Sec-Fetch-Site": site})
		wantStatus(t, rec, http.StatusForbidden)
	}
	if builds.Load() != 0 || len(e.previewFiles(t, p.ID)) != 0 {
		t.Fatalf("request lintas situs merakit pratinjau: %d build", builds.Load())
	}

	// UI sendiri (same-origin) merakit seperti biasa.
	rec := e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "", map[string]string{"Sec-Fetch-Site": "same-origin"})
	wantStatus(t, rec, http.StatusOK)
	files := e.previewFiles(t, p.ID)
	if builds.Load() != 1 || len(files) != 1 {
		t.Fatalf("same-origin: %d build, file %v", builds.Load(), files)
	}
	cached := filepath.Join(e.layout.PreviewDir(p.ID), files[0])
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(cached, old, old); err != nil {
		t.Fatal(err)
	}
	rec = e.doWithHeaders(t, http.MethodGet, previewPath(p.ID, key), "", map[string]string{"Sec-Fetch-Site": "cross-site"})
	wantStatus(t, rec, http.StatusOK)
	if info, err := os.Stat(cached); err != nil || !info.ModTime().Equal(old) || builds.Load() != 1 {
		t.Fatalf("cache lintas situs: mtime %v (ingin %v), %d build, err %v", info.ModTime(), old, builds.Load(), err)
	}
}

// Proyek yang dihapus selama pratinjau dirakit tidak meninggalkan file
// pratinjau di foldernya.
func TestPreviewProjectDeletedDuringBuild(t *testing.T) {
	e := newEnv(t, 1<<20)
	p, clips, key := e.previewSetup(t)
	e.writeClipFiles(t, clips["H1"], clips["B1"], clips["C1"])
	e.srv.previews.build = func(ctx context.Context, inputs []string, out string) error {
		if err := e.st.DeleteProject(context.Background(), p.ID); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(out, []byte("pratinjau"), 0o644)
	}
	wantStatus(t, e.json(t, http.MethodGet, previewPath(p.ID, key), ""), http.StatusNotFound)
	if _, err := os.Stat(e.layout.PreviewDir(p.ID)); !os.IsNotExist(err) {
		t.Fatalf("folder pratinjau proyek terhapus masih ada: %v", err)
	}
}
