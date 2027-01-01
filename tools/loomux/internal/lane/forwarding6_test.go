package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 6 (ForwardedRouteTests): role resolution here; billing, login
// and trust there.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	forwardRoutes = "[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"openrouter/openai/model-a\"\n"
	forwardListed = "\n[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter\"\nmodel = \"openai/model-a\"\n"
	forwardDenied = "\n[billing]\nmetered = \"listed\"\n"
)

// chainOf is the review role's route chain, one "<kind> <model>" per entry.
func chainOf(routes ...string) string {
	out := "[roles.review]\nclass = \"review\"\n\n"
	for _, route := range routes {
		kind, model, _ := strings.Cut(route, " ")
		out += fmt.Sprintf("[[roles.review.routes]]\nkind = \"%s\"\nmodel = \"%s\"\n\n", kind, model)
	}
	return out
}

func (f *forward) tables(here, there string) {
	for _, root := range [][2]string{{f.base + "/config", here}, {f.base + "/peer-config", there}} {
		os.MkdirAll(root[0]+"/loomux", 0o755)
		os.WriteFile(root[0]+"/loomux/routing.toml", []byte(root[1]), 0o644)
	}
}

func (f *forward) peerConfig() string { return "FAKE_PEER_CONFIG=" + f.base + "/peer-config" }

func (f *forward) noTabThere() bool {
	for _, line := range f.peerCalls() {
		if strings.Contains(line, "tab create") || strings.Contains(line, "workspace create") {
			return false
		}
	}
	return true
}

// failedThere is the failed outcome a forwarded wait delivered: the failure of the lane's assignment record there.
func (f *forward) failedThere(key, line string) {
	record := assignmentOf(f.peer, "fix-x")
	if len(record) == 0 || record["instance"] != f.peerRecord("fix-x")["instance"] {
		record = assign(f.t, f.peer, "fix-x", nowSeconds()-30, "", "", nil)
	}
	record["failure"] = map[string]any{"line": line, "quota": map[string]any{"key": key, "class": "window"}, "via": "wait", "at": nowSeconds()}
	writeJSONFile(f.t, f.peer+"/fix-x/.meta/assignment.json", record)
}

func (f *forward) roleStartThere(extra ...string) laneRun {
	return f.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--cwd", f.worktree, "--machine", "box2"}, append([]string{f.peerConfig()}, extra...)...)
}

func TestBillingListedHereButNotThereIsRefusedThereWithNothingMade(t *testing.T) {
	f := newForward(t)
	f.tables(forwardRoutes+forwardListed, peerRoutes+forwardDenied)
	refused := f.roleStartThere()
	if refused.code == 0 || !strings.Contains(refused.stderr, "metered route pi openrouter/openai/model-a") || !strings.Contains(refused.stderr, f.base+"/peer-config/loomux/routing.toml") ||
		exists(f.base+"/pi.log") || !f.noTabThere() || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Error(refused)
	}
}

func TestBillingListedThereButNotHereStartsWithTheRouteResolvedHere(t *testing.T) {
	f := newForward(t)
	f.tables(forwardRoutes+forwardDenied, peerRoutes+forwardListed)
	started := f.roleStartThere()
	if started.code != 0 || !strings.Contains(started.stdout, "billing: metered route pi openrouter/openai/model-a") {
		t.Fatal(started)
	}
	record := f.peerRecord("fix-x")
	if record["kind"] != "pi" || record["model"] != "openrouter/openai/model-a" || record["role"] != "review" || strings.TrimSpace(strings.Split(fileText(f.base+"/pi.log"), ":")[0]) != "box2" ||
		strings.Count(strings.TrimSpace(fileText(f.base+"/pi.log")), "\n") != 0 {
		t.Error(record, fileText(f.base+"/pi.log"))
	}
}

