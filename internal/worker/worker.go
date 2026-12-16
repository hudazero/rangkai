// Package worker menjalankan pekerjaan berat di latar belakang:
// memproses klip yang baru diupload, membuat transkrip, menilai sambungan
// klip dengan AI, dan merender kombinasi.
//
// Antriannya adalah kolom status di database, jadi pekerjaan tidak hilang
// walau server di-restart.
package worker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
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

const (
	// visualTimeout membatasi satu langkah pemeriksaan visual (kartu atau
	// detektor) supaya file aneh tidak menahan worker.
	visualTimeout = 60 * time.Second
	// maxVisualErrRunes membatasi panjang visual_error yang disimpan.
	maxVisualErrRunes = 300
)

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

type clipDescriber interface {
	DescribeClip(context.Context, []byte, []float64) (ai.Visual, error)
}

// Transcriber membuat transkrip dari file audio. Dipenuhi oleh *ai.Client;
// tes memakai tiruan.
type Transcriber interface {
	Transcribe(ctx context.Context, audioPath string, opts ai.TranscribeOptions) (ai.Transcript, error)
}

// PairScorer menilai satu pasangan klip dan mengurutkan lanjutan satu klip
// asal dengan LLM. Dipenuhi oleh *ai.Client; tes memakai tiruan.
type PairScorer interface {
	ScorePair(ctx context.Context, in ai.PairInput) ([]ai.PairIssue, error)
	// ScoreVersion ikut dihitung ke input_key: berubah berarti semua
	// pasangan dinilai ulang.
	ScoreVersion() string
	// RankSlot mengurutkan semua kandidat segmen berikutnya sebagai
	// lanjutan satu klip asal.
	RankSlot(ctx context.Context, in ai.RankInput) ([]ai.RankItem, error)
	// RankVersion ikut dihitung ke input_key slot, terpisah dari
	// ScoreVersion. "" berarti slot tidak diurutkan.
	RankVersion() string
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

	visionSkip    map[int64]int64
	visionFails   map[int64]visionFail
	visionRejects int
	visionOff     bool
	visionRetry   time.Time
	visionLimited bool

	// Field di bawah ini hanya disentuh goroutine penilaian. tempFails
	// mencatat kegagalan sementara berturut-turut per input_key (AI terlalu
	// lama menjawab atau error server); hanya di memori, jadi hilang saat
	// restart. scoreAnswers bertambah setiap kali AI menjawab dan
	// scoreLastOK berarti panggilan AI terakhir dijawab; keduanya bukti
	// bahwa layanan AI sehat (lihat handleScoreError). rankJobs (urutan
	// lanjutan) selalu dikerjakan sebelum scoreJobs (pasangan).
	rankJobs     []score.RankJob
	describer    clipDescriber
	visionJobs   []visionJob
	edgeRejects  int
	rankChanged  bool
	scoreJobs    []score.Job
	scoreScanAt  time.Time
	tempFails    map[string]pairFail
	scoreAnswers uint64
	scoreLastOK  bool

	// renderMu memastikan hanya satu output dirender pada satu waktu,
	// walaupun Workers lebih dari satu: output diambil satu per satu sesuai
	// urutan antrian (queue_pos, lihat store.ClaimQueuedOutput), jadi
	// kartu video muncul berurutan. Goroutine lain tetap memproses klip dan
	// pemeriksaan visual selama satu render berjalan.
	renderMu sync.Mutex

	// clipLocks mencegah dua render membakar subtitle klip yang sama
	// bersamaan, dan pemeriksaan visual menulis kartu klip yang sama
	// bersamaan.
	lockMu    sync.Mutex
	clipLocks map[int64]*clipLock

	// visualBusy berisi klip yang sedang di-backfill goroutine render lain;
	// visualSkip berisi klip yang hasil backfill-nya gagal disimpan, supaya
	// tidak diambil terus sampai restart. Keduanya dilindungi visualMu.
	visualMu   sync.Mutex
	visualBusy map[int64]bool
	visualSkip map[int64]bool
}

type clipLock struct {
	mu   sync.Mutex
	refs int
}

