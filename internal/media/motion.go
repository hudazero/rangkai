package media

import (
	"context"
	"errors"
	"fmt"
	"math"
)

const (
	motionSide      = 96
	motionPixels    = motionSide * motionSide
	maxMotionFrames = 1440
	motionRate      = 8
	movingDelta     = 6
)

type Anchor struct {
	At  float64
	Box []int
}

type Path struct {
	Start float64 `json:"mulai"`
	End   float64 `json:"selesai"`
	From  [2]int  `json:"dari"`
	To    [2]int  `json:"ke"`
}

type CutSample struct {
	At    float64 `json:"t"`
	Delta int     `json:"d"`
	Quiet bool    `json:"q,omitempty"`
}

type Motion struct {
	Rate        float64     `json:"fps"`
	Active      int         `json:"aktif"`
	Peak        float64     `json:"puncak"`
	Changes     []float64   `json:"peralihan,omitempty"`
	Product     []Path      `json:"lintasan,omitempty"`
	Edges       []CutSample `json:"tepi,omitempty"`
	BlackEnd    float64     `json:"akhir_hitam,omitempty"`
	FreezeStart float64     `json:"mulai_beku,omitempty"`
}

func (t Tools) ScanMotion(ctx context.Context, path string, dur float64, audio []float32, anchors []Anchor) (*Motion, error) {
	if !(dur > 0) {
		return nil, errNoDuration
	}
	rate := min(float64(motionRate), maxMotionFrames/dur)
	filter := fmt.Sprintf("fps=%.8f:round=up,scale=%d:%d:flags=area,format=gray", rate, motionSide, motionSide)
	data, err := run(ctx, t.FFmpeg, "-nostdin", "-hide_banner", "-v", "error", "-i", path, "-map", "0:v:0", "-an", "-vf", filter, "-frames:v", fmt.Sprint(maxMotionFrames), "-f", "rawvideo", "-")
	if err != nil {
		return nil, err
	}
	n := len(data) / motionPixels
	if n < 1 || len(data)%motionPixels != 0 {
		return nil, errors.New("sampel gerak tidak lengkap")
	}
	frame := func(i int) []byte { return data[i*motionPixels : (i+1)*motionPixels] }
	m := &Motion{Rate: rate}
	deltas := make([]int, n)
	active, peak := 0, 0
	for i := 1; i < n; i++ {
		prev := frame(i - 1)
		sum := 0
		for j, x := range frame(i) {
			d := int(x) - int(prev[j])
			sum += max(d, -d)
		}
		deltas[i] = sum / motionPixels
		if deltas[i] >= movingDelta {
			active++
		}
		if deltas[i] >= movingDelta && deltas[i] > peak {
			peak = deltas[i]
			m.Peak = round3(float64(i) / rate)
		}
		if deltas[i] >= visionSceneDelta && len(m.Changes) < 12 {
			m.Changes = append(m.Changes, round3(float64(i)/rate))
		}
	}
	m.Active = int(math.Round(100 * float64(active) / float64(max(1, n-1))))
	if rate >= 4 {
		lead, trail := quietEdges(audio)
		for i := 1; i < n; i++ {
			at := float64(i) / rate
			if at > edgeWindow && dur-at > edgeWindow {
				continue
			}
			quiet := (at <= dur/2 && at <= lead) || (at > dur/2 && dur-at <= trail)
			m.Edges = append(m.Edges, CutSample{round3(at), deltas[i], quiet})
		}
	}
	bounds := make(map[int]bool)
	for _, a := range anchors {
		bounds[min(n-1, max(0, int(math.Round(a.At*rate))))] = true
	}
	centers := make([][2]int, n)
	for _, a := range anchors {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		b := a.Box
		if len(b) != 4 || min(b[0], b[1]) < 0 || max(b[2], b[3]) > 100 {
			continue
		}
		x, y := b[0]*motionSide/100, b[1]*motionSide/100
		w, h := b[2]*motionSide/100-x, b[3]*motionSide/100-y
		if min(w, h) < 7 || w*h > motionPixels*3/4 {
			continue
		}
		start := min(n-1, max(0, int(math.Round(a.At*rate))))
		ref := frame(start)
		center := func(x, y int) [2]int { return [2]int{(2*x + w) * 50 / motionSide, (2*y + h) * 50 / motionSide} }
		centers[start] = center(x, y)
		if rate < 4 {
			continue
		}
		for _, step := range []int{-1, 1} {
			cx, cy := x, y
			for j := start + step; j >= 0 && j < n; j += step {
				if bounds[j] || deltas[max(j, j-step)] >= visionSceneDelta || ctx.Err() != nil {
					break
				}
				nx, ny, ok := matchPatch(ref, frame(j), x, y, w, h, cx, cy)
				if !ok {
					break
				}
				cx, cy = nx, ny
				p := center(cx, cy)
				if old := centers[j]; old != [2]int{} && (math.Abs(float64(old[0]-p[0])) > 8 || math.Abs(float64(old[1]-p[1])) > 8) {
					break
				}
				centers[j] = p
			}
		}
	}
	start := -1
	for i := 1; i < n && rate >= 4; i++ {
		prev, p := centers[i-1], centers[i]
		if prev == [2]int{} || p == [2]int{} || deltas[i] >= visionSceneDelta ||
			math.Abs(float64(p[0]-prev[0])) >= 15 || math.Abs(float64(p[1]-prev[1])) >= 15 {
			start = -1
			continue
		}
		at := round3(float64(i) / rate)
		if start >= 0 && float64(i-start) <= 2*rate && linearTrack(centers[start:i+1]) {
			last := &m.Product[len(m.Product)-1]
			last.End, last.To = at, p
			continue
		}
		if len(m.Product) >= 64 {
			break
		}
		start = i - 1
		m.Product = append(m.Product, Path{round3(float64(start) / rate), at, prev, p})
	}
	return m, ctx.Err()
}

