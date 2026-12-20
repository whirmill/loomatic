//go:build linux

package shared

// The inotify watch breaking and releasing its descriptor, as watch_kqueue_test.go for kqueue: a real watch broken
// (its directory removed or renamed, its instance closed under it), this process's descriptors counted (/dev/fd).

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// brokenWithin is the answers of Next until the first broken one (at most five, a second each).
func brokenWithin(watch *FileWatcher) []WatchResult {
	var answers []WatchResult
	for range 5 {
		answers = append(answers, watch.Next(1))
		if answers[len(answers)-1] == WatchBroken {
			break
		}
	}
	return answers
}

func TestRemovingOrRenamingAWatchedDirectoryBreaksTheInotifyWatchForGood(t *testing.T) {
	for _, step := range []struct {
		label string
		gone  func(directory string)
	}{{"removed", func(directory string) { os.RemoveAll(directory) }},
		{"renamed", func(directory string) { os.Rename(directory, directory+".old") }}} {
		directory := filepath.Join(t.TempDir(), "records")
		os.Mkdir(directory, 0o755)
		target := filepath.Join(directory, "job.json")
		os.WriteFile(target, []byte("{}"), 0o644)
		before := openDescriptors(t)
		watch := newWatcher(t, []string{target}, "inotify")
		step.gone(directory)
		answers := brokenWithin(watch)
		if answers[len(answers)-1] != WatchBroken {
			t.Fatalf("%s: a gone watched directory must break the watch: %v", step.label, answers)
		}
		if watch.native != nil || openDescriptors(t) != before {
			t.Fatalf("%s: a broken watch keeps descriptors", step.label)
		}
		if watch.Next(0.3) != WatchBroken || watch.Next(0.3) != WatchBroken {
			t.Fatalf("%s: a broken watch stays broken", step.label)
		}
	}
}

func TestABrokenInotifyWatchReleasesItsDescriptorAndStaysBroken(t *testing.T) {
	base := t.TempDir()
	first, second := filepath.Join(base, "a/one.json"), filepath.Join(base, "b/two.json")
	os.Mkdir(filepath.Dir(first), 0o755)
	os.Mkdir(filepath.Dir(second), 0o755)
	before := openDescriptors(t)
	watch := newWatcher(t, []string{first, second, filepath.Join(base, "a/three.json")}, "inotify")
	if len(watch.native.names) != 2 || len(watch.native.names[firstWD(watch, "one.json")]) != 2 ||
		openDescriptors(t) != before+1 {
		t.Fatalf("not one instance watching two directories: %+v", watch.native.names)
	}
	unix.Close(watch.native.fd) // the instance fails: POLLNVAL
	if watch.Next(1) != WatchBroken {
		t.Fatal("not broken")
	}
	if watch.native != nil || openDescriptors(t) != before {
		t.Fatalf("descriptors kept: %d, before %d", openDescriptors(t), before)
	}
	for range 3 {
		began := time.Now()
		if watch.Next(0.5) != WatchBroken || time.Since(began) >= 250*time.Millisecond {
			t.Fatal("a broken watch answers broken at once")
		}
	}
}

// firstWD is the watch descriptor whose names hold name (-1 when none).
func firstWD(watch *FileWatcher, name string) int {
	for wd, names := range watch.native.names {
		if names[name] {
			return wd
		}
	}
	return -1
}

func TestAMissingParentDirectoryReleasesWhatTheInotifyWatchOpened(t *testing.T) {
	base := t.TempDir()
	present := filepath.Join(base, "present")
	os.Mkdir(present, 0o755)
	first := filepath.Join(present, "a.json")
	os.WriteFile(first, []byte("{}"), 0o644)
	before := openDescriptors(t)
	watch := NewFileWatcher([]string{first, filepath.Join(base, "missing/b.json")}, false)
	defer watch.Close()
	if watch.Mode() != "poll" || watch.native != nil || openDescriptors(t) != before {
		t.Fatalf("mode %s, native %v, descriptors %d (before %d)", watch.Mode(), watch.native, openDescriptors(t), before)
	}
}

func TestClosingTheInotifyWatchReleasesItsDescriptor(t *testing.T) {
	before := openDescriptors(t)
	watch := newWatcher(t, []string{filepath.Join(t.TempDir(), "job.json")}, "inotify")
	if openDescriptors(t) != before+1 {
		t.Fatalf("descriptors %d, before %d", openDescriptors(t), before)
	}
	watch.Close()
	if watch.native != nil || openDescriptors(t) != before || watch.Next(0.1) != WatchBroken {
		t.Fatalf("a closed watch keeps its descriptor (%d, before %d) or answers", openDescriptors(t), before)
	}
}

func TestTheInotifyInstanceIsCloseOnExecAndNonBlocking(t *testing.T) {
	watch := newWatcher(t, []string{filepath.Join(t.TempDir(), "job.json")}, "inotify")
	flags, err := unix.FcntlInt(uintptr(watch.native.fd), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("descriptor flags %#x: %v", flags, err)
	}
	status, err := unix.FcntlInt(uintptr(watch.native.fd), unix.F_GETFL, 0)
	if err != nil || status&unix.O_NONBLOCK == 0 {
		t.Fatalf("status flags %#x: %v", status, err)
	}
}

// inotifyEvent is one struct inotify_event, its name padded with NULs to a multiple of 16.
func inotifyEvent(wd int32, mask uint32, name string) []byte {
	padded := 0
	if name != "" {
		padded = (len(name)/16 + 1) * 16
	}
	event := make([]byte, unix.SizeofInotifyEvent+padded)
	binary.NativeEndian.PutUint32(event[0:4], uint32(wd))
	binary.NativeEndian.PutUint32(event[4:8], mask)
	binary.NativeEndian.PutUint32(event[12:16], uint32(padded))
	copy(event[unix.SizeofInotifyEvent:], name)
	return event
}

// A batch is read event by event: a target's name touches, another name or an unknown watch does not, a lost event
// (the queue overflowed: what changed is unknown, so the caller looks again) touches, a gone directory breaks.
func TestTheInotifyEventsAreReadByNameAndAnOverflowWakesTheWatcher(t *testing.T) {
	directory := t.TempDir()
	watch := newWatcher(t, []string{filepath.Join(directory, "job.json")}, "inotify")
	wd := int32(firstWD(watch, "job.json"))
	for _, step := range []struct {
		label         string
		batch         [][]byte
		touched, gone bool
	}{{"another name", [][]byte{inotifyEvent(wd, unix.IN_CREATE, "other.json")}, false, false},
		{"an unknown watch", [][]byte{inotifyEvent(wd+7, unix.IN_CREATE, "job.json")}, false, false},
		{"the target after another", [][]byte{inotifyEvent(wd, unix.IN_MODIFY, "other.json"),
			inotifyEvent(wd, unix.IN_MOVED_TO, "job.json")}, true, false},
		{"an overflow", [][]byte{inotifyEvent(-1, unix.IN_Q_OVERFLOW, "")}, true, false},
		{"the directory removed", [][]byte{inotifyEvent(wd, unix.IN_DELETE_SELF, ""),
			inotifyEvent(wd, unix.IN_IGNORED, "")}, false, true},
		{"the directory unmounted", [][]byte{inotifyEvent(wd, unix.IN_UNMOUNT, "")}, false, true},
	} {
		touched, gone := watch.native.events(bytes.Join(step.batch, nil))
		if touched != step.touched || gone != step.gone {
			t.Fatalf("%s: touched %v, gone %v", step.label, touched, gone)
		}
	}
}
