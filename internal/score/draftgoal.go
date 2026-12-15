package score

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

const DefaultGoal = "balanced"

var DraftGoals = map[string]map[string]int{
	DefaultGoal:    {"hook": 20, "cerita": 20, "visual": 15, "retensi": 15, "pesan": 10, "sinkron": 10, "cta": 5, "potongan": 5},
	"viral":        {"hook": 30, "cerita": 10, "visual": 10, "retensi": 30, "pesan": 5, "sinkron": 5, "cta": 5, "potongan": 5},
	"sales":        {"hook": 10, "cerita": 15, "visual": 10, "retensi": 10, "pesan": 25, "sinkron": 10, "cta": 15, "potongan": 5},
	"ugc":          {"hook": 15, "cerita": 20, "visual": 10, "retensi": 15, "pesan": 20, "sinkron": 10, "cta": 5, "potongan": 5},
	"storytelling": {"hook": 10, "cerita": 40, "visual": 10, "retensi": 15, "pesan": 10, "sinkron": 5, "cta": 5, "potongan": 5},
	"showcase":     {"hook": 5, "cerita": 10, "visual": 30, "retensi": 5, "pesan": 20, "sinkron": 20, "cta": 5, "potongan": 5},
}

type DraftConflict struct {
	Title    string `json:"title"`
	SegmentA int    `json:"segment_a"`
	QuoteA   string `json:"quote_a"`
	SegmentB int    `json:"segment_b"`
	QuoteB   string `json:"quote_b"`
}

type DraftPart struct {
	ClipID int64   `json:"clip_id"`
	In     float64 `json:"in"`
	Out    float64 `json:"out"`
}

type DraftVariation struct {
	Role     store.Segment `json:"role"`
	DraftIDs []int64       `json:"draft_ids"`
}

func (r *DraftRank) Warn(text string) {
	r.Warnings = append(r.Warnings, text)
	r.updateConfidence()
}

func (r *DraftRank) updateConfidence() {
	if r.Score == nil {
		return
	}
	weight := 0
	for k := range r.Aspects {
		weight += DraftGoals[DefaultGoal][k]
	}
	switch {
	case weight < 50 || len(r.Warnings) > 1:
		r.Confidence = "rendah"
	case weight < 85 || len(r.Warnings) > 0:
		r.Confidence = "sedang"
	default:
		r.Confidence = "tinggi"
	}
}

func sortDraftRanks(ranks []DraftRank) {
	slices.SortStableFunc(ranks, func(a, b DraftRank) int {
		return cmp.Or(cmp.Compare(min(len(a.Conflicts), 1), min(len(b.Conflicts), 1)), descNil(a.Score, b.Score))
	})
}

func (s draftScene) findQuote(quote string) (string, string, bool) {
	speech := make([]string, len(s.Speech))
	for i, line := range s.Speech {
		speech[i] = line.Text
	}
	texts := []string{strings.Join(speech, " ")}
	for _, title := range s.Titles {
		texts = append(texts, title.Text)
	}
	for _, text := range texts {
		if src, normalized, ok := rankQuote(newHaystack(text), quote); ok {
			return src, normalized, true
		}
	}
	return "", "", false
}

func checkConflicts(raw []ai.DraftConflict, scenes []draftScene) []DraftConflict {
	var out []DraftConflict
	used := map[string]bool{}
	for _, c := range raw[:min(len(raw), maxIssues)] {
		code := canonCode(c.Code)
		def := codes[code]
		if !def.heavy || used[code] || c.SegmentA < 1 || c.SegmentB < 1 || c.SegmentA > len(scenes) || c.SegmentB > len(scenes) {
			continue
		}
		a, na, okA := scenes[c.SegmentA-1].findQuote(c.QuoteA)
		b, nb, okB := scenes[c.SegmentB-1].findQuote(c.QuoteB)
		if !okA || !okB || na == nb {
			continue
		}
		used[code] = true
		out = append(out, DraftConflict{Title: def.title, SegmentA: c.SegmentA, QuoteA: a, SegmentB: c.SegmentB, QuoteB: b})
	}
	return out
}

func draftParts(d store.Draft, fps int) ([]DraftPart, float64) {
	seconds := func(n int) float64 { return math.Round(1000*float64(n)/float64(fps)) / 1000 }
	parts := make([]DraftPart, len(d.Segments))
	total := 0
	for i, seg := range d.Segments {
		parts[i] = DraftPart{ClipID: seg.ClipID, In: seconds(seg.InFrame), Out: seconds(seg.OutFrame)}
		total += seg.Advance()
	}
	return parts, seconds(total)
}

func DraftVariations(drafts []store.Draft, clips []store.Clip) ([]DraftVariation, error) {
	roles := make(map[int64]store.Segment, len(clips))
	for _, c := range clips {
		roles[c.ID] = c.Segment
	}
	type shape struct {
		order string
		parts map[store.Segment]string
	}
	shapes := make([]shape, len(drafts))
	for i, d := range drafts {
		groups := map[store.Segment][]store.DraftSegment{}
		var order []string
		var last store.Segment
		for _, seg := range d.Segments {
			role := roles[seg.ClipID]
			if role != last {
				order = append(order, string(role))
				last = role
			}
			groups[role] = append(groups[role], seg)
		}
		shapes[i] = shape{order: strings.Join(order, ">"), parts: map[store.Segment]string{}}
		for role, segs := range groups {
			raw, err := json.Marshal(segs)
			if err != nil {
				return nil, err
			}
			shapes[i].parts[role] = string(raw)
		}
	}
	all := []store.Segment{store.SegmentHook, store.SegmentBody, store.SegmentCTA}
	var out []DraftVariation
	for _, role := range all {
		index := map[string]int{}
		seen := map[string]bool{}
		var groups []DraftVariation
		for i, s := range shapes {
			if s.parts[role] == "" || len(s.parts) < 2 {
				continue
			}
			key := s.order
			for _, other := range all {
				if other != role {
					key += "\x00" + s.parts[other]
				}
			}
			if full := key + "\x00" + s.parts[role]; seen[full] {
				continue
			} else {
				seen[full] = true
			}
			at, ok := index[key]
			if !ok {
				at = len(groups)
				index[key] = at
				groups = append(groups, DraftVariation{Role: role})
			}
			groups[at].DraftIDs = append(groups[at].DraftIDs, drafts[i].ID)
		}
		for _, g := range groups {
			if len(g.DraftIDs) > 1 {
				out = append(out, g)
			}
		}
	}
	return out, nil
}
