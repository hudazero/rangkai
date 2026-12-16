package media

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// maxErrText membatasi panjang pesan error dari stderr ffmpeg.
const maxErrText = 1500

// run menjalankan program dan mengembalikan stdout. Bila gagal, error berisi
// potongan akhir stderr supaya penyebabnya terlihat. Bila ctx dibatalkan,
// prosesnya dihentikan dan ctx.Err() dikembalikan.
func run(ctx context.Context, program string, args ...string) ([]byte, error) {
	stdout, _, err := runOutput(ctx, program, args...)
	return stdout, err
}

// runStderr sama dengan run tetapi mengembalikan stderr, untuk filter ffmpeg
// yang menulis hasil pengukurannya ke log (misalnya loudnorm).
func runStderr(ctx context.Context, program string, args ...string) ([]byte, error) {
	_, stderr, err := runOutput(ctx, program, args...)
	return stderr, err
}

func runOutput(ctx context.Context, program string, args ...string) (stdout, stderr []byte, err error) {
	return runOutputIn(ctx, "", program, args...)
}

// runIn sama dengan run tetapi dijalankan di folder dir. Dipakai untuk
// filter ffmpeg yang menerima nama file di dalam filter graph (misalnya ass),
// supaya path Windows dengan "C:" tidak perlu di-escape.
func runIn(ctx context.Context, dir, program string, args ...string) ([]byte, error) {
	stdout, _, err := runOutputIn(ctx, dir, program, args...)
	return stdout, err
}

func runOutputIn(ctx context.Context, dir, program string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		msg := strings.TrimSpace(errOut.String())
		if len(msg) > maxErrText {
			msg = "…" + msg[len(msg)-maxErrText:]
		}
		name := strings.TrimSuffix(filepath.Base(program), filepath.Ext(program))
		if msg == "" {
			return nil, nil, fmt.Errorf("%s gagal: %w", name, err)
		}
		return nil, nil, fmt.Errorf("%s gagal: %w: %s", name, err, msg)
	}
	return out.Bytes(), errOut.Bytes(), nil
}
