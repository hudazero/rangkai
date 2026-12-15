package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"

	"rangkai/internal/agent"
	"rangkai/internal/combo"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
)

// RenderService menjalankan pemeriksaan dan penulisan render. Dipakai
// bersama oleh tombol Render (handleRender) dan asisten AI (agent.Renderer),
// supaya keduanya selalu punya aturan, urutan antrian, dan efek yang sama.
type RenderService struct {
	Store        *store.Store
	Layout       storage.Layout
	Worker       Queue
	STTEnabled   bool
	ScoreVersion string
	RankVersion  string
	Log          *slog.Logger

	mu    sync.Mutex
	locks map[int64]*sync.Mutex // projectID → mutex; dipegang RenderCombos dari awal sampai akhir
}

// renderErr adalah penolakan render yang pesannya boleh ditunjukkan ke
// pengguna. status adalah kode HTTP yang dipakai handleRender; untuk agen
// galat ini dibungkus menjadi *agent.RenderError.
type renderErr struct {
	status int
	msg    string
}

func (e *renderErr) Error() string { return e.msg }

// renderRun adalah hasil internal render: hitungan untuk agen, ditambah
// data yang dibutuhkan handleRender untuk menghitung ai_pending.
type renderRun struct {
	out   agent.RenderOutcome
	sum   *score.Summary
	clips []store.Clip
	keys  map[string]bool // nil = mode semua
}

// RenderCombos menjalankan render seperti tombol Render. Penolakan yang
// boleh ditunjukkan ke pengguna dikembalikan sebagai *agent.RenderError;
// galat lain (database) dikembalikan apa adanya.
func (rs *RenderService) RenderCombos(ctx context.Context, projectID int64, req agent.RenderRequest) (agent.RenderOutcome, error) {
	run, err := rs.render(ctx, projectID, req)
	var re *renderErr
	if errors.As(err, &re) {
		return agent.RenderOutcome{}, &agent.RenderError{Msg: re.msg}
	}
	if err != nil {
		return agent.RenderOutcome{}, err
	}
	return run.out, nil
}

// lock mengambil mutex proyek; kunci dibuat saat pertama dibutuhkan.
func (rs *RenderService) lock(projectID int64) *sync.Mutex {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.locks == nil {
		rs.locks = map[int64]*sync.Mutex{}
	}
	m := rs.locks[projectID]
	if m == nil {
		m = &sync.Mutex{}
		rs.locks[projectID] = m
	}
	return m
}

