package lane

// tools/mux/tests/lane/test_lane_quota.py: quota markers' correctness (#221): each harness's detector on its
// sample, a lane's prose setting none (and the known residual), the reset parsing, the hold per class, `lane quota`.

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	quotaAgy        = "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 34h46m5s."
	quotaOpenRouter = `Error: 402: {"message":"This request requires more credits, or fewer max_tokens. You requested up ` +
		`to 887258 tokens, but can only afford 883150. ...`
	quotaUltra = "Error: 429 You've reached your monthly Google AI Ultra allowance in third-party apps. ..."
	quotaCodex = "■ You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits"
)

var (
	quotaClaude = []string{"⎿ You've hit your limit", "⎿ You've hit your usage limit", "⎿ Usage limit reached"}
	quotaReply  = []string{"I checked the quota handling: the individual quota reached its limit in the",
		"Individual quota reached is the banner agy shows.", "The usage limit docs say 5 requests per second",
		"Processed 402 files; insufficient coverage noted."}
)

type quotaFixture struct {
	t    *testing.T
	base string
}

func newQuotaFixture(t *testing.T) *quotaFixture {
	inOSLayer(t)
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	t.Setenv("XDG_CONFIG_HOME", base+"/config")
	unsetenv(t, "LANE_QUOTA_HOURS")
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	return &quotaFixture{t, base}
}

func (q *quotaFixture) record(lane string, fields map[string]any) {
	record := map[string]any{"pane_id": "w1:p2", "cwd": "/w/tree"}
	for key, value := range fields {
		record[key] = value
	}
	path := q.base + "/lane/" + lane + "/.meta/lane.json"
	os.MkdirAll(filepath.Dir(path), 0o755)
	writeJSONFile(q.t, path, record)
}

// failed is a lane of this kind on this backend failed on line: the outcome text and its route's marker.
func (q *quotaFixture) failed(kind, backend, line, model string) (string, *jsonvalue.Object) {
	lane := "lane-" + kind + "-" + backend
	fields := map[string]any{"kind": kind, "backend": backend, "model": nil}
	if model != "" {
		fields["model"] = model
	}
	q.record(lane, fields)
	text, _ := QuotaOnFailure(lane, line, "wait")
	return text, ActiveMarker(kind, model, nil)
}

func TestEveryDetectorRowMatchesItsRealSample(t *testing.T) {
	q := newQuotaFixture(t)
	rows := [][6]string{{"agy", "herdr", quotaAgy, "screen", "window", "Antigravity individual quota"},
		{"agy", "rex", quotaAgy, "screen", "window", "Antigravity individual quota"},
		{"pi", "rex", quotaOpenRouter, "structured", "credit", "out of credits (402)"},
		{"pi", "rex", "402 Insufficient credits", "structured", "credit", "out of credits (402)"},
		{"pi", "rex", quotaUltra, "structured", "monthly", "Google AI Ultra allowance"},
		{"codex", "herdr", quotaCodex, "screen", "window", "Codex usage limit"}}
	for _, line := range quotaClaude {
		rows = append(rows, [6]string{"claude", "herdr", line, "screen", "window", "Claude usage limit"})
	}
	for _, row := range rows {
		found, _ := filepath.Glob(q.base + "/lane/.quota/*.json")
		for _, path := range found {
			os.Remove(path)
		}
		text, marker := q.failed(row[0], row[1], row[2], "m-1")
		if marker == nil || marker.Value("origin") != row[3] || marker.Value("cls") != row[4] || marker.Value("line") != row[2] ||
			!strings.Contains(text, "reports "+row[5]+"; marker set until") {
			t.Errorf("%v: %q %v", row[:3], text, marker)
		}
	}
}

