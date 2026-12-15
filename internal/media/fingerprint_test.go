package media

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// synthFootage membuat sidik jari buatan: n frame dari "adegan" yang
// berubah pelan (pattern menentukan isinya), mulai dari frame ke-start, dan
// amplop suara yang naik-turun (sound=false: datar seperti klip senyap).
func synthFootage(pattern float64, start, n int, sound bool, brightness, noise int) Fingerprint {
	seed := uint32(7)
	frames := make([][]byte, n)
	for i := range frames {
		fr := make([]byte, fpFrameBytes)
		ti := float64(start + i)
		for k := range fr {
			x, y := float64(k%fpSide), float64(k/fpSide)
			v := 128 + 90*math.Sin(x*0.6*pattern+ti*0.15)*math.Cos(y*0.45+ti*0.1*pattern)
			seed = seed*1664525 + 1013904223
			v += float64(brightness) + float64(int(seed>>24)%(2*noise+1)-noise)
			fr[k] = byte(min(255, max(0, v)))
		}
		frames[i] = fr
	}
	audio := make([]float32, n*fpAudioPerFrame)
	for i := range audio {
		ti := float64(start*fpAudioPerFrame + i)
		if sound {
			audio[i] = float32(-30 + 15*math.Sin(ti*0.37*pattern) + 8*math.Sin(ti*0.11))
		} else {
			audio[i] = fpAudioFloor
		}
	}
	return newFingerprint(frames, audio)
}

func TestFingerprintMarshalRoundTrip(t *testing.T) {
	f := synthFootage(1, 0, 20, true, 0, 0)
	data, err := f.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if want := 4 + 4 + 20*fpFrameBytes + 4 + 100*4; len(data) != want {
		t.Errorf("ukuran = %d byte, ingin %d", len(data), want)
	}
	g, err := ParseFingerprint(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Frames) != 20 || len(g.Audio) != 100 || string(g.Frames[7]) != string(f.Frames[7]) || g.Audio[42] != f.Audio[42] {
		t.Fatal("hasil parse berbeda dari aslinya")
	}
	if g.DurationSec() != 5 {
		t.Errorf("DurationSec = %v, ingin 5", g.DurationSec())
	}
	if !SameFootage(f, g) {
		t.Error("sidik jari hasil parse harus sama dengan aslinya")
	}

	for _, bad := range [][]byte{nil, []byte("RFP1"), []byte("XXXX\x00\x00\x00\x00\x00\x00\x00\x00"), data[:len(data)-1], append(data, 0)} {
		if _, err := ParseFingerprint(bad); err == nil {
			t.Errorf("ParseFingerprint(%d byte) harus error", len(bad))
		}
	}
	if _, err := (Fingerprint{Frames: [][]byte{{1, 2}}}).MarshalBinary(); err == nil {
		t.Error("frame berukuran salah harus ditolak")
	}
}

func TestSameFootage(t *testing.T) {
	orig := synthFootage(1, 0, 40, true, 0, 0)
	tests := []struct {
		name string
		b    Fingerprint
		want bool
	}{
		{"diekspor ulang: noise kompresi dan kecerahan beda", synthFootage(1, 0, 40, true, 12, 4), true},
		{"dipotong 0,75 detik di awal", synthFootage(1, 3, 37, true, 0, 2), true},
		{"lebih panjang 0,5 detik", synthFootage(1, 0, 42, true, 0, 0), true},
		{"rekaman lain", synthFootage(1.7, 0, 40, true, 0, 0), false},
		{"rekaman yang sama tetapi bergeser jauh (> 2 detik)", synthFootage(1, 12, 40, true, 0, 0), false},
		{"durasi jauh berbeda", synthFootage(1, 0, 60, true, 0, 0), false},
		{"gambar sama, hanya satu yang bersuara", synthFootage(1, 0, 40, false, 0, 0), false},
		{"kosong", Fingerprint{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SameFootage(orig, tt.b); got != tt.want {
				t.Errorf("SameFootage = %v, ingin %v", got, tt.want)
			}
			if got := SameFootage(tt.b, orig); got != tt.want {
				t.Errorf("SameFootage (dibalik) = %v, ingin %v", got, tt.want)
			}
		})
	}

	// Dua klip senyap dengan gambar sama dianggap rekaman yang sama.
	if !SameFootage(synthFootage(1, 0, 40, false, 0, 0), synthFootage(1, 0, 40, false, 5, 3)) {
		t.Error("dua klip senyap dengan gambar sama harus cocok")
	}
	// Gambar sama, tetapi ucapannya berbeda (take lain di tempat yang sama).
	otherTake := synthFootage(1, 0, 40, true, 0, 0)
	for i := range otherTake.Audio {
		otherTake.Audio[i] = float32(-30 + 15*math.Sin(float64(i)*0.83+2))
	}
	if SameFootage(orig, otherTake) {
		t.Error("take lain dengan suara berbeda tidak boleh dianggap sama")
	}
}

