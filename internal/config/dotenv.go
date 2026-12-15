package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
)

// LoadDotEnv adalah loadDotEnv untuk pemakai di luar paket ini (eval).
// Environment asli tetap menang dan file yang tidak ada bukan error.
func LoadDotEnv(path string) error { return loadDotEnv(path) }

// loadDotEnv membaca file berformat .env (KEY=VALUE per baris) dan mengisi
// environment variable yang belum di-set. Environment asli selalu menang,
// jadi nilai dari shell atau Dokploy tidak tertimpa. File yang tidak ada
// bukan error: di Docker semua nilai biasanya datang dari environment.
//
// Pesan error hanya menyebut nomor baris dan nama variabel, tidak pernah
// nilainya, karena file ini berisi API key.
func loadDotEnv(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("membaca %s: %w", path, err)
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))

	sc := bufio.NewScanner(bytes.NewReader(raw))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")

		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !validEnvKey(key) {
			return fmt.Errorf("%s baris %d: format harus NAMA=nilai, dengan NAMA berisi huruf, angka, atau _", path, n)
		}
		value, err := envValue(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("%s baris %d (%s): %w", path, n, key, err)
		}
		if _, set := os.LookupEnv(key); set {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("%s baris %d (%s): %w", path, n, key, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("membaca %s: %w", path, err)
	}
	return nil
}

// envValue membuang tanda kutip pembungkus. Nilai tanpa kutip boleh diberi
// komentar di belakangnya bila didahului spasi: NAMA=nilai # catatan.
func envValue(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	if q := v[0]; q == '"' || q == '\'' {
		end := strings.IndexByte(v[1:], q)
		if end < 0 {
			return "", errors.New("tanda kutip pembuka tidak ditutup")
		}
		rest := strings.TrimSpace(v[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", errors.New("ada teks setelah tanda kutip penutup")
		}
		return v[1 : end+1], nil
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v, nil
}

func validEnvKey(k string) bool {
	if k == "" || (k[0] >= '0' && k[0] <= '9') {
		return false
	}
	for _, r := range k {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
