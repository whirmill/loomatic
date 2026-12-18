package memory

// tools/engram/tests/test_engram_sync.py (SyncTests), part 1: two "machines" (two memory homes, two clones with one
// origin) and a local bare memory repository (file://); the core is the sync fake.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const syncOrigin = "git@github.com:Acme/App.git"

type machine struct{ root, repo string }

type syncKit struct {
	*kit
	remote   string
	machines map[string]*machine
}

func newSyncKit(t *testing.T) *syncKit {
	t.Helper()
	k := newKit(t)
	s := &syncKit{kit: k, remote: filepath.Join(k.base, "memory.git"), machines: map[string]*machine{}}
	gitconfig := filepath.Join(k.base, "gitconfig")
	write(t, gitconfig, "[user]\n\tname = Test\n\temail = test@example.com\n[commit]\n\tgpgsign = true\n")
	// The sync clone's git drops GIT_* and reads $HOME/.gitconfig: a temporary HOME without an identity.
	write(t, filepath.Join(k.base, "home/.gitconfig"), "[commit]\n\tgpgsign = true\n")
	k.env = k.with("GIT_CONFIG_GLOBAL="+gitconfig, "GIT_CONFIG_NOSYSTEM=1", "HOME="+filepath.Join(k.base, "home"),
		"PI_ENGRAM_SYNC=manual")
	k.git(k.base, "init", "-q", "--bare", "-b", "main", s.remote)
	for _, name := range []string{"mac", "linux"} {
		checkout := filepath.Join(k.base, name, "app")
		os.MkdirAll(checkout, 0o755)
		k.git(checkout, "init", "-q")
		url := syncOrigin
		if name == "linux" {
			url = "https://github.com/acme/app"
		}
		k.git(checkout, "remote", "add", "origin", url)
		s.machines[name] = &machine{root: filepath.Join(k.base, name, "memory"), repo: checkout}
	}
	return s
}

func (s *syncKit) install(name, variant string) { s.kit.install(s.machines[name].root, variant) }

func (s *syncKit) envOf(name string) []string {
	return s.with("PI_ENGRAM_HOME=" + s.machines[name].root)
}

// appOf is an in-process app on a machine.
func (s *syncKit) appOf(name string) *app {
	return newApp(Deps{Environ: s.envOf(name), Cwd: s.machines[name].repo, Stdout: &strings.Builder{},
		Stderr: &strings.Builder{}, seams: s.seams})
}

// cli is the suite's cli: success's stdout JSON, or failure's stderr JSON.
func (s *syncKit) cli(name string, success bool, stdin string, args ...string) m {
	s.t.Helper()
	return s.invokeEnv(s.envOf(name), s.machines[name].repo, stdin, success, args...)
}

func (s *syncKit) ok(name string, args ...string) m {
	s.t.Helper()
	return s.cli(name, true, "", args...)
}

func (s *syncKit) save(name, topic, body, scope string) {
	s.t.Helper()
	s.cli(name, true, body, "save", "--title", topic, "--topic", topic, "--evidence", "test", "--type", "decision",
		"--scope", scope, "--confirm")
}

func (s *syncKit) repoOf(name string) *Repo {
	s.t.Helper()
	repo, err := s.appOf(name).repository(s.machines[name].repo, false)
	if err != nil {
		s.t.Fatal(err)
	}
	return repo
}

// bodies is the first line of every live note of a machine's store.
func (s *syncKit) bodies(name, scope string) string {
	s.t.Helper()
	info := storeInfo(s.machines[name].root, s.repoOf(name), scope, false)
	if !exists(info.Dir) {
		return ""
	}
	a := s.appOf(name)
	lock, err := a.locked(s.machines[name].root, LockWait)
	if err != nil {
		s.t.Fatal(err)
	}
	defer lock.Close()
	rows, err := a.records(s.machines[name].root, info, lock)
	if err != nil {
		s.t.Fatal(err)
	}
	set := map[string]bool{}
	for _, row := range rows {
		set[strings.Split(str(get(row, "content")), "\n")[0]] = true
	}
	var out []string
	for body := range set {
		out = append(out, body)
	}
	sort.Strings(out)
	return strings.Join(out, "|")
}

func (s *syncKit) setupSync(name string) {
	s.t.Helper()
	if s.ok(name, "sync", "--setup", "file://"+s.remote, "--confirm")["configured"] != true {
		s.t.Fatal("sync setup")
	}
}

