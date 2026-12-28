package lane

// The #509 review: an advisor lane's checkpoints are each told in full, one per line, since every one is marked told
// (a burst of 25 realistic decisions and a message included); another lane's cut checkpoints are named with the
// command that prints them; a settling wait or another caller's does not count as armed for an advisor lane, in its
// checkpoint or in status; the untold note never says "0" and says nothing with a wait armed; status names every
// untold kind it marks; and a forwarded row drops the advice mark when a wait armed here follows the lane.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// decisionText is the n-th of a realistic burst: the owner's approval of one task of a plan, about 200 runes.
func decisionText(n int) string {
	return fmt.Sprintf("the owner: \"task %d of the plan: approved as written, with its acceptance list and the "+
		"order you proposed; start it after task %d and report on the issue.\" It moves task %d into the wave.", n, n-1, n)
}

func TestABurstOfTwentyFiveDecisionsAndAMessageIsToldInFull(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		for n := 1; n <= 25; n++ {
			kindCheckpoint(t, log, pane, "decision", decisionText(n))
		}
		message := "the owner asks: \"tell the coordinator the plan's last task waits for the release\". It waits."
		kindCheckpoint(t, log, pane, "message", message)
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "30")
		r.wait(t, time.Minute)
		if r.code != 4 || strings.Contains(r.out, "[cut:") {
			t.Fatalf("%d %s %s", r.code, r.out, r.errs)
		}
		for n := 1; n <= 25; n++ {
			if !strings.Contains(r.out, "OWNER DECISION (relayed by an advisor): "+decisionText(n)+"\n") {
				t.Errorf("decision %d not told in full", n)
			}
		}
		if !strings.Contains(r.out, "ADVISOR MESSAGE (at the owner's request; no decision, no authority): "+message+" (still ") {
			t.Errorf("message not told in full: %s", r.out)
		}
		if told := AdviseTold("adv-a", jsonvalue.Str(StartRecord("adv-a").Value("coordinator"))); told != 26 {
			t.Errorf("told %d", told)
		}
	})
}

func TestAnotherLanesCutCheckpointsAreNamedWithTheCommandThatPrintsThem(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "30")
		if !r.stillRunning(3 * time.Second) {
			t.Fatalf("ended at once: %d %s %s", r.code, r.out, r.errs)
		}
		checkpoint(t, log, pane, "short news")
		r.wait(t, time.Minute)
		if r.code != 4 || !strings.Contains(r.out, "CHECKPOINT short news (still") || strings.Contains(r.out, "[cut:") {
			t.Fatalf("short: %d %s %s", r.code, r.out, r.errs)
		}
		r = e.background("wait", "lane-a", "--foreground", "--timeout-min", "30")
		if !r.stillRunning(3 * time.Second) {
			t.Fatalf("ended at once: %d %s %s", r.code, r.out, r.errs)
		}
		long := strings.Repeat("a long summary ", 40) // 600 runes, cut at 500
		for range 3 {
			checkpoint(t, log, pane, long)
		}
		r.wait(t, time.Minute)
		if r.code != 4 || !strings.Contains(r.out, " [cut: 3 of 3 checkpoint(s) shown in part or not at all; lane "+
			"checkpoints lane-a prints them in full] (still") {
			t.Errorf("long: %d %s %s", r.code, r.out, r.errs)
		}
	})
}

// liveMarkers makes the pids in alive live waits (ps names a --mine watch), every other pid gone.
func liveMarkers(t *testing.T, alive ...int64) {
	saved := psCommand
	t.Cleanup(func() { psCommand = saved })
	psCommand = func(pid int64) (string, bool) {
		for _, live := range alive {
			if pid == live {
				return "lane watch --mine --foreground --timeout-min 60", true
			}
		}
		return "", false
	}
}

