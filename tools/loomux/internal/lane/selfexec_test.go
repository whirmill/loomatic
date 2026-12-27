package lane

// A lane that detaches starts its own program again, which in a test is this test binary: the copy would run the tests
// again, the one that detached it too, and so on without end (a machine ran out of memory that way, #580). So an engine
// detaches nothing unless its test says how, and a copy that is started all the same ends before it runs a test.

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestAnEngineThatWouldDetachFailsAtOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sentWorking(t, e, "lane-a")
		t.Setenv("CODEX_THREAD_ID", "t-1")
		for _, argv := range [][]string{{"wait", "lane-a"}, {"watch", "lane-a"}, {"watch", "--mine"}} {
			if code, out, errs := e.run(argv...); code != 1 || !strings.Contains(errs, "an engine test detaches nothing") {
				t.Errorf("%v: %d %s %s", argv, code, out, errs)
			}
		}
		checks := e.logins()
		codexCaller(t, e, "t-1")
		if code, out, errs := e.start(checks, "lane-b", "--kind", "claude"); code != 0 ||
			!strings.Contains(out, "none started (an engine test starts no supervisor)") {
			t.Errorf("start: %d %s %s", code, out, errs)
		}
		unsetenv(t, "CODEX_THREAD_ID")
		inAgy(t, e)
		e.ps.setRow(int64(os.Getpid()), &processRow{int64(os.Getppid()), 0, 0, 1000, "lane start lane-c"})
		if code, out, errs := e.start(checks, "lane-c", "--kind", "claude"); code != 0 ||
			!strings.Contains(out, "agy listener: none started (an engine test starts no supervisor)") {
			t.Errorf("start from agy: %d %s %s", code, out, errs)
		}
	})
}

// Nor does it run a listener under its supervisor or forward a command to a copy of itself on this machine.
func TestAnEngineRunsNoCopyOfItself(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		if run := runKeptListener("/no/such/program"); !run.refused() || !strings.Contains(run.stderr, "an engine test runs no listener") {
			t.Errorf("a supervisor runs its listener: %+v", run)
		}
		if argv := strings.Join(forwardArgv(Target{Label: "here", Local: true}, 7), " "); !strings.Contains(argv, "forwards to no copy of itself") {
			t.Errorf("a command forwarded here runs %q", argv)
		}
		if argv := forwardArgv(Target{Label: "box2", SSHTarget: "me@box2"}, 7); argv[0] != "ssh" {
			t.Errorf("one forwarded to another machine runs %q", argv)
		}
	})
}

// The copies asked for here select no test, so that without the guard they end too.
func TestACopyOfTheTestBinaryThatIsToBeLaneRunsNoTest(t *testing.T) {
	osTest(t, "it runs the test binary")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		name, env string
		words     []string
	}{
		{"a detached wait", shared.DetachedEnv + "=1", nil},
		{"a listener's supervisor", "", []string{"subscribe", "--mine", "--supervise"}},
		{"a supervisor's listener", "", []string{"subscribe", "--mine", "--codex-thread", "t-1"}},
		{"a supervisor's agy listener", "", []string{"subscribe", "--mine", "--agy", "--consumer-pid", "2"}},
		{"a command forwarded here", "", []string{"forwarded", "--interface", "7"}},
		{"one by a lane of a test, not by lane's name", testChildEnv + "=1", []string{"forwarded", "--interface", "7"}},
	} {
		command := exec.Command(self, append([]string{"-test.run=^$"}, item.words...)...)
		command.Env = append(os.Environ(), item.env)
		command.WaitDelay = 10 * time.Second
		out, _ := command.CombinedOutput()
		if code := command.ProcessState.ExitCode(); code != 2 || !strings.Contains(string(out), "started the test binary itself as a lane") {
			t.Errorf("%s: exit %d: %s", item.name, code, out)
		}
	}
}
