package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Status giliran asisten.
const (
	RunBerjalan   = "berjalan"
	RunMenunggu   = "menunggu" // ada usulan yang belum dijawab; tidak ada goroutine
	RunSelesai    = "selesai"
	RunGagal      = "gagal"
	RunDibatalkan = "dibatalkan"
)

// Status usulan aksi.
const (
	EffectDiusulkan  = "diusulkan"
	EffectDisetujui  = "disetujui"
	EffectDijalankan = "dijalankan"
	EffectSelesai    = "selesai"
	EffectGagal      = "gagal"
	EffectDitolak    = "ditolak"
	EffectDibatalkan = "dibatalkan"
	EffectTidakPasti = "tidak_pasti"
)

var (
	// ErrRunActive: masih ada giliran berjalan di proyek ini.
	ErrRunActive = errors.New("asisten masih bekerja di proyek ini")
	// ErrEffectAnswered: usulan sudah dijawab (atau sudah ditutup).
	ErrEffectAnswered = errors.New("usulan sudah dijawab")
	// ErrPendingEffects: CreateRun tanpa replacePending saat ada giliran
	// yang menunggu jawaban usulan.
	ErrPendingEffects = errors.New("ada usulan menunggu jawaban")
)

// Teks yang ditulis store ke giliran dan usulan yang ditutup.
const (
	msgConversationReplaced = "Percakapan diganti."
	msgReplacedByMessage    = "Diganti pesan baru."
	msgCancelledByMessage   = "Dibatalkan karena pengguna mengirim pesan baru."
	msgDeniedByUser         = "Ditolak pengguna."
	msgRunInterrupted       = "Terputus karena server berhenti."
	msgEffectUncertain      = "Server berhenti saat aksi dijalankan. Periksa hasilnya di halaman proyek."
	msgEffectNotRun         = "Server berhenti sebelum aksi dijalankan."
	msgRunAlreadyOver       = "Giliran sudah berakhir."
)

// maxEffectResult adalah panjang maksimal hasil usulan (rune).
const maxEffectResult = 500

// Event yang disimpan per proyek; yang lebih tua dari keepEvents terakhir
// dipangkas setiap pruneEvery event.
const (
	keepEvents = 2000
	pruneEvery = 200
)

// AgentConversation adalah percakapan asisten satu proyek.
type AgentConversation struct {
	ID         int64   `json:"id"`
	ProjectID  int64   `json:"project_id"`
	CreatedAt  string  `json:"created_at"`
	ArchivedAt *string `json:"archived_at"`
}

// AgentRun adalah satu giliran: satu pesan pengguna beserta langkah agen.
type AgentRun struct {
	ID             int64   `json:"id"`
	ConversationID int64   `json:"conversation_id"`
	ProjectID      int64   `json:"project_id"`
	Status         string  `json:"status"`
	Error          string  `json:"error"`
	Steps          int     `json:"steps"`
	Rounds         int     `json:"rounds"`
	Images         int     `json:"images"`
	ActiveMS       int64   `json:"active_ms"`
	StartedAt      string  `json:"started_at"`
	FinishedAt     *string `json:"finished_at"`
}

// AgentToolCall adalah satu panggilan alat yang diminta model, disimpan
// sebagai JSON di agent_messages.tool_calls.
type AgentToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"` // selalu objek JSON
}

// AgentMessage adalah satu pesan percakapan (user, assistant, atau tool).
type AgentMessage struct {
	ID             int64           `json:"id"`
	ConversationID int64           `json:"conversation_id"`
	RunID          *int64          `json:"run_id"`
	Role           string          `json:"role"` // user|assistant|tool
	Content        string          `json:"content"`
	ToolCalls      []AgentToolCall `json:"tool_calls"`
	ToolCallID     string          `json:"tool_call_id"`
	ToolName       string          `json:"tool_name"`
	Label          string          `json:"label"`
	Summary        string          `json:"summary"`
	OK             bool            `json:"ok"`
	DurationMS     int64           `json:"duration_ms"`
	Final          bool            `json:"final"` // jawaban akhir giliran
	CreatedAt      string          `json:"created_at"`
}

// AgentEffect adalah satu usulan aksi beserta status dan hasilnya.
type AgentEffect struct {
	ID         int64           `json:"id"`
	RunID      int64           `json:"run_id"`
	ProjectID  int64           `json:"project_id"`
	ToolCallID string          `json:"tool_call_id"`
	Tool       string          `json:"tool"`
	Args       json.RawMessage `json:"-"` // kanonik; tidak dikirim ke browser
	Title      string          `json:"title"`
	Detail     string          `json:"detail"`
	Warnings   []string        `json:"warnings"`
	Status     string          `json:"status"`
	Result     string          `json:"result"`
	IdemKey    string          `json:"-"`
	CreatedAt  string          `json:"created_at"`
	DecidedAt  *string         `json:"decided_at"`
	FinishedAt *string         `json:"finished_at"`
}

