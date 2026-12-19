package lane

// A forwarded call whose command answered and exited while a child of it still holds its output (an SSH control
// master, a detached helper) returns at once (review B of PR #323): its process is reaped first, its readers then
// given at most a moment, as forwarding.py's proc.wait() then reader.join(timeout=5); never a false timeout.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestACallReturnsOnceItsCommandExitsThoughAChildHoldsItsOutput(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "holder.pid")
	spoofTarget(t, `read line
nonce=$(printf '%s' "$line" | sed -n 's/.*"nonce": *"\([0-9a-f]*\)".*/\1/p')
printf '\036lane-forwarded {"interface":1,"code":0,"nonce":"%s"}\n' "$nonce"
sleep 30 &
echo $! > '`+pidfile+`'
exit 0
`)
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidfile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
				syscall.Kill(pid, syscall.SIGKILL) // the holder this test started
			}
		}
	})
	var kept strings.Builder
	saved := stdout
	stdout = &kept
	defer func() { stdout = saved }()
	began := time.Now()
	answer, err := Call(Target{Label: "box2", Backend: "herdr", SSHTarget: "me@box"}, NewCommand("read", "fix-x"),
		CallOptions{Timeout: 20})
	if err != nil || answer == nil || answer.Code != 0 || answer.Trailer == nil {
		t.Fatalf("%v %v after %s", answer, err, time.Since(began))
	}
	if elapsed := time.Since(began); elapsed > 10*time.Second {
		t.Fatalf("it waited %s for the held output", elapsed)
	}
}
