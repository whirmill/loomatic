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
