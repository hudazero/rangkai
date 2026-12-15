package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// mustConv mengembalikan percakapan aktif proyek.
func mustConv(t *testing.T, st *Store, projectID int64) AgentConversation {
	t.Helper()
	c, err := st.ActiveConversation(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// mustRun memulai giliran baru di percakapan aktif proyek.
func mustRun(t *testing.T, st *Store, projectID int64, text string) RunStart {
	t.Helper()
	c := mustConv(t, st, projectID)
	rs, err := st.CreateRun(context.Background(), projectID, c.ID, text, false)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// mustEffect membuat satu usulan di giliran.
func mustEffect(t *testing.T, st *Store, run AgentRun, callID, tool, args string) AgentEffect {
	t.Helper()
	e, err := st.CreateEffect(context.Background(), AgentEffect{
		RunID: run.ID, ProjectID: run.ProjectID, ToolCallID: callID, Tool: tool, Args: json.RawMessage(args),
		Title: "Usulan " + callID, IdemKey: fmt.Sprintf("run:%d:call:%s", run.ID, callID),
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustSetRun(t *testing.T, st *Store, runID int64, from []string, to string) {
	t.Helper()
	ok, err := st.SetRunStatus(context.Background(), runID, from, to, "")
	if err != nil || !ok {
		t.Fatalf("SetRunStatus %d → %s: ok=%v err=%v", runID, to, ok, err)
	}
}

func mustEffectStatus(t *testing.T, st *Store, id int64) AgentEffect {
	t.Helper()
	e, err := st.GetEffect(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustRunGet(t *testing.T, st *Store, id int64) AgentRun {
	t.Helper()
	r, err := st.GetRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAgentMigration(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	var version int
	if err := st.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != len(migrations) {
		t.Errorf("user_version = %d, ingin %d", version, len(migrations))
	}
	for _, name := range []string{"agent_conversations", "agent_runs", "agent_messages", "agent_effects", "agent_events"} {
		var n int
		if err := st.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("tabel %s tidak ada", name)
		}
	}

	p := mustProject(t, st)
	c := mustClip(t, st, p.ID, SegmentHook)
	got := mustGetClip(t, st, c.ID)
	if got.EditStart != nil || got.EditEnd != nil || got.EditGainDB != 0 || got.SrcDuration != 0 {
		t.Errorf("klip baru: edit_start=%v edit_end=%v edit_gain_db=%v src_duration=%v",
			got.EditStart, got.EditEnd, got.EditGainDB, got.SrcDuration)
	}
	var nulls int
	if err := st.db.QueryRowContext(ctx,
		`SELECT (edit_start IS NULL) + (edit_end IS NULL) FROM clips WHERE id = ?`, c.ID).Scan(&nulls); err != nil {
		t.Fatal(err)
	}
	if nulls != 2 {
		t.Errorf("edit_start/edit_end bukan NULL (%d)", nulls)
	}
}

func TestActiveConversation(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)

	a := mustConv(t, st, p.ID)
	b := mustConv(t, st, p.ID)
	if a.ID != b.ID || a.ArchivedAt != nil || a.ProjectID != p.ID {
		t.Errorf("dua panggilan: %+v vs %+v", a, b)
	}

	p2 := mustProject(t, st)
	var wg sync.WaitGroup
	ids := make([]int64, 10)
	errs := make([]error, 10)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, err := st.ActiveConversation(ctx, p2.ID)
			ids[i], errs[i] = c.ID, err
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Errorf("goroutine %d mendapat id %d, ingin %d", i, ids[i], ids[0])
		}
	}
	var n int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_conversations WHERE project_id = ?`, p2.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d percakapan, ingin 1", n)
	}

	if _, err := st.ActiveConversation(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("proyek tidak ada: err = %v, ingin ErrNotFound", err)
	}
}

func TestArchiveConversation(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	old := mustConv(t, st, p.ID)

	rs := mustRun(t, st, p.ID, "halo")
	if _, err := st.ArchiveConversation(ctx, p.ID); !errors.Is(err, ErrRunActive) {
		t.Fatalf("saat berjalan: err = %v, ingin ErrRunActive", err)
	}

	e := mustEffect(t, st, rs.Run, "call_1", "buang_tepi_visual", `{"klip":"C1"}`)
	mustSetRun(t, st, rs.Run.ID, []string{RunBerjalan}, RunMenunggu)

	nc, err := st.ArchiveConversation(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if nc.ID == old.ID || nc.ArchivedAt != nil {
		t.Errorf("percakapan baru = %+v", nc)
	}
	if got := mustEffectStatus(t, st, e.ID); got.Status != EffectDibatalkan || got.Result != "Percakapan diganti." {
		t.Errorf("usulan: status=%s result=%q", got.Status, got.Result)
	}
	if got := mustRunGet(t, st, rs.Run.ID); got.Status != RunDibatalkan || got.Error != "Percakapan diganti." || got.FinishedAt == nil {
		t.Errorf("giliran: %+v", got)
	}
	var archived *string
	if err := st.db.QueryRowContext(ctx, `SELECT archived_at FROM agent_conversations WHERE id = ?`, old.ID).Scan(&archived); err != nil {
		t.Fatal(err)
	}
	if archived == nil {
		t.Error("percakapan lama tidak diarsipkan")
	}
	if cur := mustConv(t, st, p.ID); cur.ID != nc.ID {
		t.Errorf("percakapan aktif %d, ingin %d", cur.ID, nc.ID)
	}
}

func TestCreateRun(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	conv := mustConv(t, st, p.ID)

	rs := mustRun(t, st, p.ID, "pertama")
	if rs.Run.Status != RunBerjalan || rs.Run.ConversationID != conv.ID || rs.Run.ProjectID != p.ID {
		t.Errorf("giliran baru: %+v", rs.Run)
	}
	if rs.Message.RunID == nil || *rs.Message.RunID != rs.Run.ID || rs.Message.Role != "user" || rs.Message.Content != "pertama" {
		t.Errorf("pesan user: %+v", rs.Message)
	}
	if rs.Closed != nil || len(rs.Cancelled) != 0 {
		t.Errorf("tidak ada yang ditutup, dapat Closed=%v Cancelled=%v", rs.Closed, rs.Cancelled)
	}

	if _, err := st.CreateRun(ctx, p.ID, conv.ID, "kedua", true); !errors.Is(err, ErrRunActive) {
		t.Fatalf("saat berjalan: err = %v, ingin ErrRunActive", err)
	}

	e := mustEffect(t, st, rs.Run, "call_1", "buang_tepi_visual", `{"klip":"C1"}`)
	mustSetRun(t, st, rs.Run.ID, []string{RunBerjalan}, RunMenunggu)

	if _, err := st.CreateRun(ctx, p.ID, conv.ID, "kedua", false); !errors.Is(err, ErrPendingEffects) {
		t.Fatalf("menunggu tanpa replacePending: err = %v", err)
	}
	if got := mustEffectStatus(t, st, e.ID); got.Status != EffectDiusulkan {
		t.Errorf("usulan berubah menjadi %s", got.Status)
	}
	if got := mustRunGet(t, st, rs.Run.ID); got.Status != RunMenunggu {
		t.Errorf("giliran berubah menjadi %s", got.Status)
	}
	var runs int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_runs`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 1 {
		t.Errorf("%d giliran, ingin 1", runs)
	}

	rs2, err := st.CreateRun(ctx, p.ID, conv.ID, "kedua", true)
	if err != nil {
		t.Fatal(err)
	}
	if rs2.Closed == nil || rs2.Closed.ID != rs.Run.ID || rs2.Closed.Status != RunDibatalkan ||
		rs2.Closed.Error != "Diganti pesan baru." || rs2.Closed.FinishedAt == nil {
		t.Errorf("Closed = %+v", rs2.Closed)
	}
	if len(rs2.Cancelled) != 1 || rs2.Cancelled[0].ID != e.ID || rs2.Cancelled[0].Status != EffectDibatalkan ||
		rs2.Cancelled[0].Result != "Dibatalkan karena pengguna mengirim pesan baru." {
		t.Errorf("Cancelled = %+v", rs2.Cancelled)
	}
	if got := mustEffectStatus(t, st, e.ID); got.Status != EffectDibatalkan {
		t.Errorf("usulan = %s", got.Status)
	}
	if denied, err := st.DeniedInRun(ctx, rs.Run.ID, "buang_tepi_visual", []byte(`{"klip":"C1"}`)); err != nil || denied {
		t.Errorf("DeniedInRun = %v, %v; ingin false", denied, err)
	}
	if rs2.Message.RunID == nil || *rs2.Message.RunID != rs2.Run.ID {
		t.Errorf("pesan user run_id = %v, ingin %d", rs2.Message.RunID, rs2.Run.ID)
	}

	// Percakapan yang bukan milik proyek, atau sudah diarsipkan.
	mustSetRun(t, st, rs2.Run.ID, []string{RunBerjalan}, RunSelesai)
	other := mustProject(t, st)
	oc := mustConv(t, st, other.ID)
	if _, err := st.CreateRun(ctx, p.ID, oc.ID, "x", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("percakapan proyek lain: err = %v", err)
	}
	if _, err := st.ArchiveConversation(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRun(ctx, p.ID, conv.ID, "x", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("percakapan diarsipkan: err = %v", err)
	}
}

func TestCreateRunConcurrent(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	conv := mustConv(t, st, p.ID)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, active := 0, 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.CreateRun(ctx, p.ID, conv.ID, "x", false)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrRunActive):
				active++
			default:
				t.Errorf("CreateRun: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || active != 7 {
		t.Errorf("berhasil %d, ErrRunActive %d; ingin 1 dan 7", ok, active)
	}
}

func TestSetRunStatus(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	rs := mustRun(t, st, p.ID, "x")

	if changed, err := st.SetRunStatus(ctx, rs.Run.ID, []string{RunMenunggu}, RunSelesai, ""); err != nil || changed {
		t.Errorf("status tidak di from: changed=%v err=%v", changed, err)
	}
	if changed, err := st.SetRunStatus(ctx, rs.Run.ID, nil, RunSelesai, ""); err != nil || changed {
		t.Errorf("from kosong: changed=%v err=%v", changed, err)
	}
	if got := mustRunGet(t, st, rs.Run.ID); got.Status != RunBerjalan || got.FinishedAt != nil {
		t.Errorf("giliran berubah: %+v", got)
	}

	mustSetRun(t, st, rs.Run.ID, []string{RunBerjalan}, RunMenunggu)
	if got := mustRunGet(t, st, rs.Run.ID); got.Status != RunMenunggu || got.FinishedAt != nil {
		t.Errorf("menunggu: %+v", got)
	}
	// Penanda finished_at diisi manual supaya terlihat dikosongkan.
	if _, err := st.db.ExecContext(ctx, `UPDATE agent_runs SET finished_at = 'x' WHERE id = ?`, rs.Run.ID); err != nil {
		t.Fatal(err)
	}
	mustSetRun(t, st, rs.Run.ID, []string{RunMenunggu}, RunBerjalan)
	if got := mustRunGet(t, st, rs.Run.ID); got.FinishedAt != nil {
		t.Errorf("menunggu → berjalan tidak mengosongkan finished_at: %v", *got.FinishedAt)
	}
	if changed, err := st.SetRunStatus(ctx, rs.Run.ID, []string{RunBerjalan, RunMenunggu}, RunGagal, "rusak"); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got := mustRunGet(t, st, rs.Run.ID)
	if got.Status != RunGagal || got.Error != "rusak" || got.FinishedAt == nil {
		t.Errorf("gagal: %+v", got)
	}

	if err := st.AddRunUsage(ctx, rs.Run.ID, 2, 1, 3, 500); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRunUsage(ctx, rs.Run.ID, 1, 1, 0, 250); err != nil {
		t.Fatal(err)
	}
	got = mustRunGet(t, st, rs.Run.ID)
	if got.Steps != 3 || got.Rounds != 2 || got.Images != 3 || got.ActiveMS != 750 {
		t.Errorf("pemakaian: %+v", got)
	}
	if _, err := st.GetRun(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRun asing: %v", err)
	}
}

func TestRunListsAndMessages(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	conv := mustConv(t, st, p.ID)

	if r, err := st.ActiveRun(ctx, p.ID); err != nil || r != nil {
		t.Errorf("ActiveRun kosong = %v, %v", r, err)
	}
	var runIDs []int64
	for i := 0; i < 4; i++ {
		rs := mustRun(t, st, p.ID, fmt.Sprintf("pesan %d", i))
		runIDs = append(runIDs, rs.Run.ID)
		if i < 3 {
			mustSetRun(t, st, rs.Run.ID, []string{RunBerjalan}, RunSelesai)
		}
	}
	active, err := st.ActiveRun(ctx, p.ID)
	if err != nil || active == nil || active.ID != runIDs[3] {
		t.Fatalf("ActiveRun = %v, %v", active, err)
	}
	runs, err := st.ListRuns(ctx, conv.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != runIDs[2] || runs[1].ID != runIDs[3] {
		t.Errorf("ListRuns = %+v", runs)
	}

	run := runIDs[3]
	am, err := st.AppendMessage(ctx, AgentMessage{
		ConversationID: conv.ID, RunID: &run, Role: "assistant", Content: "Saya cek.",
		ToolCalls: []AgentToolCall{{ID: "call_1", Name: "periksa", Arguments: json.RawMessage(`{"klip":"C1"}`)}, {ID: "call_2", Name: "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(am.ToolCalls) != 2 || string(am.ToolCalls[0].Arguments) != `{"klip":"C1"}` || string(am.ToolCalls[1].Arguments) != `{}` {
		t.Errorf("tool_calls = %+v", am.ToolCalls)
	}
	tm, err := st.AppendMessage(ctx, AgentMessage{
		ConversationID: conv.ID, RunID: &run, Role: "tool", Content: "hasil", ToolCallID: "call_1",
		ToolName: "periksa", Label: "Memeriksa", Summary: "ok", OK: true, DurationMS: 12,
	})
	if err != nil {
		t.Fatal(err)
	}
	if tm.ToolCalls == nil || len(tm.ToolCalls) != 0 || !tm.OK || tm.DurationMS != 12 || tm.Final {
		t.Errorf("pesan tool = %+v", tm)
	}
	var raw string
	if err := st.db.QueryRowContext(ctx, `SELECT tool_calls FROM agent_messages WHERE id = ?`, tm.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "[]" {
		t.Errorf("tool_calls nil disimpan %q, ingin []", raw)
	}

	msgs, err := st.RunMessages(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 || msgs[0].Role != "user" || msgs[1].ID != am.ID || msgs[2].ID != tm.ID {
		t.Errorf("RunMessages = %+v", msgs)
	}
	last, err := st.ConversationMessages(ctx, conv.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(last) != 2 || last[0].ID != am.ID || last[1].ID != tm.ID {
		t.Errorf("ConversationMessages = %+v", last)
	}
}

func TestAgentEffects(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	rs := mustRun(t, st, p.ID, "x")

	e1 := mustEffect(t, st, rs.Run, "call_1", "buang_tepi_visual", `{"klip":"C1"}`)
	if e1.Status != EffectDiusulkan || len(e1.Warnings) != 0 || e1.Warnings == nil {
		t.Errorf("usulan baru = %+v", e1)
	}
	dup, err := st.CreateEffect(ctx, AgentEffect{
		RunID: rs.Run.ID, ProjectID: p.ID, ToolCallID: "call_1", Tool: "lain", Args: json.RawMessage(`{}`),
		Title: "Lain", IdemKey: e1.IdemKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dup.ID != e1.ID || dup.Tool != "buang_tepi_visual" {
		t.Errorf("idem_key sama: %+v", dup)
	}
	withWarn, err := st.CreateEffect(ctx, AgentEffect{
		RunID: rs.Run.ID, ProjectID: p.ID, ToolCallID: "call_w", Tool: "t", Args: json.RawMessage(`{}`),
		Title: "W", Warnings: []string{"hati-hati"}, IdemKey: "run:x:call:w",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(withWarn.Warnings) != 1 || withWarn.Warnings[0] != "hati-hati" {
		t.Errorf("warnings = %v", withWarn.Warnings)
	}

	// Jawaban.
	a, err := st.AnswerEffect(ctx, e1.ID, true)
	if err != nil || a.Status != EffectDisetujui || a.DecidedAt == nil {
		t.Fatalf("setuju: %+v, %v", a, err)
	}
	if _, err := st.AnswerEffect(ctx, e1.ID, false); !errors.Is(err, ErrEffectAnswered) {
		t.Errorf("jawab dua kali: %v", err)
	}
	if _, err := st.AnswerEffect(ctx, 9999, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("id asing: %v", err)
	}
	e2 := mustEffect(t, st, rs.Run, "call_2", "t", `{}`)
	d, err := st.AnswerEffect(ctx, e2.ID, false)
	if err != nil || d.Status != EffectDitolak || d.Result != "Ditolak pengguna." {
		t.Errorf("tolak: %+v, %v", d, err)
	}

	// Klaim hanya dari disetujui.
	if ok, err := st.ClaimEffect(ctx, e2.ID); err != nil || ok {
		t.Errorf("klaim ditolak: %v, %v", ok, err)
	}
	if ok, err := st.ClaimEffect(ctx, e1.ID); err != nil || !ok {
		t.Fatalf("klaim: %v, %v", ok, err)
	}
	if ok, err := st.ClaimEffect(ctx, e1.ID); err != nil || ok {
		t.Errorf("klaim dua kali: %v, %v", ok, err)
	}

	// Hasil dipotong 500 rune tanpa memecah rune.
	long := strings.Repeat("é", 600)
	if err := st.FinishEffect(ctx, e1.ID, true, long); err != nil {
		t.Fatal(err)
	}
	f := mustEffectStatus(t, st, e1.ID)
	if f.Status != EffectSelesai || f.FinishedAt == nil || utf8.RuneCountInString(f.Result) != 500 ||
		!utf8.ValidString(f.Result) || f.Result != strings.Repeat("é", 500) {
		t.Errorf("FinishEffect: status=%s runes=%d", f.Status, utf8.RuneCountInString(f.Result))
	}
	if err := st.FinishEffect(ctx, e1.ID, false, "lagi"); err != nil {
		t.Errorf("FinishEffect pada usulan selesai: %v", err)
	}
	if got := mustEffectStatus(t, st, e1.ID); got.Status != EffectSelesai {
		t.Errorf("usulan selesai berubah menjadi %s", got.Status)
	}
	if err := st.FinishEffect(ctx, 9999, true, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishEffect id asing: %v", err)
	}

	// CloseRunEffects hanya mengembalikan yang berubah.
	e3 := mustEffect(t, st, rs.Run, "call_3", "t", `{}`)
	e4 := mustEffect(t, st, rs.Run, "call_4", "t", `{}`)
	if _, err := st.AnswerEffect(ctx, e4.ID, true); err != nil {
		t.Fatal(err)
	}
	closed, err := st.CloseRunEffects(ctx, rs.Run.ID, EffectDitolak, "Ditutup.")
	if err != nil {
		t.Fatal(err)
	}
	if len(closed) != 3 || closed[0].ID != withWarn.ID || closed[1].ID != e3.ID || closed[2].ID != e4.ID {
		t.Fatalf("CloseRunEffects = %+v", closed)
	}
	for _, c := range closed {
		if c.Status != EffectDitolak || c.Result != "Ditutup." {
			t.Errorf("usulan %d: %s %q", c.ID, c.Status, c.Result)
		}
	}
	again, err := st.CloseRunEffects(ctx, rs.Run.ID, EffectDibatalkan, "x")
	if err != nil || len(again) != 0 {
		t.Errorf("tutup lagi = %v, %v", again, err)
	}
	if _, err := st.CloseRunEffects(ctx, rs.Run.ID, EffectSelesai, "x"); err == nil {
		t.Error("status penutup tidak sah diterima")
	}
	list, err := st.RunEffects(ctx, rs.Run.ID)
	if err != nil || len(list) != 5 {
		t.Fatalf("RunEffects = %d, %v", len(list), err)
	}
	for i := 1; i < len(list); i++ {
		if list[i].ID < list[i-1].ID {
			t.Error("RunEffects tidak urut id")
		}
	}
}

func TestDeniedInRun(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	rs := mustRun(t, st, p.ID, "x")
	e := mustEffect(t, st, rs.Run, "call_1", "edit_klip",
		`{"klip":"C1","awal":1.50,"basis":{"duration_sec":2}}`)
	if _, err := st.AnswerEffect(ctx, e.ID, false); err != nil {
		t.Fatal(err)
	}
	mustSetRun(t, st, rs.Run.ID, []string{RunBerjalan}, RunSelesai)
	rs2 := mustRun(t, st, p.ID, "y")

	cases := []struct {
		name  string
		run   int64
		tool  string
		args  string
		wantT bool
	}{
		{"sama", rs.Run.ID, "edit_klip", `{"klip":"C1","awal":1.50,"basis":{"duration_sec":2}}`, true},
		{"urutan kunci dan spasi beda", rs.Run.ID, "edit_klip", `{ "awal": 1.50, "klip": "C1", "basis": {"duration_sec": 2} }`, true},
		{"basis beda", rs.Run.ID, "edit_klip", `{"klip":"C1","awal":1.50,"basis":{"duration_sec":3}}`, true},
		{"tanpa basis", rs.Run.ID, "edit_klip", `{"klip":"C1","awal":1.50}`, true},
		{"args beda", rs.Run.ID, "edit_klip", `{"klip":"C1","awal":1.6}`, false},
		{"tool beda", rs.Run.ID, "lain", `{"klip":"C1","awal":1.50}`, false},
		{"giliran lain", rs2.Run.ID, "edit_klip", `{"klip":"C1","awal":1.50}`, false},
		{"args rusak", rs.Run.ID, "edit_klip", `{`, false},
	}
	for _, c := range cases {
		got, err := st.DeniedInRun(ctx, c.run, c.tool, []byte(c.args))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.wantT {
			t.Errorf("%s: DeniedInRun = %v, ingin %v", c.name, got, c.wantT)
		}
	}
}

func TestAgentEvents(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p1 := mustProject(t, st)
	p2 := mustProject(t, st)

	if first, last, err := st.EventBounds(ctx, p1.ID); err != nil || first != 0 || last != 0 {
		t.Errorf("proyek kosong: (%d, %d) %v", first, last, err)
	}
	a, err := st.AppendEvent(ctx, p1.ID, nil, "tes", []byte(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.AppendEvent(ctx, p2.ID, nil, "tes", nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Seq != 1 || b.Seq != 1 || string(b.Payload) != `{}` {
		t.Errorf("seq per proyek: %d, %d; payload %s", a.Seq, b.Seq, b.Payload)
	}
	if _, err := st.AppendEvent(ctx, p1.ID, nil, "tes", []byte(`bukan json`)); err == nil {
		t.Error("payload bukan JSON diterima")
	}

	// 20 goroutine bersamaan.
	p3 := mustProject(t, st)
	var wg sync.WaitGroup
	seqs := make([]int64, 20)
	for i := range seqs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ev, err := st.AppendEvent(ctx, p3.ID, nil, "tes", []byte(`{}`))
			if err != nil {
				t.Errorf("AppendEvent: %v", err)
			}
			seqs[i] = ev.Seq
		}(i)
	}
	wg.Wait()
	seen := map[int64]bool{}
	for _, s := range seqs {
		if s < 1 || s > 20 || seen[s] {
			t.Errorf("seq %d kembar atau di luar 1..20", s)
		}
		seen[s] = true
	}

	evs, err := st.EventsAfter(ctx, p3.ID, 5, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 || evs[0].Seq != 6 || evs[3].Seq != 9 {
		t.Errorf("EventsAfter = %+v", evs)
	}

	// Pemangkasan setelah 2.200 event.
	p4 := mustProject(t, st)
	run := int64(7)
	for i := 0; i < 2200; i++ {
		if _, err := st.AppendEvent(ctx, p4.ID, &run, "tes", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	first, last, err := st.EventBounds(ctx, p4.ID)
	if err != nil || first != 201 || last != 2200 {
		t.Errorf("EventBounds = (%d, %d) %v; ingin (201, 2200)", first, last, err)
	}
	tail, err := st.EventsAfter(ctx, p4.ID, 2198, 10)
	if err != nil || len(tail) != 2 || tail[0].RunID == nil || *tail[0].RunID != 7 {
		t.Errorf("ekor = %+v, %v", tail, err)
	}
}

func TestRecoverAgent(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	// Giliran berjalan dengan usulan dijalankan dan disetujui.
	pa := mustProject(t, st)
	ra := mustRun(t, st, pa.ID, "a")
	running := mustEffect(t, st, ra.Run, "c1", "t", `{}`)
	approved := mustEffect(t, st, ra.Run, "c2", "t", `{}`)
	for _, id := range []int64{running.ID, approved.ID} {
		if _, err := st.AnswerEffect(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := st.ClaimEffect(ctx, running.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}

	// Giliran menunggu tanpa usulan terbuka (sudah dijawab).
	pb := mustProject(t, st)
	rb := mustRun(t, st, pb.ID, "b")
	answered := mustEffect(t, st, rb.Run, "c1", "t", `{}`)
	mustSetRun(t, st, rb.Run.ID, []string{RunBerjalan}, RunMenunggu)
	if _, err := st.AnswerEffect(ctx, answered.ID, false); err != nil {
		t.Fatal(err)
	}

	// Giliran menunggu dengan usulan terbuka.
	pc := mustProject(t, st)
	rc := mustRun(t, st, pc.ID, "c")
	open := mustEffect(t, st, rc.Run, "c1", "t", `{}`)
	mustSetRun(t, st, rc.Run.ID, []string{RunBerjalan}, RunMenunggu)

	stats, err := st.RecoverAgent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := recoveredIDs(stats); got != fmt.Sprintf("giliran %d %d; usulan %d:tidak_pasti %d:dibatalkan",
		ra.Run.ID, rb.Run.ID, running.ID, approved.ID) {
		t.Errorf("Recovered = %s", got)
	}
	if got := mustRunGet(t, st, ra.Run.ID); got.Status != RunGagal || got.Error != "Terputus karena server berhenti." || got.FinishedAt == nil {
		t.Errorf("berjalan: %+v", got)
	}
	if got := mustEffectStatus(t, st, running.ID); got.Status != EffectTidakPasti ||
		got.Result != "Server berhenti saat aksi dijalankan. Periksa hasilnya di halaman proyek." {
		t.Errorf("dijalankan: %s %q", got.Status, got.Result)
	}
	if got := mustEffectStatus(t, st, approved.ID); got.Status != EffectDibatalkan ||
		got.Result != "Server berhenti sebelum aksi dijalankan." {
		t.Errorf("disetujui: %s %q", got.Status, got.Result)
	}
	if got := mustRunGet(t, st, rb.Run.ID); got.Status != RunGagal || got.Error != "Terputus karena server berhenti." {
		t.Errorf("menunggu tanpa usulan: %+v", got)
	}
	if got := mustRunGet(t, st, rc.Run.ID); got.Status != RunMenunggu {
		t.Errorf("menunggu dengan usulan: %+v", got)
	}
	if got := mustEffectStatus(t, st, open.ID); got.Status != EffectDiusulkan {
		t.Errorf("usulan terbuka: %s", got.Status)
	}

	// Pemulihan kedua tidak mengubah apa pun.
	stats, err = st.RecoverAgent(ctx)
	if err != nil || len(stats.Runs) != 0 || len(stats.Effects) != 0 {
		t.Errorf("pemulihan kedua = %+v, %v", stats, err)
	}
}

func recoveredIDs(r Recovered) string {
	var b strings.Builder
	b.WriteString("giliran")
	for _, run := range r.Runs {
		fmt.Fprintf(&b, " %d", run.ID)
	}
	b.WriteString("; usulan")
	for _, e := range r.Effects {
		fmt.Fprintf(&b, " %d:%s", e.ID, e.Status)
	}
	return b.String()
}

func TestRecoverAgentClosesOrphanProposals(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	rs := mustRun(t, st, p.ID, "a")
	e := mustEffect(t, st, rs.Run, "c1", "t", `{}`)
	if _, err := st.RecoverAgent(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mustEffectStatus(t, st, e.ID); got.Status != EffectDibatalkan {
		t.Errorf("usulan di giliran yang berakhir = %s, ingin dibatalkan", got.Status)
	}
}

func TestAgentCascadeOnProjectDelete(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	keep := mustProject(t, st)
	rs := mustRun(t, st, p.ID, "x")
	mustEffect(t, st, rs.Run, "c1", "t", `{}`)
	if _, err := st.AppendEvent(ctx, p.ID, &rs.Run.ID, "tes", nil); err != nil {
		t.Fatal(err)
	}
	mustRun(t, st, keep.ID, "y")
	if _, err := st.AppendEvent(ctx, keep.ID, nil, "tes", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"agent_conversations", "agent_runs", "agent_messages", "agent_effects", "agent_events"} {
		var n int
		q := `SELECT COUNT(*) FROM ` + table + ` WHERE project_id = ?`
		if table == "agent_messages" {
			q = `SELECT COUNT(*) FROM agent_messages m JOIN agent_conversations c ON c.id = m.conversation_id WHERE c.project_id = ?`
		}
		if err := st.db.QueryRowContext(ctx, q, p.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s masih punya %d baris proyek terhapus", table, n)
		}
	}
	var msgs int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_messages`).Scan(&msgs); err != nil {
		t.Fatal(err)
	}
	if msgs != 1 {
		t.Errorf("%d pesan tersisa, ingin 1 (milik proyek lain)", msgs)
	}
	if first, last, _ := st.EventBounds(ctx, keep.ID); first != 1 || last != 1 {
		t.Errorf("event proyek lain = (%d, %d)", first, last)
	}
}

// TestReadAgentStateSnapshot memastikan LastSeq konsisten dengan isi state:
// setiap event dengan seq ≤ LastSeq menunjuk pesan yang ada di data.
func TestReadAgentStateSnapshot(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	rs := mustRun(t, st, p.ID, "x")
	conv := rs.Run.ConversationID
	runID := rs.Run.ID

	const writers = 50
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Pesan dan event-nya ditulis berurutan seperti loop agen.
			m, err := st.AppendMessage(ctx, AgentMessage{ConversationID: conv, RunID: &runID, Role: "assistant",
				Content: fmt.Sprintf("narasi %d", i)})
			if err != nil {
				t.Errorf("AppendMessage: %v", err)
				return
			}
			payload, _ := json.Marshal(map[string]int64{"message_id": m.ID})
			if _, err := st.AppendEvent(ctx, p.ID, &runID, "narasi", payload); err != nil {
				t.Errorf("AppendEvent: %v", err)
			}
		}(i)
	}
	reads := 0
	readErr := make(chan error, 1)
	go func() {
		defer close(readErr)
		for {
			select {
			case <-stop:
				return
			default:
			}
			data, err := st.ReadAgentState(ctx, p.ID, 10, 1000)
			if err != nil {
				readErr <- err
				return
			}
			reads++
			if err := checkStateEvents(ctx, st, p.ID, data); err != nil {
				readErr <- err
				return
			}
		}
	}()
	wg.Wait()
	close(stop)
	if err := <-readErr; err != nil {
		t.Fatal(err)
	}

	data, err := st.ReadAgentState(ctx, p.ID, 10, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStateEvents(ctx, st, p.ID, data); err != nil {
		t.Fatal(err)
	}
	if data.LastSeq != writers || data.FirstSeq != 1 || len(data.Messages) != writers+1 {
		t.Errorf("akhir: seq (%d, %d), %d pesan", data.FirstSeq, data.LastSeq, len(data.Messages))
	}
	if data.Active == nil || data.Active.ID != runID || len(data.Runs) != 1 || data.MoreRuns {
		t.Errorf("giliran: active=%v runs=%d more=%v", data.Active, len(data.Runs), data.MoreRuns)
	}
	t.Logf("%d pembacaan bersamaan", reads)
}

func checkStateEvents(ctx context.Context, st *Store, projectID int64, data AgentStateData) error {
	have := map[int64]bool{}
	for _, m := range data.Messages {
		have[m.ID] = true
	}
	evs, err := st.EventsAfter(ctx, projectID, 0, 10000)
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if ev.Seq > data.LastSeq {
			break
		}
		var pl struct {
			MessageID int64 `json:"message_id"`
		}
		if err := json.Unmarshal(ev.Payload, &pl); err != nil {
			return err
		}
		if !have[pl.MessageID] {
			return fmt.Errorf("event seq %d ≤ LastSeq %d menunjuk pesan %d yang tidak ada di state", ev.Seq, data.LastSeq, pl.MessageID)
		}
	}
	return nil
}

func TestReadAgentState(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)

	// Proyek tanpa percakapan: dibuat, state kosong.
	data, err := st.ReadAgentState(ctx, p.ID, 5, 50)
	if err != nil {
		t.Fatal(err)
	}
	if data.Conversation.ID == 0 || len(data.Runs) != 0 || len(data.Messages) != 0 || len(data.Effects) != 0 ||
		data.Active != nil || data.FirstSeq != 0 || data.LastSeq != 0 {
		t.Errorf("state kosong = %+v", data)
	}
	if _, err := st.ReadAgentState(ctx, 9999, 5, 50); !errors.Is(err, ErrNotFound) {
		t.Errorf("proyek tidak ada: %v", err)
	}

	var runs []RunStart
	for i := 0; i < 3; i++ {
		rs := mustRun(t, st, p.ID, fmt.Sprintf("p%d", i))
		mustEffect(t, st, rs.Run, "c1", "t", `{}`)
		mustSetRun(t, st, rs.Run.ID, []string{RunBerjalan}, RunSelesai)
		runs = append(runs, rs)
	}
	data, err = st.ReadAgentState(ctx, p.ID, 2, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Runs) != 2 || data.Runs[0].ID != runs[1].Run.ID || !data.MoreRuns {
		t.Errorf("runs = %+v more=%v", data.Runs, data.MoreRuns)
	}
	if len(data.Effects) != 2 || data.Effects[0].RunID != runs[1].Run.ID || data.Effects[1].RunID != runs[2].Run.ID {
		t.Errorf("effects = %+v", data.Effects)
	}
	if len(data.Messages) != 3 || data.Active != nil {
		t.Errorf("messages = %d active = %v", len(data.Messages), data.Active)
	}
}
