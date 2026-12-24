package lane

// A forwarded start's base bundle, its review (#407, PR 5): it leaves only for the start's own repository there (by
// normalized origin, `lane locate`) and a target of interface 4, is verified on the full answer of the object store
// and of git, is made without a file and read within its bound, and its private ref goes once the worktree is made.

import (
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"
)

// bundleStart is a start of fix-x on box2 in the clone there (feat/y from --base base), run in dir.
func (w *forwardWriter) bundleStart(dir, cwd, base string, extra ...string) laneRun {
	w.t.Helper()
	return w.laneIn(dir, startArgsOn("fix-x", cwd, "--wt-branch", "feat/y", "--base", base),
		append(append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...), extra...)...)
}

// unpushed is a branch feat/local of the coordinator's clone with one commit origin lacks: that commit.
func unpushed(t *testing.T, repo string) string {
	gitIn(t, "-C", repo, "checkout", "-q", "-b", "feat/local")
	return fileCommit(t, repo, "local.txt", "local\n", "local")
}

func TestABaseBundleLeavesOnlyForTheStartsOwnRepositoryThere(t *testing.T) {
	w, r := bundleWriter(t)
	recorded := w.base + "/envelopes.log"
	writeScript(t, w.bin+"/tee-lane", "#!/bin/sh\nIFS= read -r line\nprintf '%s\\n' \"$line\" >> '"+recorded+"'\n"+
		"printf '%s\\n' \"$line\" | exec lane \"$@\"\n")
	other, otherSeed, otherLocal := w.base+"/other.git", w.base+"/other-seed", w.base+"/other-local"
	gitIn(t, "init", "-q", "--bare", "-b", "main", other)
	gitIn(t, "clone", "-q", other, otherSeed)
	gitIn(t, "-C", otherSeed, "checkout", "-q", "-b", "main")
	fileCommit(t, otherSeed, "OTHER", "other\n", "other")
	gitIn(t, "-C", otherSeed, "push", "-q", "origin", "main")
	networkClone(t, other, "git@forge.example:acme/other.git", otherLocal)
	otherTip := unpushed(t, otherLocal)
	plain := w.base + "/plain" // a clone whose origin is a path: no network origin to match the start's repository by
	gitIn(t, "clone", "-q", r.origin, plain)
	plainTip := unpushed(t, plain)
	tip := unpushed(t, r.local)
	nowhere := w.base + "/nowhere"
	os.MkdirAll(nowhere, 0o755)
	cases := []struct{ name, dir, cwd, commit, said string }{
		{"another repository", otherLocal, r.clone, otherTip, "--cwd " + r.clone + " on box2 is a clone of " + bundleOrigin +
			", and this bundle would come from " + otherLocal + ", a clone of forge.example/acme/other: run lane start from a checkout of " +
			bundleOrigin},
		{"no network origin", plain, r.clone, plainTip, "this clone's origin '" + r.origin + "' is no network remote"},
		{"no checkout there", r.local, nowhere, tip, "box2 could not say which repository --cwd " + nowhere + " is (" + nowhere +
			" is no Git checkout here)"},
	}
	w.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "tee-lane"}, func() {
		for _, item := range cases {
			os.Remove(recorded)
			refused := w.bundleStart(item.dir, item.cwd, "feat/local")
			if refused.code != 1 || !strings.Contains(refused.stderr, "--base feat/local ("+item.commit[:12]+") is not on origin and cannot "+
				"travel in a bundle: "+item.said) || !strings.Contains(refused.stderr, "nothing was started") {
				t.Error(item.name, refused)
			}
			for _, envelope := range envelopes(t, recorded) {
				argv, _ := envelope["argv"].([]any)
				if files, _ := envelope["files"].([]any); len(argv) == 0 || argv[0] != "locate" || len(files) != 0 {
					t.Error(item.name, "more than the question of which repository --cwd is went out", argv, len(files))
				}
			}
			if hasObject(r.clone, item.commit) || exists(w.pendingPath("fix-x")) || exists(w.peer+"/fix-x") {
				t.Error(item.name, "the commit or the start reached box2")
			}
		}
		os.Remove(recorded)
		if started := w.bundleStart(r.local, r.clone, "feat/local"); started.code != 0 || !hasObject(r.clone, tip) {
			t.Fatal("a start of the clone's own repository was refused", started)
		}
		sent := envelopes(t, recorded)
		if len(sent) != 2 || fmt.Sprint(sent[0]["argv"]) != "[locate --start-cwd --json -- "+r.clone+"]" || fmt.Sprint(sent[1]["interface"]) != "4" {
			t.Error("the bundle did not go after the question and at interface 4", sent)
		}
	})
}

