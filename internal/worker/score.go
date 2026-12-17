package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

const (
	// scorePauseFor adalah lama penilaian AI dijeda setelah layanan AI
	// menolak, tidak terjangkau, atau terlalu lama menjawab.
	scorePauseFor = 2 * time.Minute
	// scoreTimeout membatasi satu panggilan penilaian, termasuk percobaan
	// ulang dan satu kali perbaikan jawaban di package ai. Sengaja sedikit di
	// atas batas satu permintaan HTTP di package ai (3 menit): permintaan
	// yang macet dihentikan batas HTTP, sedangkan batas ini menjaga total
	// waktu bila AI perlu dipanggil lebih dari sekali. Keduanya dianggap
	// "AI terlalu lama menjawab" (lihat isSlowAnswer).
	scoreTimeout = 4 * time.Minute
	// scoreRescan adalah jeda pemindaian ulang saat antrian kosong dan tidak
	// ada sinyal Wake, untuk berjaga-jaga bila ada perubahan yang tidak
	// memanggil Wake.
	scoreRescan = 5 * time.Minute
	// scoreScanRetry adalah jeda sebelum pemindaian dicoba lagi setelah gagal
	// membaca database. Tidak langsung di tick berikutnya supaya database
	// yang bermasalah tidak dipindai (dan dicatat ke log) tiap 3 detik.
	scoreScanRetry = 30 * time.Second
	// maxPairTempFails adalah berapa kali berturut-turut satu job (pasangan
	// atau slot) boleh gagal karena AI terlalu lama menjawab atau server AI
	// error sebelum dicatat gagal. Tanpa batas ini job yang selalu gagal
	// dicoba ulang tanpa akhir. Error server selain batas waktu hanya
	// dihitung bila ada bukti layanan sehat untuk job lain (lihat
	// handleScoreError).
	maxPairTempFails = 3
	// maxScoreErrRunes membatasi panjang pesan gagal yang disimpan.
	maxScoreErrRunes = 300
)

// Alasan jeda penilaian AI. Dipakai setelah awalan "Penilaian AI dijeda: ".
const (
	reasonUnreachable = "layanan AI tidak terjangkau atau sedang bermasalah. Dilanjutkan otomatis sekitar 2 menit lagi."
	reasonTimeout     = "AI terlalu lama menjawab. Dilanjutkan otomatis sekitar 2 menit lagi."
	reasonRateLimit   = "layanan AI sedang membatasi permintaan. Dilanjutkan otomatis sekitar 2 menit lagi."
	reasonAPIKey      = "API key ditolak layanan AI. Periksa RANGKAI_AI_API_KEY. Dicoba lagi tiap 2 menit."
	reasonModel       = "model atau alamat AI tidak ditemukan. Periksa RANGKAI_LLM_MODEL dan RANGKAI_AI_BASE_URL. Dicoba lagi tiap 2 menit."
	reasonSaveFailed  = "gagal menyimpan hasil penilaian ke database. Dicoba lagi tiap 2 menit."
)

// pairFail mencatat kegagalan sementara berturut-turut satu job (pasangan
// atau slot). Job yang tercatat dipindah ke belakang antriannya (deferKeys),
// walaupun n masih 0.
type pairFail struct {
	// n adalah jumlah kegagalan yang dihitung ke job ini; dicatat gagal
	// bila mencapai maxPairTempFails.
	n int
	// answers adalah nilai Worker.scoreAnswers saat job ini terakhir gagal.
	// Bila berbeda saat gagal lagi, AI sempat menjawab job lain di antaranya.
	answers uint64
}

// wakeScore menandai antrian pasangan dan slot perlu dipindai ulang dan
// membangunkan goroutine penilaian tanpa menunggu jeda polling.
func (w *Worker) wakeScore() {
	w.scoreDirty.Store(true)
	select {
	case w.scoreWake <- struct{}{}:
	default:
	}
}

