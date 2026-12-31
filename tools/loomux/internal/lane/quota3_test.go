package lane

// Quota markers' resets and limits (#480 step 1) and agy's quota error on Rex (#503): each harness's recorded quota
// message, the reset it states in its listed template only, fail closed without one, a short window and a weekly limit
// kept apart, and a remote lane's quota failure recorded on the forwarded wait and watch.

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the zones the recorded messages name, whatever this machine's zoneinfo holds

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// The recorded messages (#480, #503): agy's as Rex's root record held it (review-lane-status-502, tuxedo, 2026-12-24
// 16:49; agy's own log has the same text) and Claude's weekly limit (a Claude Code session's API error, 2026-11-30).
const (
	rexAgyQuota  = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 5h34m51s."
	claudeWeekly = "⎿ You've hit your weekly limit · resets 12am (Europe/Rome)"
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

// agy's banner with its reset (the recorded text, its Go duration), and Claude's weekly limit with its reset.
func agyBanner2(reset string) string {
	return "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in " + reset + "."
}

func claudeResets(reset string) string { return "⎿ You've hit your weekly limit · resets " + reset }

// A Claude clock-time reset is the next such moment after the message, in the zone it names (#480); its date form
// (observed in /usage) is that day's, this year's or the next's, within the weekly limit's horizon. The rows are
// keyed by harness, source and class: the same text from another harness, source or limit states no reset.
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
	}{{claudeWeekly, "2026-11-30 06:38:22", "2026-12-01 00:00:00"},
		{claudeResets("1:30pm (Europe/Rome)"), "2026-12-24 10:00:00", "2026-12-24 13:30:00"},
		{claudeResets("1:30pm (Europe/Rome)"), "2026-12-24 13:30:00", "2026-12-25 13:30:00"},
		{claudeResets("Dec 27 at 11pm (Europe/Rome)"), "2026-12-24 17:00:00", "2026-12-27 23:00:00"},
		{claudeResets("12pm (Europe/Rome)"), "2026-12-24 17:00:00", "2026-12-25 12:00:00"},
		{claudeResets("1:30pm (UTC)"), "2026-12-24 10:00:00", "2026-12-24 14:30:00"},
		{"  " + claudeResets("11pm (America/Argentina/Buenos_Aires)") + " ", "2026-12-24 10:00:00", "2026-12-25 03:00:00"}} {
		got := StatedReset("claude", Screen, Weekly, test.text, at(test.now))
		if got == nil || *got != at(test.want) {
			t.Errorf("%q at %s: %v, want %s", test.text, test.now, got, test.want)
		}
	}
	for _, text := range []string{claudeResets("12am (Mars/Olympus)"), claudeResets("13pm (UTC)"), claudeResets("0am (UTC)"),
		claudeResets("10:60pm (UTC)"), claudeResets("Feb 30 at 1am (UTC)"), claudeResets("Dec 0 at 1am (UTC)"),
		claudeResets("Dec 32 at 1am (UTC)"), claudeResets("Jan 10 at 1am (UTC)"), "no reset here"} {
		if got := StatedReset("claude", Screen, Weekly, text, at("2026-12-24 10:00:00")); got != nil {
			t.Errorf("%q: %v", text, *got)
		}
	}
	// a date past is next year's, beyond the weekly limit's horizon: unknown, never held a year (advice point 7)
	if got := StatedReset("claude", Screen, Weekly, claudeResets("Dec 27 at 11pm (Europe/Rome)"), at("2026-12-28 09:00:00")); got != nil {
		t.Errorf("a stale date: %v", *got)
	}
	for _, key := range [][3]string{{"claude", Screen, Window}, {"claude", Structured, Weekly}, {"agy", Screen, Weekly},
		{"codex", Screen, Weekly}} {
		if got := StatedReset(key[0], key[1], key[2], claudeWeekly, at("2026-12-24 10:00:00")); got != nil {
			t.Errorf("%v: %v", key, *got)
		}
	}
	if got := StatedReset("agy", Structured, Window, rexAgyQuota, 1_000_000); got == nil || *got != 1_000_000+5*3600+34*60+51 {
		t.Errorf("agy's record: %v", got)
	}
	if got := StatedReset("agy", Screen, Window, "⚠\ufe0f "+rexAgyQuota, 1_000_000); got == nil || *got != 1_000_000+5*3600+34*60+51 {
		t.Errorf("agy's banner with its variation selector: %v", got)
	}
}

