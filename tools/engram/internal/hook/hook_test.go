package hook

// tools/engram/tests/test_engram_bootstrap.py's hook tests: the hook against a recording fake CLI, and end to end
// against the real memory CLI over the fake core.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/engram/internal/fakecore"
	"github.com/whirmill/loomatic/tools/engram/internal/memory"
)

// The modes this test binary runs in when a test installs it as a command.
const mode = "AGENT_MEMORY_HOOK_TEST_MODE"

func TestMain(m *testing.M) {
	if variant := os.Getenv(fakecore.Variable); variant != "" {
		os.Exit(fakecore.Main(os.Args[1:]))
	}
	switch os.Getenv(mode) {
	case "fake-cli":
		// The hook re-runs its binary as the memory CLI: --as=loomem first, or this fake refuses (exit 3).
		if len(os.Args) < 2 || os.Args[1] != As {
			os.Exit(3)
		}
		os.Exit(fakeCLI(os.Args[2:]))
	case "real-cli":
		args := os.Args[1:]
		if len(args) > 0 && args[0] == As {
			args = args[1:]
		}
		os.Exit(memory.Main(args, memory.Deps{Prog: "loomem"}))
	}
	os.Exit(gokit.Main(m))
}

// fakeCLI records its arguments, stdin and cwd, then answers like the real CLI (the Python suite's FAKE_CLI).
func fakeCLI(args []string) int {
	stdin, _ := readAll(os.Stdin)
	cwd, _ := os.Getwd()
	line, _ := json.Marshal(map[string]any{"args": args, "stdin": stdin, "cwd": cwd})
	log, err := os.OpenFile(filepath.Join(os.Getenv("HOME"), "cli-calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 1
	}
	log.Write(append(line, '\n'))
	log.Close()
	enabled := os.Getenv("FIXTURE_ENABLED") == "1"
	var reply map[string]any
	if args[0] == "recall" {
		context, set := os.LookupEnv("FIXTURE_CONTEXT")
		if !set {
			context = "Protocol: fixture\n\nDurable notes: fixture"
		}
		reply = map[string]any{"enabled": true, "text": "Durable notes: fixture", "context": context}
		if context == "<missing>" {
			delete(reply, "context")
		}
		if !enabled {
			reply = map[string]any{"enabled": false}
		}
	} else {
		reply = map[string]any{"enabled": enabled, "topic": "sessions/main"}
	}
	data, _ := json.Marshal(reply)
	os.Stdout.Write(append(data, '\n'))
	return 0
}

func readAll(file *os.File) (string, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(file)
	return buffer.String(), err
}

// installCLI makes this test binary ~/.local/bin/loomem, the binary the hook re-runs (Deps.Self), in the given mode.
func installCLI(t *testing.T, home, as string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".local/bin/loomem")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" + mode + "=" + as + " exec '" + self + "' \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// runHook runs the hook (in this process) for harness with payload; its stdout.
func runHook(t *testing.T, home, harness string, payload any, enabled bool, extra ...string) string {
	t.Helper()
	body, ok := payload.(string)
	if !ok {
		data, _ := json.Marshal(payload)
		body = string(data)
	}
	flag := "0"
	if enabled {
		flag = "1"
	}
	environ := gokit.With(gokit.Env(t), append([]string{"HOME=" + home, "FIXTURE_ENABLED=" + flag}, extra...)...)
	var stdout bytes.Buffer
	deps := Deps{Self: filepath.Join(home, ".local/bin/loomem"), Environ: environ, Stdin: strings.NewReader(body),
		Stdout: &stdout}
	if code := Main([]string{harness}, deps); code != 0 {
		t.Fatalf("hook exit %d", code)
	}
	return stdout.String()
}

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("not a JSON object: %q", text)
	}
	return value
}

