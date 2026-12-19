package memory

// Not a ported Python test (PR #317 review, finding 3): an exception the Python raises inside sync's and rekey's
// `except Exception` blocks (a *PyError panic here) is handled as theirs: sync records it in sync-state, rekey wraps
// it in its "Rekey failed" message, and neither leaves its lock held.

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// guarded runs fn, turning a panic into a test failure value instead of a crash of the test binary.
func guarded(fn func() (object, error)) (value object, err error, panicked any) {
	defer func() { panicked = recover() }()
	value, err = fn()
	return value, err, nil
}

// free reports whether the lock file at path can be taken now (no open file in this process still holds it).
func free(t *testing.T, path string) bool {
	t.Helper()
	file, err := lockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	ok, err := tryLock(file, 0, 0)
	return err == nil && ok
}

func TestASyncExceptionIsRecordedAndReleasesTheSyncLock(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.save("mac", "area/one", "from the mac", "project")
	s.ok("mac", "sync")
	s.save("linux", "area/two", "from linux", "project")
	root := s.machines["linux"].root
	a := s.appOf("linux")
	raced := false
	a.seams.syncGit = func(clone string, args ...string) (result, error) {
		if args[0] == "push" && !raced { // mac pushes between linux's pull and push: linux's rebase conflicts
			raced = true
			s.save("mac", "area/three", "mac again", "project")
			s.ok("mac", "sync")
		}
		if len(args) == 2 && args[0] == "show" && strings.HasPrefix(args[1], ":3:") {
			return result{stdout: "[]\n"}, nil // a manifest version that is no JSON object: AttributeError
		}
		return a.realSyncGit(clone, args...)
	}
	store := originStore(root, "github.com/acme/app")
	_, err, panicked := guarded(func() (object, error) { return a.sync(root, s.repoOf("linux"), store) })
	if panicked != nil || err == nil || kindOf(err) != "AttributeError" {
		t.Fatalf("the exception should come back as an error: %v / %v", panicked, err)
	}
	for _, origin := range []string{"github.com/acme/app", PersonalSync} {
		state, _ := readSyncState(root, origin)
		if get(state, "error") != "AttributeError; details suppressed" {
			t.Fatalf("%s: the failure was not recorded: %v", origin, dumps(state))
		}
	}
	if !free(t, filepath.Join(root, "sync.lock")) {
		t.Fatal("the sync lock is still held")
	}
}

func TestARekeyExceptionIsWrappedAndReleasesTheLock(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	root := s.machines["mac"].root
	s.coreSave("mac", "github.com/acme/app", "area/one", "one")
	a := s.appOf("mac")
	a.seams.runCore = func(root string, store *Store, args []string, lock *os.File, cwd string, unknownOK bool) (string, bool, error) {
		out, ok, err := a.realRunCore(root, store, args, lock, cwd, unknownOK)
		if err == nil && args[0] == "export" && filepath.Base(args[1]) == "after.json" {
			payload, _ := readJSON(args[1])
			for _, row := range observations(payload.(object)) {
				row.Set("revision_count", []any{1}) // int([1]): TypeError
			}
			if err := atomicJSON(args[1], payload); err != nil {
				t.Fatal(err)
			}
		}
		return out, ok, err
	}
	args := &arguments{command: "rekey", from: "github.com/acme/app", to: "github.com/acme/renamed", confirm: true}
	_, err, panicked := guarded(func() (object, error) { return a.rekeyCommand(args, root, nil) })
	want := "Rekey failed (TypeError; details suppressed); the --from store is unchanged, nothing was promoted to --to"
	if panicked != nil || err == nil || !isValueError(err) || err.Error() != want {
		t.Fatalf("the exception should be wrapped: %v / %v", panicked, err)
	}
	if !free(t, filepath.Join(root, "operation.lock")) {
		t.Fatal("the operation lock is still held")
	}
	if exists(originStore(root, "github.com/acme/renamed").Dir) {
		t.Fatal("a store was promoted")
	}
}

// PR #317 review, finding 5: a flock interrupted by a signal is retried (Python's fcntl.flock retries EINTR, PEP 475),
// not reported as a failure to lock.
func TestAnInterruptedFlockIsRetried(t *testing.T) {
	file, err := lockFile(filepath.Join(newKit(t).base, "operation.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	calls := 0
	t.Cleanup(func() { flock = syscall.Flock })
	flock = func(fd, how int) error {
		calls++
		if calls == 1 {
			return syscall.EINTR
		}
		return syscall.Flock(fd, how)
	}
	if ok, err := tryLock(file, 0, 0); !ok || err != nil || calls != 2 {
		t.Fatalf("tryLock after EINTR: %v %v (%d calls)", ok, err, calls)
	}
}
