package store

import (
	"context"
	"errors"
	"testing"

	"rangkai/internal/subtitle"
)

func TestTranscriptQueueLifecycle(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	voice := mustClip(t, st, p.ID, SegmentHook)
	mute := mustClip(t, st, p.ID, SegmentBody)
	pending := mustClip(t, st, p.ID, SegmentCTA)
	mustReady(t, st, voice.ID, ClipMedia{HasAudio: true})
	mustReady(t, st, mute.ID, ClipMedia{HasAudio: false})

	if c, _ := st.GetClip(ctx, voice.ID); c.TranscriptStatus != TranscriptNone || len(c.TranscriptSegments) != 0 {
		t.Fatalf("klip baru: status %q segmen %v", c.TranscriptStatus, c.TranscriptSegments)
	}
	if n, err := st.QueueTranscripts(ctx); err != nil || n != 1 {
		t.Fatalf("QueueTranscripts = %d, %v; ingin 1", n, err)
	}
	if c, _ := st.GetClip(ctx, mute.ID); c.TranscriptStatus != TranscriptSkipped {
		t.Errorf("klip tanpa audio: %q", c.TranscriptStatus)
	}
	if c, _ := st.GetClip(ctx, pending.ID); c.TranscriptStatus != TranscriptNone {
		t.Errorf("klip belum siap tidak boleh diantrikan: %q", c.TranscriptStatus)
	}

	c, ok, err := st.ClaimTranscript(ctx)
	if err != nil || !ok || c.ID != voice.ID || c.TranscriptStatus != TranscriptProcessing {
		t.Fatalf("claim: %+v ok=%v err=%v", c, ok, err)
	}
	if _, ok, _ := st.ClaimTranscript(ctx); ok {
		t.Fatal("antrian seharusnya kosong")
	}

	segs := []subtitle.Segment{{Start: 0, End: 1, Text: "Halo"}, {Start: 1, End: 2, Text: "semua"}}
	if found, err := st.FinishTranscript(ctx, c.ID, "id", segs); err != nil || !found {
		t.Fatalf("finish: found=%v err=%v", found, err)
	}
	c, _ = st.GetClip(ctx, voice.ID)
	if c.TranscriptStatus != TranscriptDone || c.TranscriptLang != "id" || len(c.TranscriptSegments) != 2 || c.TranscriptSegments[1].Text != "semua" {
		t.Fatalf("hasil: %+v", c)
	}

	// Edit: jumlah baris harus sama; baris kosong membuang segmen.
	if _, err := st.EditTranscript(ctx, c.ID, []string{"satu"}); !errors.Is(err, ErrSegmentCount) {
		t.Fatalf("jumlah salah: err %v", err)
	}
	c, err = st.EditTranscript(ctx, c.ID, []string{"  Halo   kak ", " "})
	if err != nil {
		t.Fatal(err)
	}
	if !c.TranscriptEdited || len(c.TranscriptSegments) != 1 || c.TranscriptSegments[0].Text != "Halo kak" || c.TranscriptSegments[0].End != 1 {
		t.Fatalf("setelah edit: %+v", c)
	}
	if _, err := st.EditTranscript(ctx, mute.ID, nil); !errors.Is(err, ErrTranscriptBusy) {
		t.Errorf("edit klip tanpa transkrip: err %v", err)
	}
	if _, err := st.EditTranscript(ctx, 999, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("edit klip hilang: err %v", err)
	}

	// Ulangi transkrip; gagal; ulangi lagi.
	if _, err := st.RetryTranscript(ctx, mute.ID); !errors.Is(err, ErrTranscriptBusy) {
		t.Errorf("ulang klip tanpa audio: err %v", err)
	}
	if _, err := st.RetryTranscript(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("ulang klip hilang: err %v", err)
	}
	if c, err = st.RetryTranscript(ctx, voice.ID); err != nil || c.TranscriptStatus != TranscriptQueued {
		t.Fatalf("retry: %q err %v", c.TranscriptStatus, err)
	}
	if _, err := st.RetryTranscript(ctx, voice.ID); !errors.Is(err, ErrTranscriptBusy) {
		t.Errorf("ulang saat masih antri: err %v", err)
	}
	c, _, _ = st.ClaimTranscript(ctx)
	if err := st.FailTranscript(ctx, c.ID, "kuota habis"); err != nil {
		t.Fatal(err)
	}
	if c, _ = st.GetClip(ctx, voice.ID); c.TranscriptStatus != TranscriptFailed || c.TranscriptError != "kuota habis" {
		t.Fatalf("gagal: %+v", c)
	}
	// Normalisasi ulang membuang transkrip lama.
	mustReady(t, st, voice.ID, ClipMedia{HasAudio: true})
	if c, _ = st.GetClip(ctx, voice.ID); c.TranscriptStatus != TranscriptNone || c.TranscriptError != "" {
		t.Errorf("setelah normalisasi ulang: %+v", c)
	}
	// Dengan STT aktif, klip langsung masuk antrian transkrip saat siap.
	mustReady(t, st, voice.ID, ClipMedia{HasAudio: true, QueueTranscript: true})
	if c, _ = st.GetClip(ctx, voice.ID); c.TranscriptStatus != TranscriptQueued {
		t.Errorf("QueueTranscript: status %q, ingin queued", c.TranscriptStatus)
	}
	mustReady(t, st, mute.ID, ClipMedia{HasAudio: false, QueueTranscript: true})
	if c, _ = st.GetClip(ctx, mute.ID); c.TranscriptStatus != TranscriptSkipped {
		t.Errorf("tanpa audio: status %q, ingin skipped", c.TranscriptStatus)
	}
}

