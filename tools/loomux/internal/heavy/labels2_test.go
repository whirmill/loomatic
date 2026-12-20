package heavy

// test_lane_heavy.py, HeavyLabelTests (continued): Rex labels, the zero-wait probe, bare repositories.

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
)

// ptyRecords opens a terminal for LOOMUX_NOTICE_TTY and returns its name and a function reading what was written.
func ptyRecords(t *testing.T) (string, func() []byte) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close(); slave.Close() })
	chunks := make(chan []byte, 64)
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			if n > 0 {
				chunks <- append([]byte{}, buffer[:n]...)
			}
			if err != nil {
				return
			}
		}
	}()
	return slave.Name(), func() []byte {
		var written []byte
		for {
			select {
			case chunk := <-chunks:
				written = append(written, chunk...)
			case <-time.After(300 * time.Millisecond):
				return written
			}
		}
	}
}

var osc7501 = regexp.MustCompile("\x1b\\]7501;([^\x1b]*)\x1b\\\\")

// test_rex_slots_and_waiters_record_lane_and_project_including_pane_record_lookup
func TestRexSlotsAndWaitersRecordLaneAndProjectIncludingPaneRecordLookup(t *testing.T) {
	l := newLabels(t)
	_, holderTree := l.repoAndWorktree("merlin-repo", "wt-r1")
	_, waiterTree := l.repoAndWorktree("kestrel-repo", "wt-r2")
	meta := filepath.Join(l.state, "lane", "rex-waiter", ".meta")
	os.MkdirAll(meta, 0o755)
	os.WriteFile(filepath.Join(meta, "lane.json"),
		[]byte(`{"lane": "rex-waiter", "backend": "rex", "pane_id": "block:01-waiter"}`), 0o644)
	var holder *exec.Cmd
	l.in(holderTree, func() { holder = l.hold(nil, "REX_BLOCK=block:01-holder", "LOOMATIC_LANE=rex-holder") })
	tty, read := ptyRecords(t)
	waiter := l.waiter(waiterTree, "REX_BLOCK=block:01-waiter", "LOOMUX_NOTICE_TTY="+tty)
	report := l.status()
	want(t, labelsOf(rows(report, "slots")[0]),
		[]any{holder.Process.Pid, "block:01-holder", "rex-holder", "merlin-repo"})
	want(t, len(rows(report, "waiting")), 1)
	want(t, labelsOf(rows(report, "waiting")[0]),
		[]any{waiter.Process.Pid, "block:01-waiter", "rex-waiter", "kestrel-repo"})
	text := l.run([]string{"status"})
	want(t, text.code, 0)
	slot := linesMatching(text.stdout, fmt.Sprintf(`slot 1\s+pid %d\b`, holder.Process.Pid))
	want(t, len(slot), 1)
	for _, part := range []string{"block:01-holder", "rex-holder", "merlin-repo"} {
		has(t, slot[0], part)
	}
	waiting := linesMatching(text.stdout, fmt.Sprintf(`\bpid %d\b`, waiter.Process.Pid))
	want(t, len(waiting), 1)
	for _, part := range []string{"block:01-waiter", "rex-waiter", "kestrel-repo"} {
		has(t, waiting[0], part)
	}
	os.WriteFile(filepath.Join(l.base, "release"), nil, 0o644)
	waitDone(t, holder, 10*time.Second)
	waitDone(t, waiter, 15*time.Second)
	want(t, waiter.ProcessState.ExitCode(), 0)
	records := osc7501.FindAllSubmatch(read(), -1)
	want(t, len(records), 4) // the wait, then the slot it got (#147)
	working := map[string]string{}
	for _, pair := range strings.Split(string(records[0][1]), ":") {
		key, value, _ := strings.Cut(pair, "=")
		working[key] = value
	}
	want(t, []string{working["state"], working["app"]}, []string{"working", "lane-heavy"})
	message, _ := base64.StdEncoding.DecodeString(working["msg"])
	want(t, string(message), "heavy: queued (1 slots busy)")
	want(t, string(records[1][1]), "state=clear:id="+working["id"])
	held := map[string]string{}
	for _, pair := range strings.Split(string(records[2][1]), ":") {
		key, value, _ := strings.Cut(pair, "=")
		held[key] = value
	}
	want(t, []string{held["state"], held["app"], held["id"]}, []string{"working", "lane-heavy", working["id"]})
	message, _ = base64.StdEncoding.DecodeString(held["msg"])
	want(t, string(message), "heavy: slot 1/1")
	want(t, string(records[3][1]), "state=clear:id="+working["id"])
}

