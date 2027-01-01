package lane

// tools/mux/tests/lane/test_lane_fallback.py, part 2 (QuotaRulesTests): which failure is a quota error, how long its
// marker holds, and the recovery it names.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	unexplained = "429 Rate limit exceeded (tokens per month) Monthly Google AI Ultra allowance reached (resets in 12d 4h). Use a " +
		"Gemini API key until then. Learn more: https://ai.dev/connect"
	chatgptLimit = "You have hit your ChatGPT usage limit (plus plan). Try again in ~42 min."
)

type quotaRules struct {
	t     *testing.T
	state string
}

func newQuotaRules(t *testing.T) *quotaRules {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", state+"/config")
	unsetenv(t, "LANE_QUOTA_HOURS")
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	return &quotaRules{t, state}
}

func (q *quotaRules) record(lane string, fields map[string]any) {
	record := map[string]any{"pane_id": "block:01", "kind": "pi", "backend": "rex", "model": "google-ai-ultra/gemini-4-neon"}
	for key, value := range fields {
		record[key] = value
	}
	path := q.state + "/lane/" + lane + "/.meta/lane.json"
	os.MkdirAll(filepath.Dir(path), 0o755)
	writeJSONFile(q.t, path, record)
}

func (q *quotaRules) routingTable(text string) {
	os.MkdirAll(q.state+"/config/loomux", 0o755)
	os.WriteFile(q.state+"/config/loomux/routing.toml", []byte(text), 0o644)
}

func TestThePatternTableMatchesPisOwnQuotaTextsOnly(t *testing.T) {
	newQuotaRules(t)
	for _, test := range [][2]string{{allowance, "Google AI Ultra allowance"}, {unexplained, "Google AI Ultra allowance"},
		{`{"error": {"code": "insufficient_quota"}}`, "insufficient_quota"}, {"subscription_sharing_usage_limit_exceeded", "ChatGPT subscription usage limit"},
		{chatgptLimit, "ChatGPT subscription usage limit"}, {"You have hit your ChatGPT usage limit.", "ChatGPT subscription usage limit"},
		{`{"error": {"code": "INSUFFICIENT_QUOTA"}}`, "insufficient_quota"}, {`{"error":{"code":"1308","message":"limit"}}`, "Z.ai plan usage limit (1308)"},
		{"Quota exceeded for this project", "quota exceeded"}} {
		if found := Classify("pi", Structured, test[0]); found == nil || found.Label != test[1] {
			t.Errorf("%q: %v", test[0], found)
		}
	}
	for _, text := range []string{"429 Resource has been exhausted (e.g. check quota).", "429 Too Many Requests", "RESOURCE_EXHAUSTED",
		"You've hit your usage limit", "insufficient balance", "gemini-4-neon is not available on the Google AI Ultra plan. Choose another model.",
		"401 Run /login to sign in again."} {
		if found := Classify("pi", Structured, text); found != nil {
			t.Errorf("%q: %v", text, found)
		}
	}
	for _, text := range []string{"429 Quota exceeded for quota metric 'requests' per minute", "Quota exceeded: 10 requests per second",
		"QuotaExceeded: GenerateRequestsPerSecond"} {
		if found := Classify("pi", Structured, text); found != nil && found.Class != Throttle {
			t.Errorf("%q: %v", text, found)
		}
	}
}

func untilOf(detail string, at float64) float64 {
	until, _ := Expiry("pi", Structured, detail, at, Window)
	if until == nil {
		return -1
	}
	return *until
}

