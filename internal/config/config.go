// Package config membaca konfigurasi aplikasi dari environment variable,
// ditambah file .env di folder kerja bila ada. Semua nilai punya default
// supaya aplikasi bisa langsung jalan di localhost.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Config adalah konfigurasi runtime aplikasi.
type Config struct {
	// Addr adalah alamat HTTP server. Default hanya localhost;
	// nanti di Docker diganti ke 0.0.0.0:8080.
	Addr string
	// DataDir menyimpan upload, klip hasil proses, video output, dan database.
	DataDir string
	// FFmpegPath dan FFprobePath boleh berupa nama program di PATH atau path absolut.
	FFmpegPath  string
	FFprobePath string
	// Workers adalah jumlah proses ffmpeg yang boleh berjalan bersamaan.
	Workers int
	// MaxUploadBytes membatasi ukuran satu request upload.
	MaxUploadBytes int64
	// MinFreeBytes adalah ruang disk yang harus tetap kosong di folder data.
	// Bila kurang, upload ditolak dan antrian dijeda. 0 mematikan pengecekan.
	MinFreeBytes   uint64
	ComposeTimeout time.Duration
	AI             AI
	// AllowedHosts adalah nama host tambahan (header Host) yang boleh
	// mengakses server, dari RANGKAI_ALLOWED_HOSTS ditambah host dari Addr
	// bila berupa nama. localhost dan alamat IP selalu diizinkan; lihat
	// api.Deps.AllowedHosts.
	AllowedHosts []string
}

// AI adalah koneksi ke API kompatibel OpenAI, misalnya 9router lokal.
// API key hanya dipakai server dan tidak pernah dikirim ke browser.
type AI struct {
	BaseURL           string
	APIKey            string
	APIKeys           []string
	LLMModel          string
	VisionModel       string
	VisionMode        string
	FallbackModel     string
	LLMThinking       bool
	RequestTimeout    time.Duration
	STTConcurrency    int
	VisionConcurrency int
	LLMConcurrency    int
	STTModel          string
	STTBaseURL        string
	STTAPIKey         string
}

// Enabled melaporkan apakah fitur AI dinyalakan.
func (a AI) Enabled() bool { return a.BaseURL != "" || a.STTBaseURL != "" }

// LogValue menampilkan konfigurasi AI di log tanpa membocorkan API key.
func (a AI) LogValue() slog.Value {
	key := "tidak ada"
	if a.APIKey != "" || len(a.APIKeys) > 0 {
		key = "ada"
	}
	attrs := []slog.Attr{
		slog.String("base_url", logURL(a.BaseURL)),
		slog.String("llm", a.LLMModel),
		slog.String("stt", a.STTModel),
	}
	if a.STTBaseURL != "" {
		attrs = append(attrs, slog.String("stt_base_url", logURL(a.STTBaseURL)))
	}
	if a.VisionModel != "" {
		attrs = append(attrs, slog.String("vision", a.VisionModel))
	}
	if a.VisionMode != "" {
		attrs = append(attrs, slog.String("vision_mode", a.VisionMode))
	}
	if a.FallbackModel != "" {
		attrs = append(attrs, slog.String("fallback", a.FallbackModel))
	}
	attrs = append(attrs, slog.Bool("llm_thinking", a.LLMThinking))
	if a.RequestTimeout > 0 {
		attrs = append(attrs, slog.Int("timeout_detik", int(a.RequestTimeout/time.Second)))
	}
	if len(a.APIKeys) > 0 {
		attrs = append(attrs, slog.Int("jumlah_api_key", len(a.APIKeys)))
	}
	if a.STTConcurrency > 0 {
		attrs = append(attrs, slog.Int("stt_paralel", a.STTConcurrency))
	}
	if a.VisionConcurrency > 0 {
		attrs = append(attrs, slog.Int("vision_paralel", a.VisionConcurrency))
	}
	if a.LLMConcurrency > 0 {
		attrs = append(attrs, slog.Int("llm_paralel", a.LLMConcurrency))
	}
	attrs = append(attrs, slog.String("api_key", key))
	return slog.GroupValue(attrs...)
}

func logURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := parseHTTPURL(raw)
	if err != nil {
		return "tidak sah"
	}
	return u.Scheme + "://" + u.Host
}

func parseHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("bukan URL http(s) lengkap")
	}
	return u, nil
}

