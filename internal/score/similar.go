package score

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rangkai/internal/store"
)

const (
	LikeSpeech = "ucapan"
	LikeVisual = "gambar"

	minSameWords    = 3
	minSimilarWords = 6
	maxSimilarWords = 300
	similarSpeech   = 0.8
	similarVisual   = 0.7
	similarAction   = 0.5
	sameRange       = 0.7
)

var (
	fillerWords = wordSet("yang dan di ke dari ini itu ya nih deh sih dong kok lho loh guys kak jadi buat untuk dengan juga aja saja " +
		"banget kalau kalo aku saya kamu kita karena karna terus oke halo hai rp rupiah nya nah kan tuh eh oh gitu yuk ayo " +
		"memang emang benar bener langsung sekali lagi dulu sudah udah dah sangat sungguh pokoknya sekarang")
	negationWords = wordSet("tidak jangan belum kurang")
	factWords     = wordSet("setengah belas puluh ratus ribu juta miliar persen gratis bonus")
	synonyms      = map[string]string{"muka": "wajah", "mesti": "harus", "musti": "harus", "cuma": "hanya", "cuman": "hanya",
		"pake": "pakai", "kayak": "seperti", "biar": "supaya", "tapi": "tetapi", "bikin": "membuat", "pengen": "ingin", "pengin": "ingin",
		"kaya": "seperti", "sampe": "sampai", "abis": "habis", "gimana": "bagaimana", "liat": "lihat", "coklat": "cokelat",
		"x": "kali", "ml": "mili", "mililiter": "mili", "g": "gram", "gr": "gram", "kg": "kilo", "kilogram": "kilo",
		"perempuan": "wanita", "cewek": "wanita", "laki": "pria", "lelaki": "pria", "cowok": "pria",
		"nggak": "tidak", "ngga": "tidak", "enggak": "tidak", "engga": "tidak", "gak": "tidak", "ga": "tidak", "gk": "tidak",
		"kagak": "tidak", "ndak": "tidak", "tak": "tidak", "bukan": "tidak", "tanpa": "tidak"}
	lookWords = wordSet("botol kemasan wadah tube tabung kotak dus produk kecil besar mini kaca plastik bening transparan " +
		"putih hitam merah biru hijau kuning cokelat emas perak")

	unitWords = map[string]int{"satu": 1, "dua": 2, "tiga": 3, "empat": 4, "lima": 5, "enam": 6, "tujuh": 7, "delapan": 8, "sembilan": 9}
	oneOf     = map[string]string{"sebelas": "belas", "sepuluh": "puluh", "seratus": "ratus", "seribu": "ribu", "sejuta": "juta"}
	scales    = map[string]int{"ribu": 1e3, "rb": 1e3, "k": 1e3, "juta": 1e6, "jt": 1e6, "miliar": 1e9}
	thousands = regexp.MustCompile(`\d{1,3}(?:[.,]\d{3})+\b`)
)

func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

type Likeness struct {
	A     int64  `json:"a"`
	B     int64  `json:"b"`
	Basis string `json:"basis"`
}

type wordBag struct {
	ids     []int
	words   []string
	count   map[int]int
	facts   []string
	negated []string
}

func countAt(words []string) (int, int) {
	if len(words) == 0 {
		return 0, 0
	}
	v := unitWords[words[0]]
	if v == 0 {
		n, err := strconv.Atoi(words[0])
		if err != nil {
			return 0, 0
		}
		v = n
	}
	if v < 1 || v > 9 || len(words) == 1 {
		return v, 1
	}
	limit := 0
	switch words[1] {
	case "belas":
		return 10 + v, 2
	case "puluh":
		v, limit = v*10, 10
	case "ratus":
		v, limit = v*100, 100
	default:
		return v, 1
	}
	if rest, n := countAt(words[2:]); rest < limit {
		return v + rest, 2 + n
	}
	return v, 2
}

