package dotfiles

// The Go installer's command line (tools/installer/cmd/loomatic-sync), built once per test binary from the checkout and
// named sync, the program name installer/sync (the wrapper that builds and runs it) gives it: the suites run the
// command (Go's internal rule keeps its packages out of reach of tests/), under a umask of their choice, against
// temporary homes only.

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
		command := exec.Command("go", "build", "-o", filepath.Join(dir, "sync"), "./tools/installer/cmd/loomatic-sync")
		command.Dir = repoPath(t, ".")
		command.Env = gokit.With(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "GOWORK=off", "CGO_ENABLED=0")
		if output, err := command.CombinedOutput(); err != nil {
			syncError = "go build ./tools/installer/cmd/loomatic-sync: " + err.Error() + "\n" + string(output)
			return
		}
		syncBinary = filepath.Join(dir, "sync")
	})
	if syncError != "" {
		t.Fatal(syncError)
	}
	return syncBinary
}

// noNetwork routes every sync away from the network: a proxy on a closed local port for HTTP(S), and git limited to
// local repositories, so a fetch fails instead of reaching a server (the installer never fetches antidote: a manual
// step on access-only, mise's on an explicit full install).
var noNetwork = []string{"HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9",
	"http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "NO_PROXY=", "GIT_ALLOW_PROTOCOL=file"}

// runSyncUmask runs the Go installer under umask (an octal string, "" for this process's) with HOME at home and no
// network (noNetwork).
func runSyncUmask(t testing.TB, home, umask string, args ...string) result {
	t.Helper()
	command := exec.Command("/bin/sh", append([]string{"-c", `[ -z "$UMASK" ] || umask "$UMASK"; exec "$@"`, "sh", loomaticSync(t)}, args...)...)
	command.Dir = repoPath(t, ".")
	command.Env = gokit.Env(t, append([]string{"HOME=" + home, "UMASK=" + umask}, noNetwork...)...)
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

// backupRuns is the run directories under the home's backup root (tools/installer/internal/backups' root).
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
