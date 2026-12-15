package score

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

// maxReasonQuote adalah panjang kutipan (dalam rune) yang tampil di alasan.
const maxReasonQuote = 60

// PairView adalah penilaian satu pasangan untuk UI (GET proyek, ai_pairs).
type PairView struct {
	VisualOnly bool     `json:"visual_only,omitempty"`
	Label      string   `json:"label"`   // "H1 → B2" (sambung) atau "H1 … C2" (fakta)
	Kind       string   `json:"kind"`    // "sambung" | "fakta"
	State      string   `json:"state"`   // good|unsure|bad|pending|failed|unscored
	Score      *int     `json:"score"`   // null bila belum/tidak bisa dinilai
	Reasons    []string `json:"reasons"` // selalu array; kosong bila tidak ada masalah
	Note       string   `json:"note"`    // keterangan untuk pending/failed/unscored
}

// OutputAI adalah penilaian gabungan satu kombinasi.
type OutputAI struct {
	Creative   *int     `json:"creative,omitempty"`
	VisualOnly bool     `json:"visual_only,omitempty"`
	State      string   `json:"state"`
	Score      *int     `json:"score"`
	Pairs      []string `json:"pairs"` // ID pasangan berurutan: sambungan dulu, lalu fakta
	// Kecocokan adalah rata-rata nilai urutan lanjutan transisi berurutan
	// kombinasi (kuat=+1, cukup=0, lemah=-1), dibulatkan 2 desimal; null
	// bila tidak ada transisi yang sudah diurutkan.
	Kecocokan *float64 `json:"kecocokan"`
	// CekDulu: ada transisi yang dinilai "kuat" oleh urutan lanjutan, tetapi
	// penilaian pasangan menemukan masalah pada sambungan itu.
	CekDulu bool `json:"cek_dulu"`
}

// Job adalah satu pasangan yang perlu dinilai AI. Key dihitung dari teks utuh
// kedua klip pada saat yang sama dengan TextA dan TextB (potongan yang
// dikirim ke AI, lihat Text), jadi hasilnya harus disimpan dengan Key ini
// (bukan kunci yang dihitung ulang belakangan) supaya teks yang berubah di
// tengah jalan otomatis dinilai ulang.
type Job struct {
	Pair
	Key          string
	TextA        string
	TextB        string
	EndA, StartB string
	Direct       bool
	RevA, RevB   int64
}

// Input adalah bahan Build.
type Input struct {
	PairVersion string // versi penilaian pasangan (ai.Client.ScoreVersion); "" = AI mati, Build tidak dipanggil
	RankVersion string // versi urutan lanjutan (ai.Client.RankVersion); "" = slot tidak diurutkan
	Clips       []store.Clip
	Pairs       map[store.PairKey]store.PairScore // hasil store.ListPairScores; boleh nil
	Ranks       map[int64]store.SlotRank          // hasil store.ListSlotRanks; boleh nil
}

// Summary adalah hasil Build untuk satu proyek.
type Summary struct {
	Reviews     map[int64]Review
	VisualClips int
	Pairs       map[string]PairView // kunci Pair.ID()
	Combos      map[string]OutputAI // kunci combo_key
	Order       []ComboRef          // semua kombinasi Combos(clips, Planned), sudah SortCombos
	Slots       []SlotView          // urut segmen lalu posisi klip asal
	// Jobs urut kemunculan pertama saat menelusuri kombinasi dalam urutan
	// combo.Generate (sebelum SortCombos); tidak diurutkan ulang.
	Jobs     []Job
	RankJobs []RankJob // urut Slots
}

// DecodeIssues membaca JSON pair_scores.issues. ok bernilai false bila JSON
// rusak atau bukan array; pemanggil memperlakukannya seperti belum dinilai.
func DecodeIssues(s string) (issues []Issue, ok bool) {
	if err := json.Unmarshal([]byte(s), &issues); err != nil || issues == nil {
		return nil, false
	}
	return issues, true
}

