package lane

// #470 PR 2, the owner-facing coordinator lane (topology B: `lane start --role coordinator --owner-facing`): only a
// root starts one, on its own machine; its record names whom it answers to (reports_to = "user"); its brief sends its
// questions to the owner; status, a --mine watch, a send and the lane guard ask nobody to wait on it; inside it lanes
// start as deep as any coordinator lane's; a reroute keeps it owner-facing. The tests write the role, class and field
// by their words, so that they fail by assertion on a binary without them.

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/internal/placement"
)

// explicitCoordinator are the flags of a coordinator lane's start without a [roles.coordinator].
var explicitCoordinator = []string{"--role", "coordinator", "--kind", "claude", "--model", "claude-a", "--effort", "high"}

// ownerFacing makes lane's start record an owner-facing coordinator lane's, as start records it.
func ownerFacing(e *engine, lane string) {
	e.updateStart(lane, func(data *jsonvalue.Object) {
		data.Set("role", "coordinator").Set("role_class", "coordinate").Set("orchestrate", true).Set("depth", 1).
			Set("reports_to", "user")
	})
}

func TestAnOwnerFacingCoordinatorLaneIsStartedOnlyByARootAndOnlyAsACoordinator(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		t.Setenv("LANE_MAX_DEPTH", "3") // the depth refuses none of these starts
		checks := e.logins()
		refused := func(why string, flags ...string) {
			t.Helper()
			code, out, errs := e.start(checks, "own-z", append(flags, "--owner-facing")...)
			if code != 1 || out != "" || errs != "lane start: "+why+"\n" || e.fake.NamedAgent("own-z") != "" ||
				len(checks.asked) != 0 || exists(e.statePath("own-z", ".lane")) {
				t.Errorf("%v: %d %q %q; login checks %v", flags, code, out, errs, checks.asked)
			}
		}
		refused("--owner-facing needs --role coordinator", "--role", "review", "--kind", "claude", "--model", "claude-a")
		refused("--owner-facing needs --role coordinator", "--role", "advisor", "--kind", "claude", "--model", "claude-a",
			"--effort", "high")
		refused("--owner-facing needs --role coordinator", "--kind", "claude")
		refused("--owner-facing is local only in this version: no --machine", append([]string{"--machine", "tower"},
			explicitCoordinator...)...)

		// a root starts it, and its record names whom it answers to; a coordinator lane without the flag names nobody
		code, out, errs := e.start(checks, "own-a", append([]string{"--owner-facing"}, explicitCoordinator...)...)
		record := e.startRecord("own-a")
		if code != 0 || record.Value("reports_to") != "user" || record.Value("role_class") != "coordinate" ||
			record.Value("orchestrate") != true || !jsonvalue.Eq(record.Value("depth"), 1) ||
			!strings.Contains(out, "lane send own-a --brief --no-wait (it answers to the owner: arm no wait on it)\n") {
			t.Fatalf("%d %s %s %v", code, out, errs, record)
		}
		if code, out, errs := e.start(checks, "sub-a", explicitCoordinator...); code != 0 || e.startRecord("sub-a").Has("reports_to") ||
			!strings.Contains(out, "lane send sub-a --brief\n") {
			t.Fatalf("plain: %d %s %s", code, out, errs)
		}
		// neither coordinator lane starts one
		for _, lane := range []string{"own-a", "sub-a"} {
			back := inLanePane(t, e, lane, e.fake.NamedAgent(lane))
			refused("--owner-facing is started only from a root, not from a lane", explicitCoordinator...)
			back()
		}
	})
	// placement never moves it: a start of class coordinate stays here
	args := &StartArgs{WtBranch: "feat/x"}
	args.Class = ClassCoordinate
	if why := stayHere(args, &placement.Config{Policy: placement.PolicyBalanced}); why != "role class coordinate" {
		t.Error(why)
	}
}

