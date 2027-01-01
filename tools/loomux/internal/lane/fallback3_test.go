package lane

// tools/mux/tests/lane/test_lane_fallback.py, part 3 (ChainStartTests): the walk at start on Herdr's fake: what it
// skips, what stops it, its flags and where it shows.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

type chainStart struct {
	*lifecycle
	table string
}

func newChainStart(t *testing.T) *chainStart {
	l := newLifecycle(t)
	writeScript(t, l.bin+"/pi", fakePi)
	return &chainStart{l, l.routing(reviewChain2, true)}
}

func (c *chainStart) roleStart(name string, flags []string, env ...string) laneRun {
	return c.lane(append([]string{"start", name, "--role", "review", "--author", "other", "--cwd", c.cwd}, flags...), append([]string{c.table}, env...)...)
}

func (c *chainStart) mark(args []string, env ...string) laneRun {
	return c.lane(append([]string{"quota"}, args...), append([]string{c.table}, env...)...)
}

func (c *chainStart) hasRecord(name string) bool {
	return exists(c.lanes() + "/" + name + "/.meta/lane.json")
}

func TestAUsablePrimaryStartsWithOneRouteLineAndNoFallback(t *testing.T) {
	c := newChainStart(t)
	result := c.roleStart("rev-a", nil)
	starts := c.callsOf("agent start")
	if result.code != 0 || strings.Count(result.stdout, "role review") != 1 || !strings.Contains(result.stdout, "role review: pi / google-ai-ultra/gemini-4-neon / high") ||
		strings.Contains(result.stdout, "FALLBACK") || !strings.Contains(lastOf(starts), "--kind pi") || c.record("rev-a")["route"] != nil ||
		strings.Contains(result.stderr, "deprecated") {
		t.Error(result)
	}
}

func TestAFailedPrimaryLoginWalksOnSaysSoAndRecordsItEverywhere(t *testing.T) {
	c := newChainStart(t)
	result := c.roleStart("rev-a", nil, "FAKE_PI_LOGIN=not_ready")
	if result.code != 0 || !strings.Contains(result.stdout, "FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "+
		`gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (login check failed: pi is not logged in: {"status": "not_ready"}`) ||
		strings.Count(result.stdout, "FALLBACK") != 1 || strings.Count(result.stdout, "role review route 2/2: agy / gemini-4-neon-high") != 1 ||
		regexp.MustCompile(`(?m)^role review: pi`).MatchString(result.stdout) || !strings.Contains(result.stdout, "login ok (agy)") {
		t.Fatal(result)
	}
	start := lastOf(c.callsOf("agent start"))
	if !strings.Contains(start, "--kind agy") || !strings.HasSuffix(start, "--model gemini-4-neon-high") {
		t.Fatal(start)
	}
	record := c.record("rev-a")
	route, _ := record["route"].(map[string]any)
	if record["kind"] != "agy" || record["model"] != "gemini-4-neon-high" || record["role"] != "review" || record["effort"] != nil || record["fallback"] != nil ||
		route == nil || route["index"] != 2.0 || route["of"] != 2.0 {
		t.Fatal(record)
	}
	skipped, _ := route["skipped"].([]any)
	if len(skipped) != 1 {
		t.Fatal(route)
	}
	skip := skipped[0].(map[string]any)
	if shown := skip["route"].(map[string]any); shown["kind"] != "pi" || shown["model"] != "google-ai-ultra/gemini-4-neon" || shown["effort"] != "high" || len(shown) != 3 ||
		!strings.Contains(skip["reason"].(string), "login check failed") {
		t.Fatal(skip)
	}
	var starts []*jsonvalue.Object
	for _, row := range usageRowsOf(c.lanes(), "rev-a") {
		if row.Value("ev") == "start" {
			starts = append(starts, row)
		}
	}
	if len(starts) != 1 || starts[0].Value("kind") != "agy" {
		t.Fatal(starts)
	}
	shown := "FALLBACK of role review: route 2/2, skipped pi / google-ai-ultra/gemini-4-neon / high (login check failed"
	if status := c.lane([]string{"status", "--all"}); !strings.Contains(status.stdout, "  route: "+shown) {
		t.Fatal(status)
	}
	rows := rowsByLane(t, c.lane([]string{"status", "--all", "--json"}).stdout)
	if rows["rev-a"]["route"].(map[string]any)["index"] != 2.0 {
		t.Fatal(rows)
	}
	file := c.resultFile("RESULT: done\n")
	if shownResult := c.lane([]string{"result", "rev-a", "--file", file}); !strings.Contains(shownResult.stdout, "route: "+shown) {
		t.Fatal(shownResult)
	}
	if log := fileText(c.lanes() + "/rev-a/.meta/log"); !strings.Contains(log, "on route 2/2 of role review, skipped pi/google-ai-ultra/gemini-4-neon/high") {
		t.Error(log)
	}
}

