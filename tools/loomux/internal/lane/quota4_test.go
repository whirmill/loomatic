package lane

// Quota resets from the harnesses' structured sources (#514, #480 step 2): Codex's rate_limits in its session, agy's
// `usage --json` (its groups and buckets, `agy models` naming each model's group). Each test reads a recorded sample
// (testdata/quota, captured on the author's Mac on 2026-12-25 reading only these fields; the account's values replaced),
// its resets moved from the recording to now. A source that is missing or cannot be read leaves the message to step 1's
// templates; one whose content contradicts the message (stale, inconsistent) holds the route until cleared, loudly.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// agyBinEnv names the directory of the fake agy a quota test's source runs (quota_sources_stub_test.go).
const agyBinEnv = "LANE_TEST_AGY_BIN"

const (
	codexSampleSession = "01a20000-0000-7000-8000-000000000514" // the samples' session ID (a placeholder)
	codexGeneration    = "g-514"
	agyCaptured        = "2026-12-25T17:19:00Z" // when testdata/quota/agy-usage.json was captured
	agySample5hReset   = "2026-12-25T19:13:14Z" // its Gemini 5-hour bucket's reset then
	agySampleWeekly    = "2026-12-31T21:24:07Z" // its Gemini weekly bucket's reset then
	agyNeon            = "gemini-4-neon-high"
	codexModel         = "gpt-5.5"
)

type sourceFixture struct {
	*quotaFixture
	codexHome, agyBin string
	agyShift          float64            // seconds added to agy's resets moved to now (a stale or a far one)
	agyEdit           func(groups []any) // changes the usage's groups after their resets moved
	codexID           string             // the next Codex lane's session ID (default codexSampleSession)
}

func newSourceFixture(t *testing.T) *sourceFixture {
	q := newQuotaFixture(t)
	s := &sourceFixture{q, t.TempDir(), t.TempDir(), 0, nil, ""}
	t.Setenv("CODEX_HOME", s.codexHome)
	unsetenv(t, agyBinEnv)
	return s
}

func sample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "quota", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func epochOfISO(t *testing.T, text string) float64 {
	t.Helper()
	moment, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatal(err)
	}
	return epochOf(moment)
}

// codexLane is a Codex lane here whose session hook recorded the sample as its session, each resets_at moved by its
// latest rate_limits' age (plus extra seconds; edit changes each rate_limits): the reset of each window, by name.
func (s *sourceFixture) codexLane(lane, name string, extra float64, edit func(limits map[string]any)) map[string]float64 {
	t := s.t
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(sample(t, name))), "\n")
	var rows []map[string]any
	latest := ""
	for _, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if payload, _ := row["payload"].(map[string]any); payload != nil && payload["rate_limits"] != nil {
			latest = row["timestamp"].(string)
		}
		rows = append(rows, row)
	}
	resets := map[string]float64{}
	var shift float64
	if latest != "" {
		shift = float64(time.Now().Unix()) - epochOfISO(t, latest) + extra
	}
	session := codexSampleSession
	if s.codexID != "" {
		session = s.codexID
	}
	var out []string
	for _, row := range rows {
		if row["type"] == "session_meta" {
			row["payload"].(map[string]any)["id"] = session
		}
		if payload, _ := row["payload"].(map[string]any); payload != nil {
			if limits, _ := payload["rate_limits"].(map[string]any); limits != nil {
				if edit != nil {
					edit(limits)
				}
				for _, window := range []string{"primary", "secondary"} {
					if value, _ := limits[window].(map[string]any); value != nil {
						if reset, ok := value["resets_at"].(float64); ok { // a malformed one stays as it is
							value["resets_at"] = math.Round(reset + shift)
							resets[window] = value["resets_at"].(float64)
						}
					}
				}
			}
		}
		data, _ := json.Marshal(row)
		out = append(out, string(data))
	}
	path := filepath.Join(s.codexHome, "sessions", "2026", "12", "12", "rollout-2026-12-12T01-49-45-"+session+".jsonl")
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.record(lane, map[string]any{"kind": "codex", "backend": "herdr", "model": codexModel, "generation": codexGeneration})
	writeJSONFile(t, s.base+"/lane/"+lane+"/.meta/session", map[string]any{"v": 1, "harness": "codex",
		"session": session, "cwd": "/w/tree", "generation": codexGeneration, "pane_id": "w1:p2"})
	return resets
}

