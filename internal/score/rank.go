package score

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"rangkai/internal/ai"
)

// Nilai urutan lanjutan dan state khusus SlotView.
const (
	NilaiKuat       = "kuat"
	NilaiCukup      = "cukup"
	NilaiLemah      = "lemah"
	NilaiTakDinilai = "tak_dinilai"
	StateRanked     = "ranked" // khusus SlotView: urutan tersedia
)

// Batas teks untuk RankSlot (lebih pendek dari clipText 2000 rune supaya
// 16 kandidat muat di satu prompt).
const (
	rankBeforeRunes  = 800 // akhir klip asal
	rankOpeningRunes = 600 // awal kandidat
)

// Batas kutipan RankSlot, di atas batas haystack (2..300 rune).
const (
	rankQuoteMinWords = 2
	rankQuoteMaxWords = 12
	rankQuoteMinRunes = 8
)

// Batas alasan RankSlot yang tampil di UI.
const (
	rankReasonMaxWords = 15
	rankReasonMaxRunes = 120
)

// missingReason adalah alasan kandidat yang tidak disebut AI.
const missingReason = "AI tidak menilai klip ini."

// RankCand adalah satu kandidat dalam urutan yang dikirim ke AI (indeks i =
// "K{i+1}").
type RankCand struct {
	Opening string
	ClipID  int64
	Label   string
	Text    string // hasil RankOpening, persis yang dikirim (kutipan_b diverifikasi di sini)
}

// RankJob adalah satu slot yang perlu diurutkan AI. Key dihitung bersamaan
// dengan Before dan Cands; hasil wajib disimpan dengan Key ini supaya teks
// yang berubah di tengah jalan otomatis diurutkan ulang.
type RankJob struct {
	End    string
	From   int64
	Label  string // label klip asal, untuk log
	Next   string // "body" | "cta"
	Key    string
	Before string     // hasil RankBefore, persis yang dikirim (kutipan_a diverifikasi di sini)
	Cands  []RankCand // sudah diacak deterministik dari Key
}

// RankEntry adalah satu item urutan yang sudah divalidasi; inilah isi
// slot_ranks.result (JSON array).
type RankEntry struct {
	VisualA    bool   `json:"visual_a,omitempty"`
	VisualB    bool   `json:"visual_b,omitempty"`
	ClipID     int64  `json:"clip_id"`
	Nilai      string `json:"nilai"`      // kuat|cukup|lemah|tak_dinilai
	KutipanA   string `json:"kutipan_a"`  // terverifikasi di teks asal, atau ""
	KutipanB   string `json:"kutipan_b"`  // terverifikasi di teks kandidat, atau ""
	Alasan     string `json:"alasan"`     // <= 15 kata
	Diturunkan bool   `json:"diturunkan"` // kuat/lemah turun ke cukup karena bukti tidak ditemukan
}

// RankStats menghitung apa yang dibuang/diubah validator (untuk log dan eval).
type RankStats struct {
	Returned   int // item di jawaban AI
	Unknown    int // id tidak dikenal
	Duplicate  int // id muncul lagi
	Missing    int // kandidat tidak disebut AI -> tak_dinilai
	Downgraded int // kuat/lemah/nilai asing -> cukup
}

// SlotItem adalah RankEntry untuk UI.
type SlotItem struct {
	RankEntry
	Label   string `json:"label"`   // label klip kandidat, mis. "B2"
	Konflik bool   `json:"konflik"` // kuat, tetapi ScorePair menemukan masalah pada sambungan ini
}

// SlotView adalah urutan lanjutan satu klip asal untuk UI.
type SlotView struct {
	ClipID      int64      `json:"clip_id"`
	Label       string     `json:"label"`        // "H1"
	NextSegment string     `json:"next_segment"` // "body" | "cta"
	State       string     `json:"state"`        // ranked|pending|failed|unscored
	Note        string     `json:"note"`
	Items       []SlotItem `json:"items"` // selalu array
}

// candNorm adalah satu kandidat siap untuk rankKey: id klip dan norm teks
// utuhnya.
type candNorm struct {
	id   int64
	norm string
}

