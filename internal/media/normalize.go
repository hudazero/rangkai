package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// NormalizeOptions adalah format target semua klip dalam satu proyek.
type NormalizeOptions struct {
	Width  int
	Height int
	FPS    int
}

// Parameter encode klip hasil normalisasi. Semua klip memakai parameter yang
// sama persis supaya bisa digabung tanpa encode ulang (-c copy).
const (
	audioSampleRate = 48000
	audioBitrate    = "192k"
	videoPreset     = "veryfast"
	videoCRF        = "20"
	// edgeFadeSamples adalah fade 15 ms di awal dan akhir audio tiap klip,
	// supaya sambungan antar klip tidak berbunyi "klik".
	edgeFadeSamples = 720
)

// Normalize mengubah satu klip ke format seragam:
//   - ukuran persis Width×Height (diperbesar lalu dipotong di tengah, tanpa bar hitam)
//   - FPS tetap
//   - hanya bagian [pl.Start, pl.Start+pl.Duration] yang dipakai (jeda senyap
//     di tepi sudah dipangkas oleh Plan)
//   - audio stereo 48 kHz, dikuatkan pl.GainDB lalu dibatasi limiter di
//     -1.5 dBFS, dengan fade sangat pendek di kedua ujung
//   - klip tanpa audio diberi audio senyap, supaya audio tidak bergeser saat digabung
//   - durasi dibulatkan ke kelipatan frame, lalu video dan audio dipotong atau
//     diperpanjang ke durasi itu persis
//
// Poin terakhir penting untuk Concat (-c copy): demuxer concat menggeser klip
// berikutnya sejauh stream terpanjang. Kalau audio sedikit lebih panjang dari
// video, terjadi celah video di sambungan dan hasilnya menjadi VFR.
//
// Hasil ditulis ke out (format MP4).
func (t Tools) Normalize(ctx context.Context, in, out string, p Probe, pl Plan, o NormalizeOptions) error {
	args, err := normalizeArgs(in, out, p, pl, o)
	if err != nil {
		return err
	}
	_, err = run(ctx, t.FFmpeg, args...)
	return err
}

func normalizeArgs(in, out string, p Probe, pl Plan, o NormalizeOptions) ([]string, error) {
	if p.Duration <= 0 {
		return nil, errors.New("durasi video tidak terbaca")
	}
	if o.Width <= 0 || o.Height <= 0 || o.FPS <= 0 {
		return nil, fmt.Errorf("ukuran target tidak valid: %dx%d @ %d fps", o.Width, o.Height, o.FPS)
	}

	frames, samples := targetLength(pl.length(p.Duration), o.FPS)
	w, h := strconv.Itoa(o.Width), strconv.Itoa(o.Height)
	rate := strconv.Itoa(audioSampleRate)

	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-y"}
	if pl.trimmed(p.Duration) {
		args = append(args, seekArgs(pl.Start, pl.Duration)...)
	}
	args = append(args, "-i", in)

	// FFmpeg otomatis memutar video sesuai metadata rotasi ponsel saat decode,
	// jadi filter di bawah bekerja pada gambar yang sudah tegak.
	// tpad mengulang frame terakhir bila video kurang beberapa frame dari
	// target, lalu trim memotongnya tepat di jumlah frame target.
	filter := fmt.Sprintf(
		"[0:%d]fps=%d,scale=%s:%s:force_original_aspect_ratio=increase,crop=%s:%s,setsar=1,format=yuv420p,"+
			"tpad=stop_mode=clone:stop=%d,trim=end_frame=%d[v]",
		p.VideoIndex, o.FPS, w, h, w, h, frames, frames)

	// Audio dipotong atau diisi senyap sampai jumlah sampel target.
	fit := fmt.Sprintf("apad=whole_len=%d,atrim=end_sample=%d", samples, samples)
	if p.HasAudio() {
		// async + first_pts mengisi celah dan awal audio yang terlambat dengan senyap.
		// Penguatan dihitung dari pengukuran dua langkah (Plan), jadi dinamika
		// suara tidak diubah; limiter hanya menahan puncak. level=0 mematikan
		// penyesuaian level otomatis alimiter, latency=1 mengompensasi jeda
		// lookahead-nya supaya audio tidak bergeser dari video.
		chain := "aresample=async=1:first_pts=0,"
		if pl.GainDB != 0 {
			chain += fmt.Sprintf("volume=%.2fdB,", pl.GainDB)
		}
		chain += fmt.Sprintf("alimiter=limit=%g:attack=5:release=50:level=0:latency=1,", peakLimit)
		chain += fmt.Sprintf("aresample=%s,aformat=sample_fmts=fltp:channel_layouts=stereo,%s", rate, fit)
		if samples >= 4*edgeFadeSamples {
			chain += fmt.Sprintf(",afade=t=in:ns=%d,afade=t=out:start_sample=%d:ns=%d",
				edgeFadeSamples, samples-edgeFadeSamples, edgeFadeSamples)
		}
		filter += fmt.Sprintf(";[0:%d]%s[a]", p.AudioIndex, chain)
	} else {
		filter += fmt.Sprintf(";anullsrc=r=%s:cl=stereo,%s[a]", rate, fit)
	}

	args = append(args, "-filter_complex", filter, "-map", "[v]", "-map", "[a]")
	args = append(args, videoEncodeArgs(o.FPS)...)
	args = append(args, "-c:a", "aac", "-b:a", audioBitrate, "-ar", rate, "-ac", "2")
	args = append(args, mp4Args(out)...)
	return args, nil
}

