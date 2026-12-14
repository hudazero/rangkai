package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"rangkai/internal/ai"
	"rangkai/internal/score"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

const testScoreVersion = "v-test"

// withScoring mengaktifkan penilaian AI pada server uji.
func withScoring(d *Deps) { d.ScoreVersion = testScoreVersion }

// transcribeAll mensimulasikan STT: setiap klip siap diberi transkrip sesuai
// labelnya. Mengembalikan klip proyek (sudah bertranskrip) per label.
func (e *testEnv) transcribeAll(t *testing.T, projectID int64, texts map[string]string) map[string]store.Clip {
	t.Helper()
	ctx := context.Background()
	if _, err := e.st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		c, ok, err := e.st.ClaimTranscript(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		text, found := texts[c.Label]
		if !found {
			t.Fatalf("teks transkrip klip %s tidak disiapkan", c.Label)
		}
		if _, err := e.st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0, End: 1, Text: text}}); err != nil {
			t.Fatal(err)
		}
	}
	clips, err := e.st.ListClips(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	byLabel := map[string]store.Clip{}
	for _, c := range clips {
		byLabel[c.Label] = c
	}
	return byLabel
}

// savePairScore menyimpan hasil penilaian AI pasangan a→b seperti yang
// dilakukan worker: issues berisi JSON masalah, atau errMsg bila gagal.
func (e *testEnv) savePairScore(t *testing.T, kind ai.PairKind, a, b store.Clip, issues, errMsg string) {
	t.Helper()
	saved, err := e.st.SavePairScore(context.Background(), store.PairScore{
		FromClipID: a.ID,
		ToClipID:   b.ID,
		InputKey:   score.Key(testScoreVersion, kind, score.Text(a), score.Text(b)),
		Issues:     issues,
		Error:      errMsg,
	})
	if err != nil || !saved {
		t.Fatalf("menyimpan penilaian %s-%s: saved=%v err=%v", a.Label, b.Label, saved, err)
	}
}

func pairID(a, b store.Clip) string { return itoa(a.ID) + "-" + itoa(b.ID) }

type renderResult struct {
	Total     int
	Queued    int
	AIPending *int `json:"ai_pending"`
}

func (e *testEnv) render(t *testing.T, projectID int64) renderResult {
	t.Helper()
	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(projectID)+"/render", "")
	wantStatus(t, rec, http.StatusAccepted)
	var res renderResult
	decode(t, rec, &res)
	if res.AIPending == nil {
		t.Fatalf("response render tidak memuat ai_pending: %+v", res)
	}
	return res
}

type aiDetail struct {
	Outputs []struct {
		ID    int64
		Label string
		Pick  string
		AI    *score.OutputAI `json:"ai"`
	}
	AIScoring bool                      `json:"ai_scoring"`
	AIPaused  string                    `json:"ai_paused"`
	AIPairs   map[string]score.PairView `json:"ai_pairs"`
}

func (e *testEnv) aiDetail(t *testing.T, projectID int64) aiDetail {
	t.Helper()
	rec := e.json(t, http.MethodGet, "/api/projects/"+itoa(projectID), "")
	wantStatus(t, rec, http.StatusOK)
	var d aiDetail
	decode(t, rec, &d)
	return d
}

