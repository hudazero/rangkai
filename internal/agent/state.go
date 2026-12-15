package agent

import (
	"context"
	"encoding/json"
	"fmt"

	"rangkai/internal/store"
)

// AlasanMati adalah teks State.AlasanMati saat asisten tidak aktif.
// Syaratnya sama dengan ai.Client.LLMEnabled: RANGKAI_AI_BASE_URL dan
// RANGKAI_LLM_MODEL (lihat juga log di cmd/server/main.go).
const AlasanMati = "Asisten AI tidak aktif karena RANGKAI_AI_BASE_URL atau RANGKAI_LLM_MODEL belum diisi di server. Fitur lain tetap berjalan."

// stateMessages adalah batas pesan yang dibaca LoadState.
const stateMessages = 2000

// EffectView adalah bentuk usulan di event dan State. Argumen kanonik efek
// tidak pernah dikirim.
type EffectView struct {
	ID         int64    `json:"id"`
	RunID      int64    `json:"run_id"`
	Tool       string   `json:"tool"`
	Judul      string   `json:"judul"`
	Rincian    string   `json:"rincian"`
	Peringatan []string `json:"peringatan"`
	Status     string   `json:"status"`
	Hasil      string   `json:"hasil"`
	Dibuat     string   `json:"dibuat"`
	Diputuskan *string  `json:"diputuskan"`
	Selesai    *string  `json:"selesai"`
}

// ViewEffect mengubah usulan menjadi bentuk yang dikirim ke UI.
func ViewEffect(e store.AgentEffect) EffectView {
	w := e.Warnings
	if w == nil {
		w = []string{}
	}
	return EffectView{
		ID: e.ID, RunID: e.RunID, Tool: e.Tool, Judul: e.Title, Rincian: e.Detail,
		Peringatan: w, Status: e.Status, Hasil: e.Result, Dibuat: e.CreatedAt,
		Diputuskan: e.DecidedAt, Selesai: e.FinishedAt,
	}
}

// Pesan adalah pesan pengguna yang memulai giliran.
type Pesan struct {
	ID     int64  `json:"id"`
	Teks   string `json:"teks"`
	Dibuat string `json:"dibuat"`
}

// Langkah adalah satu narasi atau satu langkah alat di giliran.
type Langkah struct {
	Jenis     string          `json:"jenis"`
	MessageID int64           `json:"message_id,omitempty"`
	Teks      string          `json:"teks,omitempty"`
	StepID    string          `json:"step_id,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	Label     string          `json:"label,omitempty"`
	Status    string          `json:"status,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
	Ringkasan string          `json:"ringkasan"`
	MS        int64           `json:"ms"`
}

// Jawaban adalah jawaban akhir giliran.
type Jawaban struct {
	ID     int64  `json:"id"`
	Teks   string `json:"teks"`
	Dibuat string `json:"dibuat"`
}

// Giliran adalah satu giliran lengkap untuk UI.
type Giliran struct {
	Run     runPayload   `json:"run"`
	Pesan   *Pesan       `json:"pesan"`
	Langkah []Langkah    `json:"langkah"`
	Usulan  []EffectView `json:"usulan"`
	Jawaban *Jawaban     `json:"jawaban"`
}

// State adalah isi GET /api/projects/{id}/agent/state (§8.2).
type State struct {
	Enabled        bool        `json:"enabled"`
	AlasanMati     string      `json:"alasan_mati"`
	ConversationID int64       `json:"conversation_id"`
	LastSeq        int64       `json:"last_seq"`
	Aktif          *runPayload `json:"aktif"`
	Fase           string      `json:"fase"`
	LebihLama      bool        `json:"lebih_lama"`
	Giliran        []Giliran   `json:"giliran"`
}

func (r *Runner) State(ctx context.Context, projectID int64, runs int) (State, error) {
	out, err := LoadState(ctx, r.d.Store, projectID, runs, true)
	if err != nil {
		return State{}, err
	}
	if out.Aktif != nil && out.Aktif.Status == store.RunBerjalan {
		out.Fase = r.faseRun(out.Aktif.ID)
	}
	return out, nil
}