// agyUsage installs a fake agy here printing the recorded usage sample, its resets moved from the capture to now,
// each bucket by ID with that remaining_fraction (spent: 0), and the recorded `agy models`; failing: the subcommand
// that fails instead. The resets of the Gemini buckets now: (5-hour, weekly).
func (s *sourceFixture) agyUsage(remaining map[string]float64, failing string) (float64, float64) {
	t := s.t
	t.Helper()
	var usage map[string]any
	if err := json.Unmarshal(sample(t, "agy-usage.json"), &usage); err != nil {
		t.Fatal(err)
	}
	shift := time.Duration(float64(time.Now().Unix())-epochOfISO(t, agyCaptured)+s.agyShift) * time.Second
	for _, group := range usage["command"].(map[string]any)["data"].(map[string]any)["groups"].([]any) {
		for _, item := range group.(map[string]any)["buckets"].([]any) {
			bucket := item.(map[string]any)
			if fraction, ok := remaining[bucket["id"].(string)]; ok {
				bucket["remaining_fraction"] = fraction
			}
			if reset, ok := bucket["reset_time"].(string); ok {
				moment, _ := time.Parse(time.RFC3339, reset)
				bucket["reset_time"] = moment.Add(shift).UTC().Format(time.RFC3339)
			}
		}
	}
	if s.agyEdit != nil {
		s.agyEdit(usage["command"].(map[string]any)["data"].(map[string]any)["groups"].([]any))
	}
	data, _ := json.Marshal(usage)
	os.WriteFile(filepath.Join(s.agyBin, "usage.json"), data, 0o600)
	os.WriteFile(filepath.Join(s.agyBin, "models.txt"), sample(t, "agy-models.txt"), 0o600)
	script := "#!/bin/sh\ndir=$(dirname \"$0\")\n"
	if failing != "" {
		script += fmt.Sprintf("[ \"$1\" = %s ] && { echo 'agy: network error' >&2; exit 1; }\n", failing)
	}
	script += "case \"$1\" in\nusage) cat \"$dir/usage.json\" ;;\nmodels) echo 'Fetching available models...'; " +
		"cat \"$dir/models.txt\" ;;\n*) exit 2 ;;\nesac\n"
	writeScript(t, filepath.Join(s.agyBin, "agy"), script)
	t.Setenv(agyBinEnv, s.agyBin)
	now := float64(time.Now().Unix())
	return now + epochOfISO(t, agySample5hReset) - epochOfISO(t, agyCaptured), now + epochOfISO(t, agySampleWeekly) -
		epochOfISO(t, agyCaptured)
}

// agyFailed is an agy lane on Rex failed on its recorded quota error: the outcome and its route's marker.
func (s *sourceFixture) agyFailed(model string) (string, *jsonvalue.Object) {
	return s.failed("agy", "rex", rexAgyQuota, model)
}

func limitsOf(marker *jsonvalue.Object) []*jsonvalue.Object {
	items, _ := jsonvalue.List(marker.Value("limits"))
	var out []*jsonvalue.Object
	for _, item := range items {
		out = append(out, item.(*jsonvalue.Object))
	}
	return out
}

func structuredState(marker *jsonvalue.Object) string {
	return jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "state"))
}

func near(value any, want float64) bool { return value != nil && math.Abs(floatOf(value)-want) <= 2 }

// Codex's recorded rate_limits with a spent window (a 30-day window at 100%, 2026-12-12): the marker holds exactly until
// the reset it states, as a monthly limit, though Codex's message states no reset (step 1 held it until cleared).
func TestCodexsRecordedRateLimitsSetTheMarkerAtTheResetTheyState(t *testing.T) {
	s := newSourceFixture(t)
	resets := s.codexLane("cx-spent", "codex-free-spent.jsonl", 0, nil)
	text, _ := QuotaOnFailure("cx-spent", quotaCodex, "wait")
	marker := ActiveMarker("codex", codexModel, nil)
	limits := limitsOf(marker)
	if marker == nil || !near(marker.Value("until"), resets["primary"]) || marker.Value("cls") != Monthly ||
		structuredState(marker) != "read" || len(limits) != 1 || limits[0].Value("cls") != Monthly ||
		!strings.Contains(jsonvalue.Str(marker.Value("how")), "the reset Codex's rate_limits states: primary 43200-min window at 100%") ||
		!strings.Contains(text, "QUOTA: codex/gpt-5.5 reports Codex usage limit; marker set until") ||
		!strings.Contains(text, "(the reset Codex's rate_limits states") {
		t.Fatalf("%q %v", text, marker)
	}
	if until := floatOf(marker.Value("until")); until != jsonvalue.Round(resets["primary"], 3) {
		t.Errorf("held until %v, not exactly the stated reset %v", until, resets["primary"])
	}
}

