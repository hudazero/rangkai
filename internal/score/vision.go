package score

import (
	"fmt"
	"math"
	"strings"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/store"
)

type ClipVision struct {
	ai.Visual
	Motion *media.Motion `json:"gerak,omitempty"`
}

type Mention struct {
	Term   string   `json:"produk"`
	Start  float64  `json:"mulai"`
	End    float64  `json:"selesai"`
	Status string   `json:"status"`
	Seen   *float64 `json:"terlihat,omitempty"`
}

type Trim struct {
	Head    float64  `json:"buang_awal"`
	Tail    float64  `json:"buang_akhir"`
	Reasons []string `json:"alasan"`
}

type Review struct {
	Product    string        `json:"produk,omitempty"`
	Creative   *ai.Creative  `json:"kreatif,omitempty"`
	Motion     *media.Motion `json:"gerak,omitempty"`
	Sync       []Mention     `json:"sinkronisasi,omitempty"`
	Cut        *Trim         `json:"potongan,omitempty"`
	VisualOnly bool          `json:"visual_saja,omitempty"`
}

func (v ClipVision) Review(c store.Clip) Review {
	r := Review{Product: v.Product, Creative: v.Creative, VisualOnly: c.TranscriptStatus != store.TranscriptDone || norm(fullText(c)) == ""}
	if v.Motion != nil {
		m := *v.Motion
		m.Edges = nil
		r.Motion = &m
		r.Cut = v.suggestCut(c)
	}
	if r.VisualOnly || len(v.Keywords) == 0 {
		return r
	}
	var terms []string
	product := " " + norm(v.Product) + " "
	for _, word := range v.Keywords {
		key := norm(word)
		switch key {
		case "", "produk", "ini", "itu", "botol", "kemasan", "kotak", "warna", "barang", "brand", "merek":
			continue
		}
		if strings.Contains(product, " "+key+" ") {
			terms = append(terms, key)
		}
	}
	if len(terms) == 0 {
		return r
	}
	for _, seg := range c.TranscriptSegments {
		if seg.Start < 0 || seg.End <= seg.Start || seg.Start >= c.DurationSec {
			continue
		}
		s := " " + norm(seg.Text) + " "
		found := ""
		for _, term := range terms {
			if len(term) > len(found) && strings.Contains(s, " "+term+" ") {
				found = term
			}
		}
		if found == "" {
			continue
		}
		m := Mention{Term: found, Start: seg.Start, End: min(seg.End, c.DurationSec), Status: "belum_pasti"}
		nearest := math.Inf(1)
		visible := false
		for _, sample := range v.Samples {
			if sample.Frame < 1 || sample.Frame > len(v.Times) {
				continue
			}
			at := v.Times[sample.Frame-1]
			dist := max(0, m.Start-at, at-m.End)
			inside := at >= m.Start && at < m.End
			if sample.Status == "terlihat" && (dist < nearest || (inside && !visible)) {
				nearest = dist
				m.Seen = &at
				visible = inside
			}
			if sample.Status == "absen" && inside {
				m.Status = "periksa"
			}
		}
		if visible {
			m.Status = "terlihat"
		} else if v.Motion != nil {
			for _, p := range v.Motion.Product {
				if p.Start < m.End && p.End > m.Start && p.End > p.Start {
					at := max(m.Start, p.Start)
					m.Seen = &at
					m.Status = "terlacak"
					break
				}
			}
		}
		r.Sync = append(r.Sync, m)
		if len(r.Sync) >= 12 {
			break
		}
	}
	return r
}

func (r Review) edgeMotion(opening bool, duration float64) string {
	paths := r.Motion.Product
	if len(paths) == 0 {
		return ""
	}
	path := paths[0]
	distance := path.Start
	if !opening {
		path = paths[len(paths)-1]
		distance = duration - path.End
	}
	if distance > 0.4 || path.End-path.Start < 0.25 {
		return ""
	}
	dx, dy := path.To[0]-path.From[0], path.To[1]-path.From[1]
	if dx*dx+dy*dy < 25 {
		return ""
	}
	return fmt.Sprintf(" · estimasi gerak produk (x,y %% dari kiri atas) %v ke %v", path.From, path.To)
}

