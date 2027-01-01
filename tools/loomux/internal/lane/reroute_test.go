package lane

// tools/mux/tests/lane/test_lane_reroute.py: a start-time quota failure and `lane reroute` (#221) on Herdr.

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	agyBanner = "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 34h46m5s."
	agyKey    = "agy/gemini-4-neon-high"
	agyCodex  = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
		"[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n"
	rerouteTask   = "## Objective\n\nDo the thing.\n\n## Acceptance\n\nIt is done.\n"
	codexAgyCodex = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n\n" +
		"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
		"[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.1-terra\"\n"
)

type rerouteHerdr struct {
	*lifecycle
	table string
}

func newRerouteHerdr(t *testing.T) *rerouteHerdr {
	l := newLifecycle(t)
	return &rerouteHerdr{l, l.routing(agyCodex, true)}
}

func (r *rerouteHerdr) startRole(name string, flags []string, env ...string) laneRun {
	return r.start(name, append([]string{"--role", "review", "--author", "other", "--cwd", r.cwd}, flags...), append([]string{r.table}, env...)...)
}

func (r *rerouteHerdr) markers() []map[string]any {
	return jsonRows(r.t, r.lane([]string{"quota", "--json"}, r.table).stdout)
}

var bannerEnv = []string{"FAKE_SCREEN=banner", "FAKE_BANNER=" + agyBanner, "FAKE_BANNER_KIND=agy"}