func TestAMeteredRouteWithoutItsListedRoleIsRefusedThere(t *testing.T) {
	f := newForward(t)
	for _, extra := range [][]string{{"--kind", "pi", "--model", "openrouter/openai/model-a"}, {"--role", "review", "--author", "other", "--model", "openrouter/openai/model-a"}} {
		// Not listed here, so the review's bare --model of route 1's model is no listed review model here (#370 review:
		// a listed one is refused here, naming --kind pi --model) and reaches the billing check there.
		f.tables(forwardRoutes+forwardDenied, forwardRoutes+forwardListed)
		if extra[0] == "--kind" {
			f.tables(forwardRoutes+forwardListed, forwardRoutes+forwardListed)
		}
		refused := f.lane(append(append([]string{"start", "fix-x"}, extra...), "--cwd", f.worktree, "--machine", "box2"), f.peerConfig())
		why := "explicit --model override the role's route"
		if extra[0] == "--kind" {
			why = "it was started without --role"
		}
		if refused.code == 0 || !strings.Contains(refused.stderr, "metered route pi openrouter/openai/model-a") || !strings.Contains(refused.stderr, why) ||
			!strings.Contains(refused.stderr, f.base+"/peer-config/loomux/routing.toml") {
			t.Error(extra, refused)
		}
	}
	if exists(f.base+"/pi.log") || !f.noTabThere() || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Error("something was made")
	}
}

// A review start's hand-chosen model is refused here, before anything goes to the machine (#370 review): a bare --model
// of a model listed here names --kind pi --model, a model off the chain names `lane route review`.
func TestAReviewModelChosenByHandIsRefusedHereBeforeForwarding(t *testing.T) {
	f := newForward(t)
	f.tables(forwardRoutes+forwardListed, forwardRoutes+forwardListed)
	for model, words := range map[string]string{"openrouter/openai/model-a": "starts only as --kind pi --model openrouter/openai/model-a",
		"openrouter/openai/model-b": "--model openrouter/openai/model-b is no route of role review's chain"} {
		refused := f.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--model", model, "--cwd", f.worktree, "--machine", "box2"},
			f.peerConfig())
		if refused.code == 0 || !strings.Contains(refused.stderr, words) || !strings.Contains(refused.stderr, "`lane route review`") ||
			len(f.peerCalls()) != 0 || exists(f.base+"/pi.log") || exists(f.lanes+"/fix-x/.meta/forward.json") {
			t.Error(model, refused, f.peerCalls())
		}
	}
}

// An --effort given empty on a role's route goes over SSH as given, and the billing check there refuses it as Python
// does (re-review #1): never a start on the harness's default effort.
func TestARoleStartWithAnEmptyEffortIsForwardedAndRefusedThere(t *testing.T) {
	f := newForward(t)
	f.tables(forwardRoutes+forwardListed, forwardRoutes+forwardListed)
	refused := f.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--effort", "", "--cwd", f.worktree, "--machine", "box2"}, f.peerConfig())
	if refused.code != 1 || !strings.Contains(refused.stderr, "route pi / openrouter/openai/model-a: unknown effort  (known: ") ||
		exists(f.base+"/pi.log") || !f.noTabThere() || exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Error(refused)
	}
}

func TestALoginRefusedThereMovesTheRoleToItsNextEntryHere(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	started := f.roleStartThere("FAKE_PEER_LOGGED_OUT=1")
	if started.code != 0 || !strings.Contains(started.stdout, "FALLBACK: role review: claude / claude-a -> route 2/2 pi / openai-codex/gpt-x: skipped claude / "+
		"claude-a (login check failed: box2: claude is not logged in") {
		t.Fatal(started)
	}
	record := f.peerRecord("fix-x")
	route := record["route"].(map[string]any)
	skipped := route["skipped"].([]any)[0].(map[string]any)["route"].(map[string]any)
	if record["kind"] != "pi" || route["index"] != 2.0 || len(skipped) != 2 || skipped["kind"] != "claude" || skipped["model"] != "claude-a" || f.pointer("fix-x")["kind"] != "pi" {
		t.Error(record)
	}
}

func TestAQuotaMarkerHereMovesAStartThereToTheNextEntryNeverCheckingThePrimary(t *testing.T) {
	f := newForward(t)
	f.tables(chainOf("pi openai-codex/gpt-x", "claude claude-a"), peerRoutes)
	if marked := f.lane([]string{"quota", "mark", "review", "--hours", "1"}); marked.code != 0 {
		t.Fatal(marked)
	}
	started := f.roleStartThere()
	if started.code != 0 || !strings.Contains(started.stdout, "-> route 2/2 claude / claude-a: skipped pi / openai-codex/gpt-x (quota marker pi/openai-codex/gpt-x until") ||
		exists(f.base+"/pi.log") {
		t.Fatal(started)
	}
	record := f.peerRecord("fix-x")
	if record["kind"] != "claude" || record["model"] != "claude-a" || record["route"].(map[string]any)["skipped"].([]any)[0].(map[string]any)["route"].(map[string]any)["kind"] != "pi" {
		t.Error(record)
	}
}

