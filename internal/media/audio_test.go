package media

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestQuietSpans(t *testing.T) {
	voiced := synthPCM(1, 4, 0.6)
	tests := []struct {
		name string
		pcm  []int16
		span Window
		want bool
	}{
		{"jeda di awal", voiced, Window{0, 1}, true},
		{"jeda di akhir", voiced, Window{5, 5.6}, true},
		{"suara di tengah", voiced, Window{2, 3}, false},
		{"lewat satu frame 30 fps", voiced, Window{0, 1 + 1.0/30}, true},
		{"lewat satu frame 24 fps", voiced, Window{0, 1 + 1.0/24}, true},
		{"lewat 0,1 dtk", voiced, Window{0, 1.1}, false},
		{"pendek dan bersuara", voiced, Window{2, 2.04}, false},
		{"pendek dan senyap", voiced, Window{0.2, 0.24}, true},
		{"setelah audio habis", voiced, Window{5.6, 6.5}, true},
		{"klip senyap seluruhnya", synthPCM(5, 0, 0), Window{0, 1}, true},
	}
	for _, tt := range tests {
		got, err := quietSpans(tt.pcm, analysisRate, []Window{tt.span})
		if err != nil || len(got) != 1 || got[0] != tt.want {
			t.Errorf("%s: quietSpans = %v, %v; ingin %v", tt.name, got, err, tt.want)
		}
	}

	got, err := quietSpans(voiced, analysisRate, []Window{{0, 1}, {4, 5}})
	if err != nil || len(got) != 2 || !got[0] || got[1] {
		t.Errorf("dua bagian: %v, %v; ingin [true false]", got, err)
	}

	for name, tt := range map[string]struct {
		pcm  []int16
		span Window
	}{
		"tanpa sampel":    {nil, Window{0, 1}},
		"audio 0,1 dtk":   {synthPCM(0.1, 0, 0), Window{0, 1}},
		"bagian kosong":   {voiced, Window{1, 1}},
		"bagian 5 ms":     {voiced, Window{1, 1.005}},
		"bagian terbalik": {voiced, Window{2, 1}},
	} {
		if got, err := quietSpans(tt.pcm, analysisRate, []Window{tt.span}); err == nil {
			t.Errorf("%s: quietSpans = %v tanpa error", name, got)
		}
	}
}

