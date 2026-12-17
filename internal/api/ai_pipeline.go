package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

type aiPipelineRun struct {
	instruction string
	cancel      context.CancelFunc
	done        chan struct{}
	mu          sync.Mutex
	stage       string
}

func (r *aiPipelineRun) stageName() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stage
}

func (r *aiPipelineRun) setStage(stage string) {
	r.mu.Lock()
	r.stage = stage
	r.mu.Unlock()
}

type aiPipelineStatusView struct {
	Running      bool   `json:"running"`
	Stage        string `json:"stage"`
	PendingClips int    `json:"pending_clips"`
	NeedsCompose bool   `json:"needs_compose"`
	CanStart     bool   `json:"can_start"`
	Error        string `json:"error,omitempty"`
}

func (s *server) isAIPipelineRunning(projectID int64) bool {
	_, ok := s.aiPipelines.Load(projectID)
	return ok
}

func (s *server) cancelAIPipeline(projectID int64, timeout time.Duration) {
	v, ok := s.aiPipelines.Load(projectID)
	if !ok {
		return
	}
	run := v.(*aiPipelineRun)
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(timeout):
	}
}

func hasMinActiveSegments(clips []store.Clip) bool {
	segs := make(map[store.Segment]bool, 3)
	for _, c := range clips {
		if c.Status == store.ClipFailed || c.DuplicateOf != nil {
			continue
		}
		if c.Segment.Valid() {
			segs[c.Segment] = true
		}
	}
	return len(segs) >= 2
}

func (s *server) unseenVisionClipIDs(clips []store.Clip) []int64 {
	if s.ScoreVersion == "" {
		return nil
	}
	var ids []int64
	for _, c := range clips {
		if c.Status != store.ClipReady || !score.Planned(c) || c.DurationSec <= 0 {
			continue
		}
		if _, ok := score.Visual(c, s.ScoreVersion); !ok {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

func (s *server) handleStartAIPipeline(w http.ResponseWriter, r *http.Request) {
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
	req.Instruction = trimMatrixRunes(strings.TrimSpace(req.Instruction), 1000)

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
	if !hasMinActiveSegments(clips) {
		s.writeError(w, http.StatusConflict, "Unggah klip minimal di dua bagian (Hook, Body, CTA) sebelum memulai proses AI.")
		return
	}
	if v, exists := s.aiPipelines.Load(id); exists {
		run := v.(*aiPipelineRun)
		s.writeJSON(w, http.StatusOK, map[string]any{
			"started": true,
			"running": true,
			"stage":   run.stageName(),
		})
		return
	}

	s.aiPipelineErr.Delete(id)
	bg := context.Background()
	if s.LLMEnabled && s.ScoreVersion != "" {
		if err := s.Store.SetDraftAI(bg, id); err != nil {
			s.writeStoreError(w, err, "Proyek tidak ditemukan.")
			return
		}
	}
	if s.STTEnabled {
		if _, err := s.Store.QueueProjectTranscripts(bg, id); err != nil {
			s.writeStoreError(w, err, "Gagal mengantrikan transkrip.")
			return
		}
	}
	if ids := s.unseenVisionClipIDs(clips); len(ids) > 0 {
		s.Worker.RetryVision(ids...)
	} else {
		s.Worker.Wake()
	}

	totalTimeout := max(20*time.Minute, s.ComposeTimeout+10*time.Minute)
	runCtx, cancel := context.WithTimeout(context.Background(), totalTimeout)
	run := &aiPipelineRun{
		instruction: req.Instruction,
		cancel:      cancel,
		done:        make(chan struct{}),
		stage:       "norm",
	}
	if actual, loaded := s.aiPipelines.LoadOrStore(id, run); loaded {
		cancel()
		existing := actual.(*aiPipelineRun)
		s.writeJSON(w, http.StatusOK, map[string]any{
			"started": true,
			"running": true,
			"stage":   existing.stageName(),
		})
		return
	}
	go s.runProjectAIPipeline(id, runCtx, run)

	s.writeJSON(w, http.StatusAccepted, map[string]any{
		"started": true,
		"running": true,
		"stage":   run.stageName(),
	})
}

func (s *server) handleStopAIPipeline(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := s.Store.GetProject(ctx, id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.cancelAIPipeline(id, 3*time.Second)
	s.cancelMatrixCompose(id, 3*time.Second)
	s.aiPipelineErr.Delete(id)
	bg := context.WithoutCancel(ctx)
	_ = s.Store.ClearDraftAI(bg, id)
	_ = s.Store.UnqueueProjectTranscripts(bg, id)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"stopped": true,
		"running": false,
	})
}

func isFatalAIPause(msg string) bool {
	return strings.Contains(msg, "API key") || strings.Contains(msg, "model atau alamat")
}

func (s *server) runProjectAIPipeline(id int64, ctx context.Context, run *aiPipelineRun) {
	defer close(run.done)
	defer run.cancel()
	defer s.aiPipelines.Delete(id)

	setErr := func(msg string) {
		if msg != "" && ctx.Err() == nil {
			s.aiPipelineErr.Store(id, msg)
		}
	}

	var lastReadyCount int
	for {
		if ctx.Err() != nil {
			return
		}
		clips, err := s.Store.ListClips(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return
			}
			setErr("Gagal membaca status klip.")
			return
		}
		normPending := false
		readyCount := 0
		needTx := false
		for _, c := range clips {
			if c.Status == store.ClipReady {
				readyCount++
				if s.STTEnabled && c.HasAudio && c.TranscriptStatus == store.TranscriptNone {
					needTx = true
				}
			} else if c.Status != store.ClipFailed {
				normPending = true
			}
		}
		if needTx {
			_, _ = s.Store.QueueProjectTranscripts(ctx, id)
		}
		if readyCount > lastReadyCount {
			lastReadyCount = readyCount
			s.Worker.Wake()
		}
		if !normPending {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(350 * time.Millisecond):
		}
	}

	run.setStage("media")
	clips, err := s.Store.ListClips(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			setErr("Gagal membaca klip sebelum analisis AI.")
		}
		return
	}
	if s.STTEnabled {
		_, _ = s.Store.QueueProjectTranscripts(ctx, id)
	}
	if ids := s.unseenVisionClipIDs(clips); len(ids) > 0 {
		s.Worker.RetryVision(ids...)
	} else {
		s.Worker.Wake()
	}

	for {
		if ctx.Err() != nil {
			return
		}
		clips, err := s.Store.ListClips(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return
			}
			setErr("Gagal membaca status analisis klip.")
			return
		}
		sttPending := false
		for _, c := range clips {
			if c.Status != store.ClipReady || c.DuplicateOf != nil || c.DurationSec <= 0 {
				continue
			}
			if s.STTEnabled && c.HasAudio {
				switch c.TranscriptStatus {
				case store.TranscriptNone, store.TranscriptQueued, store.TranscriptProcessing:
					sttPending = true
				}
			}
		}
		var vision *visionProgress
		if s.LLMEnabled && s.ScoreVersion != "" {
			_, vision = s.clipReviews(clips, true)
		}
		visionPending := vision != nil && !vision.Off && len(vision.Waiting) > 0
		if !visionPending && vision != nil && !vision.Off && vision.Done+vision.Failed < vision.Total {
			if pause := s.Worker.ScorePaused(); pause != "" {
				if isFatalAIPause(pause) {
					setErr(pause)
					return
				}
				visionPending = true
			}
		}
		if !sttPending && !visionPending {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(400 * time.Millisecond):
		}
	}

	run.setStage("compose")
	_, _, status, errMsg := s.composeProjectMatrix(ctx, id, run.instruction)
	if status >= 400 && errMsg != "" && ctx.Err() == nil {
		setErr(errMsg)
	}
}

