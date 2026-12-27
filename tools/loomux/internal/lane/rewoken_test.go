package lane

// #588: a Claude Code whose managed hook runs `lane rewake --claude` hears of its lanes' events by themselves, so no
// next-step line asks it for a wait (a second waiter); any other caller, or a lane that is not its own, keeps today's text.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// The Stop entries the installer writes (tools/installer/internal/hconfig, the gate and the path cut short): the rewake
// hook, and below its version floor the turn-end guard.
const (
	rewakeEntry = `{"type": "command", "command": "[ -n \"${REX_BLOCK:-}\" ] || exit 0; exec '/h/.local/bin/loomux' ` +
		`--as=lane rewake --claude", "asyncRewake": true, "timeout": 14700}`
	guardEntry = `{"type": "command", "command": "'/h/.local/bin/loomux' --as=lane stop-guard --claude; exit 0", "timeout": 10}`
	localEntry = `{"type": "command", "command": "local-notify"}`
)

func stopEntries(entries ...string) string {
	return `{"hooks": {"Stop": [{"hooks": [` + strings.Join(entries, `]}, {"hooks": [`) + `]}]}}`
}

func claudeSettings(t *testing.T, config, text string) {
	t.Helper()
	os.MkdirAll(config, 0o755)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// claudeCaller makes the engine's caller a Claude Code in its pane whose user settings are text.
func claudeCaller(t *testing.T, e *engine, text string) {
	t.Helper()
	t.Setenv("CLAUDECODE", "1")
	unsetenv(t, "CLAUDE_CONFIG_DIR")
	if e.name == "herdr" {
		t.Setenv("HERDR_ENV", "1")
	}
	claudeSettings(t, e.base+"/home/.claude", text)
}

func TestACallerIsRewokenOnlyByTheInstalledHookAndOnlyForItsOwnLanes(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		farLane(t, e, "far-b")
		e.lane("lane-x", "working")
		e.updateStart("lane-x", func(data *jsonvalue.Object) { data.Set("coordinator", "another-pane") })
		farLane(t, e, "far-x")
		pointer := e.statePath("far-x", pointerKind)
		writeJSONFile(t, pointer, readJSON(pointer).Set("coordinator", "another-pane"))
		e.lane("own-a", "working")
		e.updateStart("own-a", func(data *jsonvalue.Object) { data.Set("reports_to", ReportsToUser) })
		claudeCaller(t, e, stopEntries(localEntry, rewakeEntry))
		for _, c := range []struct {
			lanes []string
			want  bool
		}{{[]string{"lane-a"}, true}, {[]string{"far-b"}, true}, {[]string{"lane-a", "far-b"}, true}, {nil, false},
			{[]string{"lane-x"}, false}, {[]string{"far-x"}, false}, {[]string{"lane-a", "lane-x"}, false},
			{[]string{"own-a"}, false}, {[]string{"gone"}, false}, {[]string{"w1:p2"}, false}} {
			if got := rewoken(c.lanes...); got != c.want {
				t.Errorf("%v: %v", c.lanes, got)
			}
		}
		settings := e.base + "/home/.claude"
		for name, text := range map[string]string{"the guard's entry": stopEntries(guardEntry),
			"no hook": stopEntries(localEntry), "no settings": `{}`, "not JSON": `{`, "other shapes": `{"hooks": {"Stop": [3, {"hooks": 4}]}}`,
			"in the foreground": stopEntries(strings.Replace(rewakeEntry, `"asyncRewake": true`, `"asyncRewake": false`, 1)),
			"another event":     strings.Replace(stopEntries(rewakeEntry), `"Stop"`, `"SessionStart"`, 1),
			"every hook off":    `{"disableAllHooks": true, ` + stopEntries(rewakeEntry)[1:]} {
			claudeSettings(t, settings, text)
			if rewoken("lane-a") {
				t.Errorf("%s: rewoken", name)
			}
		}
		elsewhere := e.base + "/config-dir"
		claudeSettings(t, elsewhere, stopEntries(rewakeEntry))
		t.Setenv("CLAUDE_CONFIG_DIR", elsewhere)
		if !rewoken("lane-a") {
			t.Error("CLAUDE_CONFIG_DIR's settings are not read")
		}
		for name, value := range map[string]string{"CLAUDECODE": "", "CODEX_THREAD_ID": "thread", "ANTIGRAVITY_CONVERSATION_ID": "c",
			"outside": ""} { // no Claude Code's command, or another harness's below one
			t.Run(name, func(t *testing.T) {
				if name == "outside" {
					t.Setenv("REX_BLOCK", "")
					t.Setenv("HERDR_ENV", "")
				} else {
					t.Setenv(name, value)
				}
				if rewoken("lane-a") {
					t.Error("rewoken")
				}
			})
		}
		Forwarded = &Envelope{}
		defer func() { Forwarded = nil }()
		if rewoken("lane-a") {
			t.Error("a command another machine forwarded")
		}
	})
}

