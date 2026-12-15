package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestMigration6(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	var version int
	if err := st.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 6 || version != len(migrations) {
		t.Fatalf("user_version = %d, ingin jumlah migrasi %d", version, len(migrations))
	}

	p := mustProject(t, st)
	if p.ArrangedAt != nil {
		t.Fatalf("proyek baru sudah disusun: %q", *p.ArrangedAt)
	}
	h := mustClip(t, st, p.ID, SegmentHook)
	o := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), ComboKey: "k", Label: "H1"})
	if o.QueuePos != 0 {
		t.Fatalf("queue_pos default = %d, ingin 0", o.QueuePos)
	}
}

// Database lama (versi 5) dengan proyek dan output harus naik ke versi 6:
// proyek belum disusun, output memakai queue_pos 0, dan proyek yang sudah
// punya output tetap dinilai AI seperti sebelumnya.
func TestMigration6FromVersion5(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lama.db")

	old, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range migrations[:5] {
		if _, err := old.ExecContext(ctx, m); err != nil {
			t.Fatalf("migrasi %d: %v", i+1, err)
		}
	}
	for _, q := range []string{
		`PRAGMA user_version = 5`,
		`INSERT INTO projects (name, width, height, fps) VALUES ('Dirender', 1080, 1920, 30)`,
		`INSERT INTO projects (name, width, height, fps) VALUES ('Baru', 1080, 1920, 30)`,
		`INSERT INTO clips (project_id, segment, position, original_name, status) VALUES (1, 'hook', 1, 'h.mp4', 'ready')`,
		`INSERT INTO outputs (project_id, hook_clip_id, combo_key, label, status) VALUES (1, 1, 'k1', 'H1', 'queued')`,
		`INSERT INTO outputs (project_id, hook_clip_id, combo_key, label, status) VALUES (1, 1, 'k2', 'H1b', 'queued')`,
	} {
		if _, err := old.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open database versi 5: %v", err)
	}
	defer st.Close()

	projects, err := st.ListProjects(ctx)
	if err != nil || len(projects) != 2 {
		t.Fatalf("ListProjects: %d proyek, err %v", len(projects), err)
	}
	for _, p := range projects {
		if p.ArrangedAt != nil {
			t.Fatalf("proyek lama %d dianggap sudah disusun", p.ID)
		}
	}
	if got := aiProjectIDs(t, st); len(got) != 1 || got[0] != 1 {
		t.Fatalf("proyek AI setelah migrasi = %v, ingin [1]", got)
	}
	outs, err := st.ListOutputs(ctx, 1)
	if err != nil || len(outs) != 2 {
		t.Fatalf("ListOutputs: %d output, err %v", len(outs), err)
	}
	for _, o := range outs {
		if o.QueuePos != 0 {
			t.Fatalf("output lama %d queue_pos = %d", o.ID, o.QueuePos)
		}
	}
	// Antrian lama tetap diambil urut id.
	o, ok, err := st.ClaimQueuedOutput(ctx)
	if err != nil || !ok || o.ComboKey != "k1" {
		t.Fatalf("klaim pertama: %q ok=%v err=%v, ingin k1", o.ComboKey, ok, err)
	}
}

