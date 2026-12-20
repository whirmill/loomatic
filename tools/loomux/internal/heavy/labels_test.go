package heavy

// test_lane_heavy.py, HeavyLabelTests: lane and project labels of slots and waiters, LANE_HEAVY_THREADS and the
// zero-wait probe, in a clean environment of the test's own.

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

type labelCase struct {
	*heavyCase
	home, state string
}

func newLabels(t *testing.T) *labelCase {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	l := &labelCase{heavyCase: &heavyCase{t: t, base: base, dir: filepath.Join(base, "slots"),
		log: filepath.Join(base, "calls.log")}}
	l.home = filepath.Join(base, "home")
	l.state = filepath.Join(l.home, ".local/state")
	os.MkdirAll(filepath.Join(l.home, ".config"), 0o755)
	os.MkdirAll(filepath.Join(l.state, "lane"), 0o755)
	env := gokit.Env(t, "HOME="+l.home, "XDG_CONFIG_HOME="+filepath.Join(l.home, ".config"),
		"XDG_STATE_HOME="+l.state, "PATH="+gokit.SystemPath(), "LANG=C.UTF-8", "LC_ALL=C.UTF-8",
		"LANE_HEAVY_DIR="+l.dir, "LANE_HEAVY_MAX=1", "GIT_CEILING_DIRECTORIES="+base)
	env, _ = gokit.Constants(env, map[string]any{"mux_heavy.POLL_S": 0.05})
	l.env = env
	t.Cleanup(l.cleanup)
	return l
}

// repoAndWorktree makes a Git repository and a worktree of it whose path does not hold the repository's name.
func (l *labelCase) repoAndWorktree(repo, worktree string) (string, string) {
	l.t.Helper()
	repoDir := filepath.Join(l.base, "repos", repo)
	worktreeDir := filepath.Join(l.base, "worktrees", worktree)
	os.MkdirAll(repoDir, 0o755)
	os.MkdirAll(filepath.Dir(worktreeDir), 0o755)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"},
		{"worktree", "add", "-q", "-b", "feat-" + worktree, worktreeDir, "HEAD"}} {
		l.git(repoDir, args...)
	}
	return repoDir, worktreeDir
}

func (l *labelCase) git(dir string, args ...string) {
	l.t.Helper()
	command := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c",
		"commit.gpgsign=false"}, args...)...)
	command.Dir = dir
	command.Env = gokit.With(l.env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := command.CombinedOutput(); err != nil {
		l.t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// in runs fn with lane-heavy started in cwd.
func (l *labelCase) in(cwd string, fn func()) {
	l.cwd = cwd
	defer func() { l.cwd = "" }()
	fn()
}

// waiter starts lane-heavy in cwd running a command that appends label to order and waits until its marker is there.
func (l *labelCase) waiter(cwd string, env ...string) *exec.Cmd {
	var waiter *exec.Cmd
	l.in(cwd, func() { waiter, _, _ = l.start([]string{"--", "true"}, env...) })
	marker := filepath.Join(l.dir, "waiting", fmt.Sprintf("%d.json", waiter.Process.Pid))
	waitFor(l.t, "the waiter's marker", func() bool { return exists(marker) })
	return waiter
}

// gitTrap is a PATH whose git logs its call and fails.
func (l *labelCase) gitTrap() (string, string) {
	dir := filepath.Join(l.base, "git-trap")
	os.MkdirAll(dir, 0o755)
	log := filepath.Join(l.base, "git-status-calls.log")
	os.WriteFile(filepath.Join(dir, "git"), []byte(fmt.Sprintf("#!/bin/sh\necho \"git $*\" >> '%s'\nexit 99\n", log)),
		0o755)
	path, _ := gokit.Lookup(l.env, "PATH")
	return "PATH=" + dir + ":" + path, log
}

func labelsOf(row map[string]any) []any {
	return []any{row["pid"], row["pane"], row["lane"], row["project"]}
}

func linesMatching(text, pattern string) []string {
	var out []string
	expression := regexp.MustCompile(pattern)
	for _, line := range strings.Split(text, "\n") {
		if expression.MatchString(line) {
			out = append(out, line)
		}
	}
	return out
}

// test_herdr_slots_and_waiters_record_lane_and_project_from_worktrees
func TestHerdrSlotsAndWaitersRecordLaneAndProjectFromWorktrees(t *testing.T) {
	l := newLabels(t)
	_, holderTree := l.repoAndWorktree("falcon-repo", "wt-01")
	sub := filepath.Join(holderTree, "packages", "api")
	os.MkdirAll(sub, 0o755)
	_, waiterTree := l.repoAndWorktree("osprey-repo", "wt-02")
	herdrLog := filepath.Join(l.base, "herdr.log")
	fake := filepath.Join(l.base, "bin", "herdr")
	os.MkdirAll(filepath.Dir(fake), 0o755)
	os.WriteFile(fake, []byte(fmt.Sprintf("#!/bin/sh\necho \"herdr $*\" >> '%s'\n", herdrLog)), 0o755)
	herdr := []string{"HERDR_BIN_PATH=" + fake, "HERDR_SOCKET_PATH=" + filepath.Join(l.base, "herdr.sock")}
	var holder *exec.Cmd
	l.in(sub, func() {
		holder = l.hold(nil, append(herdr, "HERDR_PANE_ID=w1:p7", "LOOMATIC_LANE=lane-falcon")...)
	})
	waiter := l.waiter(waiterTree, append(herdr, "HERDR_PANE_ID=w2:p3", "LOOMATIC_LANE=lane-osprey")...)
	trap, trapLog := l.gitTrap()
	report := l.status(trap)
	want(t, labelsOf(rows(report, "slots")[0]), []any{holder.Process.Pid, "w1:p7", "lane-falcon", "falcon-repo"})
	want(t, len(rows(report, "waiting")), 1)
	want(t, labelsOf(rows(report, "waiting")[0]), []any{waiter.Process.Pid, "w2:p3", "lane-osprey", "osprey-repo"})
	text := l.run([]string{"status"}, trap)
	want(t, text.code, 0)
	slot := linesMatching(text.stdout, fmt.Sprintf(`slot 1\s+pid %d\b`, holder.Process.Pid))
	want(t, len(slot), 1)
	has(t, slot[0], "lane-falcon")
	has(t, slot[0], "falcon-repo")
	waiting := linesMatching(text.stdout, fmt.Sprintf(`\bpid %d\b`, waiter.Process.Pid))
	want(t, len(waiting), 1)
	has(t, waiting[0], "lane-osprey")
	has(t, waiting[0], "osprey-repo")
	if exists(trapLog) {
		t.Fatal("status spawned git")
	}
	os.WriteFile(filepath.Join(l.base, "release"), nil, 0o644)
	waitDone(t, holder, 10*time.Second)
	waitDone(t, waiter, 15*time.Second)
	want(t, waiter.ProcessState.ExitCode(), 0)
	data, _ := os.ReadFile(herdrLog)
	panes := map[string][]string{} // each pane's calls in order (the two processes' calls interleave)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			t.Fatalf("herdr call %q in %q", line, data)
		}
		panes[fields[3]] = append(panes[fields[3]], line)
	}
	held := func(pane string) []string { // the slot it held (#147)
		return []string{"herdr pane report-metadata " + pane + " --source lane-heavy --title heavy: slot 1/1 " +
			"--state-label working=heavy: slot 1/1",
			"herdr pane report-metadata " + pane + " --source lane-heavy --clear-title --clear-state-labels"}
	}
	want(t, panes, map[string][]string{"w1:p7": held("w1:p7"), "w2:p3": append([]string{
		"herdr pane report-metadata w2:p3 --source lane-heavy --title heavy: queued (1 slots busy) " +
			"--state-label working=heavy: queued",
		"herdr pane report-metadata w2:p3 --source lane-heavy --clear-title --clear-state-labels"}, held("w2:p3")...)})
}

