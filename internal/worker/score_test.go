package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"rangkai/internal/ai"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

// fakeScorer meniru *ai.Client untuk penilaian pasangan. answer nil berarti
// AI tidak menemukan masalah.
type fakeScorer struct {
	mu      sync.Mutex
	calls   []ai.PairInput
	answer  func(ai.PairInput) ([]ai.PairIssue, error)
	version string
}

func (f *fakeScorer) ScorePair(_ context.Context, in ai.PairInput) ([]ai.PairIssue, error) {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		return nil, nil
	}
	return answer(in)
}

func (f *fakeScorer) ScoreVersion() string { return f.version }

func (f *fakeScorer) setAnswer(fn func(ai.PairInput) ([]ai.PairIssue, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = fn
}

func (f *fakeScorer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeScorer) callsCopy() []ai.PairInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ai.PairInput(nil), f.calls...)
}

// scoreEnv adalah worker dengan penilai tiruan di atas database sementara.
// Tes memanggil nextScore langsung tanpa Run, jadi tidak butuh ffmpeg.
type scoreEnv struct {
	ctx    context.Context
	layout storage.Layout
	st     *store.Store
	sc     *fakeScorer
	w      *Worker
}

func newScoreEnv(t *testing.T) *scoreEnv {
	t.Helper()
	ctx := t.Context()
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sc := &fakeScorer{version: "uji-1"}
	w := New(st, media.Tools{}, layout, discardLog(), Options{Workers: 1, Scorer: sc})
	return &scoreEnv{ctx: ctx, layout: layout, st: st, sc: sc, w: w}
}

