package lane

// tools/mux/tests/lane/test_lane_prune.py: lane prune, the archives of closed lanes older than --days go (#234 D2).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"golang.org/x/sys/unix"
)

const pruneOld = 30 * 86_400

// pruneFixture is a temporary state directory with archived lanes, live lane directories and machine-wide entries.
type pruneFixture struct {
	t                         *testing.T
	base, dir, archiveDir     string
	outside, laneBin, binPath string
}

func newPruneFixture(t *testing.T) *pruneFixture {
	inOSLayer(t)
	base, _ := filepath.EvalSymlinks(t.TempDir())
	p := &pruneFixture{t: t, base: base, dir: base + "/xdg/lane", archiveDir: base + "/xdg/lane/.archive", outside: base + "/outside"}
	p.binPath = base + "/bin"
	p.laneBin = installLane(t, p.binPath)
	writeScript(t, p.binPath+"/herdr", "#!/bin/sh\necho '{\"error\":{\"code\":\"no_server\"}}' >&2\nexit 1\n")
	os.MkdirAll(p.dir, 0o755)
	os.MkdirAll(p.outside, 0o755)
	os.WriteFile(p.outside+"/keep.md", []byte("not lane state"), 0o644)
	t.Setenv("XDG_STATE_HOME", base+"/xdg")
	resetCtx()
	loadConfig()
	t.Cleanup(func() {
		resetCtx()
		filepath.Walk(base, func(path string, info os.FileInfo, err error) error { // read-only directories a failed test left
			if err == nil && info.IsDir() {
				os.Chmod(path, 0o755)
			}
			return nil
		})
		os.Chmod(p.archiveDir, 0o755)
	})
	return p
}

func (p *pruneFixture) env(extra ...string) []string {
	return gokit.Env(p.t, append([]string{"PATH=" + gokit.SystemPath(p.binPath), "XDG_STATE_HOME=" + p.base + "/xdg", "HOME=" + p.base + "/home",
		"HERDR_SOCKET_PATH=" + p.base + "/no-herdr.sock", testChildEnv + "=1", backendEnv + "="}, extra...)...)
}

func (p *pruneFixture) lane(args []string, extra ...string) laneRun {
	return runProgram(p.t, p.laneBin, args, p.env(extra...))
}

// age makes every path of the tree (no link followed) as old as seconds ago.
func age(root string, seconds float64) {
	when := time.Now().Add(-time.Duration(seconds * float64(time.Second)))
	var paths []string
	filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Slice(paths, func(a, b int) bool { return strings.Count(paths[a], "/") > strings.Count(paths[b], "/") })
	for _, path := range paths {
		lutimes(path, when)
	}
}

func lutimes(path string, when time.Time) {
	stamp := unix.NsecToTimespec(when.UnixNano())
	unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{stamp, stamp}, unix.AT_SYMLINK_NOFOLLOW)
}

// archived is an archive as close leaves it: the lane's files and its .meta, archived daysAgo.
func (p *pruneFixture) archived(name string, daysAgo float64) string {
	directory := p.archiveDir + "/" + name
	os.MkdirAll(directory+"/nested/deeper", 0o755)
	os.MkdirAll(directory+"/.meta", 0o755)
	writeJSONFile(p.t, directory+"/.meta/lane.json", map[string]any{"pane_id": "w1:p2", "generation": "g1"})
	os.WriteFile(directory+"/brief.md", []byte("brief"), 0o644)
	os.WriteFile(directory+"/nested/deeper/result.md", []byte("RESULT: done\n"), 0o644)
	age(directory, daysAgo*86_400)
	return directory
}

// machineState is what prune never removes, however old.
func (p *pruneFixture) machineState() {
	for _, name := range []string{"live-c", "legacy-d"} {
		os.MkdirAll(p.dir+"/"+name+"/.meta", 0o755)
		os.WriteFile(p.dir+"/"+name+"/brief.md", []byte("brief"), 0o644)
	}
	writeJSONFile(p.t, p.dir+"/live-c/.meta/lane.json", map[string]any{"pane_id": "w1:p3", "generation": "g9"})
	for _, name := range []string{"events.jsonl", "events.jsonl.1", ".events.jsonl.lock", "old.sent"} {
		os.WriteFile(p.dir+"/"+name, []byte("{}\n"), 0o644)
	}
	for _, name := range []string{".claims/lane-x.lock", ".quota/claude.json", ".remote-pause/pause.json", ".pane/herdr-x/a.json"} {
		os.MkdirAll(filepath.Dir(p.dir+"/"+name), 0o755)
		os.WriteFile(p.dir+"/"+name, []byte("{}"), 0o644)
	}
	listing, _ := os.ReadDir(p.dir)
	for _, item := range listing {
		if item.Name() != ".archive" {
			age(p.dir+"/"+item.Name(), 400*86_400)
		}
	}
}

type pathMeta struct {
	mtime int64
	mode  os.FileMode
}

