package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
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

type draftRankRequest struct {
	Drafts      []store.DraftRef `json:"drafts"`
	CheckVisual bool             `json:"check_visual"`
	Goal        string           `json:"goal"`
}

type draftRankResult struct {
	Running bool `json:"running"`
	draftRankRequest
	Ranks      []score.DraftRank         `json:"ranks"`
	ClipIDs    []int64                   `json:"clip_ids"`
	Goals      map[string]map[string]int `json:"goals"`
	Variations []score.DraftVariation    `json:"variations"`
}

type draftRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

var (
	errDraftSources = errors.New("Bahan draf berubah selama penilaian. Periksa lalu nilai ulang.")
	errDraftVision  = errors.New("Analisis visual klip pada draf ini masih berjalan. Nilai lagi setelah selesai.")
)

func draftSources(clips []store.Clip) []store.Clip {
	clips = slices.Clone(clips)
	for i := range clips {
		clips[i].VisionVersion, clips[i].VisionJSON = "", ""
	}
	return clips
}

const similarWait = 300 * time.Millisecond

func (s *server) similarClips(ctx context.Context, id int64, clips []store.Clip) []score.Likeness {
	var looks [][2]int64
	if s.Dedup != nil {
		looks = s.Dedup.Looks(ctx, id, clips)
	}
	return score.Similar(clips, s.ScoreVersion, looks)
}

func (s *server) rankDrafts(ctx context.Context, id int64, req draftRankRequest, ranker score.DraftRanker) (draftRankResult, error) {
	out := draftRankResult{draftRankRequest: req}
	p, err := s.Store.GetProject(ctx, id)
	if err != nil {
		return out, err
	}
	drafts, err := s.Store.RankingDrafts(ctx, id, req.Drafts)
	if err != nil {
		return out, err
	}
	clips, err := s.Store.DraftClips(ctx, id, drafts)
	if err != nil {
		return out, err
	}
	if ranker != nil && s.ScoreVersion != "" {
		if err := s.Store.SetDraftAI(ctx, id); err != nil {
			return out, err
		}
		if _, vision := s.clipReviews(clips); len(vision.Waiting) > 0 {
			s.Worker.Wake()
			return out, errDraftVision
		}
	}
	current := func() error {
		if _, err := s.Store.RankingDrafts(ctx, id, req.Drafts); err != nil {
			return err
		}
		sources, err := s.Store.DraftClips(ctx, id, drafts)
		if err == nil && !reflect.DeepEqual(draftSources(sources), draftSources(clips)) {
			err = errDraftSources
		}
		return err
	}
	judge := score.DraftJudge{Ranker: ranker, Cache: score.StoredRanks{Store: s.Store, Project: id, Log: s.Log}, FPS: p.FPS, Version: s.ScoreVersion, Goal: req.Goal}
	ranks, err := judge.RankDrafts(ctx, drafts, clips)
	if err == nil {
		err = current()
	}
	if err != nil {
		return out, err
	}
	if _, ok := s.DraftRanker.(score.JoinReviewer); req.CheckVisual && ok {
		deadline, ok := ctx.Deadline()
		if !ok {
			deadline = time.Now().Add(time.Minute)
		}
		check, cancel := context.WithDeadline(ctx, deadline.Add(-5*time.Second))
		judge.ReviewJoins(check, s.Tools, drafts, clips, ranks, func(clipID int64) string { return s.Layout.Clip(id, clipID) })
		cancel()
		if err := current(); err != nil {
			return out, err
		}
	} else if req.CheckVisual {
		for i := range ranks {
			ranks[i].Warn("Model tidak mendukung pemeriksaan gambar")
		}
	}
	score.NewTwins(p.FPS, clips, s.similarClips(ctx, id, clips)).Note(ranks, drafts)
	if out.Variations, err = score.DraftVariations(drafts, clips); err != nil {
		return out, err
	}
	out.Ranks, out.Goals = ranks, score.DraftGoals
	for _, c := range clips {
		out.ClipIDs = append(out.ClipIDs, c.ID)
	}
	return out, nil
}

