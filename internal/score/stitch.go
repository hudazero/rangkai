package score

import (
	"math"

	"rangkai/internal/media"
	"rangkai/internal/store"
)

type JoinCut struct {
	After  int    `json:"after"`
	Out    int    `json:"out_frame"`
	In     int    `json:"in_frame"`
	Reason string `json:"reason"`
}

type cutSource struct {
	clip   store.Clip
	fp     media.Fingerprint
	vision ClipVision
}

type cutPoint struct {
	frame           int
	at, pause, cost float64
}

func (src cutSource) points(s store.DraftSegment, fps, budget int, head bool) []cutPoint {
	rate := float64(fps)
	start, end := float64(s.InFrame)/rate, float64(s.OutFrame)/rate
	edge, direction := s.OutFrame, -1
	if head {
		edge, direction = s.InFrame, 1
	}
	for _, l := range s.Layers {
		room := s.Frames() - l.StartFrame - l.Frames()
		if head {
			room = l.StartFrame
		}
		budget = min(budget, room)
	}
	pause := 0.0
	if src.clip.HasAudio && s.Volume > 0 {
		lead, tail := src.fp.QuietMargins(start, end)
		pause = tail
		if head {
			pause = lead
		}
		if src.clip.TranscriptStatus == store.TranscriptDone {
			for _, line := range src.clip.TranscriptSegments {
				if line.End <= start || line.Start >= end {
					continue
				}
				room := end - line.End
				if head {
					room = line.Start - start
				}
				pause = min(pause, max(0, room-.15))
			}
		}
		budget = min(budget, int(math.Floor(pause*rate)))
	}
	step := max(1, int(math.Round(rate*.05)))
	var points []cutPoint
	for n := 0; ; n = min(n+step, budget) {
		frame := edge + direction*n
		at := (float64(frame) + float64(direction)*.5) / rate
		local := at + float64(direction)*.25
		cost := .3 * float64(n) / rate
		if local >= start && local < end {
			if delta, ok := src.fp.Difference(at, src.fp, local); ok {
				cost += min(1, delta*4)
			}
		}
		if m := src.vision.Motion; m != nil {
			if at < m.BlackEnd || (m.FreezeStart > 0 && at >= m.FreezeStart) {
				cost += 2
			}
			for _, t := range m.Changes {
				if t >= start && t < end && math.Abs(at-t) < .12 {
					cost += .6
					break
				}
			}
		}
		for _, sample := range src.vision.Samples {
			if sample.Expression != "transisi" || sample.Frame < 1 || sample.Frame > len(src.vision.Times) {
				continue
			}
			t := src.vision.Times[sample.Frame-1]
			if t >= start && t < end && math.Abs(t-at) < .12 {
				cost += .65
				break
			}
		}
		points = append(points, cutPoint{frame, at, max(0, pause-float64(n)/rate), cost})
		if n == budget {
			return points
		}
	}
}

func SmartCuts(d store.Draft, fps int, clips []store.Clip, raw map[int64][]byte, version string) ([]JoinCut, error) {
	if err := d.Validate(fps, clips); err != nil {
		return nil, err
	}
	sources := make(map[int64]cutSource)
	for _, s := range d.Segments {
		sources[s.ClipID] = cutSource{}
	}
	for _, c := range clips {
		if _, used := sources[c.ID]; !used {
			continue
		}
		v, _ := Visual(c, version)
		src := cutSource{clip: c, vision: v}
		if data := raw[c.ID]; len(data) > 0 {
			var err error
			src.fp, err = media.ParseFingerprint(data)
			if err != nil {
				return nil, err
			}
		}
		sources[c.ID] = src
	}
	room := func(i int) int {
		s := d.Segments[i]
		minimum := fps
		if i > 0 {
			prev := d.Segments[i-1]
			minimum = max(minimum, 2*(prev.Fade()+prev.Overlap()))
		}
		minimum = max(minimum, 2*(s.Fade()+s.Overlap()))
		return max(0, min(3*fps/2, s.Frames()/4, (s.Frames()-minimum)/2))
	}
	cuts := []JoinCut{}
	for i := 1; i < len(d.Segments); i++ {
		left, right := d.Segments[i-1], d.Segments[i]
		if left.Overlap() > 0 || (left.ClipID == right.ClipID && left.OutFrame == right.InFrame) {
			continue
		}
		a, b := sources[left.ClipID], sources[right.ClipID]
		tails := a.points(left, fps, room(i-1), false)
		heads := b.points(right, fps, room(i), true)
		originalDelta, compare := a.fp.Difference(tails[0].at, b.fp, heads[0].at)
		compare = compare && left.Fade() == 0 && !coveredByVideo(left.Layers, left.Frames()-1) && !coveredByVideo(right.Layers, 0)
		cost := func(x, y cutPoint) float64 {
			value := x.cost + y.cost + 1.8*max(0, x.pause+y.pause-.08)
			if compare {
				delta, ok := a.fp.Difference(x.at, b.fp, y.at)
				if !ok || coveredByVideo(left.Layers, x.frame-1-left.InFrame) || coveredByVideo(right.Layers, y.frame-right.InFrame) {
					delta = originalDelta
				}
				value += min(1, delta*3)
			}
			return value
		}
		original := cost(tails[0], heads[0])
		best := original
		cut := JoinCut{After: i, Out: left.OutFrame, In: right.InFrame}
		for _, x := range tails {
			for _, y := range heads {
				if value := cost(x, y); value < best {
					best, cut.Out, cut.In = value, x.frame, y.frame
				}
			}
		}
		if original-best < .18 {
			continue
		}
		cut.Reason = "Kurangi perubahan gambar di sambungan"
		if tails[0].pause+heads[0].pause > .18 {
			cut.Reason = "Pendekkan jeda senyap di sambungan"
		}
		cuts = append(cuts, cut)
	}
	return cuts, nil
}