// nextScore mengerjakan satu job AI: urutan lanjutan satu slot bila ada
// (didahulukan supaya saran cepat muncul, kecuali semua slot sedang gagal
// sementara), selain itu satu pasangan klip. Kedua antrian disimpan di memori dan hanya dipindai ulang dari
// database bila ada sinyal Wake atau setelah scoreRescan saat keduanya
// kosong, supaya polling saat menganggur tidak menjalankan query.
// Mengembalikan false bila antrian kosong, penilaian sedang dijeda, atau ctx
// dibatalkan.
func (w *Worker) nextScore(ctx context.Context) bool {
	if w.ScorePaused() != "" {
		return false
	}
	if w.scoreDirty.Swap(false) || w.visionDue() ||
		(len(w.visionJobs) == 0 && len(w.rankJobs) == 0 && len(w.scoreJobs) == 0 && time.Since(w.scoreScanAt) >= scoreRescan) {
		ranks, pairs, err := w.scanAI(ctx)
		w.scoreScanAt = time.Now()
		if err != nil {
			w.rankJobs, w.scoreJobs, w.visionJobs = nil, nil, nil
			if ctx.Err() == nil {
				w.log.Error("gagal memindai klip untuk penilaian AI; dicoba lagi sebentar lagi", "err", err)
				// Sinyal Wake sudah terpakai. Majukan jadwal pindai ulang
				// (syarat scoreRescan di atas) supaya terjadi sekitar
				// scoreScanRetry lagi, bukan 5 menit lagi dan bukan di
				// setiap tick.
				w.scoreScanAt = w.scoreScanAt.Add(scoreScanRetry - scoreRescan)
			}
			return false
		}
		// Kunci slot dan pasangan tidak bertabrakan (isi hash-nya berbeda),
		// jadi satu map tempFails cukup untuk keduanya.
		live := make(map[string]bool, len(ranks)+len(pairs))
		for _, j := range ranks {
			live[j.Key] = true
		}
		for _, j := range pairs {
			live[j.Key] = true
		}
		if len(w.visionJobs) == 0 {
			w.pruneTempFails(live)
		}
		w.rankJobs = deferKeys(ranks, func(j score.RankJob) string { return j.Key }, w.tempFails)
		w.scoreJobs = deferKeys(pairs, func(j score.Job) string { return j.Key }, w.tempFails)
	}
	// Slot yang sedang gagal sementara sudah dipindah ke belakang
	// antriannya; bila kepala antrian slot pun sedang gagal, berarti semua
	// slot gagal, jadi pasangan dikerjakan dulu. Tanpa ini slot yang terus
	// gagal menahan semua pasangan, dan tidak ada jawaban pasangan yang bisa
	// menjadi bukti layanan sehat (lihat handleScoreError).
	rankFirst := len(w.rankJobs) > 0
	if rankFirst && len(w.scoreJobs) > 0 {
		_, failing := w.tempFails[w.rankJobs[0].Key]
		rankFirst = !failing
	}
	switch {
	case len(w.visionJobs) > 0:
		vw := max(1, w.opts.VisionWorkers)
		if vw <= 1 || len(w.visionJobs) == 1 {
			job := w.visionJobs[0]
			w.visionJobs = w.visionJobs[1:]
			w.describeOne(ctx, job)
			if len(w.visionJobs) == 0 || !w.visionReady() {
				w.scoreDirty.Store(true)
			}
		} else {
			batch := w.visionJobs
			w.visionJobs = nil
			sem := make(chan struct{}, vw)
			var wg sync.WaitGroup
			for _, job := range batch {
				if ctx.Err() != nil || w.ScorePaused() != "" || !w.canRunVision() {
					break
				}
				wg.Add(1)
				go func(jb visionJob) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
					case <-ctx.Done():
						return
					}
					defer func() { <-sem }()
					if ctx.Err() != nil || w.ScorePaused() != "" || !w.canRunVision() {
						return
					}
					w.describeOne(ctx, jb)
				}(job)
			}
			wg.Wait()
			w.scoreDirty.Store(true)
		}
	case w.composeBusy.Load() > 0:
		return false
	case rankFirst:
		job := w.rankJobs[0]
		w.rankJobs = w.rankJobs[1:]
		w.rankOne(ctx, job)
		if w.rankChanged && len(w.rankJobs) == 0 {
			w.scoreDirty.Store(true)
		}
	case len(w.scoreJobs) > 0:
		job := w.scoreJobs[0]
		w.scoreJobs = w.scoreJobs[1:]
		w.scoreOne(ctx, job)
	default:
		return false
	}
	return ctx.Err() == nil && w.ScorePaused() == ""
}

