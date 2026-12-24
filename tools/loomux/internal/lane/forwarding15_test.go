package lane

// A forwarded start's base bundle, its third review (#407, PR 5): the repository it may leave for is the one the
// start's --cwd is in there however --cwd is spelled (relative, host/owner/repo shaped, through a link), asked without
// walking the target's sources root; and the bundle's deadline is off before git is reaped.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// bundleStartAs is a start of lane on box2 in cwd (branch from --base base), run in dir.
func (w *forwardWriter) bundleStartAs(dir, lane, branch, cwd, base string, extra ...string) laneRun {
	w.t.Helper()
	return w.laneIn(dir, startArgsOn(lane, cwd, "--wt-branch", branch, "--base", base),
		append(append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...), extra...)...)
}

// recordEnvelopes makes REMOTE_TOOL's lane record each envelope it is sent in recorded.
func recordEnvelopes(t *testing.T, w *forwardWriter, recorded string) {
	writeScript(t, w.bin+"/tee-lane", "#!/bin/sh\nIFS= read -r line\nprintf '%s\\n' \"$line\" >> '"+recorded+"'\n"+
		"printf '%s\\n' \"$line\" | exec lane \"$@\"\n")
}

// onlyTheQuestion is whether every recorded envelope is the locate question, with no file.
func onlyTheQuestion(t *testing.T, recorded string) bool {
	for _, envelope := range envelopes(t, recorded) {
		argv, _ := envelope["argv"].([]any)
		if files, _ := envelope["files"].([]any); len(argv) == 0 || argv[0] != "locate" || len(files) != 0 {
			return false
		}
	}
	return true
}

func TestABaseBundlesRepositoryThereIsTheCwdsHoweverItIsSpelled(t *testing.T) {
	w, r := bundleWriter(t)
	recorded := w.base + "/envelopes.log"
	recordEnvelopes(t, w, recorded)
	other, otherSeed, otherClone := w.base+"/other.git", w.base+"/other-seed", w.base+"/other-clone"
	gitIn(t, "init", "-q", "--bare", "-b", "main", other)
	gitIn(t, "clone", "-q", other, otherSeed)
	gitIn(t, "-C", otherSeed, "checkout", "-q", "-b", "main")
	fileCommit(t, otherSeed, "OTHER", "other\n", "other")
	gitIn(t, "-C", otherSeed, "push", "-q", "origin", "main")
	networkClone(t, other, "git@forge.example:acme/other.git", otherClone)
	tip := unpushed(t, r.local)
	// The target runs where the fake ssh is run, the coordinator's clone: a relative --cwd resolves there, as it
	// resolves against the target's working directory over real SSH.
	shaped := bundleOrigin // a relative --cwd spelled like the bundle's own origin
	w.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "tee-lane"}, func() {
		refusals := []struct{ name, said string }{
			{"nothing there", "box2 could not say which repository --cwd " + shaped + " is (" + shaped +
				" is not a directory on this machine)"},
			{"another repository there", "--cwd " + shaped + " on box2 is a clone of forge.example/acme/other, and this " +
				"bundle would come from " + r.local + ", a clone of " + bundleOrigin},
		}
		for index, item := range refusals {
			if index == 1 {
				os.MkdirAll(r.local+"/forge.example/acme", 0o755)
				if err := os.Symlink(otherClone, r.local+"/"+shaped); err != nil {
					t.Fatal(err)
				}
			}
			os.Remove(recorded)
			refused := w.bundleStart(r.local, shaped, "feat/local")
			if refused.code != 1 || !strings.Contains(refused.stderr, "--base feat/local ("+tip[:12]+") is not on origin and "+
				"cannot travel in a bundle: "+item.said) || !strings.Contains(refused.stderr, "nothing was started") {
				t.Error(item.name, refused)
			}
			if !onlyTheQuestion(t, recorded) {
				t.Error(item.name, "more than the question of which repository --cwd is went out", envelopes(t, recorded))
			}
			if hasObject(otherClone, tip) || exists(w.pendingPath("fix-x")) || exists(w.peer+"/fix-x") {
				t.Error(item.name, "the commit or the start reached box2")
			}
		}
		// A relative --cwd of the start's own repository, through a link: the bundle goes, and the question named it
		// as a path.
		if err := os.Symlink(w.base, r.local+"/box"); err != nil {
			t.Fatal(err)
		}
		os.Remove(recorded)
		started := w.bundleStart(r.local, "box/clone", "feat/local")
		if started.code != 0 || !hasObject(r.clone, tip) {
			t.Fatal("a relative --cwd of the start's own repository was refused", started)
		}
		if sent := envelopes(t, recorded); len(sent) != 2 || fmt.Sprint(sent[0]["argv"]) != "[locate --start-cwd --json -- box/clone]" {
			t.Error("the question did not name --cwd as a path", sent)
		}
	})
}

