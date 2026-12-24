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

// Claude's recorded weekly limit is a weekly marker held until the clock time it states, in the zone it names (on the
// real clock: the next midnight in Rome from just before or just after the failure, at least the 5 min minimum).
func TestClaudesWeeklyLimitHoldsUntilTheResetItStates(t *testing.T) {
	q := newQuotaFixture(t)
	expected := func(moment time.Time) float64 {
		local := moment.In(rome(t))
		next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, rome(t))
		return max(epochOf(next), epochOf(moment)+QuotaMinS)
	}
	before := time.Now()
	text, marker := q.failed("claude", "herdr", claudeWeekly, "")
	after := time.Now()
	until := floatOf(marker.Value("until"))
	held := math.Abs(until-expected(before)) <= 1 || math.Abs(until-expected(after)) <= 1 ||
		until >= epochOf(before)+QuotaMinS-1 && until <= epochOf(after)+QuotaMinS+1 && expected(before) <= epochOf(after)+QuotaMinS
	if marker == nil || marker.Value("cls") != Weekly || marker.Value("origin") != Screen || !held ||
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

// Every reset phrase is read exactly or the message's reset is unknown (#510 review, B1): the review's cases and a
// table of near misses each give no reset, alone and beside a reset that can be read (that one could be the
// earlier), so their marker holds until cleared; exact phrases with seconds, a.m./p.m. or punctuation are read.
func TestAResetPhraseItCannotReadExactlyIsNoReset(t *testing.T) {
	at := epochOf(time.Date(2026, 12, 24, 10, 0, 0, 0, rome(t)))
	misses := []string{
		// the review's
		"resets 5pm (UTC-08:00)", "resets 12am (GMT-08:00)", "resets 12am (Pacific Time)", "resets 10:24:59 PM (UTC)x",
		"Resets at 5:00 PM UTC", "Resets at 5:00 PM PT", "resets 5 amounts", "resets 12:345",
		// near misses
		"resets 5:00 PM (UTC", "resets 5:00 PM ()", "resets 5:00 PM (Local)", "resets 5:00 PM (utc)", "resets 5:00 PM (Europe/Nowhere)",
		"resets 5:00 PM (Europe/Rome", "resets 5:00 PM Europe/Rome", "resets 5:00 PM CET", "resets 5:00 PM +01:00",
		"resets 5:00 PM -0800", "resets 5:00 PMT", "resets 5:00 pmx", "resets 5:00 p.m (UTC)", "resets 5 o'clock",
		"resets 5", "resets 17", "resets 13pm (UTC)", "resets 0am (UTC)", "resets 24:00 (UTC)", "resets 23:60 (UTC)",
		"resets 10:24:60 (UTC)", "resets 10:24:59:00 (UTC)", "resets 10::24 (UTC)", "resets 10:2 PM (UTC)",
		"resets 5pm today", "resets 5pm tomorrow", "resets Monday at 9am (UTC)", "resets weekly", "resets soon",
		"resets Dec 27 (UTC)", "resets Dec 27, 2026 at 11pm (UTC)", "resets Dec at 11pm (UTC)", "resets Dex 27 at 11pm (UTC)",
		"resets Feb 30 at 1am (UTC)", "resets Dec 32 at 1am (UTC)", "resets in 3 hours", "resets in 5 min", "resets in soon",
		"resets in 5h34m51sx", "Try again at 3:05 PM PST", "Try again at three", "try again in a minute", "reset at 3pm EST",
		"resets 12am (Europe/Rome) and resets 5pm UTC",
	}
	for _, miss := range misses {
		for _, text := range []string{miss, miss + ". Resets in 1h.", "Resets in 1h. " + miss} {
			if got := StatedReset(text, at); got != nil {
				t.Errorf("%q: %v (a guess)", text, *got)
			}
			if until, how := Expiry(text, at, Window); until != nil || how != "no reset time given: window, held until cleared" {
				t.Errorf("%q: %v %q", text, until, how)
			}
		}
	}
	for _, test := range []struct{ text, want string }{{"Resets at 10:24:59 PM (UTC)", "2026-12-24 23:24:59"},
		{"Resets Dec 27 at 11:00:00 PM (Europe/Rome)", "2026-12-27 23:00:00"}, {"resets 10:24 p.m. (UTC)", "2026-12-24 23:24:00"},
		{"resets 22:24:59 (UTC)", "2026-12-24 23:24:59"}, {"resets 11am.", "2026-12-24 11:00:00"}, {"resets 11am · upgrade", "2026-12-24 11:00:00"},
		{"Resets December 27th, at 11pm (Europe/Rome)", "2026-12-27 23:00:00"}, {"Your limit will reset at 3pm (Europe/Rome).", "2026-12-24 15:00:00"},
		{"Try again at 3:05 PM (UTC)", "2026-12-24 16:05:00"}, {"Please try again. Resets in 1h.", "2026-12-24 11:00:00"},
		{"Usage resets. Resets in 2h", "2026-12-24 12:00:00"}} {
		place := rome(t)
		if strings.Contains(test.text, "11am") && !strings.Contains(test.text, "(") {
			place = time.Local // no zone: this machine's
		}
		want, _ := time.ParseInLocation("2006-01-02 15:04:05", test.want, rome(t))
		if place == time.Local {
			want = time.Date(2026, 12, 24, 11, 0, 0, 0, time.Local)
			if !want.After(time.Unix(0, int64(at*1e9))) {
				want = want.AddDate(0, 0, 1)
			}
		}
		if got := StatedReset(test.text, at); got == nil || *got != epochOf(want) {
			t.Errorf("%q: %v, want %s", test.text, got, want)
		}
	}
}

