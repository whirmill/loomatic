package lane

// File events wake a follow (#148 P1): a lane's result file, checkpoints and (for a watch) its records changing wake
// `wait` and `watch` at once, on Rex and Herdr alike (kqueue on macOS, inotify on Linux). A wake only accelerates:
// the checkpoint, file and watch ticks stay exactly as without it, as backstops, so a path it cannot watch, a change it
// does not judge or a gap while it reopens is seen no later than without it.

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// FileWakeSliceS bounds each wait of a file wake's watcher: a closed wake's goroutine ends (and closes its watcher)
// within it.
const FileWakeSliceS = 1.0

// FileWakePauseS is the pause after each wake: a lane writing its files continuously wakes its follower (which stats
// and may read them) at most about once per pause, the changes in between left to the next wake.
const FileWakePauseS = 0.1

// fileWatcher is what a file wake asks of shared.FileWatcher.
type fileWatcher interface {
	Mode() string
	Next(timeout float64) shared.WatchResult
	Close()
}

// laneFileWatcher opens the watcher of a follow's files (seam: a test forces the stat poll or a broken watcher).
var laneFileWatcher = func(paths []string) fileWatcher { return shared.NewFileWatcher(paths, false) }

// fileWake sets a follower's waker when one of its files changes: a native watcher (kqueue or inotify, not the stat
// poll) in a goroutine that owns it. A burst of changes leaves one wake (the waker and the changed flag each hold one,
// and the goroutine pauses FileWakePauseS after each), and the follower takes the flag before it judges, so a change
// while it judges wakes it again; it judges then only the lanes whose files' stats moved (a wake does not say which
// file changed; a change that leaves the stats as they were is left to the backstops). A new wake starts changed: a
// change before its watcher's snapshot (while a watch reopens it) is judged at the follower's next turn. A broken
// watcher wakes it once more and stops. nil (no wake: the ticks alone) without a native watcher.
type fileWake struct {
	paths   []string
	waker   *provider.Waker
	changed atomic.Bool
	broken  atomic.Bool
	wakes   atomic.Uint64 // the changes (and the break) it reported: a --mine watch looks at its lanes when it moved
	stop    chan struct{}
	once    sync.Once
}

// wakePaths are the files a follow's trackers are judged by: each result file and checkpoints log.
func wakePaths(trackers []*Tracker) []string {
	var paths []string
	for _, tracker := range trackers {
		paths = append(paths, tracker.FilePaths()...)
	}
	return paths
}

// watchable is paths without duplicates, keeping those whose directory exists (a file in a missing directory is
// left to the backstops: the watcher would fall back to the stat poll for every path).
func watchable(paths []string) []string {
	seen := map[string]bool{}
	var kept []string
	for _, path := range paths {
		if path == "" {
			continue
		}
		path = filepath.Clean(path)
		if !seen[path] && isDir(filepath.Dir(path)) {
			seen[path] = true
			kept = append(kept, path)
		}
	}
	return kept
}

// openFileWake watches paths for waker; nil when none can be watched or the watcher is the stat poll.
func openFileWake(paths []string, waker *provider.Waker) *fileWake {
	paths = watchable(paths)
	if len(paths) == 0 || waker == nil {
		return nil
	}
	watcher := laneFileWatcher(paths)
	if watcher.Mode() == "poll" {
		watcher.Close()
		return nil
	}
	wake := &fileWake{paths: paths, waker: waker, stop: make(chan struct{})}
	wake.changed.Store(true) // the follower's next turn sees what changed before the snapshot
	go wake.run(watcher)
	return wake
}

func (w *fileWake) run(watcher fileWatcher) {
	defer watcher.Close()
	for {
		select {
		case <-w.stop:
			return
		default:
		}
		switch watcher.Next(FileWakeSliceS) {
		case shared.WatchChanged:
			w.changed.Store(true)
			w.wakes.Add(1)
			w.waker.Set()
			pause := time.NewTimer(seconds(FileWakePauseS))
			select {
			case <-w.stop:
				pause.Stop()
				return
			case <-pause.C:
			}
		case shared.WatchBroken:
			w.broken.Store(true)
			w.changed.Store(true)
			w.wakes.Add(1)
			w.waker.Set()
			return
		}
	}
}

// native is whether the wake still watches (else a watch opens it again).
func (w *fileWake) native() bool { return w != nil && !w.broken.Load() }

// count is how many changes (and breaks) the wake reported so far, untouched by take (0 without a wake).
func (w *fileWake) count() uint64 {
	if w == nil {
		return 0
	}
	return w.wakes.Load()
}

// take clears and returns whether a file changed since the last take.
func (w *fileWake) take() bool { return w != nil && w.changed.Swap(false) }

// Close stops the wake: its goroutine closes the watcher within FileWakeSliceS.
func (w *fileWake) Close() {
	if w != nil {
		w.once.Do(func() { close(w.stop) })
	}
}

// files is the held file wake on paths (opened again when they changed or it broke).
func (h *Held) files(paths []string) *fileWake {
	if h.Waker == nil {
		return nil
	}
	paths = watchable(paths)
	if h.wake != nil && h.wake.native() && equalStrings(paths, h.wake.paths) {
		return h.wake
	}
	h.CloseFiles()
	h.wake = openFileWake(paths, h.Waker)
	return h.wake
}

// CloseFiles stops the held file wake.
func (h *Held) CloseFiles() {
	h.wake.Close()
	h.wake = nil
}

// followWake is a follow's file wake and the waker it sets: the held ones (kept across a watch's rounds), else its
// own on the trackers' files and extra (closed by done).
func followWake(trackers []*Tracker, held *Held, extra []string) (wake *fileWake, waker *provider.Waker, done func()) {
	paths := wakePaths(trackers)
	if held != nil {
		return held.files(append(paths, held.Paths...)), held.Waker, func() {}
	}
	waker = provider.NewWaker()
	wake = openFileWake(append(paths, extra...), waker)
	return wake, waker, wake.Close
}
