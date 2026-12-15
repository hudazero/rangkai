package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

// readTools adalah alat baca §6.4.
func readTools() []*tool {
	return []*tool{
		{
			name: "lihat_draf", kind: kindRead, generic: "Memeriksa susunan draf",
			desc:   "Lihat daftar draf tersimpan atau isi satu draf berdasarkan id, termasuk waktu sumber, lapisan, dan efek.",
			schema: `{"type":"object","properties":{"id":{"type":"integer","minimum":1}},"additionalProperties":false}`,
			read:   readDraft,
		},
		{
			name: "lihat_klip", kind: kindRead, generic: "Melihat data klip",
			desc: "Data klip termasuk deskripsi visual AI, gerak, perkiraan lintasan produk, kecocokan gambar dengan ucapan, nilai kreatif dan saran potong otomatis bila tersedia. Juga nama file, status, durasi, potongan, volume, suara, transkrip, tanda visual, duplikat, error dan pemakaian.",
			schema: `{"type":"object","properties":{
  "klip":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":10,
          "description":"Label klip, misalnya [\"H1\",\"B2\"]"}},
 "required":["klip"],"additionalProperties":false}`,
			label: clipLabel("Melihat data klip"),
			read:  readLihatKlip,
		},
		{
			name: "baca_transkrip", kind: kindRead, generic: "Membaca transkrip",
			desc: "Teks transkrip klip per baris, dengan nomor baris dan waktu mulai–selesai dalam detik relatif terhadap awal klip saat ini. Nomor baris dipakai oleh ubah_transkrip.",
			schema: `{"type":"object","properties":{
  "klip":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":6}},
 "required":["klip"],"additionalProperties":false}`,
			label: clipLabel("Membaca transkrip"),
			read:  readBacaTranskrip,
		},
		{
			name: "urutan_slot", kind: kindRead, generic: "Membaca urutan lanjutan",
			desc: "Urutan lanjutan AI untuk satu klip asal (Hook, atau Body bila ada CTA): kandidat berikutnya dengan nilai kuat/cukup/lemah/tak_dinilai, kutipan bukti, alasan, tanda diturunkan, dan konflik. Hanya untuk nilai dan urutan pasangan; bukan untuk isi transkrip, gambar, potongan, atau volume klip.",
			schema: `{"type":"object","properties":{"klip":{"type":"string","description":"Label klip asal, misalnya H2"}},
 "required":["klip"],"additionalProperties":false}`,
			label: clipLabel("Membaca urutan lanjutan"),
			read:  readUrutanSlot,
		},
		{
			name: "nilai_sambungan", kind: kindRead, generic: "Memeriksa sambungan",
			desc: "Hasil penilaian sambungan AI untuk pasangan klip. Pasangan berurutan (H→B, B→C, atau H→C bila tidak ada Body) adalah sambung; H dan C pada proyek tiga bagian adalah fakta.",
			schema: `{"type":"object","properties":{
  "pasangan":{"type":"array","minItems":1,"maxItems":10,"items":{
    "type":"object","properties":{"dari":{"type":"string"},"ke":{"type":"string"}},
    "required":["dari","ke"],"additionalProperties":false}}},
 "required":["pasangan"],"additionalProperties":false}`,
			label: labelSambungan,
			read:  readNilaiSambungan,
		},
		{
			name: "daftar_kombinasi", kind: kindRead, generic: "Membaca daftar kombinasi",
			desc: "Daftar kombinasi dalam urutan saran AI (atau urutan asli bila belum disusun/AI mati), dengan keadaan sambungan, skor, kecocokan, periksa sambungan, dan video yang sudah ada. Bisa difilter ke kombinasi yang memuat satu klip.",
			schema: `{"type":"object","properties":{
  "mulai":{"type":"integer","minimum":1,"default":1},
  "jumlah":{"type":"integer","minimum":1,"maximum":50,"default":20},
  "klip":{"type":"string","description":"Opsional: hanya kombinasi yang memuat klip ini"}},
 "additionalProperties":false}`,
			label: func(json.RawMessage) string { return "Membaca daftar kombinasi" },
			read:  readDaftarKombinasi,
		},
		{
			name: "lihat_output", kind: kindRead, generic: "Membaca daftar video",
			desc: "Daftar video hasil render: status, durasi, subtitle, pilihan (simpan/buang/belum), apakah usang, dan error.",
			schema: `{"type":"object","properties":{
  "status":{"type":"string","enum":["semua","antri","dirender","selesai","gagal"],"default":"semua"},
  "pilihan":{"type":"string","enum":["semua","simpan","buang","belum"],"default":"semua"},
  "mulai":{"type":"integer","minimum":1,"default":1},
  "jumlah":{"type":"integer","minimum":1,"maximum":50,"default":30}},
 "additionalProperties":false}`,
			label: func(json.RawMessage) string { return "Membaca daftar video" },
			read:  readLihatOutput,
		},
		{
			name: "periksa_tepi_klip", kind: kindRead, generic: "Mengukur awal hitam dan akhir beku",
			desc:   "Mengukur tepat berapa detik layar hitam di awal klip dan sejak detik keberapa gambar diam sampai akhir. Juga memberi tahu apakah ada ucapan di bagian itu. Pakai sebelum menjelaskan atau mengusulkan pembuangan tepi.",
			schema: `{"type":"object","properties":{"klip":{"type":"string"}},"required":["klip"],"additionalProperties":false}`,
			label:  clipLabel("Mengukur awal hitam dan akhir beku"),
			read:   readPeriksaTepi,
		},
		{
			name: "lihat_kartu_visual", kind: kindRead, generic: "Melihat kartu visual",
			desc:   "Melihat gambar kartu visual klip (4 cuplikan pada 12%, 37%, 62%, 87% durasi dalam satu gambar 2x2). Mahal. Pakai HANYA bila pengguna meminta pemeriksaan visual. Maksimal 2 per giliran.",
			schema: `{"type":"object","properties":{"klip":{"type":"string"}},"required":["klip"],"additionalProperties":false}`,
			label:  clipLabel("Melihat kartu visual"),
			read:   readKartuVisual,
		},
		{
			name: "lihat_frame", kind: kindRead, generic: "Melihat frame",
			desc:   "Lihat satu frame pada detik tertentu di klip hasil pemrosesan, dihitung dari 0 dan kurang dari durasi. Hanya untuk pemeriksaan visual yang diminta pengguna. Berbagi batas 2 gambar dengan lihat_kartu_visual.",
			schema: `{"type":"object","properties":{"klip":{"type":"string"},"detik":{"type":"number","minimum":0}},"required":["klip","detik"],"additionalProperties":false}`,
			label:  clipLabel("Melihat frame"),
			read:   readFrame,
		},
	}
}

