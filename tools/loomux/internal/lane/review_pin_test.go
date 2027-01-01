package lane

// #370: a review's harness and model are never chosen by hand. `lane start --role review` refuses an explicit --kind or
// --model that is no route of the review chain and no [[billing.listed]] review model, naming `lane route review`, on
// Herdr and on Rex alike; other roles keep their explicit flags.

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const reviewPinRoutes = `[roles.review]
class = "review"

[[roles.review.routes]]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[[roles.review.routes]]
kind = "agy"
model = "gemini-4-neon-high"

[roles.writer]
class = "write"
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

// One engine test for the Herdr and the Rex twin (#469).
func TestAReviewStartRefusesAHarnessOrModelChosenByHand(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(reviewPinRoutes)
		for _, test := range reviewPinRefusals {
			code, out, errs := e.start(checks, "lane-z", append([]string{"--role", "review", "--author", "other"},
				test.flags...)...)
			e.refusedBefore(t, checks, code, out, errs, test.words, "lane-z")
			if !strings.Contains(errs, "`lane route review`") {
				t.Errorf("%v: %d %s %s", test.flags, code, out, errs)
			}
		}
		// Route 1's own kind or model is no choice by hand; another role keeps its explicit flags.
		for name, flags := range map[string][]string{
			"rev-kind":  {"--role", "review", "--author", "other", "--kind", "claude"},
			"rev-model": {"--role", "review", "--author", "other", "--model", "claude-opus-5-5"},
			"wr-model":  {"--role", "writer", "--model", "claude-haiku-5-5"},
		} {
			code, out, errs := e.start(checks, name, flags...)
			if code != 0 || jsonvalue.Str(e.startRecord(name).Value("kind")) != "claude" ||
				(name == "rev-kind" && !strings.Contains(out, "role review: claude / claude-opus-5-5 / high")) {
				t.Errorf("%v: %d %s %s", flags, code, out, errs)
			}
		}
	})
}

// A listed review model is taken only as `--kind pi --model` (#370 review): a bare --model of it is refused naming that
// form, its thinking suffix aside; route 1's own model passes, an unlisted one is refused.
func TestAListedReviewModelIsNoHandChoice(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table("[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/model-c\"\n\n" +
		"[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"google/gemini-4-neon\"\neffort = \"high\"\n")
	for model, words := range map[string]string{
		"openrouter-alt/openai/model-c":      "starts only as --kind pi --model openrouter-alt/openai/model-c",
		"openrouter-alt/openai/model-c:high": "starts only as --kind pi --model openrouter-alt/openai/model-c:high",
		"google/gemini-4-neon:medium":        "",
		"openai-codex/gpt-6.3-luna":          "is no route of role review's chain",
		"openrouter-alt/openai/model-d":      "is no route of role review's chain",
	} {
		_, err := Plan(&RoleArgs{Role: "review", Author: []string{"other"}, Model: model, HasModel: true}, path)
		if (err == nil) != (words == "") || err != nil && (!strings.Contains(errText(err), words) ||
			!strings.Contains(errText(err), "`lane route review`")) {
			t.Errorf("%s: %v", model, err)
		}
	}
	plan, err := Plan(&RoleArgs{Role: "review", Author: []string{"other"}, Kind: "pi", HasKind: true, Model: "openrouter-alt/openai/model-c",
		HasModel: true}, path)
	if err != nil || !plan.Listed || plan.Routes[0].Model != "openrouter-alt/openai/model-c" {
		t.Errorf("--kind pi --model openrouter-alt/openai/model-c: %v %v", plan, err)
	}
}

// A review chain with two routes of one kind: route 2's model, given alone or with that kind, is pointed to --route 2
// (never route 1 with route 2's model and route 1's effort); route 1's model passes (#370 review).
func TestAReviewModelOfALaterRouteOfRoute1sKindIsPointedToItsRoute(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table("[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n\n" +
		"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-sonnet-5-5\"\neffort = \"medium\"\n\n" +
		"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n\n" +
		"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\neffort = \"medium\"\n")
	for _, test := range []struct {
		args  RoleArgs
		words string
	}{
		{RoleArgs{Model: "claude-sonnet-5-5", HasModel: true}, "--model claude-sonnet-5-5 is route 2"},
		{RoleArgs{Kind: "claude", HasKind: true, Model: "claude-sonnet-5-5", HasModel: true}, "start it with --route 2"},
		{RoleArgs{Kind: "pi", HasKind: true}, "--kind pi is route 3"},
		{RoleArgs{Kind: "pi", HasKind: true, Model: "openai-codex/gpt-6.2-sol", HasModel: true}, "start it with --route 4"},
		{RoleArgs{Model: "claude-opus-5-5", HasModel: true}, ""},
		{RoleArgs{Kind: "claude", HasKind: true}, ""},
	} {
		test.args.Role, test.args.Author = "review", []string{"other"}
		plan, err := Plan(&test.args, path)
		if test.words == "" {
			if err != nil || plan.Routes[0].Model != "claude-opus-5-5" || plan.Routes[0].Effort != "high" {
				t.Errorf("%+v: %v %v", test.args, plan, err)
			}
		} else if err == nil || !strings.Contains(errText(err), test.words) ||
			!strings.Contains(errText(err), "`lane route review`") {
			t.Errorf("%+v: %v %v", test.args, plan, err)
		}
	}
}

// A bare `--model <listed review model>` is refused before anything is created, naming `--kind pi --model` and `lane
// route review` (never a billing refusal), whatever `metered` says and whatever route 1's kind; `--kind pi --model` of
// it starts. A chain with no Pi route refuses both, naming the missing Pi route (#370 review).
func TestABareListedReviewModelIsRefusedNamingKindPiBeforeTheBillingCheck(t *testing.T) {
	l := newLifecycle(t)
	piFirst := billingTable("listed", billingListed, billingRoutes)
	for _, test := range []struct {
		text, model, words string
	}{
		{piFirst, "openrouter-alt/openai/model-a", "starts only as --kind pi --model openrouter-alt/openai/model-a"},
		{billingTable("allow", billingListed, billingRoutes), "openrouter-alt/openai/model-a", "starts only as --kind pi"},
		{reviewListedRoutes("listed", true), "openrouter-alt/openai/gpt-6.2-sol", "starts only as --kind pi --model"},
		{reviewListedRoutes("listed", false), "openrouter-alt/openai/gpt-6.2-sol", "has no Pi route to take it"},
	} {
		done := l.billingStart("lane-z", test.text, true, "--role", "review", "--author", "other", "--model", test.model)
		l.refusedBefore(t, done, test.words, "lane-z")
		if !strings.Contains(done.stderr, "`lane route review`") || strings.Contains(done.stderr, "override") ||
			strings.Contains(done.stderr, "is refused: metered") {
			t.Errorf("%s: %s", test.model, done)
		}
	}
	done := l.billingStart("rev-a", piFirst, true, "--role", "review", "--author", "other", "--kind", "pi", "--model",
		"openrouter-alt/openai/model-a")
	if done.code != 0 || !strings.Contains(done.stdout, `allowed (metered = "listed"`) ||
		!strings.Contains(fileText(l.calls), "pi auth check --model openrouter-alt/openai/model-a --json --no-refresh") {
		t.Fatal(done)
	}
	l.refusedBefore(t, l.billingStart("lane-z", reviewListedRoutes("listed", false), true, "--role", "review", "--author", "other", "--kind",
		"pi", "--model", "openrouter-alt/openai/gpt-6.2-sol"), "has no Pi route to take it", "lane-z")
}

