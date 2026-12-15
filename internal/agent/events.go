package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"rangkai/internal/store"
)

// runPayload adalah bentuk giliran di event dan State.
type runPayload struct {
	ID         int64   `json:"id"`
	Status     string  `json:"status"`
	Error      string  `json:"error"`
	Steps      int     `json:"steps"`
	Rounds     int     `json:"rounds"`
	ActiveMS   int64   `json:"active_ms"`
	StartedAt  string  `json:"started_at"`
	FinishedAt *string `json:"finished_at"`
}

func viewRun(r store.AgentRun) runPayload {
	return runPayload{
		ID: r.ID, Status: r.Status, Error: r.Error, Steps: r.Steps, Rounds: r.Rounds,
		ActiveMS: r.ActiveMS, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

// emit menyimpan satu event lalu membangunkan stream. Penulisan tetap
// berjalan walau ctx dibatalkan (5 dtk). Galat hanya dicatat.
func (r *Runner) emit(ctx context.Context, projectID int64, runID *int64, typ string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		r.d.Log.Warn("event asisten tidak bisa dibuat", "type", typ, "err", err)
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := r.d.Store.AppendEvent(wctx, projectID, runID, typ, raw); err != nil {
		if isGone(err) {
			r.d.Log.Debug("event asisten dilewati: proyek sudah tidak ada", "project_id", projectID)
			return
		}
		r.d.Log.Warn("gagal menyimpan event asisten", "type", typ, "err", r.safeErr(err))
		return
	}
	r.hub.Notify(projectID)
}

const (
	faseAntre    = "antre"
	faseBerpikir = "berpikir"
	faseAlat     = "alat"
	faseMenunggu = "menunggu"
)

func (r *Runner) setFase(runID int64, fase string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.runs[runID]; e != nil {
		e.fase = fase
	}
}

func (r *Runner) faseRun(runID int64) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.runs[runID]; e != nil {
		return e.fase
	}
	return ""
}

// emitRun mengirim event run.
func (r *Runner) emitRun(ctx context.Context, run store.AgentRun, fase string) {
	id := run.ID
	switch fase {
	case faseAntre, faseBerpikir, faseAlat:
		r.setFase(id, fase)
	}
	r.emit(ctx, run.ProjectID, &id, "run", map[string]any{"run": viewRun(run), "fase": fase})
}

// emitEffect mengirim event usulan.
func (r *Runner) emitEffect(ctx context.Context, projectID int64, e store.AgentEffect) {
	id := e.RunID
	r.emit(ctx, projectID, &id, "usulan", map[string]any{"effect": ViewEffect(e)})
}

func (r *Runner) emitClosed(ctx context.Context, projectID int64, effs []store.AgentEffect) {
	if len(effs) == 0 {
		return
	}
	byRun := map[int64][]store.AgentEffect{}
	var runs []int64
	for _, e := range effs {
		r.emitEffect(ctx, projectID, e)
		if byRun[e.RunID] == nil {
			runs = append(runs, e.RunID)
		}
		byRun[e.RunID] = append(byRun[e.RunID], e)
	}
	for _, id := range runs {
		r.emitEffectSteps(ctx, projectID, id, byRun[id], false)
	}
}

func (r *Runner) emitEffectSteps(ctx context.Context, projectID, runID int64, effs []store.AgentEffect, live bool) {
	only := map[string]bool{}
	for _, e := range effs {
		only[e.ToolCallID] = true
	}
	r.emitOpenSteps(ctx, projectID, runID, effs, only, live)
}

func (r *Runner) emitOpenSteps(ctx context.Context, projectID, runID int64, effs []store.AgentEffect, only map[string]bool, live bool) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	msgs, err := r.d.Store.RunMessages(rctx, runID)
	if err != nil {
		if !isGone(err) {
			r.d.Log.Warn("gagal membaca langkah usulan", "run_id", runID, "err", r.safeErr(err))
		}
		return
	}
	byCall := map[string][]store.AgentEffect{}
	for _, e := range effs {
		byCall[e.ToolCallID] = append(byCall[e.ToolCallID], e)
	}
	answered := map[string]store.AgentMessage{}
	for _, m := range msgs {
		if m.Role == "tool" && m.ToolCallID != "" {
			answered[fmt.Sprintf("%d/%s", runID, m.ToolCallID)] = m
		}
	}
	for _, m := range msgs {
		for _, c := range m.ToolCalls {
			if only != nil && !only[c.ID] {
				continue
			}
			if _, ok := answered[fmt.Sprintf("%d/%s", runID, c.ID)]; ok {
				continue
			}
			s := toolStep(runID, c, answered, byCall[c.ID], live)
			r.emitActivity(ctx, projectID, runID, s)
		}
	}
}

func (r *Runner) emitActivity(ctx context.Context, projectID, runID int64, s Langkah) {
	r.emit(ctx, projectID, &runID, "aktivitas", map[string]any{
		"step_id": s.StepID, "tool": s.Tool, "label": s.Label, "status": s.Status,
		"args": s.Args, "ringkasan": s.Ringkasan, "ms": s.MS,
	})
}

// emitStep mengirim event aktivitas.
func (t *turn) emitStep(stepID, toolName, label, status string, args json.RawMessage, ringkasan string, ms int64) {
	if args == nil {
		args = json.RawMessage(`{}`)
	}
	fase := faseBerpikir
	if status == "berjalan" {
		fase = faseAlat
	}
	t.r.setFase(t.run.ID, fase)
	t.r.emitActivity(t.ctx, t.run.ProjectID, t.run.ID, Langkah{
		StepID: stepID, Tool: toolName, Label: label, Status: status,
		Args: sanitizeArgs(args), Ringkasan: sanitize(ringkasan, 300), MS: ms,
	})
}

// emitSegarkan meminta UI memuat ulang data proyek.
func (t *turn) emitSegarkan() {
	t.r.emit(t.ctx, t.run.ProjectID, &t.run.ID, "segarkan", map[string]any{})
}
