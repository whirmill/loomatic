package envfiles

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		env, template, restricted bool
	}{
		{".env", true, false, false},
		{".env.local", true, false, false},
		{"app.env", true, false, false},
		{".env.example", true, true, false},
		{".env.local.SAMPLE", true, true, false},
		{".env.template", true, true, false},
		{".env.tpl", true, true, false},
		{".env.dist", true, true, false},
		{"example.env", true, true, false},
		{".env.production", true, false, true},
		{".env.Staging", true, false, true},
		{"api.PROD.env", true, false, true},
		// Case-insensitive file systems: the selection lowercases the name before matching (review finding 3).
		{".ENV", true, false, false},
		{".Env.local", true, false, false},
		{"API.ENV", true, false, false},
		{".ENV.PROD", true, false, true},
		{".ENV.Example", true, true, false},
		{".envrc", false, false, false},
		{"env", false, false, false},
		{".environment", false, false, false},
		{"notes.txt", false, false, false},
	} {
		got := Classify(tc.name)
		if got.Env != tc.env || got.Template != tc.template || got.Restricted != tc.restricted {
			t.Errorf("Classify(%q) = %+v", tc.name, got)
		}
		if want := tc.env && !tc.template && !tc.restricted; got.Selected() != want {
			t.Errorf("Classify(%q).Selected() = %v", tc.name, got.Selected())
		}
	}
}

func TestOriginName(t *testing.T) {
	for _, tc := range []struct{ url, org, name string }{
		{"git@github.com:acme/widget.git", "acme", "widget"},
		{"https://github.com/acme/widget", "acme", "widget"},
		{"ssh://git@gitlab.example/group/sub/widget.git", "group/sub", "widget"}, // a GitLab subgroup kept whole
		{"git@gitlab.example:group/sub/widget.git", "group/sub", "widget"},
		{"/srv/git/acme/widget.git", "acme", "widget"},
		{"widget", "", ""},
		{"https://host/only", "", ""},
	} {
		if org, name := OriginName(tc.url); org != tc.org || name != tc.name {
			t.Errorf("OriginName(%q) = %q, %q", tc.url, org, name)
		}
	}
}

func TestKeysReadsNamesOnly(t *testing.T) {
	data := []byte("# comment\n\nexport A=1\r\n  B = two\nC=\"multi\nline = not a key\"\nD='x'\nbad key=1\n1X=2\nA=again\nE.F-G=3\nNOEQUALS\n")
	if got, want := Keys(data), []string{"A", "B", "C", "D", "E.F-G"}; !slices.Equal(got, want) {
		t.Fatalf("Keys = %q, want %q", got, want)
	}
	first, second := parse([]byte("A=1\n")), parse([]byte("A=1\nA=2\n"))
	if first.values["A"] == second.values["A"] {
		t.Fatal("the last assignment does not win")
	}
}

// fakeGit answers Locate's git calls from a table keyed by the arguments.
func fakeGit(answers map[string]string) Git {
	return func(dir string, args ...string) (string, int, error) {
		if out, ok := answers[strings.Join(args, " ")]; ok {
			return out, 0, nil
		}
		return "", 1, nil
	}
}

// Review finding 8: a bare repository's linked worktree and a missing primary checkout are refused by name.
func TestLocateRefusesABarePrimaryAndAMissingOne(t *testing.T) {
	base := t.TempDir()
	tree := filepath.Join(base, "tree")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{
		"rev-parse --show-toplevel": tree + "\n",
		"worktree list --porcelain": "worktree " + filepath.Join(base, "repo.git") + "\nbare\n\nworktree " + tree +
			"\nHEAD 0123\nbranch refs/heads/feat/x\n\n",
		"symbolic-ref --quiet --short HEAD": "feat/x\n",
	}
	if _, err := Locate(fakeGit(answers), tree); err == nil || !strings.Contains(err.Error(), "is bare") {
		t.Fatalf("a bare primary: %v", err)
	}
	answers["worktree list --porcelain"] = "worktree " + filepath.Join(base, "gone") + "\nHEAD 0123\nbranch " +
		"refs/heads/main\n\nworktree " + tree + "\nHEAD 0123\nbranch refs/heads/feat/x\n\n"
	if _, err := Locate(fakeGit(answers), tree); err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("a missing primary: %v", err)
	}
	// A later stanza's `bare` is not the primary's.
	if err := os.MkdirAll(filepath.Join(base, "gone"), 0o700); err != nil {
		t.Fatal(err)
	}
	answers["worktree list --porcelain"] += "worktree /elsewhere\nbare\n\n"
	if repo, err := Locate(fakeGit(answers), tree); err != nil || repo.Primary != filepath.Join(base, "gone") {
		t.Fatalf("a primary checkout: %+v %v", repo, err)
	}
}

