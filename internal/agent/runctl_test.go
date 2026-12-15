package agent

// Tes kontrol giliran: hentikan, jawab, hapus proyek, dan galat saat aksi
// dijalankan. Fokusnya tidak ada giliran yatim (berjalan tanpa goroutine)
// dan Hentikan yang dijawab berhasil benar-benar menghentikan giliran.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

// renderEnv menyiapkan usulan render_kombinasi H1-B1-C1 yang menunggu
// jawaban. write dipanggil saat render sungguhan.
func renderEnv(t *testing.T, write func(ctx context.Context, e *env, clips [3]store.Clip) error) (*env, store.RunStart, store.AgentEffect) {
	t.Helper()
	e := newEnv(t, testLimits(), calls(tc{"render_kombinasi", `{"kombinasi":["H1-B1-C1"]}`}), answer("Render gagal."))
	clips := [3]store.Clip{
		e.addClip(store.SegmentHook, 10),
		e.addClip(store.SegmentBody, 10),
		e.addClip(store.SegmentCTA, 10),
	}
	e.rend.out = RenderOutcome{Total: 1, Combos: 1, Queued: 1, OrderHash: "abc"}
	e.rend.write = func(ctx context.Context) error { return write(ctx, e, clips) }
	start := e.send("render")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	return e, start, e.effects(start.Run.ID)[0]
}

// Galat store.ErrNotFound dari aksi (misalnya data hilang di tengah render)
// bukan berarti giliran terhapus: giliran harus tetap ditutup, bukan
// ditinggal berjalan tanpa goroutine.
func TestExecuteNotFoundKeepsRun(t *testing.T) {
	e, start, eff := renderEnv(t, func(context.Context, *env, [3]store.Clip) error {
		return fmt.Errorf("menyimpan output: %w", store.ErrNotFound)
	})
	if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai, store.RunGagal)
	e.waitIdle()
	eff = e.effects(start.Run.ID)[0]
	if eff.Status != store.EffectGagal || !strings.HasPrefix(eff.Result, "Aksi gagal:") {
		t.Errorf("usulan %s %q", eff.Status, eff.Result)
	}
	if _, err := e.r.Send(e.ctx, e.pid, "lagi", false); errors.Is(err, ErrBusy) {
		t.Errorf("giliran yatim memblokir pesan baru: %v", err)
	}
}

// Klip dihapus di tengah render (galat FOREIGN KEY): usulan gagal dengan
// pesan yang jelas dan giliran berlanjut sampai selesai.
func TestRenderClipDeletedMidway(t *testing.T) {
	e, start, eff := renderEnv(t, func(ctx context.Context, e *env, c [3]store.Clip) error {
		if err := e.st.DeleteClip(ctx, c[1].ID); err != nil {
			return err
		}
		_, err := e.st.UpsertOutput(ctx, store.NewOutput{
			ProjectID: e.pid, HookClipID: &c[0].ID, BodyClipID: &c[1].ID, CTAClipID: &c[2].ID,
			ComboKey: "x", Label: "H1-B1-C1",
		})
		if err == nil {
			return errors.New("UpsertOutput seharusnya gagal")
		}
		return err
	})
	if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
	eff = e.effects(start.Run.ID)[0]
	if eff.Status != store.EffectGagal || !strings.Contains(eff.Result, "Klip berubah saat render diproses") {
		t.Errorf("usulan %s %q", eff.Status, eff.Result)
	}
}

// Check menolak render bila basis usulan berubah; tidak ada yang ditulis.
func TestRenderCheckStale(t *testing.T) {
	var wrote atomic.Bool
	e, start, eff := renderEnv(t, func(context.Context, *env, [3]store.Clip) error {
		wrote.Store(true)
		return nil
	})
	e.rend.mu.Lock()
	e.rend.out.Rerender = 1
	e.rend.mu.Unlock()
	if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	eff = e.effects(start.Run.ID)[0]
	if eff.Status != store.EffectGagal || !strings.Contains(eff.Result, "dirender ulang bertambah") {
		t.Errorf("usulan %s %q", eff.Status, eff.Result)
	}
	if wrote.Load() {
		t.Error("render tetap menulis walau basis berubah")
	}
}

