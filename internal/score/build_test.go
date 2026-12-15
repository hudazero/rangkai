package score

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

const (
	testVersion     = "pasangan-v1|llm-test"
	testRankVersion = "urutan-v1|llm-test"
)

// fixture adalah klip proyek uji H1-B1-C1 yang semuanya punya ucapan.
func fixture() (h, b, c store.Clip) {
	h = clip(1, store.SegmentHook, 1, "Kulit kusam?", "Ini tiga alasan kamu wajib coba serum Glow C.")
	b = clip(2, store.SegmentBody, 1, "Pertama, serum Glow C mengandung vitamin C sepuluh persen.")
	c = clip(3, store.SegmentCTA, 1, "Klik keranjang kuning sekarang, serum Glow C cuma delapan puluh sembilan ribu.")
	return h, b, c
}

// scored membuat baris tersimpan yang kuncinya cocok dengan teks klip saat ini
// (kunci dihitung dari teks utuh, bukan potongan Text).
func scored(from, to store.Clip, kind ai.PairKind, issues string) store.PairScore {
	return store.PairScore{
		FromClipID: from.ID, ToClipID: to.ID,
		InputKey: Key(testVersion, kind, fullText(from), fullText(to)),
		Issues:   issues,
	}
}

func failedRow(from, to store.Clip, kind ai.PairKind, msg string) store.PairScore {
	p := scored(from, to, kind, "")
	p.Error = msg
	return p
}

func savedOf(rows ...store.PairScore) map[store.PairKey]store.PairScore {
	m := map[store.PairKey]store.PairScore{}
	for _, r := range rows {
		m[store.PairKey{From: r.FromClipID, To: r.ToClipID}] = r
	}
	return m
}

// pairsOnly adalah masukan Build tanpa urutan lanjutan (RankVersion kosong),
// setara Build lama untuk tes penilaian pasangan.
func pairsOnly(clips []store.Clip, saved map[store.PairKey]store.PairScore) Input {
	return Input{PairVersion: testVersion, Clips: clips, Pairs: saved}
}

// withRanks adalah masukan Build lengkap dengan urutan lanjutan.
func withRanks(clips []store.Clip, saved map[store.PairKey]store.PairScore, ranks map[int64]store.SlotRank) Input {
	return Input{PairVersion: testVersion, RankVersion: testRankVersion, Clips: clips, Pairs: saved, Ranks: ranks}
}

// rankKeyOf menghitung kunci slot dari klip asal dan kandidat siapnya.
func rankKeyOf(from store.Clip, cands ...store.Clip) string {
	ns := make([]candNorm, len(cands))
	for i, c := range cands {
		ns[i] = candNorm{id: c.ID, norm: norm(fullText(c))}
	}
	return rankKey(testRankVersion, norm(fullText(from)), ns)
}

// rankRow membuat baris slot_ranks yang kuncinya cocok; entries disimpan
// sebagai JSON seperti worker.
func rankRow(t *testing.T, from store.Clip, cands []store.Clip, entries ...RankEntry) store.SlotRank {
	t.Helper()
	if entries == nil {
		entries = []RankEntry{}
	}
	js, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return store.SlotRank{FromClipID: from.ID, InputKey: rankKeyOf(from, cands...), Result: string(js)}
}

func ranksOf(rows ...store.SlotRank) map[int64]store.SlotRank {
	m := map[int64]store.SlotRank{}
	for _, r := range rows {
		m[r.FromClipID] = r
	}
	return m
}

func slotOf(t *testing.T, sum Summary, from int64) SlotView {
	t.Helper()
	for _, s := range sum.Slots {
		if s.ClipID == from {
			return s
		}
	}
	t.Fatalf("slot %d tidak ada: %+v", from, sum.Slots)
	return SlotView{}
}

