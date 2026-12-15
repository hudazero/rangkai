package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/combo"
	"rangkai/internal/dedup"
	"rangkai/internal/media"
	"rangkai/internal/storage"
	"rangkai/internal/store"
)

// TestWorkerEndToEnd menjalankan alur penuh dengan ffmpeg sungguhan:
// klip diproses, lalu semua kombinasi H×B×C dirender.
func TestWorkerEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	tools, err := media.FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}

	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	p, err := st.CreateProject(ctx, store.NewProject{Name: "Uji Worker", Width: 360, Height: 640, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureProjectDirs(p.ID); err != nil {
		t.Fatal(err)
	}

	// 2 hook × 1 body × 2 CTA = 4 video. Ukuran, fps, dan audio sengaja dibuat berbeda.
	type src struct {
		seg      store.Segment
		size     string
		rate     int
		dur      string
		audio    bool
		filename string
	}
	srcs := []src{
		{store.SegmentHook, "1280x720", 25, "1", true, "h1.mp4"},
		{store.SegmentHook, "720x1280", 30, "1.5", false, "h2.mov"},
		{store.SegmentBody, "540x960", 24, "2", true, "b1.mp4"},
		{store.SegmentCTA, "640x640", 30, "1", true, "c1.mp4"},
		{store.SegmentCTA, "1080x1920", 60, "0.5", false, "c2.mp4"},
	}
	clips := map[store.Segment][]combo.Item{}
	for _, s := range srcs {
		c, err := st.CreateClip(ctx, p.ID, s.seg, s.filename)
		if err != nil {
			t.Fatal(err)
		}
		path := layout.Upload(p.ID, c.ID, s.filename)
		args := []string{"-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=" + s.size + ":rate=" + strconv.Itoa(s.rate) + ":duration=" + s.dur}
		if s.audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration="+s.dur)
		}
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", path)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("membuat %s: %v\n%s", s.filename, err, out)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.MarkClipUploaded(ctx, c.ID, fi.Size(), ""); err != nil {
			t.Fatal(err)
		}
		clips[s.seg] = append(clips[s.seg], combo.Item{ID: c.ID, Label: c.Label})
	}

	w := New(st, tools, layout, discardLog(), Options{Workers: 2})
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()
	defer func() {
		stop()
		<-done
	}()
	w.Wake()

	waitFor(t, ctx, "semua klip siap", func() bool {
		list, err := st.ListClips(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			if c.Status == store.ClipFailed {
				t.Fatalf("klip %s gagal: %s", c.Label, c.Error)
			}
			if c.Status != store.ClipReady {
				return false
			}
		}
		return true
	})

	combos := combo.Generate(clips[store.SegmentHook], clips[store.SegmentBody], clips[store.SegmentCTA])
	if len(combos) != 4 {
		t.Fatalf("kombinasi = %d, ingin 4", len(combos))
	}
	// queue_pos dibalik terhadap urutan id: render harus mengikuti
	// queue_pos (urutan saran), satu per satu walau Workers = 2.
	var order []string
	for i, c := range combos {
		n := store.NewOutput{ProjectID: p.ID, ComboKey: c.Key(), Label: c.Label(), QueuePos: int64(len(combos) - 1 - i)}
		n.HookClipID, n.BodyClipID, n.CTAClipID = &c.Hook.ID, &c.Body.ID, &c.CTA.ID
		if _, err := st.UpsertOutput(ctx, n); err != nil {
			t.Fatal(err)
		}
		order = append([]string{c.Key()}, order...)
	}
	w.Wake()

	waitFor(t, ctx, "semua output selesai", func() bool {
		list, err := st.ListOutputs(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		checkRenderOrder(t, list, order)
		for _, o := range list {
			if o.Status == store.OutputFailed {
				t.Fatalf("output %s gagal: %s", o.Label, o.Error)
			}
			if o.Status != store.OutputDone {
				return false
			}
		}
		return true
	})

	// Durasi setiap video harus sama dengan jumlah durasi klipnya.
	dur := map[string]float64{"H1": 1, "H2": 1.5, "B1": 2, "C1": 1, "C2": 0.5}
	outputs, _ := st.ListOutputs(ctx, p.ID)
	for _, o := range outputs {
		want := 0.0
		for _, part := range []string{o.Label[0:2], o.Label[3:5], o.Label[6:8]} {
			want += dur[part]
		}
		if diff := o.DurationSec - want; diff < -0.15 || diff > 0.15 {
			t.Errorf("%s: durasi %.3f, ingin ≈%.1f", o.Label, o.DurationSec, want)
		}
		info, err := tools.Probe(ctx, layout.Output(p.ID, o.ID))
		if err != nil {
			t.Fatalf("%s: probe: %v", o.Label, err)
		}
		if info.Width != 360 || info.Height != 640 || !info.HasAudio() {
			t.Errorf("%s: %dx%d audio=%v, ingin 360x640 dengan audio", o.Label, info.Width, info.Height, info.HasAudio())
		}
		if o.SizeBytes <= 0 {
			t.Errorf("%s: ukuran file %d", o.Label, o.SizeBytes)
		}
	}
}

