package lane

// #415, the owner's decision of 2026-12-22: a review-class chain entry marked same_vendor_fallback = true (a
// higher-tier model of the authors' own vendor) is a fallback of the automatic walk, start and reroute: taken only once
// no cross-vendor subscription entry is eligible, before every metered entry, wherever it sits in the chain. Pinned
// paths refuse it as before; a forwarded start accepts it only when the coordinator's walk took it as the fallback;
// the coverage check never counts it.

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	fableFallback = "[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-fable-5-2\"\neffort = \"high\"\n" +
		"same_vendor_fallback = true\n\n"
	opusReview    = "[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n"
	geminiReview  = "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\n\n"
	codexReview   = "[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n\n"
	meteredReview = "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter-alt/openai/model-a\"\n\n"
	fallbackTable = "[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = " +
		"\"openrouter-alt\"\nmodel = \"openai/model-a\"\n\n[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = " +
		"\"claude-opus-5-5\"\n\n[roles.review]\nclass = \"review\"\n\n"
	sameVendorNote = "same-vendor fallback: no cross-vendor subscription route available"
)

func TestTheSameVendorFallbackFlagIsAReviewSubscriptionEntrysBooleanOnly(t *testing.T) {
	r := newRoutingTables(t)
	for _, test := range [][2]string{
		{"[roles.ops]\nclass = \"read\"\n\n[[roles.ops.routes]]\nkind = \"claude\"\nmodel = \"claude-fable-5-2\"\nsame_vendor_fallback = true\n",
			"[roles.ops.routes] entry 1 (claude / claude-fable-5-2): same_vendor_fallback is a review-class role's " +
				"key only (role ops is of class read)"},
		{"[roles.writer]\nclass = \"write\"\nkind = \"codex\"\n\n[roles.review]\nclass = \"review\"\n\n" +
			strings.Replace(fableFallback, "true", "\"yes\"", 1) + codexReview,
			"[roles.review.routes] entry 1: same_vendor_fallback must be true or false, not 'yes'"},
		{fallbackTable + geminiReview + "[[roles.review.routes]]\nkind = \"pi\"\nmodel = " +
			"\"openrouter-alt/anthropic/claude-fable-5-2\"\nsame_vendor_fallback = true\n\n[[billing.listed]]\nrole = " +
			"\"review\"\nprovider = \"openrouter-alt\"\nmodel = \"anthropic/claude-fable-5-2\"\n",
			"same_vendor_fallback is refused on a metered entry"},
		// The flag is a chain entry's: a one-route role has no fallback to defer.
		{"[roles.review]\nclass = \"review\"\nkind = \"claude\"\nmodel = \"claude-fable-5-2\"\nsame_vendor_fallback = true\n",
			"unknown key(s) same_vendor_fallback"},
		// A metered entry still goes last: a flagged entry after it is a subscription entry after a metered one.
		{fallbackTable + geminiReview + meteredReview + fableFallback, "before the subscription entry 3"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	chains, err := LoadTable(r.table(fallbackTable + fableFallback + geminiReview + codexReview + meteredReview))
	if err != nil {
		t.Fatal(err)
	}
	if review := chains.Get("review"); !review[0].SameVendorFallback || review[1].SameVendorFallback {
		t.Fatal(review)
	}
	off := strings.Replace(fableFallback, "true", "false", 1)
	if chains, err := LoadTable(r.table(fallbackTable + off + geminiReview)); err != nil ||
		chains.Get("review")[0].SameVendorFallback {
		t.Fatal(chains, err)
	}
}

// The coverage check is unchanged: a flagged entry of the writer's vendor never covers it.
func TestAFlaggedSameVendorEntryNeverCoversItsVendor(t *testing.T) {
	r := newRoutingTables(t)
	if _, err := LoadTable(r.table("[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n\n[roles.review]\nclass = " +
		"\"review\"\n\n" + fableFallback)); err == nil ||
		!strings.Contains(errText(err), "vendor anthropic (role writer's route 1, claude) is not covered") {
		t.Fatal(err)
	}
}

// The plan defers a flagged entry of the authors' vendor after every other subscription entry and before the metered
// ones, wherever it sits; of another vendor, the flag changes nothing.
func TestThePlanDefersAFlaggedEntryOfTheAuthorsVendorBeforeTheMeteredOnes(t *testing.T) {
	r := newRoutingTables(t)
	for _, test := range []struct {
		chain, author string
		order         []int
		skip          []int
	}{
		{fableFallback + opusReview + geminiReview + codexReview + meteredReview, "anthropic", []int{1, 2, 3, 0, 4}, []int{1}},
		{geminiReview + fableFallback + codexReview + meteredReview, "anthropic", []int{0, 2, 1, 3}, nil},
		{geminiReview + codexReview + fableFallback, "anthropic", []int{0, 1, 2}, nil},
		{fableFallback + opusReview + geminiReview + codexReview + meteredReview, "google", []int{0, 1, 2, 3, 4}, []int{2}},
	} {
		plan, err := Plan(&RoleArgs{Role: "review", Author: []string{test.author}}, r.table(fallbackTable+test.chain))
		if err != nil {
			t.Fatal(err)
		}
		var skip []int
		for index := range plan.Routes {
			if _, ok := plan.Skip[index]; ok {
				skip = append(skip, index)
			}
		}
		if !equalInts(plan.WalkOrder(), test.order) || !equalInts(skip, test.skip) {
			t.Errorf("%s: order %v skip %v", test.author, plan.WalkOrder(), skip)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// sameVendorStart is a Herdr lifecycle with Pi and the table chain.
func sameVendorStart(t *testing.T, chain string) (*lifecycle, string) {
	l := newLifecycle(t)
	writeScript(t, l.bin+"/pi", fakePi)
	return l, l.routing(fallbackTable+chain, true)
}

func (l *lifecycle) markQuota(table string, keys ...string) {
	l.t.Helper()
	for _, key := range keys {
		if done := l.lane([]string{"quota", "mark", key, "--hours", "1"}, table); done.code != 0 {
			l.t.Fatal(done)
		}
	}
}

func TestTheWalkTakesAnyEligibleCrossVendorSubscriptionRouteBeforeTheFlaggedOneOnHerdr(t *testing.T) {
	osTest(t, "its process fixture (sameVendorStart: newLifecycle) starts in its loop")
	for _, chain := range []string{fableFallback + opusReview + geminiReview + codexReview + meteredReview,
		opusReview + geminiReview + fableFallback + codexReview + meteredReview} {
		l, table := sameVendorStart(t, chain)
		// Gemini eligible: taken, the flagged entry never tried.
		done := l.start("rev-a", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table)
		if done.code != 0 || l.record("rev-a")["model"] != "google-ai-ultra/gemini-4-neon" ||
			strings.Contains(done.stdout, "same-vendor") || strings.Contains(fileText(l.calls), "claude-fable") {
			t.Fatal(done)
		}
		// Gemini's login fails: codex, after the flagged entry in the chain or not, is still taken before it.
		done = l.start("rev-b", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table,
			"FAKE_PI_LOGIN=not_ready")
		record := l.record("rev-b")
		if route, _ := record["route"].(map[string]any); done.code != 0 || record["kind"] != "codex" ||
			strings.Contains(done.stdout, "same-vendor") || route["same_vendor_fallback"] != nil {
			t.Fatal(done, record)
		}
	}
}

func TestTheFlaggedRouteIsTakenOnceNoCrossVendorSubscriptionRouteIsEligibleOnHerdr(t *testing.T) {
	l, table := sameVendorStart(t, opusReview+geminiReview+fableFallback+codexReview+meteredReview)
	l.markQuota(table, "codex/gpt-6.2-sol")
	done := l.start("rev-a", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table,
		"FAKE_PI_LOGIN=not_ready")
	line := fallbackLine(done.stdout)
	pattern := regexp.MustCompile(`^FALLBACK: role review: claude / claude-opus-5-5 -> route 3/5 claude / ` +
		`claude-fable-5-2 / high: skipped claude / claude-opus-5-5 \(vendor anthropic is the authors' \(principle 8\)\); ` +
		`pi / google-ai-ultra/gemini-4-neon \(login check failed: .*\); codex / gpt-6\.2-sol \(quota marker ` +
		`codex/gpt-6\.2-sol until .*\); same-vendor fallback: no cross-vendor subscription route available$`)
	if done.code != 0 || !pattern.MatchString(line) || strings.Contains(fileText(l.calls), "openrouter-alt") {
		t.Fatalf("%q %s", line, done)
	}
	record := l.record("rev-a")
	route, _ := record["route"].(map[string]any)
	if record["model"] != "claude-fable-5-2" || route["index"] != 3.0 || route["same_vendor_fallback"] != true ||
		route["note"] != sameVendorNote || len(anyList(route["skipped"])) != 3 {
		t.Fatal(record)
	}
	object, _ := jsonvalue.Loads(fileText(l.lanes() + "/rev-a/.meta/lane.json"))
	if text := RouteText("review", object.(*jsonvalue.Object).Object("route")); !strings.HasSuffix(text, "; "+sameVendorNote) {
		t.Fatal(text)
	}
}

// The flagged entry first in the chain, no other skip before it: the FALLBACK: line and the record still say so.
func TestTheFlaggedRouteFirstInTheChainIsStillAnnouncedAsTheFallback(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview)
	l.markQuota(table, "codex/gpt-6.2-sol", "pi/google-ai-ultra/gemini-4-neon")
	done := l.start("rev-a", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table)
	if line := fallbackLine(done.stdout); done.code != 0 || !strings.HasPrefix(line, "FALLBACK: role review: claude / "+
		"claude-fable-5-2 / high -> route 1/3 claude / claude-fable-5-2 / high: skipped pi / ") ||
		!strings.HasSuffix(line, "; "+sameVendorNote) {
		t.Fatal(done)
	}
	if route, _ := l.record("rev-a")["route"].(map[string]any); route["index"] != 1.0 || route["same_vendor_fallback"] != true {
		t.Fatal(route)
	}
}

func TestAMeteredRouteIsTakenOnlyAfterTheFlaggedOneOnHerdr(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+opusReview+geminiReview+codexReview+meteredReview)
	l.markQuota(table, "codex/gpt-6.2-sol", "pi/google-ai-ultra/gemini-4-neon")
	if done := l.start("rev-a", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-a")["model"] != "claude-fable-5-2" {
		t.Fatal(done)
	}
	l.markQuota(table, "claude/claude-fable-5-2")
	done := l.start("rev-b", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table)
	line := fallbackLine(done.stdout)
	if done.code != 0 || l.record("rev-b")["model"] != "openrouter-alt/openai/model-a" ||
		!strings.Contains(line, "-> route 5/5 pi / openrouter-alt/openai/model-a: skipped claude / claude-opus-5-5 "+
			"(vendor anthropic is the authors' (principle 8)); pi / google-ai-ultra/gemini-4-neon (quota marker") ||
		!strings.Contains(line, "; claude / claude-fable-5-2 / high (quota marker claude/claude-fable-5-2 until ") ||
		strings.Contains(line, "same-vendor") {
		t.Fatal(line, done)
	}
	// Every route skipped: the unflagged one of the authors' vendor is never taken.
	l.markQuota(table, "pi/openrouter-alt/openai/model-a")
	refused := l.start("rev-c", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table)
	if refused.code != 1 || !strings.Contains(refused.stderr, "every route of its chain is skipped") ||
		strings.Contains(fileText(l.calls), "claude-opus-5-5") {
		t.Fatal(refused)
	}
}

func TestPinnedPathsRefuseTheFlaggedRouteOfTheAuthorsVendor(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview)
	l.markQuota(table, "codex/gpt-6.2-sol", "pi/google-ai-ultra/gemini-4-neon")
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--route", "1"}, "--route 1: route 1 of role review's chain in " + l.base + "/config/loomux/routing.toml " +
			"(claude / claude-fable-5-2 / high) is of the authors' vendor anthropic: a review is never of its authors' vendor"},
		{[]string{"--no-fallback"}, "role review: route 1 (claude / claude-fable-5-2 / high) is of the authors' vendor " +
			"anthropic and no other route is walked to (--no-fallback)"},
		{[]string{"--effort", "medium"}, "and no other route is walked to (explicit --effort pin route 1)"},
		{[]string{"--resume", "sess-1"}, "and no other route is walked to (--resume keeps its harness)"},
	} {
		done := l.start("rev-z", append([]string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd},
			test.flags...), table)
		if done.code != 1 || !strings.Contains(done.stderr, test.words) || len(l.callsOf("tab create")) != 0 ||
			exists(l.lanes()+"/rev-z/.meta/lane.json") {
			t.Errorf("%v: %s", test.flags, done)
		}
	}
}

