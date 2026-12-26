package lane

// #533: an advisor lane idle while it waits for the owner is no stuck lane. A wait or watch of it ends on its
// checkpoint, a dialog or its end, not on quiet, and `lane status` marks it neither quiet nor [IDLE, NO RESULT],
// unless a consultation is pending: its current result file is not its brief's and has no RESULT: line yet
// (PendingConsultation). Claude Code's own fsmonitor wrapper shell is no own job of a lane.

import (
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// briefedAdvisor is an advisor lane briefed and sent its brief, then idle, the owner talking to it: its pane and its
// brief's result file.
func briefedAdvisor(t *testing.T, e *engine, lane string) (string, string) {
	t.Helper()
	pane := advisorLane(e, lane, "idle")
	where := e.where(pane)
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("server", where.Server); data.Set("instance", where.Instance) })
	if code, out, errs := e.run("brief", lane, "--task", briefTask(t, e.base), "--read-only"); code != 0 {
		t.Fatal(code, out, errs)
	}
	if code, out, errs := e.run("send", lane, "--brief", "--no-wait"); code != 0 {
		t.Fatal(code, out, errs)
	}
	record, _ := e.assignment(pane, lane)
	result := jsonvalue.Str(record.Value("result_path"))
	if brief := jsonvalue.Str(StartRecord(lane).Value("brief_result")); result == "" || result != brief {
		t.Fatalf("the brief's result file %q, the assignment's %q", brief, result)
	}
	e.setAgent(pane, "working")
	e.setAgent(pane, "idle")
	return pane, result
}

func TestAWaitOrWatchOfAnAdvisorWaitingForTheOwnerNeverEndsQuiet(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		t.Setenv("LANE_IDLE_GRACE_S", "0.3")
		quiet := "without a RESULT: line"
		// one advisor per command: a quiet is reported once per send, so one told would hide it from the next
		for lane, argv := range map[string][]string{"adv-w": {"watch", "adv-w"}, "adv-m": {"watch", "--mine"},
			"adv-t": {"wait", "adv-t"}} {
			briefedAdvisor(t, e, lane)
			code, out, errs := e.run(append(argv, "--foreground", "--timeout-min", "0.05")...)
			if strings.Contains(out, quiet) || strings.Contains(out, "quiet") || code == 4 {
				t.Errorf("%v ended on the advisor's quiet: %d %s %s", argv, code, out, errs)
			}
		}
		pane, _ := briefedAdvisor(t, e, "adv-a")
		// its checkpoint still ends it
		r := e.background("watch", "adv-a", "--foreground", "--timeout-min", "30")
		if !r.stillRunning(5 * time.Second) {
			t.Fatalf("it ended before the decision: %d %s %s", r.code, r.out, r.errs)
		}
		kindCheckpoint(t, e.statePath("adv-a", ".checkpoints"), pane, "decision", "the owner: \"blue\". It sets the colour.")
		r.wait(t, time.Minute)
		if r.code != 4 || !strings.Contains(r.out, "OWNER DECISION (relayed by an advisor): the owner: \"blue\"") {
			t.Fatalf("its decision: %d %s %s", r.code, r.out, r.errs)
		}
		// a pending consultation (send --new-result, no RESULT: line yet) keeps the quiet, reported once per send
		for _, argv := range [][]string{{"watch", "adv-a"}, {"wait", "adv-a"}} {
			if code, out, errs := e.run("send", "adv-a", "a pointed question", "--new-result", "--no-wait"); code != 0 {
				t.Fatal(code, out, errs)
			}
			record, _ := e.assignment(pane, "adv-a")
			asked := jsonvalue.Str(record.Value("result_path"))
			e.setAgent(pane, "working")
			e.setAgent(pane, "idle")
			code, out, errs := e.run(append(argv, "--foreground", "--timeout-min", "0.05")...)
			if !strings.Contains(out, quiet+" in "+asked) {
				t.Errorf("%v on a pending consultation: %d %s %s", argv, code, out, errs)
			}
		}
	})
}

func TestStatusMarksAnAdvisorStuckOnlyWithAPendingConsultation(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		pane, _ := briefedAdvisor(t, e, "adv-a")
		code, text, errs := e.run("status")
		row := e.statusRows()["adv-a"]
		if code != 0 || row["situation"] != "idle" || strings.Contains(text, "IDLE, NO RESULT") ||
			strings.Contains(text, "no fresh RESULT: line") || strings.Contains(text, "(quiet)") {
			t.Fatalf("an advisor waiting for the owner: %d %v %s %s", code, row, text, errs)
		}
		if code, out, errs := e.run("send", "adv-a", "a pointed question", "--new-result", "--no-wait"); code != 0 {
			t.Fatal(code, out, errs)
		}
		e.setAgent(pane, "working")
		e.setAgent(pane, "idle")
		_, text, _ = e.run("status")
		row = e.statusRows()["adv-a"]
		if row["situation"] != "quiet" || !strings.Contains(text, "[IDLE, NO RESULT]") ||
			!strings.Contains(text, "adv-a is idle since its last send with no fresh RESULT: line and no wait armed") {
			t.Fatalf("a pending consultation: %v %s", row, text)
		}
		record, _ := e.assignment(pane, "adv-a")
		writeText(t, jsonvalue.Str(record.Value("result_path")), "my advice\nRESULT: done\n")
		e.run("result", "adv-a")
		_, text, _ = e.run("status")
		if strings.Contains(text, "IDLE, NO RESULT") || strings.Contains(text, "(quiet)") {
			t.Errorf("an answered consultation: %s", text)
		}
	})
}

func TestClaudeCodesFsmonitorWrapperIsNoOwnJob(t *testing.T) {
	engineSetup(t)
	saved := commandLine
	t.Cleanup(func() { commandLine = saved })
	args := map[int]string{}
	commandLine = func(pid int) string { return args[pid] }
	// the harness started 2 h ago, its fsmonitor wrapper an hour later: a shell well past the harness's grace
	listing := strings.Join([]string{
		"  100     1  02:00:00 -zsh", "  200   100  01:59:58 /opt/bin/claude",
		"  300   200  01:00:00 /bin/sh", "  301   300  01:00:00 /opt/homebrew/bin/git", "  302   300  01:00:00 /bin/sh"}, "\n")
	args[301] = "/opt/homebrew/bin/git -c core.fsmonitor= --literal-pathspecs fsmonitor--daemon run"
	if job := JobIn(listing, 100); job != nil {
		t.Errorf("the harness's fsmonitor daemon: %+v", job)
	}
	// a shell running another git command is still the lane's job
	args[301] = "/opt/homebrew/bin/git push origin feat/x"
	if job := JobIn(listing, 100); job == nil || job.String() != "pid 300 (sh, git)" {
		t.Errorf("a git push: %+v", job)
	}
	// a real job beside the wrapper is found
	args[301] = "/opt/homebrew/bin/git fsmonitor--daemon run"
	listing += "\n  400   200  00:30:00 /bin/zsh\n  401   400  00:30:00 npm"
	if job := JobIn(listing, 100); job == nil || job.String() != "pid 400 (zsh, npm)" {
		t.Errorf("a job beside the wrapper: %+v", job)
	}
}
