package api

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"rangkai/internal/combo"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

// outputJSON menambahkan nama file unduhan dan penilaian AI ke data output.
type outputJSON struct {
	store.Output
	Filename string          `json:"filename"`
	AI       *score.OutputAI `json:"ai"` // null bila AI mati
}

func withFilenames(project store.Project, outputs []store.Output) []outputJSON {
	res := make([]outputJSON, 0, len(outputs))
	for _, o := range outputs {
		res = append(res, outputJSON{Output: o, Filename: combo.Filename(project.Name, o.Label)})
	}
	return res
}

func (s *server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Store.ListProjects(r.Context())
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

type createProjectRequest struct {
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
	// TrimSilence default true bila tidak dikirim.
	TrimSilence *bool `json:"trim_silence"`
}

func (req createProjectRequest) validate() string {
	switch {
	case req.Name == "":
		return "Nama proyek wajib diisi."
	case utf8.RuneCountInString(req.Name) > 100:
		return "Nama proyek maksimal 100 karakter."
	case !validDimension(req.Width) || !validDimension(req.Height):
		return "Lebar dan tinggi harus bilangan genap antara 240 dan 4096."
	case req.FPS < 1 || req.FPS > 120:
		return "FPS harus antara 1 dan 120."
	}
	return ""
}

func validDimension(n int) bool {
	return n >= 240 && n <= 4096 && n%2 == 0
}

func (s *server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req createProjectRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if msg := req.validate(); msg != "" {
		s.writeError(w, http.StatusBadRequest, msg)
		return
	}

	trim := req.TrimSilence == nil || *req.TrimSilence
	p, err := s.Store.CreateProject(r.Context(), store.NewProject{
		Name: req.Name, Width: req.Width, Height: req.Height, FPS: req.FPS, TrimSilence: trim,
	})
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	if err := s.Layout.EnsureProjectDirs(p.ID); err != nil {
		s.Log.Error("gagal membuat folder proyek", "proyek", p.ID, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal membuat folder proyek.")
		return
	}
	s.writeJSON(w, http.StatusCreated, p)
}

func (s *server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	project, err := s.Store.GetProject(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	clips, err := s.Store.ListClips(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	outputs, err := s.Store.ListOutputs(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	sum, err := s.aiSummary(ctx, id, clips, outputs)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	res := withFilenames(project, outputs)
	withAI(res, sum)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":      project,
		"clips":        clips,
		"outputs":      res,
		"queue_paused": s.Worker.Paused(),
		"stt_enabled":  s.STTEnabled,
		"ai_scoring":   s.ScoreVersion != "",
		"ai_paused":    s.Worker.ScorePaused(),
		"ai_pairs":     aiPairs(sum),
	})
}

func (s *server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteProject(r.Context(), id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	if err := s.Layout.RemoveProject(id); err != nil {
		// Bisa gagal di Windows bila ffmpeg masih memegang file; data di
		// database sudah terhapus, jadi cukup dicatat.
		s.Log.Warn("gagal menghapus folder proyek", "proyek", id, "err", err)
	}
	// Antrian penilaian AI di memori masih berisi pasangan proyek ini; Wake
	// memaksa worker memindai ulang supaya job basi dibuang dan tidak ada
	// panggilan AI untuk klip yang sudah terhapus.
	s.Worker.Wake()
	w.WriteHeader(http.StatusNoContent)
}

type renderRequest struct {
	// Subtitles membakar transkrip setiap klip ke video. Output yang sudah
	// jadi dengan pilihan berbeda dirender ulang.
	Subtitles bool `json:"subtitles"`
}

// handleRender membuat output untuk setiap kombinasi klip yang siap. Body
// boleh kosong (tanpa subtitle).
func (s *server) handleRender(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req renderRequest
	if !s.decodeOptionalJSON(w, r, &req) {
		return
	}
	if req.Subtitles && !s.STTEnabled {
		s.writeError(w, http.StatusBadRequest,
			"Subtitle otomatis butuh transkrip: isi RANGKAI_STT_MODEL di .env, lalu jalankan ulang server.")
		return
	}
	ctx := r.Context()
	if _, err := s.Store.GetProject(ctx, id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	clips, err := s.Store.ListClips(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}

	var pending, failed int
	var duplicate, noTranscript *store.Clip
	labels := map[int64]string{}
	buckets := map[store.Segment][]combo.Item{}
	for _, c := range clips {
		labels[c.ID] = c.Label
		if c.DuplicateOf != nil && duplicate == nil {
			duplicate = &c
		}
		switch c.Status {
		case store.ClipReady:
			buckets[c.Segment] = append(buckets[c.Segment], combo.Item{ID: c.ID, Label: c.Label})
			if c.TranscriptStatus == store.TranscriptFailed && noTranscript == nil {
				noTranscript = &c
			}
		case store.ClipFailed:
			failed++
		default:
			pending++
		}
	}
	if pending > 0 {
		s.writeError(w, http.StatusConflict,
			"Masih ada klip yang sedang diupload atau diproses. Tunggu sampai semuanya siap.")
		return
	}
	if failed > 0 {
		s.writeError(w, http.StatusConflict, "Ada klip yang gagal diproses. Hapus dulu klip tersebut.")
		return
	}
	if duplicate != nil {
		s.writeError(w, http.StatusConflict, fmt.Sprintf(
			"Klip %s mirip dengan %s (rekaman yang sama). Hapus salah satu, atau tandai \"Bukan duplikat\" bila memang berbeda.",
			duplicate.Label, labels[*duplicate.DuplicateOf]))
		return
	}

	if req.Subtitles && noTranscript != nil {
		s.writeError(w, http.StatusConflict, fmt.Sprintf(
			"Transkrip klip %s gagal dibuat. Ulangi transkripnya, atau render tanpa subtitle.", noTranscript.Label))
		return
	}

	combos := combo.Generate(buckets[store.SegmentHook], buckets[store.SegmentBody], buckets[store.SegmentCTA])
	if len(combos) == 0 {
		s.writeError(w, http.StatusConflict, "Isi minimal dua segmen (misalnya Hook dan Body) dengan klip.")
		return
	}
	if req.Subtitles {
		// Klip yang siap sebelum STT diaktifkan belum punya transkrip.
		// Output bersubtitle menunggu sampai transkripnya selesai.
		if _, err := s.Store.QueueTranscripts(ctx); err != nil {
			s.writeStoreError(w, err, "")
			return
		}
	}

	// Output lama yang kombinasinya tidak lagi berlaku dihapus, supaya daftar
	// output selalu sama dengan kombinasi saat ini (mis. setelah CTA ditambahkan
	// ke proyek yang tadinya hanya Hook + Body).
	current := map[string]bool{}
	for _, c := range combos {
		current[c.Key()] = true
	}
	existing, err := s.Store.ListOutputs(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	for _, o := range existing {
		if current[o.ComboKey] {
			continue
		}
		if err := s.Store.DeleteOutput(ctx, o.ID); err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		s.removeFiles(s.Layout.Output(id, o.ID))
	}

	queued := 0
	for _, c := range combos {
		ok, err := s.Store.UpsertOutput(ctx, store.NewOutput{
			ProjectID:  id,
			HookClipID: itemID(c.Hook),
			BodyClipID: itemID(c.Body),
			CTAClipID:  itemID(c.CTA),
			ComboKey:   c.Key(),
			Label:      c.Label(),
			Subtitles:  req.Subtitles,
		})
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		if ok {
			queued++
		}
	}

	// Render juga berarti "nilai ulang": penilaian AI yang gagal dihapus
	// supaya worker mencobanya lagi. Render tidak pernah menunggu AI.
	aiPending := 0
	if s.ScoreVersion != "" {
		if _, err := s.Store.ClearFailedPairScores(ctx, id); err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		outputs, err := s.Store.ListOutputs(ctx, id)
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		sum, err := s.aiSummary(ctx, id, clips, outputs)
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		aiPending = len(sum.Jobs)
	}
	if queued > 0 || req.Subtitles || s.ScoreVersion != "" {
		s.Worker.Wake()
	}
	s.writeJSON(w, http.StatusAccepted, map[string]int{
		"total":      len(combos),
		"queued":     queued,
		"ai_pending": aiPending,
	})
}

func itemID(it *combo.Item) *int64 {
	if it == nil {
		return nil
	}
	id := it.ID
	return &id
}
