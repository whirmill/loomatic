package memory

// tools/engram/tests/test_engram_sync.py (SyncTests), part 2: sync state, rekey markers, personal memory, rebases.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (s *syncKit) remoteFiles() []string {
	s.t.Helper()
	clone := filepath.Join(s.machines["mac"].root, "sync")
	s.git(clone, "fetch", "-q", "origin")
	return strings.Fields(s.git(clone, "ls-tree", "-r", "--name-only", "origin/main"))
}

// test_sync_state_is_per_project_with_failures_and_recall_warns
func TestSyncStateIsPerProjectWithFailuresAndRecallWarns(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	s.setupSync("mac")
	s.save("mac", "area/one", "kept locally", "project")
	root := s.machines["mac"].root
	if s.ok("mac", "recall")["sync_warning"] != nil { // never synced: nothing to say
		t.Fatal("warning before any sync")
	}
	if s.ok("mac", "sync")["synced"] != true || s.ok("mac", "recall")["sync_warning"] != nil {
		t.Fatal("after a good sync")
	}
	os.Rename(s.remote, filepath.Join(s.base, "gone.git"))
	if s.ok("mac", "sync")["synced"] != false {
		t.Fatal("offline sync")
	}
	// Another project's later success (the machine-wide file) hides nothing.
	writeSyncState(root, newObject("time", isoformat(time.Now().UTC(), false), "origin", "github.com/acme/other", "pull", "ok",
		"push", "ok"))
	recall := s.ok("mac", "recall")
	if !strings.Contains(str2(recall["sync_warning"]), "sync for this project failed") ||
		!strings.HasPrefix(recall["text"].(string), "Warning: Engram memory sync") {
		t.Fatalf("recall: %v", recall)
	}
	state, _ := readSyncState(root, "github.com/acme/app")
	if get(state, "pull") != "offline" || !truthy(get(state, "last_ok")) || s.ok("mac", "status")["sync"].(m)["last"].(m)["pull"] != "offline" {
		t.Fatalf("state: %s", dumps(state))
	}
	// An Engram failure (timeout) is recorded too, even when the background sync swallows it.
	a := s.appOf("mac")
	a.seams.runCore = func(string, *Store, []string, *os.File, string, bool) (string, bool, error) {
		return "", false, valueError("Engram timed out")
	}
	if _, err := a.sync(root, s.repoOf("mac"), nil); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("sync: %v", err)
	}
	state, _ = readSyncState(root, "github.com/acme/app")
	if get(state, "error") != "Engram timed out" {
		t.Fatalf("error: %s", dumps(state))
	}
	// A good sync that is old is stale.
	atomicJSON(syncStatePath(root, "github.com/acme/app"), state.Copy().Set("error", nil).Set("pull", "ok").Set("push", "ok").
		Set("last_ok", "2026-01-01T00:00:00+00:00"))
	if !strings.Contains(str2(s.ok("mac", "recall")["sync_warning"]), "last succeeded 2026-01-01") {
		t.Fatal("stale")
	}
}

func markerTo(t *testing.T, data []byte) string {
	t.Helper()
	var value m
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("marker %q: %v", data, err)
	}
	return str2(value["to"])
}

// test_colliding_origins_get_their_own_markers_and_sync_states
func TestCollidingOriginsGetTheirOwnMarkersAndSyncStates(t *testing.T) {
	root := gokitTemp(t)
	a := newApp(Deps{Environ: []string{}})
	mine, other := "github.com/acme/foo_bar", "github.com/acme_foo/bar"
	if rekeyPendingPath(root, mine) == rekeyPendingPath(root, other) || syncStatePath(root, mine) == syncStatePath(root, other) {
		t.Fatal("colliding paths")
	}
	if stem := strings.TrimSuffix(filepath.Base(rekeyPendingPath(root, mine)), ".json"); stem != originStore(root, mine).Key {
		t.Fatalf("marker stem %s", stem) // the store key, as projects/<key>
	}
	if filepath.Base(syncStatePath(root, "personal")) != "personal.json" {
		t.Fatal("personal state")
	}
	// Two pending rekeys into colliding origins no longer overwrite each other.
	a.markRekeyPending(root, mine, "github.com/acme/old")
	a.markRekeyPending(root, other, "github.com/acme/older")
	seen, _ := a.rekeyPending(root, mine)
	theirs, _ := a.rekeyPending(root, other)
	if markerTo(t, seen) != mine || markerTo(t, theirs) != other {
		t.Fatal("markers")
	}
	a.clearRekeyPending(root, other, seen)
	if again, _ := a.rekeyPending(root, mine); !bytes.Equal(again, seen) {
		t.Fatal("another origin's sync cleared the marker")
	}
	a.clearRekeyPending(root, mine, seen)
	if gone, _ := a.rekeyPending(root, mine); gone != nil {
		t.Fatal("not cleared")
	}
	if still, _ := a.rekeyPending(root, other); !bytes.Equal(still, theirs) {
		t.Fatal("other's marker")
	}
	// Successive markers differ by a random token, whatever the clock does.
	a.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	a.markRekeyPending(root, mine, "github.com/acme/old")
	first, _ := a.rekeyPending(root, mine)
	a.markRekeyPending(root, mine, "github.com/acme/old")
	if second, _ := a.rekeyPending(root, mine); bytes.Equal(first, second) {
		t.Fatal("identical markers")
	}
}

