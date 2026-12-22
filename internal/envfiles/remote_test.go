package envfiles

// Serve, a saved machine's side of wt-env push and status (#411, delivery 2): a real clone (git, no fakes) in a
// temporary home. A sentinel value is planted in every file; only the clone's files and a push's backups may hold it.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const remoteSentinel = "r3mote-SENTINEL-77ab"

var remoteNow = time.Date(2026, 12, 22, 18, 30, 0, 0, time.UTC)

type remoteFixture struct {
	t           *testing.T
	home, clone string
	env         []string
}

func (f *remoteFixture) git(dir string, args ...string) (string, int, error) {
	command := exec.Command("git", args...)
	command.Dir, command.Env = dir, f.env
	out, err := command.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode(), nil
	}
	return string(out), 0, err
}

func (f *remoteFixture) must(dir string, args ...string) {
	f.t.Helper()
	if _, code, err := f.git(dir, args...); err != nil || code != 0 {
		f.t.Fatalf("git %v: exit %d %v", args, code, err)
	}
}

func (f *remoteFixture) write(rel, text string) {
	f.t.Helper()
	name := filepath.Join(f.clone, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *remoteFixture) read(rel string) (string, os.FileMode) {
	f.t.Helper()
	name := filepath.Join(f.clone, filepath.FromSlash(rel))
	data, err := os.ReadFile(name)
	if err != nil {
		f.t.Fatal(err)
	}
	info, _ := os.Stat(name)
	return string(data), info.Mode().Perm()
}

// remoteSetUp is the target's clone of github.com/acme/widget: env files ignored but .env.shared, a committed
// apps/web, a tracked force-added .env.tracked, a symbolic link linked -> outside, and a nested repository.
func remoteSetUp(t *testing.T) *remoteFixture {
	base := gokit.Home(t)
	f := &remoteFixture{t: t, home: filepath.Join(base, "peer-home"), clone: filepath.Join(base, "Sources", "acme", "widget")}
	f.env = []string{"PATH=" + gokit.SystemPath(), "HOME=" + f.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file",
		"SOURCES_ROOT=", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid"}
	if err := os.MkdirAll(f.home, 0o755); err != nil {
		t.Fatal(err)
	}
	f.must(base, "init", "-q", "-b", "main", f.clone)
	f.must(f.clone, "remote", "add", "origin", "git@github.com:acme/widget.git")
	f.write(".gitignore", ".env\n.env.*\n*.env\n!.env.shared\n!.env.example\n")
	f.write("apps/web/README", "web\n")
	f.write(".env.tracked", "TRACKED=1\n")
	f.must(f.clone, "add", ".")
	f.must(f.clone, "add", "-f", ".env.tracked")
	f.must(f.clone, "commit", "-qm", "init")
	if err := os.MkdirAll(filepath.Join(base, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(f.clone, "linked")); err != nil {
		t.Fatal(err)
	}
	f.must(f.clone, "init", "-q", "nested")
	return f
}

func (f *remoteFixture) serve(request *Request) *Response {
	f.t.Helper()
	response, err := Serve(f.git, f.clone, f.home, request, remoteNow)
	if err != nil {
		f.t.Fatal(err)
	}
	return response
}

func byPath(response *Response) map[string]Outcome {
	found := map[string]Outcome{}
	for _, file := range response.Files {
		found[file.Path] = file
	}
	return found
}

func push(overwrite bool, files map[string]string) *Request {
	request := &Request{Op: OpPush, Origin: "github.com/acme/widget", Overwrite: overwrite}
	for rel, text := range files {
		request.Files = append(request.Files, Outgoing{Path: rel, Data: []byte(text)})
	}
	return request
}

// A push writes only selected names the clone ignores, in real directories that exist there, byte for byte at 0600;
// every other path is refused by name and nothing is written for it, inside the clone or out of it.
func TestServePushWritesOnlySelectedIgnoredFilesMode0600(t *testing.T) {
	f := remoteSetUp(t)
	sent := map[string]string{
		".env":          "API_TOKEN=" + remoteSentinel + "\r\nexport DEBUG=1",
		"apps/web/.env": "WEB_SECRET=\"" + remoteSentinel + "\nline\"\n",
	}
	refused := map[string]string{
		".env.example":    "TEMPLATE=" + remoteSentinel + "\n",
		".env.production": "PROD=" + remoteSentinel + "\n",
		".env.Staging":    "STAGE=" + remoteSentinel + "\n",
		"notes.txt":       "NOT_ENV=" + remoteSentinel + "\n",
		"../escape.env":   "ESCAPE=" + remoteSentinel + "\n",
		"/abs/.env":       "ABS=" + remoteSentinel + "\n",
		"missing/.env":    "MISSING_DIR=" + remoteSentinel + "\n",
		".env.shared":     "NOT_IGNORED=" + remoteSentinel + "\n",
		".env.tracked":    "TRACKED=" + remoteSentinel + "\n",
		"linked/.env":     "THROUGH_LINK=" + remoteSentinel + "\n",
		"nested/.env":     "NESTED=" + remoteSentinel + "\n",
		// Never inside the clone's Git directory or a nested repository's (review finding 1), whatever its case.
		".git/.env":             "GIT_DIR=" + remoteSentinel + "\n",
		".git/refs/heads/x.env": "REF=" + remoteSentinel + "\n",
		".git/hooks/.env":       "HOOK=" + remoteSentinel + "\n",
		".GIT/.env":             "GIT_CASE=" + remoteSentinel + "\n",
		"nested/.git/.env":      "NESTED_GIT=" + remoteSentinel + "\n",
	}
	all := map[string]string{}
	for rel, text := range sent {
		all[rel] = text
	}
	for rel, text := range refused {
		all[rel] = text
	}
	outcomes := byPath(f.serve(push(false, all)))
	for rel, text := range sent {
		if outcomes[rel].State != Written {
			t.Errorf("%s: %+v, want written", rel, outcomes[rel])
		}
		if got, mode := f.read(rel); got != text || mode != 0o600 {
			t.Errorf("%s: %q mode %o, want the sent bytes at 0600", rel, got, mode)
		}
	}
	if keys := outcomes[".env"].Keys; !slices.Equal(keys, []string{"API_TOKEN", "DEBUG"}) {
		t.Errorf(".env keys %q", keys)
	}
	for rel := range refused {
		if outcomes[rel].State != Refused || outcomes[rel].Reason == "" {
			t.Errorf("%s: %+v, want refused with a reason", rel, outcomes[rel])
		}
	}
	for _, rel := range []string{".env.example", ".env.production", ".env.Staging", "notes.txt", "nested/.env",
		"missing/.env", ".env.shared", ".git/.env", ".git/refs/heads/x.env", ".git/hooks/.env", "nested/.git/.env"} {
		if _, err := os.Lstat(filepath.Join(f.clone, filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s was written", rel)
		}
	}
	if got, _ := f.read(".env.tracked"); got != "TRACKED=1\n" {
		t.Errorf("a tracked file was overwritten: %q", got)
	}
	if entries, _ := os.ReadDir(filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(f.clone))), "outside")); len(entries) != 0 {
		t.Errorf("written through the symbolic link: %v", entries)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(f.clone), "escape.env")); err == nil {
		t.Error("written outside the clone")
	}
	// A second identical push changes nothing and says same.
	again := byPath(f.serve(push(false, sent)))
	if again[".env"].State != Same || again["apps/web/.env"].State != Same {
		t.Errorf("a second push: %+v", again)
	}
}

