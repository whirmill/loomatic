package shared

import (
	"errors"
	"fmt"
	"os/exec"
)

// StartError is how Python's subprocess.Popen says a program could not start: a program not found on PATH is
// FileNotFoundError ("[Errno 2] No such file or directory: 'name'"), any other failure its OSError text.
func StartError(err error, program string) string {
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return fmt.Sprintf("[Errno 2] No such file or directory: %s", Quote1(program))
	}
	return OSErrorText(err)
}

// DefaultPath is os.defpath: the search path of an environment without PATH (a variable for the tests).
var DefaultPath = "/bin:/usr/bin"
