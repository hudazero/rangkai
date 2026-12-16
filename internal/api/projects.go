package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rangkai/internal/agent"
	"rangkai/internal/ai"
	"rangkai/internal/combo"
	"rangkai/internal/score"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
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
	Name        string `json:"name"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	FPS         int    `json:"fps"`
	TrimSilence *bool  `json:"trim_silence"`
	BriefID     *int64 `json:"brief_id"`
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

	if req.BriefID != nil {
		if *req.BriefID < 1 {
			s.writeError(w, http.StatusBadRequest, "Brief naskah tidak ditemukan.")
			return
		}
		if _, err := s.Store.GetScriptBrief(r.Context(), *req.BriefID); errors.Is(err, store.ErrNotFound) {
			s.writeError(w, http.StatusBadRequest, "Brief naskah tidak ditemukan.")
			return
		} else if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
	}

	trim := req.TrimSilence == nil || *req.TrimSilence
	p, err := s.Store.CreateProject(r.Context(), store.NewProject{
		Name: req.Name, Width: req.Width, Height: req.Height, FPS: req.FPS, TrimSilence: trim, BriefID: req.BriefID,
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
	var vision *visionProgress
	if s.ScoreVersion != "" && (arranged || project.DraftAIAt != nil || len(clips) > 0) {
		reviews, vision = s.clipReviews(clips)
	}
	if sum != nil {
		reviews = sum.Reviews
	}
	captions := make(map[int64][]subtitle.Segment)
	for _, c := range clips {
		if lines := c.Captions(); len(lines) > 0 {
			captions[c.ID] = lines
		}
	}
	limit := 0
	if s.LLMEnabled && s.DraftRanker != nil {
		limit = ai.MaxRankCandidates
	}
	looksCtx, cancel := context.WithTimeout(ctx, similarWait)
	similar := s.similarClips(looksCtx, id, clips)
	cancel()
	var matrixBrief any
	if project.MatrixBrief != "" {
		_ = json.Unmarshal([]byte(project.MatrixBrief), &matrixBrief)
	}
	var readyClips []store.Clip
	for _, c := range clips {
		if c.Status == store.ClipReady && c.DuplicateOf == nil && c.DurationSec > 0 {
			readyClips = append(readyClips, c)
		}
	}
	var scriptBrief *store.ScriptBrief
	if project.BriefID != nil {
		if b, berr := s.Store.GetScriptBrief(ctx, *project.BriefID); berr == nil {
			scriptBrief = &b
		}
	}
	_, matrixComposing := s.matrixComposing.Load(id)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":          project,
		"watermark_key":    project.WatermarkKey(),
		"script_brief":     scriptBrief,
		"clips":            clips,
		"clip_timelines":   s.buildClipTimelines(clips),
		"captions":         captions,
		"similar":          similar,
		"drafts":           drafts,
		"draft_rank_limit": limit,
		"clip_sig":         matrixClipSig(readyClips),
		"matrix_brief":     matrixBrief,
		"matrix_composing": matrixComposing,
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
		"ai_vision":        vision,
		"queued_count":     queuedCount,
		"queued_next":      queuedNext,
	})
}

type visionProgress struct {
	Done    int     `json:"done"`
	Total   int     `json:"total"`
	Failed  int     `json:"failed"`
	Off     bool    `json:"off"`
	Waiting []int64 `json:"waiting"`
}

func (s *server) clipReviews(clips []store.Clip) (map[int64]score.Review, *visionProgress) {
	reviews := map[int64]score.Review{}
	p := visionProgress{Off: s.Worker.VisionOff(), Waiting: []int64{}}
	for _, c := range clips {
		if c.Status != store.ClipReady || !score.Planned(c) || c.DurationSec <= 0 {
			continue
		}
		p.Total++
		if v, ok := score.Visual(c, s.ScoreVersion); ok {
			reviews[c.ID] = v.Review(c)
			p.Done++
			continue
		}
		pending, failed := s.Worker.VisionState(c.ID, c.MediaRevision)
		if pending {
			p.Waiting = append(p.Waiting, c.ID)
		}
		if failed {
			p.Failed++
		}
	}
	return reviews, &p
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
	s.cancelDraftRank(id, 5*time.Second)
	s.cancelMatrixCompose(id, 5*time.Second)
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
	// ComboKeys memilih kombinasi yang dirender dan wajib berisi. Absen,
	// null, atau array kosong ditolak (tidak pernah berarti semua).
	ComboKeys []string `json:"combo_keys"`
}

// handleRender membuat output untuk kombinasi klip siap yang dipilih lewat
// combo_keys. Output kombinasi berlaku yang tidak dipilih tidak disentuh.
// Pemeriksaan dan penulisannya ada di RenderService, yang juga dipakai
// asisten AI.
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
	run, err := s.render.render(r.Context(), id, agent.RenderRequest{Keys: req.ComboKeys, Subtitles: req.Subtitles})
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

func itemID(it *combo.Item) *int64 {
	if it == nil {
		return nil
	}
	id := it.ID
	return &id
}

const maxWatermarkLogoBytes = 5 << 20

type updateBrandingRequest struct {
	WatermarkKind    string `json:"watermark_kind"`
	WatermarkText    string `json:"watermark_text"`
	WatermarkPos     string `json:"watermark_pos"`
	WatermarkOpacity *int   `json:"watermark_opacity"`
	BrandName        string `json:"brand_name"`
	BrandProduct     string `json:"brand_product"`
	BrandHashtags    string `json:"brand_hashtags"`
}

func cleanBrandingField(s string, maxLen int, stripASS bool) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		if stripASS && (r == '{' || r == '}' || r == '\\') {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if maxLen > 0 && utf8.RuneCountInString(s) > maxLen {
		r := []rune(s)
		return strings.TrimSpace(string(r[:maxLen]))
	}
	return s
}

func cleanBrandHashtags(raw string) string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == ',' || r == ';'
	})
	seen := make(map[string]bool)
	var out []string
	total := 0
	for _, f := range fields {
		tok := strings.TrimLeft(strings.TrimSpace(f), "#")
		if tok == "" {
			continue
		}
		tok = "#" + tok
		low := strings.ToLower(tok)
		if seen[low] {
			continue
		}
		tLen := utf8.RuneCountInString(tok)
		add := tLen
		if len(out) > 0 {
			add++
		}
		if total+add > 160 {
			break
		}
		seen[low] = true
		out = append(out, tok)
		total += add
	}
	return strings.Join(out, " ")
}

func (s *server) handleUpdateProjectBranding(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req updateBrandingRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.WatermarkKind))
	if kind == "" {
		kind = "none"
	}
	switch kind {
	case "none", "text", "logo":
	default:
		s.writeError(w, http.StatusBadRequest, "Jenis watermark harus none, text, atau logo.")
		return
	}
	pos := strings.ToLower(strings.TrimSpace(req.WatermarkPos))
	if pos == "" {
		pos = "top-right"
	}
	switch pos {
	case "top-left", "top-right", "bottom-left", "bottom-right":
	default:
		s.writeError(w, http.StatusBadRequest, "Posisi watermark tidak valid.")
		return
	}
	opacity := 75
	if req.WatermarkOpacity != nil {
		if *req.WatermarkOpacity < 15 || *req.WatermarkOpacity > 100 {
			s.writeError(w, http.StatusBadRequest, "Transparansi watermark harus antara 15% dan 100%.")
			return
		}
		opacity = *req.WatermarkOpacity
	}
	wmText := cleanBrandingField(req.WatermarkText, 48, true)
	if kind == "text" && wmText == "" {
		kind = "none"
	}
	updated, err := s.Store.UpdateProjectBranding(r.Context(), id, store.ProjectBranding{
		WatermarkKind:    kind,
		WatermarkText:    wmText,
		WatermarkPos:     pos,
		WatermarkOpacity: opacity,
		BrandName:        cleanBrandingField(req.BrandName, 60, false),
		BrandProduct:     cleanBrandingField(req.BrandProduct, 100, false),
		BrandHashtags:    cleanBrandHashtags(req.BrandHashtags),
	})
	if errors.Is(err, store.ErrNoWatermarkLogo) {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":       updated,
		"watermark_key": updated.WatermarkKey(),
	})
}

func normalizeWatermarkLogoImage(src image.Image, maxDim int) *image.NRGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	rgba := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
	if max(sw, sh) <= maxDim {
		return rgba
	}
	dw, dh := sw, sh
	if sw >= sh {
		dw = maxDim
		dh = max(1, (sh*maxDim+sw/2)/sw)
	} else {
		dh = maxDim
		dw = max(1, (sw*maxDim+sh/2)/sh)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy := (float64(y)+0.5)*float64(sh)/float64(dh) - 0.5
		sy = math.Max(0, math.Min(float64(sh-1), sy))
		y0 := int(math.Floor(sy))
		y1 := min(sh-1, y0+1)
		fy := sy - float64(y0)
		for x := 0; x < dw; x++ {
			sx := (float64(x)+0.5)*float64(sw)/float64(dw) - 0.5
			sx = math.Max(0, math.Min(float64(sw-1), sx))
			x0 := int(math.Floor(sx))
			x1 := min(sw-1, x0+1)
			fx := sx - float64(x0)

			c00 := rgba.NRGBAAt(x0, y0)
			c10 := rgba.NRGBAAt(x1, y0)
			c01 := rgba.NRGBAAt(x0, y1)
			c11 := rgba.NRGBAAt(x1, y1)
			lerp := func(a, b, c, d uint8) uint8 {
				top := float64(a)*(1-fx) + float64(b)*fx
				bot := float64(c)*(1-fx) + float64(d)*fx
				return uint8(math.Round(top*(1-fy) + bot*fy))
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: lerp(c00.R, c10.R, c01.R, c11.R),
				G: lerp(c00.G, c10.G, c01.G, c11.G),
				B: lerp(c00.B, c10.B, c01.B, c11.B),
				A: lerp(c00.A, c10.A, c01.A, c11.A),
			})
		}
	}
	return dst
}

func (s *server) handleUploadWatermarkLogo(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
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
	r.Body = http.MaxBytesReader(w, r.Body, maxWatermarkLogoBytes+(64<<10))
	if err := r.ParseMultipartForm(maxWatermarkLogoBytes); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "Ukuran file logo maksimal 5 MB.")
			return
		}
		s.writeError(w, http.StatusBadRequest, "Request harus multipart/form-data dengan field file.")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	file, _, err := r.FormFile("file")
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "Pilih file gambar logo pada field file.")
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxWatermarkLogoBytes+1))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "Gagal membaca file logo.")
		return
	}
	if len(raw) == 0 {
		s.writeError(w, http.StatusBadRequest, "File logo kosong.")
		return
	}
	if len(raw) > maxWatermarkLogoBytes {
		s.writeError(w, http.StatusRequestEntityTooLarge, "Ukuran file logo maksimal 5 MB.")
		return
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "Format gambar tidak didukung. Gunakan PNG, JPG, atau GIF.")
		return
	}
	if cfg.Width < 16 || cfg.Height < 16 || cfg.Width > 4096 || cfg.Height > 4096 {
		s.writeError(w, http.StatusBadRequest, "Ukuran logo harus antara 16×16 dan 4096×4096 piksel.")
		return
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "Format gambar tidak didukung. Gunakan PNG, JPG, atau GIF.")
		return
	}
	normalized := normalizeWatermarkLogoImage(img, 512)
	dst := s.Layout.WatermarkLogo(id)
	tmp := fmt.Sprintf("%s.%d.tmp", dst, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		s.Log.Error("gagal menulis logo sementara", "proyek", id, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal menyimpan logo watermark.")
		return
	}
	encErr := png.Encode(f, normalized)
	closeErr := f.Close()
	if encErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		s.Log.Error("gagal menyimpan PNG logo", "proyek", id, "err", errors.Join(encErr, closeErr))
		s.writeError(w, http.StatusInternalServerError, "Gagal memproses gambar logo.")
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		s.Log.Error("gagal memindahkan logo watermark", "proyek", id, "err", err)
		s.writeError(w, http.StatusInternalServerError, "Gagal menyimpan logo watermark.")
		return
	}
	updated, err := s.Store.BumpWatermarkLogo(ctx, id)
	if err != nil {
		_ = os.Remove(dst)
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":       updated,
		"watermark_key": updated.WatermarkKey(),
	})
}

func (s *server) handleGetWatermarkLogo(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	if p.WatermarkLogoRev <= 0 {
		s.writeError(w, http.StatusNotFound, "Logo watermark belum diunggah.")
		return
	}
	f, err := os.Open(s.Layout.WatermarkLogo(id))
	if errors.Is(err, os.ErrNotExist) {
		s.writeError(w, http.StatusNotFound, "Logo watermark tidak ditemukan.")
		return
	}
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "Gagal membuka logo watermark.")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "Gagal membaca logo watermark.")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, "watermark.png", fi.ModTime(), f)
}

func (s *server) handleDeleteWatermarkLogo(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	_ = os.Remove(s.Layout.WatermarkLogo(id))
	updated, err := s.Store.ClearWatermarkLogo(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":       updated,
		"watermark_key": updated.WatermarkKey(),
	})
}