func (s *server) aiPipelineStatus(id int64, project store.Project, clips []store.Clip, drafts []store.Draft) aiPipelineStatusView {
	view := aiPipelineStatusView{
		CanStart: hasMinActiveSegments(clips),
	}
	if v, ok := s.aiPipelines.Load(id); ok {
		view.Running = true
		view.Stage = v.(*aiPipelineRun).stageName()
	} else if _, composing := s.matrixComposing.Load(id); composing {
		view.Running = true
		view.Stage = "compose"
	}
	if v, ok := s.aiPipelineErr.Load(id); ok {
		view.Error, _ = v.(string)
	}

	visionOff := s.Worker.VisionOff()
	aiActive := view.Running || project.DraftAIAt != nil || project.ArrangedAt != nil
	var readyClips []store.Clip
	for _, c := range clips {
		if c.Status == store.ClipFailed || c.DuplicateOf != nil {
			continue
		}
		if c.Status != store.ClipReady {
			view.PendingClips++
			continue
		}
		readyClips = append(readyClips, c)
		if c.DurationSec <= 0 {
			continue
		}
		needSTT := s.STTEnabled && c.HasAudio && (c.TranscriptStatus == store.TranscriptNone || c.TranscriptStatus == store.TranscriptQueued || c.TranscriptStatus == store.TranscriptProcessing)
		needVis := false
		if s.ScoreVersion != "" && !visionOff && score.Planned(c) {
			if _, ok := score.Visual(c, s.ScoreVersion); !ok {
				failed := false
				if aiActive {
					_, failed = s.Worker.VisionState(c.ID, c.MediaRevision)
				}
				needVis = !failed
			}
		}
		if needSTT || needVis {
			view.PendingClips++
		}
	}

	if len(score.Combos(readyClips, nil)) > 0 {
		clipSig := matrixClipSig(readyClips)
		var brief ai.MatrixBrief
		if project.MatrixBrief != "" {
			_ = json.Unmarshal([]byte(project.MatrixBrief), &brief)
		}
		hasResult := len(drafts) > 0 || len(brief.Rejections) > 0
		view.NeedsCompose = !hasResult || brief.ClipSig != clipSig
	}
	return view
}
