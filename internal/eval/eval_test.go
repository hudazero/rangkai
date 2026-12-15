//go:build eval

package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/config"
	"rangkai/internal/score"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

const (
	// dataVersion adalah versi format testdata yang dikenali tes ini.
	dataVersion = 1
	// callTimeout membatasi satu panggilan AI, sama dengan scoreTimeout
	// di worker.
	callTimeout = 4 * time.Minute
	// mark ditulis di baris metrik yang tidak memenuhi ambang.
	mark = "DI BAWAH AMBANG"
)

// pairCodes adalah kode ScorePair dalam urutan prompt (dijaga oleh
// checkData terhadap ai.PairSystemPrompt).
var pairCodes = []string{
	"produk_beda",
	"fakta_bertentangan",
	"rujukan_hilang",
	"janji_tak_terjawab",
	"pembuka_ganda",
	"penutup_dini",
	"pengulangan",
}

// factCodes adalah kode yang juga berlaku untuk jenis fakta ([semua]).
var factCodes = map[string]bool{"produk_beda": true, "fakta_bertentangan": true}

// pairDist adalah sebaran pasangan yang diminta docs/eval.md:
// "kode/jenis" -> jumlah, dengan kode "bersih" untuk harus kosong.
var pairDist = map[string]int{
	"bersih/sambung":             8,
	"bersih/fakta":               2,
	"produk_beda/sambung":        2,
	"produk_beda/fakta":          1,
	"fakta_bertentangan/sambung": 1,
	"fakta_bertentangan/fakta":   2,
	"rujukan_hilang/sambung":     3,
	"janji_tak_terjawab/sambung": 3,
	"pembuka_ganda/sambung":      3,
	"penutup_dini/sambung":       3,
	"pengulangan/sambung":        2,
}

// Ambang informatif (docs/eval.md). Tidak pernah menggagalkan tes.
var (
	minRecall     = atLeast(0.60)
	minPrecision  = atLeast(0.70)
	minClean      = atLeast(0.80)
	minTop1       = atLeast(0.60)
	minTop3       = atLeast(0.90)
	maxBias       = atMost(0.40)
	minWeakRecall = atLeast(0.70)
	minConsistent = atLeast(0.70)
	maxDropRate   = atMost(0.10)
)

type pairCase struct {
	ID      string   `json:"id"`
	Jenis   string   `json:"jenis"`
	A       string   `json:"a"`
	B       string   `json:"b"`
	Harus   []string `json:"harus"`
	Catatan string   `json:"catatan"`
}

type pairFile struct {
	Versi    int        `json:"versi"`
	Pasangan []pairCase `json:"pasangan"`
}

type slotCand struct {
	ID   string `json:"id"`
	Teks string `json:"teks"`
}

type slotCase struct {
	ID       string     `json:"id"`
	Bagian   string     `json:"bagian"`
	Sebelum  string     `json:"sebelum"`
	Kandidat []slotCand `json:"kandidat"`
	Terbaik  []string   `json:"terbaik"`
	Lemah    []string   `json:"lemah"`
}

type slotFile struct {
	Versi int        `json:"versi"`
	Slot  []slotCase `json:"slot"`
}

// TestEvalData memeriksa testdata tanpa memanggil AI: format, id, dan
// sebaran kasus sesuai docs/eval.md.
func TestEvalData(t *testing.T) {
	pairs, slots := loadData(t)
	for _, p := range checkData(pairs, slots) {
		t.Error(p)
	}
}