func TestAnOwnerFacingCoordinatorsBriefTellsItToAskTheOwner(t *testing.T) {
	const rule = "- You answer to the owner, in this pane: ask them with your own question tool, and report\n" +
		"  to them. The root that started you advises; it holds no authority over you. A direction\n" +
		"  it sends carries the owner's words: confirm with the owner any decision the contract\n" +
		"  reserves to them before acting on it.\n"
	upward := []string{"Questions and blockers go in the result file", "never\n  through your own user-question tool",
		"At a mid-task decision point run `lane checkpoint", "--kind question", "send the rest up", "coordinator's answer first"}
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		brief := func(lane string) (string, string) {
			t.Helper()
			code, out, errs := e.run("brief", lane, "--task", briefTask(t, e.base), "--read-only")
			if code != 0 {
				t.Fatalf("%s: %d %s %s", lane, code, out, errs)
			}
			path, _, _ := strings.Cut(strings.TrimPrefix(out, "brief: "), "\n")
			return fileText(path), out
		}
		pane := e.lane("own-a", "idle")
		ownerFacing(e, "own-a")
		text, out := brief("own-a")
		for _, want := range []string{rule, "- You are a coordinator lane: load the orchestration skill",
			"Answer their questions within this assignment; ask the\n  owner the rest. Close your lanes before your result.",
			"need the\n  owner's answer first.", "as `lane-heavy <command>`", "- Result: write your whole result to "} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q", want)
			}
		}
		for _, line := range upward {
			if strings.Contains(text, line) {
				t.Errorf("kept %q", line)
			}
		}
		if !strings.Contains(out, "next: lane send own-a --brief --no-wait (it answers to the owner: arm no wait on it)\n") {
			t.Error(out)
		}
		// its header and its prompt name the pane that started it as an adviser, not as its coordinator
		started := "started by pane " + e.fake.Own + ", which advises; you answer to the owner. Read and follow "
		if !strings.Contains(text, "\n- Started by: pane "+e.fake.Own+", which advises\n") || strings.Contains(text, "- Coordinator: ") ||
			!strings.Contains(out, "\nprompt: You are a delegated root "+started) {
			t.Errorf("%s\n%s", out, text)
		}
		if code, sent, errs := e.run("send", "own-a", "--brief", "--no-wait"); code != 0 ||
			len(e.paneView(pane).Prompts) != 1 || !strings.Contains(e.paneView(pane).Prompts[0], "You are a delegated root "+started) {
			t.Errorf("sent: %d %s %s %v", code, sent, errs, e.paneView(pane).Prompts)
		}
		// a coordinator lane that answers to its coordinator keeps every line
		e.lane("sub-a", "idle")
		ownerFacing(e, "sub-a")
		e.updateStart("sub-a", func(data *jsonvalue.Object) { data.Delete("reports_to") })
		text, out = brief("sub-a")
		for _, line := range upward {
			if !strings.Contains(text, line) {
				t.Errorf("sub-a lost %q", line)
			}
		}
		if !strings.Contains(text, "\n- Coordinator: pane "+e.fake.Own+"\n") || strings.Contains(text, "Started by") ||
			!strings.Contains(out, "\nprompt: You are a delegated root for coordinator pane "+e.fake.Own+". Read and follow ") {
			t.Errorf("sub-a: %s\n%s", out, text)
		}
		if strings.Contains(text, "You answer to the owner") || !strings.Contains(out, "next: lane send sub-a --brief --timeout-min <n>") {
			t.Errorf("sub-a: %s\n%s", out, text)
		}
	})
}

