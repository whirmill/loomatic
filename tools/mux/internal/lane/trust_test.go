package lane

// tools/mux/tests/lane/test_lane_trust.py: lane's answers to a harness's workspace-trust dialog (Claude, agy,
// Codex) and the session trust of agy and Codex.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

const laneOrigin = "git@github.com:Owner/Repo.git"

func (l *lifecycle) realCwd() string {
	real, _ := filepath.EvalSymlinks(l.cwd)
	return real
}

func (l *lifecycle) stateTrusted() bool {
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	return state["trusted"] == true
}

func TestTrustDialogIsAcceptedWhenTheCoordinatorTrustsTheSameRepository(t *testing.T) {
	l := newLifecycle(t)
	main := l.trustSetup("https://github.com/owner/repo", laneOrigin)
	done := l.start("lane-t", l.cwdArgs("claude"), "FAKE_START=trust")
	if done.code != 0 || !reflect.DeepEqual(l.keys(), []string{"down", "enter"}) || !l.stateTrusted() ||
		!strings.Contains(done.stdout, "workspace trust accepted: this machine's Claude trusts "+main+", a checkout of the same "+
			"repository (github.com/owner/repo) as "+l.realCwd()+" on this machine") || !strings.Contains(done.stdout, "started lane-t") ||
		strings.Contains(done.stdout+done.stderr, "someone@example.com") || strings.Contains(done.stdout+done.stderr, "secret") {
		t.Errorf("%s %v", done, l.keys())
	}
}

func TestTrustDialogIsLeftAloneWithoutATrustedCheckoutOfThatRepository(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("git@github.com:owner/other.git", laneOrigin)
	done := l.start("lane-t", l.cwdArgs("claude"), "FAKE_START=trust")
	if done.code != 3 || !strings.Contains(done.stderr, "stopped on a dialog at startup") || !strings.Contains(done.stderr,
		"left unanswered: no checkout with origin github.com/owner/repo is trusted") || len(l.keys()) != 0 {
		t.Error(done)
	}
}

func TestTrustDialogWithoutAnOriginOrOnAnotherDialogExits3(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("https://github.com/owner/repo", "")
	if done := l.start("lane-t", l.cwdArgs("claude"), "FAKE_START=trust"); done.code != 3 ||
		!strings.Contains(done.stderr, "has no network origin remote") {
		t.Fatal(done)
	}
	other := l.start("lane-o", l.cwdArgs("claude"), "FAKE_START=dialog")
	if other.code != 3 || !regexp.MustCompile(`lane-o \(w1:p\d+\) stopped on a dialog at startup: read it in full`).MatchString(other.stderr) ||
		strings.Contains(other.stderr, "trust") || len(l.keys()) != 0 {
		t.Error(other)
	}
}

func TestTrustIsNeverConfirmedUnlessTheCursorIsSeenOnYes(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("https://github.com/owner/repo", laneOrigin)
	done := l.start("lane-t", l.cwdArgs("claude"), "FAKE_START=trust", "FAKE_STUCK=1")
	if done.code != 3 || !strings.Contains(done.stderr, "nothing was confirmed") || strings.Join(l.keys(), ",") != "down" {
		t.Error(done)
	}
}

func TestAnotherDialogAfterTheTrustDialogExits3(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("https://github.com/owner/repo", laneOrigin)
	done := l.start("lane-t", l.cwdArgs("claude"), "FAKE_START=trust", "FAKE_AFTER=blocked")
	if done.code != 3 || !strings.Contains(done.stderr, "workspace trust accepted") || !strings.Contains(done.stderr, "(another one)") {
		t.Error(done)
	}
}

