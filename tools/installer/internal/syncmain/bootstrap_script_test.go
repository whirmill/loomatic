package syncmain

// installer/bootstrap's path for every profile but access-only (#311): mise (Homebrew on macOS), the pinned Go, then
// installer/sync install. Its flags are read before anything changes on the machine (#331 review H3): a checkout of
// the script, installer/mise.toml and a recording installer/sync, with a recording brew and mise on PATH.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

type bootstrapMachine struct {
	checkout, home, log string
	env                 []string
}

const fakeMise = `#!/bin/sh
printf 'mise %s | cwd=%s ceiling=%s global=%s config_file=%s locked=%s\n' "$*" "$(pwd -P)" "$MISE_CEILING_PATHS" \
	"$MISE_GLOBAL_CONFIG_FILE" "${MISE_CONFIG_FILE-unset}" "$MISE_LOCKED" >>"$LOG"
version=$(sed -n 's/^go = "\(.*\)"$/\1/p' "$MISE_GLOBAL_CONFIG_FILE")
mkdir -p "$MISE_DATA_DIR/installs/go/$version/bin"
printf '#!/bin/sh\n' >"$MISE_DATA_DIR/installs/go/$version/bin/go"
chmod +x "$MISE_DATA_DIR/installs/go/$version/bin/go"
`

