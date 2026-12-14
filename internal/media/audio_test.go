package media

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// synthPCM membuat audio mono 8 kHz: noise pelan selama lead detik, nada
// 440 Hz selama tone detik, lalu noise pelan lagi selama trail detik.
func synthPCM(lead, tone, trail float64) []int16 {
	const rate = analysisRate
	n := int((lead + tone + trail) * rate)
	pcm := make([]int16, n)
	seed := uint32(1)
	for i := range pcm {
		t := float64(i) / rate
		seed = seed*1664525 + 1013904223
		noise := float64(int32(seed)>>20) / 64 // ±32: kira-kira -60 dBFS
		v := noise
		if t >= lead && t < lead+tone {
			v += 8000 * math.Sin(2*math.Pi*440*t)
		}
		pcm[i] = int16(v)
	}
	return pcm
}

func TestDetectEdgeSilence(t *testing.T) {
	tests := []struct {
		name                string
		lead, tone, trail   float64
		duration            float64 // 0 = panjang audio
		wantLead, wantTrail float64
	}{
		{"jeda di kedua sisi", 0.8, 4, 0.6, 0, 0.65, 0.45},
		{"jeda pendek dibiarkan", 0.2, 4, 0.5, 0, 0, 0.35},
		{"tanpa jeda", 0, 4, 0, 0, 0, 0},
		// Video lebih panjang dari audio: sisa video setelah audio habis
		// ikut dihitung sebagai jeda di akhir.
		{"audio lebih pendek dari video", 0, 4, 0, 4.5, 0, 0.35},
		// Terlalu banyak yang dipangkas (> 25%): jangan pangkas apa pun.
		{"jeda terlalu panjang", 2, 3, 0.5, 0, 0, 0},
		// Sisa klip harus minimal 1 detik.
		{"klip pendek", 0.4, 0.8, 0, 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dur := tt.duration
			if dur == 0 {
				dur = tt.lead + tt.tone + tt.trail
			}
			lead, trail := DetectEdgeSilence(synthPCM(tt.lead, tt.tone, tt.trail), analysisRate, dur)
			if math.Abs(lead-tt.wantLead) > 0.021 || math.Abs(trail-tt.wantTrail) > 0.021 {
				t.Errorf("DetectEdgeSilence = %.3f, %.3f; ingin %.2f, %.2f", lead, trail, tt.wantLead, tt.wantTrail)
			}
		})
	}

	// Klip yang seluruhnya senyap (atau hanya noise) tidak dipangkas.
	if lead, trail := DetectEdgeSilence(synthPCM(5, 0, 0), analysisRate, 5); lead != 0 || trail != 0 {
		t.Errorf("klip senyap dipangkas: %.3f, %.3f", lead, trail)
	}
	if lead, trail := DetectEdgeSilence(nil, analysisRate, 5); lead != 0 || trail != 0 {
		t.Errorf("audio kosong dipangkas: %.3f, %.3f", lead, trail)
	}
}

func TestGainFor(t *testing.T) {
	tests := []struct {
		lufs, gain float64
		measured   bool
	}{
		{-20, 6, true},
		{-14, 0, true},
		{-8.5, -5.5, true},
		{-40, maxGainUpDB, true},     // klip pelan: penguatan dibatasi
		{20, maxGainDownDB, true},    // tidak realistis, tetap dibatasi
		{-60, 0, true},               // hampir senyap: jangan kuatkan noise
		{math.Inf(-1), 0, false},     // senyap total
		{math.NaN(), 0, false},       // pengukuran gagal
		{-23.456, 9.46, true},        // dibulatkan ke 0,01 dB
		{-14.001, 0, true},           // -0,001 dibulatkan ke 0
		{-28.999, maxGainUpDB, true}, // 14,999 → 15
	}
	for _, tt := range tests {
		gain, measured := gainFor(tt.lufs)
		if math.Abs(gain-tt.gain) > 1e-9 || (measured != nil) != tt.measured {
			t.Errorf("gainFor(%v) = %v, %v; ingin %v, terukur=%v", tt.lufs, gain, measured, tt.gain, tt.measured)
		}
	}
}

func TestParseLoudnorm(t *testing.T) {
	log := []byte(`[Parsed_loudnorm_1 @ 0x1]
{
	"input_i" : "-23.71",
	"input_tp" : "-6.02",
	"input_lra" : "1.10",
	"input_thresh" : "-33.73"
}
`)
	if v, err := parseLoudnorm(log); err != nil || v != -23.71 {
		t.Errorf("parseLoudnorm = %v, %v; ingin -23.71", v, err)
	}
	if v, err := parseLoudnorm([]byte(`{"input_i" : "-inf"}`)); err != nil || !math.IsInf(v, -1) {
		t.Errorf("-inf: %v, %v", v, err)
	}
	for _, bad := range []string{"", "tidak ada json", `{"input_i" : "abc"}`, `{"input_i"`} {
		if _, err := parseLoudnorm([]byte(bad)); err == nil {
			t.Errorf("parseLoudnorm(%q) harus error", bad)
		}
	}
}

// TestPlanWithFFmpeg memeriksa Plan pada file sungguhan: jeda senyap
// 0,6 detik di awal dan akhir dipangkas (menyisakan 0,15 detik), dan
// hasil Normalize sepanjang bagian yang dipakai.
func TestPlanWithFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tools, err := FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "jeda.mp4")
	if out, err := exec.CommandContext(ctx, tools.FFmpeg, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=5.2",
		"-f", "lavfi", "-i", "aevalsrc=if(between(t\\,0.6\\,4.6)\\,0.3*sin(2*PI*440*t)\\,0):s=44100:d=5.2",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac", in).CombinedOutput(); err != nil {
		t.Fatalf("membuat klip contoh: %v\n%s", err, out)
	}
	p, err := tools.Probe(ctx, in)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := tools.Plan(ctx, in, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(plan.Start-0.45) > 0.05 || math.Abs(plan.TrimEnd(p.Duration)-0.45) > 0.08 {
		t.Errorf("pemangkasan = %.3f di awal, %.3f di akhir; ingin ≈ 0.45 dan 0.45", plan.Start, plan.TrimEnd(p.Duration))
	}
	// Nada 0,3 amplitudo ≈ -13,5 LUFS: penguatan kecil saja.
	if plan.LoudnessLUFS == nil || math.Abs(*plan.LoudnessLUFS-(-13.5)) > 2 || math.Abs(plan.GainDB) > 2 {
		t.Errorf("kenyaringan = %v, gain %.2f", plan.LoudnessLUFS, plan.GainDB)
	}

	off, err := tools.Plan(ctx, in, p, false)
	if err != nil {
		t.Fatal(err)
	}
	if off.Start != 0 || off.Duration != p.Duration {
		t.Errorf("trimSilence=false tetap memangkas: %+v", off)
	}

	out := filepath.Join(dir, "norm.mp4")
	opts := NormalizeOptions{Width: 180, Height: 320, FPS: 30}
	if err := tools.Normalize(ctx, in, out, p, plan, opts); err != nil {
		t.Fatal(err)
	}
	video, audio := streamDurations(t, ctx, tools, out)
	want := plan.OutputDuration(p.Duration, opts.FPS)
	if math.Abs(video-want) > 0.04 || math.Abs(audio-video) > 0.001 {
		t.Errorf("durasi hasil video %.3f audio %.3f, ingin %.3f", video, audio, want)
	}
}