func TestABaseBundlesQuestionThereWalksNoSourcesRoot(t *testing.T) {
	w, r := bundleWriter(t)
	recorded := w.base + "/envelopes.log"
	recordEnvelopes(t, w, recorded)
	tip := unpushed(t, r.local)
	sources := w.base + "/sources" // a sources root with an owner directory no one may read
	os.MkdirAll(sources+"/locked", 0o755)
	os.Chmod(sources+"/locked", 0o000)
	t.Cleanup(func() { os.Chmod(sources+"/locked", 0o755) })
	w.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "tee-lane"}, func() {
		for index, root := range []string{"not/absolute", sources} {
			lane, branch := fmt.Sprintf("fix-%d", index), fmt.Sprintf("feat/y%d", index)
			os.Remove(recorded)
			started := w.bundleStartAs(r.local, lane, branch, r.clone, "feat/local", "SOURCES_ROOT="+root)
			if started.code != 0 || !hasObject(r.clone, tip) || !strings.Contains(started.stdout, "it travels to box2 in a bundle") {
				t.Error("SOURCES_ROOT="+root+" there refused a start of --cwd's own repository", started)
			}
			if sent := envelopes(t, recorded); len(sent) != 2 || fmt.Sprint(sent[0]["argv"]) != "[locate --start-cwd --json -- "+r.clone+"]" {
				t.Error("the question was not the --cwd one", sent)
			}
		}
	})
}

func TestABaseBundlesDeadlineIsOffBeforeGitIsReaped(t *testing.T) {
	osTest(t, "it starts a real child process (gitIn)")
	r := newBundleRepos(t, t.TempDir())
	tip := unpushed(t, r.local)
	gitIn(t, "-C", r.local, "update-ref", "refs/test/tip", tip)
	saved := bundleTimer
	t.Cleanup(func() { bundleTimer = saved })
	// The deadline fires at its stop, the last moment it can: git has written the whole bundle by then.
	late := 0
	bundleTimer = func(_ time.Duration, fire func()) func() bool {
		return func() bool { late++; fire(); return false }
	}
	data, over, err := streamBundle(r.local, "refs/test/tip", BundleMax)
	if err != nil || over || late != 1 {
		t.Fatal("a bundle git finished was timed out by a deadline firing once it was read", err, over, late)
	}
	if head, err := ReadBundleHead(data); err != nil || len(head.Refs) != 1 || head.Refs[0][0] != tip {
		t.Fatal("the bundle is not whole", head, err)
	}
	// A deadline that fires while git still writes stops it, and says so.
	bundleTimer = func(_ time.Duration, fire func()) func() bool {
		fire()
		return func() bool { return false }
	}
	if _, _, err := streamBundle(r.local, "refs/test/tip", BundleMax); err == nil ||
		err.Error() != "git bundle timed out after 120 s" {
		t.Fatal("a deadline that fired while git wrote did not stop it", err)
	}
}
