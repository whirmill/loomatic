package lane

// tools/mux/tests/lane/test_lane_start.py: start's placement, routing and roles, login and model checks, budgets,
// fresh main, and its refusals and rollbacks.

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func (l *lifecycle) pane(label string) map[string]any {
	for _, pane := range l.panes() {
		if pane["label"] == label {
			return pane
		}
	}
	return nil
}

func lastOf(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[len(list)-1]
}

func TestStartPlacesNamesAndStartsWithFullAccess(t *testing.T) {
	l := newLifecycle(t)
	for _, test := range []struct{ kind, flags, model string }{
		{"claude", "--permission-mode bypassPermissions --no-chrome --autocompact 600k --model opus", "opus"},
		{"codex", "--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust -m gpt-6.2-sol -c " +
			"model_reasoning_effort=high", "gpt-6.2-sol"},
	} {
		args := l.cwdArgs(test.kind, "--model", test.model)
		if test.kind == "codex" {
			args = append(args, "--effort", "high")
		}
		done := l.start("lane-"+test.kind, args)
		create, start := lastOf(l.callsOf("tab create")), lastOf(l.callsOf("agent start"))
		if done.code != 0 || !strings.Contains(done.stdout, "login ok") || !strings.Contains(create, "--workspace w1 --label lane-") ||
			!strings.HasSuffix(create, "--no-focus") || !strings.HasSuffix(start, "-- "+test.flags) {
			t.Fatalf("%s: %s\n%s\n%s", test.kind, done, create, start)
		}
	}
	if labels := l.labels(); !reflect.DeepEqual(labels[1:], []string{"lane-claude", "lane-codex"}) {
		t.Fatalf("%v", labels)
	}
	typed := func(label string) []string { return stringsOf(l.pane(label)["typed"]) }
	claude := typed("lane-claude")
	export, guard, _ := strings.Cut(claude[0], ";")
	if len(claude) != 1 || guard != "" || export != " export LOOMATIC_LANE=lane-claude LOOMATIC_LANE_GENERATION="+
		l.record("lane-claude")["generation"].(string)+" ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_DISABLE_ARTIFACT=1" {
		t.Errorf("claude %q", claude)
	}
	codex := typed("lane-codex")
	if export, _, _ := strings.Cut(codex[0], ";"); len(codex) != 1 || export != " export LOOMATIC_LANE=lane-codex "+
		"LOOMATIC_LANE_GENERATION="+l.record("lane-codex")["generation"].(string) {
		t.Errorf("codex %q", codex)
	}
	if done := l.start("lane-x", l.cwdArgs("claude")); !strings.Contains(done.stdout, "model: Opus 5.5") {
		t.Error(done)
	}
}

func TestOpusNonCoordinatorStartsPinAutocompactAndRecordsIt(t *testing.T) {
	l := newLifecycle(t)
	env := l.routing(lifecycleRoutes, true)
	for _, test := range []struct {
		name, kind, model, role string
		expected                bool
	}{
		{"opus-default", "claude", "Opus 5.5", "", true}, {"opus-explicit-role", "claude", "claude-opus-5-5", "writer", true},
		{"coordinator", "claude", "opus", "coordinator", false}, {"sonnet", "claude", "claude-sonnet-5-5", "", false},
		{"haiku", "claude", "claude-haiku-5-5", "", false}, {"no-model", "claude", "", "", false},
		{"codex-opus", "codex", "opus", "", false}, {"pi-opus", "pi", "google-ai-ultra/claude-opus-5.5", "", false},
		{"agy-opus", "agy", "opus", "", false},
	} {
		args := []string{"start", test.name, "--kind", test.kind, "--cwd", l.cwd}
		if test.model != "" {
			args = append(args, "--model", test.model)
		}
		if test.role != "" {
			args = append(args, "--role", test.role)
		}
		if test.kind == "codex" || test.kind == "pi" || test.role == "coordinator" {
			args = append(args, "--effort", "high")
		}
		args = append(args, "--force")
		var extra []string
		if test.role == "writer" {
			extra = []string{env}
		}
		done := l.lane(args, extra...)
		start := lastOf(l.callsOf("agent start"))
		want := 0
		if test.expected {
			want = 1
		}
		record := l.record(test.name)
		var autocompact any
		if test.expected {
			autocompact = "600k"
		}
		if done.code != 0 || strings.Count(start, "--autocompact") != want || (test.expected && !strings.Contains(start,
			"--autocompact 600k")) || record["autocompact"] != autocompact {
			t.Errorf("%s: %s %q %v", test.name, done, start, record["autocompact"])
		}
	}
}

