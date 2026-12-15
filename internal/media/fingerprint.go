package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
)

// Fingerprint adalah ringkasan kecil isi sebuah klip hasil normalisasi,
// dipakai untuk mengenali rekaman yang sama walau file-nya berbeda (diekspor
// ulang, bitrate lain, sedikit lebih panjang di awal atau akhir).
//
//   - Video: 4 gambar per detik, masing-masing diperkecil ke 16×16 abu-abu.
//   - Audio: level suara (dBFS) per 50 ms.
type Fingerprint struct {
	Frames [][]byte  // fpFrameBytes per frame
	Audio  []float32 // dBFS, minimal fpAudioFloor

	centered [][fpFrameBytes]int16 // Frames dikurangi rata-rata kecerahannya
}

const (
	fpFPS        = 4
	fpSide       = 16
	fpFrameBytes = fpSide * fpSide
	fpAudioStep  = 0.05 // detik per nilai Audio
	fpAudioFloor = -80
	fpMagic      = "RFP1"

	fpLookSamples = 32
	fpMaxLookDist = 0.075
	fpMinLookCorr = 0.80
)

// Fingerprint membuat sidik jari dari klip hasil Normalize (selalu punya
// satu stream video dan satu stream audio).
func (t Tools) Fingerprint(ctx context.Context, path string) (Fingerprint, error) {
	raw, err := run(ctx, t.FFmpeg, "-hide_banner", "-nostdin", "-v", "error", "-i", path,
		"-map", "0:v:0", "-an",
		"-vf", fmt.Sprintf("fps=%d,scale=%d:%d:flags=area,format=gray", fpFPS, fpSide, fpSide),
		"-f", "rawvideo", "-")
	if err != nil {
		return Fingerprint{}, fmt.Errorf("membaca gambar klip: %w", err)
	}
	var frames [][]byte
	for len(raw) >= fpFrameBytes {
		frames = append(frames, raw[:fpFrameBytes:fpFrameBytes])
		raw = raw[fpFrameBytes:]
	}

	pcm, err := t.pcmMono(ctx, path, "0:a:0", 0, 0)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("membaca audio klip: %w", err)
	}
	return newFingerprint(frames, audioEnvelope(pcm, analysisRate)), nil
}

func newFingerprint(frames [][]byte, audio []float32) Fingerprint {
	f := Fingerprint{Frames: frames, Audio: audio, centered: make([][fpFrameBytes]int16, len(frames))}
	for i, fr := range frames {
		var sum int
		for _, v := range fr {
			sum += int(v)
		}
		mean := sum / fpFrameBytes
		for k, v := range fr {
			f.centered[i][k] = int16(int(v) - mean)
		}
	}
	return f
}

// audioEnvelope mengubah sampel menjadi level dBFS per fpAudioStep.
func audioEnvelope(pcm []int16, rate int) []float32 {
	step := int(float64(rate) * fpAudioStep)
	env := make([]float32, 0, len(pcm)/step)
	for i := 0; i+step <= len(pcm); i += step {
		env = append(env, float32(max(fpAudioFloor, rmsDB(pcm[i:i+step]))))
	}
	return env
}

// MarshalBinary menyimpan sidik jari dalam format ringkas untuk database.
func (f Fingerprint) MarshalBinary() ([]byte, error) {
	var b bytes.Buffer
	b.Grow(len(fpMagic) + 8 + len(f.Frames)*fpFrameBytes + len(f.Audio)*4)
	b.WriteString(fpMagic)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(f.Frames)))
	for _, fr := range f.Frames {
		if len(fr) != fpFrameBytes {
			return nil, fmt.Errorf("ukuran frame sidik jari salah: %d", len(fr))
		}
		b.Write(fr)
	}
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(f.Audio)))
	_ = binary.Write(&b, binary.LittleEndian, f.Audio)
	return b.Bytes(), nil
}