func (s *syncKit) replace(name, topic, body, scope string) m {
	s.t.Helper()
	row := s.ok(name, "read", "--topic", topic, "--scope", scope)
	return s.cli(name, true, body, "save", "--title", topic, "--topic", topic, "--evidence", "test", "--type", "decision",
		"--scope", scope, "--replace-ref", row["ref"].(string), "--if-hash", row["hash"].(string), "--confirm")
}

// rows is every row of an origin's store (soft-deleted ones too), ordered by sync id.
func (s *syncKit) rows(name, origin string) [][]any {
	s.t.Helper()
	path := filepath.Join(originStore(s.machines[name].root, origin).Dir, "data/engram.db")
	if !exists(path) {
		return nil
	}
	return sqlRows(s.t, path, "SELECT project, scope, type, topic_key, title, content, revision_count, sync_id, "+
		"deleted_at FROM observations ORDER BY sync_id")
}

// coreSave saves straight into an origin's store: the same topic again is a new revision.
func (s *syncKit) coreSave(name, origin, topic, body string) {
	s.t.Helper()
	root := s.machines[name].root
	info := originStore(root, origin)
	a := s.appOf(name)
	lock, _ := a.locked(root, LockWait)
	defer lock.Close()
	if _, _, err := a.runCore(root, info, []string{"save", "--project", info.Project, "--scope", "project", "--type",
		"decision", "--topic", topic, "--", topic, body}, lock, "", false); err != nil {
		s.t.Fatal(err)
	}
}

func set(items ...string) string {
	sort.Strings(items)
	return strings.Join(items, "|")
}

func both(s *syncKit) {
	for _, name := range []string{"mac", "linux"} {
		s.install(name, "sync")
		s.setupSync(name)
	}
}

// test_remotes_normalize_to_one_identity
func TestRemotesNormalizeToOneIdentity(t *testing.T) {
	s := newSyncKit(t)
	for _, url := range []string{"git@github.com:Example-User/Example-Repo.git", "https://github.com/example-user/example-repo",
		"ssh://git@github.com:22/example-user/example-repo.git", "https://user@github.com/example-user/example-repo.git/"} {
		if got := normalizeRemote(url); got != "github.com/example-user/example-repo" {
			t.Errorf("%s: %q", url, got)
		}
	}
	if got := normalizeRemote("  git@github.com:a/b.git "); got != "github.com/a/b" {
		t.Errorf("padded: %q", got)
	}
	for _, url := range []string{"", "/srv/repo.git", "file:///srv/repo.git", "../repo", "git@host:../../etc", " ./a/b",
		" /srv/repo.git", "FILE://host/a/b", "File:///srv/a/b", "git@host:a/./b", "host/./b"} {
		if got := normalizeRemote(url); got != "" {
			t.Errorf("%q: %q", url, got)
		}
	}
	mac, linux := s.repoOf("mac"), s.repoOf("linux")
	if mac.ID == linux.ID || originKey(mac) != originKey(linux) {
		t.Fatal("two paths, one origin")
	}
}

// test_a_path_keyed_store_is_used_until_migrated_then_moves_with_every_note
func TestAPathKeyedStoreIsUsedUntilMigratedThenMovesWithEveryNote(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	root := s.machines["mac"].root
	legacy := storeInfo(root, s.repoOf("mac"), "project", true) // an older install: path keys only
	if err := checkStore(legacy, true); err != nil {
		t.Fatal(err)
	}
	a := s.appOf("mac")
	lock, _ := a.locked(root, LockWait)
	for _, topic := range []string{"a/one", "a/two"} {
		if _, _, err := a.runCore(root, legacy, []string{"save", "--project", legacy.Project, "--scope", "project", "--type",
			"decision", "--topic", topic, "--", topic, "legacy " + topic}, lock, "", false); err != nil {
			t.Fatal(err)
		}
	}
	lock.Close()
	if s.ok("mac", "status")["identity"] != "local path" {
		t.Fatal("identity before migrate")
	}
	plan := s.ok("mac", "migrate")
	if plan["dry_run"] != true || plan["notes"] != 2.0 || plan["origin"] != "github.com/acme/app" || !exists(legacy.Dir) {
		t.Fatalf("plan: %v", plan)
	}
	done := s.ok("mac", "migrate", "--confirm")
	if done["migrated"] != true || exists(legacy.Dir) || !exists(done["legacy_kept"].(string)) {
		t.Fatalf("done: %v", done)
	}
	if s.ok("mac", "status")["identity"] != "origin github.com/acme/app" || s.bodies("mac", "project") != set("legacy a/one", "legacy a/two") {
		t.Fatal("after migrate")
	}
	if s.ok("mac", "migrate")["reason"] != "already on the origin identity" {
		t.Fatal("second migrate")
	}
}