func TestStartWorkspaceLabelResolvesToItsID(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-label", l.cwdArgs("claude", "--workspace", "other"))
	if done.code != 0 || l.record("lane-label")["workspace_id"] != "w2" || !strings.Contains(lastOf(l.callsOf("tab create")),
		"--workspace w2 ") {
		t.Error(done)
	}
}

func TestStartWorkspaceUnknownLabelIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	l := newLifecycle(t)
	refused := l.start("lane-nowhere", l.cwdArgs("claude", "--workspace", "nowhere"))
	found, _ := filepath.Glob(l.lanes() + "/lane-nowhere*")
	if refused.code == 0 || !strings.Contains(refused.stderr, "--workspace nowhere: no Herdr workspace has that ID or label") ||
		len(l.callsOf("tab create")) != 0 || len(found) != 0 {
		t.Error(refused)
	}
}

func TestALaneTabShellStartsWithTheLaneMarker(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-m", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	create := lastOf(l.callsOf("tab create"))
	real, _ := filepath.EvalSymlinks(l.cwd)
	calls := strings.Split(fileText(l.calls), "\n")
	firstRun := -1
	for index, line := range calls {
		if strings.HasPrefix(line, "herdr pane run") && firstRun < 0 {
			firstRun = index
		}
	}
	pane := l.pane("lane-m")
	typed := stringsOf(pane["typed"])
	var marked []any
	for range typed {
		marked = append(marked, true)
	}
	if !strings.Contains(create, "--cwd "+real+" --env LOOMATIC_LANE=lane-m --no-focus") || indexOf(calls, create) >= firstRun ||
		!reflect.DeepEqual(pane["env"], map[string]any{"LOOMATIC_LANE": "lane-m"}) ||
		!strings.HasPrefix(typed[0], " export LOOMATIC_LANE=lane-m ") || !reflect.DeepEqual(anyList(pane["marked"]), marked) {
		t.Errorf("%q %v", create, pane)
	}
}

func TestARoleTakesItsRouteFromTheRoutingTable(t *testing.T) {
	l := newLifecycle(t)
	env := l.routing(lifecycleRoutes, true)
	done := l.start("lane-w", []string{"--role", "writer", "--cwd", l.cwd}, env)
	start := lastOf(l.callsOf("agent start"))
	record := l.record("lane-w")
	if done.code != 0 || !strings.Contains(done.stdout, "role writer: claude / claude-opus-5-5 / high (from "+
		strings.TrimPrefix(env, "XDG_CONFIG_HOME=")+"/loomux/routing.toml)") || !strings.Contains(start, "--kind claude") ||
		!strings.HasSuffix(start, "--model claude-opus-5-5 --effort high") || record["kind"] != "claude" ||
		record["model"] != "claude-opus-5-5" || record["effort"] != "high" || record["role"] != "writer" {
		t.Fatal(done)
	}
	if done := l.start("lane-r", []string{"--role", "review", "--author", "other", "--cwd", l.cwd}, env); done.code != 0 ||
		!strings.HasSuffix(lastOf(l.callsOf("agent start")), "--model gemini-4-neon-high") {
		t.Fatal(done)
	}
	if done := l.start("lane-v", []string{"--role", "ops", "--cwd", l.cwd}, env); done.code != 0 ||
		!strings.Contains(fileText(l.calls), "pi auth check --model openai-codex/gpt-6.2-sol --json --no-refresh") ||
		!strings.HasSuffix(lastOf(l.callsOf("agent start")), "-- --no-mcp "+
			"--exclude-tools ask_user_question,lane_wait,worktrunk --model openai-codex/gpt-6.2-sol --thinking high") {
		t.Error(done)
	}
}