func labelSambungan(raw json.RawMessage) string {
	var a struct {
		Pasangan []struct {
			Dari string `json:"dari"`
			Ke   string `json:"ke"`
		} `json:"pasangan"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Pasangan) == 0 {
		return ""
	}
	var items []string
	for _, p := range a.Pasangan {
		items = append(items, truncRunes(normRef(p.Dari), 12)+" → "+truncRunes(normRef(p.Ke), 12))
	}
	return "Memeriksa sambungan " + shortList(items)
}

// segIndex: H=0, B=1, C=2.
func segIndex(s store.Segment) int {
	switch s {
	case store.SegmentHook:
		return 0
	case store.SegmentBody:
		return 1
	}
	return 2
}

// combosUsing menghitung kombinasi rencana yang memuat klip.
func combosUsing(s *snapshot, id int64) int {
	n := 0
	for _, c := range s.planned {
		for _, x := range c.ClipIDs {
			if x == id {
				n++
				break
			}
		}
	}
	return n
}

// outputsUsing menghitung video yang memuat klip, per status.
func outputsUsing(s *snapshot, id int64) (int, map[string]int) {
	per := map[string]int{}
	n := 0
	for _, o := range s.outputs {
		for _, p := range []*int64{o.HookClipID, o.BodyClipID, o.CTAClipID} {
			if p != nil && *p == id {
				n++
				per[o.Status]++
				break
			}
		}
	}
	return n, per
}

func countWords(per map[string]int) string {
	var parts []string
	for _, st := range []string{store.OutputDone, store.OutputRendering, store.OutputQueued, store.OutputFailed} {
		if per[st] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", wordOutput(st), per[st]))
		}
	}
	return strings.Join(parts, ", ")
}

func segName(s store.Segment) string {
	switch s {
	case store.SegmentHook:
		return "Hook"
	case store.SegmentBody:
		return "Body"
	}
	return "CTA"
}

func yaTidak(b bool) string {
	if b {
		return "ya"
	}
	return "tidak"
}

func readLihatKlip(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Klip flexList `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return result{}, err
	}
	clips, err := resolveClips(tc.snap, a.Klip, 1, 10)
	if err != nil {
		return result{}, err
	}
	byID := tc.snap.byID()
	var blocks, sums []string
	for _, c := range clips {
		var b strings.Builder
		fmt.Fprintf(&b, "Klip %s (#%d), bagian %s posisi %d\n", c.Label, c.ID, segName(c.Segment), c.Position)
		fmt.Fprintf(&b, "nama file: %s\n", fileCell(c, 80))
		fmt.Fprintf(&b, "status: %s\n", wordClip(c.Status))
		ready := c.Status == store.ClipReady || c.Status == store.ClipFailed
		if ready && c.DurationSec > 0 {
			d := fmtSec(c.DurationSec)
			if c.SrcDuration > 0 {
				d += " (file asli " + fmtSec(c.SrcDuration) + ")"
			}
			fmt.Fprintf(&b, "durasi: %s\n", d)
		} else {
			b.WriteString("durasi: -\n")
		}
		manual := c.EditStart != nil || c.EditEnd != nil
		if manual {
			b.WriteString("pangkas otomatis: tidak berlaku (potongan manual)\n")
		} else {
			fmt.Fprintf(&b, "pangkas otomatis: awal %s, akhir %s\n", fmtSec(c.TrimStartSec), fmtSec(c.TrimEndSec))
		}
		if manual {
			st, en := "awal", "akhir"
			if c.EditStart != nil {
				st = fmtNum(*c.EditStart, 2)
			}
			if c.EditEnd != nil {
				en = fmtNum(*c.EditEnd, 2)
			}
			fmt.Fprintf(&b, "potongan manual: %s–%s dtk di file asli\n", st, en)
		} else {
			b.WriteString("potongan manual: tidak ada\n")
		}
		loud := "tidak terukur"
		if c.LoudnessLUFS != nil {
			loud = strings.Replace(fmtNum(*c.LoudnessLUFS, 1), "-", "−", 1) + " LUFS"
		}
		fmt.Fprintf(&b, "volume tambahan: %s (kenyaringan asli %s)\n", fmtDB(c.EditGainDB), loud)
		fmt.Fprintf(&b, "suara: %s\n", map[bool]string{true: "ada", false: "tidak ada"}[c.HasAudio])
		tr := wordTranscript(c.TranscriptStatus)
		if c.TranscriptStatus == store.TranscriptDone {
			tr += fmt.Sprintf(", %d baris, diedit manual: %s", len(c.TranscriptSegments), yaTidak(c.TranscriptEdited))
		}
		fmt.Fprintf(&b, "transkrip: %s\n", tr)
		if c.TranscriptError != "" {
			fmt.Fprintf(&b, "error transkrip: %s\n", wrapData("error transkrip "+c.Label, c.TranscriptError, 300))
		}
		if c.VisualChecked {
			fmt.Fprintf(&b, "tanda visual: awal hitam: %s; akhir beku: %s; kartu: %s\n",
				yaTidak(c.BlackStart), yaTidak(c.FrozenEnd), map[bool]string{true: "ada", false: "tidak ada"}[c.HasCard])
		} else {
			b.WriteString("tanda visual: belum diperiksa\n")
		}
		if c.VisualError != "" {
			fmt.Fprintf(&b, "error visual: %s\n", wrapData("error visual "+c.Label, c.VisualError, 300))
		}
		if v, ok := score.Visual(c, tc.r.d.ScoreVersion); ok {
			var review score.Review
			var cached bool
			if tc.snap.sum != nil {
				review, cached = tc.snap.sum.Reviews[c.ID]
			}
			if !cached {
				review = v.Review(c)
			}
			review.Sync = review.Sync[:min(len(review.Sync), 5)]
			if review.Motion != nil {
				m := *review.Motion
				m.Product = m.Product[:min(len(m.Product), 5)]
				review.Motion = &m
			}
			raw, err := json.Marshal(review)
			if err != nil {
				return result{}, err
			}
			v.Samples, v.Creative = nil, nil
			description, err := json.Marshal(v.Visual)
			if err != nil {
				return result{}, err
			}
			fmt.Fprintf(&b, "deskripsi AI dari sampel gambar: %s\n", wrapData("visual "+c.Label, string(description), 1800))
			fmt.Fprintf(&b, "analisis (detik klip, hingga 5 lintasan dan 5 penyebutan pertama): %s\n", wrapData("analisis "+c.Label, string(raw), 2300))
		}
		dup := "-"
		if c.DuplicateOf != nil {
			dup = fmt.Sprintf("#%d", *c.DuplicateOf)
			if o, ok := byID[*c.DuplicateOf]; ok {
				dup = o.Label
			}
		}
		fmt.Fprintf(&b, "duplikat dari: %s\n", dup)
		var alike []string
		for _, l := range tc.snap.similar {
			if l.A == c.ID {
				alike = append(alike, fmt.Sprintf("%s (%s)", byID[l.B].Label, l.Basis))
			} else if l.B == c.ID {
				alike = append(alike, fmt.Sprintf("%s (%s)", byID[l.A].Label, l.Basis))
			}
		}
		fmt.Fprintf(&b, "mirip dengan: %s\n", cmp.Or(strings.Join(alike, ", "), "-"))
		errText := "-"
		if c.Error != "" {
			errText = wrapData("error "+c.Label, c.Error, 300)
		}
		fmt.Fprintf(&b, "error: %s\n", errText)
		n, per := outputsUsing(tc.snap, c.ID)
		used := fmt.Sprintf("dipakai: %d kombinasi; %d video", combosUsing(tc.snap, c.ID), n)
		if n > 0 {
			used += " (" + countWords(per) + ")"
		}
		b.WriteString(used)
		blocks = append(blocks, b.String())

		s := c.Label + ": " + wordClip(c.Status)
		if c.Status == store.ClipReady {
			s += ", " + fmtSec(c.DurationSec)
		}
		s += ", transkrip " + wordTranscript(c.TranscriptStatus)
		if c.TranscriptStatus == store.TranscriptDone {
			s += fmt.Sprintf(" (%d baris)", len(c.TranscriptSegments))
		}
		if c.BlackStart {
			s += ", awal hitam"
		}
		if c.FrozenEnd {
			s += ", akhir beku"
		}
		sums = append(sums, s)
	}
	return result{OK: true, Text: strings.Join(blocks, "\n\n"), Summary: strings.Join(sums, "; ") + "."}, nil
}

