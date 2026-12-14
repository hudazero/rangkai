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
	"time"

	"rangkai/internal/ai"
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
	// maxPairTempFails adalah berapa kali berturut-turut satu pasangan boleh
	// gagal karena AI terlalu lama menjawab atau server AI error sebelum
	// dicatat gagal. Tanpa batas ini pasangan yang selalu gagal dicoba ulang
	// tanpa akhir. Error server selain batas waktu hanya dihitung bila ada
	// bukti layanan sehat untuk pasangan lain (lihat handleScoreError).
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

// pairFail mencatat kegagalan sementara berturut-turut satu pasangan.
// Pasangan yang tercatat dipindah ke belakang antrian (deferFailing),
// walaupun n masih 0.
type pairFail struct {
	// n adalah jumlah kegagalan yang dihitung ke pasangan ini; dicatat gagal
	// bila mencapai maxPairTempFails.
	n int
	// answers adalah nilai Worker.scoreAnswers saat pasangan ini terakhir
	// gagal. Bila berbeda saat gagal lagi, AI sempat menjawab pasangan lain
	// di antaranya.
	answers uint64
}

// wakeScore menandai antrian pasangan perlu dipindai ulang dan membangunkan
// goroutine penilaian tanpa menunggu jeda polling.
func (w *Worker) wakeScore() {
	w.scoreDirty.Store(true)
	select {
	case w.scoreWake <- struct{}{}:
	default:
	}
}

// nextScore menilai satu pasangan klip. Antrian pasangan disimpan di memori
// dan hanya dipindai ulang dari database bila ada sinyal Wake atau setelah
// scoreRescan saat antrian kosong, supaya polling saat menganggur tidak
// menjalankan query. Mengembalikan false bila antrian kosong, penilaian
// sedang dijeda, atau ctx dibatalkan.
func (w *Worker) nextScore(ctx context.Context) bool {
	if w.ScorePaused() != "" {
		return false
	}
	if w.scoreDirty.Swap(false) || (len(w.scoreJobs) == 0 && time.Since(w.scoreScanAt) >= scoreRescan) {
		jobs, err := w.scanPairs(ctx)
		w.scoreScanAt = time.Now()
		if err != nil {
			w.scoreJobs = nil
			if ctx.Err() == nil {
				w.log.Error("gagal memindai pasangan klip; dicoba lagi sebentar lagi", "err", err)
				// Sinyal Wake sudah terpakai. Majukan jadwal pindai ulang
				// (syarat scoreRescan di atas) supaya terjadi sekitar
				// scoreScanRetry lagi, bukan 5 menit lagi dan bukan di
				// setiap tick.
				w.scoreScanAt = w.scoreScanAt.Add(scoreScanRetry - scoreRescan)
			}
			return false
		}
		w.scoreJobs = w.deferFailing(jobs)
	}
	if len(w.scoreJobs) == 0 {
		return false
	}
	job := w.scoreJobs[0]
	w.scoreJobs = w.scoreJobs[1:]
	w.scoreOne(ctx, job)
	return ctx.Err() == nil && w.ScorePaused() == ""
}