// videoEncodeArgs adalah parameter encode video semua klip. Klip yang
// dibakari subtitle harus memakai parameter yang sama persis dengan hasil
// Normalize supaya tetap bisa digabung dengan -c copy.
func videoEncodeArgs(fps int) []string {
	return []string{
		"-c:v", "libx264", "-preset", videoPreset, "-crf", videoCRF, "-profile:v", "high", "-pix_fmt", "yuv420p",
		"-g", strconv.Itoa(fps * 2),
	}
}

// mp4Args menutup perintah ffmpeg yang menulis klip MP4 seragam.
//
// -movie_timescale 90000: edit list MP4 memakai skala waktu film, yang
// bawaannya 1/1000 detik. Durasi 44 frame di 30 fps (1,4667 dtk) lalu
// tercatat 1,466 atau 1,467 dtk, dan klip hasil encode ulang (subtitle)
// bisa 1 ms lebih pendek. Concat menggeser klip berikutnya sejauh durasi
// itu, jadi sambungannya tidak lagi rata. Dengan 90 kHz durasinya persis.
func mp4Args(out string) []string {
	return []string{
		"-video_track_timescale", "90000", "-movie_timescale", "90000",
		"-map_metadata", "-1", "-map_chapters", "-1",
		"-movflags", "+faststart",
		"-f", "mp4", out,
	}
}

// targetLength menghitung panjang klip hasil normalisasi: durasi dibulatkan
// ke frame terdekat (minimal satu frame). Jumlah sampel audio dibulatkan ke
// bawah, jadi audio tidak pernah lebih panjang dari video. Untuk FPS yang
// membagi habis 48000 (24, 25, 30, 60, ...) keduanya sama panjang persis.
func targetLength(duration float64, fps int) (frames, samples int) {
	frames = max(1, int(math.Round(duration*float64(fps))))
	samples = frames * audioSampleRate / fps
	return frames, samples
}

// length mengembalikan durasi bagian file yang dipakai.
func (pl Plan) length(total float64) float64 {
	if pl.Duration <= 0 {
		return max(0, total-pl.Start)
	}
	return min(pl.Duration, max(0, total-pl.Start))
}

// trimmed melaporkan apakah Plan memotong file asli.
func (pl Plan) trimmed(total float64) bool {
	return pl.Start > 0 || (pl.Duration > 0 && pl.Duration < total)
}

// OutputDuration adalah durasi klip hasil Normalize: bagian yang dipakai,
// dibulatkan ke kelipatan frame.
func (pl Plan) OutputDuration(total float64, fps int) float64 {
	frames, _ := targetLength(pl.length(total), fps)
	return float64(frames) / float64(fps)
}