// AgentEvent adalah satu event panel asisten dengan nomor urut per proyek.
type AgentEvent struct {
	ProjectID int64           `json:"-"`
	Seq       int64           `json:"seq"`
	RunID     *int64          `json:"run_id"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt string          `json:"created_at"`
}

// RunStart adalah hasil CreateRun.
type RunStart struct {
	Run     AgentRun
	Message AgentMessage // pesan pengguna
	// Closed adalah giliran "menunggu" yang ditutup karena pesan baru
	// (hanya dengan replacePending).
	Closed *AgentRun
	// Cancelled adalah usulan yang dibatalkan (bukan ditolak) karena pesan baru.
	Cancelled []AgentEffect
}

// Recovered adalah hasil RecoverAgent: baris yang berubah, sesudah diubah.
type Recovered struct {
	// Runs: giliran yang ditutup gagal (berjalan, atau menunggu tanpa
	// usulan terbuka).
	Runs []AgentRun
	// Effects: usulan yang ditutup, tidak_pasti (sedang dijalankan saat
	// server berhenti) atau dibatalkan.
	Effects []AgentEffect
}

// AgentStateData adalah isi panel asisten satu proyek yang dibaca dalam satu
// transaksi baca (lihat ReadAgentState).
type AgentStateData struct {
	Conversation AgentConversation
	// Runs adalah giliran terakhir percakapan, urut naik id.
	Runs []AgentRun
	// MoreRuns bernilai true bila ada giliran yang lebih tua dari Runs.
	MoreRuns bool
	// Messages adalah pesan terakhir percakapan, urut naik id.
	Messages []AgentMessage
	// Effects adalah usulan milik Runs, urut id.
	Effects []AgentEffect
	// Active adalah giliran berjalan/menunggu proyek, atau nil.
	Active *AgentRun
	// FirstSeq dan LastSeq adalah batas event proyek (0 bila kosong). Semua
	// event dengan seq ≤ LastSeq sudah tercermin di data ini.
	FirstSeq, LastSeq int64
}

// ---- scan ----

const runCols = `id, conversation_id, project_id, status, error, steps, rounds, images, active_ms,
	started_at, finished_at`

func scanRun(row interface{ Scan(...any) error }) (AgentRun, error) {
	var r AgentRun
	var finished sql.NullString
	err := row.Scan(&r.ID, &r.ConversationID, &r.ProjectID, &r.Status, &r.Error, &r.Steps, &r.Rounds,
		&r.Images, &r.ActiveMS, &r.StartedAt, &finished)
	r.FinishedAt = nullStrPtr(finished)
	return r, err
}

const convCols = `id, project_id, created_at, archived_at`

func scanConversation(row interface{ Scan(...any) error }) (AgentConversation, error) {
	var c AgentConversation
	var archived sql.NullString
	err := row.Scan(&c.ID, &c.ProjectID, &c.CreatedAt, &archived)
	c.ArchivedAt = nullStrPtr(archived)
	return c, err
}

const msgCols = `id, conversation_id, run_id, role, content, tool_calls, tool_call_id, tool_name, label,
	summary, ok, duration_ms, final, created_at`

func scanMessage(row interface{ Scan(...any) error }) (AgentMessage, error) {
	var m AgentMessage
	var runID sql.NullInt64
	var calls string
	err := row.Scan(&m.ID, &m.ConversationID, &runID, &m.Role, &m.Content, &calls, &m.ToolCallID,
		&m.ToolName, &m.Label, &m.Summary, &m.OK, &m.DurationMS, &m.Final, &m.CreatedAt)
	m.RunID = nullToPtr(runID)
	m.ToolCalls = []AgentToolCall{}
	if calls != "" {
		_ = json.Unmarshal([]byte(calls), &m.ToolCalls) // JSON rusak → anggap kosong
		if m.ToolCalls == nil {
			m.ToolCalls = []AgentToolCall{}
		}
	}
	return m, err
}

const effectCols = `id, run_id, project_id, tool_call_id, tool, args, title, detail, warnings, status,
	result, idem_key, created_at, decided_at, finished_at`

func scanEffect(row interface{ Scan(...any) error }) (AgentEffect, error) {
	var e AgentEffect
	var args, warnings string
	var decided, finished sql.NullString
	err := row.Scan(&e.ID, &e.RunID, &e.ProjectID, &e.ToolCallID, &e.Tool, &args, &e.Title, &e.Detail,
		&warnings, &e.Status, &e.Result, &e.IdemKey, &e.CreatedAt, &decided, &finished)
	e.Args = json.RawMessage(args)
	e.Warnings = []string{}
	if warnings != "" {
		_ = json.Unmarshal([]byte(warnings), &e.Warnings)
		if e.Warnings == nil {
			e.Warnings = []string{}
		}
	}
	e.DecidedAt = nullStrPtr(decided)
	e.FinishedAt = nullStrPtr(finished)
	return e, err
}

const eventCols = `project_id, seq, run_id, type, payload, created_at`

func scanEvent(row interface{ Scan(...any) error }) (AgentEvent, error) {
	var ev AgentEvent
	var runID sql.NullInt64
	var payload string
	err := row.Scan(&ev.ProjectID, &ev.Seq, &runID, &ev.Type, &payload, &ev.CreatedAt)
	ev.RunID = nullToPtr(runID)
	ev.Payload = json.RawMessage(payload)
	return ev, err
}

func nullStrPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	v := n.String
	return &v
}

// queryAll menjalankan query dan memindai setiap baris dengan scan.
func queryAll[T any](ctx context.Context, q querier, scan func(interface{ Scan(...any) error }) (T, error),
	what, query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("membaca %s: %w", what, err)
	}
	defer rows.Close()
	list := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("membaca %s: %w", what, err)
		}
		list = append(list, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("membaca %s: %w", what, err)
	}
	return list, nil
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// finalRunSQL adalah daftar status akhir giliran untuk klausa IN.
const finalRunSQL = `('selesai', 'gagal', 'dibatalkan')`

func isFinalRunStatus(s string) bool {
	return s == RunSelesai || s == RunGagal || s == RunDibatalkan
}

// ---- percakapan ----

// ActiveConversation mengembalikan percakapan aktif proyek, dan membuatnya
// bila belum ada. Proyek tidak ada → ErrNotFound.
func (s *Store) ActiveConversation(ctx context.Context, projectID int64) (AgentConversation, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentConversation{}, fmt.Errorf("membuka percakapan asisten: %w", err)
	}
	defer tx.Rollback()
	c, err := activeConversation(ctx, tx, projectID)
	if err != nil {
		return AgentConversation{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentConversation{}, fmt.Errorf("membuka percakapan asisten: %w", err)
	}
	return c, nil
}

func activeConversation(ctx context.Context, tx *sql.Tx, projectID int64) (AgentConversation, error) {
	if err := projectExists(ctx, tx, projectID); err != nil {
		return AgentConversation{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agent_conversations (project_id)
		SELECT ? WHERE NOT EXISTS (
			SELECT 1 FROM agent_conversations WHERE project_id = ? AND archived_at IS NULL)`,
		projectID, projectID); err != nil {
		return AgentConversation{}, fmt.Errorf("membuat percakapan asisten: %w", err)
	}
	c, err := scanConversation(tx.QueryRowContext(ctx, `
		SELECT `+convCols+` FROM agent_conversations WHERE project_id = ? AND archived_at IS NULL`, projectID))
	if err != nil {
		return AgentConversation{}, fmt.Errorf("membaca percakapan asisten: %w", err)
	}
	return c, nil
}