func TestABannerCountsOnlyForItsOwnHarnessAndSource(t *testing.T) {
	q := newQuotaFixture(t)
	cases := [][3]string{{"claude", "herdr", quotaAgy}, {"codex", "rex", quotaAgy}, {"agy", "herdr", quotaCodex}, {"pi", "rex", quotaAgy},
		{"agy", "herdr", strings.TrimPrefix(quotaAgy, "⚠ ")}, {"codex", "herdr", strings.TrimPrefix(quotaCodex, "■ ")},
		{"claude", "rex", quotaOpenRouter}, {"pi", "herdr", quotaOpenRouter}, {"pi", "rex", "Processed 402 files"}}
	for _, line := range quotaReply {
		cases = append(cases, [3]string{"agy", "herdr", line})
	}
	for _, test := range cases {
		if text, marker := q.failed(test[0], test[1], test[2], "m-1"); text != "" || marker != nil {
			t.Errorf("%v: %q %v", test, text, marker)
		}
	}
	if len(Markers()) != 0 {
		t.Error(Markers())
	}
}

// agy's reset is Go's duration format in its banner's template (#510 round 3): hours, minutes and seconds in that order,
// minutes and seconds below 60 under a larger unit; any other spelling states no reset.
func TestAgysResetIsGosDurationInItsTemplate(t *testing.T) {
	for _, test := range []struct {
		reset   string
		seconds float64
	}{{"34h46m5s", 34*3600 + 46*60 + 5}, {"58h18m25s", 58*3600 + 18*60 + 25}, {"5h34m51s", 5*3600 + 34*60 + 51},
		{"34m51s", 34*60 + 51}, {"51s", 51}, {"5h0m0s", 5 * 3600}, {"0s", 0}, {"167h59m59s", 7*86_400 - 1}} {
		if got := StatedReset("agy", Screen, Window, agyBanner2(test.reset), 0); got == nil || *got != test.seconds {
			t.Errorf("%q: %v", test.reset, got)
		}
	}
	if got := StatedReset("agy", Screen, Window, quotaAgy, 0); got == nil || *got != 34*3600+46*60+5 {
		t.Errorf("the recorded banner: %v", got)
	}
	for _, reset := range []string{"5h 18m", "12d 4h", "2d3h", "45 s", "3 hours", "5h60m0s", "5h0m60s", "34m60s", "168h0m1s"} {
		if got := StatedReset("agy", Screen, Window, agyBanner2(reset), 0); got != nil {
			t.Errorf("%q: %v", reset, *got)
		}
	}
	for _, text := range []string{"Resets in 58h18m25s.", "(resets in 12d 4h)", "resets in 45s", "Try again in ~42 min.", "no time here"} {
		if got := StatedReset("agy", Screen, Window, text, 0); got != nil {
			t.Errorf("%q: %v", text, *got)
		}
	}
}

// A stated reset is held exactly within its limit's horizon (no 35-day cut: it made a route eligible early), at least
// 5 min (#480); one beyond the horizon is unknown, held until cleared, never clamped (#510 round 3).
func TestAStatedResetIsHeldExactlyNeverCutShort(t *testing.T) {
	now := 1_000_000.0
	check := func(text string, until float64, how string) {
		got, why := Expiry("agy", Screen, text, now, "window")
		if got == nil || *got != until || (how != "" && why != how) {
			t.Errorf("%q: %v %q", text, got, why)
		}
	}
	check(quotaAgy, now+125_165, "reset time given")
	check(agyBanner2("58h18m25s"), now+209_905, "")
	check(agyBanner2("167h59m59s"), now+7*86_400-1, "reset time given")
	check(agyBanner2("1m0s"), now+300, "reset time given (in 60 s), held the 5 min minimum")
	if got, why := Expiry("agy", Screen, agyBanner2("168h0m1s"), now, "window"); got != nil ||
		why != "no reset time given: window, held until cleared" {
		t.Errorf("beyond its horizon: %v %q", got, why)
	}
}