// Review finding 7: the branch is one directory of the archive (`/` as %2F), so branch feat's x/.env and branch
// feat/x's .env never share a file; a GitLab subgroup org is one directory too.
func TestArchiveDirKeepsTheBranchAndTheOrgOneDirectory(t *testing.T) {
	home := t.TempDir()
	feat, err := ArchiveDir(home, &Repo{Org: "acme", Name: "widget", Branch: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	featX, err := ArchiveDir(home, &Repo{Org: "acme", Name: "widget", Branch: "feat/x"})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Join(feat, "x", ".env") == filepath.Join(featX, ".env") {
		t.Fatalf("branch feat's x/.env and branch feat/x's .env share %s", filepath.Join(featX, ".env"))
	}
	if want := filepath.Join(home, StateDir, Pending, "acme", "widget", "feat%2Fx"); featX != want {
		t.Fatalf("ArchiveDir = %s, want %s", featX, want)
	}
	sub, err := ArchiveDir(home, &Repo{Org: "group/sub", Name: "widget", Branch: "50%/x"})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, StateDir, Pending, "group%2Fsub", "widget", "50%25%2Fx"); sub != want {
		t.Fatalf("ArchiveDir = %s, want %s", sub, want)
	}
}

// Review finding 1: a confined read never follows a symbolic link in any component, nor escapes its directory.
func TestReadFileNeverFollowsASymlinkedParent(t *testing.T) {
	base := t.TempDir()
	outside, inside := filepath.Join(base, "outside"), filepath.Join(base, "checkout")
	for _, dir := range []string{outside, filepath.Join(inside, "apps")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, ".env"), []byte("OUTSIDE=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(inside, "apps", "web")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../checkout/apps", filepath.Join(inside, "loop")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"apps/web/.env", "loop/web/.env"} {
		if data, ok, err := ReadFile(inside, rel); ok || err != nil || data != nil {
			t.Fatalf("ReadFile(%s) through a symbolic link: %q %v %v", rel, data, ok, err)
		}
	}
	if _, _, err := ReadFile(inside, "../outside/.env"); err == nil {
		t.Fatal("ReadFile accepted a path escaping its directory")
	}
}

// Review finding 4: a file that exists but cannot be read is an error, never "absent".
func TestReadFileReportsAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadFile(dir, ".env"); err == nil || ok {
		t.Fatalf("an unreadable file: ok %v, err %v", ok, err)
	}
	if _, ok, err := ReadFile(dir, "absent/.env"); err != nil || ok {
		t.Fatalf("an absent file: ok %v, err %v", ok, err)
	}
}

// Review finding 7: Archive takes the archive directory's lock itself (two clones on one branch share it).
func TestArchiveWaitsForTheArchiveDirectorysLock(t *testing.T) {
	home := t.TempDir()
	repo := &Repo{Worktree: filepath.Join(home, "tree"), Primary: filepath.Join(home, "primary"), Org: "acme",
		Name: "widget", Branch: "feat/x"}
	dir, err := ArchiveDir(home, repo)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lockArchive(home, dir)
	if err != nil {
		t.Fatal(err)
	}
	report := &Report{Files: []Diff{{Path: ".env", State: Added, Keys: []string{"A"}, digest: "d", data: []byte("A=1\n")}}}
	done := make(chan error, 1)
	go func() {
		_, _, _, err := Archive(home, repo, report, time.Date(2026, 12, 22, 15, 40, 3, 0, time.UTC))
		done <- err
	}()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("Archive ran while another process held the archive's lock (err %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if data, ok, err := ReadFile(dir, ".env"); err != nil || !ok || string(data) != "A=1\n" {
		t.Fatalf("archive: %q %v %v", data, ok, err)
	}
}

