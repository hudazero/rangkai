package score

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"rangkai/internal/ai"
	"rangkai/internal/store"
	"rangkai/internal/timeline"
)

var ErrDraftBudget = errors.New("Bahan penilaian terlalu panjang. Pilih lebih sedikit draf atau pendekkan rentangnya.")
var ErrDraftAI = errors.New("penilaian draf gagal")

type DraftRanker interface {
	RankDrafts(context.Context, string) ([]ai.DraftGrade, error)
}

type DraftRank struct {
	store.DraftRef
	Joins         []DraftJoin    `json:"joins,omitempty"`
	JoinCount     int            `json:"join_count,omitempty"`
	VisualUpdated bool           `json:"visual_updated,omitempty"`
	Score         *int           `json:"score"`
	Aspects       map[string]int `json:"aspects,omitempty"`
	Reason        string         `json:"reason"`
	Review        int            `json:"review_segment,omitempty"`
	Warnings      []string       `json:"warnings,omitempty"`

	Scores     map[string]int  `json:"scores,omitempty"`
	Confidence string          `json:"confidence,omitempty"`
	Conflicts  []DraftConflict `json:"conflicts,omitempty"`
	Parts      []DraftPart     `json:"parts"`
	Duration   float64         `json:"duration_sec"`
	goal       string
}

type timedText struct {
	Start float64 `json:"mulai"`
	End   float64 `json:"akhir"`
	Text  string  `json:"isi"`
}

type draftImage struct {
	At          float64 `json:"detik"`
	Layer       string  `json:"lapisan"`
	Status      string  `json:"produk,omitempty"`
	Box         []int   `json:"kotak,omitempty"`
	Expression  string  `json:"ekspresi,omitempty"`
	Description string  `json:"deskripsi,omitempty"`
}

type draftScene struct {
	Role               store.Segment    `json:"bagian"`
	At                 float64          `json:"letak"`
	Duration           float64          `json:"durasi"`
	Volume             float64          `json:"volume"`
	Camera             *timeline.Camera `json:"kamera,omitempty"`
	Transition         string           `json:"transisi,omitempty"`
	TransitionDuration float64          `json:"durasi_transisi,omitempty"`
	Speech             []timedText      `json:"ucapan,omitempty"`
	Partial            bool             `json:"transkrip_kena_batas,omitempty"`
	Titles             []timedText      `json:"teks,omitempty"`
	Images             []draftImage     `json:"gambar,omitempty"`
}

type draftStory struct {
	Index  int          `json:"id"`
	Scenes []draftScene `json:"segmen"`
}

func coveredByVideo(layers []store.DraftLayer, local int) bool {
	for _, l := range layers {
		if l.Type == "video" && (l.Position == "" || l.Position == "full") && l.StartFrame <= local && local < l.StartFrame+l.Frames() {
			return true
		}
	}
	return false
}

func (s *draftScene) images(v ClipVision, cut store.DraftCut, offset int, layer string, overlays []store.DraftLayer, fps int) {
	visible := func(t float64) bool {
		frame := int(math.Floor(t*float64(fps) + 1e-6))
		if frame < cut.InFrame || frame >= cut.OutFrame {
			return false
		}
		return !coveredByVideo(overlays, frame-cut.InFrame)
	}
	at := func(t float64) float64 { return math.Round((t+float64(offset-cut.InFrame)/float64(fps))*1000) / 1000 }
	for _, sample := range v.Samples {
		if sample.Frame < 1 || sample.Frame > len(v.Times) {
			continue
		}
		t := v.Times[sample.Frame-1]
		if visible(t) {
			image := draftImage{At: at(t), Layer: layer, Status: sample.Status, Box: sample.Box, Expression: sample.Expression}
			if sample.Status == "terlihat" {
				image.Description = v.Product
			}
			s.Images = append(s.Images, image)
		}
	}
	if len(v.Times) == 9 {
		for _, i := range []int{0, 6} {
			group := v.Times[i : i+3]
			if visible(group[0]) && visible(group[1]) && visible(group[2]) {
				desc := v.Start
				if i > 0 {
					desc = v.End
				}
				s.Images = append(s.Images, draftImage{At: at(group[1]), Layer: layer, Description: desc})
			}
		}
	}
}

func sceneEvidence(seg store.DraftSegment, at, fps int, c store.Clip, visual func(int64) ClipVision) draftScene {
	seconds := func(n int) float64 { return math.Round(1000*float64(n)/float64(fps)) / 1000 }
	s := draftScene{Role: c.Segment, At: seconds(at), Duration: seconds(seg.Frames()), Volume: seg.Volume, Camera: seg.Camera}
	if t := seg.Transition; t != nil {
		s.Transition = t.Type
		s.TransitionDuration = seconds(t.Frames)
	}
	if seg.Volume > 0 && c.HasAudio && c.TranscriptStatus == store.TranscriptDone {
		start, end := float64(seg.InFrame)/float64(fps), float64(seg.OutFrame)/float64(fps)
		for _, line := range c.TranscriptSegments {
			if line.End <= start || line.Start >= end || strings.TrimSpace(line.Text) == "" {
				continue
			}
			if line.Start < start || line.End > end {
				s.Partial = true
				continue
			}
			s.Speech = append(s.Speech, timedText{math.Round((line.Start-start)*1000) / 1000, math.Round((line.End-start)*1000) / 1000, line.Text})
		}
	}
	s.images(visual(c.ID), seg.DraftCut, 0, "utama", seg.Layers, fps)
	for _, l := range seg.Layers {
		if l.Type == "text" {
			s.Titles = append(s.Titles, timedText{seconds(l.StartFrame), seconds(l.StartFrame + l.Frames()), l.Text})
		} else {
			s.images(visual(l.ClipID), *l.DraftCut, l.StartFrame, "B-roll "+l.Position, nil, fps)
		}
	}
	slices.SortStableFunc(s.Images, func(a, b draftImage) int { return cmp.Compare(a.At, b.At) })
	return s
}

