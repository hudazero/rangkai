// Package storage menentukan letak file di folder data.
//
//	data/
//	  rangkai.db
//	  projects/{id}/uploads/{clipID}.{ext}   file asli dari pengguna
//	  projects/{id}/clips/{clipID}.mp4        klip yang sudah dinormalisasi
//	  projects/{id}/clips/{clipID}.sub-*      klip bersubtitle (.mp4) dan file subtitlenya (.ass)
//	  projects/{id}/clips/{clipID}.stt.flac   audio sementara untuk transkrip
//	  projects/{id}/clips/{clipID}.card.jpg   kartu visual 2x2 klip
//	  projects/{id}/outputs/{outputID}.mp4    video hasil kombinasi
//	  projects/{id}/previews/{hash}.mp4       cache pratinjau kombinasi (boleh dihapus kapan saja)
package storage

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Layout menghitung path file di bawah folder data Root.
type Layout struct {
	Root string
}

// DB adalah path database SQLite.
func (l Layout) DB() string {
	return filepath.Join(l.Root, "rangkai.db")
}

// ProjectDir adalah folder milik satu proyek.
func (l Layout) ProjectDir(projectID int64) string {
	return filepath.Join(l.Root, "projects", strconv.FormatInt(projectID, 10))
}

// Upload adalah path file asli. Ekstensi diambil dari nama asli supaya
// ffmpeg bisa mengenali formatnya.
func (l Layout) Upload(projectID, clipID int64, originalName string) string {
	return filepath.Join(l.ProjectDir(projectID), "uploads", strconv.FormatInt(clipID, 10)+safeExt(originalName))
}

// Clip adalah path klip hasil normalisasi.
func (l Layout) Clip(projectID, clipID int64) string {
	return filepath.Join(l.ProjectDir(projectID), "clips", strconv.FormatInt(clipID, 10)+".mp4")
}

// TranscriptAudio adalah file audio sementara yang dikirim untuk transkrip.
func (l Layout) TranscriptAudio(projectID, clipID int64) string {
	return filepath.Join(l.ProjectDir(projectID), "clips", strconv.FormatInt(clipID, 10)+".stt.flac")
}

// SubtitledClip adalah path klip yang subtitlenya sudah dibakar. key
// berubah bila teks, gaya, atau klip dasarnya berubah, jadi file lama tidak
// pernah terpakai lagi. File subtitlenya berada di sebelahnya (.ass).
func (l Layout) SubtitledClip(projectID, clipID int64, key string) string {
	return filepath.Join(l.ProjectDir(projectID), "clips", strconv.FormatInt(clipID, 10)+".sub-"+key+".mp4")
}

// ClipCard adalah path kartu visual 2x2 klip (JPEG), di folder yang sama
// dengan Clip.
func (l Layout) ClipCard(projectID, clipID int64) string {
	return filepath.Join(l.ProjectDir(projectID), "clips", strconv.FormatInt(clipID, 10)+".card.jpg")
}

// ClipDerived mengembalikan file turunan klip yang ada di disk: klip
// bersubtitle, file subtitlenya, audio transkrip, dan kartu visual (termasuk
// file sementaranya .card.jpg.{acak}.tmp). Folder dibaca langsung
// (bukan Glob) supaya karakter khusus di path folder data tidak berpengaruh.
func (l Layout) ClipDerived(projectID, clipID int64) []string {
	dir := filepath.Join(l.ProjectDir(projectID), "clips")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	id := strconv.FormatInt(clipID, 10)
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, id+".sub-") || strings.HasPrefix(name, id+".card.") || name == id+".stt.flac" {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out
}

// Output adalah path video hasil kombinasi.
func (l Layout) Output(projectID, outputID int64) string {
	return filepath.Join(l.ProjectDir(projectID), "outputs", strconv.FormatInt(outputID, 10)+".mp4")
}

// PreviewDir adalah folder cache pratinjau kombinasi milik satu proyek.
// Folder ini tidak dibuat oleh EnsureProjectDirs; media.Tools.Preview
// membuatnya saat pratinjau pertama dirakit.
func (l Layout) PreviewDir(projectID int64) string {
	return filepath.Join(l.ProjectDir(projectID), "previews")
}

// PreviewFile adalah path pratinjau untuk inputKey (lihat PreviewInputKey).
// Nama file hanya berisi 16 karakter heksadesimal pertama dari
// sha256(inputKey), jadi tidak pernah berasal dari input mentah.
func (l Layout) PreviewFile(projectID int64, inputKey string) string {
	sum := sha256.Sum256([]byte(inputKey))
	return filepath.Join(l.PreviewDir(projectID), hex.EncodeToString(sum[:])[:16]+".mp4")
}

// PreviewClip adalah identitas satu klip ternormalisasi untuk kunci cache
// pratinjau: id klip serta ukuran dan waktu ubah file Layout.Clip.
type PreviewClip struct {
	ID      int64
	Size    int64
	ModTime time.Time
}

