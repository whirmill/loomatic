package lane

// tools/mux/tests/lane/test_lane_prune.py, part 2: concurrent prunes, the records lock, close's bounded prune and
// the archive itself.

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// setConstants sets the test constants seam in this process (on top of those already set).
func setConstants(t *testing.T, overrides map[string]any) {
	environ, err := gokit.Constants(os.Environ(), overrides)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{gokit.TestConstants, gokit.TestHome} {
		if value, ok := gokit.Lookup(environ, key); ok {
			t.Setenv(key, value)
		}
	}
}

func TestTwoPrunesNeverRemoveOneArchiveTwiceAndAnInterruptedRemovalIsFinished(t *testing.T) {
	p := newPruneFixture(t)
	taken := p.archived("taken-a-g1", 30)
	left := p.archived(".removing-half-b-g2-0a1b2c3d", 0)
	os.Remove(left + "/brief.md")
	p.archived("old-c-g3", 30)
	t.Cleanup(func() { pruneEntries = ArchiveEntries })
	pruneEntries = func() ([]*ArchiveEntry, error) {
		found, err := ArchiveEntries()
		os.Rename(taken, filepath.Dir(taken)+"/.removing-taken-a-g1-ffffffff") // another prune claimed it meanwhile
		return found, err
	}
	code, rows := p.pruneHere(14)
	_, failed := rows["taken-a-g1"]["failure"]
	if code != 0 || failed || rows["old-c-g3"]["removed"] != true || rows[".removing-half-b-g2-0a1b2c3d"]["removed"] != true ||
		strings.Join(p.archiveNames(), ",") != ".removing-taken-a-g1-ffffffff" {
		t.Fatal(code, rows, p.archiveNames())
	}
	pruneEntries = ArchiveEntries
	if code, _ = p.pruneHere(14); code != 0 || len(p.archiveNames()) != 0 {
		t.Error(code, p.archiveNames())
	}
}

