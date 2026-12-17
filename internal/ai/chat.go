package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// maxChatBody membatasi ukuran jawaban chat yang dibaca dari server.
const maxChatBody = 1 << 20

// ErrLLMDisabled dikembalikan bila model teks tidak dikonfigurasi.
var ErrLLMDisabled = errors.New("penilaian AI tidak aktif: RANGKAI_LLM_MODEL kosong")
var ErrNoVideo = errors.New("model tidak menerima video")
var errTempNoVideo = fmt.Errorf("sementara: %w", ErrNoVideo)

// chatMessage adalah satu pesan dalam percakapan gaya OpenAI.
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	Image   string `json:"-"`
	Video   string `json:"-"`
}

func JPEGURL(data []byte) string {
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data)
}

func MP4URL(data []byte) string {
	return "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(data)
}

func (m chatMessage) MarshalJSON() ([]byte, error) {
	if m.Image == "" && m.Video == "" {
		type plain chatMessage
		return json.Marshal(plain(m))
	}
	if m.Video != "" {
		parts := make([]any, 0, 2)
		if m.Content != "" {
			parts = append(parts, map[string]any{"type": "text", "text": m.Content})
		}
		parts = append(parts, map[string]any{
			"type":      "video_url",
			"video_url": map[string]any{"url": m.Video},
		})
		return json.Marshal(map[string]any{"role": m.Role, "content": parts})
	}
	return json.Marshal(wireMessages([]AgentMessage{{Role: m.Role, Content: m.Content, Images: []string{m.Image}}})[0])
}

// responseFormat meminta server menjawab dalam bentuk tertentu (json_object).
type responseFormat struct {
	Type string `json:"type"`
}

// chatRequest adalah body POST /chat/completions. Temperature dan
// ResponseFormat dikosongkan (tidak dikirim) bila server pernah menolaknya.
type chatRequest struct {
	Model              string          `json:"model"`
	Messages           []chatMessage   `json:"messages"`
	MaxTokens          int             `json:"max_tokens,omitempty"`
	Temperature        *float64        `json:"temperature,omitempty"`
	ResponseFormat     *responseFormat `json:"response_format,omitempty"`
	ChatTemplateKwargs map[string]any  `json:"chat_template_kwargs,omitempty"`
}

