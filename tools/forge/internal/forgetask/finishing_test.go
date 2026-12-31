package forgetask

// tools/forge/test_forge_task.py's ForgeTaskTests, one to one: finish (machines, post-merge, checks, branches,
// develop and the promotion PR).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestFinishSuccess(t *testing.T) {
	f := newFixture(t)
	result := f.finishAt(f.head[:12])
	code(t, result, 0)
	truth(t, f.called("pr", "ready", "9"))
	truth(t, f.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", f.head))
	state := f.state()
	merged := f.mergedOID()
	equal(t, issue(state, "7")["state"], "CLOSED")
	equal(t, state["status"], jsonMap{"ITEM_I_7": "opt_done"})
	equal(t, f.git(f.main, "rev-parse", "HEAD"), merged)
	truth(t, !f.exists(f.feat))
	truth(t, f.called("wt", "-C", f.main, "remove", "--foreground", "--no-delete-branch", "feat/x"), f.calls())
	equal(t, f.git(f.main, "rev-parse", "feat/x"), f.head)
	notContains(t, result.stdout, "Mirror")
}

func TestFinishWithoutSavedMachinesOnlyFastForwardsHere(t *testing.T) {
	f := newFixture(t)
	result := f.finish()
	code(t, result, 0)
	notContains(t, result.stdout, "Machine")
	equal(t, result.stderr, "")
	truth(t, f.called("loomux", "hosts", "--json", "--timeout=30"), f.calls())
	truth(t, !f.anyCall(func(c []string) bool { return c[0] == "ssh" }))
}

func TestFinishTwoMachinesOneWithTheCheckout(t *testing.T) {
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m2", "Sources/x/other", true}}, nil)
	f.git(filepath.Join(base, "home-m2/Sources/x/other"), "remote", "set-url", "origin", "git@github.com:x/other.git")
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	equal(t, f.git(filepath.Join(base, "home-m1/Sources/o/r"), "rev-parse", "HEAD"), merged)
	// The merge commit and the feature commit.
	contains(t, result.stdout, "Machine  m1: ~/Sources/o/r: main fast-forwarded 2 commits (origin/main)\n")
	contains(t, result.stdout, "Machine  m2: skipped (no checkout of github.com/o/r under ~/Sources or at "+f.main+")\n")
	for _, call := range f.callsWith("ssh") {
		equal(t, call[1:5], []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=5"}, call)
		truth(t, strings.HasPrefix(call[len(call)-1], "zsh -lc "), call)
	}
	truth(t, !f.exists(f.feat)) // the worktree is still removed after the machines step
}

func TestFinishFindsCheckoutsUnderEachMachinesSourcesRoot(t *testing.T) {
	// m1 keeps its clones elsewhere (SOURCES_ROOT); m2 has the same relative clone under ~/Sources, which m1's
	// search must not need.
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Code/o/r", true}, {"m2", "Code/o/r", true}}, map[string]string{"m1": "Code"})
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	equal(t, f.git(filepath.Join(base, "home-m1/Code/o/r"), "rev-parse", "HEAD"), merged)
	contains(t, result.stdout, "Machine  m1: ~/Code/o/r: main fast-forwarded 2 commits (origin/main)\n")
	contains(t, result.stdout, "Machine  m2: skipped (no checkout of github.com/o/r under ~/Sources or at "+f.main+")\n")
	truth(t, f.git(filepath.Join(base, "home-m2/Code/o/r"), "rev-parse", "HEAD") != merged)
}

// Acceptance (#443): a GitLab subgroup's checkout on a saved machine is found at its origin's depth under that
// machine's sources root (its group directory named otherwise), by normalized origin; a shallower clone of the same
// origin and one inside another checkout's working tree are not.
func TestFinishFindsASubgroupCheckoutAtItsOriginsDepth(t *testing.T) {
	f := newFixture(t)
	base := f.machinesOf("git@gitlab.com:g/sub/r.git", []machineSpec{{"m1", "Sources/g-dir/sub/r", true},
		{"m2", "Sources/g/r", true}, {"m3", "Sources/o/outer", true}}, nil)
	outer := filepath.Join(base, "home-m3/Sources/o/outer")
	f.git(outer, "remote", "set-url", "origin", "git@github.com:o/outer.git")
	f.git(base, "clone", "-q", "git@gitlab.com:g/sub/r.git", filepath.Join(outer, "r"))
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	contains(t, result.stdout, "Machine  m1: ~/Sources/g-dir/sub/r: main fast-forwarded 2 commits (origin/main)\n")
	equal(t, f.git(filepath.Join(base, "home-m1/Sources/g-dir/sub/r"), "rev-parse", "HEAD"), merged)
	for _, label := range []string{"m2", "m3"} {
		contains(t, result.stdout, "Machine  "+label+": skipped (no checkout of gitlab.com/g/sub/r under ~/Sources or at "+
			f.main+")\n")
	}
	truth(t, f.git(filepath.Join(base, "home-m2/Sources/g/r"), "rev-parse", "HEAD") != merged)
	truth(t, f.git(filepath.Join(outer, "r"), "rev-parse", "HEAD") != merged)
}

func TestFinishReachesThisMachinesBackendFirstAndEachSSHTargetOnce(t *testing.T) {
	// With Rex chosen here: m1 is a Rex host and a Herdr machine (one line, as the Rex host); m2 is only a Herdr
	// machine; box3 has no ssh:// endpoint, and m-off is disabled in Rex.
	f := newFixture(t)
	f.setenv("LOOMUX_BACKEND", "rex")
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m2", "Sources/o/r", true}}, nil)
	writeJSON(filepath.Join(base, "rex-hosts.json"), []any{
		jsonMap{"label": "m1", "endpoints": []any{"m1.tail1234.ts.net", "ssh://user@m1"}, "added_from": "mac"},
		jsonMap{"label": "box3", "endpoints": []any{"box3.tail1234.ts.net"}},
		jsonMap{"label": "m-off", "endpoints": []any{"ssh://user@m-off"}, "enabled": false}})
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	for _, label := range []string{"m1", "m2"} {
		equal(t, f.git(filepath.Join(base, "home-"+label+"/Sources/o/r"), "rev-parse", "HEAD"), merged)
	}
	contains(t, result.stdout, "Machine  m1: ~/Sources/o/r: main fast-forwarded 2 commits (origin/main)\n")
	contains(t, result.stdout, "Machine  m2 (Herdr machine): ~/Sources/o/r: main fast-forwarded 2 commits (origin/main)\n")
	contains(t, result.stdout, "Machine  box3: skipped (no ssh:// endpoint to drive it over SSH (endpoints: "+
		"box3.tail1234.ts.net))\n")
	contains(t, result.stdout, "Machine  m-off: skipped (disabled in Rex)\n")
	equal(t, strings.Count(result.stdout, "Machine  "), 4)
	truth(t, strings.Index(result.stdout, "Machine  m1:") < strings.Index(result.stdout, "Machine  m2 (Herdr machine):"))
	// The registry itself (rex hosts --autostart=false --timeout=10s) is mux's: tools/mux's test_mux_hosts.
	truth(t, f.called("loomux", "hosts", "--json", "--timeout=30"))
}

func TestFinishUnreachableDisabledAndToollessMachinesAreOneLineEach(t *testing.T) {
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", false}, {"m-down", "", true}, {"m-off", "Sources/o/r", true}}, nil)
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Machine  m1: skipped (git-ff-default not installed there)\n")
	contains(t, result.stdout, "Machine  m-down: skipped (unreachable: ssh: connect to host user@m-down")
	contains(t, result.stdout, "Machine  m-off: skipped (disabled in Herdr)\n")
	equal(t, strings.Count(result.stdout, "Machine  "), 3)
	merged := f.mergedOID()
	for _, label := range []string{"m1", "m-off"} {
		truth(t, f.git(filepath.Join(base, "home-"+label+"/Sources/o/r"), "rev-parse", "HEAD") != merged)
	}
	truth(t, !f.anyCall(func(c []string) bool { return c[0] == "ssh" && slices.Contains(c, "user@m-off") }))
}

func TestFinishRunsThePostMergeCommandHereAndOnEachMachine(t *testing.T) {
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m2", "Sources/x/other", true}}, nil)
	f.git(filepath.Join(base, "home-m2/Sources/x/other"), "remote", "set-url", "origin", "git@github.com:x/other.git")
	f.postMerge(`pwd >> "$HOME/post-merge-ran"; echo; echo synced`, 60)
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	log := "~/.cache/forge-task/post-merge-" + merged[:12] + ".log"
	contains(t, result.stdout, "PostMerge here: post-merge ok: synced; log "+filepath.Join(base, ".cache/forge-task")+
		"/post-merge-"+merged[:12]+".log\n")
	equal(t, strings.Fields(f.read(filepath.Join(base, "post-merge-ran"))), []string{f.main})
	contains(t, result.stdout, "Machine  m1: ~/Sources/o/r: main fast-forwarded 3 commits (origin/main); post-merge ok; "+
		"log "+log+"\n")
	contains(t, f.read(filepath.Join(base, "home-m1", log[2:])), "synced")
	equal(t, strings.Fields(f.read(filepath.Join(base, "home-m1/post-merge-ran"))),
		[]string{filepath.Join(base, "home-m1/Sources/o/r")})
	contains(t, result.stdout, "Machine  m2: skipped (no checkout")
	truth(t, !f.exists(filepath.Join(base, "home-m2/post-merge-ran")))
}

func TestAFailingPostMergeIsReportedNeverFatal(t *testing.T) {
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.postMerge("echo broke; exit 3", 60)
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "PostMerge here: post-merge failed (exit 3): broke; log ")
	contains(t, result.stdout, "; post-merge failed (exit 3); log ~/.cache/forge-task/")
	truth(t, !f.exists(f.feat)) // finish carried on to the worktree step
	merged := f.mergedOID()
	contains(t, f.read(filepath.Join(base, "home-m1/.cache/forge-task/post-merge-"+merged[:12]+".log")), "broke")
}