func TestHerdrAgyLaneIsTrustedForItsSessionOnlyUnderTheClaudeRule(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("git@github.com:owner/other.git", laneOrigin)
	refused := l.start("lane-a", l.cwdArgs("agy"), "FAKE_START=agy-trust")
	if refused.code != 3 || !strings.Contains(refused.stdout, "agy workspace trust not granted: no checkout with origin "+
		"github.com/owner/repo") || !strings.Contains(refused.stderr, "Antigravity's workspace-trust dialog, left unanswered") ||
		!reflect.DeepEqual(l.agyStartArgs()[:3], []string{"--dangerously-skip-permissions", "--settings", `{"agentMode":""}`}) ||
		len(l.keys()) != 0 || exists(l.agySettings()) {
		t.Fatal(refused)
	}
	main := l.base + "/main-checkout"
	gitIn(t, "-C", main, "remote", "set-url", "origin", "https://github.com/owner/repo")
	done := l.start("lane-b", l.cwdArgs("agy"), "FAKE_START=agy-trust")
	args := l.agyStartArgs()
	settings := map[string]any{}
	json.Unmarshal([]byte(args[indexOf(args, "--settings")+1]), &settings)
	if done.code != 0 || !strings.Contains(done.stdout, "agy workspace trusted for this session only: this machine's Claude trusts "+main) ||
		!reflect.DeepEqual(settings, map[string]any{"agentMode": "", "trustedWorkspaces": []any{l.realCwd()}}) ||
		contains(args, "--mode") || len(l.keys()) != 0 || exists(l.agySettings()) {
		t.Errorf("%s %v", done, args)
	}
}

func TestHerdrAgyDialogIsAnsweredUnderTheRuleAndCloseKeepsWhatAgySaved(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("https://github.com/owner/repo", laneOrigin)
	os.MkdirAll(filepath.Dir(l.agySettings()), 0o755)
	before := `{"permissions": {"allow": ["command(git)"]}, "trustedWorkspaces": ["/elsewhere"], "unknownKey": [1]}`
	os.WriteFile(l.agySettings(), []byte(before), 0o600)
	done := l.start("lane-a", l.cwdArgs("agy"), "FAKE_START=agy-trust", "FAKE_AGY_IGNORE_SETTINGS=1")
	saved := fileText(l.agySettings())
	parsed := map[string]any{}
	json.Unmarshal([]byte(saved), &parsed)
	if _, recorded := l.record("lane-a")["startup_dialog"]; done.code != 0 || !strings.Contains(done.stdout,
		"workspace trust accepted: this machine's Claude trusts") || strings.Join(l.keys(), ",") != "enter" ||
		!contains(stringsOf(parsed["trustedWorkspaces"]), l.realCwd()) || recorded {
		t.Fatal(done)
	}
	if closed := l.lane([]string{"close", "lane-a"}); closed.code != 0 || strings.Contains(closed.stdout, "no longer trusts") ||
		fileText(l.agySettings()) != saved {
		t.Fatal(closed)
	}
	os.WriteFile(l.agySettings(), []byte(before), 0o600)
	gitIn(t, "-C", l.base+"/main-checkout", "remote", "set-url", "origin", "git@github.com:owner/other.git")
	refused := l.start("lane-b", l.cwdArgs("agy"), "FAKE_START=agy-trust", "FAKE_AGY_IGNORE_SETTINGS=1")
	if refused.code != 3 || !strings.Contains(refused.stderr, "left unanswered: no checkout with origin github.com/owner/repo is trusted") ||
		strings.Join(l.keys(), ",") != "enter" || fileText(l.agySettings()) != before {
		t.Error(refused)
	}
}

func TestAgyDialogWithItsCursorOnNoIsMovedToYesThenConfirmed(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("https://github.com/owner/repo", laneOrigin)
	done := l.start("lane-a", l.cwdArgs("agy"), "FAKE_START=agy-trust", "FAKE_AGY_IGNORE_SETTINGS=1", "FAKE_AGY_CURSOR=1")
	parsed := map[string]any{}
	json.Unmarshal([]byte(fileText(l.agySettings())), &parsed)
	if done.code != 0 || strings.Join(l.keys(), ",") != "up,enter" || !contains(stringsOf(parsed["trustedWorkspaces"]), l.realCwd()) {
		t.Error(done)
	}
}

