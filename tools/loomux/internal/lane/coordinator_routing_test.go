package lane

// tools/mux/tests/lane/test_lane_coordinator_routing.py: a coordinator lane with explicit harness flags when
// routing.toml lacks [roles.coordinator] (#128, #130), on Herdr and Rex.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const reviewOnlyRoutes = "[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n"

// coordinatorRoutes is test_lane_sub_coordinator_tree.py's COORDINATOR_ROUTES.
const coordinatorRoutes = "[roles.coordinator]\nclass = \"coordinate\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n\n" +
	"[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n\n" +
	"[roles.ops]\nclass = \"read\"\nkind = \"codex\"\neffort = \"medium\"\n"

// missingCoordinatorRoute is whether the refusal names both ways: add [roles.coordinator], or pass the flags.
func missingCoordinatorRoute(text string) bool {
	return strings.Contains(text, "[roles.coordinator]") && regexp.MustCompile(`(?i)\badd\b`).MatchString(text) &&
		strings.Contains(text, "--kind") && strings.Contains(text, "--model") && strings.Contains(text, "--effort") &&
		regexp.MustCompile(`--role[ =]coordinator`).MatchString(text)
}

// grant is the coordinator fields of a record: role, orchestrate, depth, kind, model, effort.
func grant(record map[string]any) []any {
	return []any{record["role"], record["orchestrate"], record["depth"], record["kind"], record["model"], record["effort"]}
}

func sameAny(got []any, want ...any) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if number, ok := got[index].(float64); ok {
			if wanted, isInt := want[index].(int); isInt && number == float64(wanted) {
				continue
			}
		}
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

func TestCoordinatorWithoutRouteStartsWithExplicitFlagsWhileOtherRolesStayRefused(t *testing.T) {
	l := newLifecycle(t)
	env := l.routing(reviewOnlyRoutes, true)
	for _, test := range [][5]string{{"writer", "writer-no-route", "claude", "claude-opus-5-5", "high"},
		{"ops", "ops-no-route", "codex", "gpt-6.2-sol", "medium"}} {
		refused := l.start(test[1], []string{"--role", test[0], "--kind", test[2], "--model", test[3], "--effort", test[4], "--cwd",
			l.cwd}, env)
		if refused.code == 0 || !strings.Contains(refused.stderr, "declares no [roles."+test[0]+"] (declared roles: review (review);") || len(l.callsOf("tab create")) != 0 ||
			exists(l.lanes()+"/"+test[1]+"/.meta/lane.json") {
			t.Fatal(test[0], refused)
		}
	}
	for _, test := range [][5]string{{"sub-claude", "claude", "claude-opus-5-5", "high", "--model claude-opus-5-5 --effort high"},
		{"sub-codex", "codex", "gpt-6.2-sol", "medium", "-m gpt-6.2-sol -c model_reasoning_effort=medium"}} {
		started := l.start(test[0], []string{"--role", "coordinator", "--kind", test[1], "--model", test[2], "--effort", test[3],
			"--cwd", l.cwd}, env)
		record := l.record(test[0])
		start := lastOf(l.callsOf("agent start"))
		rows := usageRowsOf(l.lanes(), test[0])
		var startKind any
		for _, row := range rows {
			if row.Value("ev") == "start" {
				startKind = row.Value("kind")
			}
		}
		if _, hasParent := record["parent"]; started.code != 0 || !sameAny(grant(record), "coordinator", true, 1, test[1], test[2],
			test[3]) || (hasParent && record["parent"] != nil) || !strings.Contains(start, "--kind "+test[1]) ||
			!strings.HasSuffix(start, test[4]) || startKind != test[1] {
			t.Fatalf("%s: %s %v", test[0], started, record)
		}
	}
}