func TestAPruneSkipsAnArchiveAnotherPruneIsRemoving(t *testing.T) {
	p := newPruneFixture(t)
	busy := p.archived(".removing-busy-a-g1-0a1b2c3d", 0)
	held := p.archived("held-b-g2", 30)
	p.archived("old-c-g3", 30)
	var fds []int
	for _, path := range []string{busy, held} {
		fd, err := syscall.Open(path, syscall.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		fds = append(fds, fd)
	}
	func() {
		defer func() {
			for _, fd := range fds {
				syscall.Close(fd)
			}
		}()
		if tail := AfterClose(); tail != "; pruned 1 archive older than 14 days" {
			t.Fatal(tail)
		}
		if strings.Join(p.archiveNames(), ",") != ".removing-busy-a-g1-0a1b2c3d,held-b-g2" || !exists(busy+"/nested/deeper/result.md") ||
			!exists(held+"/brief.md") {
			t.Fatal(p.archiveNames())
		}
		code, rows := p.pruneHere(14)
		for _, name := range []string{".removing-busy-a-g1-0a1b2c3d", "held-b-g2"} {
			if _, failed := rows[name]["failure"]; code != 0 || rows[name]["removed"] != false || failed || rows[name]["reason"] != "taken by another prune" {
				t.Errorf("%s: %v", name, rows[name])
			}
		}
		if !exists(busy) || !exists(held) {
			t.Fatal("removed")
		}
	}()
	code, rows := p.pruneHere(14)
	if code != 0 || len(p.archiveNames()) != 0 || rows["held-b-g2"]["removed"] != true || rows[".removing-busy-a-g1-0a1b2c3d"]["removed"] != true {
		t.Error(code, rows)
	}
}

func TestPruneAndItsDryRunTakeNoRecordsLock(t *testing.T) {
	p := newPruneFixture(t)
	p.archived("old-a-g1", 30)
	p.machineState()
	trace := p.base + "/lock-trace.jsonl"
	fd, err := syscall.Open(p.dir, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Flock(fd, syscall.LOCK_EX) // held by another command: prune neither waits for it nor takes it
	traced, _ := gokit.Constants(p.env(), map[string]any{"mux_lane.state.LOCK_TRACE": trace})
	dry := runProgram(t, p.laneBin, []string{"prune", "--dry-run", "--json"}, traced)
	done := runProgram(t, p.laneBin, []string{"prune"}, traced)
	syscall.Close(fd)
	if dry.code != 0 || done.code != 0 || exists(p.archiveDir+"/old-a-g1") || exists(trace) {
		t.Error(dry, done)
	}
}

func TestTheUsageLogAndEveryOtherStateFileStayHoweverOld(t *testing.T) {
	p := newPruneFixture(t)
	p.machineState()
	before := p.tree()
	for _, args := range [][]string{{"prune", "--days", "0"}, {"prune", "--dry-run", "--days", "0"}} {
		if done := p.lane(args); done.code != 0 || !strings.Contains(done.stdout, "no archived lane directories") || !sameTree(p.tree(), before) {
			t.Errorf("%v: %s", args, done)
		}
	}
}

// CloseBoundTests: close's prune (AfterClose), in process: bounded by count and time, never a cutoff under a day.

func afterCloseWith(t *testing.T, overrides map[string]any) string {
	t.Helper()
	saved := os.Getenv(gokit.TestConstants)
	defer os.Setenv(gokit.TestConstants, saved)
	setConstants(t, overrides)
	return AfterClose()
}

func TestCloseRemovesAtMostItsCountOldestFirstAndStartsNonePastItsBound(t *testing.T) {
	p := newPruneFixture(t)
	for number, days := range []float64{40, 30, 20, 2} {
		p.archived("lane-"+string(rune('0'+number))+"-g"+string(rune('0'+number)), days)
	}
	if tail := afterCloseWith(t, map[string]any{"mux_lane.config.PRUNE_BOUND_S": 0.0}); tail != "" || len(p.archiveNames()) != 4 {
		t.Fatal(tail, p.archiveNames())
	}
	if tail := afterCloseWith(t, map[string]any{"mux_lane.config.PRUNE_AT_CLOSE": 2}); tail != "; pruned 2 archives older than 14 days" ||
		strings.Join(p.archiveNames(), ",") != "lane-2-g2,lane-3-g3" {
		t.Fatal(tail, p.archiveNames())
	}
	if tail := AfterClose(); tail != "; pruned 1 archive older than 14 days" {
		t.Fatal(tail)
	}
	if tail := AfterClose(); tail != "" || strings.Join(p.archiveNames(), ",") != "lane-3-g3" {
		t.Error(tail, p.archiveNames())
	}
}

func TestAZeroTimeBoundStartsNoRemovalEvenWithinOneClockTick(t *testing.T) {
	p := newPruneFixture(t)
	p.archived("lane-a-g1", 40)
	frozen := time.Now()
	t.Cleanup(func() { pruneClock = time.Now })
	pruneClock = func() time.Time { return frozen } // the clock never ticks
	if tail := afterCloseWith(t, map[string]any{"mux_lane.config.PRUNE_BOUND_S": 0.0}); tail != "" || !exists(p.archiveDir+"/lane-a-g1") {
		t.Error(tail)
	}
}

func TestACutoffUnderADayOrNotFinitePrunesNothingAtClose(t *testing.T) {
	p := newPruneFixture(t)
	p.archived("lane-a-g1", 0.6)
	for _, days := range []string{"0.5", "0", "nan", "-1"} {
		t.Setenv("LANE_PRUNE_DAYS", days)
		loadConfig()
		if tail := AfterClose(); tail != "" || !exists(p.archiveDir+"/lane-a-g1") {
			t.Errorf("%s: %q", days, tail)
		}
	}
}

// ArchiveTests: ArchiveLane and the archive's listing, in process.

// laneDirectory is a lane's directory with its .meta, as old as daysAgo.
func (p *pruneFixture) laneDirectory(name string, daysAgo float64) string {
	directory := p.dir + "/" + name
	os.MkdirAll(directory+"/.meta", 0o755)
	writeJSONFile(p.t, directory+"/.meta/lane.json", map[string]any{"pane_id": "w1:p2", "generation": "g1"})
	os.WriteFile(directory+"/brief.md", []byte("brief"), 0o644)
	age(directory, daysAgo*86_400)
	return directory
}

// archive is ArchiveLane's target ("" when it moved nothing).
func archive(t *testing.T, lane string, generation any) (string, error) {
	delete(ArchivedDirs, LaneDir(lane))
	err := ArchiveLane(lane, generation)
	return ArchivedDirs[LaneDir(lane)], err
}

func TestAnOldLaneDirectoryIsArchivedYoungBeforeAConcurrentPruneCanSeeIt(t *testing.T) {
	p := newPruneFixture(t)
	p.laneDirectory("lane-a", 30)
	t.Cleanup(func() { archiveRename = os.Rename })
	var seen []*Pruned
	archiveRename = func(source, target string) error {
		err := os.Rename(source, target)
		if seen == nil { // a prune right after the move, before ArchiveLane returns
			done, _ := Prune(1.0, nil, nil, false)
			seen = append(seen, done)
		}
		return err
	}
	target, err := archive(t, "lane-a", "g1")
	info, _ := os.Lstat(target)
	if err != nil || target != p.archiveDir+"/lane-a-g1" || len(seen[0].Removed) != 0 || !exists(target+"/brief.md") ||
		info.ModTime().Before(time.Now().Add(-600*time.Second)) || lexists(p.dir+"/lane-a") {
		t.Error(target, err)
	}
}

func TestALinkInPlaceOfTheLaneDirectoryIsLeftAlone(t *testing.T) {
	p := newPruneFixture(t)
	os.MkdirAll(p.outside+"/lane-dir", 0o755)
	os.WriteFile(p.outside+"/lane-dir/brief.md", []byte("not this lane's"), 0o644)
	os.Symlink(p.outside+"/lane-dir", p.dir+"/lane-b")
	first, err1 := archive(t, "lane-b", "g1")
	second, err2 := archive(t, "lane-none", "g1")
	if info, _ := os.Lstat(p.dir + "/lane-b"); first != "" || second != "" || err1 != nil || err2 != nil || info.Mode()&os.ModeSymlink == 0 ||
		fileText(p.outside+"/lane-dir/brief.md") != "not this lane's" || lexists(p.archiveDir) {
		t.Error(first, second, err1, err2)
	}
}

func TestArchiveNamesClashingUnsafeOrMissingGenerations(t *testing.T) {
	p := newPruneFixture(t)
	var names []string
	for _, generation := range []any{"g1", "g1", "g1", "a-b/c.d", nil} {
		p.laneDirectory("lane-c", 0)
		target, err := archive(t, "lane-c", generation)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, filepath.Base(target))
	}
	var listed []string
	for _, path := range Archived("lane-c") {
		listed = append(listed, filepath.Base(path))
	}
	if strings.Join(names[:4], ",") != "lane-c-g1,lane-c-g1.2,lane-c-g1.3,lane-c-a_b_c_d" || !regexp.MustCompile(`^lane-c-\d{14}$`).MatchString(names[4]) ||
		sortedJoin(listed) != sortedJoin(names) || lexists(p.dir+"/lane-c") {
		t.Error(names, listed)
	}
}

func TestAnEntryWithoutAHyphenIsNoLanesArchive(t *testing.T) {
	p := newPruneFixture(t)
	for _, name := range []string{"solo", "solo-g1"} {
		os.MkdirAll(p.archiveDir+"/"+name, 0o755)
	}
	if found := Archived("solo"); len(found) != 1 || filepath.Base(found[0]) != "solo-g1" || laneOf("solo") != "" {
		t.Error(found)
	}
}

func TestALinkedArchiveIsNeverFollowed(t *testing.T) {
	p := newPruneFixture(t)
	elsewhere := p.outside + "/elsewhere"
	os.MkdirAll(elsewhere+"/victim-a-g1", 0o755)
	os.WriteFile(elsewhere+"/victim-a-g1/keep.md", []byte("not an archive"), 0o644)
	age(elsewhere+"/victim-a-g1", pruneOld)
	os.Symlink(elsewhere, p.archiveDir)
	p.laneDirectory("lane-d", 30)
	var notDir *errNotDirectory
	if _, err := archive(t, "lane-d", "g1"); !errors.As(err, &notDir) || !exists(p.dir+"/lane-d/brief.md") || len(Archived("victim-a")) != 0 {
		t.Fatal(err)
	}
	if tail := AfterClose(); tail != "; archives not pruned (the archive is no real directory: a link is never followed)" {
		t.Fatal(tail)
	}
	for _, args := range [][]string{{"prune"}, {"prune", "--dry-run"}, {"prune", "--days", "0"}} {
		if done := p.lane(args); done.code != 1 || strings.Contains(done.stderr, "panic") || !strings.Contains(done.stderr,
			p.archiveDir+": the archive is no real directory") {
			t.Errorf("%v: %s", args, done)
		}
	}
	listing, _ := os.ReadDir(elsewhere)
	if info, _ := os.Lstat(p.archiveDir); len(listing) != 1 || listing[0].Name() != "victim-a-g1" ||
		fileText(elsewhere+"/victim-a-g1/keep.md") != "not an archive" || info.Mode()&os.ModeSymlink == 0 {
		t.Error(listing)
	}
}

func TestADanglingLinkOrAFileAsTheArchiveIsRefusedAsNoRealDirectory(t *testing.T) {
	p := newPruneFixture(t)
	for _, kind := range []string{"dangling link", "file"} {
		if kind == "file" {
			os.WriteFile(p.archiveDir, []byte("not an archive"), 0o644)
		} else {
			os.Symlink(p.outside+"/missing", p.archiveDir)
		}
		p.laneDirectory("lane-e", 30)
		_, err := archive(t, "lane-e", "g1")
		var notDir *errNotDirectory
		if !errors.As(err, &notDir) || !strings.Contains(err.Error(), "the archive is no real directory") || !exists(p.dir+"/lane-e/brief.md") ||
			lexists(p.outside+"/missing") {
			t.Errorf("%s: %v", kind, err)
		}
		os.Remove(p.archiveDir)
		os.RemoveAll(p.dir + "/lane-e")
	}
}

func sortedJoin(items []string) string {
	sorted := append([]string(nil), items...)
	sort.Strings(sorted)
	return strings.Join(sorted, ",")
}