// Build menghitung penilaian AI satu proyek dari klipnya, tanpa menunggu
// output: status setiap pasangan yang dipakai kombinasi Combos(clips,
// Planned), urutan lanjutan setiap klip asal (slot), label gabungan dan
// kecocokan per kombinasi, urutan saran, serta pasangan dan slot yang masih
// perlu dinilai AI. in.Clips sebaiknya berurutan seperti store.ListClips
// (segmen lalu posisi) karena urutan kombinasi, slot, dan job mengikutinya.
//
// Pasangan (from,to) yang sama dinilai sekali walau dipakai banyak
// kombinasi; bila muncul sebagai sambung dan fakta sekaligus, yang dipakai
// sambung karena kodenya mencakup semua kode fakta.
func Build(in Input) Summary {
	byID := make(map[int64]store.Clip, len(in.Clips))
	for _, c := range in.Clips {
		byID[c.ID] = c
	}
	sum := Summary{
		Reviews:  map[int64]Review{},
		Pairs:    map[string]PairView{},
		Combos:   map[string]OutputAI{},
		Order:    []ComboRef{},
		Slots:    []SlotView{},
		Jobs:     []Job{},
		RankJobs: []RankJob{},
	}
	refs := Combos(in.Clips, Planned)

	// Kumpulkan pasangan unik per kombinasi dan di seluruh proyek, dalam
	// urutan kemunculan.
	refKeys := make([][]store.PairKey, len(refs))
	kinds := map[store.PairKey]ai.PairKind{}
	var order []store.PairKey
	for i, ref := range refs {
		pairs := PairsOf(ref.ClipIDs)
		keys := make([]store.PairKey, 0, len(pairs))
		for _, p := range pairs {
			k := store.PairKey{From: p.From, To: p.To}
			if slices.Contains(keys, k) {
				continue
			}
			keys = append(keys, k)
			prev, seen := kinds[k]
			switch {
			case !seen:
				kinds[k] = p.Kind
				order = append(order, k)
			case prev != ai.PairSambung && p.Kind == ai.PairSambung:
				kinds[k] = ai.PairSambung
			}
		}
		refKeys[i] = keys
	}

	// Evaluasi setiap pasangan unik sekali. Kesiapan klip juga dihitung
	// sekali per klip karena Text dan normalisasinya tidak murah.
	sides := map[int64]side{}
	sideOf := func(id int64) side {
		s, ok := sides[id]
		if !ok {
			c := byID[id]
			s = clipSide(c)
			if v, valid := Visual(c, in.PairVersion); valid {
				sum.VisualClips++
				review := v.Review(c)
				sum.Reviews[id] = review
				if s.state == StateUnscored && review.VisualOnly {
					s.state, s.note = "", ""
				}
				s.visual = v.Visual
				if review.Motion != nil {
					s.visual.Start += review.edgeMotion(true, c.DurationSec)
					s.visual.End += review.edgeMotion(false, c.DurationSec)
				}
				s.context = review.Context()
				s.visualKey = fmt.Sprintf("\x02%d:%d:%x", c.ID, c.MediaRevision, sha256.Sum256([]byte(c.VisionVersion+c.VisionJSON+s.context)))
			}
			sides[id] = s
		}
		return s
	}

	// Slot urutan lanjutan: setiap klip Planned di segmen terisi yang bukan
	// segmen terisi terakhir; kandidatnya semua klip Planned di segmen
	// terisi berikutnya. Urutan lanjutan mati bila RankVersion kosong.
	ranked := map[int64]map[int64]*SlotItem{} // asal -> kandidat -> item (slot ranked saja)
	if in.RankVersion != "" {
		var segs [][]store.Clip
		for _, seg := range []store.Segment{store.SegmentHook, store.SegmentBody, store.SegmentCTA} {
			var cs []store.Clip
			for _, c := range in.Clips {
				if c.Segment == seg && Planned(c) {
					cs = append(cs, c)
				}
			}
			if len(cs) > 0 {
				segs = append(segs, cs)
			}
		}
		for i := 0; i+1 < len(segs); i++ {
			for _, from := range segs[i] {
				view, job := evalSlot(in.RankVersion, from, segs[i+1], sideOf, byID, in.Ranks)
				sum.Slots = append(sum.Slots, view)
				if job != nil {
					sum.RankJobs = append(sum.RankJobs, *job)
				}
			}
		}
	}

	const shortlist = 2
	direct := make(map[store.PairKey]bool)
	for _, slot := range sum.Slots {
		if slot.State != StateRanked {
			continue
		}
		for _, it := range slot.Items[:min(shortlist, len(slot.Items))] {
			if it.Nilai == NilaiKuat || it.Nilai == NilaiCukup {
				direct[store.PairKey{From: slot.ClipID, To: it.ClipID}] = true
			}
		}
	}
	type evaluated struct {
		id     string
		state  string
		issues []Issue
	}
	evals := make(map[store.PairKey]evaluated, len(order))
	for _, k := range order {
		p := Pair{From: k.From, To: k.To, Kind: kinds[k]}
		view, issues, job := evalPair(in.PairVersion, p, byID[k.From], byID[k.To], sideOf(k.From), sideOf(k.To), in.Pairs, direct[k])
		sum.Pairs[p.ID()] = view
		evals[k] = evaluated{id: p.ID(), state: view.State, issues: issues}
		if job != nil {
			sum.Jobs = append(sum.Jobs, *job)
		}
	}

	// Konflik: urutan lanjutan bilang kuat, tetapi penilaian pasangan
	// menemukan masalah terverifikasi pada sambungan yang sama.
	for si := range sum.Slots {
		sv := &sum.Slots[si]
		if sv.State != StateRanked {
			continue
		}
		items := map[int64]*SlotItem{}
		for ii := range sv.Items {
			it := &sv.Items[ii]
			if it.Nilai == NilaiKuat {
				pv, ok := sum.Pairs[Pair{From: sv.ClipID, To: it.ClipID}.ID()]
				it.Konflik = ok && pv.Kind == string(ai.PairSambung) && len(pv.Reasons) > 0
			}
			items[it.ClipID] = it
		}
		ranked[sv.ClipID] = items
	}

	// Gabungkan pasangan setiap kombinasi. Masalah dari pasangan yang sudah
	// dinilai dihitung lebih dulu: skor hanya bisa turun bila pasangan lain
	// menyusul dinilai, jadi hasil parsial yang sudah "bad" langsung dipakai
	// walau pasangan lain belum/tidak bisa dinilai. Selain itu prioritasnya
	// unscored > failed > pending > label. Rincian tiap pasangan tetap ada
	// di Pairs.
	for i, ref := range refs {
		keys := refKeys[i]
		ids := make([]string, 0, len(keys))
		has := map[string]bool{}
		var all []Issue
		for _, k := range keys {
			ev := evals[k]
			ids = append(ids, ev.id)
			pv := sum.Pairs[ev.id]
			if !(pv.VisualOnly && pv.Kind == string(ai.PairFakta)) {
				has[ev.state] = true
			}
			all = append(all, ev.issues...)
		}
		res := OutputAI{Pairs: ids}
		quality, components := 0, 0
		for _, id := range ref.ClipIDs {
			review := sum.Reviews[id]
			res.VisualOnly = res.VisualOnly || review.VisualOnly
			if q := review.Creative; q != nil {
				quality += q.Appeal + q.Composition + q.Retention
				components += 3
				if byID[id].Segment == store.SegmentHook {
					quality += q.Hook
					components++
				}
			}
		}
		if components >= 3*len(ref.ClipIDs) && components > 0 {
			value := int(math.Round(20 * float64(quality) / float64(components)))
			res.Creative = &value
		}
		sc, st := Grade(all)
		switch {
		case len(ids) == 0:
			// Kombinasi satu klip tidak punya sambungan yang bisa dinilai.
			res.State = StateUnscored
		case st == StateBad:
			res.State, res.Score = st, &sc
		case has[StateUnscored]:
			res.State = StateUnscored
		case has[StateFailed]:
			res.State = StateFailed
		case has[StatePending]:
			res.State = StatePending
		default:
			res.State, res.Score = st, &sc
		}

		// Kecocokan dari transisi berurutan yang sudah diurutkan.
		total, n := 0, 0
		for j := 0; j+1 < len(ref.ClipIDs); j++ {
			it, ok := ranked[ref.ClipIDs[j]][ref.ClipIDs[j+1]]
			if !ok {
				continue
			}
			if v, ok := nilaiValue(it.Nilai); ok {
				total += v
				n++
			}
			if it.Konflik {
				res.CekDulu = true
			}
		}
		if n > 0 {
			k := math.Round(float64(total)/float64(n)*100) / 100
			res.Kecocokan = &k
		}
		sum.Combos[ref.Key] = res
	}
	sum.Order = SortCombos(refs, sum.Combos)
	return sum
}

