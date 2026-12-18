package memory

// Not a ported Python test (PR #317 review, finding 1): SQLite's online backup opens its target by URI, so a memory
// home whose path holds "?", "#" or "%" must reach the driver percent-encoded. Unencoded, the driver cut the target at
// the first "?" and wrote the store's notes to a truncated sibling path outside PI_ENGRAM_HOME, leaving the real
// target empty (Python's sqlite3.connect(target) takes the path literally).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oddDir is a directory name the driver would cut at "?" (leaving "odd") and that holds "#" and "%" too.
const oddDir = "odd?x=1#y%41"

// outside lists base's tree without the odd directory's own subtree: what a backup must never add to.
func outside(base string) string {
	var kept []string
	for _, entry := range strings.Split(treeOf(base), "\n") {
		if entry != oddDir && !strings.HasPrefix(entry, oddDir+string(filepath.Separator)) &&
			!strings.Contains(entry, string(filepath.Separator)+oddDir) {
			kept = append(kept, entry)
		}
	}
	return strings.Join(kept, "\n")
}

func TestBackupAndRestoreUnderAMemoryHomeWithURICharacters(t *testing.T) {
	p := newPkg(t)
	p.root = filepath.Join(p.base, oddDir, "memory")
	p.env = p.with("PI_ENGRAM_HOME=" + p.root)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	before := outside(p.base)
	saved := p.invoke(p.a, "", true, "backup")
	path := saved["path"].(string)
	if !strings.HasPrefix(path, p.root+"/") {
		t.Fatalf("backup outside the memory home: %s", path)
	}
	if after := outside(p.base); after != before || exists(filepath.Join(p.base, "odd")) {
		t.Fatalf("the backup wrote a truncated sibling:\nbefore\n%s\nafter\n%s", before, after)
	}
	if rows := sqlRows(t, path, "SELECT title FROM observations"); len(rows) != 1 || rows[0][0] != "project fact" {
		t.Fatalf("the backup file holds %v, not the store's note", rows)
	}
	database := filepath.Join(p.storeDir(p.a, "project"), "data/engram.db")
	os.Remove(database) // disposable fixture only
	p.invoke(p.a, "", true, "restore", saved["backup_id"].(string), "--confirm")
	if info, err := os.Stat(database); err != nil || info.Size() == 0 {
		t.Fatalf("restored database empty: %v %v", info, err)
	}
	if p.invoke(p.a, "", true, "read", "project:1")["observation"].(m)["title"] != "project fact" {
		t.Fatal("restored read")
	}
	if after := outside(p.base); after != before || exists(filepath.Join(p.base, "odd")) {
		t.Fatalf("a truncated sibling was written:\nbefore\n%s\nafter\n%s", before, after)
	}
}

func TestRekeyIntoAnExistingStoreUnderAMemoryHomeWithURICharacters(t *testing.T) {
	s := newSyncKit(t)
	s.machines["mac"].root = filepath.Join(s.base, "mac", oddDir, "memory")
	s.install("mac", "sync")
	root := s.machines["mac"].root
	s.coreSave("mac", "github.com/acme/app", "area/one", "one")
	s.coreSave("mac", "github.com/acme/renamed", "area/two", "two") // the target exists: backed up, then seeded
	before := outside(s.base)
	run := s.runEnv(s.envOf("mac"), s.machines["mac"].repo, "", "rekey", "--from", "github.com/acme/app", "--to",
		"github.com/acme/renamed", "--confirm")
	if after := outside(s.base); after != before || exists(filepath.Join(s.base, "mac", "odd")) {
		t.Fatalf("the rekey wrote a truncated sibling:\nbefore\n%s\nafter\n%s", before, after)
	}
	if run.code != 0 || !strings.Contains(run.stdout, `"rekeyed": true`) || strings.Contains(run.stdout, `"backup_id": null`) {
		t.Fatalf("rekey: exit %d\nstdout %s\nstderr %s", run.code, run.stdout, run.stderr)
	}
	backups, _ := filepath.Glob(filepath.Join(root, "backups", originStore(root, "github.com/acme/renamed").Key, "*.sqlite"))
	if len(backups) != 1 || len(sqlRows(t, backups[0], "SELECT 1 FROM observations")) != 1 {
		t.Fatalf("the target's backup: %v", backups)
	}
	var topics []string
	for _, row := range s.rows("mac", "github.com/acme/renamed") {
		topics = append(topics, row[3].(string))
	}
	if set(topics...) != set("area/one", "area/two") {
		t.Fatalf("the seeded target lost its notes: %v", topics)
	}
	if after := outside(s.base); after != before || exists(filepath.Join(s.base, "mac", "odd")) {
		t.Fatalf("a truncated sibling was written:\nbefore\n%s\nafter\n%s", before, after)
	}
}
