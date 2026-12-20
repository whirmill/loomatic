package lane

// #370: a review's harness and model are never chosen by hand. `lane start --role review` refuses an explicit --kind or
// --model that is no route of the review chain and no [[billing.listed]] review model, naming `lane route review`, on
// Herdr and on Rex alike; other roles keep their explicit flags.

import (
	"os"
	"strings"
	"testing"
)

const reviewPinRoutes = `[[roles.review.routes]]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[[roles.review.routes]]
kind = "agy"
model = "gemini-4-neon-high"

[roles.writer]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"
`

// reviewPinRefusals are the hand-chosen review starts refused, each with the words its refusal names.
var reviewPinRefusals = []struct {
	flags []string
	words string
}{
	{[]string{"--kind", "codex"}, "--kind codex is no route of role review's chain"},
	{[]string{"--kind", "codex", "--model", "gpt-6.3-terra"}, "--kind codex --model gpt-6.3-terra is no route"},
	{[]string{"--model", "claude-haiku-5-5"}, "--model claude-haiku-5-5 is no route of role review's chain"},
	{[]string{"--kind", "pi", "--model", "openai-codex/gpt-6.3-luna"}, "no [[billing.listed]] review model"},
	{[]string{"--kind", "agy"}, "--kind agy is route 2 of role review's chain"},
	{[]string{"--kind", "agy", "--model", "gemini-4-neon-high"}, "start it with --route 2"},
}

func TestAReviewStartRefusesAHarnessOrModelChosenByHandOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	for _, test := range reviewPinRefusals {
		done := l.start("lane-z", append([]string{"--role", "review", "--cwd", l.cwd}, test.flags...),
			l.routing(reviewPinRoutes, true))
		if done.code == 0 || !strings.Contains(done.stderr, test.words) ||
			!strings.Contains(done.stderr, "`lane route review`") || len(l.callsOf("tab create")) != 0 ||
			exists(l.lanes()+"/lane-z/.meta/lane.json") {
			t.Errorf("%v: %s", test.flags, done)
		}
	}
	// Route 1's own kind or model is no choice by hand; another role keeps its explicit flags.
	for name, flags := range map[string][]string{
		"rev-kind":  {"--role", "review", "--kind", "claude"},
		"rev-model": {"--role", "review", "--model", "claude-opus-5-5"},
		"wr-model":  {"--role", "writer", "--model", "claude-haiku-5-5"},
	} {
		done := l.start(name, append(flags, "--cwd", l.cwd, "--share-cwd"), l.routing(reviewPinRoutes, true))
		if done.code != 0 || l.record(name)["kind"] != "claude" {
			t.Errorf("%v: %s", flags, done)
		}
	}
}

func TestAReviewStartRefusesAHarnessOrModelChosenByHandOnRex(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	seed(t, config, map[string]string{"loomux/routing.toml": reviewPinRoutes})
	for _, test := range reviewPinRefusals {
		done := f.lane(append([]string{"start", "lane-z", "--role", "review", "--cwd", f.cwd}, test.flags...),
			"FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
		if _, err := os.Stat(f.lanes + "/lane-z/.meta/lane.json"); done.code == 0 ||
			!strings.Contains(done.stderr, test.words) || !strings.Contains(done.stderr, "`lane route review`") ||
			len(f.calls()) != 0 || err == nil {
			t.Errorf("%v: %s", test.flags, done)
		}
	}
	done := f.lane([]string{"start", "lane-r", "--role", "review", "--kind", "claude", "--cwd", f.cwd},
		"FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
	if done.code != 0 || !strings.Contains(done.stdout, "role review: claude / claude-opus-5-5 / high") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-r"))
	}
}

// A listed review model passes on route 1's Pi kind, its thinking suffix aside; an unlisted one is refused.
func TestAListedReviewModelIsNoHandChoice(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table("[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"vendor/model-c\"\n\n" +
		"[roles.review]\nkind = \"pi\"\nmodel = \"google/gemini-4-neon\"\neffort = \"high\"\n")
	for model, allowed := range map[string]bool{
		"openrouter-alt/vendor/model-c":      true,
		"openrouter-alt/vendor/model-c:high": true,
		"google/gemini-4-neon:medium":        true,
		"openai-codex/gpt-6.3-luna":          false,
		"openrouter-alt/vendor/model-d":      false,
	} {
		_, err := Plan(&RoleArgs{Role: "review", Model: model, HasModel: true}, path)
		if (err == nil) != allowed || err != nil && !strings.Contains(errText(err), "`lane route review`") {
			t.Errorf("%s: %v", model, err)
		}
	}
}
