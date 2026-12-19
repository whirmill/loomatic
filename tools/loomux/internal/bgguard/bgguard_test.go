package bgguard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestAllowedWaitIsOnlyALaneOrJobWait(t *testing.T) {
	for command, want := range map[string]bool{
		// allowed waits, plain and normalized
		"lane wait demo":                                    true,
		"lane watch a b --timeout-min 30":                   true,
		"lane send demo --brief":                            true,
		`lane send demo "please do not use --no-wait here"`: true,
		"lane send demo -- --no-wait":                       true,
		"loomux-job wait build":                             true,
		"mux-job wait build":                                true,
		"herdr-job wait build --timeout-min 5":              true,
		"/Users/me/.local/bin/lane wait demo":               true,
		"~/.local/bin/loomux-job wait build":                true,
		"LANE_X=1 FOO='a b' lane wait demo":                 true,
		"env lane wait demo":                                true,
		"env -i PATH=/usr/bin /bin/lane wait demo":          true,
		"env -u FOO -- loomux-job wait build":               true,
		"A=1 env B=2 env lane watch demo":                   true,
		"cd /work && lane wait demo":                        true,
		`cd "/my work" && X=1 loomux-job wait build`:        true,
		"lane wait demo 2>&1":                               true,
		"lane wait demo >/tmp/out 2>/dev/null":              true,
		"lane wait demo # re-arm":                           true,
		"lane wait demo\n":                                  true,
		`lane send demo "fix \"it\" now"`:                   true,
		// --no-wait as a real flag (argparse also takes a unique prefix), and launches
		"lane send demo --no-wait":                false,
		"lane send demo hello --no-w":             false,
		"lane send demo --no":                     false,
		"lane send demo --file p --no-wait":       false,
		"lane start demo --kind codex":            false,
		"lane status":                             false,
		"loomux-job run build -- make":            false,
		"loomux-service start web -- npm run dev": false,
		"loomux-service wait web":                 false,
		"rex-job wait build":                      false,
		"npm test":                                false,
		"lane":                                    false,
		"":                                        false,
		"env -S 'lane wait demo'":                 false,
		"wait":                                    false,
		// any other chaining, a substitution, a here-document or a bad quote
		"cd /work && cd sub && lane wait demo":   false,
		"cd /work; lane wait demo":               false,
		"lane wait demo && make":                 false,
		"lane wait demo || make":                 false,
		"lane wait demo; make":                   false,
		"lane wait demo | tail":                  false,
		"lane wait demo & make":                  false,
		"make && lane wait demo":                 false,
		"lane wait demo\nmake":                   false,
		"(lane wait demo)":                       false,
		"lane wait $(make)":                      false,
		"lane wait \"$(make)\"":                  false,
		"lane wait `make`":                       false,
		"lane send demo --file /dev/stdin <<EOF": false,
		"lane wait <(make)":                      false,
		"lane wait 'demo":                        false,
		`lane wait "demo`:                        false,
		"lane wait demo >":                       false,
		"X=$(make) lane wait demo":               false,
	} {
		if got := AllowedWait(command); got != want {
			t.Errorf("AllowedWait(%q) = %v, want %v", command, got, want)
		}
	}
}

func payload(command string, background any) string {
	input := map[string]any{"command": command}
	if background != nil {
		input["run_in_background"] = background
	}
	data, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": input})
	return string(data)
}

func TestDecideJudgesOnlyExplicitBackgroundCalls(t *testing.T) {
	for _, item := range []struct {
		name, payload string
		deny, err     bool
	}{
		{"background launch", payload("npm test", true), true, false},
		{"background launch, string flag", payload("npm test", "true"), true, false},
		{"background wait", payload("lane wait demo", true), false, false},
		{"foreground", payload("npm test", false), false, false},
		{"no flag", payload("npm test", nil), false, false},
		{"another tool", `{"tool_name":"Read","tool_input":{"run_in_background":true}}`, false, false},
		{"malformed JSON", `{"tool_name":`, false, true},
		{"no tool_input", `{"tool_name":"Bash"}`, false, true},
		{"no command", `{"tool_name":"Bash","tool_input":{"run_in_background":true}}`, false, true},
	} {
		deny, err := Decide([]byte(item.payload))
		if deny != item.deny || (err != nil) != item.err {
			t.Errorf("%s: deny %v err %v", item.name, deny, err)
		}
	}
}

