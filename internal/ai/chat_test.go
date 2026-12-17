package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"rangkai/internal/config"
)

// newLLMTestClient sama dengan newTestClient, tetapi model teks juga aktif.
func newLLMTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(config.AI{
		BaseURL:  srv.URL + "/v1/",
		APIKey:   testKey,
		STTModel: "whisper-test",
		LLMModel: "llm-test",
	}, srv.Client())
	c.backoff = func(int) time.Duration { return time.Millisecond }
	return c
}

// chatReply membuat body jawaban /chat/completions berisi content.
func chatReply(content string) string { return chatReplyAny(content) }

// chatReplyAny sama dengan chatReply, tetapi content boleh berbentuk apa saja
// (misalnya daftar part atau nil).
func chatReplyAny(content any) string {
	b, err := json.Marshal(map[string]any{
		"id":     "chatcmpl-tes",
		"object": "chat.completion",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": content},
			"finish_reason": "stop",
		}},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// recordedChat adalah satu permintaan chat yang diterima server tes.
type recordedChat struct {
	method string
	path   string
	auth   string
	ctype  string
	keys   map[string]json.RawMessage // kunci tingkat atas body, untuk cek ada/tidaknya
	req    chatRequest
}

// jsonMode melaporkan apakah permintaan membawa temperature atau response_format.
func (r recordedChat) jsonMode() bool {
	_, temp := r.keys["temperature"]
	_, format := r.keys["response_format"]
	return temp || format
}

// chatRecorder merekam permintaan chat dari goroutine handler secara aman.
type chatRecorder struct {
	t    *testing.T
	mu   sync.Mutex
	reqs []recordedChat
}

// record menyimpan permintaan dan mengembalikan nomor urutnya (mulai 1).
func (rec *chatRecorder) record(r *http.Request) int {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		rec.t.Errorf("membaca body: %v", err)
	}
	rc := recordedChat{
		method: r.Method,
		path:   r.URL.Path,
		auth:   r.Header.Get("Authorization"),
		ctype:  r.Header.Get("Content-Type"),
	}
	if err := json.Unmarshal(body, &rc.keys); err != nil {
		rec.t.Errorf("body bukan JSON: %v (%s)", err, body)
	}
	if err := json.Unmarshal(body, &rc.req); err != nil {
		rec.t.Errorf("body bukan chatRequest: %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.reqs = append(rec.reqs, rc)
	return len(rec.reqs)
}

func (rec *chatRecorder) all() []recordedChat {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]recordedChat(nil), rec.reqs...)
}

const validAnswer = `{"masalah":[{"kode":"pengulangan","kutipan_a":"klik keranjang","kutipan_b":"klik keranjang kuning"}]}`

var testPair = PairInput{Kind: PairSambung, A: "Klik keranjang sekarang.", B: "Klik keranjang kuning ya."}

func TestChatFallsBackWithoutJSONMode(t *testing.T) {
	rec := &chatRecorder{t: t}
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if rec.record(r) == 1 {
			http.Error(w, `{"error":{"message":"Unsupported parameter: 'response_format'"}}`, http.StatusBadRequest)
			return
		}
		io.WriteString(w, chatReply(validAnswer))
	})

	for i := range 2 {
		issues, err := c.ScorePair(context.Background(), testPair)
		if err != nil {
			t.Fatalf("panggilan %d: %v", i+1, err)
		}
		if len(issues) != 1 || issues[0].Code != "pengulangan" {
			t.Fatalf("panggilan %d: issues = %+v", i+1, issues)
		}
	}

	reqs := rec.all()
	if len(reqs) != 3 {
		t.Fatalf("dipanggil %d kali, ingin tepat 3 (2 + 1)", len(reqs))
	}
	if !reqs[0].jsonMode() {
		t.Error("permintaan pertama seharusnya memakai temperature/response_format")
	}
	for i, r := range reqs[1:] {
		if r.jsonMode() {
			t.Errorf("permintaan %d masih mengirim temperature/response_format: %v", i+2, r.keys)
		}
	}
	if !c.plainChat.Load() {
		t.Error("pilihan tanpa JSON-mode seharusnya diingat")
	}
}

func TestChatKeepsJSONModeOnOtherBadRequest(t *testing.T) {
	rec := &chatRecorder{t: t}
	c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		http.Error(w, `{"error":{"message":"This model's maximum context length is 8192 tokens"}}`, http.StatusBadRequest)
	})
	_, err := c.ScorePair(context.Background(), testPair)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, ingin APIError 400", err)
	}
	if errors.Is(err, ErrBadAnswer) || IsTemporary(err) {
		t.Errorf("400 bukan jawaban rusak dan bukan error sementara: %v", err)
	}
	if n := len(rec.all()); n != 1 {
		t.Errorf("dipanggil %d kali, ingin 1 (tanpa fallback, tanpa perbaikan)", n)
	}
	if c.plainChat.Load() {
		t.Error("400 yang tidak menyebut parameter JSON-mode tidak boleh mematikan JSON-mode")
	}
}

