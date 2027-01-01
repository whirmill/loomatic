package lane

// tools/mux/tests/lane/test_lane_billing.py: lane start's billing settings (#160): the routing table's [billing]
// (`metered`, `max_effort`, [[billing.listed]]) and the one validator every attempted route passes.

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

const billingListed = "\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/model-a\"\n"

const billingRoutes = "[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"openrouter-alt/openai/model-a\"\neffort = \"high\"\n\n" +
	"[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\neffort = \"medium\"\n"

// billingOthers is billingRoutes without its review route, with a writer: a metered-only review chain covers no
// writer or coordinator vendor, so a table holding both is refused (#415).
const billingOthers = "[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\neffort = \"medium\"\n\n" +
	"[roles.writer]\nclass = \"write\"\nkind = \"claude\"\neffort = \"high\"\n"

func billingTable(metered, extra, routes string) string {
	billing := ""
	if metered != "" {
		billing = "[billing]\nmetered = \"" + metered + "\"\n"
	}
	return billing + extra + "\n" + routes
}

// billingStart is one start, its calls alone in the call log ("" text and absent: no table).
func (l *lifecycle) billingStart(name string, text string, present bool, flags ...string) laneRun {
	os.Remove(l.calls)
	return l.start(name, append(flags, "--cwd", l.cwd, "--share-cwd"), "FAKE_BUDGET=50", l.routing(text, present))
}

// refusedBefore is whether the start was refused before any login check, pane or record.
func (l *lifecycle) refusedBefore(t *testing.T, done laneRun, words, lane string) {
	t.Helper()
	if done.code == 0 || !strings.Contains(done.stderr, words) || len(l.callsOf("tab create")) != 0 ||
		strings.Contains(fileText(l.calls), "pi auth check") || exists(l.lanes()+"/"+lane+"/.meta/lane.json") {
		t.Errorf("%q: %s", words, done)
	}
}

func TestEachMeteredModeOnAnApprovedAndAnUnapprovedRoute(t *testing.T) {
	l := newLifecycle(t)
	subscription := []string{"--role", "ops"}
	listed := []string{"--role", "review", "--author", "other"}
	unlisted := []string{"--kind", "pi", "--model", "zai/glm-5.3-flash", "--effort", "high"}
	for _, mode := range []struct {
		name     string
		outcomes [3]bool
	}{{"deny", [3]bool{true, false, false}}, {"listed", [3]bool{true, true, false}}, {"allow", [3]bool{true, true, true}}} {
		for index, flags := range [][]string{subscription, listed, unlisted} {
			name := fmt.Sprintf("lane-%s-%d-%s", mode.name, len(flags), flags[1][:min(3, len(flags[1]))])
			done := l.billingStart(name, billingTable(mode.name, billingListed, billingRoutes), true, flags...)
			if !mode.outcomes[index] {
				l.refusedBefore(t, done, `is refused: metered = "`+mode.name+`"`, name)
				continue
			}
			if done.code != 0 || !strings.Contains(fileText(l.calls), "pi auth check") {
				t.Fatalf("%s %v: %s", mode.name, flags, done)
			}
			if index > 0 && !strings.Contains(done.stdout, `allowed (metered = "`+mode.name+`"`) {
				t.Errorf("%s %v: %s", mode.name, flags, done)
			}
			if index == 0 && strings.Contains(done.stdout, "billing:") {
				t.Errorf("%s %v: %s", mode.name, flags, done)
			}
		}
	}
	l.refusedBefore(t, l.billingStart("lane-z", "", false, unlisted...), `metered = "deny" (the default billing settings`, "lane-z")
}

