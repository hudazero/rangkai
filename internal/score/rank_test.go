package score

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"rangkai/internal/ai"
)

const rankBefore = "Kulit kusam? Ini tiga alasan kamu wajib coba serum Glow C cuma hari ini."

func rankCands() []RankCand {
	return []RankCand{
		{ClipID: 20, Label: "B1", Text: "Pertama, serum Glow C mengandung vitamin C sepuluh persen."},
		{ClipID: 21, Label: "B2", Text: "Halo semuanya, balik lagi di channel aku."},
		{ClipID: 22, Label: "B3", Text: "Toner Fresh Mint bikin wajah segar seharian, serum Glow C cuma hari ini."},
	}
}

func TestCheckRankIDs(t *testing.T) {
	raw := []ai.RankItem{
		{ID: "k2", Nilai: "lemah", KutipanB: "Halo semuanya, balik lagi", Alasan: "Membuka video lagi."},
		{ID: " K1 ", Nilai: " KUAT ", KutipanA: "tiga alasan kamu wajib", KutipanB: "pertama serum glow c", Alasan: "Menepati  janji\ttiga alasan."},
		{ID: "K0", Nilai: "kuat"},
		{ID: "K9", Nilai: "kuat"},
		{ID: "B1", Nilai: "kuat"},
		{ID: "K01", Nilai: "kuat"},
		{ID: "K", Nilai: "kuat"},
		{ID: "", Nilai: "kuat"},
		{ID: "K1", Nilai: "lemah", Alasan: "duplikat"},
		{ID: "k2", Nilai: "kuat"},
	}
	got, st := CheckRank(raw, rankBefore, rankCands())
	want := []RankEntry{
		{ClipID: 20, Nilai: NilaiKuat, KutipanA: "tiga alasan kamu wajib", KutipanB: "Pertama, serum Glow C", Alasan: "Menepati janji tiga alasan."},
		{ClipID: 21, Nilai: NilaiLemah, KutipanB: "Halo semuanya, balik lagi", Alasan: "Membuka video lagi."},
		{ClipID: 22, Nilai: NilaiTakDinilai, Alasan: "AI tidak menilai klip ini."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CheckRank =\n %+v\ningin\n %+v", got, want)
	}
	if wantSt := (RankStats{Returned: 10, Unknown: 6, Duplicate: 2, Missing: 1}); st != wantSt {
		t.Errorf("stats = %+v, ingin %+v", st, wantSt)
	}
}

func TestCheckRankMissingOrder(t *testing.T) {
	cands := []RankCand{
		{ClipID: 30, Text: "satu dua tiga empat"},
		{ClipID: 10, Text: "lima enam tujuh delapan"},
		{ClipID: 20, Text: "sembilan sepuluh sebelas"},
	}
	got, st := CheckRank(nil, rankBefore, cands)
	var ids []int64
	for _, e := range got {
		ids = append(ids, e.ClipID)
		if e.Nilai != NilaiTakDinilai || e.Alasan != missingReason {
			t.Errorf("entri = %+v", e)
		}
	}
	if !reflect.DeepEqual(ids, []int64{10, 20, 30}) || st.Missing != 3 {
		t.Errorf("urutan tak_dinilai = %v, stats %+v", ids, st)
	}
	if got, _ := CheckRank(nil, "", nil); got == nil || len(got) != 0 {
		t.Errorf("tanpa kandidat = %#v, ingin slice kosong", got)
	}
}

func TestCheckRankDowngrade(t *testing.T) {
	long20 := "satu dua tiga empat lima enam tujuh delapan sembilan sepuluh sebelas dua-belas tiga-belas empat-belas lima-belas enam-belas tujuh-belas delapan-belas sembilan-belas dua-puluh"
	raw := []ai.RankItem{
		// lemah tanpa bukti di kandidat -> cukup.
		{ID: "K2", Nilai: "lemah", KutipanB: "kalimat yang tidak pernah diucapkan", Alasan: "Karangan."},
		// kuat tanpa kutipan_a -> cukup, kutipan dan alasan dikosongkan.
		{ID: "K1", Nilai: "kuat", KutipanB: "Pertama, serum Glow C", Alasan: "Nyambung."},
		// lemah dengan kutipan_a karangan, kutipan_b sah -> tetap lemah.
		{ID: "K3", Nilai: "lemah", KutipanA: "produk yang berbeda sama sekali", KutipanB: "Toner Fresh Mint bikin", Alasan: long20},
	}
	got, st := CheckRank(raw, rankBefore, rankCands())
	want := []RankEntry{
		{ClipID: 21, Nilai: NilaiCukup, Diturunkan: true},
		{ClipID: 20, Nilai: NilaiCukup, Diturunkan: true},
		{ClipID: 22, Nilai: NilaiLemah, KutipanB: "Toner Fresh Mint bikin",
			Alasan: "satu dua tiga empat lima enam tujuh delapan sembilan sepuluh sebelas dua-belas tiga-belas empat-belas lima-belas…"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CheckRank =\n %+v\ningin\n %+v", got, want)
	}
	if st.Downgraded != 2 || st.Missing != 0 {
		t.Errorf("stats = %+v", st)
	}

	// Nilai asing -> cukup dan dihitung turun; cukup dengan kutipan
	// karangan hanya dikosongkan kutipannya.
	raw = []ai.RankItem{
		{ID: "K1", Nilai: "sedang", KutipanA: "tiga alasan kamu wajib", KutipanB: "Pertama, serum Glow C", Alasan: "Agak nyambung."},
		{ID: "K2", Nilai: "cukup", KutipanA: "kalimat karangan yang panjang", KutipanB: "Halo semuanya, balik lagi", Alasan: "Biasa saja."},
		{ID: "K3", Nilai: "", Alasan: "Kosong."},
	}
	got, st = CheckRank(raw, rankBefore, rankCands())
	want = []RankEntry{
		{ClipID: 20, Nilai: NilaiCukup, Diturunkan: true},
		{ClipID: 21, Nilai: NilaiCukup, KutipanB: "Halo semuanya, balik lagi", Alasan: "Biasa saja."},
		{ClipID: 22, Nilai: NilaiCukup, Diturunkan: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nilai asing =\n %+v\ningin\n %+v", got, want)
	}
	if st.Downgraded != 2 {
		t.Errorf("stats = %+v", st)
	}
}

func TestCheckRankStableOrder(t *testing.T) {
	cands := []RankCand{
		{ClipID: 1, Text: "Pertama, serum Glow C mengandung vitamin C."},
		{ClipID: 2, Text: "Halo semuanya, balik lagi di channel aku."},
		{ClipID: 3, Text: "Kedua, serum Glow C bikin cerah."},
		{ClipID: 4, Text: "Toner Fresh Mint bikin wajah segar."},
		{ClipID: 5, Text: "Selain itu, serum Glow C ringan."},
	}
	raw := []ai.RankItem{
		{ID: "K2", Nilai: "lemah", KutipanB: "Halo semuanya, balik lagi"},
		{ID: "K5", Nilai: "cukup"},
		{ID: "K4", Nilai: "lemah", KutipanB: "Toner Fresh Mint bikin"},
		{ID: "K3", Nilai: "kuat", KutipanA: "tiga alasan kamu wajib", KutipanB: "Kedua, serum Glow C"},
		{ID: "K1", Nilai: "kuat", KutipanA: "Kulit kusam?", KutipanB: "Pertama, serum Glow C"},
	}
	got, _ := CheckRank(raw, rankBefore, cands)
	var ids []int64
	for _, e := range got {
		ids = append(ids, e.ClipID)
	}
	if want := []int64{3, 1, 5, 2, 4}; !reflect.DeepEqual(ids, want) {
		t.Errorf("urutan = %v, ingin %v (%+v)", ids, want, got)
	}
}

func TestCheckRankQuoteLimits(t *testing.T) {
	long := RankCand{ClipID: 40, Text: "Jadi intinya satu dua tiga empat lima enam tujuh delapan sembilan sepuluh sebelas dua belas tiga belas selesai."}
	words13 := "satu dua tiga empat lima enam tujuh delapan sembilan sepuluh sebelas dua belas"
	words12 := "satu dua tiga empat lima enam tujuh delapan sembilan sepuluh sebelas dua"
	if n := len(strings.Fields(words13)); n != 13 {
		t.Fatalf("uji tidak valid: %d kata", n)
	}
	cases := []struct {
		name   string
		before string
		cand   RankCand
		item   ai.RankItem
		nilai  string
		turun  bool
	}{
		{"kutipan_b 13 kata", rankBefore, long,
			ai.RankItem{ID: "K1", Nilai: "kuat", KutipanA: "tiga alasan kamu wajib", KutipanB: words13}, NilaiCukup, true},
		{"kutipan_b 12 kata", rankBefore, long,
			ai.RankItem{ID: "K1", Nilai: "kuat", KutipanA: "tiga alasan kamu wajib", KutipanB: words12}, NilaiKuat, false},
		{"kutipan_a satu kata", rankBefore, long,
			ai.RankItem{ID: "K1", Nilai: "kuat", KutipanA: "Ini", KutipanB: "satu dua tiga"}, NilaiCukup, true},
		{"kutipan_b dua kata kurang dari 8 rune", rankBefore, RankCand{ClipID: 41, Text: "Coba di sini saja ya."},
			ai.RankItem{ID: "K1", Nilai: "lemah", KutipanB: "di sini"}, NilaiCukup, true},
		{"kutipan sama di kedua klip (kuat)", rankBefore, rankCands()[2],
			ai.RankItem{ID: "K1", Nilai: "kuat", KutipanA: "serum Glow C cuma hari ini", KutipanB: "serum Glow C cuma hari ini"}, NilaiCukup, true},
		{"kutipan sama di kedua klip (lemah)", rankBefore, rankCands()[2],
			ai.RankItem{ID: "K1", Nilai: "lemah", KutipanA: "serum glow c cuma hari ini", KutipanB: "Serum Glow C, cuma hari ini!"}, NilaiCukup, true},
	}
	for _, tc := range cases {
		got, _ := CheckRank([]ai.RankItem{tc.item}, tc.before, []RankCand{tc.cand})
		if len(got) != 1 || got[0].Nilai != tc.nilai || got[0].Diturunkan != tc.turun {
			t.Errorf("%s: %+v, ingin nilai %s diturunkan %v", tc.name, got, tc.nilai, tc.turun)
		}
	}

	// cukup dengan kutipan terlalu pendek: kutipan dikosongkan, tidak turun.
	got, _ := CheckRank([]ai.RankItem{{ID: "K1", Nilai: "cukup", KutipanA: "ini", KutipanB: "di sini"}},
		rankBefore, []RankCand{{ClipID: 41, Text: "Coba di sini saja ya."}})
	if got[0] != (RankEntry{ClipID: 41, Nilai: NilaiCukup}) {
		t.Errorf("cukup kutipan pendek = %+v", got[0])
	}
}

// TestCheckRankOutsideSentText: kutipan yang ada di teks utuh tetapi tidak
// ikut dikirim (di luar RankBefore/RankOpening) tidak terverifikasi.
func TestCheckRankOutsideSentText(t *testing.T) {
	fromFull := "Pembuka unik sekali di awal klip asal. " + longWords(2000)
	candFull := longWords(2000) + " Penutup khusus di akhir kandidat."
	before := RankBefore(fromFull)
	opening := RankOpening(candFull)
	if strings.Contains(before, "Pembuka unik") || strings.Contains(opening, "Penutup khusus") {
		t.Fatal("uji tidak valid: kutipan masih ada di teks yang dikirim")
	}
	cands := []RankCand{{ClipID: 1, Text: opening}}

	got, _ := CheckRank([]ai.RankItem{{ID: "K1", Nilai: "kuat", KutipanA: "Pembuka unik sekali", KutipanB: "kata0 kata1 kata2"}}, before, cands)
	if got[0].Nilai != NilaiCukup || !got[0].Diturunkan {
		t.Errorf("kutipan_a di luar RankBefore = %+v", got[0])
	}
	got, _ = CheckRank([]ai.RankItem{{ID: "K1", Nilai: "lemah", KutipanB: "Penutup khusus di akhir"}}, before, cands)
	if got[0].Nilai != NilaiCukup || !got[0].Diturunkan {
		t.Errorf("kutipan_b di luar RankOpening = %+v", got[0])
	}

	// Kutipan dari bagian yang dikirim tetap lolos.
	tail := strings.Fields(before)
	qa := strings.Join(tail[len(tail)-3:], " ")
	got, _ = CheckRank([]ai.RankItem{{ID: "K1", Nilai: "kuat", KutipanA: qa, KutipanB: "kata0 kata1 kata2"}}, before, cands)
	if got[0].Nilai != NilaiKuat || got[0].KutipanA != qa {
		t.Errorf("kutipan dari teks terkirim = %+v", got[0])
	}
}

func TestRankReason(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"  Nyambung   karena\n menjawab  ", "Nyambung karena menjawab"},
		{strings.Repeat("kata ", 15), strings.TrimSpace(strings.Repeat("kata ", 15))},
		{strings.Repeat("kata ", 16), strings.TrimSpace(strings.Repeat("kata ", 15)) + "…"},
	}
	for _, tc := range cases {
		if got := rankReason(tc.in); got != tc.want {
			t.Errorf("rankReason(%q) = %q, ingin %q", tc.in, got, tc.want)
		}
	}
	// Kata panjang: batas rune tetap berlaku.
	long := rankReason(strings.Repeat("panjangsekali ", 14))
	if n := utf8.RuneCountInString(long); n > rankReasonMaxRunes || !strings.HasSuffix(long, "…") {
		t.Errorf("alasan panjang = %q (%d rune)", long, n)
	}
	one := rankReason(strings.Repeat("x", 300))
	if n := utf8.RuneCountInString(one); n != rankReasonMaxRunes || !strings.HasSuffix(one, "…") {
		t.Errorf("satu kata panjang = %d rune", n)
	}
}

func TestRankBeforeOpening(t *testing.T) {
	short := "Kulit kusam? Ini tiga alasan."
	if RankBefore(short) != short || RankOpening(short) != short {
		t.Error("teks pendek harus dikembalikan utuh")
	}
	exact := strings.Repeat("a", rankBeforeRunes)
	if RankBefore(exact) != exact {
		t.Error("teks tepat batas harus utuh")
	}

	for _, word := range []string{"kata", "ĉàŝé", "美しい肌", "😀x"} {
		var b strings.Builder
		for i := 0; utf8.RuneCountInString(b.String()) < 3000; i++ {
			if i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(word + strconv.Itoa(i))
		}
		full := b.String()

		before := RankBefore(full)
		if n := utf8.RuneCountInString(before); n > rankBeforeRunes || n < rankBeforeRunes-cutSearchRunes {
			t.Errorf("%s: RankBefore %d rune", word, n)
		}
		if !utf8.ValidString(before) || !strings.HasSuffix(full, before) || full[len(full)-len(before)-1] != ' ' {
			t.Errorf("%s: RankBefore harus akhir teks yang dimulai di batas kata: %q", word, before[:20])
		}

		open := RankOpening(full)
		if n := utf8.RuneCountInString(open); n > rankOpeningRunes || n < rankOpeningRunes-cutSearchRunes {
			t.Errorf("%s: RankOpening %d rune", word, n)
		}
		if !utf8.ValidString(open) || !strings.HasPrefix(full, open) || full[len(open)] != ' ' {
			t.Errorf("%s: RankOpening harus awal teks yang berakhir di batas kata", word)
		}
		if strings.Contains(before, "…") || strings.Contains(open, "…") {
			t.Errorf("%s: potongan tidak boleh diberi penanda", word)
		}
	}

	// Tanpa spasi: dipotong tepat di batas.
	nospace := strings.Repeat("é", 2000)
	if n := utf8.RuneCountInString(RankBefore(nospace)); n != rankBeforeRunes {
		t.Errorf("RankBefore tanpa spasi = %d rune", n)
	}
	if n := utf8.RuneCountInString(RankOpening(nospace)); n != rankOpeningRunes {
		t.Errorf("RankOpening tanpa spasi = %d rune", n)
	}
}

// TestRankPromptNilai memastikan setiap nilai di RankSystemPrompt dikenali
// nilaiValue, dan sebaliknya.
func TestRankPromptNilai(t *testing.T) {
	_, rest, ok := strings.Cut(ai.RankSystemPrompt, "Beri setiap calon satu nilai:")
	if !ok {
		t.Fatal("prompt tidak memuat daftar nilai")
	}
	list, _, ok := strings.Cut(rest, "Aturan kutipan:")
	if !ok {
		t.Fatal("prompt tidak memuat aturan kutipan")
	}
	var listed []string
	for line := range strings.SplitSeq(list, "\n") {
		item, ok := strings.CutPrefix(line, "- ")
		if !ok {
			continue
		}
		name, _, ok := strings.Cut(item, ":")
		if !ok {
			t.Errorf("baris nilai tanpa titik dua: %q", line)
			continue
		}
		if _, ok := nilaiValue(name); !ok {
			t.Errorf("nilai %q di prompt tidak dikenali nilaiValue", name)
		}
		listed = append(listed, name)
	}
	if want := []string{NilaiKuat, NilaiCukup, NilaiLemah}; !reflect.DeepEqual(listed, want) {
		t.Errorf("nilai di prompt = %v, ingin %v", listed, want)
	}
	if _, ok := nilaiValue(NilaiTakDinilai); ok {
		t.Error("tak_dinilai tidak boleh punya nilai")
	}
	for n, want := range map[string]int{NilaiKuat: 1, NilaiCukup: 0, NilaiLemah: -1} {
		if v, ok := nilaiValue(n); !ok || v != want {
			t.Errorf("nilaiValue(%s) = %d, %v", n, v, ok)
		}
	}
}

func TestRankKey(t *testing.T) {
	cands := []candNorm{{id: 2, norm: norm("Pertama, serum Glow C.")}, {id: 5, norm: norm("Halo semuanya!")}}
	base := rankKey("v1", norm("Kulit kusam?"), cands)
	if len(base) != 64 {
		t.Fatalf("kunci = %q, ingin sha256 hex", base)
	}
	same := []struct {
		name string
		key  string
	}{
		{"urutan kandidat dibalik", rankKey("v1", norm("Kulit kusam?"), []candNorm{cands[1], cands[0]})},
		{"tanda baca dan kapital", rankKey("v1", norm("kulit KUSAM"), []candNorm{{id: 2, norm: norm("pertama serum glow-c")}, {id: 5, norm: norm("halo, semuanya")}})},
	}
	for _, tc := range same {
		if tc.key != base {
			t.Errorf("%s: kunci berubah", tc.name)
		}
	}
	diff := []struct {
		name string
		key  string
	}{
		{"versi", rankKey("v2", norm("Kulit kusam?"), cands)},
		{"teks asal", rankKey("v1", norm("Kulit berminyak?"), cands)},
		{"teks kandidat", rankKey("v1", norm("Kulit kusam?"), []candNorm{cands[0], {id: 5, norm: norm("Halo teman")}})},
		{"id kandidat", rankKey("v1", norm("Kulit kusam?"), []candNorm{cands[0], {id: 6, norm: cands[1].norm}})},
		{"kandidat berkurang", rankKey("v1", norm("Kulit kusam?"), cands[:1])},
		{"batas teks bergeser", rankKey("v1", norm("Kulit kusam?"), []candNorm{{id: 2, norm: cands[0].norm + " halo"}, {id: 5, norm: "semuanya"}})},
	}
	for _, tc := range diff {
		if tc.key == base {
			t.Errorf("%s: kunci harus berubah", tc.name)
		}
	}
	// Masukan tidak diubah urutannya.
	in := []candNorm{{id: 9}, {id: 1}}
	rankKey("v1", "", in)
	if in[0].id != 9 {
		t.Error("rankKey tidak boleh mengurutkan masukan")
	}
}

func TestShuffleCands(t *testing.T) {
	var cands []RankCand
	for i := range 16 {
		cands = append(cands, RankCand{ClipID: int64(i + 1)})
	}
	key := rankKey("v1", "asal", nil)
	a := shuffleCands(key, cands)
	b := shuffleCands(key, cands)
	if !reflect.DeepEqual(a, b) {
		t.Error("acakan harus deterministik per kunci")
	}
	for i, c := range cands {
		if c.ClipID != int64(i+1) {
			t.Fatal("masukan tidak boleh diubah")
		}
	}
	ids := func(cs []RankCand) []int64 {
		var out []int64
		for _, c := range cs {
			out = append(out, c.ClipID)
		}
		return out
	}
	sorted := ids(a)
	slices.Sort(sorted)
	if !reflect.DeepEqual(sorted, ids(cands)) {
		t.Errorf("hasil bukan permutasi: %v", ids(a))
	}
	differs := false
	for i := range 5 {
		if !reflect.DeepEqual(ids(shuffleCands(rankKey("v1", "asal"+strconv.Itoa(i), nil), cands)), ids(a)) {
			differs = true
		}
	}
	if !differs {
		t.Error("kunci berbeda seharusnya menghasilkan urutan berbeda")
	}
	// Kunci bukan hex tidak panik dan tetap deterministik.
	if !reflect.DeepEqual(shuffleCands("bukan-hex", cands), shuffleCands("bukan-hex", cands)) {
		t.Error("kunci bukan hex harus deterministik")
	}
	if got := shuffleCands(key, nil); len(got) != 0 {
		t.Errorf("kosong = %v", got)
	}
}

func TestDecodeRank(t *testing.T) {
	if es, ok := DecodeRank("[]"); !ok || es == nil || len(es) != 0 {
		t.Errorf(`DecodeRank("[]") = %#v, %v`, es, ok)
	}
	want := []RankEntry{{ClipID: 2, Nilai: NilaiKuat, KutipanA: "a b", KutipanB: "c d", Alasan: "x", Diturunkan: false}}
	if es, ok := DecodeRank(`[{"clip_id":2,"nilai":"kuat","kutipan_a":"a b","kutipan_b":"c d","alasan":"x","diturunkan":false}]`); !ok || !reflect.DeepEqual(es, want) {
		t.Errorf("DecodeRank = %#v, %v", es, ok)
	}
	for _, bad := range []string{"", "null", "{", `{"clip_id":2}`, `[{"clip_id":"x"}]`} {
		if _, ok := DecodeRank(bad); ok {
			t.Errorf("DecodeRank(%q) harus gagal", bad)
		}
	}
}