func hook(t *testing.T, env shared.Env, input string) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := Main(nil, Deps{Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: &stderr, Env: env})
	return code, stdout.String(), stderr.String()
}

func TestTheHookDeniesBackgroundLaunchesInsideRexOrHerdrOnly(t *testing.T) {
	launch := payload("./scripts/release.sh", true)
	for _, item := range []struct {
		name string
		env  shared.Env
		deny bool
	}{
		{"Rex", shared.Env{"REX_BLOCK": "block:1"}, true},
		{"Herdr", shared.Env{"HERDR_ENV": "1"}, true},
		{"a lane on Rex", shared.Env{"REX_BLOCK": "block:2", "LOOMATIC_LANE": "demo"}, true},
		{"outside", shared.Env{}, false},
		{"Herdr off", shared.Env{"HERDR_ENV": "0"}, false},
		{"switched off", shared.Env{"REX_BLOCK": "block:1", Switch: "0"}, false},
		{"switch on", shared.Env{"REX_BLOCK": "block:1", Switch: "1"}, true},
	} {
		code, stdout, stderr := hook(t, item.env, launch)
		if code != 0 || stderr != "" || (stdout != "") != item.deny {
			t.Errorf("%s: %d %q %q", item.name, code, stdout, stderr)
		}
	}
}

func TestTheDenialIsOneLineOfPreToolUseJSONNamingBothLaunchers(t *testing.T) {
	_, stdout, _ := hook(t, shared.Env{"REX_BLOCK": "block:1"}, payload("make build", true))
	if strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") || strings.Contains(stdout, `\u003c`) {
		t.Fatalf("not one line: %q", stdout)
	}
	var out struct {
		Specific struct {
			Event, Decision, Reason string
		} `json:"hookSpecificOutput"`
	}
	raw := strings.NewReplacer(`"hookEventName"`, `"Event"`, `"permissionDecision"`, `"Decision"`,
		`"permissionDecisionReason"`, `"Reason"`).Replace(stdout)
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Specific.Event != "PreToolUse" || out.Specific.Decision != "deny" ||
		!strings.Contains(out.Specific.Reason, "`loomux-job run <name> -- <command>`") ||
		!strings.Contains(out.Specific.Reason, "`loomux-service start`") || strings.Contains(out.Specific.Reason, "\n") {
		t.Fatalf("denial %+v", out.Specific)
	}
}

func TestTheHookFailsOpen(t *testing.T) {
	env := shared.Env{"REX_BLOCK": "block:1"}
	for name, input := range map[string]string{"malformed": "{not json", "empty": "", "array": "[1]",
		"oversized": `{"x":"` + strings.Repeat("a", maxPayload) + `"}`} {
		code, stdout, stderr := hook(t, env, input)
		if code != 0 || stdout != "" || !strings.Contains(stderr, "call allowed") {
			t.Errorf("%s: %d %q %q", name, code, stdout, stderr)
		}
	}
	// An internal error (a panicking reader) is allowed too, with its diagnostic.
	var stdout, stderr strings.Builder
	code := Main(nil, Deps{Stdin: panicking{}, Stdout: &stdout, Stderr: &stderr, Env: env})
	if code != 0 || stdout.String() != "" || !strings.Contains(stderr.String(), "internal error") {
		t.Errorf("panic: %d %q %q", code, stdout.String(), stderr.String())
	}
}

type panicking struct{}

func (panicking) Read([]byte) (int, error) { panic("boom") }
