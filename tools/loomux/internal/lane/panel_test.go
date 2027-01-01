package lane

// #645: an owner-requested panel seat, `lane start --role review --panel-vendor V`: the walk over vendor V's own
// subscription entries of the role's chain, the authors' vendor included, recorded and shown as a seat, never forwarded
// or placed; rerouted as a seat of its vendor (#651). In process on both fakes (startengine_test.go); the forwarded and placed starts on the process
// fixtures. panel_plan_test.go: the plan's own functions.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// panelChain has two anthropic claude entries, the second flagged (#415), and one more on Pi; one google and one openai
// subscription entry; and a metered google one, whatever metered says.
const panelChain = "[billing]\nmetered = \"allow\"\n\n[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\n" +
	"model = \"google/gemini-4-carbon\"\n\n[roles.writer]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\n\n" +
	"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-fable-5-2\"\neffort = \"high\"\nsame_vendor_fallback = true\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter-alt/google/gemini-4-carbon\"\n"

const sameVendorSeat645 = "NOTE: same-vendor panel seat: never the cross-vendor review"

// seat starts name as a panel seat of vendor for work of authors.
func (e *engine) seat(checks *loginChecks, name, vendor, authors string, flags ...string) (int, string, string) {
	e.t.Helper()
	return e.start(checks, name, append([]string{"--role", "review", "--author", authors, "--panel-vendor", vendor}, flags...)...)
}

// panelRecord is the lane's record's seat and route, as JSON.
func (e *engine) panelRecord(lane string) (seat, route string) {
	e.t.Helper()
	record := e.startRecord(lane)
	return jsonvalue.Dump(record.Value("panel_seat")), jsonvalue.Dump(record.Value("route"))
}

func TestAPanelSeatStartsOnItsVendorsFirstSubscriptionRoute(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		for _, test := range []struct {
			name, vendor, authors, model string
			seat, route, line            string
			same                         bool
		}{
			// Entry 1, of the authors' vendor: no skip, no reordering, its record there all the same.
			{"rev-a", "anthropic", "anthropic", "claude-opus-5-5", `{"vendor": "anthropic", "same_vendor": true}`,
				`{"index": 1, "of": 6, "skipped": [], "panel_primary": 1}`,
				"panel seat anthropic: route 1/6; vendor anthropic's subscription entries: routes 1, 4, 5\n", true},
			// A later entry: the ones before it are of other vendors, no skips; the metered entry 6 is no candidate.
			{"rev-g", "google", "anthropic", "google-ai-ultra/gemini-4-neon", `{"vendor": "google", "same_vendor": false}`,
				`{"index": 2, "of": 6, "skipped": [], "panel_primary": 2}`,
				"panel seat google: route 2/6; vendor google's subscription entries: route 2\n", false},
			// Two distinct author vendors: the seat is compared with each; V is trimmed and lower-cased.
			{"rev-o", " OpenAI ", "anthropic,google", "openai-codex/gpt-6.2-sol", `{"vendor": "openai", "same_vendor": false}`,
				`{"index": 3, "of": 6, "skipped": [], "panel_primary": 3}`,
				"panel seat openai: route 3/6; vendor openai's subscription entries: route 3\n", false},
			{"rev-s", "google", "anthropic,google", "google-ai-ultra/gemini-4-neon", `{"vendor": "google", "same_vendor": true}`,
				`{"index": 2, "of": 6, "skipped": [], "panel_primary": 2}`, "panel seat google: route 2/6; ", true},
		} {
			code, out, errs := e.seat(checks, test.name, test.vendor, test.authors)
			seat, route := e.panelRecord(test.name)
			if code != 0 || !strings.Contains(out, test.line) || strings.Contains(out, "FALLBACK") ||
				strings.Contains(out, sameVendorSeat645+"\n") != test.same || seat != test.seat || route != test.route {
				t.Errorf("%s: %d %s%s; seat %s, route %s", test.name, code, out, errs, seat, route)
				continue
			}
			record := e.startRecord(test.name)
			if record.Value("model") != test.model || strings.Join(textList(record.Value("authors")), ",") != test.authors {
				t.Errorf("%s: %s", test.name, jsonvalue.Dump(record))
			}
		}
	})
}

// quotaBackend is the fake whose harness comes up on Claude's usage limit when started on model.
type quotaBackend struct {
	*fakeLane
	model string
}