// test_outside_lane_and_non_git_directory_status_records_clean_empty_labels
func TestOutsideLaneAndNonGitDirectoryStatusRecordsCleanEmptyLabels(t *testing.T) {
	l := newLabels(t)
	plain := filepath.Join(l.base, "plain-work")
	os.Mkdir(plain, 0o755)
	var holder *exec.Cmd
	l.in(plain, func() { holder = l.hold(nil, "HERDR_PANE_ID=w1:p9") })
	busy := rows(l.status(), "slots")[0]
	lane, hasLane := busy["lane"]
	project, hasProject := busy["project"]
	if !hasLane || (lane != nil && lane != "") || !hasProject || (project != nil && project != "") {
		t.Fatal(busy)
	}
	text := l.run([]string{"status"})
	want(t, text.code, 0)
	slot := linesMatching(text.stdout, fmt.Sprintf(`slot 1\s+pid %d\b`, holder.Process.Pid))
	want(t, len(slot), 1)
	lacks(t, slot[0], "None")
	lacks(t, slot[0], "<nil>")
}

// test_slot_exports_lane_heavy_threads_hint_and_help_documents_it
func TestSlotExportsLaneHeavyThreadsHintAndHelpDocumentsIt(t *testing.T) {
	l := newLabels(t)
	cores := Cores()
	probe := []string{"sh", "-c", `printf '%s|%s|%s|%s|%s\n' "${LANE_HEAVY_SLOT-None}" "${LANE_HEAVY_THREADS-None}" ` +
		`"${OMP_NUM_THREADS-None}" "${RAYON_NUM_THREADS-None}" "${MAKEFLAGS-None}"`}
	defaultMax := max(2, int(math.RoundToEven(float64(cores)/4)))
	for _, c := range []struct {
		env       string
		effective int
	}{{"1", 1}, {"2", 2}, {strconv.Itoa(cores + 5), cores + 5}, {"", defaultMax}} {
		done := l.run(append([]string{"--"}, probe...), "LANE_HEAVY_MAX="+c.env)
		want(t, done.code, 0)
		want(t, strings.TrimSpace(done.stdout),
			fmt.Sprintf("1|%d|None|None|None", max(1, cores/c.effective)))
	}
	self, _ := os.Executable()
	nested := l.run(append([]string{"--", self, "--"}, probe...), "LANE_HEAVY_MAX=2")
	want(t, nested.code, 0)
	want(t, strings.TrimSpace(nested.stdout), fmt.Sprintf("1|%d|None|None|None", max(1, cores/2)))
	helped := l.run([]string{"--help"})
	want(t, helped.code, 0)
	has(t, helped.stdout, "LANE_HEAVY_THREADS")
}