func TestTheListedReviewRoutePassesAndItsVariantsAreRefused(t *testing.T) {
	l := newLifecycle(t)
	listed := billingTable("listed", billingListed, billingRoutes)
	coordinator := billingTable("listed", billingListed, billingOthers+"\n[roles.coordinator]\nclass = \"coordinate\"\nkind = \"pi\"\nmodel = \"openrouter-alt/openai/model-a\"\n")
	done := l.billingStart("rev-a", listed, true, "--role", "review", "--author", "other")
	record := l.record("rev-a")
	if done.code != 0 || !strings.Contains(fileText(l.calls), "pi auth check --model openrouter-alt/openai/model-a --json --no-refresh") ||
		record["kind"] != "pi" || record["model"] != "openrouter-alt/openai/model-a" || record["role"] != "review" {
		t.Fatal(done)
	}
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--role", "coordinator"}, "no [[billing.listed]] has role coordinator"},
		// an unlisted model off the chain: refused earlier, as a review model chosen by hand (#370)
		{[]string{"--role", "review", "--author", "other", "--model", "openrouter-alt/openai/model-b"}, "is no route of role review's chain"},
		// a bare --model of a listed review model: refused earlier, naming --kind pi --model (#370 review)
		{[]string{"--role", "review", "--author", "other", "--model", "openrouter-alt/openai/model-a"}, "starts only as --kind pi --model"},
		{[]string{"--role", "review", "--author", "other", "--effort", "medium"}, "explicit --effort override"},
		{[]string{"--kind", "pi", "--model", "openrouter-alt/openai/model-a"}, "started without --role"},
		{[]string{"--role", "review", "--author", "other", "--resume", "s-1"}, "--resume is never a listed route"},
	} {
		table := listed
		if test.flags[1] == "coordinator" {
			table = coordinator
		}
		l.refusedBefore(t, l.billingStart("lane-z", table, true, test.flags...), test.words, "lane-z")
	}
}

func TestMaxEffortDefaultsToHighAndARaisedValueAllowsMore(t *testing.T) {
	l := newLifecycle(t)
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--kind", "claude", "--effort", "xhigh"}, "effort xhigh is above max_effort high"},
		{[]string{"--kind", "codex", "--effort", "max"}, "effort max is above max_effort high"},
		{[]string{"--kind", "pi", "--model", "openai-codex/gpt-6.2-sol:xhigh"}, "pi thinking suffix xhigh is above max_effort high"},
		{[]string{"--kind", "pi", "--model", "openai-codex/gpt-6.2-sol", "--effort", "xhigh"}, "effort xhigh is above max_effort high"},
		{[]string{"--kind", "claude", "--effort", "ultra"}, "unknown effort ultra"},
		{[]string{"--kind", "codex", "--effort", ""}, "unknown effort  (known: "}, // given empty: refused as Python (review B)
	} {
		l.refusedBefore(t, l.billingStart("lane-z", "", false, test.flags...), test.words, "lane-z")
		l.refusedBefore(t, l.billingStart("lane-z", billingRoutes, true, test.flags...), test.words, "lane-z")
	}
	// On a role's route too: Take keeps the --effort given empty, so the check refuses it (re-review #1).
	for _, role := range []string{"writer", "ops"} {
		l.refusedBefore(t, l.billingStart("lane-z", billingOthers, true, "--role", role, "--effort", ""), "unknown effort  (known: ", "lane-z")
	}
	raised := "[billing]\nmax_effort = \"xhigh\"\n" + billingOthers + "\n[roles.coordinator]\nclass = \"coordinate\"\nkind = \"claude\"\neffort = \"xhigh\"\n"
	for _, test := range []struct {
		name  string
		flags []string
	}{{"lane-x", []string{"--kind", "claude", "--effort", "xhigh"}},
		{"lane-y", []string{"--kind", "pi", "--model", "openai-codex/gpt-6.2-sol:xhigh"}}, {"lane-c", []string{"--role", "coordinator"}}} {
		if done := l.billingStart(test.name, raised, true, test.flags...); done.code != 0 {
			t.Errorf("%v: %s", test.flags, done)
		}
	}
	l.refusedBefore(t, l.billingStart("lane-z", raised, true, "--kind", "claude", "--effort", "max"),
		"effort max is above max_effort xhigh", "lane-z")
	l.refusedBefore(t, l.billingStart("lane-z", "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\neffort = \"xhigh\"\n", true, "--role", "writer"),
		"effort xhigh is refused: above max_effort high", "lane-z")
}