// Without a stated reset every class holds until cleared, LANE_QUOTA_HOURS or not (#480: fail closed; the floor is
// never shorter than the old 24 h): only a newer message of the same limit that states its reset replaces that hold
// (MergeMarker), or the owner (`lane quota clear`, `lane quota mark --until`).
func TestWithoutAResetEveryClassHoldsUntilCleared(t *testing.T) {
	q := newQuotaFixture(t)
	later := float64(time.Now().Unix()) + 400*86_400
	for _, test := range []struct{ kind, backend, line, model, class string }{{"codex", "herdr", quotaCodex, "m-1", "window"},
		{"pi", "rex", quotaUltra, "m-1", "monthly"}, {"pi", "rex", quotaOpenRouter, "openrouter/google/gemini-4-neon", "credit"}} {
		for _, hours := range []string{"", "3"} {
			unsetenv(t, "LANE_QUOTA_HOURS")
			if hours != "" {
				t.Setenv("LANE_QUOTA_HOURS", hours)
			}
			os.RemoveAll(QuotaDir())
			_, marker := q.failed(test.kind, test.backend, test.line, test.model)
			if marker == nil || marker.Value("until") != nil || marker.Value("how") != "no reset time given: "+test.class+", held until cleared" ||
				ActiveMarker(test.kind, test.model, &later) == nil {
				t.Errorf("%s %s (LANE_QUOTA_HOURS %q): %v", test.kind, test.class, hours, marker)
			}
		}
	}
}

func (q *quotaFixture) listing() string {
	var out bytes.Buffer
	saved := stdout
	stdout = &out
	defer func() { stdout = saved }()
	QuotaMain(QuotaArgs{Action: "list"})
	return out.String()
}

func TestAScreenBannerSetsItsMarkerWithItsSourceAndExactLine(t *testing.T) {
	q := newQuotaFixture(t)
	q.record("rev-g", map[string]any{"kind": "agy", "model": "gemini-4-neon-high", "backend": "herdr", "role": "review"})
	text, fields := QuotaOnFailure("rev-g", quotaAgy, "watch")
	marker := ActiveMarker("agy", "gemini-4-neon-high", nil)
	quota, _ := fields.Value("quota").(*jsonvalue.Object)
	if marker == nil || marker.Value("origin") != "screen" || marker.Value("cls") != "window" || marker.Value("source") != "watch" ||
		marker.Value("line") != quotaAgy || math.Abs(floatOf(marker.Value("until"))-(float64(time.Now().Unix())+125_165)) > 60 ||
		!strings.Contains(text, "QUOTA: agy/gemini-4-neon-high reports Antigravity individual quota; marker set until") ||
		!strings.Contains(text, "(reset time given, from its screen error)") || quota.Value("class") != "window" ||
		quota.Value("origin") != "screen" {
		t.Fatalf("%q %v", text, marker)
	}
	listed := q.listing()
	if !strings.Contains(listed, "agy/gemini-4-neon-high  until") || !strings.Contains(listed,
		"set by watch on lane rev-g, from its screen error (window): reset time given") || !strings.Contains(listed, "  line: "+quotaAgy+"\n") {
		t.Fatal(listed)
	}
	q.record("rev-c", map[string]any{"kind": "codex", "backend": "rex"})
	QuotaOnFailure("rev-c", quotaCodex, "wait")
	if marker := ActiveMarker("codex", "", nil); marker == nil || marker.Value("line") != quotaCodex {
		t.Error(marker)
	}
}

func TestACreditMarkerHoldsUntilCleared(t *testing.T) {
	q := newQuotaFixture(t)
	q.record("rev-o", map[string]any{"kind": "pi", "model": "openrouter/google/gemini-4-neon", "backend": "rex", "role": "review"})
	text, fields := QuotaOnFailure("rev-o", quotaOpenRouter, "wait")
	later := float64(time.Now().Unix()) + 400*86_400
	marker := ActiveMarker("pi", "openrouter/google/gemini-4-neon", &later)
	if !strings.Contains(text, "QUOTA: pi/openrouter/google/gemini-4-neon reports out of credits (402); marker set until cleared (no "+
		"reset time given: credit, held until cleared, from its structured error)") || !strings.Contains(text,
		"skips that route in its role's chain until it is cleared") || fields.Value("quota").(*jsonvalue.Object).Value("until") != nil ||
		marker == nil || marker.Value("until") != nil || !strings.Contains(q.listing(), "pi/openrouter/google/gemini-4-neon  until cleared  set by wait") {
		t.Errorf("%q %v", text, marker)
	}
}