func TestHerdrCodexLaneIsTrustedForItsSessionOnlyUnderTheClaudeRule(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("git@github.com:owner/other.git", laneOrigin)
	refused := l.start("lane-a", l.cwdArgs("codex"), "FAKE_START=codex-trust")
	for _, arg := range l.agyStartArgs() {
		if strings.HasPrefix(arg, "projects=") {
			t.Fatal(arg)
		}
	}
	if refused.code != 3 || !strings.Contains(refused.stdout, "Codex folder trust not granted: no checkout with origin "+
		"github.com/owner/repo") || !strings.Contains(refused.stderr, "Codex's workspace-trust dialog, left unanswered") ||
		len(l.keys()) != 0 || exists(l.codexConfig()) {
		t.Fatal(refused)
	}
	main := l.base + "/main-checkout"
	gitIn(t, "-C", main, "remote", "set-url", "origin", "https://github.com/owner/repo")
	done := l.start("lane-b", l.cwdArgs("codex", "--model", "gpt-6-luna", "--effort", "high"), "FAKE_START=codex-trust")
	quoted, _ := json.Marshal(l.realCwd())
	want := []string{"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "-c",
		"projects={" + string(quoted) + `={trust_level="trusted"}}`, "-m", "gpt-6-luna", "-c", "model_reasoning_effort=high"}
	if done.code != 0 || !strings.Contains(done.stdout, "Codex folder trusted for this session only: this machine's Claude trusts "+main) ||
		!reflect.DeepEqual(l.agyStartArgs(), want) || len(l.keys()) != 0 || exists(l.codexConfig()) {
		t.Fatalf("%s %q", done, l.agyStartArgs())
	}
	if closed := l.lane([]string{"close", "lane-b"}); closed.code != 0 {
		t.Error(closed)
	}
}

func TestCodexDialogIsAnsweredUnderTheRuleAndCloseKeepsWhatCodexSaved(t *testing.T) {
	l := newLifecycle(t)
	l.trustSetup("https://github.com/owner/repo", laneOrigin)
	os.MkdirAll(filepath.Dir(l.codexConfig()), 0o755)
	before := "# managed\nmodel = \"gpt-5.6-terra\"\n\n[projects.\"/elsewhere\"]\ntrust_level = \"trusted\"\n\n" +
		"# my servers\n[mcp_servers.x]\ncommand = \"x\"\n"
	os.WriteFile(l.codexConfig(), []byte(before), 0o600)
	done := l.start("lane-a", l.cwdArgs("codex"), "FAKE_START=codex-trust", "FAKE_CODEX_IGNORE_OVERRIDE=1")
	saved := fileText(l.codexConfig())
	if done.code != 0 || !strings.Contains(done.stdout, "workspace trust accepted: this machine's Claude trusts") ||
		strings.Join(l.keys(), ",") != "enter" || !strings.Contains(saved, `[projects."`+l.realCwd()+`"]`) {
		t.Fatal(done)
	}
	if closed := l.lane([]string{"close", "lane-a"}); closed.code != 0 || strings.Contains(closed.stdout, "no longer trusts") ||
		fileText(l.codexConfig()) != saved {
		t.Fatal(closed)
	}
	os.WriteFile(l.codexConfig(), []byte(before), 0o600)
	gitIn(t, "-C", l.base+"/main-checkout", "remote", "set-url", "origin", "git@github.com:owner/other.git")
	refused := l.start("lane-b", l.cwdArgs("codex"), "FAKE_START=codex-trust", "FAKE_CODEX_IGNORE_OVERRIDE=1")
	if refused.code != 3 || !strings.Contains(refused.stderr, "left unanswered: no checkout with origin github.com/owner/repo is trusted") ||
		strings.Join(l.keys(), ",") != "enter" || fileText(l.codexConfig()) != before {
		t.Error(refused)
	}
}