func TestRerouteWalksToTheFlaggedRouteBeforeAMeteredOneOnHerdr(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview+meteredReview)
	if done := l.start("rev-p", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-p")["kind"] != "pi" {
		t.Fatal(done)
	}
	l.markQuota(table, "codex/gpt-6.2-sol")
	done := l.lane([]string{"reroute", "rev-p", "--reason", "test"}, table)
	line := fallbackLine(done.stdout)
	if done.code != 0 || !strings.HasPrefix(line, "FALLBACK: role review: claude / claude-fable-5-2 / high -> route 1/4 "+
		"claude / claude-fable-5-2 / high: skipped pi / google-ai-ultra/gemini-4-neon (lane reroute: rev-p failed on "+
		"route 2: test); codex / gpt-6.2-sol (quota marker codex/gpt-6.2-sol until ") ||
		!strings.HasSuffix(line, "); "+sameVendorNote) || strings.Contains(line, "openrouter-alt") {
		t.Fatalf("%q %s", line, done)
	}
	if record := l.record("rev-p"); record["model"] != "claude-fable-5-2" ||
		record["route"].(map[string]any)["same_vendor_fallback"] != true {
		t.Fatal(record)
	}
}

// A review that ran on the chain's last route still has the flagged one before it: reroute walks back to it, and the
// recovery hint does not say there is no further route.
func TestRerouteFromTheLastRouteWalksBackToTheFlaggedOneOnHerdr(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview)
	l.markQuota(table, "pi/google-ai-ultra/gemini-4-neon")
	if done := l.start("rev-p", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-p")["kind"] != "codex" {
		t.Fatal(done)
	}
	t.Setenv("XDG_CONFIG_HOME", l.base+"/config")
	object, _ := jsonvalue.Loads(fileText(l.lanes() + "/rev-p/.meta/lane.json"))
	if hint := Recovery("rev-p", object.(*jsonvalue.Object)); strings.Contains(hint, "there is no further one") ||
		!strings.Contains(hint, "reroute rev-p") {
		t.Fatal(hint)
	}
	done := l.lane([]string{"reroute", "rev-p", "--reason", "test"}, table)
	line := fallbackLine(done.stdout)
	if done.code != 0 || !strings.HasPrefix(line, "FALLBACK: role review: claude / claude-fable-5-2 / high -> route 1/3 "+
		"claude / claude-fable-5-2 / high: skipped pi / google-ai-ultra/gemini-4-neon (quota marker "+
		"pi/google-ai-ultra/gemini-4-neon until ") || !strings.HasSuffix(line, "codex / gpt-6.2-sol (lane reroute: rev-p "+
		"failed on route 3: test); "+sameVendorNote) {
		t.Fatalf("%q %s", line, done)
	}
}