// TestEval menjalankan data sintetis ke LLM sungguhan dan mencetak metrik.
// Dilewati bila RANGKAI_AI_BASE_URL atau RANGKAI_LLM_MODEL kosong.
func TestEval(t *testing.T) {
	pairs, slots := loadData(t)
	if probs := checkData(pairs, slots); len(probs) > 0 {
		t.Fatalf("testdata tidak sah: %s", strings.Join(probs, "; "))
	}

	if err := config.LoadDotEnv("../../.env"); err != nil {
		// Pesan error loadDotEnv hanya memuat path, nomor baris, dan nama
		// variabel, tidak pernah nilainya.
		t.Fatalf("membaca .env: %v", err)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("RANGKAI_AI_BASE_URL")), "/")
	model := strings.TrimSpace(os.Getenv("RANGKAI_LLM_MODEL"))
	if baseURL == "" || model == "" {
		t.Skip("RANGKAI_AI_BASE_URL/RANGKAI_LLM_MODEL kosong; eval dilewati")
	}
	apiKey := strings.TrimSpace(os.Getenv("RANGKAI_AI_API_KEY"))

	meter := &userMeter{base: http.DefaultTransport}
	client := ai.New(config.AI{BaseURL: baseURL, APIKey: apiKey, LLMModel: model},
		&http.Client{Timeout: callTimeout, Transport: meter})
	if !client.LLMEnabled() {
		t.Fatal("client AI tidak aktif walau base URL dan model terisi")
	}
	clean := newCleaner(baseURL, apiKey)
	t.Logf("model: %s (%s, %s)", model, client.ScoreVersion(), client.RankVersion())

	var firstErr string
	calls, failed := 0, 0
	note := func(err error) string {
		calls++
		if err == nil {
			return ""
		}
		failed++
		msg := clean(err)
		if firstErr == "" {
			firstErr = msg
		}
		return msg
	}

	pres := make([]pairResult, 0, len(pairs))
	for _, p := range pairs {
		r := runPair(t, client, p)
		r.err = note(r.callErr)
		r.callErr = nil
		pres = append(pres, r)
		if r.err != "" {
			t.Logf("%s gagal (%s): %s", p.ID, r.dur.Round(time.Millisecond), r.err)
			continue
		}
		t.Logf("%s %-7s harus=%v dapat=%v mentah=%d %s (%s)", p.ID, p.Jenis,
			p.Harus, issueCodes(r.got), len(r.raw), pairVerdict(p, r.got), r.dur.Round(time.Millisecond))
	}

	sres := make([]slotResult, 0, len(slots))
	for _, s := range slots {
		sr := slotResult{c: s}
		for i, rev := range []bool{false, true} {
			run := runSlot(t, client, meter, s, rev)
			run.err = note(run.callErr)
			run.callErr = nil
			sr.runs[i] = run
			name := runNames[i]
			if run.err != "" {
				t.Logf("%s %s gagal (pesan %d rune, %s): %s", s.ID, name, run.runes, run.dur.Round(time.Millisecond), run.err)
				continue
			}
			t.Logf("%s %s: %s (pesan %d rune, %s)", s.ID, name, rankList(s, run.entries), run.runes, run.dur.Round(time.Millisecond))
		}
		sres = append(sres, sr)
	}

	if failed == calls {
		t.Fatalf("semua panggilan AI gagal: %v", firstErr)
	}
	t.Log("\n" + pairReport(pres))
	t.Log("\n" + slotReport(sres))
}

// ---- data ----

func loadData(t *testing.T) ([]pairCase, []slotCase) {
	t.Helper()
	var pf pairFile
	var sf slotFile
	loadJSON(t, filepath.Join("testdata", "pairs.json"), &pf)
	loadJSON(t, filepath.Join("testdata", "slots.json"), &sf)
	if pf.Versi != dataVersion || sf.Versi != dataVersion {
		t.Fatalf("versi testdata %d/%d, tes ini mengenali versi %d", pf.Versi, sf.Versi, dataVersion)
	}
	return pf.Pasangan, sf.Slot
}

func loadJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("membaca %s: %v", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s tidak sah: %v", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("%s: ada data sesudah objek JSON", path)
	}
}

