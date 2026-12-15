package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

// toolKind membedakan alat baca dan alat aksi (usulan).
type toolKind int

const (
	kindRead toolKind = iota
	kindAction
)

// result adalah hasil alat baca atau eksekusi usulan.
type result struct {
	Text    string
	Summary string
	OK      bool
	Image   *clipImage
	Refresh bool // kirim event segarkan
}

func (r result) summary() string {
	if r.Summary != "" {
		return r.Summary
	}
	s, _, _ := strings.Cut(r.Text, "\n")
	return s
}

type clipImage struct {
	id, revision int64
	caption, url string
}

// proposal adalah hasil prepare alat aksi.
type proposal struct {
	Title    string
	Detail   string
	Warnings []string
	Args     any // disimpan sebagai JSON kanonik
	// NoCard: tidak ada yang perlu diusulkan; Text dikirim ke model (ok=1).
	NoCard bool
	Text   string
	Alike  []string
	Drafts []store.Draft
}

// argError adalah kesalahan argumen yang pesannya boleh dibaca model.
type argError struct{ msg string }

func (e *argError) Error() string { return e.msg }

func argErr(format string, a ...any) error { return &argError{fmt.Sprintf(format, a...)} }

// toolCtx adalah konteks satu pemanggilan alat.
type toolCtx struct {
	r        *Runner
	t        *turn // nil di RunToolForTest
	snap     *snapshot
	pid      int64
	effectID int64
}

// tool adalah satu alat agen.
type tool struct {
	name    string
	kind    toolKind
	desc    string
	schema  string
	generic string // label umum bila argumen rusak
	label   func(raw json.RawMessage) string
	read    func(ctx context.Context, tc *toolCtx, raw json.RawMessage) (result, error)
	prepare func(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error)
	execute func(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error)
	fields  []string
}

var (
	registry   map[string]*tool
	toolOrder  []string
	toolDefsAI []ai.ToolDef
)

func init() {
	all := append(readTools(), actionTools()...)
	registry = make(map[string]*tool, len(all))
	for _, t := range all {
		var sch struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal([]byte(t.schema), &sch); err != nil {
			panic("skema alat " + t.name + " rusak: " + err.Error())
		}
		for k := range sch.Properties {
			t.fields = append(t.fields, k)
		}
		sort.Strings(t.fields)
		registry[t.name] = t
		toolOrder = append(toolOrder, t.name)
		toolDefsAI = append(toolDefsAI, ai.ToolDef{
			Name: t.name, Description: t.desc, Parameters: json.RawMessage(t.schema),
		})
	}
}

// allToolDefs mengembalikan definisi semua alat untuk model.
func allToolDefs() []ai.ToolDef { return toolDefsAI }

// labelFor menghitung label aktivitas alat (≤ 80 rune).
func (t *tool) labelFor(raw json.RawMessage) string {
	l := ""
	if t.label != nil {
		l = t.label(raw)
	}
	if l == "" {
		l = t.generic
	}
	return truncRunes(sanitize(l, 0), 80)
}

// ---- argumen ----

// decodeArgs membaca argumen alat ke v dengan DisallowUnknownFields.
func decodeArgs(raw json.RawMessage, v any, fields []string) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return argErr("Argumen bukan JSON yang valid.")
	}
	if _, ok := probe["_rusak"]; ok {
		return argErr("Argumen bukan JSON yang valid.")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		msg := err.Error()
		if i := strings.Index(msg, "unknown field "); i >= 0 {
			name := strings.Trim(msg[i+len("unknown field "):], `"`)
			acc := "tidak ada"
			if len(fields) > 0 {
				acc = strings.Join(fields, ", ")
			}
			return argErr("Argumen tidak dikenal: %s. Argumen yang diterima: %s.", sanitize(name, 40), acc)
		}
		var fe *flexError
		if errors.As(err, &fe) {
			return argErr("%s", fe.msg)
		}
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return argErr("Argumen %s bertipe salah.", te.Field)
		}
		return argErr("Argumen bukan JSON yang valid.")
	}
	return nil
}

// flexError adalah galat tipe longgar.
type flexError struct{ msg string }

func (e *flexError) Error() string { return e.msg }

// flexNum menerima angka JSON atau string angka ("1,5", "2 dtk", "-3db").
type flexNum struct {
	V   float64
	Set bool
}

