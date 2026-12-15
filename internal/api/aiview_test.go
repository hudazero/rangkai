package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(projectID)+"/render", e.allBody(t, projectID, false))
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

const testRankVersion = "urutan-test"

// withRanking mengaktifkan penilaian pasangan dan urutan lanjutan.
func withRanking(d *Deps) {
	d.ScoreVersion = testScoreVersion
	d.RankVersion = testRankVersion
}

// projectView adalah bagian GET proyek yang dipakai tes saran dan render
// sebagian.
type projectView struct {
	Outputs []struct {
		ID        int64
		Label     string
		Status    string
		Pick      string
		UpdatedAt string          `json:"updated_at"`
		Stale     bool            `json:"stale"`
		AI        *score.OutputAI `json:"ai"`
	}
	AIRanking   bool             `json:"ai_ranking"`
	AISlots     []score.SlotView `json:"ai_slots"`
	AICombos    []comboJSON      `json:"ai_combos"`
	ComboTotal  int              `json:"combo_total"`
	Arranged    bool             `json:"arranged"`
	AIProgress  *aiProgressJSON  `json:"ai_progress"`
	QueuedCount int              `json:"queued_count"`
	QueuedNext  string           `json:"queued_next"`
}

// arrange menekan "Susun kombinasi" dan memeriksa status response.
func (e *testEnv) arrange(t *testing.T, projectID int64, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(projectID)+"/arrange", "")
	wantStatus(t, rec, want)
	return rec
}

func (e *testEnv) view(t *testing.T, projectID int64) projectView {
	t.Helper()
	rec := e.json(t, http.MethodGet, "/api/projects/"+itoa(projectID), "")
	wantStatus(t, rec, http.StatusOK)
	var v projectView
	decode(t, rec, &v)
	return v
}

// renderFull adalah response render lengkap.
type renderFull struct {
	Total          int
	Combos         int
	Queued         int
	AIPending      int `json:"ai_pending"`
	AIPendingTotal int `json:"ai_pending_total"`
	Removed        int
	KeptStale      int `json:"kept_stale"`
}

// renderBody mengirim POST render dengan body apa adanya dan memeriksa
// status response.
func (e *testEnv) renderBody(t *testing.T, projectID int64, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(projectID)+"/render", body)
	wantStatus(t, rec, want)
	return rec
}

func (e *testEnv) renderKeys(t *testing.T, projectID int64, keys ...string) renderFull {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"combo_keys": keys})
	var res renderFull
	decode(t, e.renderBody(t, projectID, string(b), http.StatusAccepted), &res)
	return res
}

func comboKeys(rows []comboJSON) []string {
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	return keys
}

