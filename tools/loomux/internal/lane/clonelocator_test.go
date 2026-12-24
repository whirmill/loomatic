package lane

// The clone locator, `lane clone`, `--local` and the placement table (#407, PR 2), on the Herdr forwarding fixture
// (box2 with its own home, so its own ~/Sources) and on a Rex host (its own SOURCES_ROOT).

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

const exampleOrigin = "git@github.com:example-user/example-repo.git"

// sealed is what every lane run of these tests starts with, before its own extras (which win): no sources root of
// the caller's (gokit drops it too) and Git reaching no network, so a regressed refusal never clones from or into a
// real place.
func sealed(extra ...string) []string {
	return append([]string{"SOURCES_ROOT=", "GIT_ALLOW_PROTOCOL=file"}, extra...)
}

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
	found := f.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, sealed()...)
	if found.code != 0 || found.stdout != there+"\n" {
		t.Fatal(found)
	}
	if !strings.Contains(fileText(f.calls), "ssh me@box: zsh -lc 'lane forwarded --interface "+strconv.Itoa(startInterface())+"'") {
		t.Fatal("not over the forwarding channel", fileText(f.calls))
	}
	asJSON := f.lane([]string{"locate", "https://github.com/example-user/example-repo", "--machine", "box2", "--json"}, sealed()...)
	data := map[string]any{}
	if json.Unmarshal([]byte(asJSON.stdout), &data); asJSON.code != 0 || data["machine"] != "box2" ||
		data["origin"] != "github.com/example-user/example-repo" || data["root"] != f.peerHome+"/Sources" ||
		!slices.Equal(anyList(data["paths"]), []any{there}) {
		t.Fatal(asJSON, data)
	}
	if local := f.lane([]string{"locate", "github.com/example-user/example-repo"}, sealed()...); local.code != 0 ||
		local.stdout != here+"\n" {
		t.Fatal(local)
	}
	byPath := f.lane([]string{"locate", here, "--machine", "box2"}, sealed()...)
	if byPath.code != 0 || byPath.stdout != there+"\n" {
		t.Fatal("a checkout's path names its origin", byPath)
	}
	none := f.lane([]string{"locate", "git@github.com:example-user/missing.git", "--machine", "box2"}, sealed()...)
	if none.code != 1 || none.stdout != "" || !strings.Contains(none.stderr, "no clone of github.com/example-user/missing under "+
		f.peerHome+"/Sources on box2") {
		t.Fatal(none)
	}
	gitRepo(t, f.peerHome+"/Sources/fork/example-repo", exampleOrigin)
	several := f.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, sealed()...)
	if several.code != 1 || !strings.Contains(several.stderr, "2 clones of github.com/example-user/example-repo on box2") ||
		!strings.Contains(several.stdout, there) {
		t.Fatal(several)
	}
	if bad := f.lane([]string{"locate", "/no/such/checkout"}, sealed()...); bad.code != 1 || !strings.Contains(bad.stderr, "is no Git checkout here") {
		t.Fatal(bad)
	}
}

func TestCloneMakesTheMissingCloneThereWithTheForgeRemotesOnly(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.bin+"/git-lfs", fakeGitLFS)
	forge(t, f.base, f.base+"/home", f.peerHome)
	checkout := localClone(t, f.base+"/home/Sources")
	cloned := f.lane([]string{"clone", "github.com/example-user/example-repo", "--machine", "box2"}, sealed()...)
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
	again := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--json"}, sealed()...)
	data := map[string]any{}
	if json.Unmarshal([]byte(again.stdout), &data); again.code != 0 || data["created"] != false || data["path"] != destination {
		t.Fatal("an existing clone is reported, not cloned again", again)
	}
}

