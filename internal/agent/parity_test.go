package agent_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"rangkai/internal/agent"
	"rangkai/internal/ai"
	"rangkai/internal/api"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

const (
	parityScoreVersion = "v-paritas"
	parityRankVersion  = "urutan-paritas"
)

type idleQueue struct{}

func (idleQueue) Wake()                                 {}
func (idleQueue) Paused() string                        { return "" }
func (idleQueue) ScorePaused() string                   { return "" }
func (idleQueue) VisionState(int64, int64) (bool, bool) { return false, false }
func (idleQueue) VisionOff() bool                       { return false }
func (idleQueue) RetryVision(...int64)                  {}

// TestComboParity memastikan urutan dan kecocokan daftar_kombinasi sama
// dengan ai_combos di GET /api/projects/{id} (snapshot.go meniru
// api.aiSummary).
func TestComboParity(t *testing.T) {
	ctx := context.Background()
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Paritas", Width: 1080, Height: 1920, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}

	// Dua hook, dua body, satu CTA → 4 kombinasi.
	for _, seg := range []store.Segment{store.SegmentHook, store.SegmentHook, store.SegmentBody, store.SegmentBody, store.SegmentCTA} {
		c, err := st.CreateClip(ctx, p.ID, seg, string(seg)+".mp4")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.MarkClipUploaded(ctx, c.ID, 100, ""); err != nil {
			t.Fatal(err)
		}
	}
	for {
		c, ok, err := st.ClaimQueuedClip(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if _, err := st.FinishClip(ctx, c.ID, store.ClipMedia{DurationSec: 3, SrcDuration: 3, SrcWidth: 1080, SrcHeight: 1920, SrcFPS: 30, HasAudio: true}); err != nil {
			t.Fatal(err)
		}
	}
	texts := map[string]string{
		"H1": "Kulit kusam bikin nggak pede?",
		"H2": "Tiga hari pakai, ini hasilnya.",
		"B1": "Nah yang tadi aku bilang, serum ini bikin cerah.",
		"B2": "Serum ini mengandung niacinamide lima persen.",
		"C1": "Checkout sekarang di keranjang kuning.",
	}
	if _, err := st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		c, ok, err := st.ClaimTranscript(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if _, err := st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0, End: 1, Text: texts[c.Label]}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetArranged(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListClips(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]store.Clip{}
	for _, c := range list {
		by[c.Label] = c
	}
	id := func(l string) string { return strconv.FormatInt(by[l].ID, 10) }

	// Urutan lanjutan: H1 lebih cocok ke B2, H2 ke B1; body ke CTA.
	entry := func(label, nilai string) string {
		return `{"clip_id":` + id(label) + `,"nilai":"` + nilai + `","kutipan_a":"","kutipan_b":"","alasan":"Uji.","diturunkan":false}`
	}
	results := map[int64]string{
		by["H1"].ID: "[" + entry("B2", "kuat") + "," + entry("B1", "lemah") + "]",
		by["H2"].ID: "[" + entry("B1", "kuat") + "," + entry("B2", "cukup") + "]",
		by["B1"].ID: "[" + entry("C1", "cukup") + "]",
		by["B2"].ID: "[" + entry("C1", "kuat") + "]",
	}
	sum := score.Build(score.Input{PairVersion: parityScoreVersion, RankVersion: parityRankVersion, Clips: list})
	for _, j := range sum.RankJobs {
		res, ok := results[j.From]
		if !ok {
			continue
		}
		if saved, err := st.SaveSlotRank(ctx, store.SlotRank{FromClipID: j.From, InputKey: j.Key, Result: res}); err != nil || !saved {
			t.Fatalf("menyimpan urutan %s: %v %v", j.Label, saved, err)
		}
	}
	pair := func(kind ai.PairKind, a, b, issues string) {
		ca, cb := by[a], by[b]
		if _, err := st.SavePairScore(ctx, store.PairScore{
			FromClipID: ca.ID, ToClipID: cb.ID,
			InputKey: score.Key(parityScoreVersion, kind, score.Text(ca), score.Text(cb)),
			Issues:   issues,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pair(ai.PairSambung, "H1", "B1", `[{"code":"rujukan_hilang","quote_b":"Nah yang tadi aku bilang"}]`)
	pair(ai.PairSambung, "H1", "B2", `[]`)
	pair(ai.PairSambung, "H2", "B2", `[]`)
	pair(ai.PairSambung, "B2", "C1", `[]`)
	pair(ai.PairFakta, "H1", "C1", `[]`)

	// Sisi API.
	h := api.NewHandler(api.Deps{
		Store: st, Tools: media.Tools{Version: "ffmpeg version test"}, Layout: layout,
		Worker: idleQueue{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		LLMEnabled: true, STTEnabled: true,
		ScoreVersion: parityScoreVersion, RankVersion: parityRankVersion,
		AllowedHosts: []string{"example.com"},
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/"+strconv.FormatInt(p.ID, 10), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET proyek: %d %s", rec.Code, rec.Body)
	}
	var view struct {
		AICombos []struct {
			Label string          `json:"label"`
			AI    *score.OutputAI `json:"ai"`
		} `json:"ai_combos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.AICombos) != 4 {
		t.Fatalf("ai_combos %d, ingin 4", len(view.AICombos))
	}

	// Sisi asisten.
	r := agent.New(agent.Deps{
		Store: st, Layout: layout, Queue: idleQueue{},
		ScoreVersion: parityScoreVersion, RankVersion: parityRankVersion, STTEnabled: true,
	})
	text, ok, err := agent.RunToolForTest(ctx, r, p.ID, "daftar_kombinasi", `{}`)
	if err != nil || !ok {
		t.Fatalf("daftar_kombinasi: %v %v", ok, err)
	}
	if !strings.Contains(text, "saran AI") {
		t.Errorf("daftar_kombinasi harus memakai urutan saran AI:\n%s", text)
	}
	lineRe := regexp.MustCompile(`(?m)^(\d+)\. ([HBC0-9-]+) \|(.*)$`)
	lines := lineRe.FindAllStringSubmatch(text, -1)
	if len(lines) != len(view.AICombos) {
		t.Fatalf("baris daftar_kombinasi %d, ai_combos %d:\n%s", len(lines), len(view.AICombos), text)
	}
	sawFit := false
	for i, m := range lines {
		want := view.AICombos[i]
		if m[1] != strconv.Itoa(i+1) || m[2] != want.Label {
			t.Errorf("baris %d: %s %s, ingin %d %s", i, m[1], m[2], i+1, want.Label)
		}
		fit := ""
		if want.AI != nil && want.AI.Kecocokan != nil {
			fit = "kecocokan " + agent.FmtFitForTest(*want.AI.Kecocokan)
			sawFit = true
		}
		if fit != "" && !strings.Contains(m[3], fit) {
			t.Errorf("baris %s tidak memuat %q: %s", want.Label, fit, m[3])
		}
		if fit == "" && strings.Contains(m[3], "kecocokan") {
			t.Errorf("baris %s memuat kecocokan padahal API tidak: %s", want.Label, m[3])
		}
		if want.AI != nil && want.AI.CekDulu != strings.Contains(m[3], "periksa sambungan") {
			t.Errorf("baris %s cek_dulu %v: %s", want.Label, want.AI.CekDulu, m[3])
		}
	}
	if !sawFit {
		t.Errorf("fixture harus menghasilkan kecocokan: %+v", view.AICombos)
	}
}