func readBacaTranskrip(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Klip flexList `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return result{}, err
	}
	clips, err := resolveClips(tc.snap, a.Klip, 1, 6)
	if err != nil {
		return result{}, err
	}
	limit := 3000
	if len(clips) == 1 {
		limit = 10000
	}
	var blocks, sums []string
	for _, c := range clips {
		if c.TranscriptStatus != store.TranscriptDone {
			var line string
			switch {
			case !tc.snap.sttOn && (c.TranscriptStatus == store.TranscriptNone || c.TranscriptStatus == ""):
				line = "Transkrip otomatis tidak aktif di server ini."
			case c.TranscriptStatus == store.TranscriptFailed:
				line = fmt.Sprintf("Transkrip %s: gagal. %s", c.Label, wrapData("error transkrip "+c.Label, c.TranscriptError, 300))
			case c.TranscriptStatus == store.TranscriptQueued || c.TranscriptStatus == store.TranscriptProcessing:
				line = fmt.Sprintf("Transkrip %s: %s (belum ada teks).", c.Label, wordTranscript(c.TranscriptStatus))
			default:
				line = fmt.Sprintf("Transkrip %s: %s.", c.Label, wordTranscript(c.TranscriptStatus))
			}
			blocks = append(blocks, line)
			sums = append(sums, fmt.Sprintf("Transkrip %s: %s", c.Label, wordTranscript(c.TranscriptStatus)))
			continue
		}
		var b strings.Builder
		lang := c.TranscriptLang
		if lang == "" {
			lang = "-"
		}
		fmt.Fprintf(&b, "Transkrip %s: ada, bahasa %s, diedit manual: %s, %d baris. Durasi klip %s.\n",
			c.Label, sanitize(lang, 10), yaTidak(c.TranscriptEdited), len(c.TranscriptSegments), fmtSec(c.DurationSec))
		var lines []string
		used := 0
		for i, seg := range c.TranscriptSegments {
			l := fmt.Sprintf("%d [%s–%s] %s", i+1, fmtNum(seg.Start, 2), fmtNum(seg.End, 2), sanitize(seg.Text, 500))
			n := utf8.RuneCountInString(l) + 1
			if used+n > limit {
				lines = append(lines, fmt.Sprintf("… (%d baris lain; minta klip ini saja untuk melihat semuanya)",
					len(c.TranscriptSegments)-i))
				break
			}
			used += n
			lines = append(lines, l)
		}
		fmt.Fprintf(&b, "<data sumber=\"transkrip %s\">\n%s\n</data>", c.Label, strings.Join(lines, "\n"))
		blocks = append(blocks, b.String())
		sums = append(sums, fmt.Sprintf("Transkrip %s: %d baris", c.Label, len(c.TranscriptSegments)))
	}
	return result{OK: true, Text: strings.Join(blocks, "\n\n"), Summary: strings.Join(sums, "; ") + "."}, nil
}

// noSumReason menjelaskan mengapa penilaian AI belum ada.
func noSumReason(s *snapshot) string {
	if !s.scoreOn {
		return "penilaian AI mati di server ini"
	}
	return "proyek belum disusun (susun_kombinasi)"
}

func readUrutanSlot(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Klip string `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return result{}, err
	}
	if strings.TrimSpace(a.Klip) == "" {
		return result{}, argErr("Isi klip (label klip asal, misalnya H2).")
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return result{}, err
	}
	if c.Segment == store.SegmentCTA {
		return result{}, argErr("CTA adalah bagian terakhir, jadi tidak punya urutan lanjutan. Pakai nilai_sambungan untuk pasangan yang berakhir di CTA.")
	}
	if c.Segment == store.SegmentBody {
		hasCTA := false
		for _, x := range tc.snap.clips {
			if x.Segment == store.SegmentCTA {
				hasCTA = true
			}
		}
		if !hasCTA {
			return result{}, argErr("Proyek tidak punya CTA, jadi %s tidak punya urutan lanjutan.", c.Label)
		}
	}
	sum := tc.snap.sum
	if sum == nil {
		t := "Belum ada urutan lanjutan: " + noSumReason(tc.snap) + "."
		return result{OK: true, Text: t}, nil
	}
	var slot *score.SlotView
	for i := range sum.Slots {
		if sum.Slots[i].ClipID == c.ID {
			slot = &sum.Slots[i]
		}
	}
	if slot == nil {
		t := c.Label + " tidak ikut rencana kombinasi (gagal atau duplikat)."
		return result{OK: true, Text: t}, nil
	}
	next := "Body"
	if slot.NextSegment == string(store.SegmentCTA) {
		next = "CTA"
	}
	note := "-"
	if slot.Note != "" {
		note = wrapData("catatan urutan "+c.Label, slot.Note, 300)
	}
	head := fmt.Sprintf("Urutan lanjutan %s → kandidat %s: %s", c.Label, next, wordSlot(slot.State))
	if slot.State != score.StateRanked {
		return result{OK: true, Text: head + "\ncatatan: " + note, Summary: "Urutan " + c.Label + ": " + wordSlot(slot.State) + "."}, nil
	}
	var lines, sums []string
	for i, it := range slot.Items {
		l := fmt.Sprintf("%d. %s %s", i+1, it.Label, it.Nilai)
		if it.Konflik {
			l += ", konflik"
		}
		if it.Diturunkan {
			l += " (diturunkan: bukti tidak ditemukan)"
		}
		l += "."
		if it.KutipanA != "" {
			if it.VisualA {
				l += " visual asal: " + sanitize(it.KutipanA, 120)
			} else {
				l += " bukti asal «" + sanitize(it.KutipanA, 120) + "»"
			}
		}
		if it.KutipanB != "" {
			if it.VisualB {
				l += " visual kandidat: " + sanitize(it.KutipanB, 120)
			} else {
				l += " bukti kandidat «" + sanitize(it.KutipanB, 120) + "»"
			}
		}
		if it.KutipanA != "" || it.KutipanB != "" {
			l += "."
		}
		if it.Alasan != "" {
			l += " alasan: " + sanitize(it.Alasan, 200) + "."
		}
		lines = append(lines, l)
		sums = append(sums, it.Label+" "+it.Nilai)
	}
	text := head + "\n<data sumber=\"urutan lanjutan " + c.Label + "\">\n" + strings.Join(lines, "\n") + "\n</data>\ncatatan: " + note
	return result{OK: true, Text: text, Summary: "Urutan " + c.Label + ": " + strings.Join(sums, ", ") + "."}, nil
}

