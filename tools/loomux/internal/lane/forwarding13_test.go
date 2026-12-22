package lane

// A forwarded start's base by `git bundle` (#407, PR 5): a --base commit origin lacks travels from the coordinator's
// clone (lane start's working directory) in the start's envelope into a private ref of the clone there; nothing is
// pushed, no remote added, no hook fired; a bundle that fails verification or lacks the commit is refused there with
// nothing created, and a base that cannot travel is refused here before any SSH.

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// bundleRepos is an origin, the clone on box2 (the start's --cwd) and the coordinator's clone, all at origin's main;
// the clones name origin by a network URL (bundleURL), which their own url.<path>.insteadOf maps to the bare origin.
type bundleRepos struct{ origin, seed, clone, local string }

// bundleURL and bundleOrigin are the clones' origin URL and its normalized origin (internal/clones).
const (
	bundleURL    = "https://forge.example/acme/widget.git"
	bundleOrigin = "forge.example/acme/widget"
)

func newBundleRepos(t *testing.T, base string) bundleRepos {
	r := bundleRepos{base + "/origin.git", base + "/seed", base + "/clone", base + "/local"}
	gitIn(t, "init", "-q", "--bare", "-b", "main", r.origin)
	gitIn(t, "clone", "-q", r.origin, r.seed)
	gitIn(t, "-C", r.seed, "checkout", "-q", "-b", "main")
	fileCommit(t, r.seed, "README", "one\n", "one")
	gitIn(t, "-C", r.seed, "push", "-q", "origin", "main")
	networkClone(t, r.origin, bundleURL, r.clone)
	networkClone(t, r.origin, bundleURL, r.local)
	return r
}

// networkClone clones the bare repository at bare into path with url as its origin, mapped back to bare by the
// clone's own url.<bare>.insteadOf (so a fetch of origin reaches no network).
func networkClone(t *testing.T, bare, url, path string, flags ...string) {
	gitIn(t, append(append([]string{"clone", "-q"}, flags...), "file://"+bare, path)...)
	gitIn(t, "-C", path, "config", "url."+bare+".insteadOf", url)
	gitIn(t, "-C", path, "remote", "set-url", "origin", url)
}

// fileCommit commits path with text in repo: the commit.
func fileCommit(t *testing.T, repo, path, text, message string) string {
	os.MkdirAll(filepath.Dir(filepath.Join(repo, path)), 0o755)
	if err := os.WriteFile(filepath.Join(repo, path), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, "-C", repo, "add", "--", path)
	gitIn(t, "-C", repo, "commit", "-q", "-m", message)
	return revOf(t, repo, "HEAD")
}