// Acceptance (#443): a GitLab subgroup's repository is cloned there at $SOURCES_ROOT/<group>/<subgroup>/<repo>, found
// there by `lane locate` at that depth, and never cloned through a link on the way.
func TestCloneMakesASubgroupCloneThereAtItsNestedPath(t *testing.T) {
	f := newForward(t)
	const url = "git@gitlab.com:group/sub/project.git"
	bare, seed := f.base+"/forge/project.git", f.base+"/project-seed"
	gitIn(t, "init", "-q", "--bare", "-b", "main", bare)
	gitIn(t, "clone", "-q", bare, seed)
	os.WriteFile(seed+"/README", []byte("subgroup\n"), 0o644)
	gitIn(t, "-C", seed, "add", ".")
	gitIn(t, "-C", seed, "commit", "-q", "-m", "one")
	gitIn(t, "-C", seed, "push", "-q", "origin", "HEAD:main")
	config := "[url \"" + bare + "\"]\n\tinsteadOf = git@gitlab.com:group/sub/project.git\n" +
		"[url \"" + bare + "\"]\n\tinsteadOf = git@gitlab.com:evil/sub/project.git\n[protocol \"file\"]\n\tallow = always\n"
	for _, home := range []string{f.base + "/home", f.peerHome} {
		os.WriteFile(home+"/.gitconfig", []byte(config), 0o644)
	}
	cloned := f.lane([]string{"clone", url, "--machine", "box2"}, sealed()...)
	destination := f.peerHome + "/Sources/group/sub/project"
	if cloned.code != 0 || !strings.Contains(cloned.stdout, "lane clone: cloned "+url+" into "+destination+" on box2") ||
		fileText(destination+"/README") != "subgroup\n" || remotesOf(t, destination)["origin"] != url {
		t.Fatal(cloned)
	}
	found := f.lane([]string{"locate", "https://gitlab.com/group/sub/project", "--machine", "box2", "--json"}, sealed()...)
	data := map[string]any{}
	if json.Unmarshal([]byte(found.stdout), &data); found.code != 0 || data["origin"] != "gitlab.com/group/sub/project" ||
		!slices.Equal(anyList(data["paths"]), []any{destination}) {
		t.Fatal("the subgroup clone is not found there", found)
	}
	again := f.lane([]string{"clone", url, "--machine", "box2", "--json"}, sealed()...)
	if json.Unmarshal([]byte(again.stdout), &data); again.code != 0 || data["created"] != false || data["path"] != destination {
		t.Fatal("the existing subgroup clone is cloned again", again)
	}
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, f.peerHome+"/Sources/evil")
	linked := f.lane([]string{"clone", "git@gitlab.com:evil/sub/project.git", "--machine", "box2"}, sealed()...)
	if entries, _ := os.ReadDir(elsewhere); linked.code != 1 || len(entries) != 0 ||
		!strings.Contains(linked.stderr, f.peerHome+"/Sources/evil is a symbolic link") {
		t.Fatal("a clone went through a link on the way", linked, entries)
	}
}

func TestCloneNeverOverwritesOrMovesAnExistingDirectory(t *testing.T) {
	f := newForward(t)
	forge(t, f.base, f.base+"/home", f.peerHome)
	localClone(t, f.base+"/home/Sources")
	taken := gitRepo(t, f.peerHome+"/Sources/example-user/example-repo", "git@github.com:someone-else/example-repo.git")
	os.WriteFile(taken+"/mine.txt", []byte("keep\n"), 0o644)
	refused := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed()...)
	if refused.code != 1 || !strings.Contains(refused.stderr, taken+" exists on box2 and is no clone of github.com/example-user/example-repo "+
		"(its origin: git@github.com:someone-else/example-repo.git): it is never overwritten or moved; nothing was done") ||
		fileText(taken+"/mine.txt") != "keep\n" || remotesOf(t, taken)["origin"] != "git@github.com:someone-else/example-repo.git" {
		t.Fatal(refused)
	}
	os.RemoveAll(taken)
	os.MkdirAll(taken, 0o755) // even an empty directory is someone's
	if refused := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed()...); refused.code != 1 ||
		!strings.Contains(refused.stderr, "not a primary Git checkout") || exists(taken+"/.git") {
		t.Fatal(refused)
	}
}

