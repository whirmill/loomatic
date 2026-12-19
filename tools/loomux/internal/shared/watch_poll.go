//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly)

package shared

import "time"

// No kqueue here (Linux): the watch is a stat poll, as loomux-job's wait has always run there.
type kqueueState struct{}

func (w *FileWatcher) openKqueue() {}

func (w *FileWatcher) nextKqueue(time.Time) WatchResult { return WatchBroken }

func (w *FileWatcher) release() {}