// armsAWait are the words of every line that asks for one.
var armsAWait = []string{"arm a wait", "arm lane watch", "arm lane wait", "re-arm with", "No wait is armed: ", "run_in_background",
	"background command", noNetMark}

// asks checks a step's out: without the hook it holds today (each), with it woken (each) and no line that asks for a wait.
func asks(t *testing.T, step string, hooked bool, out string, today, woken []string) {
	t.Helper()
	want := today
	if hooked {
		want = woken
		for _, words := range armsAWait {
			if strings.Contains(out, words) {
				t.Errorf("%s, rewoken: %q asks for a wait:\n%s", step, words, out)
			}
		}
	}
	for _, words := range want {
		if !strings.Contains(out, words) {
			t.Errorf("%s, hook %v: no %q:\n%s", step, hooked, words, out)
		}
	}
}

// gapOf is out's gap line, today's or a rewoken caller's: a wait armed by hand says in lines of its own how to re-arm it.
func gapOf(out string) string {
	for _, line := range splitLines(out) {
		if strings.Contains(line, noNetMark) || strings.Contains(line, "this session's rewake hook") {
			return line
		}
	}
	return ""
}

func TestTheNextStepLinesAskARewokenClaudeCodeForNoWait(t *testing.T) {
	const only = "arm no wait (lane watch --mine only if lane rewake reports that it cannot arm)"
	for _, hooked := range []bool{false, true} {
		eachBackendVirtual(t, func(t *testing.T, e *engine) {
			entry := guardEntry
			if hooked {
				entry = rewakeEntry
			}
			claudeCaller(t, e, stopEntries(entry))
			fileWakes(t, e, 60, 60, nil)
			sentWorking(t, e, "lane-a")
			gap := func(subject string) ([]string, []string) {
				if e.name != "rex" {
					return nil, nil // its laneguard is the net: no line
				}
				return []string{noNetMark, subject}, []string{"When " + subject + ", this session's rewake hook tells you by itself: " + only}
			}
			_, out, _ := e.run("send", "lane-a", "more", "--no-wait")
			asks(t, "send", hooked, out, []string{" No wait is armed: lane wait lane-a, or lane watch."},
				[]string{" Its events reach you by themselves: " + only + "."})
			_, out, _ = e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05")
			today, woken := gap("lane-a blocks or ends")
			asks(t, "an ended wait", hooked, gapOf(out), today, woken)
			_, out, _ = e.run("watch", "lane-a", "--foreground", "--timeout-min", "0.05")
			today, woken = gap("your lanes block or end")
			asks(t, "an ended watch", hooked, gapOf(out), today, woken)
			LauncherBackend = e.name
			today, woken = gap("lane-a blocks or ends")
			asks(t, "a start's gap", hooked, startGap("lane-a", false, false), today, woken)
			there := "sent (--no-wait). No wait is armed: lane wait far-b, or lane watch."
			farLane(t, e, "far-b")
			asks(t, "a send to another machine", hooked, remoteCoverage("far-b", e.fake.Own, e.base+"/none", there), []string{there},
				[]string{"sent (--no-wait). Its events reach you by themselves: " + only})
			os.RemoveAll(LaneDir("far-b")) // no machine is asked below

			e.lane("lane-n", "idle")
			_, out, _ = e.run("brief", "lane-n", "--task", briefTask(t, e.base), "--read-only")
			asks(t, "brief", hooked, out, []string{"next: lane send lane-n --brief --timeout-min <n> (Claude Code: its own run_in_background"},
				[]string{"next: lane send lane-n --brief --no-wait (its events reach you by themselves: arm no wait)\n"})

			pane, log := toldAdvisor(t, e, "adv-a")
			kindCheckpoint(t, log, pane, "alert", "the host is down")
			e.lane("lane-q", "blocked")
			_, out, _ = e.run("status")
			asks(t, "status", hooked, out, []string{"[NO WAIT ARMED]", "[ADVICE NOT TOLD]",
				"lane-a is working and no wait is armed, so nothing wakes you when it ends or asks: arm lane wait lane-a as its own",
				"then re-arm with lane wait lane-q", "arm lane watch --mine or lane wait adv-a as its own background command"},
				[]string{"[NO WAIT ARMED]", "[ADVICE NOT TOLD]",
					"lane-a is working and no wait is armed, but your rewake hook arms one when this turn ends: " + only,
					"answer within scope or ask the user\n", "your rewake hook hands them over when this turn ends: " + only})
			for _, item := range []struct {
				woken bool
				want  string
			}{{false, "or re-arm with lane wait lane-i if it waits on its own job"}, {true, "its events reach you by themselves"}} {
				if _, warnings := LaneFlags("lane-i", "idle", false, false, true, item.woken, 1); len(warnings) != 1 ||
					!strings.HasSuffix(warnings[0], item.want) {
					t.Errorf("idle, rewoken %v: %q", item.woken, warnings)
				}
			}
			// another pane's lane: its hook tells this session nothing
			e.lane("lane-x", "working")
			e.updateStart("lane-x", func(data *jsonvalue.Object) { data.Set("coordinator", "another-pane") })
			if text := Coverage("lane-x", e.fake.Own, e.base+"/none"); !strings.Contains(text, " No wait is armed: ") {
				t.Errorf("hook %v: another's lane: %q", hooked, text)
			}
		})
	}
}