// evalSlot menilai urutan lanjutan satu klip asal terhadap kandidat (semua
// klip Planned di segmen terisi berikutnya). job terisi bila asal dan semua
// kandidat stabil, ada 1..ai.MaxRankCandidates kandidat siap, dan belum ada
// hasil tersimpan yang kuncinya cocok.
func evalSlot(version string, from store.Clip, next []store.Clip, sideOf func(int64) side,
	byID map[int64]store.Clip, saved map[int64]store.SlotRank) (view SlotView, job *RankJob) {
	view = SlotView{
		ClipID:      from.ID,
		Label:       from.Label,
		NextSegment: string(next[0].Segment),
		Items:       []SlotItem{},
	}
	sf := sideOf(from.ID)
	switch sf.state {
	case StateUnscored:
		view.State, view.Note = StateUnscored, sf.note
		return view, nil
	case StatePending:
		view.State, view.Note = StatePending, sf.note
		return view, nil
	}

	var ready []store.Clip
	var unscored []SlotItem
	pendingNote := ""
	for _, c := range next {
		s := sideOf(c.ID)
		if s.state == "" && !sf.comparable(s) {
			s.state, s.note = StateUnscored, "Data visual salah satu klip belum tersedia."
		}
		switch s.state {
		case "":
			ready = append(ready, c)
		case StateUnscored:
			unscored = append(unscored, SlotItem{
				RankEntry: RankEntry{ClipID: c.ID, Nilai: NilaiTakDinilai, Alasan: s.note},
				Label:     c.Label,
			})
		case StatePending:
			if pendingNote == "" {
				pendingNote = s.note
			}
		}
	}
	switch {
	case pendingNote != "":
		// Tunggu semua kandidat stabil supaya beberapa klip yang diunggah
		// bersamaan cukup diurutkan sekali.
		view.State, view.Note = StatePending, pendingNote
		return view, nil
	case len(ready) == 0:
		view.State, view.Note = StateUnscored, "Tidak ada kandidat yang bisa diurutkan."
		return view, nil
	case len(ready) > ai.MaxRankCandidates:
		view.State, view.Note = StateUnscored, "Terlalu banyak kandidat (maksimal 16) untuk diurutkan AI."
		return view, nil
	}

	norms := make([]candNorm, len(ready))
	for i, c := range ready {
		s := sideOf(c.ID)
		norms[i] = candNorm{id: c.ID, norm: s.norm}
		if sf.visualKey != "" {
			norms[i].norm += s.visualKey
		}
	}
	key := rankKey(version, sf.norm+sf.visualKey, norms)
	if row, ok := saved[from.ID]; ok && row.InputKey == key {
		if row.Error != "" {
			view.State = StateFailed
			view.Note = "Pengurutan AI gagal: " + strings.TrimRight(row.Error, ". ") + ". Tekan Render untuk mencoba lagi."
			return view, nil
		}
		if entries, ok := DecodeRank(row.Result); ok {
			known := map[int64]bool{}
			for _, c := range ready {
				known[c.ID] = true
			}
			view.State = StateRanked
			for _, e := range entries {
				if !known[e.ClipID] {
					continue
				}
				known[e.ClipID] = false // id yang sama hanya tampil sekali
				view.Items = append(view.Items, SlotItem{RankEntry: e, Label: byID[e.ClipID].Label})
			}
			view.Items = append(view.Items, unscored...)
			return view, nil
		}
		// JSON rusak: perlakukan seperti belum ada baris.
	}

	view.State, view.Note = StatePending, "Menunggu diurutkan AI."
	cands := make([]RankCand, len(ready))
	for i, c := range ready {
		s := sideOf(c.ID)
		cands[i] = RankCand{ClipID: c.ID, Label: c.Label, Text: RankOpening(s.full)}
		if sf.visualKey != "" {
			cands[i].Opening = s.visualContext(true)
		}
	}
	return view, &RankJob{
		From:   from.ID,
		Label:  from.Label,
		Next:   view.NextSegment,
		Key:    key,
		Before: RankBefore(sf.full),
		End:    sf.visualContext(false),
		Cands:  shuffleCands(key, cands),
	}
}