func TestGetProjectCombosBeforeRender(t *testing.T) {
	e := newEnv(t, 1<<20, withRanking)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}, [2]string{"b2.mp4", "b22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "c1"}), http.StatusCreated)
	e.markReady(t)

	rec := e.json(t, http.MethodGet, "/api/projects/"+itoa(p.ID), "")
	wantStatus(t, rec, http.StatusOK)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["outputs"]) != "[]" {
		t.Fatalf("outputs = %s, ingin []", raw["outputs"])
	}

	// Belum disusun: kombinasi tampil dalam urutan Generate tanpa penilaian
	// AI (ai null, ai_slots [], ai_progress null).
	if string(raw["arranged"]) != "false" || string(raw["ai_progress"]) != "null" || string(raw["ai_slots"]) != "[]" ||
		string(raw["queued_count"]) != "0" || string(raw["queued_next"]) != `""` {
		t.Fatalf("belum disusun: arranged %s, ai_progress %s, ai_slots %s, queued %s/%s",
			raw["arranged"], raw["ai_progress"], raw["ai_slots"], raw["queued_count"], raw["queued_next"])
	}
	v := e.view(t, p.ID)
	if len(v.AICombos) != 4 || v.AICombos[0].Label != "H1-B1-C1" || v.AICombos[3].Label != "H2-B2-C1" {
		t.Fatalf("urutan sebelum disusun: %+v", v.AICombos)
	}
	for _, c := range v.AICombos {
		if c.AI != nil {
			t.Fatalf("kombinasi %s dinilai sebelum disusun: %+v", c.Label, c.AI)
		}
	}

	e.arrange(t, p.ID, http.StatusOK)
	v = e.view(t, p.ID)
	if !v.AIRanking || v.ComboTotal != 4 || len(v.AICombos) != 4 || !v.Arranged {
		t.Fatalf("ai_ranking %v, combo_total %d, ai_combos %d, arranged %v; ingin true, 4, 4, true",
			v.AIRanking, v.ComboTotal, len(v.AICombos), v.Arranged)
	}
	for _, c := range v.AICombos {
		if c.AI == nil || c.OutputID != nil || c.OutputStatus != "" || c.OutputSubtitles || len(c.ClipIDs) != 3 {
			t.Fatalf("baris kombinasi sebelum render: %+v", c)
		}
	}
	// Pasangan: 4 hook→body, 2 body→CTA, 2 hook…CTA; slot: 2 hook + 2 body.
	// STT mati sehingga klip tanpa transkrip tidak bisa dinilai; itu sudah
	// final, jadi dihitung selesai.
	if v.AIProgress == nil || v.AIProgress.Total != 12 || v.AIProgress.Done != 12 {
		t.Fatalf("ai_progress = %+v, ingin 12/12", v.AIProgress)
	}
	// Dua slot hook (lanjut ke body) dan dua slot body (lanjut ke CTA).
	if len(v.AISlots) != 4 {
		t.Fatalf("ai_slots = %+v, ingin 4 slot", v.AISlots)
	}

	// AI mati: kombinasi tetap dikirim dalam urutan Generate, ai null,
	// ai_slots [].
	off := newEnv(t, 1<<20)
	q := off.createProject(t)
	wantStatus(t, off.upload(t, q.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	wantStatus(t, off.upload(t, q.ID, "body", [2]string{"b1.mp4", "b1"}), http.StatusCreated)
	off.markReady(t)
	rec = off.json(t, http.MethodGet, "/api/projects/"+itoa(q.ID), "")
	wantStatus(t, rec, http.StatusOK)
	raw = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["ai_slots"]) != "[]" || string(raw["ai_ranking"]) != "false" || string(raw["combo_total"]) != "2" {
		t.Fatalf("AI mati: ai_slots %s, ai_ranking %s, combo_total %s", raw["ai_slots"], raw["ai_ranking"], raw["combo_total"])
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw["ai_combos"], &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || string(rows[0]["ai"]) != "null" || string(rows[0]["label"]) != `"H1-B1"` ||
		string(rows[1]["label"]) != `"H2-B1"` || string(rows[0]["output_id"]) != "null" {
		t.Fatalf("ai_combos saat AI mati: %v", rows)
	}
}

// readyClip membuat klip siap sintetis untuk tes fungsi bantu.
func readyClip(id int64, seg store.Segment, label string) store.Clip {
	return store.Clip{ID: id, Segment: seg, Label: label, Status: store.ClipReady}
}

func TestComboViewLimit(t *testing.T) {
	var clips []store.Clip
	id := int64(1)
	for i := range 15 {
		clips = append(clips, readyClip(id, store.SegmentHook, "H"+itoa(int64(i+1))))
		id++
	}
	for i := range 14 {
		clips = append(clips, readyClip(id, store.SegmentBody, "B"+itoa(int64(i+1))))
		id++
	}
	outputs := []store.Output{{ID: 7, ComboKey: "1-16-0", Status: store.OutputDone, Subtitles: true}}
	rows, total := comboView(clips, outputs, nil)
	if total != 210 || len(rows) != maxComboView {
		t.Fatalf("total %d, baris %d; ingin 210 dan %d", total, len(rows), maxComboView)
	}
	first := rows[0]
	if first.Key != "1-16-0" || first.Label != "H1-B1" || first.OutputID == nil || *first.OutputID != 7 ||
		first.OutputStatus != store.OutputDone || !first.OutputSubtitles || first.AI != nil {
		t.Fatalf("baris pertama: %+v", first)
	}
	if rows[1].OutputID != nil || rows[1].OutputStatus != "" {
		t.Fatalf("baris tanpa output: %+v", rows[1])
	}

	// Kurang dari dua segmen: tidak ada kombinasi, tetapi tetap array.
	rows, total = comboView(clips[:15], nil, nil)
	if total != 0 || rows == nil || len(rows) != 0 {
		t.Fatalf("satu segmen: %v %d", rows, total)
	}
}

func TestAIPendingSelected(t *testing.T) {
	e := newEnv(t, 1<<20, withRanking)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}, [2]string{"b2.mp4", "b22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", "c1"}), http.StatusCreated)
	e.markReady(t)
	e.transcribeAll(t, p.ID, map[string]string{
		"H1": "Kulit kusam bikin nggak pede?",
		"H2": "Mau glowing dalam seminggu?",
		"B1": "Serum ini bikin kulit cerah.",
		"B2": "Teksturnya ringan dan cepat meresap.",
		"C1": "Checkout sekarang di keranjang kuning.",
	})
	e.arrange(t, p.ID, http.StatusOK)
	v := e.view(t, p.ID)
	if v.AIProgress == nil || *v.AIProgress != (aiProgressJSON{Done: 0, Total: 12}) {
		t.Fatalf("ai_progress sebelum dinilai = %+v, ingin 0/12", v.AIProgress)
	}
	var key string
	for _, c := range v.AICombos {
		if c.Label == "H1-B1-C1" {
			key = c.Key
		}
	}
	if key == "" {
		t.Fatalf("kombinasi H1-B1-C1 tidak ada: %v", comboKeys(v.AICombos))
	}

	// Satu kombinasi: 3 pasangan (H1→B1, B1→C1, H1…C1) + slot H1 dan B1.
	// Semua job proyek: 8 pasangan + 4 slot.
	res := e.renderKeys(t, p.ID, key)
	if res.Total != 1 || res.Combos != 4 || res.Queued != 1 || res.AIPending != 5 || res.AIPendingTotal != 12 {
		t.Fatalf("render satu kombinasi: %+v, ingin total 1, combos 4, queued 1, ai_pending 5, total 12", res)
	}

	var all renderFull
	decode(t, e.renderBody(t, p.ID, e.allBody(t, p.ID, false), http.StatusAccepted), &all)
	if all.Total != 4 || all.AIPending != 12 || all.AIPendingTotal != 12 {
		t.Fatalf("render semua: %+v, ingin total 4 dan ai_pending = ai_pending_total = 12", all)
	}

	// Satu pasangan dan satu slot punya hasil: done naik menjadi 2.
	clips := map[string]store.Clip{}
	list, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		clips[c.Label] = c
	}
	e.savePairScore(t, ai.PairSambung, clips["H1"], clips["B1"], `[]`, "")
	sum := score.Build(score.Input{PairVersion: testScoreVersion, RankVersion: testRankVersion, Clips: list})
	for _, j := range sum.RankJobs {
		if j.From != clips["B1"].ID {
			continue
		}
		res := `[{"clip_id":` + itoa(clips["C1"].ID) + `,"nilai":"cukup","kutipan_a":"","kutipan_b":"","alasan":"Wajar.","diturunkan":false}]`
		if saved, err := e.st.SaveSlotRank(context.Background(), store.SlotRank{FromClipID: j.From, InputKey: j.Key, Result: res}); err != nil || !saved {
			t.Fatalf("menyimpan urutan: saved=%v err=%v", saved, err)
		}
	}
	if v := e.view(t, p.ID); v.AIProgress == nil || *v.AIProgress != (aiProgressJSON{Done: 2, Total: 12}) {
		t.Fatalf("ai_progress setelah dua hasil = %+v, ingin 2/12", v.AIProgress)
	}

	// Fungsi bantu tanpa AI selalu nol.
	if s, n := aiPending(nil, nil, nil); s != 0 || n != 0 {
		t.Fatalf("aiPending(nil) = %d, %d", s, n)
	}
}

