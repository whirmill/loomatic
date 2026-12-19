package lane

// tools/mux/tests/lane/test_lane_rex_dialogs.py: startup dialogs and workspace trust on Rex (Claude, agy, Codex), agy's
// sign-in, and the trust a close never edits.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func (f *rexFixture) sentKeys() [][]string {
	return callsWhere(f.calls(), func(c []string) bool { return c[0] == "send-key" })
}

func (f *rexFixture) argvOf(name string) []string {
	var argv []string
	for _, item := range anyList(f.agentEnv(f.record(name)["pane_id"].(string))["argv"]) {
		argv = append(argv, item.(string))
	}
	return argv
}

func TestClaudeTrustDialogIsAnsweredOnlyForATrustedRepository(t *testing.T) {
	f := newRexFixture(t)
	gitIn(t, "init", "-q", f.cwd)
	gitIn(t, "-C", f.cwd, "remote", "add", "origin", "git@github.com:o/r.git")
	done := f.lane([]string{"start", "lane-t", "--kind", "claude", "--cwd", f.cwd}, "FAKE_AGENT_MODE=trust")
	if done.code != 3 || !strings.Contains(done.stderr, "workspace-trust dialog, left unanswered") ||
		!strings.Contains(done.stderr, "lane read lane-t") || len(f.sentKeys()) != 0 {
		t.Fatal(done)
	}
	trusted := f.tmp + "/trusted"
	gitIn(t, "init", "-q", trusted)
	gitIn(t, "-C", trusted, "remote", "add", "origin", "https://github.com/o/r")
	config := f.tmp + "/claude"
	os.MkdirAll(config, 0o755)
	f.writeJSON(config+"/.claude.json", map[string]any{"projects": map[string]any{trusted: map[string]any{
		"hasTrustDialogAccepted": true}}})
	done = f.lane([]string{"start", "lane-u", "--kind", "claude", "--cwd", f.cwd}, "FAKE_AGENT_MODE=trust",
		"CLAUDE_CONFIG_DIR="+config)
	block, _ := f.record("lane-u")["pane_id"].(string)
	if done.code != 0 || !strings.Contains(done.stdout, "workspace trust accepted") ||
		!containsCall(f.calls(), []string{"send-key", "-b", block, "up"}) || !strings.Contains(f.screen(block), "trusted") {
		t.Error(done)
	}
}

func containsCall(calls [][]string, want []string) bool {
	for _, call := range calls {
		if reflect.DeepEqual(call, want) {
			return true
		}
	}
	return false
}

// agyRule is the lane's repository (origin o/r) and a Claude config trusting a checkout of it, or of another.
func (f *rexFixture) agyRule(trusted bool) string {
	gitIn(f.t, "init", "-q", f.cwd)
	gitIn(f.t, "-C", f.cwd, "remote", "add", "origin", "git@github.com:o/r.git")
	checkout := f.tmp + "/trusted"
	origin := "https://github.com/o/other"
	if trusted {
		origin = "https://github.com/o/r"
	}
	gitIn(f.t, "init", "-q", checkout)
	gitIn(f.t, "-C", checkout, "remote", "add", "origin", origin)
	config := f.tmp + "/claude"
	os.MkdirAll(config, 0o755)
	f.writeJSON(config+"/.claude.json", map[string]any{"projects": map[string]any{checkout: map[string]any{
		"hasTrustDialogAccepted": true}}})
	return "CLAUDE_CONFIG_DIR=" + config
}

func (f *rexFixture) dropRule() {
	for _, path := range []string{f.tmp + "/claude", f.tmp + "/trusted", f.cwd + "/.git"} {
		os.RemoveAll(path)
	}
}

func (f *rexFixture) agySettings() string { return f.home + "/.gemini/antigravity-cli/settings.json" }

