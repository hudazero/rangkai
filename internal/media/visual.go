package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"regexp"
	"strconv"
	"strings"

	"rangkai/internal/timeline"
)

// VisualVersion adalah versi pemeriksaan visual. Naikkan bila parameter kartu
// atau detektor berubah supaya semua klip diperiksa ulang lewat backfill.
const VisualVersion = 1

// VisualCheck adalah hasil detektor visual. Hanya bendera informasi; tidak
// pernah memengaruhi skor atau membuat klip gagal.
type VisualCheck struct {
	BlackStart bool // ada potongan hitam >= 0,1 s yang mulai di awal klip
	FrozenEnd  bool // gambar diam >= 0,5 s yang berlangsung sampai akhir klip
}

// Persentase durasi untuk 4 frame kartu.
var cardPoints = [4]float64{0.12, 0.37, 0.62, 0.87}

const cardCellWidth = 256 // lebar satu sel, tinggi mengikuti rasio klip

const (
	visionCellSize      = 540
	visionSceneDelta    = 32
	maxVisionVideoBytes = 4 << 20
)

func frameTime(at, dur float64, fps int) float64 {
	last := max(0, math.Round(dur*float64(fps))-1)
	return min(last, math.Floor(at*float64(fps)+1e-7)) / float64(fps)
}

func (t Tools) FrameJPEG(ctx context.Context, in string, at, dur float64, fps int) ([]byte, float64, error) {
	if !(at >= 0 && at < dur) || fps <= 0 {
		return nil, 0, errNoDuration
	}
	at = frameTime(at, dur, fps)
	data, err := t.sampleJPEG(ctx, in, []float64{at}, 960)
	return data, at, err
}

func (t Tools) VisionSheet(ctx context.Context, in string, dur float64, fps int, fp Fingerprint) ([]byte, []float64, error) {
	if !(dur > 0) || fps <= 0 {
		return nil, nil, errNoDuration
	}
	span := min(1.0, dur/4)
	times := []float64{span / 10, span / 2, span}
	for i := range 3 {
		lo := span + float64(i)*(dur-2*span)/3
		hi := span + float64(i+1)*(dur-2*span)/3
		at := (lo + hi) / 2
		best := visionSceneDelta * fpFrameBytes
		for j := max(1, int(math.Ceil(lo*fpFPS))); j < len(fp.Frames) && float64(j)/fpFPS < hi; j++ {
			diff := 0
			for k, v := range fp.Frames[j] {
				d := int(v) - int(fp.Frames[j-1][k])
				diff += max(d, -d)
			}
			if diff > best {
				best, at = diff, (float64(j)+0.5)/fpFPS
			}
		}
		times = append(times, min(at, hi))
	}
	times = append(times, dur-span, dur-span/2, dur-span/10)
	for i, at := range times {
		times[i] = frameTime(at, dur, fps)
	}
	data, err := t.sampleJPEG(ctx, in, times, visionCellSize)
	return data, times, err
}

func (t Tools) VisionVideo(ctx context.Context, in string, dur float64) ([]byte, error) {
	if !(dur > 0) {
		return nil, errNoDuration
	}
	fps := "4"
	if dur > 40 {
		fps = "1"
	} else if dur > 20 {
		fps = "2"
	}
	args := []string{
		"-hide_banner", "-nostdin", "-v", "error",
		"-threads", "2",
		"-t", "45",
		"-i", in,
		"-vf", "fps=" + fps + ",scale=540:960:force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1",
		"-an",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "25",
		"-pix_fmt", "yuv420p",
		"-movflags", "+frag_keyframe+empty_moov",
		"-f", "mp4",
		"-",
	}
	data, err := run(ctx, t.FFmpeg, args...)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxVisionVideoBytes {
		return nil, errors.New("ukuran video cuplikan tidak valid")
	}
	return data, nil
}

func sheetInput(args []string, graph *strings.Builder, id int, path string, at float64, size int) []string {
	fmt.Fprintf(graph, "[%d:v:0]trim=end_frame=1,setpts=PTS-STARTPTS,scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1[v%d];", id, size, size, id)
	return append(args, "-threads", "1", "-ss", strconv.FormatFloat(math.Floor(at*1e6)/1e6, 'f', 6, 64), "-i", path)
}