// stateRank adalah urutan label untuk SortCombos; kombinasi tanpa OutputAI
// paling akhir.
var stateRank = map[string]int{
	StateGood:     0,
	StateUnsure:   1,
	StatePending:  2,
	StateUnscored: 3,
	StateFailed:   4,
	StateBad:      5,
}

// SortCombos mengurutkan salinan refs: rank label (good 0, unsure 1,
// pending 2, unscored 3, failed 4, bad 5; tanpa OutputAI = 6), lalu
// Kecocokan turun (null terakhir), lalu Score turun (null terakhir), lalu
// Index naik.
func SortCombos(refs []ComboRef, combos map[string]OutputAI) []ComboRef {
	out := slices.Clone(refs)
	if out == nil {
		out = []ComboRef{}
	}
	rank := func(r ComboRef) (int, OutputAI) {
		a, ok := combos[r.Key]
		if !ok {
			return len(stateRank) + 1, a
		}
		n, ok := stateRank[a.State]
		if !ok {
			n = len(stateRank)
		}
		return n, a
	}
	slices.SortStableFunc(out, func(x, y ComboRef) int {
		rx, ax := rank(x)
		ry, ay := rank(y)
		if c := cmp.Compare(rx, ry); c != 0 {
			return c
		}
		if c := descNil(ax.Kecocokan, ay.Kecocokan); c != 0 {
			return c
		}
		if c := descNil(ax.Score, ay.Score); c != 0 {
			return c
		}
		if c := descNil(ax.Creative, ay.Creative); c != 0 {
			return c
		}
		return cmp.Compare(x.Index, y.Index)
	})
	return out
}

