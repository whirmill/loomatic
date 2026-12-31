package lane

// #644, quota parity: a Pi lane's failure record (pi-loomatic-core's .meta/pi-failure.json) on both backends: Herdr
// reports it as the settled lane's failure (Look, WaitState, StartAgent) as Rex reports its root record; its typed
// class decides before Pi's wording (a throttle is never quota, a configuration refusal never a quota or a walk); its
// reset, or Pi's "Try again in ~N min.", sets the marker's expiry; a plan without the model holds that route alone.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// piFailureLane is a Pi lane's start record (generation g1) and its failure record here, in a temporary state home.
func piFailureLane(t *testing.T, lane, model string, failure map[string]any) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	writePiLane(t, lane, model)
	if pi := PiRouteOf(model); failure != nil && failure["route"] == nil && pi != nil {
		failure["route"] = pi.Provider + "/" + pi.Model // the lane's own route, as pi-loomatic-core writes it
	}
	writePiFailure(t, lane, failure)
}

func writePiLane(t *testing.T, lane, model string) {
	start := shared.LaneFile(lane, ".lane", nil)
	os.MkdirAll(filepath.Dir(start), 0o700)
	os.WriteFile(start, []byte(jsonvalue.Dump(jsonvalue.NewObject("name", lane, "kind", "pi", "model", model,
		"generation", "g1", "backend", "herdr"))), 0o600)
}

func writePiFailure(t *testing.T, lane string, failure map[string]any) {
	path := shared.LaneFile(lane, PiFailureFile, nil)
	os.Remove(path)
	if failure == nil {
		return
	}
	record := jsonvalue.NewObject("v", 1, "generation", "g1", "at", now(), "attempt", 1, "route", "openai-codex-luna/gpt-6-luna")
	for key, value := range failure {
		record.Set(key, value)
	}
	os.WriteFile(path, []byte(jsonvalue.Dump(record)), 0o600)
}

const piUsageText = "You have hit your ChatGPT usage limit (plus plan). Try again in ~42 min."

func TestAPiLanesFailureIsAStructuredSourceOnEitherBackend(t *testing.T) {
	piFailureLane(t, "pi-a", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "entitlement", "message": piUsageText})
	named := jsonvalue.NewObject("kind", "pi", "name", "pi-a", "generation", "g1")
	if got := SourceOf(named, piUsageText); got != Structured {
		t.Errorf("off Rex, the lane's own record's failure: %q", got)
	}
	for _, record := range []*jsonvalue.Object{jsonvalue.NewObject("kind", "pi"), jsonvalue.NewObject("kind", "pi", "backend", "herdr"),
		jsonvalue.NewObject("kind", "pi", "name", "pi-a", "generation", "g0")} {
		if got := SourceOf(record, piUsageText); got != "" {
			t.Errorf("%v: no record of this generation: %q", record, got)
		}
	}
	if got := SourceOf(named, "You have hit your ChatGPT usage limit (pro plan)."); got != "" {
		t.Errorf("a text the record does not state is no structured one: %q", got)
	}
	if got := SourceOf(jsonvalue.NewObject("kind", "pi", "backend", "rex"), piUsageText); got != Structured {
		t.Errorf("Rex as before: %q", got)
	}
	if got := SourceOf(jsonvalue.NewObject("kind", "agy", "backend", "herdr"), "Individual quota reached"); got != "" {
		t.Errorf("agy on Herdr stays screen-only: %q", got)
	}
}

func TestPisOwnResetWordingSetsTheMarkersExpiry(t *testing.T) {
	at := 1_000_000.0
	until := StatedReset("pi", Structured, Window, piUsageText, at)
	if until == nil || *until != at+43*60 {
		t.Fatalf("%v", until)
	}
	if bare := StatedReset("pi", Structured, Window, "You have hit your ChatGPT usage limit. Try again in ~5 min.", at); bare == nil || *bare != at+6*60 {
		t.Errorf("%v", bare)
	}
	if none := StatedReset("pi", Structured, Window, "You have hit your ChatGPT usage limit (plus plan).", at); none != nil {
		t.Errorf("no reset stated: %v", *none)
	}
}