func (f *flexNum) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*f = flexNum{}
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return &flexError{"Angka tidak bisa dibaca."}
		}
		s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(str), " ", ""))
		for _, suf := range []string{"dtk", "db", "s"} {
			s = strings.TrimSuffix(s, suf)
		}
		s = strings.ReplaceAll(s, ",", ".")
		s = strings.Replace(s, "−", "-", 1)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return &flexError{fmt.Sprintf("Angka %s tidak bisa dibaca.", sanitize(strings.Trim(string(b), `"`), 30))}
	}
	*f = flexNum{V: v, Set: true}
	return nil
}

// flexList menerima array string (atau angka) maupun satu string; string
// berisi koma dipecah.
type flexList []string

func (l *flexList) UnmarshalJSON(b []byte) error {
	var out []string
	add := func(s string) {
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	b = bytes.TrimSpace(b)
	switch {
	case string(b) == "null":
	case len(b) > 0 && b[0] == '[':
		var items []json.RawMessage
		if err := json.Unmarshal(b, &items); err != nil {
			return &flexError{"Daftar tidak bisa dibaca."}
		}
		for _, it := range items {
			var s string
			if err := json.Unmarshal(it, &s); err != nil {
				s = strings.TrimSpace(string(it))
			}
			add(s)
		}
	case len(b) > 0 && b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return &flexError{"Daftar tidak bisa dibaca."}
		}
		add(s)
	default:
		add(string(b))
	}
	*l = out
	return nil
}

// flexBool menerima true/false atau "ya"/"tidak"/"true"/"false".
type flexBool struct {
	V   bool
	Set bool
}

func (f *flexBool) UnmarshalJSON(b []byte) error {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(string(b)), `"`))
	switch s {
	case "null", "":
		*f = flexBool{}
	case "true", "ya":
		*f = flexBool{V: true, Set: true}
	case "false", "tidak":
		*f = flexBool{V: false, Set: true}
	default:
		return &flexError{"Nilai ya/tidak tidak bisa dibaca."}
	}
	return nil
}

// intArg memeriksa angka bulat dalam [lo, hi]; tidak diisi → def.
func intArg(f flexNum, name string, lo, hi, def int) (int, error) {
	if !f.Set {
		return def, nil
	}
	if f.V != math.Trunc(f.V) || f.V < float64(lo) || f.V > float64(hi) {
		return 0, argErr("%s harus bilangan bulat %d sampai %d.", name, lo, hi)
	}
	return int(f.V), nil
}

// normRef menyeragamkan rujukan klip/video: trim, huruf besar, tanpa spasi.
func normRef(s string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
}

// normCombo menyeragamkan label kombinasi.
func normCombo(s string) string {
	s = normRef(s)
	return strings.NewReplacer("–", "-", "—", "-", "_", "-").Replace(s)
}

// ---- resolusi ----

var clipLabelRe = regexp.MustCompile(`^[HBC][0-9]{1,3}$`)

// resolveClip mencari klip dari rujukan model.
func resolveClip(s *snapshot, ref string) (store.Clip, error) {
	r := normRef(ref)
	shown := sanitize(r, 40)
	if strings.HasPrefix(r, "#") {
		id, err := strconv.ParseInt(r[1:], 10, 64)
		if err == nil {
			for _, c := range s.clips {
				if c.ID == id {
					return c, nil
				}
			}
		}
		return store.Clip{}, clipMissing(s, shown)
	}
	if !clipLabelRe.MatchString(r) {
		return store.Clip{}, clipMissing(s, shown)
	}
	var found []store.Clip
	for _, c := range s.clips {
		if c.Label == r {
			found = append(found, c)
		}
	}
	switch len(found) {
	case 0:
		return store.Clip{}, clipMissing(s, shown)
	case 1:
		return found[0], nil
	}
	lines := []string{fmt.Sprintf("Label %s dimiliki lebih dari satu klip; pakai #id:", shown)}
	for _, c := range found {
		lines = append(lines, fmt.Sprintf("#%d %s %s %s", c.ID, c.Label, wordClip(c.Status), fileCell(c, 60)))
	}
	return store.Clip{}, &argError{strings.Join(lines, "\n")}
}

func clipMissing(s *snapshot, shown string) error {
	if len(s.clips) == 0 {
		return argErr("Klip %s tidak ada. Proyek belum punya klip.", shown)
	}
	var labels []string
	for i, c := range s.clips {
		if i >= 60 {
			labels = append(labels, "…")
			break
		}
		labels = append(labels, c.Label)
	}
	return argErr("Klip %s tidak ada. Klip yang ada: %s.", shown, strings.Join(labels, ", "))
}