// New membuat worker.
func New(st *store.Store, tools media.Tools, layout storage.Layout, log *slog.Logger, o Options) *Worker {
	o.Workers = max(1, o.Workers)
	w := &Worker{
		store:       st,
		tools:       tools,
		layout:      layout,
		log:         log,
		opts:        o,
		wake:        make(chan struct{}, o.Workers),
		sttWake:     make(chan struct{}, 1),
		scoreWake:   make(chan struct{}, 1),
		tempFails:   map[string]pairFail{},
		visionSkip:  map[int64]int64{},
		visionFails: map[int64]visionFail{},
		clipLocks:   map[int64]*clipLock{},
		visualBusy:  map[int64]bool{},
		visualSkip:  map[int64]bool{},
	}
	if o.Scorer != nil {
		w.describer, _ = o.Scorer.(clipDescriber)
		// Pindai sekali saat start supaya pasangan dan slot yang belum
		// dinilai sebelum server mati langsung dikerjakan.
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
// membutuhkan klip yang sudah siap; pemeriksaan visual klip lama (backfill)
// paling akhir supaya tidak bersaing dengan render. Output hanya diambil
// bila tidak ada output lain yang sedang dirender (renderMu). Mengembalikan
// false bila antrian kosong.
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

	rendered, err := w.nextOutput(ctx)
	if err != nil {
		w.logClaimError(ctx, err)
		return false
	}
	if rendered {
		return true
	}
	return w.backfillVisual(ctx)
}

// nextOutput mengambil dan merender satu output dari antrian, satu per
// satu. Bila goroutine lain sedang merender, langsung kembali tanpa
// mengambil apa pun supaya goroutine ini bisa mengerjakan backfill visual;
// goroutine yang sedang merender akan mengambil output berikutnya sendiri
// setelah selesai.
func (w *Worker) nextOutput(ctx context.Context) (rendered bool, err error) {
	if !w.renderMu.TryLock() {
		return false, nil
	}
	defer w.renderMu.Unlock()
	out, ok, err := w.store.ClaimQueuedOutput(ctx)
	if err != nil || !ok {
		return false, err
	}
	w.renderOutput(ctx, out)
	return true, nil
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
		if errors.Is(err, errClipInUse) {
			// File klip lama masih dibuka proses lain (biasanya render di
			// Windows). Bukan kegagalan klip: antrikan ulang tanpa menambah
			// attempts dan coba lagi sebentar lagi.
			log.Warn("file klip masih dipakai, normalisasi diulang", "err", err)
			w.afterShutdown(func(ctx context.Context) error { return w.store.RequeueClip(ctx, c.ID) })
			time.AfterFunc(inUseRetryDelay, w.Wake)
			return
		}
		log.Warn("klip gagal diproses", "err", err)
		removeFile(log, w.layout.ClipCard(c.ProjectID, c.ID))
		if err := w.store.FailClip(ctx, c.ID, media.NormVersion, redactRoot(err.Error(), w.layout.Root)); err != nil {
			log.Error("gagal menyimpan status klip", "err", err)
		}
		return
	}

	found, ok := w.saveClip(ctx, log, c.ID, info)
	if !ok {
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
	if w.opts.Scorer != nil {
		w.wakeScore()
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

	// Potongan manual (edit_*) menggantikan pangkas jeda otomatis; volume
	// tambahan ditambahkan ke penguatan normalisasi.
	plan, err := w.tools.PlanWith(ctx, in, p, media.PlanOptions{
		TrimSilence: project.TrimSilence,
		Window:      editWindow(c, p.Duration),
		ExtraGainDB: c.EditGainDB,
	})
	if err != nil {
		return store.ClipMedia{}, err
	}

	final := w.layout.Clip(c.ProjectID, c.ID)
	tmp := tempPath(final)
	defer os.Remove(tmp)

	opts := media.NormalizeOptions{Width: project.Width, Height: project.Height, FPS: project.FPS}
	if err := w.tools.Normalize(ctx, in, tmp, p, plan, opts); err != nil {
		return store.ClipMedia{}, err
	}
	if err := renameRetry(ctx, tmp, final); err != nil {
		return store.ClipMedia{}, err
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
		SrcDuration:     p.Duration,
	}
	// c adalah baris saat klaim, jadi berisi nilai lama sebelum diproses.
	same := sameSpan(c, plan, info.DurationSec)
	info.KeepTranscript = same && c.TranscriptStatus == store.TranscriptDone
	info.KeepVision = same && c.NormVersion == media.NormVersion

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

	// Kartu visual dan detektor hanya informasi: kegagalannya dicatat di
	// visual_error, klip tetap siap.
	info.Visual = w.inspectVisual(ctx, c, final, info.DurationSec)
	if ctx.Err() != nil {
		return store.ClipMedia{}, ctx.Err()
	}
	return info, nil
}

// editWindow mengubah potongan manual klip menjadi jendela media. nil bila
// klip tidak dipotong manual; batas yang kosong berarti awal (0) atau akhir
// file asli (total).
func editWindow(c store.Clip, total float64) *media.Window {
	if c.EditStart == nil && c.EditEnd == nil {
		return nil
	}
	win := media.Window{Start: 0, End: total}
	if c.EditStart != nil {
		win.Start = *c.EditStart
	}
	if c.EditEnd != nil {
		win.End = *c.EditEnd
	}
	return &win
}

// sameSpan: bagian file asli yang dipakai tidak berubah (awal dan durasi sama
// dalam 1 ms), misalnya saat hanya volume yang diubah. Transkrip dan analisis
// gambar lama masih cocok. c adalah baris klaim (nilai lama).
func sameSpan(c store.Clip, plan media.Plan, dur float64) bool {
	const eps = 0.001
	return math.Abs(plan.Start-c.TrimStartSec) <= eps &&
		math.Abs(dur-c.DurationSec) <= eps
}

// errClipInUse menandai file klip yang tidak bisa diganti karena masih
// dibuka proses lain setelah semua percobaan renameRetry.
var errClipInUse = errors.New("file klip masih dipakai proses lain")

// Variabel paket supaya tes bisa menyuntik rename palsu dan jeda pendek.
var (
	// rename dipakai renameRetry; os.Rename di produksi.
	rename = os.Rename
	// renameFirstDelay adalah jeda sebelum percobaan kedua; naik dua kali
	// lipat sampai renameMaxDelay.
	renameFirstDelay = 200 * time.Millisecond
	renameMaxDelay   = 2 * time.Second
	// inUseRetryDelay adalah jeda sebelum worker dibangunkan lagi setelah
	// klip diantrikan ulang karena filenya masih dipakai.
	inUseRetryDelay = 5 * time.Second
)

// renameMaxAttempts adalah jumlah percobaan rename. Dengan jeda 200 ms naik
// dua kali lipat sampai 2 dtk, totalnya sekitar 13 dtk (≤ 15 dtk).
const renameMaxAttempts = 10

// renameRetry mengganti final dengan tmp. Di Windows rename ke file yang
// sedang dibuka (misalnya dibaca FFmpeg render) bisa gagal sementara, jadi
// galat rename diulang dengan jeda bertambah. File sementara yang hilang
// tidak diulang. Berhenti bila ctx selesai (mengembalikan ctx.Err()). Bila
// semua percobaan gagal, galatnya membungkus errClipInUse.
func renameRetry(ctx context.Context, tmp, final string) error {
	delay := renameFirstDelay
	var err error
	for i := range renameMaxAttempts {
		if i > 0 {
			t := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
			delay = min(delay*2, renameMaxDelay)
		}
		if err = rename(tmp, final); err == nil {
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("menyimpan klip: %w", err)
		}
	}
	return fmt.Errorf("menyimpan klip: %w: %w", errClipInUse, err)
}

func tempPath(final string) string {
	return fmt.Sprintf("%s.%s.tmp", final, strings.ToLower(rand.Text()[:10]))
}

// inspectVisual membuat kartu visual 2x2 dan menjalankan detektor awal hitam
// / akhir beku untuk klip yang baru dinormalisasi (path, durasi dur).
// Kegagalan tidak pernah membuat klip gagal: hasilnya tetap bertanda versi
// media.VisualVersion dengan alasan di Error, supaya backfill tidak
// mengulangnya. Bila ctx dibatalkan hasilnya kosong dan tidak berarti apa-apa.
func (w *Worker) inspectVisual(ctx context.Context, c store.Clip, path string, dur float64) store.ClipVisual {
	log := w.log.With("klip", c.ID, "label", c.Label, "proyek", c.ProjectID)
	unlock := w.lockClip(c.ID)
	defer unlock()

	card := w.layout.ClipCard(c.ProjectID, c.ID)
	tmp := tempPath(card)
	defer os.Remove(tmp)

	v, msgs := w.runVisual(ctx, log, path, dur, tmp)
	if ctx.Err() != nil {
		return store.ClipVisual{}
	}
	if v.HasCard {
		if err := renameRetry(ctx, tmp, card); err != nil {
			if ctx.Err() != nil {
				return store.ClipVisual{}
			}
			log.Warn("gagal menyimpan kartu visual klip", "err", err)
			v.HasCard = false
			msgs = append(msgs, "Kartu visual gagal disimpan: "+err.Error())
		}
	}
	if !v.HasCard {
		// Kartu lama milik file klip sebelumnya tidak boleh tampil lagi.
		removeFile(log, card)
	}
	v.Error = w.visualErrText(msgs)
	return v
}

// runVisual menulis kartu visual ke tmp lalu menjalankan detektor, masing-
// masing dibatasi visualTimeout. HasCard berarti tmp berisi kartu baru yang
// belum dipindah ke tempatnya; bila gagal, tmp sudah dihapus. msgs berisi
// pesan gagal per langkah yang belum diredaksi (lihat visualErrText). Bila
// ctx dibatalkan, pemanggil harus membuang hasilnya.
func (w *Worker) runVisual(ctx context.Context, log *slog.Logger, path string, dur float64, tmp string) (v store.ClipVisual, msgs []string) {
	v.Version = media.VisualVersion

	stepCtx, cancel := context.WithTimeout(ctx, visualTimeout)
	err := w.tools.MakeCard(stepCtx, path, dur, tmp)
	cancel()
	if ctx.Err() != nil {
		removeFile(log, tmp)
		return v, nil
	}
	if err != nil {
		removeFile(log, tmp)
		log.Warn("gagal membuat kartu visual klip", "err", err)
		msgs = append(msgs, "Kartu visual gagal dibuat: "+visualStepErr(err))
	} else {
		v.HasCard = true
	}

	stepCtx, cancel = context.WithTimeout(ctx, visualTimeout)
	check, err := w.tools.CheckVisual(stepCtx, path, dur)
	cancel()
	if ctx.Err() != nil {
		return v, msgs
	}
	if err != nil {
		log.Warn("gagal memeriksa visual klip", "err", err)
		msgs = append(msgs, "Pemeriksaan visual gagal: "+visualStepErr(err))
	} else {
		v.BlackStart, v.FrozenEnd = check.BlackStart, check.FrozenEnd
	}
	return v, msgs
}

// visualStepErr menulis error satu langkah visual untuk pengguna. Batas
// waktu ditulis dengan kata-kata, bukan "context deadline exceeded".
func visualStepErr(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("waktu habis (%d detik)", int(visualTimeout/time.Second))
	}
	return err.Error()
}

// visualErrText menggabungkan pesan gagal pemeriksaan visual menjadi
// visual_error: path folder data dibuang (pesan ini tampil di UI, sama
// seperti FailClip), spasi dirapikan, lalu dipotong maxVisualErrRunes rune.
// "" bila tidak ada pesan.
func (w *Worker) visualErrText(msgs []string) string {
	if len(msgs) == 0 {
		return ""
	}
	s := redactRoot(strings.Join(msgs, "; "), w.layout.Root)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxVisualErrRunes {
		return string(r[:maxVisualErrRunes]) + "…"
	}
	return s
}

// maxVisualSkip membatasi jumlah id yang dikirim ke NextVisualBackfill.
const maxVisualSkip = 200

// backfillVisual memeriksa visual satu klip siap yang belum diperiksa
// dengan media.VisualVersion (klip dari sebelum fitur ini ada, atau versi
// pemeriksaannya sudah lama). Hasil gagal tetap disimpan dengan versi baru
// supaya tidak diulang. Mengembalikan false bila tidak ada klip yang perlu
// diperiksa.
func (w *Worker) backfillVisual(ctx context.Context) bool {
	w.visualMu.Lock()
	skip := make([]int64, 0, len(w.visualBusy)+len(w.visualSkip))
	for id := range w.visualBusy {
		skip = append(skip, id)
	}
	for id := range w.visualSkip {
		if !w.visualBusy[id] {
			skip = append(skip, id)
		}
	}
	w.visualMu.Unlock()
	if len(skip) > maxVisualSkip {
		skip = skip[:maxVisualSkip]
	}

	c, ok, err := w.store.NextVisualBackfill(ctx, media.VisualVersion, skip)
	if err != nil {
		w.logClaimError(ctx, err)
		return false
	}
	if !ok {
		return false
	}

	w.visualMu.Lock()
	if w.visualBusy[c.ID] {
		// Daftar skip terpotong dan goroutine lain sedang memeriksa klip ini.
		w.visualMu.Unlock()
		return false
	}
	w.visualBusy[c.ID] = true
	w.visualMu.Unlock()
	defer func() {
		w.visualMu.Lock()
		delete(w.visualBusy, c.ID)
		w.visualMu.Unlock()
	}()

	w.backfillClip(ctx, c)
	return ctx.Err() == nil
}

// backfillClip memeriksa visual satu klip lalu menyimpannya dengan
// SaveVisual. Kartu dipindah ke tempatnya sebelum hasil disimpan, jadi
// has_card=1 di database tidak pernah menunjuk file yang belum ada.
func (w *Worker) backfillClip(ctx context.Context, c store.Clip) {
	log := w.log.With("klip", c.ID, "label", c.Label, "proyek", c.ProjectID)
	path := w.layout.Clip(c.ProjectID, c.ID)
	card := w.layout.ClipCard(c.ProjectID, c.ID)

	// Lock dipegang dari pembuatan kartu sampai SaveVisual, sama dengan
	// normalisasi ulang yang menulis kartu di bawah lock yang sama.
	unlock := w.lockClip(c.ID)
	defer unlock()

	fresh, err := w.store.GetClip(ctx, c.ID)
	if err != nil || fresh.Status != store.ClipReady || fresh.VisualVersion >= media.VisualVersion {
		return
	}
	c = fresh

	var v store.ClipVisual
	if _, err := os.Stat(path); err != nil {
		log.Warn("file klip tidak ditemukan untuk pemeriksaan visual", "err", err)
		v = store.ClipVisual{Version: media.VisualVersion, Error: "File klip tidak ditemukan."}
	} else {
		tmp := tempPath(card)
		defer os.Remove(tmp)
		var msgs []string
		v, msgs = w.runVisual(ctx, log, path, c.DurationSec, tmp)
		if ctx.Err() != nil {
			return
		}
		if v.HasCard {
			if err := renameRetry(ctx, tmp, card); err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Warn("gagal menyimpan kartu visual klip", "err", err)
				v.HasCard = false
				msgs = append(msgs, "Kartu visual gagal disimpan: "+err.Error())
			}
		}
		v.Error = w.visualErrText(msgs)
	}

	saved, err := w.store.SaveVisual(ctx, c.ID, v)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Kartu yang sudah dipindah dibiarkan; pemeriksaan berikutnya
		// menimpanya.
		log.Error("gagal menyimpan pemeriksaan visual; klip ini dilewati sampai server di-restart", "err", err)
		w.visualMu.Lock()
		w.visualSkip[c.ID] = true
		w.visualMu.Unlock()
		return
	}
	if saved {
		log.Debug("pemeriksaan visual klip selesai", "kartu", v.HasCard, "awal_hitam", v.BlackStart, "akhir_beku", v.FrozenEnd)
		return
	}
	// Tidak tersimpan: klip dihapus, sedang diproses ulang, atau sudah
	// diperiksa dengan versi ini. File klip, upload, dan file turunan lain
	// tidak pernah disentuh di sini. Kartu yang barusan dibuat hanya dihapus
	// bila klipnya sudah tidak ada; bila masih ada, kartunya akan ditimpa
	// normalisasi ulang yang memegang lock berikutnya.
	log.Debug("hasil pemeriksaan visual dibuang: klip berubah selama diperiksa")
	if v.HasCard {
		if _, err := w.store.GetClip(ctx, c.ID); errors.Is(err, store.ErrNotFound) {
			removeFile(log, card)
		}
	}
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

	found, ok := w.saveOutput(ctx, log, o, duration, size)
	if !ok {
		return
	}
	if !found {
		removeFile(log, w.layout.Output(o.ProjectID, o.ID))
		return
	}
	log.Info("render selesai", "durasi", fmt.Sprintf("%.1fs", duration), "waktu", time.Since(start).Round(time.Millisecond))
}

