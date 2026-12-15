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
)

// maxChatBody membatasi ukuran jawaban chat yang dibaca dari server.
const maxChatBody = 1 << 20

// ErrLLMDisabled dikembalikan bila model teks tidak dikonfigurasi.
var ErrLLMDisabled = errors.New("penilaian AI tidak aktif: RANGKAI_LLM_MODEL kosong")

// chatMessage adalah satu pesan dalam percakapan gaya OpenAI.
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	Image   string `json:"-"`
}

func JPEGURL(data []byte) string {
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data)
}

func (m chatMessage) MarshalJSON() ([]byte, error) {
	if m.Image == "" {
		type plain chatMessage
		return json.Marshal(plain(m))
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
	Model          string          `json:"model"`
	Messages       []chatMessage   `json:"messages"`
	Temperature    *float64        `json:"temperature,omitempty"`
	ResponseFormat *responseFormat `json:"response_format,omitempty"`
}

// chatResponse adalah bagian jawaban /chat/completions yang dipakai.
// Content dibiarkan mentah karena sebagian server mengirimnya sebagai string
// dan sebagian lagi sebagai daftar part (lihat messageText). Error terisi
// bila router membungkus kegagalan upstream di dalam jawaban HTTP 200.
type chatResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error json.RawMessage `json:"error"`
}

// chatJSON mengirim percakapan ke /chat/completions dan mengembalikan isi
// jawaban pertama. Memakai temperature 0 dan response_format json_object,
// kecuali server pernah menolaknya.
func (c *Client) chatJSON(ctx context.Context, msgs []chatMessage) (string, error) {
	if !c.LLMEnabled() {
		return "", ErrLLMDisabled
	}
	plain := c.plainChat.Load()
	content, err := c.chatOnce(ctx, msgs, plain)
	if err != nil && !plain && rejectsJSONMode(err) {
		// Tidak semua model menerima kedua parameter itu. Pilihan ini diingat
		// supaya penolakan yang sama tidak terulang di setiap panggilan.
		c.plainChat.Store(true)
		content, err = c.chatOnce(ctx, msgs, true)
	}
	if err != nil && len(msgs) > 1 && msgs[1].Image != "" && rejectsImage(err) {
		return "", ErrNoVision
	}
	return content, err
}

func rejectsImage(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || IsConfigError(err) {
		return false
	}
	switch apiErr.Status {
	case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// chatOnce mengirim satu permintaan chat. Percobaan ulang untuk error
// sementara dan redaksi API key sudah ditangani do/send.
func (c *Client) chatOnce(ctx context.Context, msgs []chatMessage, plain bool) (string, error) {
	req := chatRequest{Model: c.llmModel, Messages: msgs}
	if !plain {
		zero := 0.0
		req.Temperature = &zero
		req.ResponseFormat = &responseFormat{Type: "json_object"}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("menyiapkan permintaan chat: %w", err)
	}

	resp, err := c.do(ctx, http.MethodPost, "/chat/completions", "application/json",
		func() io.Reader { return bytes.NewReader(body) })
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	data, err := c.readChatBody(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}

	// Body sudah terbaca utuh, jadi JSON yang rusak atau terpotong di sini
	// memang jawaban yang rusak, bukan gangguan jaringan. Decoder dipakai
	// (bukan Unmarshal) supaya teks sisa di belakang objek diabaikan.
	var out chatResponse
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&out); err != nil {
		return "", fmt.Errorf("%w: %s", ErrBadAnswer, c.redact(err.Error()))
	}
	if len(out.Choices) == 0 {
		if hasJSONValue(out.Error) {
			// Router membungkus kegagalan upstream (misalnya kuota habis)
			// sebagai HTTP 200. Diperlakukan seperti respons error biasa supaya
			// 429/5xx menjeda penilaian dan pesan server tidak hilang.
			return "", &APIError{Status: embeddedErrorStatus(out.Error), Message: c.errorText(data)}
		}
		return "", fmt.Errorf("%w: jawaban kosong", ErrBadAnswer)
	}
	content, err := messageText(out.Choices[0].Message.Content)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrBadAnswer, c.redact(err.Error()))
	}
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("%w: jawaban kosong", ErrBadAnswer)
	}
	return content, nil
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
	if apiErr.Status != http.StatusBadRequest && apiErr.Status != http.StatusUnprocessableEntity {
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