// PreviewInputKey menyusun kunci cache pratinjau dari combo key dan klip
// penyusunnya (berurutan). Normalisasi ulang mengubah ukuran atau waktu ubah
// file klip, jadi kuncinya ikut berubah dan pratinjau lama tidak terpakai.
func PreviewInputKey(comboKey string, clips []PreviewClip) string {
	var b strings.Builder
	b.WriteString(comboKey)
	for _, c := range clips {
		b.WriteString("|")
		b.WriteString(strconv.FormatInt(c.ID, 10))
		b.WriteString(":")
		b.WriteString(strconv.FormatInt(c.Size, 10))
		b.WriteString(":")
		b.WriteString(strconv.FormatInt(c.ModTime.UnixNano(), 10))
	}
	return b.String()
}

// RemovePreviews menghapus seluruh cache pratinjau proyek, misalnya saat
// klip dihapus. Folder yang tidak ada tidak dianggap error.
func (l Layout) RemovePreviews(projectID int64) error {
	return os.RemoveAll(l.PreviewDir(projectID))
}

// PrunePreviews menjaga cache pratinjau proyek paling banyak keep file .mp4.
// File dengan waktu ubah paling lama dihapus lebih dulu, jadi pemanggil
// perlu memperbarui waktu ubah (os.Chtimes) setiap kali pratinjau dilayani.
// File yang gagal dihapus (misalnya sedang dibuka di Windows) dilewati dan
// error-nya digabung. Mengembalikan jumlah file yang terhapus.
func (l Layout) PrunePreviews(projectID int64, keep int) (int, error) {
	keep = max(keep, 0)
	dir := l.PreviewDir(projectID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".mp4" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // sudah terhapus di antara ReadDir dan Info
		}
		files = append(files, file{filepath.Join(dir, e.Name()), info.ModTime()})
	}
	if len(files) <= keep {
		return 0, nil
	}
	slices.SortFunc(files, func(a, b file) int {
		return cmp.Or(a.mod.Compare(b.mod), strings.Compare(a.path, b.path))
	})
	removed := 0
	var errs []error
	for _, f := range files[:len(files)-keep] {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// tempDirs adalah subfolder proyek yang bisa berisi sisa file sementara:
// pratinjau, klip hasil normalisasi (.mp4.{acak}.tmp, .card.jpg.{acak}.tmp,
// subtitle), dan output render (.mp4.{acak}.tmp beserta daftar concat-nya).
var tempDirs = []string{"previews", "clips", "outputs"}

// RemoveTemps menghapus sisa file sementara di semua proyek: file berakhiran
// .tmp dan daftar concat (concat-*.txt) di folder previews, clips, dan
// outputs, yang tertinggal bila proses mati di tengah normalisasi, render,
// atau perakitan pratinjau. Dipanggil sekali saat start, sebelum worker
// berjalan dan sebelum ada permintaan pratinjau, jadi tidak ada pekerjaan
// yang sedang memakai file itu. Mengembalikan jumlah file yang terhapus.
func (l Layout) RemoveTemps() (int, error) {
	projects, err := os.ReadDir(filepath.Join(l.Root, "projects"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	var errs []error
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		for _, sub := range tempDirs {
			dir := filepath.Join(l.Root, "projects", p.Name(), sub)
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue // proyek tanpa folder ini
			}
			for _, e := range entries {
				name := e.Name()
				if !e.Type().IsRegular() || !isTempName(name) {
					continue
				}
				if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
					continue
				}
				removed++
			}
		}
	}
	return removed, errors.Join(errs...)
}

func isTempName(name string) bool {
	return strings.HasSuffix(name, ".tmp") || (strings.HasPrefix(name, "concat-") && strings.HasSuffix(name, ".txt"))
}

// RemoveOrphanProjects menghapus folder projects/{id} yang proyeknya sudah
// dihapus (deleted mengembalikan true). Folder seperti ini bisa tertinggal
// bila penghapusan proyek gagal karena file masih dibuka (di Windows) atau
// pratinjau yang sedang dirakit menulis lagi ke folder proyek setelah
// dihapus. Folder yang namanya bukan id proyek dibiarkan. Dipanggil saat
// start sebelum worker berjalan. Mengembalikan jumlah folder yang terhapus.
func (l Layout) RemoveOrphanProjects(deleted func(id int64) (bool, error)) (int, error) {
	projects, err := os.ReadDir(filepath.Join(l.Root, "projects"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	var errs []error
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		id, err := strconv.ParseInt(p.Name(), 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != p.Name() {
			continue
		}
		gone, err := deleted(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !gone {
			continue
		}
		if err := l.RemoveProject(id); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// EnsureProjectDirs membuat semua subfolder proyek.
func (l Layout) EnsureProjectDirs(projectID int64) error {
	for _, sub := range []string{"uploads", "clips", "outputs"} {
		if err := os.MkdirAll(filepath.Join(l.ProjectDir(projectID), sub), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// RemoveProject menghapus seluruh folder proyek.
func (l Layout) RemoveProject(projectID int64) error {
	return os.RemoveAll(l.ProjectDir(projectID))
}

// safeExt mengembalikan ekstensi huruf kecil yang hanya berisi huruf/angka,
// atau string kosong bila ekstensinya aneh.
func safeExt(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if len(ext) < 2 || len(ext) > 8 {
		return ""
	}
	for _, r := range ext[1:] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	return ext
}
