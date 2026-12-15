package score

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/store"
	"rangkai/internal/timeline"
)

var ErrDraftBudget = errors.New("Bahan penilaian terlalu panjang. Pilih lebih sedikit draf atau pendekkan rentangnya.")
var ErrDraftAI = errors.New("penilaian draf gagal")
var ErrDraftUncached = errors.New("penilaian draf belum tersimpan")

const (
	minDraftEvidence = 40
	maxArcIssues     = 3
	visualArcWeight  = 25
	brokenArcScore   = 50
)

type DraftRanker interface {
	RankDrafts(context.Context, string) ([]ai.DraftGrade, error)
}

type DraftCache interface {
	Get(ctx context.Context, key string) (string, bool)
	Put(ctx context.Context, key, value string)
}

type StoredRanks struct {
	Store   *store.Store
	Project int64
	Log     *slog.Logger
}

func (s StoredRanks) Get(ctx context.Context, key string) (string, bool) {
	raw, found, err := s.Store.FindDraftRank(ctx, s.Project, key)
	if err != nil && ctx.Err() == nil {
		s.Log.Warn("gagal membaca penilaian draf tersimpan", "proyek", s.Project, "err", err)
	}
	return raw, found
}

func (s StoredRanks) Put(ctx context.Context, key, value string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.Store.SaveDraftRank(ctx, s.Project, key, value); err != nil {
		s.Log.Warn("gagal menyimpan penilaian draf", "proyek", s.Project, "err", err)
	}
}

type DraftJudge struct {
	Ranker  DraftRanker
	Cache   DraftCache
	FPS     int
	Version string
	Goal    string
}

func draftKey(version string, input any) (string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(version+"\x00"+string(raw)))), nil
}

type DraftRank struct {
	store.DraftRef
	Joins         []DraftJoin    `json:"joins,omitempty"`
	JoinCount     int            `json:"join_count,omitempty"`
	VisualUpdated bool           `json:"visual_updated,omitempty"`
	Score         *int           `json:"score"`
	Evidence      int            `json:"evidence"`
	Provisional   bool           `json:"provisional,omitempty"`
	Aspects       map[string]int `json:"aspects,omitempty"`
	Reason        string         `json:"reason"`
	Review        int            `json:"review_segment,omitempty"`
	Warnings      []string       `json:"warnings,omitempty"`
	Arc           *DraftArc      `json:"arc,omitempty"`

	Scores     map[string]int  `json:"scores,omitempty"`
	Confidence string          `json:"confidence,omitempty"`
	Conflicts  []DraftConflict `json:"conflicts,omitempty"`
	Parts      []DraftPart     `json:"parts"`
	Duration   float64         `json:"duration_sec"`

	goal       string
	local      int
	coverage   float64
	applicable map[string]bool
}

type ArcIssue struct {
	Issue
	Segment int    `json:"segment"`
	Other   int    `json:"other_segment,omitempty"`
	Visual  bool   `json:"visual,omitempty"`
	Reason  string `json:"reason"`
}

