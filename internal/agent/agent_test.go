package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

// ---------- palsu ----------

// step adalah satu jawaban AI palsu.
type step func(ctx context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error)

type fakeAI struct {
	t      *testing.T
	mu     sync.Mutex
	script []step
	msgs   [][]ai.AgentMessage
	tools  [][]ai.ToolDef
}

func (f *fakeAI) ChatTools(ctx context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error) {
	f.mu.Lock()
	i := len(f.msgs)
	f.msgs = append(f.msgs, msgs)
	f.tools = append(f.tools, tools)
	var s step
	if i < len(f.script) {
		s = f.script[i]
	}
	f.mu.Unlock()
	if s == nil {
		f.t.Errorf("skrip AI habis pada panggilan ke-%d", i+1)
		return ai.AgentReply{}, errors.New("skrip habis")
	}
	return s(ctx, msgs, tools)
}

func (f *fakeAI) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.msgs)
}

func (f *fakeAI) request(i int) ([]ai.AgentMessage, []ai.ToolDef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.msgs[i], f.tools[i]
}

func answer(text string) step {
	return func(context.Context, []ai.AgentMessage, []ai.ToolDef) (ai.AgentReply, error) {
		return ai.AgentReply{Content: text, FinishReason: "stop"}, nil
	}
}

var callSeq atomic.Int64

type tc struct{ name, args string }

func calls(cs ...tc) step {
	return func(context.Context, []ai.AgentMessage, []ai.ToolDef) (ai.AgentReply, error) {
		var out []ai.ToolCall
		for _, c := range cs {
			out = append(out, ai.ToolCall{ID: fmt.Sprintf("call_%d", callSeq.Add(1)), Name: c.name, Arguments: json.RawMessage(c.args)})
		}
		return ai.AgentReply{ToolCalls: out, FinishReason: "tool_calls"}, nil
	}
}

// blockUntilCancel menahan panggilan AI sampai context dibatalkan.
func blockUntilCancel(started chan<- struct{}) step {
	return func(ctx context.Context, _ []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
		close(started)
		<-ctx.Done()
		return ai.AgentReply{}, ctx.Err()
	}
}

type fakeQueue struct{ wakes atomic.Int64 }

func (q *fakeQueue) Wake()               { q.wakes.Add(1) }
func (q *fakeQueue) Paused() string      { return "" }
func (q *fakeQueue) ScorePaused() string { return "" }

type fakeEdges struct {
	n     atomic.Int64
	info  media.EdgeInfo
	quiet func(ctx context.Context, in string, spans []media.Window) ([]bool, error)
}

func (e *fakeEdges) EdgeTimes(context.Context, string, float64) (media.EdgeInfo, error) {
	e.n.Add(1)
	return e.info, nil
}

func (e *fakeEdges) QuietSpans(ctx context.Context, in string, spans []media.Window) ([]bool, error) {
	if e.quiet == nil {
		return make([]bool, len(spans)), nil
	}
	return e.quiet(ctx, in, spans)
}

type fakeRenderer struct {
	mu  sync.Mutex
	req []RenderRequest
	out RenderOutcome
	// write, bila diisi, dipanggil pada render sungguhan sesudah Check
	// lolos (meniru tahap tulis).
	write func(ctx context.Context) error
}

func (r *fakeRenderer) RenderCombos(ctx context.Context, _ int64, req RenderRequest) (RenderOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.req = append(r.req, req)
	if req.DryRun {
		return r.out, nil
	}
	if req.Check != nil {
		if err := req.Check(r.out); err != nil {
			return RenderOutcome{}, err
		}
	}
	if r.write != nil {
		if err := r.write(ctx); err != nil {
			return RenderOutcome{}, err
		}
	}
	return r.out, nil
}

// ---------- fixture ----------

type env struct {
	t      *testing.T
	ctx    context.Context
	st     *store.Store
	layout storage.Layout
	ai     *fakeAI
	queue  *fakeQueue
	edges  *fakeEdges
	rend   *fakeRenderer
	r      *Runner
	pid    int64
}

func testLimits() Limits {
	return Limits{
		MaxSteps: 8, MaxRounds: 10, MaxImages: 2, MaxRunning: 2, MaxProposals: 3,
		CallTimeout: 5 * time.Second, ToolTimeout: 5 * time.Second, TurnBudget: time.Minute,
		ClipWait: 0, HistoryMessages: 40, HistoryRunes: 48000, ResultRunes: 12000,
	}
}

func newEnv(t *testing.T, lim Limits, script ...step) *env {
	t.Helper()
	ctx := context.Background()
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	e := &env{
		t: t, ctx: ctx, st: st, layout: layout,
		ai:    &fakeAI{t: t, script: script},
		queue: &fakeQueue{}, edges: &fakeEdges{}, rend: &fakeRenderer{},
	}
	e.r = New(Deps{
		Store: st, AI: e.ai, Edges: e.edges, Layout: layout, Queue: e.queue,
		Renderer: e.rend, ScoreVersion: "v-test", RankVersion: "r-test",
		STTEnabled: true, Limits: lim,
	})
	t.Cleanup(func() {
		e.r.Shutdown()
		wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := e.r.Wait(wctx); err != nil {
			t.Errorf("Wait: %v", err)
		}
		st.Close()
	})
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Serum Glow", Width: 1080, Height: 1920, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	e.pid = p.ID
	return e
}

