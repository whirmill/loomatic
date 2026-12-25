package lane

// #407, PR 6 after its re-review: a cleanup of a worktree removed by hand refuses a locked worktree, its branch checked
// out in another worktree (added with --force) and a lane recorded in its path; whether the path is a link is judged
// under the start admission lock; a lane record that cannot be read or names no working directory refuses, and so
// does a multiplexer answer without a pane list; `lane help all` lists cleanup and its help says a worker lane is
// refused.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestALaneCleanupOfAWorktreeRemovedByHandRefusesALockAnotherCheckoutOrALaneThere(t *testing.T) {
	osTest(t, "its process fixture (closedWriter: newForwardWriter) starts in each subtest of its table")
	for _, test := range []struct {
		name          string
		before, after func(t *testing.T, v *forwardWriter)
		said          string
	}{
		{"a locked worktree", func(t *testing.T, v *forwardWriter) {
			gitIn(t, "-C", v.repo, "worktree", "lock", "--reason", "on a volume not mounted", v.tree)
		}, func(t *testing.T, v *forwardWriter) {},
			"TREE is gone on box2 but locked there (git worktree lock: on a volume not mounted?)"},
		{"its branch added elsewhere with --force, the gone one not pruned", func(t *testing.T, v *forwardWriter) {},
			func(t *testing.T, v *forwardWriter) {
				// zz-: git lists it after the gone wt-feat-x (by their names), where a first match stops
				gitIn(t, "-C", v.repo, "worktree", "add", "-q", "--force", v.base+"/zz-other", "feat/x")
			}, "TREE is gone on box2, but its branch feat/x is checked out in BASE/zz-other there (moved?)"},
		{"a lane recorded in its path", func(t *testing.T, v *forwardWriter) {},
			func(t *testing.T, v *forwardWriter) { v.peerLane("fix-s", v.tree, map[string]any{"pane_id": nil}) },
			"cannot tell whether lane fix-s still works in TREE on box2 (its record names no pane)"},
		{"a live lane recorded below its path", func(t *testing.T, v *forwardWriter) {},
			func(t *testing.T, v *forwardWriter) {
				os.Remove(v.base + "/gone") // the fake's mark of fix-x's closed pane: fix-s's is live
				v.peerLane("fix-s", v.tree+"/sub", nil)
			}, "lane fix-s works in TREE on box2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			v, other, _ := closedWriter(t)
			if fetched := v.fetch(other); fetched.code != 0 {
				t.Fatal(fetched)
			}
			test.before(t, v)
			other, env := v.goneHere(other)
			test.after(t, v)
			refused := v.lane([]string{"cleanup", "fix-x", "--repo", other}, env...)
			said := strings.NewReplacer("TREE", v.tree, "BASE", v.base).Replace(test.said)
			if refused.code == 0 || !strings.Contains(refused.stderr, said) || !strings.Contains(refused.stderr, "nothing removed") ||
				len(leftBehindHere(t, v.lanes)) != 1 {
				t.Fatal(said, refused)
			}
		})
	}
}

func TestALaneCleanupRefusesALaneRecordThereThatCannotBeReadOrNamesNoDirectoryOrAPaneListWithoutPanes(t *testing.T) {
	osTest(t, "its process fixture (closedWriter: newForwardWriter) starts in each subtest of its table")
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, w *forwardWriter) []string
		said  string
	}{
		{"a record that cannot be read", func(t *testing.T, w *forwardWriter) []string {
			os.MkdirAll(w.peer+"/fix-s/.meta", 0o755)
			os.WriteFile(w.peer+"/fix-s/.meta/lane.json", []byte("{not json"), 0o644)
			return nil
		}, "cannot tell whether lane fix-s works in TREE on box2 (its record PEER/fix-s/.meta/lane.json cannot be read)"},
		{"a record that names no working directory", func(t *testing.T, w *forwardWriter) []string {
			w.peerLane("fix-s", "", map[string]any{"cwd": nil})
			return nil
		}, "cannot tell whether lane fix-s works in TREE on box2 (its record names no working directory)"},
		{"a multiplexer answer without a pane list", func(t *testing.T, w *forwardWriter) []string {
			w.peerLane("fix-s", w.tree, nil)
			return []string{"FAKE_BAD_PANE_LIST=1"}
		}, "cannot tell whether lane fix-s still works in TREE on box2 (its herdr panes cannot be listed)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, local, commit := closedWriter(t)
			if fetched := w.fetch(local); fetched.code != 0 {
				t.Fatal(fetched)
			}
			extra := test.setup(t, w)
			refused := w.lane([]string{"cleanup", "fix-x", "--repo", local}, append(extra, gitEnv...)...)
			said := strings.NewReplacer("TREE", w.tree, "PEER", w.peer).Replace(test.said)
			if refused.code == 0 || !strings.Contains(refused.stderr, said) || !strings.Contains(refused.stderr, "nothing removed") {
				t.Fatal(said, refused)
			}
			w.kept(commit, refused)
		})
	}
}

