package dotfiles

// The port of test_zsh_plugin_permissions.py (#312): the zsh plugin directories' permissions under umask 002 (#54):
// antidote (#256), the pinned checkout ~/.antidote or mise's install behind ~/.local/share/antidote (#262). The
// installs are the Go installer's, run under umask 002 with no network (noNetwork: a closed local proxy, git limited to
// local repositories), and download nothing.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	groupOtherWrite = 0o022
	antidoteCommit  = "db7fc72fe4def06248893584f43857c0858a7a3e" // v2.4.0 (docs/bootstrap.md, antidote)
)

// bundleHome is where antidote clones its bundles by default (antidote home), on this platform.
func bundleHome(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library/Caches/antidote")
	}
	return filepath.Join(home, ".cache/antidote")
}

func makeDir(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// makeAntidote is ~/.antidote checked out at its pin (antidote.zsh, functions/ and the detached HEAD) with mode on its
// directories.
func makeAntidote(t *testing.T, home string, mode os.FileMode) string {
	antidote := makeDir(t, filepath.Join(home, ".antidote"), mode)
	writeFile(t, filepath.Join(antidote, "antidote.zsh"), "# fixture\n", 0o644)
	makeDir(t, filepath.Join(antidote, "functions"), mode)
	makeDir(t, filepath.Join(antidote, ".git"), mode)
	writeFile(t, filepath.Join(antidote, ".git/HEAD"), antidoteCommit+"\n", 0o644)
	return antidote
}

// miseAntidote is mise's install of antidote 2.4.0 under the home's mise data directory, linked at
// ~/.local/share/antidote as the installer links it (#262).
func miseAntidote(t *testing.T, home string, mode os.FileMode) string {
	install := makeDir(t, filepath.Join(home, ".local/share/mise/installs/http-antidote/2.4.0"), mode)
	writeFile(t, filepath.Join(install, "antidote.zsh"), "# fixture\n", 0o644)
	writeFile(t, filepath.Join(makeDir(t, filepath.Join(install, "functions"), mode), "antidote"), "# fixture\n", 0o644)
	if err := os.Symlink(install, filepath.Join(home, ".local/share/antidote")); err != nil {
		t.Fatal(err)
	}
	return install
}

func modeOf(t *testing.T, path string) os.FileMode {
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// realDirectoriesUnder is root and every non-symlink directory beneath it (never traversing symlinks).
func realDirectoriesUnder(t *testing.T, root string) []string {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil
	}
	var found []string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			found = append(found, path)
		}
		return err
	})
	return found
}

func assertHardened(t *testing.T, path string) {
	t.Helper()
	mode := modeOf(t, path)
	if mode&groupOtherWrite != 0 {
		t.Errorf("%s is still group/other writable (mode %o)", path, mode)
	}
	if info, err := os.Lstat(path); err == nil && info.IsDir() && mode&0o700 != 0o700 {
		t.Errorf("%s lost owner rwx bits (mode %o)", path, mode)
	}
}

// zshSync is the zsh component's install under umask 002: configuration only, or explicit (on the full profile its
// package step installs antidote with mise: only a dry run here, never the host's mise); accessOnly as
// `install --profile access-only` runs it.
func zshSync(t *testing.T, home string, dryRun, explicit, accessOnly bool) string {
	t.Helper()
	if explicit && !dryRun && !accessOnly {
		t.Fatal("an explicit full install would run the host's mise")
	}
	args := []string{"install", "--yes", "--components", "zsh", "--home", home}
	if accessOnly || !explicit {
		args = append(args, "--skip-dependency-install")
	}
	if accessOnly {
		args = append(args, "--profile", "access-only")
	}
	if dryRun {
		args = append(args, "--dry-run")
	}
	done := runSyncUmask(t, home, "002", args...)
	if done.code != 0 {
		t.Fatalf("install %v: exit %d: %s%s", args, done.code, done.stdout, done.stderr)
	}
	if strings.Contains(done.stdout, "Downloading") {
		t.Fatalf("install %v downloaded: %s", args, done.stdout)
	}
	return done.stdout + done.stderr
}