// gokitTemp is a resolved temporary directory.
func gokitTemp(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// test_an_older_versions_folded_marker_and_state_are_read_for_their_own_origin_only
func TestAnOlderVersionsFoldedMarkerAndStateAreReadForTheirOwnOriginOnly(t *testing.T) {
	root := gokitTemp(t)
	a := newApp(Deps{Environ: []string{}})
	mine, other := "github.com/acme/foo_bar", "github.com/acme_foo/bar"
	legacy := filepath.Join(root, "rekey-pending/github.com_acme_foo_bar.json")
	write(t, legacy, `{"from": "github.com/acme/old", "to": "`+mine+`", "rekeyed_at": "x"}`)
	seen, _ := a.rekeyPending(root, mine)
	if data, _ := os.ReadFile(legacy); !bytes.Equal(seen, data) {
		t.Fatal("legacy marker not read")
	}
	if theirs, _ := a.rekeyPending(root, other); theirs != nil {
		t.Fatal("read for another origin")
	}
	a.clearRekeyPending(root, other, seen)
	if !exists(legacy) {
		t.Fatal("cleared by another origin")
	}
	a.clearRekeyPending(root, mine, seen) // the sync that pushed it drops the older marker
	if exists(legacy) {
		t.Fatal("not dropped")
	}
	write(t, legacy, "{unreadable") // fail safe: pending for every origin folding to it
	if got, _ := a.rekeyPending(root, mine); got == nil {
		t.Fatal("unreadable: mine")
	}
	if got, _ := a.rekeyPending(root, other); got == nil {
		t.Fatal("unreadable: other")
	}
	write(t, legacy, `{"to": "`+mine+`"}`)
	a.markRekeyPending(root, mine, "github.com/acme/old") // replaces the older marker of this origin
	if exists(legacy) {
		t.Fatal("legacy kept")
	}
	if got, _ := a.rekeyPending(root, mine); markerTo(t, got) != mine {
		t.Fatal("new marker")
	}
	folded := filepath.Join(root, "sync-state/github.com_acme_foo_bar.json")
	write(t, folded, `{"time": "t", "origin": "`+other+`", "pull": "offline", "push": "nothing"}`)
	if state, _ := readSyncState(root, mine); state != nil {
		t.Fatal("folded state read for mine")
	}
	if state, _ := readSyncState(root, other); get(state, "pull") != "offline" {
		t.Fatal("folded state for other")
	}
	writeSyncState(root, newObject("time", "2026-01-01T00:00:00+00:00", "origin", mine, "pull", "ok", "push", "ok"))
	if !exists(folded) {
		t.Fatal("another origin's state was removed")
	}
	writeSyncState(root, newObject("time", "2026-01-01T00:00:00+00:00", "origin", other, "pull", "ok", "push", "ok"))
	if exists(folded) {
		t.Fatal("folded state kept")
	}
	if state, _ := readSyncState(root, other); get(state, "pull") != "ok" {
		t.Fatal("moved state")
	}
}

// test_a_marker_removed_between_lookup_and_read_is_no_marker
func TestAMarkerRemovedBetweenLookupAndReadIsNoMarker(t *testing.T) {
	root := gokitTemp(t)
	a := newApp(Deps{Environ: []string{}})
	origin := "github.com/acme/renamed"
	a.markRekeyPending(root, origin, "github.com/acme/app")
	a.seams.readMarker = func(path string) ([]byte, error) {
		if filepath.Base(filepath.Dir(path)) == "rekey-pending" {
			os.Remove(path)
		}
		return os.ReadFile(path)
	}
	if got, err := a.rekeyPending(root, origin); got != nil || err != nil {
		t.Fatalf("vanished: %q %v", got, err)
	}
	a.seams.readMarker = nil
	if got, _ := a.rekeyPending(root, origin); got != nil {
		t.Fatal("still pending")
	}
}

func gunzip(t *testing.T, data []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(reader)
	return out
}

// test_personal_notes_travel_in_their_own_namespace
func TestPersonalNotesTravelInTheirOwnNamespace(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "project from the mac", "project")
	s.save("mac", "tools/editor", "personal from the mac", "personal")
	result := s.ok("mac", "sync")
	if personal := result["personal"].(m); result["synced"] != true || personal["synced"] != true || personal["exported"] != true {
		t.Fatalf("mac sync: %v", result)
	}
	if exists(filepath.Join(s.machines["linux"].root, "personal")) {
		t.Fatal("linux has a personal store")
	}
	if s.ok("linux", "sync")["personal"].(m)["synced"] != true || s.bodies("linux", "personal") != "personal from the mac" ||
		s.bodies("linux", "project") != "project from the mac" {
		t.Fatal("linux's first sync")
	}
	files := s.remoteFiles()
	var personal, project []string
	for _, file := range files {
		switch {
		case strings.HasPrefix(file, "personal/.engram/"):
			personal = append(personal, file)
		case strings.HasPrefix(file, "projects/github.com/acme/app/.engram/"):
			project = append(project, file)
		default:
			t.Fatalf("file %s", file)
		}
	}
	if len(personal) == 0 || len(project) == 0 {
		t.Fatalf("files: %v", files)
	}
	clone := filepath.Join(s.machines["mac"].root, "sync")
	for _, group := range []struct {
		files  []string
		prefix string
	}{{personal, "pi-personal"}, {project, "repo-"}} {
		for _, path := range group.files {
			if !strings.HasSuffix(path, ".gz") {
				continue
			}
			command := exec.Command("git", "show", "origin/main:"+path)
			command.Dir, command.Env = clone, s.gitEnv()
			blob, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			var chunk struct{ Observations []m }
			json.Unmarshal(gunzip(t, blob), &chunk)
			for _, row := range chunk.Observations {
				if !strings.HasPrefix(row["project"].(string), group.prefix) {
					t.Fatalf("%s: %v", path, row)
				}
			}
		}
	}
	s.save("mac", "tools/shell", "mac personal again", "personal")
	s.save("linux", "tools/pager", "linux personal", "personal")
	if s.ok("mac", "sync")["personal"].(m)["synced"] != true || s.ok("linux", "sync")["personal"].(m)["synced"] != true {
		t.Fatal("personal syncs")
	}
	s.ok("mac", "sync")
	everything := set("personal from the mac", "mac personal again", "linux personal")
	if s.bodies("mac", "personal") != everything || s.bodies("linux", "personal") != everything ||
		s.bodies("mac", "project") != "project from the mac" {
		t.Fatal("everything")
	}
	status := s.ok("linux", "status")["sync"].(m)
	if p := status["personal"].(m); p["pull"] != "ok" || p["origin"] != "personal" || !truthy(p["last_ok"]) ||
		status["last"].(m)["origin"] != "github.com/acme/app" {
		t.Fatalf("status: %v", status)
	}
	if state, _ := readJSON(filepath.Join(s.machines["linux"].root, "sync-state.json")); get(state.(object), "origin") != "github.com/acme/app" {
		t.Fatal("the machine-wide file is not the project's")
	}
}

