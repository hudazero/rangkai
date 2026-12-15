package agent

// Tes regresi: pasangan hasil tool lintas giliran, basis transkrip ulang,
// dan pembulatan frame di potong_klip.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

// transcribeAll menyelesaikan transkrip semua klip yang bisa ditranskrip
// dengan satu baris teks.
func (e *env) transcribeAll(text string) {
	e.t.Helper()
	e.transcribe(subtitle.Segment{Start: 0, End: 1, Text: text})
}

func (e *env) transcribe(segs ...subtitle.Segment) {
	e.t.Helper()
	if _, err := e.st.QueueTranscripts(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	for {
		c, ok, err := e.st.ClaimTranscript(e.ctx)
		if err != nil {
			e.t.Fatal(err)
		}
		if !ok {
			return
		}
		if _, err := e.st.FinishTranscript(e.ctx, c.ID, "id", segs); err != nil {
			e.t.Fatal(err)
		}
	}
}

// callWithID membuat langkah model yang memanggil satu alat dengan id
// tool call tertentu.
func callWithID(id, name, args string) step {
	return func(context.Context, []ai.AgentMessage, []ai.ToolDef) (ai.AgentReply, error) {
		return ai.AgentReply{ToolCalls: []ai.ToolCall{{ID: id, Name: name, Arguments: json.RawMessage(args)}}, FinishReason: "tool_calls"}, nil
	}
}

// toolPairs memetakan argumen tool call ke isi hasil yang dipasangkan
// dengannya di riwayat yang dikirim ke model.
func toolPairs(t *testing.T, msgs []ai.AgentMessage) map[string]string {
	t.Helper()
	out := map[string]string{}
	ids := map[string]bool{}
	for i, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		for j, c := range m.ToolCalls {
			if ids[c.ID] {
				t.Errorf("id tool call %q muncul dua kali di riwayat", c.ID)
			}
			ids[c.ID] = true
			out[string(c.Arguments)] = msgs[i+1+j].Content
		}
	}
	return out
}

// Model memakai ulang id "call_0" di setiap giliran: hasil H1 tidak boleh
// tertukar dengan hasil B1 di riwayat giliran berikutnya.
func TestHistoryReusedCallID(t *testing.T) {
	var got []ai.AgentMessage
	e := newEnv(t, testLimits(),
		callWithID("call_0", "lihat_klip", `{"klip":["H1"]}`), answer("H1 dilihat."),
		callWithID("call_0", "lihat_klip", `{"klip":["B1"]}`), answer("B1 dilihat."),
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			got = msgs
			return ai.AgentReply{Content: "Ringkasan."}, nil
		})
	e.addClip(store.SegmentHook, 10)
	e.addClip(store.SegmentBody, 12)
	for _, txt := range []string{"lihat H1", "lihat B1", "ringkas"} {
		s := e.send(txt)
		e.waitRun(s.Run.ID, store.RunSelesai)
		e.waitIdle()
	}
	if got == nil {
		t.Fatal("permintaan ketiga tidak tercatat")
	}
	checkPairs(t, got[1:])
	pairs := toolPairs(t, got)
	h, b := pairs[`{"klip":["H1"]}`], pairs[`{"klip":["B1"]}`]
	if !strings.Contains(h, "H1") || strings.Contains(h, "B1") {
		t.Errorf("hasil untuk H1 tertukar: %q", h)
	}
	if !strings.Contains(b, "B1") || strings.Contains(b, "H1") {
		t.Errorf("hasil untuk B1 tertukar: %q", b)
	}
}

