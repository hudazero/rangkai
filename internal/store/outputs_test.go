package store

import (
	"context"
	"fmt"
	"testing"
)

func TestWouldRequeueParity(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	f := newEditFixture(t, st)

	cases := []struct {
		status        string
		had, want     bool // subtitle tersimpan, subtitle diminta
		wouldRequeue  bool
		statusAfterUp string
	}{
		{OutputFailed, false, false, true, OutputQueued},
		{OutputFailed, true, false, true, OutputQueued},
		{OutputDone, false, true, true, OutputQueued},
		{OutputDone, true, false, true, OutputQueued},
		{OutputDone, false, false, false, OutputDone},
		{OutputDone, true, true, false, OutputDone},
		{OutputQueued, false, false, false, OutputQueued},
		{OutputQueued, true, false, true, OutputQueued},
		{OutputRendering, false, false, false, OutputRendering},
		{OutputRendering, false, true, true, OutputRendering},
	}
	for i, c := range cases {
		name := fmt.Sprintf("%s sub %v→%v", c.status, c.had, c.want)
		key := fmt.Sprintf("w%d", i)
		n := NewOutput{ProjectID: f.p.ID, HookClipID: ptr(f.hook.ID), BodyClipID: ptr(f.body.ID),
			CTAClipID: ptr(f.ct.ID), ComboKey: key, Label: key, Subtitles: c.had}
		o := mustOutput(t, st, n)
		setOutputState(t, st, o.ID, c.status, PickNone)
		before := mustGet(t, st, o.ID)

		if got := WouldRequeue(before, c.want); got != c.wouldRequeue {
			t.Errorf("%s: WouldRequeue = %v, ingin %v", name, got, c.wouldRequeue)
		}
		n.Subtitles = c.want
		queued, err := st.UpsertOutput(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		after := mustGet(t, st, o.ID)
		if queued != WouldRequeue(before, c.want) {
			t.Errorf("%s: UpsertOutput queued = %v, WouldRequeue = %v", name, queued, WouldRequeue(before, c.want))
		}
		if bumped := after.Rev != before.Rev; bumped != c.wouldRequeue {
			t.Errorf("%s: render_rev naik = %v, ingin %v", name, bumped, c.wouldRequeue)
		}
		if after.Status != c.statusAfterUp {
			t.Errorf("%s: status setelah upsert = %s, ingin %s", name, after.Status, c.statusAfterUp)
		}
	}
}

func TestCountOutputsByStatus(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	a := newEditFixture(t, st)
	b := newEditFixture(t, st)
	set := func(f editFixture, key, status string) {
		o := f.output(t, st, key, &f.hook)
		setOutputState(t, st, o.ID, status, PickNone)
	}
	set(a, "a1", OutputDone)
	set(a, "a2", OutputDone)
	set(a, "a3", OutputQueued)
	set(b, "b1", OutputDone)
	set(b, "b2", OutputFailed)
	set(b, "b3", OutputRendering)

	for status, want := range map[string]int{
		OutputDone: 3, OutputQueued: 1, OutputFailed: 1, OutputRendering: 1, "lain": 0,
	} {
		got, err := st.CountOutputsByStatus(ctx, status)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("CountOutputsByStatus(%s) = %d, ingin %d", status, got, want)
		}
	}
}
