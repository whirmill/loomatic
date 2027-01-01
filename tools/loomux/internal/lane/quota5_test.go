package lane

// Structured quota sources, review round 1 of PR #529: a spent limit read beside one that cannot be trusted never
// holds only until the earlier reset (B1), a hold a source's read set is lifted only by a newer read of that source
// (B2), a hanging agy is killed with its children at the timeout (S1), a group's hold is shared with its routes (S2),
// and the edges of reading a model's group and a session file.

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func bucketOf(groups []any, id string) map[string]any {
	for _, group := range groups {
		for _, item := range group.(map[string]any)["buckets"].([]any) {
			if bucket := item.(map[string]any); bucket["id"] == id {
				return bucket
			}
		}
	}
	panic("no bucket " + id)
}

func reverseBuckets(groups []any) {
	for _, group := range groups {
		buckets := group.(map[string]any)["buckets"].([]any)
		for left, right := 0, len(buckets)-1; left < right; left, right = left+1, right-1 {
			buckets[left], buckets[right] = buckets[right], buckets[left]
		}
	}
}

func groupNamed(groups []any, name string) map[string]any {
	for _, group := range groups {
		if group.(map[string]any)["name"] == name {
			return group.(map[string]any)
		}
	}
	panic("no group " + name)
}

func hasClass(marker *jsonvalue.Object, class string) bool {
	for _, limit := range limitsOf(marker) {
		if limit.Value("cls") == class {
			return true
		}
	}
	return false
}