func TestAgyLaneIsTrustedForItsSessionOnlyUnderTheClaudeRule(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(false)
	done := f.lane([]string{"start", "lane-a", "--kind", "agy", "--cwd", f.cwd}, "FAKE_AGENT_MODE=agy-trust", rule)
	if done.code != 3 ||
		!strings.Contains(done.stdout, "agy workspace trust not granted: no checkout with origin github.com/o/r is trusted") ||
		!strings.Contains(done.stderr, "Antigravity's workspace-trust dialog, left unanswered") {
		t.Fatal(done)
	}
	argv := f.argvOf("lane-a")
	if !reflect.DeepEqual(argv[:3], []string{"--dangerously-skip-permissions", "--settings", `{"agentMode":""}`}) ||
		contains(argv, "--mode") || len(f.sentKeys()) != 0 || exists(f.agySettings()) {
		t.Errorf("argv %v", argv)
	}
	f.dropRule()
	rule = f.agyRule(true)
	done = f.lane([]string{"start", "lane-b", "--kind", "agy", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=agy-trust",
		rule)
	if done.code != 0 || !strings.Contains(done.stdout,
		"agy workspace trusted for this session only: this machine's Claude trusts") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-b"))
	}
	argv = f.argvOf("lane-b")
	var settings map[string]any
	json.Unmarshal([]byte(argv[indexOf(argv, "--settings")+1]), &settings)
	real, _ := filepath.EvalSymlinks(f.cwd)
	if settings["agentMode"] != "" || !contains(stringsOf(settings["trustedWorkspaces"]), real) ||
		!strings.Contains(f.screen(f.record("lane-b")["pane_id"].(string)), "fake agy ready") || len(f.sentKeys()) != 0 ||
		exists(f.agySettings()) {
		t.Errorf("settings %v", settings)
	}
	if closed := f.lane([]string{"close", "lane-b"}); closed.code != 0 {
		t.Error(closed)
	}
}

func indexOf(list []string, value string) int {
	for index, item := range list {
		if item == value {
			return index
		}
	}
	return -1
}