// chatResponse adalah bagian jawaban /chat/completions yang dipakai.
// Content dibiarkan mentah karena sebagian server mengirimnya sebagai string
// dan sebagian lagi sebagai daftar part (lihat messageText). Error terisi
// bila router membungkus kegagalan upstream di dalam jawaban HTTP 200.
type chatResponse struct {
	Choices []struct {
		Message struct {
			Content          json.RawMessage `json:"content"`
			ReasoningContent string          `json:"reasoning_content"`
			Reasoning        string          `json:"reasoning"`
		} `json:"message"`
	} `json:"choices"`
	Error json.RawMessage `json:"error"`
	Usage struct {
		PromptTokens            int `json:"prompt_tokens"`
		CompletionTokens        int `json:"completion_tokens"`
		CompletionTokensDetails struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

type chatUsage struct {
	PromptTokens     int
	CompletionTokens int
	ReasoningTokens  int
	ReasoningChars   int
}

// chatJSON mengirim percakapan ke /chat/completions dan mengembalikan isi
// jawaban pertama. Memakai temperature 0 dan response_format json_object,
// kecuali server pernah menolaknya.
func (c *Client) canFallback(ctx context.Context, primary string, err error) bool {
	return c != nil && err != nil && ctx.Err() == nil && c.fallbackModel != "" &&
		!strings.EqualFold(c.fallbackModel, primary) && (IsTemporary(err) || IsTimeout(err))
}

func (c *Client) chatJSON(ctx context.Context, msgs []chatMessage) (string, error) {
	if c == nil {
		return "", ErrLLMDisabled
	}
	content, err := c.chatJSONWithModel(ctx, c.llmModel, &c.plainChat, msgs, true)
	if c.canFallback(ctx, c.llmModel, err) {
		if fb, fbErr := c.chatJSONWithModel(ctx, c.fallbackModel, &c.plainFallbackChat, msgs, true); fbErr == nil {
			return fb, nil
		}
	}
	return content, err
}

func (c *Client) chatVisionJSON(ctx context.Context, msgs []chatMessage) (string, error) {
	if c == nil {
		return "", ErrLLMDisabled
	}
	model := c.visionModel
	if model == "" {
		model = c.llmModel
	}
	content, err := c.chatJSONWithModel(ctx, model, &c.plainVisionChat, msgs, false)
	if c.canFallback(ctx, model, err) {
		if fb, fbErr := c.chatJSONWithModel(ctx, c.fallbackModel, &c.plainFallbackVision, msgs, false); fbErr == nil {
			return fb, nil
		}
	}
	return content, err
}

func (c *Client) chatVideoJSON(ctx context.Context, msgs []chatMessage) (string, error) {
	if c == nil {
		return "", ErrLLMDisabled
	}
	model := c.visionModel
	if model == "" {
		model = c.llmModel
	}
	if model == "" {
		return "", ErrLLMDisabled
	}
	plain := c.plainVideoChat.Load()
	content, err := c.chatOnceModel(ctx, model, msgs, plain, false)
	if err != nil && !plain && (rejectsJSONMode(err) || rejectsImage(err)) {
		c.plainVideoChat.Store(true)
		content, err = c.chatOnceModel(ctx, model, msgs, true, false)
	}
	if err != nil && c.canFallback(ctx, model, err) {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
			return "", errTempNoVideo
		}
	}
	if err != nil && rejectsVideo(err) {
		return "", ErrNoVideo
	}
	return content, err
}

func rejectsVideo(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || IsConfigError(err) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	for _, hint := range []string{"context_length", "maximum context", "context length", "too many tokens", "max_tokens"} {
		if strings.Contains(msg, hint) {
			return false
		}
	}
	switch apiErr.Status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnsupportedMediaType,
		http.StatusUnprocessableEntity, http.StatusInternalServerError, http.StatusNotImplemented:
		return true
	}
	return false
}

func (c *Client) chatJSONWithModel(ctx context.Context, model string, plainFlag *atomic.Bool, msgs []chatMessage, text bool) (string, error) {
	if c == nil || model == "" {
		return "", ErrLLMDisabled
	}
	plain := plainFlag.Load()
	content, err := c.chatOnceModel(ctx, model, msgs, plain, text)
	hasImage := len(msgs) > 1 && msgs[1].Image != ""
	if err != nil && !plain && (rejectsJSONMode(err) || (hasImage && rejectsImage(err))) {
		plainFlag.Store(true)
		content, err = c.chatOnceModel(ctx, model, msgs, true, text)
	}
	if err != nil && hasImage && rejectsImage(err) {
		return "", ErrNoVision
	}
	return content, err
}

func rejectsImage(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || IsConfigError(err) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	for _, hint := range []string{"context_length", "maximum context", "context length", "too many tokens", "max_tokens"} {
		if strings.Contains(msg, hint) {
			return false
		}
	}
	switch apiErr.Status {
	case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// chatOnce mengirim satu permintaan chat. Percobaan ulang untuk error
// sementara dan redaksi API key sudah ditangani do/send.
func modelTuning(baseURL, model string) (int, map[string]any) {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(m, "nvidia/nemotron-") {
		if strings.Contains(m, "-vl") {
			return 2048, map[string]any{"enable_thinking": false}
		}
		return 8192, map[string]any{"enable_thinking": false}
	}
	if strings.Contains(strings.ToLower(baseURL), "nvidia.com") {
		return 8192, nil
	}
	return 0, nil
}

func supportsThinkingKwarg(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "nvidia/nemotron-") || strings.HasPrefix(m, "qwen/") || strings.HasPrefix(m, "minimaxai/")
}

func thinkingNeedsPlainJSON(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "minimaxai/")
}

const thinkingMaxTokens = 32768

