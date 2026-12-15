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

type visionJob struct {
	projectID, id, revision int64
	duration                float64
	fps                     int
	checkEdges              bool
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
		w.visionSkip[job.id] = job.revision
		return
	}
	call, cancel := context.WithTimeout(ctx, scoreTimeout)
	v, err := w.describer.DescribeClip(call, sheet, times)
	cancel()
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, ai.ErrNoVision):
		w.visionOff = true
		log.Info("model menolak gambar, penilaian dilanjutkan tanpa gambar")
		return
	case errors.Is(err, ai.ErrBadAnswer), apiStatus(err) == http.StatusRequestEntityTooLarge:
		w.visionSkip[job.id] = job.revision
		log.Warn("analisis visual tidak dapat dipakai, memakai transkrip")
		return
	case err != nil:
		w.visionRetry = time.Now().Add(scorePauseFor)
		log.Warn("analisis visual tertunda", "status", apiStatus(err))
		if ai.IsConfigError(err) || apiStatus(err) == http.StatusTooManyRequests {
			w.pauseScoring(err)
		}
		return
	}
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
