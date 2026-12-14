package store

import (
	"context"
	"testing"
)

// oldUpdatedAt dipasang ke updated_at supaya perubahan apa pun pasti terlihat,
// walau tes berjalan dalam milidetik yang sama.
const oldUpdatedAt = "2000-01-01T00:00:00.000Z"

func TestSetPicks(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b1 := mustClip(t, st, p.ID, SegmentBody)
	b2 := mustClip(t, st, p.ID, SegmentBody)
	oh := mustClip(t, st, other.ID, SegmentHook)
	ob := mustClip(t, st, other.ID, SegmentBody)
	o1 := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b1.ID), ComboKey: "1", Label: "H1-B1"})
	o2 := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b2.ID), ComboKey: "2", Label: "H1-B2"})
	o3 := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), ComboKey: "3", Label: "H1"})
	foreign := mustOutput(t, st, NewOutput{ProjectID: other.ID, HookClipID: ptr(oh.ID), BodyClipID: ptr(ob.ID), ComboKey: "1", Label: "H1-B1"})
	if _, err := st.db.ExecContext(ctx, `UPDATE outputs SET updated_at = ?`, oldUpdatedAt); err != nil {
		t.Fatal(err)
	}

	pickOf := func(id int64) string {
		t.Helper()
		o, err := st.GetOutput(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if o.UpdatedAt != oldUpdatedAt {
			t.Fatalf("output %d: updated_at berubah menjadi %q", id, o.UpdatedAt)
		}
		return o.Pick
	}

	// ID proyek lain dan ID yang tidak ada diabaikan tanpa error.
	n, err := st.SetPicks(ctx, p.ID, []int64{o1.ID, o2.ID, foreign.ID, 9999}, PickKeep)
	if err != nil || n != 2 {
		t.Fatalf("SetPicks keep: %d berubah, err %v; ingin 2", n, err)
	}
	if pickOf(o1.ID) != PickKeep || pickOf(o2.ID) != PickKeep || pickOf(o3.ID) != PickNone {
		t.Fatalf("pick setelah keep: %q %q %q", pickOf(o1.ID), pickOf(o2.ID), pickOf(o3.ID))
	}
	if got := pickOf(foreign.ID); got != PickNone {
		t.Fatalf("output proyek lain ikut berubah: %q", got)
	}

	// Pick yang sama tidak dihitung sebagai perubahan; hanya o3 yang berubah.
	if n, err := st.SetPicks(ctx, p.ID, []int64{o1.ID, o2.ID}, PickKeep); err != nil || n != 0 {
		t.Fatalf("pick sama: %d berubah, err %v; ingin 0", n, err)
	}
	if n, err := st.SetPicks(ctx, p.ID, []int64{o1.ID, o3.ID}, PickDrop); err != nil || n != 2 {
		t.Fatalf("SetPicks drop: %d berubah, err %v; ingin 2", n, err)
	}
	if n, err := st.SetPicks(ctx, p.ID, []int64{o3.ID}, PickNone); err != nil || n != 1 {
		t.Fatalf("SetPicks none: %d berubah, err %v; ingin 1", n, err)
	}
	if pickOf(o1.ID) != PickDrop || pickOf(o2.ID) != PickKeep || pickOf(o3.ID) != PickNone {
		t.Fatalf("pick akhir: %q %q %q", pickOf(o1.ID), pickOf(o2.ID), pickOf(o3.ID))
	}

	// Daftar kosong tidak mengubah apa pun.
	for _, ids := range [][]int64{nil, {}} {
		if n, err := st.SetPicks(ctx, p.ID, ids, PickKeep); err != nil || n != 0 {
			t.Fatalf("SetPicks(%v): %d berubah, err %v", ids, n, err)
		}
	}

	// Pick tidak dikenal ditolak sebelum menyentuh database.
	for _, bad := range []string{"", "Keep", "mungkin"} {
		if n, err := st.SetPicks(ctx, p.ID, []int64{o1.ID}, bad); err == nil || n != 0 {
			t.Fatalf("SetPicks(%q): %d berubah, err %v; ingin error", bad, n, err)
		}
	}
	if got := pickOf(o1.ID); got != PickDrop {
		t.Fatalf("pick setelah nilai salah: %q", got)
	}
}

func TestValidPick(t *testing.T) {
	for s, want := range map[string]bool{
		PickNone: true, PickKeep: true, PickDrop: true,
		"": false, "KEEP": false, "simpan": false,
	} {
		if got := ValidPick(s); got != want {
			t.Errorf("ValidPick(%q) = %v, ingin %v", s, got, want)
		}
	}
}

func TestUpsertOutputKeepsPick(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, h.ID, ClipMedia{})
	mustReady(t, st, b.ID, ClipMedia{})
	n := NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1"}
	o := mustOutput(t, st, n)

	if updated, err := st.SetPicks(ctx, p.ID, []int64{o.ID}, PickKeep); err != nil || updated != 1 {
		t.Fatalf("SetPicks: %d berubah, err %v", updated, err)
	}
	// Klaim dan selesai render tidak mengubah pilihan.
	claimed, ok, err := st.ClaimQueuedOutput(ctx)
	if err != nil || !ok || claimed.Pick != PickKeep {
		t.Fatalf("claim: ok=%v err=%v pick %q", ok, err, claimed.Pick)
	}
	if _, err := st.FinishOutput(ctx, claimed.ID, claimed.Rev, 4, 10); err != nil {
		t.Fatal(err)
	}

	// Opsi subtitle berubah: output dirender ulang (render_rev naik), pick tetap.
	n.Subtitles = true
	if queued, err := st.UpsertOutput(ctx, n); err != nil || !queued {
		t.Fatalf("upsert subtitle: queued=%v err=%v", queued, err)
	}
	got, err := st.GetOutput(ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rev <= o.Rev || got.Status != OutputQueued || !got.Subtitles {
		t.Fatalf("output harus diantrikan ulang dengan rev baru: %+v (rev lama %d)", got, o.Rev)
	}
	if got.Pick != PickKeep {
		t.Fatalf("pick setelah render ulang = %q, ingin %q", got.Pick, PickKeep)
	}
}
