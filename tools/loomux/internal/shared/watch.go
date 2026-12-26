package shared

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// WatchPollS is the stat poll's period (no native watch, or a forced poll); WatchBatch the native events read per call.
const (
	WatchPollS = 0.25
	WatchBatch = 32
)

// StatKey is what a change to the file at path changes: (device, inode, mtime in ns, size, link count); ok false when
// there is none. The link count is a directory's entries that are directories: one made, renamed in or out or removed
// changes it where the directory's mtime may not (ext4's coarse timestamps: two changes within one clock tick) and its
// size does not (ext4 keeps a small directory at one block); a file rewritten in place keeps it.
type StatKey struct {
	Dev, Ino, Mtime, Size, Nlink int64
	OK                           bool
}

// StatOf is the StatKey of path.
func StatOf(path string) StatKey {
	var info syscall.Stat_t
	if err := syscall.Stat(path, &info); err != nil {
		return StatKey{}
	}
	return StatKey{int64(info.Dev), int64(info.Ino), mtimeNanos(&info), info.Size, int64(info.Nlink), true}
}

// FileWatcher wakes when one of its paths changes (created, written, appended to, replaced, touched, removed):
// kqueue on macOS and the BSDs (each target's parent directory, and each existing target's own file, registered again
// whenever its directory changes), inotify on Linux (each target's parent directory for its entries, matched by name,
// and each existing target's own file, watched again whenever a directory event names it), else a stat poll every
// WatchPollS. Next(timeout) is true on a change, false when timeout passed without one, and broken
// (ok false) when the watch broke: it then releases its descriptors and answers broken from then on.
type FileWatcher struct {
	Paths    []string
	mode     string
	closed   bool
	snapshot map[string]StatKey
	native   *nativeState
}

// NewFileWatcher watches paths (duplicates once); poll forces the stat poll.
func NewFileWatcher(paths []string, poll bool) *FileWatcher {
	watcher := &FileWatcher{mode: "poll", snapshot: map[string]StatKey{}}
	seen := map[string]bool{}
	for _, path := range paths {
		path = filepath.Clean(path)
		if !seen[path] {
			seen[path] = true
			watcher.Paths = append(watcher.Paths, path)
		}
	}
	if !poll {
		watcher.openNative()
	}
	for _, path := range watcher.Paths {
		watcher.snapshot[path] = StatOf(path)
	}
	return watcher
}

// Mode is "kqueue", "inotify" or "poll".
func (w *FileWatcher) Mode() string { return w.mode }

func (w *FileWatcher) changed() bool {
	changed := false
	for _, path := range w.Paths {
		key := StatOf(path)
		if key != w.snapshot[path] {
			w.snapshot[path] = key
			changed = true
		}
	}
	return changed
}

// Result of a FileWatcher wait.
type WatchResult int

const (
	WatchTimeout WatchResult = iota
	WatchChanged
	WatchBroken
)

// Next waits at most timeout seconds for a change.
func (w *FileWatcher) Next(timeout float64) WatchResult {
	if w.closed {
		return WatchBroken
	}
	deadline := time.Now().Add(seconds(max(0, timeout)))
	if w.mode == "poll" {
		for {
			if w.changed() {
				return WatchChanged
			}
			left := time.Until(deadline)
			if left <= 0 {
				return WatchTimeout
			}
			time.Sleep(min(left, seconds(WatchPollS)))
		}
	}
	return w.nextNative(deadline)
}

// Close releases the descriptors; a closed watcher answers broken.
func (w *FileWatcher) Close() {
	w.closed = true
	w.release()
}

func existsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