// Review finding 2: an earlier archive is never renamed over an existing backup of the same second.
func TestArchiveKeepsEveryEarlierVersionWithinOneSecond(t *testing.T) {
	home := t.TempDir()
	repo := &Repo{Worktree: filepath.Join(home, "tree"), Primary: filepath.Join(home, "primary"), Org: "acme",
		Name: "widget", Branch: "feat/x"}
	now := time.Date(2026, 12, 22, 15, 40, 3, 0, time.UTC)
	versions := []string{"A=1\n", "A=2\n", "A=3\n", "A=4\n"}
	var replaced []string
	for _, text := range versions {
		report := &Report{Files: []Diff{{Path: "apps/.env", State: Added, Keys: []string{"A"}, digest: text,
			data: []byte(text)}}}
		archived, _, _, err := Archive(home, repo, report, now)
		if err != nil {
			t.Fatal(err)
		}
		replaced = append(replaced, archived[0].Replaced)
	}
	dir, _ := ArchiveDir(home, repo)
	want := map[string]string{"apps/.env": "A=4\n", "apps/.env.replaced-20261222T154003Z": "A=1\n",
		"apps/.env.replaced-20261222T154003Z-1": "A=2\n", "apps/.env.replaced-20261222T154003Z-2": "A=3\n"}
	for rel, text := range want {
		if data, ok, err := ReadFile(dir, rel); err != nil || !ok || string(data) != text {
			t.Fatalf("%s: %q %v %v, want %q", rel, data, ok, err, text)
		}
	}
	if !slices.Equal(replaced, []string{"", ".env.replaced-20261222T154003Z", ".env.replaced-20261222T154003Z-1",
		".env.replaced-20261222T154003Z-2"}) {
		t.Fatalf("recorded backups %q", replaced)
	}
}

// Review finding 6: the digest key is per machine, random, 0600, and a digest is keyed (never the plain SHA-256).
func TestMachineKeyIsRandomPrivateAndStable(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	key, err := MachineKey(home)
	if err != nil {
		t.Fatal(err)
	}
	again, err := MachineKey(home)
	if err != nil || !slices.Equal(key, again) || len(key) != 32 {
		t.Fatalf("the key is not stable: %v", err)
	}
	elsewhere, err := MachineKey(other)
	if err != nil || slices.Equal(key, elsewhere) {
		t.Fatalf("two machines share a key: %v", err)
	}
	info, err := os.Lstat(filepath.Join(home, StateDir, KeyName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v %v", info, err)
	}
	data := []byte("PIN=1234\n")
	if Digest(key, data) == Hash(data) || Digest(key, data) == Digest(elsewhere, data) {
		t.Fatal("the digest is not keyed")
	}
	if err := os.WriteFile(filepath.Join(other, StateDir, KeyName), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MachineKey(other); err == nil {
		t.Fatal("a damaged key was accepted")
	}
	if _, err := MachineKey(""); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unset HOME: %v", err)
	}
}

// Review finding 1 (the race after hydrate's checks): Place itself never writes through a symbolic link out of its
// root, nor leaves a temporary file outside it.
func TestPlaceNeverWritesOutsideItsRoot(t *testing.T) {
	base := t.TempDir()
	outside, tree := filepath.Join(base, "outside"), filepath.Join(base, "tree")
	for _, dir := range []string{outside, tree} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(tree, "apps")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if done, err := Place(root, "apps/.env", []byte("SECRET=1\n")); done || err == nil {
		t.Fatalf("Place through a symbolic link out of its root: done %v, err %v", done, err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("Place wrote %v outside its root", entries)
	}
}