func (q *quotaBackend) StartAgent(name, kind, pane string, env [][2]string, argv []string) error {
	if err := q.fakeLane.StartAgent(name, kind, pane, env, argv); err != nil || !contains(argv, q.model) {
		return err
	}
	return StartupError(name, "⎿ You've hit your usage limit")
}

// The walk stays inside the vendor: a quota marker, a failed login and a startup quota error move it to V's next entry,
// the flagged one as any other, while routes of other vendors are eligible.
func TestAPanelSeatWalksItsVendorsEntriesOnly(t *testing.T) {
	const from = "FALLBACK within anthropic: role review: claude / claude-opus-5-5 / high -> "
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		started := func(name string, index int, line string, skips int) {
			t.Helper()
			code, out, errs := e.seat(checks, name, "anthropic", "anthropic")
			record := e.startRecord(name)
			route := record.Object("route")
			if code != 0 || !strings.Contains(out, from+line) || strings.Contains(out, "FALLBACK:") ||
				strings.Contains(out, "gemini") || strings.Contains(out, "cross-vendor subscription") ||
				!jsonvalue.Eq(route.Value("index"), index) || !jsonvalue.Eq(route.Value("panel_primary"), 1) ||
				len(objects(route.Value("skipped"))) != skips || route.Has("same_vendor_fallback") || route.Has("note") || route.Has("by") {
				t.Fatalf("%s: %d %s%s; %s", name, code, out, errs, jsonvalue.Dump(record))
			}
		}
		if code, out, errs := e.run("quota", "mark", "claude/claude-opus-5-5", "--hours", "1"); code != 0 {
			t.Fatal(out, errs)
		}
		started("rev-m", 4, "route 4/6 claude / claude-fable-5-2 / high: skipped claude / claude-opus-5-5 / high (quota "+
			"marker claude/claude-opus-5-5 until ", 1)
		e.run("quota", "clear")

		login := preflightRun
		preflightRun = func(argv []string, limit time.Duration, env []string) (int, string, string, error) {
			if argv[0] == "claude" {
				return 1, `{"loggedIn": false}` + "\n", "", nil
			}
			return login(argv, limit, env)
		}
		started("rev-l", 5, "route 5/6 pi / google-ai-ultra/claude-opus-5-5: skipped claude / claude-opus-5-5 / high (login "+
			"check failed: ", 2)
		preflightRun = login

		plain := newBackend
		newBackend = func(string) LaneBackend { return &quotaBackend{e.fake, "claude-opus-5-5"} }
		defer func() { newBackend = plain }()
		started("rev-q", 4, "route 4/6 claude / claude-fable-5-2 / high: skipped claude / claude-opus-5-5 / high (startup "+
			"quota error: claude/claude-opus-5-5 reports Claude usage limit", 1)
		newBackend = plain

		// A seat whose primary is a later entry walks on from that one, never from route 1.
		e.routing(strings.Replace(panelChain, "google-ai-ultra/claude-opus-5-5", "openai-codex/gpt-6.1-terra", 1))
		if code, out, errs := e.run("quota", "mark", "pi/openai-codex/gpt-6.2-sol", "--hours", "1"); code != 0 {
			t.Fatal(out, errs)
		}
		code, out, errs := e.seat(checks, "rev-o", "openai", "anthropic")
		if _, route := e.panelRecord("rev-o"); code != 0 || !strings.Contains(out, "FALLBACK within openai: role review: pi / "+
			"openai-codex/gpt-6.2-sol -> route 5/6 pi / openai-codex/gpt-6.1-terra: skipped pi / openai-codex/gpt-6.2-sol (quota "+
			"marker ") || !strings.HasSuffix(route, `"panel_primary": 3}`) {
			t.Fatal(code, out, errs, route)
		}
	})
}