func aiProjectIDs(t *testing.T, st *Store) []int64 {
	t.Helper()
	list, err := st.ListAIProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, p := range list {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestSetArrangedIdempotent(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)

	if err := st.SetArranged(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	first, err := st.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.ArrangedAt == nil || *first.ArrangedAt == "" {
		t.Fatalf("arranged_at belum terisi: %+v", first)
	}
	if len(*first.ArrangedAt) != len(first.CreatedAt) {
		t.Fatalf("format arranged_at %q berbeda dengan created_at %q", *first.ArrangedAt, first.CreatedAt)
	}

	// Waktu disimpan sampai milidetik; jeda memastikan pemanggilan kedua
	// akan menghasilkan waktu berbeda bila (keliru) menimpa.
	time.Sleep(20 * time.Millisecond)
	if err := st.SetArranged(ctx, p.ID); err != nil {
		t.Fatalf("pemanggilan kedua: %v", err)
	}
	second, err := st.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if second.ArrangedAt == nil || *second.ArrangedAt != *first.ArrangedAt {
		t.Fatalf("arranged_at berubah: %v -> %v", *first.ArrangedAt, second.ArrangedAt)
	}

	if err := st.SetArranged(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("proyek tidak ada: err = %v, ingin ErrNotFound", err)
	}

	// Semua query proyek membaca arranged_at.
	list, err := st.ListProjects(ctx)
	if err != nil || len(list) != 1 || list[0].ArrangedAt == nil || *list[0].ArrangedAt != *first.ArrangedAt {
		t.Fatalf("ListProjects: %+v err %v", list, err)
	}
}

func TestListAIProjects(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	idle := mustProject(t, st)     // belum disusun, tanpa output
	arranged := mustProject(t, st) // disusun, tanpa output
	rendered := mustProject(t, st) // belum disusun, punya output
	both := mustProject(t, st)     // disusun dan punya output

	for _, id := range []int64{arranged.ID, both.ID} {
		if err := st.SetArranged(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []Project{rendered, both} {
		h := mustClip(t, st, p.ID, SegmentHook)
		mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), ComboKey: "k", Label: "H1"})
	}

	got := aiProjectIDs(t, st)
	want := []int64{both.ID, rendered.ID, arranged.ID} // terbaru dulu
	if len(got) != len(want) {
		t.Fatalf("proyek AI = %v, ingin %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("proyek AI = %v, ingin %v", got, want)
		}
	}
	for _, id := range got {
		if id == idle.ID {
			t.Fatal("proyek yang belum disusun dan tanpa output tidak boleh dinilai AI")
		}
	}

	// Output terhapus semua: proyek yang tidak disusun keluar dari daftar.
	outs, err := st.ListOutputs(ctx, rendered.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outs {
		if err := st.DeleteOutput(ctx, o.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := aiProjectIDs(t, st); len(got) != 2 || got[0] != both.ID || got[1] != arranged.ID {
		t.Fatalf("proyek AI setelah output dihapus = %v", got)
	}
}

func TestNextQueuePos(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)

	if got, err := st.NextQueuePos(ctx); err != nil || got != 0 {
		t.Fatalf("database kosong: %d err %v, ingin 0", got, err)
	}
	h := mustClip(t, st, p.ID, SegmentHook)
	mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), ComboKey: "a", Label: "A", QueuePos: 4})
	mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), ComboKey: "b", Label: "B", QueuePos: 2})
	if got, err := st.NextQueuePos(ctx); err != nil || got != 5 {
		t.Fatalf("NextQueuePos = %d err %v, ingin 5", got, err)
	}
	ho := mustClip(t, st, other.ID, SegmentHook)
	mustOutput(t, st, NewOutput{ProjectID: other.ID, HookClipID: ptr(ho.ID), ComboKey: "c", Label: "C", QueuePos: 50})
	// Nomor urut berlaku lintas proyek: proyek lain mendapat posisi setelah
	// antrian proyek mana pun, bukan mulai dari 0 lagi.
	if got, err := st.NextQueuePos(ctx); err != nil || got != 51 {
		t.Fatalf("NextQueuePos setelah proyek lain = %d err %v, ingin 51", got, err)
	}
}

// Proyek yang baru pertama dirender tidak menyalip antrian proyek lain yang
// sudah menunggu lebih dulu.
func TestClaimFIFOAcrossProjects(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	a := mustProject(t, st)
	b := mustProject(t, st)
	ha := mustClip(t, st, a.ID, SegmentHook)
	hb := mustClip(t, st, b.ID, SegmentHook)
	for _, c := range []Clip{ha, hb} {
		mustReady(t, st, c.ID, ClipMedia{})
	}
	basis, err := st.NextQueuePos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := mustOutput(t, st, NewOutput{ProjectID: a.ID, HookClipID: ptr(ha.ID), ComboKey: "a1", Label: "A1", QueuePos: basis + 100})
	basis, err = st.NextQueuePos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mustOutput(t, st, NewOutput{ProjectID: b.ID, HookClipID: ptr(hb.ID), ComboKey: "b1", Label: "B1", QueuePos: basis})
	o, ok, err := st.ClaimQueuedOutput(ctx)
	if err != nil || !ok {
		t.Fatalf("klaim: ok %v err %v", ok, err)
	}
	if o.ID != first.ID {
		t.Fatalf("klaim pertama = %s, ingin A1 yang diantrikan lebih dulu", o.Label)
	}
}