func TestCloneRefusalsBeforeAnySSH(t *testing.T) {
	f := newForward(t)
	if noMachine := f.lane([]string{"clone", exampleOrigin}, sealed()...); noMachine.code != 2 || !strings.Contains(noMachine.stderr, "--machine is required") {
		t.Fatal(noMachine)
	}
	noURL := f.lane([]string{"clone", "github.com/example-user/example-repo", "--machine", "box2"}, sealed()...)
	if noURL.code != 1 || !strings.Contains(noURL.stderr, "no clone of github.com/example-user/example-repo here to take its clone URL "+
		"from: give the URL") {
		t.Fatal(noURL)
	}
	if local := f.lane([]string{"clone", "/tmp/somewhere", "--machine", "box2"}, sealed()...); local.code != 1 {
		t.Fatal(local)
	}
	secret := "https://user:s3cret-token@github.com/example-user/example-repo.git"
	// the run's output is never printed: it would hold the secret if the refusal leaked it
	if refused := f.lane([]string{"clone", secret, "--machine", "box2"}, sealed()...); refused.code != 1 ||
		!strings.Contains(refused.stderr, "carries credentials") || strings.Contains(refused.stdout+refused.stderr, "s3cret") {
		t.Fatalf("code=%d, says carries credentials=%v, leaked=%v", refused.code, strings.Contains(refused.stderr,
			"carries credentials"), strings.Contains(refused.stdout+refused.stderr, "s3cret"))
	}
	if injected := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--with-remote", "x=/srv/x"}, sealed()...); injected.code != 2 {
		t.Fatal(injected)
	}
	// an uppercase scheme Git would not read as written is refused, never replaced by this machine's clone's URL
	localClone(t, f.base+"/home/Sources")
	upper := f.lane([]string{"clone", "HTTPS://github.com/example-user/example-repo.git", "--machine", "box2"}, sealed()...)
	if upper.code != 1 || !strings.Contains(upper.stderr, `'HTTPS://github.com/example-user/example-repo.git' is no clone URL Git `+
		`reads as written: spell its scheme in lowercase`) {
		t.Fatal(upper)
	}
	upperSecret := "HTTPS://user:s3cret-token@github.com/example-user/example-repo.git"
	if refused := f.lane([]string{"clone", upperSecret, "--machine", "box2"}, sealed()...); refused.code != 1 ||
		!strings.Contains(refused.stderr, "carries credentials") || strings.Contains(refused.stdout+refused.stderr, "s3cret") {
		t.Fatalf("uppercase: code=%d, says carries credentials=%v, leaked=%v", refused.code, strings.Contains(refused.stderr,
			"carries credentials"), strings.Contains(refused.stdout+refused.stderr, "s3cret"))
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
		older := f.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, sealed()...)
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
	if none := r.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, sealed(env...)...); none.code != 1 ||
		!strings.Contains(none.stderr, "no clone of github.com/example-user/example-repo under "+peerSources+" on box2") {
		t.Fatal(none)
	}
	cloned := r.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed(env...)...)
	destination := peerSources + "/example-user/example-repo"
	if cloned.code != 0 || !exists(destination+"/vendor/sub/sub.txt") || len(remotesOf(t, destination)) != 2 {
		t.Fatal(cloned, remotesOf(t, destination))
	}
	if found := r.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, sealed(env...)...); found.code != 0 || found.stdout != destination+"\n" {
		t.Fatal(found)
	}
	if !strings.Contains(fileText(r.sshLog), "lane forwarded --interface "+strconv.Itoa(startInterface())) {
		t.Fatal(fileText(r.sshLog))
	}
}

