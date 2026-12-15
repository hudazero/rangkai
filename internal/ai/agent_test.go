package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// toolReply membuat body jawaban /chat/completions dengan message apa adanya.
func toolReply(t *testing.T, message map[string]any, finish string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// agentRecorder merekam body mentah permintaan agen dari handler tes.
type agentRecorder struct {
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
}

func (rec *agentRecorder) record(t *testing.T, r *http.Request) int {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("membaca body: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Errorf("body bukan JSON: %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.bodies = append(rec.bodies, m)
	return len(rec.bodies)
}

func (rec *agentRecorder) get(i int) map[string]json.RawMessage {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.bodies[i]
}

func (rec *agentRecorder) count() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.bodies)
}

func TestChatToolsRequestShape(t *testing.T) {
	rec := &agentRecorder{}
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record(t, r)
		io.WriteString(w, chatReply("oke"))
	})
	msgs := []AgentMessage{
		{Role: "system", Content: "sistem"},
		{Role: "user", Content: "lihat ini", Images: []string{"data:image/jpeg;base64,AAAA"}},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_a", Name: "lihat_klip", Arguments: json.RawMessage(`{"klip":"H1"}`)}}},
		{Role: "tool", ToolCallID: "call_a", Content: "hasil"},
	}
	tools := []ToolDef{{Name: "lihat_klip", Description: "Membaca klip", Parameters: json.RawMessage(`{"type":"object","properties":{"klip":{"type":"string"}}}`)}}
	reply, err := c.ChatTools(context.Background(), msgs, tools)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Content != "oke" || len(reply.ToolCalls) != 0 || reply.FinishReason != "stop" {
		t.Errorf("jawaban = %+v", reply)
	}

	body := rec.get(0)
	if _, ok := body["response_format"]; ok {
		t.Error("response_format tidak boleh dikirim")
	}
	var temp float64
	if err := json.Unmarshal(body["temperature"], &temp); err != nil || temp != 0.2 {
		t.Errorf("temperature = %s, ingin 0.2", body["temperature"])
	}

	var gotTools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(body["tools"], &gotTools); err != nil {
		t.Fatal(err)
	}
	if len(gotTools) != 1 || gotTools[0].Type != "function" || gotTools[0].Function.Name != "lihat_klip" ||
		gotTools[0].Function.Description != "Membaca klip" || !strings.Contains(string(gotTools[0].Function.Parameters), `"klip"`) {
		t.Errorf("tools = %s", body["tools"])
	}

	var gotMsgs []map[string]json.RawMessage
	if err := json.Unmarshal(body["messages"], &gotMsgs); err != nil {
		t.Fatal(err)
	}
	if len(gotMsgs) != 4 {
		t.Fatalf("jumlah pesan = %d", len(gotMsgs))
	}
	if string(gotMsgs[0]["content"]) != `"sistem"` {
		t.Errorf("content system = %s", gotMsgs[0]["content"])
	}

	// Pesan bergambar: array part text + image_url.
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(gotMsgs[1]["content"], &parts); err != nil {
		t.Fatalf("content bergambar bukan array: %s", gotMsgs[1]["content"])
	}
	if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "lihat ini" ||
		parts[1].Type != "image_url" || parts[1].ImageURL.URL != "data:image/jpeg;base64,AAAA" {
		t.Errorf("part = %+v", parts)
	}

	// Assistant dengan tool_calls tanpa teks: content null, arguments string.
	raw, ok := gotMsgs[2]["content"]
	if !ok || string(raw) != "null" {
		t.Errorf("content assistant = %s (ada=%v), ingin null", raw, ok)
	}
	var calls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(gotMsgs[2]["tool_calls"], &calls); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].ID != "call_a" || calls[0].Type != "function" || calls[0].Function.Name != "lihat_klip" {
		t.Fatalf("tool_calls = %s", gotMsgs[2]["tool_calls"])
	}
	var argStr string
	if err := json.Unmarshal(calls[0].Function.Arguments, &argStr); err != nil {
		t.Fatalf("arguments harus string JSON: %s", calls[0].Function.Arguments)
	}
	if argStr != `{"klip":"H1"}` {
		t.Errorf("arguments = %q", argStr)
	}

	// Pesan tool membawa tool_call_id.
	if string(gotMsgs[3]["tool_call_id"]) != `"call_a"` || string(gotMsgs[3]["content"]) != `"hasil"` {
		t.Errorf("pesan tool = %v", gotMsgs[3])
	}
	if _, ok := gotMsgs[0]["tool_call_id"]; ok {
		t.Error("tool_call_id hanya untuk pesan tool")
	}
}

func TestChatToolsWithoutToolsOmitsKey(t *testing.T) {
	rec := &agentRecorder{}
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record(t, r)
		io.WriteString(w, chatReply("jawaban akhir"))
	})
	if _, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := rec.get(0)["tools"]; ok {
		t.Error("kunci tools harus tidak ada bila daftar alat kosong")
	}
}