// One candidate is still a walk: under a quota marker the automatic start is refused, a pin takes it with a warning.
func TestAPanelSeatsSoleMarkedCandidateIsRefusedUnlessPinned(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		if code, out, errs := e.run("quota", "mark", "pi/google-ai-ultra/gemini-4-neon", "--hours", "1"); code != 0 {
			t.Fatal(out, errs)
		}
		code, out, errs := e.seat(checks, "rev-z", "google", "anthropic")
		if code != 1 || !strings.Contains(errs, "no available subscription route of vendor google in role review: skipped pi / "+
			"google-ai-ultra/gemini-4-neon (quota marker ") || len(e.calls("start_agent", "open_lane")) != 0 ||
			e.startRecord("rev-z") != nil {
			t.Fatal(code, out, errs)
		}
		for name, by := range map[string][]string{"rev-n": {"--no-fallback"}, "rev-r": {"--route", "2"}} {
			code, out, errs := e.seat(checks, name, "google", "anthropic", by...)
			if _, route := e.panelRecord(name); code != 0 || !strings.Contains(out, "warning: quota marker ") ||
				!strings.Contains(out, "panel seat google: route 2/6 ("+strings.Join(by, " ")+"); ") ||
				route != `{"index": 2, "of": 6, "skipped": [], "by": "`+strings.Join(by, " ")+`", "panel_primary": 2}` {
				t.Errorf("%v: %d %s%s %s", by, code, out, errs, route)
			}
		}
	})
}

// --route N takes that entry of the vendor, --no-fallback its first one; neither walks on nor says FALLBACK.
func TestAPinnedPanelSeatStartsItsOneRoute(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		for _, test := range []struct {
			name, vendor string
			by           []string
			model, route string
		}{
			{"rev-a", "anthropic", []string{"--route", "4"}, "claude-fable-5-2",
				`{"index": 4, "of": 6, "skipped": [], "by": "--route 4", "panel_primary": 1}`},
			{"rev-b", "anthropic", []string{"--no-fallback"}, "claude-opus-5-5",
				`{"index": 1, "of": 6, "skipped": [], "by": "--no-fallback", "panel_primary": 1}`},
			{"rev-c", "openai", []string{"--no-fallback"}, "openai-codex/gpt-6.2-sol",
				`{"index": 3, "of": 6, "skipped": [], "by": "--no-fallback", "panel_primary": 3}`},
		} {
			code, out, errs := e.seat(checks, test.name, test.vendor, "anthropic", test.by...)
			_, route := e.panelRecord(test.name)
			if code != 0 || strings.Contains(out, "FALLBACK") || route != test.route ||
				e.startRecord(test.name).Value("model") != test.model {
				t.Errorf("%s: %d %s%s %s", test.name, code, out, errs, route)
			}
			// status and result say the pin, never a fallback.
			result := e.result(test.name)
			os.WriteFile(result, []byte("No findings.\nRESULT: done\n"), 0o644)
			line := fmt.Sprintf("route: panel seat %s: route %s/6 (%s)\n", test.vendor,
				jsonvalue.Str(e.startRecord(test.name).Object("route").Value("index")), strings.Join(test.by, " "))
			for _, argv := range [][]string{{"status"}, {"result", test.name, "--file", result}} {
				if code, shown, errs := e.run(argv...); code != 0 || !strings.Contains(shown, line) || strings.Contains(shown, "FALLBACK") {
					t.Errorf("%s %v: %d %s%s, not %q", test.name, argv, code, shown, errs, line)
				}
			}
		}
		preflightRun = func([]string, time.Duration, []string) (int, string, string, error) {
			return 1, `{"loggedIn": false}` + "\n", "", nil
		}
		if code, out, errs := e.seat(checks, "rev-z", "anthropic", "anthropic", "--no-fallback"); code != 1 ||
			!strings.Contains(errs, "claude is not logged in") || e.startRecord("rev-z") != nil {
			t.Error(code, out, errs)
		}
	})
}