// Codex's primary window spent with a valid reset beside a secondary (weekly) window that is spent with a reset beyond
// its window (inconsistent) or that cannot be read: never held only until the primary's reset.
func TestCodexsSpentWindowBesideAnUntrustedOneNeverHoldsOnlyUntilItsReset(t *testing.T) {
	for _, test := range []struct {
		name, state, why string
		secondary        func(window map[string]any)
	}{
		{"inconsistent secondary", "closed", "its secondary window states a reset beyond its own 10080-min window",
			func(window map[string]any) { window["resets_at"] = window["resets_at"].(float64) + 20*86_400 }},
		{"malformed secondary", "missing", "its rate_limits secondary has no used_percent, window_minutes and resets_at",
			func(window map[string]any) { window["resets_at"] = nil }},
	} {
		s := newSourceFixture(t)
		s.codexLane("cx-mixed", "codex-team-unspent.jsonl", 0, func(limits map[string]any) {
			limits["primary"].(map[string]any)["used_percent"] = 100.0
			limits["secondary"].(map[string]any)["used_percent"] = 100.0
			test.secondary(limits["secondary"].(map[string]any))
		})
		text, _ := QuotaOnFailure("cx-mixed", quotaCodex, "wait")
		marker := ActiveMarker("codex", codexModel, nil)
		if marker == nil || marker.Value("until") != nil || structuredState(marker) != test.state ||
			!strings.Contains(jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")), test.why) ||
			!strings.Contains(text, "marker set until cleared") {
			t.Errorf("%s: %q %v", test.name, text, marker)
		}
	}
}

// agy's Gemini buckets, in either order: one spent with a valid reset beside one spent without a reset or with one
// beyond its window holds until cleared, never until the valid one's reset; two valid ones hold until the later.
func TestAgysSpentBucketBesideAnUntrustedOneHoldsUntilClearedInEitherOrder(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	far := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	for _, reversed := range []bool{false, true} {
		for _, test := range []struct {
			name, why string
			edit      func(groups []any)
		}{
			{"5h valid, weekly without a reset", "its spent bucket gemini-weekly states no reset in a known window",
				func(groups []any) {
					bucketOf(groups, "gemini-5h")["remaining_fraction"] = 0
					bucketOf(groups, "gemini-weekly")["remaining_fraction"] = 0
					bucketOf(groups, "gemini-weekly")["reset_time"] = nil
				}},
			{"weekly valid, 5h beyond its window", "its spent bucket gemini-5h states a reset beyond its own 5h window",
				func(groups []any) {
					bucketOf(groups, "gemini-5h")["remaining_fraction"] = 0
					bucketOf(groups, "gemini-weekly")["remaining_fraction"] = 0
					bucketOf(groups, "gemini-5h")["reset_time"] = far
				}},
		} {
			s := newSourceFixture(t)
			s.agyEdit = func(groups []any) {
				test.edit(groups)
				if reversed {
					reverseBuckets(groups)
				}
			}
			s.agyUsage(nil, "")
			text, marker := s.agyFailed(agyNeon)
			if marker == nil || marker.Value("until") != nil || structuredState(marker) != "closed" ||
				!hasClass(marker, SourceHold) || !strings.Contains(jsonvalue.Str(marker.Value("how")), test.why) {
				t.Errorf("%s (reversed %v): %q %v", test.name, reversed, text, marker)
			}
		}
		s := newSourceFixture(t)
		s.agyEdit = func(groups []any) {
			if reversed {
				reverseBuckets(groups)
			}
		}
		fiveHours, weekly := s.agyUsage(map[string]float64{"gemini-5h": 0, "gemini-weekly": 0}, "")
		_, marker := s.agyFailed(agyNeon)
		if marker == nil || len(limitsOf(marker)) != 2 || !near(marker.Value("until"), weekly) ||
			!near(limitsOf(marker)[0].Value("until"), fiveHours) && !near(limitsOf(marker)[1].Value("until"), fiveHours) {
			t.Errorf("two valid (reversed %v): %v", reversed, marker)
		}
	}
}

// A hold until cleared a source's read set has its own class: a later failure whose source cannot be read (step 1's
// template reset) or a short window's reset never lifts it; a newer read of the same source stating a reset does.
func TestASourceHoldIsLiftedOnlyByANewerReadOfItsSource(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	s.agyUsage(nil, "") // nothing spent: inconsistent with the message
	if _, marker := s.agyFailed(agyNeon); marker == nil || marker.Value("until") != nil || !hasClass(marker, SourceHold) ||
		hasClass(marker, Window) {
		t.Fatal("first", marker)
	}
	s.agyUsage(nil, "usage") // its source unreadable: the template's 5h34m51s
	if text, marker := s.agyFailed(agyNeon); marker == nil || marker.Value("until") != nil || !hasClass(marker, SourceHold) ||
		!hasClass(marker, Window) || !strings.Contains(text, "marker set until cleared") {
		t.Fatal("after a template fallback", text, marker)
	}
	short := float64(time.Now().Unix()) + 3_600
	if marker, _, err := WriteLimit("agy", agyNeon, Window, &short, "a short window's reset", ""); err != nil ||
		marker.Value("until") != nil || !hasClass(marker, SourceHold) {
		t.Fatal("after a short window", marker, err)
	}
	s.agyUsage(map[string]float64{"gemini-5h": 0}, "") // a newer read states its reset
	if _, marker := s.agyFailed(agyNeon); marker == nil || marker.Value("until") == nil || hasClass(marker, SourceHold) {
		t.Fatal("after a newer read", marker)
	}
	if HoldText(ActiveMarker("agy", agyNeon, nil)) == "" {
		t.Error("no hold text")
	}
}

// A hold Codex's rate_limits set for its weekly window (beyond its window) stays when a message's short window
// states a reset.
func TestACodexWeeklySourceHoldStaysPastAShortWindowsReset(t *testing.T) {
	s := newSourceFixture(t)
	s.codexLane("cx-weekly", "codex-team-unspent.jsonl", 0, func(limits map[string]any) {
		limits["secondary"].(map[string]any)["used_percent"] = 100.0
		limits["secondary"].(map[string]any)["resets_at"] = limits["secondary"].(map[string]any)["resets_at"].(float64) + 20*86_400
	})
	QuotaOnFailure("cx-weekly", quotaCodex, "wait")
	short := float64(time.Now().Unix()) + 5*3_600
	marker, _, err := WriteLimit("codex", codexModel, Window, &short, "a short window's reset", "")
	if err != nil || marker.Value("until") != nil || !hasClass(marker, SourceHold) {
		t.Fatal(marker, err)
	}
}

const sharedTable = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"claude-opus-5-5-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n\n" +
	"[roles.ops]\nclass = \"read\"\nkind = \"agy\"\nmodel = \"gemini-4-carbon-high\"\n"

func writeSharedTable(t *testing.T) {
	t.Helper()
	os.MkdirAll(filepath.Dir(TablePath()), 0o755)
	os.WriteFile(TablePath(), []byte(sharedTable), 0o600)
	if _, err := LoadTable(TablePath()); err != nil {
		t.Fatal(err)
	}
}

// A group's hold until cleared is shared with the routes its group lists, like its resets; a Pi Gemini route on the
// same subscription is never marked (it counts apart, the owner, #480), nor the other group's agy route.
func TestAGroupsHoldIsSharedWithItsRoutesButNeverAPiRoute(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	for _, test := range []struct {
		name      string
		remaining map[string]float64
		held      bool
	}{{"a hold until cleared", nil, true}, {"a spent bucket", map[string]float64{"gemini-5h": 0}, false}} {
		s := newSourceFixture(t)
		writeSharedTable(t)
		s.agyUsage(test.remaining, "")
		text, marker := s.agyFailed(agyNeon)
		shared := ActiveMarker("agy", "gemini-4-carbon-high", nil)
		if marker == nil || shared == nil || (shared.Value("until") == nil) != test.held ||
			hasClass(shared, SourceHold) != test.held || shared.Value("shared_from") != "agy/gemini-4-neon-high" ||
			!strings.Contains(text, "the same marker is set on agy/gemini-4-carbon-high.") {
			t.Errorf("%s: %q %v %v", test.name, text, marker, shared)
		}
		if other := ActiveMarker("pi", "google-ai-ultra/gemini-4-neon", nil); other != nil {
			t.Errorf("%s: the Pi Gemini route is marked: %v", test.name, other)
		}
		if other := ActiveMarker("agy", "claude-opus-5-5-high", nil); other != nil {
			t.Errorf("%s: the other group's route is marked: %v", test.name, other)
		}
	}
}

// A model two groups list belongs to no group: the message decides (step 1's template).
func TestAModelTwoGroupsListIsInNoGroup(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	s.agyEdit = func(groups []any) {
		group := groupNamed(groups, "Claude and GPT models")
		group["description"] = group["description"].(string) + ", Gemini Neon"
	}
	s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	soon := float64(time.Now().Unix())
	_, marker := s.agyFailed(agyNeon)
	if marker == nil || !near(marker.Value("until"), soon+20_091) || structuredState(marker) != "missing" ||
		!strings.Contains(jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")), "2 groups of agy usage list") {
		t.Fatal(marker)
	}
}

// Only an effort is dropped from `agy models`' name: "Orchestrator (Neon)" is that name in full, so a group listing a
// bare "Orchestrator" does not take it.
func TestOnlyAnEffortIsDroppedFromAnAgyModelsName(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	s.agyEdit = func(groups []any) {
		group := groupNamed(groups, "Claude and GPT models")
		group["description"] = group["description"].(string) + ", Orchestrator"
	}
	fiveHours, _ := s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	_, marker := s.agyFailed("gemini-pro-orchestrator-neon")
	if marker == nil || !near(marker.Value("until"), fiveHours) || structuredState(marker) != "read" {
		t.Fatal(marker)
	}
}

// An agy that hangs with a child keeping its output (`sleep | cat`) is killed with its process group at the timeout and
// not waited for: the failure falls back to its message at once.
func TestAHangingAgyIsKilledWithItsChildrenAtTheTimeout(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child, a child of its own kept")
	s := newSourceFixture(t)
	writeScript(t, filepath.Join(s.agyBin, "agy"), "#!/bin/sh\nsleep 30 | cat\n")
	t.Setenv(agyBinEnv, s.agyBin)
	former := sourceTimeout
	sourceTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sourceTimeout = former })
	began := time.Now()
	_, marker := s.agyFailed(agyNeon)
	if took := time.Since(began); took > 3*time.Second || // past WaitDelay's 5 s too: the group is killed (round 2, N1) marker == nil || structuredState(marker) != "missing" ||
		!strings.Contains(jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")), "timed out") {
		t.Fatal(took, marker)
	}
}

