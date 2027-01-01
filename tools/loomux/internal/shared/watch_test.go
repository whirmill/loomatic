package shared

// test_mux_shared_foundations.py, the file watcher: every mode the platform has (the stat poll everywhere, kqueue on
// macOS and the BSDs, inotify on Linux).

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/whirmill/loomatic/tests/gokit"
)

// nativeMode is the native watch this platform must have ("" for none: the stat poll only).
func nativeMode() string {
	switch {
	case runtime.GOOS == "linux":
		return "inotify"
	case runtime.GOOS == "darwin" || runtime.GOOS == "dragonfly" || strings.HasSuffix(runtime.GOOS, "bsd"):
		return "kqueue"
	}
	return ""
}

// watchModes is every mode the platform has; newWatcher fails a test when the native one does not open.
func watchModes() []string {
	if native := nativeMode(); native != "" {
		return []string{"poll", native}
	}
	return []string{"poll"}
}

var wakeBound = map[string]time.Duration{"kqueue": 800 * time.Millisecond, "inotify": 800 * time.Millisecond,
	"poll": 1200 * time.Millisecond}

// aloneEnv names the test a copy of this test binary runs alone (runsAlone).
const aloneEnv = "SHARED_TEST_ALONE"

// aloneLimit bounds a copy's run (runsAlone), aloneMargin is left of the test's own deadline for its report.
const (
	aloneLimit  = 5 * time.Minute
	aloneMargin = 4 * time.Second
)

// runsAlone runs the calling top-level test alone in a new copy of this test binary: there it returns true, so that
// the test goes on; here it waits for that copy, fails with its output unless the copy ran the test and the test
// passed, and returns false, so that the test returns. A descriptor count (openDescriptors) is exact only where
// nothing else runs: in the package's process, what an earlier test left (a goroutine, a child's pipe, a file a
// finalizer closes later) can open or close a descriptor between two counts. (The macOS miscount of #425 was not
// that but the listing's: openDescriptorSet.)
func runsAlone(t *testing.T) bool {
	t.Helper()
	if strings.Contains(t.Name(), "/") { // -test.run splits on "/": a subtest's pattern would match its siblings
		t.Fatalf("%s: runsAlone runs top-level tests only", t.Name())
	}
	if alone := os.Getenv(aloneEnv); alone == t.Name() {
		return true
	} else if alone != "" { // a copy started for another test: never one more copy
		t.Fatalf("%s in the copy started for %s alone", t.Name(), alone)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The copy is bounded: its own -test.timeout (so a hang prints the copy's stacks), within this test's deadline,
	// and killed a little later if it still runs, never left behind.
	limit := aloneLimit
	if deadline, ok := t.Deadline(); ok && time.Until(deadline)-aloneMargin < limit {
		limit = time.Until(deadline) - aloneMargin
	}
	if limit <= 0 {
		t.Fatalf("%s: no time left to run it alone", t.Name())
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit+aloneMargin/2)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v",
		"-test.timeout="+limit.String())
	child.WaitDelay = time.Second
	child.Env = gokit.Env(t, aloneEnv+"="+t.Name())
	out, err := child.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" (") {
		t.Fatalf("%s alone in a new process: %v\n%s", t.Name(), err, out)
	}
	return false
}

// openDescriptorSet is this process's open descriptors, by number; only a test that runsAlone may list them. It
// lists /dev/fd by name only, closes the listing, then keeps each number fcntl still finds open. Not os.ReadDir: on
// macOS it lstats each /dev/fd/N (the entries have no type) and, since Go 1.27, skips the ones answering EBADF, which
// devfs answers for a kqueue (go.dev/issue/80143, os/dir_darwin.go); the runtime's and the watch's kqueues went
// uncounted, a watch of one kqueue, one directory and one file counted 2 (#425). The fcntl pass leaves out the
// listing's own descriptors (darwin's fdopendir works on a duplicate), which are closed by then.
func openDescriptorSet(t *testing.T) map[int]bool {
	t.Helper()
	if os.Getenv(aloneEnv) != t.Name() {
		t.Fatalf("%s counts descriptors where other tests ran: start it with `if !runsAlone(t) { return }`", t.Name())
	}
	listing, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, err := listing.Readdirnames(-1)
	listing.Close()
	if err != nil {
		t.Fatal(err)
	}
	open := map[int]bool{}
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd < 0 {
			t.Fatalf("/dev/fd lists %q", name)
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			open[fd] = true
		} else if !errors.Is(err, unix.EBADF) {
			t.Fatalf("descriptor %d: %v", fd, err)
		}
	}
	return open
}

// openDescriptors counts this process's open descriptors (openDescriptorSet).
func openDescriptors(t *testing.T) int {
	t.Helper()
	return len(openDescriptorSet(t))
}

