package lane

import (
	"os"
	"path/filepath"
	"strconv"
)

// holdsOpen is whether process pid has path open: one of its descriptors in /proc/<pid>/fd is that file. Unreadable
// /proc (or path) is an error, never a silent "not held"; a descriptor closed while it is read is skipped.
func holdsOpen(pid int, path string) (bool, error) {
	want, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	directory := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if info, err := os.Stat(filepath.Join(directory, entry.Name())); err == nil && os.SameFile(info, want) {
			return true, nil
		}
	}
	return false, nil
}