func TestBuildStates(t *testing.T) {
	h, b, _ := fixture()
	const key = "1-2-0"

	t.Run("sisi klip", func(t *testing.T) {
		cases := []struct {
			name  string
			mod   func(c *store.Clip)
			state string
			note  string
		}{
			{"klip diproses", func(c *store.Clip) { c.Status = store.ClipProcessing }, StatePending, "Menunggu klip B1 selesai diproses."},
			{"klip antre", func(c *store.Clip) { c.Status = store.ClipQueued }, StatePending, "Menunggu klip B1 selesai diproses."},
			{"klip diunggah", func(c *store.Clip) { c.Status = store.ClipUploading }, StatePending, "Menunggu klip B1 selesai diproses."},
			{"transkrip antre", func(c *store.Clip) { c.TranscriptStatus = store.TranscriptQueued }, StatePending, "Menunggu transkrip B1."},
			{"transkrip diproses", func(c *store.Clip) { c.TranscriptStatus = store.TranscriptProcessing }, StatePending, "Menunggu transkrip B1."},
			{"tanpa suara", func(c *store.Clip) {
				c.HasAudio = false
				c.TranscriptStatus = store.TranscriptSkipped
				c.TranscriptSegments = nil
			}, StateUnscored, "Klip B1 tidak punya suara."},
			{"transkrip gagal", func(c *store.Clip) { c.TranscriptStatus = store.TranscriptFailed }, StateUnscored, "Transkrip B1 gagal. Ulangi transkripnya agar bisa dinilai."},
			{"belum ditranskrip", func(c *store.Clip) { c.TranscriptStatus = store.TranscriptNone }, StateUnscored, "Klip B1 belum punya transkrip."},
			{"selesai tanpa segmen", func(c *store.Clip) { c.TranscriptSegments = nil }, StateUnscored, "Klip B1 tidak berisi ucapan."},
			{"selesai dengan segmen kosong", func(c *store.Clip) { c.TranscriptSegments[0].Text = "   " }, StateUnscored, "Klip B1 tidak berisi ucapan."},
			{"selesai hanya simbol", func(c *store.Clip) { c.TranscriptSegments[0].Text = "♪ ♪ ..." }, StateUnscored, "Klip B1 tidak berisi ucapan."},
		}
		for _, tc := range cases {
			bb := clip(b.ID, b.Segment, b.Position, Text(b))
			tc.mod(&bb)
			// Baris lama dengan kunci teks asli tidak boleh dipakai.
			sum := Build(pairsOnly([]store.Clip{h, bb}, savedOf(scored(h, b, ai.PairSambung, "[]"))))
			pv, ok := sum.Pairs["1-2"]
			if !ok {
				t.Fatalf("%s: pasangan 1-2 tidak ada: %+v", tc.name, sum.Pairs)
			}
			if pv.State != tc.state || pv.Note != tc.note || pv.Score != nil {
				t.Errorf("%s: pasangan = %+v, ingin state %s note %q tanpa skor", tc.name, pv, tc.state, tc.note)
			}
			if pv.Reasons == nil || len(pv.Reasons) != 0 {
				t.Errorf("%s: reasons harus array kosong, dapat %#v", tc.name, pv.Reasons)
			}
			if pv.Label != "H1 → B1" || pv.Kind != "sambung" {
				t.Errorf("%s: label/kind = %q/%q", tc.name, pv.Label, pv.Kind)
			}
			if len(sum.Jobs) != 0 {
				t.Errorf("%s: tidak boleh ada job, dapat %+v", tc.name, sum.Jobs)
			}
			oa := sum.Combos[key]
			if oa.State != tc.state || oa.Score != nil || !reflect.DeepEqual(oa.Pairs, []string{"1-2"}) {
				t.Errorf("%s: kombinasi = %+v", tc.name, oa)
			}
		}
	})

	t.Run("klip gagal tidak ikut kombinasi", func(t *testing.T) {
		bb := b
		bb.Status = store.ClipFailed
		sum := Build(pairsOnly([]store.Clip{h, bb}, nil))
		if len(sum.Combos) != 0 || len(sum.Order) != 0 || len(sum.Pairs) != 0 || len(sum.Jobs) != 0 {
			t.Errorf("hasil = %+v, ingin kosong", sum)
		}
		// clipSide tetap mengenali klip gagal (dipakai bila dipanggil langsung).
		if s := clipSide(bb); s.state != StateUnscored || s.note != "Klip B1 gagal diproses." {
			t.Errorf("clipSide = %+v", s)
		}
	})

	t.Run("unscored mengalahkan pending; catatan dari sisi pertama", func(t *testing.T) {
		hh, bb := h, b
		hh.Status = store.ClipProcessing
		bb.TranscriptStatus = store.TranscriptSkipped
		pv := Build(pairsOnly([]store.Clip{hh, bb}, nil)).Pairs["1-2"]
		if pv.State != StateUnscored || pv.Note != "Klip B1 tidak punya suara." {
			t.Errorf("pasangan = %+v", pv)
		}
		hh, bb = h, b
		hh.TranscriptStatus = store.TranscriptFailed
		bb.TranscriptStatus = store.TranscriptNone
		pv = Build(pairsOnly([]store.Clip{hh, bb}, nil)).Pairs["1-2"]
		if pv.State != StateUnscored || pv.Note != "Transkrip H1 gagal. Ulangi transkripnya agar bisa dinilai." {
			t.Errorf("pasangan = %+v", pv)
		}
		hh, bb = h, b
		hh.TranscriptStatus = store.TranscriptQueued
		bb.Status = store.ClipProcessing
		pv = Build(pairsOnly([]store.Clip{hh, bb}, nil)).Pairs["1-2"]
		if pv.State != StatePending || pv.Note != "Menunggu transkrip H1." {
			t.Errorf("pasangan = %+v", pv)
		}
	})

	wantJob := Job{
		Pair:  Pair{From: 1, To: 2, Kind: ai.PairSambung},
		Key:   Key(testVersion, ai.PairSambung, Text(h), Text(b)),
		TextA: "Kulit kusam? Ini tiga alasan kamu wajib coba serum Glow C.",
		TextB: "Pertama, serum Glow C mengandung vitamin C sepuluh persen.",
	}
	pendingWithJob := func(t *testing.T, name string, clips []store.Clip, saved map[store.PairKey]store.PairScore, job Job) {
		t.Helper()
		sum := Build(pairsOnly(clips, saved))
		pv := sum.Pairs["1-2"]
		if pv.State != StatePending || pv.Note != "Menunggu dinilai AI." || pv.Score != nil {
			t.Errorf("%s: pasangan = %+v", name, pv)
		}
		if !reflect.DeepEqual(sum.Jobs, []Job{job}) {
			t.Errorf("%s: jobs = %+v, ingin %+v", name, sum.Jobs, job)
		}
		if st := sum.Combos[key].State; st != StatePending {
			t.Errorf("%s: kombinasi = %s, ingin pending", name, st)
		}
	}

	t.Run("belum dinilai atau kunci tidak cocok", func(t *testing.T) {
		pendingWithJob(t, "tanpa baris", []store.Clip{h, b}, nil, wantJob)

		stale := scored(h, b, ai.PairSambung, "[]")
		stale.InputKey = "kunci-lama"
		pendingWithJob(t, "kunci lama", []store.Clip{h, b}, savedOf(stale), wantJob)

		oldVersion := scored(h, b, ai.PairSambung, "[]")
		oldVersion.InputKey = Key("pasangan-v0|llm-test", ai.PairSambung, Text(h), Text(b))
		pendingWithJob(t, "versi lama", []store.Clip{h, b}, savedOf(oldVersion), wantJob)

		otherKind := scored(h, b, ai.PairFakta, "[]")
		pendingWithJob(t, "jenis lain", []store.Clip{h, b}, savedOf(otherKind), wantJob)

		failedOld := failedRow(h, b, ai.PairSambung, "rusak")
		failedOld.InputKey = "kunci-lama"
		pendingWithJob(t, "baris gagal dengan kunci lama", []store.Clip{h, b}, savedOf(failedOld), wantJob)

		// Teks berubah setelah dinilai: kunci baru, job membawa teks baru.
		edited := clip(b.ID, b.Segment, b.Position, "Pertama, toner Fresh Mint bikin segar.")
		job := wantJob
		job.Key = Key(testVersion, ai.PairSambung, Text(h), Text(edited))
		job.TextB = "Pertama, toner Fresh Mint bikin segar."
		pendingWithJob(t, "teks diedit", []store.Clip{h, edited}, savedOf(scored(h, b, ai.PairSambung, "[]")), job)

		for _, bad := range []string{"{rusak", "null", `{"code":"pengulangan"}`, ""} {
			pendingWithJob(t, "JSON rusak "+bad, []store.Clip{h, b}, savedOf(scored(h, b, ai.PairSambung, bad)), wantJob)
		}
	})

	t.Run("edit kecil tidak mengubah kunci", func(t *testing.T) {
		minor := clip(b.ID, b.Segment, b.Position, "  pertama serum glow-C mengandung VITAMIN C, sepuluh persen!! ")
		sum := Build(pairsOnly([]store.Clip{h, minor}, savedOf(scored(h, b, ai.PairSambung, "[]"))))
		if pv := sum.Pairs["1-2"]; pv.State != StateGood || len(sum.Jobs) != 0 {
			t.Errorf("pasangan = %+v, jobs = %+v", pv, sum.Jobs)
		}
	})

	t.Run("teks panjang: kunci dari teks utuh, AI menerima potongan", func(t *testing.T) {
		long := longWords(2300)
		lb := clip(b.ID, b.Segment, b.Position, long)

		// Belum dinilai: job membawa potongan, kuncinya dari teks utuh.
		sum := Build(pairsOnly([]store.Clip{h, lb}, nil))
		if len(sum.Jobs) != 1 {
			t.Fatalf("jobs = %d, ingin 1", len(sum.Jobs))
		}
		j := sum.Jobs[0]
		if j.TextB != Text(lb) || utf8.RuneCountInString(j.TextB) > 2*textEdgeRunes+3 {
			t.Errorf("TextB bukan potongan Text (%d rune)", utf8.RuneCountInString(j.TextB))
		}
		if j.Key != Key(testVersion, ai.PairSambung, Text(h), long) {
			t.Error("kunci job harus dihitung dari teks utuh")
		}
		if j.Key == Key(testVersion, ai.PairSambung, Text(h), Text(lb)) {
			t.Error("kunci job tidak boleh dihitung dari potongan")
		}

		// Satu koma dan perbedaan kapital di paruh awal mengubah potongan
		// yang dikirim ke AI, tetapi kuncinya tetap sama sehingga tidak
		// dinilai ulang.
		edited := strings.Replace(long, "kata5 ", "Kata5, ", 1)
		eb := clip(b.ID, b.Segment, b.Position, edited)
		if Text(eb) == Text(lb) {
			t.Fatal("uji tidak valid: potongan harus berbeda setelah koma ditambah")
		}
		sum = Build(pairsOnly([]store.Clip{h, eb}, savedOf(scored(h, lb, ai.PairSambung, "[]"))))
		if pv := sum.Pairs["1-2"]; pv.State != StateGood || len(sum.Jobs) != 0 {
			t.Errorf("koma di teks panjang memicu penilaian ulang: pasangan = %+v, jobs = %d", pv, len(sum.Jobs))
		}

		// Kata yang berubah di bagian yang tidak dikirim ke AI tetap
		// memicu penilaian ulang.
		middle := clip(b.ID, b.Segment, b.Position, strings.Replace(long, "kata150 ", "lain150 ", 1))
		if Text(middle) != Text(lb) {
			t.Fatal("uji tidak valid: kata150 harus berada di bagian tengah yang dibuang")
		}
		sum = Build(pairsOnly([]store.Clip{h, middle}, savedOf(scored(h, lb, ai.PairSambung, "[]"))))
		if len(sum.Jobs) != 1 {
			t.Errorf("isi tengah berubah harus dinilai ulang: jobs = %d", len(sum.Jobs))
		}
	})

	t.Run("baris gagal dengan kunci cocok", func(t *testing.T) {
		for _, msg := range []string{"batas waktu habis", "batas waktu habis."} {
			sum := Build(pairsOnly([]store.Clip{h, b}, savedOf(failedRow(h, b, ai.PairSambung, msg))))
			pv := sum.Pairs["1-2"]
			want := "Penilaian AI gagal: batas waktu habis. Tekan Render untuk mencoba lagi."
			if pv.State != StateFailed || pv.Note != want || pv.Score != nil {
				t.Errorf("pasangan = %+v", pv)
			}
			if len(sum.Jobs) != 0 {
				t.Errorf("baris gagal tidak boleh dijadikan job: %+v", sum.Jobs)
			}
			if oa := sum.Combos[key]; oa.State != StateFailed || oa.Score != nil {
				t.Errorf("kombinasi = %+v", oa)
			}
		}
	})

	t.Run("sudah dinilai", func(t *testing.T) {
		issues := `[{"code":"rujukan_hilang","quote_b":"Pertama, serum Glow C"},{"code":"kode_lama","quote_a":"x"}]`
		sum := Build(pairsOnly([]store.Clip{h, b}, savedOf(scored(h, b, ai.PairSambung, issues))))
		pv := sum.Pairs["1-2"]
		if pv.State != StateUnsure || pv.Score == nil || *pv.Score != 55 || pv.Note != "" {
			t.Fatalf("pasangan = %+v", pv)
		}
		if want := []string{"Merujuk hal yang belum disebut: “Pertama, serum Glow C”"}; !reflect.DeepEqual(pv.Reasons, want) {
			t.Errorf("reasons = %q, ingin %q", pv.Reasons, want)
		}
		oa := sum.Combos[key]
		if oa.State != StateUnsure || oa.Score == nil || *oa.Score != 55 {
			t.Errorf("kombinasi = %+v", oa)
		}
		if len(sum.Jobs) != 0 {
			t.Errorf("jobs = %+v", sum.Jobs)
		}
	})
}