func (f *forward) markersHere() []map[string]any {
	found, _ := filepath.Glob(globEscape(f.lanes) + "/.quota/*.json")
	var markers []map[string]any
	for _, path := range found {
		markers = append(markers, readMap(f.t, path))
	}
	return markers
}

func TestAQuotaBannerAtStartupThereRollsBackThereMarksHereAndWalksOn(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	started := f.roleStartThere("FAKE_RESTARTS=1", "FAKE_BANNER=⎿ You've hit your limit. Resets in 3h 10m", "FAKE_BANNER_KIND=claude")
	if started.code != 0 || !strings.Contains(started.stdout, "FALLBACK: role review: claude / claude-a -> route 2/2 pi / openai-codex/gpt-x: skipped claude / "+
		"claude-a (startup quota error: claude/claude-a reports Claude usage limit (⎿ You've hit your limit. Resets in 3h 10m)") ||
		!strings.Contains(started.stdout+started.stderr, "came up on a quota or credit error before any prompt: rolled back (no pane, no record)") {
		t.Fatal(started)
	}
	record := f.peerRecord("fix-x")
	route := record["route"].(map[string]any)
	markers := f.markersHere()
	if record["kind"] != "pi" || route["index"] != 2.0 || !strings.HasPrefix(route["skipped"].([]any)[0].(map[string]any)["reason"].(string), "startup quota error: claude/claude-a") ||
		f.pointer("fix-x")["kind"] != "pi" || len(markers) != 1 || markers[0]["key"] != "claude/claude-a" || markers[0]["source"] != "start" ||
		markers[0]["origin"] != "screen" || markers[0]["lane"] != "fix-x" ||
		markers[0]["until"] != nil || // its "Resets in 3h 10m" is no listed template: until cleared (#510 round 3)
		exists(f.peer+"/.quota") {
		t.Error(record, markers)
	}
}

func TestAPinnedStartThereOnAStartupQuotaBannerStopsWithTheMarkerHere(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	refused := f.lane([]string{"start", "fix-y", "--role", "review", "--author", "other", "--route", "1", "--cwd", f.worktree, "--machine", "box2"}, f.peerConfig(),
		"FAKE_BANNER=⎿ Usage limit reached", "FAKE_BANNER_KIND=claude")
	if refused.code != 1 || !strings.Contains(refused.stderr, "came up on a quota or credit error before any prompt: rolled back (no pane, no record)") ||
		exists(f.lanes+"/fix-y/.meta/forward.json") || exists(f.peer+"/fix-y/.meta/lane.json") {
		t.Fatal(refused)
	}
	for _, line := range f.peerCalls() {
		if strings.Contains(line, "agent start") && strings.Contains(line, "--kind pi") {
			t.Error(line)
		}
	}
	if markers := f.markersHere(); len(markers) != 1 || markers[0]["key"] != "claude/claude-a" {
		t.Error(markers)
	}
}

func lastPrompt(t *testing.T, calls []string, lane string) string {
	t.Helper()
	var prompts []string
	for _, line := range calls {
		if strings.Contains(line, "agent prompt "+lane) {
			prompts = append(prompts, line)
		}
	}
	if len(prompts) == 0 {
		t.Fatal("no prompt", calls)
	}
	return prompts[len(prompts)-1]
}

func TestRerouteOfALaneThereRestartsItThereOnTheNextRouteWithItsBrief(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	if started := f.roleStartThere(); started.code != 0 {
		t.Fatal(started)
	}
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	if briefed := f.lane([]string{"brief", "fix-x", "--task", f.base + "/task.md", "--writes", "src", "--branch", "feat/x"}); briefed.code != 0 {
		t.Fatal(briefed)
	}
	there := f.peerRecord("fix-x")
	if pointer := f.pointer("fix-x"); pointer["brief"] != there["brief"] || pointer["brief_writer"] != true {
		t.Fatal(pointer)
	}
	f.failedThere("claude/claude-a", "⎿ Usage limit reached")
	done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1")
	if done.code != 0 || !strings.Contains(done.stdout, "FALLBACK: role review: claude / claude-a -> route 2/2 pi / openai-codex/gpt-x: skipped claude / "+
		"claude-a (lane reroute: fix-x failed on route 1: claude/claude-a: ⎿ Usage limit reached)") || !strings.Contains(strings.Join(f.peerCalls(), "\n"), "herdr pane close") {
		t.Fatal(done)
	}
	record := f.peerRecord("fix-x")
	pointer := f.pointer("fix-x")
	prompt := lastPrompt(t, f.peerCalls(), "fix-x")
	if record["kind"] != "pi" || record["route"].(map[string]any)["index"] != 2.0 || record["cwd"] != f.worktree || pointer["kind"] != "pi" ||
		pointer["brief"] != there["brief"] || pointer["brief_result"] != there["brief_result"] || !strings.Contains(prompt, fmt.Sprintf("Read and follow %s.", there["brief"])) ||
		!strings.Contains(prompt, "The previous lane fix-x stopped on its route's quota or credit limit") || !strings.Contains(prompt, "run `git status` first") {
		t.Error(record, pointer, prompt)
	}
}