func TestLocalKeepsTheStartHereAndNeverCombinesWithMachine(t *testing.T) {
	f := newForward(t)
	both := f.lane([]string{"start", "fix-l", "--kind", "claude", "--cwd", f.worktree, "--local", "--machine", "box2"}, sealed()...)
	if both.code != 2 || !strings.Contains(both.stderr, "not allowed with argument") || strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal(both)
	}
	here := f.lane([]string{"start", "fix-l", "--kind", "claude", "--cwd", f.worktree, "--local"}, sealed()...)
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
		refused := f.lane(append([]string{"start", "fix-p", "--kind", "claude", "--cwd", f.worktree}, flags...), sealed()...)
		if refused.code != 1 || !strings.Contains(refused.stderr, config+": placement.machines.box2.weight: 0 is not a positive number; "+
			"nothing was started") || exists(f.lanes+"/fix-p") || strings.Contains(fileText(f.calls), "ssh ") {
			t.Fatal(flags, refused)
		}
	}
	if rerouted := f.lane([]string{"reroute", "fix-p"}, sealed()...); rerouted.code != 1 || !strings.Contains(rerouted.stderr,
		"placement.machines.box2.weight: 0 is not a positive number; nothing was done") {
		t.Fatal(rerouted)
	}
	os.WriteFile(config, []byte("backend = \"herdr\"\n[placement]\npolicy = \"off\"\n"), 0o644)
	if started := f.lane([]string{"start", "fix-p", "--kind", "claude", "--cwd", f.worktree}, sealed()...); started.code != 0 ||
		strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal("a valid table changes no start yet", started)
	}
}

// envelopes is every envelope a recording REMOTE_TOOL got (one per line): its argv and whether it is held.
func envelopes(t *testing.T, path string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(fileText(path)), "\n") {
		data := map[string]any{}
		if line != "" && json.Unmarshal([]byte(line), &data) == nil {
			found = append(found, data)
		}
	}
	return found
}

func TestTheForwardedArgvEndsWithDashDashAndTheClonesHeld(t *testing.T) {
	f := newForward(t)
	recorded := f.base + "/envelopes.log"
	writeScript(t, f.bin+"/recording-lane", "#!/bin/sh\nhead -n 1 >> \""+recorded+"\"\nexit 3\n")
	checkout := localClone(t, f.base+"/home/Sources")
	gitIn(t, "-C", checkout, "config", "--add", "remote.upstream.url", "https://github.com/upstream-org/mirror.git")
	gitIn(t, "-C", checkout, "config", "remote.evil.url", "-oProxyCommand=id@github.com:example-user/example-repo.git")
	https := "https://github.com/example-user/example-repo.git"
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "recording-lane"}, func() {
		f.lane([]string{"locate", exampleOrigin, "--machine", "box2"}, sealed()...)
		f.lane([]string{"clone", https, "--machine", "box2", "--timeout-min", "1"}, sealed()...)
	})
	sent := envelopes(t, recorded)
	if len(sent) != 2 {
		t.Fatal(fileText(recorded))
	}
	locate, clone := anyList(sent[0]["argv"]), anyList(sent[1]["argv"])
	if !slices.Equal(locate, []any{"locate", "--json", "--", "github.com/example-user/example-repo"}) {
		t.Error("an origin goes after --", locate)
	}
	if len(clone) < 3 || clone[0] != "clone" || clone[len(clone)-2] != "--" || clone[len(clone)-1] != https {
		t.Error("the URL given goes after --, never replaced by this machine's clone's", clone)
	}
	var remotes []string
	for index, word := range clone {
		if word == "--with-remote" {
			remotes = append(remotes, clone[index+1].(string))
		}
	}
	if !slices.Equal(remotes, []string{"upstream=https://github.com/upstream-org/example-repo.git"}) {
		t.Error("one URL per remote, and a user starting with - never travels", remotes)
	}
	if sent[1]["held"] != true {
		t.Error("a clone is held: it stops there when this call ends", sent[1]["held"])
	}
}

