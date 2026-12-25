package lane

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// holdsOpen is whether process pid has path open, as lsof sees it (/usr/sbin/lsof, every macOS has it): macOS lists no
// other process's descriptors without libproc, which needs cgo. lsof exits 1 with no output when pid does not hold
// it; any other failure (lsof missing, another exit, a message on stderr) is an error, never a silent "not held".
func holdsOpen(pid int, path string) (bool, error) {
	out, err := exec.Command("/usr/sbin/lsof", "-p", strconv.Itoa(pid), "-a", "-t", "--", path).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(strings.TrimSpace(string(out))) == 0 &&
		len(strings.TrimSpace(string(exit.Stderr))) == 0 { // a missing path also exits 1, saying so on stderr
		return false, nil
	}
	if err != nil {
		stderr := ""
		if exit != nil {
			stderr = strings.TrimSpace(string(exit.Stderr))
		}
		return false, fmt.Errorf("lsof -p %d -a -t -- %s: %v %s", pid, path, err, stderr)
	}
	for _, line := range strings.Fields(string(out)) {
		if line == strconv.Itoa(pid) {
			return true, nil
		}
	}
	return false, fmt.Errorf("lsof -p %d -a -t -- %s: unexpected output %q", pid, path, out)
}
