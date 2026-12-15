// Package dedup menandai klip yang rekamannya sama dengan klip lain di
// proyek yang sama (misalnya video yang sama diupload dua kali setelah
// diekspor ulang). File yang sama persis sudah ditolak saat upload lewat
// hash; paket ini menangani yang isinya sama tetapi file-nya berbeda.
package dedup

import (
	"context"
	"log/slog"
	"maps"
	"sync"

	"rangkai/internal/media"
	"rangkai/internal/store"
)

// Candidate adalah satu klip yang ikut dibandingkan.
type Candidate struct {
	ID      int64
	Ignored bool // pengguna menandai "bukan duplikat"
}

// Assign menentukan klip mana yang duplikat dari klip mana. cands harus urut
// ID naik (klip lama dulu). same(i, j) melaporkan apakah cands[i] dan
// cands[j] rekaman yang sama.
//
// Klip baru ditandai sebagai duplikat dari klip lama dengan ID terkecil yang
// cocok, jadi klip yang pertama diupload selalu dianggap aslinya. Klip yang
// ditandai "bukan duplikat" tidak pernah ditandai, tetapi tetap bisa menjadi
// acuan untuk klip yang lebih baru.
func Assign(cands []Candidate, same func(i, j int) bool) map[int64]int64 {
	dupOf := map[int64]int64{}
	for i := range cands {
		if cands[i].Ignored {
			continue
		}
		for j := range i {
			if same(j, i) {
				dupOf[cands[i].ID] = cands[j].ID
				break
			}
		}
	}
	return dupOf
}

// Checker menghitung ulang tanda duplikat satu proyek. Aman dipanggil dari
// beberapa goroutine sekaligus.
type Checker struct {
	store *store.Store
	log   *slog.Logger
	mu    sync.Mutex

	looksMu sync.Mutex
	looks   map[int64]looks
	looking map[int64]chan struct{}
}

type looks struct {
	revs  map[int64]int64
	pairs [][2]int64
}

// New membuat Checker.
func New(st *store.Store, log *slog.Logger) *Checker {
	return &Checker{store: st, log: log, looks: map[int64]looks{}, looking: map[int64]chan struct{}{}}
}

// Recheck membandingkan semua klip siap di proyek dan menyimpan hasilnya.
// Dipanggil setelah klip selesai diproses, dihapus, atau ditandai "bukan
// duplikat".
func (c *Checker) Recheck(ctx context.Context, projectID int64) error {
	// Satu pengecekan pada satu waktu: dua worker yang selesai bersamaan
	// tidak saling menimpa hasil.
	c.mu.Lock()
	defer c.mu.Unlock()

	cands, fps, err := c.load(ctx, projectID)
	if err != nil {
		return err
	}
	dupOf := Assign(cands, func(i, j int) bool { return media.SameFootage(fps[i], fps[j]) })
	return c.store.SetDuplicates(ctx, projectID, dupOf)
}

func (c *Checker) Looks(ctx context.Context, projectID int64, clips []store.Clip) [][2]int64 {
	started := false
	for {
		c.looksMu.Lock()
		old := c.looks[projectID]
		changed := map[int64]int64{}
		for _, cl := range clips {
			if rev, ok := old.revs[cl.ID]; cl.Status == store.ClipReady && (!ok || rev < cl.MediaRevision) {
				changed[cl.ID] = cl.MediaRevision
			}
		}
		done := c.looking[projectID]
		if len(changed) > 0 && done == nil && !started {
			started, done = true, make(chan struct{})
			c.looking[projectID] = done
			go func() {
				next, err := c.compareLooks(context.WithoutCancel(ctx), projectID, old, changed)
				c.looksMu.Lock()
				defer c.looksMu.Unlock()
				if err == nil {
					c.looks[projectID] = next
				} else {
					c.log.Warn("gagal memeriksa kemiripan gambar klip", "proyek", projectID, "err", err)
				}
				delete(c.looking, projectID)
				close(done)
			}()
		}
		c.looksMu.Unlock()
		if len(changed) == 0 || done == nil {
			return old.pairs
		}
		select {
		case <-ctx.Done():
			return old.pairs
		case <-done:
		}
	}
}

func (c *Checker) compareLooks(ctx context.Context, projectID int64, old looks, changed map[int64]int64) (looks, error) {
	cands, fps, err := c.load(ctx, projectID)
	if err != nil {
		return looks{}, err
	}
	next := looks{revs: maps.Clone(changed)}
	fresh := func(id int64) bool { _, ok := changed[id]; return ok }
	for _, cand := range cands {
		if rev, ok := old.revs[cand.ID]; ok && !fresh(cand.ID) {
			next.revs[cand.ID] = rev
		}
	}
	for _, pair := range old.pairs {
		_, a := next.revs[pair[0]]
		_, b := next.revs[pair[1]]
		if a && b && !fresh(pair[0]) && !fresh(pair[1]) {
			next.pairs = append(next.pairs, pair)
		}
	}
	for j, b := range cands {
		if _, ok := next.revs[b.ID]; !ok {
			continue
		}
		for i, a := range cands[:j] {
			if _, ok := next.revs[a.ID]; ok && (fresh(a.ID) || fresh(b.ID)) && media.SimilarLook(fps[i], fps[j]) {
				next.pairs = append(next.pairs, [2]int64{a.ID, b.ID})
			}
		}
	}
	return next, nil
}

func (c *Checker) load(ctx context.Context, projectID int64) ([]Candidate, []media.Fingerprint, error) {
	rows, err := c.store.DedupCandidates(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	cands := make([]Candidate, 0, len(rows))
	fps := make([]media.Fingerprint, 0, len(rows))
	for _, r := range rows {
		fp, err := media.ParseFingerprint(r.Fingerprint)
		if err != nil {
			c.log.Warn("sidik jari klip rusak, dilewati", "klip", r.ID, "err", err)
			continue
		}
		cands = append(cands, Candidate{ID: r.ID, Ignored: r.Ignored})
		fps = append(fps, fp)
	}
	return cands, fps, nil
}