func TestTheFlaggedRouteIsTakenAsTheFallbackOnRex(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	seed(t, config, map[string]string{"loomux/routing.toml": "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n\n" +
		"[roles.review]\nclass = \"review\"\n\n" + fableFallback +
		"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" + codexReview})
	for _, key := range []string{"agy/gemini-4-neon-high", "codex/gpt-6.2-sol"} {
		if done := f.lane([]string{"quota", "mark", key, "--hours", "1"}, "XDG_CONFIG_HOME="+config); done.code != 0 {
			t.Fatal(done)
		}
	}
	done := f.lane([]string{"start", "rev-a", "--role", "review", "--author", "anthropic", "--cwd", f.cwd},
		"FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
	if done.code != 0 || !strings.Contains(done.stdout, "-> route 1/3 claude / claude-fable-5-2 / high: skipped agy / "+
		"gemini-4-neon-high (quota marker") || !strings.Contains(done.stdout, "; "+sameVendorNote+"\n") {
		t.Fatalf("%s%s", done, f.startEvidence("rev-a"))
	}
	record := f.record("rev-a")
	if route, _ := record["route"].(map[string]any); record["model"] != "claude-fable-5-2" ||
		route["same_vendor_fallback"] != true || route["note"] != sameVendorNote {
		t.Fatal(record)
	}
	// Pinned, the flag changes nothing.
	pinned := f.lane([]string{"start", "rev-b", "--role", "review", "--author", "anthropic", "--route", "1", "--cwd",
		f.cwd}, "FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
	if pinned.code != 1 || !strings.Contains(pinned.stderr, "is of the authors' vendor anthropic") {
		t.Fatal(pinned)
	}
}

func TestAForwardedSameVendorRouteIsAcceptedOnlyAsTheCoordinatorsFallbackOnHerdr(t *testing.T) {
	f := newForward(t)
	argv := []string{"start", "fix-x", "--kind", "claude", "--model", "claude-fable-5-2", "--cwd", f.worktree}
	taken := func(extra ...any) map[string]any {
		out := map[string]any{"index": 1, "of": 3, "skipped": []any{}, "same_vendor_fallback": true, "note": sameVendorNote}
		for index := 0; index+1 < len(extra); index += 2 {
			if extra[index+1] == nil {
				delete(out, extra[index].(string))
			} else {
				out[extra[index].(string)] = extra[index+1]
			}
		}
		return out
	}
	review := func(routed any, explicit []any, taken map[string]any) map[string]any {
		return map[string]any{"role": "review", "role_class": "review", "routed": routed, "explicit": explicit, "authors": []any{"anthropic"},
			"taken": taken}
	}
	refused := "the forwarded review start of fix-x: model claude-fable-5-2 is of the authors' vendor anthropic"
	for _, start := range []map[string]any{
		review(true, []any{}, taken("same_vendor_fallback", nil)),
		review(true, []any{}, taken("same_vendor_fallback", "true")),
		review(true, []any{}, taken("by", "--route 1")),
		review(true, []any{"model"}, taken()),
		review(nil, []any{}, taken()),
		review(true, []any{}, nil),
	} {
		f.nothingStarted(f.forwardedThere(argv, start, nil), refused)
	}
	// The coordinator's walk took it as the fallback: started there, its record says so.
	if out := f.forwardedThere(argv, review(true, []any{}, taken()), nil); strings.Contains(out.stderr, refused) ||
		!exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Fatal(out)
	}
	if route, _ := f.peerRecord("fix-x")["route"].(map[string]any); route["same_vendor_fallback"] != true {
		t.Fatal(f.peerRecord("fix-x"))
	}
}

func TestAForwardedReviewWalksToTheFlaggedRouteThereOnHerdr(t *testing.T) {
	f := newForward(t)
	chain := "[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-a\"\nsame_vendor_fallback = true\n\n" +
		chainOf("pi google-ai-ultra/gemini-x", "pi openai-codex/gpt-x")
	f.tables(chain, peerRoutes)
	for _, key := range []string{"pi/google-ai-ultra/gemini-x", "pi/openai-codex/gpt-x"} {
		if done := f.lane([]string{"quota", "mark", key, "--hours", "1"}); done.code != 0 {
			t.Fatal(done)
		}
	}
	started := f.lane([]string{"start", "fix-x", "--role", "review", "--author", "anthropic", "--cwd", f.worktree,
		"--machine", "box2"}, f.peerConfig())
	if started.code != 0 || !strings.Contains(started.stdout, "-> route 1/3 claude / claude-a: skipped pi / "+
		"google-ai-ultra/gemini-x (quota marker") || !strings.Contains(started.stdout, "; "+sameVendorNote+"\n") {
		t.Fatal(started)
	}
	record := f.peerRecord("fix-x")
	if route, _ := record["route"].(map[string]any); record["model"] != "claude-a" || route["same_vendor_fallback"] != true {
		t.Fatal(record)
	}
}

func TestRouteShowsTheSameVendorFallbackFlag(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview)
	done := l.lane([]string{"route", "review"}, table)
	if done.code != 0 || !strings.Contains(done.stdout, "  1. claude / claude-fable-5-2 / high  [subscription; same-vendor "+
		"fallback: taken for its authors' vendor only once no cross-vendor subscription route is available]  eligible") ||
		!strings.Contains(done.stdout, "  2. pi / google-ai-ultra/gemini-4-neon  [subscription]  eligible") {
		t.Fatal(done)
	}
	asJSON := l.lane([]string{"route", "review", "--json"}, table)
	view, _ := jsonvalue.Loads(asJSON.stdout)
	rows, _ := jsonvalue.List(view.([]any)[0].(*jsonvalue.Object).Value("routes"))
	if asJSON.code != 0 || rows[0].(*jsonvalue.Object).Value("same_vendor_fallback") != true ||
		rows[1].(*jsonvalue.Object).Has("same_vendor_fallback") {
		t.Fatal(asJSON)
	}
}

