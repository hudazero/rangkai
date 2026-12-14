package score

import (
	"encoding/json"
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
	Label   string   `json:"label"`   // "H1 → B2" (sambung) atau "H1 … C2" (fakta)
	Kind    string   `json:"kind"`    // "sambung" | "fakta"
	State   string   `json:"state"`   // good|unsure|bad|pending|failed|unscored
	Score   *int     `json:"score"`   // null bila belum/tidak bisa dinilai
	Reasons []string `json:"reasons"` // selalu array; kosong bila tidak ada masalah
	Note    string   `json:"note"`    // keterangan untuk pending/failed/unscored
}

// OutputAI adalah penilaian gabungan satu output.
type OutputAI struct {
	State string   `json:"state"`
	Score *int     `json:"score"`
	Pairs []string `json:"pairs"` // ID pasangan berurutan: sambungan dulu, lalu fakta
}

// Job adalah satu pasangan yang perlu dinilai AI. Key dihitung dari teks utuh
// kedua klip pada saat yang sama dengan TextA dan TextB (potongan yang
// dikirim ke AI, lihat Text), jadi hasilnya harus disimpan dengan Key ini
// (bukan kunci yang dihitung ulang belakangan) supaya teks yang berubah di
// tengah jalan otomatis dinilai ulang.
type Job struct {
	Pair
	Key   string
	TextA string
	TextB string
}

// Summary adalah hasil Build untuk satu proyek.
type Summary struct {
	Pairs   map[string]PairView // kunci Pair.ID()
	Outputs map[int64]OutputAI  // kunci output ID
	Jobs    []Job               // urut kemunculan output (ORDER BY id)
}

// DecodeIssues membaca JSON pair_scores.issues. ok bernilai false bila JSON
// rusak atau bukan array; pemanggil memperlakukannya seperti belum dinilai.
func DecodeIssues(s string) (issues []Issue, ok bool) {
	if err := json.Unmarshal([]byte(s), &issues); err != nil || issues == nil {
		return nil, false
	}
	return issues, true
}