// tree is every path of the state and outside directories: (mtime, mode), links not followed.
func (p *pruneFixture) tree() map[string]pathMeta {
	rows := map[string]pathMeta{}
	for _, root := range []string{p.dir, p.outside} {
		filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err == nil {
				rows[path] = pathMeta{info.ModTime().UnixNano(), info.Mode()}
			}
			return nil
		})
	}
	return rows
}

func sameTree(a, b map[string]pathMeta) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func archiveRows(t *testing.T, text string) map[string]map[string]any {
	shown := map[string]any{}
	if err := json.Unmarshal([]byte(text), &shown); err != nil {
		t.Fatal(err, text)
	}
	if _, has := shown["archives"]; !has {
		t.Fatal(text)
	}
	rows := map[string]map[string]any{}
	for _, row := range anyList(shown["archives"]) {
		rows[row.(map[string]any)["name"].(string)] = row.(map[string]any)
	}
	return rows
}

func (p *pruneFixture) rows(args []string, extra ...string) map[string]map[string]any {
	done := p.lane(append(args, "--json"), extra...)
	if done.code != 0 {
		p.t.Fatal(done)
	}
	return archiveRows(p.t, done.stdout)
}

// pruneHere is prune in process (--json): its exit code and rows.
func (p *pruneFixture) pruneHere(days float64) (int, map[string]map[string]any) {
	var out bytes.Buffer
	kept := stdout
	stdout = &out
	code := PruneMain(days, false, true)
	stdout = kept
	return code, archiveRows(p.t, out.String())
}

func (p *pruneFixture) archiveNames() []string {
	listing, _ := os.ReadDir(p.archiveDir)
	names := []string{}
	for _, item := range listing {
		names = append(names, item.Name())
	}
	return names
}