func TestASettlingWaitOrAnotherCallersIsNoWaitArmedForAnAdvisor(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := toldAdvisor(t, e, "adv-a")
		coordinator := jsonvalue.Str(StartRecord("adv-a").Value("coordinator"))
		meta := filepath.Dir(e.statePath("adv-a", ".checkpoints"))
		record := func(text string) string {
			back := inLanePane(t, e, "adv-a", pane)
			defer back()
			code, out, errs := e.run("checkpoint", text, "--kind", "decision")
			if code != 0 {
				t.Fatal(code, out, errs)
			}
			return out
		}
		liveMarkers(t, 9004242, 9004343)
		// another caller's watch on the lane: it tells that caller, not the coordinator
		other := filepath.Join(meta, WatchPrefix+"other.pid")
		writeJSONFile(t, other, jsonvalue.NewObject("pid", 9004242, "lane", "adv-a"))
		if out := record("the owner: \"A\""); !strings.Contains(out, "; no wait is armed on the lane") ||
			!strings.Contains(out, "Its coordinator was not told 1 checkpoint(s) of this lane yet.") {
			t.Errorf("another caller's: %s", out)
		}
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "[ADVICE NOT TOLD]") {
			t.Errorf("status, another caller's: %d %s %s", code, out, errs)
		}
		// the coordinator's own watch, settling on an outcome it already judged
		own := filepath.Join(meta, WatchPrefix+coordinator+".pid")
		writeJSONFile(t, own, jsonvalue.NewObject("pid", 9004343, "lane", "adv-a"))
		writeJSONFile(t, SettlingMarker(own), jsonvalue.NewObject("pid", 9004343))
		if out := record("the owner: \"B\""); !strings.Contains(out, "; no wait is armed on the lane") ||
			!strings.Contains(out, "Its coordinator was not told 2 checkpoint(s) of this lane yet.") {
			t.Errorf("settling: %s", out)
		}
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "[ADVICE NOT TOLD]") {
			t.Errorf("status, settling: %d %s %s", code, out, errs)
		}
		// its own watch, not settling: armed, and the note says nothing (the watch hands over all three)
		os.Remove(SettlingMarker(own))
		if out := record("the owner: \"C\""); !strings.Contains(out, "; a wait is armed on the lane: it wakes its "+
			"coordinator now. Keep working.\n") || strings.Contains(out, "not told") {
			t.Errorf("armed: %q", out)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "ADVICE NOT TOLD") {
			t.Errorf("status, armed: %d %s %s", code, out, errs)
		}
	})
}

func TestTheUntoldNoteNeverCountsNoneAndNamesARemoteCoordinator(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := toldAdvisor(t, e, "adv-a")
		coordinator := jsonvalue.Str(StartRecord("adv-a").Value("coordinator"))
		record := func(text string) string {
			back := inLanePane(t, e, "adv-a", pane)
			defer back()
			code, out, errs := e.run("checkpoint", text, "--kind", "decision")
			if code != 0 {
				t.Fatal(code, out, errs)
			}
			return out
		}
		// told already, as by a watch that woke on the row before the note was read: no "not told 0"
		TellAdvisor("adv-a", coordinator, 1)
		if out := record("the owner: \"A\""); strings.Contains(out, "not told") || !strings.HasSuffix(out, " Keep working.\n") {
			t.Errorf("told: %q", out)
		}
		// armed with none untold before this one: nothing either
		liveMarkers(t, 9004242)
		writeJSONFile(t, e.statePath("adv-a", ".watch"), jsonvalue.NewObject("pid", 9004242, "lane", "adv-a"))
		if out := record("the owner: \"B\""); strings.Contains(out, "not told") {
			t.Errorf("armed, none before: %q", out)
		}
		os.Remove(e.statePath("adv-a", ".watch"))
		// a coordinator on another machine: named, never counted here
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("coordinator_machine", "mac") })
		if out := record("the owner: \"C\""); !strings.Contains(out, " Its coordinator is on mac, which keeps what it was "+
			"told: lane status there counts what it was not told.") || strings.Contains(out, "was not told 1") {
			t.Errorf("remote: %q", out)
		}
	})
}

