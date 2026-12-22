package lane

// tools/mux/tests/lane/test_lane_close.py, part 2: the claim, archives, --wait, --force and unknown lanes.

import (
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func inode(t *testing.T, path string) uint64 {
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return uint64(stat.Ino)
}

// heldClaim holds lane's claim in this process while body runs.
func (l *lifecycle) heldClaim(lane string, body func()) {
	l.t.Setenv("XDG_STATE_HOME", l.base+"/xdg")
	claimed, release, err := LaneClaim(lane)
	if err != nil || !claimed {
		l.t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()
	body()
}

func TestAReopenedNameGetsAFreshDirectoryAndItsClaimHoldsAcrossTheMove(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-h", l.cwdArgs("claude"))
	first := l.record("lane-h")["generation"].(string)
	lane := l.lanes() + "/lane-h"
	os.WriteFile(lane+"/old.md", []byte("the first lane's"), 0o644)
	claim := l.lanes() + "/.claims/lane-h.lock"
	l.heldClaim("lane-h", func() {
		if refused := l.lane([]string{"close", "lane-h"}); !strings.Contains(refused.stdout,
			"another start or close owns this lane") || !exists(lane+"/old.md") {
			t.Fatal(refused)
		}
	})
	before := inode(t, claim)
	if done := l.lane([]string{"close", "lane-h"}); done.code != 0 || inode(t, claim) != before {
		t.Fatal(done)
	}
	if started := l.start("lane-h", l.cwdArgs("claude")); started.code != 0 {
		t.Fatal(started)
	}
	if l.record("lane-h")["generation"] == first || exists(lane+"/old.md") ||
		fileText(l.lanes()+"/.archive/lane-h-"+first+"/old.md") != "the first lane's" || inode(t, claim) != before {
		t.Fatal("the reopened lane")
	}
	l.heldClaim("lane-h", func() {
		if refused := l.lane([]string{"close", "lane-h"}); !strings.Contains(refused.stdout, "another start or close owns this lane") {
			t.Fatal(refused)
		}
	})
	if done := l.lane([]string{"close", "lane-h"}); done.code != 0 {
		t.Fatal(done)
	}
	count := 0
	for _, name := range l.archives() {
		if strings.HasPrefix(name, "lane-h-") {
			count++
		}
	}
	if count != 2 {
		t.Errorf("%v", l.archives())
	}
}

func TestCloseOnDoneWritesTheWaitOutcomeIntoTheArchiveNeverIntoARecreatedDirectory(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-p", l.cwdArgs("claude"))
	generation := l.record("lane-p")["generation"].(string)
	lane := l.lanes() + "/lane-p"
	l.nameResult("lane-p", l.resultFile("RESULT: done\n"))
	auto := l.lane([]string{"wait", "lane-p", "--close-on-done"})
	archived := l.lanes() + "/.archive/lane-p-" + generation
	log := fileText(archived + "/.meta/log")
	if _, err := os.Lstat(lane); auto.code != 0 || !strings.Contains(auto.stdout,
		"--close-on-done: lane-p: pane w1:p2 closed and released") || err == nil || !strings.Contains(log, "closed pane w1:p2") ||
		!strings.Contains(strings.SplitN(log, "closed pane w1:p2", 2)[1], "ends with 'RESULT: done'") {
		t.Fatalf("%s\n%s", auto, log)
	}
	entries, _ := os.ReadDir(archived + "/.meta")
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pid") {
			t.Errorf("a pid marker %s", entry.Name())
		}
	}
	if started := l.start("lane-p", l.cwdArgs("claude")); started.code != 0 || strings.Contains(fileText(lane+"/.meta/log"),
		"RESULT: done") {
		t.Error(started)
	}
}

