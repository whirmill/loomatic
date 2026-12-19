package lane

// tools/mux/tests/lane/test_lane_assignments.py: the assignment record store, collision-free result files and the
// per-machine usage log (stage 13 B2, #234), in process over a temporary state directory and the in-memory fake.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// stateHome is a temporary XDG_STATE_HOME with the machine label box1: the lane state directory under it.
func stateHome(t *testing.T) string {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	environ, err := gokit.Constants(os.Environ(), map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{gokit.TestConstants, gokit.TestHome} {
		if value, ok := gokit.Lookup(environ, key); ok {
			t.Setenv(key, value)
		}
	}
	for _, name := range []string{"REX_BLOCK", "HERDR_PANE_ID", "HERDR_ENV"} {
		unsetenv(t, name)
	}
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	return base + "/lane"
}

func instanceOn(t *testing.T, fake *fakes.Provider, pane string) Instance {
	where, err := InstanceOf(fake, pane)
	if err != nil || where == nil {
		t.Fatalf("no instance of %s: %v", pane, err)
	}
	return *where
}

func TestTwoResultFilesAllocatedInOneSecondDiffer(t *testing.T) {
	home := stateHome(t)
	saved := resultStamp
	resultStamp = func() string { return "20261217-070506" }
	t.Cleanup(func() { resultStamp = saved })
	first, _ := NewResultFile("lane-a")
	second, _ := NewResultFile("lane-a")
	if filepath.Base(first) != "result-20261217-070506-1.md" || filepath.Base(second) != "result-20261217-070506-2.md" ||
		filepath.Dir(first) != home+"/lane-a" || filepath.Dir(second) != home+"/lane-a" {
		t.Fatal(first, second)
	}
	os.WriteFile(home+"/lane-a/result-20261217-070506-3.md", []byte("taken\n"), 0o644)
	os.WriteFile(home+"/lane-a/.meta/reserved/result-20261217-070506-4.md", nil, 0o644)
	if next, _ := NewResultFile("lane-a"); filepath.Base(next) != "result-20261217-070506-5.md" ||
		fileText(home+"/lane-a/result-20261217-070506-3.md") != "taken\n" {
		t.Fatal(next)
	}
	if _, err := NewResultFile("w1:p2"); err == nil || !strings.Contains(err.Error(), "needs the lane's name") {
		t.Error(err)
	}
}

func TestAnAllocatedResultPathDoesNotExistUntilTheLaneWritesIt(t *testing.T) {
	home := stateHome(t)
	path, _ := NewResultFile("lane-a")
	if _, err := os.Lstat(path); err == nil || !isFile(home+"/lane-a/.meta/reserved/"+filepath.Base(path)) ||
		LaneResult(path, false).Value("exists") != false {
		t.Error(path)
	}
}

func TestARecordOfAnotherPaneInstanceIsStale(t *testing.T) {
	stateHome(t)
	fake := fakes.New()
	pane := fake.AddPane("editor", "")
	where := instanceOn(t, fake, pane)
	if where.Provider != "fake" || where.Server != "fake:server-1" {
		t.Fatal(where)
	}
	directory := PaneMeta(where)
	written, err := Rotate(directory, where, pane, "/tmp/result.md", "s1")
	if err != nil || !sameRecord(CurrentAssignment(directory, where), written) || written.Value("send_id") != "s1" ||
		written.Value("result_path") != "/tmp/result.md" {
		t.Fatal(written, err)
	}
	moved := fake.Move(pane)
	if there := instanceOn(t, fake, moved); !sameRecord(CurrentAssignment(directory, there), written) {
		t.Fatal("the moved pane lost its record")
	}
	fake.Reuse(pane, "editor", "")
	again := instanceOn(t, fake, pane)
	if again.Instance == where.Instance || PaneMeta(again) != directory || !Stale(written, again) || CurrentAssignment(directory, again) != nil {
		t.Fatal(again)
	}
	if CurrentAssignment(directory, Instance{"fake", "fake:server-2", pane, where.Instance}) != nil {
		t.Fatal("another server's")
	}
	updated, _ := UpdateAssignment(directory, again, func(record *jsonvalue.Object) { record.Set("announced", "abc") }, "")
	if updated.Value("instance") != again.Instance || updated.Value("send_id") != nil || updated.Value("announced") != "abc" ||
		updated.Value("target") != pane {
		t.Fatal(updated)
	}
	fake.Vanish(pane)
	if gone, err := InstanceOf(fake, pane); gone != nil || err != nil {
		t.Error(gone, err)
	}
}

func TestALaneAndABarePaneKeepTheirRecordsInDotDirectories(t *testing.T) {
	home := stateHome(t)
	if meta, _ := LaneMeta("lane-a"); meta != home+"/lane-a/.meta" {
		t.Fatal(meta)
	}
	if _, err := LaneMeta("w1:p2"); err == nil || !strings.Contains(err.Error(), "no lane name") {
		t.Fatal(err)
	}
	fake := fakes.New()
	fake.PaneFormat = "block:{serial:02d}"
	pane := fake.AddPane("editor", "")
	where := instanceOn(t, fake, pane)
	directory := PaneMeta(where)
	name := filepath.Base(directory)
	if filepath.Dir(directory) != home+"/.pane" || !strings.HasPrefix(name, "fake-") || !strings.HasSuffix(name, "-block_01") ||
		len(strings.Split(name, "-")[1]) != ServerHashLen {
		t.Fatal(directory)
	}
	for _, dotted := range []string{".meta", ".pane"} {
		if PutName.MatchString(dotted) {
			t.Error(dotted)
		}
	}
	meta, _ := LaneMeta("lane-a")
	lane, _ := Rotate(meta, where, "lane-a", home+"/lane-a/r.md", "")
	metaB, _ := LaneMeta("lane-b")
	fresh, _ := UpdateAssignment(metaB, where, func(*jsonvalue.Object) {}, "lane-b")
	if lane.Value("target") != "lane-a" || fresh.Value("target") != "lane-b" || fresh.Value("send_id") != nil {
		t.Fatal(lane, fresh)
	}
	path := home + "/lane-a/.meta/assignment.json"
	info, _ := os.Stat(path)
	if jsonvalue.ReadObject(path).Value("send_id") != lane.Value("send_id") || info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	if _, err := WriteAssignment(directory, jsonvalue.NewObject("prompt", "the whole brief")); err == nil ||
		!strings.Contains(err.Error(), "unknown assignment record fields") {
		t.Error(err)
	}
}

func cursorNames(directory string) []string {
	found, _ := filepath.Glob(directory + "/cursor-*")
	var names []string
	for _, path := range found {
		names = append(names, filepath.Base(path))
	}
	sort.Strings(names)
	return names
}

func TestANewAssignmentClearsBothDigestsAndDropsEveryCursor(t *testing.T) {
	stateHome(t)
	fake := fakes.New()
	where := instanceOn(t, fake, fake.AddPane("editor", ""))
	directory, _ := LaneMeta("lane-a")
	first, _ := Rotate(directory, where, "lane-a", "/r1.md", "")
	UpdateAssignment(directory, where, func(record *jsonvalue.Object) {
		record.Set("announced", "a1")
		record.Set("delivered", "d1")
		record.Set("failure", jsonvalue.NewObject("quota", true))
	}, "")
	WriteCursor(directory, "block:01", first.Value("send_id"), jsonvalue.NewObject("checkpoint", 3))
	WriteCursor(directory, "default", first.Value("send_id"), jsonvalue.NewObject("checkpoint", 1))
	if cursor, _ := ReadCursor(directory, "block:01", first.Value("send_id")); floatOf(cursor.Value("checkpoint")) != 3 {
		t.Fatal(cursor)
	}
	if cursor, _ := ReadCursor(directory, "block:01", "another-send"); cursor.Len() != 0 {
		t.Fatal(cursor)
	}
	second, _ := Rotate(directory, where, "lane-a", "/r2.md", "")
	cursor, _ := ReadCursor(directory, "block:01", first.Value("send_id"))
	if second.Value("send_id") == first.Value("send_id") || second.Value("result_path") != "/r2.md" || second.Value("announced") != nil ||
		second.Value("delivered") != nil || second.Value("failure") != nil || len(cursorNames(directory)) != 0 || cursor.Len() != 0 {
		t.Error(second)
	}
}

func TestALateSubmissionNeverDropsANewerSendsCursors(t *testing.T) {
	stateHome(t)
	fake := fakes.New()
	where := instanceOn(t, fake, fake.AddPane("editor", ""))
	directory, _ := LaneMeta("lane-a")
	old, _ := Rotate(directory, where, "lane-a", "/r0.md", "")
	WriteCursor(directory, "block:00", old.Value("send_id"), jsonvalue.NewObject("checkpoint", 1))
	_, first, _ := Begin(directory, where, "lane-a", true, "/r1.md", nil, nil)
	_, second, _ := Begin(directory, where, "lane-a", true, "/r2.md", nil, nil)
	if written, _ := SubmittedRecord(directory, where, second, "working", true); written == nil {
		t.Fatal("second not submitted")
	}
	WriteCursor(directory, "block:01", second.Value("send_id"), jsonvalue.NewObject("checkpoint", 2))
	if written, _ := SubmittedRecord(directory, where, first, "working", true); written != nil {
		t.Fatal("first submitted though replaced")
	}
	cursor, _ := ReadCursor(directory, "block:01", second.Value("send_id"))
	if floatOf(cursor.Value("checkpoint")) != 2 || strings.Join(cursorNames(directory), ",") != "cursor-block:01" ||
		ReadAssignment(directory).Value("send_id") != second.Value("send_id") {
		t.Error(cursorNames(directory))
	}
}

func TestALateSubmissionOfAReplacedPaneInstanceKeepsTheNewInstancesCursors(t *testing.T) {
	stateHome(t)
	fake := fakes.New()
	pane := fake.AddPane("editor", "")
	first := instanceOn(t, fake, pane)
	directory := PaneMeta(first)
	_, hanging, _ := Begin(directory, first, pane, true, "/r1.md", nil, nil)
	fake.Reuse(pane, "editor", "")
	second := instanceOn(t, fake, pane)
	if second == first || PaneMeta(second) != directory {
		t.Fatal(second)
	}
	_, theirs, _ := Begin(directory, second, pane, true, "/r2.md", nil, nil)
	if written, _ := SubmittedRecord(directory, second, theirs, "working", true); written == nil {
		t.Fatal("theirs not submitted")
	}
	WriteCursor(directory, "block:02", theirs.Value("send_id"), jsonvalue.NewObject("checkpoint", 3))
	if written, _ := SubmittedRecord(directory, first, hanging, "working", true); written != nil {
		t.Fatal("the hanging send wrote")
	}
	cursor, _ := ReadCursor(directory, "block:02", theirs.Value("send_id"))
	if floatOf(cursor.Value("checkpoint")) != 3 || ReadAssignment(directory).Value("send_id") != theirs.Value("send_id") {
		t.Error(cursor)
	}
}

var _ = json.Marshal
var _ = errors.New
var _ = fmt.Sprint
var _ = exec.Command
var _ = strconv.Itoa
var _ = sync.Mutex{}
var _ = syscall.EPERM
var _ = time.Now
var _ = shared.Home

// sameRecord is whether two records hold the same fields (in any order).
func sameRecord(a, b *jsonvalue.Object) bool {
	if a == nil || b == nil {
		return a == b
	}
	return jsonvalue.Dump(jsonvalue.SortKeys(a)) == jsonvalue.Dump(jsonvalue.SortKeys(b))
}