func numberAt(words []string) (int, int) {
	total, used, last := 0, 0, 0
	for {
		v, n := countAt(words[used:])
		if n == 0 {
			return total, used
		}
		scale, next := 1, ""
		if used+n < len(words) {
			next = words[used+n]
		}
		if scales[next] > 0 {
			scale = scales[next]
			n++
		}
		if v *= scale; used > 0 && (v < 10 || v >= last || next == "persen") {
			return total, used
		}
		total, used, last = total+v, used+n, scale
		if scale == 1 {
			return total, used
		}
	}
}

func wordsOf(s string) []string {
	s = thousands.ReplaceAllStringFunc(strings.ReplaceAll(s, "%", " persen "), func(n string) string {
		return strings.NewReplacer(".", "", ",", "").Replace(n)
	})
	var raw []string
	for _, w := range strings.Fields(norm(s)) {
		if unit := oneOf[w]; unit != "" {
			raw = append(raw, "satu", unit)
			continue
		}
		raw = append(raw, w)
	}
	words := make([]string, 0, len(raw))
	for len(raw) > 0 {
		if v, n := numberAt(raw); n > 0 {
			words, raw = append(words, strconv.Itoa(v)), raw[n:]
			continue
		}
		words, raw = append(words, raw[0]), raw[1:]
	}
	return words
}

func joined(words []string, known map[string]bool) []string {
	out := make([]string, 0, len(words))
	for len(words) > 0 {
		if len(words) > 1 && known[words[0]+words[1]] {
			out, words = append(out, words[0]+words[1]), words[2:]
			continue
		}
		out, words = append(out, words[0]), words[1:]
	}
	return out
}

func bagOf(words []string, dict map[string]int) wordBag {
	b := wordBag{count: map[int]int{}}
	pending := 0
	for _, w := range words {
		if len(b.ids) == maxSimilarWords {
			break
		}
		if fillerWords[w] {
			continue
		}
		if len(w) > 6 {
			for _, suffix := range []string{"nya", "ku", "mu"} {
				if stem, ok := strings.CutSuffix(w, suffix); ok {
					w = stem
					break
				}
			}
		}
		if same := synonyms[w]; same != "" {
			w = same
		}
		if negationWords[w] {
			pending++
		} else {
			for ; pending > 0; pending-- {
				b.negated = append(b.negated, w)
			}
		}
		if factWords[w] || w != "1" && strings.ContainsAny(w, "0123456789") {
			b.facts = append(b.facts, w)
		}
		id, ok := dict[w]
		if !ok {
			id = len(dict)
			dict[w] = id
		}
		b.ids, b.words = append(b.ids, id), append(b.words, w)
		b.count[id]++
	}
	b.negated = append(b.negated, make([]string, pending)...)
	return b
}

func dice(a, b wordBag) float64 {
	if len(a.ids) == 0 || len(b.ids) == 0 {
		return 0
	}
	shared := 0
	for id, n := range a.count {
		shared += min(n, b.count[id])
	}
	return 2 * float64(shared) / float64(len(a.ids)+len(b.ids))
}

func lcsRatio(a, b []int) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	prev, row := make([]int, len(b)+1), make([]int, len(b)+1)
	for _, x := range a {
		for j, y := range b {
			if x == y {
				row[j+1] = prev[j] + 1
			} else {
				row[j+1] = max(row[j], prev[j+1])
			}
		}
		prev, row = row, prev
	}
	return 2 * float64(prev[len(b)]) / float64(len(a)+len(b))
}

func (b wordBag) extra(o wordBag) []string {
	var words []string
	for i, id := range b.ids {
		if o.count[id] == 0 && !slices.Contains(words, b.words[i]) {
			words = append(words, b.words[i])
		}
	}
	return words
}

