package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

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
	TranscriptEdited bool `json:"transcript_edited"`
	// Hasil pemeriksaan visual (lihat ClipVisual). VisualVersion 0 berarti
	// belum diperiksa; VisualChecked = VisualVersion > 0.
	VisualVersion int    `json:"-"`
	VisualChecked bool   `json:"visual_checked"`
	BlackStart    bool   `json:"black_start"`
	FrozenEnd     bool   `json:"frozen_end"`
	HasCard       bool   `json:"has_card"`
	VisualError   string `json:"visual_error"`
	MediaRevision int64  `json:"media_revision"`
	VisionVersion string `json:"-"`
	VisionJSON    string `json:"-"`
	// Potongan manual (lihat ClipEdit). EditStart/EditEnd adalah detik di
	// file asli; nil berarti otomatis. EditGainDB adalah penguatan tambahan
	// di atas normalisasi kenyaringan.
	EditStart  *float64 `json:"edit_start"`
	EditEnd    *float64 `json:"edit_end"`
	EditGainDB float64  `json:"edit_gain_db"`
	// SrcDuration adalah durasi file asli; 0 untuk klip yang belum
	// dinormalisasi ulang sejak kolom ini ada.
	SrcDuration float64 `json:"src_duration"`
	SHA256      string  `json:"-"`
	NormVersion int     `json:"-"`
	Attempts    int     `json:"-"`
	CreatedAt   string  `json:"created_at"`
}

// ClipVisual adalah hasil pemeriksaan visual satu klip: kartu 2x2 dan
// detektor awal hitam / akhir beku. Hanya informasi, tidak memengaruhi
// penilaian AI.
type ClipVisual struct {
	// Version adalah media.VisualVersion saat diperiksa; 0 berarti belum
	// diperiksa sehingga backfill akan mengambil klipnya.
	Version    int
	BlackStart bool
	FrozenEnd  bool
	HasCard    bool
	// Error kosong bila semua langkah berhasil. Pemanggil (worker) sudah
	// membuang path data root dan memotongnya ke 300 rune.
	Error string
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
	// Visual selalu ditulis ke kolom visual klip. Version 0 berarti "belum
	// diperiksa" (mis. pemeriksaan dilewati) sehingga backfill akan
	// mengambilnya; tidak ada arti "jangan ubah".
	Visual ClipVisual
	// SrcDuration adalah durasi file asli (hasil probe).
	SrcDuration float64
	// KeepTranscript: transkrip yang sudah selesai dipertahankan karena
	// linimasa klip tidak berubah (mis. hanya volume). Tidak berpengaruh
	// bila transkrip klip belum berstatus "done".
	KeepTranscript bool
	KeepVision     bool
}

// ErrClipBusy dikembalikan SetClipEdit bila klip sedang diupload, menunggu
// atau sedang dinormalisasi, atau transkripnya sedang dikerjakan. Output yang
// sedang dirender TIDAK membuat klip sibuk.
var ErrClipBusy = errors.New("klip sedang diupload atau diproses")

// ErrClipChanged dikembalikan SetClipEdit bila nilai klip sudah berbeda dari
// basis saat usulan dibuat.
var ErrClipChanged = errors.New("klip berubah sejak usulan dibuat")

// ClipEdit adalah potongan manual satu klip. Start/End adalah detik di file
// asli; nil berarti otomatis. GainDB adalah penguatan tambahan di atas
// normalisasi kenyaringan.
type ClipEdit struct {
	Start  *float64
	End    *float64
	GainDB float64
}

// ClipBasis adalah nilai klip saat usulan dibuat; SetClipEdit menolak
// dengan ErrClipChanged bila salah satunya sudah berbeda.
type ClipBasis struct {
	AnalysisKey  string   `json:"analysis_key,omitempty"`
	TrimStartSec float64  `json:"trim_start_sec"`
	DurationSec  float64  `json:"duration_sec"`
	EditStart    *float64 `json:"edit_start"`
	EditEnd      *float64 `json:"edit_end"`
	EditGainDB   float64  `json:"edit_gain_db"`
}