// scanPairs mengumpulkan pasangan yang perlu dinilai dari semua proyek,
// proyek terbaru dulu. Aturan pasangan mana yang perlu dinilai ada di
// score.Build supaya sama persis dengan yang ditampilkan API.
func (w *Worker) scanPairs(ctx context.Context) ([]score.Job, error) {
	version := w.opts.Scorer.ScoreVersion()
	projects, err := w.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var jobs []score.Job
	for _, p := range projects {
		outputs, err := w.store.ListOutputs(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if len(outputs) == 0 {
			continue
		}
		clips, err := w.store.ListClips(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		saved, err := w.store.ListPairScores(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, score.Build(version, clips, outputs, saved).Jobs...)
	}
	return jobs, nil
}

// deferFailing memindahkan pasangan yang sedang gagal sementara (tercatat di
// tempFails) ke belakang antrian tanpa mengubah urutan relatif lainnya,
// supaya satu pasangan bermasalah tidak selalu dinilai pertama setelah jeda
// dan menahan pasangan lain. Hitungan untuk kunci yang tidak lagi perlu
// dinilai (sudah tersimpan, teksnya berubah, atau klipnya dihapus) dibuang
// supaya map tidak tumbuh tanpa batas.
func (w *Worker) deferFailing(jobs []score.Job) []score.Job {
	if len(w.tempFails) == 0 {
		return jobs
	}
	live := make(map[string]bool, len(jobs))
	ready := make([]score.Job, 0, len(jobs))
	var failing []score.Job
	for _, j := range jobs {
		live[j.Key] = true
		if _, ok := w.tempFails[j.Key]; ok {
			failing = append(failing, j)
		} else {
			ready = append(ready, j)
		}
	}
	for k := range w.tempFails {
		if !live[k] {
			delete(w.tempFails, k)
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
	alive, err := w.clipsExist(ctx, job.From, job.To)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("gagal memeriksa klip pasangan", "err", err)
		}
		return
	}
	if !alive {
		log.Debug("pasangan dilewati: klip sudah dihapus")
		return
	}

	callCtx, cancel := context.WithTimeout(ctx, scoreTimeout)
	raw, err := w.opts.Scorer.ScorePair(callCtx, ai.PairInput{Kind: job.Kind, A: job.TextA, B: job.TextB})
	cancel()
	if ctx.Err() != nil {
		// Server dimatikan: pasangan ini akan dipindai lagi saat start.
		return
	}
	if err != nil && !isPairInputError(err) {
		w.handleScoreError(ctx, log, job, err)
		return
	}
	// AI menjawab, walau mungkin menolak isi pasangan ini: bukti bahwa
	// layanan sehat, dipakai handleScoreError untuk memilah error server.
	w.scoreAnswers++
	w.scoreLastOK = true
	if err != nil {
		// Jawaban tidak terbaca atau isi pasangan ditolak: mencoba lagi
		// dengan teks yang sama tidak akan berhasil, jadi disimpan gagal.
		log.Warn("penilaian AI gagal untuk pasangan ini", "err", err)
		if w.savePairScore(ctx, log, store.PairScore{FromClipID: job.From, ToClipID: job.To, InputKey: job.Key, Error: shortenErr(err.Error())}) {
			delete(w.tempFails, job.Key)
		}
		return
	}

	iss := score.Check(job.Kind, raw, job.TextA, job.TextB)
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

// handleScoreError memilah error AI untuk satu pasangan (ctx masih hidup).
// Jawaban yang menolak isi pasangan sudah ditangani scoreOne.
//
//   - konfigurasi salah (API key, model, atau alamat), dibatasi (429), atau
//     gagal tersambung (koneksi ditolak, DNS, AI dimatikan): jeda tanpa
//     dihitung ke pasangan, karena semua pasangan akan gagal sama;
//   - AI terlalu lama menjawab (batas waktu HTTP, scoreTimeout, HTTP 504,
//     408, atau 524): selalu dihitung ke pasangan ini. Penyebabnya biasanya
//     isi pasangan (teks panjang, model berputar-putar), dan setiap
//     percobaan bisa menghabiskan token sampai batas waktunya, jadi harus
//     dibatasi walaupun tidak ada pasangan lain untuk pembanding;
//   - server AI error lainnya (500, 502, 503, ...): hanya dihitung bila ada
//     bukti layanan sehat, yaitu AI menjawab pasangan lain sejak pasangan
//     ini terakhir gagal (untuk gagal pertama: panggilan AI sebelumnya
//     dijawab). Tanpa bukti itu error ini lebih mungkin gangguan seluruh
//     layanan (router mati, kuota habis), yang tidak boleh membuat pasangan
//     mana pun dicatat gagal. Percobaan ulangnya cepat dan murah.
//
// Pasangan yang gagal sementara, dihitung atau tidak, dipindah ke belakang
// antrian (deferFailing) supaya tidak menahan pasangan lain. Di bawah
// maxPairTempFails penilaian dijeda; setelahnya pasangan dicatat gagal dan
// penilaian lanjut tanpa jeda. Baris gagal dinilai lagi setelah Render atau
// restart.
func (w *Worker) handleScoreError(ctx context.Context, log *slog.Logger, job score.Job, err error) {
	lastOK := w.scoreLastOK
	w.scoreLastOK = false
	if !isPairTempError(err) {
		w.pauseScoring(err)
		return
	}

	f, seen := w.tempFails[job.Key]
	healthy := lastOK
	if seen {
		healthy = w.scoreAnswers != f.answers
	}
	f.answers = w.scoreAnswers
	if healthy || isSlowAnswer(err) {
		f.n++
	}
	w.tempFails[job.Key] = f
	if f.n < maxPairTempFails {
		log.Debug("penilaian AI gagal sementara untuk pasangan ini", "dihitung", f.n, "err", err)
		w.pauseScoring(err)
		return
	}

	msg := fmt.Sprintf("Layanan AI gagal %d kali berturut-turut untuk pasangan ini: %s", f.n, err)
	if ai.IsTimeout(err) {
		msg = fmt.Sprintf("AI terlalu lama menjawab pasangan ini (%d kali berturut-turut).", f.n)
	}
	log.Warn("pasangan dicatat gagal setelah gagal sementara berturut-turut", "kali", f.n, "err", err)
	if w.savePairScore(ctx, log, store.PairScore{FromClipID: job.From, ToClipID: job.To, InputKey: job.Key, Error: shortenErr(msg)}) {
		delete(w.tempFails, job.Key)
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
	w.mu.Unlock()
	w.scorePause.Store(time.Now().Add(scorePauseFor).UnixNano())
	w.scoreJobs = nil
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
