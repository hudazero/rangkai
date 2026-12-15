package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

// maxSegmentRunes sama dengan maxSegmentChars di api/transcripts.go.
const maxSegmentRunes = 500

const draftSchema = `{"type":"object","properties":{
  "nama":{"type":"string","maxLength":100},"alasan":{"type":"string","maxLength":500},
  "rapikan":{"type":"boolean","description":"Cari pasangan titik potong yang lebih natural memakai jeda suara, transkrip, dan sampel gerakan. Matikan bila pengguna menentukan batas persis."},
  "segmen":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"object","properties":{
    "klip":{"type":"string"},"mulai":{"type":"number","minimum":0},"selesai":{"type":"number","minimum":0},
    "volume":{"type":"number","minimum":0,"maximum":1},
    ` + effectFields + `,
    "b_roll":{"type":"array","maxItems":4,"items":{"type":"object","properties":{"klip":{"type":"string"},"mulai":{"type":"number","minimum":0},
      "selesai":{"type":"number","minimum":0},"tampil":{"type":"number","minimum":0},
      "posisi":{"type":"string","enum":["full","top-left","top-right","bottom-left","bottom-right"]},
      "lebar_persen":{"type":"integer","minimum":20,"maximum":60,"description":"Hanya bila posisi di sudut."}},
      "required":["klip","tampil","selesai"],"additionalProperties":false}},
    "teks_layar":{"type":"array","maxItems":4,"items":{"type":"object","properties":{
      "isi":{"type":"string","minLength":1,"maxLength":60},"tampil":{"type":"number","minimum":0},
      "durasi":{"type":"number","minimum":0},"posisi":{"type":"string","enum":["top","center","bottom"]},
      "gaya":{"type":"string","enum":["headline","badge","cta"]}},
      "required":["isi","tampil","durasi"],"additionalProperties":false}}},
    "required":["klip"],"additionalProperties":false}}},
  "required":["nama","alasan","segmen"],"additionalProperties":false}`

const effectFields = `"kamera":{"type":"object","properties":{
  "jenis":{"type":"string","enum":["none","zoom-in","zoom-out","pan-left","pan-right","pan-up","pan-down"]},
  "persen":{"type":"integer","minimum":1,"maximum":30},
  "fokus":{"type":"string","enum":["center","top","bottom","left","right","top-left","top-right","bottom-left","bottom-right"],"description":"Hanya untuk zoom."}},
  "required":["jenis"],"additionalProperties":false},
"transisi":{"type":"object","properties":{
  "jenis":{"type":"string","enum":["cut","fade","dissolve"]},
  "durasi":{"type":"number","minimum":0,"maximum":1,"description":"Detik menuju segmen berikutnya. Maksimal separuh segmen terpendek."}},
  "required":["jenis"],"additionalProperties":false}`

