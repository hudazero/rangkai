package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"rangkai/internal/agent"
	"rangkai/internal/store"
)

// Rute asisten AI. Kontraknya ada di docs/api.md bagian "Asisten AI".

const (
	// Batas koneksi stream SSE asisten: per proyek (beberapa tab) dan
	// total di server.
	sseMaxPerProject = 4
	sseMaxTotal      = 32
	// sseMaxAge adalah umur maksimal satu koneksi stream. Klien menyambung
	// ulang dengan Last-Event-ID; ini menyegarkan koneksi di balik proxy.
	sseMaxAge = 30 * time.Minute
	// sseBatch adalah jumlah event per pembacaan; batch penuh dibaca ulang
	// tanpa menunggu.
	sseBatch = 200
	// sseWriteWait adalah batas waktu menulis satu batch ke klien.
	sseWriteWait = 10 * time.Second
	// maxPollEvents adalah jumlah event maksimal di state?after=.
	maxPollEvents = 500
)

// ssePingEvery adalah jarak event ping di stream. Variabel supaya tes bisa
// memperkecilnya.
var ssePingEvery = 15 * time.Second

const (
	msgAgentOff  = "Asisten AI tidak aktif di server ini."
	msgAgentFail = "Gagal memproses permintaan asisten."
)

// writeErrorCode seperti writeError, ditambah kode mesin yang dipakai UI
// (mis. "usulan_menunggu" untuk menampilkan dialog).
func (s *server) writeErrorCode(w http.ResponseWriter, status int, kode, msg string) {
	s.writeJSON(w, status, map[string]string{"error": msg, "kode": kode})
}

// pathInt membaca parameter path bernama name sebagai id positif.
func (s *server) pathInt(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id < 1 {
		s.writeError(w, http.StatusBadRequest, "ID tidak valid.")
		return 0, false
	}
	return id, true
}

// agentProject membaca {name} lalu memastikan proyeknya ada.
func (s *server) agentProject(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, ok := s.pathInt(w, r, name)
	if !ok {
		return 0, false
	}
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return 0, false
	}
	return id, true
}

// agentOn menjawab 503 bila asisten mati.
func (s *server) agentOn(w http.ResponseWriter) bool {
	if s.Agent == nil {
		s.writeError(w, http.StatusServiceUnavailable, msgAgentOff)
		return false
	}
	return true
}

// agentErrMsgs adalah pesan yang bergantung pada rute untuk galat umum
// Runner.
type agentErrMsgs struct {
	notFound   string // ErrNotFound
	notPending string // ErrNotPending
	busy       string // ErrBusy
}

// writeAgentError memetakan galat Runner ke response HTTP. Detail galat yang
// tidak dikenal hanya dicatat di log.
func (s *server) writeAgentError(w http.ResponseWriter, err error, m agentErrMsgs) {
	var te *agent.TextError
	switch {
	case errors.As(err, &te):
		s.writeError(w, http.StatusBadRequest, te.Msg)
	case errors.Is(err, agent.ErrDisabled):
		s.writeError(w, http.StatusServiceUnavailable, msgAgentOff)
	case errors.Is(err, agent.ErrTooMany):
		s.writeError(w, http.StatusTooManyRequests, "Asisten sedang bekerja di proyek lain. Coba lagi sebentar lagi.")
	case errors.Is(err, agent.ErrPending):
		s.writeErrorCode(w, http.StatusConflict, "usulan_menunggu", "Ada usulan menunggu jawaban.")
	case errors.Is(err, agent.ErrBusy), errors.Is(err, store.ErrRunActive):
		msg := m.busy
		if msg == "" {
			msg = "Asisten masih bekerja di proyek ini. Tunggu sampai selesai atau tekan Hentikan."
		}
		s.writeError(w, http.StatusConflict, msg)
	case errors.Is(err, store.ErrEffectAnswered):
		s.writeError(w, http.StatusConflict, "Usulan ini sudah dijawab.")
	case errors.Is(err, agent.ErrNotPending) && m.notPending != "":
		s.writeError(w, http.StatusConflict, m.notPending)
	case errors.Is(err, agent.ErrNotFound), errors.Is(err, store.ErrNotFound):
		msg := m.notFound
		if msg == "" {
			msg = "Proyek tidak ditemukan."
		}
		s.writeError(w, http.StatusNotFound, msg)
	default:
		s.Log.Error("permintaan asisten gagal", "err", err)
		s.writeError(w, http.StatusInternalServerError, msgAgentFail)
	}
}

