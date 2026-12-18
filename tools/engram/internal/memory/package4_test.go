package memory

// tools/engram/tests/test_pi_engram_memory.py (MemoryPackageTests), part 4: recall reads row metadata from the core's
// SQLite file read-only; the scoped core export is the reference behavior and the fallback.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// recallStore is project notes (ties, a soft delete), a personal note and a branch checkpoint.
func (p *pkg) recallStore() (*Repo, string) {
	p.t.Helper()
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	for index := range 12 {
		p.save(p.a, fmt.Sprintf("decision %d", index), fmt.Sprintf("\n## durable marker %d\nsecond line", index), "project",
			true, "topic", fmt.Sprintf("area/topic-%d", index))
	}
	p.save(p.a, "personal pref", "personal marker", "personal", true, "topic", "prefs/one")
	p.invoke(p.a, "## Goal\nbranch goal marker\n## Progress\nexcerpt marker\nmore", true, "checkpoint")
	repo := p.repository(p.a, false)
	data := filepath.Join(storeInfo(p.root, repo, "project", false).Dir, "data")
	sqlExec(p.t, filepath.Join(data, "engram.db"), "UPDATE observations SET updated_at='fixture-tie' WHERE id IN (3, 5, 7)",
		"UPDATE observations SET deleted_at='fixture-gone' WHERE id = 4")
	return repo, data
}

// recallWith is recall under the root lock with a's seams.
func (p *pkg) recallWith(a *app, repo *Repo, source string, budget int, changed []string) object {
	p.t.Helper()
	lock, err := a.locked(p.root, LockWait)
	if err != nil {
		p.t.Fatal(err)
	}
	defer lock.Close()
	result, err := a.recall(p.root, repo, lock, source, budget, changed)
	if err != nil {
		p.t.Fatal(err)
	}
	return result
}

// coreTrap fails the test when the core runs.
func (p *pkg) coreTrap() func(string, *Store, []string, *os.File, string, bool) (string, bool, error) {
	return func(string, *Store, []string, *os.File, string, bool) (string, bool, error) {
		p.t.Error("core run during a metadata recall")
		return "", false, valueError("core run")
	}
}

// recallBoth is the recall from the metadata read (no core run allowed) and from the export.
func (p *pkg) recallBoth(repo *Repo, source string, budget int, changed []string) (object, object) {
	p.t.Helper()
	metadata := p.app()
	metadata.seams.runCore = p.coreTrap()
	exported := p.app()
	exported.seams.metadataSupported = func(*sqlConn) (bool, error) { return false, nil }
	return p.recallWith(metadata, repo, source, budget, changed), p.recallWith(exported, repo, source, budget, changed)
}

// test_recall_metadata_read_matches_export
func TestRecallMetadataReadMatchesExport(t *testing.T) {
	p := newPkg(t)
	repo, _ := p.recallStore()
	var metadata object
	for _, source := range []string{"resume", "compact", "startup"} {
		var exported object
		metadata, exported = p.recallBoth(repo, source, RecallBudget, nil)
		if dumps(metadata) != dumps(exported) {
			t.Fatalf("%s:\n%s\n%s", source, dumps(metadata), dumps(exported))
		}
	}
	text := get(metadata, "text").(string)
	if get(metadata, "notes") != 12 || strings.Contains(text, "(project:4,") || !contains(text, "durable marker 11", "branch goal marker") {
		t.Fatalf("metadata recall: %s", dumps(metadata)) // 11 project notes (one soft-deleted) and the personal one
	}
	var tied []string
	for _, line := range strings.Split(text, "\n") {
		if contains(line, "project:3,") || contains(line, "project:5,") || contains(line, "project:7,") {
			tied = append(tied, line)
		}
	}
	if len(tied) != 3 || !strings.HasPrefix(tied[0], "- [decision] decision 2 (project:3,") {
		t.Fatalf("ties keep id order: %q", tied)
	}
	for _, budget := range []int{300, 700, 4000} {
		small, exported := p.recallBoth(repo, "startup", budget, nil)
		if dumps(small) != dumps(exported) {
			t.Fatalf("budget %d differs", budget)
		}
	}
}

func snapshotDir(t *testing.T, dir string, skip string) map[string][2]int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][2]int64{}
	for _, entry := range entries {
		if entry.Name() == skip {
			continue
		}
		info, _ := entry.Info()
		out[entry.Name()] = [2]int64{info.Size(), info.ModTime().UnixNano()}
	}
	return out
}

// test_recall_large_store_reads_metadata_and_few_bodies
func TestRecallLargeStoreReadsMetadataAndFewBodies(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	repo := p.repository(p.a, false)
	store := storeInfo(p.root, repo, "project", false)
	data := filepath.Join(store.Dir, "data")
	var rows [][]any
	for index := range 5000 {
		rows = append(rows, []any{store.Project, "project", "decision", fmt.Sprintf("bulk %d", index),
			fmt.Sprintf("bulk body %d\n", index) + strings.Repeat("x", 3000), fmt.Sprintf("bulk/%d", index),
			fmt.Sprintf("2026-01-%02d %02d:00:00", 1+index%28, index%24)})
	}
	sqlExecArgs(t, filepath.Join(data, "engram.db"), "INSERT INTO observations(project,scope,type,title,content,topic_key,"+
		"revision_count,updated_at) VALUES(?,?,?,?,?,?,1,?)", rows...)
	before := snapshotDir(t, data, "")
	a := p.app()
	a.seams.runCore = p.coreTrap()
	var read []any
	a.seams.content = func(row object) { read = append(read, get(row, "id")) }
	result := p.recallWith(a, repo, "startup", RecallBudget, nil)
	shown := strings.Count(get(result, "text").(string), "\n- [")
	if get(result, "notes") != 5001 || shown == 0 || len(read) > shown+1 {
		t.Fatalf("notes %v, shown %d, bodies read %d", get(result, "notes"), shown, len(read)) // the shown and the one that did not fit
	}
	if after := snapshotDir(t, data, ""); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("data changed: %v -> %v", before, after)
	}
	entries, _ := os.ReadDir(filepath.Join(store.Dir, "work"))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "read-") {
			t.Fatal("a temporary export was made")
		}
	}
	// Every topic bulk/N matches the changed bulk/7.py: relevance still reads at most CandidateBodies more bodies.
	read = nil
	result = p.recallWith(a, repo, "startup", RecallBudget, []string{"bulk/7.py"})
	distinct := map[string]bool{}
	for _, id := range read {
		distinct[idKey(id)] = true
	}
	if !strings.Contains(get(result, "text").(string), "On this branch's changed files") || len(distinct) > shown+1+CandidateBodies ||
		get(result, "notes") != 5001 {
		t.Fatalf("relevance read %d bodies: %s", len(distinct), get(result, "text"))
	}
}

