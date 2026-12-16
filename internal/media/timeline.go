package media

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"rangkai/internal/timeline"
)

type VideoRange struct {
	Path    string
	In, Out int
}

type TimelineSegment struct {
	VideoRange
	timeline.Effects
	Volume   float64
	Overlays []VideoOverlay
}

type VideoOverlay struct {
	VideoRange
	At       int
	Position string
	WidthPct int
}

func (l VideoOverlay) compose(graph *strings.Builder, base string, input int) (string, error) {
	x, y := "0", "0"
	extra := fmt.Sprintf("[v%d]", input)
	if l.Position != "" && l.Position != "full" {
		if l.WidthPct < 20 || l.WidthPct > 60 {
			return "", fmt.Errorf("ukuran B-roll tidak valid")
		}
		x, y = "main_w*0.04", "main_h*0.04"
		switch l.Position {
		case "top-left":
		case "top-right":
			x = "main_w*0.96-overlay_w"
		case "bottom-left":
			y = "main_h*0.96-overlay_h"
		case "bottom-right":
			x, y = "main_w*0.96-overlay_w", "main_h*0.96-overlay_h"
		default:
			return "", fmt.Errorf("posisi B-roll tidak valid")
		}
		fmt.Fprintf(graph, "%sscale=trunc(iw*%d/200)*2:-2[pip%d];", extra, l.WidthPct, input)
		extra = fmt.Sprintf("[pip%d]", input)
	}
	result := fmt.Sprintf("[over%d]", input)
	fmt.Fprintf(graph, "%s%soverlay=x=%s:y=%s:eof_action=pass:repeatlast=0:enable='between(n,%d,%d)'%s;",
		base, extra, x, y, l.At, l.At+l.Out-l.In-1, result)
	return result, nil
}

func cameraFilter(c timeline.Camera, frames int, position string) string {
	progress := fmt.Sprintf("(.5-.5*cos(PI*(%s)/%d))", position, frames-1)
	amount := strconv.FormatFloat(float64(c.AmountPct)/100, 'f', 2, 64)
	x, y := ".5", ".5"
	switch c.Type {
	case "zoom-in", "zoom-out":
		if c.Type == "zoom-out" {
			progress = "(1-" + progress + ")"
		}
		amount += "*" + progress
		if strings.HasSuffix(c.Focus, "left") {
			x = "0"
		} else if strings.HasSuffix(c.Focus, "right") {
			x = "1"
		}
		if strings.HasPrefix(c.Focus, "top") {
			y = "0"
		} else if strings.HasPrefix(c.Focus, "bottom") {
			y = "1"
		}
	case "pan-left":
		x = "(1-" + progress + ")"
	case "pan-right":
		x = progress
	case "pan-up":
		y = "(1-" + progress + ")"
	case "pan-down":
		y = progress
	}
	left, top := "-W*"+amount+"*"+x, "-H*"+amount+"*"+y
	right, bottom := "W*(1+"+amount+"*(1-"+x+"))", "H*(1+"+amount+"*(1-"+y+"))"
	return fmt.Sprintf("perspective=sense=destination:eval=frame:x0=%s:y0=%s:x1=%s:y1=%s:x2=%s:y2=%s:x3=%s:y3=%s",
		left, top, right, top, left, bottom, right, bottom)
}

type WatermarkLogo struct {
	Path     string
	Position string
	Opacity  int
	TargetPx int
}

func (t Tools) RenderTimeline(ctx context.Context, parts []TimelineSegment, fps int, assPath, out string) error {
	return t.RenderTimelineWithWatermark(ctx, parts, fps, assPath, nil, out)
}