// A marker holds until the reset its message states in a listed template (agy's), at least 5 min; without one, or in a
// form no template lists (Pi's: none is recorded), until cleared, whatever LANE_QUOTA_HOURS says (#480: fail closed,
// never the old 5 h window default; #510 round 3: the listed messages only).
func TestExpiryIsTheStatedResetElseUntilCleared(t *testing.T) {
	newQuotaRules(t)
	now := 1_000_000.0
	agyUntil := func(reset string) float64 {
		until, _ := Expiry("agy", Screen, agyBanner2(reset), now, Window)
		if until == nil {
			return -1
		}
		return *until
	}
	if agyUntil("2m0s") != now+300 || agyUntil("0s") != now+300 || agyUntil("5h18m0s") != now+5*3600+18*60 ||
		untilOf("insufficient_quota", now) != -1 {
		t.Fatal("defaults")
	}
	t.Setenv("LANE_QUOTA_HOURS", "3")
	if untilOf("insufficient_quota", now) != -1 || agyUntil("2m0s") != now+300 {
		t.Fatal("LANE_QUOTA_HOURS")
	}
	unsetenv(t, "LANE_QUOTA_HOURS")
	for _, text := range []string{allowance, unexplained, "insufficient_quota. Resets in 2m",
		"quota exceeded, resets in 45s", "quota exceeded, resets in 0m"} {
		if until, how := Expiry("pi", Structured, text, now, Window); until != nil || how != "no reset time given: window, held until cleared" {
			t.Errorf("%q: %v %q", text, until, how)
		}
	}
	// Pi's own "Try again in ~N min." is a listed template (#644, the coordinator's decision of 2026-12-31): N minutes
	// plus one (Pi rounds), the 5 min minimum kept.
	for text, until := range map[string]float64{chatgptLimit: now + 43*60,
		"You have hit your ChatGPT usage limit. Try again in ~0 min.":    now + 300,
		"You have hit your ChatGPT usage limit. Try again in ~1500 min.": now + 1501*60} {
		if got, _ := Expiry("pi", Structured, text, now, Window); got == nil || *got != until {
			t.Errorf("%q: %v, want %v", text, got, until)
		}
	}
}

// LANE_QUOTA_HOURS is `lane quota mark`'s hold, clamped; a marker a message sets never takes it (#480).
func TestTheMarkHoldIsClampedAndNoMessageMarkerTakesIt(t *testing.T) {
	newQuotaRules(t)
	now := 1_000_000.0
	for _, test := range []struct {
		hours   string
		seconds float64
	}{{"48", 172_800}, {"0.01", 300}, {"24", 86_400}, {"0.5", 1800}, {"-1", 18_000}, {"nan", 18_000}, {"two", 18_000}, {"1000", 35 * 86_400}} {
		t.Setenv("LANE_QUOTA_HOURS", test.hours)
		if held := WindowS(); held != test.seconds || untilOf("insufficient_quota", now) != -1 {
			t.Errorf("%s: %v", test.hours, held)
		}
	}
}

// Pi's and agy's errors in Rex's root record are structured (#503); no other harness's, nor off Rex.
func TestOnlyPiAndAgyStructuredErrorsOnRexCount(t *testing.T) {
	newQuotaRules(t)
	pi := jsonvalue.NewObject("kind", "pi", "backend", "rex")
	if SourceOf(pi, allowance) != Structured || SourceOf(jsonvalue.NewObject("kind", "pi"), allowance) != "" ||
		SourceOf(jsonvalue.NewObject("kind", "claude", "backend", "rex"), allowance) != "" ||
		SourceOf(jsonvalue.NewObject("kind", "codex", "backend", "rex"), allowance) != "" ||
		SourceOf(jsonvalue.NewObject("kind", "agy", "backend", "rex"), allowance) != Structured ||
		SourceOf(jsonvalue.NewObject("kind", "agy", "backend", "herdr"), allowance) != "" {
		t.Fatal("sources")
	}
	for _, line := range []string{"API Error: 429 quota exceeded", "■ quota exceeded"} {
		if SourceOf(pi, line) != Screen || Classify("pi", Screen, line) != nil {
			t.Error(line)
		}
	}
}

func TestAQuotaFailureSetsTheMarkerAndNamesTheRecovery(t *testing.T) {
	q := newQuotaRules(t)
	q.record("rev-a", map[string]any{"role": "review", "cwd": "/w/tree", "machine": "box2", "allow": []string{"merge"}, "coordinator": "block:00",
		"brief": "/s/rev-a/brief-1.md", "brief_result": "/s/rev-a/result-1.md"})
	text, fields := QuotaOnFailure("rev-a", allowance, "wait")
	key := "pi/google-ai-ultra/gemini-4-neon"
	marker := ActiveMarker("pi", "google-ai-ultra/gemini-4-neon", nil)
	if marker == nil || marker.Value("key") != key || marker.Value("source") != "wait" || marker.Value("lane") != "rev-a" || marker.Value("machine") != "box2" ||
		marker.Value("until") != nil || // its "Resets in 5h 18m" is no listed template: until cleared (#510 round 3)
		fields.Value("quota").(*jsonvalue.Object).Value("key") != key {
		t.Fatal(marker, fields)
	}
	if !strings.Contains(text, "QUOTA: "+key+" reports Google AI Ultra allowance; marker set until") || !strings.Contains(text,
		"Recovery, never automatic: lane reroute rev-a (it closes rev-a, runs lane start rev-a --role review --cwd /w/tree --machine box2 walking the "+
			"chain from route 2 on, and resends its existing brief (/s/rev-a/brief-1.md, result /s/rev-a/result-1.md)).") ||
		strings.Contains(text, "--wt-branch") || !strings.HasSuffix(text, "result /s/rev-a/result-1.md)).") {
		t.Fatal(text)
	}
	directory := q.state + "/lane/.quota"
	info, _ := os.Stat(directory)
	found, _ := filepath.Glob(directory + "/*.json")
	if info.Mode().Perm() != 0o700 || len(found) != 1 {
		t.Fatal(info.Mode(), found)
	}
	os.Chmod(directory, 0o755)
	QuotaOnFailure("rev-a", chatgptLimit, "watch")
	if info, _ = os.Stat(directory); info.Mode().Perm() != 0o700 {
		t.Error(info.Mode())
	}
}

