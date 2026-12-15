// Package score adalah satu sumber kebenaran penilaian AI sambungan klip:
// turunan pasangan dari kombinasi klip, teks yang dikirim ke AI, kunci
// input, verifikasi kutipan, serta rumus skor dan label. Paket ini juga
// memvalidasi urutan lanjutan (RankSlot) dan menggabungkan keduanya per
// kombinasi. Dipakai oleh API (tampilan)
// dan worker (antrian penilaian), jadi aturannya tidak ditulis dua kali.
//
// AI hanya mengembalikan kode masalah dan kutipan. Paket ini membuang
// kutipan yang tidak terbukti ada di teks, lalu menghitung skor dari bobot
// kode saat data dibaca, sehingga bobot dan ambang bisa diubah tanpa
// memanggil AI lagi.
package score

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

// Label penilaian satu pasangan atau satu output.
const (
	StateGood     = "good"     // Cocok: AI tidak menemukan masalah yang terbukti
	StateUnsure   = "unsure"   // Cek dulu
	StateBad      = "bad"      // Tidak cocok
	StatePending  = "pending"  // menunggu klip, transkrip, atau AI
	StateFailed   = "failed"   // penilaian AI gagal untuk pasangan ini
	StateUnscored = "unscored" // tidak bisa dinilai (tanpa ucapan, transkrip gagal, dst.)
)

const (
	// maxTextRunes adalah panjang teks klip (dalam rune) yang dikirim utuh ke
	// AI. Teks yang lebih panjang dipotong: paling banyak textEdgeRunes awal
	// + " … " + paling banyak textEdgeRunes akhir.
	maxTextRunes  = 2000
	textEdgeRunes = 1000
	// cutSearchRunes adalah jarak terjauh (dalam rune) titik potong boleh
	// digeser ke dalam supaya jatuh di spasi, bukan di tengah kata. Bila
	// tidak ada spasi sedekat itu (mis. teks tanpa spasi), teks dipotong
	// tepat di textEdgeRunes.
	cutSearchRunes = 100
	// maxIssues membatasi jumlah masalah mentah yang diperiksa per pasangan.
	maxIssues = 20
	// minQuoteRunes dan maxQuoteRunes membatasi panjang kutipan setelah
	// dinormalisasi.
	minQuoteRunes = 2
	maxQuoteRunes = 300
	// maxRawQuoteRunes membatasi panjang kutipan mentah dari AI sebelum
	// diproses, supaya jawaban AI yang rusak (mis. ratusan ribu tanda baca
	// di dalam kutipan) tidak ikut diproses atau tersimpan. Batasnya lebih
	// longgar dari maxQuoteRunes karena tanda baca dan spasi baru hilang
	// setelah dinormalisasi.
	maxRawQuoteRunes = 2 * maxQuoteRunes
)

// clipMarker menggantikan bagian tengah teks yang dibuang clipText.
const clipMarker = " … "

// Pair adalah dua klip yang sambungannya dinilai.
type Pair struct {
	From, To int64
	Kind     ai.PairKind
}

// ID adalah kunci pasangan di JSON ("from-to").
func (p Pair) ID() string { return strconv.FormatInt(p.From, 10) + "-" + strconv.FormatInt(p.To, 10) }

// Issue adalah masalah yang kutipannya sudah terbukti ada di teks.
// Disimpan sebagai JSON di pair_scores.issues.
type Issue struct {
	Code   string `json:"code"`
	QuoteA string `json:"quote_a,omitempty"`
	QuoteB string `json:"quote_b,omitempty"`
}

// Pairs menurunkan pasangan yang dinilai dari satu output: setiap dua klip
// yang diputar berurutan (sambung), ditambah hook…CTA (fakta) bila output
// memakai tiga segmen. Urutannya sambungan dulu, lalu fakta.
func Pairs(o store.Output) []Pair { return PairsOf(o.ClipIDs()) }

// PairsOf adalah Pairs untuk daftar id klip berurutan (urutan putar), mis.
// ComboRef.ClipIDs.
func PairsOf(ids []int64) []Pair {
	var pairs []Pair
	for i := 0; i+1 < len(ids); i++ {
		pairs = append(pairs, Pair{From: ids[i], To: ids[i+1], Kind: ai.PairSambung})
	}
	if len(ids) == 3 {
		pairs = append(pairs, Pair{From: ids[0], To: ids[2], Kind: ai.PairFakta})
	}
	return pairs
}

