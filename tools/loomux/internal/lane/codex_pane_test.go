package lane

// #580: the commands of a Codex on the shared app-server carry the pane variables of whichever pane started it. Every
// command that acts for its caller acts for the pane where that Codex runs, on both fakes, or refuses; a command of an
// embedded Codex and of any other harness keeps its variables, and asks nothing.

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// inheritedPane makes e's caller the Codex of codexCaller, its variables another's: pane ("" for none) as its own
// multiplexer's, the other multiplexer's too, and the session of the harness the app-server was started from.
func inheritedPane(t *testing.T, e *engine, pane string) {
	t.Helper()
	codexCaller(t, e, "t-1")
	e.fake.byVariable = true
	other := map[string]string{"rex": "HERDR_PANE_ID", "herdr": "REX_BLOCK"}[e.name]
	t.Setenv(other, map[string]string{"rex": "w7:p7", "herdr": "block:77"}[e.name])
	t.Setenv("HERDR_ENV", "1") // on Rex too: a stale one makes HERDR_PANE_ID win
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-1")
	t.Setenv("REX_SESSION", "session:gone")
	t.Setenv(paneEnvOf[e.name], pane)
	if pane == "" {
		os.Unsetenv(paneEnvOf[e.name])
	}
}

// foreignPane is a live pane that runs no Codex: its shell is pid 9004300.
func foreignPane(e *engine) string {
	pane := e.fake.AddPane("elsewhere", "")
	e.fake.setPane(pane, func(p *fakes.Pane) { p.PID = 9004300 })
	e.ps.setRow(9004300, &processRow{1, 9004300, 9004300, 700, "-zsh"})
	return pane
}

// ownCursors are the callers that have a cursor on lane.
func ownCursors(e *engine, lane string) []string {
	record, _ := os.ReadDir(cursorDir(e, lane))
	var out []string
	for _, entry := range record {
		if who, ok := strings.CutPrefix(entry.Name(), CursorPrefix); ok {
			out = append(out, who)
		}
	}
	return out
}

func cursorDir(e *engine, lane string) string {
	path := cursorFile(e, lane)
	return path[:strings.LastIndex(path, "/")]
}

func TestEveryCommandOfASharedCodexActsForThePaneItRunsIn(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own, fails := e.logins(), e.fake.Own, ""
		argvs, envs := supervisors(t, e, &fails)
		foreign := foreignPane(e)
		for index, item := range []struct{ name, pane, session string }{
			{"a closed pane", map[string]string{"rex": "block:gone", "herdr": "w8:p8"}[e.name], ""},
			{"another pane", foreign, ""}, {"no pane", "", ""}, {"no pane's name", "../x", ""},
			{"another pane, the thread's known", foreign, "t-1"},
		} {
			lane := fmt.Sprint("lane-", index)
			run := func(argv ...string) string {
				t.Helper()
				inheritedPane(t, e, item.pane) // the app-server gives each command the same ones
				code, out, errs := e.run(argv...)
				if code != 0 {
					t.Errorf("%s: %v: %d %s %s", item.name, argv, code, out, errs)
				}
				return out
			}
			e.fake.ownSession = item.session
			*argvs, *envs = nil, nil
			marker, _ := ListenerMarker(own)
			os.Remove(marker)
			e.ps.setRow(supervisor, nil)
			e.ps.setRow(listenerPID, nil)
			inheritedPane(t, e, item.pane)
			if code, out, errs := e.start(checks, lane, "--kind", "claude"); code != 0 ||
				!strings.Contains(out, "codex listener: started") {
				t.Fatalf("%s: %d %s %s", item.name, code, out, errs)
			}
			if got := e.startRecord(lane).Value("coordinator"); got != own {
				t.Errorf("%s: the lane's coordinator is %v, want %s", item.name, got, own)
			}
			if want := fmt.Sprintf(supervised, "t-1", codexPID, own); !slices.Equal(*argvs, []string{want}) {
				t.Errorf("%s: started %q", item.name, *argvs)
			}
			for _, env := range *envs {
				var panes []string
				for _, line := range env {
					if name, _, _ := strings.Cut(line, "="); name == "REX_BLOCK" || name == "HERDR_PANE_ID" || name == "REX_SESSION" {
						panes = append(panes, line)
					}
				}
				if !slices.Equal(panes, []string{paneEnvOf[e.name] + "=" + own}) {
					t.Errorf("%s: its listener's environment names %q", item.name, panes)
				}
			}
			pane := jsonvalue.Str(e.startRecord(lane).Value("pane_id"))
			run("send", lane, "task", "--no-wait", "--new-result")
			if out := run("status"); !strings.Contains(out, "own pane: "+own) || !strings.Contains(out, lane) {
				t.Errorf("%s: status: %s", item.name, out)
			}
			os.Remove(marker) // no listener: the turn-end guard and the watch are for the same caller
			guard := stopGuardIn
			stopGuardIn = strings.NewReader(stopNow)
			if out := run(StopGuardCommand, "--claude"); !strings.Contains(out, lane) {
				t.Errorf("%s: the turn-end guard let %s go: %q", item.name, lane, out)
			}
			stopGuardIn = guard
			record, _ := e.assignment(pane, lane)
			os.WriteFile(jsonvalue.Str(record.Value("result_path")), []byte("done\nRESULT: done\n"), 0o644)
			e.idle(pane)
			if out := run("watch", "--mine", "--foreground", "--timeout-min", "1"); !strings.Contains(out, lane) {
				t.Errorf("%s: watch --mine: %s", item.name, out)
			}
			if got := ownCursors(e, lane); !slices.Equal(got, []string{own}) {
				t.Errorf("%s: cursors of %q, want %s", item.name, got, own)
			}
			run("close", lane)
		}
	})
}