func TestGetProjectAIView(t *testing.T) {
	e := newEnv(t, 1<<20, withScoring)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"hook.mp4", "aaa"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"body.mp4", "bbbb"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"cta.mp4", "ccccc"}), http.StatusCreated)
	e.markReady(t)
	clips := e.transcribeAll(t, p.ID, map[string]string{
		"H1": "Kulit kusam bikin nggak pede?",
		"B1": "Nah yang tadi aku bilang, serum ini bikin cerah.",
		"C1": "Checkout sekarang di keranjang kuning.",
	})
	h, b, c := clips["H1"], clips["B1"], clips["C1"]

	res := e.render(t, p.ID)
	if res.Total != 1 || res.Queued != 1 || *res.AIPending != 3 {
		t.Fatalf("render: %+v (ai_pending %d), ingin total 1, queued 1, ai_pending 3", res, *res.AIPending)
	}

	// Sebelum AI menilai, semua pasangan menunggu.
	d := e.aiDetail(t, p.ID)
	if !d.AIScoring || len(d.Outputs) != 1 || d.Outputs[0].AI == nil || d.Outputs[0].AI.State != score.StatePending {
		t.Fatalf("sebelum dinilai: %+v", d)
	}
	if v := d.AIPairs[pairID(h, b)]; v.State != score.StatePending || v.Note != "Menunggu dinilai AI." {
		t.Fatalf("pasangan H1-B1 sebelum dinilai: %+v", v)
	}

	e.savePairScore(t, ai.PairSambung, h, b, `[{"code":"rujukan_hilang","quote_b":"Nah yang tadi aku bilang"}]`, "")
	e.savePairScore(t, ai.PairSambung, b, c, `[]`, "")
	e.savePairScore(t, ai.PairFakta, h, c, `[]`, "")
	e.waker.scorePaused.Store("Kuota AI habis. Penilaian dilanjutkan otomatis.")

	d = e.aiDetail(t, p.ID)
	if !d.AIScoring || d.AIPaused != "Kuota AI habis. Penilaian dilanjutkan otomatis." {
		t.Fatalf("ai_scoring/ai_paused: %v %q", d.AIScoring, d.AIPaused)
	}
	if len(d.AIPairs) != 3 {
		t.Fatalf("ai_pairs harus berisi 3 pasangan: %+v", d.AIPairs)
	}
	hb := d.AIPairs[pairID(h, b)]
	if hb.Label != "H1 → B1" || hb.Kind != "sambung" || hb.State != score.StateUnsure ||
		hb.Score == nil || *hb.Score != 55 ||
		!slices.Equal(hb.Reasons, []string{"Merujuk hal yang belum disebut: “Nah yang tadi aku bilang”"}) {
		t.Fatalf("pasangan H1-B1: %+v", hb)
	}
	bc := d.AIPairs[pairID(b, c)]
	if bc.Label != "B1 → C1" || bc.State != score.StateGood || bc.Score == nil || *bc.Score != 100 ||
		bc.Reasons == nil || len(bc.Reasons) != 0 {
		t.Fatalf("pasangan B1-C1: %+v", bc)
	}
	if hc := d.AIPairs[pairID(h, c)]; hc.Label != "H1 … C1" || hc.Kind != "fakta" || hc.State != score.StateGood {
		t.Fatalf("pasangan H1-C1: %+v", hc)
	}

	o := d.Outputs[0]
	if o.Label != "H1-B1-C1" || o.Pick != store.PickNone {
		t.Fatalf("output: %+v", o)
	}
	wantPairs := []string{pairID(h, b), pairID(b, c), pairID(h, c)}
	if o.AI == nil || o.AI.State != score.StateUnsure || o.AI.Score == nil || *o.AI.Score != 55 ||
		!slices.Equal(o.AI.Pairs, wantPairs) {
		t.Fatalf("ai output: %+v, ingin unsure 55 dengan pasangan %v", o.AI, wantPairs)
	}
}

func TestGetProjectAIViewDisabled(t *testing.T) {
	e := newEnv(t, 1<<20) // ScoreVersion kosong: penilaian AI mati
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"hook.mp4", "aaa"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"body.mp4", "bbbb"}), http.StatusCreated)
	e.markReady(t)
	e.waker.scorePaused.Store("tidak boleh dipakai saat AI mati")

	res := e.render(t, p.ID)
	if res.Queued != 1 || *res.AIPending != 0 {
		t.Fatalf("render: %+v (ai_pending %d), ingin queued 1, ai_pending 0", res, *res.AIPending)
	}

	rec := e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusOK)
	var raw struct {
		Outputs   []map[string]json.RawMessage
		AIScoring json.RawMessage `json:"ai_scoring"`
		AIPairs   json.RawMessage `json:"ai_pairs"`
	}
	decode(t, rec, &raw)
	if string(raw.AIScoring) != "false" || string(raw.AIPairs) != "{}" {
		t.Fatalf("ai_scoring = %s, ai_pairs = %s; ingin false dan {}", raw.AIScoring, raw.AIPairs)
	}
	if len(raw.Outputs) != 1 || string(raw.Outputs[0]["ai"]) != "null" || string(raw.Outputs[0]["pick"]) != `"none"` {
		t.Fatalf("output saat AI mati harus ai:null dan pick:none: %v", raw.Outputs)
	}
}

