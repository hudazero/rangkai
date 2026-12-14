package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// mustSavePair menyimpan satu penilaian dan memastikan barisnya tersimpan.
func mustSavePair(t *testing.T, st *Store, p PairScore) {
	t.Helper()
	saved, err := st.SavePairScore(context.Background(), p)
	if err != nil || !saved {
		t.Fatalf("SavePairScore %d→%d: saved=%v err=%v", p.FromClipID, p.ToClipID, saved, err)
	}
}

// countPairScores menghitung semua baris pair_scores di database.
func countPairScores(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM pair_scores`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigration4(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	var version int
	if err := st.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 4 || version != len(migrations) {
		t.Fatalf("user_version = %d, ingin 4 (jumlah migrasi %d)", version, len(migrations))
	}
	// Cascade pair_scores hanya jalan bila foreign key aktif.
	var fk int
	if err := st.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d, err %v; ingin 1", fk, err)
	}

	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	o := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1"})
	if o.Pick != PickNone {
		t.Fatalf("pick output baru = %q, ingin %q", o.Pick, PickNone)
	}

	// CHECK pada outputs.pick.
	if _, err := st.db.ExecContext(ctx, `UPDATE outputs SET pick = 'mungkin' WHERE id = ?`, o.ID); err == nil {
		t.Fatal("pick di luar none/keep/drop harus ditolak CHECK")
	}
	// CHECK pada pair_scores: tepat satu dari issues dan error terisi.
	for _, tc := range []struct {
		issues any
		errMsg string
	}{
		{nil, ""},       // keduanya kosong
		{"[]", "rusak"}, // keduanya terisi
		{"", "rusak"},   // issues string kosong tetap terisi (bukan NULL)
	} {
		_, err := st.db.ExecContext(ctx,
			`INSERT INTO pair_scores (from_clip_id, to_clip_id, input_key, issues, error) VALUES (?, ?, 'k', ?, ?)`,
			h.ID, b.ID, tc.issues, tc.errMsg)
		if err == nil {
			t.Fatalf("issues=%v error=%q harus ditolak CHECK", tc.issues, tc.errMsg)
		}
	}
	// Foreign key ke clips.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO pair_scores (from_clip_id, to_clip_id, input_key, issues) VALUES (?, 9999, 'k', '[]')`, h.ID); err == nil {
		t.Fatal("klip tujuan yang tidak ada harus ditolak foreign key")
	}

	// Query cache dan cascade harus memakai index, bukan memindai tabel.
	for query, index := range map[string]string{
		`SELECT issues FROM pair_scores WHERE input_key = 'k' AND issues IS NOT NULL LIMIT 1`: "pair_scores_key",
		`SELECT 1 FROM pair_scores WHERE to_clip_id = 1`:                                      "pair_scores_to",
	} {
		if plan := queryPlan(t, st, query); !strings.Contains(plan, index) {
			t.Errorf("rencana query %q = %q, ingin memakai %s", query, plan, index)
		}
	}
}