func TestAPendingPostMergeIsAWarning(t *testing.T) {
	f := newFixture(t)
	f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.postMerge("echo 'PENDING (needs sudo in an interactive run): yay -S --noconfirm btop'; exit 75", 60)
	result := f.finish()
	code(t, result, 0)
	pending := "post-merge pending (exit 75: steps left for an interactive run, see the log)"
	contains(t, result.stdout, "PostMerge here: "+pending+": PENDING (needs sudo in an interactive run): yay -S "+
		"--noconfirm btop; log ")
	contains(t, result.stdout, "; "+pending+"; log ~/.cache/forge-task/")
	notContains(t, result.stdout, "post-merge failed")
}

// app is a run of the fixture for the tests that call one step directly (the Python's load_tool tests).
func (f *fixture) app() *app {
	a := newApp(Deps{Environ: f.env, Dir: f.feat, Stdout: os.Stdout, Stderr: os.Stderr, Sleep: func(time.Duration) {}})
	a.settings()
	return a
}

// eachWatchdog runs body against the target's Go watchdog (its installed forge-task).
func eachWatchdog(t *testing.T, body func(t *testing.T, f *fixture, home string)) {
	f := newFixture(t)
	home := filepath.Join(f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil), "home-m1")
	body(t, f, home)
}

// withoutForgeTask makes the fixture's machines Loomatic machines from before forge-task was installed: git-ff-default
// but no forge-task.
func (f *fixture) withoutForgeTask() {
	f.t.Helper()
	must(f.t, os.Remove(filepath.Join(f.base, "remote-bin/forge-task")))
}

func TestRemotePostMergeSelectsFirstPinnedCheckoutAndKeepsOutputInLog(t *testing.T) {
	eachWatchdog(t, func(t *testing.T, f *fixture, home string) {
		folder := "Sources/o/checkout's name $(false)"
		first, later := filepath.Join(home, folder), filepath.Join(home, "later")
		f.git(f.base, "clone", "-q", f.origin, first)
		f.git(f.base, "clone", "-q", f.origin, later)
		log := fmt.Sprintf(postMergeLog, f.initial[:12])
		command := "pwd > \"$HOME/remote-cwd\"\nprintf '%s\\n' 'private command output'; printf '%s\\n' 'private stderr' >&2"
		a := f.app()
		ran := a.machinePostMerge("user@m1", []string{f.feat, first, later}, f.initial, PostMerge{command, 10})
		equal(t, ran, "post-merge ok; log "+log)
		equal(t, strings.TrimSpace(f.read(filepath.Join(home, "remote-cwd"))), first)
		// The log holds this run's output only, then the status footer, and only its owner reads it.
		equal(t, f.read(filepath.Join(home, log[2:])), "private command output\nprivate stderr\n\n[forge-task] exit 0\n")
		info, err := os.Stat(filepath.Join(home, log[2:]))
		must(t, err)
		equal(t, info.Mode().Perm(), os.FileMode(0o600))
		// A later run at the same merge starts the log afresh.
		equal(t, a.machinePostMerge("user@m1", []string{first}, f.initial, PostMerge{"echo again", 10}),
			"post-merge ok; log "+log)
		equal(t, f.read(filepath.Join(home, log[2:])), "again\n\n[forge-task] exit 0\n")
		equal(t, a.machinePostMerge("user@m1", []string{f.feat}, f.initial, PostMerge{"false", 10}),
			"post-merge skipped (no checkout there is at the merge)")
		equal(t, a.machinePostMerge("user@m1", []string{first}, f.initial, PostMerge{"bad\x00cmd", 10}),
			"post-merge skipped (invalid supervisor input)")
	})
}

func TestRemotePostMergeSkipsWithoutAUsablePSSnapshot(t *testing.T) {
	eachWatchdog(t, func(t *testing.T, f *fixture, home string) {
		ps := filepath.Join(f.base, "remote-bin/ps")
		f.write(ps, "#!/bin/sh\n: > \"$HOME/ps-probed\"\nprintf 'private unusable snapshot\\n'\n")
		must(t, os.Chmod(ps, 0o755))
		line := f.app().machinePostMerge("user@m1", []string{filepath.Join(home, "Sources/o/r")}, f.initial,
			PostMerge{`touch "$HOME/post-merge-ran"`, 900})
		truth(t, f.exists(filepath.Join(home, "ps-probed")), "the remote supervisor did not invoke the fixture ps")
		equal(t, line, "post-merge skipped (process observation via ps unavailable)")
		truth(t, !f.exists(filepath.Join(home, "post-merge-ran")))
	})
}

func TestRemotePostMergeGivesTermHandlerTimeToRollBack(t *testing.T) {
	eachWatchdog(t, func(t *testing.T, f *fixture, home string) {
		// The command ends only through its handler: foreground sleeps (each dies of the group's SIGTERM, then the
		// handler runs), never `sleep & wait`, whose wait can end with the killed sleep and let the shell exit before
		// it runs its handler; bounded at 120 s, past any timeout here, should the watchdog never signal it.
		command := `trap 'sleep 0.15; print -r -- restored > rolled-back; exit 0' TERM; : > armed; ` +
			`i=0; while [ $i -lt 120 ]; do sleep 1; i=$((i+1)); done`
		checkout := filepath.Join(home, "Sources/o/r")
		a := f.app()
		// The drain ends as soon as the handler exits: a generous grace costs nothing and never cuts a slow handler.
		a.postMergeGrace = 30
		line, timeout := armedPostMerge(t, filepath.Join(checkout, "armed"), func(timeout int) string {
			removeAll(t, filepath.Join(checkout, "rolled-back"))
			return a.machinePostMerge("user@m1", []string{checkout}, f.initial, PostMerge{command, float64(timeout)})
		})
		equal(t, line, fmt.Sprintf("post-merge timed out after %d s and was stopped (SIGTERM); log %s",
			timeout, fmt.Sprintf(postMergeLog, f.initial[:12])))
		equal(t, strings.TrimSpace(f.read(filepath.Join(checkout, "rolled-back"))), "restored")
	})
}

func TestRemotePostMergeKillsDescendantEvenAfterCommandLeaderExits(t *testing.T) {
	eachWatchdog(t, func(t *testing.T, f *fixture, home string) {
		checkout := filepath.Join(home, "Sources/o/r")
		// The descendant ignores SIGTERM and outlives the command's leader, which exits at once.
		command := `sh -c 'trap "" TERM; echo $$ > descendant; exec sleep 60' & ` +
			`while [ ! -s descendant ]; do sleep 0.01; done; touch leader-exited`
		a := f.app()
		a.postMergeGrace = 1
		line, timeout := armedPostMerge(t, filepath.Join(checkout, "leader-exited"), func(timeout int) string {
			removeAll(t, filepath.Join(checkout, "descendant"))
			return a.machinePostMerge("user@m1", []string{checkout}, f.initial, PostMerge{command, float64(timeout)})
		})
		truth(t, f.exists(filepath.Join(checkout, "leader-exited")))
		contains(t, line, fmt.Sprintf("post-merge timed out after %d s and was killed (SIGKILL after 1 s of SIGTERM "+
			"grace)", timeout))
		pid := strings.TrimSpace(f.read(filepath.Join(checkout, "descendant")))
		state, _ := exec.Command("ps", "-p", pid, "-o", "state=").Output()
		text := strings.TrimSpace(string(state))
		truth(t, text == "" || strings.HasPrefix(text, "Z"), "descendant is still alive: "+text)
	})
}

