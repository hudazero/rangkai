package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

// guardEntry mencatat pemanggilan alat yang sama dalam satu giliran (§4.5).
type guardEntry struct {
	step     int
	count    int
	proposed bool
	basis    string
}

// openCall adalah tool call yang belum punya pesan tool.
type openCall struct {
	id    string
	name  string
	label string
	args  json.RawMessage
}

// turn adalah keadaan satu goroutine giliran (loop atau resume).
type turn struct {
	r   *Runner
	ctx context.Context
	run store.AgentRun

	steps, rounds, images    int // total giliran (termasuk segmen sebelumnya)
	dSteps, dRounds, dImages int // belum ditulis ke database

	segStart  time.Time
	waited    time.Duration // menunggu klip; tidak dihitung ke activeMs
	writtenMS int64         // active_ms yang sudah ditulis

	guard       map[string]*guardEntry
	proposals   int
	open        []openCall
	callIDs     map[string]bool
	attachments map[string]*clipImage
	lastTool    string
	execEffect  int64 // usulan yang sedang dijalankan (untuk panic)
	forceFinal  bool
	stuck       bool
	done        bool
	heldSimilar bool
	heldReview  bool
	held        []ai.ToolCall
	heldRound   int
	aiDown      bool
}

const (
	heldNote   = "Kartu belum ditampilkan."
	reviewLead = "Tinjauan menemukan "
	basisLead  = "\nRevisi klip: "
)

const similarAdvice = " " + heldNote + " Pilih klip dengan ucapan berbeda, ubah urutan, atau pakai rentang lain. " +
	"Jika bahan tidak cukup, ajukan hanya versi yang benar-benar berbeda atau satu draf lewat susun_draf, lalu jelaskan alasannya. " +
	"Jika pengguna memang ingin membandingkan take, kirim ulang susunan yang sama supaya kartu tampil dengan catatan."

const minReviseTime = 90 * time.Second

func (t *turn) remaining() time.Duration {
	return t.r.lim.TurnBudget - time.Duration(t.activeMS())*time.Millisecond
}

func (t *turn) canRevise() bool {
	lim := t.r.lim
	return !t.stuck && !t.forceFinal && t.steps+2 <= lim.MaxSteps && t.rounds < lim.MaxRounds && t.remaining() >= minReviseTime
}

func guardKey(c store.AgentToolCall) string {
	return c.Name + "\x00" + canonicalJSON(c.Arguments)
}

func (t *turn) hold(round int, c store.AgentToolCall, review bool, basis string) {
	if t.heldRound != round {
		t.held = nil
	}
	t.held, t.heldRound = append(t.held, ai.ToolCall{Name: c.Name, Arguments: c.Arguments}), round
	t.heldReview = t.heldReview || review
	t.heldSimilar = t.heldSimilar || !review
	if g := t.guard[guardKey(c)]; g != nil {
		g.basis = basis
	}
}

func (r *Runner) newTurn(ctx context.Context, run store.AgentRun) *turn {
	return &turn{
		r: r, ctx: ctx, run: run,
		steps: run.Steps, rounds: run.Rounds, images: run.Images,
		segStart: time.Now(), writtenMS: run.ActiveMS,
		guard: map[string]*guardEntry{}, callIDs: map[string]bool{},
		attachments: make(map[string]*clipImage),
	}
}

// loop menjalankan giliran baru dari Send. Slot sudah dipesan Send.
func (r *Runner) loop(e *runEntry, run store.AgentRun) {
	holds := true
	defer r.release(e, &holds)
	t := r.newTurn(e.ctx, run)
	defer t.recoverPanic()
	if err := t.loadRunState(); err != nil {
		t.fail(err)
		return
	}
	t.think()
}

// resume melanjutkan giliran setelah semua usulan dijawab (§4.3).
func (r *Runner) resume(e *runEntry, run store.AgentRun) {
	holds := false
	defer r.release(e, &holds)
	t := r.newTurn(e.ctx, run)
	defer t.recoverPanic()
	if err := t.loadRunState(); err != nil {
		t.fail(err)
		return
	}
	if !r.acquire(t, &holds) {
		t.stop()
		return
	}
	t.segStart = time.Now()
	t.waited = 0
	if !t.executeApproved() {
		return
	}
	t.think()
}

// acquire menunggu slot giliran. false = dibatalkan saat antre.
func (r *Runner) acquire(t *turn, holds *bool) bool {
	announced := false
	for {
		if t.ctx.Err() != nil {
			return false
		}
		r.mu.Lock()
		if r.running < r.lim.MaxRunning {
			r.running++
			r.mu.Unlock()
			*holds = true
			return true
		}
		r.mu.Unlock()
		if !announced {
			announced = true
			r.emitRun(t.ctx, t.run, faseAntre)
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-r.slotFree:
		case <-timer.C:
		case <-t.ctx.Done():
		}
		timer.Stop()
	}
}