// test_hook_recall_checkpoint_and_silence
func TestHookRecallCheckpointAndSilence(t *testing.T) {
	home := gokit.Home(t)
	work := filepath.Join(home, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	start := map[string]any{"hook_event_name": "SessionStart", "source": "startup", "cwd": work}
	if out := runHook(t, home, "claude", start, true); out != "" { // CLI not installed
		t.Fatalf("before install: %q", out)
	}
	installCLI(t, home, "fake-cli")
	for _, harness := range []string{"claude", "codex"} {
		output := decode(t, runHook(t, home, harness, start, true))["hookSpecificOutput"].(map[string]any)
		if output["hookEventName"] != "SessionStart" || output["additionalContext"] != "Protocol: fixture\n\nDurable notes: fixture" {
			t.Fatalf("%s: %v", harness, output)
		}
	}
	for _, context := range []string{"<missing>", "", "  \n"} {
		if out := runHook(t, home, "claude", start, true, "FIXTURE_CONTEXT="+context); out != "" {
			t.Fatalf("context %q: %q", context, out)
		}
		if out := runHook(t, home, "antigravity", map[string]any{"workspacePaths": []any{work}}, true,
			"FIXTURE_CONTEXT="+context); out != "{}\n" {
			t.Fatalf("antigravity context %q: %q", context, out)
		}
	}
	if out := runHook(t, home, "claude", start, false); out != "" {
		t.Fatalf("disabled: %q", out)
	}
	// Antigravity: no event name or cwd, an injected system message, and always a JSON object.
	antigravity := map[string]any{"conversationId": "c1", "workspacePaths": []any{work}, "modelName": "fixture"}
	steps := decode(t, runHook(t, home, "antigravity", antigravity, true))["injectSteps"].([]any)
	message := steps[0].(map[string]any)["systemMessage"].(map[string]any)["systemMessage"]
	if message != "Protocol: fixture\n\nDurable notes: fixture" {
		t.Fatalf("antigravity: %v", message)
	}
	for _, silent := range []any{"not json", antigravity} { // unreadable payload, then memory disabled
		if out := runHook(t, home, "antigravity", silent, false); out != "{}\n" {
			t.Fatalf("antigravity silent: %q", out)
		}
	}
	if out := runHook(t, home, "claude", "not json", true); out != "" {
		t.Fatalf("not json: %q", out)
	}
	compact := map[string]any{"hook_event_name": "PostCompact", "trigger": "auto", "cwd": work,
		"compact_summary": "Goal: fixture\nNext steps: verify"}
	if out := runHook(t, home, "claude", compact, true); out != "" {
		t.Fatalf("compact: %q", out)
	}
	calls := readCalls(t, home)
	// The start's source reaches recall; Antigravity names none, so it recalls as a fresh start.
	for _, call := range calls {
		args := call["args"].([]any)
		if args[0] == "recall" && (len(args) != 3 || args[1] != "--source" || args[2] != "startup") {
			t.Fatalf("recall call: %v", args)
		}
	}
	decode(t, runHook(t, home, "codex", map[string]any{"hook_event_name": "SessionStart", "source": "resume", "cwd": work}, true))
	last := readCalls(t, home)
	if args := last[len(last)-1]["args"].([]any); len(args) != 3 || args[2] != "resume" {
		t.Fatalf("resume call: %v", args)
	}
	var checkpoints []string
	for _, call := range calls {
		args := call["args"].([]any)
		if len(args) == 1 && args[0] == "checkpoint" {
			checkpoints = append(checkpoints, call["stdin"].(string))
		}
	}
	if len(checkpoints) != 1 || checkpoints[0] != "Goal: fixture\nNext steps: verify" {
		t.Fatalf("checkpoint calls: %q", checkpoints)
	}
	for _, call := range calls {
		if resolved, _ := filepath.EvalSymlinks(call["cwd"].(string)); resolved != work {
			t.Fatalf("cwd %v, want %s", call["cwd"], work)
		}
	}
}

func readCalls(t *testing.T, home string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "cli-calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var calls []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		calls = append(calls, decode(t, line))
	}
	return calls
}

// test_hook_injects_the_real_cli_context: the hook runs the real memory CLI over the fake core.
func TestHookInjectsTheRealCLIContext(t *testing.T) {
	version, platform, sha, err := memory.Pin()
	if err != nil {
		t.Skip("no pinned core for this platform")
	}
	base := gokit.Home(t)
	home, root, work := filepath.Join(base, "home"), filepath.Join(base, "memory"), filepath.Join(base, "work")
	for _, dir := range []string{home, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	installCLI(t, home, "real-cli")
	self, _ := os.Executable()
	if err := fakecore.Install(root, fakecore.Script(self, "fixture"), version, platform, sha); err != nil {
		t.Fatal(err)
	}
	start := map[string]any{"hook_event_name": "SessionStart", "source": "startup", "cwd": work}
	output := decode(t, runHook(t, home, "claude", start, true, "PI_ENGRAM_HOME="+root))["hookSpecificOutput"].(map[string]any)
	context := output["additionalContext"].(string)
	if context != memory.Protocol+"\n\nNo notes saved yet for this repository." {
		t.Fatalf("context %q", context)
	}
	if !strings.Contains(context, "run `loomem search \"<terms>\"`") || strings.Contains(context, "pi-memory") ||
		strings.Contains(context, "agent-memory") {
		t.Fatalf("protocol %q", context)
	}
	save := exec.Command(filepath.Join(home, ".local/bin/loomem"), "save", "--title", "hook fact", "--topic",
		"hook/fact", "--evidence", "Synthetic request", "--type", "decision", "--confirm")
	save.Dir, save.Env = work, gokit.With(gokit.Env(t), "HOME="+home, "PI_ENGRAM_HOME="+root)
	save.Stdin = strings.NewReader("hook marker")
	if out, err := save.CombinedOutput(); err != nil {
		t.Fatalf("save: %v %s", err, out)
	}
	steps := decode(t, runHook(t, home, "antigravity", map[string]any{"workspacePaths": []any{work}}, true,
		"PI_ENGRAM_HOME="+root))["injectSteps"].([]any)
	message := steps[0].(map[string]any)["systemMessage"].(map[string]any)["systemMessage"].(string)
	if !strings.HasPrefix(message, memory.Protocol+"\n\n") || !strings.Contains(message, "hook fact (project:1") {
		t.Fatalf("message %q", message)
	}
}