// actionTools adalah alat aksi §6.5.
func actionTools() []*tool {
	return []*tool{
		{
			name: "potong_klip", kind: kindAction, generic: "Menyiapkan usulan potong",
			desc: "USULAN memotong awal atau akhir klip. Gunakan otomatis=true untuk saran potong dari pratinjau; buang_awal dan buang_akhir saat itu dikosongkan atau 0. Untuk potong manual, isi buang_awal atau buang_akhir dalam detik relatif terhadap klip saat ini. Angka negatif mengembalikan bagian yang dipangkas otomatis. Sisa minimal 1 detik. Setelah disetujui, klip dinormalisasi ulang, transkrip dibuat ulang dan video hasil render yang memakai klip ini dirender ulang. File asli tetap.",
			schema: `{"type":"object","properties":{
  "klip":{"type":"string"},
  "otomatis":{"type":"boolean","default":false},
  "buang_awal":{"type":"number","minimum":-30,"maximum":600,"default":0},
  "buang_akhir":{"type":"number","minimum":-30,"maximum":600,"default":0}},
 "required":["klip"],"additionalProperties":false}`,
			label:   clipLabel("Menyiapkan usulan potong"),
			prepare: preparePotong,
			execute: executeClipEdit,
		},
		{
			name: "buang_tepi_visual", kind: kindAction, generic: "Menyiapkan usulan buang tepi",
			desc: "USULAN membuang layar hitam di awal dan/atau gambar beku di akhir klip. Waktunya diukur otomatis, jadi tidak perlu angka. Pengguna harus menyetujui.",
			schema: `{"type":"object","properties":{
  "klip":{"type":"string"},
  "bagian":{"type":"string","enum":["awal_hitam","akhir_beku","keduanya"],"default":"keduanya"}},
 "required":["klip"],"additionalProperties":false}`,
			label:   clipLabel("Menyiapkan usulan buang tepi"),
			prepare: prepareBuangTepi,
			execute: executeClipEdit,
		},
		{
			name: "atur_volume", kind: kindAction, generic: "Menyiapkan usulan volume",
			desc: "USULAN mengubah volume klip, -12 sampai +6 dB di atas normalisasi -14 LUFS (total tambahan juga dibatasi -12..+6). Waktu klip tidak berubah, jadi transkrip tetap. Video yang memakai klip dirender ulang. Hanya untuk permintaan mengubah volume; jangan dipanggil dengan ubah_db 0. Pengguna harus menyetujui.",
			schema: `{"type":"object","properties":{
  "klip":{"type":"string"},
  "ubah_db":{"type":"number","minimum":-12,"maximum":6}},
 "required":["klip","ubah_db"],"additionalProperties":false}`,
			label:   clipLabel("Menyiapkan usulan volume"),
			prepare: prepareVolume,
			execute: executeClipEdit,
		},
		{
			name: "kembalikan_potongan", kind: kindAction, generic: "Menyiapkan usulan kembalikan potongan",
			desc:    "USULAN menghapus potongan manual dan volume tambahan klip, kembali ke perilaku otomatis. Pengguna harus menyetujui.",
			schema:  `{"type":"object","properties":{"klip":{"type":"string"}},"required":["klip"],"additionalProperties":false}`,
			label:   clipLabel("Menyiapkan usulan kembalikan potongan"),
			prepare: prepareKembalikan,
			execute: executeClipEdit,
		},
		{
			name: "ubah_transkrip", kind: kindAction, generic: "Menyiapkan usulan edit transkrip",
			desc: "USULAN mengubah teks baris transkrip (nomor dari baca_transkrip). Teks kosong menghapus baris. Waktu baris tidak berubah. Subtitle video yang memakai klip dirender ulang dan penilaian AI dihitung ulang. Pengguna harus menyetujui.",
			schema: `{"type":"object","properties":{
  "klip":{"type":"string"},
  "baris":{"type":"array","minItems":1,"maxItems":50,"items":{
    "type":"object","properties":{
      "nomor":{"type":"integer","minimum":1},
      "teks":{"type":"string","maxLength":500}},
    "required":["nomor","teks"],"additionalProperties":false}}},
 "required":["klip","baris"],"additionalProperties":false}`,
			label:   clipLabel("Menyiapkan usulan edit transkrip"),
			prepare: prepareUbahTranskrip,
			execute: executeUbahTranskrip,
		},
		{
			name: "ulangi_transkrip", kind: kindAction, generic: "Menyiapkan usulan transkrip ulang",
			desc:    "USULAN membuat ulang transkrip klip dari suaranya (menghapus editan manual). Pengguna harus menyetujui.",
			schema:  `{"type":"object","properties":{"klip":{"type":"string"}},"required":["klip"],"additionalProperties":false}`,
			label:   clipLabel("Menyiapkan usulan transkrip ulang"),
			prepare: prepareUlangiTranskrip,
			execute: executeUlangiTranskrip,
		},
		{
			name: "susun_draf", kind: kindAction, generic: "Menyusun dan meninjau draf",
			desc:    "Usulkan draf video baru untuk ditinjau. Boleh mengulang klip atau memakai beberapa Body. Mulai dan selesai dalam detik sumber normalisasi, volume 0–1 default 1. Tampil dihitung dari awal segmen setelah dipotong. B-roll senyap, full atau sudut dengan lebar default 36 persen. Maksimal 32 B-roll per draf. Teks layar terpisah dari subtitle. Dalam segmen, semua lapisan harus muat dan satu jenis tidak boleh bertumpuk. Persetujuan hanya menyimpan draf.",
			schema:  draftSchema,
			prepare: prepareDraft,
			execute: executeDraft,
		},
		{
			name: "susun_alternatif", kind: kindAction, generic: "Menyusun dan meninjau alternatif",
			desc:    "Ajukan dua atau tiga draf berbeda dalam satu permintaan. Aturan waktu dan lapisan mengikuti susun_draf. Bedakan pilihan klip, urutan atau potongan, sertakan alasan tiap versi. Versi yang hanya menukar klip mirip ditahan sekali untuk diperbaiki. Persetujuan menyimpan seluruh paket tanpa render.",
			schema:  `{"type":"object","properties":{"draf":{"type":"array","minItems":2,"maxItems":3,"items":` + draftSchema + `}},"required":["draf"],"additionalProperties":false}`,
			prepare: prepareAlternatives,
			execute: executeAlternatives,
		},
		{
			name: "efek_draf", kind: kindAction, generic: "Menyiapkan variasi efek draf",
			desc: "Usulkan efek visual pada salinan draf tersimpan. Baca lihat_draf dan lihat_klip dulu. Nomor segmen mulai 1. Sertakan hanya perubahan. Transisi berlaku ke segmen berikutnya. Tanpa render.",
			schema: `{"type":"object","properties":{
  "id":{"type":"integer","minimum":1},"revisi":{"type":"integer","minimum":1},"alasan":{"type":"string","maxLength":500},
  "segmen":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"object","properties":{
    "nomor":{"type":"integer","minimum":1},` + effectFields + `},
    "required":["nomor"],"additionalProperties":false}}},
  "required":["id","revisi","alasan","segmen"],"additionalProperties":false}`,
			prepare: prepareEffects,
			execute: executeDraft,
		},
		{
			name: "susun_kombinasi", kind: kindAction, generic: "Menyiapkan usulan susun kombinasi",
			desc:    "USULAN menyusun kombinasi: memulai penilaian AI (urutan lanjutan dan sambungan) untuk semua kombinasi proyek. Sama dengan tombol Susun kombinasi. Pengguna harus menyetujui.",
			schema:  `{"type":"object","properties":{},"additionalProperties":false}`,
			label:   func(json.RawMessage) string { return "Menyiapkan usulan susun kombinasi" },
			prepare: prepareSusun,
			execute: executeSusun,
		},
		{
			name: "render_kombinasi", kind: kindAction, generic: "Menyiapkan usulan render",
			desc: "USULAN merender kombinasi tertentu (isi kombinasi dengan labelnya) atau N teratas dari saran AI (isi teratas, kosongkan kombinasi). Bila kombinasi berisi label, teratas diabaikan. Sama dengan memilih kombinasi lalu menekan Render. Video yang sudah selesai dengan pilihan subtitle yang sama tidak dirender ulang; video yang gagal atau yang pilihan subtitlenya berbeda dirender ulang dan file lamanya ditimpa. Tidak bisa diusulkan di giliran yang sama dengan usulan potong/volume/kembalikan potongan; render diusulkan setelah klip selesai diproses. Pengguna harus menyetujui.",
			schema: `{"type":"object","properties":{
  "kombinasi":{"type":"array","items":{"type":"string"},"maxItems":50,"default":[],
               "description":"Label kombinasi (H1-B2-C3). Kosong bila memakai teratas"},
  "teratas":{"type":"integer","minimum":0,"maximum":50,"default":0,
             "description":"Jumlah kombinasi teratas dari saran AI. 0 bila kombinasi diisi"},
  "subtitle":{"type":"boolean","default":false}},
 "additionalProperties":false}`,
			label:   labelRender,
			prepare: prepareRender,
			execute: executeRender,
		},
		{
			name: "tandai_video", kind: kindAction, generic: "Menyiapkan usulan tandai video",
			desc: "USULAN menandai video: simpan, buang, atau belum. Video tidak langsung dihapus, tetapi video usang yang tidak disimpan dihapus pada render berikutnya. Untuk buang, tunjuk video dengan #id. Pengguna harus menyetujui.",
			schema: `{"type":"object","properties":{
  "video":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":200,
           "description":"Label video (H1-B2-C3) atau #id"},
  "pilihan":{"type":"string","enum":["simpan","buang","belum"]}},
 "required":["video","pilihan"],"additionalProperties":false}`,
			label:   labelTandai,
			prepare: prepareTandai,
			execute: executeTandai,
		},
	}
}

func labelRender(raw json.RawMessage) string {
	var a struct {
		Kombinasi flexList `json:"kombinasi"`
		Teratas   flexNum  `json:"teratas"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return ""
	}
	n := len(a.Kombinasi)
	if n == 0 && a.Teratas.Set {
		n = int(a.Teratas.V)
	}
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("Menyiapkan usulan render %d kombinasi", n)
}

func labelTandai(raw json.RawMessage) string {
	var a struct {
		Video flexList `json:"video"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Video) == 0 {
		return ""
	}
	return fmt.Sprintf("Menyiapkan usulan tandai %d video", len(a.Video))
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// fmtSigned menulis angka bertanda dengan minus U+2212.
func fmtSigned(v float64, prec int) string {
	s := fmtNum(v, prec)
	if strings.HasPrefix(s, "-") {
		return "−" + s[1:]
	}
	return s
}

// impactWarnings menulis peringatan render ulang dari ClipOutputImpact.
func impactWarnings(ctx context.Context, tc *toolCtx, c store.Clip) ([]string, error) {
	imp, err := tc.r.d.Store.ClipOutputImpact(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	var w []string
	if imp.Requeued > 0 {
		s := fmt.Sprintf("%d video jadi yang memakai %s akan dirender ulang dan file lamanya ditimpa. Selama menunggu, video itu tampil di grid dengan lencana 'Dirender ulang'. Pilihan simpan/buang tetap.", imp.Requeued, c.Label)
		if imp.Kept > 0 {
			s += fmt.Sprintf(" (%d di antaranya bertanda simpan).", imp.Kept)
		}
		w = append(w, s)
	}
	if imp.Rendering > 0 {
		w = append(w, fmt.Sprintf("%d video %s sedang dirender; hasilnya akan dibuang dan dirender ulang dengan potongan baru.", imp.Rendering, c.Label))
	}
	return w, nil
}

// cut adalah rencana potongan dari planCut.
type cut struct {
	args     clipEditArgs
	detail   []string
	warnings []string
	speech   []string // baris transkrip yang beririsan > 0,2 dtk dengan bagian terbuang
	noop     bool
}

const quietMax = 10 * time.Second

func quietParts(ctx context.Context, tc *toolCtx, c store.Clip, parts []media.Window) []bool {
	quiet := make([]bool, len(parts))
	if !c.HasAudio || c.TranscriptStatus != store.TranscriptDone || tc.r.d.Edges == nil {
		return quiet
	}
	var idx []int
	var spans []media.Window
	for i, p := range parts {
		for _, s := range c.TranscriptSegments {
			if min(s.End, p.End) > max(s.Start, p.Start) {
				idx = append(idx, i)
				spans = append(spans, p)
				break
			}
		}
	}
	if len(spans) == 0 {
		return quiet
	}
	limit := quietMax
	if dl, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(dl)/2)
	}
	mctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	got, err := tc.r.d.Edges.QuietSpans(mctx, tc.r.d.Layout.Clip(tc.pid, c.ID), spans)
	if err != nil {
		if ctx.Err() == nil {
			tc.r.d.Log.Warn("kesenyapan bagian klip tidak terukur", "clip_id", c.ID, "err", tc.r.safeErr(err))
		}
		return quiet
	}
	for k, i := range idx {
		quiet[i] = got[k]
	}
	return quiet
}

