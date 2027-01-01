package lane

// tools/mux/tests/lane/test_lane_fallback.py: `lane start --role` along a role's route chain, and quota markers
// (#139, #221): the routing table, the plan and its flags, the preflight.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const legacyReview = "[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n\n" +
	"[roles.review.fallback]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n"

const codexEntry = "\n[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n"

// routingTables writes numbered routing tables in a temporary directory.
type routingTables struct {
	t     *testing.T
	dir   string
	count int
}

func newRoutingTables(t *testing.T) *routingTables { return &routingTables{t: t, dir: t.TempDir()} }

func (r *routingTables) table(text string) string {
	r.count++
	path := fmt.Sprintf("%s/routing-%d.toml", r.dir, r.count)
	os.WriteFile(path, []byte(text), 0o644)
	return path
}

func chainFields(chain []Route) string {
	var parts []string
	for _, route := range chain {
		parts = append(parts, route.Kind+"|"+route.Model+"|"+route.Effort)
	}
	return strings.Join(parts, ",")
}

func TestAChainIsReadInOrderAndOneRouteIsItsSugar(t *testing.T) {
	r := newRoutingTables(t)
	chains, err := LoadTable(r.table(reviewChain2 + codexEntry))
	if err != nil || chainFields(chains.Get("review")) != "pi|google-ai-ultra/gemini-4-neon|high,agy|gemini-4-neon-high|,codex|gpt-6.2-sol|" {
		t.Fatal(chains, err)
	}
	if sugar, _ := LoadTable(r.table("[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n")); chainFields(sugar.Get("review")) != "agy|gemini-4-neon-high|" {
		t.Fatal(sugar)
	}
	if inline, _ := LoadTable(r.table("[roles.review]\nclass = \"review\"\nroutes = [{kind = \"agy\", model = \"gemini-4-neon-high\"}, {kind = \"codex\", model = \"gpt-6.2-sol\"}]\n")); chainFields(inline.Get("review")) != "agy|gemini-4-neon-high|,codex|gpt-6.2-sol|" {
		t.Error(inline)
	}
}

func captureStderr(body func()) string {
	var buf bytes.Buffer
	kept := stderr
	stderr = &buf
	defer func() { stderr = kept }()
	body()
	return buf.String()
}

func TestALegacyFallbackIsReadAsAChainOfTwoWithADeprecationWarning(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table(legacyReview)
	var chains Chains
	warned := captureStderr(func() {
		chains, _ = LoadTable(path)
		LoadTable(path)
	})
	modern, _ := LoadTable(r.table(reviewChain2))
	if chainFields(chains.Get("review")) != chainFields(modern.Get("review")) || strings.Count(warned, "deprecated") != 1 ||
		!strings.Contains(warned, "warning: "+path+": [roles.review]: [roles.review.fallback] is deprecated and read as a chain of two routes for "+
			"this release only: move both routes to [[roles.review.routes]]") {
		t.Error(warned)
	}
}

func TestARefusedLegacyFallbackIsNamedAsWrittenAndNotWarnedAbout(t *testing.T) {
	r := newRoutingTables(t)
	primary := "[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n[roles.review.fallback]\nkind = \"pi\"\n"
	for _, test := range [][2]string{{"openrouter/openai/model-b", "[roles.review.fallback]: metered route pi openrouter/"},
		{"gemini-4-neon", "[roles.review.fallback]: a pi fallback is <provider>/<model>"}} {
		var err error
		warned := captureStderr(func() { _, err = LoadTable(r.table(primary + "model = \"" + test[0] + "\"\n")) })
		if err == nil || !strings.Contains(errText(err), test[1]) || strings.Contains(errText(err), "routes]") || warned != "" {
			t.Errorf("%s: %v %q", test[0], err, warned)
		}
	}
}