func misheard(a, b string) bool {
	x, y := []rune(a), []rune(b)
	if min(len(x), len(y)) < 3 || x[0] != y[0] {
		return false
	}
	row := make([]int, len(y)+1)
	for j := range row {
		row[j] = j
	}
	for i, r := range x {
		diagonal := row[0]
		row[0] = i + 1
		for j, q := range y {
			cost := diagonal
			if r != q {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, row[j]+1, diagonal+1)
		}
	}
	return row[len(y)] <= 1
}

func reworded(a, b wordBag) bool {
	left, right := a.extra(b), b.extra(a)
	if len(left) != len(right) {
		return true
	}
	for _, w := range left {
		i := slices.IndexFunc(right, func(o string) bool { return misheard(w, o) })
		if i < 0 {
			return true
		}
		right = slices.Delete(right, i, i+1)
	}
	return false
}

func within(a, b wordBag) bool { return len(a.extra(b)) == 0 || len(b.extra(a)) == 0 }

func sameItem(a, b wordBag) bool {
	other := func(w string) bool { return !lookWords[w] }
	return within(a, b) && !slices.ContainsFunc(a.extra(b), other) && !slices.ContainsFunc(b.extra(a), other)
}

func sameSpeech(a, b wordBag) bool {
	if size := min(len(a.ids), len(b.ids)); size < minSimilarWords {
		return size >= minSameWords && slices.Equal(a.ids, b.ids)
	}
	negated := func(x, y string) bool { return x == y || misheard(x, y) }
	return slices.Equal(a.facts, b.facts) && slices.EqualFunc(a.negated, b.negated, negated) &&
		dice(a, b) >= similarSpeech && lcsRatio(a.ids, b.ids) >= similarSpeech && !reworded(a, b)
}

func unspoken(c store.Clip) bool {
	return !c.HasAudio || c.TranscriptStatus == store.TranscriptSkipped ||
		c.TranscriptStatus == store.TranscriptDone && norm(fullText(c)) == ""
}

func Similar(clips []store.Clip, version string, looks [][2]int64) []Likeness {
	type source struct {
		id      int64
		kept    bool
		words   [5][]string
		speech  wordBag
		visual  wordBag
		product wordBag
		talent  wordBag
		action  wordBag
	}
	out := []Likeness{}
	dict, known := map[string]int{}, map[string]bool{}
	var sources []source
	for _, c := range clips {
		if c.Status != store.ClipReady || c.DuplicateOf != nil {
			continue
		}
		s := source{id: c.ID, kept: c.DuplicateIgnored}
		var texts [5]string
		if c.TranscriptStatus == store.TranscriptDone {
			texts[0] = fullText(c)
		}
		if v, ok := Visual(c, version); ok && unspoken(c) {
			texts[1], texts[2], texts[3], texts[4] = v.Product, v.Talent, v.Action, v.Setting
		}
		for i, text := range texts {
			s.words[i] = wordsOf(text)
			for _, w := range s.words[i] {
				if len(w) > 4 && !strings.ContainsAny(w, "0123456789") {
					known[w] = true
				}
			}
		}
		sources = append(sources, s)
	}
	for i := range sources {
		s := &sources[i]
		for j, words := range s.words {
			s.words[j] = joined(words, known)
		}
		s.speech, s.visual = bagOf(s.words[0], dict), bagOf(slices.Concat(s.words[1:]...), dict)
		s.product, s.talent, s.action = bagOf(s.words[1], dict), bagOf(s.words[2], dict), bagOf(s.words[3], dict)
	}
	look := pairSet{}
	for _, pair := range looks {
		look[pairOf(pair[0], pair[1])] = LikeVisual
	}
	for i, a := range sources {
		for _, b := range sources[i+1:] {
			switch {
			case sameSpeech(a.speech, b.speech):
				out = append(out, Likeness{a.id, b.id, LikeSpeech})
			case a.kept && a.id > b.id || b.kept && b.id > a.id:
			case look[pairOf(a.id, b.id)] != "",
				dice(a.visual, b.visual) >= similarVisual && dice(a.action, b.action) >= similarAction &&
					slices.Equal(a.visual.negated, b.visual.negated) &&
					sameItem(a.product, b.product) && within(a.talent, b.talent) && within(a.action, b.action):
				out = append(out, Likeness{a.id, b.id, LikeVisual})
			}
		}
	}
	return out
}

