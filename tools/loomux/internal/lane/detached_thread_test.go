package lane

// A detached wait wakes the Codex thread its original resolved from CODEX_THREAD_ID (review B blocker of PR #323):
// the copy re-runs the original's argv, which has no --thread, so the thread travels in the detached state. Both
// halves run here: the original (its detach starts no copy, the state it hands over is kept) and the copy.

import (
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestADetachedWaitWakesTheThreadFromCodexThreadID(t *testing.T) {
	osTest(t, "lane runs a codex script (fakeCodexOn): a real child process")
	eachBackend(t, func(t *testing.T, e *engine) {
		calls := e.fakeCodexOn("exit 0")
		pane, _ := e.finishedPane()
		t.Setenv("CODEX_THREAD_ID", "t-env")
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		saved := sharedDetach
		t.Cleanup(func() { sharedDetach = saved })
		handed := ""
		sharedDetach = func(bool) (bool, error) { handed = os.Getenv(detachedEnv); return false, nil }
		code, out, errs := e.run("wait", pane, "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, "armed: lane wait "+pane+" wakes Codex thread t-env") || handed == "" {
			t.Fatalf("original: %d %s %s %q", code, out, errs, handed)
		}
		t.Setenv(shared.DetachedEnv, "1") // the copy, as shared.Detach starts it: the same argv and environment
		t.Setenv(detachedEnv, handed)
		sharedDetach = func(bool) (bool, error) { return true, nil }
		code, out, errs = e.run("wait", pane, "--timeout-min", "0.05")
		queued := queueCalls(calls)
		if code != 0 || len(queued) != 1 || !strings.HasPrefix(queued[0], "queue --thread t-env --message ") ||
			!strings.Contains(fileText(calls), "RESULT: done") {
			t.Fatalf("copy: %d %s %s %q\n%s", code, out, errs, queued, fileText(e.statePath(pane, ".log")))
		}
	})
}
