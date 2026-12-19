package memory

// tools/engram/tests/test_engram_sync.py (SyncTests), part 4: syncs after a rekey, interrupted promotions,
// background syncs and the sync lock.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (s *syncKit) checkout(name, origin string) string {
	s.t.Helper()
	path := filepath.Join(s.base, "mac", name)
	os.MkdirAll(path, 0o755)
	s.git(path, "init", "-q")
	if origin != "" {
		s.git(path, "remote", "add", "origin", origin)
	}
	return path
}

func (s *syncKit) pushes() int {
	s.t.Helper()
	return len(strings.Split(strings.TrimSpace(s.git(s.remote, "log", "--oneline", "main", "--",
		"projects/github.com/acme/renamed")), "\n"))
}

func (s *syncKit) remotePushed() bool {
	for _, file := range s.remoteFiles() {
		if strings.HasPrefix(file, "projects/github.com/acme/renamed/") {
			return true
		}
	}
	return false
}

func rekeyArgs() *arguments {
	return &arguments{command: "rekey", from: syncOrigin, to: renamed, confirm: true}
}

// test_a_failed_sync_after_rekey_says_push_first_and_a_rerun_retries_it
func TestAFailedSyncAfterRekeySaysPushFirstAndARerunRetriesIt(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	s.setupSync("mac")
	root := s.machines["mac"].root
	s.save("mac", "area/one", "first", "project")
	if s.ok("mac", "sync")["synced"] != true {
		t.Fatal("sync")
	}
	rekey := []string{"rekey", "--from", syncOrigin, "--to", renamed, "--confirm"}
	// A sync that records nothing (another sync held its lock) still leaves the push pending.
	a := s.appOf("mac")
	busy := newObject("synced", false, "reason", "another sync is still running")
	a.seams.sync = func(string, *Repo, *Store) (object, error) { return busy, nil }
	result, err := a.rekeyCommand(rekeyArgs(), root, nil)
	if err != nil || get(result, "rekeyed") != true || get(result, "incomplete") != "sync" || get(result, "sync") != busy ||
		!strings.Contains(str(get(result, "next")), "local to this machine only") {
		t.Fatalf("busy: %s %v", dumps(result), err)
	}
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); pending == nil {
		t.Fatal("no pending push")
	}
	// Offline: the rerun retries the sync of --to and fails again, exit 2.
	gone := filepath.Join(s.base, "gone.git")
	os.Rename(s.remote, gone)
	done := s.runEnv(s.envOf("mac"), s.machines["mac"].repo, "", rekey...)
	var offline m
	json.Unmarshal([]byte(done.stdout), &offline)
	if done.code != 2 || offline["rekeyed"] != false || offline["to_copy"] != 0.0 || offline["incomplete"] != "sync" ||
		offline["sync"].(m)["synced"] != false ||
		!contains(offline["next"].(string), "rekey --from github.com/acme/app --to github.com/acme/renamed --confirm",
			"push it before switching other machines") {
		t.Fatalf("offline: %d %v", done.code, offline)
	}
	os.Rename(gone, s.remote)
	if s.remotePushed() {
		t.Fatal("pushed while offline")
	}
	retried := s.ok("mac", rekey...)
	if _, incomplete := retried["incomplete"]; retried["sync"].(m)["synced"] != true || retried["rekeyed"] != false || incomplete ||
		!strings.Contains(retried["next"].(string), "git remote set-url origin") || !s.remotePushed() {
		t.Fatalf("retried: %v", retried)
	}
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); pending != nil {
		t.Fatal("still pending")
	}
	again := s.ok("mac", rekey...)
	if _, synced := again["sync"]; synced || !strings.Contains(again["reason"].(string), "already rekeyed") {
		t.Fatalf("again: %v", again)
	}
}

