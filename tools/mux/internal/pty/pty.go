// Package pty opens pseudo-terminals and reads and sets their window size (the Python's os.openpty and the
// TIOCGWINSZ/TIOCSWINSZ ioctls), over golang.org/x/sys.
package pty

import (
	"os"

	"golang.org/x/sys/unix"
)

// Open is os.openpty(): (the controlling side, the terminal side).
func Open() (*os.File, *os.File, error) {
	master, name, err := openMaster()
	if err != nil {
		return nil, nil, err
	}
	slave, err := os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

// Size is the terminal size of fd, nil when it is no terminal or knows no size.
func Size(fd int) *unix.Winsize {
	size, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || size.Row == 0 || size.Col == 0 {
		return nil
	}
	return size
}

// SetSize sets the terminal size of fd (silent on a failure).
func SetSize(fd int, size *unix.Winsize) { unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, size) }

// Default is 24 rows of 80 columns.
func Default() *unix.Winsize { return &unix.Winsize{Row: 24, Col: 80} }