func (t Tools) RenderTimelineWithWatermark(ctx context.Context, parts []TimelineSegment, fps int, assPath string, wm *WatermarkLogo, out string) error {
	if fps < 1 || len(parts) == 0 {
		return fmt.Errorf("timeline kosong atau FPS tidak valid")
	}
	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-y", "-filter_complex_threads", "2"}
	var graph, concat strings.Builder
	var prevVideo, prevAudio string
	groups, groupFrames := 0, 0
	inputs := 0
	add := func(src VideoRange, offset int) (int, error) {
		path, err := filepath.Abs(src.Path)
		if err != nil {
			return 0, err
		}
		idx := inputs
		inputs++
		args = append(args, "-threads", "1", "-i", path)
		fmt.Fprintf(&graph, "[%d:v:0]trim=start_frame=%d:end_frame=%d,settb=1/%d,setpts=N+%d[v%d];",
			idx, src.In, src.Out, fps, offset, idx)
		return idx, nil
	}
	for i, part := range parts {
		frames := part.Out - part.In
		next := 0
		if i+1 < len(parts) {
			next = parts[i+1].Out - parts[i+1].In
		}
		if err := part.Effects.Validate(fps, frames, next); err != nil {
			return err
		}
		base, err := add(part.VideoRange, 0)
		if err != nil {
			return err
		}
		video := fmt.Sprintf("[v%d]", base)
		if part.Camera != nil {
			fmt.Fprintf(&graph, "%s%s[cam%d];", video, cameraFilter(*part.Camera, frames, "on-1"), i)
			video = fmt.Sprintf("[cam%d]", i)
		}
		for _, layer := range part.Overlays {
			extra, err := add(layer.VideoRange, layer.At)
			if err != nil {
				return err
			}
			video, err = layer.compose(&graph, video, extra)
			if err != nil {
				return err
			}
		}
		var incoming timeline.Effects
		if i > 0 {
			incoming = parts[i-1].Effects
		}
		if n := (incoming.Fade() + 1) / 2; n > 0 {
			fmt.Fprintf(&graph, "%sfade=t=in:start_frame=0:nb_frames=%d[fi%d];", video, n, i)
			video = fmt.Sprintf("[fi%d]", i)
		}
		if n := part.Fade() / 2; n > 0 {
			fmt.Fprintf(&graph, "%sfade=t=out:start_frame=%d:nb_frames=%d[fo%d];", video, frames-n-1, n, i)
			video = fmt.Sprintf("[fo%d]", i)
		}
		first := part.In * audioSampleRate / fps
		length := (part.Out - part.In) * audioSampleRate / fps
		fmt.Fprintf(&graph, "[%d:a:0]atrim=start_sample=%d:end_sample=%d,asetpts=N/SR/TB,volume=%s[a%d];",
			base, first, first+length, strconv.FormatFloat(part.Volume, 'f', -1, 64), i)
		audio := fmt.Sprintf("[a%d]", i)
		if overlap := incoming.Overlap(); overlap > 0 {
			fmt.Fprintf(&graph, "%s%sxfade=transition=fade:duration=%.9f:offset=%.9f[mixv%d];",
				prevVideo, video, float64(overlap)/float64(fps), float64(groupFrames-overlap)/float64(fps), i)
			fmt.Fprintf(&graph, "%s%sacrossfade=ns=%d:c1=tri:c2=tri[mixa%d];", prevAudio, audio, overlap*audioSampleRate/fps, i)
			video, audio = fmt.Sprintf("[mixv%d]", i), fmt.Sprintf("[mixa%d]", i)
			groupFrames -= overlap
		}
		groupFrames += frames
		if part.Overlap() > 0 {
			prevVideo, prevAudio = video, audio
		} else {
			concat.WriteString(video + audio)
			groups++
			groupFrames = 0
		}
	}
	fmt.Fprintf(&graph, "%sconcat=n=%d:v=1:a=1[vc][ac];[ac]asetpts=N/SR/TB[a];[vc]settb=1/%d,setpts=N", concat.String(), groups, fps)
	dir := ""
	if assPath != "" {
		var name string
		dir, name = filepath.Split(assPath)
		if !safeFilterName.MatchString(name) {
			return fmt.Errorf("nama file subtitle tidak valid")
		}
		graph.WriteString(",ass=" + name)
	}
	if wm == nil {
		graph.WriteString("[v]")
	} else {
		logoAbs, err := filepath.Abs(wm.Path)
		if err != nil {
			return err
		}
		if _, err := os.Stat(logoAbs); err != nil {
			return fmt.Errorf("logo watermark tidak ditemukan: %w", err)
		}
		logoIdx := inputs
		inputs++
		args = append(args, "-threads", "1", "-i", logoAbs)
		targetPx := max(32, wm.TargetPx)
		opacity := wm.Opacity
		if opacity == 0 {
			opacity = 75
		} else {
			opacity = min(100, max(15, opacity))
		}
		alpha := strconv.FormatFloat(float64(opacity)/100.0, 'f', 3, 64)
		x, y := "main_w*0.96-overlay_w", "main_h*0.035"
		bottomY := "'if(gt(main_h,main_w),main_h*0.88-overlay_h,main_h*0.965-overlay_h)'"
		switch wm.Position {
		case "top-left":
			x, y = "main_w*0.04", "main_h*0.035"
		case "bottom-left":
			x, y = "main_w*0.04", bottomY
		case "bottom-right":
			x, y = "main_w*0.96-overlay_w", bottomY
		}
		fmt.Fprintf(&graph, "[vbase];[%d:v:0]format=rgba,scale='min(%d,iw)':-1,colorchannelmixer=aa=%s[wm];[vbase][wm]overlay=x=%s:y=%s:eof_action=repeat:repeatlast=1:format=auto,format=yuv420p[v]",
			logoIdx, targetPx, alpha, x, y)
	}
	dst, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	if graph.Len()+len(strings.Join(args, " ")) > 24000 {
		script := dst + ".filters"
		defer os.Remove(script)
		if err := os.WriteFile(script, []byte(graph.String()), 0600); err != nil {
			return fmt.Errorf("menulis filter timeline: %w", err)
		}
		args = append(args, "-filter_complex_script", script)
	} else {
		args = append(args, "-filter_complex", graph.String())
	}
	args = append(args, "-map", "[v]", "-map", "[a]", "-r", strconv.Itoa(fps))
	args = append(args, videoEncodeArgs(fps)...)
	args = append(args, "-c:a", "aac", "-b:a", audioBitrate, "-ar", strconv.Itoa(audioSampleRate), "-ac", "2")
	args = append(args, mp4Args(dst)...)
	_, err = runIn(ctx, dir, t.FFmpeg, args...)
	return err
}
