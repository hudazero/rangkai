// Package agent menjalankan Asisten Rangkai: loop percakapan dengan model
// bahasa yang memakai alat baca dan mengusulkan aksi yang harus disetujui
// pengguna sebelum dijalankan.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/storage"
	"rangkai/internal/store"
)

// AI adalah bagian ai.Client yang dipakai agen (diganti palsu di tes).
type AI interface {
	ChatTools(ctx context.Context, msgs []ai.AgentMessage, tools []ai.ToolDef) (ai.AgentReply, error)
}

// Queue adalah bagian worker yang dipakai agen (worker.Worker memenuhinya).
type Queue interface {
	Wake()
	Paused() string
	ScorePaused() string
}

// EdgeMeter mengukur tepi visual dan kesenyapan audio klip (media.Tools
// memenuhinya; palsu di tes).
type EdgeMeter interface {
	EdgeTimes(ctx context.Context, in string, dur float64) (media.EdgeInfo, error)
	QuietSpans(ctx context.Context, in string, spans []media.Window) ([]bool, error)
}

type FrameReader interface {
	FrameJPEG(context.Context, string, float64, float64, int) ([]byte, float64, error)
}

// Renderer menjalankan render seperti tombol Render (api.RenderService).
type Renderer interface {
	RenderCombos(ctx context.Context, projectID int64, req RenderRequest) (RenderOutcome, error)
}

// RenderRequest adalah permintaan render dari agen.
type RenderRequest struct {
	// All = semua kombinasi; Keys wajib kosong. Urutan antrian dihitung di
	// dalam RenderCombos sesudah SetArranged dan sum dibangun, dengan
	// renderOrder(combos, sum) yang sama dengan tombol Render.
	All bool
	// Keys = daftar eksplisit (wajib tidak kosong bila !All); urutan
	// permintaan dipertahankan sebagai urutan antrian.
	Keys      []string
	Subtitles bool
	DryRun    bool // hanya pemeriksaan + hitungan, tanpa menulis apa pun
	// Check (opsional, diabaikan saat DryRun) menerima perkiraan hitungan
	// (sama dengan hasil DryRun) di bawah mutex render proyek, sebelum
	// apa pun ditulis. Galat dari Check membatalkan render tanpa menulis
	// dan dikembalikan apa adanya oleh RenderCombos.
	Check func(pre RenderOutcome) error
}

// RenderOutcome adalah hasil (atau perkiraan, bila DryRun) render.
type RenderOutcome struct {
	Total, Combos, Queued, Existing, Removed, KeptStale int
	// Rerender = output yang sudah ada dan akan/telah diantrikan ulang
	// (store.WouldRequeue: gagal, atau subtitle berbeda). Termasuk dalam
	// Queued, tidak dalam Existing.
	Rerender int
	// OrderHash = sidik urutan saran; "" bila penilaian AI mati. Dipakai
	// basis render_kombinasi mode teratas.
	OrderHash string
}

// RenderError adalah penolakan render yang pesannya boleh ditunjukkan ke
// pengguna dan model (409/400 dari pemeriksaan render).
type RenderError struct{ Msg string }

func (e *RenderError) Error() string { return e.Msg }

// Deps adalah kebutuhan Runner.
type Deps struct {
	Store        *store.Store
	AI           AI // wajib non-nil; main hanya membuat Runner bila LLMEnabled()
	Edges        EdgeMeter
	Frames       FrameReader
	Layout       storage.Layout
	Queue        Queue
	Renderer     Renderer
	ScoreVersion string // "" = penilaian AI mati
	RankVersion  string
	STTEnabled   bool
	Log          *slog.Logger
	Limits       Limits // nol = DefaultLimits
}

// Limits adalah batas satu giliran asisten.
type Limits struct {
	MaxSteps, MaxRounds, MaxImages, MaxRunning, MaxProposals int
	CallTimeout, ToolTimeout, TurnBudget, ClipWait           time.Duration
	HistoryMessages, HistoryRunes, ResultRunes               int
}

