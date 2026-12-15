package score

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

func ptr(v int64) *int64 { return &v }

// clip membuat klip siap dengan transkrip selesai berisi segmen text.
func clip(id int64, seg store.Segment, pos int, text ...string) store.Clip {
	c := store.Clip{
		ID:               id,
		Segment:          seg,
		Position:         pos,
		Label:            seg.Letter() + strconv.Itoa(pos),
		Status:           store.ClipReady,
		HasAudio:         true,
		TranscriptStatus: store.TranscriptDone,
	}
	for i, t := range text {
		c.TranscriptSegments = append(c.TranscriptSegments,
			subtitle.Segment{Start: float64(i), End: float64(i + 1), Text: t})
	}
	return c
}

// output membuat output dari ID klip hook, body, dan cta; 0 berarti segmen
// itu tidak dipakai.
func output(id, hook, body, cta int64) store.Output {
	o := store.Output{ID: id, ProjectID: 1, Status: store.OutputDone, Pick: store.PickNone}
	if hook != 0 {
		o.HookClipID = ptr(hook)
	}
	if body != 0 {
		o.BodyClipID = ptr(body)
	}
	if cta != 0 {
		o.CTAClipID = ptr(cta)
	}
	return o
}

func TestPairs(t *testing.T) {
	cases := []struct {
		name string
		o    store.Output
		want []Pair
	}{
		{"H-B-C", output(1, 10, 20, 30), []Pair{
			{From: 10, To: 20, Kind: ai.PairSambung},
			{From: 20, To: 30, Kind: ai.PairSambung},
			{From: 10, To: 30, Kind: ai.PairFakta},
		}},
		{"H-C", output(2, 10, 0, 30), []Pair{{From: 10, To: 30, Kind: ai.PairSambung}}},
		{"B-C", output(3, 0, 20, 30), []Pair{{From: 20, To: 30, Kind: ai.PairSambung}}},
		{"H-B", output(4, 10, 20, 0), []Pair{{From: 10, To: 20, Kind: ai.PairSambung}}},
		{"satu klip", output(5, 10, 0, 0), nil},
	}
	for _, tc := range cases {
		if got := Pairs(tc.o); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Pairs = %+v, ingin %+v", tc.name, got, tc.want)
		}
	}
	if id := (Pair{From: 3, To: 15, Kind: ai.PairFakta}).ID(); id != "3-15" {
		t.Errorf("ID = %q, ingin 3-15", id)
	}
}

func TestTextTruncate(t *testing.T) {
	// Rune multibyte memastikan pemotongan dihitung per rune, bukan byte.
	r := make([]rune, 3000)
	for i := range r {
		r[i] = 'α' + rune(i%20)
	}
	long := string(r)
	want := string(r[:1000]) + " … " + string(r[2000:])
	got := Text(clip(1, store.SegmentHook, 1, long))
	if got != want {
		t.Fatal("Text 3000 rune tidak menjadi 1000 awal + \" … \" + 1000 akhir")
	}
	if n := utf8.RuneCountInString(got); n != 2003 {
		t.Fatalf("panjang hasil potong = %d rune, ingin 2003", n)
	}

	// Segmen digabung dengan spasi sebelum dipotong.
	first, second := string(r[:1500]), string(r[1500:])
	joined := []rune(first + " " + second)
	want = string(joined[:1000]) + " … " + string(joined[len(joined)-1000:])
	if got := Text(clip(1, store.SegmentHook, 1, first, second)); got != want {
		t.Fatal("dua segmen panjang tidak digabung dengan spasi sebelum dipotong")
	}
	exact := string(r[:2000])
	if got := Text(clip(1, store.SegmentHook, 1, exact)); got != exact {
		t.Fatal("teks tepat 2000 rune tidak boleh dipotong")
	}

	if got := Text(clip(1, store.SegmentHook, 1, "  Halo   semua, ", "", "\tapa kabar?\n")); got != "Halo semua, apa kabar?" {
		t.Fatalf("spasi tidak dirapikan: %q", got)
	}
	if got := Text(clip(1, store.SegmentHook, 1)); got != "" {
		t.Fatalf("tanpa segmen = %q, ingin kosong", got)
	}
	if got := Text(clip(1, store.SegmentHook, 1, "", "  ", "\n")); got != "" {
		t.Fatalf("segmen kosong = %q, ingin kosong", got)
	}
}

// longWords membuat teks "kataN" berurutan yang panjangnya lebih dari n rune.
func longWords(n int) string {
	var b strings.Builder
	for i := 0; b.Len() <= n; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("kata" + strconv.Itoa(i))
	}
	return b.String()
}

func TestTextCutsAtWordBoundary(t *testing.T) {
	full := longWords(2300)
	got := Text(clip(1, store.SegmentHook, 1, full))
	head, tail, ok := strings.Cut(got, " … ")
	if !ok {
		t.Fatalf("hasil potong tanpa \" … \": %q", got)
	}
	if n := utf8.RuneCountInString(head); n > textEdgeRunes || n < textEdgeRunes-cutSearchRunes {
		t.Errorf("panjang awal = %d rune, ingin %d…%d", n, textEdgeRunes-cutSearchRunes, textEdgeRunes)
	}
	if n := utf8.RuneCountInString(tail); n > textEdgeRunes || n < textEdgeRunes-cutSearchRunes {
		t.Errorf("panjang akhir = %d rune, ingin %d…%d", n, textEdgeRunes-cutSearchRunes, textEdgeRunes)
	}
	// Awal berhenti tepat sebelum spasi dan akhir mulai tepat sesudah spasi,
	// jadi setiap kata di potongan adalah kata utuh dari teks asli.
	if !strings.HasPrefix(full, head+" ") {
		t.Errorf("awal potongan berhenti di tengah kata: …%q", head[len(head)-12:])
	}
	if !strings.HasSuffix(full, " "+tail) {
		t.Errorf("akhir potongan mulai di tengah kata: %q…", tail[:12])
	}
	words := map[string]bool{}
	for _, w := range strings.Fields(full) {
		words[w] = true
	}
	for _, w := range strings.Fields(head + " " + tail) {
		if !words[w] {
			t.Errorf("potongan memuat pecahan kata %q", w)
		}
	}
	if n := utf8.RuneCountInString(got); n > 2*textEdgeRunes+3 {
		t.Errorf("panjang hasil = %d rune, melebihi batas %d", n, 2*textEdgeRunes+3)
	}

	// Spasi tepat di rune ke-1000: awalnya tetap 1000 rune penuh.
	r := []rune(strings.Repeat("ab", 500) + " " + strings.Repeat("c", 1199) + " " + strings.Repeat("d", 999))
	got = Text(clip(1, store.SegmentHook, 1, string(r)))
	if want := string(r[:1000]) + " … " + string(r[len(r)-999:]); got != want {
		t.Errorf("potong di spasi yang tepat di batas salah:\n dapat …%q\n ingin …%q", got[990:1020], want[990:1020])
	}
}

func TestNorm(t *testing.T) {
	cases := map[string]string{
		"Serum, GLOW-C!!  10%":         "serum glow c 10",
		"  ...  ":                      "",
		"":                             "",
		"Nah—yang \"tadi\" aku bilang": "nah yang tadi aku bilang",
		"Ça va? ÉCLAT":                 "ça va éclat",
		"cafe\u0301 enak":              "cafe\u0301 enak", // tanda gabungan tetap menempel di hurufnya
		"‹b›tebal‹/b›":                 "b tebal b",
		"don't\tstop\nnow":             "don t stop now",
		// Peralihan huruf↔angka adalah batas kata.
		"Rp99.000":      "rp 99 000",
		"Rp 99.000":     "rp 99 000",
		"Rp.99.000":     "rp 99 000",
		"99.000":        "99 000",
		"2hari":         "2 hari",
		"diskon 20%!":   "diskon 20",
		"H2O":           "h 2 o",
		"x1́y":          "x 1́ y",        // tanda gabungan ikut angka di depannya
		"नमस्ते दुनिया": "नमस्ते दुनिया", // Devanagari: tanda vokal tidak memecah kata
		// Tanda gabungan yang berdiri sendiri dibuang.
		"Diskon ❤️ hari ini": "diskon hari ini",
		"́awal":              "awal",
		"a ́b":               "a b",
		"♪⃝":                 "",
	}
	for in, want := range cases {
		if got := norm(in); got != want {
			t.Errorf("norm(%q) = %q, ingin %q", in, got, want)
		}
	}
}