// A message states its reset only in a listed template, matched in full (#510 round 3): every case of the two reviews
// and their near misses, in each row's own frame, states no reset, alone and as a second unit beside a readable one
// (the tripwire), so its marker holds until cleared.
func TestAResetIsReadOnlyInAListedTemplateInFull(t *testing.T) {
	at := epochOf(time.Date(2026, 12, 24, 10, 0, 0, 0, rome(t)))
	agyTails := []string{"2h 30min", "2h 30 minutes", "1d 5 hours", "2h and 30m", "1d, 12h", "5h + 30m", "5m-30m", "5m–30m",
		"5m to 30m", "5m/30m", "5h٣٠m", "5m٥", "5h 34m 51s", "5H34M51S", "5h34m51.5s", "5h34m51sx", "5h60m0s", "5h0m60s",
		"34m60s", "1d5h0m0s", "5h34m", "5h", "~42 min", "3 hours", "168h0m1s", ""}
	claudeTails := []string{"5pm (UTC-08:00)", "12am (GMT-08:00)", "12am (Pacific Time)", "10:24:59 PM (UTC)x", "5:00 PM UTC",
		"5:00 PM PT", "5 amounts", "12:345", "5pm (UTC) on Dec 27", "5pm (UTC) tomorrow", "5pm (UTC) - 8pm (UTC)",
		"5pm (UTC)-8pm (UTC)", "5pm (UTC) to 8pm (UTC)", "5pm (UTC)-08:00", "5pm (UTC) -08:00", "5pm (UTC)٥",
		"10:24:59.123 PM (UTC)", "22:24:59.500Z", "22:24:59.000 (UTC)", "5:00 PM, UTC", "5pm, Dec 27 (Europe/Rome)", "5pm–8pm",
		"5pm – 8pm", "10:00–12:00", "5:00 PM (UTC", "5:00 PM ()", "5pm (Local)", "5pm (utc)", "5pm (europe/rome)",
		"5pm (Europe/rome)", "5pm (Europe/Nowhere)", "5pm Europe/Rome", "5pm (CET)", "5pm (EST)", "5pm (Etc/UTC)",
		"5pm (right/UTC)", "5pm (posix/Europe/Rome)", "5pm (localtime)", "5pm (Z)", "5pm (GMT+1)", "5pm (+01:00)", "5PM (UTC)",
		"5 pm (UTC)", "5p.m. (UTC)", "5pm  (UTC)", "5pm(UTC)", "5pm (UTC).", "5:0pm (UTC)", "5:00:00pm (UTC)", "17:00 (UTC)",
		"5 (UTC)", "5pm", "12am", "Monday at 9am (UTC)", "December 27 at 11pm (Europe/Rome)", "Dec 27th at 11pm (Europe/Rome)",
		"Dec 27, at 11pm (Europe/Rome)", "dec 27 at 11pm (Europe/Rome)", "Dec 27 11pm (Europe/Rome)",
		"Dec 27, 2026 at 11pm (UTC)", "in 2h", "in 3 hours", "12am (Europe/Rome) and resets 5pm UTC",
		"12am (Europe/Rome) · try again later", "12am (Europe/Rome) (UTC)", "Dec 27 at 11pm (Europe/Rome).",
		"Dec 27 at 11pm (Europe/Rome) or later", ""}
	type frame struct{ kind, source, class, readable string }
	var misses []struct {
		frame
		text string
	}
	add := func(f frame, text string) {
		misses = append(misses, struct {
			frame
			text string
		}{f, text})
	}
	agyScreen, agyRecord := frame{"agy", Screen, Window, agyBanner2("1h0m0s")}, frame{"agy", Structured, Window, rexAgyQuota}
	claude := frame{"claude", Screen, Weekly, claudeResets("11pm (Europe/Rome)")}
	for _, tail := range agyTails {
		add(agyScreen, agyBanner2(tail))
		add(agyRecord, strings.TrimPrefix(agyBanner2(tail), "⚠ "))
	}
	for _, tail := range claudeTails {
		add(claude, claudeResets(tail))
	}
	for _, text := range []string{agyBanner2("5h34m51s") + ".", strings.TrimSuffix(agyBanner2("5h34m51s"), "."),
		"⚠ Individual quota reached. Resets in 5h34m51s.", "⚠ individual quota reached. please upgrade your subscription to " +
			"increase your limits. resets in 5h34m51s.", "⚠ Individual quota reached.  Please upgrade your subscription to " +
			"increase your limits. Resets in 5h34m51s.", agyBanner2("5h34m51s") + " Learn more", "Resets in 2h 30min", "⚠ Note: " + rexAgyQuota, "⚠ " + rexAgyQuota + " " + rexAgyQuota} {
		add(agyScreen, text)
	}
	for _, text := range []string{claudeWeekly + ".", "⎿ You've hit your weekly limit - resets 12am (Europe/Rome)",
		"⎿ You’ve hit your weekly limit · resets 12am (Europe/Rome)", "⎿ You've hit your weekly limit ∙ resets 12am (Europe/Rome)",
		"⎿ You've hit your weekly limit · Resets 12am (Europe/Rome)", "⎿ You've hit your weekly limit, resets 12am (Europe/Rome)",
		"⎿ You've hit your usage limit · resets 12am (Europe/Rome)", "⎿ You've hit your weekly limit · try again at 12am (UTC)",
		"⎿ Note: You've hit your weekly limit · resets 12am (Europe/Rome)",
		"⎿ Note: You've hit your weekly limit · resets Dec 27 at 5pm (UTC)", "⎿ " + claudeWeekly} {
		add(claude, text)
	}
	for _, miss := range misses {
		readable := StatedReset(miss.kind, miss.source, miss.class, miss.readable, at)
		if readable == nil {
			t.Fatalf("%v: its readable unit", miss.frame)
		}
		for _, text := range []string{miss.text, miss.readable + "\n" + miss.text, miss.text + "\n" + miss.readable} {
			if strings.TrimSpace(text) == "" {
				continue
			}
			if got := StatedReset(miss.kind, miss.source, miss.class, text, at); got != nil {
				t.Errorf("%s %q: %v (a guess)", miss.kind, text, *got)
			}
			if until, how := Expiry(miss.kind, miss.source, text, at, miss.class); until != nil ||
				how != "no reset time given: "+miss.class+", held until cleared" {
				t.Errorf("%s %q: %v %q", miss.kind, text, until, how)
			}
		}
	}
	// no row of Codex's, and of Pi's only its own ChatGPT usage-limit wording (#644, read from Pi 1.12.0's source on the
	// coordinator's decision): any other reset, however plain, is none (no recorded sample, #480)
	piChatGPT := "You have hit your ChatGPT usage limit (plus plan). Try again in ~42 min."
	for _, test := range [][3]string{{"pi", Structured, Window}, {"pi", Structured, Monthly}, {"codex", Screen, Window},
		{"claude", Screen, Window}} {
		for _, text := range []string{piChatGPT, "quota exceeded, resets in 45s", "■ You’ve hit your usage limit. Try again in 2 hours.",
			"⎿ You've hit your limit · resets 3pm", rexAgyQuota, claudeWeekly} {
			got := StatedReset(test[0], test[1], test[2], text, at)
			if test == [3]string{"pi", Structured, Window} && text == piChatGPT {
				if got == nil || *got != at+43*60 {
					t.Errorf("%v %q: %v, want Pi's own template", test, text, got)
				}
				continue
			}
			if got != nil {
				t.Errorf("%v %q: %v", test, text, *got)
			}
		}
	}
}