// Review fixes of #415 (PR B4).

const deferredNote = "vendor anthropic is the authors': deferred until no cross-vendor subscription route is available " +
	"(principle 8)"

// A cross-vendor route taken after a flagged entry the walk deferred names it among the skips: the FALLBACK: line and
// the record never fall back to "None" or "?".
func TestARouteTakenAfterADeferredFallbackNamesItOnHerdr(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview)
	done := l.start("rev-a", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table)
	want := "FALLBACK: role review: claude / claude-fable-5-2 / high -> route 2/3 pi / google-ai-ultra/gemini-4-neon: " +
		"skipped claude / claude-fable-5-2 / high (" + deferredNote + ")"
	if line := fallbackLine(done.stdout); done.code != 0 || line != want {
		t.Fatalf("%q %s", line, done)
	}
	object, _ := jsonvalue.Loads(fileText(l.lanes() + "/rev-a/.meta/lane.json"))
	route := object.(*jsonvalue.Object).Object("route")
	if text := RouteText("review", route); text != "FALLBACK of role review: route 2/3, skipped claude / "+
		"claude-fable-5-2 / high ("+deferredNote+")" || route.Has("same_vendor_fallback") {
		t.Fatal(text)
	}
	// Taken after a skip too: the deferred entry comes last, after the walk's own skips.
	l.markQuota(table, "pi/google-ai-ultra/gemini-4-neon")
	done = l.start("rev-b", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table)
	if line := fallbackLine(done.stdout); done.code != 0 || !strings.Contains(line, "-> route 3/3 codex / gpt-6.2-sol: "+
		"skipped pi / google-ai-ultra/gemini-4-neon (quota marker ") || !strings.HasSuffix(line, "); claude / "+
		"claude-fable-5-2 / high ("+deferredNote+")") {
		t.Fatalf("%q %s", line, done)
	}
}