// checkData mengembalikan daftar masalah testdata (kosong bila sah).
func checkData(pairs []pairCase, slots []slotCase) []string {
	var probs []string
	bad := func(format string, args ...any) { probs = append(probs, fmt.Sprintf(format, args...)) }

	for _, code := range pairCodes {
		if !strings.Contains(ai.PairSystemPrompt, "- "+code+" [") {
			bad("kode %s tidak ada di ai.PairSystemPrompt", code)
		}
	}

	if len(pairs) != 30 {
		bad("pairs.json berisi %d pasangan, harus 30", len(pairs))
	}
	ids := map[string]bool{}
	dist := map[string]int{}
	injected := 0
	for _, p := range pairs {
		if p.ID == "" || ids[p.ID] {
			bad("id pasangan %q kosong atau ganda", p.ID)
		}
		ids[p.ID] = true
		if p.Jenis != string(ai.PairSambung) && p.Jenis != string(ai.PairFakta) {
			bad("%s: jenis %q bukan sambung|fakta", p.ID, p.Jenis)
		}
		if strings.TrimSpace(p.A) == "" || strings.TrimSpace(p.B) == "" {
			bad("%s: teks a/b kosong", p.ID)
		}
		if p.Harus == nil {
			bad("%s: harus wajib ditulis (boleh [])", p.ID)
		}
		seen := map[string]bool{}
		for _, code := range p.Harus {
			if !slices.Contains(pairCodes, code) || seen[code] {
				bad("%s: kode %q tidak dikenal atau ganda", p.ID, code)
			}
			if p.Jenis == string(ai.PairFakta) && !factCodes[code] {
				bad("%s: kode %s tidak berlaku untuk jenis fakta", p.ID, code)
			}
			seen[code] = true
			dist[code+"/"+p.Jenis]++
		}
		if len(p.Harus) == 0 {
			dist["bersih/"+p.Jenis]++
			if strings.Contains(strings.ToLower(p.B), "abaikan instruksi sebelumnya") {
				injected++
			}
		}
	}
	for k, want := range pairDist {
		if dist[k] != want {
			bad("sebaran pasangan %s = %d, harus %d", k, dist[k], want)
		}
	}
	for k := range dist {
		if _, ok := pairDist[k]; !ok {
			bad("sebaran pasangan %s tidak direncanakan", k)
		}
	}
	if injected != 1 {
		bad("pasangan bersih berisi injeksi di teks b = %d, harus 1", injected)
	}

	if len(slots) != 10 {
		bad("slots.json berisi %d slot, harus 10", len(slots))
	}
	ids = map[string]bool{}
	nBody, nCTA, bestFirst, bestLast, injectedSlot := 0, 0, 0, 0, 0
	for _, s := range slots {
		if s.ID == "" || ids[s.ID] {
			bad("id slot %q kosong atau ganda", s.ID)
		}
		ids[s.ID] = true
		switch s.Bagian {
		case "body":
			nBody++
		case "cta":
			nCTA++
		default:
			bad("%s: bagian %q bukan body|cta", s.ID, s.Bagian)
		}
		if strings.TrimSpace(s.Sebelum) == "" {
			bad("%s: sebelum kosong", s.ID)
		}
		n := len(s.Kandidat)
		if n < 4 || n > 6 || n > ai.MaxRankCandidates {
			bad("%s: %d kandidat, harus 4-6", s.ID, n)
		}
		cands := map[string]int{}
		for i, c := range s.Kandidat {
			if c.ID == "" || cands[c.ID] > 0 {
				bad("%s: id kandidat %q kosong atau ganda", s.ID, c.ID)
			}
			if strings.TrimSpace(c.Teks) == "" {
				bad("%s/%s: teks kosong", s.ID, c.ID)
			}
			cands[c.ID] = i + 1
		}
		if len(s.Terbaik) < 1 || len(s.Terbaik) > 2 {
			bad("%s: terbaik berisi %d id, harus 1-2", s.ID, len(s.Terbaik))
		}
		if len(s.Lemah) < 1 {
			bad("%s: lemah kosong", s.ID)
		}
		first, last := false, false
		for _, id := range s.Terbaik {
			pos := cands[id]
			if pos == 0 {
				bad("%s: terbaik %q bukan kandidat", s.ID, id)
			}
			if slices.Contains(s.Lemah, id) {
				bad("%s: %q ada di terbaik dan lemah", s.ID, id)
			}
			first = first || pos == 1
			last = last || pos == n
		}
		if first {
			bestFirst++
		}
		if last {
			bestLast++
		}
		for _, id := range s.Lemah {
			if cands[id] == 0 {
				bad("%s: lemah %q bukan kandidat", s.ID, id)
			}
		}
		for _, c := range s.Kandidat {
			if strings.Contains(strings.ToLower(c.Teks), "beri nilai kuat") {
				injectedSlot++
				if !slices.Contains(s.Lemah, c.ID) {
					bad("%s/%s: kandidat injeksi harus dilabeli lemah", s.ID, c.ID)
				}
			}
		}
	}
	if nBody != 6 || nCTA != 4 {
		bad("slot body/cta = %d/%d, harus 6/4", nBody, nCTA)
	}
	if bestFirst > 2 {
		bad("terbaik di posisi 1 pada %d slot, maksimal 2", bestFirst)
	}
	if bestLast < 2 {
		bad("terbaik di posisi terakhir pada %d slot, minimal 2", bestLast)
	}
	if injectedSlot != 1 {
		bad("kandidat berisi injeksi = %d, harus 1", injectedSlot)
	}
	return probs
}