// TestNormMap memastikan setiap rune hasil norm dipetakan ke rune sumber
// yang benar.
func TestNormMap(t *testing.T) {
	for _, in := range []string{
		"Harganya CUMA Rp99.000, ❤️ café!",
		"ȺȾ besar → ⱥⱦ kecil", // huruf kecilnya lebih panjang dalam byte
		"नमस्ते 42x",
		"",
		"\xffrusak\xfe utf8",
	} {
		var m normMap
		out := normalize(in, &m)
		if out != norm(in) {
			t.Errorf("normalize(%q) = %q, beda dengan norm %q", in, out, norm(in))
		}
		if len(m.start) != len(out) || len(m.end) != len(out) {
			t.Fatalf("%q: panjang peta %d/%d, ingin %d", in, len(m.start), len(m.end), len(out))
		}
		for i, r := range out {
			if r == ' ' {
				continue
			}
			src, _ := utf8.DecodeRuneInString(in[m.start[i]:m.end[i]])
			if unicode.ToLower(src) != r || utf8.RuneLen(src) != m.end[i]-m.start[i] {
				t.Errorf("%q: byte %d (%q) dipetakan ke %q", in, i, r, in[m.start[i]:m.end[i]])
			}
		}
	}
}

func TestKeyNormalization(t *testing.T) {
	const v = "pasangan-v1|llm-test"
	base := Key(v, ai.PairSambung, "Halo, semua!", "Beli SEKARANG.")
	if len(base) != 64 {
		t.Fatalf("panjang kunci = %d, ingin 64 (hex sha256)", len(base))
	}
	same := []string{
		Key(v, ai.PairSambung, "halo semua", "beli sekarang"),
		Key(v, ai.PairSambung, "  HALO   semua ", "beli, sekarang!!!"),
	}
	for i, k := range same {
		if k != base {
			t.Errorf("kasus sama #%d: beda kapital/tanda baca/spasi harus menghasilkan kunci sama", i)
		}
	}
	diff := map[string]string{
		"kata berbeda":    Key(v, ai.PairSambung, "Halo, semua!", "Beli besok."),
		"jenis berbeda":   Key(v, ai.PairFakta, "Halo, semua!", "Beli SEKARANG."),
		"versi berbeda":   Key("pasangan-v2|llm-test", ai.PairSambung, "Halo, semua!", "Beli SEKARANG."),
		"model berbeda":   Key("pasangan-v1|llm-lain", ai.PairSambung, "Halo, semua!", "Beli SEKARANG."),
		"A dan B ditukar": Key(v, ai.PairSambung, "Beli SEKARANG.", "Halo, semua!"),
		"batas A/B geser": Key(v, ai.PairSambung, "Halo", "semua Beli SEKARANG."),
	}
	for name, k := range diff {
		if k == base {
			t.Errorf("%s: kunci harus berbeda", name)
		}
	}

	// Spasi Rp/angka dan tanda gabungan yang berdiri sendiri tidak mengubah
	// kunci, sama seperti pencocokan kutipan.
	price := Key(v, ai.PairFakta, "Harganya cuma Rp99.000", "Checkout ❤️ sekarang")
	for i, k := range []string{
		Key(v, ai.PairFakta, "harganya cuma Rp 99.000", "checkout sekarang"),
		Key(v, ai.PairFakta, "Harganya cuma Rp.99.000!", "Checkout 🔥 sekarang"),
	} {
		if k != price {
			t.Errorf("kasus harga #%d: kunci harus sama", i)
		}
	}
	if Key(v, ai.PairFakta, "Harganya cuma Rp99.000", "Checkout sekarang") == Key(v, ai.PairFakta, "Harganya cuma Rp9.9000", "Checkout sekarang") {
		t.Error("angka yang berbeda harus menghasilkan kunci berbeda")
	}
}

func TestCheck(t *testing.T) {
	a := "Kulit kusam? Ini tiga alasan kamu wajib coba serum Glow C."
	b := "Nah yang tadi aku bilang, toner Fresh Mint ini harganya cuma lima puluh ribu."
	iss := func(code, qa, qb string) ai.PairIssue { return ai.PairIssue{Code: code, QuoteA: qa, QuoteB: qb} }

	cases := []struct {
		name string
		kind ai.PairKind
		raw  []ai.PairIssue
		want []Issue
	}{
		{"valid dua kutipan", ai.PairSambung,
			[]ai.PairIssue{iss("produk_beda", "serum Glow C", "toner Fresh Mint")},
			[]Issue{{Code: "produk_beda", QuoteA: "serum Glow C", QuoteB: "toner Fresh Mint"}}},
		{"beda kapital dan tanda baca tetap terbukti; yang disimpan teks asli", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "", "nah, yang TADI aku bilang?!")},
			[]Issue{{Code: "rujukan_hilang", QuoteB: "Nah yang tadi aku bilang"}}},
		{"kutipan dua sisi dipetakan ke teks asli masing-masing", ai.PairSambung,
			[]ai.PairIssue{iss("produk_beda", "SERUM glow-c", "toner fresh mint!!")},
			[]Issue{{Code: "produk_beda", QuoteA: "serum Glow C", QuoteB: "toner Fresh Mint"}}},
		{"kutipan karangan dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "", "seperti yang sudah dijelaskan")},
			[]Issue{}},
		{"kutipan dari teks yang salah dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "", "serum Glow C")},
			[]Issue{}},
		{"potongan kata dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("janji_tak_terjawab", "ser", ""), iss("penutup_dini", "um Glow", "")},
			[]Issue{}},
		{"kode sambung pada fakta dibuang", ai.PairFakta,
			[]ai.PairIssue{iss("rujukan_hilang", "", "Nah yang tadi aku bilang"), iss("produk_beda", "serum Glow C", "toner Fresh Mint")},
			[]Issue{{Code: "produk_beda", QuoteA: "serum Glow C", QuoteB: "toner Fresh Mint"}}},
		{"kode tak dikenal dibuang, kode dirapikan", ai.PairSambung,
			[]ai.PairIssue{iss("kualitas_jelek", "Kulit kusam", ""), iss("  Rujukan_Hilang ", "", "Nah yang tadi aku bilang")},
			[]Issue{{Code: "rujukan_hilang", QuoteB: "Nah yang tadi aku bilang"}}},
		{"tanda jenis dari daftar kode di prompt dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("produk_beda [semua]", "serum Glow C", "toner Fresh Mint"), iss("Rujukan Hilang (sambung): merujuk", "", "Nah yang tadi aku bilang")},
			[]Issue{{Code: "produk_beda", QuoteA: "serum Glow C", QuoteB: "toner Fresh Mint"}, {Code: "rujukan_hilang", QuoteB: "Nah yang tadi aku bilang"}}},
		{"kode dengan tanda hubung atau backtick dirapikan", ai.PairSambung,
			[]ai.PairIssue{iss("`janji-tak-terjawab`", "tiga alasan", "")},
			[]Issue{{Code: "janji_tak_terjawab", QuoteA: "tiga alasan"}}},
		{"kode yang hanya mirip tetap dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("produk_beda_jauh", "serum Glow C", "toner Fresh Mint"), iss("[semua] produk_beda", "serum Glow C", "toner Fresh Mint")},
			[]Issue{}},
		{"produk_beda dengan kutipan identik dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("produk_beda", "serum Glow C", "Serum glow-c")},
			[]Issue{}},
		{"kutipan wajib kosong dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "Kulit kusam", ""), iss("pengulangan", "Kulit kusam", "  ")},
			[]Issue{}},
		{"kode ganda dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "", "Nah yang tadi"), iss("rujukan_hilang", "", "toner Fresh Mint")},
			[]Issue{{Code: "rujukan_hilang", QuoteB: "Nah yang tadi"}}},
		{"kode yang gagal verifikasi tidak menghabiskan jatahnya", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "", "karangan"), iss("rujukan_hilang", "", "toner Fresh Mint")},
			[]Issue{{Code: "rujukan_hilang", QuoteB: "toner Fresh Mint"}}},
		{"kutipan yang tidak diminta dikosongkan", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "serum Glow C", "Nah yang tadi aku bilang"), iss("janji_tak_terjawab", "tiga alasan", "apa saja")},
			[]Issue{{Code: "rujukan_hilang", QuoteB: "Nah yang tadi aku bilang"}, {Code: "janji_tak_terjawab", QuoteA: "tiga alasan"}}},
		{"spasi di kutipan dirapikan", ai.PairSambung,
			[]ai.PairIssue{iss("rujukan_hilang", "", "  toner   Fresh\nMint ")},
			[]Issue{{Code: "rujukan_hilang", QuoteB: "toner Fresh Mint"}}},
		{"kutipan satu rune dibuang", ai.PairSambung,
			[]ai.PairIssue{iss("janji_tak_terjawab", "C", "")},
			[]Issue{}},
		{"tanpa masalah", ai.PairSambung, nil, []Issue{}},
	}
	for _, tc := range cases {
		got := Check(tc.kind, tc.raw, a, b)
		if got == nil {
			t.Errorf("%s: hasil nil, ingin slice kosong", tc.name)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n dapat %+v\n ingin %+v", tc.name, got, tc.want)
		}
	}

	if js, _ := json.Marshal(Check(ai.PairSambung, nil, a, b)); string(js) != "[]" {
		t.Fatalf("JSON tanpa masalah = %s, ingin []", js)
	}

	// Kutipan lebih dari 300 rune (setelah normalisasi) dibuang walau ada di teks.
	longText := strings.Repeat("kata ", 80) // 80 × 5 rune
	longQuote := strings.TrimSpace(longText)
	if got := Check(ai.PairSambung, []ai.PairIssue{iss("penutup_dini", longQuote, "")}, longText, b); len(got) != 0 {
		t.Fatalf("kutipan > 300 rune harus dibuang: %+v", got)
	}

	// Hanya 20 item pertama yang diperiksa.
	var many []ai.PairIssue
	for range 20 {
		many = append(many, iss("tak_dikenal", "", ""))
	}
	many = append(many, iss("rujukan_hilang", "", "Nah yang tadi aku bilang"))
	if got := Check(ai.PairSambung, many, a, b); len(got) != 0 {
		t.Fatalf("item ke-21 tidak boleh diperiksa: %+v", got)
	}
}

