//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly || linux)

package shared

import "time"

// Neither kqueue nor inotify here: the watch is a stat poll.
type nativeState struct{}

func (w *FileWatcher) openNative() {}

func (w *FileWatcher) nextNative(time.Time) WatchResult { return WatchBroken }

func (w *FileWatcher) release() {}