func TestAnAmbiguousOrUnresolvablePiRouteIsAlwaysRefused(t *testing.T) {
	l := newLifecycle(t)
	for _, test := range []struct {
		flags []string
		words string
	}{{[]string{"--kind", "pi"}, "--model must be <provider>/<model>"},
		{[]string{"--kind", "pi", "--model", "glm-5.3-flash"}, "--model must be <provider>/<model>"},
		{[]string{"--kind", "pi", "--resume", "s-1"}, "an unresolvable resumed route is refused"}} {
		l.refusedBefore(t, l.billingStart("lane-z", billingTable("allow", "", billingRoutes), true, test.flags...), test.words, "lane-z")
	}
}

const reviewChain = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n[[roles.review.routes]]\n" +
	"kind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon:xhigh\"\n"

func TestAChainEntryPassesTheSameValidator(t *testing.T) {
	l := newLifecycle(t)
	legacy := "[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n[roles.review.fallback]\n" +
		"kind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon:xhigh\"\n"
	for _, text := range []string{reviewChain, legacy} {
		l.refusedBefore(t, l.billingStart("lane-z", text, true, "--role", "review", "--author", "other", "--route", "2"),
			"pi thinking suffix xhigh is above max_effort high", "lane-z")
	}
	if marked := l.lane([]string{"quota", "mark", "agy/gemini-4-neon-high", "--hours", "1"}, l.routing(reviewChain, true)); marked.code != 0 {
		t.Fatal(marked)
	}
	l.refusedBefore(t, l.billingStart("lane-z", reviewChain, true, "--role", "review", "--author", "other"), "pi thinking suffix xhigh is above max_effort high",
		"lane-z")
}

// billingChain is a table whose review role is a chain of entries ("kind model"), the ops route beside it.
func billingChain(mode, listed string, entries ...string) string {
	routes := "[roles.review]\nclass = \"review\"\n\n"
	for _, entry := range entries {
		kind, model, _ := strings.Cut(entry, " ")
		routes += "[[roles.review.routes]]\nkind = \"" + kind + "\"\nmodel = \"" + model + "\"\n\n"
	}
	return "[billing]\nmetered = \"" + mode + "\"\n" + listed + "\n" + routes +
		"[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\neffort = \"medium\"\n"
}

func TestAListedMeteredEntryIsTakenByTheWalkAndReportedWithItsBilling(t *testing.T) {
	l := newLifecycle(t)
	text := billingChain("listed", billingListed, "agy gemini-4-neon-high", "pi openrouter-alt/openai/model-a")
	if marked := l.lane([]string{"quota", "mark", "review", "--hours", "1"}, l.routing(text, true)); marked.code != 0 {
		t.Fatal(marked)
	}
	done := l.billingStart("rev-m", text, true, "--role", "review", "--author", "other")
	lines := strings.Split(done.stdout, "\n")
	at := -1
	for index, line := range lines {
		if strings.HasPrefix(line, "FALLBACK:") {
			at = index
		}
	}
	if done.code != 0 || at < 0 || !strings.Contains(lines[at], "FALLBACK: role review: agy / gemini-4-neon-high -> route 2/2 pi / "+
		"openrouter-alt/openai/model-a: skipped agy / gemini-4-neon-high (quota marker agy/gemini-4-neon-high until") ||
		!strings.HasPrefix(lines[at+1], "billing: metered route pi openrouter-alt/openai/model-a ") ||
		!strings.Contains(lines[at+1], `allowed (metered = "listed"`) ||
		!strings.HasPrefix(lines[at+2], "role review route 2/2: pi / openrouter-alt/openai/model-a") {
		t.Fatal(done)
	}
	record := l.record("rev-m")
	route := record["route"].(map[string]any)
	skipped := anyList(route["skipped"])
	if record["kind"] != "pi" || record["model"] != "openrouter-alt/openai/model-a" || route["index"] != 2.0 || route["of"] != 2.0 ||
		len(skipped) != 1 || jsonvalue.Dump(skipped[0].(map[string]any)["route"]) != `{"kind": "agy", "model": "gemini-4-neon-high"}` {
		t.Errorf("%v", record)
	}
}

var _ = gokit.Env
var _ = io.Discard
var _ = toml.Decode
