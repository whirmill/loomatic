package lane

// tools/mux/tests/lane/test_lane_fallback.py, part 4 (ChainStartTests): flag refusals, quota markers at start,
// `lane route`, a resume with --role and `lane quota`'s rules.

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestFlagRefusalsCreateNothing(t *testing.T) {
	c := newChainStart(t)
	for _, test := range []struct {
		flags []string
		words string
	}{
		{[]string{"--route", "2", "--no-fallback"}, "not allowed with argument"},
		{[]string{"--route", "2", "--resume", "sess-1"}, "refused with --resume"},
		{[]string{"--no-fallback", "--resume", "sess-1"}, "refused with --resume"},
		{[]string{"--route", "2", "--model", "x"}, "drop --kind, --model and --effort"},
		{[]string{"--route", "3"}, "has 2 route(s)"},
		{[]string{"--route", "two"}, "invalid int value"},
		{[]string{"--fallback"}, "--fallback is retired (#221)"},
	} {
		result := c.roleStart("rev-z", test.flags)
		if result.code == 0 || !strings.Contains(result.stderr, test.words) || len(c.callsOf("tab create")) != 0 || c.hasRecord("rev-z") {
			t.Errorf("%v: %v", test.flags, result)
		}
	}
	if alone := c.lane([]string{"start", "rev-z", "--kind", "pi", "--model", "a/b", "--route", "2", "--cwd", c.cwd}); !strings.Contains(alone.stderr, "need --role") {
		t.Error(alone)
	}
}

func TestAQuotaMarkerSkipsUntilItExpiresOrIsCleared(t *testing.T) {
	c := newChainStart(t)
	marked := c.mark([]string{"mark", "review", "--hours", "1"})
	if marked.code != 0 || !strings.Contains(marked.stdout, "pi/google-ai-ultra/gemini-4-neon: marked out of quota until") ||
		!strings.Contains(marked.stdout, "lane start --role skips that route in its role's chain until then") {
		t.Fatal(marked)
	}
	if listed := c.mark(nil); !strings.Contains(listed.stdout, "pi/google-ai-ultra/gemini-4-neon  until") || !strings.Contains(listed.stdout, "set by mark") {
		t.Fatal(listed)
	}
	result := c.roleStart("rev-q", nil)
	if result.code != 0 || !strings.Contains(result.stdout, "-> route 2/2 agy / gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (quota "+
		"marker pi/google-ai-ultra/gemini-4-neon until") || strings.Contains(fileText(c.calls), "pi auth check") {
		t.Fatal(result)
	}
	forced := c.roleStart("rev-n", []string{"--no-fallback"})
	if forced.code != 0 || !strings.Contains(forced.stdout, "warning: quota marker pi/google-ai-ultra/gemini-4-neon until") || !strings.Contains(forced.stdout, "role review: pi /") {
		t.Fatal(forced)
	}
	found, _ := filepath.Glob(c.lanes() + "/.quota/*.json")
	data := map[string]any{}
	json.Unmarshal([]byte(fileText(found[0])), &data)
	data["until"] = float64(time.Now().UnixNano())/1e9 - 1
	writeJSONFile(t, found[0], data)
	if again := c.roleStart("rev-e", nil); strings.Contains(again.stdout, "FALLBACK") || !strings.Contains(c.mark(nil).stdout, "expired") {
		t.Fatal(again)
	}
	if cleared := c.mark([]string{"clear", "pi/google-ai-ultra/gemini-4-neon"}); cleared.code != 0 ||
		strings.Split(strings.TrimSpace(c.mark(nil).stdout), " (")[0] != "no quota markers" {
		t.Fatal(cleared)
	}
	if c.mark([]string{"mark", "review", "--hours", "1"}).code != 0 {
		t.Fatal("mark again")
	}
	byRole := c.mark([]string{"clear", "review"})
	if byRole.code != 0 || !strings.Contains(byRole.stdout, "pi/google-ai-ultra/gemini-4-neon: quota marker cleared") ||
		strings.TrimSpace(c.mark([]string{"list", "--json"}).stdout) != "[]" {
		t.Error(byRole)
	}
}

// treeOf is every path under root, sorted (Path.rglob).
func treeOf(root string) []string {
	var paths []string
	filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if path != root {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)
	return paths
}