// armedPostMerge is run's line and command timeout for the first run whose command reached marker (set its signal
// handling up) before the watchdog's timeout signalled it. The timeout counts from before the shell starts, so a
// loaded machine can start the command too late for any fixed one: 2 s, then doubled up to 32 s while the marker is
// missing, each run logged. A run that reached the marker is the one the test judges, whatever its outcome.
func armedPostMerge(t *testing.T, marker string, run func(timeout int) string) (string, int) {
	t.Helper()
	for timeout := 2; ; timeout *= 2 {
		removeAll(t, marker)
		line := run(timeout)
		if _, err := os.Stat(marker); err == nil || timeout >= 32 {
			return line, timeout
		}
		t.Logf("the command did not reach %s within its %d s timeout (%s); again with a longer one", marker, timeout,
			line)
	}
}

func removeAll(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

func TestRemotePostMergeSSHBudgetAndWatchdogSurvivesLauncherHUP(t *testing.T) {
	eachWatchdog(t, func(t *testing.T, f *fixture, home string) {
		// The handler waits for the test's disconnect, so the watchdog (draining the group within its grace) is still
		// at work when the launcher gets its SIGHUP; the drain ends as soon as the handler exits. The command ends only
		// through its handler (foreground sleeps, never `sleep & wait`: see the rollback test).
		command := `trap 'while [ ! -e disconnected ]; do sleep 0.05; done; touch after-disconnect; exit 0' TERM; ` +
			`touch ready-to-disconnect; i=0; while [ $i -lt 120 ]; do sleep 1; i=$((i+1)); done`
		a := f.app()
		a.postMergeGrace = 30
		ready := filepath.Join(f.main, "ready-to-disconnect")
		var launcher *exec.Cmd
		var exited chan error
		// The command timeout counts from before the shell starts: 2 s, doubled up to 32 s while a loaded machine
		// started the command too late to set its trap (the launcher then ends with the watchdog, no ready marker).
		for timeout := 2; ; timeout *= 2 {
			var targets, scripts []string
			var budgets []float64
			a.sshHook = func(target, s string, timeout float64) (*result, error) {
				targets, scripts, budgets = append(targets, target), append(scripts, s), append(budgets, timeout)
				return nil, stopf("private transport diagnostics")
			}
			line := a.machinePostMerge("user@m1", []string{f.main}, f.initial, PostMerge{command, float64(timeout)})
			for index, target := range targets {
				equal(t, target, "user@m1")
				truth(t, budgets[index] >= float64(timeout)+2*a.postMergeGrace+30, budgets[index])
			}
			equal(t, line, "post-merge unconfirmed (SSH failed or timed out; log "+
				fmt.Sprintf(postMergeLog, f.initial[:12])+")")
			notContains(t, line, "private transport diagnostics")
			// Simulate loss of the channel-side shell and launcher, without SSH or host login rc files: the machine's
			// PATH (its forge-task).
			removeAll(t, ready)
			launcher = exec.Command("zsh", "-flc", scripts[len(scripts)-1])
			launcher.Env = gokitWith(f.env, "PATH="+gokit.SystemPath(append([]string{filepath.Join(f.base, "remote-bin")},
				filepath.SplitList(pathOf(f.env))...)...))
			launcher.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			must(t, launcher.Start())
			defer func(launcher *exec.Cmd) { _ = launcher.Process.Kill() }(launcher)
			exited = make(chan error, 1)
			go func(launcher *exec.Cmd, exited chan<- error) { exited <- launcher.Wait() }(launcher, exited)
			gone := false
			for limit := time.Now().Add(60 * time.Second); !f.exists(ready) && !gone && time.Now().Before(limit); {
				select {
				case err := <-exited:
					exited <- err
					gone = true
				case <-time.After(10 * time.Millisecond):
				}
			}
			// A launcher still running after 60 s without the marker is judged now, never overlapped by a retry.
			if f.exists(ready) || !gone || timeout >= 32 {
				break
			}
			t.Logf("the command did not reach its ready marker within its %d s timeout; again with a longer one", timeout)
		}
		truth(t, f.exists(ready))
		must(t, syscall.Kill(-launcher.Process.Pid, syscall.SIGHUP))
		select {
		case err := <-exited:
			exit, ok := err.(*exec.ExitError)
			truth(t, ok && exitCode(exit.ProcessState) == -int(syscall.SIGHUP), err)
		case <-time.After(60 * time.Second):
			t.Fatal("the launcher outlived its SIGHUP")
		}
		f.write(filepath.Join(f.main, "disconnected"), "")
		log := filepath.Join(f.base, fmt.Sprintf(postMergeLog, f.initial[:12])[2:])
		for limit := time.Now().Add(60 * time.Second); time.Now().Before(limit); {
			if data, _ := os.ReadFile(log); strings.Contains(string(data), "[forge-task] ") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		truth(t, f.exists(filepath.Join(f.main, "after-disconnect")))
		contains(t, f.read(log), "[forge-task] timeout-term")
	})
}

func pathOf(env []string) string { value, _ := lookupEnv(env, "PATH"); return value }

func gokitWith(env []string, entries ...string) []string {
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		env = withEnv(env, key, value)
	}
	return env
}

func TestAPostMergeThatIgnoresSIGTERMIsKilledAndFinishContinues(t *testing.T) {
	// The timeout counts from the shell's start, before it ignores SIGTERM: 1 s, doubled up to 8 s while a loaded
	// machine left the shell no time to (no armed marker), each on a fresh fixture since finish removes the worktree.
	for timeout := 1; ; timeout *= 2 {
		f := newFixture(t)
		armed := filepath.Join(t.TempDir(), "armed")
		f.setenv("FORGE_TEST_ARMED", armed)
		f.setenv("FORGE_TASK_POST_MERGE_GRACE_S", "1")
		f.postMerge(`trap '' TERM; : > "$FORGE_TEST_ARMED"; sleep 30; echo late`, timeout)
		started := time.Now()
		result := f.finish()
		if !f.exists(armed) && timeout < 8 {
			t.Logf("the command did not ignore SIGTERM within its %d s timeout; again with a longer one", timeout)
			continue
		}
		truth(t, time.Since(started) < time.Duration(timeout+19)*time.Second,
			"finish waited for the command it should have killed")
		code(t, result, 0)
		contains(t, result.stdout, fmt.Sprintf("PostMerge here: timed out after %d s and was killed (SIGKILL, it ignored "+
			"SIGTERM for 1 s); log ", timeout))
		truth(t, !f.exists(f.feat)) // finish carried on to the worktree step
		return
	}
}

func TestAPostMergeThatHonoursSIGTERMIsStopped(t *testing.T) {
	f := newFixture(t)
	a := f.app()
	line := a.postMergeHere(&Repo{Slug: "o/r", Remote: "origin", Top: f.main, PostMerge: &PostMerge{"sleep 30", 0.5}},
		f.main, strings.Repeat("a", 40))
	truth(t, strings.HasPrefix(line, "PostMerge here: timed out after 0.5 s and was stopped (SIGTERM); log "), line)
}

// Ctrl-C while the local [post_merge] runs (in its own session, so it never sees the terminal's SIGINT) stops its
// process group at once and finish exits 130, instead of waiting out the command's timeout.
func TestAnInterruptStopsTheLocalPostMergeGroupAndFinishExits130(t *testing.T) {
	f := newFixture(t)
	group := filepath.Join(t.TempDir(), "group")
	// The shell leads the group (Setsid); a background child shares it.
	f.postMerge(`sleep 30 & echo "$$" > "$FORGE_TEST_GROUP.tmp"; mv "$FORGE_TEST_GROUP.tmp" "$FORGE_TEST_GROUP"; wait`, 20)
	f.setenv("FORGE_TEST_GROUP", group)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan run, 1)
	f.inStep()
	go func() {
		var stdout, stderr bytes.Buffer
		code := Main([]string{"finish", "9", "--head", f.head},
			Deps{Context: ctx, Environ: f.env, Dir: f.feat, Stdout: &stdout, Stderr: &stderr, Sleep: func(time.Duration) {}})
		done <- run{code, stdout.String(), stderr.String()}
	}()
	pgid := 0
	for deadline := time.Now().Add(60 * time.Second); pgid == 0; time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(group); err == nil {
			pgid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		select {
		case result := <-done:
			t.Fatalf("finish ended before the post-merge started: %+v", result)
		default:
		}
		truth(t, time.Now().Before(deadline), "the post-merge never started")
	}
	cancelled := time.Now()
	cancel()
	select {
	case result := <-done:
		truth(t, time.Since(cancelled) < 10*time.Second, "finish waited for the post-merge after the interrupt")
		code(t, result, 130)
	case <-time.After(40 * time.Second):
		t.Fatal("finish did not return after the interrupt")
	}
	gone := false
	for deadline := time.Now().Add(5 * time.Second); !gone && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		gone = errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
	}
	if !gone {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	truth(t, gone, "the post-merge's process group outlived the interrupt")
}

