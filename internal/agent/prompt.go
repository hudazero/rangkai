package agent

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"rangkai/internal/score"
	"rangkai/internal/store"
)

// PromptVersion hanya dicatat di log awal giliran untuk menelusuri
// perubahan perilaku; tidak disimpan di database.
const PromptVersion = "asisten-v10"

const maxSimilarPairs = 20

// FinalNote ditambahkan ke pesan sistem saat alat tidak tersedia lagi
// (batas langkah, ronde, atau waktu giliran tercapai).
const FinalNote = "CATATAN SISTEM: batas langkah atau waktu giliran ini sudah tercapai, dan alat tidak tersedia lagi. Jawab sekarang dengan apa yang sudah kamu ketahui dari hasil alat di atas. Sebutkan dengan jujur bagian yang belum sempat diperiksa, dan sarankan pengguna mengirim pesan lanjutan bila ingin diteruskan. Tetap ikuti ATURAN KEBENARAN dan GAYA."

// Batas <keadaan_proyek>.
const (
	stateMaxRunes = 8000
	stateMaxClips = 60
)

// cleanControl membuang karakter kontrol selain \n dan \t, serta karakter
// format tak terlihat (lebar-nol dan pengendali arah teks), lalu memotong ke
// max rune (akhiran "…"). max <= 0 berarti tanpa batas.
func cleanControl(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || isHiddenFormat(r) {
			continue
		}
		b.WriteRune(r)
	}
	return truncRunes(b.String(), max)
}

// isHiddenFormat: karakter format tak terlihat yang bisa menyamarkan atau
// membalik urutan teks (mis. nama klip yang tampak lain dari isinya):
// lebar-nol, penanda arah, override/isolasi arah, dan BOM.
func isHiddenFormat(r rune) bool {
	switch {
	case r == 0x061c, // tanda huruf Arab (penanda arah)
		r >= 0x200b && r <= 0x200f, // lebar-nol, LRM, RLM
		r >= 0x202a && r <= 0x202e, // embedding/override arah
		r >= 0x2060 && r <= 0x2064, // word joiner, operator tak terlihat
		r >= 0x2066 && r <= 0x2069, // isolasi arah
		r == 0xfeff:                // BOM / lebar-nol tanpa jeda
		return true
	}
	return false
}

// truncRunes memotong s ke max rune; bila terpotong, rune terakhir diganti
// "…" sehingga panjangnya tetap max.
func truncRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

// sanitize membersihkan teks proyek sebelum masuk prompt atau event:
// karakter kontrol selain \n dan \t dibuang, "<" dan ">" diganti "‹" dan "›",
// lalu dipotong ke max rune (akhiran "…").
func sanitize(s string, max int) string {
	s = cleanControl(s, 0)
	s = strings.NewReplacer("<", "‹", ">", "›").Replace(s)
	return truncRunes(s, max)
}

// wrapData membungkus teks tak tepercaya. sumber dibuat kode (label klip,
// nama alat), tidak pernah dari input pengguna atau data.
func wrapData(sumber, s string, max int) string {
	return `<data sumber="` + sumber + `">` + sanitize(s, max) + `</data>`
}

// baseName mengambil nama dasar file tanpa folder (garis miring apa pun).
func baseName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" {
		return ""
	}
	b := path.Base(name)
	if b == "." || b == "/" {
		return ""
	}
	return b
}

// fileCell menulis kolom nama file klip.
func fileCell(c store.Clip, max int) string {
	n := baseName(c.OriginalName)
	if strings.TrimSpace(n) == "" {
		return "-"
	}
	return wrapData("nama file "+c.Label, n, max)
}

// clipFlags menulis kolom tanda visual.
func clipFlags(c store.Clip) string {
	if c.Status != store.ClipReady {
		return "-"
	}
	var f []string
	if c.VisualError != "" {
		f = append(f, "gagal diperiksa")
	} else if !c.VisualChecked {
		f = append(f, "belum diperiksa")
	}
	if c.BlackStart {
		f = append(f, "awal hitam")
	}
	if c.FrozenEnd {
		f = append(f, "akhir beku")
	}
	if len(f) == 0 {
		return "-"
	}
	return strings.Join(f, ", ")
}