// TestBuildComboPriority menggantikan TestBuildOutputPriority: prioritas
// yang sama, kini per combo_key.
func TestBuildComboPriority(t *testing.T) {
	h, b, c := fixture()
	const key = "1-2-3"
	clips := []store.Clip{h, b, c}
	stale := func(p store.PairScore) store.PairScore { p.InputKey = "kunci-lama"; return p }
	silentC := func() store.Clip {
		cc := c
		cc.TranscriptStatus = store.TranscriptSkipped
		return cc
	}()

	cases := []struct {
		name  string
		clips []store.Clip
		saved map[store.PairKey]store.PairScore
		state string
		score int // -1 berarti nil
		jobs  int
	}{
		{"semua dinilai: masalah digabung", clips, savedOf(
			scored(h, b, ai.PairSambung, "[]"),
			scored(b, c, ai.PairSambung, `[{"code":"pengulangan","quote_a":"serum Glow C","quote_b":"serum Glow C"}]`),
			scored(h, c, ai.PairFakta, "[]"),
		), StateUnsure, 75, 0},
		{"kode sama di dua pasangan dihitung dua kali", clips, savedOf(
			scored(h, b, ai.PairSambung, `[{"code":"pengulangan","quote_a":"a b","quote_b":"a b"}]`),
			scored(b, c, ai.PairSambung, `[{"code":"pengulangan","quote_a":"a b","quote_b":"a b"},{"code":"rujukan_hilang","quote_b":"a b"}]`),
			scored(h, c, ai.PairFakta, "[]"),
		), StateBad, 5, 0},
		{"pending mengalahkan label yang belum bad", clips, savedOf(
			scored(h, b, ai.PairSambung, `[{"code":"pengulangan","quote_a":"a b","quote_b":"a b"}]`),
			stale(scored(b, c, ai.PairSambung, "[]")),
			scored(h, c, ai.PairFakta, "[]"),
		), StatePending, -1, 1},
		{"bad parsial (kode berat) mengalahkan pending", clips, savedOf(
			scored(h, b, ai.PairSambung, `[{"code":"produk_beda","quote_a":"a b","quote_b":"c d"}]`),
			stale(scored(b, c, ai.PairSambung, "[]")),
			scored(h, c, ai.PairFakta, "[]"),
		), StateBad, 0, 1},
		{"bad parsial (skor < 50) mengalahkan pending", clips, savedOf(
			scored(h, b, ai.PairSambung, `[{"code":"rujukan_hilang","quote_b":"a b"}]`),
			scored(b, c, ai.PairSambung, `[{"code":"pengulangan","quote_a":"a b","quote_b":"a b"}]`),
			stale(scored(h, c, ai.PairFakta, "[]")),
		), StateBad, 30, 1},
		{"failed mengalahkan pending", clips, savedOf(
			scored(h, b, ai.PairSambung, "[]"),
			stale(scored(b, c, ai.PairSambung, "[]")),
			failedRow(h, c, ai.PairFakta, "jawaban AI tidak sesuai format"),
		), StateFailed, -1, 1},
		{"bad parsial mengalahkan failed", clips, savedOf(
			scored(h, b, ai.PairSambung, "[]"),
			failedRow(b, c, ai.PairSambung, "jawaban AI tidak sesuai format"),
			scored(h, c, ai.PairFakta, `[{"code":"fakta_bertentangan","quote_a":"a b","quote_b":"c d"}]`),
		), StateBad, 0, 0},
		{"unscored mengalahkan failed", []store.Clip{h, b, silentC}, savedOf(
			failedRow(h, b, ai.PairSambung, "jawaban AI tidak sesuai format"),
		), StateUnscored, -1, 0},
		{"unscored mengalahkan label yang belum bad", []store.Clip{h, b, silentC}, savedOf(
			scored(h, b, ai.PairSambung, `[{"code":"rujukan_hilang","quote_b":"a b"}]`),
		), StateUnscored, -1, 0},
	}
	for _, tc := range cases {
		sum := Build(pairsOnly(tc.clips, tc.saved))
		oa, ok := sum.Combos[key]
		if !ok {
			t.Fatalf("%s: kombinasi %s tidak ada: %+v", tc.name, key, sum.Combos)
		}
		if oa.State != tc.state {
			t.Errorf("%s: state = %s, ingin %s (pairs %+v)", tc.name, oa.State, tc.state, sum.Pairs)
		}
		switch {
		case tc.score < 0 && oa.Score != nil:
			t.Errorf("%s: skor = %d, ingin nil", tc.name, *oa.Score)
		case tc.score >= 0 && (oa.Score == nil || *oa.Score != tc.score):
			t.Errorf("%s: skor = %v, ingin %d", tc.name, oa.Score, tc.score)
		}
		if !reflect.DeepEqual(oa.Pairs, []string{"1-2", "2-3", "1-3"}) {
			t.Errorf("%s: pairs = %v", tc.name, oa.Pairs)
		}
		if len(sum.Jobs) != tc.jobs {
			t.Errorf("%s: jobs = %+v, ingin %d", tc.name, sum.Jobs, tc.jobs)
		}
		if oa.Kecocokan != nil || oa.CekDulu {
			t.Errorf("%s: tanpa urutan lanjutan kecocokan harus null: %+v", tc.name, oa)
		}
	}
}

