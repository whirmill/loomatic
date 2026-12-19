package heavy

import "golang.org/x/sys/unix"

// renice is os.nice(increment): getpriority returns the nice value itself here.
func renice(increment int) {
	current, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if err == nil {
		unix.Setpriority(unix.PRIO_PROCESS, 0, current+increment)
	}
}
