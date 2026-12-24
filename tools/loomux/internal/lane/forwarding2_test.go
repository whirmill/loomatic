package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 2: one writer per worktree there (ForwardedWriterTests) and
// `lane remote pause|resume|status` (RemotePauseTests, first half).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type forwardWriter struct {
	*forward
	repo, tree string
}

func newForwardWriter(t *testing.T) *forwardWriter {
	inOSLayer(t)
	f := newForward(t)
	writeScript(t, f.bin+"/wt", fakeWT)
	return &forwardWriter{f, gitRepo(t, f.base+"/repo", ""), f.base + "/wt-feat-x"}
}

// writer is a writer's start of feat/x: forwarded to box2, or (onBox2) made on box2 itself, with its state.
func (w *forwardWriter) writer(lane string, onBox2 bool, extra ...string) laneRun {
	extra = append([]string{"FAKE_WT_DIR=" + w.base}, extra...)
	if onBox2 {
		return w.lane([]string{"start", lane, "--kind", "claude", "--cwd", w.repo, "--wt-branch", "feat/x", "--workspace", "w1"},
			append(extra, "XDG_STATE_HOME="+filepath.Dir(w.peer), "HOME="+w.peerHome, "FAKE_ON_PEER=1", "HERDR_PANE_ID=")...)
	}
	return w.lane([]string{"start", lane, "--kind", "claude", "--cwd", w.repo, "--wt-branch", "feat/x", "--machine", "box2"}, extra...)
}

func TestARunningJobThereKeepsItsWorktreeFromAForwardedWriter(t *testing.T) {
	w := newForwardWriter(t)
	os.MkdirAll(w.tree+"/src", 0o755)
	pid := detachedSleep(t)
	writeJob(t, filepath.Dir(w.peer), "build", "someone", "running", "herdr", pid, "", 60, map[string]any{"summary": "pnpm test", "cwd": w.tree + "/src"})
	refused := w.writer("fix-x", false)
	if refused.code == 0 || !strings.Contains(refused.stdout+refused.stderr, "loomux-job build (herdr, running in "+w.tree+"/src; stop: LOOMUX_BACKEND=herdr loomux-job stop "+
		"build) already works in "+w.tree+": one writer per worktree") || exists(w.lanes+"/fix-x/.meta/forward.json") || exists(w.peer+"/fix-x/.meta/lane.json") {
		t.Fatal(refused)
	}
	for _, line := range w.peerCalls() {
		if strings.Contains(line, "tab create") || strings.Contains(line, "workspace create") {
			t.Error(line)
		}
	}
}

func TestALocalAndAForwardedWriterRacingForOneWorktreeThereGetOneStart(t *testing.T) {
	w := newForwardWriter(t)
	answers := parallel([]string{"forwarded", "local"}, func(key string) laneRun {
		if key == "local" {
			return w.writer("fix-l", true, "FAKE_CREATE_DELAY=4")
		}
		return w.writer("fix-f", false, "FAKE_CREATE_DELAY=4")
	})
	var started []string
	loser := ""
	for _, key := range []string{"forwarded", "local"} {
		if answers[key].code == 0 {
			started = append(started, key)
		} else {
			loser = key
		}
	}
	if len(started) != 1 {
		t.Fatal(answers)
	}
	shown := answers[loser].stdout + answers[loser].stderr
	if !strings.Contains(shown, "already works in "+w.tree+": one writer per worktree") ||
		!regexp.MustCompile(`(another lane start in flight|lane fix-[fl]) already works in `).MatchString(shown) {
		t.Fatal(shown)
	}
	var recorded []string
	for _, lane := range []string{"fix-f", "fix-l"} {
		if exists(w.peer + "/" + lane + "/.meta/lane.json") {
			recorded = append(recorded, lane)
		}
	}
	if len(recorded) != 1 || w.peerRecord(recorded[0])["cwd"] != w.tree {
		t.Error(recorded)
	}
}

// pause is `lane remote pause reason...` here, or (peer) on box2's own state; it must succeed.
func (f *forward) pause(reason []string, peer bool, extra ...string) laneRun {
	f.t.Helper()
	var paused laneRun
	where := f.lanes
	if peer {
		where = f.peer
		f.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
			paused = f.lane(append([]string{"remote", "pause"}, reason...), append([]string{"XDG_STATE_HOME=" + filepath.Dir(f.peer)}, extra...)...)
		})
	} else {
		paused = f.lane(append([]string{"remote", "pause"}, reason...), extra...)
	}
	if paused.code != 0 || !exists(where+"/.remote-pause/pause.json") {
		f.t.Fatal(paused)
	}
	return paused
}

func (f *forward) refusedStart(lane string) laneRun {
	f.t.Helper()
	refused := f.lane([]string{"start", lane, "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"})
	if refused.code != 1 || strings.Contains(refused.stderr, "panic") || exists(f.lanes+"/"+lane+"/.meta/forward.json") || exists(f.peer+"/"+lane+"/.meta/lane.json") {
		f.t.Fatal(refused)
	}
	return refused
}