// test_an_empty_or_unused_personal_store_syncs_cleanly
func TestAnEmptyOrUnusedPersonalStoreSyncsCleanly(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "project only", "project")
	result := s.ok("mac", "sync")
	if p := result["personal"].(m); result["synced"] != true || p["synced"] != true || p["exported"] != false {
		t.Fatalf("mac: %v", result)
	}
	if exists(filepath.Join(s.machines["mac"].root, "personal")) {
		t.Fatal("never used: never created")
	}
	for _, file := range s.remoteFiles() {
		if strings.HasPrefix(file, "personal/") {
			t.Fatalf("file %s", file)
		}
	}
	// A personal store whose database holds no rows exports nothing and reads as empty.
	root := s.machines["linux"].root
	info := storeInfo(root, s.repoOf("linux"), "personal", false)
	a := s.appOf("linux")
	lock, _ := a.locked(root, LockWait)
	if _, _, err := a.runCore(root, info, []string{"export", filepath.Join(s.base, "empty.json"), "--all"}, lock, "", false); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if !exists(filepath.Join(info.Dir, "data/engram.db")) {
		t.Fatal("no database")
	}
	result = s.ok("linux", "sync")
	if p := result["personal"].(m); p["synced"] != true || p["exported"] != false {
		t.Fatalf("linux: %v", result)
	}
	if s.ok("linux", "search", "anything", "--scope", "personal")["sources"].([]any)[0].(m)["empty"] != true {
		t.Fatal("not empty")
	}
}

