//go:build linux

package tui

import (
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const getTermios = unix.TCGETS

// openPTY opens a pseudo-terminal: its controller and its terminal's path.
func openPTY() (*os.File, string, error) {
	controller, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, "", err
	}
	fd := int(controller.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		controller.Close()
		return nil, "", err
	}
	number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		controller.Close()
		return nil, "", err
	}
	return controller, "/dev/pts/" + strconv.Itoa(number), nil
}