// withDescriptors is open plus the descriptors added; nil when one of them is already in open or repeated.
func withDescriptors(open map[int]bool, added ...int) map[int]bool {
	all := maps.Clone(open)
	for _, fd := range added {
		if all[fd] {
			return nil
		}
		all[fd] = true
	}
	return all
}

func newWatcher(t *testing.T, paths []string, mode string) *FileWatcher {
	watch := NewFileWatcher(paths, mode == "poll")
	if watch.Mode() != mode {
		t.Fatalf("mode %s, want %s", watch.Mode(), mode)
	}
	t.Cleanup(watch.Close)
	return watch
}

// wakesOn is what Next answered and how long it took, for change made 0.1 s into the wait from another goroutine.
func wakesOn(watch *FileWatcher, change func(), timeout float64) (WatchResult, time.Duration) {
	go func() {
		time.Sleep(100 * time.Millisecond)
		change()
	}()
	began := time.Now()
	woke := watch.Next(timeout)
	return woke, time.Since(began)
}

func settle(t *testing.T, watch *FileWatcher) {
	for range 20 {
		if watch.Next(0.2) != WatchChanged {
			return
		}
	}
	t.Fatal("the watcher kept waking with no change")
}

func replaceText(path, text string) {
	scratch := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".scratch")
	os.WriteFile(scratch, []byte(text), 0o644)
	os.Rename(scratch, path)
}

func appendText(path, text string) {
	file, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	file.WriteString(text)
	file.Close()
}

func wakes(t *testing.T, mode, label string, watch *FileWatcher, change func()) {
	t.Helper()
	woke, elapsed := wakesOn(watch, change, 5)
	if woke != WatchChanged {
		t.Fatalf("%s: %v", label, woke)
	}
	if elapsed >= wakeBound[mode] {
		t.Fatalf("%s: %s woke in %s", label, mode, elapsed)
	}
}

// test_the_watcher_wakes_when_a_missing_file_is_created
func TestTheWatcherWakesWhenAMissingFileIsCreated(t *testing.T) {
	for _, mode := range watchModes() {
		target := filepath.Join(t.TempDir(), "later.json")
		watch := newWatcher(t, []string{target}, mode)
		wakes(t, mode, "create", watch, func() { os.WriteFile(target, []byte("{}"), 0o644) })
	}
}

// test_the_watcher_wakes_on_an_append_which_its_directory_never_sees
func TestTheWatcherWakesOnAnAppendWhichItsDirectoryNeverSees(t *testing.T) {
	for _, mode := range watchModes() {
		target := filepath.Join(t.TempDir(), "job.log")
		os.WriteFile(target, []byte("first line\n"), 0o644)
		watch := newWatcher(t, []string{target}, mode)
		wakes(t, mode, "append", watch, func() { appendText(target, "second line\n") })
	}
}

// A write in place (the file kept, its content rewritten at the same size) and a touch (only its times change) wake
// the watcher.
func TestTheWatcherWakesOnAWriteInPlaceAndOnATouch(t *testing.T) {
	for _, mode := range watchModes() {
		target := filepath.Join(t.TempDir(), "state.json")
		os.WriteFile(target, []byte(`{"v": 1}`), 0o644)
		watch := newWatcher(t, []string{target}, mode)
		wakes(t, mode, "write", watch, func() {
			file, _ := os.OpenFile(target, os.O_WRONLY, 0)
			file.WriteString(`{"v": 2}`)
			file.Close()
		})
		settle(t, watch)
		wakes(t, mode, "touch", watch, func() {
			later := time.Now().Add(time.Hour)
			os.Chtimes(target, later, later)
		})
	}
}

// test_the_watcher_wakes_on_an_atomic_replace_and_follows_the_new_file
func TestTheWatcherWakesOnAnAtomicReplaceAndFollowsTheNewFile(t *testing.T) {
	for _, mode := range watchModes() {
		target := filepath.Join(t.TempDir(), "record.json")
		os.WriteFile(target, []byte(`{"state": "running"}`+"\n"), 0o644)
		watch := newWatcher(t, []string{target}, mode)
		wakes(t, mode, "replace", watch, func() { replaceText(target, `{"state": "done"}`+"\n") })
		settle(t, watch)
		wakes(t, mode, "append to the replacement", watch, func() { appendText(target, "more\n") })
	}
}

// A file renamed in from another directory (the target's directory sees only its arrival) wakes the watcher.
func TestTheWatcherWakesOnAFileMovedInFromAnotherDirectory(t *testing.T) {
	for _, mode := range watchModes() {
		base := t.TempDir()
		elsewhere, records := filepath.Join(base, "elsewhere"), filepath.Join(base, "records")
		os.Mkdir(elsewhere, 0o755)
		os.Mkdir(records, 0o755)
		target := filepath.Join(records, "job.json")
		os.WriteFile(target, []byte(`{"state": "running"}`), 0o644)
		watch := newWatcher(t, []string{target}, mode)
		staged := filepath.Join(elsewhere, "job.json")
		os.WriteFile(staged, []byte(`{"state": "done"}`), 0o644)
		settle(t, watch)
		wakes(t, mode, "moved in", watch, func() { os.Rename(staged, target) })
	}
}

