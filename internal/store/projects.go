package store

import (
	"context"
	"database/sql"
	"fmt"
)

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
	ArrangedAt *string `json:"arranged_at"`
	DraftAIAt  *string `json:"draft_ai_at"`
}

// NewProject adalah data untuk membuat proyek baru.
type NewProject struct {
	Name        string
	Width       int
	Height      int
	FPS         int
	TrimSilence bool
}

const projectCols = `id, name, width, height, fps, trim_silence, created_at, arranged_at, draft_ai_at`

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var arranged, draftAI sql.NullString
	err := row.Scan(&p.ID, &p.Name, &p.Width, &p.Height, &p.FPS, &p.TrimSilence, &p.CreatedAt, &arranged, &draftAI)
	if arranged.Valid {
		v := arranged.String
		p.ArrangedAt = &v
	}
	if draftAI.Valid {
		v := draftAI.String
		p.DraftAIAt = &v
	}
	return p, err
}

// CreateProject menyimpan proyek baru.
func (s *Store) CreateProject(ctx context.Context, n NewProject) (Project, error) {
	row := s.db.QueryRowContext(ctx,
		`INSERT INTO projects (name, width, height, fps, trim_silence) VALUES (?, ?, ?, ?, ?) RETURNING `+projectCols,
		n.Name, n.Width, n.Height, n.FPS, n.TrimSilence)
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