func readNilaiSambungan(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Pasangan []struct {
			Dari string `json:"dari"`
			Ke   string `json:"ke"`
		} `json:"pasangan"`
	}
	if err := decodeArgs(raw, &a, []string{"pasangan"}); err != nil {
		return result{}, err
	}
	if len(a.Pasangan) == 0 {
		return result{}, argErr("Isi pasangan, misalnya [{\"dari\":\"H1\",\"ke\":\"B2\"}].")
	}
	if len(a.Pasangan) > 10 {
		return result{}, argErr("Paling banyak 10 pasangan sekali panggil.")
	}
	var lines, sums []string
	for _, p := range a.Pasangan {
		from, err := resolveClip(tc.snap, p.Dari)
		if err != nil {
			return result{}, err
		}
		to, err := resolveClip(tc.snap, p.Ke)
		if err != nil {
			return result{}, err
		}
		if from.ID == to.ID || from.Segment == to.Segment {
			return result{}, argErr("Pasangan %s → %s harus dari dua bagian berbeda.", from.Label, to.Label)
		}
		if segIndex(from.Segment) > segIndex(to.Segment) {
			return result{}, argErr("Pasangan %s → %s terbalik; tulis dari bagian awal ke bagian akhir.", from.Label, to.Label)
		}
		if tc.snap.sum == nil {
			lines = append(lines, fmt.Sprintf("%s → %s: belum ada penilaian: %s.", from.Label, to.Label, noSumReason(tc.snap)))
			continue
		}
		var pv *score.PairView
		for _, v := range tc.snap.sum.Pairs {
			if v.Label == from.Label+" → "+to.Label || v.Label == from.Label+" … "+to.Label {
				v := v
				pv = &v
				break
			}
		}
		if pv == nil {
			lines = append(lines, fmt.Sprintf("%s → %s: tidak ada penilaian (pasangan ini tidak muncul di kombinasi yang direncanakan).", from.Label, to.Label))
			continue
		}
		l := fmt.Sprintf("%s (%s): %s", pv.Label, pv.Kind, wordPair(pv.State))
		if pv.VisualOnly {
			l += ", transkrip tidak lengkap, hanya bukti visual yang bisa dinilai"
		}
		sc := ""
		if pv.Score != nil {
			l += fmt.Sprintf(", skor %d", *pv.Score)
			sc = fmt.Sprintf(" (%d)", *pv.Score)
		}
		l += "."
		switch {
		case pv.State == score.StatePending || pv.State == score.StateFailed || pv.State == score.StateUnscored:
			if pv.Note != "" {
				l += " " + wrapData("catatan "+pv.Label, pv.Note, 300)
			}
		case len(pv.Reasons) == 0:
			l += " masalah: tidak ada."
		default:
			var rs []string
			for _, r := range pv.Reasons {
				rs = append(rs, "- "+sanitize(r, 300))
			}
			l += " masalah:\n<data sumber=\"penilaian " + pv.Label + "\">\n" + strings.Join(rs, "\n") + "\n</data>"
		}
		lines = append(lines, l)
		sums = append(sums, pv.Label+" "+wordPair(pv.State)+sc)
	}
	sum := strings.Join(sums, "; ")
	if sum == "" {
		sum = "Tidak ada penilaian."
	} else {
		sum += "."
	}
	return result{OK: true, Text: strings.Join(lines, "\n"), Summary: sum}, nil
}

