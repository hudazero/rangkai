package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// Status output.
const (
	OutputQueued    = "queued"
	OutputRendering = "rendering"
	OutputDone      = "done"
	OutputFailed    = "failed"
)

// Pilihan pengguna atas satu output.
const (
	PickNone = "none" // belum dipilih
	PickKeep = "keep" // disimpan
	PickDrop = "drop" // dibuang
)

// ValidPick melaporkan apakah s nilai pilihan yang dikenal.
func ValidPick(s string) bool { return s == PickNone || s == PickKeep || s == PickDrop }

// Output adalah satu video hasil kombinasi klip.
type Output struct {
	ID          int64   `json:"id"`
	ProjectID   int64   `json:"project_id"`
	HookClipID  *int64  `json:"hook_clip_id"`
	BodyClipID  *int64  `json:"body_clip_id"`
	CTAClipID   *int64  `json:"cta_clip_id"`
	ComboKey    string  `json:"-"`
	Label       string  `json:"label"`
	Status      string  `json:"status"`
	Error       string  `json:"error"`
	DurationSec float64 `json:"duration_sec"`
	SizeBytes   int64   `json:"size_bytes"`
	// Subtitles: klip dibakari subtitle dari transkripnya.
	Subtitles bool `json:"subtitles"`
	// Rev naik setiap kali output harus dirender ulang; lihat FinishOutput.
	Rev int64 `json:"-"`
	// Pick adalah pilihan pengguna: none, keep, atau drop. Mengubahnya tidak
	// menyentuh UpdatedAt supaya video yang sedang diputar tidak dimuat ulang.
	Pick string `json:"pick"`
	// QueuePos adalah urutan render dalam proyek; worker mengambil output
	// antrian dengan QueuePos terkecil (lalu ID terkecil) lebih dulu.
	QueuePos  int64  `json:"-"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// ClipIDs mengembalikan ID klip yang dipakai, berurutan Hook → Body → CTA.
func (o Output) ClipIDs() []int64 {
	var ids []int64
	for _, id := range []*int64{o.HookClipID, o.BodyClipID, o.CTAClipID} {
		if id != nil {
			ids = append(ids, *id)
		}
	}
	return ids
}

func (o Output) IsDraft() bool { return strings.HasPrefix(o.ComboKey, "draft:") }

func (o Output) StaleCombo(live map[string]bool) bool {
	return !o.IsDraft() && !live[o.ComboKey]
}

func HasComboOutput(outputs []Output) bool {
	for _, o := range outputs {
		if !o.IsDraft() {
			return true
		}
	}
	return false
}

// NewOutput adalah data untuk membuat atau mengantrikan ulang output.
type NewOutput struct {
	ProjectID  int64
	HookClipID *int64
	BodyClipID *int64
	CTAClipID  *int64
	ComboKey   string
	Label      string
	Subtitles  bool
	// QueuePos dipakai hanya bila output baru dibuat atau diantrikan ulang;
	// output yang tidak diantrikan ulang tetap memakai nilai lamanya. Isi
	// dengan NextQueuePos + indeks kombinasi dalam urutan render.
	QueuePos int64
}

const outputCols = `id, project_id, hook_clip_id, body_clip_id, cta_clip_id, combo_key, label, status, error,
	duration_sec, size_bytes, subtitles, render_rev, pick, queue_pos, created_at, updated_at`

func scanOutput(row interface{ Scan(...any) error }) (Output, error) {
	var o Output
	var hook, body, cta sql.NullInt64
	err := row.Scan(&o.ID, &o.ProjectID, &hook, &body, &cta, &o.ComboKey, &o.Label, &o.Status, &o.Error,
		&o.DurationSec, &o.SizeBytes, &o.Subtitles, &o.Rev, &o.Pick, &o.QueuePos, &o.CreatedAt, &o.UpdatedAt)
	o.HookClipID = nullToPtr(hook)
	o.BodyClipID = nullToPtr(body)
	o.CTAClipID = nullToPtr(cta)
	return o, err
}

func nullToPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func (s *Store) queryOutputs(ctx context.Context, where string, args ...any) ([]Output, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+outputCols+` FROM outputs `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("membaca output: %w", err)
	}
	defer rows.Close()

	outputs := []Output{}
	for rows.Next() {
		o, err := scanOutput(rows)
		if err != nil {
			return nil, fmt.Errorf("membaca output: %w", err)
		}
		outputs = append(outputs, o)
	}
	return outputs, rows.Err()
}

// UpsertOutput membuat output untuk kombinasi baru, atau mengantrikan ulang
// output yang sebelumnya gagal atau yang opsi subtitlenya berubah. Output
// yang sedang dirender tetap "rendering"; render_rev yang naik membuat
// hasilnya diantrikan lagi. queued bernilai true bila output akan dirender.
// n.QueuePos hanya ditulis bila output dibuat atau diantrikan ulang.
//
// Klausa WHERE pada ON CONFLICT adalah padanan SQL dari WouldRequeue; bila
// salah satunya diubah, ubah keduanya (tes paritas di outputs_test.go).
func (s *Store) UpsertOutput(ctx context.Context, n NewOutput) (queued bool, err error) {
	return upsertOutput(ctx, s.db, n)
}

func upsertOutput(ctx context.Context, q querier, n NewOutput) (bool, error) {
	res, err := q.ExecContext(ctx, `
		INSERT INTO outputs (project_id, hook_clip_id, body_clip_id, cta_clip_id, combo_key, label, subtitles, queue_pos)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, combo_key) DO UPDATE SET
			subtitles = excluded.subtitles,
			queue_pos = excluded.queue_pos,
			render_rev = outputs.render_rev + 1,
			status = CASE WHEN outputs.status = 'rendering' THEN 'rendering' ELSE 'queued' END,
			error = '',
			attempts = CASE WHEN outputs.status = 'rendering' THEN outputs.attempts ELSE 0 END,
			updated_at = `+nowSQL+`
		WHERE outputs.status = 'failed' OR outputs.subtitles <> excluded.subtitles`,
		n.ProjectID, n.HookClipID, n.BodyClipID, n.CTAClipID, n.ComboKey, n.Label, n.Subtitles, n.QueuePos)
	if err != nil {
		return false, fmt.Errorf("menyimpan output: %w", err)
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

// WouldRequeue adalah predikat tunggal "output yang sudah ada akan
// diantrikan ulang oleh UpsertOutput": statusnya gagal, atau pilihan
// subtitle berbeda. Dry-run render memakai fungsi ini; UpsertOutput memakai
// klausa SQL yang setara (dijaga tes paritas).
func WouldRequeue(o Output, subtitles bool) bool {
	return o.Status == OutputFailed || o.Subtitles != subtitles
}

// CountOutputsByStatus menghitung output berstatus status di semua proyek.
func (s *Store) CountOutputsByStatus(ctx context.Context, status string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM outputs WHERE status = ?`, status).Scan(&n); err != nil {
		return 0, fmt.Errorf("menghitung output: %w", err)
	}
	return n, nil
}

