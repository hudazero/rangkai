// Package api berisi HTTP handler aplikasi. Kontraknya ada di docs/api.md.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"rangkai/internal/agent"
	"rangkai/internal/disk"
	"rangkai/internal/media"
	"rangkai/internal/score"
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
	VisionState(id, revision int64) (pending, failed bool)
	VisionOff() bool
	RetryVision(ids ...int64)
}

// DuplicateChecker menghitung ulang tanda klip duplikat satu proyek.
type DuplicateChecker interface {
	Recheck(ctx context.Context, projectID int64) error
	Looks(ctx context.Context, projectID int64, clips []store.Clip) [][2]int64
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
	// RankVersion adalah versi urutan lanjutan AI (prompt urutan|model).
	// Kosong berarti slot tidak diurutkan; hanya terisi bila ScoreVersion
	// juga terisi.
	RankVersion string
	DraftRanker score.DraftRanker
	// Static berisi file UI web. Boleh nil (hanya API).
	Static fs.FS
	// AllowedHosts adalah nama host tambahan (header Host, huruf kecil,
	// tanpa port) yang boleh mengakses server. localhost, *.localhost, dan
	// alamat IP selalu diizinkan. Entri berawalan "." juga mencocokkan
	// semua subdomainnya; "*" mematikan pemeriksaan. Lihat checkHost.
	AllowedHosts []string
	// Agent menjalankan asisten AI. nil = asisten mati (AI tidak
	// dikonfigurasi); rute asisten menjawab 503, state tetap terbaca.
	Agent *agent.Runner
	// Render dipakai bersama oleh tombol Render dan asisten. nil =
	// NewHandler membuatnya sendiri dari Deps.
	Render *RenderService
}

type server struct {
	Deps
	render          *RenderService
	draftRanking    sync.Map
	matrixComposing sync.Map

	// Penghitung koneksi SSE asisten (lihat handleAgentStream).
	sseMu        sync.Mutex
	sseByProject map[int64]int
	sseTotal     int
}

// NewHandler menyusun semua route aplikasi.
func NewHandler(d Deps) http.Handler {
	return newServer(d).handler()
}