// TestBuildBrollBadFakta: body B-roll tanpa suara membuat sambungan H→B dan
// B→C tidak bisa dinilai, tetapi produk_beda yang terbukti di H…C tetap
// membuat kombinasi "bad" (build-1). Rincian tiap pasangan tetap tersedia.
func TestBuildBrollBadFakta(t *testing.T) {
	h := clip(1, store.SegmentHook, 1, "Kulit kusam? Ini tiga alasan kamu wajib coba serum Glow C.")
	c := clip(3, store.SegmentCTA, 1, "Langsung checkout toner Fresh Mint sekarang.")
	var bodies []store.Clip
	var keys []string
	for i := range 3 {
		b := clip(int64(10+i), store.SegmentBody, i+1)
		b.HasAudio = false
		b.TranscriptStatus = store.TranscriptSkipped
		bodies = append(bodies, b)
		keys = append(keys, "1-"+strconv.Itoa(10+i)+"-3")
	}
	clips := append([]store.Clip{h, c}, bodies...)

	// Sebelum H…C dinilai: semua kombinasi unscored, H…C tetap dikirim ke AI.
	sum := Build(pairsOnly(clips, nil))
	if len(sum.Jobs) != 1 || sum.Jobs[0].Pair != (Pair{From: 1, To: 3, Kind: ai.PairFakta}) {
		t.Fatalf("jobs = %+v, ingin hanya fakta 1-3", sum.Jobs)
	}
	for _, k := range keys {
		if oa := sum.Combos[k]; oa.State != StateUnscored || oa.Score != nil {
			t.Errorf("kombinasi %s sebelum dinilai = %+v, ingin unscored", k, oa)
		}
	}

	issues := `[{"code":"produk_beda","quote_a":"serum Glow C","quote_b":"toner Fresh Mint"}]`
	sum = Build(pairsOnly(clips, savedOf(scored(h, c, ai.PairFakta, issues))))
	for i, k := range keys {
		oa := sum.Combos[k]
		if oa.State != StateBad || oa.Score == nil || *oa.Score != 0 {
			t.Errorf("kombinasi %s = %+v, ingin bad skor 0", k, oa)
		}
		bid := strconv.FormatInt(bodies[i].ID, 10)
		if want := []string{"1-" + bid, bid + "-3", "1-3"}; !reflect.DeepEqual(oa.Pairs, want) {
			t.Errorf("kombinasi %s pairs = %v, ingin %v", k, oa.Pairs, want)
		}
		if pv := sum.Pairs["1-"+bid]; pv.State != StateUnscored || pv.Note != "Klip B"+strconv.Itoa(i+1)+" tidak punya suara." {
			t.Errorf("pasangan 1-%s = %+v", bid, pv)
		}
	}
	pv := sum.Pairs["1-3"]
	if want := []string{"Produk berbeda: “serum Glow C” vs “toner Fresh Mint”"}; pv.State != StateBad || !reflect.DeepEqual(pv.Reasons, want) {
		t.Errorf("pasangan 1-3 = %+v", pv)
	}
	if len(sum.Jobs) != 0 {
		t.Errorf("jobs = %+v, ingin kosong", sum.Jobs)
	}
}

func TestBuildDedupAndKind(t *testing.T) {
	h, b, c := fixture()
	c2 := clip(5, store.SegmentCTA, 2, "Yuk checkout sekarang juga.")

	t.Run("pasangan bersama dinilai sekali; job urut combo.Generate", func(t *testing.T) {
		sum := Build(pairsOnly([]store.Clip{h, b, c, c2}, nil))
		var got []Pair
		for _, j := range sum.Jobs {
			got = append(got, j.Pair)
		}
		want := []Pair{
			{From: 1, To: 2, Kind: ai.PairSambung},
			{From: 2, To: 3, Kind: ai.PairSambung},
			{From: 1, To: 3, Kind: ai.PairFakta},
			{From: 2, To: 5, Kind: ai.PairSambung},
			{From: 1, To: 5, Kind: ai.PairFakta},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("jobs = %+v, ingin %+v", got, want)
		}
		if len(sum.Pairs) != 5 {
			t.Errorf("jumlah pasangan = %d, ingin 5", len(sum.Pairs))
		}
		if p := sum.Pairs["1-3"]; p.Label != "H1 … C1" || p.Kind != "fakta" {
			t.Errorf("pasangan fakta = %+v", p)
		}
		if p := sum.Pairs["2-5"]; p.Label != "B1 → C2" || p.Kind != "sambung" {
			t.Errorf("pasangan sambung = %+v", p)
		}
		if got := sum.Combos["1-2-5"].Pairs; !reflect.DeepEqual(got, []string{"1-2", "2-5", "1-5"}) {
			t.Errorf("pairs 1-2-5 = %v", got)
		}
	})

	t.Run("H+C: pasangan langsung adalah sambung", func(t *testing.T) {
		sum := Build(pairsOnly([]store.Clip{h, c}, nil))
		p := sum.Pairs["1-3"]
		if p.Kind != "sambung" || p.Label != "H1 → C1" {
			t.Errorf("pasangan 1-3 = %+v, ingin sambung", p)
		}
		if len(sum.Jobs) != 1 || sum.Jobs[0].Kind != ai.PairSambung || sum.Jobs[0].Key != Key(testVersion, ai.PairSambung, Text(h), Text(c)) {
			t.Errorf("jobs = %+v", sum.Jobs)
		}
		if got := sum.Combos["1-0-3"].Pairs; !reflect.DeepEqual(got, []string{"1-3"}) {
			t.Errorf("pairs 1-0-3 = %v", got)
		}
	})

	t.Run("hasil bersama dipakai semua kombinasi", func(t *testing.T) {
		saved := savedOf(
			scored(h, b, ai.PairSambung, "[]"), scored(b, c, ai.PairSambung, "[]"), scored(h, c, ai.PairFakta, "[]"),
			scored(b, c2, ai.PairSambung, "[]"), scored(h, c2, ai.PairFakta, "[]"),
		)
		sum := Build(pairsOnly([]store.Clip{h, b, c, c2}, saved))
		for _, k := range []string{"1-2-3", "1-2-5"} {
			if oa := sum.Combos[k]; oa.State != StateGood || oa.Score == nil || *oa.Score != 100 {
				t.Errorf("kombinasi %s = %+v", k, oa)
			}
		}
	})
}