// queryPlan mengembalikan kolom detail EXPLAIN QUERY PLAN, digabung per baris.
func queryPlan(t *testing.T, st *Store, query string) string {
	t.Helper()
	rows, err := st.db.QueryContext(context.Background(), `EXPLAIN QUERY PLAN `+query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// Database lama (versi 3) yang sudah berisi output harus naik ke versi 4
// dengan pick "none" untuk output yang sudah ada.
func TestMigration4FromVersion3(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lama.db")

	old, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range migrations[:3] {
		if _, err := old.ExecContext(ctx, m); err != nil {
			t.Fatalf("migrasi %d: %v", i+1, err)
		}
	}
	for _, q := range []string{
		`PRAGMA user_version = 3`,
		`INSERT INTO projects (name, width, height, fps) VALUES ('Lama', 1080, 1920, 30)`,
		`INSERT INTO clips (project_id, segment, position, original_name, status) VALUES (1, 'hook', 1, 'h.mp4', 'ready')`,
		`INSERT INTO outputs (project_id, hook_clip_id, combo_key, label, updated_at)
			VALUES (1, 1, 'k', 'H1', '2000-01-01T00:00:00.000Z')`,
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
		t.Fatalf("Open database versi 3: %v", err)
	}
	defer st.Close()
	outputs, err := st.ListOutputs(ctx, 1)
	if err != nil || len(outputs) != 1 {
		t.Fatalf("ListOutputs: %d output, err %v", len(outputs), err)
	}
	if o := outputs[0]; o.Pick != PickNone || o.UpdatedAt != "2000-01-01T00:00:00.000Z" {
		t.Fatalf("output lama setelah migrasi: pick %q updated_at %q", o.Pick, o.UpdatedAt)
	}
	mustSavePair(t, st, PairScore{FromClipID: 1, ToClipID: 1, InputKey: "k", Issues: "[]"})
}

func TestSavePairScoreUpsert(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	key := PairKey{From: h.ID, To: b.ID}

	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k1", Error: "jawaban rusak"})
	got, err := st.ListPairScores(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s := got[key]; len(got) != 1 || s.InputKey != "k1" || s.Issues != "" || s.Error != "jawaban rusak" {
		t.Fatalf("setelah gagal: %+v", got)
	}

	// Kunci baru menimpa baris yang sama; gagal → berhasil membersihkan error.
	issues := `[{"code":"topik_beda","quote_a":"a","quote_b":"b"}]`
	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k2", Issues: issues})
	got, err = st.ListPairScores(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k2", Issues: issues}
	if len(got) != 1 || got[key] != want {
		t.Fatalf("setelah ditimpa: %+v, ingin satu baris %+v", got, want)
	}

	// Berhasil → gagal juga menimpa, dan issues kembali NULL.
	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k3", Error: "HTTP 400"})
	got, _ = st.ListPairScores(ctx, p.ID)
	if s := got[key]; s.InputKey != "k3" || s.Issues != "" || s.Error != "HTTP 400" {
		t.Fatalf("setelah gagal lagi: %+v", s)
	}
	if _, found, _ := st.FindPairScoreByKey(ctx, "k2"); found {
		t.Fatal("kunci lama yang sudah ditimpa tidak boleh ditemukan")
	}

	// Arah sambungan dibedakan: b→h adalah baris lain.
	mustSavePair(t, st, PairScore{FromClipID: b.ID, ToClipID: h.ID, InputKey: "k4", Issues: "[]"})
	if got, _ = st.ListPairScores(ctx, p.ID); len(got) != 2 || got[PairKey{From: b.ID, To: h.ID}].Issues != "[]" {
		t.Fatalf("dua arah: %+v", got)
	}

	// Proyek lain tidak ikut terbaca.
	other := mustProject(t, st)
	if got, err := st.ListPairScores(ctx, other.ID); err != nil || len(got) != 0 {
		t.Fatalf("proyek lain: %+v, err %v", got, err)
	}
}

func TestSavePairScoreRequiresOneOf(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)

	for _, ps := range []PairScore{
		{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k"},
		{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k", Issues: "[]", Error: "rusak"},
	} {
		if saved, err := st.SavePairScore(ctx, ps); err == nil || saved {
			t.Fatalf("SavePairScore(%+v): saved=%v err=%v, ingin error", ps, saved, err)
		}
	}
	if n := countPairScores(t, st); n != 0 {
		t.Fatalf("baris tersimpan = %d, ingin 0", n)
	}
}

func TestSavePairScoreAfterClipDeleted(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)

	// Klip dihapus selama AI menilai: hasilnya dibuang tanpa error.
	if err := st.DeleteClip(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := st.SavePairScore(ctx, PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "k", Issues: "[]"})
	if err != nil || saved {
		t.Fatalf("klip tujuan terhapus: saved=%v err=%v, ingin false, nil", saved, err)
	}
	saved, err = st.SavePairScore(ctx, PairScore{FromClipID: b.ID, ToClipID: h.ID, InputKey: "k", Error: "rusak"})
	if err != nil || saved {
		t.Fatalf("klip asal terhapus: saved=%v err=%v, ingin false, nil", saved, err)
	}
	if n := countPairScores(t, st); n != 0 {
		t.Fatalf("baris tersimpan = %d, ingin 0", n)
	}
}

func TestPairScoresCascade(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	c := mustClip(t, st, p.ID, SegmentCTA)
	oh := mustClip(t, st, other.ID, SegmentHook)
	ob := mustClip(t, st, other.ID, SegmentBody)

	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "hb", Issues: "[]"})
	mustSavePair(t, st, PairScore{FromClipID: b.ID, ToClipID: c.ID, InputKey: "bc", Issues: "[]"})
	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: c.ID, InputKey: "hc", Error: "rusak"})
	mustSavePair(t, st, PairScore{FromClipID: oh.ID, ToClipID: ob.ID, InputKey: "lain", Issues: "[]"})

	// b dipakai sebagai asal (b→c) dan tujuan (h→b): keduanya ikut terhapus.
	if err := st.DeleteClip(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListPairScores(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[PairKey{From: h.ID, To: c.ID}]; len(got) != 1 || !ok {
		t.Fatalf("setelah hapus klip: %+v, ingin hanya h→c", got)
	}

	if err := st.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if n := countPairScores(t, st); n != 1 {
		t.Fatalf("setelah hapus proyek tersisa %d baris, ingin 1 (milik proyek lain)", n)
	}
	if got, _ := st.ListPairScores(ctx, other.ID); len(got) != 1 {
		t.Fatalf("baris proyek lain harus tetap ada: %+v", got)
	}
}

func TestFindPairScoreByKey(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	a := mustProject(t, st)
	h := mustClip(t, st, a.ID, SegmentHook)
	b := mustClip(t, st, a.ID, SegmentBody)
	c := mustClip(t, st, a.ID, SegmentCTA)

	issues := `[{"code":"produk_beda","quote_a":"sabun","quote_b":"sampo"}]`
	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: b.ID, InputKey: "sama", Issues: issues})
	mustSavePair(t, st, PairScore{FromClipID: b.ID, ToClipID: c.ID, InputKey: "gagal", Error: "jawaban rusak"})

	// Kunci yang sama ditemukan dari mana pun (lintas pasangan dan proyek).
	got, found, err := st.FindPairScoreByKey(ctx, "sama")
	if err != nil || !found || got != issues {
		t.Fatalf("kunci sukses: issues %q found=%v err=%v", got, found, err)
	}
	// "[]" (tanpa masalah) juga hasil yang sah.
	mustSavePair(t, st, PairScore{FromClipID: h.ID, ToClipID: c.ID, InputKey: "mulus", Issues: "[]"})
	if got, found, err := st.FindPairScoreByKey(ctx, "mulus"); err != nil || !found || got != "[]" {
		t.Fatalf("kunci mulus: issues %q found=%v err=%v", got, found, err)
	}
	// Baris gagal tidak pernah dipakai sebagai cache.
	if got, found, err := st.FindPairScoreByKey(ctx, "gagal"); err != nil || found || got != "" {
		t.Fatalf("kunci gagal: issues %q found=%v err=%v, ingin tidak ditemukan", got, found, err)
	}
	if _, found, err := st.FindPairScoreByKey(ctx, "tidak-ada"); err != nil || found {
		t.Fatalf("kunci tidak ada: found=%v err=%v", found, err)
	}
}