func projectExists(ctx context.Context, q querier, projectID int64) error {
	var ok bool
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)`, projectID).Scan(&ok); err != nil {
		return fmt.Errorf("membaca proyek: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// ArchiveConversation mengarsipkan percakapan aktif proyek lalu membuat
// percakapan baru dan mengembalikannya. Giliran berjalan → ErrRunActive.
// Giliran yang menunggu jawaban ditutup "dibatalkan" beserta usulannya.
func (s *Store) ArchiveConversation(ctx context.Context, projectID int64) (AgentConversation, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentConversation{}, fmt.Errorf("mengganti percakapan asisten: %w", err)
	}
	defer tx.Rollback()

	if err := projectExists(ctx, tx, projectID); err != nil {
		return AgentConversation{}, err
	}
	active, err := activeRun(ctx, tx, projectID)
	if err != nil {
		return AgentConversation{}, err
	}
	if active != nil {
		if active.Status == RunBerjalan {
			return AgentConversation{}, ErrRunActive
		}
		if _, err := closeRunEffects(ctx, tx, active.ID, EffectDibatalkan, msgConversationReplaced); err != nil {
			return AgentConversation{}, err
		}
		if _, err := setRunStatus(ctx, tx, active.ID, []string{RunMenunggu}, RunDibatalkan, msgConversationReplaced); err != nil {
			return AgentConversation{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_conversations SET archived_at = `+nowSQL+`
		WHERE project_id = ? AND archived_at IS NULL`, projectID); err != nil {
		return AgentConversation{}, fmt.Errorf("mengarsipkan percakapan asisten: %w", err)
	}
	c, err := activeConversation(ctx, tx, projectID)
	if err != nil {
		return AgentConversation{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentConversation{}, fmt.Errorf("mengganti percakapan asisten: %w", err)
	}
	return c, nil
}

// ---- giliran ----

