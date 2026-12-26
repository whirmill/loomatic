package lane

// lane start's route decisions in process (#469): the routing table a start reads, its harness login checks answered
// in process (preflightRun, as the process fixtures' harness stand-ins answer) and a refusal made before anything is
// created, on each backend (one engine test for a Rex and a Herdr twin).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// loginChecks are the harness login checks the engine's starts ran, each its command line; agyModels: what `agy models`
// lists.
type loginChecks struct {
	asked     []string
	agyModels string
}

// logins answers the engine's login checks in process for the rest of the test: claude and codex logged in, pi's check
// passed, agy listing one model.
func (e *engine) logins() *loginChecks {
	checks := &loginChecks{agyModels: "gemini-3.8-flash-high\tGemini 3.8 Flash (High)\n"}
	before := preflightRun
	preflightRun = func(argv []string, _ time.Duration, _ []string) (int, string, string, error) {
		checks.asked = append(checks.asked, strings.Join(argv, " "))
		switch argv[0] {
		case "claude":
			return 0, `{"loggedIn": true}` + "\n", "", nil
		case "codex":
			return 0, "Logged in using ChatGPT\n", "", nil
		case "agy":
			return 0, checks.agyModels, "", nil
		}
		return 0, "", "", nil
	}
	e.t.Cleanup(func() { preflightRun = before })
	return checks
}

// routing makes text the engine's routing table.
func (e *engine) routing(text string) {
	path := e.base + "/config/loomux/routing.toml"
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// start is one `start <name> <flags> --cwd <work> --share-cwd`, with a lane budget that never stops it (the process
// fixtures' lane-heavy report), its backend calls and login checks alone in their logs.
func (e *engine) start(checks *loginChecks, name string, flags ...string) (int, string, string) {
	e.t.Helper()
	e.t.Setenv("LANE_HEAVY_LANE_BUDGET", "50")
	e.fake.resetCalls()
	checks.asked = nil
	return e.run(append(append([]string{"start", name}, flags...), "--cwd", e.work(), "--share-cwd")...)
}

// refusedBefore is whether the start was refused naming words before any backend call, login check or record.
func (e *engine) refusedBefore(t *testing.T, checks *loginChecks, code int, out, errs, words, lane string) {
	t.Helper()
	calls := e.fake.callList()
	if code == 0 || !strings.Contains(errs, words) || len(calls) != 0 || len(checks.asked) != 0 ||
		exists(e.statePath(lane, ".lane")) {
		t.Errorf("%q: %d %s %s; calls %v, login checks %v", words, code, out, errs, calls, checks.asked)
	}
}
