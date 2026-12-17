package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var ErrNoWatermarkLogo = errors.New("Unggah logo watermark terlebih dulu.")

// Project adalah satu kumpulan klip Hook/Body/CTA dengan ukuran output yang sama.
type Project struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
	// TrimSilence memangkas jeda senyap di awal dan akhir setiap klip.
	TrimSilence bool   `json:"trim_silence"`
	CreatedAt   string `json:"created_at"`
	// ArrangedAt adalah waktu pengguna menekan "Susun kombinasi" (format sama
	// dengan CreatedAt), atau nil bila belum disusun. Lihat SetArranged.
	ArrangedAt       *string `json:"arranged_at"`
	DraftAIAt        *string `json:"draft_ai_at"`
	MatrixBrief      string  `json:"-"`
	BriefID          *int64  `json:"brief_id"`
	WatermarkKind    string  `json:"watermark_kind"`
	WatermarkText    string  `json:"watermark_text"`
	WatermarkPos     string  `json:"watermark_pos"`
	WatermarkOpacity int     `json:"watermark_opacity"`
	WatermarkLogoRev int64   `json:"watermark_logo_rev"`
	BrandName        string  `json:"brand_name"`
	BrandProduct     string  `json:"brand_product"`
	BrandHashtags    string  `json:"brand_hashtags"`
}

type WatermarkExport struct {
	Kind    string `json:"kind"`
	Text    string `json:"text,omitempty"`
	Pos     string `json:"pos"`
	Opacity int    `json:"opacity"`
	LogoRev int64  `json:"logo_rev,omitempty"`
}

type ProjectBranding struct {
	WatermarkKind    string
	WatermarkText    string
	WatermarkPos     string
	WatermarkOpacity int
	BrandName        string
	BrandProduct     string
	BrandHashtags    string
}

// NewProject adalah data untuk membuat proyek baru.
type NewProject struct {
	Name        string
	Width       int
	Height      int
	FPS         int
	TrimSilence bool
	BriefID     *int64
}

const projectCols = `id, name, width, height, fps, trim_silence, created_at, arranged_at, draft_ai_at, matrix_brief, brief_id,
	watermark_kind, watermark_text, watermark_pos, watermark_opacity, watermark_logo_rev, brand_name, brand_product, brand_hashtags`

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var arranged, draftAI sql.NullString
	var briefID sql.NullInt64
	err := row.Scan(
		&p.ID, &p.Name, &p.Width, &p.Height, &p.FPS, &p.TrimSilence, &p.CreatedAt,
		&arranged, &draftAI, &p.MatrixBrief, &briefID,
		&p.WatermarkKind, &p.WatermarkText, &p.WatermarkPos, &p.WatermarkOpacity,
		&p.WatermarkLogoRev, &p.BrandName, &p.BrandProduct, &p.BrandHashtags,
	)
	if arranged.Valid {
		v := arranged.String
		p.ArrangedAt = &v
	}
	if draftAI.Valid {
		v := draftAI.String
		p.DraftAIAt = &v
	}
	if briefID.Valid {
		v := briefID.Int64
		p.BriefID = &v
	}
	return p, err
}

func (p Project) ActiveWatermark() *WatermarkExport {
	pos := p.WatermarkPos
	switch pos {
	case "top-left", "top-right", "bottom-left", "bottom-right":
	default:
		pos = "top-right"
	}
	op := p.WatermarkOpacity
	if op == 0 {
		op = 75
	} else {
		op = min(100, max(15, op))
	}
	switch p.WatermarkKind {
	case "text":
		txt := strings.TrimSpace(p.WatermarkText)
		if txt == "" {
			return nil
		}
		return &WatermarkExport{Kind: "text", Text: txt, Pos: pos, Opacity: op}
	case "logo":
		if p.WatermarkLogoRev <= 0 {
			return nil
		}
		return &WatermarkExport{Kind: "logo", Pos: pos, Opacity: op, LogoRev: p.WatermarkLogoRev}
	}
	return nil
}

func (p Project) WatermarkKey() string {
	wm := p.ActiveWatermark()
	if wm == nil {
		return ""
	}
	raw, err := json.Marshal(wm)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:4])
}

func getProjectTx(ctx context.Context, q querier, id int64) (Project, error) {
	p, err := scanProject(q.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE id = ?`, id))
	if err != nil {
		return Project{}, notFoundIfNoRows(err)
	}
	return p, nil
}

// CreateProject menyimpan proyek baru.
func (s *Store) CreateProject(ctx context.Context, n NewProject) (Project, error) {
	row := s.db.QueryRowContext(ctx,
		`INSERT INTO projects (name, width, height, fps, trim_silence, brief_id) VALUES (?, ?, ?, ?, ?, ?) RETURNING `+projectCols,
		n.Name, n.Width, n.Height, n.FPS, n.TrimSilence, n.BriefID)
	p, err := scanProject(row)
	if err != nil {
		return Project{}, fmt.Errorf("membuat proyek: %w", err)
	}
	return p, nil
}

// ListProjects mengembalikan semua proyek, terbaru dulu.
func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	return s.queryProjects(ctx, `ORDER BY id DESC`)
}

// ListAIProjects mengembalikan proyek yang memenuhi syarat penilaian AI,
// terbaru dulu: proyek yang sudah disusun (SetArranged) atau yang sudah
// punya minimal satu output. Syarat kedua menjaga perilaku lama untuk
// proyek yang pernah dirender sebelum ada tombol "Susun kombinasi".
func (s *Store) ListAIProjects(ctx context.Context) ([]Project, error) {
	return s.queryProjects(ctx, `
		WHERE arranged_at IS NOT NULL
			OR EXISTS (SELECT 1 FROM outputs o WHERE o.project_id = projects.id AND o.draft_json = '')
		ORDER BY id DESC`)
}

func (s *Store) ListVisionProjects(ctx context.Context) ([]Project, error) {
	return s.queryProjects(ctx, `
		WHERE arranged_at IS NOT NULL
			OR draft_ai_at IS NOT NULL
			OR EXISTS (SELECT 1 FROM outputs o WHERE o.project_id = projects.id AND o.draft_json = '')
		ORDER BY id DESC`)
}

func (s *Store) queryProjects(ctx context.Context, where string, args ...any) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectCols+` FROM projects `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("membaca proyek: %w", err)
	}
	defer rows.Close()

	projects := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, fmt.Errorf("membaca proyek: %w", err)
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}

// GetProject mengembalikan satu proyek, atau ErrNotFound.
func (s *Store) GetProject(ctx context.Context, id int64) (Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE id = ?`, id))
	if err != nil {
		return Project{}, notFoundIfNoRows(err)
	}
	return p, nil
}