func TestGetProjectKecocokan(t *testing.T) {
	e := newEnv(t, 1<<20, withRanking)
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
	e.render(t, p.ID)

	// Kunci slot dihitung oleh score.Build, persis seperti worker.
	list, err := e.st.ListClips(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	sum := score.Build(score.Input{PairVersion: testScoreVersion, RankVersion: testRankVersion, Clips: list})
	if len(sum.RankJobs) != 2 {
		t.Fatalf("ingin 2 job urutan, dapat %+v", sum.RankJobs)
	}
	results := map[int64]string{
		h.ID: `[{"clip_id":` + itoa(b.ID) + `,"nilai":"kuat","kutipan_a":"","kutipan_b":"","alasan":"Langsung menjawab.","diturunkan":false}]`,
		b.ID: `[{"clip_id":` + itoa(c.ID) + `,"nilai":"cukup","kutipan_a":"","kutipan_b":"","alasan":"Wajar.","diturunkan":false}]`,
	}
	for _, j := range sum.RankJobs {
		saved, err := e.st.SaveSlotRank(context.Background(), store.SlotRank{FromClipID: j.From, InputKey: j.Key, Result: results[j.From]})
		if err != nil || !saved {
			t.Fatalf("menyimpan urutan %s: saved=%v err=%v", j.Label, saved, err)
		}
	}
	// Urutan bilang kuat, tetapi pasangan H1→B1 punya masalah: cek_dulu.
	e.savePairScore(t, ai.PairSambung, h, b, `[{"code":"rujukan_hilang","quote_b":"Nah yang tadi aku bilang"}]`, "")
	e.savePairScore(t, ai.PairSambung, b, c, `[]`, "")
	e.savePairScore(t, ai.PairFakta, h, c, `[]`, "")

	v := e.view(t, p.ID)
	if len(v.Outputs) != 1 {
		t.Fatalf("output: %+v", v.Outputs)
	}
	o := v.Outputs[0]
	if o.Stale || o.AI == nil || o.AI.Kecocokan == nil || *o.AI.Kecocokan != 0.5 || !o.AI.CekDulu ||
		o.AI.State != score.StateUnsure {
		t.Fatalf("ai output: stale %v, %+v; ingin kecocokan 0.5 dan cek_dulu", o.Stale, o.AI)
	}
	if len(v.AICombos) != 1 || v.AICombos[0].OutputID == nil || *v.AICombos[0].OutputID != o.ID ||
		v.AICombos[0].AI == nil || *v.AICombos[0].AI.Kecocokan != 0.5 {
		t.Fatalf("ai_combos: %+v", v.AICombos)
	}
	var hookSlot *score.SlotView
	for i := range v.AISlots {
		if v.AISlots[i].ClipID == h.ID {
			hookSlot = &v.AISlots[i]
		}
	}
	if hookSlot == nil || hookSlot.State != score.StateRanked || len(hookSlot.Items) != 1 ||
		hookSlot.Items[0].Label != "B1" || !hookSlot.Items[0].Konflik {
		t.Fatalf("slot H1: %+v", hookSlot)
	}
}

func TestStaleVsReprocessedAndDuplicate(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withScoring)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}), http.StatusCreated)
	e.markReady(t)
	e.render(t, p.ID)

	// Klip ditandai duplikat: output H2-B1 tidak usang (kliknya masih ada)
	// tetapi tidak dinilai lagi (ai null) dan kombinasinya hilang dari saran.
	clips, err := e.st.ListClips(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	byLabel := map[string]store.Clip{}
	for _, c := range clips {
		byLabel[c.Label] = c
	}
	if err := e.st.SetDuplicates(ctx, p.ID, map[int64]int64{byLabel["H2"].ID: byLabel["H1"].ID}); err != nil {
		t.Fatal(err)
	}
	v := e.view(t, p.ID)
	if len(v.Outputs) != 2 || v.ComboTotal != 1 || len(v.AICombos) != 1 || v.AICombos[0].Label != "H1-B1" {
		t.Fatalf("setelah duplikat: outputs %d, combo_total %d, ai_combos %+v", len(v.Outputs), v.ComboTotal, v.AICombos)
	}
	for _, o := range v.Outputs {
		if o.Stale {
			t.Fatalf("output %s tidak boleh usang: %+v", o.Label, o)
		}
		if (o.Label == "H2-B1") != (o.AI == nil) {
			t.Fatalf("output %s: ai %+v; hanya H2-B1 yang ai null", o.Label, o.AI)
		}
	}

	// Semua klip dinormalisasi ulang (status queued): output tidak usang dan
	// kombinasinya tetap disarankan dengan state pending.
	if _, err := e.st.IgnoreDuplicate(ctx, byLabel["H2"].ID); err != nil {
		t.Fatal(err)
	}
	if n, _, err := e.st.RequeueStaleClips(ctx, 1); err != nil || n != 3 {
		t.Fatalf("mengantrikan ulang klip: n=%d err=%v", n, err)
	}
	v = e.view(t, p.ID)
	if len(v.Outputs) != 2 || v.ComboTotal != 2 {
		t.Fatalf("setelah diproses ulang: outputs %d, combo_total %d", len(v.Outputs), v.ComboTotal)
	}
	for _, o := range v.Outputs {
		if o.Stale || o.AI == nil || o.AI.State != score.StatePending {
			t.Fatalf("output %s saat klip diproses ulang: stale %v, ai %+v", o.Label, o.Stale, o.AI)
		}
	}
	for _, c := range v.AICombos {
		if c.AI == nil || c.AI.State != score.StatePending || c.OutputID == nil {
			t.Fatalf("kombinasi %s saat klip diproses ulang: %+v", c.Label, c)
		}
	}
}