// Both of Codex's windows spent (the team sample of 2026-12-23 with each used_percent set to 100): one limit each,
// the short window and the weekly one with their own resets, and the later one holds the route (#480).
func TestCodexsTwoSpentWindowsHoldUntilTheLaterReset(t *testing.T) {
	s := newSourceFixture(t)
	resets := s.codexLane("cx-both", "codex-team-unspent.jsonl", 0, func(limits map[string]any) {
		limits["primary"].(map[string]any)["used_percent"] = 100.0
		limits["secondary"].(map[string]any)["used_percent"] = 100.0
	})
	QuotaOnFailure("cx-both", quotaCodex, "wait")
	marker := ActiveMarker("codex", codexModel, nil)
	limits := limitsOf(marker)
	if marker == nil || len(limits) != 2 || !near(marker.Value("until"), resets["secondary"]) || marker.Value("cls") != Weekly {
		t.Fatal(marker)
	}
	classes := map[string]float64{}
	for _, limit := range limits {
		classes[jsonvalue.Str(limit.Value("cls"))] = floatOf(limit.Value("until"))
	}
	if !near(classes[Window], resets["primary"]) || !near(classes[Weekly], resets["secondary"]) {
		t.Error(classes, resets)
	}
}

// No structured source of Codex here: a session that records no rate_limits (a seat without them, the sample of
// 2026-12-23), no session recorded by the lane session hook, or one of another start: the message decides (step 1),
// which states no reset: held until cleared, its message kept, the marker saying why.
func TestCodexWithoutItsRateLimitsFallsBackToItsMessage(t *testing.T) {
	for _, test := range []struct {
		name, why string
		prepare   func(s *sourceFixture, lane string)
	}{
		{"no rate_limits", "its session records no rate_limits", func(s *sourceFixture, lane string) {
			s.codexLane(lane, "codex-no-rate-limits.jsonl", 0, nil)
		}},
		{"no session", "no session of this lane's Codex recorded", func(s *sourceFixture, lane string) {
			s.codexLane(lane, "codex-free-spent.jsonl", 0, nil)
			os.Remove(s.base + "/lane/" + lane + "/.meta/session")
		}},
		{"another start's session", "no session of this lane's Codex recorded", func(s *sourceFixture, lane string) {
			s.codexLane(lane, "codex-free-spent.jsonl", 0, nil)
			writeJSONFile(s.t, s.base+"/lane/"+lane+"/.meta/session", map[string]any{"v": 1, "harness": "codex",
				"session": codexSampleSession, "generation": "an-earlier-start"})
		}},
		{"another session's file", "does not begin with its session's session_meta", func(s *sourceFixture, lane string) {
			s.codexLane(lane, "codex-free-spent.jsonl", 0, nil)
			found, _ := filepath.Glob(s.codexHome + "/sessions/*/*/*/*.jsonl")
			data, _ := os.ReadFile(found[0])
			os.WriteFile(found[0], []byte(strings.Replace(string(data), codexSampleSession, "01a20000-0000-7000-8000-000000000999", 1)), 0o600)
		}},
	} {
		s := newSourceFixture(t)
		test.prepare(s, "cx-none")
		text, _ := QuotaOnFailure("cx-none", quotaCodex, "wait")
		marker := ActiveMarker("codex", codexModel, nil)
		limits := limitsOf(marker)
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != "missing" || len(limits) != 1 ||
			limits[0].Value("message") != HeldMessage(quotaCodex) ||
			!strings.Contains(jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")), test.why) ||
			marker.Value("how") != "no reset time given: window, held until cleared" ||
			!strings.Contains(text, "marker set until cleared") {
			t.Errorf("%s: %q %v", test.name, text, marker)
		}
	}
}

// Codex's rate_limits read but contradicting the message: no spent window (the team sample, 24% and 4%), a spent window
// already reset (stale), or a reset beyond its own window (inconsistent): held until cleared, loudly, its message kept,
// never the templates' reset.
func TestCodexsStaleOrInconsistentRateLimitsHoldUntilCleared(t *testing.T) {
	for _, test := range []struct {
		name, sample, why string
		extra             float64
	}{
		{"no spent window", "codex-team-unspent.jsonl", "shows no spent window: primary 300-min window 24%, secondary " +
			"10080-min window 4% (stale, or inconsistent with the message)", 0},
		{"already reset", "codex-free-spent.jsonl", "primary 43200-min window 100% (already reset)", -2_000_000},
		{"beyond its window", "codex-free-spent.jsonl", "states a reset beyond its own 43200-min window", 10 * 86_400},
	} {
		s := newSourceFixture(t)
		s.codexLane("cx-closed", test.sample, test.extra, nil)
		text, _ := QuotaOnFailure("cx-closed", quotaCodex, "wait")
		marker := ActiveMarker("codex", codexModel, nil)
		limits := limitsOf(marker)
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != "closed" || len(limits) != 1 ||
			limits[0].Value("message") != HeldMessage(quotaCodex) || limits[0].Value("source") != "Codex's rate_limits" ||
			!strings.Contains(jsonvalue.Str(marker.Value("how")), "held until cleared: Codex's rate_limits: ") ||
			!strings.Contains(jsonvalue.Str(marker.Value("how")), test.why) || !strings.Contains(text, "marker set until cleared") ||
			!strings.HasPrefix(HoldText(marker), "until cleared (held until cleared: Codex's rate_limits: ") ||
			!strings.Contains(HoldText(marker), "lane quota mark codex/gpt-5.5 --until <ISO> sets its reset") {
			t.Errorf("%s: %q %v %q", test.name, text, marker, HoldText(marker))
		}
		listing := s.listing()
		if !strings.Contains(listing, "  held until cleared (source-hold, held until cleared: Codex's rate_limits: ") ||
			!strings.Contains(listing, "): "+HeldMessage(quotaCodex)) {
			t.Errorf("%s: %s", test.name, listing)
		}
	}
}

// agy's recorded usage with its Gemini 5-hour bucket spent: the marker holds exactly until that bucket's reset, not
// the duration the message states from when it was read (step 1's 5h34m51s from now).
func TestAgysUsageSetsTheMarkerAtItsSpentBucketsReset(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	fiveHours, _ := s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	text, marker := s.agyFailed(agyNeon)
	limits := limitsOf(marker)
	if marker == nil || !near(marker.Value("until"), fiveHours) || marker.Value("cls") != Window || len(limits) != 1 ||
		structuredState(marker) != "read" ||
		!strings.Contains(jsonvalue.Str(marker.Value("how")), "the reset agy usage --json states: Gemini Models, bucket gemini-5h (5h) spent") ||
		!strings.Contains(text, "QUOTA: agy/gemini-4-neon-high reports Antigravity individual quota; marker set until") {
		t.Fatalf("%q %v", text, marker)
	}
}

// Both Gemini buckets spent: the weekly reset, the later, holds the route; each limit keeps its own.
func TestAgysTwoSpentBucketsHoldUntilTheLaterReset(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	fiveHours, weekly := s.agyUsage(map[string]float64{"gemini-5h": 0, "gemini-weekly": 0}, "")
	_, marker := s.agyFailed(agyNeon)
	limits := limitsOf(marker)
	if marker == nil || len(limits) != 2 || !near(marker.Value("until"), weekly) || marker.Value("cls") != Weekly ||
		!near(limits[0].Value("until"), fiveHours) && !near(limits[1].Value("until"), fiveHours) {
		t.Fatal(marker)
	}
}

// The models agy's usage lists in one group share its buckets: a spent bucket of the Gemini group is marked on every
// routing-table agy route whose model that group lists (as `agy models` names it), never on the other group's.
func TestAgysGroupRoutesShareItsSpentBuckets(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	fiveHours, _ := s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	os.MkdirAll(filepath.Dir(TablePath()), 0o755)
	os.WriteFile(TablePath(), []byte("[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n"+
		"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"claude-opus-5-5-high\"\n\n[roles.ops]\nclass = \"read\"\nkind = \"agy\"\n"+
		"model = \"gemini-4-carbon-high\"\n\n[roles.writer]\nclass = \"write\"\nkind = \"agy\"\nmodel = \"gemini-helium-high\"\n"), 0o600)
	if _, err := LoadTable(TablePath()); err != nil {
		t.Fatal(err)
	}
	text, marker := s.agyFailed(agyNeon)
	if marker == nil || !near(marker.Value("until"), fiveHours) ||
		!strings.Contains(text, `Its group 'Gemini Models' shares these limits (agy usage --json lists their models in it): `+
			"the same marker is set on agy/gemini-4-carbon-high, agy/gemini-helium-high.") {
		t.Fatalf("%q %v", text, marker)
	}
	for _, model := range []string{"gemini-4-carbon-high", "gemini-helium-high"} {
		if shared := ActiveMarker("agy", model, nil); shared == nil || !near(shared.Value("until"), fiveHours) ||
			shared.Value("shared_from") != "agy/gemini-4-neon-high" {
			t.Error(model, shared)
		}
	}
	if other := ActiveMarker("agy", "claude-opus-5-5-high", nil); other != nil {
		t.Error("the other group's route is marked", other)
	}
}

// agy's usage not here or not readable (agy not installed, its usage command failing, a model `agy models` does not
// list): the message decides, through step 1's template (its 5h34m51s from now).
func TestAgysUnreadableUsageFallsBackToItsMessagesTemplate(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	for _, test := range []struct {
		name, model, failing, why string
		install                   bool
	}{
		{"no agy", agyNeon, "", "agy is not on PATH here", false},
		{"usage fails", agyNeon, "usage", "agy usage --json failed: exit status 1", true},
		{"models fails", agyNeon, "models", "agy models failed: exit status 1", true},
		{"model unlisted", "gemini-9-unknown", "", "agy models does not list 'gemini-9-unknown'", true},
	} {
		s := newSourceFixture(t)
		if test.install {
			s.agyUsage(map[string]float64{"gemini-5h": 0}, test.failing)
		}
		soon := float64(time.Now().Unix())
		text, marker := s.agyFailed(test.model)
		if marker == nil || math.Abs(floatOf(marker.Value("until"))-(soon+5*3600+34*60+51)) > 60 ||
			marker.Value("how") != "reset time given" || structuredState(marker) != "missing" ||
			jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")) != test.why {
			t.Errorf("%s: %q %v", test.name, text, marker)
		}
	}
}

