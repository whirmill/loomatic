package job

// The stop's process tree (tree.go) and EndGroup over a fake process table (listProcesses) and recorded signals
// (signalProcess, groupAlive): no real process is listed or signalled (#599, review of #608).

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	job    = 900_001 // the job's group and its leader
	runner = 900_000 // its runner, in a group of its own
	born   = int64(1_800_000_000)
)

// fakeTable is a scripted process table: each read takes the next entry (the last repeats); a nil entry is a ps that
// failed. signals records what was sent, never to a real process.
type fakeTable struct {
	reads   []map[int]row
	read    int
	signals []string
}

func (f *fakeTable) list() (map[int]row, bool) {
	table := f.reads[min(f.read, len(f.reads)-1)]
	f.read++
	if table == nil {
		return nil, false
	}
	return table, true
}

// install makes f the tree's table and signals for this test; the job's group counts as alive while the current table
// lists a member of it.
func (f *fakeTable) install(t *testing.T) {
	savedList, savedSignal, savedAlive := listProcesses, signalProcess, groupAlive
	t.Cleanup(func() { listProcesses, signalProcess, groupAlive = savedList, savedSignal, savedAlive })
	listProcesses = f.list
	signalProcess = func(pid int, signum syscall.Signal) error {
		f.signals = append(f.signals, fmt.Sprintf("%d %s", pid, map[syscall.Signal]string{syscall.SIGTERM: "SIGTERM", syscall.SIGKILL: "SIGKILL"}[signum]))
		return nil
	}
	groupAlive = func(pgid int) bool {
		table := f.reads[min(max(f.read-1, 0), len(f.reads)-1)]
		for _, process := range table {
			if process.group == pgid {
				return true
			}
		}
		return false
	}
}

// base is the table of a running job: its runner, the job (its group's leader) and this test process.
func base() map[int]row {
	return map[int]row{
		runner:      {parent: 1, group: runner, started: born},
		job:         {parent: runner, group: job, started: born},
		os.Getpid(): {parent: 1, group: syscall.Getpgrp(), started: born},
	}
}

func with(table map[int]row, rows map[int]row) map[int]row {
	out := map[int]row{}
	for pid, process := range table {
		out[pid] = process
	}
	for pid, process := range rows {
		out[pid] = process
	}
	return out
}

func without(table map[int]row, pids ...int) map[int]row {
	out := with(table, nil)
	for _, pid := range pids {
		delete(out, pid)
	}
	return out
}

func TestATableIsWholeOnlyWithThisProcessAndRowsWithTheirWholeStartTime(t *testing.T) {
	own := fmt.Sprintf("%d 1 %d S Mon Jan  5 10:00:00 2027\n", os.Getpid(), syscall.Getpgrp())
	rows := own + "41 1 41 Ss Mon Jan  5 10:00:01 2027\n42 41 41 Z Mon Jan  5 10:00:02 2027\n" +
		"43 41 41 S Mon Jan  5 10:00\n44 x 41 S Mon Jan  5 10:00:03 2027\n"
	table, whole := parseProcesses(rows)
	if !whole || len(table) != 3 || !table[42].zombie || table[41].group != 41 || table[41].started != table[42].started-1 {
		t.Fatalf("%v %v", table, whole)
	}
	for _, out := range []string{"", "41 1 41 Ss Mon Jan  5 10:00:01 2027\n", strings.Replace(own, " 2027", "", 1)} {
		if _, whole := parseProcesses(out); whole {
			t.Errorf("%q: a whole table without this process", out)
		}
	}
}

func TestATreeTakesInAProcessByItsStartTimeAndNeverAReusedPID(t *testing.T) {
	regrouped, fixture := job+1, job+2
	first := with(base(), map[int]row{regrouped: {parent: job, group: regrouped, started: born},
		fixture: {parent: regrouped, group: fixture, started: born}})
	// orphaned by the TERM (init adopted it), its start time moved by a boot-time correction: known by it alone
	drifted := with(first, map[int]row{regrouped: {parent: 1, group: regrouped, started: born + LstartToleranceS}})
	reused := with(without(first, fixture), map[int]row{regrouped: {parent: 1, group: regrouped, started: born + 60},
		job + 3: {parent: regrouped, group: regrouped, started: born + 60}})
	f := &fakeTable{reads: []map[int]row{first, drifted, reused}}
	f.install(t)
	processes := newTree(job, runner)
	for _, expected := range [][]int{{job, regrouped, fixture}, {job, regrouped, fixture}, {job}} {
		live, listed := processes.refresh()
		if !listed || fmt.Sprint(live) != fmt.Sprint(expected) {
			t.Fatalf("read %d: %v %v, want %v", f.read, live, listed, expected)
		}
	}
}