// The latest of a message's relative resets (#510 review, S1), never its first.
func TestTheLatestRelativeResetWins(t *testing.T) {
	for _, test := range []struct {
		text    string
		seconds float64
	}{{"5-hour limit resets in 2h. Weekly limit resets in 4d.", 4 * 86_400}, {"Resets in 5m. Try again in 60 min.", 3600},
		{"Try again in ~42 min. Resets in 30m", 42 * 60}, {"resets in 1h, resets in 3h, resets in 2h", 3 * 3600}} {
		if got := ResetS(test.text); got == nil || *got != test.seconds {
			t.Errorf("%q: %v", test.text, got)
		}
		if got := StatedReset(test.text, 1_000_000); got == nil || *got != 1_000_000+test.seconds {
			t.Errorf("%q: %v", test.text, got)
		}
	}
}

// A clock time across DST, a leap day and the year's end (#510 review, S2): a repeated hour takes its later instant, an
// hour DST skips and a leap day without one before next year are no reset, a date or a midnight after the year's end
// is next year's.
func TestAClockResetAcrossDSTLeapDayAndYearEnd(t *testing.T) {
	place := rome(t)
	wall := func(text string) float64 {
		moment, err := time.ParseInLocation("2006-01-02 15:04", text, place)
		if err != nil {
			t.Fatal(err)
		}
		return epochOf(moment)
	}
	fallBack := epochOf(time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)) // 02:30 CET, the repeated hour's later instant
	for _, test := range []struct {
		text string
		at   float64
		want *float64
	}{{"resets 2:30am (Europe/Rome)", wall("2026-10-25 00:30"), &fallBack},
		{"Resets Oct 25 at 2:30am (Europe/Rome)", wall("2026-10-20 12:00"), &fallBack},
		{"Resets Mar 28 at 2:30am (Europe/Rome)", wall("2027-03-20 12:00"), nil}, // DST skips 02:00-03:00
		{"Resets Feb 29 at 11pm (Europe/Rome)", wall("2028-02-29 23:30"), nil},   // next leap day: 2032
		{"Resets Feb 29 at 11pm (Europe/Rome)", wall("2027-03-01 12:00"), ptr(wall("2028-02-29 23:00"))},
		{"Resets Feb 29 at 11pm (Europe/Rome)", wall("2028-02-01 12:00"), ptr(wall("2028-02-29 23:00"))},
		{"Resets Jan 2 at 11pm (Europe/Rome)", wall("2026-12-28 09:00"), ptr(wall("2027-01-02 23:00"))},
		{"resets 12am (Europe/Rome)", wall("2026-12-31 23:30"), ptr(wall("2027-01-01 00:00"))}} {
		got := StatedReset(test.text, test.at)
		if (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
			t.Errorf("%q at %v: %v, want %v", test.text, test.at, got, test.want)
		}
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
			marker, _, _ = WriteLimit("claude", "", class, ptr(resets[class]), "reset time given", "", "cls", class)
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
	if _, _, err := WriteLimit("claude", "", Weekly, ptr(at+5*86_400), "reset time given", "", "source", "watch"); err != nil {
		t.Fatal(err)
	}
	limit := jsonvalue.NewObject("cls", Window, "until", jsonvalue.Round(at+3600, 3), "how", "reset time given", "set", at)
	there := jsonvalue.NewObject("key", "claude", "kind", "claude", "model", nil, "until", jsonvalue.Round(at+3600, 3), "set", at,
		"source", "watch", "cls", Window, "how", "reset time given", "limits", []any{limit})
	applyQuota(jsonvalue.NewObject("quota", []any{there}))
	marker := ActiveMarker("claude", "", nil)
	limits, _ := jsonvalue.List(marker.Value("limits"))
	if marker == nil || math.Abs(floatOf(marker.Value("until"))-(at+5*86_400)) > 1 || len(limits) != 2 ||
		marker.Value("how") != "reset time given; held longer by its earlier weekly limit (reset time given)" {
		t.Fatal(marker)
	}
	// A window held until cleared here (its message stated no reset), the same limit with a stated reset from there,
	// newer: that reset replaces the hold (the owner, #480), and its how is that message's.
	os.RemoveAll(QuotaDir())
	if _, _, err := WriteLimit("claude", "", Window, nil, "no reset time given: window, held until cleared", "⎿ You've hit your usage limit"); err != nil {
		t.Fatal(err)
	}
	limit.Set("set", now()+1) // a newer message (a set is stored rounded to the ms, so not now() itself)
	applyQuota(jsonvalue.NewObject("quota", []any{there}))
	if held := ActiveMarker("claude", "", nil); held == nil || math.Abs(floatOf(held.Value("until"))-(at+3600)) > 1 ||
		held.Value("how") != "reset time given" {
		t.Fatal(held)
	}
	os.RemoveAll(QuotaDir())
	applyQuota(jsonvalue.NewObject("quota", []any{there})) // nothing here: taken as it came
	if marker := ActiveMarker("claude", "", nil); marker == nil || math.Abs(floatOf(marker.Value("until"))-(at+3600)) > 1 {
		t.Fatal(marker)
	}
}