func TestAPiLaneCarriesOnlyTheToolsItNeeds(t *testing.T) {
	// #642: per lane kind, what `lane start` tells Pi to leave out; no MCP in any.
	l := newLifecycle(t)
	const model = "openai-codex/gpt-6.2-sol"
	env := l.routing(`[roles.builder]
class = "write"
kind = "pi"
model = "openai-codex/gpt-6.2-sol"

[roles.research]
class = "read"
kind = "pi"
model = "openai-codex/gpt-6.2-sol"

[roles.audit]
class = "review"
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
`, true)
	explicit := []string{"--kind", "pi", "--model", model, "--effort", "high"}
	for _, test := range []struct {
		name     string
		flags    []string
		excluded string
	}{
		{"plain", explicit, "ask_user_question,lane_wait,worktrunk"},
		{"writer", []string{"--role", "builder"}, "ask_user_question,lane_wait,worktrunk"},
		{"reader", []string{"--role", "research"}, "ask_user_question,lane_wait,worktrunk"},
		{"reviewer", []string{"--role", "audit", "--author", "anthropic"}, "ask_user_question,edit,lane_wait,worktrunk"},
		{"advisor", append([]string{"--role", "advisor"}, explicit...), "edit,lane_wait,worktrunk"},
		{"coordinator", append([]string{"--role", "coordinator"}, explicit...), "ask_user_question,worktrunk"},
		{"owner-facing", append([]string{"--role", "coordinator", "--owner-facing"}, explicit...), "worktrunk"},
	} {
		done := l.start(test.name, append(append([]string{}, test.flags...), "--cwd", l.cwd, "--share-cwd", "--force"), env)
		_, argv, _ := strings.Cut(lastOf(l.callsOf("agent start "+test.name)), " -- ")
		if done.code != 0 || !strings.HasPrefix(argv, "--no-mcp --exclude-tools "+test.excluded+" --model ") {
			t.Errorf("%s: %q %s", test.name, argv, done)
		}
	}
	// Only Pi has these tools and flags.
	done := l.start("claude-a", l.cwdArgs("claude", "--share-cwd", "--force"))
	if start := lastOf(l.callsOf("agent start claude-a")); done.code != 0 || start == "" || strings.Contains(start, "--exclude-tools") ||
		strings.Contains(start, "--no-mcp") {
		t.Errorf("claude: %q %s", start, done)
	}
}

func TestExplicitFlagsWinOverTheRole(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-w", []string{"--role", "writer", "--kind", "claude", "--model", "opus", "--effort", "medium", "--cwd",
		l.cwd}, l.routing(lifecycleRoutes, true))
	if done.code != 0 || !strings.Contains(done.stdout, "role writer: claude / opus / medium") ||
		!strings.Contains(done.stdout, "explicit --model, --effort") ||
		!strings.HasSuffix(lastOf(l.callsOf("agent start")), "--model opus --effort medium") {
		t.Error(done)
	}
}