// A record of a fallback taken with nothing skipped before it reads as the FALLBACK: line said it.
func TestRouteTextOfAFallbackWithNoSkipNamesOnlyTheFallback(t *testing.T) {
	route := jsonvalue.NewObject("index", 1, "of", 3, "skipped", []any{}, "same_vendor_fallback", true, "note",
		sameVendorNote)
	if text := RouteText("review", route); text != "FALLBACK of role review: route 1/3, "+sameVendorNote {
		t.Fatal(text)
	}
}

// Whatever the envelope says, a forwarded same-vendor route is never resumed nor metered.
func TestAForwardedSameVendorFallbackIsNeverResumedNorMeteredOnHerdr(t *testing.T) {
	f := newForward(t)
	os.MkdirAll(f.base+"/peer-config/loomux", 0o755)
	os.WriteFile(f.base+"/peer-config/loomux/routing.toml", []byte(peerRoutes+"\n[billing]\nmetered = \"allow\"\n"), 0o644)
	start := map[string]any{"role": "review", "role_class": "review", "routed": true, "explicit": []any{}, "authors": []any{"anthropic"},
		"taken": map[string]any{"index": 1, "of": 3, "skipped": []any{}, "same_vendor_fallback": true, "note": sameVendorNote}}
	for _, test := range []struct{ argv []string }{
		{[]string{"start", "fix-x", "--kind", "claude", "--model", "claude-fable-5-2", "--resume", "sess-1", "--cwd",
			f.worktree}},
		{[]string{"start", "fix-x", "--kind", "pi", "--model", "openrouter-alt/anthropic/claude-fable-5-2", "--cwd",
			f.worktree}},
	} {
		model := test.argv[5]
		f.nothingStarted(f.forwardedThere(test.argv, start, nil), "the forwarded review start of fix-x: model "+model+
			" is of the authors' vendor anthropic")
	}
}