// reviewListedRoutes is a review chain with agy as route 1 and a Pi subscription route, and two listed pay-per-use
// review models (the owner's OpenAI reviews through Pi, after the subscriptions).
func reviewListedRoutes(metered string, piRoute bool) string {
	text := "[billing]\nmetered = \"" + metered + "\"\n\n" +
		"[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/gpt-6.2-sol\"\n\n" +
		"[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/gpt-6.3-astra\"\n\n" +
		"[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n"
	if piRoute {
		text += "\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n"
	}
	return text
}

// An explicit `--kind pi --model <listed review model>` starts that route, metered and reported, whatever route 1's
// kind, when the review chain has a Pi route; the billing checks still apply, and unlisted models and other kinds stay
// refused.
func TestAReviewStartTakesAListedPiModelWhenTheChainHasAPiRoute(t *testing.T) {
	l := newLifecycle(t)
	listed := reviewListedRoutes("listed", true)
	for name, model := range map[string]string{"rev-sol": "openrouter-alt/openai/gpt-6.2-sol",
		"rev-astra": "openrouter-alt/openai/gpt-6.3-astra"} {
		done := l.billingStart(name, listed, true, "--role", "review", "--author", "other", "--kind", "pi", "--model", model)
		if done.code != 0 {
			t.Errorf("%s refused: %s", model, done)
			continue
		}
		record := l.record(name)
		if !strings.Contains(done.stdout, "billing: metered route pi "+model) ||
			!strings.Contains(done.stdout, `allowed (metered = "listed"`) ||
			!strings.Contains(done.stdout, "role review: pi / "+model+" / high") ||
			!strings.Contains(done.stdout, "a [[billing.listed]] review model") ||
			!strings.Contains(fileText(l.calls), "pi auth check --model "+model+" --json --no-refresh") ||
			record["kind"] != "pi" || record["model"] != model || record["effort"] != "high" {
			t.Errorf("%s: %s %v", model, done, record)
		}
	}
	for _, test := range []struct {
		text  string
		flags []string
		words string
	}{
		{listed, []string{"--kind", "pi", "--model", "openrouter-alt/openai/gpt-6.4-luna"}, "no [[billing.listed]] review model"},
		{listed, []string{"--kind", "codex", "--model", "gpt-6.2-sol"}, "--kind codex --model gpt-6.2-sol is no route"},
		{listed, []string{"--kind", "claude"}, "--kind claude is no route"},
		{listed, []string{"--kind", "pi", "--model", "openrouter-alt/openai/gpt-6.2-sol:xhigh"},
			"pi thinking suffix xhigh is above max_effort high"},
		{listed, []string{"--kind", "pi", "--model", "openrouter-alt/openai/gpt-6.2-sol", "--effort", "medium"},
			"explicit --effort override"},
		{reviewListedRoutes("deny", true), []string{"--kind", "pi", "--model", "openrouter-alt/openai/gpt-6.2-sol"},
			`is refused: metered = "deny"`},
		{reviewListedRoutes("listed", false), []string{"--kind", "pi", "--model", "openrouter-alt/openai/gpt-6.2-sol"},
			"is a [[billing.listed]] review model, but role review's chain"},
	} {
		l.refusedBefore(t, l.billingStart("lane-z", test.text, true, append([]string{"--role", "review", "--author", "other"}, test.flags...)...),
			test.words, "lane-z")
	}
}
