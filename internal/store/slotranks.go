package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// SlotRank adalah hasil urutan lanjutan (RankSlot) satu klip asal: AI
// mengurutkan semua klip di segmen berikutnya sebagai lanjutan klip ini.
// Tidak dikirim langsung ke browser, jadi tanpa tag json.
type SlotRank struct {
	FromClipID int64
	InputKey   string // sha256 versi urutan + teks asal + id dan teks kandidat; beda berarti harus diurutkan ulang
	Result     string // JSON []score.RankEntry yang sudah divalidasi; "" bila gagal
	Error      string // alasan gagal; "" bila berhasil
}

// ListSlotRanks mengembalikan semua hasil urutan yang klip asalnya milik
// proyek, dengan kunci id klip asal. Baris usang ikut terbawa; pemanggil
// membandingkan InputKey sendiri.
func (s *Store) ListSlotRanks(ctx context.Context, projectID int64) (map[int64]SlotRank, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.from_clip_id, r.input_key, COALESCE(r.result, ''), r.error
		FROM slot_ranks r JOIN clips c ON c.id = r.from_clip_id
		WHERE c.project_id = ?`, projectID)
	if err != nil {
		return nil, fmt.Errorf("membaca urutan lanjutan AI: %w", err)
	}
	defer rows.Close()

	ranks := map[int64]SlotRank{}
	for rows.Next() {
		var r SlotRank
		if err := rows.Scan(&r.FromClipID, &r.InputKey, &r.Result, &r.Error); err != nil {
			return nil, fmt.Errorf("membaca urutan lanjutan AI: %w", err)
		}
		ranks[r.FromClipID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("membaca urutan lanjutan AI: %w", err)
	}
	return ranks, nil
}

// SaveSlotRank menyimpan (atau menimpa) hasil urutan satu klip asal.
// Tepat satu dari r.Result dan r.Error harus terisi. saved bernilai false,
// tanpa error, bila klip asal sudah dihapus selama AI mengurutkan.
func (s *Store) SaveSlotRank(ctx context.Context, r SlotRank) (saved bool, err error) {
	if (r.Result == "") == (r.Error == "") {
		return false, errors.New("slot rank harus berisi result atau error")
	}
	// Sama dengan SavePairScore: WHERE EXISTS mencegah error foreign key bila
	// klip sudah dihapus dan membuat ON CONFLICT tidak ambigu bagi parser.
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO slot_ranks (from_clip_id, input_key, result, error, ranked_at)
		SELECT ?, ?, NULLIF(?, ''), ?, `+nowSQL+`
		WHERE EXISTS (SELECT 1 FROM clips WHERE id = ?)
		ON CONFLICT (from_clip_id) DO UPDATE SET
			input_key = excluded.input_key,
			result    = excluded.result,
			error     = excluded.error,
			ranked_at = excluded.ranked_at`,
		r.FromClipID, r.InputKey, r.Result, r.Error, r.FromClipID)
	if err != nil {
		return false, fmt.Errorf("menyimpan urutan lanjutan AI: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClearFailedSlotRanks menghapus hasil urutan yang gagal supaya slotnya
// diurutkan lagi. projectID 0 berarti semua proyek (dipakai saat server
// start); selain itu hanya slot yang klip asalnya milik proyek tersebut.
// Mengembalikan jumlah baris yang dihapus.
func (s *Store) ClearFailedSlotRanks(ctx context.Context, projectID int64) (int64, error) {
	var res sql.Result
	var err error
	if projectID == 0 {
		res, err = s.db.ExecContext(ctx, `DELETE FROM slot_ranks WHERE result IS NULL`)
	} else {
		res, err = s.db.ExecContext(ctx, `
			DELETE FROM slot_ranks
			WHERE result IS NULL AND from_clip_id IN (SELECT id FROM clips WHERE project_id = ?)`, projectID)
	}
	if err != nil {
		return 0, fmt.Errorf("menghapus urutan lanjutan AI yang gagal: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