func TestArrange(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withRanking)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/999/arrange", ""), http.StatusNotFound)
	wantStatus(t, e.json(t, http.MethodPost, "/api/projects/abc/arrange", ""), http.StatusBadRequest)

	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	e.markReady(t)

	// Hanya satu bagian terisi: belum ada kombinasi.
	rec := e.arrange(t, p.ID, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "Belum ada kombinasi.") {
		t.Fatalf("pesan 409: %s", rec.Body)
	}
	if got, _ := e.st.GetProject(ctx, p.ID); got.ArrangedAt != nil {
		t.Fatal("409 tidak boleh menandai proyek tersusun")
	}

	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}), http.StatusCreated)
	e.markReady(t)
	wakes := e.waker.n.Load()
	var res map[string]bool
	decode(t, e.arrange(t, p.ID, http.StatusOK), &res)
	// STT/LLM mati di env uji: ai false walau ScoreVersion terisi.
	if !res["arranged"] || res["ai"] {
		t.Fatalf("response susun: %v", res)
	}
	if e.waker.n.Load() != wakes+1 {
		t.Fatal("susun harus membangunkan worker")
	}
	first, err := e.st.GetProject(ctx, p.ID)
	if err != nil || first.ArrangedAt == nil {
		t.Fatalf("arranged_at kosong: %+v, err %v", first, err)
	}
	// Idempoten: waktu susun pertama dipertahankan.
	e.arrange(t, p.ID, http.StatusOK)
	if again, _ := e.st.GetProject(ctx, p.ID); again.ArrangedAt == nil || *again.ArrangedAt != *first.ArrangedAt {
		t.Fatalf("arranged_at berubah: %v → %v", *first.ArrangedAt, again.ArrangedAt)
	}
	if v := e.view(t, p.ID); !v.Arranged || v.AIProgress == nil || len(v.AISlots) == 0 {
		t.Fatalf("GET setelah susun: arranged %v, ai_progress %+v, ai_slots %d", v.Arranged, v.AIProgress, len(v.AISlots))
	}

	// LLM dan STT hidup: ai true.
	on := newEnv(t, 1<<20, withRanking, func(d *Deps) { d.LLMEnabled, d.STTEnabled = true, true })
	q := on.createProject(t)
	wantStatus(t, on.upload(t, q.ID, "hook", [2]string{"h1.mp4", "a1"}), http.StatusCreated)
	wantStatus(t, on.upload(t, q.ID, "cta", [2]string{"c1.mp4", "c1"}), http.StatusCreated)
	on.markReady(t)
	res = nil
	decode(t, on.arrange(t, q.ID, http.StatusOK), &res)
	if !res["arranged"] || !res["ai"] {
		t.Fatalf("response susun dengan AI: %v", res)
	}
}

