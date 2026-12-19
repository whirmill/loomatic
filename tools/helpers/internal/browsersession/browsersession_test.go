package browsersession

// The Python suites' tests (tests/repo/test_browser_tooling.py and test_pi_browser_helper.py), one to one, and
// Main's run against a fake playwright-cli.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

var root, _ = filepath.Abs("../../../..")

const config = "/home/x/.local/state/loomatic/browser-session/owned-browser.json"

func command(t *testing.T, session string, args []string, idle ...int) ([]string, error) {
	t.Helper()
	timeout := DefaultIdleTimeoutMS
	if len(idle) > 0 {
		timeout = idle[0]
	}
	return Command(session, args, timeout, config)
}

var unsafe = [][]string{{"show", "--kill"}, {"show"}, {"install", "--skills", "--global"}, {"kill-all"}, {"close-all"},
	{"attach", "chrome"}, {"open", "--persistent"}, {"open", "--idle-timeout=0"}, {"open", "-s=other"},
	{"open", "--config=unsafe.json"}, {"open", "--config=x.json"}}

// test_browser_tooling.py's test_command_policy_and_idle_expiry and test_pi_browser_helper.py's
// test_session_helper_policy (its policy half).
func TestCommandPolicyAndIdleExpiry(t *testing.T) {
	argv, err := command(t, "task-abc-smoke", []string{"open", "http://localhost:1234", "--headed"})
	if err != nil || !slicesContain(argv, "--idle-timeout=600000") || !slicesContain(argv, "--browser=chrome") ||
		!slicesContain(argv, "--config="+config) || !strings.HasSuffix(argv[len(argv)-1], "owned-browser.json") {
		t.Errorf("open: %q, %v", argv, err)
	}
	for _, name := range []string{"close", "set-reduced-motion", "clear-reduced-motion"} {
		if argv, err := command(t, "task-abc-smoke", []string{name}); err != nil ||
			!reflect.DeepEqual(argv, []string{"playwright-cli", "-s=task-abc-smoke", name}) {
			t.Errorf("%s: %q, %v", name, argv, err)
		}
	}
	for _, args := range unsafe {
		if _, err := command(t, "task-abc-smoke", args); err == nil {
			t.Errorf("Unsafe command accepted: %q", args)
		}
	}
	for _, name := range []string{"ab", "bad name", "-leading"} {
		if _, err := command(t, name, []string{"snapshot"}); err == nil {
			t.Errorf("Unsafe session name accepted: %q", name)
		}
	}
	for _, value := range []int{0, -1, 3600001} {
		if _, err := command(t, "task-abc-smoke", []string{"open"}, value); err == nil {
			t.Errorf("Unbounded idle expiry accepted: %d", value)
		}
	}
}

