package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// mustSaveRank menyimpan satu hasil urutan dan memastikan barisnya tersimpan.
func mustSaveRank(t *testing.T, st *Store, r SlotRank) {
	t.Helper()
	saved, err := st.SaveSlotRank(context.Background(), r)
	if err != nil || !saved {
		t.Fatalf("SaveSlotRank %d: saved=%v err=%v", r.FromClipID, saved, err)
	}
}

// countSlotRanks menghitung semua baris slot_ranks di database.
func countSlotRanks(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM slot_ranks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigration5(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	var version int
	if err := st.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 5 || version != len(migrations) {
		t.Fatalf("user_version = %d, ingin jumlah migrasi %d", version, len(migrations))
	}

	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)

	// Kolom visual klip baru bernilai default "belum diperiksa".
	if h.VisualVersion != 0 || h.VisualChecked || h.BlackStart || h.FrozenEnd || h.HasCard || h.VisualError != "" {
		t.Fatalf("visual klip baru: %+v", h)
	}
	var vv, bs, fe, hc int
	var ve string
	if err := st.db.QueryRowContext(ctx,
		`SELECT visual_version, black_start, frozen_end, has_card, visual_error FROM clips WHERE id = ?`, h.ID).
		Scan(&vv, &bs, &fe, &hc, &ve); err != nil {
		t.Fatal(err)
	}
	if vv != 0 || bs != 0 || fe != 0 || hc != 0 || ve != "" {
		t.Fatalf("kolom visual default = %d %d %d %d %q", vv, bs, fe, hc, ve)
	}

	// CHECK pada slot_ranks: tepat satu dari result dan error terisi.
	for _, tc := range []struct {
		result any
		errMsg string
	}{
		{nil, ""},       // keduanya kosong
		{"[]", "rusak"}, // keduanya terisi
		{"", "rusak"},   // result string kosong tetap terisi (bukan NULL)
	} {
		_, err := st.db.ExecContext(ctx,
			`INSERT INTO slot_ranks (from_clip_id, input_key, result, error) VALUES (?, 'k', ?, ?)`,
			h.ID, tc.result, tc.errMsg)
		if err == nil {
			t.Fatalf("result=%v error=%q harus ditolak CHECK", tc.result, tc.errMsg)
		}
	}
	// Foreign key ke clips.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO slot_ranks (from_clip_id, input_key, result) VALUES (9999, 'k', '[]')`); err == nil {
		t.Fatal("klip asal yang tidak ada harus ditolak foreign key")
	}
}

// Database lama (versi 4) berisi klip siap harus naik ke versi 5 dengan
// kolom visual kosong, sehingga klipnya diambil backfill.
func TestMigration5FromVersion4(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lama.db")

	old, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range migrations[:4] {
		if _, err := old.ExecContext(ctx, m); err != nil {
			t.Fatalf("migrasi %d: %v", i+1, err)
		}
	}
	for _, q := range []string{
		`PRAGMA user_version = 4`,
		`INSERT INTO projects (name, width, height, fps) VALUES ('Lama', 1080, 1920, 30)`,
		`INSERT INTO clips (project_id, segment, position, original_name, status) VALUES (1, 'hook', 1, 'h.mp4', 'ready')`,
		`INSERT INTO clips (project_id, segment, position, original_name, status) VALUES (1, 'body', 1, 'b.mp4', 'ready')`,
		`INSERT INTO pair_scores (from_clip_id, to_clip_id, input_key, issues) VALUES (1, 2, 'k', '[]')`,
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
		t.Fatalf("Open database versi 4: %v", err)
	}
	defer st.Close()

	clips, err := st.ListClips(ctx, 1)
	if err != nil || len(clips) != 2 {
		t.Fatalf("ListClips: %d klip, err %v", len(clips), err)
	}
	for _, c := range clips {
		if c.VisualVersion != 0 || c.VisualChecked || c.HasCard || c.VisualError != "" {
			t.Fatalf("klip lama setelah migrasi: %+v", c)
		}
	}
	c, ok, err := st.NextVisualBackfill(ctx, 1, nil)
	if err != nil || !ok || c.ID != 1 {
		t.Fatalf("NextVisualBackfill: id %d ok=%v err %v, ingin klip 1", c.ID, ok, err)
	}
	// pair_scores lama tetap ada.
	if got, err := st.ListPairScores(ctx, 1); err != nil || len(got) != 1 {
		t.Fatalf("pair_scores lama: %+v, err %v", got, err)
	}
	mustSaveRank(t, st, SlotRank{FromClipID: 1, InputKey: "k", Result: "[]"})
}