// transcriptCell menulis kolom transkrip.
func transcriptCell(c store.Clip) string {
	if c.Status == store.ClipFailed {
		return "-"
	}
	w := wordTranscript(c.TranscriptStatus)
	if c.TranscriptStatus == store.TranscriptDone {
		if c.TranscriptEdited {
			w += ", diedit"
		}
		w += fmt.Sprintf(" (%d baris)", len(c.TranscriptSegments))
	}
	return w
}

// manualCell menulis potongan manual: "-" bila tidak ada.
func manualCell(c store.Clip) string {
	if c.EditStart == nil && c.EditEnd == nil && c.EditGainDB == 0 {
		return "-"
	}
	var parts []string
	if c.EditStart != nil || c.EditEnd != nil {
		a, b := "awal", "akhir"
		if c.EditStart != nil {
			a = fmtNum(*c.EditStart, 2)
		}
		if c.EditEnd != nil {
			b = fmtNum(*c.EditEnd, 2)
		}
		parts = append(parts, a+"-"+b+" dtk")
	}
	if c.EditGainDB != 0 {
		parts = append(parts, fmtDB(c.EditGainDB))
	}
	return strings.Join(parts, ", ")
}

// clipRow menulis satu baris tabel klip <keadaan_proyek>.
func clipRow(c store.Clip, nameMax int) string {
	dur, audio, trim := "-", "-", "-"
	if c.Status == store.ClipReady {
		dur = fmtSec(c.DurationSec)
		audio = "tidak ada"
		if c.HasAudio {
			audio = "ada"
		}
		trim = "awal " + fmtNum(c.TrimStartSec, 2) + " akhir " + fmtNum(c.TrimEndSec, 2)
	}
	row := strings.Join([]string{c.Label, fileCell(c, nameMax), wordClip(c.Status), dur, audio,
		transcriptCell(c), clipFlags(c), trim, manualCell(c)}, " | ")
	if c.Status == store.ClipFailed && c.Error != "" {
		row += " | error: " + wrapData("error "+c.Label, c.Error, 200)
	}
	return row
}

// stateBlock menulis <keadaan_proyek> dari snapshot (spesifikasi §5.3).
// Bila melebihi 8.000 rune, kolom nama file dipotong ke 40 rune lebih dulu,
// baru jumlah baris klip dikurangi.
func stateBlock(s *snapshot) string {
	rows := min(len(s.clips), stateMaxClips)
	out := stateText(s, 80, rows)
	if utf8.RuneCountInString(out) <= stateMaxRunes {
		return out
	}
	for ; rows >= 0; rows-- {
		out = stateText(s, 40, rows)
		if utf8.RuneCountInString(out) <= stateMaxRunes {
			return out
		}
	}
	return truncRunes(out, stateMaxRunes)
}