// Hentikan giliran berjalan menunggu goroutine berhenti: status yang
// dikembalikan sudah final.
func TestCancelReturnsFinal(t *testing.T) {
	started := make(chan struct{})
	e := newEnv(t, testLimits(), blockUntilCancel(started))
	start := e.send("halo")
	<-started
	run, err := e.r.Cancel(e.ctx, e.pid, start.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunDibatalkan {
		t.Errorf("status kembalian %s", run.Status)
	}
	if db, _ := e.st.GetRun(e.ctx, start.Run.ID); db.Status != store.RunDibatalkan {
		t.Errorf("status database %s", db.Status)
	}
	if _, err := e.r.Cancel(e.ctx, e.pid, start.Run.ID); !errors.Is(err, ErrNotPending) {
		t.Errorf("hentikan kedua: %v", err)
	}
}

// Giliran berjalan tanpa goroutine (yatim) bisa dihentikan.
func TestCancelOrphanRun(t *testing.T) {
	e := newEnv(t, testLimits(), answer("Ya."))
	conv, err := e.st.ActiveConversation(e.ctx, e.pid)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := e.st.CreateRun(e.ctx, e.pid, conv.ID, "yatim", false)
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.r.Cancel(e.ctx, e.pid, rs.Run.ID)
	if err != nil || run.Status != store.RunDibatalkan {
		t.Fatalf("hentikan giliran yatim: %s %v", run.Status, err)
	}
	next := e.send("lanjut")
	e.waitRun(next.Run.ID, store.RunSelesai)
}

// Klien putus (ctx batal) sesudah jawaban tersimpan: giliran tetap
// dilanjutkan, bukan ditinggal menunggu/berjalan tanpa goroutine.
func TestAnswerClientGone(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}), answer("Selesai."))
	e.addClip(store.SegmentHook, 10)
	start := e.send("potong")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	eff := e.effects(start.Run.ID)[0]

	st2, err := store.Open(e.ctx, e.layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	ctx := &answeredCtx{Context: context.Background(), st: st2, effID: eff.ID, done: make(chan struct{})}
	close(ctx.done)
	if _, err := e.r.Answer(ctx, e.pid, eff.ID, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("context belum batal sesudah jawaban tersimpan; tes tidak menguji apa-apa")
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
}

// answeredCtx berlaku batal begitu usulan effID tidak lagi diusulkan
// (meniru klien yang putus tepat sesudah jawaban tersimpan). Status dibaca
// lewat store kedua.
type answeredCtx struct {
	context.Context
	st      *store.Store
	effID   int64
	done    chan struct{}
	flipped atomic.Bool
}

func (c *answeredCtx) gone() bool {
	if c.flipped.Load() {
		return true
	}
	if eff, err := c.st.GetEffect(context.Background(), c.effID); err == nil && eff.Status != store.EffectDiusulkan {
		c.flipped.Store(true)
		return true
	}
	return false
}

func (c *answeredCtx) Done() <-chan struct{} {
	if c.gone() {
		return c.done
	}
	return nil
}

func (c *answeredCtx) Err() error {
	if c.gone() {
		return context.Canceled
	}
	return nil
}

// Selama proyek dihapus, jawaban usulan, pesan baru, dan percakapan baru
// ditolak; sesudah dilepas semuanya normal kembali.
func TestCancelProjectBlocksAnswer(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}), answer("Selesai."))
	e.addClip(store.SegmentHook, 10)
	start := e.send("potong")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	eff := e.effects(start.Run.ID)[0]

	release := e.r.CancelProject(e.pid, time.Second)
	if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("jawab saat proyek dihapus: %v", err)
	}
	if _, err := e.r.Send(e.ctx, e.pid, "lagi", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("kirim saat proyek dihapus: %v", err)
	}
	if _, err := e.r.NewConversation(e.ctx, e.pid); !errors.Is(err, ErrNotFound) {
		t.Errorf("percakapan baru saat proyek dihapus: %v", err)
	}
	if run, _ := e.st.GetRun(e.ctx, start.Run.ID); run.Status != store.RunMenunggu {
		t.Errorf("giliran berubah jadi %s", run.Status)
	}
	if got := e.effects(start.Run.ID)[0]; got.Status != store.EffectDiusulkan {
		t.Errorf("usulan berubah jadi %s", got.Status)
	}
	release()
	release() // aman dipanggil dua kali

	if _, err := e.r.Answer(e.ctx, e.pid, eff.ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.r.mu.Lock()
	n := len(e.r.deleting)
	e.r.mu.Unlock()
	if n != 0 {
		t.Errorf("penanda hapus tertinggal: %d", n)
	}
}