// Text adalah teks klip yang dikirim ke AI: fullText, lalu dipotong bila
// lebih dari 2000 rune menjadi paling banyak 1000 rune awal + " … " +
// paling banyak 1000 rune akhir. Titik potong digeser ke spasi terdekat
// supaya tidak ada kata yang terbelah. Status transkrip tidak diperiksa di
// sini.
func Text(c store.Clip) string { return clipText(fullText(c)) }

// fullText menggabungkan transkrip klip menjadi satu baris dengan spasi yang
// dirapikan, tanpa dipotong. Kunci input dihitung dari teks ini.
func fullText(c store.Clip) string {
	parts := make([]string, 0, len(c.TranscriptSegments))
	for _, seg := range c.TranscriptSegments {
		parts = append(parts, seg.Text)
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// clipText memotong s (hasil fullText) seperti dijelaskan di Text.
func clipText(s string) string {
	if utf8.RuneCountInString(s) <= maxTextRunes {
		return s
	}
	r := []rune(s)
	// Awal: berhenti tepat sebelum spasi terakhir di sekitar rune ke-1000.
	head := textEdgeRunes
	for i := textEdgeRunes; i > 0 && i > textEdgeRunes-cutSearchRunes; i-- {
		if r[i] == ' ' {
			head = i
			break
		}
	}
	// Akhir: mulai tepat sesudah spasi pertama di sekitar 1000 rune terakhir.
	tail := len(r) - textEdgeRunes
	for j := tail; j < len(r) && j < len(r)-textEdgeRunes+cutSearchRunes; j++ {
		if r[j-1] == ' ' {
			tail = j
			break
		}
	}
	return string(r[:head]) + clipMarker + string(r[tail:])
}

// clipCuts mengembalikan posisi byte penanda potong (clipMarker) di s bila s
// berbentuk hasil clipText: sebelum dan sesudah penanda masing-masing ada
// textEdgeRunes-cutSearchRunes+1 … textEdgeRunes rune. Penanda itu bukan
// bagian dari ucapan; kata di kiri dan kanannya tidak bersebelahan di
// transkrip asli. Elipsis lain di transkrip tidak dianggap penanda, kecuali
// (sangat jarang) letak dan panjang teksnya persis sama dengan bentuk itu.
func clipCuts(s string) []int {
	const (
		lo          = textEdgeRunes - cutSearchRunes + 1
		hi          = textEdgeRunes
		markerRunes = 3 // utf8.RuneCountInString(clipMarker)
	)
	total := utf8.RuneCountInString(s)
	if total < 2*lo+markerRunes || total > 2*hi+markerRunes {
		return nil
	}
	var cuts []int
	for from := 0; ; {
		j := strings.Index(s[from:], clipMarker)
		if j < 0 {
			return cuts
		}
		p := from + j
		head := utf8.RuneCountInString(s[:p])
		if tail := total - head - markerRunes; lo <= head && head <= hi && lo <= tail && tail <= hi {
			cuts = append(cuts, p)
		}
		from = p + 1
	}
}

// Kelas rune dasar untuk norm. Peralihan huruf↔angka dianggap batas kata.
const (
	classLetter = iota + 1
	classDigit
)

// norm menormalisasi teks untuk kunci dan pencocokan kutipan: huruf kecil,
// selain huruf/angka jadi spasi, spasi dirapikan. Peralihan huruf↔angka juga
// menjadi batas kata ("Rp99.000" → "rp 99 000"), supaya kutipan harga dan
// angka tidak gagal hanya karena spasi. Tanda diakritik gabungan (kategori
// Unicode M) dianggap bagian dari huruf atau angka di depannya supaya kata
// dalam aksara seperti Devanagari atau Thai tidak terpecah; tanda gabungan
// yang berdiri sendiri (mis. U+FE0F sesudah emoji) dibuang.
func norm(s string) string { return normalize(s, nil) }

// normMap adalah peta dari posisi byte di hasil norm ke teks sumber:
// byte ke-i hasil norm berasal dari s[start[i]:end[i]]. Untuk spasi yang
// disisipkan, start dan end sama.
type normMap struct {
	start, end []int
}

// normalize menjalankan norm; bila m tidak nil, peta posisinya ikut diisi.
func normalize(s string, m *normMap) string {
	var b strings.Builder
	b.Grow(len(s))
	gap := false
	prev := 0 // kelas rune dasar terakhir yang ditulis
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		cls := 0
		switch {
		case unicode.IsLetter(r):
			cls = classLetter
		case unicode.IsDigit(r):
			cls = classDigit
		case unicode.Is(unicode.M, r) && !gap && b.Len() > 0:
			// Menempel pada huruf, angka, atau tanda gabungan sebelumnya.
			cls = prev
		}
		if cls == 0 {
			gap = true
			i += w
			continue
		}
		if b.Len() > 0 && (gap || cls != prev) {
			b.WriteByte(' ')
			if m != nil {
				m.start = append(m.start, i)
				m.end = append(m.end, i)
			}
		}
		gap, prev = false, cls
		n := b.Len()
		b.WriteRune(unicode.ToLower(r))
		if m != nil {
			for range b.Len() - n {
				m.start = append(m.start, i)
				m.end = append(m.end, i+w)
			}
		}
		i += w
	}
	return b.String()
}

// Key menghitung kunci input; berubah bila versi, jenis, atau isi teks berubah.
// Perbedaan huruf besar, tanda baca, atau spasi tidak mengubah kunci. a dan b
// adalah teks utuh klip (sebelum dipotong Text), supaya titik potong tidak
// ikut menentukan kunci.
func Key(version string, kind ai.PairKind, a, b string) string {
	return keyOf(version, kind, norm(a), norm(b))
}

// keyOf adalah Key untuk teks yang sudah dinormalisasi.
func keyOf(version string, kind ai.PairKind, na, nb string) string {
	sum := sha256.Sum256([]byte(version + "\x00" + string(kind) + "\x00" + na + "\x00" + nb))
	return hex.EncodeToString(sum[:])
}

// codeDef adalah aturan satu kode masalah.
type codeDef struct {
	title       string // judul untuk alasan yang tampil di UI
	weight      int    // pengurang skor
	heavy       bool   // selalu "Tidak cocok"
	sambungOnly bool   // hanya berlaku untuk jenis sambung
	needA       bool   // kutipan_a wajib dan harus terbukti di teks A
	needB       bool   // kutipan_b wajib dan harus terbukti di teks B
	distinct    bool   // kutipan A dan B tidak boleh sama
}

// codes adalah daftar kode masalah yang dikenali. Prompt di ai.PairSystemPrompt
// menulis kode yang sama (dijaga oleh tes). Mengubah kode, kewajiban kutipan,
// atau aturan Check harus disertai kenaikan ai.PairPromptVersion; mengubah
// bobot atau judul tidak perlu.
var codes = map[string]codeDef{
	"visual_putus":       {title: "Sambungan visual perlu dicek (deskripsi AI)", weight: 25, sambungOnly: true, needA: true, needB: true, distinct: true},
	"produk_beda":        {title: "Produk berbeda", weight: 100, heavy: true, needA: true, needB: true, distinct: true},
	"fakta_bertentangan": {title: "Fakta bertentangan", weight: 100, heavy: true, needA: true, needB: true, distinct: true},
	"rujukan_hilang":     {title: "Merujuk hal yang belum disebut", weight: 45, sambungOnly: true, needB: true},
	"janji_tak_terjawab": {title: "Janji pembuka tidak dilanjutkan", weight: 35, sambungOnly: true, needA: true},
	"pembuka_ganda":      {title: "Pembukaan dobel", weight: 25, sambungOnly: true, needB: true},
	"penutup_dini":       {title: "Sudah menutup sebelum selesai", weight: 25, sambungOnly: true, needA: true},
	"pengulangan":        {title: "Kalimat diulang", weight: 25, sambungOnly: true, needA: true, needB: true},
}

// canonCode merapikan kode masalah dari AI sebelum dicocokkan dengan codes:
// huruf kecil, tanda jenis yang ikut tersalin dari daftar kode di prompt
// dibuang (mis. "produk_beda [semua]" atau "pembuka_ganda (sambung)"), begitu
// pula penjelasan sesudah titik dua, dan spasi atau tanda hubung disamakan
// dengan garis bawah ("produk beda", "produk-beda" -> "produk_beda").
func canonCode(s string) string {
	s = strings.ToLower(s)
	if i := strings.IndexAny(s, "[(:"); i >= 0 {
		s = s[:i]
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '_' || r == '-' || r == '`' || r == '"' || r == '\'' || unicode.IsSpace(r)
	})
	return strings.Join(parts, "_")
}

