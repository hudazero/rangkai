package api

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"rangkai/internal/ai"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

type matrixKeptCombo struct {
	idx    int
	plan   ai.MatrixItemPlan
	scored bool
}

func trimMatrixDraftsToQuota(combosTotal int, drafts []store.Draft, brief *ai.MatrixBrief) []store.Draft {
	if len(drafts) > maxMatrixDrafts {
		sort.SliceStable(drafts, func(i, j int) bool {
			return drafts[i].Score > drafts[j].Score
		})
		for _, dropped := range drafts[maxMatrixDrafts:] {
			delete(brief.Scripts, dropped.ComboKey)
		}
		brief.QuotaTrimmed += len(drafts) - maxMatrixDrafts
		drafts = drafts[:maxMatrixDrafts]
	}
	brief.ComboCount = len(drafts)
	brief.ExcludedCount = max(0, combosTotal-len(drafts))
	return drafts
}

func (s *server) applyFormulaAllowedFilter(brief ai.MatrixBrief, res ai.MatrixResult, validBucket map[string]store.Segment, byBucket map[store.Segment][]string) ([]parsedFormulaSpec, matrixRejectionFilter) {
	formulaSpecs := parseMatrixFormulas(brief.Formulas, validBucket, byBucket)
	if len(formulaSpecs) == 0 && len(res.Brief.Formulas) > 0 {
		formulaSpecs = parseMatrixFormulas(res.Brief.Formulas, validBucket, byBucket)
	}
	rejFilter := newMatrixRejectionFilter(brief.Rejections, validBucket)
	if len(formulaSpecs) > 0 {
		for _, sp := range formulaSpecs {
			for _, set := range sp.allowed {
				for lbl := range set {
					delete(rejFilter.clips, lbl)
				}
			}
		}
	}
	return formulaSpecs, rejFilter
}

func mergeMissingMatrixScores(
	ctx context.Context,
	s *server,
	scorer matrixItemScorer,
	brief ai.MatrixBrief,
	clipList []clipTimeline,
	kept []matrixKeptCombo,
	combos []score.ComboRef,
	comboLabels [][]string,
	joinFacts [][]matrixJoinFact,
) {
	var missing []matrixScoreSpec
	for _, k := range kept {
		if !k.scored {
			missing = append(missing, matrixScoreSpec{
				Code:     combos[k.idx].Label,
				Formula:  k.plan.Formula,
				Segments: comboLabels[k.idx],
				Joins:    joinFacts[k.idx],
			})
		}
	}
	if len(missing) == 0 {
		return
	}
	got := s.scoreMissingMatrixItems(ctx, scorer, brief, clipList, missing)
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

func buildMatrixDrafts(
	kept []matrixKeptCombo,
	combos []score.ComboRef,
	candidates []store.Draft,
	clipScripts map[string]ai.MatrixSegmentScript,
	joinFacts [][]matrixJoinFact,
	fps int,
	readyClips []store.Clip,
	byID map[int64]store.Clip,
	visions map[int64]score.ClipVision,
	brief *ai.MatrixBrief,
) []store.Draft {
	out := make([]store.Draft, 0, len(kept))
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
		brief.Scripts[d.ComboKey] = comboScript
		out = append(out, d)
	}
	return out
}

func selectDiverseKept(kept []matrixKeptCombo, comboLabels [][]string, limit int) []matrixKeptCombo {
	if len(kept) <= limit {
		return kept
	}
	usage := make(map[string]int)
	chosen := make([]bool, len(kept))
	picked := make([]matrixKeptCombo, 0, limit)
	for range limit {
		bestIdx := -1
		bestCost := -1
		for idx, k := range kept {
			if chosen[idx] {
				continue
			}
			cost := 0
			for _, lbl := range comboLabels[k.idx] {
				cost += usage[lbl]
			}
			if bestIdx < 0 || cost < bestCost {
				bestIdx = idx
				bestCost = cost
			}
		}
		if bestIdx < 0 {
			break
		}
		chosen[bestIdx] = true
		for _, lbl := range comboLabels[kept[bestIdx].idx] {
			usage[lbl]++
		}
		picked = append(picked, kept[bestIdx])
	}
	return picked
}

