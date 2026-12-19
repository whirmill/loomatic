package syncmain

// The command-line suites' harness: the test binary re-executes itself as the installer (LOOMATIC_SYNC_TEST_MAIN=1),
// the Go counterpart of the Python suites' `python3 installer/sync.py ...` subprocesses, on the fixture repository.

import (
	"bytes"
	"os"
	"os/exec"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/bootstrap"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

const reexec = "LOOMATIC_SYNC_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(reexec) == "1" {
		self, _ := os.Executable()
		os.Exit(Main(os.Args[1:], "sync.py", Deps{Self: self,
			Bootstrap: bootstrap.Deps{Root: os.Getenv("LOOMATIC_REPO")}}))
	}
	os.Exit(gokit.Main(m))
}

// syncResult is a finished installer run.
type syncResult struct {
	code           int
	stdout, stderr string
}

// runSync runs the installer on repo with env (KEY=VALUE entries, the whole environment) and args.
func runSync(t *testing.T, repo string, env []string, args ...string) syncResult {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(self, args...)
	command.Env = append(append([]string{}, env...), reexec+"=1", "LOOMATIC_REPO="+repo)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return syncResult{code, stdout.String(), stderr.String()}
}

func fixtureRepo(t *testing.T) string {
	t.Helper()
	root, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return root
}