func TestScorePairRetriesTemporaryNoKeyLeak(t *testing.T) {
	t.Run("429 lalu sukses", func(t *testing.T) {
		var calls atomic.Int32
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				http.Error(w, `{"error":{"message":"rate limit"}}`, http.StatusTooManyRequests)
				return
			}
			io.WriteString(w, chatReply(validAnswer))
		})
		issues, err := c.ScorePair(context.Background(), testPair)
		if err != nil || len(issues) != 1 {
			t.Fatalf("issues = %+v, err = %v", issues, err)
		}
		if calls.Load() != 2 {
			t.Errorf("dipanggil %d kali, ingin 2", calls.Load())
		}
	})

	t.Run("401 tidak diulang dan tidak membocorkan key", func(t *testing.T) {
		var calls atomic.Int32
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			// Server yang buruk memantulkan key di pesan error.
			http.Error(w, `{"error":{"message":"invalid api key `+testKey+`"}}`, http.StatusUnauthorized)
		})
		_, err := c.ScorePair(context.Background(), testPair)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("err = %v, ingin *APIError 401", err)
		}
		if IsTemporary(err) {
			t.Error("401 bukan error sementara")
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("error membocorkan API key: %v", err)
		}
		if calls.Load() != 1 {
			t.Errorf("dipanggil %d kali, ingin 1", calls.Load())
		}
	})
}

func TestChatJSONBadBody(t *testing.T) {
	msgs := []chatMessage{{Role: "user", Content: "halo"}}
	for name, body := range map[string]string{
		"bukan JSON":     "<html>bad gateway</html>",
		"tanpa choices":  `{"choices":[]}`,
		"isi kosong":     chatReply("  \n "),
		"isi null":       `{"choices":[{"message":{"role":"assistant","content":null}}]}`,
		"choices objek":  `{"choices":{"message":"x"}}`,
		"terpotong":      `{"choices":[{"message":{"content":"{\"masalah\":`,
		"respons kosong": "",
		"error null":     `{"choices":[],"error":null}`,
		"isi angka":      chatReplyAny(42),
		"isi objek":      chatReplyAny(map[string]any{"masalah": []any{}}),
		"part tanpa teks": chatReplyAny([]any{
			map[string]any{"type": "thinking", "thinking": "hmm"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
		}),
		"part teks bukan string": chatReplyAny([]any{map[string]any{"type": "text", "text": 5}}),
		// Tanpa batas ukuran, body ini JSON yang valid (spasi di depan).
		"terlalu besar": strings.Repeat(" ", maxChatBody) + chatReply(validAnswer),
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.WriteString(w, body)
			})
			content, err := c.chatJSON(context.Background(), msgs)
			if !errors.Is(err, ErrBadAnswer) || content != "" {
				t.Errorf("content = %q, err = %v; ingin ErrBadAnswer", content, err)
			}
			if calls.Load() != 1 {
				t.Errorf("dipanggil %d kali, ingin 1", calls.Load())
			}
		})
	}
}

func TestRejectsJSONMode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&APIError{Status: 400, Message: "Unsupported parameter: 'response_format'"}, true},
		{&APIError{Status: 422, Message: "Unsupported value: 'temperature' does not support 0"}, true},
		{&APIError{Status: 400, Message: "JSON_OBJECT is not supported by this model"}, true},
		{&APIError{Status: 400, Message: "JSON mode is not supported for this model"}, true},
		{&APIError{Status: 400, Message: "Response Format is not supported"}, true},
		{&APIError{Status: 422, Message: "json_schema is not available for this deployment"}, true},
		{fmt.Errorf("dibungkus: %w", &APIError{Status: 400, Message: "temperature"}), true},
		{&retryAfterError{APIError: &APIError{Status: 400, Message: "response_format"}}, true},
		{&APIError{Status: 400, Message: "maximum context length exceeded"}, false},
		{&APIError{Status: 500, Message: "response_format crashed"}, false},
		{&APIError{Status: 404, Message: "model not found"}, false},
		{errors.New("response_format"), false},
		{nil, false},
	} {
		if got := rejectsJSONMode(tc.err); got != tc.want {
			t.Errorf("rejectsJSONMode(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

func TestChatFallsBackOnJSONModeWording(t *testing.T) {
	for _, msg := range []string{
		"JSON mode is not supported for this model",
		"response format tidak didukung",
		"Invalid parameter: json_schema",
	} {
		t.Run(msg, func(t *testing.T) {
			rec := &chatRecorder{t: t}
			c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if rec.record(r) == 1 {
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg}})
					return
				}
				io.WriteString(w, chatReply(validAnswer))
			})
			issues, err := c.ScorePair(context.Background(), testPair)
			if err != nil || len(issues) != 1 {
				t.Fatalf("issues = %+v, err = %v", issues, err)
			}
			reqs := rec.all()
			if len(reqs) != 2 || !reqs[0].jsonMode() || reqs[1].jsonMode() {
				t.Errorf("ingin 2 permintaan: dengan lalu tanpa JSON-mode, dapat %d", len(reqs))
			}
			if !c.plainChat.Load() {
				t.Error("pilihan tanpa JSON-mode seharusnya diingat")
			}
		})
	}
}

