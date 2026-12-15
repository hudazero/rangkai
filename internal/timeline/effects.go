package timeline

import "errors"

var (
	ErrCamera        = errors.New("Periksa arah kamera, fokus, dan pembesaran 1–30 persen. Gerakan perlu minimal dua frame.")
	ErrTransition    = errors.New("Transisi perlu dua segmen. Durasi minimal dua frame, maksimal satu detik dan separuh segmen terpendek.")
	ErrLayerBoundary = errors.New("Dissolve memerlukan ujung kedua segmen yang bebas lapisan. Pendekkan transisi atau pilih pudar.")
)

type Effects struct {
	Camera     *Camera     `json:"camera,omitempty"`
	Transition *Transition `json:"transition,omitempty"`
}

type Camera struct {
	Type      string `json:"type"`
	AmountPct int    `json:"amount_pct"`
	Focus     string `json:"focus,omitempty"`
}

type Transition struct {
	Type   string `json:"type"`
	Frames int    `json:"frames"`
}

func (e Effects) Validate(fps, length, next int) error {
	if c := e.Camera; c != nil {
		if length < 2 || c.AmountPct < 1 || c.AmountPct > 30 {
			return ErrCamera
		}
		switch c.Type {
		case "zoom-in", "zoom-out":
			switch c.Focus {
			case "", "center", "left", "right", "top", "bottom", "top-left", "top-right", "bottom-left", "bottom-right":
			default:
				return ErrCamera
			}
		case "pan-left", "pan-right", "pan-up", "pan-down":
			if c.Focus != "" {
				return ErrCamera
			}
		default:
			return ErrCamera
		}
	}
	if t := e.Transition; t != nil {
		if (t.Type != "fade" && t.Type != "dissolve") || t.Frames < 2 || t.Frames > min(fps, length/2, next/2) {
			return ErrTransition
		}
	}
	return nil
}

func (e Effects) Overlap() int {
	if t := e.Transition; t != nil && t.Type == "dissolve" {
		return t.Frames
	}
	return 0
}

func (e Effects) Fade() int {
	if t := e.Transition; t != nil && t.Type == "fade" {
		return t.Frames
	}
	return 0
}