func TestCloneNeverPrintsCredentialsOfAnOrigin(t *testing.T) {
	f := newForward(t)
	forge(t, f.base, f.base+"/home", f.peerHome)
	localClone(t, f.base+"/home/Sources")
	gitRepo(t, f.peerHome+"/Sources/example-user/example-repo", "https://user:s3cret@github.com/someone-else/example-repo.git")
	taken := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed()...)
	if taken.code != 1 || !strings.Contains(taken.stderr, "(its origin: https://<redacted>@github.com/someone-else/example-repo.git)") ||
		strings.Contains(taken.stdout+taken.stderr, "s3cret") {
		t.Fatalf("code=%d, redacted=%v, leaked=%v", taken.code, strings.Contains(taken.stderr, "<redacted>"),
			strings.Contains(taken.stdout+taken.stderr, "s3cret"))
	}
	hostOnly := gitRepo(t, f.base+"/host-only", "https://user:s3cret@github.com")
	for _, args := range [][]string{{"locate", hostOnly}, {"locate", "https://user:s3cret@github.com"}} {
		if refused := f.lane(args, sealed()...); refused.code != 1 || !strings.Contains(refused.stderr, "<redacted>") ||
			strings.Contains(refused.stdout+refused.stderr, "s3cret") {
			t.Errorf("%v: code=%d, redacted=%v, leaked=%v", args[1] == hostOnly, refused.code,
				strings.Contains(refused.stderr, "<redacted>"), strings.Contains(refused.stdout+refused.stderr, "s3cret"))
		}
	}
}

func TestARefusedForwardedRemoteNamesNoCredentialsAndANameOnce(t *testing.T) {
	// hermetic even if a refusal regressed: a sources root of its own, and Git reaches no network
	t.Setenv("SOURCES_ROOT", t.TempDir())
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	_, err := cloneHere(CloneArgs{Origin: exampleOrigin, TimeoutMin: 1,
		Remotes: []string{"upstream=https://user:s3cret@github.com/upstream-org/example-repo.git"}})
	if err == nil || !strings.Contains(err.Error(), "upstream=https://<redacted>@github.com") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("refused=%v, leaked=%v", err != nil, err != nil && strings.Contains(err.Error(), "s3cret"))
	}
	_, err = cloneHere(CloneArgs{Origin: exampleOrigin, TimeoutMin: 1, Remotes: []string{
		"upstream=https://github.com/upstream-org/example-repo.git", "upstream=https://github.com/upstream-org/mirror.git"}})
	if err == nil || !strings.Contains(err.Error(), `--with-remote 'upstream' is given twice; nothing was done`) {
		t.Error(err)
	}
	// an item without NAME= (a corrupt envelope's) is refused redacted: it may be a whole URL with credentials
	_, err = cloneHere(CloneArgs{Origin: exampleOrigin, TimeoutMin: 1,
		Remotes: []string{"https://user:s3cret@github.com/upstream-org/example-repo.git"}})
	if err == nil || !strings.Contains(err.Error(), "--with-remote 'https://<redacted>@github.com/upstream-org/example-repo.git' is no "+
		"NAME=URL") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("no name: refused=%v, leaked=%v", err != nil, err != nil && strings.Contains(err.Error(), "s3cret"))
	}
	// a credential URL whose password or query holds '=' is no NAME=URL either: never printed in clear
	for _, item := range []string{"https://user:s3cret=@github.com/a/b", "https://user:s3cret@github.com/a/b?k=v"} {
		_, err = cloneHere(CloneArgs{Origin: exampleOrigin, TimeoutMin: 1, Remotes: []string{item}})
		if err == nil || !strings.Contains(err.Error(), "is no NAME=URL") || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: refused=%v, leaked=%v", item, err != nil, err != nil && strings.Contains(err.Error(), "s3cret"))
		}
	}
}

