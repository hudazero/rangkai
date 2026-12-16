package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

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
    "teks_layar":{"type":"array","maxItems":4,"items":{"type":"object","properties":{
      "isi":{"type":"string","minLength":1,"maxLength":60},"tampil":{"type":"number","minimum":0},
      "durasi":{"type":"number","minimum":0},"posisi":{"type":"string","enum":["top","center","bottom"]},
      "gaya":{"type":"string","enum":["headline","badge","cta"]}},
      "required":["isi","tampil","durasi"],"additionalProperties":false}}},
    "required":["klip"],"additionalProperties":false}}},
  "required":["nama","alasan","segmen"],"additionalProperties":false}`

const effectFields = `"transisi":{"type":"object","properties":{
  "jenis":{"type":"string","enum":["cut","fade","dissolve"]},
  "durasi":{"type":"number","minimum":0,"maximum":1,"description":"Detik menuju segmen berikutnya. Maksimal separuh segmen terpendek."}},
  "required":["jenis"],"additionalProperties":false}`

// actionTools adalah alat aksi §6.5.
func actionTools() []*tool {
	return []*tool{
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
			desc:    "Usulkan draf video baru untuk ditinjau. Boleh mengulang klip atau memakai beberapa Body. Mulai dan selesai dalam detik sumber normalisasi, volume 0–1 default 1, transisi opsional (cut, fade, dissolve), dan teks_layar terpisah dari subtitle. Tampil teks dihitung dari awal segmen setelah dipotong dan tiap teks harus muat tanpa bertumpuk. Persetujuan hanya menyimpan draf.",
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
	}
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
		return proposal{}, argErr("Transkrip tidak boleh dikosongkan semua.")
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

func unfinished(e store.AgentEffect) bool {
	switch e.Status {
	case store.EffectDiusulkan, store.EffectDisetujui, store.EffectDijalankan:
		return true
	}
	return false
}

func pendingClipEdit(effs []store.AgentEffect, tool string, args any) (store.AgentEffect, bool) {
	switch a := args.(type) {
	case transcriptArgs:
		for _, e := range effs {
			if e.Tool != tool || !unfinished(e) {
				continue
			}
			var old transcriptArgs
			if json.Unmarshal(e.Args, &old) == nil && old.ClipID == a.ClipID {
				return e, true
			}
		}
	case retryArgs:
		for _, e := range effs {
			if e.Tool != tool || !unfinished(e) {
				continue
			}
			var old retryArgs
			if json.Unmarshal(e.Args, &old) == nil && old.ClipID == a.ClipID {
				return e, true
			}
		}
	}
	return store.AgentEffect{}, false
}