func TestRenderArrangesAndKeepsOrder(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "a1"}, [2]string{"h2.mp4", "a22"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "b1"}, [2]string{"b2.mp4", "b22"}), http.StatusCreated)
	e.markReady(t)

	v := e.view(t, p.ID)
	if v.Arranged || v.AIProgress != nil {
		t.Fatalf("sebelum render: arranged %v, ai_progress %+v", v.Arranged, v.AIProgress)
	}
	byLabel := map[string]string{}
	for _, c := range v.AICombos {
		byLabel[c.Label] = c.Key
	}

	// Urutan kiriman (urutan saran di UI) adalah urutan render; key ganda
	// diabaikan.
	res := e.renderKeys(t, p.ID, byLabel["H2-B2"], byLabel["H1-B1"], byLabel["H2-B2"], byLabel["H2-B1"])
	if res.Total != 3 || res.Queued != 3 {
		t.Fatalf("render: %+v, ingin total 3 dan queued 3", res)
	}
	if got, err := e.st.GetProject(ctx, p.ID); err != nil || got.ArrangedAt == nil {
		t.Fatalf("render harus menandai proyek tersusun: %+v, err %v", got, err)
	}
	v = e.view(t, p.ID)
	if !v.Arranged || v.QueuedCount != 3 || v.QueuedNext != "H2-B2" {
		t.Fatalf("GET setelah render: arranged %v, queued %d, berikutnya %q", v.Arranged, v.QueuedCount, v.QueuedNext)
	}
	// AI mati: ai_progress tetap null walau sudah disusun.
	if v.AIProgress != nil {
		t.Fatalf("ai_progress saat AI mati: %+v", v.AIProgress)
	}

	// Render berikutnya masuk antrian setelah yang lama.
	e.renderKeys(t, p.ID, byLabel["H1-B2"])
	var claimed []string
	for {
		o, ok, err := e.st.ClaimQueuedOutput(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		claimed = append(claimed, o.Label)
	}
	if want := []string{"H2-B2", "H1-B1", "H2-B1", "H1-B2"}; !slices.Equal(claimed, want) {
		t.Fatalf("urutan antrian %v, ingin %v", claimed, want)
	}
}

