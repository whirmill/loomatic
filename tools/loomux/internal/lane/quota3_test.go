package lane

// Quota markers' resets and limits (#480 step 1) and agy's quota error on Rex (#503): each harness's recorded quota
// message, the reset it states (relative or a clock time), fail closed without one, a short window and a weekly limit
// kept apart, and a remote lane's quota failure recorded on the forwarded wait and watch.

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the zones the recorded messages name, whatever this machine's zoneinfo holds

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// The recorded messages (#480, #503): agy's as Rex's root record held it (review-lane-status-502, tuxedo, 2026-12-24
// 16:49; agy's own log has the same text), Claude's weekly limit (a Claude Code session's API error, 2026-11-30), and
// agy's dialog of that same quota ("Wait until quota resets 10:24 PM").
const (
	rexAgyQuota  = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 5h34m51s."
	claudeWeekly = "⎿ You've hit your weekly limit · resets 12am (Europe/Rome)"
	agyDialog    = "Wait until quota resets 10:24 PM"
)

func rome(t *testing.T) *time.Location {
	t.Helper()
	place, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	return place
}

func epochOf(moment time.Time) float64 { return float64(moment.UnixNano()) / 1e9 }

// #503: agy's quota error as Rex's root record holds it (no ⚠) is a structured error of agy on Rex: its marker holds
// until the reset it states. Only on Rex, only agy's: the same text on Herdr's screen, or another harness's, is none.
func TestAgysQuotaErrorInRexsRecordSetsItsMarkerAtItsStatedReset(t *testing.T) {
	q := newQuotaFixture(t)
	soon := float64(time.Now().Unix())
	text, marker := q.failed("agy", "rex", rexAgyQuota, "gemini-4-neon-high")
	if marker == nil || marker.Value("origin") != Structured || marker.Value("cls") != Window || marker.Value("line") != rexAgyQuota ||
		math.Abs(floatOf(marker.Value("until"))-(soon+5*3600+34*60+51)) > 60 || marker.Value("how") != "reset time given" ||
		!strings.Contains(text, "QUOTA: agy/gemini-4-neon-high reports Antigravity individual quota; marker set until") ||
		!strings.Contains(text, "(reset time given, from its structured error)") {
		t.Fatalf("%q %v", text, marker)
	}
	os.RemoveAll(QuotaDir())
	for _, test := range [][2]string{{"agy", "herdr"}, {"claude", "rex"}, {"codex", "rex"}} {
		if text, marker := q.failed(test[0], test[1], rexAgyQuota, "m-1"); text != "" || marker != nil {
			t.Errorf("%v: %q %v", test, text, marker)
		}
	}
	if text, marker := q.failed("agy", "rex", "I read that the individual quota reached its limit", "m-1"); text != "" || marker != nil {
		t.Errorf("agy's prose: %q %v", text, marker)
	}
}

// Claude's recorded weekly limit is a weekly marker held until the clock time it states, in the zone it names.
func TestClaudesWeeklyLimitHoldsUntilTheResetItStates(t *testing.T) {
	q := newQuotaFixture(t)
	at := time.Now().In(rome(t))
	next := time.Date(at.Year(), at.Month(), at.Day()+1, 0, 0, 0, 0, rome(t))
	text, marker := q.failed("claude", "herdr", claudeWeekly, "")
	if marker == nil || marker.Value("cls") != Weekly || marker.Value("origin") != Screen || math.Abs(floatOf(marker.Value("until"))-epochOf(next)) > 1 ||
		!strings.Contains(text, "QUOTA: claude reports Claude weekly limit; marker set until") {
		t.Fatalf("%q %v", text, marker)
	}
}