func TestARecordFromBeforeTheChainsStillShowsItsFallback(t *testing.T) {
	c := newChainStart(t)
	if done := c.roleStart("rev-o", nil, "FAKE_PI_LOGIN=not_ready"); done.code != 0 {
		t.Fatal(done)
	}
	record := c.record("rev-o")
	delete(record, "route")
	record["fallback"] = map[string]any{"primary": map[string]any{"kind": "pi", "model": "google-ai-ultra/gemini-4-neon"}, "reason": "old"}
	writeJSONFile(t, c.lanes()+"/rev-o/.meta/lane.json", record)
	if status := c.lane([]string{"status", "--all"}); !strings.Contains(status.stdout, "  route: FALLBACK of role review: route 2/2, skipped pi / google-ai-ultra/gemini-4-neon (old)") {
		t.Error(status)
	}
}

func TestTheLegacyShapeWalksAsAChainOfTwoWithAWarning(t *testing.T) {
	c := newChainStart(t)
	result := c.roleStart("rev-l", nil, "FAKE_PI_LOGIN=not_ready", c.routing(legacyReview, true))
	if result.code != 0 || !strings.Contains(result.stdout, "FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / gemini-4-neon-high: skipped") ||
		!strings.Contains(result.stderr, "[roles.review.fallback] is deprecated") || c.record("rev-l")["route"].(map[string]any)["index"] != 2.0 {
		t.Error(result)
	}
}

func TestNoWalkForABadModelAMissingCliOrWithoutPermission(t *testing.T) {
	c := newChainStart(t)
	for _, test := range []struct {
		flags []string
		env   string
		words string
	}{
		{nil, "FAKE_PI_LOGIN=invalid", "pi: login check failed (exit 2, no logged-out answer)"},
		{nil, "FAKE_PI_LOGIN=gone", "node: not found"},
		{nil, "FAKE_PI_LOGIN=crash", "pi: login check failed (exit 1, no logged-out answer): Error: Cannot find module"},
		{[]string{"--no-fallback"}, "FAKE_PI_LOGIN=not_ready", "pi is not logged in"},
		{[]string{"--effort", "medium"}, "FAKE_PI_LOGIN=not_ready", "pi is not logged in"},
	} {
		result := c.roleStart("rev-z", test.flags, test.env)
		if result.code != 1 || !strings.Contains(result.stderr, test.words) || strings.Contains(result.stdout+result.stderr, "FALLBACK") ||
			strings.Contains(fileText(c.calls), "agy models") || len(c.callsOf("tab create")) != 0 || c.hasRecord("rev-z") {
			t.Errorf("%v %s: %v", test.flags, test.env, result)
		}
	}
}

func TestAnErrorAfterASkipStopsTheWalkNamingBoth(t *testing.T) {
	c := newChainStart(t)
	table := c.routing("[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n[[roles.review.routes]]\nkind = \"pi\"\n"+
		"model = \"google-ai-ultra/gemini-4-neon\"\n"+codexEntry, true)
	result := c.roleStart("rev-z", nil, "FAKE_LOGIN=false", "FAKE_PI_LOGIN=invalid", table)
	if result.code != 1 || !strings.Contains(result.stderr, "role review: skipped agy / gemini-4-neon-high (login check failed: agy is not logged in") ||
		!strings.Contains(result.stderr, "and route 2/3 pi / google-ai-ultra/gemini-4-neon fails: pi: login check failed (exit 2, no logged-out answer)") ||
		strings.Contains(result.stdout, "FALLBACK") || strings.Contains(result.stdout, "role review") || len(c.callsOf("tab create")) != 0 || c.hasRecord("rev-z") {
		t.Error(result)
	}
}