func readDaftarKombinasi(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Mulai  flexNum `json:"mulai"`
		Jumlah flexNum `json:"jumlah"`
		Klip   string  `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"jumlah", "klip", "mulai"}); err != nil {
		return result{}, err
	}
	mulai, err := intArg(a.Mulai, "mulai", 1, 1000000, 1)
	if err != nil {
		return result{}, err
	}
	jumlah, err := intArg(a.Jumlah, "jumlah", 1, 50, 20)
	if err != nil {
		return result{}, err
	}
	var filter int64
	if strings.TrimSpace(a.Klip) != "" {
		c, err := resolveClip(tc.snap, a.Klip)
		if err != nil {
			return result{}, err
		}
		filter = c.ID
	}
	s := tc.snap
	order := s.order()
	src := "urutan asli"
	if s.sum != nil && len(s.sum.Order) == len(s.planned) {
		src = "saran AI"
	}
	total := len(order)
	if total == 0 {
		return result{OK: true, Text: "Belum ada kombinasi (butuh klip di minimal dua bagian).", Summary: "0 kombinasi."}, nil
	}
	if mulai > total {
		return result{OK: true, Text: fmt.Sprintf("Tidak ada kombinasi di posisi itu (total %d).", total)}, nil
	}
	byKey := map[string][]store.Output{}
	for _, o := range s.outputs {
		byKey[o.ComboKey] = append(byKey[o.ComboKey], o)
	}
	var lines []string
	shown := 0
	first, last := 0, 0
	for i := mulai - 1; i < total && shown < jumlah; i++ {
		ref := order[i]
		if filter != 0 {
			has := false
			for _, id := range ref.ClipIDs {
				if id == filter {
					has = true
				}
			}
			if !has {
				continue
			}
		}
		cells := []string{fmt.Sprintf("%d. %s", i+1, ref.Label)}
		if s.sum != nil {
			if oa, ok := s.sum.Combos[ref.Key]; ok {
				st := wordPair(oa.State)
				if oa.Score != nil {
					st += fmt.Sprintf(", skor %d", *oa.Score)
				}
				cells = append(cells, st)
				if oa.VisualOnly {
					cells = append(cells, "ada klip visual saja")
				}
				if oa.Creative != nil {
					cells = append(cells, fmt.Sprintf("kreatif %d/100", *oa.Creative))
				}
				if oa.Kecocokan != nil {
					cells = append(cells, "kecocokan "+fmtFit(*oa.Kecocokan))
				}
				if oa.CekDulu {
					cells = append(cells, "periksa sambungan")
				}
			}
		}
		if outs := byKey[ref.Key]; len(outs) > 0 {
			var vs []string
			for _, o := range outs {
				v := fmt.Sprintf("video #%d %s", o.ID, wordOutput(o.Status))
				if o.Pick != store.PickNone && o.Pick != "" {
					v += ", " + wordPick(o.Pick)
				}
				vs = append(vs, v)
			}
			cells = append(cells, strings.Join(vs, "; "))
		} else {
			cells = append(cells, "belum dirender")
		}
		lines = append(lines, strings.Join(cells, " | "))
		if first == 0 {
			first = i + 1
		}
		last = i + 1
		shown++
	}
	head := fmt.Sprintf("Urutan: %s. Total %d kombinasi; menampilkan %d–%d.", src, total, first, last)
	if filter != 0 {
		head = fmt.Sprintf("Urutan: %s. Total %d kombinasi; kombinasi yang memuat %s: %d ditampilkan.", src, total, normRef(a.Klip), shown)
	}
	if shown == 0 {
		return result{OK: true, Text: head + "\nTidak ada kombinasi yang cocok.", Summary: fmt.Sprintf("%d kombinasi; tidak ada yang cocok.", total)}, nil
	}
	return result{OK: true, Text: head + "\n" + strings.Join(lines, "\n"),
		Summary: fmt.Sprintf("%d kombinasi; ditampilkan %d–%d (urutan %s).", total, first, last, src)}, nil
}

func readLihatOutput(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Status  string  `json:"status"`
		Pilihan string  `json:"pilihan"`
		Mulai   flexNum `json:"mulai"`
		Jumlah  flexNum `json:"jumlah"`
	}
	if err := decodeArgs(raw, &a, []string{"jumlah", "mulai", "pilihan", "status"}); err != nil {
		return result{}, err
	}
	statusMap := map[string]string{"antri": store.OutputQueued, "dirender": store.OutputRendering,
		"selesai": store.OutputDone, "gagal": store.OutputFailed}
	pickMap := map[string]string{"simpan": store.PickKeep, "buang": store.PickDrop, "belum": store.PickNone}
	st := strings.ToLower(strings.TrimSpace(a.Status))
	pk := strings.ToLower(strings.TrimSpace(a.Pilihan))
	if st != "" && st != "semua" && statusMap[st] == "" {
		return result{}, argErr("status harus semua, antri, dirender, selesai, atau gagal.")
	}
	if pk != "" && pk != "semua" && pickMap[pk] == "" && pk != "belum" {
		return result{}, argErr("pilihan harus semua, simpan, buang, atau belum.")
	}
	mulai, err := intArg(a.Mulai, "mulai", 1, 1000000, 1)
	if err != nil {
		return result{}, err
	}
	jumlah, err := intArg(a.Jumlah, "jumlah", 1, 50, 30)
	if err != nil {
		return result{}, err
	}
	s := tc.snap
	live := liveKeys(s.clips)
	outs := append([]store.Output(nil), s.outputs...)
	sort.SliceStable(outs, func(i, j int) bool {
		if outs[i].QueuePos != outs[j].QueuePos {
			return outs[i].QueuePos < outs[j].QueuePos
		}
		return outs[i].ID < outs[j].ID
	})
	per := map[string]int{}
	var keep, drop, stale int
	for _, o := range outs {
		per[o.Status]++
		switch o.Pick {
		case store.PickKeep:
			keep++
		case store.PickDrop:
			drop++
		}
		if o.StaleCombo(live) {
			stale++
		}
	}
	head := fmt.Sprintf("video: %d (selesai %d, antri %d, gagal %d; simpan %d, buang %d; usang %d)",
		len(outs), per[store.OutputDone], per[store.OutputQueued]+per[store.OutputRendering], per[store.OutputFailed], keep, drop, stale)
	var filtered []store.Output
	for _, o := range outs {
		if st != "" && st != "semua" && o.Status != statusMap[st] {
			continue
		}
		if pk != "" && pk != "semua" {
			want := pickMap[pk]
			p := o.Pick
			if p == "" {
				p = store.PickNone
			}
			if p != want {
				continue
			}
		}
		filtered = append(filtered, o)
	}
	var lines []string
	for i := mulai - 1; i >= 0 && i < len(filtered) && len(lines) < jumlah; i++ {
		o := filtered[i]
		dur := "-"
		if o.Status == store.OutputDone {
			dur = fmtSec(o.DurationSec)
		}
		l := fmt.Sprintf("#%d %s | %s | %s | subtitle: %s | pilihan: %s | usang: %s", o.ID, sanitize(o.Label, 40),
			wordOutput(o.Status), dur, yaTidak(o.Subtitles), wordPick(o.Pick), yaTidak(o.StaleCombo(live)))
		if o.Error != "" {
			l += " | error: " + wrapData("error video "+sanitize(o.Label, 40), o.Error, 300)
		}
		lines = append(lines, l)
	}
	text := head
	if len(lines) == 0 {
		text += "\nTidak ada video yang cocok."
	} else {
		text += "\n" + strings.Join(lines, "\n")
	}
	sum := fmt.Sprintf("%d video", len(outs))
	if c := countWords(per); c != "" {
		sum += ": " + c
	}
	return result{OK: true, Text: text, Summary: sum + "."}, nil
}

// speechIn mencari baris transkrip yang tumpang tindih [a, b].
func speechIn(c store.Clip, a, b float64) []string {
	var out []string
	for i, s := range c.TranscriptSegments {
		if s.End > a && s.Start < b {
			out = append(out, fmt.Sprintf("baris %d [%s–%s]", i+1, fmtNum(s.Start, 2), fmtNum(s.End, 2)))
		}
	}
	return out
}

func readPeriksaTepi(ctx context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Klip string `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return result{}, err
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return result{}, err
	}
	if c.Status != store.ClipReady {
		return result{}, argErr("%s belum siap (%s).", c.Label, wordClip(c.Status))
	}
	path := tc.r.d.Layout.Clip(tc.pid, c.ID)
	if _, err := os.Stat(path); err != nil {
		return result{}, argErr("%s belum siap (file klip tidak ada).", c.Label)
	}
	if tc.r.d.Edges == nil {
		return result{}, argErr("Pengukuran tepi tidak tersedia di server ini.")
	}
	info, err := tc.r.d.Edges.EdgeTimes(ctx, path, c.DurationSec)
	if err != nil {
		return result{}, err
	}
	var head, tail media.Window
	if info.BlackEnd != nil {
		head = media.Window{Start: 0, End: *info.BlackEnd}
	}
	if info.FreezeStart != nil {
		tail = media.Window{Start: *info.FreezeStart, End: c.DurationSec}
	}
	quiet := quietParts(ctx, tc, c, []media.Window{head, tail})
	return result{OK: true, Text: edgeText(c, info, quiet[0], quiet[1]),
		Summary: edgeSummary(c, info.BlackEnd, info.FreezeStart)}, nil
}

