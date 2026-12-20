//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package shared

import (
	"errors"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	directoryFlags = unix.NOTE_WRITE | unix.NOTE_RENAME | unix.NOTE_ATTRIB | unix.NOTE_EXTEND | unix.NOTE_LINK |
		unix.NOTE_DELETE | unix.NOTE_REVOKE
	fileFlags = unix.NOTE_WRITE | unix.NOTE_EXTEND | unix.NOTE_ATTRIB | unix.NOTE_RENAME | unix.NOTE_LINK |
		unix.NOTE_DELETE | unix.NOTE_REVOKE
	goneFlags = unix.NOTE_DELETE | unix.NOTE_REVOKE
)

type watchedFile struct {
	fd       int
	dev, ino int64
}

type nativeState struct {
	kq          int
	directories map[int]string
	files       map[string]watchedFile
}

func (k *nativeState) register(fd int, flags uint32) error {
	var event unix.Kevent_t
	unix.SetKevent(&event, fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
	event.Fflags = flags
	_, err := unix.Kevent(k.kq, []unix.Kevent_t{event}, nil, &unix.Timespec{})
	return err
}

func openWatchFD(path string, directory bool) (int, error) {
	flags := unix.O_EVTONLY | unix.O_CLOEXEC | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	return unix.Open(path, flags, 0)
}

func (w *FileWatcher) openNative() {
	kq, err := unix.Kqueue()
	if err != nil {
		return
	}
	state := &nativeState{kq: kq, directories: map[int]string{}, files: map[string]watchedFile{}}
	w.native = state
	seen := map[string]bool{}
	for _, path := range w.Paths {
		directory := filepath.Dir(path)
		if seen[directory] {
			continue
		}
		seen[directory] = true
		fd, err := openWatchFD(directory, true)
		if err != nil {
			w.release()
			return
		}
		state.directories[fd] = directory
		if err := state.register(fd, directoryFlags); err != nil {
			w.release()
			return
		}
	}
	w.rearm()
	w.mode = "kqueue"
}

func linked(fd int) bool {
	var info unix.Stat_t
	return unix.Fstat(fd, &info) == nil && info.Nlink > 0
}

// rearm watches each target's current file: a new one gets its own registration, a gone one's is dropped.
func (w *FileWatcher) rearm() {
	state := w.native
	for _, path := range w.Paths {
		key := StatOf(path)
		current, ok := state.files[path]
		if ok && key.OK && current.dev == key.Dev && current.ino == key.Ino && linked(current.fd) {
			continue
		}
		if ok {
			delete(state.files, path)
			unix.Close(current.fd)
		}
		if !key.OK {
			continue
		}
		fd, err := openWatchFD(path, false)
		if err != nil {
			continue
		}
		var info unix.Stat_t
		if unix.Fstat(fd, &info) != nil || state.register(fd, fileFlags) != nil {
			unix.Close(fd)
			continue
		}
		state.files[path] = watchedFile{fd, int64(info.Dev), int64(info.Ino)}
	}
}

func (w *FileWatcher) nextNative(deadline time.Time) WatchResult {
	events := make([]unix.Kevent_t, WatchBatch)
	for {
		if w.native == nil {
			return WatchBroken
		}
		left := max(0, time.Until(deadline))
		timeout := unix.NsecToTimespec(left.Nanoseconds())
		count, err := unix.Kevent(w.native.kq, nil, events, &timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			w.release()
			return WatchBroken
		}
		if count == 0 {
			return WatchTimeout
		}
		touched := false
		for _, event := range events[:count] {
			if _, ok := w.native.directories[int(event.Ident)]; ok {
				if event.Fflags&goneFlags != 0 {
					w.release()
					return WatchBroken
				}
			} else {
				touched = true
			}
		}
		w.rearm()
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
	if state == nil {
		return
	}
	unix.Close(state.kq)
	for fd := range state.directories {
		unix.Close(fd)
	}
	for _, file := range state.files {
		unix.Close(file.fd)
	}
}