// TestFingerprintWithFFmpeg mengkalibrasi ambang SameFootage dengan file
// sungguhan: rekaman yang sama diekspor ulang (kualitas/ukuran lain, awal
// terpotong) harus cocok; rekaman lain, atau gambar sama dengan suara lain,
// tidak boleh cocok.
func TestFingerprintWithFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("butuh ffmpeg; dilewati dengan -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tools, err := FindTools(ctx, "ffmpeg", "ffprobe")
	if err != nil {
		t.Skipf("ffmpeg tidak tersedia: %v", err)
	}
	dir := t.TempDir()

	const (
		videoA = "testsrc2=size=640x360:rate=30:duration=6"
		videoB = "testsrc=size=640x360:rate=30:duration=6"
		voiceA = "aevalsrc=0.4*sin(2*PI*220*t)*(0.55+0.45*sin(2*PI*0.9*t)*sin(2*PI*2.3*t)):s=44100:d=6"
		voiceB = "aevalsrc=0.4*sin(2*PI*220*t)*(0.55+0.45*sin(2*PI*1.6*t+1)*sin(2*PI*0.5*t)):s=44100:d=6"
	)
	type clip struct {
		name  string
		video string
		audio string // "" = tanpa audio
		extra []string
	}
	clips := []clip{
		{name: "asli", video: videoA, audio: voiceA, extra: []string{"-crf", "18"}},
		{name: "ekspor-ulang", video: videoA, audio: voiceA, extra: []string{"-crf", "36", "-vf", "scale=480:270", "-b:a", "64k"}},
		{name: "awal-terpotong", video: videoA, audio: voiceA, extra: []string{"-crf", "23", "-ss", "0.75"}},
		{name: "take-lain", video: videoA, audio: voiceB, extra: []string{"-crf", "23"}},
		{name: "rekaman-lain", video: videoB, audio: voiceA, extra: []string{"-crf", "23"}},
		{name: "tanpa-suara", video: videoA, extra: []string{"-crf", "23"}},
	}

	prints := map[string]Fingerprint{}
	opts := NormalizeOptions{Width: 360, Height: 640, FPS: 30}
	for _, c := range clips {
		in := filepath.Join(dir, c.name+".mp4")
		args := []string{"-hide_banner", "-v", "error", "-y", "-f", "lavfi", "-i", c.video}
		if c.audio != "" {
			args = append(args, "-f", "lavfi", "-i", c.audio)
		}
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p")
		args = append(args, c.extra...)
		if c.audio != "" {
			args = append(args, "-c:a", "aac")
		}
		args = append(args, in)
		if out, err := exec.CommandContext(ctx, tools.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("membuat %s: %v\n%s", c.name, err, out)
		}

		p, err := tools.Probe(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := tools.Plan(ctx, in, p, true)
		if err != nil {
			t.Fatal(err)
		}
		norm := filepath.Join(dir, c.name+"-norm.mp4")
		if err := tools.Normalize(ctx, in, norm, p, plan, opts); err != nil {
			t.Fatal(err)
		}
		fp, err := tools.Fingerprint(ctx, norm)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(fp.DurationSec()-plan.OutputDuration(p.Duration, opts.FPS)) > 0.3 {
			t.Errorf("%s: durasi sidik jari %.2f, klip %.2f", c.name, fp.DurationSec(), plan.OutputDuration(p.Duration, opts.FPS))
		}
		prints[c.name] = fp
	}

	want := map[string]bool{
		"ekspor-ulang":   true,
		"awal-terpotong": true,
		"take-lain":      false,
		"rekaman-lain":   false,
		"tanpa-suara":    false,
	}
	for name, same := range want {
		mean, p90, lag := footageStats(prints["asli"], prints[name])
		t.Logf("asli vs %-15s jarak rata-rata %.4f, p90 %.4f, geser %d frame, audio %v/%v",
			name, mean, p90, lag, hasSound(prints["asli"].Audio), hasSound(prints[name].Audio))
		if got := SameFootage(prints["asli"], prints[name]); got != same {
			t.Errorf("SameFootage(asli, %s) = %v, ingin %v", name, got, same)
		}
	}
	if !SameFootage(prints["ekspor-ulang"], prints["awal-terpotong"]) {
		t.Error("dua ekspor dari rekaman yang sama harus saling cocok")
	}
}

// footageStats mengembalikan jarak gambar terbaik antar dua sidik jari
// (untuk log kalibrasi), dengan aturan pergeseran yang sama seperti SameFootage.
func footageStats(a, b Fingerprint) (mean, p90 float64, lag int) {
	mean = math.Inf(1)
	na, nb := len(a.Frames), len(b.Frames)
	for l := -fpMaxLagFrames; l <= fpMaxLagFrames; l++ {
		lo, hi := max(0, -l), min(na, nb-l)
		if hi-lo <= 0 || float64(hi-lo) < fpMinOverlap*float64(min(na, nb)) {
			continue
		}
		var d []float64
		for i := lo; i < hi; i++ {
			d = append(d, frameDist(&a.centered[i], &b.centered[i+l]))
		}
		if m := meanOf(d); m < mean {
			mean, p90, lag = m, percentile(d, 0.9), l
		}
	}
	return mean, p90, lag
}

func TestSimilarLook(t *testing.T) {
	orig := synthFootage(1, 0, 40, true, 0, 0)
	for name, tc := range map[string]struct {
		other Fingerprint
		want  bool
	}{
		"rekaman sama":        {orig, true},
		"lebih terang":        {synthFootage(1, 0, 40, true, 12, 4), true},
		"suara lain":          {synthFootage(1, 0, 40, false, 0, 2), true},
		"mulai lebih lambat":  {synthFootage(1, 3, 40, true, 0, 0), true},
		"rekaman lain":        {synthFootage(1.7, 0, 40, true, 0, 0), false},
		"sidik jari kosong":   {Fingerprint{}, false},
		"gambar polos berisi": {newFingerprint([][]byte{make([]byte, fpFrameBytes)}, nil), false},
	} {
		if got := SimilarLook(orig, tc.other); got != tc.want {
			t.Errorf("%s = %v, ingin %v", name, got, tc.want)
		}
		if got := SimilarLook(tc.other, orig); got != tc.want {
			t.Errorf("%s dibalik = %v, ingin %v", name, got, tc.want)
		}
	}
}
