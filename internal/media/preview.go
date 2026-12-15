package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Preview merakit pratinjau kombinasi dari klip yang sudah dinormalisasi.
// Prosesnya sama dengan render akhir (Concat: concat demuxer, -c copy,
// +faststart) tetapi tanpa subtitle dan tanpa encode, jadi selesai dalam
// hitungan ratusan milidetik.
//
// Hasil ditulis dulu ke file sementara berakhiran .tmp di folder yang sama,
// lalu di-rename ke out. Pembaca tidak pernah melihat file setengah jadi.
// Bila gagal (termasuk ctx dibatalkan), file sementara dihapus dan file out
// lama, bila ada, tidak tersentuh. Folder out dibuat bila belum ada.
func (t Tools) Preview(ctx context.Context, inputs []string, out string) error {
	if len(inputs) == 0 {
		return errors.New("tidak ada klip untuk pratinjau")
	}
	for _, in := range inputs {
		info, err := os.Stat(in)
		if err != nil {
			return fmt.Errorf("klip pratinjau tidak bisa dibaca: %w", err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("klip pratinjau tidak valid: %s", filepath.Base(in))
		}
	}
	dir := filepath.Dir(out)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("membuat folder pratinjau: %w", err)
	}

	// Nama sementara unik supaya dua proses tidak pernah menulis file yang
	// sama; akhiran .tmp membuatnya mudah dibersihkan saat start.
	f, err := os.CreateTemp(dir, filepath.Base(out)+".*.tmp")
	if err != nil {
		return fmt.Errorf("membuat file pratinjau sementara: %w", err)
	}
	tmp := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("membuat file pratinjau sementara: %w", err)
	}

	if err := t.Concat(ctx, inputs, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := ctx.Err(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, out); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("menyimpan pratinjau: %w", err)
	}
	return nil
}