// planCut menghitung potongan baru dari buang_awal/buang_akhir (detik relatif
// terhadap klip saat ini).
func planCut(ctx context.Context, tc *toolCtx, c store.Clip, awal, akhir float64) (cut, error) {
	var out cut
	if c.Status != store.ClipReady {
		return out, argErr("%s belum siap (status: %s). Potong hanya untuk klip siap.", c.Label, wordClip(c.Status))
	}
	if math.Abs(awal) < 0.01 && math.Abs(akhir) < 0.01 {
		out.noop = true
		return out, nil
	}
	src := c.SrcDuration
	if src <= 0 {
		src = c.TrimStartSec + c.DurationSec + c.TrimEndSec
		out.warnings = append(out.warnings, "Durasi file asli diperkirakan.")
	}
	curStart := c.TrimStartSec
	// Ujung bagian yang dipakai diambil dari file asli (src − pangkas akhir),
	// bukan TrimStart + DurationSec: DurationSec sudah dibulatkan ke frame
	// sehingga bisa sedikit melewati ujung file dan membuat buang_akhir = 0
	// tertolak.
	curEnd := math.Min(src, math.Max(curStart, src-c.TrimEndSec))
	start := curStart + awal
	end := curEnd - akhir
	if start < -0.0005 {
		return out, argErr("buang_awal paling kecil −%s (seluruh bagian awal yang dipangkas otomatis).", fmtNum(curStart, 2))
	}
	if end > src+0.0005 {
		return out, argErr("buang_akhir paling kecil −%s (seluruh bagian akhir yang dipangkas otomatis).", fmtNum(math.Max(0, src-curEnd), 2))
	}
	start = math.Max(0, round3(start))
	end = math.Min(round3(src), round3(end))
	if end-start < media.MinEditLength {
		return out, argErr("Sisa klip %s dtk; minimal %s dtk.", fmtNum(math.Max(0, end-start), 2), fmtNum(media.MinEditLength, 0))
	}
	s, e := start, end
	out.args = clipEditArgs{ClipID: c.ID, Start: &s, End: &e, GainDB: c.EditGainDB, Basis: c.Basis()}

	out.detail = append(out.detail,
		fmt.Sprintf("Durasi: %s → %s dtk.", fmtNum(c.DurationSec, 2), fmtNum(end-start, 2)),
		fmt.Sprintf("Bagian file asli yang dipakai: %s–%s → %s–%s dtk.", fmtNum(curStart, 2), fmtNum(curEnd, 2), fmtNum(start, 2), fmtNum(end, 2)))
	// Bagian yang dibuang dalam waktu relatif lama.
	var parts []media.Window
	var names []string
	if awal > 0 {
		parts, names = append(parts, media.Window{Start: 0, End: awal}), append(names, "awal")
	}
	if akhir > 0 {
		parts, names = append(parts, media.Window{Start: max(0, c.DurationSec-akhir), End: c.DurationSec}), append(names, "akhir")
	}
	var cutSpans []media.Window
	var silent []string
	for i, q := range quietParts(ctx, tc, c, parts) {
		if q {
			silent = append(silent, names[i])
		} else {
			cutSpans = append(cutSpans, parts[i])
		}
	}
	var lines []string
	for i, seg := range c.TranscriptSegments {
		if c.TranscriptStatus != store.TranscriptDone {
			break
		}
		overlap := 0.0
		for _, sp := range cutSpans {
			o := math.Min(seg.End, sp.End) - math.Max(seg.Start, sp.Start)
			if o > 0 {
				overlap += o
			}
		}
		if overlap <= 0 {
			continue
		}
		kind := "terpotong sebagian"
		if overlap >= seg.End-seg.Start-0.001 {
			kind = "terbuang"
		}
		if len(lines) < 5 {
			lines = append(lines, fmt.Sprintf("- %d [%s–%s] «%s» (%s)", i+1, fmtNum(seg.Start, 2), fmtNum(seg.End, 2), sanitize(seg.Text, 60), kind))
		}
		if overlap > 0.2 {
			out.speech = append(out.speech, fmt.Sprintf("baris %d «%s»", i+1, sanitize(seg.Text, 60)))
		}
	}
	if len(silent) > 0 && len(cutSpans) > 0 {
		out.detail = append(out.detail, fmt.Sprintf("Bagian %s yang dibuang senyap.", silent[0]))
	}
	switch {
	case len(lines) > 0:
		out.detail = append(out.detail, "Baris transkrip yang terkena:")
		out.detail = append(out.detail, lines...)
	case len(silent) > 0 && len(cutSpans) == 0:
		out.detail = append(out.detail, "Bagian yang dibuang senyap; tidak ada ucapan yang ikut terbuang.")
	default:
		out.detail = append(out.detail, "Tidak ada ucapan di bagian yang dibuang.")
	}

	s0 := tc.snap
	if c.HasAudio && s0.sttOn {
		out.warnings = append(out.warnings, fmt.Sprintf("Transkrip %s dibuat ulang setelah dipotong.", c.Label))
	}
	if c.TranscriptEdited {
		out.warnings = append(out.warnings, fmt.Sprintf("Editan manual transkrip %s akan hilang.", c.Label))
	}
	if !s0.sttOn && c.TranscriptStatus == store.TranscriptDone {
		out.warnings = append(out.warnings, fmt.Sprintf("Transkrip otomatis tidak aktif, jadi transkrip %s hilang setelah dipotong.", c.Label))
	}
	iw, err := impactWarnings(ctx, tc, c)
	if err != nil {
		return out, err
	}
	out.warnings = append(out.warnings, iw...)
	if s0.project.TrimSilence && c.EditStart == nil && c.EditEnd == nil {
		out.warnings = append(out.warnings, fmt.Sprintf("Pangkas jeda otomatis tidak berlaku lagi untuk %s; potongan manual menggantikannya.", c.Label))
	}
	if s0.scoreOn && s0.arranged {
		out.warnings = append(out.warnings, fmt.Sprintf("Sampel gambar %s dianalisis ulang dan penilaian AI diperbarui setelah klip diproses.", c.Label))
	}
	return out, nil
}