// A clock-time reset is the next such moment after the message, in its zone (else this machine's); a zone, hour or
// date this machine cannot read is no reset (never a guess), and the latest of a message's resets wins.
func TestAClockTimeResetIsTheNextSuchMomentInItsZone(t *testing.T) {
	place := rome(t)
	at := func(text string) float64 {
		moment, err := time.ParseInLocation("2006-01-02 15:04:05", text, place)
		if err != nil {
			t.Fatal(err)
		}
		return epochOf(moment)
	}
	for _, test := range []struct {
		text, now, want string
	}{{claudeWeekly, "2026-11-30 06:38:22", "2026-12-01 00:00:00"}, {"Resets 1:30pm (Europe/Rome)", "2026-12-24 10:00:00", "2026-12-24 13:30:00"},
		{"Resets 1:30pm (Europe/Rome)", "2026-12-24 13:30:00", "2026-12-25 13:30:00"},
		{"Resets Dec 27 at 11pm (Europe/Rome)", "2026-12-24 17:00:00", "2026-12-27 23:00:00"},
		{"Resets Dec 27 at 11pm (Europe/Rome)", "2026-12-28 09:00:00", "2027-12-27 23:00:00"},
		{"resets 12pm (Europe/Rome)", "2026-12-24 17:00:00", "2026-12-25 12:00:00"},
		{"resets 1:30pm (UTC)", "2026-12-24 10:00:00", "2026-12-24 14:30:00"}} {
		got := ResetAtTime(test.text, at(test.now))
		if got == nil || *got != at(test.want) {
			t.Errorf("%q at %s: %v, want %s", test.text, test.now, got, test.want)
		}
	}
	for _, text := range []string{"resets 12am (Mars/Olympus)", "resets 13pm (UTC)", "resets 5 times", "resets Feb 30 at 1am (UTC)",
		"Resets in 5h34m51s", "resets 10:61 (UTC)", "no reset here"} {
		if got := ResetAtTime(text, at("2026-12-24 10:00:00")); got != nil {
			t.Errorf("%q: %v", text, *got)
		}
	}
	// agy's dialog names no zone: this machine's, the lane's (a wait or watch judges it there). Its reset is the one
	// its quota message stated: at 16:49:15, "Resets in 5h34m51s" is 22:24:06.
	local := time.Date(2026, 12, 24, 16, 49, 15, 0, time.Local)
	dialog := ResetAtTime(agyDialog, epochOf(local))
	stated := StatedReset(rexAgyQuota, epochOf(local))
	if want := time.Date(2026, 12, 24, 22, 24, 0, 0, time.Local); dialog == nil || *dialog != epochOf(want) || stated == nil ||
		math.Abs(*stated-*dialog) > 60 {
		t.Errorf("dialog %v, stated %v", dialog, stated)
	}
	if got := StatedReset("Resets in 1h. Weekly limit resets 1:30pm (UTC)", at("2026-12-24 10:00:00")); got == nil ||
		*got != at("2026-12-24 14:30:00") {
		t.Errorf("the later reset: %v", got)
	}
	if got := StatedReset("Resets in 30h. Window resets 1:30pm (UTC)", at("2026-12-24 10:00:00")); got == nil ||
		*got != at("2026-12-24 10:00:00")+30*3600 {
		t.Errorf("the later reset: %v", got)
	}
}

// A route whose short window and weekly limit are both spent keeps both, each with its own reset: the later one holds
// the route, in either order, and never a shorter one; a limit with no stated reset holds it until cleared.
func TestAShortWindowAndAWeeklyLimitKeepTheirOwnResetsAndTheLaterWins(t *testing.T) {
	q := newQuotaFixture(t)
	weekly := "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 58h18m25s."
	short := "⚠ " + rexAgyQuota
	for _, order := range [][]string{{short, weekly}, {weekly, short}} {
		os.RemoveAll(QuotaDir())
		soon := float64(time.Now().Unix())
		var text string
		for _, line := range order {
			text, _ = q.failed("agy", "herdr", line, "gemini-4-neon-high")
		}
		marker := ActiveMarker("agy", "gemini-4-neon-high", nil)
		if marker == nil || math.Abs(floatOf(marker.Value("until"))-(soon+209_905)) > 60 || !strings.Contains(text, "marker set until") {
			t.Fatalf("%q: %q %v", order[1], text, marker)
		}
		if order[1] == short && !strings.Contains(text, "held longer by its earlier window limit (reset time given)") {
			t.Error(text)
		}
	}
	// Two limits of their own (no recorded message tells Claude's short window: its resets are set as such): the later
	// reset holds the route in either order; once the earlier resets, the other still holds it.
	at := now()
	for _, order := range [][2]string{{Window, Weekly}, {Weekly, Window}} {
		os.RemoveAll(QuotaDir())
		resets := map[string]float64{Window: at + 3*3600, Weekly: at + 4*86_400}
		var marker *jsonvalue.Object
		for _, class := range order {
			marker, _, _ = WriteLimit("claude", "", class, ptr(resets[class]), "reset time given", "cls", class)
		}
		limits, _ := jsonvalue.List(marker.Value("limits"))
		between := resets[Window] + 1
		if len(limits) != 2 || math.Abs(floatOf(marker.Value("until"))-resets[Weekly]) > 1 || ActiveMarker("claude", "", &between) == nil {
			t.Fatal(order, marker)
		}
		if past := resets[Weekly] + 1; ActiveMarker("claude", "", &past) != nil {
			t.Fatal(order, "held past both resets")
		}
	}
	listed := q.listing()
	if !strings.Contains(listed, "  limit weekly: until ") || !strings.Contains(listed, "  limit window: until ") {
		t.Error(listed)
	}
	// Claude's recorded weekly limit, then its recorded usage-limit banner, which states no reset: until cleared.
	os.RemoveAll(QuotaDir())
	q.failed("claude", "herdr", claudeWeekly, "")
	_, cleared := q.failed("claude", "herdr", "⎿ You've hit your usage limit", "")
	if limits, _ := jsonvalue.List(cleared.Value("limits")); cleared.Value("until") != nil || len(limits) != 2 {
		t.Fatal("a limit with no stated reset holds the route until cleared", cleared)
	}
	if found, _ := filepath.Glob(QuotaDir() + "/*.json"); len(found) != 1 {
		t.Error(found)
	}
}