// addClip membuat klip siap pakai berdurasi dur detik.
func (e *env) addClip(seg store.Segment, dur float64) store.Clip {
	e.t.Helper()
	c, err := e.st.CreateClip(e.ctx, e.pid, seg, string(seg)+".mp4")
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.MarkClipUploaded(e.ctx, c.ID, 100, ""); err != nil {
		e.t.Fatal(err)
	}
	e.finishQueued(dur)
	path := e.layout.Clip(e.pid, c.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bukan video"), 0o644); err != nil {
		e.t.Fatal(err)
	}
	c, err = e.st.GetClip(e.ctx, c.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// finishQueued menyelesaikan semua klip yang antre.
func (e *env) finishQueued(dur float64) {
	e.t.Helper()
	for {
		c, ok, err := e.st.ClaimQueuedClip(e.ctx)
		if err != nil {
			e.t.Fatal(err)
		}
		if !ok {
			return
		}
		if _, err := e.st.FinishClip(e.ctx, c.ID, store.ClipMedia{
			DurationSec: dur, SrcDuration: dur, SrcWidth: 1080, SrcHeight: 1920, SrcFPS: 30, HasAudio: true,
		}); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) send(text string) store.RunStart {
	e.t.Helper()
	start, err := e.r.Send(e.ctx, e.pid, text, false)
	if err != nil {
		e.t.Fatalf("Send: %v", err)
	}
	return start
}

// waitRun menunggu giliran berstatus salah satu want.
func (e *env) waitRun(runID int64, want ...string) store.AgentRun {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var run store.AgentRun
	for time.Now().Before(deadline) {
		var err error
		run, err = e.st.GetRun(e.ctx, runID)
		if err != nil {
			e.t.Fatal(err)
		}
		for _, w := range want {
			if run.Status == w {
				return run
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("giliran %d berstatus %q (%s), ingin %v", runID, run.Status, run.Error, want)
	return run
}

// waitIdle menunggu semua goroutine giliran selesai.
func (e *env) waitIdle() {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		e.r.mu.Lock()
		n := len(e.r.runs)
		e.r.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("goroutine giliran belum selesai")
}

func (e *env) events() []store.AgentEvent {
	e.t.Helper()
	evs, err := e.st.EventsAfter(e.ctx, e.pid, 0, 10000)
	if err != nil {
		e.t.Fatal(err)
	}
	return evs
}

func (e *env) effects(runID int64) []store.AgentEffect {
	e.t.Helper()
	effs, err := e.st.RunEffects(e.ctx, runID)
	if err != nil {
		e.t.Fatal(err)
	}
	return effs
}

func (e *env) runMessages(runID int64) []store.AgentMessage {
	e.t.Helper()
	ms, err := e.st.RunMessages(e.ctx, runID)
	if err != nil {
		e.t.Fatal(err)
	}
	return ms
}

// toolResults mengembalikan isi pesan tool sebuah giliran, berurutan.
func (e *env) toolResults(runID int64) []string {
	var out []string
	for _, m := range e.runMessages(runID) {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

// checkPairs memastikan setiap tool_call diikuti hasil tool dengan id yang
// sama, dan tidak ada hasil tool yatim (K20).
func checkPairs(t *testing.T, msgs []ai.AgentMessage) {
	t.Helper()
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == "tool" {
			t.Fatalf("pesan tool yatim di indeks %d: %q", i, m.ToolCallID)
		}
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		for j, c := range m.ToolCalls {
			k := i + 1 + j
			if k >= len(msgs) || msgs[k].Role != "tool" || msgs[k].ToolCallID != c.ID {
				t.Fatalf("tool_call %s (%s) tanpa hasil yang berpasangan", c.ID, c.Name)
			}
		}
		i += len(m.ToolCalls)
	}
}

func lastToolContent(msgs []ai.AgentMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "tool" {
			return msgs[i].Content
		}
	}
	return ""
}

// ---------- tes ----------

func TestSendValidation(t *testing.T) {
	started := make(chan struct{})
	e := newEnv(t, testLimits(), blockUntilCancel(started))

	var te *TextError
	if _, err := e.r.Send(e.ctx, e.pid, "  \n\t ", false); !errors.As(err, &te) || te.Msg != "Tulis pesan dulu." {
		t.Fatalf("pesan kosong: %v", err)
	}
	if _, err := e.r.Send(e.ctx, e.pid, strings.Repeat("a", 4001), false); !errors.As(err, &te) || !strings.Contains(te.Msg, "4000") {
		t.Fatalf("pesan panjang: %v", err)
	}
	if _, err := e.r.Send(e.ctx, e.pid+999, "halo", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("proyek tidak ada: %v", err)
	}

	start := e.send("halo")
	<-started
	if _, err := e.r.Send(e.ctx, e.pid, "lagi", false); !errors.Is(err, ErrBusy) {
		t.Fatalf("giliran kedua: %v, ingin ErrBusy", err)
	}
	if _, err := e.r.Cancel(e.ctx, e.pid, start.Run.ID); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunDibatalkan)

	off := New(Deps{Store: e.st})
	if _, err := off.Send(e.ctx, e.pid, "halo", false); !errors.Is(err, ErrDisabled) {
		t.Fatalf("AI nil: %v, ingin ErrDisabled", err)
	}
}

func TestDirectAnswer(t *testing.T) {
	e := newEnv(t, testLimits(), answer("Halo, ada yang bisa dibantu?"))
	start := e.send("halo")
	run := e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
	if run.Rounds != 1 || run.Steps != 0 {
		t.Errorf("rounds %d steps %d", run.Rounds, run.Steps)
	}

	var types []string
	var fases []string
	for _, ev := range e.events() {
		types = append(types, ev.Type)
		if ev.Type == "run" {
			var p struct {
				Fase string     `json:"fase"`
				Run  runPayload `json:"run"`
			}
			json.Unmarshal(ev.Payload, &p)
			fases = append(fases, p.Fase+"/"+p.Run.Status)
		}
	}
	want := "pesan,run,run,jawaban,run"
	if got := strings.Join(types, ","); got != want {
		t.Errorf("urutan event %s, ingin %s", got, want)
	}
	if got := strings.Join(fases, ","); got != "/berjalan,berpikir/berjalan,/selesai" {
		t.Errorf("fase run %s", got)
	}

	ms := e.runMessages(start.Run.ID)
	last := ms[len(ms)-1]
	if last.Role != "assistant" || !last.Final || last.Content != "Halo, ada yang bisa dibantu?" {
		t.Errorf("pesan akhir %+v", last)
	}

	msgs, tools := e.ai.request(0)
	if msgs[0].Role != "system" || !strings.Contains(msgs[0].Content, "Serum Glow") {
		t.Errorf("pesan pertama harus system dengan blok keadaan")
	}
	if msgs[len(msgs)-1].Role != "user" || !strings.Contains(msgs[len(msgs)-1].Content, "halo") {
		t.Errorf("pesan terakhir harus pesan pengguna: %+v", msgs[len(msgs)-1])
	}
	if len(tools) != len(registry) {
		t.Errorf("alat dikirim %d, registry %d", len(tools), len(registry))
	}
}

func TestReadToolPairs(t *testing.T) {
	var checked atomic.Bool
	e := newEnv(t, testLimits(),
		calls(tc{"lihat_klip", `{"klip":"H1"}`}),
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			checkPairs(t, msgs[1:])
			if c := lastToolContent(msgs); !strings.Contains(c, "H1") {
				t.Errorf("hasil lihat_klip tidak memuat H1: %q", c)
			}
			checked.Store(true)
			return ai.AgentReply{Content: "H1 berdurasi 10 detik."}, nil
		})
	e.addClip(store.SegmentHook, 10)
	start := e.send("cek H1")
	e.waitRun(start.Run.ID, store.RunSelesai)
	if !checked.Load() {
		t.Fatal("ronde kedua tidak terjadi")
	}
	var statuses []string
	for _, ev := range e.events() {
		if ev.Type == "aktivitas" {
			var p struct{ Status, Tool string }
			json.Unmarshal(ev.Payload, &p)
			statuses = append(statuses, p.Tool+":"+p.Status)
		}
	}
	if got := strings.Join(statuses, ","); got != "lihat_klip:berjalan,lihat_klip:selesai" {
		t.Errorf("aktivitas %s", got)
	}
	run, _ := e.st.GetRun(e.ctx, start.Run.ID)
	if run.Steps != 1 || run.Rounds != 2 {
		t.Errorf("steps %d rounds %d", run.Steps, run.Rounds)
	}
}

func TestUnknownTool(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(tc{"hapus_semua", `{}`}),
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			if c := lastToolContent(msgs); !strings.Contains(c, "Alat tidak dikenal: hapus_semua") {
				t.Errorf("hasil alat tak dikenal: %q", c)
			}
			return ai.AgentReply{Content: "Maaf."}, nil
		})
	start := e.send("hapus")
	e.waitRun(start.Run.ID, store.RunSelesai)
}

func TestBadArgs(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(tc{"lihat_klip", `{"klip":"Z9"}`}, tc{"potong_klip", `{"klip":"H1","buang_awal":"abc"}`}, tc{"lihat_klip", `{"tidak_dikenal":1}`}),
		answer("Oke."))
	e.addClip(store.SegmentHook, 10)
	start := e.send("coba")
	e.waitRun(start.Run.ID, store.RunSelesai)
	res := e.toolResults(start.Run.ID)
	if len(res) != 3 {
		t.Fatalf("hasil tool %d: %q", len(res), res)
	}
	if !strings.Contains(res[0], "Z9") {
		t.Errorf("klip tak ada: %q", res[0])
	}
	if !strings.HasPrefix(res[1], "Argumen tidak valid: ") || !strings.Contains(res[1], "abc") {
		t.Errorf("angka salah: %q", res[1])
	}
	if res[2] == "" {
		t.Errorf("argumen tak dikenal harus memberi pesan")
	}
	if len(e.effects(start.Run.ID)) != 0 {
		t.Errorf("argumen salah tidak boleh membuat usulan")
	}
}

func TestGuardSameCall(t *testing.T) {
	end := 0.4
	e := newEnv(t, testLimits(),
		calls(tc{"periksa_tepi_klip", `{"klip":"H1"}`}),
		calls(tc{"periksa_tepi_klip", `{"klip": "H1"}`}),
		answer("Ada layar hitam di awal."))
	e.edges.info = media.EdgeInfo{BlackEnd: &end}
	e.addClip(store.SegmentHook, 10)
	start := e.send("cek tepi H1")
	e.waitRun(start.Run.ID, store.RunSelesai)
	if n := e.edges.n.Load(); n != 1 {
		t.Errorf("EdgeTimes dipanggil %d kali, ingin 1", n)
	}
	res := e.toolResults(start.Run.ID)
	if len(res) != 2 || !strings.Contains(res[1], "Hasil sama dengan langkah 1") {
		t.Errorf("hasil guard: %q", res)
	}
}

func TestStepLimit(t *testing.T) {
	lim := testLimits()
	lim.MaxSteps = 2
	e := newEnv(t, lim,
		calls(tc{"lihat_klip", `{"klip":"H1"}`}, tc{"lihat_klip", `{"klip":"B1"}`}, tc{"lihat_klip", `{"klip":"C1"}`}),
		func(_ context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error) {
			if tools != nil {
				t.Errorf("ronde paksa tidak boleh mengirim alat")
			}
			checkPairs(t, msgs[1:])
			return ai.AgentReply{Content: "Ringkasan."}, nil
		})
	e.addClip(store.SegmentHook, 10)
	e.addClip(store.SegmentBody, 10)
	e.addClip(store.SegmentCTA, 10)
	start := e.send("cek semua")
	run := e.waitRun(start.Run.ID, store.RunSelesai)
	res := e.toolResults(start.Run.ID)
	if len(res) != 3 || res[2] != "Dilewati: batas langkah tercapai." {
		t.Errorf("hasil: %q", res)
	}
	if run.Steps != 2 {
		t.Errorf("steps %d, ingin 2", run.Steps)
	}
}

func TestEmptyAnswer(t *testing.T) {
	e := newEnv(t, testLimits(), answer(""),
		func(_ context.Context, _ []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error) {
			if tools != nil {
				t.Errorf("ronde ulang setelah jawaban kosong harus tanpa alat")
			}
			return ai.AgentReply{Content: "  "}, nil
		})
	start := e.send("halo")
	run := e.waitRun(start.Run.ID, store.RunGagal)
	if run.Error != "AI tidak memberi jawaban." {
		t.Errorf("error %q", run.Error)
	}
}

func TestAIErrorFails(t *testing.T) {
	e := newEnv(t, testLimits(), func(context.Context, []ai.AgentMessage, []ai.ToolDef) (ai.AgentReply, error) {
		return ai.AgentReply{}, &ai.APIError{Status: 429, Message: "quota sk-rahasia123"}
	})
	start := e.send("halo")
	run := e.waitRun(start.Run.ID, store.RunGagal)
	if !strings.Contains(run.Error, "429") || strings.Contains(run.Error, "sk-rahasia") {
		t.Errorf("error %q", run.Error)
	}
}

func TestPesanRamah(t *testing.T) {
	lim := DefaultLimits
	cases := []struct {
		err    error
		budget bool
		want   string
	}{
		{&ai.APIError{Status: 401, Message: "bad key sk-abc"}, false, "Kunci API ditolak layanan AI."},
		{&ai.APIError{Status: 429, Message: "slow down"}, false, "Layanan AI sedang membatasi permintaan (429). Coba lagi beberapa menit lagi."},
		{&ai.APIError{Status: 502, Message: "upstream body"}, false, "Layanan AI sedang bermasalah (HTTP 502)."},
		{context.DeadlineExceeded, true, "Waktu giliran habis"},
		{context.DeadlineExceeded, false, "AI tidak menjawab dalam"},
		{fmt.Errorf("x: %w", ai.ErrBadAnswer), false, "Jawaban AI tidak bisa dibaca."},
		{errors.New("dial tcp 10.0.0.1: refused"), false, "Gagal menghubungi layanan AI."},
	}
	for _, c := range cases {
		got := pesanRamah(c.err, c.budget, lim)
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("pesanRamah(%v) = %q, ingin awalan %q", c.err, got, c.want)
		}
		for _, bad := range []string{"sk-", "upstream", "10.0.0.1", "slow down"} {
			if strings.Contains(got, bad) {
				t.Errorf("pesanRamah membocorkan %q: %q", bad, got)
			}
		}
	}
}

