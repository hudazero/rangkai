package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rangkai/internal/config"
)

// assertNoKeyPrefix gagal bila s memuat awalan API key sepanjang minKeyTail
// karakter atau lebih (awalan pendek seperti "sk-t" sudah cukup sebagai tanda
// potongan key ikut bocor).
func assertNoKeyPrefix(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, testKey[:minKeyTail]) {
		t.Errorf("teks memuat potongan API key %q: %q", testKey[:minKeyTail], s)
	}
}

func TestErrorTextRedactsBeforeShorten(t *testing.T) {
	// escapedKey adalah API key dengan "-" ditulis sebagai escape JSON (backslash-u002d):
	// di body mentah key tidak terlihat, baru muncul setelah JSON-nya dibaca.
	escapedKey := strings.ReplaceAll(testKey, "-", `\`+"u002d")
	if strings.Contains(escapedKey, testKey[:minKeyTail]) {
		t.Fatalf("escapedKey %q masih memuat awalan key apa adanya", escapedKey)
	}
	cases := map[string]string{
		"spasi sebelum key":  `{"error":{"message":"` + strings.Repeat("x", 290) + ` key ` + testKey + `"}}`,
		"key di-escape JSON": `{"error":{"message":"` + strings.Repeat("x", 285) + ` ` + escapedKey + `"}}`,
		// Body lebih panjang dari maxErrBody sehingga key terpotong saat
		// dibaca; spasi dirapikan shorten, jadi sisa key ada di awal pesan.
		"terpotong maxErrBody": strings.Repeat(" ", maxErrBody-8) + testKey + " ekor",
	}
	// Key (apa adanya dan di-escape JSON) diletakkan di setiap posisi di
	// sekitar batas potong 300 rune.
	for off := 280; off <= 305; off++ {
		cases[fmt.Sprintf("posisi %d", off)] = `{"error":{"message":"` + strings.Repeat("x", off) + testKey + ` sisa pesan"}}`
		cases[fmt.Sprintf("escape posisi %d", off)] = `{"error":{"message":"` + strings.Repeat("x", off) + escapedKey + ` sisa pesan"}}`
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, body)
			})
			_, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "halo"}})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
				t.Fatalf("err = %v, ingin *APIError 401", err)
			}
			assertNoKeyPrefix(t, apiErr.Message)
			assertNoKeyPrefix(t, err.Error())
			if calls.Load() != 1 {
				t.Errorf("dipanggil %d kali, ingin 1", calls.Load())
			}
		})
	}
}

func TestRedactBody(t *testing.T) {
	c := &Client{apiKey: testKey}
	for _, tc := range []struct{ in, want string }{
		{"kunci " + testKey + " ditolak", "kunci *** ditolak"},
		{testKey + testKey, "******"},
		{"terpotong " + testKey[:10], "terpotong ***"},
		{"terpotong " + testKey[:minKeyTail] + "  \n", "terpotong ***"},
		{"terlalu pendek " + testKey[:minKeyTail-1], "terlalu pendek " + testKey[:minKeyTail-1]},
		{"tanpa key", "tanpa key"},
	} {
		if got := c.redactBody(tc.in); got != tc.want {
			t.Errorf("redactBody(%q) = %q, ingin %q", tc.in, got, tc.want)
		}
	}
	if got := (&Client{}).redactBody("apa adanya " + testKey[:6]); got != "apa adanya "+testKey[:6] {
		t.Errorf("tanpa API key, teks tidak boleh diubah: %q", got)
	}
}

// slowHandler menunda jawaban sampai klien memutus koneksi.
func slowHandler(calls *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func TestDoDoesNotRetryTimeout(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(slowHandler(&calls))
	t.Cleanup(srv.Close)
	// Key ikut di alamat supaya pesan *url.Error memuatnya dan redactErr
	// benar-benar membungkus error timeout.
	c := New(config.AI{
		BaseURL:  srv.URL + "/" + testKey + "/v1",
		APIKey:   testKey,
		STTModel: "whisper-test",
		LLMModel: "llm-test",
	}, &http.Client{Timeout: 100 * time.Millisecond, Transport: srv.Client().Transport})
	c.backoff = func(int) time.Duration { return time.Millisecond }

	start := time.Now()
	_, err := c.ScorePair(context.Background(), testPair)
	if err == nil {
		t.Fatal("ingin error timeout")
	}
	if calls.Load() != 1 {
		t.Errorf("dipanggil %d kali, ingin 1 (timeout tidak diulang)", calls.Load())
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("errors.Is(err, DeadlineExceeded) = false: %v", err)
	}
	if !IsTimeout(err) {
		t.Errorf("IsTimeout = false: %v", err)
	}
	if errors.Is(err, ErrBadAnswer) {
		t.Errorf("timeout bukan jawaban rusak: %v", err)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("error membocorkan API key: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("butuh %v, timeout seharusnya langsung dikembalikan", d)
	}
}

func TestDoRetriesTemporaryStatusAndNetwork(t *testing.T) {
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				http.Error(w, "sibuk", status)
			})
			_, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "halo"}})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != status {
				t.Fatalf("err = %v, ingin APIError %d", err, status)
			}
			if IsTimeout(err) {
				t.Errorf("status %d dari server bukan timeout klien", status)
			}
			if calls.Load() != maxTries {
				t.Errorf("dipanggil %d kali, ingin %d", calls.Load(), maxTries)
			}
		})
	}

	t.Run("koneksi ditutup tanpa jawaban", func(t *testing.T) {
		var calls atomic.Int32
		c := newLLMTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.Copy(io.Discard, r.Body)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			conn.Close()
		})
		_, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "halo"}})
		if err == nil || !IsTemporary(err) || IsTimeout(err) {
			t.Fatalf("err = %v, ingin error jaringan sementara yang bukan timeout", err)
		}
		if calls.Load() != maxTries {
			t.Errorf("dipanggil %d kali, ingin %d", calls.Load(), maxTries)
		}
	})
}

func TestErrorsHideBaseURL(t *testing.T) {
	const secretPath, secretPass = "RAHASIA-JALUR-7f3k", "sandi-9x2"
	audio := filepath.Join(t.TempDir(), "a.flac")
	if err := os.WriteFile(audio, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func(addr string) error {
		c := New(config.AI{BaseURL: "http://u:" + secretPass + "@" + addr + "/" + secretPath + "/v1?k=" + secretPass,
			STTModel: "whisper-test", LLMModel: "llm-test"}, nil)
		c.backoff = func(int) time.Duration { return time.Millisecond }
		_, err := c.Transcribe(context.Background(), audio, TranscribeOptions{})
		if err == nil {
			t.Fatal("ingin error")
		}
		for _, s := range []string{secretPath, secretPass} {
			if strings.Contains(err.Error(), s) {
				t.Errorf("error memuat rahasia base URL: %v", err)
			}
		}
		return err
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Cannot POST "+r.URL.Path, http.StatusNotFound)
	}))
	addr := srv.Listener.Addr().String()
	var apiErr *APIError
	if err := call(addr); !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("err = %v, ingin APIError 404", err)
	}
	srv.Close()
	err := call(addr)
	var ue *url.Error
	if !errors.As(err, &ue) || ue.URL != "http://"+addr {
		t.Errorf("err = %v, ingin *url.Error dengan alamat tanpa path", err)
	}
	if !IsTemporary(err) || IsTimeout(err) {
		t.Errorf("sifat error berubah: IsTemporary %v IsTimeout %v", IsTemporary(err), IsTimeout(err))
	}
}

// fakeNetErr adalah net.Error tiruan yang tidak cocok dengan
// context.DeadlineExceeded walau Timeout() bernilai true.
type fakeNetErr struct{ timeout bool }

func (e fakeNetErr) Error() string   { return "tiruan " + testKey }
func (e fakeNetErr) Timeout() bool   { return e.timeout }
func (e fakeNetErr) Temporary() bool { return true }

var _ net.Error = fakeNetErr{}

func TestNetError(t *testing.T) {
	c := &Client{apiKey: testKey}

	err := c.netError(fakeNetErr{timeout: true})
	if !errors.Is(err, context.DeadlineExceeded) || !IsTimeout(err) || !IsTemporary(err) {
		t.Errorf("timeout tiruan: Is=%v IsTimeout=%v IsTemporary=%v",
			errors.Is(err, context.DeadlineExceeded), IsTimeout(err), IsTemporary(err))
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("error membocorkan API key: %v", err)
	}
	var fe fakeNetErr
	if !errors.As(err, &fe) {
		t.Error("error asli harus tetap bisa diperiksa dengan errors.As")
	}

	err = c.netError(fakeNetErr{timeout: false})
	if errors.Is(err, context.DeadlineExceeded) || IsTimeout(err) || !IsTemporary(err) {
		t.Errorf("bukan timeout: Is=%v IsTimeout=%v IsTemporary=%v",
			errors.Is(err, context.DeadlineExceeded), IsTimeout(err), IsTemporary(err))
	}
}

func TestIsTimeout(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{fmt.Errorf("bungkus: %w", context.DeadlineExceeded), true},
		{fakeNetErr{timeout: true}, true},
		{deadlineError{err: errors.New("i/o timeout")}, true},
		{fakeNetErr{timeout: false}, false},
		{context.Canceled, false},
		{&APIError{Status: http.StatusRequestTimeout}, false},
		{&APIError{Status: http.StatusGatewayTimeout}, false},
		{&readError{err: io.ErrUnexpectedEOF}, false},
		{&readError{err: fakeNetErr{timeout: true}}, true},
		{ErrBadAnswer, false},
		{nil, false},
	} {
		if got := IsTimeout(tc.err); got != tc.want {
			t.Errorf("IsTimeout(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

func TestIsTemporary(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&APIError{Status: 429}, true},
		{&APIError{Status: 408}, true},
		{&APIError{Status: 502}, true},
		{&APIError{Status: 400}, false},
		{&APIError{Status: 401}, false},
		{&readError{err: io.ErrUnexpectedEOF}, true},
		{fmt.Errorf("bungkus: %w", &readError{err: io.ErrUnexpectedEOF}), true},
		{fakeNetErr{}, true},
		{fmt.Errorf("%w: rusak", ErrBadAnswer), false},
		{io.ErrUnexpectedEOF, false},
		{nil, false},
	} {
		if got := IsTemporary(tc.err); got != tc.want {
			t.Errorf("IsTemporary(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

func TestIsConfigError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&APIError{Status: 401}, true},
		{&APIError{Status: 403}, true},
		{&APIError{Status: 404, Message: "model tidak ada"}, true},
		{fmt.Errorf("bungkus: %w", &APIError{Status: 401}), true},
		{&retryAfterError{APIError: &APIError{Status: 403}, after: time.Second}, true},
		{&APIError{Status: 400, Message: "The model `gpt-x` does not exist"}, true},
		{&APIError{Status: 400, Message: "Invalid model name passed in model=gpt-x"}, true},
		{&APIError{Status: 400, Message: "gpt-x is not a valid model ID"}, true},
		{&APIError{Status: 400, Message: "maximum context length exceeded"}, false},
		{&APIError{Status: 400, Message: "This model does not support JSON mode"}, false},
		{&APIError{Status: 422, Message: "model not found"}, false},
		{&APIError{Status: 429}, false},
		{&APIError{Status: 500}, false},
		{errors.New("401"), false},
		{nil, false},
	} {
		if got := IsConfigError(tc.err); got != tc.want {
			t.Errorf("IsConfigError(%v) = %v, ingin %v", tc.err, got, tc.want)
		}
	}
}

func TestMultiAPIKeyLoadBalanceAndFailover(t *testing.T) {
	t.Run("distribusi round robin ke semua key", func(t *testing.T) {
		var mu sync.Mutex
		authSeen := map[string]int{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			authSeen[r.Header.Get("Authorization")]++
			mu.Unlock()
			io.WriteString(w, `{"choices":[{"message":{"content":"{\"masalah\":[]}"}}]}`)
		}))
		t.Cleanup(srv.Close)

		keys := []string{"nvapi-key-alpha", "nvapi-key-beta", "nvapi-key-gamma"}
		c := New(config.AI{
			BaseURL:  srv.URL + "/v1",
			APIKeys:  keys,
			LLMModel: "qwen/qwen4-35b-a3b",
		}, srv.Client())
		c.backoff = func(int) time.Duration { return time.Millisecond }

		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "uji"}}); err != nil {
					t.Errorf("chatJSON err = %v", err)
				}
			}()
		}
		wg.Wait()

		mu.Lock()
		defer mu.Unlock()
		for _, k := range keys {
			if authSeen["Bearer "+k] == 0 {
				t.Errorf("key %s tidak terpakai: %v", k, authSeen)
			}
		}
	})

	t.Run("failover instan saat key pertama kena 429 dan redaksi semua key", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Header.Get("Authorization") == "Bearer nvapi-key-alpha" {
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"error":{"message":"rate limit nvapi-key-alpha"}}`)
				return
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"{\"masalah\":[]}"}}]}`)
		}))
		t.Cleanup(srv.Close)

		keys := []string{"nvapi-key-alpha", "nvapi-key-beta", "nvapi-key-gamma"}
		c := New(config.AI{
			BaseURL:  srv.URL + "/v1",
			APIKeys:  keys,
			LLMModel: "qwen/qwen4-35b-a3b",
		}, srv.Client())
		c.backoff = func(int) time.Duration { return 5 * time.Second }

		start := time.Now()
		got, err := c.chatJSON(context.Background(), []chatMessage{{Role: "user", Content: "uji"}})
		if err != nil || got != `{"masalah":[]}` {
			t.Fatalf("got=%q err=%v", got, err)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Fatalf("failover terlalu lama (%v), seharusnya tanpa sleep saat masih ada key sehat", d)
		}

		msg := c.redactBody("err nvapi-key-alpha nvapi-key-beta nvapi-key-gamma")
		for _, k := range keys {
			if strings.Contains(msg, k) {
				t.Fatalf("key %s bocor di redactBody: %q", k, msg)
			}
		}
	})
}
