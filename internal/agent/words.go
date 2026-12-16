package agent

import (
	"strconv"
	"strings"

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