func fallbackLine(stdout string) string {
	var found []string
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, "FALLBACK") {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

func TestAQuotaBannerAtStartupRollsBackMarksTheRouteAndWalksOn(t *testing.T) {
	r := newRerouteHerdr(t)
	done := r.startRole("rev-q", nil, bannerEnv...)
	line := fallbackLine(done.stdout)
	if done.code != 0 || !strings.Contains(done.stdout, "rev-q: "+agyKey+" came up on a quota or credit error before any prompt: rolled back "+
		"(no pane, no record): startup quota error: "+agyKey+" reports Antigravity individual quota") ||
		!strings.HasPrefix(line, "FALLBACK: role review: agy / gemini-4-neon-high -> route 2/2 codex / gpt-6.2-sol: skipped agy / "+
			"gemini-4-neon-high (startup quota error: "+agyKey+" reports Antigravity individual quota (⚠ Individual quota reached.") {
		t.Fatal(done)
	}
	starts := r.callsOf("agent start")
	var kinds []any
	for _, pane := range r.panes() {
		kinds = append(kinds, pane["kind"])
	}
	if len(starts) != 2 || !strings.Contains(starts[0], "--kind agy") || !strings.Contains(starts[1], "--kind codex") ||
		strings.Join(r.callsOf("pane close"), "|") != "herdr pane close w1:p2" || len(kinds) != 2 || kinds[0] != nil || kinds[1] != "codex" {
		t.Fatalf("%v %v", starts, kinds)
	}
	record := r.record("rev-q")
	route := record["route"].(map[string]any)
	skipped := anyList(route["skipped"])
	if record["kind"] != "codex" || route["index"] != 2.0 || len(skipped) != 1 ||
		!strings.HasPrefix(skipped[0].(map[string]any)["reason"].(string), "startup quota error: "+agyKey+" reports Antigravity") {
		t.Fatal(record)
	}
	markers := r.markers()
	if len(markers) != 1 || markers[0]["key"] != agyKey || markers[0]["source"] != "start" || markers[0]["origin"] != "screen" ||
		markers[0]["lane"] != "rev-q" || math.Abs(markers[0]["until"].(float64)-(float64(time.Now().Unix())+34*3600+46*60+5)) > 120 {
		t.Fatal(markers)
	}
	if strings.Contains(dirNames(r.lanes()), "in-flight") {
		t.Error(dirNames(r.lanes()))
	}
}

func TestAPinnedOrRoleLessStartOnAStartupQuotaBannerStopsRolledBack(t *testing.T) {
	r := newRerouteHerdr(t)
	for _, test := range []struct {
		name  string
		flags []string
	}{{"rev-p", []string{"--route", "1"}}, {"rev-n", []string{"--no-fallback"}}, {"rev-k", nil}} {
		r.lane([]string{"quota", "clear"}, r.table)
		var done laneRun
		if test.flags == nil {
			done = r.start(test.name, []string{"--kind", "agy", "--model", "gemini-4-neon-high", "--cwd", r.cwd}, bannerEnv...)
		} else {
			done = r.startRole(test.name, test.flags, bannerEnv...)
		}
		markers := r.markers()
		if done.code != 1 || !strings.Contains(done.stderr, test.name+": "+agyKey+" came up on a quota or credit error before any prompt: "+
			"rolled back (no pane, no record)") || strings.Contains(strings.Join(r.callsOf("agent start"), " "), "--kind codex") ||
			exists(r.lanes()+"/"+test.name+"/.meta/lane.json") || strings.Join(r.paneIDs(), ",") != "w1:p1" || len(markers) != 1 ||
			markers[0]["key"] != agyKey {
			t.Errorf("%s: %s %v", test.name, done, markers)
		}
	}
}

func TestARolledBackEntryPrintsNoFallbackBillingOrRouteLineOfItsOwn(t *testing.T) {
	r := newRerouteHerdr(t)
	r.table = r.routing(codexAgyCodex, true)
	if marked := r.lane([]string{"quota", "mark", "codex/gpt-6.2-sol", "--hours", "1"}, r.table); marked.code != 0 {
		t.Fatal(marked)
	}
	done := r.startRole("rev-m", []string{"--share-cwd"}, bannerEnv...)
	line := fallbackLine(done.stdout)
	if done.code != 0 || !strings.HasPrefix(line, "FALLBACK: role review: codex / gpt-6.2-sol -> route 3/3 codex / gpt-6.1-terra: skipped "+
		"codex / gpt-6.2-sol (quota marker codex/gpt-6.2-sol until") || !strings.Contains(line, "; agy / gemini-4-neon-high (startup quota error: ") ||
		strings.Contains(done.stdout, "role review route 2/3") || !strings.Contains(done.stdout, "role review route 3/3: codex / gpt-6.1-terra") ||
		strings.Index(done.stdout, "rolled back (no pane, no record)") > strings.Index(done.stdout, "FALLBACK:") ||
		r.record("rev-m")["route"].(map[string]any)["index"] != 3.0 {
		t.Fatal(done)
	}
	pinned := r.startRole("rev-n", []string{"--route", "2", "--share-cwd"}, bannerEnv...)
	if pinned.code != 1 || strings.Contains(pinned.stdout, "FALLBACK") || strings.Contains(pinned.stdout, "route 2/3") {
		t.Error(pinned)
	}
}

func TestNoEntryLeftAfterAStartupQuotaErrorStopsNamingEach(t *testing.T) {
	r := newRerouteHerdr(t)
	r.lane([]string{"quota", "mark", "codex/gpt-6.2-sol", "--hours", "1"}, r.table)
	done := r.startRole("rev-z", nil, bannerEnv...)
	if done.code != 1 || !strings.Contains(done.stderr, "role review: every route of its chain is skipped: agy / gemini-4-neon-high (startup quota "+
		"error: "+agyKey+" reports") || !strings.Contains(done.stderr, "; codex / gpt-6.2-sol (quota marker codex/gpt-6.2-sol until") ||
		exists(r.lanes()+"/rev-z/.meta/lane.json") || strings.Join(r.paneIDs(), ",") != "w1:p1" {
		t.Error(done)
	}
}

func TestAnyOtherErrorOnTheFirstScreenLeavesTheLaneRunning(t *testing.T) {
	r := newRerouteHerdr(t)
	for _, test := range []struct {
		name string
		env  []string
	}{{"rev-e", []string{"FAKE_SCREEN=error"}}, {"rev-b", []string{"FAKE_SCREEN=banner", "FAKE_BANNER=" + agyBanner}}} {
		if done := r.start(test.name, []string{"--kind", "codex", "--cwd", r.cwd, "--share-cwd"}, test.env...); done.code != 0 ||
			r.record(test.name)["kind"] != "codex" {
			t.Errorf("%s: %s", test.name, done)
		}
	}
	if len(r.markers()) != 0 {
		t.Error(r.markers())
	}
}

// briefed starts lane name on the review role and briefs it: its record.
func (r *rerouteHerdr) briefed(name string, ownership []string, env ...string) map[string]any {
	if started := r.startRole(name, []string{"--share-cwd"}, env...); started.code != 0 {
		r.t.Fatal(started)
	}
	task := r.base + "/task.md"
	os.WriteFile(task, []byte(rerouteTask), 0o644)
	if brief := r.lane(append([]string{"brief", name, "--task", task}, ownership...), r.table); brief.code != 0 {
		r.t.Fatal(brief)
	}
	return r.record(name)
}

func (r *rerouteHerdr) failOnQuota(name string) {
	failed := r.lane([]string{"send", name, "go", "--foreground"}, r.table, "FAKE_SCREEN=banner", "FAKE_BANNER="+agyBanner)
	if !strings.Contains(failed.stdout, "QUOTA: "+agyKey+" reports Antigravity individual quota") || !strings.Contains(failed.stdout,
		"Recovery, never automatic: lane reroute "+name+" (it closes "+name+", runs lane start "+name+" --role review --cwd "+r.realCwd()+" --author other"+
			" walking the chain from route 2 on, and resends its existing brief (") {
		r.t.Fatal(failed)
	}
}

func (r *rerouteHerdr) reroute(args []string, env ...string) laneRun {
	return r.lane(append([]string{"reroute"}, args...), append([]string{r.table}, env...)...)
}

func TestRerouteClosesRestartsOnTheNextRouteAndResendsTheBrief(t *testing.T) {
	r := newRerouteHerdr(t)
	before := r.briefed("rev-r", []string{"--writes", "src", "--branch", "feat/x"})
	if before["brief_writer"] != true {
		t.Fatal(before)
	}
	r.failOnQuota("rev-r")
	done := r.reroute([]string{"rev-r"})
	if done.code != 0 || !strings.Contains(done.stdout, "rev-r: pane w1:p2 closed and released") || !strings.Contains(done.stdout,
		"FALLBACK: role review: agy / gemini-4-neon-high -> route 2/2 codex / gpt-6.2-sol: skipped agy / gemini-4-neon-high (lane reroute: "+
			"rev-r failed on route 1: "+agyKey+": ⚠ Individual quota reached.") {
		t.Fatal(done)
	}
	record := r.record("rev-r")
	realRecord, _ := filepath.EvalSymlinks(record["cwd"].(string))
	if record["kind"] != "codex" || record["route"].(map[string]any)["index"] != 2.0 || realRecord != r.realCwd() ||
		record["brief"] != before["brief"] || record["brief_result"] != before["brief_result"] || record["brief_writer"] != true {
		t.Fatal(record)
	}
	// The restarted lane's directory is new: the kept brief's result name is reserved in it again, so a brief made in
	// the same second never gets it (its `send --brief` would be refused as already sent).
	if !exists(r.lanes() + "/rev-r/.meta/reserved/" + filepath.Base(before["brief_result"].(string))) {
		t.Fatal("the kept brief's result name is not reserved in the restarted lane")
	}
	prompt := lastOf(r.callsOf("agent prompt rev-r"))
	if !strings.Contains(prompt, "Read and follow "+before["brief"].(string)+". Write your whole result to "+before["brief_result"].(string)+";") ||
		!strings.Contains(prompt, "The previous lane rev-r stopped on its route's quota or credit limit (agy/gemini-4-neon-high: ⚠ Individual quota reached.") ||
		!strings.Contains(prompt, "run `git status` first") || !strings.Contains(done.stdout, "next: arm a wait on it: lane wait rev-r (Claude Code") ||
		jsonvalue.ReadObject(r.lanes()+"/rev-r/.meta/assignment.json").Value("result_path") != before["brief_result"] {
		t.Fatal(prompt)
	}
	again := r.reroute([]string{"rev-r", "--reason", "again"})
	if again.code != 1 || !strings.Contains(again.stderr, "has no route after route 2/2") || r.record("rev-r")["generation"] != record["generation"] ||
		len(r.callsOf("pane close")) != 1 {
		t.Fatal(again)
	}
	task := r.base + "/task.md"
	prompts := len(r.callsOf("agent prompt rev-r"))
	if briefed := r.lane([]string{"brief", "rev-r", "--task", task, "--read-only"}, r.table); briefed.code != 0 {
		t.Fatal(briefed.code, briefed.stdout, briefed.stderr)
	}
	if sent := r.lane([]string{"send", "rev-r", "--brief", "--no-wait"}, r.table); sent.code != 0 || len(r.callsOf("agent prompt rev-r")) != prompts+1 {
		t.Fatalf("send: %d %q %q", sent.code, sent.stdout, sent.stderr)
	}
	if strings.Contains(lastOf(r.callsOf("agent prompt rev-r")), "The previous lane rev-r stopped") {
		t.Error("a restart note on a new brief")
	}
}

func TestRerouteRefusesBeforeTheCloseWhenTheBriefsResultFileIsThere(t *testing.T) {
	r := newRerouteHerdr(t)
	before := r.briefed("rev-e", []string{"--read-only"})
	r.failOnQuota("rev-e")
	os.WriteFile(before["brief_result"].(string), []byte("partial\nRESULT: BLOCKED quota\n"), 0o644)
	done := r.reroute([]string{"rev-e"})
	if done.code != 1 || !strings.Contains(done.stderr, "its brief's result file "+before["brief_result"].(string)+" is there already") ||
		!strings.Contains(done.stderr, "nothing was done") || len(r.callsOf("pane close")) != 0 || r.record("rev-e")["generation"] != before["generation"] {
		t.Error(done)
	}
}

func TestARestartStoppedOnAStartupDialogKeepsItsBriefAndSaysWhatToSend(t *testing.T) {
	r := newRerouteHerdr(t)
	before := r.briefed("rev-d", []string{"--writes", "src", "--branch", "feat/x"})
	r.failOnQuota("rev-d")
	done := r.reroute([]string{"rev-d"}, "FAKE_START=dialog")
	record := r.record("rev-d")
	if done.code != 3 || !strings.Contains(done.stderr, "rev-d was closed and restarted on its role's next route, but stopped before any prompt: ") ||
		strings.Contains(done.stderr, "its restart failed") || !strings.Contains(done.stderr, "then resend its brief with the restart note: lane send rev-d --brief") ||
		record["kind"] != "codex" || record["route"].(map[string]any)["index"] != 2.0 || record["brief"] != before["brief"] ||
		record["brief_result"] != before["brief_result"] || record["brief_writer"] != true || len(r.callsOf("agent prompt rev-d")) > 1 {
		t.Error(done)
	}
}

func TestRerouteRefusesBeforeTheCloseWhenEveryRouteLeftIsMarked(t *testing.T) {
	r := newRerouteHerdr(t)
	before := r.briefed("rev-z", []string{"--read-only"})
	r.failOnQuota("rev-z")
	r.lane([]string{"quota", "mark", "codex/gpt-6.2-sol", "--hours", "1"}, r.table)
	refused := r.reroute([]string{"rev-z"})
	if refused.code != 1 || !strings.Contains(refused.stderr, "rev-z: every route of role review after route 1 has a quota marker: codex / "+
		"gpt-6.2-sol (quota marker codex/gpt-6.2-sol until") || !strings.Contains(refused.stderr, "nothing was done") ||
		len(r.callsOf("pane close")) != 0 || r.record("rev-z")["generation"] != before["generation"] {
		t.Error(refused)
	}
}

func TestAReadOnlyLaneGetsNoGitStatusAndRouteNTakesThatEntry(t *testing.T) {
	r := newRerouteHerdr(t)
	r.briefed("rev-o", []string{"--read-only"})
	r.failOnQuota("rev-o")
	done := r.reroute([]string{"rev-o", "--route", "2"})
	prompt := lastOf(r.callsOf("agent prompt rev-o"))
	if done.code != 0 || !strings.Contains(done.stdout, "-> route 2/2 codex / gpt-6.2-sol: --route 2") ||
		!strings.Contains(prompt, "The previous lane rev-o stopped on its route's quota or credit limit") || strings.Contains(prompt, "git status") {
		t.Error(done)
	}
}

func TestRerouteRefusesWithoutAQuotaFailureARoleOrOnAWorkingLane(t *testing.T) {
	r := newRerouteHerdr(t)
	r.briefed("rev-n", []string{"--read-only"})
	if refused := r.reroute([]string{"rev-n"}); refused.code != 1 || !strings.Contains(refused.stderr,
		"rev-n: its last outcome is no recorded quota or credit failure") || !strings.Contains(refused.stderr, "pass --reason TEXT") {
		t.Fatal(refused)
	}
	if working := r.startRole("rev-w", []string{"--share-cwd"}, "FAKE_STATUS=working"); working.code != 0 {
		t.Fatal(working)
	}
	if busy := r.reroute([]string{"rev-w", "--reason", "by hand"}); busy.code != 1 || !strings.Contains(busy.stderr,
		"rev-w is working: lane reroute never moves a running lane") {
		t.Fatal(busy)
	}
	if plain := r.start("rev-k", []string{"--kind", "codex", "--cwd", r.cwd, "--share-cwd"}, r.table); plain.code != 0 {
		t.Fatal(plain)
	}
	if unrouted := r.reroute([]string{"rev-k", "--reason", "by hand"}); unrouted.code != 1 || !strings.Contains(unrouted.stderr,
		"rev-k was started without --role") {
		t.Fatal(unrouted)
	}
	if missing := r.reroute([]string{"rev-x", "--reason", "by hand"}); missing.code != 1 || !strings.Contains(missing.stderr,
		"rev-x: no lane of that name is recorded here") {
		t.Fatal(missing)
	}
	if len(r.callsOf("pane close")) != 0 {
		t.Fatal(r.callsOf("pane close"))
	}
	for _, name := range []string{"rev-n", "rev-w", "rev-k"} {
		if !exists(r.lanes() + "/" + name + "/.meta/lane.json") {
			t.Error(name)
		}
	}
	forced := r.reroute([]string{"rev-n", "--reason", "its provider said so on its screen"})
	if forced.code != 0 || !strings.Contains(forced.stdout, "(lane reroute: rev-n failed on route 1: its provider said so on its screen)") ||
		r.record("rev-n")["kind"] != "codex" {
		t.Error(forced)
	}
}
