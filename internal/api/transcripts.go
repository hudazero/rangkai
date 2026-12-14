package api

import (
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"rangkai/internal/store"
)

// maxSegmentChars membatasi panjang teks satu segmen transkrip hasil edit.
const maxSegmentChars = 500

type editTranscriptRequest struct {
	Segments []struct {
		Text string `json:"text"`
	} `json:"segments"`
}

// handleEditTranscript mengganti teks transkrip klip. Waktu setiap segmen
// tetap; segmen yang dikosongkan dibuang. Output bersubtitle yang memakai
// klip ini dirender ulang.
func (s *server) handleEditTranscript(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req editTranscriptRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	texts := make([]string, len(req.Segments))
	for i, seg := range req.Segments {
		if utf8.RuneCountInString(seg.Text) > maxSegmentChars {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf(
				"Teks segmen %d terlalu panjang (maksimal %d karakter).", i+1, maxSegmentChars))
			return
		}
		texts[i] = seg.Text
	}

	c, err := s.Store.EditTranscript(r.Context(), id, texts)
	switch {
	case errors.Is(err, store.ErrTranscriptBusy):
		s.writeError(w, http.StatusConflict, "Transkrip klip ini belum selesai dibuat, jadi belum bisa diedit.")
		return
	case errors.Is(err, store.ErrSegmentCount):
		s.writeError(w, http.StatusBadRequest,
			"Jumlah baris tidak sama dengan jumlah segmen transkrip. Muat ulang halaman, lalu edit lagi.")
		return
	case err != nil:
		s.writeStoreError(w, err, "Klip tidak ditemukan.")
		return
	}
	s.Worker.Wake()
	s.writeJSON(w, http.StatusOK, c)
}

// handleRetryTranscript membuat ulang transkrip klip. Hasil edit sebelumnya
// diganti begitu transkrip baru selesai.
func (s *server) handleRetryTranscript(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if !s.STTEnabled {
		s.writeError(w, http.StatusBadRequest,
			"Transkrip tidak aktif: isi RANGKAI_STT_MODEL di .env, lalu jalankan ulang server.")
		return
	}
	c, err := s.Store.RetryTranscript(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrTranscriptBusy):
		s.writeError(w, http.StatusConflict,
			"Transkrip klip ini tidak bisa diulang sekarang: klip belum siap, tidak punya audio, atau transkripnya sedang dibuat.")
		return
	case err != nil:
		s.writeStoreError(w, err, "Klip tidak ditemukan.")
		return
	}
	s.Worker.Wake()
	s.writeJSON(w, http.StatusOK, c)
}
