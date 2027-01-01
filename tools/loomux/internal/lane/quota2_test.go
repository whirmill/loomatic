package lane

// tools/mux/tests/lane/test_lane_quota.py, part 2: `lane quota mark|list|clear`, a fallback entry skipped on its own
// marker, and a FAILED lane's wait and close on Herdr and Rex.

import (
	"encoding/json"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// fakePi is test_lane_fallback.py's FAKE_PI: its login check answers FAKE_PI_LOGIN.
const fakePi = `#!/bin/sh
echo "pi $*" >> "$FAKE_LOG"
case "${FAKE_PI_LOGIN:-ready}" in
  ready) echo '{"status": "ready"}'; exit 0 ;;
  not_ready) echo '{"status": "not_ready"}'; exit 1 ;;
  invalid) echo '{"status": "invalid"}'; exit 2 ;;
  gone) echo 'node: not found'; exit 127 ;;
  crash) echo "Error: Cannot find module 'undici'" >&2; exit 1 ;;
esac
`

// reviewChain2 is test_lane_fallback.py's REVIEW: a pi route, then an agy one.
const reviewChain2 = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n"

type quotaCommand struct {
	*lifecycle
	table string
}

func newQuotaCommand(t *testing.T) *quotaCommand {
	l := newLifecycle(t)
	writeScript(t, l.bin+"/pi", fakePi)
	return &quotaCommand{l, l.routing(reviewChain2, true)}
}

func (q *quotaCommand) quota(args []string, env ...string) laneRun {
	return q.lane(append([]string{"quota"}, args...), append([]string{q.table}, env...)...)
}

// localISO is seconds from now as a local ISO time without an offset (datetime.fromtimestamp(...).isoformat).
func localISO(seconds float64) string {
	return time.Now().Add(time.Duration(seconds * float64(time.Second))).Format("2006-01-02T15:04:05")
}

// inUTC is seconds from now as an ISO time in UTC, written with Z.
func inUTC(seconds float64) string {
	return time.Now().UTC().Add(time.Duration(seconds * float64(time.Second))).Format("2006-01-02T15:04:05Z")
}

// inOffset is seconds from now as an ISO time at a UTC offset of hours.
func inOffset(seconds, hours float64) string {
	zone := time.FixedZone("", int(hours*3600))
	return time.Now().In(zone).Add(time.Duration(seconds * float64(time.Second))).Format("2006-01-02T15:04:05-07:00")
}

func TestMarkUntilATimeUntilClearedAndUpTo35Days(t *testing.T) {
	q := newQuotaCommand(t)
	soon := localISO(3*3600 + 120)
	if marked := q.quota([]string{"mark", "codex", "--until", soon}); marked.code != 0 || !strings.Contains(marked.stdout, "(in 3h 0") {
		t.Fatal(marked)
	}
	if cleared := q.quota([]string{"mark", "claude", "--until-cleared"}); cleared.code != 0 ||
		!strings.Contains(cleared.stdout, "claude: marked out of quota until cleared") {
		t.Fatal(cleared)
	}
	if longest := q.quota([]string{"mark", "review", "--hours", "840"}); longest.code != 0 || !strings.Contains(longest.stdout, "(in 840h 00m)") {
		t.Fatal(longest)
	}
	rows := map[string]map[string]any{}
	for _, row := range jsonRows(t, q.quota([]string{"list", "--json"}).stdout) {
		rows[row["key"].(string)] = row
	}
	if rows["claude"]["until"] != nil || rows["claude"]["expired"] != false ||
		math.Abs(rows["codex"]["until"].(float64)-(float64(time.Now().Unix())+3*3600+120)) > 5 ||
		rows["claude"]["how"] != "until cleared, by hand" ||
		!strings.Contains(q.quota(nil).stdout, "claude  until cleared  set by mark: until cleared, by hand") {
		t.Fatalf("%v", rows)
	}
	for _, test := range []struct {
		args  []string
		words string
	}{
		{[]string{"mark", "codex", "--hours", "2", "--until-cleared"}, "not --hours and --until-cleared"},
		{[]string{"mark", "codex", "--until", soon, "--until-cleared"}, "not --until and --until-cleared"},
		{[]string{"mark", "codex", "--until", "tomorrow"}, "is no ISO time"},
		{[]string{"mark", "codex", "--until", "2020-01-01T00:00"}, "between 5 min and 35 days from now"},
		{[]string{"mark", "codex", "--until", inUTC(240)}, "between 5 min and 35 days from now"},
		{[]string{"mark", "codex", "--until", inOffset(240, 1)}, "between 5 min and 35 days from now"},
		{[]string{"mark", "codex", "--until", localISO(36 * 86_400)}, "between 5 min and 35 days from now"},
		{[]string{"list", "--until-cleared"}, "takes no key and no --hours, --until or --until-cleared"},
		{[]string{"clear", "--until", soon}, "quota clear takes no --hours, --until or --until-cleared"},
	} {
		if refused := q.quota(test.args); refused.code != 1 || !strings.Contains(refused.stderr, test.words) {
			t.Errorf("%v: %s", test.args, refused)
		}
	}
	if done := q.quota([]string{"clear", "claude"}); !strings.Contains(done.stdout, "claude: quota marker cleared") {
		t.Error(done)
	}
}

func TestMarkUntilATimeWithAnOffsetOrZ(t *testing.T) {
	q := newQuotaCommand(t)
	// Each until is seconds from asked, the time its ISO string is written, not from the check after the mark and list
	// (several seconds on a slow, -race machine, #425).
	asked := float64(time.Now().Unix())
	for _, test := range []struct {
		until string
		at    float64
	}{{inUTC(3*3600 + 120), 3*3600 + 120}, {inOffset(7200, 1), 7200}, {inOffset(400, -5.5), 400}} {
		if marked := q.quota([]string{"mark", "codex", "--until", test.until}, "TZ=Pacific/Auckland"); marked.code != 0 {
			t.Fatal(marked)
		}
		rows := jsonRows(t, q.quota([]string{"list", "--json"}).stdout)
		if len(rows) != 1 || math.Abs(rows[0]["until"].(float64)-(asked+test.at)) > 5 {
			t.Errorf("%s: %v", test.until, rows)
		}
	}
	if done := q.quota([]string{"mark", "codex", "--until-cleared"}); !strings.Contains(done.stdout, "marked out of quota until cleared: "+
		"lane start --role skips that route in its role's chain until it is cleared (lane quota clear codex)") {
		t.Error(done)
	}
}

func TestAFallbackEntryWithItsOwnMarkerIsSkippedToo(t *testing.T) {
	q := newQuotaCommand(t)
	q.quota([]string{"mark", "review", "--hours", "1"})
	q.quota([]string{"mark", "agy/gemini-4-neon-high", "--hours", "2"})
	start := []string{"--role", "review", "--author", "other", "--cwd", q.cwd}
	refused := q.start("rev-q", start, q.table)
	if refused.code != 1 || !strings.Contains(refused.stderr, "role review: every route of its chain is skipped: pi / google-ai-ultra/"+
		"gemini-4-neon / high (quota marker pi/google-ai-ultra/gemini-4-neon until") || !regexp.MustCompile(`; agy / gemini-4-neon-high `+
		`\(quota marker agy/gemini-4-neon-high until \S+ \S+ \(in [12]h \d+m\) \(lane quota clear agy/gemini-4-neon-high lifts it\)\); `+
		`nothing was started`).MatchString(refused.stderr) || strings.Contains(refused.stdout, "FALLBACK") ||
		strings.Contains(fileText(q.calls), "agy models") || len(q.callsOf("tab create")) != 0 || exists(q.lanes()+"/rev-q/.meta/lane.json") {
		t.Fatal(refused)
	}
	if forced := q.start("rev-q", append(start, "--route", "2"), q.table); forced.code != 0 ||
		!strings.Contains(forced.stdout, "warning: quota marker agy/gemini-4-neon-high until ") ||
		!strings.Contains(forced.stdout, "names this route; starting it anyway (--route 2)") {
		t.Fatal(forced)
	}
	q.quota([]string{"clear", "agy/gemini-4-neon-high"})
	if again := q.start("rev-r", start, q.table); again.code != 0 || !strings.Contains(again.stdout, "FALLBACK: role review: pi / "+
		"google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high "+
		"(quota marker") {
		t.Error(again)
	}
}

func TestAFailedUnknownLaneClosesWithoutForce(t *testing.T) {
	l := newLifecycle(t)
	if started := l.start("lane-f", l.cwdArgs("codex"), "FAKE_STATUS=unknown"); started.code != 0 {
		t.Fatal(started)
	}
	closed := l.lane([]string{"close", "lane-f"}, "FAKE_SCREEN=error")
	rows := usageRowsOf(l.lanes(), "lane-f")
	if closed.code != 0 || !strings.Contains(closed.stdout, "lane-f: pane w1:p2 closed and released") || rows[len(rows)-1].Has("forced") {
		t.Error(closed)
	}
}

func TestAWorkingLaneWithAnErrorLineOnScreenStillRefusesClose(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-w", l.cwdArgs("codex"), "FAKE_STATUS=working")
	if refused := l.lane([]string{"close", "lane-w"}, "FAKE_SCREEN=error"); refused.code != 1 ||
		!strings.Contains(refused.stdout, "lane-w: still working") || len(l.callsOf("pane close")) != 0 {
		t.Error(refused)
	}
}

func TestAWaitWithoutAFileFailsASilentLaneOnItsBannerAndSetsItsMarker(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-q", l.cwdArgs("codex"), "FAKE_STATUS=working")
	waited := l.lane([]string{"wait", "lane-q", "--timeout-min", "2"}, "FAKE_SETTLES_TO=unknown", "FAKE_SCREEN=banner", "FAKE_BANNER="+quotaCodex)
	found, _ := filepath.Glob(l.lanes() + "/.quota/*.json")
	marker := map[string]any{}
	if len(found) == 1 {
		json.Unmarshal([]byte(fileText(found[0])), &marker)
	}
	if !strings.Contains(waited.stdout, "settled on a harness error") || !strings.Contains(waited.stdout,
		"QUOTA: codex reports Codex usage limit; marker set until") || len(found) != 1 || marker["line"] != quotaCodex {
		t.Error(waited, found)
	}
}

func TestCloseWaitTakesASilentLaneSettledOnItsErrorAsSettled(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-z", l.cwdArgs("codex"), "FAKE_STATUS=working")
	closed := l.lane([]string{"close", "lane-z", "--wait", "--timeout-min", "0.05"}, "FAKE_SETTLES_TO=unknown", "FAKE_SCREEN=error")
	if closed.code != 0 || !strings.Contains(closed.stdout, "lane-z: pane w1:p2 closed and released") || strings.Contains(closed.stdout, "(--force)") {
		t.Error(closed)
	}
}

func TestASilentHarnessOnItsBannerFailsSetsItsMarkerAndClosesWithoutForce(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-c", "codex", "silent")
	f.nameResult("lane-c", f.tmp+"/result.md")
	f.constants["mux_lane.backend_rex.SUBMIT_S"] = 1
	f.constants["mux_lane.config.RESUME_S"] = 0.3 // the unconfirmed send's resume guard: the silent harness never works (#523)
	done := f.lane([]string{"send", "lane-c", "banner:" + quotaCodex, "--timeout-min", "1"})
	delete(f.constants, "mux_lane.backend_rex.SUBMIT_S")
	delete(f.constants, "mux_lane.config.RESUME_S")
	found, _ := filepath.Glob(f.lanes + "/.quota/*.json")
	marker := map[string]any{}
	if len(found) == 1 {
		json.Unmarshal([]byte(fileText(found[0])), &marker)
	}
	if !strings.Contains(done.stdout, "settled on a harness error") || !strings.Contains(done.stdout,
		"QUOTA: codex reports Codex usage limit; marker set until") || marker["key"] != "codex" || marker["origin"] != "screen" ||
		marker["line"] != quotaCodex {
		t.Fatal(done, marker)
	}
	closed := f.lane([]string{"close", "lane-c"})
	if _, still := f.rexState()["blocks"].(map[string]any)[record["pane_id"].(string)]; closed.code != 0 ||
		strings.Contains(closed.stdout, "(--force)") || still {
		t.Error(closed)
	}
}
