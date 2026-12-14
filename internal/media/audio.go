package media

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// NormVersion adalah versi pipeline Normalize. Naikkan setiap kali hasil
// normalisasi berubah (filter, target loudness, cara pangkas), supaya klip
// lama diproses ulang otomatis saat server start.
const NormVersion = 2

// Target kenyaringan semua klip: -14 LUFS, level putar TikTok, Reels, dan
// Shorts. Puncak dibatasi -1.5 dBFS oleh limiter.
const (
	targetLUFS    = -14.0
	peakLimit     = 0.841 // -1.5 dBFS dalam skala linear
	maxGainUpDB   = 15.0  // klip sangat pelan tidak dikuatkan lebih dari ini (noise ikut naik)
	maxGainDownDB = -20.0
	// Di bawah ini audio dianggap senyap/hanya noise: tidak dikuatkan.
	silentLUFS = -50.0
)

// Plan adalah keputusan pemrosesan satu klip berdasarkan analisis audionya.
// Nilai nol berarti: pakai seluruh file, tanpa penguatan.
type Plan struct {
	// Start dan Duration adalah bagian file asli yang dipakai (detik).
	// Duration 0 berarti sampai akhir file.
	Start    float64
	Duration float64
	// GainDB adalah penguatan audio supaya kenyaringannya mendekati -14 LUFS.
	GainDB float64
	// LoudnessLUFS adalah kenyaringan terukur sebelum dikuatkan; nil bila
	// klip tanpa audio atau senyap total.
	LoudnessLUFS *float64
}

// TrimEnd mengembalikan jeda yang dipangkas dari akhir file berdurasi total.
func (pl Plan) TrimEnd(total float64) float64 {
	if pl.Duration <= 0 {
		return 0
	}
	return max(0, total-pl.Start-pl.Duration)
}

// analysisRate adalah sample rate audio untuk analisis. 8 kHz cukup untuk
// mengukur energi suara dan jauh lebih ringan daripada 48 kHz.
const analysisRate = 8000

// Plan menganalisis audio klip: jeda senyap di awal dan akhir (bila
// trimSilence) dan kenyaringannya. Klip tanpa audio mendapat Plan kosong.
func (t Tools) Plan(ctx context.Context, in string, p Probe, trimSilence bool) (Plan, error) {
	plan := Plan{Duration: p.Duration}
	if !p.HasAudio() {
		return plan, nil
	}

	if trimSilence {
		pcm, err := t.pcmMono(ctx, in, fmt.Sprintf("0:%d", p.AudioIndex), 0, 0)
		if err != nil {
			return Plan{}, fmt.Errorf("menganalisis audio: %w", err)
		}
		lead, trail := DetectEdgeSilence(pcm, analysisRate, p.Duration)
		plan.Start = lead
		plan.Duration = p.Duration - lead - trail
	}

	lufs, err := t.measureLoudness(ctx, in, p.AudioIndex, plan.Start, plan.Duration)
	if err != nil {
		return Plan{}, fmt.Errorf("mengukur kenyaringan audio: %w", err)
	}
	plan.GainDB, plan.LoudnessLUFS = gainFor(lufs)
	return plan, nil
}

// gainFor menghitung penguatan menuju targetLUFS dari kenyaringan terukur.
func gainFor(lufs float64) (gainDB float64, measured *float64) {
	if math.IsNaN(lufs) || math.IsInf(lufs, 0) {
		return 0, nil
	}
	if lufs < silentLUFS {
		return 0, &lufs
	}
	gain := math.Round((targetLUFS-lufs)*100) / 100
	return min(maxGainUpDB, max(maxGainDownDB, gain)), &lufs
}

// pcmMono mendecode satu stream audio (mapSpec, misalnya "0:1") menjadi
// sampel mono 16-bit pada analysisRate. start dan dur (detik) membatasi
// bagian yang dibaca; 0 berarti dari awal / sampai akhir.
func (t Tools) pcmMono(ctx context.Context, in, mapSpec string, start, dur float64) ([]int16, error) {
	args := []string{"-hide_banner", "-nostdin", "-v", "error"}
	args = append(args, seekArgs(start, dur)...)
	args = append(args, "-i", in, "-map", mapSpec, "-vn",
		// Celah dan awal audio yang terlambat diisi senyap supaya posisi
		// sampel sama dengan waktu di video.
		"-af", "aresample=async=1:first_pts=0",
		"-ac", "1", "-ar", strconv.Itoa(analysisRate), "-f", "s16le", "-")
	raw, err := run(ctx, t.FFmpeg, args...)
	if err != nil {
		return nil, err
	}
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	return pcm, nil
}

// seekArgs memotong input ke [start, start+dur]. Diletakkan sebelum -i:
// FFmpeg mencari keyframe terdekat lalu membuang frame sebelum start, dan
// timestamp output dimulai dari 0.
func seekArgs(start, dur float64) []string {
	var args []string
	if start > 0 {
		args = append(args, "-ss", strconv.FormatFloat(start, 'f', 3, 64))
	}
	if dur > 0 {
		args = append(args, "-t", strconv.FormatFloat(dur, 'f', 3, 64))
	}
	return args
}