func TestCloneRefusesANaNInfiniteOrOverflowingTimeout(t *testing.T) {
	f := newForward(t)
	for _, value := range []string{"nan", "inf", "-inf", "1e300", "0", strconv.FormatFloat(math.MaxInt64/6e10, 'g', -1, 64)} {
		// sealed: Git reaches no network even if a timeout passed
		refused := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--timeout-min=" + value}, sealed()...)
		if refused.code != 2 || !strings.Contains(refused.stderr, "--timeout-min must be a positive number of minutes") {
			t.Error(value, refused)
		}
	}
	if strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal("a refused timeout reached the machine", fileText(f.calls))
	}
}

// hangingGit is a git that, for a clone on the peer, writes into its destination, then (FAKE_GIT_MODE) hangs in a child
// it waits for (its pid in git-child.pid), or locks a directory there and fails; any other Git command is the real one.
func hangingGit(t *testing.T, bin string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	writeScript(t, bin+"/git", `#!/bin/sh
if [ "$1" = clone ] && [ -n "$FAKE_ON_PEER" ]; then
  for last; do :; done
  mkdir -p "$last/.git" && echo partial > "$last/.git/partial"
  case "$FAKE_GIT_MODE" in
  hang) sh -c 'echo $$ > "$FAKE_DIR/git-child.pid"; exec sleep 300' > /dev/null 2>&1 ;;
  lock) mkdir -p "$last/locked" && touch "$last/locked/file" && chmod 0555 "$last/locked" ;;
  esac
  echo "fatal: could not read from remote repository" >&2
  exit 128
fi
exec "`+real+`" "$@"
`)
}

// gitChild is the pid of the hanging clone's child, once it wrote it; killed with the test.
func gitChild(t *testing.T, base string) int {
	t.Helper()
	path := base + "/git-child.pid"
	waitUntil(30*time.Second, func() bool { return strings.TrimSpace(fileText(path)) != "" })
	pid, err := strconv.Atoi(strings.TrimSpace(fileText(path)))
	if err != nil {
		t.Fatal("the clone never started", err)
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func gone(pid int) bool {
	return waitUntil(10*time.Second, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH })
}

func TestAFailedOrTimedOutCloneLeavesNothingAndKillsItsGitGroup(t *testing.T) {
	f := newForward(t)
	hangingGit(t, f.bin)
	destination := f.peerHome + "/Sources/example-user/example-repo"
	failed := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed()...)
	if failed.code != 1 || !strings.Contains(failed.stderr, "exited 128: fatal: could not read from remote repository; nothing was kept") ||
		exists(destination) {
		t.Fatal(failed)
	}
	timedOut := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--timeout-min", "0.02"}, sealed("FAKE_GIT_MODE=hang")...)
	child := gitChild(t, f.base)
	if timedOut.code != 1 || !strings.Contains(timedOut.stderr, "timed out (--timeout-min); nothing was kept") || exists(destination) {
		t.Fatal(timedOut)
	}
	if !gone(child) {
		t.Fatal("the clone's child outlived its timeout")
	}
	if os.Geteuid() == 0 {
		return // root removes a read-only directory's entries
	}
	t.Cleanup(func() { os.Chmod(destination+"/locked", 0o755) })
	locked := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed("FAKE_GIT_MODE=lock")...)
	if locked.code != 1 || !strings.Contains(locked.stderr, destination+" could not be removed (") ||
		!strings.Contains(locked.stderr, "remove it by hand") || strings.Contains(locked.stderr, "nothing was kept") {
		t.Fatal("a directory left behind is named", locked)
	}
}

func TestAnInterruptedCloneThereStopsItsGitAndLeavesNothing(t *testing.T) {
	f := newForward(t)
	hangingGit(t, f.bin)
	destination := f.peerHome + "/Sources/example-user/example-repo"
	clone := spawnProgram(t, f.laneBin, []string{"clone", exampleOrigin, "--machine", "box2"},
		f.env(sealed("FAKE_GIT_MODE=hang")...))
	child := gitChild(t, f.base)
	if !exists(destination + "/.git/partial") {
		t.Fatal("the clone never wrote there")
	}
	syscall.Kill(-clone.command.Process.Pid, syscall.SIGTERM) // the coordinator interrupted: its group, SSH with it
	if !gone(child) {
		t.Fatal("the clone's Git outlived its caller")
	}
	if !waitUntil(10*time.Second, func() bool { return !exists(destination) }) {
		t.Fatal("an interrupted clone left its directory")
	}
	if scratch, _ := os.ReadDir(f.peer + "/.forwarded"); len(scratch) != 0 {
		t.Error("the forwarded command left its scratch directory", scratch)
	}
}

