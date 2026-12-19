package shared

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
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

// Command is exec.Command(argv...) with env as its environment, its program found as Python's subprocess finds it:
// through env's PATH (os.defpath when env has none) when env is given, else this process's.
func Command(argv []string, env []string) *exec.Cmd {
	command := exec.Command(argv[0], argv[1:]...)
	command.Env = env
	if env == nil || strings.Contains(argv[0], "/") {
		return command
	}
	path := DefaultPath
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			path = strings.TrimPrefix(entry, "PATH=")
		}
	}
	if found := LookPathIn(argv[0], path); found != "" {
		command.Path, command.Err = found, nil
	} else {
		command.Path, command.Err = argv[0], &exec.Error{Name: argv[0], Err: exec.ErrNotFound}
	}
	return command
}