func TestABundledStartFailsClosedOnAMachineOfAnOlderInterfaceEitherWay(t *testing.T) {
	w, r := bundleWriter(t)
	tip := unpushed(t, r.local)
	w.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}, func() {
		refused := w.bundleStart(r.local, r.clone, "feat/local", "FAKE_INTERFACE=3")
		if refused.code != 1 || !strings.Contains(refused.stderr, "box2 speaks forwarding interface 3, and a start with a base bundle needs 4 "+
			"on both machines: sync the mux component on box2") || !strings.Contains(refused.stderr, "nothing was started") {
			t.Error(refused)
		}
		if hasObject(r.clone, tip) || exists(w.pendingPath("fix-x")) || exists(w.peer+"/fix-x") {
			t.Error("the bundle or the start reached a target that would ignore it")
		}
		plain := w.laneIn(r.local, startArgsOn("fix-p", r.clone, "--wt-branch", "feat/p", "--base", "main"),
			append([]string{"FAKE_WT_DIR=" + w.base, "FAKE_INTERFACE=3"}, bundleEnv...)...)
		if plain.code != 0 || strings.Contains(plain.stdout, "bundle") {
			t.Error("a start without a bundle stopped reaching a machine on interface 3", plain)
		}
	})
	good := bundleOf(t, r.local, w.base+"/good.bundle", tip, "--not", "--remotes=origin")
	older := w.forwardedBundleAt(3, r.clone, tip, good, nil)
	if trailer := trailerOf(older); older.code == 0 || trailer == nil || trailer["created"] != false ||
		!strings.Contains(older.stderr, "a base bundle needs forwarding interface 4 on both machines, and mac sent it at 3: sync the mux "+
			"component there; nothing was created") || hasObject(r.clone, tip) {
		t.Error("a target took a bundle sent at an older interface", older)
	}
}

func TestABundleNeedingManyCommitsTheCloneThereLacksIsVerifiedAfterOneFetchOfOrigin(t *testing.T) {
	w, r := bundleWriter(t)
	broken := w.base + "/broken" // a clone there as behind as the clone, whose origin cannot be fetched: the refusal says why
	networkClone(t, r.origin, bundleURL, broken)
	gitIn(t, "-C", broken, "config", "--remove-section", "url."+r.origin)
	gitIn(t, "-C", broken, "config", "url."+w.base+"/missing.git.insteadOf", bundleURL)
	branches := []string{}
	for index := 1; index <= 6; index++ {
		branch := fmt.Sprintf("b%d", index)
		gitIn(t, "-C", r.seed, "checkout", "-q", "-b", branch, "main")
		fileCommit(t, r.seed, branch+".txt", branch+"\n", "a subject long enough that six of them fill more than the old cut, "+branch)
		gitIn(t, "-C", r.seed, "push", "-q", "origin", branch)
		branches = append(branches, "origin/"+branch)
	}
	gitIn(t, "-C", r.local, "fetch", "-q", "origin")
	gitIn(t, "-C", r.local, "checkout", "-q", "-b", "feat/local", branches[0])
	gitIn(t, append([]string{"-C", r.local, "-c", "user.name=t", "-c", "user.email=t@t", "merge", "-q", "--no-edit", "-m", "octopus"},
		branches[1:]...)...)
	tip := revOf(t, r.local, "HEAD")
	many := bundleOf(t, r.local, w.base+"/many.bundle", tip, "--not", "--remotes=origin")
	data, _ := os.ReadFile(many)
	if head, err := ReadBundleHead(data); err != nil || len(head.Prerequisites) != 6 {
		t.Fatal("the bundle does not need six commits", head, err)
	}
	failed := w.forwardedBundleAt(ForwardInterface(), broken, tip, many, nil)
	if trailer := trailerOf(failed); failed.code == 0 || trailer == nil || trailer["created"] != false ||
		!strings.Contains(failed.stderr, "its bundle fails verification here (error: Repository lacks these prerequisite commits") ||
		!strings.Contains(failed.stderr, "; git fetch origin here failed (exit ") {
		t.Error("a failed fetch of origin is not named", failed)
	}
	taken := w.forwardedBundle(r, tip, many, nil)
	if taken.code != 0 || !hasObject(r.clone, tip) || gitOut(r.clone, "for-each-ref", "refs/loomatic/") != "" ||
		!strings.Contains(fileText(w.calls), "--create feat/y --base "+tip+" ") {
		t.Fatal("a bundle needing six commits origin has was refused", taken, fileText(w.calls))
	}
}