// Check memverifikasi jawaban mentah AI untuk pasangan berteks a dan b, lalu
// mengembalikan masalah yang lolos. Yang dibuang: kode tidak dikenal, kode
// khusus sambung pada jenis fakta, kode yang sudah dipakai, kutipan wajib
// yang tidak terbukti ada di teks pada batas kata (atau hanya cocok bila
// melintasi penanda potong " … " dari Text), dan kutipan A dan B yang
// sama untuk kode yang mewajibkan keduanya berbeda. Kutipan yang tidak
// diminta kode itu dikosongkan. Kutipan yang disimpan adalah potongan asli
// teks a/b yang cocok, bukan tulisan AI. Hasilnya tidak pernah nil, supaya
// JSON-nya "[]".
func Check(kind ai.PairKind, raw []ai.PairIssue, a, b string) []Issue {
	return CheckPair(ai.PairInput{Kind: kind, A: a, B: b}, raw)
}

func CheckPair(in ai.PairInput, raw []ai.PairIssue) []Issue {
	kind, a, b := in.Kind, in.A, in.B
	ha, hb := newHaystack(a), newHaystack(b)
	out := []Issue{}
	used := map[string]bool{}
	for _, r := range raw[:min(len(raw), maxIssues)] {
		code := canonCode(r.Code)
		if (a == "" || b == "") && in.EndA != "" && in.StartB != "" && code != "visual_putus" {
			continue
		}
		def, ok := codes[code]
		if !ok || (def.sambungOnly && kind != ai.PairSambung) || used[code] {
			continue
		}
		qa, qb := cleanQuote(r.QuoteA), cleanQuote(r.QuoteB)
		left, right := ha, hb
		if code == "visual_putus" {
			if in.EndA == "" || in.StartB == "" || len(strings.Fields(norm(qa))) < 2 || len(strings.Fields(norm(qb))) < 2 {
				continue
			}
			left, right = newHaystack(in.EndA), newHaystack(in.StartB)
		}
		is := Issue{Code: code}
		if def.needA {
			if is.QuoteA, ok = left.find(qa); !ok {
				continue
			}
		}
		if def.needB {
			if is.QuoteB, ok = right.find(qb); !ok {
				continue
			}
		}
		if def.distinct && norm(qa) == norm(qb) {
			continue
		}
		used[code] = true
		out = append(out, is)
	}
	return out
}

