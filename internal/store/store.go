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
	`
-- Urutan lanjutan per klip asal (RankSlot): AI mengurutkan semua klip di
-- segmen berikutnya sebagai lanjutan klip ini. input_key adalah sha256 versi
-- urutan, teks klip asal, serta id dan teks setiap kandidat; kunci yang
-- berbeda berarti slot harus diurutkan ulang. result berisi JSON urutan yang
-- sudah divalidasi dan NULL hanya bila gagal; CHECK menjamin tepat satu dari
-- result dan error terisi.
CREATE TABLE slot_ranks (
	from_clip_id INTEGER PRIMARY KEY REFERENCES clips(id) ON DELETE CASCADE,
	input_key    TEXT    NOT NULL,
	result       TEXT,
	error        TEXT    NOT NULL DEFAULT '',
	ranked_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
	CHECK ((result IS NULL) = (error <> ''))
);

-- Pemeriksaan visual klip hasil normalisasi. visual_version 0 berarti belum
-- diperiksa (klip lama sebelum fitur ini); worker mengisinya lewat backfill.
-- black_start: 1 detik pertama gelap. frozen_end: gambar diam di akhir klip.
-- has_card: file kartu 2x2 ada di disk. Semua hanya informasi, tidak
-- memengaruhi penilaian AI.
ALTER TABLE clips ADD COLUMN visual_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN black_start    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN frozen_end     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN has_card       INTEGER NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN visual_error   TEXT    NOT NULL DEFAULT '';
-- Backfill mencari klip siap dengan versi visual lama. Query wajib memuat
-- "status = 'ready'" supaya index parsial ini terpakai.
CREATE INDEX clips_visual_backfill ON clips(visual_version) WHERE status = 'ready';
`,
	`
-- Waktu pengguna menekan "Susun kombinasi". NULL berarti belum disusun: AI
-- belum menilai apa pun untuk proyek ini kecuali proyek sudah punya output
-- (perilaku lama untuk proyek yang pernah dirender). Format sama dengan
-- created_at.
ALTER TABLE projects ADD COLUMN arranged_at TEXT;

-- Urutan render dalam satu proyek. Output yang diantrikan oleh satu
-- permintaan render diberi nomor berurutan mengikuti urutan saran, mulai
-- dari nomor terbesar yang sudah ada + 1, sehingga worker merender satu per
-- satu sesuai urutan itu. Klaim memakai ORDER BY queue_pos, id.
ALTER TABLE outputs ADD COLUMN queue_pos INTEGER NOT NULL DEFAULT 0;
`,
	`
-- Asisten AI per proyek. Satu percakapan aktif per proyek (archived_at
-- NULL); "Mulai percakapan baru" mengisi archived_at lalu membuat yang baru.
CREATE TABLE agent_conversations (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	archived_at TEXT
);
CREATE UNIQUE INDEX agent_conversations_active
	ON agent_conversations (project_id) WHERE archived_at IS NULL;

-- Satu giliran = satu pesan pengguna beserta semua langkah agen. Index unik
-- parsial menjamin hanya satu giliran aktif (berjalan/menunggu) per proyek.
CREATE TABLE agent_runs (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation_id INTEGER NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
	project_id      INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	status          TEXT NOT NULL DEFAULT 'berjalan'
		CHECK (status IN ('berjalan', 'menunggu', 'selesai', 'gagal', 'dibatalkan')),
	error           TEXT NOT NULL DEFAULT '',
	steps           INTEGER NOT NULL DEFAULT 0,
	rounds          INTEGER NOT NULL DEFAULT 0,
	images          INTEGER NOT NULL DEFAULT 0,
	active_ms       INTEGER NOT NULL DEFAULT 0,
	started_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	finished_at     TEXT
);
CREATE UNIQUE INDEX agent_runs_active
	ON agent_runs (project_id) WHERE status IN ('berjalan', 'menunggu');
CREATE INDEX agent_runs_conversation ON agent_runs (conversation_id, id);

CREATE TABLE agent_messages (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation_id INTEGER NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
	run_id          INTEGER REFERENCES agent_runs(id) ON DELETE CASCADE,
	role            TEXT NOT NULL CHECK (role IN ('user', 'assistant', 'tool')),
	content         TEXT NOT NULL DEFAULT '',
	tool_calls      TEXT NOT NULL DEFAULT '[]',
	tool_call_id    TEXT NOT NULL DEFAULT '',
	tool_name       TEXT NOT NULL DEFAULT '',
	label           TEXT NOT NULL DEFAULT '',
	summary         TEXT NOT NULL DEFAULT '',
	ok              INTEGER NOT NULL DEFAULT 1,
	duration_ms     INTEGER NOT NULL DEFAULT 0,
	final           INTEGER NOT NULL DEFAULT 0,
	created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX agent_messages_conversation ON agent_messages (conversation_id, id);
CREATE INDEX agent_messages_run ON agent_messages (run_id, id);

-- Usulan aksi agen. args adalah JSON kanonik hasil Prepare (id sudah
-- diresolusi, nilai absolut, dan basis). idem_key mencegah aksi ganda.
CREATE TABLE agent_effects (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id       INTEGER NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
	project_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	tool_call_id TEXT NOT NULL,
	tool         TEXT NOT NULL,
	args         TEXT NOT NULL,
	title        TEXT NOT NULL,
	detail       TEXT NOT NULL DEFAULT '',
	warnings     TEXT NOT NULL DEFAULT '[]',
	status       TEXT NOT NULL DEFAULT 'diusulkan'
		CHECK (status IN ('diusulkan', 'disetujui', 'dijalankan', 'selesai', 'gagal',
		                  'ditolak', 'dibatalkan', 'tidak_pasti')),
	result       TEXT NOT NULL DEFAULT '',
	idem_key     TEXT NOT NULL UNIQUE,
	created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	decided_at   TEXT,
	finished_at  TEXT
);
CREATE INDEX agent_effects_run ON agent_effects (run_id, id);
CREATE INDEX agent_effects_denied ON agent_effects (project_id, tool, status);

-- Log event panel asisten dengan nomor urut per proyek (SSE id). run_id
-- sengaja tanpa FK: event boleh lebih awet daripada gilirannya.
CREATE TABLE agent_events (
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	seq        INTEGER NOT NULL,
	run_id     INTEGER,
	type       TEXT NOT NULL,
	payload    TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	PRIMARY KEY (project_id, seq)
) WITHOUT ROWID;

-- Potongan manual non-destruktif: edit_start/edit_end adalah detik di file
-- asli (NULL = otomatis), edit_gain_db penguatan tambahan di atas
-- normalisasi kenyaringan. src_duration adalah durasi file asli; 0 untuk
-- klip yang belum dinormalisasi ulang sejak migrasi ini.
ALTER TABLE clips ADD COLUMN edit_start REAL;
ALTER TABLE clips ADD COLUMN edit_end REAL;
ALTER TABLE clips ADD COLUMN edit_gain_db REAL NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN src_duration REAL NOT NULL DEFAULT 0;
`,
	`
ALTER TABLE clips ADD COLUMN media_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE clips ADD COLUMN vision_version TEXT NOT NULL DEFAULT '';
ALTER TABLE clips ADD COLUMN vision_json TEXT NOT NULL DEFAULT '';
ALTER TABLE clips ADD COLUMN vision_sheet BLOB;
`,
	`
CREATE TABLE drafts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	revision INTEGER NOT NULL DEFAULT 1,
	segments TEXT NOT NULL
);
CREATE INDEX drafts_project ON drafts(project_id, id);
ALTER TABLE outputs ADD COLUMN draft_json TEXT NOT NULL DEFAULT '';
`,
	`
ALTER TABLE projects ADD COLUMN draft_ai_at TEXT;
ALTER TABLE projects ADD COLUMN draft_rank_last TEXT NOT NULL DEFAULT '';
CREATE TABLE draft_ranks (
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	input_key TEXT NOT NULL,
	result TEXT NOT NULL,
	saved_at TEXT NOT NULL,
	PRIMARY KEY (project_id, input_key)
);
`,
	`
ALTER TABLE projects ADD COLUMN matrix_brief TEXT NOT NULL DEFAULT '';
ALTER TABLE drafts ADD COLUMN combo_key TEXT NOT NULL DEFAULT '';
ALTER TABLE drafts ADD COLUMN score INTEGER NOT NULL DEFAULT 0;
ALTER TABLE drafts ADD COLUMN recommended INTEGER NOT NULL DEFAULT 0;
ALTER TABLE drafts ADD COLUMN reason TEXT NOT NULL DEFAULT '';
`,
	`
CREATE TABLE script_briefs (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	title      TEXT    NOT NULL,
	product    TEXT    NOT NULL DEFAULT '',
	audience   TEXT    NOT NULL DEFAULT '',
	tone       TEXT    NOT NULL DEFAULT '',
	notes      TEXT    NOT NULL DEFAULT '',
	takes_json TEXT    NOT NULL DEFAULT '{"hooks":[],"bodies":[],"ctas":[]}',
	created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
ALTER TABLE projects ADD COLUMN brief_id INTEGER REFERENCES script_briefs(id) ON DELETE SET NULL;
`,
	`
ALTER TABLE projects ADD COLUMN watermark_kind TEXT NOT NULL DEFAULT 'none'
	CHECK (watermark_kind IN ('none', 'text', 'logo'));
ALTER TABLE projects ADD COLUMN watermark_text TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN watermark_pos TEXT NOT NULL DEFAULT 'top-right'
	CHECK (watermark_pos IN ('top-left', 'top-right', 'bottom-left', 'bottom-right'));
ALTER TABLE projects ADD COLUMN watermark_opacity INTEGER NOT NULL DEFAULT 75
	CHECK (watermark_opacity BETWEEN 15 AND 100);
ALTER TABLE projects ADD COLUMN watermark_logo_rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE projects ADD COLUMN brand_name TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN brand_product TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN brand_hashtags TEXT NOT NULL DEFAULT '';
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
