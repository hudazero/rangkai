package agent

import (
	"context"
	"encoding/json"
	"fmt"
)

// RunToolForTest menjalankan satu alat baca di luar giliran (dipakai tes
// paket agent_test, misalnya parity_test.go).
func RunToolForTest(ctx context.Context, r *Runner, projectID int64, name, args string) (string, bool, error) {
	tl := registry[name]
	if tl == nil || tl.read == nil {
		return "", false, fmt.Errorf("alat baca %s tidak ada", name)
	}
	snap, err := r.loadSnapshot(ctx, projectID)
	if err != nil {
		return "", false, err
	}
	res, err := tl.read(ctx, &toolCtx{r: r, snap: snap, pid: projectID}, json.RawMessage(args))
	if err != nil {
		return "", false, err
	}
	return res.Text, res.OK, nil
}

// FmtFitForTest memformat kecocokan seperti daftar_kombinasi.
func FmtFitForTest(v float64) string { return fmtFit(v) }
