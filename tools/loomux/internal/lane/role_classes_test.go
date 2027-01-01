package lane

// #415 (PR B3): roles are routing-table data. Every [roles.<name>] is a role with a class (coordinate, write, read,
// review, advise: verbs since #649) and an optional about; every role declares its class, and the protected roles
// coordinator, review and advisor keep theirs (one way: another role may take any class); the code keys on the class:
// a custom review-class role (audit) gets the whole review behavior, a custom write or read role starts by its class;
// `lane route` lists the roles, the brief names the role and its class, the record stores it (a live record is read
// strictly, #649), and a forwarded start carries it.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const classesTable = `[roles.engineer]
class = "write"
about = "implementation in its own worktree"
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.audit]
class = "review"
about = "security audits"

[[roles.audit.routes]]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[[roles.audit.routes]]
kind = "agy"
model = "gemini-4-neon-high"

[[roles.audit.routes]]
kind = "codex"
model = "gpt-6.2-sol"

[roles.research]
class = "read"
kind = "codex"
effort = "medium"
`

func TestRoleClassesAreReadAndRefusedAtLoad(t *testing.T) {
	r := newRoutingTables(t)
	chains, err := LoadTable(r.table(classesTable))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(chains.Order, ",") != "engineer,audit,research" || chains.Class["engineer"] != ClassWrite ||
		chains.Class["audit"] != ClassReview || chains.Class["research"] != ClassRead ||
		chains.About["engineer"] != "implementation in its own worktree" || chains.About["research"] != "" ||
		len(chains.Get("audit")) != 3 {
		t.Fatalf("%+v", chains)
	}
	if known := strings.Join(chains.Known(), ","); known != "engineer,audit,research,coordinator,review,advisor" {
		t.Error(known) // writer and ops are no built-in roles since #649
	}
	// The lifecycle table, every role with its class, loads; a protected role it does not route keeps its class.
	old, err := LoadTable(r.table(lifecycleRoutes))
	if err != nil || old.Class["writer"] != ClassWrite || old.Class["review"] != ClassReview ||
		old.Class["ops"] != ClassRead || len(old.Order) != 3 {
		t.Fatal(old, err)
	}
	if class, ok := old.ClassOf("coordinator"); !ok || class != ClassCoordinate {
		t.Error(class, ok) // a built-in role the table does not route
	}
	// A role that is not protected takes the class the table gives it, whatever its name (#649: one way).
	moved, err := LoadTable(r.table("[roles.ops]\nclass = \"write\"\nkind = \"codex\"\n\n[roles.writer]\nclass = \"read\"\n" +
		"kind = \"codex\"\n\n[roles.lead]\nclass = \"coordinate\"\nkind = \"codex\"\n\n[roles.counsel]\nclass = " +
		"\"advise\"\nkind = \"codex\"\n"))
	if err != nil || moved.Class["ops"] != ClassWrite || moved.Class["writer"] != ClassRead ||
		moved.Class["lead"] != ClassCoordinate || moved.Class["counsel"] != ClassAdvise {
		t.Fatal(moved, err)
	}
	for _, test := range [][2]string{
		{"[roles.engineer]\nclass = \"builder\"\nkind = \"codex\"\n",
			"[roles.engineer]: class must be one of coordinate, write, read, review, advise, not 'builder'"},
		{"[roles.engineer]\nclass = 1\nkind = \"codex\"\n", "class must be one of coordinate, write, read, review, advise, not 1"},
		{"[roles.engineer]\nkind = \"codex\"\n", "[roles.engineer]: role engineer has no class: add class = \"<class>\""},
		// Every role declares its class (#649), a protected or formerly built-in one too: the fix names it.
		{"[roles.writer]\nkind = \"codex\"\n", "[roles.writer]: role writer has no class: add class = \"write\" (one of " +
			"coordinate, write, read, review, advise; every role declares one since #649)"},
		{"[roles.ops]\nkind = \"codex\"\n", "[roles.ops]: role ops has no class: add class = \"read\""},
		{"[roles.coordinator]\nkind = \"codex\"\n", "[roles.coordinator]: role coordinator has no class: add class = \"coordinate\""},
		{"[roles.review]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n", "role review has no class: add class = \"review\""},
		{"[roles.engineer]\nclass = \"write\"\nabout = 1\nkind = \"codex\"\n", "about must be one line of text, not 1"},
		{"[roles.engineer]\nclass = \"write\"\nabout = \"two\\nlines\"\nkind = \"codex\"\n", "about must be one line of text"},
		{"[roles.Engineer]\nclass = \"write\"\nkind = \"codex\"\n", "[roles.Engineer]: a role's name is [a-z][a-z0-9-]*"},
		{"[roles.claude]\nclass = \"write\"\nkind = \"codex\"\n", "[roles.claude]: a role is never named like a harness"},
		{"[roles.coordinator]\nclass = \"write\"\nkind = \"codex\"\n",
			"[roles.coordinator]: role coordinator is bound to class coordinate and keeps it, not write"},
		{"[roles.review]\nclass = \"read\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n",
			"[roles.review]: role review is bound to class review and keeps it, not read"},
		{"[roles.engineer]\nclass = \"write\"\n\n[[roles.engineer.routes]]\nkind = \"codex\"\nmodel = \"m\"\n\n" +
			"[[roles.engineer.routes]]\nkind = \"codex\"\nmodel = \"m\"\n", "[roles.engineer.routes] entry 2 is identical"},
		// A review-class role's chain is told apart by vendor and covers every write and coordinator vendor.
		{"[roles.audit]\nclass = \"review\"\nkind = \"agy\"\n",
			"role audit's route 1 (agy): it names no model, so its vendor cannot be told"},
		{"[roles.engineer]\nclass = \"write\"\nkind = \"claude\"\n\n[roles.audit]\nclass = \"review\"\nkind = \"claude\"\n" +
			"model = \"claude-opus-5-5\"\n", "vendor anthropic (role engineer's route 1, claude) is not covered: role " +
			"audit's chain has no subscription route of another vendor"},
		// Each review-class role is checked, not only review.
		{"[roles.engineer]\nclass = \"write\"\nkind = \"claude\"\n\n[roles.review]\nclass = \"review\"\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n" +
			"\n[roles.audit]\nclass = \"review\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n",
			"vendor anthropic (role engineer's route 1, claude) is not covered: role audit's chain"},
		{"[[billing.listed]]\nrole = \"ghost\"\nprovider = \"p\"\nmodel = \"m\"\n\n" + classesTable,
			"listed role ghost is unknown (known: engineer, audit, research, coordinator, review, advisor)"},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	// A read-class role produces nothing a review must cover; a listed custom review role loads.
	for _, text := range []string{
		"[roles.research]\nclass = \"read\"\nkind = \"claude\"\n\n[roles.audit]\nclass = \"review\"\nkind = \"claude\"\n" +
			"model = \"claude-opus-5-5\"\n",
		"[billing]\nmetered = \"listed\"\n\n[[billing.listed]]\nrole = \"audit\"\nprovider = \"openrouter\"\nmodel = " +
			"\"openai/gpt-6.2-sol\"\n\n" + classesTable,
	} {
		if _, err := LoadTable(r.table(text)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// A live record's class is read strictly (#649): its role_class when it is a class its role may take, else, when it
// names none, its protected role's; an invalid value, the spelling before the verbs included, a class without a role
// or one its protected role refuses is no class, and only a report names it (LegacyClass, the legacy value apart).
func TestALiveRecordsClassIsReadStrictly(t *testing.T) {
	for _, test := range []struct {
		record *jsonvalue.Object
		class  string
		report string
	}{
		{jsonvalue.NewObject("role", "review"), ClassReview, ""},
		{jsonvalue.NewObject("role", "coordinator"), ClassCoordinate, ""},
		{jsonvalue.NewObject("role", "advisor", "role_class", nil), ClassAdvise, ""},
		{jsonvalue.NewObject("role", "writer"), "", ""}, // no built-in role since #649
		{jsonvalue.NewObject("role", "engineer"), "", ""},
		{jsonvalue.NewObject("role", "engineer", "role_class", "write"), ClassWrite, ""},
		{jsonvalue.NewObject("role", "lead", "role_class", "coordinate"), ClassCoordinate, ""},
		{jsonvalue.NewObject("role", "audit", "role_class", "review"), ClassReview, ""},
		{jsonvalue.NewObject("role", "writer", "role_class", "bogus"), "", "role_class 'bogus' is no class of role 'writer'"},
		{jsonvalue.NewObject("role", "review", "role_class", "write"), "", "role_class 'write' is no class of role 'review'"},
		{jsonvalue.NewObject("role", "coordinator", "role_class", "coordinator"), "",
			"role_class 'coordinator' is the spelling before #649 of coordinate: it grants no class here"},
		{jsonvalue.NewObject("role", "lead", "role_class", "coordinator"), "", "the spelling before #649 of coordinate"},
		{jsonvalue.NewObject("role_class", "write"), "", "role_class 'write' is no class of role None"},
		{jsonvalue.NewObject("role", nil, "role_class", "review"), "", "role_class 'review' is no class of role None"},
		{jsonvalue.NewObject("role", "engineer", "role_class", 1), "", "role_class 1 is no class of role 'engineer'"},
		{jsonvalue.NewObject(), "", ""},
		{nil, "", ""},
	} {
		if got := RecordClass(test.record); got != test.class {
			t.Errorf("%v: %q, want %q", test.record, got, test.class)
		}
		if got := LegacyClass(test.record); test.report == "" && got != "" || !strings.Contains(got, test.report) {
			t.Errorf("%v: report %q, want %q", test.record, got, test.report)
		}
	}
}

// A forwarded role carries its class, typed (#649): never one guessed from the role's name, never the spelling before
// the verbs (the refusal says the caller's lane is the older one), never one its protected role refuses.
func TestAForwardedRoleCarriesItsClass(t *testing.T) {
	for _, test := range []struct {
		role, given any
		class       string
	}{
		{"engineer", "write", ClassWrite}, {"writer", "write", ClassWrite}, {"audit", "review", ClassReview},
		{"review", "review", ClassReview}, {"coordinator", "coordinate", ClassCoordinate},
		{"lead", "coordinate", ClassCoordinate}, {"advisor", "advise", ClassAdvise}, {"counsel", "advise", ClassAdvise},
	} {
		if class, err := forwardedClass(test.role, test.given); err != nil || class != test.class {
			t.Errorf("%v %v: %q %v", test.role, test.given, class, err)
		}
	}
	for _, test := range [][2]any{{"engineer", nil}, {"writer", nil}, {"coordinator", nil}, {"review", nil},
		{"admin", "boss"}, {"lead", "coordinator"}, {"coordinator", "coordinator"}, {"coordinator", "write"},
		{"review", "read"}, {"advisor", "read"}, {"Engineer", "write"}, {"test-author", "write"}, {1, "write"},
		{"engineer", 1}, {"claude", "write"}, {"codex", "review"}, {"agy", "read"}, {"pi", "write"}} {
		if _, err := forwardedClass(test[0], test[1]); err == nil ||
			!strings.Contains(errText(err), "the forwarded start names an unknown role") {
			t.Errorf("%v: %v", test, err)
		}
	}
	// ForwardedRoute: a class without a role is refused, never a roleless start that drops its class.
	for _, given := range []any{"write", "coordinator", "coordinate", 1} {
		args := &StartArgs{Name: "bare-y", Kind: "claude"}
		err := ForwardedRoute(args, &Envelope{Start: jsonvalue.NewObject("role", nil, "role_class", given)})
		if err == nil || !strings.Contains(errText(err), "without a role") || args.Class != "" {
			t.Errorf("%v: %v", given, err)
		}
	}
	_, err := forwardedClass("coordinator", "coordinator")
	if err == nil {
		t.Fatal("the class before the verbs was taken")
	}
	if text := errText(err); !strings.Contains(text, "class 'coordinator' is the spelling before #649 of coordinate, so "+
		"the caller's lane is older than this one; sync the mux component there; nothing was started here") ||
		!strings.Contains(text, "role coordinator is class coordinate, role review is class review, role advisor is class advise") {
		t.Error(text)
	}
}

// briefText is the brief `lane brief` wrote, from its output.
func briefText(t *testing.T, done laneRun) string {
	t.Helper()
	for _, line := range strings.Split(done.stdout, "\n") {
		if path, ok := strings.CutPrefix(line, "brief: "); ok {
			return fileText(path)
		}
	}
	t.Fatal(done)
	return ""
}

func TestCustomRolesStartByTheirClassOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(classesTable, true)
	done := l.start("eng-a", []string{"--role", "engineer", "--cwd", l.cwd}, table)
	if done.code != 0 || !strings.Contains(done.stdout, "role engineer: claude / claude-opus-5-5 / high") {
		t.Fatal(done)
	}
	if record := l.record("eng-a"); record["role"] != "engineer" || record["role_class"] != "write" ||
		record["orchestrate"] != nil || record["autocompact"] != AutocompactWindow {
		t.Fatal(record)
	}
	brief := l.brief("eng-a", "", []string{"--writes", "src/", "--branch", "feat/x"})
	if text := briefText(t, brief); !strings.Contains(text, "\n- Role: engineer (write)\n") {
		t.Fatal(text)
	}
	if done := l.start("res-a", []string{"--role", "research", "--cwd", l.cwd}, table); done.code != 0 ||
		l.record("res-a")["role_class"] != "read" || l.record("res-a")["kind"] != "codex" {
		t.Fatal(done)
	}
	// The protected coordinator role without a route: explicit flags, a coordinator lane.
	if done := l.start("sub-a", []string{"--role", "coordinator", "--kind", "codex", "--model", "gpt-6.2-sol", "--effort",
		"high", "--cwd", l.cwd}, table); done.code != 0 || l.record("sub-a")["role_class"] != "coordinate" ||
		l.record("sub-a")["orchestrate"] != true {
		t.Fatal(done)
	}
	// A coordinator on Claude Opus keeps its whole window: the autocompact cap is a non-coordinator lane's.
	if done := l.start("sub-b", []string{"--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
		"--effort", "high", "--cwd", l.cwd}, table); done.code != 0 || l.record("sub-b")["role_class"] != "coordinate" ||
		l.record("sub-b")["autocompact"] != nil {
		t.Fatal(done, l.record("sub-b"))
	}
	// The review-class role audit gets the whole review behavior.
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--role", "audit"}, "lane start --role audit needs the authors of the work it reviews: --for <lane>"},
		{[]string{"--role", "engineer", "--for", "eng-a"}, "--for and --author name the authors of the work a review " +
			"reviews: they go with --role audit only"},
		{[]string{"--role", "audit", "--author", "openai", "--kind", "codex", "--model", "gpt-6.2-sol"},
			"--kind codex --model gpt-6.2-sol is route 3 of role audit's chain in " + l.base +
				"/config/loomux/routing.toml: start it with --route 3 (`lane route audit` shows the chain)"},
		{[]string{"--role", "audit", "--author", "anthropic", "--route", "1"}, "--route 1: route 1 of role audit's chain " +
			"in " + l.base + "/config/loomux/routing.toml (claude / claude-opus-5-5 / high) is of the authors' vendor anthropic"},
		{[]string{"--role", "reviewer"}, "unknown role 'reviewer': " + l.base + "/config/loomux/routing.toml declares no " +
			"[roles.reviewer] (declared roles: engineer (write): implementation in its own worktree; audit (review): " +
			"security audits; research (read); with explicit --kind, --model and --effort: coordinator, advisor)"},
	} {
		done := l.start("aud-z", append(test.flags, "--cwd", l.cwd), table)
		if done.code != 1 || !strings.Contains(done.stderr, test.words) || exists(l.lanes()+"/aud-z/.meta/lane.json") {
			t.Errorf("%v: %s", test.flags, done)
		}
	}
	done = l.start("aud-a", []string{"--role", "audit", "--for", "eng-a", "--cwd", l.cwd}, table)
	if done.code != 0 || fallbackLine(done.stdout) != "FALLBACK: role audit: claude / claude-opus-5-5 / high -> route "+
		"2/3 agy / gemini-4-neon-high: skipped claude / claude-opus-5-5 / high (vendor anthropic is the authors' "+
		"(principle 8))" {
		t.Fatal(done)
	}
	if record := l.record("aud-a"); record["role_class"] != "review" || record["kind"] != "agy" ||
		strings.Join(stringList(record["authors"]), ",") != "anthropic" {
		t.Fatal(record)
	}
	// A reroute keeps the review-class role's authors and skips their vendor.
	rerouted := l.lane([]string{"reroute", "aud-a", "--reason", "test"}, table)
	if rerouted.code != 0 || !strings.Contains(rerouted.stdout, "-> route 3/3 codex / gpt-6.2-sol") ||
		l.record("aud-a")["role_class"] != "review" {
		t.Fatal(rerouted)
	}
	// quota mark takes a custom role's primary route.
	if marked := l.lane([]string{"quota", "mark", "engineer", "--hours", "1"}, table); marked.code != 0 ||
		!strings.Contains(marked.stdout, "claude/claude-opus-5-5") {
		t.Error(marked)
	}
}

func TestACustomReviewRoleNeedsItsAuthorsAndSkipsTheirVendorOnRex(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	seed(t, config, map[string]string{"loomux/routing.toml": classesTable})
	refused := f.lane([]string{"start", "aud-z", "--role", "audit", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle",
		"XDG_CONFIG_HOME="+config)
	if _, err := os.Stat(f.lanes + "/aud-z/.meta/lane.json"); refused.code != 1 || err == nil || len(f.calls()) != 0 ||
		!strings.Contains(refused.stderr, "lane start --role audit needs the authors of the work it reviews") {
		t.Fatal(refused)
	}
	done := f.lane([]string{"start", "aud-a", "--role", "audit", "--author", "anthropic,google", "--cwd", f.cwd},
		"FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
	if done.code != 0 || !strings.Contains(done.stdout, "FALLBACK: role audit: claude / claude-opus-5-5 / high -> route "+
		"3/3 codex / gpt-6.2-sol") {
		t.Fatalf("%s%s", done, f.startEvidence("aud-a"))
	}
	if record := f.record("aud-a"); record["kind"] != "codex" || record["role_class"] != "review" {
		t.Fatal(record)
	}
	if done := f.lane([]string{"start", "eng-a", "--role", "engineer", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle",
		"XDG_CONFIG_HOME="+config); done.code != 0 || f.record("eng-a")["role_class"] != "write" {
		t.Fatalf("%s%s", done, f.startEvidence("eng-a"))
	}
}

func TestRouteListsTheRolesWithTheirClassAndAbout(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(classesTable, true)
	path := l.base + "/config/loomux/routing.toml"
	shown := l.lane([]string{"route"}, table)
	if shown.code != 0 || !strings.HasPrefix(shown.stdout, "roles in "+path+":\n  engineer (write): implementation in "+
		"its own worktree\n  audit (review): security audits\n  research (read)\nrole engineer (") {
		t.Fatal(shown)
	}
	var views []map[string]any
	if err := json.Unmarshal([]byte(l.lane([]string{"route", "--json"}, table).stdout), &views); err != nil ||
		len(views) != 3 || views[0]["class"] != "write" || views[0]["about"] != "implementation in its own worktree" ||
		views[1]["role"] != "audit" || views[1]["class"] != "review" || views[2]["about"] != nil {
		t.Fatal(views, err)
	}
	// One role: its chain as before, no listing.
	if one := l.lane([]string{"route", "audit"}, table); one.code != 0 || !strings.HasPrefix(one.stdout, "role audit (") {
		t.Error(one)
	}
	if ghost := l.lane([]string{"route", "ghost"}, table); ghost.code != 1 || !strings.Contains(ghost.stderr,
		"unknown role 'ghost': "+path+" declares no [roles.ghost] (declared roles: engineer (write): implementation "+
			"in its own worktree; audit (review): security audits; research (read); with explicit --kind, --model and "+
			"--effort: coordinator, advisor)") {
		t.Error(ghost)
	}
}

// A brief names a lane's role and class as its record reads strictly (#649): a protected role recorded before classes
// takes its bound class; a role that is no longer built in, recorded without one, has an unknown class.
func TestABriefOfALaneRecordedBeforeClassesNamesItsBuiltInClass(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(lifecycleRoutes, true)
	if done := l.start("sub-a", []string{"--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
		"--effort", "high", "--cwd", l.cwd}, table); done.code != 0 {
		t.Fatal(done)
	}
	if done := l.start("wr-a", []string{"--role", "writer", "--cwd", l.cwd}, table); done.code != 0 {
		t.Fatal(done)
	}
	for lane, want := range map[string]string{"sub-a": "coordinator (coordinate)", "wr-a": "writer (unknown class)"} {
		record := l.record(lane)
		if record["role_class"] == nil {
			t.Fatal(record)
		}
		delete(record, "role_class")
		writeLaneJSON(t, l.lanes()+"/"+lane+"/.meta/lane.json", record)
		if text := briefText(t, l.brief(lane, "", []string{"--read-only"})); !strings.Contains(text, "\n- Role: "+want+"\n") {
			t.Fatal(lane, text)
		}
	}
}

func TestAForwardedCustomRoleIsRecordedThereWithItsClass(t *testing.T) {
	f := newForward(t)
	f.tables("[roles.engineer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-a\"\n", peerRoutes)
	started := f.lane([]string{"start", "fix-x", "--role", "engineer", "--cwd", f.worktree, "--machine", "box2"},
		f.peerConfig())
	if started.code != 0 {
		t.Fatal(started)
	}
	if there, pointer := f.peerRecord("fix-x"), f.pointer("fix-x"); there["role"] != "engineer" ||
		there["role_class"] != "write" || pointer["role_class"] != "write" {
		t.Fatal(there, pointer)
	}
}

// An explicit empty role is an unknown role, never a start or a listing without one (B3 review): argparse's choices
// refused it before roles were the table's.
func TestAnEmptyRoleIsRefusedAsUnknown(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(classesTable, true)
	path := l.base + "/config/loomux/routing.toml"
	for _, flags := range [][]string{{"--role", "", "--kind", "claude"}, {"--role", ""}, {"--role=", "--kind", "codex"}} {
		done := l.start("eng-z", append(flags, "--cwd", l.cwd), table)
		if done.code != 1 || !strings.Contains(done.stderr, "unknown role '': "+path+" declares no [roles.]") ||
			len(l.callsOf("tab create")) != 0 || exists(l.lanes()+"/eng-z/.meta/lane.json") {
			t.Errorf("%v: %s", flags, done)
		}
	}
	for _, args := range [][]string{{"route", ""}, {"route", "", "--json"}} {
		if shown := l.lane(args, table); shown.code != 1 || shown.stdout != "" ||
			!strings.Contains(shown.stderr, "unknown role '': "+path+" declares no [roles.]") {
			t.Errorf("%v: %s", args, shown)
		}
	}
	// Without a table the empty role is refused naming the built-in ones.
	done := l.start("eng-z", []string{"--role", "", "--kind", "claude", "--cwd", l.cwd}, l.routing("", false))
	if done.code != 1 || !strings.Contains(done.stderr, "unknown role '': without a routing table") ||
		exists(l.lanes()+"/eng-z/.meta/lane.json") {
		t.Error(done)
	}
}

// auditListed is a custom review-class role audit with a Pi route, two pay-per-use models listed for audit and one
// listed for review alone.
const auditListed = `[billing]
metered = "listed"

