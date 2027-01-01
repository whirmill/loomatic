package lane

// #415: a review start names the authors of the work it reviews (--for <lane>, --author <vendor>), and no route of
// their vendor is taken: skipped on the walk, refused on --route N, a pinned entry 1 and a listed review model; the
// authors survive `lane reroute`, here and on another machine; a table whose review chain cannot be told apart by
// vendor, or covers no writer or coordinator vendor with a subscription route of another vendor, is refused.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const authorsChain = `[roles.review]
class = "review"

[[roles.review.routes]]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[[roles.review.routes]]
kind = "agy"
model = "gemini-4-neon-high"

[[roles.review.routes]]
kind = "codex"
model = "gpt-6.2-sol"

[roles.writer]
class = "write"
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
		"gpt-6.2-sol":                            VendorOpenAI,
		"anthropic/claude-opus-5-5":              VendorAnthropic,
		"google-ai-ultra/gemini-4-neon":          VendorGoogle,
		"google-ai-ultra/claude-opus-5-5:high":   VendorAnthropic, // a provider's name is no vendor: the family tells
		"openai-codex/gpt-6.2-sol":               VendorOpenAI,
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
		"opus[1m]":                               VendorAnthropic, // Claude Code's context suffix
		"claude-opus-5-5[1m]":                    VendorAnthropic,
		"sonnet[1m]":                             VendorAnthropic,
		"o1":                                     VendorOpenAI, // OpenAI's o-series
		"o3":                                     VendorOpenAI,
		"o4-mini":                                VendorOpenAI,
		"openai-codex/o3":                        VendorOpenAI,
		"o3x":                                    VendorOther,
		"oxygen-1":                               VendorOther,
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
		"model": "gpt-6.2-sol"})
	writeLaneJSON(t, lanes+"/.archive/wr-old-g1/.meta/lane.json", map[string]any{"pane_id": "w1:p5", "model": "gpt-6.2-sol"})
	writeLaneJSON(t, lanes+"/.archive/wr-old-g2/.meta/lane.json", map[string]any{"pane_id": "w1:p6",
		"model": "gemini-4-neon-high"})
	past := time.Now().Add(-time.Hour)
	os.Chtimes(lanes+"/.archive/wr-old-g1", past, past)
	writeLaneJSON(t, lanes+"/wr-bare/.meta/lane.json", map[string]any{"pane_id": "w1:p4", "kind": "agy"})
	writeLaneJSON(t, lanes+"/wr-pi/.meta/lane.json", map[string]any{"pane_id": "w1:p8", "kind": "pi"})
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
	// A pending forwarded start of an archived name: its archive is another lane's.
	if err := WritePending("wr-old", Target{Label: "box2"}, "n1", "", "/work", ""); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		forGiven, authorGiven []string
		words                 string
	}{
		{[]string{"wr-bare"}, nil, "--for wr-bare: its start record records no model, so its vendor cannot be told: " +
			"pass it with --author anthropic|google|openai instead"},
		{[]string{"wr-none"}, nil, "--for wr-none: no lane of that name is recorded here (live, forwarded or archived)"},
		{[]string{"wr-old"}, nil, "--for wr-old: its start forwarded to box2 is still pending"},
		{[]string{"wr-pi"}, nil, "--for wr-pi: its start record records no model, so its vendor cannot be told"},
		{[]string{"wr-live,"}, nil, "--for takes a comma-separated list with no empty item"},
		{nil, []string{"open ai"}, "--author open ai: a vendor is anthropic, google, openai or another one's name"},
	} {
		if _, _, err := ResolveAuthors(test.forGiven, test.authorGiven); err == nil || !strings.Contains(errText(err), test.words) {
			t.Errorf("%v %v: %v", test.forGiven, test.authorGiven, err)
		}
	}
}

