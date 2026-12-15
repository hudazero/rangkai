package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	"rangkai/internal/agent"
	"rangkai/internal/ai"
	"rangkai/internal/combo"
	"rangkai/internal/store"
)

// withSTT mengaktifkan transkrip (subtitle otomatis) pada server uji.
func withSTT(d *Deps) { d.STTEnabled = true }

// readyCombos membuat proyek dengan hooks klip Hook, satu Body, dan satu
// CTA yang sudah siap. Mengembalikan id proyek dan kombinasinya dalam
// urutan combo.Generate (urutan yang sama dengan RenderService).
func (e *testEnv) readyCombos(t *testing.T, hooks int) (int64, []combo.Combo) {
	t.Helper()
	p := e.createProject(t)
	var files [][2]string
	for i := 1; i <= hooks; i++ {
		files = append(files, [2]string{fmt.Sprintf("h%d.mp4", i), fmt.Sprintf("hook-%d-%d", p.ID, i)})
	}
	wantStatus(t, e.upload(t, p.ID, "hook", files...), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", fmt.Sprintf("body-%d", p.ID)}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "cta", [2]string{"c1.mp4", fmt.Sprintf("cta-%d", p.ID)}), http.StatusCreated)
	e.markReady(t)
	return p.ID, e.projectCombos(t, p.ID, true)
}

// projectCombos menghitung kombinasi proyek dari klipnya; withCTA=false
// membuang CTA (kombinasi Hook + Body yang sudah basi bila proyek punya CTA).
func (e *testEnv) projectCombos(t *testing.T, projectID int64, withCTA bool) []combo.Combo {
	t.Helper()
	clips, err := e.st.ListClips(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	buckets := map[store.Segment][]combo.Item{}
	for _, c := range clips {
		buckets[c.Segment] = append(buckets[c.Segment], combo.Item{ID: c.ID, Label: c.Label})
	}
	if !withCTA {
		return combo.Generate(buckets[store.SegmentHook], buckets[store.SegmentBody], nil)
	}
	return combo.Generate(buckets[store.SegmentHook], buckets[store.SegmentBody], buckets[store.SegmentCTA])
}

func (e *testEnv) allKeys(t *testing.T, projectID int64) []string {
	t.Helper()
	return keysOf(e.projectCombos(t, projectID, true))
}

func keysOf(combos []combo.Combo) []string {
	keys := make([]string, len(combos))
	for i, c := range combos {
		keys[i] = c.Key()
	}
	return keys
}

func (e *testEnv) allBody(t *testing.T, projectID int64, subtitles bool) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"combo_keys": e.allKeys(t, projectID), "subtitles": subtitles})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// renderMix adalah proyek uji dengan output campuran.
type renderMix struct {
	pid     int64
	combos  []combo.Combo // H1..H4 × B1 × C1
	keptID  int64         // output basi yang ditandai simpan
	staleID int64         // output basi biasa (dihapus saat render)
}