func TestAPanelSeatIsRefusedBeforeAnythingIsAskedOrMade(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		seat := func(vendor string, flags ...string) []string {
			return append([]string{"--role", "review", "--author", "anthropic", "--panel-vendor", vendor}, flags...)
		}
		for _, test := range []struct {
			flags []string
			words string
		}{
			{[]string{"--kind", "claude", "--panel-vendor", "google"}, "--panel-vendor needs --role review"},
			{[]string{"--role", "writer", "--panel-vendor", "google"}, "--panel-vendor is a seat of a review: it goes with a " +
				"review-class role only (role writer is of class write)"},
			{[]string{"--role", "review", "--panel-vendor", "google"}, "needs the authors of the work it reviews"},
			{seat("mistral"), "--panel-vendor 'mistral': the vendor is one of anthropic, google, openai"},
			{seat(""), "the vendor is one of anthropic, google, openai"},
			{seat("google", "--kind", "pi"), "drop --kind (--route N picks one of them)"},
			{seat("google", "--model", "google-ai-ultra/gemini-4-neon"), "drop --model"},
			{seat("google", "--effort", "high"), "drop --effort"},
			{seat("google", "--resume", "sess-1"), "drop --resume"},
			{seat("google", "--resume", "sess-1", "--no-fallback"), "drop --resume"},
			{seat("google", "--route", "2", "--effort", "high"), "drop --effort"},
			// The listed Pi review model of #370 is a hand-picked override too.
			{seat("google", "--kind", "pi", "--model", "openrouter-alt/google/gemini-4-carbon"), "drop --kind, --model"},
			{seat("google", "--route", "1"), "--route 1 is no subscription route of vendor google in role review's chain"},
			{seat("google", "--route", "6"), "--route 6 is no subscription route of vendor google"}, // metered
			{seat("google", "--route", "7"), "--route 7 is no subscription route of vendor google"},
			{seat("google", "--route", "0"), "--route 0 is no subscription route of vendor google"},
			{seat("google", "--machine", "box2"), "--panel-vendor runs its seat on this machine only: drop --machine box2"},
		} {
			code, out, errs := e.start(checks, "rev-z", test.flags...)
			e.refusedBefore(t, checks, code, out, errs, test.words, "rev-z")
		}
		// No subscription entry of the vendor: another vendor's is never taken, nor its own metered one.
		e.routing(strings.Replace(panelChain, "google-ai-ultra/gemini-4-neon", "openai-codex/gpt-6.1-terra", 1))
		code, out, errs := e.start(checks, "rev-z", seat("google")...)
		e.refusedBefore(t, checks, code, out, errs, "no available subscription route of vendor google in role review", "rev-z")
	})
}

// A route that is metered by the time it starts is refused, though metered = "allow" would let any other start pay.
func TestAPanelSeatWhoseRouteTurnedMeteredIsRefusedUnderMeteredAllow(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		subscriptions, marker := PISubscriptions, activeMarker
		defer func() { PISubscriptions, activeMarker = subscriptions, marker }()
		// Between the plan and the login check: the walk reads the entry's marker there.
		activeMarker = func(kind, model string, at *float64) *jsonvalue.Object {
			PISubscriptions = []string{"openai-codex"}
			return marker(kind, model, at)
		}
		for _, flags := range [][]string{nil, {"--route", "2"}, {"--no-fallback"}} {
			PISubscriptions = subscriptions
			code, out, errs := e.seat(checks, "rev-z", "google", "anthropic", flags...)
			if code != 1 || !strings.Contains(errs, "a panel seat takes only a subscription route, whatever metered says") ||
				len(checks.asked) != 0 || e.startRecord("rev-z") != nil {
				t.Errorf("%v: %d %s%s", flags, code, out, errs)
			}
		}
	})
}

func TestAPanelSeatIsShownInStatusTheBriefTheResultAndTheQuotaRecovery(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		checks := e.logins()
		e.routing(panelChain)
		if code, out, errs := e.run("quota", "mark", "claude/claude-opus-5-5", "--hours", "1"); code != 0 {
			t.Fatal(out, errs)
		}
		for name, vendor := range map[string]string{"rev-s": "anthropic", "rev-x": "google"} {
			if code, out, errs := e.seat(checks, name, vendor, "anthropic"); code != 0 {
				t.Fatal(code, out, errs)
			}
			same, line := vendor == "anthropic", "panel seat google: route 2/6"
			if same {
				line = "panel seat anthropic: route 4/6, FALLBACK within anthropic from route 1: skipped claude / claude-opus-5-5 " +
					"/ high (quota marker claude/claude-opus-5-5 until "
			}
			shows := func(what, text, prefix string) {
				t.Helper()
				if !strings.Contains(text, prefix+line) || strings.Contains(text, "FALLBACK of role") ||
					strings.Contains(text, sameVendorSeat645) != same {
					t.Errorf("%s %s: %s", name, what, text)
				}
			}
			row := e.statusRows()[name]
			seat, _ := row["panel_seat"].(map[string]any)
			if len(seat) != 2 || seat["vendor"] != vendor || seat["same_vendor"] != same {
				t.Errorf("status --json: %v", row)
			}
			_, status, _ := e.run("status", "--all")
			shows("status", laneBlock(status, name), "  route: ")

			code, out, errs := e.run("brief", name, "--task", briefTask(t, e.base), "--read-only")
			record := e.startRecord(name)
			if code != 0 {
				t.Fatal(code, out, errs)
			}
			header, _, _ := strings.Cut(fileText(record.Str("brief")), "## Objective")
			if !strings.Contains(header, "- Panel seat: "+strings.TrimPrefix(line, "panel seat ")) ||
				strings.Contains(header, "- "+sameVendorSeat645+"\n") != same {
				t.Errorf("%s brief: %s", name, header)
			}

			if code, out, errs := e.run("send", name, "--brief", "--no-wait"); code != 0 {
				t.Fatal(code, out, errs)
			}
			const text = "No findings.\nRESULT: done\n"
			os.WriteFile(record.Str("brief_result"), []byte(text), 0o644)
			_, shown, _ := e.run("result", name)
			shows("result", shown, "route: ")
			if fileText(record.Str("brief_result")) != text {
				t.Errorf("%s: its result file was rewritten", name)
			}

			hint := Recovery(name, record)
			if !strings.Contains(hint, "close it and start a new seat with --panel-vendor "+vendor) ||
				!strings.Contains(hint, "lane reroute "+name+" (it closes "+name+" and starts it again as a seat of vendor "+vendor) {
				t.Errorf("%s recovery: %s", name, hint)
			}
		}
		// Any other lane has no seat.
		if code, out, errs := e.start(checks, "rev-p", "--role", "review", "--author", "anthropic"); code != 0 {
			t.Fatal(code, out, errs)
		}
		if row := e.statusRows()["rev-p"]; row["panel_seat"] != nil {
			t.Error(row)
		}
	})
}