func stateText(s *snapshot, nameMax, rows int) string {
	var b strings.Builder
	b.WriteString("<keadaan_proyek>\n")
	b.WriteString("waktu_server: " + s.now.Format("2006-01-02 15:04") + "\n")
	b.WriteString("proyek: " + wrapData("nama proyek", s.project.Name, 120) + "\n")
	trim := "mati"
	if s.project.TrimSilence {
		trim = "aktif"
	}
	fmt.Fprintf(&b, "ukuran: %dx%d, %d fps, pangkas jeda: %s\n", s.project.Width, s.project.Height, s.project.FPS, trim)

	aiState := "mati (penilaian AI tidak dikonfigurasi)"
	if s.scoreOn {
		aiState = "aktif"
	}
	stt := "mati"
	if s.sttOn {
		stt = "aktif"
	}
	arr := "belum"
	if s.arranged {
		arr = "ya"
	}
	prog := "-"
	if s.sum != nil {
		done, total := progress(s.sum)
		prog = fmt.Sprintf("%d dari %d", done, total)
	}
	fmt.Fprintf(&b, "ai_penilaian: %s | transkrip_otomatis: %s | disusun: %s | kemajuan penilaian: %s\n", aiState, stt, arr, prog)

	q := "berjalan"
	if s.queuePaused != "" {
		q = "dijeda, " + wrapData("alasan jeda antrian", s.queuePaused, 200)
	}
	sp := "berjalan"
	if !s.scoreOn {
		sp = "mati"
	} else if s.scorePaused != "" {
		sp = "dijeda, " + wrapData("alasan jeda penilaian", s.scorePaused, 200)
	}
	fmt.Fprintf(&b, "antrian: %s | penilaian AI: %s\n", q, sp)

	h, bd, c := 0, 0, 0
	for _, cl := range s.clips {
		if !score.Planned(cl) {
			continue
		}
		switch cl.Segment {
		case store.SegmentHook:
			h++
		case store.SegmentBody:
			bd++
		case store.SegmentCTA:
			c++
		}
	}
	live := liveKeys(s.clips)
	var done, queued, failed, keep, drop, stale int
	for _, o := range s.outputs {
		switch o.Status {
		case store.OutputDone:
			done++
		case store.OutputQueued, store.OutputRendering:
			queued++
		case store.OutputFailed:
			failed++
		}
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
	fmt.Fprintf(&b, "kombinasi: %d (H %d x B %d x C %d) | video: %d (selesai %d, antri %d, gagal %d; simpan %d, buang %d; usang %d)\n",
		len(s.planned), h, bd, c, len(s.outputs), done, queued, failed, keep, drop, stale)

	b.WriteString("klip:\n")
	if len(s.clips) == 0 {
		b.WriteString("(belum ada klip)\n")
	} else {
		b.WriteString("label | nama file | status | durasi | suara | transkrip | tanda | pangkas otomatis | potongan manual\n")
		for i, cl := range s.clips {
			if i >= rows {
				fmt.Fprintf(&b, "... dan %d klip lain (pakai lihat_klip)\n", len(s.clips)-rows)
				break
			}
			b.WriteString(clipRow(cl, nameMax) + "\n")
		}
	}
	var dups []string
	byID := s.byID()
	for _, cl := range s.clips {
		if cl.DuplicateOf == nil {
			continue
		}
		orig := "#" + fmt.Sprint(*cl.DuplicateOf)
		if o, ok := byID[*cl.DuplicateOf]; ok {
			orig = o.Label
		}
		dups = append(dups, cl.Label+" duplikat dari "+orig)
	}
	if len(dups) > 0 {
		b.WriteString("duplikat: " + strings.Join(dups, ", ") + "\n")
	}
	if len(s.similar) > 0 {
		var pairs []string
		for _, l := range s.similar[:min(len(s.similar), maxSimilarPairs)] {
			pairs = append(pairs, fmt.Sprintf("%s ~ %s (%s)", byID[l.A].Label, byID[l.B].Label, l.Basis))
		}
		if rest := len(s.similar) - len(pairs); rest > 0 {
			pairs = append(pairs, fmt.Sprintf("dan %d pasangan lain", rest))
		}
		b.WriteString("mirip (boleh dipakai, bukan duplikat): " + strings.Join(pairs, ", ") + "\n")
	}
	b.WriteString("</keadaan_proyek>")
	return b.String()
}

// progress adalah rumus ai_progress: total pasangan + slot, selesai yang
// tidak lagi pending.
func progress(sum *score.Summary) (done, total int) {
	total = len(sum.Pairs) + len(sum.Slots)
	for _, v := range sum.Pairs {
		if v.State != score.StatePending {
			done++
		}
	}
	for _, v := range sum.Slots {
		if v.State != score.StatePending {
			done++
		}
	}
	return done, total
}
