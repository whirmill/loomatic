package lane

import (
	"os"
	"path/filepath"
	"strconv"
)

// holdsOpen is whether process pid has path open: one of its descriptors in /proc/<pid>/fd is that file. False when
// they cannot be read (another user's process, one gone).
func holdsOpen(pid int, path string) bool {
	want, err := os.Stat(path)
	if err != nil {
		return false
	}
	directory := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, _ := os.ReadDir(directory)
	for _, entry := range entries {
		if info, err := os.Stat(filepath.Join(directory, entry.Name())); err == nil && os.SameFile(info, want) {
			return true
		}
	}
	return false
}