func TestStatusAndAMineWatchLeaveAnOwnerFacingCoordinatorLaneAlone(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "own-a")
		ownerFacing(e, "own-a")
		nags := []string{"NO WAIT ARMED", "IDLE, NO RESULT", "no wait armed", "not told yet", "warning:"}
		quiet := func(when string) string {
			t.Helper()
			code, out, errs := e.run("status")
			if code != 0 || !strings.Contains(out, "own-a  ") {
				t.Fatalf("%s: %d %s %s", when, code, out, errs)
			}
			for _, nag := range nags {
				if strings.Contains(out+errs, nag) {
					t.Errorf("%s: %q in %s %s", when, nag, out, errs)
				}
			}
			return out
		}
		quiet("working")
		e.setAgent(pane, "blocked") // a question to the owner, open in its pane: marked, the root warned of nothing
		if out := quiet("blocked"); !strings.Contains(out, "WAITING FOR INPUT") {
			t.Error(out)
		}
		e.setAgent(pane, "idle")
		quiet("idle")
		if code, out, errs := e.run("send", "own-a", "the owner: \"ship it\"", "--no-wait"); code != 0 ||
			strings.Contains(out, "No wait is armed") || !strings.Contains(out, "It answers to the owner in its pane: arm no wait on it.") {
			t.Errorf("send: %d %s %s", code, out, errs)
		}
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		quiet("its result written")
		mine := []string{"watch", "--mine", "--foreground", "--timeout-min", "0.05"}
		if code, out, errs := e.run(mine...); code != 0 || !strings.Contains(out, "none of your lanes is open (coordinator "+
			e.fake.Own+"): nothing to watch") {
			t.Errorf("watch --mine: %d %s %s", code, out, errs)
		}
		// beside a plain lane, the watch follows that one alone, and status still warns of it
		sentWorking(t, e, "lane-b")
		if code, out, errs := e.run(mine...); code != 0 || !strings.Contains(out, "no event from lane-b ") {
			t.Errorf("beside lane-b: %d %s %s", code, out, errs)
		}
		if _, out, errs := e.run("status"); !strings.Contains(out, "NO WAIT ARMED") || !strings.Contains(out+errs, "lane-b is working and no wait is armed") {
			t.Errorf("lane-b: %s %s", out, errs)
		}
	})
}

func TestARootsStatusWarnsOfNoLaneUnderAnOwnerFacingCoordinatorLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		child := func(lane, agent, parent, pane string) string {
			at := e.lane(lane, agent)
			e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("parent", parent).Set("coordinator", pane).Set("depth", 2) })
			return at
		}
		own, plain := e.lane("own-a", "idle"), e.lane("sub-p", "idle")
		ownerFacing(e, "own-a")
		ownerFacing(e, "sub-p")
		e.updateStart("sub-p", func(data *jsonvalue.Object) { data.Delete("reports_to") })
		child("kid-w", "working", "own-a", own)
		nested := child("kid-c", "blocked", "own-a", own)
		child("kid-n", "working", "kid-c", nested)
		child("kid-p", "working", "sub-p", plain)
		warned := func(argv ...string) (string, map[string]bool) {
			t.Helper()
			code, out, errs := e.run(argv...)
			_, listed, _ := e.run(append(argv, "--json")...)
			if code != 0 {
				t.Fatalf("%v: %d %s %s", argv, code, out, errs)
			}
			lanes := map[string]bool{}
			for _, row := range jsonRows(t, listed) {
				lanes[row["lane"].(string)] = len(row["warnings"].([]any)) > 0
			}
			return out, lanes
		}
		// the root sees them all as they are, and is asked to act on the plain coordinator's lane alone
		for _, argv := range [][]string{{"status"}, {"status", "--all"}} {
			out, lanes := warned(argv...)
			for lane, want := range map[string]bool{"own-a": false, "kid-w": false, "kid-c": false, "kid-n": false, "kid-p": true} {
				if got, shown := lanes[lane]; !shown || got != want {
					t.Errorf("%v: %s shown %v, warned %v, not %v", argv, lane, shown, got, want)
				}
			}
			if strings.Count(out, "[NO WAIT ARMED]") != 4 || strings.Count(out, "[WAITING FOR INPUT]") != 1 ||
				!strings.Contains(out, "warning: 1 lane(s) need you: kid-p (see each warning above)") {
				t.Errorf("%v: %s", argv, out)
			}
		}
		// the owner-facing lane is their coordinator: its own status still warns of them
		defer inLanePane(t, e, "own-a", own)()
		if out, lanes := warned("status"); !lanes["kid-w"] || !lanes["kid-c"] || !lanes["kid-n"] || lanes["own-a"] ||
			!strings.Contains(out, "warning: 3 lane(s) need you: ") {
			t.Errorf("own-a's status: %v %s", lanes, out)
		}
	})
}