// ParseFingerprint membaca hasil MarshalBinary.
func ParseFingerprint(data []byte) (Fingerprint, error) {
	bad := errors.New("format sidik jari tidak dikenal")
	if len(data) < len(fpMagic)+4 || string(data[:len(fpMagic)]) != fpMagic {
		return Fingerprint{}, bad
	}
	data = data[len(fpMagic):]

	n := int(binary.LittleEndian.Uint32(data))
	data = data[4:]
	if n < 0 || len(data) < n*fpFrameBytes+4 {
		return Fingerprint{}, bad
	}
	frames := make([][]byte, n)
	for i := range frames {
		frames[i] = slices.Clone(data[:fpFrameBytes])
		data = data[fpFrameBytes:]
	}

	m := int(binary.LittleEndian.Uint32(data))
	data = data[4:]
	if m < 0 || len(data) != m*4 {
		return Fingerprint{}, bad
	}
	audio := make([]float32, m)
	for i := range audio {
		audio[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return newFingerprint(frames, audio), nil
}

// DurationSec adalah perkiraan durasi klip dari jumlah frame sidik jari.
func (f Fingerprint) DurationSec() float64 {
	return float64(len(f.Frames)) / fpFPS
}

func (f Fingerprint) QuietMargins(start, end float64) (float64, float64) {
	first := max(0, int(math.Floor(start/fpAudioStep)))
	last := min(len(f.Audio), int(math.Ceil(end/fpAudioStep)))
	if first >= last {
		return 0, 0
	}
	head, tail := quietEdges(f.Audio[first:last])
	if head+tail >= float64(last-first)*fpAudioStep || end-float64(last)*fpAudioStep > fpAudioStep {
		return 0, 0
	}
	return max(0, head+float64(first)*fpAudioStep-start), max(0, tail+end-float64(last)*fpAudioStep)
}

func (f Fingerprint) Difference(at float64, other Fingerprint, next float64) (float64, bool) {
	i, j := int(math.Floor(at*fpFPS)), int(math.Floor(next*fpFPS))
	if i < 0 || j < 0 || i >= len(f.centered) || j >= len(other.centered) {
		return 0, false
	}
	return frameDist(&f.centered[i], &other.centered[j]), true
}

// Ambang pencocokan. Dikalibrasi dengan TestFingerprintWithFFmpeg: ekspor
// ulang rekaman yang sama berjarak jauh di bawah ambang, klip berbeda jauh
// di atasnya.
const (
	fpMaxLagFrames   = 2 * fpFPS // rekaman boleh bergeser ±2 detik
	fpMinOverlap     = 0.8       // bagian yang tumpang tindih minimal 80% klip terpendek
	fpMaxMeanDist    = 0.02      // rata-rata selisih piksel (skala 0–1)
	fpMaxP90Dist     = 0.035     // 90% frame harus semirip ini
	fpAudioMinStdDB  = 3.0       // di bawah ini audio dianggap datar (senyap/noise)
	fpMinAudioCorr   = 0.9
	fpAudioPerFrame  = 5 // 0.25 s / 0.05 s
	fpAudioLagSearch = 2
)

// SameFootage melaporkan apakah dua sidik jari berasal dari rekaman yang
// sama. Gambarnya harus hampir identik pada pergeseran waktu yang sama, dan
// bila salah satu berisi suara, pola suaranya juga harus sama. Dua take
// berbeda dengan latar dan posisi kamera yang sama biasanya lolos cek
// gambar, tetapi gagal di cek suara karena ucapannya tidak sama persis.
func SameFootage(a, b Fingerprint) bool {
	na, nb := len(a.Frames), len(b.Frames)
	if na == 0 || nb == 0 {
		return false
	}
	longer, shorter := max(na, nb), min(na, nb)
	if float64(longer-shorter) > max(fpFPS, 0.1*float64(longer)) {
		return false // beda durasi > max(1 detik, 10%)
	}

	bestLag, bestMean := 0, math.Inf(1)
	for lag := -fpMaxLagFrames; lag <= fpMaxLagFrames; lag++ {
		lo, hi := max(0, -lag), min(na, nb-lag)
		if hi-lo <= 0 || float64(hi-lo) < fpMinOverlap*float64(shorter) {
			continue
		}
		dists := make([]float64, 0, hi-lo)
		for i := lo; i < hi; i++ {
			dists = append(dists, frameDist(&a.centered[i], &b.centered[i+lag]))
		}
		mean := meanOf(dists)
		if mean <= fpMaxMeanDist && percentile(dists, 0.9) <= fpMaxP90Dist && mean < bestMean {
			bestLag, bestMean = lag, mean
		}
	}
	if math.IsInf(bestMean, 1) {
		return false
	}

	soundA, soundB := hasSound(a.Audio), hasSound(b.Audio)
	switch {
	case !soundA && !soundB:
		return true
	case soundA != soundB:
		return false // gambar sama, tetapi hanya satu yang bersuara
	}
	center := bestLag * fpAudioPerFrame
	for lag := center - fpAudioLagSearch; lag <= center+fpAudioLagSearch; lag++ {
		if audioCorr(a.Audio, b.Audio, lag) >= fpMinAudioCorr {
			return true
		}
	}
	return false
}

// frameDist adalah rata-rata selisih absolut piksel (skala 0–1) dua frame
// yang sudah dikurangi kecerahan rata-ratanya, jadi beda brightness atau
// color grading kecil tidak dihitung.
func frameDist(a, b *[fpFrameBytes]int16) float64 {
	var sum int
	for k := range a {
		d := int(a[k]) - int(b[k])
		if d < 0 {
			d = -d
		}
		sum += d
	}
	return float64(sum) / (fpFrameBytes * 255)
}

func SimilarLook(a, b Fingerprint) bool {
	return looksLike(a, b) && looksLike(b, a)
}

func looksLike(a, b Fingerprint) bool {
	if len(a.centered) == 0 || len(b.centered) == 0 {
		return false
	}
	step := max(1, len(a.centered)/fpLookSamples)
	frames := float64((len(a.centered) + step - 1) / step)
	nearest := func(value func(x, y *[fpFrameBytes]int16) float64, limit float64) bool {
		var sum float64
		for i := 0; i < len(a.centered); i += step {
			best := math.Inf(1)
			for j := range b.centered {
				best = min(best, value(&a.centered[i], &b.centered[j]))
			}
			if sum += best; sum > limit*frames {
				return false
			}
		}
		return true
	}
	return nearest(frameDist, fpMaxLookDist) &&
		nearest(func(x, y *[fpFrameBytes]int16) float64 { return 1 - frameCorr(x, y) }, 1-fpMinLookCorr)
}

func frameCorr(a, b *[fpFrameBytes]int16) float64 {
	var ab, aa, bb int64
	for k := range a {
		x, y := int64(a[k]), int64(b[k])
		ab, aa, bb = ab+x*y, aa+x*x, bb+y*y
	}
	if aa == 0 && bb == 0 {
		return 1
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return float64(ab) / math.Sqrt(float64(aa)*float64(bb))
}

func hasSound(env []float32) bool {
	if len(env) < 2 {
		return false
	}
	var mean float64
	for _, v := range env {
		mean += float64(v)
	}
	mean /= float64(len(env))
	var ss float64
	for _, v := range env {
		d := float64(v) - mean
		ss += d * d
	}
	return math.Sqrt(ss/float64(len(env))) >= fpAudioMinStdDB
}

// audioCorr adalah korelasi Pearson a[i] dengan b[i+lag] pada bagian yang
// tumpang tindih; 0 bila tumpang tindihnya terlalu sedikit.
func audioCorr(a, b []float32, lag int) float64 {
	lo, hi := max(0, -lag), min(len(a), len(b)-lag)
	n := hi - lo
	if n < 10 || float64(n) < fpMinOverlap*float64(min(len(a), len(b))) {
		return 0
	}
	var sa, sb float64
	for i := lo; i < hi; i++ {
		sa += float64(a[i])
		sb += float64(b[i+lag])
	}
	ma, mb := sa/float64(n), sb/float64(n)
	var cov, va, vb float64
	for i := lo; i < hi; i++ {
		da, db := float64(a[i])-ma, float64(b[i+lag])-mb
		cov += da * db
		va += da * da
		vb += db * db
	}
	if va == 0 || vb == 0 {
		return 0
	}
	return cov / math.Sqrt(va*vb)
}

func meanOf(v []float64) float64 {
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}