func (r *DraftRank) grade(g ai.DraftGrade, scenes []draftScene) error {
	r.Reason = rankReason(g.Reason)
	if r.Reason == "" || len(g.Aspects) != len(DraftGoals[DefaultGoal]) || g.Review < 0 || g.Review > len(scenes) {
		return ai.ErrBadAnswer
	}
	if g.Review != 0 {
		r.Review = g.Review
	}
	r.Aspects = map[string]int{}
	visual, sync := false, false
	for _, s := range scenes {
		visual = visual || len(s.Images) > 0
		for _, image := range s.Images {
			if sync || image.Status != "terlihat" && image.Status != "absen" {
				continue
			}
			for _, line := range s.Speech {
				if line.Start <= image.At && image.At < line.End {
					sync = true
					break
				}
			}
		}
	}
	unavailable := map[string]bool{
		"visual":   !visual,
		"sinkron":  !sync,
		"potongan": len(scenes) < 2,
		"hook":     !scenes[0].hasEvidence(),
	}
	for k, v := range g.Aspects {
		_, ok := DraftGoals[DefaultGoal][k]
		if !ok || v != nil && (*v < 0 || *v > 100) {
			return ai.ErrBadAnswer
		}
		if v == nil || unavailable[k] {
			continue
		}
		r.Aspects[k] = *v
	}
	r.Conflicts = checkConflicts(g.Conflicts, scenes)
	r.calculateScore()
	return nil
}

func (r *DraftRank) calculateScore() {
	if len(r.Aspects) == 0 {
		return
	}
	r.Scores = make(map[string]int, len(DraftGoals))
	for goal, weights := range DraftGoals {
		sum, weight := 0, 0
		for k, v := range r.Aspects {
			sum += v * weights[k]
			weight += weights[k]
		}
		r.Scores[goal] = (sum + weight/2) / weight
	}
	n := r.Scores[r.goal]
	r.Score = &n
	r.updateConfidence()
}

func (s draftScene) hasEvidence() bool {
	return len(s.Speech)+len(s.Images)+len(s.Titles) > 0
}

func RankDrafts(ctx context.Context, ranker DraftRanker, drafts []store.Draft, clips []store.Clip, fps int, version, goal string) ([]DraftRank, error) {
	byID := make(map[int64]store.Clip, len(clips))
	for _, c := range clips {
		byID[c.ID] = c
	}
	cache := map[int64]ClipVision{}
	visual := func(id int64) ClipVision {
		if v, ok := cache[id]; ok {
			return v
		}
		v, _ := Visual(byID[id], version)
		cache[id] = v
		return v
	}
	results := make([]DraftRank, len(drafts))
	stories := []draftStory{}
	const maxInputBytes = 64000
	var input strings.Builder
	input.WriteByte('[')
	for i, d := range drafts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := d.Validate(fps, clips); err != nil {
			return nil, err
		}
		r := &results[i]
		r.DraftRef = store.DraftRef{ID: d.ID, Revision: d.Revision}
		r.goal = goal
		r.Parts, r.Duration = draftParts(d, fps)
		story := draftStory{Index: i + 1}
		at := 0
		missingSpeech, missingVisual, partial, hasData := false, false, false, false
		for j, seg := range d.Segments {
			c := byID[seg.ClipID]
			scene := sceneEvidence(seg, at, fps, c, visual)
			missingSpeech = missingSpeech || seg.Volume > 0 && c.HasAudio && (c.TranscriptStatus != store.TranscriptDone || len(c.TranscriptSegments) == 0)
			missingVisual = missingVisual || len(scene.Images) == 0
			if scene.Partial && !partial {
				r.Review = j + 1
				partial = true
			}
			hasData = hasData || scene.hasEvidence()
			story.Scenes = append(story.Scenes, scene)
			at += seg.Advance()
		}
		if missingSpeech {
			r.Warnings = append(r.Warnings, "Transkrip belum lengkap")
		}
		if missingVisual {
			r.Warnings = append(r.Warnings, "Sampel visual belum lengkap")
		}
		if partial {
			r.Warnings = append(r.Warnings, "Batas potong melintasi transkrip")
		}
		if !hasData {
			r.Reason = "Belum ada ucapan utuh, teks atau sampel gambar dalam rentang ini."
			continue
		}
		encoded, err := json.Marshal(story)
		if err != nil {
			return nil, err
		}
		if len(stories) > 0 {
			input.WriteByte(',')
		}
		if input.Len()+len(encoded)+1 > maxInputBytes {
			return nil, ErrDraftBudget
		}
		input.Write(encoded)
		stories = append(stories, story)
	}
	if len(stories) == 0 {
		return results, nil
	}
	input.WriteByte(']')
	grades, err := ranker.RankDrafts(ctx, input.String())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDraftAI, err)
	}
	if len(grades) != len(stories) {
		return nil, ai.ErrBadAnswer
	}
	byIndex := make(map[int]ai.DraftGrade, len(grades))
	for _, g := range grades {
		byIndex[g.Index] = g
	}
	for _, story := range stories {
		g, ok := byIndex[story.Index]
		if !ok {
			return nil, ai.ErrBadAnswer
		}
		if err := results[story.Index-1].grade(g, story.Scenes); err != nil {
			return nil, err
		}
	}
	sortDraftRanks(results)
	return results, nil
}