func compaudit(t *testing.T, directories ...string) result {
	return runDetached(t, "", os.Environ(), "", append([]string{zshPath(t), "-fc", `autoload -Uz compaudit; compaudit "$@"`, "_"}, directories...)...)
}

func TestExistingAntidoteAndBundleTreesRemoveGroupAndOtherWriteUnderUmask002(t *testing.T) {
	home := makeDir(t, filepath.Join(tempRoot(t), "home"), 0o755)
	antidote := makeAntidote(t, home, 0o775)
	cacheParent := makeDir(t, filepath.Dir(bundleHome(home)), 0o775)
	bundles := makeDir(t, bundleHome(home), 0o775)
	github := makeDir(t, filepath.Join(bundles, "github.com"), 0o775)
	completionsSrc := makeDir(t, filepath.Join(makeDir(t, filepath.Join(makeDir(t, filepath.Join(github, "zsh-users"), 0o775), "zsh-completions"), 0o775), "src"), 0o777)
	writeFile(t, filepath.Join(completionsSrc, "_example"), "#compdef example\n", 0o644)
	omzGit := makeDir(t, filepath.Join(github, "ohmyzsh/ohmyzsh/plugins/git"), 0o770)
	for _, parent := range []string{"ohmyzsh", "ohmyzsh/ohmyzsh", "ohmyzsh/ohmyzsh/plugins"} {
		makeDir(t, filepath.Join(github, parent), 0o775)
	}
	privateCache := makeDir(t, filepath.Join(bundles, "private-cache"), 0o700)
	unrelated := makeDir(t, filepath.Join(home, "unrelated-dir"), 0o775)
	// The installer never fetches antidote (a manual step, as antigen was, #171 8f).
	output := zshSync(t, home, false, false, false)
	if strings.Contains(output, "Downloading") {
		t.Errorf("the sync downloaded: %s", output)
	}
	dirs := append(realDirectoriesUnder(t, antidote), realDirectoriesUnder(t, bundles)...)
	for _, directory := range []string{antidote, filepath.Join(antidote, "functions"), bundles, completionsSrc, omzGit, privateCache} {
		if !slices.Contains(dirs, directory) {
			t.Errorf("%s is not walked", directory)
		}
	}
	for _, directory := range dirs {
		assertHardened(t, directory)
	}
	if readFile(t, filepath.Join(antidote, "antidote.zsh")) != "# fixture\n" || readFile(t, filepath.Join(completionsSrc, "_example")) != "#compdef example\n" {
		t.Error("a file changed")
	}
	if modeOf(t, unrelated) != 0o775 {
		t.Error("an unrelated directory in HOME was modified")
	}
	// antidote's home is no fpath entry: compaudit never checks its parent, so the sync leaves it.
	if modeOf(t, cacheParent) != 0o775 {
		t.Error("the bundle home's parent was modified")
	}
}

func TestManagedZshFpathDirectoriesUnderHomeAreHardenedAndAbsentOnesNotCreated(t *testing.T) {
	home := makeDir(t, filepath.Join(tempRoot(t), "home"), 0o755)
	makeAntidote(t, home, 0o755)
	makeDir(t, filepath.Join(home, ".docker"), 0o755)
	docker := makeDir(t, filepath.Join(home, ".docker/completions"), 0o775)
	nested := makeDir(t, filepath.Join(docker, "extra"), 0o777)
	writeFile(t, filepath.Join(docker, "_docker"), "#compdef docker\n", 0o644)
	zshSync(t, home, false, false, false)
	assertHardened(t, docker)
	assertHardened(t, nested)
	if readFile(t, filepath.Join(docker, "_docker")) != "#compdef docker\n" {
		t.Error("_docker changed")
	}
	home = makeDir(t, filepath.Join(tempRoot(t), "home"), 0o755)
	makeAntidote(t, home, 0o755)
	zshSync(t, home, false, false, false)
	if exists(filepath.Join(home, ".docker")) || exists(bundleHome(home)) {
		t.Error("the zsh sync created an absent ~/.docker or antidote home")
	}
}

