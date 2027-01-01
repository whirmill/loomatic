package lane

// #644: several OpenAI accounts through [billing.pi_aliases]: the parser, the alias-aware metered classification at
// its one choke point (MeteredRoute/meteredEntry) and every caller, the one billing snapshot of a start, and
// `lane route --pi-aliases`, the Pi side's one reader.

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	aliasBilling = "[billing]\nmetered = \"deny\"\n\n[billing.pi_aliases]\nopenai-codex-work = \"openai-codex\"\n\n"
	aliasReview  = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex-work/gpt-6.2-sol\"\n\n"
	claudeWriter = "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n"
)

func TestPiAliasesAreReadFromBillingAndCheckedKeyAndTarget(t *testing.T) {
	r := newRoutingTables(t)
	billing, err := LoadBilling(r.table(aliasBilling + "openai-codex-second-2 = \"openai-codex\"\n"))
	if err != nil || len(billing.Aliases) != 2 || billing.Aliases["openai-codex-work"] != "openai-codex" ||
		!slices.Equal(billing.Aliases.Names(), []string{"openai-codex-second-2", "openai-codex-work"}) {
		t.Fatal(billing, err)
	}
	for text, words := range map[string]string{
		"[billing.pi_aliases]\nopenai-codex = \"openai-codex\"\n":         "key 'openai-codex' is no alias name",
		"[billing.pi_aliases]\nopenai-codex-Work = \"openai-codex\"\n":    "key 'openai-codex-Work' is no alias name",
		"[billing.pi_aliases]\nopenai-codex-work- = \"openai-codex\"\n":   "is no alias name",
		"[billing.pi_aliases]\nwork = \"openai-codex\"\n":                 "key 'work' is no alias name",
		"[billing.pi_aliases]\nopenai-codex-work = \"google-ai-ultra\"\n": "openai-codex-work = 'google-ai-ultra' is refused: an alias logs into openai-codex only",
		"[billing.pi_aliases]\nopenai-codex-work = \"openrouter\"\n":      "is refused: an alias logs into openai-codex only",
		"[billing.pi_aliases]\nopenai-codex-work = 1\n":                   "openai-codex-work = 1 is refused",
		"[billing]\npi_aliases = \"openai-codex-work\"\n":                 "pi_aliases must be a table, [billing.pi_aliases]",
		"[billing]\naliases = {}\n":                                       "unknown key(s) aliases (known: metered, max_effort, listed, pi_aliases, pi_oauth_subscriptions)",
	} {
		if _, err := LoadBilling(r.table(text)); err == nil || !strings.Contains(errText(err), words) {
			t.Errorf("%q: %v (want %q)", text, err, words)
		}
	}
	if _, err := LoadBilling(r.table("pi_aliases = {}\n")); err == nil || !strings.Contains(errText(err), "unknown top-level key(s) pi_aliases") {
		t.Error("a top-level pi_aliases must stay refused:", err)
	}
}