func TestChatErrorObjectIn200(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
		msg    string
	}{
		{"kode angka 429", `{"error":{"message":"Rate limit exceeded","code":429}}`, 429, "Rate limit exceeded"},
		{"kode teks angka", `{"error":{"message":"upstream mati","code":" 503 "},"choices":[]}`, 503, "upstream mati"},
		{"kode 401", `{"error":{"message":"invalid key ` + testKey + `","code":401}}`, 401, "invalid key ***"},
		{"kode bukan angka", `{"error":{"message":"kuota habis","code":"insufficient_quota"}}`, 502, "kuota habis"},
		{"kode di luar 400-599", `{"error":{"message":"aneh","code":200}}`, 502, "aneh"},
		{"kode pecahan", `{"error":{"message":"aneh","code":429.5}}`, 502, "aneh"},
		{"tanpa kode", `{"error":{"message":"gagal di upstream"}}`, 502, "gagal di upstream"},
		{"error berupa teks", `{"error":"server sibuk"}`, 502, "server sibuk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.WriteString(w, tc.body)
			})
			_, err := c.ScorePair(context.Background(), testPair)
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, ingin *APIError", err)
			}
			if apiErr.Status != tc.status || apiErr.Message != tc.msg {
				t.Errorf("APIError = %d %q, ingin %d %q", apiErr.Status, apiErr.Message, tc.status, tc.msg)
			}
			if errors.Is(err, ErrBadAnswer) {
				t.Errorf("objek error bukan jawaban rusak: %v", err)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("error membocorkan API key: %v", err)
			}
			// Bukan ErrBadAnswer, jadi tidak diminta perbaikan.
			if calls.Load() != 1 {
				t.Errorf("dipanggil %d kali, ingin 1", calls.Load())
			}
		})
	}

	t.Run("choices tetap dipakai walau ada error", func(t *testing.T) {
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"error":{"message":"peringatan","code":429},"choices":[{"message":{"content":"{\"masalah\":[]}"}}]}`)
		})
		content, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "halo"}})
		if err != nil || content != `{"masalah":[]}` {
			t.Errorf("content = %q, err = %v", content, err)
		}
	})
}

func TestEmbeddedErrorStatus(t *testing.T) {
	for raw, want := range map[string]int{
		`{"code":429}`:      429,
		`{"code":"500"}`:    500,
		`{"code":599}`:      599,
		`{"code":400}`:      400,
		`{"code":399}`:      502,
		`{"code":600}`:      502,
		`{"code":"abc"}`:    502,
		`{"code":null}`:     502,
		`{"code":[429]}`:    502,
		`{"message":"x"}`:   502,
		`"teks"`:            502,
		`{"code":4.29e2}`:   502,
		`{"code":"  404 "}`: 404,
	} {
		if got := embeddedErrorStatus(json.RawMessage(raw)); got != want {
			t.Errorf("embeddedErrorStatus(%s) = %d, ingin %d", raw, got, want)
		}
	}
}

// rtFunc menjadikan fungsi biasa sebagai http.RoundTripper, untuk tes yang
// butuh respons deterministik tanpa jaringan sungguhan.
type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestChatBodyReadErrorIsTemporary(t *testing.T) {
	t.Run("body putus setelah 200", func(t *testing.T) {
		// Transport palsu: status 200 sudah diterima, lalu body putus di
		// tengah jalan. Tidak bergantung pada perilaku soket OS.
		var calls atomic.Int32
		c := New(config.AI{
			BaseURL:  "http://ai.test/v1",
			APIKey:   testKey,
			LLMModel: "llm-test",
		}, &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if r.Body != nil {
				io.Copy(io.Discard, r.Body)
				r.Body.Close()
			}
			body := io.MultiReader(
				strings.NewReader(`{"choices":[{"message":{"content":"{\"masalah\":`),
				iotest.ErrReader(io.ErrUnexpectedEOF),
			)
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(body),
				Request:    r,
			}, nil
		})})
		c.backoff = func(int) time.Duration { return time.Millisecond }

		_, err := c.ScorePair(context.Background(), testPair)
		if err == nil {
			t.Fatal("ingin error")
		}
		if errors.Is(err, ErrBadAnswer) {
			t.Errorf("koneksi putus bukan jawaban rusak: %v", err)
		}
		if !IsTemporary(err) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("koneksi putus seharusnya error sementara yang membungkus ErrUnexpectedEOF: %v", err)
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("error membocorkan API key: %v", err)
		}
		// Tidak diulang di do (respons sudah 200) dan tidak diperbaiki.
		if calls.Load() != 1 {
			t.Errorf("dipanggil %d kali, ingin 1", calls.Load())
		}
	})

	t.Run("koneksi sungguhan ditutup di tengah body", func(t *testing.T) {
		// Dengan soket sungguhan, Windows kadang mengirim RST yang sampai
		// sebelum header respons terbaca; galatnya lalu berupa error jaringan
		// biasa yang memang diulang oleh do. Karena itu jumlah panggilan boleh
		// 1..maxTries; yang dijamin hanya bentuk galat akhirnya.
		var calls atomic.Int32
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.Copy(io.Discard, r.Body)
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer conn.Close()
			buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 500\r\n\r\n")
			buf.WriteString(`{"choices":[{"message":{"content":"{\"masalah\":`)
			buf.Flush()
		})
		_, err := c.ScorePair(context.Background(), testPair)
		if err == nil {
			t.Fatal("ingin error")
		}
		if errors.Is(err, ErrBadAnswer) {
			t.Errorf("koneksi putus bukan jawaban rusak: %v", err)
		}
		if !IsTemporary(err) {
			t.Errorf("koneksi putus seharusnya sementara: %v", err)
		}
		if n := calls.Load(); n < 1 || n > maxTries {
			t.Errorf("dipanggil %d kali, ingin 1..%d", n, maxTries)
		}
	})

	c := &Client{apiKey: testKey}
	t.Run("io.ErrUnexpectedEOF", func(t *testing.T) {
		r := io.MultiReader(strings.NewReader(`{"choices":[`), iotest.ErrReader(io.ErrUnexpectedEOF))
		_, err := c.readChatBody(r)
		if !errors.Is(err, io.ErrUnexpectedEOF) || !IsTemporary(err) || errors.Is(err, ErrBadAnswer) {
			t.Errorf("err = %v; ingin error sementara yang membungkus ErrUnexpectedEOF", err)
		}
		if IsTimeout(err) {
			t.Errorf("koneksi putus bukan timeout: %v", err)
		}
	})
	t.Run("timeout saat membaca", func(t *testing.T) {
		_, err := c.readChatBody(iotest.ErrReader(fakeNetErr{timeout: true}))
		if !IsTemporary(err) || !IsTimeout(err) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v; ingin timeout sementara", err)
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("error membocorkan API key: %v", err)
		}
	})
	t.Run("tepat di batas", func(t *testing.T) {
		data, err := c.readChatBody(strings.NewReader(strings.Repeat("a", maxChatBody)))
		if err != nil || len(data) != maxChatBody {
			t.Errorf("len = %d, err = %v", len(data), err)
		}
	})
	t.Run("lewat batas", func(t *testing.T) {
		_, err := c.readChatBody(strings.NewReader(strings.Repeat("a", maxChatBody+1)))
		if !errors.Is(err, ErrBadAnswer) || IsTemporary(err) {
			t.Errorf("err = %v; ingin ErrBadAnswer", err)
		}
	})
}