// What needs the caller's pane says why it cannot be told and what to do, before it does anything; what does not runs.
func TestASharedCodexWhosePaneCannotBeToldIsRefused(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own := e.logins(), e.fake.Own
		e.idle(e.startedLane("lane-a"))
		foreign := foreignPane(e)
		second := func() { e.ps.setRow(9006400, &processRow{9006399, 9006400, 9006400, 840, "codex resume"}) }
		lanes := func() int { return len(LaneRecords(".lane")) }
		ended := make(chan struct{}) // a listener that is not refused ends at once: the test fails, it does not hang
		close(ended)
		anyExited = func(...liveProcess) <-chan struct{} { return ended } // restored with the engine's
		for _, item := range []struct {
			name, pane, why, fix string
			change               func()
		}{
			{"two of them", own, "another Codex runs on this machine and ", "`codex --no-daemon`", second},
			{"two of them, a stale variable", foreign, "another Codex runs on this machine and ", "`codex --no-daemon`", second},
			{"none in a pane", foreign, "no Codex on the shared app-server runs in any of its panes", "run this Codex in a ",
				func() { e.ps.setRow(codexPID, nil) }},
			{"ps does not answer", own, "ps does not answer", "run the command again", func() { e.ps.deaf = true }},
		} {
			refused := func(run func(argv ...string) (int, string, string), argv ...string) {
				t.Helper()
				inheritedPane(t, e, item.pane)
				item.change()
				before, records := e.fake.paneCount(), lanes()
				code, out, errs := run(argv...)
				if code != 1 || !strings.Contains(errs, "cannot tell which "+LauncherLabel()+" pane this Codex is in: "+item.why) ||
					!strings.Contains(errs, item.fix) || !strings.Contains(errs, paneEnvOf[e.name]+"="+item.pane+" is not believed") {
					t.Errorf("%s: %v: %d %s %s", item.name, argv, code, out, errs)
				}
				if e.fake.paneCount() != before || lanes() != records {
					t.Errorf("%s: %v did something", item.name, argv)
				}
			}
			refused(func(argv ...string) (int, string, string) { return e.start(checks, argv[1], "--kind", "claude") }, "start", "lane-n")
			refused(e.run, "start", "lane-n", "--kind", "claude", "--cwd", e.base, "--machine", "box2")
			refused(e.run, "send", "lane-a", "more", "--no-wait")
			refused(e.run, "wait", "lane-a")
			refused(e.run, "watch", "--mine")
			refused(e.run, "watch", "--mine", "--as", "me")
			refused(e.run, "subscribe", "--mine")
			refused(e.run, "checkpoint", "text")
			refused(e.run, "reroute", "lane-a", "--reason", "x")
			run := func(argv ...string) (int, string, string) {
				inheritedPane(t, e, item.pane)
				item.change()
				return e.run(argv...)
			}
			if code, out, errs := run("status"); code != 0 || !strings.Contains(out, "own pane: unknown (cannot tell which ") {
				t.Errorf("%s: status: %d %s %s", item.name, code, out, errs)
			}
			guard := stopGuardIn
			stopGuardIn = strings.NewReader(stopNow)
			if code, out, errs := run(StopGuardCommand, "--claude"); code != 0 || out+errs != "" {
				t.Errorf("%s: the turn-end guard: %d %q %q", item.name, code, out, errs)
			}
			stopGuardIn = guard
			if code, out, errs := run("send", "lane-a", "more", "--no-wait", "--as", "me"); code != 0 {
				t.Errorf("%s: send --as: %d %s %s", item.name, code, out, errs)
			}
			if got := ownCursors(e, "lane-a"); slices.Contains(got, own) || slices.Contains(got, foreign) {
				t.Errorf("%s: a cursor of a pane it was not told: %q", item.name, got)
			}
			e.ps.setRow(9006400, nil)
			e.ps.deaf = false
		}
	})
}

