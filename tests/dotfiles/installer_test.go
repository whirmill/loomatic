package dotfiles

// The Go installer's command line (installer/cmd/loomatic-sync), built once per test binary from the checkout: the
// suites that drove the Python installer's engine in-process (its modules are out of reach of tests/: Go's internal
// rule) run the command, under a umask of their choice, against temporary homes only.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

var (
	syncOnce   sync.Once
	syncBinary string
	syncError  string
)

func loomaticSync(t testing.TB) string {
	t.Helper()
	syncOnce.Do(func() {
		dir, err := os.MkdirTemp(os.Getenv(gokit.TestHome), "loomatic-sync-")
		if err != nil {
			syncError = err.Error()
			return
		}
		command := exec.Command("go", "build", "-o", filepath.Join(dir, "loomatic-sync"), "./installer/cmd/loomatic-sync")
		command.Dir = repoPath(t, ".")
		command.Env = gokit.With(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "GOWORK=off", "CGO_ENABLED=0")
		if output, err := command.CombinedOutput(); err != nil {
			syncError = "go build ./installer/cmd/loomatic-sync: " + err.Error() + "\n" + string(output)
			return
		}
		syncBinary = filepath.Join(dir, "loomatic-sync")
	})
	if syncError != "" {
		t.Fatal(syncError)
	}
	return syncBinary
}

// runSyncUmask runs the Go installer under umask (an octal string, "" for this process's) with HOME at home; any
// web request it would make goes to a closed local port, so a fetch fails instead of reaching the network.
func runSyncUmask(t testing.TB, home, umask string, args ...string) result {
	t.Helper()
	command := exec.Command("/bin/sh", append([]string{"-c", `[ -z "$UMASK" ] || umask "$UMASK"; exec "$@"`, "sh", loomaticSync(t)}, args...)...)
	command.Dir = repoPath(t, ".")
	command.Env = gokit.Env(t, "HOME="+home, "UMASK="+umask, "HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9",
		"http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9")
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Minute
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

// backupRuns is the run directories under the home's backup root (installer/internal/backups' root).
func backupRuns(t testing.TB, home string) []string {
	entries, _ := os.ReadDir(filepath.Join(home, backupRoot))
	var found []string
	for _, entry := range entries {
		if entry.IsDir() {
			found = append(found, filepath.Join(home, backupRoot, entry.Name()))
		}
	}
	return found
}

// backupRoot is where an install's per-run backups go, relative to the home (bootstrap_backups.BACKUP_ROOT).
const backupRoot = ".local/state/loomatic/backups"