// One engine test for the Herdr and the Rex twin (#469): refused before any backend call, login check or record.
func TestAReviewStartWithoutItsAuthorsIsRefused(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(authorsChain)
		code, out, errs := e.start(checks, "rev-z", "--role", "review")
		e.refusedBefore(t, checks, code, out, errs, "lane start --role review needs the authors of the work it "+
			"reviews: --for <lane>[,<lane>...]", "rev-z")
		if code != 1 || !strings.Contains(errs, "--author <vendor>[,<vendor>...]") {
			t.Error(code, out, errs)
		}
		code, out, errs = e.start(checks, "wr-z", "--role", "writer", "--for", "wr-a")
		e.refusedBefore(t, checks, code, out, errs, "--for and --author name the authors of the work a review "+
			"reviews: they go with --role review only", "wr-z")
		if code != 1 {
			t.Error(code, out, errs)
		}
	})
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
		"3/3 codex / gpt-6.2-sol: skipped claude / claude-opus-5-5 / high (vendor anthropic is the authors' (principle "+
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
		"\"openrouter-alt\"\nmodel = \"anthropic/claude-opus-5-5\"\n\n[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = " +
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
		{"[roles.review]\nclass = \"review\"\nkind = \"agy\"\n", "role review's route 1 (agy): it names no model, so its vendor cannot be told"},
		{"[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n", "model zai/glm-5 is of no known family"},
		{chainOf("agy gemini-4-neon-high", "pi openai-codex/my-model"), "role review's route 2 (pi / openai-codex/my-model)"},
		{chainOf("pi openrouter/anthropic/gpt-6"), "model openrouter/anthropic/gpt-6 names two vendors"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	// Another role's route of no known family is no review's: it loads.
	if _, err := LoadTable(r.table("[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n")); err != nil {
		t.Error(err)
	}
}

