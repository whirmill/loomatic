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

var shellShebang = regexp.MustCompile(`^#!.*\b(sh|bash|dash|ksh)\b`)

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

// pr-gate installs installer/mise.toml's shfmt, checked against installer/mise.lock, so the test above runs there.
func TestPRGateInstallsThePinnedShfmt(t *testing.T) {
	version, _ := table(tomlMap(t, "installer/mise.toml"), "tools")["aqua:mvdan/sh"].(string)
	if version == "" {
		t.Fatal("installer/mise.toml pins no shfmt")
	}
	url := "https://github.com/mvdan/sh/releases/download/v" + version + "/shfmt_v" + version + "_linux_amd64"
	lock := readRepo(t, "installer/mise.lock")
	pinned := regexp.MustCompile(`(?m)^\[tools\."aqua:mvdan/sh"\."platforms\.linux-x64"\]\nchecksum = "sha256:([0-9a-f]{64})"\n` +
		`(?:.*\n)*?url = "` + regexp.QuoteMeta(url) + `"$`).FindStringSubmatch(lock)
	if pinned == nil {
		t.Fatal("installer/mise.lock has no linux-x64 checksum of the pinned shfmt")
	}
	gate := workflow(t, "pr-gate.yml")
	for _, text := range []string{url, pinned[1], "sha256sum -c"} {
		if !strings.Contains(gate, text) {
			t.Errorf("pr-gate lacks %q", text)
		}
	}
}
