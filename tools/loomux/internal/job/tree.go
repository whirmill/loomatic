package job

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// row is one process of the process table: its parent, its process group, whether it is a zombie and its start time
// (its identity: `ps -o lstart=` in the C locale and UTC, as epoch seconds).
type row struct {
	parent, group int
	zombie        bool
	started       int64
}

// listProcesses is the process table from one bounded ps call (macOS and Linux alike) and whether it was read: false
// when ps fails or its table lacks this process (an answer that cannot be the whole table). A row whose fields or
// start time do not parse is left out.
var listProcesses = func() (map[int]row, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,pgid=,stat=,lstart=")
	command.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := command.Output()
	if err != nil {
		return nil, false
	}
	return parseProcesses(string(out))
}

// parseProcesses is the table of ps's `pid=,ppid=,pgid=,stat=,lstart=` lines (a row needs its four numbers and state
// and the whole five-word start time) and whether it holds this process: one that does not is no whole table.
func parseProcesses(out string) (map[int]row, bool) {
	table := map[int]row{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 9 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		parent, err2 := strconv.Atoi(fields[1])
		group, err3 := strconv.Atoi(fields[2])
		started, ok := shared.ParseLstart(strings.Join(fields[4:], " "))
		if err1 != nil || err2 != nil || err3 != nil || !ok {
			continue
		}
		table[pid] = row{parent, group, strings.HasPrefix(fields[3], "Z"), started}
	}
	_, own := table[os.Getpid()]
	return table, own
}

// signalProcess and groupAlive are syscall.Kill and GroupAlive (seams: a test's table names no real process).
var (
	signalProcess = syscall.Kill
	groupAlive    = GroupAlive
)

// tree is what a stop ends (#599): the job's process group and every process descended from one of its processes,
// those that moved to a process group or session of their own included (`go test`'s test binaries under
// `lane-heavy`, a test's foreground wait that took a group of its own, a fixture started in a session of its own),
// and the members of their groups. Each is known by its start time from the first table that listed it (within
// LstartToleranceS, the boot-time corrections a runner's identity allows), so a PID reused by another process is
// never signalled. Never part of it: PIDs 1 and below, this process and its group, the runner and every group the
// runner was seen in (kept once seen: the runner may end first). Once a table shows no process in the job's group,
// that group is gone for good: its number is no longer taken in nor signalled, whatever process reuses it. A process
// the job left behind before the stop (its parent ended: init or launchd adopted it) and outside the job's group is
// out of reach.
type tree struct {
	pgid, runner int
	known        map[int]int64
	never        map[int]bool
	groupGone    bool
}

// newTree is the tree of the job's group pgid (none when pgid is 1 or below or this process's own group) and runner.
func newTree(pgid, runner int) *tree {
	t := &tree{pgid: pgid, runner: runner, known: map[int]int64{}, never: map[int]bool{syscall.Getpgrp(): true}}
	t.groupGone = !signallable(pgid)
	return t
}

// signallable is whether a recorded job group may be signalled: above 1 (kill(-1) is every process of the user, 0 the
// caller's group) and not this process's own group.
func signallable(pgid int) bool { return pgid > 1 && pgid != syscall.Getpgrp() }

// group is whether the job's group may still be signalled as a whole: not seen gone, never a group the tree excludes
// (the caller's, the runner's: a record naming one of them), still alive.
func (t *tree) group() bool { return !t.groupGone && !t.never[t.pgid] && groupAlive(t.pgid) }

// excluded is whether a process is never the tree's.
func (t *tree) excluded(pid int, process row) bool {
	return pid <= 1 || pid == os.Getpid() || pid == t.runner || t.never[process.group]
}

// refresh reads the process table, forgets the known processes that ended (or whose PID now names another), adds
// the new ones and returns the live ones, sorted, and true; when the table cannot be read, nil and false, the known
// processes kept for the next read.
func (t *tree) refresh() ([]int, bool) {
	table, ok := listProcesses()
	if !ok {
		return nil, false
	}
	if runner, ok := table[t.runner]; ok && t.runner > 1 {
		t.never[runner.group] = true
	}
	if !t.groupGone {
		seen := false
		for _, process := range table { // a zombie still holds its group
			if process.group == t.pgid {
				seen = true
				break
			}
		}
		t.groupGone = !seen
	}
	live := map[int]bool{}
	groups := map[int]bool{}
	if !t.groupGone && !t.never[t.pgid] {
		groups[t.pgid] = true
	}
	for pid, started := range t.known {
		process, ok := table[pid]
		if !ok || process.zombie || abs(process.started-started) > LstartToleranceS || t.excluded(pid, process) {
			delete(t.known, pid)
			continue
		}
		live[pid], groups[process.group] = true, true
	}
	for grown := true; grown; {
		grown = false
		for pid, process := range table {
			if live[pid] || process.zombie || t.excluded(pid, process) || !(groups[process.group] || live[process.parent]) {
				continue
			}
			live[pid], groups[process.group], grown = true, true, true
			t.known[pid] = process.started
		}
	}
	return pidsOf(live), true
}

// knownPIDs are the processes the last tables showed alive, sorted.
func (t *tree) knownPIDs() []int {
	pids := make([]int, 0, len(t.known))
	for pid := range t.known {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	return pids
}

func pidsOf(set map[int]bool) []int {
	pids := make([]int, 0, len(set))
	for pid := range set {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	return pids
}
