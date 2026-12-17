package config

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// unsetForTest menghapus variabel selama tes dan mengembalikannya sesudahnya.
func unsetForTest(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func writeEnv(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDotEnv(t *testing.T) {
	unsetForTest(t, "T_PLAIN", "T_QUOTED", "T_SINGLE", "T_EXPORT", "T_COMMENT", "T_EMPTY", "T_HASH")
	t.Setenv("T_SHELL", "dari-shell")

	p := writeEnv(t, "\xef\xbb\xbf# komentar\r\n"+
		"T_PLAIN=http://127.0.0.1:20128/v1\r\n"+
		"\r\n"+
		"T_QUOTED=\"ada spasi # bukan komentar\"\r\n"+
		"T_SINGLE='sk-abc'\r\n"+
		"export T_EXPORT=ya\r\n"+
		"T_COMMENT=nilai # catatan\r\n"+
		"T_HASH=a#b\r\n"+
		"T_EMPTY=\r\n"+
		"T_SHELL=dari-file\r\n")
	if err := loadDotEnv(p); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"T_PLAIN":   "http://127.0.0.1:20128/v1",
		"T_QUOTED":  "ada spasi # bukan komentar",
		"T_SINGLE":  "sk-abc",
		"T_EXPORT":  "ya",
		"T_COMMENT": "nilai",
		"T_HASH":    "a#b",
		"T_EMPTY":   "",
		"T_SHELL":   "dari-shell", // environment asli menang atas .env
	}
	for k, v := range want {
		got, ok := os.LookupEnv(k)
		if !ok || got != v {
			t.Errorf("%s = %q (ada=%v), mau %q", k, got, ok, v)
		}
	}
}

func TestLoadDotEnvMissingFileIsFine(t *testing.T) {
	if err := loadDotEnv(filepath.Join(t.TempDir(), ".env")); err != nil {
		t.Fatalf("file tidak ada seharusnya bukan error: %v", err)
	}
}

func TestLoadDotEnvErrorsHideValues(t *testing.T) {
	unsetForTest(t, "T_KEY")
	for name, content := range map[string]string{
		"tanpa sama dengan": "sk-rahasia-sekali\n",
		"nama tidak valid":  "API KEY=sk-rahasia-sekali\n",
		"kutip tak ditutup": "T_KEY=\"sk-rahasia-sekali\n",
	} {
		err := loadDotEnv(writeEnv(t, content))
		if err == nil {
			t.Errorf("%s: seharusnya error", name)
			continue
		}
		if strings.Contains(err.Error(), "rahasia") {
			t.Errorf("%s: pesan error membocorkan nilai: %v", name, err)
		}
	}
}

func TestLoadAI(t *testing.T) {
	keys := []string{
		"RANGKAI_AI_BASE_URL", "RANGKAI_AI_API_KEY", "RANGKAI_AI_API_COUNT",
		"RANGKAI_AI_API_KEY_1", "RANGKAI_AI_API_KEY_2", "RANGKAI_AI_API_KEY_3",
		"RANGKAI_AI_API_1", "RANGKAI_AI_API_2", "RANGKAI_AI_API_3",
		"RANGKAI_AI_STT_CONCURRENCY", "RANGKAI_AI_VISION_CONCURRENCY", "RANGKAI_AI_LLM_CONCURRENCY",
		"RANGKAI_LLM_MODEL", "RANGKAI_VISION_MODEL", "RANGKAI_VISION_MODE", "RANGKAI_FALLBACK_MODEL",
		"RANGKAI_LLM_THINKING", "RANGKAI_AI_TIMEOUT_SEC", "RANGKAI_STT_MODEL", "RANGKAI_STT_BASE_URL", "RANGKAI_STT_API_KEY",
	}

	t.Run("mati tanpa base url", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		ai, err := loadAI()
		if err != nil || ai.Enabled() || !reflect.DeepEqual(ai, AI{}) {
			t.Fatalf("ai=%+v err=%v, mau kosong dan mati", ai, err)
		}
	})

	t.Run("lengkap", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", " http://127.0.0.1:20128/v1/ ")
		t.Setenv("RANGKAI_AI_API_KEY", "sk-rahasia-sekali")
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		t.Setenv("RANGKAI_STT_MODEL", "groq/whisper-large-v3")
		ai, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if !ai.Enabled() || ai.BaseURL != "http://127.0.0.1:20128/v1" || ai.STTModel != "groq/whisper-large-v3" {
			t.Fatalf("ai=%+v", ai)
		}

		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", ai)
		if strings.Contains(log.String(), "rahasia") || !strings.Contains(log.String(), "ai.api_key=ada") {
			t.Fatalf("log tidak boleh memuat API key: %s", log.String())
		}
	})

	t.Run("lengkap dengan vision model", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", " http://127.0.0.1:20128/v1/ ")
		t.Setenv("RANGKAI_AI_API_KEY", "sk-rahasia-sekali")
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		t.Setenv("RANGKAI_VISION_MODEL", " cx/gpt-6.3-astra ")
		t.Setenv("RANGKAI_STT_MODEL", "groq/whisper-large-v3")
		ai, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if ai.VisionModel != "cx/gpt-6.3-astra" {
			t.Fatalf("VisionModel = %q, ingin %q", ai.VisionModel, "cx/gpt-6.3-astra")
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", ai)
		if strings.Contains(log.String(), "rahasia") || !strings.Contains(log.String(), "ai.vision=cx/gpt-6.3-astra") || !strings.Contains(log.String(), "ai.api_key=ada") {
			t.Fatalf("log tidak sesuai: %s", log.String())
		}
	})

	t.Run("url tidak valid", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "127.0.0.1:20128/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error untuk URL tanpa http://")
		}
	})

	t.Run("error url tidak membocorkan nilai", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		for _, raw := range []string{
			"ftp://admin:rahasia@ai.contoh.com/v1",
			"ai.contoh.com/v1?key=rahasia",
			"http://admin:rahasia@ai.contoh.com:port/v1",
		} {
			t.Setenv("RANGKAI_AI_BASE_URL", raw)
			if _, err := loadAI(); err == nil || strings.Contains(err.Error(), "rahasia") {
				t.Errorf("%s: err = %v, mau error tanpa nilainya", raw, err)
			}
		}
	})

	t.Run("tanpa model", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "http://127.0.0.1:20128/v1")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error bila tidak ada model sama sekali")
		}
	})

	t.Run("stt terpisah dari llm", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", " https://integrate.api.nvidia.com/v1/ ")
		t.Setenv("RANGKAI_AI_API_KEY", "nvapi-rahasia-llm")
		t.Setenv("RANGKAI_LLM_MODEL", "qwen/qwen4-35b-a3b")
		t.Setenv("RANGKAI_STT_BASE_URL", " https://api.groq.com/openai/v1/ ")
		t.Setenv("RANGKAI_STT_API_KEY", "gsk-rahasia-stt")
		t.Setenv("RANGKAI_STT_MODEL", "whisper-large-v3")
		ai, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if !ai.Enabled() || ai.STTBaseURL != "https://api.groq.com/openai/v1" || ai.STTAPIKey != "gsk-rahasia-stt" {
			t.Fatalf("ai=%+v", ai)
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", ai)
		if strings.Contains(log.String(), "rahasia") || !strings.Contains(log.String(), "ai.stt_base_url=https://api.groq.com") {
			t.Fatalf("log tidak sesuai: %s", log.String())
		}
	})

	t.Run("hanya stt base url", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_STT_BASE_URL", "https://api.groq.com/openai/v1")
		t.Setenv("RANGKAI_STT_MODEL", "whisper-large-v3")
		ai, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if !ai.Enabled() || ai.BaseURL != "" || ai.STTBaseURL != "https://api.groq.com/openai/v1" {
			t.Fatalf("ai=%+v", ai)
		}
	})

	t.Run("hanya stt base url tanpa model", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_STT_BASE_URL", "https://api.groq.com/openai/v1")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error bila hanya RANGKAI_STT_BASE_URL tanpa RANGKAI_STT_MODEL")
		}
	})

	t.Run("error stt url tidak membocorkan nilai", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "qwen/qwen4-35b-a3b")
		for _, raw := range []string{
			"ftp://admin:rahasia@stt.contoh.com/v1",
			"stt.contoh.com/v1?key=rahasia",
			"http://admin:rahasia@stt.contoh.com:port/v1",
		} {
			t.Setenv("RANGKAI_STT_BASE_URL", raw)
			if _, err := loadAI(); err == nil || strings.Contains(err.Error(), "rahasia") {
				t.Errorf("%s: err = %v, mau error tanpa nilainya", raw, err)
			}
		}
	})

	t.Run("vision mode video", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "nvidia/nemotron-3-ultra-550b-a55b")
		t.Setenv("RANGKAI_VISION_MODEL", "nvidia/nemotron-3.5-super-vl-120b-a12b")
		t.Setenv("RANGKAI_VISION_MODE", " VIDEO ")
		ai, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if ai.VisionMode != "video" {
			t.Fatalf("VisionMode = %q, ingin video", ai.VisionMode)
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", ai)
		if !strings.Contains(log.String(), "ai.vision_mode=video") {
			t.Fatalf("log tidak memuat vision_mode: %s", log.String())
		}
	})

	t.Run("vision mode tidak valid", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "nvidia/nemotron-3-ultra-550b-a55b")
		t.Setenv("RANGKAI_VISION_MODE", "gif")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error untuk RANGKAI_VISION_MODE tidak valid")
		}
	})

	t.Run("fallback model", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "nvidia/nemotron-3-ultra-550b-a55b")
		t.Setenv("RANGKAI_FALLBACK_MODEL", " qwen/qwen4-35b-a3b ")
		ai, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if ai.FallbackModel != "qwen/qwen4-35b-a3b" {
			t.Fatalf("FallbackModel = %q, ingin qwen/qwen4-35b-a3b", ai.FallbackModel)
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", ai)
		if !strings.Contains(log.String(), "ai.fallback=qwen/qwen4-35b-a3b") {
			t.Fatalf("log tidak memuat fallback: %s", log.String())
		}
	})

	t.Run("llm thinking", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "nvidia/nemotron-3-ultra-550b-a55b")
		aiOff, err := loadAI()
		if err != nil || aiOff.LLMThinking {
			t.Fatalf("unset: LLMThinking=%v err=%v", aiOff.LLMThinking, err)
		}
		t.Setenv("RANGKAI_LLM_THINKING", "on")
		aiOn, err := loadAI()
		if err != nil || !aiOn.LLMThinking {
			t.Fatalf("on: LLMThinking=%v err=%v", aiOn.LLMThinking, err)
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", aiOn)
		if !strings.Contains(log.String(), "ai.llm_thinking=true") {
			t.Fatalf("log tidak memuat llm_thinking: %s", log.String())
		}
	})

	t.Run("request timeout", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "nvidia/nemotron-3-ultra-550b-a55b")
		t.Setenv("RANGKAI_AI_TIMEOUT_SEC", "900")
		aiCfg, err := loadAI()
		if err != nil || aiCfg.RequestTimeout != 900*time.Second {
			t.Fatalf("timeout = %v, err = %v; ingin 900s", aiCfg.RequestTimeout, err)
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", aiCfg)
		if !strings.Contains(log.String(), "ai.timeout_detik=900") {
			t.Fatalf("log tidak memuat timeout_detik: %s", log.String())
		}
		t.Setenv("RANGKAI_AI_TIMEOUT_SEC", "5")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error untuk RANGKAI_AI_TIMEOUT_SEC < 30")
		}
	})

	t.Run("multi api key dan concurrency otomatis", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "https://integrate.api.nvidia.com/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "qwen/qwen4-35b-a3b")
		t.Setenv("RANGKAI_AI_API_COUNT", "3")
		t.Setenv("RANGKAI_AI_API_KEY_1", "nvapi-kunci-rahasia-satu")
		t.Setenv("RANGKAI_AI_API_2", "nvapi-kunci-rahasia-dua")
		t.Setenv("RANGKAI_AI_API_KEY_3", "nvapi-kunci-rahasia-tiga")

		aiCfg, err := loadAI()
		if err != nil {
			t.Fatal(err)
		}
		if len(aiCfg.APIKeys) != 3 || aiCfg.APIKey != "nvapi-kunci-rahasia-satu" {
			t.Fatalf("APIKeys = %v, APIKey = %q", aiCfg.APIKeys, aiCfg.APIKey)
		}
		if aiCfg.STTConcurrency != 6 || aiCfg.VisionConcurrency != 6 || aiCfg.LLMConcurrency != 9 {
			t.Fatalf("concurrency = (%d,%d,%d), ingin (6,6,9)", aiCfg.STTConcurrency, aiCfg.VisionConcurrency, aiCfg.LLMConcurrency)
		}
		var log strings.Builder
		slog.New(slog.NewTextHandler(&log, nil)).Info("AI aktif", "ai", aiCfg)
		s := log.String()
		if strings.Contains(s, "rahasia") || !strings.Contains(s, "ai.jumlah_api_key=3") {
			t.Fatalf("log harus meredaksi semua key dan mencatat jumlah_api_key=3: %s", s)
		}

		t.Setenv("RANGKAI_AI_API_KEY_3", "")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error bila RANGKAI_AI_API_COUNT=3 tetapi key ke-3 kosong")
		}
	})
}

