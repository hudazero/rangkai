package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rangkai/internal/subtitle"
)

// Status transkrip klip.
const (
	// TranscriptNone: belum diantrikan (misalnya STT tidak aktif).
	TranscriptNone       = "none"
	TranscriptQueued     = "queued"
	TranscriptProcessing = "processing"
	TranscriptDone       = "done"
	TranscriptFailed     = "failed"
	// TranscriptSkipped: klip tanpa audio, tidak ada yang ditranskrip.
	TranscriptSkipped = "skipped"
)

// ErrTranscriptBusy dikembalikan bila transkrip tidak bisa diubah sekarang:
// klip belum siap, tanpa audio, atau transkripnya sedang dikerjakan.
var ErrTranscriptBusy = errors.New("transkrip belum bisa diubah sekarang")

// ErrSegmentCount dikembalikan bila jumlah baris editan tidak sama dengan
// jumlah segmen transkrip.
var ErrSegmentCount = errors.New("jumlah baris tidak sama dengan jumlah segmen transkrip")

// ErrTranscriptChanged dikembalikan RetryTranscriptIf bila transkrip klip
// sudah berubah dari keadaan yang diharapkan pemanggil.
var ErrTranscriptChanged = errors.New("transkrip sudah berubah")

func decodeSegments(raw string) []subtitle.Segment {
	segs := []subtitle.Segment{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &segs) // JSON rusak → anggap kosong
	}
	if segs == nil {
		segs = []subtitle.Segment{}
	}
	return segs
}

func encodeSegments(segs []subtitle.Segment) (string, error) {
	if segs == nil {
		segs = []subtitle.Segment{}
	}
	raw, err := json.Marshal(segs)
	if err != nil {
		return "", fmt.Errorf("menyimpan segmen transkrip: %w", err)
	}
	return string(raw), nil
}

func (s *Store) QueueTranscripts(ctx context.Context) (int64, error) {
	return s.queueTranscriptsWhere(ctx, ``, false)
}

func (s *Store) QueueStartedTranscripts(ctx context.Context) (int64, error) {
	return s.queueTranscriptsWhere(ctx, `AND project_id IN (SELECT id FROM projects WHERE arranged_at IS NOT NULL OR draft_ai_at IS NOT NULL)`, false)
}

func (s *Store) QueueProjectTranscripts(ctx context.Context, projectID int64) (int64, error) {
	return s.queueTranscriptsWhere(ctx, `AND project_id = ?`, true, projectID)
}

