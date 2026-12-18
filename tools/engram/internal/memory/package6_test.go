package memory

// tools/engram/tests/test_pi_engram_memory.py (MemoryPackageTests), part 6: the doctor, a strictly read-only report.

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func (p *pkg) doctorStore() *Repo {
	p.t.Helper()
	p.commitMain(p.a, map[string]string{"pkg/alive.py": "a\n"})
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "Use uv for Python tooling", "body", "project", true, "topic", "tools/uv")
	p.save(p.a, "Use UV for python tooling!", "personal twin", "personal", true, "topic", "prefs/uv")
	repo := p.repository(p.a, false)
	now := time.Now().UTC()
	recent, old := now.Add(-48*time.Hour).Format("2006-01-02 15:04:05"), now.Add(-200*24*time.Hour).Format("2006-01-02 15:04:05")
	head := strings.TrimSpace(p.git(p.a, "rev-parse", "HEAD"))
	p.insert(repo, "project",
		[4]string{"cites paths", "area/paths", "pkg/alive.py, pkg/gone.py, pkg/old/, other/missing.py, ../x/y.py, plan/topic and ~/z/q.py", recent},
		[4]string{"Release checklist for the toolkit", "release/one", "body", recent},
		[4]string{"Release checklist for toolkit", "release/two", "body", recent},
		[4]string{"Something else entirely", "area/else", "body", old},
		[4]string{"Session checkpoint: a", "sessions/a", "pkg/gone-too.py", old},
		[4]string{"Session checkpoint: b", "sessions/b", "body", recent},
		// After a rekey to another history: a full SHA this repository lacks, and a short one it has.
		[4]string{"Notes on the old history", "area/commits", "Commit: " + strings.Repeat("0123456789", 4) + ", see commit " + head[:8], recent},
		[4]string{"Session checkpoint: c", "sessions/c", "Commit: " + strings.Repeat("9876543210", 4), recent})
	p.invoke(p.a, "## Goal\nbranch goal", true, "checkpoint")
	return repo
}

// trapped is an app on which the doctor must not lock, export or run the core.
func (p *pkg) trapped() *app {
	a := p.app()
	trap := func() { p.t.Error("doctor must not write, lock, export or run the core") }
	a.seams.runCore = func(string, *Store, []string, *os.File, string, bool) (string, bool, error) {
		trap()
		return "", false, valueError("trap")
	}
	a.seams.records = func(string, *Store, *os.File) ([]object, error) { trap(); return nil, valueError("trap") }
	a.seams.locked = func() error { trap(); return valueError("trap") }
	return a
}

func items(value any, key string) []string {
	var out []string
	for _, item := range value.([]any) {
		out = append(out, str(get(item.(object), key)))
	}
	return out
}

