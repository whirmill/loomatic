package syncmain

// Go readiness for an optional skill's installed harnesses (#311, from PR #320's re-review): the configuration-only
// install decides it inside the install lock and after the doctor preflight, only for a component that binds a newly
// enabled optional skill when an installed harness would be pulled in. A run that fails its preflight, or cannot take
// the lock, asks nothing (no readiness line, no module-cache check); where the Python decides it before both.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
)

// notReady is the line Go readiness logs for discord on a home without the pinned Go.
const notReady = "Configuration only: discord not synced: its Go commands build with the pinned Go"

// readinessHome is a home with Claude's contract installed (a harness an optional skill reaches), no pinned Go, and
// the environment a configuration-only install of discord runs with there.
func readinessHome(t *testing.T) (string, []string) {
	t.Helper()
	home := gokit.Home(t)
	contract := filepath.Join(home, ".claude/CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(contract), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contract, []byte("# contract\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return home, gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPath(), "LOOMATIC_REX_AGENT_SETUP=0",
		"LOOMATIC_HERDR_AGENT_SETUP=0", paths.KnobName(app.LockTimeoutKnob)+"=0.2")
}

func installDiscord(t *testing.T, home string, env []string) syncResult {
	t.Helper()
	return runSync(t, fixtureRepo(t), env, "install", "--yes", "--skip-dependency-install", "--home", home, "--components",
		"discord")
}

func TestGoReadinessForASkillsHarnessesIsDecidedInTheInstall(t *testing.T) {
	home, env := readinessHome(t)
	result := installDiscord(t, home, env)
	if result.code != 0 || !strings.Contains(result.stdout, notReady) || strings.Contains(result.stdout, "also syncing claude") {
		t.Fatalf("exit %d: discord's readiness not decided, or Claude pulled in for a skill it does not bring\n%s%s",
			result.code, result.stdout, result.stderr)
	}
}

func TestGoReadinessIsNotAskedBeforeTheDoctorPreflight(t *testing.T) {
	home, env := readinessHome(t)
	// A doctor issue: discord's Go command package holds no Go file.
	repo, err := fixture.CopyFixtureRepo(filepath.Join(t.TempDir(), "repo"))
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := filepath.Glob(filepath.Join(repo, "tools/discord/cmd/discord-bot/*.go"))
	if len(sources) == 0 {
		t.Fatal("the fixture has no discord-bot sources")
	}
	for _, source := range sources {
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
	}
	result := runSync(t, repo, env, "install", "--yes", "--skip-dependency-install", "--home", home, "--components",
		"discord")
	if result.code == 0 || !strings.Contains(result.stderr, "Bootstrap preflight failed") {
		t.Fatalf("exit %d: the preflight did not fail\n%s%s", result.code, result.stdout, result.stderr)
	}
	if strings.Contains(result.stdout, notReady) {
		t.Errorf("Go readiness was decided before the doctor preflight failed:\n%s", result.stdout)
	}
}

func TestGoReadinessIsNotAskedOutsideTheInstallLock(t *testing.T) {
	home, env := readinessHome(t)
	lock, err := app.AcquireInstallLock(home, func(string) {}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	result := installDiscord(t, home, env)
	if result.code == 0 {
		t.Fatalf("the install ran while another held its lock\n%s%s", result.stdout, result.stderr)
	}
	if strings.Contains(result.stdout, notReady) {
		t.Errorf("Go readiness was decided outside the install lock:\n%s%s", result.stdout, result.stderr)
	}
}

// A configuration-only run validates no package list, whichever path reaches its preflight (#311, PR #321's
// re-review): with an installed harness the preflight runs before Go readiness, and a broken package list (the
// Brewfile missing) still does not fail it.
func TestAConfigurationOnlyRunWithAnInstalledHarnessValidatesNoPackageList(t *testing.T) {
	home, env := readinessHome(t)
	raw, err := os.MkdirTemp("", "config-only-package-lists-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	// A private fixture repository: its Brewfile is removed.
	repo, err := fixture.CopyFixtureRepo(filepath.Join(root, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "installer/Brewfile")); err != nil {
		t.Fatal(err)
	}
	result := runSync(t, repo, env, "install", "--yes", "--skip-dependency-install", "--home", home, "--components",
		"discord")
	if result.code != 0 || strings.Contains(result.stderr, "Bootstrap preflight failed") ||
		!strings.Contains(result.stdout, notReady) {
		t.Fatalf("exit %d: the configuration-only run validated the package lists\n%s%s", result.code, result.stdout,
			result.stderr)
	}
}