func TestSaveSlotRankUpsert(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)

	mustSaveRank(t, st, SlotRank{FromClipID: h.ID, InputKey: "k1", Error: "jawaban rusak"})
	got, err := st.ListSlotRanks(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r := got[h.ID]; len(got) != 1 || r.InputKey != "k1" || r.Result != "" || r.Error != "jawaban rusak" {
		t.Fatalf("setelah gagal: %+v", got)
	}

	// Kunci baru menimpa baris yang sama; gagal → berhasil membersihkan error.
	result := `[{"clip_id":2,"nilai":"kuat","kutipan_a":"a b","kutipan_b":"c d","alasan":"x","diturunkan":false}]`
	mustSaveRank(t, st, SlotRank{FromClipID: h.ID, InputKey: "k2", Result: result})
	got, err = st.ListSlotRanks(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := SlotRank{FromClipID: h.ID, InputKey: "k2", Result: result}
	if len(got) != 1 || got[h.ID] != want {
		t.Fatalf("setelah ditimpa: %+v, ingin satu baris %+v", got, want)
	}

	// Berhasil → gagal juga menimpa, dan result kembali NULL.
	mustSaveRank(t, st, SlotRank{FromClipID: h.ID, InputKey: "k3", Error: "HTTP 400"})
	got, _ = st.ListSlotRanks(ctx, p.ID)
	if r := got[h.ID]; r.InputKey != "k3" || r.Result != "" || r.Error != "HTTP 400" {
		t.Fatalf("setelah gagal lagi: %+v", r)
	}
	var isNull bool
	if err := st.db.QueryRowContext(ctx, `SELECT result IS NULL FROM slot_ranks WHERE from_clip_id = ?`, h.ID).
		Scan(&isNull); err != nil || !isNull {
		t.Fatalf("result setelah gagal: NULL=%v err %v, ingin NULL", isNull, err)
	}
	if n := countSlotRanks(t, st); n != 1 {
		t.Fatalf("baris tersimpan = %d, ingin 1", n)
	}
}

func TestSaveSlotRankRequiresOneOf(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)

	for _, r := range []SlotRank{
		{FromClipID: h.ID, InputKey: "k"},
		{FromClipID: h.ID, InputKey: "k", Result: "[]", Error: "rusak"},
	} {
		if saved, err := st.SaveSlotRank(ctx, r); err == nil || saved {
			t.Fatalf("SaveSlotRank(%+v): saved=%v err=%v, ingin error", r, saved, err)
		}
	}
	if n := countSlotRanks(t, st); n != 0 {
		t.Fatalf("baris tersimpan = %d, ingin 0", n)
	}
}

func TestSaveSlotRankAfterClipDeleted(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)

	// Klip asal dihapus selama AI mengurutkan: hasilnya dibuang tanpa error.
	if err := st.DeleteClip(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	for _, r := range []SlotRank{
		{FromClipID: h.ID, InputKey: "k", Result: "[]"},
		{FromClipID: h.ID, InputKey: "k", Error: "rusak"},
	} {
		saved, err := st.SaveSlotRank(ctx, r)
		if err != nil || saved {
			t.Fatalf("klip asal terhapus (%+v): saved=%v err=%v, ingin false, nil", r, saved, err)
		}
	}
	if n := countSlotRanks(t, st); n != 0 {
		t.Fatalf("baris tersimpan = %d, ingin 0", n)
	}
}