// cleanQuote memangkas kutipan mentah AI menjadi paling banyak
// maxRawQuoteRunes rune, lalu merapikan spasinya (termasuk trim) seperti
// teks yang dikirim lewat Text.
func cleanQuote(q string) string {
	n := 0
	for i := range q {
		if n == maxRawQuoteRunes {
			q = q[:i]
			break
		}
		n++
	}
	return strings.Join(strings.Fields(q), " ")
}

// haystack adalah teks satu sisi pasangan yang siap dicari kutipannya.
type haystack struct {
	src  string
	norm string // " " + norm(src) + " "
	m    normMap
	// cuts adalah posisi byte di norm tempat penanda potong clipText berada
	// (lihat clipCuts). Kutipan tidak boleh melintasinya.
	cuts []int
}

func newHaystack(s string) haystack {
	h := haystack{src: s}
	h.norm = " " + normalize(s, &h.m) + " "
	for _, p := range clipCuts(s) {
		// norm bersifat mengalir: hasil untuk s[:p] sama dengan awalan hasil
		// untuk s, jadi panjangnya adalah posisi batas di norm(s).
		h.cuts = append(h.cuts, 1+len(norm(s[:p])))
	}
	return h
}

// find mencari kutipan q dan mengembalikan potongan asli teks yang cocok.
// Kutipan harus cocok pada batas kata, sehingga potongan kata ("ser" pada
// "serum") tidak dianggap terbukti, dan tidak boleh melintasi penanda potong
// clipText karena kata di kedua sisinya tidak bersebelahan di transkrip.
// Bila potongan aslinya tidak bisa dipetakan, q sendiri yang dikembalikan.
func (h haystack) find(q string) (string, bool) {
	nq := norm(q)
	n := utf8.RuneCountInString(nq)
	if n < minQuoteRunes || n > maxQuoteRunes {
		return "", false
	}
	needle := " " + nq + " "
	i := -1
	for from := 0; i < 0; {
		j := strings.Index(h.norm[from:], needle)
		if j < 0 {
			return "", false
		}
		if !h.crossesCut(from+j+1, from+j+1+len(nq)) {
			i = from + j
		}
		// Kecocokan berikutnya boleh berbagi spasi pembatas dengan yang ini.
		from += j + 1
	}
	// Karena h.norm diawali satu spasi, kutipan yang cocok menempati byte
	// i … i+len(nq)-1 pada hasil norm(src).
	first, last := i, i+len(nq)-1
	if last >= len(h.m.start) {
		return q, true
	}
	s, e := h.m.start[first], h.m.end[last]
	if s >= e || e > len(h.src) {
		return q, true
	}
	s, e = widen(h.src, s, e)
	if orig := strings.Join(strings.Fields(h.src[s:e]), " "); orig != "" {
		return orig, true
	}
	return q, true
}