// DefaultLimits adalah batas bawaan.
var DefaultLimits = Limits{
	MaxSteps: 8, MaxRounds: 10, MaxImages: 2, MaxRunning: 2, MaxProposals: 3,
	CallTimeout: 90 * time.Second, ToolTimeout: 30 * time.Second, TurnBudget: 4 * time.Minute,
	// Menunggu klip selesai dinormalisasi ulang; 0 = tidak menunggu (tes).
	// Waktu tunggu ini tidak dihitung ke TurnBudget (activeMs).
	ClipWait:        20 * time.Second,
	HistoryMessages: 40, HistoryRunes: 48000, ResultRunes: 12000,
}

// withDefaults mengisi batas yang nol dari DefaultLimits. Limits{} utuh
// berarti DefaultLimits; ClipWait 0 dihormati bila field lain diisi (tes).
func (l Limits) withDefaults() Limits {
	if l == (Limits{}) {
		return DefaultLimits
	}
	d := DefaultLimits
	fill := func(v *int, def int) {
		if *v <= 0 {
			*v = def
		}
	}
	fillD := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	fill(&l.MaxSteps, d.MaxSteps)
	fill(&l.MaxRounds, d.MaxRounds)
	fill(&l.MaxImages, d.MaxImages)
	fill(&l.MaxRunning, d.MaxRunning)
	fill(&l.MaxProposals, d.MaxProposals)
	fillD(&l.CallTimeout, d.CallTimeout)
	fillD(&l.ToolTimeout, d.ToolTimeout)
	fillD(&l.TurnBudget, d.TurnBudget)
	if l.ClipWait < 0 {
		l.ClipWait = 0
	}
	fill(&l.HistoryMessages, d.HistoryMessages)
	fill(&l.HistoryRunes, d.HistoryRunes)
	fill(&l.ResultRunes, d.ResultRunes)
	return l
}

var (
	ErrDisabled   = errors.New("asisten AI tidak aktif")
	ErrBusy       = errors.New("asisten masih bekerja")        // 409
	ErrTooMany    = errors.New("asisten sibuk di proyek lain") // 429
	ErrNotPending = errors.New("usulan sudah tidak berlaku")   // 409
	ErrPending    = errors.New("ada usulan menunggu jawaban")  // 409 dengan kode "usulan_menunggu"
	ErrNotFound   = errors.New("tidak ditemukan")              // 404; juga bila id milik proyek lain
)

// errProjectDeleted adalah cause pembatalan dari CancelProject. Loop yang
// berhenti dengan cause ini menutup gilirannya (dibatalkan) supaya tidak
// tertinggal bila penghapusan gagal; bila proyek sudah terhapus, penulisan
// itu gagal diam. Loop yang mendapati gilirannya sudah terhapus di database
// (turn.gone) berakhir diam: tanpa event, tanpa log galat.
var errProjectDeleted = errors.New("proyek dihapus")

// Cause pembatalan giliran lain.
var (
	errCancelled = errors.New("dihentikan pengguna")
	errShutdown  = errors.New("server berhenti")
)

// TextError adalah kesalahan input yang pesannya untuk pengguna (400).
type TextError struct{ Msg string }

func (e *TextError) Error() string { return e.Msg }

// maxMessageRunes adalah panjang maksimal pesan pengguna.
const maxMessageRunes = 4000

// cancelWait adalah batas Cancel menunggu goroutine giliran berhenti.
const cancelWait = 5 * time.Second

// Runner menjalankan giliran asisten semua proyek.
type Runner struct {
	d        Deps
	lim      Limits
	hub      *Hub
	mu       sync.Mutex
	runs     map[int64]*runEntry // runID → goroutine loop/resume yang terdaftar
	running  int                 // slot terpesan (Send + resume), ≤ MaxRunning
	slotFree chan struct{}       // buffer 1; diisi saat slot dilepas
	deleting map[int64]int       // projectID → CancelProject yang belum dilepas
	wg       sync.WaitGroup
	closing  atomic.Bool
	noVision atomic.Bool

	// ctl menyerialkan perubahan status giliran per proyek (dibagi menurut
	// projectID): Send (CreateRun→register), Answer (menunggu→berjalan→
	// register), Cancel, CancelProject, NewConversation, dan peralihan
	// berjalan→menunggu di loop. Dengan begitu "berjalan tanpa goroutine
	// terdaftar" hanya berarti giliran yatim. Jangan menunggu goroutine
	// giliran sambil memegang kunci ini; urutan kunci: ctl lalu mu.
	ctl [16]sync.Mutex
}