// test_the_watcher_watches_paths_across_several_directories
func TestTheWatcherWatchesPathsAcrossSeveralDirectories(t *testing.T) {
	for _, mode := range watchModes() {
		base := t.TempDir()
		var dirs []string
		for _, name := range []string{"a", "b", "c"} {
			dirs = append(dirs, filepath.Join(base, name))
			os.Mkdir(dirs[len(dirs)-1], 0o755)
		}
		existing := filepath.Join(dirs[0], "one.json")
		os.WriteFile(existing, []byte("{}"), 0o644)
		missing := filepath.Join(dirs[1], "two.json")
		appended := filepath.Join(dirs[2], "three.log")
		os.WriteFile(appended, nil, 0o644)
		watch := newWatcher(t, []string{existing, missing, appended}, mode)
		for _, step := range []struct {
			label  string
			change func()
		}{{"create in b", func() { os.WriteFile(missing, []byte("{}"), 0o644) }},
			{"replace in a", func() { replaceText(existing, `{"v": 2}`) }},
			{"append in c", func() { appendText(appended, "line\n") }}} {
			settle(t, watch)
			wakes(t, mode, step.label, watch, step.change)
		}
		settle(t, watch)
		woke, _ := wakesOn(watch, func() { os.WriteFile(filepath.Join(dirs[0], "other.json"), []byte("{}"), 0o644) },
			0.6)
		if woke != WatchTimeout {
			t.Fatalf("%s: a file the watcher does not name woke it", mode)
		}
	}
}

// test_the_watcher_times_out_without_a_change_and_answers_none_once_closed
func TestTheWatcherTimesOutWithoutAChangeAndAnswersNoneOnceClosed(t *testing.T) {
	for _, mode := range watchModes() {
		target := filepath.Join(t.TempDir(), "quiet.json")
		os.WriteFile(target, []byte("{}"), 0o644)
		watch := newWatcher(t, []string{target}, mode)
		began := time.Now()
		if watch.Next(0.3) != WatchTimeout || time.Since(began) < 250*time.Millisecond {
			t.Fatal(mode, "no timeout")
		}
		watch.Close()
		if watch.Next(0.1) != WatchBroken {
			t.Fatal(mode, "a closed watcher answered")
		}
	}
}

// test_the_watcher_wakes_when_its_file_is_removed_and_again_when_it_is_recreated
func TestTheWatcherWakesWhenItsFileIsRemovedAndAgainWhenItIsRecreated(t *testing.T) {
	for _, mode := range watchModes() {
		target := filepath.Join(t.TempDir(), "job.json")
		os.WriteFile(target, []byte("{}"), 0o644)
		watch := newWatcher(t, []string{target}, mode)
		for _, step := range []struct {
			label  string
			change func()
		}{{"unlink", func() { os.Remove(target) }},
			{"recreate", func() { os.WriteFile(target, []byte(`{"v": 2}`), 0o644) }},
			{"append to the recreated file", func() { appendText(target, "more\n") }}} {
			settle(t, watch)
			wakes(t, mode, step.label, watch, step.change)
		}
	}
}

// test_the_watcher_polls_when_a_parent_directory_is_missing
func TestTheWatcherPollsWhenAParentDirectoryIsMissing(t *testing.T) {
	base := t.TempDir()
	present := filepath.Join(base, "present")
	os.Mkdir(present, 0o755)
	first := filepath.Join(present, "a.json")
	missing := filepath.Join(base, "missing")
	later := filepath.Join(missing, "b.json")
	watch := NewFileWatcher([]string{first, later}, false)
	defer watch.Close()
	if watch.Mode() != "poll" {
		t.Fatal(watch.Mode())
	}
	wakes(t, "poll", "first", watch, func() { os.WriteFile(first, []byte("{}"), 0o644) })
	settle(t, watch)
	wakes(t, "poll", "the missing directory's", watch, func() {
		os.Mkdir(missing, 0o755)
		os.WriteFile(later, []byte("{}"), 0o644)
	})
}

