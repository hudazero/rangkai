// Package config membaca konfigurasi aplikasi dari environment variable,
// ditambah file .env di folder kerja bila ada. Semua nilai punya default
// supaya aplikasi bisa langsung jalan di localhost.
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	MinFreeBytes uint64
	// AI adalah koneksi ke penyedia AI. Kosong berarti fitur AI mati.
	AI AI
}

// AI adalah koneksi ke API kompatibel OpenAI, misalnya 9router lokal.
// API key hanya dipakai server dan tidak pernah dikirim ke browser.
type AI struct {
	// BaseURL berakhiran /v1, misalnya http://127.0.0.1:20128/v1.
	BaseURL string
	APIKey  string
	// LLMModel dipakai untuk menilai kecocokan sambungan antar klip. Penilaian
	// hanya aktif bila STTModel juga diisi, karena yang dinilai adalah
	// transkrip ucapan.
	LLMModel string
	// STTModel dipakai untuk transkrip suara lewat /audio/transcriptions.
	STTModel string
}

// Enabled melaporkan apakah fitur AI dinyalakan.
func (a AI) Enabled() bool { return a.BaseURL != "" }

// LogValue menampilkan konfigurasi AI di log tanpa membocorkan API key.
func (a AI) LogValue() slog.Value {
	key := "tidak ada"
	if a.APIKey != "" {
		key = "ada"
	}
	return slog.GroupValue(
		slog.String("base_url", a.BaseURL),
		slog.String("llm", a.LLMModel),
		slog.String("stt", a.STTModel),
		slog.String("api_key", key),
	)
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
	maxUploadMB, err := getInt("RANGKAI_MAX_UPLOAD_MB", 4096)
	if err != nil {
		return Config{}, err
	}
	minFreeMB, err := getNonNegativeInt("RANGKAI_MIN_FREE_MB", 1024)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		Addr:           getenv("RANGKAI_ADDR", "127.0.0.1:8080"),
		DataDir:        getenv("RANGKAI_DATA_DIR", "data"),
		FFmpegPath:     getenv("RANGKAI_FFMPEG", "ffmpeg"),
		FFprobePath:    getenv("RANGKAI_FFPROBE", "ffprobe"),
		Workers:        workers,
		MaxUploadBytes: int64(maxUploadMB) << 20,
		MinFreeBytes:   uint64(minFreeMB) << 20,
		AI:             ai,
	}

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

// loadAI membaca konfigurasi AI. Tanpa RANGKAI_AI_BASE_URL fitur AI mati
// dan variabel AI lainnya diabaikan.
func loadAI() (AI, error) {
	ai := AI{
		BaseURL:  strings.TrimRight(strings.TrimSpace(os.Getenv("RANGKAI_AI_BASE_URL")), "/"),
		APIKey:   strings.TrimSpace(os.Getenv("RANGKAI_AI_API_KEY")),
		LLMModel: strings.TrimSpace(os.Getenv("RANGKAI_LLM_MODEL")),
		STTModel: strings.TrimSpace(os.Getenv("RANGKAI_STT_MODEL")),
	}
	if ai.BaseURL == "" {
		return AI{}, nil
	}
	u, err := url.Parse(ai.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return AI{}, fmt.Errorf("RANGKAI_AI_BASE_URL harus URL http(s) lengkap, misalnya http://127.0.0.1:20128/v1, dapat %q", ai.BaseURL)
	}
	if ai.LLMModel == "" && ai.STTModel == "" {
		return AI{}, fmt.Errorf("RANGKAI_AI_BASE_URL di-set tetapi RANGKAI_LLM_MODEL dan RANGKAI_STT_MODEL kosong; isi minimal salah satu")
	}
	return ai, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getInt(key string, fallback int) (int, error) {
	v := os.Getenv(key)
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
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s harus bilangan bulat 0 atau lebih, dapat %q", key, v)
	}
	return n, nil
}