// CreateRun memulai giliran baru dengan pesan pengguna text.
//
// Giliran berjalan di proyek → ErrRunActive. Giliran menunggu jawaban dan
// !replacePending → ErrPendingEffects tanpa mengubah apa pun. Dengan
// replacePending, usulan terbuka giliran itu ditutup "dibatalkan" (bukan
// "ditolak", jadi tidak dihitung DeniedInRun) dan gilirannya ditutup
// "dibatalkan"; keduanya dikembalikan di Closed/Cancelled.
//
// conversationID harus percakapan aktif proyek; selain itu → ErrNotFound.
func (s *Store) CreateRun(ctx context.Context, projectID, conversationID int64, text string, replacePending bool) (RunStart, error) {
	var out RunStart
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("memulai giliran asisten: %w", err)
	}
	defer tx.Rollback()

	var ok bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM agent_conversations WHERE id = ? AND project_id = ? AND archived_at IS NULL)`,
		conversationID, projectID).Scan(&ok); err != nil {
		return out, fmt.Errorf("membaca percakapan asisten: %w", err)
	}
	if !ok {
		return out, ErrNotFound
	}

	active, err := activeRun(ctx, tx, projectID)
	if err != nil {
		return out, err
	}
	if active != nil {
		if active.Status == RunBerjalan {
			return out, ErrRunActive
		}
		if !replacePending {
			return out, ErrPendingEffects
		}
		cancelled, err := closeRunEffects(ctx, tx, active.ID, EffectDibatalkan, msgCancelledByMessage)
		if err != nil {
			return out, err
		}
		changed, err := setRunStatus(ctx, tx, active.ID, []string{RunMenunggu}, RunDibatalkan, msgReplacedByMessage)
		if err != nil {
			return out, err
		}
		if changed {
			closed, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runCols+` FROM agent_runs WHERE id = ?`, active.ID))
			if err != nil {
				return out, fmt.Errorf("membaca giliran asisten: %w", err)
			}
			out.Closed = &closed
		}
		out.Cancelled = cancelled
	}

	run, err := scanRun(tx.QueryRowContext(ctx, `
		INSERT INTO agent_runs (conversation_id, project_id) VALUES (?, ?) RETURNING `+runCols,
		conversationID, projectID))
	if err != nil {
		if isUniqueViolation(err) {
			return RunStart{}, ErrRunActive
		}
		return RunStart{}, fmt.Errorf("memulai giliran asisten: %w", err)
	}
	runID := run.ID
	msg, err := appendMessage(ctx, tx, AgentMessage{
		ConversationID: conversationID, RunID: &runID, Role: "user", Content: text, OK: true,
	})
	if err != nil {
		return RunStart{}, err
	}
	if err := tx.Commit(); err != nil {
		if isUniqueViolation(err) {
			return RunStart{}, ErrRunActive
		}
		return RunStart{}, fmt.Errorf("memulai giliran asisten: %w", err)
	}
	out.Run = run
	out.Message = msg
	return out, nil
}

// GetRun mengembalikan satu giliran, atau ErrNotFound.
func (s *Store) GetRun(ctx context.Context, id int64) (AgentRun, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM agent_runs WHERE id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentRun{}, ErrNotFound
		}
		return AgentRun{}, fmt.Errorf("membaca giliran asisten: %w", err)
	}
	return r, nil
}

// ActiveRun mengembalikan giliran berjalan/menunggu proyek, atau nil.
func (s *Store) ActiveRun(ctx context.Context, projectID int64) (*AgentRun, error) {
	return activeRun(ctx, s.db, projectID)
}

func activeRun(ctx context.Context, q querier, projectID int64) (*AgentRun, error) {
	r, err := scanRun(q.QueryRowContext(ctx, `
		SELECT `+runCols+` FROM agent_runs
		WHERE project_id = ? AND status IN ('berjalan', 'menunggu')
		ORDER BY id DESC LIMIT 1`, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("membaca giliran asisten: %w", err)
	}
	return &r, nil
}

// ListRuns mengembalikan limit giliran terakhir percakapan, urut naik id.
func (s *Store) ListRuns(ctx context.Context, conversationID int64, limit int) ([]AgentRun, error) {
	return listRuns(ctx, s.db, conversationID, limit)
}

func listRuns(ctx context.Context, q querier, conversationID int64, limit int) ([]AgentRun, error) {
	return queryAll(ctx, q, scanRun, "giliran asisten", `
		SELECT * FROM (SELECT `+runCols+` FROM agent_runs WHERE conversation_id = ? ORDER BY id DESC LIMIT ?)
		ORDER BY id`, conversationID, limit)
}

// SetRunStatus mengubah status giliran ke to bila statusnya sekarang ada di
// from, dan melaporkan apakah berubah. Status akhir mengisi finished_at;
// kembali ke "berjalan" mengosongkannya. errText ditulis ke kolom error.
func (s *Store) SetRunStatus(ctx context.Context, runID int64, from []string, to, errText string) (bool, error) {
	return setRunStatus(ctx, s.db, runID, from, to, errText)
}

func setRunStatus(ctx context.Context, q querier, runID int64, from []string, to, errText string) (bool, error) {
	if len(from) == 0 {
		return false, nil
	}
	args := []any{to, errText, isFinalRunStatus(to), to == RunBerjalan, runID}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := q.ExecContext(ctx, `
		UPDATE agent_runs SET status = ?, error = ?,
			finished_at = CASE WHEN ? THEN `+nowSQL+` WHEN ? THEN NULL ELSE finished_at END
		WHERE id = ? AND status IN (?`+strings.Repeat(`, ?`, len(from)-1)+`)`, args...)
	if err != nil {
		if isUniqueViolation(err) {
			return false, ErrRunActive
		}
		return false, fmt.Errorf("menyimpan status giliran asisten: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AddRunUsage menambah penghitung pemakaian giliran.
func (s *Store) AddRunUsage(ctx context.Context, runID int64, steps, rounds, images int, activeMS int64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs SET steps = steps + ?, rounds = rounds + ?, images = images + ?, active_ms = active_ms + ?
		WHERE id = ?`, steps, rounds, images, activeMS, runID)
	if err != nil {
		return fmt.Errorf("menyimpan pemakaian giliran asisten: %w", err)
	}
	return nil
}