// A zone is a reset's only if it is byte for byte one of the checked-in table's, decided before any loader (#510
// round 3, B2): with a loader that loads every name (macOS's case-insensitive zoneinfo loads "utc"), the unlisted
// ones are still no reset; a listed one the loader refuses (no tzdata here) is none either.
func TestAZoneIsListedByteForByteBeforeAnyLoader(t *testing.T) {
	saved := loadZone
	t.Cleanup(func() { loadZone = saved })
	var loaded []string
	loadZone = func(name string) (*time.Location, error) {
		loaded = append(loaded, name)
		return time.UTC, nil
	}
	at := epochOf(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))
	for _, zone := range []string{"utc", "europe/rome", "Europe/rome", "EUROPE/ROME", "right/UTC", "posix/UTC", "CET", "EST", "GMT",
		"Etc/UTC", "Etc/GMT+1", "localtime", "Local", "US/pacific", "Europe/Rome ", " UTC", "Z", "UTC+1"} {
		if got := StatedReset("claude", Screen, Weekly, claudeResets("11pm ("+zone+")"), at); got != nil {
			t.Errorf("%q: %v", zone, *got)
		}
	}
	if len(loaded) != 0 {
		t.Errorf("the loader asked for an unlisted zone: %v", loaded)
	}
	for _, zone := range []string{"UTC", "Europe/Rome", "US/Pacific", "America/Port-au-Prince", "Africa/Dar_es_Salaam"} {
		if got := StatedReset("claude", Screen, Weekly, claudeResets("11pm ("+zone+")"), at); got == nil ||
			*got != at+13*3600 {
			t.Errorf("%q: %v", zone, got)
		}
	}
	loadZone = func(string) (*time.Location, error) { return nil, os.ErrNotExist }
	if got := StatedReset("claude", Screen, Weekly, claudeWeekly, at); got != nil {
		t.Errorf("a listed zone this machine cannot load: %v", *got)
	}
}

