// Package subtitle menyusun subtitle dari segmen transkrip: memecah kalimat
// panjang menjadi potongan pendek yang enak dibaca di video vertikal, lalu
// menulisnya sebagai ASS (untuk dibakar ke video oleh libass) atau SRT.
package subtitle

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Segment adalah satu potongan ucapan dengan waktunya dalam detik, relatif
// terhadap awal klip.
type Segment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// MaxChunkChars adalah panjang maksimal satu tampilan subtitle. Sekitar dua
// baris pendek di layar vertikal.
const MaxChunkChars = 42

// minChunkSec mencegah potongan yang terlalu cepat untuk dibaca.
const minChunkSec = 0.35

// Chunk memecah segmen panjang menjadi potongan paling banyak maxChars
// karakter, di batas kata (diutamakan setelah tanda baca). Waktu tiap
// potongan dibagi sebanding jumlah karakternya, karena Whisper tidak
// memberi waktu per kata. Segmen kosong dibuang dan waktu dipotong ke
// [0, duration] bila duration > 0.
func Chunk(segs []Segment, maxChars int, duration float64) []Segment {
	if maxChars <= 0 {
		maxChars = MaxChunkChars
	}
	var out []Segment
	for _, s := range segs {
		text := strings.Join(strings.Fields(s.Text), " ")
		start, end := s.Start, s.End
		if duration > 0 {
			start = math.Min(math.Max(start, 0), duration)
			end = math.Min(end, duration)
		}
		if text == "" || end-start <= 0 {
			continue
		}
		parts := splitText(text, maxChars)
		total := 0
		for _, p := range parts {
			total += utf8.RuneCountInString(p)
		}
		t := start
		for i, p := range parts {
			share := (end - start) * float64(utf8.RuneCountInString(p)) / float64(total)
			next := t + share
			if i == len(parts)-1 {
				next = end
			}
			out = append(out, Segment{Start: t, End: next, Text: p})
			t = next
		}
	}
	return mergeShort(out, maxChars)
}

func Captions(segs []Segment, duration float64) []Segment {
	lines := Chunk(segs, MaxChunkChars, duration)
	out := lines[:0]
	for _, l := range lines {
		if l.Text = assText(l.Text); l.Text != "" {
			out = append(out, l)
		}
	}
	return out
}

// splitText memecah teks menjadi potongan ≤ maxChars karakter tanpa
// memotong kata. Kata yang lebih panjang dari maxChars tetap utuh.
func splitText(text string, maxChars int) []string {
	if utf8.RuneCountInString(text) <= maxChars {
		return []string{text}
	}
	words := strings.Fields(text)
	var parts []string
	var cur []string
	curLen := 0
	flush := func() {
		if len(cur) > 0 {
			parts = append(parts, strings.Join(cur, " "))
			cur, curLen = nil, 0
		}
	}
	for i, w := range words {
		wl := utf8.RuneCountInString(w)
		if curLen > 0 && curLen+1+wl > maxChars {
			flush()
		}
		if curLen > 0 {
			curLen++
		}
		cur = append(cur, w)
		curLen += wl
		// Potong lebih awal setelah tanda baca bila potongan sudah cukup
		// panjang, supaya satu tampilan berisi satu frasa utuh.
		if endsPhrase(w) && curLen >= maxChars/3 && i < len(words)-1 {
			flush()
		}
	}
	flush()
	return parts
}

func endsPhrase(word string) bool {
	r, _ := utf8.DecodeLastRuneInString(word)
	return strings.ContainsRune(".,!?;:…", r)
}

