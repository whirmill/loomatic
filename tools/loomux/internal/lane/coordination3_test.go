package lane

// tools/mux/tests/lane/test_lane_coordination.py, part 3: start --wt-branch, one writer per worktree, --force, the
// loomux-job checks and the budget hint.

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

func (l *lifecycle) withWT() (string, []string) {
	writeScript(l.t, l.bin+"/wt", fakeWT)
	repo := gitRepo(l.t, l.base+"/repo", "")
	return repo, []string{"FAKE_WT_DIR=" + l.base}
}

func (l *lifecycle) wtCalls() []string {
	var found []string
	for _, line := range strings.Split(fileText(l.calls), "\n") {
		if strings.HasPrefix(line, "wt ") {
			found = append(found, line)
		}
	}
	return found
}

func TestStartWtBranchCreatesTheWorktreeAndRefusesASecondWriter(t *testing.T) {
	l := newLifecycle(t)
	repo, env := l.withWT()
	realRepo := realPath(repo)
	first := l.start("lane-t", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x", "--base", "origin/main"}, env...)
	tree := l.base + "/wt-feat-x"
	if first.code != 0 || !strings.Contains(first.stdout, "worktree: created feat/x at "+tree+" from main") ||
		strings.Join(l.wtCalls(), "|") != "wt -C "+realRepo+" switch --create feat/x --base origin/main --no-cd --no-hooks --format json" ||
		l.record("lane-t")["cwd"] != tree || !strings.Contains(strings.Join(l.callsOf("tab create"), "\n"), "--cwd "+tree) {
		t.Fatal(first)
	}
	if l.statusRows(env...)["lane-t"]["branch"] != "feat/x" || !strings.Contains(l.lane([]string{"status"}, env...).stdout, "  branch: feat/x") {
		t.Fatal("status branch")
	}
	second := l.start("lane-t2", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...)
	if second.code != 1 || !strings.Contains(second.stderr, "lane lane-t already works in "+tree+": one writer per worktree") ||
		exists(l.lanes()+"/lane-t2/.meta/lane.json") {
		t.Fatal(second)
	}
	if shared := l.start("lane-t3", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x", "--share-cwd"}, env...); shared.code != 0 ||
		l.statusRows(env...)["lane-t3"]["branch"] != "feat/x" {
		t.Fatal(shared)
	}
	if bad := l.start("lane-t4", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "-x"}, env...); bad.code == 0 {
		t.Error(bad)
	}
}

func TestForceLiftsOnlyTheCapNeverATakenNameOrWorktree(t *testing.T) {
	l := newLifecycle(t)
	repo, env := l.withWT()
	if first := l.start("lane-t", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...); first.code != 0 {
		t.Fatal(first)
	}
	tree := l.base + "/wt-feat-x"
	tabs := len(l.callsOf("tab create"))
	if same := l.start("lane-t", l.cwdArgs("claude", "--force"), env...); same.code != 1 || !strings.Contains(same.stderr, "a lane named lane-t is already recorded") {
		t.Fatal(same)
	}
	sameTree := l.start("lane-t2", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x", "--force"}, env...)
	if sameTree.code != 1 || !strings.Contains(sameTree.stderr, "lane lane-t already works in "+tree+": one writer per worktree") ||
		exists(l.lanes()+"/lane-t2/.meta/lane.json") || len(l.callsOf("tab create")) != tabs {
		t.Fatal(sameTree)
	}
	if other := l.start("lane-o", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/y", "--force"}, append(env, "FAKE_BUDGET=1")...); other.code != 0 ||
		!strings.Contains(other.stdout, "at the cap, started with --force") {
		t.Error(other)
	}
}

func TestAWriterCheckedBeforeAnotherWritersPaneExistedIsRefusedAfterItsClaim(t *testing.T) {
	l := newLifecycle(t)
	repo, env := l.withWT()
	tree := l.base + "/wt-feat-x"
	l.started("lane-o")
	gate := l.base + "/wt-gate"
	held := l.spawn([]string{"start", "lane-b", "--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, append(env, "FAKE_WT_GATE="+gate)...)
	if !waitUntil(20*time.Second, func() bool { return exists(gate+".reached") || !held.running() }) || !exists(gate+".reached") {
		t.Fatal("never reached the gate", held.wait(t, time.Second))
	}
	if first := l.start("lane-a", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...); first.code != 0 {
		t.Fatal(first)
	}
	os.WriteFile(gate, nil, 0o644)
	done := held.wait(t, 30*time.Second)
	if done.code != 1 || !strings.Contains(done.stderr, "lane lane-a already works in "+tree+": one writer per worktree") ||
		exists(l.lanes()+"/lane-b/.meta/lane.json") {
		t.Fatal(done)
	}
	if closed := l.lane([]string{"close", "lane-a", "--force"}); closed.code != 0 {
		t.Fatal(closed)
	}
	if again := l.start("lane-b", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...); again.code != 0 {
		t.Error(again)
	}
}

func TestARunningJobInTheWorktreeKeepsItFromAnotherWriter(t *testing.T) {
	l := newLifecycle(t)
	repo, env := l.withWT()
	tree := l.base + "/wt-feat-x"
	os.MkdirAll(tree+"/src", 0o755)
	os.Symlink(tree, l.base+"/link")
	pid := detachedSleep(t)
	writeJob(t, l.base+"/xdg", "build", "some-other-lane", "running", "herdr", pid, "", 60, map[string]any{"summary": "pnpm test", "cwd": l.base + "/link/src"})
	refused := l.start("lane-t", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...)
	if refused.code != 1 || !strings.Contains(refused.stderr, "loomux-job build (herdr, running in "+l.base+"/link/src; stop: LOOMUX_BACKEND=herdr loomux-job "+
		"stop build) already works in "+tree+": one writer per worktree") || exists(l.lanes()+"/lane-t/.meta/lane.json") || len(l.callsOf("tab create")) != 0 {
		t.Fatal(refused)
	}
	writeJob(t, l.base+"/xdg", "build", "some-other-lane", "failed", "herdr", 0, "", 60, map[string]any{"cwd": l.base + "/link/src"})
	if started := l.start("lane-t", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Error(started)
	}
}

func TestAMuxJobStatusThatCannotAnswerKeepsTheWorktreeFromAWriter(t *testing.T) {
	l := newLifecycle(t)
	repo, env := l.withWT()
	tree := l.base + "/wt-feat-x"
	jobs := l.base + "/xdg/loomux-job/herdr"
	os.MkdirAll(jobs, 0o755)
	os.WriteFile(jobs+"/bad.json", []byte("not json"), 0o644)
	refused := l.start("lane-t", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...)
	if refused.code != 1 || !strings.Contains(refused.stderr, "cannot tell whether a loomux-job works in "+tree+" (loomux-job status (herdr) failed (exit 1): ") ||
		!strings.Contains(refused.stderr, "one writer per worktree. Pick another --wt-branch") || strings.Contains(refused.stderr, "panic") ||
		exists(l.lanes()+"/lane-t/.meta/lane.json") || len(l.callsOf("tab create")) != 0 {
		t.Fatal(refused)
	}
	if warned := l.start("lane-r", l.cwdArgs("claude")); warned.code != 0 || !strings.Contains(warned.stdout, "warning: cannot tell whether a loomux-job works in "+l.realCwd()+" (") {
		t.Fatal(warned)
	}
	os.Remove(jobs + "/bad.json")
	if started := l.start("lane-t", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Error(started)
	}
}

func TestJobRowsFailsClosedWhenMuxJobCannotAnswer(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	jobs := state + "/loomux-job/herdr"
	os.MkdirAll(jobs, 0o755)
	saved := jobStatus
	t.Cleanup(func() { jobStatus = saved })
	jobStatus = func(string) (int, string, string, error) { t.Fatal("asked"); return 0, "", "", nil }
	if rows, err := JobRows(); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	os.WriteFile(jobs+"/build.json", []byte("{}"), 0o644)
	answer := func(code int, out string) func(string) (int, string, string, error) {
		return func(string) (int, string, string, error) { return code, out, "boom", nil }
	}
	for _, test := range []struct {
		run  func(string) (int, string, string, error)
		said string
	}{{answer(1, ""), "failed (exit 1): boom"}, {answer(0, "garbage"), "failed: "}, {answer(0, `{"jobs": {}}`), "failed (exit 0): boom"},
		{func(string) (int, string, string, error) { return 0, "", "", errors.New("no such file") }, "no such file"}} {
		jobStatus = test.run
		if _, err := JobRows(); err == nil || !strings.Contains(errText(err), test.said) {
			t.Errorf("%q: %v", test.said, err)
		}
	}
	data, _ := json.Marshal(map[string]any{"jobs": []any{map[string]any{"name": "build", "state": "running", "cwd": "/x"}, "junk"}})
	jobStatus = answer(0, string(data))
	rows, err := JobRows()
	if err != nil || len(rows) != 1 || !sameRecord(rows[0], pyjson.NewObject("name", "build", "state", "running", "cwd", "/x", "backend", "herdr")) {
		t.Error(rows, err)
	}
}

func TestStartWtBranchTracksABranchOnlyOriginHas(t *testing.T) {
	l := newLifecycle(t)
	writeScript(t, l.bin+"/wt", fakeWT)
	upstream := gitRepo(t, l.base+"/upstream", "")
	gitIn(t, "-C", upstream, "commit", "-q", "--allow-empty", "-m", "init")
	repo := l.base + "/repo"
	gitIn(t, "clone", "-q", upstream, repo)
	for _, branch := range []string{"feat/r", "feat/s"} {
		gitIn(t, "-C", upstream, "branch", branch)
	}
	env := []string{"FAKE_WT_DIR=" + l.base, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	realRepo := realPath(repo)
	refused := l.start("lane-r0", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/r", "--base", "origin/main"}, env...)
	if refused.code != 1 || !strings.Contains(refused.stderr, "--wt-branch feat/r exists on origin (origin/feat/r) and --base origin/main names another base: "+
		"two candidate bases") || len(l.wtCalls()) != 0 || exists(l.lanes()+"/lane-r0/.meta/lane.json") {
		t.Fatal(refused)
	}
	first := l.start("lane-r", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/r"}, env...)
	if first.code != 0 || !strings.Contains(first.stdout, "worktree: created feat/r at "+l.base+"/wt-feat-r from origin/feat/r, tracking origin/feat/r") ||
		strings.Join(l.wtCalls(), "|") != "wt -C "+realRepo+" switch feat/r --no-cd --no-hooks --format json" {
		t.Fatal(first, l.wtCalls())
	}
	same := l.start("lane-s", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/s", "--base", "origin/feat/s"}, env...)
	if same.code != 0 || !strings.Contains(same.stdout, "from origin/feat/s, tracking origin/feat/s") ||
		lastOf(l.wtCalls()) != "wt -C "+realRepo+" switch feat/s --no-cd --no-hooks --format json" {
		t.Fatal(same)
	}
	fresh := l.start("lane-n", []string{"--kind", "claude", "--cwd", repo, "--wt-branch", "feat/new"}, env...)
	if fresh.code != 0 || !strings.Contains(fresh.stdout, "worktree: created feat/new at "+l.base+"/wt-feat-new from main, no upstream") ||
		lastOf(l.wtCalls()) != "wt -C "+realRepo+" switch --create feat/new --no-cd --no-hooks --format json" {
		t.Error(fresh)
	}
}

func TestAStartOverTheLaneBudgetNamesTheIdleLanes(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-1")
	refused := l.start("lane-2", l.cwdArgs("claude"), "FAKE_BUDGET=1")
	if refused.code != 1 || !strings.Contains(refused.stderr, "Idle or done lanes there: lane-1 (idle") || !strings.Contains(refused.stderr, "lane close <name>") {
		t.Error(refused)
	}
}