func TestCloseNeverFollowsALinkedArchiveAndStillReleasesTheLane(t *testing.T) {
	l := newLifecycle(t)
	elsewhere := l.base + "/elsewhere"
	os.MkdirAll(elsewhere, 0o755)
	l.start("lane-h", l.cwdArgs("claude"))
	lane := l.lanes() + "/lane-h"
	os.WriteFile(lane+"/brief.md", []byte("the brief"), 0o644)
	os.Symlink(elsewhere, l.lanes()+"/.archive")
	closed := l.lane([]string{"close", "lane-h"})
	entries, _ := os.ReadDir(elsewhere)
	if closed.code != 0 || !strings.Contains(closed.stdout, "lane-h: pane w1:p2 closed and released (its directory could not "+
		"be archived: the archive is no real directory: a link is never followed; it stays in "+lane+")") ||
		!strings.Contains(closed.stdout, "; archives not pruned (the archive is no real directory") || len(entries) != 0 ||
		fileText(lane+"/brief.md") != "the brief" || exists(lane+"/.meta/lane.json") ||
		!strings.Contains(fileText(lane+"/.meta/log"), "closed pane w1:p2") {
		t.Error(closed)
	}
}

func TestLaneResultOfAnArchivedLaneSaysWhereItsFilesAre(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-x", l.cwdArgs("claude"))
	generation := l.record("lane-x")["generation"].(string)
	lane := l.lanes() + "/lane-x"
	os.WriteFile(lane+"/result.md", []byte("findings\nRESULT: done\n"), 0o644)
	if done := l.lane([]string{"close", "lane-x"}); done.code != 0 {
		t.Fatal(done)
	}
	archived := l.lanes() + "/.archive/lane-x-" + generation
	if bare := l.lane([]string{"result", "lane-x"}); bare.code != 1 || !strings.Contains(bare.stderr,
		"lane lane-x is closed: its files are archived in "+archived) {
		t.Error(bare)
	}
	if named := l.lane([]string{"result", "lane-x", "--file", lane + "/result.md"}); named.code != 1 ||
		!strings.Contains(named.stderr, "its result file: lane result lane-x --file "+archived+"/result.md") {
		t.Error(named)
	}
	read := l.lane([]string{"result", "lane-x", "--file", archived + "/result.md"})
	if _, err := os.Lstat(lane); read.code != 0 || !strings.Contains(read.stdout, "RESULT: done") || err == nil {
		t.Error(read)
	}
}

func TestCloseWaitClosesALaneOnceItStopsWorking(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-w", l.cwdArgs("claude"), "FAKE_STATUS=working")
	if refused := l.lane([]string{"close", "lane-w"}); !strings.Contains(refused.stdout,
		"lane-w: still working; stop it, or close it with lane close lane-w --wait") {
		t.Error(refused)
	}
	if late := l.lane([]string{"close", "lane-w", "--wait", "--timeout-min", "0.01"}, "FAKE_SETTLE=timeout"); late.code != 1 ||
		!strings.Contains(late.stdout, "lane-w: still working after 0.01 min; stop it before closing") {
		t.Error(late)
	}
	closed := l.lane([]string{"close", "lane-w", "--wait"})
	if closed.code != 0 || !strings.Contains(closed.stdout, "lane-w: pane w1:p2 closed and released") ||
		!strings.Contains(fileText(l.calls), settledCall("lane-w", 600000)) {
		t.Error(closed)
	}
}

func (l *lifecycle) labels() []string {
	var labels []string
	for _, pane := range l.panes() {
		label, _ := pane["label"].(string)
		labels = append(labels, label)
	}
	return labels
}

func TestCloseForceClosesAWorkingLaneAndItsHistoryRecordsForced(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-w", l.cwdArgs("claude"), "FAKE_STATUS=working")
	if refused := l.lane([]string{"close", "lane-w"}); refused.code != 1 || !strings.Contains(refused.stdout, "--wait") ||
		!strings.Contains(refused.stdout, "--force") || !contains(l.labels(), "lane-w") {
		t.Fatal(refused)
	}
	forced := l.lane([]string{"close", "lane-w", "--force"})
	rows := usageRowsOf(l.lanes(), "lane-w")
	last := rows[len(rows)-1]
	if forced.code != 0 || !strings.Contains(forced.stdout, "lane-w: pane w1:p2 closed and released (--force)") ||
		strings.Join(l.labels(), ",") != "coordinator" || exists(l.lanes()+"/lane-w/.meta/lane.json") || len(l.archives()) != 1 ||
		last.Value("ev") != "close" || last.Value("outcome") != "released" || last.Value("forced") != true {
		t.Fatal(forced)
	}
	l.start("lane-i", l.cwdArgs("claude"))
	l.lane([]string{"close", "lane-i"})
	rows = usageRowsOf(l.lanes(), "lane-i")
	if rows[len(rows)-1].Has("forced") {
		t.Error("forced on a normal close")
	}
}