// TestCheckNumbers: kutipan harga dan angka tidak gagal hanya karena spasi
// di antara Rp dan angkanya (score-1); yang disimpan tetap teks asli.
func TestCheckNumbers(t *testing.T) {
	a := "Harganya cuma Rp99.000 aja, diskon 20% buat 2hari."
	b := "Sekarang Rp 149.000 saja, diskon 30%, cuma 3 hari!"
	fakta := func(qa, qb string) []ai.PairIssue {
		return []ai.PairIssue{{Code: "fakta_bertentangan", QuoteA: qa, QuoteB: qb}}
	}
	cases := []struct {
		name   string
		qa, qb string
		want   []Issue
	}{
		{"angka saja", "99.000", "149.000",
			[]Issue{{Code: "fakta_bertentangan", QuoteA: "99.000", QuoteB: "149.000"}}},
		{"spasi Rp dirapikan AI", "Rp 99.000", "Rp149.000",
			[]Issue{{Code: "fakta_bertentangan", QuoteA: "Rp99.000", QuoteB: "Rp 149.000"}}},
		{"Rp bertitik", "Rp.99.000", "Rp.149.000",
			[]Issue{{Code: "fakta_bertentangan", QuoteA: "Rp99.000", QuoteB: "Rp 149.000"}}},
		{"persen ikut tampil", "diskon 20 %", "diskon 30%",
			[]Issue{{Code: "fakta_bertentangan", QuoteA: "diskon 20%", QuoteB: "diskon 30%"}}},
		{"angka menempel huruf", "2 hari", "3hari",
			[]Issue{{Code: "fakta_bertentangan", QuoteA: "2hari", QuoteB: "3 hari"}}},
		{"angka lain tetap dibuang", "Rp98.000", "149.000", []Issue{}},
		{"potongan angka tetap dibuang", "9.000", "149.000", []Issue{}},
	}
	for _, tc := range cases {
		if got := Check(ai.PairFakta, fakta(tc.qa, tc.qb), a, b); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n dapat %+v\n ingin %+v", tc.name, got, tc.want)
		}
	}
}

// TestCheckStandaloneMark: emoji dengan U+FE0F tidak menghalangi kutipan
// yang melompati emoji itu (score-4).
func TestCheckStandaloneMark(t *testing.T) {
	a := "Yuk checkout sekarang juga."
	for _, b := range []string{"Checkout sekarang ❤️ promo terbatas", "Checkout sekarang 🔥 promo terbatas"} {
		got := Check(ai.PairSambung, []ai.PairIssue{{Code: "pengulangan", QuoteA: "checkout sekarang", QuoteB: "Checkout sekarang promo terbatas"}}, a, b)
		want := []Issue{{Code: "pengulangan", QuoteA: "checkout sekarang", QuoteB: b}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("teks %q:\n dapat %+v\n ingin %+v", b, got, want)
		}
	}
}