// Riwayat lama yang sudah terlanjur menyimpan id sama di dua giliran tetap
// dipasangkan per giliran, dan id yang dikirim ke model dibuat unik.
func TestGroupUnitsDuplicateIDs(t *testing.T) {
	e := newEnv(t, testLimits())
	const conv = 1 // tidak ditulis ke database
	r1, r2 := int64(101), int64(102)
	call := func(run *int64, klip string) []store.AgentMessage {
		args := json.RawMessage(`{"klip":["` + klip + `"]}`)
		return []store.AgentMessage{
			{ConversationID: conv, RunID: run, Role: "user", Content: "lihat " + klip},
			{ConversationID: conv, RunID: run, Role: "assistant",
				ToolCalls: []store.AgentToolCall{{ID: "call_0", Name: "lihat_klip", Arguments: args}}},
			{ConversationID: conv, RunID: run, Role: "tool", ToolCallID: "call_0", ToolName: "lihat_klip",
				Content: "hasil " + klip, Summary: "ringkas " + klip, OK: true},
		}
	}
	msgs := append(call(&r1, "H1"), call(&r2, "B1")...)
	tr := &turn{r: e.r, run: store.AgentRun{ID: r2}}
	snap, err := e.r.loadSnapshot(e.ctx, e.pid)
	if err != nil {
		t.Fatal(err)
	}
	var flat []ai.AgentMessage
	for _, u := range tr.groupUnits(snap, msgs) {
		flat = append(flat, u.msgs...)
	}
	checkPairs(t, flat)
	pairs := toolPairs(t, flat)
	if h := pairs[`{"klip":["H1"]}`]; h != "[hasil lama, diringkas] ringkas H1" {
		t.Errorf("hasil giliran lama: %q", h)
	}
	if b := pairs[`{"klip":["B1"]}`]; b != "hasil B1" {
		t.Errorf("hasil giliran berjalan: %q", b)
	}
}