// render adalah inti RenderCombos. Tahap baca dulu: validasi klip dan
// pilihan, output basi yang akan dihapus (kecuali yang disimpan), ringkasan
// AI seolah penilaian gagal sudah dibersihkan, urutan render, dan perkiraan
// hitungan (store.WouldRequeue). DryRun berhenti di sini tanpa menulis apa
// pun. Selain itu req.Check (bila ada) memeriksa perkiraan itu, lalu tahap
// tulis: QueueTranscripts, hapus output basi, SetArranged, bersihkan
// penilaian AI yang gagal, UpsertOutput dengan queue_pos berurutan, Wake.
//
// Mutex proyek dipegang sepanjang pemanggilan (termasuk dry-run), supaya
// render dari tombol dan dari asisten tidak pernah memakai basis queue_pos
// yang sama atau menghapus output basi dua kali, dan Check selalu melihat
// keadaan yang sama dengan yang ditulis.
func (rs *RenderService) render(ctx context.Context, id int64, req agent.RenderRequest) (renderRun, error) {
	m := rs.lock(id)
	m.Lock()
	defer m.Unlock()

	if req.Subtitles && !rs.STTEnabled {
		return renderRun{}, &renderErr{http.StatusBadRequest,
			"Subtitle otomatis butuh transkrip: isi RANGKAI_STT_MODEL di .env, lalu jalankan ulang server."}
	}
	if _, err := rs.Store.GetProject(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return renderRun{}, &renderErr{http.StatusNotFound, "Proyek tidak ditemukan."}
		}
		return renderRun{}, err
	}
	clips, err := rs.Store.ListClips(ctx, id)
	if err != nil {
		return renderRun{}, err
	}

	var pending, failed int
	var duplicate, noTranscript *store.Clip
	labels := map[int64]string{}
	buckets := map[store.Segment][]combo.Item{}
	for _, c := range clips {
		labels[c.ID] = c.Label
		if c.DuplicateOf != nil && duplicate == nil {
			duplicate = &c
		}
		switch c.Status {
		case store.ClipReady:
			buckets[c.Segment] = append(buckets[c.Segment], combo.Item{ID: c.ID, Label: c.Label})
			if c.TranscriptStatus == store.TranscriptFailed && noTranscript == nil {
				noTranscript = &c
			}
		case store.ClipFailed:
			failed++
		default:
			pending++
		}
	}
	if pending > 0 {
		return renderRun{}, &renderErr{http.StatusConflict,
			"Masih ada klip yang sedang diupload atau diproses. Tunggu sampai semuanya siap."}
	}
	if failed > 0 {
		return renderRun{}, &renderErr{http.StatusConflict, "Ada klip yang gagal diproses. Hapus dulu klip tersebut."}
	}
	if duplicate != nil {
		return renderRun{}, &renderErr{http.StatusConflict, fmt.Sprintf(
			"Klip %s mirip dengan %s (rekaman yang sama). Hapus salah satu, atau tandai \"Bukan duplikat\" bila memang berbeda.",
			duplicate.Label, labels[*duplicate.DuplicateOf])}
	}
	if req.Subtitles && noTranscript != nil {
		return renderRun{}, &renderErr{http.StatusConflict, fmt.Sprintf(
			"Transkrip klip %s gagal dibuat. Ulangi transkripnya, atau render tanpa subtitle.", noTranscript.Label)}
	}

	combos := combo.Generate(buckets[store.SegmentHook], buckets[store.SegmentBody], buckets[store.SegmentCTA])
	if len(combos) == 0 {
		return renderRun{}, &renderErr{http.StatusConflict, "Isi minimal dua segmen (misalnya Hook dan Body) dengan klip."}
	}

	// keys nil berarti semua kombinasi. Key yang tidak dikenal berarti
	// daftar di UI sudah basi; key-nya tidak pernah ditulis ke pesan
	// maupun log. ordered adalah key terpilih tanpa duplikat, sesuai urutan
	// kiriman (urutan saran di UI); itulah urutan render.
	var keys map[string]bool
	var ordered []string
	byKey := make(map[string]combo.Combo, len(combos))
	for _, c := range combos {
		byKey[c.Key()] = c
	}
	if req.All == (len(req.Keys) > 0) {
		// Bukan "semua" dan tanpa key (atau keduanya diisi): tidak pernah
		// diartikan sebagai semua kombinasi.
		return renderRun{}, &renderErr{http.StatusBadRequest, "Pilih minimal satu kombinasi."}
	}
	if !req.All {
		if len(req.Keys) > maxComboKeys {
			return renderRun{}, &renderErr{http.StatusBadRequest,
				fmt.Sprintf("Terlalu banyak kombinasi dipilih (maksimal %d).", maxComboKeys)}
		}
		keys = make(map[string]bool, len(req.Keys))
		for _, k := range req.Keys {
			if _, ok := byKey[k]; !ok {
				return renderRun{}, &renderErr{http.StatusConflict,
					"Sebagian kombinasi yang dipilih sudah tidak berlaku karena klip berubah. Muat ulang daftar lalu pilih lagi."}
			}
			if !keys[k] {
				keys[k] = true
				ordered = append(ordered, k)
			}
		}
	}

	// ---- Tahap baca: semua hitungan dihitung tanpa menulis apa pun. ----

	// Output lama yang kombinasinya tidak lagi berlaku dihapus, kecuali yang
	// ditandai simpan (pick keep): yang itu dibiarkan dan tampil sebagai
	// output usang. Dengan begitu daftar output selalu sama dengan kombinasi
	// saat ini (mis. setelah CTA ditambahkan ke proyek yang tadinya hanya
	// Hook + Body) tanpa video yang disimpan hilang diam-diam. "Berlaku"
	// dihitung dari kartesian semua klip, sama dengan tanda stale di GET.
	live := liveCombos(clips)
	existing, err := rs.Store.ListOutputs(ctx, id)
	if err != nil {
		return renderRun{}, err
	}
	out := agent.RenderOutcome{Combos: len(combos)}
	current := make(map[string]store.Output, len(existing))
	var stale []store.Output
	for _, o := range existing {
		if o.IsDraft() {
			continue
		}
		if live[o.ComboKey] {
			current[o.ComboKey] = o
			continue
		}
		if o.Pick == store.PickKeep {
			out.KeptStale++
			continue
		}
		stale = append(stale, o)
		out.Removed++
	}

	// Render juga berarti "nilai ulang": penilaian pasangan dan urutan
	// lanjutan yang gagal dihapus (tahap tulis) supaya worker mencobanya
	// lagi. Ringkasan dihitung seolah penilaian gagal sudah dibersihkan,
	// sehingga dry-run dan render sungguhan selalu memberi urutan dan
	// OrderHash yang sama. Render tidak pernah menunggu AI.
	var sum *score.Summary
	if rs.ScoreVersion != "" {
		var pairs, ranks int
		sum, pairs, ranks, err = loadAISummary(ctx, rs.Store, rs.ScoreVersion, rs.RankVersion, id, clips, true)
		if err != nil {
			return renderRun{}, err
		}
		out.OrderHash = orderHash(rs.ScoreVersion, rs.RankVersion, sum, pairs, ranks)
	}

	// Mode semua: urutan saran AI (sum.Order) bila ada, selain itu urutan
	// combo.Generate. Semua klip siap dan bukan duplikat, jadi kombinasi
	// Planned sama dengan kombinasi render.
	if ordered == nil {
		ordered = renderOrder(combos, sum)
	}

	// Perkiraan hitungan dengan predikat yang sama dengan UpsertOutput
	// (store.WouldRequeue).
	pre := out
	for _, k := range ordered {
		if _, ok := byKey[k]; !ok {
			continue
		}
		pre.Total++
		o, had := current[k]
		switch {
		case !had:
			pre.Queued++
		case store.WouldRequeue(o, req.Subtitles):
			pre.Queued++
			pre.Rerender++
		default:
			pre.Existing++
		}
	}

	run := renderRun{sum: sum, clips: clips, keys: keys}
	if req.DryRun {
		run.out = pre
		return run, nil
	}
	// Check memeriksa perkiraan di bawah mutex yang sama dengan penulisan di
	// bawah, jadi tidak ada celah antara pemeriksaan dan render.
	if req.Check != nil {
		if err := req.Check(pre); err != nil {
			return renderRun{}, err
		}
	}

	// ---- Tahap tulis ----

	if req.Subtitles {
		// Klip yang siap sebelum STT diaktifkan belum punya transkrip.
		// Output bersubtitle menunggu sampai transkripnya selesai.
		if _, err := rs.Store.QueueTranscripts(ctx); err != nil {
			return renderRun{}, err
		}
	}
	for _, o := range stale {
		if err := rs.Store.DeleteOutput(ctx, o.ID); err != nil {
			return renderRun{}, err
		}
		rs.removeFiles(rs.Layout.Output(id, o.ID))
	}

	// Render berarti proyek sudah disusun: penilaian AI berjalan seperti
	// sebelum ada tombol "Susun kombinasi".
	if err := rs.Store.SetArranged(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return renderRun{}, &renderErr{http.StatusNotFound, "Proyek tidak ditemukan."}
		}
		return renderRun{}, err
	}
	if rs.ScoreVersion != "" {
		if _, err := rs.Store.ClearFailedPairScores(ctx, id); err != nil {
			return renderRun{}, err
		}
		if _, err := rs.Store.ClearFailedSlotRanks(ctx, id); err != nil {
			return renderRun{}, err
		}
	}

	// Output diantrikan dengan queue_pos basis + i, sehingga worker
	// merender satu per satu sesuai urutan di atas, setelah antrian lama.
	basis, err := rs.Store.NextQueuePos(ctx)
	if err != nil {
		return renderRun{}, err
	}
	for i, k := range ordered {
		c, ok := byKey[k]
		if !ok {
			continue // tidak mungkin: ordered hanya berisi key kombinasi saat ini
		}
		out.Total++
		_, had := current[k]
		ok, err := rs.Store.UpsertOutput(ctx, store.NewOutput{
			ProjectID:  id,
			HookClipID: itemID(c.Hook),
			BodyClipID: itemID(c.Body),
			CTAClipID:  itemID(c.CTA),
			ComboKey:   c.Key(),
			Label:      c.Label(),
			Subtitles:  req.Subtitles,
			QueuePos:   basis + int64(i),
		})
		if err != nil {
			return renderRun{}, err
		}
		switch {
		case ok && had:
			out.Queued++
			out.Rerender++
		case ok:
			out.Queued++
		default:
			out.Existing++
		}
	}

	if out.Queued > 0 || req.Subtitles || rs.ScoreVersion != "" {
		rs.Worker.Wake()
	}
	run.out = out
	return run, nil
}

