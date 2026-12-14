package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Concat menggabungkan klip yang sudah dinormalisasi menjadi satu video tanpa
// encode ulang (-c copy), jadi cepat walau tanpa GPU. Semua input harus hasil
// Normalize dengan opsi yang sama.
func (t Tools) Concat(ctx context.Context, inputs []string, out string) error {
	if len(inputs) == 0 {
		return errors.New("tidak ada klip untuk digabung")
	}

	list, err := os.CreateTemp(filepath.Dir(out), "concat-*.txt")
	if err != nil {
		return fmt.Errorf("membuat daftar concat: %w", err)
	}
	defer os.Remove(list.Name())

	if _, err := list.WriteString(concatList(inputs)); err != nil {
		list.Close()
		return fmt.Errorf("menulis daftar concat: %w", err)
	}
	if err := list.Close(); err != nil {
		return fmt.Errorf("menulis daftar concat: %w", err)
	}

	_, err = run(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-v", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", list.Name(),
		"-map", "0", "-c", "copy",
		"-movie_timescale", "90000",
		"-movflags", "+faststart",
		"-f", "mp4", out,
	)
	return err
}

// concatList membuat isi file daftar untuk concat demuxer ffmpeg.
// Path absolut dengan garis miring maju; tanda petik tunggal di-escape.
func concatList(inputs []string) string {
	var b strings.Builder
	b.WriteString("ffconcat version 1.0\n")
	for _, in := range inputs {
		if abs, err := filepath.Abs(in); err == nil {
			in = abs
		}
		p := strings.ReplaceAll(filepath.ToSlash(in), "'", `'\''`)
		b.WriteString("file '" + p + "'\n")
	}
	return b.String()
}
