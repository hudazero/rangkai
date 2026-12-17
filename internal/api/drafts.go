package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/media"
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
		clips[i].VisualVersion, clips[i].VisualChecked = 0, false
		clips[i].BlackStart, clips[i].FrozenEnd, clips[i].HasCard = false, false, false
		clips[i].VisualError = ""
		clips[i].DuplicateIgnored = false
		if clips[i].TranscriptStatus == store.TranscriptQueued || clips[i].TranscriptStatus == store.TranscriptProcessing {
			clips[i].TranscriptStatus = "pending"
		}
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
		if _, vision := s.clipReviews(clips, true); len(vision.Waiting) > 0 {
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

func (s *server) cancelDraftRank(id int64, timeout time.Duration) {
	v, ok := s.draftRanking.Load(id)
	if !ok {
		return
	}
	run := v.(*draftRun)
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(timeout):
	}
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
	var req struct {
		store.Draft
		Caption *string `json:"caption,omitempty"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	status := http.StatusCreated
	if r.Method == http.MethodPut {
		id, ok := s.pathParamID(w, r, "draft")
		if !ok {
			return
		}
		if req.ID != 0 && req.ID != id {
			s.writeError(w, http.StatusBadRequest, "ID draf tidak cocok.")
			return
		}
		req.ID = id
		status = http.StatusOK
	} else if req.ID != 0 {
		s.writeError(w, http.StatusBadRequest, "Draf baru belum memiliki ID.")
		return
	}
	d, err := s.Store.SaveDraft(r.Context(), pid, req.Draft)
	if err != nil {
		s.writeDraftError(w, err)
		return
	}
	if r.Method == http.MethodPut && d.ComboKey != "" {
		_ = s.Store.UpdateProjectMatrixBrief(r.Context(), pid, func(raw string) (string, bool) {
			if strings.TrimSpace(raw) == "" {
				return "", false
			}
			var brief ai.MatrixBrief
			if json.Unmarshal([]byte(raw), &brief) != nil {
				return "", false
			}
			if brief.Scripts == nil {
				brief.Scripts = map[string]ai.MatrixComboScript{}
			}
			cs := brief.Scripts[d.ComboKey]
			if cs.Code == "" {
				cs.Code = d.ComboKey
			}
			if req.Caption != nil {
				cs.Caption = trimMatrixRunes(strings.TrimSpace(*req.Caption), 500)
			}
			for i, seg := range d.Segments {
				if i >= len(cs.Lines) {
					break
				}
				screen := ""
				for _, l := range seg.Layers {
					if l.Type == "text" {
						screen = strings.TrimSpace(l.Text)
						break
					}
				}
				cs.Lines[i].OnScreenText = screen
			}
			brief.Scripts[d.ComboKey] = cs
			encoded, merr := json.Marshal(brief)
			if merr != nil {
				return "", false
			}
			return string(encoded), true
		})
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
	_, vision := s.clipReviews(clips, true)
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
		if err != nil || math.IsNaN(gain) || math.IsInf(gain, 0) {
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
	info, err := f.Stat()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "Gagal membaca media.")
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("ETag", fmt.Sprintf(`"clip-%d-%d-%d-%g-%d-%d"`, pid, id, rev, gain, info.Size(), info.ModTime().UnixNano()))
	http.ServeContent(w, r, "", info.ModTime(), f)
}

type matrixComposer interface {
	ComposeMatrix(ctx context.Context, input string) (ai.MatrixResult, error)
}

func (s *server) cancelMatrixCompose(id int64, timeout time.Duration) {
	v, ok := s.matrixComposing.Load(id)
	if !ok {
		return
	}
	run := v.(*draftRun)
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(timeout):
	}
}

type composeBusySetter interface {
	SetComposeBusy(int)
}

func (s *server) handleComposeMatrix(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Instruction string `json:"instruction"`
	}
	if !s.decodeOptionalJSON(w, r, &req) {
		return
	}
	saved, brief, status, errMsg := s.composeProjectMatrix(context.WithoutCancel(r.Context()), id, req.Instruction)
	if errMsg != "" {
		s.writeError(w, status, errMsg)
		return
	}
	s.writeJSON(w, status, map[string]any{
		"drafts":       saved,
		"matrix_brief": brief,
	})
}

func (s *server) composeProjectMatrix(parentCtx context.Context, id int64, instruction string) ([]store.Draft, ai.MatrixBrief, int, string) {
	instruction = trimMatrixRunes(strings.TrimSpace(instruction), 1000)

	timeout := s.ComposeTimeout
	if timeout <= 0 {
		timeout = 8 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()
	run := &draftRun{cancel: cancel, done: make(chan struct{})}
	if _, running := s.matrixComposing.LoadOrStore(id, run); running {
		return nil, ai.MatrixBrief{}, http.StatusConflict, "Penyusunan matriks AI masih berjalan."
	}
	defer close(run.done)
	defer s.matrixComposing.Delete(id)
	if setter, ok := s.Worker.(composeBusySetter); ok {
		setter.SetComposeBusy(1)
		defer setter.SetComposeBusy(-1)
	}

	project, err := s.Store.GetProject(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ai.MatrixBrief{}, http.StatusNotFound, "Proyek tidak ditemukan."
		}
		return nil, ai.MatrixBrief{}, http.StatusInternalServerError, "Gagal memuat data proyek."
	}
	clips, err := s.Store.ListClips(ctx, id)
	if err != nil {
		return nil, ai.MatrixBrief{}, http.StatusInternalServerError, "Gagal membaca daftar klip."
	}
	var readyClips []store.Clip
	needTranscriptQueue := false
	waitingTranscript := false
	for _, c := range clips {
		if c.Status != store.ClipReady && c.Status != store.ClipFailed {
			return nil, ai.MatrixBrief{}, http.StatusConflict, "Klip masih diproses FFmpeg. Tunggu normalisasi selesai."
		}
		if c.Status != store.ClipReady || c.DuplicateOf != nil || c.DurationSec <= 0 {
			continue
		}
		if s.STTEnabled && c.HasAudio {
			switch c.TranscriptStatus {
			case store.TranscriptNone:
				needTranscriptQueue = true
				waitingTranscript = true
			case store.TranscriptQueued, store.TranscriptProcessing:
				waitingTranscript = true
			}
		}
		readyClips = append(readyClips, c)
	}
	if needTranscriptQueue {
		_, _ = s.Store.QueueProjectTranscripts(ctx, id)
		s.Worker.Wake()
	}
	if waitingTranscript {
		return nil, ai.MatrixBrief{}, http.StatusConflict, "Deteksi suara dan transkrip klip masih berjalan."
	}
	if s.LLMEnabled && s.ScoreVersion != "" {
		if err := s.Store.SetDraftAI(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, ai.MatrixBrief{}, http.StatusNotFound, "Proyek tidak ditemukan."
			}
			return nil, ai.MatrixBrief{}, http.StatusInternalServerError, "Gagal memperbarui status AI proyek."
		}
		_, vision := s.clipReviews(clips, true)
		if vision != nil && !vision.Off && len(vision.Waiting) > 0 {
			s.Worker.Wake()
			return nil, ai.MatrixBrief{}, http.StatusConflict, "Analisis visual timeline klip masih berjalan."
		}
	}

	combos := score.Combos(readyClips, nil)
	if len(combos) == 0 {
		return nil, ai.MatrixBrief{}, http.StatusConflict, "Unggah klip siap minimal di dua bagian (Hook, Body, CTA) dulu."
	}
	if len(combos) > maxMatrixCombos {
		return nil, ai.MatrixBrief{}, http.StatusBadRequest, "Maksimal 2000 kemungkinan kombinasi per proyek."
	}

	clipSig := matrixClipSig(readyClips)
	byID := make(map[int64]store.Clip, len(readyClips))
	visions := make(map[int64]score.ClipVision, len(readyClips))
	reviews := make(map[int64]score.Review, len(readyClips))
	var fpSeeds []store.Draft
	for i := 0; i < len(readyClips); i += 32 {
		end := min(i+32, len(readyClips))
		var seed store.Draft
		for _, c := range readyClips[i:end] {
			seed.Segments = append(seed.Segments, store.DraftSegment{DraftCut: store.DraftCut{ClipID: c.ID}})
		}
		fpSeeds = append(fpSeeds, seed)
	}
	rawFP, err := s.Store.DraftFingerprints(ctx, id, fpSeeds...)
	if err != nil {
		rawFP = map[int64][]byte{}
	}
	fpMap := make(map[int64]media.Fingerprint, len(readyClips))
	for _, c := range readyClips {
		byID[c.ID] = c
		if v, ok := score.Visual(c, s.ScoreVersion); ok {
			visions[c.ID] = v
			reviews[c.ID] = v.Review(c)
		}
		if raw := rawFP[c.ID]; len(raw) > 0 {
			if fp, perr := media.ParseFingerprint(raw); perr == nil {
				fpMap[c.ID] = fp
			}
		}
	}

	fps := project.FPS
	drafts := make([]store.Draft, 0, len(combos))
	for _, cb := range combos {
		d := store.Draft{Name: cb.Label, ComboKey: cb.Key}
		for _, cid := range cb.ClipIDs {
			c := byID[cid]
			totalFrames := max(1, int(math.Round(c.DurationSec*float64(fps))))
			inFrame, outFrame := 0, totalFrames
			if rev, ok := reviews[cid]; ok && rev.Cut != nil {
				tryIn := int(math.Round(rev.Cut.Head * float64(fps)))
				tryOut := totalFrames - int(math.Round(rev.Cut.Tail*float64(fps)))
				if tryOut-tryIn >= fps && tryIn >= 0 && tryOut <= totalFrames {
					inFrame, outFrame = tryIn, tryOut
				}
			}
			d.Segments = append(d.Segments, store.DraftSegment{
				DraftCut: store.DraftCut{
					ClipID:        c.ID,
					MediaRevision: c.MediaRevision,
					SourceGainDB:  c.EditGainDB,
					InFrame:       inFrame,
					OutFrame:      outFrame,
					Volume:        1,
				},
			})
		}
		if cuts, cerr := score.SmartCuts(d, fps, readyClips, rawFP, s.ScoreVersion); cerr == nil {
			for _, cut := range cuts {
				if cut.After >= 1 && cut.After < len(d.Segments) {
					d.Segments[cut.After-1].OutFrame = cut.Out
					d.Segments[cut.After].InFrame = cut.In
				}
			}
		}
		d.Score, d.Reason = scoreMatrixDraftLocal(d, byID, visions, fpMap, fps)
		drafts = append(drafts, d)
	}

	brief := ai.MatrixBrief{
		Mode:          "lokal",
		Instruction:   instruction,
		TotalPossible: len(combos),
		ClipSig:       clipSig,
		Scripts:       map[string]ai.MatrixComboScript{},
	}

	var filteredDrafts []store.Draft
	appliedAI := false
	if s.LLMEnabled {
		if composer, ok := s.DraftRanker.(matrixComposer); ok {
			if aiBrief, kept, applied := s.composeMatrixWithLLM(ctx, composer, instruction, readyClips, byID, visions, reviews, fpMap, combos, drafts, fps); applied {
				brief = aiBrief
				brief.Instruction = instruction
				brief.TotalPossible = len(combos)
				brief.ComboCount = len(kept)
				brief.ExcludedCount = max(0, len(combos)-len(kept))
				brief.ClipSig = clipSig
				brief.Mode = "ai"
				filteredDrafts = kept
				appliedAI = true
			}
		}
	}

	if !appliedAI {
		var rej []ai.MatrixRejection
		filteredDrafts, rej = filterAndScoreMatrixLocal(drafts, byID, visions, fpMap, fps)
		brief.Rejections = rej
		brief.ComboCount = len(filteredDrafts)
		brief.ExcludedCount = max(0, len(combos)-len(filteredDrafts))
		populateLocalBriefDetails(&brief, filteredDrafts, readyClips, byID, visions, fps)
		for _, d := range filteredDrafts {
			sc := brief.Scripts[d.ComboKey]
			assessment := matrixAssessment(d, ai.MatrixItemPlan{}, false, matrixJoinFacts(d, byID, visions, fpMap, fps), byID, visions)
			sc.Assessment = &assessment
			brief.Scripts[d.ComboKey] = sc
		}
	}

	filteredDrafts = trimMatrixDraftsToQuota(len(combos), filteredDrafts, &brief)
	ensureMatrixRecommendations(filteredDrafts, &brief, readyClips, byID, visions)

	briefBytes, err := json.Marshal(brief)
	if err != nil {
		return nil, ai.MatrixBrief{}, http.StatusInternalServerError, "Gagal menyusun ringkasan matriks."
	}
	saved, err := s.Store.ReplaceMatrixDrafts(ctx, id, filteredDrafts, string(briefBytes))
	if err != nil {
		return nil, ai.MatrixBrief{}, http.StatusInternalServerError, "Gagal menyimpan draf matriks."
	}
	return saved, brief, http.StatusOK, ""
}

type clipSpeechSpan struct {
	Start float64 `json:"mulai"`
	End   float64 `json:"selesai"`
	Text  string  `json:"teks"`
}

type clipVisualPhase struct {
	Start          float64 `json:"mulai"`
	End            float64 `json:"selesai"`
	Phase          string  `json:"fase"`
	Summary        string  `json:"ringkasan"`
	ProductVisible string  `json:"produk_terlihat,omitempty"`
}

type clipTimeline struct {
	ClipID       int64             `json:"clip_id"`
	Label        string            `json:"label"`
	Part         store.Segment     `json:"bagian"`
	Duration     float64           `json:"durasi_dtk"`
	TrimIn       float64           `json:"potong_masuk_dtk,omitempty"`
	TrimOut      float64           `json:"potong_keluar_dtk,omitempty"`
	VisualOnly   bool              `json:"tanpa_narasi"`
	Product      string            `json:"produk,omitempty"`
	Keywords     []string          `json:"nama_produk,omitempty"`
	ScreenText   string            `json:"teks_layar,omitempty"`
	Talent       string            `json:"talent,omitempty"`
	Setting      string            `json:"latar,omitempty"`
	Camera       string            `json:"gerakan_kamera,omitempty"`
	SampleTimes  []float64         `json:"detik_sampel,omitempty"`
	VisualPhases []clipVisualPhase `json:"timeline_visual,omitempty"`
	SpeechSpans  []clipSpeechSpan  `json:"timeline_ucapan,omitempty"`
	MotionPct    *int              `json:"gerak_aktif_pct,omitempty"`
	Creative     *ai.Creative      `json:"skor_kreatif,omitempty"`
}

func roundTwoDecimals(v float64) float64 {
	return math.Round(v*100) / 100
}

func phaseVisibility(samples []ai.VisualSample, fromFrame, toFrame int) string {
	hasRagu, hasAbsen := false, false
	for _, s := range samples {
		if s.Frame < fromFrame || s.Frame > toFrame {
			continue
		}
		switch s.Status {
		case "terlihat":
			return "terlihat"
		case "ragu":
			hasRagu = true
		case "absen":
			hasAbsen = true
		}
	}
	if hasRagu {
		return "ragu"
	}
	if hasAbsen {
		return "absen"
	}
	return ""
}

func (s *server) buildClipTimelines(clips []store.Clip) map[int64]clipTimeline {
	out := make(map[int64]clipTimeline, len(clips))
	for _, c := range clips {
		if c.Status != store.ClipReady || c.DuplicateOf != nil || c.DurationSec <= 0 {
			continue
		}
		var vPtr *score.ClipVision
		var revPtr *score.Review
		if s.ScoreVersion != "" {
			if v, ok := score.Visual(c, s.ScoreVersion); ok {
				vPtr = &v
				r := v.Review(c)
				revPtr = &r
			}
		}
		out[c.ID] = buildSingleClipTimeline(c, vPtr, revPtr)
	}
	return out
}

func buildSingleClipTimeline(c store.Clip, v *score.ClipVision, rev *score.Review) clipTimeline {
	dur := roundTwoDecimals(c.DurationSec)
	spans := make([]clipSpeechSpan, 0, len(c.TranscriptSegments))
	for _, seg := range c.TranscriptSegments {
		t := strings.TrimSpace(seg.Text)
		if t == "" {
			continue
		}
		start := max(0.0, roundTwoDecimals(seg.Start))
		end := max(start, roundTwoDecimals(min(c.DurationSec, seg.End)))
		spans = append(spans, clipSpeechSpan{
			Start: start,
			End:   end,
			Text:  trimMatrixRunes(t, 200),
		})
	}
	item := clipTimeline{
		ClipID:      c.ID,
		Label:       c.Label,
		Part:        c.Segment,
		Duration:    dur,
		VisualOnly:  len(spans) == 0,
		SpeechSpans: spans,
	}
	if v != nil {
		item.Product = v.Product
		item.Keywords = v.Keywords
		item.ScreenText = v.Text
		item.Talent = v.Talent
		item.Setting = v.Setting
		item.Camera = v.Camera
		item.Creative = v.Creative
		if len(v.Times) > 0 {
			times := make([]float64, len(v.Times))
			for i, t := range v.Times {
				times[i] = roundTwoDecimals(t)
			}
			item.SampleTimes = times
		}
		t1 := roundTwoDecimals(c.DurationSec / 3)
		t2 := roundTwoDecimals(2 * c.DurationSec / 3)
		if len(v.Times) >= 7 {
			t1 = roundTwoDecimals((v.Times[2] + v.Times[3]) / 2)
			t2 = roundTwoDecimals((v.Times[5] + v.Times[6]) / 2)
		}
		t1 = max(0.0, min(dur, t1))
		t2 = max(t1, min(dur, t2))
		midDesc := strings.TrimSpace(v.Action)
		if ch := strings.TrimSpace(v.Scenes); ch != "" && ch != midDesc {
			if midDesc != "" {
				midDesc += " · " + ch
			} else {
				midDesc = ch
			}
		}
		if midDesc == "" {
			midDesc = v.Setting
		}
		phases := []clipVisualPhase{
			{Start: 0, End: t1, Phase: "Pembuka", Summary: v.Start, ProductVisible: phaseVisibility(v.Samples, 1, 3)},
			{Start: t1, End: t2, Phase: "Tengah", Summary: midDesc, ProductVisible: phaseVisibility(v.Samples, 4, 6)},
			{Start: t2, End: dur, Phase: "Penutup", Summary: v.End, ProductVisible: phaseVisibility(v.Samples, 7, 9)},
		}
		item.VisualPhases = phases
	}
	if rev != nil {
		if rev.Motion != nil {
			act := rev.Motion.Active
			item.MotionPct = &act
		}
		if rev.Cut != nil {
			item.TrimIn = roundTwoDecimals(rev.Cut.Head)
			item.TrimOut = roundTwoDecimals(rev.Cut.Tail)
		}
	}
	return item
}

func normalizeComboCode(s string) string {
	s = strings.NewReplacer("→", "-", "->", "-", "+", "-", "_", "-", ",", "-", " ", "-").Replace(strings.ToUpper(strings.TrimSpace(s)))
	parts := strings.Split(s, "-")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimFunc(p, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "-")
}

func extractClipTokens(s string, validBucket map[string]store.Segment) []string {
	s = strings.ToUpper(strings.TrimSpace(s))
	raw := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := make(map[string]bool)
	var out []string
	for _, tok := range raw {
		if _, ok := validBucket[tok]; ok && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out
}

type matrixRejectionFilter struct {
	clips  map[string]bool
	pairs  map[string]bool
	combos map[string]bool
}

func pairRejectKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}

func newMatrixRejectionFilter(rejections []ai.MatrixRejection, validBucket map[string]store.Segment) matrixRejectionFilter {
	f := matrixRejectionFilter{
		clips:  make(map[string]bool),
		pairs:  make(map[string]bool),
		combos: make(map[string]bool),
	}
	for _, r := range rejections {
		toks := extractClipTokens(r.Target, validBucket)
		if len(toks) == 0 {
			continue
		}
		allSameBucket := true
		firstBucket := validBucket[toks[0]]
		for _, tok := range toks[1:] {
			if validBucket[tok] != firstBucket {
				allSameBucket = false
				break
			}
		}
		switch {
		case len(toks) == 1 || allSameBucket:
			for _, tok := range toks {
				f.clips[tok] = true
			}
		case len(toks) == 2:
			f.pairs[pairRejectKey(toks[0], toks[1])] = true
		default:
			f.combos[strings.Join(toks, "-")] = true
			f.combos[normalizeComboCode(r.Target)] = true
		}
	}
	return f
}

func (f matrixRejectionFilter) blocked(cb score.ComboRef, byID map[int64]store.Clip) bool {
	labels := make([]string, len(cb.ClipIDs))
	for i, cid := range cb.ClipIDs {
		lbl := strings.ToUpper(byID[cid].Label)
		labels[i] = lbl
		if f.clips[lbl] {
			return true
		}
	}
	for i := 0; i < len(labels); i++ {
		for j := i + 1; j < len(labels); j++ {
			if f.pairs[pairRejectKey(labels[i], labels[j])] {
				return true
			}
		}
	}
	if f.combos[strings.Join(labels, "-")] || f.combos[normalizeComboCode(cb.Label)] {
		return true
	}
	return false
}

type parsedFormulaSpec struct {
	name    string
	reason  string
	allowed map[store.Segment]map[string]bool
}

func parseMatrixFormulas(formulas []ai.MatrixFormula, validBucket map[string]store.Segment, byBucket map[store.Segment][]string) []parsedFormulaSpec {
	var specs []parsedFormulaSpec
	addLabels := func(dst map[string]bool, seg store.Segment, list []string) {
		for _, raw := range list {
			u := strings.ToUpper(strings.TrimSpace(raw))
			if u == "" {
				continue
			}
			if strings.HasSuffix(u, "*") {
				prefix := strings.TrimSuffix(u, "*")
				for _, candidate := range byBucket[seg] {
					if prefix == "" || strings.HasPrefix(candidate, prefix) {
						dst[candidate] = true
					}
				}
				continue
			}
			for _, tok := range extractClipTokens(u, validBucket) {
				if validBucket[tok] == seg {
					dst[tok] = true
				}
			}
		}
	}
	for _, f := range formulas {
		allowed := map[store.Segment]map[string]bool{
			store.SegmentHook: {},
			store.SegmentBody: {},
			store.SegmentCTA:  {},
		}
		addLabels(allowed[store.SegmentHook], store.SegmentHook, f.Hooks)
		addLabels(allowed[store.SegmentBody], store.SegmentBody, f.Bodies)
		addLabels(allowed[store.SegmentCTA], store.SegmentCTA, f.CTAs)

		pat := strings.ToUpper(f.Pattern)
		rawTokens := strings.FieldsFunc(pat, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '*'
		})
		for _, tok := range rawTokens {
			if strings.HasSuffix(tok, "*") {
				prefix := strings.TrimSuffix(tok, "*")
				if prefix != "" {
					for _, seg := range []store.Segment{store.SegmentHook, store.SegmentBody, store.SegmentCTA} {
						for _, candidate := range byBucket[seg] {
							if strings.HasPrefix(candidate, prefix) {
								allowed[seg][candidate] = true
							}
						}
					}
				}
				continue
			}
			if seg, ok := validBucket[tok]; ok {
				allowed[seg][tok] = true
			}
		}

		nonEmpty := false
		for _, set := range allowed {
			if len(set) > 0 {
				nonEmpty = true
				break
			}
		}
		if nonEmpty {
			specs = append(specs, parsedFormulaSpec{name: f.Name, reason: f.Reason, allowed: allowed})
		}
	}
	return specs
}

func (p parsedFormulaSpec) matches(cb score.ComboRef, byID map[int64]store.Clip) bool {
	present := make(map[store.Segment]bool, len(cb.ClipIDs))
	for _, cid := range cb.ClipIDs {
		c := byID[cid]
		lbl := strings.ToUpper(c.Label)
		present[c.Segment] = true
		set := p.allowed[c.Segment]
		if len(set) > 0 && !set[lbl] {
			return false
		}
	}
	for seg, set := range p.allowed {
		if len(set) > 0 && !present[seg] {
			return false
		}
	}
	return true
}

func matchAnyFormula(cb score.ComboRef, specs []parsedFormulaSpec, byID map[int64]store.Clip) (parsedFormulaSpec, bool) {
	for _, sp := range specs {
		if sp.matches(cb, byID) {
			return sp, true
		}
	}
	return parsedFormulaSpec{}, false
}

func (s *server) composeMatrixWithLLM(
	ctx context.Context,
	composer matrixComposer,
	instruction string,
	readyClips []store.Clip,
	byID map[int64]store.Clip,
	visions map[int64]score.ClipVision,
	reviews map[int64]score.Review,
	fpMap map[int64]media.Fingerprint,
	combos []score.ComboRef,
	candidates []store.Draft,
	fps int,
) (ai.MatrixBrief, []store.Draft, bool) {
	clipList := make([]clipTimeline, 0, len(readyClips))
	validBucket := make(map[string]store.Segment, len(readyClips))
	byBucket := make(map[store.Segment][]string, 3)
	for _, c := range readyClips {
		lbl := strings.ToUpper(strings.TrimSpace(c.Label))
		validBucket[lbl] = c.Segment
		byBucket[c.Segment] = append(byBucket[c.Segment], lbl)
		var vPtr *score.ClipVision
		if v, ok := visions[c.ID]; ok {
			vPtr = &v
		}
		var revPtr *score.Review
		if rev, ok := reviews[c.ID]; ok {
			revPtr = &rev
		}
		clipList = append(clipList, buildSingleClipTimeline(c, vPtr, revPtr))
	}

	type comboSpec struct {
		ID       int              `json:"id"`
		Code     string           `json:"kode"`
		Segments []string         `json:"segmen"`
		Joins    []matrixJoinFact `json:"sambungan,omitempty"`
	}
	const batchSize = 45
	var finalBrief ai.MatrixBrief
	finalBrief.Scripts = map[string]ai.MatrixComboScript{}
	var filteredDrafts []store.Draft
	clipScripts := make(map[string]ai.MatrixSegmentScript)
	rejSeen := make(map[string]bool)
	appliedAny := false
	scorer, canScore := composer.(matrixItemScorer)
	joinFacts := make([][]matrixJoinFact, len(combos))
	comboLabels := make([][]string, len(combos))
	for i := range combos {
		joinFacts[i] = matrixJoinFacts(candidates[i], byID, visions, fpMap, fps)
		labels := make([]string, len(combos[i].ClipIDs))
		for j, cid := range combos[i].ClipIDs {
			labels[j] = byID[cid].Label
		}
		comboLabels[i] = labels
	}
	if len(combos) > largeMatrixThreshold {
		return s.composeLargeMatrix(ctx, composer, scorer, canScore, instruction, clipList, validBucket, byBucket, combos, candidates, comboLabels, joinFacts, readyClips, byID, visions, fps)
	}

	for start := 0; start < len(combos); start += batchSize {
		end := min(start+batchSize, len(combos))
		batch := make([]comboSpec, 0, end-start)
		codeToIdx := make(map[string]int, end-start)
		for i := start; i < end; i++ {
			batch = append(batch, comboSpec{ID: i + 1, Code: combos[i].Label, Segments: comboLabels[i], Joins: joinFacts[i]})
			codeToIdx[normalizeComboCode(combos[i].Label)] = i
		}
		reqBody := map[string]any{
			"arahan_pengguna": instruction,
			"klip":            clipList,
			"kombinasi":       batch,
		}
		payload, err := json.Marshal(reqBody)
		if err != nil {
			continue
		}
		res, err := composer.ComposeMatrix(ctx, string(payload))
		if err != nil {
			s.Log.Warn("susun matriks AI memakai skor lokal", "err", err)
			continue
		}
		if !appliedAny {
			finalBrief = res.Brief
			finalBrief.Scripts = map[string]ai.MatrixComboScript{}
			for _, cs := range res.Brief.ClipScripts {
				if cs.Label != "" {
					clipScripts[strings.ToUpper(cs.Label)] = cs
				}
			}
			for _, r := range finalBrief.Rejections {
				rejSeen[r.Target+"|"+r.Kind+"|"+r.Reason] = true
			}
			appliedAny = true
		} else {
			for _, cs := range res.Brief.ClipScripts {
				if cs.Label != "" {
					key := strings.ToUpper(cs.Label)
					if _, exists := clipScripts[key]; !exists {
						clipScripts[key] = cs
						finalBrief.ClipScripts = append(finalBrief.ClipScripts, cs)
					}
				}
			}
			for _, r := range res.Brief.Rejections {
				k := r.Target + "|" + r.Kind + "|" + r.Reason
				if !rejSeen[k] && len(finalBrief.Rejections) < 20 {
					rejSeen[k] = true
					finalBrief.Rejections = append(finalBrief.Rejections, r)
				}
			}
		}

		formulaSpecs := parseMatrixFormulas(finalBrief.Formulas, validBucket, byBucket)
		if len(formulaSpecs) == 0 && len(res.Brief.Formulas) > 0 {
			formulaSpecs = parseMatrixFormulas(res.Brief.Formulas, validBucket, byBucket)
		}
		hasStructuredFormulas := len(formulaSpecs) > 0
		rejFilter := newMatrixRejectionFilter(finalBrief.Rejections, validBucket)
		if hasStructuredFormulas {
			for _, sp := range formulaSpecs {
				for _, set := range sp.allowed {
					for lbl := range set {
						delete(rejFilter.clips, lbl)
					}
				}
			}
		}

		matchedPlans := make(map[int]ai.MatrixItemPlan, len(res.Items))
		for _, it := range res.Items {
			resolvedIdx := -1
			if it.Code != "" {
				if idx, ok := codeToIdx[normalizeComboCode(it.Code)]; ok {
					resolvedIdx = idx
				}
			}
			if resolvedIdx < 0 && it.Code == "" && len(it.SegmentScripts) > 0 {
				segParts := make([]string, 0, len(it.SegmentScripts))
				for _, ss := range it.SegmentScripts {
					if tok := strings.ToUpper(strings.TrimSpace(ss.Label)); tok != "" {
						segParts = append(segParts, tok)
					}
				}
				if len(segParts) > 1 {
					if idx, ok := codeToIdx[normalizeComboCode(strings.Join(segParts, "-"))]; ok {
						resolvedIdx = idx
					}
				}
			}
			if resolvedIdx < 0 && it.Code == "" && it.Index >= start+1 && it.Index <= end {
				candIdx := it.Index - 1
				if !hasStructuredFormulas {
					resolvedIdx = candIdx
				} else if _, ok := matchAnyFormula(combos[candIdx], formulaSpecs, byID); ok {
					resolvedIdx = candIdx
				}
			}
			if resolvedIdx >= start && resolvedIdx < end {
				if _, exists := matchedPlans[resolvedIdx]; !exists {
					matchedPlans[resolvedIdx] = it
				}
			}
		}

		type keptCombo struct {
			idx    int
			plan   ai.MatrixItemPlan
			scored bool
		}
		var kept []keptCombo
		for i := start; i < end; i++ {
			plan, ok := matchedPlans[i]
			scored := ok && plan.Score > 0
			var matchedSpec parsedFormulaSpec
			hasSpec := false
			if hasStructuredFormulas {
				matchedSpec, hasSpec = matchAnyFormula(combos[i], formulaSpecs, byID)
				if !ok && hasSpec {
					ok = true
					plan = ai.MatrixItemPlan{
						Formula: matchedSpec.name,
						Caption: finalBrief.MainCaption,
						Reason:  matchedSpec.reason,
					}
				}
			}
			if !ok {
				continue
			}
			if rejFilter.blocked(combos[i], byID) {
				continue
			}
			if strings.TrimSpace(instruction) == "" {
				if conflict := localBrandConflict(candidates[i], byID, visions); conflict != "" {
					target := combos[i].Label
					k := target + "|pasangan|" + conflict
					if !rejSeen[k] && len(finalBrief.Rejections) < 20 {
						rejSeen[k] = true
						finalBrief.Rejections = append(finalBrief.Rejections, ai.MatrixRejection{
							Target: target,
							Kind:   "pasangan",
							Reason: conflict,
						})
					}
					continue
				}
			}
			kept = append(kept, keptCombo{idx: i, plan: plan, scored: scored})
		}

		if canScore {
			var missing []matrixScoreSpec
			for _, k := range kept {
				if !k.scored {
					missing = append(missing, matrixScoreSpec{Code: combos[k.idx].Label, Formula: k.plan.Formula, Segments: comboLabels[k.idx], Joins: joinFacts[k.idx]})
				}
			}
			if len(missing) > 0 {
				got := s.scoreMissingMatrixItems(ctx, scorer, finalBrief, clipList, missing)
				for n := range kept {
					if kept[n].scored {
						continue
					}
					p, found := got[normalizeComboCode(combos[kept[n].idx].Label)]
					if !found {
						continue
					}
					if p.Formula == "" {
						p.Formula = kept[n].plan.Formula
					}
					if p.Caption == "" {
						p.Caption = kept[n].plan.Caption
					}
					if p.Reason == "" {
						p.Reason = kept[n].plan.Reason
					}
					kept[n].plan = p
					kept[n].scored = true
				}
			}
		}

		for _, k := range kept {
			i, plan := k.idx, k.plan
			d := candidates[i]
			d.Segments = slices.Clone(d.Segments)
			for sIdx := range d.Segments {
				d.Segments[sIdx].Layers = slices.Clone(d.Segments[sIdx].Layers)
			}
			d.Score = 0
			if k.scored {
				d.Score = plan.Score
			}
			d.Recommended = k.scored && plan.Recommended
			if plan.Title != "" {
				d.Name = trimMatrixRunes(combos[i].Label+" · "+plan.Title, 100)
			} else {
				d.Name = combos[i].Label
			}
			switch {
			case plan.Reason != "":
				d.Reason = trimMatrixRunes(plan.Reason, 220)
			case !k.scored:
				d.Reason = "Belum dinilai AI satu per satu."
			}
			comboScript := applyMatrixEffects(&d, plan, clipScripts, fps, readyClips, byID, visions)
			assessment := matrixAssessment(d, plan, k.scored, joinFacts[i], byID, visions)
			comboScript.Assessment = &assessment
			finalBrief.Scripts[d.ComboKey] = comboScript
			filteredDrafts = append(filteredDrafts, d)
		}
	}
	return finalBrief, filteredDrafts, appliedAny
}

func applyMatrixEffects(
	d *store.Draft,
	plan ai.MatrixItemPlan,
	clipScripts map[string]ai.MatrixSegmentScript,
	fps int,
	readyClips []store.Clip,
	byID map[int64]store.Clip,
	visions map[int64]score.ClipVision,
) ai.MatrixComboScript {
	backup := slices.Clone(d.Segments)
	for i := range d.Segments {
		backup[i].Layers = slices.Clone(d.Segments[i].Layers)
	}
	edgeQuiet := func(seg store.DraftSegment, start, end int) bool {
		c := byID[seg.ClipID]
		if seg.Volume == 0 || !c.HasAudio || c.TranscriptStatus != store.TranscriptDone || len(c.TranscriptSegments) == 0 {
			return true
		}
		a, b := float64(start)/float64(fps), float64(end)/float64(fps)
		for _, ln := range c.TranscriptSegments {
			if ln.Start < b && ln.End > a {
				return false
			}
		}
		return true
	}
	for i := 0; i+1 < len(d.Segments) && i < len(plan.Transitions); i++ {
		tr := plan.Transitions[i]
		if tr != "fade" && tr != "dissolve" {
			d.Segments[i].Transition = nil
			continue
		}
		left, right := &d.Segments[i], &d.Segments[i+1]
		maxFrames := min(fps, left.Frames()/2, right.Frames()/2)
		frames := min(max(2, int(math.Round(0.25*float64(fps)))), maxFrames)
		if frames < 2 {
			left.Transition = nil
			continue
		}
		if tr == "dissolve" && (!edgeQuiet(*left, left.OutFrame-frames, left.OutFrame) || !edgeQuiet(*right, right.InFrame, right.InFrame+frames)) {
			left.Transition = nil
			continue
		}
		left.Transition = &draftfx.Transition{Type: tr, Frames: frames}
	}

	resolveSegScript := func(idx int, c store.Clip) ai.MatrixSegmentScript {
		var resolved ai.MatrixSegmentScript
		for _, ss := range plan.SegmentScripts {
			if strings.EqualFold(strings.TrimSpace(ss.Label), c.Label) {
				resolved = ss
				break
			}
		}
		if resolved.Label == "" && idx < len(plan.SegmentScripts) && plan.SegmentScripts[idx].Label == "" {
			resolved = plan.SegmentScripts[idx]
		}
		if fb, ok := clipScripts[strings.ToUpper(c.Label)]; ok {
			if resolved.OnScreenText == "" {
				resolved.OnScreenText = fb.OnScreenText
			}
			if resolved.VoiceScript == "" {
				resolved.VoiceScript = fb.VoiceScript
			}
			if resolved.Position == "" {
				resolved.Position = fb.Position
			}
			if resolved.Style == "" {
				resolved.Style = fb.Style
			}
		}
		if idx == len(d.Segments)-1 && resolved.OnScreenText == "" && plan.OverlayText != "" {
			resolved.OnScreenText = plan.OverlayText
		}
		resolved.Label = c.Label
		return resolved
	}

	resolvedScripts := make([]ai.MatrixSegmentScript, len(d.Segments))
	appliedTexts := make([]string, len(d.Segments))
	for i := range d.Segments {
		c := byID[d.Segments[i].ClipID]
		sc := resolveSegScript(i, c)
		resolvedScripts[i] = sc
		hasSpeech := len(c.TranscriptSegments) > 0
		text := cleanMatrixOverlay(sc.OnScreenText, 56)
		if text == "" {
			continue
		}
		pos := sc.Position
		style := sc.Style
		if hasSpeech {
			if utf8.RuneCountInString(text) > 40 {
				continue
			}
			pos = "top"
			if style == "" {
				style = "badge"
			}
		} else {
			if pos == "" {
				pos = "bottom"
			}
			if style == "" {
				if c.Segment == store.SegmentCTA {
					style = "cta"
				} else {
					style = "headline"
				}
			}
		}
		incoming := 0
		if i > 0 {
			incoming = d.Segments[i-1].Overlap()
		}
		limit := d.Segments[i].Advance()
		minDur := max(2, fps/2)
		avail := limit - incoming
		if avail < minDur {
			continue
		}
		pad := min(fps/6, max(0, (avail-minDur)/4))
		startFrame := incoming + pad
		endFrame := limit - pad
		dur := max(minDur, endFrame-startFrame)
		if startFrame+dur > limit {
			dur = limit - startFrame
		}
		if dur >= 2 {
			d.Segments[i].Layers = append(d.Segments[i].Layers, store.DraftLayer{
				Type:           "text",
				Text:           text,
				StartFrame:     startFrame,
				DurationFrames: dur,
				Position:       pos,
				Style:          style,
			})
			appliedTexts[i] = text
		}
	}

	if err := d.Validate(fps, readyClips); err != nil {
		d.Segments = backup
		for i := range appliedTexts {
			appliedTexts[i] = ""
		}
	}

	lines := make([]ai.MatrixScriptLine, 0, len(d.Segments))
	atFrame := 0
	for i, seg := range d.Segments {
		c := byID[seg.ClipID]
		startSec := roundTwoDecimals(float64(atFrame) / float64(fps))
		endSec := roundTwoDecimals(float64(atFrame+seg.Advance()) / float64(fps))
		atFrame += seg.Advance()

		sc := resolvedScripts[i]
		voice := strings.TrimSpace(sc.VoiceScript)
		hasSpeech := len(c.TranscriptSegments) > 0
		if voice == "" && hasSpeech {
			var parts []string
			for _, ln := range c.TranscriptSegments {
				if t := strings.TrimSpace(ln.Text); t != "" {
					parts = append(parts, t)
				}
			}
			voice = trimMatrixRunes(strings.Join(parts, " "), 260)
		}
		visualDesc := ""
		if v, ok := visions[c.ID]; ok {
			visualDesc = trimMatrixRunes(strings.TrimSpace(v.Action), 140)
			if visualDesc == "" {
				visualDesc = trimMatrixRunes(strings.TrimSpace(v.Start), 140)
			}
		}
		screenTxt := appliedTexts[i]
		if screenTxt == "" {
			screenTxt = cleanMatrixOverlay(sc.OnScreenText, 56)
		}
		lines = append(lines, ai.MatrixScriptLine{
			Label:            c.Label,
			Part:             string(c.Segment),
			StartSec:         startSec,
			EndSec:           endSec,
			Visual:           visualDesc,
			OnScreenText:     screenTxt,
			VoiceScript:      voice,
			HasOriginalAudio: hasSpeech,
		})
	}

	return ai.MatrixComboScript{
		Code:    d.ComboKey,
		Formula: plan.Formula,
		Caption: strings.TrimSpace(plan.Caption),
		Lines:   lines,
	}
}

func cleanMatrixOverlay(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '{' || r == '}' || r == '\\' || r == '<' || r == '>' {
			return -1
		}
		return r
	}, s)
	return trimMatrixRunes(strings.TrimSpace(s), maxLen)
}

func filterAndScoreMatrixLocal(
	candidates []store.Draft,
	byID map[int64]store.Clip,
	visions map[int64]score.ClipVision,
	fpMap map[int64]media.Fingerprint,
	fps int,
) ([]store.Draft, []ai.MatrixRejection) {
	kept := make([]store.Draft, 0, len(candidates))
	var rejections []ai.MatrixRejection
	seen := make(map[string]bool)
	for _, cand := range candidates {
		conflictReason := localBrandConflict(cand, byID, visions)
		if conflictReason != "" {
			parts := make([]string, len(cand.Segments))
			for i, seg := range cand.Segments {
				parts[i] = byID[seg.ClipID].Label
			}
			target := strings.Join(parts, " → ")
			if !seen[target] && len(rejections) < 20 {
				seen[target] = true
				rejections = append(rejections, ai.MatrixRejection{
					Target: target,
					Kind:   "pasangan",
					Reason: conflictReason,
				})
			}
			continue
		}
		d := cand
		d.Score, d.Reason = scoreMatrixDraftLocal(d, byID, visions, fpMap, fps)
		kept = append(kept, d)
	}
	return kept, rejections
}

func localBrandConflict(d store.Draft, byID map[int64]store.Clip, visions map[int64]score.ClipVision) string {
	var firstLabel string
	var firstWords []string
	for _, seg := range d.Segments {
		c := byID[seg.ClipID]
		v, ok := visions[seg.ClipID]
		if !ok {
			continue
		}
		words := matrixKeywords(v.Keywords)
		if len(words) == 0 {
			continue
		}
		if len(firstWords) == 0 {
			firstWords = words
			firstLabel = c.Label
			continue
		}
		if !brandTokensOverlap(firstWords, words) {
			return fmt.Sprintf("Produk/merek di %s (%s) berbeda dari %s (%s).", c.Label, words[0], firstLabel, firstWords[0])
		}
	}
	return ""
}

func populateLocalBriefDetails(
	brief *ai.MatrixBrief,
	kept []store.Draft,
	readyClips []store.Clip,
	byID map[int64]store.Clip,
	visions map[int64]score.ClipVision,
	fps int,
) {
	if brief.Scripts == nil {
		brief.Scripts = map[string]ai.MatrixComboScript{}
	}
	for _, d := range kept {
		lines := make([]ai.MatrixScriptLine, 0, len(d.Segments))
		atFrame := 0
		for _, seg := range d.Segments {
			c := byID[seg.ClipID]
			startSec := roundTwoDecimals(float64(atFrame) / float64(fps))
			endSec := roundTwoDecimals(float64(atFrame+seg.Advance()) / float64(fps))
			atFrame += seg.Advance()
			hasSpeech := len(c.TranscriptSegments) > 0
			var speechParts []string
			for _, ln := range c.TranscriptSegments {
				if t := strings.TrimSpace(ln.Text); t != "" {
					speechParts = append(speechParts, t)
				}
			}
			visualDesc := ""
			if v, ok := visions[c.ID]; ok {
				visualDesc = trimMatrixRunes(strings.TrimSpace(v.Action), 140)
				if visualDesc == "" {
					visualDesc = trimMatrixRunes(strings.TrimSpace(v.Start), 140)
				}
			}
			lines = append(lines, ai.MatrixScriptLine{
				Label:            c.Label,
				Part:             string(c.Segment),
				StartSec:         startSec,
				EndSec:           endSec,
				Visual:           visualDesc,
				VoiceScript:      trimMatrixRunes(strings.Join(speechParts, " "), 260),
				HasOriginalAudio: hasSpeech,
			})
		}
		brief.Scripts[d.ComboKey] = ai.MatrixComboScript{
			Code:  d.ComboKey,
			Lines: lines,
		}
	}
	if len(kept) > 0 && len(brief.Formulas) == 0 {
		best := kept[0]
		for _, d := range kept[1:] {
			if d.Score > best.Score {
				best = d
			}
		}
		parts := make([]string, len(best.Segments))
		for i, seg := range best.Segments {
			parts[i] = byID[seg.ClipID].Label
		}
		brief.Formulas = []ai.MatrixFormula{{
			Name:    "Formula Lokal Konsisten",
			Pattern: strings.Join(parts, " → "),
			Reason:  fmt.Sprintf("%d dari %d kemungkinan lolos seleksi kecocokan produk.", len(kept), max(len(kept), brief.TotalPossible)),
		}}
	}
	_ = readyClips
}

func scoreMatrixDraftLocal(d store.Draft, byID map[int64]store.Clip, visions map[int64]score.ClipVision, fpMap map[int64]media.Fingerprint, fps int) (int, string) {
	scoreVal := 68.0
	var notes []string
	var creativeSum, creativeN int
	var hookRating int
	for i, seg := range d.Segments {
		if v, ok := visions[seg.ClipID]; ok && v.Creative != nil {
			if i == 0 {
				hookRating = v.Creative.Hook
			}
			creativeSum += v.Creative.Hook + v.Creative.Appeal + v.Creative.Composition + v.Creative.Retention
			creativeN += 4
		}
		if i+1 < len(d.Segments) {
			next := d.Segments[i+1]
			fpA, okA := fpMap[seg.ClipID]
			fpB, okB := fpMap[next.ClipID]
			if okA && okB {
				atA := max(0, float64(seg.OutFrame)-0.5) / float64(fps)
				atB := (float64(next.InFrame) + 0.5) / float64(fps)
				if diff, ok := fpA.Difference(atA, fpB, atB); ok {
					scoreVal += 8.0 * (1.0 - min(1.0, diff*2.0))
				}
			}
		}
	}
	if creativeN > 0 {
		avg := float64(creativeSum) / float64(creativeN)
		scoreVal += (avg - 3.0) * 8.0
	}
	if hookRating >= 4 {
		scoreVal += 4
		notes = append(notes, "Hook visual kuat")
	} else if hookRating > 0 && hookRating <= 2 {
		scoreVal -= 6
	}
	silent := 0
	for _, seg := range d.Segments {
		if c := byID[seg.ClipID]; len(c.TranscriptSegments) == 0 {
			silent++
		}
	}
	if silent == len(d.Segments) {
		notes = append(notes, "alur visual dirapikan otomatis")
	} else {
		notes = append(notes, "alur visual & ucapan selaras")
	}
	final := max(45, min(95, int(math.Round(scoreVal))))
	return final, strings.Join(notes, ", ")
}

var genericBrandTokens = map[string]bool{
	"produk":  true,
	"product": true,
	"botol":   true,
	"bottle":  true,
	"kotak":   true,
	"box":     true,
	"kaleng":  true,
	"can":     true,
	"kemasan": true,
	"pack":    true,
	"cangkir": true,
	"cup":     true,
	"gelas":   true,
	"mug":     true,
	"kaca":    true,
	"sachet":  true,
	"kantong": true,
	"teh":     true,
	"tea":     true,
	"herbal":  true,
	"minuman": true,
	"drink":   true,
	"seduhan": true,
	"hijau":   true,
	"kuning":  true,
	"hangat":  true,
	"alami":   true,
}

func matrixKeywords(words []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range words {
		tokens := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(raw)), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		var kept []string
		for _, tok := range tokens {
			if genericBrandTokens[tok] {
				continue
			}
			kept = append(kept, tok)
		}
		joined := strings.Join(kept, "")
		if joined != "" && !seen[joined] {
			seen[joined] = true
			out = append(out, joined)
		}
	}
	return out
}

func runeEditDistance(a, b []rune) int {
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func sameBrandToken(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if min(len(ra), len(rb)) < 6 {
		return false
	}
	if len(ra)-len(rb) > 1 || len(rb)-len(ra) > 1 {
		return false
	}
	return runeEditDistance(ra, rb) <= 1
}

func brandTokensOverlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if sameBrandToken(x, y) {
				return true
			}
		}
	}
	return false
}

func ensureMatrixRecommendations(drafts []store.Draft, brief *ai.MatrixBrief, readyClips []store.Clip, byID map[int64]store.Clip, visions map[int64]score.ClipVision) {
	silent := 0
	for _, c := range readyClips {
		if len(c.TranscriptSegments) == 0 {
			silent++
		}
	}
	if len(drafts) == 0 {
		if brief.Summary == "" {
			brief.Summary = fmt.Sprintf("Dari %d klip (%d kemungkinan), AI tidak menemukan pasangan yang konsisten tanpa bentrokan produk atau cerita.", len(readyClips), brief.TotalPossible)
		}
		if brief.VisualNote == "" && silent > 0 {
			brief.VisualNote = fmt.Sprintf("%d klip tanpa narasi terbaca lewat timeline visual.", silent)
		}
		return
	}
	order := make([]int, len(drafts))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return drafts[order[a]].Score > drafts[order[b]].Score
	})
	maxRec := min(8, max(1, (len(drafts)+3)/4))
	recCount := 0
	for _, d := range drafts {
		if d.Recommended {
			recCount++
		}
	}
	if recCount == 0 {
		for k := 0; k < maxRec && k < len(order); k++ {
			if drafts[order[k]].Score <= 0 {
				break
			}
			drafts[order[k]].Recommended = true
		}
	} else if recCount > maxRec {
		kept := 0
		for _, idx := range order {
			if !drafts[idx].Recommended {
				continue
			}
			kept++
			if kept > maxRec {
				drafts[idx].Recommended = false
			}
		}
	}
	if brief.Summary == "" {
		brief.Summary = fmt.Sprintf("AI menyaring %d kombinasi lolos formula dari %d kemungkinan (%d klip siap).", len(drafts), max(len(drafts), brief.TotalPossible), len(readyClips))
	}
	if brief.TopPattern == "" && len(order) > 0 {
		best := drafts[order[0]]
		parts := make([]string, len(best.Segments))
		for i, seg := range best.Segments {
			parts[i] = byID[seg.ClipID].Label
		}
		brief.TopPattern = fmt.Sprintf("Pola teratas: %s (skor %d)", strings.Join(parts, " → "), best.Score)
	}
	if brief.VisualNote == "" {
		if silent == len(readyClips) {
			brief.VisualNote = "Semua klip murni visual tanpa narasi; script layar & ritme disusun dari timeline visual."
		} else if silent > 0 {
			brief.VisualNote = fmt.Sprintf("%d klip tanpa narasi dilengkapi teks/naskah agar selaras dengan klip bersuara.", silent)
		}
	}
	if brief.MainProduct == "" {
		for _, c := range readyClips {
			if v, ok := visions[c.ID]; ok && v.Product != "" {
				brief.MainProduct = trimMatrixRunes(v.Product, 80)
				break
			}
		}
	}
}

func matrixClipSig(clips []store.Clip) string {
	rows := make([]string, len(clips))
	for i, c := range clips {
		rows[i] = fmt.Sprintf("%d:%d:%s:%d:%s", c.ID, c.MediaRevision, c.TranscriptStatus, len(c.TranscriptSegments), c.VisionVersion)
	}
	sort.Strings(rows)
	sum := sha256.Sum256([]byte("formula-v3|" + strings.Join(rows, ",")))
	return hex.EncodeToString(sum[:8])
}

func trimMatrixRunes(s string, maxLen int) string {
	if maxLen <= 0 || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	r := []rune(s)
	return string(r[:maxLen-1]) + "…"
}

func (s *server) handleRenderDraftBatch(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Drafts    []store.DraftRef `json:"drafts"`
		Subtitles bool             `json:"subtitles"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if len(req.Drafts) == 0 || len(req.Drafts) > 125 {
		s.writeError(w, http.StatusBadRequest, "Pilih 1–125 draf untuk dirender.")
		return
	}
	if req.Subtitles && !s.STTEnabled {
		s.writeError(w, http.StatusBadRequest, "Pengaturan subtitle tidak tersedia di server ini.")
		return
	}
	seen := make(map[int64]int64, len(req.Drafts))
	refs := make([]store.DraftRef, 0, len(req.Drafts))
	for _, ref := range req.Drafts {
		if ref.ID < 1 || ref.Revision < 1 {
			s.writeError(w, http.StatusBadRequest, "Referensi draf tidak valid.")
			return
		}
		if prev, dup := seen[ref.ID]; dup {
			if prev != ref.Revision {
				s.writeError(w, http.StatusBadRequest, "Revisi draf duplikat tidak cocok.")
				return
			}
			continue
		}
		seen[ref.ID] = ref.Revision
		refs = append(refs, ref)
	}

	lock := s.render.lock(pid)
	lock.Lock()
	queued := 0
	existing := 0
	labels := make([]string, 0, len(refs))
	for _, ref := range refs {
		label, q, err := s.Store.QueueDraft(r.Context(), pid, ref.ID, ref.Revision, req.Subtitles)
		if err != nil {
			lock.Unlock()
			s.writeDraftError(w, err)
			return
		}
		if q {
			queued++
		} else {
			existing++
		}
		labels = append(labels, label)
	}
	lock.Unlock()
	if queued > 0 {
		s.Worker.Wake()
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"queued":   queued,
		"existing": existing,
		"labels":   labels,
	})
}
