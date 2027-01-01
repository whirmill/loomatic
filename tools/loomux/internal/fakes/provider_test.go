package fakes

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// Panes that keep writing in the state's directory, as a runner does after its job's record says it ended: once
// Cleanup returned none of them runs, so the directory can be removed (#689: a runner outlived its SIGKILL long enough
// to write the state again under t.TempDir's removal).
func TestCleanupReturnsOnlyOnceNoPaneProcessRuns(t *testing.T) {
	directory := t.TempDir()
	fake := Running(filepath.Join(directory, "provider.json"), "", true)
	const panes = 8
	for range panes {
		_, err := fake.OpenPane("ws1", "writer", directory,
			[]string{"/bin/sh", "-c", `while :; do : > "$FAKE_PANE_ID.tmp"; mv "$FAKE_PANE_ID.tmp" "$FAKE_PANE_ID.json"; done`}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	pids := fake.PIDs()
	t.Cleanup(func() { KillGroups(pids...) })
	if len(pids) != panes {
		t.Fatalf("%d pane processes, not %d", len(pids), panes)
	}
	written := func() bool {
		found, _ := filepath.Glob(filepath.Join(directory, "ws1:*.json"))
		return len(found) == panes
	}
	if !WaitFor(10*time.Second, written) {
		t.Fatal("the panes wrote nothing")
	}
	left := fake.Cleanup()
	var running []int
	for _, pid := range pids {
		if unix.Kill(-pid, 0) == nil {
			running = append(running, pid)
		}
	}
	if len(left) > 0 || len(running) > 0 {
		t.Fatalf("pane processes still running after Cleanup: %v (it reported %v)", running, left)
	}
}
