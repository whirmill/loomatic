package clones

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/clones/clonestest"
	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestNormalizeMatchesEveryFormOfOneGitHubOrGitLabURL(t *testing.T) {
	for _, url := range []string{
		"git@github.com:example-user/example-repo.git",
		"https://github.com/example-user/example-repo",
		"https://github.com/example-user/example-repo.git",
		"https://GitHub.com/Example-User/Example-Repo.git/",
		"ssh://git@github.com/example-user/example-repo.git",
		"ssh://git@github.com:22/example-user/example-repo",
		"git://github.com/example-user/example-repo.git",
		"https://token@github.com/example-user/example-repo.git",
		"github.com:example-user/example-repo.git",
		"github.com/example-user/example-repo",
		"  git@github.com:example-user/example-repo.git\n",
	} {
		if got := Normalize(url); got != "github.com/example-user/example-repo" {
			t.Errorf("%q: %q", url, got)
		}
	}
	if got := Normalize("git@gitlab.com:group/sub/project.git"); got != "gitlab.com/group/sub/project" {
		t.Error(got)
	}
	for _, url := range []string{"", "/srv/repo.git", "./repo", "../repo", "~/repo", "file:///srv/repo.git",
		"https://github.com/a/../b", "not a url", "git@host:a/./b", "host/./b", "https://github.com/./b"} {
		if got := Normalize(url); got != "" {
			t.Errorf("%q is local or no URL: %q", url, got)
		}
	}
	if Host("github.com/a/b") != "github.com" {
		t.Error(Host("github.com/a/b"))
	}
}

func TestCloneURLIsANetworkURLNotThePathOrTheBareForm(t *testing.T) {
	for _, url := range []string{"git@github.com:a/b.git", "https://github.com/a/b", "ssh://git@host:22/a/b",
		"github.com:a/b"} {
		if !CloneURL(url) {
			t.Errorf("%q is a clone URL", url)
		}
	}
	for _, url := range []string{"github.com/a/b", "/srv/a/b", "file:///srv/a/b.git", "./a", "https://github.com"} {
		if CloneURL(url) {
			t.Errorf("%q is no clone URL", url)
		}
	}
}

func TestHasCredentials(t *testing.T) {
	for _, url := range []string{"https://token@github.com/a/b", "https://user:secret@github.com/a/b.git",
		"HTTP://x@host/a/b", "ssh://git:secret@github.com/a/b"} {
		if !HasCredentials(url) {
			t.Errorf("%q carries credentials", url)
		}
	}
	for _, url := range []string{"git@github.com:a/b.git", "ssh://git@github.com/a/b", "https://github.com/a/b",
		"github.com/a/b", "/srv/a@b"} {
		if HasCredentials(url) {
			t.Errorf("%q carries none", url)
		}
	}
	if ForgeRemote(Remote{"upstream", "https://token@github.com/u/b.git"}, "github.com/a/b") {
		t.Error("a remote with credentials travels")
	}
}

func TestSourcesRoot(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"HOME": "/h"}, "/h/Sources"},
		{map[string]string{"HOME": "/h", "SOURCES_ROOT": ""}, "/h/Sources"},
		{map[string]string{"HOME": "/h", "SOURCES_ROOT": "/src/"}, "/src"},
		{map[string]string{"HOME": "/h", "SOURCES_ROOT": "~/code"}, "/h/code"},
	} {
		if got, err := SourcesRoot(env(tc.env)); err != nil || got != tc.want {
			t.Errorf("%v: %q %v", tc.env, got, err)
		}
	}
	for _, values := range []map[string]string{{"SOURCES_ROOT": "code", "HOME": "/h"}, {}, {"SOURCES_ROOT": "~/x"}} {
		if got, err := SourcesRoot(env(values)); err == nil {
			t.Errorf("%v: %q", values, got)
		}
	}
}