func TestTheReviewChainMustCoverEveryWriterAndCoordinatorVendor(t *testing.T) {
	r := newRoutingTables(t)
	listed := "[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter\"\n" +
		"model = \"openai/gpt-6.2-sol\"\n\n"
	for _, test := range [][2]string{
		{"[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n\n[roles.review]\nclass = \"review\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n",
			"vendor anthropic (role writer's route 1, claude) is not covered: role review's chain has no subscription " +
				"route of another vendor"},
		// agy without a model can be either vendor it serves: one review vendor never covers both.
		{"[roles.writer]\nclass = \"write\"\nkind = \"agy\"\n\n[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n",
			"vendor google (role writer's route 1, agy) is not covered"},
		// a metered review route of another vendor covers nothing.
		{listed + "[roles.coordinator]\nclass = \"coordinate\"\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n\n" +
			chainOf("codex gpt-6.1-terra", "pi openrouter/openai/gpt-6.2-sol") +
			"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter/google/gemini-4-carbon\"\n\n" +
			"[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter\"\nmodel = \"google/gemini-4-carbon\"\n",
			"vendor openai (role coordinator's route 1, codex / gpt-6.2-sol) is not covered"},
		{listed + "[roles.writer]\nclass = \"write\"\nkind = \"codex\"\n\n" + chainOf("codex gpt-6.1-terra", "pi openrouter/openai/gpt-6.2-sol"),
			"vendor openai (role writer's route 1, codex) is not covered"},
		{"[roles.writer]\nclass = \"write\"\n\n[[roles.writer.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n[[roles.writer.routes]]\nkind = " +
			"\"codex\"\nmodel = \"gpt-6.2-sol\"\n\n[roles.review]\nclass = \"review\"\nkind = \"codex\"\nmodel = \"gpt-6.1-terra\"\n",
			"vendor openai (role writer's route 2, codex / gpt-6.2-sol) is not covered"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	for _, text := range []string{
		authorsChain,
		"[roles.writer]\nclass = \"write\"\nkind = \"agy\"\n\n" + chainOf("agy gemini-4-neon-high", "codex gpt-6.2-sol"),
		"[roles.writer]\nclass = \"write\"\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n\n[roles.review]\nclass = \"review\"\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n",
		"[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n", // no review route: every review start is refused anyway
	} {
		if _, err := LoadTable(r.table(text)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestRerouteKeepsTheAuthorsAndSkipsTheirVendorOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing("[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n"+
		"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n"+
		"[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n", true)
	if done := l.start("rev-p", []string{"--role", "review", "--author", "anthropic", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-p")["kind"] != "agy" {
		t.Fatal(done)
	}
	done := l.lane([]string{"reroute", "rev-p", "--reason", "test"}, table)
	if done.code != 0 || !strings.Contains(done.stdout, "-> route 3/3 codex / gpt-6.2-sol: skipped agy / "+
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

// A lane on a single-vendor harness (claude, codex) with no model, or one of no known family, is that harness's
// vendor for --for; agy and pi keep the model's.
func TestForTakesASingleVendorHarnessesVendorForAModelItCannotTell(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	lanes := state + "/lane"
	writeLaneJSON(t, lanes+"/wr-claude/.meta/lane.json", map[string]any{"pane_id": "w1:p1", "kind": "claude"})
	writeLaneJSON(t, lanes+"/wr-codex/.meta/lane.json", map[string]any{"pane_id": "w1:p2", "kind": "codex",
		"model": "my-codex-model"})
	writeLaneJSON(t, lanes+"/wr-ctx/.meta/lane.json", map[string]any{"pane_id": "w1:p3", "kind": "claude",
		"model": "opus[1m]"})
	writeLaneJSON(t, lanes+"/wr-far/.meta/forward.json", map[string]any{"machine": "box2", "pane_id": "w1:p4",
		"kind": "codex"})
	writeLaneJSON(t, lanes+"/wr-agy/.meta/lane.json", map[string]any{"pane_id": "w1:p5", "kind": "agy",
		"model": "my-agy-model"})
	for lane, vendor := range map[string]string{"wr-claude": VendorAnthropic, "wr-codex": VendorOpenAI,
		"wr-ctx": VendorAnthropic, "wr-far": VendorOpenAI, "wr-agy": VendorOther} {
		if vendors, _, err := ResolveAuthors([]string{lane}, nil); err != nil || strings.Join(vendors, ",") != vendor {
			t.Errorf("--for %s: %v %v, want %s", lane, vendors, err, vendor)
		}
	}
}

func TestTheCoverageTakesASingleVendorHarnessesVendorForAModelOfNoKnownFamily(t *testing.T) {
	r := newRoutingTables(t)
	for _, test := range [][2]string{
		{"[roles.writer]\nclass = \"write\"\nkind = \"codex\"\nmodel = \"my-codex-model\"\n\n[roles.review]\nclass = \"review\"\nkind = \"codex\"\nmodel = " +
			"\"gpt-6.2-sol\"\n", "vendor openai (role writer's route 1, codex / my-codex-model) is not covered"},
		{"[roles.coordinator]\nclass = \"coordinate\"\nkind = \"claude\"\nmodel = \"opus[1m]\"\n\n[roles.review]\nclass = \"review\"\nkind = \"claude\"\nmodel = " +
			"\"claude-opus-5-5\"\n", "vendor anthropic (role coordinator's route 1, claude / opus[1m]) is not covered"},
		{"[roles.writer]\nclass = \"write\"\nkind = \"codex\"\nmodel = \"o3\"\n\n[roles.review]\nclass = \"review\"\nkind = \"codex\"\nmodel = " +
			"\"gpt-6.2-sol\"\n", "vendor openai (role writer's route 1, codex / o3) is not covered"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	// agy and pi keep today's rule: a model of no known family is "other", which any known review vendor covers.
	if _, err := LoadTable(r.table("[roles.writer]\nclass = \"write\"\nkind = \"agy\"\nmodel = \"my-agy-model\"\n\n[roles.review]\nclass = \"review\"\nkind = " +
		"\"codex\"\nmodel = \"gpt-6.2-sol\"\n")); err != nil {
		t.Error(err)
	}
}

func TestAListedReviewModelOfNoTellableVendorIsRefused(t *testing.T) {
	r := newRoutingTables(t)
	for model, words := range map[string]string{
		"mistral/mistral-large": "that listed review model is of no known family, so it cannot be told apart from " +
			"the authors' vendor mistral",
		"anthropic/gpt-6": "that listed review model names two vendors, so it cannot be told apart from the authors' " +
			"vendor mistral",
	} {
		path := r.table("[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = " +
			"\"openrouter-alt\"\nmodel = \"" + model + "\"\n\n[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = " +
			"\"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n")
		_, err := Plan(&RoleArgs{Role: "review", Kind: "pi", HasKind: true, Model: "openrouter-alt/" + model,
			HasModel: true, Author: []string{"mistral"}}, path)
		if err == nil || !strings.Contains(errText(err), "explicit --kind pi --model openrouter-alt/"+model+": "+words) {
			t.Errorf("%s: %v", model, err)
		}
	}
}

// A coordinator without the #415 check (or a crafted envelope) forwards a review start: the target checks its
// authors itself.
func TestAForwardedReviewStartIsCheckedForItsAuthorsThereOnHerdr(t *testing.T) {
	f := newForward(t)
	review := func(authors ...any) map[string]any {
		start := map[string]any{"role": "review", "role_class": "review", "routed": true, "explicit": []any{}}
		if len(authors) > 0 {
			start["authors"] = authors
		}
		return start
	}
	argv := func(model string) []string {
		return []string{"start", "fix-x", "--kind", "claude", "--model", model, "--cwd", f.worktree}
	}
	f.nothingStarted(f.forwardedThere(argv("claude-opus-5-5"), review(), nil),
		"the forwarded review start of fix-x names no authors")
	f.nothingStarted(f.forwardedThere(argv("claude-opus-5-5"), review("anthropic"), nil),
		"the forwarded review start of fix-x: model claude-opus-5-5 is of the authors' vendor anthropic")
	f.nothingStarted(f.forwardedThere(argv("my-model"), review("openai"), nil),
		"the forwarded review start of fix-x: model 'my-model' is of no known vendor")
	// A crafted envelope's authors are checked as --author checks them: never matched loosely.
	for _, author := range []any{"Anthropic", " "} {
		f.nothingStarted(f.forwardedThere(argv("claude-opus-5-5"), review(author), nil),
			"the forwarded review start of fix-x names an invalid author")
	}
}

func TestAForwardedReviewStartIsCheckedForItsAuthorsThereOnRex(t *testing.T) {
	f := newRexFixture(t)
	f.constants["mux_lane.forwarding.MACHINE_LABEL"] = "box2"
	for _, test := range []struct {
		authors []any
		words   string
	}{
		{nil, "the forwarded review start of fix-x names no authors"},
		{[]any{"google", "anthropic"}, "the forwarded review start of fix-x: model claude-opus-5-5 is of the " +
			"authors' vendors google, anthropic"},
	} {
		start := map[string]any{"role": "review", "role_class": "review", "routed": true, "explicit": []any{}}
		if test.authors != nil {
			start["authors"] = test.authors
		}
		envelope, _ := json.Marshal(map[string]any{"interface": ForwardInterface(), "nonce": strings.Repeat("ab", 16), "backend": "rex",
			"argv":   []string{"start", "fix-x", "--kind", "claude", "--model", "claude-opus-5-5", "--cwd", f.cwd},
			"caller": map[string]any{"machine": "mac", "pane": "block:09-mac", "target": "box2"}, "files": []any{},
			"cursors": map[string]any{}, "expect": map[string]any{}, "held": false, "start": start})
		out := runInput(t, f.laneBin, []string{"forwarded", "--interface", strconv.Itoa(ForwardInterface())}, withoutKeys(f.env(), "REX_BLOCK"),
			string(envelope)+"\n")
		// Refused before anything was made there, the trailer says so (#407's created: false).
		if out.code == 0 || !strings.Contains(out.stderr, test.words) || len(newWindowCalls(f)) != 0 ||
			exists(f.lanes+"/fix-x/.meta/lane.json") || !strings.Contains(out.stdout, `"created":false`) {
			t.Error(test.words, out)
		}
	}
}

// Every start's billing check reads [billing] alone: a [roles.*] the table refuses stops --role starts and `lane
// route`, never an explicit --kind start.
func TestARefusedRoleTableNeverStopsAnExplicitStart(t *testing.T) {
	l := newLifecycle(t)
	text := "[billing]\nmetered = \"deny\"\n\n[roles.review]\nclass = \"review\"\nkind = \"agy\"\n\n[roles.ops]\nclass = \"read\"\nkind = \"codex\"\n"
	refusal := "role review's route 1 (agy): it names no model, so its vendor cannot be told"
	l.routing(text, true)
	if _, err := LoadBilling(l.base + "/config/loomux/routing.toml"); err != nil {
		t.Fatal(err)
	}
	l.refusedBefore(t, l.billingStart("lane-z", text, true, "--role", "ops"), refusal, "lane-z")
	if route := l.lane([]string{"route"}, l.routing(text, true)); route.code == 0 || !strings.Contains(route.stderr, refusal) {
		t.Error(route)
	}
	// [billing] still holds for an explicit start.
	l.refusedBefore(t, l.billingStart("lane-y", text, true, "--kind", "pi", "--model", "openrouter/openai/model-a",
		"--effort", "high"), `is refused: metered = "deny"`, "lane-y")
	if done := l.billingStart("lane-ok", text, true, "--kind", "codex"); done.code != 0 || l.record("lane-ok")["kind"] != "codex" {
		t.Error(done)
	}
}

// A review's --for lanes stay in its record after `lane reroute`: kept as recorded, never resolved again.
func TestRerouteKeepsTheReviewForLanesOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(authorsChain, true)
	writeLaneJSON(t, l.lanes()+"/.archive/wr-a-g1/.meta/lane.json", map[string]any{"pane_id": "w9:p9", "kind": "claude",
		"model": "claude-opus-5-5"})
	if done := l.start("rev-f", []string{"--role", "review", "--for", "wr-a", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("rev-f")["kind"] != "agy" {
		t.Fatal(done)
	}
	os.RemoveAll(l.lanes() + "/.archive/wr-a-g1") // pruned: a reroute never resolves --for again
	done := l.lane([]string{"reroute", "rev-f", "--reason", "test"}, table)
	if done.code != 0 || !strings.Contains(done.stdout, "-> route 3/3 codex / gpt-6.2-sol") {
		t.Fatal(done)
	}
	if record := l.record("rev-f"); record["kind"] != "codex" ||
		strings.Join(stringList(record["authors"]), ",") != "anthropic" ||
		strings.Join(stringList(record["review_for"]), ",") != "wr-a" {
		t.Fatal(record)
	}
}

func TestTheHelpNamesTheReviewAuthors(t *testing.T) {
	if !strings.Contains(Synopsis, "[--for LANE[,...]] [--author VENDOR[,...]]") {
		t.Error("synopsis")
	}
	if !strings.Contains(CommandHelp["start"], "--role review needs its authors: --for LANE") {
		t.Error("start")
	}
	if !strings.Contains(CommandHelp["reroute"], "A review keeps its\nauthors (and its --for lanes, as recorded); one "+
		"recorded before #415 names none and is refused.") {
		t.Error("reroute")
	}
}

func TestRerouteOfAReviewThereKeepsItsReviewForLanesInThePointer(t *testing.T) {
	f := newForward(t)
	chain := chainOf("claude claude-a", "pi google-ai-ultra/gemini-x", "pi openai-codex/gpt-x")
	f.tables(chain, peerRoutes)
	writeLaneJSON(t, f.lanes+"/.archive/wr-g-g1/.meta/lane.json", map[string]any{"pane_id": "w9:p9", "kind": "agy",
		"model": "gemini-4-neon-high"})
	if started := f.lane([]string{"start", "fix-x", "--role", "review", "--for", "wr-g", "--cwd", f.worktree,
		"--machine", "box2"}, f.peerConfig()); started.code != 0 {
		t.Fatal(started)
	}
	os.RemoveAll(f.lanes + "/.archive/wr-g-g1")
	f.failedThere("claude/claude-a", "⎿ Usage limit reached")
	if done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1"); done.code != 0 {
		t.Fatal(done)
	}
	if pointer := f.pointer("fix-x"); pointer["model"] != "openai-codex/gpt-x" ||
		strings.Join(stringList(pointer["authors"]), ",") != "google" ||
		strings.Join(stringList(pointer["review_for"]), ",") != "wr-g" ||
		strings.Join(stringList(f.peerRecord("fix-x")["review_for"]), ",") != "wr-g" {
		t.Fatal(pointer, f.peerRecord("fix-x"))
	}
}