func (c *Client) textTuning(model string, maxTokens int, kwargs map[string]any) (int, map[string]any, bool) {
	if !supportsThinkingKwarg(model) {
		if c != nil && strings.Contains(strings.ToLower(c.baseURL), "nvidia.com") {
			return max(maxTokens, thinkingMaxTokens), kwargs, false
		}
		return maxTokens, kwargs, false
	}
	if c.llmThinking {
		return max(maxTokens, thinkingMaxTokens), map[string]any{"enable_thinking": true}, true
	}
	return maxTokens, map[string]any{"enable_thinking": false}, false
}

func (c *Client) chatOnceModel(ctx context.Context, model string, msgs []chatMessage, plain, text bool) (string, error) {
	req := chatRequest{Model: model, Messages: msgs}
	req.MaxTokens, req.ChatTemplateKwargs = modelTuning(c.baseURL, model)
	thinking := false
	if text {
		req.MaxTokens, req.ChatTemplateKwargs, thinking = c.textTuning(model, req.MaxTokens, req.ChatTemplateKwargs)
	}
	if !plain {
		zero := 0.0
		req.Temperature = &zero
		if !(thinking && thinkingNeedsPlainJSON(model)) {
			req.ResponseFormat = &responseFormat{Type: "json_object"}
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("menyiapkan permintaan chat: %w", err)
	}

	start := time.Now()
	resp, slotIdx, err := c.doWithSlot(ctx, http.MethodPost, "/chat/completions", "application/json",
		func() io.Reader { return bytes.NewReader(body) })
	if err != nil {
		c.logCall(model, text, thinking, slotIdx, time.Since(start), chatUsage{}, err)
		return "", err
	}
	defer resp.Body.Close()

	content, usage, err := c.parseChatHTTPResponseUsage(ctx, resp.Body)
	c.logCall(model, text, thinking, slotIdx, time.Since(start), usage, err)
	return content, err
}

func (c *Client) logCall(model string, text, thinking bool, slotIdx int, took time.Duration, u chatUsage, err error) {
	kind := "visual"
	if text {
		kind = "teks"
	}
	c.logCallKind(model, kind, thinking, slotIdx, took, u, err)
}

func (c *Client) logCallKind(model, kind string, thinking bool, slotIdx int, took time.Duration, u chatUsage, err error) {
	if c == nil || c.log == nil {
		return
	}
	attrs := []any{
		"model", model,
		"jenis", kind,
		"thinking", thinking,
		"waktu_ms", took.Milliseconds(),
		"token_masuk", u.PromptTokens,
		"token_keluar", u.CompletionTokens,
		"token_berpikir", u.ReasoningTokens,
		"karakter_berpikir", u.ReasoningChars,
	}
	if len(c.keyPool) > 1 && slotIdx >= 0 {
		attrs = append(attrs, "api_slot", slotIdx+1)
	}
	if err != nil {
		attrs = append(attrs, "err", c.redact(err.Error()))
	}
	c.log.Info("panggilan AI", attrs...)
}

func (c *Client) parseChatHTTPResponse(ctx context.Context, body io.Reader) (string, error) {
	content, _, err := c.parseChatHTTPResponseUsage(ctx, body)
	return content, err
}

func (c *Client) parseChatHTTPResponseUsage(ctx context.Context, body io.Reader) (string, chatUsage, error) {
	data, err := c.readChatBody(body)
	if err != nil {
		if ctx.Err() != nil {
			return "", chatUsage{}, ctx.Err()
		}
		return "", chatUsage{}, err
	}

	var out chatResponse
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&out); err != nil {
		return "", chatUsage{}, fmt.Errorf("%w: %s", ErrBadAnswer, c.redact(err.Error()))
	}
	usage := chatUsage{
		PromptTokens:     out.Usage.PromptTokens,
		CompletionTokens: out.Usage.CompletionTokens,
		ReasoningTokens:  out.Usage.CompletionTokensDetails.ReasoningTokens,
	}
	if len(out.Choices) == 0 {
		if hasJSONValue(out.Error) {
			return "", usage, &APIError{Status: embeddedErrorStatus(out.Error), Message: c.errorText(data)}
		}
		return "", usage, fmt.Errorf("%w: jawaban kosong", ErrBadAnswer)
	}
	msg := out.Choices[0].Message
	usage.ReasoningChars = utf8.RuneCountInString(msg.ReasoningContent) + utf8.RuneCountInString(msg.Reasoning)
	content, err := messageText(msg.Content)
	if err != nil {
		return "", usage, fmt.Errorf("%w: %s", ErrBadAnswer, c.redact(err.Error()))
	}
	if i := strings.LastIndex(content, "</think>"); i >= 0 {
		usage.ReasoningChars += utf8.RuneCountInString(content[:i])
	}
	if strings.TrimSpace(content) == "" {
		return "", usage, fmt.Errorf("%w: jawaban kosong", ErrBadAnswer)
	}
	return content, usage, nil
}