// Whose variables are its own: nothing is looked for in the panes, nothing changes.
func TestOnlyASharedAppServersCommandLosesItsPaneVariable(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		self := int64(os.Getpid())
		const server = "/home/u/.codex/bin/codex app-server --listen unix://"
		for _, item := range []struct {
			name    string
			shared  bool
			rows    map[int64]processRow // above the command (its parent is 9006101); its pane's program is 9004242
			unasked bool                 // the processes alone tell
		}{
			{"an embedded Codex", false, map[int64]processRow{9006101: {codexPID, 9006101, codexPID, 990, "zsh -c lane"},
				codexPID: {9004242, codexPID, codexPID, 850, "codex --no-daemon"}}, true},
			{"an embedded Codex by its default", false, map[int64]processRow{9006101: {codexPID, 9006101, codexPID, 990, "zsh -c lane"},
				codexPID: {9004242, codexPID, codexPID, 850, "codex"}}, true},
			{"another harness", false, map[int64]processRow{9006101: {9004242, 9006101, 9006101, 990, "claude"}}, true},
			{"a harness that is no Codex below one that serves it", false, map[int64]processRow{9006101: {9006102, 9006101, 9006101, 990, "claude"},
				9006102: {9004242, 9006102, 9006102, 980, "codex mcp-server"}}, true},
			{"a program's own app-server in the pane", false, map[int64]processRow{9006101: {9006102, 9006101, 9006101, 990, "zsh -c lane"},
				9006102: {9006103, 9006102, 9006102, 980, "codex app-server"}, 9006103: {9004242, 9006103, 9006103, 970, "nvim"}}, false},
			{"a pane whose multiplexer a Codex started", false, map[int64]processRow{9006101: {9004242, 9006101, 9006101, 990, "claude"},
				9004242: {9006102, 9004242, 9006101, 800, "zsh"}, 9006102: {appServerPID, 9006102, -1, 780, "rex server"},
				appServerPID: {1, appServerPID, -1, 700, server}}, false},
			{"the shared app-server", true, map[int64]processRow{9006101: {appServerPID, 9006101, -1, 990, "zsh -c lane"},
				appServerPID: {1, appServerPID, -1, 700, server}, codexPID: {9004242, codexPID, codexPID, 850, "codex"}}, false},
			{"the shared app-server below a pane's program", true, map[int64]processRow{9006101: {appServerPID, 9006101, -1, 990, "zsh -c lane"},
				appServerPID: {codexPID, appServerPID, -1, 860, "codex -c a=b app-server --listen=unix://"},
				codexPID:     {9004242, codexPID, codexPID, 850, "codex"}}, false},
		} {
			for pid := range e.ps.rows {
				e.ps.setRow(pid, nil)
			}
			e.ps.setRow(9004242, &processRow{1, 9004242, codexPID, 800, "-zsh"})
			e.ps.setRow(self, &processRow{9006101, 9006101, -1, 1000, "lane status"})
			for pid, row := range item.rows {
				e.ps.setRow(pid, &row)
			}
			t.Setenv("CODEX_THREAD_ID", "t-1")
			t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-1")
			t.Setenv(paneEnvOf[e.name], e.fake.Own)
			e.fake.resetCalls()
			resetCtx()
			LauncherBackend = e.name
			callerPane("status", false, time.Minute)
			if codexOwn.shared != item.shared || codexOwn.why != "" || os.Getenv(paneEnvOf[e.name]) != e.fake.Own ||
				(os.Getenv("CLAUDE_CODE_SESSION_ID") == "") != item.shared {
				t.Errorf("%s: %+v, variable %q", item.name, codexOwn, os.Getenv(paneEnvOf[e.name]))
			}
			if calls := e.fake.callList(); !item.shared && len(calls) != 0 {
				t.Errorf("%s: it asked for %v", item.name, calls)
			}
			if item.unasked { // not even its pane, which the multiplexer need not know
				resetCtx()
				LauncherBackend = e.name
				t.Setenv(paneEnvOf[e.name], "w8:p8")
				if callerPane("status", false, time.Minute); codexOwn.shared || os.Getenv(paneEnvOf[e.name]) != "w8:p8" {
					t.Errorf("%s: its pane was looked for: %+v", item.name, codexOwn)
				}
			}
		}
	})
}

