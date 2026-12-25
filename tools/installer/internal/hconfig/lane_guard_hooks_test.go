package hconfig_test

// The lane guard's hook commands (#478), run end to end under sh with a loomux spy: in a delegated lane each
// harness's command (Claude Code's bg-guard, Codex's and Antigravity's lane guard) hands every destructive git form
// and every `&` to `loomux --as=bg-guard [<harness>]`, and refuses them when loomux is not installed (it fails
// closed); outside a lane Codex's and Antigravity's return at once, and Claude Code's root prefilter is unchanged.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
)

const laneSpy = `#!/bin/sh
cat > "$0.stdin"
printf '%s\n' "$*" >> "$0.log"
printf 'LOOMUX-ANSWER\n'
exit 0
`

// laneForms are one command per destructive git form, plus a backgrounding `&`.
var laneForms = []string{"git reset --hard", "git checkout -- a.go", "git restore a.go", "git clean -fd",
	"git stash drop", "git branch -D x", "git push --force", "git push --force-with-lease", "npm run dev &"}

var laneEnv = []string{"LOOMATIC_LANE=lane-a", "LOOMATIC_LANE_GENERATION=g1", "REX_BLOCK=block:lane"}

// guardHook is one harness's hook command, the argv it gives loomux, its payload for a command and its neutral
// answer.
type guardHook struct {
	harness, command, argv, pass string
	payload                      func(string) string
}

func guardHooks(t *testing.T, home string) []guardHook {
	jsonOf := func(value any) string {
		data, _ := json.Marshal(value)
		return string(data)
	}
	bash := func(command string) string {
		return jsonOf(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}})
	}
	return []guardHook{
		{"claude", must(hconfig.BgGuardCommand(home)), "--as=bg-guard", "", bash},
		{"codex", must(hconfig.LaneGuardCommand(home, "codex")), "--as=bg-guard codex", "", bash},
		{"agy", must(hconfig.LaneGuardCommand(home, "agy")), "--as=bg-guard agy", hconfig.AgyPass + "\n",
			func(command string) string {
				// agy's Go encoder escapes & < > as \u0026 \u003c \u003e.
				text := jsonOf(map[string]any{"toolCall": map[string]any{"name": "run_command", "args": map[string]any{
					"CommandLine": command}}})
				return strings.NewReplacer("&", `\u0026`, "<", `\u003c`, ">", `\u003e`).Replace(text)
			}},
	}
}

func spyHome(t *testing.T) (string, string) {
	home, err := os.MkdirTemp("", "lane-guard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if home, err = filepath.EvalSymlinks(home); err != nil || os.Chmod(home, 0o700) != nil {
		t.Fatal(err)
	}
	loomux := filepath.Join(home, hconfig.Loomux)
	executable(t, loomux, laneSpy)
	return home, loomux
}

func TestInALaneEachHarnessHookHandsEachFormToTheGuard(t *testing.T) {
	home, loomux := spyHome(t)
	for _, hook := range guardHooks(t, home) {
		for _, form := range laneForms {
			os.Remove(loomux + ".log")
			payload := hook.payload(form)
			code, stdout, stderr := runGuard(t, hook.command, payload, laneEnv...)
			args, _ := os.ReadFile(loomux + ".log")
			stdin, _ := os.ReadFile(loomux + ".stdin")
			if code != 0 || stderr != "" || stdout != "LOOMUX-ANSWER\n" || string(args) != hook.argv+"\n" ||
				strings.TrimSpace(string(stdin)) != payload {
				t.Errorf("%s %q: exit %d stdout %q stderr %q argv %q stdin %q", hook.harness, form, code, stdout,
					stderr, args, stdin)
			}
		}
		// A payload with neither git nor `&` (nor, for Claude Code, a root candidate) spawns nothing.
		os.Remove(loomux + ".log")
		code, stdout, stderr := runGuard(t, hook.command, hook.payload("ls -la"), laneEnv...)
		if _, err := os.Stat(loomux + ".log"); err == nil || code != 0 || stderr != "" || stdout != hook.pass {
			t.Errorf("%s ls: exit %d stdout %q stderr %q spawned %v", hook.harness, code, stdout, stderr, err == nil)
		}
		// The user's switch turns it off.
		code, stdout, _ = runGuard(t, hook.command, hook.payload("git reset --hard"),
			append(laneEnv, "LOOMUX_BG_GUARD=0")...)
		if _, err := os.Stat(loomux + ".log"); err == nil || code != 0 || stdout != hook.pass {
			t.Errorf("%s switched off: exit %d stdout %q spawned %v", hook.harness, code, stdout, err == nil)
		}
	}
}

func TestOutsideALaneTheLaneGuardSpawnsNothing(t *testing.T) {
	home, loomux := spyHome(t)
	for _, hook := range guardHooks(t, home) {
		for _, form := range laneForms {
			os.Remove(loomux + ".log")
			code, stdout, stderr := runGuard(t, hook.command, hook.payload(form), "REX_BLOCK=block:root")
			if _, err := os.Stat(loomux + ".log"); err == nil || code != 0 || stderr != "" || stdout != hook.pass {
				t.Errorf("root %s %q: exit %d stdout %q stderr %q spawned %v", hook.harness, form, code, stdout,
					stderr, err == nil)
			}
		}
	}
}

