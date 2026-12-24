package lane

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ownProcess is whether pid was started with this run's mark (processEnviron); never without a mark.
func ownProcess(pid int) bool {
	return runMark() != "" && slices.Contains(processEnviron(pid), runMark())
}

// processEnviron is the environment pid was started with (its /proc environ); nil when it cannot be read: another
// user's process, a zombie, one gone.
func processEnviron(pid int) []string {
	return procStrings(pid, "environ")
}

// processArgs are the executable pid runs (its /proc exe, resolved) and the arguments it was started with (its /proc
// cmdline); "" and nil when they cannot be read.
func processArgs(pid int) (string, []string) {
	executable, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return "", nil
	}
	return executable, procStrings(pid, "cmdline")
}

// procStrings are the NUL-terminated strings of pid's /proc file name; nil when it cannot be read or is empty.
func procStrings(pid int, name string) []string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/" + name)
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

// startedWith is whether pid's exec of argv is done: until it set the new stack up Linux shows no environment, or
// this process's (and its arguments), so it waits for its own environment too (startedEntry, which started adds).
func startedWith(pid int, argv []string) bool {
	_, shown := processArgs(pid)
	return slices.Equal(shown, argv) && slices.Contains(processEnviron(pid), startedEntry)
}

func TestProcessEnvironIsTheEnvironmentAProcessStartedWith(t *testing.T) {
	osTest(t, "it starts a real child process (started)")
	argv := ownArgv(t)
	command := started(t, argv, []string{laneFakeEnv + "=sleeper", "PROBE_ONE=1", "PROBE_TWO=two words"})
	environ := processEnviron(command.Process.Pid)
	for _, entry := range []string{"PROBE_ONE=1", "PROBE_TWO=two words"} { // never the environment itself in a failure
		if !slices.Contains(environ, entry) {
			t.Errorf("%q not in the environment read (%d entries)", entry, len(environ))
		}
	}
	for _, argument := range argv[1:] { // its arguments, an empty one included, are not
		if slices.Contains(environ, argument) {
			t.Errorf("argument %q in the environment read", argument)
		}
	}
}

// On Linux this binary is not this run's without the mark: another run of the same binary is not this one.
func TestOwnProcessNeedsThisRunsMarkOnLinux(t *testing.T) {
	osTest(t, "it starts a real child process (started)")
	unmarked := started(t, ownArgv(t), []string{laneFakeEnv + "=sleeper"})
	if ownProcess(unmarked.Process.Pid) {
		t.Error("this binary started without this run's mark is this run's")
	}
}
