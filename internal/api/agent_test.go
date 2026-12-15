package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rangkai/internal/agent"
	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/store"
)

// ---------- AI palsu dan fixture asisten ----------

// agentStep adalah satu jawaban AI palsu.
type agentStep func(ctx context.Context) (ai.AgentReply, error)

// scriptAI menjawab sesuai skrip (antrian langkah); bila antrian kosong,
// AI menjawab singkat tanpa memanggil alat.
type scriptAI struct {
	mu    sync.Mutex
	steps []agentStep
}

func (f *scriptAI) ChatTools(ctx context.Context, _ []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
	f.mu.Lock()
	var s agentStep
	if len(f.steps) > 0 {
		s, f.steps = f.steps[0], f.steps[1:]
	}
	f.mu.Unlock()
	if s == nil {
		return ai.AgentReply{Content: "Selesai.", FinishReason: "stop"}, nil
	}
	return s(ctx)
}

// push menambah langkah di akhir skrip.
func (f *scriptAI) push(steps ...agentStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, steps...)
}

var agentCallSeq atomic.Int64

// toolCall membuat langkah yang memanggil satu alat.
func toolCall(name, args string) agentStep {
	return func(context.Context) (ai.AgentReply, error) {
		return ai.AgentReply{
			ToolCalls: []ai.ToolCall{{
				ID: fmt.Sprintf("call_%d", agentCallSeq.Add(1)), Name: name, Arguments: json.RawMessage(args),
			}},
			FinishReason: "tool_calls",
		}, nil
	}
}

// blockAI menahan panggilan AI sampai context-nya dibatalkan. started
// ditutup saat panggilan dimulai.
func blockAI(started chan struct{}) agentStep {
	return func(ctx context.Context) (ai.AgentReply, error) {
		close(started)
		<-ctx.Done()
		return ai.AgentReply{}, ctx.Err()
	}
}

// noEdges adalah pengukur tepi palsu (tes ini tidak memanggil ffmpeg).
type noEdges struct{}

func (noEdges) EdgeTimes(context.Context, string, float64) (media.EdgeInfo, error) {
	return media.EdgeInfo{}, nil
}

func (noEdges) QuietSpans(_ context.Context, _ string, spans []media.Window) ([]bool, error) {
	return make([]bool, len(spans)), nil
}

func agentTestLimits() agent.Limits {
	return agent.Limits{
		MaxSteps: 8, MaxRounds: 10, MaxImages: 2, MaxRunning: 2, MaxProposals: 3,
		CallTimeout: 5 * time.Second, ToolTimeout: 5 * time.Second, TurnBudget: time.Minute,
		ClipWait: 0, HistoryMessages: 40, HistoryRunes: 48000, ResultRunes: 12000,
	}
}

// withAgent mengaktifkan asisten dengan AI palsu. Pasang paling akhir di
// newEnv supaya ScoreVersion/STTEnabled dari opsi lain sudah terisi.
// Cleanup-nya (Shutdown + Wait) terdaftar sesudah st.Close, jadi berjalan
// lebih dulu.
func withAgent(t *testing.T, fake *scriptAI) func(*Deps) {
	return withAgentLimits(t, fake, agentTestLimits())
}

func withAgentLimits(t *testing.T, fake *scriptAI, lim agent.Limits) func(*Deps) {
	return func(d *Deps) {
		rs := &RenderService{Store: d.Store, Layout: d.Layout, Worker: d.Worker, STTEnabled: d.STTEnabled,
			ScoreVersion: d.ScoreVersion, RankVersion: d.RankVersion, Log: d.Log}
		r := agent.New(agent.Deps{
			Store: d.Store, AI: fake, Edges: noEdges{}, Layout: d.Layout, Queue: d.Worker, Renderer: rs,
			ScoreVersion: d.ScoreVersion, RankVersion: d.RankVersion, STTEnabled: d.STTEnabled,
			Log: d.Log, Limits: lim,
		})
		d.Render = rs
		d.Agent = r
		t.Cleanup(func() {
			r.Shutdown()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := r.Wait(ctx); err != nil {
				t.Errorf("giliran asisten belum selesai: %v", err)
			}
		})
	}
}

