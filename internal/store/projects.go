package store

import (
	"context"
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
}

// NewProject adalah data untuk membuat proyek baru.
type NewProject struct {
	Name        string
	Width       int
	Height      int
	FPS         int
	TrimSilence bool
}

const projectCols = `id, name, width, height, fps, trim_silence, created_at`

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.Name, &p.Width, &p.Height, &p.FPS, &p.TrimSilence, &p.CreatedAt)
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
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectCols+` FROM projects ORDER BY id DESC`)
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
