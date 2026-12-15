package api

import (
	"context"
	"math"

	"rangkai/internal/score"
	"rangkai/internal/store"
)

// maxComboView membatasi jumlah baris ai_combos di GET proyek supaya JSON
// polling tetap kecil; combo_total memberi jumlah sebenarnya.
const maxComboView = 200

// comboJSON adalah satu baris ai_combos: satu kombinasi klip yang bisa
// dirender, beserta output yang sudah ada (bila ada) dan penilaian AI-nya.
type comboJSON struct {
	Key             string          `json:"key"`
	Label           string          `json:"label"`
	ClipIDs         []int64         `json:"clip_ids"`
	OutputID        *int64          `json:"output_id"`
	OutputStatus    string          `json:"output_status"` // "" bila belum ada output
	OutputSubtitles bool            `json:"output_subtitles"`
	AI              *score.OutputAI `json:"ai"` // null bila AI mati atau proyek belum disusun
	// Segments adalah susunan klip pada timeline pratinjau; null bila ada
	// klip yang belum selesai dinormalisasi (durasinya belum pasti).
	Segments []segmentJSON `json:"segments"`
	// Cuts adalah sambungan antarklip (len(clip_ids)-1 item), null bersama
	// Segments.
	Cuts []cutJSON `json:"cuts"`
}

// segmentJSON adalah satu klip pada timeline pratinjau kombinasi. Start dan
// Duration dalam detik, dihitung dari durasi klip ternormalisasi.
type segmentJSON struct {
	MediaRevision int64         `json:"media_revision,omitempty"`
	ClipID        int64         `json:"clip_id"`
	Label         string        `json:"label"`
	Segment       store.Segment `json:"segment"`
	Start         float64       `json:"start"`
	Duration      float64       `json:"duration"`
}

// cutJSON adalah satu sambungan antarklip pada timeline pratinjau. At
// adalah detik titik sambungan. Nilai dan Alasan diambil dari urutan
// lanjutan AI untuk transisi itu; null bila transisinya belum diurutkan
// (AI mati, proyek belum disusun, atau slot belum/tidak bisa dinilai).
type cutJSON struct {
	At     float64 `json:"at"`
	Nilai  *string `json:"nilai"`
	Alasan *string `json:"alasan"`
}

// aiProgressJSON adalah kemajuan penilaian AI satu proyek: pasangan dan
// slot urutan lanjutan yang sudah punya hasil (dinilai, tidak bisa dinilai,
// atau gagal) dari semua yang dibutuhkan kombinasi Planned.
type aiProgressJSON struct {
	Done        int `json:"done"`
	Total       int `json:"total"`
	VisualClips int `json:"visual_clips,omitempty"`
}

// aiSummary menghitung penilaian AI satu proyek; nil bila penilaian AI mati.
// Penilaian diturunkan dari klip (bukan dari output), jadi saran sudah ada
// sebelum proyek dirender. clips adalah data proyek yang sudah dimuat
// pemanggil; di sini hanya penilaian tersimpan yang dibaca dari database.
// Isinya diserahkan ke buildAISummary supaya GET, render, dan agen tidak
// pernah punya salinan logika yang berbeda.
func (s *server) aiSummary(ctx context.Context, projectID int64, clips []store.Clip) (*score.Summary, error) {
	return buildAISummary(ctx, s.Store, s.ScoreVersion, s.RankVersion, projectID, clips)
}

// liveCombos adalah himpunan combo_key yang masih berlaku: kartesian semua
// klip proyek (score.Combos(clips, nil)), termasuk klip yang sedang
// diproses, gagal, atau duplikat. Dipakai bersama oleh GET (stale) dan
// handleRender (output yang dihapus), supaya keduanya selalu sama.
func liveCombos(clips []store.Clip) map[string]bool {
	refs := score.Combos(clips, nil)
	live := make(map[string]bool, len(refs))
	for _, r := range refs {
		live[r.Key] = true
	}
	return live
}

// withAI mengisi Stale dan AI setiap output. Output usang (kombinasinya
// tidak berlaku lagi) selalu ai: null. Output yang kombinasinya tidak ada
// di sum (AI mati, atau memuat klip gagal/duplikat) juga ai: null.
func withAI(res []outputJSON, sum *score.Summary, live map[string]bool) {
	for i := range res {
		res[i].Stale = res[i].StaleCombo(live)
		if sum == nil || res[i].Stale {
			continue
		}
		if a, ok := sum.Combos[res[i].ComboKey]; ok {
			res[i].AI = &a
		}
	}
}

// comboView menyusun ai_combos (maksimal maxComboView baris) dan
// combo_total. Kombinasi diambil dari klip score.Planned. AI hidup:
// urutan saran sum.Order; AI mati: urutan score.Combos dengan ai null.
//
// Setiap baris juga membawa segments dan cuts untuk timeline pratinjau.
func comboView(clips []store.Clip, outputs []store.Output, sum *score.Summary) (rows []comboJSON, total int) {
	order := score.Combos(clips, score.Planned)
	byID := make(map[int64]store.Clip, len(clips))
	for _, c := range clips {
		byID[c.ID] = c
	}
	ranked := rankedItems(sum)
	total = len(order)
	if sum != nil && len(sum.Order) == total {
		order = sum.Order
	}
	byKey := make(map[string]store.Output, len(outputs))
	for _, o := range outputs {
		byKey[o.ComboKey] = o
	}
	rows = make([]comboJSON, 0, min(total, maxComboView))
	for _, ref := range order {
		if len(rows) == maxComboView {
			break
		}
		row := comboJSON{Key: ref.Key, Label: ref.Label, ClipIDs: ref.ClipIDs}
		if row.ClipIDs == nil {
			row.ClipIDs = []int64{}
		}
		row.Segments, row.Cuts = timeline(ref.ClipIDs, byID, ranked)
		if o, ok := byKey[ref.Key]; ok {
			id := o.ID
			row.OutputID = &id
			row.OutputStatus = o.Status
			row.OutputSubtitles = o.Subtitles
		}
		if sum != nil {
			if a, ok := sum.Combos[ref.Key]; ok {
				row.AI = &a
			}
		}
		rows = append(rows, row)
	}
	return rows, total
}