// Klaim mengikuti queue_pos lalu id, bukan urutan output dibuat.
func TestClaimOrderByQueuePos(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h1 := mustClip(t, st, p.ID, SegmentHook)
	h2 := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	for _, c := range []Clip{h1, h2, b} {
		mustReady(t, st, c.ID, ClipMedia{})
	}

	// Dibuat urut id: x, y, z, w. Urutan render yang diminta: z, x, (y, w sama pos → id).
	mk := func(key string, hook int64, pos int64) Output {
		return mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(hook), BodyClipID: ptr(b.ID),
			ComboKey: key, Label: key, QueuePos: pos})
	}
	mk("x", h1.ID, 1)
	mk("y", h2.ID, 2)
	mk("z", h1.ID, 0)
	mk("w", h2.ID, 2)

	if n, next := QueueStatus(mustList(t, st, p.ID)); n != 4 || next != "z" {
		t.Fatalf("QueueStatus = %d %q, ingin 4 \"z\"", n, next)
	}

	var order []string
	for {
		o, ok, err := st.ClaimQueuedOutput(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		order = append(order, o.ComboKey)
		if found, err := st.FinishOutput(ctx, o.ID, o.Rev, 1, 1); err != nil || !found {
			t.Fatalf("finish: found=%v err=%v", found, err)
		}
	}
	want := []string{"z", "x", "y", "w"}
	if len(order) != len(want) {
		t.Fatalf("urutan klaim = %v, ingin %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("urutan klaim = %v, ingin %v", order, want)
		}
	}
	if n, next := QueueStatus(mustList(t, st, p.ID)); n != 0 || next != "" {
		t.Fatalf("QueueStatus setelah selesai = %d %q", n, next)
	}
}

// queue_pos hanya berubah bila output dibuat atau diantrikan ulang.
func TestUpsertOutputQueuePos(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, h.ID, ClipMedia{})
	mustReady(t, st, b.ID, ClipMedia{})
	n := NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1", QueuePos: 3}

	o := mustOutput(t, st, n)
	if o.QueuePos != 3 {
		t.Fatalf("queue_pos baru = %d, ingin 3", o.QueuePos)
	}

	// Masih antri dengan opsi sama: tidak diantrikan ulang, pos tetap.
	n.QueuePos = 9
	if q, err := st.UpsertOutput(ctx, n); err != nil || q {
		t.Fatalf("upsert ulang: queued=%v err=%v", q, err)
	}
	if got := mustGet(t, st, o.ID); got.QueuePos != 3 {
		t.Fatalf("queue_pos output yang tidak diantrikan ulang berubah ke %d", got.QueuePos)
	}

	// Selesai: tidak dirender ulang, pos tetap.
	c, ok, err := st.ClaimQueuedOutput(ctx)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if _, err := st.FinishOutput(ctx, c.ID, c.Rev, 1, 1); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.UpsertOutput(ctx, n); q {
		t.Fatal("output selesai tidak boleh diantrikan ulang")
	}
	if got := mustGet(t, st, o.ID); got.QueuePos != 3 {
		t.Fatalf("queue_pos output selesai berubah ke %d", got.QueuePos)
	}

	// Opsi subtitle berubah: diantrikan ulang dengan pos baru.
	n.Subtitles = true
	n.QueuePos = 7
	if q, err := st.UpsertOutput(ctx, n); err != nil || !q {
		t.Fatalf("upsert subtitle: queued=%v err=%v", q, err)
	}
	if got := mustGet(t, st, o.ID); got.QueuePos != 7 || got.Status != OutputQueued {
		t.Fatalf("output diantrikan ulang: pos %d status %s, ingin 7 queued", got.QueuePos, got.Status)
	}
}

func mustList(t *testing.T, st *Store, projectID int64) []Output {
	t.Helper()
	list, err := st.ListOutputs(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func mustGet(t *testing.T, st *Store, id int64) Output {
	t.Helper()
	o, err := st.GetOutput(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return o
}
