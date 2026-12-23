//go:build linux

package shared

// The inotify watch breaking and releasing its descriptor, as watch_kqueue_test.go for kqueue: a real watch broken
// (its directory removed or renamed, its instance closed under it), this process's descriptors counted (/dev/fd).

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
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
	if !runsAlone(t) { // it counts this process's descriptors
		return
	}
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
	if !runsAlone(t) { // it counts this process's descriptors
		return
	}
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
		if len(names[name]) > 0 {
			return wd
		}
	}
	return -1
}

func TestAMissingParentDirectoryReleasesWhatTheInotifyWatchOpened(t *testing.T) {
	if !runsAlone(t) { // it counts this process's descriptors
		return
	}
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
	if !runsAlone(t) { // it counts this process's descriptors
		return
	}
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

// A batch is read event by event: a target's name in its directory touches (and watches its current file again), its
// own file's write touches, another name or an unknown watch does not, its file's watch dropped (the file replaced or
// removed) forgets that file without breaking, a lost event (the queue overflowed: what changed is unknown, so the
// caller looks again) touches and watches every target's file again, a gone directory breaks.
func TestTheInotifyEventsAreReadByNameAndAnOverflowWakesTheWatcher(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "job.json")
	os.WriteFile(target, []byte("{}"), 0o644)
	watch := newWatcher(t, []string{target}, "inotify")
	wd := int32(firstWD(watch, "job.json"))
	file, ok := watch.native.files[target]
	if !ok || file == int(wd) {
		t.Fatalf("no watch on the target's own file: %v", watch.native.files)
	}
	for _, step := range []struct {
		label         string
		batch         [][]byte
		touched, gone bool
		watched       bool // the target's file watched after the batch
	}{{"another name", [][]byte{inotifyEvent(wd, unix.IN_CREATE, "other.json")}, false, false, true},
		{"an unknown watch", [][]byte{inotifyEvent(wd+7, unix.IN_CREATE, "job.json")}, false, false, true},
		{"the target's file written", [][]byte{inotifyEvent(int32(file), unix.IN_MODIFY, "")}, true, false, true},
		{"the target's file dropped", [][]byte{inotifyEvent(int32(file), unix.IN_IGNORED, "")}, false, false, false},
		{"the target after another", [][]byte{inotifyEvent(wd, unix.IN_MODIFY, "other.json"),
			inotifyEvent(wd, unix.IN_MOVED_TO, "job.json")}, true, false, true},
		{"the target's file dropped again", [][]byte{inotifyEvent(int32(file), unix.IN_IGNORED, "")}, false, false,
			false},
		{"an overflow", [][]byte{inotifyEvent(-1, unix.IN_Q_OVERFLOW, "")}, true, false, true},
		{"the directory removed", [][]byte{inotifyEvent(wd, unix.IN_DELETE_SELF, ""),
			inotifyEvent(wd, unix.IN_IGNORED, "")}, false, true, true},
		{"the directory unmounted", [][]byte{inotifyEvent(wd, unix.IN_UNMOUNT, "")}, false, true, true},
	} {
		touched, gone := watch.native.events(bytes.Join(step.batch, nil))
		_, watched := watch.native.files[target]
		if touched != step.touched || gone != step.gone || watched != step.watched {
			t.Fatalf("%s: touched %v, gone %v, watched %v", step.label, touched, gone, watched)
		}
	}
}

// queued is whether the inotify instance holds an event (one would wake Next).
func queued(t *testing.T, watch *FileWatcher) bool {
	t.Helper()
	fds := []unix.PollFd{{Fd: int32(watch.native.fd), Events: unix.POLLIN}}
	count, err := unix.Poll(fds, 0)
	if err != nil {
		t.Fatal(err)
	}
	return count > 0
}

// Writes to a sibling (a job's log beside the record waited on) reach no watch: Next waits to its deadline while one is
// written in a loop, and the instance holds nothing after hundreds of them, so none wakes it; the target's write does.
func TestASiblingWrittenInALoopQueuesNothingForTheInotifyWatch(t *testing.T) {
	directory := t.TempDir()
	target, sibling := filepath.Join(directory, "job.json"), filepath.Join(directory, "job.log")
	os.WriteFile(target, []byte("{}"), 0o644)
	os.WriteFile(sibling, nil, 0o644)
	watch := newWatcher(t, []string{target}, "inotify")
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
			time.Sleep(200 * time.Microsecond)
		}
	}()
	began := time.Now()
	woke := watch.Next(0.5)
	elapsed := time.Since(began)
	close(stop)
	if writes := <-done; woke != WatchTimeout || elapsed < 450*time.Millisecond || elapsed >= 700*time.Millisecond ||
		writes < 100 {
		t.Fatalf("Next answered %v after %s, %d sibling writes", woke, elapsed, writes)
	}
	for range 300 {
		appendText(sibling, "a chunk of output\n")
	}
	if queued(t, watch) {
		t.Fatal("a sibling's writes queued events: each one wakes Next")
	}
	appendText(target, "more\n")
	if !queued(t, watch) || watch.Next(1) != WatchChanged {
		t.Fatal("the target's write did not wake the watch")
	}
}

