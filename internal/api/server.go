// Package api berisi HTTP handler aplikasi. Kontraknya ada di docs/api.md.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"rangkai/internal/disk"
	"rangkai/internal/media"
	"rangkai/internal/storage"
	"rangkai/internal/store"
)

// Queue adalah antrian pekerjaan latar belakang (worker).
type Queue interface {
	// Wake dipanggil setiap kali ada pekerjaan baru di antrian.
	Wake()
	// Paused mengembalikan alasan antrian dijeda, atau "" bila berjalan.
	Paused() string
	// ScorePaused mengembalikan alasan penilaian AI dijeda, atau "" bila
	// berjalan atau penilaian AI mati.
	ScorePaused() string
}

// DuplicateChecker menghitung ulang tanda klip duplikat satu proyek.
type DuplicateChecker interface {
	Recheck(ctx context.Context, projectID int64) error
}

// Deps adalah dependensi yang dibutuhkan handler.
type Deps struct {
	Store          *store.Store
	Tools          media.Tools
	Layout         storage.Layout
	Worker         Queue
	Dedup          DuplicateChecker // boleh nil
	Log            *slog.Logger
	MaxUploadBytes int64
	// MinFreeBytes adalah ruang disk yang harus tetap kosong; upload yang
	// akan melewatinya ditolak. 0 mematikan pengecekan.
	MinFreeBytes uint64
	// STTEnabled: transkrip dan subtitle otomatis tersedia.
	STTEnabled bool
	// LLMEnabled: model chat tersedia.
	LLMEnabled bool
	// ScoreVersion adalah versi penilaian AI (prompt|model). Kosong berarti
	// penilaian AI mati (LLM atau STT tidak dikonfigurasi).
	ScoreVersion string
	// Static berisi file UI web. Boleh nil (hanya API).
	Static fs.FS
}

type server struct {
	Deps
}

// NewHandler menyusun semua route aplikasi.
func NewHandler(d Deps) http.Handler {
	s := &server{Deps: d}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)

	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("POST /api/projects", s.handleCreateProject)
	mux.HandleFunc("GET /api/projects/{id}", s.handleGetProject)
	mux.HandleFunc("DELETE /api/projects/{id}", s.handleDeleteProject)
	mux.HandleFunc("POST /api/projects/{id}/clips", s.handleUploadClips)
	mux.HandleFunc("POST /api/projects/{id}/render", s.handleRender)
	mux.HandleFunc("POST /api/projects/{id}/picks", s.handleSetPicks)
	mux.HandleFunc("GET /api/projects/{id}/download.zip", s.handleDownloadZip)

	mux.HandleFunc("DELETE /api/clips/{id}", s.handleDeleteClip)
	mux.HandleFunc("POST /api/clips/{id}/not-duplicate", s.handleNotDuplicate)
	mux.HandleFunc("PUT /api/clips/{id}/transcript", s.handleEditTranscript)
	mux.HandleFunc("POST /api/clips/{id}/transcript/retry", s.handleRetryTranscript)
	mux.HandleFunc("GET /api/outputs/{id}/file", s.handleOutputFile)

	if d.Static != nil {
		mux.Handle("GET /", http.FileServerFS(d.Static))
	}
	// Proteksi CSRF: POST/PUT/DELETE dari situs lain (Sec-Fetch-Site
	// cross-site/same-site, atau Origin yang berbeda dari Host) ditolak.
	// GET/HEAD dan request tanpa header tersebut (curl, skrip) tetap lolos.
	// logRequests dipasang di luar supaya penolakan tetap tercatat.
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(s.handleCrossOriginDenied))
	return s.logRequests(cop.Handler(mux))
}

// handleCrossOriginDenied menjawab request lintas situs yang ditolak dengan
// error JSON seperti handler lain.
func (s *server) handleCrossOriginDenied(w http.ResponseWriter, r *http.Request) {
	s.Log.Warn("permintaan lintas situs ditolak", "method", r.Method, "path", r.URL.Path,
		"origin", r.Header.Get("Origin"), "sec_fetch_site", r.Header.Get("Sec-Fetch-Site"))
	s.writeError(w, http.StatusForbidden, "Permintaan lintas situs ditolak.")
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	res := map[string]any{
		"status":       "ok",
		"ffmpeg":       s.Tools.Version,
		"queue_paused": s.Worker.Paused(),
		// UI memakai min_free_mb dan disk_free_mb untuk menolak upload yang
		// pasti ditolak server sebelum file dikirim.
		"min_free_mb": s.MinFreeBytes / disk.MB,
		"stt_enabled": s.STTEnabled,
		"llm_enabled": s.LLMEnabled,
	}
	if free, err := disk.Free(s.Layout.Root); err == nil {
		res["disk_free_mb"] = free / disk.MB
	}
	s.writeJSON(w, http.StatusOK, res)
}

// ---- helper ----

func (s *server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.Log.Error("gagal menulis response JSON", "err", err)
	}
}

func (s *server) writeError(w http.ResponseWriter, status int, msg string) {
	s.writeJSON(w, status, map[string]string{"error": msg})
}

// writeStoreError memetakan error dari store ke response HTTP.
func (s *server) writeStoreError(w http.ResponseWriter, err error, notFoundMsg string) {
	if errors.Is(err, store.ErrNotFound) && notFoundMsg != "" {
		s.writeError(w, http.StatusNotFound, notFoundMsg)
		return
	}
	s.Log.Error("kesalahan database", "err", err)
	s.writeError(w, http.StatusInternalServerError, "Terjadi kesalahan di server.")
}

// pathID membaca parameter {id} dari URL.
func (s *server) pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.writeError(w, http.StatusBadRequest, "ID tidak valid.")
		return 0, false
	}
	return id, true
}

// decodeJSON membaca body JSON yang kecil dan menolak field yang tidak dikenal.
func (s *server) decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return s.decodeJSONBody(w, r, v, false)
}

// decodeOptionalJSON seperti decodeJSON, tetapi body kosong diterima dan v
// dibiarkan berisi nilai bawaannya.
func (s *server) decodeOptionalJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return s.decodeJSONBody(w, r, v, true)
}

func (s *server) decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); optional && errors.Is(err, io.EOF) {
		return true
	} else if err != nil {
		s.writeError(w, http.StatusBadRequest, "Body JSON tidak valid: "+err.Error())
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "Body JSON hanya boleh berisi satu objek.")
		return false
	}
	return true
}

// recheckDuplicates menghitung ulang tanda duplikat proyek. Kegagalan hanya
// dicatat: tanda duplikat dihitung ulang lagi saat klip berikutnya selesai.
func (s *server) recheckDuplicates(ctx context.Context, projectID int64) {
	if s.Dedup == nil {
		return
	}
	if err := s.Dedup.Recheck(ctx, projectID); err != nil {
		s.Log.Error("gagal memeriksa duplikat", "proyek", projectID, "err", err)
	}
}

// removeFiles menghapus file tanpa menggagalkan request; kegagalan hanya dicatat.
func (s *server) removeFiles(paths ...string) {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.Log.Warn("gagal menghapus file", "path", p, "err", err)
		}
	}
}

// ---- logging ----

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap membuat http.ResponseController tetap bisa mengakses writer asli.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (s *server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// Polling status proyek terlalu sering untuk dicatat.
		if r.Method == http.MethodGet && rec.status < 400 {
			return
		}
		s.Log.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
			"waktu", time.Since(start).Round(time.Millisecond))
	})
}