func TestChainRefusals(t *testing.T) {
	r := newRoutingTables(t)
	primary := "[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n"
	entry := "[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n"
	head := "[roles.review]\nclass = \"review\"\n\n" // every role declares its class (#649)
	seven := "[roles.review]\nclass = \"review\"\n\n"
	for n := range 7 {
		seven += fmt.Sprintf("[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"m%d\"\n", n)
	}
	cases := [][2]string{
		{primary + "[roles.review.fallback]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n", "identical to the role's own route"},
		{primary + "[roles.review.fallback]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\nfallback = \"codex\"\n", "unknown key(s) fallback"},
		{primary + "[roles.review.fallback]\nkind = \"agy\"\n[roles.review.fallback.fallback]\nkind = \"codex\"\n", "unknown key(s) fallback"},
		{primary + "fallback = \"agy\"\n", "[roles.review.fallback] must be a table"},
		{primary + "fallback = [{kind = \"agy\"}]\n", "[roles.review.fallback] must be a table"},
		{primary + entry, "mixes [[roles.review.routes]] with effort, kind, model"},
		{"[roles.review]\nclass = \"review\"\nkind = \"agy\"\nroutes = [{kind = \"codex\"}]\n", "mixes [[roles.review.routes]] with kind"},
		{head + "[roles.review.fallback]\nkind = \"agy\"\n\n" + entry, "mixes [[roles.review.routes]] with fallback"},
		{"[roles.review]\nclass = \"review\"\nroutes = []\n", "routes must be a non-empty array of route tables"},
		{"[roles.review]\nclass = \"review\"\nroutes = \"agy\"\n", "routes must be a non-empty array of route tables"},
		{"[roles.review]\nclass = \"review\"\nroutes = [[\"agy\"]]\n", "routes must be a non-empty array of route tables"},
		{seven, "7 routes: a chain has at most 6"},
		{head + entry + "[[roles.review.routes]]\nkind = \"codex\"\n" + entry, "[roles.review.routes] entry 3 is identical to entry 1"},
		{head + entry + "[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\nfallback = \"codex\"\n", "entry 2: unknown key(s) fallback"},
		{head + entry + "[[roles.review.routes]]\nkind = \"agy\"\n[roles.review.routes.fallback]\nkind = \"codex\"\n", "entry 2: unknown key(s) fallback"},
		{head + entry + "[[roles.review.routes]]\nkind = \"agy\"\nalternative = \"codex\"\n", "unknown key(s) alternative"},
		{head + entry + "[[roles.review.routes]]\nmodel = \"x\"\n", "kind is required"},
		{head + entry + "[[roles.review.routes]]\nkind = \"gemini\"\n", "unknown kind gemini"},
		{head + entry + "[[roles.review.routes]]\nkind = \"agy\"\neffort = \"max\"\n", "effort max is refused"},
		{head + entry + "[[roles.review.routes]]\nkind = \"agy\"\nmodel = [\"a\", \"b\"]\n", "model must be a non-empty string"},
		{head + entry + "[[roles.review.routes]]\nkind = \"pi\"\n", "a pi route needs a model"},
	}
	for _, model := range []string{"gemini-4-neon", "/gemini-4-neon", "google-ai-ultra/", " google-ai-ultra/gemini-4-neon", "google-ai-ultra/gemini 4",
		"google-ai-ultra /gemini-4-neon"} {
		cases = append(cases, [2]string{head + entry + "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"" + model + "\"\n", "entry 2: a pi fallback is <provider>/<model>"})
	}
	for _, provider := range []string{"openrouter", "anthropic", "openai", "zai", "google", "google-vertex", "amazon-bedrock", "xai", "my-proxy", "OpenRouter"} {
		cases = append(cases, [2]string{head + entry + "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"" + provider + "/gpt-some-model\"\n",
			"entry 2: metered route pi " + provider + "/gpt-some-model (provider " + provider + " is no subscription"})
	}
	for _, test := range cases {
		var err error
		captureStderr(func() { _, err = LoadTable(r.table(test[0])) })
		if err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[1], err)
		}
	}
	listed := "[billing]\nmetered = \"listed\"\n[[billing.listed]]\nrole = \"review\"\nprovider = \"zai\"\nmodel = \"gpt-m\"\n"
	// Entry 1 is metered only before a metered entry (TestAMeteredEntryBeforeASubscriptionOneRefusesTheTable).
	for _, test := range [][3]string{{"openai-codex/gpt-6.2-sol", "", "google-ai-ultra"}, {"google-ai-ultra/gemini-4-carbon", "", "openai-codex"},
		{"OpenAI-Codex/gpt-6.2-sol", "", "google-ai-ultra"}, {"zai/gpt-m", listed, "openrouter"}, {"zai/gpt-m:high", listed, "openrouter"}} {
		allowed, err := LoadTable(r.table(test[1] + head + "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"" + test[2] + "/gpt-some-model\"\n" +
			"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"" + test[0] + "\"\n"))
		if err != nil || allowed.Get("review")[1].Model != test[0] {
			t.Errorf("%s: %v", test[0], err)
		}
	}
}

// planOf is the plan of role review with flags.
func planOf(path string, change func(*RoleArgs)) (*RoutePlan, error) {
	args := &RoleArgs{Role: "review", Author: []string{"other"}}
	if change != nil {
		change(args)
	}
	return Plan(args, path)
}

func intPtr(n int) *int { return &n }

