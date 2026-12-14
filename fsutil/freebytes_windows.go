//go:build windows

package fsutil

import (
	"fmt"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// FreeBytes — сколько байт свободно на томе, где лежит dir; идём вверх,
// пока не найдём существующий каталог (папка может быть ещё не создана).
func FreeBytes(dir string) (uint64, error) {
	for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
		if ptr, err := windows.UTF16PtrFromString(p); err == nil {
			var free uint64
			if windows.GetDiskFreeSpaceEx(ptr, &free, nil, nil) == nil {
				return free, nil
			}
		}
		if filepath.Dir(p) == p {
			return 0, fmt.Errorf("no existing parent of %s", dir)
		}
	}
}