func TestARootsStatusWarnsOfNoLaneAnOwnerFacingCoordinatorLaneRunsOnAnotherMachine(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	path := f.lanes + "/fix-x/.meta/forward.json"
	pointer := readMap(t, path)
	pointer["coordinator"], pointer["parent"] = "w9:p5", "own-a"
	writeLaneJSON(t, path, pointer)
	pending := f.pendingPath("pend-y")
	writePending := func() {
		writeLaneJSON(t, pending, map[string]any{"machine": "box2", "backend": "herdr", "target": "box2",
			"nonce": "0123456789abcdef0123456789abcdef", "branch": nil, "cwd": f.worktree, "coordinator": "w9:p5", "pending": 1.0})
	}
	writePending()
	own := map[string]any{"pane_id": "w9:p5", "tab_id": "w9:t5", "workspace_id": "w9", "kind": "claude", "cwd": f.base,
		"coordinator": "w9:p1", "started": 1.0, "generation": "gen-own-a", "role": "coordinator", "role_class": "coordinate",
		"orchestrate": true, "depth": 1, "reports_to": "user"}
	writeLaneJSON(t, f.lanes+"/own-a/.meta/lane.json", own)
	status := func(extra ...string) string {
		t.Helper()
		shown := f.lane([]string{"status"}, append(extra, "FAKE_STATE=working")...)
		if shown.code != 0 || !strings.Contains(shown.stdout, "\nfix-x  ") || !strings.Contains(shown.stdout, "  on box2  ") {
			t.Fatal(shown)
		}
		return shown.stdout
	}
	if out := status(); !strings.Contains(out, "[NO WAIT ARMED]") || strings.Contains(out, "warning:") || !exists(pending) {
		t.Errorf("the root's: pending kept %v; %s", exists(pending), out)
	}
	if out := status("FAKE_SSH_DOWN=1"); !strings.Contains(out, "unknown: box2 not answering") || strings.Contains(out, "warning:") {
		t.Errorf("the root's, box2 down: %s", out)
	}
	// its own status warns of it, and resolves its pending start
	inPane := []string{"LOOMATIC_LANE=own-a", "HERDR_PANE_ID=w9:p5"}
	if out := status(append(inPane, "FAKE_SSH_DOWN=1")...); !strings.Contains(out, "warning: on box2: ") {
		t.Errorf("its own, box2 down: %s", out)
	}
	if out := status(inPane...); !strings.Contains(out, "need you: fix-x ") || exists(pending) {
		t.Errorf("its own: pending kept %v; %s", exists(pending), out)
	}
	// a coordinator lane that answers to the root: the root is warned, as before
	delete(own, "reports_to")
	writeLaneJSON(t, f.lanes+"/own-a/.meta/lane.json", own)
	writePending()
	if out := status(); !strings.Contains(out, "need you: ") || !strings.Contains(out, "fix-x is working and no wait is armed") || exists(pending) {
		t.Errorf("a plain coordinator lane's: pending kept %v; %s", exists(pending), out)
	}
}

func TestAForwardedOwnerFacingStartIsRefusedWithNothingCreated(t *testing.T) {
	f := newForward(t)
	out := f.forwardedThere(append([]string{"start", "own-f", "--cwd", f.worktree, "--owner-facing"}, explicitCoordinator[2:]...),
		map[string]any{"role": "coordinator", "role_class": "coordinate", "routed": nil, "explicit": []any{}}, nil)
	if trailer := trailerOf(out); out.code != 1 || !strings.Contains(out.stderr+out.stdout, "--owner-facing is local only in this version: no --machine") ||
		trailer == nil || trailer["created"] != false || exists(f.peer+"/own-f/.meta/lane.json") || !f.noTabThere() {
		t.Fatal(out)
	}
}

