package lane

import (
	"os"
	"syscall"
)

// inodeOf is a file's inode and mtime (ns).
func inodeOf(info os.FileInfo) (int64, int64) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, info.ModTime().UnixNano()
	}
	return int64(stat.Ino), syscall.TimespecToNsec(stat.Mtimespec)
}