// TestWorkerFlagsReexportedDuplicate: klip yang sama tetapi diekspor ulang
// (resolusi dan kualitas beda, jadi hash file berbeda) ditandai duplikat
// setelah diproses, sedangkan rekaman lain tidak.
func TestWorkerFlagsReexportedDuplicate(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tools, err := media.FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Uji Duplikat", Width: 360, Height: 640, FPS: 30, TrimSilence: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureProjectDirs(p.ID); err != nil {
		t.Fatal(err)
	}

	// Suara dengan naik-turun volume seperti orang bicara, supaya sidik
	// jari audionya punya pola.
	const voice = "aevalsrc=0.4*sin(2*PI*220*t)*(0.55+0.45*sin(2*PI*0.9*t)*sin(2*PI*2.3*t)):s=44100:d=4"
	asli := filepath.Join(t.TempDir(), "asli.mp4")
	ffmpeg(t, ctx, tools, "-f", "lavfi", "-i", "testsrc2=size=720x1280:rate=30:duration=4", "-f", "lavfi", "-i", voice,
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "20", "-pix_fmt", "yuv420p", "-shortest", asli)

	upload := func(seg store.Segment, name string, args ...string) store.Clip {
		t.Helper()
		c, err := st.CreateClip(ctx, p.ID, seg, name)
		if err != nil {
			t.Fatal(err)
		}
		path := layout.Upload(p.ID, c.ID, name)
		ffmpeg(t, ctx, tools, append(args, path)...)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if c, err = st.MarkClipUploaded(ctx, c.ID, fi.Size(), ""); err != nil {
			t.Fatal(err)
		}
		return c
	}
	h1 := upload(store.SegmentHook, "h1.mp4", "-i", asli, "-c", "copy")
	h2 := upload(store.SegmentHook, "h1-export-wa.mp4", "-i", asli,
		"-vf", "scale=540:960", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "34", "-c:a", "aac", "-b:a", "64k")
	b1 := upload(store.SegmentBody, "b1.mp4", "-f", "lavfi", "-i", "testsrc=size=720x1280:rate=30:duration=4", "-f", "lavfi", "-i", voice,
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-shortest")

	checker := dedup.New(st, discardLog())
	w := New(st, tools, layout, discardLog(), Options{Workers: 2, Dedup: checker})
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()
	defer func() {
		stop()
		<-done
	}()
	w.Wake()

	clipByID := func() map[int64]store.Clip {
		list, err := st.ListClips(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		m := map[int64]store.Clip{}
		for _, c := range list {
			if c.Status == store.ClipFailed {
				t.Fatalf("klip %s gagal: %s", c.Label, c.Error)
			}
			m[c.ID] = c
		}
		return m
	}
	waitFor(t, ctx, "semua klip siap dan H2 ditandai duplikat", func() bool {
		m := clipByID()
		for _, c := range m {
			if c.Status != store.ClipReady {
				return false
			}
		}
		return m[h2.ID].DuplicateOf != nil
	})

	// Pengecekan terakhir dari worker bisa masih berjalan; jalankan sekali
	// lagi supaya hasilnya pasti lengkap.
	if err := checker.Recheck(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	m := clipByID()
	if d := m[h2.ID].DuplicateOf; d == nil || *d != h1.ID {
		t.Errorf("H2 duplicate_of = %v, ingin %d", d, h1.ID)
	}
	if d := m[h1.ID].DuplicateOf; d != nil {
		t.Errorf("H1 (yang pertama diupload) tidak boleh ditandai, duplicate_of = %d", *d)
	}
	if d := m[b1.ID].DuplicateOf; d != nil {
		t.Errorf("B1 rekaman lain, tetapi ditandai duplikat dari %d", *d)
	}
	gone, cancelGone := context.WithCancel(ctx)
	cancelGone()
	for range 2 {
		list, err := st.ListClips(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		checker.Looks(gone, p.ID, list)
		if pairs := checker.Looks(ctx, p.ID, list); len(pairs) != 1 || pairs[0] != [2]int64{h1.ID, h2.ID} {
			t.Errorf("klip bergambar mirip = %v, ingin [[%d %d]]", pairs, h1.ID, h2.ID)
		}
	}

	// Setelah ditandai "bukan duplikat", pengecekan ulang tidak menandainya lagi.
	if _, err := st.IgnoreDuplicate(ctx, h2.ID); err != nil {
		t.Fatal(err)
	}
	if err := checker.Recheck(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if c := clipByID()[h2.ID]; c.DuplicateOf != nil || !c.DuplicateIgnored {
		t.Errorf("H2 setelah bukan-duplikat: duplicate_of=%v ignored=%v", c.DuplicateOf, c.DuplicateIgnored)
	}
}

// TestWorkerPausesWhenDiskLow: bila sisa disk di bawah batas, worker tidak
// mengambil pekerjaan dan melaporkan alasannya lewat Paused.
func TestWorkerPausesWhenDiskLow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Disk", Width: 360, Height: 640, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateClip(ctx, p.ID, store.SegmentHook, "a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkClipUploaded(ctx, c.ID, 10, ""); err != nil {
		t.Fatal(err)
	}

	// Tools kosong: bila worker tetap mengambil klip, pemrosesannya gagal dan
	// tes di bawah mendeteksinya.
	w := New(st, media.Tools{}, layout, discardLog(), Options{Workers: 1, MinFreeBytes: 1 << 62})
	if w.Paused() != "" {
		t.Fatalf("belum berjalan tetapi sudah dijeda: %q", w.Paused())
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()
	w.Wake()
	waitFor(t, ctx, "antrian dijeda", func() bool { return w.Paused() != "" })
	stop()
	<-done

	if !strings.Contains(w.Paused(), "Antrian dijeda") {
		t.Errorf("alasan jeda: %q", w.Paused())
	}
	got, err := st.GetClip(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.ClipQueued {
		t.Errorf("klip harus tetap antri selama dijeda, status = %s", got.Status)
	}
}

// checkRenderOrder memastikan output dirender satu per satu sesuai order
// (combo key berurutan menurut queue_pos): paling banyak satu berstatus
// rendering, dan output yang sudah diambil dari antrian selalu awalan order.
func checkRenderOrder(t *testing.T, list []store.Output, order []string) {
	t.Helper()
	status := map[string]string{}
	rendering := 0
	for _, o := range list {
		status[o.ComboKey] = o.Status
		if o.Status == store.OutputRendering {
			rendering++
		}
	}
	if rendering > 1 {
		t.Fatalf("%d output dirender bersamaan, ingin satu per satu", rendering)
	}
	taken := true
	for _, k := range order {
		queued := status[k] == store.OutputQueued
		if !queued && !taken {
			t.Fatalf("output %s diambil sebelum output di depannya; urutan antrian %v, status %v", k, order, status)
		}
		taken = taken && !queued
	}
}

// TestWorkerRenderOneAtATime: output diambil sesuai queue_pos lalu id, dan
// tidak diambil selama output lain sedang dirender. Tanpa ffmpeg: render
// gagal karena ffmpeg kosong, cukup untuk melihat urutan pengambilan.
func TestWorkerRenderOneAtATime(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Antrian")
	h1 := e.readyClip(t, p.ID, store.SegmentHook, "", false)
	h2 := e.readyClip(t, p.ID, store.SegmentHook, "", false)
	h3 := e.readyClip(t, p.ID, store.SegmentHook, "", false)
	b := e.readyClip(t, p.ID, store.SegmentBody, "", false)

	// Urutan id: h1, h2, h3. queue_pos: 2, 0, 0 → urutan render h2, h3, h1.
	key := func(h store.Clip) string { return fmt.Sprintf("%d-%d", h.ID, b.ID) }
	pos := map[int64]int64{h1.ID: 2, h2.ID: 0, h3.ID: 0}
	for _, h := range []store.Clip{h1, h2, h3} {
		n := store.NewOutput{ProjectID: p.ID, ComboKey: key(h), Label: key(h), QueuePos: pos[h.ID]}
		n.HookClipID, n.BodyClipID = &h.ID, &b.ID
		if _, err := e.st.UpsertOutput(e.ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{key(h2), key(h3), key(h1)}

	queued := func() map[string]bool {
		list, err := e.st.ListOutputs(e.ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, o := range list {
			if o.Status == store.OutputQueued {
				m[o.ComboKey] = true
			}
		}
		return m
	}

	// Goroutine lain sedang merender: output tidak diambil.
	e.w.renderMu.Lock()
	if e.w.next(e.ctx) {
		t.Error("next saat render lain berjalan = true, ingin false")
	}
	e.w.renderMu.Unlock()
	if got := len(queued()); got != 3 {
		t.Fatalf("output antri = %d, ingin 3", got)
	}

	for i, k := range want {
		if !e.w.next(e.ctx) {
			t.Fatalf("next ke-%d = false, ingin mengambil %s", i+1, k)
		}
		q := queued()
		if q[k] || len(q) != len(want)-i-1 {
			t.Fatalf("setelah next ke-%d antrian = %v, ingin %s sudah diambil", i+1, q, k)
		}
	}
	if e.w.next(e.ctx) {
		t.Error("next setelah antrian habis = true, ingin false")
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func ffmpeg(t *testing.T, ctx context.Context, tools media.Tools, args ...string) {
	t.Helper()
	args = append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)
	if out, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

func waitFor(t *testing.T, ctx context.Context, what string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatalf("timeout menunggu %s", what)
		case <-tick.C:
		}
	}
}

func TestRedactRoot(t *testing.T) {
	root := t.TempDir()
	upload := filepath.Join(root, "projects", "1", "uploads", "4.mp4")
	clip := filepath.ToSlash(filepath.Join(root, "projects", "1", "clips", "2.mp4"))

	tests := []struct {
		name, msg, want string
	}{
		{
			"path dari ffprobe",
			"ffprobe: " + upload + ": Invalid data found when processing input",
			"ffprobe: " + filepath.Join("projects", "1", "uploads", "4.mp4") + ": Invalid data found when processing input",
		},
		{
			"path dari daftar concat",
			"ffmpeg: Impossible to open '" + clip + "'",
			"ffmpeg: Impossible to open 'projects/1/clips/2.mp4'",
		},
		{"tanpa path", "klip H1 belum siap (status failed)", "klip H1 belum siap (status failed)"},
	}
	for _, tt := range tests {
		if got := redactRoot(tt.msg, root); got != tt.want {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, got, tt.want)
		}
	}

	// Root relatif: path relatif dibiarkan dan kata "data" di pesan ffmpeg utuh.
	msg := "data/projects/1/uploads/4.mp4: Invalid data found when processing input"
	if got := redactRoot(msg, "data"); got != msg {
		t.Errorf("root relatif mengubah pesan: %q", got)
	}
}

func TestTranscriptErrText(t *testing.T) {
	w := &Worker{}
	net := fmt.Errorf("menghubungi layanan AI: %w", &url.Error{
		Op: "Post", URL: "http://127.0.0.1:1", Err: errors.New("dial tcp 127.0.0.1:1: refused")})
	if got := w.transcriptErrText(net); got != "Gagal menghubungi layanan AI" {
		t.Errorf("galat jaringan: %q", got)
	}
	if got := w.transcriptErrText(errors.New("server STT sibuk")); got != "server STT sibuk" {
		t.Errorf("galat lain: %q", got)
	}
}

// fakeSTT meniru server STT. Klip yang ID-nya ada di fail mengembalikan error.
type fakeSTT struct {
	mu    sync.Mutex
	fail  map[int64]bool
	calls int
}

func (f *fakeSTT) Transcribe(_ context.Context, audioPath string, _ ai.TranscribeOptions) (ai.Transcript, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	head := make([]byte, 4)
	file, err := os.Open(audioPath)
	if err != nil {
		return ai.Transcript{}, err
	}
	defer file.Close()
	if _, err := io.ReadFull(file, head); err != nil || string(head) != "fLaC" {
		return ai.Transcript{}, fmt.Errorf("audio bukan FLAC: %q %v", head, err)
	}
	id, _ := strconv.ParseInt(strings.SplitN(filepath.Base(audioPath), ".", 2)[0], 10, 64)
	if f.fail[id] {
		return ai.Transcript{}, errors.New("server STT sibuk")
	}
	return ai.Transcript{Language: "id", Segments: []ai.Segment{
		{Start: 0, End: 0.7, Text: "  Halo   semua "},
		{Start: 0.7, End: 0.9, Text: "Terima kasih", NoSpeechProb: 0.9, AvgLogprob: -1.4}, // halusinasi
	}}, nil
}

func (f *fakeSTT) setFail(id int64, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[id] = v
}

// TestWorkerSubtitles: transkrip dibuat setelah klip siap, subtitle dibakar
// per klip saat render, transkrip yang gagal membuat output gagal dengan
// pesan jelas dan pulih otomatis setelah diulang, dan edit transkrip
// merender ulang output dengan file bersubtitle yang baru.
func TestWorkerSubtitles(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tools, err := media.FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Uji Subtitle", Width: 360, Height: 640, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureProjectDirs(p.ID); err != nil {
		t.Fatal(err)
	}

	upload := func(seg store.Segment, name string, audio bool) store.Clip {
		t.Helper()
		c, err := st.CreateClip(ctx, p.ID, seg, name)
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"-f", "lavfi", "-i", "testsrc2=size=360x640:rate=30:duration=1"}
		if audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=1")
		}
		path := layout.Upload(p.ID, c.ID, name)
		ffmpeg(t, ctx, tools, append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", path)...)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if c, err = st.MarkClipUploaded(ctx, c.ID, fi.Size(), ""); err != nil {
			t.Fatal(err)
		}
		return c
	}
	hook := upload(store.SegmentHook, "h1.mp4", true)
	body := upload(store.SegmentBody, "b1.mp4", false)
	cta := upload(store.SegmentCTA, "c1.mp4", true)

	stt := &fakeSTT{fail: map[int64]bool{cta.ID: true}}
	w := New(st, tools, layout, discardLog(), Options{Workers: 2, STT: stt})
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()
	defer func() {
		stop()
		<-done
	}()

	n := store.NewOutput{ProjectID: p.ID, ComboKey: "k", Label: "H1-B1-C1", Subtitles: true}
	n.HookClipID, n.BodyClipID, n.CTAClipID = &hook.ID, &body.ID, &cta.ID
	if _, err := st.UpsertOutput(ctx, n); err != nil {
		t.Fatal(err)
	}
	outs, err := st.ListOutputs(ctx, p.ID)
	if err != nil || len(outs) != 1 {
		t.Fatalf("output: %v, err %v", outs, err)
	}
	o := outs[0]
	w.Wake()

	outputStatus := func(want string) func() bool {
		return func() bool {
			got, err := st.GetOutput(ctx, o.ID)
			if err != nil {
				t.Fatal(err)
			}
			return got.Status == want
		}
	}
	waitFor(t, ctx, "output gagal karena transkrip C1 gagal", outputStatus(store.OutputFailed))
	got, _ := st.GetOutput(ctx, o.ID)
	if !strings.Contains(got.Error, "transkrip klip C1 gagal") || !strings.Contains(got.Error, "server STT sibuk") {
		t.Errorf("pesan error output: %q", got.Error)
	}
	h, _ := st.GetClip(ctx, hook.ID)
	if h.TranscriptStatus != store.TranscriptDone || h.TranscriptLang != "id" ||
		len(h.TranscriptSegments) != 1 || h.TranscriptSegments[0].Text != "Halo semua" {
		t.Fatalf("transkrip H1: %+v", h)
	}
	if b, _ := st.GetClip(ctx, body.ID); b.TranscriptStatus != store.TranscriptSkipped {
		t.Errorf("klip tanpa audio: transkrip %q, ingin skipped", b.TranscriptStatus)
	}
	if _, err := os.Stat(layout.TranscriptAudio(p.ID, hook.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("audio transkrip tidak dihapus: %v", err)
	}

	// Transkrip diulang dan berhasil: output yang gagal dirender ulang otomatis.
	stt.setFail(cta.ID, false)
	if _, err := st.RetryTranscript(ctx, cta.ID); err != nil {
		t.Fatal(err)
	}
	w.Wake()
	waitFor(t, ctx, "output selesai setelah transkrip diulang", outputStatus(store.OutputDone))

	subFiles := func(clipID int64) []string {
		var mp4 []string
		for _, f := range layout.ClipDerived(p.ID, clipID) {
			if strings.HasSuffix(f, ".mp4") {
				mp4 = append(mp4, f)
			}
		}
		return mp4
	}
	first := subFiles(hook.ID)
	if len(first) != 1 || len(subFiles(body.ID)) != 0 || len(subFiles(cta.ID)) != 1 {
		t.Fatalf("klip bersubtitle: H1 %v, B1 %v, C1 %v", first, subFiles(body.ID), subFiles(cta.ID))
	}
	ass, err := os.ReadFile(strings.TrimSuffix(first[0], ".mp4") + ".ass")
	if err != nil || !strings.Contains(string(ass), ",Halo semua") || strings.Contains(string(ass), "Terima kasih") {
		t.Errorf("isi subtitle H1 (err %v):\n%s", err, ass)
	}
	got, _ = st.GetOutput(ctx, o.ID)
	if got.DurationSec < 2.85 || got.DurationSec > 3.15 {
		t.Errorf("durasi output %.3f, ingin ≈3", got.DurationSec)
	}

	// Edit transkrip: output dirender ulang dengan klip bersubtitle baru,
	// dan versi lama dihapus.
	if _, err := st.EditTranscript(ctx, hook.ID, []string{"Halo semuanya"}); err != nil {
		t.Fatal(err)
	}
	w.Wake()
	waitFor(t, ctx, "output dirender ulang setelah edit", func() bool {
		got, _ := st.GetOutput(ctx, o.ID)
		files := subFiles(hook.ID)
		return got.Status == store.OutputDone && len(files) == 1 && files[0] != first[0]
	})
	ass, _ = os.ReadFile(strings.TrimSuffix(subFiles(hook.ID)[0], ".mp4") + ".ass")
	if !strings.Contains(string(ass), ",Halo semuanya") {
		t.Errorf("subtitle H1 setelah edit:\n%s", ass)
	}
	if _, err := os.Stat(strings.TrimSuffix(first[0], ".mp4") + ".ass"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file subtitle lama masih ada: %v", err)
	}
	// Pembersihan klip bersubtitle lama tidak boleh menghapus kartu visual.
	if h, _ := st.GetClip(ctx, hook.ID); !h.HasCard {
		t.Errorf("H1 tidak punya kartu visual: %+v", h)
	}
	if _, err := os.Stat(layout.ClipCard(p.ID, hook.ID)); err != nil {
		t.Errorf("kartu visual H1 terhapus saat render bersubtitle: %v", err)
	}
}

// TestWorkerVisual: klip yang diproses mendapat kartu visual dan hasil
// detektor; klip lama (visual_version 0) diisi backfill, termasuk klip yang
// filenya hilang atau rusak, tanpa diulang dan tanpa path folder data di
// visual_error; backfill klip yang dihapus tidak meninggalkan kartu.
func TestWorkerVisual(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tools, err := media.FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Uji Visual", Width: 360, Height: 640, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureProjectDirs(p.ID); err != nil {
		t.Fatal(err)
	}
	upload := func(name string) store.Clip {
		t.Helper()
		c, err := st.CreateClip(ctx, p.ID, store.SegmentHook, name)
		if err != nil {
			t.Fatal(err)
		}
		path := layout.Upload(p.ID, c.ID, name)
		ffmpeg(t, ctx, tools, "-f", "lavfi", "-i", "testsrc2=size=360x640:rate=30:duration=1",
			"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", path)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if c, err = st.MarkClipUploaded(ctx, c.ID, fi.Size(), ""); err != nil {
			t.Fatal(err)
		}
		return c
	}
	run := func() (stop func()) {
		w := New(st, tools, layout, discardLog(), Options{Workers: 2})
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.Run(runCtx)
		}()
		w.Wake()
		return func() {
			cancel()
			<-done
		}
	}
	get := func(id int64) store.Clip {
		t.Helper()
		c, err := st.GetClip(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// Invarian: has_card=1 selalu disertai file kartu.
	checkCards := func() {
		t.Helper()
		list, err := st.ListClips(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			if !c.HasCard {
				continue
			}
			b, err := os.ReadFile(layout.ClipCard(p.ID, c.ID))
			if err != nil || len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
				t.Errorf("klip %s has_card=1 tetapi kartu tidak ada atau bukan JPEG: %v", c.Label, err)
			}
		}
	}

	a, b, c, d := upload("a.mp4"), upload("b.mp4"), upload("c.mp4"), upload("d.mp4")
	stop := run()
	waitFor(t, ctx, "semua klip siap", func() bool {
		for _, x := range []store.Clip{a, b, c, d} {
			got := get(x.ID)
			if got.Status == store.ClipFailed {
				t.Fatalf("klip %s gagal: %s", got.Label, got.Error)
			}
			if got.Status != store.ClipReady {
				return false
			}
		}
		return true
	})
	stop()
	for _, x := range []store.Clip{a, b, c, d} {
		got := get(x.ID)
		if !got.HasCard || got.VisualVersion != media.VisualVersion || !got.VisualChecked || got.VisualError != "" {
			t.Errorf("klip %s setelah diproses: has_card %v, versi %d, error %q", got.Label, got.HasCard, got.VisualVersion, got.VisualError)
		}
		if got.BlackStart || got.FrozenEnd {
			t.Errorf("klip %s testsrc2 ditandai awal hitam %v / akhir beku %v", got.Label, got.BlackStart, got.FrozenEnd)
		}
	}
	checkCards()

	// Klip "lama" untuk backfill: a biasa (kartunya hilang), b file klip hilang,
	// c file klip rusak (error ffmpeg memuat path di folder data).
	raw, err := sql.Open("sqlite", layout.DB()+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, `UPDATE clips SET visual_version = 0, has_card = 0 WHERE id IN (?, ?, ?, ?)`,
		a.ID, b.ID, c.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(layout.ClipCard(p.ID, a.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(layout.Clip(p.ID, b.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.Clip(p.ID, c.ID), []byte("bukan video"), 0o644); err != nil {
		t.Fatal(err)
	}

	// d dihapus setelah diambil backfill: SaveVisual tidak menyimpan apa pun,
	// kartu yang barusan dibuat dihapus, file lain tidak disentuh.
	dClip := get(d.ID)
	if err := os.Remove(layout.ClipCard(p.ID, d.ID)); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteClip(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	New(st, tools, layout, discardLog(), Options{Workers: 1}).backfillClip(ctx, dClip)
	if _, err := os.Stat(layout.ClipCard(p.ID, d.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("kartu klip yang dihapus masih ada: %v", err)
	}
	for _, f := range []string{layout.Clip(p.ID, d.ID), layout.Clip(p.ID, a.ID), layout.ClipCard(p.ID, c.ID)} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("backfill klip yang dihapus menyentuh file lain %s: %v", f, err)
		}
	}

	stop = run()
	waitFor(t, ctx, "backfill visual selesai", func() bool {
		for _, x := range []store.Clip{a, b, c} {
			if get(x.ID).VisualVersion != media.VisualVersion {
				return false
			}
		}
		return true
	})
	stop()

	if got := get(a.ID); !got.HasCard || got.VisualError != "" {
		t.Errorf("klip A setelah backfill: has_card %v, error %q", got.HasCard, got.VisualError)
	}
	if got := get(b.ID); got.HasCard || got.VisualError != "File klip tidak ditemukan." {
		t.Errorf("klip B tanpa file: has_card %v, error %q", got.HasCard, got.VisualError)
	}
	gotC := get(c.ID)
	if gotC.HasCard || gotC.VisualError == "" || gotC.Status != store.ClipReady {
		t.Errorf("klip C rusak: status %s, has_card %v, error %q", gotC.Status, gotC.HasCard, gotC.VisualError)
	}
	for _, root := range []string{layout.Root, filepath.ToSlash(layout.Root)} {
		if strings.Contains(gotC.VisualError, root) {
			t.Errorf("visual_error memuat folder data %q: %q", root, gotC.VisualError)
		}
	}
	if n := utf8.RuneCountInString(gotC.VisualError); n > maxVisualErrRunes+1 {
		t.Errorf("visual_error %d rune, maksimal %d", n, maxVisualErrRunes+1)
	}
	checkCards()

	// Tidak diulang: tidak ada lagi klip yang perlu diperiksa.
	if next, ok, err := st.NextVisualBackfill(ctx, media.VisualVersion, nil); err != nil || ok {
		t.Errorf("NextVisualBackfill = %d, %v, %v; ingin tidak ada", next.ID, ok, err)
	}
}

func TestVisualErrText(t *testing.T) {
	root := t.TempDir()
	w := &Worker{layout: storage.Layout{Root: root}}
	if got := w.visualErrText(nil); got != "" {
		t.Errorf("tanpa pesan = %q, ingin kosong", got)
	}
	clip := filepath.Join(root, "projects", "1", "clips", "2.mp4")
	got := w.visualErrText([]string{"Kartu visual gagal dibuat: " + clip + ":\n  Invalid   data", "Pemeriksaan visual gagal: waktu habis (60 detik)"})
	want := "Kartu visual gagal dibuat: " + filepath.Join("projects", "1", "clips", "2.mp4") +
		": Invalid data; Pemeriksaan visual gagal: waktu habis (60 detik)"
	if got != want {
		t.Errorf("visualErrText:\n got %q\nwant %q", got, want)
	}
	long := w.visualErrText([]string{strings.Repeat("galat ", 200)})
	if n := utf8.RuneCountInString(long); n != maxVisualErrRunes+1 || !strings.HasSuffix(long, "…") {
		t.Errorf("pesan panjang %d rune, ingin %d dengan …", n, maxVisualErrRunes+1)
	}
	if got := visualStepErr(fmt.Errorf("ffmpeg: %w", context.DeadlineExceeded)); got != "waktu habis (60 detik)" {
		t.Errorf("visualStepErr batas waktu = %q", got)
	}
}

// Hasil yang sudah selesai tetap dicatat walau ctx worker dibatalkan tepat
// setelah file final dibuat (server dimatikan): klip dan output tidak boleh
// tertahan di processing/rendering lalu dihitung sebagai crash saat start.
func TestSaveAfterShutdown(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Shutdown")
	h := e.readyClip(t, p.ID, store.SegmentHook, "", false)
	n := store.NewOutput{ProjectID: p.ID, ComboKey: "k", Label: "K", HookClipID: &h.ID}
	if _, err := e.st.UpsertOutput(e.ctx, n); err != nil {
		t.Fatal(err)
	}
	o, ok, err := e.st.ClaimQueuedOutput(e.ctx)
	if err != nil || !ok {
		t.Fatalf("klaim output: ok %v err %v", ok, err)
	}
	// attempts tersisa dari crash sebelumnya dikembalikan ke 0 saat selesai.
	if _, err := e.rawDB(t).Exec(`UPDATE outputs SET attempts = 2 WHERE id = ?`, o.ID); err != nil {
		t.Fatal(err)
	}

	c, err := e.st.CreateClip(e.ctx, p.ID, store.SegmentBody, "b.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.MarkClipUploaded(e.ctx, c.ID, 100, ""); err != nil {
		t.Fatal(err)
	}
	if c, ok, err = e.st.ClaimQueuedClip(e.ctx); err != nil || !ok {
		t.Fatalf("klaim klip: ok %v err %v", ok, err)
	}

	cancelled, cancel := context.WithCancel(e.ctx)
	cancel()
	if found, ok := e.w.saveOutput(cancelled, discardLog(), o, 3, 1000); !found || !ok {
		t.Fatalf("saveOutput = found %v ok %v, ingin true true", found, ok)
	}
	if found, ok := e.w.saveClip(cancelled, discardLog(), c.ID, store.ClipMedia{DurationSec: 1, NormVersion: media.NormVersion}); !found || !ok {
		t.Fatalf("saveClip = found %v ok %v, ingin true true", found, ok)
	}

	got, err := e.st.GetOutput(e.ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.OutputDone {
		t.Errorf("status output = %s, ingin done", got.Status)
	}
	var attempts int
	if err := e.rawDB(t).QueryRow(`SELECT attempts FROM outputs WHERE id = ?`, o.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Errorf("attempts output = %d, ingin 0", attempts)
	}
	gc, err := e.st.GetClip(e.ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gc.Status != store.ClipReady {
		t.Errorf("status klip = %s, ingin ready", gc.Status)
	}
}

// clipEditEnv adalah lingkungan tes potongan manual klip dengan ffmpeg
// sungguhan. Worker tidak dijalankan dengan Run kecuali tes memintanya:
// klip, transkrip, dan render dikerjakan satu per satu secara sinkron supaya
// status antara (misalnya transkrip "queued") bisa diperiksa.
type clipEditEnv struct {
	ctx    context.Context
	tools  media.Tools
	layout storage.Layout
	st     *store.Store
	p      store.Project
	stt    *fakeSTT
	w      *Worker
}

func newClipEditEnv(t *testing.T, workers int) *clipEditEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	tools, err := media.FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Uji Potong", Width: 360, Height: 640, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureProjectDirs(p.ID); err != nil {
		t.Fatal(err)
	}
	stt := &fakeSTT{fail: map[int64]bool{}}
	w := New(st, tools, layout, discardLog(), Options{Workers: workers, STT: stt})
	return &clipEditEnv{ctx: ctx, tools: tools, layout: layout, st: st, p: p, stt: stt, w: w}
}

// upload membuat file upload berdurasi dur detik dan menandainya selesai
// diupload (klip "queued").
func (e *clipEditEnv) upload(t *testing.T, seg store.Segment, name, dur string, audio bool) store.Clip {
	t.Helper()
	c, err := e.st.CreateClip(e.ctx, e.p.ID, seg, name)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-f", "lavfi", "-i", "testsrc2=size=360x640:rate=30:duration=" + dur}
	if audio {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration="+dur)
	}
	path := e.layout.Upload(e.p.ID, c.ID, name)
	ffmpeg(t, e.ctx, e.tools, append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", path)...)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = e.st.MarkClipUploaded(e.ctx, c.ID, fi.Size(), ""); err != nil {
		t.Fatal(err)
	}
	return c
}

// process mengambil klip id dari antrian dan menormalisasinya.
func (e *clipEditEnv) process(t *testing.T, id int64) store.Clip {
	t.Helper()
	c, ok, err := e.st.ClaimQueuedClip(e.ctx)
	if err != nil || !ok || c.ID != id {
		t.Fatalf("ClaimQueuedClip = %d, %v, %v; ingin klip %d", c.ID, ok, err, id)
	}
	e.w.processClip(e.ctx, c)
	return e.clip(t, id)
}

// transcribe membuat transkrip klip id dengan fakeSTT.
func (e *clipEditEnv) transcribe(t *testing.T, id int64) store.Clip {
	t.Helper()
	if !e.w.nextTranscript(e.ctx) {
		t.Fatalf("tidak ada transkrip dalam antrian untuk klip %d", id)
	}
	c := e.clip(t, id)
	if c.TranscriptStatus != store.TranscriptDone {
		t.Fatalf("transkrip klip %d: %s (%s)", id, c.TranscriptStatus, c.TranscriptError)
	}
	return c
}

func (e *clipEditEnv) clip(t *testing.T, id int64) store.Clip {
	t.Helper()
	c, err := e.st.GetClip(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *clipEditEnv) sttCalls() int {
	e.stt.mu.Lock()
	defer e.stt.mu.Unlock()
	return e.stt.calls
}

func (e *clipEditEnv) setEdit(t *testing.T, c store.Clip, ed store.ClipEdit) store.ClipEditOutcome {
	t.Helper()
	got, out, err := e.st.SetClipEdit(e.ctx, c.ID, ed, c.Basis())
	if err != nil {
		t.Fatalf("SetClipEdit klip %d: %v", c.ID, err)
	}
	if got.Status != store.ClipQueued {
		t.Fatalf("status setelah SetClipEdit = %s, ingin queued", got.Status)
	}
	return out
}

func fp(v float64) *float64 { return &v }

func near(a, b, tol float64) bool { return a-b <= tol && b-a <= tol }

// TestWorkerClipEdit: potongan manual, volume saja, jendela berubah, dan
// jendela terlalu pendek.
func TestWorkerClipEdit(t *testing.T) {
	e := newClipEditEnv(t, 1)
	c := e.upload(t, store.SegmentHook, "h.mp4", "4", true)
	probe, err := e.tools.Probe(e.ctx, e.layout.Upload(e.p.ID, c.ID, "h.mp4"))
	if err != nil {
		t.Fatal(err)
	}

	c = e.process(t, c.ID)
	if c.Status != store.ClipReady || c.SrcDuration != probe.Duration || c.TranscriptStatus != store.TranscriptQueued {
		t.Fatalf("klip awal: status %s src_duration %.3f (probe %.3f) transkrip %s",
			c.Status, c.SrcDuration, probe.Duration, c.TranscriptStatus)
	}
	c = e.transcribe(t, c.ID)
	if c, err = e.st.EditTranscript(e.ctx, c.ID, []string{"Halo diedit"}); err != nil {
		t.Fatal(err)
	}
	if !c.TranscriptEdited || e.sttCalls() != 1 {
		t.Fatalf("setelah edit transkrip: edited %v, panggilan STT %d", c.TranscriptEdited, e.sttCalls())
	}

	if err := e.st.SaveVision(e.ctx, c.ID, c.MediaRevision, "v1", `{"x":1}`, []byte("jpeg")); err != nil {
		t.Fatal(err)
	}
	c = e.clip(t, c.ID)

	// Volume saja: jendela sama, jadi transkrip (termasuk editannya)
	// dipertahankan dan STT tidak dipanggil lagi.
	before := c
	e.setEdit(t, c, store.ClipEdit{GainDB: 3})
	c = e.process(t, c.ID)
	if c.Status != store.ClipReady || c.EditGainDB != 3 {
		t.Fatalf("volume saja: status %s gain %.1f (%s)", c.Status, c.EditGainDB, c.Error)
	}
	if c.TranscriptStatus != store.TranscriptDone || !c.TranscriptEdited ||
		len(c.TranscriptSegments) != 1 || c.TranscriptSegments[0].Text != "Halo diedit" || c.TranscriptLang != "id" {
		t.Fatalf("volume saja: transkrip tidak dipertahankan: %s edited %v %+v",
			c.TranscriptStatus, c.TranscriptEdited, c.TranscriptSegments)
	}
	if c.TrimStartSec != before.TrimStartSec || c.DurationSec != before.DurationSec {
		t.Errorf("volume saja mengubah waktu: %.3f+%.3f → %.3f+%.3f",
			before.TrimStartSec, before.DurationSec, c.TrimStartSec, c.DurationSec)
	}
	if e.w.nextTranscript(e.ctx) || e.sttCalls() != 1 {
		t.Errorf("volume saja memanggil STT lagi: %d panggilan", e.sttCalls())
	}
	if c.MediaRevision != before.MediaRevision || c.VisionVersion != "v1" || c.VisionJSON != `{"x":1}` {
		t.Errorf("volume saja menghapus analisis gambar: revisi %d → %d, versi %q, json %q",
			before.MediaRevision, c.MediaRevision, c.VisionVersion, c.VisionJSON)
	}

	// Jendela 1–3 dtk dari file asli.
	e.setEdit(t, c, store.ClipEdit{Start: fp(1), End: fp(3), GainDB: 3})
	c = e.process(t, c.ID)
	if c.Status != store.ClipReady {
		t.Fatalf("jendela 1–3: status %s (%s)", c.Status, c.Error)
	}
	if !near(c.DurationSec, 2, 0.05) || c.TrimStartSec != 1 || c.SrcDuration != probe.Duration {
		t.Errorf("jendela 1–3: durasi %.3f trim_start %.3f src_duration %.3f",
			c.DurationSec, c.TrimStartSec, c.SrcDuration)
	}
	if c.EditStart == nil || *c.EditStart != 1 || c.EditEnd == nil || *c.EditEnd != 3 {
		t.Errorf("edit_* tidak dipertahankan: %v %v", c.EditStart, c.EditEnd)
	}
	if c.TranscriptStatus != store.TranscriptQueued || c.TranscriptEdited || len(c.TranscriptSegments) != 0 {
		t.Errorf("jendela berubah: transkrip %s edited %v segmen %d, ingin queued/false/0",
			c.TranscriptStatus, c.TranscriptEdited, len(c.TranscriptSegments))
	}
	if c.MediaRevision == before.MediaRevision || c.VisionJSON != "" || c.VisionVersion != "" {
		t.Errorf("jendela berubah: analisis gambar lama masih dipakai: revisi %d, versi %q, json %q",
			c.MediaRevision, c.VisionVersion, c.VisionJSON)
	}
	info, err := e.tools.Probe(e.ctx, e.layout.Clip(e.p.ID, c.ID))
	if err != nil || !near(info.Duration, 2, 0.1) {
		t.Errorf("file klip: durasi %.3f, err %v; ingin ≈2", info.Duration, err)
	}
	c = e.transcribe(t, c.ID)
	if e.sttCalls() != 2 {
		t.Errorf("panggilan STT = %d, ingin 2", e.sttCalls())
	}

	// Jendela terlalu pendek: klip gagal dengan pesan tanpa path, lalu pulih
	// setelah potongan dikembalikan.
	e.setEdit(t, c, store.ClipEdit{Start: fp(3.5)})
	c = e.process(t, c.ID)
	if c.Status != store.ClipFailed || !strings.Contains(c.Error, "potongan manual terlalu pendek") {
		t.Fatalf("jendela pendek: status %s error %q", c.Status, c.Error)
	}
	if strings.Contains(c.Error, e.layout.Root) || strings.Contains(c.Error, filepath.ToSlash(e.layout.Root)) {
		t.Errorf("error memuat folder data: %q", c.Error)
	}
	e.setEdit(t, c, store.ClipEdit{})
	c = e.process(t, c.ID)
	if c.Status != store.ClipReady || c.EditStart != nil || c.EditEnd != nil || c.EditGainDB != 0 {
		t.Fatalf("setelah potongan dikembalikan: status %s (%s) edit %v %v %.1f",
			c.Status, c.Error, c.EditStart, c.EditEnd, c.EditGainDB)
	}
	if !near(c.DurationSec, probe.Duration, 0.1) {
		t.Errorf("durasi setelah dikembalikan %.3f, ingin ≈%.3f", c.DurationSec, probe.Duration)
	}
}

// TestWorkerClipEditRerender: output selesai yang klipnya dipotong
// diantrikan ulang, baru dirender setelah klip siap lagi, dan file lamanya
// ditimpa dengan video yang lebih pendek.
func TestWorkerClipEditRerender(t *testing.T) {
	e := newClipEditEnv(t, 1)
	h := e.upload(t, store.SegmentHook, "h.mp4", "1", true)
	b := e.upload(t, store.SegmentBody, "b.mp4", "4", true)
	cta := e.upload(t, store.SegmentCTA, "c.mp4", "1", false)
	for _, id := range []int64{h.ID, b.ID, cta.ID} {
		if c := e.process(t, id); c.Status != store.ClipReady {
			t.Fatalf("klip %d: %s (%s)", id, c.Status, c.Error)
		}
	}
	n := store.NewOutput{ProjectID: e.p.ID, ComboKey: "k", Label: "H1-B1-C1"}
	n.HookClipID, n.BodyClipID, n.CTAClipID = &h.ID, &b.ID, &cta.ID
	if _, err := e.st.UpsertOutput(e.ctx, n); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.w.nextOutput(e.ctx); err != nil || !ok {
		t.Fatalf("render pertama: %v %v", ok, err)
	}
	outs, err := e.st.ListOutputs(e.ctx, e.p.ID)
	if err != nil || len(outs) != 1 || outs[0].Status != store.OutputDone {
		t.Fatalf("output pertama: %+v %v", outs, err)
	}
	first := outs[0]
	if !near(first.DurationSec, 6, 0.15) {
		t.Fatalf("durasi output pertama %.3f, ingin ≈6", first.DurationSec)
	}
	path := e.layout.Output(e.p.ID, first.ID)

	out := e.setEdit(t, e.clip(t, b.ID), store.ClipEdit{Start: fp(1), End: fp(3)})
	if out.Requeued != 1 || out.Rendering != 0 {
		t.Fatalf("dampak SetClipEdit: %+v", out)
	}
	o, err := e.st.GetOutput(e.ctx, first.ID)
	if err != nil || o.Status != store.OutputQueued || o.Rev != first.Rev+1 {
		t.Fatalf("output setelah edit: status %s rev %d (awal %d) err %v", o.Status, o.Rev, first.Rev, err)
	}
	// Klip belum siap: output belum boleh diambil.
	if ok, err := e.w.nextOutput(e.ctx); err != nil || ok {
		t.Fatalf("output dirender sebelum klip siap: %v %v", ok, err)
	}
	if c := e.process(t, b.ID); c.Status != store.ClipReady {
		t.Fatalf("klip B setelah dipotong: %s (%s)", c.Status, c.Error)
	}
	if ok, err := e.w.nextOutput(e.ctx); err != nil || !ok {
		t.Fatalf("render ulang: %v %v", ok, err)
	}
	o, err = e.st.GetOutput(e.ctx, first.ID)
	if err != nil || o.Status != store.OutputDone || o.Rev != first.Rev+1 {
		t.Fatalf("output setelah render ulang: status %s rev %d err %v (%s)", o.Status, o.Rev, err, o.Error)
	}
	if !near(o.DurationSec, 4, 0.15) {
		t.Errorf("durasi output setelah dipotong %.3f, ingin ≈4", o.DurationSec)
	}
	info, err := e.tools.Probe(e.ctx, path)
	if err != nil || !near(info.Duration, 4, 0.15) {
		t.Errorf("file output tidak ditimpa: durasi %.3f err %v", info.Duration, err)
	}
}

// TestWorkerClipEditWhileRendering: klip dipotong saat output yang
// memakainya sedang dirender. Render lama selesai tetapi output diantrikan
// ulang (render_rev berbeda), lalu dirender lagi dengan klip baru.
func TestWorkerClipEditWhileRendering(t *testing.T) {
	e := newClipEditEnv(t, 2)
	h := e.upload(t, store.SegmentHook, "h.mp4", "1", true)
	b := e.upload(t, store.SegmentBody, "b.mp4", "4", true)
	cta := e.upload(t, store.SegmentCTA, "c.mp4", "1", false)
	for _, id := range []int64{h.ID, b.ID, cta.ID} {
		if c := e.process(t, id); c.Status != store.ClipReady {
			t.Fatalf("klip %d: %s (%s)", id, c.Status, c.Error)
		}
	}
	e.transcribe(t, h.ID)
	e.transcribe(t, b.ID)

	// Render bersubtitle mengunci klip H sebelum membakar subtitle; kunci
	// yang dipegang tes menahan render di tengah jalan.
	unlockH := e.w.lockClip(h.ID)
	released := false
	defer func() {
		if !released {
			unlockH()
		}
	}()

	n := store.NewOutput{ProjectID: e.p.ID, ComboKey: "k", Label: "H1-B1-C1", Subtitles: true}
	n.HookClipID, n.BodyClipID, n.CTAClipID = &h.ID, &b.ID, &cta.ID
	if _, err := e.st.UpsertOutput(e.ctx, n); err != nil {
		t.Fatal(err)
	}
	outs, err := e.st.ListOutputs(e.ctx, e.p.ID)
	if err != nil || len(outs) != 1 {
		t.Fatalf("output: %+v %v", outs, err)
	}
	rev0 := outs[0].Rev
	id := outs[0].ID

	runCtx, stop := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.w.Run(runCtx)
	}()
	defer func() {
		stop()
		<-done
	}()
	e.w.Wake()

	waitFor(t, e.ctx, "output mulai dirender", func() bool {
		o, err := e.st.GetOutput(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return o.Status == store.OutputRendering
	})
	out := e.setEdit(t, e.clip(t, b.ID), store.ClipEdit{Start: fp(1), End: fp(3)})
	if out.Rendering != 1 || out.Requeued != 0 {
		t.Fatalf("dampak SetClipEdit saat dirender: %+v", out)
	}
	if o, _ := e.st.GetOutput(e.ctx, id); o.Status != store.OutputRendering || o.Rev != rev0+1 {
		t.Fatalf("output setelah edit: status %s rev %d, ingin rendering rev %d", o.Status, o.Rev, rev0+1)
	}
	e.w.Wake()
	waitFor(t, e.ctx, "klip B siap dengan transkrip baru", func() bool {
		c := e.clip(t, b.ID)
		if c.Status == store.ClipFailed {
			t.Fatalf("klip B gagal: %s", c.Error)
		}
		return c.Status == store.ClipReady && c.TranscriptStatus == store.TranscriptDone
	})
	if o, _ := e.st.GetOutput(e.ctx, id); o.Status != store.OutputRendering {
		t.Fatalf("render lama tidak lagi tertahan: status %s", o.Status)
	}

	released = true
	unlockH()
	waitFor(t, e.ctx, "output selesai dengan klip baru", func() bool {
		o, err := e.st.GetOutput(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if o.Status == store.OutputFailed {
			t.Fatalf("output gagal: %s", o.Error)
		}
		return o.Status == store.OutputDone
	})
	o, _ := e.st.GetOutput(e.ctx, id)
	// Transkrip baru klip B menaikkan render_rev output bersubtitle sekali
	// lagi, jadi di sini cukup dipastikan revisinya tidak kurang dari edit.
	if o.Rev < rev0+1 {
		t.Errorf("render_rev = %d, ingin ≥ %d", o.Rev, rev0+1)
	}
	if !near(o.DurationSec, 4, 0.15) {
		t.Errorf("durasi output %.3f, ingin ≈4 (klip B dipotong jadi 2 dtk)", o.DurationSec)
	}
}

// TestRenameRetry menguji pengulangan rename dengan fungsi rename palsu.
func TestRenameRetry(t *testing.T) {
	stubRename(t, func(_, _ string) error { return nil })
	var calls int
	failN := func(n int) func(string, string) error {
		return func(string, string) error {
			calls++
			if calls <= n {
				return &os.LinkError{Op: "rename", Err: errors.New("Access is denied.")}
			}
			return nil
		}
	}

	rename = failN(3)
	if err := renameRetry(t.Context(), "a.tmp", "a"); err != nil || calls != 4 {
		t.Errorf("gagal 3 kali lalu berhasil: err %v, percobaan %d", err, calls)
	}

	calls = 0
	rename = failN(1 << 30)
	err := renameRetry(t.Context(), "a.tmp", "a")
	if !errors.Is(err, errClipInUse) || calls != renameMaxAttempts {
		t.Errorf("selalu gagal: err %v, percobaan %d (ingin %d)", err, calls, renameMaxAttempts)
	}

	calls = 0
	rename = func(string, string) error {
		calls++
		return &os.LinkError{Op: "rename", Err: os.ErrNotExist}
	}
	if err := renameRetry(t.Context(), "a.tmp", "a"); errors.Is(err, errClipInUse) || calls != 1 {
		t.Errorf("file sementara hilang: err %v, percobaan %d (ingin langsung berhenti)", err, calls)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls = 0
	rename = failN(1 << 30)
	if err := renameRetry(ctx, "a.tmp", "a"); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Errorf("ctx dibatalkan: err %v, percobaan %d", err, calls)
	}
}

// stubRename mengganti rename dan memperpendek jeda selama tes.
func stubRename(t *testing.T, fn func(string, string) error) {
	t.Helper()
	oldRename, oldFirst, oldMax, oldWake := rename, renameFirstDelay, renameMaxDelay, inUseRetryDelay
	rename, renameFirstDelay, renameMaxDelay, inUseRetryDelay = fn, time.Millisecond, 2*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		rename, renameFirstDelay, renameMaxDelay, inUseRetryDelay = oldRename, oldFirst, oldMax, oldWake
	})
}

func clipTemps(t *testing.T, l storage.Layout, projectID int64) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(l.Clip(projectID, 1)))
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".tmp") {
			names = append(names, en.Name())
		}
	}
	return names
}

func TestWorkerTempPerAttempt(t *testing.T) {
	e := newClipEditEnv(t, 1)
	c := e.upload(t, store.SegmentHook, "h.mp4", "1", true)
	var tmps []string
	var old *os.File
	stubRename(t, func(from, to string) error {
		tmps = append(tmps, from)
		if old == nil {
			f, err := os.OpenFile(from, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			old = f
		}
		return errors.New("server dibunuh")
	})
	if got := e.process(t, c.ID); got.Status != store.ClipQueued {
		t.Fatalf("percobaan pertama: %s", got.Status)
	}
	defer old.Close()
	first := tmps[0]
	tmps = nil
	rename = func(from, to string) error {
		tmps = append(tmps, from)
		return os.Rename(from, to)
	}
	if got := e.process(t, c.ID); got.Status != store.ClipReady {
		t.Errorf("percobaan kedua: %s (%s)", got.Status, got.Error)
	}
	if strings.Contains(strings.Join(tmps, "\n"), first) {
		t.Errorf("file sementara dipakai ulang antar percobaan: %s", filepath.Base(first))
	}
	if _, err := old.WriteAt(make([]byte, 1<<16), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tools.Probe(e.ctx, e.layout.Clip(e.p.ID, c.ID)); err != nil {
		t.Errorf("klip siap rusak oleh percobaan lama: %v", err)
	}
}

// TestWorkerClipInUse: file klip yang tidak bisa diganti (masih dibuka
// proses lain) tidak membuat klip gagal. Klip kembali ke antrian tanpa
// menambah attempts dan file sementara dihapus.
func TestWorkerClipInUse(t *testing.T) {
	e := newClipEditEnv(t, 1)
	c := e.upload(t, store.SegmentHook, "h.mp4", "1", true)
	// attempts sisa crash sebelumnya tidak boleh bertambah oleh requeue ini.
	raw := (&scoreEnv{layout: e.layout}).rawDB(t)
	if _, err := raw.Exec(`UPDATE clips SET attempts = 2 WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	var calls int
	stubRename(t, func(string, string) error {
		calls++
		return &os.LinkError{Op: "rename", Err: errors.New("The process cannot access the file because it is being used by another process.")}
	})

	before := e.clip(t, c.ID)
	got := e.process(t, c.ID)
	if got.Status != store.ClipQueued || got.Attempts != 2 || got.Attempts != before.Attempts || got.Error != before.Error {
		t.Fatalf("klip setelah file dipakai: status %s attempts %d (awal %d) error %q",
			got.Status, got.Attempts, before.Attempts, got.Error)
	}
	if calls != renameMaxAttempts {
		t.Errorf("percobaan rename = %d, ingin %d", calls, renameMaxAttempts)
	}
	if left := clipTemps(t, e.layout, e.p.ID); len(left) != 0 {
		t.Errorf("file sementara tidak dihapus: %v", left)
	}
	// Worker dibangunkan lagi setelah jeda.
	select {
	case <-e.w.wake:
	case <-time.After(5 * time.Second):
		t.Error("worker tidak dibangunkan setelah klip diantrikan ulang")
	}

	// Setelah file bebas, normalisasi berikutnya berhasil.
	rename = os.Rename
	if got := e.process(t, c.ID); got.Status != store.ClipReady {
		t.Fatalf("klip setelah file bebas: %s (%s)", got.Status, got.Error)
	}
}