// A differing file is kept without Overwrite (its key names listed); with it, its earlier bytes are kept first in the
// target's backups (0600), and a later backup never replaces an earlier one, even within the same second.
func TestServePushKeepsADifferingFileUnlessOverwriteAndBacksItUp(t *testing.T) {
	f := remoteSetUp(t)
	original := "API_TOKEN=old-" + remoteSentinel + "\nTHERE_ONLY=1\nSAME=1\n"
	f.write(".env", original)
	newer := "API_TOKEN=new-" + remoteSentinel + "\nHERE_ONLY=1\nSAME=1\n"
	kept := byPath(f.serve(push(false, map[string]string{".env": newer})))[".env"]
	if kept.State != Differs || !strings.Contains(kept.Reason, "--overwrite") ||
		!slices.Equal(kept.OnlyHere, []string{"HERE_ONLY"}) || !slices.Equal(kept.OnlyThere, []string{"THERE_ONLY"}) ||
		!slices.Equal(kept.Changed, []string{"API_TOKEN"}) {
		t.Fatalf("without --overwrite: %+v", kept)
	}
	if got, _ := f.read(".env"); got != original {
		t.Fatalf("overwritten without --overwrite: %q", got)
	}
	replaced := byPath(f.serve(push(true, map[string]string{".env": newer})))[".env"]
	if replaced.State != Replaced || !slices.Equal(replaced.Changed, []string{"API_TOKEN"}) {
		t.Fatalf("with --overwrite: %+v", replaced)
	}
	if got, mode := f.read(".env"); got != newer || mode != 0o600 {
		t.Fatalf("replaced: %q mode %o", got, mode)
	}
	dir, _ := BackupDir(f.home, "github.com/acme/widget")
	want := filepath.Join(dir, "20261222T183000Z", ".env")
	if replaced.Backup != want {
		t.Fatalf("backup %s, want %s", replaced.Backup, want)
	}
	data, err := os.ReadFile(want)
	info, _ := os.Stat(want)
	if err != nil || string(data) != original || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup %q mode %v err %v", data, info.Mode(), err)
	}
	third := "API_TOKEN=third\n"
	second := byPath(f.serve(push(true, map[string]string{".env": third})))[".env"]
	if second.Backup != filepath.Join(dir, "20261222T183000Z-1", ".env") {
		t.Fatalf("a second backup in the same second: %s", second.Backup)
	}
	if data, _ := os.ReadFile(want); string(data) != original {
		t.Fatal("an earlier backup was replaced")
	}
	if data, _ := os.ReadFile(second.Backup); string(data) != newer {
		t.Fatalf("the second backup holds %q", data)
	}
	if !strings.HasPrefix(dir, filepath.Join(f.home, ".local", "state", "loomatic", "wt-env", "backups")) ||
		filepath.Base(dir) != "github.com%2Facme%2Fwidget" {
		t.Fatalf("backup directory %s", dir)
	}
}