// test_doctor_reports_each_finding_type
func TestDoctorReportsEachFindingType(t *testing.T) {
	p := newPkg(t)
	repo := p.doctorStore()
	a := p.trapped()
	result, err := a.doctor(p.root, repo, "both", StaleDays)
	if err != nil {
		t.Fatal(err)
	}
	narrow, err := a.doctor(p.root, repo, "project", 365)
	if err != nil {
		t.Fatal(err)
	}
	if get(result, "enabled") != true || get(result, "read_only") != true || dumps(get(result, "notes")) != `{"project": 10, "personal": 1}` {
		t.Fatalf("result: %s", dumps(result))
	}
	if got := strings.Join(items(get(result, "dead_paths"), "path"), ","); got != "pkg/gone.py,pkg/old" {
		t.Fatalf("dead paths: %s", got)
	}
	// Only the missing commit, not the saves' own HEAD commit nor a checkpoint's (other branches' work).
	if titles, commits := items(get(result, "unknown_commits"), "title"), items(get(result, "unknown_commits"), "commit"); len(titles) != 1 ||
		titles[0] != "Notes on the old history" || commits[0] != strings.Repeat("0123456789", 4) {
		t.Fatalf("unknown commits: %v %v", titles, commits)
	}
	stale := items(get(result, "stale_topics"), "title")
	sort.Strings(stale)
	if strings.Join(stale, "|") != "Session checkpoint: a|Something else entirely" {
		t.Fatalf("stale: %v", stale)
	}
	for _, item := range get(result, "stale_topics").([]any) {
		if days, _ := asInt(get(item.(object), "days")); days < 90 {
			t.Fatalf("stale days %d", days)
		}
	}
	var pairs []string
	sawOne := false
	for _, item := range get(result, "near_duplicates").([]any) {
		titles := []string{str(get(item.(object), "titles").([]any)[0]), str(get(item.(object), "titles").([]any)[1])}
		sort.Strings(titles)
		pairs = append(pairs, strings.Join(titles, " ~ "))
		sawOne = sawOne || get(item.(object), "similarity") == 1.0 // same once normalized
	}
	sort.Strings(pairs)
	if strings.Join(pairs, "|") != "Release checklist for the toolkit ~ Release checklist for toolkit|Use UV for python tooling! ~ Use uv for Python tooling" || !sawOne {
		t.Fatalf("pairs: %v", pairs)
	}
	if dumps(get(narrow, "notes")) != `{"project": 10}` || len(get(narrow, "stale_topics").([]any)) != 0 ||
		len(get(narrow, "near_duplicates").([]any)) != 1 {
		t.Fatalf("narrow: %s", dumps(narrow)) // the personal twin is out of scope
	}
	text := report(result)
	if !contains(text, "Cited paths missing from this checkout (2):", "Topics not updated for 90 days or more (2):",
		"Near-duplicate titles (2):", "Cited commits missing from this repository (1):", "nothing was changed") {
		t.Fatalf("report: %s", text)
	}
	// Git failing is "not checked", never "none".
	if _, ok := a.missingCommits(filepath.Join(p.base, "no-such-checkout"), []string{"abc1234"}); ok {
		t.Fatal("a failed check is a result")
	}
	if missing, ok := a.missingCommits(p.a, nil); !ok || len(missing) != 0 {
		t.Fatal("no commits to check")
	}
	unchecked := result.Copy().Set("unknown_commits", nil)
	if !strings.Contains(report(unchecked), "Cited commits missing from this repository: not checked (Git failed).") {
		t.Fatal("not checked")
	}
	if got := citedCommits("Commit: unborn, commit message, commit defaced, COMMIT ABC1234 " + strings.Repeat("a", 64)); fmt.Sprint(got) != "[abc1234]" {
		t.Fatalf("cited: %v", got)
	}
	// Not a commit when glued to a word character: commit abc1234_test, x_<sha>.
	if got := citedCommits("commit abc1234_test, x_" + strings.Repeat("b", 40) + ", " + strings.Repeat("c", 40) + "_y"); len(got) != 0 {
		t.Fatalf("glued: %v", got)
	}
}

// writeObject writes a loose object into repo; its SHA-1.
func (p *pkg) writeObject(kind, body string) string {
	p.t.Helper()
	env := append(p.gitEnv(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	return strings.TrimSpace(p.gitWith(env, p.a, body, "hash-object", "-t", kind, "-w", "--stdin"))
}

// test_doctor_commit_check_handles_ambiguous_absent_and_non_commit_objects
func TestDoctorCommitCheckHandlesAmbiguousAbsentAndNonCommitObjects(t *testing.T) {
	p := newPkg(t)
	p.commitMain(p.a, map[string]string{"pkg/alive.py": "a\n"})
	tree := strings.TrimSpace(p.git(p.a, "rev-parse", "HEAD^{tree}"))
	sha := func(kind, body string) string {
		sum := sha1.Sum([]byte(fmt.Sprintf("%s %d\x00%s", kind, len(body), body)))
		return hex.EncodeToString(sum[:])
	}
	commit := func(i int) string {
		return fmt.Sprintf("tree %s\nauthor t <t@x> 0 +0000\ncommitter t <t@x> 0 +0000\n\nm%d\n", tree, i)
	}
	// Two commits sharing a 4-hex prefix (found by hashing, then written), and a blob sharing another commit's prefix.
	seen := map[string]int{}
	var pair [2]int
	i := 0
	for {
		prefix := sha("commit", commit(i))[:4]
		if first, ok := seen[prefix]; ok {
			pair = [2]int{first, i}
			i++
			break
		}
		seen[prefix] = i
		i++
	}
	ambiguous := sha("commit", commit(pair[0]))[:4]
	for _, index := range pair {
		p.writeObject("commit", commit(index))
	}
	lone := p.writeObject("commit", commit(i))
	j := 0
	for sha("blob", fmt.Sprint(j))[:4] != lone[:4] {
		j++
	}
	p.writeObject("blob", fmt.Sprint(j))
	blob := p.writeObject("blob", "just a blob\n")
	absent := "deadbee1" // no object of this fresh repository starts so (a 1 in 2^32 chance)
	a := p.app()
	missing, ok := a.missingCommits(p.a, []string{ambiguous, lone[:4], blob, tree, absent, lone})
	var names []string
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	want := []string{blob, tree, absent}
	sort.Strings(want)
	if !ok || strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("missing %v, want %v", names, want)
	}
	if missing, ok := a.missingCommits(p.a, []string{lone}); !ok || len(missing) != 0 {
		t.Fatalf("lone: %v", missing)
	}
}

// test_doctor_cites_commits_only_in_the_forms_notes_use
func TestDoctorCitesCommitsOnlyInTheFormsNotesUse(t *testing.T) {
	if got := citedCommits("Commit: `abc1234`. Also commit `def5678` and commits 0a1b2c3d, Commit: 9f8e7d6"); fmt.Sprint(got) != "[abc1234 def5678 0a1b2c3d 9f8e7d6]" {
		t.Fatalf("forms: %v", got)
	}
	for _, text := range []string{"commit 20261207", "result-20261207-114238 after commit 20261207-114238", "commit abc1234-x",
		"last commit\nabc1234", "commit abcdefab", "commit `20261207`", "commit abc1234x", "commitabc1234"} {
		if got := citedCommits(text); len(got) != 0 {
			t.Errorf("%q: %v", text, got)
		}
	}
	if got := citedCommits("Commit: " + strings.Repeat("0123456789", 4) + "\n"); fmt.Sprint(got) != "["+strings.Repeat("0123456789", 4)+"]" {
		t.Fatalf("full: %v", got)
	}
}

// treeSnapshot is every path under root with its size, mtime and bytes.
func treeSnapshot(t *testing.T, root string) string {
	t.Helper()
	var out []string
	filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || path == root {
			return nil
		}
		line := fmt.Sprintf("%s %d %d", path, info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			line += " " + digest(data)
		}
		out = append(out, line)
		return nil
	})
	return strings.Join(out, "\n")
}