func slicesContain(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// test_owned_environment_and_isolated_config (and test_session_helper_policy's environment half).
func TestOwnedEnvironmentAndIsolatedConfig(t *testing.T) {
	env := OwnedEnvironment([]string{"PLAYWRIGHT_MCP_CDP_ENDPOINT=http://unsafe", "PLAYWRIGHT_MCP_USER_DATA_DIR=/unsafe",
		"PLAYWRIGHT_CLI_SESSION=shared", "PWTEST_CLI_GLOBAL_CONFIG=/unsafe", "KEEP=1"}, "/isolated")
	if !reflect.DeepEqual(env, []string{"KEEP=1", "PWTEST_CLI_GLOBAL_CONFIG=/isolated"}) {
		t.Errorf("owned environment %q", env)
	}
	// The embedded configuration is the one the runtime probe checks (`installer/sync check check_browser_runtime.py`,
	// tools/installer/internal/checks/browser.go, reads this package's owned-browser.json), the skill's former
	// scripts/owned-browser.json.
	var embedded any
	if err := json.Unmarshal(OwnedBrowserConfig, &embedded); err != nil {
		t.Fatalf("read the configuration: %v", err)
	}
	want := map[string]any{"browser": map[string]any{"isolated": true}}
	if !reflect.DeepEqual(embedded, want) {
		t.Errorf("configuration %v, want %v", embedded, want)
	}
	probe, _ := os.ReadFile(filepath.Join(root, "tools/installer/internal/checks/browser.go"))
	if !strings.Contains(string(probe), `"tools/helpers/internal/browsersession/owned-browser.json"`) {
		t.Error("the runtime probe does not check the embedded configuration")
	}
	skill, _ := os.ReadFile(filepath.Join(root, "skills/browser-debug/SKILL.md"))
	if !strings.Contains(string(skill), "browser-session --session") {
		t.Error("the browser-debug skill does not call its session helper by name")
	}
}

// test_exact_version_pin: one pin, installer/mise.toml's npm: key; the runtime probe, the skill and this helper agree.
func TestExactVersionPin(t *testing.T) {
	var mise struct {
		Tools map[string]any `toml:"tools"`
	}
	if _, err := toml.DecodeFile(filepath.Join(root, "installer/mise.toml"), &mise); err != nil {
		t.Fatal(err)
	}
	entry, _ := mise.Tools["npm:@playwright/cli"].(map[string]any)
	pin, _ := entry["version"].(string)
	if pin != Pin {
		t.Fatalf("installer/mise.toml pins playwright-cli %q, this helper %q: verify the adapter before moving it", pin, Pin)
	}
	probe, err := os.ReadFile(filepath.Join(root, "tools/installer/internal/checks/browser.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(probe), `PlaywrightCLIVersion = "`+pin+`"`) {
		t.Errorf("the browser runtime probe does not check the pinned %s", pin)
	}
	versions := regexp.MustCompile(`\b[0-9]+\.[0-9]+\.[0-9]+\b`)
	for _, name := range []string{"skills/browser-debug/SKILL.md", "tools/helpers/internal/browsersession/browsersession.go"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		found := versions.FindAllString(string(data), -1) // the Python's set(found) == {pin}: the pin, and only it
		slices.Sort(found)
		if found = slices.Compact(found); !slices.Equal(found, []string{pin}) {
			t.Errorf("%s names playwright-cli %q, installer/mise.toml pins %s", name, found, pin)
		}
	}
}

// Without an absolute HOME the configuration goes under the user database's home, never under the working
// directory; without either, an open runs nothing and writes nothing.
func TestOpenWithoutAnAbsoluteHomeUsesTheUserDatabaseOrRefuses(t *testing.T) {
	root := gokit.Home(t)
	bin, cwd, userHome := filepath.Join(root, "bin"), filepath.Join(root, "cwd"), filepath.Join(root, "user")
	for _, dir := range []string{bin, cwd, userHome} {
		os.MkdirAll(dir, 0o755)
	}
	os.WriteFile(filepath.Join(bin, "playwright-cli"), []byte(fakeCLI), 0o755)
	log := filepath.Join(root, "log")
	t.Chdir(cwd)
	base := []string{"PATH=" + gokit.SystemPath(bin), "FAKE_LOG=" + log, "FAKE_VERSION=" + Pin}
	for _, c := range []struct {
		name, home string
		userHome   func() (string, error)
		code       int
		config     string
	}{
		{"unset", "", func() (string, error) { return userHome, nil }, 5, ConfigPath(userHome)},
		{"empty", "HOME=", func() (string, error) { return userHome, nil }, 5, ConfigPath(userHome)},
		{"relative", "HOME=rel", func() (string, error) { return userHome, nil }, 5, ConfigPath(userHome)},
		{"no home at all", "", func() (string, error) { return "", errors.New("unknown user") }, 1, ""},
	} {
		os.RemoveAll(filepath.Dir(ConfigPath(userHome)))
		os.Remove(log)
		environ := slices.Clone(base)
		if c.home != "" {
			environ = append(environ, c.home)
		}
		var stderr bytes.Buffer
		code := Main([]string{"--session", "task-abc", "open"}, Deps{Prog: "browser-session", Environ: environ,
			Stdout: io.Discard, Stderr: &stderr, TempDir: root, UserHome: c.userHome, Stdin: strings.NewReader("")})
		if code != c.code {
			t.Errorf("%s: exit %d, want %d: %q", c.name, code, c.code, stderr.String())
		}
		if left, _ := os.ReadDir(cwd); len(left) != 0 {
			t.Errorf("%s: written under the working directory: %v", c.name, left)
		}
		logged, _ := os.ReadFile(log)
		if c.config == "" {
			if len(logged) != 0 || !strings.Contains(stderr.String(), "no absolute home directory") {
				t.Errorf("%s: ran %q, stderr %q", c.name, logged, stderr.String())
			}
			continue
		}
		if written, err := os.ReadFile(c.config); err != nil || !bytes.Equal(written, OwnedBrowserConfig) {
			t.Errorf("%s: config %q %v", c.name, written, err)
		}
		if !strings.Contains(string(logged), " --config="+c.config+"\n") {
			t.Errorf("%s: logged %q", c.name, logged)
		}
	}
}

// fakeCLI prints $FAKE_VERSION for --version, else logs its arguments and the variables it got.
const fakeCLI = `#!/bin/sh
if [ "$1" = --version ]; then echo "$FAKE_VERSION"; exit 0; fi
printf '%s\n' "$*" "global=$PWTEST_CLI_GLOBAL_CONFIG" "session=${PLAYWRIGHT_CLI_SESSION:-unset}" >> "$FAKE_LOG"
exit 5
`

// Main checks the pin before an open, writes the isolated configuration where --config points, runs playwright-cli
// with the owned environment and exits with its status; a refused command is a usage error that runs nothing.
func TestMainRunsTheOwnedSession(t *testing.T) {
	t.Setenv("COLUMNS", "120")
	home := gokit.Home(t)
	bin := filepath.Join(home, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "playwright-cli"), []byte(fakeCLI), 0o755)
	log := filepath.Join(home, "log")
	environ := []string{"PATH=" + gokit.SystemPath(bin), "HOME=" + home, "FAKE_LOG=" + log, "FAKE_VERSION=" + Pin,
		"PLAYWRIGHT_CLI_SESSION=shared"}
	run := func(environ []string, args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, Deps{Prog: "browser-session", Environ: environ, Stdout: &stdout, Stderr: &stderr,
			TempDir: home, Stdin: strings.NewReader("")})
		return code, stderr.String()
	}
	code, stderr := run(environ, "--session", "task-abc", "open", "http://localhost:1")
	written, err := os.ReadFile(ConfigPath(home))
	if code != 5 || err != nil || !bytes.Equal(written, OwnedBrowserConfig) {
		t.Fatalf("open: exit %d, %q, config %q %v", code, stderr, written, err)
	}
	logged, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if lines[0] != "-s=task-abc open http://localhost:1 --browser=chrome --idle-timeout=600000 --config="+ConfigPath(home) ||
		!strings.HasPrefix(lines[1], "global="+home+"/owned-browser-global-") || lines[2] != "session=unset" {
		t.Errorf("logged %q", lines)
	}
	if left, _ := filepath.Glob(filepath.Join(home, "owned-browser-global-*")); len(left) != 0 {
		t.Errorf("the global configuration root was left: %q", left)
	}
	os.Remove(log)
	code, stderr = run(append(environ, "FAKE_VERSION=0.1.24"), "--session", "task-abc", "open")
	if code != 2 || !strings.Contains(stderr, "requires playwright-cli 0.1.25") {
		t.Errorf("pin mismatch: exit %d, %q", code, stderr)
	}
	code, stderr = run(environ, "--session", "task-abc", "attach", "chrome")
	if code != 2 || stderr != "usage: browser-session [-h] --session SESSION [--idle-timeout-ms IDLE_TIMEOUT_MS] ...\n"+
		"browser-session: error: Only supported owned-session commands are allowed; no global/dashboard/install/attachment commands\n" {
		t.Errorf("refused command: exit %d, %q", code, stderr)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("playwright-cli ran for a refused command or a pin mismatch")
	}
}

// A command that exits 0 while a background process it started (playwright-cli's daemon) keeps non-file stdio open:
// run reports its exit status once WaitDelay closes the pipes, never exec.ErrWaitDelay as a failed start (the PR #315
// re-review: Main turned it into FileNotFoundError).
func TestRunReportsTheStatusWhenABackgroundDaemonKeepsThePipesOpen(t *testing.T) {
	home := gokit.Home(t)
	bin := filepath.Join(home, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "daemonizing"), []byte("#!/bin/sh\necho started\nsleep 3 &\nexit 0\n"), 0o755)
	var stdout, stderr bytes.Buffer
	started := time.Now()
	code, err := run(context.Background(), []string{"daemonizing"}, []string{"PATH=" + gokit.SystemPath(bin)},
		strings.NewReader(""), &stdout, &stderr)
	if err != nil || code != 0 || stdout.String() != "started\n" {
		t.Fatalf("run: exit %d, error %v, stdout %q", code, err, stdout.String())
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("run waited %s for the daemon's pipes", elapsed)
	}
}