// Pesan yang disimpan bila pekerjaan sudah selesai tetapi hasilnya gagal
// dicatat ke database.
const (
	msgClipSaveFailed   = "Klip selesai diproses tetapi hasilnya gagal disimpan. Hapus lalu upload ulang klip ini."
	msgOutputSaveFailed = "Render selesai tetapi hasilnya gagal disimpan. Coba render ulang."
)

// saveCtx mengembalikan context untuk mencatat hasil pekerjaan yang sudah
// selesai. Context ini tidak ikut batal saat server dimatikan: file hasilnya
// sudah lengkap, jadi mencatatnya lebih baik daripada mengulang pekerjaan
// (dan menambah attempts) saat server hidup lagi.
func saveCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

// saveClip mencatat klip yang sudah dinormalkan. Bila pencatatan gagal, klip
// ditandai gagal supaya tidak tertahan di status processing sampai restart.
// ok bernilai false bila hasilnya tidak tercatat.
func (w *Worker) saveClip(ctx context.Context, log *slog.Logger, id int64, info store.ClipMedia) (found, ok bool) {
	sctx, cancel := saveCtx(ctx)
	defer cancel()
	found, err := w.store.FinishClip(sctx, id, info)
	if err == nil {
		return found, true
	}
	log.Error("gagal menyimpan hasil klip", "err", err)
	if err := w.store.FailClip(sctx, id, media.NormVersion, msgClipSaveFailed); err != nil {
		log.Error("gagal menyimpan status klip", "err", err)
	}
	return false, false
}