// test_zero_wait_probe_never_queues_or_notifies_and_does_not_block_free_slot
func TestZeroWaitProbeNeverQueuesOrNotifiesAndDoesNotBlockFreeSlot(t *testing.T) {
	l := newLabels(t)
	waiting := filepath.Join(l.dir, "waiting")
	releaseHolder := filepath.Join(l.base, "release-holder")
	herdrLog := filepath.Join(l.base, "herdr-zero.log")
	herdrStarted := filepath.Join(l.base, "herdr-started")
	herdrRelease := filepath.Join(l.base, "herdr-release")
	t.Cleanup(func() { os.WriteFile(herdrRelease, nil, 0o644) })
	fake := filepath.Join(l.base, "bin", "herdr-slow")
	os.MkdirAll(filepath.Dir(fake), 0o755)
	os.WriteFile(fake, []byte(fmt.Sprintf("#!/bin/sh\necho \"herdr $*\" >> '%s'\ntouch '%s'\nn=0\n"+
		"while [ ! -e '%s' ] && [ $n -lt 150 ]; do sleep 0.02; n=$((n+1)); done\n", herdrLog, herdrStarted,
		herdrRelease)), 0o755)
	herdr := []string{"HERDR_PANE_ID=w1:p1", "HERDR_BIN_PATH=" + fake,
		"HERDR_SOCKET_PATH=" + filepath.Join(l.base, "herdr.sock")}
	holder := l.hold(l.holdCommand(releaseHolder))
	ran := filepath.Join(l.base, "probe0-ran")
	probe0, _, errs0 := l.start([]string{"--wait-min", "0", "--", "touch", ran}, herdr...)
	waitFor(t, "the first probe", func() bool { return !running(probe0) || exists(herdrStarted) })
	var during []string
	if matches, _ := filepath.Glob(filepath.Join(waiting, "*.json")); len(matches) > 0 {
		during = matches
	}
	os.WriteFile(releaseHolder, nil, 0o644)
	waitDone(t, holder, 10*time.Second)
	probe1 := l.run([]string{"--wait-min", "0", "--", "sh", "-c", "echo probe1-ran; exit 7"})
	os.WriteFile(herdrRelease, nil, 0o644)
	waitDone(t, probe0, 10*time.Second)
	want(t, probe0.ProcessState.ExitCode(), 75)
	has(t, errs0.String(), "no free slot after 0 min")
	if exists(ran) {
		t.Fatal("probe0 ran while the only slot was busy")
	}
	want(t, []any{probe1.code, probe1.stdout}, []any{7, "probe1-ran\n"})
	want(t, len(during), 0)
	if exists(waiting) || exists(herdrLog) {
		t.Fatal("--wait-min 0 created the waiting directory or called Herdr")
	}
}

// test_zero_wait_probe_never_emits_rex_queued_notice_or_ticket
func TestZeroWaitProbeNeverEmitsRexQueuedNoticeOrTicket(t *testing.T) {
	l := newLabels(t)
	release := filepath.Join(l.base, "release-rex")
	holder := l.hold(l.holdCommand(release))
	tty, read := ptyRecords(t)
	rex := []string{"REX_BLOCK=block:01-zero", "LOOMUX_NOTICE_TTY=" + tty}
	flag := l.run([]string{"--wait-min", "0", "--", "true"}, rex...)
	saved := l.env
	l.env, _ = gokitConstants(l.env, map[string]any{"mux_heavy.WAIT_MIN": 0})
	fromConstant := l.run([]string{"--", "true"}, rex...)
	l.env = saved
	os.WriteFile(release, nil, 0o644)
	waitDone(t, holder, 10*time.Second)
	want(t, []int{flag.code, fromConstant.code}, []int{75, 75})
	want(t, string(read()), "")
	if exists(filepath.Join(l.dir, "waiting")) {
		t.Fatal("a waiting directory")
	}
}

// test_bare_repository_records_project_label_without_dot_git
func TestBareRepositoryRecordsProjectLabelWithoutDotGit(t *testing.T) {
	l := newLabels(t)
	bare := filepath.Join(l.base, "bare", "beta.git")
	os.MkdirAll(filepath.Dir(bare), 0o755)
	l.git(l.base, "init", "-q", "--bare", "-b", "main", bare)
	if !isFile(filepath.Join(bare, "HEAD")) || !isDir(filepath.Join(bare, "objects")) ||
		!isDir(filepath.Join(bare, "refs")) {
		t.Fatal("not a bare repository")
	}
	normal, _ := l.repoAndWorktree("alpha-repo", "wt-normal")
	trap, trapLog := l.gitTrap()
	for _, c := range []struct{ name, cwd, project string }{{"bare_root", bare, "beta"},
		{"bare_objects", filepath.Join(bare, "objects"), "beta"},
		{"normal_dot_git", filepath.Join(normal, ".git"), "alpha-repo"}} {
		t.Run(c.name, func(t *testing.T) {
			release := filepath.Join(l.base, "release-"+c.name)
			var holder *exec.Cmd
			l.in(c.cwd, func() {
				holder = l.hold(l.holdCommand(release), "HERDR_PANE_ID=w1:p5", "LOOMATIC_LANE=lane-"+c.name)
			})
			defer func() { os.WriteFile(release, nil, 0o644); waitDone(t, holder, 10*time.Second) }()
			want(t, rows(l.status(trap), "slots")[0]["project"], c.project)
			text := l.run([]string{"status"}, trap)
			want(t, text.code, 0)
			slot := linesMatching(text.stdout, fmt.Sprintf(`slot 1\s+pid %d\b`, holder.Process.Pid))
			want(t, len(slot), 1)
			has(t, slot[0], "project "+c.project)
		})
	}
	if exists(trapLog) {
		t.Fatal("status spawned git")
	}
}