// rankKey menghitung input_key slot: sha256 hex dari version \x00 norm(teks
// asal utuh) lalu, untuk setiap kandidat urut ClipID naik: \x00 <ClipID
// desimal> \x01 norm(teks kandidat utuh). Urutan cands di masukan tidak
// berpengaruh.
func rankKey(version, fromNorm string, cands []candNorm) string {
	sorted := slices.Clone(cands)
	slices.SortFunc(sorted, func(a, b candNorm) int { return cmp.Compare(a.id, b.id) })
	h := sha256.New()
	h.Write([]byte(version + "\x00" + fromNorm))
	for _, c := range sorted {
		h.Write([]byte("\x00" + strconv.FormatInt(c.id, 10) + "\x01" + c.norm))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// shuffleCands mengacak salinan cands secara deterministik: seed dua uint64
// dari 16 byte pertama key (hex), lalu math/rand/v2 PCG. Key yang sama
// selalu menghasilkan urutan yang sama, jadi hasil stabil antar pindai.
// Key yang bukan hex (tidak terjadi untuk hasil rankKey) di-hash dulu.
func shuffleCands(key string, cands []RankCand) []RankCand {
	out := slices.Clone(cands)
	seed, err := hex.DecodeString(key)
	if err != nil || len(seed) < 16 {
		sum := sha256.Sum256([]byte(key))
		seed = sum[:]
	}
	r := rand.New(rand.NewPCG(binary.BigEndian.Uint64(seed[:8]), binary.BigEndian.Uint64(seed[8:16])))
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// nilaiValue: kuat=+1, cukup=0, lemah=-1; ok=false untuk tak_dinilai dan
// nilai lain.
func nilaiValue(n string) (v int, ok bool) {
	switch n {
	case NilaiKuat:
		return 1, true
	case NilaiCukup:
		return 0, true
	case NilaiLemah:
		return -1, true
	}
	return 0, false
}

// nilaiOrder adalah urutan tampil nilai: kuat, cukup, lemah, lalu sisanya.
func nilaiOrder(n string) int {
	switch n {
	case NilaiKuat:
		return 0
	case NilaiCukup:
		return 1
	case NilaiLemah:
		return 2
	}
	return 3
}

// rankIndex membaca id "K{n}" (sesudah TrimSpace dan ToUpper) menjadi indeks
// kandidat 0..count-1. ok=false bila bentuknya bukan ^K[1-9][0-9]*$ atau di
// luar jumlah kandidat.
func rankIndex(id string, count int) (int, bool) {
	s := strings.ToUpper(strings.TrimSpace(id))
	if len(s) < 2 || s[0] != 'K' || s[1] < '1' || s[1] > '9' {
		return 0, false
	}
	for i := 2; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s[1:])
	if err != nil || n < 1 || n > count {
		return 0, false
	}
	return n - 1, true
}

// rankQuote memverifikasi satu kutipan RankSlot di h. Yang dikembalikan
// adalah potongan asli teks (hasil find) dan norm kutipan untuk
// pembandingan A/B. Kutipan harus ada di teks pada batas kata dan, setelah
// norm, berisi rankQuoteMinWords..rankQuoteMaxWords kata dan minimal
// rankQuoteMinRunes rune.
func rankQuote(h haystack, q string) (src, n string, ok bool) {
	cq := cleanQuote(q)
	n = norm(cq)
	words := len(strings.Fields(n))
	if words < rankQuoteMinWords || words > rankQuoteMaxWords || utf8.RuneCountInString(n) < rankQuoteMinRunes {
		return "", "", false
	}
	src, ok = h.find(cq)
	if !ok {
		return "", "", false
	}
	return src, n, true
}

// rankReason merapikan alasan: spasi dirapikan, paling banyak
// rankReasonMaxWords kata dan rankReasonMaxRunes rune; yang lebih panjang
// dipotong lalu diberi "…".
func rankReason(s string) string {
	words := strings.Fields(s)
	cut := len(words) > rankReasonMaxWords
	if cut {
		words = words[:rankReasonMaxWords]
	}
	out := strings.Join(words, " ")
	if utf8.RuneCountInString(out) > rankReasonMaxRunes {
		out = strings.TrimSpace(string([]rune(out)[:rankReasonMaxRunes-1]))
		cut = true
	}
	if cut && out != "" {
		out += "…"
	}
	return out
}

func CheckSlot(raw []ai.RankItem, job RankJob) ([]RankEntry, RankStats) {
	before := job.Before
	if before == "" {
		before = job.End
	}
	cands := slices.Clone(job.Cands)
	visual := make(map[int64]bool)
	for i, c := range cands {
		if c.Text == "" && c.Opening != "" {
			cands[i].Text = c.Opening
			visual[c.ClipID] = true
		}
	}
	entries, stats := CheckRank(raw, before, cands)
	for i, e := range entries {
		entries[i].VisualA = job.Before == "" && job.End != ""
		entries[i].VisualB = visual[e.ClipID]
	}
	return entries, stats
}

// CheckRank memvalidasi jawaban mentah AI terhadap kandidat yang dikirim
// (indeks i = "K{i+1}"). before dan Text kandidat adalah teks PERSIS yang
// dikirim ke AI (RankJob.Before, RankCand.Text), jadi kutipan dari bagian
// yang tidak dikirim tidak lolos. Aturan:
//  1. id: TrimSpace, ToUpper, harus berbentuk K1..Kn; selain itu dibuang
//     (Unknown). id yang sudah muncul dibuang (Duplicate); yang pertama menang.
//  2. nilai: TrimSpace + ToLower. Selain kuat|cukup|lemah menjadi cukup
//     dan dihitung sebagai penurunan.
//  3. kutipan diverifikasi lewat rankQuote. Untuk kuat dan lemah, kutipan_a
//     dan kutipan_b yang norm-nya sama dianggap tidak terverifikasi.
//     - kuat: kutipan_a DAN kutipan_b wajib terverifikasi; gagal -> cukup.
//     - lemah: kutipan_b wajib terverifikasi; gagal -> cukup. kutipan_a
//     opsional; bila tidak terverifikasi dikosongkan saja.
//     - cukup: kutipan yang tidak terverifikasi dikosongkan.
//     Setiap penurunan: Diturunkan=true, kedua kutipan dan Alasan
//     dikosongkan (alasan tanpa bukti tidak ditampilkan).
//  4. alasan: lihat rankReason.
//  5. Hasil diurutkan stabil kuat, cukup, lemah (urutan AI dipertahankan di
//     dalam nilai yang sama).
//  6. Kandidat yang tidak disebut ditambahkan di akhir, urut ClipID, dengan
//     nilai tak_dinilai (Missing).
//
// Hasilnya tidak pernah nil, supaya JSON-nya "[]".
func CheckRank(raw []ai.RankItem, before string, cands []RankCand) ([]RankEntry, RankStats) {
	st := RankStats{Returned: len(raw)}
	hb := newHaystack(before)
	hc := make([]*haystack, len(cands))
	candHay := func(i int) haystack {
		if hc[i] == nil {
			h := newHaystack(cands[i].Text)
			hc[i] = &h
		}
		return *hc[i]
	}

	out := []RankEntry{}
	used := make([]bool, len(cands))
	for _, it := range raw {
		i, ok := rankIndex(it.ID, len(cands))
		if !ok {
			st.Unknown++
			continue
		}
		if used[i] {
			st.Duplicate++
			continue
		}
		used[i] = true

		e := RankEntry{ClipID: cands[i].ClipID, Nilai: strings.ToLower(strings.TrimSpace(it.Nilai))}
		qa, na, okA := rankQuote(hb, it.KutipanA)
		qb, nb, okB := rankQuote(candHay(i), it.KutipanB)
		if (e.Nilai == NilaiKuat || e.Nilai == NilaiLemah) && okA && okB && na == nb {
			// Bukti yang mengulang dirinya sendiri tidak membuktikan apa pun.
			okA, okB = false, false
		}
		down := false
		switch e.Nilai {
		case NilaiKuat:
			down = !okA || !okB
		case NilaiLemah:
			down = !okB
		case NilaiCukup:
		default:
			down = true
		}
		if down {
			st.Downgraded++
			e.Nilai, e.Diturunkan = NilaiCukup, true
		} else {
			if okA {
				e.KutipanA = qa
			}
			if okB {
				e.KutipanB = qb
			}
			e.Alasan = rankReason(it.Alasan)
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b RankEntry) int { return nilaiOrder(a.Nilai) - nilaiOrder(b.Nilai) })

	var missing []RankEntry
	for i, c := range cands {
		if !used[i] {
			missing = append(missing, RankEntry{ClipID: c.ClipID, Nilai: NilaiTakDinilai, Alasan: missingReason})
		}
	}
	slices.SortStableFunc(missing, func(a, b RankEntry) int { return cmp.Compare(a.ClipID, b.ClipID) })
	st.Missing = len(missing)
	return append(out, missing...), st
}

// DecodeRank membaca slot_ranks.result. ok bernilai false bila JSON rusak
// atau bukan array; pemanggil memperlakukannya seperti belum diurutkan.
func DecodeRank(s string) (entries []RankEntry, ok bool) {
	if err := json.Unmarshal([]byte(s), &entries); err != nil || entries == nil {
		return nil, false
	}
	return entries, true
}

// RankBefore adalah bagian AKHIR teks utuh klip asal, maksimal
// rankBeforeRunes rune, dipotong di batas spasi (tanpa penanda "…"). Bila
// tidak ada spasi dalam cutSearchRunes rune dari titik potong, teks
// dipotong tepat di batasnya.
func RankBefore(full string) string {
	if utf8.RuneCountInString(full) <= rankBeforeRunes {
		return full
	}
	r := []rune(full)
	start := len(r) - rankBeforeRunes
	// Mulai tepat sesudah spasi pertama di sekitar titik potong, kecuali
	// titik potong sudah jatuh tepat sesudah spasi.
	if r[start-1] != ' ' {
		for j := start; j < len(r) && j < len(r)-rankBeforeRunes+cutSearchRunes; j++ {
			if r[j] == ' ' {
				start = j + 1
				break
			}
		}
	}
	return strings.TrimSpace(string(r[start:]))
}

// RankOpening adalah bagian AWAL teks utuh kandidat, maksimal
// rankOpeningRunes rune, dipotong di batas spasi (tanpa penanda "…"). Bila
// tidak ada spasi dalam cutSearchRunes rune dari titik potong, teks
// dipotong tepat di batasnya.
func RankOpening(full string) string {
	if utf8.RuneCountInString(full) <= rankOpeningRunes {
		return full
	}
	r := []rune(full)
	end := rankOpeningRunes
	// Berhenti tepat sebelum spasi terakhir di sekitar titik potong; bila
	// rune sesudah titik potong sudah spasi, kata terakhir utuh.
	for i := rankOpeningRunes; i > 0 && i > rankOpeningRunes-cutSearchRunes; i-- {
		if r[i] == ' ' {
			end = i
			break
		}
	}
	return strings.TrimSpace(string(r[:end]))
}