// A session file is Codex's own only from its session_meta: an empty one is none; and only its token_count events
// carry its rate_limits (another line's are not read).
func TestCodexsRateLimitsAreReadOnlyFromItsOwnTokenCounts(t *testing.T) {
	s := newSourceFixture(t)
	s.codexLane("cx-empty", "codex-no-rate-limits.jsonl", 0, nil)
	found, _ := filepath.Glob(s.codexHome + "/sessions/*/*/*/*.jsonl")
	os.WriteFile(found[0], nil, 0o600)
	QuotaOnFailure("cx-empty", quotaCodex, "wait")
	if marker := ActiveMarker("codex", codexModel, nil); marker == nil || structuredState(marker) != "missing" ||
		!strings.Contains(jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")), "does not begin with its session's session_meta") {
		t.Error("empty:", marker)
	}
	s = newSourceFixture(t)
	s.codexLane("cx-other", "codex-no-rate-limits.jsonl", 0, nil)
	found, _ = filepath.Glob(s.codexHome + "/sessions/*/*/*/*.jsonl")
	data, _ := os.ReadFile(found[0])
	reset := time.Now().Unix() + 3_600
	line := `{"timestamp":"2026-12-23T13:56:17.259Z","type":"response_item","payload":{"type":"message","rate_limits":` +
		`{"primary":{"used_percent":100.0,"window_minutes":300,"resets_at":` + jsonvalue.FormatG(float64(reset)) + `}}}}`
	os.WriteFile(found[0], append(data, []byte(line+"\n")...), 0o600)
	QuotaOnFailure("cx-other", quotaCodex, "wait")
	if marker := ActiveMarker("codex", codexModel, nil); marker == nil || structuredState(marker) != "missing" ||
		!strings.Contains(jsonvalue.Str(jsonvalue.Get(marker.Value("structured"), "why")), "records no rate_limits") {
		t.Error("another line's:", marker)
	}
}