func (e *scoreEnv) project(t *testing.T, name string) store.Project {
	t.Helper()
	p, err := e.st.CreateProject(e.ctx, store.NewProject{Name: name, Width: 360, Height: 640, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// readyClip membuat klip yang sudah diproses. Klip bersuara langsung diberi
// transkrip berisi text (text kosong berarti transkrip selesai tanpa ucapan);
// klip tanpa suara transkripnya "skipped".
func (e *scoreEnv) readyClip(t *testing.T, projectID int64, seg store.Segment, text string, audio bool) store.Clip {
	t.Helper()
	c, err := e.st.CreateClip(e.ctx, projectID, seg, "klip.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.MarkClipUploaded(e.ctx, c.ID, 1000, fmt.Sprintf("%064x", c.ID)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := e.st.ClaimQueuedClip(e.ctx)
	if err != nil || !ok || got.ID != c.ID {
		t.Fatalf("ClaimQueuedClip = %d, %v, %v; ingin klip %d", got.ID, ok, err, c.ID)
	}
	found, err := e.st.FinishClip(e.ctx, c.ID, store.ClipMedia{
		DurationSec: 3, SrcWidth: 360, SrcHeight: 640, SrcFPS: 30,
		HasAudio: audio, NormVersion: media.NormVersion, QueueTranscript: audio,
	})
	if err != nil || !found {
		t.Fatalf("FinishClip = %v, %v", found, err)
	}
	if audio {
		e.transcribe(t, c.ID, text)
	}
	c, err = e.st.GetClip(e.ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// transcribe menyelesaikan transkrip klip yang sedang antri dengan text.
func (e *scoreEnv) transcribe(t *testing.T, clipID int64, text string) {
	t.Helper()
	got, ok, err := e.st.ClaimTranscript(e.ctx)
	if err != nil || !ok || got.ID != clipID {
		t.Fatalf("ClaimTranscript = %d, %v, %v; ingin klip %d", got.ID, ok, err, clipID)
	}
	var segs []subtitle.Segment
	if text != "" {
		segs = []subtitle.Segment{{Start: 0, End: 3, Text: text}}
	}
	found, err := e.st.FinishTranscript(e.ctx, clipID, "id", segs)
	if err != nil || !found {
		t.Fatalf("FinishTranscript = %v, %v", found, err)
	}
}

// output membuat output dari klip berurutan Hook → Body → CTA; nil berarti
// segmen itu tidak dipakai.
func (e *scoreEnv) output(t *testing.T, projectID int64, hook, body, cta *store.Clip) {
	t.Helper()
	n := store.NewOutput{ProjectID: projectID}
	var parts []string
	if hook != nil {
		n.HookClipID = &hook.ID
		parts = append(parts, fmt.Sprint(hook.ID))
	}
	if body != nil {
		n.BodyClipID = &body.ID
		parts = append(parts, fmt.Sprint(body.ID))
	}
	if cta != nil {
		n.CTAClipID = &cta.ID
		parts = append(parts, fmt.Sprint(cta.ID))
	}
	n.ComboKey = strings.Join(parts, "-")
	n.Label = n.ComboKey
	if _, err := e.st.UpsertOutput(e.ctx, n); err != nil {
		t.Fatal(err)
	}
}

// drain memanggil nextScore sampai antrian habis dan mengembalikan berapa
// kali ada pekerjaan.
func (e *scoreEnv) drain(t *testing.T) int {
	t.Helper()
	for n := range 100 {
		if !e.w.nextScore(e.ctx) {
			return n
		}
	}
	t.Fatal("nextScore tidak pernah berhenti")
	return 0
}

// drainWithPauses seperti drain, tetapi setiap jeda langsung dianggap habis
// (meniru scorePauseFor berlalu) sampai antrian benar-benar kosong.
// Mengembalikan jumlah jeda.
func (e *scoreEnv) drainWithPauses(t *testing.T) (pauses int) {
	t.Helper()
	for range 100 {
		if e.w.nextScore(e.ctx) {
			continue
		}
		if e.w.ScorePaused() == "" {
			return pauses
		}
		pauses++
		e.w.scorePause.Store(0)
	}
	t.Fatal("nextScore tidak pernah berhenti")
	return 0
}

// rawDB membuka koneksi kedua ke database worker supaya tes bisa merusak
// skema atau memasang trigger tanpa lewat store.
func (e *scoreEnv) rawDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", e.layout.DB()+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func (e *scoreEnv) scores(t *testing.T, projectID int64) map[store.PairKey]store.PairScore {
	t.Helper()
	m, err := e.st.ListPairScores(e.ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func pk(a, b store.Clip) store.PairKey { return store.PairKey{From: a.ID, To: b.ID} }

func decodeIssues(t *testing.T, ps store.PairScore) []score.Issue {
	t.Helper()
	iss, ok := score.DecodeIssues(ps.Issues)
	if !ok {
		t.Fatalf("issues %q tidak terbaca (error %q)", ps.Issues, ps.Error)
	}
	return iss
}

func TestScoreThreeSegments(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Tiga Segmen")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Kamu sering jerawatan di pipi?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Serum Glowa mengandung niacinamide lima persen.", true)
	c := e.readyClip(t, p.ID, store.SegmentCTA, "Beli serum Glowa sekarang di keranjang kuning.", true)
	e.output(t, p.ID, &h, &b, &c)

	e.sc.setAnswer(func(in ai.PairInput) ([]ai.PairIssue, error) {
		switch {
		case in.Kind == ai.PairSambung && strings.HasPrefix(in.A, "Kamu"):
			return []ai.PairIssue{
				{Code: "rujukan_hilang", QuoteB: "niacinamide"},
				// Kutipan karangan AI: harus dibuang.
				{Code: "pengulangan", QuoteA: "kalimat yang tidak ada", QuoteB: "juga tidak ada"},
			}, nil
		case in.Kind == ai.PairFakta:
			return []ai.PairIssue{{Code: "produk_beda", QuoteA: "jerawatan", QuoteB: "serum Lumina"}}, nil
		}
		return nil, nil
	})

	if n := e.drain(t); n != 3 {
		t.Fatalf("pekerjaan = %d, ingin 3", n)
	}
	calls := e.sc.callsCopy()
	if len(calls) != 3 {
		t.Fatalf("panggilan AI = %d, ingin 3", len(calls))
	}
	kinds := map[ai.PairKind]int{}
	for _, in := range calls {
		kinds[in.Kind]++
	}
	if kinds[ai.PairSambung] != 2 || kinds[ai.PairFakta] != 1 {
		t.Errorf("jenis panggilan = %v, ingin 2 sambung + 1 fakta", kinds)
	}
	for _, in := range calls {
		if in.Kind == ai.PairFakta && (in.A != score.Text(h) || in.B != score.Text(c)) {
			t.Errorf("fakta harus hook…CTA, dapat A=%q B=%q", in.A, in.B)
		}
	}

	rows := e.scores(t, p.ID)
	if len(rows) != 3 {
		t.Fatalf("baris tersimpan = %d, ingin 3: %+v", len(rows), rows)
	}
	hb := rows[pk(h, b)]
	if want := score.Key(e.sc.version, ai.PairSambung, score.Text(h), score.Text(b)); hb.InputKey != want {
		t.Errorf("input_key H→B = %s, ingin %s", hb.InputKey, want)
	}
	if iss := decodeIssues(t, hb); len(iss) != 1 || iss[0].Code != "rujukan_hilang" || iss[0].QuoteB != "niacinamide" {
		t.Errorf("masalah H→B = %+v, ingin hanya rujukan_hilang yang terbukti", iss)
	}
	if iss := decodeIssues(t, rows[pk(b, c)]); len(iss) != 0 {
		t.Errorf("masalah B→C = %+v, ingin kosong", iss)
	}
	hc := rows[pk(h, c)]
	if hc.Issues != "[]" {
		t.Errorf("masalah fakta H…C = %q, ingin [] karena kutipan B dikarang", hc.Issues)
	}
	if want := score.Key(e.sc.version, ai.PairFakta, score.Text(h), score.Text(c)); hc.InputKey != want {
		t.Errorf("input_key H…C = %s, ingin %s", hc.InputKey, want)
	}

	// Sudah dinilai semua: pemindaian ulang tidak memanggil AI lagi.
	e.w.wakeScore()
	if n := e.drain(t); n != 0 || e.sc.count() != 3 {
		t.Errorf("setelah selesai: pekerjaan = %d, panggilan = %d; ingin 0 dan 3", n, e.sc.count())
	}
}

func TestScoreSkipsUnscorable(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Tak Bisa Dinilai")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Rambut rontok terus?", true)
	silent := e.readyClip(t, p.ID, store.SegmentBody, "", false)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Sampo Akarku menguatkan akar rambut.", true)
	c := e.readyClip(t, p.ID, store.SegmentCTA, "Cek keranjang kuning ya.", true)
	empty := e.readyClip(t, p.ID, store.SegmentCTA, "", true)
	if silent.TranscriptStatus != store.TranscriptSkipped || empty.TranscriptStatus != store.TranscriptDone {
		t.Fatalf("status transkrip = %s/%s", silent.TranscriptStatus, empty.TranscriptStatus)
	}
	e.output(t, p.ID, &h, &silent, &c) // hanya fakta H…C yang bisa dinilai
	e.output(t, p.ID, &h, &b, &empty)  // hanya sambung H→B yang bisa dinilai

	e.drain(t)
	calls := e.sc.callsCopy()
	got := map[string]bool{}
	for _, in := range calls {
		if strings.TrimSpace(in.A) == "" || strings.TrimSpace(in.B) == "" {
			t.Errorf("AI dipanggil dengan teks kosong: %+v", in)
		}
		got[string(in.Kind)+"|"+in.A+"|"+in.B] = true
	}
	want := map[string]bool{
		string(ai.PairFakta) + "|" + score.Text(h) + "|" + score.Text(c):   true,
		string(ai.PairSambung) + "|" + score.Text(h) + "|" + score.Text(b): true,
	}
	if len(calls) != len(want) || len(got) != len(want) {
		t.Fatalf("panggilan = %+v, ingin hanya H…C (fakta) dan H→B (sambung)", calls)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("tidak ada panggilan %q", k)
		}
	}
	rows := e.scores(t, p.ID)
	if len(rows) != 2 {
		t.Errorf("baris tersimpan = %d, ingin 2: %+v", len(rows), rows)
	}
	for k := range rows {
		if k.From == silent.ID || k.To == silent.ID || k.From == empty.ID || k.To == empty.ID {
			t.Errorf("pasangan %v dengan klip tanpa ucapan ikut disimpan", k)
		}
	}
}

func TestScoreTemporaryPauses(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Jeda")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Capek masak tiap hari?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Bumbu instan Racik bikin masak lima menit.", true)
	e.output(t, p.ID, &h, &b, nil)

	const secret = "sk-rahasia-jangan-tampil"
	e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) {
		return nil, &ai.APIError{Status: 429, Message: "kuota habis " + secret}
	})
	if e.w.nextScore(e.ctx) {
		t.Error("nextScore harus false setelah dijeda")
	}
	if got := len(e.scores(t, p.ID)); got != 0 {
		t.Errorf("error sementara tidak boleh disimpan, ada %d baris", got)
	}
	msg := e.w.ScorePaused()
	if !strings.Contains(msg, "membatasi") {
		t.Errorf("ScorePaused = %q, ingin menyebut membatasi", msg)
	}
	if strings.Contains(msg, secret) {
		t.Errorf("ScorePaused memuat isi error: %q", msg)
	}

	// Selama dijeda: tidak ada panggilan, bahkan setelah Wake.
	e.w.wakeScore()
	if e.w.nextScore(e.ctx) || e.sc.count() != 1 {
		t.Errorf("selama dijeda: panggilan = %d, ingin tetap 1", e.sc.count())
	}

	// Jeda habis: pasangan yang sama dinilai lagi dan berhasil.
	e.sc.setAnswer(nil)
	e.w.scorePause.Store(0)
	if e.w.ScorePaused() != "" {
		t.Errorf("ScorePaused setelah jeda habis = %q", e.w.ScorePaused())
	}
	if !e.w.nextScore(e.ctx) {
		t.Error("nextScore harus melanjutkan setelah jeda habis")
	}
	if e.sc.count() != 2 || len(e.scores(t, p.ID)) != 1 {
		t.Errorf("setelah lanjut: panggilan = %d, baris = %d; ingin 2 dan 1", e.sc.count(), len(e.scores(t, p.ID)))
	}

	// Pesan jeda lain sesuai jenis error. Pasangan baru dipakai karena yang
	// lama sudah dinilai.
	c := e.readyClip(t, p.ID, store.SegmentCTA, "Pesan sekarang lewat tautan di bio.", true)
	e.output(t, p.ID, &h, &b, &c)
	e.w.wakeScore()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&ai.APIError{Status: 401, Message: secret}, "RANGKAI_AI_API_KEY"},
		{&ai.APIError{Status: 403}, "RANGKAI_AI_API_KEY"},
		{&ai.APIError{Status: 404}, "RANGKAI_LLM_MODEL"},
		{&ai.APIError{Status: 400, Message: "The model `gpt-x` does not exist"}, "RANGKAI_LLM_MODEL"},
		{&ai.APIError{Status: 503}, "tidak terjangkau"},
		{context.DeadlineExceeded, "terlalu lama"},
		{fmt.Errorf("menghubungi layanan AI: %w", errors.New("connection refused")), "tidak terjangkau"},
		{ai.ErrLLMDisabled, "tidak terjangkau"},
	} {
		e.w.scorePause.Store(0)
		before := e.sc.count()
		e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) { return nil, tc.err })
		if e.w.nextScore(e.ctx) {
			t.Errorf("%v: nextScore harus false setelah dijeda", tc.err)
		}
		if e.sc.count() != before+1 {
			t.Errorf("%v: panggilan = %d, ingin %d", tc.err, e.sc.count(), before+1)
		}
		msg := e.w.ScorePaused()
		if !strings.HasPrefix(msg, "Penilaian AI dijeda: ") || !strings.Contains(msg, tc.want) {
			t.Errorf("%v: ScorePaused = %q, ingin memuat %q", tc.err, msg, tc.want)
		}
		if strings.Contains(msg, secret) {
			t.Errorf("%v: ScorePaused memuat isi error: %q", tc.err, msg)
		}
		if got := len(e.scores(t, p.ID)); got != 1 {
			t.Errorf("%v: baris tersimpan = %d, ingin tetap 1", tc.err, got)
		}
	}
}

