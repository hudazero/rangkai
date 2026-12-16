package api

import (
	"archive/zip"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"

	"rangkai/internal/combo"
	"rangkai/internal/store"
)

// handleOutputFile mengirim video hasil render. Mendukung Range, jadi bisa
// diputar dan di-seek langsung di tag <video>.
func (s *server) handleOutputFile(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	o, err := s.Store.GetOutput(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "Output tidak ditemukan.")
		return
	}
	if o.Status != store.OutputDone {
		s.writeError(w, http.StatusConflict, "Video ini belum selesai dirender.")
		return
	}
	project, err := s.Store.GetProject(ctx, o.ProjectID)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}

	f, err := os.Open(s.Layout.Output(o.ProjectID, o.ID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.writeError(w, http.StatusNotFound, "File video tidak ditemukan. Coba render ulang.")
			return
		}
		s.Log.Error("gagal membuka output", "output", id, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal membuka file video.")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "Gagal membaca file video.")
		return
	}

	disposition := "inline"
	if r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	filename := combo.Filename(project.Name, o.Label)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": filename}))
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, filename, info.ModTime(), f)
}

func (s *server) handleDeleteOutput(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	o, err := s.Store.GetOutput(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "Output tidak ditemukan.")
		return
	}
	if err := s.Store.DeleteOutput(ctx, id); err != nil {
		s.writeStoreError(w, err, "Output tidak ditemukan.")
		return
	}
	s.removeFiles(s.Layout.Output(o.ProjectID, o.ID))
	w.WriteHeader(http.StatusNoContent)
}

// handleDownloadZip mengirim semua video yang sudah selesai dalam satu ZIP.
// ZIP ditulis langsung ke response (tanpa file sementara) dan tanpa kompresi,
// karena video MP4 memang sudah terkompresi. Dengan ?pick=keep hanya video
// yang ditandai Disimpan yang ikut, dengan nama <slug>-pilihan.zip.
func (s *server) handleDownloadZip(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	pick := r.URL.Query().Get("pick")
	if pick != "" && pick != store.PickKeep {
		s.writeError(w, http.StatusBadRequest, "Parameter pick hanya boleh berisi keep.")
		return
	}
	keepOnly := pick == store.PickKeep
	ctx := r.Context()
	project, err := s.Store.GetProject(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	outputs, err := s.Store.ListOutputs(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	var done []store.Output
	for _, o := range outputs {
		if o.Status == store.OutputDone && (!keepOnly || o.Pick == store.PickKeep) {
			done = append(done, o)
		}
	}
	if len(done) == 0 {
		if keepOnly {
			s.writeError(w, http.StatusConflict, "Belum ada video Disimpan yang selesai dirender.")
			return
		}
		s.writeError(w, http.StatusConflict, "Belum ada video yang selesai dirender.")
		return
	}

	zipName := combo.Slug(project.Name) + ".zip"
	if keepOnly {
		zipName = combo.Slug(project.Name) + "-pilihan.zip"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": zipName}))

	zw := zip.NewWriter(w)
	for _, o := range done {
		if err := s.addToZip(zw, project, o); err != nil {
			// Header sudah terkirim, jadi tidak bisa lagi mengirim status error.
			// Menghentikan di sini membuat ZIP tidak lengkap dan browser
			// menandai unduhan gagal.
			if ctx.Err() == nil {
				s.Log.Error("gagal menulis ZIP", "proyek", id, "output", o.ID, "err", err)
			}
			return
		}
	}
	if err := zw.Close(); err != nil && ctx.Err() == nil {
		s.Log.Error("gagal menutup ZIP", "proyek", id, "err", err)
	}
}

func (s *server) addToZip(zw *zip.Writer, project store.Project, o store.Output) error {
	f, err := os.Open(s.Layout.Output(o.ProjectID, o.ID))
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}

	hdr := &zip.FileHeader{
		Name:     combo.Filename(project.Name, o.Label),
		Method:   zip.Store,
		Modified: info.ModTime(),
	}
	hdr.SetMode(0o644)
	dst, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, f)
	return err
}
