package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func fptr(v float64) *float64 { return &v }

// setOutputState mengubah status dan pilihan output langsung di database.
func setOutputState(t *testing.T, st *Store, id int64, status, pick string) {
	t.Helper()
	if _, err := st.db.ExecContext(context.Background(),
		`UPDATE outputs SET status = ?, pick = ? WHERE id = ?`, status, pick, id); err != nil {
		t.Fatal(err)
	}
}

func setQueuePos(t *testing.T, st *Store, id, pos int64) {
	t.Helper()
	if _, err := st.db.ExecContext(context.Background(),
		`UPDATE outputs SET queue_pos = ? WHERE id = ?`, pos, id); err != nil {
		t.Fatal(err)
	}
}

// editFixture: proyek dengan klip hook/body/cta siap.
type editFixture struct {
	p              Project
	hook, body, ct Clip
}

func newEditFixture(t *testing.T, st *Store) editFixture {
	t.Helper()
	f := editFixture{p: mustProject(t, st)}
	clips := make([]Clip, 3)
	for i, seg := range []Segment{SegmentHook, SegmentBody, SegmentCTA} {
		c := mustClip(t, st, f.p.ID, seg)
		mustReady(t, st, c.ID, ClipMedia{DurationSec: 4, TrimStartSec: 0.25, SrcDuration: 5})
		clips[i] = mustGetClip(t, st, c.ID)
	}
	f.hook, f.body, f.ct = clips[0], clips[1], clips[2]
	return f
}

func (f editFixture) output(t *testing.T, st *Store, key string, hook *Clip) Output {
	t.Helper()
	n := NewOutput{ProjectID: f.p.ID, BodyClipID: ptr(f.body.ID), CTAClipID: ptr(f.ct.ID), ComboKey: key, Label: key}
	if hook != nil {
		n.HookClipID = ptr(hook.ID)
	}
	return mustOutput(t, st, n)
}

func TestSetClipEditBusy(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	f := newEditFixture(t, st)
	edit := ClipEdit{Start: fptr(1)}

	for _, status := range []string{"uploading", "queued", "processing"} {
		if _, err := st.db.ExecContext(ctx, `UPDATE clips SET status = ? WHERE id = ?`, status, f.hook.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.SetClipEdit(ctx, f.hook.ID, edit, f.hook.Basis()); !errors.Is(err, ErrClipBusy) {
			t.Errorf("status %s: err = %v, ingin ErrClipBusy", status, err)
		}
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE clips SET status = 'ready', transcript_status = 'processing' WHERE id = ?`, f.hook.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SetClipEdit(ctx, f.hook.ID, edit, f.hook.Basis()); !errors.Is(err, ErrClipBusy) {
		t.Errorf("transkrip processing: err = %v, ingin ErrClipBusy", err)
	}
	if got := mustGetClip(t, st, f.hook.ID); got.EditStart != nil {
		t.Error("edit tersimpan padahal ditolak")
	}
	if _, _, err := st.SetClipEdit(ctx, 9999, edit, ClipBasis{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("klip asing: %v", err)
	}
	if _, err := st.ClipOutputImpact(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("ClipOutputImpact klip asing: %v", err)
	}
}

func TestSetClipEditBasisChanged(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	f := newEditFixture(t, st)
	b := f.hook.Basis()
	if b.TrimStartSec != 0.25 || b.DurationSec != 4 || b.EditStart != nil {
		t.Fatalf("basis = %+v", b)
	}

	changes := map[string]func(*ClipBasis){
		"trim":       func(b *ClipBasis) { b.TrimStartSec = 0.3 },
		"durasi":     func(b *ClipBasis) { b.DurationSec = 4.01 },
		"gain":       func(b *ClipBasis) { b.EditGainDB = 1 },
		"nil vs 0":   func(b *ClipBasis) { b.EditStart = fptr(0) },
		"akhir nil0": func(b *ClipBasis) { b.EditEnd = fptr(0) },
	}
	for name, change := range changes {
		bb := f.hook.Basis()
		change(&bb)
		if _, _, err := st.SetClipEdit(ctx, f.hook.ID, ClipEdit{GainDB: 2}, bb); !errors.Is(err, ErrClipChanged) {
			t.Errorf("%s: err = %v, ingin ErrClipChanged", name, err)
		}
	}

	// Klip dengan edit tersimpan: basis harus memuat nilai yang sama.
	if _, err := st.db.ExecContext(ctx,
		`UPDATE clips SET edit_start = 0, edit_end = 3.5 WHERE id = ?`, f.body.ID); err != nil {
		t.Fatal(err)
	}
	body := mustGetClip(t, st, f.body.ID)
	stale := body.Basis()
	stale.EditStart = nil
	if _, _, err := st.SetClipEdit(ctx, f.body.ID, ClipEdit{}, stale); !errors.Is(err, ErrClipChanged) {
		t.Errorf("0 vs nil: err = %v", err)
	}
	if _, _, err := st.SetClipEdit(ctx, f.body.ID, ClipEdit{}, body.Basis()); err != nil {
		t.Errorf("basis sama: %v", err)
	}
}

func TestSetClipEditFailedClipAllowed(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	f := newEditFixture(t, st)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE clips SET status = 'failed', error = 'potongan terlalu pendek', attempts = 3 WHERE id = ?`, f.hook.ID); err != nil {
		t.Fatal(err)
	}
	c, _, err := st.SetClipEdit(ctx, f.hook.ID, ClipEdit{}, f.hook.Basis())
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != ClipQueued || c.Error != "" || c.Attempts != 0 {
		t.Errorf("klip gagal setelah edit: status=%s error=%q attempts=%d", c.Status, c.Error, c.Attempts)
	}
}

func TestSetClipEditRenderingAllowed(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	f := newEditFixture(t, st)
	o := f.output(t, st, "r", &f.hook)
	setOutputState(t, st, o.ID, OutputRendering, PickNone)
	before := mustGet(t, st, o.ID)

	_, out, err := st.SetClipEdit(ctx, f.hook.ID, ClipEdit{GainDB: 3}, f.hook.Basis())
	if err != nil {
		t.Fatal(err)
	}
	if out != (ClipEditOutcome{Rendering: 1}) {
		t.Errorf("outcome = %+v", out)
	}
	got := mustGet(t, st, o.ID)
	if got.Status != OutputRendering || got.Rev != before.Rev+1 || got.QueuePos != before.QueuePos {
		t.Errorf("output rendering: status=%s rev=%d→%d pos=%d→%d", got.Status, before.Rev, got.Rev, before.QueuePos, got.QueuePos)
	}
	// Render lama selesai dengan rev lama → diantrikan ulang.
	if _, err := st.FinishOutput(ctx, o.ID, before.Rev, 10, 100); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, st, o.ID); got.Status != OutputQueued {
		t.Errorf("FinishOutput rev lama: status = %s, ingin queued", got.Status)
	}
}

