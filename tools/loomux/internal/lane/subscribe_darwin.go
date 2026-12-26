package lane

import "golang.org/x/sys/unix"

// awaitReaderClosed blocks until the other end of fd is closed: true then, false when fd cannot tell. macOS's poll(2)
// reports nothing it was not asked for, so kqueue does: the write filter ends with EV_EOF.
func awaitReaderClosed(fd int) bool {
	kq, err := unix.Kqueue()
	if err != nil {
		return false
	}
	defer unix.Close(kq)
	unix.CloseOnExec(kq)
	var change unix.Kevent_t
	unix.SetKevent(&change, fd, unix.EVFILT_WRITE, unix.EV_ADD|unix.EV_CLEAR)
	if _, err := unix.Kevent(kq, []unix.Kevent_t{change}, nil, &unix.Timespec{}); err != nil {
		return false
	}
	events := make([]unix.Kevent_t, 1)
	for {
		count, err := unix.Kevent(kq, nil, events, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false
		}
		if count > 0 && events[0].Flags&unix.EV_EOF != 0 {
			return true
		}
	}
}

// nativeExit watches process pid's end with kqueue's process filter: what waits for it; nil when kqueue refuses.
func nativeExit(pid int) func() bool {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil
	}
	unix.CloseOnExec(kq)
	var change unix.Kevent_t
	unix.SetKevent(&change, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	change.Fflags = unix.NOTE_EXIT
	if _, err := unix.Kevent(kq, []unix.Kevent_t{change}, nil, nil); err != nil {
		unix.Close(kq)
		if err == unix.ESRCH {
			return func() bool { return true }
		}
		return nil
	}
	return func() bool {
		defer unix.Close(kq)
		events := make([]unix.Kevent_t, 1)
		for {
			count, err := unix.Kevent(kq, nil, events, nil)
			if err == unix.EINTR || (err == nil && count == 0) {
				continue
			}
			return err == nil && events[0].Flags&unix.EV_ERROR == 0 && events[0].Fflags&unix.NOTE_EXIT != 0
		}
	}
}