// handleAgentState mengembalikan State panel asisten, atau (dengan
// ?after=S) event sesudah seq S sebagai cadangan polling. Tetap bisa dipakai
// saat asisten mati supaya riwayat terbaca.
func (s *server) handleAgentState(w http.ResponseWriter, r *http.Request) {
	id, ok := s.agentProject(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	if q.Has("after") {
		after, err := strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil || after < 0 {
			s.writeError(w, http.StatusBadRequest, "Parameter after harus bilangan bulat 0 atau lebih.")
			return
		}
		first, last, err := s.Store.EventBounds(ctx, id)
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		if after < first-1 {
			// Event sesudah after sudah dipangkas: klien memuat ulang state.
			s.writeJSON(w, http.StatusOK, map[string]any{"events": []store.AgentEvent{}, "last_seq": last, "reset": true})
			return
		}
		events, err := s.Store.EventsAfter(ctx, id, after, maxPollEvents)
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		if events == nil {
			events = []store.AgentEvent{}
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"events": events, "last_seq": last, "reset": false})
		return
	}
	runs := 20
	if v := q.Get("giliran"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 50 {
			s.writeError(w, http.StatusBadRequest, "Parameter giliran harus angka 1 sampai 50.")
			return
		}
		runs = n
	}
	var st agent.State
	var err error
	if s.Agent != nil {
		st, err = s.Agent.State(ctx, id, runs)
	} else {
		st, err = agent.LoadState(ctx, s.Store, id, runs, false)
	}
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, st)
}

type agentMessageRequest struct {
	Teks           string `json:"teks"`
	ReplacePending bool   `json:"replace_pending"`
}

// handleAgentMessage memulai giliran asisten dengan pesan pengguna.
func (s *server) handleAgentMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := s.agentProject(w, r, "id")
	if !ok || !s.agentOn(w) {
		return
	}
	var req agentMessageRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	start, err := s.Agent.Send(r.Context(), id, req.Teks, req.ReplacePending)
	if err != nil {
		s.writeAgentError(w, err, agentErrMsgs{})
		return
	}
	// last_seq dibaca sesudah Send, jadi sudah mencakup event pesan dan run
	// giliran ini; klien yang belum membuka stream bisa mulai dari sini.
	_, last, err := s.Store.EventBounds(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	s.writeJSON(w, http.StatusAccepted, map[string]any{
		"run":        start.Run,
		"message_id": start.Message.ID,
		"last_seq":   last,
	})
}

// handleAgentConversation mengarsipkan percakapan aktif dan memulai yang
// baru. Body harus kosong (atau {}).
func (s *server) handleAgentConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := s.agentProject(w, r, "id")
	if !ok || !s.agentOn(w) {
		return
	}
	var req struct{}
	if !s.decodeOptionalJSON(w, r, &req) {
		return
	}
	conv, err := s.Agent.NewConversation(r.Context(), id)
	if err != nil {
		s.writeAgentError(w, err, agentErrMsgs{busy: "Hentikan asisten dulu sebelum memulai percakapan baru."})
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]int64{"conversation_id": conv.ID})
}