// Parameter deteksi jeda senyap di tepi klip.
const (
	silenceFrameSec = 0.02 // panjang jendela pengukuran energi
	silenceBelowP75 = 15.0 // dB di bawah level umum klip yang dianggap senyap
	silenceQuietP75 = -50.0
	silenceRun      = 3    // jendela berturut-turut di atas ambang = suara mulai
	silenceMinSec   = 0.3  // jeda lebih pendek dari ini dibiarkan
	silencePadSec   = 0.15 // sisa jeda yang dipertahankan supaya tidak terpotong mepet
	silenceMaxShare = 0.25 // total pangkasan maksimal dari durasi klip
	silenceMinKeep  = 1.0  // sisa klip minimal (detik)
)

// DetectEdgeSilence mencari jeda senyap di awal dan akhir audio, dan
// mengembalikan berapa detik yang aman dipangkas dari tiap sisi.
//
// "Senyap" diukur relatif terhadap klip itu sendiri: 15 dB di bawah level
// persentil-75-nya, jadi noise ruangan tetap dihitung senyap tetapi musik
// latar tidak. Jeda pendek (< 0.3 detik) dibiarkan, dan 0.15 detik disisakan
// supaya awal dan akhir ucapan tidak terpotong. Klip yang sebagian besar
// senyap, atau yang akan terpangkas lebih dari 25%, tidak dipangkas sama sekali.
//
// duration adalah durasi video; bagian setelah audio habis dihitung senyap.
func DetectEdgeSilence(pcm []int16, rate int, duration float64) (lead, trail float64) {
	frameLen := int(float64(rate) * silenceFrameSec)
	if frameLen < 1 || duration <= 0 {
		return 0, 0
	}
	n := len(pcm) / frameLen
	if n < 10 {
		return 0, 0
	}

	levels := make([]float64, n)
	for i := range n {
		levels[i] = rmsDB(pcm[i*frameLen : (i+1)*frameLen])
	}
	p75 := percentile(levels, 0.75)
	if p75 < silenceQuietP75 {
		return 0, 0 // klip senyap atau hanya noise: tidak ada patokan suara
	}
	threshold := p75 - silenceBelowP75

	loud := func(i int) bool {
		for k := i; k < i+silenceRun; k++ {
			if k >= n || levels[k] <= threshold {
				return false
			}
		}
		return true
	}
	first, last := -1, -1
	for i := 0; i+silenceRun <= n; i++ {
		if loud(i) {
			first = i
			break
		}
	}
	for i := n - silenceRun; i >= 0; i-- {
		if loud(i) {
			last = i + silenceRun // jendela pertama setelah suara berakhir
			break
		}
	}
	if first < 0 {
		return 0, 0
	}

	frameSec := float64(frameLen) / float64(rate)
	cut := func(silence float64) float64 {
		if silence < silenceMinSec {
			return 0
		}
		return silence - silencePadSec
	}
	lead = cut(float64(first) * frameSec)
	trail = cut(duration - float64(last)*frameSec)
	if lead+trail > silenceMaxShare*duration || duration-lead-trail < silenceMinKeep {
		return 0, 0
	}
	return round3(lead), round3(trail)
}

// rmsDB mengembalikan level RMS sampel dalam dBFS (minimal -100).
func rmsDB(s []int16) float64 {
	var sum float64
	for _, v := range s {
		f := float64(v) / 32768
		sum += f * f
	}
	if sum == 0 {
		return -100
	}
	return max(-100, 10*math.Log10(sum/float64(len(s))))
}

func percentile(v []float64, q float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[int(q*float64(len(s)-1))]
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// measureLoudness mengukur kenyaringan terintegrasi (LUFS) audio di
// [start, start+dur] dengan filter loudnorm dalam mode ukur.
func (t Tools) measureLoudness(ctx context.Context, in string, audioIndex int, start, dur float64) (float64, error) {
	args := []string{"-hide_banner", "-nostdin", "-nostats", "-v", "info"}
	args = append(args, seekArgs(start, dur)...)
	args = append(args, "-i", in, "-map", fmt.Sprintf("0:%d", audioIndex), "-vn",
		"-af", fmt.Sprintf("aresample=async=1:first_pts=0,loudnorm=I=%g:TP=-1.5:LRA=11:print_format=json", targetLUFS),
		"-f", "null", "-")
	stderr, err := runStderr(ctx, t.FFmpeg, args...)
	if err != nil {
		return 0, err
	}
	return parseLoudnorm(stderr)
}

// parseLoudnorm membaca input_i dari blok JSON yang dicetak loudnorm di
// akhir log ffmpeg. Nilai "-inf" (audio senyap total) dikembalikan apa adanya.
func parseLoudnorm(log []byte) (float64, error) {
	s := string(log)
	open := strings.LastIndex(s, "{")
	if open < 0 {
		return 0, errors.New("hasil loudnorm tidak ditemukan di log ffmpeg")
	}
	end := strings.Index(s[open:], "}")
	if end < 0 {
		return 0, errors.New("hasil loudnorm terpotong")
	}
	var out struct {
		InputI string `json:"input_i"`
	}
	if err := json.Unmarshal([]byte(s[open:open+end+1]), &out); err != nil {
		return 0, fmt.Errorf("membaca hasil loudnorm: %w", err)
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(out.InputI), 64)
	if err != nil {
		return 0, fmt.Errorf("nilai loudness tidak valid %q", out.InputI)
	}
	return v, nil
}
