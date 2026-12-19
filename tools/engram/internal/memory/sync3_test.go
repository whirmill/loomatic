package memory

// tools/engram/tests/test_engram_sync.py (SyncTests), part 3: rekey.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const renamed = "git@github.com:acme/renamed.git"

var backupPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{32}$`)

// tail drops each row's first column (the project).
func tail(rows [][]any) string {
	var out []string
	for _, row := range rows {
		out = append(out, fmt.Sprint(row[1:]))
	}
	return strings.Join(out, "\n")
}

// treeOf lists every path under dir, relative.
func treeOf(dir string) string {
	var out []string
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && path != dir {
			relative, _ := filepath.Rel(dir, path)
			out = append(out, relative)
		}
		return nil
	})
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func (s *syncKit) softDelete(name, origin, topic string) {
	s.t.Helper()
	sqlExec(s.t, filepath.Join(originStore(s.machines[name].root, origin).Dir, "data/engram.db"),
		"UPDATE observations SET deleted_at='2026-12-01 00:00:00' WHERE topic_key='"+topic+"'")
}

func (s *syncKit) at(name, cwd string, success bool, stdin string, args ...string) m {
	s.t.Helper()
	return s.invokeEnv(s.envOf(name), cwd, stdin, success, args...)
}

// test_rekey_copies_notes_revisions_and_topics_and_a_second_run_is_a_no_op
func TestRekeyCopiesNotesRevisionsAndTopicsAndASecondRunIsANoOp(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	root, app := s.machines["mac"].root, s.machines["mac"].repo
	s.coreSave("mac", "github.com/acme/app", "area/one", "one v1")
	s.coreSave("mac", "github.com/acme/app", "area/one", "one v2") // revision 2
	s.coreSave("mac", "github.com/acme/app", "area/two", "two")
	s.coreSave("mac", "github.com/acme/app", "area/gone", "deleted")
	s.softDelete("mac", "github.com/acme/app", "area/gone")
	old := originStore(root, "github.com/acme/app")
	before := s.rows("mac", "github.com/acme/app")
	files := treeOf(old.Dir)
	fresh := originStore(root, "github.com/acme/renamed")
	plan := s.at("mac", s.base, true, "", "rekey", "--from", "https://github.com/Acme/App.git", "--to", renamed)
	if plan["dry_run"] != true || plan["from"] != "github.com/acme/app" || plan["to"] != "github.com/acme/renamed" ||
		plan["notes"] != 2.0 || plan["rows"] != 3.0 || plan["to_copy"] != 3.0 || plan["target_existed"] != false ||
		!strings.Contains(plan["next"].(string), "--confirm") || exists(fresh.Dir) {
		t.Fatalf("plan: %v", plan)
	}
	done := s.ok("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
	if _, synced := done["sync"]; done["rekeyed"] != true || done["backup_id"] != nil || synced ||
		!strings.Contains(done["next"].(string), "agent-memory doctor") {
		t.Fatalf("done: %v", done)
	}
	copied := s.rows("mac", "github.com/acme/renamed")
	if tail(copied) != tail(before) {
		t.Fatalf("copied:\n%s\n%s", tail(copied), tail(before))
	}
	revised := false
	for _, row := range copied {
		if row[0] != fresh.Project {
			t.Fatalf("project %v", row[0])
		}
		revised = revised || (row[3] == "area/one" && row[5] == "one v2" && row[6] == int64(2))
	}
	if !revised || fmt.Sprint(s.rows("mac", "github.com/acme/app")) != fmt.Sprint(before) || treeOf(old.Dir) != files {
		t.Fatal("the revision, or --from changed")
	}
	again := s.ok("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
	if again["rekeyed"] != false || again["to_copy"] != 0.0 || again["target_existed"] != true ||
		!strings.Contains(again["reason"].(string), "already rekeyed") || fmt.Sprint(s.rows("mac", "github.com/acme/renamed")) != fmt.Sprint(copied) ||
		exists(filepath.Join(root, "backups", fresh.Key)) {
		t.Fatalf("again: %v", again)
	}
	s.git(app, "remote", "set-url", "origin", renamed)
	if s.ok("mac", "status")["identity"] != "origin github.com/acme/renamed" || s.bodies("mac", "project") != set("one v2", "two") {
		t.Fatal("the checkout's new origin")
	}
	s.save("mac", "new/only", "saved under the new key", "project")
	s.coreSave("mac", "github.com/acme/app", "area/one", "one v3") // the archive moved on meanwhile
	plan = s.ok("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed")
	if plan["to_copy"] != 1.0 || plan["target_existed"] != true {
		t.Fatalf("plan: %v", plan)
	}
	done = s.ok("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
	if done["rekeyed"] != true || !truthy(done["backup_id"]) {
		t.Fatalf("done: %v", done) // an existing target is backed up first
	}
	if s.bodies("mac", "project") != set("one v3", "two", "saved under the new key") || len(s.rows("mac", "github.com/acme/renamed")) != 4 {
		t.Fatal("merged, no duplicates")
	}
	if !strings.Contains(errorOf(s.cli("mac", false, "", "rekey", "--from", "github.com/acme/app", "--to", syncOrigin)), "same origin") ||
		!strings.Contains(errorOf(s.cli("mac", false, "", "rekey", "--from", "/srv/app.git", "--to", renamed)), "network origin") {
		t.Fatal("refusals")
	}
	absent := s.ok("mac", "rekey", "--from", "github.com/acme/none", "--to", renamed, "--confirm")
	if absent["rekeyed"] != false || !strings.Contains(absent["reason"].(string), "no store for --from") {
		t.Fatalf("absent: %v", absent)
	}
}

// test_a_rekeyed_store_reaches_another_machine_through_sync
func TestARekeyedStoreReachesAnotherMachineThroughSync(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	mac, linux := s.machines["mac"].repo, s.machines["linux"].repo
	for _, checkout := range []string{mac, linux} { // two unrelated histories
		write(t, filepath.Join(checkout, "pkg/kept.py"), filepath.Base(filepath.Dir(checkout))+"\n")
		s.git(checkout, "add", "-A")
		s.git(checkout, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base")
	}
	head := strings.TrimSpace(s.git(mac, "rev-parse", "HEAD"))
	s.save("mac", "area/one", "first", "project")
	s.save("mac", "area/paths", "cites pkg/kept.py and pkg/gone.py", "project")
	s.coreSave("mac", "github.com/acme/app", "area/rev", "rev v1")
	s.coreSave("mac", "github.com/acme/app", "area/rev", "rev v2")
	if s.ok("mac", "sync")["synced"] != true || s.ok("linux", "sync")["synced"] != true {
		t.Fatal("syncs")
	}
	s.coreSave("mac", "github.com/acme/app", "area/gone", "deleted before the rekey")
	s.softDelete("mac", "github.com/acme/app", "area/gone")
	linuxOld := fmt.Sprint(s.rows("linux", "github.com/acme/app"))
	done := s.ok("mac", "rekey", "--from", syncOrigin, "--to", renamed, "--confirm")
	if sync := done["sync"].(m); done["rekeyed"] != true || sync["synced"] != true || sync["exported"] != true ||
		sync["origin"] != "github.com/acme/renamed" {
		t.Fatalf("done: %v", done)
	}
	pushed := false
	for _, file := range s.remoteFiles() {
		pushed = pushed || strings.HasPrefix(file, "projects/github.com/acme/renamed/.engram/chunks/")
	}
	if !pushed {
		t.Fatal("not pushed")
	}
	s.git(linux, "remote", "set-url", "origin", "https://github.com/acme/renamed")
	if len(s.rows("linux", "github.com/acme/renamed")) != 0 {
		t.Fatal("linux has the new key already")
	}
	if result := s.ok("linux", "sync"); result["synced"] != true {
		t.Fatalf("linux sync: %v", result)
	}
	rows := s.rows("linux", "github.com/acme/renamed")
	if tail(rows) != tail(s.rows("mac", "github.com/acme/renamed")) {
		t.Fatal("linux's copy differs")
	}
	revision, deleted := false, false
	for _, row := range rows {
		revision = revision || (row[3] == "area/rev" && row[5] == "rev v2" && row[6] == int64(2))
		deleted = deleted || (row[3] == "area/gone" && row[8] == "2026-12-01 00:00:00")
	}
	if !revision || !deleted || fmt.Sprint(s.rows("linux", "github.com/acme/app")) != linuxOld {
		t.Fatalf("revision %v, soft delete %v, or the old key changed", revision, deleted)
	}
	if !strings.Contains(s.ok("linux", "rekey", "--from", syncOrigin, "--to", renamed)["reason"].(string), "already rekeyed") {
		t.Fatal("linux rekey")
	}
	report := s.ok("linux", "doctor", "--json")
	var paths, commits, titles []string
	for _, item := range report["dead_paths"].([]any) {
		paths = append(paths, item.(m)["path"].(string))
	}
	for _, item := range report["unknown_commits"].([]any) {
		commits = append(commits, item.(m)["commit"].(string))
		titles = append(titles, item.(m)["title"].(string))
	}
	sort.Strings(titles)
	if strings.Join(paths, ",") != "pkg/gone.py" || len(commits) == 0 || strings.Join(titles, ",") != "area/one,area/paths" {
		t.Fatalf("doctor: %v %v %v", paths, commits, titles)
	}
	for _, commit := range commits {
		if commit != head {
			t.Fatalf("commit %s", commit)
		}
	}
	s.git(mac, "remote", "set-url", "origin", renamed)
	if len(s.ok("mac", "doctor", "--json")["unknown_commits"].([]any)) != 0 {
		t.Fatal("mac has that history")
	}
}

func (s *syncKit) staging(name string) string {
	matches, _ := filepath.Glob(filepath.Join(s.machines[name].root, "projects/.rekey-*"))
	return strings.Join(matches, ",")
}

// test_a_failed_or_partial_import_never_leaves_the_target_half_written
func TestAFailedOrPartialImportNeverLeavesTheTargetHalfWritten(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	root := s.machines["mac"].root
	for _, topic := range []string{"area/one", "area/two", "area/three"} {
		s.coreSave("mac", "github.com/acme/app", topic, topic+" body")
	}
	before := fmt.Sprint(s.rows("mac", "github.com/acme/app"))
	fresh := originStore(root, "github.com/acme/renamed")
	rekey := []string{"rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm"}
	for _, test := range [][2]string{{"failing-import", "Engram failed (exit 3)"}, {"partial-import", "copied 1 of 3 rows"}} {
		s.install("mac", test[0])
		message := errorOf(s.cli("mac", false, "", rekey...))
		if !contains(message, test[1], "the --from store is unchanged, nothing was promoted to --to") || strings.Contains(message, "backed up") ||
			exists(fresh.Dir) || s.staging("mac") != "" || fmt.Sprint(s.rows("mac", "github.com/acme/app")) != before {
			t.Fatalf("%s: %q", test[0], message)
		}
	}
	s.install("mac", "sync")
	files := treeOf(filepath.Join(root, "projects"))
	s.ok("mac", rekey[:len(rekey)-1]...)
	if treeOf(filepath.Join(root, "projects")) != files {
		t.Fatal("a dry run touched --from")
	}
	if s.ok("mac", rekey...)["rekeyed"] != true {
		t.Fatal("rekey")
	}
	s.coreSave("mac", "github.com/acme/app", "area/four", "four body")
	target := fmt.Sprint(s.rows("mac", "github.com/acme/renamed"))
	named := regexp.MustCompile(`the --to store was backed up first \(([0-9]{8}T[0-9]{6}Z-[0-9a-f]{32})\)`)
	for _, variant := range []string{"failing-import", "partial-import"} {
		s.install("mac", variant)
		message := errorOf(s.cli("mac", false, "", rekey...))
		match := named.FindStringSubmatch(message)
		if match == nil || !exists(filepath.Join(root, "backups", fresh.Key, match[1]+".sqlite")) ||
			fmt.Sprint(s.rows("mac", "github.com/acme/renamed")) != target || s.staging("mac") != "" {
			t.Fatalf("%s: %q", variant, message)
		}
	}
	// Killed between the two renames of a promotion: the next rekey puts the data back, clears the workspace.
	s.install("mac", "sync")
	os.MkdirAll(filepath.Join(root, "projects/.rekey-stale/store"), 0o700)
	os.Rename(filepath.Join(fresh.Dir, "data"), filepath.Join(fresh.Dir, "data.replaced"))
	plan := s.ok("mac", rekey[:len(rekey)-1]...)
	if plan["dry_run"] != true || plan["to_copy"] != 1.0 || fmt.Sprint(s.rows("mac", "github.com/acme/renamed")) != target || s.staging("mac") != "" {
		t.Fatalf("plan: %v", plan)
	}
	os.Mkdir(filepath.Join(fresh.Dir, "data.replaced"), 0o700)
	if !strings.Contains(errorOf(s.cli("mac", false, "", rekey...)), "interrupted rekey") {
		t.Fatal("both data and data.replaced")
	}
	os.Remove(filepath.Join(fresh.Dir, "data.replaced"))
	done := s.ok("mac", rekey...)
	if done["rekeyed"] != true || !backupPattern.MatchString(str2(done["backup_id"])) {
		t.Fatalf("done: %v", done)
	}
	found := false
	for _, row := range s.rows("mac", "github.com/acme/renamed") {
		found = found || (row[3] == "area/four" && row[5] == "four body")
	}
	if !found {
		t.Fatal("area/four")
	}
}

// test_rekey_never_downgrades_the_target_and_reports_topic_collisions
func TestRekeyNeverDowngradesTheTargetAndReportsTopicCollisions(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	s.coreSave("mac", "github.com/acme/app", "area/one", "one v1")
	s.coreSave("mac", "github.com/acme/app", "area/one", "one v2")
	rekey := []string{"rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed"}
	if str2(s.ok("mac", rekey...)["topic_collisions"]) != "[]" || s.ok("mac", append(rekey, "--confirm")...)["rekeyed"] != true {
		t.Fatal("first rekey")
	}
	s.coreSave("mac", "github.com/acme/renamed", "area/one", "one v3 under --to") // newer in --to
	s.coreSave("mac", "github.com/acme/renamed", "area/shared", "saved under --to")
	s.coreSave("mac", "github.com/acme/app", "area/shared", "saved under --from") // another note
	s.coreSave("mac", "github.com/acme/app", "area/three", "three")
	plan := s.ok("mac", rekey...)
	if plan["to_copy"] != 2.0 || str2(plan["topic_collisions"]) != `["area/shared"]` || !strings.Contains(plan["warning"].(string), "ambiguous") {
		t.Fatalf("plan: %v", plan)
	}
	done := s.ok("mac", append(rekey, "--confirm")...)
	if done["rekeyed"] != true || str2(done["topic_collisions"]) != `["area/shared"]` {
		t.Fatalf("done: %v", done)
	}
	var got []string
	for _, row := range s.rows("mac", "github.com/acme/renamed") {
		got = append(got, fmt.Sprintf("%v|%v|%v", row[3], row[5], row[6]))
	}
	sort.Strings(got)
	if strings.Join(got, ";") != "area/one|one v3 under --to|3;area/shared|saved under --from|1;area/shared|saved under --to|1;area/three|three|1" {
		t.Fatalf("rows: %v", got)
	}
}
