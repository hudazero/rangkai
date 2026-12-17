package api

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

type matrixItemScorer interface {
	ScoreMatrixItems(ctx context.Context, input string) ([]ai.MatrixItemPlan, error)
}

type matrixJoinFact struct {
	From            string   `json:"dari"`
	To              string   `json:"ke"`
	ImageDiff       *float64 `json:"selisih_gambar,omitempty"`
	SilenceSec      float64  `json:"jeda_senyap_dtk,omitempty"`
	CutsSpeech      bool     `json:"memotong_ucapan,omitempty"`
	NearSceneChange bool     `json:"dekat_peralihan_adegan,omitempty"`
	BlackOrFrozen   bool     `json:"hitam_atau_beku,omitempty"`
	FaceTransition  bool     `json:"wajah_transisi,omitempty"`
}

type matrixScoreSpec struct {
	Code     string           `json:"kode"`
	Formula  string           `json:"formula,omitempty"`
	Segments []string         `json:"segmen"`
	Joins    []matrixJoinFact `json:"sambungan,omitempty"`
}

const (
	matrixScoreChunk     = 15
	maxMatrixCombos      = 2000
	maxMatrixDrafts      = 125
	largeMatrixThreshold = 32
	maxMatrixScored      = 150
)

func matrixJoinFacts(d store.Draft, byID map[int64]store.Clip, visions map[int64]score.ClipVision, fpMap map[int64]media.Fingerprint, fps int) []matrixJoinFact {
	if fps <= 0 || len(d.Segments) < 2 {
		return nil
	}
	rate := float64(fps)
	facts := make([]matrixJoinFact, 0, len(d.Segments)-1)
	for i := 1; i < len(d.Segments); i++ {
		left, right := d.Segments[i-1], d.Segments[i]
		lc, rc := byID[left.ClipID], byID[right.ClipID]
		outEdge := float64(left.OutFrame) / rate
		inEdge := float64(right.InFrame) / rate
		outAt := max(0, float64(left.OutFrame)-0.5) / rate
		inAt := (float64(right.InFrame) + 0.5) / rate
		f := matrixJoinFact{From: lc.Label, To: rc.Label}
		fpA, okA := fpMap[left.ClipID]
		fpB, okB := fpMap[right.ClipID]
		if okA && okB {
			if diff, ok := fpA.Difference(outAt, fpB, inAt); ok {
				v := math.Round(diff*100) / 100
				f.ImageDiff = &v
			}
		}
		silence := 0.0
		if okA && lc.HasAudio && left.Volume > 0 {
			_, tail := fpA.QuietMargins(float64(left.InFrame)/rate, outEdge)
			silence += tail
		}
		if okB && rc.HasAudio && right.Volume > 0 {
			lead, _ := fpB.QuietMargins(inEdge, float64(right.OutFrame)/rate)
			silence += lead
		}
		f.SilenceSec = math.Round(silence*100) / 100
		f.CutsSpeech = (left.Volume > 0 && speechCrosses(lc, outEdge)) || (right.Volume > 0 && speechCrosses(rc, inEdge))
		if lv, ok := visions[left.ClipID]; ok {
			f.NearSceneChange = nearSceneChange(lv, outAt)
			f.FaceTransition = faceInTransition(lv, outAt)
			if m := lv.Motion; m != nil && m.FreezeStart > 0 && outAt >= m.FreezeStart {
				f.BlackOrFrozen = true
			}
		}
		if rv, ok := visions[right.ClipID]; ok {
			f.NearSceneChange = f.NearSceneChange || nearSceneChange(rv, inAt)
			f.FaceTransition = f.FaceTransition || faceInTransition(rv, inAt)
			if m := rv.Motion; m != nil && inAt < m.BlackEnd {
				f.BlackOrFrozen = true
			}
		}
		facts = append(facts, f)
	}
	return facts
}

func speechCrosses(c store.Clip, at float64) bool {
	for _, ln := range c.TranscriptSegments {
		if strings.TrimSpace(ln.Text) == "" {
			continue
		}
		if ln.Start < at-0.05 && ln.End > at+0.05 {
			return true
		}
	}
	return false
}

func nearSceneChange(v score.ClipVision, at float64) bool {
	if v.Motion == nil {
		return false
	}
	for _, t := range v.Motion.Changes {
		if math.Abs(t-at) < 0.12 {
			return true
		}
	}
	return false
}

func faceInTransition(v score.ClipVision, at float64) bool {
	for _, s := range v.Samples {
		if s.Expression != "transisi" || s.Frame < 1 || s.Frame > len(v.Times) {
			continue
		}
		if math.Abs(v.Times[s.Frame-1]-at) < 0.12 {
			return true
		}
	}
	return false
}

