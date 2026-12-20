package main

// The installed command: test_pi_engram_memory.py's test_portable_copy_and_no_credentials_forwarded, its copy half,
// and its names (#334).
// The test binary, copied outside the checkout, runs as loomem (AGENT_MEMORY_TEST_MAIN set) or as the fake core.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	installed := filepath.Join(base, "outside-checkout/loomem")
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
	// #334: the hook re-runs this binary as the memory CLI and injects its recall.
	payload, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "source": "startup", "cwd": repo})
	for _, argv := range [][]string{{"loomem", "hook", "claude"}} {
		command := exec.Command(filepath.Join(filepath.Dir(installed), argv[0]), argv[1:]...)
		command.Dir = repo
		command.Env = gokit.With(gokit.Env(t), asMain+"=1", "PI_ENGRAM_HOME="+root, "PI_ENGRAM_SYNC=manual")
		command.Stdin = bytes.NewReader(payload)
		out, err := command.Output()
		var reply map[string]map[string]any
		if err != nil || json.Unmarshal(out, &reply) != nil ||
			!strings.Contains(fmt.Sprint(reply["hookSpecificOutput"]["additionalContext"]), "project fact") {
			t.Fatalf("%q: %v %q", argv, err, out)
		}
	}
}

// #334: loomem runs the memory CLI as loomem, or as a first --as=loomem, and `loomem hook <harness>` the hook
// (Antigravity's always answers a JSON object); any other name is refused, the former names agent-memory, pi-memory
// and agent-memory-hook included (links an earlier sync left: no longer installed since v0.4.0).
func TestLoomemRunsTheCommandItsNameSays(t *testing.T) {
	self, _ := os.Executable()
	bin := filepath.Join(gokit.Home(t), "bin")
	copyFile(t, self, filepath.Join(bin, "loomem"))
	for _, name := range []string{"agent-memory", "pi-memory", "agent-memory-hook", "memory"} {
		if err := os.Symlink("loomem", filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) (int, string, string) {
		t.Helper()
		command := exec.Command(filepath.Join(bin, name), args...)
		command.Env = gokit.With(gokit.Env(t), asMain+"=1", "PI_ENGRAM_HOME="+filepath.Join(bin, "absent"))
		command.Stdin = strings.NewReader("not json")
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return code, stdout.String(), stderr.String()
	}
	if code, stdout, _ := run("loomem", "--help"); code != 0 || !strings.HasPrefix(stdout, "usage: loomem ") {
		t.Errorf("loomem --help: %d %q", code, stdout)
	}
	if code, stdout, _ := run("memory", "--as=loomem", "--help"); code != 0 || !strings.HasPrefix(stdout, "usage: loomem ") {
		t.Errorf("--as=loomem --help: %d %q", code, stdout)
	}
	for _, argv := range [][]string{{"loomem", "hook", "antigravity"}, {"memory", "--as=loomem", "hook", "antigravity"}} {
		if code, stdout, _ := run(argv[0], argv[1:]...); code != 0 || stdout != "{}\n" {
			t.Errorf("%q: %d %q", argv, code, stdout)
		}
	}
	for _, argv := range [][]string{{"agent-memory", "--help"}, {"pi-memory", "--help"}, {"agent-memory-hook", "claude"},
		{"agent-memory", "hook", "antigravity"}, {"loomem", "--as=pi-memory", "--help"},
		{"loomem", "--as=agent-memory-hook", "antigravity"}} {
		name := argv[0]
		if strings.HasPrefix(argv[1], "--as=") {
			name = strings.TrimPrefix(argv[1], "--as=")
		}
		if code, stdout, stderr := run(argv[0], argv[1:]...); code != 2 || stdout != "" ||
			stderr != "loomem: unknown command name \""+name+"\" (expected loomem)\n" {
			t.Errorf("%q: %d %q %q", argv, code, stdout, stderr)
		}
	}
	if code, stdout, _ := run("loomem", "hook", "claude"); code != 0 || stdout != "" {
		t.Errorf("hook claude: %d %q", code, stdout)
	}
	if code, _, stderr := run("memory", "status"); code != 2 || !strings.Contains(stderr, `unknown command name "memory"`) {
		t.Errorf("memory: %d %q", code, stderr)
	}
}

// #334: the memory CLI's background sync re-runs this binary with --as=loomem first, so it runs the memory CLI
// whatever name the binary or its link has.
func TestTheBackgroundSyncReRunsLoomemByItsInternalName(t *testing.T) {
	for _, name := range []string{"loomem"} {
		deps := memoryDeps(name)
		if deps.Prog != name || deps.Executable == "" || !slices.Equal(deps.ExecutableArgs, []string{"--as=loomem"}) {
			t.Errorf("%s: %+v", name, deps)
		}
	}
}
