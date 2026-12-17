package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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
	if isOmniSTTModel(c.sttModel) {
		return c.transcribeOmni(ctx, audio, opts)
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

	resp, err := c.doSTT(ctx, "POST", "/audio/transcriptions", mw.FormDataContentType(),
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

func isOmniSTTModel(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "omni")
}

type omniAudioRequest struct {
	Model              string         `json:"model"`
	MaxTokens          int            `json:"max_tokens,omitempty"`
	Temperature        *float64       `json:"temperature,omitempty"`
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
	Messages           []any          `json:"messages"`
}

func (c *Client) transcribeOmni(ctx context.Context, audio []byte, opts TranscribeOptions) (Transcript, error) {
	wavBytes := audio
	if len(audio) < 4 || string(audio[:4]) != "RIFF" {
		ffmpegBin := c.ffmpegPath
		if ffmpegBin == "" {
			ffmpegBin = "ffmpeg"
		}
		cmd := exec.CommandContext(ctx, ffmpegBin,
			"-hide_banner", "-nostdin", "-v", "error",
			"-i", "pipe:0",
			"-ac", "1", "-ar", "16000",
			"-c:a", "pcm_s16le", "-f", "wav", "pipe:1",
		)
		cmd.Stdin = bytes.NewReader(audio)
		var out, errBuf bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return Transcript{}, ctx.Err()
			}
			return Transcript{}, fmt.Errorf("mengubah audio ke wav: %w", err)
		}
		wavBytes = out.Bytes()
		if len(wavBytes) == 0 {
			return Transcript{}, errors.New("mengubah audio ke wav: hasil kosong")
		}
	}

	wavDur := 0.0
	if len(wavBytes) > 44 {
		wavDur = float64(len(wavBytes)-44) / 32000.0
	}

	prompt := `Transkrip ucapan manusia dalam audio ini apa adanya tanpa menerjemahkan. Jangan mengarang teks bila hanya hening, musik, atau suara latar tanpa ucapan. Jawab HANYA satu objek JSON valid {"language":"id","text":"...","segments":[{"start":0.0,"end":2.5,"text":"..."}]}. Bila tidak ada ucapan manusia, jawab {"language":"","text":"","segments":[]}.`
	if opts.Language != "" {
		prompt += " Bahasa: " + opts.Language + "."
	}
	if opts.Prompt != "" {
		prompt += " Konteks ejaan: " + opts.Prompt + "."
	}

	zero := 0.0
	req := omniAudioRequest{
		Model:       c.sttModel,
		MaxTokens:   1024,
		Temperature: &zero,
		Messages: []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": prompt},
					map[string]any{
						"type": "input_audio",
						"input_audio": map[string]any{
							"data":   base64.StdEncoding.EncodeToString(wavBytes),
							"format": "wav",
						},
					},
				},
			},
		},
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.sttModel)), "nvidia/nemotron-") {
		req.ChatTemplateKwargs = map[string]any{"enable_thinking": false}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Transcript{}, fmt.Errorf("menyiapkan permintaan audio: %w", err)
	}

	start := time.Now()
	resp, slotIdx, err := c.doSTTWithSlot(ctx, http.MethodPost, "/chat/completions", "application/json",
		func() io.Reader { return bytes.NewReader(body) })
	if err != nil {
		c.logCallKind(c.sttModel, "stt", false, slotIdx, time.Since(start), chatUsage{}, err)
		return Transcript{}, err
	}
	defer resp.Body.Close()

	text, usage, err := c.parseChatHTTPResponseUsage(ctx, resp.Body)
	c.logCallKind(c.sttModel, "stt", false, slotIdx, time.Since(start), usage, err)
	if err != nil {
		return Transcript{}, err
	}

	search := text
	if i := strings.LastIndex(text, "</think>"); i >= 0 {
		search = text[i+len("</think>"):]
	}

	var raw struct {
		Language string    `json:"language"`
		Duration float64   `json:"duration"`
		Text     string    `json:"text"`
		Segments []Segment `json:"segments"`
	}
	decoded := false
	pos := 0
	for range maxJSONStarts {
		i := strings.IndexByte(search[pos:], '{')
		if i < 0 {
			break
		}
		pos += i
		var obj map[string]json.RawMessage
		if json.NewDecoder(strings.NewReader(search[pos:])).Decode(&obj) == nil {
			_, hasText := lookupKey(obj, "text")
			_, hasSegs := lookupKey(obj, "segments")
			_, hasLang := lookupKey(obj, "language")
			if (hasText || hasSegs || hasLang) && json.NewDecoder(strings.NewReader(search[pos:])).Decode(&raw) == nil {
				decoded = true
				break
			}
		}
		pos++
	}
	if !decoded {
		return Transcript{}, ErrBadAnswer
	}

	dur := raw.Duration
	if dur <= 0 {
		dur = wavDur
	}

	segs := make([]Segment, 0, len(raw.Segments))
	for _, s := range raw.Segments {
		s.Text = strings.TrimSpace(s.Text)
		if s.Text == "" {
			continue
		}
		if s.End <= s.Start && len(raw.Segments) == 1 && dur > s.Start {
			s.End = dur
		}
		if s.End <= s.Start {
			continue
		}
		segs = append(segs, s)
	}

	fullText := strings.TrimSpace(raw.Text)
	if fullText != "" && len(segs) == 0 {
		end := dur
		if end <= 0 {
			end = 2.0
		}
		segs = append(segs, Segment{Start: 0, End: end, Text: fullText})
	}
	if fullText == "" && len(segs) > 0 {
		parts := make([]string, len(segs))
		for i, s := range segs {
			parts[i] = s.Text
		}
		fullText = strings.Join(parts, " ")
	}
	if len(segs) == 0 {
		return Transcript{Duration: dur, Segments: []Segment{}}, nil
	}
	lang := languageCode(raw.Language)
	if lang == "" {
		lang = "id"
	}
	return Transcript{Language: lang, Duration: dur, Text: fullText, Segments: segs}, nil
}

func IsWhisperPhantom(lang, text string, noSpeechProb, avgLogprob float64, lufs *float64) bool {
	trimmed := strings.TrimFunc(strings.ToLower(strings.TrimSpace(text)), func(r rune) bool {
		return strings.ContainsRune(".,!?;:-–—…'\"`♪♫()[] ", r)
	})
	if trimmed == "" {
		return true
	}
	phantoms := []string{
		"thank you for watching",
		"thanks for watching",
		"subtitles by",
		"amara.org",
		"terima kasih telah menonton",
		"terima kasih sudah menonton",
		"시청해주셔서",
		"ご視聴ありがとうございました",
		"mbc 뉴스",
		"подписывайтесь",
	}
	quietTrack := lufs != nil && *lufs < -28.0
	for _, p := range phantoms {
		if strings.Contains(trimmed, p) && (noSpeechProb > 0.25 || avgLogprob < -0.7 || (lufs != nil && *lufs < -25.0)) {
			return true
		}
	}
	rawLang := strings.ToLower(strings.TrimSpace(lang))
	code := languageCode(lang)
	switch code {
	case "", "id", "ms", "en", "jw", "su":
	default:
		if _, known := languages[rawLang]; !known && len(rawLang) > 2 {
			return true
		}
		if quietTrack || (lufs != nil && *lufs < -20.0) || noSpeechProb > 0.15 || avgLogprob < -0.55 {
			return true
		}
	}
	if quietTrack && (noSpeechProb > 0.45 || avgLogprob < -0.85) {
		return true
	}
	return false
}
