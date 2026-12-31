package repo

// The repository's shell scripts stay in one shfmt format (#659): `shfmt -d` with .editorconfig's options changes none
// of them. zsh files are not covered (.zsh and zsh shebangs), as in the focused checks and shellcheck.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// shellShebang is focused-checks' pattern (tools/helpers/internal/focusedchecks): the shell must be the interpreter
// itself, not a word further along the line.
var shellShebang = regexp.MustCompile(`^#![\t\n\v\f\r ]*(?:/[^\t\n\v\f\r ]*/)?(?:env[\t\n\v\f\r ]+(?:-S[\t\n\v\f\r ]+)?)?(?:[^\t\n\v\f\r ]*/)?(sh|bash|dash|ksh)(?:[\t\n\v\f\r ]|$)`)

// shellScripts is every checkout file that is a shell script by its suffix or its shebang.
func shellScripts(t *testing.T) []string {
	t.Helper()
	var found []string
	for _, name := range gitFiles(t) {
		path := filepath.Join(repoRoot(t), filepath.FromSlash(name))
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		suffix := filepath.Ext(name)
		first, _, _ := strings.Cut(readFile(t, path), "\n")
		if suffix == ".sh" || suffix == ".bash" || suffix == ".ksh" || shellShebang.MatchString(first) {
			found = append(found, name)
		}
	}
	return found
}

func TestShellScriptsAreShfmtFormatted(t *testing.T) {
	checkoutOnly(t)
	shfmt, err := exec.LookPath("shfmt")
	if err != nil {
		if os.Getenv("GITHUB_WORKFLOW") == "pr-gate" {
			t.Fatalf("pr-gate has no shfmt: %v", err)
		}
		// The agent-shell component installs it; pr-gate installs the pin (TestPRGateInstallsThePinnedShfmt).
		t.Skip("shfmt is not installed: the shell format is not checked here")
	}
	scripts := shellScripts(t)
	for _, known := range []string{"installer/sync", "tools/gpu/remote/serve.sh", "tools/helpers/bin/safe-run"} {
		if !slices.Contains(scripts, known) {
			t.Errorf("%s is not listed", known)
		}
	}
	command := exec.Command(shfmt, append([]string{"-d", "--"}, scripts...)...)
	command.Dir = repoRoot(t)
	command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(filepath.Dir(shfmt)))
	if out, err := command.CombinedOutput(); err != nil {
		t.Errorf("shfmt -d: %v (fix: shfmt -w on the listed scripts, no other flags)\n%s", err, out)
	}
}

// pr-gate installs installer/mise.toml's shfmt for its runner's architecture, checked against installer/mise.lock, so
// the test above runs there.
func TestPRGateInstallsThePinnedShfmt(t *testing.T) {
	version, _ := table(tomlMap(t, "installer/mise.toml"), "tools")["aqua:mvdan/sh"].(string)
	if version == "" {
		t.Fatal("installer/mise.toml pins no shfmt")
	}
	locked, _ := table(tomlMap(t, "installer/mise.lock"), "tools")["aqua:mvdan/sh"].([]map[string]any)
	if len(locked) != 1 {
		t.Fatalf("installer/mise.lock: %d shfmt entries", len(locked))
	}
	release := "https://github.com/mvdan/sh/releases/download/v" + version + "/shfmt_v" + version + "_linux_"
	gate := workflow(t, "pr-gate.yml")
	want := []string{`"` + release + `$arch"`, `echo "$sum  $RUNNER_TEMP/shfmt/shfmt" | sha256sum -c -`,
		`"$RUNNER_TEMP/shfmt/shfmt" --version`}
	for _, platform := range []struct{ runner, asset, locked string }{{"X64", "amd64", "linux-x64"}, {"ARM64", "arm64", "linux-arm64"}} {
		entry := table(locked[0], "platforms."+platform.locked)
		checksum, _ := entry["checksum"].(string)
		sum, ok := strings.CutPrefix(checksum, "sha256:")
		if !ok || entry["url"] != release+platform.asset {
			t.Fatalf("installer/mise.lock: no %s sha256 of the pinned shfmt", platform.locked)
		}
		want = append(want, platform.runner+") arch="+platform.asset+" sum="+sum+" ;;")
	}
	for _, text := range want {
		if !strings.Contains(gate, text) {
			t.Errorf("pr-gate lacks %q", text)
		}
	}
}
