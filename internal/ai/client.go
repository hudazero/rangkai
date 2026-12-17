// Package ai berisi client untuk layanan AI yang kompatibel dengan OpenAI
// (misalnya 9router): transkrip suara lewat /audio/transcriptions dan
// penilaian sambungan klip lewat /chat/completions. API key hanya dipakai di
// header Authorization dan tidak pernah ditulis ke log maupun pesan error.
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"rangkai/internal/config"
)

type apiKeySlot struct {
	key           string
	inflight      atomic.Int64
	cooldownUntil atomic.Int64
}

const (
	// defaultTimeout membatasi satu permintaan HTTP, termasuk unggah audio.
	defaultTimeout = 3 * time.Minute
	// maxTries adalah jumlah percobaan untuk error sementara (429, 5xx, jaringan).
	maxTries = 3
	// maxRetryAfter membatasi jeda yang diminta server lewat Retry-After.
	maxRetryAfter = 30 * time.Second
	// maxErrBody membatasi isi respons error yang dibaca dan ditampilkan.
	maxErrBody = 4 << 10
)

// Client memanggil endpoint gaya OpenAI di BaseURL.
type Client struct {
	baseURL       string
	apiKey        string
	keyPool       []apiKeySlot
	keyCursor     atomic.Uint64
	sttBaseURL    string
	sttAPIKey     string
	sttSharesPool bool
	secrets       []string
	sttBasePath   string
	sttModel      string
	llmModel      string
	visionModel   string
	visionMode    string
	fallbackModel string
	llmThinking   bool
	ffmpegPath  string
	basePath    string
	log         *slog.Logger
	http            *http.Client
	// backoff menentukan jeda sebelum percobaan ke-n (n mulai dari 1).
	// Bisa diganti di tes supaya tidak menunggu.
	backoff func(n int) time.Duration
	// plainChat bernilai true setelah server menolak temperature/response_format;
	// sejak itu permintaan chat dikirim tanpa kedua parameter tersebut.
	plainChat           atomic.Bool
	plainVisionChat     atomic.Bool
	plainVideoChat      atomic.Bool
	plainFallbackChat   atomic.Bool
	plainFallbackVision atomic.Bool
	videoUnsupported    atomic.Bool
}