// A marker a forwarded command set there is merged here with the route's marker here: a later limit here is never cut
// short by an earlier one taken from there.
func TestAForwardedMarkerIsMergedWithTheRoutesMarkerHere(t *testing.T) {
	newQuotaFixture(t)
	at := now()
	if _, _, err := WriteLimit("claude", "", Weekly, ptr(at+5*86_400), "reset time given", "source", "watch"); err != nil {
		t.Fatal(err)
	}
	limit := jsonvalue.NewObject("cls", Window, "until", jsonvalue.Round(at+3600, 3), "how", "reset time given", "set", at)
	there := jsonvalue.NewObject("key", "claude", "kind", "claude", "model", nil, "until", jsonvalue.Round(at+3600, 3), "set", at,
		"source", "watch", "cls", Window, "limits", []any{limit})
	applyQuota(jsonvalue.NewObject("quota", []any{there}))
	marker := ActiveMarker("claude", "", nil)
	limits, _ := jsonvalue.List(marker.Value("limits"))
	if marker == nil || math.Abs(floatOf(marker.Value("until"))-(at+5*86_400)) > 1 || len(limits) != 2 {
		t.Fatal(marker)
	}
	os.RemoveAll(QuotaDir())
	applyQuota(jsonvalue.NewObject("quota", []any{there})) // nothing here: taken as it came
	if marker := ActiveMarker("claude", "", nil); marker == nil || math.Abs(floatOf(marker.Value("until"))-(at+3600)) > 1 {
		t.Fatal(marker)
	}
}

func ptr(value float64) *float64 { return &value }

// #503: an agy lane on a Rex host fails on its quota (Rex's root record holds the error): the coordinator's forwarded
// wait and its watch --mine record the quota failure in the lane's assignment record there (where `lane reroute`
// reads it, through `status` there) and the route's marker here (where `lane route` decides the next start).
func TestARemoteAgyLanesQuotaFailureIsRecordedByAForwardedWaitAndWatch(t *testing.T) {
	osTest(t, "a remote Rex fixture per command: its fake Rex servers, ssh and lane processes run as real children")
	for _, command := range [][]string{{"wait", "fwd-q", "--foreground", "--timeout-min", "0.3"},
		{"watch", "--mine", "--foreground", "--timeout-min", "0.3"}} {
		r := newForwardedRex(t)
		if started := r.lane([]string{"start", "fwd-q", "--kind", "agy", "--model", "gemini-4-neon-high", "--machine", "box2", "--cwd", r.cwd}); started.code != 0 {
			t.Fatal(started)
		}
		if sent := r.lane([]string{"send", "fwd-q", "error:" + rexAgyQuota, "--no-wait"}); sent.code != 0 {
			t.Fatal(sent)
		}
		soon := float64(time.Now().Unix())
		out := r.lane(command)
		if out.code != 0 || !strings.Contains(out.stdout, "settled on a harness error") ||
			!strings.Contains(out.stdout, "QUOTA: agy/gemini-4-neon-high reports Antigravity individual quota; marker set until") {
			t.Fatal(command[0], out)
		}
		found, _ := filepath.Glob(r.lanes + "/.quota/*.json")
		if len(found) != 1 {
			t.Fatal(command[0], "no marker here", found)
		}
		marker := readMap(t, found[0])
		if marker["key"] != "agy/gemini-4-neon-high" || marker["origin"] != Structured || math.Abs(marker["until"].(float64)-(soon+20_091)) > 60 {
			t.Error(command[0], marker)
		}
		failure, _ := assignmentOf(r.peerLanes, "fwd-q")["failure"].(map[string]any)
		quota, _ := failure["quota"].(map[string]any)
		if quota["key"] != "agy/gemini-4-neon-high" || failure["line"] != rexAgyQuota {
			t.Error(command[0], "no quota failure there", failure)
		}
		rows := rowsByLane(t, r.lane([]string{"status", "--json", "--all"}).stdout)
		if row, _ := rows["fwd-q"]["failure"].(map[string]any); row == nil || row["quota"] == nil {
			t.Error(command[0], "status here shows no quota failure", rows["fwd-q"])
		}
	}
}
