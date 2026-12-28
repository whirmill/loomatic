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
)

// row is one process of the process table: its parent, its process group, whether it is a zombie and its start time
// (its identity: `ps -o lstart=` in the C locale and UTC).
type row struct {
	parent, group int
	zombie        bool
	started       string
}

// listProcesses is the process table from one bounded ps call (macOS and Linux alike); nil when ps fails.
var listProcesses = func() map[int]row {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,pgid=,stat=,lstart=")
	command.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := command.Output()
	if err != nil {
		return nil
	}
	table := map[int]row{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		parent, err2 := strconv.Atoi(fields[1])
		group, err3 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		table[pid] = row{parent, group, strings.HasPrefix(fields[3], "Z"), strings.Join(fields[4:], " ")}
	}
	return table
}

// tree is what a stop ends (#599): the job's process group and every process descended from one of its processes,
// those that moved to a process group or session of their own included (`go test`'s test binaries under
// `lane-heavy`, a test's foreground wait that took a group of its own, a fixture started in a session of its own),
// and the members of their groups. Each is known by its start time from the first table that listed it, so a PID
// reused by another process is never signalled; this process, its group, the runner and the runner's group never
// belong to it. A process the job left behind before the stop (its parent ended: init or launchd adopted it) and
// outside the job's group is out of reach.
type tree struct {
	pgid, runner int
	known        map[int]string
}

func newTree(pgid, runner int) *tree {
	return &tree{pgid: pgid, runner: runner, known: map[int]string{}}
}

// refresh reads the process table, forgets the known processes that ended (or whose PID now names another), adds
// the new ones and returns the live ones, sorted; nil when ps fails (the group signal is all a stop has then).
func (t *tree) refresh() []int {
	table := listProcesses()
	if table == nil {
		return nil
	}
	never := map[int]bool{syscall.Getpgrp(): true}
	if t.runner > 0 {
		if runner, ok := table[t.runner]; ok {
			never[runner.group] = true
		}
	}
	excluded := func(pid int, process row) bool {
		return pid <= 1 || pid == os.Getpid() || pid == t.runner || never[process.group]
	}
	live := map[int]bool{}
	groups := map[int]bool{}
	if !never[t.pgid] {
		groups[t.pgid] = true
	}
	for pid, started := range t.known {
		process, ok := table[pid]
		if !ok || process.zombie || process.started != started || excluded(pid, process) {
			delete(t.known, pid)
			continue
		}
		live[pid], groups[process.group] = true, true
	}
	for grown := true; grown; {
		grown = false
		for pid, process := range table {
			if live[pid] || process.zombie || excluded(pid, process) || !(groups[process.group] || live[process.parent]) {
				continue
			}
			live[pid], groups[process.group], grown = true, true, true
			t.known[pid] = process.started
		}
	}
	pids := make([]int, 0, len(live))
	for pid := range live {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	return pids
}
