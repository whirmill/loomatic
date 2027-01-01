package lane

// Claude Code's turn-end Stop guard (#556): `lane stop-guard --claude` blocks the stop once when the caller's pane owns
// an open lane whose outcome is still to come and that nothing armed here follows, naming the lanes and `lane watch
// --mine`; it never blocks twice in a row, lets the stop through on any error, says nothing in a worker or advisor lane
// or outside Rex and Herdr, and asks no multiplexer. `--agy` (#557) is the same guard on agy's payload and answer.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// stopScene is an engine in a coordinator's pane, the guard's stdin and the processes ps shows (pid: command line).
type stopScene struct {
	*engine
	t         *testing.T
	processes map[int64]string
	agy       bool // its Stop hook is agy's
}

func eachStopScene(t *testing.T, body func(t *testing.T, s *stopScene)) {
	eachBackend(t, func(t *testing.T, e *engine) {
		if e.name == "herdr" {
			t.Setenv("HERDR_ENV", "1")
		}
		s := &stopScene{engine: e, t: t, processes: map[int64]string{}}
		saved := psCommand
		t.Cleanup(func() { psCommand = saved })
		psCommand = func(pid int64) (string, bool) { return s.processes[pid], true }
		body(t, s)
	})
}

// stop runs the guard on payload: its reason, "" when it lets the stop through. Always exit 0, nothing on stderr and
// no multiplexer call.
func (s *stopScene) stop(payload string) string {
	s.t.Helper()
	saved := stopGuardIn
	defer func() { stopGuardIn = saved }()
	stopGuardIn = strings.NewReader(payload)
	before := len(s.fake.callList())
	flag, decision := "--claude", "block"
	if s.agy {
		flag, decision = "--agy", "continue"
	}
	code, out, errs := s.run(StopGuardCommand, flag)
	if code != 0 || errs != "" {
		s.t.Fatalf("exit %d, stderr %q", code, errs)
	}
	if calls := s.fake.callList()[before:]; len(calls) != 0 {
		s.t.Fatalf("it asked the multiplexer: %v", calls)
	}
	if out == "" {
		return ""
	}
	var answer map[string]string
	if err := json.Unmarshal([]byte(out), &answer); err != nil || len(answer) != 2 || answer["decision"] != decision ||
		answer["reason"] == "" || strings.Count(out, "\n") != 1 {
		s.t.Fatalf("not one block answer: %q (%v)", out, err)
	}
	return answer["reason"]
}

// fresh forgets the last block.
func (s *stopScene) fresh() { os.Remove(stopGuardStamp(s.fake.Own)) }

const (
	stopNow   = `{"hook_event_name":"Stop","stop_hook_active":false,"background_tasks":[],"session_crons":[]}`
	stopAgain = `{"hook_event_name":"Stop","stop_hook_active":true,"background_tasks":[],"session_crons":[]}`
	stopWatch = "lane watch --mine --timeout-min 240"
)

func TestTheStopGuardBlocksOnceNamingTheUncoveredLanes(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		if reason := s.stop(stopNow); reason != "" {
			t.Fatal("no lane:", reason)
		}
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		farLane(t, s.engine, "far-b")
		s.lane("lane-x", "working")
		s.updateStart("lane-x", func(data *jsonvalue.Object) { data.Set("coordinator", "another-pane") })
		reason := s.stop(stopNow)
		for _, want := range []string{"far-b (on box2), lane-a:", "`" + stopWatch + "`", "its own background command"} {
			if !strings.Contains(reason, want) {
				t.Errorf("no %q: %q", want, reason)
			}
		}
		if strings.Contains(reason, "lane-x") {
			t.Error("another pane's lane:", reason)
		}
		// never twice in a row: neither the stop it continued nor the next turn's, the same lanes still uncovered
		if again, next := s.stop(stopAgain), s.stop(stopNow); again != "" || next != "" {
			t.Errorf("twice in a row: %q, %q", again, next)
		}
		// another set of lanes is news, never in a stop a hook continued
		s.lane("lane-c", "working")
		if again := s.stop(stopAgain); again != "" {
			t.Error("a continued stop:", again)
		}
		if reason := s.stop(stopNow); !strings.Contains(reason, "lane-c") {
			t.Error("a new lane:", reason)
		}
		// and so is the same set once the window is over
		stamp := stopGuardStamp(s.fake.Own)
		writeJSONFile(t, stamp, readJSON(stamp).Set("time", now()-stopGuardQuietS-1))
		if reason := s.stop(stopNow); !strings.Contains(reason, "lane-c") {
			t.Error("after the window:", reason)
		}
	})
}

