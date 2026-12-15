package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"rangkai/internal/agent"
	"rangkai/internal/ai"
	"rangkai/internal/combo"
	"rangkai/internal/score"
	"rangkai/internal/store"
)

// outputJSON menambahkan nama file unduhan, tanda usang, dan penilaian AI
// ke data output.
type outputJSON struct {
	store.Output
	Filename string `json:"filename"`
	// Stale: kombinasi output tidak berlaku lagi (klipnya dihapus atau
	// segmen baru ditambahkan). Hanya output yang disimpan (pick keep) yang
	// bisa usang; yang lain dihapus saat Render.
	Stale bool            `json:"stale"`
	AI    *score.OutputAI `json:"ai"` // null bila AI mati atau output usang
	// RenderRev naik setiap kali output diantrikan ulang (render ulang
	// karena subtitle berubah, gagal, atau klipnya dipotong). UI memakainya
	// untuk lencana "Dirender ulang".
	RenderRev int64 `json:"render_rev"`
}

func withFilenames(project store.Project, outputs []store.Output) []outputJSON {
	res := make([]outputJSON, 0, len(outputs))
	for _, o := range outputs {
		res = append(res, outputJSON{Output: o, Filename: combo.Filename(project.Name, o.Label), RenderRev: o.Rev})
	}
	return res
}