// New membuat Runner. d.AI nil membuat Send selalu ErrDisabled.
func New(d Deps) *Runner {
	if d.Log == nil {
		d.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Runner{
		d:        d,
		lim:      d.Limits.withDefaults(),
		hub:      NewHub(),
		runs:     map[int64]*runEntry{},
		slotFree: make(chan struct{}, 1),
		deleting: map[int64]int{},
	}
}

// lockProject mengunci ctl proyek; kembalian membuka kunci.
func (r *Runner) lockProject(projectID int64) func() {
	m := &r.ctl[uint64(projectID)%uint64(len(r.ctl))]
	m.Lock()
	return m.Unlock
}

// isDeleting: proyek sedang dihapus (CancelProject belum dilepas).
func (r *Runner) isDeleting(projectID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleting[projectID] > 0
}

// Hub mengembalikan hub notifikasi event.
func (r *Runner) Hub() *Hub { return r.hub }

// Send memulai giliran baru dengan pesan pengguna text. replacePending=false
// dan ada usulan menunggu → ErrPending.
func (r *Runner) Send(ctx context.Context, projectID int64, text string, replacePending bool) (store.RunStart, error) {
	if r.d.AI == nil || r.closing.Load() {
		return store.RunStart{}, ErrDisabled
	}
	text = strings.TrimSpace(cleanControl(text, 0))
	if text == "" {
		return store.RunStart{}, &TextError{"Tulis pesan dulu."}
	}
	if utf8.RuneCountInString(text) > maxMessageRunes {
		return store.RunStart{}, &TextError{"Pesan terlalu panjang (maksimal 4000 karakter)."}
	}

	// CreateRun sampai register di bawah kunci proyek: Cancel tidak bisa
	// melihat giliran berjalan yang belum punya goroutine.
	unlock := r.lockProject(projectID)
	defer unlock()
	if r.isDeleting(projectID) {
		return store.RunStart{}, ErrNotFound
	}
	active, err := r.d.Store.ActiveRun(ctx, projectID)
	switch {
	case err != nil:
		return store.RunStart{}, err
	case active == nil:
	case active.Status == store.RunBerjalan:
		return store.RunStart{}, ErrBusy
	case !replacePending:
		return store.RunStart{}, ErrPending
	}

	r.mu.Lock()
	if r.running >= r.lim.MaxRunning {
		r.mu.Unlock()
		return store.RunStart{}, ErrTooMany
	}
	r.running++
	r.mu.Unlock()
	conv, err := r.d.Store.ActiveConversation(ctx, projectID)
	if err != nil {
		r.releaseSlot()
		if errors.Is(err, store.ErrNotFound) {
			return store.RunStart{}, ErrNotFound
		}
		return store.RunStart{}, err
	}
	start, err := r.d.Store.CreateRun(ctx, projectID, conv.ID, text, replacePending)
	if err != nil {
		r.releaseSlot()
		switch {
		case errors.Is(err, store.ErrRunActive):
			return store.RunStart{}, ErrBusy
		case errors.Is(err, store.ErrPendingEffects):
			return store.RunStart{}, ErrPending
		case errors.Is(err, store.ErrNotFound):
			return store.RunStart{}, ErrNotFound
		}
		return store.RunStart{}, err
	}

	r.emitClosed(ctx, projectID, start.Cancelled)
	if start.Closed != nil {
		r.emitRun(ctx, *start.Closed, "")
	}
	runID := start.Run.ID
	r.emit(ctx, projectID, &runID, "pesan", map[string]any{
		"message_id": start.Message.ID, "run_id": runID, "teks": start.Message.Content,
	})
	r.emitRun(ctx, start.Run, "")

	e := r.register(projectID, runID)
	r.d.Log.Info("agent giliran mulai", "project_id", projectID, "run_id", runID, "prompt", PromptVersion)
	go r.loop(e, start.Run)
	return start, nil
}

// runEntry adalah pendaftaran satu goroutine giliran (loop atau resume).
type runEntry struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	projectID int64
	runID     int64
	done      chan struct{} // ditutup saat goroutine selesai
	fase      string
}