// scanAI mengumpulkan slot yang perlu diurutkan dan pasangan yang perlu
// dinilai dari proyek yang memenuhi syarat penilaian AI, proyek terbaru
// dulu. Syaratnya (store.ListAIProjects): proyek sudah disusun lewat tombol
// "Susun kombinasi", atau sudah punya output (perilaku lama untuk proyek
// yang pernah dirender). Analisis visual klip juga berlaku untuk proyek yang
// memakai Draf AI (store.ListVisionProjects); slot dan pasangannya tetap
// menunggu "Susun kombinasi". Proyek lain tidak memanggil AI sama sekali.
// Dalam proyek yang memenuhi syarat, pasangan diturunkan dari klip, bukan dari
// output. Aturan mana yang perlu dinilai ada di score.Build supaya sama persis
// dengan yang ditampilkan API.
func (w *Worker) scanAI(ctx context.Context) (ranks []score.RankJob, pairs []score.Job, err error) {
	w.visionJobs = nil
	w.rankChanged = false
	vision := w.visionReady()
	var retries []visionJob
	defer func() { w.visionJobs = append(w.visionJobs, retries...) }()
	pairVersion := w.opts.Scorer.ScoreVersion()
	rankVersion := w.opts.Scorer.RankVersion()
	arranged, err := w.store.ListAIProjects(ctx)
	if err != nil {
		return nil, nil, err
	}
	classic := make(map[int64]bool, len(arranged))
	for _, p := range arranged {
		classic[p.ID] = true
	}
	projects := arranged
	if vision {
		if projects, err = w.store.ListVisionProjects(ctx); err != nil {
			return nil, nil, err
		}
	}
	for _, p := range projects {
		clips, err := w.store.ListClips(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		if vision {
			for _, c := range clips {
				if c.Status != store.ClipReady || !score.Planned(c) || c.DurationSec <= 0 {
					continue
				}
				skip, retry := w.visionBlocked(c.ID, c.MediaRevision)
				if _, ok := score.Visual(c, pairVersion); ok || skip {
					continue
				}
				job := visionJob{p.ID, c.ID, c.MediaRevision, c.DurationSec, p.FPS, c.BlackStart || c.FrozenEnd}
				if retry {
					retries = append(retries, job)
				} else {
					w.visionJobs = append(w.visionJobs, job)
				}
			}
			if len(w.visionJobs) > 0 {
				break
			}
		}
		if !classic[p.ID] {
			continue
		}
		saved, err := w.store.ListPairScores(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		slots, err := w.store.ListSlotRanks(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		sum := score.Build(score.Input{
			PairVersion: pairVersion,
			RankVersion: rankVersion,
			Clips:       clips,
			Pairs:       saved,
			Ranks:       slots,
		})
		ranks = append(ranks, sum.RankJobs...)
		pairs = append(pairs, sum.Jobs...)
	}
	return ranks, pairs, nil
}

// pruneTempFails membuang hitungan gagal sementara untuk kunci yang tidak
// lagi perlu dinilai (sudah tersimpan, teksnya berubah, atau klipnya
// dihapus), supaya map tidak tumbuh tanpa batas. live berisi kunci semua job
// di kedua antrian hasil pindai terakhir.
func (w *Worker) pruneTempFails(live map[string]bool) {
	for k := range w.tempFails {
		if !live[k] {
			delete(w.tempFails, k)
		}
	}
}

// deferKeys memindahkan job yang sedang gagal sementara (kuncinya tercatat
// di tempFails) ke belakang antrian tanpa mengubah urutan relatif lainnya,
// supaya satu job bermasalah tidak selalu dikerjakan pertama setelah jeda dan
// menahan job lain. Tidak menghapus apa pun dari tempFails.
func deferKeys[T any](jobs []T, key func(T) string, tempFails map[string]pairFail) []T {
	if len(tempFails) == 0 {
		return jobs
	}
	ready := make([]T, 0, len(jobs))
	var failing []T
	for _, j := range jobs {
		if _, ok := tempFails[key(j)]; ok {
			failing = append(failing, j)
		} else {
			ready = append(ready, j)
		}
	}
	return append(ready, failing...)
}

// scoreOne menilai satu pasangan dan menyimpan hasilnya dengan job.Key.
// Hasil dengan kunci yang sama dari proyek lain dipakai ulang tanpa
// memanggil AI. Pasangan yang klipnya sudah dihapus dilewati. Jawaban yang
// menolak isi pasangan disimpan sebagai gagal; error AI lainnya dipilah oleh
// handleScoreError.
func (w *Worker) scoreOne(ctx context.Context, job score.Job) {
	log := w.log.With("dari", job.From, "ke", job.To, "jenis", string(job.Kind))

	cached, found, err := w.store.FindPairScoreByKey(ctx, job.Key)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("gagal membaca cache penilaian AI", "err", err)
		}
		return
	}
	if found {
		if _, ok := score.DecodeIssues(cached); ok {
			log.Debug("memakai hasil penilaian AI dengan teks yang sama")
			if w.savePairScore(ctx, log, store.PairScore{FromClipID: job.From, ToClipID: job.To, InputKey: job.Key, Issues: cached}) {
				delete(w.tempFails, job.Key)
			}
			return
		}
		log.Debug("cache penilaian AI rusak, dinilai ulang")
	}

	// Antrian di memori bisa basi: proyek atau klip mungkin sudah dihapus
	// sejak dipindai. Pasangan seperti itu dibuang tanpa memanggil AI supaya
	// kuota tidak terbuang untuk hasil yang tidak akan tersimpan.
	input := ai.PairInput{Kind: job.Kind, A: job.TextA, B: job.TextB, EndA: job.EndA, StartB: job.StartB}
	if job.Direct && w.edgeRejects < maxVisionRejects && !w.VisionOff() {
		a, b, err := w.store.VisionPair(ctx, job.From, job.To, job.RevA, job.RevB, ai.VisionVersion(w.opts.Scorer.ScoreVersion()))
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
				w.pauseScoringFor(reasonSaveFailed, err)
			}
			return
		}
		if data, err := media.BoundaryJPEG(a, b); err == nil {
			input.Boundary = ai.JPEGURL(data)
		} else {
			log.Warn("gambar sambungan tidak terbaca, memakai deskripsi visual")
		}
	} else if alive, err := w.clipsExist(ctx, job.From, job.To); err != nil || !alive {
		if err != nil && ctx.Err() == nil {
			log.Error("gagal memeriksa klip pasangan", "err", err)
		}
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, scoreTimeout)
	raw, err := w.opts.Scorer.ScorePair(callCtx, input)
	if input.Boundary != "" && (errors.Is(err, ai.ErrNoVision) || apiStatus(err) == http.StatusRequestEntityTooLarge) {
		if errors.Is(err, ai.ErrNoVision) {
			w.edgeRejects++
			log.Info("model menolak gambar sambungan, memakai deskripsi")
		}
		input.Boundary = ""
		raw, err = w.opts.Scorer.ScorePair(callCtx, input)
	} else if input.Boundary != "" && err == nil {
		w.edgeRejects = 0
	}
	cancel()
	if ctx.Err() != nil {
		// Server dimatikan: pasangan ini akan dipindai lagi saat start.
		return
	}
	if err != nil && !isPairInputError(err) {
		w.handleScoreError(ctx, log, job.Key, "pasangan ini", func(msg string) bool {
			return w.savePairScore(ctx, log, store.PairScore{FromClipID: job.From, ToClipID: job.To, InputKey: job.Key, Error: msg})
		}, err)
		return
	}
	// AI menjawab, walau mungkin menolak isi pasangan ini: bukti bahwa
	// layanan sehat, dipakai handleScoreError untuk memilah error server.
	w.scoreAnswers.Add(1)
	w.scoreLastOK.Store(true)
	if err != nil {
		// Jawaban tidak terbaca atau isi pasangan ditolak: mencoba lagi
		// dengan teks yang sama tidak akan berhasil, jadi disimpan gagal.
		log.Warn("penilaian AI gagal untuk pasangan ini", "err", err)
		if w.savePairScore(ctx, log, store.PairScore{FromClipID: job.From, ToClipID: job.To, InputKey: job.Key, Error: shortenErr(err.Error())}) {
			delete(w.tempFails, job.Key)
		}
		return
	}

	iss := score.CheckPair(input, raw)
	b, err := json.Marshal(iss)
	if err != nil {
		log.Error("gagal menyusun hasil penilaian AI", "err", err)
		return
	}
	log.Debug("pasangan dinilai AI", "mentah", len(raw), "terverifikasi", len(iss))
	if w.savePairScore(ctx, log, store.PairScore{FromClipID: job.From, ToClipID: job.To, InputKey: job.Key, Issues: string(b)}) {
		delete(w.tempFails, job.Key)
		w.clearScoreMsg()
	}
}

