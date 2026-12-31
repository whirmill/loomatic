package lane

// The lane runner (mux_rex/lane_runner.py): what a Rex lane's window runs, as `<program> --as=lane-runner NAME
// --generation HEX [--cwd DIR] -- HARNESS [ARGS...]`. It waits for the lane's start record, runs the harness as the
// terminal's foreground job in its own process group, then execs the user's login shell in the block.

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// RunnerPollS is how often the runner looks for the start record.
const RunnerPollS = 0.1

// RunnerReadyS is how long the runner waits for the lane's start record.
const RunnerReadyS = 30.0

// RunnerClear clears the block's program status (OSC 7501).
const RunnerClear = "\x1b]7501;state=clear\x1b\\"

const runnerUsage = "usage: lane_runner.py NAME --generation HEX [--cwd DIR] -- HARNESS [ARGS...]"

// runnerStateDir is the lane state directory, as the runner names it by hand.
func runnerStateDir() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(userHome(), ".local/state")
	}
	return filepath.Join(base, "lane")
}

func runnerFile(name, file string) string {
	return filepath.Join(runnerStateDir(), name, ".meta", file)
}

// startReadyS is StartReadyS, or the test kit's override.
func startReadyS() float64 {
	return shared.ConstantFloat("mux_rex.lane_runner.START_READY_S", RunnerReadyS)
}

// ownRecord is whether the lane's start record names this generation and this block.
func ownRecord(name, generation, block string) bool {
	data := readJSON(runnerFile(name, "lane.json"))
	return data != nil && jsonvalue.Eq(data.Value("generation"), generation) &&
		(block == "" || jsonvalue.Eq(data.Value("pane_id"), block))
}

func runnerLog(name, message string) {
	path := runnerFile(name, "log")
	if os.MkdirAll(filepath.Dir(path), 0o777) != nil {
		return
	}
	handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return
	}
	defer handle.Close()
	fmt.Fprintf(handle, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), message)
}

// runHarness runs the harness as the terminal's foreground job; its exit status (-N for signal N).
func runHarness(argv []string) int {
	tty, err := syscall.Open("/dev/tty", syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		tty = -1
	}
	caught := make(chan os.Signal, 8) // SIGINT and SIGQUIT reach the harness only (a handler: the harness's default)
	signal.Notify(caught, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(caught)
	// SIGTTOU stays at its default for the harness: an ignored signal survives the exec (lane_runner.py resets it in
	// the child). ForkExec's TIOCSPGRP runs with signals blocked; only this runner's own tcsetpgrp, from the
	// background, ignores it below (a caught one would restart that call for ever on Linux).
	path, err := exec.LookPath(argv[0])
	pid := 0
	if err == nil {
		attr := &syscall.SysProcAttr{Setpgid: true}
		if tty >= 0 {
			attr = &syscall.SysProcAttr{Foreground: true, Ctty: tty}
		}
		pid, err = syscall.ForkExec(path, argv, &syscall.ProcAttr{Env: os.Environ(),
			Files: []uintptr{0, 1, 2}, Sys: attr})
	}
	if err != nil {
		fmt.Fprintf(stderr, "lane runner: cannot run %s: %s\n", argv[0], osErrorText(err))
		if tty >= 0 {
			syscall.Close(tty)
		}
		return 127
	}
	var status syscall.WaitStatus
	for {
		_, err := syscall.Wait4(pid, &status, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			status = 0
		}
		break
	}
	if tty >= 0 {
		signal.Ignore(syscall.SIGTTOU) // until the login shell's exec resets it (RunnerMain)
		tcsetpgrp(tty, syscall.Getpgrp())
		syscall.Close(tty)
	}
	switch {
	case status.Signaled():
		return -int(status.Signal())
	case status.Exited():
		return status.ExitStatus()
	}
	return 0
}

// missingMarker is why the runner starts nothing for lane name ("" for nothing): no lane marker in its environment.
func missingMarker(name string) string {
	if os.Getenv(shared.LaneVar) != "" {
		return ""
	}
	runnerLog(name, "nothing started: no lane marker (LOOMATIC_LANE) in the environment")
	return "no lane marker (LOOMATIC_LANE) in the runner's environment"
}

// RunnerMain is the lane runner's command line: NAME --generation HEX [--cwd DIR] -- HARNESS [ARGS...].
func RunnerMain(argv []string) int {
	split := -1
	for index, arg := range argv {
		if arg == "--" {
			split = index
			break
		}
	}
	if split < 0 || len(argv) < 5 || argv[1] != "--generation" {
		fmt.Fprintln(stderr, runnerUsage)
		return 2
	}
	os.Unsetenv(piListener) // another command's, where the multiplexer was started below a Pi
	for _, key := range piScrubbedKeys(os.Getenv(PiRouteVar)) {
		os.Unsetenv(key) // an OAuth route's API key never reaches its Pi (#644)
	}
	name, generation := argv[0], argv[2]
	var options []string
	if split > 3 {
		options = argv[3:split]
	}
	harness := argv[split+1:]
	if len(harness) == 0 || (len(options) > 0 && (len(options) != 2 || options[0] != "--cwd")) {
		fmt.Fprintln(stderr, runnerUsage)
		return 2
	}
	if len(options) > 0 {
		here, _ := os.Getwd()
		if realpath(here) != realpath(options[1]) {
			fmt.Fprintf(stderr, "lane %s: running in %s, not the lane's %s (missing there?); nothing started\n", name, here,
				options[1])
			return 1
		}
	}
	block := os.Getenv("REX_BLOCK")
	deadline := time.Now().Add(seconds(startReadyS()))
	for !ownRecord(name, generation, block) {
		if !time.Now().Before(deadline) {
			fmt.Fprintf(stderr, "lane %s: no start record of this lane (generation %s) appeared; nothing started\n", name,
				generation)
			return 1
		}
		time.Sleep(seconds(RunnerPollS))
	}
	if problem := missingMarker(name); problem != "" {
		fmt.Fprintf(stderr, "lane %s: %s; nothing started: start the lane again from a synced coordinator\n", name,
			problem)
		return 1
	}
	code := runHarness(harness)
	fmt.Fprint(stdout, RunnerClear)
	base := filepath.Base(harness[0])
	runnerLog(name, fmt.Sprintf("its harness (%s) exited (%d); a login shell holds its block", base, code))
	fmt.Fprintf(stdout, "\nlane %s: %s exited (%d); this is the lane's shell\n", name, base, code)
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	signal.Reset(syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTTOU)
	err := syscall.Exec(shell, []string{"-" + filepath.Base(shell)}, os.Environ())
	fmt.Fprintf(stderr, "lane runner: cannot run %s: %s\n", shell, osErrorText(&os.PathError{Op: "exec", Path: shell,
		Err: err}))
	return 1
}