// loadRunState membaca jumlah usulan dan tool call giliran yang sudah ada.
// Id tool call yang sudah dipakai di riwayat percakapan juga dicatat supaya
// id dari model yang bentrok (mis. "call_0" lagi di giliran berikutnya)
// diganti.
func (t *turn) loadRunState() error {
	effs, err := t.r.d.Store.RunEffects(t.ctx, t.run.ID)
	if err != nil {
		return err
	}
	t.proposals = len(effs)
	proposed, ran := map[string]bool{}, map[string]bool{}
	for _, e := range effs {
		proposed[e.ToolCallID] = true
		_, ran[e.ToolCallID] = effectStep(e)
	}
	hist, err := t.r.d.Store.ConversationMessages(t.ctx, t.run.ConversationID, historyFetch)
	if err != nil {
		return err
	}
	for _, m := range hist {
		for _, c := range m.ToolCalls {
			t.callIDs[c.ID] = true
		}
	}
	msgs, err := t.r.d.Store.RunMessages(t.ctx, t.run.ID)
	if err != nil {
		return err
	}
	n, round := 0, 0
	drafts := map[string]store.AgentToolCall{}
	for _, m := range msgs {
		if c, ok := drafts[m.ToolCallID]; ok && m.Role == "tool" && m.OK && !proposed[c.ID] && strings.Contains(m.Content, heldNote) {
			basis := ""
			if i := strings.LastIndex(m.Content, basisLead); i >= 0 {
				basis = m.Content[i+len(basisLead):]
			}
			t.hold(round, c, strings.HasPrefix(m.Content, reviewLead), basis)
		}
		if m.Role != "assistant" {
			continue
		}
		round++
		changed := false
		for _, c := range m.ToolCalls {
			t.callIDs[c.ID] = true
			if c.Name == "susun_draf" || c.Name == "susun_alternatif" {
				drafts[c.ID] = c
				if proposed[c.ID] {
					t.held, t.heldSimilar, t.heldReview = nil, false, false
				}
			}
			changed = changed || ran[c.ID]
			n++
			if _, ok := registry[c.Name]; ok {
				key := guardKey(c)
				g := t.guard[key]
				if g == nil {
					g = &guardEntry{step: n}
					t.guard[key] = g
				}
				g.count++
				g.proposed = g.proposed || proposed[c.ID]
			}
		}
		if changed {
			t.forgetReads()
		}
	}
	t.heldRound = 0
	return nil
}

func (t *turn) forgetReads() {
	for key := range t.guard {
		name, _, _ := strings.Cut(key, "\x00")
		if registry[name].kind == kindRead {
			delete(t.guard, key)
		}
	}
}

// wctx adalah context penulisan yang tetap jalan walau giliran dibatalkan.
func (t *turn) wctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(t.ctx), 5*time.Second)
}

// activeMS adalah waktu aktif giliran sampai sekarang.
func (t *turn) activeMS() int64 {
	seg := time.Since(t.segStart) - t.waited
	if seg < 0 {
		seg = 0
	}
	return t.run.ActiveMS + seg.Milliseconds()
}

// flushUsage menulis selisih langkah, ronde, gambar, dan waktu aktif.
func (t *turn) flushUsage(ctx context.Context) error {
	cur := t.activeMS()
	d := cur - t.writtenMS
	if d < 0 {
		d = 0
	}
	if t.dSteps == 0 && t.dRounds == 0 && t.dImages == 0 && d == 0 {
		return nil
	}
	if err := t.r.d.Store.AddRunUsage(ctx, t.run.ID, t.dSteps, t.dRounds, t.dImages, d); err != nil {
		return err
	}
	t.dSteps, t.dRounds, t.dImages = 0, 0, 0
	t.writtenMS = cur
	return nil
}

// isFKErr: pelanggaran FOREIGN KEY (baris induk dihapus bersamaan).
func isFKErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

// isGone: galat yang mungkin berarti proyek atau giliran sudah dihapus.
// Cukup untuk meredam log; sebelum giliran berhenti diam, pastikan dengan
// turn.gone.
func isGone(err error) bool {
	return errors.Is(err, errProjectDeleted) || errors.Is(err, store.ErrNotFound) || isFKErr(err)
}