func TestComboTimeline(t *testing.T) {
	h, b, c := readyClip(1, store.SegmentHook, "H1"), readyClip(2, store.SegmentBody, "B1"), readyClip(3, store.SegmentCTA, "C1")
	h.DurationSec, b.DurationSec, c.DurationSec = 1.5, 2.25, 3
	clips := []store.Clip{h, b, c}

	// Tanpa Summary: segments terisi, cuts tanpa nilai.
	rows, _ := comboView(clips, nil, nil)
	if len(rows) != 1 {
		t.Fatalf("baris: %+v", rows)
	}
	r := rows[0]
	wantSegs := []segmentJSON{
		{ClipID: 1, Label: "H1", Segment: store.SegmentHook, Start: 0, Duration: 1.5},
		{ClipID: 2, Label: "B1", Segment: store.SegmentBody, Start: 1.5, Duration: 2.25},
		{ClipID: 3, Label: "C1", Segment: store.SegmentCTA, Start: 3.75, Duration: 3},
	}
	if !slices.Equal(r.Segments, wantSegs) || len(r.Cuts) != 2 || r.Cuts[0].At != 1.5 || r.Cuts[1].At != 3.75 ||
		r.Cuts[0].Nilai != nil || r.Cuts[1].Alasan != nil {
		t.Fatalf("timeline: %+v / %+v", r.Segments, r.Cuts)
	}

	// Slot H1 sudah diurutkan: sambungan pertama membawa nilainya, yang
	// kedua (slot B1 pending) tetap null.
	sum := &score.Summary{
		Combos: map[string]score.OutputAI{},
		Slots: []score.SlotView{
			{ClipID: 1, State: score.StateRanked, Items: []score.SlotItem{
				{RankEntry: score.RankEntry{ClipID: 2, Nilai: score.NilaiKuat, Alasan: "Langsung menjawab."}, Label: "B1"},
			}},
			{ClipID: 2, State: score.StatePending},
		},
	}
	rows, _ = comboView(clips, nil, sum)
	cuts := rows[0].Cuts
	if cuts[0].Nilai == nil || *cuts[0].Nilai != score.NilaiKuat || *cuts[0].Alasan != "Langsung menjawab." || cuts[1].Nilai != nil {
		t.Fatalf("cuts: %+v", cuts)
	}

	// Ada klip yang belum siap: segments dan cuts null.
	b.Status = store.ClipProcessing
	rows, _ = comboView([]store.Clip{h, b, c}, nil, nil)
	raw, _ := json.Marshal(rows[0])
	if !strings.Contains(string(raw), `"segments":null`) || !strings.Contains(string(raw), `"cuts":null`) {
		t.Fatalf("klip belum siap: %s", raw)
	}
}

func TestAIProgressHelper(t *testing.T) {
	if aiProgress(nil) != nil {
		t.Fatal("aiProgress(nil) harus nil")
	}
	sum := &score.Summary{
		Pairs: map[string]score.PairView{
			"1-2": {State: score.StateGood}, "2-3": {State: score.StatePending}, "1-3": {State: score.StateFailed},
		},
		Slots: []score.SlotView{{State: score.StateRanked}, {State: score.StatePending}},
	}
	if got := aiProgress(sum); got == nil || *got != (aiProgressJSON{Done: 3, Total: 5}) {
		t.Fatalf("aiProgress = %+v, ingin 3/5", got)
	}
}
