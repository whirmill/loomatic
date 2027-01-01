package lane

// #651 hardening on the process fixtures: a lane here is rerouted here, never placed anew (Rex, with placement on; both
// fakes in process: hardening651_test.go); a lane
// there restarts only on its exact recorded target, and never while its machine is paused or cannot say whether it is
// (Herdr forwarding fixture); a --wt-branch start writes its retained-checkout intent before it makes anything, and
// `lane cleanup` reports and resolves what a failed or interrupted start left (Rex).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestARerouteOfALaneHereOnARexHostNeverPlacesItOnAnotherMachine(t *testing.T) {
	r, here, env := newPlacedRex(t)
	os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(writerRoutes), 0o644)
	first := r.lane([]string{"start", "wl-r", "--role", "writer", "--cwd", here, "--wt-branch", "feat/wl-r"}, env...)
	if machine, _ := placedOn(first); first.code != 0 || machine != "mac" {
		t.Fatal(first)
	}
	os.WriteFile(r.home+"/health.json", []byte(healthJSON(runtimeArch(), 16, 2)), 0o644) // box2 would come first now
	ssh := strings.Count(fileText(r.sshLog), "ssh ")
	done := r.lane([]string{"reroute", "wl-r", "--reason", "a test"}, append(env, "FAKE_AGENT_MODE=idle")...)
	machine, line := placedOn(done)
	if done.code != 0 || machine != "mac" || !strings.Contains(line, "here: --local") ||
		strings.Count(fileText(r.sshLog), "ssh ") != ssh || !exists(r.lanes+"/wl-r/.meta/lane.json") ||
		exists(r.lanes+"/wl-r/.meta/forward.json") {
		t.Fatal("a lane here restarts here on Rex too", done)
	}
}

// startedThere is fix-x started on box2, failed there on its first route: its pointer, as JSON text.
func (f *forward) startedThere(t *testing.T) string {
	t.Helper()
	f.tables(fallbackRoutes, peerRoutes)
	if started := f.roleStartThere(); started.code != 0 {
		t.Fatal(started)
	}
	f.failedThere("claude/claude-a", "⎿ Usage limit reached")
	return fileText(f.lanes + "/fix-x/.meta/forward.json")
}

// untouchedThere is whether the reroute closed nothing there and left the pointer as it was.
func (f *forward) untouchedThere(pointer string) bool {
	return !strings.Contains(strings.Join(f.peerCalls(), "\n"), "herdr pane close") &&
		fileText(f.lanes+"/fix-x/.meta/forward.json") == pointer && f.peerRecord("fix-x")["kind"] == "claude"
}

func TestARerouteOfALaneThereRestartsOnlyOnItsRecordedTarget(t *testing.T) {
	f := newForward(t)
	pointer := f.startedThere(t)
	// box2 is saved again, reached at another SSH target: the lane's restart would go to another machine
	done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1", "FAKE_SAVED_TARGET=me@box9")
	if done.code != 1 || !strings.Contains(done.stderr, "fix-x: its machine box2 now resolves to box2 (herdr, me@box9), not the "+
		"recorded box2 (herdr, me@box): a reroute restarts a lane only on its exact recorded target") ||
		!strings.Contains(done.stderr, "nothing was done") || !f.untouchedThere(pointer) ||
		strings.Contains(fileText(f.calls), "ssh me@box9") {
		t.Fatal(done)
	}
	// on its recorded target it restarts there
	if again := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1"); again.code != 0 ||
		f.peerRecord("fix-x")["kind"] != "pi" || f.pointer("fix-x")["machine"] != "box2" {
		t.Fatal(again)
	}
}

func TestARerouteOfALaneThereIsRefusedBeforeTheCloseWhileItsMachineIsPaused(t *testing.T) {
	f := newForward(t)
	pointer := f.startedThere(t)
	marker := f.peer + "/.remote-pause/pause.json"
	os.MkdirAll(filepath.Dir(marker), 0o755)
	os.WriteFile(marker, []byte(`{"time": "2026-12-31T10:00:00Z", "reason": "cutover", "machine": "box2"}`), 0o644)
	done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1")
	if done.code != 1 || !strings.Contains(done.stderr, "fix-x: box2 has remote starts paused since 2026-12-31T10:00:00Z on box2: "+
		"cutover: its restart there would be refused after the close") || !strings.Contains(done.stderr, "nothing was done") ||
		!f.untouchedThere(pointer) {
		t.Fatal(done)
	}
}

