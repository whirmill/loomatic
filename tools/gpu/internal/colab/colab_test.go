package colab

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// A loomux-job stop past its timeout is killed and the cancel goes on (record kept, not confirmed) without waiting for a
// descendant that still holds its output open (subprocess.run(timeout=60) does not wait for it either).
func TestCancelJobTimeoutStopsWaitingForADescendantHoldingItsOutput(t *testing.T) {
	home := gputest.Root(t)
	state, pidFile := filepath.Join(home, ".local/state/colab-llm"), filepath.Join(home, "descendant.pid")
	gputest.Write(t, filepath.Join(state, "job-s1.json"),
		`{"run": "colab-llm-s1-1-2", "job": "colab-abc", "backend": "rex"}`)
	gputest.Executable(t, filepath.Join(home, ".local/bin/loomux-job"), "#!/bin/sh\n/bin/sh -c 'echo $$ > \""+pidFile+
		"\"; exec sleep 10'\n")
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	timeout := cancelTimeout
	cancelTimeout = 300 * time.Millisecond
	defer func() { cancelTimeout = timeout }()
	var stdout bytes.Buffer
	deps := kit.Deps{Environ: gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPath()), Stdout: &stdout}.Fill()
	start := time.Now()
	CancelJob(deps, home, "s1")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("CancelJob took %s past a %s stop timeout: it waited for the descendant", elapsed, cancelTimeout)
	}
	if !strings.Contains(stdout.String(), "Local deletion not confirmed") {
		t.Errorf("stdout %q, want the not-confirmed warning", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(state, "job-s1.json")); err != nil {
		t.Errorf("record not kept after an unconfirmed stop: %v", err)
	}
}