func TestStatusNamesEveryUntoldKindItMarks(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		file, _ := os.OpenFile(log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
		file.WriteString("a line no kind names\n")
		file.Close()
		kindCheckpoint(t, log, pane, "decision", "the owner: \"A\"")
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s), 1 summary(s) (no wait armed)\n") ||
			!strings.Contains(out, "adv-a has 2 checkpoint(s) you were not told") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestAForwardedRowDropsTheAdviceMarkWhenAWaitHereFollowsTheLane(t *testing.T) {
	row := func() *jsonvalue.Object {
		return jsonvalue.NewObject("lane", "adv-a", "wait_armed", false,
			"marks", []any{"result unread (no wait armed)", AdviceNotTold},
			"warnings", []any{"adv-a has 1 checkpoint(s) you were not told" + adviceUnfollowed + " (a wait ...)", "other"})
	}
	dump := func(row *jsonvalue.Object) string { return jsonvalue.Dump(row) }
	here := forwardedArmed(row(), true, true)
	if !here.Truthy("wait_armed") || strings.Contains(dump(here), AdviceNotTold) || strings.Contains(dump(here), adviceUnfollowed) ||
		!strings.Contains(dump(here), "result unread") || !strings.Contains(dump(here), "\"other\"") {
		t.Errorf("armed here: %s", dump(here))
	}
	if none := forwardedArmed(row(), false, false); none.Truthy("wait_armed") || !strings.Contains(dump(none), AdviceNotTold) {
		t.Errorf("armed nowhere: %s", dump(none))
	}
	// armed there too (a wait of the lane's machine's own caller): one here that follows it still drops the mark
	there := row().Set("wait_armed", true)
	if both := forwardedArmed(there, true, true); strings.Contains(dump(both), AdviceNotTold) {
		t.Errorf("armed there and here: %s", dump(both))
	}
}

// Round 2: a pointer row's advice mark goes only with a wait here that follows the lane for the caller; wait_armed
// counts any (pointerArmed, as pointerRows calls it).
func TestAPointerRowKeepsTheAdviceMarkForASettlingOrAnotherCallersWaitHere(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("adv-r", "idle")
		who := e.fake.Own
		meta := filepath.Dir(e.statePath("adv-r", ".checkpoints"))
		os.MkdirAll(meta, 0o755)
		row := func() *jsonvalue.Object {
			return jsonvalue.NewObject("lane", "adv-r", "wait_armed", false, "marks", []any{AdviceNotTold},
				"warnings", []any{"adv-r has 1 checkpoint(s) you were not told" + adviceUnfollowed})
		}
		liveMarkers(t, 9004242, 9004343)
		other := filepath.Join(meta, WaitPrefix+"other.pid")
		writeJSONFile(t, other, jsonvalue.NewObject("pid", 9004242, "lane", "adv-r"))
		if got := pointerArmed("adv-r", who, row()); !got.Truthy("wait_armed") || !strings.Contains(jsonvalue.Dump(got), AdviceNotTold) {
			t.Errorf("another caller's: %s", jsonvalue.Dump(got))
		}
		os.Remove(other)
		own := filepath.Join(meta, WaitPrefix+who+".pid")
		writeJSONFile(t, own, jsonvalue.NewObject("pid", 9004343, "lane", "adv-r"))
		writeJSONFile(t, SettlingMarker(own), jsonvalue.NewObject("pid", 9004343))
		if got := pointerArmed("adv-r", who, row()); !got.Truthy("wait_armed") || !strings.Contains(jsonvalue.Dump(got), AdviceNotTold) {
			t.Errorf("settling: %s", jsonvalue.Dump(got))
		}
		os.Remove(SettlingMarker(own))
		if got := pointerArmed("adv-r", who, row()); !got.Truthy("wait_armed") || strings.Contains(jsonvalue.Dump(got), AdviceNotTold) {
			t.Errorf("its own: %s", jsonvalue.Dump(got))
		}
	})
}

// Round 2: an advisor whose coordinator is on another machine is armed only by a marker naming no caller (a forwarded
// wait's .remote-pid), never by a local pane's wait-<who> or watch-<who>, whose ID may repeat there.
func TestARemoteCoordinatorIsArmedOnlyByAForwardedWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := toldAdvisor(t, e, "adv-a")
		coordinator := jsonvalue.Str(StartRecord("adv-a").Value("coordinator"))
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("coordinator_machine", "mac") })
		meta := filepath.Dir(e.statePath("adv-a", ".checkpoints"))
		liveMarkers(t, 9004242, 9004343)
		writeJSONFile(t, filepath.Join(meta, WatchPrefix+coordinator+".pid"), jsonvalue.NewObject("pid", 9004242, "lane", "adv-a"))
		record := func(text string) string {
			back := inLanePane(t, e, "adv-a", pane)
			defer back()
			code, out, errs := e.run("checkpoint", text, "--kind", "decision")
			if code != 0 {
				t.Fatal(code, out, errs)
			}
			return out
		}
		if out := record("the owner: \"A\""); !strings.Contains(out, "; no wait is armed on the lane") {
			t.Errorf("a local pane's watch: %s", out)
		}
		writeJSONFile(t, e.statePath("adv-a", ".remote-pid"), jsonvalue.NewObject("pid", 9004343, "lane", "adv-a"))
		if out := record("the owner: \"B\""); !strings.Contains(out, "; a wait is armed on the lane: it wakes its coordinator now.") {
			t.Errorf("a forwarded wait: %s", out)
		}
	})
}

// Round 2: local status says why a wait armed on an advisor lane leaves it marked: another caller's.
func TestLocalStatusSaysAnotherCallersWaitLeavesTheAdviceMark(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		kindCheckpoint(t, log, pane, "decision", "the owner: \"A\"")
		liveMarkers(t, 9004242)
		meta := filepath.Dir(log)
		writeJSONFile(t, filepath.Join(meta, WaitPrefix+"other.pid"), jsonvalue.NewObject("pid", 9004242, "lane", "adv-a"))
		code, out, errs := e.run("status")
		if code != 0 || !strings.Contains(out, "[ADVICE NOT TOLD]") || !strings.Contains(out, "no wait or watch of yours "+
			"follows it (a wait on another lane, another caller's or one settling on an earlier outcome does not)") ||
			strings.Contains(out, "(no wait armed)") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}