// test_doctor_is_read_only
func TestDoctorIsReadOnly(t *testing.T) {
	p := newPkg(t)
	repo := p.doctorStore()
	os.Remove(filepath.Join(p.root, "operation.lock"))
	before := treeSnapshot(t, p.root)
	if !strings.Contains(before, "data/engram.db") {
		t.Fatal("no database")
	}
	reported := p.invoke(p.a, "", true, "doctor", "--json")
	var paths []string
	for _, item := range reported["dead_paths"].([]any) {
		paths = append(paths, item.(m)["path"].(string))
	}
	if strings.Join(paths, ",") != "pkg/gone.py,pkg/old" {
		t.Fatalf("dead paths: %v", paths)
	}
	text := p.run(p.a, "", "doctor", "--stale-days", "30")
	if text.code != 0 || !strings.HasPrefix(text.stdout, "Engram doctor (read-only)") ||
		!strings.Contains(text.stdout, "Topics not updated for 30 days or more (2):") {
		t.Fatalf("text: %+v", text) // findings are a report, not a failure
	}
	if after := treeSnapshot(t, p.root); after != before || exists(filepath.Join(p.root, "operation.lock")) {
		t.Fatal("the doctor changed the memory home") // no byte, size, mtime or new file anywhere: not even the lock
	}
	// A store the read-only path cannot read is an error, never the export fallback.
	a := p.trapped()
	a.seams.metadataSupported = func(*sqlConn) (bool, error) { return false, nil }
	if _, err := a.doctor(p.root, repo, "both", StaleDays); err == nil || !strings.Contains(err.Error(), "cannot be read read-only") {
		t.Fatalf("unreadable store: %v", err)
	}
	if treeSnapshot(t, p.root) != before {
		t.Fatal("changed")
	}
	if value := p.invoke(p.a, "", false, "doctor", "--stale-days", "0"); dumps(newObject("error", value["error"])) != `{"error": "--stale-days must be at least 1"}` || len(value) != 1 {
		t.Fatalf("zero days: %v", value)
	}
	// Disabled, no memory home, outside Git: reported, nothing created.
	p.invoke(p.a, "", true, "disable", "--confirm")
	if value := p.invoke(p.a, "", true, "doctor", "--json"); len(value) != 2 || value["reason"] != "memory is disabled for this repository" {
		t.Fatalf("disabled: %v", value)
	}
	os.Mkdir(filepath.Join(p.base, "plain"), 0o755)
	if value := p.invoke(filepath.Join(p.base, "plain"), "", true, "doctor", "--json"); value["reason"] != "not in a Git repository" {
		t.Fatalf("outside Git: %v", value)
	}
	fresh := filepath.Join(p.base, "fresh-home")
	if value := p.invokeEnv(p.with("PI_ENGRAM_HOME="+fresh), p.a, "", true, "doctor", "--json"); value["reason"] != "no memory home yet; nothing to check" {
		t.Fatalf("fresh: %v", value)
	}
	if exists(fresh) {
		t.Fatal("a fresh home was created")
	}
}