func (t Tools) sampleJPEG(ctx context.Context, in string, times []float64, size int) ([]byte, error) {
	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-filter_complex_threads", "1"}
	var graph, inputs strings.Builder
	for i, at := range times {
		args = sheetInput(args, &graph, i, in, at, size)
		fmt.Fprintf(&inputs, "[v%d]", i)
	}
	out := "[v0]"
	if len(times) > 1 {
		graph.WriteString(inputs.String() + "xstack=grid=3x3:inputs=9[s];")
		out = "[s]"
	}
	return t.encodeSheet(ctx, args, graph.String(), out)
}

func (t Tools) encodeSheet(ctx context.Context, args []string, graph, out string) ([]byte, error) {
	args = append(args, "-filter_complex", strings.TrimSuffix(graph, ";"), "-map", out, "-an",
		"-frames:v", "1", "-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "-")
	data, err := run(ctx, t.FFmpeg, args...)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > 2<<20 {
		return nil, errors.New("ukuran gambar cuplikan tidak valid")
	}
	return data, nil
}

type JoinFrame struct {
	Path          string
	Frame         int
	Camera        timeline.Camera
	Local, Length int
	Inset         VideoOverlay
}

type JoinPair [2]JoinFrame

const JoinSheetRows = 4

func (t Tools) JoinSheet(ctx context.Context, pairs []JoinPair, fps int) ([]byte, error) {
	if len(pairs) < 1 || len(pairs) > JoinSheetRows || fps < 1 {
		return nil, errors.New("jumlah sambungan atau FPS tidak valid")
	}
	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-filter_complex_threads", "1"}
	var graph, tiles strings.Builder
	count := 0
	add := func(path string, frame int) int {
		id := count
		count++
		args = sheetInput(args, &graph, id, path, float64(frame)/float64(fps), visionCellSize)
		return id
	}
	for _, pair := range pairs {
		for _, f := range pair {
			if f.Frame < 0 || f.Path == "" {
				return nil, errNoDuration
			}
			base := add(f.Path, f.Frame)
			video := fmt.Sprintf("[v%d]", base)
			if f.Camera.Type != "" {
				if f.Local < 0 || f.Local >= f.Length || f.Length < 2 {
					return nil, errNoDuration
				}
				fmt.Fprintf(&graph, "%s%s[cam%d];", video, cameraFilter(f.Camera, f.Length, strconv.Itoa(f.Local)), base)
				video = fmt.Sprintf("[cam%d]", base)
			}
			if f.Inset.Path != "" {
				input := add(f.Inset.Path, f.Inset.In)
				var err error
				video, err = f.Inset.compose(&graph, video, input)
				if err != nil {
					return nil, err
				}
			}
			tiles.WriteString(video)
		}
	}
	fmt.Fprintf(&graph, "%sxstack=grid=2x%d:inputs=%d[s]", tiles.String(), len(pairs), 2*len(pairs))
	return t.encodeSheet(ctx, args, graph.String(), "[s]")
}

func BoundaryJPEG(a, b []byte) ([]byte, error) {
	var dst *image.RGBA
	for i, data := range [][]byte{a, b} {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width > 3*visionCellSize || cfg.Height > 3*visionCellSize || cfg.Height%3 != 0 || cfg.Width%3 != 0 {
			return nil, errors.New("kartu sambungan tidak valid")
		}
		src, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		w, h := cfg.Width, cfg.Height/3
		if i == 0 {
			dst = image.NewRGBA(image.Rect(0, 0, w, 2*h))
		} else if dst.Bounds().Dx() != w || dst.Bounds().Dy() != 2*h {
			return nil, errors.New("ukuran kartu sambungan berbeda")
		}
		draw.Draw(dst, image.Rect(0, i*h, w, (i+1)*h), src, image.Pt(0, (1-i)*2*h), draw.Src)
	}
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85})
	return buf.Bytes(), err
}

// errNoDuration dikembalikan bila durasi klip tidak diketahui (<= 0).
var errNoDuration = errors.New("durasi klip tidak diketahui")