// Rerouting back to a deferred fallback, the recovery hint names it, never a route past the chain's end.
func TestRecoveryNamesTheDeferredFallbackItWalksBackToOnHerdr(t *testing.T) {
	l, table := sameVendorStart(t, fableFallback+geminiReview+codexReview)
	l.markQuota(table, "pi/google-ai-ultra/gemini-4-neon")
	if done := l.start("rev-p", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-p")["kind"] != "codex" {
		t.Fatal(done)
	}
	t.Setenv("XDG_CONFIG_HOME", l.base+"/config")
	object, _ := jsonvalue.Loads(fileText(l.lanes() + "/rev-p/.meta/lane.json"))
	if hint := Recovery("rev-p", object.(*jsonvalue.Object)); strings.Contains(hint, "route 4") ||
		!strings.Contains(hint, "walking back to route 1, the same-vendor fallback its walk deferred, and ") {
		t.Fatal(hint)
	}
	// Mid-chain: the walk goes on from the next route, the deferred fallback before any metered one.
	m, mtable := sameVendorStart(t, fableFallback+geminiReview+codexReview+meteredReview)
	if done := m.start("rev-q", []string{"--role", "review", "--author", "anthropic", "--cwd", m.cwd}, mtable); done.code != 0 ||
		m.record("rev-q")["kind"] != "pi" {
		t.Fatal(done)
	}
	t.Setenv("XDG_CONFIG_HOME", m.base+"/config")
	object, _ = jsonvalue.Loads(fileText(m.lanes() + "/rev-q/.meta/lane.json"))
	if hint := Recovery("rev-q", object.(*jsonvalue.Object)); !strings.Contains(hint, "walking the chain from route 3 "+
		"on, with route 1, the same-vendor fallback its walk deferred, before any metered route, and ") {
		t.Fatal(hint)
	}
}

