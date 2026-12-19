package checks

// verify --live's account checks: check_claude_auth.py and check_pi_credentials.py.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// ClaudeAuthStatus is (signed in, the category line) from `claude auth status --json`'s loggedIn only.
func ClaudeAuthStatus(deps Deps) (bool, string) {
	claude := deps.which("claude")
	if claude == "" {
		return false, "unavailable: claude is not on PATH"
	}
	done := run([]string{claude, "auth", "status", "--json"}, deps.environ(), "", 30*time.Second)
	if done.TimedOut {
		return false, "failed: claude auth status could not run (TimeoutExpired)"
	}
	if done.Err != nil {
		return false, "failed: claude auth status could not run (" + osErrorName(done.Err) + ")"
	}
	if done.Code != 0 {
		return false, fmt.Sprintf("failed: claude auth status exited %d", done.Code)
	}
	report, err := py.Loads(done.Stdout)
	if err != nil {
		return false, fmt.Sprintf("failed: claude auth status --json printed no JSON (exit %d)", done.Code)
	}
	object, ok := report.(*py.Object)
	loggedIn, isBool := false, false
	if ok {
		loggedIn, isBool = object.Value("loggedIn").(bool)
	}
	if !isBool {
		return false, "failed: claude auth status --json has no loggedIn field"
	}
	if !loggedIn {
		return false, "not signed in: sign in to Claude Code yourself (claude auth login), then rerun"
	}
	return true, "signed in (claude auth status)"
}

// osErrorName is the Python exception class an OSError of err would be.
func osErrorName(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "FileNotFoundError"
	case errors.Is(err, fs.ErrPermission):
		return "PermissionError"
	}
	return "OSError"
}

// ClaudeAuth is check_claude_auth.py.
func ClaudeAuth(_ []string, deps Deps) int {
	ok, line := ClaudeAuthStatus(deps)
	if ok {
		fmt.Fprintf(deps.Stdout, "[check_claude_auth] %s\n", line)
		return 0
	}
	fmt.Fprintf(deps.Stderr, "[check_claude_auth] %s\n", line)
	return 1
}

// PiAuthFile is Pi's auth.json ($PI_CODING_AGENT_DIR, else ~/.pi/agent).
func PiAuthFile(deps Deps) string {
	if agent, _ := deps.getenv("PI_CODING_AGENT_DIR"); agent != "" {
		return filepath.Join(agent, "auth.json")
	}
	return filepath.Join(deps.home(), ".pi/agent/auth.json")
}

// PiPresence is (present, the category line) for Pi's auth.json at path.
func PiPresence(path string) (bool, string) {
	name := filepath.Base(path)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "not signed in: no " + name + " in Pi's agent directory (run /login in pi yourself)"
	}
	if err != nil {
		return false, fmt.Sprintf("failed: Pi's %s is unreadable (%s)", name, osErrorName(err))
	}
	if !utf8.Valid(data) {
		return false, fmt.Sprintf("failed: Pi's %s is unreadable (UnicodeDecodeError)", name)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		return false, fmt.Sprintf("failed: Pi's %s is unreadable (JSONDecodeError)", name)
	}
	object, ok := value.(*py.Object)
	if !ok {
		return false, fmt.Sprintf("failed: Pi's %s is not a JSON object", name)
	}
	count := 0
	for _, key := range object.Keys() {
		if entry, ok := object.Value(key).(*py.Object); ok && entry.Len() > 0 {
			count++
		}
	}
	if count == 0 {
		return false, "not signed in: Pi's " + name + " holds no provider credential (run /login in pi yourself)"
	}
	plural := "s"
	if count == 1 {
		plural = ""
	}
	return true, fmt.Sprintf("%d provider credential%s present (local, not validated)", count, plural)
}

// PiCredentials is check_pi_credentials.py.
func PiCredentials(_ []string, deps Deps) int {
	ok, line := PiPresence(PiAuthFile(deps))
	if ok {
		fmt.Fprintf(deps.Stdout, "[check_pi_credentials] %s\n", line)
		return 0
	}
	fmt.Fprintf(deps.Stderr, "[check_pi_credentials] %s\n", line)
	return 1
}