func TestFinishTranscriptDropsStaleResult(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	c := mustClip(t, st, p.ID, SegmentHook)
	mustReady(t, st, c.ID, ClipMedia{HasAudio: true})
	st.QueueTranscripts(ctx)
	claimed, _, _ := st.ClaimTranscript(ctx)

	// Klip dihapus selama transkrip berjalan.
	if err := st.DeleteClip(ctx, claimed.ID); err != nil {
		t.Fatal(err)
	}
	if found, err := st.FinishTranscript(ctx, claimed.ID, "id", nil); err != nil || found {
		t.Fatalf("found=%v err=%v; ingin false", found, err)
	}
}

func TestRecoverTranscripts(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	a := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, a.ID, ClipMedia{HasAudio: true})
	mustReady(t, st, b.ID, ClipMedia{HasAudio: true})
	st.QueueTranscripts(ctx)
	st.ClaimTranscript(ctx) // a: processing, b: queued

	if err := st.RecoverTranscripts(ctx, true); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.GetClip(ctx, a.ID); c.TranscriptStatus != TranscriptQueued {
		t.Errorf("STT aktif: transkrip terhenti harus antri lagi, status %q", c.TranscriptStatus)
	}
	if err := st.RecoverTranscripts(ctx, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{a.ID, b.ID} {
		if c, _ := st.GetClip(ctx, id); c.TranscriptStatus != TranscriptNone {
			t.Errorf("STT nonaktif: klip %d status %q, ingin none", id, c.TranscriptStatus)
		}
	}
}

