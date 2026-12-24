package lane

// The re-review of #407's PR 1: a status trailer samples the starts in flight here before and after it reads the
// records, and a record that changed meanwhile counts as in flight, so a pending start's resolution never confirms a
// start that rolls back nor drops one that just ran (a dead start's record still confirms); ssh's own "Permission
// denied" line names a user@host; the name's post-claim refusal reads each pointer once.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// statusState is a temporary state for in-process trailer checks, with statusStage restored at the end.
func statusState(t *testing.T) string {
	t.Helper()
	_, _, lanes := listingFakes(t)
	before := statusStage
	t.Cleanup(func() { statusStage = before })
	return lanes
}

// startingRecord writes lane's record there as a start writes it before its agent is up.
func startingRecord(t *testing.T, lanes, lane string, starting bool) {
	t.Helper()
	record := map[string]any{"pane_id": "w1:p9", "kind": "claude", "cwd": "/tmp", "started": 1.5,
		"start_nonce": "n0nce", "generation": "g1"}
	if starting {
		record["starting"] = true
	}
	os.MkdirAll(lanes+"/"+lane+"/.meta", 0o755)
	writeJSONFile(t, lanes+"/"+lane+"/.meta/lane.json", record)
}

// markerPath is a forwarded start's in-flight marker of lane there.
func markerPath(lanes, lane string) string {
	return filepath.Join(lanes, ".admission", "forwarded", lane+".1.beef.lock")
}

func TestAStatusTrailerCountsAStartThatEndsWhileItReadsTheRecordsAsInFlight(t *testing.T) {
	osTest(t, "it takes a flock(2) lock (lockFile)")
	for _, test := range []struct {
		name string
		// before is the state at the trailer's start; sampled and collected change it after each stage.
		before, sampled, collected func(t *testing.T, lanes string, held *func())
		inFlight                   bool
	}{
		{"a start running from before that rolls back after the records' reading",
			func(t *testing.T, lanes string, held *func()) {
				*held = lockFile(t, markerPath(lanes, "fix-x"))
				startingRecord(t, lanes, "fix-x", true)
			}, nil,
			func(t *testing.T, lanes string, held *func()) {
				os.RemoveAll(lanes + "/fix-x")
				(*held)()
				os.Remove(markerPath(lanes, "fix-x"))
			}, true},
		{"a start begun after the first sample that rolls back after the records' reading", nil,
			func(t *testing.T, lanes string, held *func()) {
				*held = lockFile(t, markerPath(lanes, "fix-x"))
				startingRecord(t, lanes, "fix-x", true)
			},
			func(t *testing.T, lanes string, held *func()) {
				os.RemoveAll(lanes + "/fix-x")
				(*held)()
				os.Remove(markerPath(lanes, "fix-x"))
			}, true},
		{"a start begun after the first sample that runs after the records' reading", nil,
			func(t *testing.T, lanes string, held *func()) { *held = lockFile(t, markerPath(lanes, "fix-x")) },
			func(t *testing.T, lanes string, held *func()) {
				startingRecord(t, lanes, "fix-x", false)
				(*held)()
				os.Remove(markerPath(lanes, "fix-x"))
			}, true},
		{"a dead start's record (still starting, its marker gone) is no start in flight",
			func(t *testing.T, lanes string, held *func()) { startingRecord(t, lanes, "fix-x", true) }, nil, nil, false},
		{"a lane that ran before stays as read", func(t *testing.T, lanes string, held *func()) {
			startingRecord(t, lanes, "fix-x", false)
		}, nil, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lanes := statusState(t)
			held := func() {}
			if test.before != nil {
				test.before(t, lanes, &held)
			}
			statusStage = func(stage string) {
				if stage == "sampled" && test.sampled != nil {
					test.sampled(t, lanes, &held)
				}
				if stage == "collected" && test.collected != nil {
					test.collected(t, lanes, &held)
				}
			}
			collected, inFlight := statusCollect([]string{"fix-x"}, nil)
			if got := contains(inFlight, "fix-x"); got != test.inFlight {
				t.Fatalf("in flight %v, want %v; records %s", inFlight, test.inFlight, jsonvalue.Dump(collected.Value("records")))
			}
			if !test.inFlight {
				record, _ := collected.Value("records").(*jsonvalue.Object).Value("fix-x").(*jsonvalue.Object)
				if record == nil || record.Value("start_nonce") != "n0nce" {
					t.Fatalf("its record was not kept: %s", jsonvalue.Dump(collected.Value("records")))
				}
			}
		})
	}
}

func TestSSHPermissionDeniedNamesAUserAtHost(t *testing.T) {
	for text, want := range map[string]bool{
		"me@box: Permission denied (publickey,password).\n":                                 true,
		"me@10.0.0.1: Permission denied (publickey).\n":                                     true,
		"tool: Permission denied (os error 13)\nConnection to box closed by remote host.\n": false,
		"zsh: Permission denied (os error 13)\n":                                            false,
	} {
		if got := SSHNeverConnected(text); got != want {
			t.Errorf("SSHNeverConnected(%q) = %v", text, got)
		}
	}
}

func TestAPointerDroppedBetweenTwoReadingsNeverLeavesAnEmptyRefusal(t *testing.T) {
	lanes := statusState(t)
	before := Backend
	Backend = "herdr"
	t.Cleanup(func() { Backend = before })
	os.MkdirAll(lanes+"/fix-x/.meta", 0o755)
	writeJSONFile(t, lanes+"/fix-x/.meta/forward.json", map[string]any{"machine": "box2", "pane_id": "w1:p2",
		"coordinator": "w1:p1", "backend": "herdr", "target": "me@box"})
	reads := 0
	t.Cleanup(func() { pointerOf = Pointer })
	pointerOf = func(lane string) *jsonvalue.Object { // a lane close drops the pointer right after its first reading
		reads++
		found := Pointer(lane)
		os.Remove(PointerPath(lane))
		return found
	}
	err := pointerRefusal("fix-x")
	if err == nil || !strings.Contains(err.Error(), "a lane named fix-x is already recorded (pane w1:p2 on box2") {
		t.Fatalf("%v after %d readings", err, reads)
	}
	if again := pointerRefusal("fix-x"); again != nil {
		t.Fatal("a dropped pointer still refuses:", again)
	}
}
