package lane

// The clone locator, `lane clone`, `--local` and the placement table (#407, PR 2), on the Herdr forwarding fixture
// (box2 with its own home, so its own ~/Sources) and on a Rex host (its own SOURCES_ROOT).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const exampleOrigin = "git@github.com:example-user/example-repo.git"

// remotesOf is the remote names and URLs of the checkout at path.
func remotesOf(t *testing.T, path string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, remote := range []string{"origin", "upstream", "box2", "backup"} {
		if out, err := gitOutput(path, "config", "--get", "remote."+remote+".url"); err == nil {
			found[remote] = out
		}
	}
	return found
}

func gitOutput(path string, args ...string) (string, error) {
	command := exec.Command("git", append([]string{"-C", path}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := command.Output()
	return strings.TrimSpace(string(out)), err
}

// forge is a bare "forge" holding example-repo (a .gitattributes routing *.bin through LFS, a submodule) and the
// submodule's repository; gitconfig (written to each home given) maps their GitHub URLs to them.
func forge(t *testing.T, base string, homes ...string) {
	t.Helper()
	sub, origin, seed, subSeed := base+"/forge/sub.git", base+"/forge/example-repo.git", base+"/seed", base+"/sub-seed"
	gitIn(t, "init", "-q", "--bare", "-b", "main", sub)
	gitIn(t, "clone", "-q", sub, subSeed)
	os.WriteFile(subSeed+"/sub.txt", []byte("sub\n"), 0o644)
	gitIn(t, "-C", subSeed, "add", ".")
	gitIn(t, "-C", subSeed, "commit", "-q", "-m", "sub")
	gitIn(t, "-C", subSeed, "push", "-q", "origin", "HEAD:main")
	config := "[url \"" + origin + "\"]\n\tinsteadOf = " + exampleOrigin + "\n" +
		"[url \"" + sub + "\"]\n\tinsteadOf = https://github.com/example-user/sub.git\n" +
		"[protocol \"file\"]\n\tallow = always\n"
	for _, home := range homes {
		os.MkdirAll(home, 0o755)
		os.WriteFile(home+"/.gitconfig", []byte(config), 0o644)
	}
	gitIn(t, "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, "clone", "-q", origin, seed)
	os.WriteFile(seed+"/.gitattributes", []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644)
	os.WriteFile(seed+"/README", []byte("example\n"), 0o644)
	gitIn(t, "-C", seed, "add", ".")
	gitIn(t, "-C", seed, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "vendor/sub")
	gitIn(t, "-C", seed, "config", "-f", ".gitmodules", "submodule.vendor/sub.url", "https://github.com/example-user/sub.git")
	gitIn(t, "-C", seed, "add", ".")
	gitIn(t, "-C", seed, "commit", "-q", "-m", "one")
	gitIn(t, "-C", seed, "push", "-q", "origin", "HEAD:main")
}

// localClone is this machine's clone of example-repo under sources, with forge and non-forge remotes, an untracked
// and an ignored file.
func localClone(t *testing.T, sources string) string {
	t.Helper()
	checkout := gitRepo(t, sources+"/example-user/example-repo", exampleOrigin)
	gitIn(t, "-C", checkout, "remote", "add", "upstream", "https://github.com/upstream-org/example-repo.git")
	gitIn(t, "-C", checkout, "remote", "add", "box2", "ssh://me@box2/home/me/Sources/example-user/example-repo")
	gitIn(t, "-C", checkout, "remote", "add", "backup", "/Volumes/Backup/example-repo.git")
	os.WriteFile(checkout+"/.gitignore", []byte(".env\n"), 0o644)
	os.WriteFile(checkout+"/.env", []byte("SECRET=never-travels\n"), 0o600)
	os.WriteFile(checkout+"/notes.txt", []byte("untracked\n"), 0o644)
	return checkout
}

const fakeGitLFS = "#!/bin/sh\necho \"$PWD: lfs $*\" >> \"$FAKE_DIR/git-lfs.log\"\n"

func TestLocateFindsACloneByOriginHereAndOnASavedMachine(t *testing.T) {
	f := newForward(t)
	there := gitRepo(t, f.peerHome+"/Sources/someone/renamed", "https://GitHub.com/Example-User/example-repo")
	gitRepo(t, f.peerHome+"/Sources/example-user/example-repo", "git@github.com:example-user/other.git")
	here := gitRepo(t, f.base+"/home/Sources/example-user/example-repo", exampleOrigin)
	found := f.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, "SOURCES_ROOT=")
	if found.code != 0 || found.stdout != there+"\n" {
		t.Fatal(found)
	}
	if !strings.Contains(fileText(f.calls), "ssh me@box: zsh -lc 'lane forwarded --interface 3'") {
		t.Fatal("not over the forwarding channel", fileText(f.calls))
	}
	asJSON := f.lane([]string{"locate", "https://github.com/example-user/example-repo", "--machine", "box2", "--json"},
		"SOURCES_ROOT=")
	data := map[string]any{}
	if json.Unmarshal([]byte(asJSON.stdout), &data); asJSON.code != 0 || data["machine"] != "box2" ||
		data["origin"] != "github.com/example-user/example-repo" || data["root"] != f.peerHome+"/Sources" ||
		!slices.Equal(anyList(data["paths"]), []any{there}) {
		t.Fatal(asJSON, data)
	}
	if local := f.lane([]string{"locate", "github.com/example-user/example-repo"}, "SOURCES_ROOT="); local.code != 0 ||
		local.stdout != here+"\n" {
		t.Fatal(local)
	}
	byPath := f.lane([]string{"locate", here, "--machine", "box2"}, "SOURCES_ROOT=")
	if byPath.code != 0 || byPath.stdout != there+"\n" {
		t.Fatal("a checkout's path names its origin", byPath)
	}
	none := f.lane([]string{"locate", "git@github.com:example-user/missing.git", "--machine", "box2"}, "SOURCES_ROOT=")
	if none.code != 1 || none.stdout != "" || !strings.Contains(none.stderr, "no clone of github.com/example-user/missing under "+
		f.peerHome+"/Sources on box2") {
		t.Fatal(none)
	}
	gitRepo(t, f.peerHome+"/Sources/fork/example-repo", exampleOrigin)
	several := f.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, "SOURCES_ROOT=")
	if several.code != 1 || !strings.Contains(several.stderr, "2 clones of github.com/example-user/example-repo on box2") ||
		!strings.Contains(several.stdout, there) {
		t.Fatal(several)
	}
	if bad := f.lane([]string{"locate", "/no/such/checkout"}); bad.code != 1 || !strings.Contains(bad.stderr, "is no Git checkout here") {
		t.Fatal(bad)
	}
}

func TestCloneMakesTheMissingCloneThereWithTheForgeRemotesOnly(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.bin+"/git-lfs", fakeGitLFS)
	forge(t, f.base, f.base+"/home", f.peerHome)
	checkout := localClone(t, f.base+"/home/Sources")
	cloned := f.lane([]string{"clone", "github.com/example-user/example-repo", "--machine", "box2"}, "SOURCES_ROOT=")
	destination := f.peerHome + "/Sources/example-user/example-repo"
	if cloned.code != 0 || !strings.Contains(cloned.stdout, "lane clone: cloned "+exampleOrigin+" into "+destination+" on box2") {
		t.Fatal(cloned)
	}
	remotes := remotesOf(t, destination)
	if len(remotes) != 2 || remotes["origin"] != exampleOrigin || remotes["upstream"] != "https://github.com/upstream-org/example-repo.git" {
		t.Fatal("only the forge remotes travel", remotes)
	}
	if !exists(destination+"/README") || !exists(destination+"/vendor/sub/sub.txt") {
		t.Fatal("not checked out with its submodule")
	}
	if exists(destination+"/.env") || exists(destination+"/notes.txt") {
		t.Fatal("an ignored or untracked file travelled")
	}
	if lfs := fileText(f.base + "/git-lfs.log"); !strings.Contains(lfs, destination+": lfs pull") {
		t.Fatal("no git lfs pull", lfs)
	}
	if !exists(checkout + "/.env") {
		t.Fatal("the local clone changed")
	}
	again := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--json"}, "SOURCES_ROOT=")
	data := map[string]any{}
	if json.Unmarshal([]byte(again.stdout), &data); again.code != 0 || data["created"] != false || data["path"] != destination {
		t.Fatal("an existing clone is reported, not cloned again", again)
	}
}