type DraftArc struct {
	Summary string     `json:"summary,omitempty"`
	Promise string     `json:"promise,omitempty"`
	Body    string     `json:"body,omitempty"`
	CTA     string     `json:"cta,omitempty"`
	Issues  []ArcIssue `json:"issues,omitempty"`

	penalty int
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
	Context            string           `json:"gambaran_klip,omitempty"`

	silent   bool
	unheard  bool
	coverage float64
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
	described := false
	for _, sample := range v.Samples {
		if sample.Frame < 1 || sample.Frame > len(v.Times) {
			continue
		}
		t := v.Times[sample.Frame-1]
		if visible(t) {
			image := draftImage{At: at(t), Layer: layer, Status: sample.Status, Box: sample.Box, Expression: sample.Expression}
			if sample.Status == "terlihat" && !described {
				image.Description = v.Product
				described = true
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
	done := c.TranscriptStatus == store.TranscriptDone
	s.silent = seg.Volume == 0 || !c.HasAudio || c.TranscriptStatus == store.TranscriptSkipped || done && len(c.TranscriptSegments) == 0
	s.unheard = !s.silent && !done
	whole, cut := 0.0, 0.0
	if !s.silent && done {
		start, end := float64(seg.InFrame)/float64(fps), float64(seg.OutFrame)/float64(fps)
		slack := max(0.1, 1/float64(fps))
		for _, line := range c.TranscriptSegments {
			lineEnd := line.End
			if c.DurationSec > 0 {
				lineEnd = min(lineEnd, c.DurationSec)
			}
			from, to := max(line.Start, start), min(lineEnd, end)
			if to <= from || strings.TrimSpace(line.Text) == "" || to-from <= slack && lineEnd-line.Start > slack {
				continue
			}
			if line.Start < start-slack || lineEnd > end+slack {
				s.Partial = true
				cut += to - from
				continue
			}
			whole += to - from
			s.Speech = append(s.Speech, timedText{math.Round((from-start)*1000) / 1000, math.Round((to-start)*1000) / 1000, line.Text})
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
	if !s.described() {
		source := seg.ClipID
		for _, l := range seg.Layers {
			if coveredByVideo([]store.DraftLayer{l}, seg.Frames()/2) {
				source = l.ClipID
			}
		}
		s.Context = visual(source).outline()
	}
	switch {
	case s.described():
		s.coverage = 1
	case len(s.Images) > 0 || s.Context != "":
		s.coverage = 0.35
	}
	if !s.silent {
		speech := 0.0
		if done {
			speech = 1
			if cut > 0 {
				speech = whole / (whole + cut)
			}
		}
		s.coverage = 0.6*speech + 0.4*s.coverage
	}
	return s
}

func (v ClipVision) outline() string {
	var parts []string
	for _, field := range [][2]string{{"produk", v.Product}, {"talent", v.Talent}, {"aksi", v.Action}, {"latar", v.Setting}} {
		if field[1] != "" {
			parts = append(parts, field[0]+" "+field[1])
		}
	}
	return strings.Join(parts, " · ")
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
		visual = visual || len(s.Images) > 0 || s.Context != ""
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
	r.Arc = checkArc(g.Arc, scenes)
	r.Conflicts = r.Arc.conflicts()
	if r.Arc == nil {
		r.Warnings = append(r.Warnings, "Alur cerita belum dinilai")
	} else if len(r.Arc.Issues) > 0 {
		if v, ok := r.Aspects["cerita"]; ok {
			r.Aspects["cerita"] = min(v, 100-r.Arc.penalty)
		}
		if first := r.Arc.Issues[0]; r.Review == 0 {
			r.Review = first.Segment
			if first.QuoteA == "" {
				r.Review--
			}
		}
	}
	r.calculateScore()
	return nil
}

func arcCode(code string) (codeDef, bool) {
	switch code {
	case "cta_lepas":
		return codeDef{title: "CTA tidak terhubung dengan isi", weight: 35, needB: true}, true
	case "visual_putus":
		return codeDef{}, false
	}
	def, ok := codes[code]
	if code == "janji_tak_terjawab" {
		def.title = "Janji atau pertanyaan belum dijawab"
	}
	return def, ok
}

func (s draftScene) described() bool {
	return slices.ContainsFunc(s.Images, func(image draftImage) bool { return image.Description != "" })
}

func (s draftScene) gap() bool {
	return s.unheard || s.Partial || len(s.Speech)+len(s.Titles) == 0 && !s.described()
}

func (s draftScene) source() (haystack, bool) {
	var parts []string
	for _, line := range slices.Concat(s.Speech, s.Titles) {
		parts = append(parts, line.Text)
	}
	visual := len(parts) == 0
	if visual {
		for _, image := range s.Images {
			parts = append(parts, image.Description)
		}
	}
	return newHaystack(strings.Join(strings.Fields(strings.Join(parts, " ")), " ")), visual
}

func arcVerdict(s string, allowed ...string) string {
	if s = canonCode(s); slices.Contains(allowed, s) {
		return s
	}
	return ""
}

func checkArc(raw *ai.StoryArc, scenes []draftScene) *DraftArc {
	if raw == nil {
		return nil
	}
	n := len(scenes)
	sources, visual := make([]haystack, n), make([]bool, n)
	for i, s := range scenes {
		sources[i], visual[i] = s.source()
	}
	arc := &DraftArc{
		Summary: rankReason(raw.Summary),
		Body:    arcVerdict(raw.Body, "menepati", "sebagian"),
		CTA:     arcVerdict(raw.CTA, "nyambung", "lemah"),
	}
	if !visual[0] {
		arc.Promise, _, _ = rankQuote(sources[0], raw.Promise)
	}
	used := map[string]bool{}
	for _, item := range raw.Issues[:min(len(raw.Issues), maxIssues)] {
		if len(arc.Issues) == maxArcIssues {
			break
		}
		code := canonCode(item.Code)
		def, ok := arcCode(code)
		if !ok || used[code] || def.needA && (item.From < 1 || item.From >= n) || def.needB && (item.To < 2 || item.To > n) ||
			def.needA && def.needB && item.From >= item.To {
			continue
		}
		is := ArcIssue{Issue: Issue{Code: code}, Segment: item.To}
		var quoteA, quoteB string
		if def.needA {
			is.Segment = item.From
			is.Visual = visual[item.From-1]
			if is.QuoteA, quoteA, ok = rankQuote(sources[item.From-1], item.QuoteA); !ok {
				continue
			}
		}
		if def.needB {
			is.Visual = is.Visual || visual[item.To-1]
			if is.QuoteB, quoteB, ok = rankQuote(sources[item.To-1], item.QuoteB); !ok {
				continue
			}
		}
		if def.distinct && quoteA == quoteB || is.Visual && code != "produk_beda" {
			continue
		}
		if def.needA && def.needB {
			is.Other = item.To
			if code == "pengulangan" {
				is.Segment, is.Other = item.To, item.From
			}
		}
		var silentOn []draftScene
		switch code {
		case "janji_tak_terjawab":
			silentOn = scenes[item.From:]
		case "rujukan_hilang", "cta_lepas":
			silentOn = scenes[:item.To-1]
		}
		if slices.ContainsFunc(silentOn, draftScene.gap) || code == "cta_lepas" && scenes[item.To-1].Role != store.SegmentCTA {
			continue
		}
		switch {
		case code == "janji_tak_terjawab" && item.From == 1:
			arc.Promise, arc.Body = is.QuoteA, "meleset"
		case code == "cta_lepas":
			arc.CTA = "lepas"
		}
		weight := def.weight
		if is.Visual {
			weight = min(weight, visualArcWeight)
		}
		arc.penalty = min(arc.penalty+weight, 100)
		is.Reason = def.describe(is.Issue)
		used[code] = true
		arc.Issues = append(arc.Issues, is)
	}
	if arc.Promise == "" {
		arc.Body = ""
	}
	if !slices.ContainsFunc(scenes[1:], func(s draftScene) bool { return s.Role == store.SegmentCTA }) {
		arc.CTA = ""
	}
	if arc.Summary == "" && arc.Promise == "" && arc.CTA == "" && len(arc.Issues) == 0 {
		return nil
	}
	return arc
}

func (a *DraftArc) conflicts() []DraftConflict {
	if a == nil {
		return nil
	}
	var out []DraftConflict
	for _, is := range a.Issues {
		if def := codes[is.Code]; def.heavy && !is.Visual {
			out = append(out, DraftConflict{Title: def.title, SegmentA: is.Segment, QuoteA: is.QuoteA, SegmentB: is.Other, QuoteB: is.QuoteB})
		}
	}
	return out
}

func (r *DraftRank) calculateScore() {
	graded, possible := 0, 0
	for k, w := range DraftGoals[DefaultGoal] {
		_, ok := r.Aspects[k]
		if ok {
			graded += w
		}
		if ok || r.applicable[k] {
			possible += w
		}
	}
	r.Evidence = int(math.Round(100 * r.coverage * float64(graded) / float64(possible)))
	r.Provisional = graded == 0 || r.Evidence < minDraftEvidence
	r.Scores = make(map[string]int, len(DraftGoals))
	for goal, weights := range DraftGoals {
		sum, weight, total := 0, 0, 0
		for k, w := range weights {
			v, ok := r.Aspects[k]
			if ok {
				sum += v * w
				weight += w
			}
			if ok || r.applicable[k] {
				total += w
			}
		}
		base := float64(sum+(total-weight)*r.local) / float64(total)
		if !r.Provisional {
			base = float64(sum) / float64(weight)
		}
		if len(r.Conflicts) > 0 {
			base = min(base, brokenArcScore)
		}
		r.Scores[goal] = int(math.Round(base * (40 + 0.6*float64(r.Evidence)) / 100))
	}
	n := r.Scores[cmp.Or(r.goal, DefaultGoal)]
	r.Score = &n
	r.updateConfidence()
}

func (s draftScene) hasEvidence() bool {
	return len(s.Speech)+len(s.Images)+len(s.Titles) > 0 || s.Context != ""
}

func sortDraftRanks(ranks []DraftRank) {
	slices.SortStableFunc(ranks, func(a, b DraftRank) int {
		if n := cmp.Compare(min(len(a.Conflicts), 1), min(len(b.Conflicts), 1)); n != 0 {
			return n
		}
		if a.Provisional != b.Provisional {
			if a.Provisional {
				return 1
			}
			return -1
		}
		return cmp.Or(descNil(a.Score, b.Score), cmp.Compare(b.Evidence, a.Evidence))
	})
}

func localDraftScore(d store.Draft, byID map[int64]store.Clip, visual func(int64) ClipVision, fps int) int {
	last := len(d.Segments) - 1
	opening, closing := byID[d.Segments[0].ClipID], byID[d.Segments[last].ClipID]
	points := 50
	if opening.Segment == store.SegmentHook {
		points += 10
	}
	if last > 0 && closing.Segment == store.SegmentCTA {
		points += 10
	}
	if opening.BlackStart && d.Segments[0].InFrame == 0 {
		points -= 15
	}
	if closing.FrozenEnd && d.Segments[last].OutFrame >= int(math.Round(closing.DurationSec*float64(fps))) {
		points -= 10
	}
	frames, body, repeated := 0, false, false
	creative, count := 0, 0
	for i, seg := range d.Segments {
		frames += seg.Advance()
		body = body || byID[seg.ClipID].Segment == store.SegmentBody
		for _, prev := range d.Segments[:i] {
			repeated = repeated || prev.ClipID == seg.ClipID && prev.InFrame < seg.OutFrame && seg.InFrame < prev.OutFrame
		}
		if q := visual(seg.ClipID).Creative; q != nil {
			creative += q.Appeal + q.Composition + q.Retention
			count += 3
			if i == 0 {
				creative += q.Hook
				count++
			}
		}
	}
	if body {
		points += 5
	}
	if repeated {
		points -= 10
	}
	if seconds := float64(frames) / float64(fps); seconds >= 6 && seconds <= 60 {
		points += 10
	} else {
		points -= 10
	}
	points = min(max(points, 5), 70)
	if count > 0 {
		points = int(math.Round((float64(points) + 2*25*(float64(creative)/float64(count)-1)) / 3))
	}
	return points
}

func applyGrades(ranks []DraftRank, owners []int, stories []draftStory, grades []ai.DraftGrade) ([]DraftRank, error) {
	if len(grades) != len(stories) {
		return nil, ai.ErrBadAnswer
	}
	byIndex := make(map[int]ai.DraftGrade, len(grades))
	for _, g := range grades {
		byIndex[g.Index] = g
	}
	graded := slices.Clone(ranks)
	for i, story := range stories {
		g, ok := byIndex[story.Index]
		if !ok {
			return nil, ai.ErrBadAnswer
		}
		if err := graded[owners[i]].grade(g, story.Scenes); err != nil {
			return nil, err
		}
	}
	sortDraftRanks(graded)
	return graded, nil
}

func (j DraftJudge) RankDrafts(ctx context.Context, drafts []store.Draft, clips []store.Clip) ([]DraftRank, error) {
	fps := j.FPS
	drafts = slices.SortedFunc(slices.Values(drafts), func(a, b store.Draft) int { return cmp.Compare(a.ID, b.ID) })
	byID := make(map[int64]store.Clip, len(clips))
	for _, c := range clips {
		byID[c.ID] = c
	}
	cache := map[int64]ClipVision{}
	visual := func(id int64) ClipVision {
		if v, ok := cache[id]; ok {
			return v
		}
		v, _ := Visual(byID[id], j.Version)
		cache[id] = v
		return v
	}
	results := make([]DraftRank, len(drafts))
	stories, owners := []draftStory{}, []int{}
	const maxInputBytes = 96000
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
		r.goal = j.Goal
		r.Parts, r.Duration = draftParts(d, fps)
		r.local = localDraftScore(d, byID, visual, fps)
		r.applicable = map[string]bool{"hook": true, "cerita": true, "visual": true, "retensi": true, "pesan": true, "potongan": len(d.Segments) > 1}
		story := draftStory{Index: len(stories) + 1}
		at, seconds := 0, 0.0
		missingSpeech, missingVisual, partial, hasData := false, false, false, false
		for j, seg := range d.Segments {
			c := byID[seg.ClipID]
			scene := sceneEvidence(seg, at, fps, c, visual)
			missingSpeech = missingSpeech || !scene.silent && c.TranscriptStatus != store.TranscriptDone
			missingVisual = missingVisual || !scene.described()
			if scene.Partial && !partial {
				r.Review = j + 1
				partial = true
			}
			hasData = hasData || scene.hasEvidence()
			r.applicable["sinkron"] = r.applicable["sinkron"] || !scene.silent
			r.applicable["cta"] = r.applicable["cta"] || c.Segment == store.SegmentCTA
			r.coverage += scene.coverage * scene.Duration
			seconds += scene.Duration
			story.Scenes = append(story.Scenes, scene)
			at += seg.Advance()
		}
		r.coverage /= seconds
		r.calculateScore()
		if missingSpeech {
			r.Warn("Transkrip belum lengkap")
		}
		if missingVisual {
			r.Warn("Sampel visual belum lengkap")
		}
		if partial {
			r.Warn("Batas potong melintasi transkrip")
		}
		if !hasData {
			r.Reason = "Belum ada ucapan utuh, teks, atau gambar dalam rentang ini. Skor sementara dihitung dari susunan klip."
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
		owners = append(owners, i)
	}
	if len(stories) == 0 {
		sortDraftRanks(results)
		return results, nil
	}
	input.WriteByte(']')
	key, err := draftKey(ai.DraftVersion(j.Version), input.String())
	if err != nil {
		return nil, err
	}
	if raw, ok := j.Cache.Get(ctx, key); ok {
		var grades []ai.DraftGrade
		if json.Unmarshal([]byte(raw), &grades) == nil {
			if ranks, err := applyGrades(results, owners, stories, grades); err == nil {
				if j.Ranker != nil {
					j.Cache.Put(ctx, key, raw)
				}
				return ranks, nil
			}
		}
	}
	if j.Ranker == nil {
		return nil, ErrDraftUncached
	}
	grades, err := j.Ranker.RankDrafts(ctx, input.String())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDraftAI, err)
	}
	ranks, err := applyGrades(results, owners, stories, grades)
	if err != nil {
		return nil, err
	}
	if raw, err := json.Marshal(grades); err == nil {
		j.Cache.Put(ctx, key, string(raw))
	}
	return ranks, nil
}