// gone memastikan giliran ini memang sudah terhapus (proyek dihapus).
// ErrNotFound atau FOREIGN KEY dari klip/video yang dihapus bersamaan
// tidak cukup: giliran yang berhenti diam padahal masih ada di database
// akan tertinggal berstatus berjalan tanpa goroutine.
func (t *turn) gone(err error) bool {
	if !isGone(err) {
		return false
	}
	if errors.Is(err, errProjectDeleted) {
		// Dari loadSnapshot: proyek sudah tidak ada di database.
		return true
	}
	ctx, cancel := t.wctx()
	defer cancel()
	_, gerr := t.r.d.Store.GetRun(ctx, t.run.ID)
	return errors.Is(gerr, store.ErrNotFound)
}

// finish menutup giliran berjalan dengan status akhir.
func (t *turn) finish(status, errText string) {
	if t.done {
		return
	}
	t.done = true
	ctx, cancel := t.wctx()
	defer cancel()
	log := t.r.d.Log
	if err := t.flushUsage(ctx); err != nil && !isGone(err) {
		log.Warn("gagal menyimpan pemakaian giliran asisten", "run_id", t.run.ID, "err", t.r.safeErr(err))
	}
	ok, err := t.r.d.Store.SetRunStatus(ctx, t.run.ID, []string{store.RunBerjalan}, status, errText)
	if err != nil {
		if !isGone(err) {
			log.Warn("gagal menutup giliran asisten", "run_id", t.run.ID, "err", t.r.safeErr(err))
		}
		return
	}
	if !ok {
		return
	}
	run, err := t.r.d.Store.GetRun(ctx, t.run.ID)
	if err != nil {
		return
	}
	t.run = run
	t.r.emitRun(ctx, run, "")
	log.Info("agent giliran selesai", "project_id", run.ProjectID, "run_id", run.ID, "status", status,
		"steps", run.Steps, "rounds", run.Rounds, "active_ms", run.ActiveMS)
}

// stop mengakhiri giliran sesuai cause pembatalan.
func (t *turn) stop() {
	if t.done {
		return
	}
	cause := context.Cause(t.ctx)
	if errors.Is(cause, errProjectDeleted) {
		// Proyek sedang dihapus. Giliran tetap ditutup: bila penghapusan
		// gagal, giliran tidak boleh tertinggal berstatus berjalan. Bila
		// proyek sudah terhapus, penulisan ini gagal diam (isGone).
		t.r.d.Log.Debug("giliran asisten berhenti: proyek dihapus", "run_id", t.run.ID)
		t.closeOpen("Dihentikan karena proyek dihapus.")
		t.closeEffects()
		t.finish(store.RunDibatalkan, "")
		return
	}
	if errors.Is(cause, errShutdown) {
		t.closeOpen("Terputus karena server berhenti.")
		t.closeEffects()
		t.finish(store.RunGagal, "Terputus karena server berhenti.")
		return
	}
	t.closeOpen("Dihentikan oleh pengguna sebelum langkah ini selesai.")
	t.closeEffects()
	t.finish(store.RunDibatalkan, "")
}

// fail menangani galat penyimpanan/pembacaan di tengah giliran.
func (t *turn) fail(err error) {
	if t.done {
		return
	}
	if t.gone(err) {
		t.done = true
		t.r.d.Log.Debug("giliran asisten berhenti: proyek sudah tidak ada", "run_id", t.run.ID)
		return
	}
	if t.ctx.Err() != nil {
		t.stop()
		return
	}
	t.r.d.Log.Error("galat giliran asisten", "run_id", t.run.ID, "err", t.r.safeErr(err))
	t.closeOpen("Kesalahan internal asisten.")
	t.closeEffects()
	t.finish(store.RunGagal, "Kesalahan internal asisten.")
}