// test_an_interrupted_or_overtaken_post_rekey_sync_never_reads_as_pushed
func TestAnInterruptedOrOvertakenPostRekeySyncNeverReadsAsPushed(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	s.setupSync("mac")
	root := s.machines["mac"].root
	s.save("mac", "area/one", "first", "project")
	rekey := []string{"rekey", "--from", syncOrigin, "--to", renamed, "--confirm"}
	if s.ok("mac", rekey...)["sync"].(m)["synced"] != true {
		t.Fatal("first rekey")
	}
	a := s.appOf("mac")
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); pending != nil {
		t.Fatal("pending after a pushed rekey")
	}
	// Interrupted during the post-rekey sync: the pending push was recorded with the promotion.
	s.coreSave("mac", "github.com/acme/app", "area/two", "second")
	a.seams.sync = func(string, *Repo, *Store) (object, error) { panic("interrupted") }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("not interrupted")
			}
		}()
		a.rekeyCommand(rekeyArgs(), root, nil)
	}()
	state, _ := readSyncState(root, "github.com/acme/renamed")
	if !syncOK(state) {
		t.Fatal("the earlier good sync")
	}
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); pending == nil {
		t.Fatal("no pending push")
	}
	warning, _ := s.appOf("mac").syncWarning(root, s.appRepo(s.checkout("renamed", renamed)))
	if !strings.Contains(warning, "not pushed yet") {
		t.Fatalf("warning %q", warning)
	}
	before := s.pushes()
	retried := s.ok("mac", rekey...)
	if _, incomplete := retried["incomplete"]; retried["sync"].(m)["synced"] != true || retried["rekeyed"] != false || incomplete ||
		s.pushes() != before+1 {
		t.Fatalf("retried: %v", retried)
	}
	// An older sync of --to that exported before the rekey and pushes after it writes a good sync state; the push
	// stays pending.
	s.coreSave("mac", "github.com/acme/renamed", "area/local", "saved under --to")
	s.coreSave("mac", "github.com/acme/app", "area/three", "third")
	outer := s.appOf("mac")
	var inner object
	outer.seams.syncGit = func(clone string, args ...string) (result, error) {
		if args[0] == "push" && inner == nil {
			nested := s.appOf("mac")
			nested.seams.syncLockWait = 300 * time.Millisecond
			var err error
			if inner, err = nested.rekeyCommand(rekeyArgs(), root, nil); err != nil {
				t.Fatal(err)
			}
		}
		return outer.realSyncGit(clone, args...)
	}
	stale, err := outer.sync(root, &Repo{}, originStore(root, "github.com/acme/renamed"))
	if err != nil || get(inner, "rekeyed") != true || get(inner, "incomplete") != "sync" ||
		!strings.Contains(str(get(get(inner, "sync").(object), "reason")), "another sync is still running") || get(stale, "synced") != true {
		t.Fatalf("overtaken: %s / %s %v", dumps(inner), dumps(stale), err)
	}
	state, _ = readSyncState(root, "github.com/acme/renamed")
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); !syncOK(state) || pending == nil {
		t.Fatal("the push should stay pending")
	}
	before = s.pushes()
	retried = s.ok("mac", rekey...)
	if retried["sync"].(m)["synced"] != true || retried["rekeyed"] != false || retried["sync"].(m)["exported"] != true || s.pushes() != before+1 {
		t.Fatalf("retried: %v", retried)
	}
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); pending != nil ||
		!strings.Contains(s.ok("mac", rekey...)["reason"].(string), "already rekeyed") {
		t.Fatal("after the retry")
	}
	// A corrupt sync.json after the promotion: the copy's outcome is kept, incomplete, exit 2.
	s.coreSave("mac", "github.com/acme/app", "area/four", "fourth")
	write(t, filepath.Join(root, "sync.json"), `{"format": 1, "remote": "not a url"}`)
	run := s.runEnv(s.envOf("mac"), s.machines["mac"].repo, "", rekey...)
	var done m
	json.Unmarshal([]byte(run.stdout), &done)
	if run.code != 2 || done["rekeyed"] != true || !backupPattern.MatchString(str2(done["backup_id"])) || done["incomplete"] != "sync" ||
		!strings.Contains(done["sync"].(m)["error"].(string), "sync.json") {
		t.Fatalf("corrupt sync.json: %d %v", run.code, done)
	}
	if pending, _ := a.rekeyPending(root, "github.com/acme/renamed"); pending == nil {
		t.Fatal("not pending")
	}
}

func (s *syncKit) appRepo(dir string) *Repo {
	s.t.Helper()
	repo, err := s.appOf("mac").repository(dir, false)
	if err != nil {
		s.t.Fatal(err)
	}
	return repo
}