func TestApprovePotong(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(tc{"potong_klip", `{"klip":"H1","buang_awal":"1,5 dtk"}`}),
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			checkPairs(t, msgs[1:])
			if c := lastToolContent(msgs); !strings.Contains(c, "Perubahan tersimpan") {
				t.Errorf("hasil eksekusi: %q", c)
			}
			return ai.AgentReply{Content: "H1 sudah dipotong."}, nil
		})
	h1 := e.addClip(store.SegmentHook, 10)
	start := e.send("potong awal H1")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	effs := e.effects(start.Run.ID)
	if len(effs) != 1 || effs[0].Status != store.EffectDiusulkan || effs[0].Tool != "potong_klip" {
		t.Fatalf("usulan: %+v", effs)
	}
	if c, _ := e.st.GetClip(e.ctx, h1.ID); c.Status != "ready" {
		t.Fatalf("klip berubah sebelum disetujui: %s", c.Status)
	}
	if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
	effs = e.effects(start.Run.ID)
	if effs[0].Status != store.EffectSelesai {
		t.Errorf("status usulan %s (%s)", effs[0].Status, effs[0].Result)
	}
	c, _ := e.st.GetClip(e.ctx, h1.ID)
	if c.Status != "queued" {
		t.Errorf("klip harus antre normalisasi ulang, status %s", c.Status)
	}
	if e.queue.wakes.Load() == 0 {
		t.Errorf("worker tidak dibangunkan")
	}
	if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, true); !errors.Is(err, ErrNotPending) {
		t.Errorf("jawab dua kali: %v", err)
	}
}

