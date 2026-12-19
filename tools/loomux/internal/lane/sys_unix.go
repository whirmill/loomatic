package lane

import "golang.org/x/sys/unix"

// openat opens name relative to the directory descriptor dir.
func openat(dir int, name string, flags int, mode uint32) (int, error) {
	return unix.Openat(dir, name, flags|unix.O_CLOEXEC, mode)
}
