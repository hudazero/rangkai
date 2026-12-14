// Package dedup menandai klip yang rekamannya sama dengan klip lain di
// proyek yang sama (misalnya video yang sama diupload dua kali setelah
// diekspor ulang). File yang sama persis sudah ditolak saat upload lewat
// hash; paket ini menangani yang isinya sama tetapi file-nya berbeda.
package dedup

import (
	"context"
	"log/slog"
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
}

// New membuat Checker.
func New(st *store.Store, log *slog.Logger) *Checker {
	return &Checker{store: st, log: log}
}

// Recheck membandingkan semua klip siap di proyek dan menyimpan hasilnya.
// Dipanggil setelah klip selesai diproses, dihapus, atau ditandai "bukan
// duplikat".
func (c *Checker) Recheck(ctx context.Context, projectID int64) error {
	// Satu pengecekan pada satu waktu: dua worker yang selesai bersamaan
	// tidak saling menimpa hasil.
	c.mu.Lock()
	defer c.mu.Unlock()

	rows, err := c.store.DedupCandidates(ctx, projectID)
	if err != nil {
		return err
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

	dupOf := Assign(cands, func(i, j int) bool { return media.SameFootage(fps[i], fps[j]) })
	return c.store.SetDuplicates(ctx, projectID, dupOf)
}