func TestAILogBaseURL(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"http://127.0.0.1:20128/v1", "http://127.0.0.1:20128"},
		{"https://ai.contoh.com/v1", "https://ai.contoh.com"},
		{"http://[::1]:20128/v1", "http://[::1]:20128"},
		{"https://admin:rahasia@ai.contoh.com:8443/v1", "https://ai.contoh.com:8443"},
		{"https://rahasia@ai.contoh.com/v1", "https://ai.contoh.com"},
		{"https://ai.contoh.com/v1?key=rahasia", "https://ai.contoh.com"},
		{"https://ai.contoh.com?key=rahasia#rahasia", "https://ai.contoh.com"},
		{"https://ai.contoh.com/rahasia/v1", "https://ai.contoh.com"},
		{"http://admin:rahasia@ai.contoh.com:port/v1", "tidak sah"},
		{"http://%zz/rahasia", "tidak sah"},
		{"ai.contoh.com/rahasia", "tidak sah"},
		{"ftp://rahasia/v1", "tidak sah"},
		{"http:///rahasia", "tidak sah"},
	}
	for _, c := range cases {
		var log strings.Builder
		slog.New(slog.NewJSONHandler(&log, nil)).Info("AI aktif", "ai", AI{BaseURL: c.raw, LLMModel: "m"})
		var line struct {
			AI struct {
				BaseURL string `json:"base_url"`
			} `json:"ai"`
		}
		if err := json.Unmarshal([]byte(log.String()), &line); err != nil {
			t.Fatal(err)
		}
		if line.AI.BaseURL != c.want || strings.Contains(log.String(), "rahasia") {
			t.Errorf("base URL %q dicatat sebagai %s, mau %q", c.raw, log.String(), c.want)
		}
	}
}

func TestAllowedHosts(t *testing.T) {
	cases := []struct {
		env, addr string
		want      []string
	}{
		{"", "127.0.0.1:8080", nil},
		{"", "0.0.0.0:8080", nil},
		{"", ":8080", nil},
		{"", "rangkai.lan:8080", []string{"rangkai.lan"}},
		{"Rangkai.Example.com, .dokploy.host:443 [::1]:80", "0.0.0.0:8080",
			[]string{"rangkai.example.com", ".dokploy.host", "::1"}},
		{"*", "127.0.0.1:8080", []string{"*"}},
		{"contoh.com.", "[::1]:8080", []string{"contoh.com"}},
	}
	for _, c := range cases {
		got := allowedHosts(c.env, c.addr)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("allowedHosts(%q, %q) = %q, ingin %q", c.env, c.addr, got, c.want)
		}
	}
}
