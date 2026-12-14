package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	for _, c := range combos {
		n := store.NewOutput{ProjectID: p.ID, ComboKey: c.Key(), Label: c.Label()}
		n.HookClipID, n.BodyClipID, n.CTAClipID = &c.Hook.ID, &c.Body.ID, &c.CTA.ID
		if _, err := st.UpsertOutput(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	w.Wake()

	waitFor(t, ctx, "semua output selesai", func() bool {
		list, err := st.ListOutputs(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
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
}
