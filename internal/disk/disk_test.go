package disk

import "testing"

func TestFree(t *testing.T) {
	n, err := Free(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("sisa ruang 0 byte, mustahil untuk folder sementara")
	}
}