// ProjectDeleted melaporkan apakah id pernah dipakai proyek yang sekarang
// sudah dihapus: id tidak lebih besar dari id proyek terbesar yang pernah
// dibuat (AUTOINCREMENT tidak memakai ulang id) dan barisnya tidak ada.
// Folder proyek dengan id yang belum pernah dibuat database ini (misalnya
// database baru di folder data lama) tidak dianggap terhapus, supaya file
// pengguna tidak ikut dibersihkan.
func (s *Store) ProjectDeleted(ctx context.Context, id int64) (bool, error) {
	var deleted bool
	err := s.db.QueryRowContext(ctx, `
		SELECT ? <= COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'projects'), 0)
			AND NOT EXISTS (SELECT 1 FROM projects WHERE id = ?)`, id, id).Scan(&deleted)
	if err != nil {
		return false, fmt.Errorf("memeriksa proyek: %w", err)
	}
	return deleted, nil
}

// SetArranged menandai proyek sudah disusun dengan mengisi arranged_at bila
// masih kosong. Idempoten: pemanggilan berikutnya tidak mengubah waktunya.
// Mengembalikan ErrNotFound bila proyek tidak ada.
func (s *Store) SetArranged(ctx context.Context, projectID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE projects SET arranged_at = COALESCE(arranged_at, `+nowSQL+`) WHERE id = ?`, projectID)
	if err != nil {
		return fmt.Errorf("menandai proyek sudah disusun: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetDraftAI(ctx context.Context, projectID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE projects SET draft_ai_at = COALESCE(draft_ai_at, `+nowSQL+`) WHERE id = ?`, projectID)
	if err != nil {
		return fmt.Errorf("menandai proyek memakai Draf AI: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ClearDraftAI(ctx context.Context, projectID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE projects SET draft_ai_at = NULL WHERE id = ?`, projectID)
	if err != nil {
		return fmt.Errorf("menghapus status Draf AI proyek: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteProject menghapus proyek beserta klip dan output-nya (cascade).
// File di disk dihapus oleh pemanggil.
func (s *Store) DeleteProject(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("menghapus proyek: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetProjectBrief(ctx context.Context, projectID int64, briefID *int64) (Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx,
		`UPDATE projects SET brief_id = ? WHERE id = ? RETURNING `+projectCols,
		briefID, projectID))
	if err != nil {
		return Project{}, notFoundIfNoRows(err)
	}
	return p, nil
}

func (s *Store) UpdateProjectBranding(ctx context.Context, projectID int64, b ProjectBranding) (Project, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()
	cur, err := getProjectTx(ctx, tx, projectID)
	if err != nil {
		return Project{}, err
	}
	if b.WatermarkKind == "logo" && cur.WatermarkLogoRev <= 0 {
		return Project{}, ErrNoWatermarkLogo
	}
	p, err := scanProject(tx.QueryRowContext(ctx,
		`UPDATE projects SET
			watermark_kind = ?, watermark_text = ?, watermark_pos = ?, watermark_opacity = ?,
			brand_name = ?, brand_product = ?, brand_hashtags = ?
		WHERE id = ? RETURNING `+projectCols,
		b.WatermarkKind, b.WatermarkText, b.WatermarkPos, b.WatermarkOpacity,
		b.BrandName, b.BrandProduct, b.BrandHashtags, projectID))
	if err != nil {
		return Project{}, notFoundIfNoRows(err)
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	return p, nil
}

func (s *Store) BumpWatermarkLogo(ctx context.Context, projectID int64) (Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx,
		`UPDATE projects SET watermark_logo_rev = watermark_logo_rev + 1, watermark_kind = 'logo' WHERE id = ? RETURNING `+projectCols,
		projectID))
	if err != nil {
		return Project{}, notFoundIfNoRows(err)
	}
	return p, nil
}

func (s *Store) ClearWatermarkLogo(ctx context.Context, projectID int64) (Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx,
		`UPDATE projects SET watermark_logo_rev = 0,
			watermark_kind = CASE WHEN watermark_kind = 'logo' THEN 'none' ELSE watermark_kind END
		WHERE id = ? RETURNING `+projectCols,
		projectID))
	if err != nil {
		return Project{}, notFoundIfNoRows(err)
	}
	return p, nil
}