func TestRejectThenRepeat(t *testing.T) {
	args := `{"klip":"H1","buang_akhir":2}`
	e := newEnv(t, testLimits(),
		calls(tc{"potong_klip", args}),
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			if c := lastToolContent(msgs); !strings.Contains(c, "Pengguna menolak usulan ini") {
				t.Errorf("hasil penolakan: %q", c)
			}
			// Argumen mentah berbeda, usulan hasil prepare sama.
			return calls(tc{"potong_klip", `{"klip":"h1","buang_akhir":"2,0 dtk"}`})(context.Background(), nil, nil)
		},
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			if c := lastToolContent(msgs); !strings.Contains(c, "sudah ditolak pengguna") {
				t.Errorf("usulan ulang harus ditolak: %q", c)
			}
			return ai.AgentReply{Content: "Baik, tidak jadi."}, nil
		})
	e.addClip(store.SegmentHook, 10)
	start := e.send("potong akhir H1")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	effs := e.effects(start.Run.ID)
	if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, false); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	effs = e.effects(start.Run.ID)
	if len(effs) != 1 || effs[0].Status != store.EffectDitolak {
		t.Errorf("usulan: %+v", effs)
	}
}

func TestProposalLimit(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(
			tc{"potong_klip", `{"klip":"H1","buang_awal":1}`},
			tc{"potong_klip", `{"klip":"B1","buang_awal":1}`},
			tc{"potong_klip", `{"klip":"C1","buang_awal":1}`},
			tc{"potong_klip", `{"klip":"H1","buang_akhir":1}`},
		))
	e.addClip(store.SegmentHook, 10)
	e.addClip(store.SegmentBody, 10)
	e.addClip(store.SegmentCTA, 10)
	start := e.send("potong semua")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	if n := len(e.effects(start.Run.ID)); n != 3 {
		t.Errorf("usulan %d, ingin 3", n)
	}
	res := e.toolResults(start.Run.ID)
	if len(res) != 1 || !strings.Contains(res[0], "Batas 3 usulan per giliran tercapai.") {
		t.Errorf("hasil: %q", res)
	}
	// Batalkan saat menunggu: semua usulan ikut batal.
	if _, err := e.r.Cancel(e.ctx, e.pid, start.Run.ID); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunDibatalkan)
	for _, eff := range e.effects(start.Run.ID) {
		if eff.Status != store.EffectDibatalkan {
			t.Errorf("usulan %d status %s", eff.ID, eff.Status)
		}
	}
}

func TestCancelRunning(t *testing.T) {
	started := make(chan struct{})
	e := newEnv(t, testLimits(), blockUntilCancel(started))
	start := e.send("halo")
	<-started
	if _, err := e.r.Cancel(e.ctx, e.pid+1, start.Run.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("batal proyek lain: %v", err)
	}
	if _, err := e.r.Cancel(e.ctx, e.pid, start.Run.ID); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunDibatalkan)
	e.waitIdle()
	// Giliran baru bisa dimulai lagi.
	e.ai.mu.Lock()
	e.ai.script = append(e.ai.script, answer("Ya."))
	e.ai.mu.Unlock()
	next := e.send("lanjut")
	e.waitRun(next.Run.ID, store.RunSelesai)
}

func TestAnswerOwnership(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}))
	e.addClip(store.SegmentHook, 10)
	start := e.send("potong")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	eff := e.effects(start.Run.ID)[0]
	if _, err := e.r.Answer(e.ctx, e.pid+1, eff.ID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("jawab dari proyek lain: %v", err)
	}
	if _, err := e.r.Answer(e.ctx, e.pid, 99999, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("usulan tak ada: %v", err)
	}
	if _, err := e.r.Send(e.ctx, e.pid, "lagi", false); !errors.Is(err, ErrPending) {
		t.Errorf("kirim saat usulan menunggu: %v", err)
	}
}

func TestShutdown(t *testing.T) {
	started := make(chan struct{})
	e := newEnv(t, testLimits(), blockUntilCancel(started))
	start := e.send("halo")
	<-started
	e.r.Shutdown()
	wctx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	if err := e.r.Wait(wctx); err != nil {
		t.Fatal(err)
	}
	run, _ := e.st.GetRun(e.ctx, start.Run.ID)
	if run.Status != store.RunGagal || run.Error != "Terputus karena server berhenti." {
		t.Errorf("giliran %s %q", run.Status, run.Error)
	}
	if _, err := e.r.Send(e.ctx, e.pid, "lagi", false); !errors.Is(err, ErrDisabled) {
		t.Errorf("Send setelah shutdown: %v", err)
	}
	select {
	case <-e.r.Hub().Closed():
	default:
		t.Error("hub belum ditutup")
	}
}

func TestBasisChanged(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}), answer("Klip berubah."))
	h1 := e.addClip(store.SegmentHook, 10)
	start := e.send("potong")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	// Pengguna mengubah klip lewat UI sebelum menyetujui.
	c, _ := e.st.GetClip(e.ctx, h1.ID)
	edit := store.ClipEdit{Start: c.EditStart, End: c.EditEnd, GainDB: 3}
	if _, _, err := e.st.SetClipEdit(e.ctx, h1.ID, edit, c.Basis()); err != nil {
		t.Fatal(err)
	}
	e.finishQueued(10)
	eff := e.effects(start.Run.ID)[0]
	if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	eff = e.effects(start.Run.ID)[0]
	if eff.Status != store.EffectGagal || !strings.Contains(eff.Result, "Klip berubah sejak usulan dibuat") {
		t.Errorf("usulan %s %q", eff.Status, eff.Result)
	}
}

func TestProjectDeleted(t *testing.T) {
	started := make(chan struct{})
	e := newEnv(t, testLimits(), blockUntilCancel(started))
	start := e.send("halo")
	<-started
	release := e.r.CancelProject(e.pid, 2*time.Second)
	defer release()
	if err := e.st.DeleteProject(e.ctx, e.pid); err != nil {
		t.Fatal(err)
	}
	e.waitIdle()
	if _, err := e.st.GetRun(e.ctx, start.Run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("giliran harus ikut terhapus: %v", err)
	}
}