func TestSetClipEditSuccess(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	// Antrian proyek lain yang sudah ada.
	other := newEditFixture(t, st)
	oq := other.output(t, st, "lain", &other.hook)
	setQueuePos(t, st, oq.ID, 40)

	f := newEditFixture(t, st)
	done1 := f.output(t, st, "d1", &f.hook)
	failed := f.output(t, st, "f1", &f.hook)
	done2 := f.output(t, st, "d2", &f.hook)
	queued := f.output(t, st, "q1", &f.hook)
	unrelated := f.output(t, st, "u1", nil)
	setOutputState(t, st, done1.ID, OutputDone, PickKeep)
	setOutputState(t, st, failed.ID, OutputFailed, PickNone)
	setOutputState(t, st, done2.ID, OutputDone, PickDrop)
	setOutputState(t, st, unrelated.ID, OutputDone, PickKeep)
	// Urutan queue_pos lama: done2 < done1 = failed (id menentukan).
	setQueuePos(t, st, done2.ID, 1)
	setQueuePos(t, st, done1.ID, 5)
	setQueuePos(t, st, failed.ID, 5)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE outputs SET error = 'x', attempts = 2 WHERE id = ?`, failed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE clips SET error = 'lama', attempts = 2 WHERE id = ?`, f.hook.ID); err != nil {
		t.Fatal(err)
	}

	snap := map[int64]Output{}
	for _, o := range []Output{oq, done1, failed, done2, queued, unrelated} {
		snap[o.ID] = mustGet(t, st, o.ID)
	}
	var maxPos int64
	if err := st.db.QueryRowContext(ctx, `SELECT MAX(queue_pos) FROM outputs`).Scan(&maxPos); err != nil {
		t.Fatal(err)
	}

	impact, err := st.ClipOutputImpact(ctx, f.hook.ID)
	if err != nil {
		t.Fatal(err)
	}
	for id, o := range snap {
		if got := mustGet(t, st, id); !reflect.DeepEqual(got, o) {
			t.Errorf("ClipOutputImpact menulis output %d", id)
		}
	}

	edit := ClipEdit{Start: fptr(0.5), End: fptr(3.75), GainDB: -2}
	c, out, err := st.SetClipEdit(ctx, f.hook.ID, edit, f.hook.Basis())
	if err != nil {
		t.Fatal(err)
	}
	want := ClipEditOutcome{Requeued: 3, Rendering: 0, Kept: 1}
	if out != want || impact != want {
		t.Errorf("outcome = %+v, impact = %+v, ingin %+v", out, impact, want)
	}
	if c.Status != ClipQueued || c.Attempts != 0 || c.Error != "" || c.EditStart == nil || *c.EditStart != 0.5 ||
		c.EditEnd == nil || *c.EditEnd != 3.75 || c.EditGainDB != -2 {
		t.Errorf("klip = status %s attempts %d error %q edit %v %v %v",
			c.Status, c.Attempts, c.Error, c.EditStart, c.EditEnd, c.EditGainDB)
	}

	// Diantrikan ulang dengan queue_pos baru, urut queue_pos,id lama.
	order := []Output{done2, done1, failed}
	for i, o := range order {
		got := mustGet(t, st, o.ID)
		if got.Status != OutputQueued || got.Rev != snap[o.ID].Rev+1 || got.Error != "" {
			t.Errorf("output %s: status=%s rev=%d error=%q", o.Label, got.Status, got.Rev, got.Error)
		}
		if got.QueuePos != maxPos+1+int64(i) {
			t.Errorf("output %s: queue_pos = %d, ingin %d", o.Label, got.QueuePos, maxPos+1+int64(i))
		}
		if got.Pick != snap[o.ID].Pick {
			t.Errorf("output %s: pick berubah", o.Label)
		}
	}
	var attempts int
	if err := st.db.QueryRowContext(ctx, `SELECT attempts FROM outputs WHERE id = ?`, failed.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Errorf("attempts output gagal = %d", attempts)
	}
	for _, o := range []Output{oq, queued, unrelated} {
		if got := mustGet(t, st, o.ID); !reflect.DeepEqual(got, snap[o.ID]) {
			t.Errorf("output %s berubah: %+v → %+v", o.Label, snap[o.ID], got)
		}
	}
}