func TestTheRecoveryNamesOnlyARouteThatExists(t *testing.T) {
	q := newQuotaRules(t)
	q.routingTable(reviewChain2)
	q.record("rev-n", map[string]any{"role": "review", "cwd": "/w/tree"})
	text, _ := QuotaOnFailure("rev-n", allowance, "wait")
	if !strings.Contains(text, "lane reroute rev-n (it closes rev-n, runs lane start rev-n --role review --cwd /w/tree walking the chain from route 2 on, "+
		"and has no brief to resend (none from lane brief): send its prompt again yourself).") || strings.Contains(text, "existing brief") {
		t.Fatal(text)
	}
	q.record("rev-b", map[string]any{"role": "review", "cwd": "/w/wt-feat-x", "branch": "feat/x"})
	if text, _ = QuotaOnFailure("rev-b", allowance, "wait"); !strings.Contains(text, "runs lane start rev-b --role review --cwd /w/wt-feat-x --wt-branch feat/x walking") {
		t.Fatal(text)
	}
	lastEntry := map[string]map[string]any{"rev-f": {"route": map[string]any{"index": 2, "of": 2, "skipped": []any{}}},
		"rev-l": {"fallback": map[string]any{"primary": map[string]any{"kind": "pi", "model": "google-ai-ultra/gemini-4-neon"}, "reason": "x"}}}
	for _, lane := range []string{"rev-f", "rev-l"} {
		fields := map[string]any{"role": "review", "cwd": "/w/tree", "model": "openai-codex/gpt-6.2-sol"}
		for key, value := range lastEntry[lane] {
			fields[key] = value
		}
		q.record(lane, fields)
		text, got := QuotaOnFailure(lane, chatgptLimit, "wait")
		if got.Value("quota").(*jsonvalue.Object).Value("key") != "pi/openai-codex/gpt-6.2-sol" ||
			!strings.Contains(text, lane+" ran on route 2/2, the last of role review's chain: there is no further one.") || strings.Contains(text, "lane start "+lane) {
			t.Fatal(lane, text)
		}
	}
	q.routingTable(reviewChain2 + codexEntry)
	if text, _ = QuotaOnFailure("rev-f", chatgptLimit, "wait"); !strings.Contains(text, "lane reroute rev-f (it closes rev-f, runs lane start rev-f --role review "+
		"--cwd /w/tree walking the chain from route 3 on") {
		t.Fatal(text)
	}
	q.routingTable("[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\n")
	if text, _ = QuotaOnFailure("rev-n", allowance, "wait"); !strings.Contains(text, "Role review declares one route in") || strings.Contains(text, "lane start rev-n") {
		t.Fatal(text)
	}
	q.routingTable("[roles.writer]\nclass = \"write\"\nkind = \"codex\"\n")
	if text, _ = QuotaOnFailure("rev-n", allowance, "wait"); strings.Contains(text, "route 1/0") || !strings.Contains(text, "Role review has no route ([roles.review]) in") ||
		!strings.Contains(text, "explicit --kind, --model and --effort") || strings.Contains(text, "lane start rev-n") {
		t.Fatal(text)
	}
	q.routingTable("[roles.review\n")
	for _, lane := range []string{"rev-f", "rev-l"} {
		if text, _ = QuotaOnFailure(lane, chatgptLimit, "wait"); !strings.Contains(text, lane+" ran on route 2/2, the last of role review's chain when it "+
			"started (the routing table cannot be read here): there is no further one.") || strings.Contains(text, "lane start "+lane) {
			t.Fatal(lane, text)
		}
	}
	text, _ = QuotaOnFailure("rev-n", allowance, "wait")
	if !strings.Contains(text, "The routing table cannot be read here, so a restart by --role would be refused until it is fixed (") ||
		!strings.Contains(text, "unreadable routing table") || !strings.Contains(text, "lane route review checks it. Recovery, never automatic: lane reroute rev-n (") {
		t.Error(text)
	}
}