// ---- pesan ----

// ConversationMessages mengembalikan limit pesan terakhir percakapan, urut naik id.
func (s *Store) ConversationMessages(ctx context.Context, conversationID int64, limit int) ([]AgentMessage, error) {
	return conversationMessages(ctx, s.db, conversationID, limit)
}

func conversationMessages(ctx context.Context, q querier, conversationID int64, limit int) ([]AgentMessage, error) {
	return queryAll(ctx, q, scanMessage, "pesan asisten", `
		SELECT * FROM (SELECT `+msgCols+` FROM agent_messages WHERE conversation_id = ? ORDER BY id DESC LIMIT ?)
		ORDER BY id`, conversationID, limit)
}

// RunMessages mengembalikan semua pesan satu giliran, urut id.
func (s *Store) RunMessages(ctx context.Context, runID int64) ([]AgentMessage, error) {
	return queryAll(ctx, s.db, scanMessage, "pesan asisten",
		`SELECT `+msgCols+` FROM agent_messages WHERE run_id = ? ORDER BY id`, runID)
}

// AppendMessage menyimpan satu pesan dan mengembalikannya lengkap dengan id.
func (s *Store) AppendMessage(ctx context.Context, m AgentMessage) (AgentMessage, error) {
	return appendMessage(ctx, s.db, m)
}

func appendMessage(ctx context.Context, q querier, m AgentMessage) (AgentMessage, error) {
	calls := m.ToolCalls
	if calls == nil {
		calls = []AgentToolCall{}
	}
	norm := make([]AgentToolCall, len(calls))
	for i, c := range calls {
		if len(bytes.TrimSpace(c.Arguments)) == 0 {
			c.Arguments = json.RawMessage(`{}`)
		}
		norm[i] = c
	}
	raw, err := json.Marshal(norm)
	if err != nil {
		return AgentMessage{}, fmt.Errorf("menyimpan pesan asisten: %w", err)
	}
	out, err := scanMessage(q.QueryRowContext(ctx, `
		INSERT INTO agent_messages (conversation_id, run_id, role, content, tool_calls, tool_call_id, tool_name,
			label, summary, ok, duration_ms, final)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING `+msgCols,
		m.ConversationID, m.RunID, m.Role, m.Content, string(raw), m.ToolCallID, m.ToolName,
		m.Label, m.Summary, m.OK, m.DurationMS, m.Final))
	if err != nil {
		return AgentMessage{}, fmt.Errorf("menyimpan pesan asisten: %w", err)
	}
	return out, nil
}

// ---- usulan ----

// CreateEffect menyimpan usulan baru. Bila idem_key sudah ada, baris yang
// ada dikembalikan tanpa perubahan. Status kosong berarti "diusulkan".
func (s *Store) CreateEffect(ctx context.Context, e AgentEffect) (AgentEffect, error) {
	if e.Status == "" {
		e.Status = EffectDiusulkan
	}
	args := e.Args
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	warnings := e.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	warnRaw, err := json.Marshal(warnings)
	if err != nil {
		return AgentEffect{}, fmt.Errorf("menyimpan usulan asisten: %w", err)
	}
	out, err := scanEffect(s.db.QueryRowContext(ctx, `
		INSERT INTO agent_effects (run_id, project_id, tool_call_id, tool, args, title, detail, warnings, status,
			result, idem_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (idem_key) DO NOTHING
		RETURNING `+effectCols,
		e.RunID, e.ProjectID, e.ToolCallID, e.Tool, string(args), e.Title, e.Detail, string(warnRaw), e.Status,
		e.Result, e.IdemKey))
	if errors.Is(err, sql.ErrNoRows) {
		out, err = scanEffect(s.db.QueryRowContext(ctx,
			`SELECT `+effectCols+` FROM agent_effects WHERE idem_key = ?`, e.IdemKey))
	}
	if err != nil {
		return AgentEffect{}, fmt.Errorf("menyimpan usulan asisten: %w", err)
	}
	return out, nil
}