func TestClipOutputImpactParity(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	f := newEditFixture(t, st)
	states := []struct{ status, pick string }{
		{OutputDone, PickKeep}, {OutputDone, PickNone}, {OutputFailed, PickKeep},
		{OutputRendering, PickKeep}, {OutputRendering, PickNone}, {OutputQueued, PickKeep},
	}
	for i, s := range states {
		o := f.output(t, st, fmt.Sprintf("k%d", i), &f.hook)
		setOutputState(t, st, o.ID, s.status, s.pick)
	}
	// Klip body juga dipakai semua output, tetapi yang diedit hook.
	impact, err := st.ClipOutputImpact(ctx, f.hook.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, out, err := st.SetClipEdit(ctx, f.hook.ID, ClipEdit{GainDB: 1}, f.hook.Basis())
	if err != nil {
		t.Fatal(err)
	}
	if impact != out || out != (ClipEditOutcome{Requeued: 3, Rendering: 2, Kept: 2}) {
		t.Errorf("impact = %+v, outcome = %+v", impact, out)
	}
	if zero, err := st.ClipOutputImpact(ctx, f.p.ID+1000); !errors.Is(err, ErrNotFound) || zero != (ClipEditOutcome{}) {
		t.Errorf("klip tidak ada: %+v %v", zero, err)
	}
}

func TestRequeueClipKeepsAttempts(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	c := mustClip(t, st, p.ID, SegmentHook)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE clips SET status = 'processing', attempts = 2, error = 'x' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.RequeueClip(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	got := mustGetClip(t, st, c.ID)
	if got.Status != ClipQueued || got.Attempts != 2 || got.Error != "x" {
		t.Errorf("RequeueClip: status=%s attempts=%d error=%q", got.Status, got.Attempts, got.Error)
	}
}

func TestFinishClipKeepVision(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	c := mustClip(t, st, mustProject(t, st).ID, SegmentBody)
	mustReady(t, st, c.ID, ClipMedia{HasAudio: true})
	rev := mustGetClip(t, st, c.ID).MediaRevision
	if err := st.SaveVision(ctx, c.ID, rev, "v1", `{"x":1}`, []byte("jpeg")); err != nil {
		t.Fatal(err)
	}
	before := mustGetClip(t, st, c.ID)
	sheet := func() (b []byte) {
		t.Helper()
		if err := st.db.QueryRowContext(ctx, `SELECT vision_sheet FROM clips WHERE id = ?`, c.ID).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}

	mustReady(t, st, c.ID, ClipMedia{HasAudio: true, KeepVision: true})
	got := mustGetClip(t, st, c.ID)
	if got.MediaRevision != rev || got.VisionVersion != "v1" || got.VisionJSON != `{"x":1}` || string(sheet()) != "jpeg" {
		t.Errorf("keep: revisi %d (ingin %d) versi %q json %q kartu %q", got.MediaRevision, rev, got.VisionVersion, got.VisionJSON, sheet())
	}
	if mustAnalysisKey(t, got) != mustAnalysisKey(t, before) {
		t.Error("keep: AnalysisKey berubah, pasangan akan dinilai ulang")
	}

	mustReady(t, st, c.ID, ClipMedia{HasAudio: true})
	got = mustGetClip(t, st, c.ID)
	if got.MediaRevision != rev+1 || got.VisionVersion != "" || got.VisionJSON != "" || sheet() != nil {
		t.Errorf("tanpa keep: revisi %d versi %q json %q kartu %q", got.MediaRevision, got.VisionVersion, got.VisionJSON, sheet())
	}
}

func mustAnalysisKey(t *testing.T, c Clip) string {
	t.Helper()
	key, err := c.AnalysisKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestFinishClipKeepTranscript(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)

	setDone := func(id int64) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, `UPDATE clips SET transcript_status = 'done', transcript_lang = 'id',
			transcript_segments = '[{"start":0,"end":1,"text":"halo"}]', transcript_edited = 1,
			edit_start = 0.5, edit_end = 1.5, edit_gain_db = 2, status = 'processing' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}

	// KeepTranscript + done → semua kolom transkrip tetap.
	a := mustClip(t, st, p.ID, SegmentHook)
	mustReady(t, st, a.ID, ClipMedia{HasAudio: true})
	setDone(a.ID)
	before := mustGetClip(t, st, a.ID)
	mustReady(t, st, a.ID, ClipMedia{HasAudio: true, QueueTranscript: true, KeepTranscript: true, SrcDuration: 7.5})
	got := mustGetClip(t, st, a.ID)
	if got.TranscriptStatus != TranscriptDone || got.TranscriptLang != "id" || !got.TranscriptEdited ||
		len(got.TranscriptSegments) != len(before.TranscriptSegments) || len(got.TranscriptSegments) != 1 {
		t.Errorf("keep+done: status=%s lang=%q edited=%v segs=%d", got.TranscriptStatus, got.TranscriptLang,
			got.TranscriptEdited, len(got.TranscriptSegments))
	}
	if got.SrcDuration != 7.5 {
		t.Errorf("src_duration = %v", got.SrcDuration)
	}
	if got.EditStart == nil || *got.EditStart != 0.5 || got.EditEnd == nil || *got.EditEnd != 1.5 || got.EditGainDB != 2 {
		t.Errorf("edit_* berubah: %v %v %v", got.EditStart, got.EditEnd, got.EditGainDB)
	}

	// KeepTranscript + none → jalur biasa.
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, b.ID, ClipMedia{HasAudio: true, QueueTranscript: true, KeepTranscript: true})
	if got := mustGetClip(t, st, b.ID); got.TranscriptStatus != TranscriptQueued {
		t.Errorf("keep+none: status = %s, ingin queued", got.TranscriptStatus)
	}
	c := mustClip(t, st, p.ID, SegmentCTA)
	mustReady(t, st, c.ID, ClipMedia{HasAudio: false, KeepTranscript: true})
	if got := mustGetClip(t, st, c.ID); got.TranscriptStatus != TranscriptSkipped {
		t.Errorf("keep+none tanpa audio: status = %s, ingin skipped", got.TranscriptStatus)
	}

	// Tanpa KeepTranscript → direset.
	setDone(a.ID)
	mustReady(t, st, a.ID, ClipMedia{HasAudio: true, QueueTranscript: true, SrcDuration: 8})
	got = mustGetClip(t, st, a.ID)
	if got.TranscriptStatus != TranscriptQueued || got.TranscriptLang != "" || got.TranscriptEdited ||
		len(got.TranscriptSegments) != 0 {
		t.Errorf("tanpa keep: status=%s lang=%q edited=%v segs=%d", got.TranscriptStatus, got.TranscriptLang,
			got.TranscriptEdited, len(got.TranscriptSegments))
	}
	if got.SrcDuration != 8 || got.EditStart == nil || *got.EditStart != 0.5 {
		t.Errorf("src_duration=%v edit_start=%v", got.SrcDuration, got.EditStart)
	}
	setDone(a.ID)
	mustReady(t, st, a.ID, ClipMedia{HasAudio: true})
	if got := mustGetClip(t, st, a.ID); got.TranscriptStatus != TranscriptNone {
		t.Errorf("tanpa keep dan tanpa antri: status = %s, ingin none", got.TranscriptStatus)
	}
}