type pairSet map[[2]int64]string

func pairOf(a, b int64) [2]int64 { return [2]int64{min(a, b), max(a, b)} }

type Sameness int

const (
	Different Sameness = iota
	SameLook
	SameCut
)

type Twins struct {
	fps   float64
	clips map[int64]store.Clip
	like  pairSet
}

func NewTwins(fps int, clips []store.Clip, like []Likeness) Twins {
	t := Twins{fps: float64(fps), clips: make(map[int64]store.Clip, len(clips)), like: pairSet{}}
	for _, c := range clips {
		t.clips[c.ID] = c
	}
	for _, l := range like {
		t.like[pairOf(l.A, l.B)] = l.Basis
	}
	return t
}

func joinedCuts(d store.Draft) []store.DraftCut {
	var cuts []store.DraftCut
	for _, seg := range d.Segments {
		if n := len(cuts); n > 0 && cuts[n-1].ClipID == seg.ClipID && cuts[n-1].OutFrame == seg.InFrame &&
			(cuts[n-1].Volume == 0) == (seg.Volume == 0) {
			cuts[n-1].OutFrame = seg.OutFrame
			continue
		}
		cuts = append(cuts, seg.DraftCut)
	}
	return cuts
}

func (t Twins) original(id int64) int64 {
	if c := t.clips[id]; c.DuplicateOf != nil {
		return *c.DuplicateOf
	}
	return id
}

func (t Twins) Compare(a, b store.Draft) Sameness {
	left, right := joinedCuts(a), joinedCuts(b)
	if len(left) != len(right) || len(left) == 0 {
		return Different
	}
	result := SameCut
	for i := range left {
		x, y := left[i], right[i]
		cx, cy := t.clips[x.ClipID], t.clips[y.ClipID]
		silent := (x.Volume == 0 || unspoken(cx)) && (y.Volume == 0 || unspoken(cy))
		scaleX, scaleY := 1.0, 1.0
		if x.ClipID != y.ClipID {
			left, right := t.original(x.ClipID), t.original(y.ClipID)
			basis := t.like[pairOf(left, right)]
			switch {
			case left == right:
			case basis == "":
				return Different
			case (basis == LikeSpeech) == silent:
				result = SameLook
			}
			scaleX, scaleY = max(1, cx.DurationSec*t.fps), max(1, cy.DurationSec*t.fps)
		}
		inX, outX := float64(x.InFrame)/scaleX, float64(x.OutFrame)/scaleX
		inY, outY := float64(y.InFrame)/scaleY, float64(y.OutFrame)/scaleY
		union := math.Max(outX, outY) - math.Min(inX, inY)
		if union <= 0 || (math.Min(outX, outY)-math.Max(inX, inY))/union < sameRange {
			return Different
		}
	}
	return result
}

func (t Twins) Note(ranks []DraftRank, drafts []store.Draft) {
	byID := make(map[int64]store.Draft, len(drafts))
	for _, d := range drafts {
		byID[d.ID] = d
	}
	for i := range ranks {
		note := ""
		for _, better := range ranks[:i] {
			same := t.Compare(byID[ranks[i].ID], byID[better.ID])
			if same == SameCut {
				note = fmt.Sprintf("Susunan klip hampir sama dengan “%s”", byID[better.ID].Name)
				break
			}
			if same == SameLook && note == "" {
				note = fmt.Sprintf("Klip yang dipakai mirip dengan “%s”", byID[better.ID].Name)
			}
		}
		if note != "" {
			ranks[i].Warnings = append(ranks[i].Warnings, note)
		}
	}
}
