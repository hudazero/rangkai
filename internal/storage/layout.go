// Package storage menentukan letak file di folder data.
//
//	data/
//	  rangkai.db
//	  projects/{id}/uploads/{clipID}.{ext}   file asli dari pengguna
//	  projects/{id}/clips/{clipID}.mp4        klip yang sudah dinormalisasi
//	  projects/{id}/clips/{clipID}.sub-*      klip bersubtitle (.mp4) dan file subtitlenya (.ass)
//	  projects/{id}/clips/{clipID}.stt.flac   audio sementara untuk transkrip
//	  projects/{id}/outputs/{outputID}.mp4    video hasil kombinasi
package storage

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// ClipDerived mengembalikan file turunan klip yang ada di disk: klip
// bersubtitle, file subtitlenya, dan audio transkrip. Folder dibaca langsung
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
		if strings.HasPrefix(name, id+".sub-") || name == id+".stt.flac" {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out
}

// Output adalah path video hasil kombinasi.
func (l Layout) Output(projectID, outputID int64) string {
	return filepath.Join(l.ProjectDir(projectID), "outputs", strconv.FormatInt(outputID, 10)+".mp4")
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