// resolveClips meresolusi daftar klip (lo..hi item, unik).
func resolveClips(s *snapshot, refs flexList, lo, hi int) ([]store.Clip, error) {
	if len(refs) < lo {
		return nil, argErr("Isi klip (label seperti H1, B2, C1).")
	}
	var out []store.Clip
	seen := map[int64]bool{}
	for _, ref := range refs {
		c, err := resolveClip(s, ref)
		if err != nil {
			return nil, err
		}
		if !seen[c.ID] {
			seen[c.ID] = true
			out = append(out, c)
		}
	}
	if len(out) > hi {
		return nil, argErr("Paling banyak %d klip sekali panggil.", hi)
	}
	return out, nil
}

// oneClip meresolusi tepat satu klip.
func oneClip(s *snapshot, refs flexList) (store.Clip, error) {
	if len(refs) != 1 {
		return store.Clip{}, argErr("Isi tepat satu klip (label seperti C2).")
	}
	return resolveClip(s, refs[0])
}

// resolveCombo mencari kombinasi yang direncanakan dari labelnya.
func resolveCombo(s *snapshot, ref string) (score.ComboRef, error) {
	r := normCombo(ref)
	shown := sanitize(r, 40)
	for _, c := range s.planned {
		if normCombo(c.Label) == r {
			return c, nil
		}
	}
	byID := s.byID()
	for _, c := range score.Combos(s.clips, nil) {
		if normCombo(c.Label) != r {
			continue
		}
		var why []string
		for _, id := range c.ClipIDs {
			cl := byID[id]
			switch {
			case cl.Status == store.ClipFailed:
				why = append(why, "klip "+cl.Label+" gagal")
			case cl.DuplicateOf != nil:
				why = append(why, "klip "+cl.Label+" duplikat")
			}
		}
		if len(why) == 0 {
			why = append(why, "ada klip yang belum siap")
		}
		return score.ComboRef{}, argErr("Kombinasi %s tidak bisa dipakai: %s.", shown, strings.Join(why, ", "))
	}
	return score.ComboRef{}, argErr("Kombinasi %s tidak ada.", shown)
}

// outputLine menulis "#31 H1-B2-C1 selesai simpan usang".
func outputLine(o store.Output, live map[string]bool) string {
	l := fmt.Sprintf("#%d %s %s %s", o.ID, sanitize(o.Label, 40), wordOutput(o.Status), wordPick(o.Pick))
	if o.StaleCombo(live) {
		l += " usang"
	}
	return l
}

// resolveOutput mencari video dari #id atau label.
func resolveOutput(s *snapshot, ref string) (store.Output, error) {
	r := normCombo(ref)
	shown := sanitize(r, 40)
	if strings.HasPrefix(r, "#") {
		id, err := strconv.ParseInt(r[1:], 10, 64)
		if err == nil {
			for _, o := range s.outputs {
				if o.ID == id {
					return o, nil
				}
			}
		}
		return store.Output{}, argErr("Video %s tidak ada.", shown)
	}
	var found []store.Output
	for _, o := range s.outputs {
		if normCombo(o.Label) == r {
			found = append(found, o)
		}
	}
	switch len(found) {
	case 0:
		return store.Output{}, argErr("Video %s tidak ada.", shown)
	case 1:
		return found[0], nil
	}
	live := liveKeys(s.clips)
	lines := []string{fmt.Sprintf("Label %s dimiliki lebih dari satu video; pakai #id:", shown)}
	for _, o := range found {
		lines = append(lines, outputLine(o, live))
	}
	return store.Output{}, &argError{strings.Join(lines, "\n")}
}