func TestABaseBundleIsMadeWithoutATemporaryFile(t *testing.T) {
	w, r := bundleWriter(t)
	tip := unpushed(t, r.local)
	sealed := w.base + "/sealed-tmp" // no file can be made there
	os.MkdirAll(sealed, 0o500)
	t.Cleanup(func() { os.Chmod(sealed, 0o700) })
	started := w.bundleStart(r.local, r.clone, "feat/local", "TMPDIR="+sealed)
	if started.code != 0 || !strings.Contains(started.stdout, "it travels to box2 in a bundle (1 commit, ") || !hasObject(r.clone, tip) {
		t.Fatal(started)
	}
	if found, _ := os.ReadDir(sealed); len(found) != 0 {
		t.Error("a file was left", found)
	}
}

func TestABaseBundleIsReadNoFurtherThanItsBound(t *testing.T) {
	osTest(t, "it starts a real child process (gitIn)")
	r := newBundleRepos(t, t.TempDir())
	gitIn(t, "-C", r.local, "checkout", "-q", "-b", "feat/big")
	noise := make([]byte, 3<<20) // incompressible: its pack is as large
	rand.Read(noise)
	os.WriteFile(r.local+"/noise.bin", noise, 0o644)
	gitIn(t, "-C", r.local, "add", "noise.bin")
	gitIn(t, "-C", r.local, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "noise")
	gitIn(t, "-C", r.local, "update-ref", "refs/test/big", "HEAD")
	data, over, err := streamBundle(r.local, "refs/test/big", 1000)
	if err != nil || !over || len(data) != 1001 {
		t.Fatal("the bundle was read past its bound", len(data), over, err)
	}
	if data, over, err = streamBundle(r.local, "refs/test/big", 4<<20); err != nil || over || len(data) < 3<<20 {
		t.Fatal("a bundle within its bound was not read whole", len(data), over, err)
	}
}

func TestABaseBundlesPrivateRefGoesOnceTheWorktreeIsMadeAndALeftOneToo(t *testing.T) {
	w, r := bundleWriter(t)
	writeScript(t, w.bin+"/herdr", "#!/bin/sh\nif [ -n \"$FAKE_ON_PEER\" ]; then echo \"peer-refs: $(git -C '"+r.clone+
		"' for-each-ref --format='%(refname)' refs/loomatic/)\" >> \"$FAKE_LOG\"; fi\n"+strings.TrimPrefix(fakeWrapper("herdr-forward"), "#!/bin/sh\n"))
	unpushed(t, r.local)
	if started := w.bundleStart(r.local, r.clone, "feat/local"); started.code != 0 {
		t.Fatal(started)
	}
	// The first multiplexer call after the worktree (its tab) finds the ref gone, long before the start ends.
	lines := strings.Split(fileText(w.calls), "\n")
	made, first := -1, "none"
	for index, line := range lines {
		if strings.HasPrefix(line, "bundles: refs/loomatic/bundles/") {
			made = index
		}
		if made >= 0 && index > made && strings.HasPrefix(line, "peer-refs:") {
			first = line
			break
		}
	}
	if made < 0 || first != "peer-refs: " {
		t.Error("the private ref outlived the worktree into the rest of the start", first, lines)
	}
	// A killed attempt of a start left its ref (the commit is here): the retry removes it.
	w2, r2 := bundleWriter(t)
	tip2 := unpushed(t, r2.local)
	good := bundleOf(t, r2.local, w2.base+"/good.bundle", tip2, "--not", "--remotes=origin")
	left := BundleRefs + strings.Repeat("cd", 16) // forwardedBundle's start nonce
	gitIn(t, "-C", r2.clone, "fetch", "-q", good, "refs/test/bundle:"+left)
	if taken := w2.forwardedBundle(r2, tip2, good, nil); taken.code != 0 || gitOut(r2.clone, "for-each-ref", "refs/loomatic/") != "" {
		t.Error("a ref a killed attempt left stays", taken, gitOut(r2.clone, "for-each-ref", "refs/loomatic/"))
	}
}

