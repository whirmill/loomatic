// Package pitestkit holds the Go tests of the Pi test kit's Node helpers (pi_sdk.mjs, lane_markers.mjs): the port of
// test_pi_sdk_resolve.py, which it replaced (#312), and the Go side of test_lane_markers.mjs's comparison with
// tests/testkit's lane_markers.py.
package pitestkit

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// here is this directory, tests/pi-testkit.
func here(t *testing.T) string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	return filepath.Dir(file)
}

func nodePath(t *testing.T) string {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	return node
}

type result struct {
	code           int
	stdout, stderr string
}

// runNode runs node on an inline ES module with args and exactly env (KEY=VALUE entries).
func runNode(t *testing.T, env []string, stdin, script string, args ...string) result {
	t.Helper()
	command := exec.Command(nodePath(t), append([]string{"--input-type=module", "-e", script}, args...)...)
	command.Env = env
	command.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

func executable(t *testing.T, path, text string) string {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func tempRoot(t *testing.T) string {
	dir, err := os.MkdirTemp(os.Getenv(gokit.TestHome), "pi-testkit-")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