// handleAgentCancel menghentikan giliran ("Hentikan"). Giliran yang masih
// berjalan ditunggu berhenti paling lama 5 detik supaya response membawa
// status akhirnya (dibatalkan); bila waktu tunggu habis response masih
// berjalan dan status akhir datang lewat stream. Giliran yang keburu
// selesai sendiri → 409.
func (s *server) handleAgentCancel(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.agentProject(w, r, "pid")
	if !ok {
		return
	}
	runID, ok := s.pathInt(w, r, "id")
	if !ok || !s.agentOn(w) {
		return
	}
	var req struct{}
	if !s.decodeOptionalJSON(w, r, &req) {
		return
	}
	run, err := s.Agent.Cancel(r.Context(), pid, runID)
	if err != nil {
		s.writeAgentError(w, err, agentErrMsgs{
			notFound:   "Giliran asisten tidak ditemukan.",
			notPending: "Asisten sudah selesai.",
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

type agentAnswerRequest struct {
	Keputusan string `json:"keputusan"`
}

// handleAgentAnswer menjalankan atau membatalkan satu usulan asisten.
func (s *server) handleAgentAnswer(w http.ResponseWriter, r *http.Request) {
	pid, ok := s.agentProject(w, r, "pid")
	if !ok {
		return
	}
	effID, ok := s.pathInt(w, r, "id")
	if !ok || !s.agentOn(w) {
		return
	}
	var req agentAnswerRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if req.Keputusan != "jalankan" && req.Keputusan != "batal" {
		s.writeError(w, http.StatusBadRequest, "Keputusan harus jalankan atau batal.")
		return
	}
	eff, err := s.Agent.Answer(r.Context(), pid, effID, req.Keputusan == "jalankan")
	if err != nil {
		s.writeAgentError(w, err, agentErrMsgs{
			notFound:   "Usulan tidak ditemukan.",
			notPending: "Usulan ini sudah tidak berlaku.",
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"effect": agent.ViewEffect(eff)})
}

// acquireStream memesan satu slot stream SSE untuk proyek. release wajib
// dipanggil saat stream selesai.
func (s *server) acquireStream(projectID int64) (release func(), ok bool) {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	if s.sseTotal >= sseMaxTotal || s.sseByProject[projectID] >= sseMaxPerProject {
		return nil, false
	}
	s.sseTotal++
	s.sseByProject[projectID]++
	return func() {
		s.sseMu.Lock()
		defer s.sseMu.Unlock()
		s.sseTotal--
		if s.sseByProject[projectID]--; s.sseByProject[projectID] <= 0 {
			delete(s.sseByProject, projectID)
		}
	}, true
}

// handleAgentStream mengirim event asisten proyek sebagai Server-Sent
// Events. Titik mulai: header Last-Event-ID, lalu ?after=, lalu event
// terakhir saat ini. Event yang sudah dipangkas → event reset (klien memuat
// ulang state). Ping dikirim sebagai event (bukan komentar) supaya watchdog
// klien bisa melihatnya.
func (s *server) handleAgentStream(w http.ResponseWriter, r *http.Request) {
	id, ok := s.agentProject(w, r, "id")
	if !ok || !s.agentOn(w) {
		return
	}
	ctx := r.Context()
	after := int64(-1)
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, http.StatusBadRequest, "Last-Event-ID tidak valid.")
			return
		}
		after = n
	} else if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, http.StatusBadRequest, "Parameter after harus bilangan bulat 0 atau lebih.")
			return
		}
		after = n
	}

	release, ok := s.acquireStream(id)
	if !ok {
		s.writeError(w, http.StatusTooManyRequests, "Terlalu banyak tab membuka asisten. Tutup salah satu tab.")
		return
	}
	defer release()

	first, last, err := s.Store.EventBounds(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	if after < 0 {
		after = last
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	// Batas waktu tulis dipasang per batch; dikosongkan lagi saat selesai
	// supaya koneksi keep-alive tidak mewarisinya.
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	beginWrite := func() bool {
		err := rc.SetWriteDeadline(time.Now().Add(sseWriteWait))
		return err == nil || errors.Is(err, http.ErrNotSupported)
	}

	if after < first-1 {
		if beginWrite() {
			if _, err := fmt.Fprint(w, "event: reset\ndata: {}\n\n"); err == nil {
				_ = rc.Flush()
			}
		}
		return
	}
	// Header langsung dikirim supaya EventSource terbuka walau belum ada
	// event baru.
	if !beginWrite() || rc.Flush() != nil {
		return
	}

	hub := s.Agent.Hub()
	ch, cancel := hub.Subscribe(id)
	defer cancel()
	ping := time.NewTicker(ssePingEvery)
	defer ping.Stop()
	maxAge := time.NewTimer(sseMaxAge)
	defer maxAge.Stop()

	for {
		for {
			events, err := s.Store.EventsAfter(ctx, id, after, sseBatch)
			if err != nil {
				if ctx.Err() == nil {
					s.Log.Warn("gagal membaca event asisten", "project_id", id, "err", err)
				}
				return
			}
			if len(events) == 0 {
				break
			}
			if !beginWrite() {
				return
			}
			for _, ev := range events {
				data, err := json.Marshal(ev)
				if err != nil {
					s.Log.Warn("event asisten tidak bisa dikirim", "seq", ev.Seq, "err", err)
					after = ev.Seq
					continue
				}
				if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, data); err != nil {
					return
				}
				after = ev.Seq
			}
			if rc.Flush() != nil {
				return
			}
			if len(events) < sseBatch {
				break
			}
		}
		select {
		case <-ch:
		case <-ping.C:
			if !beginWrite() {
				return
			}
			if _, err := fmt.Fprint(w, "event: ping\ndata: {}\n\n"); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		case <-ctx.Done():
			return
		case <-hub.Closed():
			return
		case <-maxAge.C:
			return
		}
	}
}