func TestAnUnknownLaneIsRefusedWithoutForceAndWaitNeedsAKnownState(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-u", l.cwdArgs("codex"), "FAKE_STATUS=unknown")
	refused := l.lane([]string{"close", "lane-u"})
	if refused.code != 1 || !strings.Contains(refused.stdout, "lane-u: its state is unknown") ||
		!strings.Contains(refused.stdout, "lane close lane-u --wait") || !strings.Contains(refused.stdout, "--force") ||
		len(l.callsOf("pane close")) != 0 {
		t.Fatal(refused)
	}
	// The fake's waits answer at once, so the budget is spent only by the lane's own calls before its second wait
	// (closing.go's waitToClose and WaitState skip that wait once it is gone): a minute, not 0.6 s a slow (-race)
	// machine spent before it (#425).
	late := l.lane([]string{"close", "lane-u", "--wait", "--timeout-min", "1"})
	if late.code != 1 || !strings.Contains(late.stdout, "lane-u: its state is still unknown after 1 min") ||
		!regexp.MustCompile(`herdr agent wait lane-u --until idle --until done --until blocked --timeout \d+\n`).MatchString(fileText(l.calls)) ||
		len(l.callsOf("pane close")) != 0 {
		t.Fatal(late)
	}
	settled := l.lane([]string{"close", "lane-u", "--wait"}, "FAKE_UNKNOWN_SETTLES=idle")
	rows := usageRowsOf(l.lanes(), "lane-u")
	if settled.code != 0 || !strings.Contains(settled.stdout, "lane-u: pane w1:p2 closed and released") ||
		rows[len(rows)-1].Has("forced") {
		t.Fatal(settled)
	}
	l.start("lane-v", l.cwdArgs("codex"), "FAKE_STATUS=unknown")
	if forced := l.lane([]string{"close", "lane-v", "--force"}); forced.code != 0 ||
		!strings.Contains(forced.stdout, "closed and released (--force)") || strings.Join(l.labels(), ",") != "coordinator" {
		t.Error(forced)
	}
}

func TestCloseWaitRefusesReplacementWithTheSamePane(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"), "FAKE_STATUS=working")
	done := l.lane([]string{"close", "lane-r", "--wait"}, "FAKE_RECORD_HOOK=wait:replace")
	if done.code != 1 || !strings.Contains(done.stdout, "start record changed") ||
		l.record("lane-r")["generation"] != "foreign-generation" || len(l.callsOf("pane close")) != 0 || len(l.archives()) != 0 {
		t.Error(done)
	}
}

func TestCloseWaitFollowsANamedPaneThroughALayoutMove(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"), "FAKE_STATUS=working")
	done := l.lane([]string{"close", "lane-r", "--wait"}, "FAKE_SETTLE=move")
	if done.code != 0 || strings.Join(l.callsOf("pane close"), "|") != "herdr pane close w2:p4" || len(l.archives()) != 1 ||
		jsonvalue.ReadObject(l.lanes()+"/.archive/"+l.archives()[0]+"/.meta/lane.json").Value("pane_id") != "w1:p2" {
		t.Error(done)
	}
}

func TestCloseWaitWithRemovedRecordLeavesPaneAndContinuesNames(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"), "FAKE_STATUS=working")
	l.start("lane-next", l.cwdArgs("claude"))
	done := l.lane([]string{"close", "lane-r", "lane-next", "--wait"}, "FAKE_RECORD_HOOK=wait:remove")
	if done.code != 0 || !strings.Contains(done.stdout, "lane-r: its start record is already gone") ||
		!strings.Contains(done.stdout, "lane-next: pane w1:p3 closed and released") ||
		strings.Join(l.callsOf("pane close"), "|") != "herdr pane close w1:p3" {
		t.Error(done)
	}
}