func TestThePlanNeverChangesArgsAndSaysHowItWalks(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table(reviewChain2)
	args := &RoleArgs{Role: "review", Author: []string{"other"}}
	found, err := Plan(args, path)
	if err != nil || args.Kind != "" || found.Mode != "auto" || found.OffReason != "" || found.Pinned != 0 ||
		found.Line(0) != "role review: pi / google-ai-ultra/gemini-4-neon / high (from "+path+")" ||
		found.Line(1) != "role review route 2/2: agy / gemini-4-neon-high (from "+path+")" {
		t.Fatal(found, err)
	}
	if pinned, _ := planOf(path, func(a *RoleArgs) { a.Route = intPtr(2) }); pinned.Mode != "pinned" || pinned.OffReason != "--route 2" || pinned.Pinned != 1 {
		t.Fatal(pinned)
	}
	if first, _ := planOf(path, func(a *RoleArgs) { a.Route = intPtr(1) }); first.Mode != "pinned" || first.Pinned != 0 {
		t.Fatal(first)
	}
	if off, _ := planOf(path, func(a *RoleArgs) { a.NoFallback = true }); off.Mode != "off" || off.OffReason != "--no-fallback" {
		t.Fatal(off)
	}
	explicit, _ := planOf(path, func(a *RoleArgs) { a.Effort, a.HasEffort = "medium", true })
	if explicit.Mode != "off" || explicit.Primary().Effort != "medium" || explicit.Routes[1].Model != "gemini-4-neon-high" ||
		!strings.Contains(explicit.OffReason, "explicit --effort pin route 1") {
		t.Fatal(explicit)
	}
	session := "sess-1"
	if resumed, _ := planOf(path, func(a *RoleArgs) { a.Resume = &session }); resumed.Mode != "off" {
		t.Fatal(resumed)
	}
	bare := r.table("[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n")
	if none, _ := planOf(bare, nil); none.Mode != "off" || none.OffReason != "none declared" {
		t.Error(none)
	}
}

func TestFlagRefusals(t *testing.T) {
	r := newRoutingTables(t)
	path, bare := r.table(reviewChain2), r.table("[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n")
	session := "sess-1"
	for _, test := range []struct {
		path   string
		change func(*RoleArgs)
		words  string
	}{
		{path, func(a *RoleArgs) { a.Route, a.NoFallback = intPtr(2), true }, "exclude each other"},
		{path, func(a *RoleArgs) { a.Role, a.Route = "", intPtr(2) }, "need --role"},
		{path, func(a *RoleArgs) { a.Role, a.NoFallback = "", true }, "need --role"},
		{path, func(a *RoleArgs) { a.Route, a.Resume = intPtr(2), &session }, "refused with --resume"},
		{path, func(a *RoleArgs) { a.NoFallback, a.Resume = true, &session }, "refused with --resume"},
		{path, func(a *RoleArgs) { a.Route = intPtr(3) }, "--route 3: role review's chain in"},
		{path, func(a *RoleArgs) { a.Route = intPtr(0) }, "has 2 route(s) (1..2)"},
		{bare, func(a *RoleArgs) { a.Route = intPtr(2) }, "has 1 route(s)"},
		{path, func(a *RoleArgs) { a.Route, a.Model, a.HasModel = intPtr(2), "x", true }, "drop --kind, --model and --effort"},
		{path, func(a *RoleArgs) { a.Route, a.Kind, a.HasKind = intPtr(2), "pi", true }, "drop --kind, --model and --effort"},
		{path, func(a *RoleArgs) { a.Fallback = true }, "--fallback is retired (#221)"},
		{path, func(a *RoleArgs) { a.Role, a.Fallback = "", true }, "--route N starts its entry N as it is"},
	} {
		if _, err := planOf(test.path, test.change); err == nil || !strings.Contains(errText(err), test.words) {
			t.Errorf("%q: %v", test.words, err)
		}
	}
}

// preflightOutcome is Preflight's verdict with the login command answering code, out and err (or failing to run).
func preflightOutcome(t *testing.T, kind string, code int, out, errOut string, raises error) string {
	saved := preflightRun
	defer func() { preflightRun = saved }()
	preflightRun = func([]string, time.Duration, []string) (int, string, string, error) { return code, out, errOut, raises }
	_, err := Preflight(kind, "p/m", false)
	var lane *LaneError
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &lane) && lane.Kind == loginFailedErr:
		return "login"
	case errors.As(err, &lane):
		return "other"
	}
	t.Fatal(err)
	return ""
}

func TestPositiveLoggedOutAnswers(t *testing.T) {
	for _, test := range []struct {
		kind           string
		code           int
		out, errOutput string
	}{
		{"pi", 1, `{"status":"not_ready","provider":"google-ai-ultra","reason":"missing_credentials"}`, ""},
		{"pi", 1, "Warning: an old setting\n{\"status\": \"not_ready\"}", ""}, {"pi", 1, `{"loggedIn": false}`, ""},
		{"claude", 0, `{"loggedIn": false}`, ""}, {"claude", 1, "{\n  \"loggedIn\": false,\n  \"authMethod\": \"none\"\n}", ""},
		{"claude", 1, "", "Not logged in. Run claude auth login."}, {"codex", 1, "Not logged in", ""}, {"codex", 0, "", "Not logged in"},
		{"agy", 1, "", "You are not logged into Antigravity."}, {"agy", 0, "", ""},
	} {
		if got := preflightOutcome(t, test.kind, test.code, test.out, test.errOutput, nil); got != "login" {
			t.Errorf("%+v: %s", test, got)
		}
	}
}