func git(t *testing.T, args ...string) {
	t.Helper()
	command := exec.Command("git", args...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func repo(t *testing.T, path string, remotes ...string) string {
	t.Helper()
	os.MkdirAll(path, 0o755)
	git(t, "init", "-q", path)
	for index := 0; index+1 < len(remotes); index += 2 {
		git(t, "-C", path, "remote", "add", remotes[index], remotes[index+1])
	}
	return path
}

func TestLocateFindsPrimaryCheckoutsByOriginNeverByName(t *testing.T) {
	root := filepath.Join(gokit.Home(t), "Sources")
	if found, err := Locate(root, "github.com/example-user/example-repo"); err != nil || found != nil {
		t.Fatal("a missing root has no clone", found, err)
	}
	match := repo(t, root+"/someone/renamed", "origin", "https://GitHub.com/Example-User/example-repo")
	second := repo(t, root+"/fork-owner/example-repo-copy", "origin", "git@github.com:example-user/example-repo.git")
	repo(t, root+"/example-user/example-repo", "origin", "git@github.com:example-user/other-repo.git") // the name lies
	repo(t, root+"/example-user/no-origin")
	repo(t, root+"/example-user/upstream-only", "upstream", "git@github.com:example-user/example-repo.git")
	repo(t, root+"/.hidden/example-repo", "origin", "git@github.com:example-user/example-repo.git")
	repo(t, root+"/deep/a/b", "origin", "git@github.com:example-user/example-repo.git")
	// a linked worktree of the match sits beside it: its .git is a file, so it is no clone
	git(t, "-C", match, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "one")
	git(t, "-C", match, "worktree", "add", "-q", root+"/someone/renamed.feat-x")
	os.WriteFile(root+"/someone/loose-file", nil, 0o644)
	if err := os.Symlink(match, root+"/someone/link-to-match"); err != nil {
		t.Fatal(err)
	}
	found, err := Locate(root, "github.com/example-user/example-repo")
	if err != nil || !slices.Equal(found, []string{second, match}) {
		t.Fatalf("%q %v", found, err)
	}
	if _, err := Locate(root, "git@github.com:example-user/example-repo.git"); err == nil {
		t.Fatal("an origin that is not normalized is refused")
	}
}

func TestLocateNeverSaysNoneForAnUnreadableRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := filepath.Join(gokit.Home(t), "Sources")
	repo(t, root+"/a/b", "origin", "git@github.com:a/b.git")
	os.Chmod(root+"/a", 0o000)
	defer os.Chmod(root+"/a", 0o755)
	if found, err := Locate(root, "github.com/a/b"); err == nil {
		t.Fatal("an unreadable owner directory reads as none", found)
	}
}

func TestDestinationIsRootOwnerRepo(t *testing.T) {
	if got, err := Destination("/src", "github.com/example-user/example-repo"); err != nil ||
		got != "/src/example-user/example-repo" {
		t.Fatal(got, err)
	}
	for _, origin := range []string{"gitlab.com/group/sub/project", "github.com/a/.hidden", "github.com/a",
		"git@github.com:a/b.git"} {
		if got, err := Destination("/src", origin); err == nil {
			t.Errorf("%q: %q", origin, got)
		}
	}
	if _, err := Destination("/src", "gitlab.com/group/sub/project"); !strings.Contains(fmtErr(err), "nested deeper") {
		t.Error(err)
	}
}

// A Go caller's unnormalized origin is never printed with its credentials.
func TestLocateAndDestinationNeverPrintCredentials(t *testing.T) {
	refused := "https://user:s3cret@github.com/a/b.git"
	_, located := Locate(t.TempDir(), refused)
	_, placed := Destination("/src", refused)
	for name, err := range map[string]error{"Locate": located, "Destination": placed} {
		if !strings.Contains(fmtErr(err), "<redacted>@github.com") || strings.Contains(fmtErr(err), "s3cret") {
			t.Errorf("%s: refused=%v, redacted=%v, leaked=%v", name, err != nil, strings.Contains(fmtErr(err), "<redacted>"),
				strings.Contains(fmtErr(err), "s3cret"))
		}
	}
}

func fmtErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestRemotesAndTheForgeRemotesACloneCopies(t *testing.T) {
	checkout := repo(t, filepath.Join(gokit.Home(t), "checkout"),
		"origin", "git@github.com:example-user/example-repo.git",
		"upstream", "https://github.com/upstream-org/example-repo.git",
		"box2", "ssh://me@box2/home/me/Sources/example-user/example-repo",
		"backup", "/Volumes/Backup/example-repo.git",
		"mirror", "file:///srv/example-repo.git",
		"gitlab", "git@gitlab.com:example-user/example-repo.git")
	remotes, err := Remotes(checkout)
	if err != nil || len(remotes) != 6 || remotes[0] != (Remote{"origin", "git@github.com:example-user/example-repo.git"}) ||
		remotes[2].Name != "box2" {
		t.Fatalf("%+v %v", remotes, err)
	}
	var kept []string
	for _, remote := range remotes {
		if ForgeRemote(remote, "github.com/example-user/example-repo") {
			kept = append(kept, remote.Name)
		}
	}
	if !slices.Equal(kept, []string{"upstream"}) {
		t.Fatal(kept)
	}
	for _, name := range []string{"-x", "a b", "x.lock", "a..b", ""} {
		if ForgeRemote(Remote{name, "https://github.com/a/b"}, "github.com/a/b") {
			t.Errorf("%q is no remote name a clone recreates", name)
		}
	}
	if none, err := Remotes(repo(t, filepath.Join(gokit.Home(t), "bare-checkout"))); err != nil || none != nil {
		t.Fatal(none, err)
	}
}

func TestOnlyNetworkSchemesAreOriginsAndCloneURLs(t *testing.T) {
	for _, url := range []string{"FILE://github.com/example-user/example-repo", "File:///srv/repo.git",
		"FILE:github.com/a/b", "ext://github.com/example-user/example-repo", "fd://github.com/example-user/example-repo",
		"hg://github.com/example-user/example-repo", "ext::sh -c touch% /tmp/pwned", "ftp://github.com/a/b"} {
		if got := Normalize(url); got != "" {
			t.Errorf("%q is no network remote: %q", url, got)
		}
		if CloneURL(url) || ForgeRemote(Remote{"upstream", url}, "github.com/example-user/example-repo") {
			t.Errorf("%q is no clone URL", url)
		}
	}
	for _, url := range []string{"http://github.com/a/b", "git+ssh://git@github.com/a/b", "ssh+git://github.com/a/b"} {
		if !CloneURL(url) {
			t.Errorf("%q is a clone URL", url)
		}
	}
	if got := Normalize("HTTPS://github.com/a/b"); got != "github.com/a/b" {
		t.Error("a scheme matches without regard to case", got)
	}
	if CloneURL("HTTPS://github.com/a/b") {
		t.Error("HTTPS:// is a remote helper's scheme to Git, no clone URL")
	}
}

func TestAnScpLikeURLHasNoPort(t *testing.T) {
	for url, want := range map[string]string{
		"git@gitlab.com:2024/group/repo.git":        "gitlab.com/2024/group/repo",
		"git@github.com:42/repo.git":                "github.com/42/repo",
		"github.com:42/repo":                        "github.com/42/repo",
		"ssh://git@github.com:22/example-user/repo": "github.com/example-user/repo",
		"https://github.com:443/42/repo.git":        "github.com/42/repo",
	} {
		if got := Normalize(url); got != want {
			t.Errorf("%q: %q, want %q", url, got, want)
		}
	}
	if Normalize("git@gitlab.com:2024/group/repo.git") == Normalize("https://gitlab.com/group/repo.git") {
		t.Error("group 2024's repository is not group's")
	}
	if !CloneURL("git@github.com:42/repo.git") {
		t.Error("an scp-like URL with a numeric owner is a clone URL")
	}
}

func TestAHostOrUserNeverStartsWithADash(t *testing.T) {
	for _, url := range []string{"-x/owner/repo", "-oProxyCommand=id@github.com:owner/repo.git",
		"ssh://-oProxyCommand=id@github.com/owner/repo", "-oProxyCommand=id:owner/repo",
		"https://-token@github.com/owner/repo", "git@-host:owner/repo"} {
		if got := Normalize(url); got != "" {
			t.Errorf("%q: %q", url, got)
		}
		if CloneURL(url) || ForgeRemote(Remote{"upstream", url}, "github.com/owner/repo") {
			t.Errorf("%q passes as a clone URL", url)
		}
	}
	if _, err := Locate(t.TempDir(), "-x/owner/repo"); err == nil {
		t.Error("an origin whose host starts with - is no normalized origin")
	}
}

func TestRedactDropsCredentialsOnly(t *testing.T) {
	for url, want := range map[string]string{
		"https://ghp_s3cret@github.com/a/b.git":   "https://<redacted>@github.com/a/b.git",
		"https://user:s3cret@github.com/a/b":      "https://<redacted>@github.com/a/b",
		"https://user:p@ss@s3cret@github.com/a/b": "https://<redacted>@github.com/a/b",
		"ssh://git:s3cret@github.com/a/b":         "ssh://<redacted>@github.com/a/b",
		" HTTP://tok-s3cret@host/a/b\n":           "HTTP://<redacted>@host/a/b",
		"user:s3cret@github.com:a/b.git":          "<redacted>@github.com:a/b.git",
		"https://user:s3cret@github.com":          "https://<redacted>@github.com",
		"git@github.com:a/b.git":                  "git@github.com:a/b.git",
		"ssh://git@github.com/a/b":                "ssh://git@github.com/a/b",
		"https://github.com/a/b":                  "https://github.com/a/b",
		"/srv/a@b:c":                              "/srv/a@b:c",
	} {
		if got := Redact(url); got != want || strings.Contains(got, "s3cret") {
			t.Errorf("%q: %q, want %q", url, got, want)
		}
	}
}

func TestOnlyTheCheckoutsOwnConfigurationAndARealGitDirectoryCount(t *testing.T) {
	home := gokit.Home(t)
	global := filepath.Join(home, "global.gitconfig")
	os.WriteFile(global, []byte("[remote \"ghost\"]\n\turl = https://github.com/a/ghost.git\n"+
		"[remote \"origin\"]\n\turl = https://github.com/a/global-origin.git\n"), 0o644)
	bare := repo(t, filepath.Join(home, "no-remotes"))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if remotes, err := Remotes(bare); err != nil || remotes != nil {
		t.Errorf("a global remote is no remote of the checkout: %+v %v", remotes, err)
	}
	if url := OriginURL(bare); url != "" {
		t.Errorf("a global remote.origin.url is no origin of the checkout: %q", url)
	}
	linked := filepath.Join(home, "linked")
	os.MkdirAll(linked, 0o755)
	if err := os.Symlink(filepath.Join(bare, ".git"), filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	if IsPrimary(linked) || !IsPrimary(bare) {
		t.Error("a .git symbolic link is no primary checkout")
	}
}

// The one table lane, forge-task and Engram each run through their own entry point (#428).
func TestNormalizePinsTheSharedOriginTable(t *testing.T) {
	for _, entry := range clonestest.Origins {
		if got := Normalize(entry[0]); got != entry[1] {
			t.Errorf("Normalize(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}