// Writes to a sibling in a target's directory (a job's log beside its record) never wake the watcher: Next answers
// timeout at its deadline, not late, while one is written in a loop, and a write to the target still wakes it.
func TestWritesToASiblingInATargetsDirectoryNeverWakeTheWatcher(t *testing.T) {
	for _, mode := range watchModes() {
		directory := t.TempDir()
		target, sibling := filepath.Join(directory, "job.json"), filepath.Join(directory, "job.log")
		os.WriteFile(target, []byte("{}"), 0o644)
		os.WriteFile(sibling, nil, 0o644)
		watch := newWatcher(t, []string{target}, mode)
		stop, done := make(chan struct{}), make(chan int)
		go func() {
			count := 0
			for {
				select {
				case <-stop:
					done <- count
					return
				default:
				}
				appendText(sibling, "a chunk of output\n")
				count++
				// Yield, not sleep: a 1 ms sleep stretches far beyond 1 ms on a loaded runner (33 writes in 600 ms on
				// macOS CI, #683), which starved the load this test needs; each append is a real open-write-close.
				runtime.Gosched()
			}
		}()
		began := time.Now()
		woke := watch.Next(0.6)
		elapsed := time.Since(began)
		woken, wokeIn := wakesOn(watch, func() { appendText(target, "more\n") }, 5)
		close(stop)
		writes := <-done
		if woke != WatchTimeout || elapsed < 550*time.Millisecond || elapsed >= 850*time.Millisecond || writes < 100 {
			t.Fatalf("%s: Next answered %v after %s, %d sibling writes", mode, woke, elapsed, writes)
		}
		if woken != WatchChanged || wokeIn >= wakeBound[mode] {
			t.Fatalf("%s: the target's write: %v after %s", mode, woken, wokeIn)
		}
	}
}

// A target that is a directory changes with its entries, in every mode (kqueue's NOTE_WRITE, inotify's entry events,
// the stat poll's mtime): an entry created (a file or a directory), renamed in, renamed within, renamed out or removed
// wakes the watcher; a write to one of its files does not (Next answers timeout at its deadline). A lane watch follows
// the lane state directory so: a lane directory made there (#549).
func TestADirectoryTargetWakesTheWatcherOnItsEntriesNotOnTheirWrites(t *testing.T) {
	for _, mode := range watchModes() {
		base := t.TempDir()
		directory, outside := filepath.Join(base, "lanes"), filepath.Join(base, "outside")
		os.Mkdir(directory, 0o755)
		os.Mkdir(outside, 0o755)
		inside := filepath.Join(directory, "kept.json")
		os.WriteFile(inside, []byte("{}"), 0o644)
		os.WriteFile(filepath.Join(outside, "moved.json"), []byte("{}"), 0o644)
		watch := newWatcher(t, []string{directory}, mode)
		for _, step := range []struct {
			label  string
			change func()
		}{
			{"a directory made", func() { os.Mkdir(filepath.Join(directory, "lane-a"), 0o755) }},
			{"a file created", func() { os.WriteFile(filepath.Join(directory, "new.json"), nil, 0o644) }},
			{"renamed in", func() { os.Rename(filepath.Join(outside, "moved.json"), filepath.Join(directory, "in.json")) }},
			{"renamed within", func() { os.Rename(filepath.Join(directory, "in.json"), filepath.Join(directory, "b.json")) }},
			{"renamed out", func() { os.Rename(filepath.Join(directory, "lane-a"), filepath.Join(outside, "lane-a")) }},
			{"removed", func() { os.Remove(filepath.Join(directory, "new.json")) }},
		} {
			settle(t, watch)
			wakes(t, mode, mode+": "+step.label, watch, step.change)
		}
		settle(t, watch)
		woke, elapsed := wakesOn(watch, func() {
			file, _ := os.OpenFile(inside, os.O_WRONLY|os.O_APPEND, 0)
			file.WriteString("more\n")
			file.Close()
		}, 0.6)
		if woke != WatchTimeout || elapsed < 550*time.Millisecond {
			t.Fatalf("%s: a write to one of its files: %v after %s", mode, woke, elapsed)
		}
	}
}

// The stat poll sees a directory made in a directory target even when the target's time and size stay as they were:
// its time restored stands for a coarse file clock (ext4 before multigrain timestamps: a lane directory made within
// the clock tick of the target's last change), and ext4 keeps a small directory's size at one block (tmpfs's grows
// with each entry, so there the size shows it too). Its link count changes (#549 review).
func TestTheStatPollSeesADirectoryMadeWithinOneClockTickOfTheTargetsLastChange(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "lanes")
	os.Mkdir(directory, 0o755)
	info, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	watch := newWatcher(t, []string{directory}, "poll")
	woke, _ := wakesOn(watch, func() {
		os.Mkdir(filepath.Join(directory, "lane-a"), 0o755)
		os.Chtimes(directory, info.ModTime(), info.ModTime())
	}, 1.5)
	if woke != WatchChanged {
		t.Fatalf("a directory made with the target's time kept: %v (its size %d, then %d)", woke, info.Size(),
			StatOf(directory).Size)
	}
}
