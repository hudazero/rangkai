package media

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
)

// edgeWindow adalah jumlah detik yang diperiksa di awal dan di akhir klip.
const edgeWindow = 3.0

// EdgeInfo adalah hasil EdgeTimes. Waktu dalam detik di file yang diukur.
type EdgeInfo struct {
	BlackEnd    *float64 // akhir hitam yang dimulai ≤ 0,05 dtk; nil = tidak ada
	BlackCapped bool     // hitam masih berlangsung di ujung jendela 3 dtk
	FreezeStart *float64 // awal beku yang berlangsung sampai akhir; nil = tidak ada
}

// EdgeTimes mengukur tepi visual klip: akhir potongan hitam di 3 detik
// pertama (blackdetect) dan awal gambar beku di 3 detik terakhir
// (freezedetect, dengan -copyts supaya waktunya absolut). dur adalah durasi
// file dalam detik. Dipakai asisten pada klip hasil normalisasi (mulai di 0);
// CheckVisual inti tidak bergantung pada fungsi ini.
//
// Argumen ffmpeg selalu dibangun di sini; error ffmpeg bisa memuat path,
// jadi pemanggil wajib menyamarkannya sebelum ditampilkan.
func (t Tools) EdgeTimes(ctx context.Context, in string, dur float64) (EdgeInfo, error) {
	if !(dur > 0) {
		return EdgeInfo{}, errNoDuration
	}
	var info EdgeInfo

	stderr, err := runStderr(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-nostats", "-v", "info",
		"-t", strconv.FormatFloat(edgeWindow, 'f', -1, 64), "-i", in,
		"-map", "0:v:0", "-an", "-vf", "blackdetect=d=0.05:pix_th=0.10",
		"-f", "null", "-",
	)
	if err != nil {
		return EdgeInfo{}, fmt.Errorf("mengukur tepi klip: %w", err)
	}
	info.BlackEnd, info.BlackCapped = blackEdge(stderr, dur)

	stderr, err = runStderr(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-nostats", "-v", "info",
		"-copyts", "-sseof", "-"+strconv.FormatFloat(edgeWindow, 'f', -1, 64), "-i", in,
		"-map", "0:v:0", "-an", "-vf", "freezedetect=n=-50dB:d=0.5",
		"-f", "null", "-",
	)
	if err != nil {
		return EdgeInfo{}, fmt.Errorf("mengukur tepi klip: %w", err)
	}
	info.FreezeStart = freezeEdge(stderr, dur)
	return info, nil
}

// blackEdge menerjemahkan log blackdetect menjadi BlackEnd dan BlackCapped
// untuk klip berdurasi dur. Hitam tanpa black_end (berlangsung sampai ujung
// jendela) menjadi min(edgeWindow, dur) dan dianggap terpotong jendela.
// ffmpeg mencetak black_end pada waktu frame terakhir (mis. 2,967 untuk
// jendela 3 dtk), jadi hitam yang berakhir ≥ batas − 0,1 dtk dibulatkan ke
// batas jendela.
func blackEdge(stderr []byte, dur float64) (*float64, bool) {
	end, ok := parseBlackEnd(stderr)
	if !ok {
		return nil, false
	}
	limit := min(edgeWindow, dur)
	capped := end >= limit-0.1
	if capped {
		end = limit
	}
	return &end, capped
}

// freezeEdge menerjemahkan log freezedetect menjadi FreezeStart. Nilai di
// luar [0, dur] dibuang.
func freezeEdge(stderr []byte, dur float64) *float64 {
	start, ok := parseFreezeStart(stderr)
	if !ok || start < 0 || start > dur {
		return nil
	}
	return &start
}

// blackPairRe menangkap black_start beserta black_end bila ada di baris yang
// sama. Grup black_end kosong berarti hitam belum berakhir saat input habis.
var blackPairRe = regexp.MustCompile(`black_start:\s*([0-9.]+)(?:\s+black_end:\s*([0-9.]+))?`)

// parseBlackEnd mencari potongan hitam pertama yang mulai ≤ 0,05 dtk dan
// mengembalikan akhirnya. Bila ffmpeg tidak mencetak black_end (hitam sampai
// akhir masukan), end bernilai +Inf; blackEdge membatasinya ke jendela.
func parseBlackEnd(stderr []byte) (end float64, ok bool) {
	for _, m := range blackPairRe.FindAllSubmatch(stderr, -1) {
		start, err := strconv.ParseFloat(string(m[1]), 64)
		if err != nil || start > blackStartMax {
			continue
		}
		if len(m[2]) == 0 {
			return math.Inf(1), true
		}
		end, err := strconv.ParseFloat(string(m[2]), 64)
		if err != nil {
			continue
		}
		return end, true
	}
	return 0, false
}

// parseFreezeStart mengumpulkan kejadian freeze_start/freeze_end sesuai
// urutan. Bila kejadian terakhir adalah freeze_start (beku sampai akhir
// masukan), nilainya dikembalikan.
func parseFreezeStart(stderr []byte) (start float64, ok bool) {
	ms := freezeRe.FindAllSubmatch(stderr, -1)
	if len(ms) == 0 {
		return 0, false
	}
	last := ms[len(ms)-1]
	if string(last[1]) != "start" {
		return 0, false
	}
	v, err := strconv.ParseFloat(string(last[2]), 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
