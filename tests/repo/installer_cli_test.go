package repo

// The Go installer's command line (tools/installer/cmd/loomatic-sync, which installer/sync builds and runs), built once
// per test binary from the checkout: the repository tests run the command (Go's internal rule keeps its packages out of
// reach of tests/), in the hermetic environment, against temporary homes only. And the ports of test_real_manifest.py
// and test_installer_real_trees.py (#312).

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

// goEnviron is this process's (hermetic) environment with the repository's Go settings: the pinned toolchain only, the
// modules as committed, offline from the module cache.
func goEnviron(extra ...string) []string {
	return gokit.With(os.Environ(), append([]string{"GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "GOWORK=off",
		"CGO_ENABLED=0"}, extra...)...)
}

// loomaticSync is the Go installer built from the checkout (into the run's temporary home, which gokit.Main removes),
// named sync: the program name installer/sync, the wrapper that builds and runs it, gives it.
func loomaticSync(t testing.TB) string {
	t.Helper()
	syncOnce.Do(func() {
		dir, err := os.MkdirTemp(os.Getenv(gokit.TestHome), "loomatic-sync-")
		if err != nil {
			syncError = err.Error()
			return
		}
		binary := filepath.Join(dir, "sync")
		command := exec.Command("go", "build", "-o", binary, "./tools/installer/cmd/loomatic-sync")
		command.Dir, command.Env = repoRoot(t), goEnviron()
		if output, err := command.CombinedOutput(); err != nil {
			syncError = "go build ./tools/installer/cmd/loomatic-sync: " + err.Error() + "\n" + string(output)
			return
		}
		syncBinary = binary
	})
	if syncError != "" {
		t.Fatal(syncError)
	}
	return syncBinary
}

type commandResult struct {
	code           int
	stdout, stderr string
}

// runSync runs the Go installer from the checkout, in the hermetic environment with HOME at home (extra KEY=VALUE
// entries last), stdin from /dev/null.
func runSync(t testing.TB, home string, extra []string, args ...string) commandResult {
	t.Helper()
	command := exec.Command(loomaticSync(t), args...)
	command.Dir = repoRoot(t)
	command.Env = gokit.With(gokit.Env(t), append([]string{"HOME=" + home}, extra...)...)
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Minute
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("sync %s: %v", strings.Join(args, " "), err)
	}
	return commandResult{code, stdout.String(), stderr.String()}
}

func tail(text string, size int) string {
	if len(text) > size {
		return text[len(text)-size:]
	}
	return text
}

// The port of test_real_manifest.py (#312): the bootstrap dry run of the real manifest plans every default component of
// installer/manifest.toml into a temporary home without writing it.
func TestBootstrapDryRun(t *testing.T) {
	home := filepath.Join(gokit.Home(t), "home")
	result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--dry-run", "--home", home)
	if result.code != 0 {
		t.Fatalf("install --dry-run exited %d:\n%s%s", result.code, tail(result.stdout, 4000), tail(result.stderr, 4000))
	}
	if lexists(home) {
		if entries, _ := os.ReadDir(home); len(entries) > 0 {
			t.Errorf("the dry run wrote into its home: %v", entries)
		}
	}
}

