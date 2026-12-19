//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package shared

// test_mux_shared_foundations.py, the kqueue watch breaking and releasing its descriptors. Python fakes select.kqueue;
// Go has no such seam, so these break a real watch (its directory removed, its kqueue closed under it) and count this
// process's open descriptors (/dev/fd) instead of patching os.close.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openDescriptors(t *testing.T) int {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// test_removing_a_watched_directory_breaks_the_kqueue_watch_for_good
func TestRemovingAWatchedDirectoryBreaksTheKqueueWatchForGood(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "records")
	os.Mkdir(directory, 0o755)
	target := filepath.Join(directory, "job.json")
	os.WriteFile(target, []byte("{}"), 0o644)
	before := openDescriptors(t)
	watch := newWatcher(t, []string{target}, "kqueue")
	os.Remove(target)
	os.Remove(directory)
	var answers []WatchResult
	for range 5 {
		answers = append(answers, watch.Next(1))
		if answers[len(answers)-1] == WatchBroken {
			break
		}
	}
	if answers[len(answers)-1] != WatchBroken {
		t.Fatalf("a removed watched directory must break the watch: %v", answers)
	}
	if watch.kq != nil || openDescriptors(t) != before {
		t.Fatal("a broken watch keeps descriptors")
	}
	if watch.Next(0.3) != WatchBroken || watch.Next(0.3) != WatchBroken {
		t.Fatal("a broken watch stays broken")
	}
}

// test_a_broken_kqueue_watch_releases_its_descriptors_and_stays_broken (kqueue error: its kqueue closed under it;
// directory deleted: TestRemovingAWatchedDirectoryBreaksTheKqueueWatchForGood; revoked: same branch, goneFlags)
func TestABrokenKqueueWatchReleasesItsDescriptorsAndStaysBroken(t *testing.T) {
	target := filepath.Join(t.TempDir(), "job.json")
	os.WriteFile(target, []byte("{}"), 0o644)
	before := openDescriptors(t)
	watch := newWatcher(t, []string{target}, "kqueue")
	if len(watch.kq.directories) != 1 || len(watch.kq.files) != 1 || openDescriptors(t) != before+3 {
		t.Fatalf("not one kqueue, one directory and one file: %+v", watch.kq)
	}
	unix.Close(watch.kq.kq) // the kqueue fails: EBADF
	if watch.Next(1) != WatchBroken {
		t.Fatal("not broken")
	}
	if watch.kq != nil || openDescriptors(t) != before {
		t.Fatalf("descriptors kept: %d, before %d", openDescriptors(t), before)
	}
	for range 3 {
		began := time.Now()
		if watch.Next(0.5) != WatchBroken || time.Since(began) >= 250*time.Millisecond {
			t.Fatal("a broken watch answers broken at once")
		}
	}
}

// test_a_missing_parent_directory_releases_what_the_kqueue_watch_opened
func TestAMissingParentDirectoryReleasesWhatTheKqueueWatchOpened(t *testing.T) {
	base := t.TempDir()
	present := filepath.Join(base, "present")
	os.Mkdir(present, 0o755)
	first := filepath.Join(present, "a.json")
	os.WriteFile(first, []byte("{}"), 0o644)
	before := openDescriptors(t)
	watch := NewFileWatcher([]string{first, filepath.Join(base, "missing/b.json")}, false)
	defer watch.Close()
	if watch.Mode() != "poll" || watch.kq != nil || openDescriptors(t) != before {
		t.Fatalf("mode %s, kq %v, descriptors %d (before %d)", watch.Mode(), watch.kq, openDescriptors(t), before)
	}
}

// The kqueue descriptor is close-on-exec, as every descriptor the watch opens: Darwin's kqueue() already sets it
// (review A9 of PR #323, no CloseOnExec needed; this pins it).
func TestTheKqueueIsCloseOnExec(t *testing.T) {
	directory := t.TempDir()
	watch := NewFileWatcher([]string{filepath.Join(directory, "job.json")}, false)
	defer watch.Close()
	if watch.Mode() != "kqueue" || watch.kq == nil {
		t.Fatalf("mode %s", watch.Mode())
	}
	flags, err := unix.FcntlInt(uintptr(watch.kq.kq), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("kqueue flags %#x: %v", flags, err)
	}
}
