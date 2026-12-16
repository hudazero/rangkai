package media

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"rangkai/internal/subtitle"
)

func TestParseProbePhoneVideo(t *testing.T) {
	// Video ponsel: disimpan 1920x1080 dengan rotasi -90 → tampil tegak 1080x1920.
	data := `{
		"streams": [
			{"index": 0, "codec_type": "audio", "codec_name": "aac"},
			{"index": 1, "codec_type": "video", "codec_name": "hevc", "width": 1920, "height": 1080,
			 "avg_frame_rate": "30000/1001", "r_frame_rate": "30/1", "duration": "12.345",
			 "side_data_list": [{"side_data_type": "Display Matrix", "rotation": -90}]},
			{"index": 2, "codec_type": "video", "codec_name": "mjpeg", "width": 300, "height": 300,
			 "disposition": {"attached_pic": 1}}
		],
		"format": {"duration": "12.400"}
	}`
	p, err := parseProbe([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if p.Width != 1080 || p.Height != 1920 || p.Rotation != 270 {
		t.Errorf("ukuran/rotasi = %dx%d rot %d, ingin 1080x1920 rot 270", p.Width, p.Height, p.Rotation)
	}
	if p.VideoIndex != 1 || p.AudioIndex != 0 || !p.HasAudio() {
		t.Errorf("index video/audio = %d/%d", p.VideoIndex, p.AudioIndex)
	}
	if p.FPS != 29.97 || p.Duration != 12.345 || p.VideoCodec != "hevc" {
		t.Errorf("fps/durasi/codec = %v/%v/%v", p.FPS, p.Duration, p.VideoCodec)
	}
}

func TestParseProbeFallbacks(t *testing.T) {
	// Tanpa audio, durasi stream kosong, rotasi dari tag lama.
	data := `{
		"streams": [{"index": 0, "codec_type": "video", "width": 640, "height": 480,
			"avg_frame_rate": "0/0", "r_frame_rate": "25/1", "tags": {"rotate": "180"}}],
		"format": {"duration": "3.5"}
	}`
	p, err := parseProbe([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if p.HasAudio() || p.FPS != 25 || p.Duration != 3.5 || p.Rotation != 180 || p.Width != 640 {
		t.Errorf("hasil tidak sesuai: %+v", p)
	}
}

func TestParseProbeNoVideo(t *testing.T) {
	_, err := parseProbe([]byte(`{"streams": [{"index": 0, "codec_type": "audio"}], "format": {}}`))
	if err != ErrNoVideo {
		t.Fatalf("err = %v, ingin ErrNoVideo", err)
	}
}

func TestNormalizeArgsSilentTrack(t *testing.T) {
	p := Probe{Duration: 4.5, VideoIndex: 0, AudioIndex: -1}
	args, err := normalizeArgs("in.mov", "out.mp4", p, Plan{Duration: p.Duration}, NormalizeOptions{Width: 1080, Height: 1920, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	// 4,5 dtk × 30 fps = 135 frame; 135 × 1600 sampel per frame = 216000.
	for _, want := range []string{
		"anullsrc=r=48000:cl=stereo,apad=whole_len=216000,atrim=end_sample=216000[a]",
		"-map [a]",
		"crop=1080:1920",
		"fps=30",
		"trim=end_frame=135[v]",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argumen tidak memuat %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "alimiter") || strings.Contains(joined, "afade") {
		t.Errorf("klip tanpa audio tidak perlu diolah audionya")
	}
	// Durasi diatur oleh trim/atrim; -t atau input tambahan bisa membuat
	// panjang video dan audio berbeda lagi.
	if slices.Contains(args, "-t") || slices.Contains(args, "lavfi") {
		t.Errorf("argumen tidak boleh memakai -t atau input lavfi:\n%s", joined)
	}
}

func TestTargetLength(t *testing.T) {
	tests := []struct {
		dur             float64
		fps             int
		frames, samples int
	}{
		{2, 25, 50, 96000},
		{1.48, 30, 44, 70400}, // 44,4 frame dibulatkan ke 44
		{1.49, 30, 45, 72000}, // 44,7 frame dibulatkan ke 45
		{0.01, 30, 1, 1600},   // minimal satu frame
		{1, 7, 7, 48000},
		{1.1, 7, 8, 54857}, // 48000/7 tidak bulat: sampel dibulatkan ke bawah
	}
	for _, tt := range tests {
		frames, samples := targetLength(tt.dur, tt.fps)
		if frames != tt.frames || samples != tt.samples {
			t.Errorf("targetLength(%v, %d) = %d, %d; ingin %d, %d", tt.dur, tt.fps, frames, samples, tt.frames, tt.samples)
		}
	}
}

func TestNormalizeArgsWithAudio(t *testing.T) {
	p := Probe{Duration: 2, VideoIndex: 1, AudioIndex: 0}
	args, err := normalizeArgs("in.mp4", "out.mp4", p, Plan{Duration: 2}, NormalizeOptions{Width: 1080, Height: 1080, FPS: 25})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"[0:1]fps=25", "trim=end_frame=50[v]",
		"[0:0]aresample=async=1", "alimiter=limit=0.841", "level=0",
		"apad=whole_len=96000,atrim=end_sample=96000,afade=t=in:ns=720,afade=t=out:start_sample=95280:ns=720[a]",
		"-map [a]",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argumen tidak memuat %q:\n%s", want, joined)
		}
	}
	if slices.Contains(args, "lavfi") {
		t.Errorf("klip dengan audio tidak perlu audio senyap")
	}
	// Tanpa pemangkasan dan penguatan: tidak ada -ss/-t maupun volume.
	if slices.Contains(args, "-ss") || slices.Contains(args, "-t") || strings.Contains(joined, "volume=") {
		t.Errorf("Plan kosong tidak boleh memangkas atau menguatkan:\n%s", joined)
	}
}

func TestNormalizeArgsWithPlan(t *testing.T) {
	p := Probe{Duration: 5, VideoIndex: 0, AudioIndex: 1}
	pl := Plan{Start: 0.65, Duration: 3.9, GainDB: 4.5}
	args, err := normalizeArgs("in.mp4", "out.mp4", p, pl, NormalizeOptions{Width: 720, Height: 1280, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	// Pemangkasan dilakukan dengan seek sebelum -i supaya video dan audio
	// terpotong di titik yang sama.
	if !strings.Contains(joined, "-ss 0.650 -t 3.900 -i in.mp4") {
		t.Errorf("seek tidak sebelum input:\n%s", joined)
	}
	// 3,9 dtk × 30 fps = 117 frame.
	for _, want := range []string{"trim=end_frame=117[v]", "volume=4.50dB,alimiter", "atrim=end_sample=187200"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argumen tidak memuat %q:\n%s", want, joined)
		}
	}
	if got := pl.OutputDuration(p.Duration, 30); math.Abs(got-3.9) > 1e-9 {
		t.Errorf("OutputDuration = %v, ingin 3.9", got)
	}
	if got := pl.TrimEnd(p.Duration); math.Abs(got-0.45) > 1e-9 {
		t.Errorf("TrimEnd = %v, ingin 0.45", got)
	}
	// Klip yang sangat pendek tidak diberi fade (bisa menelan seluruh suara).
	args, _ = normalizeArgs("in.mp4", "out.mp4", Probe{Duration: 0.04, AudioIndex: 1}, Plan{}, NormalizeOptions{Width: 720, Height: 1280, FPS: 30})
	if strings.Contains(strings.Join(args, " "), "afade") {
		t.Error("klip 1 frame tidak boleh diberi afade")
	}
}

func TestNormalizeArgsRejectsBadInput(t *testing.T) {
	if _, err := normalizeArgs("a", "b", Probe{}, Plan{}, NormalizeOptions{Width: 1080, Height: 1920, FPS: 30}); err == nil {
		t.Error("durasi 0 harus ditolak")
	}
	if _, err := normalizeArgs("a", "b", Probe{Duration: 1}, Plan{}, NormalizeOptions{}); err == nil {
		t.Error("ukuran target 0 harus ditolak")
	}
}

func TestConcatList(t *testing.T) {
	got := concatList([]string{`C:\data\it's\1.mp4`, "/data/2.mp4"})
	if !strings.HasPrefix(got, "ffconcat version 1.0\n") {
		t.Fatalf("header salah: %q", got)
	}
	if !strings.Contains(got, `it'\''s/1.mp4'`) {
		t.Errorf("petik tunggal tidak di-escape: %q", got)
	}
	if strings.Contains(got, `\data`) {
		t.Errorf("path harus memakai garis miring maju: %q", got)
	}
}

// TestPipelineWithFFmpeg menjalankan ffmpeg sungguhan: membuat tiga klip
// berbeda ukuran/FPS (salah satunya tanpa audio), menormalisasi, lalu
// menggabungkannya. Dilewati bila ffmpeg tidak terpasang.
func TestPipelineWithFFmpeg(t *testing.T) {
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

	type src struct {
		name     string
		size     string
		rate     int
		duration string
		audio    bool
	}
	sources := []src{
		{"hook.mp4", "1280x720", 25, "1.48", true}, // landscape, harus dipotong; 44,4 frame di 30 fps
		{"body.mp4", "720x1280", 30, "1.5", false}, // tanpa audio
		{"cta.mov", "540x960", 24, "2.5", true},
	}
	opts := NormalizeOptions{Width: 360, Height: 640, FPS: 30}

	var normalized []string
	for _, s := range sources {
		in := filepath.Join(dir, s.name)
		args := []string{"-hide_banner", "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=" + s.size + ":rate=" + strconv.Itoa(s.rate) + ":duration=" + s.duration}
		if s.audio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration="+s.duration)
		}
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p")
		if s.audio {
			args = append(args, "-c:a", "aac", "-ac", "1")
		}
		args = append(args, in)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("membuat klip contoh %s: %v\n%s", s.name, err, out)
		}

		p, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatalf("probe %s: %v", s.name, err)
		}
		if p.HasAudio() != s.audio {
			t.Fatalf("%s: HasAudio = %v, ingin %v", s.name, p.HasAudio(), s.audio)
		}

		out := filepath.Join(dir, "norm-"+s.name+".mp4")
		plan, err := tools.Plan(ctx, in, p, true)
		if err != nil {
			t.Fatalf("plan %s: %v", s.name, err)
		}
		// Sine kontinu tidak punya jeda senyap: tidak boleh ada yang dipangkas.
		if plan.Start != 0 || plan.TrimEnd(p.Duration) != 0 {
			t.Fatalf("plan %s memangkas klip tanpa jeda: %+v", s.name, plan)
		}
		if s.audio && plan.LoudnessLUFS == nil {
			t.Fatalf("plan %s: kenyaringan tidak terukur", s.name)
		}
		if err := tools.Normalize(ctx, in, out, p, plan, opts); err != nil {
			t.Fatalf("normalize %s: %v", s.name, err)
		}
		np, err := tools.Probe(ctx, out)
		if err != nil {
			t.Fatal(err)
		}
		if np.Width != 360 || np.Height != 640 || np.FPS != 30 || !np.HasAudio() {
			t.Fatalf("hasil normalize %s tidak seragam: %+v", s.name, np)
		}
		// Video dan audio harus sama panjang persis (toleransi satu sampel
		// AAC); selisih sekecil apa pun menjadi celah saat concat -c copy.
		if v, a := streamDurations(t, ctx, tools, out); math.Abs(v-a) > 0.001 {
			t.Errorf("normalize %s: durasi video %.4f ≠ audio %.4f", s.name, v, a)
		}
		normalized = append(normalized, out)
	}

	// Klip hook dibakari subtitle: hasilnya harus tetap bisa digabung -c copy
	// tanpa mengubah jumlah frame atau durasi audio.
	ass := filepath.Join(dir, "hook.sub-test.ass")
	assText := "[Script Info]\nScriptType: v4.00+\nPlayResX: 360\nPlayResY: 640\n\n" +
		"[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, OutlineColour, BorderStyle, Outline, Alignment, MarginV\n" +
		"Style: Default,Arial,24,&H00FFFFFF,&H00000000,1,2,2,40\n\n" +
		"[Events]\nFormat: Layer, Start, End, Style, Text\nDialogue: 0,0:00:00.00,0:00:01.20,Default,Halo semuanya\n"
	if err := os.WriteFile(ass, []byte(assText), 0o644); err != nil {
		t.Fatal(err)
	}
	burned := filepath.Join(dir, "hook.sub-test.mp4")
	if err := tools.BurnSubtitles(ctx, normalized[0], ass, burned, opts.FPS); err != nil {
		t.Fatalf("burn subtitle: %v", err)
	}
	if v, a := streamDurations(t, ctx, tools, burned); math.Abs(v-a) > 0.001 {
		t.Errorf("burn: durasi video %.4f ≠ audio %.4f", v, a)
	}
	normalized[0] = burned

	// Audio untuk transkrip: FLAC mono 16 kHz.
	flac := filepath.Join(dir, "cta.stt.flac")
	if err := tools.ExtractAudio(ctx, normalized[2], flac); err != nil {
		t.Fatalf("extract audio: %v", err)
	}
	if out, err := run(ctx, tools.FFprobe, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,sample_rate,channels", "-of", "csv=p=0", flac); err != nil ||
		strings.TrimSpace(string(out)) != "flac,16000,1" {
		t.Errorf("flac = %q, err %v; ingin flac,16000,1", out, err)
	}

	final := filepath.Join(dir, "final.mp4")
	if err := tools.Concat(ctx, normalized, final); err != nil {
		t.Fatalf("concat: %v", err)
	}

	// Hasil gabungan harus CFR: jarak antar frame selalu 1/30 detik, tanpa
	// celah di sambungan klip.
	pts := videoPTS(t, ctx, tools, final)
	for i := 1; i < len(pts); i++ {
		if d := pts[i] - pts[i-1]; d != pts[1]-pts[0] {
			t.Fatalf("jarak frame tidak rata di frame %d: %d, frame pertama %d", i, d, pts[1]-pts[0])
		}
	}
	if want := 44 + 45 + 75; len(pts) != want {
		t.Errorf("jumlah frame = %d, ingin %d", len(pts), want)
	}

	video, audio := streamDurations(t, ctx, tools, final)
	const want = 5.4667 // 44 + 45 + 75 frame di 30 fps
	if math.Abs(video-want) > 0.15 {
		t.Errorf("durasi video = %.3f, ingin ≈ %.1f", video, want)
	}
	// Audio harus sepanjang video: kalau klip tanpa audio dilewati, audio akan
	// 1.5 detik lebih pendek dan bergeser (bug di aplikasi lama).
	if math.Abs(audio-video) > 0.15 {
		t.Errorf("durasi audio %.3f berbeda dari video %.3f", audio, video)
	}
}

// videoPTS mengembalikan timestamp semua frame video, urut naik (paket
// dibaca dalam urutan decode, jadi perlu diurutkan karena ada B-frame).
func videoPTS(t *testing.T, ctx context.Context, tools Tools, path string) []int64 {
	t.Helper()
	out, err := run(ctx, tools.FFprobe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "packet=pts", "-of", "csv=p=0", path)
	if err != nil {
		t.Fatal(err)
	}
	var pts []int64
	for _, line := range strings.Fields(string(out)) {
		v, err := strconv.ParseInt(strings.TrimSuffix(line, ","), 10, 64)
		if err != nil {
			t.Fatalf("pts %q: %v", line, err)
		}
		pts = append(pts, v)
	}
	slices.Sort(pts)
	if len(pts) < 2 {
		t.Fatalf("frame terlalu sedikit: %d", len(pts))
	}
	return pts
}

func streamDurations(t *testing.T, ctx context.Context, tools Tools, path string) (video, audio float64) {
	t.Helper()
	out, err := run(ctx, tools.FFprobe, "-v", "error", "-print_format", "json",
		"-show_entries", "stream=codec_type,duration", path)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			Duration  string `json:"duration"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatal(err)
	}
	for _, s := range raw.Streams {
		switch s.CodecType {
		case "video":
			video = parseFloat(s.Duration)
		case "audio":
			audio = parseFloat(s.Duration)
		}
	}
	return video, audio
}

func TestRenderTimelineWithWatermarkFFmpeg(t *testing.T) {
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
	src := filepath.Join(dir, "raw.mp4")
	if out, err := exec.CommandContext(ctx, tools.FFmpeg,
		"-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=360x640:rate=30:duration=1.5",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=1.5",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-ac", "1", src,
	).CombinedOutput(); err != nil {
		t.Fatalf("membuat video uji: %v\n%s", err, out)
	}
	p, err := tools.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	norm := filepath.Join(dir, "norm.mp4")
	plan, err := tools.Plan(ctx, src, p, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tools.Normalize(ctx, src, norm, p, plan, NormalizeOptions{Width: 360, Height: 640, FPS: 30}); err != nil {
		t.Fatal(err)
	}
	assPath := filepath.Join(dir, "wm.ass")
	assText := subtitle.TimelineASSWithWatermark(nil, nil, &subtitle.WatermarkText{
		Text: "@detogreen.id", Position: "top-left", Opacity: 70,
	}, 30, subtitle.StyleFor(360, 640))
	if err := os.WriteFile(assPath, []byte(assText), 0o600); err != nil {
		t.Fatal(err)
	}
	logoPath := filepath.Join(dir, "logo.png")
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 4; y < 28; y++ {
		for x := 4; x < 28; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 120, G: 200, B: 140, A: 220})
		}
	}
	lf, err := os.Create(logoPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(lf, img); err != nil {
		t.Fatal(err)
	}
	_ = lf.Close()

	outMP4 := filepath.Join(dir, "watermarked.mp4")
	if err := tools.RenderTimelineWithWatermark(ctx, []TimelineSegment{{
		VideoRange: VideoRange{Path: norm, In: 0, Out: 45},
		Volume:     1,
	}}, 30, assPath, &WatermarkLogo{
		Path: logoPath, Position: "bottom-right", Opacity: 65, TargetPx: 48,
	}, outMP4); err != nil {
		t.Fatalf("RenderTimelineWithWatermark error = %v", err)
	}
	gp, err := tools.Probe(ctx, outMP4)
	if err != nil || gp.Width != 360 || gp.Height != 640 || !gp.HasAudio() {
		t.Fatalf("hasil render watermark = %+v err=%v", gp, err)
	}
	vd, ad := streamDurations(t, ctx, tools, outMP4)
	if math.Abs(vd-1.5) > 0.1 || math.Abs(ad-vd) > 0.1 {
		t.Fatalf("durasi video=%.3f audio=%.3f, ingin ~1.5s", vd, ad)
	}
}

func TestVisionVideo(t *testing.T) {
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
	src := filepath.Join(dir, "clip720.mp4")
	if out, err := exec.CommandContext(ctx, tools.FFmpeg,
		"-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=720x1280:rate=30:duration=1.5",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=1.5",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-ac", "1", src,
	).CombinedOutput(); err != nil {
		t.Fatalf("membuat video uji: %v\n%s", err, out)
	}

	data, err := tools.VisionVideo(ctx, src, 1.5)
	if err != nil {
		t.Fatalf("VisionVideo err = %v", err)
	}
	if len(data) <= 1000 || len(data) > maxVisionVideoBytes {
		t.Fatalf("ukuran data = %d byte", len(data))
	}

	outPath := filepath.Join(dir, "vision.mp4")
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	gp, err := tools.Probe(ctx, outPath)
	if err != nil {
		t.Fatalf("Probe err = %v", err)
	}
	if gp.Width <= 0 || gp.Width > 540 || gp.Height <= 0 || gp.HasAudio() {
		t.Fatalf("probe video cuplikan = %+v", gp)
	}
}