// Draining reads a batch at least, then stops at the deadline: unrelated entries (a thousand siblings created, more
// than one read holds) arriving faster than read never hold Next past it; before the deadline it reads them all.
func TestDrainingTheInotifyQueueStopsAtTheDeadline(t *testing.T) {
	directory := t.TempDir()
	watch := newWatcher(t, []string{filepath.Join(directory, "job.json")}, "inotify")
	for i := range 1000 {
		os.WriteFile(filepath.Join(directory, fmt.Sprintf("sibling-%04d", i)), nil, 0o644)
	}
	touched, gone, err := watch.native.drain(time.Now())
	if touched || gone || err != nil || !queued(t, watch) {
		t.Fatalf("past the deadline: touched %v, gone %v, %v, still queued %v", touched, gone, err, queued(t, watch))
	}
	touched, gone, err = watch.native.drain(time.Now().Add(5 * time.Second))
	if touched || gone || err != nil || queued(t, watch) {
		t.Fatalf("before the deadline: touched %v, gone %v, %v, still queued %v", touched, gone, err, queued(t, watch))
	}
}

// A target file inotify refuses to watch (here unreadable) would hide its writes: at open the watcher polls, at run
// time (the target replaced by one) the watch breaks, so the caller polls; a missing target is no refusal.
func TestATargetFileInotifyRefusesFallsBackToTheStatPoll(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads an unreadable file")
	}
	if !runsAlone(t) { // it counts this process's descriptors
		return
	}
	directory := t.TempDir()
	target := filepath.Join(directory, "job.json")
	os.WriteFile(target, []byte("{}"), 0o000)
	before := openDescriptors(t)
	refused := NewFileWatcher([]string{target}, false)
	defer refused.Close()
	if refused.Mode() != "poll" || refused.native != nil || openDescriptors(t) != before {
		t.Fatalf("mode %s, native kept %v, descriptors %d (before %d)", refused.Mode(), refused.native != nil,
			openDescriptors(t), before)
	}
	os.Remove(target)
	watch := newWatcher(t, []string{target}, "inotify")
	scratch := filepath.Join(directory, "scratch")
	os.WriteFile(scratch, []byte("{}"), 0o000)
	os.Rename(scratch, target)
	if answers := brokenWithin(watch); answers[len(answers)-1] != WatchBroken {
		t.Fatalf("an unwatchable replacement did not break the watch: %v", answers)
	}
}

// pollMillis rounds what is left up to the millisecond, clamped before rounding: a deadline past what poll takes
// (even the farthest a time.Duration reaches) waits the longest it takes, never a negative (infinite) timeout.
func TestPollMillisRoundsUpAndClampsTheFarthestDeadline(t *testing.T) {
	now := time.Now()
	for _, step := range []struct {
		label    string
		deadline time.Time
		low, max int
	}{{"past", now.Add(-time.Second), 0, 0},
		{"a millisecond and a half", now.Add(1500 * time.Microsecond), 1, 2},
		{"past poll's range", now.Add(time.Duration(math.MaxInt32) * 2 * time.Millisecond), math.MaxInt32, math.MaxInt32},
		{"the farthest duration", now.Add(time.Duration(math.MaxInt64)), math.MaxInt32, math.MaxInt32},
	} {
		if got := pollMillis(step.deadline); got < step.low || got > step.max {
			t.Fatalf("%s: %d", step.label, got)
		}
	}
}

// A replaced target's former file, still alive under another name, is no longer watched: its writes queue nothing.
func TestAReplacedTargetsFormerFileIsNoLongerWatched(t *testing.T) {
	directory := t.TempDir()
	target, kept := filepath.Join(directory, "job.json"), filepath.Join(t.TempDir(), "former.json")
	os.WriteFile(target, []byte("{}"), 0o644)
	os.Link(target, kept)
	watch := newWatcher(t, []string{target}, "inotify")
	former := watch.native.files[target]
	replaceText(target, `{"v": 2}`)
	if watch.Next(1) != WatchChanged || watch.native.files[target] == former {
		t.Fatalf("the replacement is not watched: %v (former %d)", watch.native.files, former)
	}
	settle(t, watch)
	appendText(kept, "more\n")
	if queued(t, watch) {
		t.Fatal("the former file's write queued an event")
	}
	appendText(target, "more\n")
	if watch.Next(1) != WatchChanged {
		t.Fatal("the replacement's write did not wake the watch")
	}
}