func TestAnOwnerFacingCoordinatorLaneStartsPlainLanesWithinTheDepth(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		if code, out, errs := e.start(checks, "own-a", append([]string{"--owner-facing"}, explicitCoordinator...)...); code != 0 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		pane := e.fake.NamedAgent("own-a")
		defer inLanePane(t, e, "own-a", pane)()
		code, out, errs := e.start(checks, "plain-a", "--kind", "claude")
		record := e.startRecord("plain-a")
		if code != 0 || !jsonvalue.Eq(record.Value("depth"), 2) || record.Value("parent") != "own-a" ||
			record.Value("coordinator") != pane || record.Has("reports_to") || record.Has("orchestrate") {
			t.Fatalf("plain: %d %s %s %v", code, out, errs, record)
		}
		code, out, errs = e.start(checks, "sub-a", explicitCoordinator...)
		if code != 1 || !strings.Contains(errs, "sub-a: a coordinator lane started by coordinator lane own-a would be at depth 2, "+
			"beyond LANE_MAX_DEPTH=1") || e.startRecord("sub-a") != nil || e.fake.NamedAgent("sub-a") != "" {
			t.Errorf("coordinator: %d %s %s", code, out, errs)
		}
	})
}

func TestARerouteKeepsAnOwnerFacingCoordinatorLaneOwnerFacing(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.routing("[roles.coordinator]\nclass = \"coordinate\"\nabout = \"coordinates\"\nroutes = [\n" +
			"  { kind = \"claude\", model = \"claude-a\", effort = \"high\" },\n" +
			"  { kind = \"claude\", model = \"claude-b\", effort = \"high\" },\n]\n")
		checks := e.logins()
		if code, out, errs := e.start(checks, "own-a", "--role", "coordinator", "--owner-facing"); code != 0 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		started := e.startRecord("own-a").Str("generation")
		e.setAgent(e.fake.NamedAgent("own-a"), "idle")
		if code, out, errs := e.run("brief", "own-a", "--task", briefTask(t, e.base), "--read-only"); code != 0 {
			t.Fatalf("brief: %d %s %s", code, out, errs)
		}
		// a lane may not start it again, so it is refused before the close, not after it
		e.lane("sub-a", "idle")
		ownerFacing(e, "sub-a")
		t.Setenv("LANE_MAX_DEPTH", "3")
		back := inLanePane(t, e, "sub-a", e.fake.NamedAgent("sub-a"))
		code, out, errs := e.run("reroute", "own-a", "--reason", "a test")
		back()
		if code != 1 || !strings.Contains(errs, "--owner-facing is started only from a root") ||
			e.startRecord("own-a").Str("generation") != started {
			t.Fatalf("inside a lane: %d %s %s", code, out, errs)
		}
		code, out, errs = e.run("reroute", "own-a", "--reason", "a test")
		record := e.startRecord("own-a")
		if code != 0 || record.Str("generation") == started || record.Value("model") != "claude-b" ||
			record.Value("reports_to") != "user" {
			t.Fatalf("%d %s %s %v", code, out, errs, record)
		}
		// its brief is sent again as an owner-facing lane's, and nobody is told to wait on it
		prompts := e.paneView(e.fake.NamedAgent("own-a")).Prompts
		if len(prompts) != 1 || !strings.HasPrefix(prompts[0], "You are a delegated root started by pane "+e.fake.Own+
			", which advises; you answer to the owner. Read and follow ") || !strings.Contains(prompts[0], "you are its restart on another route") {
			t.Errorf("prompts %q", prompts)
		}
		if !strings.Contains(out, "It answers to the owner in its pane: arm no wait on it.") || strings.Contains(out, "arm a wait on it") {
			t.Errorf("reroute: %s", out)
		}
	})
}

