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