func TestTheStopGuardLetsACoveredLaneThrough(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		farLane(t, s.engine, "far-b")
		own, pid := s.fake.Own, int64(9004242)
		metaA, _ := LaneMeta("lane-a")
		metaB, _ := LaneMeta("far-b")
		mine := filepath.Join(StateDir(), ".watch-mine", WatchPrefix+own+".pid")
		os.MkdirAll(filepath.Dir(mine), 0o755)
		taskIn := func(status, command string) string {
			return `{"stop_hook_active":false,"background_tasks":[{"id":"1","type":"shell",` + status + `"command":"` +
				command + `"}]}`
		}
		task := func(command string) string { return taskIn(`"status":"running",`, command) }
		for _, item := range []struct {
			name, marker, command, payload string
			fields                         []any
			uncovered                      []string // the lanes still named
		}{
			{"--mine", mine, "lane watch --mine --foreground", stopNow, []any{"mine", true, "panes", []any{own}}, nil},
			{"a wait on lane-a", metaA + "/" + WaitPrefix + own + ".pid", "lane wait lane-a", stopNow, nil, []string{"far-b"}},
			{"a watch on lane-a", metaA + "/" + WatchPrefix + own + ".pid", "lane watch lane-a", stopNow, nil,
				[]string{"far-b"}},
			{"the process forwarding a wait on far-b", metaB + "/" + WaitPrefix + own + ".pid", "lane wait far-b", stopNow, nil,
				[]string{"lane-a"}},
			{"the process forwarding a watch on far-b", metaB + "/watch", "lane watch far-b", stopNow,
				[]any{"by", own}, []string{"lane-a"}},
			{"another caller's forwarding watch", metaB + "/watch", "lane watch far-b", stopNow,
				[]any{"by", "another-pane"}, []string{"far-b", "lane-a"}},
			{"another caller's wait", metaA + "/" + WaitPrefix + "another-pane.pid", "lane wait lane-a", stopNow, nil,
				[]string{"far-b", "lane-a"}},
			{"a dead wait", metaA + "/" + WaitPrefix + own + ".pid", "", stopNow, nil, []string{"far-b", "lane-a"}},
			{"a background --mine whose marker is not written yet", "", "", task(stopWatch), nil, nil},
			{"a background wait on lane-a", "", "", task("lane wait lane-a"), nil, []string{"far-b"}},
			{"a background --mine without a status", "", "", taskIn("", stopWatch), nil, nil},
			{"a completed background --mine", "", "", taskIn(`"status":"completed",`, stopWatch), nil,
				[]string{"far-b", "lane-a"}},
			{"a failed background --mine", "", "", taskIn(`"status":"failed",`, stopWatch), nil, []string{"far-b", "lane-a"}},
			{"a killed background --mine", "", "", taskIn(`"status":"killed",`, stopWatch), nil, []string{"far-b", "lane-a"}},
			{"an unrelated background task", "", "", task("make test"), nil, []string{"far-b", "lane-a"}},
		} {
			s.fresh()
			s.processes[pid] = item.command
			if item.marker != "" {
				writeJSONFile(t, item.marker, jsonvalue.NewObject(append([]any{"pid", pid, "lane", ""}, item.fields...)...))
			}
			reason := s.stop(item.payload)
			if item.marker != "" {
				os.Remove(item.marker)
			}
			want := ""
			if len(item.uncovered) > 0 {
				want = strings.ReplaceAll(strings.Join(item.uncovered, ", "), "far-b", "far-b (on box2)") + ":"
			}
			if (want == "") != (reason == "") || !strings.Contains(reason, "lane(s) "+want) && want != "" {
				t.Errorf("%s: want %q, got %q", item.name, want, reason)
			}
		}
	})
}