// New membuat client dari konfigurasi. hc boleh nil; client bawaan memakai
// batas waktu defaultTimeout. Mengembalikan nil bila AI tidak dikonfigurasi.
func New(cfg config.AI, hc *http.Client) *Client {
	if !cfg.Enabled() {
		return nil
	}
	if hc == nil {
		timeout := defaultTimeout
		if cfg.RequestTimeout > 0 {
			timeout = cfg.RequestTimeout
		}
		hc = &http.Client{Timeout: timeout}
	}
	visionModel := strings.TrimSpace(cfg.VisionModel)
	if visionModel == "" {
		visionModel = cfg.LLMModel
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	sttBase := strings.TrimRight(cfg.STTBaseURL, "/")
	if sttBase == "" {
		sttBase = base
	}
	sttKey := strings.TrimSpace(cfg.STTAPIKey)
	var keys []string
	seenKey := make(map[string]bool)
	for _, raw := range cfg.APIKeys {
		if k := strings.TrimSpace(raw); k != "" && !seenKey[k] {
			seenKey[k] = true
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		if k := strings.TrimSpace(cfg.APIKey); k != "" {
			seenKey[k] = true
			keys = []string{k}
		}
	}
	pool := make([]apiKeySlot, len(keys))
	for i, k := range keys {
		pool[i].key = k
	}
	primaryKey := ""
	if len(keys) > 0 {
		primaryKey = keys[0]
	}
	sttSharesPool := sttKey == "" && sttBase == base && len(pool) > 0
	if sttKey == "" && sttBase == base {
		sttKey = primaryKey
	}
	var secrets []string
	secrets = append(secrets, keys...)
	if sttKey != "" && !seenKey[sttKey] {
		secrets = append(secrets, sttKey)
	}
	return &Client{
		baseURL:       base,
		apiKey:        primaryKey,
		keyPool:       pool,
		sttBaseURL:    sttBase,
		sttAPIKey:     sttKey,
		sttSharesPool: sttSharesPool,
		secrets:       secrets,
		sttBasePath:   basePath(sttBase),
		sttModel:      cfg.STTModel,
		llmModel:    cfg.LLMModel,
		visionModel:   visionModel,
		visionMode:    resolveVisionMode(cfg.VisionMode, visionModel),
		fallbackModel: resolveFallbackModel(cfg.FallbackModel, base, cfg.LLMModel),
		llmThinking:   cfg.LLMThinking,
		ffmpegPath:  "ffmpeg",
		basePath:    basePath(cfg.BaseURL),
		http:        hc,
		backoff:     defaultBackoff,
	}
}

func resolveVisionMode(mode, visionModel string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "video" || m == "sheet" {
		return m
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(visionModel)), "super-vl") {
		return "video"
	}
	return ""
}

func resolveFallbackModel(configured, baseURL, llmModel string) string {
	v := strings.TrimSpace(configured)
	switch strings.ToLower(v) {
	case "none", "off", "false":
		return ""
	}
	if v != "" {
		return v
	}
	if strings.Contains(strings.ToLower(baseURL), "nvidia.com") && !strings.EqualFold(strings.TrimSpace(llmModel), "qwen/qwen4-35b-a3b") {
		return "qwen/qwen4-35b-a3b"
	}
	return ""
}

func (c *Client) SetFFmpegPath(path string) {
	if c == nil {
		return
	}
	if p := strings.TrimSpace(path); p != "" {
		c.ffmpegPath = p
	}
}

func (c *Client) SetLogger(l *slog.Logger) {
	if c == nil {
		return
	}
	c.log = l
}

func basePath(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSuffix(strings.TrimRight(u.EscapedPath(), "/"), "/v1"), "/")
}

// STTEnabled melaporkan apakah transkrip suara bisa dipakai.
func (c *Client) STTEnabled() bool { return c != nil && c.sttBaseURL != "" && c.sttModel != "" }

// LLMEnabled melaporkan apakah model teks bisa dipakai.
func (c *Client) LLMEnabled() bool { return c != nil && c.baseURL != "" && c.llmModel != "" }

func (c *Client) NativeVideoEnabled() bool {
	return c != nil && c.visionMode == "video" && !c.videoUnsupported.Load()
}

// APIError adalah respons gagal dari server AI.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("layanan AI menjawab HTTP %d", e.Status)
	}
	return fmt.Sprintf("layanan AI menjawab HTTP %d: %s", e.Status, e.Message)
}

// Temporary melaporkan apakah error ini layak dicoba lagi nanti.
func (e *APIError) Temporary() bool {
	if wrappedBadRequest(e) {
		return false
	}
	return e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout || e.Status >= 500
}

func wrappedBadRequest(apiErr *APIError) bool {
	if apiErr == nil || apiErr.Status < 500 {
		return false
	}
	m := strings.ToLower(apiErr.Message)
	return strings.Contains(m, "[400]") || strings.Contains(m, "[422]") || strings.Contains(m, "invalid_request_error")
}

// IsTemporary melaporkan apakah err kemungkinan hilang bila dicoba lagi:
// batas kuota, server sedang bermasalah, atau gangguan jaringan (termasuk
// koneksi yang putus saat jawaban sedang dibaca).
func IsTemporary(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Temporary()
	}
	var readErr *readError
	if errors.As(err, &readErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// IsTimeout melaporkan apakah err berarti layanan AI terlalu lama menjawab:
// batas waktu context atau http.Client habis, bukan jaringan yang putus.
func IsTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// IsConfigError melaporkan apakah err disebabkan konfigurasi AI yang salah
// (API key ditolak, alamat atau model tidak dikenal), bukan isi permintaan.
// Mencoba pasangan lain tidak akan menolong; perbaikannya ada di .env.
func IsConfigError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if wrappedBadRequest(apiErr) {
		return mentionsUnknownModel(apiErr.Message)
	}
	switch apiErr.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	case http.StatusBadRequest:
		return mentionsUnknownModel(apiErr.Message)
	}
	return false
}