func TestChatContentParts(t *testing.T) {
	t.Run("daftar part", func(t *testing.T) {
		rec := &chatRecorder{t: t}
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			rec.record(r)
			io.WriteString(w, chatReplyAny([]any{
				map[string]any{"type": "thinking", "thinking": []any{map[string]any{"type": "text", "text": `{"masalah":[{"kode":"draf"}]}`}}},
				map[string]any{"type": "text", "text": `{"masalah":[{"kode":"pengulangan",`},
				map[string]any{"type": "text", "text": `"kutipan_a":"klik keranjang","kutipan_b":"klik keranjang kuning"}]}`},
			}))
		})
		issues, err := c.ScorePair(context.Background(), testPair)
		if err != nil {
			t.Fatal(err)
		}
		want := []PairIssue{{Code: "pengulangan", QuoteA: "klik keranjang", QuoteB: "klik keranjang kuning"}}
		if !reflect.DeepEqual(issues, want) {
			t.Errorf("issues = %+v, ingin %+v", issues, want)
		}
		if n := len(rec.all()); n != 1 {
			t.Errorf("dipanggil %d kali, ingin 1", n)
		}
	})

	t.Run("string", func(t *testing.T) {
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, chatReply(validAnswer))
		})
		content, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "halo"}})
		if err != nil || content != validAnswer {
			t.Errorf("content = %q, err = %v", content, err)
		}
	})
}