// The zone table is UTC and the tz database's Area/Location names only, sorted for its binary search, and each loads.
func TestTheZoneTableIsSortedAndEveryEntryLoads(t *testing.T) {
	if !sort.StringsAreSorted(ianaZones) || len(ianaZones) < 400 {
		t.Fatal(len(ianaZones))
	}
	for index, name := range ianaZones {
		if index > 0 && ianaZones[index-1] == name {
			t.Error("twice:", name)
		}
		if name != "UTC" && (!strings.Contains(name, "/") || strings.HasPrefix(name, "Etc/") || strings.HasPrefix(name, "posix/") ||
			strings.HasPrefix(name, "right/")) {
			t.Error("not a listed name:", name)
		}
		if _, err := time.LoadLocation(name); err != nil {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"UTC", "Europe/Rome", "America/Argentina/Buenos_Aires", "US/Pacific"} {
		if !zoneListed(name) {
			t.Error("missing:", name)
		}
	}
}

// Several units of one message that each state a reset: the latest wins (#510 review, S1); a unit naming no reset is
// none of them, and a unit naming one no template reads makes the whole message's reset unknown.
func TestTheLatestResetOfAMessagesUnitsWins(t *testing.T) {
	later := strings.Replace(rexAgyQuota, "5h34m51s", "58h18m25s", 1)
	for _, text := range []string{rexAgyQuota + "\n" + later, later + "\n" + rexAgyQuota, rexAgyQuota + "\nError ID: 7f3c2a\n" + later} {
		if got := StatedReset("agy", Structured, Window, text, 1_000_000); got == nil || *got != 1_000_000+209_905 {
			t.Errorf("%q: %v", text, got)
		}
	}
	for _, text := range []string{rexAgyQuota + "\nResets in 2h 30min", later + "\nTry again in 3 days", rexAgyQuota + "\nThe reset failed"} {
		if got := StatedReset("agy", Structured, Window, text, 1_000_000); got != nil {
			t.Errorf("%q: %v", text, *got)
		}
	}
	// The tripwire reads the unread units joined, their spaces collapsed (#510 round 3 review, S1): a "try again" split
	// across lines, by a run of spaces, a tab or a no-break space, before or after the readable unit.
	for _, tail := range []string{"Weekly limit reached. Please try\nagain in 3 days.", "Please try\n\n  again in 3 days.",
		"Try  again in 3 days.", "Try\tagain in 3 days.", "Try\u00a0again in 3 days.", "Try \u2003 again in 3 days."} {
		for _, text := range []string{rexAgyQuota + "\n" + tail, tail + "\n" + rexAgyQuota} {
			if got := StatedReset("agy", Structured, Window, text, 1_000_000); got != nil {
				t.Errorf("%q: %v", text, *got)
			}
		}
	}
}

// A unit its row matches but cannot read (a field out of range, a reset beyond the row's horizon) voids the message's
// reset by itself, whatever its wording (#510 round 3 review, N1): a row whose words name no reset (the tripwire's) is
// no way around it.
func TestAMatchedUnitItsRowCannotReadVoidsTheReset(t *testing.T) {
	saved := resetTemplates
	t.Cleanup(func() { resetTemplates = saved })
	resetTemplates = append(slices.Clone(saved), resetTemplate{Kind: "agy", Class: Window, Sources: []string{Structured},
		Pattern: regexp.MustCompile(`^Available in ` + agyDuration + `\.$`), Read: readDuration, HorizonS: 3600,
		Recorded: "a test row whose words name no reset"})
	at := 1_000_000.0
	if got := StatedReset("agy", Structured, Window, rexAgyQuota+"\nAvailable in 30m0s.", at); got == nil || *got != at+20_091 {
		t.Fatalf("a readable test unit beside the banner: %v", got)
	}
	for _, unit := range []string{"Available in 2h0m0s.", "Available in 5h60m0s.", "Available in 0h0m60s."} {
		for _, text := range []string{unit, rexAgyQuota + "\n" + unit, unit + "\n" + rexAgyQuota} {
			if got := StatedReset("agy", Structured, Window, text, at); got != nil {
				t.Errorf("%q: %v", text, *got)
			}
		}
	}
	// and the listed rows: a field out of range or beyond the horizon beside a readable unit
	for _, text := range []string{rexAgyQuota + "\n" + strings.Replace(rexAgyQuota, "5h34m51s", "5h60m0s", 1),
		rexAgyQuota + "\n" + strings.Replace(rexAgyQuota, "5h34m51s", "168h0m1s", 1)} {
		if got := StatedReset("agy", Structured, Window, text, at); got != nil {
			t.Errorf("%q: %v", text, *got)
		}
	}
}

// A clock time across DST, a leap day and the year's end (#510 review, S2): a repeated hour takes its later instant, an
// hour DST skips and a day a year lacks are no reset, a date or a midnight after the year's end is next year's.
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
	// West of UTC time.Date gives a repeated hour's earlier instant (east of it, as in Rome, the later): 01:30 EST.
	newYork := epochOf(time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC))
	eastern, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		reset string
		at    float64
		want  *float64
	}{{"2:30am (Europe/Rome)", wall("2026-10-25 00:30"), &fallBack},
		{"Oct 25 at 2:30am (Europe/Rome)", wall("2026-10-20 12:00"), &fallBack},
		{"1:30am (America/New_York)", epochOf(time.Date(2026, 11, 1, 0, 30, 0, 0, eastern)), &newYork},
		{"Nov 1 at 1:30am (America/New_York)", wall("2026-10-28 12:00"), &newYork},
		{"Mar 28 at 2:30am (Europe/Rome)", wall("2027-03-25 12:00"), nil}, // DST skips 02:00-03:00
		{"2:30am (Europe/Rome)", wall("2027-03-28 00:30"), nil},
		{"Feb 29 at 11pm (Europe/Rome)", wall("2028-02-25 12:00"), ptr(wall("2028-02-29 23:00"))},
		{"Feb 29 at 11pm (Europe/Rome)", wall("2027-02-25 12:00"), nil}, // 2027 has none
		{"Feb 29 at 11pm (Europe/Rome)", wall("2028-02-29 23:30"), nil}, // next leap day: 2032
		{"Feb 29 at 11pm (Europe/Rome)", wall("2027-03-01 12:00"), nil}, // 2028's: beyond the horizon
		{"Jan 2 at 11pm (Europe/Rome)", wall("2026-12-28 09:00"), ptr(wall("2027-01-02 23:00"))},
		{"12am (Europe/Rome)", wall("2026-12-31 23:30"), ptr(wall("2027-01-01 00:00"))}} {
		got := StatedReset("claude", Screen, Weekly, claudeResets(test.reset), test.at)
		if (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
			t.Errorf("%q at %v: %v, want %v", test.reset, test.at, got, test.want)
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
	// a refreshed hold (#510 round 2, S1): a newer message stating no reset replaces the older hold, its set and its
	// message, so the reset of a message between the two, taken later from another machine, never lifts it
	os.RemoveAll(QuotaDir())
	q.failed("codex", "herdr", quotaCodex, "")
	forwarded := func(until any, set float64, message string) *jsonvalue.Object {
		limit := jsonvalue.NewObject("cls", Window, "until", until, "how", "from there", "set", set)
		if message != "" {
			limit.Set("message", message)
		}
		return jsonvalue.NewObject("key", "codex", "kind", "codex", "until", until, "set", set, "cls", Window, "how", "from there",
			"limits", []any{limit})
	}
	refreshed := now() + 10
	applyQuota(jsonvalue.NewObject("quota", []any{forwarded(nil, refreshed, "■ You’ve hit your usage limit again")}))
	limits, _ := jsonvalue.List(ActiveMarker("codex", "", nil).Value("limits"))
	if len(limits) != 1 || floatOf(limits[0].(*jsonvalue.Object).Value("set")) != refreshed ||
		limits[0].(*jsonvalue.Object).Str("message") != "■ You’ve hit your usage limit again" {
		t.Fatal("a newer hold of the same limit is the one kept", limits)
	}
	applyQuota(jsonvalue.NewObject("quota", []any{forwarded(reset(), refreshed-5, "")}))
	if untilOf() != nil {
		t.Fatal("a reset older than the refreshed hold lifted it")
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
	if line := QuotaLine("pi", Structured, "429 Too Many Requests\ninsufficient_quota: you exceeded your plan\nrequest id: r-1"); line !=
		"insufficient_quota: you exceeded your plan" {
		t.Error("the line its detector matched is kept (#510 round 2, N2):", line)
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