func TestRoleRefusalsCreateNothing(t *testing.T) {
	l := newLifecycle(t)
	writer := "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n"
	for _, test := range []struct {
		text    string
		present bool
		flags   []string
		words   string
	}{
		{lifecycleRoutes, true, []string{"--role", "reviewer"}, "unknown role 'reviewer': "},
		{"", false, []string{"--role", "review", "--author", "other"}, "--role needs a routing table"},
		{"", false, []string{"--role", "writer"}, "unknown role 'writer': without a routing table"},
		{writer, true, []string{"--role", "ops"}, "declares no [roles.ops] (declared roles: writer (write);"},
		{writer + "effort = \"xhigh\"\n", true, []string{"--role", "writer"}, "effort xhigh is refused"},
		{writer + "effort = \"max\"\n", true, []string{"--role", "writer"}, "effort max is refused"},
		{writer + "fallback = \"sonnet\"\n", true, []string{"--role", "writer"}, "[roles.writer.fallback] must be a table"},
		{"[[roles.writer]]\nkind = \"claude\"\n", true, []string{"--role", "writer"}, "[roles.writer] must be a table"},
		{writer + "alternative = \"sonnet\"\n", true, []string{"--role", "writer"}, "unknown key(s) alternative"},
		{"[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = [\"claude-opus-5-5\", \"sonnet\"]\n", true, []string{"--role", "writer"},
			"model must be a non-empty string (one value, never a list)"},
		{"[roles.writer]\nclass = \"write\"\nmodel = \"opus\"\n", true, []string{"--role", "writer"}, "kind is required"},
		{"[roles.writer]\nclass = \"write\"\nkind = \"gemini\"\n", true, []string{"--role", "writer"}, "unknown kind gemini"},
		{"[roles.review]\nclass = \"review\"\nkind = \"pi\"\n", true, []string{"--role", "review", "--author", "other"}, "a pi route needs a model"},
		{writer + "[roles.lead]\nkind = \"claude\"\n", true, []string{"--role", "writer"}, "[roles.lead]: role lead has no class"},
		{"fallback = true\n" + writer, true, []string{"--role", "writer"}, "unknown top-level key(s) fallback"},
		{"[roles.writer\n", true, []string{"--role", "writer"}, "unreadable routing table"},
		{lifecycleRoutes, true, []string{"--role", "writer", "--kind", "codex"}, "--kind codex differs from role writer's kind claude"},
		{lifecycleRoutes, true, nil, "--kind or --role is required"},
	} {
		done := l.start("lane-z", append(test.flags, "--cwd", l.cwd), l.routing(test.text, test.present))
		if done.code == 0 || !strings.Contains(done.stderr, test.words) || len(l.callsOf("tab create")) != 0 ||
			exists(l.lanes()+"/lane-z/.meta/lane.json") {
			t.Errorf("%v %q: %s", test.flags, test.words, done)
		}
	}
}

func TestARetiredRoleSectionIsRefusedNamingIt(t *testing.T) {
	l := newLifecycle(t)
	writer := "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n"
	for _, test := range [][2]string{{"test-author", "[roles.test-author]\nkind = \"codex\"\n"},
		{"test-author", "[[roles.test-author]]\nkind = \"codex\"\n"},
		{"harness-verify", "[roles.harness-verify]\nkind = \"pi\"\nmodel = \"p/m\"\n"}} {
		done := l.start("lane-z", []string{"--role", "writer", "--cwd", l.cwd}, l.routing(writer+test[1], true))
		if done.code == 0 || !strings.Contains(done.stderr, "[roles."+test[0]+"]: role "+test[0]+" is retired") ||
			len(l.callsOf("tab create")) != 0 || exists(l.lanes()+"/lane-z/.meta/lane.json") {
			t.Errorf("%s: %s", test[1], done)
		}
	}
}

func TestTheMissingTableRefusalNamesTheExampleWhereTheCheckoutHoldsIt(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-z", []string{"--role", "review", "--author", "other", "--cwd", l.cwd}, l.routing("", false))
	if _, err := os.Stat(gokit.RepoPath(t, "tools/loomux/routing.example.toml")); done.code == 0 || err != nil ||
		!strings.Contains(done.stderr, "copy tools/loomux/routing.example.toml from the Loomatic repository") ||
		RoutingExample != "tools/loomux/routing.example.toml" {
		t.Error(done)
	}
}

