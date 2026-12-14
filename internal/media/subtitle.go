package media

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
)

// ExtractAudio mengambil audio klip sebagai FLAC mono 16 kHz untuk
// transkripsi. Format ini cukup untuk Whisper dan jauh lebih kecil dari
// audio asli: satu menit kira-kira 1 MB.
func (t Tools) ExtractAudio(ctx context.Context, in, out string) error {
	_, err := run(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-v", "error", "-y",
		"-i", in,
		"-vn", "-map", "0:a:0", "-ac", "1", "-ar", "16000",
		"-c:a", "flac", "-f", "flac", out,
	)
	return err
}

// safeFilterName adalah nama file yang aman ditulis langsung di filter graph
// ffmpeg tanpa escape.
var safeFilterName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// BurnSubtitles membakar subtitle ASS ke klip hasil Normalize. Video
// di-encode ulang dengan parameter yang sama persis dengan Normalize dan
// audionya disalin, jadi hasilnya tetap bisa digabung dengan Concat.
//
// File ASS harus berada di folder yang sama dengan out dan namanya hanya
// berisi huruf, angka, titik, minus, atau garis bawah: ffmpeg dijalankan
// di folder itu supaya path tidak perlu di-escape di filter graph.
func (t Tools) BurnSubtitles(ctx context.Context, in, assPath, out string, fps int) error {
	if fps <= 0 {
		return fmt.Errorf("fps tidak valid: %d", fps)
	}
	dir, name := filepath.Split(assPath)
	if !safeFilterName.MatchString(name) {
		return fmt.Errorf("nama file subtitle tidak aman: %q", name)
	}
	in, err := filepath.Abs(in)
	if err != nil {
		return err
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return err
	}

	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-y",
		"-i", in,
		"-map", "0:v:0", "-map", "0:a?",
		"-vf", "ass=" + name,
	}
	args = append(args, videoEncodeArgs(fps)...)
	args = append(args, "-c:a", "copy")
	args = append(args, mp4Args(out)...)
	_, err = runIn(ctx, dir, t.FFmpeg, args...)
	return err
}