func TestATreeNeverTakesInTheCallerTheRunnerTheirGroupsPIDOneOrAZombie(t *testing.T) {
	runnerChild, ownGroup, init, zombie, kept := job+1, job+2, 1, job+3, job+4
	first := with(base(), map[int]row{
		runnerChild: {parent: job, group: runner, started: born},            // in the runner's group
		ownGroup:    {parent: job, group: syscall.Getpgrp(), started: born}, // in the caller's group
		init:        {parent: 0, group: job, started: born},                 // PID 1 in the job's group
		zombie:      {parent: job, group: job, zombie: true, started: born}, // a zombie
		kept:        {parent: job, group: kept, started: born},              // the job's own
		os.Getpid(): {parent: job, group: job, started: born},               // the caller, as the job's
	})
	runnerGone := without(first, runner) // the runner ended: its group stays excluded
	f := &fakeTable{reads: []map[int]row{first, runnerGone}}
	f.install(t)
	processes := newTree(job, runner)
	for range 2 {
		live, listed := processes.refresh()
		if !listed || fmt.Sprint(live) != fmt.Sprint([]int{job, kept}) {
			t.Fatalf("read %d: %v %v", f.read, live, listed)
		}
	}
	for _, pgid := range []int{1, 0, -1, syscall.Getpgrp()} {
		if !newTree(pgid, runner).groupGone {
			t.Errorf("group %d may be signalled", pgid)
		}
	}
}

// A record whose job_pgid names the runner's group (review of #608): neither taken in nor signalled as a group.
func TestARecordNamingTheRunnersGroupNeverSignalsIt(t *testing.T) {
	f := &fakeTable{reads: []map[int]row{base()}}
	left, confirmed := stopTreeOf(t, f, runner)
	if len(left) != 0 || !confirmed {
		t.Fatalf("left %v, confirmed %v", left, confirmed)
	}
	if len(f.signals) != 0 {
		t.Fatalf("the runner's group was signalled: %v", f.signals)
	}
}

func TestAGroupSeenEmptyIsNeverTakenInNorSignalledAgainWhoeverReusesItsNumber(t *testing.T) {
	fixture := job + 1
	running := with(base(), map[int]row{fixture: {parent: job, group: fixture, started: born}})
	gone := without(running, job)
	stranger := with(gone, map[int]row{job: {parent: 1, group: job, started: born + 30},
		job + 7: {parent: job, group: job, started: born + 30}})
	f := &fakeTable{reads: []map[int]row{running, gone, stranger}}
	f.install(t)
	processes := newTree(job, runner)
	processes.refresh()
	if live, _ := processes.refresh(); fmt.Sprint(live) != fmt.Sprint([]int{fixture}) || !processes.groupGone {
		t.Fatalf("after the group emptied: %v, gone %v", live, processes.groupGone)
	}
	if live, _ := processes.refresh(); fmt.Sprint(live) != fmt.Sprint([]int{fixture}) || processes.group() {
		t.Fatalf("the reused group was taken in: %v, group signallable %v", live, processes.group())
	}
}

// stopTree runs EndGroup over f with short waits, its record finished (so only the tree holds the stop).
func stopTree(t *testing.T, f *fakeTable) ([]int, bool) {
	t.Helper()
	return stopTreeOf(t, f, job)
}

// stopTreeOf is stopTree of the group pgid.
func stopTreeOf(t *testing.T, f *fakeTable, pgid int) ([]int, bool) {
	t.Helper()
	home(t)
	t.Setenv("LOOMUX_JOB_STOP_S", "0.3")
	t.Setenv("LOOMUX_JOB_KILL_S", "0.3")
	f.install(t)
	core, _ := newCore(newFake())
	if err := core.Store.Locked(func() error {
		return core.Store.WriteRecord("tree", jsonvalue.NewObject("name", "tree", "token", "t", "state", "done"))
	}); err != nil {
		t.Fatal(err)
	}
	return core.EndGroup("tree", pgid, runner)
}