func TestCoordinatorWithRouteUnchangedAndMismatchedKindOnlyAllowedWithoutRoute(t *testing.T) {
	l := newLifecycle(t)
	withRoute := l.routing(coordinatorRoutes, true)
	routed := l.start("sub-routed", []string{"--role", "coordinator", "--cwd", l.cwd}, withRoute)
	if routed.code != 0 || !strings.Contains(routed.stdout, "role coordinator: claude / claude-opus-5-5 / high (from "+
		strings.TrimPrefix(withRoute, "XDG_CONFIG_HOME=")+"/loomux/routing.toml)") || !sameAny(grant(l.record("sub-routed")),
		"coordinator", true, 1, "claude", "claude-opus-5-5", "high") ||
		!strings.HasSuffix(lastOf(l.callsOf("agent start")), "--model claude-opus-5-5 --effort high") {
		t.Fatal(routed)
	}
	pinned := l.start("sub-pinned", []string{"--role", "coordinator", "--kind", "claude", "--model", "opus", "--effort", "medium",
		"--cwd", l.cwd}, withRoute)
	if pinned.code != 0 || !sameAny(grant(l.record("sub-pinned")), "coordinator", true, 1, "claude", "opus", "medium") ||
		!strings.HasSuffix(lastOf(l.callsOf("agent start")), "--model opus --effort medium") {
		t.Fatal(pinned)
	}
	tabs := len(l.callsOf("tab create"))
	args := []string{"--role", "coordinator", "--kind", "codex", "--model", "gpt-6.2-sol", "--effort", "high", "--cwd", l.cwd}
	mismatch := l.start("sub-codex", args, withRoute)
	if mismatch.code == 0 || !strings.Contains(mismatch.stderr, "--kind codex differs from role coordinator's kind claude") ||
		len(l.callsOf("tab create")) != tabs || exists(l.lanes()+"/sub-codex/.meta/lane.json") {
		t.Fatal(mismatch)
	}
	explicit := l.start("sub-codex", args, l.routing(lifecycleRoutes, true))
	if explicit.code != 0 || !sameAny(grant(l.record("sub-codex")), "coordinator", true, 1, "codex", "gpt-6.2-sol", "high") ||
		!strings.HasSuffix(lastOf(l.callsOf("agent start")), "-m gpt-6.2-sol -c model_reasoning_effort=high") {
		t.Error(explicit)
	}
}

func TestCoordinatorWithoutRouteAndNoExplicitFlagsRefusesNamingBothWays(t *testing.T) {
	l := newLifecycle(t)
	refused := l.start("sub-none", []string{"--role", "coordinator", "--cwd", l.cwd}, l.routing(lifecycleRoutes, true))
	if refused.code == 0 || len(l.callsOf("tab create")) != 0 || exists(l.lanes()+"/sub-none/.meta/lane.json") ||
		!missingCoordinatorRoute(refused.stderr) {
		t.Error(refused)
	}
}

var blankFlagCases = []struct {
	label, kind, model, effort string
	flags                      []string
}{
	{"empty-model", "claude", "", "high", []string{"--model"}}, {"ws-model", "claude", "   \t ", "high", []string{"--model"}},
	{"empty-effort", "claude", "claude-opus-5-5", "", []string{"--effort"}},
	{"ws-effort", "claude", "claude-opus-5-5", "  \n ", []string{"--effort"}},
	{"both-blank", "codex", "  ", "", []string{"--model", "--effort"}},
}

func TestCoordinatorEmptyOrWhitespaceExplicitFlagsRefusedWithoutMutation(t *testing.T) {
	l := newLifecycle(t)
	missing := l.base + "/empty-config-home"
	os.MkdirAll(missing, 0o755)
	for _, env := range []string{l.routing(reviewOnlyRoutes, true), "XDG_CONFIG_HOME=" + missing} {
		for _, test := range blankFlagCases {
			name := "sub-" + test.label
			refused := l.start(name, []string{"--role", "coordinator", "--kind", test.kind, "--model", test.model, "--effort",
				test.effort, "--cwd", l.cwd}, env)
			for _, flag := range test.flags {
				if !strings.Contains(refused.stderr, flag) {
					t.Errorf("%s %s: %s", env, test.label, refused)
				}
			}
			if refused.code == 0 || len(l.callsOf("tab create")) != 0 || exists(l.lanes()+"/"+name+"/.meta/lane.json") {
				t.Errorf("%s %s: %s", env, test.label, refused)
			}
		}
	}
}