// An interrupt ends a poll's wait at once (the default sleep watches the context), with no read after it.
func TestAnInterruptEndsAPollWaitAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := newApp(Deps{Context: ctx, Environ: []string{"PATH=/nonexistent"}})
	a.settings()
	a.pollSeconds = 20
	reads := 0
	started := time.Now()
	_, err := poll(a, func() (int, error) { reads++; cancel(); return reads, nil }, func(int) bool { return false })
	truth(t, time.Since(started) < 5*time.Second, "the poll slept through the interrupt")
	truth(t, errors.Is(err, context.Canceled), err)
	equal(t, reads, 1)
}

func TestThePostMergeGraceDefaultsTo60SAndCanBeOverridden(t *testing.T) {
	// 60 s lets a command that rolls back on SIGTERM (the bootstrap install) finish before SIGKILL.
	for _, entry := range []struct {
		value string
		set   bool
		grace float64
	}{{"", false, 60}, {"", true, 60}, {"5", true, 5}} {
		env := []string{"HOME=/nonexistent"}
		if entry.set {
			env = append(env, "FORGE_TASK_POST_MERGE_GRACE_S="+entry.value)
		}
		a := newApp(Deps{Environ: env})
		a.settings()
		equal(t, a.postMergeGrace, entry.grace, entry.value)
	}
}

func TestMachineListingAndSSHMirrorHerdrShared(t *testing.T) {
	// The Python compared forge's listing and SSH argv with tools/mux/lib/herdr_shared.py (forge-task is installed on
	// its own); the Go port pins the same rows and argv here (herdr_shared's own suite pins its side): shorter bounds on
	// purpose (ConnectTimeout 5, keepalives 10 s x 2) and a connection of its own.
	f := newFixture(t)
	writeJSON(filepath.Join(f.base, "machines.json"), []any{
		jsonMap{"id": "m1", "label": "m1", "target": "user@m1", "enabled": true},
		jsonMap{"id": "m-off", "label": "m-off", "target": "user@off", "enabled": false},
		jsonMap{"id": "m3", "target": "user@m3"}})
	lines, err := f.app().fastForwardMachines(&Repo{Slug: "o/r", Remote: "origin", Top: f.main}, f.main, "")
	must(t, err)
	equal(t, lines, []string{"Machine  m1: skipped (origin is not a network remote, so no checkout there can be matched)",
		"Machine  m-off: skipped (disabled in Herdr)",
		"Machine  m3: skipped (origin is not a network remote, so no checkout there can be matched)"})
	a := f.app()
	f.setenv("PATH", pathOf(f.env))
	writeJSON(filepath.Join(f.base, "ssh-hosts.json"), jsonMap{})
	a.environ = f.env
	_, _ = a.ssh("user@m1", shellJoin([]string{"git-ff-default", "a b", "--x"}), 5, "", false)
	calls := f.callsWith("ssh")
	equal(t, calls[len(calls)-1], []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o",
		"ServerAliveInterval=10", "-o", "ServerAliveCountMax=2", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"user@m1", "zsh -lc 'git-ff-default '\"'\"'a b'\"'\"' --x'"})
}

func TestFinishWithALocalOriginMatchesNoMachine(t *testing.T) {
	f := newFixture(t)
	writeJSON(filepath.Join(f.base, "machines.json"), []any{jsonMap{"label": "m1", "target": "u@m1", "enabled": true}})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Machine  m1: skipped (origin is not a network remote")
	truth(t, !f.anyCall(func(c []string) bool { return c[0] == "ssh" }))
}

func TestGHAgentHintIsDroppedFromPassedThroughOutput(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"checks": "garbage"})
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "cannot read checks: boom")
	notContains(t, result.stderr, "hint:")
	notContains(t, result.stderr, "event listen")
}

func TestStripGHHintKeepsEverythingElse(t *testing.T) {
	hint := "hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, " +
		"use this instead of polling:\n    gh event listen --resource o/r#9 --event pr\n" +
		"  - See `gh event listen --help` for other event types.\n" +
		"  - Event subscriptions are in preview and may not be enabled for your account.\n"
	equal(t, stripGHHint("before\n"+hint+"  indented after\nafter\n"), "before\n  indented after\nafter\n")
	equal(t, stripGHHint(hint), "")
	equal(t, stripGHHint("hint: something else\nx\n"), "hint: something else\nx\n")
}

func TestFinishKeepsAWorktreeARunningMuxJobUses(t *testing.T) {
	// A running loomux-job of any owner whose cwd lies inside the feature worktree: finish merges, then keeps the
	// worktree; once the job ended, finish again removes it.
	f := newFixture(t)
	spec := filepath.Join(f.base, "mux-job.json")
	jobs, _ := json.Marshal(jsonMap{"jobs": []any{jsonMap{"name": "build", "backend": "herdr", "state": "running",
		"summary": "pnpm test", "cwd": filepath.Join(f.feat, "src"), "owner_lane": "some-lane"}}})
	writeJSON(spec, jsonMap{"rex": jsonMap{"code": 127, "stdout": ""}, "herdr": jsonMap{"code": 0, "stdout": string(jobs)}})
	kept := f.finish()
	code(t, kept, 1)
	contains(t, kept.stderr, "the worktree "+f.feat+" is in use by loomux-job build (herdr, running in "+
		filepath.Join(f.feat, "src")+"; stop it with LOOMUX_BACKEND=herdr loomux-job stop build, or wait for it); it was kept")
	truth(t, f.exists(f.feat))
	truth(t, !f.called("wt"))
	truth(t, f.called("pr", "merge"))
	done, _ := json.Marshal(jsonMap{"jobs": []any{jsonMap{"name": "build", "state": "done",
		"cwd": filepath.Join(f.feat, "src")}}})
	writeJSON(spec, jsonMap{"rex": jsonMap{"code": 127, "stdout": ""}, "herdr": jsonMap{"code": 0, "stdout": string(done)}})
	again := f.finish()
	code(t, again, 0)
	truth(t, !f.exists(f.feat))
}

func TestFinishRefusesHeadMismatchAndDirtyWorktree(t *testing.T) {
	f := newFixture(t)
	result := f.finishAt(f.initial)
	code(t, result, 1)
	contains(t, result.stderr, "not the reviewed --head")
	f.write(filepath.Join(f.feat, "stray.txt"), "x\n")
	result = f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "not clean")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
}

func check(name, bucket string) jsonMap { return jsonMap{"name": name, "state": "X", "bucket": bucket} }

func TestFinishRefusesPendingFailedSkippedAndMissingChecks(t *testing.T) {
	f := newFixture(t)
	for _, bucket := range []string{"pending", "fail", "cancel", "skipping"} {
		f.update(jsonMap{"checks": []any{check("gate", "pass"), check("ci", bucket)}})
		result := f.finish()
		code(t, result, 1)
		contains(t, result.stderr, "ci: "+bucket)
	}
	f.update(jsonMap{"checks": nil})
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "no checks at all")
	truth(t, !f.called("pr", "merge"))
	truth(t, f.called("pr", "ready", "9"))
	result = f.finish("--allow-no-checks")
	code(t, result, 0)
	contains(t, result.stdout, "accepted with --allow-no-checks")
}

func TestFinishWithoutRequiredChecksStillBlocksSkipped(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"checks": []any{check("required-checks-pr", "pass"), check("frontend", "skipping")}})
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "pending, failed, canceled and skipped block")
	contains(t, result.stderr, "frontend: skipping")
	truth(t, !f.called("pr", "merge"))
}

func TestFinishRequiredPassAndOthersSkippingMerges(t *testing.T) {
	f := newFixture(t)
	f.config("required_checks = [\"required-checks-pr\"]\n", false, "")
	f.update(jsonMap{"checks": []any{check("required-checks-pr", "pass"), check("secret-scan", "pass"),
		check("frontend", "skipping"), check("backend", "skipping")}})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "required required-checks-pr passed; other checks: 1 passed, 2 skipped")
	equal(t, pr(f.state())["state"], "MERGED")
}