// The key is refused wherever it means nothing, false as well as true.
func TestTheSameVendorFallbackKeyIsRefusedFalseToo(t *testing.T) {
	r := newRoutingTables(t)
	for _, test := range [][2]string{
		{"[roles.ops]\nclass = \"read\"\n\n[[roles.ops.routes]]\nkind = \"claude\"\nmodel = \"claude-fable-5-2\"\nsame_vendor_fallback = false\n",
			"[roles.ops.routes] entry 1 (claude / claude-fable-5-2): same_vendor_fallback is a review-class role's " +
				"key only (role ops is of class read)"},
		{fallbackTable + geminiReview + "[[roles.review.routes]]\nkind = \"pi\"\nmodel = " +
			"\"openrouter-alt/openai/model-a\"\nsame_vendor_fallback = false\n",
			"same_vendor_fallback is refused on a metered entry"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
}

// An unflagged metered entry of the authors' vendor is skipped among the metered ones, after the deferred fallback.
func TestAMeteredEntryOfTheAuthorsVendorIsSkippedAfterTheDeferredFallback(t *testing.T) {
	r := newRoutingTables(t)
	anthropicMetered := "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter-alt/anthropic/claude-fable-5-2\"\n\n" +
		"[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"anthropic/claude-fable-5-2\"\n\n"
	plan, err := Plan(&RoleArgs{Role: "review", Author: []string{"anthropic"}},
		r.table(fallbackTable+fableFallback+geminiReview+anthropicMetered+meteredReview))
	if err != nil {
		t.Fatal(err)
	}
	if _, skipped := plan.Skip[2]; !equalInts(plan.WalkOrder(), []int{1, 0, 2, 3}) || !skipped {
		t.Fatal(plan.WalkOrder(), plan.Skip)
	}
}
