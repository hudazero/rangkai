// Package combo membuat daftar kombinasi Hook × Body × CTA dan nama file-nya.
package combo

import (
	"fmt"
	"strings"
	"unicode"
)

// Item adalah satu klip yang siap dikombinasikan.
type Item struct {
	ID    int64
	Label string // contoh: "H1"
}

// Combo adalah satu kombinasi. Segmen yang tidak dipakai bernilai nil.
type Combo struct {
	Hook, Body, CTA *Item
}

// Generate membuat semua kombinasi dari klip yang tersedia.
//
//   - Tiga segmen terisi: Hook × Body × CTA.
//   - Dua segmen terisi: kombinasi dua segmen sesuai urutan Hook → Body → CTA.
//   - Kurang dari dua segmen: tidak ada kombinasi.
func Generate(hooks, bodies, ctas []Item) []Combo {
	type bucket struct {
		items []Item
		set   func(*Combo, *Item)
	}
	all := []bucket{
		{hooks, func(c *Combo, it *Item) { c.Hook = it }},
		{bodies, func(c *Combo, it *Item) { c.Body = it }},
		{ctas, func(c *Combo, it *Item) { c.CTA = it }},
	}
	var filled []bucket
	for _, b := range all {
		if len(b.items) > 0 {
			filled = append(filled, b)
		}
	}
	if len(filled) < 2 {
		return nil
	}

	combos := []Combo{{}}
	for _, b := range filled {
		next := make([]Combo, 0, len(combos)*len(b.items))
		for _, c := range combos {
			for i := range b.items {
				nc := c
				b.set(&nc, &b.items[i])
				next = append(next, nc)
			}
		}
		combos = next
	}
	return combos
}

// Parts mengembalikan klip yang dipakai, berurutan Hook → Body → CTA.
func (c Combo) Parts() []Item {
	var parts []Item
	for _, it := range []*Item{c.Hook, c.Body, c.CTA} {
		if it != nil {
			parts = append(parts, *it)
		}
	}
	return parts
}

// Key adalah kunci unik kombinasi berdasarkan ID klip ("hookID-bodyID-ctaID",
// 0 untuk segmen yang tidak dipakai).
func (c Combo) Key() string {
	id := func(it *Item) int64 {
		if it == nil {
			return 0
		}
		return it.ID
	}
	return fmt.Sprintf("%d-%d-%d", id(c.Hook), id(c.Body), id(c.CTA))
}

// Label adalah label kombinasi, misalnya "H1-B2-C3".
func (c Combo) Label() string {
	var labels []string
	for _, p := range c.Parts() {
		labels = append(labels, p.Label)
	}
	return strings.Join(labels, "-")
}

// Filename membuat nama file output, misalnya "serum-glow_H1-B2-C3.mp4".
func Filename(projectName, label string) string {
	return Slug(projectName) + "_" + label + ".mp4"
}

// Slug mengubah teks bebas menjadi nama yang aman untuk file:
// huruf kecil, angka, dan tanda hubung saja.
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	slug := strings.TrimSuffix(b.String(), "-")
	if len(slug) > 60 {
		slug = strings.TrimSuffix(slug[:60], "-")
	}
	if slug == "" {
		return "video"
	}
	return slug
}
