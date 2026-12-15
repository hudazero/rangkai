package store

import (
	"context"
	"strings"
	"testing"
)

// mustGetClip membaca ulang satu klip.
func mustGetClip(t *testing.T, st *Store, id int64) Clip {
	t.Helper()
	c, err := st.GetClip(context.Background(), id)
	if err != nil {
		t.Fatalf("GetClip %d: %v", id, err)
	}
	return c
}

// visualOf mengambil kolom visual klip dalam bentuk ClipVisual.
func visualOf(c Clip) ClipVisual {
	return ClipVisual{
		Version:    c.VisualVersion,
		BlackStart: c.BlackStart,
		FrozenEnd:  c.FrozenEnd,
		HasCard:    c.HasCard,
		Error:      c.VisualError,
	}
}

// nextBackfillID mengembalikan id klip berikutnya untuk backfill, atau 0.
func nextBackfillID(t *testing.T, st *Store, version int, skip []int64) int64 {
	t.Helper()
	c, ok, err := st.NextVisualBackfill(context.Background(), version, skip)
	if err != nil {
		t.Fatalf("NextVisualBackfill: %v", err)
	}
	if !ok {
		if c.ID != 0 {
			t.Fatalf("NextVisualBackfill ok=false tetapi klip %d", c.ID)
		}
		return 0
	}
	return c.ID
}

func TestFinishClipWritesVisual(t *testing.T) {
	st := openTest(t)
	p := mustProject(t, st)
	a := mustClip(t, st, p.ID, SegmentHook)

	full := ClipVisual{Version: 1, BlackStart: true, FrozenEnd: true, HasCard: true, Error: "kartu: gagal"}
	mustReady(t, st, a.ID, ClipMedia{Visual: full})
	c := mustGetClip(t, st, a.ID)
	if got := visualOf(c); got != full || !c.VisualChecked {
		t.Fatalf("visual setelah FinishClip = %+v checked=%v, ingin %+v checked=true", got, c.VisualChecked, full)
	}
	if id := nextBackfillID(t, st, 1, nil); id != 0 {
		t.Fatalf("klip versi terbaru diambil backfill: %d", id)
	}

	// Normalisasi ulang tanpa pemeriksaan visual: semua kolom kembali
	// kosong dan klip muncul lagi di backfill.
	mustReady(t, st, a.ID, ClipMedia{})
	c = mustGetClip(t, st, a.ID)
	if got := visualOf(c); got != (ClipVisual{}) || c.VisualChecked {
		t.Fatalf("visual setelah FinishClip tanpa Visual = %+v checked=%v, ingin kosong", got, c.VisualChecked)
	}
	if id := nextBackfillID(t, st, 1, nil); id != a.ID {
		t.Fatalf("backfill = %d, ingin %d", id, a.ID)
	}

	// Version 0 berarti belum diperiksa walau field lain terisi.
	mustReady(t, st, a.ID, ClipMedia{Visual: ClipVisual{HasCard: true, Error: "x"}})
	if got := visualOf(mustGetClip(t, st, a.ID)); got != (ClipVisual{}) {
		t.Fatalf("Version 0 = %+v, ingin kosong", got)
	}
}

func TestNextVisualBackfill(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)

	a := mustClip(t, st, p.ID, SegmentHook)      // siap, belum diperiksa
	b := mustClip(t, st, other.ID, SegmentBody)  // siap, belum diperiksa, proyek lain
	c := mustClip(t, st, p.ID, SegmentCTA)       // siap, versi terbaru
	d := mustClip(t, st, p.ID, SegmentBody)      // gagal
	e := mustClip(t, st, p.ID, SegmentHook)      // siap, versi lama (1 < 2)
	q := mustClip(t, st, other.ID, SegmentHook)  // tetap queued
	pr := mustClip(t, st, other.ID, SegmentBody) // processing

	mustReady(t, st, a.ID, ClipMedia{})
	mustReady(t, st, b.ID, ClipMedia{})
	mustReady(t, st, c.ID, ClipMedia{Visual: ClipVisual{Version: 2, HasCard: true}})
	if err := st.FailClip(ctx, d.ID, 1, "rusak"); err != nil {
		t.Fatal(err)
	}
	mustReady(t, st, e.ID, ClipMedia{Visual: ClipVisual{Version: 1, HasCard: true}})
	// Klaim mengambil klip queued dengan id terkecil: q, lalu pr. q
	// dikembalikan ke antrian supaya tetap queued.
	for range 2 {
		if _, ok, err := st.ClaimQueuedClip(ctx); err != nil || !ok {
			t.Fatalf("ClaimQueuedClip: ok=%v err %v", ok, err)
		}
	}
	if err := st.RequeueClip(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	if got := mustGetClip(t, st, pr.ID).Status; got != ClipProcessing {
		t.Fatalf("status pr = %q, ingin processing", got)
	}
	if got := mustGetClip(t, st, q.ID).Status; got != ClipQueued {
		t.Fatalf("status q = %q, ingin queued", got)
	}

	// Urut id, lintas proyek, hanya klip siap dengan versi lebih lama.
	if id := nextBackfillID(t, st, 2, nil); id != a.ID {
		t.Fatalf("backfill pertama = %d, ingin %d", id, a.ID)
	}
	if id := nextBackfillID(t, st, 2, []int64{a.ID}); id != b.ID {
		t.Fatalf("backfill skip a = %d, ingin %d", id, b.ID)
	}
	if id := nextBackfillID(t, st, 2, []int64{a.ID, b.ID}); id != e.ID {
		t.Fatalf("backfill skip a,b = %d, ingin %d (c versi terbaru, d gagal)", id, e.ID)
	}
	if id := nextBackfillID(t, st, 2, []int64{b.ID, e.ID, a.ID, 9999}); id != 0 {
		t.Fatalf("backfill skip semua = %d, ingin tidak ada", id)
	}
	// Batas skip pemanggil (200 id) tetap jalan dengan INDEXED BY.
	many := make([]int64, 200)
	for i := range many {
		many[i] = int64(1000 + i)
	}
	many[199] = a.ID
	if id := nextBackfillID(t, st, 2, many); id != b.ID {
		t.Fatalf("backfill skip 200 id = %d, ingin %d", id, b.ID)
	}
	// Versi 1: klip e sudah versi 1, jadi tidak diambil.
	if id := nextBackfillID(t, st, 1, []int64{a.ID, b.ID}); id != 0 {
		t.Fatalf("backfill versi 1 = %d, ingin tidak ada", id)
	}
	// Klip yang dikembalikan berisi data lengkap.
	got, ok, err := st.NextVisualBackfill(ctx, 2, nil)
	if err != nil || !ok || got.ProjectID != p.ID || got.Label != "H1" || got.Status != ClipReady {
		t.Fatalf("klip backfill: %+v ok=%v err %v", got, ok, err)
	}

	// Query backfill harus memakai index parsial, dengan atau tanpa skip.
	for _, nSkip := range []int{0, 2} {
		query := strings.Replace(visualBackfillQuery(`SELECT id`, nSkip), "?", "1", 1)
		query = strings.ReplaceAll(query, "?", "2")
		if plan := queryPlan(t, st, query); !strings.Contains(plan, "clips_visual_backfill") {
			t.Errorf("rencana query %q = %q, ingin memakai clips_visual_backfill", query, plan)
		}
	}
}