func TestFinishRequiredSkippingOrMissingStops(t *testing.T) {
	f := newFixture(t)
	f.config("required_checks = [\"required-checks-pr\"]\n", false, "")
	for _, entry := range []struct {
		checks any
		line   string
	}{{[]any{check("required-checks-pr", "skipping")}, "required-checks-pr: skipping"},
		{[]any{check("required-checks-pr", "pending")}, "required-checks-pr: pending"},
		{[]any{check("frontend", "pass")}, "required-checks-pr: missing"},
		{nil, "required-checks-pr: missing"}} {
		f.update(jsonMap{"checks": entry.checks})
		result := f.finish("--allow-no-checks")
		code(t, result, 1)
		contains(t, result.stderr, "required checks (required_checks in .agents/forge.toml) missing or not passing")
		contains(t, result.stderr, entry.line)
		notContains(t, result.stderr, "non-required")
	}
	truth(t, !f.called("pr", "merge"))
}

// A check whose name is not a str never stands in for the required check of the same text: it is missing (the
// Python's set of names keeps 123 apart from "123"), and an unhashable name is the Python's TypeError.
func TestARequiredCheckIsNotMatchedByANonStringName(t *testing.T) {
	f := newFixture(t)
	f.config("required_checks = [\"123\"]\n", false, "")
	f.update(jsonMap{"checks": []any{jsonMap{"name": 123, "state": "X", "bucket": "skipping"}}})
	result := f.finish("--allow-no-checks")
	code(t, result, 1)
	contains(t, result.stderr, "required checks (required_checks in .agents/forge.toml) missing or not passing")
	contains(t, result.stderr, "123: missing")
	f.update(jsonMap{"checks": []any{jsonMap{"name": []any{"123"}, "state": "X", "bucket": "pass"}}})
	result = f.finish("--allow-no-checks")
	code(t, result, 1)
	contains(t, result.stderr, "unexpected TypeError: cannot use 'list' as a set element (unhashable type: 'list')")
	truth(t, !f.called("pr", "merge"))
}

func TestFinishRequiredPassButNonRequiredFailedStops(t *testing.T) {
	f := newFixture(t)
	f.config("required_checks = [\"required-checks-pr\"]\n", false, "")
	for _, bucket := range []string{"fail", "cancel", "pending"} {
		f.update(jsonMap{"checks": []any{check("required-checks-pr", "pass"), check("frontend", "skipping"),
			check("lint", bucket)}})
		result := f.finish()
		code(t, result, 1)
		contains(t, result.stderr, "non-required checks pending, failed or canceled")
		contains(t, result.stderr, "lint: "+bucket)
		notContains(t, result.stderr, "required checks (required_checks")
		notContains(t, result.stderr, "frontend")
	}
	truth(t, !f.called("pr", "merge"))
}

func TestFinishRejectsAMalformedRequiredChecks(t *testing.T) {
	f := newFixture(t)
	for _, value := range []string{`"required-checks-pr"`, "[]", `[""]`} {
		f.config("required_checks = "+value+"\n", false, "")
		result := f.finish()
		code(t, result, 1)
		contains(t, result.stderr, "required_checks must be a non-empty list")
	}
}

// otherClone pushes a later commit onto feat/x from another clone; it returns that commit.
func (f *fixture) otherClone() string {
	other := filepath.Join(f.base, "other")
	f.git(f.base, "clone", "-q", "-b", "feat/x", f.origin, other)
	f.write(filepath.Join(other, "late.txt"), "late\n")
	f.git(other, "add", "late.txt")
	f.git(other, "commit", "-qm", "late")
	f.git(other, "push", "-q", "origin", "feat/x")
	return f.git(other, "rev-parse", "HEAD")
}

func TestFinishKeepsARemoteBranchThatMovedPastHead(t *testing.T) {
	f := newFixture(t)
	moved := f.otherClone()
	result := f.finish("--delete-branches")
	code(t, result, 0)
	contains(t, result.stdout, "remote kept (moved past --head)")
	equal(t, strings.Fields(f.git(f.main, "ls-remote", "origin", "refs/heads/feat/x"))[0], moved)
}

func TestTheRemoteBranchDeletionIsOnePushLeasedOnHead(t *testing.T) {
	// A push lands between any read of the remote and the deletion: the read says --head, the remote has moved. Only
	// a deletion conditional on --head in the push itself keeps it.
	f := newFixture(t)
	moved := f.otherClone()
	realGit, err := lookPath("git", f.env)
	must(t, err)
	shim := filepath.Join(f.base, "git-shim")
	pushes := filepath.Join(f.base, "pushes")
	f.write(filepath.Join(shim, "git"), "#!/bin/sh\n[ \"$1\" = push ] && printf '%s\\n' \"$*\" >> "+shellQuote(pushes)+
		"\nexec "+shellQuote(realGit)+" \"$@\"\n")
	must(t, os.Chmod(filepath.Join(shim, "git"), 0o755))
	a := f.app()
	a.environ = withEnv(f.env, "PATH", shim+":"+pathOf(f.env))
	a.remoteSHASeam = func(remote, branch, cwd string) (string, error) {
		if !f.exists(pushes) { // a stale read before the push: the remote still at --head
			return f.head, nil
		}
		return a.remoteSHA(remote, branch, cwd)
	}
	lines, err := a.removeWorktree(&Repo{Slug: "o/r", Remote: "origin", Top: f.main}, "feat/x", f.head, "", f.main, true)
	must(t, err)
	equal(t, strings.Split(strings.TrimSpace(f.read(pushes)), "\n"),
		[]string{"push --force-with-lease=refs/heads/feat/x:" + f.head + " origin :refs/heads/feat/x"})
	equal(t, strings.Fields(f.git(f.main, "ls-remote", "origin", "refs/heads/feat/x"))[0], moved)
	contains(t, lines[len(lines)-1], "remote kept (moved past --head)")
}

func TestFinishRefusesDeleteBranchOnMerge(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { state["repo"].(jsonMap)["deleteBranchOnMerge"] = true })
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "--delete-branches was not given")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
}

func TestFinishStopsOnUncheckedBoxesThenResumes(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) {
		state["autoclose"] = false
		issue(state, "7")["body"] = "- [x] one\n- [ ] two\n"
	})
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "unchecked boxes")
	equal(t, issue(f.state(), "7")["state"], "OPEN")
	truth(t, !f.called("issue", "close"))
	truth(t, f.exists(f.feat))
	f.edit(func(state jsonMap) { issue(state, "7")["body"] = "- [x] one\n- [x] two\n" })
	result = f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "already merged")
	contains(t, result.stdout, "closed (all boxes checked)")
	equal(t, len(f.callsWith("pr", "merge")), 1)
}

func TestFinishDeleteBranches(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { state["repo"].(jsonMap)["deleteBranchOnMerge"] = true })
	result := f.finish("--delete-branches")
	code(t, result, 0)
	truth(t, f.called("wt", "-C", f.main, "remove", "--foreground", "feat/x"))
	equal(t, f.git(f.main, "ls-remote", "origin", "refs/heads/feat/x"), "")
	contains(t, result.stdout, "Branch   local deleted; remote deleted or absent")
}

func TestFinishStopsOnRequestedChangesBeforeReadyAndMerge(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { pr(state)["reviewDecision"] = "CHANGES_REQUESTED" })
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "review decision is CHANGES_REQUESTED")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
}

// develop sets `develop = "develop"` in main's policy (plus extra), a develop branch on origin at main and PR 9 into
// it; with worktree, a local develop worktree too (its path, else "").
func (f *fixture) develop(worktree bool, extra string) string {
	f.config("develop = \"develop\"\n"+extra, false, "")
	f.git(f.main, "push", "-q", "origin", "main:develop")
	f.edit(func(state jsonMap) { pr(state)["baseRefName"] = "develop" })
	if !worktree {
		return ""
	}
	path := filepath.Join(f.base, "dev")
	f.git(f.main, "fetch", "-q", "origin")
	f.git(f.main, "worktree", "add", "-q", "-b", "develop", path, "origin/develop")
	return path
}

