package main

// The installed command: test_pi_engram_memory.py's test_portable_copy_and_no_credentials_forwarded, its copy half.
// The test binary, copied outside the checkout, runs as agent-memory (AGENT_MEMORY_TEST_MAIN set) or as the fake core.

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/engram/internal/fakecore"
	"github.com/whirmill/loomatic/tools/engram/internal/memory"
)

const asMain = "AGENT_MEMORY_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(fakecore.Variable) != "" {
		os.Exit(fakecore.Main(os.Args[1:]))
	}
	if os.Getenv(asMain) == "1" {
		main()
	}
	os.Exit(gokit.Main(m))
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	source, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	target, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if _, err := io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
}

// test_portable_copy_and_no_credentials_forwarded: the CLI runs from a copy outside the checkout and forwards no
// foreign Engram endpoint or credential (the fake core asserts it).
func TestPortableCopyAndNoCredentialsForwarded(t *testing.T) {
	version, platform, sha, err := memory.Pin()
	if err != nil {
		t.Skip("no pinned core for this platform")
	}
	base := gokit.Home(t)
	root, repo := filepath.Join(base, "memory"), filepath.Join(base, "repo-a")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	self, _ := os.Executable()
	installed := filepath.Join(base, "outside-checkout/agent-memory")
	copyFile(t, self, installed)
	if err := fakecore.Install(root, fakecore.Script(installed, "fixture"), version, platform, sha); err != nil {
		t.Fatal(err)
	}
	run := func(stdin string, extra []string, args ...string) map[string]any {
		t.Helper()
		command := exec.Command(installed, args...)
		command.Dir = repo
		command.Env = gokit.With(gokit.Env(t), append([]string{asMain + "=1", "PI_ENGRAM_HOME=" + root, "PI_ENGRAM_SYNC=manual"},
			extra...)...)
		command.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, stderr.String())
		}
		var value map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &value); err != nil {
			t.Fatalf("%q: %q", args, stdout.String())
		}
		return value
	}
	run("", nil, "enable", "--confirm")
	foreign := []string{"ENGRAM_URL=https://foreign.invalid", "OPENAI_API_KEY=never-forward-987", "ENGRAM_CLOUD_AUTOSYNC=1"} // gitleaks:allow (synthetic test value)
	saved := run("project-only marker", foreign, "save", "--title", "project fact", "--topic", "fixture/topic", "--evidence",
		"Explicit synthetic user request", "--type", "decision", "--confirm")
	if saved["ref"] != "project:1" {
		t.Fatalf("save: %v", saved)
	}
	if context, _ := json.Marshal(run("", foreign, "context")); !strings.Contains(string(context), "project-only marker") {
		t.Fatalf("context: %v", context)
	}
	if _, err := os.Stat(filepath.Join(root, "personal")); err == nil {
		t.Fatal("the personal store was created")
	}
}