// requireOutputIDs menolak rujukan video selain #id.
func requireOutputIDs(s *snapshot, refs []string) error {
	live := liveKeys(s.clips)
	var lines []string
	for _, ref := range refs {
		r := normCombo(ref)
		if strings.HasPrefix(r, "#") {
			continue
		}
		n := len(lines)
		for _, o := range s.outputs {
			if normCombo(o.Label) == r {
				lines = append(lines, outputLine(o, live))
			}
		}
		if len(lines) == n {
			lines = append(lines, fmt.Sprintf("Video %s tidak ada.", sanitize(r, 40)))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return argErr("Untuk menandai buang, pakai #id video (label bisa dimiliki lebih dari satu video). Yang cocok:\n%s",
		strings.Join(lines, "\n"))
}

// ---- hasil ----

// truncResult memotong teks hasil ke max rune di batas baris.
func truncResult(text string, max int) string {
	if max <= 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	lines := strings.Split(text, "\n")
	budget := max - 100
	var b strings.Builder
	used := 0
	kept := 0
	for _, l := range lines {
		n := utf8.RuneCountInString(l) + 1
		if used+n > budget {
			break
		}
		b.WriteString(l)
		b.WriteByte('\n')
		used += n
		kept++
	}
	if kept == 0 {
		return truncRunes(text, budget) + fmt.Sprintf("\n[dipotong: %d baris lain tidak ditampilkan; persempit permintaan]", len(lines)-1)
	}
	fmt.Fprintf(&b, "[dipotong: %d baris lain tidak ditampilkan; persempit permintaan]", len(lines)-kept)
	return b.String()
}

// redactPath membuang folder data dari pesan galat (salinan logika
// worker.redactRoot; agen tidak boleh mengimpor worker).
func redactPath(msg, root string) string {
	abs, err := filepath.Abs(root)
	if err != nil || root == "" {
		return msg
	}
	abs = strings.TrimRight(abs, `\/`)
	if abs == "" {
		return msg
	}
	for _, prefix := range []string{abs, filepath.ToSlash(abs)} {
		for _, sep := range []string{`\`, "/"} {
			msg = strings.ReplaceAll(msg, prefix+sep, "")
		}
	}
	return msg
}

// safeErr adalah teks galat untuk model/UI: tanpa path dan dipotong.
func (r *Runner) safeErr(err error) string {
	return truncRunes(cleanControl(ai.Redact(redactPath(err.Error(), r.d.Layout.Root)), 0), 300)
}

// ---- label ----

// refsOf mengambil daftar rujukan dari argumen mentah (untuk label).
func refsOf(raw json.RawMessage, field string) []string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	v, ok := m[field]
	if !ok {
		return nil
	}
	var l flexList
	if json.Unmarshal(v, &l) != nil {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, s := range l {
		out = append(out, truncRunes(normRef(s), 12))
	}
	return out
}

// shortList menyingkat daftar: "H1, H2, +3".
func shortList(items []string) string {
	if len(items) <= 3 {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:2], ", ") + fmt.Sprintf(", +%d", len(items)-2)
}

// clipLabel membuat label "prefix H1, B2" dari argumen klip.
func clipLabel(prefix string) func(json.RawMessage) string {
	return func(raw json.RawMessage) string {
		refs := refsOf(raw, "klip")
		if len(refs) == 0 {
			return ""
		}
		return prefix + " " + shortList(refs)
	}
}

// ---- eksekusi aksi klip ----

// clipEditArgs adalah argumen kanonik potong_klip, buang_tepi_visual,
// atur_volume, dan kembalikan_potongan.
type clipEditArgs struct {
	ClipID int64           `json:"clip_id"`
	Start  *float64        `json:"start"`
	End    *float64        `json:"end"`
	GainDB float64         `json:"gain_db"`
	Bagian string          `json:"bagian,omitempty"`
	Basis  store.ClipBasis `json:"basis"`
}

// executeClipEdit adalah execute bersama keempat aksi klip.
func executeClipEdit(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var a clipEditArgs
	if err := json.Unmarshal(eff.Args, &a); err != nil {
		return result{}, fmt.Errorf("argumen usulan rusak: %w", err)
	}
	return applyClipEdit(ctx, tc, a)
}

// applyClipEdit menjalankan SetClipEdit lalu (bila bisa) menunggu klip
// selesai dinormalisasi ulang (§6.2).
func applyClipEdit(ctx context.Context, tc *toolCtx, a clipEditArgs) (result, error) {
	r := tc.r
	st := r.d.Store
	wctx := context.WithoutCancel(ctx)
	c, out, err := st.SetClipEdit(wctx, a.ClipID, store.ClipEdit{Start: a.Start, End: a.End, GainDB: a.GainDB}, a.Basis)
	switch {
	case errors.Is(err, store.ErrClipBusy):
		return result{Text: "Klip sedang diupload atau diproses; coba lagi setelah selesai."}, nil
	case errors.Is(err, store.ErrClipChanged):
		return result{Text: "Klip berubah sejak usulan dibuat; minta usulan baru."}, nil
	case errors.Is(err, store.ErrNotFound):
		return result{Text: "Klip sudah dihapus."}, nil
	case err != nil:
		return result{}, err
	}
	if r.d.Queue != nil {
		r.d.Queue.Wake()
	}
	if tc.t != nil {
		tc.t.emitSegarkan()
	}
	label := c.Label
	saved := result{OK: true, Refresh: true,
		Text: fmt.Sprintf("Perubahan tersimpan. %s masih antri/diproses; hasil akhirnya terlihat di halaman proyek.", label)}
	if r.lim.ClipWait <= 0 {
		return saved, nil
	}
	if busy, err := r.workerBusy(wctx, tc.pid, c.ID); err != nil {
		return result{}, err
	} else if busy {
		return result{OK: true, Refresh: true,
			Text: "Potongan tersimpan dan diantrikan; akan diproses sesudah render yang sedang berjalan."}, nil
	}

	start := time.Now()
	if tc.t != nil {
		tc.t.emitStep(fmt.Sprintf("eff%d", tc.effectID), tc.t.lastTool, "Menunggu "+label+" selesai diproses", "berjalan", nil, "", 0)
		defer func() { tc.t.waited += time.Since(start) }()
	}
	deadline := time.NewTimer(r.lim.ClipWait)
	defer deadline.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return result{OK: true, Refresh: true, Text: "Aksi dijalankan; pemantauan dihentikan."}, nil
		case <-deadline.C:
			return saved, nil
		case <-tick.C:
		}
		now, err := st.GetClip(wctx, c.ID)
		if errors.Is(err, store.ErrNotFound) {
			return result{Text: "Klip sudah dihapus.", Refresh: true}, nil
		}
		if err != nil {
			return result{}, err
		}
		switch now.Status {
		case store.ClipReady:
			return result{OK: true, Refresh: true, Text: editDoneText(now, a.Basis, out)}, nil
		case store.ClipFailed:
			return result{Refresh: true, Text: fmt.Sprintf(
				"%s gagal diproses setelah diubah: %s. Potongan bisa dikembalikan dengan kembalikan_potongan.",
				label, wrapData("error "+label, now.Error, 300))}, nil
		}
	}
}

// editDoneText menulis laporan aksi klip yang selesai diproses.
func editDoneText(c store.Clip, basis store.ClipBasis, out store.ClipEditOutcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Selesai. %s: durasi %s → %s. Bagian file asli: %s–%s dtk. Volume tambahan %s. Transkrip: %s.",
		c.Label, fmtNum(basis.DurationSec, 2), fmtSec(c.DurationSec),
		fmtNum(c.TrimStartSec, 2), fmtNum(c.TrimStartSec+c.DurationSec, 2), fmtDB(c.EditGainDB),
		wordTranscript(c.TranscriptStatus))
	if out.Requeued > 0 {
		fmt.Fprintf(&b, " Video diantrikan render ulang: %d", out.Requeued)
		if out.Kept > 0 {
			fmt.Fprintf(&b, " (%d di antaranya bertanda simpan; sementara tampil 'Dirender ulang' di grid)", out.Kept)
		} else {
			b.WriteString(" (sementara tampil 'Dirender ulang' di grid)")
		}
		b.WriteString(".")
	}
	if out.Rendering > 0 {
		fmt.Fprintf(&b, " Video yang sedang dirender dan akan diulang: %d.", out.Rendering)
	}
	return b.String()
}

// workerBusy: worker sedang mengerjakan pekerjaan panjang sehingga menunggu
// klip tidak ada gunanya.
func (r *Runner) workerBusy(ctx context.Context, projectID, clipID int64) (bool, error) {
	if r.d.Queue != nil && r.d.Queue.Paused() != "" {
		return true, nil
	}
	n, err := r.d.Store.CountOutputsByStatus(ctx, store.OutputRendering)
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	clips, err := r.d.Store.ListClips(ctx, projectID)
	if err != nil {
		return false, err
	}
	other := 0
	for _, c := range clips {
		if c.ID != clipID && (c.Status == store.ClipQueued || c.Status == store.ClipProcessing) {
			other++
		}
	}
	return other > 3, nil
}

// canonicalJSON menulis ulang JSON dengan kunci terurut dan tanpa spasi.
func canonicalJSON(raw []byte) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(bytes.TrimSpace(raw))
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// sanitizeArgs membersihkan argumen mentah untuk UI: setiap string lewat
// sanitize, JSON ≤ 2000 rune (bila lebih, dikirim sebagai string terpotong).
func sanitizeArgs(raw json.RawMessage) json.RawMessage {
	var v any
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &v) != nil {
		return json.RawMessage(`{}`)
	}
	v = sanitizeValue(v)
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	if utf8.RuneCount(b) > 2000 {
		b, _ = json.Marshal(truncRunes(string(b), 2000))
	}
	return b
}

func sanitizeValue(v any) any {
	switch x := v.(type) {
	case string:
		return sanitize(x, 500)
	case []any:
		for i := range x {
			x[i] = sanitizeValue(x[i])
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[sanitize(k, 60)] = sanitizeValue(val)
		}
		return out
	}
	return v
}
