package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/store"
)

type briefGenerator interface {
	GenerateScriptBrief(ctx context.Context, in ai.BriefGenInput) (ai.GeneratedBrief, error)
}

type scriptBriefPayload struct {
	Title    string            `json:"title"`
	Product  string            `json:"product"`
	Audience string            `json:"audience"`
	Tone     string            `json:"tone"`
	Notes    string            `json:"notes"`
	Takes    store.ScriptTakes `json:"takes"`
}

func validateBriefPayload(req scriptBriefPayload) (store.ScriptBriefInput, string) {
	title := strings.TrimSpace(req.Title)
	product := strings.TrimSpace(req.Product)
	audience := strings.TrimSpace(req.Audience)
	tone := strings.TrimSpace(req.Tone)
	notes := strings.TrimSpace(req.Notes)

	switch {
	case title == "":
		return store.ScriptBriefInput{}, "Judul brief wajib diisi."
	case utf8.RuneCountInString(title) > 120:
		return store.ScriptBriefInput{}, "Judul brief maksimal 120 karakter."
	case utf8.RuneCountInString(product) > 120:
		return store.ScriptBriefInput{}, "Nama produk maksimal 120 karakter."
	case utf8.RuneCountInString(audience) > 200:
		return store.ScriptBriefInput{}, "Target audiens maksimal 200 karakter."
	case utf8.RuneCountInString(tone) > 80:
		return store.ScriptBriefInput{}, "Gaya penyampaian maksimal 80 karakter."
	case utf8.RuneCountInString(notes) > 1000:
		return store.ScriptBriefInput{}, "Catatan produksi maksimal 1000 karakter."
	}

	takes := store.NormalizeScriptTakes(req.Takes)
	clipTakes := func(items []store.ScriptTake) []store.ScriptTake {
		for i := range items {
			items[i].Script = trimMatrixRunes(items[i].Script, 600)
			items[i].Visual = trimMatrixRunes(items[i].Visual, 300)
		}
		return items
	}
	takes.Hooks = clipTakes(takes.Hooks)
	takes.Bodies = clipTakes(takes.Bodies)
	takes.CTAs = clipTakes(takes.CTAs)

	if len(takes.Hooks)+len(takes.Bodies)+len(takes.CTAs) == 0 {
		return store.ScriptBriefInput{}, "Isi minimal satu varian naskah atau arahan visual."
	}

	return store.ScriptBriefInput{
		Title:    title,
		Product:  product,
		Audience: audience,
		Tone:     tone,
		Notes:    notes,
		Takes:    takes,
	}, ""
}

func (s *server) handleListBriefs(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListScriptBriefs(r.Context())
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"briefs":      list,
		"llm_enabled": s.LLMEnabled,
	})
}

func (s *server) handleGetBrief(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	b, err := s.Store.GetScriptBrief(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err, "Brief tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"brief": b})
}

func (s *server) handleCreateBrief(w http.ResponseWriter, r *http.Request) {
	var req scriptBriefPayload
	if !s.decodeJSON(w, r, &req) {
		return
	}
	in, msg := validateBriefPayload(req)
	if msg != "" {
		s.writeError(w, http.StatusBadRequest, msg)
		return
	}
	b, err := s.Store.CreateScriptBrief(r.Context(), in)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"brief": b})
}

