package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"rangkai/internal/disk"
	"rangkai/internal/store"
)

// maxFilenameLen membatasi panjang nama file asli yang disimpan.
const maxFilenameLen = 200

// skippedFile adalah file yang tidak disimpan karena sama persis dengan klip
// yang sudah ada.
type skippedFile struct {
	Name        string `json:"name"`
	Reason      string `json:"reason"`
	DuplicateOf int64  `json:"duplicate_of"`
}

// handleUploadClips menerima satu atau beberapa file video (field "files")
// untuk satu segmen. File dibaca bertahap (streaming) langsung ke disk,
// jadi file besar tidak memenuhi memori. File yang isinya sama persis dengan
// klip yang sudah ada di proyek dilewati dan dilaporkan di "skipped".
func (s *server) handleUploadClips(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	seg := store.Segment(r.URL.Query().Get("segment"))
	if !seg.Valid() {
		s.writeError(w, http.StatusBadRequest, "Parameter segment harus hook, body, atau cta.")
		return
	}
	ctx := r.Context()
	if _, err := s.Store.GetProject(ctx, id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	if err := s.Layout.EnsureProjectDirs(id); err != nil {
		s.Log.Error("gagal membuat folder proyek", "proyek", id, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal menyiapkan folder proyek.")
		return
	}

	if msg := s.checkDiskForUpload(r.ContentLength); msg != "" {
		s.writeError(w, http.StatusInsufficientStorage, msg)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.MaxUploadBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "Request harus multipart/form-data dengan field files.")
		return
	}

	clips := []store.Clip{}
	skipped := []skippedFile{}
	defer func() {
		// Klip yang sudah selesai diupload tetap disimpan walau file berikutnya gagal.
		if len(clips) > 0 {
			if s.LLMEnabled && s.ScoreVersion != "" {
				_ = s.Store.SetDraftAI(context.WithoutCancel(ctx), id)
			}
			s.Worker.Wake()
		}
	}()

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
		if part.FormName() != "files" || part.FileName() == "" {
			part.Close()
			continue
		}

		c, err := s.saveUpload(r, id, seg, part)
		part.Close()
		var dup *store.DuplicateError
		if errors.As(err, &dup) {
			skipped = append(skipped, skippedFile{
				Name:        cleanFilename(part.FileName()),
				Reason:      duplicateReason(cleanFilename(part.FileName()), dup.Existing),
				DuplicateOf: dup.Existing.ID,
			})
			continue
		}
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
		clips = append(clips, c)
	}

	switch {
	case len(clips) > 0:
		s.writeJSON(w, http.StatusCreated, map[string]any{"clips": clips, "skipped": skipped})
	case len(skipped) == 1:
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": skipped[0].Reason, "skipped": skipped})
	case len(skipped) > 1:
		s.writeJSON(w, http.StatusConflict, map[string]any{
			"error":   fmt.Sprintf("Semua file (%d) sama persis dengan klip yang sudah ada di proyek ini.", len(skipped)),
			"skipped": skipped,
		})
	default:
		s.writeError(w, http.StatusBadRequest, "Tidak ada file di field files.")
	}
}

func duplicateReason(name string, existing store.Clip) string {
	return fmt.Sprintf("File %q sama persis dengan klip %s (%s). Kalau memang ingin mengupload ulang, hapus %s dulu.",
		name, existing.Label, existing.OriginalName, existing.Label)
}

// checkDiskForUpload menolak upload yang akan membuat sisa disk di bawah
// MinFreeBytes. Mengembalikan pesan error, atau "" bila cukup.
func (s *server) checkDiskForUpload(contentLength int64) string {
	if s.MinFreeBytes == 0 {
		return ""
	}
	free, err := disk.Free(s.Layout.Root)
	if err != nil {
		s.Log.Warn("gagal membaca sisa ruang disk", "err", err)
		return "" // jangan memblokir upload hanya karena pengecekan gagal
	}
	need := s.MinFreeBytes + uint64(max(0, contentLength))
	if free >= need {
		return ""
	}
	return fmt.Sprintf("Ruang disk server tidak cukup: sisa %d MB, upload ini %s MB, dan minimal %d MB harus tetap kosong. "+
		"Hapus proyek atau hasil render yang tidak dipakai.",
		free/disk.MB, mbText(uint64(max(0, contentLength))), s.MinFreeBytes/disk.MB)
}

// mbText menulis ukuran dalam MB. Di bawah 10 MB memakai satu angka di
// belakang koma, supaya upload kecil tidak tertulis "0 MB".
func mbText(b uint64) string {
	if b >= 10*disk.MB {
		return strconv.FormatUint(b/disk.MB, 10)
	}
	return strings.Replace(strconv.FormatFloat(float64(b)/float64(disk.MB), 'f', 1, 64), ".", ",", 1)
}