func preparePotong(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Klip       string   `json:"klip"`
		Otomatis   flexBool `json:"otomatis"`
		BuangAwal  flexNum  `json:"buang_awal"`
		BuangAkhir flexNum  `json:"buang_akhir"`
	}
	if err := decodeArgs(raw, &a, []string{"buang_akhir", "buang_awal", "klip", "otomatis"}); err != nil {
		return proposal{}, err
	}
	for _, v := range []struct {
		n string
		f flexNum
	}{{"buang_awal", a.BuangAwal}, {"buang_akhir", a.BuangAkhir}} {
		if v.f.Set && (v.f.V < -30 || v.f.V > 600) {
			return proposal{}, argErr("%s harus antara −30 dan 600 detik.", v.n)
		}
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return proposal{}, err
	}
	awal, akhir := round3(a.BuangAwal.V), round3(a.BuangAkhir.V)
	var suggestion *score.Trim
	if a.Otomatis.V {
		if awal != 0 || akhir != 0 {
			return proposal{}, argErr("Gunakan otomatis tanpa buang_awal dan buang_akhir (kosongkan atau isi 0).")
		}
		if tc.snap.sum != nil {
			suggestion = tc.snap.sum.Reviews[c.ID].Cut
		}
		if suggestion == nil {
			return proposal{}, argErr("Belum ada saran potong otomatis yang cukup aman untuk %s.", c.Label)
		}
		awal, akhir = suggestion.Head, suggestion.Tail
	}
	plan, err := planCut(ctx, tc, c, awal, akhir)
	if err != nil {
		return proposal{}, err
	}
	if plan.noop {
		return proposal{NoCard: true, Text: "Tidak ada yang berubah: buang_awal dan buang_akhir 0."}, nil
	}
	if suggestion != nil {
		plan.args.Basis.AnalysisKey, err = c.AnalysisKey()
		if err != nil {
			return proposal{}, err
		}
		plan.detail = append(plan.detail, "Saran otomatis berdasarkan "+strings.Join(suggestion.Reasons, " dan ")+".")
	}
	part := func(v float64, where string) string {
		if v >= 0 {
			return fmt.Sprintf("buang %s dtk %s", fmtNum(v, 2), where)
		}
		return fmt.Sprintf("kembalikan %s dtk %s", fmtNum(-v, 2), where)
	}
	var parts []string
	if math.Abs(awal) >= 0.01 {
		parts = append(parts, part(awal, "awal"))
	}
	if math.Abs(akhir) >= 0.01 {
		p := part(akhir, "akhir")
		if len(parts) == 1 && (awal >= 0) == (akhir >= 0) {
			p = strings.TrimPrefix(strings.TrimPrefix(p, "buang "), "kembalikan ")
		}
		parts = append(parts, p)
	}
	return proposal{
		Title:    fmt.Sprintf("Potong %s: %s", c.Label, strings.Join(parts, " dan ")),
		Detail:   strings.Join(plan.detail, "\n"),
		Warnings: plan.warnings,
		Args:     plan.args,
	}, nil
}

func prepareBuangTepi(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Klip   string `json:"klip"`
		Bagian string `json:"bagian"`
	}
	if err := decodeArgs(raw, &a, []string{"bagian", "klip"}); err != nil {
		return proposal{}, err
	}
	bagian := strings.ToLower(strings.TrimSpace(a.Bagian))
	if bagian == "" {
		bagian = "keduanya"
	}
	if bagian != "awal_hitam" && bagian != "akhir_beku" && bagian != "keduanya" {
		return proposal{}, argErr("bagian harus awal_hitam, akhir_beku, atau keduanya.")
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return proposal{}, err
	}
	if c.Status != store.ClipReady {
		return proposal{}, argErr("%s belum siap (status: %s). Potong hanya untuk klip siap.", c.Label, wordClip(c.Status))
	}
	if tc.r.d.Edges == nil {
		return proposal{}, argErr("Pengukuran tepi tidak tersedia di server ini.")
	}
	info, err := tc.r.d.Edges.EdgeTimes(ctx, tc.r.d.Layout.Clip(tc.pid, c.ID), c.DurationSec)
	if err != nil {
		return proposal{}, err
	}
	var awal, akhir float64
	var extraWarn []string
	if info.BlackEnd != nil && bagian != "akhir_beku" {
		fps := float64(tc.snap.project.FPS)
		if fps <= 0 {
			fps = 30
		}
		awal = round3(*info.BlackEnd + 1/fps)
		if info.BlackCapped {
			awal = 3
			extraWarn = append(extraWarn, "Hitam masih berlanjut setelah 3 dtk; hanya 3 dtk pertama yang dibuang. Periksa klipnya.")
		}
	}
	if info.FreezeStart != nil && bagian != "awal_hitam" {
		akhir = round3(c.DurationSec - *info.FreezeStart)
		if akhir < 0.1 {
			akhir = 0
		}
	}
	if awal == 0 && akhir == 0 {
		var txt string
		switch bagian {
		case "awal_hitam":
			txt = fmt.Sprintf("Tidak ditemukan awal hitam (≥ 0,05 dtk) di %s.", c.Label)
		case "akhir_beku":
			txt = fmt.Sprintf("Tidak ditemukan akhir beku (≥ 0,5 dtk) di %s.", c.Label)
		default:
			txt = fmt.Sprintf("Tidak ditemukan awal hitam (≥ 0,05 dtk) maupun akhir beku (≥ 0,5 dtk) di %s.", c.Label)
		}
		return proposal{NoCard: true, Text: txt}, nil
	}
	plan, err := planCut(ctx, tc, c, awal, akhir)
	if err != nil {
		return proposal{}, err
	}
	plan.args.Bagian = bagian
	var title string
	switch {
	case awal > 0 && akhir > 0:
		title = fmt.Sprintf("Buang awal hitam %s dtk dan akhir beku %s dtk %s", fmtNum(awal, 2), fmtNum(akhir, 2), c.Label)
	case awal > 0:
		title = fmt.Sprintf("Buang %s dtk awal hitam %s", fmtNum(awal, 2), c.Label)
	default:
		title = fmt.Sprintf("Buang %s dtk akhir beku %s", fmtNum(akhir, 2), c.Label)
	}
	measured := "Hasil ukur:"
	if info.BlackEnd != nil {
		measured += fmt.Sprintf(" awal hitam sampai %s dtk;", fmtNum(*info.BlackEnd, 2))
	} else {
		measured += " tidak ada awal hitam;"
	}
	if info.FreezeStart != nil {
		measured += fmt.Sprintf(" akhir beku mulai %s dtk.", fmtNum(*info.FreezeStart, 2))
	} else {
		measured += " tidak ada akhir beku."
	}
	warnings := append(extraWarn, plan.warnings...)
	if len(plan.speech) > 0 {
		warnings = append(warnings, fmt.Sprintf("Masih ada ucapan di bagian yang dibuang (%s); suara itu ikut terbuang.", strings.Join(plan.speech, ", ")))
	}
	return proposal{
		Title:    title,
		Detail:   strings.Join(append(plan.detail, measured), "\n"),
		Warnings: warnings,
		Args:     plan.args,
	}, nil
}

func prepareVolume(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Klip   string  `json:"klip"`
		UbahDB flexNum `json:"ubah_db"`
	}
	if err := decodeArgs(raw, &a, []string{"klip", "ubah_db"}); err != nil {
		return proposal{}, err
	}
	if !a.UbahDB.Set {
		return proposal{}, argErr("Isi ubah_db (−12 sampai +6).")
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return proposal{}, err
	}
	if c.Status != store.ClipReady {
		return proposal{}, argErr("%s belum siap (status: %s).", c.Label, wordClip(c.Status))
	}
	if !c.HasAudio {
		return proposal{}, argErr("%s tidak punya suara.", c.Label)
	}
	d := math.Round(a.UbahDB.V*10) / 10
	if math.Abs(d) < 0.5 {
		return proposal{}, argErr("Perubahan di bawah 0,5 dB hampir tidak terdengar. Bila tidak ingin mengubah volume, jangan panggil atur_volume.")
	}
	total := math.Round((c.EditGainDB+d)*10) / 10
	if d < media.MinExtraGainDB || d > media.MaxExtraGainDB || total < media.MinExtraGainDB || total > media.MaxExtraGainDB {
		lo := media.MinExtraGainDB - c.EditGainDB
		hi := media.MaxExtraGainDB - c.EditGainDB
		return proposal{}, argErr("Volume tambahan %s sekarang %s; ubah_db hanya boleh %s sampai %s.",
			c.Label, dbText(c.EditGainDB), fmtSigned(lo, 1), "+"+strings.TrimPrefix(fmtNum(hi, 1), "+"))
	}
	detail := []string{fmt.Sprintf("Volume tambahan: %s → %s di atas normalisasi −14 LUFS.",
		strings.TrimSuffix(dbText(c.EditGainDB), " dB"), dbText(total))}
	if c.LoudnessLUFS != nil {
		detail = append(detail, fmt.Sprintf("Kenyaringan asli terukur: %s LUFS.", fmtSigned(*c.LoudnessLUFS, 1)))
	}
	detail = append(detail, "Limiter mencegah suara pecah, jadi kenaikan pada klip yang sudah keras terdengar lebih padat, bukan jauh lebih keras.")
	w, err := impactWarnings(ctx, tc, c)
	if err != nil {
		return proposal{}, err
	}
	w = append(w, "Transkrip tetap dipakai karena waktu klip tidak berubah.")
	title := fmt.Sprintf("Volume %s: %s", c.Label, dbText(d))
	return proposal{
		Title: title, Detail: strings.Join(detail, "\n"), Warnings: w,
		Args: clipEditArgs{ClipID: c.ID, Start: c.EditStart, End: c.EditEnd, GainDB: total, Basis: c.Basis()},
	}, nil
}

