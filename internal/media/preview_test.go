package media

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rangkai/internal/storage"
)

// previewTools mencari ffmpeg; tes dilewati bila tidak ada atau -short.
func previewTools(t *testing.T, ctx context.Context) Tools {
	t.Helper()
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	tools, err := FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	return tools
}

// normalizedClips membuat klip contoh lalu menormalisasinya dengan opsi yang
// sama, seperti klip proyek sungguhan. Klip kedua tanpa audio.
func normalizedClips(t *testing.T, ctx context.Context, tools Tools, dir string, durations []string) []string {
	t.Helper()
	opts := NormalizeOptions{Width: 360, Height: 640, FPS: 30}
	var out []string
	for i, d := range durations {
		in := filepath.Join(dir, "src"+strconv.Itoa(i)+".mp4")
		audio := i != 1
		args := []string{"-hide_banner", "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=480x854:rate=25:duration=" + d}
		if audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=330:sample_rate=44100:duration="+d)
		}
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p")
		if audio {
			args = append(args, "-c:a", "aac")
		}
		args = append(args, in)
		if b, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("membuat klip contoh %d: %v\n%s", i, err, b)
		}
		p, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		norm := filepath.Join(dir, "clip"+strconv.Itoa(i)+".mp4")
		if err := tools.Normalize(ctx, in, norm, p, Plan{Duration: p.Duration}, opts); err != nil {
			t.Fatalf("normalize %d: %v", i, err)
		}
		out = append(out, norm)
	}
	return out
}

// leftovers mengembalikan file sementara (.tmp, concat-*.txt) di dir.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".tmp") || strings.HasPrefix(n, "concat-") {
			out = append(out, n)
		}
	}
	return out
}

func TestPreviewWithFFmpeg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tools := previewTools(t, ctx)
	dir := t.TempDir()
	clips := normalizedClips(t, ctx, tools, dir, []string{"1.2", "2", "1.6"})

	var sum float64
	for _, c := range clips {
		v, _ := streamDurations(t, ctx, tools, c)
		sum += v
	}

	// Pratinjau ditulis ke folder cache proyek yang belum ada; Preview harus
	// membuatnya sendiri.
	layout := storage.Layout{Root: filepath.Join(dir, "data")}
	key := storage.PreviewInputKey("H1-B1-C1", []storage.PreviewClip{{ID: 1, Size: 10}, {ID: 2, Size: 20}, {ID: 3, Size: 30}})
	out := layout.PreviewFile(7, key)
	start := time.Now()
	if err := tools.Preview(ctx, clips, out); err != nil {
		t.Fatalf("preview: %v", err)
	}
	t.Logf("pratinjau 3 klip (%.2f dtk) dirakit dalam %v", sum, time.Since(start).Round(time.Millisecond))

	const frame = 1.0 / 30
	video, audio := streamDurations(t, ctx, tools, out)
	if math.Abs(video-sum) > frame+1e-6 {
		t.Errorf("durasi video pratinjau = %.4f, ingin %.4f ±1 frame", video, sum)
	}
	if math.Abs(audio-video) > frame+1e-6 {
		t.Errorf("durasi audio %.4f berbeda dari video %.4f", audio, video)
	}
	// Tanpa encode ulang: jumlah frame sama persis dengan jumlah frame klip.
	if got, want := len(videoPTS(t, ctx, tools, out)), 36+60+48; got != want {
		t.Errorf("jumlah frame = %d, ingin %d", got, want)
	}
	if l := leftovers(t, filepath.Dir(out)); len(l) > 0 {
		t.Errorf("file sementara tertinggal: %v", l)
	}

	// moov di depan (+faststart) supaya browser bisa memutar sebelum
	// seluruh file terunduh.
	if !faststart(t, out) {
		t.Errorf("atom moov tidak berada sebelum mdat")
	}
}