// saveUpload menyimpan satu file dan memasukkan klipnya ke antrian proses.
// Bila gagal (termasuk bila isinya sama persis dengan klip lain, lihat
// store.DuplicateError), klip dan file setengah jadi dihapus.
func (s *server) saveUpload(r *http.Request, projectID int64, seg store.Segment, part *multipart.Part) (store.Clip, error) {
	ctx := r.Context()
	name := cleanFilename(part.FileName())
	if r.ContentLength < 0 && s.MinFreeBytes > 0 {
		if msg := s.checkDiskForUpload(0); msg != "" {
			return store.Clip{}, errInsufficientDisk{msg}
		}
	}

	c, err := s.Store.CreateClip(ctx, projectID, seg, name)
	if err != nil {
		if _, perr := s.Store.GetProject(context.WithoutCancel(ctx), projectID); errors.Is(perr, store.ErrNotFound) {
			return store.Clip{}, store.ErrNotFound
		}
		return store.Clip{}, err
	}
	clipID := c.ID // c ditimpa hasil MarkClipUploaded, jadi simpan ID-nya di sini
	path := s.Layout.Upload(projectID, clipID, name)

	fail := func(err error) (store.Clip, error) {
		s.removeFiles(path)
		// ctx request sudah batal bila klien memutus upload di tengah jalan;
		// pembersihan tetap harus jalan supaya klip tidak tertahan di status
		// uploading (dan memblokir render) sampai server restart.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if derr := s.Store.DeleteClip(cctx, clipID); derr != nil && !errors.Is(derr, store.ErrNotFound) {
			s.Log.Error("gagal menghapus klip yang gagal diupload", "klip", clipID, "err", derr)
		}
		return store.Clip{}, err
	}

	f, err := os.Create(path)
	if err != nil {
		return fail(fmt.Errorf("membuat file upload: %w", err))
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, hash), part)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(err)
	}
	if size == 0 {
		return fail(errEmptyFile{name})
	}
	if r.ContentLength < 0 && s.MinFreeBytes > 0 {
		if msg := s.checkDiskForUpload(0); msg != "" {
			return fail(errInsufficientDisk{msg})
		}
	}

	c, err = s.Store.MarkClipUploaded(ctx, clipID, size, hex.EncodeToString(hash.Sum(nil)))
	if err != nil {
		if _, perr := s.Store.GetProject(context.WithoutCancel(ctx), projectID); errors.Is(perr, store.ErrNotFound) {
			return fail(store.ErrNotFound)
		}
		return fail(err)
	}
	return c, nil
}

type errEmptyFile struct{ name string }

func (e errEmptyFile) Error() string { return fmt.Sprintf("File %q kosong.", e.name) }

type errInsufficientDisk struct{ msg string }

func (e errInsufficientDisk) Error() string { return e.msg }

func (s *server) writeUploadError(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	var empty errEmptyFile
	var noDisk errInsufficientDisk
	switch {
	case errors.As(err, &tooBig):
		s.writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("Upload terlalu besar. Maksimal %d MB per upload.", tooBig.Limit>>20))
	case errors.As(err, &empty):
		s.writeError(w, http.StatusBadRequest, empty.Error())
	case errors.As(err, &noDisk):
		s.writeError(w, http.StatusInsufficientStorage, noDisk.msg)
	case errors.Is(err, store.ErrNotFound):
		s.writeError(w, http.StatusNotFound, "Proyek tidak ditemukan.")
	case errors.Is(err, io.ErrUnexpectedEOF):
		s.writeError(w, http.StatusBadRequest, "Upload terputus sebelum selesai.")
	default:
		s.Log.Error("upload gagal", "err", err)
		s.writeError(w, http.StatusInternalServerError, "Upload gagal disimpan.")
	}
}

// cleanFilename mengambil nama file saja (tanpa folder) dan membatasi panjangnya.
func cleanFilename(name string) string {
	name = filepath.Base(filepath.ToSlash(name))
	if name == "." || name == "/" || name == "" {
		name = "video"
	}
	if utf8.RuneCountInString(name) > maxFilenameLen {
		name = string([]rune(name)[:maxFilenameLen])
	}
	return name
}

// handleDeleteClip menghapus klip beserta semua output yang memakainya.
func (s *server) handleDeleteClip(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	c, err := s.Store.GetClip(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "Klip tidak ditemukan.")
		return
	}
	outputs, err := s.Store.OutputsUsingClip(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	if err := s.Store.DeleteClip(ctx, id); err != nil {
		s.writeStoreError(w, err, "Klip tidak ditemukan.")
		return
	}

	files := []string{s.Layout.Upload(c.ProjectID, c.ID, c.OriginalName), s.Layout.Clip(c.ProjectID, c.ID)}
	files = append(files, s.Layout.ClipDerived(c.ProjectID, c.ID)...)
	for _, o := range outputs {
		files = append(files, s.Layout.Output(o.ProjectID, o.ID))
	}
	s.removeFiles(files...)
	// Klip yang tadinya ditandai duplikat dari klip ini kini bisa jadi aslinya.
	s.recheckDuplicates(ctx, c.ProjectID)
	// Pasangan yang memakai klip ini mungkin masih antre untuk dinilai AI;
	// Wake memaksa worker memindai ulang supaya job basi dibuang.
	s.Worker.Wake()
	w.WriteHeader(http.StatusNoContent)
}

// handleClipCard mengirim kartu visual klip (JPEG 2x2 berisi empat frame).
// Path file hanya berasal dari Layout.ClipCard dengan id dari database,
// tidak pernah dari nama file kiriman pengguna.
func (s *server) handleClipCard(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	c, err := s.Store.GetClip(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "Klip tidak ditemukan.")
		return
	}
	const notReady = "Kartu visual klip ini belum tersedia."
	if !c.HasCard {
		s.writeError(w, http.StatusNotFound, notReady)
		return
	}
	f, err := os.Open(s.Layout.ClipCard(c.ProjectID, c.ID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.writeError(w, http.StatusNotFound, notReady)
			return
		}
		s.Log.Error("gagal membuka kartu visual", "klip", id, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal membuka kartu visual.")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "Gagal membaca kartu visual.")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// handleNotDuplicate menandai klip "bukan duplikat": pengguna sudah
// memeriksa dan klip ini memang berbeda dari klip yang dianggap mirip.
func (s *server) handleNotDuplicate(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	c, err := s.Store.IgnoreDuplicate(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "Klip tidak ditemukan.")
		return
	}
	s.Worker.Wake()
	s.writeJSON(w, http.StatusOK, c)
}
