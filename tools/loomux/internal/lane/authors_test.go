package lane

// #415: a review start names the authors of the work it reviews (--for <lane>, --author <vendor>), and no route of
// their vendor is taken: skipped on the walk, refused on --route N, a pinned entry 1 and a listed review model; the
// authors survive `lane reroute`, here and on another machine; a table whose review chain cannot be told apart by
// vendor, or covers no writer or coordinator vendor with a subscription route of another vendor, is refused.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const authorsChain = `[[roles.review.routes]]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[[roles.review.routes]]
kind = "agy"
model = "gemini-4-neon-high"

[[roles.review.routes]]
kind = "codex"
model = "gpt-6.1-sol"

[roles.writer]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"
`

func TestModelVendorTellsTheFamilyWhateverTheHarness(t *testing.T) {
	for model, vendor := range map[string]string{
		"claude-opus-5-5":                        VendorAnthropic,
		"Claude-Sonnet-5-6":                      VendorAnthropic,
		"opus":                                   VendorAnthropic,
		"claude-opus-4-6-thinking":               VendorAnthropic, // an agy Claude model
		"claude":                                 VendorAnthropic,
		"gemini-4-neon-high":                     VendorGoogle, // an agy Gemini model
		"gemini":                                 VendorGoogle,
		"gpt-6.1-sol":                            VendorOpenAI,
		"anthropic/claude-opus-5-5":              VendorAnthropic,
		"google-ai-ultra/gemini-4-neon":          VendorGoogle,
		"google-ai-ultra/claude-opus-5-5:high":   VendorAnthropic, // a provider's name is no vendor: the family tells
		"openai-codex/gpt-6.1-sol":               VendorOpenAI,
		"openrouter-alt/openai/gpt-6.2-sol":      VendorOpenAI,
		"openrouter/google/gemini-4-carbon:high": VendorGoogle,
		"openrouter/openai/o5":                   VendorOpenAI, // a vendor path segment alone
		"openrouter/anthropic/some-model":        VendorAnthropic,
		"glm-5":                                  VendorOther,
		"openrouter-alt/vendor/model-a":          VendorOther,
		"gptx":                                   VendorOther,
		"claudette-1":                            VendorOther,
		"anthropic/gpt-6":                        "", // the segment and the family disagree
		"openrouter/openai/google/x":             "",
		"":                                       "",
		"claude opus":                            "",
	} {
		if got := ModelVendor(model); got != vendor {
			t.Errorf("ModelVendor(%q) = %q, want %q", model, got, vendor)
		}
	}
}

// writeLaneJSON writes a lane record at path.
func writeLaneJSON(t *testing.T, path string, record map[string]any) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	data, _ := json.Marshal(record)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestForTellsTheVendorFromALiveAnArchivedOrARemoteLanesModel(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	lanes := state + "/lane"
	writeLaneJSON(t, lanes+"/wr-live/.meta/lane.json", map[string]any{"pane_id": "w1:p1", "model": "claude-opus-5-5"})
	writeLaneJSON(t, lanes+"/wr-far/.meta/forward.json", map[string]any{"machine": "box2", "pane_id": "w1:p3",
		"model": "gpt-6.1-sol"})
	writeLaneJSON(t, lanes+"/.archive/wr-old-g1/.meta/lane.json", map[string]any{"pane_id": "w1:p5", "model": "gpt-6.1-sol"})
	writeLaneJSON(t, lanes+"/.archive/wr-old-g2/.meta/lane.json", map[string]any{"pane_id": "w1:p6",
		"model": "gemini-4-neon-high"})
	past := time.Now().Add(-time.Hour)
	os.Chtimes(lanes+"/.archive/wr-old-g1", past, past)
	writeLaneJSON(t, lanes+"/wr-bare/.meta/lane.json", map[string]any{"pane_id": "w1:p4", "kind": "claude"})
	writeLaneJSON(t, lanes+"/wr-glm/.meta/lane.json", map[string]any{"pane_id": "w1:p7", "kind": "pi", "model": "zai/glm-5"})
	for _, test := range []struct {
		lane, vendor string
	}{{"wr-live", VendorAnthropic}, {"wr-far", VendorOpenAI}, {"wr-old", VendorGoogle}, {"wr-glm", VendorOther}} {
		vendors, lanes, err := ResolveAuthors([]string{test.lane}, nil)
		if err != nil || strings.Join(vendors, ",") != test.vendor || strings.Join(lanes, ",") != test.lane {
			t.Errorf("--for %s: %v %v %v", test.lane, vendors, lanes, err)
		}
	}
	vendors, named, err := ResolveAuthors([]string{"wr-live,wr-far", "wr-old"}, []string{"Anthropic", "mistral"})
	if err != nil || strings.Join(vendors, ",") != "anthropic,openai,google,mistral" ||
		strings.Join(named, ",") != "wr-live,wr-far,wr-old" {
		t.Errorf("%v %v %v", vendors, named, err)
	}
	for _, test := range []struct {
		forGiven, authorGiven []string
		words                 string
	}{
		{[]string{"wr-bare"}, nil, "--for wr-bare: its start record records no model, so its vendor cannot be told: " +
			"pass it with --author anthropic|google|openai instead"},
		{[]string{"wr-none"}, nil, "--for wr-none: no lane of that name is recorded here (live, forwarded or archived)"},
		{[]string{"wr-live,"}, nil, "--for takes a comma-separated list with no empty item"},
		{nil, []string{"open ai"}, "--author open ai: a vendor is anthropic, google, openai or another one's name"},
	} {
		if _, _, err := ResolveAuthors(test.forGiven, test.authorGiven); err == nil || !strings.Contains(errText(err), test.words) {
			t.Errorf("%v %v: %v", test.forGiven, test.authorGiven, err)
		}
	}
}

func TestAReviewStartWithoutItsAuthorsIsRefusedOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(authorsChain, true)
	done := l.start("rev-z", []string{"--role", "review", "--cwd", l.cwd}, table)
	if done.code != 1 || !strings.Contains(done.stderr, "lane start --role review needs the authors of the work it "+
		"reviews: --for <lane>[,<lane>...]") || !strings.Contains(done.stderr, "--author <vendor>[,<vendor>...]") ||
		len(l.callsOf("tab create")) != 0 || exists(l.lanes()+"/rev-z/.meta/lane.json") {
		t.Error(done)
	}
	other := l.start("wr-z", []string{"--role", "writer", "--for", "wr-a", "--cwd", l.cwd}, table)
	if other.code != 1 || !strings.Contains(other.stderr, "--for and --author name the authors of the work a review "+
		"reviews: they go with --role review only") || len(l.callsOf("tab create")) != 0 {
		t.Error(other)
	}
}

func TestAReviewStartWithoutItsAuthorsIsRefusedOnRex(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	seed(t, config, map[string]string{"loomux/routing.toml": authorsChain})
	done := f.lane([]string{"start", "rev-z", "--role", "review", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle",
		"XDG_CONFIG_HOME="+config)
	if _, err := os.Stat(f.lanes + "/rev-z/.meta/lane.json"); done.code != 1 || err == nil || len(f.calls()) != 0 ||
		!strings.Contains(done.stderr, "needs the authors of the work it reviews: --for <lane>") {
		t.Error(done)
	}
}

func TestTheWalkSkipsTheAuthorsVendorNamedByForOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(authorsChain, true)
	writeLaneJSON(t, l.lanes()+"/.archive/wr-a-g1/.meta/lane.json", map[string]any{"pane_id": "w9:p9", "kind": "claude",
		"model": "claude-opus-5-5"})
	done := l.start("rev-a", []string{"--role", "review", "--for", "wr-a", "--cwd", l.cwd}, table)
	if done.code != 0 || fallbackLine(done.stdout) != "FALLBACK: role review: claude / claude-opus-5-5 / high -> route "+
		"2/3 agy / gemini-4-neon-high: skipped claude / claude-opus-5-5 / high (vendor anthropic is the authors' "+
		"(principle 8))" || strings.Contains(strings.Join(l.callsOf("agent start"), " "), "--kind claude") {
		t.Fatal(done)
	}
	record := l.record("rev-a")
	route, _ := record["route"].(map[string]any)
	if record["kind"] != "agy" || route["index"] != 2.0 || len(anyList(route["skipped"])) != 1 ||
		strings.Join(stringList(record["authors"]), ",") != "anthropic" ||
		strings.Join(stringList(record["review_for"]), ",") != "wr-a" {
		t.Fatal(record)
	}
}

func TestTheWalkSkipsTheAuthorsVendorNamedByAuthorOnRex(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	seed(t, config, map[string]string{"loomux/routing.toml": authorsChain})
	done := f.lane([]string{"start", "rev-a", "--role", "review", "--author", "anthropic,google", "--cwd", f.cwd},
		"FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
	if done.code != 0 || !strings.Contains(done.stdout, "FALLBACK: role review: claude / claude-opus-5-5 / high -> route "+
		"3/3 codex / gpt-6.1-sol: skipped claude / claude-opus-5-5 / high (vendor anthropic is the authors' (principle "+
		"8)); agy / gemini-4-neon-high (vendor google is the authors' (principle 8))") {
		t.Fatalf("%s%s", done, f.startEvidence("rev-a"))
	}
	if record := f.record("rev-a"); record["kind"] != "codex" ||
		strings.Join(stringList(record["authors"]), ",") != "anthropic,google" {
		t.Fatal(record)
	}
}

func TestAPinnedRouteOfTheAuthorsVendorIsRefused(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(authorsChain, true)
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--route", "1"}, "--route 1: route 1 of role review's chain in " + l.base + "/config/loomux/routing.toml " +
			"(claude / claude-opus-5-5 / high) is of the authors' vendor anthropic: a review is never of its authors' vendor"},
		{[]string{"--no-fallback"}, "role review: route 1 (claude / claude-opus-5-5 / high) is of the authors' vendor " +
			"anthropic and no other route is walked to (--no-fallback)"},
		{[]string{"--effort", "medium"}, "is of the authors' vendor anthropic and no other route is walked to (explicit " +
			"--effort pin route 1)"},
	} {
		done := l.start("rev-z", append([]string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd},
			test.flags...), table)
		if done.code != 1 || !strings.Contains(done.stderr, test.words) || len(l.callsOf("tab create")) != 0 ||
			exists(l.lanes()+"/rev-z/.meta/lane.json") {
			t.Errorf("%v: %s", test.flags, done)
		}
	}
	if done := l.start("rev-b", []string{"--role", "review", "--author", "anthropic", "--route", "3", "--cwd", l.cwd},
		table); done.code != 0 || l.record("rev-b")["kind"] != "codex" {
		t.Error(done)
	}
}

func TestAListedReviewModelOfTheAuthorsVendorIsRefused(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table("[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = " +
		"\"openrouter-alt\"\nmodel = \"anthropic/claude-opus-5-5\"\n\n[roles.review]\nkind = \"pi\"\nmodel = " +
		"\"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n")
	pick := func(author string) (*RoutePlan, error) {
		return Plan(&RoleArgs{Role: "review", Kind: "pi", HasKind: true, Model: "openrouter-alt/anthropic/claude-opus-5-5",
			HasModel: true, Author: []string{author}}, path)
	}
	if _, err := pick("anthropic"); err == nil || !strings.Contains(errText(err), "explicit --kind pi --model "+
		"openrouter-alt/anthropic/claude-opus-5-5: that listed review model is of the authors' vendor anthropic") {
		t.Error(err)
	}
	if plan, err := pick("openai"); err != nil || !plan.Listed {
		t.Error(plan, err)
	}
}

func TestEveryRouteOfTheAuthorsVendorRefusesTheStart(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(authorsChain, true)
	done := l.start("rev-z", []string{"--role", "review", "--author", "openai,anthropic", "--author", "google", "--cwd",
		l.cwd}, table)
	if done.code != 1 || !strings.Contains(done.stderr, "role review: every route of its chain in "+l.base+
		"/config/loomux/routing.toml left to walk is of the authors' vendors openai, anthropic, google: a review is "+
		"never of its authors' vendor") || len(l.callsOf("tab create")) != 0 {
		t.Error(done)
	}
}

func TestAReviewEntryOfNoKnownVendorIsRefusedAtLoad(t *testing.T) {
	r := newRoutingTables(t)
	for _, test := range [][2]string{
		{"[roles.review]\nkind = \"agy\"\n", "role review's route 1 (agy): it names no model, so its vendor cannot be told"},
		{"[roles.review]\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n", "model zai/glm-5 is of no known family"},
		{chainOf("agy gemini-4-neon-high", "pi openai-codex/my-model"), "role review's route 2 (pi / openai-codex/my-model)"},
		{chainOf("pi openrouter/anthropic/gpt-6"), "model openrouter/anthropic/gpt-6 names two vendors"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	// Another role's route of no known family is no review's: it loads.
	if _, err := LoadTable(r.table("[roles.ops]\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n")); err != nil {
		t.Error(err)
	}
}

func TestTheReviewChainMustCoverEveryWriterAndCoordinatorVendor(t *testing.T) {
	r := newRoutingTables(t)
	listed := "[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter\"\n" +
		"model = \"openai/gpt-6.2-sol\"\n\n"
	for _, test := range [][2]string{
		{"[roles.writer]\nkind = \"claude\"\n\n[roles.review]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n",
			"vendor anthropic (role writer's route 1, claude) is not covered: role review's chain has no subscription " +
				"route of another vendor"},
		// agy without a model can be either vendor it serves: one review vendor never covers both.
		{"[roles.writer]\nkind = \"agy\"\n\n[roles.review]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n",
			"vendor google (role writer's route 1, agy) is not covered"},
		// a metered review route of another vendor covers nothing.
		{listed + "[roles.coordinator]\nkind = \"codex\"\nmodel = \"gpt-6.1-sol\"\n\n" +
			chainOf("codex gpt-6.1-terra", "pi openrouter/openai/gpt-6.2-sol") +
			"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter/google/gemini-4-carbon\"\n\n" +
			"[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter\"\nmodel = \"google/gemini-4-carbon\"\n",
			"vendor openai (role coordinator's route 1, codex / gpt-6.1-sol) is not covered"},
		{listed + "[roles.writer]\nkind = \"codex\"\n\n" + chainOf("codex gpt-6.1-terra", "pi openrouter/openai/gpt-6.2-sol"),
			"vendor openai (role writer's route 1, codex) is not covered"},
		{"[[roles.writer.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n[[roles.writer.routes]]\nkind = " +
			"\"codex\"\nmodel = \"gpt-6.1-sol\"\n\n[roles.review]\nkind = \"codex\"\nmodel = \"gpt-6.1-terra\"\n",
			"vendor openai (role writer's route 2, codex / gpt-6.1-sol) is not covered"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	for _, text := range []string{
		authorsChain,
		"[roles.writer]\nkind = \"agy\"\n\n" + chainOf("agy gemini-4-neon-high", "codex gpt-6.1-sol"),
		"[roles.writer]\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n\n[roles.review]\nkind = \"codex\"\nmodel = \"gpt-6.1-sol\"\n",
		"[roles.writer]\nkind = \"claude\"\n", // no review route: every review start is refused anyway
	} {
		if _, err := LoadTable(r.table(text)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestRerouteKeepsTheAuthorsAndSkipsTheirVendorOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing("[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n"+
		"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n"+
		"[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.1-sol\"\n", true)
	if done := l.start("rev-p", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-p")["kind"] != "agy" {
		t.Fatal(done)
	}
	done := l.lane([]string{"reroute", "rev-p", "--reason", "test"}, table)
	if done.code != 0 || !strings.Contains(done.stdout, "-> route 3/3 codex / gpt-6.1-sol: skipped agy / "+
		"gemini-4-neon-high (lane reroute: rev-p failed on route 1: test); claude / claude-opus-5-5 (vendor anthropic is "+
		"the authors' (principle 8))") {
		t.Fatal(done)
	}
	if record := l.record("rev-p"); record["kind"] != "codex" ||
		strings.Join(stringList(record["authors"]), ",") != "anthropic" {
		t.Fatal(record)
	}
}

// A review recorded before #415 names no authors: its restart could take their vendor, so reroute refuses it.
func TestRerouteRefusesAReviewRecordedWithoutItsAuthors(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(authorsChain, true)
	if done := l.start("rev-o", []string{"--role", "review", "--author", "openai", "--cwd", l.cwd}, table); done.code != 0 {
		t.Fatal(done)
	}
	record := l.record("rev-o")
	delete(record, "authors")
	writeLaneJSON(t, l.lanes()+"/rev-o/.meta/lane.json", record)
	done := l.lane([]string{"reroute", "rev-o", "--reason", "test"}, table)
	if done.code != 1 || !strings.Contains(done.stderr, "rev-o: its record names no authors (a review started before "+
		"#415)") || len(l.callsOf("pane close")) != 0 || l.record("rev-o")["generation"] != record["generation"] {
		t.Error(done)
	}
}

func TestRerouteOfAReviewThereKeepsItsAuthorsInThePointer(t *testing.T) {
	f := newForward(t)
	chain := chainOf("claude claude-a", "pi google-ai-ultra/gemini-x", "pi openai-codex/gpt-x")
	f.tables(chain, peerRoutes)
	if started := f.lane([]string{"start", "fix-x", "--role", "review", "--author", "google", "--cwd", f.worktree,
		"--machine", "box2"}, f.peerConfig()); started.code != 0 {
		t.Fatal(started)
	}
	if pointer := f.pointer("fix-x"); strings.Join(stringList(pointer["authors"]), ",") != "google" ||
		strings.Join(stringList(f.peerRecord("fix-x")["authors"]), ",") != "google" {
		t.Fatal(pointer, f.peerRecord("fix-x"))
	}
	f.failedThere("claude/claude-a", "⎿ Usage limit reached")
	done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1")
	if done.code != 0 || !strings.Contains(done.stdout, "-> route 3/3 pi / openai-codex/gpt-x: skipped claude / claude-a "+
		"(lane reroute: fix-x failed on route 1: claude/claude-a: ⎿ Usage limit reached); pi / google-ai-ultra/gemini-x "+
		"(vendor google is the authors' (principle 8))") {
		t.Fatal(done)
	}
	if pointer := f.pointer("fix-x"); pointer["model"] != "openai-codex/gpt-x" ||
		strings.Join(stringList(pointer["authors"]), ",") != "google" {
		t.Fatal(pointer)
	}
}

// stringList is a decoded JSON list of strings.
func stringList(value any) []string {
	var out []string
	for _, item := range anyList(value) {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}