func (s *server) handleUpdateBrief(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req scriptBriefPayload
	if !s.decodeJSON(w, r, &req) {
		return
	}
	in, msg := validateBriefPayload(req)
	if msg != "" {
		s.writeError(w, http.StatusBadRequest, msg)
		return
	}
	b, err := s.Store.UpdateScriptBrief(r.Context(), id, in)
	if err != nil {
		s.writeStoreError(w, err, "Brief tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"brief": b})
}

func (s *server) handleDeleteBrief(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	err := s.Store.DeleteScriptBrief(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.writeError(w, http.StatusNotFound, "Brief tidak ditemukan.")
		return
	}
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleGenerateBrief(w http.ResponseWriter, r *http.Request) {
	gen, ok := s.DraftRanker.(briefGenerator)
	if !s.LLMEnabled || !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Fitur Pabrik Brief AI tidak aktif di server ini.")
		return
	}
	var req struct {
		Product   string `json:"product"`
		Audience  string `json:"audience"`
		Tone      string `json:"tone"`
		Notes     string `json:"notes"`
		HookCount int    `json:"hook_count"`
		BodyCount int    `json:"body_count"`
		CTACount  int    `json:"cta_count"`
		Save      bool   `json:"save"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	req.Product = strings.TrimSpace(req.Product)
	if req.Product == "" {
		s.writeError(w, http.StatusBadRequest, "Nama produk wajib diisi.")
		return
	}
	if utf8.RuneCountInString(req.Product) > 120 {
		s.writeError(w, http.StatusBadRequest, "Nama produk maksimal 120 karakter.")
		return
	}
	req.Audience = trimMatrixRunes(strings.TrimSpace(req.Audience), 200)
	req.Tone = trimMatrixRunes(strings.TrimSpace(req.Tone), 80)
	req.Notes = trimMatrixRunes(strings.TrimSpace(req.Notes), 600)

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	out, err := gen.GenerateScriptBrief(ctx, ai.BriefGenInput{
		Product:   req.Product,
		Audience:  req.Audience,
		Tone:      req.Tone,
		Notes:     req.Notes,
		HookCount: req.HookCount,
		BodyCount: req.BodyCount,
		CTACount:  req.CTACount,
	})
	if err != nil {
		s.Log.Warn("gagal membuat brief AI", "err", err)
		if ai.IsConfigError(err) {
			s.writeError(w, http.StatusBadGateway, "Konfigurasi model AI bermasalah. Periksa pengaturan di .env.")
			return
		}
		s.writeError(w, http.StatusBadGateway, "Gagal menyusun brief AI. Coba lagi sebentar.")
		return
	}

	toStoreTakes := func(items []ai.GeneratedTake) []store.ScriptTake {
		res := make([]store.ScriptTake, len(items))
		for i, it := range items {
			res[i] = store.ScriptTake{
				Script:      it.Script,
				Visual:      it.Visual,
				DurationSec: it.DurationSec,
			}
		}
		return res
	}
	in := store.ScriptBriefInput{
		Title:    trimMatrixRunes(out.Title, 120),
		Product:  trimMatrixRunes(out.Product, 120),
		Audience: trimMatrixRunes(out.Audience, 200),
		Tone:     trimMatrixRunes(out.Tone, 80),
		Notes:    trimMatrixRunes(out.Notes, 1000),
		Takes: store.NormalizeScriptTakes(store.ScriptTakes{
			Hooks:  toStoreTakes(out.Hooks),
			Bodies: toStoreTakes(out.Bodies),
			CTAs:   toStoreTakes(out.CTAs),
		}),
	}
	if in.Title == "" {
		in.Title = req.Product
	}
	if in.Product == "" {
		in.Product = req.Product
	}

	if req.Save {
		saved, err := s.Store.CreateScriptBrief(r.Context(), in)
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		s.writeJSON(w, http.StatusCreated, map[string]any{"brief": saved})
		return
	}

	preview := store.ScriptBrief{
		Title:    in.Title,
		Product:  in.Product,
		Audience: in.Audience,
		Tone:     in.Tone,
		Notes:    in.Notes,
		Takes:    in.Takes,
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"brief": preview})
}

func (s *server) handleSetProjectBrief(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		BriefID *int64 `json:"brief_id"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	var scriptBrief *store.ScriptBrief
	if req.BriefID != nil {
		if *req.BriefID < 1 {
			s.writeError(w, http.StatusBadRequest, "Brief naskah tidak valid.")
			return
		}
		b, err := s.Store.GetScriptBrief(r.Context(), *req.BriefID)
		if errors.Is(err, store.ErrNotFound) {
			s.writeError(w, http.StatusBadRequest, "Brief naskah tidak ditemukan.")
			return
		}
		if err != nil {
			s.writeStoreError(w, err, "")
			return
		}
		scriptBrief = &b
	}
	p, err := s.Store.SetProjectBrief(r.Context(), id, req.BriefID)
	if err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"project":      p,
		"script_brief": scriptBrief,
	})
}