func stringsOf(value any) []string {
	var out []string
	for _, item := range anyList(value) {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func TestAgyDialogIsAnsweredUnderTheRuleAndCloseKeepsWhatAgySaved(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(true)
	real, _ := filepath.EvalSymlinks(f.cwd)
	os.MkdirAll(filepath.Dir(f.agySettings()), 0o755)
	f.writeJSON(f.agySettings(), map[string]any{"model": "m", "permissions": map[string]any{"allow": []any{"command(git)"}},
		"trustedWorkspaces": []any{"/elsewhere"}, "unknownKey": map[string]any{"k": []any{1}}})
	os.Chmod(f.agySettings(), 0o600)
	done := f.lane([]string{"start", "lane-a", "--kind", "agy", "--cwd", f.cwd}, "FAKE_AGENT_MODE=agy-trust",
		"FAKE_AGY_IGNORE_SETTINGS=1", rule)
	if done.code != 0 || !strings.Contains(done.stdout, "workspace trust accepted: this machine's Claude trusts") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-a"))
	}
	block := f.record("lane-a")["pane_id"].(string)
	var saved map[string]any
	json.Unmarshal([]byte(fileText(f.agySettings())), &saved)
	if !reflect.DeepEqual(f.sentKeys(), [][]string{{"send-key", "-b", block, "enter"}}) ||
		!strings.Contains(f.screen(block), "trusted") || !contains(stringsOf(saved["trustedWorkspaces"]), real) {
		t.Errorf("keys %v settings %v", f.sentKeys(), saved)
	}
	if _, ok := f.record("lane-a")["startup_dialog"]; ok {
		t.Error("a startup_dialog")
	}
	text := fileText(f.agySettings())
	if closed := f.lane([]string{"close", "lane-a"}); closed.code != 0 || strings.Contains(closed.stdout, "no longer trusts") ||
		fileText(f.agySettings()) != text {
		t.Error(closed)
	}
	f.writeJSON(f.agySettings(), map[string]any{"trustedWorkspaces": []any{f.cwd, real}})
	if done := f.lane([]string{"start", "lane-b", "--kind", "agy", "--cwd", f.cwd}, "FAKE_AGENT_MODE=agy-trust",
		"FAKE_AGY_IGNORE_SETTINGS=1", rule); done.code != 0 {
		t.Fatal(done)
	}
	closed := f.lane([]string{"close", "lane-b"})
	json.Unmarshal([]byte(fileText(f.agySettings())), &saved)
	if closed.code != 0 || strings.Contains(closed.stdout, "agy no longer trusts") ||
		!reflect.DeepEqual(stringsOf(saved["trustedWorkspaces"]), []string{f.cwd, real}) {
		t.Errorf("%s %v", closed, saved)
	}
}

func TestAgySigningInAtStartupIsNoDialogAndTheFirstSendGoesThrough(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(true)
	done := f.lane([]string{"start", "lane-a", "--kind", "agy", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=agy-signin",
		"FAKE_AGY_SIGNIN_S=2", rule)
	if done.code != 0 || strings.Contains(done.stdout+done.stderr, "dialog") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-a"))
	}
	block := f.record("lane-a")["pane_id"].(string)
	if !strings.Contains(f.screen(block), "fake agy ready") || len(f.sentKeys()) != 0 {
		t.Error(f.screen(block))
	}
	sent := f.lane([]string{"send", "lane-a", "hello", "--no-wait"})
	if sent.code != 0 || strings.Contains(sent.stdout+sent.stderr, "waiting on a dialog") ||
		!strings.Contains(fileText(f.tmp+"/"+block+".in"), "hello") {
		t.Error(sent)
	}
}

func TestASignedOutAgyExits3AsALoginBlockerAndItsLaneStays(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(true)
	done := f.lane([]string{"start", "lane-a", "--kind", "agy", "--cwd", f.cwd, "--share-cwd"},
		"FAKE_AGENT_MODE=agy-signed-out", "FAKE_AGY_SIGNIN_S=1", rule)
	if done.code != 3 || !strings.Contains(done.stderr,
		"agy is not signed in (auth: Sign in required) (login_required): a login blocker for the user") ||
		len(f.sentKeys()) != 0 || !strings.Contains(f.screen(f.record("lane-a")["pane_id"].(string)), "Sign in with Google") {
		t.Error(done)
	}
}

func TestAgyDialogWithoutTheRuleExits3Unanswered(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(false)
	done := f.lane([]string{"start", "lane-a", "--kind", "agy", "--cwd", f.cwd}, "FAKE_AGENT_MODE=agy-trust",
		"FAKE_AGY_IGNORE_SETTINGS=1", rule)
	if done.code != 3 || !strings.Contains(done.stderr, "left unanswered: no checkout with origin github.com/o/r is trusted") ||
		len(f.sentKeys()) != 0 || exists(f.agySettings()) {
		t.Error(done)
	}
}

func (f *rexFixture) codexConfig() string { return f.home + "/.codex/config.toml" }

func TestCodexLaneIsTrustedForItsSessionOnlyUnderTheClaudeRule(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(false)
	done := f.lane([]string{"start", "lane-a", "--kind", "codex", "--cwd", f.cwd}, "FAKE_AGENT_MODE=codex-folder", rule)
	if done.code != 3 ||
		!strings.Contains(done.stdout, "Codex folder trust not granted: no checkout with origin github.com/o/r is trusted") ||
		!strings.Contains(done.stderr, "Codex's workspace-trust dialog, left unanswered") {
		t.Fatal(done)
	}
	for _, arg := range f.argvOf("lane-a") {
		if strings.HasPrefix(arg, "projects=") {
			t.Errorf("an override: %s", arg)
		}
	}
	if len(f.sentKeys()) != 0 || exists(f.codexConfig()) {
		t.Error("keys or config")
	}
	f.dropRule()
	rule = f.agyRule(true)
	done = f.lane([]string{"start", "lane-b", "--kind", "codex", "--cwd", f.cwd, "--share-cwd"},
		"FAKE_AGENT_MODE=codex-folder", rule)
	if done.code != 0 || !strings.Contains(done.stdout,
		"Codex folder trusted for this session only: this machine's Claude trusts") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-b"))
	}
	argv := f.argvOf("lane-b")
	override := argv[indexOf(argv, "-c")+1]
	real, _ := filepath.EvalSymlinks(f.cwd)
	quoted, _ := json.Marshal(real)
	if !strings.HasPrefix(override, "projects={") || !strings.Contains(override, string(quoted)+`={trust_level="trusted"}`) ||
		!strings.Contains(f.screen(f.record("lane-b")["pane_id"].(string)), "fake codex ready") || len(f.sentKeys()) != 0 ||
		exists(f.codexConfig()) {
		t.Errorf("argv %v", argv)
	}
	if closed := f.lane([]string{"close", "lane-b"}); closed.code != 0 {
		t.Error(closed)
	}
}

