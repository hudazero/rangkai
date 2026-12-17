package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

const maxVisionRejects = 3

type videoDescriber interface {
	NativeVideoEnabled() bool
	DescribeClipVideo(ctx context.Context, video []byte, duration float64, times []float64) (ai.Visual, error)
}

type visionJob struct {
	projectID, id, revision int64
	duration                float64
	fps                     int
	checkEdges              bool
}

type visionFail struct {
	revision int64
	pairFail
}

func (w *Worker) VisionState(id, revision int64) (pending, failed bool) {
	paused := w.ScorePaused() != ""
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.describer == nil || w.visionOff {
		return false, false
	}
	if v, skip := w.visionSkip[id]; skip && v == revision {
		return false, true
	}
	return !paused && !time.Now().Before(w.visionRetry), false
}

func (w *Worker) VisionOff() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.visionOff
}

func (w *Worker) RetryVision(ids ...int64) {
	w.mu.Lock()
	for _, id := range ids {
		delete(w.visionSkip, id)
		delete(w.visionFails, id)
	}
	if w.visionOff {
		w.visionOff = false
		w.visionRejects = maxVisionRejects - 1
	}
	w.visionRetry = time.Time{}
	w.mu.Unlock()
	w.Wake()
}

func (w *Worker) canRunVision() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.describer != nil && !w.visionOff && !time.Now().Before(w.visionRetry)
}

func (w *Worker) visionReady() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.describer == nil || w.visionOff || time.Now().Before(w.visionRetry) {
		return false
	}
	w.visionRetry = time.Time{}
	return true
}

func (w *Worker) visionDue() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.visionRetry.IsZero() && !time.Now().Before(w.visionRetry)
}

func (w *Worker) visionBlocked(id, revision int64) (skip, retry bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v, ok := w.visionSkip[id]
	f, failed := w.visionFails[id]
	return ok && v == revision, failed && f.revision == revision
}

func (w *Worker) skipVision(job visionJob, rejected bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.visionSkip[job.id] = job.revision
	delete(w.visionFails, job.id)
	if rejected {
		w.visionRejects++
		w.visionOff = w.visionRejects >= maxVisionRejects
	}
}

func (w *Worker) visionFailed(job visionJob, err error) {
	config := ai.IsConfigError(err) || apiStatus(err) == http.StatusTooManyRequests
	healthy := w.scoreLastOK.Swap(false)
	ans := w.scoreAnswers.Load()
	wait := scorePauseFor
	w.mu.Lock()
	if config {
		if w.visionLimited {
			wait *= 2
		}
		w.visionLimited = true
	}
	f, seen := w.visionFails[job.id]
	if seen && f.revision == job.revision {
		healthy = ans != f.answers
	} else {
		f = visionFail{revision: job.revision}
	}
	f.answers = ans
	if isPairTempError(err) && (healthy || isSlowAnswer(err)) {
		f.n++
	}
	if !config {
		w.visionFails[job.id] = f
	}
	stop := f.n >= maxPairTempFails
	if stop {
		w.visionSkip[job.id] = job.revision
		delete(w.visionFails, job.id)
	}
	w.visionRetry = time.Now().Add(wait)
	w.mu.Unlock()
	log := w.log.With("klip", job.id, "status", apiStatus(err))
	if stop {
		log.Warn("analisis visual gagal berulang, memakai transkrip")
	} else {
		log.Warn("analisis visual tertunda")
	}
	if config {
		w.pauseScoring(err)
	}
}

