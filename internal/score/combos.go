package score

import (
	"rangkai/internal/combo"
	"rangkai/internal/store"
)

// ComboRef adalah satu kombinasi klip yang bisa dirender.
type ComboRef struct {
	Key     string  // combo.Combo.Key(), sama dengan outputs.combo_key
	Label   string  // combo.Combo.Label(), mis. "H1-B2-C3"
	ClipIDs []int64 // urutan putar
	Index   int     // posisi di hasil combo.Generate; pemecah seri terakhir
}

// Planned melaporkan apakah klip ikut rencana kombinasi: klip yang gagal
// diproses dan klip duplikat tidak ikut. Klip yang masih diunggah atau
// diproses tetap ikut (kesiapannya ditentukan clipSide). Predikat yang sama
// dipakai untuk saran, penilaian pasangan, dan slot urutan lanjutan.
func Planned(c store.Clip) bool {
	return c.Status != store.ClipFailed && c.DuplicateOf == nil
}

// Combos mengembalikan kombinasi klip proyek dalam urutan combo.Generate.
// keep memilih klip yang masuk bucket; nil = semua klip.
//   - Combos(clips, Planned): saran, penilaian, ai_combos, combo_total.
//   - Combos(clips, nil): kombinasi "berlaku" untuk stale (GET) dan untuk
//     menentukan output yang dihapus di handleRender. Klip yang sedang
//     diproses ulang, gagal, atau duplikat tidak membuat outputnya usang.
//
// Isi bucket sama dengan handleRender: satu combo.Item per klip, urutan
// clips (sebaiknya sudah urut segmen lalu posisi seperti store.ListClips).
// Kurang dari dua segmen terisi menghasilkan nil.
func Combos(clips []store.Clip, keep func(store.Clip) bool) []ComboRef {
	buckets := map[store.Segment][]combo.Item{}
	for _, c := range clips {
		if keep != nil && !keep(c) {
			continue
		}
		buckets[c.Segment] = append(buckets[c.Segment], combo.Item{ID: c.ID, Label: c.Label})
	}
	gen := combo.Generate(buckets[store.SegmentHook], buckets[store.SegmentBody], buckets[store.SegmentCTA])
	if len(gen) == 0 {
		return nil
	}
	refs := make([]ComboRef, len(gen))
	for i, cb := range gen {
		parts := cb.Parts()
		ids := make([]int64, len(parts))
		for j, p := range parts {
			ids[j] = p.ID
		}
		refs[i] = ComboRef{Key: cb.Key(), Label: cb.Label(), ClipIDs: ids, Index: i}
	}
	return refs
}