func TestScoreShutdownNotSaved(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Mati")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Sering begadang?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Krim mata Segar mengurangi kantung mata.", true)
	e.output(t, p.ID, &h, &b, nil)

	ctx, cancel := context.WithCancel(e.ctx)
	e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) {
		cancel()
		return nil, context.Canceled
	})
	if e.w.nextScore(ctx) {
		t.Error("nextScore harus false saat ctx dibatalkan")
	}
	if got := len(e.scores(t, p.ID)); got != 0 {
		t.Errorf("baris tersimpan = %d, ingin 0", got)
	}
	if msg := e.w.ScorePaused(); msg != "" {
		t.Errorf("server dimatikan bukan alasan jeda: %q", msg)
	}
}

func TestScoreBadAnswerStored(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Jawaban Rusak")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Mau kulit cerah?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Sabun Terang dibuat dari beras.", true)
	c := e.readyClip(t, p.ID, store.SegmentCTA, "Klik beli sekarang.", true)
	e.output(t, p.ID, &h, &b, &c)

	long := strings.Repeat("teks terlalu panjang ", 40)
	e.sc.setAnswer(func(in ai.PairInput) ([]ai.PairIssue, error) {
		switch {
		case in.Kind == ai.PairFakta:
			return nil, &ai.APIError{Status: 413, Message: "permintaan terlalu besar"}
		case strings.HasPrefix(in.A, "Mau"):
			return nil, fmt.Errorf("%w: tidak ada objek JSON", ai.ErrBadAnswer)
		}
		return nil, &ai.APIError{Status: 400, Message: long}
	})
	if n := e.drain(t); n != 3 {
		t.Fatalf("pekerjaan = %d, ingin 3 (error isi pasangan tidak menjeda)", n)
	}
	if msg := e.w.ScorePaused(); msg != "" {
		t.Errorf("error isi pasangan tidak boleh menjeda: %q", msg)
	}
	rows := e.scores(t, p.ID)
	if len(rows) != 3 {
		t.Fatalf("baris gagal = %d, ingin 3", len(rows))
	}
	for k, r := range rows {
		if r.Error == "" || r.Issues != "" {
			t.Errorf("%v: ingin baris gagal, dapat %+v", k, r)
		}
		if n := utf8.RuneCountInString(r.Error); n > maxScoreErrRunes+1 {
			t.Errorf("%v: pesan gagal %d rune, maksimal %d", k, n, maxScoreErrRunes+1)
		}
	}
	if !strings.Contains(rows[pk(h, b)].Error, "tidak sesuai format") {
		t.Errorf("pesan gagal H→B = %q", rows[pk(h, b)].Error)
	}
	if !strings.Contains(rows[pk(h, c)].Error, "413") {
		t.Errorf("pesan gagal H…C = %q", rows[pk(h, c)].Error)
	}
	if !strings.HasSuffix(rows[pk(b, c)].Error, "…") {
		t.Errorf("pesan panjang harus dipotong: %q", rows[pk(b, c)].Error)
	}

	// Baris gagal tidak dinilai ulang dengan sendirinya.
	e.w.wakeScore()
	if n := e.drain(t); n != 0 || e.sc.count() != 3 {
		t.Errorf("setelah gagal: pekerjaan = %d, panggilan = %d; ingin 0 dan 3", n, e.sc.count())
	}

	// Render menghapus baris gagal, lalu pasangannya dinilai lagi.
	e.sc.setAnswer(nil)
	if n, err := e.st.ClearFailedPairScores(e.ctx, p.ID); err != nil || n != 3 {
		t.Fatalf("ClearFailedPairScores = %d, %v", n, err)
	}
	e.w.wakeScore()
	if n := e.drain(t); n != 3 || e.sc.count() != 6 {
		t.Errorf("setelah dihapus: pekerjaan = %d, panggilan = %d; ingin 3 dan 6", n, e.sc.count())
	}
	for k, r := range e.scores(t, p.ID) {
		if r.Error != "" || r.Issues != "[]" {
			t.Errorf("%v: ingin berhasil tanpa masalah, dapat %+v", k, r)
		}
	}
}

func TestScoreCacheAcrossProjects(t *testing.T) {
	e := newScoreEnv(t)
	texts := [2][3]string{
		{"Kulit kusam?", "Pakai serum Glowa tiap malam.", "Beli sekarang!"},
		{"kulit KUSAM", "pakai   serum glowa, tiap malam", "BELI sekarang..."},
	}
	type proj struct {
		id      int64
		h, b, c store.Clip
	}
	var ps [2]proj
	for i, tx := range texts {
		p := e.project(t, fmt.Sprintf("Proyek %d", i+1))
		h := e.readyClip(t, p.ID, store.SegmentHook, tx[0], true)
		b := e.readyClip(t, p.ID, store.SegmentBody, tx[1], true)
		c := e.readyClip(t, p.ID, store.SegmentCTA, tx[2], true)
		e.output(t, p.ID, &h, &b, &c)
		ps[i] = proj{p.ID, h, b, c}
	}
	e.sc.setAnswer(func(in ai.PairInput) ([]ai.PairIssue, error) {
		if in.Kind == ai.PairSambung && strings.Contains(strings.ToLower(in.A), "kusam") {
			return []ai.PairIssue{{Code: "rujukan_hilang", QuoteB: "serum Glowa"}}, nil
		}
		return nil, nil
	})

	if n := e.drain(t); n != 6 {
		t.Fatalf("pekerjaan = %d, ingin 6", n)
	}
	if got := e.sc.count(); got != 3 {
		t.Fatalf("panggilan AI = %d, ingin 3 (sekali per pasangan unik)", got)
	}
	r0, r1 := e.scores(t, ps[0].id), e.scores(t, ps[1].id)
	if len(r0) != 3 || len(r1) != 3 {
		t.Fatalf("baris = %d dan %d, ingin 3 dan 3", len(r0), len(r1))
	}
	pairs := func(p proj) []store.PairKey { return []store.PairKey{pk(p.h, p.b), pk(p.b, p.c), pk(p.h, p.c)} }
	for i, k0 := range pairs(ps[0]) {
		k1 := pairs(ps[1])[i]
		a, b := r0[k0], r1[k1]
		if a.InputKey != b.InputKey || a.Issues != b.Issues || a.Error != "" || b.Error != "" {
			t.Errorf("pasangan %d tidak sama: %+v vs %+v", i, a, b)
		}
	}
	if iss := decodeIssues(t, r0[pk(ps[0].h, ps[0].b)]); len(iss) != 1 || iss[0].Code != "rujukan_hilang" {
		t.Errorf("masalah H→B proyek 1 = %+v", iss)
	}
}