func TestRenderDryRun(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"render_kombinasi", `{"kombinasi":["H1-B1-C1"]}`}))
	e.addClip(store.SegmentHook, 10)
	e.addClip(store.SegmentBody, 10)
	e.addClip(store.SegmentCTA, 10)
	e.rend.out = RenderOutcome{Total: 1, Combos: 1, Queued: 1, OrderHash: "abc"}
	start := e.send("render terbaik")
	run := e.waitRun(start.Run.ID, store.RunMenunggu, store.RunGagal)
	if run.Status != store.RunMenunggu {
		t.Fatalf("hasil: %q", e.toolResults(start.Run.ID))
	}
	e.rend.mu.Lock()
	reqs := append([]RenderRequest(nil), e.rend.req...)
	e.rend.mu.Unlock()
	if len(reqs) != 1 || !reqs[0].DryRun || len(reqs[0].Keys) != 1 {
		t.Fatalf("permintaan render: %+v", reqs)
	}
	effs := e.effects(start.Run.ID)
	if len(effs) != 1 || effs[0].Tool != "render_kombinasi" {
		t.Fatalf("usulan: %+v", effs)
	}
	st, err := LoadState(e.ctx, e.st, e.pid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), "basis") || strings.Contains(string(b), "order_hash") {
		t.Errorf("State membocorkan basis: %s", b)
	}
}

func TestRenderAfterClipEditSameTurn(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}, tc{"render_kombinasi", `{"kombinasi":"H1-B1-C1"}`}))
	e.addClip(store.SegmentHook, 10)
	e.addClip(store.SegmentBody, 10)
	e.addClip(store.SegmentCTA, 10)
	e.rend.out = RenderOutcome{Total: 1, Combos: 1, Queued: 1}
	start := e.send("potong lalu render")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	effs := e.effects(start.Run.ID)
	if len(effs) != 1 || effs[0].Tool != "potong_klip" {
		t.Fatalf("usulan: %+v", effs)
	}
	res := e.toolResults(start.Run.ID)
	if len(res) != 1 || !strings.HasPrefix(res[0], "Argumen tidak valid: Render setelah potongan selesai diproses.") {
		t.Errorf("render harus ditolak: %q", res)
	}
}