func TestRecoveryDoesNotSuggestFallbackForCoordinatorWithoutRoute(t *testing.T) {
	q := newQuotaRules(t)
	q.record("sub-exp", map[string]any{"role": "coordinator", "orchestrate": true, "depth": 1, "effort": "high", "cwd": "/w/tree"})
	record := jsonvalue.ReadObject(q.state + "/lane/sub-exp/.meta/lane.json")
	check := func(label, out string) {
		if strings.Contains(out, "lane start sub-exp") || !regexp.MustCompile(`(?i)\bclose\b`).MatchString(out) ||
			!regexp.MustCompile(`(?i)(another route|--kind|explicit|reset)`).MatchString(out) || !regexp.MustCompile(`(?i)never.*automatic`).MatchString(out) {
			t.Errorf("%s:\n%s", label, out)
		}
	}
	failure := func() string { text, _ := QuotaOnFailure("sub-exp", allowance, "wait"); return text }
	check("recovery-missing-table", Recovery("sub-exp", record))
	check("on_failure-missing-table", failure())
	q.routingTable(reviewChain2)
	check("recovery-no-entry", Recovery("sub-exp", record))
	check("on_failure-no-entry", failure())
	q.routingTable(strings.ReplaceAll(reviewChain2, "roles.review", "roles.coordinator"))
	if routed := Recovery("sub-exp", record); !strings.Contains(routed, "lane reroute sub-exp (it closes sub-exp, runs lane start sub-exp --role coordinator --cwd /w/tree") {
		t.Error(routed)
	}
}

func TestAPiLaneWithoutAModelSetsNoDeadMarker(t *testing.T) {
	q := newQuotaRules(t)
	q.record("rev-m", map[string]any{"role": "review", "model": nil})
	text, fields := QuotaOnFailure("rev-m", allowance, "wait")
	if !strings.Contains(text, "QUOTA: pi reports Google AI Ultra allowance; no marker set: the lane recorded no --model") ||
		!sameRecord(fields.Value("quota").(*jsonvalue.Object), jsonvalue.NewObject("key", nil, "error", "no model recorded")) || len(Markers()) != 0 ||
		exists(q.state+"/lane/.quota") {
		t.Error(text, fields)
	}
}

func TestNoMarkerWithoutAStructuredQuotaError(t *testing.T) {
	q := newQuotaRules(t)
	q.record("rev-b", map[string]any{"role": "review"})
	q.record("rev-h", map[string]any{"backend": "herdr", "role": "review"})
	for _, test := range [][3]string{{"rev-b", "insufficient balance", "wait"}, {"rev-b", "API Error: 429 quota exceeded", "watch"}, {"rev-h", allowance, "watch"},
		{"gone", allowance, "wait"}} {
		if text, fields := QuotaOnFailure(test[0], test[1], test[2]); text != "" || fields.Len() != 0 {
			t.Errorf("%v: %q %v", test, text, fields)
		}
	}
	if exists(q.state + "/lane/.quota") {
		t.Fatal("a marker directory")
	}
	q.record("rev-k", map[string]any{"role": nil})
	if text, _ := QuotaOnFailure("rev-k", allowance, "wait"); !strings.Contains(text, "was started without --role: no route chain applies") {
		t.Error(text)
	}
}

// TestOnlyWaitAndWatchSetMarkers: status stays read-only: only waiting.go and watching.go call QuotaOnFailure or
// WriteMarker, WriteLimit or WriteLimits (through their seams), outside quota.go and quota_cli.go (their definitions
// and `lane quota mark`).
func TestOnlyWaitAndWatchSetMarkers(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	callers := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "quota.go" || file == "quota_cli.go" {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && (ident.Name == "QuotaOnFailure" || ident.Name == "WriteMarker" ||
				ident.Name == "WriteLimit" || ident.Name == "WriteLimits") {
				callers[file] = true
			}
			return true
		})
	}
	if len(callers) != 2 || !callers["waiting.go"] || !callers["watching.go"] {
		t.Error(callers)
	}
}