func TestScoreCorruptCacheIgnored(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Cache Rusak")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Dompet tipis?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Aplikasi Hemat mencatat pengeluaran.", true)
	e.output(t, p.ID, &h, &b, nil)

	// Baris lain dengan kunci yang sama tetapi JSON rusak.
	q := e.project(t, "Lain")
	x := e.readyClip(t, q.ID, store.SegmentHook, "satu", true)
	y := e.readyClip(t, q.ID, store.SegmentBody, "dua", true)
	key := score.Key(e.sc.version, ai.PairSambung, score.Text(h), score.Text(b))
	if ok, err := e.st.SavePairScore(e.ctx, store.PairScore{FromClipID: x.ID, ToClipID: y.ID, InputKey: key, Issues: "{rusak"}); err != nil || !ok {
		t.Fatalf("SavePairScore = %v, %v", ok, err)
	}

	e.drain(t)
	if e.sc.count() != 1 {
		t.Errorf("cache rusak harus diabaikan: panggilan = %d, ingin 1", e.sc.count())
	}
	if r := e.scores(t, p.ID)[pk(h, b)]; r.Issues != "[]" {
		t.Errorf("hasil = %+v, ingin []", r)
	}
}

func TestScoreRescoreOnEdit(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Edit")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Susah tidur?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Teh Lelap menenangkan sebelum tidur.", true)
	e.output(t, p.ID, &h, &b, nil)

	e.drain(t)
	if e.sc.count() != 1 {
		t.Fatalf("panggilan = %d, ingin 1", e.sc.count())
	}

	const edited = "Teh Lelap bikin tidur lebih nyenyak."
	if _, err := e.st.EditTranscript(e.ctx, b.ID, []string{edited}); err != nil {
		t.Fatal(err)
	}
	e.w.wakeScore()
	e.drain(t)
	calls := e.sc.callsCopy()
	if len(calls) != 2 || calls[1].B != edited {
		t.Fatalf("setelah edit: panggilan = %+v, ingin panggilan baru dengan teks %q", calls, edited)
	}
	row := e.scores(t, p.ID)[pk(h, b)]
	if want := score.Key(e.sc.version, ai.PairSambung, score.Text(h), edited); row.InputKey != want {
		t.Errorf("input_key setelah edit = %s, ingin %s", row.InputKey, want)
	}

	// Transkrip diulang dan hasilnya sama (hanya beda huruf besar dan tanda
	// baca): kunci tidak berubah, jadi AI tidak dipanggil lagi.
	if _, err := e.st.RetryTranscript(e.ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	e.w.wakeScore()
	if n := e.drain(t); n != 0 {
		t.Errorf("selama transkrip diulang: pekerjaan = %d, ingin 0", n)
	}
	e.transcribe(t, b.ID, "teh lelap bikin tidur lebih NYENYAK")
	e.w.wakeScore()
	if n := e.drain(t); n != 0 || e.sc.count() != 2 {
		t.Errorf("teks sama: pekerjaan = %d, panggilan = %d; ingin 0 dan 2", n, e.sc.count())
	}
}

func TestScoreIdleNoScan(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Diam")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Motor sering mogok?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Oli Kencang menjaga mesin tetap dingin.", true)
	e.output(t, p.ID, &h, &b, nil)
	e.drain(t)

	scanAt := e.w.scoreScanAt
	if scanAt.IsZero() {
		t.Fatal("scoreScanAt belum diisi setelah pemindaian")
	}
	// Pasangan baru tanpa Wake tidak terlihat: polling saat menganggur tidak
	// memindai database.
	c := e.readyClip(t, p.ID, store.SegmentCTA, "Beli di bengkel terdekat.", true)
	e.output(t, p.ID, &h, &b, &c)
	for range 3 {
		if e.w.nextScore(e.ctx) {
			t.Fatal("nextScore tanpa Wake harus false")
		}
	}
	if !e.w.scoreScanAt.Equal(scanAt) {
		t.Errorf("scoreScanAt berubah tanpa Wake: %v → %v", scanAt, e.w.scoreScanAt)
	}
	if e.sc.count() != 1 {
		t.Errorf("panggilan = %d, ingin 1", e.sc.count())
	}

	// Setelah scoreRescan berlalu, antrian dipindai ulang walau tanpa Wake.
	e.w.scoreScanAt = time.Now().Add(-scoreRescan)
	if n := e.drain(t); n != 2 || e.sc.count() != 3 {
		t.Errorf("setelah scoreRescan: pekerjaan = %d, panggilan = %d; ingin 2 dan 3", n, e.sc.count())
	}
}

func TestScoreClipDeletedMidCall(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Hapus")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Gigi kuning?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Pasta Putih memutihkan dalam seminggu.", true)
	e.output(t, p.ID, &h, &b, nil)

	e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) {
		if err := e.st.DeleteClip(e.ctx, b.ID); err != nil {
			t.Errorf("DeleteClip: %v", err)
		}
		return []ai.PairIssue{{Code: "rujukan_hilang", QuoteB: "Pasta Putih"}}, nil
	})
	e.drain(t)
	if e.sc.count() != 1 {
		t.Errorf("panggilan = %d, ingin 1", e.sc.count())
	}
	if got := len(e.scores(t, p.ID)); got != 0 {
		t.Errorf("baris tersimpan = %d, ingin 0 karena klip dihapus", got)
	}
	if msg := e.w.ScorePaused(); msg != "" {
		t.Errorf("klip dihapus bukan alasan jeda: %q", msg)
	}
}

func TestWakeTriggersScore(t *testing.T) {
	e := newScoreEnv(t)
	if !e.w.scoreDirty.Load() {
		t.Error("New dengan Scorer harus menandai pemindaian awal")
	}
	e.w.scoreDirty.Store(false)

	// Kanal render penuh: loop di Wake berhenti lebih awal, tetapi penilaian
	// tetap dibangunkan.
	for range cap(e.w.wake) {
		e.w.wake <- struct{}{}
	}
	e.w.Wake()
	if len(e.w.scoreWake) != 1 || !e.w.scoreDirty.Load() {
		t.Errorf("setelah Wake: scoreWake = %d, scoreDirty = %v; ingin 1 dan true", len(e.w.scoreWake), e.w.scoreDirty.Load())
	}
	e.w.Wake() // kanal penilaian sudah penuh: tidak boleh memblokir
	if len(e.w.scoreWake) != 1 {
		t.Errorf("scoreWake = %d, ingin 1", len(e.w.scoreWake))
	}

	plain := New(e.st, media.Tools{}, e.layout, discardLog(), Options{})
	if plain.scoreDirty.Load() {
		t.Error("tanpa Scorer tidak perlu menandai pemindaian")
	}
	if plain.ScorePaused() != "" {
		t.Errorf("ScorePaused tanpa Scorer = %q", plain.ScorePaused())
	}
}