// GetEffect mengembalikan satu usulan, atau ErrNotFound.
func (s *Store) GetEffect(ctx context.Context, id int64) (AgentEffect, error) {
	e, err := scanEffect(s.db.QueryRowContext(ctx, `SELECT `+effectCols+` FROM agent_effects WHERE id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentEffect{}, ErrNotFound
		}
		return AgentEffect{}, fmt.Errorf("membaca usulan asisten: %w", err)
	}
	return e, nil
}

// RunEffects mengembalikan usulan satu giliran, urut id.
func (s *Store) RunEffects(ctx context.Context, runID int64) ([]AgentEffect, error) {
	return queryAll(ctx, s.db, scanEffect, "usulan asisten",
		`SELECT `+effectCols+` FROM agent_effects WHERE run_id = ? ORDER BY id`, runID)
}

// AnswerEffect menjawab usulan yang masih "diusulkan": disetujui atau
// ditolak (result "Ditolak pengguna."). Usulan yang sudah dijawab atau
// ditutup → ErrEffectAnswered; id tidak ada → ErrNotFound.
func (s *Store) AnswerEffect(ctx context.Context, id int64, approve bool) (AgentEffect, error) {
	to := EffectDitolak
	if approve {
		to = EffectDisetujui
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentEffect{}, fmt.Errorf("menyimpan jawaban usulan: %w", err)
	}
	defer tx.Rollback()
	e, err := scanEffect(tx.QueryRowContext(ctx, `
		UPDATE agent_effects SET status = ?, decided_at = `+nowSQL+`,
			result = CASE WHEN ? THEN result ELSE ? END
		WHERE id = ? AND status = 'diusulkan'
		RETURNING `+effectCols, to, approve, msgDeniedByUser, id))
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM agent_effects WHERE id = ?)`, id).Scan(&exists); err != nil {
			return AgentEffect{}, fmt.Errorf("membaca usulan asisten: %w", err)
		}
		if exists {
			return AgentEffect{}, ErrEffectAnswered
		}
		return AgentEffect{}, ErrNotFound
	}
	if err != nil {
		return AgentEffect{}, fmt.Errorf("menyimpan jawaban usulan: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return AgentEffect{}, fmt.Errorf("menyimpan jawaban usulan: %w", err)
	}
	return e, nil
}

// ClaimEffect mengklaim usulan "disetujui" untuk dijalankan ("dijalankan").
// false berarti usulan sudah diklaim, ditutup, atau tidak ada.
func (s *Store) ClaimEffect(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE agent_effects SET status = 'dijalankan' WHERE id = ? AND status = 'disetujui'`, id)
	if err != nil {
		return false, fmt.Errorf("mengklaim usulan asisten: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FinishEffect menutup usulan "dijalankan" menjadi selesai/gagal dengan
// result (dipotong ke 500 rune). Usulan yang sudah tidak "dijalankan"
// (mis. sudah dipulihkan RecoverAgent) tidak diubah dan tidak dianggap
// galat; id tidak ada → ErrNotFound.
func (s *Store) FinishEffect(ctx context.Context, id int64, ok bool, result string) error {
	to := EffectGagal
	if ok {
		to = EffectSelesai
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE agent_effects SET status = ?, result = ?, finished_at = `+nowSQL+`
		WHERE id = ? AND status = 'dijalankan'`, to, truncRunes(result, maxEffectResult), id)
	if err != nil {
		return fmt.Errorf("menyimpan hasil usulan asisten: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var exists bool
		if err := s.db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM agent_effects WHERE id = ?)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("membaca usulan asisten: %w", err)
		}
		if !exists {
			return ErrNotFound
		}
	}
	return nil
}

// CloseRunEffects menutup semua usulan "diusulkan" dan "disetujui" (belum
// dijalankan) milik giliran menjadi to ("ditolak" atau "dibatalkan") dengan
// result, lalu mengembalikan usulan yang berubah, urut id.
func (s *Store) CloseRunEffects(ctx context.Context, runID int64, to, result string) ([]AgentEffect, error) {
	return closeRunEffects(ctx, s.db, runID, to, result)
}