func TestDryRunChangesNothingBeforeRealSyncHardensPermissions(t *testing.T) {
	root := tempRoot(t)
	home := makeDir(t, filepath.Join(root, "home-existing"), 0o755)
	antidote := makeAntidote(t, home, 0o775)
	bundles := makeDir(t, bundleHome(home), 0o775)
	bundleSrc := makeDir(t, filepath.Join(bundles, "github.com/zsh-users/zsh-completions/src"), 0o777)
	makeDir(t, filepath.Join(home, ".docker"), 0o755)
	docker := makeDir(t, filepath.Join(home, ".docker/completions"), 0o775)
	zshSync(t, home, true, false, false)
	if modeOf(t, antidote) != 0o775 || modeOf(t, bundles) != 0o775 || modeOf(t, bundleSrc) != 0o777 || modeOf(t, docker) != 0o775 {
		t.Error("the dry run modified permissions")
	}
	zshSync(t, home, false, false, false)
	for _, directory := range append(append(realDirectoriesUnder(t, antidote), realDirectoriesUnder(t, bundles)...), docker) {
		assertHardened(t, directory)
	}
	// A fresh home without antidote: neither a dry run nor a real explicit one creates ~/.antidote.
	fresh := makeDir(t, filepath.Join(root, "home-fresh"), 0o755)
	for _, check := range [][2]bool{{true, false}, {true, true}, {false, true}} {
		zshSync(t, fresh, check[0], true, check[1])
		if exists(filepath.Join(fresh, ".antidote")) {
			t.Errorf("dry run %v, access-only %v: created ~/.antidote", check[0], check[1])
		}
		if _, err := os.Lstat(filepath.Join(fresh, ".local/share/antidote")); err == nil {
			t.Errorf("dry run %v, access-only %v: linked it", check[0], check[1])
		}
	}
}

func TestEverySyncReportsAMissingAntidoteAndFetchesNothing(t *testing.T) {
	// On access-only antidote is a manual prerequisite: neither the configuration-only sync nor an explicit install
	// fetches it; a missing one is named, once, with the documented command, and the zsh trees are still hardened.
	for _, explicit := range []bool{false, true} {
		home := makeDir(t, filepath.Join(tempRoot(t), "home"), 0o755)
		makeDir(t, filepath.Join(home, ".docker"), 0o755)
		docker := makeDir(t, filepath.Join(home, ".docker/completions"), 0o775)
		output := zshSync(t, home, false, explicit, true)
		if exists(filepath.Join(home, ".antidote")) {
			t.Error("~/.antidote was made")
		}
		var named []string
		for _, line := range strings.Split(output, "\n") {
			if strings.Contains(line, "antidote (~/.antidote) is missing") {
				named = append(named, line)
			}
		}
		if len(named) != 1 || !strings.HasPrefix(named[0], "[bootstrap] Manual step: ") ||
			!strings.Contains(named[0], "https://github.com/mattmc3/antidote.git "+antidoteCommit+" && ") ||
			!strings.Contains(named[0], "checkout -q --detach "+antidoteCommit) || strings.Contains(output, "Downloading") {
			t.Errorf("explicit %v: %q: %s", explicit, named, output)
		}
		assertHardened(t, docker)
	}
}