// A machine whose lane is older than #651 says nothing of its pause: the reroute fails closed before the close.
func TestARerouteOfALaneThereIsRefusedWhenItsMachineSaysNothingOfItsPause(t *testing.T) {
	f := newForward(t)
	pointer := f.startedThere(t)
	writeScript(t, f.bin+"/unpaused-lane", "#!/bin/sh\nout=$(mktemp)\nlane \"$@\" > \"$out\"\ncode=$?\n"+
		"sed 's/\"paused\":null,//' \"$out\"\nrm -f \"$out\"\nexit $code\n")
	f.constants["mux_lane.forwarding.REMOTE_TOOL"] = "unpaused-lane"
	done := f.lane([]string{"reroute", "fix-x"}, f.peerConfig(), "FAKE_RESTARTS=1")
	if done.code != 1 || !strings.Contains(done.stderr, "fix-x: box2's lane says nothing of its remote pause (it is older than "+
		"this one): sync the mux component on box2") || !f.untouchedThere(pointer) {
		t.Fatal(done)
	}
}

// A status there that failed, or answered something other than status rows, is no answer: even with its trailer (pause
// null) and an explicit --reason, the reroute fails closed before the close.
func TestARerouteOfALaneThereIsRefusedWhenItsStatusThereFails(t *testing.T) {
	osTest(t, "a forwarding fixture per case, its status answered by a wrapper script")
	for _, c := range []struct{ name, status, refusal string }{
		{"exits-nonzero", "cat \"$out\"\nrm -f \"$out\"\nexit 1\n", "(its status exited 1)"},
		{"not-json", "echo 'not json'\ngrep \"$(printf '\\036')lane-forwarded\" \"$out\"\nrm -f \"$out\"\nexit 0\n",
			"(its output is not JSON)"},
		{"not-rows", "echo '{\"lane\": \"fix-x\"}'\ngrep \"$(printf '\\036')lane-forwarded\" \"$out\"\nrm -f \"$out\"\n" +
			"exit 0\n", "(its output is not a list of status rows)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newForward(t)
			pointer := f.startedThere(t)
			// the status alone (its trailer carries the pause) is answered so; every other command as it is
			writeScript(t, f.bin+"/failing-lane", "#!/bin/sh\nout=$(mktemp)\nlane \"$@\" > \"$out\"\ncode=$?\n"+
				"if grep -q '\"paused\":' \"$out\"; then\n"+c.status+"fi\ncat \"$out\"\nrm -f \"$out\"\nexit $code\n")
			f.constants["mux_lane.forwarding.REMOTE_TOOL"] = "failing-lane"
			done := f.lane([]string{"reroute", "fix-x", "--reason", "a test"}, f.peerConfig(), "FAKE_RESTARTS=1")
			if done.code != 1 || !strings.Contains(done.stderr, "fix-x: box2 did not answer its status before the close "+
				c.refusal+": never rerouted on a guess; nothing was done") || !f.untouchedThere(pointer) {
				t.Fatal(done)
			}
		})
	}
}

// intentOf is the one retained-checkout intent of lane in the state directory lanes: its path and record.
func intentOf(t *testing.T, lanes, lane string) (string, map[string]any) {
	t.Helper()
	found, _ := filepath.Glob(lanes + "/.checkouts/" + lane + "/*.json")
	if len(found) != 1 {
		t.Fatalf("intents of %s: %v", lane, found)
	}
	return found[0], readMap(t, found[0])
}