// A stop with every lane covered ends the spell: the same lane uncovered again (its watch woke the session, which did
// not re-arm) is told at once, inside the window.
func TestTheStopGuardTellsTheSameLaneAgainAfterItWasCovered(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		meta, _ := LaneMeta("lane-a")
		if s.stop(stopNow) == "" {
			t.Fatal("not blocked")
		}
		marker := meta + "/" + WaitPrefix + s.fake.Own + ".pid"
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", 9004242, "lane", "lane-a"))
		s.processes[9004242] = "lane wait lane-a"
		if reason := s.stop(stopAgain); reason != "" { // the stop the block continued, the wait armed
			t.Fatal("covered:", reason)
		}
		os.Remove(marker)
		if s.stop(stopNow) == "" {
			t.Error("uncovered again: let through")
		}
	})
}

// A lane whose result its coordinator has is owed no wait: as an ended wait, which prints no gap line then.
func TestTheStopGuardIgnoresALaneWhoseResultWasDelivered(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "idle")
		result := s.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		if s.stop(stopNow) == "" {
			t.Fatal("a result nobody was given: let through")
		}
		s.fresh()
		if code, out, errs := s.run("wait", "lane-a", "--foreground", "--timeout-min", "0.1"); code != 0 ||
			!strings.Contains(out, "RESULT: done") {
			t.Fatal(code, out, errs)
		}
		if reason := s.stop(stopNow); reason != "" {
			t.Error("its result was delivered:", reason)
		}
		s.assign("lane-a", s.base+"/second.md") // a new send
		if s.stop(stopNow) == "" {
			t.Error("a new send: let through")
		}
		s.fresh()
		os.RemoveAll(LaneDir("lane-a")) // closed

		// a lane of another machine: the cursor its forwarded wait left here
		farLane(t, s.engine, "far-b")
		cursor := jsonvalue.NewObject("caller", s.fake.Own, "send_id", "send-1", "sent", 1.5, "kind", "result", "result", "sha")
		meta, _ := LaneMeta("far-b")
		path, _ := CursorPath(meta, s.fake.Own)
		writeJSONFile(t, path, cursor)
		if reason := s.stop(stopNow); reason != "" {
			t.Error("a remote result delivered here:", reason)
		}
		pointer := readJSON(PointerPath("far-b"))
		writeJSONFile(t, PointerPath("far-b"), pointer.Set("role", "advisor").Set("role_class", ClassAdvise))
		if s.stop(stopNow) == "" {
			t.Error("an advisor lane is never finished: let through")
		}
	})
}

func TestTheStopGuardSpeaksOnlyInARootOrACoordinatorLane(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		record := func(fields ...any) {
			path := s.statePath("me", ".lane")
			os.MkdirAll(filepath.Dir(path), 0o755)
			writeJSONFile(t, path, jsonvalue.NewObject(append([]any{"pane_id", s.fake.Own, "coordinator", "root"}, fields...)...))
		}
		for _, item := range []struct {
			name, variable string
			fields         []any
			speaks         bool
		}{
			{"a worker lane", "me", []any{"role", "writer", "role_class", ClassWrite}, false},
			{"an advisor lane", "me", []any{"role", "advisor", "role_class", ClassAdvise}, false},
			{"a worker that lost its variable", "", []any{"role", "writer", "role_class", ClassWrite}, false},
			{"a coordinator lane", "me", []any{"role", "coordinator", "role_class", ClassCoordinate, "orchestrate", true,
				"depth", 1}, true},
			// A live record is read strictly (#649): the class spelled before the verbs is no class.
			{"a coordinator lane recorded as class coordinator", "me", []any{"role", "coordinator", "role_class",
				LegacyCoordinatorClass, "orchestrate", true, "depth", 1}, false},
			{"a lane with no record here", "elsewhere", nil, false},
		} {
			s.fresh()
			record(item.fields...)
			t.Setenv("LOOMATIC_LANE", item.variable)
			if reason := s.stop(stopNow); (reason != "") != item.speaks {
				t.Errorf("%s: %q", item.name, reason)
			}
		}
		// what the hook's shell gate reads of a coordinator lane's record (hconfig.StopGuardCommand)
		record("orchestrate", true)
		path := s.statePath("me", ".lane")
		if !strings.HasSuffix(path, "/lane/me/.meta/lane.json") ||
			!regexp.MustCompile(`"orchestrate":\s*true`).MatchString(fileText(path)) {
			t.Errorf("%s: %s", path, fileText(path))
		}
		os.RemoveAll(LaneDir("me"))
		t.Setenv("LOOMATIC_LANE", "")
		if s.stop(stopNow) == "" {
			t.Error("a root: let through")
		}
		s.fresh()
		for _, name := range []string{"REX_BLOCK", "HERDR_ENV"} {
			t.Setenv(name, "")
		}
		if reason := s.stop(stopNow); reason != "" {
			t.Error("outside Rex and Herdr:", reason)
		}
	})
}