func TestMisesAntidoteBehindItsLinkIsHardenedAndSatisfiesCompaudit(t *testing.T) {
	// #262: the sync hardens the install ~/.local/share/antidote points to (inside the home, under mise's installs)
	// and every directory beneath it; nothing above it, and no other link's target.
	_, zshErr := exec.LookPath("zsh")
	root := tempRoot(t)
	home := makeDir(t, filepath.Join(root, "home"), 0o755)
	install := miseAntidote(t, home, 0o775)
	makeDir(t, filepath.Join(install, "functions"), 0o777) // compaudit lets group write pass under a user private group
	versions := makeDir(t, filepath.Dir(install), 0o775)
	if zshErr == nil && compaudit(t, filepath.Join(install, "functions")).code == 0 {
		t.Error("the fixture is not flagged")
	}
	output := zshSync(t, home, true, false, false)
	if modeOf(t, install) != 0o775 || !strings.Contains(output, "Would remove group/other write from 2 zsh completion directories") {
		t.Errorf("the dry run: mode %o: %s", modeOf(t, install), output)
	}
	output = zshSync(t, home, false, false, false)
	for _, directory := range realDirectoriesUnder(t, install) {
		assertHardened(t, directory)
	}
	if modeOf(t, versions) != 0o775 || strings.Contains(output, "antidote (~/") {
		t.Errorf("above the install, or a report: %s", output)
	}
	if zshErr == nil {
		if after := compaudit(t, filepath.Join(install, "functions")); after.code != 0 || strings.TrimSpace(after.stdout) != "" {
			t.Errorf("compaudit: %d %s%s", after.code, after.stdout, after.stderr)
		}
	}
	// A link outside mise's installs, or to a directory outside the home, is not followed.
	link := filepath.Join(home, ".local/share/antidote")
	for name, target := range map[string]string{"outside mise's installs": makeDir(t, filepath.Join(home, "my-antidote"), 0o775),
		"outside the home": makeDir(t, filepath.Join(root, "outside-antidote"), 0o775)} {
		writeFile(t, filepath.Join(target, "antidote.zsh"), "# fixture\n", 0o644)
		functions := makeDir(t, filepath.Join(target, "functions"), 0o775)
		_ = os.Remove(link)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		output := zshSync(t, home, false, false, false)
		if modeOf(t, target) != 0o775 || modeOf(t, functions) != 0o775 ||
			!strings.Contains(output, "antidote (~/.local/share/antidote) does not point to mise's antidote 2.4.0") {
			t.Errorf("%s: %s", name, output)
		}
	}
}

func TestALinkToMisesInstallsOrAToolsDirectoryHardensNoOtherTool(t *testing.T) {
	// #262 review: only the pinned version's directory (<installs>/<tool>/2.4.0) is followed.
	home := makeDir(t, filepath.Join(tempRoot(t), "home"), 0o755)
	installs := makeDir(t, filepath.Join(home, ".local/share/mise/installs"), 0o775)
	other := makeDir(t, filepath.Join(makeDir(t, filepath.Join(installs, "other-tool"), 0o775), "1.0"), 0o775)
	install := miseAntidote(t, home, 0o775)
	makeDir(t, filepath.Dir(install), 0o775)
	link := filepath.Join(home, ".local/share/antidote")
	for _, check := range []struct{ name, target string }{
		{"the installs themselves", installs}, {"a tool's directory", filepath.Dir(install)},
		{"a directory named for the version", makeDir(t, filepath.Join(installs, "2.4.0"), 0o775)},
		{"deeper than a version", makeDir(t, filepath.Join(install, "2.4.0"), 0o775)},
	} {
		writeFile(t, filepath.Join(check.target, "antidote.zsh"), "# fixture\n", 0o644)
		_ = os.Remove(link)
		if err := os.Symlink(check.target, link); err != nil {
			t.Fatal(err)
		}
		output := zshSync(t, home, false, false, false)
		for _, path := range []string{installs, other, filepath.Dir(other), install, check.target} {
			if modeOf(t, path) != 0o775 {
				t.Errorf("%s: %s hardened", check.name, path)
			}
		}
		if !strings.Contains(output, "antidote (~/.local/share/antidote) does not point to mise's antidote 2.4.0") {
			t.Errorf("%s: %s", check.name, output)
		}
	}
}