// removeFiles menghapus file; file yang memang tidak ada bukan galat.
func (rs *RenderService) removeFiles(paths ...string) {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			rs.Log.Warn("gagal menghapus file", "path", p, "err", err)
		}
	}
}

// buildAISummary membangun ringkasan penilaian AI proyek dari DB (hanya
// membaca), atau nil bila penilaian AI mati (scoreV kosong). Dipakai GET
// proyek (server.aiSummary) dan pratinjau agen; penilaian yang gagal ikut
// dihitung (tampil sebagai gagal) karena belum dibersihkan.
func buildAISummary(ctx context.Context, st *store.Store, scoreV, rankV string, projectID int64, clips []store.Clip) (*score.Summary, error) {
	sum, _, _, err := loadAISummary(ctx, st, scoreV, rankV, projectID, clips, false)
	return sum, err
}

// loadAISummary adalah buildAISummary yang juga mengembalikan jumlah skor
// pasangan dan rank slot yang dipakai (bahan OrderHash). dropFailed
// mengabaikan baris yang gagal (issues/result kosong), yaitu tepat baris
// yang dihapus ClearFailedPairScores/ClearFailedSlotRanks, tanpa menulis.
func loadAISummary(ctx context.Context, st *store.Store, scoreV, rankV string, projectID int64, clips []store.Clip, dropFailed bool) (sum *score.Summary, pairs, ranks int, err error) {
	if scoreV == "" {
		return nil, 0, 0, nil
	}
	ps, err := st.ListPairScores(ctx, projectID)
	if err != nil {
		return nil, 0, 0, err
	}
	rk, err := st.ListSlotRanks(ctx, projectID)
	if err != nil {
		return nil, 0, 0, err
	}
	if dropFailed {
		for k, p := range ps {
			if p.Issues == "" {
				delete(ps, k)
			}
		}
		for k, r := range rk {
			if r.Result == "" {
				delete(rk, k)
			}
		}
	}
	s := score.Build(score.Input{
		PairVersion: scoreV,
		RankVersion: rankV,
		Clips:       clips,
		Pairs:       ps,
		Ranks:       rk,
	})
	return &s, len(ps), len(rk), nil
}

// orderHash adalah sidik urutan saran AI: sha256 (16 karakter heksadesimal)
// dari key sum.Order berurutan, versi penilaian, dan jumlah skor pasangan
// serta rank slot yang tersimpan. "" bila penilaian AI mati.
func orderHash(scoreV, rankV string, sum *score.Summary, pairs, ranks int) string {
	if scoreV == "" || sum == nil {
		return ""
	}
	h := sha256.New()
	for _, part := range []string{scoreV, rankV, strconv.Itoa(pairs), strconv.Itoa(ranks)} {
		_, _ = io.WriteString(h, part)
		_, _ = h.Write([]byte{0})
	}
	for _, ref := range sum.Order {
		_, _ = io.WriteString(h, ref.Key)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