// handleScoreError memilah error AI untuk satu job dengan kunci key (ctx
// masih hidup). what adalah subjek job di pesan dan log ("pasangan ini" atau
// "urutan lanjutan klip ini"); saveFailed menyimpan job sebagai gagal dengan
// pesan msg dan melaporkan apakah penyimpanan berjalan tanpa error. Jawaban
// yang menolak isi job sudah ditangani pemanggil.
//
//   - konfigurasi salah (API key, model, atau alamat), dibatasi (429), atau
//     gagal tersambung (koneksi ditolak, DNS, AI dimatikan): jeda tanpa
//     dihitung ke job, karena semua job akan gagal sama;
//   - AI terlalu lama menjawab (batas waktu HTTP, scoreTimeout, HTTP 504,
//     408, atau 524): selalu dihitung ke job ini. Penyebabnya biasanya isi
//     job (teks panjang, model berputar-putar), dan setiap percobaan bisa
//     menghabiskan token sampai batas waktunya, jadi harus dibatasi walaupun
//     tidak ada job lain untuk pembanding;
//   - server AI error lainnya (500, 502, 503, ...): hanya dihitung bila ada
//     bukti layanan sehat, yaitu AI menjawab job lain sejak job ini terakhir
//     gagal (untuk gagal pertama: panggilan AI sebelumnya dijawab). Tanpa
//     bukti itu error ini lebih mungkin gangguan seluruh layanan (router
//     mati, kuota habis), yang tidak boleh membuat job mana pun dicatat
//     gagal. Percobaan ulangnya cepat dan murah.
//
// Job yang gagal sementara, dihitung atau tidak, dipindah ke belakang
// antriannya (deferKeys) supaya tidak menahan job lain. Di bawah
// maxPairTempFails penilaian dijeda; setelahnya job dicatat gagal dan
// penilaian lanjut tanpa jeda. Baris gagal dinilai lagi setelah Render atau
// restart.
func (w *Worker) handleScoreError(ctx context.Context, log *slog.Logger, key, what string, saveFailed func(msg string) bool, err error) {
	lastOK := w.scoreLastOK.Swap(false)
	if !isPairTempError(err) {
		w.pauseScoring(err)
		return
	}

	ans := w.scoreAnswers.Load()
	f, seen := w.tempFails[key]
	healthy := lastOK
	if seen {
		healthy = ans != f.answers
	}
	f.answers = ans
	if healthy || isSlowAnswer(err) {
		f.n++
	}
	w.tempFails[key] = f
	if f.n < maxPairTempFails {
		log.Debug("penilaian AI gagal sementara untuk "+what, "dihitung", f.n, "err", err)
		w.pauseScoring(err)
		return
	}

	msg := fmt.Sprintf("Layanan AI gagal %d kali berturut-turut untuk %s: %s", f.n, what, err)
	if ai.IsTimeout(err) {
		msg = fmt.Sprintf("AI terlalu lama menjawab %s (%d kali berturut-turut).", what, f.n)
	}
	log.Warn(what+" dicatat gagal setelah gagal sementara berturut-turut", "kali", f.n, "err", err)
	if saveFailed(shortenErr(msg)) {
		delete(w.tempFails, key)
	}
}

