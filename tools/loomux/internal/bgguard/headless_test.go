package bgguard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// #370: a harness run non-interactively is no delegation; each form the harnesses' --help names is denied, directly,
// through wrappers and runners, nested or in a -c string; interactive starts, help, version, login or auth
// subcommands and the words in another command's arguments are allowed.
func TestHeadlessFindsEachHarnessNonInteractiveRun(t *testing.T) {
	for command, want := range map[string]string{
		// each harness's non-interactive forms (codex, claude, agy and pi --help)
		"codex exec 'review the diff'":                             "codex exec",
		"codex e hello":                                            "codex e",
		"codex review --base main":                                 "codex review",
		"codex -m gpt-5 -s read-only exec x":                       "codex exec",
		"codex -c model=o3 --enable foo exec x":                    "codex exec",
		"/opt/bin/codex --sandbox read-only exec \"$(cat brief)\"": "codex exec",
		"claude -p 'review this'":                                  "claude -p",
		"claude --print --model opus x":                            "claude --print",
		"claude --model opus -p \"$PROMPT\"":                       "claude -p",
		"claude --bg 'fix it'":                                     "claude --bg",
		"claude --background x":                                    "claude --background",
		"claude -cp more":                                          "claude -cp",
		"echo hi | claude -p":                                      "claude -p",
		"agy -p 'review'":                                          "agy -p",
		"agy --print x":                                            "agy --print",
		"agy --prompt x":                                           "agy --prompt",
		"agy -print=true x":                                        "agy -print=true",
		"agy --model gemini --print x":                             "agy --print",
		"pi -p 'List all .ts files'":                               "pi -p",
		"pi --print -- '- a dash'":                                 "pi --print",
		"pi --mode json x":                                         "pi --mode json",
		"pi --mode=rpc":                                            "pi --mode=rpc",
		// through env, command, exec and the wrappers
		"FOO=1 codex exec x":                      "codex exec",
		"env -u X FOO=1 codex exec x":             "codex exec",
		"env -S 'codex exec' x":                   "codex exec",
		"command codex exec x":                    "codex exec",
		"exec claude -p x":                        "claude -p",
		"nohup codex exec x":                      "codex exec",
		"nice -n 10 claude -p x":                  "claude -p",
		"timeout 600 codex exec x":                "codex exec",
		"timeout -k 5 --foreground 10m pi -p x":   "pi -p",
		"time codex exec x":                       "codex exec",
		"time -p codex exec x":                    "codex exec",
		"! codex exec x":                          "codex exec",
		"lane-heavy codex exec x":                 "codex exec",
		"lane-heavy --wait-min 5 -- claude -p x":  "claude -p",
		"loomux-job run review-1 -- codex exec x": "codex exec",
		"loomux-job run r --cwd /w -- env A=1 codex exec --sandbox read-only 'x'": "codex exec",
		"loomux-service start r --cwd /w -- pi --mode rpc":                        "pi --mode rpc",
		"timeout 900 lane-heavy nohup codex e x":                                  "codex e",
		// chained, nested, in a -c string
		"cd /w && codex exec x":                "codex exec",
		"make; claude -p x":                    "claude -p",
		"make\ncodex exec x":                   "codex exec",
		"(cd /w; codex exec x)":                "codex exec",
		"{ codex exec x; }":                    "codex exec",
		"if true; then claude -p x; fi":        "claude -p",
		"out=$(codex exec x)":                  "codex exec",
		"echo \"$(claude -p 'hi')\"":           "claude -p",
		"echo `agy -p hi`":                     "agy -p",
		"diff <(codex exec a) b":               "codex exec",
		"bash -c 'codex exec x'":               "codex exec",
		"bash -lc \"claude -p hi\"":            "claude -p",
		"sh -c 'cd /w && pi -p x'":             "pi -p",
		"zsh -o pipefail -c 'agy --print x'":   "agy --print",
		"cat <<EOF\nnotes\nEOF\ncodex exec x":  "codex exec",
		"codex exec - <<'EOF'\nreview it\nEOF": "codex exec",
		"c\\odex exec x":                       "codex exec",
		"'codex' exec x":                       "codex exec",
		// #370 review: an env assignment's expanded value is no command word; an option value named like a
		// subcommand is no subcommand
		"env PATH=\"$HOME/bin:$PATH\" codex exec x":  "codex exec",
		"env -u CLAUDECODE FOO=\"$BAR\" claude -p x": "claude -p",
		"env CODEX_HOME=$TMP/c codex exec x":         "codex exec",
		"2>&- codex exec x":                          "codex exec",
		"gtimeout 600 claude -p x":                   "claude -p",
		"claude --add-dir logs -p x":                 "claude -p",
		"claude --plugin-dir plugins --print x":      "claude --print",
		"agy --add-dir models -p x":                  "agy -p",
		"pi --skill config -p x":                     "pi -p",
		"pi --model auth --mode json x":              "pi --mode json",
		"codex exec x 2>&1 | tail -5":                "codex exec",
		"loomux-job run r -- codex exec x >/tmp/o":   "codex exec",
		// interactive starts, help, version, login and auth
		"codex":                           "",
		"codex 'fix the build'":           "",
		"codex --help":                    "",
		"codex exec --help":               "",
		"codex review -h":                 "",
		"codex --version":                 "",
		"codex -V":                        "",
		"codex login":                     "",
		"codex login status":              "",
		"codex logout":                    "",
		"codex help exec":                 "",
		"codex resume --last":             "",
		"codex -- exec":                   "",
		"codex -m exec":                   "",
		"claude":                          "",
		"claude 'fix the build'":          "",
		"claude --help":                   "",
		"claude -p --help":                "",
		"claude --version":                "",
		"claude -v":                       "",
		"claude auth status":              "",
		"claude --debug mcp list":         "",
		"echo x 2>&- >/dev/null":          "",
		"claude mcp add x -- npx y -p":    "",
		"claude -- -p":                    "",
		"claude --continue":               "",
		"agy":                             "",
		"agy -i 'start here'":             "",
		"agy --prompt-interactive x":      "",
		"agy --print-timeout 5m":          "",
		"agy --print=false x":             "",
		"agy login":                       "",
		"agy --help":                      "",
		"agy models":                      "",
		"pi":                              "",
		"pi 'List files'":                 "",
		"pi --mode text x":                "",
		"pi --help":                       "",
		"pi -v":                           "",
		"pi auth login":                   "",
		"pi install npm:x -p":             "",
		"pi -- -p":                        "",
		"lane start review --role review": "",
		// the words in another command's arguments, in quotes, comments and here-documents
		"grep \"codex exec\" file":                      "",
		"rg -n 'claude -p' docs":                        "",
		"echo codex exec":                               "",
		"git commit -m 'deny codex exec and claude -p'": "",
		"printf '%s\\n' \"pi -p\"":                      "",
		"ls ~/.codex ~/.claude":                         "",
		"which codex claude agy pi":                     "",
		"command -v codex":                              "",
		"man codex":                                     "",
		"make # codex exec later":                       "",
		"cat <<'EOF'\ncodex exec x\nclaude -p y\nEOF":   "",
		"cat <<-EOF\n\tcodex exec x\n\tEOF":             "",
		"git commit -m \"$(cat <<'EOF'\nfix: don't run codex exec (or claude -p)\nEOF\n)\"": "",
		"gh pr create --body \"$(cat <<'EOF'\n- `pi -p` is denied)\nEOF\n)\" --draft":       "",
		"lane-heavy status":            "",
		"loomux-job wait codex-review": "",
		"loomux-job logs codex exec":   "",
		"bash script.sh codex exec":    "",
		"bash -c 'echo codex exec'":    "",
		"codex-review exec x":          "",
		"picodex exec x":               "",
		// what it cannot read with certainty: allowed (fail open)
		"$HARNESS exec x":               "",
		"codex \"$SUB\" x":              "",
		"\"$(which codex)\" exec x":     "",
		"bash -c \"$CMD\"":              "",
		"cod*x exec x":                  "",
		"codex exec 'unterminated":      "codex exec",
		"echo 'unterminated codex exec": "",
		"":                              "",
	} {
		if got := Headless(command); got != want {
			t.Errorf("Headless(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestHeadlessReadsDeepNestingWithoutFailing(t *testing.T) {
	deep := strings.Repeat("$(", 200) + "codex exec x" + strings.Repeat(")", 200)
	if got := Headless(deep); got != "" {
		t.Errorf("past the depth bound: %q", got)
	}
	shallow := strings.Repeat("$(", 3) + "codex exec x" + strings.Repeat(")", 3)
	if got := Headless(shallow); got != "codex exec" {
		t.Errorf("nested: %q", got)
	}
	for _, command := range []string{"\\", "\"\\", "$", "$(", "${", "$'", "`", "<<", "2>", "codex exec \\"} {
		Headless(command) // never panics
	}
}

// The headless check judges foreground and background calls alike, before the wait allow-list.
func TestDecideDeniesAHeadlessRunForegroundOrBackground(t *testing.T) {
	for _, item := range []struct {
		name, payload, reason string
	}{
		{"foreground codex exec", payload("codex exec --sandbox read-only 'review'", nil), HeadlessReason},
		{"foreground, flag false", payload("claude -p x", false), HeadlessReason},
		{"background codex exec", payload("codex exec x", true), HeadlessReason},
		{"through loomux-job", payload("loomux-job run codex-review-4824 -- codex exec --sandbox read-only \"$(cat b)\"",
			nil), HeadlessReason},
		{"through lane-heavy", payload("lane-heavy pi -p x", nil), HeadlessReason},
		{"interactive", payload("codex", nil), ""},
		{"help", payload("claude --help", nil), ""},
		{"a grep", payload("grep \"codex exec\" file", nil), ""},
		{"a background launch", payload("make", true), Reason},
		{"a background wait", payload("loomux-job wait codex-review", true), ""},
	} {
		reason, err := Decide([]byte(item.payload))
		if reason != item.reason || err != nil {
			t.Errorf("%s: reason %q err %v", item.name, reason, err)
		}
	}
}

func TestTheHeadlessDenialNamesLaneStartRole(t *testing.T) {
	_, stdout, _ := hook(t, shared.Env{"REX_BLOCK": "block:1"}, payload("codex exec x", nil))
	if strings.Count(stdout, "\n") != 1 {
		t.Fatalf("not one line: %q", stdout)
	}
	var out struct {
		Specific map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	reason := out.Specific["permissionDecisionReason"]
	if out.Specific["permissionDecision"] != "deny" || !strings.Contains(reason, "`lane start <name> --role <role>") ||
		!strings.Contains(reason, "`lane start <name> --role review`") || strings.Contains(reason, "\n") {
		t.Fatalf("denial %v", out.Specific)
	}
	// A denied background harness run, or one through a job or lane-heavy, is pointed to a lane, never to loomux-job
	// or loomux-service (#370: the background denial's `loomux-job run` advice steered a root to `loomux-job run --
	// codex exec`).
	for _, command := range []string{"codex exec --sandbox read-only 'review'", "loomux-job run r -- codex exec x",
		"lane-heavy claude -p x"} {
		for _, background := range []any{true, nil} {
			reason, _ := Decide([]byte(payload(command, background)))
			if reason != HeadlessReason || strings.Contains(reason, "loomux-job") ||
				strings.Contains(reason, "loomux-service") {
				t.Errorf("%q (background %v): %q", command, background, reason)
			}
		}
	}
	// Outside Rex and Herdr, or switched off, nothing is judged.
	for name, env := range map[string]shared.Env{"outside": {}, "switched off": {"REX_BLOCK": "b", Switch: "0"}} {
		if _, stdout, _ := hook(t, env, payload("codex exec x", nil)); stdout != "" {
			t.Errorf("%s: %q", name, stdout)
		}
	}
}