func TestUsesLFSReadsAttributesNotCommentsNegationsOrLinks(t *testing.T) {
	osTest(t, "it starts a real child process (gitIn)")
	repo := gitRepo(t, filepath.Join(t.TempDir(), "repo"), "")
	write := func(name, text string) {
		os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755)
		os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644)
	}
	write(".gitattributes", "# *.bin filter=lfs diff=lfs merge=lfs -text\n*.psd -filter=lfs\n*.a !filter=lfs\n*.txt text\n")
	write("sub/.gitattributes", "*.x filter=lfs-like\n")
	os.MkdirAll(repo+"/linked", 0o755)
	os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), repo+"/linked/.gitattributes") // dangling, outside the repository
	os.WriteFile(filepath.Join(filepath.Dir(repo), "outside"), []byte("*.bin filter=lfs\n"), 0o644)
	os.Symlink(filepath.Join(filepath.Dir(repo), "outside"), repo+"/sub/deeper-link")
	os.MkdirAll(repo+"/other", 0o755)
	os.Symlink("../../outside", repo+"/other/.gitattributes")
	gitIn(t, "-C", repo, "add", ".")
	deadline := time.Now().Add(time.Minute)
	if lfs, err := usesLFS(deadline, repo); err != nil || lfs {
		t.Fatalf("a comment, an unset or negated filter, or a link is no LFS: %v %v", lfs, err)
	}
	write("sub/.gitattributes", "*.x filter=lfs-like\n\"with space.bin\"\tfilter=lfs diff=lfs\n")
	gitIn(t, "-C", repo, "add", ".")
	if lfs, err := usesLFS(deadline, repo); err != nil || !lfs {
		t.Fatalf("filter=lfs on a line is LFS: %v %v", lfs, err)
	}
}

func TestCloneCoverage(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.bin+"/git-lfs", "#!/bin/sh\necho 'git: lfs is not a git command' >&2\nexit 1\n")
	forge(t, f.base, f.base+"/home", f.peerHome)
	inside := f.lane([]string{"clone", exampleOrigin, "--machine", "box2"}, sealed("LOOMATIC_LANE=lane-x")...)
	if inside.code != 1 || !strings.Contains(inside.stderr, "refused inside lane lane-x") || strings.Contains(fileText(f.calls), "ssh ") {
		t.Fatal("a worker lane never clones", inside)
	}
	hidden := f.lane([]string{"clone", "git@gitlab.com:group/.git/project.git", "--machine", "box2"}, sealed()...)
	if hidden.code != 1 || !strings.Contains(hidden.stderr, `gitlab.com/group/.git/project: ".git" is no directory name for a clone`) ||
		exists(f.peerHome+"/Sources/group") {
		t.Fatal("a hidden subgroup segment is refused there, nothing made", hidden)
	}
	gitRepo(t, f.base+"/home/Sources/example-user/example-repo", exampleOrigin)
	gitRepo(t, f.base+"/home/Sources/fork/example-repo", exampleOrigin)
	several := f.lane([]string{"clone", "github.com/example-user/example-repo", "--machine", "box2"}, sealed()...)
	if several.code != 1 || !strings.Contains(several.stderr, "2 clones of github.com/example-user/example-repo here") {
		t.Fatal("several clones here are named, not taken for none", several)
	}
	cloned := f.lane([]string{"clone", exampleOrigin, "--machine", "box2", "--json"}, sealed()...)
	destination := f.peerHome + "/Sources/example-user/example-repo"
	report := jsonvalue.DecodeObject(strings.TrimSpace(cloned.stdout))
	if cloned.code != 1 || report == nil || report.Value("failed") != "git lfs pull (is git-lfs installed there?)" ||
		report.Value("created") != true || report.Value("path") != destination || !exists(destination+"/README") {
		t.Fatal("a failed LFS pull keeps the clone and says so", cloned)
	}
}