// test_a_repository_without_origin_still_syncs_personal_memory
func TestARepositoryWithoutOriginStillSyncsPersonalMemory(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	local := filepath.Join(s.base, "mac/scratch")
	os.MkdirAll(local, 0o755)
	s.git(local, "init", "-q")
	s.invokeEnv(s.envOf("mac"), local, "personal from a local repository", true, "save", "--title", "t", "--topic",
		"tools/one", "--evidence", "test", "--scope", "personal", "--confirm")
	result := s.invokeEnv(s.envOf("mac"), local, "", true, "sync")
	if p := result["personal"].(m); result["synced"] != false || !strings.Contains(result["reason"].(string), "no network origin") ||
		p["synced"] != true || p["exported"] != true {
		t.Fatalf("sync: %v", result)
	}
	files := s.remoteFiles()
	for _, file := range files {
		if strings.Split(file, "/")[0] != "personal" {
			t.Fatalf("file %s", file)
		}
	}
	if len(files) == 0 {
		t.Fatal("nothing pushed")
	}
	s.ok("linux", "sync")
	if s.bodies("linux", "personal") != "personal from a local repository" {
		t.Fatal("linux personal")
	}
}

func gzipped(data []byte) []byte {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	writer.Write(data)
	writer.Close()
	return buffer.Bytes()
}

// test_a_foreign_personal_chunk_is_refused_and_never_blocks_project_sync
func TestAForeignPersonalChunkIsRefusedAndNeverBlocksProjectSync(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "tools/one", "personal", "personal")
	s.ok("mac", "sync")
	// A project's row lands in the personal folder (a bug or a hand edit elsewhere).
	clone := filepath.Join(s.machines["mac"].root, "sync")
	row := m{"project": "repo-x", "scope": "project", "sync_id": "x", "revision_count": 1, "title": "t", "content": "foreign",
		"topic_key": "x/y", "type": "decision"}
	data, _ := json.Marshal(m{"observations": []any{row}})
	os.WriteFile(filepath.Join(clone, "personal/.engram/chunks/bad00001.jsonl.gz"), gzipped(data), 0o644)
	manifestPath := filepath.Join(clone, "personal/.engram/manifest.json")
	var manifest m
	raw, _ := os.ReadFile(manifestPath)
	json.Unmarshal(raw, &manifest)
	manifest["chunks"] = append(manifest["chunks"].([]any), m{"id": "bad00001", "created_at": "z"})
	raw, _ = json.Marshal(manifest)
	os.WriteFile(manifestPath, raw, 0o644)
	s.git(clone, "add", "-A")
	s.git(clone, "commit", "-q", "-m", "foreign")
	s.git(clone, "push", "-q", "origin", "HEAD:main")
	s.save("linux", "area/one", "linux project", "project")
	result := s.ok("linux", "sync")
	if p := result["personal"].(m); result["synced"] != true || p["synced"] != false || !strings.Contains(p["error"].(string), "foreign records") {
		t.Fatalf("sync: %v", result) // the project still synced and pushed
	}
	if s.bodies("linux", "personal") != "" {
		t.Fatal("imported") // nothing, not even the good chunk
	}
	s.ok("mac", "sync")
	if !strings.Contains(s.bodies("mac", "project"), "linux project") ||
		!strings.Contains(str2(s.ok("linux", "recall")["sync_warning"]), "personal memory sync failed") {
		t.Fatal("after")
	}
}

func rebasing(clone string) bool {
	return exists(filepath.Join(clone, ".git/rebase-merge")) || exists(filepath.Join(clone, ".git/rebase-apply"))
}

// test_a_stale_rebase_is_aborted_before_pulling
func TestAStaleRebaseIsAbortedBeforePulling(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "one", "project")
	if s.ok("mac", "sync")["synced"] != true {
		t.Fatal("sync")
	}
	s.ok("linux", "sync")
	s.ok("mac", "sync")
	for _, pair := range [][2]string{{"mac", "a\n"}, {"linux", "b\n"}} {
		clone := filepath.Join(s.machines[pair[0]].root, "sync")
		write(t, filepath.Join(clone, "stray.txt"), pair[1])
		s.git(clone, "add", "stray.txt")
		s.git(clone, "commit", "-q", "-m", pair[0])
	}
	s.git(filepath.Join(s.machines["mac"].root, "sync"), "push", "-q", "origin", "HEAD:main")
	clone := filepath.Join(s.machines["linux"].root, "sync")
	pull := exec.Command("git", "-C", clone, "pull", "--rebase", "-q", "origin", "main")
	pull.Env = s.gitEnv()
	pull.Run() // stops mid-rebase, as a timeout would leave it
	if !rebasing(clone) {
		t.Fatal("no rebase in progress")
	}
	if result := s.ok("linux", "sync"); result["recovered"] != "aborted a stale rebase" || rebasing(clone) {
		t.Fatalf("sync: %v", result)
	}
}
