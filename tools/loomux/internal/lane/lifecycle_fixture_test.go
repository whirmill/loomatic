package lane

// LifecycleTestCase of tools/mux/tests/lane/test_lane_core.py: the fake Herdr server (FAKE_HERDR_SERVER, its state in
// FAKE_STATE), the harness login stand-ins, lane-heavy's report (FAKE_HEAVY) and the helpers of the lifecycle suites
// (start, trust, close, status, coordination).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

type lifecycle struct {
	t                                     *testing.T
	base, bin, state, calls, cwd, laneBin string
	constants                             map[string]any
	fixed                                 []string // a suite's own settings (its setUp's self.env), before a call's
	dropped                               []string // variables a suite drops (clean_lane_env)
}

const lifecycleRoutes = `[roles.writer]
class = "write"
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.review]
class = "review"
kind = "agy"
model = "gemini-4-neon-high"

[roles.ops]
class = "read"
kind = "pi"
model = "openai-codex/gpt-6.2-sol"
effort = "high"
`

func newLifecycle(t *testing.T) *lifecycle {
	inOSLayer(t)
	base := gokit.Home(t)
	l := &lifecycle{t: t, base: base, bin: base + "/bin", state: base + "/state.json", calls: base + "/calls.log",
		cwd: base + "/worktree"}
	os.MkdirAll(l.bin, 0o755)
	os.MkdirAll(l.cwd, 0o755)
	writeScript(t, l.bin+"/herdr", fakeWrapper("herdr-server"))
	for name, body := range map[string]string{
		"claude": `echo '{"loggedIn": '"${FAKE_LOGIN:-true}"'}'`,
		"codex":  "echo 'Logged in using ChatGPT'",
		"pi":     `echo "pi $*" >> "$FAKE_LOG"`,
		"agy": `echo "agy $*" >> "$FAKE_LOG"; [ "${FAKE_LOGIN:-true}" = true ] && ` +
			`printf "gemini-3.8-flash-high\tGemini 3.8 Flash (High)\n"`,
	} {
		writeScript(t, l.bin+"/"+name, "#!/bin/sh\n"+body+"\n")
	}
	writeScript(t, base+"/heavy-status", fakeWrapper("heavy"))
	writeJSONFile(t, l.state, map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "label": "coordinator", "agent_session": map[string]any{"value": "own-session"}}}})
	l.laneBin = installLane(t, l.bin)
	// AGY_BANNER_S: the fake screens name no agy model, so one read says so; modelline_test.go tests the real bound
	l.constants = map[string]any{"mux_lane.api.HEAVY_BIN": base + "/heavy-status", "mux_lane.starting.AGY_BANNER_S": 0.0}
	return l
}

func (l *lifecycle) env(extra ...string) []string {
	environ := gokit.With(withoutKeys(gokit.Env(l.t), "CODEX_THREAD_ID", "LOOMATIC_LANE", "CLAUDE_CONFIG_DIR", "CODEX_HOME"),
		"LOOMUX_BACKEND=herdr", "PATH="+gokit.SystemPath(l.bin), "FAKE_LOG="+l.calls, "FAKE_STATE="+l.state,
		"XDG_STATE_HOME="+l.base+"/xdg", "HOME="+l.base+"/home", "CLAUDE_CODE_SESSION_ID=own-session",
		"HERDR_PANE_ID=w9:p9", "HERDR_SOCKET_PATH="+l.base+"/no-herdr.sock", "LANE_HEAVY_DIR="+l.base+"/heavy",
		fmt.Sprintf("FAKE_SHELL_PID=%d", shellStandIn()), fmt.Sprintf("FAKE_REX_OWNER=%d", os.Getpid()), testChildEnv+"=1")
	environ = gokit.With(environ, l.fixed...)
	environ, err := gokit.Constants(environ, l.constants)
	if err != nil {
		l.t.Fatal(err)
	}
	var kept []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		drop := false
		for _, prefix := range l.dropped {
			drop = drop || strings.HasPrefix(key, prefix)
		}
		if !drop {
			kept = append(kept, entry)
		}
	}
	return gokit.With(kept, extra...)
}

// lane runs `lane <args>` (bounded by 30 s).
func (l *lifecycle) lane(args []string, extra ...string) laneRun {
	l.t.Helper()
	return runProgram(l.t, l.laneBin, args, l.env(extra...))
}

func (l *lifecycle) spawn(args []string, extra ...string) *spawned {
	l.t.Helper()
	return spawnProgram(l.t, l.laneBin, args, l.env(extra...))
}

func (l *lifecycle) lanes() string { return l.base + "/xdg/lane" }