func TestFinishIntoDevelopMergesWithoutChecksIssuesMachinesOrPostMerge(t *testing.T) {
	// required_checks and the post_merge belong to the promotion PR into main, not to a PR into develop.
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	dev := f.develop(true, "required_checks = [\"pr-gate\"]\n")
	f.postMerge(`touch "$HOME/post-merge-ran"`, 60)
	mainBefore := f.git(f.origin, "rev-parse", "refs/heads/main")
	f.update(jsonMap{"checks": nil})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Checks   none reported (none required into the develop branch)\n")
	truth(t, f.called("pr", "ready", "9"))
	truth(t, f.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", f.head))
	state := f.state()
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/main"), mainBefore)
	equal(t, f.git(dev, "rev-parse", "HEAD"), merged)
	equal(t, f.git(f.main, "rev-parse", "HEAD"), mainBefore, "the default worktree is not fast-forwarded")
	contains(t, result.stdout, "Develop  develop == origin/develop == "+merged[:12]+" in "+dev+"\n")
	contains(t, result.stdout, "Promote  the change reaches main with the stage's promotion PR (develop -> main)")
	equal(t, issue(state, "7")["state"], "OPEN")
	equal(t, state["status"], jsonMap{})
	notContains(t, result.stdout, "PostMerge")
	notContains(t, result.stdout, "Machine")
	truth(t, !f.anyCall(func(c []string) bool { return c[0] == "ssh" || c[0] == "loomux" }), f.calls())
	truth(t, !f.exists(filepath.Join(base, "post-merge-ran")))
	truth(t, !f.exists(f.feat))
}

// integratedStep is a [status] table naming the step finish applies after a merge into develop.
const integratedStep = "[status]\nintegrated = \"Ready to release\"\n"

// developStatus is develop without a worktree, with the [status] table after the policy's top-level keys.
func (f *fixture) developStatus(table string) {
	f.develop(false, "")
	f.config("", false, "develop = \"develop\"\n"+config+table)
}

func TestFinishIntoDevelopSetsTheIntegratedStatusOnClosingAndReferredIssues(t *testing.T) {
	f := newFixture(t)
	f.developStatus(integratedStep)
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		pr(state)["body"] = "Work.\n\nRefs #8\n"
	})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Issue    #7 Work: Ready to release\n")
	contains(t, result.stdout, "Issue    #8 Work: Ready to release\n")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_rel", "ITEM_I_8": "opt_rel"})
	equal(t, issue(f.state(), "7")["state"], "OPEN")
	truth(t, !f.called("issue", "close"))
}

func TestFinishIntoDevelopReadsTheBodysClosingKeywordsGitHubIgnores(t *testing.T) {
	// GitHub links no issue of a PR into a non-default branch: closingIssuesReferences is empty there.
	f := newFixture(t)
	f.developStatus(integratedStep)
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		copyIssue(state, "9", "Elsewhere")
		pr(state)["closingIssuesReferences"] = []any{}
		pr(state)["body"] = "Work.\n\nResolves other/repo#9\nThis closes #9 in prose.\n\nCloses #7\nfixes #8\n"
	})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Issue    #7 Work: Ready to release\n")
	contains(t, result.stdout, "Issue    #8 Work: Ready to release\n")
	notContains(t, result.stdout, "Issue    #9")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_rel", "ITEM_I_8": "opt_rel"})
}

func TestFinishIntoDevelopLeavesTheStatusOfAClosedIssue(t *testing.T) {
	// A rerun after the promotion must not move a Done issue back.
	f := newFixture(t)
	f.developStatus(integratedStep)
	f.edit(func(state jsonMap) { issue(state, "7")["state"] = "CLOSED" })
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Issue    #7 not open; Status left as it is\n")
	equal(t, statusOf(f), jsonMap{})
}

func TestFinishIntoDevelopReportsAFailingIntegratedStatusAndKeepsTheMerge(t *testing.T) {
	f := newFixture(t)
	f.developStatus("[status]\nintegrated = \"Shipped\"\n")
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		pr(state)["body"] = "Refs #404\nRefs #8\n"
	})
	result := f.finish()
	code(t, result, 0)
	for _, number := range []string{"7", "8"} {
		contains(t, result.stdout, "Issue    #"+number+" Status 'Shipped' not set: Project 'Work' has no Status option")
	}
	contains(t, result.stdout, "Issue    #404 Status 'Shipped' not set: ")
	contains(t, result.stdout, "Promote  ")
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), f.mergedOID())
	equal(t, statusOf(f), jsonMap{})
	truth(t, !f.exists(f.feat))
}

func TestFinishIntoDevelopSkipsAnOverRangeNumberAndKeepsTheMerge(t *testing.T) {
	f := newFixture(t)
	f.developStatus(integratedStep)
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		pr(state)["body"] = "Fixes #12345678901234567890\n\nRefs #0\n\nRefs #98765432109876543210\nRefs #8\n"
	})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Issue    #7 Work: Ready to release\n")
	contains(t, result.stdout, "Issue    #8 Work: Ready to release\n")
	contains(t, result.stdout, "Promote  ")
	notContains(t, result.stdout, "Issue    #0")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_rel", "ITEM_I_8": "opt_rel"})
	truth(t, !f.exists(f.feat))
}

func TestFinishIntoDevelopReadsNoReferredIssueFromCodeOrComments(t *testing.T) {
	// Only #8 is a reference: every other number would move an unrelated issue.
	f := newFixture(t)
	f.developStatus(integratedStep)
	f.edit(func(state jsonMap) {
		for _, number := range []string{"8", "9", "10", "11", "12", "13", "14"} {
			copyIssue(state, number, "Task "+number)
		}
		pr(state)["closingIssuesReferences"] = []any{}
		pr(state)["body"] = "Refs #8\n\n```\nRefs #7\n```\n<!-- Refs #9 -->\nwrite `Refs #10` here\n" +
			"Refs\n\n    code\n\n#11\nRefs #12abc\n\n    Refs #13\nRefs\n#14\n"
	})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Issue    #8 Work: Ready to release\n")
	equal(t, statusOf(f), jsonMap{"ITEM_I_8": "opt_rel"})
}

func TestFinishIntoDevelopReportsAnAmbiguousProjectPerIssueAndKeepsTheMerge(t *testing.T) {
	f := newFixture(t)
	f.developStatus(integratedStep)
	f.update(jsonMap{"projects": []any{project(), project()}})
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		pr(state)["body"] = "Refs #8\n"
	})
	result := f.finish()
	code(t, result, 0)
	for _, number := range []string{"7", "8"} {
		contains(t, result.stdout, "Issue    #"+number+" Status 'Ready to release' not set: o/r links several Projects")
	}
	contains(t, result.stdout, "Promote  ")
	equal(t, statusOf(f), jsonMap{})
	truth(t, !f.exists(f.feat))
}

func TestFinishIntoDevelopWithoutTheStepOrAProjectSetsNoStatus(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(f *fixture)
		asks  bool // whether GitHub is asked for the Project at all
	}{
		"no step": {func(f *fixture) { f.develop(false, "") }, false},
		"no issues": {func(f *fixture) {
			f.developStatus(integratedStep)
			f.edit(func(state jsonMap) { pr(state)["closingIssuesReferences"] = []any{} })
		}, false},
		"no project": {func(f *fixture) {
			f.developStatus(integratedStep)
			f.update(jsonMap{"projects": []any{}})
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			c.setup(f)
			result := f.finish()
			code(t, result, 0)
			notContains(t, result.stdout, "Issue    #")
			equal(t, statusOf(f), jsonMap{})
			equal(t, f.called("api", "graphql"), c.asks, "asked for the Project")
			truth(t, !f.called("issue", "view"))
		})
	}
}

func TestFinishIntoMainDoesNotApplyTheIntegratedStep(t *testing.T) {
	f := newFixture(t)
	f.config("", false, "develop = \"develop\"\n"+config+integratedStep)
	f.git(f.main, "push", "-q", "origin", "main:develop")
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task") // referred only, so still open after the merge
		pr(state)["body"] = "Refs #8\n"
	})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Work: Done\n")
	notContains(t, result.stdout, "Ready to release")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_done"})
}

func TestFinishIntoDevelopRefusesAFailingOrPendingCheckAndKeepsThePreMergeStops(t *testing.T) {
	f := newFixture(t)
	f.develop(false, "")
	for _, bucket := range []string{"fail", "pending", "cancel"} {
		f.update(jsonMap{"checks": []any{check("gate", "pass"), check("ci", bucket)}})
		result := f.finish()
		code(t, result, 1)
		contains(t, result.stderr, "into the develop branch none is required, but none may fail")
		contains(t, result.stderr, "ci: "+bucket)
	}
	truth(t, !f.called("pr", "merge"))
	mismatch := f.finishAt(f.initial)
	code(t, mismatch, 1)
	contains(t, mismatch.stderr, "not the reviewed --head")
	f.edit(func(state jsonMap) { pr(state)["reviewDecision"] = "CHANGES_REQUESTED" })
	changes := f.finish()
	code(t, changes, 1)
	contains(t, changes.stderr, "review decision is CHANGES_REQUESTED")
	truth(t, !f.called("pr", "merge"))
	f.edit(func(state jsonMap) { pr(state)["reviewDecision"] = "" })
	f.update(jsonMap{"checks": []any{check("gate", "pass"), check("ci", "skipping")}})
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	contains(t, result.stdout, "Checks   none required into the develop branch; 1 passed, 1 skipped\n")
	contains(t, result.stdout, "Develop  origin/develop fetched at "+merged[:12]+"\n")
}