// recoverPanic menangkap panic goroutine giliran.
func (t *turn) recoverPanic() {
	p := recover()
	if p == nil {
		return
	}
	t.r.d.Log.Error("panic di asisten", "tool", t.lastTool, "run_id", t.run.ID,
		"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
	if t.done {
		return
	}
	if t.execEffect != 0 {
		ctx, cancel := t.wctx()
		_ = t.r.d.Store.FinishEffect(ctx, t.execEffect, false, "Kesalahan internal asisten.")
		if e, err := t.r.d.Store.GetEffect(ctx, t.execEffect); err == nil {
			t.r.emitEffect(ctx, t.run.ProjectID, e)
			if s, ok := effectStep(e); ok {
				t.r.emitActivity(ctx, t.run.ProjectID, t.run.ID, s)
			}
		}
		cancel()
	}
	t.closeOpen("Kesalahan internal asisten.")
	t.closeEffects()
	t.finish(store.RunGagal, "Kesalahan internal asisten.")
}

// closeOpen menulis pesan tool ok=0 untuk semua tool call yang belum
// punya hasil.
func (t *turn) closeOpen(text string) {
	open := t.open
	t.open = nil
	for _, c := range open {
		if err := t.appendTool(c.id, c.name, c.label, result{Text: text, Summary: text}, 0); err != nil {
			return
		}
		t.emitStep(c.id, c.name, c.label, "gagal", c.args, text, 0)
	}
}

// closeEffects membatalkan usulan giliran yang belum dijalankan.
func (t *turn) closeEffects() {
	ctx, cancel := t.wctx()
	defer cancel()
	closed, err := t.r.d.Store.CloseRunEffects(ctx, t.run.ID, store.EffectDibatalkan, "Dibatalkan sebelum dijalankan.")
	if err != nil {
		return
	}
	t.r.emitClosed(ctx, t.run.ProjectID, closed)
}

// appendTool menyimpan pesan tool dan melepasnya dari daftar terbuka.
func (t *turn) appendTool(callID, name, label string, res result, ms int64) error {
	for i, c := range t.open {
		if c.id == callID {
			t.open = append(t.open[:i:i], t.open[i+1:]...)
			break
		}
	}
	ctx, cancel := t.wctx()
	defer cancel()
	runID := t.run.ID
	_, err := t.r.d.Store.AppendMessage(ctx, store.AgentMessage{
		ConversationID: t.run.ConversationID, RunID: &runID, Role: "tool",
		Content: truncResult(res.Text, t.r.lim.ResultRunes), ToolCallID: callID, ToolName: name,
		Label: label, Summary: sanitize(res.summary(), 300), OK: res.OK, DurationMS: ms,
	})
	return err
}

// pesanRamah menerjemahkan galat AI menjadi teks untuk pengguna.
func (t *turn) pesanRamah(err error, budgetHit bool) string {
	t.r.d.Log.Warn("panggilan AI asisten gagal", "run_id", t.run.ID, "err", t.r.safeErr(err))
	return pesanRamah(err, budgetHit, t.r.lim)
}

func pesanRamah(err error, budgetHit bool, lim Limits) string {
	var apiErr *ai.APIError
	switch {
	case errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403):
		return "Kunci API ditolak layanan AI."
	case errors.As(err, &apiErr) && apiErr.Status == 429:
		return "Layanan AI sedang membatasi permintaan (429). Coba lagi beberapa menit lagi."
	case errors.As(err, &apiErr) && apiErr.Status >= 500:
		return fmt.Sprintf("Layanan AI sedang bermasalah (HTTP %d).", apiErr.Status)
	case errors.Is(err, context.DeadlineExceeded) && budgetHit:
		return fmt.Sprintf("Waktu giliran habis (%s).", fmtDuration(lim.TurnBudget))
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("AI tidak menjawab dalam %s.", fmtDuration(lim.CallTimeout))
	case errors.Is(err, ai.ErrBadAnswer):
		return "Jawaban AI tidak bisa dibaca."
	}
	return "Gagal menghubungi layanan AI."
}

// fmtDuration menulis "4 menit" atau "90 detik".
func fmtDuration(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d menit", int(d/time.Minute))
	}
	return fmt.Sprintf("%d detik", int(d.Round(time.Second)/time.Second))
}

// think adalah loop ronde §4.2.
func (t *turn) think() {
	lim := t.r.lim
	emptyOnce := false
	for {
		if t.done {
			return
		}
		if t.ctx.Err() != nil {
			t.stop()
			return
		}
		snap, err := t.r.loadSnapshot(t.ctx, t.run.ProjectID)
		if err != nil {
			t.fail(err)
			return
		}
		remaining := t.remaining()
		force := t.forceFinal || t.steps >= lim.MaxSteps || t.rounds >= lim.MaxRounds ||
			remaining < 30*time.Second || t.stuck
		if force && len(t.held) > 0 {
			if !t.showHeld(snap) {
				return
			}
			continue
		}
		if remaining <= 0 {
			t.finish(store.RunGagal, fmt.Sprintf("Waktu giliran habis (%s).", fmtDuration(lim.TurnBudget)))
			return
		}
		msgs, err := t.buildHistory(snap, force)
		if err != nil {
			t.fail(err)
			return
		}
		var defs []ai.ToolDef
		if !force {
			defs = allToolDefs()
		}
		t.r.emitRun(t.ctx, t.run, faseBerpikir)

		callTO := lim.CallTimeout
		budgetHit := false
		if remaining < callTO {
			callTO = remaining
			budgetHit = true
		}
		rctx, cancel := context.WithTimeout(t.ctx, callTO)
		reply, err := t.r.d.AI.ChatTools(rctx, msgs, defs)
		cancel()
		if t.ctx.Err() != nil {
			t.stop()
			return
		}
		if err != nil && errors.Is(err, ai.ErrNoVision) && !t.r.noVision.Load() {
			t.r.noVision.Store(true)
			t.r.d.Log.Info("model AI tidak menerima gambar; alat gambar dimatikan")
			continue
		}
		t.rounds++
		t.dRounds++
		if err != nil {
			failure := t.pesanRamah(err, budgetHit)
			if len(t.held) > 0 {
				t.aiDown = true
				if !t.showHeld(snap) {
					return
				}
			}
			t.finish(store.RunGagal, failure)
			return
		}

		content := strings.TrimSpace(cleanControl(reply.Content, 0))
		if len(reply.ToolCalls) == 0 {
			if content == "" {
				if !emptyOnce {
					emptyOnce = true
					t.forceFinal = true
					continue
				}
				t.finish(store.RunGagal, "AI tidak memberi jawaban.")
				return
			}
			m, err := t.appendAssistant(content, nil, true)
			if err != nil {
				t.fail(err)
				return
			}
			t.r.emit(t.ctx, t.run.ProjectID, &t.run.ID, "jawaban", map[string]any{"message_id": m.ID, "teks": content})
			t.finish(store.RunSelesai, "")
			return
		}
		if force {
			if content != "" {
				if _, err := t.appendAssistant(content, nil, false); err != nil {
					t.fail(err)
					return
				}
			}
			t.finish(store.RunGagal, "AI tidak menyelesaikan jawaban.")
			return
		}
		if !t.handleCalls(snap, content, reply.ToolCalls, false) {
			return
		}
	}
}