func (w *Worker) describeOne(ctx context.Context, job visionJob) {
	log := w.log.With("klip", job.id)
	raw, err := w.store.VisionSource(ctx, job.id, job.revision)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
			w.pauseScoringFor(reasonSaveFailed, err)
		}
		return
	}
	var fp media.Fingerprint
	if len(raw) > 0 {
		fp, err = media.ParseFingerprint(raw)
		if err != nil {
			log.Warn("sidik jari tidak terbaca, memakai waktu sampel tetap")
		}
	}
	extract, cancel := context.WithTimeout(ctx, visualTimeout)
	path := w.layout.Clip(job.projectID, job.id)
	sheet, times, err := w.tools.VisionSheet(extract, path, job.duration, job.fps, fp)
	cancel()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Warn("gagal membuat cuplikan AI, memakai transkrip", "err", redactRoot(err.Error(), w.layout.Root))
		w.skipVision(job, false)
		return
	}
	var v ai.Visual
	usedVideo := false
	if vd, ok := w.describer.(videoDescriber); ok && vd.NativeVideoEnabled() {
		vextract, vcancel := context.WithTimeout(ctx, visualTimeout)
		videoMP4, verr := w.tools.VisionVideo(vextract, path, job.duration)
		vcancel()
		if ctx.Err() != nil {
			return
		}
		if verr != nil {
			log.Warn("gagal membuat video AI, memakai cuplikan gambar", "err", redactRoot(verr.Error(), w.layout.Root))
		} else {
			call, cancel := context.WithTimeout(ctx, scoreTimeout)
			v, err = vd.DescribeClipVideo(call, videoMP4, job.duration, times)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, ai.ErrNoVideo) || errors.Is(err, ai.ErrBadAnswer) || apiStatus(err) == http.StatusRequestEntityTooLarge {
				log.Info("model gagal membaca video klip, memakai cuplikan gambar")
			} else {
				usedVideo = true
			}
		}
	}
	if !usedVideo {
		call, cancel := context.WithTimeout(ctx, scoreTimeout)
		v, err = w.describer.DescribeClip(call, sheet, times)
		cancel()
		if ctx.Err() != nil {
			return
		}
	}
	switch {
	case errors.Is(err, ai.ErrNoVision):
		w.skipVision(job, true)
		log.Info("model menolak gambar klip, memakai transkrip")
		return
	case errors.Is(err, ai.ErrBadAnswer), apiStatus(err) == http.StatusRequestEntityTooLarge:
		w.skipVision(job, false)
		log.Warn("analisis visual tidak dapat dipakai, memakai transkrip")
		return
	case err != nil:
		w.visionFailed(job, err)
		return
	}
	w.scoreAnswers.Add(1)
	w.scoreLastOK.Store(true)
	w.mu.Lock()
	delete(w.visionFails, job.id)
	w.visionRejects = 0
	w.visionLimited = false
	w.mu.Unlock()
	var anchors []media.Anchor
	for _, s := range v.Samples {
		if s.Frame >= 1 && s.Frame <= len(times) {
			anchors = append(anchors, media.Anchor{At: times[s.Frame-1], Box: s.Box})
		}
	}
	scan, cancel := context.WithTimeout(ctx, visualTimeout)
	motion, scanErr := w.tools.ScanMotion(scan, path, job.duration, fp.Audio, anchors)
	if scanErr != nil && ctx.Err() == nil {
		log.Warn("gerak tidak terukur, memakai sampel visual", "err", redactRoot(scanErr.Error(), w.layout.Root))
	}
	if motion != nil && job.checkEdges && scan.Err() == nil {
		info, edgeErr := w.tools.EdgeTimes(scan, path, job.duration)
		if edgeErr != nil {
			log.Warn("gagal mengukur batas potong visual", "err", redactRoot(edgeErr.Error(), w.layout.Root))
		} else {
			if info.BlackEnd != nil && !info.BlackCapped {
				motion.BlackEnd = *info.BlackEnd
			}
			if info.FreezeStart != nil {
				motion.FreezeStart = *info.FreezeStart
			}
		}
	}
	cancel()
	if ctx.Err() != nil {
		return
	}
	data, err := json.Marshal(score.ClipVision{Visual: v, Motion: motion})
	if err == nil {
		err = w.store.SaveVision(ctx, job.id, job.revision, ai.VisionVersion(w.opts.Scorer.ScoreVersion()), string(data), sheet)
	}
	if err != nil && ctx.Err() == nil {
		w.pauseScoringFor(reasonSaveFailed, err)
	}
}
