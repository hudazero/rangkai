// Package store menyimpan data proyek, klip, dan output di SQLite.
//
// Status pada tabel clips dan outputs sekaligus berfungsi sebagai antrian:
// worker mengambil baris berstatus "queued" lalu mengubahnya ke status proses.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // driver SQLite tanpa CGO
)

// ErrNotFound dikembalikan bila baris yang dicari tidak ada.
var ErrNotFound = errors.New("data tidak ditemukan")

// Store membungkus koneksi database.
type Store struct {
	db *sql.DB
}

// Open membuka (atau membuat) database SQLite di path lalu menjalankan migrasi.
func Open(ctx context.Context, path string) (*Store, error) {
	// SQLite tidak membuat folder; folder data mungkin belum ada saat
	// server dijalankan pertama kali.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("membuat folder database: %w", err)
	}

	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "busy_timeout(10000)")
	// Transaksi langsung mengambil lock tulis supaya tidak terjadi
	// SQLITE_BUSY saat transaksi baca berubah menjadi transaksi tulis.
	q.Set("_txlock", "immediate")

	db, err := sql.Open("sqlite", path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("membuka database: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("menghubungi database: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close menutup database.
func (s *Store) Close() error {
	return s.db.Close()
}

// migrations dijalankan berurutan; indeks ke-i menaikkan user_version ke i+1.
// Jangan ubah migrasi lama: tambahkan migrasi baru di akhir.
var migrations = []string{
	`
-- AUTOINCREMENT supaya id yang sudah dihapus tidak dipakai lagi: tautan
-- lama seperti /api/outputs/{id}/file tidak boleh menunjuk ke video lain.
CREATE TABLE projects (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT    NOT NULL,
	width      INTEGER NOT NULL,
	height     INTEGER NOT NULL,
	fps        INTEGER NOT NULL,
	created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE clips (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id    INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	segment       TEXT    NOT NULL CHECK (segment IN ('hook', 'body', 'cta')),
	position      INTEGER NOT NULL,
	original_name TEXT    NOT NULL,
	size_bytes    INTEGER NOT NULL DEFAULT 0,
	status        TEXT    NOT NULL DEFAULT 'uploading',
	error         TEXT    NOT NULL DEFAULT '',
	duration_sec  REAL    NOT NULL DEFAULT 0,
	src_width     INTEGER NOT NULL DEFAULT 0,
	src_height    INTEGER NOT NULL DEFAULT 0,
	src_fps       REAL    NOT NULL DEFAULT 0,
	has_audio     INTEGER NOT NULL DEFAULT 0,
	created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	UNIQUE (project_id, segment, position)
);
CREATE INDEX clips_status ON clips(status);

CREATE TABLE outputs (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	hook_clip_id INTEGER REFERENCES clips(id) ON DELETE CASCADE,
	body_clip_id INTEGER REFERENCES clips(id) ON DELETE CASCADE,
	cta_clip_id  INTEGER REFERENCES clips(id) ON DELETE CASCADE,
	combo_key    TEXT    NOT NULL,
	label        TEXT    NOT NULL,
	status       TEXT    NOT NULL DEFAULT 'queued',
	error        TEXT    NOT NULL DEFAULT '',
	duration_sec REAL    NOT NULL DEFAULT 0,
	size_bytes   INTEGER NOT NULL DEFAULT 0,
	created_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	updated_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	UNIQUE (project_id, combo_key)
);
CREATE INDEX outputs_status ON outputs(status);
CREATE INDEX outputs_hook ON outputs(hook_clip_id);
CREATE INDEX outputs_body ON outputs(body_clip_id);
CREATE INDEX outputs_cta ON outputs(cta_clip_id);
`,
	`
-- Deteksi duplikat: sha256 untuk file yang sama persis, fingerprint untuk
-- rekaman yang sama tapi diekspor ulang (lihat package dedup).
ALTER TABLE clips ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE clips ADD COLUMN fingerprint BLOB;
ALTER TABLE clips ADD COLUMN dup_of INTEGER REFERENCES clips(id) ON DELETE SET NULL;
ALTER TABLE clips ADD COLUMN dup_ignored INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX clips_project_sha ON clips(project_id, sha256) WHERE sha256 <> '';

-- Versi pipeline normalisasi yang menghasilkan file klip. Klip dengan versi
-- lama diproses ulang saat server start.
ALTER TABLE clips ADD COLUMN norm_version INTEGER NOT NULL DEFAULT 0;

-- Berapa kali pekerjaan terhenti karena server mati di tengah proses.
ALTER TABLE clips ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outputs ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;

-- Hasil analisis audio: jeda senyap yang dipangkas dan kenyaringan asli.
ALTER TABLE clips ADD COLUMN trim_start_sec REAL NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN trim_end_sec REAL NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN loudness_lufs REAL;
ALTER TABLE projects ADD COLUMN trim_silence INTEGER NOT NULL DEFAULT 1;
`,
	`
-- Transkrip suara per klip untuk subtitle. Segmen disimpan sebagai JSON
-- [{"start":..,"end":..,"text":..}] dengan waktu relatif terhadap klip.
ALTER TABLE clips ADD COLUMN transcript_status TEXT NOT NULL DEFAULT 'none'
	CHECK (transcript_status IN ('none', 'queued', 'processing', 'done', 'failed', 'skipped'));
ALTER TABLE clips ADD COLUMN transcript_lang TEXT NOT NULL DEFAULT '';
ALTER TABLE clips ADD COLUMN transcript_segments TEXT NOT NULL DEFAULT '[]';
ALTER TABLE clips ADD COLUMN transcript_error TEXT NOT NULL DEFAULT '';
ALTER TABLE clips ADD COLUMN transcript_edited INTEGER NOT NULL DEFAULT 0;
CREATE INDEX clips_transcript_status ON clips(transcript_status);

-- subtitles: output dirender dengan subtitle dari transkrip.
-- render_rev naik setiap kali isi output harus berubah (opsi subtitle atau
-- transkrip diedit). Render yang selesai dengan rev lama diantrikan ulang.
ALTER TABLE outputs ADD COLUMN subtitles INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outputs ADD COLUMN render_rev INTEGER NOT NULL DEFAULT 0;
`,
	`
-- Penilaian AI per sambungan dua klip yang diputar berurutan. input_key
-- adalah sha256 versi penilaian, jenis, dan teks kedua klip; kunci yang
-- berbeda berarti pasangan harus dinilai ulang. issues berisi JSON masalah
-- yang sudah terverifikasi ("[]" bila mulus) dan NULL hanya bila gagal;
-- CHECK menjamin tepat satu dari issues dan error terisi.
CREATE TABLE pair_scores (
	from_clip_id INTEGER NOT NULL REFERENCES clips(id) ON DELETE CASCADE,
	to_clip_id   INTEGER NOT NULL REFERENCES clips(id) ON DELETE CASCADE,
	input_key    TEXT    NOT NULL,
	issues       TEXT,
	error        TEXT    NOT NULL DEFAULT '',
	scored_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
	PRIMARY KEY (from_clip_id, to_clip_id),
	CHECK ((issues IS NULL) = (error <> ''))
);
-- Supaya cascade saat klip dihapus tidak memindai seluruh tabel;
-- from_clip_id sudah tercakup prefix primary key.
CREATE INDEX pair_scores_to ON pair_scores(to_clip_id);
-- Cache lintas proyek. Query wajib memuat "issues IS NOT NULL" supaya
-- index parsial ini terpakai.
CREATE INDEX pair_scores_key ON pair_scores(input_key) WHERE issues IS NOT NULL;

-- Pilihan pengguna per video. Mengubahnya tidak menyentuh updated_at karena
-- updated_at dipakai UI sebagai versi cache file video.
ALTER TABLE outputs ADD COLUMN pick TEXT NOT NULL DEFAULT 'none'
	CHECK (pick IN ('none', 'keep', 'drop'));
`,
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("membaca versi skema: %w", err)
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("migrasi %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migrasi %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migrasi %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migrasi %d: %w", i+1, err)
		}
	}
	return nil
}

