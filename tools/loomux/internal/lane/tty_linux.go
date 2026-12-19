package lane

import (
	"syscall"
	"unsafe"
)

// tcsetpgrp makes pgrp the terminal's foreground process group.
func tcsetpgrp(fd, pgrp int) {
	value := int32(pgrp)
	syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TIOCSPGRP), uintptr(unsafe.Pointer(&value)))
}
