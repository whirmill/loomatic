//go:build darwin

package tui

import (
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const getTermios = unix.TIOCGETA

// openPTY opens a pseudo-terminal: its controller and its terminal's path.
func openPTY() (*os.File, string, error) {
	controller, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, "", err
	}
	fd := int(controller.Fd())
	var name [128]byte
	for _, request := range []uint{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK} {
		if err := unix.IoctlSetInt(fd, request, 0); err != nil {
			controller.Close()
			return nil, "", err
		}
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
		controller.Close()
		return nil, "", errno
	}
	return controller, unix.ByteSliceToString(name[:]), nil
}