func TestCloneNeverOverwritesOrMovesAnExistingDirectory(t *testing.T) {
	f := newForward(t)
	forge(t, f.base, f.base+"/home", f.peerHome)
	localClone(t, f.base+"/home/Sources")
	taken := gitRepo(t, f.peerHome+"/Sources/example-user/example-repo", "git@github.com:someone-else/example-repo.git")
	os.WriteFile(taken+"/mine.txt", []byte("keep\n"), 0o644)
	refused := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, "SOURCES_ROOT=")
	if refused.code != 1 || !strings.Contains(refused.stderr, taken+" exists on box2 and is no clone of github.com/example-user/example-repo "+
		"(its origin: git@github.com:someone-else/example-repo.git): it is never overwritten or moved; nothing was done") ||
		fileText(taken+"/mine.txt") != "keep\n" || remotesOf(t, taken)["origin"] != "git@github.com:someone-else/example-repo.git" {
		t.Fatal(refused)
	}
	os.RemoveAll(taken)
	os.MkdirAll(taken, 0o755) // even an empty directory is someone's
	if refused := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, "SOURCES_ROOT="); refused.code != 1 ||
		!strings.Contains(refused.stderr, "not a primary Git checkout") || exists(taken+"/.git") {
		t.Fatal(refused)
	}
}