// NextQueuePos mengembalikan nomor urut render berikutnya: MAX(queue_pos)+1
// dari semua output di semua proyek, atau 0 bila belum ada output.
// Permintaan render mengisi NewOutput.QueuePos dengan nilai ini + indeks
// kombinasi, sehingga antrian baru dirender setelah antrian lama. Nomornya
// global karena ClaimQueuedOutput mengurutkan lintas proyek; nomor per proyek
// membuat proyek yang jarang dirender selalu menyalip antrian proyek lain.
func (s *Store) NextQueuePos(ctx context.Context) (int64, error) {
	return nextQueuePos(ctx, s.db)
}

// nextQueuePos adalah query NextQueuePos lewat q, supaya transaksi lain
// (SetClipEdit) memakai nomor global yang sama.
func nextQueuePos(ctx context.Context, q querier) (int64, error) {
	var next int64
	err := q.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(queue_pos) + 1, 0) FROM outputs`).Scan(&next)
	if err != nil {
		return 0, fmt.Errorf("membaca urutan antrian: %w", err)
	}
	return next, nil
}

// QueueStatus meringkas antrian render dari daftar output satu proyek:
// jumlah output berstatus queued dan label output yang akan diambil lebih
// dulu (QueuePos lalu ID terkecil, sama dengan ClaimQueuedOutput), atau ""
// bila antrian kosong. Output yang kliknya belum siap tetap dihitung.
func QueueStatus(outputs []Output) (count int, next string) {
	var first *Output
	for i := range outputs {
		o := &outputs[i]
		if o.Status != OutputQueued {
			continue
		}
		count++
		if first == nil || o.QueuePos < first.QueuePos || (o.QueuePos == first.QueuePos && o.ID < first.ID) {
			first = o
		}
	}
	if first != nil {
		next = first.Label
	}
	return count, next
}

// GetOutput mengembalikan satu output, atau ErrNotFound.
func (s *Store) GetOutput(ctx context.Context, id int64) (Output, error) {
	o, err := scanOutput(s.db.QueryRowContext(ctx, `SELECT `+outputCols+` FROM outputs WHERE id = ?`, id))
	if err != nil {
		return Output{}, notFoundIfNoRows(err)
	}
	return o, nil
}

// ListOutputs mengembalikan output proyek urut waktu dibuat.
func (s *Store) ListOutputs(ctx context.Context, projectID int64) ([]Output, error) {
	return s.queryOutputs(ctx, `WHERE project_id = ? ORDER BY id`, projectID)
}

// OutputsUsingClip mengembalikan output yang memakai klip tertentu.
func (s *Store) OutputsUsingClip(ctx context.Context, clipID int64) ([]Output, error) {
	return s.queryOutputs(ctx, `WHERE hook_clip_id = ? OR body_clip_id = ? OR cta_clip_id = ?`, clipID, clipID, clipID)
}

// SetPicks mengubah pilihan (none, keep, atau drop) beberapa output milik
// satu proyek dan mengembalikan jumlah output yang benar-benar berubah. ID
// milik proyek lain atau yang tidak ada diabaikan tanpa error.
//
// updated_at sengaja tidak disentuh: UI memakainya sebagai versi cache file
// video, sehingga mengubahnya membuat video yang sedang diputar dimuat ulang.
func (s *Store) SetPicks(ctx context.Context, projectID int64, ids []int64, pick string) (int64, error) {
	if !ValidPick(pick) {
		return 0, fmt.Errorf("pilihan %q tidak dikenal", pick)
	}
	if ids == nil {
		ids = []int64{} // json.Marshal(nil) menghasilkan "null", bukan array
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return 0, fmt.Errorf("menyimpan pilihan: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE outputs SET pick = ?
		WHERE project_id = ? AND pick <> ? AND id IN (SELECT value FROM json_each(?))`,
		pick, projectID, pick, string(idsJSON))
	if err != nil {
		return 0, fmt.Errorf("menyimpan pilihan: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteOutput menghapus satu output. File di disk dihapus oleh pemanggil.
func (s *Store) DeleteOutput(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM outputs WHERE id = ?`, id)
	return err
}

// ClaimQueuedOutput mengambil satu output dari antrian dan menandainya
// "rendering", berurutan menurut queue_pos lalu id. Output yang salah satu kliknya belum siap (misalnya sedang
// diproses ulang), atau yang bersubtitle sementara transkrip kliknya masih
// dikerjakan, dilewati dulu.
func (s *Store) ClaimQueuedOutput(ctx context.Context) (o Output, ok bool, err error) {
	row := s.db.QueryRowContext(ctx, `
		UPDATE outputs SET status = 'rendering', error = '', updated_at = `+nowSQL+`
		WHERE id = (
			SELECT o.id FROM outputs o
			WHERE o.status = 'queued' AND NOT EXISTS (
				SELECT 1 FROM clips c
				WHERE c.id IN (o.hook_clip_id, o.body_clip_id, o.cta_clip_id)
					AND (c.status <> 'ready'
						OR (o.subtitles AND c.transcript_status IN ('queued', 'processing'))))
				AND NOT (o.draft_json <> '' AND EXISTS (
					SELECT 1 FROM json_each(o.draft_json, '$.segments') seg
					JOIN clips c ON c.project_id = o.project_id
						AND c.status IN ('uploading', 'queued', 'processing')
						AND (c.id = json_extract(seg.value, '$.clip_id')
							OR (json_type(seg.value, '$.layers') = 'array' AND EXISTS (
								SELECT 1 FROM json_each(seg.value, '$.layers') lay
								WHERE json_extract(lay.value, '$.type') = 'video'
									AND c.id = json_extract(lay.value, '$.clip_id'))))))
			ORDER BY o.queue_pos, o.id LIMIT 1)
		RETURNING `+outputCols)
	o, err = scanOutput(row)
	if err != nil {
		if err = notFoundIfNoRows(err); err == ErrNotFound {
			return Output{}, false, nil
		}
		return Output{}, false, fmt.Errorf("mengambil antrian output: %w", err)
	}
	return o, true, nil
}

// FinishOutput menandai output selesai. rev adalah Output.Rev saat output
// diambil dari antrian; bila sudah berubah (opsi subtitle atau transkrip
// diubah selama render), output diantrikan lagi. found bernilai false bila
// output sudah dihapus selama dirender. attempts dikembalikan ke 0 (seperti
// FinishClip) karena render berhasil sampai selesai.
func (s *Store) FinishOutput(ctx context.Context, id, rev int64, durationSec float64, size int64) (found bool, err error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE outputs SET status = CASE WHEN render_rev = ? THEN 'done' ELSE 'queued' END,
			error = '', attempts = 0, duration_sec = ?, size_bytes = ?, updated_at = `+nowSQL+`
		WHERE id = ?`, rev, durationSec, size, id)
	if err != nil {
		return false, fmt.Errorf("menyimpan hasil output: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FailOutput menandai output gagal dirender. Bila rev sudah berubah selama
// render, output diantrikan lagi dengan pengaturan barunya.
func (s *Store) FailOutput(ctx context.Context, id, rev int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE outputs SET status = CASE WHEN render_rev = ? THEN 'failed' ELSE 'queued' END,
			error = CASE WHEN render_rev = ? THEN ? ELSE '' END, updated_at = `+nowSQL+`
		WHERE id = ?`, rev, rev, msg, id)
	return err
}

// RequeueOutput mengembalikan output ke antrian.
func (s *Store) RequeueOutput(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE outputs SET status = 'queued', updated_at = `+nowSQL+` WHERE id = ? AND status = 'rendering'`, id)
	return err
}