// crossesCut melaporkan apakah h.norm[start:end] memuat penanda potong.
func (h haystack) crossesCut(start, end int) bool {
	for _, c := range h.cuts {
		if start < c && c < end {
			return true
		}
	}
	return false
}

// widen melebarkan potongan src[s:e] dengan simbol yang menempel di kedua
// ujungnya, misalnya "%" pada "20%", "$" pada "$5", atau emoji, supaya
// kutipan yang tampil tidak kehilangan maknanya. Tanda baca biasa (titik,
// koma, tanda tanya) dan simbol lain (panah, operator) tidak ikut.
func widen(src string, s, e int) (int, int) {
	for s > 0 {
		r, w := utf8.DecodeLastRuneInString(src[:s])
		if !attachedSymbol(r) {
			break
		}
		s -= w
	}
	for e < len(src) {
		r, w := utf8.DecodeRuneInString(src[e:])
		// Tanda gabungan sesudah simbol (mis. U+FE0F pada emoji) ikut.
		if !attachedSymbol(r) && !unicode.Is(unicode.M, r) {
			break
		}
		e += w
	}
	return s, e
}

// attachedSymbol: persen/permil, simbol mata uang (Sc), simbol lain seperti
// emoji dan "°" (So), serta pengubah warna kulit emoji. Simbol matematika
// (Sm: "→", "+", "=") dan aksen lepas (Sk: "^", "´") tidak termasuk.
func attachedSymbol(r rune) bool {
	switch {
	case r == '%' || r == '‰' || r == '‱':
		return true
	case r >= 0x1F3FB && r <= 0x1F3FF: // pengubah warna kulit emoji (Sk)
		return true
	}
	return unicode.In(r, unicode.Sc, unicode.So)
}

// Grade menghitung skor dan label dari masalah terverifikasi. Setiap masalah
// mengurangi skor sebesar bobot kodenya (kode yang sama di dua pasangan
// dihitung dua kali); kode yang tidak dikenal diabaikan.
//
//   - "bad" bila ada kode berat atau skor < 50;
//   - "unsure" bila skor < 80;
//   - "good" bila tidak keduanya.
func Grade(issues []Issue) (score int, state string) {
	penalty := 0
	heavy := false
	for _, is := range issues {
		def, ok := codes[is.Code]
		if !ok {
			continue
		}
		penalty += def.weight
		heavy = heavy || def.heavy
	}
	score = max(0, 100-penalty)
	switch {
	case heavy || score < 50:
		return score, StateBad
	case score < 80:
		return score, StateUnsure
	}
	return score, StateGood
}
