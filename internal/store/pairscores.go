package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PairKey menunjuk sambungan dari satu klip ke klip sesudahnya.
type PairKey struct{ From, To int64 }

// PairScore adalah hasil penilaian AI untuk satu sambungan klip.
// Tidak dikirim langsung ke browser, jadi tanpa tag json.
type PairScore struct {
	FromClipID int64
	ToClipID   int64
	InputKey   string // sha256 versi+jenis+teks yang dinilai; beda berarti harus dinilai ulang
	Issues     string // JSON masalah terverifikasi ("[]" bila mulus); "" bila gagal
	Error      string // alasan gagal; "" bila berhasil
}

// ListPairScores mengembalikan semua penilaian sambungan yang klip asalnya
// milik proyek. Baris yang pasangannya tidak lagi dipakai output ikut
// terbawa; pemanggil hanya membaca kunci yang dibutuhkan.
func (s *Store) ListPairScores(ctx context.Context, projectID int64) (map[PairKey]PairScore, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.from_clip_id, p.to_clip_id, p.input_key, COALESCE(p.issues, ''), p.error
		FROM pair_scores p JOIN clips c ON c.id = p.from_clip_id
		WHERE c.project_id = ?`, projectID)
	if err != nil {
		return nil, fmt.Errorf("membaca penilaian AI: %w", err)
	}
	defer rows.Close()

	scores := map[PairKey]PairScore{}
	for rows.Next() {
		var p PairScore
		if err := rows.Scan(&p.FromClipID, &p.ToClipID, &p.InputKey, &p.Issues, &p.Error); err != nil {
			return nil, fmt.Errorf("membaca penilaian AI: %w", err)
		}
		scores[PairKey{From: p.FromClipID, To: p.ToClipID}] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("membaca penilaian AI: %w", err)
	}
	return scores, nil
}

// FindPairScoreByKey mencari hasil penilaian yang berhasil dengan kunci yang
// sama, dari pasangan atau proyek mana pun, supaya teks yang sudah pernah
// dinilai tidak dikirim ke AI lagi. Baris gagal tidak pernah dipakai.
func (s *Store) FindPairScoreByKey(ctx context.Context, key string) (issues string, found bool, err error) {
	// "issues IS NOT NULL" wajib ada supaya index parsial pair_scores_key terpakai.
	err = s.db.QueryRowContext(ctx,
		`SELECT issues FROM pair_scores WHERE input_key = ? AND issues IS NOT NULL LIMIT 1`, key).Scan(&issues)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("mencari penilaian AI: %w", err)
	}
	return issues, true, nil
}

// SavePairScore menyimpan (atau menimpa) hasil penilaian satu sambungan.
// Tepat satu dari p.Issues dan p.Error harus terisi. saved bernilai false,
// tanpa error, bila salah satu klip sudah dihapus selama AI menilai.
func (s *Store) SavePairScore(ctx context.Context, p PairScore) (saved bool, err error) {
	if (p.Issues == "") == (p.Error == "") {
		return false, errors.New("pair score harus berisi issues atau error")
	}
	// INSERT ... SELECT ... WHERE EXISTS mencegah error foreign key bila klip
	// sudah dihapus. WHERE itu juga wajib secara sintaks supaya ON CONFLICT
	// tidak ambigu bagi parser SQLite.
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO pair_scores (from_clip_id, to_clip_id, input_key, issues, error, scored_at)
		SELECT ?, ?, ?, NULLIF(?, ''), ?, `+nowSQL+`
		WHERE EXISTS (SELECT 1 FROM clips WHERE id = ?)
			AND EXISTS (SELECT 1 FROM clips WHERE id = ?)
		ON CONFLICT (from_clip_id, to_clip_id) DO UPDATE SET
			input_key = excluded.input_key,
			issues    = excluded.issues,
			error     = excluded.error,
			scored_at = excluded.scored_at`,
		p.FromClipID, p.ToClipID, p.InputKey, p.Issues, p.Error, p.FromClipID, p.ToClipID)
	if err != nil {
		return false, fmt.Errorf("menyimpan penilaian AI: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClearFailedPairScores menghapus penilaian yang gagal supaya pasangannya
// dinilai lagi. projectID 0 berarti semua proyek (dipakai saat server start);
// selain itu hanya pasangan yang klip asalnya milik proyek tersebut (dipakai
// saat Render). Mengembalikan jumlah baris yang dihapus.
func (s *Store) ClearFailedPairScores(ctx context.Context, projectID int64) (int64, error) {
	var res sql.Result
	var err error
	if projectID == 0 {
		res, err = s.db.ExecContext(ctx, `DELETE FROM pair_scores WHERE issues IS NULL`)
	} else {
		res, err = s.db.ExecContext(ctx, `
			DELETE FROM pair_scores
			WHERE issues IS NULL AND from_clip_id IN (SELECT id FROM clips WHERE project_id = ?)`, projectID)
	}
	if err != nil {
		return 0, fmt.Errorf("menghapus penilaian AI yang gagal: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
