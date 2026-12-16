package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

type ScriptTake struct {
	Label       string `json:"label"`
	Script      string `json:"script"`
	Visual      string `json:"visual,omitempty"`
	DurationSec int    `json:"duration_sec,omitempty"`
}

type ScriptTakes struct {
	Hooks  []ScriptTake `json:"hooks"`
	Bodies []ScriptTake `json:"bodies"`
	CTAs   []ScriptTake `json:"ctas"`
}

type ScriptBrief struct {
	ID        int64       `json:"id"`
	Title     string      `json:"title"`
	Product   string      `json:"product"`
	Audience  string      `json:"audience"`
	Tone      string      `json:"tone"`
	Notes     string      `json:"notes"`
	Takes     ScriptTakes `json:"takes"`
	CreatedAt string      `json:"created_at"`
	UpdatedAt string      `json:"updated_at"`
}

type ScriptBriefInput struct {
	Title    string
	Product  string
	Audience string
	Tone     string
	Notes    string
	Takes    ScriptTakes
}

func NormalizeScriptTakes(t ScriptTakes) ScriptTakes {
	return ScriptTakes{
		Hooks:  normalizeTakeList("H", t.Hooks),
		Bodies: normalizeTakeList("B", t.Bodies),
		CTAs:   normalizeTakeList("C", t.CTAs),
	}
}

func normalizeTakeList(prefix string, items []ScriptTake) []ScriptTake {
	out := []ScriptTake{}
	for _, item := range items {
		if len(out) >= 10 {
			break
		}
		script := strings.TrimSpace(item.Script)
		visual := strings.TrimSpace(item.Visual)
		if script == "" && visual == "" {
			continue
		}
		dur := item.DurationSec
		if dur <= 0 {
			if words := len(strings.Fields(script)); words > 0 {
				dur = max(4, min(15, (words+1)/2))
			} else {
				dur = 5
			}
		}
		dur = max(3, min(60, dur))
		out = append(out, ScriptTake{
			Label:       fmt.Sprintf("%s%d", prefix, len(out)+1),
			Script:      script,
			Visual:      visual,
			DurationSec: dur,
		})
	}
	return out
}

const briefCols = `id, title, product, audience, tone, notes, takes_json, created_at, updated_at`

func scanScriptBrief(row interface{ Scan(...any) error }) (ScriptBrief, error) {
	var b ScriptBrief
	var rawTakes string
	if err := row.Scan(&b.ID, &b.Title, &b.Product, &b.Audience, &b.Tone, &b.Notes, &rawTakes, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return ScriptBrief{}, err
	}
	var takes ScriptTakes
	if rawTakes != "" {
		_ = json.Unmarshal([]byte(rawTakes), &takes)
	}
	b.Takes = NormalizeScriptTakes(takes)
	return b, nil
}

func (s *Store) ListScriptBriefs(ctx context.Context) ([]ScriptBrief, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+briefCols+` FROM script_briefs ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("membaca daftar brief: %w", err)
	}
	defer rows.Close()

	list := []ScriptBrief{}
	for rows.Next() {
		b, err := scanScriptBrief(rows)
		if err != nil {
			return nil, fmt.Errorf("membaca daftar brief: %w", err)
		}
		list = append(list, b)
	}
	return list, rows.Err()
}

func (s *Store) GetScriptBrief(ctx context.Context, id int64) (ScriptBrief, error) {
	b, err := scanScriptBrief(s.db.QueryRowContext(ctx, `SELECT `+briefCols+` FROM script_briefs WHERE id = ?`, id))
	if err != nil {
		return ScriptBrief{}, notFoundIfNoRows(err)
	}
	return b, nil
}

func (s *Store) CreateScriptBrief(ctx context.Context, in ScriptBriefInput) (ScriptBrief, error) {
	takes := NormalizeScriptTakes(in.Takes)
	raw, err := json.Marshal(takes)
	if err != nil {
		return ScriptBrief{}, fmt.Errorf("menyiapkan data naskah: %w", err)
	}
	b, err := scanScriptBrief(s.db.QueryRowContext(ctx, `
		INSERT INTO script_briefs (title, product, audience, tone, notes, takes_json)
		VALUES (?, ?, ?, ?, ?, ?)
		RETURNING `+briefCols,
		in.Title, in.Product, in.Audience, in.Tone, in.Notes, string(raw)))
	if err != nil {
		return ScriptBrief{}, fmt.Errorf("menyimpan brief: %w", err)
	}
	return b, nil
}

func (s *Store) UpdateScriptBrief(ctx context.Context, id int64, in ScriptBriefInput) (ScriptBrief, error) {
	takes := NormalizeScriptTakes(in.Takes)
	raw, err := json.Marshal(takes)
	if err != nil {
		return ScriptBrief{}, fmt.Errorf("menyiapkan data naskah: %w", err)
	}
	b, err := scanScriptBrief(s.db.QueryRowContext(ctx, `
		UPDATE script_briefs
		SET title = ?, product = ?, audience = ?, tone = ?, notes = ?, takes_json = ?, updated_at = `+nowSQL+`
		WHERE id = ?
		RETURNING `+briefCols,
		in.Title, in.Product, in.Audience, in.Tone, in.Notes, string(raw), id))
	if err != nil {
		return ScriptBrief{}, notFoundIfNoRows(err)
	}
	return b, nil
}

func (s *Store) DeleteScriptBrief(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM script_briefs WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("menghapus brief: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

var _ = sql.ErrNoRows