func (r Review) Context() string {
	var parts []string
	if r.Motion != nil {
		parts = append(parts, fmt.Sprintf("gerak aktif %d%%", r.Motion.Active))
		if r.Motion.Peak > 0 {
			parts = append(parts, fmt.Sprintf("perubahan terbesar %.2f dtk", r.Motion.Peak))
		}
		var movement media.Path
		best := 0
		for _, p := range r.Motion.Product {
			dx, dy := p.To[0]-p.From[0], p.To[1]-p.From[1]
			if d := dx*dx + dy*dy; d >= 25 && d > best {
				movement, best = p, d
			}
		}
		if best > 0 {
			parts = append(parts, fmt.Sprintf("perkiraan posisi produk (x,y %%) %v ke %v pada %.2f–%.2f dtk", movement.From, movement.To, movement.Start, movement.End))
		}
	}
	visible, check := 0, 0
	for _, m := range r.Sync {
		switch m.Status {
		case "terlihat":
			visible++
		case "periksa":
			check++
		}
	}
	if visible > 0 || check > 0 {
		parts = append(parts, fmt.Sprintf("kalimat penyebutan produk dengan sampel terlihat %d, perlu diperiksa %d", visible, check))
	}
	return strings.Join(parts, ", ")
}

func (v ClipVision) suggestCut(c store.Clip) *Trim {
	m := v.Motion
	if m == nil || len(m.Edges) == 0 || c.DurationSec <= media.MinEditLength || c.TranscriptStatus == store.TranscriptQueued || c.TranscriptStatus == store.TranscriptProcessing {
		return nil
	}
	dur := c.DurationSec
	limit := min(3.0, dur*0.2, (dur-media.MinEditLength)/2)
	if limit < 0.1 {
		return nil
	}
	head, tail := limit, limit
	if c.TranscriptStatus == store.TranscriptDone {
		for _, s := range c.TranscriptSegments {
			if strings.TrimSpace(s.Text) == "" {
				continue
			}
			head = min(head, s.Start-0.15)
			tail = min(tail, dur-s.End-0.15)
		}
	}
	find := func(end bool, maxTrim float64) (float64, string) {
		distance := func(at float64) float64 {
			if end {
				return dur - at
			}
			return at
		}
		target := 0.0
		reason := ""
		if !end && m.BlackEnd > 0 {
			target, reason = m.BlackEnd, "layar hitam di awal"
		} else if end && m.FreezeStart > 0 {
			target, reason = dur-m.FreezeStart, "gambar beku di akhir"
		}
		bad, good := -1.0, math.Inf(1)
		for _, s := range v.Samples {
			if s.Frame < 1 || s.Frame > len(v.Times) {
				continue
			}
			d := distance(v.Times[s.Frame-1])
			if d < 0 || d > min(1.2, dur/3) {
				continue
			}
			if s.Status == "terlihat" && reason == "" {
				maxTrim = min(maxTrim, d)
			}
			switch s.Expression {
			case "transisi":
				bad = max(bad, d)
			case "siap":
				good = min(good, d)
			}
		}
		if reason == "" && bad >= 0 && good > bad && good <= maxTrim+0.25 {
			target, reason = (bad+good)/2, "ekspresi beralih ke posisi siap"
		}
		if reason == "" {
			for _, s := range m.Edges {
				d := distance(s.At)
				if d > 0 && d <= min(maxTrim, 0.5) && s.Delta >= 16 {
					target, reason = max(target, d+0.08), "perubahan gambar tajam dekat tepi"
				}
			}
		}
		if reason == "" || target > maxTrim {
			return 0, ""
		}
		cost := math.Inf(1)
		chosen := 0.0
		for _, s := range m.Edges {
			d := distance(s.At)
			if d < target || d > min(maxTrim, target+0.45) || s.Delta >= 10 || (c.HasAudio && !s.Quiet) {
				continue
			}
			value := d - target + 0.035*float64(s.Delta)
			if value < cost {
				cost, chosen = value, d
			}
		}
		return math.Round(chosen*1000) / 1000, reason
	}
	cut := &Trim{}
	var a, b string
	cut.Head, a = find(false, head)
	cut.Tail, b = find(true, tail)
	if cut.Head > 0 {
		cut.Reasons = append(cut.Reasons, a)
	}
	if cut.Tail > 0 {
		cut.Reasons = append(cut.Reasons, b)
	}
	if len(cut.Reasons) == 0 || dur-cut.Head-cut.Tail < media.MinEditLength {
		return nil
	}
	return cut
}