// appendAssistant menyimpan pesan assistant.
func (t *turn) appendAssistant(content string, calls []store.AgentToolCall, final bool) (store.AgentMessage, error) {
	ctx, cancel := t.wctx()
	defer cancel()
	runID := t.run.ID
	return t.r.d.Store.AppendMessage(ctx, store.AgentMessage{
		ConversationID: t.run.ConversationID, RunID: &runID, Role: "assistant",
		Content: content, ToolCalls: calls, Final: final,
	})
}

func (t *turn) showHeld(snap *snapshot) bool {
	held := t.held
	for i := range held {
		held[i].ID = fmt.Sprintf("call_%d_%d_0%d", t.run.ID, t.rounds, i+1)
	}
	t.held, t.forceFinal = nil, true
	return t.handleCalls(snap, "", held, true)
}

// handleCalls menjalankan tool call satu ronde. false = giliran berhenti
// (selesai, menunggu persetujuan, atau dibatalkan).
func (t *turn) handleCalls(snap *snapshot, content string, calls []ai.ToolCall, replay bool) bool {
	lim := t.r.lim
	stored := make([]store.AgentToolCall, len(calls))
	for i, c := range calls {
		id := strings.TrimSpace(c.ID)
		if id == "" || t.callIDs[id] || utf8.RuneCountInString(id) > 80 {
			id = fmt.Sprintf("call_%d_%d_%d", t.run.ID, t.rounds, i+1)
		}
		t.callIDs[id] = true
		args := c.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		stored[i] = store.AgentToolCall{ID: id, Name: c.Name, Arguments: args}
	}
	m, err := t.appendAssistant(content, stored, false)
	if err != nil {
		t.fail(err)
		return false
	}
	if content != "" {
		t.r.emit(t.ctx, t.run.ProjectID, &t.run.ID, "narasi", map[string]any{"message_id": m.ID, "teks": content})
	}
	for _, c := range stored {
		label := "Alat tidak dikenal"
		if tl, ok := registry[c.Name]; ok {
			label = tl.labelFor(c.Arguments)
		}
		t.open = append(t.open, openCall{id: c.ID, name: c.Name, label: label, args: c.Arguments})
	}

	allowed := lim.MaxSteps - t.steps
	pending := 0
	for i, c := range stored {
		if t.ctx.Err() != nil {
			t.stop()
			return false
		}
		if i >= allowed && !replay {
			label := t.openLabel(c.ID)
			text := "Dilewati: batas langkah tercapai."
			if err := t.appendTool(c.ID, c.Name, label, result{Text: text}, 0); err != nil {
				t.fail(err)
				return false
			}
			t.emitStep(c.ID, c.Name, label, "gagal", c.Arguments, text, 0)
			continue
		}
		if !replay {
			t.steps++
			t.dSteps++
		}
		proposed, ok := t.runCall(snap, c, replay)
		if !ok {
			return false
		}
		if proposed {
			pending++
		}
	}

	ctx, cancel := t.wctx()
	defer cancel()
	if err := t.flushUsage(ctx); err != nil {
		t.fail(err)
		return false
	}
	if pending == 0 {
		return true
	}
	// Pemeriksaan pembatalan dan peralihan ke menunggu di bawah kunci
	// proyek: Cancel yang datang di antaranya tidak boleh hilang.
	unlock := t.r.lockProject(t.run.ProjectID)
	if t.ctx.Err() != nil {
		unlock()
		t.stop()
		return false
	}
	ok, err := t.r.d.Store.SetRunStatus(ctx, t.run.ID, []string{store.RunBerjalan}, store.RunMenunggu, "")
	unlock()
	if err != nil {
		t.fail(err)
		return false
	}
	t.done = true
	if !ok {
		return false
	}
	run, err := t.r.d.Store.GetRun(ctx, t.run.ID)
	if err == nil {
		t.run = run
		t.r.emitRun(ctx, run, faseMenunggu)
	}
	t.open = nil
	return false
}