func TestCodexDialogInAWorktreeIsAnsweredUnderTheRuleAndCloseKeepsWhatCodexSaved(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(true)
	gitIn(t, "-C", f.cwd, "commit", "-q", "--allow-empty", "-m", "init")
	worktree := f.tmp + "/project.wt"
	gitIn(t, "-C", f.cwd, "worktree", "add", "-q", "-b", "wt", worktree)
	main, _ := filepath.EvalSymlinks(f.cwd)
	before := "model = \"m\"\n\n[projects.\"/elsewhere\"]\ntrust_level = \"trusted\"\n\n# mine\n[mcp_servers.x]\ncommand = \"x\"\n"
	os.MkdirAll(filepath.Dir(f.codexConfig()), 0o755)
	os.WriteFile(f.codexConfig(), []byte(before), 0o600)
	done := f.lane([]string{"start", "lane-a", "--kind", "codex", "--cwd", worktree}, "FAKE_AGENT_MODE=codex-folder",
		"FAKE_CODEX_IGNORE_OVERRIDE=1", rule)
	if done.code != 0 || !strings.Contains(done.stdout, "workspace trust accepted: this machine's Claude trusts") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-a"))
	}
	block := f.record("lane-a")["pane_id"].(string)
	if !reflect.DeepEqual(f.sentKeys(), [][]string{{"send-key", "-b", block, "enter"}}) ||
		!strings.Contains(f.screen(block), "trusted") || !strings.Contains(fileText(f.codexConfig()), `[projects."`+main+`"]`) {
		t.Errorf("keys %v config %s", f.sentKeys(), fileText(f.codexConfig()))
	}
	if _, ok := f.record("lane-a")["startup_dialog"]; ok {
		t.Error("a startup_dialog")
	}
	saved := fileText(f.codexConfig())
	if closed := f.lane([]string{"close", "lane-a"}); closed.code != 0 || strings.Contains(closed.stdout, "no longer trusts") ||
		fileText(f.codexConfig()) != saved {
		t.Error(closed)
	}
	trusted := before + "\n[projects.\"" + main + "\"]\ntrust_level = \"trusted\"\n"
	os.WriteFile(f.codexConfig(), []byte(trusted), 0o600)
	if done := f.lane([]string{"start", "lane-b", "--kind", "codex", "--cwd", worktree}, "FAKE_AGENT_MODE=codex-folder",
		"FAKE_CODEX_IGNORE_OVERRIDE=1", rule); done.code != 0 {
		t.Fatalf("%s%s", done, f.startEvidence("lane-b"))
	}
	if closed := f.lane([]string{"close", "lane-b"}); closed.code != 0 || strings.Contains(closed.stdout,
		"Codex no longer trusts") || fileText(f.codexConfig()) != trusted {
		t.Error(closed)
	}
}

func TestCodexDialogWithoutTheRuleExits3Unanswered(t *testing.T) {
	f := newRexFixture(t)
	rule := f.agyRule(false)
	done := f.lane([]string{"start", "lane-a", "--kind", "codex", "--cwd", f.cwd}, "FAKE_AGENT_MODE=codex-folder",
		"FAKE_CODEX_IGNORE_OVERRIDE=1", rule)
	if done.code != 3 || !strings.Contains(done.stderr, "left unanswered: no checkout with origin github.com/o/r is trusted") ||
		len(f.sentKeys()) != 0 || exists(f.codexConfig()) {
		t.Error(done)
	}
}

func TestACodexStartupDialogIsReportedNeverAnswered(t *testing.T) {
	f := newRexFixture(t)
	done := f.lane([]string{"start", "lane-c", "--kind", "codex", "--cwd", f.cwd}, "FAKE_AGENT_MODE=codex-trust")
	if done.code != 3 || !strings.Contains(done.stderr, "stopped on a dialog at startup") ||
		!strings.Contains(done.stderr, "lane read lane-c") || len(f.sentKeys()) != 0 ||
		!exists(f.lanes+"/lane-c/.meta/lane.json") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-c"))
	}
	if rows := jsonRows(t, f.lane([]string{"status", "--json"}).stdout); rows[0]["state"] != "blocked" {
		t.Errorf("rows %v", rows)
	}
}
