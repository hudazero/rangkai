package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ErrNoVideo berarti file tidak punya stream video.
var ErrNoVideo = errors.New("file tidak berisi video")

// Probe adalah informasi dasar sebuah file video.
type Probe struct {
	Duration   float64 // detik
	Width      int     // lebar tampilan (sudah memperhitungkan rotasi)
	Height     int     // tinggi tampilan (sudah memperhitungkan rotasi)
	FPS        float64
	Rotation   int // derajat, dari metadata ponsel
	VideoIndex int // index stream video di file
	AudioIndex int // index stream audio, -1 bila tidak ada
	VideoCodec string
}

// HasAudio melaporkan apakah file punya stream audio.
func (p Probe) HasAudio() bool {
	return p.AudioIndex >= 0
}

type ffprobeOutput struct {
	Streams []struct {
		Index        int               `json:"index"`
		CodecType    string            `json:"codec_type"`
		CodecName    string            `json:"codec_name"`
		Width        int               `json:"width"`
		Height       int               `json:"height"`
		AvgFrameRate string            `json:"avg_frame_rate"`
		RFrameRate   string            `json:"r_frame_rate"`
		Duration     string            `json:"duration"`
		Tags         map[string]string `json:"tags"`
		Disposition  struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		SideDataList []struct {
			Rotation float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// Probe membaca informasi file dengan ffprobe.
func (t Tools) Probe(ctx context.Context, path string) (Probe, error) {
	out, err := run(ctx, t.FFprobe,
		"-v", "error",
		"-print_format", "json",
		"-show_format", "-show_streams",
		path)
	if err != nil {
		return Probe{}, err
	}
	return parseProbe(out)
}

func parseProbe(data []byte) (Probe, error) {
	var raw ffprobeOutput
	if err := json.Unmarshal(data, &raw); err != nil {
		return Probe{}, fmt.Errorf("membaca hasil ffprobe: %w", err)
	}

	p := Probe{VideoIndex: -1, AudioIndex: -1}
	var videoDuration float64
	for _, s := range raw.Streams {
		switch s.CodecType {
		case "video":
			// Lewati cover art (gambar yang ditempel di file).
			if p.VideoIndex >= 0 || s.Disposition.AttachedPic == 1 {
				continue
			}
			p.VideoIndex = s.Index
			p.VideoCodec = s.CodecName
			p.Width, p.Height = s.Width, s.Height
			p.FPS = parseRate(s.AvgFrameRate)
			if p.FPS == 0 {
				p.FPS = parseRate(s.RFrameRate)
			}
			p.Rotation = rotationOf(s.Tags["rotate"], s.SideDataList)
			if p.Rotation == 90 || p.Rotation == 270 {
				p.Width, p.Height = p.Height, p.Width
			}
			videoDuration = parseFloat(s.Duration)
		case "audio":
			if p.AudioIndex < 0 {
				p.AudioIndex = s.Index
			}
		}
	}
	if p.VideoIndex < 0 {
		return Probe{}, ErrNoVideo
	}

	p.Duration = videoDuration
	if p.Duration <= 0 {
		p.Duration = parseFloat(raw.Format.Duration)
	}
	return p, nil
}

// rotationOf mengembalikan rotasi 0, 90, 180, atau 270 derajat.
func rotationOf(tag string, sideData []struct {
	Rotation float64 `json:"rotation"`
}) int {
	deg := parseFloat(tag)
	for _, sd := range sideData {
		if sd.Rotation != 0 {
			deg = sd.Rotation
		}
	}
	r := int(math.Round(deg)) % 360
	if r < 0 {
		r += 360
	}
	return r
}

// parseRate mengubah "30000/1001" menjadi 29.97.
func parseRate(s string) float64 {
	num, den, ok := strings.Cut(s, "/")
	if !ok {
		return parseFloat(s)
	}
	n, d := parseFloat(num), parseFloat(den)
	if d == 0 {
		return 0
	}
	return math.Round(n/d*100) / 100
}

func parseFloat(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}