// mentionsUnknownModel mengenali pesan 400 dari router yang menolak nama
// model (misalnya LiteLLM atau OpenRouter), bukan isi permintaannya.
func mentionsUnknownModel(msg string) bool {
	m := strings.ToLower(msg)
	if !strings.Contains(m, "model") {
		return false
	}
	for _, s := range []string{"not found", "does not exist", "invalid model", "not a valid model", "unknown model", "no such model", "model_not_found"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// do mengirim permintaan dengan percobaan ulang untuk error sementara.
// Batas waktu yang habis tidak diulang: server yang lambat kemungkinan besar
// lambat lagi, dan percobaan berikutnya hanya menghabiskan sisa waktu
// pemanggil. newBody dipanggil ulang di setiap percobaan karena body hanya
// bisa dibaca sekali. Respons sukses dikembalikan utuh; pemanggil yang
// menutup body.
func (c *Client) do(ctx context.Context, method, path, contentType string, newBody func() io.Reader) (*http.Response, error) {
	resp, _, err := c.doWithSlot(ctx, method, path, contentType, newBody)
	return resp, err
}

func (c *Client) doWithSlot(ctx context.Context, method, path, contentType string, newBody func() io.Reader) (*http.Response, int, error) {
	return c.doPoolTarget(ctx, c.baseURL, len(c.keyPool) > 0, c.apiKey, method, path, contentType, newBody)
}

func (c *Client) doSTT(ctx context.Context, method, path, contentType string, newBody func() io.Reader) (*http.Response, error) {
	resp, _, err := c.doSTTWithSlot(ctx, method, path, contentType, newBody)
	return resp, err
}

func (c *Client) doSTTWithSlot(ctx context.Context, method, path, contentType string, newBody func() io.Reader) (*http.Response, int, error) {
	return c.doPoolTarget(ctx, c.sttBaseURL, c.sttSharesPool, c.sttAPIKey, method, path, contentType, newBody)
}

func (c *Client) pickKeySlot(tried []bool) (int, string, bool) {
	n := len(c.keyPool)
	if n == 0 {
		return -1, c.apiKey, false
	}
	now := time.Now().UnixNano()
	start := int((c.keyCursor.Add(1) - 1) % uint64(n))

	pickBest := func(allowTried, allowCooling bool) int {
		best := -1
		var bestInflight int64
		var bestCooldown int64
		for off := range n {
			i := (start + off) % n
			if !allowTried && i < len(tried) && tried[i] {
				continue
			}
			cd := c.keyPool[i].cooldownUntil.Load()
			if !allowCooling && now < cd {
				continue
			}
			inf := c.keyPool[i].inflight.Load()
			if best < 0 || (allowCooling && cd < bestCooldown) || ((!allowCooling || cd == bestCooldown) && inf < bestInflight) {
				best = i
				bestInflight = inf
				bestCooldown = cd
			}
		}
		return best
	}

	if idx := pickBest(false, false); idx >= 0 {
		c.keyPool[idx].inflight.Add(1)
		return idx, c.keyPool[idx].key, false
	}
	if idx := pickBest(true, false); idx >= 0 {
		c.keyPool[idx].inflight.Add(1)
		return idx, c.keyPool[idx].key, false
	}
	idx := pickBest(true, true)
	if idx < 0 {
		idx = 0
	}
	c.keyPool[idx].inflight.Add(1)
	return idx, c.keyPool[idx].key, now < c.keyPool[idx].cooldownUntil.Load()
}

func (c *Client) hasFreshKey(tried []bool) bool {
	now := time.Now().UnixNano()
	for i := range c.keyPool {
		if (i >= len(tried) || !tried[i]) && now >= c.keyPool[i].cooldownUntil.Load() {
			return true
		}
	}
	return false
}

func hasUntriedSlot(tried []bool) bool {
	for _, v := range tried {
		if !v {
			return true
		}
	}
	return false
}

func (c *Client) doPoolTarget(ctx context.Context, baseURL string, usePool bool, fixedKey, method, path, contentType string, newBody func() io.Reader) (*http.Response, int, error) {
	tries := maxTries
	if usePool && len(c.keyPool) > tries {
		tries = min(8, len(c.keyPool)+1)
	}
	var tried []bool
	if usePool {
		tried = make([]bool, len(c.keyPool))
	}

	var lastErr error
	lastSlot := -1
	for try := 1; try <= tries; try++ {
		slotIdx := -1
		key := fixedKey
		if usePool {
			slotIdx, key, _ = c.pickKeySlot(tried)
		}
		lastSlot = slotIdx
		resp, err := c.sendTarget(ctx, baseURL, key, method, path, contentType, newBody())
		if slotIdx >= 0 {
			c.keyPool[slotIdx].inflight.Add(-1)
		}
		if err == nil {
			return resp, slotIdx, nil
		}
		if ctx.Err() != nil {
			return nil, slotIdx, ctx.Err()
		}
		lastErr = err
		if slotIdx >= 0 {
			tried[slotIdx] = true
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				switch apiErr.Status {
				case http.StatusTooManyRequests:
					cd := c.backoff(try)
					var ra *retryAfterError
					if errors.As(err, &ra) && ra.after > 0 {
						cd = ra.after
					}
					c.keyPool[slotIdx].cooldownUntil.Store(time.Now().Add(cd).UnixNano())
				case http.StatusUnauthorized, http.StatusForbidden:
					if len(c.keyPool) > 1 {
						c.keyPool[slotIdx].cooldownUntil.Store(time.Now().Add(5 * time.Minute).UnixNano())
					}
				}
			}
		}

		failoverKey := false
		if usePool && len(c.keyPool) > 1 && hasUntriedSlot(tried) {
			var apiErr *APIError
			if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden) {
				failoverKey = true
			}
		}
		if IsTimeout(err) || (!failoverKey && !IsTemporary(err)) {
			break
		}
		if try == tries {
			break
		}

		if usePool && len(c.keyPool) > 1 && c.hasFreshKey(tried) {
			continue
		}
		wait := c.backoff(try)
		var ra *retryAfterError
		if errors.As(lastErr, &ra) && ra.after > 0 {
			wait = ra.after
		}
		select {
		case <-ctx.Done():
			return nil, lastSlot, ctx.Err()
		case <-time.After(wait):
		}
	}
	var ra *retryAfterError
	if errors.As(lastErr, &ra) {
		return nil, lastSlot, ra.APIError
	}
	return nil, lastSlot, lastErr
}