// A newer message of the same limit of the same route that states its reset replaces that limit's hold until cleared
// (the owner, #480), in either path (a wait or watch here, a forwarded marker); nothing else shortens a marker: a
// message stating no reset after one that stated it, another limit's reset, an older message, and a hold by hand all
// keep the hold.
func TestAStatedResetReplacesOnlyTheSameLimitsHoldUntilCleared(t *testing.T) {
	q := newQuotaFixture(t)
	reset := func() float64 { return now() + 3*3600 }
	untilOf := func() any { return ActiveMarker("codex", "", nil).Value("until") }
	// unknown, then stated: the stated reset replaces the hold
	q.failed("codex", "herdr", quotaCodex, "")
	if untilOf() != nil {
		t.Fatal("codex states no reset: until cleared")
	}
	want := reset()
	WriteLimit("codex", "", Window, &want, "reset time given", "", "cls", Window)
	if got := untilOf(); got == nil || math.Abs(floatOf(got)-want) > 1 {
		t.Fatal("a newer stated reset of the same limit replaces its hold until cleared", got)
	}
	// stated, then unknown: until cleared (never shorter)
	q.failed("codex", "herdr", quotaCodex, "")
	if untilOf() != nil {
		t.Fatal("a message stating no reset after a stated one holds until cleared", untilOf())
	}
	// another limit's reset never lifts this one's hold
	os.RemoveAll(QuotaDir())
	q.failed("codex", "herdr", quotaCodex, "")
	WriteLimit("codex", "", Weekly, ptr(reset()), "reset time given", "", "cls", Weekly)
	if untilOf() != nil {
		t.Fatal("a weekly reset lifted the window's hold until cleared")
	}
	// an older message's reset (taken later from another machine) never lifts a newer hold
	os.RemoveAll(QuotaDir())
	older := jsonvalue.NewObject("cls", Window, "until", reset(), "how", "reset time given", "set", now()-600)
	q.failed("codex", "herdr", quotaCodex, "")
	applyQuota(jsonvalue.NewObject("quota", []any{jsonvalue.NewObject("key", "codex", "kind", "codex", "until", reset(),
		"set", now()-600, "cls", Window, "how", "reset time given", "limits", []any{older})}))
	if untilOf() != nil {
		t.Fatal("an older stated reset lifted a newer hold until cleared")
	}
	// a hold by hand is no message's to replace
	os.RemoveAll(QuotaDir())
	if _, err := WriteMarker("codex", "", nil, "source", "mark", "how", "until cleared, by hand"); err != nil {
		t.Fatal(err)
	}
	WriteLimit("codex", "", Window, ptr(reset()), "reset time given", "", "cls", Window)
	if untilOf() != nil {
		t.Fatal("a message lifted a hold by hand")
	}
}

