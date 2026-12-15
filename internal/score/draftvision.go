package score

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/store"
)

const (
	maxVisualDrafts   = 5
	maxVisualJoins    = 12
	maxJoinsPerSource = 2
)

type JoinReviewer interface {
	ReviewJoins(context.Context, []byte, int) ([]ai.JoinVerdict, error)
}

type DraftJoin struct {
	After  int    `json:"after"`
	Score  *int   `json:"score"`
	Reason string `json:"reason"`
}

func joinFrame(seg store.DraftSegment, local int, path func(int64) string) media.JoinFrame {
	f := media.JoinFrame{Path: path(seg.ClipID), Frame: seg.InFrame + local}
	if seg.Camera != nil {
		f.Camera = *seg.Camera
		f.Length, f.Local = seg.Frames(), local
	}
	for _, l := range seg.Layers {
		if l.Type != "video" || local < l.StartFrame || local >= l.StartFrame+l.Frames() {
			continue
		}
		n := l.InFrame + local - l.StartFrame
		if l.Position == "" || l.Position == "full" {
			return media.JoinFrame{Path: path(l.ClipID), Frame: n}
		}
		f.Inset = media.VideoOverlay{VideoRange: media.VideoRange{Path: path(l.ClipID), In: n, Out: n + 1}, Position: l.Position, WidthPct: l.WidthPct}
		break
	}
	return f
}

func joinPair(parts []store.DraftSegment, after int, path func(int64) string) (media.JoinPair, bool) {
	a, b := parts[after-1], parts[after]
	last := a.Advance() - 1 - a.Fade()/2
	first := a.Overlap() + (a.Fade()+1)/2
	if after >= 2 {
		prev := parts[after-2]
		if last < prev.Overlap()+(prev.Fade()+1)/2 {
			return media.JoinPair{}, false
		}
	}
	if first >= b.Advance()-b.Fade()/2 {
		return media.JoinPair{}, false
	}
	return media.JoinPair{joinFrame(a, last, path), joinFrame(b, first, path)}, true
}

type joinTarget struct {
	rank  int
	after int
}

func planJoins(drafts []store.Draft, ranks []DraftRank, path func(int64) string) ([]media.JoinPair, map[media.JoinPair][]joinTarget) {
	byID := make(map[int64][]store.DraftSegment, len(drafts))
	for _, d := range drafts {
		byID[d.ID] = d.Segments
	}
	var candidates [][]joinTarget
	for i, r := range ranks {
		n := len(byID[r.ID]) - 1
		if n < 1 {
			continue
		}
		if len(candidates) == maxVisualDrafts {
			break
		}
		ranks[i].JoinCount = n
		row := make([]joinTarget, n)
		for j := range row {
			row[j] = joinTarget{i, j + 1}
		}
		if r.Review > 1 {
			j := min(r.Review, n) - 1
			row[0], row[j] = row[j], row[0]
		}
		candidates = append(candidates, row)
	}
	var pairs []media.JoinPair
	targets := make(map[media.JoinPair][]joinTarget)
	perSource := make(map[int64]int)
	for j := 0; ; j++ {
		more := false
		for _, row := range candidates {
			if j >= len(row) {
				continue
			}
			more = true
			t := row[j]
			parts := byID[ranks[t.rank].ID]
			pair, ok := joinPair(parts, t.after, path)
			if !ok {
				continue
			}
			if _, seen := targets[pair]; !seen {
				source := parts[t.after-1].ClipID
				if len(pairs) >= maxVisualJoins || perSource[source] >= maxJoinsPerSource {
					continue
				}
				perSource[source]++
				pairs = append(pairs, pair)
			}
			targets[pair] = append(targets[pair], t)
		}
		if !more {
			break
		}
	}
	return pairs, targets
}

func (r *DraftRank) applyVisualReview(failure string) {
	if r.JoinCount == 0 {
		return
	}
	slices.SortFunc(r.Joins, func(a, b DraftJoin) int { return cmp.Compare(a.After, b.After) })
	sum, checked := 0, 0
	for _, j := range r.Joins {
		if j.Score != nil {
			sum += *j.Score
			checked++
		}
	}
	if len(r.Joins) < r.JoinCount {
		if failure == "" {
			failure = "Sebagian sambungan tidak diperiksa karena batas sampel atau transisi bertumpuk"
		}
		r.Warnings = append(r.Warnings, failure)
	}
	if checked == 0 || r.Score == nil {
		return
	}
	prior, hasPrior := r.Aspects["visual"]
	if checked < r.JoinCount && !hasPrior {
		return
	}
	r.Aspects["visual"] = (sum + (r.JoinCount-checked)*prior + r.JoinCount/2) / r.JoinCount
	r.VisualUpdated = true
	r.calculateScore()
}

func ReviewDraftJoins(ctx context.Context, reviewer JoinReviewer, tools media.Tools, drafts []store.Draft, ranks []DraftRank, fps int, path func(int64) string) {
	pairs, targets := planJoins(drafts, ranks, path)
	failure := ""
	for group := range slices.Chunk(pairs, media.JoinSheetRows) {
		if ctx.Err() != nil {
			failure = "Waktu pemeriksaan gambar habis"
			break
		}
		sheet, err := tools.JoinSheet(ctx, group, fps)
		if err != nil {
			failure = "Sebagian gambar sambungan gagal dibaca"
			continue
		}
		verdicts, err := reviewer.ReviewJoins(ctx, sheet, len(group))
		if err != nil || len(verdicts) != len(group) {
			switch {
			case errors.Is(err, ai.ErrNoVision):
				failure = "Model AI tidak menerima gambar"
			case ctx.Err() != nil:
				failure = "Waktu pemeriksaan gambar habis"
			default:
				failure = "Penilaian gambar sambungan tidak tersedia"
			}
			break
		}
		for i, v := range verdicts {
			for _, t := range targets[group[i]] {
				r := &ranks[t.rank]
				r.Joins = append(r.Joins, DraftJoin{After: t.after, Score: v.Score, Reason: rankReason(v.Reason)})
			}
		}
	}
	for i := range ranks {
		ranks[i].applyVisualReview(failure)
	}
	slices.SortStableFunc(ranks, func(a, b DraftRank) int { return descNil(a.Score, b.Score) })
}