func TestSaveVisual(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	a := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, a.ID, ClipMedia{})

	v1 := ClipVisual{Version: 1, BlackStart: true, HasCard: true}
	if saved, err := st.SaveVisual(ctx, a.ID, v1); err != nil || !saved {
		t.Fatalf("SaveVisual: saved=%v err %v", saved, err)
	}
	c := mustGetClip(t, st, a.ID)
	if got := visualOf(c); got != v1 || !c.VisualChecked {
		t.Fatalf("visual = %+v checked=%v, ingin %+v", got, c.VisualChecked, v1)
	}

	// Versi yang sama tidak menimpa (backfill lain sudah lebih dulu).
	if saved, err := st.SaveVisual(ctx, a.ID, ClipVisual{Version: 1, Error: "lain"}); err != nil || saved {
		t.Fatalf("SaveVisual versi sama: saved=%v err %v, ingin false", saved, err)
	}
	if got := visualOf(mustGetClip(t, st, a.ID)); got != v1 {
		t.Fatalf("visual tertimpa versi sama: %+v", got)
	}
	// Versi lebih baru boleh menimpa, termasuk hasil gagal.
	v2 := ClipVisual{Version: 2, Error: "kartu gagal dibuat"}
	if saved, err := st.SaveVisual(ctx, a.ID, v2); err != nil || !saved {
		t.Fatalf("SaveVisual versi 2: saved=%v err %v", saved, err)
	}
	if got := visualOf(mustGetClip(t, st, a.ID)); got != v2 {
		t.Fatalf("visual versi 2 = %+v, ingin %+v", got, v2)
	}
	if id := nextBackfillID(t, st, 2, nil); id != 0 {
		t.Fatalf("klip gagal versi terbaru diambil backfill lagi: %d", id)
	}

	// Klip yang tidak siap (sedang dinormalisasi ulang) tidak tertimpa.
	if saved, err := st.SaveVisual(ctx, b.ID, v1); err != nil || saved {
		t.Fatalf("SaveVisual klip queued: saved=%v err %v, ingin false", saved, err)
	}
	if got := visualOf(mustGetClip(t, st, b.ID)); got != (ClipVisual{}) {
		t.Fatalf("visual klip queued berubah: %+v", got)
	}
	if _, _, err := st.RequeueStaleClips(ctx, 99); err != nil {
		t.Fatal(err)
	}
	if got := mustGetClip(t, st, a.ID).Status; got != ClipQueued {
		t.Fatalf("status setelah requeue = %q", got)
	}
	if saved, err := st.SaveVisual(ctx, a.ID, ClipVisual{Version: 3, HasCard: true}); err != nil || saved {
		t.Fatalf("SaveVisual klip diantrikan ulang: saved=%v err %v, ingin false", saved, err)
	}
	if got := visualOf(mustGetClip(t, st, a.ID)); got != v2 {
		t.Fatalf("visual klip diantrikan ulang berubah: %+v", got)
	}

	// Klip yang sudah dihapus: tanpa error, tidak tersimpan.
	if err := st.DeleteClip(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if saved, err := st.SaveVisual(ctx, a.ID, ClipVisual{Version: 5}); err != nil || saved {
		t.Fatalf("SaveVisual klip terhapus: saved=%v err %v, ingin false, nil", saved, err)
	}
}