// register mendaftarkan context, proyek, dan kanal done giliran, lalu
// menambah wg. Pemanggil wajib menjalankan goroutine yang memanggil release.
// Pendaftaran lama runID yang sama (loop yang baru saja menunggu) diganti.
func (r *Runner) register(projectID, runID int64) *runEntry {
	ctx, cancel := context.WithCancelCause(context.Background())
	e := &runEntry{ctx: ctx, cancel: cancel, projectID: projectID, runID: runID, done: make(chan struct{})}
	r.mu.Lock()
	r.runs[runID] = e
	r.wg.Add(1)
	closing := r.closing.Load()
	r.mu.Unlock()
	if closing {
		cancel(errShutdown)
	}
	return e
}

// releaseSlot melepas satu slot dan membangunkan resume yang menunggu.
func (r *Runner) releaseSlot() {
	r.mu.Lock()
	r.running--
	r.mu.Unlock()
	select {
	case r.slotFree <- struct{}{}:
	default:
	}
}

// release membersihkan pendaftaran giliran. holdsSlot = goroutine memegang
// slot yang harus dilepas.
func (r *Runner) release(e *runEntry, holdsSlot *bool) {
	e.cancel(nil)
	r.mu.Lock()
	if r.runs[e.runID] == e {
		delete(r.runs, e.runID)
	}
	r.mu.Unlock()
	close(e.done)
	if *holdsSlot {
		*holdsSlot = false
		r.releaseSlot()
	}
	r.wg.Done()
}

// Cancel menghentikan giliran. Giliran harus milik projectID; selain itu
// ErrNotFound. Giliran menunggu ditutup langsung. Giliran berjalan
// dibatalkan lalu ditunggu berhenti paling lama cancelWait: hasilnya
// status akhir (dibatalkan), ErrNotPending bila giliran keburu selesai
// sendiri, atau masih berjalan bila waktu tunggu habis (status akhir lewat
// stream). Giliran berjalan tanpa goroutine (yatim) ditutup langsung.
func (r *Runner) Cancel(ctx context.Context, projectID, runID int64) (store.AgentRun, error) {
	wctx := context.WithoutCancel(ctx)
	unlock := r.lockProject(projectID)
	run, err := r.d.Store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && run.ProjectID != projectID) {
		unlock()
		return store.AgentRun{}, ErrNotFound
	}
	if err != nil {
		unlock()
		return store.AgentRun{}, err
	}
	switch run.Status {
	case store.RunMenunggu:
		run, err = r.closeRun(wctx, run, store.RunMenunggu)
		unlock()
		return run, err
	case store.RunBerjalan:
	default:
		unlock()
		return run, ErrNotPending
	}
	r.mu.Lock()
	e := r.runs[runID]
	r.mu.Unlock()
	if e == nil {
		// Di bawah kunci proyek, berjalan tanpa goroutine berarti yatim.
		r.d.Log.Warn("giliran asisten yatim ditutup", "project_id", projectID, "run_id", runID)
		run, err = r.closeRun(wctx, run, store.RunBerjalan)
		unlock()
		return run, err
	}
	e.cancel(errCancelled)
	unlock()

	timer := time.NewTimer(cancelWait)
	defer timer.Stop()
	select {
	case <-e.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	run, err = r.d.Store.GetRun(wctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return store.AgentRun{}, ErrNotFound
	}
	if err != nil {
		return store.AgentRun{}, err
	}
	switch run.Status {
	case store.RunBerjalan, store.RunDibatalkan:
		return run, nil
	case store.RunMenunggu:
		// Tidak seharusnya terjadi (peralihan ke menunggu memeriksa
		// pembatalan di bawah kunci proyek); tetap ditutup.
		unlock := r.lockProject(projectID)
		defer unlock()
		return r.closeRun(wctx, run, store.RunMenunggu)
	}
	return run, ErrNotPending
}