// realTreeSuites are test_installer_real_trees.py's suites, each with the Go installer's test files that ported it:
// the suites whose assertions hold for the real trees and check their content, rerun with
// LOOMATIC_INSTALLER_TREES=checkout (fixture.FixtureRepo is then the checkout itself).
var realTreeSuites = map[string][]string{
	"test_antigravity_bootstrap.py":       {"tools/installer/internal/app/antigravity_test.go", "tools/installer/internal/checks/antigravity_test.go"},
	"test_billing_overrides.py":           {"tools/installer/internal/app/billing_test.go"},
	"test_claude_bootstrap.py":            {"tools/installer/internal/app/claude_test.go"},
	"test_codex_config_render.py":         {"tools/installer/internal/codexcfg/render_test.go"},
	"test_codex_daemon.py":                {"tools/installer/internal/app/codex_daemon_test.go", "tools/installer/internal/bootstrap/doctor_test.go"},
	"test_codex_integrity_regressions.py": {"tools/installer/internal/app/codex_integrity_test.go"},
	"test_harness_lane_marker.py":         {"tools/installer/internal/hconfig/lane_marker_test.go"},
	"test_harness_registry.py":            {"tools/installer/internal/harness/registry_test.go"},
	"test_herdr_agent_setup.py":           {"tools/installer/internal/app/herdr_agents_test.go"},
	"test_herdr_bootstrap.py":             {"tools/installer/internal/app/herdr_bootstrap_test.go"},
	"test_orchestration.py":               {"tools/installer/internal/app/orchestration_test.go"},
	"test_pi_bootstrap.py":                {"tools/installer/internal/app/pi_test.go"},
	"test_rex_agent_setup.py":             {"tools/installer/internal/app/rex_agents_test.go"},
	"test_skill_selection.py":             {"tools/installer/internal/app/skill_selection_test.go"},
	"test_worktrunk_bootstrap.py":         {"tools/installer/internal/app/worktrunk_test.go"},
	"test_zsh_bootstrap.py":               {"tools/installer/internal/app/zsh_ssh_test.go"},
}

var goTestFunc = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)

func TestEveryRerunSuiteInstallsFromTheSwitchedRepository(t *testing.T) {
	// A suite that no longer reads the fixture repository would rerun on the fixture again, checking nothing real;
	// each ported file names the suite it came from.
	for suite, files := range realTreeSuites {
		for _, file := range files {
			text := readRepo(t, file)
			if !strings.Contains(text, "ixtureRepo(") {
				t.Errorf("%s: reads no fixture repository", file)
			}
			if !strings.Contains(text, suite) {
				t.Errorf("%s does not name %s", file, suite)
			}
			if !goTestFunc.MatchString(text) {
				t.Errorf("%s has no test", file)
			}
		}
	}
}

func TestTheSuitesHoldOnTheRealTrees(t *testing.T) {
	// Each package once, with the tests of its ported files: its own TestMain and fixture, LOOMATIC_INSTALLER_TREES
	// =checkout.
	byPackage := map[string][]string{}
	for _, files := range realTreeSuites {
		for _, file := range files {
			for _, match := range goTestFunc.FindAllStringSubmatch(readRepo(t, file), -1) {
				byPackage[filepath.Dir(file)] = append(byPackage[filepath.Dir(file)], match[1])
			}
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(byPackage)) {
		tests := byPackage[pkg]
		slices.Sort(tests)
		t.Run(filepath.Base(pkg), func(t *testing.T) {
			command := exec.Command("go", "test", "-count=1", "-run", "^("+strings.Join(slices.Compact(tests), "|")+")$", "./"+pkg)
			command.Dir = repoRoot(t)
			command.Env = goEnviron("LOOMATIC_INSTALLER_TREES=checkout")
			command.WaitDelay = time.Minute
			if output, err := command.CombinedOutput(); err != nil {
				t.Errorf("%s fails on the checkout's trees (%v):\n%s", pkg, err, tail(string(output), 6000))
			}
		})
	}
}

// providePinnedGo puts this machine's Go of installer/mise.toml's pin (the go on PATH, as setup-go and mise put it)
// where the installer resolves it for a home other than the user's (<home>/.local/share/mise/installs/go/<pin>, as
// pr-gate's fixture-home steps do): its builds then run offline from the caller's module cache (gokit keeps GOMODCACHE). A
// machine without a Go of the pin fails the test: the repository's CI and workstations have it.
func providePinnedGo(t testing.TB, home string) {
	t.Helper()
	pin, _ := table(tomlMap(t, "installer/mise.toml"), "tools")["go"].(string)
	command := exec.Command("go", "env", "GOROOT", "GOVERSION")
	command.Env = goEnviron()
	output, err := command.Output()
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if err != nil || len(lines) != 2 || lines[1] != "go"+pin {
		t.Fatalf("this machine has no Go %s (installer/mise.toml) on PATH: %v %q", pin, err, output)
	}
	installs := filepath.Join(home, ".local/share/mise/installs/go")
	if err := os.MkdirAll(installs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(lines[0], filepath.Join(installs, pin)); err != nil {
		t.Fatal(err)
	}
}