func TestExplicitPlanRefusesEmptyOrWhitespaceKindModelOrEffort(t *testing.T) {
	base := t.TempDir()
	withTable := base + "/with-table/routing.toml"
	os.MkdirAll(base+"/with-table", 0o755)
	os.WriteFile(withTable, []byte(reviewOnlyRoutes), 0o644)
	missingTable := base + "/no-table/routing.toml"
	cases := []struct {
		label, kind, model, effort string
		flags                      []string
	}{
		{"empty-kind", "", "claude-opus-5-5", "high", []string{"--kind"}}, {"ws-kind", "   ", "claude-opus-5-5", "high", []string{"--kind"}},
		{"empty-model", "claude", "", "high", []string{"--model"}}, {"ws-model", "claude", "\t  ", "high", []string{"--model"}},
		{"empty-effort", "claude", "claude-opus-5-5", "", []string{"--effort"}},
		{"ws-effort", "claude", "claude-opus-5-5", " \n ", []string{"--effort"}},
		{"all-blank", " ", "", "\t", []string{"--kind", "--model", "--effort"}},
	}
	for _, path := range []string{withTable, missingTable} {
		for _, test := range cases {
			args := func() *RoleArgs {
				return &RoleArgs{Role: "coordinator", Kind: test.kind, Model: test.model, Effort: test.effort, HasKind: true,
					HasModel: true, HasEffort: true}
			}
			for entry, call := range map[string]func() error{
				"explicitPlan": func() error { _, err := explicitPlan(args(), "coordinator", path); return err },
				"Plan":         func() error { _, err := Plan(args(), path); return err },
			} {
				err := call()
				if !isLane(err) || !missingCoordinatorRoute(err.Error()) {
					t.Errorf("%s %s %s: %v", path, test.label, entry, err)
					continue
				}
				for _, flag := range test.flags {
					if !strings.Contains(err.Error(), flag) {
						t.Errorf("%s %s %s: %v", path, test.label, entry, err)
					}
				}
			}
		}
	}
}

func TestRexCoordinatorWithoutRouteExplicitFlagsAndRefusals(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	os.MkdirAll(config+"/loomux", 0o755)
	os.WriteFile(config+"/loomux/routing.toml", []byte(reviewOnlyRoutes), 0o644)
	refused := f.lane([]string{"start", "writer-rex", "--role", "writer", "--kind", "claude", "--model", "claude-opus-5-5",
		"--effort", "high", "--cwd", f.cwd}, "XDG_CONFIG_HOME="+config)
	if refused.code == 0 || !strings.Contains(refused.stderr, "declares no [roles.writer] (declared roles: review (review);") || exists(f.lanes+"/writer-rex/.meta/lane.json") {
		t.Fatal(refused)
	}
	started := f.lane([]string{"start", "sub-rex", "--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
		"--effort", "high", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config)
	if started.code != 0 {
		t.Fatal(started, f.startEvidence("sub-rex"))
	}
	record := f.record("sub-rex")
	argv := stringsOf(f.agentEnv(record["pane_id"].(string))["argv"])
	if _, hasParent := record["parent"]; !sameAny([]any{record["role"], record["orchestrate"], record["depth"], record["coordinator"],
		record["backend"], record["kind"], record["model"], record["effort"]}, "coordinator", true, 1, rexCaller, "rex", "claude",
		"claude-opus-5-5", "high") || (hasParent && record["parent"] != nil) || strings.Join(argv[len(argv)-4:], " ") !=
		"--model claude-opus-5-5 --effort high" {
		t.Fatalf("%v %v", record, argv)
	}
	none := f.lane([]string{"start", "sub-none", "--role", "coordinator", "--cwd", f.cwd}, "XDG_CONFIG_HOME="+config)
	if none.code == 0 || exists(f.lanes+"/sub-none/.meta/lane.json") || !missingCoordinatorRoute(none.stderr) {
		t.Error(none)
	}
}

func TestRexCoordinatorEmptyOrWhitespaceExplicitFlagsRefusedWithoutMutation(t *testing.T) {
	f := newRexFixture(t)
	missing := f.tmp + "/empty-config"
	os.MkdirAll(missing, 0o755)
	rexCases := append([]struct {
		label, kind, model, effort string
		flags                      []string
	}{}, blankFlagCases[:4]...)
	rexCases[1].model, rexCases[3].effort = "  \t ", "   "
	for _, test := range rexCases {
		name := "sub-rex-" + test.label
		refused := f.lane([]string{"start", name, "--role", "coordinator", "--kind", test.kind, "--model", test.model, "--effort",
			test.effort, "--cwd", f.cwd}, "XDG_CONFIG_HOME="+missing)
		if refused.code == 0 || !strings.Contains(refused.stderr, test.flags[0]) || exists(f.lanes+"/"+name+"/.meta/lane.json") {
			t.Errorf("%s: %s", test.label, refused)
		}
	}
}
