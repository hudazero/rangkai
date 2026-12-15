package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

const (
	// previewKeep adalah jumlah maksimal file pratinjau per proyek.
	previewKeep = 40
	// previewBuilds membatasi perakitan pratinjau yang berjalan bersamaan
	// di seluruh server, supaya pratinjau tidak mengganggu worker render.
	previewBuilds = 2
	// previewTimeout membatasi satu permintaan pratinjau: menunggu giliran
	// dan merakit file.
	previewTimeout = 30 * time.Second
	// previewTouchAfter: waktu ubah file pratinjau diperbarui saat dilayani
	// bila sudah lebih lama dari ini. PrunePreviews menghapus file dengan
	// waktu ubah paling lama, jadi waktu ubah = kira-kira waktu akses
	// terakhir. Ambang ini mencegah tulis metadata di setiap request Range
	// (pemutar video mengirim banyak request untuk satu file).
	previewTouchAfter = time.Minute
)

// errPreviewBusy: giliran perakitan tidak didapat sebelum batas waktu.
var errPreviewBusy = errors.New("pratinjau sedang sibuk")

// previewBuilder merakit file pratinjau: satu build per path (permintaan
// ganda menunggu build yang sama) dan paling banyak previewBuilds build
// bersamaan. Build berjalan di goroutine request, bukan di antrian worker.
type previewBuilder struct {
	// build merakit file out dari inputs; default media.Tools.Preview.
	// Tes menggantinya untuk menghitung berapa kali ffmpeg dijalankan.
	build func(ctx context.Context, inputs []string, out string) error
	sem   chan struct{}

	mu    sync.Mutex
	locks map[string]*previewLock
}

// previewLock adalah kunci satu path. ch berkapasitas 1 supaya menunggu
// kunci bisa dibatalkan lewat context.
type previewLock struct {
	ch   chan struct{}
	refs int
}

func newPreviewBuilder(build func(ctx context.Context, inputs []string, out string) error) *previewBuilder {
	return &previewBuilder{
		build: build,
		sem:   make(chan struct{}, previewBuilds),
		locks: map[string]*previewLock{},
	}
}

// lock mengambil kunci path. Kunci dihapus dari map setelah tidak ada lagi
// yang memakai atau menunggunya.
func (b *previewBuilder) lock(ctx context.Context, path string) (unlock func(), err error) {
	b.mu.Lock()
	l := b.locks[path]
	if l == nil {
		l = &previewLock{ch: make(chan struct{}, 1)}
		b.locks[path] = l
	}
	l.refs++
	b.mu.Unlock()

	release := func() {
		b.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(b.locks, path)
		}
		b.mu.Unlock()
	}
	select {
	case l.ch <- struct{}{}:
		return func() { <-l.ch; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// ensure memastikan file out ada. built true bila file baru saja dirakit.
// Error menunggu kunci/giliran dibungkus errPreviewBusy.
func (b *previewBuilder) ensure(ctx context.Context, inputs []string, out string) (built bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()

	unlock, err := b.lock(ctx, out)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errPreviewBusy, err)
	}
	defer unlock()
	if _, err := os.Stat(out); err == nil {
		return false, nil // sudah dirakit permintaan lain
	}
	select {
	case b.sem <- struct{}{}:
	case <-ctx.Done():
		return false, fmt.Errorf("%w: %w", errPreviewBusy, ctx.Err())
	}
	defer func() { <-b.sem }()
	if err := b.build(ctx, inputs, out); err != nil {
		return false, err
	}
	return true, nil
}

// previewCombo adalah kombinasi yang diminta pratinjau beserta klipnya
// (berurutan sesuai urutan putar).
type previewCombo struct {
	ref   score.ComboRef
	clips []store.Clip
}

