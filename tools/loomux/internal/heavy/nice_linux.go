package heavy

import "golang.org/x/sys/unix"

// renice is os.nice(increment): the raw getpriority system call returns 20 - nice.
func renice(increment int) {
	raw, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if err == nil {
		unix.Setpriority(unix.PRIO_PROCESS, 0, 20-raw+increment)
	}
}