func TestATargetRefusesMoreBundlesItCannotUseWithNothingCreated(t *testing.T) {
	w, r := bundleWriter(t)
	gitIn(t, "-C", r.local, "checkout", "-q", "-b", "feat/local")
	middle := fileCommit(t, r.local, "a.txt", "a\n", "a")
	tip := fileCommit(t, r.local, "b.txt", "b\n", "b")
	good := bundleOf(t, r.local, w.base+"/good.bundle", tip, "--not", "--remotes=origin")
	gitIn(t, "-C", r.local, "update-ref", "refs/test/z", middle)
	twoRefs := namedBundle(t, r.local, w.base+"/two.bundle", "refs/test/a", tip, "refs/test/z", "--not", "--remotes=origin")
	data, _ := os.ReadFile(good)
	truncated := w.base + "/truncated.bundle"
	os.WriteFile(truncated, data[:len(data)-40], 0o644)
	shallow := w.base + "/shallow-there"
	networkClone(t, r.origin, bundleURL, shallow, "--depth", "1")
	cases := []struct {
		name, cwd, path, said string
		unpacked              bool
	}{
		{"two refs", r.clone, twoRefs, "its bundle does not carry that commit; nothing was created", false},
		{"truncated", r.clone, truncated, "--base feat/local (" + tip[:12] + "): ", false},
		{"shallow clone there", shallow, good, shallow + " is a shallow clone; nothing was created", false},
	}
	for _, item := range cases {
		out := w.forwardedBundleAt(ForwardInterface(), item.cwd, tip, item.path, nil)
		if trailer := trailerOf(out); out.code == 0 || trailer == nil || trailer["created"] != false || !strings.Contains(out.stderr, item.said) {
			t.Error(item.name, trailer, out)
		}
		if hasObject(item.cwd, tip) || gitOut(item.cwd, "for-each-ref", "refs/loomatic/") != "" || strings.Contains(fileText(w.calls), "wt ") {
			t.Fatal(item.name, "something was made or left")
		}
	}
	// A branch there at another commit: refused before the bundle is unpacked.
	gitIn(t, "-C", r.clone, "branch", "feat/y", "main")
	held := w.forwardedBundle(r, tip, good, nil)
	if held.code == 0 || !strings.Contains(held.stderr, "--wt-branch feat/y already exists in "+r.clone+" at ") || hasObject(r.clone, tip) {
		t.Error("a bundle was unpacked for a start refused anyway", held)
	}
	gitIn(t, "-C", r.clone, "branch", "-D", "feat/y")
	// The branch is held on a third machine, or is no name a worktree takes: refused before the bundle is received,
	// so neither its commits nor its receipt reach the clone there.
	third := map[string]any{"holders": []any{map[string]any{"kind": "record", "lane": "fix-z", "machine": "box3",
		"branch": "feat/y", "path": "/srv/wt-feat-y", "origin": bundleOrigin, "origin_known": true}}}
	refusals := []struct {
		name, branch, said string
		extra              map[string]any
	}{
		{"held on box3", "feat/y", "--wt-branch feat/y of " + bundleOrigin + " is left on box3 by lane fix-z", third},
		{"no branch name", "feat/y..z", "--wt-branch 'feat/y..z' is no branch name this accepts", nil},
	}
	for _, item := range refusals {
		refused := w.forwardedBundleOf(ForwardInterface(), r.clone, item.branch, tip, good, nil, item.extra)
		if trailer := trailerOf(refused); refused.code == 0 || trailer == nil || trailer["created"] != false ||
			!strings.Contains(refused.stderr, item.said) {
			t.Error(item.name, trailer, refused)
		}
		if hasObject(r.clone, tip) || strings.Contains(refused.stdout, "received in a bundle") ||
			gitOut(r.clone, "for-each-ref", "refs/loomatic/") != "" || strings.Contains(fileText(w.calls), "wt ") {
			t.Error(item.name, "a bundle was received for a start refused anyway", refused)
		}
	}
	// The base check refuses after the bundle is in (origin has feat/y): its private ref goes, nothing is made.
	gitIn(t, "-C", r.seed, "push", "-q", "origin", "main:feat/y")
	gitIn(t, "-C", r.clone, "fetch", "-q", "origin")
	after := w.forwardedBundle(r, tip, good, nil)
	if trailer := trailerOf(after); after.code == 0 || trailer == nil || trailer["created"] != false ||
		!strings.Contains(after.stderr, "--wt-branch feat/y exists on origin (origin/feat/y)") ||
		gitOut(r.clone, "for-each-ref", "refs/loomatic/") != "" || strings.Contains(fileText(w.calls), "wt ") {
		t.Error("a start refused after its bundle left something", trailer, after)
	}
}