// Transkrip diedit pengguna setelah ulangi_transkrip diusulkan: persetujuan
// tidak boleh membuang editan itu.
func TestRetryTranscriptEditedAfterProposal(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"ulangi_transkrip", `{"klip":"H1"}`}), answer("Oke."))
	h := e.addClip(store.SegmentHook, 10)
	e.transcribeAll("teks asli")
	start := e.send("ulangi transkrip H1")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	effs := e.effects(start.Run.ID)
	if len(effs) != 1 || effs[0].Tool != "ulangi_transkrip" {
		t.Fatalf("usulan: %+v", effs)
	}
	if _, err := e.st.EditTranscript(e.ctx, h.ID, []string{"teks editan pengguna"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
	eff := e.effects(start.Run.ID)[0]
	if eff.Status != store.EffectGagal || !strings.Contains(eff.Result, "berubah sejak usulan dibuat") {
		t.Errorf("usulan: %s %q", eff.Status, eff.Result)
	}
	c, err := e.st.GetClip(e.ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.TranscriptStatus != store.TranscriptDone || !c.TranscriptEdited ||
		len(c.TranscriptSegments) != 1 || c.TranscriptSegments[0].Text != "teks editan pengguna" {
		t.Errorf("editan hilang: status %s edited %v segmen %+v", c.TranscriptStatus, c.TranscriptEdited, c.TranscriptSegments)
	}
}

// ubah_transkrip dan ulangi_transkrip di batch yang sama: ulangi dibuat
// sebelum teks diubah, jadi setelah ubah dijalankan ulangi harus ditolak.
func TestRetryTranscriptAfterEditSameBatch(t *testing.T) {
	e := newEnv(t, testLimits(),
		calls(tc{"ubah_transkrip", `{"klip":"H1","baris":[{"nomor":1,"teks":"teks baru"}]}`}, tc{"ulangi_transkrip", `{"klip":"H1"}`}),
		answer("Oke."))
	h := e.addClip(store.SegmentHook, 10)
	e.transcribeAll("teks asli")
	start := e.send("perbaiki lalu ulangi transkrip H1")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	effs := e.effects(start.Run.ID)
	if len(effs) != 2 || effs[0].Tool != "ubah_transkrip" || effs[1].Tool != "ulangi_transkrip" {
		t.Fatalf("usulan: %+v", effs)
	}
	for _, ef := range effs {
		if _, err := e.r.Answer(e.ctx, e.pid, ef.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
	effs = e.effects(start.Run.ID)
	if effs[0].Status != store.EffectSelesai {
		t.Errorf("ubah_transkrip: %s %q", effs[0].Status, effs[0].Result)
	}
	if effs[1].Status != store.EffectGagal || !strings.Contains(effs[1].Result, "berubah sejak usulan dibuat") {
		t.Errorf("ulangi_transkrip: %s %q", effs[1].Status, effs[1].Result)
	}
	c, err := e.st.GetClip(e.ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.TranscriptStatus != store.TranscriptDone || len(c.TranscriptSegments) != 1 || c.TranscriptSegments[0].Text != "teks baru" {
		t.Errorf("transkrip: status %s segmen %+v", c.TranscriptStatus, c.TranscriptSegments)
	}
}

// Transkrip yang tidak berubah tetap bisa diulang.
func TestRetryTranscriptUnchanged(t *testing.T) {
	e := newEnv(t, testLimits(), calls(tc{"ulangi_transkrip", `{"klip":"H1"}`}), answer("Oke."))
	h := e.addClip(store.SegmentHook, 10)
	e.transcribeAll("teks asli")
	start := e.send("ulangi transkrip H1")
	e.waitRun(start.Run.ID, store.RunMenunggu)
	e.waitIdle()
	effs := e.effects(start.Run.ID)
	if _, err := e.r.Answer(e.ctx, e.pid, effs[0].ID, true); err != nil {
		t.Fatal(err)
	}
	e.waitRun(start.Run.ID, store.RunSelesai)
	e.waitIdle()
	if eff := e.effects(start.Run.ID)[0]; eff.Status != store.EffectSelesai {
		t.Errorf("usulan: %s %q", eff.Status, eff.Result)
	}
	if c, _ := e.st.GetClip(e.ctx, h.ID); c.TranscriptStatus != store.TranscriptQueued {
		t.Errorf("transkrip harus antre ulang, status %s", c.TranscriptStatus)
	}
}

// Durasi klip dibulatkan ke frame (10,02 dtk @30fps → 10,033 dtk): buang_akhir
// 0 tidak boleh ditolak karena ujungnya tampak melewati file asli.
func TestPlanCutFrameRounding(t *testing.T) {
	e := newEnv(t, testLimits())
	h := e.addClip(store.SegmentHook, 10)
	snap, err := e.r.loadSnapshot(e.ctx, e.pid)
	if err != nil {
		t.Fatal(err)
	}
	tcx := &toolCtx{r: e.r, snap: snap, pid: e.pid}
	const src = 10.02
	for _, pl := range []media.Plan{{Start: 0, Duration: src}, {Start: 1, Duration: 9.02}} {
		c := h
		c.SrcDuration = src
		c.DurationSec = pl.OutputDuration(src, 30)
		c.TrimStartSec = pl.Start
		c.TrimEndSec = pl.TrimEnd(src)
		if c.TrimStartSec+c.DurationSec <= src {
			t.Fatalf("prasyarat: durasi %v tidak dibulatkan ke atas", c.DurationSec)
		}
		out, err := planCut(e.ctx, tcx, c, 0.5, 0)
		if err != nil {
			t.Fatalf("plan %+v: buang_awal 0,5 ditolak: %v", pl, err)
		}
		if *out.args.Start != pl.Start+0.5 || *out.args.End != src {
			t.Errorf("plan %+v: jendela %v–%v", pl, *out.args.Start, *out.args.End)
		}
		_, err = planCut(e.ctx, tcx, c, 0, -0.5)
		if err == nil || strings.Contains(err.Error(), "−-") || !strings.Contains(err.Error(), "−0,00") {
			t.Errorf("plan %+v: buang_akhir −0,5: %v", pl, err)
		}
	}
}

// Usulan yang ditutup karena pengguna mengirim pesan baru (replace_pending)
// tidak punya pesan tool: riwayat giliran berikutnya harus memakai hasil
// usulan itu, bukan "langkah terputus" (K7, K20).
func TestHistoryReplacedProposalResult(t *testing.T) {
	var got []ai.AgentMessage
	e := newEnv(t, testLimits(),
		calls(tc{"potong_klip", `{"klip":"H1","buang_awal":1}`}),
		func(_ context.Context, msgs []ai.AgentMessage, _ []ai.ToolDef) (ai.AgentReply, error) {
			got = msgs
			return ai.AgentReply{Content: "Oke."}, nil
		})
	e.addClip(store.SegmentHook, 10)
	first := e.send("potong H1")
	e.waitRun(first.Run.ID, store.RunMenunggu)
	e.waitIdle()
	second, err := e.r.Send(e.ctx, e.pid, "lupakan, ringkas saja", true)
	if err != nil {
		t.Fatalf("Send replace: %v", err)
	}
	e.waitRun(second.Run.ID, store.RunSelesai)
	e.waitIdle()
	if eff := e.effects(first.Run.ID)[0]; eff.Status != store.EffectDibatalkan {
		t.Fatalf("usulan: %s %q", eff.Status, eff.Result)
	}
	if got == nil {
		t.Fatal("permintaan kedua tidak tercatat")
	}
	checkPairs(t, got[1:])
	res := toolPairs(t, got)[`{"klip":"H1","buang_awal":1}`]
	if res != "Dibatalkan karena pengguna mengirim pesan baru." {
		t.Errorf("hasil usulan di riwayat: %q", res)
	}
}