func symlink(t *testing.T, target, path string) string {
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	return path
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func TestSyncNeverTouchesDirectoriesOutsideHomeIncludingSymlinks(t *testing.T) {
	root := tempRoot(t)
	// Symlinks inside the antidote home and at ~/.docker/completions pointing outside HOME.
	outsideBundle := makeDir(t, filepath.Join(root, "outside-bundle"), 0o775)
	outsideNested := makeDir(t, filepath.Join(outsideBundle, "nested"), 0o777)
	outsideDocker := makeDir(t, filepath.Join(root, "outside-docker"), 0o775)
	sibling := makeDir(t, filepath.Join(root, "sibling-outside"), 0o775)
	home := makeDir(t, filepath.Join(root, "home"), 0o755)
	antidote := makeAntidote(t, home, 0o775)
	bundles := makeDir(t, bundleHome(home), 0o775)
	inHome := makeDir(t, filepath.Join(bundles, "in-home-bundle"), 0o775)
	bundleLink := symlink(t, outsideBundle, filepath.Join(bundles, "external-bundle"))
	brokenLink := symlink(t, filepath.Join(root, "does-not-exist"), filepath.Join(bundles, "broken-link"))
	makeDir(t, filepath.Join(home, ".docker"), 0o755)
	dockerLink := symlink(t, outsideDocker, filepath.Join(home, ".docker/completions"))
	zshSync(t, home, false, false, false)
	for _, directory := range []string{antidote, bundles, inHome} {
		assertHardened(t, directory)
	}
	if !isSymlink(bundleLink) || !isSymlink(brokenLink) || !isSymlink(dockerLink) {
		t.Error("a link was replaced")
	}
	if modeOf(t, outsideBundle) != 0o775 || modeOf(t, outsideNested) != 0o777 || modeOf(t, outsideDocker) != 0o775 || modeOf(t, sibling) != 0o775 {
		t.Error("the sync followed a link outside HOME")
	}
	// ~/.antidote and the antidote home are symlinks pointing outside HOME.
	outsideAntidote := makeDir(t, filepath.Join(root, "outside-antidote"), 0o775)
	writeFile(t, filepath.Join(outsideAntidote, "antidote.zsh"), "# outside\n", 0o644)
	outsideFunctions := makeDir(t, filepath.Join(outsideAntidote, "functions"), 0o775)
	outsideBundles := makeDir(t, filepath.Join(root, "outside-bundles"), 0o775)
	outsidePackage := makeDir(t, filepath.Join(outsideBundles, "github.com/pkg"), 0o775)
	makeDir(t, filepath.Join(outsideBundles, "github.com"), 0o775)
	linked := makeDir(t, filepath.Join(root, "home-linked-antidote"), 0o755)
	antidoteLink := symlink(t, outsideAntidote, filepath.Join(linked, ".antidote"))
	makeDir(t, filepath.Dir(bundleHome(linked)), 0o755)
	bundlesLink := symlink(t, outsideBundles, bundleHome(linked))
	makeDir(t, filepath.Join(linked, ".docker"), 0o755)
	realDocker := makeDir(t, filepath.Join(linked, ".docker/completions"), 0o775)
	zshSync(t, linked, false, false, false)
	assertHardened(t, realDocker)
	if !isSymlink(antidoteLink) || !isSymlink(bundlesLink) {
		t.Error("a link was replaced")
	}
	for _, path := range []string{outsideAntidote, outsideFunctions, outsideBundles, outsidePackage} {
		if modeOf(t, path) != 0o775 {
			t.Errorf("the sync followed a link to %s", path)
		}
	}
}

func TestCLIInstallUnderUmask002HardensTreeAndSatisfiesCompaudit(t *testing.T) {
	_, zshErr := exec.LookPath("zsh")
	root := tempRoot(t)
	outside := makeDir(t, filepath.Join(root, "outside"), 0o775)
	home := makeDir(t, filepath.Join(root, "home"), 0o755)
	antidote := makeAntidote(t, home, 0o775)
	functions := filepath.Join(antidote, "functions")
	writeFile(t, filepath.Join(functions, "antidote"), "# fixture\n", 0o644)
	bundles := makeDir(t, bundleHome(home), 0o775)
	github := makeDir(t, filepath.Join(bundles, "github.com"), 0o775)
	completionsSrc := makeDir(t, filepath.Join(github, "zsh-users/zsh-completions/src"), 0o777)
	for _, parent := range []string{"zsh-users", "zsh-users/zsh-completions"} {
		makeDir(t, filepath.Join(github, parent), 0o775)
	}
	writeFile(t, filepath.Join(completionsSrc, "_demo"), "#compdef demo\n", 0o644)
	gitPlugin := makeDir(t, filepath.Join(github, "ohmyzsh/ohmyzsh/plugins/git"), 0o775)
	for _, parent := range []string{"ohmyzsh", "ohmyzsh/ohmyzsh", "ohmyzsh/ohmyzsh/plugins"} {
		makeDir(t, filepath.Join(github, parent), 0o775)
	}
	writeFile(t, filepath.Join(gitPlugin, "_gitdemo"), "#compdef gitdemo\n", 0o644)
	symlink(t, outside, filepath.Join(bundles, "ext-link"))
	makeDir(t, filepath.Join(home, ".docker"), 0o755)
	docker := makeDir(t, filepath.Join(home, ".docker/completions"), 0o775)
	writeFile(t, filepath.Join(docker, "_docker"), "#compdef docker\n", 0o644)
	fpath := []string{functions, completionsSrc, gitPlugin, docker}
	if zshErr == nil && compaudit(t, fpath...).code == 0 {
		t.Error("the fixture should be flagged by compaudit before the zsh sync")
	}
	zshSync(t, home, true, false, false)
	if modeOf(t, antidote) != 0o775 || modeOf(t, completionsSrc) != 0o777 || modeOf(t, docker) != 0o775 {
		t.Error("--dry-run modified permissions")
	}
	zshSync(t, home, false, false, false)
	for _, directory := range append(append(realDirectoriesUnder(t, antidote), realDirectoriesUnder(t, bundles)...), docker) {
		assertHardened(t, directory)
	}
	if modeOf(t, outside) != 0o775 {
		t.Error("the install modified a link's target outside HOME")
	}
	if zshErr == nil {
		if after := compaudit(t, fpath...); after.code != 0 || strings.TrimSpace(after.stdout) != "" || strings.TrimSpace(after.stderr) != "" {
			t.Errorf("compaudit still flags: %d %s%s", after.code, after.stdout, after.stderr)
		}
	}
}

// cloningAntidote is antidote's public behavior with its real git clones: `load` makes its home in the calling shell and
// rebuilds an absent static bundle through `antidote bundle`, which clones the missing plugins in a subprocess, then
// sources it; `update` pulls the clones.
const cloningAntidote = `antidote() {
  local ahome=$HOME/antidote-home
  case $1 in
    home) typeset -g REPLY=$ahome; print -r -- $REPLY ;;
    load)
      print -r -- load >> $HOME/antidote-calls
      if [[ ! -e $HOME/.zsh_plugins.zsh ]]; then
        mkdir -p $ahome
        antidote bundle < $2 > $HOME/.zsh_plugins.zsh
      fi
      source $HOME/.zsh_plugins.zsh ;;
    bundle)
      print -r -- bundle >> $HOME/antidote-calls
      sh -c 'while read -r name; do
        [ -d "$1/github.com/$name" ] || git clone -q "https://github.com/$name" "$1/github.com/$name" || exit 1
        echo "fpath+=(\"$1/github.com/$name/src\")"
      done' sh $ahome ;;
    update) git -C $ahome/github.com/fixture/completions pull -q ;;
  esac
}
`

func TestPluginsAntidoteClonesAreNeverGroupOrOtherWritable(t *testing.T) {
	// The first interactive shell's clones and `antidote update` under a umask of 002 (and 000, which compaudit flags
	// whatever the user's group) leave nothing for compinit to ask about, without a sync; the session keeps its umask, a
	// stricter one stays stricter, and a second start clones nothing. LOOMATIC_TEST_ANTIDOTE adds the real antidote.
	need(t, "git")
	antidotes := map[string]string{"stub": ""}
	if installed := realAntidote(); installed != "" {
		antidotes["real"] = installed
	}
	for name, checkout := range antidotes {
		for _, umask := range []string{"002", "000", "077"} {
			t.Run(name+" umask "+umask, func(t *testing.T) {
				home := tempRoot(t)
				env := compinitFixture(t, home, cloningAntidote, "")
				if checkout != "" {
					if err := os.RemoveAll(filepath.Join(home, ".antidote")); err != nil { // the stub never stands in for it
						t.Fatal(err)
					}
					copyTree(t, checkout, filepath.Join(home, ".antidote"))
				}
				bundles := filepath.Join(home, "antidote-home")
				env["ANTIDOTE_HOME"] = bundles
				list := "fixture/completions\n"
				if checkout != "" {
					list = "fixture/completions path:src kind:fpath\n"
				}
				writeFile(t, filepath.Join(home, ".zsh_plugins.txt"), list, 0o644)
				// The plugin's repository, local: git maps GitHub's address to it.
				origin := filepath.Join(home, "origin/fixture/completions")
				writeFile(t, filepath.Join(origin, "src/_cloned"), "#compdef cloned\n_values word cloned-word\n", 0o644)
				gitConfig := filepath.Join(home, "gitconfig")
				writeFile(t, gitConfig, "[url \"file://"+home+"/origin/\"]\n\tinsteadOf = https://github.com/\n"+
					"[user]\n\tname = fixture\n\temail = fixture@example.invalid\n[commit]\n\tgpgsign = false\n", 0o644)
				env["GIT_CONFIG_GLOBAL"] = gitConfig
				commit := func(script string) {
					t.Helper()
					if done := runDetached(t, origin, env.list(), "", "/bin/sh", "-c", script); done.code != 0 {
						t.Fatalf("the plugin's repository: %s%s", done.stdout, done.stderr)
					}
				}
				commit("git init -q . && git add . && git commit -qm fixture")
				session := func(typed ...string) string {
					output, code := onPty(t, "/bin/sh", []string{"-c", `umask "$1"; exec "$2" -i`, "sh", umask, zshPath(t)}, env, home,
						strings.Join(append(typed, "exit"), "\n")+"\n", 40*time.Second)
					if code != 0 || strings.Contains(output, "insecure") {
						t.Errorf("the session: exit %d: %s", code, output)
					}
					return output
				}
				audit := `autoload -Uz compaudit; compaudit && print -r -- "audit:${:-clean}"`
				output := session(`print -r -- "umask:$(umask)"`, `print -r -- "comp:${_comps[cloned]}"`, audit)
				for _, want := range []string{"umask:" + umask, "comp:_cloned", "audit:clean"} {
					if !strings.Contains(output, want) {
						t.Errorf("no %q in the first session: %s", want, output)
					}
				}
				assertClones := func(when string) {
					t.Helper()
					cloned := realDirectoriesUnder(t, bundles)
					if len(cloned) < 4 {
						t.Fatalf("%s: nothing was cloned: %v", when, cloned)
					}
					for _, directory := range cloned {
						assertHardened(t, directory)
						if umask == "077" && modeOf(t, directory) != 0o700 {
							t.Errorf("%s: %s: umask 077 was loosened (mode %o)", when, directory, modeOf(t, directory))
						}
					}
				}
				assertClones("first shell")
				// A new directory upstream, which the update makes in the clone.
				writeFile(t, filepath.Join(origin, "src/updated/_updated"), "#compdef updated\n", 0o644)
				commit("git add . && git commit -qm updated")
				if output := session("antidote update --bundles", audit); !strings.Contains(output, "audit:clean") {
					t.Errorf("the audit after the update: %s", output)
				}
				assertClones("update")
				if !exists(filepath.Join(bundles, "github.com/fixture/completions/src/updated/_updated")) {
					t.Error("the update did not pull the new directory")
				}
				if checkout != "" {
					return // the stub's records below
				}
				if calls := lines(readFile(t, filepath.Join(home, "antidote-calls"))); !slices.Equal(calls, []string{"load", "bundle", "load"}) {
					t.Errorf("antidote calls %v", calls)
				}
			})
		}
	}
}

func TestZshrcSourcedAgainNeverWrapsAntidotesWrapper(t *testing.T) {
	// `source ~/.zshrc` in a running shell: an antidote.zsh sourced again is wrapped again, and an antidote that is not
	// (its list gone, or loaded from elsewhere) keeps its one wrapper, which copied onto itself would recurse forever.
	zshPath(t)
	stub := func(version string) string {
		return `antidote() {
  case $1 in
    home) typeset -g REPLY=$HOME/antidote-home; print -r -- $REPLY ;;
    mask) print -r -- "mask:` + version + `:$(umask)" ;;
  esac
}
`
	}
	const again = `source ~/.zshrc; antidote mask; print -r -- "session:$(umask)"`
	for _, check := range []struct {
		name, before string // before is typed ahead of the second source
		elsewhere    bool   // ~/.zshenv defines antidote, and no antidote.zsh is where ~/.zshrc looks
		version      string // the antidote that answers after it
	}{
		{"antidote.zsh sourced again", "mv ~/antidote-second.zsh ~/.antidote/antidote.zsh", false, "second"},
		{"the plugin list gone", "rm ~/.zsh_plugins.txt", false, "first"},
		{"antidote loaded from elsewhere", "true", true, "first"},
	} {
		t.Run(check.name, func(t *testing.T) {
			home := tempRoot(t)
			env := compinitFixture(t, home, stub("first"), "")
			writeFile(t, filepath.Join(home, "antidote-second.zsh"), stub("second"), 0o644)
			if check.elsewhere {
				if err := os.RemoveAll(filepath.Join(home, ".antidote")); err != nil {
					t.Fatal(err)
				}
				zshenv := filepath.Join(home, ".zshenv")
				writeFile(t, zshenv, readFile(t, zshenv)+stub("first"), 0o644)
			}
			// A low FUNCNEST: a recursion, which forks at each level, ends at once with zsh's error.
			output := runTtySession(t, env, home, []string{"FUNCNEST=50", "umask 002", "antidote mask", check.before, again, again})
			if strings.Contains(output, "maximum nested function level") {
				t.Errorf("the wrapper calls itself: %s", output)
			}
			var masks []string
			for _, line := range lines(strings.ReplaceAll(output, "\r", "")) {
				if strings.HasPrefix(line, "mask:") || strings.HasPrefix(line, "session:") {
					masks = append(masks, line)
				}
			}
			want := []string{"mask:first:022", "mask:" + check.version + ":022", "session:002", "mask:" + check.version + ":022", "session:002"}
			if !slices.Equal(masks, want) {
				t.Errorf("antidote answers %q, not %q: %s", masks, want, output)
			}
			if runs := compinitRuns(home); len(runs) != 3 { // each source reaches the end of ~/.zshrc
				t.Errorf("compinit runs %v", runs)
			}
		})
	}
}