func TestFinishIntoMainWithDevelopConfiguredIsUnchanged(t *testing.T) {
	// The promotion PR (and any PR into the default branch) keeps every step: checks, issues, post_merge.
	f := newFixture(t)
	f.config("develop = \"develop\"\nrequired_checks = [\"gate\"]\n", false, "")
	f.git(f.main, "push", "-q", "origin", "main:develop")
	f.postMerge(`touch "$HOME/post-merge-ran"`, 60)
	f.update(jsonMap{"checks": nil})
	missing := f.finish()
	code(t, missing, 1)
	contains(t, missing.stderr, "gate: missing")
	f.update(jsonMap{"checks": []any{jsonMap{"name": "gate", "state": "SUCCESS", "bucket": "pass"}}})
	result := f.finish()
	code(t, result, 0)
	state := f.state()
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/main"), merged)
	equal(t, f.git(f.main, "rev-parse", "HEAD"), merged)
	equal(t, issue(state, "7")["state"], "CLOSED")
	equal(t, state["status"], jsonMap{"ITEM_I_7": "opt_done"})
	contains(t, result.stdout, "PostMerge here: post-merge ok")
	notContains(t, result.stdout, "Develop")
	notContains(t, result.stdout, "Promote")
}

func TestFinishRefusesABaseOtherThanMainOrTheConfiguredDevelop(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { pr(state)["baseRefName"] = "develop" })
	without := f.finish()
	code(t, without, 1) // without the key a PR into develop is refused as today
	contains(t, without.stderr, "PR #9 targets develop, not the default branch main; ask the user")
	f.develop(false, "")
	f.edit(func(state jsonMap) { pr(state)["baseRefName"] = "release" })
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "PR #9 targets release, not the default branch main or the develop branch develop")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
}

func TestFinishIntoDevelopBypassesTheMergeQueue(t *testing.T) {
	// merge_queue describes the default branch: a PR into develop merges directly with the configured method.
	f := newFixture(t)
	f.develop(false, "merge_queue = true\n")
	result := f.finish()
	code(t, result, 0)
	truth(t, f.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", f.head))
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "mergeQueueEntry") }))
	notContains(t, result.stdout, "(merge queue)")
}

func TestFinishIntoDevelopStopsOnADirtyDevelopWorktreeBeforeMerge(t *testing.T) {
	f := newFixture(t)
	dev := f.develop(true, "")
	f.write(filepath.Join(dev, "stray.txt"), "stray\n")
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "the develop worktree "+dev+" is not clean")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
}

func TestFinishConfigFromHeadOnADevelopPRThatAddsTheKeyMergesAndResumes(t *testing.T) {
	// Bootstrap: main has no develop key and the PR into develop adds it. Once merged, its config is on develop, not
	// on main, so a resume reads the head again instead of falling back to main's policy.
	f := newFixture(t)
	f.git(f.main, "push", "-q", "origin", "main:develop")
	f.edit(func(state jsonMap) { pr(state)["baseRefName"] = "develop" })
	f.config("develop = \"develop\"\n", true, "")
	refused := f.finish()
	code(t, refused, 1)
	contains(t, refused.stderr, "PR #9 targets develop, not the default branch main; ask the user")
	result := f.finish("--config-from-head")
	code(t, result, 0)
	contains(t, result.stdout, "Config   feat/x@"+f.head[:12]+" (PR head, --config-from-head)\n")
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
	contains(t, result.stdout, "Promote  the change reaches main")
	resumed := f.runIn(f.main, "finish", "9", "--head", f.head, "--config-from-head")
	code(t, resumed, 0)
	contains(t, resumed.stdout, "Config   feat/x@"+f.head[:12]+" (PR head, --config-from-head)\n")
	contains(t, resumed.stdout, "Merged   "+merged+" (already merged)")
	equal(t, len(f.callsWith("pr", "merge")), 1)
}

func TestFinishConfigFromHeadResumeIntoMainKeepsTheDefaultBranchPolicy(t *testing.T) {
	// A PR merged into the default branch put its config there: a resume reads main, not the head.
	f := newFixture(t)
	f.config("develop = \"develop\"\n", true, "")
	result := f.finish("--config-from-head")
	code(t, result, 0)
	resumed := f.runIn(f.main, "finish", "9", "--head", f.head, "--config-from-head")
	code(t, resumed, 0)
	contains(t, resumed.stdout, "(--config-from-head unused: the PR is merged, the default branch holds its config)")
	contains(t, resumed.stdout, "(already merged)")
}

// promotionPR makes a local develop worktree one pushed commit ahead of main and PR 9 from it into main.
func (f *fixture) promotionPR() string {
	path := filepath.Join(f.base, "dev")
	f.git(f.main, "worktree", "add", "-q", "-b", "develop", path, "main")
	f.write(filepath.Join(path, "stage.txt"), "stage\n")
	f.git(path, "add", "stage.txt")
	f.git(path, "commit", "-qm", "stage")
	f.git(path, "push", "-q", "origin", "develop")
	head := f.git(path, "rev-parse", "HEAD")
	f.edit(func(state jsonMap) { pr(state)["headRefName"] = "develop"; pr(state)["headRefOid"] = head })
	f.head = head
	return path
}

func TestFinishPromotionPRKeepsTheDevelopWorktreeAndBranchAndRunsPostMerge(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	f.postMerge(`touch "$HOME/post-merge-ran"`, 60)
	dev := f.promotionPR()
	result := f.finish()
	code(t, result, 0)
	state := f.state()
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/main"), merged)
	equal(t, f.git(f.main, "rev-parse", "HEAD"), merged)
	equal(t, issue(state, "7")["state"], "CLOSED")
	contains(t, result.stdout, "PostMerge here: post-merge ok")
	truth(t, f.exists(filepath.Join(f.base, "post-merge-ran")))
	truth(t, f.exists(dev), "the develop worktree is kept")
	// The kept branch is brought up to the merge, so the next promotion's head contains main's tip (#672).
	equal(t, f.git(dev, "rev-parse", "HEAD"), merged)
	equal(t, f.git(dev, "symbolic-ref", "--short", "HEAD"), "develop")
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
	contains(t, result.stdout, "Develop  develop == origin/develop == "+merged[:12]+" in "+dev+
		" (fast-forwarded to the promotion merge)\n")
	truth(t, !f.called("wt"))
	contains(t, result.stdout, "Worktree "+dev+" kept: develop is the long-lived develop branch\n")
	contains(t, result.stdout, "Branch   develop kept, local and remote")
}

// developByHand is the manual re-sync finish prints when it leaves develop alone.
func developByHand(path string) string {
	return "by hand, in " + path + ": `git fetch origin`, `git merge --ff-only origin/develop`, `git merge origin/main`, " +
		"`git push origin develop`\n"
}

// originHook makes origin run script on each push it receives (the fake gh merges without one).
func (f *fixture) originHook(name, script string) {
	hook := filepath.Join(f.origin, "hooks", name)
	f.write(hook, "#!/bin/sh\n"+script+"\n")
	must(f.t, os.Chmod(hook, 0o755))
}

func TestFinishPromotionLeavesADevelopThatMoved(t *testing.T) {
	// A feature PR reached develop after the promotion's head: the merge is no fast-forward of it, nothing is pushed.
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	other := filepath.Join(f.base, "other")
	f.git(f.base, "clone", "-q", "-b", "develop", f.origin, other)
	f.write(filepath.Join(other, "late.txt"), "late\n")
	f.git(other, "add", "late.txt")
	f.git(other, "commit", "-qm", "late")
	f.git(other, "push", "-q", "origin", "develop")
	moved := f.git(other, "rev-parse", "HEAD")
	pushed := filepath.Join(f.base, "pushed")
	f.originHook("pre-receive", "touch "+shellQuote(pushed))
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/main"), merged)
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), moved)
	equal(t, f.git(dev, "rev-parse", "HEAD"), f.head)
	truth(t, !f.exists(pushed), "no push was tried")
	contains(t, result.stdout, "Develop  left as it is: origin/develop at "+moved[:12]+" does not fast-forward to the "+
		"promotion merge "+merged[:12]+"; "+developByHand(dev))
	contains(t, result.stdout, "Branch   develop kept, local and remote")
}

func TestFinishPromotionReportsARefusedDevelopPush(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	f.postMerge(`touch "$HOME/post-merge-ran"`, 60)
	dev := f.promotionPR()
	f.originHook("pre-receive", "echo develop is protected >&2; exit 1")
	result := f.finish()
	code(t, result, 0)
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), f.head)
	equal(t, f.git(dev, "rev-parse", "HEAD"), f.head)
	contains(t, result.stdout, "Develop  left as it is: the push to origin/develop was refused (")
	contains(t, result.stdout, "develop is protected")
	contains(t, result.stdout, "); "+developByHand(dev))
	truth(t, f.exists(filepath.Join(f.base, "post-merge-ran")), "finish goes on")
}