// callsOf are the logged herdr calls of verb ("pane close", "agent start" ...).
func (l *lifecycle) callsOf(verb string) []string {
	var found []string
	for _, line := range strings.Split(fileText(l.calls), "\n") {
		if strings.HasPrefix(line, "herdr "+verb) {
			found = append(found, line)
		}
	}
	return found
}

func (l *lifecycle) panes() []map[string]any {
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	var panes []map[string]any
	for _, item := range anyList(state["panes"]) {
		panes = append(panes, item.(map[string]any))
	}
	return panes
}

func (l *lifecycle) paneIDs() []string {
	var ids []string
	for _, pane := range l.panes() {
		ids = append(ids, pane["pane_id"].(string))
	}
	return ids
}

// routing is an environment entry whose routing table holds text ("" for none: no table).
func (l *lifecycle) routing(text string, present bool) string {
	config := l.base + "/config"
	table := config + "/loomux/routing.toml"
	os.MkdirAll(filepath.Dir(table), 0o755)
	os.Remove(table)
	if present {
		os.WriteFile(table, []byte(text), 0o644)
	}
	return "XDG_CONFIG_HOME=" + config
}

func (l *lifecycle) resultFile(text string) string {
	path := l.cwd + "/result.md"
	os.WriteFile(path, []byte(text), 0o644)
	return path
}

// nameResult makes path lane name's result file, as a send --new-result or --brief before leaves it.
func (l *lifecycle) nameResult(name, path string) string {
	cursors, _ := filepath.Glob(filepath.Join(l.lanes(), name, ".meta", "cursor-*"))
	for _, cursor := range cursors {
		os.Remove(cursor)
	}
	assign(l.t, l.lanes(), name, nowSeconds(), path, fmt.Sprintf("send-%s-%d", name, time.Now().UnixNano()), nil)
	return path
}

func (l *lifecycle) setStatus(lane, status string) {
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	for _, item := range anyList(state["panes"]) {
		if pane := item.(map[string]any); pane["agent"] == lane {
			pane["status"] = status
			break
		}
	}
	writeJSONFile(l.t, l.state, state)
}

// gitRepo is a repository at path with origin ("" for none).
func gitRepo(t *testing.T, path, origin string) string {
	os.MkdirAll(path, 0o755)
	gitIn(t, "init", "-q", path)
	if origin != "" {
		gitIn(t, "-C", path, "remote", "add", "origin", origin)
	}
	return path
}

// trustSetup is the lane's repository and the coordinator's Claude config trusting another checkout: the checkout.
func (l *lifecycle) trustSetup(coordinatorOrigin, laneOrigin string) string {
	gitRepo(l.t, l.cwd, laneOrigin)
	main := gitRepo(l.t, l.base+"/main-checkout", coordinatorOrigin)
	loose := l.base + "/not-a-checkout"
	os.MkdirAll(loose, 0o755)
	os.MkdirAll(l.base+"/home", 0o755)
	writeJSONFile(l.t, l.base+"/home/.claude.json", map[string]any{
		"oauthAccount": map[string]any{"emailAddress": "someone@example.com"},
		"projects": map[string]any{loose: map[string]any{"hasTrustDialogAccepted": true},
			l.base + "/untrusted": map[string]any{"hasTrustDialogAccepted": false},
			main:                  map[string]any{"hasTrustDialogAccepted": true, "allowedTools": []any{"Bash(secret:*)"}}}})
	return main
}

func (l *lifecycle) keys() []string {
	var keys []string
	for _, line := range l.callsOf("agent send-keys") {
		parts := strings.SplitN(line, " ", 5)
		keys = append(keys, parts[len(parts)-1])
	}
	return keys
}

func (l *lifecycle) agySettings() string {
	return l.base + "/home/.gemini/antigravity-cli/settings.json"
}

func (l *lifecycle) agyStartArgs() []string {
	lines := strings.Split(strings.TrimSpace(fileText(l.calls+".argv")), "\n")
	var args []string
	json.Unmarshal([]byte(lines[len(lines)-1]), &args)
	return args[indexOf(args, "--")+1:]
}

func (l *lifecycle) fakeFF(body string) {
	writeScript(l.t, l.bin+"/git-ff-default", "#!/bin/sh\necho \"git-ff-default $*\" >> \"$FAKE_LOG\"\n"+body+"\n")
}

func (l *lifecycle) codexConfig() string { return l.base + "/home/.codex/config.toml" }

func (l *lifecycle) record(lane string) map[string]any {
	record := map[string]any{}
	if err := json.Unmarshal([]byte(fileText(l.lanes()+"/"+lane+"/.meta/lane.json")), &record); err != nil {
		l.t.Fatalf("no record of %s: %v", lane, err)
	}
	return record
}

func (l *lifecycle) start(name string, args []string, extra ...string) laneRun {
	l.t.Helper()
	return l.lane(append([]string{"start", name}, args...), extra...)
}
