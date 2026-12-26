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
	// inotifyDirectoryFlags: what a target's parent directory reports about its entries (created, renamed in or out,
	// removed) and about itself (removed, renamed: the watch is broken); never a write to one of its files, so a
	// sibling (a job's log beside its record) written in a loop wakes nothing.
	inotifyDirectoryFlags = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_MOVED_FROM | unix.IN_DELETE |
		unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR
	// inotifyFileFlags: what an existing target's own file reports (written, closed after a write, touched); added to
	// whatever the inode's watch already reports (a target that is also a watched directory keeps its entries).
	inotifyFileFlags = unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_ATTRIB
	// inotifyEntryFlags: what changes a target that is a directory, as kqueue's NOTE_WRITE and the stat poll's mtime see
	// it: an entry created, renamed in or out, or removed (never a write to one of its files). Asked of every target's
	// own watch: a regular file never reports them.
	inotifyEntryFlags = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_MOVED_FROM | unix.IN_DELETE
	// inotifyGone: a watched directory itself is gone (removed, renamed away, unmounted) or its watch was dropped.
	inotifyGone = unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_UNMOUNT | unix.IN_IGNORED
	// inotifyBuffer holds at least WatchBatch events with the longest name each.
	inotifyBuffer = WatchBatch * (unix.SizeofInotifyEvent + unix.NAME_MAX + 1)
)

// nativeState is the inotify instance; per directory watch descriptor (one per parent directory), the targets in it by
// name; per target, the watch descriptor of its current file (none while it is missing). A directory event naming a
// target (created, renamed over, renamed away, removed) watches its current file again; a file watch's IN_IGNORED (the
// file replaced or removed) drops only that file's watch.
type nativeState struct {
	fd      int
	names   map[int]map[string][]string
	files   map[string]int
	broken  bool
	buffer  []byte
	pollFDs []unix.PollFd
}

func (w *FileWatcher) openNative() {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return
	}
	state := &nativeState{fd: fd, names: map[int]map[string][]string{}, files: map[string]int{},
		buffer: make([]byte, inotifyBuffer), pollFDs: []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}}
	w.native = state
	for _, path := range w.Paths {
		wd, err := unix.InotifyAddWatch(fd, filepath.Dir(path), inotifyDirectoryFlags)
		if err != nil {
			w.release() // a missing parent directory: the stat poll
			return
		}
		if state.names[wd] == nil {
			state.names[wd] = map[string][]string{}
		}
		name := filepath.Base(path)
		state.names[wd][name] = append(state.names[wd][name], path)
	}
	for _, path := range w.Paths {
		if state.rearm(path); state.broken {
			w.release() // a file watch refused (the watch limit): the stat poll
			return
		}
	}
	w.mode = "inotify"
}

// rearm watches the current file of the target at path: its own watch descriptor, the former one dropped when it was
// another file's; none when it is missing. Any other refusal breaks the watch (a write it would miss: the caller polls).
func (state *nativeState) rearm(path string) {
	wd, err := unix.InotifyAddWatch(state.fd, path, inotifyFileFlags|inotifyEntryFlags|unix.IN_MASK_ADD)
	if err != nil {
		wd = -1
		if !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTDIR) {
			state.broken = true
		}
	}
	former, ok := state.files[path]
	if ok && former == wd {
		return
	}
	delete(state.files, path)
	if ok {
		state.forget(former)
	}
	if wd >= 0 {
		state.files[path] = wd
	}
}

// target is whether wd is a target's current file watch (a target directory's, when its event names an entry).
func (state *nativeState) target(wd int) bool {
	for _, file := range state.files {
		if file == wd {
			return true
		}
	}
	return false
}

// forget removes the file watch wd once no target's current file is that file nor a watched directory.
func (state *nativeState) forget(wd int) {
	if state.names[wd] != nil {
		return
	}
	for _, other := range state.files {
		if other == wd {
			return
		}
	}
	unix.InotifyRmWatch(state.fd, uint32(wd)) // its IN_IGNORED names a watch no longer known
}

// pollMillis is what is left until deadline, rounded up to the millisecond, as unix.Poll's timeout.
func pollMillis(deadline time.Time) int {
	left := max(0, time.Until(deadline))
	if left >= time.Duration(math.MaxInt32)*time.Millisecond {
		return math.MaxInt32
	}
	return int((left + time.Millisecond - 1) / time.Millisecond)
}

// drain reads the queued events, a batch at least and then until none is left or deadline passed (unrelated events
// arriving faster than read never hold Next past it): touched when one names a target or its file (or the queue
// overflowed and lost some), gone when a watched directory is.
func (state *nativeState) drain(deadline time.Time) (touched, gone bool, err error) {
	for first := true; first || time.Now().Before(deadline); first = false {
		count, err := unix.Read(state.fd, state.buffer)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.EAGAIN) {
			break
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
	return touched, gone, nil
}

// events reads one batch of inotify events (struct inotify_event, then its name padded with NULs): a directory's
// event for an entry carries its name, a watch's event about its own inode none.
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
		case mask&unix.IN_Q_OVERFLOW != 0: // events lost: what changed is unknown, every target's file again
			touched = true
			for _, names := range state.names {
				for _, paths := range names {
					for _, path := range paths {
						state.rearm(path)
					}
				}
			}
		case name != "":
			for _, path := range state.names[wd][name] {
				touched = true
				state.rearm(path)
			}
			if mask&inotifyEntryFlags != 0 && state.target(wd) { // an entry of a target directory: it changed
				touched = true
			}
		default:
			if state.names[wd] != nil && mask&inotifyGone != 0 {
				gone = true
			}
			for path, file := range state.files {
				if file != wd {
					continue
				}
				if mask&unix.IN_IGNORED != 0 { // the file is gone (its directory's event names it) or unwatched
					delete(state.files, path)
				} else if mask&inotifyFileFlags != 0 {
					touched = true
				}
			}
		}
	}
	return touched, gone || state.broken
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
		touched, gone, err := state.drain(deadline)
		if err != nil || gone {
			w.release()
			return WatchBroken
		}
		if touched { // the events name what changed: no stat of the targets (the snapshot serves only the stat poll)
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