func TestRouteShowsEachChainAndTheEntryAStartTakesNowReadOnly(t *testing.T) {
	c := newChainStart(t)
	listed := "[billing]\nmetered = \"listed\"\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\nmodel = \"openai/model-a\"\n\n"
	table := c.routing(listed+reviewChain2+"\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter-alt/openai/model-a\"\n\n[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n"+
		"\n[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"zai/glm-5\"\n", true)
	before := strings.Join(treeOf(c.base), "\n")
	shown := c.lane([]string{"route"}, table)
	for _, words := range []string{"role review (", "  1. pi / google-ai-ultra/gemini-4-neon / high  [subscription]  eligible <- next",
		"  3. pi / openrouter-alt/openai/model-a  [metered, allowed]  eligible", "a start --role review now takes entry 1", "role writer (",
		"  1. pi / zai/glm-5  [metered, refused: metered route pi zai/glm-5", "a start --role ops now stops: entry 1 is refused by billing"} {
		if shown.code != 0 || !strings.Contains(shown.stdout, words) {
			t.Fatal(words, shown)
		}
	}
	if after := strings.Join(treeOf(c.base), "\n"); after != before {
		t.Fatal("lane route wrote something:", after)
	}
	if c.mark([]string{"mark", "review", "--hours", "1"}, table).code != 0 || c.mark([]string{"mark", "agy/gemini-4-neon-high", "--until-cleared"}, table).code != 0 {
		t.Fatal("marks")
	}
	var views []map[string]any
	json.Unmarshal([]byte(c.lane([]string{"route", "review", "--json"}, table).stdout), &views)
	if len(views) != 1 {
		t.Fatal(views)
	}
	view := views[0]
	routes := view["routes"].([]any)
	row := func(n int) map[string]any { return routes[n].(map[string]any) }
	marker := row(1)["marker"].(map[string]any)
	billing := row(2)["billing"].(map[string]any)
	if view["role"] != "review" || view["next"] != 3.0 || view["stops"] != nil || row(0)["eligible"] != false || row(1)["eligible"] != false || row(2)["eligible"] != true ||
		marker["key"] != "agy/gemini-4-neon-high" || marker["until"] != nil || !strings.HasPrefix(row(1)["why"].(string), "skipped: quota marker until cleared") ||
		billing["verdict"] != "allowed" || billing["metered"] != true {
		t.Fatal(view)
	}
	if missing := c.lane([]string{"route", "coordinator"}, table); missing.code != 1 || !strings.Contains(missing.stderr, "starts on explicit --kind, --model and --effort, with no chain") {
		t.Fatal(missing)
	}
	for _, role := range [][]string{nil, {"review"}} {
		none := c.lane(append([]string{"route"}, role...), c.routing("", false))
		if none.code != 1 || !strings.Contains(none.stderr, "lane route: no routing table on this machine to show: ") ||
			!strings.Contains(none.stderr, "does not exist: copy tools/loomux/routing.example.toml") || strings.Contains(none.stderr, "--role needs") {
			t.Error(role, none)
		}
	}
}

func TestAResumeWithRoleNeverSwitchesUnderAMarkerOrAFailedLogin(t *testing.T) {
	c := newChainStart(t)
	if c.mark([]string{"mark", "review", "--hours", "1"}).code != 0 {
		t.Fatal("mark")
	}
	result := c.roleStart("rev-r", []string{"--resume", "sess-1"}, "FAKE_PI_LOGIN=not_ready")
	if result.code != 1 || !strings.Contains(result.stdout, "warning: quota marker pi/google-ai-ultra/gemini-4-neon until") ||
		!strings.Contains(result.stdout, "(--resume keeps its harness)") || !strings.Contains(result.stderr, "pi is not logged in") ||
		strings.Contains(result.stdout+result.stderr, "FALLBACK") || strings.Contains(fileText(c.calls), "agy models") || c.hasRecord("rev-r") {
		t.Error(result)
	}
}

func TestQuotaCommandRules(t *testing.T) {
	c := newChainStart(t)
	if c.mark([]string{"mark", "codex", "--hours", "2"}).code != 0 || c.mark([]string{"mark", "pi/zai/glm-5", "--hours", "0.5"}).code != 0 {
		t.Fatal("marks")
	}
	var rows []map[string]any
	json.Unmarshal([]byte(c.mark([]string{"list", "--json"}).stdout), &rows)
	if len(rows) != 2 || rows[0]["key"] != "codex" || rows[1]["key"] != "pi/zai/glm-5" {
		t.Fatal(rows)
	}
	for _, test := range []struct {
		args  []string
		words string
	}{
		{[]string{"mark", "codex", "--hours", "841"}, "--hours must be between 0.08333 (5 min) and 840"},
		{[]string{"mark", "codex", "--hours", "0.01"}, "--hours must be between"},
		{[]string{"mark"}, "needs a role or a route key"}, {[]string{"mark", "gemini/x"}, "neither a role"},
		{[]string{"mark", "pi"}, "a pi key names its model"}, {[]string{"clear", "claude"}, "no quota marker"}, {[]string{"list", "codex"}, "takes no key"},
	} {
		if refused := c.mark(test.args); refused.code != 1 || !strings.Contains(refused.stderr, test.words) {
			t.Errorf("%v: %v", test.args, refused)
		}
	}
	inside := "LOOMATIC_LANE=rev-x"
	if c.mark(nil, inside).code != 0 {
		t.Fatal("list inside a lane")
	}
	if done := c.mark([]string{"mark", "codex"}, inside); done.code != 0 || !strings.Contains(c.mark([]string{"clear"}).stdout, "cleared 2 quota marker(s)") {
		t.Fatal(done)
	}
	if c.mark([]string{"mark", "codex"}, inside).code != 0 || !strings.Contains(c.mark([]string{"clear"}, inside).stdout, "cleared 1 quota marker(s)") {
		t.Fatal("clear inside a lane")
	}
	if c.mark([]string{"mark", "codex", "--hours", "0.08333"}).code != 0 {
		t.Fatal("lower bound")
	}
	if clamped := c.mark([]string{"mark", "claude"}, "LANE_QUOTA_HOURS=1000"); clamped.code != 0 || !strings.Contains(clamped.stdout, "(in 840h 00m)") {
		t.Fatal(clamped)
	}
	c.mark([]string{"clear"})
	c.mark([]string{"mark", "codex"})
	if dry := c.lane([]string{"prune", "--dry-run", "--json"}); strings.Contains(dry.stdout, ".quota") {
		t.Error(dry)
	}
}