func TestLoadState(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(tc{"lihat_klip", `{"klip":"H1"}`}),
		answer("Selesai."))
	e.addClip(store.SegmentHook, 10)
	start := e.send("cek H1")
	e.waitRun(start.Run.ID, store.RunSelesai)

	// Giliran terputus: tool call tanpa hasil.
	conv, _ := e.st.ActiveConversation(e.ctx, e.pid)
	rs, err := e.st.CreateRun(e.ctx, e.pid, conv.ID, "kedua", false)
	if err != nil {
		t.Fatal(err)
	}
	rid := rs.Run.ID
	if _, err := e.st.AppendMessage(e.ctx, store.AgentMessage{
		ConversationID: conv.ID, RunID: &rid, Role: "assistant",
		ToolCalls: []store.AgentToolCall{{ID: "x1", Name: "lihat_klip", Arguments: json.RawMessage(`{"klip":"H1"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SetRunStatus(e.ctx, rid, []string{store.RunBerjalan}, store.RunGagal, "Terputus karena server berhenti."); err != nil {
		t.Fatal(err)
	}

	st, err := LoadState(e.ctx, e.st, e.pid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.Aktif != nil || len(st.Giliran) != 2 || st.LastSeq == 0 {
		t.Fatalf("state: %+v", st)
	}
	g := st.Giliran[0]
	if g.Pesan == nil || g.Pesan.Teks != "cek H1" || g.Jawaban == nil || g.Jawaban.Teks != "Selesai." {
		t.Errorf("giliran 1: %+v", g)
	}
	if len(g.Langkah) != 1 || g.Langkah[0].Tool != "lihat_klip" || g.Langkah[0].Status != "selesai" {
		t.Errorf("langkah 1: %+v", g.Langkah)
	}
	g2 := st.Giliran[1]
	if len(g2.Langkah) != 1 || g2.Langkah[0].Status != "terputus" {
		t.Errorf("langkah 2: %+v", g2.Langkah)
	}
	off, err := LoadState(e.ctx, e.st, e.pid, 0, false)
	if err != nil || off.Enabled || off.AlasanMati == "" {
		t.Errorf("state mati: %+v %v", off, err)
	}
}

func TestPromptSync(t *testing.T) {
	re := regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b`)
	seen := map[string]bool{}
	for _, m := range re.FindAllString(SystemPrompt, -1) {
		seen[m] = true
	}
	for name := range registry {
		if !seen[name] {
			t.Errorf("alat %s tidak disebut di SystemPrompt", name)
		}
	}
	for name := range seen {
		if registry[name] == nil && !promptWords[name] {
			t.Errorf("SystemPrompt menyebut %s yang bukan alat", name)
		}
	}
	snap := &snapshot{project: store.Project{ID: 1, Name: "Proyek <b>x</b>"}}
	block := stateBlock(snap)
	if strings.Contains(block, "<b>") || !strings.Contains(block, "‹b›") {
		t.Errorf("nama proyek harus disanitasi: %s", block)
	}
}

// promptWords adalah kata ber-garis-bawah di SystemPrompt yang bukan nama alat.
var promptWords = map[string]bool{
	"belum_dinilai": true, "tidak_dinilai": true, "tak_dinilai": true, "gagal_dinilai": true,
	"cek_dulu": true, "keadaan_proyek": true, "testimoni_rina": true,
	"buang_awal": true, "buang_akhir": true,
}

func TestSanitize(t *testing.T) {
	got := sanitize("a<data>b\x00c\x1bd\u0085e", 100)
	if got != "a‹data›bcde" {
		t.Errorf("sanitize: %q", got)
	}
	if n := len([]rune(sanitize(strings.Repeat("é", 50), 10))); n > 11 {
		t.Errorf("sanitize memotong ke %d rune", n)
	}
	// Karakter format tak terlihat (lebar-nol, pengendali arah, BOM) dibuang.
	hidden := "a\u200bb\u200cc\u200dd\u200ee\u200ff\u202ag\u202bh\u202ci\u202dj\u202ek" +
		"\u2060l\u2061m\u2062n\u2063o\u2064p\u2066q\u2067r\u2068s\u2069t\ufeffu\u061cv"
	if got := sanitize(hidden, 100); got != "abcdefghijklmnopqrstuv" {
		t.Errorf("sanitize format: %q", got)
	}
	if got := sanitize("H1\u202e4pm.exe", 100); got != "H14pm.exe" {
		t.Errorf("sanitize override arah: %q", got)
	}
	// Huruf non-Latin dan tanda baca biasa tidak tersentuh.
	if got := sanitize("ok — حسن · 日本", 100); got != "ok — حسن · 日本" {
		t.Errorf("sanitize teks biasa: %q", got)
	}
}

func TestFlexNum(t *testing.T) {
	cases := map[string]float64{`"0,5 dtk"`: 0.5, `1.25`: 1.25, `"−2 dB"`: -2, `"3s"`: 3}
	for in, want := range cases {
		var f flexNum
		if err := json.Unmarshal([]byte(in), &f); err != nil || !f.Set || f.V != want {
			t.Errorf("flexNum %s = %+v %v, ingin %v", in, f, err, want)
		}
	}
	var f flexNum
	if err := json.Unmarshal([]byte(`"abc"`), &f); err == nil {
		t.Error("abc harus gagal")
	}
}

type fakeStory struct {
	calls atomic.Int32
	fail  error
}

func (f *fakeStory) RankDrafts(_ context.Context, input string) ([]ai.DraftGrade, error) {
	f.calls.Add(1)
	if f.fail != nil {
		return nil, f.fail
	}
	var stories []struct {
		ID     int             `json:"id"`
		Scenes json.RawMessage `json:"segmen"`
	}
	if err := json.Unmarshal([]byte(input), &stories); err != nil {
		return nil, err
	}
	grades := make([]ai.DraftGrade, len(stories))
	for i, s := range stories {
		grades[i] = ai.DraftGrade{Index: s.ID, Reason: "Pesan utuh.", Aspects: map[string]*int{}}
		for _, k := range []string{"hook", "cerita", "visual", "retensi", "pesan", "sinkron", "cta", "potongan"} {
			n := 70
			grades[i].Aspects[k] = &n
		}
		if strings.Contains(string(s.Scenes), "panci") {
			grades[i].Arc = &ai.StoryArc{Issues: []ai.StoryIssue{{
				PairIssue: ai.PairIssue{Code: "janji_tak_terjawab", QuoteA: "kulit cerah tujuh hari"}, From: 1,
			}}}
		}
	}
	return grades, nil
}

func draftCall(name string, labels ...string) string {
	segs := make([]string, len(labels))
	for i, label := range labels {
		segs[i] = fmt.Sprintf(`{"klip":%q,"mulai":0}`, label)
	}
	return fmt.Sprintf(`{"nama":%q,"alasan":"uji susunan","segmen":[%s]}`, name, strings.Join(segs, ","))
}

func draftsCall(drafts ...string) tc {
	return tc{"susun_alternatif", `{"draf":[` + strings.Join(drafts, ",") + `]}`}
}

func reviewEnv(t *testing.T, lim Limits, script ...step) (*env, *fakeStory) {
	t.Helper()
	e, judge := newEnv(t, lim, script...), &fakeStory{}
	e.r.d.DraftRanker = judge
	for _, c := range []struct {
		seg  store.Segment
		text string
	}{
		{store.SegmentHook, "mau kulit cerah tujuh hari tanpa perih sama sekali"},
		{store.SegmentHook, "mau kulit cerah tujuh hari tanpa pedih sama sekali"},
		{store.SegmentBody, "panci anti lengket ini awet dipakai bertahun tahun"},
		{store.SegmentBody, "serum ini meratakan warna kulit sejak pemakaian pertama"},
	} {
		e.addClip(c.seg, 3)
		e.transcribe(subtitle.Segment{Start: 0.2, End: 2.8, Text: c.text})
	}
	return e, judge
}

func aiError(context.Context, []ai.AgentMessage, []ai.ToolDef) (ai.AgentReply, error) {
	return ai.AgentReply{}, &ai.APIError{Status: 503, Message: "mati"}
}

func TestHeldDraftShown(t *testing.T) {
	bad := tc{"susun_draf", draftCall("Draf", "H1", "B1")}
	same := draftsCall(draftCall("Versi A", "H1", "B2"), draftCall("Versi B", "H2", "B2"))
	look := func(clip string) tc { return tc{"lihat_klip", fmt.Sprintf(`{"klip":%q}`, clip)} }
	tight := reviewLimits()
	tight.MaxSteps = 3
	for name, tt := range map[string]struct {
		lim    Limits
		script []step
		warn   string
		detail string
		judged int32
		drafts int
	}{
		"AI mati":        {reviewLimits(), []step{calls(bad), aiError}, "Segmen 1: ", "Gambar sambungan belum diperiksa", 1, 1},
		"langkah habis":  {tight, []step{calls(bad), calls(look("H1"), look("B1"))}, "Segmen 1: ", "Gambar sambungan belum diperiksa", 1, 1},
		"jawaban kosong": {reviewLimits(), []step{calls(bad), answer("")}, "Segmen 1: ", "Gambar sambungan belum diperiksa", 1, 1},
		"versi mirip":    {reviewLimits(), []step{calls(same), aiError}, "Versi 1 dan 2 hampir sama", "Tinjauan AI tidak tersedia", 0, 2},
	} {
		t.Run(name, func(t *testing.T) {
			e, judge := reviewEnv(t, tt.lim, append(tt.script, answer("Draf tersimpan."))...)
			run := e.send("susun draf").Run.ID
			steps := e.waitRun(run, store.RunMenunggu).Steps
			e.waitIdle()
			effs := e.effects(run)
			if len(effs) != 1 || e.ai.calls() != len(tt.script) || steps > tt.lim.MaxSteps {
				t.Fatalf("%d kartu, %d panggilan AI, %d langkah", len(effs), e.ai.calls(), steps)
			}
			if got := strings.Join(effs[0].Warnings, "\n"); !strings.Contains(got, tt.warn) || !strings.Contains(effs[0].Detail, tt.detail) {
				t.Errorf("catatan = %q, rincian = %q", got, effs[0].Detail)
			}
			if n := judge.calls.Load(); n != tt.judged {
				t.Errorf("penilai dipanggil %d kali, ingin %d", n, tt.judged)
			}
			if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, true); err != nil {
				t.Fatal(err)
			}
			e.waitRun(run, store.RunSelesai)
			msgs, _ := e.ai.request(len(tt.script))
			checkPairs(t, msgs[1:])
			if saved, err := e.st.ListDrafts(e.ctx, e.pid); err != nil || len(saved) != tt.drafts {
				t.Errorf("draf tersimpan = %d, %v; ingin %d", len(saved), err, tt.drafts)
			}
		})
	}
}

func TestHeldDraftAfterCard(t *testing.T) {
	bad := tc{"susun_draf", draftCall("Draf", "H1", "B1")}
	same := draftsCall(draftCall("Versi A", "H1", "B2"), draftCall("Versi B", "H2", "B2"))
	cut := tc{"potong_klip", `{"klip":"H2","buang_awal":1}`}
	one := reviewLimits()
	one.MaxSteps = 4
	for name, tt := range map[string]struct {
		lim    Limits
		script []step
		allow  bool
		cards  []string
		warns  []string
		calls  int
	}{
		"draf lalu potong":       {reviewLimits(), []step{calls(bad, cut), aiError}, false, []string{"potong_klip", "susun_draf"}, []string{"Segmen 1: "}, 2},
		"potong lalu draf":       {reviewLimits(), []step{calls(cut, bad), aiError}, true, []string{"potong_klip", "susun_draf"}, []string{"Segmen 1: "}, 2},
		"potong di ronde lain":   {reviewLimits(), []step{calls(bad), calls(cut), aiError}, true, []string{"potong_klip", "susun_draf"}, []string{"Segmen 1: "}, 3},
		"langkah habis":          {one, []step{calls(bad), calls(tc{"lihat_klip", `{"klip":"H1"}`}, tc{"lihat_klip", `{"klip":"B1"}`}, cut)}, false, []string{"potong_klip", "susun_draf"}, []string{"Segmen 1: "}, 2},
		"dikirim ulang":          {reviewLimits(), []step{calls(bad, cut), calls(bad)}, false, []string{"potong_klip", "susun_draf"}, []string{"Segmen 1: "}, 2},
		"dua draf ditahan":       {reviewLimits(), []step{calls(same, bad, cut), aiError}, false, []string{"potong_klip", "susun_alternatif", "susun_draf"}, []string{"Versi 1 dan 2 hampir sama", "Segmen 1: "}, 2},
		"draf lain sudah tampil": {reviewLimits(), []step{calls(bad, tc{"susun_draf", draftCall("Draf", "H1", "B2")}), aiError}, false, []string{"susun_draf", "susun_draf"}, []string{"Segmen 1: "}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := reviewEnv(t, tt.lim, append(tt.script, answer("Selesai."))...)
			run := e.send("susun draf").Run.ID
			e.waitRun(run, store.RunMenunggu)
			e.waitIdle()
			effs := e.effects(run)
			if len(effs) != 1 {
				t.Fatalf("kartu pertama = %+v", effs)
			}
			if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, tt.allow); err != nil {
				t.Fatal(err)
			}
			e.waitRun(run, store.RunMenunggu)
			e.waitIdle()
			effs = e.effects(run)
			var tools []string
			for _, eff := range effs {
				tools = append(tools, eff.Tool)
			}
			if !slices.Equal(tools, tt.cards) || e.ai.calls() != tt.calls {
				t.Fatalf("kartu = %v setelah %d panggilan AI, ingin %v", tools, e.ai.calls(), tt.cards)
			}
			for i, want := range tt.warns {
				if got := strings.Join(effs[i+1].Warnings, "\n"); !strings.Contains(got, want) {
					t.Errorf("catatan kartu %d = %q, ingin %q", i+2, got, want)
				}
			}
			for _, eff := range effs[1:] {
				if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			e.waitRun(run, store.RunSelesai)
			msgs, _ := e.ai.request(tt.calls)
			checkPairs(t, msgs[1:])
		})
	}
}

func TestHeldDraftsInOneRound(t *testing.T) {
	a, b := tc{"susun_draf", draftCall("Draf A", "H1", "B1")}, tc{"susun_draf", draftCall("Draf B", "H2", "B1")}
	cut := func(label string) tc { return tc{"potong_klip", fmt.Sprintf(`{"klip":%q,"buang_awal":1}`, label)} }
	for name, tt := range map[string]struct {
		script []step
		held   int
		cards  [][]string
	}{
		"dua draf":       {[]step{calls(a, b), aiError}, 2, [][]string{{"susun_draf", "susun_draf"}}},
		"batas usulan":   {[]step{calls(a, cut("H1"), cut("H2"), cut("B2")), aiError}, 1, [][]string{{"potong_klip", "potong_klip"}, {"susun_draf"}}},
		"dua lalu batas": {[]step{calls(a, b, cut("H2"), cut("B2")), aiError}, 2, [][]string{{"potong_klip"}, {"susun_draf", "susun_draf"}}},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := reviewEnv(t, reviewLimits(), append(tt.script, answer("Selesai."))...)
			run := e.send("susun draf").Run.ID
			seen := 0
			for i, want := range tt.cards {
				e.waitRun(run, store.RunMenunggu)
				e.waitIdle()
				var tools []string
				effs := e.effects(run)[seen:]
				for _, eff := range effs {
					tools = append(tools, eff.Tool)
				}
				if !slices.Equal(tools, want) {
					t.Fatalf("kartu tahap %d = %v, ingin %v", i+1, tools, want)
				}
				seen += len(effs)
				for _, eff := range effs {
					if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			e.waitRun(run, store.RunSelesai)
			held := 0
			for _, text := range e.toolResults(run) {
				if strings.Contains(text, "Kartu belum ditampilkan") {
					held++
				}
			}
			if held != tt.held {
				t.Errorf("draf ditahan = %d, ingin %d", held, tt.held)
			}
			msgs, _ := e.ai.request(len(tt.script))
			checkPairs(t, msgs[1:])
		})
	}
}

func TestHeldDraftClipChanged(t *testing.T) {
	bad := tc{"susun_draf", draftCall("Draf", "H1", "B1")}
	for name, tt := range map[string]struct {
		label string
		cards int
	}{"klip draf dipotong": {"H1", 1}, "klip lain dipotong": {"H2", 2}} {
		t.Run(name, func(t *testing.T) {
			var e *env
			e, _ = reviewEnv(t, reviewLimits(), calls(bad, tc{"potong_klip", fmt.Sprintf(`{"klip":%q,"buang_awal":1}`, tt.label)}),
				func(ctx context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error) {
					e.finishQueued(2)
					return aiError(ctx, msgs, tools)
				})
			run := e.send("susun draf lalu potong").Run.ID
			e.waitRun(run, store.RunMenunggu)
			e.waitIdle()
			if _, err := e.r.Answer(e.ctx, e.pid, e.effects(run)[0].ID, true); err != nil {
				t.Fatal(err)
			}
			want := store.RunMenunggu
			if tt.cards == 1 {
				want = store.RunGagal
			}
			e.waitRun(run, want)
			e.waitIdle()
			if effs := e.effects(run); len(effs) != tt.cards {
				t.Errorf("%d kartu, ingin %d", len(effs), tt.cards)
			}
			stale := slices.ContainsFunc(e.toolResults(run), func(text string) bool { return strings.Contains(text, "berubah sejak susunannya ditinjau") })
			if stale != (tt.cards == 1) {
				t.Errorf("keterangan klip berubah = %v", stale)
			}
		})
	}
}

func TestHeldDraftReplaced(t *testing.T) {
	bad, good := tc{"susun_draf", draftCall("Draf", "H1", "B1")}, tc{"susun_draf", draftCall("Draf", "H1", "B2")}
	e, _ := reviewEnv(t, reviewLimits(), calls(bad), calls(good), aiError)
	run := e.send("susun draf").Run.ID
	e.waitRun(run, store.RunMenunggu)
	e.waitIdle()
	if _, err := e.r.Answer(e.ctx, e.pid, e.effects(run)[0].ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(run, store.RunGagal)
	if effs := e.effects(run); len(effs) != 1 {
		t.Errorf("draf yang sudah diperbaiki tidak boleh tampil lagi, ada %d kartu", len(effs))
	}
}

func TestHeldDraftDropped(t *testing.T) {
	e, _ := reviewEnv(t, reviewLimits(), calls(tc{"susun_draf", draftCall("Draf", "H1", "B1")}), answer("Bahan belum cocok."))
	run := e.send("susun draf").Run.ID
	e.waitRun(run, store.RunSelesai)
	if effs := e.effects(run); len(effs) != 0 {
		t.Errorf("jawaban AI menggantikan draf yang ditahan, tetapi ada %d kartu", len(effs))
	}
}

func TestReviewFindings(t *testing.T) {
	n := func(v int) *int { return &v }
	weak := joinFindings(score.DraftRank{Joins: []score.DraftJoin{
		{After: 1, Score: n(35), Reason: "a"}, {After: 2, Score: n(80), Reason: "b"}, {After: 3, Score: n(10), Reason: "c"}, {After: 4},
	}})
	if len(weak) != 2 || !strings.HasPrefix(weak[0], "Gambar sambungan 3 ke 4 dinilai 10/100") {
		t.Errorf("temuan sambungan = %q", weak)
	}
	got := listFindings([][]string{{"1", "2", "3", "4", "5"}, {"6"}})
	if want := []string{"Versi 1: 1", "Versi 1: 2", "Versi 1: 3 Ada 2 temuan lain.", "Versi 2: 6"}; !slices.Equal(got, want) {
		t.Errorf("daftar temuan = %q, ingin %q", got, want)
	}
	clip := store.Clip{ID: 1, Label: "H1", DurationSec: 3, HasAudio: true, TranscriptStatus: store.TranscriptDone,
		TranscriptSegments: []subtitle.Segment{{Start: 0.2, End: 3.6, Text: "ucapan"}}}
	for out, cut := range map[int]bool{90: false, 60: true} {
		d := store.Draft{Segments: []store.DraftSegment{{ClipID: 1, OutFrame: out, Volume: 100}}}
		if got := cutSpeech(d, 30, map[int64]store.Clip{1: clip}); (len(got) == 1) != cut || cut && !strings.Contains(got[0], "0.20–3.00") {
			t.Errorf("potongan di frame %d = %q", out, got)
		}
	}
}

func reviewLimits() Limits {
	lim := testLimits()
	lim.TurnBudget = 4 * time.Minute
	return lim
}

func TestAlternativesHoldSimilar(t *testing.T) {
	same := draftsCall(draftCall("Versi A", "H1", "B2"), draftCall("Versi B", "H2", "B2"))
	twins := "Versi 1 dan 2 hampir sama karena hanya menukar klip mirip atau menggeser sedikit potongan."
	poor := draftsCall(draftCall("Versi A", "H1", "B1"), draftCall("Versi B", "H2", "B1"))
	for name, tt := range map[string]struct {
		first  tc
		second tc
		want   []string
		judged int32
	}{
		"dikirim ulang":        {same, same, []string{twins}, 1},
		"mirip dan bermasalah": {poor, poor, []string{twins, "Versi 1: Segmen 1", "Versi 2: Segmen 1"}, 1},
		"diganti":              {same, draftsCall(draftCall("Versi A", "H1", "B2"), draftCall("Versi B", "B2", "H1")), nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var judge *fakeStory
			e, f := reviewEnv(t, reviewLimits(), calls(tt.first),
				func(ctx context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error) {
					if c := lastToolContent(msgs); !strings.Contains(c, "Versi 1 dan 2 hampir sama") || !strings.Contains(c, "Kartu belum ditampilkan") {
						t.Errorf("versi kembar harus ditahan: %q", c)
					}
					if n := judge.calls.Load(); n != 0 {
						t.Errorf("versi kembar sudah dinilai %d kali sebelum diperbaiki", n)
					}
					return calls(tt.second)(ctx, msgs, tools)
				})
			judge = f
			run := e.send("buat dua versi").Run.ID
			e.waitRun(run, store.RunMenunggu)
			effs := e.effects(run)
			if len(effs) != 1 || !slices.EqualFunc(effs[0].Warnings, tt.want, strings.HasPrefix) {
				t.Fatalf("kartu = %+v, ingin catatan %q", effs, tt.want)
			}
			if n := judge.calls.Load(); n != tt.judged {
				t.Errorf("penilai dipanggil %d kali, ingin %d", n, tt.judged)
			}
		})
	}
}

func TestDraftSelfReview(t *testing.T) {
	bad, good := tc{"susun_draf", draftCall("Draf", "H1", "B1")}, tc{"susun_draf", draftCall("Draf", "H1", "B2")}
	chopped := tc{"susun_draf", `{"nama":"Draf","alasan":"uji susunan","segmen":[{"klip":"H1","mulai":0,"selesai":1.5},{"klip":"B2","mulai":0}]}`}
	short, single := testLimits(), reviewLimits()
	single.MaxProposals = 1
	for name, tt := range map[string]struct {
		lim    Limits
		steps  [][]tc
		setup  func(*env, *fakeStory)
		held   string
		warn   string
		detail string
		judged int32
	}{
		"diperbaiki":         {lim: reviewLimits(), steps: [][]tc{{bad}, {good}}, held: "Segmen 1: ", judged: 2},
		"dikirim ulang":      {lim: reviewLimits(), steps: [][]tc{{bad}, {bad}}, held: "Segmen 1: ", warn: "Segmen 1: ", judged: 1},
		"susunan baik":       {lim: reviewLimits(), steps: [][]tc{{good}}, judged: 1},
		"dua versi":          {lim: reviewLimits(), steps: [][]tc{{draftsCall(draftCall("A", "H1", "B2"), draftCall("B", "H1", "B1"))}, {good}}, held: "Versi 2: Segmen 1: ", judged: 2},
		"penilai gagal":      {lim: reviewLimits(), steps: [][]tc{{good}}, setup: func(_ *env, f *fakeStory) { f.fail = errors.New("mati") }, detail: "Tinjauan AI tidak tersedia", judged: 1},
		"tanpa penilai":      {lim: reviewLimits(), steps: [][]tc{{chopped}, {chopped}}, setup: func(e *env, _ *fakeStory) { e.r.d.DraftRanker = nil }, held: "berakhir di tengah ucapan", warn: "berakhir di tengah ucapan"},
		"waktu hampir habis": {lim: short, steps: [][]tc{{bad}}, detail: "Tinjauan AI dilewati"},
		"batas usulan":       {lim: single, steps: [][]tc{{good, bad}}, judged: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var script []step
			for i, cs := range tt.steps {
				script = append(script, func(ctx context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error) {
					if c := lastToolContent(msgs); i > 0 && (!strings.Contains(c, tt.held) || !strings.Contains(c, "Kartu belum ditampilkan") || !strings.Contains(c, "temuan tinjauan")) {
						t.Errorf("hasil tinjauan = %q, ingin memuat %q", c, tt.held)
					}
					return calls(cs...)(ctx, msgs, tools)
				})
			}
			e, judge := reviewEnv(t, tt.lim, script...)
			if tt.setup != nil {
				tt.setup(e, judge)
			}
			run := e.send("susun draf").Run.ID
			e.waitRun(run, store.RunMenunggu)
			effs := e.effects(run)
			if len(effs) != 1 || e.ai.calls() != len(tt.steps) {
				t.Fatalf("%d kartu setelah %d langkah: %+v", len(effs), e.ai.calls(), effs)
			}
			if got := strings.Join(effs[0].Warnings, "\n"); (tt.warn == "") != (got == "") || !strings.Contains(got, tt.warn) {
				t.Errorf("catatan kartu = %q, ingin %q", got, tt.warn)
			}
			if tt.detail != "" && !strings.Contains(effs[0].Detail, tt.detail) || tt.detail == "" && strings.Contains(effs[0].Detail, "Tinjauan AI") {
				t.Errorf("rincian kartu = %q, ingin %q", effs[0].Detail, tt.detail)
			}
			if n := judge.calls.Load(); n != tt.judged {
				t.Errorf("penilai dipanggil %d kali, ingin %d", n, tt.judged)
			}
		})
	}
}