// saveOutput mencatat output yang sudah dirender. Bila pencatatan gagal,
// output ditandai gagal supaya tidak tertahan di status rendering sampai
// restart. ok bernilai false bila hasilnya tidak tercatat.
func (w *Worker) saveOutput(ctx context.Context, log *slog.Logger, o store.Output, duration float64, size int64) (found, ok bool) {
	sctx, cancel := saveCtx(ctx)
	defer cancel()
	found, err := w.store.FinishOutput(sctx, o.ID, o.Rev, duration, size)
	if err == nil {
		return found, true
	}
	log.Error("gagal menyimpan hasil output", "err", err)
	if err := w.store.FailOutput(sctx, o.ID, o.Rev, msgOutputSaveFailed); err != nil {
		log.Error("gagal menyimpan status output", "err", err)
	}
	return false, false
}

func (w *Worker) exportDraft(ctx context.Context, o store.Output, project store.Project, tmp string) error {
	job, err := w.store.DraftExport(ctx, o)
	if err != nil {
		return err
	}
	source := func(c store.DraftCut) media.VideoRange {
		return media.VideoRange{Path: w.layout.Clip(o.ProjectID, c.ClipID), In: c.InFrame, Out: c.OutFrame}
	}
	parts := make([]media.TimelineSegment, len(job.Segments))
	var titles []subtitle.Title
	at := 0
	for i, seg := range job.Segments {
		parts[i] = media.TimelineSegment{VideoRange: source(seg.DraftCut), Volume: seg.Volume, Effects: seg.Effects}
		for _, l := range seg.Layers {
			switch l.Type {
			case "video":
				parts[i].Overlays = append(parts[i].Overlays, media.VideoOverlay{
					VideoRange: source(*l.DraftCut), At: l.StartFrame, Position: l.Position, WidthPct: l.WidthPct,
				})
			case "text":
				start := at + l.StartFrame
				titles = append(titles, subtitle.Title{
					StartFrame: start, EndFrame: start + l.Frames(), Text: l.Text, Position: l.Position, Style: l.Style,
				})
			}
		}
		at += seg.Advance()
	}
	var wmText *subtitle.WatermarkText
	var wmLogo *media.WatermarkLogo
	if wm := job.Watermark; wm != nil {
		switch wm.Kind {
		case "text":
			if strings.TrimSpace(wm.Text) != "" {
				wmText = &subtitle.WatermarkText{Text: wm.Text, Position: wm.Pos, Opacity: wm.Opacity}
			}
		case "logo":
			if wm.LogoRev > 0 {
				logoPath := w.layout.WatermarkLogo(o.ProjectID)
				if _, statErr := os.Stat(logoPath); statErr == nil {
					wmLogo = &media.WatermarkLogo{
						Path:     logoPath,
						Position: wm.Pos,
						Opacity:  wm.Opacity,
						TargetPx: max(48, int(math.Round(float64(min(project.Width, project.Height))*0.14))),
					}
				}
			}
		}
	}
	assPath := ""
	if len(job.Captions) > 0 || len(titles) > 0 || wmText != nil {
		assPath = tmp + ".ass"
		ass := subtitle.TimelineASSWithWatermark(job.Captions, titles, wmText, project.FPS, subtitle.StyleFor(project.Width, project.Height))
		defer os.Remove(assPath)
		if err := os.WriteFile(assPath, []byte(ass), 0o600); err != nil {
			return fmt.Errorf("menulis subtitle draf: %w", err)
		}
	}
	if err := w.tools.RenderTimelineWithWatermark(ctx, parts, project.FPS, assPath, wmLogo, tmp); err != nil {
		return err
	}
	return w.store.CheckDraft(ctx, o.ProjectID, job.Draft)
}