// test_promotion_rolls_back_on_ctrl_c_between_its_renames: Go has no KeyboardInterrupt to catch (an interrupt ends
// the process; the next rekey recovers, test_a_failed_or_partial_import_never_leaves_the_target_half_written); a
// failure of the second rename is rolled back the same way.
func TestPromotionRollsBackOnAFailureBetweenItsRenames(t *testing.T) {
	base := gokitTemp(t)
	info, stage := &Store{Dir: filepath.Join(base, "target")}, &Store{Dir: filepath.Join(base, "stage")}
	workspace := filepath.Join(base, "workspace")
	write(t, filepath.Join(info.Dir, "data/engram.db"), "old")
	write(t, filepath.Join(stage.Dir, "data/engram.db"), "new")
	os.Mkdir(workspace, 0o700)
	a := newApp(Deps{Environ: []string{}})
	calls := 0
	a.seams.rename = func(source, target string) error {
		calls++
		if calls == 2 { // the staged data moving in
			return errors.New("interrupted")
		}
		return os.Rename(source, target)
	}
	if err := a.promote(stage, info, true, workspace); err == nil {
		t.Fatal("the promotion succeeded")
	}
	if data, _ := os.ReadFile(filepath.Join(info.Dir, "data/engram.db")); string(data) != "old" || exists(filepath.Join(info.Dir, "data.replaced")) {
		t.Fatalf("not rolled back: %q", data)
	}
}

// test_an_interrupted_promotion_is_refused_by_every_command_until_rekey_recovers_it
func TestAnInterruptedPromotionIsRefusedByEveryCommandUntilRekeyRecoversIt(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	s.setupSync("mac")
	root := s.machines["mac"].root
	s.save("mac", "area/one", "first", "project")
	if s.ok("mac", "rekey", "--from", syncOrigin, "--to", renamed, "--confirm")["sync"].(m)["synced"] != true {
		t.Fatal("rekey")
	}
	moved := s.checkout("renamed", renamed)
	fresh, old := originStore(root, "github.com/acme/renamed"), originStore(root, "github.com/acme/app")
	target := tail(s.rows("mac", "github.com/acme/renamed"))
	os.Rename(filepath.Join(fresh.Dir, "data"), filepath.Join(fresh.Dir, "data.replaced"))
	for _, args := range [][]string{{"recall"}, {"save", "--title", "t", "--topic", "area/t", "--evidence", "test", "--type",
		"decision", "--confirm"}, {"sync"}, {"search", "first"}, {"doctor", "--json"}} {
		stdin := ""
		if args[0] == "save" {
			stdin = "body"
		}
		if message := errorOf(s.at("mac", moved, false, stdin, args...)); !strings.Contains(message, "interrupted rekey left this store's notes in data.replaced/") ||
			exists(filepath.Join(fresh.Dir, "data")) {
			t.Fatalf("%v: %q", args, message)
		}
	}
	// A rekey from that store as --from puts its notes back first.
	os.Rename(filepath.Join(old.Dir, "data"), filepath.Join(old.Dir, "data.replaced"))
	plan := s.ok("mac", "rekey", "--from", renamed, "--to", "github.com/acme/third")
	if plan["dry_run"] != true || plan["rows"] != 1.0 || !exists(filepath.Join(fresh.Dir, "data/engram.db")) ||
		exists(filepath.Join(fresh.Dir, "data.replaced")) || tail(s.rows("mac", "github.com/acme/renamed")) != target {
		t.Fatalf("plan: %v", plan)
	}
	// As --to (the original store, set aside too): the rekey's own dry run recovers it.
	if !strings.Contains(errorOf(s.cli("mac", false, "", "recall")), "interrupted rekey") {
		t.Fatal("recall")
	}
	s.ok("mac", "rekey", "--from", renamed, "--to", syncOrigin)
	if s.bodies("mac", "project") != "first" {
		t.Fatal("bodies")
	}
	s.at("mac", moved, true, "", "recall")
	// As --to with --from absent or mistyped: --to is put back before --from is looked up.
	os.Rename(filepath.Join(old.Dir, "data"), filepath.Join(old.Dir, "data.replaced"))
	plan = s.ok("mac", "rekey", "--from", "github.com/acme/typo", "--to", syncOrigin)
	if !strings.Contains(plan["reason"].(string), "no store for --from") || !strings.Contains(plan["recovered"].(string), "put back the notes") ||
		s.bodies("mac", "project") != "first" {
		t.Fatalf("typo: %v", plan)
	}
	// Both data/ and data.replaced/: every command says to compare by hand, and rekey refuses to choose.
	os.Mkdir(filepath.Join(old.Dir, "data.replaced"), 0o700)
	if !strings.Contains(errorOf(s.cli("mac", false, "", "recall")), "beside data/ in this store") ||
		!strings.Contains(errorOf(s.cli("mac", false, "", "rekey", "--from", renamed, "--to", syncOrigin)), "compare them with its backups by hand") {
		t.Fatal("both")
	}
	os.Remove(filepath.Join(old.Dir, "data.replaced"))
}