func (s *server) composeLargeMatrix(
	ctx context.Context,
	composer matrixComposer,
	scorer matrixItemScorer,
	canScore bool,
	instruction string,
	clipList []clipTimeline,
	validBucket map[string]store.Segment,
	byBucket map[store.Segment][]string,
	combos []score.ComboRef,
	candidates []store.Draft,
	comboLabels [][]string,
	joinFacts [][]matrixJoinFact,
	readyClips []store.Clip,
	byID map[int64]store.Clip,
	visions map[int64]score.ClipVision,
	fps int,
) (ai.MatrixBrief, []store.Draft, bool) {
	payload, err := json.Marshal(map[string]any{
		"arahan_pengguna":   instruction,
		"mode_matriks":      "besar",
		"total_kemungkinan": len(combos),
		"klip":              clipList,
		"kombinasi":         []any{},
	})
	if err != nil {
		return ai.MatrixBrief{}, nil, false
	}
	res, err := composer.ComposeMatrix(ctx, string(payload))
	if err != nil {
		s.Log.Warn("susun matriks AI besar gagal", "err", err)
		return ai.MatrixBrief{}, nil, false
	}

	finalBrief := res.Brief
	finalBrief.Scripts = map[string]ai.MatrixComboScript{}
	clipScripts := make(map[string]ai.MatrixSegmentScript, len(res.Brief.ClipScripts))
	for _, cs := range res.Brief.ClipScripts {
		if cs.Label != "" {
			clipScripts[strings.ToUpper(cs.Label)] = cs
		}
	}
	rejSeen := make(map[string]bool, len(finalBrief.Rejections))
	for _, r := range finalBrief.Rejections {
		rejSeen[r.Target+"|"+r.Kind+"|"+r.Reason] = true
	}

	formulaSpecs, rejFilter := s.applyFormulaAllowedFilter(finalBrief, res, validBucket, byBucket)
	if len(formulaSpecs) == 0 {
		return ai.MatrixBrief{}, nil, false
	}

	directPlans := make(map[string]ai.MatrixItemPlan, len(res.Items))
	for _, it := range res.Items {
		if it.Score <= 0 || it.Code == "" {
			continue
		}
		key := normalizeComboCode(it.Code)
		if _, exists := directPlans[key]; !exists {
			directPlans[key] = it
		}
	}

	var kept []matrixKeptCombo
	for i := range combos {
		spec, hasSpec := matchAnyFormula(combos[i], formulaSpecs, byID)
		if !hasSpec || rejFilter.blocked(combos[i], byID) {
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
		plan := ai.MatrixItemPlan{
			Formula: spec.name,
			Caption: finalBrief.MainCaption,
			Reason:  spec.reason,
		}
		scored := false
		if dp, ok := directPlans[normalizeComboCode(combos[i].Label)]; ok {
			plan = dp
			if plan.Formula == "" {
				plan.Formula = spec.name
			}
			if plan.Caption == "" {
				plan.Caption = finalBrief.MainCaption
			}
			if plan.Reason == "" {
				plan.Reason = spec.reason
			}
			scored = true
		}
		kept = append(kept, matrixKeptCombo{idx: i, plan: plan, scored: scored})
	}

	finalBrief.FormulaMatches = len(kept)
	if len(kept) > maxMatrixScored {
		picked := selectDiverseKept(kept, comboLabels, maxMatrixScored)
		finalBrief.QuotaTrimmed += len(kept) - len(picked)
		kept = picked
	}
	if canScore {
		mergeMissingMatrixScores(ctx, s, scorer, finalBrief, clipList, kept, combos, comboLabels, joinFacts)
	}
	drafts := buildMatrixDrafts(kept, combos, candidates, clipScripts, joinFacts, fps, readyClips, byID, visions, &finalBrief)
	return finalBrief, drafts, true
}