func TestAThrottleOrAnotherLanesTextSetsNone(t *testing.T) {
	q := newQuotaFixture(t)
	q.record("rev-t", map[string]any{"kind": "pi", "model": "google-ai-ultra/gemini-4-neon", "backend": "rex"})
	q.record("rev-k", map[string]any{"kind": "claude", "backend": "herdr"})
	for _, test := range [][2]string{{"rev-t", "429 Quota exceeded for quota metric 'requests' per minute"}, {"rev-k", quotaAgy},
		{"rev-k", "API Error: 529 Overloaded"}} {
		if text, fields := QuotaOnFailure(test[0], test[1], "wait"); text != "" || fields.Len() != 0 {
			t.Errorf("%v: %q %v", test, text, fields)
		}
	}
	if len(Markers()) != 0 {
		t.Error(Markers())
	}
}

// screenFailure is a Claude lane on Herdr settled on this screen: its harness error line, then its marker.
func (q *quotaFixture) screenFailure(lane string, lines []string) (string, *jsonvalue.Object) {
	q.record(lane, map[string]any{"kind": "claude", "backend": "herdr"})
	var collapsed []string
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			collapsed = append(collapsed, strings.Join(strings.Fields(line), " "))
		}
	}
	detail := HarnessError(collapsed)
	if detail == "" {
		q.t.Fatal(lines)
	}
	return QuotaOnFailure(lane, detail, "wait")
}

func TestAClaudeLanesProseOrToolOutputSetsNoMarker(t *testing.T) {
	q := newQuotaFixture(t)
	box := []string{"────────", "> ", "────────", "  ? for shortcuts"}
	for name, screen := range map[string][]string{
		"prose":       append([]string{"● The banner Claude Code shows reads:", "  You've hit your usage limit"}, box...),
		"tool output": append([]string{"● Bash(pytest -q tests/test_quota.py)", "  ⎿  collected 3 items", "     You've hit your limit · resets 3pm"}, box...),
		"test output": append([]string{"  ⎿  FAILED test_banner", "     Usage limit reached", "● Done."}, box[:3]...),
	} {
		if text, fields := q.screenFailure("lane-"+strings.ReplaceAll(name, " ", "-"), screen); text != "" || fields.Len() != 0 {
			t.Errorf("%s: %q", name, text)
		}
	}
	if len(Markers()) != 0 {
		t.Error(Markers())
	}
}

func TestKnownResidualAClaudeToolResultsFirstLineAfterItsGlyphSetsAMarker(t *testing.T) {
	q := newQuotaFixture(t)
	text, fields := q.screenFailure("lane-tool", []string{"● Bash(cat notes.txt)", "  ⎿  You've hit your usage limit", "● Done.",
		"────────", "> ", "────────"})
	if !strings.Contains(text, "QUOTA: claude reports Claude usage limit; marker set until") ||
		fields.Value("quota").(*jsonvalue.Object).Value("key") != "claude" ||
		ActiveMarker("claude", "", nil).Value("line") != "⎿ You've hit your usage limit" {
		t.Error(text)
	}
}

func TestAMarkerUntilThatIsNotFiniteIsNoMarker(t *testing.T) {
	newQuotaFixture(t)
	os.MkdirAll(QuotaDir(), 0o755)
	for _, test := range [][2]string{{"codex", "NaN"}, {"claude", "Infinity"}, {"agy", "-Infinity"}} {
		os.WriteFile(MarkerPath(test[0]), []byte(`{"key": "`+test[0]+`", "until": `+test[1]+`}`), 0o644)
	}
	if len(Markers()) != 0 || ActiveMarker("codex", "", nil) != nil {
		t.Error(Markers())
	}
}