// retryAfterError membawa jeda Retry-After dari server bersama APIError-nya.
type retryAfterError struct {
	*APIError
	after time.Duration
}

func (e *retryAfterError) Unwrap() error { return e.APIError }

func (c *Client) sendTarget(ctx context.Context, baseURL, apiKey, method, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("menyiapkan permintaan AI: %w", c.netError(err))
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("menghubungi layanan AI: %w", c.netError(err))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}

	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
	apiErr := &APIError{Status: resp.StatusCode, Message: c.errorText(raw)}
	if after := retryAfter(resp.Header.Get("Retry-After")); after > 0 {
		return nil, &retryAfterError{APIError: apiErr, after: after}
	}
	return nil, apiErr
}

// errorText menyusun pesan yang aman ditampilkan dari body error server.
// API key disamarkan lebih dulu, baru teksnya dipotong, supaya key yang
// kebetulan berada di batas potong tidak tersisa sebagai potongan awalnya.
func (c *Client) errorText(raw []byte) string {
	return shorten(Redact(c.redactBody(errorMessage(raw)), c.basePath, c.sttBasePath))
}

// errorMessage mengambil pesan dari body error gaya OpenAI
// ({"error":{"message":...}} atau {"error":"..."}), atau teks mentahnya bila
// bukan JSON. Hasilnya belum disamarkan dan belum dipotong.
func errorMessage(raw []byte) string {
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && len(body.Error) > 0 {
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body.Error, &nested) == nil && nested.Message != "" {
			return nested.Message
		}
		var plain string
		if json.Unmarshal(body.Error, &plain) == nil && plain != "" {
			return plain
		}
	}
	return string(raw)
}

