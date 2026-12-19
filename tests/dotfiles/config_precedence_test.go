package dotfiles

// The port of test_config_precedence.py (#312): portable Git and SSH precedence in isolated fixtures.

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestGitIncludeLast(t *testing.T) {
	git := need(t, "git")[0]
	home := tempRoot(t)
	source := strings.ReplaceAll(readFile(t, repoPath(t, "dotfiles/git/.gitconfig")), "~/.gitconfig.local", filepath.Join(home, ".gitconfig.local"))
	writeFile(t, filepath.Join(home, ".gitconfig"), source, 0o644)
	writeFile(t, filepath.Join(home, ".gitconfig.local"), "[pull]\n  rebase = true\n[init]\n  defaultBranch = fixture\n", 0o644)
	env := gokit.Env(t, "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"))
	for _, check := range [][2]string{{"pull.rebase", "true"}, {"init.defaultbranch", "fixture"}} {
		command := exec.Command(git, "config", "--global", "--includes", "--get", check[0])
		command.Env = env
		output, err := command.Output()
		if got := strings.TrimSpace(string(output)); err != nil || got != check[1] {
			t.Errorf("Git local override failed for %s: %q (%v)", check[0], got, err)
		}
	}
}

func TestSSHIncludePrecedence(t *testing.T) {
	ssh := need(t, "ssh")[0]
	home := tempRoot(t)
	dir := filepath.Join(home, ".ssh")
	writeFile(t, filepath.Join(dir, "config"), strings.ReplaceAll(readFile(t, repoPath(t, "dotfiles/ssh/.ssh/config")), "~/.ssh/", dir+"/"), 0o644)
	writeFile(t, filepath.Join(dir, "config.local"), "Host target\n  User local\n  ServerAliveInterval 11\nHost local-only\n  User local-only\n", 0o644)
	// A ~/.ssh/config.macos an earlier install included is no longer read; config.local's last Host block does not
	// leak into the portable defaults.
	writeFile(t, filepath.Join(dir, "config.macos"), "Host target other\n  User macos\n  ServerAliveInterval 33\n", 0o644)
	for _, check := range [][3]string{{"target", "local", "11"}, {"other", "", "60"}, {"plain", "", "60"}, {"local-only", "local-only", "60"}} {
		command := exec.Command(ssh, "-G", "-F", filepath.Join(dir, "config"), check[0])
		command.Env = gokit.Env(t, "HOME="+home)
		output, err := command.Output()
		if err != nil {
			t.Fatalf("ssh -G %s: %v", check[0], err)
		}
		values := map[string]string{}
		for _, line := range strings.Split(string(output), "\n") {
			if key, value, ok := strings.Cut(line, " "); ok {
				values[key] = value
			}
		}
		if values["serveraliveinterval"] != check[2] {
			t.Errorf("SSH precedence failed for %s: %s", check[0], values["serveraliveinterval"])
		}
		if check[1] != "" && values["user"] != check[1] || check[1] == "" && slices.Contains([]string{"local", "local-only", "macos"}, values["user"]) {
			t.Errorf("SSH Host scope leaked for %s: %s", check[0], values["user"])
		}
	}
}