// TestScoreRun memastikan Run menjalankan goroutine penilaian dan Wake
// membangunkannya. Semua klip dan output disiapkan sebelum Run supaya
// worker render (tanpa ffmpeg) tidak mengambilnya.
func TestScoreRun(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Run")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Laptop lemot?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Aplikasi Bersih menghapus file sampah.", true)
	e.output(t, p.ID, &h, &b, nil)
	if o, ok, err := e.st.ClaimQueuedOutput(e.ctx); err != nil || !ok {
		t.Fatalf("ClaimQueuedOutput = %+v, %v, %v", o, ok, err)
	}

	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.w.Run(ctx)
	}()
	waitFor(t, ctx, "pasangan pertama dinilai", func() bool { return e.sc.count() == 1 })

	const edited = "Aplikasi Bersih bikin laptop ngebut lagi."
	if _, err := e.st.EditTranscript(e.ctx, b.ID, []string{edited}); err != nil {
		t.Fatal(err)
	}
	e.w.Wake()
	waitFor(t, ctx, "pasangan dinilai ulang setelah Wake", func() bool { return e.sc.count() == 2 })
	cancel()
	<-done
	if calls := e.sc.callsCopy(); calls[1].B != edited {
		t.Errorf("panggilan kedua B = %q, ingin %q", calls[1].B, edited)
	}
}

func TestIsPairInputError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("%w: kosong", ai.ErrBadAnswer), true},
		{&ai.APIError{Status: 400}, true},
		{&ai.APIError{Status: 400, Message: "model 'gpt-x' not found"}, false},
		{fmt.Errorf("bungkus: %w", &ai.APIError{Status: 413}), true},
		{&ai.APIError{Status: 422}, true},
		{&ai.APIError{Status: 401}, false},
		{&ai.APIError{Status: 404}, false},
		{&ai.APIError{Status: 429}, false},
		{&ai.APIError{Status: 500}, false},
		{context.DeadlineExceeded, false},
		{ai.ErrLLMDisabled, false},
		{errors.New("connection reset"), false},
	} {
		if got := isPairInputError(tc.err); got != tc.want {
			t.Errorf("isPairInputError(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

// Contoh error dari package ai untuk tes pemilahan error.
var (
	errHTTPTimeout = fmt.Errorf("menghubungi layanan AI: %w", &url.Error{
		Op: "Post", URL: "http://ai.test/v1/chat/completions", Err: os.ErrDeadlineExceeded,
	})
	errRefused = fmt.Errorf("menghubungi layanan AI: %w", &url.Error{
		Op: "Post", URL: "http://ai.test/v1/chat/completions",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")},
	})
	errDialTimeout = fmt.Errorf("menghubungi layanan AI: %w", &url.Error{
		Op: "Post", URL: "http://ai.test/v1/chat/completions",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded},
	})
	errDNS = fmt.Errorf("menghubungi layanan AI: %w", &url.Error{
		Op: "Post", URL: "http://ai.test/v1/chat/completions",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "ai.test", IsNotFound: true}},
	})
)

// TestScoreTempFailsNoHeadOfLine: pasangan yang selalu terlalu lama dijawab
// dipindah ke belakang antrian (pasangan lain tetap dinilai), lalu dicatat
// gagal setelah maxPairTempFails kali, termasuk saat tinggal pasangan itu
// yang tersisa (setiap percobaan bisa menghabiskan token).
func TestScoreTempFailsNoHeadOfLine(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantPause string // potongan ScorePaused setelah gagal pertama
		wantErr   string // potongan pesan gagal yang tersimpan
	}{
		{"batas waktu panggilan", context.DeadlineExceeded, "terlalu lama", "AI terlalu lama menjawab pasangan ini (3 kali berturut-turut)."},
		{"batas waktu HTTP", errHTTPTimeout, "terlalu lama", "AI terlalu lama menjawab pasangan ini (3 kali berturut-turut)."},
		{"HTTP 504", &ai.APIError{Status: 504}, "terlalu lama", "Layanan AI gagal 3 kali berturut-turut untuk pasangan ini: layanan AI menjawab HTTP 504"},
		{"HTTP 408", &ai.APIError{Status: 408}, "terlalu lama", "HTTP 408"},
		{"HTTP 524", &ai.APIError{Status: 524, Message: "a timeout occurred"}, "terlalu lama", "HTTP 524: a timeout occurred"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newScoreEnv(t)
			p := e.project(t, "Macet")
			h := e.readyClip(t, p.ID, store.SegmentHook, "Rambut kering dan kusut?", true)
			slow := e.readyClip(t, p.ID, store.SegmentBody, "Minyak rambut Lembut dari kemiri asli.", true)
			fast := e.readyClip(t, p.ID, store.SegmentBody, "Sampo Lembut tanpa sulfat.", true)
			e.output(t, p.ID, &h, &slow, nil) // output pertama: pasangannya di kepala antrian
			e.output(t, p.ID, &h, &fast, nil)

			e.sc.setAnswer(func(in ai.PairInput) ([]ai.PairIssue, error) {
				if in.B == score.Text(slow) {
					return nil, tc.err
				}
				return nil, nil
			})

			if e.w.nextScore(e.ctx) {
				t.Fatal("gagal pertama harus menjeda")
			}
			msg := e.w.ScorePaused()
			if !strings.Contains(msg, tc.wantPause) {
				t.Errorf("ScorePaused = %q, ingin memuat %q", msg, tc.wantPause)
			}
			if tc.wantPause == "terlalu lama" && strings.Contains(msg, "tidak terjangkau") {
				t.Errorf("timeout tidak boleh disebut tidak terjangkau: %q", msg)
			}
			e.w.scorePause.Store(0)
			if pauses := e.drainWithPauses(t); pauses != maxPairTempFails-2 {
				t.Errorf("jeda tambahan = %d, ingin %d", pauses, maxPairTempFails-2)
			}

			calls := e.sc.callsCopy()
			var slowCalls int
			for _, in := range calls {
				if in.B == score.Text(slow) {
					slowCalls++
				}
			}
			if slowCalls != maxPairTempFails || len(calls) != maxPairTempFails+1 {
				t.Fatalf("panggilan = %d (pasangan macet %d), ingin %d dan %d", len(calls), slowCalls, maxPairTempFails+1, maxPairTempFails)
			}
			// Setelah gagal pertama, pasangan lain dinilai lebih dulu.
			if calls[1].B != score.Text(fast) {
				t.Errorf("panggilan kedua B = %q, ingin pasangan lain (%q): pasangan macet masih di kepala antrian", calls[1].B, score.Text(fast))
			}

			rows := e.scores(t, p.ID)
			if r := rows[pk(h, fast)]; r.Issues != "[]" || r.Error != "" {
				t.Errorf("pasangan lain = %+v, ingin berhasil", r)
			}
			r := rows[pk(h, slow)]
			if r.Issues != "" || !strings.Contains(r.Error, tc.wantErr) {
				t.Errorf("pasangan macet = %+v, ingin gagal dengan pesan memuat %q", r, tc.wantErr)
			}
			if n := utf8.RuneCountInString(r.Error); n > maxScoreErrRunes+1 {
				t.Errorf("pesan gagal %d rune, maksimal %d", n, maxScoreErrRunes+1)
			}
			if len(e.w.tempFails) != 0 {
				t.Errorf("tempFails = %v, ingin kosong setelah tersimpan", e.w.tempFails)
			}
			if msg := e.w.ScorePaused(); msg != "" {
				t.Errorf("setelah dicatat gagal tidak boleh dijeda: %q", msg)
			}

			// Baris gagal tidak dinilai ulang dengan sendirinya.
			e.w.wakeScore()
			if e.drainWithPauses(t); e.sc.count() != maxPairTempFails+1 {
				t.Errorf("setelah gagal: panggilan = %d, ingin tetap %d", e.sc.count(), maxPairTempFails+1)
			}
		})
	}
}