func prepareKembalikan(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Klip string `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return proposal{}, err
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return proposal{}, err
	}
	if c.Status != store.ClipReady && c.Status != store.ClipFailed {
		return proposal{}, argErr("%s belum siap (status: %s).", c.Label, wordClip(c.Status))
	}
	window := c.EditStart != nil || c.EditEnd != nil
	if !window && c.EditGainDB == 0 {
		return proposal{NoCard: true, Text: fmt.Sprintf("%s tidak punya potongan manual atau volume tambahan.", c.Label)}, nil
	}
	trim := "mati"
	if tc.snap.project.TrimSilence {
		trim = "aktif"
	}
	detail := fmt.Sprintf("Kembali ke potongan otomatis (pangkas jeda: %s) dan volume normal. Bagian file asli yang dipakai saat ini: %s–%s dtk.",
		trim, fmtNum(c.TrimStartSec, 2), fmtNum(c.TrimStartSec+c.DurationSec, 2))
	var w []string
	if window && c.HasAudio && tc.snap.sttOn {
		w = append(w, fmt.Sprintf("Transkrip %s dibuat ulang setelah potongan dikembalikan.", c.Label))
	}
	iw, err := impactWarnings(ctx, tc, c)
	if err != nil {
		return proposal{}, err
	}
	w = append(w, iw...)
	return proposal{
		Title: "Kembalikan potongan " + c.Label, Detail: detail, Warnings: w,
		Args: clipEditArgs{ClipID: c.ID, GainDB: 0, Basis: c.Basis()},
	}, nil
}

// segHash adalah sidik transkrip saat usulan dibuat.
func segHash(c store.Clip) string {
	raw, _ := json.Marshal(c.TranscriptSegments)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type transcriptArgs struct {
	ClipID    int64    `json:"clip_id"`
	Texts     []string `json:"texts"`
	BasisHash string   `json:"basis_hash"`
}

func prepareUbahTranskrip(_ context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Klip  string `json:"klip"`
		Baris []struct {
			Nomor flexNum `json:"nomor"`
			Teks  *string `json:"teks"`
		} `json:"baris"`
	}
	if err := decodeArgs(raw, &a, []string{"baris", "klip"}); err != nil {
		return proposal{}, err
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return proposal{}, err
	}
	if c.Status != store.ClipReady || c.TranscriptStatus != store.TranscriptDone {
		st := wordTranscript(c.TranscriptStatus)
		if c.Status != store.ClipReady {
			st = "klip " + wordClip(c.Status)
		}
		return proposal{}, argErr("Transkrip %s belum ada (status: %s).", c.Label, st)
	}
	if len(a.Baris) == 0 {
		return proposal{}, argErr("Isi baris yang diubah, misalnya [{\"nomor\":2,\"teks\":\"…\"}].")
	}
	if len(a.Baris) > 50 {
		return proposal{}, argErr("Paling banyak 50 baris sekali usul.")
	}
	n := len(c.TranscriptSegments)
	texts := make([]string, n)
	for i, s := range c.TranscriptSegments {
		texts[i] = s.Text
	}
	seen := map[int]bool{}
	for _, b := range a.Baris {
		no, err := intArg(b.Nomor, "nomor", 1, n, 0)
		if err != nil || no == 0 {
			return proposal{}, argErr("nomor baris harus 1 sampai %d.", n)
		}
		if seen[no] {
			return proposal{}, argErr("Baris %d disebut lebih dari sekali.", no)
		}
		seen[no] = true
		if b.Teks == nil {
			return proposal{}, argErr("Isi teks untuk baris %d (kosong untuk menghapus).", no)
		}
		t := strings.Join(strings.Fields(cleanControl(*b.Teks, 0)), " ")
		if utf8.RuneCountInString(t) > maxSegmentRunes {
			return proposal{}, argErr("Teks baris %d terlalu panjang (maksimal %d karakter).", no, maxSegmentRunes)
		}
		texts[no-1] = t
	}
	allEmpty := true
	for _, t := range texts {
		if strings.TrimSpace(t) != "" {
			allEmpty = false
		}
	}
	if allEmpty {
		return proposal{}, argErr("Transkrip tidak boleh dikosongkan semua. Untuk membuang ucapan, pakai potong_klip.")
	}
	var changes []string
	removed := 0
	for i, s := range c.TranscriptSegments {
		old := strings.Join(strings.Fields(s.Text), " ")
		if texts[i] == old {
			continue
		}
		if texts[i] == "" {
			removed++
			changes = append(changes, fmt.Sprintf("Baris %d: «%s» → (dihapus)", i+1, sanitize(old, 80)))
		} else {
			changes = append(changes, fmt.Sprintf("Baris %d: «%s» → «%s»", i+1, sanitize(old, 80), sanitize(texts[i], 80)))
		}
	}
	if len(changes) == 0 {
		return proposal{NoCard: true, Text: "Teks sama dengan transkrip sekarang."}, nil
	}
	detail := changes
	if len(detail) > 10 {
		detail = append(append([]string(nil), changes[:10]...), fmt.Sprintf("+%d perubahan lain", len(changes)-10))
	}
	var w []string
	subs := 0
	for _, o := range tc.snap.outputs {
		if !o.Subtitles || (o.Status != store.OutputDone && o.Status != store.OutputFailed) {
			continue
		}
		for _, p := range []*int64{o.HookClipID, o.BodyClipID, o.CTAClipID} {
			if p != nil && *p == c.ID {
				subs++
				break
			}
		}
	}
	if subs > 0 {
		w = append(w, fmt.Sprintf("Subtitle %d video bersubtitle yang memakai %s dirender ulang.", subs, c.Label))
	}
	if tc.snap.scoreOn && tc.snap.arranged {
		w = append(w, fmt.Sprintf("Penilaian AI untuk pasangan %s dihitung ulang.", c.Label))
	}
	if removed > 0 {
		w = append(w, "Baris kosong dihapus dari transkrip.")
	}
	return proposal{
		Title:  fmt.Sprintf("Ubah transkrip %s (%d baris)", c.Label, len(changes)),
		Detail: strings.Join(detail, "\n"), Warnings: w,
		Args: transcriptArgs{ClipID: c.ID, Texts: texts, BasisHash: segHash(c)},
	}, nil
}

func executeUbahTranskrip(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var a transcriptArgs
	if err := json.Unmarshal(eff.Args, &a); err != nil {
		return result{}, fmt.Errorf("argumen usulan rusak: %w", err)
	}
	st := tc.r.d.Store
	wctx := context.WithoutCancel(ctx)
	c, err := st.GetClip(wctx, a.ClipID)
	if errors.Is(err, store.ErrNotFound) {
		return result{Text: "Klip sudah dihapus."}, nil
	}
	if err != nil {
		return result{}, err
	}
	changed := fmt.Sprintf("Transkrip %s berubah sejak usulan dibuat; minta usulan baru.", c.Label)
	if segHash(c) != a.BasisHash {
		return result{Text: changed}, nil
	}
	edited, removed := 0, 0
	for i, s := range c.TranscriptSegments {
		if i >= len(a.Texts) {
			break
		}
		if a.Texts[i] == "" {
			removed++
		} else if a.Texts[i] != strings.Join(strings.Fields(s.Text), " ") {
			edited++
		}
	}
	before, _ := st.ListOutputs(wctx, tc.pid)
	_, err = st.EditTranscript(wctx, a.ClipID, a.Texts)
	switch {
	case errors.Is(err, store.ErrTranscriptBusy):
		return result{Text: fmt.Sprintf("Transkrip %s sedang diproses; coba lagi nanti.", c.Label)}, nil
	case errors.Is(err, store.ErrSegmentCount):
		return result{Text: changed}, nil
	case errors.Is(err, store.ErrNotFound):
		return result{Text: "Klip sudah dihapus."}, nil
	case err != nil:
		return result{}, err
	}
	if tc.r.d.Queue != nil {
		tc.r.d.Queue.Wake()
	}
	requeued := 0
	for _, o := range before {
		if !o.Subtitles || (o.Status != store.OutputDone && o.Status != store.OutputFailed) {
			continue
		}
		for _, p := range []*int64{o.HookClipID, o.BodyClipID, o.CTAClipID} {
			if p != nil && *p == c.ID {
				requeued++
				break
			}
		}
	}
	return result{OK: true, Refresh: true, Text: fmt.Sprintf("Transkrip %s diperbarui: %d baris diubah, %d dihapus. %d video bersubtitle diantrikan ulang.",
		c.Label, edited, removed, requeued)}, nil
}

func prepareUlangiTranskrip(_ context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Klip string `json:"klip"`
	}
	if err := decodeArgs(raw, &a, []string{"klip"}); err != nil {
		return proposal{}, err
	}
	if !tc.snap.sttOn {
		return proposal{}, argErr("Transkrip otomatis tidak aktif di server ini.")
	}
	c, err := resolveClip(tc.snap, a.Klip)
	if err != nil {
		return proposal{}, err
	}
	if c.Status != store.ClipReady {
		return proposal{}, argErr("%s belum siap (status: %s).", c.Label, wordClip(c.Status))
	}
	if !c.HasAudio {
		return proposal{}, argErr("%s tidak punya suara.", c.Label)
	}
	switch c.TranscriptStatus {
	case store.TranscriptNone, "", store.TranscriptDone, store.TranscriptFailed:
	default:
		return proposal{}, argErr("Transkrip %s sedang %s; tidak bisa diulang sekarang.", c.Label, wordTranscript(c.TranscriptStatus))
	}
	var w []string
	if c.TranscriptEdited {
		w = append(w, fmt.Sprintf("Editan manual transkrip %s akan hilang.", c.Label))
	}
	w = append(w, fmt.Sprintf("Subtitle video dan penilaian AI %s diperbarui setelah transkrip baru selesai.", c.Label))
	return proposal{Title: "Transkrip ulang " + c.Label, Warnings: w,
		Args: retryArgs{ClipID: c.ID, Basis: newRetryBasis(c)}}, nil
}

// retryArgs adalah argumen usulan ulangi_transkrip. Basis kosong pada
// usulan lama (sebelum basis dicatat): transkrip diulang tanpa pemeriksaan.
type retryArgs struct {
	ClipID int64       `json:"clip_id"`
	Basis  *retryBasis `json:"basis,omitempty"`
}

// retryBasis adalah keadaan transkrip saat usulan dibuat. Transkrip yang
// berubah sesudahnya (diedit manual, atau ubah_transkrip di batch yang
// sama) tidak boleh dibuang diam-diam oleh transkrip ulang.
type retryBasis struct {
	SegHash string `json:"seg_hash"`
	Status  string `json:"status"`
	Edited  bool   `json:"edited"`
}

func newRetryBasis(c store.Clip) *retryBasis {
	return &retryBasis{SegHash: segHash(c), Status: c.TranscriptStatus, Edited: c.TranscriptEdited}
}

func executeUlangiTranskrip(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var a retryArgs
	if err := json.Unmarshal(eff.Args, &a); err != nil {
		return result{}, fmt.Errorf("argumen usulan rusak: %w", err)
	}
	st := tc.r.d.Store
	var c store.Clip
	var err error
	if a.Basis == nil {
		c, err = st.RetryTranscript(context.WithoutCancel(ctx), a.ClipID)
	} else {
		c, err = st.RetryTranscriptIf(context.WithoutCancel(ctx), a.ClipID, func(now store.Clip) bool {
			return *newRetryBasis(now) == *a.Basis
		})
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return result{Text: "Klip sudah dihapus."}, nil
	case errors.Is(err, store.ErrTranscriptChanged):
		label := fmt.Sprintf("#%d", a.ClipID)
		if c2, err := st.GetClip(context.WithoutCancel(ctx), a.ClipID); err == nil {
			label = c2.Label
		}
		return result{Text: fmt.Sprintf("Transkrip %s berubah sejak usulan dibuat; minta usulan baru.", label)}, nil
	case errors.Is(err, store.ErrTranscriptBusy):
		label := fmt.Sprintf("#%d", a.ClipID)
		if c2, err := tc.r.d.Store.GetClip(context.WithoutCancel(ctx), a.ClipID); err == nil {
			label = c2.Label
		}
		return result{Text: fmt.Sprintf("Transkrip %s sedang diproses.", label)}, nil
	case err != nil:
		return result{}, err
	}
	if tc.r.d.Queue != nil {
		tc.r.d.Queue.Wake()
	}
	return result{OK: true, Refresh: true, Text: fmt.Sprintf("Transkrip %s diantrikan ulang.", c.Label)}, nil
}

func prepareSusun(_ context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct{}
	if err := decodeArgs(raw, &a, nil); err != nil {
		return proposal{}, err
	}
	s := tc.snap
	if s.arranged {
		return proposal{NoCard: true, Text: "Proyek sudah disusun; penilaian AI berjalan otomatis setiap kali klip berubah."}, nil
	}
	if len(s.planned) == 0 {
		return proposal{}, argErr("Belum ada kombinasi. Isi minimal dua bagian (Hook, Body, CTA) dulu.")
	}
	segCount := map[store.Segment]int{}
	notReady := 0
	visual := 0
	for _, c := range s.clips {
		if !score.Planned(c) {
			continue
		}
		segCount[c.Segment]++
		if s.scoreOn {
			if _, ok := score.Visual(c, tc.r.d.ScoreVersion); !ok {
				visual++
			}
		}
		if c.Status != store.ClipReady {
			notReady++
		}
	}
	slots := 0
	if segCount[store.SegmentBody] > 0 {
		slots += segCount[store.SegmentHook]
		if segCount[store.SegmentCTA] > 0 {
			slots += segCount[store.SegmentBody]
		}
	} else if segCount[store.SegmentCTA] > 0 {
		slots += segCount[store.SegmentHook]
	}
	pairs := map[string]bool{}
	for _, ref := range s.planned {
		for _, p := range score.PairsOf(ref.ClipIDs) {
			pairs[p.ID()] = true
		}
	}
	var w []string
	detail := "Saran mengikuti urutan asli."
	if !s.scoreOn {
		w = append(w, "Penilaian AI mati di server ini, jadi saran tetap dalam urutan asli.")
	} else {
		detail = fmt.Sprintf("Perkiraan panggilan AI untuk %d analisis visual klip, %d urutan lanjutan dan %d penilaian pasangan. Sampel gambar dan transkrip yang tersedia dikirim ke layanan AI.", visual, slots, len(pairs))
	}
	if notReady > 0 {
		w = append(w, fmt.Sprintf("%d klip masih diproses; penilaiannya menyusul setelah siap.", notReady))
	}
	return proposal{
		Title:    fmt.Sprintf("Susun %d kombinasi", len(s.planned)),
		Detail:   detail,
		Warnings: w,
		Args:     map[string]any{"project_id": tc.pid},
	}, nil
}

func executeSusun(ctx context.Context, tc *toolCtx, _ store.AgentEffect) (result, error) {
	if err := tc.r.d.Store.SetArranged(context.WithoutCancel(ctx), tc.pid); err != nil {
		return result{}, err
	}
	if tc.r.d.Queue != nil {
		tc.r.d.Queue.Wake()
	}
	return result{OK: true, Refresh: true, Text: "Proyek disusun. Penilaian AI berjalan di latar belakang."}, nil
}

type renderBasis struct {
	Removed   int    `json:"removed"`
	Rerender  int    `json:"rerender"`
	OrderHash string `json:"order_hash"`
}

type renderArgs struct {
	Keys      []string    `json:"keys"`
	Labels    []string    `json:"labels"`
	Subtitles bool        `json:"subtitles"`
	Top       bool        `json:"teratas,omitempty"`
	Basis     renderBasis `json:"basis"`
}

var clipEditTools = map[string]bool{"potong_klip": true, "buang_tepi_visual": true, "atur_volume": true, "kembalikan_potongan": true}

func unfinished(e store.AgentEffect) bool {
	switch e.Status {
	case store.EffectDiusulkan, store.EffectDisetujui, store.EffectDijalankan:
		return true
	}
	return false
}

func pendingClipEdit(effs []store.AgentEffect, args any) (store.AgentEffect, bool) {
	a, ok := args.(clipEditArgs)
	if !ok {
		return store.AgentEffect{}, false
	}
	for _, e := range effs {
		if !clipEditTools[e.Tool] || !unfinished(e) {
			continue
		}
		var old clipEditArgs
		if json.Unmarshal(e.Args, &old) == nil && old.ClipID == a.ClipID {
			return e, true
		}
	}
	return store.AgentEffect{}, false
}

func prepareRender(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Kombinasi flexList `json:"kombinasi"`
		Teratas   flexNum  `json:"teratas"`
		Subtitle  flexBool `json:"subtitle"`
	}
	if err := decodeArgs(raw, &a, []string{"kombinasi", "subtitle", "teratas"}); err != nil {
		return proposal{}, err
	}
	top := len(a.Kombinasi) == 0
	if top && a.Teratas.V == 0 {
		return proposal{}, argErr("Isi salah satu: kombinasi (daftar label) atau teratas (jumlah).")
	}
	s := tc.snap
	notAfterEdit := argErr("Render setelah potongan selesai diproses. Laporkan dulu hasil potongan ke pengguna; usulkan render di pesan berikutnya bila diminta.")
	for _, c := range s.clips {
		if score.Planned(c) && c.Status != store.ClipReady {
			return proposal{}, notAfterEdit
		}
	}
	if tc.t != nil {
		effs, err := tc.r.d.Store.RunEffects(ctx, tc.t.run.ID)
		if err != nil {
			return proposal{}, err
		}
		for _, e := range effs {
			if clipEditTools[e.Tool] && unfinished(e) {
				return proposal{}, notAfterEdit
			}
		}
	}
	if a.Subtitle.V && !s.sttOn {
		return proposal{}, argErr("Subtitle butuh transkrip otomatis, yang tidak aktif di server ini.")
	}
	if tc.r.d.Renderer == nil {
		return proposal{}, argErr("Render dari asisten tidak tersedia di server ini.")
	}
	var refs []score.ComboRef
	if top {
		n, err := intArg(a.Teratas, "teratas", 1, 50, 0)
		if err != nil {
			return proposal{}, err
		}
		if s.sum == nil || len(s.sum.Order) == 0 {
			return proposal{}, argErr("Belum ada saran AI; sebutkan label kombinasinya.")
		}
		refs = s.sum.Order[:min(n, len(s.sum.Order))]
	} else {
		if len(a.Kombinasi) > 50 {
			return proposal{}, argErr("Paling banyak 50 kombinasi sekali usul.")
		}
		seen := map[string]bool{}
		for _, l := range a.Kombinasi {
			ref, err := resolveCombo(s, l)
			if err != nil {
				return proposal{}, err
			}
			if !seen[ref.Key] {
				seen[ref.Key] = true
				refs = append(refs, ref)
			}
		}
	}
	args := renderArgs{Subtitles: a.Subtitle.V, Top: top}
	for _, r := range refs {
		args.Keys = append(args.Keys, r.Key)
		args.Labels = append(args.Labels, r.Label)
	}
	out, err := tc.r.d.Renderer.RenderCombos(ctx, tc.pid, RenderRequest{Keys: args.Keys, Subtitles: args.Subtitles, DryRun: true})
	var re *RenderError
	if errors.As(err, &re) {
		return proposal{}, argErr("Render belum bisa: %s", re.Msg)
	}
	if err != nil {
		return proposal{}, err
	}
	args.Basis = renderBasis{Removed: out.Removed, Rerender: out.Rerender}
	if top {
		args.Basis.OrderHash = out.OrderHash
	}
	if out.Queued == 0 && out.Removed == 0 {
		return proposal{NoCard: true, Text: "Semua kombinasi itu sudah punya video; tidak ada yang perlu dirender."}, nil
	}
	shown := args.Labels
	extra := ""
	if len(shown) > 5 {
		extra = fmt.Sprintf(", +%d", len(shown)-5)
		shown = shown[:5]
	}
	title := fmt.Sprintf("Render %d kombinasi: %s%s", len(args.Labels), strings.Join(shown, ", "), extra)
	var detail []string
	if out.Queued == 0 {
		detail = append(detail, "Semua kombinasi ini sudah punya video.")
	} else {
		detail = append(detail, fmt.Sprintf("Diantrikan baru: %d. Dirender ulang: %d. Sudah ada (tidak dirender ulang): %d. Subtitle: %s.",
			out.Queued-out.Rerender, out.Rerender, out.Existing, yaTidak(args.Subtitles)))
	}
	if top {
		detail = append(detail, "Urutan mengikuti saran AI saat usulan dibuat.")
	} else {
		detail = append(detail, "Urutan antrian mengikuti urutan di atas.")
	}
	if out.KeptStale > 0 {
		detail = append(detail, fmt.Sprintf("Video usang yang disimpan tetap ada: %d.", out.KeptStale))
	}
	var w []string
	if !s.arranged && s.scoreOn {
		w = append(w, "Render pertama juga memulai penilaian AI dengan mengirim transkrip dan sampel gambar klip ke layanan AI.")
	}
	if out.Removed > 0 {
		w = append(w, fmt.Sprintf("%d video usang yang tidak disimpan akan dihapus karena kombinasinya tidak berlaku lagi.", out.Removed))
	}
	if out.Rerender > 0 {
		w = append(w, fmt.Sprintf("%d video yang sudah ada akan dirender ulang (gagal sebelumnya atau pilihan subtitle berbeda) dan file lamanya ditimpa, termasuk yang bertanda simpan.", out.Rerender))
	}
	return proposal{Title: title, Detail: strings.Join(detail, "\n"), Warnings: w, Args: args}, nil
}

func executeRender(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var a renderArgs
	if err := json.Unmarshal(eff.Args, &a); err != nil {
		return result{}, fmt.Errorf("argumen usulan rusak: %w", err)
	}
	if tc.r.d.Renderer == nil {
		return result{Text: "Render dari asisten tidak tersedia di server ini."}, nil
	}
	// Basis usulan diperiksa oleh Check di dalam render yang sama (di bawah
	// mutex render proyek, sebelum apa pun ditulis), jadi tidak ada celah
	// antara pemeriksaan dan penulisan.
	req := RenderRequest{Keys: a.Keys, Subtitles: a.Subtitles, Check: func(pre RenderOutcome) error {
		switch {
		case pre.Removed > a.Basis.Removed:
			return renderStale("Jumlah video yang akan dihapus bertambah sejak usulan dibuat; minta usulan baru.")
		case pre.Rerender > a.Basis.Rerender:
			return renderStale("Jumlah video yang akan dirender ulang bertambah sejak usulan dibuat; minta usulan baru.")
		case a.Top && pre.OrderHash != a.Basis.OrderHash:
			return renderStale("Peringkat berubah sejak usulan dibuat; minta usulan baru.")
		}
		return nil
	}}
	out, err := tc.r.d.Renderer.RenderCombos(context.WithoutCancel(ctx), tc.pid, req)
	var stale renderStale
	if errors.As(err, &stale) {
		return result{Text: string(stale)}, nil
	}
	var re *RenderError
	if errors.As(err, &re) {
		return result{Text: sanitize(re.Msg, 300), Refresh: true}, nil
	}
	if isFKErr(err) {
		// Klip dihapus di tengah render: bukan tanda proyek hilang.
		return result{Text: "Klip berubah saat render diproses; periksa daftar video, lalu minta usulan baru bila perlu.", Refresh: true}, nil
	}
	if err != nil {
		return result{}, err
	}
	return result{OK: true, Refresh: true, Text: fmt.Sprintf("Diantrikan: %d video baru; %d dirender ulang; %d sudah ada; %d dihapus.",
		out.Queued-out.Rerender, out.Rerender, out.Existing, out.Removed)}, nil
}

// renderStale adalah penolakan basis render_kombinasi dari Check: keadaan
// proyek berubah sejak usulan dibuat dan tidak ada yang ditulis.
type renderStale string

func (e renderStale) Error() string { return string(e) }

type pickArgs struct {
	OutputIDs []int64 `json:"output_ids"`
	Pick      string  `json:"pick"`
}

func prepareTandai(_ context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		Video   flexList `json:"video"`
		Pilihan string   `json:"pilihan"`
	}
	if err := decodeArgs(raw, &a, []string{"pilihan", "video"}); err != nil {
		return proposal{}, err
	}
	pickMap := map[string]string{"simpan": store.PickKeep, "buang": store.PickDrop, "belum": store.PickNone}
	word := strings.ToLower(strings.TrimSpace(a.Pilihan))
	pick, ok := pickMap[word]
	if !ok {
		return proposal{}, argErr("pilihan harus simpan, buang, atau belum.")
	}
	if len(a.Video) == 0 {
		return proposal{}, argErr("Isi video (label seperti H1-B2-C3 atau #id).")
	}
	if len(a.Video) > 200 {
		return proposal{}, argErr("Paling banyak 200 video sekali usul.")
	}
	s := tc.snap
	live := liveKeys(s.clips)
	seen := map[int64]bool{}
	var targets []store.Output
	if pick == store.PickDrop {
		if err := requireOutputIDs(s, a.Video); err != nil {
			return proposal{}, err
		}
	}
	for _, ref := range a.Video {
		o, err := resolveOutput(s, ref)
		if err != nil {
			return proposal{}, err
		}
		if seen[o.ID] {
			continue
		}
		seen[o.ID] = true
		cur := o.Pick
		if cur == "" {
			cur = store.PickNone
		}
		if cur != pick {
			targets = append(targets, o)
		}
	}
	if len(targets) == 0 {
		return proposal{NoCard: true, Text: "Semua video itu sudah bertanda " + word + "."}, nil
	}
	var lines []string
	var ids []int64
	staleN, staleKeep, notDone := 0, 0, 0
	for i, o := range targets {
		ids = append(ids, o.ID)
		if i < 20 {
			lines = append(lines, fmt.Sprintf("#%d %s %s", o.ID, sanitize(o.Label, 40), wordOutput(o.Status)))
		}
		if o.StaleCombo(live) {
			staleN++
			if o.Pick == store.PickKeep {
				staleKeep++
			}
		}
		if o.Status != store.OutputDone {
			notDone++
		}
	}
	if len(targets) > 20 {
		lines = append(lines, fmt.Sprintf("+%d", len(targets)-20))
	}
	var w []string
	switch pick {
	case store.PickKeep:
		w = append(w, "Video yang disimpan ikut di ZIP 'hanya yang disimpan' dan tidak dihapus walau kombinasinya tidak berlaku lagi.")
	case store.PickDrop:
		w = append(w, "Video tidak langsung dihapus dan pilihannya bisa diubah lagi.")
		if staleN > 0 {
			w = append(w, fmt.Sprintf("%d video usang di antaranya akan dihapus permanen pada render berikutnya karena tidak disimpan.", staleN))
		}
	}
	if pick == store.PickNone && staleKeep > 0 {
		w = append(w, fmt.Sprintf("%d video usang akan dihapus permanen pada render berikutnya.", staleKeep))
	}
	if notDone > 0 {
		w = append(w, fmt.Sprintf("%d video belum selesai dirender; tandanya tetap berlaku setelah selesai.", notDone))
	}
	return proposal{
		Title:  fmt.Sprintf("Tandai %d video: %s", len(targets), word),
		Detail: strings.Join(lines, "\n"), Warnings: w,
		Args: pickArgs{OutputIDs: ids, Pick: pick},
	}, nil
}

func executeTandai(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var a pickArgs
	if err := json.Unmarshal(eff.Args, &a); err != nil {
		return result{}, fmt.Errorf("argumen usulan rusak: %w", err)
	}
	wctx := context.WithoutCancel(ctx)
	outs, err := tc.r.d.Store.ListOutputs(wctx, tc.pid)
	if err != nil {
		return result{}, err
	}
	exist := map[int64]bool{}
	for _, o := range outs {
		exist[o.ID] = true
	}
	var ids []int64
	for _, id := range a.OutputIDs {
		if exist[id] {
			ids = append(ids, id)
		}
	}
	if _, err := tc.r.d.Store.SetPicks(wctx, tc.pid, ids, a.Pick); err != nil {
		return result{}, err
	}
	word := wordPick(a.Pick)
	if len(ids) == len(a.OutputIDs) {
		return result{OK: true, Refresh: true, Text: fmt.Sprintf("%d video ditandai %s.", len(ids), word)}, nil
	}
	return result{OK: true, Refresh: true, Text: fmt.Sprintf("%d dari %d video ditandai %s; %d sudah tidak ada.",
		len(ids), len(a.OutputIDs), word, len(a.OutputIDs)-len(ids))}, nil
}

// dbText menulis desibel bertanda dengan minus U+2212: "+3,0 dB", "−4,0 dB".
func dbText(v float64) string { return strings.Replace(fmtDB(v), "-", "−", 1) }
