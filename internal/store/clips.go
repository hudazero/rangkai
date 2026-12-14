package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"rangkai/internal/subtitle"
)

// Segment adalah bagian video: hook, body, atau cta.
type Segment string

const (
	SegmentHook Segment = "hook"
	SegmentBody Segment = "body"
	SegmentCTA  Segment = "cta"
)

// Valid melaporkan apakah segmen dikenal.
func (s Segment) Valid() bool {
	return s == SegmentHook || s == SegmentBody || s == SegmentCTA
}

// Letter adalah huruf awal segmen untuk label klip (H, B, C).
func (s Segment) Letter() string {
	switch s {
	case SegmentHook:
		return "H"
	case SegmentBody:
		return "B"
	case SegmentCTA:
		return "C"
	}
	return "?"
}

// Status klip.
const (
	ClipUploading  = "uploading"
	ClipQueued     = "queued"
	ClipProcessing = "processing"
	ClipReady      = "ready"
	ClipFailed     = "failed"
)

// Clip adalah satu file video yang diupload ke salah satu segmen.
type Clip struct {
	ID           int64   `json:"id"`
	ProjectID    int64   `json:"project_id"`
	Segment      Segment `json:"segment"`
	Position     int     `json:"position"`
	Label        string  `json:"label"`
	OriginalName string  `json:"original_name"`
	SizeBytes    int64   `json:"size_bytes"`
	Status       string  `json:"status"`
	Error        string  `json:"error"`
	// DurationSec adalah durasi klip hasil normalisasi (setelah dipangkas).
	DurationSec float64 `json:"duration_sec"`
	SrcWidth    int     `json:"src_width"`
	SrcHeight   int     `json:"src_height"`
	SrcFPS      float64 `json:"src_fps"`
	HasAudio    bool    `json:"has_audio"`
	// TrimStartSec dan TrimEndSec adalah jeda senyap yang dipangkas dari
	// awal dan akhir file asli.
	TrimStartSec float64 `json:"trim_start_sec"`
	TrimEndSec   float64 `json:"trim_end_sec"`
	// LoudnessLUFS adalah kenyaringan audio asli sebelum disamakan;
	// null bila klip tanpa audio atau senyap.
	LoudnessLUFS *float64 `json:"loudness_lufs"`
	// DuplicateOf berisi ID klip lama yang rekamannya sama dengan klip ini.
	DuplicateOf      *int64 `json:"duplicate_of"`
	DuplicateIgnored bool   `json:"duplicate_ignored"`
	// Transkrip suara untuk subtitle (lihat konstanta Transcript*).
	TranscriptStatus   string             `json:"transcript_status"`
	TranscriptLang     string             `json:"transcript_lang"`
	TranscriptSegments []subtitle.Segment `json:"transcript_segments"`
	TranscriptError    string             `json:"transcript_error"`
	// TranscriptEdited bernilai true bila teksnya sudah diubah manual lewat UI.
	TranscriptEdited bool   `json:"transcript_edited"`
	SHA256           string `json:"-"`
	NormVersion      int    `json:"-"`
	Attempts         int    `json:"-"`
	CreatedAt        string `json:"created_at"`
}

// ClipMedia adalah hasil pemrosesan yang disimpan setelah klip dinormalisasi.
type ClipMedia struct {
	DurationSec  float64
	SrcWidth     int
	SrcHeight    int
	SrcFPS       float64
	HasAudio     bool
	TrimStartSec float64
	TrimEndSec   float64
	LoudnessLUFS *float64
	// Fingerprint boleh nil bila gagal dibuat; klip itu tidak ikut dicek duplikatnya.
	Fingerprint []byte
	NormVersion int
	// QueueTranscript langsung mengantrikan transkrip klip ini (STT aktif).
	// Klip tanpa audio selalu ditandai "skipped".
	QueueTranscript bool
}

const clipCols = `id, project_id, segment, position, original_name, size_bytes, status, error,
	duration_sec, src_width, src_height, src_fps, has_audio, trim_start_sec, trim_end_sec, loudness_lufs,
	dup_of, dup_ignored, transcript_status, transcript_lang, transcript_segments, transcript_error,
	transcript_edited, sha256, norm_version, attempts, created_at`

const clipOrder = ` ORDER BY CASE segment WHEN 'hook' THEN 1 WHEN 'body' THEN 2 ELSE 3 END, position`

func scanClip(row interface{ Scan(...any) error }) (Clip, error) {
	var c Clip
	var loudness sql.NullFloat64
	var dupOf sql.NullInt64
	var segments string
	err := row.Scan(&c.ID, &c.ProjectID, &c.Segment, &c.Position, &c.OriginalName, &c.SizeBytes,
		&c.Status, &c.Error, &c.DurationSec, &c.SrcWidth, &c.SrcHeight, &c.SrcFPS, &c.HasAudio,
		&c.TrimStartSec, &c.TrimEndSec, &loudness, &dupOf, &c.DuplicateIgnored,
		&c.TranscriptStatus, &c.TranscriptLang, &segments, &c.TranscriptError, &c.TranscriptEdited,
		&c.SHA256, &c.NormVersion, &c.Attempts, &c.CreatedAt)
	c.Label = c.Segment.Letter() + strconv.Itoa(c.Position)
	c.TranscriptSegments = decodeSegments(segments)
	if loudness.Valid {
		v := loudness.Float64
		c.LoudnessLUFS = &v
	}
	c.DuplicateOf = nullToPtr(dupOf)
	return c, err
}