func TestInALaneWithoutLoomuxEachHarnessHookRefusesAForm(t *testing.T) {
	home, loomux := spyHome(t)
	os.Remove(loomux)
	for _, hook := range guardHooks(t, home) {
		for _, form := range laneForms {
			code, stdout, stderr := runGuard(t, hook.command, hook.payload(form), laneEnv...)
			var answer struct {
				Decision, Reason string
				Specific         struct {
					Event    string `json:"hookEventName"`
					Decision string `json:"permissionDecision"`
					Reason   string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &answer) != nil {
				t.Fatalf("%s %q: exit %d stdout %q stderr %q", hook.harness, form, code, stdout, stderr)
			}
			reason, decision := answer.Specific.Reason, answer.Specific.Decision
			if hook.harness == "agy" {
				reason, decision = answer.Reason, answer.Decision
			} else if answer.Specific.Event != "PreToolUse" {
				t.Errorf("%s %q: event %q", hook.harness, form, answer.Specific.Event)
			}
			if decision != "deny" || !strings.Contains(reason, "lane guard") || !strings.Contains(reason, loomux) {
				t.Errorf("%s %q: %q %q", hook.harness, form, decision, reason)
			}
		}
		// Anything else still runs.
		if code, stdout, _ := runGuard(t, hook.command, hook.payload("ls -la"), laneEnv...); code != 0 ||
			stdout != hook.pass {
			t.Errorf("%s ls without loomux: exit %d stdout %q", hook.harness, code, stdout)
		}
	}
	// The root keeps failing open without the binary.
	claude := guardHooks(t, home)[0]
	background := `{"tool_name":"Bash","tool_input":{"command":"make &","run_in_background":true}}`
	if code, stdout, stderr := runGuard(t, claude.command, background, "REX_BLOCK=block:root"); code != 0 ||
		stdout != "" || stderr != "" {
		t.Errorf("root without loomux: exit %d stdout %q stderr %q", code, stdout, stderr)
	}
}

// guardShells are the shells the hook commands are run under: /bin/sh (dash on Debian and Ubuntu, bash on Arch, bash
// or zsh on macOS) and each of dash, ash, bash, zsh and busybox's sh found in the system directories.
func guardShells() [][]string {
	shells := [][]string{{"/bin/sh"}}
	for _, name := range []string{"dash", "ash", "bash", "zsh", "busybox"} {
		for _, dir := range gokit.SystemDirs {
			if path := filepath.Join(dir, name); executableFile(path) {
				shell := []string{path}
				if name == "busybox" {
					shell = append(shell, "sh")
				}
				shells = append(shells, shell)
				break
			}
		}
	}
	return shells
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// #478 review S3: a loomux that runs but exits non-zero (a crash, a signal, a binary that cannot run) is a denial for
// every harness, and so is an empty answer for Antigravity, whose hook must always answer; for Claude Code and Codex
// an empty answer with exit 0 is loomux's allow, and an answer with exit 0 is passed through. On every shell the hook
// adds nothing to stderr (dash and ash print a "Killed" job notice for a pipeline killed by a signal: promotion #515's
// CI), loomux's own stderr still reaches it, and loomux gets no stray fd 3 (the hook's stderr copy).
func TestInALaneAFailingLoomuxIsADenial(t *testing.T) {
	home, loomux := spyHome(t)
	// Every spy first reports an open fd 3 on its stderr, which every case below then rejects.
	const spyStart = "#!/bin/sh\nif { true >&3; } 2>/dev/null; then printf 'FD3-OPEN\\n' >&2; fi\ncat >/dev/null\n"
	const errorLine, answer = "printf 'LOOMUX-ERROR\\n' >&2\n", "printf 'LOOMUX-ANSWER\\n'\n"
	cases := []struct {
		name, spy, stderr string
		answered          bool // exit 0: the answer (LOOMUX-ANSWER, or none) goes through, else a denial
		empty             bool // exit 0 with no answer: Claude Code's and Codex's allow, Antigravity's denial
	}{
		{name: "exit 1, silent", spy: "exit 1\n"},
		{name: "killed", spy: "kill -9 $$\n"},
		{name: "exit 2 with an allow", spy: "printf '{\"decision\":\"ask\"}\\n'\nexit 2\n"},
		{name: "exit 1, stderr", spy: errorLine + "exit 1\n", stderr: "LOOMUX-ERROR\n"},
		{name: "stderr, killed", spy: errorLine + "kill -9 $$\n", stderr: "LOOMUX-ERROR\n"},
		{name: "silent, exit 0", spy: "exit 0\n", empty: true},
		{name: "answer, exit 0", spy: answer + "exit 0\n", answered: true},
		{name: "answer and stderr, exit 0", spy: errorLine + answer + "exit 0\n", stderr: "LOOMUX-ERROR\n",
			answered: true},
	}
	for _, shell := range guardShells() {
		for _, c := range cases {
			executable(t, loomux, spyStart+c.spy)
			for _, hook := range guardHooks(t, home) {
				code, stdout, stderr := runGuardIn(t, shell, hook.command, hook.payload("git reset --hard"), laneEnv...)
				denied := strings.Contains(stdout, `"deny"`) && strings.Contains(stdout, "gave no answer")
				ok := denied
				switch {
				case c.answered:
					ok = stdout == "LOOMUX-ANSWER\n"
				case c.empty && hook.harness != "agy":
					ok = stdout == ""
				}
				if code != 0 || stderr != c.stderr || !ok {
					t.Errorf("%v, %s, %s: exit %d stdout %q stderr %q", shell, c.name, hook.harness, code, stdout, stderr)
				}
			}
		}
	}
}