// TestScoreServiceErrorsNotCounted: 429, gangguan jaringan, dan salah
// konfigurasi hanya menjeda; pasangan tidak pernah dicatat gagal karena
// semua pasangan akan mengalami hal yang sama.
func TestScoreServiceErrorsNotCounted(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"HTTP 429", &ai.APIError{Status: 429, Message: "rate limited"}, "membatasi"},
		{"koneksi ditolak", errRefused, "tidak terjangkau"},
		{"batas waktu menyambung", errDialTimeout, "tidak terjangkau"},
		{"DNS", errDNS, "tidak terjangkau"},
		{"DNS polos", &net.DNSError{Err: "no such host", Name: "ai.test", IsNotFound: true}, "tidak terjangkau"},
		{"HTTP 401", &ai.APIError{Status: 401}, "RANGKAI_AI_API_KEY"},
		{"HTTP 403", &ai.APIError{Status: 403}, "RANGKAI_AI_API_KEY"},
		{"HTTP 404", &ai.APIError{Status: 404}, "RANGKAI_LLM_MODEL"},
		{"HTTP 400 model", &ai.APIError{Status: 400, Message: "model 'gpt-x' not found"}, "RANGKAI_AI_BASE_URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newScoreEnv(t)
			p := e.project(t, "Gangguan")
			h := e.readyClip(t, p.ID, store.SegmentHook, "Sering lupa minum?", true)
			b1 := e.readyClip(t, p.ID, store.SegmentBody, "Botol Ingat menyala tiap jam.", true)
			b2 := e.readyClip(t, p.ID, store.SegmentBody, "Botol Ingat muat satu liter.", true)
			e.output(t, p.ID, &h, &b1, nil)
			e.output(t, p.ID, &h, &b2, nil)
			e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) { return nil, tc.err })

			const cycles = 2*maxPairTempFails + 1
			for i := range cycles {
				e.w.scorePause.Store(0)
				if e.w.nextScore(e.ctx) {
					t.Fatalf("putaran %d: nextScore harus false setelah dijeda", i)
				}
				if msg := e.w.ScorePaused(); !strings.Contains(msg, tc.want) {
					t.Fatalf("putaran %d: ScorePaused = %q, ingin memuat %q", i, msg, tc.want)
				}
			}
			if e.sc.count() != cycles {
				t.Errorf("panggilan = %d, ingin %d", e.sc.count(), cycles)
			}
			if rows := e.scores(t, p.ID); len(rows) != 0 {
				t.Errorf("gangguan layanan tidak boleh disimpan sebagai gagal: %+v", rows)
			}
			if len(e.w.tempFails) != 0 {
				t.Errorf("tempFails = %v, ingin kosong (tidak dihitung ke pasangan)", e.w.tempFails)
			}
		})
	}
}

// TestScoreSkipsDeletedClips: pasangan di antrian memori yang proyek atau
// klipnya sudah dihapus (tanpa Wake) dilewati tanpa memanggil AI.
func TestScoreSkipsDeletedClips(t *testing.T) {
	e := newScoreEnv(t)
	p1 := e.project(t, "Lama")
	h1 := e.readyClip(t, p1.ID, store.SegmentHook, "Kaki pegal sepulang kerja?", true)
	keep := e.readyClip(t, p1.ID, store.SegmentBody, "Sandal Empuk menopang lengkung kaki.", true)
	gone := e.readyClip(t, p1.ID, store.SegmentBody, "Sandal Empuk anti licin di kamar mandi.", true)
	e.output(t, p1.ID, &h1, &keep, nil)
	e.output(t, p1.ID, &h1, &gone, nil)

	p2 := e.project(t, "Dihapus")
	h2 := e.readyClip(t, p2.ID, store.SegmentHook, "Kopi pagi terasa hambar?", true)
	b2 := e.readyClip(t, p2.ID, store.SegmentBody, "Biji kopi Harum disangrai tiap minggu.", true)
	c2 := e.readyClip(t, p2.ID, store.SegmentCTA, "Pesan kopi Harum sekarang.", true)
	e.output(t, p2.ID, &h2, &b2, &c2)

	// Proyek terbaru dinilai pertama; panggilannya menghapus proyek kedua
	// dan satu klip proyek pertama, meniru pengguna yang menghapus saat
	// antrian sudah dipindai.
	p3 := e.project(t, "Pemicu")
	h3 := e.readyClip(t, p3.ID, store.SegmentHook, "Tangan kasar?", true)
	b3 := e.readyClip(t, p3.ID, store.SegmentBody, "Krim Halus melembapkan seharian.", true)
	e.output(t, p3.ID, &h3, &b3, nil)

	var once sync.Once
	e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) {
		once.Do(func() {
			if err := e.st.DeleteProject(e.ctx, p2.ID); err != nil {
				t.Errorf("DeleteProject: %v", err)
			}
			if err := e.st.DeleteClip(e.ctx, gone.ID); err != nil {
				t.Errorf("DeleteClip: %v", err)
			}
		})
		return nil, nil
	})

	e.drain(t)
	calls := e.sc.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("panggilan = %+v, ingin 2 (pemicu dan H1→B yang masih ada)", calls)
	}
	if calls[1].A != score.Text(h1) || calls[1].B != score.Text(keep) {
		t.Errorf("panggilan kedua = %+v, ingin H1→B yang masih ada", calls[1])
	}
	if rows := e.scores(t, p1.ID); len(rows) != 1 || rows[pk(h1, keep)].Issues != "[]" {
		t.Errorf("baris proyek lama = %+v, ingin hanya H1→B yang masih ada", rows)
	}
	if msg := e.w.ScorePaused(); msg != "" {
		t.Errorf("klip dihapus bukan alasan jeda: %q", msg)
	}
}

// TestScoreScanErrorRetries: pindaian yang gagal tidak menghilangkan sinyal
// Wake: pindai ulang dijadwalkan sekitar scoreScanRetry lagi, tanpa memindai
// di setiap tick.
func TestScoreScanErrorRetries(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Pindai")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Laptop panas?", true)
	b := e.readyClip(t, p.ID, store.SegmentBody, "Kipas Dingin menurunkan suhu sepuluh derajat.", true)
	e.drain(t) // pindaian awal, belum ada output
	e.output(t, p.ID, &h, &b, nil)

	raw := e.rawDB(t)
	if _, err := raw.Exec(`ALTER TABLE pair_scores RENAME TO pair_scores_x`); err != nil {
		t.Fatal(err)
	}
	e.w.wakeScore() // misalnya Render
	if e.w.nextScore(e.ctx) {
		t.Fatal("pindaian seharusnya gagal")
	}
	if _, err := raw.Exec(`ALTER TABLE pair_scores_x RENAME TO pair_scores`); err != nil {
		t.Fatal(err)
	}
	wait := time.Until(e.w.scoreScanAt.Add(scoreRescan))
	if wait <= scoreScanRetry-5*time.Second || wait > scoreScanRetry {
		t.Errorf("pindai ulang dijadwalkan %v lagi, ingin sekitar %v", wait, scoreScanRetry)
	}

	// Tick berikutnya sebelum jadwal: tidak memindai (bukan loop ketat).
	scanAt := e.w.scoreScanAt
	for range 3 {
		if e.w.nextScore(e.ctx) {
			t.Fatal("nextScore sebelum jadwal pindai ulang harus false")
		}
	}
	if !e.w.scoreScanAt.Equal(scanAt) || e.sc.count() != 0 {
		t.Errorf("sebelum jadwal: scoreScanAt %v → %v, panggilan = %d; ingin tetap dan 0", scanAt, e.w.scoreScanAt, e.sc.count())
	}

	// Setelah scoreScanRetry berlalu: dipindai ulang dan dinilai.
	e.w.scoreScanAt = e.w.scoreScanAt.Add(-scoreScanRetry)
	if n := e.drain(t); n != 1 || e.sc.count() != 1 || len(e.scores(t, p.ID)) != 1 {
		t.Errorf("setelah jadwal: pekerjaan = %d, panggilan = %d, baris = %d; ingin 1, 1, 1", n, e.sc.count(), len(e.scores(t, p.ID)))
	}
}