// Load membaca konfigurasi dan memastikan folder data ada. File .env di
// folder kerja dibaca lebih dulu; environment asli selalu menang.
func Load() (Config, error) {
	if err := loadDotEnv(".env"); err != nil {
		return Config{}, err
	}
	ai, err := loadAI()
	if err != nil {
		return Config{}, err
	}
	workers, err := getInt("RANGKAI_WORKERS", 2)
	if err != nil {
		return Config{}, err
	}
	if workers > 32 {
		return Config{}, fmt.Errorf("RANGKAI_WORKERS terlalu besar (maksimal 32)")
	}
	maxUploadMB, err := getInt("RANGKAI_MAX_UPLOAD_MB", 4096)
	if err != nil {
		return Config{}, err
	}
	if maxUploadMB > 1<<20 {
		return Config{}, fmt.Errorf("RANGKAI_MAX_UPLOAD_MB terlalu besar (maksimal %d)", 1<<20)
	}
	minFreeMB, err := getNonNegativeInt("RANGKAI_MIN_FREE_MB", 1024)
	if err != nil {
		return Config{}, err
	}
	if minFreeMB > 1<<20 {
		return Config{}, fmt.Errorf("RANGKAI_MIN_FREE_MB terlalu besar (maksimal %d)", 1<<20)
	}
	composeMin, err := getInt("RANGKAI_COMPOSE_TIMEOUT_MIN", 8)
	if err != nil {
		return Config{}, err
	}
	if composeMin > 120 {
		return Config{}, fmt.Errorf("RANGKAI_COMPOSE_TIMEOUT_MIN terlalu besar (maksimal 120)")
	}

	cfg := Config{
		Addr:           getenv("RANGKAI_ADDR", "127.0.0.1:8080"),
		DataDir:        getenv("RANGKAI_DATA_DIR", "data"),
		FFmpegPath:     getenv("RANGKAI_FFMPEG", "ffmpeg"),
		FFprobePath:    getenv("RANGKAI_FFPROBE", "ffprobe"),
		Workers:        workers,
		MaxUploadBytes: int64(maxUploadMB) << 20,
		MinFreeBytes:   uint64(minFreeMB) << 20,
		ComposeTimeout: time.Duration(composeMin) * time.Minute,
		AI:             ai,
	}
	cfg.AllowedHosts = allowedHosts(os.Getenv("RANGKAI_ALLOWED_HOSTS"), cfg.Addr)

	dir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return Config{}, fmt.Errorf("menentukan folder data: %w", err)
	}
	cfg.DataDir = dir

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return Config{}, fmt.Errorf("membuat folder data: %w", err)
	}
	return cfg, nil
}

// allowedHosts mengurai RANGKAI_ALLOWED_HOSTS (dipisah koma atau spasi,
// port boleh ikut ditulis dan diabaikan) menjadi daftar host huruf kecil,
// lalu menambahkan host dari alamat listen bila berupa nama host (misalnya
// RANGKAI_ADDR=rangkai.lan:8080). "*" dan awalan "." diteruskan apa adanya.
func allowedHosts(env, addr string) []string {
	var out []string
	add := func(h string) {
		h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
		if h != "" && h != "." {
			out = append(out, h)
		}
	}
	for _, f := range strings.FieldsFunc(env, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if strings.Contains(f, "://") {
			if u, err := url.Parse(f); err == nil && u.Host != "" {
				f = u.Host
			}
		}
		if h, _, err := net.SplitHostPort(f); err == nil {
			f = h
		}
		add(strings.Trim(f, "[]"))
	}
	if h, _, err := net.SplitHostPort(addr); err == nil && h != "" && net.ParseIP(h) == nil {
		add(h)
	}
	return out
}