func TestAReroutedLaneThereKeepsItsBriefThereForSendBriefAndASecondReroute(t *testing.T) {
	f := newForward(t)
	f.tables(chainOf("claude claude-a", "pi openai-codex/gpt-x", "pi openai-codex/gpt-y"), peerRoutes)
	if started := f.roleStartThere(); started.code != 0 {
		t.Fatal(started)
	}
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	if briefed := f.lane([]string{"brief", "fix-x", "--task", f.base + "/task.md", "--writes", "src", "--branch", "feat/x"}); briefed.code != 0 {
		t.Fatal(briefed)
	}
	there := f.peerRecord("fix-x")
	f.failedThere("claude/claude-a", "⎿ Usage limit reached")
	if done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1"); done.code != 0 {
		t.Fatal(done)
	}
	record := f.peerRecord("fix-x")
	if record["kind"] != "pi" || record["model"] != "openai-codex/gpt-x" || record["route"].(map[string]any)["index"] != 2.0 || record["brief"] != there["brief"] ||
		record["brief_result"] != there["brief_result"] || record["brief_writer"] != true {
		t.Fatal(record)
	}
	prompt := lastPrompt(t, f.peerCalls(), "fix-x")
	prompts := countPrompts(f.peerCalls(), "fix-x")
	if !strings.Contains(prompt, fmt.Sprintf("Read and follow %s.", there["brief"])) {
		t.Fatal(prompt)
	}
	if resent := f.lane([]string{"send", "fix-x", "--brief", "--no-wait"}); resent.code != 2 || !strings.Contains(resent.stderr, "--brief: the brief was sent already") ||
		countPrompts(f.peerCalls(), "fix-x") != prompts {
		t.Fatal(resent)
	}
	f.failedThere("pi/openai-codex/gpt-x", "credits exhausted")
	shell := exec.Command("sleep", "120")
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shell.Process.Kill(); shell.Wait() })
	again := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1", fmt.Sprintf("FAKE_SHELL_PID=%d", shell.Process.Pid))
	var lines []string
	for _, line := range strings.Split(again.stdout, "\n") {
		if strings.HasPrefix(line, "FALLBACK") {
			lines = append(lines, line)
		}
	}
	if again.code != 0 || len(lines) != 1 || !strings.Contains(lines[0], "-> route 3/3 pi / openai-codex/gpt-y: skipped claude / claude-a (lane reroute: fix-x failed on "+
		"route 1: claude/claude-a: ⎿ Usage limit reached); pi / openai-codex/gpt-x (lane reroute: fix-x failed on route 2: pi/openai-codex/gpt-x: credits exhausted)") {
		t.Fatal(again)
	}
	record = f.peerRecord("fix-x")
	if record["model"] != "openai-codex/gpt-y" || record["route"].(map[string]any)["index"] != 3.0 || record["brief"] != there["brief"] ||
		record["brief_result"] != there["brief_result"] || record["brief_writer"] != true {
		t.Error(record)
	}
}

func TestAListedMeteredEntryReachedOverMachineIsBilledThere(t *testing.T) {
	f := newForward(t)
	here := forwardListed + "\n" + chainOf("claude claude-a", "pi openrouter/openai/model-a")
	f.tables(here, peerRoutes+forwardDenied)
	refused := f.roleStartThere("FAKE_PEER_LOGGED_OUT=1")
	if refused.code != 1 || !strings.Contains(refused.stderr, "role review: skipped claude / claude-a (login check failed: box2: claude is not logged in") ||
		!strings.Contains(refused.stderr, "metered route pi openrouter/openai/model-a") || !strings.Contains(refused.stderr, f.base+"/peer-config/loomux/routing.toml") ||
		strings.Contains(refused.stdout, "FALLBACK") || exists(f.base+"/pi.log") || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(refused)
	}
	f.tables(here, peerRoutes+forwardListed)
	started := f.roleStartThere("FAKE_PEER_LOGGED_OUT=1")
	record := f.peerRecord("fix-x")
	if started.code != 0 || !strings.Contains(started.stdout, "FALLBACK: role review: claude / claude-a -> route 2/2 pi / openrouter/openai/model-a: skipped") ||
		!strings.Contains(started.stdout, "billing: metered route pi openrouter/openai/model-a") || record["kind"] != "pi" || record["model"] != "openrouter/openai/model-a" ||
		record["route"].(map[string]any)["index"] != 2.0 {
		t.Error(started, record)
	}
}