// The same Pi text and status, entitlement against throttle: only the record's usage-limit code sets a marker.
func TestATypedThrottleIsNeverQuotaThoughPiWordsItAsAUsageLimit(t *testing.T) {
	for _, test := range []struct {
		failure map[string]any
		marker  bool
	}{
		{map[string]any{"class": "entitlement", "code": "usage_limit_reached", "message": piUsageText}, true},
		{map[string]any{"class": "throttle", "code": "rate_limit_exceeded", "message": piUsageText}, false},
		{map[string]any{"class": "throttle", "message": piUsageText}, false},
		{map[string]any{"class": "configuration", "message": "alias route refused"}, false},
		{map[string]any{"class": "unclassified", "message": piUsageText}, true}, // Pi's text decides, as today
		{nil, false}, // no record on Herdr: today's behavior (no structured source there)
	} {
		piFailureLane(t, "pi-q", "openai-codex-luna/gpt-6-luna", test.failure)
		text, fields := QuotaOnFailure("pi-q", piUsageText, "wait")
		marked := ActiveMarker("pi", "openai-codex-luna/gpt-6-luna", nil) != nil
		if marked != test.marker || (test.marker && !strings.Contains(text, "QUOTA:")) {
			t.Errorf("%v: marked %v: %q %v", test.failure, marked, text, fields)
		}
	}
	// A code that proves the entitlement sets a marker even when Pi's text names no detector's limit.
	piFailureLane(t, "pi-q", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "entitlement", "code": "usage_limit_reached",
		"message": "Codex error: something else"})
	if text, _ := QuotaOnFailure("pi-q", "Codex error: something else", "wait"); !strings.Contains(text, piFailureLabel) {
		t.Error(text)
	}
}

// The record's reset is the marker's; a plan without the model holds that alias's route alone, never its other
// models; another generation's record is ignored.
func TestTheFailureRecordsResetAndThePlanHoldAreRouteScoped(t *testing.T) {
	reset := now() + 3_600
	piFailureLane(t, "pi-r", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "entitlement", "code": "usage_limit_reached",
		"resets_at": reset, "message": "You have hit your ChatGPT usage limit (plus plan)."})
	QuotaOnFailure("pi-r", "You have hit your ChatGPT usage limit (plus plan).", "wait")
	marker := ActiveMarker("pi", "openai-codex-luna/gpt-6-luna", nil)
	if marker == nil || markerUntil(marker) == nil || int(*markerUntil(marker)) != int(reset) {
		t.Fatal(marker)
	}
	piFailureLane(t, "pi-p", "openai-codex-luna/gpt-6.2-sol", map[string]any{"class": "entitlement", "code": "usage_not_included",
		"resets_at": now() + 600, "message": "You have hit your ChatGPT usage limit (plus plan). Try again in ~10 min."})
	QuotaOnFailure("pi-p", "You have hit your ChatGPT usage limit (plus plan). Try again in ~10 min.", "wait")
	held := ActiveMarker("pi", "openai-codex-luna/gpt-6.2-sol", nil)
	if held == nil || held.Value("until") != nil {
		t.Errorf("a plan without the model holds its route until cleared: %v", held)
	}
	for _, other := range []string{"openai-codex-luna/gpt-6-luna", "openai-codex-team/gpt-6.2-sol", "openai-codex/gpt-6.2-sol"} {
		if ActiveMarker("pi", other, nil) != nil {
			t.Errorf("the hold reached %s", other)
		}
	}
	piFailureLane(t, "pi-s", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "entitlement", "generation": "g0", "message": piUsageText})
	if text, _ := QuotaOnFailure("pi-s", piUsageText, "wait"); text != "" || ActiveMarker("pi", "openai-codex-luna/gpt-6-luna", nil) != nil {
		t.Error("another generation's record states nothing of this one:", text)
	}
}

// At startup: QuotaOnStartup reads the same typed class.
func TestAStartupFailureReadsTheTypedClassToo(t *testing.T) {
	piFailureLane(t, "pi-t", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "throttle", "code": "rate_limit_exceeded", "message": piUsageText})
	if reason := QuotaOnStartup("pi-t", "pi", "openai-codex-luna/gpt-6-luna", "", piUsageText, ""); reason != "" {
		t.Errorf("a throttle at startup walks on as quota: %q", reason)
	}
	writePiFailure(t, "pi-t", map[string]any{"class": "entitlement", "code": "usage_limit_reached", "message": piUsageText})
	if reason := QuotaOnStartup("pi-t", "pi", "openai-codex-luna/gpt-6-luna", "", piUsageText, ""); !strings.Contains(reason, "startup quota error") &&
		!strings.Contains(reason, "quota") {
		t.Errorf("an entitlement at startup: %q", reason)
	}
}