// gitShim puts a git first on finish's PATH that runs script, then the real git with the same arguments (the script may
// exit instead).
func (f *fixture) gitShim(script string) {
	realGit, err := lookPath("git", f.env)
	must(f.t, err)
	shim := filepath.Join(f.bin, "git")
	f.write(shim, "#!/bin/sh\nreal="+shellQuote(realGit)+"\n"+script+"\nexec \"$real\" \"$@\"\n")
	must(f.t, os.Chmod(shim, 0o755))
}

// developInItsWorktree is the manual step finish prints when it does not know which worktree has develop checked out.
const developInItsWorktree = "then, by hand, in the worktree that has develop checked out (`git worktree list`), when " +
	"clean: `git merge --ff-only origin/develop`\n"

func TestFinishPromotionNeverRecreatesADevelopDeletedBeforeThePush(t *testing.T) {
	// Deleted on origin after finish fetched it, just before its push: only a push conditional on the fetched tip
	// keeps it deleted.
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	deleted := filepath.Join(f.base, "deleted")
	f.gitShim("case \"$*\" in\n\"push \"*:refs/heads/develop)\n\t\"$real\" --git-dir=" + shellQuote(f.origin) +
		" update-ref -d refs/heads/develop && touch " + shellQuote(deleted) + "\n\t;;\nesac")
	result := f.finish()
	code(t, result, 0)
	truth(t, f.exists(deleted), "the push was reached")
	equal(t, f.git(f.main, "ls-remote", "origin", "refs/heads/develop"), "")
	equal(t, f.git(dev, "rev-parse", "HEAD"), f.head)
	contains(t, result.stdout, "Develop  left as it is: the push to origin/develop was refused (")
	contains(t, result.stdout, "); origin has no develop branch now (see Branch); "+developByHand(dev))
	contains(t, result.stdout, "Branch   develop MISSING on origin (kept locally)")
}

func TestFinishPromotionLeavesAWorktreeSwitchedFromDevelop(t *testing.T) {
	// The worktree leaves develop, at the same commit, while origin receives the push: what it has checked out now is
	// not finish's to move.
	for name, checkout := range map[string]string{"another branch": "-b other", "detached": "--detach"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.config("develop = \"develop\"\n", false, "")
			dev := f.promotionPR()
			f.originHook("post-receive", "unset GIT_DIR\ngit -C "+shellQuote(dev)+" checkout -q "+checkout)
			result := f.finish()
			code(t, result, 0)
			merged := f.mergedOID()
			equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
			branch := map[string]string{"another branch": "other", "detached": "HEAD"}[name]
			equal(t, f.git(dev, "rev-parse", "--abbrev-ref", "HEAD"), branch)
			equal(t, f.git(dev, "rev-parse", "HEAD"), f.head)
			equal(t, f.git(f.main, "rev-parse", "refs/heads/develop"), f.head)
			contains(t, result.stdout, "Develop  origin/develop == "+merged[:12]+" (fast-forwarded to the promotion merge); "+
				"the worktree "+dev+" was left as it is (it no longer has develop checked out): "+developInItsWorktree)
		})
	}
}

func TestFinishPromotionPrintsTheManualStepWhenTheWorktreesCannotBeListed(t *testing.T) {
	// The first listing, before the merge, works; the one after it fails.
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	before, failed := f.git(f.origin, "rev-parse", "refs/heads/main"), filepath.Join(f.base, "failed")
	f.gitShim("if [ \"$1 $2\" = \"worktree list\" ] && [ ! -e " + shellQuote(failed) + " ] &&\n\t[ \"$(\"$real\" --git-dir=" +
		shellQuote(f.origin) + " rev-parse refs/heads/main)\" != " + before + " ]; then\n\ttouch " + shellQuote(failed) +
		"\n\techo injected >&2\n\texit 1\nfi")
	result := f.finish()
	code(t, result, 0)
	truth(t, f.exists(failed), "the listing after the merge failed")
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
	equal(t, f.git(dev, "rev-parse", "HEAD"), f.head)
	contains(t, result.stdout, "Develop  origin/develop == "+merged[:12]+" (fast-forwarded to the promotion merge); its "+
		"worktree was not looked for (`git worktree list --porcelain` failed: injected): "+developInItsWorktree)
}

func TestFinishPromotionLeavesADirtyDevelopWorktree(t *testing.T) {
	// Clean at finish's first check, then dirtied (here as origin receives the push): origin/develop is updated, the
	// worktree is not touched.
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	f.originHook("post-receive", "echo edited > "+shellQuote(filepath.Join(dev, "stage.txt")))
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
	equal(t, f.git(dev, "rev-parse", "HEAD"), f.head)
	equal(t, f.read(filepath.Join(dev, "stage.txt")), "edited\n")
	contains(t, result.stdout, "Develop  origin/develop == "+merged[:12]+" (fast-forwarded to the promotion merge); the "+
		"worktree "+dev+" was left as it is (not clean): then, by hand, `git -C "+dev+" merge --ff-only origin/develop`\n")
}

func TestFinishPromotionLeavesLocalDevelopCommits(t *testing.T) {
	// A resume with a local commit on develop: the worktree is not a fast-forward of origin's, so it stays.
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	code(t, f.finish(), 0)
	f.write(filepath.Join(dev, "next.txt"), "next\n")
	f.git(dev, "add", "next.txt")
	f.git(dev, "commit", "-qm", "next")
	local := f.git(dev, "rev-parse", "HEAD")
	result := f.finish()
	code(t, result, 0)
	equal(t, f.git(dev, "rev-parse", "HEAD"), local)
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), f.mergedOID())
	contains(t, result.stdout, "Develop  origin/develop == "+f.mergedOID()[:12]+" (it already contained the promotion "+
		"merge); the worktree "+dev+" was left as it is (it has commits origin/develop lacks)")
}

func TestFinishPromotionWithoutADevelopWorktreeUpdatesTheRemote(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	f.git(f.main, "worktree", "remove", dev)
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), merged)
	contains(t, result.stdout, "Develop  origin/develop == "+merged[:12]+" (fast-forwarded to the promotion merge); no "+
		"worktree has develop checked out\n")
}

func TestFinishPromotionResumeReportsARemoteDevelopBranchDeletedElsewhere(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	f.promotionPR()
	code(t, f.finish(), 0)
	f.git(f.origin, "update-ref", "-d", "refs/heads/develop")
	resumed := f.finish()
	code(t, resumed, 0)
	contains(t, resumed.stdout, "already merged")
	notContains(t, resumed.stdout, "Branch   develop kept, local and remote")
	contains(t, resumed.stdout, "Develop  left as it is: origin has no develop branch (see Branch); ")
	contains(t, resumed.stdout, "Branch   develop MISSING on origin (kept locally): restore it with `git push origin "+
		f.head+":refs/heads/develop`")
}

func TestFinishPromotionPRRefusesDeleteBranchesBeforeMerge(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	result := f.finish("--delete-branches")
	code(t, result, 1)
	contains(t, result.stderr, "PR #9 is the promotion PR of the long-lived develop branch, which is never deleted; "+
		"rerun without --delete-branches")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
	truth(t, f.exists(dev))
	equal(t, f.git(f.main, "rev-parse", "refs/heads/develop"), f.head)
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), f.head)
}

func TestFinishPromotionPRStopsBeforeMergeWhenTheRepositoryDeletesHeadBranches(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	f.edit(func(state jsonMap) { state["repo"].(jsonMap)["deleteBranchOnMerge"] = true })
	setting := f.finish()
	code(t, setting, 1)
	contains(t, setting.stderr, "merging this promotion PR would delete the long-lived develop branch")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
	truth(t, f.exists(dev))
	equal(t, f.git(f.origin, "rev-parse", "refs/heads/develop"), f.head)
}

// Not in the Python suite (its gap, found by the guard mutations): a configured merge method the repository does not
// allow stops before the merge, and without one the first allowed method merges.
func TestFinishRefusesAMergeMethodTheRepositoryDoesNotAllow(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { state["repo"].(jsonMap)["mergeCommitAllowed"] = false })
	refused := f.finish()
	code(t, refused, 1)
	contains(t, refused.stderr, "merge method 'merge' is not allowed by o/r (allowed: squash, rebase)")
	truth(t, !f.called("pr", "merge"))
	f.config("", false, "repo = \"o/r\"\n")
	result := f.finish()
	code(t, result, 0)
	truth(t, f.called("pr", "merge", "9", "-R", "o/r", "--squash", "--match-head-commit", f.head), f.calls())
	contains(t, result.stdout, " (squash)\n")
}
