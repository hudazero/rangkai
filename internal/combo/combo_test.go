package combo

import (
	"reflect"
	"testing"
)

func items(prefix string, n int) []Item {
	var out []Item
	for i := 1; i <= n; i++ {
		out = append(out, Item{ID: int64(len(prefix)*100 + i), Label: prefix + string(rune('0'+i))})
	}
	return out
}

func labels(combos []Combo) []string {
	var out []string
	for _, c := range combos {
		out = append(out, c.Label())
	}
	return out
}

func TestGenerateThreeSegments(t *testing.T) {
	got := Generate(items("H", 3), items("B", 3), items("C", 3))
	if len(got) != 27 {
		t.Fatalf("jumlah kombinasi = %d, ingin 27", len(got))
	}
	if got[0].Label() != "H1-B1-C1" || got[1].Label() != "H1-B1-C2" || got[26].Label() != "H3-B3-C3" {
		t.Fatalf("urutan tidak sesuai: %v", labels(got))
	}
	seen := map[string]bool{}
	for _, c := range got {
		if seen[c.Key()] {
			t.Fatalf("kunci ganda: %s", c.Key())
		}
		seen[c.Key()] = true
	}
}

func TestGenerateTwoSegments(t *testing.T) {
	got := Generate(items("H", 2), nil, items("C", 2))
	want := []string{"H1-C1", "H1-C2", "H2-C1", "H2-C2"}
	if !reflect.DeepEqual(labels(got), want) {
		t.Fatalf("label = %v, ingin %v", labels(got), want)
	}
	if got[0].Body != nil || got[0].Key() != "101-0-101" {
		t.Fatalf("segmen kosong harus nil dan bernilai 0 di kunci, dapat key %q", got[0].Key())
	}
}

func TestGenerateNeedsTwoSegments(t *testing.T) {
	if got := Generate(items("H", 3), nil, nil); got != nil {
		t.Fatalf("satu segmen harus menghasilkan nil, dapat %v", labels(got))
	}
	if got := Generate(nil, nil, nil); got != nil {
		t.Fatalf("tanpa klip harus menghasilkan nil")
	}
}

func TestGenerateDoesNotAlias(t *testing.T) {
	hooks := items("H", 2)
	got := Generate(hooks, items("B", 1), nil)
	if got[0].Hook.ID == got[1].Hook.ID {
		t.Fatalf("setiap kombinasi harus menunjuk klip yang berbeda")
	}
}

func TestSlugAndFilename(t *testing.T) {
	cases := map[string]string{
		"Serum Glow":           "serum-glow",
		"  Promo 12.12 !!":     "promo-12-12",
		"Kopi Susu — Aren ☕":   "kopi-susu-aren",
		"!!!":                  "video",
		"Café Déjà Vu":         "caf-d-j-vu",
		"a/b\\c:d*e?f\"g<h>i|": "a-b-c-d-e-f-g-h-i",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, ingin %q", in, got, want)
		}
	}
	if got := Filename("Serum Glow", "H1-B2-C3"); got != "serum-glow_H1-B2-C3.mp4" {
		t.Errorf("Filename = %q", got)
	}
}