// rankedItems memetakan klip asal -> kandidat -> item urutan lanjutan,
// hanya untuk slot yang sudah diurutkan (state ranked). nil bila sum nil.
func rankedItems(sum *score.Summary) map[int64]map[int64]score.SlotItem {
	if sum == nil {
		return nil
	}
	ranked := map[int64]map[int64]score.SlotItem{}
	for _, sv := range sum.Slots {
		if sv.State != score.StateRanked {
			continue
		}
		items := make(map[int64]score.SlotItem, len(sv.Items))
		for _, it := range sv.Items {
			items[it.ClipID] = it
		}
		ranked[sv.ClipID] = items
	}
	return ranked
}

// timeline menyusun segments dan cuts satu kombinasi dari durasi klip
// ternormalisasi. Keduanya nil bila ada klip yang belum siap, karena
// durasinya baru pasti setelah normalisasi. Waktu dibulatkan ke milidetik.
func timeline(ids []int64, byID map[int64]store.Clip, ranked map[int64]map[int64]score.SlotItem) ([]segmentJSON, []cutJSON) {
	segs := make([]segmentJSON, 0, len(ids))
	start := 0.0
	for _, id := range ids {
		c, ok := byID[id]
		if !ok || c.Status != store.ClipReady {
			return nil, nil
		}
		segs = append(segs, segmentJSON{
			MediaRevision: c.MediaRevision,
			ClipID:        c.ID, Label: c.Label, Segment: c.Segment,
			Start: roundMS(start), Duration: roundMS(c.DurationSec),
		})
		start += c.DurationSec
	}
	cuts := make([]cutJSON, 0, max(len(ids)-1, 0))
	for i := 1; i < len(segs); i++ {
		cut := cutJSON{At: segs[i].Start}
		if it, ok := ranked[ids[i-1]][ids[i]]; ok {
			nilai, alasan := it.Nilai, it.Alasan
			cut.Nilai, cut.Alasan = &nilai, &alasan
		}
		cuts = append(cuts, cut)
	}
	return segs, cuts
}

func roundMS(sec float64) float64 {
	return math.Round(sec*1000) / 1000
}

// aiProgress menghitung kemajuan penilaian AI dari Summary tanpa query
// tambahan: total adalah semua pasangan (sum.Pairs) dan slot urutan
// lanjutan (sum.Slots) kombinasi Planned; done adalah yang tidak lagi
// pending. nil bila AI mati atau proyek belum disusun (sum nil).
func aiProgress(sum *score.Summary) *aiProgressJSON {
	if sum == nil {
		return nil
	}
	p := &aiProgressJSON{Total: len(sum.Pairs) + len(sum.Slots), VisualClips: sum.VisualClips}
	for _, v := range sum.Pairs {
		if v.State != score.StatePending {
			p.Done++
		}
	}
	for _, v := range sum.Slots {
		if v.State != score.StatePending {
			p.Done++
		}
	}
	return p
}

// aiSlots mengembalikan urutan lanjutan semua klip asal untuk ai_slots.
// Selalu berupa array (bukan null), supaya UI bisa langsung membacanya.
func aiSlots(sum *score.Summary) []score.SlotView {
	if sum == nil || sum.Slots == nil {
		return []score.SlotView{}
	}
	return sum.Slots
}

// aiPending menghitung job AI yang tersisa. selected adalah job yang
// dibutuhkan kombinasi terpilih: pasangan (score.PairsOf) yang masih ada di
// sum.Jobs, ditambah job urutan (sum.RankJobs) yang klip asalnya menjadi
// asal transisi kombinasi terpilih. keys nil berarti semua refs terpilih.
// total adalah semua job AI proyek.
func aiPending(sum *score.Summary, refs []score.ComboRef, keys map[string]bool) (selected, total int) {
	if sum == nil {
		return 0, 0
	}
	total = len(sum.Jobs) + len(sum.RankJobs)
	pairs := map[string]bool{}
	froms := map[int64]bool{}
	for _, ref := range refs {
		if keys != nil && !keys[ref.Key] {
			continue
		}
		for _, p := range score.PairsOf(ref.ClipIDs) {
			pairs[p.ID()] = true
		}
		for i := 0; i+1 < len(ref.ClipIDs); i++ {
			froms[ref.ClipIDs[i]] = true
		}
	}
	for _, j := range sum.Jobs {
		if pairs[j.ID()] {
			selected++
		}
	}
	for _, j := range sum.RankJobs {
		if froms[j.From] {
			selected++
		}
	}
	return selected, total
}

// aiPairs mengembalikan penilaian semua pasangan untuk ai_pairs. Selalu
// berupa objek (bukan null), supaya UI bisa langsung membacanya.
func aiPairs(sum *score.Summary) map[string]score.PairView {
	if sum == nil || sum.Pairs == nil {
		return map[string]score.PairView{}
	}
	return sum.Pairs
}