// test_notes_and_updates_travel_both_ways_through_the_memory_repository
func TestNotesAndUpdatesTravelBothWaysThroughTheMemoryRepository(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "from the mac", "project")
	if s.ok("mac", "sync")["synced"] != true || s.ok("linux", "sync")["synced"] != true {
		t.Fatal("first syncs")
	}
	if !strings.Contains(s.bodies("linux", "project"), "from the mac") {
		t.Fatal("linux lacks mac's note")
	}
	s.save("linux", "area/two", "from linux", "project")
	s.ok("linux", "sync")
	s.ok("mac", "sync")
	if s.bodies("mac", "project") != set("from the mac", "from linux") {
		t.Fatalf("mac: %s", s.bodies("mac", "project"))
	}
	// Data clone commits are unsigned and carry only chunks; without a Git identity they are agent-memory's.
	clone := filepath.Join(s.machines["mac"].root, "sync")
	if got := strings.TrimSpace(s.git(clone, "config", "commit.gpgsign")); got != "false" {
		t.Fatalf("gpgsign %q", got)
	}
	if author := s.git(clone, "log", "-1", "--format=%ae", "origin/main"); !strings.HasPrefix(author, "agent-memory@") {
		t.Fatalf("author %q", author)
	}
	files := strings.Fields(s.git(clone, "ls-tree", "-r", "--name-only", "origin/main"))
	for _, file := range files {
		if !strings.HasPrefix(file, "projects/github.com/acme/app/.engram/") {
			t.Fatalf("file %s", file)
		}
	}
	if len(files) == 0 {
		t.Fatal("no files")
	}
	// Both save before either pulls: the second push is rejected, the manifests are unioned.
	s.save("mac", "area/three", "mac again", "project")
	s.save("linux", "area/four", "linux again", "project")
	if s.ok("mac", "sync")["synced"] != true {
		t.Fatal("mac sync")
	}
	if result := s.ok("linux", "sync"); result["synced"] != true {
		t.Fatalf("linux sync: %v", result)
	}
	s.ok("mac", "sync")
	everything := set("from the mac", "from linux", "mac again", "linux again")
	if s.bodies("mac", "project") != everything || s.bodies("linux", "project") != everything {
		t.Fatalf("everything: %s / %s", s.bodies("mac", "project"), s.bodies("linux", "project"))
	}
	status := s.ok("linux", "status")["sync"].(m)
	if status["remote"] != "file://"+s.remote || status["last"].(m)["pull"] != "ok" {
		t.Fatalf("status: %v", status)
	}
}

// test_a_replacement_reaches_other_machines_where_an_in_place_update_does_not
func TestAReplacementReachesOtherMachinesWhereAnInPlaceUpdateDoesNot(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "one v1", "project")
	s.save("mac", "tools/editor", "editor v1", "personal")
	s.coreSave("mac", "github.com/acme/app", "area/raw", "raw v1")
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	if s.bodies("linux", "project") != set("one v1", "raw v1") {
		t.Fatalf("linux: %s", s.bodies("linux", "project"))
	}
	replaced := s.replace("mac", "area/one", "one v2", "project")
	if str2(replaced["replaced"]) != `["project:1"]` || replaced["ref"] == "project:1" {
		t.Fatalf("replaced: %v", replaced)
	}
	s.replace("mac", "tools/editor", "editor v2", "personal")
	s.coreSave("mac", "github.com/acme/app", "area/raw", "raw v2") // the core's own in-place update
	s.save("linux", "area/two", "two", "project")
	s.save("linux", "tools/shell", "shell", "personal")
	for _, name := range []string{"linux", "mac", "linux"} {
		if s.ok(name, "sync")["synced"] != true {
			t.Fatalf("%s sync", name)
		}
	}
	// The replacements arrived and the old versions left; the in-place update never left mac (core 3.4.0).
	if got := s.bodies("linux", "project"); got != set("one v2", "two", "raw v1") {
		t.Fatalf("linux: %s", got)
	}
	if got := s.bodies("mac", "project"); got != set("one v2", "two", "raw v2") {
		t.Fatalf("mac: %s", got)
	}
	if got := s.bodies("linux", "personal"); got != set("editor v2", "shell") {
		t.Fatalf("linux personal: %s", got)
	}
	var topics []string
	for _, row := range s.rows("linux", "github.com/acme/app") {
		topics = append(topics, row[3].(string))
	}
	sort.Strings(topics)
	if strings.Join(topics, ",") != "area/one,area/raw,area/two" {
		t.Fatalf("topics: %v", topics) // the old row is gone, not soft-deleted
	}
}