// Penghapusan proyek gagal sesudah CancelProject: giliran yang dihentikan
// tidak boleh tertinggal berjalan.
func TestCancelProjectDeleteFails(t *testing.T) {
	started := make(chan struct{})
	e := newEnv(t, testLimits(), blockUntilCancel(started), answer("Ya."))
	start := e.send("halo")
	<-started
	release := e.r.CancelProject(e.pid, 2*time.Second)
	release() // DeleteProject gagal: proyek tetap ada
	e.waitIdle()
	run, _ := e.st.GetRun(e.ctx, start.Run.ID)
	if run.Status != store.RunDibatalkan {
		t.Fatalf("giliran %s, ingin dibatalkan", run.Status)
	}
	next := e.send("lanjut")
	e.waitRun(next.Run.ID, store.RunSelesai)
}

// blockStep menahan panggilan AI sampai context-nya dibatalkan.
func blockStep(ctx context.Context, _ []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
	<-ctx.Done()
	return ai.AgentReply{}, ctx.Err()
}

// cancelWhen memanggil Cancel begitu ready(run) benar untuk giliran aktif
// proyek. Mengembalikan id giliran (0 bila tidak pernah siap) dan hasil
// Cancel.
func (e *env) cancelWhen(ready func(store.AgentRun) bool) (int64, store.AgentRun, error) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ar, err := e.st.ActiveRun(e.ctx, e.pid)
		if err != nil || ar == nil || !ready(*ar) {
			continue
		}
		run, err := e.r.Cancel(e.ctx, e.pid, ar.ID)
		return ar.ID, run, err
	}
	return 0, store.AgentRun{}, nil
}

// Hentikan yang dijawab berhasil wajib berakhir dibatalkan, di jendela mana
// pun ia datang: tepat sesudah giliran dibuat, saat usulan baru disimpan,
// atau bersamaan dengan jawaban usulan.
func TestCancelRaces(t *testing.T) {
	check := func(t *testing.T, e *env, runID int64, run store.AgentRun, err error) {
		t.Helper()
		e.waitIdle()
		final, gerr := e.st.GetRun(e.ctx, runID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		switch {
		case err == nil && final.Status != store.RunDibatalkan:
			t.Fatalf("Hentikan berhasil (%s) tetapi giliran berakhir %s", run.Status, final.Status)
		case err != nil && !errors.Is(err, ErrNotPending):
			t.Fatalf("Hentikan: %v", err)
		case final.Status == store.RunBerjalan || final.Status == store.RunMenunggu:
			t.Fatalf("giliran tertinggal %s", final.Status)
		}
	}

	t.Run("sesudah_dibuat", func(t *testing.T) {
		for i := 0; i < 15; i++ {
			e := newEnv(t, testLimits(), blockStep)
			var wg sync.WaitGroup
			var runID int64
			var run store.AgentRun
			var err error
			wg.Add(1)
			go func() {
				defer wg.Done()
				runID, run, err = e.cancelWhen(func(store.AgentRun) bool { return true })
			}()
			e.send("halo")
			wg.Wait()
			if runID == 0 {
				t.Fatal("giliran aktif tidak terlihat")
			}
			check(t, e, runID, run, err)
		}
	})

	t.Run("saat_usulan", func(t *testing.T) {
		for i := 0; i < 15; i++ {
			e := newEnv(t, testLimits(), calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}))
			e.addClip(store.SegmentHook, 10)
			var wg sync.WaitGroup
			var runID int64
			var run store.AgentRun
			var err error
			wg.Add(1)
			go func() {
				defer wg.Done()
				runID, run, err = e.cancelWhen(func(r store.AgentRun) bool {
					effs, _ := e.st.RunEffects(e.ctx, r.ID)
					return len(effs) > 0
				})
			}()
			e.send("potong")
			wg.Wait()
			if runID == 0 {
				t.Fatal("usulan tidak terlihat")
			}
			check(t, e, runID, run, err)
		}
	})

	t.Run("bersama_jawaban", func(t *testing.T) {
		for i := 0; i < 15; i++ {
			e := newEnv(t, testLimits(), calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}), answer("Selesai."))
			e.addClip(store.SegmentHook, 10)
			start := e.send("potong")
			e.waitRun(start.Run.ID, store.RunMenunggu)
			e.waitIdle()
			eff := e.effects(start.Run.ID)[0]
			var wg sync.WaitGroup
			var run store.AgentRun
			var err, aerr error
			wg.Add(2)
			go func() { defer wg.Done(); _, aerr = e.r.Answer(e.ctx, e.pid, eff.ID, true) }()
			go func() { defer wg.Done(); run, err = e.r.Cancel(e.ctx, e.pid, start.Run.ID) }()
			wg.Wait()
			if aerr != nil && !errors.Is(aerr, ErrNotPending) && !errors.Is(aerr, store.ErrEffectAnswered) {
				t.Fatalf("Answer: %v", aerr)
			}
			check(t, e, start.Run.ID, run, err)
		}
	})
}