// rankOne mengurutkan semua kandidat satu slot dan menyimpan hasil yang
// sudah divalidasi (score.CheckRank) dengan job.Key. Slot yang klip asal
// atau salah satu kandidatnya sudah dihapus dilewati; pindai berikutnya
// membuat job baru bila perlu. Jawaban yang tidak bisa dipakai disimpan
// sebagai gagal; error AI lainnya dipilah oleh handleScoreError.
func (w *Worker) rankOne(ctx context.Context, job score.RankJob) {
	log := w.log.With("slot", job.From, "label", job.Label, "lanjutan", job.Next, "kandidat", len(job.Cands))

	ids := make([]int64, 0, len(job.Cands)+1)
	ids = append(ids, job.From)
	texts := make([]string, len(job.Cands))
	var openings []string
	if job.End != "" {
		openings = make([]string, len(job.Cands))
	}
	for i, c := range job.Cands {
		ids = append(ids, c.ClipID)
		texts[i] = c.Text
		if openings != nil {
			openings[i] = c.Opening
		}
	}
	alive, err := w.clipsExist(ctx, ids...)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("gagal memeriksa klip slot", "err", err)
		}
		return
	}
	if !alive {
		log.Debug("slot dilewati: klip sudah dihapus")
		return
	}

	callCtx, cancel := context.WithTimeout(ctx, scoreTimeout)
	raw, err := w.opts.Scorer.RankSlot(callCtx, ai.RankInput{Next: job.Next, Before: job.Before, Cands: texts, End: job.End, Openings: openings})
	cancel()
	if ctx.Err() != nil {
		// Server dimatikan: slot ini akan dipindai lagi saat start.
		return
	}
	save := func(r store.SlotRank) bool {
		r.FromClipID, r.InputKey = job.From, job.Key
		return w.saveSlotRank(ctx, log, r)
	}
	if err != nil && !isPairInputError(err) {
		w.handleScoreError(ctx, log, job.Key, "urutan lanjutan klip ini", func(msg string) bool {
			return save(store.SlotRank{Error: msg})
		}, err)
		return
	}
	// AI menjawab, walau jawabannya mungkin tidak bisa dipakai: bukti bahwa
	// layanan sehat (lihat handleScoreError).
	w.scoreAnswers.Add(1)
	w.scoreLastOK.Store(true)
	if err != nil {
		log.Warn("urutan lanjutan AI gagal untuk klip ini", "err", err)
		if save(store.SlotRank{Error: shortenErr("Jawaban AI tidak bisa dipakai: " + err.Error())}) {
			delete(w.tempFails, job.Key)
		}
		return
	}

	entries, st := score.CheckSlot(raw, job)
	b, err := json.Marshal(entries)
	if err != nil {
		log.Error("gagal menyusun hasil urutan lanjutan AI", "err", err)
		return
	}
	log.Debug("slot diurutkan AI", "mentah", st.Returned, "id_asing", st.Unknown, "dobel", st.Duplicate,
		"tak_disebut", st.Missing, "diturunkan", st.Downgraded)
	if save(store.SlotRank{Result: string(b)}) {
		if job.End != "" {
			w.rankChanged = true
		}
		delete(w.tempFails, job.Key)
		w.clearScoreMsg()
	}
}

