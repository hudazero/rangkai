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