func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const max = 300
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// redact memastikan API key tidak ikut tampil walau server memantulkannya.
func (c *Client) allSecrets() []string {
	if len(c.secrets) > 0 {
		return c.secrets
	}
	var out []string
	if c.apiKey != "" {
		out = append(out, c.apiKey)
	}
	if c.sttAPIKey != "" && c.sttAPIKey != c.apiKey {
		out = append(out, c.sttAPIKey)
	}
	return out
}

func (c *Client) redact(s string) string {
	return Redact(s, c.allSecrets()...)
}

func Redact(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		s = strings.ReplaceAll(s, secret, "***")
	}
	return s
}

const minKeyTail = 4

func (c *Client) redactBody(s string) string {
	secs := c.allSecrets()
	if len(secs) == 0 {
		return s
	}
	s = strings.TrimRightFunc(c.redact(s), unicode.IsSpace)
	for _, key := range secs {
		if key == "" {
			continue
		}
		for n := len(key) - 1; n >= minKeyTail; n-- {
			if strings.HasSuffix(s, key[:n]) {
				return s[:len(s)-n] + "***"
			}
		}
	}
	return s
}

func (c *Client) redactErr(err error) error {
	secs := c.allSecrets()
	if len(secs) == 0 {
		return err
	}
	msg := err.Error()
	for _, sec := range secs {
		if sec != "" && strings.Contains(msg, sec) {
			return redactedError{msg: c.redact(msg), err: err}
		}
	}
	return err
}

// netError menyiapkan error jaringan dari http.Client untuk dikembalikan:
// API key disamarkan, dan batas waktu yang habis selalu cocok dengan
// errors.Is(err, context.DeadlineExceeded), apa pun bentuk error aslinya.
func (c *Client) netError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = &url.Error{Op: ue.Op, URL: urlOrigin(ue.URL), Err: ue.Err}
	}
	err = c.redactErr(err)
	if IsTimeout(err) && !errors.Is(err, context.DeadlineExceeded) {
		err = deadlineError{err: err}
	}
	return err
}

func urlOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// redactedError menyembunyikan API key di teks error tetapi tetap bisa
// diperiksa dengan errors.As (misalnya untuk net.Error).
type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

// deadlineError menandai error jaringan yang berarti batas waktu habis
// (misalnya i/o timeout) supaya cocok dengan context.DeadlineExceeded.
type deadlineError struct {
	err error
}

func (e deadlineError) Error() string        { return e.err.Error() }
func (e deadlineError) Unwrap() error        { return e.err }
func (e deadlineError) Is(target error) bool { return target == context.DeadlineExceeded }

// readError menandai koneksi yang putus saat jawaban sukses sedang dibaca
// (termasuk io.ErrUnexpectedEOF). Ini gangguan jaringan sementara, bukan
// jawaban yang rusak; IsTemporary mengenalinya.
type readError struct {
	err error
}

func (e *readError) Error() string { return "membaca jawaban AI: " + e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

// retryAfter membaca header Retry-After dalam detik, dibatasi maxRetryAfter.
func retryAfter(v string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || secs <= 0 {
		return 0
	}
	d := time.Duration(secs) * time.Second
	return min(d, maxRetryAfter)
}

// defaultBackoff: sekitar 1 dtk, 2 dtk, 4 dtk, dengan sedikit acak supaya
// beberapa klien tidak mencoba ulang bersamaan.
func defaultBackoff(n int) time.Duration {
	base := time.Second << (n - 1)
	return base + time.Duration(rand.Int64N(int64(base/4)+1))
}
