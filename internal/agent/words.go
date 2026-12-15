package agent

import (
	"math"
	"strconv"
	"strings"

	"rangkai/internal/score"
	"rangkai/internal/store"
)

// Kosakata keluaran alat dan <keadaan_proyek> (spesifikasi §6.1). Kode
// internal tidak pernah dikirim ke model; model hanya melihat kata-kata ini.

func wordClip(s string) string {
	switch s {
	case store.ClipUploading:
		return "diunggah"
	case store.ClipQueued:
		return "antri"
	case store.ClipProcessing:
		return "diproses"
	case store.ClipReady:
		return "siap"
	case store.ClipFailed:
		return "gagal"
	}
	return s
}

func wordTranscript(s string) string {
	switch s {
	case store.TranscriptNone, "":
		return "tidak ada"
	case store.TranscriptQueued:
		return "antri"
	case store.TranscriptProcessing:
		return "diproses"
	case store.TranscriptDone:
		return "ada"
	case store.TranscriptFailed:
		return "gagal"
	case store.TranscriptSkipped:
		return "tanpa suara"
	}
	return s
}

func wordPair(s string) string {
	switch s {
	case score.StateGood:
		return "baik"
	case score.StateUnsure:
		return "cek_dulu"
	case score.StateBad:
		return "bermasalah"
	case score.StatePending:
		return "belum_dinilai"
	case score.StateFailed:
		return "gagal_dinilai"
	case score.StateUnscored:
		return "tidak_dinilai"
	}
	return s
}

func wordSlot(s string) string {
	switch s {
	case score.StateRanked:
		return "terurut"
	case score.StatePending:
		return "belum_diurutkan"
	case score.StateFailed:
		return "gagal_diurutkan"
	case score.StateUnscored:
		return "tidak_diurutkan"
	}
	return s
}

func wordOutput(s string) string {
	switch s {
	case store.OutputQueued:
		return "antri"
	case store.OutputRendering:
		return "dirender"
	case store.OutputDone:
		return "selesai"
	case store.OutputFailed:
		return "gagal"
	}
	return s
}

func wordPick(s string) string {
	switch s {
	case store.PickKeep:
		return "simpan"
	case store.PickDrop:
		return "buang"
	case store.PickNone, "":
		return "belum"
	}
	return s
}

// fmtNum menulis angka dengan prec digit di belakang koma dan koma desimal.
func fmtNum(v float64, prec int) string {
	if v == 0 {
		v = 0 // buang -0
	}
	s := strconv.FormatFloat(v, 'f', prec, 64)
	if s == "-"+strconv.FormatFloat(0, 'f', prec, 64) {
		s = strconv.FormatFloat(0, 'f', prec, 64)
	}
	return strings.Replace(s, ".", ",", 1)
}

// fmtSec menulis detik: "6,84 dtk".
func fmtSec(v float64) string { return fmtNum(v, 2) + " dtk" }

// fmtDB menulis volume bertanda: "+2,0 dB".
func fmtDB(v float64) string {
	s := fmtNum(v, 1)
	if !strings.HasPrefix(s, "-") {
		s = "+" + s
	}
	return s + " dB"
}

// fmtFit menulis kecocokan bertanda dengan tanda minus U+2212: "+0,50",
// "−1,00".
func fmtFit(v float64) string {
	v = math.Round(v*100) / 100
	s := fmtNum(v, 2)
	if strings.HasPrefix(s, "-") {
		return "−" + s[1:]
	}
	return "+" + s
}