func queryClips(ctx context.Context, q querier, where string, args ...any) ([]Clip, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+clipCols+` FROM clips `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("membaca klip: %w", err)
	}
	defer rows.Close()

	clips := []Clip{}
	for rows.Next() {
		c, err := scanClip(rows)
		if err != nil {
			return nil, fmt.Errorf("membaca klip: %w", err)
		}
		clips = append(clips, c)
	}
	return clips, rows.Err()
}

// CreateClip membuat klip berstatus "uploading" dengan nomor urut berikutnya
// di segmennya. Satu statement, jadi aman dari upload bersamaan.
func (s *Store) CreateClip(ctx context.Context, projectID int64, seg Segment, originalName string) (Clip, error) {
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO clips (project_id, segment, position, original_name)
		SELECT ?, ?, COALESCE(MAX(position), 0) + 1, ?
		FROM clips WHERE project_id = ? AND segment = ?
		RETURNING `+clipCols,
		projectID, seg, originalName, projectID, seg)
	c, err := scanClip(row)
	if err != nil {
		return Clip{}, fmt.Errorf("membuat klip: %w", err)
	}
	return c, nil
}

// DuplicateError dikembalikan MarkClipUploaded bila proyek sudah punya klip
// dengan isi file yang sama persis.
type DuplicateError struct {
	Existing Clip
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("file sama persis dengan klip %s (%s)", e.Existing.Label, e.Existing.OriginalName)
}

// MarkClipUploaded menandai upload selesai sehingga klip masuk antrian proses.
// sha256 adalah hash isi file; bila proyek sudah punya klip dengan hash yang
// sama (di segmen mana pun), klip tidak diubah dan *DuplicateError
// dikembalikan. sha256 kosong melewati pengecekan.
func (s *Store) MarkClipUploaded(ctx context.Context, id, size int64, sha256 string) (Clip, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Clip{}, fmt.Errorf("menyimpan upload: %w", err)
	}
	defer tx.Rollback()

	if sha256 != "" {
		existing, err := scanClip(tx.QueryRowContext(ctx, `
			SELECT `+clipCols+` FROM clips
			WHERE project_id = (SELECT project_id FROM clips WHERE id = ?) AND sha256 = ? AND id <> ?
			ORDER BY id LIMIT 1`, id, sha256, id))
		if err == nil {
			return Clip{}, &DuplicateError{Existing: existing}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Clip{}, fmt.Errorf("memeriksa duplikat: %w", err)
		}
	}

	c, err := scanClip(tx.QueryRowContext(ctx,
		`UPDATE clips SET status = 'queued', size_bytes = ?, sha256 = ? WHERE id = ? RETURNING `+clipCols,
		size, sha256, id))
	if err != nil {
		return Clip{}, notFoundIfNoRows(err)
	}
	if err := tx.Commit(); err != nil {
		return Clip{}, fmt.Errorf("menyimpan upload: %w", err)
	}
	return c, nil
}

// GetClip mengembalikan satu klip, atau ErrNotFound.
func (s *Store) GetClip(ctx context.Context, id int64) (Clip, error) {
	c, err := scanClip(s.db.QueryRowContext(ctx, `SELECT `+clipCols+` FROM clips WHERE id = ?`, id))
	if err != nil {
		return Clip{}, notFoundIfNoRows(err)
	}
	return c, nil
}

// ListClips mengembalikan klip proyek, urut Hook → Body → CTA lalu nomor urut.
func (s *Store) ListClips(ctx context.Context, projectID int64) ([]Clip, error) {
	return queryClips(ctx, s.db, `WHERE project_id = ?`+clipOrder, projectID)
}

// DeleteClip menghapus klip dan output yang memakainya (cascade).
func (s *Store) DeleteClip(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM clips WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("menghapus klip: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimQueuedClip mengambil satu klip dari antrian dan menandainya "processing".
// ok bernilai false bila antrian kosong.
func (s *Store) ClaimQueuedClip(ctx context.Context) (c Clip, ok bool, err error) {
	row := s.db.QueryRowContext(ctx, `
		UPDATE clips SET status = 'processing', error = ''
		WHERE id = (SELECT id FROM clips WHERE status = 'queued' ORDER BY id LIMIT 1)
		RETURNING `+clipCols)
	c, err = scanClip(row)
	if err != nil {
		if err = notFoundIfNoRows(err); err == ErrNotFound {
			return Clip{}, false, nil
		}
		return Clip{}, false, fmt.Errorf("mengambil antrian klip: %w", err)
	}
	return c, true, nil
}

// FinishClip menandai klip siap dipakai. found bernilai false bila klip
// sudah dihapus selama diproses.
//
// Transkrip lama dibuang karena waktunya bisa bergeser bila pemangkasan
// jeda senyap berubah. Transkrip baru langsung diantrikan bila
// m.QueueTranscript, dalam UPDATE yang sama, supaya tidak ada jeda saat
// klip sudah siap tetapi output bersubtitle belum tahu harus menunggu.
func (s *Store) FinishClip(ctx context.Context, id int64, m ClipMedia) (found bool, err error) {
	var fingerprint any // nil → NULL, bukan blob kosong
	if len(m.Fingerprint) > 0 {
		fingerprint = m.Fingerprint
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE clips SET status = 'ready', error = '', attempts = 0, duration_sec = ?, src_width = ?,
			src_height = ?, src_fps = ?, has_audio = ?, trim_start_sec = ?, trim_end_sec = ?,
			loudness_lufs = ?, fingerprint = ?, norm_version = ?,
			transcript_status = CASE WHEN NOT ? THEN 'skipped' WHEN ? THEN 'queued' ELSE 'none' END,
			transcript_lang = '', transcript_segments = '[]', transcript_error = '', transcript_edited = 0
		WHERE id = ?`,
		m.DurationSec, m.SrcWidth, m.SrcHeight, m.SrcFPS, m.HasAudio, m.TrimStartSec, m.TrimEndSec,
		m.LoudnessLUFS, fingerprint, m.NormVersion, m.HasAudio, m.QueueTranscript, id)
	if err != nil {
		return false, fmt.Errorf("menyimpan hasil klip: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FailClip menandai klip gagal diproses oleh pipeline normVersion, lalu
// menggagalkan output dalam antrian yang memakainya.
func (s *Store) FailClip(ctx context.Context, id int64, normVersion int, msg string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("menyimpan status klip: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE clips SET status = 'failed', error = ?, norm_version = ? WHERE id = ?`, msg, normVersion, id); err != nil {
		return fmt.Errorf("menyimpan status klip: %w", err)
	}
	if err := failOutputsOfFailedClips(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// RequeueClip mengembalikan klip ke antrian (dipakai saat server dimatikan
// di tengah proses).
func (s *Store) RequeueClip(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE clips SET status = 'queued' WHERE id = ? AND status = 'processing'`, id)
	return err
}

// ---- duplikat ----

// DedupCandidate adalah klip siap yang punya fingerprint.
type DedupCandidate struct {
	ID          int64
	Ignored     bool
	Fingerprint []byte
}

// DedupCandidates mengembalikan klip siap berfingerprint di proyek, urut ID.
func (s *Store) DedupCandidates(ctx context.Context, projectID int64) ([]DedupCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, dup_ignored, fingerprint FROM clips
		WHERE project_id = ? AND status = 'ready' AND fingerprint IS NOT NULL
		ORDER BY id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("membaca fingerprint klip: %w", err)
	}
	defer rows.Close()

	var res []DedupCandidate
	for rows.Next() {
		var c DedupCandidate
		if err := rows.Scan(&c.ID, &c.Ignored, &c.Fingerprint); err != nil {
			return nil, fmt.Errorf("membaca fingerprint klip: %w", err)
		}
		res = append(res, c)
	}
	return res, rows.Err()
}

// SetDuplicates mengganti semua tanda duplikat di proyek: dupOf memetakan
// ID klip ke ID klip lama yang sama rekamannya. Klip yang tidak ada di map
// tidak lagi ditandai. Pasangan yang salah satu kliknya sudah dihapus dilewati.
func (s *Store) SetDuplicates(ctx context.Context, projectID int64, dupOf map[int64]int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("menyimpan duplikat: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE clips SET dup_of = NULL WHERE project_id = ? AND dup_of IS NOT NULL`, projectID); err != nil {
		return fmt.Errorf("menyimpan duplikat: %w", err)
	}
	for id, orig := range dupOf {
		if _, err := tx.ExecContext(ctx, `
			UPDATE clips SET dup_of = ?
			WHERE id = ? AND project_id = ? AND dup_ignored = 0
				AND EXISTS (SELECT 1 FROM clips WHERE id = ? AND project_id = ?)`,
			orig, id, projectID, orig, projectID); err != nil {
			return fmt.Errorf("menyimpan duplikat: %w", err)
		}
	}
	return tx.Commit()
}

// IgnoreDuplicate menandai klip "bukan duplikat": klip ini tidak akan
// ditandai sebagai duplikat klip lain lagi.
func (s *Store) IgnoreDuplicate(ctx context.Context, id int64) (Clip, error) {
	c, err := scanClip(s.db.QueryRowContext(ctx,
		`UPDATE clips SET dup_ignored = 1, dup_of = NULL WHERE id = ? RETURNING `+clipCols, id))
	if err != nil {
		return Clip{}, notFoundIfNoRows(err)
	}
	return c, nil
}
