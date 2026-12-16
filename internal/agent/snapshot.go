package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"rangkai/internal/score"
	"rangkai/internal/store"
)

// snapshot adalah keadaan proyek yang dibaca ulang di awal setiap ronde,
// prepare, dan execute (spesifikasi §6.2).
type snapshot struct {
	project store.Project
	clips   []store.Clip
	drafts  []store.Draft
	outputs []store.Output
	similar []score.Likeness

	now         time.Time
	queuePaused string
	scorePaused string
	scoreOn     bool
	sttOn       bool
}

// loadSnapshot membaca keadaan proyek terbaru. Proyek yang sudah dihapus
// menghasilkan errProjectDeleted.
func (r *Runner) loadSnapshot(ctx context.Context, projectID int64) (*snapshot, error) {
	st := r.d.Store
	p, err := st.GetProject(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errProjectDeleted
	}
	if err != nil {
		return nil, fmt.Errorf("baca proyek: %w", err)
	}
	clips, err := st.ListClips(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("baca klip: %w", err)
	}
	drafts, err := st.ListDrafts(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("baca draf: %w", err)
	}
	outputs, err := st.ListOutputs(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("baca video: %w", err)
	}
	var looks [][2]int64
	if r.d.Looks != nil {
		looks = r.d.Looks.Looks(ctx, projectID, clips)
	}
	s := &snapshot{
		project: p,
		clips:   clips,
		drafts:  drafts,
		outputs: outputs,
		similar: score.Similar(clips, r.d.ScoreVersion, looks),
		now:     time.Now(),
		scoreOn: r.d.ScoreVersion != "",
		sttOn:   r.d.STTEnabled,
	}
	if r.d.Queue != nil {
		s.queuePaused = r.d.Queue.Paused()
		s.scorePaused = r.d.Queue.ScorePaused()
	}
	return s, nil
}

// byID memetakan id klip ke klipnya.
func (s *snapshot) byID() map[int64]store.Clip {
	m := make(map[int64]store.Clip, len(s.clips))
	for _, c := range s.clips {
		m[c.ID] = c
	}
	return m
}