func edgeText(c store.Clip, info media.EdgeInfo, quietHead, quietTail bool) string {
	blackEnd, capped, freeze := info.BlackEnd, info.BlackCapped, info.FreezeStart
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s):\n", c.Label, fmtSec(c.DurationSec))
	var speech, silent []string
	switch {
	case blackEnd != nil && capped:
		fmt.Fprintf(&b, "awal hitam: setidaknya %s dtk pertama (pengukuran dibatasi 3 dtk).\n", fmtNum(*blackEnd, 2))
	case blackEnd != nil:
		fmt.Fprintf(&b, "awal hitam: 0,00–%s dtk.\n", fmtNum(*blackEnd, 2))
	default:
		b.WriteString("awal hitam: tidak ada (≥ 0,05 dtk).\n")
	}
	if quietHead {
		silent = append(silent, "awal hitam")
	} else if blackEnd != nil {
		speech = append(speech, speechIn(c, 0, *blackEnd)...)
	}
	if freeze != nil {
		fmt.Fprintf(&b, "akhir beku: mulai %s dtk (%s dtk sampai akhir).\n", fmtNum(*freeze, 2), fmtNum(c.DurationSec-*freeze, 2))
		if quietTail {
			silent = append(silent, "akhir beku")
		} else {
			speech = append(speech, speechIn(c, *freeze, c.DurationSec)...)
		}
	} else {
		b.WriteString("akhir beku: tidak ada (≥ 0,5 dtk).\n")
	}
	switch {
	case blackEnd == nil && freeze == nil:
	case c.TranscriptStatus != store.TranscriptDone:
		b.WriteString("ucapan di bagian itu: tidak diketahui (transkrip tidak ada).\n")
	case len(speech) == 0 && len(silent) > 0:
		fmt.Fprintf(&b, "ucapan di bagian itu: tidak ada (%s senyap).\n", strings.Join(silent, " dan "))
	case len(speech) == 0:
		b.WriteString("ucapan di bagian itu: tidak ada.\n")
	default:
		fmt.Fprintf(&b, "ucapan di bagian itu: %s ikut terpotong.\n", strings.Join(speech, ", "))
	}
	if c.VisualChecked {
		fmt.Fprintf(&b, "tanda pemeriksaan otomatis: awal hitam: %s; akhir beku: %s.", yaTidak(c.BlackStart), yaTidak(c.FrozenEnd))
		if (blackEnd != nil) != c.BlackStart || (freeze != nil) != c.FrozenEnd {
			b.WriteString("\ncatatan: ukuran ini lebih teliti daripada tanda otomatis.")
		}
	} else {
		b.WriteString("tanda pemeriksaan otomatis: belum diperiksa.")
	}
	return b.String()
}