// rewokenStarts: a start and a reroute that resends its brief, by a Claude Code (config: its user directory) without the
// hook and with it.
func rewokenStarts(t *testing.T, s rerouteScene, config string, env ...string) {
	t.Helper()
	env = append(env, "CLAUDECODE=1")
	if s.backend == "herdr" {
		env = append(env, "HERDR_ENV=1")
	}
	os.WriteFile(s.task, []byte(rerouteTask), 0o644)
	for name, hooked := range map[string]bool{"rev-g": false, "rev-h": true} {
		entry := guardEntry
		if hooked {
			entry = rewakeEntry
		}
		claudeSettings(t, config, stopEntries(entry))
		started := s.lane([]string{"start", name, "--role", "review", "--author", "other", "--cwd", s.cwd}, env...)
		if started.code != 0 {
			t.Fatal(started)
		}
		asks(t, "start", hooked, started.stdout, []string{"lane send " + name + " --brief\n"},
			[]string{"lane send " + name + " --brief --no-wait (its events reach you by themselves: arm no wait)\n"})
		if brief := s.lane([]string{"brief", name, "--task", s.task, "--read-only"}, env...); brief.code != 0 {
			t.Fatal(brief)
		}
		done := s.lane([]string{"reroute", name, "--reason", "test"}, env...)
		if done.code != 0 {
			t.Fatal(done)
		}
		resumed := s.lane([]string{"start", name + "-r", "--kind", "claude", "--cwd", s.cwd, "--resume", "s-1"}, env...)
		if resumed.code != 0 {
			t.Fatal(resumed)
		}
		asks(t, "a resumed start", hooked, resumed.stdout, []string{"then arm a wait or watch on it (lane watch " + name + "-r)"},
			[]string{"next: check the model line above; its events reach you by themselves: arm no wait\n"})
		asks(t, "reroute", hooked, done.stdout, []string{"next: arm a wait on it: lane wait " + name},
			[]string{"sent (--no-wait).", "Its events reach you by themselves: arm no wait"})
	}
}

