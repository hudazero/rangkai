package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Sisa render dan normalisasi yang terpotong serta cache pratinjau versi
// lama dibersihkan; file final tidak disentuh.
func TestRemoveTempsOutputsAndClips(t *testing.T) {
	l := Layout{Root: t.TempDir()}
	out := filepath.Join(l.ProjectDir(1), "outputs")
	clips := filepath.Join(l.ProjectDir(1), "clips")
	uploads := filepath.Join(l.ProjectDir(1), "uploads")
	gone := []string{
		filepath.Join(out, "7.mp4.tmp"),
		filepath.Join(out, "concat-123.txt"),
		filepath.Join(clips, "3.mp4.tmp"),
		filepath.Join(clips, "3.card.jpg.tmp"),
		filepath.Join(clips, "3.mp4.k3xq9a2bcd.tmp"),
		filepath.Join(l.ProjectDir(2), "previews", "abc.mp4"),
	}
	kept := []string{
		filepath.Join(out, "7.mp4"),
		filepath.Join(clips, "3.mp4"),
		filepath.Join(clips, "3.card.jpg"),
		filepath.Join(uploads, "3.tmp"), // folder upload tidak disapu
	}
	for _, p := range append(append([]string{}, gone...), kept...) {
		touch(t, p)
	}
	n, err := l.RemoveTemps()
	if err != nil || n != len(gone) {
		t.Fatalf("RemoveTemps = %d, %v; ingin %d, nil", n, err, len(gone))
	}
	for _, p := range gone {
		if exists(p) {
			t.Errorf("%s masih ada", p)
		}
	}
	for _, p := range kept {
		if !exists(p) {
			t.Errorf("%s ikut terhapus", p)
		}
	}
}

func TestRemoveOrphanProjects(t *testing.T) {
	l := Layout{Root: t.TempDir()}
	for _, id := range []int64{1, 2, 3} {
		touch(t, filepath.Join(l.ProjectDir(id), "clips", "a.mp4"))
	}
	touch(t, filepath.Join(l.Root, "projects", "bukan-id", "x"))
	touch(t, filepath.Join(l.Root, "projects", "007", "x"))

	deleted := map[int64]bool{2: true, 7: true}
	n, err := l.RemoveOrphanProjects(func(id int64) (bool, error) { return deleted[id], nil })
	if err != nil || n != 1 {
		t.Fatalf("RemoveOrphanProjects = %d, %v; ingin 1, nil", n, err)
	}
	if exists(l.ProjectDir(2)) {
		t.Error("folder proyek 2 yang sudah dihapus masih ada")
	}
	for _, dir := range []string{l.ProjectDir(1), l.ProjectDir(3),
		filepath.Join(l.Root, "projects", "bukan-id"), filepath.Join(l.Root, "projects", "007")} {
		if !exists(dir) {
			t.Errorf("%s ikut terhapus", dir)
		}
	}

	// Error dari pemeriksaan tidak menghapus apa pun.
	boom := errors.New("db rusak")
	if n, err := l.RemoveOrphanProjects(func(int64) (bool, error) { return true, boom }); n != 0 || !errors.Is(err, boom) {
		t.Errorf("dengan error = %d, %v", n, err)
	}
	if !exists(l.ProjectDir(1)) {
		t.Error("folder proyek terhapus walau pemeriksaan gagal")
	}

	if n, err := (Layout{Root: filepath.Join(l.Root, "kosong")}).RemoveOrphanProjects(nil); n != 0 || err != nil {
		t.Errorf("folder data kosong: %d, %v", n, err)
	}
}