func newServer(d Deps) *server {
	rs := d.Render
	if rs == nil {
		rs = &RenderService{
			Store:        d.Store,
			Layout:       d.Layout,
			Worker:       d.Worker,
			STTEnabled:   d.STTEnabled,
			ScoreVersion: d.ScoreVersion,
			RankVersion:  d.RankVersion,
			Log:          d.Log,
		}
	}
	return &server{
		Deps:         d,
		render:       rs,
		sseByProject: map[int64]int{},
	}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)

	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("POST /api/projects", s.handleCreateProject)
	mux.HandleFunc("GET /api/projects/{id}", s.handleGetProject)
	mux.HandleFunc("PUT /api/projects/{id}/branding", s.handleUpdateProjectBranding)
	mux.HandleFunc("POST /api/projects/{id}/watermark/logo", s.handleUploadWatermarkLogo)
	mux.HandleFunc("GET /api/projects/{id}/watermark/logo", s.handleGetWatermarkLogo)
	mux.HandleFunc("DELETE /api/projects/{id}/watermark/logo", s.handleDeleteWatermarkLogo)
	mux.HandleFunc("DELETE /api/projects/{id}", s.handleDeleteProject)
	mux.HandleFunc("POST /api/projects/{id}/clips", s.handleUploadClips)
	mux.HandleFunc("GET /api/projects/{id}/clips/{clip}/media", s.handleDraftMedia)
	mux.HandleFunc("POST /api/projects/{id}/drafts", s.handleSaveDraft)
	mux.HandleFunc("POST /api/projects/{id}/drafts/analyze", s.handleAnalyzeDrafts)
	mux.HandleFunc("POST /api/projects/{id}/drafts/compose", s.handleComposeMatrix)
	mux.HandleFunc("POST /api/projects/{id}/drafts/render-batch", s.handleRenderDraftBatch)
	mux.HandleFunc("POST /api/projects/{id}/drafts/cuts", s.handleDraftCuts)
	mux.HandleFunc("POST /api/projects/{id}/drafts/rank", s.handleRankDrafts)
	mux.HandleFunc("GET /api/projects/{id}/drafts/rank", s.handleLastDraftRank)
	mux.HandleFunc("DELETE /api/projects/{id}/drafts/rank", s.handleCancelDraftRank)
	mux.HandleFunc("GET /api/projects/{id}/drafts/{draft}", s.handleGetDraft)
	mux.HandleFunc("PUT /api/projects/{id}/drafts/{draft}", s.handleSaveDraft)
	mux.HandleFunc("DELETE /api/projects/{id}/drafts/{draft}", s.handleDeleteDraft)
	mux.HandleFunc("POST /api/projects/{id}/drafts/{draft}/render", s.handleRenderDraft)
	mux.HandleFunc("POST /api/projects/{id}/arrange", s.handleArrange)
	mux.HandleFunc("POST /api/projects/{id}/render", s.handleRender)
	mux.HandleFunc("POST /api/projects/{id}/picks", s.handleSetPicks)
	mux.HandleFunc("GET /api/projects/{id}/download.zip", s.handleDownloadZip)

	mux.HandleFunc("DELETE /api/clips/{id}", s.handleDeleteClip)
	mux.HandleFunc("GET /api/clips/{id}/card", s.handleClipCard)
	mux.HandleFunc("POST /api/clips/{id}/not-duplicate", s.handleNotDuplicate)
	mux.HandleFunc("PUT /api/clips/{id}/transcript", s.handleEditTranscript)
	mux.HandleFunc("POST /api/clips/{id}/transcript/retry", s.handleRetryTranscript)
	mux.HandleFunc("GET /api/outputs/{id}/file", s.handleOutputFile)
	mux.HandleFunc("DELETE /api/outputs/{id}", s.handleDeleteOutput)

	mux.HandleFunc("GET /api/briefs", s.handleListBriefs)
	mux.HandleFunc("POST /api/briefs", s.handleCreateBrief)
	mux.HandleFunc("POST /api/briefs/generate", s.handleGenerateBrief)
	mux.HandleFunc("GET /api/briefs/{id}", s.handleGetBrief)
	mux.HandleFunc("PUT /api/briefs/{id}", s.handleUpdateBrief)
	mux.HandleFunc("DELETE /api/briefs/{id}", s.handleDeleteBrief)
	mux.HandleFunc("PUT /api/projects/{id}/brief", s.handleSetProjectBrief)

	// Asisten AI (agent.go). POST ikut terlindungi CrossOriginProtection dan
	// semuanya (termasuk stream SSE) melewati checkHost.
	mux.HandleFunc("GET /api/projects/{id}/agent/state", s.handleAgentState)
	mux.HandleFunc("GET /api/projects/{id}/agent/stream", s.handleAgentStream)
	mux.HandleFunc("POST /api/projects/{id}/agent/messages", s.handleAgentMessage)
	mux.HandleFunc("POST /api/projects/{id}/agent/conversations", s.handleAgentConversation)
	mux.HandleFunc("POST /api/projects/{pid}/agent/runs/{id}/cancel", s.handleAgentCancel)
	mux.HandleFunc("POST /api/projects/{pid}/agent/effects/{id}/answer", s.handleAgentAnswer)

	if s.Static != nil {
		mux.Handle("GET /", http.FileServerFS(s.Static))
	}
	// Proteksi CSRF: POST/PUT/DELETE dari situs lain (Sec-Fetch-Site
	// cross-site/same-site, atau Origin yang berbeda dari Host) ditolak.
	// GET/HEAD dan request tanpa header tersebut (curl, skrip) tetap lolos.
	// logRequests dipasang di luar supaya penolakan tetap tercatat.
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(s.handleCrossOriginDenied))
	return s.logRequests(s.checkHost(cop.Handler(mux)))
}

// checkHost menolak request yang header Host-nya bukan host yang diizinkan,
// untuk mencegah DNS rebinding: domain penyerang yang diarahkan ke
// 127.0.0.1 membuat halamannya se-origin dengan server ini, sehingga
// CrossOriginProtection meloloskannya dan semua response bisa dibaca.
// Browser selalu mengirim nama domain penyerang sebagai Host, jadi cukup
// mengizinkan nama yang dikenal. Alamat IP selalu diizinkan karena tidak
// bisa dipakai untuk rebinding (origin halaman sama dengan IP itu sendiri).
func (s *server) checkHost(next http.Handler) http.Handler {
	allowAll := slices.Contains(s.AllowedHosts, "*")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowAll || hostAllowed(r.Host, s.AllowedHosts) {
			next.ServeHTTP(w, r)
			return
		}
		s.Log.Warn("host tidak diizinkan", "host", r.Host, "method", r.Method, "path", r.URL.Path)
		s.writeError(w, http.StatusForbidden,
			"Host tidak diizinkan. Tambahkan nama host ini ke RANGKAI_ALLOWED_HOSTS bila memang alamat server.")
	})
}

// hostAllowed melaporkan apakah nilai header Host (boleh berisi port)
// diizinkan: alamat IP, localhost atau *.localhost, atau cocok dengan
// allowed (entri berawalan "." mencocokkan domain itu dan subdomainnya).
func hostAllowed(hostport string, allowed []string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	for _, a := range allowed {
		if a == host {
			return true
		}
		if strings.HasPrefix(a, ".") && (host == a[1:] || strings.HasSuffix(host, a)) {
			return true
		}
	}
	return false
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
		// assistant_enabled: panel asisten AI bisa dipakai (RANGKAI_AI_API_KEY
		// dan RANGKAI_LLM_MODEL terisi).
		"assistant_enabled": s.Agent != nil,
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
	return s.pathParamID(w, r, "id")
}

func (s *server) pathParamID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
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
