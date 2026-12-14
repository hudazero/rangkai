package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	keys := []string{"RANGKAI_AI_BASE_URL", "RANGKAI_AI_API_KEY", "RANGKAI_LLM_MODEL", "RANGKAI_STT_MODEL"}

	t.Run("mati tanpa base url", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		ai, err := loadAI()
		if err != nil || ai.Enabled() || ai != (AI{}) {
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

	t.Run("url tidak valid", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "127.0.0.1:20128/v1")
		t.Setenv("RANGKAI_LLM_MODEL", "cx/gpt-6-luna")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error untuk URL tanpa http://")
		}
	})

	t.Run("tanpa model", func(t *testing.T) {
		unsetForTest(t, keys...)
		t.Setenv("RANGKAI_AI_BASE_URL", "http://127.0.0.1:20128/v1")
		if _, err := loadAI(); err == nil {
			t.Fatal("seharusnya error bila tidak ada model sama sekali")
		}
	})
}