// gitOut is git's stdout in repo ("" when it fails).
func gitOut(repo string, args ...string) string {
	command := exec.Command("git", append([]string{"-C", repo}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := command.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func hasObject(repo, id string) bool {
	return exec.Command("git", "-C", repo, "cat-file", "-e", id+"^{commit}").Run() == nil
}

// failingHooks installs push and receive hooks that record that they ran and refuse, in each repository.
func failingHooks(t *testing.T, marker string, repos ...string) {
	for _, repo := range repos {
		hooks := filepath.Join(repo, "hooks")
		if !strings.HasSuffix(repo, ".git") {
			hooks = filepath.Join(repo, ".git", "hooks")
		}
		os.MkdirAll(hooks, 0o755)
		for _, name := range []string{"pre-push", "pre-receive", "update", "post-receive"} {
			writeScript(t, filepath.Join(hooks, name), "#!/bin/sh\necho \""+name+" $0\" >> '"+marker+"'\nexit 1\n")
		}
	}
}

// bundleWT is the fake wt, logging the private bundle refs of the clone it works in first.
const bundleWT = "#!/bin/sh\necho \"bundles: $(git -C \"$2\" for-each-ref --format='%(refname) %(objectname)' refs/loomatic/)\" >> \"$FAKE_LOG\"\n" +
	"exec \"$(dirname \"$0\")/wt-fake\" \"$@\"\n"

func bundleWriter(t *testing.T) (*forwardWriter, bundleRepos) {
	w := newForwardWriter(t)
	writeScript(t, w.bin+"/wt-fake", fakeWT)
	writeScript(t, w.bin+"/wt", bundleWT)
	return w, newBundleRepos(t, w.base)
}

var bundleEnv = []string{"GIT_ALLOW_PROTOCOL=file", "SOURCES_ROOT="}

func TestAForwardedStartSendsABaseOriginLacksInABundleIntoAPrivateRefThere(t *testing.T) {
	w, r := bundleWriter(t)
	gitIn(t, "-C", r.local, "checkout", "-q", "-b", "feat/local")
	fileCommit(t, r.local, "a.txt", "a\n", "a")
	tip := fileCommit(t, r.local, "b.txt", "b\n", "b")
	marker := w.base + "/hooks-ran"
	failingHooks(t, marker, r.local, r.clone, r.origin)
	originRefs := gitOut(r.origin, "for-each-ref")
	started := w.laneIn(r.local, startArgsOn("fix-x", r.clone, "--wt-branch", "feat/y", "--base", "feat/local"),
		append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...)...)
	if started.code != 0 || !strings.Contains(started.stdout, "base feat/local ("+tip[:12]+") is not on origin: it travels to box2 in a "+
		"bundle (2 commits, ") || !strings.Contains(started.stdout, "base feat/local ("+tip[:12]+") received in a bundle into refs/loomatic/bundles/") {
		t.Fatal(started)
	}
	calls := fileText(w.calls)
	if !strings.Contains(calls, "--create feat/y --base "+tip+" ") ||
		!regexp.MustCompile(`bundles: refs/loomatic/bundles/[0-9a-f]{32} `+tip+`\n`).MatchString(calls) {
		t.Fatal("the worktree was not made from the bundle's private ref", calls)
	}
	if left := gitOut(r.clone, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Error("the private ref is left there", left)
	}
	if left := gitOut(r.local, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Error("the bundle's ref is left here", left)
	}
	if !hasObject(r.clone, tip) {
		t.Error("the commit never reached the clone there")
	}
	if hasObject(r.origin, tip) || gitOut(r.origin, "for-each-ref") != originRefs {
		t.Error("something was pushed to origin", gitOut(r.origin, "for-each-ref"))
	}
	for _, repo := range []string{r.clone, r.local} {
		if remotes := gitOut(repo, "remote"); remotes != "origin" {
			t.Error("a remote was added", repo, remotes)
		}
	}
	if ran := fileText(marker); ran != "" {
		t.Error("a hook ran", ran)
	}
	if !exists(w.lanes+"/fix-x/.meta/forward.json") || exists(w.pendingPath("fix-x")) {
		t.Error("the start is not confirmed")
	}
}

// A kept behavior (no failing-first): a base origin already has goes as it was typed, with no bundle.
func TestAForwardedStartWhoseBaseOriginHasSendsNoBundle(t *testing.T) {
	w, r := bundleWriter(t)
	started := w.laneIn(r.local, startArgsOn("fix-x", r.clone, "--wt-branch", "feat/y", "--base", "main"),
		append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...)...)
	if started.code != 0 || strings.Contains(started.stdout, "bundle") || !strings.Contains(fileText(w.calls), "--create feat/y --base main ") {
		t.Fatal(started, fileText(w.calls))
	}
}

func TestABundleNeedingCommitsTheCloneThereLacksFetchesOriginThereOnce(t *testing.T) {
	w, r := bundleWriter(t)
	newer := fileCommit(t, r.seed, "two.txt", "two\n", "two")
	gitIn(t, "-C", r.seed, "push", "-q", "origin", "main")
	gitIn(t, "-C", r.local, "fetch", "-q", "origin")
	gitIn(t, "-C", r.local, "checkout", "-q", "-b", "feat/local", "origin/main")
	tip := fileCommit(t, r.local, "three.txt", "three\n", "three")
	if revOf(t, r.clone, "refs/remotes/origin/main") == newer {
		t.Fatal("the clone there is not behind")
	}
	started := w.laneIn(r.local, startArgsOn("fix-x", r.clone, "--wt-branch", "feat/y", "--base", "feat/local"),
		append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...)...)
	if started.code != 0 || revOf(t, r.clone, "refs/remotes/origin/main") != newer || !hasObject(r.clone, tip) ||
		!strings.Contains(fileText(w.calls), "--create feat/y --base "+tip+" ") {
		t.Fatal(started, fileText(w.calls))
	}
}

// forwardedBundle is `lane forwarded` on box2 of a start of feat/y in the clone with --base commit and the bundle at
// path as its envelope's file, its base_bundle spec merged with spec.
func (f *forward) forwardedBundle(r bundleRepos, commit, path string, spec map[string]any) laneRun {
	return f.forwardedBundleAt(ForwardInterface(), r.clone, commit, path, spec)
}

// forwardedBundleAt is forwardedBundle at forwarding interface iface, in the clone cwd.
func (f *forward) forwardedBundleAt(iface int, cwd, commit, path string, spec map[string]any) laneRun {
	return f.forwardedBundleOf(iface, cwd, "feat/y", commit, path, spec, nil)
}