func TestTheStopGuardLetsTheStopThroughOnAnyError(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		for _, payload := range []string{"", "null", "[]", `"x"`, `{"stop_hook_active":`, `{"stop_hook_active":"yes"}`,
			`{"background_tasks":3}`, stopNow + "{}", strings.Repeat(" ", stopGuardMax) + stopNow} {
			if reason := s.stop(payload); reason != "" {
				t.Errorf("%.40q: %q", payload, reason)
			}
		}
		for _, argv := range [][]string{{StopGuardCommand}, {StopGuardCommand, "--pi"}, {StopGuardCommand, "--claude", "x"},
			{StopGuardCommand, "--agy", "x"}} {
			if code, out, errs := s.run(argv...); code != 0 || out != "" || errs != "" {
				t.Errorf("%v: %d %q %q", argv, code, out, errs)
			}
		}
		saved := psCommand
		meta, _ := LaneMeta("lane-a")
		marker := meta + "/" + WaitPrefix + s.fake.Own + ".pid"
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", 9004242, "lane", "lane-a"))
		psCommand = func(int64) (string, bool) { panic("ps") }
		if reason := s.stop(stopNow); reason != "" {
			t.Error("a panic:", reason)
		}
		psCommand = saved
		os.Remove(marker)
		// no stamp can be kept: a block would come back at every stop
		if err := os.Mkdir(stopGuardStamp(s.fake.Own), 0o755); err != nil {
			t.Fatal(err)
		}
		if reason := s.stop(stopNow); reason != "" {
			t.Error("no stamp kept:", reason)
		}
		os.Remove(stopGuardStamp(s.fake.Own))
		if s.stop(stopNow) == "" {
			t.Error("the same scene without an error: let through")
		}
	})
}

// The result is the coordinator's only once it was given it: another pane that read it first marks the lane's record
// delivered, never the coordinator's cursor.
func TestTheStopGuardStillBlocksWhenAnotherCallerReadTheResult(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "idle")
		os.WriteFile(s.assign("lane-a", ""), []byte("done\nRESULT: done\n"), 0o644)
		read := func(pane string) {
			t.Helper()
			t.Setenv(paneEnvOf[s.name], pane)
			if code, out, errs := s.run("result", "lane-a"); code != 0 || !strings.Contains(out, "RESULT: done") {
				t.Fatal(code, out, errs)
			}
			t.Setenv(paneEnvOf[s.name], s.fake.Own)
		}
		read("another-pane")
		if record, _ := s.assignment(s.fake.NamedAgent("lane-a"), "lane-a"); !record.Truthy("delivered") {
			t.Fatal("the record does not hold the other caller's read")
		}
		if s.stop(stopNow) == "" {
			t.Error("only another caller read the result: let through")
		}
		s.fresh()
		read(s.fake.Own)
		if reason := s.stop(stopNow); reason != "" {
			t.Error("the coordinator read it:", reason)
		}
		if code, out, errs := s.run("send", "lane-a", "one more thing", "--no-wait"); code != 0 { // the same result file
			t.Fatal(code, out, errs)
		}
		if s.stop(stopNow) == "" {
			t.Error("sent to again: let through")
		}
	})
}