// Build menghitung penilaian AI satu proyek: status setiap pasangan yang
// dipakai output, label gabungan per output, dan pasangan yang masih perlu
// dinilai AI. version adalah versi penilaian (lihat ai.Client.ScoreVersion);
// saved adalah hasil store.ListPairScores (boleh nil). outputs sebaiknya
// berurutan seperti store.ListOutputs (ORDER BY id) karena urutan Jobs
// mengikutinya.
//
// Output yang salah satu kliknya tidak ada di clips (terhapus di antara dua
// query) dilewati dan tidak muncul di Outputs. Pasangan (from,to) yang sama
// dinilai sekali walau dipakai banyak output; bila muncul sebagai sambung
// dan fakta sekaligus, yang dipakai sambung karena kodenya mencakup semua
// kode fakta.
func Build(version string, clips []store.Clip, outputs []store.Output, saved map[store.PairKey]store.PairScore) Summary {
	byID := make(map[int64]store.Clip, len(clips))
	for _, c := range clips {
		byID[c.ID] = c
	}
	sum := Summary{Pairs: map[string]PairView{}, Outputs: map[int64]OutputAI{}}

	// Kumpulkan pasangan unik per output dan di seluruh proyek, dalam urutan
	// kemunculan.
	type outPairs struct {
		id   int64
		keys []store.PairKey
	}
	var outs []outPairs
	kinds := map[store.PairKey]ai.PairKind{}
	var order []store.PairKey
	for _, o := range outputs {
		if !allClipsKnown(o, byID) {
			continue
		}
		pairs := Pairs(o)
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
		outs = append(outs, outPairs{id: o.ID, keys: keys})
	}

	// Evaluasi setiap pasangan unik sekali. Kesiapan klip juga dihitung
	// sekali per klip karena Text dan normalisasinya tidak murah.
	sides := map[int64]side{}
	sideOf := func(id int64) side {
		s, ok := sides[id]
		if !ok {
			s = clipSide(byID[id])
			sides[id] = s
		}
		return s
	}
	type evaluated struct {
		id     string
		state  string
		issues []Issue
	}
	evals := make(map[store.PairKey]evaluated, len(order))
	for _, k := range order {
		p := Pair{From: k.From, To: k.To, Kind: kinds[k]}
		view, issues, job := evalPair(version, p, byID[k.From], byID[k.To], sideOf(k.From), sideOf(k.To), saved)
		sum.Pairs[p.ID()] = view
		evals[k] = evaluated{id: p.ID(), state: view.State, issues: issues}
		if job != nil {
			sum.Jobs = append(sum.Jobs, *job)
		}
	}

	// Gabungkan pasangan setiap output. Masalah dari pasangan yang sudah
	// dinilai dihitung lebih dulu: skor hanya bisa turun bila pasangan lain
	// menyusul dinilai, jadi hasil parsial yang sudah "bad" langsung dipakai
	// walau pasangan lain belum/tidak bisa dinilai. Selain itu prioritasnya
	// unscored > failed > pending > label. Rincian tiap pasangan tetap ada
	// di Pairs.
	for _, o := range outs {
		ids := make([]string, 0, len(o.keys))
		has := map[string]bool{}
		var all []Issue
		for _, k := range o.keys {
			ev := evals[k]
			ids = append(ids, ev.id)
			has[ev.state] = true
			all = append(all, ev.issues...)
		}
		res := OutputAI{Pairs: ids}
		sc, st := Grade(all)
		switch {
		case len(ids) == 0:
			// Output satu klip tidak punya sambungan yang bisa dinilai.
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
		sum.Outputs[o.id] = res
	}
	return sum
}

func allClipsKnown(o store.Output, byID map[int64]store.Clip) bool {
	for _, id := range o.ClipIDs() {
		if _, ok := byID[id]; !ok {
			return false
		}
	}
	return true
}

// side adalah kesiapan satu klip untuk dinilai.
type side struct {
	state string // StatePending, StateUnscored, atau "" bila siap
	note  string
	text  string // hasil Text (dikirim ke AI); hanya terisi bila siap
	norm  string // norm teks utuh (sebelum dipotong) untuk kunci; hanya terisi bila siap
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
		return side{text: clipText(full), norm: n}
	}
	return side{state: StateUnscored, note: "Klip " + x + " belum punya transkrip."}
}

// evalPair menilai satu pasangan dari kesiapan kedua kliknya dan baris
// tersimpan. job terisi bila pasangan siap tetapi belum punya hasil yang
// kuncinya cocok.
func evalPair(version string, p Pair, a, b store.Clip, sa, sb side, saved map[store.PairKey]store.PairScore) (view PairView, issues []Issue, job *Job) {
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

	// Kunci dari teks utuh, bukan potongannya: edit kecil seperti koma tidak
	// menggeser titik potong lalu mengubah kunci.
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
	return view, nil, &Job{Pair: p, Key: key, TextA: sa.text, TextB: sb.text}
}

// reason menyusun alasan yang tampil di UI: judul kode dan kutipannya.
// ok bernilai false untuk kode yang tidak dikenal (Grade juga mengabaikannya).
func reason(is Issue) (string, bool) {
	def, ok := codes[is.Code]
	if !ok {
		return "", false
	}
	switch {
	case is.QuoteA != "" && is.QuoteB != "":
		return def.title + ": “" + shortQuote(is.QuoteA) + "” vs “" + shortQuote(is.QuoteB) + "”", true
	case is.QuoteA != "":
		return def.title + ": “" + shortQuote(is.QuoteA) + "”", true
	case is.QuoteB != "":
		return def.title + ": “" + shortQuote(is.QuoteB) + "”", true
	}
	return def.title, true
}

// shortQuote memotong kutipan menjadi maxReasonQuote rune lalu menambah "…".
func shortQuote(q string) string {
	if utf8.RuneCountInString(q) <= maxReasonQuote {
		return q
	}
	return strings.TrimSpace(string([]rune(q)[:maxReasonQuote])) + "…"
}
