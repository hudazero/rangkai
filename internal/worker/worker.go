// Package worker menjalankan pekerjaan berat di latar belakang:
// memproses klip yang baru diupload, membuat transkrip, menilai sambungan
// klip dengan AI, dan merender kombinasi.
//
// Antriannya adalah kolom status di database, jadi pekerjaan tidak hilang
// walau server di-restart.
package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/dedup"
	"rangkai/internal/disk"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

// idlePoll adalah jeda pengecekan antrian saat tidak ada sinyal Wake.
const idlePoll = 3 * time.Second

// Options mengatur Worker.
type Options struct {
	// Workers adalah jumlah goroutine (minimal 1).
	Workers int
	// MinFreeBytes: bila sisa disk di folder data kurang dari ini, antrian
	// dijeda sampai ada ruang lagi. 0 mematikan pengecekan.
	MinFreeBytes uint64
	// Dedup menandai klip yang rekamannya sama setelah klip selesai diproses.
	// nil mematikan pengecekan.
	Dedup *dedup.Checker
	// STT membuat transkrip klip untuk subtitle. nil mematikan transkrip.
	// Jangan isi dengan *ai.Client nil: interface berisi pointer nil
	// dianggap aktif.
	STT Transcriber
	// Scorer menilai kecocokan sambungan klip. Biarkan nil bila LLM atau
	// STT tidak aktif. Jangan isi dengan *ai.Client nil.
	Scorer PairScorer
}

// Transcriber membuat transkrip dari file audio. Dipenuhi oleh *ai.Client;
// tes memakai tiruan.
type Transcriber interface {
	Transcribe(ctx context.Context, audioPath string, opts ai.TranscribeOptions) (ai.Transcript, error)
}

// PairScorer menilai satu pasangan klip dengan LLM. Dipenuhi oleh
// *ai.Client; tes memakai tiruan.
type PairScorer interface {
	ScorePair(ctx context.Context, in ai.PairInput) ([]ai.PairIssue, error)
	// ScoreVersion ikut dihitung ke input_key: berubah berarti semua
	// pasangan dinilai ulang.
	ScoreVersion() string
}

// Worker memproses antrian klip dan output dengan beberapa goroutine.
type Worker struct {
	store   *store.Store
	tools   media.Tools
	layout  storage.Layout
	log     *slog.Logger
	opts    Options
	wake    chan struct{}
	sttWake chan struct{}

	// scoreWake membangunkan goroutine penilaian AI. scoreDirty berarti
	// antrian pasangan harus dipindai ulang dari database.
	scoreWake  chan struct{}
	scoreDirty atomic.Bool
	// scorePause adalah waktu (UnixNano) penilaian boleh berjalan lagi;
	// 0 berarti tidak dijeda.
	scorePause atomic.Int64

	mu       sync.Mutex
	paused   string // alasan antrian dijeda; kosong bila berjalan
	scoreMsg string // alasan penilaian AI dijeda terakhir

	// Field di bawah ini hanya disentuh goroutine penilaian. tempFails
	// mencatat kegagalan sementara berturut-turut per input_key (AI terlalu
	// lama menjawab atau error server); hanya di memori, jadi hilang saat
	// restart. scoreAnswers bertambah setiap kali AI menjawab dan
	// scoreLastOK berarti panggilan AI terakhir dijawab; keduanya bukti
	// bahwa layanan AI sehat (lihat handleScoreError).
	scoreJobs    []score.Job
	scoreScanAt  time.Time
	tempFails    map[string]pairFail
	scoreAnswers uint64
	scoreLastOK  bool

	// clipLocks mencegah dua render membakar subtitle klip yang sama
	// bersamaan.
	lockMu    sync.Mutex
	clipLocks map[int64]*clipLock
}

type clipLock struct {
	mu   sync.Mutex
	refs int
}