// LoadState menyusun State proyek dari database: runs giliran terakhir
// (urut naik) dengan langkah dalam urutan yang sama dengan event live.
func LoadState(ctx context.Context, st *store.Store, projectID int64, runs int, enabled bool) (State, error) {
	if runs <= 0 {
		runs = 20
	}
	out := State{Enabled: enabled, Giliran: []Giliran{}}
	if !enabled {
		out.AlasanMati = AlasanMati
	}
	data, err := st.ReadAgentState(ctx, projectID, runs, stateMessages)
	if err != nil {
		return State{}, err
	}
	out.ConversationID = data.Conversation.ID
	out.LastSeq = data.LastSeq
	out.LebihLama = data.MoreRuns
	if data.Active != nil {
		v := viewRun(*data.Active)
		out.Aktif = &v
		if v.Status == store.RunMenunggu {
			out.Fase = faseMenunggu
		}
	}

	msgsByRun := map[int64][]store.AgentMessage{}
	toolMsg := map[string]store.AgentMessage{}
	for _, m := range data.Messages {
		if m.RunID == nil {
			continue
		}
		msgsByRun[*m.RunID] = append(msgsByRun[*m.RunID], m)
		if m.Role == "tool" && m.ToolCallID != "" {
			toolMsg[fmt.Sprintf("%d/%s", *m.RunID, m.ToolCallID)] = m
		}
	}
	effByRun := map[int64][]store.AgentEffect{}
	effByCall := map[string][]store.AgentEffect{}
	for _, e := range data.Effects {
		effByRun[e.RunID] = append(effByRun[e.RunID], e)
		k := fmt.Sprintf("%d/%s", e.RunID, e.ToolCallID)
		effByCall[k] = append(effByCall[k], e)
	}

	for _, run := range data.Runs {
		g := Giliran{Run: viewRun(run), Langkah: []Langkah{}, Usulan: []EffectView{}}
		live := run.Status == store.RunBerjalan || run.Status == store.RunMenunggu
		for _, m := range msgsByRun[run.ID] {
			switch m.Role {
			case "user":
				if g.Pesan == nil {
					g.Pesan = &Pesan{ID: m.ID, Teks: m.Content, Dibuat: m.CreatedAt}
				}
			case "assistant":
				if m.Final {
					g.Jawaban = &Jawaban{ID: m.ID, Teks: m.Content, Dibuat: m.CreatedAt}
					continue
				}
				if m.Content != "" {
					g.Langkah = append(g.Langkah, Langkah{Jenis: "narasi", MessageID: m.ID, Teks: m.Content})
				}
				var execs []Langkah
				for _, c := range m.ToolCalls {
					key := fmt.Sprintf("%d/%s", run.ID, c.ID)
					g.Langkah = append(g.Langkah, toolStep(run.ID, c, toolMsg, effByCall[key], live))
					for _, e := range effByCall[key] {
						if s, ok := effectStep(e); ok {
							execs = append(execs, s)
						}
					}
				}
				g.Langkah = append(g.Langkah, execs...)
			}
		}
		for _, e := range effByRun[run.ID] {
			g.Usulan = append(g.Usulan, ViewEffect(e))
		}
		out.Giliran = append(out.Giliran, g)
	}
	return out, nil
}

// toolStep menyusun langkah alat dari tool_call dan pesan hasilnya.
func toolStep(runID int64, c store.AgentToolCall, toolMsg map[string]store.AgentMessage, effs []store.AgentEffect, live bool) Langkah {
	s := Langkah{Jenis: "alat", StepID: c.ID, Tool: c.Name, Args: sanitizeArgs(c.Arguments)}
	if tm, ok := toolMsg[fmt.Sprintf("%d/%s", runID, c.ID)]; ok {
		s.Label = tm.Label
		s.Ringkasan = tm.Summary
		s.MS = tm.DurationMS
		s.Status = "gagal"
		if tm.OK {
			s.Status = "selesai"
		}
	} else {
		pending, closed := false, false
		for _, e := range effs {
			switch e.Status {
			case store.EffectDiusulkan:
				pending = true
			case store.EffectDibatalkan, store.EffectDitolak:
				closed = true
			}
		}
		switch {
		case pending:
			s.Status = "menunggu_persetujuan"
		case closed:
			s.Status = "dibatalkan"
		case live:
			s.Status = "berjalan"
		default:
			s.Status = "terputus"
		}
	}
	if s.Label == "" {
		if t := registry[c.Name]; t != nil {
			s.Label = t.labelFor(c.Arguments)
		} else {
			s.Label = sanitize(c.Name, 80)
		}
	}
	return s
}

// effectStep menyusun langkah eksekusi usulan ("eff<id>"), bila usulan itu
// sudah mulai dijalankan.
func effectStep(e store.AgentEffect) (Langkah, bool) {
	var status string
	switch e.Status {
	case store.EffectDijalankan:
		status = "berjalan"
	case store.EffectSelesai:
		status = "selesai"
	case store.EffectGagal, store.EffectTidakPasti:
		status = "gagal"
	default:
		return Langkah{}, false
	}
	return Langkah{
		Jenis: "alat", StepID: fmt.Sprintf("eff%d", e.ID), Tool: e.Tool,
		Label: truncRunes("Menjalankan: "+e.Title, 60), Status: status,
		Args: json.RawMessage(`{}`), Ringkasan: sanitize(e.Result, 300),
	}, true
}