// A status compares by keyed digest on the target: same, differs (key names), missing there, missing here (key names);
// its answer holds no value and no digest.
func TestServeStatusComparesWithoutValuesOrDigests(t *testing.T) {
	f := remoteSetUp(t)
	f.write(".env", "API_TOKEN="+remoteSentinel+"\n")
	f.write("app.env", "MODE=there-"+remoteSentinel+"\nTHERE_ONLY=1\n")
	f.write("apps/web/.env", "WEB_ONLY_THERE="+remoteSentinel+"\n")
	f.write(".env.production", "PROD="+remoteSentinel+"\n") // never compared
	key := make([]byte, 32)
	rand.Read(key)
	request := &Request{Op: OpStatus, Origin: "github.com/acme/widget", Key: key, Files: []Outgoing{
		Probe(key, ".env", []byte("API_TOKEN="+remoteSentinel+"\n")),
		Probe(key, "app.env", []byte("MODE=here\nHERE_ONLY=1\n")),
		Probe(key, ".env.local", []byte("LOCAL="+remoteSentinel+"\n")),
		Probe(key, ".env.example", []byte("T=1\n")),
	}}
	response := f.serve(request)
	outcomes := byPath(response)
	if outcomes[".env"].State != Same || outcomes[".env.local"].State != MissingThere ||
		outcomes[".env.example"].State != Refused {
		t.Fatalf("states: %+v", outcomes)
	}
	differs := outcomes["app.env"]
	if differs.State != Differs || !slices.Equal(differs.Changed, []string{"MODE"}) ||
		!slices.Equal(differs.OnlyHere, []string{"HERE_ONLY"}) || !slices.Equal(differs.OnlyThere, []string{"THERE_ONLY"}) {
		t.Fatalf("app.env: %+v", differs)
	}
	if missing := outcomes["apps/web/.env"]; missing.State != MissingHere || !slices.Equal(missing.Keys, []string{"WEB_ONLY_THERE"}) {
		t.Fatalf("apps/web/.env: %+v", missing)
	}
	if _, ok := outcomes[".env.production"]; ok {
		t.Fatal("a production file was compared")
	}
	encoded, _ := json.Marshal(response)
	if strings.Contains(string(encoded), remoteSentinel) || regexp.MustCompile(`[0-9a-f]{32,}`).Match(encoded) {
		t.Fatalf("a value or a digest in the answer: %s", encoded)
	}
	if _, err := Serve(f.git, f.clone, f.home, &Request{Op: OpStatus, Origin: "github.com/acme/widget"}, remoteNow); err == nil {
		t.Fatal("a status without its key")
	}
}