// spawns records the background sync starts of a.
func spawns(a *app) *[]*exec.Cmd {
	var started []*exec.Cmd
	a.seams.spawn = func(command *exec.Cmd) { started = append(started, command) }
	return &started
}

func throttled(t *testing.T, root string) string {
	entries, _ := os.ReadDir(filepath.Join(root, "sync-throttle"))
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// test_recall_and_save_start_a_background_sync_at_most_once_a_minute_per_project
func TestRecallAndSaveStartABackgroundSyncAtMostOnceAMinutePerProject(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	root, app := s.machines["mac"].root, s.machines["mac"].repo
	other := s.checkout("other", "git@github.com:acme/other.git")
	local, scratch := s.checkout("local", ""), s.checkout("scratch", "")
	// The start runs the executable with its first arguments (loomem's --as=loomem, #334), then `sync --background`.
	a := newApp(Deps{Environ: gokitWithout(s.envOf("mac"), "PI_ENGRAM_SYNC"), Executable: "/fixture/loomem",
		ExecutableArgs: []string{"--as=loomem"}})
	started := spawns(a)
	start := func(cwd string) {
		repo, _ := a.repository(cwd, false)
		a.startBackgroundSync(root, cwd, repo)
	}
	start(app)
	if len(*started) != 0 {
		t.Fatal("not configured")
	}
	atomicJSON(filepath.Join(root, "sync.json"), newObject("format", 1, "remote", "file:///x"))
	write(t, filepath.Join(root, "sync-started"), "") // the former machine-wide stamp holds nothing back
	start(app)
	start(app)
	if len(*started) != 1 || exists(filepath.Join(root, "sync-started")) {
		t.Fatalf("%d starts", len(*started))
	}
	last := (*started)[0]
	if strings.Join(last.Args, " ") != "/fixture/loomem --as=loomem sync --background" || last.Dir != app ||
		!last.SysProcAttr.Setsid {
		t.Fatalf("start: %v in %s", last.Args, last.Dir)
	}
	start(other)
	start(other)
	if len(*started) != 2 || (*started)[1].Dir != other {
		t.Fatal("another project")
	}
	start(local)
	start(scratch)
	if len(*started) != 3 || throttled(t, root) != "github.com_acme_app.stamp,github.com_acme_other.stamp,personal.stamp" {
		t.Fatalf("local: %d %s", len(*started), throttled(t, root))
	}
	old := time.Now().Add(-120 * time.Second)
	os.Chtimes(throttlePath(root, "github.com/acme/app"), old, old)
	start(app)
	if len(*started) != 4 {
		t.Fatal("an old stamp")
	}
	a.environ = s.envOf("mac") // PI_ENGRAM_SYNC=manual
	os.RemoveAll(filepath.Join(root, "sync-throttle"))
	for _, cwd := range []string{app, other, local} {
		start(cwd)
	}
	if len(*started) != 4 {
		t.Fatal("manual")
	}
}

func gokitWithout(env []string, key string) []string {
	var out []string
	for _, entry := range env {
		if !strings.HasPrefix(entry, key+"=") {
			out = append(out, entry)
		}
	}
	return out
}

// test_a_busy_sync_lock_waits_then_leaves_the_retry_to_the_next_trigger
func TestABusySyncLockWaitsThenLeavesTheRetryToTheNextTrigger(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	s.setupSync("mac")
	root, app := s.machines["mac"].root, s.machines["mac"].repo
	repo := s.repoOf("mac")
	s.save("mac", "area/one", "one", "project")
	holder, err := os.OpenFile(filepath.Join(root, "sync.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	a := newApp(Deps{Environ: gokitWithout(s.envOf("mac"), "PI_ENGRAM_SYNC"), Executable: "/fixture/loomem"})
	a.seams.syncLockWait = 300 * time.Millisecond
	started := spawns(a)
	a.startBackgroundSync(root, app, repo)
	otherDir := s.checkout("other", "git@github.com:acme/other.git")
	otherRepo, _ := a.repository(otherDir, false)
	a.startBackgroundSync(root, otherDir, otherRepo)
	if len(*started) != 2 {
		t.Fatalf("%d starts", len(*started))
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	begun := time.Now()
	result, err := a.sync(root, repo, nil)
	if err != nil || time.Since(begun) < 300*time.Millisecond || get(result, "synced") != false ||
		!strings.Contains(str(get(result, "reason")), "another sync is still running") {
		t.Fatalf("busy: %s %v", dumps(result), err)
	}
	if exists(throttlePath(root, "github.com/acme/app")) || !exists(throttlePath(root, "github.com/acme/other")) {
		t.Fatal("stamps")
	}
	if state, _ := readSyncState(root, "github.com/acme/app"); state != nil {
		t.Fatal("a state was written")
	}
	a.startBackgroundSync(root, app, repo) // the next trigger retries at once
	if len(*started) != 3 {
		t.Fatal("no retry")
	}
	time.AfterFunc(200*time.Millisecond, func() { syscall.Flock(int(holder.Fd()), syscall.LOCK_UN) })
	a.seams.syncLockWait = 10 * time.Second
	result, err = a.sync(root, repo, nil)
	if err != nil || get(result, "synced") != true || get(result, "exported") != true || !exists(throttlePath(root, "github.com/acme/app")) {
		t.Fatalf("released: %s %v", dumps(result), err)
	}
}

// test_a_sync_inside_a_lane_pushes_like_any_other
func TestASyncInsideALanePushesLikeAnyOther(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	root, clone := s.machines["mac"].root, filepath.Join(s.machines["mac"].root, "sync")
	s.save("mac", "area/one", "before the lane", "project")
	if s.ok("mac", "sync")["synced"] != true {
		t.Fatal("sync")
	}
	pushed := strings.TrimSpace(s.git(s.remote, "rev-parse", "main"))
	lane := s.with("PI_ENGRAM_HOME="+root, "LOOMATIC_LANE=lane-x")
	repo := s.machines["mac"].repo
	for _, args := range [][2]string{{"area/two", "inside the lane"}} {
		s.invokeEnv(lane, repo, args[1], true, "save", "--title", args[0], "--topic", args[0], "--evidence", "test", "--type",
			"decision", "--scope", "project", "--confirm")
	}
	s.invokeEnv(lane, repo, "personal inside the lane", true, "save", "--title", "tools/shell", "--topic", "tools/shell",
		"--evidence", "test", "--type", "decision", "--scope", "personal", "--confirm")
	result := s.invokeEnv(lane, repo, "", true, "sync")
	if result["synced"] != true || result["exported"] != true || result["personal"].(m)["synced"] != true ||
		result["pull"] != "ok" || result["push"] != "ok" {
		t.Fatalf("lane sync: %v", result)
	}
	if strings.TrimSpace(s.git(s.remote, "rev-parse", "main")) == pushed ||
		strings.TrimSpace(s.git(clone, "rev-list", "--count", "origin/main..HEAD")) != "0" {
		t.Fatal("not pushed")
	}
	for _, origin := range []string{"github.com/acme/app", "personal"} {
		if state, _ := readSyncState(root, origin); !syncPushed(state) {
			t.Fatalf("%s not pushed", origin)
		}
	}
	s.ok("linux", "sync")
	if s.bodies("linux", "project") != set("before the lane", "inside the lane") || s.bodies("linux", "personal") != "personal inside the lane" {
		t.Fatal("linux")
	}
	older := newObject("pull", "ok", "push", "deferred (lane)")
	if !syncOK(older) || syncPushed(older) {
		t.Fatal("an older lane state")
	}
}