func TestMessageText(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{`"halo"`, "halo", false},
		{` "a\nb" `, "a\nb", false},
		{`null`, "", false},
		{``, "", false},
		{`[]`, "", false},
		{`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`, "ab", false},
		{`[{"type":"thinking","thinking":"x"},{"type":"text","text":"jawab"}]`, "jawab", false},
		{`[{"type":"text"},{"type":"text","text":null},{"type":"text","text":"ok"}]`, "ok", false},
		{`["lepas",{"type":"text","text":"ok"}]`, "ok", false},
		{`[{"type":"text","text":{"x":1}}]`, "", true},
		{`[{"type":"text","text":"a"}`, "", true},
		{`42`, "", true},
		{`{"text":"x"}`, "", true},
	} {
		got, err := messageText(json.RawMessage(tc.raw))
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("messageText(%s) = %q, %v; ingin %q, error %v", tc.raw, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestChatVisionPlainFallback(t *testing.T) {
	t.Run("422 gambar dicoba ulang mode plain", func(t *testing.T) {
		var sawFormats []bool
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			_, hasFormat := body["response_format"]
			sawFormats = append(sawFormats, hasFormat)
			if len(sawFormats) == 1 {
				w.WriteHeader(http.StatusUnprocessableEntity)
				io.WriteString(w, `{"error":{"message":"unprocessable multimodal payload"}}`)
				return
			}
			if _, hasTemp := body["temperature"]; hasTemp {
				t.Errorf("permintaan plain masih membawa temperature")
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}"}}]}`)
		})

		got, err := c.chatVisionJSON(context.Background(), []chatMessage{
			{Role: "system", Content: "uji"},
			{Role: "user", Content: "lihat", Image: "data:image/jpeg;base64,AQID"},
		})
		if err != nil {
			t.Fatalf("chatVisionJSON err = %v", err)
		}
		if got != `{"ok":true}` {
			t.Errorf("got = %q", got)
		}
		if len(sawFormats) != 2 || !sawFormats[0] || sawFormats[1] {
			t.Errorf("urutan response_format = %v, ingin [true false]", sawFormats)
		}
		if !c.plainVisionChat.Load() {
			t.Errorf("plainVisionChat seharusnya true")
		}
	})

	t.Run("plain tetap ditolak menjadi ErrNoVision", func(t *testing.T) {
		var calls atomic.Int32
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"error":{"message":"vision unsupported"}}`)
		})

		_, err := c.chatVisionJSON(context.Background(), []chatMessage{
			{Role: "system", Content: "uji"},
			{Role: "user", Content: "lihat", Image: "data:image/jpeg;base64,AQID"},
		})
		if !errors.Is(err, ErrNoVision) {
			t.Errorf("err = %v, ingin ErrNoVision", err)
		}
		if calls.Load() != 2 {
			t.Errorf("dipanggil %d kali, ingin 2", calls.Load())
		}
	})
}

func TestNemotronModelTuning(t *testing.T) {
	if maxTok, kw := modelTuning("", "nvidia/nemotron-3-ultra-550b-a55b"); maxTok != 8192 || kw["enable_thinking"] != false {
		t.Fatalf("modelTuning ultra = (%d, %v), ingin (8192, enable_thinking=false)", maxTok, kw)
	}
	if maxTok, kw := modelTuning("", "nvidia/nemotron-3.5-super-vl-120b-a12b"); maxTok != 2048 || kw["enable_thinking"] != false {
		t.Fatalf("modelTuning vl = (%d, %v), ingin (2048, enable_thinking=false)", maxTok, kw)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["max_tokens"] != float64(8192) {
			t.Errorf("panggilan %d max_tokens = %v, ingin 8192", n, body["max_tokens"])
		}
		kw, _ := body["chat_template_kwargs"].(map[string]any)
		if kw == nil || kw["enable_thinking"] != false {
			t.Errorf("panggilan %d chat_template_kwargs = %v, ingin enable_thinking=false", n, body["chat_template_kwargs"])
		}
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"unsupported response_format"}}`)
			return
		}
		if _, ok := body["temperature"]; ok {
			t.Errorf("mode plain tidak boleh mengirim temperature")
		}
		if _, ok := body["response_format"]; ok {
			t.Errorf("mode plain tidak boleh mengirim response_format")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}"}}]}`)
	}))
	t.Cleanup(srv.Close)

	c := New(config.AI{
		BaseURL:  srv.URL + "/v1",
		APIKey:   testKey,
		LLMModel: "nvidia/nemotron-3-ultra-550b-a55b",
	}, srv.Client())
	c.backoff = func(int) time.Duration { return time.Millisecond }

	got, err := c.chatJSON(context.Background(), []chatMessage{
		{Role: "user", Content: "uji"},
	})
	if err != nil {
		t.Fatalf("chatJSON err = %v", err)
	}
	if got != `{"ok":true}` || calls.Load() != 2 {
		t.Errorf("got=%q calls=%d", got, calls.Load())
	}
}

