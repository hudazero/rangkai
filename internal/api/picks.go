package api

import (
	"net/http"
	"strconv"

	"rangkai/internal/store"
)

// maxPickIDs membatasi jumlah output dalam satu permintaan pilihan.
const maxPickIDs = 5000

type picksRequest struct {
	OutputIDs []int64 `json:"output_ids"`
	Pick      string  `json:"pick"`
}

// handleSetPicks menandai output sebagai Disimpan (keep), Dibuang (drop),
// atau tanpa pilihan (none). ID milik proyek lain atau yang tidak ada
// diabaikan; response berisi jumlah output yang berubah.
func (s *server) handleSetPicks(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req picksRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if !store.ValidPick(req.Pick) {
		s.writeError(w, http.StatusBadRequest, "Pilihan tidak dikenal. Gunakan keep, drop, atau none.")
		return
	}
	if len(req.OutputIDs) == 0 {
		s.writeError(w, http.StatusBadRequest, "Pilih minimal satu video.")
		return
	}
	if len(req.OutputIDs) > maxPickIDs {
		s.writeError(w, http.StatusBadRequest,
			"Terlalu banyak video sekaligus (maksimal "+strconv.Itoa(maxPickIDs)+").")
		return
	}
	ctx := r.Context()
	if _, err := s.Store.GetProject(ctx, id); err != nil {
		s.writeStoreError(w, err, "Proyek tidak ditemukan.")
		return
	}
	n, err := s.Store.SetPicks(ctx, id, req.OutputIDs, req.Pick)
	if err != nil {
		s.writeStoreError(w, err, "")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]int64{"updated": n})
}