func TestALinkedLanePathHasBothForms(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	real, link := base+"/real-wt", base+"/link-wt"
	os.MkdirAll(real, 0o755)
	os.Symlink(real, link)
	if got := LanePaths(link); !reflect.DeepEqual(got, []string{link, real}) {
		t.Error(got)
	}
}

func TestOnlyAgysOwnTrustDialogMatches(t *testing.T) {
	dialog := []string{" Accessing workspace:", " /wt", " Do you trust the contents of this project?",
		" Antigravity CLI requires permission to read, edit, and execute files here.", " > Yes, I trust this folder",
		"   No, exit", "   ↑/↓ Navigate · enter Confirm"}
	var strip []string
	for _, line := range dialog {
		strip = append(strip, strings.TrimSpace(line))
	}
	find := Harnesses["agy"].Dialog.Find
	if cursor, yes, ok := find(strip); !ok || cursor != 4 || yes != 4 {
		t.Error(cursor, yes, ok)
	}
	onNo := append(append(append([]string{}, strip[:4]...), "Yes, I trust this folder", "> No, exit"), strip[6])
	if cursor, yes, ok := find(onNo); !ok || cursor != 5 || yes != 4 {
		t.Error(cursor, yes, ok)
	}
	others := map[string][]string{
		"a login prompt":  {"Sign in to Antigravity", "> Sign in with Google", "  Use an API key", "↑/↓ Navigate · enter Confirm"},
		"a second cursor": append(append(append([]string{}, strip[:4]...), "> Yes, I trust this folder", "> No, exit"), strip[6]),
		"no question":     append([]string{strip[0], strip[1]}, strip[3:]...),
		"no footer":       strip[:6],
		"Claude's dialog": {strip[0], strip[1], "Is this a project you created or one you trust?", "❯ Yes, I trust this folder",
			"  No, exit", "Enter to confirm · Esc to cancel"},
	}
	for what, lines := range others {
		if _, _, ok := find(lines); ok {
			t.Error(what)
		}
	}
}

func TestTheSessionOverrideIsOneInlineTableThatCodexParses(t *testing.T) {
	paths := []string{"/tmp/example-repo.fix-x", `/odd "quoted" \ ä`, "/del\x7fchar"}
	value := CodexSessionOverride(paths)
	parsed := map[string]any{}
	if _, err := toml.Decode(value, &parsed); err != nil || !strings.HasPrefix(value, "projects={") {
		t.Fatal(value, err)
	}
	want := map[string]any{}
	for _, path := range paths {
		want[path] = map[string]any{"trust_level": "trusted"}
	}
	if !reflect.DeepEqual(parsed, map[string]any{"projects": want}) {
		t.Errorf("%v", parsed)
	}
}

func TestOnlyCodexsOwnTrustDialogMatches(t *testing.T) {
	dialog := []string{"Folder access", "/wt", "Note: You’re in a subdirectory of a Git project. Trusting will apply to the",
		"repository root:", "/main", "Trust this folder? Codex can read, edit, and run files here, subject to your",
		"decision will be saved.", "› 1. Trust and continue", "2. Back to Agent Command Center", "enter continue · esc back · ⌃c quit"}
	find := Harnesses["codex"].Dialog.Find
	if cursor, yes, ok := find(dialog); !ok || cursor != 7 || yes != 7 {
		t.Error(cursor, yes, ok)
	}
	others := map[string][]string{
		"an older Codex dialog": {"> You are in /wt", "Do you trust the contents of this directory?", "› 1. Yes, continue", "2. No, quit"},
		"the prompt":            {"› Ask Codex to do anything", "GPT-6-Luna high · /wt"},
		"no footer":             dialog[:len(dialog)-1],
		"agy's dialog": {"Accessing workspace:", "/wt", "Do you trust the contents of this project?", "> Yes, I trust this folder",
			"No, exit", "↑/↓ Navigate · enter Confirm"},
	}
	for what, lines := range others {
		if _, _, ok := find(lines); ok {
			t.Error(what)
		}
	}
}