// What another process settled is not settled again: a Codex that comes later must not end a wait that runs.
func TestACommandToldItsCallerIsNotAskedForItsPane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		codexCaller(t, e, "t-1")
		e.ps.setRow(9006400, &processRow{9006399, 9006400, 9006400, 840, "codex resume"})
		for _, item := range []struct {
			name, command string
			listener      bool
			env           map[string]string
			settled       bool
		}{{"a command", "wait", false, nil, true}, {"a listener", SubscribeCommand, true, nil, false},
			{"forwarded", "forwarded", false, nil, false}, {"help", "help", false, nil, false},
			{"a detached copy", "wait", false, map[string]string{shared.DetachedEnv: "1", detachedEnv: "{}"}, false}} {
			resetCtx()
			LauncherBackend = e.name
			t.Setenv(paneEnvOf[e.name], e.fake.Own)
			for key, value := range item.env {
				t.Setenv(key, value)
			}
			callerPane(item.command, item.listener, time.Minute)
			if codexOwn.shared != item.settled || (os.Getenv(paneEnvOf[e.name]) == "") != item.settled {
				t.Errorf("%s: %+v, variable %q", item.name, codexOwn, os.Getenv(paneEnvOf[e.name]))
			}
		}
	})
}

func TestTheSubcommandOfACodexCommandLine(t *testing.T) {
	for command, want := range map[string]string{"codex": "", "codex app-server --listen unix://": "app-server",
		"codex -c a=b --enable x app-server": "app-server", "codex --config=a=b queue --thread t": "queue",
		"codex resume app-server": "resume", "codex fix the app-server": "fix"} {
		if got := codexSubcommand(strings.Fields(command)[1:]); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}

// The real backends, by their CLIs' fakes: the pane that started the app-server is closed on Rex; on Herdr, where the
// thread's session is unknown, the Claude session it was started from is live in another pane.
func TestARexStartFromASharedCodexWithAClosedPanesVariable(t *testing.T) {
	f := newRexFixture(t)
	_, command, _, _ := codexOnRex(t, f)
	fakeCodexIn(t, f.bin)
	run := command("start", "lane-x", "--kind", "claude", "--share-cwd")
	run.Env = append(run.Env, "REX_BLOCK=block:gone")
	coordinatorOf(t, run, f.lanes, rexCaller)
}

func TestAHerdrStartFromASharedCodexWithAnotherSessionsVariables(t *testing.T) {
	l := newLifecycle(t)
	_, command, _, _ := codexOnHerdr(t, l)
	fakeCodexIn(t, l.bin)
	writeJSONFile(t, l.state, map[string]any{"panes": []any{
		map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coordinator"},
		map[string]any{"pane_id": "w1:p7", "tab_id": "w1:t7", "workspace_id": "w1", "label": "claude",
			"agent_session": map[string]any{"value": "claude-1"}}}})
	run := command("start", "lane-x", "--kind", "claude", "--share-cwd")
	run.Env = append(run.Env, "HERDR_PANE_ID=w8:p8", "CLAUDE_CODE_SESSION_ID=claude-1")
	coordinatorOf(t, run, l.lanes(), "w1:p1")
}

// A pane that carries the thread's session but runs no Codex on the shared app-server was passed over: OwnPane does not
// go back to it.
func TestTheHerdrPaneOfASharedCodexIsTheOneSettled(t *testing.T) {
	osTest(t, "a herdr script")
	bin := t.TempDir()
	writeScript(t, bin+"/herdr", `#!/bin/sh
echo '{"result": {"panes": [{"pane_id": "w1:p1"}, {"pane_id": "w1:p7", "agent_session": {"value": "t-1"}}]}}'
`)
	t.Setenv("PATH", gokit.SystemPath(bin))
	t.Setenv("CODEX_THREAD_ID", "t-1")
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Cleanup(resetCtx)
	for pane, own := range map[string]codexPane{"w1:p1": {shared: true, pane: "w1:p1"}, "w1:p7": {}} {
		resetCtx()
		codexOwn = own
		if found, err := newBackend("herdr").OwnPane(); err != nil || found.Value("pane_id") != pane {
			t.Errorf("%+v: %v %v, want %s", own, found, err, pane)
		}
	}
}

// A client with no terminal of its own (a desktop app, an IDE) runs a thread of the shared app-server too. Where the
// multiplexer says which thread is in a pane, that one's pane is never another thread's; where it says nothing (Rex), the
// only terminal Codex's pane is taken: the declared limit.
func TestAPaneWhereAnotherThreadIsKnownToBeIsNeverChosen(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own := e.logins(), e.fake.Own
		session := func(agent, value string) *jsonvalue.Object {
			return jsonvalue.NewObject("agent", agent, "value", value)
		}
		for index, item := range []struct {
			name    string
			session *jsonvalue.Object
			chosen  bool
		}{{"another thread's", session("codex", "t-9"), false}, {"another's, by no name", jsonvalue.NewObject("value", "t-9"), false},
			{"this thread's", session("codex", "t-1"), true}, {"not known", nil, true},
			{"an earlier harness's", session("claude", "claude-7"), true}} {
			for _, inherited := range []string{own, "w8:p8"} {
				e.fake.sessions = map[string]*jsonvalue.Object{own: item.session}
				inheritedPane(t, e, inherited)
				name := fmt.Sprintf("lane-%d-%d", index, len(inherited))
				code, _, errs := e.start(checks, name, "--kind", "claude")
				if item.chosen {
					if code != 0 || e.startRecord(name).Value("coordinator") != own {
						t.Errorf("%s, %s inherited: %d %s", item.name, inherited, code, errs)
					}
				} else if code != 1 || !strings.Contains(errs, " says that the Codex in pane "+own+" is in another thread") ||
					!strings.Contains(errs, "Fix: run this thread's Codex in a ") || e.startRecord(name) != nil {
					t.Errorf("%s, %s inherited: not refused: %d %s", item.name, inherited, code, errs)
				}
			}
		}
	})
}

