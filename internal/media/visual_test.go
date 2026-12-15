package media

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseBlackStart(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
		want   bool
	}{
		{"hitam di awal", "[Parsed_blackdetect_0 @ 0x1] black_start:0 black_end:0.4 black_duration:0.4\n", true},
		{"hitam hampir di awal", "[Parsed_blackdetect_0 @ 0x1] black_start:0.033 black_end:0.4 black_duration:0.367\n", true},
		{"hitam di tengah", "[Parsed_blackdetect_0 @ 0x1] black_start:0.6 black_end:0.9 black_duration:0.3\n", false},
		{"kedua di awal", "black_start:0.6 black_end:0.7\nblack_start:0 black_end:0.2\n", true},
		{"spasi setelah titik dua", "black_start: 0 black_end: 0.2", true},
		{"kosong", "", false},
		{"log lain", "Stream #0:0: Video: h264\n", false},
	}
	for _, tt := range tests {
		if got := parseBlackStart([]byte(tt.stderr)); got != tt.want {
			t.Errorf("%s: parseBlackStart = %v, ingin %v", tt.name, got, tt.want)
		}
	}
}

func TestParseFrozenEnd(t *testing.T) {
	const (
		start = "[freezedetect @ 0x1] lavfi.freezedetect.freeze_start: 0.4\n"
		dur   = "[freezedetect @ 0x1] lavfi.freezedetect.freeze_duration: 0.6\n"
		end   = "[freezedetect @ 0x1] lavfi.freezedetect.freeze_end: 1\n"
	)
	tests := []struct {
		name   string
		stderr string
		want   bool
	}{
		{"start tanpa end", start, true},
		{"start lalu end", start + dur + end, false},
		{"start-end-start", start + dur + end + start, true},
		{"kosong", "", false},
		{"hanya durasi", dur, false},
	}
	for _, tt := range tests {
		if got := parseFrozenEnd([]byte(tt.stderr)); got != tt.want {
			t.Errorf("%s: parseFrozenEnd = %v, ingin %v", tt.name, got, tt.want)
		}
	}
}

func TestCardArgs(t *testing.T) {
	args, err := cardArgs("in.mp4", 10, "out.card.jpg.tmp")
	if err != nil {
		t.Fatal(err)
	}
	var seeks []string
	for i, a := range args {
		if a == "-ss" {
			seeks = append(seeks, args[i+1])
			if args[i+2] != "-i" || args[i+3] != "in.mp4" {
				t.Errorf("-ss %s tidak diikuti -i in.mp4: %v", args[i+1], args[i+2:i+4])
			}
		}
	}
	if want := []string{"1.200", "3.700", "6.200", "8.700"}; !slices.Equal(seeks, want) {
		t.Errorf("titik frame = %v, ingin %v", seeks, want)
	}
	i := slices.Index(args, "-filter_complex")
	if i < 0 || !strings.Contains(args[i+1], "xstack=inputs=4:layout=0_0|w0_0|0_h0|w0_h0[g]") ||
		strings.Count(args[i+1], "scale=256:-2,setsar=1") != 4 {
		t.Errorf("filter kartu salah: %v", args)
	}
	if args[len(args)-1] != "out.card.jpg.tmp" {
		t.Errorf("argumen terakhir = %q, ingin path keluaran", args[len(args)-1])
	}

	for _, d := range []float64{0, -1} {
		if _, err := cardArgs("in.mp4", d, "out.jpg"); !errors.Is(err, errNoDuration) {
			t.Errorf("durasi %v: err = %v, ingin errNoDuration", d, err)
		}
	}
}

