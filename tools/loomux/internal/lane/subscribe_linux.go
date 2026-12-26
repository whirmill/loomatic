package lane

import "golang.org/x/sys/unix"

// awaitReaderClosed blocks until the other end of fd is closed: true then, false when fd cannot tell. With no event
// asked for, poll(2) returns only on an error or a hangup.
func awaitReaderClosed(fd int) bool {
	fds := []unix.PollFd{{Fd: int32(fd)}}
	for {
		count, err := unix.Poll(fds, -1)
		if err == unix.EINTR || (err == nil && count == 0) {
			continue
		}
		return err == nil && fds[0].Revents&(unix.POLLERR|unix.POLLHUP) != 0
	}
}

// nativeExit watches process pid's end with a pidfd, which polls readable then (a zombie has ended): what waits for it;
// nil when the kernel gives none (before 5.3, or a sandbox that refuses the call).
func nativeExit(pid int) func() bool {
	fd, err := unix.PidfdOpen(pid, 0)
	if err == unix.ESRCH {
		return func() bool { return true }
	}
	if err != nil {
		return nil
	}
	return func() bool {
		defer unix.Close(fd)
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		for {
			count, err := unix.Poll(fds, -1)
			if err == unix.EINTR || (err == nil && count == 0) {
				continue
			}
			return err == nil && fds[0].Revents&unix.POLLIN != 0
		}
	}
}