func TestClearFailedPairScores(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	a := mustProject(t, st)
	bp := mustProject(t, st)
	ah := mustClip(t, st, a.ID, SegmentHook)
	ab := mustClip(t, st, a.ID, SegmentBody)
	ac := mustClip(t, st, a.ID, SegmentCTA)
	bh := mustClip(t, st, bp.ID, SegmentHook)
	bb := mustClip(t, st, bp.ID, SegmentBody)
	bc := mustClip(t, st, bp.ID, SegmentCTA)

	mustSavePair(t, st, PairScore{FromClipID: ah.ID, ToClipID: ab.ID, InputKey: "a1", Issues: "[]"})
	mustSavePair(t, st, PairScore{FromClipID: ab.ID, ToClipID: ac.ID, InputKey: "a2", Error: "rusak"})
	mustSavePair(t, st, PairScore{FromClipID: ah.ID, ToClipID: ac.ID, InputKey: "a3", Error: "rusak"})
	mustSavePair(t, st, PairScore{FromClipID: bh.ID, ToClipID: bb.ID, InputKey: "b1", Issues: "[]"})
	mustSavePair(t, st, PairScore{FromClipID: bb.ID, ToClipID: bc.ID, InputKey: "b2", Error: "rusak"})

	n, err := st.ClearFailedPairScores(ctx, a.ID)
	if err != nil || n != 2 {
		t.Fatalf("hapus gagal proyek A: %d baris, err %v; ingin 2", n, err)
	}
	if got, _ := st.ListPairScores(ctx, a.ID); len(got) != 1 || got[PairKey{From: ah.ID, To: ab.ID}].InputKey != "a1" {
		t.Fatalf("proyek A tersisa: %+v, ingin hanya a1", got)
	}
	if got, _ := st.ListPairScores(ctx, bp.ID); len(got) != 2 {
		t.Fatalf("proyek B tidak boleh tersentuh: %+v", got)
	}

	// Gagal lagi di A, lalu 0 menghapus semua yang gagal di semua proyek.
	mustSavePair(t, st, PairScore{FromClipID: ab.ID, ToClipID: ac.ID, InputKey: "a2", Error: "rusak"})
	n, err = st.ClearFailedPairScores(ctx, 0)
	if err != nil || n != 2 {
		t.Fatalf("hapus semua yang gagal: %d baris, err %v; ingin 2", n, err)
	}
	if n := countPairScores(t, st); n != 2 {
		t.Fatalf("baris sukses tersisa %d, ingin 2", n)
	}
	if n, err := st.ClearFailedPairScores(ctx, 0); err != nil || n != 0 {
		t.Fatalf("panggilan kedua: %d baris, err %v", n, err)
	}
}