// Round 2 of the review (S1): a hold set from a newer Codex snapshot is not lifted by a later read of an older one (another
// lane's session on the same route, read after it): what lifts a hold is when its snapshot was recorded, not when lane
// read it; a newer snapshot stating a reset does lift it.
func TestAnOlderCodexSnapshotReadLaterNeverLiftsANewerSourceHold(t *testing.T) {
	inconsistent := func(limits map[string]any) { // secondary spent with a reset beyond its window: a hold
		limits["secondary"].(map[string]any)["used_percent"] = 100.0
		limits["secondary"].(map[string]any)["resets_at"] = limits["secondary"].(map[string]any)["resets_at"].(float64) + 20*86_400
	}
	s := newSourceFixture(t)
	s.codexID = "01a20000-0000-7000-8000-000000000001"
	s.codexLane("cx-new", "codex-team-unspent.jsonl", 0, inconsistent) // its snapshot of 2026-12-23
	QuotaOnFailure("cx-new", quotaCodex, "wait")
	s.codexID = "01a20000-0000-7000-8000-000000000002"
	s.codexLane("cx-old", "codex-free-spent.jsonl", 0, nil) // its snapshot of 2026-12-12, read later
	QuotaOnFailure("cx-old", quotaCodex, "wait")
	marker := ActiveMarker("codex", codexModel, nil)
	if marker == nil || marker.Value("until") != nil || !hasClass(marker, SourceHold) || !hasClass(marker, Monthly) {
		t.Fatal("the older snapshot lifted the hold:", marker)
	}
	os.RemoveAll(QuotaDir())
	s = newSourceFixture(t)
	s.codexID = "01a20000-0000-7000-8000-000000000003"
	s.codexLane("cx-old2", "codex-free-spent.jsonl", 30*86_400, nil) // 2026-12-12's, its reset beyond its window: a hold
	QuotaOnFailure("cx-old2", quotaCodex, "wait")
	if held := ActiveMarker("codex", codexModel, nil); held == nil || !hasClass(held, SourceHold) {
		t.Fatal("no hold", held)
	}
	s.codexID = "01a20000-0000-7000-8000-000000000004"
	newer := s.codexLane("cx-new2", "codex-team-unspent.jsonl", 0, func(limits map[string]any) {
		limits["primary"].(map[string]any)["used_percent"] = 100.0
	})
	QuotaOnFailure("cx-new2", quotaCodex, "wait")
	if lifted := ActiveMarker("codex", codexModel, nil); lifted == nil || hasClass(lifted, SourceHold) ||
		!near(lifted.Value("until"), newer["primary"]) {
		t.Fatal("a newer snapshot did not lift the hold:", lifted)
	}
}