// laneBlock is a lane's lines of a status text.
func laneBlock(status, lane string) string {
	var out []string
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, lane+"  ") || len(out) > 0 && strings.HasPrefix(line, "  ") {
			out = append(out, line)
		} else if len(out) > 0 {
			break
		}
	}
	return strings.Join(out, "\n")
}

// A panel seat's reroute restarts it as a seat of its vendor (#651): on the vendor's next subscription route of the
// chain, its seat recorded again; --route N names one of the vendor's routes only; none left after the failed one, or a
// chain whose failed entry changed, is refused before the close.
func TestAPanelSeatReroutesToASeatOfItsVendor(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		if code, out, errs := e.seat(checks, "rev-a", "anthropic", "anthropic"); code != 0 {
			t.Fatal(code, out, errs)
		}
		// untouched runs the reroute argv and checks it was refused naming words, its record as it was before it.
		untouched := func(what, words string, argv ...string) {
			t.Helper()
			before := jsonvalue.Dump(e.startRecord("rev-a"))
			e.fake.resetCalls()
			code, out, errs := e.run(append([]string{"reroute", "rev-a"}, argv...)...)
			if code != 1 || !strings.Contains(errs, words) || !strings.Contains(errs, "nothing was ") ||
				len(e.calls("close_lane", "open_lane", "start_agent")) != 0 || jsonvalue.Dump(e.startRecord("rev-a")) != before {
				t.Errorf("%s: %d %s%s", what, code, out, errs)
			}
		}
		untouched("another vendor's route", "--route 2 is no subscription route of vendor anthropic", "--route", "2",
			"--reason", "a test")

		e.fake.resetCalls()
		code, out, errs := e.run("reroute", "rev-a", "--reason", "a test")
		seat, route := e.panelRecord("rev-a")
		if code != 0 || !strings.Contains(out, "FALLBACK within anthropic: role review: claude / claude-opus-5-5 / high -> route 4/6 "+
			"claude / claude-fable-5-2 / high: skipped claude / claude-opus-5-5 / high (lane reroute: rev-a failed on route 1: a test)") ||
			seat != `{"vendor": "anthropic", "same_vendor": true}` || !strings.Contains(route, `"index": 4, "of": 6`) ||
			e.startRecord("rev-a").Str("model") != "claude-fable-5-2" || len(e.calls("close_lane")) != 1 {
			t.Fatalf("%d %s%s %s %s", code, out, errs, seat, route)
		}

		// Route 5 (Pi, anthropic) is the vendor's next; after it none is left.
		if code, out, errs = e.run("reroute", "rev-a", "--reason", "again"); code != 0 ||
			e.startRecord("rev-a").Str("model") != "google-ai-ultra/claude-opus-5-5" {
			t.Fatal(code, out, errs)
		}
		untouched("no candidate left", "has no subscription route of vendor anthropic after route 5", "--reason", "once more")

		// The chain changed under the seat: its failed entry is found by identity (harness, model, effort), never by
		// position alone, and a chain that no longer has it is changed too.
		e.routing(strings.Replace(panelChain, "model = \"google-ai-ultra/claude-opus-5-5\"", "model = \"google-ai-ultra/claude-fable-5-2\"", 1))
		untouched("a changed chain", "its chain changed", "--reason", "changed", "--route", "1")
		e.routing(strings.Replace(panelChain, "model = \"google-ai-ultra/claude-opus-5-5\"\n",
			"model = \"google-ai-ultra/claude-opus-5-5\"\neffort = \"high\"\n", 1))
		untouched("an effort changed", "route 5 of role review is pi / google-ai-ultra/claude-opus-5-5 / high now, not the "+
			"pi / google-ai-ultra/claude-opus-5-5 the seat ran on: its chain changed", "--reason", "changed", "--route", "1")
		e.routing(strings.Replace(panelChain, "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/claude-opus-5-5\"\n\n"+
			"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openrouter-alt/google/gemini-4-carbon\"\n", "", 1))
		untouched("a shorter chain", "role review's chain has 4 route(s) now, no route 5, the pi / "+
			"google-ai-ultra/claude-opus-5-5 the seat ran on: its chain changed", "--reason", "changed", "--route", "1")
	})
}