// A ps that cannot answer is no "not running": the stop goes through, and the guard's calls are bounded well under the
// hook's timeout.
func TestTheStopGuardLetsTheStopThroughWhenPsCannotAnswer(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		meta, _ := LaneMeta("lane-a")
		marker := meta + "/" + WaitPrefix + s.fake.Own + ".pid"
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", 9004242, "lane", "lane-a"))
		command, bound, before := psCommand, time.Duration(0), psTimeout
		psCommand = func(int64) (string, bool) { bound = psTimeout; return "", false }
		if reason := s.stop(stopNow); reason != "" {
			t.Error("ps failed with a wait armed:", reason)
		}
		if bound != stopGuardPS || bound > 3*time.Second || psTimeout != before {
			t.Errorf("ps bound %v, after the guard %v (was %v)", bound, psTimeout, before)
		}
		if out, ok := psCommand(1); ok || out != "" { // the guard's own ps check is gone with it
			t.Error("psCommand was not restored")
		}
		psCommand = command
		budget := stopGuardBudget
		t.Cleanup(func() { stopGuardBudget = budget })
		stopGuardBudget = 0
		if reason := s.stop(stopNow); reason != "" {
			t.Error("out of time:", reason)
		}
		if stopGuardBudget = budget; budget+stopGuardPS >= 8*time.Second {
			t.Errorf("the guard may take %v", budget+stopGuardPS)
		}
		if s.stop(stopNow) == "" { // ps answers: the wait is dead
			t.Error("a dead wait: let through")
		}
	})
}

// agy's Stop input as its bundled hooks.md gives it (1.6.1), with the fields the guard does not read.
func agyStopInput(reason string, active bool) string {
	return fmt.Sprintf(`{"executionNum":1,"terminationReason":%q,"error":"","fullyIdle":false,"continuationActive":%v,`+
		`"finalModelOutput":"done","conversationId":"c-1","workspacePaths":["/w"],"modelName":"auto","lastUserInput":"go",`+
		`"hookEventName":"Stop","cwd":"/w"}`, reason, active)
}

func eachAgyStopScene(t *testing.T, body func(t *testing.T, s *stopScene)) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		s.agy = true
		body(t, s)
	})
}

func TestTheAgyStopGuardBlocksOnceNamingTheWait(t *testing.T) {
	now, again := agyStopInput("NO_TOOL_CALL", false), agyStopInput("NO_TOOL_CALL", true)
	eachAgyStopScene(t, func(t *testing.T, s *stopScene) {
		if reason := s.stop(now); reason != "" {
			t.Fatal("no lane:", reason)
		}
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		farLane(t, s.engine, "far-b")
		if reason := s.stop(again); reason != "" {
			t.Error("a stop a hook already continued:", reason)
		}
		reason := s.stop(now)
		for _, want := range []string{"lane(s) far-b (on box2), lane-a:", "Your listener does not run (your next lane start ensures it): ",
			"wait for your lanes with lane watch --mine --foreground in an async run_command, again after each event"} {
			if !strings.Contains(reason, want) {
				t.Errorf("no %q: %q", want, reason)
			}
		}
		if strings.Contains(reason, "run_in_background") || strings.Contains(reason, "subscribe") {
			t.Error("Claude Code's command, or the listener's own:", reason)
		}
		if next := s.stop(now); next != "" {
			t.Error("the next turn, the same lanes:", next)
		}
		s.lane("lane-c", "working")
		if reason := s.stop(now); !strings.Contains(reason, "lane-c") {
			t.Error("a new lane:", reason)
		}
	})
}

// Only a turn the model ended itself is held: never the owner's interrupt, an error, a limit, or an input that says
// nothing the guard knows.
func TestTheAgyStopGuardLetsAnyOtherEndOfATurnThrough(t *testing.T) {
	eachAgyStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		payloads := []string{"", "null", "[]", "{}", stopNow, `{"terminationReason":3}`,
			`{"terminationReason":"NO_TOOL_CALL","continuationActive":"yes"}`,
			strings.Repeat(" ", stopGuardMax) + agyStopInput("NO_TOOL_CALL", false)}
		for _, reason := range []string{"USER_CANCELED", "ERROR", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS",
			"MAX_TOKEN_BUDGET_EXCEEDED", "TERMINAL_STEP_TYPE", "TERMINAL_CUSTOM_HOOK", "INJECTED_RESPONSE", ""} {
			payloads = append(payloads, agyStopInput(reason, false))
		}
		for _, payload := range payloads {
			if reason := s.stop(payload); reason != "" {
				t.Errorf("%.80q: %q", payload, reason)
			}
		}
		if s.stop(agyStopInput("NO_TOOL_CALL", false)) == "" {
			t.Error("the same scene, a turn that ended: let through")
		}
	})
}