func TestRenderClearsFailedAndWakes(t *testing.T) {
	e := newEnv(t, 1<<20, withScoring)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "aaa"}, [2]string{"h2.mp4", "aaaa"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"body.mp4", "bbbbb"}), http.StatusCreated)
	e.markReady(t)
	clips := e.transcribeAll(t, p.ID, map[string]string{
		"H1": "Kulit kusam bikin nggak pede?",
		"H2": "Mau glowing dalam seminggu?",
		"B1": "Serum ini bikin kulit cerah.",
	})
	h1, h2, b := clips["H1"], clips["H2"], clips["B1"]

	if res := e.render(t, p.ID); res.Queued != 2 || *res.AIPending != 2 {
		t.Fatalf("render pertama: %+v (ai_pending %d)", res, *res.AIPending)
	}
	e.savePairScore(t, ai.PairSambung, h1, b, "", "batas waktu habis")
	e.savePairScore(t, ai.PairSambung, h2, b, `[]`, "")

	d := e.aiDetail(t, p.ID)
	failed := d.AIPairs[pairID(h1, b)]
	if failed.State != score.StateFailed || !strings.Contains(failed.Note, "batas waktu habis") ||
		!strings.Contains(failed.Note, "Tekan Render") {
		t.Fatalf("pasangan gagal: %+v", failed)
	}

	// Render ulang tanpa perubahan: tidak ada output baru, tetapi baris yang
	// gagal dihapus, worker tetap dibangunkan, dan pasangannya dinilai lagi.
	before := e.waker.n.Load()
	res := e.render(t, p.ID)
	if res.Total != 2 || res.Queued != 0 || *res.AIPending != 1 {
		t.Fatalf("render ulang: %+v (ai_pending %d), ingin total 2, queued 0, ai_pending 1", res, *res.AIPending)
	}
	if e.waker.n.Load() == before {
		t.Fatal("worker harus dibangunkan saat render walau tidak ada output baru")
	}
	saved, err := e.st.ListPairScores(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved[store.PairKey{From: h1.ID, To: b.ID}]; ok {
		t.Fatal("penilaian yang gagal harus dihapus saat render")
	}
	if _, ok := saved[store.PairKey{From: h2.ID, To: b.ID}]; !ok {
		t.Fatal("penilaian yang berhasil tidak boleh ikut dihapus")
	}
	if v := e.aiDetail(t, p.ID).AIPairs[pairID(h1, b)]; v.State != score.StatePending {
		t.Fatalf("setelah render, pasangan yang gagal harus menunggu dinilai lagi: %+v", v)
	}

	// Tanpa AI, render ulang tanpa perubahan tidak membangunkan worker.
	off := newEnv(t, 1<<20)
	q := off.createProject(t)
	wantStatus(t, off.upload(t, q.ID, "hook", [2]string{"h.mp4", "aaa"}), http.StatusCreated)
	wantStatus(t, off.upload(t, q.ID, "body", [2]string{"b.mp4", "bbbb"}), http.StatusCreated)
	off.markReady(t)
	off.render(t, q.ID)
	before = off.waker.n.Load()
	if res := off.render(t, q.ID); res.Queued != 0 || *res.AIPending != 0 {
		t.Fatalf("render ulang tanpa AI: %+v", res)
	}
	if off.waker.n.Load() != before {
		t.Fatal("tanpa AI dan tanpa output baru, worker tidak perlu dibangunkan")
	}
}
