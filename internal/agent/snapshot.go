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
	project  store.Project
	clips    []store.Clip
	outputs  []store.Output
	arranged bool
	// sum hanya ada bila penilaian AI aktif dan proyek sudah disusun; logika
	// sama dengan api.aiSummary (lihat parity_test.go).
	sum     *score.Summary
	planned []score.ComboRef // score.Combos(clips, score.Planned)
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
	outputs, err := st.ListOutputs(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("baca video: %w", err)
	}
	var looks [][2]int64
	if r.d.Looks != nil {
		looks = r.d.Looks.Looks(ctx, projectID, clips)
	}
	s := &snapshot{
		project:  p,
		clips:    clips,
		outputs:  outputs,
		arranged: p.ArrangedAt != nil || store.HasComboOutput(outputs),
		planned:  score.Combos(clips, score.Planned),
		similar:  score.Similar(clips, r.d.ScoreVersion, looks),
		now:      time.Now(),
		scoreOn:  r.d.ScoreVersion != "",
		sttOn:    r.d.STTEnabled,
	}
	if r.d.Queue != nil {
		s.queuePaused = r.d.Queue.Paused()
		s.scorePaused = r.d.Queue.ScorePaused()
	}
	if s.scoreOn && s.arranged {
		pairs, err := st.ListPairScores(ctx, projectID)
		if err != nil {
			return nil, fmt.Errorf("baca penilaian pasangan: %w", err)
		}
		ranks, err := st.ListSlotRanks(ctx, projectID)
		if err != nil {
			return nil, fmt.Errorf("baca urutan lanjutan: %w", err)
		}
		sum := score.Build(score.Input{
			PairVersion: r.d.ScoreVersion,
			RankVersion: r.d.RankVersion,
			Clips:       clips,
			Pairs:       pairs,
			Ranks:       ranks,
		})
		s.sum = &sum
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

// order adalah urutan kombinasi seperti ai_combos: urutan saran sum.Order
// bila lengkap, selain itu urutan score.Combos.
func (s *snapshot) order() []score.ComboRef {
	if s.sum != nil && len(s.sum.Order) == len(s.planned) {
		return s.sum.Order
	}
	return s.planned
}

// liveKeys adalah combo_key yang masih berlaku (sama dengan api.liveCombos).
func liveKeys(clips []store.Clip) map[string]bool {
	refs := score.Combos(clips, nil)
	live := make(map[string]bool, len(refs))
	for _, r := range refs {
		live[r.Key] = true
	}
	return live
}
