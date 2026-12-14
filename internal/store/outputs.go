package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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
	Pick      string `json:"pick"`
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

// NewOutput adalah data untuk membuat atau mengantrikan ulang output.
type NewOutput struct {
	ProjectID  int64
	HookClipID *int64
	BodyClipID *int64
	CTAClipID  *int64
	ComboKey   string
	Label      string
	Subtitles  bool
}

const outputCols = `id, project_id, hook_clip_id, body_clip_id, cta_clip_id, combo_key, label, status, error,
	duration_sec, size_bytes, subtitles, render_rev, pick, created_at, updated_at`

func scanOutput(row interface{ Scan(...any) error }) (Output, error) {
	var o Output
	var hook, body, cta sql.NullInt64
	err := row.Scan(&o.ID, &o.ProjectID, &hook, &body, &cta, &o.ComboKey, &o.Label, &o.Status, &o.Error,
		&o.DurationSec, &o.SizeBytes, &o.Subtitles, &o.Rev, &o.Pick, &o.CreatedAt, &o.UpdatedAt)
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
func (s *Store) UpsertOutput(ctx context.Context, n NewOutput) (queued bool, err error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO outputs (project_id, hook_clip_id, body_clip_id, cta_clip_id, combo_key, label, subtitles)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, combo_key) DO UPDATE SET
			subtitles = excluded.subtitles,
			render_rev = outputs.render_rev + 1,
			status = CASE WHEN outputs.status = 'rendering' THEN 'rendering' ELSE 'queued' END,
			error = '',
			attempts = CASE WHEN outputs.status = 'rendering' THEN outputs.attempts ELSE 0 END,
			updated_at = `+nowSQL+`
		WHERE outputs.status = 'failed' OR outputs.subtitles <> excluded.subtitles`,
		n.ProjectID, n.HookClipID, n.BodyClipID, n.CTAClipID, n.ComboKey, n.Label, n.Subtitles)
	if err != nil {
		return false, fmt.Errorf("menyimpan output: %w", err)
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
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
// "rendering". Output yang salah satu kliknya belum siap (misalnya sedang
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
			ORDER BY o.id LIMIT 1)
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
// output sudah dihapus selama dirender.
func (s *Store) FinishOutput(ctx context.Context, id, rev int64, durationSec float64, size int64) (found bool, err error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE outputs SET status = CASE WHEN render_rev = ? THEN 'done' ELSE 'queued' END,
			error = '', duration_sec = ?, size_bytes = ?, updated_at = `+nowSQL+`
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