func TestARerouteThatSentNoPromptPrintsAnOwnerFacingLanesSendWithNoWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.routing("[roles.coordinator]\nclass = \"coordinate\"\nabout = \"coordinates\"\nroutes = [\n" +
			"  { kind = \"claude\", model = \"claude-a\", effort = \"high\" },\n" +
			"  { kind = \"claude\", model = \"claude-b\", effort = \"high\" },\n]\n")
		checks := e.logins()
		saved := rerouteStart
		defer func() { rerouteStart = saved }()
		dialog := func(p *parsed, args *StartArgs) (int, error) { // it restarts, then stops at a startup dialog
			if code, err := saved(p, args); code != 0 || err != nil {
				t.Fatal(code, err)
			}
			return 0, FailCode(3, "a startup dialog")
		}
		for lane, noWait := range map[string]string{"own-a": " --no-wait", "sub-a": ""} { // sub-a: a plain coordinator lane
			flags := []string{"--role", "coordinator"}
			if noWait != "" {
				flags = append(flags, "--owner-facing")
			}
			reroute := func(code int, words string) {
				t.Helper()
				e.setAgent(e.fake.NamedAgent(lane), "idle")
				if got, out, errs := e.run("reroute", lane, "--reason", "a test", "--route", "2"); got != code || !strings.Contains(out+errs, words) {
					t.Errorf("%s: %d, not %d with %q: %s %s", lane, got, code, words, out, errs)
				}
			}
			if code, out, errs := e.start(checks, lane, flags...); code != 0 {
				t.Fatalf("%s: %d %s %s", lane, code, out, errs)
			}
			prompt := "send its prompt again yourself (lane send " + lane + " <its prompt>" + noWait + ")\n"
			reroute(0, lane+" restarted; it had no brief from lane brief: "+prompt)
			rerouteStart = dialog
			reroute(3, "then "+prompt)
			if code, out, errs := e.run("brief", lane, "--task", briefTask(t, e.base), "--read-only"); code != 0 {
				t.Fatalf("brief %s: %d %s %s", lane, code, out, errs)
			}
			reroute(3, "then resend its brief with the restart note: lane send "+lane+" --brief"+noWait+"\n")
			rerouteStart = saved
		}
	})
}

func TestTheGuardLeavesAnOwnerFacingCoordinatorLaneToTheOwner(t *testing.T) {
	s := newGuardScene(t)
	result := s.base + "/result.md"
	for _, reportsTo := range []string{"user", ""} {
		record := map[string]any{"pane_id": "w1:p5", "role": "coordinator", "role_class": "coordinate"}
		if reportsTo != "" {
			record["reports_to"] = reportsTo
		}
		s.coordinate(map[string]string{"own-a": "blocked"}, map[string]map[string]any{"own-a": record})
		told := len(s.fire("w1:p5", "blocked", "")) + len(s.fire("w1:p1", "idle", ""))
		s.setAgent("w1:p5", "idle")
		os.Remove(result)
		s.assign("own-a", result, now()-60, true, true)
		os.WriteFile(result, []byte("x\nRESULT: done\n"), 0o644)
		told += len(s.fire("w1:p5", "idle", ""))
		if want := map[string]int{"user": 0, "": 3}[reportsTo]; told != want {
			t.Errorf("reports_to %q: %d notices, not %d", reportsTo, told, want)
		}
	}
}