// New membuat worker.
func New(st *store.Store, tools media.Tools, layout storage.Layout, log *slog.Logger, o Options) *Worker {
	o.Workers = max(1, o.Workers)
	w := &Worker{
		store:     st,
		tools:     tools,
		layout:    layout,
		log:       log,
		opts:      o,
		wake:      make(chan struct{}, o.Workers),
		sttWake:   make(chan struct{}, 1),
		scoreWake: make(chan struct{}, 1),
		tempFails: map[string]pairFail{},
		clipLocks: map[int64]*clipLock{},
	}
	if o.Scorer != nil {
		// Pindai sekali saat start supaya pasangan yang belum dinilai
		// sebelum server mati langsung dikerjakan.
		w.scoreDirty.Store(true)
	}
	return w
}

// Paused mengembalikan alasan antrian sedang dijeda, atau "" bila berjalan.
func (w *Worker) Paused() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.paused
}

// ScorePaused mengembalikan alasan penilaian AI sedang dijeda, atau "" bila
// berjalan.
func (w *Worker) ScorePaused() string {
	if time.Now().UnixNano() >= w.scorePause.Load() {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scoreMsg
}

// Wake memberi tahu worker bahwa ada pekerjaan baru, supaya tidak menunggu
// jeda polling. Penilaian AI dibangunkan lebih dulu karena loop di bawah
// bisa berhenti lebih awal saat kanal render penuh.
func (w *Worker) Wake() {
	w.wakeSTT()
	w.wakeScore()
	for range w.opts.Workers {
		select {
		case w.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (w *Worker) wakeSTT() {
	select {
	case w.sttWake <- struct{}{}:
	default:
	}
}

// Run menjalankan semua goroutine worker sampai ctx dibatalkan. Transkrip
// dan penilaian AI masing-masing dikerjakan satu goroutine tersendiri:
// pekerjaannya kebanyakan menunggu server AI, jadi tidak perlu memakai
// jatah worker render.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range w.opts.Workers {
		wg.Go(func() { poll(ctx, w.wake, w.next) })
	}
	if w.opts.STT != nil {
		wg.Go(func() { poll(ctx, w.sttWake, w.nextTranscript) })
	}
	if w.opts.Scorer != nil {
		wg.Go(func() { poll(ctx, w.scoreWake, w.nextScore) })
	}
	wg.Wait()
}

// poll memanggil next terus selama ada pekerjaan, lalu menunggu sinyal wake
// atau jeda polling.
func poll(ctx context.Context, wake <-chan struct{}, next func(context.Context) bool) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if next(ctx) {
			continue
		}
		timer.Reset(idlePoll)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-timer.C:
		}
	}
}

// next mengerjakan satu pekerjaan. Klip didahulukan karena render
// membutuhkan klip yang sudah siap. Mengembalikan false bila antrian kosong.
func (w *Worker) next(ctx context.Context) bool {
	if !w.enoughDisk() {
		return false
	}

	clip, ok, err := w.store.ClaimQueuedClip(ctx)
	if err != nil {
		w.logClaimError(ctx, err)
		return false
	}
	if ok {
		w.processClip(ctx, clip)
		return true
	}

	out, ok, err := w.store.ClaimQueuedOutput(ctx)
	if err != nil {
		w.logClaimError(ctx, err)
		return false
	}
	if ok {
		w.renderOutput(ctx, out)
		return true
	}
	return false
}

// enoughDisk memeriksa sisa ruang disk sebelum mengambil pekerjaan, dan
// mencatat perubahan status jeda ke log. Bila sisa ruang tidak bisa dibaca,
// antrian tetap berjalan: lebih baik tetap bekerja daripada macet diam-diam.
func (w *Worker) enoughDisk() bool {
	if w.opts.MinFreeBytes == 0 {
		return true
	}
	var reason string
	free, err := disk.Free(w.layout.Root)
	if err == nil && free < w.opts.MinFreeBytes {
		reason = fmt.Sprintf("Antrian dijeda: sisa ruang disk %d MB, minimal %d MB. "+
			"Hapus proyek atau hasil render yang tidak dipakai; antrian lanjut otomatis.",
			free/disk.MB, w.opts.MinFreeBytes/disk.MB)
	}

	w.mu.Lock()
	was := w.paused
	w.paused = reason
	w.mu.Unlock()

	switch {
	case err != nil:
		w.log.Warn("gagal membaca sisa ruang disk", "err", err)
	case reason != "" && was == "":
		w.log.Warn("antrian dijeda: disk hampir penuh", "sisa_mb", free/disk.MB, "minimal_mb", w.opts.MinFreeBytes/disk.MB)
	case reason == "" && was != "":
		w.log.Info("antrian dilanjutkan: ruang disk cukup lagi", "sisa_mb", free/disk.MB)
	}
	return reason == ""
}