// faststart memeriksa urutan atom tingkat atas MP4: moov harus sebelum mdat.
func faststart(t *testing.T, path string) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off+8 <= len(b); {
		size := int(uint32(b[off])<<24 | uint32(b[off+1])<<16 | uint32(b[off+2])<<8 | uint32(b[off+3]))
		switch string(b[off+4 : off+8]) {
		case "moov":
			return true
		case "mdat":
			return false
		}
		if size < 8 {
			return false
		}
		off += size
	}
	return false
}

func TestPreviewFailureCleansUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tools := previewTools(t, ctx)
	dir := t.TempDir()
	clips := normalizedClips(t, ctx, tools, dir, []string{"1"})

	cache := filepath.Join(dir, "previews")
	out := filepath.Join(cache, "abc.mp4")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte("pratinjau lama"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Input kedua tidak ada: ffmpeg gagal, file sementara harus hilang dan
	// file lama tidak tersentuh.
	missing := filepath.Join(dir, "tidak-ada.mp4")
	if err := tools.Preview(ctx, []string{clips[0], missing}, out); err == nil {
		t.Fatal("Preview dengan input hilang harus gagal")
	}
	if l := leftovers(t, cache); len(l) > 0 {
		t.Errorf("file sementara tertinggal setelah gagal: %v", l)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "pratinjau lama" {
		t.Errorf("file pratinjau lama berubah: %q, %v", b, err)
	}

	// File rusak lolos pemeriksaan awal; ffmpeg harus gagal (-xerror), bukan
	// menghasilkan pratinjau terpotong.
	broken := filepath.Join(dir, "rusak.mp4")
	if err := os.WriteFile(broken, []byte(strings.Repeat("bukan video ", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tools.Preview(ctx, []string{clips[0], broken}, out); err == nil {
		t.Fatal("Preview dengan klip rusak harus gagal")
	}
	if l := leftovers(t, cache); len(l) > 0 {
		t.Errorf("file sementara tertinggal setelah ffmpeg gagal: %v", l)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "pratinjau lama" {
		t.Errorf("file pratinjau lama berubah: %q, %v", b, err)
	}

	// Concat langsung dengan input hilang juga harus gagal: tanpa -xerror
	// ffmpeg keluar 0 dengan hasil terpotong.
	if err := tools.Concat(ctx, []string{clips[0], missing}, filepath.Join(dir, "concat.mp4")); err == nil {
		t.Error("Concat dengan input hilang harus gagal")
	}

	// ctx yang sudah dibatalkan: tidak ada file baru maupun sisa.
	cctx, ccancel := context.WithCancel(ctx)
	ccancel()
	out2 := filepath.Join(cache, "def.mp4")
	if err := tools.Preview(cctx, clips, out2); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, ingin context.Canceled", err)
	}
	if _, err := os.Stat(out2); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pratinjau tidak boleh ada setelah dibatalkan: %v", err)
	}
	if l := leftovers(t, cache); len(l) > 0 {
		t.Errorf("file sementara tertinggal setelah dibatalkan: %v", l)
	}

	if err := tools.Preview(ctx, nil, out2); err == nil {
		t.Error("Preview tanpa input harus gagal")
	}
}

// Helper cache pratinjau di storage.Layout diuji di sini karena paket
// storage belum punya berkas tes dan helper ini hanya dipakai untuk Preview.
func TestPreviewLayout(t *testing.T) {
	root := t.TempDir()
	l := storage.Layout{Root: root}

	mt := time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC)
	clips := []storage.PreviewClip{{ID: 3, Size: 1000, ModTime: mt}, {ID: 9, Size: 2000, ModTime: mt}}
	raw := `H1-B2-C1/../../x`
	key := storage.PreviewInputKey(raw, clips)
	p := l.PreviewFile(5, key)
	if filepath.Dir(p) != l.PreviewDir(5) || l.PreviewDir(5) != filepath.Join(root, "projects", "5", "previews") {
		t.Fatalf("path pratinjau di luar folder proyek: %s", p)
	}
	name := filepath.Base(p)
	if len(name) != 16+len(".mp4") || strings.Trim(strings.TrimSuffix(name, ".mp4"), "0123456789abcdef") != "" {
		t.Errorf("nama file pratinjau = %q, ingin 16 hex + .mp4", name)
	}
	if strings.Contains(p, "H1") || strings.Contains(p, "..") {
		t.Errorf("nama file memuat input mentah: %s", p)
	}
	if l.PreviewFile(5, key) != p {
		t.Error("PreviewFile harus deterministik")
	}

	// Normalisasi ulang (ukuran atau waktu ubah berubah) menghasilkan nama baru.
	changed := []storage.PreviewClip{clips[0], {ID: 9, Size: 2000, ModTime: mt.Add(time.Nanosecond)}}
	if l.PreviewFile(5, storage.PreviewInputKey(raw, changed)) == p {
		t.Error("waktu ubah klip berubah tetapi nama pratinjau sama")
	}
	resized := []storage.PreviewClip{clips[0], {ID: 9, Size: 2001, ModTime: mt}}
	if l.PreviewFile(5, storage.PreviewInputKey(raw, resized)) == p {
		t.Error("ukuran klip berubah tetapi nama pratinjau sama")
	}
	if l.PreviewFile(5, storage.PreviewInputKey("H1-B2-C2", clips)) == p {
		t.Error("combo berbeda tetapi nama pratinjau sama")
	}

	// PrunePreviews: sisakan 2 file terbaru, file selain .mp4 tidak disentuh.
	dir := l.PreviewDir(5)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	for i, n := range []string{"a.mp4", "b.mp4", "c.mp4", "d.mp4"} {
		f := filepath.Join(dir, n)
		if err := os.WriteFile(f, []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
		// b paling baru diakses walau dibuat lebih awal.
		at := base.Add(time.Duration(i) * time.Minute)
		if n == "b.mp4" {
			at = base.Add(time.Hour)
		}
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "x.mp4.123.tmp"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "concat-55.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := l.PrunePreviews(5, 2)
	if err != nil || n != 2 {
		t.Fatalf("PrunePreviews = %d, %v; ingin 2, nil", n, err)
	}
	for name, want := range map[string]bool{"a.mp4": false, "b.mp4": true, "c.mp4": false, "d.mp4": true, "x.mp4.123.tmp": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if (err == nil) != want {
			t.Errorf("%s ada = %v, ingin %v", name, err == nil, want)
		}
	}
	if n, err := l.PrunePreviews(99, 2); n != 0 || err != nil {
		t.Errorf("proyek tanpa cache: %d, %v", n, err)
	}

	// RemoveTemps: hanya .tmp dan concat-*.txt, di semua proyek.
	other := l.PreviewDir(6)
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "y.mp4.9.tmp"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(l.ProjectDir(8), "clips"), 0o755); err != nil {
		t.Fatal(err) // proyek tanpa folder previews tidak boleh membuat error
	}
	n, err = l.RemoveTemps()
	if err != nil || n != 3 {
		t.Fatalf("RemoveTemps = %d, %v; ingin 3, nil", n, err)
	}
	if l := leftovers(t, dir); len(l) > 0 {
		t.Errorf("sisa file sementara: %v", l)
	}
	if _, err := os.Stat(filepath.Join(dir, "d.mp4")); err != nil {
		t.Errorf("pratinjau jadi ikut terhapus: %v", err)
	}
	if n, err := (storage.Layout{Root: filepath.Join(root, "kosong")}).RemoveTemps(); n != 0 || err != nil {
		t.Errorf("folder data kosong: %d, %v", n, err)
	}

	// RemovePreviews menghapus seluruh cache proyek, idempoten.
	if err := l.RemovePreviews(5); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("folder pratinjau masih ada: %v", err)
	}
	if err := l.RemovePreviews(5); err != nil {
		t.Errorf("RemovePreviews kedua: %v", err)
	}
}