func TestSlotRanksCascadeAndScope(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	oh := mustClip(t, st, other.ID, SegmentHook)

	mustSaveRank(t, st, SlotRank{FromClipID: h.ID, InputKey: "h", Result: "[]"})
	mustSaveRank(t, st, SlotRank{FromClipID: b.ID, InputKey: "b", Error: "rusak"})
	mustSaveRank(t, st, SlotRank{FromClipID: oh.ID, InputKey: "lain", Result: "[]"})

	// ListSlotRanks hanya membaca proyek sendiri.
	got, err := st.ListSlotRanks(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[h.ID].InputKey != "h" || got[b.ID].Error != "rusak" {
		t.Fatalf("proyek sendiri: %+v", got)
	}
	if got, err := st.ListSlotRanks(ctx, other.ID); err != nil || len(got) != 1 || got[oh.ID].InputKey != "lain" {
		t.Fatalf("proyek lain: %+v, err %v", got, err)
	}
	if got, err := st.ListSlotRanks(ctx, 9999); err != nil || len(got) != 0 {
		t.Fatalf("proyek tidak ada: %+v, err %v", got, err)
	}

	// Hapus klip asal: barisnya ikut hilang.
	if err := st.DeleteClip(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ListSlotRanks(ctx, p.ID); len(got) != 1 || got[b.ID].InputKey != "b" {
		t.Fatalf("setelah hapus klip: %+v, ingin hanya b", got)
	}

	// Hapus proyek: baris klipnya ikut hilang, proyek lain tidak tersentuh.
	if err := st.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if n := countSlotRanks(t, st); n != 1 {
		t.Fatalf("setelah hapus proyek tersisa %d baris, ingin 1 (milik proyek lain)", n)
	}
}

func TestClearFailedSlotRanks(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	a := mustProject(t, st)
	bp := mustProject(t, st)
	ah := mustClip(t, st, a.ID, SegmentHook)
	ab := mustClip(t, st, a.ID, SegmentBody)
	ah2 := mustClip(t, st, a.ID, SegmentHook)
	bh := mustClip(t, st, bp.ID, SegmentHook)
	bb := mustClip(t, st, bp.ID, SegmentBody)

	mustSaveRank(t, st, SlotRank{FromClipID: ah.ID, InputKey: "a1", Result: "[]"})
	mustSaveRank(t, st, SlotRank{FromClipID: ab.ID, InputKey: "a2", Error: "rusak"})
	mustSaveRank(t, st, SlotRank{FromClipID: ah2.ID, InputKey: "a3", Error: "rusak"})
	mustSaveRank(t, st, SlotRank{FromClipID: bh.ID, InputKey: "b1", Result: "[]"})
	mustSaveRank(t, st, SlotRank{FromClipID: bb.ID, InputKey: "b2", Error: "rusak"})

	n, err := st.ClearFailedSlotRanks(ctx, a.ID)
	if err != nil || n != 2 {
		t.Fatalf("hapus gagal proyek A: %d baris, err %v; ingin 2", n, err)
	}
	if got, _ := st.ListSlotRanks(ctx, a.ID); len(got) != 1 || got[ah.ID].InputKey != "a1" {
		t.Fatalf("proyek A tersisa: %+v, ingin hanya a1", got)
	}
	if got, _ := st.ListSlotRanks(ctx, bp.ID); len(got) != 2 {
		t.Fatalf("proyek B tidak boleh tersentuh: %+v", got)
	}

	// Gagal lagi di A, lalu 0 menghapus semua yang gagal di semua proyek.
	mustSaveRank(t, st, SlotRank{FromClipID: ab.ID, InputKey: "a2", Error: "rusak"})
	n, err = st.ClearFailedSlotRanks(ctx, 0)
	if err != nil || n != 2 {
		t.Fatalf("hapus semua yang gagal: %d baris, err %v; ingin 2", n, err)
	}
	if n := countSlotRanks(t, st); n != 2 {
		t.Fatalf("baris sukses tersisa %d, ingin 2", n)
	}
	if n, err := st.ClearFailedSlotRanks(ctx, 0); err != nil || n != 0 {
		t.Fatalf("panggilan kedua: %d baris, err %v", n, err)
	}
}
