package lane

// Claude's quota reset from its status line record (#542): the managed status line helper (claudestatus) records the
// lane's rate-limit windows from Claude Code's status line input, and after a quota failure the marker takes the limit's
// kind and absolute reset from that record. The record comes from the status line input Claude Code documents
// (../claudestatus/testdata/status-line-docs.json), run through the helper itself, its windows set for each case. The
// message's templates stay the fallback: a record of another start, one showing no spent window or none at all leaves
// the message to them, and a reset the message states is never cut short.

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/claudestatus"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	claudeGeneration = "g-542"
	claudeModel      = "claude-opus-5-5"
	claudeShort      = "⎿ You've hit your limit"
)

// claudeLane is a Claude lane here (this generation) whose status line helper recorded the documented sample, with
// each window's used_percentage and resets_at (epoch seconds) set from windows (a window not named is dropped), at
// recorded (epoch seconds; 0: now).
func (q *quotaFixture) claudeLane(lane, generation string, recorded float64, windows map[string][2]float64) {
	q.t.Helper()
	raw := map[string]any{}
	for name, value := range windows {
		raw[name] = map[string]any{"used_percentage": value[0], "resets_at": value[1]}
	}
	q.claudeLaneRaw(lane, generation, recorded, raw)
}

// claudeLaneRaw is claudeLane with each window's JSON value as given (a window not named is dropped).
func (q *quotaFixture) claudeLaneRaw(lane, generation string, recorded float64, windows map[string]any) {
	t := q.t
	t.Helper()
	q.record(lane, map[string]any{"kind": "claude", "backend": "herdr", "model": claudeModel,
		"generation": claudeGeneration})
	raw, err := os.ReadFile(filepath.Join("..", "claudestatus", "testdata", "status-line-docs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	rates := payload["rate_limits"].(map[string]any)
	for _, name := range claudestatus.Windows {
		value, ok := windows[name]
		if !ok {
			delete(rates, name)
			continue
		}
		rates[name] = value
	}
	input, _ := json.Marshal(payload)
	if recorded == 0 {
		recorded = float64(time.Now().Unix())
	}
	var out bytes.Buffer
	code := claudestatus.Main(nil, claudestatus.Deps{Stdin: bytes.NewReader(input), Stdout: &out,
		Env: shared.Env{"XDG_STATE_HOME": q.base, "LOOMATIC_LANE": lane, "LOOMATIC_LANE_GENERATION": generation},
		Now: func() time.Time { return time.Unix(0, int64(recorded*1e9)) }})
	if line := claudestatus.Usage(input); code != 0 || (line != "" && out.String() != line+"\n") ||
		(line == "" && out.Len() != 0) {
		t.Fatalf("helper: exit %d, printed %q", code, out.String())
	}
	if generation == claudeGeneration {
		if _, err := os.Stat(q.base + "/lane/" + lane + "/.meta/rate-limits.json"); err != nil {
			t.Fatal(err)
		}
	}
}

// claudeFailed is the Claude lane failed on line: the outcome and its route's marker.
func (q *quotaFixture) claudeFailed(lane, line string) (string, *jsonvalue.Object) {
	text, _ := QuotaOnFailure(lane, line, "wait")
	return text, ActiveMarker("claude", claudeModel, nil)
}

func nowEpoch() float64 { return float64(time.Now().Unix()) }

// Claude's short-window message states no reset (step 1 held it until cleared): the record's five_hour window at 100%
// sets the marker exactly until its resets_at, as a short window, read from the status line record.
func TestClaudesStatusLineRecordSetsTheMarkerAtTheResetItStates(t *testing.T) {
	q := newQuotaFixture(t)
	reset := math.Round(nowEpoch() + 2*3_600)
	q.claudeLane("cl-spent", claudeGeneration, 0, map[string][2]float64{"five_hour": {100, reset},
		"seven_day": {41.2, nowEpoch() + 3*86_400}})
	text, marker := q.claudeFailed("cl-spent", claudeShort)
	if marker == nil || !near(marker.Value("until"), reset) || marker.Value("cls") != Window ||
		structuredState(marker) != "read" || !strings.Contains(text, "marker set until") ||
		strings.Contains(text, "until it is cleared") {
		t.Fatalf("%q %v", text, marker)
	}
	limits := limitsOf(marker)
	if len(limits) != 1 || limits[0].Value("source") != "Claude's status line record" ||
		!strings.Contains(jsonvalue.Str(limits[0].Value("how")), "five_hour at 100%") {
		t.Errorf("limits %v", limits)
	}
}

// Both windows spent: each is its own limit, the later (weekly) holds the route.
func TestClaudesTwoSpentWindowsHoldUntilTheLaterReset(t *testing.T) {
	q := newQuotaFixture(t)
	short, weekly := math.Round(nowEpoch()+3_600), math.Round(nowEpoch()+4*86_400)
	q.claudeLane("cl-both", claudeGeneration, 0, map[string][2]float64{"five_hour": {100, short},
		"seven_day": {100, weekly}})
	_, marker := q.claudeFailed("cl-both", claudeShort)
	if marker == nil || !near(marker.Value("until"), weekly) || !hasClass(marker, Window) || !hasClass(marker, Weekly) {
		t.Fatalf("%v", marker)
	}
}

// The weekly message states its reset: the record's seven_day reset holds when it is later, the message's when the
// record's is earlier: no route becomes eligible before the reset its message states.
func TestClaudesRecordNeverCutsShortTheResetItsMessageStates(t *testing.T) {
	stated := StatedReset("claude", Screen, Weekly, claudeWeekly, nowEpoch())
	if stated == nil {
		t.Fatal("the weekly template states no reset")
	}
	// earlier: before the stated reset (the next 12am Europe/Rome, maybe under 3 h away) and still ahead of now (#633)
	earlier := -math.Min(3*3_600, (*stated-nowEpoch())/2)
	for _, test := range []struct {
		name  string
		shift float64
	}{{"record later", 3 * 3_600}, {"record earlier", earlier}} {
		q := newQuotaFixture(t)
		reset := math.Round(*stated + test.shift)
		q.claudeLane("cl-weekly", claudeGeneration, 0, map[string][2]float64{"five_hour": {12, nowEpoch() + 3_600},
			"seven_day": {100, reset}})
		_, marker := q.claudeFailed("cl-weekly", claudeWeekly)
		if marker == nil || !near(marker.Value("until"), max(reset, *stated)) || marker.Value("cls") != Weekly ||
			structuredState(marker) != "read" {
			t.Errorf("%s: %v", test.name, marker)
		}
	}
}

// A weekly message beside a record that shows only the short window spent: the message's own weekly limit stays (held
// until cleared: it states no reset), never only until the short window's reset.
func TestClaudesRecordOfAnotherWindowKeepsTheMessagesOwnLimit(t *testing.T) {
	q := newQuotaFixture(t)
	q.claudeLane("cl-other", claudeGeneration, 0, map[string][2]float64{"five_hour": {100, nowEpoch() + 3_600},
		"seven_day": {80, nowEpoch() + 86_400}})
	text, marker := q.claudeFailed("cl-other", "⎿ You've hit your weekly limit")
	if marker == nil || marker.Value("until") != nil || !hasClass(marker, Window) || !hasClass(marker, Weekly) ||
		!strings.Contains(text, "until it is cleared") {
		t.Fatalf("%q %v", text, marker)
	}
}

// A stale or missing record leaves the message to the templates (Claude's short window: held until cleared), the
// marker naming why: a record of another start of the lane, one showing no spent window, one whose spent window is
// already reset, one dated after now, no record at all.
func TestAStaleOrMissingClaudeRecordFallsBackToTheTemplates(t *testing.T) {
	for _, test := range []struct {
		name, generation, why string
		recorded              float64
		windows               map[string][2]float64
	}{
		{"another start", "g-old", "no status line record", 0,
			map[string][2]float64{"five_hour": {100, nowEpoch() + 3_600}}},
		{"no spent window", claudeGeneration, "shows no spent window: five_hour 97%, seven_day 41.2%", 0,
			map[string][2]float64{"five_hour": {97, nowEpoch() + 3_600}, "seven_day": {41.2, nowEpoch() + 86_400}}},
		{"already reset", claudeGeneration, "five_hour 100% (already reset)", nowEpoch() - 6*3_600,
			map[string][2]float64{"five_hour": {100, nowEpoch() - 3_600}}},
		{"dated after now", claudeGeneration, "dated after now (stale)", nowEpoch() + 3_600,
			map[string][2]float64{"five_hour": {100, nowEpoch() + 2*3_600}}},
		{"no window", claudeGeneration, "names no rate-limit window", 0, map[string][2]float64{}},
	} {
		q := newQuotaFixture(t)
		q.claudeLane("cl-stale", test.generation, test.recorded, test.windows)
		if test.generation != claudeGeneration { // a record an earlier start of the lane wrote
			data := q.base + "/lane/cl-stale/.meta/rate-limits.json"
			if _, err := os.Stat(data); err == nil {
				t.Fatalf("%s: the helper recorded for another generation", test.name)
			}
			record := map[string]any{"v": 1, "generation": test.generation, "at": nowEpoch(),
				"five_hour": map[string]any{"used_percentage": 100, "resets_at": nowEpoch() + 3_600}}
			writeJSONFile(t, data, record)
			test.why = "of another start of this lane (stale)"
		}
		text, marker := q.claudeFailed("cl-stale", claudeShort)
		why := jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why"))
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != "missing" ||
			!strings.Contains(why, test.why) || !strings.Contains(text, "until it is cleared") || hasClass(marker, SourceHold) {
			t.Errorf("%s: %q %v", test.name, text, marker)
		}
	}
	q := newQuotaFixture(t) // no record: the weekly message's stated reset, as before
	q.record("cl-none", map[string]any{"kind": "claude", "backend": "herdr", "model": claudeModel,
		"generation": claudeGeneration})
	stated := StatedReset("claude", Screen, Weekly, claudeWeekly, nowEpoch())
	_, marker := q.claudeFailed("cl-none", claudeWeekly)
	if marker == nil || stated == nil || !near(marker.Value("until"), *stated) || structuredState(marker) != "missing" {
		t.Errorf("no record: %v", marker)
	}
}

// A spent window whose reset lies beyond its own length from when it was recorded contradicts the record: held until
// cleared, loudly (the source's own hold), as Codex's and agy's inconsistent sources.
func TestAnInconsistentClaudeRecordHoldsUntilCleared(t *testing.T) {
	q := newQuotaFixture(t)
	q.claudeLane("cl-far", claudeGeneration, 0, map[string][2]float64{"five_hour": {100, nowEpoch() + 9*3_600}})
	text, marker := q.claudeFailed("cl-far", claudeShort)
	if marker == nil || marker.Value("until") != nil || structuredState(marker) != "closed" ||
		!hasClass(marker, SourceHold) || !strings.Contains(text, "until it is cleared") {
		t.Fatalf("%q %v", text, marker)
	}
}

// A Claude lane on another machine is read there, by its forwarded wait: here its record is never read.
func TestARemoteClaudeLanesRecordIsNotReadHere(t *testing.T) {
	q := newQuotaFixture(t)
	q.claudeLane("cl-away", claudeGeneration, 0, map[string][2]float64{"five_hour": {100, nowEpoch() + 3_600}})
	q.record("cl-away", map[string]any{"kind": "claude", "backend": "herdr", "model": claudeModel,
		"generation": claudeGeneration, "machine": "elsewhere"})
	_, marker := q.claudeFailed("cl-away", claudeShort)
	if marker == nil || marker.Value("until") != nil || structuredState(marker) != "missing" {
		t.Fatalf("%v", marker)
	}
}

// The five_hour window spent with a valid reset beside a seven_day window that cannot be read (no, a null or a textual
// resets_at or used_percentage; no object) voids the record, or one spent without a reset holds it: never only until
// the five_hour's reset (#529 review B1, as Codex's and agy's; #609 review). The helper records every present window,
// with its numeric fields only, so the reader sees it.
func TestClaudesSpentWindowBesideAnUntrustedOneNeverHoldsOnlyUntilItsReset(t *testing.T) {
	soon, later := math.Round(nowEpoch()+2*3_600), math.Round(nowEpoch()+5*86_400)
	for _, test := range []struct {
		name, state, why string
		weekly           any
	}{
		{"spent, no resets_at", "closed", "seven_day is spent but states no reset", map[string]any{"used_percentage": 100}},
		{"spent, null resets_at", "closed", "seven_day is spent but states no reset",
			map[string]any{"used_percentage": 100, "resets_at": nil}},
		{"spent, textual resets_at", "closed", "seven_day is spent but states no reset",
			map[string]any{"used_percentage": 100, "resets_at": "Friday"}},
		{"spent, zero resets_at", "closed", "seven_day is spent but states no reset",
			map[string]any{"used_percentage": 100, "resets_at": 0}},
		{"textual used_percentage", "missing", "seven_day has no numeric used_percentage and resets_at",
			map[string]any{"used_percentage": "100", "resets_at": later}},
		{"null used_percentage", "missing", "seven_day has no numeric used_percentage and resets_at",
			map[string]any{"used_percentage": nil, "resets_at": later}},
		{"no used_percentage", "missing", "seven_day has no numeric used_percentage and resets_at",
			map[string]any{"resets_at": later}},
		{"no object", "missing", "seven_day has no numeric used_percentage and resets_at", []any{100, later}},
		{"inconsistent", "closed", "seven_day states a reset beyond its own window",
			map[string]any{"used_percentage": 100, "resets_at": nowEpoch() + 30*86_400}},
	} {
		q := newQuotaFixture(t)
		q.claudeLaneRaw("cl-mixed", claudeGeneration, 0, map[string]any{
			"five_hour": map[string]any{"used_percentage": 100, "resets_at": soon}, "seven_day": test.weekly})
		text, marker := q.claudeFailed("cl-mixed", claudeShort)
		why := jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why"))
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != test.state ||
			!strings.Contains(why, test.why) || !strings.Contains(text, "marker set until cleared") {
			t.Errorf("%s: %q %v", test.name, text, marker)
		}
	}
	// An unreadable five_hour (read first) beside a seven_day that holds: the hold (Closed, source-hold) wins over the
	// void (Missing), whichever window comes first.
	for _, test := range []struct {
		name, why string
		weekly    any
	}{
		{"spent without reset", "seven_day is spent but states no reset", map[string]any{"used_percentage": 100}},
		{"inconsistent", "seven_day states a reset beyond its own window",
			map[string]any{"used_percentage": 100, "resets_at": nowEpoch() + 30*86_400}},
	} {
		q := newQuotaFixture(t)
		q.claudeLaneRaw("cl-both-bad", claudeGeneration, 0, map[string]any{"five_hour": map[string]any{},
			"seven_day": test.weekly})
		text, marker := q.claudeFailed("cl-both-bad", claudeShort)
		why := jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why"))
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != "closed" ||
			!hasClass(marker, SourceHold) || !strings.Contains(why, test.why) {
			t.Errorf("unreadable five_hour, %s: %q %v", test.name, text, marker)
		}
	}
	q := newQuotaFixture(t) // a null window is no window: the spent five_hour alone holds, until its reset
	q.claudeLaneRaw("cl-null", claudeGeneration, 0, map[string]any{
		"five_hour": map[string]any{"used_percentage": 100, "resets_at": soon}, "seven_day": nil})
	if _, marker := q.claudeFailed("cl-null", claudeShort); marker == nil || !near(marker.Value("until"), soon) {
		t.Errorf("a null seven_day: %v", marker)
	}
}