// #490: only an owner-facing lane's environment says whom it answers to, on its start and on its reroute: the harness
// hooks' notify gates pass on it.
func TestOnlyAnOwnerFacingLanesEnvironmentSaysItReportsToTheOwner(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.routing("[roles.coordinator]\nclass = \"coordinate\"\nabout = \"coordinates\"\nroutes = [\n" +
			"  { kind = \"claude\", model = \"claude-a\", effort = \"high\" },\n" +
			"  { kind = \"claude\", model = \"claude-b\", effort = \"high\" },\n]\n")
		checks := e.logins()
		marker := func(lane string) (string, bool) {
			t.Helper()
			env := e.paneView(e.fake.NamedAgent(lane)).Env
			if env["LOOMATIC_LANE"] != lane {
				t.Fatalf("%s: environment %v", lane, env)
			}
			value, ok := env["LOOMATIC_LANE_REPORTS_TO"]
			return value, ok
		}
		if code, out, errs := e.start(checks, "own-a", "--role", "coordinator", "--owner-facing"); code != 0 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if value, _ := marker("own-a"); value != "user" {
			t.Errorf("owner-facing: LOOMATIC_LANE_REPORTS_TO=%q", value)
		}
		if code, out, errs := e.start(checks, "sub-a", "--role", "coordinator"); code != 0 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if value, ok := marker("sub-a"); ok {
			t.Errorf("a plain coordinator lane: LOOMATIC_LANE_REPORTS_TO=%q", value)
		}
		e.setAgent(e.fake.NamedAgent("own-a"), "idle")
		if code, out, errs := e.run("brief", "own-a", "--task", briefTask(t, e.base), "--read-only"); code != 0 {
			t.Fatalf("brief: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("reroute", "own-a", "--reason", "a test"); code != 0 {
			t.Fatalf("reroute: %d %s %s", code, out, errs)
		}
		if value, _ := marker("own-a"); value != "user" {
			t.Errorf("rerouted: LOOMATIC_LANE_REPORTS_TO=%q", value)
		}
	})
}

// #545: only an advisor lane's environment says its questions go to the owner, on its start and on its reroute: the
// harness hooks' notify gates pass on it. It still answers to its coordinator: no reports_to, in its environment or
// its record; an owner-facing or a plain coordinator lane gets no such marker.
func TestOnlyAnAdvisorLanesEnvironmentSaysItsQuestionsGoToTheOwner(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.routing("[roles.coordinator]\nclass = \"coordinate\"\nabout = \"coordinates\"\nroutes = [\n" +
			"  { kind = \"claude\", model = \"claude-a\", effort = \"high\" },\n]\n" +
			"[roles.advisor]\nclass = \"advise\"\nabout = \"advises\"\nroutes = [\n" +
			"  { kind = \"claude\", model = \"claude-a\", effort = \"high\" },\n" +
			"  { kind = \"claude\", model = \"claude-b\", effort = \"high\" },\n]\n")
		checks := e.logins()
		markers := func(lane string) map[string]string {
			t.Helper()
			env := e.paneView(e.fake.NamedAgent(lane)).Env
			if env["LOOMATIC_LANE"] != lane {
				t.Fatalf("%s: environment %v", lane, env)
			}
			found := map[string]string{}
			for _, key := range []string{"LOOMATIC_LANE_NOTIFY", "LOOMATIC_LANE_REPORTS_TO"} {
				if value, ok := env[key]; ok {
					found[key] = value
				}
			}
			return found
		}
		advisor := map[string]string{"LOOMATIC_LANE_NOTIFY": "owner"}
		if code, out, errs := e.start(checks, "adv-a", "--role", "advisor"); code != 0 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if got := markers("adv-a"); !reflect.DeepEqual(got, advisor) {
			t.Errorf("an advisor lane: %v", got)
		}
		if record := e.startRecord("adv-a"); record.Has("reports_to") {
			t.Errorf("an advisor lane's record: %v", record)
		}
		for _, lane := range [][]string{{"own-a", "--owner-facing"}, {"sub-a"}} {
			if code, out, errs := e.start(checks, lane[0], append([]string{"--role", "coordinator"}, lane[1:]...)...); code != 0 {
				t.Fatalf("%d %s %s", code, out, errs)
			}
			if got, has := markers(lane[0])["LOOMATIC_LANE_NOTIFY"]; has {
				t.Errorf("%s: LOOMATIC_LANE_NOTIFY=%q", lane[0], got)
			}
		}
		e.setAgent(e.fake.NamedAgent("adv-a"), "idle")
		if code, out, errs := e.run("brief", "adv-a", "--task", briefTask(t, e.base), "--read-only"); code != 0 {
			t.Fatalf("brief: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("reroute", "adv-a", "--reason", "a test"); code != 0 {
			t.Fatalf("reroute: %d %s %s", code, out, errs)
		}
		if got := markers("adv-a"); !reflect.DeepEqual(got, advisor) {
			t.Errorf("rerouted: %v", got)
		}
	})
}
