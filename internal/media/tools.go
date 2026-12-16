// Package media membungkus pemanggilan ffmpeg dan ffprobe.
// Semua pemrosesan video dilakukan oleh FFmpeg; Go hanya mengatur alurnya.
package media

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// Tools menyimpan lokasi program FFmpeg yang dipakai aplikasi.
type Tools struct {
	FFmpeg  string // path absolut ke ffmpeg
	FFprobe string // path absolut ke ffprobe
	Version string // baris pertama dari `ffmpeg -version`
}

// FindTools mencari ffmpeg dan ffprobe, lalu membaca versi ffmpeg.
// Dipanggil sekali saat server start supaya error-nya jelas sejak awal.
func FindTools(ctx context.Context, ffmpeg, ffprobe string) (Tools, error) {
	ffmpegPath, err := exec.LookPath(ffmpeg)
	if err != nil {
		return Tools{}, fmt.Errorf("ffmpeg tidak ditemukan (%q): %w", ffmpeg, err)
	}
	if ffmpegPath, err = filepath.Abs(ffmpegPath); err != nil {
		return Tools{}, fmt.Errorf("ffmpeg path (%q): %w", ffmpeg, err)
	}
	ffprobePath, err := exec.LookPath(ffprobe)
	if err != nil {
		return Tools{}, fmt.Errorf("ffprobe tidak ditemukan (%q): %w", ffprobe, err)
	}
	if ffprobePath, err = filepath.Abs(ffprobePath); err != nil {
		return Tools{}, fmt.Errorf("ffprobe path (%q): %w", ffprobe, err)
	}

	out, err := exec.CommandContext(ctx, ffmpegPath, "-version").Output()
	if err != nil {
		return Tools{}, fmt.Errorf("menjalankan ffmpeg -version: %w", err)
	}
	version, _, _ := strings.Cut(string(out), "\n")

	return Tools{
		FFmpeg:  ffmpegPath,
		FFprobe: ffprobePath,
		Version: strings.TrimSpace(version),
	}, nil
}