// agentClip membuat klip siap berdurasi 10 detik (dengan file palsu).
func (e *testEnv) agentClip(t *testing.T, projectID int64, seg store.Segment) store.Clip {
	t.Helper()
	ctx := context.Background()
	c, err := e.st.CreateClip(ctx, projectID, seg, string(seg)+".mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.MarkClipUploaded(ctx, c.ID, 100, ""); err != nil {
		t.Fatal(err)
	}
	e.finishAgentClips(t)
	path := e.layout.Clip(projectID, c.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bukan video"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = e.st.GetClip(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// finishAgentClips menyelesaikan semua klip antrian sebagai video 10 detik
// (seperti worker normalisasi).
func (e *testEnv) finishAgentClips(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for {
		q, ok, err := e.st.ClaimQueuedClip(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return
		}
		if _, err := e.st.FinishClip(ctx, q.ID, store.ClipMedia{
			DurationSec: 10, SrcDuration: 10, SrcWidth: 1080, SrcHeight: 1920, SrcFPS: 30, HasAudio: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func agentPath(projectID int64, rest string) string {
	return "/api/projects/" + itoa(projectID) + "/agent/" + rest
}

type messageResp struct {
	Run       store.AgentRun `json:"run"`
	MessageID int64          `json:"message_id"`
	LastSeq   int64          `json:"last_seq"`
}

// sendMessage mengirim pesan dan memeriksa status response.
func (e *testEnv) sendMessage(t *testing.T, projectID int64, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.json(t, http.MethodPost, agentPath(projectID, "messages"), body)
	wantStatus(t, rec, want)
	return rec
}

// waitRunStatus menunggu giliran berstatus salah satu want.
func (e *testEnv) waitRunStatus(t *testing.T, runID int64, want ...string) store.AgentRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var run store.AgentRun
	for time.Now().Before(deadline) {
		var err error
		run, err = e.st.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if run.Status == w {
				return run
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("giliran %d berstatus %q (%s), ingin %v", runID, run.Status, run.Error, want)
	return run
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s tidak terjadi dalam 5 detik", what)
	}
}

// agentStateView adalah bagian State yang diperiksa tes.
type agentStateView struct {
	Enabled        bool            `json:"enabled"`
	AlasanMati     string          `json:"alasan_mati"`
	ConversationID int64           `json:"conversation_id"`
	LastSeq        int64           `json:"last_seq"`
	Aktif          *store.AgentRun `json:"aktif"`
	Fase           *string         `json:"fase"`
	Giliran        []struct {
		Run struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"run"`
		Usulan []agent.EffectView `json:"usulan"`
	} `json:"giliran"`
}

func (e *testEnv) agentState(t *testing.T, projectID int64) agentStateView {
	t.Helper()
	rec := e.json(t, http.MethodGet, agentPath(projectID, "state"), "")
	wantStatus(t, rec, http.StatusOK)
	var v agentStateView
	decode(t, rec, &v)
	return v
}

func (v agentStateView) wantFase(t *testing.T, want string) {
	t.Helper()
	if v.Fase == nil || *v.Fase != want {
		got := "(tidak ada)"
		if v.Fase != nil {
			got = *v.Fase
		}
		t.Errorf("state fase %q, ingin %q", got, want)
	}
}

// pendingProposal memulai giliran yang berhenti di satu usulan potong_klip
// untuk klip H1 proyek. Mengembalikan giliran dan usulannya.
func (e *testEnv) pendingProposal(t *testing.T, fake *scriptAI, projectID int64) (store.AgentRun, store.AgentEffect) {
	t.Helper()
	fake.push(toolCall("potong_klip", `{"klip":"H1","buang_awal":1}`))
	var msg messageResp
	decode(t, e.sendMessage(t, projectID, `{"teks":"potong awal H1 satu detik"}`, http.StatusAccepted), &msg)
	run := e.waitRunStatus(t, msg.Run.ID, store.RunMenunggu)
	effs, err := e.st.RunEffects(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(effs) != 1 || effs[0].Status != store.EffectDiusulkan || effs[0].Tool != "potong_klip" {
		t.Fatalf("usulan: %+v", effs)
	}
	return run, effs[0]
}

func (e *testEnv) effectStatus(t *testing.T, eff store.AgentEffect) string {
	t.Helper()
	effs, err := e.st.RunEffects(context.Background(), eff.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range effs {
		if x.ID == eff.ID {
			return x.Status
		}
	}
	t.Fatalf("usulan %d hilang", eff.ID)
	return ""
}

// ---------- rute JSON ----------

func TestAgentDisabled(t *testing.T) {
	e := newEnv(t, 1<<20)
	p := e.createProject(t)

	st := e.agentState(t, p.ID)
	if st.Enabled || st.AlasanMati != agent.AlasanMati || len(st.Giliran) != 0 {
		t.Fatalf("state saat asisten mati: %+v", st)
	}
	st.wantFase(t, "")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, agentPath(p.ID, "messages"), `{"teks":"halo"}`},
		{http.MethodPost, agentPath(p.ID, "conversations"), ""},
		{http.MethodPost, agentPath(p.ID, "runs/1/cancel"), ""},
		{http.MethodPost, agentPath(p.ID, "effects/1/answer"), `{"keputusan":"batal"}`},
		{http.MethodGet, agentPath(p.ID, "stream"), ""},
	} {
		rec := e.json(t, c.method, c.path, c.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, ingin 503", c.method, c.path, rec.Code)
			continue
		}
		wantError(t, rec.Result(), "Asisten AI tidak aktif di server ini.")
	}

	// Proyek yang tidak ada tetap 404, juga saat asisten mati.
	for _, path := range []string{agentPath(99999, "state"), agentPath(99999, "messages")} {
		method := http.MethodGet
		if strings.HasSuffix(path, "messages") {
			method = http.MethodPost
		}
		rec := e.json(t, method, path, `{"teks":"halo"}`)
		wantStatus(t, rec, http.StatusNotFound)
		wantError(t, rec.Result(), "Proyek tidak ditemukan.")
	}

	var health map[string]any
	decode(t, e.json(t, http.MethodGet, "/api/health", ""), &health)
	if health["assistant_enabled"] != false {
		t.Errorf("health assistant_enabled = %v, ingin false", health["assistant_enabled"])
	}
}

func TestAgentMessageAndCancel(t *testing.T) {
	started := make(chan struct{})
	fake := &scriptAI{steps: []agentStep{blockAI(started)}}
	e := newEnv(t, 1<<20, withAgent(t, fake))
	p := e.createProject(t)

	var health map[string]any
	decode(t, e.json(t, http.MethodGet, "/api/health", ""), &health)
	if health["assistant_enabled"] != true {
		t.Errorf("health assistant_enabled = %v, ingin true", health["assistant_enabled"])
	}

	// Validasi teks.
	wantError(t, e.sendMessage(t, p.ID, `{"teks":"   "}`, http.StatusBadRequest).Result(), "Tulis pesan dulu.")
	e.sendMessage(t, p.ID, `{"teks":"halo","lain":1}`, http.StatusBadRequest)
	long := `{"teks":"` + strings.Repeat("a", 4001) + `"}`
	wantError(t, e.sendMessage(t, p.ID, long, http.StatusBadRequest).Result(), "Pesan terlalu panjang (maksimal 4000 karakter).")

	var msg messageResp
	decode(t, e.sendMessage(t, p.ID, `{"teks":"halo"}`, http.StatusAccepted), &msg)
	if msg.Run.ID == 0 || msg.Run.ProjectID != p.ID || msg.Run.Status != store.RunBerjalan || msg.MessageID == 0 {
		t.Fatalf("response pesan: %+v", msg)
	}
	if _, last, err := e.st.EventBounds(context.Background(), p.ID); err != nil || msg.LastSeq < 2 || msg.LastSeq > last {
		t.Fatalf("last_seq %d (event terakhir %d, %v)", msg.LastSeq, last, err)
	}
	waitClosed(t, started, "panggilan AI")

	// Satu giliran per proyek.
	wantError(t, e.sendMessage(t, p.ID, `{"teks":"lagi"}`, http.StatusConflict).Result(),
		"Asisten masih bekerja di proyek ini. Tunggu sampai selesai atau tekan Hentikan.")
	rec := e.json(t, http.MethodPost, agentPath(p.ID, "conversations"), "")
	wantStatus(t, rec, http.StatusConflict)
	wantError(t, rec.Result(), "Hentikan asisten dulu sebelum memulai percakapan baru.")

	st := e.agentState(t, p.ID)
	if !st.Enabled || st.AlasanMati != "" || st.Aktif == nil || st.Aktif.ID != msg.Run.ID || len(st.Giliran) != 1 {
		t.Fatalf("state saat berjalan: %+v", st)
	}
	st.wantFase(t, "berpikir")
	if st.LastSeq < msg.LastSeq {
		t.Fatalf("state last_seq %d < %d", st.LastSeq, msg.LastSeq)
	}

	// Validasi parameter state.
	for _, q := range []string{"giliran=0", "giliran=51", "giliran=x", "after=-1", "after=x"} {
		e.json(t, http.MethodGet, agentPath(p.ID, "state?"+q), "").Result()
		if rec := e.json(t, http.MethodGet, agentPath(p.ID, "state?"+q), ""); rec.Code != http.StatusBadRequest {
			t.Errorf("state?%s = %d, ingin 400", q, rec.Code)
		}
	}

	// Hentikan: giliran lain/tidak ada → 404; giliran berjalan → 200.
	rec = e.json(t, http.MethodPost, agentPath(p.ID, "runs/99999/cancel"), "")
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Giliran asisten tidak ditemukan.")
	other := e.createProject(t)
	rec = e.json(t, http.MethodPost, agentPath(other.ID, "runs/"+itoa(msg.Run.ID)+"/cancel"), "")
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Giliran asisten tidak ditemukan.")
	if run, _ := e.st.GetRun(context.Background(), msg.Run.ID); run.Status != store.RunBerjalan {
		t.Fatalf("hentikan dari proyek lain mengubah giliran: %s", run.Status)
	}

	rec = e.json(t, http.MethodPost, agentPath(p.ID, "runs/"+itoa(msg.Run.ID)+"/cancel"), "{}")
	wantStatus(t, rec, http.StatusOK)
	var cancelled struct{ Run store.AgentRun }
	decode(t, rec, &cancelled)
	if cancelled.Run.ID != msg.Run.ID {
		t.Fatalf("response hentikan: %+v", cancelled)
	}
	e.waitRunStatus(t, msg.Run.ID, store.RunDibatalkan)
	rec = e.json(t, http.MethodPost, agentPath(p.ID, "runs/"+itoa(msg.Run.ID)+"/cancel"), "")
	wantStatus(t, rec, http.StatusConflict)
	wantError(t, rec.Result(), "Asisten sudah selesai.")

	// Percakapan baru sesudah berhenti.
	rec = e.json(t, http.MethodPost, agentPath(p.ID, "conversations"), "")
	wantStatus(t, rec, http.StatusCreated)
	var conv struct {
		ConversationID int64 `json:"conversation_id"`
	}
	decode(t, rec, &conv)
	st = e.agentState(t, p.ID)
	if conv.ConversationID == 0 || st.ConversationID != conv.ConversationID || len(st.Giliran) != 0 || st.Aktif != nil {
		t.Fatalf("percakapan baru %d, state %+v", conv.ConversationID, st)
	}
	st.wantFase(t, "")
}

func TestAgentProposalFlow(t *testing.T) {
	ctx := context.Background()
	fake := &scriptAI{}
	e := newEnv(t, 1<<20, withAgent(t, fake))
	p := e.createProject(t)
	h1 := e.agentClip(t, p.ID, store.SegmentHook)
	other := e.createProject(t)

	run, eff := e.pendingProposal(t, fake, p.ID)

	// Pesan baru saat ada usulan menunggu → 409 dengan kode.
	rec := e.sendMessage(t, p.ID, `{"teks":"lanjut"}`, http.StatusConflict)
	var body map[string]string
	decode(t, rec, &body)
	if body["error"] != "Ada usulan menunggu jawaban." || body["kode"] != "usulan_menunggu" {
		t.Fatalf("409 usulan menunggu: %v", body)
	}

	answer := func(projectID, effID int64, body string) *httptest.ResponseRecorder {
		t.Helper()
		return e.json(t, http.MethodPost, agentPath(projectID, "effects/"+itoa(effID)+"/answer"), body)
	}
	rec = answer(p.ID, eff.ID, `{"keputusan":"ya"}`)
	wantStatus(t, rec, http.StatusBadRequest)
	wantError(t, rec.Result(), "Keputusan harus jalankan atau batal.")
	rec = answer(p.ID, 99999, `{"keputusan":"jalankan"}`)
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Usulan tidak ditemukan.")

	// Proyek lain tidak bisa menjawab atau menghentikan giliran proyek ini.
	rec = answer(other.ID, eff.ID, `{"keputusan":"jalankan"}`)
	wantStatus(t, rec, http.StatusNotFound)
	wantError(t, rec.Result(), "Usulan tidak ditemukan.")
	rec = e.json(t, http.MethodPost, agentPath(other.ID, "runs/"+itoa(run.ID)+"/cancel"), "")
	wantStatus(t, rec, http.StatusNotFound)
	if s := e.effectStatus(t, eff); s != store.EffectDiusulkan {
		t.Fatalf("usulan berubah oleh proyek lain: %s", s)
	}
	if r, _ := e.st.GetRun(ctx, run.ID); r.Status != store.RunMenunggu {
		t.Fatalf("giliran berubah oleh proyek lain: %s", r.Status)
	}

	st := e.agentState(t, p.ID)
	if len(st.Giliran) != 1 || len(st.Giliran[0].Usulan) != 1 || st.Giliran[0].Usulan[0].ID != eff.ID ||
		st.Giliran[0].Usulan[0].Status != store.EffectDiusulkan {
		t.Fatalf("state usulan: %+v", st.Giliran)
	}

	// Jalankan.
	rec = answer(p.ID, eff.ID, `{"keputusan":"jalankan"}`)
	wantStatus(t, rec, http.StatusOK)
	var ans struct{ Effect agent.EffectView }
	decode(t, rec, &ans)
	if ans.Effect.ID != eff.ID || ans.Effect.Status != store.EffectDisetujui || ans.Effect.Peringatan == nil {
		t.Fatalf("response jawab: %+v", ans.Effect)
	}
	e.waitRunStatus(t, run.ID, store.RunSelesai)
	if s := e.effectStatus(t, eff); s != store.EffectSelesai {
		t.Fatalf("usulan sesudah dijalankan: %s", s)
	}
	if c, _ := e.st.GetClip(ctx, h1.ID); c.Status != store.ClipQueued {
		t.Fatalf("klip harus antre normalisasi ulang: %s", c.Status)
	}
	rec = answer(p.ID, eff.ID, `{"keputusan":"batal"}`)
	wantStatus(t, rec, http.StatusConflict)
	wantError(t, rec.Result(), "Usulan ini sudah tidak berlaku.")
	e.finishAgentClips(t)

	// replace_pending: usulan lama dibatalkan, giliran baru dimulai.
	run2, eff2 := e.pendingProposal(t, fake, p.ID)
	var msg messageResp
	decode(t, e.sendMessage(t, p.ID, `{"teks":"tidak jadi","replace_pending":true}`, http.StatusAccepted), &msg)
	if s := e.effectStatus(t, eff2); s != store.EffectDibatalkan {
		t.Fatalf("usulan lama sesudah replace_pending: %s", s)
	}
	if r, _ := e.st.GetRun(ctx, run2.ID); r.Status != store.RunDibatalkan {
		t.Fatalf("giliran lama sesudah replace_pending: %s", r.Status)
	}
	e.waitRunStatus(t, msg.Run.ID, store.RunSelesai)

	// Hentikan giliran yang menunggu: usulannya ikut dibatalkan.
	run3, eff3 := e.pendingProposal(t, fake, p.ID)
	e.agentState(t, p.ID).wantFase(t, "menunggu")
	rec = e.json(t, http.MethodPost, agentPath(p.ID, "runs/"+itoa(run3.ID)+"/cancel"), "")
	wantStatus(t, rec, http.StatusOK)
	var cancelled struct{ Run store.AgentRun }
	decode(t, rec, &cancelled)
	if cancelled.Run.Status != store.RunDibatalkan || e.effectStatus(t, eff3) != store.EffectDibatalkan {
		t.Fatalf("hentikan giliran menunggu: run %s, usulan %s", cancelled.Run.Status, e.effectStatus(t, eff3))
	}
	rec = answer(p.ID, eff3.ID, `{"keputusan":"jalankan"}`)
	wantStatus(t, rec, http.StatusConflict)
	wantError(t, rec.Result(), "Usulan ini sudah tidak berlaku.")
}

func TestAgentTooMany(t *testing.T) {
	s1, s2 := make(chan struct{}), make(chan struct{})
	fake := &scriptAI{steps: []agentStep{blockAI(s1), blockAI(s2)}}
	e := newEnv(t, 1<<20, withAgent(t, fake)) // MaxRunning 2
	p1, p2, p3 := e.createProject(t), e.createProject(t), e.createProject(t)
	e.sendMessage(t, p1.ID, `{"teks":"satu"}`, http.StatusAccepted)
	waitClosed(t, s1, "panggilan AI pertama")
	e.sendMessage(t, p2.ID, `{"teks":"dua"}`, http.StatusAccepted)
	waitClosed(t, s2, "panggilan AI kedua")
	rec := e.sendMessage(t, p3.ID, `{"teks":"tiga"}`, http.StatusTooManyRequests)
	wantError(t, rec.Result(), "Asisten sedang bekerja di proyek lain. Coba lagi sebentar lagi.")
	if st := e.agentState(t, p3.ID); len(st.Giliran) != 0 {
		t.Fatalf("giliran dibuat walau ditolak 429: %+v", st.Giliran)
	}
}

func TestAgentDeleteProjectStopsRun(t *testing.T) {
	started := make(chan struct{})
	fake := &scriptAI{steps: []agentStep{blockAI(started)}}
	lim := agentTestLimits()
	lim.MaxRunning = 1
	e := newEnv(t, 1<<20, withAgentLimits(t, fake, lim))
	p, other := e.createProject(t), e.createProject(t)

	var msg messageResp
	decode(t, e.sendMessage(t, p.ID, `{"teks":"halo"}`, http.StatusAccepted), &msg)
	waitClosed(t, started, "panggilan AI")

	begin := time.Now()
	rec := e.json(t, http.MethodDelete, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusNoContent)
	if d := time.Since(begin); d > 6*time.Second {
		t.Fatalf("hapus proyek menunggu %v", d)
	}
	if _, err := e.st.GetRun(context.Background(), msg.Run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("giliran proyek yang dihapus: %v", err)
	}

	// Slot giliran dilepas: proyek lain bisa memakai asisten (MaxRunning 1).
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec := e.json(t, http.MethodPost, agentPath(other.ID, "messages"), `{"teks":"halo"}`)
		if rec.Code == http.StatusAccepted {
			var m messageResp
			decode(t, rec, &m)
			e.waitRunStatus(t, m.Run.ID, store.RunSelesai)
			break
		}
		if rec.Code != http.StatusTooManyRequests || time.Now().After(deadline) {
			t.Fatalf("pesan ke proyek lain: %d %s", rec.Code, rec.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgentStatePolling(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20) // polling tetap bisa dipakai saat asisten mati
	p := e.createProject(t)
	for i := 1; i <= 3; i++ {
		if _, err := e.st.AppendEvent(ctx, p.ID, nil, "narasi", []byte(fmt.Sprintf(`{"teks":"n%d"}`, i))); err != nil {
			t.Fatal(err)
		}
	}
	type poll struct {
		Events  []store.AgentEvent `json:"events"`
		LastSeq int64              `json:"last_seq"`
		Reset   bool               `json:"reset"`
	}
	get := func(after int64) (poll, string) {
		t.Helper()
		rec := e.json(t, http.MethodGet, agentPath(p.ID, "state?after="+itoa(after)), "")
		wantStatus(t, rec, http.StatusOK)
		raw := rec.Body.String()
		var v poll
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		return v, raw
	}
	seqs := func(evs []store.AgentEvent) []int64 {
		var out []int64
		for _, ev := range evs {
			out = append(out, ev.Seq)
		}
		return out
	}

	v, _ := get(0)
	if got := seqs(v.Events); fmt.Sprint(got) != "[1 2 3]" || v.LastSeq != 3 || v.Reset {
		t.Fatalf("after=0: %v last %d reset %v", got, v.LastSeq, v.Reset)
	}
	if v.Events[0].Type != "narasi" || string(v.Events[0].Payload) != `{"teks":"n1"}` {
		t.Fatalf("event: %+v", v.Events[0])
	}
	if v, _ = get(2); fmt.Sprint(seqs(v.Events)) != "[3]" {
		t.Fatalf("after=2: %v", seqs(v.Events))
	}
	if v, raw := get(3); len(v.Events) != 0 || !strings.Contains(raw, `"events":[]`) || v.Reset {
		t.Fatalf("after=3: %s", raw)
	}

	// Event lama dipangkas: klien yang tertinggal diminta memuat ulang.
	deleteEvents(t, e, p.ID, 2)
	if v, _ = get(0); !v.Reset || len(v.Events) != 0 || v.LastSeq != 3 {
		t.Fatalf("after=0 sesudah pemangkasan: %+v", v)
	}
	if v, _ = get(2); v.Reset || fmt.Sprint(seqs(v.Events)) != "[3]" {
		t.Fatalf("after=2 sesudah pemangkasan: %+v", v)
	}
}

// deleteEvents menghapus event proyek sampai seq upTo langsung di database,
// meniru pemangkasan event lama (store memangkas setiap 200 event).
func deleteEvents(t *testing.T, e *testEnv, projectID, upTo int64) {
	t.Helper()
	db, err := sql.Open("sqlite", e.layout.DB()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM agent_events WHERE project_id = ? AND seq <= ?`, projectID, upTo); err != nil {
		t.Fatal(err)
	}
}

// ---------- SSE ----------

type sseEvent struct {
	ID, Event, Data string
}

// sseConn adalah satu koneksi stream; event dibaca di goroutine.
type sseConn struct {
	res    *http.Response
	events chan sseEvent
	done   chan struct{} // ditutup saat stream berakhir
	stop   chan struct{} // ditutup oleh close
	once   sync.Once
	cancel context.CancelFunc
}

// newStreamServer menjalankan server HTTP sungguhan untuk tes stream.
// Didaftarkan lewat t.Cleanup sebelum stream dibuka, jadi semua stream
// sudah ditutup saat server dimatikan (Close menunggu request aktif).
func newStreamServer(t *testing.T, e *testEnv) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(e.h)
	t.Cleanup(ts.Close)
	return ts
}

// openStream membuka stream asisten. lastID "" berarti tanpa Last-Event-ID.
func openStream(t *testing.T, base string, projectID int64, query, lastID string) (*sseConn, *http.Response) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+agentPath(projectID, "stream")+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		cancel()
		return nil, res
	}
	c := &sseConn{res: res, events: make(chan sseEvent, 64), done: make(chan struct{}), stop: make(chan struct{}),
		cancel: cancel}
	go func() {
		defer close(c.done)
		sc := bufio.NewScanner(res.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				select {
				case c.events <- ev:
				case <-c.stop:
					return
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "id: "):
				ev.ID = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				ev.Event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.Data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	t.Cleanup(c.close)
	return c, res
}

func (c *sseConn) close() {
	c.once.Do(func() {
		close(c.stop)
		c.cancel()
		c.res.Body.Close()
	})
}

// next menunggu event berikutnya yang bukan ping.
func (c *sseConn) next(t *testing.T) sseEvent {
	t.Helper()
	for {
		select {
		case ev := <-c.events:
			if ev.Event == "ping" {
				continue
			}
			return ev
		case <-c.done:
			select {
			case ev := <-c.events:
				if ev.Event != "ping" {
					return ev
				}
				continue
			default:
			}
			t.Fatal("stream berakhir sebelum event datang")
		case <-time.After(5 * time.Second):
			t.Fatal("event tidak datang dalam 5 detik")
		}
	}
}

func (c *sseConn) waitEnd(t *testing.T) {
	t.Helper()
	waitClosed(t, c.done, "stream berakhir")
}

// appendEvent menambah event dan membangunkan stream, seperti Runner.emit.
func appendEvent(t *testing.T, e *testEnv, projectID int64, payload string) int64 {
	t.Helper()
	ev, err := e.st.AppendEvent(context.Background(), projectID, nil, "narasi", []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Agent.Hub().Notify(projectID)
	return ev.Seq
}

func wantSSE(t *testing.T, ev sseEvent, seq int64, payload string) {
	t.Helper()
	if ev.ID != itoa(seq) || ev.Event != "narasi" {
		t.Fatalf("event %+v, ingin id %d narasi", ev, seq)
	}
	var data store.AgentEvent
	if err := json.Unmarshal([]byte(ev.Data), &data); err != nil {
		t.Fatalf("data event bukan JSON: %q", ev.Data)
	}
	if data.Seq != seq || data.Type != "narasi" || string(data.Payload) != payload || data.CreatedAt == "" {
		t.Fatalf("data event %+v", data)
	}
}

func TestAgentStream(t *testing.T) {
	e := newEnv(t, 1<<20, withAgent(t, &scriptAI{}))
	ts := newStreamServer(t, e)
	p := e.createProject(t)
	appendEvent(t, e, p.ID, `{"teks":"satu"}`)
	appendEvent(t, e, p.ID, `{"teks":"dua"}`)

	// after=0: semua event lama berurutan, lalu event baru.
	c, res := openStream(t, ts.URL, p.ID, "?after=0", "")
	if c == nil {
		t.Fatalf("status stream %d", res.StatusCode)
	}
	for k, want := range map[string]string{
		"Content-Type":      "text/event-stream; charset=utf-8",
		"Cache-Control":     "no-cache, no-transform",
		"X-Accel-Buffering": "no",
	} {
		if got := res.Header.Get(k); got != want {
			t.Errorf("header %s = %q, ingin %q", k, got, want)
		}
	}
	wantSSE(t, c.next(t), 1, `{"teks":"satu"}`)
	wantSSE(t, c.next(t), 2, `{"teks":"dua"}`)
	appendEvent(t, e, p.ID, `{"teks":"tiga"}`)
	wantSSE(t, c.next(t), 3, `{"teks":"tiga"}`)

	// Last-Event-ID menang atas ?after: hanya event sesudahnya.
	c2, _ := openStream(t, ts.URL, p.ID, "?after=0", "2")
	wantSSE(t, c2.next(t), 3, `{"teks":"tiga"}`)

	// Tanpa titik mulai: mulai dari event terakhir saat ini.
	c3, _ := openStream(t, ts.URL, p.ID, "", "")
	appendEvent(t, e, p.ID, `{"teks":"empat"}`)
	wantSSE(t, c3.next(t), 4, `{"teks":"empat"}`)
	wantSSE(t, c.next(t), 4, `{"teks":"empat"}`)
	wantSSE(t, c2.next(t), 4, `{"teks":"empat"}`)

	// Last-Event-ID rusak → 400.
	c4, res := openStream(t, ts.URL, p.ID, "", "abc")
	if c4 != nil || res.StatusCode != http.StatusBadRequest {
		t.Fatalf("Last-Event-ID rusak: status %d", res.StatusCode)
	}
	wantError(t, res, "Last-Event-ID tidak valid.")
	res.Body.Close()

	// Server berhenti: semua stream berakhir.
	e.srv.Agent.Shutdown()
	c.waitEnd(t)
	c2.waitEnd(t)
	c3.waitEnd(t)
}

func TestAgentStreamPing(t *testing.T) {
	old := ssePingEvery
	ssePingEvery = 30 * time.Millisecond
	t.Cleanup(func() { ssePingEvery = old })

	e := newEnv(t, 1<<20, withAgent(t, &scriptAI{}))
	ts := newStreamServer(t, e)
	p := e.createProject(t)
	c, res := openStream(t, ts.URL, p.ID, "", "")
	if c == nil {
		t.Fatalf("status stream %d", res.StatusCode)
	}
	select {
	case ev := <-c.events:
		if ev.Event != "ping" || ev.Data != "{}" || ev.ID != "" {
			t.Fatalf("ping: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ping tidak datang")
	}
}

func TestAgentStreamResetAndLimit(t *testing.T) {
	e := newEnv(t, 1<<20, withAgent(t, &scriptAI{}))
	ts := newStreamServer(t, e)
	p, other := e.createProject(t), e.createProject(t)
	for i := 0; i < 3; i++ {
		appendEvent(t, e, p.ID, `{"teks":"x"}`)
	}
	deleteEvents(t, e, p.ID, 2)

	// Event sesudah after sudah dipangkas → event reset lalu stream ditutup.
	c, res := openStream(t, ts.URL, p.ID, "?after=0", "")
	if c == nil {
		t.Fatalf("status stream %d", res.StatusCode)
	}
	if ev := c.next(t); ev.Event != "reset" || ev.Data != "{}" || ev.ID != "" {
		t.Fatalf("event reset: %+v", ev)
	}
	c.waitEnd(t)
	// Tepat di batas (after = first-1) tidak reset.
	c, _ = openStream(t, ts.URL, p.ID, "?after=2", "")
	if ev := c.next(t); ev.ID != "3" {
		t.Fatalf("after=2: %+v", ev)
	}
	c.close()
	c.waitEnd(t)

	// Maksimal 4 stream per proyek; proyek lain tidak terpengaruh.
	var open []*sseConn
	for i := 0; i < sseMaxPerProject; i++ {
		c, res := openStream(t, ts.URL, p.ID, "", "")
		if c == nil {
			t.Fatalf("stream ke-%d: status %d", i+1, res.StatusCode)
		}
		open = append(open, c)
	}
	_, res = openStream(t, ts.URL, p.ID, "", "")
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream kelima: status %d, ingin 429", res.StatusCode)
	}
	wantError(t, res, "Terlalu banyak tab membuka asisten. Tutup salah satu tab.")
	res.Body.Close()
	if c, res := openStream(t, ts.URL, other.ID, "", ""); c == nil {
		t.Fatalf("stream proyek lain: status %d", res.StatusCode)
	}

	// Menutup satu tab membebaskan slotnya.
	open[0].close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, res := openStream(t, ts.URL, p.ID, "", "")
		if c != nil {
			break
		}
		res.Body.Close()
		if time.Now().After(deadline) {
			t.Fatalf("slot stream tidak dilepas: status %d", res.StatusCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
