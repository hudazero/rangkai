package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
)

// agentTemperature adalah temperature untuk ronde agen. Sedikit di atas nol
// supaya jawaban tidak kaku, tetapi tetap stabil untuk pemanggilan alat.
const agentTemperature = 0.2

// maxBrokenArgs membatasi panjang argumen rusak yang diteruskan ke validasi alat.
const maxBrokenArgs = 200

// ToolDef adalah definisi alat untuk tool calling gaya OpenAI.
type ToolDef struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON Schema objek
}

// ToolCall adalah permintaan model memanggil alat.
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage // selalu objek JSON (string argumen sudah di-decode)
}

// AgentMessage adalah satu pesan riwayat agen.
type AgentMessage struct {
	Role       string // system|user|assistant|tool
	Content    string
	ToolCalls  []ToolCall // hanya assistant
	ToolCallID string     // hanya tool
	Images     []string   // data URL "data:image/jpeg;base64,…"; hanya user
}

// AgentReply adalah jawaban satu ronde.
type AgentReply struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
}

// ErrNoVision menandai model yang menolak pesan bergambar.
var ErrNoVision = errors.New("model tidak menerima gambar")

// toolWireMessage adalah bentuk pesan agen di body permintaan. Content berisi
// string, nil (assistant dengan tool_calls tanpa teks), atau daftar part
// untuk pesan bergambar.
type toolWireMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"`
	ToolCalls  []toolWireCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

// toolWireCall adalah satu pemanggilan alat di pesan assistant. Arguments
// dikirim sebagai string JSON sesuai standar OpenAI.
type toolWireCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function toolWireFunction `json:"function"`
}

type toolWireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// toolWireDef adalah definisi alat di body permintaan.
type toolWireDef struct {
	Type     string          `json:"type"`
	Function toolWireDefFunc `json:"function"`
}

type toolWireDefFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// toolWireRequest adalah body POST /chat/completions untuk agen. Tanpa
// response_format; Tools dihilangkan bila kosong supaya model wajib menjawab
// dengan teks.
type toolWireRequest struct {
	Model              string            `json:"model"`
	Messages           []toolWireMessage `json:"messages"`
	Tools              []toolWireDef     `json:"tools,omitempty"`
	MaxTokens          int               `json:"max_tokens,omitempty"`
	Temperature        *float64          `json:"temperature,omitempty"`
	ChatTemplateKwargs map[string]any    `json:"chat_template_kwargs,omitempty"`
}

// toolWirePart adalah satu part content bergambar.
type toolWirePart struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	ImageURL *toolWireImageURL `json:"image_url,omitempty"`
}

type toolWireImageURL struct {
	URL string `json:"url"`
}