func TestChatToolsTemperatureFallback(t *testing.T) {
	rec := &agentRecorder{}
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if rec.record(t, r) == 1 {
			http.Error(w, `{"error":{"message":"Unsupported parameter: temperature"}}`, http.StatusBadRequest)
			return
		}
		io.WriteString(w, chatReply("oke"))
	})
	reply, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Content != "oke" {
		t.Errorf("content = %q", reply.Content)
	}
	if rec.count() != 2 {
		t.Fatalf("jumlah permintaan = %d, ingin 2", rec.count())
	}
	if _, ok := rec.get(0)["temperature"]; !ok {
		t.Error("permintaan pertama harus membawa temperature")
	}
	if _, ok := rec.get(1)["temperature"]; ok {
		t.Error("permintaan ulang tidak boleh membawa temperature")
	}
	if !c.plainChat.Load() {
		t.Error("plainChat harus diingat")
	}
	// Ronde berikutnya langsung tanpa temperature.
	if _, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "lagi"}}, nil); err != nil {
		t.Fatal(err)
	}
	if rec.count() != 3 {
		t.Fatalf("jumlah permintaan = %d, ingin 3", rec.count())
	}
	if _, ok := rec.get(2)["temperature"]; ok {
		t.Error("setelah ditolak, temperature tidak dikirim lagi")
	}
}

func TestChatToolsReplyToolCalls(t *testing.T) {
	var reply string
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, reply)
	})
	reply = toolReply(t, map[string]any{
		"role":    "assistant",
		"content": nil,
		"tool_calls": []any{
			map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "lihat_klip", "arguments": `{"klip": "H1"}`}},
			map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "urutan_slot", "arguments": map[string]any{"slot": "hook"}}},
			map[string]any{"id": "", "type": "function", "function": map[string]any{"name": "daftar_kombinasi", "arguments": ""}},
			map[string]any{"type": "function", "function": map[string]any{"name": "lihat_output", "arguments": "x{"}},
			map[string]any{"id": "call_5", "type": "function", "function": map[string]any{"name": "lihat_output"}},
			map[string]any{"id": "call_6", "type": "function", "function": map[string]any{"name": "lihat_output", "arguments": "[1,2]"}},
		},
	}, "tool_calls")

	got, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "" || got.FinishReason != "tool_calls" {
		t.Errorf("content = %q, finish = %q", got.Content, got.FinishReason)
	}
	if len(got.ToolCalls) != 6 {
		t.Fatalf("jumlah tool_calls = %d", len(got.ToolCalls))
	}
	want := []struct{ name, args string }{
		{"lihat_klip", `{"klip":"H1"}`},
		{"urutan_slot", `{"slot":"hook"}`},
		{"daftar_kombinasi", `{}`},
		{"lihat_output", `{"_rusak":"x{"}`},
		{"lihat_output", `{}`},
		{"lihat_output", `{"_rusak":"[1,2]"}`},
	}
	ids := map[string]bool{}
	for i, w := range want {
		tc := got.ToolCalls[i]
		if tc.Name != w.name || string(tc.Arguments) != w.args {
			t.Errorf("tool_calls[%d] = %s %s, ingin %s %s", i, tc.Name, tc.Arguments, w.name, w.args)
		}
		if tc.ID == "" || ids[tc.ID] {
			t.Errorf("tool_calls[%d] id kosong atau kembar: %q", i, tc.ID)
		}
		ids[tc.ID] = true
	}
	if got.ToolCalls[0].ID != "call_1" {
		t.Errorf("id dari server harus dipertahankan: %q", got.ToolCalls[0].ID)
	}
	for _, i := range []int{2, 3} {
		if !strings.HasPrefix(got.ToolCalls[i].ID, "call_") {
			t.Errorf("id buatan klien = %q, ingin awalan call_", got.ToolCalls[i].ID)
		}
	}

	// Id kosong di ronde lain tetap unik.
	reply = toolReply(t, map[string]any{
		"content": "narasi",
		"tool_calls": []any{
			map[string]any{"function": map[string]any{"name": "lihat_klip", "arguments": "{}"}},
		},
	}, "tool_calls")
	again, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Content != "narasi" {
		t.Errorf("narasi = %q", again.Content)
	}
	if again.ToolCalls[0].ID == got.ToolCalls[2].ID {
		t.Errorf("id buatan klien terulang: %q", again.ToolCalls[0].ID)
	}
}

func TestToolArguments(t *testing.T) {
	long := strings.Repeat("é", 300)
	for _, tc := range []struct{ in, want string }{
		{``, `{}`},
		{`null`, `{}`},
		{`""`, `{}`},
		{`"  "`, `{}`},
		{`"{\"a\": 1}"`, `{"a":1}`},
		{`{"a": [1, 2]}`, `{"a":[1,2]}`},
		{`"x{"`, `{"_rusak":"x{"}`},
		{`"null"`, `{}`},
		{`"[1]"`, `{"_rusak":"[1]"}`},
		{`42`, `{"_rusak":"42"}`},
		{`"` + long + `"`, `{"_rusak":"` + strings.Repeat("é", maxBrokenArgs) + `"}`},
	} {
		if got := string(toolArguments(json.RawMessage(tc.in))); got != tc.want {
			t.Errorf("toolArguments(%.40s) = %.60s, ingin %.60s", tc.in, got, tc.want)
		}
	}
}

func TestChatToolsBadAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int // 0 = bukan APIError
	}{
		{"error tertanam", `{"error":{"message":"kuota habis","code":429}}`, 429},
		{"tanpa choices", `{"choices":[]}`, 0},
		{"bukan JSON", `bukan json`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, tc.body)
			})
			_, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
			if err == nil {
				t.Fatal("ingin galat")
			}
			var apiErr *APIError
			if tc.status != 0 {
				if !errors.As(err, &apiErr) || apiErr.Status != tc.status {
					t.Errorf("galat = %v, ingin *APIError %d", err, tc.status)
				}
				return
			}
			if !errors.Is(err, ErrBadAnswer) {
				t.Errorf("galat = %v, ingin ErrBadAnswer", err)
			}
		})
	}
}

func TestChatToolsNoVision(t *testing.T) {
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"image input not supported"}}`, http.StatusBadRequest)
	})
	withImage := []AgentMessage{{Role: "user", Content: "lihat", Images: []string{"data:image/jpeg;base64,AAAA"}}}
	_, err := c.ChatTools(context.Background(), withImage, nil)
	if !errors.Is(err, ErrNoVision) {
		t.Errorf("galat bergambar = %v, ingin ErrNoVision", err)
	}
	if err != nil && !strings.Contains(err.Error(), "image input not supported") {
		t.Errorf("pesan server hilang: %v", err)
	}

	_, err = c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
	if err == nil || errors.Is(err, ErrNoVision) {
		t.Errorf("galat tanpa gambar = %v, tidak boleh ErrNoVision", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Errorf("galat tanpa gambar = %v, ingin *APIError 400", err)
	}
}

func TestChatToolsNoKeyLeak(t *testing.T) {
	t.Run("401", func(t *testing.T) {
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"message":"invalid api key `+testKey+`"}}`, http.StatusUnauthorized)
		})
		_, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
		if err == nil {
			t.Fatal("ingin galat")
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("galat memuat API key: %v", err)
		}
		if !IsConfigError(err) {
			t.Errorf("401 harus tetap dikenali sebagai galat konfigurasi: %v", err)
		}
	})
	t.Run("body dipantulkan", func(t *testing.T) {
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":{"message":"header salah: `+auth+` / `+testKey[:10]+`"}}`)
		})
		_, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
		if err == nil {
			t.Fatal("ingin galat")
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("galat memuat API key: %v", err)
		}
		assertNoKeyPrefix(t, err.Error())
	})
	t.Run("error tertanam", func(t *testing.T) {
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"error":{"message":"kunci `+testKey+` ditolak","code":403}}`)
		})
		_, err := c.ChatTools(context.Background(), []AgentMessage{{Role: "user", Content: "hai"}}, nil)
		if err == nil || strings.Contains(err.Error(), testKey) {
			t.Errorf("galat = %v", err)
		}
	})
	t.Run("gambar ditolak", func(t *testing.T) {
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"message":"no vision for `+testKey+`"}}`, http.StatusUnprocessableEntity)
		})
		msgs := []AgentMessage{{Role: "user", Content: "lihat", Images: []string{"data:image/jpeg;base64,AAAA"}}}
		_, err := c.ChatTools(context.Background(), msgs, nil)
		if !errors.Is(err, ErrNoVision) || strings.Contains(err.Error(), testKey) {
			t.Errorf("galat = %v", err)
		}
	})
}

func TestChatToolsDisabled(t *testing.T) {
	var c *Client
	if _, err := c.ChatTools(context.Background(), nil, nil); !errors.Is(err, ErrLLMDisabled) {
		t.Errorf("client nil: %v", err)
	}
}

func TestRedact(t *testing.T) {
	for _, tc := range []struct {
		in      string
		secrets []string
		want    string
	}{
		{"kunci " + testKey + " di tengah", []string{testKey}, "kunci *** di tengah"},
		{"https://x.test/v1?key=" + testKey + "&a=1", []string{testKey}, "https://x.test/v1?key=***&a=1"},
		{testKey + " lagi " + testKey + testKey, []string{testKey}, "*** lagi ******"},
		{"tetap " + testKey, []string{""}, "tetap " + testKey},
		{"tetap " + testKey, nil, "tetap " + testKey},
		{"a-rahasia b-rahasia", []string{"", "a-rahasia", "b-rahasia"}, "*** ***"},
	} {
		if got := Redact(tc.in, tc.secrets...); got != tc.want {
			t.Errorf("Redact(%q, %q) = %q, ingin %q", tc.in, tc.secrets, got, tc.want)
		}
	}

	// Metode redact lama memberi hasil yang sama dengan sebelumnya.
	withKey := &Client{apiKey: testKey}
	if got := withKey.redact("x " + testKey + " y " + testKey); got != "x *** y ***" {
		t.Errorf("redact = %q", got)
	}
	noKey := &Client{}
	if got := noKey.redact("apa adanya " + testKey); got != "apa adanya "+testKey {
		t.Errorf("redact tanpa key = %q", got)
	}
}