func TestLLMThinkingAndUsageTelemetry(t *testing.T) {
	for _, wantThinking := range []bool{true, false} {
		name := fmt.Sprintf("qwen thinking=%v", wantThinking)
		t.Run(name, func(t *testing.T) {
			var gotMaxTokens float64
			var gotThinking any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if v, ok := body["max_tokens"].(float64); ok {
					gotMaxTokens = v
				}
				if kw, ok := body["chat_template_kwargs"].(map[string]any); ok {
					gotThinking = kw["enable_thinking"]
				}
				io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}"}}]}`)
			}))
			t.Cleanup(srv.Close)

			c := New(config.AI{
				BaseURL:     srv.URL + "/v1",
				APIKey:      testKey,
				LLMModel:    "qwen/qwen4-35b-a3b",
				LLMThinking: wantThinking,
			}, srv.Client())
			c.backoff = func(int) time.Duration { return time.Millisecond }

			if _, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "uji"}}); err != nil {
				t.Fatalf("chatJSON err = %v", err)
			}
			if gotThinking != wantThinking {
				t.Fatalf("enable_thinking = %v, ingin %v", gotThinking, wantThinking)
			}
			wantMax := float64(0)
			if wantThinking {
				wantMax = float64(thinkingMaxTokens)
			}
			if gotMaxTokens != wantMax {
				t.Fatalf("max_tokens = %v, ingin %v", gotMaxTokens, wantMax)
			}
		})
	}

	t.Run("parseChatHTTPResponseUsage", func(t *testing.T) {
		c := &Client{}
		raw := `{"choices":[{"message":{"content":"{\"ok\":true}","reasoning_content":"abc"}}],"usage":{"prompt_tokens":10,"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":7}}}`
		content, usage, err := c.parseChatHTTPResponseUsage(context.Background(), strings.NewReader(raw))
		if err != nil {
			t.Fatalf("parseChatHTTPResponseUsage err = %v", err)
		}
		if content != `{"ok":true}` {
			t.Fatalf("content = %q", content)
		}
		if usage.PromptTokens != 10 || usage.CompletionTokens != 20 || usage.ReasoningTokens != 7 || usage.ReasoningChars != 3 {
			t.Fatalf("usage = %+v, ingin prompt=10 completion=20 reasoning=7 chars=3", usage)
		}
	})

	t.Run("nvidia default reasoning token budget", func(t *testing.T) {
		nv := &Client{baseURL: "https://integrate.api.nvidia.com/v1"}
		tok, kw, th := nv.textTuning("moonshotai/kimi-k3.1-pro", 8192, nil)
		if tok != thinkingMaxTokens || kw != nil || th {
			t.Fatalf("nvidia textTuning = (%d, %v, %v), ingin (%d, nil, false)", tok, kw, th, thinkingMaxTokens)
		}
		local := &Client{baseURL: "http://127.0.0.1:1/v1"}
		tok, kw, th = local.textTuning("moonshotai/kimi-k3.1-pro", 8192, nil)
		if tok != 8192 || kw != nil || th {
			t.Fatalf("local textTuning = (%d, %v, %v), ingin (8192, nil, false)", tok, kw, th)
		}
	})

	t.Run("minimax thinking omits response_format", func(t *testing.T) {
		for _, wantThinking := range []bool{true, false} {
			t.Run(fmt.Sprintf("thinking=%v", wantThinking), func(t *testing.T) {
				var gotThinking any
				var gotMaxTokens float64
				var hasTemp, hasRespFmt bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatalf("decode body: %v", err)
					}
					if v, ok := body["max_tokens"].(float64); ok {
						gotMaxTokens = v
					}
					if kw, ok := body["chat_template_kwargs"].(map[string]any); ok {
						gotThinking = kw["enable_thinking"]
					}
					_, hasTemp = body["temperature"]
					_, hasRespFmt = body["response_format"]
					io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}","reasoning_content":"ok"}}]}`)
				}))
				t.Cleanup(srv.Close)

				c := New(config.AI{
					BaseURL:     srv.URL + "/v1",
					APIKey:      testKey,
					LLMModel:    "minimaxai/minimax-m3.1-flash",
					LLMThinking: wantThinking,
				}, srv.Client())
				c.backoff = func(int) time.Duration { return time.Millisecond }

				if _, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "uji"}}); err != nil {
					t.Fatalf("chatJSON err = %v", err)
				}
				if gotThinking != wantThinking {
					t.Fatalf("enable_thinking = %v, ingin %v", gotThinking, wantThinking)
				}
				if !hasTemp {
					t.Fatalf("ingin temperature terkirim")
				}
				if wantThinking {
					if hasRespFmt {
						t.Fatalf("minimax thinking=true tidak boleh mengirim response_format")
					}
					if gotMaxTokens != float64(thinkingMaxTokens) {
						t.Fatalf("max_tokens = %v, ingin %d", gotMaxTokens, thinkingMaxTokens)
					}
				} else if !hasRespFmt {
					t.Fatalf("minimax thinking=false harus mengirim response_format")
				}
			})
		}
	})
}