// forwardedBundleOf is forwardedBundleAt of a start of branch, its envelope's start merged with start.
func (f *forward) forwardedBundleOf(iface int, cwd, branch, commit, path string, spec, extra map[string]any) laneRun {
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	bundle := map[string]any{"file": 0, "commit": commit, "ref": "feat/local", "origin": bundleOrigin}
	for key, value := range spec {
		bundle[key] = value
	}
	start := map[string]any{"role": nil, "routed": nil, "explicit": []any{}, "nonce": strings.Repeat("cd", 16), "base_bundle": bundle}
	for key, value := range extra {
		start[key] = value
	}
	envelope, _ := json.Marshal(map[string]any{"interface": iface, "nonce": strings.Repeat("ab", 16), "argv": []string{"start", "fix-x",
		"--kind", "claude", "--cwd", cwd, "--wt-branch", branch, "--base", commit}, "backend": "herdr",
		"caller":  map[string]any{"machine": "mac", "pane": "w9:p1", "target": "box2"},
		"files":   []any{map[string]any{"name": "base.bundle", "b64": base64.StdEncoding.EncodeToString(data)}},
		"cursors": map[string]any{}, "expect": map[string]any{}, "start": start, "held": false})
	var out laneRun
	f.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		var kept []string
		for _, entry := range f.env(append([]string{"XDG_STATE_HOME=" + filepath.Dir(f.peer), "XDG_CONFIG_HOME=" + f.base + "/peer-config",
			"HOME=" + f.peerHome, "FAKE_ON_PEER=1", "FAKE_WT_DIR=" + f.base}, bundleEnv...)...) {
			if !strings.HasPrefix(entry, "HERDR_PANE_ID=") && !strings.HasPrefix(entry, "HERDR_SOCKET_PATH=") {
				kept = append(kept, entry)
			}
		}
		out = runInput(f.t, f.laneBin, []string{"forwarded", "--interface", strconv.Itoa(iface)}, kept, string(envelope)+"\n")
	})
	return out
}

// bundleOf is a bundle of commit (through a short-lived ref) made in repo with the rev-list arguments rest.
func bundleOf(t *testing.T, repo, path, commit string, rest ...string) string {
	return namedBundle(t, repo, path, "refs/test/bundle", commit, rest...)
}

func namedBundle(t *testing.T, repo, path, ref, commit string, rest ...string) string {
	gitIn(t, "-C", repo, "update-ref", ref, commit)
	gitIn(t, append([]string{"-C", repo, "bundle", "create", "-q", path, ref}, rest...)...)
	gitIn(t, "-C", repo, "update-ref", "-d", ref)
	return path
}

func TestATargetRefusesABaseBundleThatFailsVerificationOrLacksTheCommitWithNothingCreated(t *testing.T) {
	w, r := bundleWriter(t)
	gitIn(t, "-C", r.local, "checkout", "-q", "-b", "feat/local")
	middle := fileCommit(t, r.local, "a.txt", "a\n", "a")
	tip := fileCommit(t, r.local, "b.txt", "b\n", "b")
	good := bundleOf(t, r.local, w.base+"/good.bundle", tip, "--not", "--remotes=origin")
	unverifiable := bundleOf(t, r.local, w.base+"/unverifiable.bundle", tip, "--not", middle) // needs a commit only here
	whole := bundleOf(t, r.local, w.base+"/whole.bundle", tip)
	plus := namedBundle(t, r.local, w.base+"/plus.bundle", "refs/test/a+b", tip, "--not", "--remotes=origin")
	garbage := w.base + "/garbage.bundle"
	os.WriteFile(garbage, []byte("not a bundle\n"), 0o644)
	cases := []struct {
		name, commit, path string
		spec               map[string]any
		said               string
	}{
		{"unverifiable", tip, unverifiable, nil, "its bundle fails verification here (error: Repository lacks these prerequisite commits"},
		{"another commit", middle, good, nil, "--base feat/local (" + middle[:12] + "): its bundle does not carry that commit; nothing was created"},
		{"whole history", tip, whole, nil, "its bundle needs no commit of this clone, so nothing ties it to this repository"},
		{"garbage", tip, garbage, nil, "not a git bundle; nothing was created"},
		{"refspec", tip, plus, nil, "its bundle names the ref 'refs/test/a+b'; nothing was created"},
		{"another origin", tip, good, map[string]any{"origin": "github.com/someone/else"},
			"its bundle comes from a clone of 'github.com/someone/else', and " + r.clone + " has origin '" + bundleOrigin + "'"},
		{"no such file", tip, good, map[string]any{"file": 3}, "the forwarded start carries a malformed base bundle; nothing was created"},
	}
	for _, item := range cases {
		out := w.forwardedBundle(r, item.commit, item.path, item.spec)
		trailer := trailerOf(out)
		if out.code == 0 || trailer == nil || trailer["created"] != false || !strings.Contains(out.stderr, item.said) {
			t.Error(item.name, trailer, out)
		}
		if left := gitOut(r.clone, "for-each-ref", "refs/loomatic/"); left != "" {
			t.Error(item.name, "a private ref is left", left)
		}
		if hasObject(r.clone, tip) {
			t.Fatal(item.name, "the commit reached the clone")
		}
		if strings.Contains(fileText(w.calls), "wt ") || exists(w.peer+"/fix-x/.meta/lane.json") {
			t.Fatal(item.name, "something was made", fileText(w.calls))
		}
	}
	taken := w.forwardedBundle(r, tip, good, nil)
	if taken.code != 0 || !hasObject(r.clone, tip) || gitOut(r.clone, "for-each-ref", "refs/loomatic/") != "" ||
		!strings.Contains(fileText(w.calls), "--create feat/y --base "+tip+" ") {
		t.Fatal(taken, fileText(w.calls))
	}
}