func closeRunEffects(ctx context.Context, q querier, runID int64, to, result string) ([]AgentEffect, error) {
	if to != EffectDitolak && to != EffectDibatalkan {
		return nil, fmt.Errorf("status penutup usulan %q tidak dikenal", to)
	}
	list, err := queryAll(ctx, q, scanEffect, "usulan asisten", `
		UPDATE agent_effects SET status = ?, result = ?, decided_at = COALESCE(decided_at, `+nowSQL+`),
			finished_at = `+nowSQL+`
		WHERE run_id = ? AND status IN ('diusulkan', 'disetujui')
		RETURNING `+effectCols, to, truncRunes(result, maxEffectResult), runID)
	if err != nil {
		return nil, err
	}
	sortEffects(list)
	return list, nil
}

func sortEffects(list []AgentEffect) {
	// RETURNING tidak menjamin urutan; daftar kecil, insertion sort cukup.
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].ID < list[j-1].ID; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// DeniedInRun melaporkan apakah giliran runID sudah punya usulan "ditolak"
// untuk tool dengan args yang sama. Args dibandingkan sebagai JSON kanonik
// tanpa field "basis" (urutan kunci dan spasi tidak berpengaruh), sehingga
// usulan yang sama dengan basis berbeda tetap dianggap sama.
func (s *Store) DeniedInRun(ctx context.Context, runID int64, tool string, args []byte) (bool, error) {
	want, err := canonicalArgs(args)
	if err != nil {
		return false, nil // args rusak tidak pernah sama dengan usulan tersimpan
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT args FROM agent_effects WHERE run_id = ? AND tool = ? AND status = 'ditolak'`, runID, tool)
	if err != nil {
		return false, fmt.Errorf("membaca usulan asisten: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, fmt.Errorf("membaca usulan asisten: %w", err)
		}
		got, err := canonicalArgs([]byte(raw))
		if err == nil && bytes.Equal(got, want) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// canonicalArgs mengembalikan JSON kanonik args (kunci objek terurut, tanpa
// spasi, angka dipertahankan apa adanya) tanpa field "basis" di tingkat atas.
func canonicalArgs(args []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if m, ok := v.(map[string]any); ok {
		delete(m, "basis")
	}
	return json.Marshal(v)
}

// ---- event ----

// AppendEvent menyimpan satu event dengan seq berikutnya untuk proyek itu
// (mulai dari 1, tanpa lubang). Setiap seq kelipatan 200, event yang lebih
// tua dari 2000 terakhir dihapus. payload kosong disimpan sebagai {}.
func (s *Store) AppendEvent(ctx context.Context, projectID int64, runID *int64, typ string, payload []byte) (AgentEvent, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		payload = []byte(`{}`)
	}
	if !json.Valid(payload) {
		return AgentEvent{}, fmt.Errorf("payload event asisten bukan JSON")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentEvent{}, fmt.Errorf("menyimpan event asisten: %w", err)
	}
	defer tx.Rollback()
	ev, err := scanEvent(tx.QueryRowContext(ctx, `
		INSERT INTO agent_events (project_id, seq, run_id, type, payload)
		SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ? FROM agent_events WHERE project_id = ?
		RETURNING `+eventCols, projectID, runID, typ, string(payload), projectID))
	if err != nil {
		return AgentEvent{}, fmt.Errorf("menyimpan event asisten: %w", err)
	}
	if ev.Seq%pruneEvery == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_events WHERE project_id = ? AND seq <= ?`,
			projectID, ev.Seq-keepEvents); err != nil {
			return AgentEvent{}, fmt.Errorf("memangkas event asisten: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return AgentEvent{}, fmt.Errorf("menyimpan event asisten: %w", err)
	}
	return ev, nil
}

// EventsAfter mengembalikan paling banyak limit event proyek dengan
// seq > after, urut seq.
func (s *Store) EventsAfter(ctx context.Context, projectID, after int64, limit int) ([]AgentEvent, error) {
	return queryAll(ctx, s.db, scanEvent, "event asisten", `
		SELECT `+eventCols+` FROM agent_events WHERE project_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
		projectID, after, limit)
}

// EventBounds mengembalikan seq terkecil dan terbesar event proyek (0, 0
// bila kosong).
func (s *Store) EventBounds(ctx context.Context, projectID int64) (first, last int64, err error) {
	return eventBounds(ctx, s.db, projectID)
}

func eventBounds(ctx context.Context, q querier, projectID int64) (first, last int64, err error) {
	err = q.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(seq), 0), COALESCE(MAX(seq), 0) FROM agent_events WHERE project_id = ?`,
		projectID).Scan(&first, &last)
	if err != nil {
		return 0, 0, fmt.Errorf("membaca batas event asisten: %w", err)
	}
	return first, last, nil
}

// ---- state ----

// ReadAgentState membaca isi panel asisten proyek: percakapan aktif (dibuat
// bila belum ada, sebelum transaksi baca), runs giliran terakhir, messages
// pesan terakhir, usulan giliran-giliran itu, giliran aktif, dan batas
// event. Semua dibaca dalam satu transaksi baca (snapshot WAL yang sama),
// sehingga LastSeq konsisten dengan isinya.
func (s *Store) ReadAgentState(ctx context.Context, projectID int64, runs, messages int) (AgentStateData, error) {
	var out AgentStateData
	conv, err := s.ActiveConversation(ctx, projectID)
	if err != nil {
		return out, err
	}
	out.Conversation = conv

	// ReadOnly membuat driver mengirim BEGIN biasa (deferred), bukan
	// BEGIN IMMEDIATE, sehingga pembacaan tidak menahan lock tulis.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, fmt.Errorf("membaca asisten: %w", err)
	}
	defer tx.Rollback()

	if out.FirstSeq, out.LastSeq, err = eventBounds(ctx, tx, projectID); err != nil {
		return out, err
	}
	if out.Runs, err = listRuns(ctx, tx, conv.ID, runs); err != nil {
		return out, err
	}
	if len(out.Runs) > 0 {
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM agent_runs WHERE conversation_id = ? AND id < ?)`,
			conv.ID, out.Runs[0].ID).Scan(&out.MoreRuns); err != nil {
			return out, fmt.Errorf("membaca giliran asisten: %w", err)
		}
	}
	if out.Messages, err = conversationMessages(ctx, tx, conv.ID, messages); err != nil {
		return out, err
	}
	ids := make([]int64, len(out.Runs))
	for i, r := range out.Runs {
		ids[i] = r.ID
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return out, fmt.Errorf("membaca usulan asisten: %w", err)
	}
	if out.Effects, err = queryAll(ctx, tx, scanEffect, "usulan asisten", `
		SELECT `+effectCols+` FROM agent_effects
		WHERE run_id IN (SELECT value FROM json_each(?)) ORDER BY id`, string(idsJSON)); err != nil {
		return out, err
	}
	if out.Active, err = activeRun(ctx, tx, projectID); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("membaca asisten: %w", err)
	}
	return out, nil
}

// ---- pemulihan ----

// RecoverAgent dipanggil saat server start:
//   - giliran "berjalan" → "gagal" (Terputus karena server berhenti.);
//   - usulan "dijalankan" → "tidak_pasti";
//   - usulan "disetujui" → "dibatalkan";
//   - usulan "diusulkan" milik giliran yang sudah berakhir → "dibatalkan";
//   - giliran "menunggu" yang tidak punya usulan "diusulkan" lagi → "gagal".
//
// Giliran "menunggu" yang masih punya usulan terbuka dibiarkan supaya tetap
// bisa dijawab setelah restart.
func (s *Store) RecoverAgent(ctx context.Context) (Recovered, error) {
	var out Recovered
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("memulihkan asisten: %w", err)
	}
	defer tx.Rollback()

	closeRuns := func(where string) error {
		runs, err := queryAll(ctx, tx, scanRun, "giliran asisten yang dipulihkan", `
			UPDATE agent_runs SET status = 'gagal', error = ?, finished_at = `+nowSQL+`
			WHERE `+where+` RETURNING `+runCols, msgRunInterrupted)
		out.Runs = append(out.Runs, runs...)
		return err
	}
	closeEffects := func(to, result, where string) error {
		effs, err := queryAll(ctx, tx, scanEffect, "usulan asisten yang dipulihkan", `
			UPDATE agent_effects SET status = ?, result = ?,
				decided_at = COALESCE(decided_at, `+nowSQL+`), finished_at = `+nowSQL+`
			WHERE `+where+` RETURNING `+effectCols, to, result)
		out.Effects = append(out.Effects, effs...)
		return err
	}

	if err := closeRuns(`status = 'berjalan'`); err != nil {
		return Recovered{}, err
	}
	if err := closeEffects(EffectTidakPasti, msgEffectUncertain, `status = 'dijalankan'`); err != nil {
		return Recovered{}, err
	}
	if err := closeEffects(EffectDibatalkan, msgEffectNotRun, `status = 'disetujui'`); err != nil {
		return Recovered{}, err
	}
	// Usulan yang tertinggal di giliran yang sudah berakhir (mis. server mati
	// antara CreateEffect dan giliran menjadi "menunggu") tidak boleh bisa
	// dijalankan belakangan.
	if err := closeEffects(EffectDibatalkan, msgRunAlreadyOver, `status = 'diusulkan'
			AND run_id IN (SELECT id FROM agent_runs WHERE status IN `+finalRunSQL+`)`); err != nil {
		return Recovered{}, err
	}
	if err := closeRuns(`status = 'menunggu' AND NOT EXISTS (
			SELECT 1 FROM agent_effects e WHERE e.run_id = agent_runs.id AND e.status = 'diusulkan')`); err != nil {
		return Recovered{}, err
	}
	if err := tx.Commit(); err != nil {
		return Recovered{}, fmt.Errorf("memulihkan asisten: %w", err)
	}
	return out, nil
}

// truncRunes memotong s menjadi paling banyak n rune tanpa memecah rune.
func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for count := 0; count < n; count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}