func (t *turn) openLabel(id string) string {
	for _, c := range t.open {
		if c.id == id {
			return c.label
		}
	}
	return ""
}

// runCall menjalankan satu tool call. proposed = usulan baru dibuat;
// ok=false = giliran berhenti.
func (t *turn) runCall(snap *snapshot, c store.AgentToolCall, replay bool) (proposed, ok bool) {
	lim := t.r.lim
	t.lastTool = c.Name
	tl, known := registry[c.Name]
	label := t.openLabel(c.ID)
	done := func(res result, ms int64) bool {
		if !t.finishCall(c, label, res, ms) {
			return false
		}
		if res.Refresh {
			t.emitSegarkan()
		}
		return true
	}
	if !known {
		text := "Alat tidak dikenal: " + sanitize(c.Name, 40) + ". Pakai alat yang tersedia saja."
		return false, done(result{Text: text}, 0)
	}

	key := guardKey(c)
	g := t.guard[key]
	if g == nil {
		g = &guardEntry{step: t.steps}
		t.guard[key] = g
	}
	g.count++
	if g.count >= 3 {
		t.stuck = true
	}
	switch {
	case g.count == 1:
	case tl.kind == kindRead:
		text := fmt.Sprintf("Hasil sama dengan langkah %d di giliran ini; gunakan hasil itu. "+
			"Bila yang kamu perlukan alat lain, panggil alat itu, misalnya ulangi_transkrip atau lihat_frame.", g.step)
		return false, done(result{Text: text, OK: true}, 0)
	case g.proposed:
		return false, done(result{Text: "Usulan yang sama sudah dibuat di giliran ini."}, 0)
	}

	t.emitStep(c.ID, c.Name, label, "berjalan", c.Arguments, "", 0)
	start := time.Now()
	tc := &toolCtx{r: t.r, t: t, snap: snap, pid: t.run.ProjectID}

	if tl.kind == kindRead {
		// snapshot baru untuk setiap pemanggilan alat (§6.2)
		s2, err := t.r.loadSnapshot(t.ctx, t.run.ProjectID)
		if err != nil {
			t.fail(err)
			return false, false
		}
		tc.snap = s2
		tctx, cancel := context.WithTimeout(t.ctx, lim.ToolTimeout)
		res, err := tl.read(tctx, tc, c.Arguments)
		cancel()
		if t.ctx.Err() != nil {
			t.stop()
			return false, false
		}
		if err != nil {
			res = t.toolErr(c.Name, err, "")
		}
		if res.OK && res.Image != nil {
			t.attachments[c.ID] = res.Image
			t.images++
			t.dImages++
		}
		return false, done(res, time.Since(start).Milliseconds())
	}

	s2, err := t.r.loadSnapshot(t.ctx, t.run.ProjectID)
	if err != nil {
		t.fail(err)
		return false, false
	}
	tc.snap = s2
	pctx, cancel := context.WithTimeout(t.ctx, lim.ToolTimeout)
	prop, err := tl.prepare(pctx, tc, c.Arguments)
	cancel()
	if t.ctx.Err() != nil {
		t.stop()
		return false, false
	}
	ms := time.Since(start).Milliseconds()
	if err != nil {
		var ae *argError
		if errors.As(err, &ae) {
			return false, done(result{Text: "Argumen tidak valid: " + ae.msg}, ms)
		}
		return false, done(t.toolErr(c.Name, err, "Gagal menyiapkan usulan: "), ms)
	}
	if prop.NoCard {
		return false, done(result{Text: prop.Text, OK: true}, ms)
	}
	basis := draftBasis(prop.Drafts)
	if replay && g.basis != basis {
		return false, done(result{Text: "Klip di draf ini berubah sejak susunannya ditinjau, jadi kartunya tidak ditampilkan. " +
			"Beri tahu pengguna bahwa draf perlu disusun ulang dengan klip terbaru."}, ms)
	}
	args, err := json.Marshal(prop.Args)
	if err != nil {
		t.fail(err)
		return false, false
	}
	denied, err := t.r.d.Store.DeniedInRun(t.ctx, t.run.ID, c.Name, args)
	if err != nil {
		t.fail(err)
		return false, false
	}
	if denied {
		return false, done(result{Text: "Usulan yang sama sudah ditolak pengguna di giliran ini. Jangan usulkan lagi; tanyakan apa yang diinginkan."}, ms)
	}
	waiting := len(t.held)
	if len(prop.Drafts) > 0 && t.heldRound != t.rounds {
		waiting = 0
	}
	if t.proposals+waiting >= lim.MaxProposals {
		text := fmt.Sprintf("Batas %d usulan per giliran tercapai.", lim.MaxProposals)
		if waiting > 0 {
			text += " Draf yang belum ditampilkan ikut dihitung."
		}
		return false, done(result{Text: text}, ms)
	}
	effs, err := t.r.d.Store.RunEffects(t.ctx, t.run.ID)
	if err != nil {
		t.fail(err)
		return false, false
	}
	if old, ok := pendingClipEdit(effs, prop.Args); ok {
		return false, done(result{Text: fmt.Sprintf("Sudah ada usulan untuk klip yang sama yang belum selesai: «%s». "+
			"Usulan kedua pasti gagal karena klipnya berubah begitu usulan pertama dijalankan. Tunggu jawaban pengguna, "+
			"lalu usulkan lagi setelah hasilnya ada. Memotong awal dan akhir klip cukup satu usulan potong_klip.", old.Title)}, ms)
	}
	if len(prop.Alike) > 0 {
		if g.basis != basis && (!t.heldSimilar || t.heldRound == t.rounds) && t.canRevise() {
			t.hold(t.rounds, c, false, basis)
			return false, done(result{Text: strings.Join(prop.Alike, " ") + similarAdvice + basisLead + basis, OK: true}, ms)
		}
		prop.Warnings = slices.Concat(prop.Alike, prop.Warnings)
	}
	if len(prop.Drafts) > 0 {
		revise := g.basis != basis && (!t.heldReview || t.heldRound == t.rounds)
		findings, note := t.reviewDrafts(tc, prop.Drafts, revise)
		if t.ctx.Err() != nil {
			t.stop()
			return false, false
		}
		ms = time.Since(start).Milliseconds()
		if len(findings) > 0 && revise && t.canRevise() {
			t.hold(t.rounds, c, true, basis)
			return false, done(result{Text: revisionText(findings) + basisLead + basis, OK: true}, ms)
		}
		prop.Warnings = append(prop.Warnings, findings...)
		if note != "" {
			prop.Detail += "\n\n" + note
		}
	}
	wctx, wcancel := t.wctx()
	defer wcancel()
	eff, err := t.r.d.Store.CreateEffect(wctx, store.AgentEffect{
		RunID: t.run.ID, ProjectID: t.run.ProjectID, ToolCallID: c.ID, Tool: c.Name, Args: args,
		Title: truncRunes(prop.Title, 120), Detail: prop.Detail, Warnings: prop.Warnings,
		IdemKey: fmt.Sprintf("run:%d:call:%s", t.run.ID, c.ID),
	})
	if err != nil {
		t.fail(err)
		return false, false
	}
	t.proposals++
	g.proposed = true
	if len(prop.Drafts) > 0 && t.heldRound != t.rounds {
		t.held = nil
	}
	t.r.emitEffect(wctx, t.run.ProjectID, eff)
	t.emitStep(c.ID, c.Name, label, "menunggu_persetujuan", c.Arguments, "", ms)
	return true, true
}

