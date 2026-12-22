package envfiles

// Serve, a saved machine's side of wt-env push and status (#411, delivery 2): a real clone (git, no fakes) in a
// temporary home. A sentinel value is planted in every file; only the clone's files and a push's backups may hold it.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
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
		"missing/.env", ".env.shared"} {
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
