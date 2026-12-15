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
//
// Concat demuxer hanya mencatat input yang hilang atau rusak lalu keluar
// dengan kode 0, sehingga hasilnya terpotong diam-diam. Karena itu stderr
// diperiksa (lihat concatFailure). -xerror tidak dipakai karena membuat
// peringatan DTS audio yang wajar di sambungan klip menjadi fatal.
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

	stderr, err := runStderr(ctx, t.FFmpeg,
		"-hide_banner", "-nostdin", "-v", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", list.Name(),
		"-map", "0", "-c", "copy",
		"-movie_timescale", "90000",
		"-movflags", "+faststart",
		"-f", "mp4", out,
	)
	if err != nil {
		return err
	}
	if msg := concatFailure(stderr); msg != "" {
		return fmt.Errorf("ffmpeg gagal membaca klip: %s", msg)
	}
	return nil
}

// concatFailure mencari pesan concat demuxer yang menandakan ada input
// yang tidak terbaca walau ffmpeg keluar dengan kode 0. Mengembalikan baris
// pesannya (dipotong) atau string kosong.
func concatFailure(stderr []byte) string {
	for _, line := range strings.Split(string(stderr), "\n") {
		if strings.Contains(line, "Impossible to open") || strings.Contains(line, "Error during demuxing") {
			line = strings.TrimSpace(line)
			if len(line) > maxErrText {
				line = line[:maxErrText] + "…"
			}
			return line
		}
	}
	return ""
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