// renderMix menyiapkan: combos[0] selesai tanpa subtitle, combos[1]
// selesai bersubtitle, combos[2] gagal, combos[3] belum ada, ditambah dua
// output Hook + Body yang basi (CTA sudah ada), satu ditandai simpan.
func (e *testEnv) renderMix(t *testing.T) renderMix {
	t.Helper()
	ctx := context.Background()
	pid, combos := e.readyCombos(t, 4)
	if len(combos) != 4 {
		t.Fatalf("kombinasi = %d, ingin 4", len(combos))
	}
	stale := e.projectCombos(t, pid, false)[:2]

	basis, err := e.st.NextQueuePos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	add := func(i int, c combo.Combo, subtitles bool) {
		t.Helper()
		if _, err := e.st.UpsertOutput(ctx, store.NewOutput{
			ProjectID: pid, HookClipID: itemID(c.Hook), BodyClipID: itemID(c.Body), CTAClipID: itemID(c.CTA),
			ComboKey: c.Key(), Label: c.Label(), Subtitles: subtitles, QueuePos: basis + int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(0, combos[0], false)
	add(1, combos[1], true)
	add(2, combos[2], false)
	add(3, stale[0], false)
	add(4, stale[1], false)

	// Worker palsu: combos[2] gagal, sisanya selesai.
	claimed := 0
	for {
		o, ok, err := e.st.ClaimQueuedOutput(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		claimed++
		if o.ComboKey == combos[2].Key() {
			if err := e.st.FailOutput(ctx, o.ID, o.Rev, "ffmpeg gagal"); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if _, err := e.st.FinishOutput(ctx, o.ID, o.Rev, 2, 100); err != nil {
			t.Fatal(err)
		}
	}
	if claimed != 5 {
		t.Fatalf("output diambil worker = %d, ingin 5", claimed)
	}

	m := renderMix{pid: pid, combos: combos}
	outs, err := e.st.ListOutputs(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outs {
		switch o.ComboKey {
		case stale[0].Key():
			m.keptID = o.ID
		case stale[1].Key():
			m.staleID = o.ID
		}
	}
	if m.keptID == 0 || m.staleID == 0 {
		t.Fatalf("output basi tidak ditemukan: %+v", outs)
	}
	if _, err := e.st.SetPicks(ctx, pid, []int64{m.keptID}, store.PickKeep); err != nil {
		t.Fatal(err)
	}
	return m
}

// outSnap adalah bagian output yang tidak boleh berubah oleh dry-run.
type outSnap struct {
	Key, Status, Pick, UpdatedAt string
	Rev, QueuePos                int64
	Subtitles                    bool
}

func (e *testEnv) outputSnap(t *testing.T, projectID int64) map[int64]outSnap {
	t.Helper()
	outs, err := e.st.ListOutputs(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	m := make(map[int64]outSnap, len(outs))
	for _, o := range outs {
		m[o.ID] = outSnap{Key: o.ComboKey, Status: o.Status, Pick: o.Pick, UpdatedAt: o.UpdatedAt,
			Rev: o.Rev, QueuePos: o.QueuePos, Subtitles: o.Subtitles}
	}
	return m
}

func (e *testEnv) transcriptSnap(t *testing.T, projectID int64) map[int64]string {
	t.Helper()
	clips, err := e.st.ListClips(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	m := make(map[int64]string, len(clips))
	for _, c := range clips {
		m[c.ID] = c.TranscriptStatus
	}
	return m
}

func (e *testEnv) arrangedAt(t *testing.T, projectID int64) *string {
	t.Helper()
	p, err := e.st.GetProject(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return p.ArrangedAt
}

// drainQueue mengambil semua output antrian (seperti worker) dan
// mengembalikan combo_key-nya sesuai urutan ambil.
func (e *testEnv) drainQueue(t *testing.T) []string {
	t.Helper()
	var keys []string
	for {
		o, ok, err := e.st.ClaimQueuedOutput(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return keys
		}
		keys = append(keys, o.ComboKey)
	}
}

func TestRenderDryRunWritesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withSTT, withScoring)
	m := e.renderMix(t)
	// Penilaian yang gagal hanya dihapus oleh render sungguhan.
	byLabel := e.transcribeAll(t, m.pid, map[string]string{
		"H1": "Kulit kusam?", "H2": "Mau glowing?", "H3": "Jerawat lagi?", "H4": "Capek dandan?",
		"B1": "Serum ini bikin kulit cerah.", "C1": "Checkout sekarang.",
	})
	e.savePairScore(t, ai.PairSambung, byLabel["H1"], byLabel["B1"], "", "batas waktu habis")

	before := e.outputSnap(t, m.pid)
	trBefore := e.transcriptSnap(t, m.pid)
	wakes := e.waker.n.Load()
	pairsBefore, err := e.st.ListPairScores(ctx, m.pid)
	if err != nil {
		t.Fatal(err)
	}

	for _, subs := range []bool{false, true} {
		all, err := e.srv.render.RenderCombos(ctx, m.pid, agent.RenderRequest{Keys: keysOf(m.combos), Subtitles: subs, DryRun: true})
		if err != nil {
			t.Fatalf("dry-run semua (subtitle %v): %v", subs, err)
		}
		if all.Total != 4 || all.Queued != 3 || all.Rerender != 2 || all.Existing != 1 ||
			all.Removed != 1 || all.KeptStale != 1 || all.Combos != 4 {
			t.Errorf("dry-run semua (subtitle %v) = %+v", subs, all)
		}
		// Sebagian: urutan dan hitungan hanya untuk key terpilih; output
		// basi tetap dihitung (sama dengan tombol Render).
		sub, err := e.srv.render.RenderCombos(ctx, m.pid, agent.RenderRequest{
			Keys: []string{m.combos[3].Key(), m.combos[2].Key()}, Subtitles: subs, DryRun: true,
		})
		if err != nil {
			t.Fatalf("dry-run key (subtitle %v): %v", subs, err)
		}
		if sub.Total != 2 || sub.Queued != 2 || sub.Rerender != 1 || sub.Existing != 0 ||
			sub.Removed != 1 || sub.KeptStale != 1 || sub.Combos != 4 {
			t.Errorf("dry-run key (subtitle %v) = %+v", subs, sub)
		}
	}

	if after := e.outputSnap(t, m.pid); !reflect.DeepEqual(before, after) {
		t.Errorf("dry-run mengubah output:\nsebelum %+v\nsesudah %+v", before, after)
	}
	if after := e.transcriptSnap(t, m.pid); !reflect.DeepEqual(trBefore, after) {
		t.Errorf("dry-run mengubah status transkrip: %v → %v", trBefore, after)
	}
	if at := e.arrangedAt(t, m.pid); at != nil {
		t.Errorf("dry-run menandai proyek tersusun: %s", *at)
	}
	if got := e.waker.n.Load(); got != wakes {
		t.Errorf("dry-run membangunkan worker (%d → %d)", wakes, got)
	}
	pairsAfter, err := e.st.ListPairScores(ctx, m.pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(pairsBefore) != 1 || !reflect.DeepEqual(pairsBefore, pairsAfter) {
		t.Errorf("dry-run mengubah penilaian AI: %d → %d", len(pairsBefore), len(pairsAfter))
	}
}

func TestRenderDryMatchesReal(t *testing.T) {
	cases := []struct {
		name string
		opts []func(*Deps)
		subs bool
		hash bool
	}{
		{"tanpa subtitle", []func(*Deps){withSTT}, false, false},
		{"subtitle", []func(*Deps){withSTT}, true, false},
		{"penilaian AI", []func(*Deps){withSTT, withScoring}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			e := newEnv(t, 1<<20, tc.opts...)
			m := e.renderMix(t)
			req := agent.RenderRequest{Keys: keysOf(m.combos), Subtitles: tc.subs}

			dryReq := req
			dryReq.DryRun = true
			dry, err := e.srv.render.RenderCombos(ctx, m.pid, dryReq)
			if err != nil {
				t.Fatal(err)
			}
			if tc.hash != (dry.OrderHash != "") || (tc.hash && len(dry.OrderHash) != 16) {
				t.Errorf("order_hash = %q (penilaian AI %v)", dry.OrderHash, tc.hash)
			}
			want := agent.RenderOutcome{Total: 4, Combos: 4, Queued: 3, Existing: 1, Removed: 1, KeptStale: 1,
				Rerender: 2, OrderHash: dry.OrderHash}
			if dry != want {
				t.Errorf("dry-run = %+v, ingin %+v", dry, want)
			}

			wakes := e.waker.n.Load()
			res, err := e.srv.render.RenderCombos(ctx, m.pid, req)
			if err != nil {
				t.Fatal(err)
			}
			if res != dry {
				t.Errorf("render = %+v, dry-run = %+v; harus sama", res, dry)
			}
			if e.waker.n.Load() == wakes {
				t.Error("render tidak membangunkan worker")
			}
			if e.arrangedAt(t, m.pid) == nil {
				t.Error("render harus menandai proyek tersusun")
			}

			snap := e.outputSnap(t, m.pid)
			if _, ok := snap[m.staleID]; ok {
				t.Error("output basi yang tidak disimpan harus dihapus")
			}
			if _, ok := snap[m.keptID]; !ok {
				t.Error("output basi yang disimpan tidak boleh dihapus")
			}
			statuses := map[string]int{}
			for id, o := range snap {
				if id == m.keptID {
					continue
				}
				statuses[o.Status]++
				if o.Subtitles != tc.subs {
					t.Errorf("output %d subtitle %v, ingin %v", id, o.Subtitles, tc.subs)
				}
			}
			if statuses[store.OutputQueued] != 3 || statuses[store.OutputDone] != 1 || len(snap) != 5 {
				t.Errorf("status output sesudah render: %v (total %d)", statuses, len(snap))
			}
			if tc.subs {
				queued := 0
				for _, s := range e.transcriptSnap(t, m.pid) {
					if s == store.TranscriptQueued {
						queued++
					}
				}
				if queued == 0 {
					t.Error("render bersubtitle harus mengantrikan transkrip yang belum ada")
				}
			}

			// Render kedua tanpa perubahan: dry-run dan render tetap sama.
			dryReq2 := req
			dryReq2.DryRun = true
			dry2, err := e.srv.render.RenderCombos(ctx, m.pid, dryReq2)
			if err != nil {
				t.Fatal(err)
			}
			res2, err := e.srv.render.RenderCombos(ctx, m.pid, req)
			if err != nil {
				t.Fatal(err)
			}
			want2 := agent.RenderOutcome{Total: 4, Combos: 4, Existing: 4, KeptStale: 1, OrderHash: dry2.OrderHash}
			if dry2 != want2 || res2 != dry2 {
				t.Errorf("render ulang: dry %+v, render %+v, ingin %+v", dry2, res2, want2)
			}
		})
	}
}

func TestRenderQueueOrder(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)

	// Urutan permintaan dipakai apa adanya, key ganda diabaikan.
	pid, c := e.readyCombos(t, 3)
	out, err := e.srv.render.RenderCombos(ctx, pid, agent.RenderRequest{
		Keys: []string{c[2].Key(), c[0].Key(), c[2].Key(), c[1].Key()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Total != 3 || out.Queued != 3 {
		t.Fatalf("render key: %+v", out)
	}
	if got, want := e.drainQueue(t), []string{c[2].Key(), c[0].Key(), c[1].Key()}; !slices.Equal(got, want) {
		t.Errorf("urutan antrian %v, ingin %v", got, want)
	}
}

func TestRenderConcurrentQueuePos(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20)
	pid, combos := e.readyCombos(t, 4)

	// Asisten (RenderCombos) dan tombol Render berjalan bersamaan di proyek
	// yang sama: tidak boleh ada output ganda atau queue_pos yang sama.
	var wg sync.WaitGroup
	body := e.allBody(t, pid, false)
	for round := 0; round < 2; round++ {
		for _, c := range combos {
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				if _, err := e.srv.render.RenderCombos(ctx, pid, agent.RenderRequest{Keys: []string{key}}); err != nil {
					t.Errorf("RenderCombos: %v", err)
				}
			}(c.Key())
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec := e.json(t, http.MethodPost, "/api/projects/"+itoa(pid)+"/render", body); rec.Code != http.StatusAccepted {
				t.Errorf("tombol Render: status %d: %s", rec.Code, rec.Body)
			}
		}()
	}
	wg.Wait()

	outs, err := e.st.ListOutputs(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(outs) != len(combos) {
		t.Fatalf("output = %d, ingin %d", len(outs), len(combos))
	}
	keys := map[string]bool{}
	pos := map[int64]bool{}
	for _, o := range outs {
		if keys[o.ComboKey] {
			t.Errorf("output ganda untuk %s", o.Label)
		}
		keys[o.ComboKey] = true
		if pos[o.QueuePos] {
			t.Errorf("queue_pos %d dipakai lebih dari satu output", o.QueuePos)
		}
		pos[o.QueuePos] = true
	}
}

func TestRenderCombosErrors(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20) // STT mati
	pid, combos := e.readyCombos(t, 2)
	empty := e.createProject(t)

	cases := []struct {
		name string
		pid  int64
		req  agent.RenderRequest
		want string
	}{
		{"proyek tidak ada", 99999, agent.RenderRequest{Keys: keysOf(combos)}, "Proyek tidak ditemukan."},
		{"STT mati", pid, agent.RenderRequest{Keys: keysOf(combos), Subtitles: true},
			"Subtitle otomatis butuh transkrip: isi RANGKAI_STT_MODEL di .env, lalu jalankan ulang server."},
		{"tanpa pilihan", pid, agent.RenderRequest{}, "Pilih minimal satu kombinasi."},
		{"pilihan kosong", pid, agent.RenderRequest{Keys: []string{}}, "Pilih minimal satu kombinasi."},
		{"key basi", pid, agent.RenderRequest{Keys: []string{combos[0].Key(), "tidak-ada"}},
			"Sebagian kombinasi yang dipilih sudah tidak berlaku karena klip berubah. Muat ulang daftar lalu pilih lagi."},
		{"terlalu banyak key", pid, agent.RenderRequest{Keys: make([]string, maxComboKeys+1)},
			fmt.Sprintf("Terlalu banyak kombinasi dipilih (maksimal %d).", maxComboKeys)},
		{"proyek kosong", empty.ID, agent.RenderRequest{Keys: keysOf(combos)}, "Isi minimal dua segmen (misalnya Hook dan Body) dengan klip."},
	}
	for _, tc := range cases {
		for _, dry := range []bool{false, true} {
			req := tc.req
			req.DryRun = dry
			_, err := e.srv.render.RenderCombos(ctx, tc.pid, req)
			var re *agent.RenderError
			if !errors.As(err, &re) || re.Msg != tc.want {
				t.Errorf("%s (dry %v): galat %v, ingin RenderError %q", tc.name, dry, err, tc.want)
			}
		}
	}
	if outs, err := e.st.ListOutputs(ctx, pid); err != nil || len(outs) != 0 {
		t.Errorf("render yang ditolak menulis output: %d, %v", len(outs), err)
	}
	if at := e.arrangedAt(t, pid); at != nil {
		t.Error("render yang ditolak tidak boleh menandai proyek tersusun")
	}
}

// setupFailedScore membuat proyek H1, H2, B1 bertranskrip dengan penilaian
// H1-B1 yang gagal dan H2-B1 yang berhasil.
func (e *testEnv) setupFailedScore(t *testing.T) (int64, map[string]store.Clip) {
	t.Helper()
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "aaa"}, [2]string{"h2.mp4", "aaaa"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "bbbbb"}), http.StatusCreated)
	e.markReady(t)
	byLabel := e.transcribeAll(t, p.ID, map[string]string{
		"H1": "Kulit kusam bikin nggak pede?",
		"H2": "Mau glowing dalam seminggu?",
		"B1": "Serum ini bikin kulit cerah.",
	})
	e.savePairScore(t, ai.PairSambung, byLabel["H1"], byLabel["B1"], "", "batas waktu habis")
	e.savePairScore(t, ai.PairSambung, byLabel["H2"], byLabel["B1"], `[]`, "")
	return p.ID, byLabel
}

// TestAISummaryDropFailed: GET (server.aiSummary) memakai buildAISummary
// apa adanya, sedangkan ringkasan render (dropFailed) harus sama persis
// dengan ringkasan sesudah penilaian gagal benar-benar dihapus.
func TestAISummaryDropFailed(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withRanking)
	pid, _ := e.setupFailedScore(t)
	clips, err := e.st.ListClips(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	viaServer, err := e.srv.aiSummary(ctx, pid, clips)
	if err != nil || viaServer == nil {
		t.Fatalf("aiSummary: %v, %v", viaServer, err)
	}
	viaBuild, err := buildAISummary(ctx, e.st, testScoreVersion, testRankVersion, pid, clips)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(viaServer, viaBuild) {
		t.Errorf("aiSummary berbeda dari buildAISummary:\n%+v\n%+v", viaServer, viaBuild)
	}
	dropped, pairs, _, err := loadAISummary(ctx, e.st, testScoreVersion, testRankVersion, pid, clips, true)
	if err != nil {
		t.Fatal(err)
	}
	if pairs != 1 {
		t.Errorf("dropFailed memakai %d skor pasangan, ingin 1 (yang gagal diabaikan)", pairs)
	}
	if _, err := e.st.ClearFailedPairScores(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ClearFailedSlotRanks(ctx, pid); err != nil {
		t.Fatal(err)
	}
	after, err := buildAISummary(ctx, e.st, testScoreVersion, testRankVersion, pid, clips)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dropped, after) {
		t.Errorf("ringkasan dropFailed berbeda dari ringkasan sesudah dibersihkan:\n%+v\n%+v", dropped, after)
	}
	if got, err := buildAISummary(ctx, e.st, "", testRankVersion, pid, clips); err != nil || got != nil {
		t.Errorf("penilaian AI mati: %+v, %v; ingin nil", got, err)
	}
}

// TestRenderDryRunMatchesReal: dengan penilaian gagal tersimpan, dry-run
// harus memberi hitungan, urutan, dan OrderHash yang sama dengan render
// sungguhan (yang membersihkan penilaian gagal). Check menerima perkiraan
// yang sama, dan Check yang menolak membatalkan render tanpa menulis.
func TestRenderDryRunMatchesReal(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withRanking)
	pid, _ := e.setupFailedScore(t)
	keys := e.allKeys(t, pid)
	dry, err := e.srv.render.RenderCombos(ctx, pid, agent.RenderRequest{Keys: keys, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}

	refuse := errors.New("ditolak pemeriksa")
	_, err = e.srv.render.RenderCombos(ctx, pid, agent.RenderRequest{Keys: keys,
		Check: func(agent.RenderOutcome) error { return refuse }})
	if !errors.Is(err, refuse) {
		t.Fatalf("galat Check harus dikembalikan apa adanya, dapat %v", err)
	}
	if outs, err := e.st.ListOutputs(ctx, pid); err != nil || len(outs) != 0 {
		t.Errorf("render yang ditolak Check menulis output: %d, %v", len(outs), err)
	}
	if e.arrangedAt(t, pid) != nil {
		t.Error("render yang ditolak Check tidak boleh menandai proyek tersusun")
	}
	if ps, err := e.st.ListPairScores(ctx, pid); err != nil || len(ps) != 2 {
		t.Errorf("render yang ditolak Check menghapus penilaian: %d, %v", len(ps), err)
	}

	var seen *agent.RenderOutcome
	got, err := e.srv.render.RenderCombos(ctx, pid, agent.RenderRequest{Keys: keys,
		Check: func(pre agent.RenderOutcome) error { seen = &pre; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if seen == nil || *seen != dry {
		t.Errorf("Check menerima %+v, ingin hasil dry-run %+v", seen, dry)
	}
	if got != dry {
		t.Errorf("render sungguhan %+v berbeda dari dry-run %+v", got, dry)
	}
	again, err := e.srv.render.RenderCombos(ctx, pid, agent.RenderRequest{Keys: keys, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if again.OrderHash != dry.OrderHash {
		t.Errorf("order_hash sesudah penilaian gagal dibersihkan %q, sebelum %q", again.OrderHash, dry.OrderHash)
	}
}

func TestRenderOrderHashChanges(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 1<<20, withScoring)
	p := e.createProject(t)
	wantStatus(t, e.upload(t, p.ID, "hook", [2]string{"h1.mp4", "aaa"}, [2]string{"h2.mp4", "aaaa"}), http.StatusCreated)
	wantStatus(t, e.upload(t, p.ID, "body", [2]string{"b1.mp4", "bbbbb"}), http.StatusCreated)
	e.markReady(t)
	byLabel := e.transcribeAll(t, p.ID, map[string]string{
		"H1": "Kulit kusam bikin nggak pede?",
		"H2": "Mau glowing dalam seminggu?",
		"B1": "Serum ini bikin kulit cerah.",
	})
	hash := func() string {
		t.Helper()
		out, err := e.srv.render.RenderCombos(ctx, p.ID, agent.RenderRequest{Keys: e.allKeys(t, p.ID), DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		return out.OrderHash
	}
	h1 := hash()
	if len(h1) != 16 {
		t.Fatalf("order_hash %q, ingin 16 karakter", h1)
	}
	if h := hash(); h != h1 {
		t.Fatalf("order_hash tidak stabil: %q lalu %q", h1, h)
	}
	e.savePairScore(t, ai.PairSambung, byLabel["H1"], byLabel["B1"], `[]`, "")
	if h := hash(); h == h1 {
		t.Error("order_hash harus berubah setelah penilaian baru tersimpan")
	}
}