func TestARexStartAndRerouteAskARewokenClaudeCodeForNoWait(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	os.MkdirAll(config+"/loomux", 0o755)
	os.WriteFile(config+"/loomux/routing.toml", []byte(rerouteNoNetTable), 0o644)
	rewokenStarts(t, rerouteScene{lane: f.lane, cwd: f.cwd, task: f.tmp + "/task.md", backend: "rex"}, f.home+"/.claude",
		"XDG_CONFIG_HOME="+config, "FAKE_AGENT_MODE=idle")
}

func TestAHerdrStartAndRerouteAskARewokenClaudeCodeForNoWait(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(rerouteNoNetTable, true)
	rewokenStarts(t, rerouteScene{lane: l.lane, cwd: l.cwd, task: l.base + "/task.md", backend: "herdr"}, l.base+"/home/.claude", table, "HERDR_PANE_ID=w1:p1")
}

func TestTheLaneGuardsNoticesNameAHandArmedWaitOnlyAsTheHooksFallback(t *testing.T) {
	const byHand = "(Claude Code: as one background command)"
	const fallback = "(Claude Code: its rewake hook starts a wait when a turn ends; by hand, as one background command, only if " +
		"lane rewake reports that it cannot arm)"
	for _, c := range []struct{ entry, want, other string }{{guardEntry, byHand, "rewake"}, {rewakeEntry, fallback, byHand}} {
		s, log := advisorScene(t, nil)
		t.Setenv("HOME", s.base+"/home")
		unsetenv(t, "CLAUDE_CONFIG_DIR")
		claudeSettings(t, s.base+"/home/.claude", stopEntries(c.entry))
		kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
		told := s.fire("w1:p5", "idle", "")
		if len(told) != 1 || !strings.Contains(told[0].body, "lane watch --mine or lane wait adv-a "+c.want+" hands them over") ||
			strings.Contains(told[0].body, c.other) {
			t.Errorf("an advisor's untold checkpoint: %v", told)
		}
		s = newGuardScene(t)
		t.Setenv("HOME", s.base+"/home")
		claudeSettings(t, s.base+"/home/.claude", stopEntries(c.entry))
		s.coordinate(map[string]string{"fix-db": "working"}, map[string]map[string]any{"fix-db": {"pane_id": "w1:p5"}})
		told = s.fire("w1:p1", "idle", "")
		if len(told) != 1 || !strings.Contains(told[0].body, "re-arm: lane watch fix-db "+c.want+"; lane status") ||
			strings.Contains(told[0].body, c.other) {
			t.Errorf("an idle coordinator: %v", told)
		}
	}
}

func TestABackgroundedStartsWarningAsksARewokenClaudeCodeForNoWait(t *testing.T) {
	l := newLifecycle(t)
	for name, hooked := range map[string]bool{"lane-y": false, "lane-z": true} {
		entry := guardEntry
		if hooked {
			entry = rewakeEntry
		}
		claudeSettings(t, l.base+"/home/.claude", stopEntries(entry))
		done := runProgram(t, "sh", []string{"-c", "'" + l.laneBin + "' start " + name + " --force --kind claude --cwd '" + l.cwd +
			"' & wait $!"}, l.env("CLAUDECODE=1", "HERDR_ENV=1", "HERDR_PANE_ID=w1:p1"))
		if done.code != 0 {
			t.Fatal(done)
		}
		asks(t, "a start as `&`", hooked, done.stderr,
			[]string{"with lane send as its own command (Claude Code: one run_in_background command per lane), never `... &`."},
			[]string{"with lane send --no-wait (its events reach you by themselves), never `... &`."})
	}
}