func TestSubtitledOutputsWaitAndRerender(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, h.ID, ClipMedia{HasAudio: true})
	mustReady(t, st, b.ID, ClipMedia{HasAudio: false})
	st.QueueTranscripts(ctx)

	n := NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1", Subtitles: true}
	if q, err := st.UpsertOutput(ctx, n); err != nil || !q {
		t.Fatalf("upsert: q=%v err=%v", q, err)
	}
	// Transkrip H1 masih antri: output bersubtitle menunggu.
	if _, ok, _ := st.ClaimQueuedOutput(ctx); ok {
		t.Fatal("output bersubtitle tidak boleh dirender sebelum transkrip selesai")
	}
	c, _, _ := st.ClaimTranscript(ctx)
	if _, ok, _ := st.ClaimQueuedOutput(ctx); ok {
		t.Fatal("output bersubtitle tidak boleh dirender saat transkrip diproses")
	}
	st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0, End: 1, Text: "Halo"}})

	o, ok, err := st.ClaimQueuedOutput(ctx)
	if err != nil || !ok || !o.Subtitles {
		t.Fatalf("claim: %+v ok=%v err=%v", o, ok, err)
	}

	// Transkrip diedit selama render: hasil render lama diantrikan ulang.
	if _, err := st.EditTranscript(ctx, h.ID, []string{"Halo kak"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputRendering || got.Rev == o.Rev {
		t.Fatalf("saat render: status %q rev %d (lama %d)", got.Status, got.Rev, o.Rev)
	}
	if _, err := st.FinishOutput(ctx, o.ID, o.Rev, 3, 100); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputQueued {
		t.Fatalf("render dengan rev lama harus antri lagi, status %q", got.Status)
	}
	o, _, _ = st.ClaimQueuedOutput(ctx)
	if _, err := st.FinishOutput(ctx, o.ID, o.Rev, 3, 100); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputDone {
		t.Fatalf("status %q, ingin done", got.Status)
	}

	// Mengedit transkrip setelah selesai merender ulang output bersubtitle.
	if _, err := st.EditTranscript(ctx, h.ID, []string{"Halo kakak"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputQueued {
		t.Fatalf("setelah edit: status %q, ingin queued", got.Status)
	}
	o, _, _ = st.ClaimQueuedOutput(ctx)
	st.FinishOutput(ctx, o.ID, o.Rev, 3, 100)

	// Upsert dengan opsi sama tidak merender ulang; opsi berubah merender ulang.
	if q, _ := st.UpsertOutput(ctx, n); q {
		t.Fatal("opsi sama tidak boleh merender ulang")
	}
	n.Subtitles = false
	if q, _ := st.UpsertOutput(ctx, n); !q {
		t.Fatal("opsi subtitle berubah harus merender ulang")
	}
	got, _ := st.GetOutput(ctx, o.ID)
	if got.Status != OutputQueued || got.Subtitles {
		t.Fatalf("setelah ganti opsi: %+v", got)
	}

	// Output bersubtitle yang gagal diantrikan lagi saat transkrip berubah.
	n.Subtitles = true
	st.UpsertOutput(ctx, n)
	o, _, _ = st.ClaimQueuedOutput(ctx)
	st.FailOutput(ctx, o.ID, o.Rev, "transkrip gagal")
	if _, err := st.EditTranscript(ctx, h.ID, []string{"Halo"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputQueued || got.Error != "" {
		t.Fatalf("output gagal setelah edit: status %q error %q", got.Status, got.Error)
	}
	n.Subtitles = false
	st.UpsertOutput(ctx, n)

	// Output tanpa subtitle tidak ikut dirender ulang saat transkrip diedit.
	o, _, _ = st.ClaimQueuedOutput(ctx)
	st.FinishOutput(ctx, o.ID, o.Rev, 3, 100)
	st.EditTranscript(ctx, h.ID, []string{"Halo lagi"})
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputDone {
		t.Fatalf("output tanpa subtitle: status %q, ingin done", got.Status)
	}
}

func TestFailOutputWithStaleRevRequeues(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	mustReady(t, st, h.ID, ClipMedia{})
	n := NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), ComboKey: "k", Label: "H1"}
	st.UpsertOutput(ctx, n)
	o, _, _ := st.ClaimQueuedOutput(ctx)

	n.Subtitles = true
	if q, _ := st.UpsertOutput(ctx, n); !q {
		t.Fatal("ganti opsi saat render harus dicatat")
	}
	if err := st.FailOutput(ctx, o.ID, o.Rev, "rusak"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetOutput(ctx, o.ID)
	if got.Status != OutputQueued || got.Error != "" || !got.Subtitles {
		t.Fatalf("status %q error %q subtitles %v; ingin antri ulang", got.Status, got.Error, got.Subtitles)
	}
}

// RetryTranscriptIf hanya mengantrikan ulang bila klip masih sama dengan
// yang diperiksa; bila tidak, transkrip dibiarkan utuh.
func TestRetryTranscriptIf(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	voice := mustClip(t, st, p.ID, SegmentHook)
	mustReady(t, st, voice.ID, ClipMedia{HasAudio: true})
	if _, err := st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	c, _, _ := st.ClaimTranscript(ctx)
	if _, err := st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0, End: 1, Text: "Halo"}}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	if _, err := st.RetryTranscriptIf(ctx, voice.ID, func(now Clip) bool {
		calls++
		return false
	}); !errors.Is(err, ErrTranscriptChanged) {
		t.Fatalf("basis beda: err %v", err)
	}
	if c, _ = st.GetClip(ctx, voice.ID); calls != 1 || c.TranscriptStatus != TranscriptDone || c.TranscriptSegments[0].Text != "Halo" {
		t.Fatalf("transkrip berubah walau basis beda: %+v (cek %d kali)", c, calls)
	}
	if _, err := st.RetryTranscriptIf(ctx, 999, func(Clip) bool { return true }); !errors.Is(err, ErrNotFound) {
		t.Errorf("klip hilang: err %v", err)
	}
	c, err := st.RetryTranscriptIf(ctx, voice.ID, func(now Clip) bool { return now.TranscriptSegments[0].Text == "Halo" })
	if err != nil || c.TranscriptStatus != TranscriptQueued {
		t.Fatalf("basis sama: %q err %v", c.TranscriptStatus, err)
	}
	if _, err := st.RetryTranscriptIf(ctx, voice.ID, func(Clip) bool { return true }); !errors.Is(err, ErrTranscriptBusy) {
		t.Errorf("ulang saat masih antri: err %v", err)
	}
}