func TestDescribeClipVideoAndFallback(t *testing.T) {
	times := []float64{0.1, 0.5, 1.0, 1.5, 2.0, 2.5, 3.0, 3.5, 4.0}
	t.Run("kirim video_url dan score version", func(t *testing.T) {
		var sawVideo bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model    string `json:"model"`
				Messages []struct {
					Content any `json:"content"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Model != "nvidia/nemotron-3.5-super-vl-120b-a12b" {
				t.Errorf("model = %q", body.Model)
			}
			if len(body.Messages) > 1 {
				if parts, ok := body.Messages[1].Content.([]any); ok && len(parts) > 1 {
					if part, ok := parts[1].(map[string]any); ok && part["type"] == "video_url" {
						if vu, ok := part["video_url"].(map[string]any); ok {
							if u, _ := vu["url"].(string); strings.HasPrefix(u, "data:video/mp4;base64,") {
								sawVideo = true
							}
						}
					}
				}
			}
			io.WriteString(w, chatReply(`{"visual":{"produk":"Kaleng DetoGreen","aksi":"Zoom perlahan ke kaleng","gerakan_kamera":"Zoom in halus","awal":"Tangan memegang kaleng","akhir":"Kaleng diletakkan di meja","nama_produk":["DetoGreen"]}}`))
		}))
		t.Cleanup(srv.Close)

		c := New(config.AI{
			BaseURL:     srv.URL + "/v1",
			APIKey:      testKey,
			LLMModel:    "nvidia/nemotron-3-ultra-550b-a55b",
			VisionModel: "nvidia/nemotron-3.5-super-vl-120b-a12b",
			VisionMode:  "video",
		}, srv.Client())
		c.backoff = func(int) time.Duration { return time.Millisecond }

		if !c.NativeVideoEnabled() {
			t.Fatal("NativeVideoEnabled seharusnya true")
		}
		if sv := c.ScoreVersion(); !strings.HasSuffix(sv, ":video-v2") {
			t.Fatalf("ScoreVersion = %q, ingin akhiran :video-v2", sv)
		}
		if vv := VisionVersion(c.ScoreVersion()); !strings.HasSuffix(vv, ":video-v2") {
			t.Fatalf("VisionVersion = %q, ingin akhiran :video-v2", vv)
		}
		v, err := c.DescribeClipVideo(context.Background(), []byte("ftypmp4"), 4.2, times)
		if err != nil {
			t.Fatalf("DescribeClipVideo err = %v", err)
		}
		if !sawVideo || v.Product != "Kaleng DetoGreen" || v.Camera != "Zoom in halus" || len(v.Keywords) != 1 || v.Keywords[0] != "DetoGreen" {
			t.Fatalf("sawVideo=%v visual=%+v", sawVideo, v)
		}

		autoClient := New(config.AI{BaseURL: "http://x/v1", LLMModel: "m", VisionModel: "nvidia/nemotron-3.5-super-vl-120b-a12b"}, nil)
		if !autoClient.NativeVideoEnabled() {
			t.Fatal("super-vl tanpa RANGKAI_VISION_MODE seharusnya default video")
		}
		sheetClient := New(config.AI{BaseURL: "http://x/v1", LLMModel: "m", VisionModel: "nvidia/nemotron-3.5-super-vl-120b-a12b", VisionMode: "sheet"}, nil)
		if sheetClient.NativeVideoEnabled() {
			t.Fatal("VisionMode=sheet seharusnya mematikan native video")
		}
	})

	t.Run("ditolak menjadi ErrNoVideo dan matikan native video", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"error":{"message":"video_url unsupported"}}`)
		}))
		t.Cleanup(srv.Close)

		c := New(config.AI{
			BaseURL:     srv.URL + "/v1",
			APIKey:      testKey,
			LLMModel:    "nvidia/nemotron-3-ultra-550b-a55b",
			VisionModel: "qwen/qwen4-35b-a3b",
			VisionMode:  "video",
		}, srv.Client())
		c.backoff = func(int) time.Duration { return time.Millisecond }

		_, err := c.DescribeClipVideo(context.Background(), []byte("ftypmp4"), 4.2, times)
		if !errors.Is(err, ErrNoVideo) {
			t.Fatalf("err = %v, ingin ErrNoVideo", err)
		}
		if c.NativeVideoEnabled() {
			t.Fatal("NativeVideoEnabled seharusnya false setelah ditolak")
		}
		if calls.Load() != 2 {
			t.Errorf("calls = %d, ingin 2", calls.Load())
		}
	})
}