[[billing.listed]]
role = "audit"
provider = "openrouter-alt"
model = "openai/gpt-6.2-sol"

[[billing.listed]]
role = "audit"
provider = "openrouter-alt"
model = "anthropic/claude-opus-5-5"

[[billing.listed]]
role = "review"
provider = "openrouter-alt"
model = "openai/gpt-6.3-astra"

[roles.audit]
class = "review"

[[roles.audit.routes]]
kind = "agy"
model = "gemini-4-neon-high"

[[roles.audit.routes]]
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
effort = "high"
`

// A custom review-class role's listed models are taken as a review's are (#370 on audit, B3 review): `--kind pi
// --model <listed for audit>` starts that route, metered and reported, never of the authors' vendor; a bare --model
// of it is pointed to that form; a model listed for review only, or a harness off the chain, is refused.
func TestACustomReviewRoleTakesItsListedModelsAsAReviewDoes(t *testing.T) {
	l := newLifecycle(t)
	path := l.base + "/config/loomux/routing.toml"
	l.routing(auditListed, true)
	plan, err := Plan(&RoleArgs{Role: "audit", Author: []string{"anthropic"}, Kind: "pi", HasKind: true,
		Model: "openrouter-alt/openai/gpt-6.2-sol", HasModel: true}, path)
	if err != nil || !plan.Listed || plan.Role != "audit" || plan.Routes[0].Model != "openrouter-alt/openai/gpt-6.2-sol" ||
		plan.Routes[0].Effort != "high" {
		t.Fatal(plan, err)
	}
	done := l.billingStart("aud-a", auditListed, true, "--role", "audit", "--author", "anthropic", "--kind", "pi",
		"--model", "openrouter-alt/openai/gpt-6.2-sol")
	if done.code != 0 || !strings.Contains(done.stdout, "billing: metered route pi openrouter-alt/openai/gpt-6.2-sol") ||
		!strings.Contains(done.stdout, `allowed (metered = "listed"`) ||
		!strings.Contains(done.stdout, "a [[billing.listed]] review model") ||
		!strings.Contains(fileText(l.calls), "pi auth check --model openrouter-alt/openai/gpt-6.2-sol --json --no-refresh") {
		t.Fatal(done)
	}
	if record := l.record("aud-a"); record["role_class"] != "review" || record["kind"] != "pi" ||
		strings.Join(stringList(record["authors"]), ",") != "anthropic" {
		t.Fatal(record)
	}
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--kind", "pi", "--model", "openrouter-alt/anthropic/claude-opus-5-5"}, "explicit --kind pi --model " +
			"openrouter-alt/anthropic/claude-opus-5-5: that listed review model is of the authors' vendor anthropic"},
		{[]string{"--model", "openrouter-alt/openai/gpt-6.2-sol"}, "--model openrouter-alt/openai/gpt-6.2-sol: a " +
			"[[billing.listed]] review model starts only as --kind pi --model openrouter-alt/openai/gpt-6.2-sol (`lane " +
			"route audit` shows the chain)"},
		{[]string{"--kind", "pi", "--model", "openrouter-alt/openai/gpt-6.3-astra"}, "--kind pi --model " +
			"openrouter-alt/openai/gpt-6.3-astra is no route of role audit's chain in " + path + " and no " +
			"[[billing.listed]] review model"},
		{[]string{"--kind", "claude", "--model", "claude-haiku-5-5"}, "--kind claude --model claude-haiku-5-5 is no " +
			"route of role audit's chain"},
	} {
		l.refusedBefore(t, l.billingStart("aud-z", auditListed, true, append([]string{"--role", "audit", "--author",
			"anthropic"}, test.flags...)...), test.words, "aud-z")
	}
}

// A forwarded start of a custom review-class role is checked for its authors where it runs, as review's is (#415).
func TestAForwardedCustomReviewRoleIsCheckedForItsAuthorsThere(t *testing.T) {
	f := newForward(t)
	audit := func(authors ...any) map[string]any {
		start := map[string]any{"role": "audit", "role_class": "review", "routed": true, "explicit": []any{}}
		if len(authors) > 0 {
			start["authors"] = authors
		}
		return start
	}
	argv := []string{"start", "fix-x", "--kind", "claude", "--model", "claude-opus-5-5", "--cwd", f.worktree}
	f.nothingStarted(f.forwardedThere(argv, audit(), nil), "the forwarded review start of fix-x names no authors")
	f.nothingStarted(f.forwardedThere(argv, audit("anthropic"), nil),
		"the forwarded review start of fix-x: model claude-opus-5-5 is of the authors' vendor anthropic")
}