// closeRun membatalkan giliran berstatus from (menunggu, atau berjalan yang
// yatim) beserta usulannya yang belum dijalankan. Pemanggil memegang kunci
// proyek. Bila status sudah berubah, status terbaru dikembalikan dengan
// ErrNotPending kecuali sudah dibatalkan.
func (r *Runner) closeRun(ctx context.Context, run store.AgentRun, from string) (store.AgentRun, error) {
	ok, err := r.d.Store.SetRunStatus(ctx, run.ID, []string{from}, store.RunDibatalkan, "")
	if err != nil {
		return store.AgentRun{}, err
	}
	if ok {
		closed, err := r.d.Store.CloseRunEffects(ctx, run.ID, store.EffectDibatalkan, "Dihentikan pengguna.")
		if err != nil {
			return store.AgentRun{}, err
		}
		r.emitClosed(ctx, run.ProjectID, closed)
	}
	run2, err := r.d.Store.GetRun(ctx, run.ID)
	if err != nil {
		return store.AgentRun{}, err
	}
	if ok {
		r.emitRun(ctx, run2, "")
		return run2, nil
	}
	if run2.Status == store.RunDibatalkan {
		return run2, nil
	}
	return run2, ErrNotPending
}

// Answer menyetujui atau menolak satu usulan. Bila semua usulan giliran
// sudah dijawab, giliran dilanjutkan di latar belakang. Sesudah jawaban
// tersimpan, penulisan tidak lagi mengikuti ctx permintaan: klien yang
// putus tidak boleh meninggalkan giliran berjalan tanpa goroutine.
func (r *Runner) Answer(ctx context.Context, projectID, effectID int64, approve bool) (store.AgentEffect, error) {
	unlock := r.lockProject(projectID)
	defer unlock()
	if r.isDeleting(projectID) {
		return store.AgentEffect{}, ErrNotFound
	}
	eff, err := r.d.Store.GetEffect(ctx, effectID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && eff.ProjectID != projectID) {
		return store.AgentEffect{}, ErrNotFound
	}
	if err != nil {
		return store.AgentEffect{}, err
	}
	run, err := r.d.Store.GetRun(ctx, eff.RunID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AgentEffect{}, ErrNotFound
		}
		return store.AgentEffect{}, err
	}
	if run.Status != store.RunMenunggu {
		return store.AgentEffect{}, ErrNotPending
	}
	wctx := context.WithoutCancel(ctx)
	eff, err = r.d.Store.AnswerEffect(wctx, effectID, approve)
	if err != nil {
		return store.AgentEffect{}, err
	}
	if approve {
		r.emitEffect(wctx, projectID, eff)
		r.emitEffectSteps(wctx, projectID, run.ID, []store.AgentEffect{eff}, true)
	} else {
		r.emitClosed(wctx, projectID, []store.AgentEffect{eff})
	}

	effs, err := r.d.Store.RunEffects(wctx, run.ID)
	if err != nil {
		return eff, err
	}
	for _, e := range effs {
		if e.Status == store.EffectDiusulkan {
			return eff, nil
		}
	}
	ok, err := r.d.Store.SetRunStatus(wctx, run.ID, []string{store.RunMenunggu}, store.RunBerjalan, "")
	if err != nil || !ok {
		return eff, err
	}
	// Status sudah berjalan: goroutine wajib didaftarkan apa pun yang
	// terjadi sesudah ini.
	if r2, err := r.d.Store.GetRun(wctx, run.ID); err == nil {
		run = r2
	} else {
		run.Status = store.RunBerjalan
	}
	e := r.register(projectID, run.ID)
	go r.resume(e, run)
	return eff, nil
}

// CancelProject membatalkan semua giliran proyek itu dengan cause
// errProjectDeleted dan menunggu loop-nya selesai paling lama wait.
// Dipanggil handleDeleteProject SEBELUM Store.DeleteProject. Sampai fungsi
// kembalian dipanggil (sesudah penghapusan, berhasil atau tidak), Send,
// Answer, dan NewConversation proyek itu ditolak ErrNotFound sehingga tidak
// ada giliran baru atau giliran menunggu yang dilanjutkan selama
// penghapusan.
func (r *Runner) CancelProject(projectID int64, wait time.Duration) (release func()) {
	unlock := r.lockProject(projectID)
	var chans []chan struct{}
	r.mu.Lock()
	r.deleting[projectID]++
	for _, e := range r.runs {
		if e.projectID != projectID {
			continue
		}
		e.cancel(errProjectDeleted)
		chans = append(chans, e.done)
	}
	r.mu.Unlock()
	unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			r.mu.Lock()
			if r.deleting[projectID]--; r.deleting[projectID] <= 0 {
				delete(r.deleting, projectID)
			}
			r.mu.Unlock()
		})
	}
	if len(chans) == 0 {
		return release
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for _, ch := range chans {
		select {
		case <-ch:
		case <-timer.C:
			r.d.Log.Warn("giliran asisten belum berhenti saat proyek dihapus", "project_id", projectID)
			return release
		}
	}
	return release
}