// inProcessClone sets up a clone run here, in this process: a sources root of its own, a git that logs its calls and,
// for a clone, makes the destination's .git; a stop's await ends the clone's goroutine. The stop state is restored
// after.
func inProcessClone(t *testing.T) (sources, calls string) {
	t.Helper()
	base := t.TempDir()
	sources, calls = base+"/src", base+"/git.log"
	os.MkdirAll(base+"/bin", 0o755)
	writeScript(t, base+"/bin/git", "#!/bin/sh\necho \"$*\" >> \""+calls+"\"\n"+
		"if [ \"$1\" = clone ]; then for last; do :; done; mkdir -p \"$last/.git\"; exit 0; fi\nexit 1\n")
	t.Setenv("PATH", gokit.SystemPath(base+"/bin"))
	t.Setenv("SOURCES_ROOT", sources)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	savedAwait, savedStage := awaitStop, cloneStage
	t.Cleanup(func() {
		awaitStop, cloneStage = savedAwait, savedStage
		stopMu.Lock()
		Stopping, AtStop = false, nil
		stopMu.Unlock()
		cloneRun.Lock()
		cloneRun.stopped, cloneRun.pid = false, 0
		cloneRun.Unlock()
	})
	awaitStop = runtime.Goexit
	return sources, calls
}

// runClone runs cloneHere of example-repo on a goroutine of its own: whether it returned (a stop's await ends the
// goroutine instead).
func runClone() bool {
	returned := make(chan bool, 1)
	go func() {
		defer func() {
			select {
			case returned <- false:
			default:
			}
		}()
		cloneHere(CloneArgs{Origin: exampleOrigin, TimeoutMin: 1})
		returned <- true
	}()
	return <-returned
}

func TestAStoppingCloneMakesNothingThere(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcessClone)")
	sources, calls := inProcessClone(t)
	stopMu.Lock()
	Stopping = true // the stop handler owns the process from now on
	stopMu.Unlock()
	if runClone() {
		t.Error("the clone went on after a stop")
	}
	if exists(sources) || fileText(calls) != "" {
		t.Errorf("a stopping clone made something (%v) or ran git: %q", exists(sources), fileText(calls))
	}
}

func TestAStopBetweenTheCloneAndItsKeepLeavesTheDirectoryToTheStop(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcessClone)")
	sources, calls := inProcessClone(t)
	cloneStage = func(stage string) {
		if stage == "cloned" { // the stop lands now: its handler runs the clone's cleanup
			stopMu.Lock()
			Stopping = true
			stopMu.Unlock()
			runAtStop()
		}
	}
	if runClone() {
		t.Error("the clone went on after a stop removed it")
	}
	if exists(sources + "/example-user/example-repo") {
		t.Error("the stop left the clone it removed")
	}
	if lines := strings.Split(strings.TrimSpace(fileText(calls)), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "clone ") {
		t.Errorf("git ran on the removed clone: %q", lines)
	}
}

func TestRunAtStopWaitsForAMainFlowHoldingTheStopLock(t *testing.T) {
	ran, done := make(chan struct{}), make(chan struct{})
	stopMu.Lock()
	AtStop = []func(){func() { close(ran) }}
	go func() {
		runAtStop()
		close(done)
	}()
	select {
	case <-ran:
		stopMu.Unlock()
		t.Fatal("a cleanup ran while the main flow held the stop lock (adding it)")
	case <-time.After(300 * time.Millisecond):
	}
	stopMu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("runAtStop never ran the cleanup")
	}
	if len(AtStop) != 0 {
		t.Error("a cleanup stayed in AtStop", len(AtStop))
	}
}