func TestFallbackModelOnOverload(t *testing.T) {
	t.Run("resolveFallbackModel", func(t *testing.T) {
		if got := resolveFallbackModel("", "https://integrate.api.nvidia.com/v1", "nvidia/nemotron-3-ultra-550b-a55b"); got != "qwen/qwen4-35b-a3b" {
			t.Fatalf("nvidia auto fallback = %q", got)
		}
		if got := resolveFallbackModel("none", "https://integrate.api.nvidia.com/v1", "nvidia/nemotron-3-ultra-550b-a55b"); got != "" {
			t.Fatalf("opt-out none = %q, ingin kosong", got)
		}
		if got := resolveFallbackModel("custom/model", "http://127.0.0.1:20128/v1", "cx/gpt-6-luna"); got != "custom/model" {
			t.Fatalf("explicit fallback = %q", got)
		}
		if got := resolveFallbackModel("", "http://127.0.0.1:20128/v1", "cx/gpt-6-luna"); got != "" {
			t.Fatalf("non-nvidia default = %q, ingin kosong", got)
		}
	})

	t.Run("503 primary failover ke qwen4 untuk text dan vision", func(t *testing.T) {
		var mu sync.Mutex
		var models []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			mu.Lock()
			models = append(models, body.Model)
			mu.Unlock()
			if body.Model != "qwen/qwen4-35b-a3b" {
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, `{"error":{"message":"upstream busy"}}`)
				return
			}
			io.WriteString(w, chatReply(`{"ok":true}`))
		}))
		t.Cleanup(srv.Close)

		c := New(config.AI{
			BaseURL:       srv.URL + "/v1",
			APIKey:        testKey,
			LLMModel:      "nvidia/nemotron-3-ultra-550b-a55b",
			VisionModel:   "nvidia/nemotron-3.5-super-vl-120b-a12b",
			FallbackModel: "qwen/qwen4-35b-a3b",
		}, srv.Client())
		c.backoff = func(int) time.Duration { return time.Millisecond }

		got, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "uji"}})
		if err != nil || got != `{"ok":true}` {
			t.Fatalf("chatJSON got=%q err=%v", got, err)
		}

		gotV, err := c.chatVisionJSON(context.Background(), []chatMessage{
			{Role: "system", Content: "uji"},
			{Role: "user", Content: "lihat", Image: "data:image/jpeg;base64,AQID"},
		})
		if err != nil || gotV != `{"ok":true}` {
			t.Fatalf("chatVisionJSON got=%q err=%v", gotV, err)
		}

		mu.Lock()
		defer mu.Unlock()
		wantLen := (maxTries + 1) * 2
		if len(models) != wantLen {
			t.Fatalf("models called = %v (len %d), ingin len %d", models, len(models), wantLen)
		}
		if models[0] != "nvidia/nemotron-3-ultra-550b-a55b" || models[maxTries] != "qwen/qwen4-35b-a3b" {
			t.Fatalf("urutan text failover salah: %v", models)
		}
		if models[maxTries+1] != "nvidia/nemotron-3.5-super-vl-120b-a12b" || models[wantLen-1] != "qwen/qwen4-35b-a3b" {
			t.Fatalf("urutan vision failover salah: %v", models)
		}
	})

	t.Run("503 pada native video tidak mematikan NativeVideoEnabled permanen", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"error":{"message":"overloaded"}}`)
		}))
		t.Cleanup(srv.Close)

		c := New(config.AI{
			BaseURL:       srv.URL + "/v1",
			APIKey:        testKey,
			LLMModel:      "nvidia/nemotron-3-ultra-550b-a55b",
			VisionModel:   "nvidia/nemotron-3.5-super-vl-120b-a12b",
			VisionMode:    "video",
			FallbackModel: "qwen/qwen4-35b-a3b",
		}, srv.Client())
		c.backoff = func(int) time.Duration { return time.Millisecond }

		times := []float64{0.1, 0.5, 1.0, 1.5, 2.0, 2.5, 3.0, 3.5, 4.0}
		_, err := c.DescribeClipVideo(context.Background(), []byte("ftypmp4"), 4.2, times)
		if !errors.Is(err, ErrNoVideo) {
			t.Fatalf("err = %v, ingin ErrNoVideo", err)
		}
		if !c.NativeVideoEnabled() {
			t.Fatal("503 sementara tidak boleh mematikan NativeVideoEnabled permanen")
		}
	})
}