func (t *turn) finishCall(c store.AgentToolCall, label string, res result, ms int64) bool {
	if err := t.appendTool(c.ID, c.Name, label, res, ms); err != nil {
		t.fail(err)
		return false
	}
	status := "gagal"
	if res.OK {
		status = "selesai"
	}
	t.emitStep(c.ID, c.Name, label, status, c.Arguments, res.summary(), ms)
	return true
}

// toolErr mengubah galat alat menjadi hasil ok=0.
func (t *turn) toolErr(name string, err error, prefix string) result {
	var ae *argError
	if errors.As(err, &ae) {
		return result{Text: ae.msg}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return result{Text: prefix + "Gagal: alat tidak selesai dalam batas waktu."}
	}
	t.r.d.Log.Warn("alat asisten gagal", "tool", name, "run_id", t.run.ID, "err", t.r.safeErr(err))
	if prefix == "" {
		prefix = "Gagal: "
	}
	return result{Text: prefix + t.r.safeErr(err)}
}

// executeApproved menjawab tool call usulan ronde terakhir: menjalankan
// yang disetujui dan melaporkan yang ditolak. false = giliran berhenti.
func (t *turn) executeApproved() bool {
	st := t.r.d.Store
	msgs, err := st.RunMessages(t.ctx, t.run.ID)
	if err != nil {
		t.fail(err)
		return false
	}
	var last *store.AgentMessage
	answered := map[string]bool{}
	for i := range msgs {
		m := &msgs[i]
		switch {
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			last = m
		case m.Role == "tool":
			answered[m.ToolCallID] = true
		}
	}
	if last == nil {
		return true
	}
	effs, err := st.RunEffects(t.ctx, t.run.ID)
	if err != nil {
		t.fail(err)
		return false
	}
	byCall := map[string]store.AgentEffect{}
	for _, e := range effs {
		byCall[e.ToolCallID] = e
	}
	var todo []store.AgentToolCall
	for _, c := range last.ToolCalls {
		if answered[c.ID] {
			continue
		}
		label := "Alat tidak dikenal"
		if tl, ok := registry[c.Name]; ok {
			label = tl.labelFor(c.Arguments)
		}
		t.open = append(t.open, openCall{id: c.ID, name: c.Name, label: label, args: c.Arguments})
		todo = append(todo, c)
	}
	for _, c := range todo {
		if t.ctx.Err() != nil {
			t.stop()
			return false
		}
		label := t.openLabel(c.ID)
		eff, ok := byCall[c.ID]
		var res result
		switch {
		case !ok:
			res = result{Text: "Tidak ada hasil: langkah terputus."}
		case eff.Status == store.EffectDitolak:
			res = result{Text: "Pengguna menolak usulan ini. Jangan usulkan aksi yang sama lagi kecuali pengguna memintanya.",
				Summary: "Ditolak pengguna."}
		case eff.Status == store.EffectDisetujui:
			if !t.executeEffect(c, label, eff) {
				return false
			}
			continue
		default:
			res = result{Text: "Usulan tidak jadi dijalankan."}
		}
		if !t.finishCall(c, label, res, 0) {
			return false
		}
	}
	return true
}