// TestScoreSaveErrorPauses: bila hasil tidak bisa disimpan, penilaian dijeda
// supaya AI tidak terus dipanggil untuk hasil yang hilang.
func TestScoreSaveErrorPauses(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Simpan")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Tanaman sering layu?", true)
	for _, text := range []string{"Pupuk Subur untuk daun.", "Pupuk Subur untuk bunga.", "Pupuk Subur untuk buah."} {
		b := e.readyClip(t, p.ID, store.SegmentBody, text, true)
		e.output(t, p.ID, &h, &b, nil)
	}

	raw := e.rawDB(t)
	if _, err := raw.Exec(`CREATE TRIGGER gagal_simpan BEFORE INSERT ON pair_scores
		BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	if e.w.nextScore(e.ctx) {
		t.Error("gagal menyimpan harus menjeda")
	}
	msg := e.w.ScorePaused()
	if !strings.HasPrefix(msg, "Penilaian AI dijeda: ") || !strings.Contains(msg, "gagal menyimpan hasil penilaian ke database") {
		t.Errorf("ScorePaused = %q", msg)
	}
	if strings.Contains(msg, "disk is full") {
		t.Errorf("ScorePaused memuat isi error: %q", msg)
	}
	e.w.wakeScore()
	if e.w.nextScore(e.ctx) || e.sc.count() != 1 {
		t.Errorf("selama dijeda: panggilan = %d, ingin tetap 1", e.sc.count())
	}

	if _, err := raw.Exec(`DROP TRIGGER gagal_simpan`); err != nil {
		t.Fatal(err)
	}
	e.w.scorePause.Store(0)
	e.drain(t)
	if e.sc.count() != 4 || len(e.scores(t, p.ID)) != 3 {
		t.Errorf("setelah pulih: panggilan = %d, baris = %d; ingin 4 dan 3", e.sc.count(), len(e.scores(t, p.ID)))
	}
	if msg := e.w.ScorePaused(); msg != "" {
		t.Errorf("ScorePaused setelah pulih = %q", msg)
	}
}

func TestIsPairTempError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{fmt.Errorf("bungkus: %w", context.DeadlineExceeded), true},
		{errHTTPTimeout, true},
		{&ai.APIError{Status: 500}, true},
		{&ai.APIError{Status: 502}, true},
		{&ai.APIError{Status: 503}, true},
		{&ai.APIError{Status: 504}, true},
		{&ai.APIError{Status: 408}, true},
		{&ai.APIError{Status: 429}, false},
		{&ai.APIError{Status: 400}, false},
		{&ai.APIError{Status: 401}, false},
		{&ai.APIError{Status: 404}, false},
		{errRefused, false},
		{errDialTimeout, false},
		{errDNS, false},
		{ai.ErrLLMDisabled, false},
		{fmt.Errorf("%w: kosong", ai.ErrBadAnswer), false},
	} {
		if got := isPairTempError(tc.err); got != tc.want {
			t.Errorf("isPairTempError(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

func TestDeferFailing(t *testing.T) {
	// "d" belum dihitung (n 0) tetapi tetap dipindah ke belakang.
	w := &Worker{tempFails: map[string]pairFail{"b": {n: 1}, "d": {}, "hilang": {n: 1}}}
	jobs := []score.Job{{Key: "a"}, {Key: "b"}, {Key: "c"}, {Key: "d"}, {Key: "e"}, {Key: "b"}}
	var got []string
	for _, j := range w.deferFailing(jobs) {
		got = append(got, j.Key)
	}
	if want := "a c e b d b"; strings.Join(got, " ") != want {
		t.Errorf("urutan = %v, ingin %s", got, want)
	}
	if _, ok := w.tempFails["hilang"]; ok || len(w.tempFails) != 2 {
		t.Errorf("tempFails = %v, ingin kunci yang tidak dipindai dibuang", w.tempFails)
	}
}

func TestIsSlowAnswer(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{errHTTPTimeout, true},
		{&ai.APIError{Status: 504}, true},
		{fmt.Errorf("bungkus: %w", &ai.APIError{Status: 408}), true},
		{&ai.APIError{Status: 524}, true},
		{&ai.APIError{Status: 500}, false},
		{&ai.APIError{Status: 502}, false},
		{&ai.APIError{Status: 503}, false},
		{&ai.APIError{Status: 429}, false},
		{errDialTimeout, false},
		{errRefused, false},
	} {
		if got := isSlowAnswer(tc.err); got != tc.want {
			t.Errorf("isSlowAnswer(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

// TestScoreServerOutageNotFailed: error server selain batas waktu yang
// menimpa semua pasangan (router AI mati, upstream mati, kuota habis yang
// dibungkus 502) hanya menjeda. Tidak ada pasangan yang dicatat gagal, dan
// semuanya dinilai begitu layanan pulih.
func TestScoreServerOutageNotFailed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pairs    int   // jumlah pasangan H→B
		okFirst  int   // panggilan yang dijawab sebelum gangguan
		failures int   // panggilan yang gagal selama gangguan
		err      error // error selama gangguan
	}{
		{"satu pasangan 502", 1, 0, 3 * maxPairTempFails, &ai.APIError{Status: 502, Message: "bad gateway"}},
		{"dua pasangan 503", 2, 0, 3 * maxPairTempFails, &ai.APIError{Status: 503}},
		{"kuota habis setelah ada jawaban", 3, 1, 3 * maxPairTempFails, &ai.APIError{Status: 502, Message: "insufficient_quota"}},
		{"500 setelah ada jawaban", 2, 1, 3 * maxPairTempFails, &ai.APIError{Status: 500}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newScoreEnv(t)
			p := e.project(t, "Gangguan")
			h := e.readyClip(t, p.ID, store.SegmentHook, "Sering begadang?", true)
			var bodies []store.Clip
			for i := range tc.pairs {
				b := e.readyClip(t, p.ID, store.SegmentBody, fmt.Sprintf("Teh Tenang varian %d bikin tidur nyenyak.", i+1), true)
				e.output(t, p.ID, &h, &b, nil)
				bodies = append(bodies, b)
			}
			var calls int // nextScore dipanggil langsung dari tes, jadi tanpa kunci
			e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) {
				calls++
				if calls > tc.okFirst && calls <= tc.okFirst+tc.failures {
					return nil, tc.err
				}
				return nil, nil
			})

			if pauses := e.drainWithPauses(t); pauses != tc.failures {
				t.Errorf("jeda = %d, ingin %d (satu per panggilan gagal)", pauses, tc.failures)
			}
			if got, want := e.sc.count(), tc.pairs+tc.failures; got != want {
				t.Errorf("panggilan = %d, ingin %d", got, want)
			}
			rows := e.scores(t, p.ID)
			for _, b := range bodies {
				if r := rows[pk(h, b)]; r.Issues != "[]" || r.Error != "" {
					t.Errorf("H→B%d = %+v, ingin dinilai setelah layanan pulih, bukan dicatat gagal", b.ID, r)
				}
			}
			if len(e.w.tempFails) != 0 {
				t.Errorf("tempFails = %v, ingin kosong setelah semua dinilai", e.w.tempFails)
			}
		})
	}
}

// TestScoreServerErrorCountedWithEvidence: error server yang hanya menimpa
// satu pasangan dihitung bila AI menjawab pasangan lain di antaranya, lalu
// dicatat gagal setelah maxPairTempFails kali. Tanpa pembanding pasangan itu
// hanya dijeda dan tidak dicatat gagal.
func TestScoreServerErrorCountedWithEvidence(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Khas")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Dapur berminyak?", true)
	g1 := e.readyClip(t, p.ID, store.SegmentBody, "Sabun Kilat mengangkat minyak sekali usap.", true)
	bad := e.readyClip(t, p.ID, store.SegmentBody, "Sabun Kilat wangi jeruk nipis.", true)
	g2 := e.readyClip(t, p.ID, store.SegmentBody, "Sabun Kilat aman untuk tangan.", true)
	e.output(t, p.ID, &h, &g1, nil)
	e.output(t, p.ID, &h, &bad, nil)
	e.output(t, p.ID, &h, &g2, nil)
	e.sc.setAnswer(func(in ai.PairInput) ([]ai.PairIssue, error) {
		if in.B == score.Text(bad) {
			return nil, &ai.APIError{Status: 500, Message: "internal error"}
		}
		return nil, nil
	})
	strikes := func() int {
		t.Helper()
		if len(e.w.tempFails) != 1 {
			t.Fatalf("tempFails = %v, ingin tepat satu pasangan", e.w.tempFails)
		}
		for _, f := range e.w.tempFails {
			return f.n
		}
		return 0
	}

	// H→G1 dijawab, lalu pasangan bermasalah gagal: dihitung karena
	// panggilan sebelumnya dijawab.
	if !e.w.nextScore(e.ctx) {
		t.Fatal("H→G1 harus dinilai")
	}
	if e.w.nextScore(e.ctx) {
		t.Fatal("gagal pertama harus menjeda")
	}
	if n := strikes(); n != 1 {
		t.Errorf("hitungan setelah gagal pertama = %d, ingin 1", n)
	}

	// Setelah jeda H→G2 lebih dulu, lalu pasangan bermasalah gagal lagi:
	// dihitung karena AI menjawab pasangan lain di antaranya.
	e.w.scorePause.Store(0)
	if !e.w.nextScore(e.ctx) {
		t.Fatal("H→G2 harus dinilai lebih dulu")
	}
	if e.w.nextScore(e.ctx) {
		t.Fatal("gagal kedua harus menjeda")
	}
	if n := strikes(); n != 2 {
		t.Errorf("hitungan setelah gagal kedua = %d, ingin 2", n)
	}

	// Tinggal pasangan itu: tanpa bukti layanan sehat tidak dihitung, hanya
	// dijeda (bisa saja seluruh layanan yang bermasalah).
	before := e.sc.count()
	for i := range 2 * maxPairTempFails {
		e.w.scorePause.Store(0)
		if e.w.nextScore(e.ctx) {
			t.Fatalf("putaran %d: nextScore harus false setelah dijeda", i)
		}
		if msg := e.w.ScorePaused(); !strings.Contains(msg, "tidak terjangkau") {
			t.Fatalf("putaran %d: ScorePaused = %q", i, msg)
		}
	}
	if got := e.sc.count() - before; got != 2*maxPairTempFails {
		t.Errorf("panggilan tanpa pembanding = %d, ingin %d", got, 2*maxPairTempFails)
	}
	if n := strikes(); n != 2 {
		t.Errorf("hitungan tanpa pembanding = %d, ingin tetap 2", n)
	}
	if r, ok := e.scores(t, p.ID)[pk(h, bad)]; ok {
		t.Errorf("tanpa pembanding belum boleh dicatat gagal: %+v", r)
	}

	// Pasangan baru dijawab lebih dulu, jadi gagal berikutnya dihitung dan
	// mencapai batas: dicatat gagal tanpa jeda.
	g3 := e.readyClip(t, p.ID, store.SegmentBody, "Sabun Kilat isi ulang hemat.", true)
	e.output(t, p.ID, &h, &g3, nil)
	e.w.scorePause.Store(0)
	e.w.wakeScore()
	if pauses := e.drainWithPauses(t); pauses != 0 {
		t.Errorf("jeda = %d, ingin 0", pauses)
	}
	rows := e.scores(t, p.ID)
	want := "Layanan AI gagal 3 kali berturut-turut untuk pasangan ini: layanan AI menjawab HTTP 500: internal error"
	if r := rows[pk(h, bad)]; r.Issues != "" || r.Error != want {
		t.Errorf("pasangan bermasalah = %+v, ingin gagal dengan pesan %q", r, want)
	}
	for _, g := range []store.Clip{g1, g2, g3} {
		if r := rows[pk(h, g)]; r.Issues != "[]" || r.Error != "" {
			t.Errorf("H→%d = %+v, ingin berhasil", g.ID, r)
		}
	}
	if len(e.w.tempFails) != 0 {
		t.Errorf("tempFails = %v, ingin kosong setelah tersimpan", e.w.tempFails)
	}
	if msg := e.w.ScorePaused(); msg != "" {
		t.Errorf("setelah dicatat gagal tidak boleh dijeda: %q", msg)
	}
}

// TestScoreSlowPairsCappedTogether: beberapa pasangan yang sama-sama selalu
// terlalu lama dijawab (misalnya semua memakai klip yang sangat panjang)
// tetap dicatat gagal setelah maxPairTempFails kali masing-masing, walaupun
// tidak ada pasangan lain yang berhasil di antaranya.
func TestScoreSlowPairsCappedTogether(t *testing.T) {
	e := newScoreEnv(t)
	p := e.project(t, "Panjang")
	h := e.readyClip(t, p.ID, store.SegmentHook, "Bingung pilih laptop?", true)
	b1 := e.readyClip(t, p.ID, store.SegmentBody, "Laptop Ringan cuma satu kilo.", true)
	b2 := e.readyClip(t, p.ID, store.SegmentBody, "Laptop Ringan baterainya dua belas jam.", true)
	e.output(t, p.ID, &h, &b1, nil)
	e.output(t, p.ID, &h, &b2, nil)
	e.sc.setAnswer(func(ai.PairInput) ([]ai.PairIssue, error) { return nil, errHTTPTimeout })

	if pauses, want := e.drainWithPauses(t), 2*(maxPairTempFails-1); pauses != want {
		t.Errorf("jeda = %d, ingin %d", pauses, want)
	}
	if got, want := e.sc.count(), 2*maxPairTempFails; got != want {
		t.Errorf("panggilan = %d, ingin %d", got, want)
	}
	rows := e.scores(t, p.ID)
	for _, b := range []store.Clip{b1, b2} {
		if r := rows[pk(h, b)]; r.Error != "AI terlalu lama menjawab pasangan ini (3 kali berturut-turut)." {
			t.Errorf("H→%d = %+v, ingin dicatat gagal karena terlalu lama", b.ID, r)
		}
	}
}