// clipsExist melaporkan apakah kedua klip pasangan masih ada di database.
func (w *Worker) clipsExist(ctx context.Context, ids ...int64) (bool, error) {
	for _, id := range ids {
		if _, err := w.store.GetClip(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

// savePairScore menyimpan satu baris pair_scores dan melaporkan apakah
// penyimpanan berjalan tanpa error. Klip yang dihapus selama penilaian
// berjalan bukan kesalahan: hasilnya cukup dibuang. Bila database menolak
// menulis, penilaian dijeda supaya AI tidak terus dipanggil untuk hasil yang
// tidak bisa disimpan.
func (w *Worker) savePairScore(ctx context.Context, log *slog.Logger, ps store.PairScore) bool {
	saved, err := w.store.SavePairScore(ctx, ps)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("gagal menyimpan penilaian AI", "err", err)
			w.pauseScoringFor(reasonSaveFailed, err)
		}
		return false
	}
	if !saved {
		log.Debug("hasil penilaian AI dibuang: klip sudah dihapus")
	}
	return true
}

// saveSlotRank menyimpan satu baris slot_ranks, dengan aturan yang sama
// dengan savePairScore.
func (w *Worker) saveSlotRank(ctx context.Context, log *slog.Logger, r store.SlotRank) bool {
	saved, err := w.store.SaveSlotRank(ctx, r)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("gagal menyimpan urutan lanjutan AI", "err", err)
			w.pauseScoringFor(reasonSaveFailed, err)
		}
		return false
	}
	if !saved {
		log.Debug("hasil urutan lanjutan AI dibuang: klip asal sudah dihapus")
	}
	return true
}

// isPairInputError melaporkan apakah err disebabkan isi pasangan itu sendiri
// (jawaban AI tidak terbaca, atau permintaan ditolak karena isinya), sehingga
// mencoba lagi dengan teks yang sama tidak akan berhasil. 400 yang menyebut
// model tidak dikenal adalah salah konfigurasi, bukan isi pasangan.
func isPairInputError(err error) bool {
	if errors.Is(err, ai.ErrBadAnswer) {
		return true
	}
	switch apiStatus(err) {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return !ai.IsConfigError(err)
	}
	return false
}