// test_recall_falls_back_to_export_on_schema_or_sqlite_trouble
func TestRecallFallsBackToExportOnSchemaOrSQLiteTrouble(t *testing.T) {
	p := newPkg(t)
	repo, data := p.recallStore()
	database := filepath.Join(data, "engram.db")
	_, reference := p.recallBoth(repo, "startup", RecallBudget, nil)
	pristine, _ := os.ReadFile(database)
	exportedRows := []object{newObject("id", 1, "project", storeInfo(p.root, repo, "project", false).Project, "scope",
		"project", "type", "decision", "title", "exported only", "content", "fallback marker", "topic_key", "area/x",
		"updated_at", "fixture-999")}
	breaks := func(label string, action func() func(), timeout time.Duration) {
		t.Helper()
		os.WriteFile(database, pristine, 0o600)
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			os.Remove(database + suffix)
		}
		release := action()
		if release != nil {
			defer release()
		}
		before := snapshotNames(t, data)
		a := p.app()
		a.seams.records = func(string, *Store, *os.File) ([]object, error) { return exportedRows, nil }
		a.seams.readTimeout = timeout
		result := p.recallWith(a, repo, "startup", RecallBudget, nil)
		if !strings.Contains(get(result, "text").(string), "exported only (project:1, area/x): fallback marker") {
			t.Errorf("%s: no fallback: %s", label, get(result, "text"))
		}
		if after := snapshotNames(t, data); after != before {
			t.Errorf("%s: recall created files: %s -> %s", label, before, after)
		}
	}
	sql := func(statement string) func() func() {
		return func() func() { sqlExec(t, database, statement); return nil }
	}
	breaks("missing table", sql("DROP TABLE observations"), 0)
	breaks("changed column", sql("ALTER TABLE observations RENAME COLUMN topic_key TO topic"), 0)
	breaks("changed key", sql("ALTER TABLE observations RENAME COLUMN id TO ident"), 0)
	breaks("not SQLite", func() func() {
		os.WriteFile(database, bytes.Repeat([]byte("not a database"), 100), 0o600)
		return nil
	}, 0)
	breaks("corrupt pages", func() func() {
		os.WriteFile(database, append(append([]byte{}, pristine[:100]...), bytes.Repeat([]byte{0xff}, len(pristine)-100)...), 0o600)
		return nil
	}, 0)
	breaks("a foreign lock", func() func() { // fall back rather than wait
		db, conn, err := openSQLite(database, false, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), "BEGIN EXCLUSIVE"); err != nil {
			t.Fatal(err)
		}
		return func() { conn.ExecContext(t.Context(), "ROLLBACK"); conn.Close(); db.Close() }
	}, 100*time.Millisecond)
	breaks("WAL without its files", sql("PRAGMA journal_mode=WAL"), 0) // a read-only open would create -wal/-shm
	// A content read that fails after the metadata read takes the export's bodies.
	db, conn, err := openSQLite(database, true, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	db.Close()
	listing := &Listing{handle: &handle{db, conn}, project: "p", read: map[string]string{},
		fallback: func() ([]object, error) { return []object{newObject("id", 1, "content", "late body")}, nil }}
	if content, err := listing.Content(newObject("id", 1)); err != nil || content != "late body" {
		t.Fatalf("late body: %q %v", content, err)
	}
	// Restored, the metadata path gives the export's output again.
	os.WriteFile(database, pristine, 0o600)
	metadata, _ := p.recallBoth(repo, "startup", RecallBudget, nil)
	if dumps(metadata) != dumps(reference) {
		t.Fatalf("restored:\n%s\n%s", dumps(metadata), dumps(reference))
	}
}

func snapshotNames(t *testing.T, dir string) string {
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// test_recall_reads_a_live_wal_without_writing_it
func TestRecallReadsALiveWALWithoutWritingIt(t *testing.T) {
	p := newPkg(t)
	repo, data := p.recallStore()
	db, writer, err := openSQLite(filepath.Join(data, "engram.db"), false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer writer.Close()
	for _, statement := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0",
		"UPDATE observations SET title='only in the wal' WHERE id = 3"} {
		if _, err := writer.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	files := snapshotDir(t, data, "engram.db-shm")
	metadata, exported := p.recallBoth(repo, "startup", RecallBudget, nil)
	if dumps(metadata) != dumps(exported) || !strings.Contains(get(metadata, "text").(string), "only in the wal") {
		t.Fatalf("live WAL:\n%s\n%s", dumps(metadata), dumps(exported))
	}
	if after := snapshotDir(t, data, "engram.db-shm"); fmt.Sprint(after) != fmt.Sprint(files) {
		t.Fatalf("files changed: %v -> %v", files, after)
	}
}
