package dedup

import (
	"maps"
	"testing"
)

func TestAssign(t *testing.T) {
	// Grup rekaman: klip dengan huruf yang sama adalah rekaman yang sama.
	tests := []struct {
		name    string
		ids     []int64
		group   string
		ignored map[int64]bool
		want    map[int64]int64
	}{
		{"tidak ada duplikat", []int64{1, 2, 3}, "abc", nil, map[int64]int64{}},
		{"satu pasang", []int64{1, 2, 3}, "aba", nil, map[int64]int64{3: 1}},
		{"tiga salinan menunjuk ke yang tertua", []int64{4, 7, 9}, "aaa", nil, map[int64]int64{7: 4, 9: 4}},
		{"bukan duplikat dilewati", []int64{1, 2, 3}, "aaa", map[int64]bool{2: true}, map[int64]int64{3: 1}},
		{"yang diabaikan tetap jadi acuan", []int64{1, 2, 3}, "baa", map[int64]bool{2: true}, map[int64]int64{3: 2}},
		{"kosong", nil, "", nil, map[int64]int64{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cands := make([]Candidate, len(tt.ids))
			for i, id := range tt.ids {
				cands[i] = Candidate{ID: id, Ignored: tt.ignored[id]}
			}
			got := Assign(cands, func(i, j int) bool {
				if i >= j {
					t.Fatalf("same(%d, %d): klip lama harus di argumen pertama", i, j)
				}
				return tt.group[i] == tt.group[j]
			})
			if !maps.Equal(got, tt.want) {
				t.Fatalf("Assign = %v, ingin %v", got, tt.want)
			}
		})
	}
}