func TestVisualRejectsUnknownDuration(t *testing.T) {
	// ffmpeg tidak pernah dijalankan karena durasi diperiksa lebih dulu.
	tools := Tools{FFmpeg: filepath.Join(t.TempDir(), "tidak-ada")}
	ctx := context.Background()
	if err := tools.MakeCard(ctx, "in.mp4", 0, "out.jpg"); err == nil || err.Error() != "durasi klip tidak diketahui" {
		t.Errorf("MakeCard: err = %v", err)
	}
	if _, err := tools.CheckVisual(ctx, "in.mp4", -2); err == nil || err.Error() != "durasi klip tidak diketahui" {
		t.Errorf("CheckVisual: err = %v", err)
	}
}

// TestVisualWithFFmpeg membuat klip berawal hitam, berakhir beku, dan biasa
// dengan ffmpeg sungguhan, lalu memeriksa detektor dan kartu 2x2.
func TestVisualWithFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tools, err := FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	dir := t.TempDir()

	const size = "360x640"
	type clip struct {
		name   string
		args   []string
		black  bool
		frozen bool
	}
	clips := []clip{
		{
			name: "hitam",
			args: []string{"-f", "lavfi", "-i", "color=black:size=" + size + ":rate=30:d=0.5",
				"-f", "lavfi", "-i", "testsrc=size=" + size + ":rate=30:d=2",
				"-filter_complex", "[0:v][1:v]concat=n=2:v=1:a=0"},
			black: true,
		},
		{
			name: "beku",
			args: []string{"-f", "lavfi", "-i", "testsrc=size=" + size + ":rate=30:d=2",
				"-vf", "tpad=stop_mode=clone:stop_duration=1"},
			frozen: true,
		},
		{
			name: "biasa",
			args: []string{"-f", "lavfi", "-i", "testsrc=size=" + size + ":rate=30:d=2.5"},
		},
	}
	for _, c := range clips {
		in := filepath.Join(dir, c.name+".mp4")
		args := append([]string{"-hide_banner", "-v", "error", "-y"}, c.args...)
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", in)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("membuat klip %s: %v\n%s", c.name, err, out)
		}
		p, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatalf("probe %s: %v", c.name, err)
		}

		got, err := tools.CheckVisual(ctx, in, p.Duration)
		if err != nil {
			t.Fatalf("CheckVisual %s: %v", c.name, err)
		}
		if want := (VisualCheck{BlackStart: c.black, FrozenEnd: c.frozen}); got != want {
			t.Errorf("CheckVisual %s = %+v, ingin %+v", c.name, got, want)
		}

		// Nama berakhiran .tmp seperti yang dipakai worker sebelum rename.
		card := filepath.Join(dir, c.name+".card.jpg.tmp")
		if err := tools.MakeCard(ctx, in, p.Duration, card); err != nil {
			t.Fatalf("MakeCard %s: %v", c.name, err)
		}
		data, err := os.ReadFile(card)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(data, []byte{0xFF, 0xD8}) {
			t.Errorf("kartu %s bukan JPEG: % x", c.name, data[:min(4, len(data))])
		}
		out, err := run(ctx, tools.FFprobe, "-v", "error", "-select_streams", "v:0",
			"-show_entries", "stream=codec_name,width,height", "-of", "csv=p=0", card)
		if err != nil {
			t.Fatal(err)
		}
		// 360x640 → sel 256x456 → kartu 512x912.
		if s := strings.TrimSpace(string(out)); s != "mjpeg,512,912" {
			t.Errorf("kartu %s = %q, ingin mjpeg,512,912", c.name, s)
		}
	}

	// File yang tidak ada: error ffmpeg dibungkus nama detektornya.
	if _, err := tools.CheckVisual(ctx, filepath.Join(dir, "hilang.mp4"), 2); err == nil ||
		!strings.HasPrefix(err.Error(), "blackdetect gagal: ") {
		t.Errorf("CheckVisual file hilang: err = %v", err)
	}
	if err := tools.MakeCard(ctx, filepath.Join(dir, "hilang.mp4"), 2, filepath.Join(dir, "x.jpg")); err == nil {
		t.Error("MakeCard file hilang: ingin error")
	}
}