// Round 2 of the review (N2): a forwarded marker merged here (applyQuota): a source hold here survives a forwarded read
// of the same source observed earlier, a forwarded hold survives a read here, and a later-observed read lifts a hold.
func TestAForwardedSourceReadLiftsAHoldOnlyWhenObservedLater(t *testing.T) {
	const key = "agy/" + agyNeon
	at := float64(time.Now().Unix())
	hold := func(observed float64) *jsonvalue.Object {
		return jsonvalue.NewObject("key", key, "kind", "agy", "model", agyNeon, "until", nil, "how", "held", "set", at,
			"limits", []any{jsonvalue.NewObject("cls", SourceHold, "until", nil, "how", "held until cleared: agy usage --json: x",
				"set", at, "source", "agy usage --json", "observed", observed)})
	}
	read := func(observed, until float64) *jsonvalue.Object {
		return jsonvalue.NewObject("key", key, "kind", "agy", "model", agyNeon, "until", until, "how", "read", "set", at,
			"limits", []any{jsonvalue.NewObject("cls", Window, "until", until, "how", "the reset agy usage --json states: y",
				"set", at, "source", "agy usage --json", "observed", observed)})
	}
	for _, test := range []struct {
		name          string
		here, forward *jsonvalue.Object
		held          bool
	}{
		{"an earlier forwarded read", hold(at), read(at-100, at+3_600), true},
		{"a forwarded hold onto a read here", read(at, at+3_600), hold(at - 100), true},
		{"a later forwarded read", hold(at - 100), read(at, at+3_600), false},
		{"a forwarded read without observed", hold(at - 100), read(at, at+3_600).Set("limits", []any{
			jsonvalue.NewObject("cls", Window, "until", at+3_600, "how", "y", "set", at+50, "source", "agy usage --json")}), true},
	} {
		newQuotaFixture(t)
		os.MkdirAll(QuotaDir(), 0o700)
		writeJSON(MarkerPath(key), test.here)
		applyQuota(jsonvalue.NewObject("quota", []any{test.forward}))
		marker := ActiveMarker("agy", agyNeon, nil)
		if marker == nil || (marker.Value("until") == nil) != test.held || hasClass(marker, SourceHold) != test.held {
			t.Errorf("%s: %v", test.name, marker)
		}
		if !test.held && math.Abs(floatOf(marker.Value("until"))-(at+3_600)) > 1 {
			t.Errorf("%s: until %v", test.name, marker.Value("until"))
		}
	}
}
