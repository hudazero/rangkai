package score

import (
	"reflect"
	"testing"

	"rangkai/internal/store"
)

func TestPlanned(t *testing.T) {
	cases := []struct {
		name string
		mod  func(c *store.Clip)
		want bool
	}{
		{"siap", func(c *store.Clip) {}, true},
		{"diunggah", func(c *store.Clip) { c.Status = store.ClipUploading }, true},
		{"antre", func(c *store.Clip) { c.Status = store.ClipQueued }, true},
		{"diproses", func(c *store.Clip) { c.Status = store.ClipProcessing }, true},
		{"gagal", func(c *store.Clip) { c.Status = store.ClipFailed }, false},
		{"duplikat", func(c *store.Clip) { c.DuplicateOf = ptr(1) }, false},
		{"duplikat yang diproses", func(c *store.Clip) { c.Status = store.ClipProcessing; c.DuplicateOf = ptr(1) }, false},
	}
	for _, tc := range cases {
		c := clip(2, store.SegmentBody, 1, "Isi body.")
		tc.mod(&c)
		if got := Planned(c); got != tc.want {
			t.Errorf("%s: Planned = %v, ingin %v", tc.name, got, tc.want)
		}
	}
}

func TestCombos(t *testing.T) {
	h1 := clip(1, store.SegmentHook, 1, "Hook satu.")
	h2 := clip(2, store.SegmentHook, 2, "Hook dua.")
	b1 := clip(3, store.SegmentBody, 1, "Body satu.")
	b2 := clip(4, store.SegmentBody, 2, "Body dua.")
	b2.DuplicateOf = ptr(b1.ID)
	b3 := clip(5, store.SegmentBody, 3, "Body tiga.")
	b3.Status = store.ClipFailed
	b4 := clip(6, store.SegmentBody, 4, "Body empat.")
	b4.Status = store.ClipQueued
	c1 := clip(7, store.SegmentCTA, 1, "CTA satu.")
	clips := []store.Clip{h1, h2, b1, b2, b3, b4, c1}

	planned := Combos(clips, Planned)
	want := []ComboRef{
		{Key: "1-3-7", Label: "H1-B1-C1", ClipIDs: []int64{1, 3, 7}, Index: 0},
		{Key: "1-6-7", Label: "H1-B4-C1", ClipIDs: []int64{1, 6, 7}, Index: 1},
		{Key: "2-3-7", Label: "H2-B1-C1", ClipIDs: []int64{2, 3, 7}, Index: 2},
		{Key: "2-6-7", Label: "H2-B4-C1", ClipIDs: []int64{2, 6, 7}, Index: 3},
	}
	if !reflect.DeepEqual(planned, want) {
		t.Errorf("Combos(Planned) =\n %+v\ningin\n %+v", planned, want)
	}

	all := Combos(clips, nil)
	if len(all) != 2*4 {
		t.Fatalf("Combos(nil) = %d kombinasi, ingin 8", len(all))
	}
	var keys []string
	for i, r := range all {
		keys = append(keys, r.Key)
		if r.Index != i {
			t.Errorf("Index %d = %d", i, r.Index)
		}
	}
	if wantKeys := []string{"1-3-7", "1-4-7", "1-5-7", "1-6-7", "2-3-7", "2-4-7", "2-5-7", "2-6-7"}; !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("Combos(nil) keys = %v, ingin %v", keys, wantKeys)
	}

	// Dua segmen: segmen kosong bernilai 0 di kunci.
	hc := Combos([]store.Clip{h1, c1}, Planned)
	if len(hc) != 1 || hc[0].Key != "1-0-7" || !reflect.DeepEqual(hc[0].ClipIDs, []int64{1, 7}) || hc[0].Label != "H1-C1" {
		t.Errorf("H+C = %+v", hc)
	}
	// Kurang dari dua segmen terisi (body hanya duplikat/gagal): nil.
	if got := Combos([]store.Clip{h1, b2, b3}, Planned); got != nil {
		t.Errorf("satu segmen = %+v, ingin nil", got)
	}
	if got := Combos(nil, nil); got != nil {
		t.Errorf("tanpa klip = %+v, ingin nil", got)
	}
}