func TestABaseThatCannotTravelInABundleIsRefusedHereBeforeAnySSH(t *testing.T) {
	w, r := bundleWriter(t)
	branch := func(name string, body func()) {
		gitIn(t, "-C", r.local, "checkout", "-q", "-b", name, "main")
		body()
	}
	branch("feat/sub", func() {
		gitIn(t, "-C", r.local, "update-index", "--add", "--cacheinfo", "160000,"+revOf(t, r.local, "main")+",vendor/sub")
		gitIn(t, "-C", r.local, "commit", "-q", "-m", "submodule")
	})
	branch("feat/lfs", func() {
		fileCommit(t, r.local, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n", "lfs")
		fileCommit(t, r.local, "assets/x.bin", "binary\n", "asset")
	})
	branch("feat/big", func() { fileCommit(t, r.local, "big.txt", strings.Repeat("big\n", 100), "big") })
	gitIn(t, "-C", r.local, "checkout", "-q", "--orphan", "feat/orphan")
	fileCommit(t, r.local, "lone.txt", "lone\n", "lone")
	shallow := w.base + "/shallow"
	networkClone(t, r.origin, bundleURL, shallow, "--depth", "1")
	gitIn(t, "-C", shallow, "checkout", "-q", "-b", "feat/shallow")
	fileCommit(t, shallow, "s.txt", "s\n", "s")
	cases := []struct{ name, repo, base, said string }{
		{"submodule", r.local, "feat/sub", "its commits change a submodule commit"},
		{"lfs", r.local, "feat/lfs", "its commits change 'assets/x.bin', a Git LFS file"},
		{"big", r.local, "feat/big", "its bundle is "},
		{"orphan", r.local, "feat/orphan", "no commit of origin precedes it here"},
		{"shallow", shallow, "feat/shallow", "this clone is shallow"},
	}
	w.withConstants(map[string]any{"mux_lane.bundles.BUNDLE_MAX": 300}, func() {
		for _, item := range cases {
			calls := len(w.sshArgvs())
			refused := w.laneIn(item.repo, startArgsOn("fix-x", r.clone, "--wt-branch", "feat/y", "--base", item.base),
				append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...)...)
			if refused.code != 1 || !strings.Contains(refused.stderr, "is not on origin and cannot travel in a bundle: "+item.said) ||
				!strings.Contains(refused.stderr, "nothing was started") {
				t.Error(item.name, refused)
			}
			if len(w.sshArgvs()) != calls || exists(w.pendingPath("fix-x")) {
				t.Error(item.name, "it went out", w.sshArgvs())
			}
			if left := gitOut(item.repo, "for-each-ref", "refs/loomatic/"); left != "" {
				t.Error(item.name, "the bundle's ref is left", left)
			}
		}
	})
	if !strings.Contains(w.laneIn(r.local, startArgsOn("fix-x", r.clone, "--wt-branch", "feat/y", "--base", "feat/big"),
		append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...)...).stdout, "it travels to box2 in a bundle") {
		t.Error("a bundle under the default bound was refused")
	}
}

func TestABaseBundleTravelsToARexHostToo(t *testing.T) {
	r := newRemoteRex(t)
	writeScript(t, r.bin+"/wt", fakeWT)
	repos := newBundleRepos(t, r.tmp)
	gitIn(t, "-C", repos.local, "checkout", "-q", "-b", "feat/local")
	tip := fileCommit(t, repos.local, "a.txt", "a\n", "a")
	r.workdir = repos.local
	log := r.tmp + "/wt.log"
	started := r.lane([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", repos.clone, "--wt-branch", "feat/y",
		"--base", "feat/local"}, append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + log}, bundleEnv...)...)
	if started.code != 0 || !strings.Contains(started.stdout, "it travels to box2 in a bundle (1 commit, ") ||
		!strings.Contains(started.stdout, "received in a bundle into refs/loomatic/bundles/") || !hasObject(repos.clone, tip) ||
		!strings.Contains(fileText(log), "--create feat/y --base "+tip+" ") || gitOut(repos.clone, "for-each-ref", "refs/loomatic/") != "" {
		t.Fatal(started, fileText(log))
	}
}
