package lane

import (
	"os/exec"
	"strconv"
	"strings"
)

// holdsOpen is whether process pid has path open, as lsof sees it (/usr/sbin/lsof, every macOS has it): macOS lists no
// other process's descriptors without libproc, which needs cgo. False when lsof cannot tell.
func holdsOpen(pid int, path string) bool {
	out, _ := exec.Command("/usr/sbin/lsof", "-t", "--", path).Output() // exits 1 when no process has it open
	for _, line := range strings.Fields(string(out)) {
		if line == strconv.Itoa(pid) {
			return true
		}
	}
	return false
}