func TestQuietSpansWithFFmpeg(t *testing.T) {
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
	build := func(name string, args ...string) string {
		t.Helper()
		in := filepath.Join(dir, name)
		full := append([]string{"-hide_banner", "-v", "error", "-y"}, args...)
		full = append(full, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", in)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, full...).CombinedOutput(); err != nil {
			t.Fatalf("membuat %s: %v\n%s", name, err, out)
		}
		return in
	}
	const black = "color=c=black:s=320x240:r=30:d=0.6[b];testsrc2=s=320x240:r=30:d=2.4[g];[b][g]concat=n=2:v=1:a=0[v]"

	in := build("senyap.mp4", "-filter_complex", black+";sine=f=300:r=48000:d=2.4,adelay=600:all=1[a]",
		"-map", "[v]", "-map", "[a]", "-c:a", "aac")
	info, err := tools.EdgeTimes(ctx, in, 3)
	if err != nil || info.BlackEnd == nil {
		t.Fatalf("EdgeTimes = %v, %v; ingin awal hitam", deref(info.BlackEnd), err)
	}
	got, err := tools.QuietSpans(ctx, in, []Window{{0, *info.BlackEnd + 1.0/30}, {2, 3}})
	if err != nil || len(got) != 2 || !got[0] || got[1] {
		t.Errorf("awal hitam senyap: %v, %v; ingin [true false]", got, err)
	}

	in = build("bersuara.mp4", "-filter_complex", black+";sine=f=300:r=48000:d=3[a]",
		"-map", "[v]", "-map", "[a]", "-c:a", "aac")
	if got, err := tools.QuietSpans(ctx, in, []Window{{0, 0.6}}); err != nil || len(got) != 1 || got[0] {
		t.Errorf("awal hitam bersuara: %v, %v; ingin [false]", got, err)
	}

	in = build("tanpa-audio.mp4", "-filter_complex", black, "-map", "[v]")
	if got, err := tools.QuietSpans(ctx, in, []Window{{0, 0.6}}); err == nil {
		t.Errorf("klip tanpa audio: %v tanpa error", got)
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

// TestPlanWithOptionsFFmpeg memeriksa jendela manual dan tambahan penguatan
// PlanWith pada klip lavfi 5 detik.
func TestPlanWithOptionsFFmpeg(t *testing.T) {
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
	makeClip := func(name string, audio bool) (string, Probe) {
		t.Helper()
		in := filepath.Join(dir, name)
		args := []string{"-hide_banner", "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=320x240:rate=30:duration=5"}
		if audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=5")
		}
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p")
		if audio {
			args = append(args, "-c:a", "aac")
		}
		args = append(args, in)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("membuat %s: %v\n%s", name, err, out)
		}
		p, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return in, p
	}
	in, p := makeClip("suara.mp4", true)

	plan, err := tools.PlanWith(ctx, in, p, PlanOptions{Window: &Window{Start: 1, End: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Start != 1 || plan.Duration != 2 {
		t.Errorf("Window{1,3}: Start %.3f Duration %.3f; ingin 1 dan 2", plan.Start, plan.Duration)
	}
	if plan.LoudnessLUFS == nil {
		t.Errorf("Window{1,3}: kenyaringan tidak terukur")
	}

	_, err = tools.PlanWith(ctx, in, p, PlanOptions{Window: &Window{Start: 0, End: 0.5}})
	if err == nil || !strings.Contains(err.Error(), "terlalu pendek") {
		t.Errorf("Window{0,0.5}: err = %v; ingin galat terlalu pendek", err)
	} else if strings.Contains(err.Error(), in) || strings.Contains(err.Error(), dir) {
		t.Errorf("galat memuat path input: %v", err)
	}

	plan, err = tools.PlanWith(ctx, in, p, PlanOptions{Window: &Window{Start: 1.5}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Start != 1.5 || math.Abs(plan.Duration-round3(p.Duration-1.5)) > 1e-9 {
		t.Errorf("Window{End:0}: Start %.3f Duration %.3f; ingin sampai akhir (%.3f)", plan.Start, plan.Duration, p.Duration-1.5)
	}

	// Penguatan tambahan: +3 ditambahkan, -20 dibatasi -12.
	base, err := tools.PlanWith(ctx, in, p, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ extra, want float64 }{{3, 3}, {-20, MinExtraGainDB}, {20, MaxExtraGainDB}} {
		got, err := tools.PlanWith(ctx, in, p, PlanOptions{ExtraGainDB: tt.extra})
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(got.GainDB-(base.GainDB+tt.want)) > 0.011 {
			t.Errorf("ExtraGainDB %v: GainDB %.2f; ingin %.2f", tt.extra, got.GainDB, base.GainDB+tt.want)
		}
		if got.LoudnessLUFS == nil || base.LoudnessLUFS == nil || *got.LoudnessLUFS != *base.LoudnessLUFS {
			t.Errorf("ExtraGainDB %v: LoudnessLUFS harus tetap sebelum penguatan", tt.extra)
		}
	}

	// Plan(…, trim) identik dengan PlanWith(…, {TrimSilence: trim}).
	for _, trim := range []bool{true, false} {
		a, err := tools.Plan(ctx, in, p, trim)
		if err != nil {
			t.Fatal(err)
		}
		b, err := tools.PlanWith(ctx, in, p, PlanOptions{TrimSilence: trim})
		if err != nil {
			t.Fatal(err)
		}
		if a.Start != b.Start || a.Duration != b.Duration || a.GainDB != b.GainDB ||
			(a.LoudnessLUFS == nil) != (b.LoudnessLUFS == nil) ||
			(a.LoudnessLUFS != nil && *a.LoudnessLUFS != *b.LoudnessLUFS) {
			t.Errorf("trim=%v: Plan %+v ≠ PlanWith %+v", trim, a, b)
		}
	}

	// Klip tanpa audio: jendela tetap berlaku, tanpa penguatan.
	silentIn, sp := makeClip("bisu.mp4", false)
	plan, err = tools.PlanWith(ctx, silentIn, sp, PlanOptions{Window: &Window{Start: 1, End: 3}, ExtraGainDB: 3})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Start != 1 || plan.Duration != 2 || plan.GainDB != 0 || plan.LoudnessLUFS != nil {
		t.Errorf("tanpa audio: %+v; ingin Start 1, Duration 2, GainDB 0", plan)
	}
}