func (s *server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Store.ListProjects(r.Context())
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

type createProjectRequest struct {
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
	// TrimSilence default true bila tidak dikirim.
	TrimSilence *bool `json:"trim_silence"`
}

func (req createProjectRequest) validate() string {
	switch {
	case req.Name == "":
		return "Nama proyek wajib diisi."
	case utf8.RuneCountInString(req.Name) > 100:
		return "Nama proyek maksimal 100 karakter."
	case !validDimension(req.Width) || !validDimension(req.Height):
		return "Lebar dan tinggi harus bilangan genap antara 240 dan 4096."
	case req.FPS < 1 || req.FPS > 120:
		return "FPS harus antara 1 dan 120."
	}
	return ""
}

func validDimension(n int) bool {
	return n >= 240 && n <= 4096 && n%2 == 0
}

func (s *server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req createProjectRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if msg := req.validate(); msg != "" {
		s.writeError(w, http.StatusBadRequest, msg)
		return
	}

	trim := req.TrimSilence == nil || *req.TrimSilence
	p, err := s.Store.CreateProject(r.Context(), store.NewProject{
		Name: req.Name, Width: req.Width, Height: req.Height, FPS: req.FPS, TrimSilence: trim,
	})
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	if err := s.Layout.EnsureProjectDirs(p.ID); err != nil {
		s.Log.Error("gagal membuat folder proyek", "proyek", p.ID, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal membuat folder proyek.")
		return
	}
	s.writeJSON(w, http.StatusCreated, p)
}

func (s *server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	project, err := s.Store.GetProject(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	clips, err := s.Store.ListClips(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	drafts, err := s.Store.ListDrafts(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	outputs, err := s.Store.ListOutputs(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	// Proyek yang belum disusun (tombol "Susun kombinasi") dan belum punya
	// output belum dinilai AI sama sekali: saran tampil dalam urutan
	// combo.Generate tanpa penilaian, dan tidak ada query penilaian.
	arranged := project.ArrangedAt != nil || store.HasComboOutput(outputs)
	var sum *score.Summary
	if arranged {
		if sum, err = s.aiSummary(ctx, id, clips); err != nil {
			s.writeStoreError(w, err, "")
			return
		}
	}
	res := withFilenames(project, outputs)
	withAI(res, sum, liveCombos(clips))
	combos, comboTotal := comboView(clips, outputs, sum)
	queuedCount, queuedNext := store.QueueStatus(outputs)
	var reviews map[int64]score.Review
	if sum != nil {
		reviews = sum.Reviews
	}
	limit := 0
	if s.LLMEnabled && s.DraftRanker != nil {
		limit = ai.MaxRankCandidates
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":          project,
		"clips":            clips,
		"drafts":           drafts,
		"draft_rank_limit": limit,
		"outputs":          res,
		"queue_paused":     s.Worker.Paused(),
		"stt_enabled":      s.STTEnabled,
		"ai_scoring":       s.ScoreVersion != "",
		"ai_ranking":       s.RankVersion != "",
		"ai_paused":        s.Worker.ScorePaused(),
		"ai_pairs":         aiPairs(sum),
		"ai_slots":         aiSlots(sum),
		"ai_combos":        combos,
		"combo_total":      comboTotal,
		"arranged":         arranged,
		"ai_progress":      aiProgress(sum),
		"ai_reviews":       reviews,
		"queued_count":     queuedCount,
		"queued_next":      queuedNext,
	})
}

// handleArrange menandai proyek sudah disusun ("Susun kombinasi"): sejak
// itu worker mulai menilai sambungan dan mengurutkan lanjutan dengan AI.
// Idempoten; waktu susun pertama dipertahankan.
func (s *server) handleArrange(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := s.Store.GetProject(ctx, id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	clips, err := s.Store.ListClips(ctx, id)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	if len(score.Combos(clips, score.Planned)) == 0 {
		s.writeError(w, http.StatusConflict, "Belum ada kombinasi. Isi minimal dua bagian (Hook, Body, CTA) dulu.")
		return
	}
	if err := s.Store.SetArranged(ctx, id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.Worker.Wake()
	s.writeJSON(w, http.StatusOK, map[string]bool{
		"arranged": true,
		"ai":       s.LLMEnabled && s.ScoreVersion != "",
	})
}

func (s *server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if s.Agent != nil {
		// Giliran asisten proyek ini dihentikan dulu (maksimal 5 dtk) supaya
		// tidak ada alat yang menulis ke proyek yang sedang dihapus. Selama
		// penghapusan, pesan dan jawaban usulan baru ditolak.
		release := s.Agent.CancelProject(id, 5*time.Second)
		defer release()
	}
	// Penghapusan tidak ikut batal bila klien menutup tab di tengah jalan:
	// giliran asisten sudah dihentikan, jadi proyek jangan tertinggal
	// setengah jalan.
	if err := s.Store.DeleteProject(context.WithoutCancel(r.Context()), id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	if err := s.Layout.RemoveProject(id); err != nil {
		// Bisa gagal di Windows bila ffmpeg masih memegang file; data di
		// database sudah terhapus, jadi cukup dicatat.
		s.Log.Warn("gagal menghapus folder proyek", "proyek", id, "err", err)
	}
	// Antrian penilaian AI di memori masih berisi pasangan proyek ini; Wake
	// memaksa worker memindai ulang supaya job basi dibuang dan tidak ada
	// panggilan AI untuk klip yang sudah terhapus.
	s.Worker.Wake()
	w.WriteHeader(http.StatusNoContent)
}

// maxComboKeys membatasi jumlah kombinasi dalam satu permintaan render,
// sama dengan maxPickIDs.
const maxComboKeys = 5000

type renderRequest struct {
	// Subtitles membakar transkrip setiap klip ke video. Output yang sudah
	// jadi dengan pilihan berbeda dirender ulang.
	Subtitles bool `json:"subtitles"`
	// ComboKeys memilih kombinasi yang dirender. Absen atau null berarti
	// semua kombinasi; array kosong ditolak (tidak pernah berarti semua).
	ComboKeys *[]string `json:"combo_keys"`
}

// handleRender membuat output untuk kombinasi klip yang siap: semua
// kombinasi, atau hanya yang dipilih lewat combo_keys. Body boleh kosong
// (semua kombinasi, tanpa subtitle). Output kombinasi berlaku yang tidak
// dipilih tidak disentuh. Pemeriksaan dan penulisannya ada di
// RenderService, yang juga dipakai asisten AI.
func (s *server) handleRender(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req renderRequest
	if !s.decodeOptionalJSON(w, r, &req) {
		return
	}
	if req.Subtitles && !s.STTEnabled {
		s.writeError(w, http.StatusBadRequest,
			"Subtitle otomatis butuh transkrip: isi RANGKAI_STT_MODEL di .env, lalu jalankan ulang server.")
		return
	}
	rreq := agent.RenderRequest{Subtitles: req.Subtitles}
	if req.ComboKeys == nil {
		rreq.All = true
	} else {
		// Array kosong tetap ditolak RenderCombos (tidak pernah berarti semua).
		rreq.Keys = *req.ComboKeys
	}
	run, err := s.render.render(r.Context(), id, rreq)
	var re *renderErr
	if errors.As(err, &re) {
		s.writeError(w, re.status, re.msg)
		return
	}
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}

	aiSelected, aiTotal := aiPending(run.sum, score.Combos(run.clips, score.Planned), run.keys)
	s.writeJSON(w, http.StatusAccepted, map[string]int{
		"total":            run.out.Total,
		"combos":           run.out.Combos,
		"queued":           run.out.Queued,
		"ai_pending":       aiSelected,
		"ai_pending_total": aiTotal,
		"removed":          run.out.Removed,
		"kept_stale":       run.out.KeptStale,
	})
}

// renderOrder adalah urutan render mode "semua": urutan saran AI (sum.Order)
// bila AI hidup dan sum.Order memuat tepat kombinasi yang sama, selain itu
// urutan combo.Generate.
func renderOrder(combos []combo.Combo, sum *score.Summary) []string {
	gen := make([]string, len(combos))
	set := make(map[string]bool, len(combos))
	for i, c := range combos {
		gen[i] = c.Key()
		set[gen[i]] = true
	}
	if sum == nil || len(sum.Order) != len(combos) {
		return gen
	}
	ordered := make([]string, 0, len(combos))
	for _, ref := range sum.Order {
		if !set[ref.Key] {
			return gen
		}
		ordered = append(ordered, ref.Key)
	}
	return ordered
}

func itemID(it *combo.Item) *int64 {
	if it == nil {
		return nil
	}
	id := it.ID
	return &id
}
