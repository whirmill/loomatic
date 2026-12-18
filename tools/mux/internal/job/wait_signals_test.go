package job

// A wait that returns leaves no signal handler behind (review A5 of PR #323): its stop goroutine ends and its
// signals are released, for an in-process caller; the foreground's race on the watchers is
// TestAForegroundWaitEndsCleanlyOnASignalAndLeavesTheJob under -race.

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAReturnedWaitLeavesNoSignalHandlerBehind(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, _ := newCore(fake)
	runJob(jobs, root, "quick", []string{"true"}, false, false, "")
	token := jobs.Store.ReadRecord("quick").Str("token")
	jobs.Store.Update("quick", token, "state", "done", "exit_code", int64(0))
	jobs.Detach = func() (bool, error) { return true, nil } // this process is the detached wait
	t.Setenv("PATH", filepath.Join(root, "empty"))          // its wake fails and notifies: no codex here
	if code := jobs.Main([]string{"wait", "quick", "--thread", "thread-1"}); code != 0 {
		t.Fatal(code)
	}
	var stacks string
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		buffer := make([]byte, 1<<20)
		stacks = string(buffer[:runtime.Stack(buffer, true)])
		if !strings.Contains(stacks, "job.(*Core).Wait.func") {
			return
		}
	}
	t.Fatalf("the wait's signal goroutine outlived it:\n%s", stacks)
}
