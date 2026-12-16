package subtitle

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestChunkSplitsLongSegmentsAtWordBoundaries(t *testing.T) {
	segs := []Segment{{Start: 1, End: 7, Text: "  Halo semuanya, hari ini aku mau review serum wajah yang lagi viral banget di TikTok.  "}}
	got := Chunk(segs, 42, 0)
	if len(got) < 2 {
		t.Fatalf("seharusnya dipecah: %+v", got)
	}
	var words []string
	prevEnd := 1.0
	for _, c := range got {
		if n := utf8.RuneCountInString(c.Text); n > 42 {
			t.Errorf("potongan %q terlalu panjang (%d)", c.Text, n)
		}
		if c.Start != prevEnd || c.End <= c.Start {
			t.Errorf("waktu tidak bersambung: %+v (sebelumnya selesai %v)", c, prevEnd)
		}
		prevEnd = c.End
		words = append(words, c.Text)
	}
	if prevEnd != 7 {
		t.Errorf("potongan terakhir selesai %v, ingin 7", prevEnd)
	}
	if strings.Join(words, " ") != "Halo semuanya, hari ini aku mau review serum wajah yang lagi viral banget di TikTok." {
		t.Errorf("teks berubah: %q", words)
	}
	// Potongan pertama berhenti setelah koma, bukan di tengah frasa.
	if got[0].Text != "Halo semuanya," {
		t.Errorf("potongan pertama %q", got[0].Text)
	}
}

func TestChunkClampsAndDropsEmpty(t *testing.T) {
	segs := []Segment{
		{Start: -0.5, End: 1, Text: "awal"},
		{Start: 2, End: 2, Text: "nol"},
		{Start: 2, End: 3, Text: "   "},
		{Start: 3, End: 9, Text: "lewat batas"},
		{Start: 6, End: 8, Text: "di luar klip"},
	}
	got := Chunk(segs, 42, 5)
	if len(got) != 2 || got[0].Start != 0 || got[1].End != 5 {
		t.Fatalf("hasil = %+v", got)
	}
}

func TestChunkMergesTinyPieces(t *testing.T) {
	segs := []Segment{{Start: 0, End: 1, Text: "Oke"}, {Start: 1, End: 1.1, Text: "ya"}}
	got := Chunk(segs, 42, 0)
	if len(got) != 1 || got[0].Text != "Oke ya" || got[0].End != 1.1 {
		t.Fatalf("hasil = %+v", got)
	}
}

func TestASS(t *testing.T) {
	st := StyleFor(1080, 1920)
	if st.FontSize != 70 || st.MarginV != 422 || st.MarginH != 86 || st.Outline != 5 {
		t.Errorf("gaya vertikal = %+v", st)
	}
	out := ASS([]Segment{
		{Start: 0, End: 1.234, Text: "Pakai {\\b1}tag\\N palsu"},
		{Start: 3661.5, End: 3662, Text: "jam\nkedua"},
		{Start: 5, End: 5, Text: "nol"},
	}, st)
	for _, want := range []string{
		"PlayResX: 1080\nPlayResY: 1920\n",
		"Style: Default,Arial,70,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,-1,0,0,0,100,100,0,0,1,5,0,2,86,86,422,1\n",
		"Dialogue: 0,0:00:00.00,0:00:01.23,Default,,0,0,0,,Pakai (/b1)tag/N palsu\n",
		"Dialogue: 0,1:01:01.50,1:01:02.00,Default,,0,0,0,,jam kedua\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ASS tidak memuat %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "Dialogue:") != 2 {
		t.Errorf("segmen tanpa durasi seharusnya dilewati:\n%s", out)
	}

	land := StyleFor(1920, 1080)
	if land.MarginV != 86 || land.FontSize != 70 {
		t.Errorf("gaya mendatar = %+v", land)
	}
	if got := ASS(nil, Style{Width: 10, Height: 10, Font: " , "}); !strings.Contains(got, "Style: Default,Arial,") {
		t.Errorf("font kosong seharusnya jadi Arial:\n%s", got)
	}
}

func TestSRTAndText(t *testing.T) {
	segs := []Segment{{Start: 0.5, End: 2, Text: " satu "}, {Start: 2, End: 2, Text: "nol"}, {Start: 3723.25, End: 3724, Text: "dua"}}
	want := "1\n00:00:00,500 --> 00:00:02,000\nsatu\n\n2\n01:02:03,250 --> 01:02:04,000\ndua\n\n"
	if got := SRT(segs); got != want {
		t.Errorf("SRT =\n%q\ningin\n%q", got, want)
	}
	if got := Text(segs); got != "satu nol dua" {
		t.Errorf("Text = %q", got)
	}
}

func TestTimelineASSWithWatermark(t *testing.T) {
	st := StyleFor(1080, 1920)
	out := TimelineASSWithWatermark(nil, nil, &WatermarkText{
		Text:     "@detogreen.id{bad}",
		Position: "bottom-left",
		Opacity:  60,
	}, 30, st)
	for _, want := range []string{
		"Style: watermark,Arial,",
		"&H66FFFFFF,",
		",1,43,43,230,1",
		"Dialogue: 2,0:00:00.00,9:59:59.00,watermark,,0,0,0,,@detogreen.id(bad)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ASS watermark tidak memuat %q:\n%s", want, out)
		}
	}
	if empty := TimelineASSWithWatermark(nil, nil, &WatermarkText{Text: "   "}, 30, st); strings.Contains(empty, "Style: watermark") {
		t.Errorf("teks kosong seharusnya tidak menulis style watermark:\n%s", empty)
	}
}

func TestTimelineVerticalSafeZone(t *testing.T) {
	titles := []Title{{StartFrame: 0, EndFrame: 60, Text: "Cek Keranjang", Position: "bottom", Style: "headline"}}
	vert := TimelineASSWithWatermark(nil, titles, &WatermarkText{Text: "@detogreen", Position: "bottom-right", Opacity: 75}, 30, StyleFor(1080, 1920))
	if !strings.Contains(vert, ",3,43,43,230,1") {
		t.Errorf("watermark vertikal MarginV harus 230:\n%s", vert)
	}
	if !strings.Contains(vert, `\pos(540,1574)`) {
		t.Errorf("judul bawah vertikal harus di pos(540,1574):\n%s", vert)
	}
	if !strings.Contains(vert, ",2,86,86,576,1") {
		t.Errorf("caption vertikal di atas judul harus MarginV 576:\n%s", vert)
	}

	land := TimelineASSWithWatermark(nil, titles, &WatermarkText{Text: "@detogreen", Position: "bottom-right", Opacity: 75}, 30, StyleFor(1920, 1080))
	if !strings.Contains(land, ",3,77,77,38,1") {
		t.Errorf("watermark mendatar tetap MarginV 38:\n%s", land)
	}
	if !strings.Contains(land, `\pos(960,994)`) {
		t.Errorf("judul bawah mendatar tetap di pos(960,994):\n%s", land)
	}
}