// isPairTempError melaporkan apakah err sementara tetapi bisa khas untuk isi
// pasangan ini: AI terlalu lama menjawab (lihat isSlowAnswer) atau server AI
// error (5xx/408), yang bisa selalu terjadi untuk teks tertentu. Apakah
// kegagalan ini dihitung ke pasangan diputuskan handleScoreError. Gagal
// tersambung (termasuk batas waktu saat menyambung) adalah gangguan layanan,
// jadi tidak termasuk.
func isPairTempError(err error) bool {
	if isDialError(err) {
		return false
	}
	if ai.IsTimeout(err) {
		return true
	}
	s := apiStatus(err)
	return s == http.StatusRequestTimeout || s >= 500
}

// statusCFTimeout adalah status 524 ("A Timeout Occurred") dari Cloudflare
// di depan penyedia AI: server asal terlalu lama menjawab.
const statusCFTimeout = 524

// isSlowAnswer melaporkan apakah err berarti AI terlalu lama menjawab: batas
// waktu HTTP atau scoreTimeout habis, atau gateway di depan AI menyerah
// menunggu (504, 408, 524). Batas waktu saat menyambung tidak termasuk.
func isSlowAnswer(err error) bool {
	if isDialError(err) {
		return false
	}
	if ai.IsTimeout(err) {
		return true
	}
	switch apiStatus(err) {
	case http.StatusGatewayTimeout, http.StatusRequestTimeout, statusCFTimeout:
		return true
	}
	return false
}

// isDialError melaporkan apakah err terjadi saat menyambung ke layanan AI
// (koneksi ditolak, host tidak terjangkau, atau batas waktu menyambung).
func isDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// apiStatus mengembalikan status HTTP dari *ai.APIError di dalam err, atau 0
// bila err bukan respons gagal dari server AI.
func apiStatus(err error) int {
	var apiErr *ai.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// pauseReason memilih alasan jeda yang sesuai dengan err.
func pauseReason(err error) string {
	switch {
	case ai.IsConfigError(err):
		if s := apiStatus(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
			return reasonAPIKey
		}
		return reasonModel
	case apiStatus(err) == http.StatusTooManyRequests:
		return reasonRateLimit
	case isSlowAnswer(err):
		return reasonTimeout
	}
	return reasonUnreachable
}

// pauseScoring menjeda penilaian karena error AI err; lihat pauseScoringFor.
func (w *Worker) pauseScoring(err error) {
	w.pauseScoringFor(pauseReason(err), err)
}

// pauseScoringFor menjeda penilaian selama scorePauseFor dengan alasan
// reason. Antrian di memori dibuang dan dipindai ulang setelah jeda, karena
// isinya mungkin sudah usang. Pesan yang sama tidak dicatat berulang sebagai
// peringatan supaya log tidak penuh selama layanan AI bermasalah.
func (w *Worker) pauseScoringFor(reason string, err error) {
	msg := "Penilaian AI dijeda: " + reason

	w.mu.Lock()
	prev := w.scoreMsg
	w.scoreMsg = msg
	w.rankJobs, w.scoreJobs, w.visionJobs = nil, nil, nil
	w.mu.Unlock()
	w.scorePause.Store(time.Now().Add(scorePauseFor).UnixNano())
	w.scoreDirty.Store(true)

	// Pesan error dari package ai sudah bebas API key.
	if msg != prev {
		w.log.Warn(msg, "err", err)
	} else {
		w.log.Debug(msg, "err", err)
	}
}

// clearScoreMsg melupakan alasan jeda terakhir setelah AI berhasil menjawab
// dan hasilnya tersimpan, supaya gangguan berikutnya dengan alasan yang sama
// dicatat lagi sebagai peringatan.
func (w *Worker) clearScoreMsg() {
	w.mu.Lock()
	w.scoreMsg = ""
	w.mu.Unlock()
}

// shortenErr merapikan spasi pesan error dan memotongnya menjadi
// maxScoreErrRunes rune supaya muat di UI.
func shortenErr(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxScoreErrRunes {
		return string(r[:maxScoreErrRunes]) + "…"
	}
	return s
}