func TestAPauseHereRefusesAStartThereBeforeAnySSHUntilResumed(t *testing.T) {
	f := newForward(t)
	f.pause([]string{"cutover", "to interface 2"}, false)
	marker := readMap(t, f.lanes+"/.remote-pause/pause.json")
	if marker["reason"] != "cutover to interface 2" || marker["machine"] != "mac" || marker["pane"] != "w9:p1" || marker["lane"] != nil || marker["time"] == nil {
		t.Fatal(marker)
	}
	refused := f.refusedStart("fix-x")
	for _, words := range []string{"remote starts paused since", "by pane w9:p1 on mac: cutover to interface 2", "A pause has no expiry: it lasts until `lane remote resume`"} {
		if !strings.Contains(refused.stderr, words) {
			t.Fatal(words, refused)
		}
	}
	if len(f.sshArgvs()) != 0 || len(f.peerCalls()) != 0 {
		t.Fatal(f.sshArgvs(), f.peerCalls())
	}
	f.refusedStart("fix-x")
	resumed := f.lane([]string{"remote", "resume"})
	if resumed.code != 0 || !strings.Contains(resumed.stdout, "resumed: remote starts paused") || exists(f.lanes+"/.remote-pause/pause.json") {
		t.Fatal(resumed)
	}
	f.start("fix-x", nil)
	if !exists(f.lanes + "/fix-x/.meta/forward.json") {
		t.Error("no pointer")
	}
}

func TestAPauseOnTheTargetRefusesAForwardedStartThereBeforeAnythingIsMade(t *testing.T) {
	f := newForward(t)
	f.pause([]string{"syncing box2"}, true)
	if exists(f.lanes + "/.remote-pause") {
		t.Fatal("a pause here")
	}
	refused := f.refusedStart("fix-x")
	for _, words := range []string{"this machine has remote starts paused since", "by pane w9:p1 on box2: syncing box2",
		"a start forwarded from mac is refused before anything is made", "no expiry"} {
		if !strings.Contains(refused.stderr, words) {
			t.Fatal(words, refused)
		}
	}
	if len(f.sshArgvs()) != 1 || len(f.peerCalls()) != 0 {
		t.Fatal(f.sshArgvs(), f.peerCalls())
	}
	piArgs := []string{"start", "fix-p", "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd", f.worktree, "--machine", "box2"}
	pi := f.lane(piArgs)
	if pi.code != 1 || !strings.Contains(pi.stderr, "this machine has remote starts paused") || strings.Contains(fileText(f.base+"/pi.log"), "box2: pi") || len(f.peerCalls()) != 0 {
		t.Fatal(pi)
	}
	if resumed := f.lane([]string{"remote", "resume"}, "XDG_STATE_HOME="+filepath.Dir(f.peer)); resumed.code != 0 {
		t.Fatal(resumed)
	}
	f.start("fix-x", nil)
	if pi = f.lane(append(piArgs, "--share-cwd")); pi.code != 0 || !strings.Contains(fileText(f.base+"/pi.log"), "box2: pi") {
		t.Error(pi)
	}
}

func TestAPauseNeverRefusesALaneThatExistsOrALocalStart(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	f.pause([]string{"draining"}, false)
	f.pause([]string{"draining"}, true)
	result := f.base + "/result.md"
	os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
	for _, args := range [][]string{{"read", "fix-x"}, {"result", "fix-x", "--file", result}, {"send", "fix-x", "go", "--no-wait"},
		{"wait", "fix-x", "--foreground", "--timeout-min", "0.05"}, {"status"}} {
		if done := f.lane(args); done.code != 0 || strings.Contains(done.stdout+done.stderr, "is refused") || strings.Contains(done.stderr, "panic") {
			t.Error(args, done)
		}
	}
	if local := f.lane([]string{"start", "local-x", "--kind", "claude", "--cwd", f.worktree, "--share-cwd"}); local.code != 0 || !exists(f.lanes+"/local-x/.meta/lane.json") {
		t.Fatal(local)
	}
	closed := f.lane([]string{"close", "fix-x", "local-x", "--force"})
	if closed.code != 0 || exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.lanes+"/local-x/.meta/lane.json") || !exists(f.lanes+"/.remote-pause/pause.json") {
		t.Error(closed)
	}
}

func TestStatusShowsThePauseWhileItHolds(t *testing.T) {
	f := newForward(t)
	if before := f.lane([]string{"status"}); strings.Contains(before.stdout+before.stderr, "remote starts paused") {
		t.Fatal(before)
	}
	f.pause([]string{"cutover"}, false)
	shown := f.lane([]string{"status"})
	var notes []string
	for _, line := range strings.Split(shown.stdout, "\n") {
		if strings.Contains(line, "remote starts paused") {
			notes = append(notes, line)
		}
	}
	if shown.code != 0 || len(notes) != 1 || !strings.HasPrefix(notes[0], "note: remote starts paused since ") ||
		!strings.Contains(notes[0], "by pane w9:p1 on mac: cutover; no expiry: `lane remote resume` lifts it") {
		t.Fatal(shown)
	}
	if listed := f.lane([]string{"status", "--json"}); strings.TrimSpace(listed.stdout) != "[]" || !strings.Contains(listed.stderr, "note: remote starts paused") {
		t.Fatal(listed)
	}
	own := map[string]any{}
	json.Unmarshal([]byte(f.lane([]string{"remote", "status", "--json"}).stdout), &own)
	if own["reason"] != "cutover" || f.lane([]string{"remote", "resume"}).code != 0 {
		t.Fatal(own)
	}
	if after := f.lane([]string{"status"}); strings.Contains(after.stdout+after.stderr, "remote starts paused") ||
		strings.TrimSpace(f.lane([]string{"remote", "status", "--json"}).stdout) != "null" {
		t.Error(after)
	}
}
