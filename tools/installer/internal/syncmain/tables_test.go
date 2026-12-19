package syncmain

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// `__tables` (the repository tests' view of the installer's tables) is hidden from the help, writes nothing and lists
// a home's Claude, Antigravity and Pi files with the optional skills it is given.
func TestTheTablesCommandIsHiddenAndListsAHomesFiles(t *testing.T) {
	f := newEntryFixture(t)
	if help := f.sync(t, "--help"); help.code != 0 || strings.Contains(help.stdout, Tables) {
		t.Fatalf("help: %d\n%s", help.code, help.stdout)
	}
	done := f.sync(t, Tables, "--home", f.home, "--optional", "")
	if done.code != 0 {
		t.Fatalf("%s: %d\n%s", Tables, done.code, done.stderr)
	}
	var out struct {
		Harnesses []struct {
			Key      string `json:"key"`
			LaneKind string `json:"lane_kind"`
		} `json:"harnesses"`
		Files [][]string `json:"harness_source_files"`
		Pi    [][]any    `json:"pi_source_roots"`
	}
	if err := json.Unmarshal([]byte(done.stdout), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Harnesses) != 4 || len(out.Files) == 0 || len(out.Pi) == 0 {
		t.Fatalf("tables: %+v", out)
	}
	for _, pair := range out.Files {
		if !strings.HasPrefix(pair[1], f.home+string(filepath.Separator)) {
			t.Fatalf("a target outside the home: %v", pair)
		}
	}
	if entries, _ := filepath.Glob(filepath.Join(f.home, "*")); len(entries) != 0 {
		t.Fatalf("%s wrote into the home: %v", Tables, entries)
	}
	if bad := f.sync(t, Tables, "--nope"); bad.code != 2 {
		t.Fatalf("an unknown flag: %d", bad.code)
	}
}
