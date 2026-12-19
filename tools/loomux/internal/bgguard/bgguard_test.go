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
		"lane wait demo | sh":                    false,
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

// The PR #345 review's commands and their neighbours, finding by finding.
func TestAllowedWaitFollowsTheReviewedShellForms(t *testing.T) {
	for _, item := range []struct {
		command string
		want    bool
	}{
		// 1. a wait piped only to a plain stdin filter: tail/head with counts, a bare cat, cut -c|-f|-d; no file
		{"mux-job wait name --timeout-min 30 2>&1 | tail -5", true},
		{"mux-job wait name --timeout 1800 2>&1 | tail -5", true},
		{"loomux-job wait x 2>&1 | tail -30 | cut -c1-200", true},
		{"lane wait demo | tail", true},
		{"lane wait demo |& tail -n 5", true},
		{"lane wait demo | head -n5", true},
		{"lane wait demo | head -c 100", true},
		{"lane wait demo | tail --lines=20", true},
		{"lane wait demo | tail --bytes 200", true},
		{"lane wait demo | tail -n +3", true},
		{"lane wait demo | cat", true},
		{"lane wait demo | cut -d ' ' -f 1,3", true},
		{"lane wait demo | cut -f2 -d,", true},
		{"lane wait demo | /usr/bin/tail -5", true},
		{"lane wait demo | tail -5 >/tmp/last", true},
		{"cd /work && lane wait demo | tail -5", true},
		{"lane send demo --brief | tail -5 | cut -c1-200 | head -3", true},
		{"lane wait demo | tail -f", false},
		{"lane wait demo | tail -F", false},
		{"lane wait demo | tail --follow", false},
		{"lane wait demo | tail --follow=name", false},
		{"lane wait demo | tail --pid=1 -n 5", false},
		{"lane wait demo | tail -n 5 -f", false},
		{"lane wait demo | tail -f /var/log/app.log", false},
		{"lane wait demo | tail file.log", false},
		{"lane wait demo | tail -n 5 file.log", false},
		{"lane wait demo | tail -", false},
		{"lane wait demo | tail -n", false},
		{"lane wait demo | head -n x", false},
		{"lane wait demo | cat file", false},
		{"lane wait demo | cat -v", false},
		{"lane wait demo | cut -c1-5 file", false},
		{"lane wait demo | cut -c x", false},
		{"lane wait demo | cut -b1-5", false},
		{"lane wait demo | bash", false},
		{"lane wait demo | xargs make", false},
		{"lane wait demo | awk '{print}'", false},
		{"lane wait demo | sed -n 1p", false},
		{"lane wait demo | rg x", false},
		{"lane wait demo | tee /tmp/x", false},
		{"lane wait demo | tee >(make)", false},
		{"lane wait demo | env tail -5", false},
		{"lane wait demo | X=1 tail -5", false},
		{"lane wait demo | tail -5 | sh", false},
		{"lane wait demo | tail -5 && make", false},
		{"lane wait demo | tail -5 &", false},
		{"lane wait demo |", false},
		{"lane wait demo | | tail", false},
		{"| tail -5", false},
		{"make | tail -5", false},
		{"lane start demo | tail -5", false},
		{"lane send demo --no-wait | tail -5", false},
		// 2. comment and blank lines, a newline after && or |; never a newline between two commands
		{"# wait on pr345\nlane wait pr345", true},
		{"lane wait pr345\n# done", true},
		{"cd /work &&\nlane wait pr345", true},
		{"\n\n# a\n\nlane wait demo\n\n# b\n", true},
		{"lane wait demo |\n  tail -5", true},
		{"lane wait demo \\\n  --timeout-min 5", true},
		{"# c\nlane wait demo\nmake", false},
		{"lane wait demo\n# c\nmake", false},
		{"cd /work\n&& lane wait demo", false},
		{"lane wait demo\n>/tmp/x", false},
		{"lane wait demo >\n/tmp/x", false},
		{"lane wait demo ||\nmake", false},
		// 3. ANSI-C quoting: \' does not close it; a numeric or control escape is not followed
		{`X=$'a\''; make #' lane wait demo`, false},
		{`lane wait $'x\''; make #'`, false},
		{`lane send demo $'x\'' --no-wait #'`, false},
		{`lane wait $'demo`, false},
		{`lane wait $'demo\`, false},
		{`lane send demo $'\x2d-no-wait'`, false},
		{`lane send demo $'\055-no-wait'`, false},
		{`lane send demo $'\u002d-no-wait'`, false},
		{`lane send demo $'\cA'`, false},
		{`lane send demo $"--no-wait"`, false},
		{`lane send demo $'it\'s ok'`, true},
		{`lane send demo $'line one\nline two' --brief`, true},
		{`lane send demo $'a \z b'`, true},
		{`lane $'wait' demo`, true},
		{`lane send demo $"hello"`, true},
		// 4. Bash 5.3's in-shell command substitution, quoted or not
		{`lane wait "${ make; }"`, false},
		{`lane wait "${|make;}"`, false},
		{"lane wait \"${\nmake\n}\"", false},
		{"lane wait \"${\tmake; }\"", false},
		{`lane wait ${ make; }`, false},
		{`lane wait ${|make;}`, false},
		{`lane wait "${DEMO}"`, true},
		{`lane wait ${DEMO:-demo}`, true},
		// 5. cd's options and a bare cd before the wait
		{"cd -P /work && lane wait pr345", true},
		{"cd -- /work && lane wait pr345", true},
		{"cd && lane wait pr345", true},
		{"cd -L -P -- /w && lane wait demo", true},
		{"cd -- -dir && lane wait demo", true},
		{"cd - && lane wait demo", true},
		{"cd -x /work && lane wait demo", false},
		{"cd /a /b && lane wait demo", false},
		{"cd -P && cd /w && lane wait demo", false},
		{"cd /work &&", false},
		{"cd &&", false},
		// 6. &> and &>> are redirections of both streams; --n, --no and --no- are ambiguous in lane send (exit 2)
		{"lane wait demo &>/tmp/out", true},
		{"lane wait demo &>>/tmp/out", true},
		{"lane wait demo &>(make)", false},
		{"lane send demo --n", false},
		{"lane send demo --no-", false},
		{"lane send demo --no-detach", true},
	} {
		if got := AllowedWait(item.command); got != item.want {
			t.Errorf("AllowedWait(%q) = %v, want %v", item.command, got, item.want)
		}
	}
}

func TestTheDenialNamesThePlainFilters(t *testing.T) {
	for _, filter := range []string{"`tail`/`head` (counts only)", "`cat`", "`cut -c|-f|-d`"} {
		if !strings.Contains(Reason, filter) {
			t.Errorf("the reason does not name %s: %s", filter, Reason)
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