// The turn-end guard has a hook's timeout: what it asks of a multiplexer that is slow or hangs ends with its budget, and
// the stop goes through, unsaid.
func TestTheTurnEndGuardOfASharedCodexEndsWithinItsBudget(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.idle(e.startedLane("lane-a"))
		guard := stopGuardIn
		t.Cleanup(func() { stopGuardIn = guard })
		for _, takes := range []float64{1.5, 60} { // each answer
			for range 6 {
				foreignPane(e)
			}
			inheritedPane(t, e, foreignPane(e))
			e.fake.AskS, stopGuardIn = takes, strings.NewReader(stopNow)
			e.fake.resetCalls()
			began := time.Now()
			code, out, errs := e.run(StopGuardCommand, "--claude")
			if took := time.Since(began); code != 0 || out+errs != "" || took > stopGuardBudget+time.Second || took < time.Second {
				t.Errorf("answers in %v s: %d %q %q in %v", takes, code, out, errs, took)
			}
			if len(e.fake.callList()) == 0 {
				t.Errorf("answers in %v s: it asked nothing", takes)
			}
		}
	})
}

func TestTheTurnEndGuardOutlivesAHangingMultiplexer(t *testing.T) {
	osTest(t, "rex and herdr scripts that hang")
	for _, name := range shared.BackendNames {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			for _, tool := range []string{"rex", "herdr"} {
				writeScript(t, bin+"/"+tool, "#!/bin/sh\nexec sleep 12\n")
			}
			t.Setenv("PATH", gokit.SystemPath(bin))
			t.Setenv("LANE_REX", bin+"/rex")
			codexCaller(t, &engine{ps: liveProcesses(t)}, "t-1")
			t.Setenv(paneEnvOf[name], map[string]string{"rex": "block:01", "herdr": "w1:p1"}[name])
			savedIn, savedBudget := stopGuardIn, stopGuardBudget
			t.Cleanup(func() { stopGuardIn, stopGuardBudget = savedIn, savedBudget; resetCtx() })
			stopGuardIn, stopGuardBudget = strings.NewReader(stopNow), time.Second
			began := time.Now()
			code := Main([]string{StopGuardCommand, "--claude"}, name)
			if took := time.Since(began); code != 0 || took > 5*time.Second || codexOwn.why == "" {
				t.Errorf("%d in %v: %+v", code, took, codexOwn)
			}
		})
	}
}

// coordinatorOf runs a start of lane-x as the app-server does: its listener and its record are for pane.
func coordinatorOf(t *testing.T, run *exec.Cmd, lanes, pane string) {
	t.Helper()
	startedCodex(t, servedByCodex(t, run))
	if got := jsonvalue.ReadObject(lanes + "/lane-x/.meta/lane.json").Value("coordinator"); got != pane {
		t.Errorf("its coordinator is %v, want %s", got, pane)
	}
}
