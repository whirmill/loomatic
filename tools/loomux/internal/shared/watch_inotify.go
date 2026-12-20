//go:build linux

package shared

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// inotifyFlags: what a target's parent directory reports about its entries (created, renamed in or out, written,
	// closed after a write, removed, touched), and about itself (removed, renamed, unmounted: the watch is broken).
	inotifyFlags = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_CLOSE_WRITE | unix.IN_MODIFY | unix.IN_DELETE |
		unix.IN_ATTRIB | unix.IN_MOVED_FROM | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR
	// inotifyGone: the directory itself is gone (removed, renamed away, unmounted) or its watch was dropped.
	inotifyGone = unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_UNMOUNT | unix.IN_IGNORED
	// inotifyBuffer holds at least WatchBatch events with the longest name each.
	inotifyBuffer = WatchBatch * (unix.SizeofInotifyEvent + unix.NAME_MAX + 1)
)

// nativeState is the inotify instance and, per watch descriptor (one per parent directory), the target names in it.
// A directory watch sees a replacing file as its own entry, so a rename-replace needs no registration again.
type nativeState struct {
	fd      int
	names   map[int]map[string]bool
	buffer  []byte
	pollFDs []unix.PollFd
}

func (w *FileWatcher) openNative() {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return
	}
	state := &nativeState{fd: fd, names: map[int]map[string]bool{}, buffer: make([]byte, inotifyBuffer),
		pollFDs: []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}}
	w.native = state
	for _, path := range w.Paths {
		wd, err := unix.InotifyAddWatch(fd, filepath.Dir(path), inotifyFlags)
		if err != nil {
			w.release() // a missing parent directory: the stat poll
			return
		}
		if state.names[wd] == nil {
			state.names[wd] = map[string]bool{}
		}
		state.names[wd][filepath.Base(path)] = true
	}
	w.mode = "inotify"
}

// pollMillis is what is left until deadline, rounded up to the millisecond, as unix.Poll's timeout.
func pollMillis(deadline time.Time) int {
	left := max(0, time.Until(deadline))
	return int(min((left+time.Millisecond-1)/time.Millisecond, math.MaxInt32))
}

// drain reads every queued event: touched when one names a target (or the queue overflowed and lost some), gone when
// a watched directory is.
func (state *nativeState) drain() (touched, gone bool, err error) {
	for {
		count, err := unix.Read(state.fd, state.buffer)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.EAGAIN) {
			return touched, gone, nil
		}
		if err != nil {
			return touched, gone, err
		}
		if count <= 0 {
			return touched, gone, unix.EIO
		}
		read, lost := state.events(state.buffer[:count])
		touched, gone = touched || read, gone || lost
	}
}

// events reads one batch of inotify events (struct inotify_event, then its name padded with NULs).
func (state *nativeState) events(batch []byte) (touched, gone bool) {
	for offset := 0; offset+unix.SizeofInotifyEvent <= len(batch); {
		event := batch[offset:]
		wd := int(int32(binary.NativeEndian.Uint32(event[0:4])))
		mask := binary.NativeEndian.Uint32(event[4:8])
		length := int(binary.NativeEndian.Uint32(event[12:16]))
		end := min(len(batch), offset+unix.SizeofInotifyEvent+length)
		name := string(bytes.TrimRight(batch[offset+unix.SizeofInotifyEvent:end], "\x00"))
		offset = end
		switch {
		case mask&unix.IN_Q_OVERFLOW != 0:
			touched = true
		case state.names[wd] == nil:
		case mask&inotifyGone != 0:
			gone = true
		case state.names[wd][name]:
			touched = true
		}
	}
	return touched, gone
}

func (w *FileWatcher) nextNative(deadline time.Time) WatchResult {
	for {
		state := w.native
		if state == nil {
			return WatchBroken
		}
		state.pollFDs[0].Revents = 0
		count, err := unix.Poll(state.pollFDs, pollMillis(deadline))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || state.pollFDs[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			w.release()
			return WatchBroken
		}
		if count == 0 {
			if !time.Now().Before(deadline) {
				return WatchTimeout
			}
			continue
		}
		touched, gone, err := state.drain()
		if err != nil || gone {
			w.release()
			return WatchBroken
		}
		if w.changed() || touched {
			return WatchChanged
		}
		if !time.Now().Before(deadline) {
			return WatchTimeout
		}
	}
}

func (w *FileWatcher) release() {
	state := w.native
	w.native = nil
	if state != nil {
		unix.Close(state.fd) // closing the instance drops every watch
	}
}
