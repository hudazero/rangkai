//go:build unix

package disk

import "golang.org/x/sys/unix"

func free(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	// Bavail: blok yang boleh dipakai pengguna biasa (tanpa jatah root).
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