func (w *Worker) concatOutput(ctx context.Context, o store.Output) (duration float64, size int64, err error) {
	var project store.Project
	if o.Subtitles || o.IsDraft() {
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
	tmp := tempPath(final)
	defer os.Remove(tmp)

	if o.IsDraft() {
		err = w.exportDraft(ctx, o, project, tmp)
	} else {
		err = w.tools.Concat(ctx, inputs, tmp)
	}
	if err != nil {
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
	if err := renameRetry(ctx, tmp, final); err != nil {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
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
		if err := w.store.FailTranscript(ctx, c.ID, w.transcriptErrText(err)); err != nil {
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

func (w *Worker) transcriptErrText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return "Gagal menghubungi layanan AI"
	}
	return redactRoot(err.Error(), w.layout.Root)
}

// transcribe mengambil audio klip yang sudah dinormalisasi (jadi waktunya
// cocok dengan klip yang dirender), mengirimnya ke server STT, lalu membuang
// segmen yang kemungkinan halusinasi di bagian tanpa suara.
func (w *Worker) transcribe(ctx context.Context, c store.Clip) (lang string, segs []subtitle.Segment, err error) {
	if c.LoudnessLUFS != nil && *c.LoudnessLUFS < -42.0 {
		return "", []subtitle.Segment{}, nil
	}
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
		if text == "" || s.LikelySilence() || ai.IsWhisperPhantom(t.Language, text, s.NoSpeechProb, s.AvgLogprob, c.LoudnessLUFS) {
			continue
		}
		segs = append(segs, subtitle.Segment{Start: s.Start, End: s.End, Text: text})
	}
	if len(segs) == 0 {
		return "", segs, nil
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

	chunks := c.Captions()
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
	tmp := tempPath(out)
	defer os.Remove(tmp)
	if err := w.tools.BurnSubtitles(ctx, plain, assPath, tmp, p.FPS); err != nil {
		os.Remove(assPath)
		return "", fmt.Errorf("membakar subtitle klip %s: %w", c.Label, err)
	}
	if err := renameRetry(ctx, tmp, out); err != nil {
		os.Remove(assPath)
		return "", fmt.Errorf("menyimpan klip bersubtitle %s: %w", c.Label, err)
	}

	// Versi lama tidak terpakai lagi. Render lain yang kebetulan masih
	// membacanya sudah ditandai untuk dirender ulang saat transkrip berubah.
	// Hanya file subtitle (.sub-*) yang dihapus: audio transkrip dan kartu
	// visual juga termasuk ClipDerived tetapi masih dipakai.
	for _, old := range w.layout.ClipDerived(c.ProjectID, c.ID) {
		if old != out && old != assPath && strings.Contains(filepath.Base(old), ".sub-") {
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
	variants := []string{abs}
	if len(abs) >= 2 && abs[1] == ':' && ((abs[0] >= 'a' && abs[0] <= 'z') || (abs[0] >= 'A' && abs[0] <= 'Z')) {
		alt := strings.ToUpper(abs[:1]) + abs[1:]
		if alt == abs {
			alt = strings.ToLower(abs[:1]) + abs[1:]
		}
		variants = append(variants, alt)
	}
	for _, v := range variants {
		for _, prefix := range []string{v, filepath.ToSlash(v)} {
			for _, sep := range []string{`\`, "/"} {
				msg = strings.ReplaceAll(msg, prefix+sep, "")
			}
		}
	}
	return msg
}

func removeFile(log *slog.Logger, path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("gagal menghapus file", "path", path, "err", err)
	}
}