// TestCheckRawQuoteLimit: kutipan mentah dari AI dipangkas sebelum diproses,
// dan yang disimpan selalu potongan teks asli (sec-3).
func TestCheckRawQuoteLimit(t *testing.T) {
	a := "Kulit kusam? Ini tiga alasan kamu wajib coba serum Glow C."
	b := "Nah yang tadi aku bilang, toner Fresh Mint ini harganya cuma lima puluh ribu."

	huge := "serum glow c " + strings.Repeat(",", 900_000)
	got := Check(ai.PairSambung, []ai.PairIssue{{Code: "produk_beda", QuoteA: huge, QuoteB: "toner Fresh Mint"}}, a, b)
	want := []Issue{{Code: "produk_beda", QuoteA: "serum Glow C", QuoteB: "toner Fresh Mint"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kutipan raksasa: dapat %d issue %.200q, ingin %+v", len(got), fmt.Sprint(got), want)
	}

	// Bagian yang benar terletak sesudah batas mentah: kutipan dibuang.
	late := strings.Repeat(",", maxRawQuoteRunes) + " serum glow c"
	if got := Check(ai.PairSambung, []ai.PairIssue{{Code: "produk_beda", QuoteA: late, QuoteB: "toner Fresh Mint"}}, a, b); len(got) != 0 {
		t.Fatalf("kutipan di luar batas mentah harus dibuang: %+v", got)
	}

	if q := cleanQuote(strings.Repeat("é", 1000)); utf8.RuneCountInString(q) != maxRawQuoteRunes {
		t.Errorf("cleanQuote 1000 rune = %d rune, ingin %d", utf8.RuneCountInString(q), maxRawQuoteRunes)
	}
	if q := cleanQuote("  toner \n Fresh  Mint "); q != "toner Fresh Mint" {
		t.Errorf("cleanQuote = %q", q)
	}
}

// TestCheckClipCut: kutipan tidak boleh melintasi penanda potong " … " yang
// disisipkan Text, karena kata di kedua sisinya tidak bersebelahan di
// transkrip asli dan elipsisnya bukan ucapan.
func TestCheckClipCut(t *testing.T) {
	txt := Text(clip(1, store.SegmentBody, 1, longWords(2300)))
	head, tail, ok := strings.Cut(txt, clipMarker)
	if !ok {
		t.Fatalf("teks panjang tidak dipotong: %.80q", txt)
	}
	hw, tw := strings.Fields(head), strings.Fields(tail)
	lastHead := hw[len(hw)-2] + " " + hw[len(hw)-1]
	firstTail := tw[0] + " " + tw[1]
	across := hw[len(hw)-1] + " " + tw[0]

	rujukan := func(q string) []Issue {
		return Check(ai.PairSambung, []ai.PairIssue{{Code: "rujukan_hilang", QuoteB: q}}, "x y", txt)
	}
	for _, q := range []string{lastHead, firstTail} {
		if got, want := rujukan(q), []Issue{{Code: "rujukan_hilang", QuoteB: q}}; !reflect.DeepEqual(got, want) {
			t.Errorf("kutipan %q di satu sisi potongan: dapat %+v, ingin %+v", q, got, want)
		}
	}
	for _, q := range []string{across, across + " … ", hw[len(hw)-1] + "… " + tw[0] + " " + tw[1]} {
		if got := rujukan(q); len(got) != 0 {
			t.Errorf("kutipan %q melintasi penanda potong harus dibuang: %+v", q, got)
		}
	}

	// Frasa yang sama juga muncul utuh di bagian akhir: kecocokan pertama
	// (yang melintasi penanda) dilewati, kecocokan berikutnya dipakai.
	pad := func(n int) string { return strings.TrimSpace(strings.Repeat("aa ", n)) }
	h2 := pad(300) + " promo hari"              // 899 + 11 = 910 rune
	t2 := "ini " + pad(300) + " Promo Hari Ini" // 4 + 899 + 15 = 918 rune
	cut := h2 + clipMarker + t2
	if got := clipCuts(cut); !reflect.DeepEqual(got, []int{len(h2)}) {
		t.Fatalf("clipCuts = %v, ingin [%d]", got, len(h2))
	}
	got := Check(ai.PairSambung, []ai.PairIssue{{Code: "rujukan_hilang", QuoteB: "promo hari ini"}}, "x y", cut)
	if want := []Issue{{Code: "rujukan_hilang", QuoteB: "Promo Hari Ini"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("frasa yang juga ada utuh: dapat %+v, ingin %+v", got, want)
	}

	// Elipsis yang memang diucapkan di teks pendek bukan penanda potong.
	short := "Tunggu … ini dia serumnya."
	if got := clipCuts(short); got != nil {
		t.Errorf("clipCuts teks pendek = %v, ingin nil", got)
	}
	got = Check(ai.PairSambung, []ai.PairIssue{{Code: "rujukan_hilang", QuoteB: "tunggu ini dia"}}, "x y", short)
	if want := []Issue{{Code: "rujukan_hilang", QuoteB: "Tunggu … ini dia"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("elipsis asli: dapat %+v, ingin %+v", got, want)
	}
}

// TestClipCutsMatchesText: setiap hasil Text yang dipotong dikenali tepat di
// penanda yang disisipkannya, termasuk teks tanpa spasi dan teks yang
// spasinya jatuh tepat di batas pencarian.
func TestClipCutsMatchesText(t *testing.T) {
	texts := []string{
		strings.Repeat("x", 2001),
		strings.Repeat("é", 5000),
		strings.Repeat("ab", 500) + " " + strings.Repeat("c", 1199) + " " + strings.Repeat("d", 999),
		strings.Repeat("y", 899) + " " + strings.Repeat("z", 1300) + " " + strings.Repeat("w", 899),
	}
	for n := 2001; n < 2400; n += 7 {
		texts = append(texts, longWords(n))
	}
	for _, full := range texts {
		got := clipText(full)
		p := strings.Index(got, clipMarker)
		if p < 0 {
			t.Fatalf("teks %d rune tidak dipotong", utf8.RuneCountInString(full))
		}
		if cuts := clipCuts(got); !reflect.DeepEqual(cuts, []int{p}) {
			t.Errorf("teks %d rune: clipCuts = %v, ingin [%d]", utf8.RuneCountInString(full), cuts, p)
		}
	}
	for _, s := range []string{"", "a … b", longWords(1500) + " … " + longWords(400)} {
		if cuts := clipCuts(s); cuts != nil {
			t.Errorf("clipCuts(%.40q) = %v, ingin nil", s, cuts)
		}
	}
}

func TestHaystackFind(t *testing.T) {
	h := newHaystack("Harga $5 saja (promo🔥) , “Kayak yang TADI aku bilang”… suhu 30°C, pakai serum→toner, mantap👍🏻 don´t")
	cases := []struct{ q, want string }{
		{"5 saja", "$5 saja"}, // simbol mata uang di depan ikut
		{"promo", "promo🔥"},   // emoji yang menempel ikut
		{"kayak yang tadi aku bilang", "Kayak yang TADI aku bilang"}, // kutip dan elipsis tidak ikut
		{"suhu 30", "suhu 30°"}, // simbol derajat (So) ikut
		{"toner", "toner"},      // panah (Sm) tidak ikut
		{"pakai serum", "pakai serum"},
		{"mantap", "mantap👍🏻"}, // emoji beserta pengubah warna kulitnya ikut
		{"don", "don"},         // aksen lepas (Sk) tidak ikut
	}
	for _, tc := range cases {
		if got, ok := h.find(tc.q); !ok || got != tc.want {
			t.Errorf("find(%q) = %q, %v; ingin %q", tc.q, got, ok, tc.want)
		}
	}
	for _, q := range []string{"ga", "", "!!", "saja promo x"} {
		if got, ok := h.find(q); ok {
			t.Errorf("find(%q) = %q, harus gagal", q, got)
		}
	}

	// Peta rusak: kutipan AI yang dipakai.
	broken := newHaystack("serum Glow C")
	broken.m = normMap{}
	if got, ok := broken.find("SERUM glow"); !ok || got != "SERUM glow" {
		t.Errorf("tanpa peta: find = %q, %v; ingin kutipan AI", got, ok)
	}
}

func TestGrade(t *testing.T) {
	cases := []struct {
		name  string
		codes []string
		score int
		state string
	}{
		{"tidak ada", nil, 100, StateGood},
		{"pengulangan", []string{"pengulangan"}, 75, StateUnsure},
		{"rujukan_hilang", []string{"rujukan_hilang"}, 55, StateUnsure},
		{"pembuka_ganda + pengulangan", []string{"pembuka_ganda", "pengulangan"}, 50, StateUnsure},
		{"rujukan_hilang + pengulangan", []string{"rujukan_hilang", "pengulangan"}, 30, StateBad},
		{"produk_beda", []string{"produk_beda"}, 0, StateBad},
		{"fakta_bertentangan", []string{"fakta_bertentangan"}, 0, StateBad},
		{"janji_tak_terjawab", []string{"janji_tak_terjawab"}, 65, StateUnsure},
		{"kode sama di dua pasangan dihitung dua kali", []string{"pengulangan", "pengulangan"}, 50, StateUnsure},
		{"skor tidak negatif", []string{"rujukan_hilang", "rujukan_hilang", "rujukan_hilang"}, 0, StateBad},
		{"kode tak dikenal diabaikan", []string{"kode_lama"}, 100, StateGood},
	}
	for _, tc := range cases {
		var issues []Issue
		for _, c := range tc.codes {
			issues = append(issues, Issue{Code: c})
		}
		score, state := Grade(issues)
		if score != tc.score || state != tc.state {
			t.Errorf("%s: Grade = (%d, %s), ingin (%d, %s)", tc.name, score, state, tc.score, tc.state)
		}
	}

	// Kode berat selalu "bad" walau bobotnya kecil.
	codes["uji_berat"] = codeDef{title: "Uji berat", weight: 1, heavy: true, needA: true}
	t.Cleanup(func() { delete(codes, "uji_berat") })
	if score, state := Grade([]Issue{{Code: "uji_berat"}}); score != 99 || state != StateBad {
		t.Fatalf("kode berat = (%d, %s), ingin (99, bad)", score, state)
	}
	for code, def := range codes {
		if !def.heavy {
			continue
		}
		if _, state := Grade([]Issue{{Code: code}}); state != StateBad {
			t.Errorf("kode berat %s menghasilkan %s, ingin bad", code, state)
		}
	}
}

func TestCodeTable(t *testing.T) {
	for code, def := range codes {
		if def.title == "" || def.weight <= 0 {
			t.Errorf("%s: judul dan bobot wajib diisi", code)
		}
		if !def.needA && !def.needB {
			t.Errorf("%s: minimal satu kutipan wajib", code)
		}
		if def.distinct && !(def.needA && def.needB) {
			t.Errorf("%s: distinct butuh kedua kutipan", code)
		}
		if def.heavy == def.sambungOnly {
			// Kode berat ([semua]) juga berlaku untuk fakta; kode lain hanya sambung.
			t.Errorf("%s: kode berat harus [semua] dan kode lain [sambung]", code)
		}
	}
}

func TestPromptListsAllCodes(t *testing.T) {
	prompt := ai.PairSystemPrompt
	for code, def := range codes {
		tag := "[semua]"
		if def.sambungOnly {
			tag = "[sambung]"
		}
		if line := "- " + code + " " + tag + ":"; !strings.Contains(prompt, line) {
			t.Errorf("prompt tidak memuat %q", line)
		}
	}
	// Arah sebaliknya: setiap kode di daftar prompt dikenal oleh Check.
	listed := 0
	for line := range strings.SplitSeq(prompt, "\n") {
		rest, ok := strings.CutPrefix(line, "- ")
		if !ok {
			continue
		}
		code, tagged, ok := strings.Cut(rest, " [")
		if !ok || !(strings.HasPrefix(tagged, "semua]:") || strings.HasPrefix(tagged, "sambung]:")) {
			continue
		}
		listed++
		if _, known := codes[code]; !known {
			t.Errorf("kode %q ada di prompt tetapi tidak di tabel codes", code)
		}
	}
	if listed != len(codes) {
		t.Errorf("prompt mendaftar %d kode, tabel codes berisi %d", listed, len(codes))
	}
}

func TestReason(t *testing.T) {
	cases := []struct {
		is   Issue
		want string
	}{
		{Issue{Code: "produk_beda", QuoteA: "serum Glow C", QuoteB: "toner Fresh Mint"},
			"Produk berbeda: “serum Glow C” vs “toner Fresh Mint”"},
		{Issue{Code: "rujukan_hilang", QuoteB: "nah yang tadi aku bilang"},
			"Merujuk hal yang belum disebut: “nah yang tadi aku bilang”"},
		{Issue{Code: "janji_tak_terjawab", QuoteA: "tiga alasan"},
			"Janji pembuka tidak dilanjutkan: “tiga alasan”"},
		{Issue{Code: "pengulangan", QuoteA: strings.Repeat("é", 70), QuoteB: "pendek"},
			"Kalimat diulang: “" + strings.Repeat("é", 60) + "…” vs “pendek”"},
		{Issue{Code: "pembuka_ganda", QuoteB: strings.Repeat("a", 59) + " bcd"},
			"Pembukaan dobel: “" + strings.Repeat("a", 59) + "…”"},
	}
	for _, tc := range cases {
		got, ok := reason(tc.is)
		if !ok || got != tc.want {
			t.Errorf("reason(%+v) = %q, %v; ingin %q", tc.is, got, ok, tc.want)
		}
	}
	if _, ok := reason(Issue{Code: "kode_lama", QuoteA: "x y"}); ok {
		t.Error("kode tak dikenal tidak boleh menghasilkan alasan")
	}
	if got := shortQuote(strings.Repeat("x", 60)); got != strings.Repeat("x", 60) {
		t.Errorf("kutipan tepat 60 rune tidak boleh dipotong: %q", got)
	}
}

type fakeJudge struct {
	calls int
	cache map[string]string
	arc   *ai.StoryArc
	story int
}

func (f *fakeJudge) Get(_ context.Context, key string) (string, bool) {
	raw, ok := f.cache[key]
	return raw, ok
}

func (f *fakeJudge) Put(_ context.Context, key, value string) { f.cache[key] = value }

func (f *fakeJudge) RankDrafts(_ context.Context, input string) ([]ai.DraftGrade, error) {
	f.calls++
	var stories []draftStory
	if err := json.Unmarshal([]byte(input), &stories); err != nil {
		return nil, err
	}
	grades := make([]ai.DraftGrade, len(stories))
	for i, s := range stories {
		grades[i] = ai.DraftGrade{Index: s.Index, Reason: "Pesan utuh.", Aspects: map[string]*int{}}
		for k := range DraftGoals[DefaultGoal] {
			n := 70
			if k == "cerita" && f.story != 0 {
				n = f.story
			}
			grades[i].Aspects[k] = &n
		}
		grades[i].Arc = f.arc
	}
	return grades, nil
}

func draft(id int64, clips ...store.Clip) store.Draft {
	d := store.Draft{ID: id, Revision: 1, Name: "Draf " + strconv.FormatInt(id, 10)}
	for _, c := range clips {
		d.Segments = append(d.Segments, store.DraftSegment{DraftCut: store.DraftCut{ClipID: c.ID, OutFrame: 90, Volume: 1}})
	}
	return d
}

func TestRankDraftsEvidence(t *testing.T) {
	spoken := []store.Clip{clip(1, store.SegmentHook, 1, "kulit kusam", "bikin minder"), clip(2, store.SegmentBody, 1, "serum ini", "bikin cerah")}
	silent := []store.Clip{clip(3, store.SegmentHook, 2), clip(4, store.SegmentBody, 2)}
	waiting := []store.Clip{clip(5, store.SegmentHook, 3), clip(6, store.SegmentBody, 3)}
	for i := range silent {
		silent[i].HasAudio, silent[i].TranscriptStatus = false, store.TranscriptSkipped
		silent[i].VisionVersion = ai.VisionVersion("v|uji")
		silent[i].VisionJSON = `{"produk":"botol serum","aksi":"menuang serum ke telapak tangan","awal":"tangan memegang botol","akhir":"serum di telapak tangan"}`
		waiting[i].TranscriptStatus = store.TranscriptQueued
	}
	clips := slices.Concat(spoken, silent, waiting)
	for i := range clips {
		clips[i].DurationSec = 3
	}
	drafts := []store.Draft{draft(1, waiting...), draft(2, spoken...), draft(3, silent...)}
	f := &fakeJudge{cache: map[string]string{}}
	judge := DraftJudge{Ranker: f, Cache: f, FPS: 30, Version: "v|uji"}
	if _, err := (DraftJudge{Cache: f, FPS: 30, Version: "v|uji"}).RankDrafts(t.Context(), drafts, clips); !errors.Is(err, ErrDraftUncached) {
		t.Fatalf("tanpa penilai dan cache = %v", err)
	}
	ranks, err := judge.RankDrafts(t.Context(), drafts, clips)
	if err != nil {
		t.Fatal(err)
	}
	if ranks[0].ID != 2 || ranks[0].Provisional || ranks[2].ID != 1 || !ranks[2].Provisional {
		t.Fatalf("urutan bukti = %+v", ranks)
	}
	if ranks[1].ID != 3 || ranks[1].Score == nil || ranks[1].Aspects["cerita"] != 70 {
		t.Fatalf("draf tanpa ucapan = %+v", ranks[1])
	}
	if _, err := judge.RankDrafts(t.Context(), drafts, clips); err != nil || f.calls != 1 {
		t.Fatalf("penilaian ulang = %d panggilan, %v", f.calls, err)
	}
}

func TestDraftArc(t *testing.T) {
	clips := []store.Clip{
		clip(1, store.SegmentHook, 1, "mau kulit cerah tujuh hari", "harganya lima puluh ribu"),
		clip(2, store.SegmentBody, 1, "serum ini ringan dipakai", "harganya seratus ribu"),
		clip(3, store.SegmentCTA, 1, "klik keranjang kuning sekarang", "ambil panci anti lengket"),
		clip(4, store.SegmentHook, 2), clip(5, store.SegmentBody, 2),
		clip(6, store.SegmentBody, 3),
		clip(7, store.SegmentBody, 4),
	}
	for i := range clips {
		clips[i].DurationSec = 3
		if len(clips[i].TranscriptSegments) == 0 {
			clips[i].HasAudio, clips[i].TranscriptStatus = false, store.TranscriptSkipped
			clips[i].VisionVersion = ai.VisionVersion("v|uji")
		}
	}
	clips[3].VisionJSON = `{"produk":"botol serum merah","aksi":"memegang botol","awal":"tangan","akhir":"tangan","detik_sampel":[0.5,1.5],"sampel":[{"frame":1,"status":"terlihat"},{"frame":2,"status":"terlihat"}]}`
	clips[4].VisionJSON = `{"produk":"panci anti lengket","aksi":"menggoreng telur","awal":"dapur","akhir":"dapur","detik_sampel":[0.5,1.5],"sampel":[{"frame":1,"status":"terlihat"},{"frame":2,"status":"terlihat"}]}`
	clips[5].HasAudio, clips[5].TranscriptStatus, clips[5].VisionVersion = true, store.TranscriptQueued, ""
	clips[6].VisionJSON = `{"produk":"botol serum","aksi":"menuang serum","awal":"tangan memegang botol","akhir":"serum di tangan"}`
	issue := func(code string, from int, a string, to int, b string) ai.StoryIssue {
		return ai.StoryIssue{PairIssue: ai.PairIssue{Code: code, QuoteA: a, QuoteB: b}, From: from, To: to}
	}
	unanswered := issue("janji_tak_terjawab", 1, "kulit cerah tujuh hari", 0, "")
	price := issue("fakta_bertentangan", 1, "harganya lima puluh ribu", 2, "harganya seratus ribu")
	detached := issue("cta_lepas", 0, "", 3, "ambil panci anti lengket")
	full := []store.Clip{clips[0], clips[1], clips[2]}
	rank := func(t *testing.T, story int, arc *ai.StoryArc, used ...store.Clip) DraftRank {
		t.Helper()
		f := &fakeJudge{cache: map[string]string{}, arc: arc, story: story}
		judge := DraftJudge{Ranker: f, Cache: f, FPS: 30, Version: "v|uji"}
		drafts := []store.Draft{draft(1, used...)}
		ranks, err := judge.RankDrafts(t.Context(), drafts, clips)
		if err != nil {
			t.Fatal(err)
		}
		again, err := judge.RankDrafts(t.Context(), drafts, clips)
		if err != nil || f.calls != 1 || !reflect.DeepEqual(again[0].Arc, ranks[0].Arc) {
			t.Fatalf("hasil tersimpan berbeda: %+v, %d panggilan, %v", again, f.calls, err)
		}
		return ranks[0]
	}
	codesOf := func(r DraftRank) []string {
		got := []string{}
		if r.Arc != nil {
			for _, is := range r.Arc.Issues {
				got = append(got, is.Code)
			}
		}
		return got
	}

	r := rank(t, 90, &ai.StoryArc{Summary: "Serum untuk kulit cerah.", Promise: "kulit cerah tujuh hari", Body: "menepati", CTA: "nyambung", Issues: []ai.StoryIssue{unanswered}}, full...)
	if r.Aspects["cerita"] != 65 || r.Arc.Body != "meleset" || r.Arc.Promise != "kulit cerah tujuh hari" || r.Arc.CTA != "nyambung" || r.Review != 1 || r.Arc.Issues[0].Reason == "" {
		t.Errorf("janji tak terjawab = %+v, %+v", r, r.Arc)
	}
	if r := rank(t, 40, &ai.StoryArc{Issues: []ai.StoryIssue{unanswered}}, full...); r.Aspects["cerita"] != 40 {
		t.Errorf("nilai rendah tidak boleh naik: %d", r.Aspects["cerita"])
	}
	plain := rank(t, 0, nil, full...)
	if plain.Arc != nil || plain.Aspects["cerita"] != 70 {
		t.Errorf("tanpa alur = %+v", plain)
	}
	if r := rank(t, 0, &ai.StoryArc{Promise: "janji karangan model", Body: "menepati", CTA: "entah"}, full...); r.Arc != nil || *r.Score != *plain.Score {
		t.Errorf("alur tanpa bukti = %+v", r)
	}
	r = rank(t, 0, &ai.StoryArc{CTA: "nyambung", Issues: []ai.StoryIssue{detached}}, full...)
	if !slices.Equal(codesOf(r), []string{"cta_lepas"}) || r.Arc.CTA != "lepas" || r.Review != 2 || r.Arc.Issues[0].Segment != 3 || r.Arc.Issues[0].Other != 0 {
		t.Errorf("cta lepas = %+v, %+v", r, r.Arc)
	}
	if !slices.Contains(plain.Warnings, "Alur cerita belum dinilai") || slices.Contains(r.Warnings, "Alur cerita belum dinilai") {
		t.Errorf("catatan alur = %q, %q", plain.Warnings, r.Warnings)
	}
	repeated := issue("pengulangan", 1, "kulit cerah tujuh hari", 3, "klik keranjang kuning")
	r = rank(t, 0, &ai.StoryArc{Issues: []ai.StoryIssue{price, repeated}}, full...)
	if r.Arc.Issues[0].Segment != 1 || r.Arc.Issues[0].Other != 2 || r.Arc.Issues[1].Segment != 3 || r.Arc.Issues[1].Other != 1 {
		t.Errorf("pasangan segmen = %+v", r.Arc)
	}
	r = rank(t, 0, &ai.StoryArc{Summary: "Serum dan panci.", Promise: "botol serum merah", Body: "menepati"}, clips[3], clips[4])
	if r.Arc.Promise != "" || r.Arc.Body != "" {
		t.Errorf("janji dari gambar = %+v", r.Arc)
	}

	for name, tc := range map[string]struct {
		used   []store.Clip
		issues []ai.StoryIssue
		want   []string
	}{
		"kutipan karangan":      {full, []ai.StoryIssue{issue("janji_tak_terjawab", 1, "kulit glowing semalam", 0, "")}, []string{}},
		"segmen di luar draf":   {full, []ai.StoryIssue{issue("penutup_dini", 3, "klik keranjang kuning", 0, ""), issue("rujukan_hilang", 0, "", 4, "x y z")}, []string{}},
		"segmen terbalik":       {full, []ai.StoryIssue{issue("fakta_bertentangan", 2, "harganya seratus ribu", 1, "harganya lima puluh ribu")}, []string{}},
		"kode tidak dikenal":    {full, []ai.StoryIssue{issue("membosankan", 1, "kulit cerah", 2, "serum ini"), issue("visual_putus", 1, "kulit cerah tujuh", 2, "serum ini ringan")}, []string{}},
		"kode ganda":            {full, []ai.StoryIssue{unanswered, unanswered}, []string{"janji_tak_terjawab"}},
		"paling banyak tiga":    {full, []ai.StoryIssue{unanswered, price, detached, issue("penutup_dini", 2, "harganya seratus ribu", 0, "")}, []string{"janji_tak_terjawab", "fakta_bertentangan", "cta_lepas"}},
		"cta bukan segmen cta":  {full, []ai.StoryIssue{issue("cta_lepas", 0, "", 2, "serum ini ringan")}, []string{}},
		"satu segmen":           {full[:1], []ai.StoryIssue{unanswered}, []string{}},
		"transkrip belum ada":   {[]store.Clip{clips[0], clips[5]}, []ai.StoryIssue{unanswered}, []string{}},
		"hanya gambaran klip":   {[]store.Clip{clips[0], clips[6]}, []ai.StoryIssue{unanswered, issue("rujukan_hilang", 0, "", 2, "menuang serum")}, []string{}},
		"gambaran tak dikutip":  {[]store.Clip{clips[6], clips[1]}, []ai.StoryIssue{issue("penutup_dini", 1, "menuang serum", 0, "")}, []string{}},
		"tanpa cta tetap dapat": {full[:2], []ai.StoryIssue{price}, []string{"fakta_bertentangan"}},
		"ucapan dari gambar":    {[]store.Clip{clips[3], clips[4]}, []ai.StoryIssue{issue("pengulangan", 1, "botol serum merah", 2, "panci anti lengket"), issue("rujukan_hilang", 0, "", 2, "panci anti lengket")}, []string{}},
	} {
		if r := rank(t, 0, &ai.StoryArc{CTA: "lemah", Issues: tc.issues}, tc.used...); !slices.Equal(codesOf(r), tc.want) {
			t.Errorf("%s = %v, ingin %v", name, codesOf(r), tc.want)
		} else if len(tc.used) < 3 && r.Arc != nil && r.Arc.CTA != "" {
			t.Errorf("%s: vonis CTA tanpa segmen CTA = %q", name, r.Arc.CTA)
		}
	}

	r = rank(t, 95, &ai.StoryArc{Issues: []ai.StoryIssue{price}}, full...)
	capped := *r.Score
	if capped > brokenArcScore || r.Aspects["cerita"] != 0 || len(r.Conflicts) != 1 || r.Conflicts[0].SegmentA != 1 || r.Conflicts[0].SegmentB != 2 || r.Confidence == "tinggi" && len(r.Warnings) > 0 {
		t.Errorf("fakta bertentangan = %d, %+v", capped, r.Aspects)
	}
	good := 100
	r.Joins, r.JoinCount, r.coverage = []DraftJoin{{After: 1, Score: &good}, {After: 2, Score: &good}}, 2, 1
	r.applyVisualReview("")
	if !r.VisualUpdated || *r.Score != brokenArcScore*(40+60*r.Evidence/100)/100 {
		t.Errorf("batas hilang setelah tinjauan gambar: %+v", r)
	}

	r = rank(t, 95, &ai.StoryArc{Issues: []ai.StoryIssue{issue("produk_beda", 1, "botol serum merah", 2, "panci anti lengket")}}, clips[3], clips[4])
	if !slices.Equal(codesOf(r), []string{"produk_beda"}) || !r.Arc.Issues[0].Visual || r.Aspects["cerita"] != 100-visualArcWeight || len(r.Conflicts) > 0 {
		t.Errorf("bukti gambar = %+v, %+v", r, r.Arc)
	}
	for _, code := range []string{"produk_beda", "fakta_bertentangan", "pengulangan", "janji_tak_terjawab", "penutup_dini", "rujukan_hilang", "pembuka_ganda", "cta_lepas"} {
		if _, ok := arcCode(code); !ok || !strings.Contains(ai.DraftSystemPrompt, "\n- "+code+": ") {
			t.Errorf("kode %s tidak sinkron dengan prompt", code)
		}
	}
}

func TestSceneEvidence(t *testing.T) {
	c := clip(1, store.SegmentBody, 1)
	c.DurationSec = 3
	c.TranscriptSegments = []subtitle.Segment{{Start: -0.02, End: 1, Text: "serum ini"}, {Start: 1, End: 3.4, Text: "bikin cerah"}}
	blank := ClipVision{Visual: ai.Visual{Times: []float64{0.5}, Samples: []ai.VisualSample{{Frame: 1, Status: "absen"}}}}
	shown := ClipVision{Visual: ai.Visual{Product: "botol serum", Times: []float64{0.5}, Samples: []ai.VisualSample{{Frame: 1, Status: "terlihat"}}}}
	for name, tc := range map[string]struct {
		in, out  int
		vision   ClipVision
		speech   []timedText
		partial  bool
		coverage float64
		gap      bool
	}{
		"transkrip lewat akhir klip": {0, 90, shown, []timedText{{0, 1, "serum ini"}, {1, 3, "bikin cerah"}}, false, 1, false},
		"batas meleset dua frame":    {2, 88, shown, []timedText{{0, 0.933, "serum ini"}, {0.933, 2.867, "bikin cerah"}}, false, 1, false},
		"sisa ucapan sekejap":        {0, 32, shown, []timedText{{0, 1, "serum ini"}}, false, 1, false},
		"ucapan terpotong":           {0, 60, shown, []timedText{{0, 1, "serum ini"}}, true, 0.7, true},
		"gambar tanpa deskripsi":     {0, 90, blank, []timedText{{0, 1, "serum ini"}, {1, 3, "bikin cerah"}}, false, 0.74, false},
	} {
		s := sceneEvidence(store.DraftSegment{DraftCut: store.DraftCut{ClipID: 1, InFrame: tc.in, OutFrame: tc.out, Volume: 1}}, 0, 30, c, func(int64) ClipVision { return tc.vision })
		if !slices.Equal(s.Speech, tc.speech) || s.Partial != tc.partial || math.Abs(s.coverage-tc.coverage) > 1e-9 || s.gap() != tc.gap {
			t.Errorf("%s = %+v, gap %v", name, s, s.gap())
		}
	}
	silent := store.DraftSegment{DraftCut: store.DraftCut{ClipID: 1, OutFrame: 90}}
	blank.Action = "menuang serum"
	if s := sceneEvidence(silent, 0, 30, c, func(int64) ClipVision { return blank }); s.Context == "" || s.coverage != 0.35 || !s.gap() {
		t.Errorf("gambar tanpa deskripsi = %+v", s)
	}
	if s := sceneEvidence(silent, 0, 30, c, func(int64) ClipVision { return shown }); s.Context != "" || s.coverage != 1 || s.gap() {
		t.Errorf("gambar berdeskripsi = %+v", s)
	}
}

func TestSimilar(t *testing.T) {
	const line = "serum vitamin c ini bikin wajah cerah dalam tujuh hari harganya seratus ribu"
	const long = "habis makan gorengan perut sering begah terus rasanya bingung harus minum apa supaya cepat enteng lagi sebelum tidur malam dan besok pagi bangun segar"
	const pour = `{"produk":"botol serum","aksi":"menuang serum ke telapak tangan","latar":"kamar mandi","awal":"tangan memegang botol","akhir":"serum di telapak tangan"}`
	silent := func(id int64, vision string) store.Clip {
		c := clip(id, store.SegmentBody, int(id))
		c.HasAudio, c.TranscriptStatus = false, store.TranscriptSkipped
		c.VisionVersion, c.VisionJSON = ai.VisionVersion("v|uji"), vision
		return c
	}
	spoken := func(id int64, text string) store.Clip { return clip(id, store.SegmentBody, int(id), text) }
	first := int64(1)
	duplicate, ignored := spoken(2, line), spoken(2, line)
	duplicate.DuplicateOf, ignored.DuplicateIgnored = &first, true
	kept := silent(2, pour)
	kept.DuplicateIgnored = true

	for name, tc := range map[string]struct {
		a, b  store.Clip
		looks [][2]int64
		want  string
	}{
		"take sama salah dengar": {spoken(1, line), spoken(2, "nah serum vitamin c ini bikin muka cerah dalam tujuh hari harganya seratus ribu ya"), nil, LikeSpeech},
		"harga beda":             {spoken(1, line), spoken(2, "serum vitamin c ini bikin wajah cerah dalam tujuh hari harganya dua ratus ribu"), nil, ""},
		"dibantah":               {spoken(1, line), spoken(2, "serum vitamin c ini tidak bikin wajah cerah dalam tujuh hari harganya seratus ribu"), nil, ""},
		"kalimat lain":           {spoken(1, line), spoken(2, "banyak orang salah pilih sabun muka sampai kulitnya kering dan mengelupas"), nil, ""},
		"pendek sama persis":     {spoken(1, "klik keranjang kuning sekarang"), spoken(2, "klik keranjang kuning sekarang ya"), nil, LikeSpeech},
		"pendek beda kata":       {spoken(1, "klik keranjang kuning sekarang"), spoken(2, "klik keranjang oranye sekarang"), nil, ""},
		"terlalu pendek":         {spoken(1, "klik sekarang"), spoken(2, "klik sekarang"), nil, ""},
		"jenis kulit beda":       {spoken(1, "buat kamu yang punya kulit kering wajib coba serum ini"), spoken(2, "buat kamu yang punya kulit berminyak wajib coba serum ini"), nil, ""},
		"jenis kulit panjang":    {spoken(1, long+" apalagi kulit kering"), spoken(2, long+" apalagi kulit berminyak"), nil, ""},
		"kandungan beda":         {spoken(1, long+" pakai serum vitamin c"), spoken(2, long+" pakai serum vitamin e"), nil, ""},
		"warna beda":             {spoken(1, "lipstik ini bikin bibir merah sepanjang hari tanpa lengket"), spoken(2, "lipstik ini bikin bibir cerah sepanjang hari tanpa lengket"), nil, ""},
		"bantahan pindah":        {spoken(1, long+" bukan karena pedas tapi karena santan"), spoken(2, long+" bukan karena santan tapi karena pedas"), nil, ""},
		"dibantah percakapan":    {spoken(1, line), spoken(2, "serum vitamin c ini kagak bikin wajah cerah dalam tujuh hari harganya seratus ribu"), nil, ""},
		"larangan beda":          {spoken(1, "jangan beli serum vitamin ini kalau kulit kering"), spoken(2, "belum beli serum vitamin ini kalau kulit kering"), nil, ""},
		"bonus beda":             {spoken(1, line), spoken(2, line+" gratis satu"), nil, ""},
		"naskah panjang beda":    {spoken(1, strings.Repeat(long+" ", 8)+"pakai sabun"), spoken(2, strings.Repeat(long+" ", 8)+"pakai toner"), nil, ""},
		"salah dengar":           {spoken(1, "krim ini bikin kulit perih waktu dipakai malam hari"), spoken(2, "krim ini bikin kulitnya pedih waktu dipakai malam hari"), nil, LikeSpeech},
		"kata percakapan":        {spoken(1, "habis makan gorengan perut langsung begah terus bingung harus minum apa malam ini"), spoken(2, "habis makan gorengan perut langsung begah terus bingung mesti minum apa malam ini"), nil, LikeSpeech},
		"ejaan angka beda":       {spoken(1, line+" diskon lima puluh persen"), spoken(2, "serum vitamin c ini bikin wajah cerah dalam 7 hari harganya Rp100.000 diskon 50%"), nil, LikeSpeech},
		"ejaan ingkar beda":      {spoken(1, "serum ini nggak bikin kulit kering atau iritasi"), spoken(2, "serum ini ngga bikin kulit kering atau iritasi"), nil, LikeSpeech},
		"awalan berlawanan":      {spoken(1, long+" krim ini mengencangkan kulit"), spoken(2, long+" krim ini mengeringkan kulit"), nil, ""},
		"khasiat mirip ejaan":    {spoken(1, long+" krim ini melembapkan kulit"), spoken(2, long+" krim ini melembutkan kulit"), nil, ""},
		"huruf depan hilang":     {spoken(1, long+" hemat uang"), spoken(2, long+" hemat ruang"), nil, ""},
		"tambahan promo":         {spoken(1, long), spoken(2, long+" voucher diskon"), nil, ""},
		"tambahan sasaran":       {spoken(1, line), spoken(2, line+" aman ibu hamil"), nil, ""},
		"promo tertukar":         {spoken(1, line+" beli dua gratis satu"), spoken(2, line+" beli satu gratis dua"), nil, ""},
		"harga tertukar":         {spoken(1, long+" serum 50rb toner 80rb"), spoken(2, long+" serum 80rb toner 50rb"), nil, ""},
		"kata longgar":           {spoken(1, line), spoken(2, "nah serum vitamin c ini memang bikin wajahmu cerah dalam tujuh hari kan harganya seratus ribu rupiah"), nil, LikeSpeech},
		"kata terulang":          {spoken(1, line), spoken(2, "serum serum vitamin c ini bikin wajah cerah dalam tujuh hari harganya seratus ribu"), nil, LikeSpeech},
		"kata terpisah":          {spoken(1, line+" cepat checkout skincare ini"), spoken(2, line+" cepat check out skin care ini"), nil, LikeSpeech},
		"satuan singkat":         {spoken(1, line+" isi 30 ml dipakai 2x sehari"), spoken(2, line+" isi tiga puluh mililiter di pakai dua kali sehari"), nil, LikeSpeech},
		"sudah ditandai sama":    {spoken(1, line), duplicate, [][2]int64{{1, 2}}, ""},
		"ditandai berbeda":       {spoken(1, line), ignored, [][2]int64{{1, 2}}, LikeSpeech},
		"gambar tetap dipisah":   {silent(1, pour), kept, [][2]int64{{1, 2}}, ""},
		"gambar dari deskripsi":  {silent(1, pour), silent(2, strings.Replace(pour, "kamar mandi", "kamar", 1)), nil, LikeVisual},
		"hasil beda":             {silent(1, strings.Replace(pour, "telapak tangan", "pipi berjerawat", 1)), silent(2, strings.Replace(pour, "telapak tangan", "pipi mulus", 1)), nil, ""},
		"produk beda":            {silent(1, pour), silent(2, strings.Replace(pour, "botol serum", "botol toner", 1)), nil, ""},
		"produk tidak tampak":    {silent(1, pour), silent(2, strings.Replace(pour, "botol serum", "", 1)), nil, ""},
		"produk lebih rinci":     {silent(1, pour), silent(2, strings.Replace(pour, "botol serum", "botol serum kaca bening", 1)), nil, LikeVisual},
		"produk beda isi":        {silent(1, pour), silent(2, strings.Replace(pour, "botol serum", "botol serum retinol", 1)), nil, ""},
		"talent beda":            {silent(1, strings.Replace(pour, "{", `{"talent":"wanita muda",`, 1)), silent(2, strings.Replace(pour, "{", `{"talent":"pria muda",`, 1)), nil, ""},
		"talent sama":            {silent(1, strings.Replace(pour, "{", `{"talent":"wanita muda",`, 1)), silent(2, strings.Replace(pour, "{", `{"talent":"perempuan muda",`, 1)), nil, LikeVisual},
		"aksi lain":              {silent(1, pour), silent(2, strings.Replace(pour, "menuang serum ke telapak tangan", "mengoles krim pada pipi", 1)), nil, ""},
		"gambar dari rekaman":    {spoken(1, line), spoken(2, "banyak orang salah pilih sabun muka sampai kulitnya kering dan mengelupas"), [][2]int64{{2, 1}}, LikeVisual},
	} {
		got := Similar([]store.Clip{tc.a, tc.b}, "v|uji", tc.looks)
		if tc.want == "" && (got == nil || len(got) != 0) || tc.want != "" && !slices.Equal(got, []Likeness{{1, 2, tc.want}}) {
			t.Errorf("%s = %+v, ingin %q", name, got, tc.want)
		}
	}
	want := []Likeness{{1, 3, LikeVisual}, {2, 3, LikeVisual}}
	if got := Similar([]store.Clip{silent(1, pour), kept, silent(3, pour)}, "v|uji", nil); !slices.Equal(got, want) {
		t.Errorf("klip yang ditandai berbeda = %+v, ingin %+v", got, want)
	}
}

func TestWordsOf(t *testing.T) {
	for in, want := range map[string]string{
		"tujuh hari":                       "7 hari",
		"sebelas belas":                    "11 belas",
		"seratus dua puluh lima ribu":      "125000",
		"Rp125.000":                        "rp 125000",
		"125rb":                            "125000",
		"dua juta lima ratus ribu rupiah":  "2500000 rupiah",
		"seribu lima ratus":                "1500",
		"dua ribu dua puluh enam":          "2026",
		"seratus ribu dua botol":           "100000 2 botol",
		"dua tiga hari":                    "2 3 hari",
		"dua puluh lima belas":             "20 15",
		"diskon 50%":                       "diskon 50 persen",
		"dua ratus ribu lima puluh persen": "200000 50 persen",
		"ribuan orang, ratus ribu":         "ribuan orang ratus ribu",
		"99999999999999999999999999999999": "99999999999999999999999999999999",
	} {
		if got := strings.Join(wordsOf(in), " "); got != want {
			t.Errorf("wordsOf(%q) = %q, ingin %q", in, got, want)
		}
	}
}

func TestTwins(t *testing.T) {
	clips := []store.Clip{
		clip(1, store.SegmentHook, 1, "hook satu"), clip(2, store.SegmentHook, 2, "hook satu"), clip(3, store.SegmentHook, 3, "hook tiga"),
		clip(4, store.SegmentBody, 1, "body satu"), clip(5, store.SegmentBody, 2, "body dua"), clip(6, store.SegmentBody, 3, "body satu"),
	}
	for i := range clips {
		clips[i].DurationSec = 3
	}
	clips[5].DuplicateOf = &clips[3].ID
	twins := NewTwins(30, clips, []Likeness{{1, 2, LikeSpeech}, {1, 3, LikeVisual}})
	base := draft(1, clips[0], clips[3])
	edit := func(d store.Draft, change func(*store.DraftSegment)) store.Draft {
		change(&d.Segments[0])
		return d
	}
	split := draft(2, clips[0], clips[0], clips[3])
	split.Segments[0].OutFrame, split.Segments[1].InFrame = 40, 40
	for name, tc := range map[string]struct {
		other store.Draft
		want  Sameness
	}{
		"susunan sama":       {draft(2, clips[0], clips[3]), SameCut},
		"take ucapan mirip":  {draft(2, clips[1], clips[3]), SameCut},
		"gambar mirip":       {draft(2, clips[2], clips[3]), SameLook},
		"rekaman duplikat":   {draft(2, clips[0], clips[5]), SameCut},
		"body lain":          {draft(2, clips[0], clips[4]), Different},
		"urutan dibalik":     {draft(2, clips[3], clips[0]), Different},
		"tambah segmen":      {draft(2, clips[0], clips[3], clips[4]), Different},
		"geser sedikit":      {edit(draft(2, clips[0], clips[3]), func(s *store.DraftSegment) { s.InFrame = 9 }), SameCut},
		"rentang setengah":   {edit(draft(2, clips[0], clips[3]), func(s *store.DraftSegment) { s.OutFrame = 45 }), Different},
		"dibelah tanpa ubah": {split, SameCut},
		"kosong":             {store.Draft{ID: 2}, Different},
	} {
		if got := twins.Compare(base, tc.other); got != tc.want {
			t.Errorf("%s = %v, ingin %v", name, got, tc.want)
		}
		if got := twins.Compare(tc.other, base); got != tc.want {
			t.Errorf("%s dibalik = %v, ingin %v", name, got, tc.want)
		}
	}
	mute := func(s *store.DraftSegment) { s.Volume = 0 }
	if got := twins.Compare(edit(draft(1, clips[0], clips[3]), mute), edit(draft(2, clips[1], clips[3]), mute)); got != SameLook {
		t.Errorf("ucapan mirip yang dibisukan = %v", got)
	}
	if got := twins.Compare(edit(draft(1, clips[0], clips[3]), mute), edit(draft(2, clips[2], clips[3]), mute)); got != SameCut {
		t.Errorf("gambar mirip yang dibisukan = %v", got)
	}

	drafts := []store.Draft{base, draft(2, clips[1], clips[3]), draft(3, clips[2], clips[3]), draft(4, clips[0], clips[4])}
	ranks := []DraftRank{{ID: 1}, {ID: 4}, {ID: 2}, {ID: 3}}
	twins.Note(ranks, drafts)
	for i, want := range [][]string{nil, nil, {"Susunan klip hampir sama dengan “Draf 1”"}, {"Klip yang dipakai mirip dengan “Draf 1”"}} {
		if !slices.Equal(ranks[i].Warnings, want) {
			t.Errorf("catatan peringkat %d = %q, ingin %q", i+1, ranks[i].Warnings, want)
		}
	}
}