func (c Clip) AnalysisKey() (string, error) {
	segments, err := encodeSegments(c.TranscriptSegments)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%s\x00%s\x00%s\x00%s", c.MediaRevision, c.VisionVersion, c.VisionJSON, c.TranscriptStatus, segments)
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (c Clip) Captions() []subtitle.Segment {
	if c.TranscriptStatus != TranscriptDone {
		return nil
	}
	return subtitle.Captions(c.TranscriptSegments, c.DurationSec)
}

// Basis mengembalikan nilai klip yang diperiksa ulang saat usulan dijalankan.
func (c Clip) Basis() ClipBasis {
	return ClipBasis{
		TrimStartSec: c.TrimStartSec,
		DurationSec:  c.DurationSec,
		EditStart:    copyFloat(c.EditStart),
		EditEnd:      copyFloat(c.EditEnd),
		EditGainDB:   c.EditGainDB,
	}
}

// equal membandingkan dua basis persis: float harus sama (nilai REAL yang
// sama dari database) dan pointer nil berbeda dari pointer bernilai 0.
func (b ClipBasis) equal(o ClipBasis) bool {
	return b.TrimStartSec == o.TrimStartSec && b.DurationSec == o.DurationSec &&
		b.EditGainDB == o.EditGainDB && sameFloatPtr(b.EditStart, o.EditStart) &&
		sameFloatPtr(b.EditEnd, o.EditEnd)
}

func sameFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func copyFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func nullFloatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

// ClipEditOutcome adalah dampak SetClipEdit pada output yang memakai klip.
type ClipEditOutcome struct {
	// Requeued: output selesai/gagal yang diantrikan ulang.
	Requeued int
	// Rendering: output yang sedang dirender dan diberi revisi baru
	// (hasilnya diantrikan ulang saat render selesai).
	Rendering int
	// Kept: dari Requeued, berapa yang bertanda simpan.
	Kept int
}

const clipCols = `id, project_id, segment, position, original_name, size_bytes, status, error,
	duration_sec, src_width, src_height, src_fps, has_audio, trim_start_sec, trim_end_sec, loudness_lufs,
	dup_of, dup_ignored, transcript_status, transcript_lang, transcript_segments, transcript_error,
	transcript_edited, sha256, norm_version, attempts, created_at,
	visual_version, black_start, frozen_end, has_card, visual_error,
	edit_start, edit_end, edit_gain_db, src_duration, media_revision, vision_version, vision_json`

const clipOrder = ` ORDER BY CASE segment WHEN 'hook' THEN 1 WHEN 'body' THEN 2 ELSE 3 END, position`

func scanClip(row interface{ Scan(...any) error }) (Clip, error) {
	var c Clip
	var loudness sql.NullFloat64
	var dupOf sql.NullInt64
	var segments string
	var editStart, editEnd sql.NullFloat64
	err := row.Scan(&c.ID, &c.ProjectID, &c.Segment, &c.Position, &c.OriginalName, &c.SizeBytes,
		&c.Status, &c.Error, &c.DurationSec, &c.SrcWidth, &c.SrcHeight, &c.SrcFPS, &c.HasAudio,
		&c.TrimStartSec, &c.TrimEndSec, &loudness, &dupOf, &c.DuplicateIgnored,
		&c.TranscriptStatus, &c.TranscriptLang, &segments, &c.TranscriptError, &c.TranscriptEdited,
		&c.SHA256, &c.NormVersion, &c.Attempts, &c.CreatedAt,
		&c.VisualVersion, &c.BlackStart, &c.FrozenEnd, &c.HasCard, &c.VisualError,
		&editStart, &editEnd, &c.EditGainDB, &c.SrcDuration, &c.MediaRevision, &c.VisionVersion, &c.VisionJSON)
	c.EditStart = nullFloatPtr(editStart)
	c.EditEnd = nullFloatPtr(editEnd)
	c.Label = c.Segment.Letter() + strconv.Itoa(c.Position)
	c.VisualChecked = c.VisualVersion > 0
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
// Pengecualian: bila m.KeepTranscript dan transkrip lama berstatus "done",
// semua kolom transkrip dipertahankan (linimasa klip tidak berubah).
// SQLite mengevaluasi semua ekspresi SET terhadap nilai baris lama, jadi
// setiap CASE melihat status transkrip sebelum diubah.
//
// src_duration selalu ditulis; kolom edit_* tidak pernah disentuh.
//
// Kolom visual juga selalu ditimpa dari m.Visual: file klip baru berarti
// hasil pemeriksaan lama tidak berlaku. m.Visual.Version 0 membuat klip
// diambil lagi oleh backfill (NextVisualBackfill).
func (s *Store) FinishClip(ctx context.Context, id int64, m ClipMedia) (found bool, err error) {
	var fingerprint any // nil → NULL, bukan blob kosong
	if len(m.Fingerprint) > 0 {
		fingerprint = m.Fingerprint
	}
	v := m.Visual
	if v.Version <= 0 {
		v = ClipVisual{} // belum diperiksa: semua kolom visual kembali kosong
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE clips SET status = 'ready', error = '', attempts = 0, duration_sec = ?, src_width = ?,
			src_height = ?, src_fps = ?, has_audio = ?, trim_start_sec = ?, trim_end_sec = ?,
			loudness_lufs = ?, fingerprint = ?, norm_version = ?,
			transcript_status = CASE WHEN ? AND transcript_status = 'done' THEN 'done'
				WHEN NOT ? THEN 'skipped' WHEN ? THEN 'queued' ELSE 'none' END,
			transcript_lang = CASE WHEN ? AND transcript_status = 'done' THEN transcript_lang ELSE '' END,
			transcript_segments = CASE WHEN ? AND transcript_status = 'done' THEN transcript_segments ELSE '[]' END,
			transcript_error = CASE WHEN ? AND transcript_status = 'done' THEN transcript_error ELSE '' END,
			transcript_edited = CASE WHEN ? AND transcript_status = 'done' THEN transcript_edited ELSE 0 END,
			src_duration = ?,
			media_revision = CASE WHEN ? THEN media_revision ELSE media_revision + 1 END,
			vision_version = CASE WHEN ? THEN vision_version ELSE '' END,
			vision_json = CASE WHEN ? THEN vision_json ELSE '' END,
			vision_sheet = CASE WHEN ? THEN vision_sheet END,
			visual_version = ?, black_start = ?, frozen_end = ?, has_card = ?, visual_error = ?
		WHERE id = ?`,
		m.DurationSec, m.SrcWidth, m.SrcHeight, m.SrcFPS, m.HasAudio, m.TrimStartSec, m.TrimEndSec,
		m.LoudnessLUFS, fingerprint, m.NormVersion,
		m.KeepTranscript, m.HasAudio, m.QueueTranscript, // transcript_status
		m.KeepTranscript, m.KeepTranscript, m.KeepTranscript, m.KeepTranscript, // lang, segments, error, edited
		m.SrcDuration,
		m.KeepVision, m.KeepVision, m.KeepVision, m.KeepVision,
		v.Version, v.BlackStart, v.FrozenEnd, v.HasCard, v.Error, id)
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
		`UPDATE clips SET status = 'failed', error = ?, norm_version = ?, has_card = 0 WHERE id = ?`, msg, normVersion, id); err != nil {
		return fmt.Errorf("menyimpan status klip: %w", err)
	}
	if err := failOutputsOfFailedClips(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// RequeueClip mengembalikan klip "processing" ke antrian tanpa menaikkan
// attempts dan tanpa mengubah error. Dipakai saat server dimatikan di tengah
// proses, dan saat file klip masih dipakai proses lain ketika akan diganti.
func (s *Store) RequeueClip(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE clips SET status = 'queued' WHERE id = ? AND status = 'processing'`, id)
	return err
}

// ---- pemeriksaan visual ----

// NextVisualBackfill mengembalikan klip siap dengan id terkecil yang
// pemeriksaan visualnya lebih lama dari version, selain klip di skip
// (pemanggil membatasinya maksimal 200 id). ok bernilai false bila tidak ada.
func (s *Store) NextVisualBackfill(ctx context.Context, version int, skip []int64) (c Clip, ok bool, err error) {
	args := make([]any, 0, len(skip)+1)
	args = append(args, version)
	for _, id := range skip {
		args = append(args, id)
	}
	c, err = scanClip(s.db.QueryRowContext(ctx, visualBackfillQuery(`SELECT `+clipCols, len(skip)), args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Clip{}, false, nil
	}
	if err != nil {
		return Clip{}, false, fmt.Errorf("mencari klip tanpa pemeriksaan visual: %w", err)
	}
	return c, true, nil
}

// visualBackfillQuery menyusun query NextVisualBackfill dengan nSkip
// placeholder id yang dilewati. Parameter pertama adalah versi visual.
//
// Tanpa INDEXED BY, SQLite memilih index clips_status supaya ORDER BY id
// tidak perlu diurutkan, sehingga setiap iterasi worker memindai semua klip
// siap walau semuanya sudah diperiksa. Index parsial clips_visual_backfill
// hanya memindai klip yang versinya lama (biasanya nol baris). INDEXED BY
// membuat query gagal, bukan diam-diam lambat, bila index tidak terpakai;
// "status = 'ready'" wajib ada supaya syarat index parsialnya terpenuhi.
func visualBackfillQuery(sel string, nSkip int) string {
	q := sel + ` FROM clips INDEXED BY clips_visual_backfill WHERE status = 'ready' AND visual_version < ?`
	if nSkip > 0 {
		q += ` AND id NOT IN (?` + strings.Repeat(`, ?`, nSkip-1) + `)`
	}
	return q + ` ORDER BY id LIMIT 1`
}

// SaveVisual menyimpan hasil pemeriksaan visual (backfill). saved bernilai
// false, tanpa error, bila klip sudah dihapus, tidak lagi berstatus siap
// (sedang dinormalisasi ulang), atau sudah diperiksa dengan versi v.Version
// atau lebih baru; hasil normalisasi ulang tidak tertimpa hasil lama.
func (s *Store) SaveVisual(ctx context.Context, id int64, v ClipVisual) (saved bool, err error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE clips SET visual_version = ?, black_start = ?, frozen_end = ?, has_card = ?, visual_error = ?
		WHERE id = ? AND status = 'ready' AND visual_version < ?`,
		v.Version, v.BlackStart, v.FrozenEnd, v.HasCard, v.Error, id, v.Version)
	if err != nil {
		return false, fmt.Errorf("menyimpan pemeriksaan visual: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- duplikat ----

func (s *Store) VisionSource(ctx context.Context, id, revision int64) ([]byte, error) {
	var fp []byte
	err := s.db.QueryRowContext(ctx, `SELECT fingerprint FROM clips
		WHERE id = ? AND media_revision = ? AND status = 'ready' AND dup_of IS NULL`, id, revision).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return fp, err
}

func (s *Store) SaveVision(ctx context.Context, id, revision int64, version, data string, sheet []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE clips SET vision_version = ?, vision_json = ?, vision_sheet = ?
		WHERE id = ? AND media_revision = ? AND status = 'ready'`, version, data, sheet, id, revision)
	return err
}

func (s *Store) VisionPair(ctx context.Context, from, to, revA, revB int64, version string) ([]byte, []byte, error) {
	var a, b []byte
	err := s.db.QueryRowContext(ctx, `SELECT a.vision_sheet, b.vision_sheet FROM clips a
		JOIN clips b ON a.project_id = b.project_id WHERE a.id = ? AND b.id = ?
		AND a.media_revision = ? AND b.media_revision = ? AND a.status = 'ready' AND b.status = 'ready'
		AND a.vision_version = ? AND b.vision_version = ?`, from, to, revA, revB, version, version).Scan(&a, &b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	return a, b, err
}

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

// ---- potongan manual ----

// usesClipSQL memilih output yang memakai klip ? (tiga parameter id yang sama).
const usesClipSQL = `(hook_clip_id = ? OR body_clip_id = ? OR cta_clip_id = ?)`

// SetClipEdit menyimpan potongan manual klip lalu mengantrikannya untuk
// dinormalisasi ulang dari file upload asli, dalam satu transaksi:
//
//  1. Klip tidak ada → ErrNotFound.
//  2. Klip tidak berstatus ready/failed, atau transkripnya sedang dikerjakan
//     → ErrClipBusy. Klip gagal diizinkan supaya potongan yang membuatnya
//     gagal bisa dikembalikan.
//  3. Basis klip berbeda dari basis → ErrClipChanged.
//  4. Kolom edit_* ditulis; klip kembali "queued" dengan attempts dan error
//     dikosongkan.
//  5. Output yang memakai klip dan sedang dirender tetap "rendering" tetapi
//     render_rev-nya naik, sehingga FinishOutput/FailOutput mengantrikannya
//     lagi.
//  6. Output selesai/gagal yang memakai klip diantrikan ulang (render_rev
//     naik) dengan queue_pos baru mulai dari nomor global berikutnya (sama
//     dengan NextQueuePos), urut queue_pos lalu id lama, supaya tidak
//     menyalip antrian yang sudah ada. Output yang sudah "queued" dibiarkan:
//     ClaimQueuedOutput menunggu sampai klipnya siap lagi.
func (s *Store) SetClipEdit(ctx context.Context, clipID int64, e ClipEdit, basis ClipBasis) (Clip, ClipEditOutcome, error) {
	var out ClipEditOutcome
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Clip{}, out, fmt.Errorf("menyimpan potongan klip: %w", err)
	}
	defer tx.Rollback()

	c, err := scanClip(tx.QueryRowContext(ctx, `SELECT `+clipCols+` FROM clips WHERE id = ?`, clipID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Clip{}, out, ErrNotFound
		}
		return Clip{}, out, fmt.Errorf("membaca klip: %w", err)
	}
	if (c.Status != ClipReady && c.Status != ClipFailed) || c.TranscriptStatus == TranscriptProcessing {
		return Clip{}, out, ErrClipBusy
	}
	if !c.Basis().equal(basis) {
		return Clip{}, out, ErrClipChanged
	}
	if basis.AnalysisKey != "" {
		key, err := c.AnalysisKey()
		if err != nil {
			return Clip{}, out, err
		}
		if key != basis.AnalysisKey {
			return Clip{}, out, ErrClipChanged
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE clips SET edit_start = ?, edit_end = ?, edit_gain_db = ?, status = 'queued', error = '', attempts = 0
		WHERE id = ?`, e.Start, e.End, e.GainDB, clipID); err != nil {
		return Clip{}, out, fmt.Errorf("menyimpan potongan klip: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE outputs SET render_rev = render_rev + 1, updated_at = `+nowSQL+`
		WHERE `+usesClipSQL+` AND status = 'rendering'`, clipID, clipID, clipID)
	if err != nil {
		return Clip{}, out, fmt.Errorf("menandai render ulang: %w", err)
	}
	n, _ := res.RowsAffected()
	out.Rendering = int(n)

	next, err := nextQueuePos(ctx, tx)
	if err != nil {
		return Clip{}, out, err
	}
	type target struct {
		id   int64
		keep bool
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, pick = 'keep' FROM outputs
		WHERE `+usesClipSQL+` AND status IN ('done', 'failed')
		ORDER BY queue_pos, id`, clipID, clipID, clipID)
	if err != nil {
		return Clip{}, out, fmt.Errorf("membaca output klip: %w", err)
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.keep); err != nil {
			rows.Close()
			return Clip{}, out, fmt.Errorf("membaca output klip: %w", err)
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Clip{}, out, fmt.Errorf("membaca output klip: %w", err)
	}
	for i, t := range targets {
		res, err := tx.ExecContext(ctx, `
			UPDATE outputs SET status = 'queued', render_rev = render_rev + 1, queue_pos = ?, error = '',
				attempts = 0, updated_at = `+nowSQL+`
			WHERE id = ? AND status IN ('done', 'failed')`, next+int64(i), t.id)
		if err != nil {
			return Clip{}, out, fmt.Errorf("mengantrikan ulang output: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			out.Requeued++
			if t.keep {
				out.Kept++
			}
		}
	}

	c, err = scanClip(tx.QueryRowContext(ctx, `SELECT `+clipCols+` FROM clips WHERE id = ?`, clipID))
	if err != nil {
		return Clip{}, out, fmt.Errorf("membaca klip: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Clip{}, out, fmt.Errorf("menyimpan potongan klip: %w", err)
	}
	return c, out, nil
}

// ClipOutputImpact menghitung dampak SetClipEdit pada output yang memakai
// klip tanpa menulis apa pun (dipakai kartu usulan). Klip tidak ada →
// ErrNotFound.
func (s *Store) ClipOutputImpact(ctx context.Context, clipID int64) (ClipEditOutcome, error) {
	var out ClipEditOutcome
	var exists bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM clips WHERE id = ?)`, clipID).Scan(&exists); err != nil {
		return out, fmt.Errorf("membaca klip: %w", err)
	}
	if !exists {
		return out, ErrNotFound
	}
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(status IN ('done', 'failed')), 0),
			COALESCE(SUM(status = 'rendering'), 0),
			COALESCE(SUM(status IN ('done', 'failed') AND pick = 'keep'), 0)
		FROM outputs WHERE `+usesClipSQL, clipID, clipID, clipID).Scan(&out.Requeued, &out.Rendering, &out.Kept)
	if err != nil {
		return ClipEditOutcome{}, fmt.Errorf("menghitung dampak potongan: %w", err)
	}
	return out, nil
}
