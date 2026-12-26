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