func TestAFailedWorktreeStartLeavesARetainedIntentThatCleanupReportsAndResolves(t *testing.T) {
	s := newStartupQuotaRex(t)
	writeScript(t, s.bin+"/wt", fakeWT)
	repo := s.tmp + "/repo"
	gitIn(t, "init", "-q", repo)
	tree := s.tmp + "/wt-feat-x"
	done := s.lane([]string{"start", "rev-x", "--role", "review", "--author", "other", "--cwd", repo, "--wt-branch", "feat/x",
		"--route", "1"}, "FAKE_AGENT_MODE=idle", "FAKE_AGENT_MODE_PI=start-error", "FAKE_START_TEXT="+allowance,
		"FAKE_WT_DIR="+s.tmp, "FAKE_LOG="+s.tmp+"/wt.log")
	path, intent := intentOf(t, s.lanes, "rev-x")
	id, _ := intent["start_id"].(string)
	if done.code == 0 || !strings.Contains(done.stdout, "checkout intent "+id+": written before its worktree is made") ||
		!strings.Contains(done.stdout, "checkout intent "+id+" of rev-x: retained, branch feat/x in "+repo+", worktree "+tree+
			": kept; lane cleanup rev-x reports it") || intent["state"] != "retained" || intent["path"] != tree || !isDir(tree) ||
		exists(s.lanes+"/rev-x/.meta/lane.json") {
		t.Fatal(done, intent)
	}
	reported := s.lane([]string{"cleanup", "rev-x"})
	if reported.code != 0 || !strings.Contains(reported.stdout, "its worktree "+tree+" is there: check it") ||
		!strings.Contains(reported.stdout, "lane cleanup rev-x --drop-intent "+id) || !exists(path) {
		t.Fatal(reported)
	}
	os.RemoveAll(tree)
	resolved := s.lane([]string{"cleanup", "rev-x"})
	if resolved.code != 0 || !strings.Contains(resolved.stdout, "resolved: no checkout of it is there; dropped") || exists(path) {
		t.Fatal(resolved)
	}
}

func TestARunningWorktreeStartSupersedesItsIntent(t *testing.T) {
	s := newStartupQuotaRex(t)
	writeScript(t, s.bin+"/wt", fakeWT)
	repo := s.tmp + "/repo"
	gitIn(t, "init", "-q", repo)
	// its first route fails at startup after the worktree is made (retained), the second runs in it: superseded
	done := s.lane([]string{"start", "rev-w", "--role", "review", "--author", "other", "--cwd", repo, "--wt-branch", "feat/w"},
		"FAKE_AGENT_MODE=idle", "FAKE_AGENT_MODE_PI=start-error", "FAKE_START_TEXT="+allowance, "FAKE_WT_DIR="+s.tmp,
		"FAKE_LOG="+s.tmp+"/wt.log")
	found, _ := filepath.Glob(s.lanes + "/.checkouts/rev-w/*.json")
	if done.code != 0 || strings.Count(done.stdout, "written before its worktree is made") != 1 || len(found) != 0 ||
		s.record("rev-w")["cwd"] != s.tmp+"/wt-feat-w" {
		t.Fatal(done, found)
	}
}

// A start killed after its worktree was made leaves its intent unknown, with no path: cleanup finds the branch's
// worktree and reports it; --drop-intent drops the intent once it was checked, leaving the worktree as it is.
func TestAnInterruptedWorktreeStartLeavesAnIntentCleanupReports(t *testing.T) {
	s := newStartupQuotaRex(t)
	repo := s.tmp + "/repo"
	gitIn(t, "init", "-q", repo)
	commitIn(t, repo, "first")
	tree := s.tmp + "/wt-feat-k"
	writeScript(t, s.bin+"/wt", "#!/bin/sh\ngit -C \"$2\" worktree add -q -b feat/k \""+tree+"\" >/dev/null 2>&1\nkill -9 $PPID\nsleep 5\n")
	done := s.lane([]string{"start", "rev-k", "--role", "review", "--author", "other", "--cwd", repo, "--wt-branch", "feat/k"},
		"FAKE_AGENT_MODE=idle")
	path, intent := intentOf(t, s.lanes, "rev-k")
	id, _ := intent["start_id"].(string)
	if done.code == 0 || intent["state"] != "unknown" || intent["path"] != nil || !isDir(tree) {
		t.Fatal(done, intent)
	}
	reported := s.lane([]string{"cleanup", "rev-k"})
	if reported.code != 0 || !strings.Contains(reported.stdout, "checkout intent "+id+" of rev-k: unknown, branch feat/k in "+repo+
		", its worktree path not known yet: its worktree "+tree+" is there") || !exists(path) {
		t.Fatal(reported)
	}
	dropped := s.lane([]string{"cleanup", "rev-k", "--drop-intent", id})
	if dropped.code != 0 || !strings.Contains(dropped.stdout, "dropped as asked; its worktree, if any, is left as it is") ||
		exists(path) || !isDir(tree) {
		t.Fatal(dropped)
	}
}