func TestCloneRefusalsBeforeAnySSH(t *testing.T) {
	f := newForward(t)
	if noMachine := f.lane([]string{"clone", exampleOrigin}); noMachine.code != 2 || !strings.Contains(noMachine.stderr, "--machine is required") {
		t.Fatal(noMachine)
	}
	noURL := f.lane([]string{"clone", "github.com/example-user/example-repo", "--machine", "box2"}, "SOURCES_ROOT=")
	if noURL.code != 1 || !strings.Contains(noURL.stderr, "no clone of github.com/example-user/example-repo here to take its clone URL "+
		"from: give the URL") {
		t.Fatal(noURL)
	}
	if local := f.lane([]string{"clone", "/tmp/somewhere", "--machine", "box2"}); local.code != 1 {
		t.Fatal(local)
	}
	secret := "https://user:s3cret-token@github.com/example-user/example-repo.git"
	if withToken := f.lane([]string{"clone", secret, "--machine", "box2"}); withToken.code != 1 ||
		!strings.Contains(withToken.stderr, "carries credentials") || strings.Contains(withToken.stdout+withToken.stderr, "s3cret") {
		t.Fatal(withToken)
	}
	if injected := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--with-remote", "x=/srv/x"}); injected.code != 2 {
		t.Fatal(injected)
	}
	if strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal("a refused clone reached the machine", fileText(f.calls))
	}
}

func TestATargetWithoutTheCommandIsNamedForTheSync(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.bin+"/older-lane", "#!/bin/sh\ncat > /dev/null\nprintf '\\036lane-forwarded %s\\n' '"+
		`{"interface": 3, "error": "envelope", "message": "invalid envelope: \"locate\" is not a forwarded command; nothing was done here", "created": false}`+
		"'\nexit 2\n")
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "older-lane"}, func() {
		older := f.lane([]string{"locate", exampleOrigin, "--machine", "box2"})
		if older.code != 1 || !strings.Contains(older.stderr, "the lane on box2 has no `lane locate`: sync the mux component there") {
			t.Fatal(older)
		}
	})
}

