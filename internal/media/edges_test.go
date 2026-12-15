package media

import (
	"context"
	"errors"
	"math"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestParseBlackEnd(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
		want   float64
		ok     bool
	}{
		{"hitam di awal", "[blackdetect @ 0x1] black_start:0 black_end:0.52 black_duration:0.52", 0.52, true},
		{"hitam tidak di awal", "[blackdetect @ 0x1] black_start:0.3 black_end:0.9 black_duration:0.6", 0, false},
		{"dua kejadian", "[blackdetect @ 0x1] black_start:0.5 black_end:0.8 black_duration:0.3\n" +
			"[blackdetect @ 0x1] black_start:0.04 black_end:1.2 black_duration:1.16", 1.2, true},
		{"tanpa black_end", "[blackdetect @ 0x1] black_start:0", math.Inf(1), true},
		{"kosong", "", 0, false},
	}
	for _, tt := range tests {
		got, ok := parseBlackEnd([]byte(tt.stderr))
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("%s: parseBlackEnd = %v, %v; ingin %v, %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}

func TestBlackEdge(t *testing.T) {
	// black_start tanpa pasangan: hitam sampai ujung jendela → dibatasi dan BlackCapped.
	end, capped := blackEdge([]byte("black_start:0"), 10)
	if end == nil || *end != edgeWindow || !capped {
		t.Errorf("tanpa black_end = %v, %v; ingin %v, true", deref(end), capped, edgeWindow)
	}
	// Klip lebih pendek dari jendela: batasnya durasi klip.
	end, capped = blackEdge([]byte("black_start:0"), 2)
	if end == nil || *end != 2 || !capped {
		t.Errorf("klip 2 dtk = %v, %v; ingin 2, true", deref(end), capped)
	}
	end, capped = blackEdge([]byte("black_start:0 black_end:0.52"), 10)
	if end == nil || *end != 0.52 || capped {
		t.Errorf("hitam pendek = %v, %v; ingin 0.52, false", deref(end), capped)
	}
	end, capped = blackEdge([]byte("black_start:0 black_end:2.95"), 10)
	if end == nil || *end != edgeWindow || !capped {
		t.Errorf("hitam hampir 3 dtk = %v, %v; ingin 3, true", deref(end), capped)
	}
	if end, capped = blackEdge(nil, 10); end != nil || capped {
		t.Errorf("kosong = %v, %v; ingin nil", deref(end), capped)
	}
}

func TestParseFreezeStart(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
		want   float64
		ok     bool
	}{
		{"start saja", "lavfi.freezedetect.freeze_start: 4.2", 4.2, true},
		{"start lalu end", "lavfi.freezedetect.freeze_start: 1\nlavfi.freezedetect.freeze_duration: 1\nlavfi.freezedetect.freeze_end: 2", 0, false},
		{"start, end, start", "freeze_start: 1\nfreeze_end: 2\nfreeze_start: 4.5", 4.5, true},
		{"kosong", "", 0, false},
	}
	for _, tt := range tests {
		got, ok := parseFreezeStart([]byte(tt.stderr))
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("%s: parseFreezeStart = %v, %v; ingin %v, %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}

	// Nilai di luar [0, dur] dibuang.
	if got := freezeEdge([]byte("freeze_start: 6.5"), 5); got != nil {
		t.Errorf("freeze_start > dur = %v; ingin nil", *got)
	}
	if got := freezeEdge([]byte("freeze_start: 4.5"), 5); got == nil || *got != 4.5 {
		t.Errorf("freeze_start dalam durasi = %v; ingin 4.5", deref(got))
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestEdgeTimesWithFFmpeg mengukur tepi visual pada klip lavfi sungguhan.
func TestEdgeTimesWithFFmpeg(t *testing.T) {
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

	measure := func(name string, args ...string) (EdgeInfo, float64) {
		t.Helper()
		in := filepath.Join(dir, name)
		full := append([]string{"-hide_banner", "-v", "error", "-y"}, args...)
		full = append(full, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", in)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, full...).CombinedOutput(); err != nil {
			t.Fatalf("membuat %s: %v\n%s", name, err, out)
		}
		p, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		info, err := tools.EdgeTimes(ctx, in, p.Duration)
		if err != nil {
			t.Fatalf("EdgeTimes %s: %v", name, err)
		}
		return info, p.Duration
	}

	// Hitam 0,5 dtk lalu gambar bergerak 2 dtk.
	info, _ := measure("hitam.mp4",
		"-f", "lavfi", "-i", "color=c=black:s=320x240:r=30:d=0.5",
		"-f", "lavfi", "-i", "testsrc2=s=320x240:r=30:d=2",
		"-filter_complex", "[0:v][1:v]concat=n=2:v=1:a=0[v]", "-map", "[v]")
	if info.BlackEnd == nil || math.Abs(*info.BlackEnd-0.5) > 0.05 || info.BlackCapped {
		t.Errorf("hitam 0,5 dtk: BlackEnd = %v, capped %v; ingin ≈ 0.5", deref(info.BlackEnd), info.BlackCapped)
	}
	if info.FreezeStart != nil {
		t.Errorf("hitam 0,5 dtk: FreezeStart = %v; ingin nil", *info.FreezeStart)
	}

	// Gambar bergerak 2 dtk lalu frame terakhir diulang 1 dtk.
	info, dur := measure("beku.mp4",
		"-f", "lavfi", "-i", "testsrc2=s=320x240:r=30:d=2",
		"-vf", "tpad=stop_mode=clone:stop_duration=1")
	if info.FreezeStart == nil || math.Abs(*info.FreezeStart-(dur-1)) > 0.1 {
		t.Errorf("beku 1 dtk (dur %.3f): FreezeStart = %v; ingin ≈ %.3f", dur, deref(info.FreezeStart), dur-1)
	}
	if info.BlackEnd != nil {
		t.Errorf("beku: BlackEnd = %v; ingin nil", *info.BlackEnd)
	}

	// Hitam 4 dtk: pengukuran dibatasi jendela 3 dtk.
	info, _ = measure("hitam4.mp4", "-f", "lavfi", "-i", "color=c=black:s=320x240:r=30:d=4")
	if info.BlackEnd == nil || *info.BlackEnd != edgeWindow || !info.BlackCapped {
		t.Errorf("hitam 4 dtk: BlackEnd = %v, capped %v; ingin 3, true", deref(info.BlackEnd), info.BlackCapped)
	}

	if _, err := tools.EdgeTimes(ctx, filepath.Join(dir, "hitam.mp4"), 0); !errors.Is(err, errNoDuration) {
		t.Errorf("dur 0: err = %v; ingin errNoDuration", err)
	}
}