// agy's usage read but showing no spent bucket of the lane's group (the recorded sample: 97% and 97% left), a spent
// bucket without a reset, one already reset (stale) or one beyond its own window (inconsistent): held until cleared,
// loudly, its message kept, never the template's reset.
func TestAgysUsageWithoutASpentBucketHoldsUntilCleared(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	for _, test := range []struct {
		name      string
		remaining map[string]float64
		model     string
		why       string
		shift     float64
	}{
		{"none spent", nil, agyNeon, "it shows no spent bucket of 'Gemini Models': gemini-weekly 96.52% remaining, gemini-5h 96.8% remaining (stale, or inconsistent with the message)", 0},
		{"the other group's spent", map[string]float64{"3p-5h": 0}, agyNeon, "it shows no spent bucket of 'Gemini Models'", 0},
		{"spent without a reset", map[string]float64{"3p-5h": 0}, "claude-opus-5-5-high", `its spent bucket 3p-5h states no reset`, 0},
		{"already reset", map[string]float64{"gemini-5h": 0}, agyNeon, "gemini-5h 0% remaining (already reset)", -8 * 3600},
		{"beyond its window", map[string]float64{"gemini-5h": 0}, agyNeon,
			"its spent bucket gemini-5h states a reset beyond its own 5h window (inconsistent)", 4 * 3600},
	} {
		s := newSourceFixture(t)
		s.agyShift = test.shift
		s.agyUsage(test.remaining, "")
		text, marker := s.agyFailed(test.model)
		limits := limitsOf(marker)
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != "closed" || len(limits) != 1 ||
			limits[0].Value("message") != rexAgyQuota ||
			!strings.HasPrefix(jsonvalue.Str(marker.Value("how")), "held until cleared: agy usage --json: ") ||
			!strings.Contains(jsonvalue.Str(marker.Value("how")), test.why) ||
			!strings.Contains(text, "marker set until cleared") {
			t.Errorf("%s: %q %v", test.name, text, marker)
		}
	}
}

// A start whose agy came up on its quota error reads the same source: its bucket's reset, not the message's duration.
func TestAStartupQuotaErrorReadsTheStructuredSourceToo(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	fiveHours, _ := s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	reason := QuotaOnStartup("agy-up", "agy", agyNeon, "rex", rexAgyQuota, "")
	marker := ActiveMarker("agy", agyNeon, nil)
	if marker == nil || !near(marker.Value("until"), fiveHours) || marker.Value("source") != "start" ||
		!strings.Contains(reason, "(the reset agy usage --json states: Gemini Models, bucket gemini-5h (5h) spent;") {
		t.Fatalf("%q %v", reason, marker)
	}
}