func TestEndGroupSignalsTheSnapshotBeforeTheTERMAndNamesWhatOutlivesTheKILL(t *testing.T) {
	stubborn := job + 1
	running := with(base(), map[int]row{stubborn: {parent: job, group: stubborn, started: born}})
	f := &fakeTable{reads: []map[int]row{running, nil, without(running, job)}}
	left, confirmed := stopTree(t, f)
	if fmt.Sprint(left) != fmt.Sprint([]int{stubborn}) || !confirmed {
		t.Fatalf("left %v, confirmed %v", left, confirmed)
	}
	signals := strings.Join(f.signals, ", ")
	for _, sent := range []string{fmt.Sprintf("-%d SIGTERM", job), fmt.Sprintf("%d SIGTERM", stubborn),
		fmt.Sprintf("%d SIGKILL", stubborn)} {
		if !strings.Contains(signals, sent) {
			t.Errorf("%s not sent: %s", sent, signals)
		}
	}
	if strings.Contains(signals, fmt.Sprintf("-%d SIGKILL", job)) {
		t.Errorf("the group seen empty was signalled again: %s", signals)
	}
}

func TestEndGroupFailsClosedWhenPsCannotTell(t *testing.T) {
	stubborn := job + 1
	running := with(base(), map[int]row{stubborn: {parent: job, group: stubborn, started: born}})
	t.Run("transient", func(t *testing.T) { // the failed reads end nothing; the next read does
		f := &fakeTable{reads: []map[int]row{running, nil, nil, without(running, job, stubborn)}}
		left, confirmed := stopTree(t, f)
		if len(left) != 0 || !confirmed {
			t.Fatalf("left %v, confirmed %v", left, confirmed)
		}
		if f.read < 4 {
			t.Fatalf("ended after %d reads, before a table showed them gone", f.read)
		}
	})
	t.Run("persistent", func(t *testing.T) { // never an empty table: the known ones, unconfirmed
		f := &fakeTable{reads: []map[int]row{running, nil}}
		left, confirmed := stopTree(t, f)
		if fmt.Sprint(left) != fmt.Sprint([]int{job, stubborn}) || confirmed {
			t.Fatalf("left %v, confirmed %v", left, confirmed)
		}
		if !strings.Contains(strings.Join(f.signals, ", "), fmt.Sprintf("%d SIGTERM", stubborn)) {
			t.Fatalf("the snapshot was not signalled: %v", f.signals)
		}
	})
}

func TestAStopNamesWhatItCouldNotEndAndExitsOne(t *testing.T) {
	stubborn := job + 1
	for _, item := range []struct {
		name, said string
		reads      []map[int]row
	}{
		{"survivor", fmt.Sprintf("stale: its processes %d, %d still run after SIGKILL", job, stubborn),
			[]map[int]row{with(base(), map[int]row{stubborn: {parent: job, group: stubborn, started: born}})}},
		{"unconfirmed", fmt.Sprintf("stale: ps could not confirm its processes %d, %d gone after SIGKILL", job, stubborn),
			[]map[int]row{with(base(), map[int]row{stubborn: {parent: job, group: stubborn, started: born}}), nil}},
		{"unlisted", "stale: ps could not list its processes: only its process group was signalled", []map[int]row{nil}},
	} {
		t.Run(item.name, func(t *testing.T) {
			home(t)
			t.Setenv("LOOMUX_JOB_STOP_S", "0.2")
			t.Setenv("LOOMUX_JOB_KILL_S", "0.2")
			f := &fakeTable{reads: item.reads}
			f.install(t)
			core, captured := newCore(newFake())
			core.Store.Locked(func() error {
				return core.Store.WriteRecord("stale", jsonvalue.NewObject("name", "stale", "token", "t",
					"state", "running", "summary", "sh", "job_pgid", int64(job), "runner_pid", int64(os.Getpid()),
					"created_at", Now()-5, "started_at", Now()-5))
			})
			code, err := core.Stop([]string{"stale"})
			if err != nil || code != 1 || !strings.Contains(captured.out.String(), item.said) {
				t.Fatalf("exit %d %v: %s", code, err, captured.out.String())
			}
		})
	}
	t.Run("a record's group of 1, 0 or the caller's own is never signalled", func(t *testing.T) {
		for _, pgid := range []any{int64(1), "x", int64(syscall.Getpgrp())} {
			home(t)
			f := &fakeTable{reads: []map[int]row{base()}}
			f.install(t)
			core, _ := newCore(newFake())
			core.Store.Locked(func() error {
				return core.Store.WriteRecord("odd", jsonvalue.NewObject("name", "odd", "token", "t", "state",
					"running", "summary", "sh", "job_pgid", pgid, "runner_pid", int64(os.Getpid()),
					"created_at", Now()-5, "started_at", Now()-5))
			})
			core.Stop([]string{"odd"})
			if len(f.signals) != 0 {
				t.Errorf("job_pgid %v: signalled %v", pgid, f.signals)
			}
		}
	})
}