// Its listener covers what the one armed rule says: the lanes here, and a machine's while its stream serves them. With
// it alive the guard never asks for a second one. ps failing lets the stop through.
func TestTheAgyStopGuardJudgesItsListenerByTheArmedRule(t *testing.T) {
	now := agyStopInput("NO_TOOL_CALL", false)
	eachAgyStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		marked(t, s.engine)
		s.ps.setRow(9005001, &processRow{9005002, 0, 0, 1000, "/home/u/.local/bin/lane subscribe --mine --agy --consumer-pid 9005002 --generation g-1"})
		if reason := s.stop(now); reason != "" {
			t.Error("its listener runs:", reason)
		}
		farLane(t, s.engine, "far-b")
		reason := s.stop(now)
		for _, want := range []string{"lane(s) far-b (on box2):", "listener (pid 9005001) runs, but its stream",
			"lane watch --mine --foreground"} {
			if !strings.Contains(reason, want) {
				t.Errorf("no %q: %q", want, reason)
			}
		}
		if strings.Contains(reason, "subscribe") {
			t.Error("a second listener:", reason)
		}
		path, _ := StreamMarker(s.fake.Own, "box2")
		writeJSONFile(t, path, jsonvalue.NewObject("pid", 9005009, "started", 1100, "machine", "box2", "listener",
			testMark.listener.record(), "lanes", jsonvalue.NewObject("far-b", identityOf(Pointer("far-b")))))
		s.ps.setRow(9005009, &processRow{9005001, 0, 0, 1100, "ssh box2"})
		s.fresh()
		if reason := s.stop(now); reason != "" {
			t.Error("its stream serves the lane there:", reason)
		}
		rows := processRows
		processRows = func(...int64) (map[int64]processRow, bool) { return nil, false }
		if reason := s.stop(now); reason != "" {
			t.Error("ps failed:", reason)
		}
		processRows = rows
		s.ps.setRow(9005002, nil) // its agy ended
		if reason := s.stop(now); !strings.Contains(reason, "far-b (on box2), lane-a:") || !strings.Contains(reason, "listener does not run") {
			t.Error("a dead listener:", reason)
		}
	})
}

func TestTheAgyStopGuardSpeaksOnlyInARootOrACoordinatorLane(t *testing.T) {
	now := agyStopInput("NO_TOOL_CALL", false)
	eachAgyStopScene(t, func(t *testing.T, s *stopScene) {
		s.lane("lane-a", "working")
		s.assign("lane-a", "")
		path := s.statePath("me", ".lane")
		os.MkdirAll(filepath.Dir(path), 0o755)
		t.Setenv("LOOMATIC_LANE", "me")
		for class, speaks := range map[string]bool{ClassWrite: false, ClassAdvise: false, ClassCoordinate: true} {
			s.fresh()
			role := map[string]string{ClassWrite: "dev", ClassAdvise: "advisor", ClassCoordinate: "coordinator"}[class]
			record := jsonvalue.NewObject("pane_id", s.fake.Own, "coordinator", "root", "role", role, "role_class", class)
			if speaks {
				record.Set("orchestrate", true)
				record.Set("depth", 1)
			}
			writeJSONFile(t, path, record)
			if reason := s.stop(now); (reason != "") != speaks {
				t.Errorf("a %s lane: %q", class, reason)
			}
		}
		t.Setenv("LOOMATIC_LANE", "")
		os.RemoveAll(LaneDir("me"))
		for _, name := range []string{"REX_BLOCK", "HERDR_ENV"} {
			t.Setenv(name, "")
		}
		s.fresh()
		if reason := s.stop(now); reason != "" {
			t.Error("outside Rex and Herdr:", reason)
		}
	})
}