// toolWireResponse adalah bagian jawaban yang dipakai agen. Arguments dibiarkan
// mentah karena sebagian server mengirim string JSON dan sebagian objek.
type toolWireResponse struct {
	Choices []struct {
		Message struct {
			Content   json.RawMessage `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error json.RawMessage `json:"error"`
}

// emptyParams dipakai bila definisi alat tidak membawa skema parameter.
var emptyParams = json.RawMessage(`{"type":"object","properties":{}}`)

// ChatTools mengirim satu ronde chat dengan alat. tools kosong = tanpa
// field "tools" (memaksa jawaban teks). Semua galat yang dikembalikan sudah
// disamarkan dari API key.
func (c *Client) ChatTools(ctx context.Context, msgs []AgentMessage, tools []ToolDef) (AgentReply, error) {
	if !c.LLMEnabled() {
		return AgentReply{}, ErrLLMDisabled
	}
	req := toolWireRequest{Model: c.llmModel, Messages: wireMessages(msgs), Tools: wireTools(tools)}

	plain := c.plainChat.Load()
	reply, err := c.chatToolsOnce(ctx, req, plain)
	if err != nil && !plain && rejectsJSONMode(err) {
		// Server menolak temperature; pilihan ini diingat bersama chatJSON.
		c.plainChat.Store(true)
		reply, err = c.chatToolsOnce(ctx, req, true)
	}
	if err != nil && c.canFallback(ctx, c.llmModel, err) {
		fbReq := req
		fbReq.Model = c.fallbackModel
		fbPlain := c.plainFallbackChat.Load()
		fbReply, fbErr := c.chatToolsOnce(ctx, fbReq, fbPlain)
		if fbErr != nil && !fbPlain && rejectsJSONMode(fbErr) {
			c.plainFallbackChat.Store(true)
			fbReply, fbErr = c.chatToolsOnce(ctx, fbReq, true)
		}
		if fbErr == nil {
			return fbReply, nil
		}
	}
	if err != nil {
		if hasImages(msgs) && rejectsImage(err) {
			var apiErr *APIError
			errors.As(err, &apiErr)
			err = fmt.Errorf("%w: %s", ErrNoVision, apiErr.Message)
		}
		return AgentReply{}, c.redactErr(err)
	}
	return reply, nil
}

// chatToolsOnce mengirim satu permintaan agen. Percobaan ulang untuk error
// sementara ditangani do/send.
func (c *Client) chatToolsOnce(ctx context.Context, req toolWireRequest, plain bool) (AgentReply, error) {
	if plain {
		req.Temperature = nil
		req.MaxTokens = 0
		req.ChatTemplateKwargs = nil
	} else {
		t := agentTemperature
		req.Temperature = &t
		req.MaxTokens, req.ChatTemplateKwargs = modelTuning(c.baseURL, req.Model)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return AgentReply{}, fmt.Errorf("menyiapkan permintaan agen: %w", err)
	}

	resp, err := c.do(ctx, http.MethodPost, "/chat/completions", "application/json",
		func() io.Reader { return bytes.NewReader(body) })
	if err != nil {
		return AgentReply{}, err
	}
	defer resp.Body.Close()

	data, err := c.readChatBody(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return AgentReply{}, ctx.Err()
		}
		return AgentReply{}, err
	}

	var out toolWireResponse
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&out); err != nil {
		return AgentReply{}, fmt.Errorf("%w: %s", ErrBadAnswer, c.redact(err.Error()))
	}
	if len(out.Choices) == 0 {
		if hasJSONValue(out.Error) {
			// Kegagalan upstream yang dibungkus HTTP 200, sama seperti chatOnce.
			return AgentReply{}, &APIError{Status: embeddedErrorStatus(out.Error), Message: c.errorText(data)}
		}
		return AgentReply{}, fmt.Errorf("%w: jawaban kosong", ErrBadAnswer)
	}

	choice := out.Choices[0]
	content, err := messageText(choice.Message.Content)
	if err != nil {
		return AgentReply{}, fmt.Errorf("%w: %s", ErrBadAnswer, c.redact(err.Error()))
	}
	reply := AgentReply{Content: content, FinishReason: choice.FinishReason}
	seen := make(map[string]bool, len(choice.Message.ToolCalls))
	for i, tc := range choice.Message.ToolCalls {
		id := strings.TrimSpace(tc.ID)
		if id == "" || seen[id] {
			// Riwayat butuh id unik untuk memasangkan hasil alat.
			id = fmt.Sprintf("call_%d_%06x", i, rand.Uint32()&0xffffff)
		}
		seen[id] = true
		reply.ToolCalls = append(reply.ToolCalls, ToolCall{
			ID:        id,
			Name:      tc.Function.Name,
			Arguments: toolArguments(tc.Function.Arguments),
		})
	}
	return reply, nil
}

// toolArguments menormalkan argumen alat menjadi objek JSON. Arguments boleh
// string JSON atau objek langsung. Kosong menjadi {}; selain objek JSON
// diteruskan sebagai {"_rusak": "…"} supaya validasi alat bisa menjawab
// "Argumen tidak valid" ke model.
func toolArguments(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	text := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return brokenArgs(text)
		}
		text = strings.TrimSpace(s)
	}
	if text == "" || text == "null" {
		return json.RawMessage(`{}`)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &obj) != nil || obj == nil {
		return brokenArgs(text)
	}
	var buf bytes.Buffer
	if json.Compact(&buf, []byte(text)) != nil {
		return brokenArgs(text)
	}
	return json.RawMessage(buf.Bytes())
}

// brokenArgs membungkus argumen yang bukan objek JSON, dipotong ke maxBrokenArgs rune.
func brokenArgs(s string) json.RawMessage {
	if r := []rune(s); len(r) > maxBrokenArgs {
		s = string(r[:maxBrokenArgs])
	}
	b, _ := json.Marshal(map[string]string{"_rusak": s})
	return b
}

// wireMessages mengubah riwayat agen ke bentuk body permintaan.
func wireMessages(msgs []AgentMessage) []toolWireMessage {
	out := make([]toolWireMessage, 0, len(msgs))
	for _, m := range msgs {
		w := toolWireMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		if len(m.Images) > 0 {
			parts := make([]toolWirePart, 0, len(m.Images)+1)
			if m.Content != "" {
				parts = append(parts, toolWirePart{Type: "text", Text: m.Content})
			}
			for _, url := range m.Images {
				parts = append(parts, toolWirePart{Type: "image_url", ImageURL: &toolWireImageURL{URL: url}})
			}
			w.Content = parts
		}
		if len(m.ToolCalls) > 0 {
			if m.Content == "" && len(m.Images) == 0 {
				w.Content = nil
			}
			for _, tc := range m.ToolCalls {
				args := strings.TrimSpace(string(tc.Arguments))
				if args == "" {
					args = "{}"
				}
				w.ToolCalls = append(w.ToolCalls, toolWireCall{
					ID:       tc.ID,
					Type:     "function",
					Function: toolWireFunction{Name: tc.Name, Arguments: args},
				})
			}
		}
		out = append(out, w)
	}
	return out
}

// wireTools mengubah definisi alat; nil bila kosong supaya kunci "tools"
// tidak ikut terkirim.
func wireTools(tools []ToolDef) []toolWireDef {
	if len(tools) == 0 {
		return nil
	}
	out := make([]toolWireDef, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(bytes.TrimSpace(params)) == 0 {
			params = emptyParams
		}
		out = append(out, toolWireDef{
			Type:     "function",
			Function: toolWireDefFunc{Name: t.Name, Description: t.Description, Parameters: params},
		})
	}
	return out
}

// hasImages melaporkan apakah ada pesan yang membawa gambar.
func hasImages(msgs []AgentMessage) bool {
	for _, m := range msgs {
		if len(m.Images) > 0 {
			return true
		}
	}
	return false
}