// loadPreviewCombo memvalidasi id proyek dan parameter combo. Key yang
// tidak dikenal tidak pernah ditulis ke pesan maupun log. ok false berarti
// response error sudah ditulis.
func (s *server) loadPreviewCombo(w http.ResponseWriter, r *http.Request) (pid int64, pc previewCombo, ok bool) {
	pid, ok = s.pathID(w, r)
	if !ok {
		return 0, pc, false
	}
	key := r.URL.Query().Get("combo")
	if key == "" {
		s.writeError(w, http.StatusBadRequest, "Pilih kombinasi untuk pratinjau.")
		return 0, pc, false
	}
	ctx := r.Context()
	if _, err := s.Store.GetProject(ctx, pid); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return 0, pc, false
	}
	clips, err := s.Store.ListClips(ctx, pid)
	if err != nil {
		s.writeStoreError(w, err, "")
		return 0, pc, false
	}
	found := false
	for _, ref := range score.Combos(clips, score.Planned) {
		if ref.Key == key {
			pc.ref, found = ref, true
			break
		}
	}
	if !found {
		s.writeError(w, http.StatusNotFound, "Kombinasi tidak ditemukan.")
		return 0, pc, false
	}
	byID := make(map[int64]store.Clip, len(clips))
	for _, c := range clips {
		byID[c.ID] = c
	}
	for _, id := range pc.ref.ClipIDs {
		c := byID[id]
		if c.Status != store.ClipReady {
			s.writeError(w, http.StatusConflict, "Klip belum selesai diproses.")
			return 0, pc, false
		}
		pc.clips = append(pc.clips, c)
	}
	return pid, pc, true
}

// handlePreview melayani pratinjau kombinasi: klip ternormalisasi
// disambung dengan concat -c copy (tanpa encode, tanpa subtitle) dan
// disimpan di cache previews/ proyek. Range didukung untuk scrub.
func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	pid, pc, ok := s.loadPreviewCombo(w, r)
	if !ok {
		return
	}
	inputs := make([]string, len(pc.clips))
	keyClips := make([]storage.PreviewClip, len(pc.clips))
	for i, c := range pc.clips {
		inputs[i] = s.Layout.Clip(pid, c.ID)
		info, err := os.Stat(inputs[i])
		if err != nil || !info.Mode().IsRegular() {
			// Status ready tetapi file ternormalisasi belum/tidak ada,
			// misalnya sedang dinormalisasi ulang.
			s.writeError(w, http.StatusConflict, "Klip belum selesai diproses.")
			return
		}
		keyClips[i] = storage.PreviewClip{ID: c.ID, Size: info.Size(), ModTime: info.ModTime()}
	}
	// Nama file hanya berisi hash kunci input, tidak pernah input mentah.
	out := s.Layout.PreviewFile(pid, storage.PreviewInputKey(pc.ref.Key, keyClips))

	// GET tidak dilindungi CrossOriginProtection, jadi <video src> dari situs
	// lain bisa memanggil endpoint ini. Permintaan seperti itu hanya dilayani
	// dari cache: tidak menjalankan ffmpeg, tidak menulis file, dan tidak
	// memangkas cache milik pengguna.
	cacheOnly := crossSiteFetch(r)

	// Dua percobaan: file yang baru dipastikan ada bisa saja terhapus oleh
	// pemangkasan cache dari permintaan lain sebelum sempat dibuka.
	for attempt := 0; attempt < 2; attempt++ {
		built := false
		if !cacheOnly {
			var err error
			if built, err = s.previews.ensure(r.Context(), inputs, out); err != nil {
				s.writePreviewError(w, r, pid, err)
				return
			}
		}
		if built {
			// Proyek bisa dihapus selama pratinjau dirakit; file yang baru
			// ditulis jangan sampai tertinggal di folder proyek yang sudah
			// tidak ada.
			if _, err := s.Store.GetProject(r.Context(), pid); errors.Is(err, store.ErrNotFound) {
				if err := s.Layout.RemovePreviews(pid); err != nil {
					s.Log.Warn("gagal menghapus pratinjau proyek yang sudah dihapus", "project", pid, "err", err)
				}
				s.writeError(w, http.StatusNotFound, "Proyek tidak ditemukan.")
				return
			}
			if n, err := s.Layout.PrunePreviews(pid, previewKeep); err != nil {
				s.Log.Warn("gagal memangkas cache pratinjau", "project", pid, "removed", n, "err", err)
			}
		}
		f, err := os.Open(out)
		if errors.Is(err, os.ErrNotExist) {
			if cacheOnly {
				s.writeError(w, http.StatusForbidden, "Pratinjau dari situs lain hanya dilayani bila sudah tersedia.")
				return
			}
			continue
		}
		if err != nil {
			s.writePreviewError(w, r, pid, err)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			s.writePreviewError(w, r, pid, err)
			return
		}
		modTime := info.ModTime()
		if now := time.Now(); !cacheOnly && now.Sub(modTime) > previewTouchAfter {
			// Gagal memperbarui waktu ubah tidak fatal: paling buruk file
			// ini lebih cepat terhapus saat cache dipangkas. Bila berhasil,
			// Last-Modified memakai waktu baru supaya sama dengan yang
			// dilihat request berikutnya.
			if os.Chtimes(out, now, now) == nil {
				modTime = now
			}
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
		// ETag kuat dari nama file (hash kunci input) dan ukurannya. Isi file
		// tetap untuk nama yang sama, jadi If-Range dari request Range
		// berikutnya tetap cocok walau waktu ubah file diperbarui.
		w.Header().Set("ETag", previewETag(out, info.Size()))
		http.ServeContent(w, r, "", modTime, f)
		return
	}
	s.writePreviewError(w, r, pid, errors.New("file pratinjau terhapus sebelum dilayani"))
}