// descNil membandingkan dua nilai opsional untuk urutan turun dengan nil
// paling akhir.
func descNil[T cmp.Ordered](a, b *T) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return cmp.Compare(*b, *a)
}

// side adalah kesiapan satu klip untuk dinilai.
type side struct {
	visual    ai.Visual
	context   string
	visualKey string
	state     string // StatePending, StateUnscored, atau "" bila siap
	note      string
	text      string // hasil Text (dikirim ke AI); hanya terisi bila siap
	norm      string // norm teks utuh (sebelum dipotong) untuk kunci; hanya terisi bila siap
	full      string // teks utuh (fullText), bahan RankBefore/RankOpening; hanya terisi bila siap
}

func (s side) comparable(other side) bool {
	return (s.text != "" && other.text != "") || (s.visualKey != "" && other.visualKey != "")
}

func (s side) visualContext(opening bool) string {
	ctx := s.visual.Context(opening)
	if ctx != "" && s.context != "" {
		ctx += " · " + s.context
	}
	return ctx
}

func Visual(c store.Clip, version string) (ClipVision, bool) {
	var v ClipVision
	if c.Status != store.ClipReady || version == "" || c.VisionVersion != ai.VisionVersion(version) ||
		json.Unmarshal([]byte(c.VisionJSON), &v) != nil || v.Start == "" || v.End == "" {
		return ClipVision{}, false
	}
	return v, true
}

// clipSide menentukan kesiapan klip. Aturan pertama yang cocok yang dipakai.
func clipSide(c store.Clip) side {
	x := c.Label
	switch c.Status {
	case store.ClipReady:
	case store.ClipFailed:
		// Klip yang gagal diproses ulang tidak akan selesai dengan sendirinya.
		return side{state: StateUnscored, note: "Klip " + x + " gagal diproses."}
	default:
		return side{state: StatePending, note: "Menunggu klip " + x + " selesai diproses."}
	}
	switch c.TranscriptStatus {
	case store.TranscriptQueued, store.TranscriptProcessing:
		return side{state: StatePending, note: "Menunggu transkrip " + x + "."}
	case store.TranscriptSkipped:
		return side{state: StateUnscored, note: "Klip " + x + " tidak punya suara."}
	case store.TranscriptFailed:
		return side{state: StateUnscored, note: "Transkrip " + x + " gagal. Ulangi transkripnya agar bisa dinilai."}
	case store.TranscriptDone:
		full := fullText(c)
		n := norm(full)
		if n == "" {
			return side{state: StateUnscored, note: "Klip " + x + " tidak berisi ucapan."}
		}
		return side{text: clipText(full), norm: n, full: full}
	}
	return side{state: StateUnscored, note: "Klip " + x + " belum punya transkrip."}
}