func keySet(rows map[string]map[string]any, keep func(map[string]any) bool) string {
	var names []string
	for name, row := range rows {
		if keep == nil || keep(row) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func TestDryRunIsReadOnlyAndSaysWhichArchivesWouldGo(t *testing.T) {
	p := newPruneFixture(t)
	p.archived("old-a-g1", 30)
	p.archived("fresh-b-g2", 2)
	p.archived(".removing-gone-e-g3-0a1b2c3d", 0)
	p.machineState()
	before := p.tree()
	rows := p.rows([]string{"prune", "--dry-run"})
	if !sameTree(p.tree(), before) || keySet(rows, nil) != ".removing-gone-e-g3-0a1b2c3d,fresh-b-g2,old-a-g1" ||
		keySet(rows, func(row map[string]any) bool { return row["prunable"] == true }) != ".removing-gone-e-g3-0a1b2c3d,old-a-g1" ||
		!strings.Contains(rows["fresh-b-g2"]["reason"].(string), "archived within 14 days") ||
		!strings.Contains(rows[".removing-gone-e-g3-0a1b2c3d"]["reason"].(string), "an interrupted removal") {
		t.Fatal(rows)
	}
	if p.rows([]string{"prune", "--dry-run", "--days", "1"})["fresh-b-g2"]["prunable"] != true ||
		p.rows([]string{"prune", "--dry-run", "--days", "3"}, "LANE_PRUNE_DAYS=1")["fresh-b-g2"]["prunable"] != false ||
		p.rows([]string{"prune", "--dry-run"}, "LANE_PRUNE_DAYS=1")["fresh-b-g2"]["prunable"] != true {
		t.Fatal("--days and LANE_PRUNE_DAYS")
	}
	text := p.lane([]string{"prune", "--dry-run"})
	if text.code != 0 || !regexp.MustCompile(`old-a-g1 +would remove: archived \d{4}-\d\d-\d\d`).MatchString(text.stdout) ||
		!regexp.MustCompile(`fresh-b-g2 +kept: archived within 14 days`).MatchString(text.stdout) ||
		!strings.Contains(text.stdout, "would remove: 2") || !sameTree(p.tree(), before) {
		t.Error(text)
	}
}

func TestPruneRemovesOnlyOldArchivesAndLeavesEverythingElseAsItWas(t *testing.T) {
	p := newPruneFixture(t)
	old := p.archived("old-a-g1", 30)
	p.archived("fresh-b-g2", 2)
	p.machineState()
	os.Symlink(p.outside+"/keep.md", old+"/out")
	os.WriteFile(old+"/nested/locked.md", []byte("read-only"), 0o444)
	os.Chmod(old+"/nested/deeper", 0o555)
	os.MkdirAll(p.outside+"/data", 0o755)
	os.WriteFile(p.outside+"/data/file.md", []byte("target of a symlink"), 0o644)
	os.Symlink(p.outside+"/data", old+"/nested/dirlink")
	os.Symlink(p.outside+"/data", p.archiveDir+"/link-f-g4")
	age(old, pruneOld)
	lutimes(p.archiveDir+"/link-f-g4", time.Now().Add(-pruneOld*time.Second))
	before := map[string]pathMeta{}
	for path, meta := range p.tree() {
		if !strings.HasPrefix(path, old) && !strings.HasPrefix(path, p.archiveDir+"/link-f-g4") {
			before[path] = meta
		}
	}
	done := p.lane([]string{"prune"})
	if done.code != 0 || !regexp.MustCompile(`old-a-g1 +removed: archived `).MatchString(done.stdout) || !strings.Contains(done.stdout, "removed: 2") ||
		lexists(old) || lexists(p.archiveDir+"/link-f-g4") {
		t.Fatal(done)
	}
	after := p.tree()
	for path, meta := range before {
		if after[path] != meta && path != p.archiveDir {
			t.Errorf("changed: %s", path)
		}
	}
	if fileText(p.outside+"/keep.md") != "not lane state" || fileText(p.outside+"/data/file.md") != "target of a symlink" ||
		strings.Join(p.archiveNames(), ",") != "fresh-b-g2" {
		t.Error(p.archiveNames())
	}
}

func TestPruneAndItsDryRunWorkInsideALane(t *testing.T) {
	p := newPruneFixture(t)
	old := p.archived("done-a-g1", 30)
	if done := p.lane([]string{"prune", "--dry-run"}, "LOOMATIC_LANE=lane-x"); done.code != 0 || !exists(old) {
		t.Fatal(done)
	}
	if done := p.lane([]string{"prune", "--dry-run"}); done.code != 0 || !exists(old) {
		t.Fatal(done)
	}
	if done := p.lane([]string{"prune"}, "LOOMATIC_LANE=lane-x"); done.code != 0 || exists(old) {
		t.Error(done)
	}
}

func TestDaysMustBeFiniteAndNotNegative(t *testing.T) {
	p := newPruneFixture(t)
	fresh := p.archived("done-a-g1", 0)
	for _, days := range []string{"-1", "nan", "NaN", "inf", "-inf"} {
		if done := p.lane([]string{"prune", "--days=" + days}); done.code != 2 || !strings.Contains(done.stderr, "--days must be a finite number") {
			t.Errorf("%s: %s", days, done)
		}
	}
	if refused := p.lane([]string{"prune"}, "LANE_PRUNE_DAYS=nan"); refused.code != 2 || !exists(fresh) {
		t.Fatal(refused)
	}
	if done := p.lane([]string{"prune"}); done.code != 0 || !exists(fresh) {
		t.Error(done)
	}
}

func TestAnArchiveThatCannotBeRemovedIsReportedAndNothingCrashes(t *testing.T) {
	p := newPruneFixture(t)
	sealed := p.archived("sealed-a-g1", 30)
	os.MkdirAll(sealed+"/nested/sealed", 0o755)
	os.WriteFile(sealed+"/nested/sealed/inside.md", []byte("x"), 0o644)
	age(sealed, pruneOld)
	os.Chmod(sealed+"/nested/sealed", 0)
	if syscall.Access(sealed+"/nested/sealed", 4) == nil {
		t.Skip("running as a user that reads mode-000 directories")
	}
	stuck := p.archived("stuck-b-g2", 30)
	os.Chmod(p.archiveDir, 0o555)
	done := p.lane([]string{"prune"})
	if done.code != 1 || strings.Contains(done.stderr, "panic") ||
		!regexp.MustCompile(`stuck-b-g2 +not removed: cannot claim it \(Permission denied\)`).MatchString(done.stdout) ||
		!exists(stuck+"/brief.md") || !exists(sealed+"/brief.md") {
		t.Fatal(done)
	}
	os.Chmod(p.archiveDir, 0o755)
	if again := p.lane([]string{"prune"}); again.code != 0 || len(p.archiveNames()) != 0 {
		t.Error(again, p.archiveNames())
	}
}

func TestAnArchiveWithoutOwnerAccessIsStillLockedClaimedAndRemoved(t *testing.T) {
	p := newPruneFixture(t)
	closed := p.archived("closed-a-g1", 30)
	os.Chmod(closed, 0)
	if syscall.Access(closed, 4) == nil {
		t.Skip("running as a user that reads mode-000 directories")
	}
	done := p.lane([]string{"prune"})
	if done.code != 0 || !regexp.MustCompile(`closed-a-g1 +removed: archived `).MatchString(done.stdout) || len(p.archiveNames()) != 0 {
		t.Error(done)
	}
}

func TestNoStateDirectoryIsNotCreatedByPruneOrItsDryRun(t *testing.T) {
	p := newPruneFixture(t)
	os.Remove(p.dir)
	for _, args := range [][]string{{"prune", "--dry-run"}, {"prune"}} {
		if done := p.lane(args); done.code != 0 || !strings.Contains(done.stdout, "no archived lane directories") || exists(p.dir) {
			t.Errorf("%v: %s", args, done)
		}
	}
}