func TestEveryEntrySkippedStopsNamingEachReason(t *testing.T) {
	c := newChainStart(t)
	result := c.roleStart("rev-z", nil, "FAKE_PI_LOGIN=not_ready", "FAKE_LOGIN=false")
	if result.code != 1 || !strings.Contains(result.stderr, "role review: every route of its chain is skipped: pi / google-ai-ultra/gemini-4-neon / high "+
		"(login check failed: pi is not logged in") || !strings.Contains(result.stderr, "; agy / gemini-4-neon-high (login check failed: agy is not logged in") ||
		!strings.Contains(result.stderr, "nothing was started") || strings.Contains(result.stdout, "FALLBACK") || strings.Contains(result.stdout, "role review") ||
		len(c.callsOf("tab create")) != 0 || c.hasRecord("rev-z") {
		t.Error(result)
	}
}

func TestAThreeRouteChainSkipsEveryMarkedEntryOnOneFallbackLine(t *testing.T) {
	c := newChainStart(t)
	table := c.routing(reviewChain2+codexEntry, true)
	if c.mark([]string{"mark", "review", "--hours", "1"}, table).code != 0 || c.mark([]string{"mark", "agy/gemini-4-neon-high", "--hours", "2"}, table).code != 0 {
		t.Fatal("marks")
	}
	result := c.roleStart("rev-c", nil, table)
	var lines []string
	for _, line := range strings.Split(result.stdout, "\n") {
		if strings.Contains(line, "FALLBACK") {
			lines = append(lines, line)
		}
	}
	pattern := regexp.MustCompile(`^FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 3/3 codex / gpt-6\.2-sol: skipped pi / ` +
		`google-ai-ultra/gemini-4-neon / high \(quota marker pi/google-ai-ultra/gemini-4-neon until .*\); agy / gemini-4-neon-high \(quota marker ` +
		`agy/gemini-4-neon-high until .*\)$`)
	if result.code != 0 || len(lines) != 1 || !pattern.MatchString(lines[0]) || strings.Contains(fileText(c.calls), "pi auth check") ||
		strings.Contains(fileText(c.calls), "agy models") {
		t.Fatal(result)
	}
	var kinds []string
	for _, item := range c.record("rev-c")["route"].(map[string]any)["skipped"].([]any) {
		kinds = append(kinds, item.(map[string]any)["route"].(map[string]any)["kind"].(string))
	}
	if strings.Join(kinds, ",") != "pi,agy" {
		t.Fatal(kinds)
	}
	if c.mark([]string{"mark", "codex/gpt-6.2-sol", "--hours", "1"}, table).code != 0 {
		t.Fatal("mark codex")
	}
	refused := c.roleStart("rev-d", nil, table)
	if refused.code != 1 || !strings.Contains(refused.stderr, "every route of its chain is skipped") || strings.Count(refused.stderr, "quota marker") != 3 || c.hasRecord("rev-d") {
		t.Error(refused)
	}
}

func TestRouteNTakesThatEntryAsItIsWithoutCheckingTheOthers(t *testing.T) {
	c := newChainStart(t)
	result := c.roleStart("rev-f", []string{"--route", "2"})
	route := c.record("rev-f")["route"].(map[string]any)
	if result.code != 0 || !strings.Contains(result.stdout, "FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / gemini-4-neon-high: --route 2") ||
		strings.Contains(fileText(c.calls), "pi auth check") || jsonvalue.Dump(route) != `{"by": "--route 2", "index": 2, "of": 2, "skipped": []}` {
		t.Fatal(result, route)
	}
	if c.mark([]string{"mark", "agy/gemini-4-neon-high", "--hours", "1"}).code != 0 {
		t.Fatal("mark")
	}
	marked := c.roleStart("rev-g", []string{"--route", "2"})
	if marked.code != 0 || !strings.Contains(marked.stdout, "warning: quota marker agy/gemini-4-neon-high until ") ||
		!strings.Contains(marked.stdout, "names this route; starting it anyway (--route 2)") {
		t.Fatal(marked)
	}
	first := c.roleStart("rev-h", []string{"--route", "1"})
	if first.code != 0 || strings.Contains(first.stdout, "FALLBACK") || c.record("rev-h")["route"] != nil {
		t.Error(first)
	}
}