func TestAnAliasRouteIsASubscriptionRouteAndNoOtherProviderIs(t *testing.T) {
	aliases := PiAliases{"openai-codex-work": "openai-codex"}
	for _, test := range []struct {
		model   string
		aliases PiAliases
		metered bool
	}{
		{"openai-codex-work/gpt-6.2-sol", aliases, false},
		{"openai-codex-work/gpt-6.2-sol", nil, true},
		{"openai-codex-home/gpt-6.2-sol", aliases, true},
		{"openai-codex/gpt-6.2-sol", nil, false},
		{"openrouter/openai/gpt-6.2-sol", aliases, true},
	} {
		if got := meteredEntry(classify(Route{Kind: "pi", Model: test.model}, PiRoutes{Aliases: test.aliases})); got != test.metered {
			t.Errorf("%s with %v: metered %v", test.model, test.aliases, got)
		}
	}
	if !MeteredRoute("pi", nil, PiRoutes{Aliases: aliases}) || MeteredRoute("codex", nil, PiRoutes{Aliases: aliases}) {
		t.Error("a pi route without a provider stays metered, another kind never is")
	}
	if !meteredEntry(Route{Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol"}) {
		t.Error("an entry never classified is classified without aliases: metered (fail closed)")
	}
}

// The table's load: an alias fallback needs no listing, the order check and the #415 flag take it as a subscription
// entry, the review coverage may rest on it alone, and an alias the table does not declare is refused.
func TestATableLoadsWithAliasRoutesAsSubscriptionEntries(t *testing.T) {
	r := newRoutingTables(t)
	listed := "\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/model-a\"\n\n"
	three := strings.Replace(aliasBilling, "\"deny\"", "\"listed\"", 1) + strings.TrimPrefix(listed, "\n") +
		claudeWriter + aliasReview + codexReview + meteredReview
	chains, err := LoadTable(r.table(three))
	if err != nil || chainFields(chains.Get("review")) != "pi|openai-codex-work/gpt-6.2-sol|,codex|gpt-6.2-sol|,pi|openrouter-alt/openai/model-a|" ||
		chains.Pi.Aliases["openai-codex-work"] != "openai-codex" {
		t.Fatal(chains, err)
	}
	for name, text := range map[string]string{
		"an alias fallback, unlisted":       aliasBilling + claudeWriter + geminiReview + aliasReview,
		"coverage resting on the alias":     aliasBilling + claudeWriter + aliasReview,
		"the #415 flag on an alias entry":   aliasBilling + "[roles.writer]\nclass = \"write\"\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n\n" + geminiReview + strings.Replace(aliasReview, "gpt-6.2-sol\"\n\n", "gpt-6.2-sol\"\nsame_vendor_fallback = true\n\n", 1),
		"an alias before a metered listed":  strings.Replace(aliasBilling, "\"deny\"", "\"listed\"", 1) + strings.TrimPrefix(listed, "\n") + claudeWriter + aliasReview + meteredReview,
		"an alias role of another class":    aliasBilling + "[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openai-codex-work/gpt-6-luna\"\n",
		"an alias after a metered one: ops": aliasBilling + "[roles.ops]\nclass = \"read\"\n\n[[roles.ops.routes]]\nkind = \"pi\"\nmodel = \"openai-codex-work/gpt-6-luna\"\n\n[[roles.ops.routes]]\nkind = \"claude\"\n",
	} {
		if _, err := LoadTable(r.table(text)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	without := strings.Replace(aliasBilling, "[billing.pi_aliases]\nopenai-codex-work = \"openai-codex\"\n", "", 1)
	for name, test := range map[string][2]string{
		"undeclared alias, primary":  {without + claudeWriter + aliasReview, "provider openai-codex-work is named like an OpenAI subscription alias"},
		"undeclared alias, fallback": {without + claudeWriter + geminiReview + aliasReview, "declares no [billing.pi_aliases] openai-codex-work"},
		"another alias":              {aliasBilling + "[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openai-codex-home/gpt-6-luna\"\n", "provider openai-codex-home is named like"},
		"metered before the alias": {strings.Replace(aliasBilling, "\"deny\"", "\"listed\"", 1) + strings.TrimPrefix(listed, "\n") + claudeWriter + meteredReview + aliasReview,
			"has the metered entry 1 (pi / openrouter-alt/openai/model-a) before the subscription entry 2 (pi / openai-codex-work/gpt-6.2-sol)"},
		"coverage of an openai writer by its own alias": {aliasBilling + "[roles.writer]\nclass = \"write\"\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n\n" + aliasReview,
			"vendor openai (role writer's route 1, codex / gpt-6.2-sol) is not covered"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%s: %v (want %q)", name, err, test[1])
		}
	}
}

// CheckBilling and `lane route`'s verdict: an alias route is a subscription one under metered = "deny" (no billing
// line), and a refused verdict of it (an effort above max_effort) still says it is not metered.
func TestTheBillingCheckAndVerdictTakeAnAliasRouteAsASubscription(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table(aliasBilling + claudeWriter + aliasReview)
	billing, err := LoadBilling(path)
	if err != nil {
		t.Fatal(err)
	}
	args := &RoleArgs{Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol", Role: "review", RoutePlan: &RoutePlan{Path: path, Routed: true}}
	if line, err := CheckBilling(args, &billing); err != nil || line != "" {
		t.Fatal(line, err)
	}
	verdict := BillingVerdict("review", Route{Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol"}, billing, path)
	if verdict.Value("metered") != false || !jsonvalue.Eq(verdict.Value("verdict"), "subscription") {
		t.Error(verdict)
	}
	refused := BillingVerdict("review", Route{Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol", Effort: "max"}, billing, path)
	if refused.Value("metered") != false || !jsonvalue.Eq(refused.Value("verdict"), "refused") ||
		!strings.Contains(jsonvalue.Str(refused.Value("detail")), "above max_effort high") {
		t.Error(refused)
	}
	other := BillingVerdict("review", Route{Kind: "pi", Model: "openai-codex-home/gpt-6.2-sol"}, billing, path)
	if !jsonvalue.Eq(other.Value("verdict"), "refused") || !strings.Contains(jsonvalue.Str(other.Value("detail")), "declares no [billing.pi_aliases] openai-codex-home") {
		t.Error(other)
	}
	// metered = "allow" never takes an undeclared alias as a paid route.
	allow := DefaultBilling()
	allow.Metered = "allow"
	if _, err := CheckBilling(&RoleArgs{Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol"}, &allow); err == nil ||
		!strings.Contains(errText(err), "an undeclared one is never taken as a metered route") {
		t.Error("allow took an undeclared alias:", err)
	}
}

// One billing snapshot per plan: the table rewritten without the alias after Plan read it never reclassifies the
// route for that start's check.
func TestAStartsBillingCheckReadsThePlansSnapshot(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table(aliasBilling + claudeWriter + aliasReview)
	args := &RoleArgs{Role: "review", HasRole: true, Author: []string{"anthropic"}}
	plan, err := Plan(args, path)
	if err != nil || args.Billing == nil || args.Billing.Aliases["openai-codex-work"] == "" {
		t.Fatal(plan, args.Billing, err)
	}
	args.RoutePlan = plan
	Take(args, plan.Routes[0])
	if err := os.WriteFile(path, []byte("[billing]\nmetered = \"deny\"\n\n"+claudeWriter+aliasReview), 0o644); err != nil {
		t.Fatal(err)
	}
	if line, err := CheckBilling(args, nil); err != nil || line != "" {
		t.Errorf("the edited table reclassified the planned route: %q %v", line, err)
	}
	fresh := *args
	fresh.Billing = nil
	if _, err := CheckBilling(&fresh, nil); err == nil || !strings.Contains(errText(err), "declares no [billing.pi_aliases]") {
		t.Error("without the snapshot the edited table must decide:", err)
	}
}

// The review walk (#415): a cross-vendor alias entry is walked with the subscription ones, before the deferred
// same-vendor fallback and every metered entry; a reroute after it failed walks the deferred fallback again
// (deferredBefore, in skipAuthors and in rolePlan's end-of-chain check), and quota's fallbackLeft names it.
func TestTheReviewWalkTakesAnAliasEntryAsASubscriptionOne(t *testing.T) {
	r := newRoutingTables(t)
	listed := "[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/model-a\"\n\n"
	text := strings.Replace(aliasBilling, "\"deny\"", "\"listed\"", 1) + listed +
		"[roles.writer]\nclass = \"write\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
		strings.Replace(geminiReview, "\n\n", "\nsame_vendor_fallback = true\n\n", 1) + aliasReview + meteredReview
	path := r.table(text)
	args := &RoleArgs{Role: "review", HasRole: true, Author: []string{"google"}}
	plan, err := Plan(args, path)
	if err != nil || !slices.Equal(plan.WalkOrder(), []int{1, 0, 2}) || !plan.Deferred[0] || len(plan.Skip) != 0 {
		t.Fatal(plan, err)
	}
	// The lane ran on the alias entry (route 2), its last subscription one, and failed: the reroute walks the
	// deferred fallback (route 1), and the chain is not exhausted.
	reroute := &RoleArgs{Role: "review", HasRole: true, Author: []string{"google"}, WalkFrom: 2}
	again, err := Plan(reroute, path)
	if err != nil || !slices.Contains(again.WalkOrder(), 0) {
		t.Fatal(again, err)
	}
	two := strings.Replace(aliasBilling, "\"deny\"", "\"listed\"", 1) + "[roles.writer]\nclass = \"write\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
		strings.Replace(geminiReview, "\n\n", "\nsame_vendor_fallback = true\n\n", 1) + aliasReview
	end := &RoleArgs{Role: "review", HasRole: true, Author: []string{"google"}, WalkFrom: 2}
	if last, err := Plan(end, r.table(two)); err != nil || !slices.Equal(last.WalkOrder(), []int{0}) {
		t.Errorf("the alias entry was the chain's last: its reroute walks the deferred fallback, not exhaustion: %v %v", last, err)
	}
	if got := deferredBefore(plan.Routes, []string{"google"}, 2); !slices.Equal(got, []int{0}) {
		t.Errorf("deferredBefore: %v", got)
	}
	unclassified := []Route{{Kind: "pi", Model: "google-ai-ultra/gemini-4-neon", SameVendorFallback: true}, {Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol"}}
	if got := deferredBefore(unclassified, []string{"google"}, 2); got != nil {
		t.Errorf("an alias entry no table classified is metered: nothing deferred, got %v", got)
	}
}

func TestQuotasFallbackLeftReadsTheTablesAliases(t *testing.T) {
	text := strings.Replace(aliasBilling, "\"deny\"", "\"listed\"", 1) + "[roles.writer]\nclass = \"write\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
		strings.Replace(geminiReview, "\n\n", "\nsame_vendor_fallback = true\n\n", 1) + aliasReview
	path := TablePath()
	if err := os.MkdirAll(path[:strings.LastIndex(path, "/")], 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	record := jsonvalue.NewObject("authors", []any{"google"})
	if left := fallbackLeft("review", record, 2); left != "route 1" {
		t.Errorf("fallbackLeft: %q", left)
	}
}

// The forwarded start's #415 check reads this machine's aliases: an alias route the coordinator's walk took as the
// same-vendor fallback is one here only when this machine declares the alias.
func TestAForwardedSameVendorFallbackOnAnAliasReadsThisMachinesAliases(t *testing.T) {
	route := jsonvalue.NewObject("taken", jsonvalue.NewObject("same_vendor_fallback", true), "routed", true, "explicit", []any{})
	args := &StartArgs{}
	args.Kind, args.Model = "pi", "openai-codex-work/gpt-6.2-sol"
	if !forwardedSameVendor(args, route, PiRoutes{Aliases: PiAliases{"openai-codex-work": "openai-codex"}}) {
		t.Error("a declared alias route is a subscription fallback")
	}
	if forwardedSameVendor(args, route, PiRoutes{}) {
		t.Error("an undeclared alias route is metered here: never the fallback")
	}
}

func TestLaneRoutePiAliasesPrintsTheAliasesOnly(t *testing.T) {
	l := newLifecycle(t)
	text := aliasBilling + claudeWriter + aliasReview
	done := l.lane([]string{"route", "--pi-aliases"}, l.routing(text, true))
	aliases := JSONAnswer(done.stdout)
	if done.code != 0 || aliases == nil || aliases.Len() != 1 || !jsonvalue.Eq(aliases.Value("openai-codex-work"), "openai-codex") {
		t.Fatal(done)
	}
	// [billing] alone is checked: a broken [roles.*] refuses no alias; a broken [billing] refuses all.
	if broken := l.lane([]string{"route", "--pi-aliases"}, l.routing(aliasBilling+"[roles.review]\nclass = \"review\"\nkind = \"nope\"\n", true)); broken.code != 0 {
		t.Error(broken)
	}
	if refused := l.lane([]string{"route", "--pi-aliases"}, l.routing("[billing.pi_aliases]\nopenai-codex-work = \"google-ai-ultra\"\n", true)); refused.code != 1 ||
		strings.TrimSpace(refused.stdout) != "" {
		t.Error(refused)
	}
	if none := l.lane([]string{"route", "--pi-aliases"}, l.routing("", false)); none.code != 0 || strings.TrimSpace(none.stdout) != "{}" {
		t.Error(none)
	}
	if usage := l.lane([]string{"route", "review", "--pi-aliases"}, l.routing(text, true)); usage.code != 2 {
		t.Error(usage)
	}
}

// The alias login check: the credential's type alone, in Pi's agent dir; nothing of the file reaches the output.
func TestAnAliasLoginCheckReadsTheCredentialTypeOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	paused := 0
	kept := piAuthPause
	piAuthPause = func() { paused++ }
	defer func() { piAuthPause = kept }()
	secret := "sk-live-SECRET-token-bytes"
	auth := dir + "/auth.json"
	write := func(text string) {
		os.Remove(auth)
		if err := os.WriteFile(auth, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	login := func() (string, error) { return piAliasLogin("openai-codex-work") }
	if _, err := login(); !isKind(err, loginFailedErr) || !strings.Contains(errText(err), "does not exist") {
		t.Error("a missing auth.json is login_failed:", err)
	}
	write("\ufeff{\"openai-codex-work\": {\"type\": \"oauth\", \"access\": \"" + secret + "\", \"refresh\": \"r\", \"expires\": 1}}")
	if line, err := login(); err != nil || !strings.Contains(line, "an OAuth credential") || strings.Contains(line, secret) {
		t.Error(line, err)
	}
	write("{\"openai-codex\": {\"type\": \"oauth\", \"access\": \"" + secret + "\"}}")
	if _, err := login(); !isKind(err, loginFailedErr) || !strings.Contains(errText(err), "holds no credential for it") ||
		!strings.Contains(errText(err), "/login openai-codex-work") {
		t.Error("a missing entry is login_failed:", err)
	}
	for text, words := range map[string]string{
		"{\"openai-codex-work\": {\"type\": \"api_key\", \"key\": \"" + secret + "\"}}": "no OAuth sign-in",
		"{\"openai-codex-work\": {\"key\": \"" + secret + "\"}}":                        "no OAuth sign-in",
		"{\"openai-codex-work\": \"" + secret + "\"}":                                   "not a JSON object of credentials",
		"{\"openai-codex-work\": {\"type\": \"oauth\", \"access\": \"" + secret:         "not a JSON object of credentials",
		"[\"" + secret + "\"]": "not a JSON object of credentials",
	} {
		paused = 0
		write(text)
		_, err := login()
		if err == nil || isKind(err, loginFailedErr) || !strings.Contains(errText(err), words) || strings.Contains(errText(err), secret) ||
			!strings.Contains(errText(err), "configuration refusal") {
			t.Errorf("%q: %v", text, err)
		}
		if strings.Contains(words, "JSON") && paused != piAuthTries-1 {
			t.Errorf("%q: a parse error is retried before it refuses: %d pauses", text, paused)
		}
	}
	// A file Pi is rewriting: parsed on a later try.
	write("{\"openai-codex-work\": {\"type\": \"oau")
	paused = 0
	piAuthPause = func() {
		paused++
		if paused == 2 {
			os.WriteFile(auth, []byte("{\"openai-codex-work\": {\"type\": \"oauth\"}}"), 0o600)
		}
	}
	if _, err := login(); err != nil || paused != 2 {
		t.Error("a rewrite in progress is read again:", err, paused)
	}
	// While auth.json.lock exists the read waits, and takes the last parsed read.
	os.Mkdir(auth+".lock", 0o700)
	paused = 0
	piAuthPause = func() { paused++ }
	if _, err := login(); err != nil || paused != piAuthTries-1 {
		t.Error("a held lock is waited on, bounded:", err, paused)
	}
	os.Remove(auth + ".lock")
	// A symlink is followed to a regular file; a dangling one or a directory is refused.
	real := dir + "/real-auth.json"
	os.WriteFile(real, []byte("{\"openai-codex-work\": {\"type\": \"oauth\"}}"), 0o600)
	os.Remove(auth)
	os.Symlink(real, auth)
	if _, err := login(); err != nil {
		t.Error("a symlink to a regular file is read:", err)
	}
	os.Remove(real)
	if _, err := login(); err == nil || !strings.Contains(errText(err), "not a regular file") {
		t.Error("a dangling symlink:", err)
	}
	os.Remove(auth)
	os.Mkdir(auth, 0o700)
	if _, err := login(); err == nil || !strings.Contains(errText(err), "not a regular file") {
		t.Error("a directory:", err)
	}
}

func TestPiAgentDirFollowsPiCodingAgentDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	for value, want := range map[string]string{"": home + "/.pi/agent", "~/elsewhere": home + "/elsewhere", "/abs/dir": "/abs/dir"} {
		t.Setenv("PI_CODING_AGENT_DIR", value)
		if got := PiAgentDir(); got != want {
			t.Errorf("%q: %s, want %s", value, got, want)
		}
	}
}

// A start on an alias route runs no `pi auth check`; a missing login walks on, another credential type stops the walk.
func TestAnAliasStartChecksItsLoginWithoutPiAuthCheck(t *testing.T) {
	l := newLifecycle(t)
	agent := l.base + "/agent"
	os.MkdirAll(agent, 0o700)
	text := aliasBilling + claudeWriter + "[roles.ops]\nclass = \"read\"\n\n[[roles.ops.routes]]\nkind = \"pi\"\nmodel = \"openai-codex-work/gpt-6-luna\"\neffort = \"high\"\n\n" +
		"[[roles.ops.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n"
	start := func(name string) laneRun {
		os.Remove(l.calls)
		return l.start(name, []string{"--role", "ops", "--cwd", l.cwd, "--share-cwd"}, "FAKE_BUDGET=50", l.routing(text, true),
			"PI_CODING_AGENT_DIR="+agent)
	}
	// No auth.json: login_failed, the walk takes route 2.
	walked := start("ops-a")
	if walked.code != 0 || !strings.Contains(walked.stdout+walked.stderr, "pi is not logged in for subscription provider openai-codex-work") ||
		strings.Contains(fileText(l.calls), "pi auth check") || !strings.Contains(walked.stdout, "claude") {
		t.Fatal(walked, fileText(l.calls))
	}
	l.lane([]string{"close", "ops-a", "--force"})
	os.WriteFile(agent+"/auth.json", []byte("{\"openai-codex-work\": {\"type\": \"api_key\", \"key\": \"k\"}}"), 0o600)
	refused := start("ops-b")
	if refused.code == 0 || !strings.Contains(refused.stderr, "configuration refusal") || len(l.callsOf("tab create")) != 0 ||
		strings.Contains(fileText(l.calls), "pi auth check") {
		t.Error(refused)
	}
}

// The owner's addition of 2026-12-31: pi_oauth_subscriptions = ["openai"] makes Pi's built-in openai a subscription
// route through its stored OAuth sign-in ("Sign in with ChatGPT"); without it openai stays metered; its API key is
// never a subscription (the login check refuses it).
func TestAnOptedInOpenAIOAuthRouteIsASubscriptionAndOnlyThen(t *testing.T) {
	r := newRoutingTables(t)
	optIn := "[billing]\nmetered = \"deny\"\npi_oauth_subscriptions = [\"openai\"]\n\n"
	billing, err := LoadBilling(r.table(optIn))
	if err != nil || !slices.Equal(billing.OAuth, []string{"openai"}) || billing.Pi().Canonical("openai") != "openai" {
		t.Fatal(billing, err)
	}
	for text, words := range map[string]string{
		"[billing]\npi_oauth_subscriptions = \"openai\"\n":               "pi_oauth_subscriptions must be an array",
		"[billing]\npi_oauth_subscriptions = [\"anthropic\"]\n":          "entry 'anthropic' is refused: only openai",
		"[billing]\npi_oauth_subscriptions = [\"openai\", \"openai\"]\n": "entry 'openai' is refused",
		"[billing]\npi_oauth_subscriptions = [\"openai-codex-x\"]\n":     "is refused: only openai",
	} {
		if _, err := LoadBilling(r.table(text)); err == nil || !strings.Contains(errText(err), words) {
			t.Errorf("%q: %v (want %q)", text, err, words)
		}
	}
	route := Route{Kind: "pi", Model: "openai/gpt-6.2-sol"}
	if meteredEntry(classify(route, billing.Pi())) || !meteredEntry(classify(route, PiRoutes{})) {
		t.Error("openai is a subscription route only when opted in")
	}
	// The table and the billing check.
	table := optIn + claudeWriter + "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai/gpt-6.2-sol\"\n\n"
	if _, err := LoadTable(r.table(table)); err != nil {
		t.Error("coverage resting on the opted-in openai route:", err)
	}
	if _, err := LoadTable(r.table(strings.Replace(table, "pi_oauth_subscriptions = [\"openai\"]\n", "", 1))); err == nil ||
		!strings.Contains(errText(err), "is not covered") {
		t.Error("without the opt-in the openai route is metered: no coverage:", err)
	}
	args := &RoleArgs{Kind: "pi", Model: "openai/gpt-6.2-sol", Role: "review", RoutePlan: &RoutePlan{Path: "t", Routed: true}}
	if line, err := CheckBilling(args, &billing); err != nil || line != "" {
		t.Error(line, err)
	}
	plain := DefaultBilling()
	if _, err := CheckBilling(args, &plain); err == nil || !strings.Contains(errText(err), "metered route pi openai/gpt-6.2-sol") {
		t.Error("not opted in: metered, refused under deny:", err)
	}
}

func TestAnOptedInOpenAIRouteChecksItsOAuthCredentialOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	routes := PiRoutes{OAuth: []string{"openai"}}
	if _, _, err := preflight("pi", "openai/gpt-6.2-sol", false, routes); !isKind(err, loginFailedErr) ||
		!strings.Contains(errText(err), "Sign in with ChatGPT") {
		t.Error("no credential: login_failed naming the ChatGPT sign-in:", err)
	}
	os.WriteFile(dir+"/auth.json", []byte(`{"openai": {"type": "api_key", "key": "sk-secret-key-material"}}`), 0o600)
	if _, _, err := preflight("pi", "openai/gpt-6.2-sol", false, routes); err == nil || isKind(err, loginFailedErr) ||
		!strings.Contains(errText(err), "that one is metered") || strings.Contains(errText(err), "sk-secret") {
		t.Error("an API key is a configuration refusal:", err)
	}
	os.WriteFile(dir+"/auth.json", []byte(`{"openai": {"type": "oauth"}}`), 0o600)
	if line, _, err := preflight("pi", "openai/gpt-6.2-sol", false, routes); err != nil || !strings.Contains(line, "OAuth credential") {
		t.Error(line, err)
	}
	// Not opted in: Pi's own check, as before.
	kept := preflightRun
	defer func() { preflightRun = kept }()
	asked := ""
	preflightRun = func(argv []string, _ time.Duration, _ []string) (int, string, string, error) {
		asked = strings.Join(argv, " ")
		return 0, "", "", nil
	}
	if _, _, err := preflight("pi", "openai/gpt-6.2-sol", false, PiRoutes{}); err != nil || !strings.HasPrefix(asked, "pi auth check") {
		t.Error(asked, err)
	}
}

// #645's panel seat over #644's routes: an alias route and an opted-in openai OAuth route are subscription candidates
// of an openai seat; a non-opted-in openai route is metered, so never a candidate.
func TestAPanelSeatCountsAliasAndOptedInOAuthRoutesOnly(t *testing.T) {
	r := newRoutingTables(t)
	listed := "[[billing.listed]]\nrole = \"review\"\nprovider = \"openai\"\nmodel = \"gpt-6.2-sol\"\n\n"
	head := "[billing]\nmetered = \"listed\"\npi_oauth_subscriptions = [\"openai\"]\n\n[billing.pi_aliases]\n" +
		"openai-codex-alt = \"openai-codex\"\nopenai-codex-team = \"openai-codex\"\n\n" + listed + claudeWriter
	chain := "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex-alt/gpt-6.2-sol\"\n\n" + geminiReview +
		"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai/gpt-6.2-sol\"\n\n"
	seat := func(text string) (*RoutePlan, error) {
		args := &RoleArgs{Role: "review", HasRole: true, Author: []string{"anthropic"}, PanelVendor: "openai", HasPanelVendor: true}
		return Plan(args, r.table(text))
	}
	plan, err := seat(head + chain)
	if err != nil || plan.Panel == nil || !slices.Equal(plan.Panel.Candidates, []int{0, 2}) {
		t.Fatal(plan, err)
	}
	without := strings.Replace(head, "pi_oauth_subscriptions = [\"openai\"]\n", "", 1)
	plan, err = seat(without + chain)
	if err != nil || plan.Panel == nil || !slices.Equal(plan.Panel.Candidates, []int{0}) {
		t.Errorf("not opted in: the openai route is metered, never a candidate: %v %v", plan, err)
	}
}

// PR #661 review N4: an auth.json missing while Pi holds its lock (a rewrite in progress) is retried, never a login
// failure at once; missing with no lock, login_failed as before.
func TestAMissingAuthFileUnderItsLockIsRetried(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	auth := dir + "/auth.json"
	os.WriteFile(auth+".lock", nil, 0o600)
	kept := piAuthPause
	defer func() { piAuthPause = kept }()
	paused := 0
	piAuthPause = func() { // Pi finishes its rewrite during the first pause
		paused++
		os.WriteFile(auth, []byte(`{"openai-codex-work": {"type": "oauth"}}`), 0o600)
		os.Remove(auth + ".lock")
	}
	if line, err := piAliasLogin("openai-codex-work"); err != nil || paused != 1 || !strings.Contains(line, "an OAuth credential") {
		t.Error(paused, line, err)
	}
}

// PR #661 review N3: a billing check that loads the table itself keeps it as the start's snapshot.
func TestABillingCheckThatLoadsTheTableKeepsItsSnapshot(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	os.MkdirAll(config+"/loomux", 0o755)
	os.WriteFile(config+"/loomux/routing.toml", []byte(aliasBilling+claudeWriter+aliasReview), 0o644)
	args := &RoleArgs{Kind: "pi", Model: "openai-codex-work/gpt-6.2-sol"}
	if _, err := CheckBilling(args, nil); err != nil || args.Billing == nil || args.Billing.Aliases["openai-codex-work"] == "" {
		t.Fatal(args.Billing, err)
	}
}