// readChatBody membaca body jawaban sukses paling banyak maxChatBody byte.
// Galat saat membaca (koneksi putus, termasuk io.ErrUnexpectedEOF) adalah
// gangguan jaringan sementara (*readError); body yang melebihi batas adalah
// ErrBadAnswer.
func (c *Client) readChatBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxChatBody+1))
	if err != nil {
		return nil, &readError{err: c.netError(err)}
	}
	if len(data) > maxChatBody {
		return nil, fmt.Errorf("%w: jawaban lebih dari %d MB", ErrBadAnswer, maxChatBody>>20)
	}
	return data, nil
}

// messageText mengambil teks dari content jawaban. String dipakai apa
// adanya; daftar part gaya OpenAI ([{"type":"text","text":"..."}]) digabung
// dari part bertipe "text" saja, jadi part lain seperti "thinking" diabaikan.
// null atau kosong menghasilkan "" tanpa error.
func messageText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	switch raw[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", fmt.Errorf("isi jawaban tidak valid: %w", err)
		}
		return s, nil
	case '[':
		var parts []json.RawMessage
		if err := json.Unmarshal(raw, &parts); err != nil {
			return "", fmt.Errorf("daftar part jawaban tidak valid: %w", err)
		}
		var b strings.Builder
		for _, p := range parts {
			var part struct {
				Type string          `json:"type"`
				Text json.RawMessage `json:"text"`
			}
			if json.Unmarshal(p, &part) != nil || part.Type != "text" || len(part.Text) == 0 {
				continue
			}
			var text string
			if err := json.Unmarshal(part.Text, &text); err != nil {
				return "", fmt.Errorf("teks part jawaban tidak valid: %w", err)
			}
			b.WriteString(text)
		}
		return b.String(), nil
	}
	return "", errors.New("isi jawaban bukan teks maupun daftar part")
}

// hasJSONValue melaporkan apakah nilai JSON mentah benar-benar berisi
// sesuatu: bukan kosong, null, false, "" atau {}.
func hasJSONValue(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "false", `""`, "{}":
		return false
	}
	return true
}

// embeddedErrorStatus membaca error.code dari objek error di dalam jawaban
// HTTP 200. Kode berupa angka (atau teks angka) 400-599 dipakai sebagai
// status; selain itu 502, karena kegagalannya datang dari balik router.
func embeddedErrorStatus(raw json.RawMessage) int {
	var e struct {
		Code json.RawMessage `json:"code"`
	}
	if json.Unmarshal(raw, &e) != nil || len(e.Code) == 0 {
		return http.StatusBadGateway
	}
	code := string(e.Code)
	var s string
	if json.Unmarshal(e.Code, &s) == nil {
		code = strings.TrimSpace(s)
	}
	n, err := strconv.Atoi(code)
	if err != nil || n < 400 || n > 599 {
		return http.StatusBadGateway
	}
	return n
}

// jsonModeHints adalah potongan pesan (huruf kecil) yang menandakan server
// menolak temperature atau mode JSON (response_format json_object), dengan
// berbagai cara penulisan.
var jsonModeHints = []string{
	"temperature",
	"response_format",
	"response format",
	"json_object",
	"json_schema",
	"json mode",
}

// rejectsJSONMode melaporkan apakah server menolak permintaan karena
// parameter temperature atau response_format (json_object).
func rejectsJSONMode(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Status != http.StatusBadRequest && apiErr.Status != http.StatusUnprocessableEntity && !wrappedBadRequest(apiErr) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	for _, h := range jsonModeHints {
		if strings.Contains(msg, h) {
			return true
		}
	}
	return false
}
