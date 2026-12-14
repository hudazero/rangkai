package api

import (
	"context"

	"rangkai/internal/score"
	"rangkai/internal/store"
)

// aiSummary menghitung penilaian AI satu proyek; nil bila penilaian AI mati.
// clips dan outputs adalah data proyek yang sudah dimuat pemanggil, jadi di
// sini hanya penilaian tersimpan yang dibaca dari database.
func (s *server) aiSummary(ctx context.Context, projectID int64, clips []store.Clip, outputs []store.Output) (*score.Summary, error) {
	if s.ScoreVersion == "" {
		return nil, nil
	}
	saved, err := s.Store.ListPairScores(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sum := score.Build(s.ScoreVersion, clips, outputs, saved)
	return &sum, nil
}

// withAI mengisi penilaian AI setiap output. Output yang tidak ada di sum
// (penilaian AI mati, atau kliknya terhapus di antara dua query) tetap
// berisi ai: null.
func withAI(res []outputJSON, sum *score.Summary) {
	if sum == nil {
		return
	}
	for i := range res {
		if a, ok := sum.Outputs[res[i].ID]; ok {
			res[i].AI = &a
		}
	}
}

// aiPairs mengembalikan penilaian semua pasangan untuk ai_pairs. Selalu
// berupa objek (bukan null), supaya UI bisa langsung membacanya.
func aiPairs(sum *score.Summary) map[string]score.PairView {
	if sum == nil || sum.Pairs == nil {
		return map[string]score.PairView{}
	}
	return sum.Pairs
}
