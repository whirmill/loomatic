package app

// test_agent_signer_install.py: the git component installs the agent-aware SSH signer
// (tools/helpers/bin/agent-aware-ssh-sign, a shell command) as an executable copy of its source (#308; the signer's own
// behavior is tested in tools/helpers/internal/scripts/signing_test.go).

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestBootstrapInstallsTheSignerAsAnExecutable(t *testing.T) {
	repo := fixtureRepo(t)
	home := filepath.Join(tempHome(t), "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	installComponents(t, newTestApp(t, repo, home, false, nil), "git")
	installed := filepath.Join(home, ".local/bin/agent-aware-ssh-sign")
	if !bytes.Equal(readFile(t, installed), readFile(t, filepath.Join(repo, "tools/helpers/bin/agent-aware-ssh-sign"))) {
		t.Fatal("the installed signer is not its source")
	}
	if info, err := os.Stat(installed); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("the signer is not executable: %v", err)
	}
}
