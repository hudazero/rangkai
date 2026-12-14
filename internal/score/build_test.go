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

const testVersion = "pasangan-v1|llm-test"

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

func TestBuildStates(t *testing.T) {
	h, b, _ := fixture()
	o := output(10, h.ID, b.ID, 0)

	t.Run("sisi klip", func(t *testing.T) {
		cases := []struct {
			name  string
			mod   func(c *store.Clip)
			state string
			note  string
		}{
			{"klip diproses", func(c *store.Clip) { c.Status = store.ClipProcessing }, StatePending, "Menunggu klip B1 selesai diproses."},
			{"klip antre", func(c *store.Clip) { c.Status = store.ClipQueued }, StatePending, "Menunggu klip B1 selesai diproses."},
			{"klip gagal", func(c *store.Clip) { c.Status = store.ClipFailed }, StateUnscored, "Klip B1 gagal diproses."},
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
			sum := Build(testVersion, []store.Clip{h, bb}, []store.Output{o}, savedOf(scored(h, b, ai.PairSambung, "[]")))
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
			oa := sum.Outputs[o.ID]
			if oa.State != tc.state || oa.Score != nil || !reflect.DeepEqual(oa.Pairs, []string{"1-2"}) {
				t.Errorf("%s: output = %+v", tc.name, oa)
			}
		}
	})

	t.Run("unscored mengalahkan pending; catatan dari sisi pertama", func(t *testing.T) {
		hh, bb := h, b
		hh.Status = store.ClipProcessing
		bb.TranscriptStatus = store.TranscriptSkipped
		pv := Build(testVersion, []store.Clip{hh, bb}, []store.Output{o}, nil).Pairs["1-2"]
		if pv.State != StateUnscored || pv.Note != "Klip B1 tidak punya suara." {
			t.Errorf("pasangan = %+v", pv)
		}
		hh, bb = h, b
		hh.TranscriptStatus = store.TranscriptFailed
		bb.TranscriptStatus = store.TranscriptNone
		pv = Build(testVersion, []store.Clip{hh, bb}, []store.Output{o}, nil).Pairs["1-2"]
		if pv.State != StateUnscored || pv.Note != "Transkrip H1 gagal. Ulangi transkripnya agar bisa dinilai." {
			t.Errorf("pasangan = %+v", pv)
		}
		hh, bb = h, b
		hh.TranscriptStatus = store.TranscriptQueued
		bb.Status = store.ClipProcessing
		pv = Build(testVersion, []store.Clip{hh, bb}, []store.Output{o}, nil).Pairs["1-2"]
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
		sum := Build(testVersion, clips, []store.Output{o}, saved)
		pv := sum.Pairs["1-2"]
		if pv.State != StatePending || pv.Note != "Menunggu dinilai AI." || pv.Score != nil {
			t.Errorf("%s: pasangan = %+v", name, pv)
		}
		if !reflect.DeepEqual(sum.Jobs, []Job{job}) {
			t.Errorf("%s: jobs = %+v, ingin %+v", name, sum.Jobs, job)
		}
		if st := sum.Outputs[o.ID].State; st != StatePending {
			t.Errorf("%s: output = %s, ingin pending", name, st)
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
		sum := Build(testVersion, []store.Clip{h, minor}, []store.Output{o}, savedOf(scored(h, b, ai.PairSambung, "[]")))
		if pv := sum.Pairs["1-2"]; pv.State != StateGood || len(sum.Jobs) != 0 {
			t.Errorf("pasangan = %+v, jobs = %+v", pv, sum.Jobs)
		}
	})

	t.Run("teks panjang: kunci dari teks utuh, AI menerima potongan", func(t *testing.T) {
		long := longWords(2300)
		lb := clip(b.ID, b.Segment, b.Position, long)

		// Belum dinilai: job membawa potongan, kuncinya dari teks utuh.
		sum := Build(testVersion, []store.Clip{h, lb}, []store.Output{o}, nil)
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
		sum = Build(testVersion, []store.Clip{h, eb}, []store.Output{o}, savedOf(scored(h, lb, ai.PairSambung, "[]")))
		if pv := sum.Pairs["1-2"]; pv.State != StateGood || len(sum.Jobs) != 0 {
			t.Errorf("koma di teks panjang memicu penilaian ulang: pasangan = %+v, jobs = %d", pv, len(sum.Jobs))
		}

		// Kata yang berubah di bagian yang tidak dikirim ke AI tetap
		// memicu penilaian ulang.
		middle := clip(b.ID, b.Segment, b.Position, strings.Replace(long, "kata150 ", "lain150 ", 1))
		if Text(middle) != Text(lb) {
			t.Fatal("uji tidak valid: kata150 harus berada di bagian tengah yang dibuang")
		}
		sum = Build(testVersion, []store.Clip{h, middle}, []store.Output{o}, savedOf(scored(h, lb, ai.PairSambung, "[]")))
		if len(sum.Jobs) != 1 {
			t.Errorf("isi tengah berubah harus dinilai ulang: jobs = %d", len(sum.Jobs))
		}
	})

	t.Run("baris gagal dengan kunci cocok", func(t *testing.T) {
		for _, msg := range []string{"batas waktu habis", "batas waktu habis."} {
			sum := Build(testVersion, []store.Clip{h, b}, []store.Output{o}, savedOf(failedRow(h, b, ai.PairSambung, msg)))
			pv := sum.Pairs["1-2"]
			want := "Penilaian AI gagal: batas waktu habis. Tekan Render untuk mencoba lagi."
			if pv.State != StateFailed || pv.Note != want || pv.Score != nil {
				t.Errorf("pasangan = %+v", pv)
			}
			if len(sum.Jobs) != 0 {
				t.Errorf("baris gagal tidak boleh dijadikan job: %+v", sum.Jobs)
			}
			if oa := sum.Outputs[o.ID]; oa.State != StateFailed || oa.Score != nil {
				t.Errorf("output = %+v", oa)
			}
		}
	})

	t.Run("sudah dinilai", func(t *testing.T) {
		issues := `[{"code":"rujukan_hilang","quote_b":"Pertama, serum Glow C"},{"code":"kode_lama","quote_a":"x"}]`
		sum := Build(testVersion, []store.Clip{h, b}, []store.Output{o}, savedOf(scored(h, b, ai.PairSambung, issues)))
		pv := sum.Pairs["1-2"]
		if pv.State != StateUnsure || pv.Score == nil || *pv.Score != 55 || pv.Note != "" {
			t.Fatalf("pasangan = %+v", pv)
		}
		if want := []string{"Merujuk hal yang belum disebut: “Pertama, serum Glow C”"}; !reflect.DeepEqual(pv.Reasons, want) {
			t.Errorf("reasons = %q, ingin %q", pv.Reasons, want)
		}
		oa := sum.Outputs[o.ID]
		if oa.State != StateUnsure || oa.Score == nil || *oa.Score != 55 {
			t.Errorf("output = %+v", oa)
		}
		if len(sum.Jobs) != 0 {
			t.Errorf("jobs = %+v", sum.Jobs)
		}
	})
}

func TestBuildOutputPriority(t *testing.T) {
	h, b, c := fixture()
	o := output(10, h.ID, b.ID, c.ID)
	clips := []store.Clip{h, b, c}
	stale := func(p store.PairScore) store.PairScore { p.InputKey = "kunci-lama"; return p }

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
		{"unscored mengalahkan failed", []store.Clip{h, b, func() store.Clip {
			cc := c
			cc.TranscriptStatus = store.TranscriptSkipped
			return cc
		}()}, savedOf(
			failedRow(h, b, ai.PairSambung, "jawaban AI tidak sesuai format"),
		), StateUnscored, -1, 0},
		{"unscored mengalahkan label yang belum bad", []store.Clip{h, b, func() store.Clip {
			cc := c
			cc.TranscriptStatus = store.TranscriptSkipped
			return cc
		}()}, savedOf(
			scored(h, b, ai.PairSambung, `[{"code":"rujukan_hilang","quote_b":"a b"}]`),
		), StateUnscored, -1, 0},
	}
	for _, tc := range cases {
		sum := Build(testVersion, tc.clips, []store.Output{o}, tc.saved)
		oa, ok := sum.Outputs[o.ID]
		if !ok {
			t.Fatalf("%s: output tidak ada", tc.name)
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
	}
}

// TestBuildBrollBadFakta: body B-roll tanpa suara membuat sambungan H→B dan
// B→C tidak bisa dinilai, tetapi produk_beda yang terbukti di H…C tetap
// membuat output "bad" (build-1). Rincian tiap pasangan tetap tersedia.
func TestBuildBrollBadFakta(t *testing.T) {
	h := clip(1, store.SegmentHook, 1, "Kulit kusam? Ini tiga alasan kamu wajib coba serum Glow C.")
	c := clip(3, store.SegmentCTA, 1, "Langsung checkout toner Fresh Mint sekarang.")
	var bodies []store.Clip
	var outs []store.Output
	for i := range 3 {
		b := clip(int64(10+i), store.SegmentBody, i+1)
		b.HasAudio = false
		b.TranscriptStatus = store.TranscriptSkipped
		bodies = append(bodies, b)
		outs = append(outs, output(int64(100+i), h.ID, b.ID, c.ID))
	}
	clips := append([]store.Clip{h, c}, bodies...)

	// Sebelum H…C dinilai: semua output unscored, H…C tetap dikirim ke AI.
	sum := Build(testVersion, clips, outs, nil)
	if len(sum.Jobs) != 1 || sum.Jobs[0].Pair != (Pair{From: 1, To: 3, Kind: ai.PairFakta}) {
		t.Fatalf("jobs = %+v, ingin hanya fakta 1-3", sum.Jobs)
	}
	for _, o := range outs {
		if oa := sum.Outputs[o.ID]; oa.State != StateUnscored || oa.Score != nil {
			t.Errorf("output %d sebelum dinilai = %+v, ingin unscored", o.ID, oa)
		}
	}

	issues := `[{"code":"produk_beda","quote_a":"serum Glow C","quote_b":"toner Fresh Mint"}]`
	sum = Build(testVersion, clips, outs, savedOf(scored(h, c, ai.PairFakta, issues)))
	for i, o := range outs {
		oa := sum.Outputs[o.ID]
		if oa.State != StateBad || oa.Score == nil || *oa.Score != 0 {
			t.Errorf("output %d = %+v, ingin bad skor 0", o.ID, oa)
		}
		bid := strconv.FormatInt(bodies[i].ID, 10)
		if want := []string{"1-" + bid, bid + "-3", "1-3"}; !reflect.DeepEqual(oa.Pairs, want) {
			t.Errorf("output %d pairs = %v, ingin %v", o.ID, oa.Pairs, want)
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

func TestBuildDedupAndKindPrecedence(t *testing.T) {
	h, b, c := fixture()
	c2 := clip(5, store.SegmentCTA, 2, "Yuk checkout sekarang juga.")

	t.Run("pasangan bersama dinilai sekali", func(t *testing.T) {
		outs := []store.Output{output(10, h.ID, b.ID, c.ID), output(11, h.ID, b.ID, c2.ID)}
		sum := Build(testVersion, []store.Clip{h, b, c, c2}, outs, nil)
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
		if got := sum.Outputs[11].Pairs; !reflect.DeepEqual(got, []string{"1-2", "2-5", "1-5"}) {
			t.Errorf("pairs output 11 = %v", got)
		}
	})

	t.Run("sambung mengalahkan fakta", func(t *testing.T) {
		for _, outs := range [][]store.Output{
			{output(20, h.ID, b.ID, c.ID), output(21, h.ID, 0, c.ID)},
			{output(21, h.ID, 0, c.ID), output(20, h.ID, b.ID, c.ID)},
		} {
			sum := Build(testVersion, []store.Clip{h, b, c}, outs, nil)
			p := sum.Pairs["1-3"]
			if p.Kind != "sambung" || p.Label != "H1 → C1" {
				t.Errorf("pasangan 1-3 = %+v, ingin sambung", p)
			}
			n := 0
			for _, j := range sum.Jobs {
				if j.From == 1 && j.To == 3 {
					n++
					if j.Kind != ai.PairSambung || j.Key != Key(testVersion, ai.PairSambung, Text(h), Text(c)) {
						t.Errorf("job 1-3 = %+v, ingin sambung", j)
					}
				}
			}
			if n != 1 {
				t.Errorf("job 1-3 muncul %d kali, ingin 1", n)
			}
			if got := sum.Outputs[20].Pairs; !reflect.DeepEqual(got, []string{"1-2", "2-3", "1-3"}) {
				t.Errorf("pairs output 20 = %v", got)
			}
			if got := sum.Outputs[21].Pairs; !reflect.DeepEqual(got, []string{"1-3"}) {
				t.Errorf("pairs output 21 = %v", got)
			}
		}
	})

	t.Run("hasil bersama dipakai semua output", func(t *testing.T) {
		outs := []store.Output{output(10, h.ID, b.ID, 0), output(11, h.ID, b.ID, 0)}
		sum := Build(testVersion, []store.Clip{h, b}, outs, savedOf(scored(h, b, ai.PairSambung, "[]")))
		for _, id := range []int64{10, 11} {
			if oa := sum.Outputs[id]; oa.State != StateGood || oa.Score == nil || *oa.Score != 100 {
				t.Errorf("output %d = %+v", id, oa)
			}
		}
	})
}

func TestBuildSkipsOutputWithMissingClip(t *testing.T) {
	h, b, c := fixture()
	outs := []store.Output{output(10, h.ID, 99, c.ID), output(11, h.ID, b.ID, 0)}
	sum := Build(testVersion, []store.Clip{h, b, c}, outs, nil)
	if _, ok := sum.Outputs[10]; ok {
		t.Error("output dengan klip yang hilang harus dilewati")
	}
	if _, ok := sum.Outputs[11]; !ok {
		t.Error("output lain tetap dinilai")
	}
	for id := range sum.Pairs {
		if id != "1-2" {
			t.Errorf("pasangan %s dari output yang dilewati tidak boleh muncul", id)
		}
	}
	if len(sum.Jobs) != 1 {
		t.Errorf("jobs = %+v, ingin 1", sum.Jobs)
	}
}

func TestBuildEdgeCases(t *testing.T) {
	sum := Build(testVersion, nil, nil, nil)
	if sum.Pairs == nil || sum.Outputs == nil || len(sum.Jobs) != 0 {
		t.Fatalf("hasil kosong = %+v", sum)
	}
	if js, _ := json.Marshal(sum.Pairs); string(js) != "{}" {
		t.Errorf("JSON ai_pairs kosong = %s, ingin {}", js)
	}

	h, _, _ := fixture()
	sum = Build(testVersion, []store.Clip{h}, []store.Output{output(10, h.ID, 0, 0)}, nil)
	oa := sum.Outputs[10]
	if oa.State != StateUnscored || oa.Score != nil || oa.Pairs == nil || len(oa.Pairs) != 0 {
		t.Errorf("output satu klip = %+v", oa)
	}
	if js, _ := json.Marshal(oa); string(js) != `{"state":"unscored","score":null,"pairs":[]}` {
		t.Errorf("JSON output = %s", js)
	}
}

func TestViewJSON(t *testing.T) {
	h, b, _ := fixture()
	o := output(10, h.ID, b.ID, 0)

	pending := Build(testVersion, []store.Clip{h, b}, []store.Output{o}, nil)
	js, _ := json.Marshal(pending.Pairs["1-2"])
	if want := `{"label":"H1 → B1","kind":"sambung","state":"pending","score":null,"reasons":[],"note":"Menunggu dinilai AI."}`; string(js) != want {
		t.Errorf("JSON pending =\n %s\ningin\n %s", js, want)
	}

	good := Build(testVersion, []store.Clip{h, b}, []store.Output{o}, savedOf(scored(h, b, ai.PairSambung, "[]")))
	js, _ = json.Marshal(good.Pairs["1-2"])
	if want := `{"label":"H1 → B1","kind":"sambung","state":"good","score":100,"reasons":[],"note":""}`; string(js) != want {
		t.Errorf("JSON good =\n %s\ningin\n %s", js, want)
	}
	js, _ = json.Marshal(good.Outputs[10])
	if want := `{"state":"good","score":100,"pairs":["1-2"]}`; string(js) != want {
		t.Errorf("JSON output = %s, ingin %s", js, want)
	}

	// Issue yang disimpan worker: kutipan kosong tidak ikut ditulis.
	js, _ = json.Marshal([]Issue{{Code: "rujukan_hilang", QuoteB: "nah yang tadi"}})
	if want := `[{"code":"rujukan_hilang","quote_b":"nah yang tadi"}]`; string(js) != want {
		t.Errorf("JSON issue = %s, ingin %s", js, want)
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
