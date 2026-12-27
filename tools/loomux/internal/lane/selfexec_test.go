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
	})
}

// The copies asked for here select no test, so that without the guard they end too.
func TestADetachedCopyOfTheTestBinaryRunsNoTest(t *testing.T) {
	osTest(t, "it runs the test binary")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ name, env, argument string }{
		{"a detached wait", shared.DetachedEnv + "=1", "wait"}, {"a listener's supervisor", "", "--supervise"},
	} {
		command := exec.Command(self, "-test.run=^$", item.argument)
		command.Env = append(os.Environ(), item.env)
		command.WaitDelay = 10 * time.Second
		out, _ := command.CombinedOutput()
		if code := command.ProcessState.ExitCode(); code != 2 || !strings.Contains(string(out), "started the test binary itself") {
			t.Errorf("%s: exit %d: %s", item.name, code, out)
		}
	}
}
