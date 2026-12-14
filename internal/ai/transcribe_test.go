package ai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rangkai/internal/config"
)

const testKey = "sk-test-rahasia-123"

// newTestClient membuat client yang mengarah ke handler tes tanpa jeda
// percobaan ulang.
func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(config.AI{BaseURL: srv.URL + "/v1/", APIKey: testKey, STTModel: "whisper-test"}, srv.Client())
	c.backoff = func(int) time.Duration { return time.Millisecond }
	return c
}

func writeAudio(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "klip.flac")
	if err := os.WriteFile(p, []byte("fLaC-data-palsu"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const okBody = `{"task":"transcribe","language":"Indonesian","duration":4.2,
"text":" Halo semuanya. Ini serumnya. ",
"segments":[
 {"id":0,"start":0,"end":1.8,"text":" Halo semuanya.","avg_logprob":-0.2,"no_speech_prob":0.01},
 {"id":1,"start":1.8,"end":1.8,"text":" kosong","avg_logprob":-0.2,"no_speech_prob":0.01},
 {"id":2,"start":2,"end":4.1,"text":" Ini serumnya. ","avg_logprob":-0.3,"no_speech_prob":0.02},
 {"id":3,"start":4.1,"end":4.2,"text":"  ","avg_logprob":-0.3,"no_speech_prob":0.02}
]}`

func TestTranscribeSendsFormAndParses(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("permintaan %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
			t.Errorf("Authorization = %q", got)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("form: %v", err)
		}
		for k, want := range map[string]string{
			"model": "whisper-test", "response_format": "verbose_json",
			"temperature": "0", "language": "", "prompt": "serum Glowy",
		} {
			if got := r.FormValue(k); got != want {
				t.Errorf("field %s = %q, ingin %q", k, got, want)
			}
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("file: %v", err)
		}
		data, _ := io.ReadAll(f)
		if hdr.Filename != "klip.flac" || string(data) != "fLaC-data-palsu" {
			t.Errorf("file %q berisi %q", hdr.Filename, data)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, okBody)
	})

	tr, err := c.Transcribe(context.Background(), writeAudio(t), TranscribeOptions{Prompt: "serum Glowy"})
	if err != nil {
		t.Fatal(err)
	}
	if tr.Language != "id" || tr.Duration != 4.2 || tr.Text != "Halo semuanya. Ini serumnya." {
		t.Errorf("hasil = %+v", tr)
	}
	// Segmen tanpa durasi atau tanpa teks dibuang.
	if len(tr.Segments) != 2 || tr.Segments[0].Text != "Halo semuanya." || tr.Segments[1].Start != 2 {
		t.Errorf("segmen = %+v", tr.Segments)
	}
}

func TestTranscribeRetriesTemporaryErrors(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "0")
			http.Error(w, `{"error":{"message":"rate limit"}}`, http.StatusTooManyRequests)
		case 2:
			http.Error(w, "upstream down", http.StatusBadGateway)
		default:
			io.WriteString(w, okBody)
		}
	})
	if _, err := c.Transcribe(context.Background(), writeAudio(t), TranscribeOptions{}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Errorf("dipanggil %d kali, ingin 3", calls.Load())
	}
}

func TestTranscribeGivesUpAfterMaxTries(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
	})
	_, err := c.Transcribe(context.Background(), writeAudio(t), TranscribeOptions{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 503 || apiErr.Message != "overloaded" {
		t.Fatalf("err = %v", err)
	}
	if !IsTemporary(err) {
		t.Error("503 seharusnya sementara")
	}
	if calls.Load() != maxTries {
		t.Errorf("dipanggil %d kali, ingin %d", calls.Load(), maxTries)
	}
}

func TestTranscribeDoesNotRetryClientErrorsOrLeakKey(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Server yang buruk memantulkan key di pesan error.
		http.Error(w, `{"error":{"message":"invalid key `+testKey+`"}}`, http.StatusUnauthorized)
	})
	_, err := c.Transcribe(context.Background(), writeAudio(t), TranscribeOptions{})
	if err == nil || calls.Load() != 1 {
		t.Fatalf("err = %v, dipanggil %d kali", err, calls.Load())
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("error membocorkan API key: %v", err)
	}
	if IsTemporary(err) {
		t.Error("401 bukan error sementara")
	}
}

func TestTranscribeRetriesMalayAsIndonesian(t *testing.T) {
	var langs []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseMultipartForm(1 << 20)
		langs = append(langs, r.FormValue("language"))
		if r.FormValue("language") == "" {
			io.WriteString(w, `{"language":"malay","duration":1,"text":"saya suka","segments":[{"start":0,"end":1,"text":"saya suka"}]}`)
			return
		}
		io.WriteString(w, `{"language":"indonesian","duration":1,"text":"saya suka banget","segments":[{"start":0,"end":1,"text":"saya suka banget"}]}`)
	})
	tr, err := c.Transcribe(context.Background(), writeAudio(t), TranscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(langs, ",") != ",id" || tr.Language != "id" || tr.Text != "saya suka banget" {
		t.Errorf("bahasa dikirim %q, hasil %+v", langs, tr)
	}
}

func TestTranscribeStopsOnCancel(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	})
	c.backoff = func(int) time.Duration { return time.Hour }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Transcribe(ctx, writeAudio(t), TranscribeOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, ingin DeadlineExceeded", err)
	}
}

func TestNewAndDisabled(t *testing.T) {
	if New(config.AI{}, nil) != nil {
		t.Error("tanpa BaseURL seharusnya nil")
	}
	var nilClient *Client
	if nilClient.STTEnabled() || nilClient.LLMEnabled() {
		t.Error("client nil seharusnya nonaktif")
	}
	c := New(config.AI{BaseURL: "http://x/v1", LLMModel: "m"}, nil)
	if c.STTEnabled() || !c.LLMEnabled() {
		t.Error("hanya LLM yang aktif")
	}
	if _, err := c.Transcribe(context.Background(), "x", TranscribeOptions{}); !errors.Is(err, ErrSTTDisabled) {
		t.Errorf("err = %v", err)
	}
}

func TestLikelySilence(t *testing.T) {
	if !(Segment{NoSpeechProb: 0.9, AvgLogprob: -1.5}).LikelySilence() {
		t.Error("segmen hening seharusnya terdeteksi")
	}
	if (Segment{NoSpeechProb: 0.9, AvgLogprob: -0.3}).LikelySilence() {
		t.Error("teks yakin bukan halusinasi")
	}
}