func edgeSummary(c store.Clip, blackEnd, freeze *float64) string {
	bs, fs := "awal hitam tidak ada", "akhir beku tidak ada"
	if blackEnd != nil {
		bs = "awal hitam " + fmtSec(*blackEnd)
	}
	if freeze != nil {
		fs = "akhir beku mulai " + fmtSec(*freeze)
	}
	return c.Label + ": " + bs + "; " + fs + "."
}

func imageClip(tc *toolCtx, ref string) (store.Clip, error) {
	if tc.r.noVision.Load() {
		return store.Clip{}, argErr("Model AI di server ini tidak bisa melihat gambar. Jelaskan dari data lain.")
	}
	if tc.t != nil && tc.t.images >= tc.r.lim.MaxImages {
		return store.Clip{}, argErr("Batas %d gambar per giliran tercapai.", tc.r.lim.MaxImages)
	}
	c, err := resolveClip(tc.snap, ref)
	if err != nil {
		return store.Clip{}, err
	}
	if c.Status != store.ClipReady {
		return store.Clip{}, argErr("%s belum siap.", c.Label)
	}
	return c, nil
}

func readFrame(ctx context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Klip  string  `json:"klip"`
		Detik flexNum `json:"detik"`
	}
	if err := decodeArgs(raw, &a, []string{"klip", "detik"}); err != nil {
		return result{}, err
	}
	c, err := imageClip(tc, a.Klip)
	if err != nil {
		return result{}, err
	}
	if !a.Detik.Set || a.Detik.V < 0 || a.Detik.V >= c.DurationSec {
		return result{}, argErr("Detik wajib diisi mulai 0 dan kurang dari %s.", fmtNum(c.DurationSec, 3))
	}
	if tc.r.d.Frames == nil {
		return result{}, argErr("Pembacaan frame tidak tersedia.")
	}
	data, at, err := tc.r.d.Frames.FrameJPEG(ctx, tc.r.d.Layout.Clip(tc.pid, c.ID), a.Detik.V, c.DurationSec, tc.snap.project.FPS)
	if err != nil || len(data) == 0 {
		return result{}, argErr("Frame %s tidak bisa dibaca.", c.Label)
	}
	caption := fmt.Sprintf("Frame %s (#%d) pada %s detik", c.Label, c.ID, fmtNum(at, 3))
	return result{OK: true, Text: caption + " dilampirkan.", Summary: caption + ".",
		Image: &clipImage{c.ID, c.MediaRevision, caption, ai.JPEGURL(data)}}, nil
}

func readKartuVisual(_ context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var a struct {
		Klip string `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return result{}, err
	}
	c, err := imageClip(tc, a.Klip)
	if err != nil {
		return result{}, err
	}
	path := tc.r.d.Layout.ClipCard(tc.pid, c.ID)
	st, err := os.Stat(path)
	if !c.HasCard || err != nil {
		return result{}, argErr("%s belum punya kartu visual.", c.Label)
	}
	if st.Size() > 300*1024 {
		return result{}, argErr("Kartu visual terlalu besar.")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || len(data) > 300*1024 {
		return result{}, argErr("%s belum punya kartu visual.", c.Label)
	}
	return result{OK: true,
		Text: fmt.Sprintf("Kartu visual %s (#%d) dilampirkan setelah ini sebagai gambar. Urutan cuplikan: kiri atas 12%%, kanan atas 37%%, kiri bawah 62%%, kanan bawah 87%%.",
			c.Label, c.ID),
		Summary: "Kartu visual " + c.Label + " dilihat.",
		Image:   &clipImage{c.ID, c.MediaRevision, "Kartu visual " + c.Label, ai.JPEGURL(data)},
	}, nil
}