// loadAI membaca konfigurasi AI. Tanpa RANGKAI_AI_BASE_URL fitur AI mati
// dan variabel AI lainnya diabaikan.
func loadAI() (AI, error) {
	ai := AI{
		BaseURL:       strings.TrimRight(strings.TrimSpace(os.Getenv("RANGKAI_AI_BASE_URL")), "/"),
		APIKey:        strings.TrimSpace(os.Getenv("RANGKAI_AI_API_KEY")),
		LLMModel:      strings.TrimSpace(os.Getenv("RANGKAI_LLM_MODEL")),
		VisionModel:   strings.TrimSpace(os.Getenv("RANGKAI_VISION_MODEL")),
		VisionMode:    strings.ToLower(strings.TrimSpace(os.Getenv("RANGKAI_VISION_MODE"))),
		FallbackModel: strings.TrimSpace(os.Getenv("RANGKAI_FALLBACK_MODEL")),
		LLMThinking:   parseBoolEnv(os.Getenv("RANGKAI_LLM_THINKING")),
		STTModel:      strings.TrimSpace(os.Getenv("RANGKAI_STT_MODEL")),
		STTBaseURL:    strings.TrimRight(strings.TrimSpace(os.Getenv("RANGKAI_STT_BASE_URL")), "/"),
		STTAPIKey:     strings.TrimSpace(os.Getenv("RANGKAI_STT_API_KEY")),
	}
	if !ai.Enabled() {
		return AI{}, nil
	}
	keys, err := loadAIKeys()
	if err != nil {
		return AI{}, err
	}
	ai.APIKeys = keys
	if len(keys) > 0 {
		ai.APIKey = keys[0]
	}
	numKeys := max(1, len(ai.APIKeys))
	if ai.STTConcurrency, err = getBoundedInt("RANGKAI_AI_STT_CONCURRENCY", 1, 24, min(12, max(3, 2*numKeys))); err != nil {
		return AI{}, err
	}
	if ai.VisionConcurrency, err = getBoundedInt("RANGKAI_AI_VISION_CONCURRENCY", 1, 24, min(12, max(3, 2*numKeys))); err != nil {
		return AI{}, err
	}
	if ai.LLMConcurrency, err = getBoundedInt("RANGKAI_AI_LLM_CONCURRENCY", 1, 24, min(16, max(4, 3*numKeys))); err != nil {
		return AI{}, err
	}
	if ai.VisionMode != "" && ai.VisionMode != "sheet" && ai.VisionMode != "video" {
		return AI{}, fmt.Errorf("RANGKAI_VISION_MODE tidak valid; pilih sheet atau video")
	}
	if rawTimeout := strings.TrimSpace(os.Getenv("RANGKAI_AI_TIMEOUT_SEC")); rawTimeout != "" {
		sec, err := strconv.Atoi(rawTimeout)
		if err != nil || sec < 30 || sec > 3600 {
			return AI{}, fmt.Errorf("RANGKAI_AI_TIMEOUT_SEC harus bilangan bulat 30–3600")
		}
		ai.RequestTimeout = time.Duration(sec) * time.Second
	}
	if ai.BaseURL != "" {
		if _, err := parseHTTPURL(ai.BaseURL); err != nil {
			return AI{}, fmt.Errorf("RANGKAI_AI_BASE_URL %w; contoh yang benar: http://127.0.0.1:20128/v1", err)
		}
	}
	if ai.STTBaseURL != "" {
		if _, err := parseHTTPURL(ai.STTBaseURL); err != nil {
			return AI{}, fmt.Errorf("RANGKAI_STT_BASE_URL tidak valid; contoh yang benar: https://api.groq.com/openai/v1")
		}
	}
	if ai.BaseURL == "" {
		if ai.STTModel == "" {
			return AI{}, fmt.Errorf("RANGKAI_STT_BASE_URL di-set tetapi RANGKAI_STT_MODEL kosong")
		}
		return ai, nil
	}
	if ai.LLMModel == "" && ai.STTModel == "" {
		return AI{}, fmt.Errorf("RANGKAI_AI_BASE_URL di-set tetapi RANGKAI_LLM_MODEL dan RANGKAI_STT_MODEL kosong; isi minimal salah satu")
	}
	return ai, nil
}

func readIndexedKey(i int) string {
	for _, envName := range []string{
		fmt.Sprintf("RANGKAI_AI_API_KEY_%d", i),
		fmt.Sprintf("RANGKAI_AI_API_%d", i),
	} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
	}
	if i == 1 {
		return strings.TrimSpace(os.Getenv("RANGKAI_AI_API_KEY"))
	}
	return ""
}

func appendUniqueKey(keys []string, seen map[string]bool, raw string) []string {
	k := strings.TrimSpace(raw)
	if k == "" || seen[k] {
		return keys
	}
	seen[k] = true
	return append(keys, k)
}

func loadAIKeys() ([]string, error) {
	seen := make(map[string]bool)
	var keys []string
	rawCount := strings.TrimSpace(os.Getenv("RANGKAI_AI_API_COUNT"))
	if rawCount != "" {
		count, err := strconv.Atoi(rawCount)
		if err != nil || count < 1 || count > 64 {
			return nil, fmt.Errorf("RANGKAI_AI_API_COUNT harus bilangan bulat 1–64")
		}
		for i := 1; i <= count; i++ {
			k := readIndexedKey(i)
			if k == "" && count > 1 {
				return nil, fmt.Errorf("RANGKAI_AI_API_COUNT=%d tetapi RANGKAI_AI_API_KEY_%d kosong", count, i)
			}
			keys = appendUniqueKey(keys, seen, k)
		}
		return keys, nil
	}
	keys = appendUniqueKey(keys, seen, os.Getenv("RANGKAI_AI_API_KEY"))
	for i := 1; i <= 64; i++ {
		keys = appendUniqueKey(keys, seen, readIndexedKey(i))
	}
	return keys, nil
}

func getBoundedInt(key string, minVal, maxVal, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, fmt.Errorf("%s harus bilangan bulat %d–%d", key, minVal, maxVal)
	}
	return v, nil
}

func parseBoolEnv(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "1", "yes", "ya":
		return true
	}
	return false
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getInt(key string, fallback int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s harus bilangan bulat positif, dapat %q", key, v)
	}
	return n, nil
}

// getNonNegativeInt seperti getInt tetapi menerima 0 (biasanya berarti "mati").
func getNonNegativeInt(key string, fallback int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s harus bilangan bulat 0 atau lebih, dapat %q", key, v)
	}
	return n, nil
}