// A status reads there only what a push would write there (review findings 1 and 2): never inside the clone's Git
// directory or a nested repository, never a tracked or unignored file, never through a symbolic link; each is
// refused, unread, while a path whose directory is simply absent there is missing there.
func TestServeStatusRechecksTheSelectionThere(t *testing.T) {
	f := remoteSetUp(t)
	body := "API_TOKEN=" + remoteSentinel + "\n"
	f.write(".git/.env", body)
	f.write(".env.shared", body)
	f.write("nested/.env", body)
	f.write(".env.tracked", body) // tracked: its committed bytes differ, its working bytes are the sent ones
	outside := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(f.clone))), "outside")
	if err := os.WriteFile(filepath.Join(outside, ".env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, ".env"), filepath.Join(f.clone, "leaf.env")); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	request := &Request{Op: OpStatus, Origin: "github.com/acme/widget", Key: key}
	refused := []string{".git/.env", ".GIT/.env", ".env.shared", ".env.tracked", "nested/.env", "nested/.git/.env",
		"linked/.env", "leaf.env"}
	for _, rel := range refused {
		request.Files = append(request.Files, Probe(key, rel, []byte(body)))
	}
	request.Files = append(request.Files, Probe(key, "missing/.env", []byte(body)))
	outcomes := byPath(f.serve(request))
	for _, rel := range refused {
		if outcomes[rel].State != Refused || outcomes[rel].Reason == "" {
			t.Errorf("%s: %+v, want refused with a reason", rel, outcomes[rel])
		}
	}
	if outcomes["missing/.env"].State != MissingThere {
		t.Errorf("missing/.env: %+v, want missing there", outcomes["missing/.env"])
	}
	for rel, outcome := range outcomes {
		if outcome.State == MissingHere {
			t.Errorf("%s listed from there: %+v", rel, outcome) // nothing there but what was sent is a candidate
		}
	}
}

// A component naming a Git directory is refused in every case, and with the characters HFS+ ignores in a name.
func TestRelPartsRefusesAGitDirectory(t *testing.T) {
	for _, rel := range []string{".git", ".git/.env", "a/.Git/b.env", ".GIT/.env", ".g\u200cit/.env", ".git\ufeff/.env"} {
		if _, err := relParts(rel); err == nil {
			t.Errorf("%q was accepted", rel)
		}
	}
	for _, rel := range []string{".env", ".github/.env", "a/.gitkeep.env", "git/.env"} {
		if _, err := relParts(rel); err != nil {
			t.Errorf("%q: %v", rel, err)
		}
	}
}

// A symbolic link at the file's place there is refused and left as it is, dangling or not, with or without
// --overwrite; nothing is written where it points.
func TestServePushRefusesALeafSymbolicLinkThere(t *testing.T) {
	f := remoteSetUp(t)
	outside := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(f.clone))), "outside")
	if err := os.WriteFile(filepath.Join(outside, "target.env"), []byte("KEEP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{".env": filepath.Join(outside, "target.env"), ".env.local": filepath.Join(outside, "none.env")}
	for rel, target := range links {
		if err := os.Symlink(target, filepath.Join(f.clone, rel)); err != nil {
			t.Fatal(err)
		}
	}
	for _, overwrite := range []bool{false, true} {
		outcomes := byPath(f.serve(push(overwrite, map[string]string{".env": "A=" + remoteSentinel + "\n",
			".env.local": "B=" + remoteSentinel + "\n"})))
		for rel, target := range links {
			if outcomes[rel].State != Refused {
				t.Errorf("overwrite %v, %s: %+v", overwrite, rel, outcomes[rel])
			}
			if got, err := os.Readlink(filepath.Join(f.clone, rel)); err != nil || got != target {
				t.Errorf("overwrite %v: the link %s was replaced (%q %v)", overwrite, rel, got, err)
			}
		}
	}
	if data, _ := os.ReadFile(filepath.Join(outside, "target.env")); string(data) != "KEEP=1\n" {
		t.Fatalf("written through the link: %q", data)
	}
	if _, err := os.Lstat(filepath.Join(outside, "none.env")); err == nil {
		t.Fatal("written where a dangling link points")
	}
	if dir, _ := BackupDir(f.home, "github.com/acme/widget"); exists(dir) {
		t.Fatal("a backup was kept of a link")
	}
}

// A file there that cannot be read fails the push closed: no overwrite, no backup, its bytes as they were.
func TestServePushFailsClosedOnAnUnreadableFileThere(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0000 file")
	}
	f := remoteSetUp(t)
	f.write(".env", "OLD=1\n")
	name := filepath.Join(f.clone, ".env")
	if err := os.Chmod(name, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(name, 0o600)
	for _, overwrite := range []bool{false, true} {
		if _, err := Serve(f.git, f.clone, f.home, push(overwrite, map[string]string{".env": "NEW=1\n"}),
			remoteNow); err == nil {
			t.Fatalf("overwrite %v: an unreadable file there was not an error", overwrite)
		}
	}
	os.Chmod(name, 0o600)
	if got, mode := f.read(".env"); got != "OLD=1\n" || mode != 0 && mode != 0o600 {
		t.Fatalf("changed: %q %o", got, mode)
	}
	if dir, _ := BackupDir(f.home, "github.com/acme/widget"); exists(dir) {
		t.Fatal("a backup was kept")
	}
}

// Concurrent pushes with --overwrite to one file are serialized by the clone's wt-env lock: every earlier version is
// kept in its own backup (never one over another, all in the same second), the file ends as one of the sent ones.
func TestServeConcurrentOverwritesKeepEveryVersion(t *testing.T) {
	f := remoteSetUp(t)
	f.write(".env", "V=original\n")
	const writers = 8
	sent := map[string]bool{}
	errs := make(chan error, writers)
	for index := range writers {
		text := fmt.Sprintf("V=%d\n", index)
		sent[text] = true
		go func() {
			_, err := Serve(f.git, f.clone, f.home, push(true, map[string]string{".env": text}), remoteNow)
			errs <- err
		}()
	}
	for range writers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	dir, _ := BackupDir(f.home, "github.com/acme/widget")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]bool{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name(), ".env"))
		if err != nil {
			t.Fatal(err)
		}
		if versions[string(data)] {
			t.Fatalf("one version backed up twice: %q", data)
		}
		versions[string(data)] = true
	}
	final, _ := f.read(".env")
	versions[final] = true
	if !versions["V=original\n"] || len(versions) != writers+1 || !sent[final] {
		t.Fatalf("%d backups, final %q: %v", len(entries), final, versions)
	}
}