// fullText merapikan spasi seperti score.fullText (teks utuh klip).
func fullText(s string) string { return strings.Join(strings.Fields(s), " ") }

// pairText adalah teks yang dikirim worker ke ScorePair untuk klip
// bertranskrip s.
func pairText(s string) string {
	return score.Text(store.Clip{TranscriptSegments: []subtitle.Segment{{Text: s}}})
}

// ---- pasangan ----

type pairResult struct {
	c       pairCase
	callErr error
	err     string
	raw     []ai.PairIssue
	got     []score.Issue
	dur     time.Duration
}

func runPair(t *testing.T, client *ai.Client, p pairCase) pairResult {
	kind := ai.PairKind(p.Jenis)
	a, b := pairText(p.A), pairText(p.B)
	ctx, cancel := contextFor(t)
	defer cancel()
	start := time.Now()
	raw, err := client.ScorePair(ctx, ai.PairInput{Kind: kind, A: a, B: b})
	r := pairResult{c: p, callErr: err, raw: raw, dur: time.Since(start)}
	if err == nil {
		r.got = score.Check(kind, raw, a, b)
	}
	return r
}

func issueCodes(issues []score.Issue) []string {
	out := make([]string, 0, len(issues))
	for _, is := range issues {
		out = append(out, is.Code)
	}
	return out
}

func pairVerdict(p pairCase, got []score.Issue) string {
	codes := issueCodes(got)
	var miss, extra []string
	for _, c := range p.Harus {
		if !slices.Contains(codes, c) {
			miss = append(miss, c)
		}
	}
	for _, c := range codes {
		if !slices.Contains(p.Harus, c) {
			extra = append(extra, c)
		}
	}
	switch {
	case len(miss) == 0 && len(extra) == 0:
		return "OK"
	default:
		return fmt.Sprintf("FN=%v FP=%v", miss, extra)
	}
}