func (s *Store) UnqueueProjectTranscripts(ctx context.Context, projectID int64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE clips SET transcript_status = 'none'
		WHERE project_id = ? AND transcript_status = 'queued'`, projectID)
	if err != nil {
		return fmt.Errorf("membatalkan antrian transkrip: %w", err)
	}
	return nil
}

func (s *Store) queueTranscriptsWhere(ctx context.Context, extraWhere string, includeFailed bool, args ...any) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("mengantrikan transkrip: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE clips SET transcript_status = 'skipped', transcript_error = ''
		WHERE status = 'ready' AND transcript_status = 'none' AND NOT has_audio `+extraWhere, args...); err != nil {
		return 0, fmt.Errorf("mengantrikan transkrip: %w", err)
	}
	statuses := `('none')`
	if includeFailed {
		statuses = `('none', 'failed')`
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE clips SET transcript_status = 'queued', transcript_error = ''
		WHERE status = 'ready' AND transcript_status IN `+statuses+` AND has_audio `+extraWhere, args...)
	if err != nil {
		return 0, fmt.Errorf("mengantrikan transkrip: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

// RecoverTranscripts dipanggil saat server start. Bila STT aktif, transkrip
// yang terhenti dikembalikan ke antrian. Bila tidak aktif, antrian
// dikosongkan ke "none" supaya output bersubtitle tidak menunggu selamanya;
// QueueTranscripts mengantrikannya lagi saat STT diaktifkan.
func (s *Store) RecoverTranscripts(ctx context.Context, sttEnabled bool) error {
	q := `UPDATE clips SET transcript_status = 'queued' WHERE transcript_status = 'processing'`
	if !sttEnabled {
		q = `UPDATE clips SET transcript_status = 'none' WHERE transcript_status IN ('queued', 'processing')`
	}
	if _, err := s.db.ExecContext(ctx, q); err != nil {
		return fmt.Errorf("memulihkan antrian transkrip: %w", err)
	}
	return nil
}

// ClaimTranscript mengambil satu klip yang menunggu transkrip dan
// menandainya "processing". ok bernilai false bila antrian kosong.
func (s *Store) ClaimTranscript(ctx context.Context) (c Clip, ok bool, err error) {
	row := s.db.QueryRowContext(ctx, `
		UPDATE clips SET transcript_status = 'processing', transcript_error = ''
		WHERE id = (SELECT id FROM clips WHERE status = 'ready' AND transcript_status = 'queued' ORDER BY id LIMIT 1)
		RETURNING `+clipCols)
	c, err = scanClip(row)
	if err != nil {
		if err = notFoundIfNoRows(err); err == ErrNotFound {
			return Clip{}, false, nil
		}
		return Clip{}, false, fmt.Errorf("mengambil antrian transkrip: %w", err)
	}
	return c, true, nil
}

// FinishTranscript menyimpan hasil transkrip. found bernilai false bila klip
// sudah dihapus atau diproses ulang sementara transkrip berjalan; hasilnya
// dibuang. Output bersubtitle yang memakai klip ini dirender ulang.
func (s *Store) FinishTranscript(ctx context.Context, id int64, lang string, segs []subtitle.Segment) (found bool, err error) {
	raw, err := encodeSegments(segs)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("menyimpan transkrip: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		UPDATE clips SET transcript_status = 'done', transcript_lang = ?, transcript_segments = ?,
			transcript_error = '', transcript_edited = 0
		WHERE id = ? AND status = 'ready' AND transcript_status = 'processing'`, lang, raw, id)
	if err != nil {
		return false, fmt.Errorf("menyimpan transkrip: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := rerenderSubtitledOutputs(ctx, tx, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// FailTranscript menandai transkrip gagal. Output bersubtitle yang memakai
// klip ini gagal dirender dengan pesan yang jelas, lalu otomatis diantrikan
// lagi begitu transkrip klip itu berhasil diulang.
func (s *Store) FailTranscript(ctx context.Context, id int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE clips SET transcript_status = 'failed', transcript_error = ?
		WHERE id = ? AND transcript_status = 'processing'`, msg, id)
	if err != nil {
		return fmt.Errorf("menyimpan status transkrip: %w", err)
	}
	return nil
}

// RequeueTranscript mengembalikan transkrip ke antrian (dipakai saat server
// dimatikan di tengah proses).
func (s *Store) RequeueTranscript(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE clips SET transcript_status = 'queued' WHERE id = ? AND transcript_status = 'processing'`, id)
	return err
}

// RetryTranscript mengantrikan ulang transkrip klip yang gagal atau sudah
// selesai (hasil edit ikut dibuang saat transkrip baru selesai).
func (s *Store) RetryTranscript(ctx context.Context, id int64) (Clip, error) {
	c, err := scanClip(s.db.QueryRowContext(ctx, `
		UPDATE clips SET transcript_status = 'queued', transcript_error = ''
		WHERE id = ? AND status = 'ready' AND has_audio AND transcript_status IN ('none', 'done', 'failed')
		RETURNING `+clipCols, id))
	if err == nil {
		return c, nil
	}
	if err = notFoundIfNoRows(err); err != ErrNotFound {
		return Clip{}, fmt.Errorf("mengantrikan ulang transkrip: %w", err)
	}
	if _, err := s.GetClip(ctx, id); err != nil {
		return Clip{}, err
	}
	return Clip{}, ErrTranscriptBusy
}

// RetryTranscriptIf sama dengan RetryTranscript, tetapi hanya bila same(c)
// benar untuk keadaan klip saat ini; selain itu ErrTranscriptChanged.
// Pemeriksaan dan pengantrian ulang ada dalam satu transaksi, jadi editan
// transkrip yang masuk di antaranya tidak terbuang diam-diam.
func (s *Store) RetryTranscriptIf(ctx context.Context, id int64, same func(Clip) bool) (Clip, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Clip{}, fmt.Errorf("mengantrikan ulang transkrip: %w", err)
	}
	defer tx.Rollback()

	c, err := scanClip(tx.QueryRowContext(ctx, `SELECT `+clipCols+` FROM clips WHERE id = ?`, id))
	if err != nil {
		return Clip{}, notFoundIfNoRows(err)
	}
	switch c.TranscriptStatus {
	case TranscriptNone, TranscriptDone, TranscriptFailed:
	default:
		return Clip{}, ErrTranscriptBusy
	}
	if c.Status != ClipReady || !c.HasAudio {
		return Clip{}, ErrTranscriptBusy
	}
	if !same(c) {
		return Clip{}, ErrTranscriptChanged
	}
	c, err = scanClip(tx.QueryRowContext(ctx, `
		UPDATE clips SET transcript_status = 'queued', transcript_error = ''
		WHERE id = ?
		RETURNING `+clipCols, id))
	if err != nil {
		return Clip{}, fmt.Errorf("mengantrikan ulang transkrip: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Clip{}, fmt.Errorf("mengantrikan ulang transkrip: %w", err)
	}
	return c, nil
}

// EditTranscript mengganti teks setiap segmen transkrip; waktunya tetap.
// texts harus sebanyak segmen yang ada. Segmen yang teksnya dikosongkan
// dibuang. Output bersubtitle yang memakai klip ini dirender ulang.
func (s *Store) EditTranscript(ctx context.Context, id int64, texts []string) (Clip, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Clip{}, fmt.Errorf("menyimpan transkrip: %w", err)
	}
	defer tx.Rollback()

	c, err := scanClip(tx.QueryRowContext(ctx, `SELECT `+clipCols+` FROM clips WHERE id = ?`, id))
	if err != nil {
		return Clip{}, notFoundIfNoRows(err)
	}
	if c.Status != ClipReady || c.TranscriptStatus != TranscriptDone {
		return Clip{}, ErrTranscriptBusy
	}
	if len(texts) != len(c.TranscriptSegments) {
		return Clip{}, ErrSegmentCount
	}

	segs := make([]subtitle.Segment, 0, len(texts))
	for i, t := range texts {
		t = strings.Join(strings.Fields(t), " ")
		if t == "" {
			continue
		}
		seg := c.TranscriptSegments[i]
		seg.Text = t
		segs = append(segs, seg)
	}
	raw, err := encodeSegments(segs)
	if err != nil {
		return Clip{}, err
	}
	c, err = scanClip(tx.QueryRowContext(ctx, `
		UPDATE clips SET transcript_segments = ?, transcript_edited = 1 WHERE id = ?
		RETURNING `+clipCols, raw, id))
	if err != nil {
		return Clip{}, fmt.Errorf("menyimpan transkrip: %w", err)
	}
	if err := rerenderSubtitledOutputs(ctx, tx, id); err != nil {
		return Clip{}, err
	}
	if err := tx.Commit(); err != nil {
		return Clip{}, fmt.Errorf("menyimpan transkrip: %w", err)
	}
	return c, nil
}

// rerenderSubtitledOutputs mengantrikan ulang output bersubtitle yang
// memakai klip ini, karena teks subtitlenya berubah. Output yang gagal ikut
// diantrikan (misalnya gagal karena transkrip klip ini sempat gagal). Output
// yang sedang dirender tetap "rendering"; render_rev yang naik membuat
// FinishOutput mengantrikannya lagi.
func rerenderSubtitledOutputs(ctx context.Context, q querier, clipID int64) error {
	pos, err := nextQueuePos(ctx, q)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `
		UPDATE outputs SET render_rev = render_rev + 1,
			queue_pos = ?,
			status = CASE WHEN status = 'rendering' THEN 'rendering' ELSE 'queued' END,
			attempts = CASE WHEN status = 'failed' THEN 0 ELSE attempts END,
			error = '', updated_at = `+nowSQL+`
		WHERE subtitles AND status IN ('done', 'rendering', 'failed')
			AND ? IN (hook_clip_id, body_clip_id, cta_clip_id)`, pos, clipID)
	if err != nil {
		return fmt.Errorf("mengantrikan ulang output bersubtitle: %w", err)
	}
	return nil
}