// A start another machine forwarded here is refused before anything is asked of the backend, on each backend.
func TestAForwardedPanelSeatIsRefusedBeforeAnyEffect(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		path := e.statePath("rev-z", ".lane")
		e.fake.resetCalls()
		p := buildParser()
		if code, ok := p.top.Run([]string{"start", "rev-z", "--role", "review", "--author", "anthropic", "--panel-vendor", "google",
			"--cwd", e.work()}); !ok {
			t.Errorf("exit %d", code)
			return
		}
		saved, launcher := Forwarded, LauncherBackend
		defer func() { Forwarded, LauncherBackend = saved, launcher }()
		LauncherBackend = e.name
		Forwarded = &Envelope{Caller: jsonvalue.NewObject("machine", "mac", "pane", "w9:p1")}
		_, err := p.dispatch("start")
		if err == nil || !strings.Contains(errText(err), "the start forwarded from mac names --panel-vendor") ||
			len(e.fake.callList()) != 0 || len(checks.asked) != 0 || exists(path) {
			t.Error(err, e.fake.callList(), checks.asked)
		}
	})
}

func TestAnEnvelopeNamingAPanelSeatStartsNothingThereOnHerdr(t *testing.T) {
	f := newForward(t)
	f.nothingStarted(f.forwardedThere(f.startArgv("--panel-vendor", "anthropic"), map[string]any{"role": "review", "routed": true,
		"explicit": []any{}, "authors": []any{"google"}}, nil), "the start forwarded from mac names --panel-vendor: a panel seat "+
		"runs only on its coordinator's machine; nothing was started here")
}

// The envelope's own seat fields are refused as the flag is, whatever its argv says: a seat never travels (#655 review).
func TestAnEnvelopeCarryingASeatsRecordStartsNothingThereOnHerdr(t *testing.T) {
	f := newForward(t)
	review := func(key string, value any) map[string]any {
		return map[string]any{"role": "review", "routed": true, "explicit": []any{}, "authors": []any{"google"}, key: value}
	}
	argv := []string{"start", "fix-x", "--kind", "claude", "--model", "claude-opus-5-5", "--cwd", f.worktree}
	taken := map[string]any{"index": 1, "of": 3, "skipped": []any{}}
	seat := map[string]any{"index": 1, "of": 3, "skipped": []any{}, "panel_primary": 1}
	for _, start := range []map[string]any{review("panel_seat", map[string]any{"vendor": "anthropic", "same_vendor": false}),
		review("taken", seat)} {
		f.nothingStarted(f.forwardedThere(argv, start, nil), "the forwarded start of fix-x carries a panel seat: a panel seat runs "+
			"only on its coordinator's machine; nothing was started here")
	}
	// The same start without them is an ordinary review.
	if out := f.forwardedThere(argv, review("taken", taken), nil); out.code != 0 || !exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Fatal(out)
	}
}

