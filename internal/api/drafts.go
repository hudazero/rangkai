package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/score"
	"rangkai/internal/store"
	draftfx "rangkai/internal/timeline"
)

func (s *server) writeDraftError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrDraftConflict), errors.Is(err, store.ErrDraftMedia), errors.Is(err, store.ErrDraftTranscript):
		s.writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrDraftInvalid), errors.Is(err, store.ErrDraftLayer), errors.Is(err, store.ErrDraftOverlap),
		errors.Is(err, draftfx.ErrCamera), errors.Is(err, draftfx.ErrTransition), errors.Is(err, draftfx.ErrLayerBoundary):
		s.writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.writeStoreError(w, err, "Proyek atau draf tidak ditemukan.")
	}
}

func (s *server) handleDraftCuts(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var d store.Draft
	if !s.decodeJSON(w, r, &d) {
		return
	}
	ctx := r.Context()
	p, err := s.Store.GetProject(ctx, id)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	clips, err := s.Store.DraftClips(ctx, id, []store.Draft{d})
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	raw, err := s.Store.DraftFingerprints(ctx, id, d)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	cuts, err := score.SmartCuts(d, p.FPS, clips, raw, s.ScoreVersion)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, cuts)
}

func (s *server) handleRankDrafts(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Drafts      []store.DraftRef `json:"drafts"`
		CheckVisual bool             `json:"check_visual"`
		Goal        string           `json:"goal"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if len(req.Drafts) == 0 || len(req.Drafts) > ai.MaxRankCandidates {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("Pilih 1–%d draf tersimpan.", ai.MaxRankCandidates))
		return
	}
	if req.Goal == "" {
		req.Goal = score.DefaultGoal
	}
	if score.DraftGoals[req.Goal] == nil {
		s.writeError(w, http.StatusBadRequest, "Tujuan konten tidak dikenal.")
		return
	}
	if !s.LLMEnabled || s.DraftRanker == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Model AI belum tersedia.")
		return
	}
	if _, running := s.draftRanking.LoadOrStore(id, true); running {
		s.writeError(w, http.StatusConflict, "Ranking draf proyek ini masih berjalan.")
		return
	}
	defer s.draftRanking.Delete(id)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	p, err := s.Store.GetProject(ctx, id)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	drafts, err := s.Store.RankingDrafts(ctx, id, req.Drafts)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	clips, err := s.Store.DraftClips(ctx, id, drafts)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	ranks, err := score.RankDrafts(ctx, s.DraftRanker, drafts, clips, p.FPS, s.ScoreVersion, req.Goal)
	switch {
	case ctx.Err() != nil:
		if r.Context().Err() == nil {
			s.writeError(w, http.StatusGatewayTimeout, "Waktu penilaian habis. Coba lebih sedikit draf.")
		}
		return
	case errors.Is(err, score.ErrDraftBudget):
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, ai.ErrBadAnswer):
		s.writeError(w, http.StatusBadGateway, "Jawaban AI belum valid. Ranking tidak diterapkan.")
		return
	case errors.Is(err, score.ErrDraftAI):
		s.writeError(w, http.StatusBadGateway, "Layanan AI belum berhasil menilai draf. Coba lagi nanti.")
		return
	case err != nil:
		s.writeDraftError(w, err)
		return
	}
	current := func() bool {
		if r.Context().Err() != nil {
			return false
		}
		if _, err := s.Store.RankingDrafts(ctx, id, req.Drafts); err != nil {
			s.writeDraftError(w, err)
			return false
		}
		sources, err := s.Store.DraftClips(ctx, id, drafts)
		if err != nil {
			s.writeDraftError(w, err)
			return false
		}
		if !reflect.DeepEqual(sources, clips) {
			s.writeError(w, http.StatusConflict, "Bahan draf berubah selama penilaian. Periksa lalu nilai ulang.")
			return false
		}
		return true
	}
	if !current() {
		return
	}
	if req.CheckVisual {
		reviewer, ok := s.DraftRanker.(score.JoinReviewer)
		if ok {
			deadline, _ := ctx.Deadline()
			check, cancelCheck := context.WithDeadline(ctx, deadline.Add(-5*time.Second))
			score.ReviewDraftJoins(check, reviewer, s.Tools, drafts, ranks, p.FPS, func(clipID int64) string { return s.Layout.Clip(id, clipID) })
			cancelCheck()
			if !current() {
				return
			}
		} else {
			for i := range ranks {
				ranks[i].Warn("Model tidak mendukung pemeriksaan gambar")
			}
		}
	}
	ids := make([]int64, len(clips))
	for i, c := range clips {
		ids[i] = c.ID
	}
	variations, err := score.DraftVariations(drafts, clips)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ranks": ranks, "clip_ids": ids, "goals": score.DraftGoals, "variations": variations})
}

func (s *server) handleGetDraft(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.pathID(w, r)
	if !ok {
		return
	}
	id, ok := s.pathParamID(w, r, "draft")
	if !ok {
		return
	}
	d, err := s.Store.GetDraft(r.Context(), pid, id)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, d)
}

func (s *server) handleSaveDraft(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var d store.Draft
	if !s.decodeJSON(w, r, &d) {
		return
	}
	status := http.StatusCreated
	if r.Method == http.MethodPut {
		id, ok := s.pathParamID(w, r, "draft")
		if !ok {
			return
		}
		if d.ID != 0 && d.ID != id {
			s.writeError(w, http.StatusBadRequest, "ID draf tidak cocok.")
			return
		}
		d.ID = id
		status = http.StatusOK
	} else if d.ID != 0 {
		s.writeError(w, http.StatusBadRequest, "Draf baru belum memiliki ID.")
		return
	}
	d, err := s.Store.SaveDraft(r.Context(), pid, d)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	s.writeJSON(w, status, d)
}

func (s *server) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.pathID(w, r)
	if !ok {
		return
	}
	id, ok := s.pathParamID(w, r, "draft")
	if !ok {
		return
	}
	rev, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil || rev < 1 {
		s.writeError(w, http.StatusBadRequest, "Revisi draf tidak valid.")
		return
	}
	if err := s.Store.DeleteDraft(r.Context(), pid, id, rev); err != nil {
		s.writeDraftError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleRenderDraft(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.pathID(w, r)
	if !ok {
		return
	}
	id, ok := s.pathParamID(w, r, "draft")
	if !ok {
		return
	}
	var request struct {
		Revision  int64 `json:"revision"`
		Subtitles bool  `json:"subtitles"`
	}
	if !s.decodeJSON(w, r, &request) {
		return
	}
	if request.Revision < 1 || request.Subtitles && !s.STTEnabled {
		s.writeError(w, http.StatusBadRequest, "Periksa revisi dan pengaturan subtitle.")
		return
	}
	lock := s.render.lock(pid)
	lock.Lock()
	label, queued, err := s.Store.QueueDraft(r.Context(), pid, id, request.Revision, request.Subtitles)
	lock.Unlock()
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	if queued {
		s.Worker.Wake()
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"label": label, "queued": queued})
}

func (s *server) handleDraftMedia(w http.ResponseWriter, r *http.Request) {
	if crossSiteFetch(r) {
		s.writeError(w, http.StatusForbidden, "Akses media ditolak.")
		return
	}
	pid, ok := s.pathID(w, r)
	if !ok {
		return
	}
	id, ok := s.pathParamID(w, r, "clip")
	if !ok {
		return
	}
	rev, err := strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
	if err != nil || rev < 0 {
		s.writeError(w, http.StatusBadRequest, "Revisi media tidak valid.")
		return
	}
	var gain float64
	if value := r.URL.Query().Get("gain"); value != "" {
		gain, err = strconv.ParseFloat(value, 64)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "Volume sumber tidak valid.")
			return
		}
	}
	f, err := os.Open(s.Layout.Clip(pid, id))
	if err != nil {
		s.writeError(w, http.StatusNotFound, "Media tidak tersedia.")
		return
	}
	defer f.Close()
	if err := s.Store.CheckDraftMedia(r.Context(), pid, id, rev, gain); err != nil {
		if errors.Is(err, store.ErrDraftMedia) {
			s.writeDraftError(w, err)
		} else {
			s.writeStoreError(w, err, "Media tidak tersedia.")
		}
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("ETag", fmt.Sprintf(`"clip-%d-%d-%d-%g"`, pid, id, rev, gain))
	http.ServeContent(w, r, "", time.Time{}, f)
}
