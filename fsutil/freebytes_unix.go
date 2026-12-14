//go:build unix

package fsutil

import "syscall"

// FreeBytes — сколько байт свободно на томе, где лежит dir.
func FreeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
