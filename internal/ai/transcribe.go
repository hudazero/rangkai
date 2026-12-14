package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
)

// MaxAudioBytes adalah batas ukuran file audio yang dikirim untuk transkrip
// (batas umum Whisper API adalah 25 MB).
const MaxAudioBytes = 24 << 20

// ErrSTTDisabled dikembalikan bila model STT tidak dikonfigurasi.
var ErrSTTDisabled = errors.New("transkrip tidak aktif: RANGKAI_STT_MODEL kosong")

// TranscribeOptions mengatur satu permintaan transkrip.
type TranscribeOptions struct {
	// Language adalah kode ISO-639-1 (misalnya "id"). Kosong berarti
	// dideteksi otomatis. Hati-hati: memaksa bahasa yang berbeda dari suara
	// aslinya membuat Whisper menerjemahkan.
	Language string
	// Prompt adalah konteks opsional, misalnya nama produk, supaya ejaan
	// istilah khusus lebih tepat.
	Prompt string
}

// Segment adalah satu potongan ucapan dengan waktunya (detik).
type Segment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
	// AvgLogprob dan NoSpeechProb dipakai untuk menyaring halusinasi
	// Whisper di bagian tanpa suara.
	AvgLogprob   float64 `json:"avg_logprob"`
	NoSpeechProb float64 `json:"no_speech_prob"`
}

// LikelySilence memakai aturan bawaan Whisper: peluang "tanpa suara" tinggi
// dan keyakinan teks rendah berarti segmen ini kemungkinan halusinasi.
func (s Segment) LikelySilence() bool {
	return s.NoSpeechProb > 0.6 && s.AvgLogprob < -1
}

// Transcript adalah hasil transkrip satu file audio.
type Transcript struct {
	// Language adalah kode ISO-639-1 bila dikenali, atau nama bahasa dari
	// server dalam huruf kecil.
	Language string
	Duration float64
	Text     string
	Segments []Segment
}

// Transcribe mengirim file audio ke {BaseURL}/audio/transcriptions dan
// mengembalikan teks beserta segmennya. Bila bahasa terdeteksi Melayu,
// transkrip diulang dengan bahasa Indonesia karena Whisper sering keliru
// menebak bahasa Indonesia sebagai Melayu.
func (c *Client) Transcribe(ctx context.Context, audioPath string, opts TranscribeOptions) (Transcript, error) {
	if !c.STTEnabled() {
		return Transcript{}, ErrSTTDisabled
	}
	audio, err := os.ReadFile(audioPath)
	if err != nil {
		return Transcript{}, fmt.Errorf("membaca audio: %w", err)
	}
	if len(audio) == 0 {
		return Transcript{}, errors.New("file audio kosong")
	}
	if len(audio) > MaxAudioBytes {
		return Transcript{}, fmt.Errorf("audio terlalu besar untuk ditranskrip (%d MB, maksimal %d MB)",
			len(audio)>>20, MaxAudioBytes>>20)
	}

	t, err := c.transcribeOnce(ctx, filepath.Base(audioPath), audio, opts)
	if err != nil {
		return Transcript{}, err
	}
	if opts.Language == "" && t.Language == "ms" {
		opts.Language = "id"
		if again, err := c.transcribeOnce(ctx, filepath.Base(audioPath), audio, opts); err == nil {
			again.Language = "id"
			return again, nil
		} else if ctx.Err() != nil {
			return Transcript{}, ctx.Err()
		}
		// Bila percobaan kedua gagal, hasil pertama tetap lebih berguna
		// daripada error.
	}
	return t, nil
}

func (c *Client) transcribeOnce(ctx context.Context, filename string, audio []byte, opts TranscribeOptions) (Transcript, error) {
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	fields := [][2]string{
		{"model", c.sttModel},
		{"response_format", "verbose_json"},
		{"temperature", "0"},
	}
	if opts.Language != "" {
		fields = append(fields, [2]string{"language", opts.Language})
	}
	if opts.Prompt != "" {
		fields = append(fields, [2]string{"prompt", opts.Prompt})
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return Transcript{}, fmt.Errorf("menyiapkan form transkrip: %w", err)
		}
	}
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return Transcript{}, fmt.Errorf("menyiapkan form transkrip: %w", err)
	}
	if _, err := part.Write(audio); err != nil {
		return Transcript{}, fmt.Errorf("menyiapkan form transkrip: %w", err)
	}
	if err := mw.Close(); err != nil {
		return Transcript{}, fmt.Errorf("menyiapkan form transkrip: %w", err)
	}
	body := form.Bytes()

	resp, err := c.do(ctx, "POST", "/audio/transcriptions", mw.FormDataContentType(),
		func() io.Reader { return bytes.NewReader(body) })
	if err != nil {
		return Transcript{}, err
	}
	defer resp.Body.Close()

	var raw struct {
		Language string    `json:"language"`
		Duration float64   `json:"duration"`
		Text     string    `json:"text"`
		Segments []Segment `json:"segments"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&raw); err != nil {
		return Transcript{}, fmt.Errorf("membaca hasil transkrip: %w", err)
	}

	t := Transcript{
		Language: languageCode(raw.Language),
		Duration: raw.Duration,
		Text:     strings.TrimSpace(raw.Text),
		Segments: make([]Segment, 0, len(raw.Segments)),
	}
	for _, s := range raw.Segments {
		s.Text = strings.TrimSpace(s.Text)
		if s.Text == "" || s.End <= s.Start {
			continue
		}
		t.Segments = append(t.Segments, s)
	}
	return t, nil
}

// languages memetakan nama bahasa dari Whisper (verbose_json memakai nama
// lengkap, misalnya "English" atau "indonesian") ke kode ISO-639-1.
var languages = map[string]string{
	"indonesian": "id", "malay": "ms", "english": "en", "javanese": "jw",
	"sundanese": "su", "chinese": "zh", "japanese": "ja", "korean": "ko",
	"arabic": "ar", "thai": "th", "vietnamese": "vi", "tagalog": "tl",
	"hindi": "hi", "spanish": "es", "portuguese": "pt", "french": "fr",
	"german": "de", "russian": "ru", "italian": "it", "dutch": "nl",
	"turkish": "tr",
}

func languageCode(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if code, ok := languages[n]; ok {
		return code
	}
	return n
}