// mergeShort menggabungkan potongan yang terlalu singkat dengan potongan
// sebelumnya bila masih muat, supaya teks tidak berkedip.
func mergeShort(segs []Segment, maxChars int) []Segment {
	var out []Segment
	for _, s := range segs {
		if n := len(out); n > 0 && s.End-s.Start < minChunkSec {
			prev := &out[n-1]
			joined := prev.Text + " " + s.Text
			if prev.End >= s.Start-0.05 && utf8.RuneCountInString(joined) <= maxChars {
				prev.Text = joined
				prev.End = s.End
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// Style mengatur tampilan subtitle.
type Style struct {
	// Width dan Height adalah ukuran video; dipakai sebagai PlayRes supaya
	// ukuran huruf dan margin dalam piksel video.
	Width, Height int
	Font          string
	FontSize      int
	Outline       int
	MarginV       int
	MarginH       int
}

// DefaultFont tersedia di Windows; di Linux fontconfig memetakannya ke
// font yang mirip (misalnya Liberation Sans) bila terpasang.
const DefaultFont = "Arial"

// StyleFor menghitung gaya bawaan untuk ukuran video: huruf tebal putih
// bergaris hitam, di sepertiga bawah tetapi di atas area tombol aplikasi
// video pendek.
func StyleFor(width, height int) Style {
	short := min(width, height)
	marginV := int(math.Round(float64(height) * 0.08))
	if height > width {
		// Video vertikal: jauhkan dari caption dan tombol di bawah layar.
		marginV = int(math.Round(float64(height) * 0.22))
	}
	return Style{
		Width:    width,
		Height:   height,
		Font:     DefaultFont,
		FontSize: max(16, int(math.Round(float64(short)*0.065))),
		Outline:  max(2, int(math.Round(float64(short)*0.0046))),
		MarginV:  marginV,
		MarginH:  int(math.Round(float64(width) * 0.08)),
	}
}

// ASS menulis segmen sebagai file Advanced SubStation Alpha. Segmen harus
// sudah dipotong (lihat Chunk).
func ASS(segs []Segment, st Style) string {
	return TimelineASSWithWatermark(segs, nil, nil, 0, st)
}

type Title struct {
	StartFrame, EndFrame  int
	Text, Position, Style string
}

type WatermarkText struct {
	Text     string
	Position string
	Opacity  int
}

func TimelineASS(segs []Segment, titles []Title, fps int, st Style) string {
	return TimelineASSWithWatermark(segs, titles, nil, fps, st)
}

func TimelineASSWithWatermark(segs []Segment, titles []Title, wm *WatermarkText, fps int, st Style) string {
	var b strings.Builder
	for _, title := range titles {
		if title.Position == "bottom" {
			ratio := 0.28
			if st.Height > st.Width {
				ratio = 0.30
			}
			st.MarginV = max(st.MarginV, int(math.Round(float64(st.Height)*ratio)))
			break
		}
	}
	wmClean := ""
	if wm != nil {
		wmClean = assText(wm.Text)
	}
	fmt.Fprintf(&b, "[Script Info]\nScriptType: v4.00+\nPlayResX: %d\nPlayResY: %d\n", st.Width, st.Height)
	b.WriteString("WrapStyle: 0\nScaledBorderAndShadow: yes\nYCbCr Matrix: TV.709\n\n")
	b.WriteString("[V4+ Styles]\n")
	b.WriteString("Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, " +
		"Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, " +
		"Alignment, MarginL, MarginR, MarginV, Encoding\n")
	fmt.Fprintf(&b, "Style: Default,%s,%d,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,-1,0,0,0,100,100,0,0,1,%d,0,2,%d,%d,%d,1\n",
		assStyleName(st.Font), st.FontSize, st.Outline, st.MarginH, st.MarginH, st.MarginV)
	if len(titles) > 0 {
		short := float64(min(st.Width, st.Height))
		writeStyle := func(name, foreground, background string, size float64, border, padding int) {
			fmt.Fprintf(&b, "Style: %s,%s,%d,&H00%s,&H000000FF,&H00%s,&H00%s,-1,0,0,0,100,100,0,0,%d,%d,0,5,%d,%d,0,1\n",
				name, assStyleName(st.Font), int(math.Round(short*size)), foreground, background, background, border, padding, st.MarginH, st.MarginH)
		}
		writeStyle("headline", "FFFFFF", "000000", .08, 1, st.Outline)
		writeStyle("badge", "63DAFF", "181818", .066, 3, max(2, int(short*.012)))
		writeStyle("cta", "FFFFFF", "C54B20", .066, 3, max(2, int(short*.012)))
	}
	if wmClean != "" {
		opacity := wm.Opacity
		if opacity == 0 {
			opacity = 75
		} else {
			opacity = min(100, max(15, opacity))
		}
		alpha := int(math.Round(float64(100-opacity) * 255.0 / 100.0))
		outAlpha := min(245, alpha+int(math.Round(float64(255-alpha)*0.25)))
		align := 9
		switch wm.Position {
		case "top-left":
			align = 7
		case "bottom-left":
			align = 1
		case "bottom-right":
			align = 3
		}
		short := float64(min(st.Width, st.Height))
		wmSize := max(16, int(math.Round(short*0.036)))
		wmOutline := max(1, int(math.Round(short*0.003)))
		wmMarginH := max(16, int(math.Round(float64(st.Width)*0.04)))
		wmMarginV := max(16, int(math.Round(float64(st.Height)*0.035)))
		if (wm.Position == "bottom-left" || wm.Position == "bottom-right") && st.Height > st.Width {
			wmMarginV = max(16, int(math.Round(float64(st.Height)*0.12)))
		}
		fmt.Fprintf(&b, "Style: watermark,%s,%d,&H%02XFFFFFF,&H000000FF,&H%02X000000,&H80000000,-1,0,0,0,100,100,0,0,1,%d,1,%d,%d,%d,%d,1\n",
			assStyleName(st.Font), wmSize, alpha, outAlpha, wmOutline, align, wmMarginH, wmMarginH, wmMarginV)
	}
	b.WriteByte('\n')
	b.WriteString("[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")
	for _, s := range segs {
		text := assText(s.Text)
		if text == "" || s.End <= s.Start {
			continue
		}
		fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Default,,0,0,0,,%s\n", assTime(s.Start), assTime(s.End), text)
	}
	for _, t := range titles {
		if fps <= 0 || t.EndFrame <= t.StartFrame {
			continue
		}
		style := "headline"
		if t.Style == "badge" || t.Style == "cta" {
			style = t.Style
		}
		align, y := 5, st.Height/2
		margin := int(math.Round(float64(st.Height) * .08))
		switch t.Position {
		case "top":
			align, y = 8, margin
		case "bottom":
			bottomMargin := margin
			if st.Height > st.Width {
				bottomMargin = int(math.Round(float64(st.Height) * .18))
			}
			align, y = 2, st.Height-bottomMargin
		}
		start := float64(t.StartFrame*100/fps) / 100
		end := float64(t.EndFrame*100/fps) / 100
		fmt.Fprintf(&b, "Dialogue: 1,%s,%s,%s,,0,0,0,,{\\an%d\\pos(%d,%d)}%s\n",
			assTime(start), assTime(max(end, start+.01)), style, align, st.Width/2, y, assText(t.Text))
	}
	if wmClean != "" {
		fmt.Fprintf(&b, "Dialogue: 2,0:00:00.00,9:59:59.00,watermark,,0,0,0,,%s\n", wmClean)
	}
	return b.String()
}

// assTime menulis waktu sebagai H:MM:SS.cc (seperseratus detik).
func assTime(sec float64) string {
	cs := int64(math.Round(math.Max(sec, 0) * 100))
	return fmt.Sprintf("%d:%02d:%02d.%02d", cs/360000, cs/6000%60, cs/100%60, cs%100)
}

// assText membuang karakter yang bermakna khusus di ASS: kurung kurawal
// membuka tag override, garis miring terbalik membuka escape (\N, \h), dan
// baris baru memutus baris Dialogue.
func assText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '{':
			return '('
		case r == '}':
			return ')'
		case r == '\\':
			return '/'
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// assStyleName membuang koma yang akan merusak baris Style.
func assStyleName(font string) string {
	font = strings.TrimSpace(strings.ReplaceAll(font, ",", " "))
	if font == "" {
		return DefaultFont
	}
	return font
}

// SRT menulis segmen sebagai SubRip.
func SRT(segs []Segment) string {
	var b strings.Builder
	n := 0
	for _, s := range segs {
		text := strings.Join(strings.Fields(s.Text), " ")
		if text == "" || s.End <= s.Start {
			continue
		}
		n++
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", n, srtTime(s.Start), srtTime(s.End), text)
	}
	return b.String()
}

func srtTime(sec float64) string {
	ms := int64(math.Round(math.Max(sec, 0) * 1000))
	return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// Text menggabungkan teks semua segmen menjadi satu paragraf.
func Text(segs []Segment) string {
	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		if t := strings.TrimSpace(s.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}