// A machine whose lane is older than the seat lists none: its live rows read panel_seat null here, never without the key.
func TestAnOlderMachinesStatusRowHasNoPanelSeatOnHerdr(t *testing.T) {
	f := newForward(t)
	f.start("adv-x", []string{"--role", "advisor", "--model", "claude-a", "--effort", "high"})
	if err := os.Rename(f.bin+"/ssh", f.bin+"/ssh-now"); err != nil {
		t.Fatal(err)
	}
	writeScript(t, f.bin+"/ssh", "#!/bin/sh\n'"+f.bin+"/ssh-now' \"$@\" | sed '/\"panel_seat\":/d'\n")
	shown := f.lane([]string{"status", "--json"})
	row := statusRow(t, shown.stdout, "adv-x")
	if seat, has := row["panel_seat"]; shown.code != 0 || row["state"] != "idle" || !has || seat != nil {
		t.Fatalf("%v: %v", row, shown)
	}
}

// --for a lane: the seat is compared with the vendor of that lane's model, and the record keeps the lane.
func TestAPanelSeatForAWriterLaneTellsItsVendorFromTheLanesModel(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(panelChain)
		if code, out, errs := e.start(checks, "wr-a", "--role", "writer"); code != 0 {
			t.Fatal(code, out, errs)
		}
		for name, vendor := range map[string]string{"rev-a": "anthropic", "rev-g": "google"} {
			code, out, errs := e.start(checks, name, "--role", "review", "--for", "wr-a", "--panel-vendor", vendor)
			record := e.startRecord(name)
			same := vendor == "anthropic"
			if code != 0 || strings.Contains(out, sameVendorSeat645) != same || record.Object("panel_seat").Value("same_vendor") != same ||
				jsonvalue.Dump(record.Value("authors")) != `["anthropic"]` || jsonvalue.Dump(record.Value("review_for")) != `["wr-a"]` {
				t.Errorf("%s: %d %s%s %s", name, code, out, errs, jsonvalue.Dump(record))
			}
		}
	})
}

// Any review-class role has seats, taken from its own chain.
func TestACustomReviewRoleHasPanelSeats(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		table := strings.NewReplacer("role = \"review\"", "role = \"audit\"", "roles.review.", "roles.audit.").Replace(panelChain)
		e.routing(strings.Replace(table, "[[roles.audit.routes]]", "[roles.audit]\nclass = \"review\"\n\n[[roles.audit.routes]]", 1))
		if code, out, errs := e.run("quota", "mark", "claude/claude-opus-5-5", "--hours", "1"); code != 0 {
			t.Fatal(out, errs)
		}
		audit := func(name, vendor string, flags ...string) (int, string, string) {
			return e.start(checks, name, append([]string{"--role", "audit", "--author", "google", "--panel-vendor", vendor}, flags...)...)
		}
		code, out, errs := audit("aud-z", "google", "--route", "3")
		e.refusedBefore(t, checks, code, out, errs, "--route 3 is no subscription route of vendor google in role audit's chain", "aud-z")
		code, out, errs = audit("aud-a", "anthropic")
		record := e.startRecord("aud-a")
		if seat, _ := e.panelRecord("aud-a"); code != 0 || !strings.Contains(out, "FALLBACK within anthropic: role audit: claude / "+
			"claude-opus-5-5 / high -> route 4/6 claude / claude-fable-5-2 / high: skipped ") || record.Value("role") != "audit" ||
			record.Value("role_class") != "review" || seat != `{"vendor": "anthropic", "same_vendor": false}` {
			t.Fatal(code, out, errs, jsonvalue.Dump(record))
		}
	})
}

// With placement on, a seat stays here, where a review start of the same flags may be placed on another machine.
func TestAPanelSeatIsNeverPlacedOnHerdr(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 50, 1)) // too loaded for a placed lane
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte("[[roles.review.routes]]\nkind = \"claude\"\nmodel = "+
		"\"claude-opus-5-5\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\n"), 0o644)
	start := func(name, author string, flags ...string) laneRun {
		return p.lane(append([]string{"start", name, "--role", "review", "--author", author, "--cwd", p.here, "--wt-branch",
			"feat/" + name}, flags...), p.sealed()...)
	}
	done := start("rev-a", "anthropic", "--panel-vendor", "anthropic")
	if machine, line := placedOn(done); done.code != 0 || machine != "mac" || !strings.Contains(line, "here: --local") || p.sshCalls() != 0 {
		t.Fatal(done)
	}
	if done := start("rev-b", "google"); done.code != 0 {
		t.Fatal(done)
	} else if machine, _ := placedOn(done); machine != "box2" {
		t.Fatal("the fixture places a review elsewhere", done)
	}
}