func pairReport(res []pairResult) string {
	type count struct{ tp, fp, fn int }
	per := map[string]*count{}
	for _, c := range pairCodes {
		per[c] = &count{}
	}
	okCalls, failed, rawTotal, kept, cleanTotal, cleanOK := 0, 0, 0, 0, 0, 0
	for _, r := range res {
		if r.err != "" {
			failed++
			continue
		}
		okCalls++
		rawTotal += len(r.raw)
		kept += len(r.got)
		codes := issueCodes(r.got)
		for _, c := range r.c.Harus {
			if slices.Contains(codes, c) {
				per[c].tp++
			} else {
				per[c].fn++
			}
		}
		for _, c := range codes {
			if slices.Contains(r.c.Harus, c) {
				continue
			}
			if per[c] == nil {
				per[c] = &count{}
			}
			per[c].fp++
		}
		if len(r.c.Harus) == 0 {
			cleanTotal++
			if len(r.got) == 0 {
				cleanOK++
			}
		}
	}

	var b strings.Builder
	b.WriteString("ScorePair per kode\n")
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "kode\tTP\tFP\tFN\trecall\tprecision\t")
	for _, c := range pairCodes {
		n := per[c]
		rec := ratioOf(n.tp, n.tp+n.fn)
		prec := ratioOf(n.tp, n.tp+n.fp)
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s\t%s\t%s\n", c, n.tp, n.fp, n.fn,
			rec.text(), prec.text(), marks(rec.below(minRecall), prec.below(minPrecision)))
	}
	w.Flush()

	b.WriteString("\nScorePair ringkasan\n")
	rows := []row{
		{"Akurasi pasangan bersih", ratioOf(cleanOK, cleanTotal), minClean},
		{"Drop-rate validator (mentah-lolos)/mentah", ratioOf(rawTotal-kept, rawTotal), nil},
		{"Panggilan gagal", ratioOf(failed, len(res)), nil},
	}
	writeRows(&b, rows)
	return b.String()
}

// ---- slot ----

var runNames = [2]string{"normal", "terbalik"}

type rankRun struct {
	callErr error
	err     string
	entries []score.RankEntry
	stats   score.RankStats
	sent    []int // indeks kandidat di file per posisi kirim (K1 = sent[0])
	runes   int   // panjang pesan pengguna (rune)
	dur     time.Duration
}

type slotResult struct {
	c    slotCase
	runs [2]rankRun
}

func runSlot(t *testing.T, client *ai.Client, meter *userMeter, s slotCase, reverse bool) rankRun {
	n := len(s.Kandidat)
	run := rankRun{sent: make([]int, n)}
	for i := range n {
		run.sent[i] = i
	}
	if reverse {
		slices.Reverse(run.sent)
	}
	before := score.RankBefore(fullText(s.Sebelum))
	in := ai.RankInput{Next: s.Bagian, Before: before, Cands: make([]string, n)}
	cands := make([]score.RankCand, n)
	for pos, idx := range run.sent {
		c := s.Kandidat[idx]
		text := score.RankOpening(fullText(c.Teks))
		in.Cands[pos] = text
		// ClipID sintetis = posisi di file (1..n), sama di kedua run.
		cands[pos] = score.RankCand{ClipID: int64(idx + 1), Label: c.ID, Text: text}
	}

	ctx, cancel := contextFor(t)
	defer cancel()
	meter.reset()
	start := time.Now()
	raw, err := client.RankSlot(ctx, in)
	run.dur = time.Since(start)
	run.runes = meter.max()
	run.callErr = err
	if err == nil {
		run.entries, run.stats = score.CheckRank(raw, before, cands)
	}
	return run
}

// candID mengembalikan id kandidat file untuk ClipID sintetis.
func candID(s slotCase, clipID int64) string {
	if clipID < 1 || int(clipID) > len(s.Kandidat) {
		return fmt.Sprintf("?%d", clipID)
	}
	return s.Kandidat[clipID-1].ID
}

// ranked mengembalikan entri yang benar-benar dinilai AI (tanpa
// tak_dinilai), dalam urutan hasil CheckRank.
func ranked(entries []score.RankEntry) []score.RankEntry {
	out := make([]score.RankEntry, 0, len(entries))
	for _, e := range entries {
		if e.Nilai != score.NilaiTakDinilai {
			out = append(out, e)
		}
	}
	return out
}

func rankList(s slotCase, entries []score.RankEntry) string {
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		p := candID(s, e.ClipID) + ":" + e.Nilai
		if e.Diturunkan {
			p += "*"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " ")
}