// newBootstrapMachine is such a checkout and home; withMise puts mise on PATH, else a brew that installs it there.
func newBootstrapMachine(t *testing.T, withMise bool) bootstrapMachine {
	t.Helper()
	base := t.TempDir()
	checkout, home, bin := filepath.Join(base, "checkout"), filepath.Join(base, "home"), filepath.Join(base, "bin")
	log := filepath.Join(base, "log")
	for _, directory := range []string{filepath.Join(checkout, "installer"), home, bin} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"installer/bootstrap", "installer/mise.toml"} {
		data, err := os.ReadFile(gokit.RepoPath(t, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(checkout, "installer/sync"): "#!/bin/sh\nprintf 'sync %s\\n' \"$*\" >>\"$LOG\"\n",
		filepath.Join(base, "mise"):               fakeMise,
		filepath.Join(bin, "brew"): "#!/bin/sh\nprintf 'brew %s | ask=%s\\n' \"$*\" \"${HOMEBREW_NO_ASK-unset}\" >>\"$LOG\"\n" +
			"cp \"$MISE_SOURCE\" \"$BIN/mise\"\n",
	}
	if withMise {
		files[filepath.Join(bin, "mise")] = fakeMise
		delete(files, filepath.Join(bin, "brew"))
	}
	for path, text := range files {
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPath(bin), "LOG="+log, "BIN="+bin,
		"MISE_SOURCE="+filepath.Join(base, "mise"), "MISE_DATA_DIR="+filepath.Join(home, "mise"),
		"MISE_CONFIG_FILE="+filepath.Join(base, "user-mise.toml"))
	return bootstrapMachine{checkout, home, log, env}
}

func (m bootstrapMachine) run(t *testing.T, args ...string) (syncResult, string) {
	t.Helper()
	result := shellInstall(t, m.checkout, m.env, args...)
	data, err := os.ReadFile(m.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_ = os.Remove(m.log)
	return result, string(data)
}

func TestBootstrapReadsItsFlagsBeforeChangingTheMachine(t *testing.T) {
	m := newBootstrapMachine(t, false)
	for _, args := range [][]string{{"--help"}, {"install", "--help"}, {"-h"}, {"install", "--yes", "--he"}} {
		result, log := m.run(t, args...)
		if result.code != 0 || !strings.Contains(result.stdout, "usage: installer/bootstrap") || log != "" {
			t.Fatalf("%q: %d\n%s%s\nran: %s", args, result.code, result.stdout, result.stderr, log)
		}
	}
	for _, args := range [][]string{{"install", "--yes", "--dry-run"}, {"--dr"}} {
		result, log := m.run(t, args...)
		if result.code != 0 || !strings.Contains(result.stdout, "Would install the pinned Go") || log != "" {
			t.Fatalf("%q: %d\n%s%s\nran: %s", args, result.code, result.stdout, result.stderr, log)
		}
	}
	for _, args := range [][]string{{"install", "--yes", "--skip-dependency-install"}, {"--yes", "--skip-dep"}} {
		result, log := m.run(t, args...)
		if result.code != 69 || !strings.Contains(result.stderr, "--skip-dependency-install installs nothing") ||
			log != "" {
			t.Fatalf("%q: %d\n%s%s\nran: %s", args, result.code, result.stdout, result.stderr, log)
		}
	}
	if entries, _ := os.ReadDir(m.home); len(entries) != 0 {
		t.Fatalf("the home changed: %v", entries)
	}
}

// The full path: Homebrew's mise without a prompt (macOS), the pinned Go with mise in a resolved scratch directory
// and none of the user's mise configuration, then installer/sync install with the same flags.
func TestBootstrapInstallsMiseAndThePinnedGoThenRunsTheInstall(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Homebrew installs mise on macOS only")
	}
	m := newBootstrapMachine(t, false)
	checkout, err := filepath.EvalSymlinks(m.checkout) // the script finds itself resolved
	if err != nil {
		t.Fatal(err)
	}
	result, log := m.run(t, "install", "--yes", "--components", "zsh")
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if result.code != 0 || len(lines) != 3 || lines[0] != "brew install mise | ask=1" ||
		!strings.HasPrefix(lines[1], "mise install --locked go | cwd=") ||
		!strings.Contains(lines[1], " config_file=unset locked=1") ||
		!strings.Contains(lines[1], " global="+filepath.Join(checkout, "installer/mise.toml")+" ") ||
		lines[2] != "sync install --yes --components zsh" {
		t.Fatalf("%d\n%s%s\nran:\n%s", result.code, result.stdout, result.stderr, log)
	}
	// The ceiling is the scratch directory as resolved (macOS's /var is a link), the one mise runs below.
	fields := strings.Fields(lines[1])
	var cwd, ceiling string
	for _, field := range fields {
		if value, ok := strings.CutPrefix(field, "cwd="); ok {
			cwd = value
		}
		if value, ok := strings.CutPrefix(field, "ceiling="); ok {
			ceiling = value
		}
	}
	if cwd != filepath.Join(ceiling, "work") {
		t.Fatalf("mise ran in %s below the ceiling %s", cwd, ceiling)
	}
}

// With mise and the pinned Go there, --dry-run and --skip-dependency-install go to installer/sync install unchanged.
func TestBootstrapWithItsDependenciesHandsEveryFlagToTheInstall(t *testing.T) {
	m := newBootstrapMachine(t, true)
	if result, log := m.run(t, "--yes"); result.code != 0 || !strings.HasPrefix(log, "mise install --locked go") {
		t.Fatalf("the pinned Go: %d\n%s\nran: %s", result.code, result.stderr, log)
	}
	for _, args := range [][]string{{"--yes", "--dry-run"}, {"install", "--yes", "--skip-dependency-install"}} {
		result, log := m.run(t, args...)
		want := "sync install " + strings.Join(args[len(args)-2:], " ") + "\n"
		if result.code != 0 || log != want {
			t.Fatalf("%q: %d\n%s\nran: %q, want %q", args, result.code, result.stderr, log, want)
		}
	}
}

// --profile takes the next argument as its value, never as a flag: one that looks like a flag (or none) is argparse's
// usage error, before anything changes; a profile's value read, the flags after it still are (#331 re-review N5).
func TestBootstrapReadsTheProfilesValueNeverAsAFlag(t *testing.T) {
	m := newBootstrapMachine(t, false)
	for _, args := range [][]string{{"--profile", "--dry-run"}, {"install", "--profile", "--help"},
		{"--yes", "--profile", "-h"}, {"--yes", "--profile"}} {
		result, log := m.run(t, args...)
		if result.code != 2 || result.stderr != "bootstrap error: argument --profile: expected one argument\n" ||
			result.stdout != "" || log != "" {
			t.Fatalf("%q: %d\n%s%s\nran: %s", args, result.code, result.stdout, result.stderr, log)
		}
	}
	result, log := m.run(t, "--profile", "full", "--dry-run")
	if result.code != 0 || !strings.Contains(result.stdout, "Would install the pinned Go") || log != "" {
		t.Fatalf("--profile full --dry-run: %d\n%s%s\nran: %s", result.code, result.stdout, result.stderr, log)
	}
	if entries, _ := os.ReadDir(m.home); len(entries) != 0 {
		t.Fatalf("the home changed: %v", entries)
	}
}