// ReadFileMax reads at most one byte past its bound: a file above it is seen as such without being held whole
// (review hardening note 2).
func TestReadFileMaxStopsPastItsBound(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), make([]byte, 2*MaxFile), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, ok, err := ReadFileMax(dir, ".env", MaxFile); err != nil || !ok || len(data) != MaxFile+1 {
		t.Fatalf("read %d bytes, %v %v; want %d", len(data), ok, err, MaxFile+1)
	}
	if data, ok, err := ReadFile(dir, ".env"); err != nil || !ok || len(data) != 2*MaxFile {
		t.Fatalf("unbounded: %d bytes, %v %v", len(data), ok, err)
	}
}

func exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

// Serve runs only in a primary checkout, and refuses a request naming a path twice.
func TestServeRefusesALinkedWorktreeAndADuplicatePath(t *testing.T) {
	f := remoteSetUp(t)
	tree := filepath.Join(filepath.Dir(f.clone), "widget.feat-x")
	f.must(f.clone, "worktree", "add", "-q", "-b", "feat/x", tree)
	if _, err := Serve(f.git, tree, f.home, push(false, map[string]string{".env": "A=1\n"}), remoteNow); err == nil ||
		!strings.Contains(err.Error(), "not a primary checkout") {
		t.Fatalf("a linked worktree: %v", err)
	}
	twice := &Request{Op: OpPush, Origin: "github.com/acme/widget", Files: []Outgoing{{Path: ".env"}, {Path: ".env"}}}
	if _, err := Serve(f.git, f.clone, f.home, twice, remoteNow); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("a path sent twice: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(tree, ".env")); err == nil {
		t.Fatal("written in a linked worktree")
	}
}