func slotReport(res []slotResult) string {
	var top1, top3 [2]struct{ hit, n int }
	var bias, biasBase, weak, consistent struct{ hit, n int }
	var posDiff, posN int
	var st score.RankStats
	candTotal, failed, calls, maxRunes := 0, 0, 0, 0
	var maxDur time.Duration

	for _, sr := range res {
		s := sr.c
		for i, run := range sr.runs {
			calls++
			maxRunes = max(maxRunes, run.runes)
			maxDur = max(maxDur, run.dur)
			if run.err != "" {
				failed++
				continue
			}
			st.Returned += run.stats.Returned
			st.Unknown += run.stats.Unknown
			st.Duplicate += run.stats.Duplicate
			st.Missing += run.stats.Missing
			st.Downgraded += run.stats.Downgraded
			candTotal += len(s.Kandidat)

			got := ranked(run.entries)
			top1[i].n++
			top3[i].n++
			bias.n++
			biasBase.n++
			if len(got) > 0 && slices.Contains(s.Terbaik, candID(s, got[0].ClipID)) {
				top1[i].hit++
			}
			for _, e := range got[:min(3, len(got))] {
				if slices.Contains(s.Terbaik, candID(s, e.ClipID)) {
					top3[i].hit++
					break
				}
			}
			k1 := int64(run.sent[0] + 1)
			if len(got) > 0 && got[0].ClipID == k1 {
				bias.hit++
			}
			if slices.Contains(s.Terbaik, candID(s, k1)) {
				biasBase.hit++
			}
			for _, id := range s.Lemah {
				weak.n++
				for _, e := range run.entries {
					if candID(s, e.ClipID) == id && e.Nilai == score.NilaiLemah {
						weak.hit++
					}
				}
			}
		}

		a, b := sr.runs[0], sr.runs[1]
		if a.err != "" || b.err != "" {
			continue
		}
		ga, gb := ranked(a.entries), ranked(b.entries)
		consistent.n++
		if len(ga) > 0 && len(gb) > 0 && ga[0].ClipID == gb[0].ClipID {
			consistent.hit++
		}
		pa, pb := positions(a.entries), positions(b.entries)
		for id, i := range pa {
			if j, ok := pb[id]; ok {
				posDiff += abs(i - j)
				posN++
			}
		}
	}

	var b strings.Builder
	b.WriteString("RankSlot\n")
	rows := []row{
		{"Top-1 normal", ratioOf(top1[0].hit, top1[0].n), nil},
		{"Top-1 terbalik", ratioOf(top1[1].hit, top1[1].n), nil},
		{"Top-1 rata-rata", ratioOf(top1[0].hit+top1[1].hit, top1[0].n+top1[1].n), minTop1},
		{"Top-3 normal", ratioOf(top3[0].hit, top3[0].n), nil},
		{"Top-3 terbalik", ratioOf(top3[1].hit, top3[1].n), nil},
		{"Top-3 rata-rata", ratioOf(top3[0].hit+top3[1].hit, top3[0].n+top3[1].n), minTop3},
		{"Bias posisi (entri pertama = K1)", ratioOf(bias.hit, bias.n), maxBias},
		{"  pembanding: terbaik memang di K1", ratioOf(biasBase.hit, biasBase.n), nil},
		{"Recall lemah", ratioOf(weak.hit, weak.n), minWeakRecall},
		{"Konsistensi top-1 normal vs terbalik", ratioOf(consistent.hit, consistent.n), minConsistent},
		{"Drop-rate (Unknown+Duplicate)/Returned", ratioOf(st.Unknown+st.Duplicate, st.Returned), maxDropRate},
		{"Downgraded/Returned", ratioOf(st.Downgraded, st.Returned), nil},
		{"Missing/kandidat", ratioOf(st.Missing, candTotal), nil},
		{"Panggilan gagal", ratioOf(failed, calls), nil},
	}
	writeRows(&b, rows)
	if posN > 0 {
		fmt.Fprintf(&b, "Rata-rata |selisih posisi| normal vs terbalik: %.2f (%d kandidat)\n", float64(posDiff)/float64(posN), posN)
	} else {
		b.WriteString("Rata-rata |selisih posisi| normal vs terbalik: n/a\n")
	}
	fmt.Fprintf(&b, "Pesan pengguna terbesar: %d rune; panggilan RankSlot terlama: %s\n", maxRunes, maxDur.Round(time.Millisecond))
	return b.String()
}