// MaxAttempts adalah batas berapa kali satu pekerjaan boleh terhenti karena
// server mati di tengah proses. File yang membuat ffmpeg kehabisan memori
// bisa mematikan server berulang kali; setelah batas ini pekerjaannya
// ditandai gagal supaya antrian lain tetap jalan.
const MaxAttempts = 3

// RecoverInterrupted mengembalikan pekerjaan yang terhenti (misalnya karena
// server mati di tengah proses) ke antrian, dan mengembalikan klip yang
// uploadnya terputus supaya file-nya bisa dibersihkan.
//
// Setiap pemulihan menambah hitungan attempts. Pekerjaan yang sudah terhenti
// MaxAttempts kali ditandai gagal. Shutdown yang rapi (Ctrl+C) tidak dihitung
// karena worker sendiri yang mengembalikan pekerjaannya ke antrian.
func (s *Store) RecoverInterrupted(ctx context.Context) ([]Clip, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("memulihkan antrian: %w", err)
	}
	defer tx.Rollback()

	// Di UPDATE SQLite, kolom di sisi kanan selalu bernilai lama.
	if _, err := tx.ExecContext(ctx, `
		UPDATE clips SET
			attempts = attempts + 1,
			status = CASE WHEN attempts + 1 >= ? THEN 'failed' ELSE 'queued' END,
			error = CASE WHEN attempts + 1 >= ? THEN ? ELSE error END
		WHERE status = 'processing'`,
		MaxAttempts, MaxAttempts, msgClipCrashed); err != nil {
		return nil, fmt.Errorf("memulihkan klip: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE outputs SET
			attempts = attempts + 1,
			status = CASE WHEN attempts + 1 >= ? THEN 'failed' ELSE 'queued' END,
			error = CASE WHEN attempts + 1 >= ? THEN ? ELSE error END,
			updated_at = `+nowSQL+`
		WHERE status = 'rendering'`,
		MaxAttempts, MaxAttempts, msgOutputCrashed); err != nil {
		return nil, fmt.Errorf("memulihkan output: %w", err)
	}
	if err := failOutputsOfFailedClips(ctx, tx); err != nil {
		return nil, err
	}

	broken, err := queryClips(ctx, tx, `WHERE status = 'uploading'`)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM clips WHERE status = 'uploading'`); err != nil {
		return nil, fmt.Errorf("menghapus upload yang terputus: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("memulihkan antrian: %w", err)
	}
	return broken, nil
}

var (
	msgClipCrashed = fmt.Sprintf("Pemrosesan klip terhenti %d kali karena server mati di tengah proses. "+
		"File ini mungkin terlalu berat; hapus lalu upload versi yang lebih kecil.", MaxAttempts)
	msgOutputCrashed = fmt.Sprintf("Render terhenti %d kali karena server mati di tengah proses.", MaxAttempts)
)

// RequeueStaleClips memproses ulang klip yang dibuat oleh pipeline normalisasi
// versi lama (lebih kecil dari version), beserta output yang memakainya.
// Dipanggil saat server start setelah pipeline diperbarui.
func (s *Store) RequeueStaleClips(ctx context.Context, version int) (clips, outputs int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("mengantrikan ulang klip lama: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE clips SET status = 'queued', error = '', attempts = 0
		WHERE status IN ('ready', 'failed') AND norm_version < ?`, version)
	if err != nil {
		return 0, 0, fmt.Errorf("mengantrikan ulang klip lama: %w", err)
	}
	clips, _ = res.RowsAffected()

	// Output dirender ulang setelah klipnya siap (ClaimQueuedOutput menunggu).
	res, err = tx.ExecContext(ctx, `
		UPDATE outputs SET status = 'queued', error = '', attempts = 0, updated_at = `+nowSQL+`
		WHERE status IN ('done', 'failed') AND EXISTS (
			SELECT 1 FROM clips c
			WHERE c.id IN (outputs.hook_clip_id, outputs.body_clip_id, outputs.cta_clip_id)
				AND c.status = 'queued')`)
	if err != nil {
		return 0, 0, fmt.Errorf("mengantrikan ulang output: %w", err)
	}
	outputs, _ = res.RowsAffected()
	return clips, outputs, tx.Commit()
}

// failOutputsOfFailedClips menggagalkan output dalam antrian yang memakai
// klip gagal. Tanpa ini output tersebut menunggu selamanya, karena
// ClaimQueuedOutput hanya mengambil output yang semua kliknya siap.
func failOutputsOfFailedClips(ctx context.Context, q querier) error {
	const usesClip = `c.id IN (outputs.hook_clip_id, outputs.body_clip_id, outputs.cta_clip_id) AND c.status = 'failed'`
	_, err := q.ExecContext(ctx, `
		UPDATE outputs SET status = 'failed', updated_at = `+nowSQL+`,
			error = (SELECT 'Klip ' || `+labelSQL+` || ' gagal diproses.'
				FROM clips c WHERE `+usesClip+` ORDER BY c.id LIMIT 1)
		WHERE status = 'queued' AND EXISTS (SELECT 1 FROM clips c WHERE `+usesClip+`)`)
	if err != nil {
		return fmt.Errorf("menggagalkan output: %w", err)
	}
	return nil
}

// labelSQL menyusun label klip (H1, B2, ...) dari alias c, sama dengan Clip.Label.
const labelSQL = `(CASE c.segment WHEN 'hook' THEN 'H' WHEN 'body' THEN 'B' ELSE 'C' END || c.position)`

// querier dipenuhi oleh *sql.DB dan *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const nowSQL = `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`

func notFoundIfNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