// evalPair menilai satu pasangan dari kesiapan kedua kliknya dan baris
// tersimpan. job terisi bila pasangan siap tetapi belum punya hasil yang
// kuncinya cocok.
func evalPair(version string, p Pair, a, b store.Clip, sa, sb side, saved map[store.PairKey]store.PairScore, direct bool) (view PairView, issues []Issue, job *Job) {
	view = PairView{Kind: string(p.Kind), Reasons: []string{}}
	if p.Kind == ai.PairFakta {
		view.Label = a.Label + " … " + b.Label
	} else {
		view.Label = a.Label + " → " + b.Label
	}

	switch {
	case sa.state == StateUnscored:
		view.State, view.Note = StateUnscored, sa.note
		return view, nil, nil
	case sb.state == StateUnscored:
		view.State, view.Note = StateUnscored, sb.note
		return view, nil, nil
	case sa.state == StatePending:
		view.State, view.Note = StatePending, sa.note
		return view, nil, nil
	case sb.state == StatePending:
		view.State, view.Note = StatePending, sb.note
		return view, nil, nil
	}

	if !sa.comparable(sb) {
		view.State, view.Note = StateUnscored, "Data visual salah satu klip belum tersedia."
		return view, nil, nil
	}
	if sa.text == "" || sb.text == "" {
		view.VisualOnly = true
		if p.Kind == ai.PairFakta {
			view.State, view.Note = StateUnscored, "Tidak ada dua transkrip untuk membandingkan fakta ucapan."
			return view, nil, nil
		}
	}
	// Kunci dari teks utuh, bukan potongannya: edit kecil seperti koma tidak
	// menggeser titik potong lalu mengubah kunci.
	visual := p.Kind == ai.PairSambung && sa.visualKey != "" && sb.visualKey != ""
	if visual {
		version += sa.visualKey + sb.visualKey
		if direct {
			version += "|gambar"
		}
	}
	key := keyOf(version, p.Kind, sa.norm, sb.norm)
	if row, ok := saved[store.PairKey{From: p.From, To: p.To}]; ok && row.InputKey == key {
		if row.Error != "" {
			view.State = StateFailed
			view.Note = "Penilaian AI gagal: " + strings.TrimRight(row.Error, ". ") + ". Tekan Render untuk mencoba lagi."
			return view, nil, nil
		}
		if iss, ok := DecodeIssues(row.Issues); ok {
			sc, st := Grade(iss)
			view.State, view.Score = st, &sc
			for _, is := range iss {
				if r, ok := reason(is); ok {
					view.Reasons = append(view.Reasons, r)
				}
			}
			return view, iss, nil
		}
		// JSON rusak: perlakukan seperti belum ada baris.
	}
	view.State, view.Note = StatePending, "Menunggu dinilai AI."
	job = &Job{Pair: p, Key: key, TextA: sa.text, TextB: sb.text}
	if visual {
		job.EndA, job.StartB = sa.visual.End, sb.visual.Start
		job.Direct, job.RevA, job.RevB = direct, a.MediaRevision, b.MediaRevision
	}
	return view, nil, job
}

// reason menyusun alasan yang tampil di UI: judul kode dan kutipannya.
// ok bernilai false untuk kode yang tidak dikenal (Grade juga mengabaikannya).
func reason(is Issue) (string, bool) {
	def, ok := codes[is.Code]
	if !ok {
		return "", false
	}
	return def.describe(is), true
}

func (d codeDef) describe(is Issue) string {
	switch {
	case is.QuoteA != "" && is.QuoteB != "":
		return d.title + ": “" + shortQuote(is.QuoteA) + "” vs “" + shortQuote(is.QuoteB) + "”"
	case is.QuoteA != "":
		return d.title + ": “" + shortQuote(is.QuoteA) + "”"
	case is.QuoteB != "":
		return d.title + ": “" + shortQuote(is.QuoteB) + "”"
	}
	return d.title
}

// shortQuote memotong kutipan menjadi maxReasonQuote rune lalu menambah "…".
func shortQuote(q string) string {
	if utf8.RuneCountInString(q) <= maxReasonQuote {
		return q
	}
	return strings.TrimSpace(string([]rune(q)[:maxReasonQuote])) + "…"
}