func TestTheExampleRoutingTableIsValidAndNeutral(t *testing.T) {
	example := gokit.RepoPath(t, "tools/loomux/routing.example.toml")
	chains, err := LoadTable(example)
	if err != nil {
		t.Fatal(err)
	}
	roles := append([]string{}, chains.Order...)
	sort.Strings(roles)
	want := append([]string{"patch", "dev", "deep", "writer", "ops"}, Roles...) // writer and ops: no built-ins since #649
	sort.Strings(want)
	if !reflect.DeepEqual(roles, want) {
		t.Errorf("roles %v", roles)
	}
	models := map[string][]string{}
	for role, chain := range chains.Of {
		if len(chain) != 1 {
			t.Errorf("%s: a chain of %d", role, len(chain))
		}
		for _, route := range chain {
			if route.Effort == "xhigh" || route.Effort == "max" {
				t.Errorf("%s: effort %s", role, route.Effort)
			}
			models[role] = append(models[role], route.Model)
		}
	}
	if !reflect.DeepEqual(models, map[string][]string{"patch": {""}, "dev": {""}, "deep": {""},
		"writer": {""}, "review": {"claude-<model>"}, "ops": {""},
		"coordinator": {""}, "advisor": {""}}) {
		t.Errorf("models %v", models)
	}
	// Each write tier's label is on one write role, and the former name is dev's route (#643).
	for label, role := range map[string]string{"LIGHT — ": "patch", "DEFAULT — ": "dev", "ESCALATION ONLY — ": "deep",
		"ALIAS of dev: prefer dev": "writer"} {
		var labeled []string
		for _, name := range chains.OfClass(ClassWrite) {
			if strings.HasPrefix(chains.About[name], label) {
				labeled = append(labeled, name)
			}
		}
		if !reflect.DeepEqual(labeled, []string{role}) {
			t.Errorf("%q is on %v, not on %s alone", label, labeled, role)
		}
	}
	if writer, dev := chains.Get("writer"), chains.Get("dev"); len(writer) != len(dev) || !writer[0].Same(dev[0]) {
		t.Errorf("writer %v is no alias of dev %v", writer, dev)
	}
	raw := fileText(example)
	var settings []string
	for _, line := range strings.Split(raw, "\n") {
		settings = append(settings, strings.SplitN(line, "#", 2)[0])
	}
	flat := strings.ToLower(strings.Join(settings, "\n"))
	for _, personal := range []string{"opus", "gpt-", "gemini", "deepseek", "openrouter", "google-ai-ultra", "openai-codex", "ultra"} {
		if strings.Contains(flat, personal) {
			t.Errorf("names %s", personal)
		}
	}
	single := "[roles.review]   # read-only reviews: a subscription route of another vendor than the writer's and " +
		"coordinator's\nclass = \"review\"\nkind = \"claude\"\nmodel = \"claude-<model>\"   # set your model: a review route names a model of " +
		"a known family\neffort = \"high\"\n"
	chainBlock := "# [[roles.review.routes]]\n# kind = \"claude\"\n# model = \"claude-<model>\"\n#\n" +
		"# [[roles.review.routes]]\n# kind = \"agy\"\n# model = \"gemini-<model>\"\n"
	if !strings.Contains(raw, single) || !strings.Contains(raw, chainBlock) {
		t.Fatal("the review routes moved")
	}
	var uncommented []string
	for _, line := range strings.Split(strings.TrimSuffix(chainBlock, "\n"), "\n") {
		uncommented = append(uncommented, line[min(2, len(line)):])
	}
	table := t.TempDir() + "/routing.toml"
	os.WriteFile(table, []byte(strings.Replace(strings.Replace(raw, single, "[roles.review]\nclass = \"review\"\n", 1), chainBlock,
		strings.Join(uncommented, "\n")+"\n", 1)), 0o644)
	loaded, err := LoadTable(table)
	if err != nil {
		t.Fatal(err)
	}
	if review := loaded.Get("review"); len(review) != 2 || review[0].Kind != "claude" || review[0].Model != "claude-<model>" ||
		review[0].Effort != "" || review[1].Kind != "agy" || review[1].Model != "gemini-<model>" || review[1].Effort != "" ||
		ModelVendor(review[0].Model) == ModelVendor(review[1].Model) {
		t.Errorf("review %v", review)
	}
	t.Setenv("HOME", "/h")
	t.Setenv("XDG_CONFIG_HOME", "")
	os.Unsetenv("XDG_CONFIG_HOME")
	if TablePath() != "/h/.config/loomux/routing.toml" {
		t.Error(TablePath())
	}
	t.Setenv("XDG_CONFIG_HOME", "/x")
	if TablePath() != "/x/loomux/routing.toml" {
		t.Error(TablePath())
	}
}