// NewConversation mengarsipkan percakapan aktif dan membuat yang baru.
// Giliran berjalan → ErrBusy.
func (r *Runner) NewConversation(ctx context.Context, projectID int64) (store.AgentConversation, error) {
	unlock := r.lockProject(projectID)
	defer unlock()
	if r.isDeleting(projectID) {
		return store.AgentConversation{}, ErrNotFound
	}
	active, err := r.d.Store.ActiveRun(ctx, projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AgentConversation{}, ErrNotFound
		}
		return store.AgentConversation{}, err
	}
	if active != nil && active.Status == store.RunBerjalan {
		return store.AgentConversation{}, ErrBusy
	}
	conv, err := r.d.Store.ArchiveConversation(ctx, projectID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrRunActive):
			return store.AgentConversation{}, fmt.Errorf("%w: %w", ErrBusy, err)
		case errors.Is(err, store.ErrNotFound):
			return store.AgentConversation{}, ErrNotFound
		}
		return store.AgentConversation{}, err
	}
	if active != nil {
		wctx := context.WithoutCancel(ctx)
		if effs, err := r.d.Store.RunEffects(wctx, active.ID); err == nil {
			var closed []store.AgentEffect
			for _, e := range effs {
				if e.Status == store.EffectDibatalkan {
					closed = append(closed, e)
				}
			}
			r.emitClosed(wctx, projectID, closed)
		}
		if run, err := r.d.Store.GetRun(wctx, active.ID); err == nil {
			r.emitRun(ctx, run, "")
		}
	}
	r.emit(ctx, projectID, nil, "percakapan", map[string]any{"conversation_id": conv.ID})
	return conv, nil
}

// Shutdown menghentikan semua giliran (dipanggil srv.RegisterOnShutdown).
func (r *Runner) Shutdown() {
	r.mu.Lock()
	r.closing.Store(true)
	for _, e := range r.runs {
		e.cancel(errShutdown)
	}
	r.mu.Unlock()
	r.hub.Close()
}

// Wait menunggu semua loop selesai menulis, atau ctx habis.
func (r *Runner) Wait(ctx context.Context) error {
	ch := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(ch)
	}()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func Recover(ctx context.Context, st *store.Store, log *slog.Logger) error {
	rec, err := st.RecoverAgent(ctx)
	if err != nil {
		return err
	}
	r := New(Deps{Store: st, Log: log})
	uncertain := 0
	changed := map[int64][]store.AgentEffect{}
	var ids []int64
	touch := func(runID int64) {
		if _, ok := changed[runID]; !ok {
			changed[runID] = nil
			ids = append(ids, runID)
		}
	}
	for _, run := range rec.Runs {
		touch(run.ID)
	}
	for _, e := range rec.Effects {
		touch(e.RunID)
		changed[e.RunID] = append(changed[e.RunID], e)
		if e.Status == store.EffectTidakPasti {
			uncertain++
		}
	}
	for _, id := range ids {
		run, err := st.GetRun(ctx, id)
		if err != nil {
			return err
		}
		effs, err := st.RunEffects(ctx, id)
		if err != nil {
			return err
		}
		for _, e := range changed[id] {
			r.emitEffect(ctx, run.ProjectID, e)
		}
		waiting := run.Status == store.RunMenunggu
		r.emitOpenSteps(ctx, run.ProjectID, id, effs, nil, waiting)
		for _, e := range changed[id] {
			if s, ok := effectStep(e); ok {
				r.emitActivity(ctx, run.ProjectID, id, s)
			}
		}
		fase := ""
		if waiting {
			fase = faseMenunggu
		}
		r.emitRun(ctx, run, fase)
	}
	if len(ids) > 0 {
		log.Info("giliran asisten yang terputus dipulihkan", "giliran", len(rec.Runs),
			"usulan_tidak_pasti", uncertain, "usulan_dibatalkan", len(rec.Effects)-uncertain)
	}
	return nil
}