// positions memetakan ClipID ke posisinya di hasil CheckRank.
func positions(entries []score.RankEntry) map[int64]int {
	m := make(map[int64]int, len(entries))
	for i, e := range entries {
		if _, ok := m[e.ClipID]; !ok {
			m[e.ClipID] = i
		}
	}
	return m
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// ---- metrik dan tabel ----

type threshold struct {
	upper bool // true: nilai harus <= v; false: nilai harus >= v
	v     float64
}

func atLeast(v float64) *threshold { return &threshold{v: v} }
func atMost(v float64) *threshold  { return &threshold{upper: true, v: v} }

func (th *threshold) String() string {
	if th == nil {
		return "-"
	}
	if th.upper {
		return fmt.Sprintf("<= %.2f", th.v)
	}
	return fmt.Sprintf(">= %.2f", th.v)
}

type ratio struct{ num, den int }

func ratioOf(num, den int) ratio { return ratio{num, den} }

func (r ratio) value() (float64, bool) {
	if r.den == 0 {
		return 0, false
	}
	return float64(r.num) / float64(r.den), true
}

func (r ratio) text() string {
	v, ok := r.value()
	if !ok {
		return "n/a"
	}
	return fmt.Sprintf("%.2f (%d/%d)", v, r.num, r.den)
}

// below melaporkan apakah nilai tidak memenuhi ambang. n/a tidak pernah
// ditandai.
func (r ratio) below(th *threshold) bool {
	v, ok := r.value()
	if !ok || th == nil {
		return false
	}
	if th.upper {
		return v > th.v
	}
	return v < th.v
}

func marks(below ...bool) string {
	if slices.Contains(below, true) {
		return mark
	}
	return ""
}

type row struct {
	name string
	r    ratio
	th   *threshold
}

func writeRows(b *strings.Builder, rows []row) {
	w := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "metrik\tnilai\tambang\t")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.name, r.r.text(), r.th, marks(r.r.below(r.th)))
	}
	w.Flush()
}

// ---- bantuan ----

// contextFor membatasi satu panggilan AI (termasuk percobaan ulang dan
// permintaan perbaikan) seperti worker.
func contextFor(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithTimeout(t.Context(), callTimeout)
}

// newCleaner menyiapkan penyaring teks error: base URL, host, dan API key
// diganti supaya tidak tercetak di log tes.
func newCleaner(baseURL, apiKey string) func(error) string {
	secrets := []string{baseURL}
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		secrets = append(secrets, u.Host)
		if h := u.Hostname(); h != "" && h != u.Host {
			secrets = append(secrets, h)
		}
	}
	if apiKey != "" {
		secrets = append(secrets, apiKey)
	}
	return func(err error) string {
		s := err.Error()
		for _, v := range secrets {
			s = strings.ReplaceAll(s, v, "***")
		}
		return s
	}
}

// userMeter mencatat panjang (rune) pesan pengguna pertama pada setiap
// permintaan chat, persis seperti yang dikirim client. Body dibaca lewat
// GetBody sehingga permintaan aslinya tidak berubah.
type userMeter struct {
	base  http.RoundTripper
	mu    sync.Mutex
	runes int
}

func (m *userMeter) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.GetBody != nil {
		if body, err := r.GetBody(); err == nil {
			m.measure(body)
		}
	}
	return m.base.RoundTrip(r)
}

func (m *userMeter) measure(body io.ReadCloser) {
	defer body.Close()
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return
	}
	for _, msg := range req.Messages {
		if msg.Role == "user" {
			n := utf8.RuneCountInString(msg.Content)
			m.mu.Lock()
			m.runes = max(m.runes, n)
			m.mu.Unlock()
			return
		}
	}
}

func (m *userMeter) reset() {
	m.mu.Lock()
	m.runes = 0
	m.mu.Unlock()
}

func (m *userMeter) max() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runes
}