func TestAnyOtherFailureIsNoLoginAnswer(t *testing.T) {
	type answer struct {
		kind           string
		code           int
		out, errOutput string
	}
	cases := []answer{{"pi", 2, `{"status": "invalid"}`, ""}, {"pi", 2, "", "Error: Failed to resolve credential"},
		{"pi", 1, "", "Error: Cannot find module 'undici'"}, {"pi", 1, "", "error: unknown command 'auth'"}, {"pi", 1, `{"status": "ready"}`, ""},
		{"pi", 1, "[1, 2]", ""}, {"claude", 1, "", "Error: unknown option '--bogus'"}, {"claude", 1, "", "Error: getaddrinfo ENOTFOUND api.anthropic.com"},
		{"claude", 1, `{"loggedIn": true}`, "TLS handshake failed"}, {"claude", 2, `{"loggedIn": false}`, ""},
		{"codex", 1, "", "Error loading config.toml: invalid type"}, {"codex", 2, "", "error: unexpected argument 'status'"}, {"codex", 2, "Not logged in", ""},
		{"agy", 2, "", "Usage: agy models [flags]"}, {"agy", 1, "", "Error: connection refused"}, {"agy", 2, "", ""},
		{"claude", 127, "", "claude: not found"}, {"claude", 126, "", "permission denied"}}
	for _, kind := range []string{"pi", "claude", "codex", "agy"} {
		for _, code := range []int{-9, -11, -15, 130, 137, 139, 143} {
			out := ""
			if kind == "pi" {
				out = `{"status": "not_ready"}`
			}
			cases = append(cases, answer{kind, code, out, "Not logged in"})
		}
	}
	for _, test := range cases {
		if got := preflightOutcome(t, test.kind, test.code, test.out, test.errOutput, nil); got != "other" {
			t.Errorf("%+v: %s", test, got)
		}
	}
	if got := preflightOutcome(t, "claude", 0, "", "", &os.PathError{Op: "exec", Path: "claude", Err: os.ErrNotExist}); got != "other" {
		t.Error("no CLI:", got)
	}
	if got := preflightOutcome(t, "claude", 0, "", "", context.DeadlineExceeded); got != "other" {
		t.Error("timeout:", got)
	}
}

func TestAUsableLogin(t *testing.T) {
	for _, test := range [][2]string{{"pi", `{"status": "ready"}`}, {"claude", `{"loggedIn": true}`}, {"codex", "Logged in using ChatGPT"},
		{"agy", "gemini-4-neon-high\tGemini 4 Neon"}} {
		if got := preflightOutcome(t, test[0], 0, test[1], "", nil); got != "ok" {
			t.Errorf("%s: %s", test[0], got)
		}
	}
}

func TestTheFailureSaysWhichItIs(t *testing.T) {
	saved := preflightRun
	t.Cleanup(func() { preflightRun = saved })
	preflightRun = func([]string, time.Duration, []string) (int, string, string, error) { return 137, "", "Killed", nil }
	_, err := Preflight("codex", "", false)
	var lane *LaneError
	if !errors.As(err, &lane) || lane.Kind == loginFailedErr || errText(err) != "codex: login check failed (exit 137, no logged-out answer): Killed" {
		t.Error(err)
	}
}

// Take keeps a model or effort given empty as given (#310, PR #323's re-review: Python's take keeps "" apart from None):
// the start refuses or forwards it as given; a route's model the table leaves out is not given.
func TestTakeKeepsAModelOrEffortGivenEmptyAsGiven(t *testing.T) {
	r := newRoutingTables(t)
	// writer, not review: a review refuses a model chosen by hand (#370), an empty one included
	path := r.table("[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-a\"\n")
	args := &RoleArgs{Role: "writer", HasModel: true, HasEffort: true}
	plan, err := Plan(args, path)
	if err != nil {
		t.Fatal(err)
	}
	Take(args, plan.Primary())
	if args.Model != "" || !args.HasModel || nonEmpty(args.Model, args.HasModel) == nil {
		t.Errorf("an empty --model: %q given %v", args.Model, args.HasModel)
	}
	if args.Effort != "" || !args.HasEffort {
		t.Errorf("an empty --effort: %q given %v", args.Effort, args.HasEffort)
	}
	bare := &RoleArgs{}
	Take(bare, Route{Kind: "agy"})
	if bare.HasModel || bare.HasEffort {
		t.Errorf("a table route without model or effort: %+v", bare)
	}
}