// failDeletes is a runCore that fails on delete.
func (s *syncKit) failDeletes(a *app) {
	a.seams.runCore = func(root string, store *Store, args []string, lock *os.File, cwd string, unknownOK bool) (string, bool, error) {
		if args[0] == "delete" {
			return "", false, valueError("killed")
		}
		return a.realRunCore(root, store, args, lock, cwd, unknownOK)
	}
}

// replaceInProcess is a replacement run in this process (so runCore can be swapped); its error.
func (s *syncKit) replaceInProcess(a *app, name, topic, body string) string {
	s.t.Helper()
	row := s.ok(name, "read", "--topic", topic)
	root := s.machines[name].root
	repo := s.repoOf(name)
	lock, _ := a.locked(root, LockWait)
	defer lock.Close()
	_, err := a.save(root, storeInfo(root, repo, "project", false), repo, &saveArgs{title: topic, topic: topic,
		evidence: "test", kind: "decision", scope: "project", replaceRefs: []string{row["ref"].(string)},
		ifHashes: []string{row["hash"].(string)}}, body, lock)
	if err == nil {
		s.t.Fatal("the replacement succeeded")
	}
	return err.Error()
}

// test_an_interrupted_replacement_syncs_both_versions_and_the_next_replacement_removes_them
func TestAnInterruptedReplacementSyncsBothVersionsAndTheNextReplacementRemovesThem(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "one v1", "project")
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	a := s.appOf("mac")
	s.failDeletes(a)
	if message := s.replaceInProcess(a, "mac", "area/one", "one v2"); !strings.Contains(message, "but removing project:1 failed") {
		t.Fatalf("killed: %q", message)
	}
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	if got := s.bodies("linux", "project"); got != set("one v1", "one v2") {
		t.Fatalf("linux: %s", got) // nothing lost anywhere
	}
	args := []string{"save", "--title", "t", "--topic", "area/one", "--evidence", "test", "--type", "decision"}
	for _, note := range s.ok("linux", "read", "--topic", "area/one")["notes"].([]any) {
		args = append(args, "--replace-ref", note.(m)["ref"].(string), "--if-hash", note.(m)["hash"].(string))
	}
	s.cli("linux", true, "one v3", append(args, "--confirm")...)
	s.ok("linux", "sync")
	s.ok("mac", "sync")
	if s.bodies("mac", "project") != "one v3" || s.bodies("linux", "project") != "one v3" {
		t.Fatalf("v3: %s / %s", s.bodies("mac", "project"), s.bodies("linux", "project"))
	}
}

// test_unconfigured_path_keyed_and_offline_syncs_say_why
func TestUnconfiguredPathKeyedAndOfflineSyncsSayWhy(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	if !strings.Contains(s.ok("mac", "sync")["reason"].(string), "not configured") {
		t.Fatal("unconfigured")
	}
	s.setupSync("mac")
	s.save("mac", "area/one", "kept locally", "project")
	os.Rename(s.remote, filepath.Join(s.base, "gone.git")) // the remote is unreachable
	result := s.ok("mac", "sync")
	if result["synced"] != false || result["pull"] != "offline" || !strings.Contains(s.bodies("mac", "project"), "kept locally") {
		t.Fatalf("offline: %v", result)
	}
	if !strings.Contains(errorOf(s.cli("mac", false, "", "sync", "--setup", "not a url", "--confirm")), "SSH or HTTPS Git URL") {
		t.Fatal("bad url")
	}
	if !strings.Contains(errorOf(s.cli("mac", false, "", "sync", "--setup", "file:///x")), "requires --confirm") {
		t.Fatal("unconfirmed")
	}
}