// executeEffect menjalankan satu usulan yang disetujui.
func (t *turn) executeEffect(c store.AgentToolCall, label string, eff store.AgentEffect) bool {
	st := t.r.d.Store
	ctx, cancel := t.wctx()
	defer cancel()
	claimed, err := st.ClaimEffect(ctx, eff.ID)
	if err != nil {
		t.fail(err)
		return false
	}
	if !claimed {
		return t.finishCall(c, label, result{Text: "Usulan tidak jadi dijalankan."}, 0)
	}
	tl := registry[eff.Tool]
	t.lastTool = eff.Tool
	t.execEffect = eff.ID
	step := fmt.Sprintf("eff%d", eff.ID)
	execLabel := truncRunes("Menjalankan: "+eff.Title, 60)
	if e2, err := st.GetEffect(ctx, eff.ID); err == nil {
		eff = e2
		t.r.emitEffect(ctx, t.run.ProjectID, e2)
	}
	t.emitStep(step, eff.Tool, execLabel, "berjalan", nil, "", 0)

	start := time.Now()
	var res result
	if tl == nil || tl.execute == nil {
		err = fmt.Errorf("alat %s tidak bisa dijalankan", eff.Tool)
	} else {
		ectx, ecancel := context.WithTimeout(t.ctx, 120*time.Second)
		res, err = tl.execute(ectx, &toolCtx{r: t.r, t: t, pid: t.run.ProjectID, effectID: eff.ID}, eff)
		ecancel()
	}
	ms := time.Since(start).Milliseconds()
	if err != nil {
		if t.gone(err) {
			t.done = true
			return false
		}
		t.r.d.Log.Warn("aksi asisten gagal", "tool", eff.Tool, "run_id", t.run.ID, "err", t.r.safeErr(err))
		res = result{Text: "Aksi gagal: " + t.r.safeErr(err), Refresh: true}
	}
	wctx, wcancel := t.wctx()
	defer wcancel()
	if err := st.FinishEffect(wctx, eff.ID, res.OK, res.Text); err != nil {
		t.fail(err)
		return false
	}
	t.execEffect = 0
	t.forgetReads()
	if e2, err := st.GetEffect(wctx, eff.ID); err == nil {
		t.r.emitEffect(wctx, t.run.ProjectID, e2)
	}
	status := "gagal"
	prefix := "Pengguna sudah menekan Jalankan, tetapi aksi ini gagal. Hasil: "
	if res.OK {
		status = "selesai"
		prefix = "Pengguna sudah menekan Jalankan dan aksi ini SUDAH dijalankan. Hasil: "
	}
	t.emitStep(step, eff.Tool, execLabel, status, nil, res.Text, ms)
	if !t.finishCall(c, label, result{Text: prefix + res.Text, Summary: res.summary(), OK: res.OK}, ms) {
		return false
	}
	if res.Refresh {
		t.emitSegarkan()
	}
	return true
}
