package lane

// The test cleanup that ends what a test started (#425 review): it never ends a process this test binary did not start,
// and a child holding a spawned run's output pipes from a group of its own does not hold its reap.

import (
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/whirmill/loomatic/tests/gokit"
)

func init() {
	// pipe-holder: a run whose child moves to a group of its own (as a foreground wait's ownGroup does) holding the
	// run's stdout and stderr; it writes PIPE_HOLDER_FLAG once regrouped.
	forwardFakes["pipe-holder"] = func([]string) int {
		self, _ := os.Executable()
		child := exec.Command(self)
		child.Env = gokit.With(os.Environ(), laneFakeEnv+"=regrouped-sleeper")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if child.Start() != nil {
			return 1
		}
		time.Sleep(30 * time.Second) // sleep fake: a sleeper that holds the pipe
		return 0
	}
	forwardFakes["sleeper"] = func([]string) int { // a process of this run's for its end
		time.Sleep(30 * time.Second) // sleep fake: a sleeper that holds the pipe
		return 0
	}
	forwardFakes["regrouped-sleeper"] = func([]string) int {
		if syscall.Setpgid(0, 0) != nil {
			return 1
		}
		os.WriteFile(os.Getenv("PIPE_HOLDER_FLAG"), []byte("regrouped"), 0o644)
		time.Sleep(30 * time.Second) // sleep fake: a sleeper in its own process group
		return 0
	}
}

func TestProcessesOfRefusesALeaderThisTestDidNotStart(t *testing.T) {
	osTest(t, "it starts a real child process (processesOf)")
	own, err := unix.Getsid(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, leader := range []int{-1, 0, 1, os.Getpid(), syscall.Getpgrp(), own} {
		for _, session := range []bool{true, false} {
			if members, err := processesOf(leader, session, true); err == nil {
				t.Errorf("processesOf(%d, session %v) = %v, no refusal", leader, session, members)
			}
			if err := endProcesses(leader, session, false, time.Second); err == nil {
				t.Errorf("endProcesses(%d, session %v) ended them", leader, session)
			}
		}
	}
}

// started runs argv in a session of its own with environ (and startedEntry), once its exec is done (startedWith),
// killed and reaped with the test.
func started(t *testing.T, argv, environ []string) *exec.Cmd {
	t.Helper()
	command := exec.Command(argv[0], argv[1:]...)
	command.Env = append([]string{startedEntry}, environ...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		command.Process.Kill()
		command.Wait()
	})
	if !waitUntil(5*time.Second, func() bool { return startedWith(command.Process.Pid, argv) }) {
		t.Fatalf("pid %d never showed its own start", command.Process.Pid)
	}
	return command
}

// startedEntry is the environment entry a started process shows once its exec is done (never this process's).
const startedEntry = "LANE_TEST_STARTED=1"

// sleepArgv is a process that never runs this binary (a program of its own on macOS, where /bin/sh is a shim that
// starts another shell).
var sleepArgv = []string{"/bin/sleep", "30"}

// ownArgv is this binary as the sleeper fake, its arguments (ignored) an empty one included; they also tell its start
// from this process's arguments.
func ownArgv(t *testing.T) []string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{self, "sleeper", "", "two words", ""}
}

func TestProcessArgsAreTheExecutableAndArgumentsAProcessStartedWith(t *testing.T) {
	osTest(t, "it starts a real child process (started)")
	for _, argv := range [][]string{ownArgv(t), sleepArgv} {
		command := started(t, argv, []string{laneFakeEnv + "=sleeper", "PATH=" + gokit.SystemPath()})
		executable, shown := processArgs(command.Process.Pid)
		want, err := os.Stat(argv[0])
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(executable); err != nil || !os.SameFile(info, want) {
			t.Errorf("the executable read %q is not %s (%v)", executable, argv[0], err)
		}
		if !slices.Equal(shown, argv) { // its arguments only: never an environment entry in a failure
			t.Errorf("%d arguments read, want %q", len(shown), argv)
		}
	}
}

func TestOwnProcessIsAProcessOfThisRun(t *testing.T) {
	osTest(t, "it starts a real child process (started)")
	ours := started(t, ownArgv(t), []string{laneFakeEnv + "=sleeper", runMark()})
	foreign := started(t, sleepArgv, []string{"PATH=" + gokit.SystemPath()})
	if !ownProcess(ours.Process.Pid) {
		t.Error("this binary started with this run's mark is not this run's")
	}
	if ownProcess(foreign.Process.Pid) {
		t.Error("a sleep started without this run's mark is this run's")
	}
}

func TestEndProcessesSparesASessionNotStartedWithThisRunsMark(t *testing.T) {
	osTest(t, "it signals a real process (endProcesses)")
	if home := os.Getenv(gokit.TestHome); home == "" || runMark() != gokit.TestHome+"="+home {
		t.Fatalf("the run mark %q, not this run's home (gokit.Main sets %s)", runMark(), gokit.TestHome)
	}
	foreign := started(t, sleepArgv, []string{"PATH=" + gokit.SystemPath()})
	ours := started(t, ownArgv(t), []string{laneFakeEnv + "=sleeper", runMark()})
	if err := endProcesses(foreign.Process.Pid, true, false, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := endProcesses(ours.Process.Pid, true, false, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan error, 1)
	go func() { reaped <- ours.Wait() }()
	select {
	case err := <-reaped:
		if status, ok := err.(*exec.ExitError); !ok || status.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Errorf("the marked session's leader ended with %v, not its kill", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the marked session's leader still runs")
	}
	if err := foreign.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("the unmarked session's leader was ended: %v", err)
	}
}

func TestASpawnedRunsEndKillsAChildHoldingItsPipesBeforeItsReap(t *testing.T) {
	osTest(t, "it starts a real child process (processesOf)")
	self, _ := os.Executable()
	flag := t.TempDir() + "/regrouped"
	run := spawnProgram(t, self, nil, gokit.Env(t, laneFakeEnv+"=pipe-holder", "PIPE_HOLDER_FLAG="+flag))
	if !waitUntil(15*time.Second, func() bool { return fileText(flag) == "regrouped" }) {
		t.Fatal("the child never regrouped")
	}
	members, err := processesOf(run.command.Process.Pid, true, true)
	regrouped := slices.ContainsFunc(members, func(pid int) bool {
		group, err := unix.Getpgid(pid)
		return err == nil && group != run.command.Process.Pid
	})
	if err != nil || !regrouped {
		t.Fatalf("the run's session, no member in a group of its own: %v, %v", members, err)
	}
	began := time.Now()
	if err := run.end(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("its end took %v: the reap waited for the pipes' holder", took)
	}
	for _, pid := range members {
		if pid != run.command.Process.Pid && !waitUntil(2*time.Second, func() bool { return !processAlive(pid) }) {
			t.Errorf("its child %d still runs", pid)
		}
	}
}