func (w *Worker) logClaimError(ctx context.Context, err error) {
	if ctx.Err() == nil {
		w.log.Error("gagal membaca antrian", "err", err)
	}
}

func (w *Worker) processClip(ctx context.Context, c store.Clip) {
	start := time.Now()
	log := w.log.With("klip", c.ID, "label", c.Label, "proyek", c.ProjectID)

	info, err := w.normalizeClip(ctx, c)
	if err != nil {
		if ctx.Err() != nil {
			// Server dimatikan: kembalikan ke antrian supaya dilanjutkan nanti.
			w.afterShutdown(func(ctx context.Context) error { return w.store.RequeueClip(ctx, c.ID) })
			return
		}
		log.Warn("klip gagal diproses", "err", err)
		if err := w.store.FailClip(ctx, c.ID, media.NormVersion, redactRoot(err.Error(), w.layout.Root)); err != nil {
			log.Error("gagal menyimpan status klip", "err", err)
		}
		return
	}

	found, err := w.store.FinishClip(ctx, c.ID, info)
	if err != nil {
		log.Error("gagal menyimpan hasil klip", "err", err)
		return
	}
	if !found {
		// Klip dihapus selagi diproses. Di Windows file yang sedang dibaca
		// ffmpeg tidak bisa dihapus oleh handler, jadi bereskan di sini.
		removeFile(log, w.layout.Clip(c.ProjectID, c.ID))
		removeFile(log, w.layout.Upload(c.ProjectID, c.ID, c.OriginalName))
		for _, p := range w.layout.ClipDerived(c.ProjectID, c.ID) {
			removeFile(log, p)
		}
		return
	}
	if w.opts.STT != nil && info.HasAudio {
		w.wakeSTT()
	}
	log.Info("klip siap", "durasi", fmt.Sprintf("%.1fs", info.DurationSec),
		"pangkas", fmt.Sprintf("%.2fs+%.2fs", info.TrimStartSec, info.TrimEndSec),
		"waktu", time.Since(start).Round(time.Millisecond))

	if w.opts.Dedup != nil {
		if err := w.opts.Dedup.Recheck(ctx, c.ProjectID); err != nil && ctx.Err() == nil {
			log.Error("gagal memeriksa duplikat", "err", err)
		}
	}
}