func linearTrack(points [][2]int) bool {
	last := len(points) - 1
	for i := 1; i < last; i++ {
		for axis := range 2 {
			diff := (points[i][axis]-points[0][axis])*last - (points[last][axis]-points[0][axis])*i
			if max(diff, -diff) > 3*last {
				return false
			}
		}
	}
	return true
}

func quietEdges(audio []float32) (float64, float64) {
	if len(audio) == 0 {
		return 0, 0
	}
	levels := make([]float64, len(audio))
	for i, v := range audio {
		levels[i] = float64(v)
	}
	limit := max(silenceQuietP75, percentile(levels, 0.75)-silenceBelowP75)
	first, last := 0, len(levels)
	for first < len(levels) && levels[first] < limit {
		first++
	}
	for last > 0 && levels[last-1] < limit {
		last--
	}
	return float64(first)*fpAudioStep - silencePadSec, float64(len(levels)-last)*fpAudioStep - silencePadSec
}

func matchPatch(ref, next []byte, x, y, w, h, cx, cy int) (int, int, bool) {
	var offsets [49]int
	lo, hi := 255, 0
	for i := range offsets {
		off := ((2*(i/7)+1)*h/14)*motionSide + (2*(i%7)+1)*w/14
		offsets[i] = off
		v := int(ref[y*motionSide+x+off])
		lo, hi = min(lo, v), max(hi, v)
	}
	if hi-lo < 24 {
		return 0, 0, false
	}
	best, bx, by := 15*len(offsets), -1, -1
	radius := min(8, max(3, min(w, h)/2))
	for j := max(0, cy-radius); j <= min(motionSide-h, cy+radius); j++ {
		for i := max(0, cx-radius); i <= min(motionSide-w, cx+radius); i++ {
			score := 6 * ((i-cx)*(i-cx) + (j-cy)*(j-cy))
			for _, off := range offsets {
				d := int(ref[y*motionSide+x+off]) - int(next[j*motionSide+i+off])
				score += max(d, -d)
				if score >= best {
					break
				}
			}
			if score < best {
				best, bx, by = score, i, j
			}
		}
	}
	return bx, by, bx >= 0
}
