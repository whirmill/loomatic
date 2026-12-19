package lane

// tools/mux/tests/lane/test_lane_close.py: close (its directory archived, old archives pruned), close --wait and
// --close-on-done, the claim, the lane's loomux-jobs listed.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

func (l *lifecycle) cwdArgs(kind string, extra ...string) []string {
	return append([]string{"--kind", kind, "--cwd", l.cwd}, extra...)
}

func TestStartAndCloseLeaveAForeignEmptyReservationUntouched(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-r", l.cwdArgs("claude"), "FAKE_RECORD_HOOK=reserve:empty")
	path := l.lanes() + "/lane-r/.meta/lane.json"
	if !strings.Contains(done.stderr, "tab_create_failed") || fileText(path) != "" || !exists(path) {
		t.Fatal(done)
	}
	if closed := l.lane([]string{"close", "lane-r"}); !strings.Contains(closed.stdout, "empty or unreadable") ||
		fileText(path) != "" || len(l.callsOf("pane close")) != 0 || exists(l.lanes()+"/.archive") {
		t.Error(closed)
	}
}

func TestCloseOnlyRecordedIdleLanesAndVerifyRelease(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-c", l.cwdArgs("claude"))
	l.start("lane-w", l.cwdArgs("claude"), "FAKE_STATUS=working")
	done := l.lane([]string{"close", "lane-c", "lane-w", "coordinator"})
	var labels []any
	for _, pane := range l.panes() {
		labels = append(labels, pane["label"])
	}
	if done.code != 1 || !strings.Contains(done.stdout, "lane-c: pane w1:p2 closed and released") ||
		!strings.Contains(done.stdout, "lane-w: still working") || !strings.Contains(done.stdout,
		"coordinator: not started by lane start") || !reflect.DeepEqual(labels, []any{"coordinator", "lane-w"}) ||
		strings.Contains(fileText(l.calls), "tab close") {
		t.Errorf("%s %v", done, labels)
	}
}

func TestAGonePaneWithAPaneCarryingItsLabelNamesHerdrsClose(t *testing.T) {
	l := newLifecycle(t)
	if started := l.start("lane-l", l.cwdArgs("claude")); started.code != 0 {
		t.Fatal(started)
	}
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	var panes []any
	for _, item := range anyList(state["panes"]) {
		if item.(map[string]any)["agent"] != "lane-l" {
			panes = append(panes, item)
		}
	}
	state["panes"] = append(panes, map[string]any{"pane_id": "w1:p9", "tab_id": "w1:t9", "workspace_id": "w1", "label": "lane-l"})
	writeJSONFile(t, l.state, state)
	done := l.lane([]string{"close", "lane-l"})
	if done.code != 1 || !strings.Contains(done.stdout, "pane(s) w1:p9 carry its label") ||
		!strings.Contains(done.stdout, "close it yourself (herdr pane close <id>)") || !exists(l.lanes()+"/lane-l/.meta/lane.json") {
		t.Error(done)
	}
}

func TestStartBeginsALanesHistoryAndCloseEndsIt(t *testing.T) {
	l := newLifecycle(t)
	directory := l.lanes()
	os.MkdirAll(directory, 0o755)
	os.WriteFile(directory+"/lane-h.events", []byte(`{"seq": 1, "t": 1.0, "ev": "send"}`+"\n"), 0o644)
	if done := l.start("lane-h", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	rows := usageRowsOf(directory, "lane-h")
	if strings.Count(fileText(directory+"/lane-h.events"), "\n") != 1 || len(rows) != 1 || rows[0].Value("ev") != "start" ||
		rows[0].Value("kind") != "claude" || rows[0].Value("backend") != "herdr" || rows[0].Has("forced") {
		t.Fatalf("rows %v", rows)
	}
	generation := l.record("lane-h")["generation"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(generation) {
		t.Fatal(generation)
	}
	if done := l.lane([]string{"close", "lane-h"}); done.code != 0 {
		t.Fatal(done)
	}
	rows = usageRowsOf(directory, "lane-h")
	last := rows[len(rows)-1]
	if last.Value("ev") != "close" || last.Value("outcome") != "released" || last.Value("kind") != "claude" || len(rows) != 2 {
		t.Fatalf("rows %v", rows)
	}
	archived := directory + "/.archive/lane-h-" + generation + "/.meta/lane.json"
	l.start("lane-h", l.cwdArgs("claude"))
	if l.record("lane-h")["generation"] == generation || pyjson.ReadObject(archived).Value("generation") != generation {
		t.Error("the generation or its archive")
	}
}

func (l *lifecycle) archives() []string {
	entries, _ := os.ReadDir(l.lanes() + "/.archive")
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func (l *lifecycle) oldArchive(name string, days float64) string {
	archived := l.lanes() + "/.archive/" + name
	os.MkdirAll(archived+"/nested", 0o755)
	os.WriteFile(archived+"/nested/result.md", []byte("RESULT: done\n"), 0o644)
	when := time.Now().Add(-time.Duration(days * 86400 * float64(time.Second)))
	for _, path := range []string{archived + "/nested/result.md", archived + "/nested", archived} {
		os.Chtimes(path, when, when)
	}
	return archived
}

func TestCloseArchivesAndPrunesSynchronouslyWithinItsBound(t *testing.T) {
	l := newLifecycle(t)
	for _, archive := range []struct {
		name string
		days float64
	}{{"old-a-g1", 40}, {"old-b-g2", 30}, {"old-c-g3", 20}, {"new-d-g4", 2}} {
		l.oldArchive(archive.name, archive.days)
	}
	l.start("lane-h", l.cwdArgs("claude"))
	generation := l.record("lane-h")["generation"].(string)
	lane := l.lanes() + "/lane-h"
	os.WriteFile(lane+"/brief.md", []byte("the brief"), 0o644)
	l.constants["mux_lane.config.PRUNE_AT_CLOSE"] = 2
	closed := l.lane([]string{"close", "lane-h"})
	delete(l.constants, "mux_lane.config.PRUNE_AT_CLOSE")
	archived := l.lanes() + "/.archive/lane-h-" + generation
	if _, err := os.Lstat(lane); closed.code != 0 || !strings.Contains(closed.stdout,
		"lane-h: pane w1:p2 closed and released; pruned 2 archives older than 14 days") || err == nil ||
		fileText(archived+"/brief.md") != "the brief" || pyjson.ReadObject(archived+"/.meta/lane.json").Value("generation") != generation ||
		!strings.Contains(fileText(archived+"/.meta/log"), "closed pane w1:p2") ||
		!reflect.DeepEqual(l.archives(), []string{"lane-h-" + generation, "new-d-g4", "old-c-g3"}) ||
		exists(l.lanes()+"/.auto-prune") {
		t.Fatalf("%s %v", closed, l.archives())
	}
	l.start("lane-i", l.cwdArgs("claude"))
	if done := l.lane([]string{"close", "lane-i"}, "LANE_PRUNE_DAYS=0.5"); done.code != 0 || !contains(l.archives(), "old-c-g3") {
		t.Fatal(done)
	}
	l.start("lane-j", l.cwdArgs("claude"))
	later := l.lane([]string{"close", "lane-j"})
	if !strings.Contains(later.stdout, "; pruned 1 archive older than 14 days") || contains(l.archives(), "old-c-g3") ||
		!contains(l.archives(), "new-d-g4") {
		t.Errorf("%s %v", later, l.archives())
	}
}

var _ = filepath.Join