func (s *server) handleRankDrafts(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req draftRankRequest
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()
	run := &draftRun{cancel: cancel, done: make(chan struct{})}
	if _, running := s.draftRanking.LoadOrStore(id, run); running {
		s.writeError(w, http.StatusConflict, "Ranking draf proyek ini masih berjalan.")
		return
	}
	defer close(run.done)
	defer s.draftRanking.Delete(id)
	out, err := s.rankDrafts(ctx, id, req, s.DraftRanker)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		s.writeError(w, http.StatusConflict, "Penilaian dibatalkan.")
	case ctx.Err() != nil:
		s.writeError(w, http.StatusGatewayTimeout, "Waktu penilaian habis. Coba lebih sedikit draf.")
	case errors.Is(err, errDraftSources), errors.Is(err, errDraftVision):
		s.writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, score.ErrDraftBudget):
		s.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ai.ErrBadAnswer):
		s.writeError(w, http.StatusBadGateway, "Jawaban AI belum valid. Ranking tidak diterapkan.")
	case errors.Is(err, score.ErrDraftAI):
		s.writeError(w, http.StatusBadGateway, "Layanan AI belum berhasil menilai draf. Coba lagi nanti.")
	case err != nil:
		s.writeDraftError(w, err)
	default:
		raw, err := json.Marshal(req)
		if err == nil {
			err = s.Store.SetLastDraftRank(ctx, id, string(raw))
		}
		if err != nil {
			s.Log.Warn("gagal menyimpan pilihan ranking draf", "proyek", id, "err", err)
		}
		s.writeJSON(w, http.StatusOK, out)
	}
}

func (s *server) handleLastDraftRank(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	raw, err := s.Store.LastDraftRank(r.Context(), id)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	var out draftRankResult
	var req draftRankRequest
	if _, out.Running = s.draftRanking.Load(id); !out.Running && raw != "" && json.Unmarshal([]byte(raw), &req) == nil {
		if score.DraftGoals[req.Goal] == nil {
			req.Goal = score.DefaultGoal
		}
		saved, err := s.rankDrafts(r.Context(), id, req, nil)
		switch {
		case err == nil:
			out = saved
		case errors.Is(err, errDraftSources), errors.Is(err, score.ErrDraftUncached), errors.Is(err, score.ErrDraftBudget),
			errors.Is(err, store.ErrDraftConflict), errors.Is(err, store.ErrDraftMedia),
			errors.Is(err, store.ErrDraftInvalid), errors.Is(err, store.ErrDraftTranscript):
		default:
			s.writeDraftError(w, err)
			return
		}
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *server) handleCancelDraftRank(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if run, ok := s.draftRanking.Load(id); ok {
		run := run.(*draftRun)
		run.cancel()
		select {
		case <-run.done:
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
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
	s.Worker.Wake()
	s.writeJSON(w, status, d)
}

func (s *server) handleAnalyzeDrafts(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if !s.LLMEnabled || s.ScoreVersion == "" {
		s.writeError(w, http.StatusServiceUnavailable, "Model AI belum tersedia.")
		return
	}
	if err := s.Store.SetDraftAI(r.Context(), id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	clips, err := s.Store.ListClips(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	ids := make([]int64, len(clips))
	for i, c := range clips {
		ids[i] = c.ID
	}
	s.Worker.RetryVision(ids...)
	_, vision := s.clipReviews(clips)
	s.writeJSON(w, http.StatusOK, vision)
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

// crossSiteFetch melaporkan apakah browser menandai request ini berasal dari
// situs lain (Sec-Fetch-Site cross-site atau same-site). Request tanpa
// header ini (curl, browser lama) dan dari UI sendiri (same-origin, none)
// tidak dianggap lintas situs.
func crossSiteFetch(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return true
	}
	return false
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