func TestARexHostLocatesAndClonesByItsOwnSourcesRoot(t *testing.T) {
	r := newRemoteRex(t)
	peerSources, localSources := r.tmp+"/peer-src", r.tmp+"/local-src"
	writeScript(t, r.bin+"/zsh", strings.Replace(rexHostZsh, "FAKE_ON_PEER=1", "FAKE_ON_PEER=1 SOURCES_ROOT=\"$FAKE_PEER_SOURCES\"", 1))
	writeScript(t, r.bin+"/git-lfs", fakeGitLFS)
	forge(t, r.tmp, r.home)
	localClone(t, localSources)
	env := []string{"SOURCES_ROOT=" + localSources, "FAKE_PEER_SOURCES=" + peerSources, "FAKE_DIR=" + r.tmp}
	if none := r.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, env...); none.code != 1 ||
		!strings.Contains(none.stderr, "no clone of github.com/example-user/example-repo under "+peerSources+" on box2") {
		t.Fatal(none)
	}
	cloned := r.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, env...)
	destination := peerSources + "/example-user/example-repo"
	if cloned.code != 0 || !exists(destination+"/vendor/sub/sub.txt") || len(remotesOf(t, destination)) != 2 {
		t.Fatal(cloned, remotesOf(t, destination))
	}
	if found := r.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, env...); found.code != 0 || found.stdout != destination+"\n" {
		t.Fatal(found)
	}
	if !strings.Contains(fileText(r.sshLog), "lane forwarded --interface 3") {
		t.Fatal(fileText(r.sshLog))
	}
}

func TestLocalKeepsTheStartHereAndNeverCombinesWithMachine(t *testing.T) {
	f := newForward(t)
	both := f.lane([]string{"start", "fix-l", "--kind", "claude", "--cwd", f.worktree, "--local", "--machine", "box2"})
	if both.code != 2 || !strings.Contains(both.stderr, "not allowed with argument") || strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal(both)
	}
	here := f.lane([]string{"start", "fix-l", "--kind", "claude", "--cwd", f.worktree, "--local"})
	if here.code != 0 || !exists(f.lanes+"/fix-l/.meta/lane.json") || exists(f.lanes+"/fix-l/.meta/forward.json") ||
		strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal(here)
	}
}

func TestAnInvalidPlacementTableRefusesEveryStartBeforeAnythingIsMade(t *testing.T) {
	f := newForward(t)
	config := f.base + "/config/loomux/config.toml"
	os.MkdirAll(filepath.Dir(config), 0o755)
	os.WriteFile(config, []byte("backend = \"herdr\"\n[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 1\n"+
		"[placement.machines.box2]\nweight = 0\n"), 0o644)
	for _, flags := range [][]string{{"--machine", "box2"}, {"--local"}, nil} {
		refused := f.lane(append([]string{"start", "fix-p", "--kind", "claude", "--cwd", f.worktree}, flags...))
		if refused.code != 1 || !strings.Contains(refused.stderr, config+": placement.machines.box2.weight: 0 is not a positive number; "+
			"nothing was started") || exists(f.lanes+"/fix-p") || strings.Contains(fileText(f.calls), "ssh ") {
			t.Fatal(flags, refused)
		}
	}
	if rerouted := f.lane([]string{"reroute", "fix-p"}); rerouted.code != 1 || !strings.Contains(rerouted.stderr,
		"placement.machines.box2.weight: 0 is not a positive number; nothing was done") {
		t.Fatal(rerouted)
	}
	os.WriteFile(config, []byte("backend = \"herdr\"\n[placement]\npolicy = \"off\"\n"), 0o644)
	if started := f.lane([]string{"start", "fix-p", "--kind", "claude", "--cwd", f.worktree}); started.code != 0 ||
		strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal("a valid table changes no start yet", started)
	}
}