func (w *Worker) normalizeClip(ctx context.Context, c store.Clip) (store.ClipMedia, error) {
	project, err := w.store.GetProject(ctx, c.ProjectID)
	if err != nil {
		return store.ClipMedia{}, fmt.Errorf("membaca proyek: %w", err)
	}

	in := w.layout.Upload(c.ProjectID, c.ID, c.OriginalName)
	p, err := w.tools.Probe(ctx, in)
	if err != nil {
		if errors.Is(err, media.ErrNoVideo) {
			return store.ClipMedia{}, err
		}
		return store.ClipMedia{}, fmt.Errorf("file tidak bisa dibaca sebagai video: %w", err)
	}

	plan, err := w.tools.Plan(ctx, in, p, project.TrimSilence)
	if err != nil {
		return store.ClipMedia{}, err
	}

	final := w.layout.Clip(c.ProjectID, c.ID)
	tmp := final + ".tmp"
	defer os.Remove(tmp)

	opts := media.NormalizeOptions{Width: project.Width, Height: project.Height, FPS: project.FPS}
	if err := w.tools.Normalize(ctx, in, tmp, p, plan, opts); err != nil {
		return store.ClipMedia{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return store.ClipMedia{}, fmt.Errorf("menyimpan klip: %w", err)
	}

	info := store.ClipMedia{
		DurationSec:  plan.OutputDuration(p.Duration, project.FPS),
		SrcWidth:     p.Width,
		SrcHeight:    p.Height,
		SrcFPS:       p.FPS,
		HasAudio:     p.HasAudio(),
		TrimStartSec: plan.Start,
		TrimEndSec:   plan.TrimEnd(p.Duration),
		LoudnessLUFS: plan.LoudnessLUFS,
		NormVersion:  media.NormVersion,
		// Diantrikan dalam UPDATE yang sama dengan status siap, supaya output
		// bersubtitle tidak sempat dirender sebelum transkripnya ada.
		QueueTranscript: w.opts.STT != nil,
	}

	// Sidik jari hanya untuk deteksi duplikat: kalau gagal, klip tetap bisa
	// dipakai, hanya tidak ikut dicek.
	if fp, err := w.tools.Fingerprint(ctx, final); err != nil {
		if ctx.Err() != nil {
			return store.ClipMedia{}, ctx.Err()
		}
		w.log.Warn("gagal membuat sidik jari klip", "klip", c.ID, "err", err)
	} else if info.Fingerprint, err = fp.MarshalBinary(); err != nil {
		w.log.Warn("gagal menyimpan sidik jari klip", "klip", c.ID, "err", err)
	}
	return info, nil
}

func (w *Worker) renderOutput(ctx context.Context, o store.Output) {
	start := time.Now()
	log := w.log.With("output", o.ID, "label", o.Label, "proyek", o.ProjectID)

	duration, size, err := w.concatOutput(ctx, o)
	if err != nil {
		if ctx.Err() != nil {
			w.afterShutdown(func(ctx context.Context) error { return w.store.RequeueOutput(ctx, o.ID) })
			return
		}
		log.Warn("render gagal", "err", err)
		if err := w.store.FailOutput(ctx, o.ID, o.Rev, redactRoot(err.Error(), w.layout.Root)); err != nil {
			log.Error("gagal menyimpan status output", "err", err)
		}
		return
	}

	found, err := w.store.FinishOutput(ctx, o.ID, o.Rev, duration, size)
	if err != nil {
		log.Error("gagal menyimpan hasil output", "err", err)
		return
	}
	if !found {
		removeFile(log, w.layout.Output(o.ProjectID, o.ID))
		return
	}
	log.Info("render selesai", "durasi", fmt.Sprintf("%.1fs", duration), "waktu", time.Since(start).Round(time.Millisecond))
}

func (w *Worker) concatOutput(ctx context.Context, o store.Output) (duration float64, size int64, err error) {
	var project store.Project
	if o.Subtitles {
		if project, err = w.store.GetProject(ctx, o.ProjectID); err != nil {
			return 0, 0, fmt.Errorf("membaca proyek: %w", err)
		}
	}
	var inputs []string
	for _, id := range o.ClipIDs() {
		c, err := w.store.GetClip(ctx, id)
		if err != nil {
			return 0, 0, fmt.Errorf("klip %d tidak ditemukan: %w", id, err)
		}
		if c.Status != store.ClipReady {
			return 0, 0, fmt.Errorf("klip %s belum siap (status %s)", c.Label, c.Status)
		}
		in := w.layout.Clip(c.ProjectID, c.ID)
		if o.Subtitles {
			if in, err = w.subtitledClip(ctx, project, c); err != nil {
				return 0, 0, err
			}
		}
		inputs = append(inputs, in)
	}

	final := w.layout.Output(o.ProjectID, o.ID)
	tmp := final + ".tmp"
	defer os.Remove(tmp)

	if err := w.tools.Concat(ctx, inputs, tmp); err != nil {
		return 0, 0, err
	}
	p, err := w.tools.Probe(ctx, tmp)
	if err != nil {
		return 0, 0, fmt.Errorf("memeriksa hasil render: %w", err)
	}
	info, err := os.Stat(tmp)
	if err != nil {
		return 0, 0, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return 0, 0, fmt.Errorf("menyimpan hasil render: %w", err)
	}
	return p.Duration, info.Size(), nil
}

// nextTranscript membuat satu transkrip. Mengembalikan false bila antrian
// kosong atau antrian sedang dijeda karena disk hampir penuh.
func (w *Worker) nextTranscript(ctx context.Context) bool {
	if w.Paused() != "" {
		return false
	}
	c, ok, err := w.store.ClaimTranscript(ctx)
	if err != nil {
		w.logClaimError(ctx, err)
		return false
	}
	if !ok {
		return false
	}
	w.transcribeClip(ctx, c)
	return true
}

func (w *Worker) transcribeClip(ctx context.Context, c store.Clip) {
	start := time.Now()
	log := w.log.With("klip", c.ID, "label", c.Label, "proyek", c.ProjectID)

	lang, segs, err := w.transcribe(ctx, c)
	if err != nil {
		if ctx.Err() != nil {
			w.afterShutdown(func(ctx context.Context) error { return w.store.RequeueTranscript(ctx, c.ID) })
			return
		}
		log.Warn("transkrip gagal", "err", err)
		if err := w.store.FailTranscript(ctx, c.ID, redactRoot(err.Error(), w.layout.Root)); err != nil {
			log.Error("gagal menyimpan status transkrip", "err", err)
		}
		// Output bersubtitle yang menunggu klip ini sekarang bisa diproses
		// (dan gagal dengan pesan yang jelas).
		w.Wake()
		return
	}

	found, err := w.store.FinishTranscript(ctx, c.ID, lang, segs)
	if err != nil {
		log.Error("gagal menyimpan transkrip", "err", err)
		return
	}
	if !found {
		log.Info("transkrip dibuang: klip dihapus atau diproses ulang selama transkrip berjalan")
		return
	}
	log.Info("transkrip selesai", "bahasa", lang, "segmen", len(segs), "waktu", time.Since(start).Round(time.Millisecond))
	w.Wake()
}

// transcribe mengambil audio klip yang sudah dinormalisasi (jadi waktunya
// cocok dengan klip yang dirender), mengirimnya ke server STT, lalu membuang
// segmen yang kemungkinan halusinasi di bagian tanpa suara.
func (w *Worker) transcribe(ctx context.Context, c store.Clip) (lang string, segs []subtitle.Segment, err error) {
	audio := w.layout.TranscriptAudio(c.ProjectID, c.ID)
	defer os.Remove(audio)
	if err := w.tools.ExtractAudio(ctx, w.layout.Clip(c.ProjectID, c.ID), audio); err != nil {
		return "", nil, fmt.Errorf("mengambil audio klip: %w", err)
	}
	t, err := w.opts.STT.Transcribe(ctx, audio, ai.TranscribeOptions{})
	if err != nil {
		return "", nil, err
	}
	segs = []subtitle.Segment{}
	for _, s := range t.Segments {
		text := strings.Join(strings.Fields(s.Text), " ")
		if text == "" || s.LikelySilence() {
			continue
		}
		segs = append(segs, subtitle.Segment{Start: s.Start, End: s.End, Text: text})
	}
	return t.Language, segs, nil
}

// subtitledClip mengembalikan path klip dengan subtitle yang sudah dibakar,
// dan membuatnya bila belum ada. Hasilnya dipakai ulang oleh semua
// kombinasi yang memakai klip ini. Klip tanpa ucapan dipakai apa adanya.
func (w *Worker) subtitledClip(ctx context.Context, p store.Project, c store.Clip) (string, error) {
	plain := w.layout.Clip(c.ProjectID, c.ID)
	switch c.TranscriptStatus {
	case store.TranscriptDone:
	case store.TranscriptSkipped:
		return plain, nil // klip tanpa audio
	case store.TranscriptFailed:
		return "", fmt.Errorf("transkrip klip %s gagal: %s. Ulangi transkrip klip itu; video ini dirender ulang otomatis setelahnya",
			c.Label, c.TranscriptError)
	default:
		return "", fmt.Errorf("klip %s belum punya transkrip (status %s); pastikan RANGKAI_STT_MODEL diisi", c.Label, c.TranscriptStatus)
	}

	chunks := subtitle.Chunk(c.TranscriptSegments, subtitle.MaxChunkChars, c.DurationSec)
	if len(chunks) == 0 {
		return plain, nil
	}
	ass := subtitle.ASS(chunks, subtitle.StyleFor(p.Width, p.Height))

	// Kunci file ikut memuat ukuran dan waktu ubah klip dasar: bila klip
	// dinormalisasi ulang, hasil bakar lama tidak boleh terpakai walau
	// teksnya sama.
	fi, err := os.Stat(plain)
	if err != nil {
		return "", fmt.Errorf("klip %s: %w", c.Label, err)
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d|%d|%d\n", p.FPS, fi.Size(), fi.ModTime().UnixNano())
	h.Write([]byte(ass))
	key := hex.EncodeToString(h.Sum(nil)[:6])
	out := w.layout.SubtitledClip(c.ProjectID, c.ID, key)

	unlock := w.lockClip(c.ID)
	defer unlock()
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}

	assPath := strings.TrimSuffix(out, ".mp4") + ".ass"
	if err := os.WriteFile(assPath, []byte(ass), 0o644); err != nil {
		return "", fmt.Errorf("menulis subtitle klip %s: %w", c.Label, err)
	}
	tmp := out + ".tmp"
	defer os.Remove(tmp)
	if err := w.tools.BurnSubtitles(ctx, plain, assPath, tmp, p.FPS); err != nil {
		return "", fmt.Errorf("membakar subtitle klip %s: %w", c.Label, err)
	}
	if err := os.Rename(tmp, out); err != nil {
		return "", fmt.Errorf("menyimpan klip bersubtitle %s: %w", c.Label, err)
	}

	// Versi lama tidak terpakai lagi. Render lain yang kebetulan masih
	// membacanya sudah ditandai untuk dirender ulang saat transkrip berubah.
	for _, old := range w.layout.ClipDerived(c.ProjectID, c.ID) {
		if old != out && old != assPath && !strings.HasSuffix(old, ".stt.flac") {
			removeFile(w.log, old)
		}
	}
	return out, nil
}

// lockClip mengunci satu klip dan mengembalikan fungsi pembukanya.
func (w *Worker) lockClip(id int64) (unlock func()) {
	w.lockMu.Lock()
	l := w.clipLocks[id]
	if l == nil {
		l = &clipLock{}
		w.clipLocks[id] = l
	}
	l.refs++
	w.lockMu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		w.lockMu.Lock()
		if l.refs--; l.refs == 0 {
			delete(w.clipLocks, id)
		}
		w.lockMu.Unlock()
	}
}