// cardFilter menyusun filter graph kartu: setiap frame diperkecil ke lebar
// sel lalu keempatnya disusun 2x2 (kiri atas, kanan atas, kiri bawah, kanan
// bawah).
var cardFilter = func() string {
	cell := "scale=" + strconv.Itoa(cardCellWidth) + ":-2,setsar=1"
	return "[0:v]" + cell + "[a];[1:v]" + cell + "[b];[2:v]" + cell + "[c];[3:v]" + cell + "[d];" +
		"[a][b][c][d]xstack=inputs=4:layout=0_0|w0_0|0_h0|w0_h0[g]"
}()

// MakeCard membuat kartu 2x2 (4 frame pada 12/37/62/87% durasi) sebagai JPEG di out.
// dur adalah durasi klip hasil normalisasi dalam detik. Format keluaran
// dipaksa image2/mjpeg, jadi out boleh berakhiran apa pun (misalnya .tmp).
func (t Tools) MakeCard(ctx context.Context, in string, dur float64, out string) error {
	args, err := cardArgs(in, dur, out)
	if err != nil {
		return err
	}
	_, err = run(ctx, t.FFmpeg, args...)
	return err
}

// cardArgs menyusun argumen ffmpeg untuk MakeCard.
func cardArgs(in string, dur float64, out string) ([]string, error) {
	if !(dur > 0) {
		return nil, errNoDuration
	}
	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-y"}
	for _, p := range cardPoints {
		args = append(args, "-ss", strconv.FormatFloat(dur*p, 'f', 3, 64), "-i", in)
	}
	args = append(args,
		"-filter_complex", cardFilter,
		"-map", "[g]", "-an", "-frames:v", "1", "-update", "1",
		"-f", "image2", "-c:v", "mjpeg", "-q:v", "5",
		out,
	)
	return args, nil
}

// CheckVisual menjalankan blackdetect pada 1 detik pertama dan freezedetect
// pada 1,5 detik terakhir klip. Hasilnya hanya bendera informasi.
func (t Tools) CheckVisual(ctx context.Context, in string, dur float64) (VisualCheck, error) {
	if !(dur > 0) {
		return VisualCheck{}, errNoDuration
	}
	var v VisualCheck

	stderr, err := runStderr(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-nostats", "-v", "info",
		"-t", "1", "-i", in,
		"-map", "0:v:0", "-an", "-vf", "blackdetect=d=0.1:pix_th=0.10",
		"-f", "null", "-",
	)
	if err != nil {
		return VisualCheck{}, fmt.Errorf("blackdetect gagal: %w", err)
	}
	v.BlackStart = parseBlackStart(stderr)

	stderr, err = runStderr(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-nostats", "-v", "info",
		"-sseof", "-1.5", "-i", in,
		"-map", "0:v:0", "-an", "-vf", "freezedetect=n=-50dB:d=0.5",
		"-f", "null", "-",
	)
	if err != nil {
		return VisualCheck{}, fmt.Errorf("freezedetect gagal: %w", err)
	}
	v.FrozenEnd = parseFrozenEnd(stderr)
	return v, nil
}

var (
	blackStartRe = regexp.MustCompile(`black_start:\s*([0-9.]+)`)
	freezeRe     = regexp.MustCompile(`freeze_(start|end):\s*([0-9.]+)`)
)

// blackStartMax adalah batas awal potongan hitam (detik) yang masih dianggap
// "di awal klip".
const blackStartMax = 0.05

// parseBlackStart: true bila ada kecocokan regexp `black_start:\s*([0-9.]+)`
// dengan nilai <= 0.05.
func parseBlackStart(stderr []byte) bool {
	for _, m := range blackStartRe.FindAllSubmatch(stderr, -1) {
		v, err := strconv.ParseFloat(string(m[1]), 64)
		if err == nil && v <= blackStartMax {
			return true
		}
	}
	return false
}

// parseFrozenEnd: kumpulkan kejadian regexp `freeze_(start|end):\s*([0-9.]+)`
// sesuai urutan kemunculan; true bila kejadian terakhir adalah freeze_start
// (beku berlangsung sampai akhir masukan).
func parseFrozenEnd(stderr []byte) bool {
	ms := freezeRe.FindAllSubmatch(stderr, -1)
	if len(ms) == 0 {
		return false
	}
	return string(ms[len(ms)-1][1]) == "start"
}