func matrixSpeechNA(d store.Draft, byID map[int64]store.Clip) bool {
	for _, seg := range d.Segments {
		if seg.Volume == 0 {
			continue
		}
		for _, ln := range byID[seg.ClipID].TranscriptSegments {
			if strings.TrimSpace(ln.Text) != "" {
				return false
			}
		}
	}
	return true
}

func matrixAssessment(d store.Draft, plan ai.MatrixItemPlan, scored bool, facts []matrixJoinFact, byID map[int64]store.Clip, visions map[int64]score.ClipVision) ai.MatrixAssessment {
	a := ai.MatrixAssessment{Scored: scored, SpeechNA: matrixSpeechNA(d, byID)}
	if scored && plan.Ratings != nil {
		a.Ratings = *plan.Ratings
	}
	if a.SpeechNA {
		a.Ratings.Speech = nil
	}
	a.Confidence = matrixConfidence(d, a, facts, byID, visions)
	return a
}

func matrixConfidence(d store.Draft, a ai.MatrixAssessment, facts []matrixJoinFact, byID map[int64]store.Clip, visions map[int64]score.ClipVision) int {
	clipPart := 0.0
	for _, seg := range d.Segments {
		c := byID[seg.ClipID]
		v := 0.0
		if _, ok := visions[c.ID]; ok {
			v += 0.7
		}
		if !c.HasAudio || c.TranscriptStatus == store.TranscriptDone {
			v += 0.3
		}
		clipPart += v
	}
	if n := len(d.Segments); n > 0 {
		clipPart /= float64(n)
	}
	joinPart := 1.0
	if len(facts) > 0 {
		have := 0
		for _, f := range facts {
			if f.ImageDiff != nil {
				have++
			}
		}
		joinPart = float64(have) / float64(len(facts))
	}
	aiPart := 0.0
	if a.Scored {
		r := a.Ratings
		need, have := 4, 0
		for _, p := range []*int{r.Visual, r.Product, r.Story, r.Cut} {
			if p != nil {
				have++
			}
		}
		if !a.SpeechNA {
			need++
			if r.Speech != nil {
				have++
			}
		}
		aiPart = 0.4 + 0.6*float64(have)/float64(need)
	}
	return max(0, min(100, int(math.Round(50*aiPart+30*clipPart+20*joinPart))))
}

func (s *server) scoreMissingMatrixItems(ctx context.Context, scorer matrixItemScorer, brief ai.MatrixBrief, clipList []clipTimeline, specs []matrixScoreSpec) map[string]ai.MatrixItemPlan {
	out := make(map[string]ai.MatrixItemPlan, len(specs))
	briefInput := map[string]any{
		"produk_utama": brief.MainProduct,
		"formula":      brief.Formulas,
		"ditolak":      brief.Rejections,
	}
	clipByLabel := make(map[string]clipTimeline, len(clipList))
	for _, cl := range clipList {
		clipByLabel[strings.ToUpper(strings.TrimSpace(cl.Label))] = cl
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	conc := max(4, s.LLMConcurrency)
	sem := make(chan struct{}, conc)

	for start := 0; start < len(specs); start += matrixScoreChunk {
		if ctx.Err() != nil {
			break
		}
		chunk := specs[start:min(start+matrixScoreChunk, len(specs))]
		chunkLabels := make(map[string]bool)
		chunkClips := make([]clipTimeline, 0, len(clipList))
		for _, sp := range chunk {
			for _, seg := range sp.Segments {
				lbl := strings.ToUpper(strings.TrimSpace(seg))
				if lbl == "" || chunkLabels[lbl] {
					continue
				}
				chunkLabels[lbl] = true
				if cl, ok := clipByLabel[lbl]; ok {
					chunkClips = append(chunkClips, cl)
				}
			}
		}
		payload, err := json.Marshal(map[string]any{
			"brief":     briefInput,
			"klip":      chunkClips,
			"kombinasi": chunk,
		})
		if err != nil {
			continue
		}
		wg.Add(1)
		go func(n int, body []byte) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			items, err := scorer.ScoreMatrixItems(ctx, string(body))
			if err != nil {
				s.Log.Warn("penilaian ulang kombinasi AI gagal", "jumlah", n, "err", err)
				return
			}
			mu.Lock()
			for _, it := range items {
				if it.Score <= 0 || it.Code == "" {
					continue
				}
				key := normalizeComboCode(it.Code)
				if _, seen := out[key]; !seen {
					out[key] = it
				}
			}
			mu.Unlock()
		}(len(chunk), payload)
	}
	wg.Wait()
	return out
}