func TestAMissingCwdThereNeverWalksToTheNextEntry(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	refused := f.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--cwd", f.base + "/nowhere", "--machine", "box2"}, f.peerConfig(), "FAKE_PEER_LOGGED_OUT=1")
	if refused.code != 1 || !strings.Contains(refused.stderr, "is not a directory on this machine") || strings.Contains(refused.stdout+refused.stderr, "FALLBACK") ||
		exists(f.base+"/pi.log") || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Error(refused)
	}
}

func claudeTrusts(t *testing.T, home, checkout string) {
	projects := map[string]any{}
	if checkout != "" {
		projects[checkout] = map[string]any{"hasTrustDialogAccepted": true}
	}
	os.MkdirAll(home, 0o755)
	writeJSONFile(t, home+"/.claude.json", map[string]any{"projects": projects})
}

func (f *forward) trustStart() laneRun {
	laneCwd := f.base + "/lane-checkout"
	if !exists(laneCwd) {
		gitRepo(f.t, laneCwd, "git@github.com:example-user/example-repo.git")
	}
	return f.lane([]string{"start", "fix-x", "--kind", "claude", "--cwd", laneCwd, "--machine", "box2"}, "FAKE_TRUST=1")
}

func TestTheCoordinatorsTrustAnswersTheDialogThereThoughBox2TrustsNothing(t *testing.T) {
	f := newForward(t)
	origin := f.originRepo()
	claudeTrusts(t, f.base+"/home", origin)
	claudeTrusts(t, f.peerHome, "")
	started := f.trustStart()
	if started.code != 0 || !strings.Contains(started.stdout, "workspace trust accepted: the coordinator's Claude (on mac) trusts "+origin) || !exists(f.base+"/trusted") {
		t.Error(started)
	}
}

func TestBox2TrustingTheCheckoutDoesNotAnswerForTheCoordinator(t *testing.T) {
	f := newForward(t)
	claudeTrusts(t, f.base+"/home", "")
	claudeTrusts(t, f.peerHome, f.originRepo())
	refused := f.trustStart()
	if refused.code != 3 || !strings.Contains(refused.stderr, "left unanswered: no checkout with origin github.com/example-user/example-repo is trusted in "+
		"the coordinator's Claude config (on mac)") || exists(f.base+"/trusted") {
		t.Error(refused)
	}
	// It runs there behind its dialog: its pointer binds it, and no pending pointer is left (#407).
	if !exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.lanes+"/fix-x/.meta/forward-pending.json") {
		t.Error("the lane behind the dialog is not bound here", refused)
	}
}

func TestAFallbackFromPiToClaudeForwardsTheCoordinatorsTrust(t *testing.T) {
	f := newForward(t)
	origin := f.originRepo()
	claudeTrusts(t, f.base+"/home", origin)
	claudeTrusts(t, f.peerHome, "")
	f.tables(chainOf("pi openai-codex/gpt-x", "claude claude-a"), peerRoutes)
	laneCwd := f.base + "/lane-checkout"
	gitRepo(t, laneCwd, "git@github.com:example-user/example-repo.git")
	started := f.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--cwd", laneCwd, "--machine", "box2"}, f.peerConfig(), "FAKE_PEER_PI_LOGGED_OUT=1", "FAKE_TRUST=1")
	if started.code != 0 || !strings.Contains(started.stdout, "FALLBACK: role review: pi / openai-codex/gpt-x -> route 2/2 claude / claude-a") ||
		!strings.Contains(started.stdout, "workspace trust accepted: the coordinator's Claude (on mac) trusts "+origin) || !exists(f.base+"/trusted") ||
		f.peerRecord("fix-x")["kind"] != "claude" {
		t.Error(started)
	}
}