// A hold until cleared is loud: `lane route`'s skip and a start's skip say so and name `lane quota clear <key>` and
// `lane quota mark <key> --until <ISO>`; `lane quota` shows the harness's own message, its line only, bounded.
func TestAHoldUntilClearedSaysSoAndKeepsItsMessage(t *testing.T) {
	q := newQuotaFixture(t)
	long := quotaCodex + " " + strings.Repeat("x", 400) + "\nsecond line of the screen"
	q.record("lane-c", map[string]any{"kind": "codex", "backend": "herdr"})
	QuotaOnFailure("lane-c", long, "wait")
	marker := ActiveMarker("codex", "", nil)
	limits, _ := jsonvalue.List(marker.Value("limits"))
	message := limits[0].(*jsonvalue.Object).Str("message")
	if marker.Value("until") != nil || len([]rune(message)) != HeldMessageMax || !strings.HasPrefix(message, quotaCodex) ||
		strings.Contains(message, "second line") {
		t.Fatal(marker)
	}
	if kept := HeldMessage(quotaCodex + "\n  token: never this line"); kept != quotaCodex {
		t.Error("only the message's line is kept:", kept)
	}
	loud := "until cleared (held until cleared: no reset its message stated could be read; lane quota clear codex lifts it, " +
		"lane quota mark codex --until <ISO> sets its reset)"
	if got := MarkerText(marker); got != "quota marker codex "+loud {
		t.Error(got)
	}
	chain := []Route{{Kind: "codex", Model: ""}, {Kind: "claude", Model: "m-1"}}
	routes, _ := jsonvalue.List(Survey("review", chain, Billing{}, "").Value("routes"))
	if why := routes[0].(*jsonvalue.Object).Str("why"); why != "skipped: quota marker "+loud {
		t.Error(why)
	}
	if listed := q.listing(); !strings.Contains(listed, "  held until cleared (window, no reset stated): "+message+"\n") {
		t.Error(listed)
	}
	os.RemoveAll(QuotaDir())
	WriteMarker("codex", "", nil, "source", "mark", "how", "until cleared, by hand")
	if got := MarkerText(ActiveMarker("codex", "", nil)); got != "quota marker codex until cleared (held until cleared by hand: "+
		"lane quota clear codex lifts it)" {
		t.Error(got)
	}
	stated := now() + 3600
	WriteLimit("codex", "", Window, &stated, "reset time given", "", "cls", Window)
	if got := MarkerText(ActiveMarker("codex", "", nil)); !strings.Contains(got, "held until cleared by hand") {
		t.Error("a hand hold merged with a message is still by hand:", got)
	}
	os.RemoveAll(QuotaDir())
	WriteLimit("codex", "", Window, &stated, "reset time given", "", "cls", Window)
	if got := MarkerText(ActiveMarker("codex", "", nil)); !strings.HasPrefix(got, "quota marker codex until ") ||
		!strings.HasSuffix(got, "(lane quota clear codex lifts it)") || strings.Contains(got, "cleared (") {
		t.Error(got)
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