// afterShutdown menjalankan fn dengan context baru yang singkat, karena ctx
// utama sudah dibatalkan saat server dimatikan.
func (w *Worker) afterShutdown(fn func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := fn(ctx); err != nil {
		w.log.Error("gagal mengembalikan pekerjaan ke antrian", "err", err)
	}
}

// redactRoot membuang path absolut folder data dari pesan error sebelum
// disimpan, karena pesan itu tampil di UI. stderr ffmpeg/ffprobe memuat path
// file lengkap; yang tersisa cukup path di dalam folder data, misalnya
// "projects/1/uploads/4.mp4". Log server tetap menyimpan pesan aslinya.
//
// Hanya bentuk absolut yang diganti: path relatif tidak membocorkan apa pun,
// dan mengganti kata seperti "data" bisa merusak pesan ffmpeg.
func redactRoot(msg, root string) string {
	abs, err := filepath.Abs(root)
	if err != nil || root == "" {
		return msg
	}
	abs = strings.TrimRight(abs, `\/`)
	if abs == "" {
		return msg // root adalah "/": tidak ada yang bisa disembunyikan
	}
	// Daftar file concat memakai garis miring biasa, jadi ganti kedua bentuk.
	for _, prefix := range []string{abs, filepath.ToSlash(abs)} {
		for _, sep := range []string{`\`, "/"} {
			msg = strings.ReplaceAll(msg, prefix+sep, "")
		}
	}
	return msg
}

func removeFile(log *slog.Logger, path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("gagal menghapus file", "path", path, "err", err)
	}
}