func TestARexHostCleanupRefusesALaneThereWhenRexAnswersWithoutASessionList(t *testing.T) {
	r := newRemoteRex(t)
	repo, tree := r.tmp+"/box2-repo", r.tmp+"/wt-feat-x"
	gitRepo(t, repo, "")
	local := fetchRepos(t, repo, tree, r.tmp)
	writeScript(t, r.bin+"/wt", fakeWT)
	env := append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...)
	if started := r.lane([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Fatal(started)
	}
	commitIn(t, tree, "work")
	if closed := r.lane([]string{"close", "fix-rx", "--force"}, env...); closed.code != 0 {
		t.Fatal(closed)
	}
	if fetched := r.lane([]string{"fetch", "fix-rx", "--repo", local}, env...); fetched.code != 0 {
		t.Fatal(fetched)
	}
	os.MkdirAll(r.peerLanes+"/fix-s/.meta", 0o755)
	writeJSONFile(t, r.peerLanes+"/fix-s/.meta/lane.json", map[string]any{"cwd": tree, "pane_id": "p9", "backend": "rex"})
	refused := r.lane([]string{"cleanup", "fix-rx", "--repo", local}, append([]string{"FAKE_REX_PEER_BAD_LS=1"}, env...)...)
	if refused.code == 0 || !strings.Contains(refused.stderr, "cannot tell whether lane fix-s still works in "+tree+" on box2 (its rex "+
		"panes cannot be listed)") || !exists(tree) || len(leftBehindHere(t, r.lanes)) != 1 {
		t.Fatal(refused)
	}
}

func TestALaneCleanupThereJudgesALinkUnderItsAdmissionLock(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	// Hold box2's start admission lock, start the forwarded check, swap the worktree for a link to it while the check
	// waits for the lock, then release it: the check must see the link.
	lockDir := filepath.Join(w.peer, ".admission")
	os.MkdirAll(lockDir, 0o755)
	fd, err := syscall.Open(filepath.Join(lockDir, "lock"), syscall.O_WRONLY|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	moved := w.base + "/moved-feat-x"
	run := w.forwardedCleanupDuring(map[string]any{"path": w.tree, "branch": "feat/x", "remove": false}, func(pid int) {
		// the check reached the lock: it opened the lock file, then polls it (#523)
		var failure error
		if !waitUntil(30*time.Second, func() bool {
			held, err := holdsOpen(pid, filepath.Join(lockDir, "lock"))
			failure = err
			return held || err != nil
		}) || failure != nil {
			t.Errorf("the forwarded check never opened the admission lock (%v)", failure)
		}
		if err := os.Rename(w.tree, moved); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(moved, w.tree); err != nil {
			t.Error(err)
		}
		syscall.Flock(fd, syscall.LOCK_UN)
	})
	said := w.tree + " on box2 is a link, never followed: nothing removed; the record is kept"
	if run.code == 0 || !strings.Contains(run.stderr, said) {
		t.Fatal(said, run)
	}
	if !exists(moved) || revOf(t, w.repo, "refs/heads/feat/x") != commit || len(leftBehindHere(t, w.lanes)) != 1 {
		t.Fatal("a refused cleanup removed something", run)
	}
}

// forwardedCleanupDuring is forwardedCleanup with during run (given its process's pid) while the forwarded cleanup
// runs.
func (w *forwardWriter) forwardedCleanupDuring(spec map[string]any, during func(pid int)) laneRun {
	w.t.Helper()
	envelope, _ := json.Marshal(map[string]any{"argv": []any{"cleanup", "fix-x"}, "nonce": strings.Repeat("ab", 16),
		"caller": map[string]any{"machine": "mac", "target": "box2"}, "payload": spec})
	var run laneRun
	w.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		command := exec.Command(w.laneBin, "forwarded", "--interface", "4")
		command.Env = w.env(append([]string{"XDG_STATE_HOME=" + filepath.Dir(w.peer), "HOME=" + w.peerHome, "FAKE_ON_PEER=1",
			"HERDR_PANE_ID="}, gitEnv...)...)
		command.Stdin = strings.NewReader(string(envelope) + "\n")
		var out, errOut strings.Builder
		command.Stdout, command.Stderr = &out, &errOut
		if err := command.Start(); err != nil {
			w.t.Fatal(err)
		}
		during(command.Process.Pid)
		err := command.Wait()
		run = laneRun{0, out.String(), errOut.String()}
		if exit, ok := err.(*exec.ExitError); ok {
			run.code = exit.ExitCode()
		} else if err != nil {
			w.t.Fatal(err)
		}
	})
	return run
}

func TestLaneHelpAllListsCleanupAndItsHelpSaysAWorkerLaneIsRefused(t *testing.T) {
	for _, name := range CommandHelpOrder {
		if !strings.Contains(Synopsis, "  lane "+name+" ") {
			t.Errorf("lane help all's synopsis has no lane %s", name)
		}
	}
	document := fileText(gokit.RepoPath(t, "docs/orchestration.md"))
	section := document[strings.Index(document, "- **`lane cleanup <lane>"):]
	section = section[:strings.Index(section, "\n\n")]
	for where, text := range map[string]string{"lane cleanup --help": CommandHelp["cleanup"], "docs/orchestration.md": section} {
		if !strings.Contains(text, "Refused inside a worker lane.") {
			t.Errorf("%s does not say a worker lane is refused", where)
		}
	}
}
