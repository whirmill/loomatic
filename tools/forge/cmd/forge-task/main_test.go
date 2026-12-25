package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// runMain makes this test binary the forge-task command (its main) when a test starts it with the variable set.
const runMain = "FORGE_TASK_CMD_TEST_RUN_MAIN"

// interruptTwice makes this test binary interrupt itself twice under interruptContext; it exits 0 if it survives.
const interruptTwice = "FORGE_TASK_CMD_TEST_INTERRUPT_TWICE"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		main()
		return
	}
	if os.Getenv(interruptTwice) == "1" {
		ctx, stop := interruptContext()
		defer stop()
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		<-ctx.Done()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		}
		os.Exit(0)
	}
	os.Exit(gokit.Main(m))
}

// The installed command (one binary, nothing beside it to miss) names itself forge-task, exits 2 on a usage error
// and 0 on --help, outside any repository.
func TestTheInstalledCommandNamesItself(t *testing.T) {
	home := gokit.Home(t)
	tool := filepath.Join(home, ".local/bin/forge-task")
	if err := os.MkdirAll(filepath.Dir(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tool, data, 0o700); err != nil {
		t.Fatal(err)
	}
	help := exec.Command(tool, "--help")
	help.Env, help.Dir = gokit.Env(t, runMain+"=1", "COLUMNS=80"), home
	output, err := help.Output()
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	if !strings.HasPrefix(string(output), "usage: forge-task [-h] [-R REPO]\n"+
		"                  {start,track,status,open,audit,ready,finish} ...\n") {
		t.Errorf("--help printed %q", output)
	}
	if strings.Contains(string(output), "__post-merge-watchdog") {
		t.Errorf("--help names the hidden watchdog: %q", output)
	}
	// The hidden remote post-merge watchdog answers outside any repository: the launcher re-executes this installed
	// binary as the watchdog, in a session of its own, and prints its one status line after a newline.
	watchdog := exec.Command(tool, "__post-merge-watchdog", "--protocol", "1", `["not a merge commit", [], "true", 1, 1]`)
	watchdog.Env, watchdog.Dir = gokit.Env(t, runMain+"=1"), home
	output, err = watchdog.Output()
	if err != nil || string(output) != "\nforge-task-post-merge invalid\n" {
		t.Errorf("the watchdog: %v: %q", err, output)
	}
	usage := exec.Command(tool, "finish", "9")
	usage.Env, usage.Dir = gokit.Env(t, runMain+"=1", "COLUMNS=80"), home
	output, err = usage.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || !strings.Contains(string(output),
		"forge-task finish: error: the following arguments are required: --head") {
		t.Errorf("finish without --head: %v: %q", err, output)
	}
}

// The first Ctrl-C cancels the commands' context; a second one terminates forge-task the default way (it is no
// longer diverted), even while the cancelled commands are still being stopped.
func TestASecondInterruptTerminatesTheDefaultWay(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(self)
	child.Env, child.Dir = gokit.Env(t, interruptTwice+"=1"), gokit.Home(t)
	err = child.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the second interrupt did not terminate the process: %v", err)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Errorf("the process ended with %v, not by SIGINT", exit)
	}
}