// Herdr reports the record as the settled lane's failure, and its time as the look's (a tracker ignores one older
// than its send); a lane with no record, or another kind, is as before.
func TestHerdrReportsAPiLanesFailureRecord(t *testing.T) {
	osTest(t, "a fake herdr process answers the backend's calls")
	base := t.TempDir()
	bin, states := base+"/bin", base+"/fake-states"
	os.MkdirAll(bin, 0o755)
	os.MkdirAll(states, 0o755)
	writeScript(t, bin+"/herdr", fakeWrapper("herdr-states"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STATE_DIR", states)
	piFailureLane(t, "pi-h", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "entitlement", "code": "usage_limit_reached",
		"message": piUsageText, "at": 1234.5})
	h := &HerdrBackend{}
	look := h.Look("pi-h", false, nil)
	if look.State != "idle" || look.Note != piUsageText {
		t.Fatalf("%+v", look)
	}
	if at := h.LookTime(look.Pane); at == nil || *at != 1234.5 {
		t.Errorf("LookTime: %v", at)
	}
	if state, line := h.WaitState("pi-h", nil, 2000); state != "failed" || line != piUsageText {
		t.Errorf("WaitState: %q %q", state, line)
	}
	tracker := &Tracker{Lane: "pi-h", Since: 2000}
	tracker.See(look.State, look.Error, look.Pane, nil, look.Note, h.LookTime(look.Pane))
	if tracker.Note != "" {
		t.Error("a record older than the send must not reach the tracker:", tracker.Note)
	}
	writePiFailure(t, "pi-h", nil)
	if look := h.Look("pi-h", false, nil); look.Note != "" || h.LookTime(look.Pane) != nil {
		t.Errorf("no record: %+v", look)
	}
	if state, _ := h.WaitState("pi-h", nil, 2000); state != "idle" {
		t.Errorf("no record: %q", state)
	}
}

// Pi's openai provider (the owner's ChatGPT sign-in route): its Responses API errors as Pi words them, offline.
func TestTheOpenAIResponsesErrorsArePiDetectorsToo(t *testing.T) {
	for text, class := range map[string]string{
		`OpenAI API error (429): {"error":{"message":"limit","type":"usage_limit_reached","code":"usage_limit_reached"}}`:                         Window,
		`OpenAI API error (429): {"error":{"code":"usage_not_included","message":"not in your plan"}}`:                                            Window,
		"OpenAI API error (429): subscription_sharing_usage_limit_exceeded\nCheck your ChatGPT usage: https://chatgpt.com/settings/usage":         Window,
		`OpenAI API error (429): {"error":{"message":"Rate limit reached for gpt-6.2-sol on tokens per min (TPM)","code":"rate_limit_exceeded"}}`: "",
		`OpenAI API error (429): {"error":{"message":"quota exceeded per minute","code":"rate_limit_exceeded"}}`:                                  Throttle,
	} {
		found := Classify("pi", Structured, text)
		got := ""
		if found != nil {
			got = found.Class
		}
		if got != class {
			t.Errorf("%q: %q, want %q", text, got, class)
		}
	}
	// The typed record decides over the text: a rate-limit code is a throttle even where the text reads as a limit.
	piFailureLane(t, "pi-o", "openai/gpt-6.2-sol", map[string]any{"class": "throttle", "code": "rate_limit_exceeded",
		"route": "openai/gpt-6.2-sol", "message": "OpenAI API error (429): subscription_sharing_usage_limit_exceeded"})
	if text, _ := QuotaOnFailure("pi-o", "OpenAI API error (429): subscription_sharing_usage_limit_exceeded", "wait"); text != "" ||
		ActiveMarker("pi", "openai/gpt-6.2-sol", nil) != nil {
		t.Error(text)
	}
}

// The built-in openai-codex route (no alias, the owner's credit account; #661 review I3): pi-loomatic-core records its
// typed evidence too, in the shape test_pi_aliases.mjs asserts. A rate limit or a bare 429, which Pi words as a usage
// limit, sets no hold on either backend, at a wait or at startup; a usage-limit code holds that route.
func TestABuiltInCodexRoutesTypedThrottleHoldsNothingOnEitherBackend(t *testing.T) {
	const route = "openai-codex/gpt-6-luna"
	for _, backend := range []string{"rex", "herdr"} {
		for _, test := range []struct {
			failure map[string]any
			marker  bool
		}{
			{map[string]any{"class": "throttle", "code": "rate_limit_exceeded"}, false},
			{map[string]any{"class": "throttle"}, false}, // a bare 429
			{map[string]any{"class": "entitlement", "code": "usage_limit_reached"}, true},
		} {
			for _, via := range []string{"wait", "startup"} {
				failure := map[string]any{"route": route, "message": piUsageText}
				for key, value := range test.failure {
					failure[key] = value
				}
				piFailureLane(t, "pi-b", route, failure)
				start := shared.LaneFile("pi-b", ".lane", nil)
				os.WriteFile(start, []byte(jsonvalue.Dump(jsonvalue.NewObject("name", "pi-b", "kind", "pi", "model", route,
					"generation", "g1", "backend", backend))), 0o600)
				var text string
				if via == "wait" {
					text, _ = QuotaOnFailure("pi-b", piUsageText, "wait")
				} else {
					text = QuotaOnStartup("pi-b", "pi", route, backend, piUsageText, "")
				}
				marked := ActiveMarker("pi", route, nil) != nil
				if marked != test.marker || (test.marker && !strings.Contains(strings.ToLower(text), "quota")) {
					t.Errorf("%s %s %v: marked %v: %q", backend, via, test.failure, marked, text)
				}
			}
		}
	}
}

// PR #661 review I2: a failure record decides a lane's quota only when its route is the lane's own provider/model,
// the start record's thinking suffix stripped; another route's record is ignored (Pi's text decides, as without one),
// and a configuration refusal stays the lane's whatever its route.
func TestAFailureRecordDecidesOnlyForTheLanesOwnRoute(t *testing.T) {
	const lane, model = "pi-r2", "openai-codex-luna/gpt-6-luna:high"
	reset := now() + 3_600
	for _, test := range []struct {
		route, class string
		marker       bool
		until        float64 // the marker's expiry when the record's reset decides it, else 0
	}{
		{"openai-codex-luna/gpt-6-luna", "throttle", false, 0}, // the suffix stripped: the lane's route
		{"openai-codex-team/gpt-6-luna", "throttle", true, 0},  // another route's throttle: Pi's text decides
		{"openai-codex-luna/gpt-6-luna", "entitlement", true, reset},
		{"openai-codex-luna/gpt-6.2-sol", "entitlement", true, 0}, // another model's reset is not this route's
		{"pi", "configuration", false, 0},                         // exempt: never a quota
	} {
		piFailureLane(t, lane, model, map[string]any{"route": test.route, "class": test.class, "code": "usage_limit_reached",
			"resets_at": reset, "message": piUsageText})
		start := shared.LaneFile(lane, ".lane", nil)
		os.WriteFile(start, []byte(jsonvalue.Dump(jsonvalue.NewObject("name", lane, "kind", "pi", "model", model,
			"generation", "g1", "backend", "rex"))), 0o600)
		QuotaOnFailure(lane, piUsageText, "wait")
		marker := ActiveMarker("pi", model, nil) // the lane's route key: its model as started
		if (marker != nil) != test.marker {
			t.Errorf("%v: marker %v", test, marker)
			continue
		}
		if marker != nil {
			until, _ := jsonvalue.Float(marker.Value("until"))
			if (test.until != 0) != (until > test.until-1 && until < test.until+1) { // stored to the millisecond
				t.Errorf("%v: until %v", test, marker.Value("until"))
			}
		}
	}
}

// PR #661 review N2: a record with no message states the failure Herdr reports for it ("pi failed (<class>)"), so
// that note is still the record's structured failure.
func TestARecordWithoutAMessageStatesItsSynthesizedNote(t *testing.T) {
	piFailureLane(t, "pi-n2", "openai-codex-luna/gpt-6-luna", map[string]any{"class": "entitlement", "code": "usage_limit_reached", "message": ""})
	note, _ := piFailureNote("pi-n2")
	named := jsonvalue.NewObject("kind", "pi", "name", "pi-n2", "generation", "g1", "backend", "herdr")
	if note != "pi failed (entitlement)" || SourceOf(named, note) != Structured {
		t.Errorf("%q: %q", note, SourceOf(named, note))
	}
	if text, _ := QuotaOnFailure("pi-n2", note, "wait"); !strings.Contains(text, piFailureLabel) {
		t.Error(text)
	}
}

// PR #661 re-review I1: on Herdr a failure record of another route is no structured source for the lane's route
// (neither a throttle nor an entitlement sets its marker); Herdr still reports it as the lane's failure.
func TestOnHerdrAnotherRoutesRecordIsNoStructuredSource(t *testing.T) {
	const lane, model = "pi-h2", "openai-codex-luna/gpt-6-luna"
	for _, class := range []string{"throttle", "entitlement"} {
		piFailureLane(t, lane, model, map[string]any{"route": "openai-codex-team/gpt-6-luna", "class": class,
			"code": "usage_limit_reached", "message": piUsageText})
		named := namedRecord(StartRecord(lane), lane)
		if got := SourceOf(named, piUsageText); got != "" {
			t.Errorf("%s: SourceOf %q", class, got)
		}
		if text, _ := QuotaOnFailure(lane, piUsageText, "wait"); text != "" || ActiveMarker("pi", model, nil) != nil {
			t.Errorf("%s: %q", class, text)
		}
		if note, _ := piFailureNote(lane); note != collapseSpaces(piUsageText) {
			t.Errorf("%s: Herdr's note %q", class, note)
		}
	}
}