// previewETag menyusun ETag kuat pratinjau dari nama file (hash kunci input)
// dan ukurannya.
func previewETag(path string, size int64) string {
	return `"` + strings.TrimSuffix(filepath.Base(path), ".mp4") + "-" + strconv.FormatInt(size, 10) + `"`
}

// crossSiteFetch melaporkan apakah browser menandai request ini berasal dari
// situs lain (Sec-Fetch-Site cross-site atau same-site). Request tanpa
// header ini (curl, browser lama) dan dari UI sendiri (same-origin, none)
// tidak dianggap lintas situs.
func crossSiteFetch(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return true
	}
	return false
}

// writePreviewError menulis error pratinjau. Error ffmpeg bisa memuat path
// absolut, jadi detailnya hanya dicatat di log; response memakai pesan umum.
func (s *server) writePreviewError(w http.ResponseWriter, r *http.Request, pid int64, err error) {
	if r.Context().Err() != nil {
		return // klien sudah pergi (mis. pindah kombinasi); tidak perlu dijawab
	}
	if errors.Is(err, errPreviewBusy) {
		s.writeError(w, http.StatusServiceUnavailable, "Pratinjau sedang sibuk. Coba lagi sebentar.")
		return
	}
	s.Log.Warn("pratinjau gagal", "project", pid, "err", err)
	s.writeError(w, http.StatusInternalServerError, "Gagal menyiapkan pratinjau.")
}

// handlePreviewVTT membuat subtitle WebVTT untuk pratinjau kombinasi dari
// transkrip setiap klip (teks yang sudah diedit, dipotong dengan
// subtitle.Chunk seperti subtitle render), digeser sesuai durasi kumulatif
// klip ternormalisasi. 204 bila tidak ada teks sama sekali.
func (s *server) handlePreviewVTT(w http.ResponseWriter, r *http.Request) {
	_, pc, ok := s.loadPreviewCombo(w, r)
	if !ok {
		return
	}
	body, n := previewVTT(pc.clips)
	if n == 0 {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(body))
}

// previewVTT menyusun dokumen WebVTT dan mengembalikan jumlah cue-nya.
// Klip tanpa transkrip selesai (atau tanpa ucapan) dilewati, tetapi
// durasinya tetap menggeser klip sesudahnya.
func previewVTT(clips []store.Clip) (string, int) {
	var b strings.Builder
	b.WriteString("WEBVTT\n")
	n := 0
	offset := 0.0
	for _, c := range clips {
		if c.TranscriptStatus == store.TranscriptDone {
			for _, ch := range subtitle.Chunk(c.TranscriptSegments, subtitle.MaxChunkChars, c.DurationSec) {
				text := vttText(ch.Text)
				start := min(max(ch.Start, 0), c.DurationSec)
				end := min(max(ch.End, start), c.DurationSec)
				if text == "" || end <= start {
					continue
				}
				fmt.Fprintf(&b, "\n%s --> %s\n%s\n", vttTime(offset+start), vttTime(offset+end), text)
				n++
			}
		}
		offset += c.DurationSec
	}
	return b.String(), n
}

// vttText meng-escape teks cue: &, <, > menjadi entitas (jadi "-->" tidak
// mungkin muncul dari teks) dan baris baru dirapatkan supaya teks tidak
// pernah membentuk baris kosong (akhir cue) atau baris waktu palsu.
func vttText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// vttTime memformat detik sebagai jj:mm:dd.mmm.
func vttTime(sec float64) string {
	ms := int64(math.Round(max(sec, 0) * 1000))
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}