// TestBuildPlannedOnly menggantikan TestBuildSkipsOutputWithMissingClip:
// kombinasi dengan klip gagal atau duplikat tidak ada di Combos, sedangkan
// kombinasi dengan klip yang masih diproses tetap ada dengan state pending.
func TestBuildPlannedOnly(t *testing.T) {
	h, b, c := fixture()
	dup := clip(4, store.SegmentBody, 2, Text(b))
	dup.DuplicateOf = ptr(b.ID)
	failed := clip(5, store.SegmentBody, 3, "Kedua, teksturnya ringan.")
	failed.Status = store.ClipFailed
	proc := clip(6, store.SegmentBody, 4)
	proc.Status = store.ClipProcessing
	proc.TranscriptStatus = store.TranscriptNone

	sum := Build(withRanks([]store.Clip{h, b, dup, failed, proc, c}, nil, nil))
	var keys []string
	for _, r := range sum.Order {
		keys = append(keys, r.Key)
	}
	if len(keys) != 2 || !reflect.DeepEqual(sortedCopy(keys), []string{"1-2-3", "1-6-3"}) {
		t.Fatalf("Order = %v, ingin 1-2-3 dan 1-6-3", keys)
	}
	if len(sum.Combos) != 2 {
		t.Errorf("Combos = %+v", sum.Combos)
	}
	if oa := sum.Combos["1-6-3"]; oa.State != StatePending || oa.Score != nil {
		t.Errorf("kombinasi dengan klip diproses = %+v, ingin pending", oa)
	}
	for id := range sum.Pairs {
		for _, bad := range []string{"4", "5"} {
			if strings.HasPrefix(id, bad+"-") || strings.HasSuffix(id, "-"+bad) {
				t.Errorf("pasangan %s memuat klip duplikat/gagal", id)
			}
		}
	}
	for _, s := range sum.Slots {
		if s.ClipID == dup.ID || s.ClipID == failed.ID {
			t.Errorf("klip duplikat/gagal menjadi asal slot: %+v", s)
		}
		for _, it := range s.Items {
			if it.ClipID == dup.ID || it.ClipID == failed.ID {
				t.Errorf("klip duplikat/gagal menjadi kandidat: %+v", s)
			}
		}
	}
	// Klip diproses ikut sebagai kandidat, jadi slot H1 menunggu.
	if s := slotOf(t, sum, h.ID); s.State != StatePending || s.Note != "Menunggu klip B4 selesai diproses." {
		t.Errorf("slot H1 = %+v", s)
	}
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestBuildEdgeCases(t *testing.T) {
	sum := Build(Input{PairVersion: testVersion, RankVersion: testRankVersion})
	if sum.Pairs == nil || sum.Combos == nil || sum.Order == nil || sum.Slots == nil || sum.Jobs == nil || sum.RankJobs == nil {
		t.Fatalf("hasil kosong harus berisi map/slice kosong, bukan nil: %+v", sum)
	}
	for name, v := range map[string]any{"ai_pairs": sum.Pairs, "ai_combos": sum.Combos} {
		if js, _ := json.Marshal(v); string(js) != "{}" {
			t.Errorf("JSON %s kosong = %s, ingin {}", name, js)
		}
	}
	if js, _ := json.Marshal(sum.Slots); string(js) != "[]" {
		t.Errorf("JSON ai_slots kosong = %s, ingin []", js)
	}

	// Satu segmen saja: tidak ada kombinasi, pasangan, maupun slot.
	h, _, _ := fixture()
	h2 := clip(7, store.SegmentHook, 2, "Hook kedua di sini ya.")
	sum = Build(withRanks([]store.Clip{h, h2}, nil, nil))
	if len(sum.Combos) != 0 || len(sum.Order) != 0 || len(sum.Slots) != 0 || len(sum.Jobs) != 0 || len(sum.RankJobs) != 0 {
		t.Errorf("satu segmen = %+v", sum)
	}

	// Satu sisi belum siap: JSON OutputAI lengkap dengan field baru.
	_, b, _ := fixture()
	bb := b
	bb.TranscriptStatus = store.TranscriptSkipped
	oa := Build(pairsOnly([]store.Clip{h, bb}, nil)).Combos["1-2-0"]
	if js, _ := json.Marshal(oa); string(js) != `{"state":"unscored","score":null,"pairs":["1-2"],"kecocokan":null,"cek_dulu":false}` {
		t.Errorf("JSON kombinasi = %s", js)
	}
}

func TestViewJSON(t *testing.T) {
	h, b, _ := fixture()

	pending := Build(pairsOnly([]store.Clip{h, b}, nil))
	js, _ := json.Marshal(pending.Pairs["1-2"])
	if want := `{"label":"H1 → B1","kind":"sambung","state":"pending","score":null,"reasons":[],"note":"Menunggu dinilai AI."}`; string(js) != want {
		t.Errorf("JSON pending =\n %s\ningin\n %s", js, want)
	}

	good := Build(pairsOnly([]store.Clip{h, b}, savedOf(scored(h, b, ai.PairSambung, "[]"))))
	js, _ = json.Marshal(good.Pairs["1-2"])
	if want := `{"label":"H1 → B1","kind":"sambung","state":"good","score":100,"reasons":[],"note":""}`; string(js) != want {
		t.Errorf("JSON good =\n %s\ningin\n %s", js, want)
	}
	js, _ = json.Marshal(good.Combos["1-2-0"])
	if want := `{"state":"good","score":100,"pairs":["1-2"],"kecocokan":null,"cek_dulu":false}`; string(js) != want {
		t.Errorf("JSON kombinasi = %s, ingin %s", js, want)
	}

	// Issue yang disimpan worker: kutipan kosong tidak ikut ditulis.
	js, _ = json.Marshal([]Issue{{Code: "rujukan_hilang", QuoteB: "nah yang tadi"}})
	if want := `[{"code":"rujukan_hilang","quote_b":"nah yang tadi"}]`; string(js) != want {
		t.Errorf("JSON issue = %s, ingin %s", js, want)
	}

	// Slot ranked: field JSON sesuai kontrak.
	ranked := Build(withRanks([]store.Clip{h, b}, nil, ranksOf(rankRow(t, h, []store.Clip{b},
		RankEntry{ClipID: b.ID, Nilai: NilaiCukup}))))
	js, _ = json.Marshal(ranked.Slots)
	if want := `[{"clip_id":1,"label":"H1","next_segment":"body","state":"ranked","note":"","items":[{"clip_id":2,"nilai":"cukup","kutipan_a":"","kutipan_b":"","alasan":"","diturunkan":false,"label":"B1","konflik":false}]}]`; string(js) != want {
		t.Errorf("JSON slot =\n %s\ningin\n %s", js, want)
	}
	js, _ = json.Marshal(pending.Slots)
	if string(js) != "[]" {
		t.Errorf("tanpa RankVersion slot harus [], dapat %s", js)
	}
}

func TestDecodeIssues(t *testing.T) {
	if iss, ok := DecodeIssues("[]"); !ok || iss == nil || len(iss) != 0 {
		t.Errorf(`DecodeIssues("[]") = %#v, %v`, iss, ok)
	}
	want := []Issue{{Code: "pengulangan", QuoteA: "a b", QuoteB: "c d"}}
	if iss, ok := DecodeIssues(`[{"code":"pengulangan","quote_a":"a b","quote_b":"c d"}]`); !ok || !reflect.DeepEqual(iss, want) {
		t.Errorf("DecodeIssues = %#v, %v", iss, ok)
	}
	for _, bad := range []string{"", "null", "{", `{"code":"x"}`, `[{"code":1}]`} {
		if _, ok := DecodeIssues(bad); ok {
			t.Errorf("DecodeIssues(%q) harus gagal", bad)
		}
	}
}

// --- Urutan lanjutan di Build ---

func TestBuildWithoutOutputs(t *testing.T) {
	h, b, c := fixture()
	sum := Build(withRanks([]store.Clip{h, b, c}, nil, nil))
	if len(sum.Jobs) != 3 {
		t.Errorf("jobs = %+v, ingin 3 pasangan", sum.Jobs)
	}
	if len(sum.RankJobs) != 2 || sum.RankJobs[0].From != h.ID || sum.RankJobs[1].From != b.ID {
		t.Fatalf("rank jobs = %+v, ingin slot H1 lalu B1", sum.RankJobs)
	}
	j := sum.RankJobs[0]
	if j.Label != "H1" || j.Next != "body" || j.Key != rankKeyOf(h, b) {
		t.Errorf("rank job H1 = %+v", j)
	}
	if j.Before != fullText(h) || len(j.Cands) != 1 || j.Cands[0] != (RankCand{ClipID: b.ID, Label: "B1", Text: fullText(b)}) {
		t.Errorf("isi rank job H1 = %+v", j)
	}
	if sum.RankJobs[1].Next != "cta" {
		t.Errorf("rank job B1 next = %q", sum.RankJobs[1].Next)
	}
	for _, s := range sum.Slots {
		if s.State != StatePending || s.Note != "Menunggu diurutkan AI." || s.Items == nil || len(s.Items) != 0 {
			t.Errorf("slot = %+v", s)
		}
	}
	if oa := sum.Combos["1-2-3"]; oa.Kecocokan != nil {
		t.Errorf("kecocokan sebelum diurutkan = %v, ingin null", *oa.Kecocokan)
	}

	// Tanpa RankVersion: tidak ada slot maupun rank job.
	sum = Build(pairsOnly([]store.Clip{h, b, c}, nil))
	if len(sum.Slots) != 0 || len(sum.RankJobs) != 0 || len(sum.Jobs) != 3 {
		t.Errorf("tanpa RankVersion: slots %d, rank jobs %d, jobs %d", len(sum.Slots), len(sum.RankJobs), len(sum.Jobs))
	}
}

func TestBuildHookCTA(t *testing.T) {
	h, _, c := fixture()
	c2 := clip(5, store.SegmentCTA, 2, "Yuk checkout sekarang juga.")
	sum := Build(withRanks([]store.Clip{h, c, c2}, nil, nil))
	if len(sum.Slots) != 1 || sum.Slots[0].NextSegment != "cta" {
		t.Fatalf("slots = %+v, ingin satu slot hook ke cta", sum.Slots)
	}
	if len(sum.RankJobs) != 1 || sum.RankJobs[0].Next != "cta" || len(sum.RankJobs[0].Cands) != 2 {
		t.Fatalf("rank jobs = %+v", sum.RankJobs)
	}

	ranks := ranksOf(rankRow(t, h, []store.Clip{c, c2},
		RankEntry{ClipID: c.ID, Nilai: NilaiKuat, KutipanA: "serum Glow C", KutipanB: "serum Glow C cuma", Alasan: "Produk sama."},
		RankEntry{ClipID: c2.ID, Nilai: NilaiLemah, KutipanB: "Yuk checkout sekarang", Alasan: "Tanpa produk."},
	))
	sum = Build(withRanks([]store.Clip{h, c, c2}, nil, ranks))
	if len(sum.RankJobs) != 0 {
		t.Errorf("rank jobs = %+v, ingin kosong", sum.RankJobs)
	}
	s := sum.Slots[0]
	if s.State != StateRanked || len(s.Items) != 2 || s.Items[0].Label != "C1" || s.Items[1].Label != "C2" {
		t.Fatalf("slot = %+v", s)
	}
	for key, want := range map[string]float64{"1-0-3": 1, "1-0-5": -1} {
		if oa := sum.Combos[key]; oa.Kecocokan == nil || *oa.Kecocokan != want {
			t.Errorf("kecocokan %s = %v, ingin %v", key, oa.Kecocokan, want)
		}
	}
}

func TestBuildKecocokan(t *testing.T) {
	h, b, c := fixture()
	b2 := clip(4, store.SegmentBody, 2, "Kedua, teksturnya ringan dan cepat meresap.")
	clips := []store.Clip{h, b, b2, c}
	hRow := rankRow(t, h, []store.Clip{b, b2},
		RankEntry{ClipID: b.ID, Nilai: NilaiKuat},
		RankEntry{ClipID: b2.ID, Nilai: NilaiTakDinilai, Alasan: missingReason},
	)
	bRow := rankRow(t, b, []store.Clip{c}, RankEntry{ClipID: c.ID, Nilai: NilaiCukup})
	b2Row := rankRow(t, b2, []store.Clip{c}, RankEntry{ClipID: c.ID, Nilai: NilaiLemah})

	sum := Build(withRanks(clips, nil, ranksOf(hRow, bRow, b2Row)))
	want := map[string]*float64{
		"1-2-3": new(0.5), // (1 + 0) / 2
		"1-4-3": new(-1.0),
	}
	for key, w := range want {
		got := sum.Combos[key].Kecocokan
		if got == nil || *got != *w {
			t.Errorf("kecocokan %s = %v, ingin %v", key, got, *w)
		}
	}

	// Hanya slot H1 yang terurut dan B2 tak_dinilai: 1-4-3 tidak punya
	// transisi terhitung -> null.
	sum = Build(withRanks(clips, nil, ranksOf(hRow)))
	if k := sum.Combos["1-4-3"].Kecocokan; k != nil {
		t.Errorf("kecocokan 1-4-3 = %v, ingin null", *k)
	}
	if k := sum.Combos["1-2-3"].Kecocokan; k == nil || *k != 1 {
		t.Errorf("kecocokan 1-2-3 = %v, ingin 1", k)
	}

	// Pembulatan dua desimal: (1 + 0 + 0) / 3 tidak mungkin di 3 segmen,
	// jadi uji lewat dua transisi: (1 + -1) / 2 = 0.
	sum = Build(withRanks(clips, nil, ranksOf(hRow, rankRow(t, b, []store.Clip{c}, RankEntry{ClipID: c.ID, Nilai: NilaiLemah}))))
	if k := sum.Combos["1-2-3"].Kecocokan; k == nil || *k != 0 {
		t.Errorf("kecocokan 1-2-3 = %v, ingin 0", k)
	}
}

func TestBuildKonflik(t *testing.T) {
	h, b, c := fixture()
	ranks := ranksOf(rankRow(t, h, []store.Clip{b},
		RankEntry{ClipID: b.ID, Nilai: NilaiKuat, KutipanA: "serum Glow C", KutipanB: "serum Glow C mengandung"}))

	// Tanpa masalah pasangan: tidak konflik.
	sum := Build(withRanks([]store.Clip{h, b, c}, savedOf(scored(h, b, ai.PairSambung, "[]")), ranks))
	if it := slotOf(t, sum, h.ID).Items[0]; it.Konflik {
		t.Errorf("item = %+v, ingin tanpa konflik", it)
	}
	if sum.Combos["1-2-3"].CekDulu {
		t.Error("cek_dulu tanpa konflik")
	}

	// Pasangan yang sama punya masalah terverifikasi: konflik.
	issues := `[{"code":"rujukan_hilang","quote_b":"Pertama, serum Glow C"}]`
	sum = Build(withRanks([]store.Clip{h, b, c}, savedOf(scored(h, b, ai.PairSambung, issues)), ranks))
	if it := slotOf(t, sum, h.ID).Items[0]; !it.Konflik {
		t.Errorf("item = %+v, ingin konflik", it)
	}
	if !sum.Combos["1-2-3"].CekDulu {
		t.Error("cek_dulu harus true")
	}

	// Item cukup tidak pernah konflik walau pasangan bermasalah.
	cukup := ranksOf(rankRow(t, h, []store.Clip{b}, RankEntry{ClipID: b.ID, Nilai: NilaiCukup}))
	sum = Build(withRanks([]store.Clip{h, b, c}, savedOf(scored(h, b, ai.PairSambung, issues)), cukup))
	if it := slotOf(t, sum, h.ID).Items[0]; it.Konflik || sum.Combos["1-2-3"].CekDulu {
		t.Errorf("item cukup = %+v, cek_dulu %v", it, sum.Combos["1-2-3"].CekDulu)
	}
}

func TestBuildSlotStates(t *testing.T) {
	h, b, c := fixture()

	t.Run("kandidat pending: slot pending tanpa job", func(t *testing.T) {
		bb := b
		bb.TranscriptStatus = store.TranscriptProcessing
		sum := Build(withRanks([]store.Clip{h, bb, c}, nil, nil))
		s := slotOf(t, sum, h.ID)
		if s.State != StatePending || s.Note != "Menunggu transkrip B1." {
			t.Errorf("slot H1 = %+v", s)
		}
		for _, j := range sum.RankJobs {
			if j.From == h.ID || j.From == bb.ID {
				t.Errorf("rank job tidak boleh ada untuk slot yang menunggu: %+v", j)
			}
		}
		// Asal pending: slot B1 juga pending dengan catatan asal.
		if s := slotOf(t, sum, bb.ID); s.State != StatePending || s.Note != "Menunggu transkrip B1." {
			t.Errorf("slot B1 = %+v", s)
		}
	})

	t.Run("tiga body diunggah bersamaan", func(t *testing.T) {
		b2 := clip(4, store.SegmentBody, 2, "Kedua, teksturnya ringan.")
		b3 := clip(5, store.SegmentBody, 3, "Ketiga, harganya terjangkau.")
		p2, p3 := b2, b3
		p2.Status, p3.Status = store.ClipProcessing, store.ClipProcessing
		sum := Build(withRanks([]store.Clip{h, b, p2, p3}, nil, nil))
		for _, j := range sum.RankJobs {
			if j.From == h.ID {
				t.Errorf("slot hook tidak boleh diurutkan sebelum semua body siap: %+v", j)
			}
		}
		sum = Build(withRanks([]store.Clip{h, b, b2, b3}, nil, nil))
		n := 0
		for _, j := range sum.RankJobs {
			if j.From == h.ID {
				n++
				if len(j.Cands) != 3 {
					t.Errorf("kandidat = %+v, ingin 3", j.Cands)
				}
			}
		}
		if n != 1 {
			t.Errorf("rank job hook = %d, ingin tepat 1", n)
		}
	})

	t.Run("kandidat unscored jadi tak_dinilai", func(t *testing.T) {
		silent := clip(4, store.SegmentBody, 2)
		silent.HasAudio = false
		silent.TranscriptStatus = store.TranscriptSkipped
		clips := []store.Clip{h, b, silent, c}
		sum := Build(withRanks(clips, nil, nil))
		var job *RankJob
		for i := range sum.RankJobs {
			if sum.RankJobs[i].From == h.ID {
				job = &sum.RankJobs[i]
			}
		}
		if job == nil || len(job.Cands) != 1 || job.Cands[0].ClipID != b.ID || job.Key != rankKeyOf(h, b) {
			t.Fatalf("rank job hook = %+v, ingin hanya B1", job)
		}
		sum = Build(withRanks(clips, nil, ranksOf(rankRow(t, h, []store.Clip{b}, RankEntry{ClipID: b.ID, Nilai: NilaiKuat}))))
		s := slotOf(t, sum, h.ID)
		want := []SlotItem{
			{RankEntry: RankEntry{ClipID: b.ID, Nilai: NilaiKuat}, Label: "B1"},
			{RankEntry: RankEntry{ClipID: silent.ID, Nilai: NilaiTakDinilai, Alasan: "Klip B2 tidak punya suara."}, Label: "B2"},
		}
		if s.State != StateRanked || !reflect.DeepEqual(s.Items, want) {
			t.Errorf("slot = %+v", s)
		}
		// Transisi ke kandidat tak_dinilai tidak dihitung.
		if k := sum.Combos["1-4-3"].Kecocokan; k != nil {
			t.Errorf("kecocokan 1-4-3 = %v, ingin null", *k)
		}
		// Asal unscored: slot unscored dengan catatan asal.
		if s := slotOf(t, sum, silent.ID); s.State != StateUnscored || s.Note != "Klip B2 tidak punya suara." {
			t.Errorf("slot B2 = %+v", s)
		}
	})

	t.Run("tidak ada kandidat siap", func(t *testing.T) {
		cc := c
		cc.TranscriptStatus = store.TranscriptFailed
		sum := Build(withRanks([]store.Clip{h, b, cc}, nil, nil))
		if s := slotOf(t, sum, b.ID); s.State != StateUnscored || s.Note != "Tidak ada kandidat yang bisa diurutkan." {
			t.Errorf("slot B1 = %+v", s)
		}
	})

	t.Run("lebih dari 16 kandidat", func(t *testing.T) {
		clips := []store.Clip{h}
		for i := range ai.MaxRankCandidates + 1 {
			clips = append(clips, clip(int64(100+i), store.SegmentBody, i+1, "Isi body nomor "+strconv.Itoa(i)+" ya."))
		}
		sum := Build(withRanks(clips, nil, nil))
		if s := slotOf(t, sum, h.ID); s.State != StateUnscored || s.Note != "Terlalu banyak kandidat (maksimal 16) untuk diurutkan AI." {
			t.Errorf("slot = %+v", s)
		}
		if len(sum.RankJobs) != 0 {
			t.Errorf("rank jobs = %+v", sum.RankJobs)
		}
		// Tepat 16 masih diurutkan.
		sum = Build(withRanks(clips[:ai.MaxRankCandidates+1], nil, nil))
		if len(sum.RankJobs) != 1 || len(sum.RankJobs[0].Cands) != ai.MaxRankCandidates {
			t.Errorf("16 kandidat: rank jobs = %d", len(sum.RankJobs))
		}
	})

	t.Run("baris gagal", func(t *testing.T) {
		for _, msg := range []string{"batas waktu habis", "batas waktu habis."} {
			row := rankRow(t, h, []store.Clip{b})
			row.Result, row.Error = "", msg
			sum := Build(withRanks([]store.Clip{h, b}, nil, ranksOf(row)))
			s := slotOf(t, sum, h.ID)
			if s.State != StateFailed || s.Note != "Pengurutan AI gagal: batas waktu habis. Tekan Render untuk mencoba lagi." || len(s.Items) != 0 || s.Items == nil {
				t.Errorf("slot = %+v", s)
			}
			if len(sum.RankJobs) != 0 {
				t.Errorf("baris gagal tidak boleh dijadikan job: %+v", sum.RankJobs)
			}
		}
	})

	t.Run("kunci usang atau JSON rusak", func(t *testing.T) {
		stale := rankRow(t, h, []store.Clip{b}, RankEntry{ClipID: b.ID, Nilai: NilaiKuat})
		stale.InputKey = "kunci-lama"
		broken := rankRow(t, h, []store.Clip{b})
		broken.Result = "{rusak"
		nullRow := rankRow(t, h, []store.Clip{b})
		nullRow.Result = "null"
		for name, row := range map[string]store.SlotRank{"kunci lama": stale, "JSON rusak": broken, "null": nullRow} {
			sum := Build(withRanks([]store.Clip{h, b}, nil, ranksOf(row)))
			s := slotOf(t, sum, h.ID)
			if s.State != StatePending || s.Note != "Menunggu diurutkan AI." {
				t.Errorf("%s: slot = %+v", name, s)
			}
			if len(sum.RankJobs) != 1 || sum.RankJobs[0].Key != rankKeyOf(h, b) {
				t.Errorf("%s: rank jobs = %+v", name, sum.RankJobs)
			}
		}
		// Teks kandidat berubah: kunci berubah.
		edited := clip(b.ID, b.Segment, b.Position, "Pertama, toner Fresh Mint bikin segar.")
		sum := Build(withRanks([]store.Clip{h, edited}, nil, ranksOf(rankRow(t, h, []store.Clip{b}, RankEntry{ClipID: b.ID, Nilai: NilaiKuat}))))
		if len(sum.RankJobs) != 1 {
			t.Errorf("teks diedit: rank jobs = %+v", sum.RankJobs)
		}
	})

	t.Run("entri tersimpan untuk klip yang bukan kandidat dibuang", func(t *testing.T) {
		row := rankRow(t, h, []store.Clip{b},
			RankEntry{ClipID: 99, Nilai: NilaiKuat},
			RankEntry{ClipID: b.ID, Nilai: NilaiLemah},
			RankEntry{ClipID: b.ID, Nilai: NilaiKuat},
		)
		s := slotOf(t, Build(withRanks([]store.Clip{h, b}, nil, ranksOf(row))), h.ID)
		if s.State != StateRanked || len(s.Items) != 1 || s.Items[0].ClipID != b.ID || s.Items[0].Nilai != NilaiLemah {
			t.Errorf("slot = %+v", s)
		}
	})

	t.Run("teks panjang: rank job membawa potongan", func(t *testing.T) {
		lh := clip(h.ID, h.Segment, h.Position, longWords(2000))
		lb := clip(b.ID, b.Segment, b.Position, longWords(1500))
		sum := Build(withRanks([]store.Clip{lh, lb}, nil, nil))
		j := sum.RankJobs[0]
		if j.Before != RankBefore(fullText(lh)) || j.Cands[0].Text != RankOpening(fullText(lb)) {
			t.Error("rank job harus memakai RankBefore/RankOpening dari teks utuh")
		}
		if utf8.RuneCountInString(j.Before) > rankBeforeRunes || utf8.RuneCountInString(j.Cands[0].Text) > rankOpeningRunes {
			t.Error("potongan melebihi batas")
		}
		if utf8.RuneCountInString(j.Before) == utf8.RuneCountInString(fullText(lh)) || utf8.RuneCountInString(j.Cands[0].Text) == utf8.RuneCountInString(fullText(lb)) {
			t.Error("uji tidak valid: teks harus dipotong")
		}
		if j.Key != rankKeyOf(lh, lb) {
			t.Error("kunci harus dari teks utuh")
		}
	})
}

func TestBuildSlotOrder(t *testing.T) {
	h, b, c := fixture()
	h2 := clip(7, store.SegmentHook, 2, "Hook kedua tentang serum.")
	sum := Build(withRanks([]store.Clip{h, h2, b, c}, nil, nil))
	var got []int64
	for _, s := range sum.Slots {
		got = append(got, s.ClipID)
	}
	if want := []int64{1, 7, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("urutan slot = %v, ingin %v", got, want)
	}
	got = nil
	for _, j := range sum.RankJobs {
		got = append(got, j.From)
	}
	if want := []int64{1, 7, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("urutan rank job = %v, ingin %v", got, want)
	}
}

func TestBuildOrder(t *testing.T) {
	h, b, _ := fixture()
	b2 := clip(4, store.SegmentBody, 2, "Kedua, teksturnya ringan dan cepat meresap.")
	clips := []store.Clip{h, b, b2}
	// 1-2-0 good, 1-4-0 good dengan kecocokan lebih tinggi.
	saved := savedOf(scored(h, b, ai.PairSambung, "[]"), scored(h, b2, ai.PairSambung, "[]"))
	ranks := ranksOf(rankRow(t, h, []store.Clip{b, b2},
		RankEntry{ClipID: b2.ID, Nilai: NilaiKuat},
		RankEntry{ClipID: b.ID, Nilai: NilaiCukup},
	))
	sum := Build(withRanks(clips, saved, ranks))
	if len(sum.Order) != 2 || sum.Order[0].Key != "1-4-0" || sum.Order[1].Key != "1-2-0" {
		t.Errorf("Order = %+v, ingin 1-4-0 dulu", sum.Order)
	}
	if sum.Order[0].Index != 1 || sum.Order[1].Index != 0 {
		t.Errorf("Index harus posisi Generate: %+v", sum.Order)
	}
	// Jobs tetap urut Generate walau Order berbeda.
	sum = Build(withRanks(clips, nil, ranks))
	if len(sum.Jobs) != 2 || sum.Jobs[0].To != b.ID || sum.Jobs[1].To != b2.ID {
		t.Errorf("jobs = %+v, ingin urut combo.Generate", sum.Jobs)
	}
}

func TestSortCombos(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }
	refs := []ComboRef{
		{Key: "a", Index: 0},  // bad
		{Key: "b", Index: 1},  // good, kecocokan 0.5, skor 80
		{Key: "c", Index: 2},  // good, kecocokan null, skor 100
		{Key: "d", Index: 3},  // good, kecocokan 0.5, skor 90
		{Key: "e", Index: 4},  // tanpa OutputAI
		{Key: "f", Index: 5},  // unsure
		{Key: "g", Index: 6},  // pending
		{Key: "h", Index: 7},  // unscored
		{Key: "i", Index: 8},  // failed
		{Key: "j", Index: 9},  // good, kecocokan 1, skor null (tidak mungkin, tetap terurut)
		{Key: "k", Index: 10}, // good, sama dengan d -> Index
	}
	combos := map[string]OutputAI{
		"a": {State: StateBad, Score: i(10)},
		"b": {State: StateGood, Score: i(80), Kecocokan: f(0.5)},
		"c": {State: StateGood, Score: i(100)},
		"d": {State: StateGood, Score: i(90), Kecocokan: f(0.5)},
		"f": {State: StateUnsure, Score: i(60), Kecocokan: f(1)},
		"g": {State: StatePending},
		"h": {State: StateUnscored},
		"i": {State: StateFailed},
		"j": {State: StateGood, Kecocokan: f(1)},
		"k": {State: StateGood, Score: i(90), Kecocokan: f(0.5)},
	}
	got := SortCombos(refs, combos)
	var keys []string
	for _, r := range got {
		keys = append(keys, r.Key)
	}
	want := []string{"j", "d", "k", "b", "c", "f", "g", "h", "i", "a", "e"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("SortCombos = %v, ingin %v", keys, want)
	}
	if refs[0].Key != "a" {
		t.Error("SortCombos tidak boleh mengubah masukan")
	}
	// Skor null terakhir di antara kecocokan yang sama.
	got = SortCombos([]ComboRef{{Key: "x", Index: 0}, {Key: "y", Index: 1}}, map[string]OutputAI{
		"x": {State: StateGood},
		"y": {State: StateGood, Score: i(50)},
	})
	if got[0].Key != "y" {
		t.Errorf("skor null harus terakhir: %+v", got)
	}
	if out := SortCombos(nil, nil); out == nil || len(out) != 0 {
		t.Errorf("SortCombos(nil) = %#v, ingin slice kosong", out)
	}
}
