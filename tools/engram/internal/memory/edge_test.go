package memory

// tools/engram/tests/test_engram_edge_cases.py: head_query's fixed separator (an ambiguous refs/heads/HEAD or
// refs/HEAD falls back to one Git call per value), fileURI's relative-path refusal, and main's error mapping.

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type edge struct {
	*kit
}

func newEdge(t *testing.T) *edge {
	k := newKit(t)
	k.env = k.with("HOME="+filepath.Join(k.base, "home"), "PI_ENGRAM_SYNC=manual")
	os.Mkdir(filepath.Join(k.base, "home"), 0o755)
	k.fakeInstall(k.root, "fixture")
	return &edge{k}
}

// initRepo makes a repository on branch main with files committed, origin set and origin/HEAD pointing at main.
func (e *edge) initRepo(name string, files map[string]string) string {
	e.t.Helper()
	repo := filepath.Join(e.base, name)
	os.MkdirAll(repo, 0o755)
	e.git(repo, "init", "-q")
	e.git(repo, "symbolic-ref", "HEAD", "refs/heads/main")
	e.git(repo, "remote", "add", "origin", "https://github.com/example/engram-edge-cases.git")
	for rel, body := range files {
		write(e.t, filepath.Join(repo, rel), body)
	}
	e.git(repo, "add", "-A")
	e.git(repo, "commit", "-q", "-m", "initial")
	e.git(repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	e.git(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	return repo
}

func (e *edge) head(repo string) string { return strings.TrimSpace(e.git(repo, "rev-parse", "HEAD")) }

func (e *edge) batch(repo string) *headBatch {
	e.t.Helper()
	batch, err := e.app().headQueryOf(repo)
	if err != nil {
		e.t.Fatal(err)
	}
	return batch
}

func deref(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func batchString(b *headBatch) string {
	if b == nil {
		return "<nil>"
	}
	return fmt.Sprint(b.commonDir, "|", b.worktree, "|", b.commit, "|", deref(b.originHead), "|", deref(b.branch))
}

// test_ambiguous_refs_heads_head_falls_back_and_preserves_branch
func TestAmbiguousRefsHeadsHeadFallsBackAndPreservesBranch(t *testing.T) {
	e := newEdge(t)
	repo := e.initRepo("ambig-refs-heads-head", map[string]string{"app.py": "v = 1\n"})
	first := e.head(repo)
	e.git(repo, "checkout", "-q", "-b", "feat/ambig-head")
	write(t, filepath.Join(repo, "app.py"), "v = 2\n")
	e.git(repo, "commit", "-q", "-am", "second")
	head := e.head(repo)
	e.git(repo, "update-ref", "refs/heads/HEAD", first) // makes HEAD ambiguous for rev-parse --abbrev-ref
	for _, setup := range []struct {
		label string
		run   func()
	}{{"symbolic-origin-head", func() {}}, {"direct-origin-head", func() {
		e.git(repo, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
		e.git(repo, "update-ref", "refs/remotes/origin/HEAD", first)
	}}} {
		setup.run()
		if b := e.batch(repo); b != nil {
			t.Fatalf("%s: batch %s", setup.label, batchString(b))
		}
		for _, recall := range []bool{false, true} {
			info := e.repository(repo, recall)
			if deref(info.Branch) != "feat/ambig-head" || deref(info.Commit) != head || info.CommonDir != filepath.Join(repo, ".git") ||
				info.Worktree != repo || info.Origin != "github.com/example/engram-edge-cases" {
				t.Fatalf("%s %v: %+v", setup.label, recall, info)
			}
		}
		status := e.invoke(repo, "", true, "status")
		recalled := e.invoke(repo, "", true, "recall", "--source", "startup")
		if status["enabled"] != true || status["repository"].(m)["branch"] != "feat/ambig-head" || recalled["enabled"] != true ||
			recalled["branch"] != "feat/ambig-head" {
			t.Fatalf("%s: %v %v", setup.label, status, recalled)
		}
	}
	e.git(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	if cp := e.invoke(repo, "## Goal\nAmbiguous HEAD branch checkpoint.", true, "checkpoint"); cp["topic"] != "sessions/feat/ambig-head" {
		t.Fatalf("checkpoint: %v", cp)
	}
	body := e.invoke(repo, "", true, "read", "--topic", "sessions/feat/ambig-head")["observation"].(m)["content"].(string)
	if !contains(body, "Commit: "+head+"\n", "Branch: feat/ambig-head\n") {
		t.Fatalf("body: %q", body)
	}
	if after := e.invoke(repo, "", true, "recall", "--source", "startup"); after["checkpoint"] != true ||
		!strings.Contains(after["text"].(string), "Ambiguous HEAD branch checkpoint.") {
		t.Fatalf("after: %v", after)
	}
	e.git(repo, "update-ref", "-d", "refs/heads/HEAD") // the fast single-call path again
	if got := batchString(e.batch(repo)); got != fmt.Sprint(filepath.Join(repo, ".git"), "|", repo, "|", head, "|refs/remotes/origin/main|feat/ambig-head") {
		t.Fatalf("batch: %s", got)
	}
}

// test_ambiguous_refs_head_falls_back_and_preserves_branch
func TestAmbiguousRefsHeadFallsBackAndPreservesBranch(t *testing.T) {
	e := newEdge(t)
	repo := e.initRepo("ambig-refs-head", map[string]string{"app.py": "v = 1\n"})
	head := e.head(repo)
	e.git(repo, "update-ref", "refs/HEAD", head)
	if b := e.batch(repo); b != nil {
		t.Fatalf("batch %s", batchString(b))
	}
	for _, recall := range []bool{false, true} {
		if info := e.repository(repo, recall); deref(info.Branch) != "main" || deref(info.Commit) != head {
			t.Fatalf("%v: %+v", recall, info)
		}
	}
	status := e.invoke(repo, "", true, "status")
	recalled := e.invoke(repo, "", true, "recall", "--source", "startup")
	if status["enabled"] != true || status["repository"].(m)["branch"] != "main" || recalled["enabled"] != true || recalled["branch"] != "main" {
		t.Fatalf("%v %v", status, recalled)
	}
}

// test_ambiguous_head_on_detached_head_reports_none_branch
func TestAmbiguousHeadOnDetachedHeadReportsNoneBranch(t *testing.T) {
	e := newEdge(t)
	for _, ref := range []string{"refs/heads/HEAD", "refs/HEAD"} {
		repo := e.initRepo("ambig-detached-"+strings.ReplaceAll(ref, "/", "-"), map[string]string{"app.py": "v = 1\n"})
		head := e.head(repo)
		e.git(repo, "checkout", "-q", "--detach", head)
		e.git(repo, "update-ref", ref, head)
		if b := e.batch(repo); b != nil {
			t.Fatalf("%s: batch %s", ref, batchString(b))
		}
		if e.repository(repo, false).Branch != nil || e.repository(repo, true).Branch != nil {
			t.Fatalf("%s: a branch", ref)
		}
		status := e.invoke(repo, "", true, "status")
		recalled := e.invoke(repo, "", true, "recall", "--source", "startup")
		if status["enabled"] != true || status["repository"].(m)["branch"] != nil || recalled["enabled"] != true || recalled["branch"] != nil {
			t.Fatalf("%s: %v %v", ref, status, recalled)
		}
		if cp := e.invoke(repo, "## Goal\nDetached "+ref+" checkpoint.", true, "checkpoint"); cp["topic"] != "sessions/detached" {
			t.Fatalf("%s: %v", ref, cp)
		}
	}
}

// test_head_query_requires_fixed_separator_and_handles_true_branch
func TestHeadQueryRequiresFixedSeparatorAndHandlesTrueBranch(t *testing.T) {
	e := newEdge(t)
	common, worktree, sha := "/tmp/fixture-repo/.git", "/tmp/fixture-repo", strings.Repeat("a", 40)
	for _, test := range [][2]string{
		{"unseparated-4-lines-branch", common + "\n" + worktree + "\n" + sha + "\nmain"},
		{"unseparated-4-lines-glob-shifted", common + "\n" + worktree + "\n" + sha + "\nrefs/remotes/origin/main"},
		{"unseparated-5-lines-legacy", common + "\n" + worktree + "\n" + sha + "\nrefs/remotes/origin/main\nmain"},
		{"bad-separator-5-lines", common + "\n" + worktree + "\n" + sha + "\nnot-a-separator\nmain"},
		{"bad-separator-6-lines", common + "\n" + worktree + "\n" + sha + "\nrefs/remotes/origin/main\nnot-a-separator\nmain"},
	} {
		raw := test[1]
		a := e.app()
		a.seams.git = func(string, bool, ...string) (string, bool, error) { return raw, true, nil }
		if b, _ := a.headQueryOf(e.base); b != nil {
			t.Errorf("%s: batch %s", test[0], batchString(b))
		}
	}
	// A branch literally named "true" must not collide with the --is-inside-work-tree separator.
	repo := e.initRepo("branch-named-true", map[string]string{"a.txt": "1\n"})
	head := e.head(repo)
	e.git(repo, "checkout", "-q", "-b", "true")
	dir := filepath.Join(repo, ".git")
	if got := batchString(e.batch(repo)); got != fmt.Sprint(dir, "|", repo, "|", head, "|refs/remotes/origin/main|true") {
		t.Fatalf("batch: %s", got)
	}
	e.git(repo, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	if got := batchString(e.batch(repo)); got != fmt.Sprint(dir, "|", repo, "|", head, "|<nil>|true") {
		t.Fatalf("no origin/HEAD: %s", got)
	}
	e.git(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	e.git(repo, "update-ref", "refs/heads/HEAD", head)
	if b := e.batch(repo); b != nil || deref(e.repository(repo, false).Branch) != "true" {
		t.Fatalf("ambiguous: %s", batchString(b))
	}
}

// test_file_uri_rejects_relative_paths_like_path_as_uri
func TestFileURIRejectsRelativePathsLikePathAsURI(t *testing.T) {
	for _, raw := range []string{"engram.db", "data/engram.db", ".", "./engram.db", "../engram.db", ""} {
		if _, err := fileURI(raw); err == nil || !isValueError(err) {
			t.Errorf("fileURI(%q): %v", raw, err)
		}
	}
	// Path.as_uri()'s output, recorded from Python 3.14.
	for raw, want := range map[string]string{"/tmp/engram.db": "file:///tmp/engram.db",
		"/tmp/dir with space/q?x#y%20/engram.db": "file:///tmp/dir%20with%20space/q%3Fx%23y%2520/engram.db",
		"/tmp/café/engram.db":                    "file:///tmp/caf%C3%A9/engram.db", "/": "file:///"} {
		if got, err := fileURI(raw); err != nil || got != want {
			t.Errorf("fileURI(%q) = %q %v, want %q", raw, got, err, want)
		}
		if parsed, err := url.Parse(want); err != nil || parsed.Path != raw {
			t.Errorf("%q does not round-trip: %v", want, err)
		}
	}
}

// test_main_handles_tarfile_module_without_tar_error_attribute: the Python's hazard (a tarfile module without
// TarError) has no Go counterpart; its kept behavior is main's mapping of each error kind, which this pins: a
// ValueError's message, an OS or archive error suppressed, anything else a crash (exit 1, a traceback line).
func TestMainMapsErrorKinds(t *testing.T) {
	k := newKit(t)
	run := func(failure error) (int, string) {
		var stderr bytes.Buffer
		code := Main([]string{"status"}, Deps{Environ: k.env, Cwd: k.base, Stdout: &bytes.Buffer{}, Stderr: &stderr,
			seams: &seams{execute: func(*arguments) (any, error) { return nil, failure }}})
		return code, stderr.String()
	}
	if code, stderr := run(&ValueError{Message: "explicit validation error"}); code != 1 || stderr != `{"error": "explicit validation error"}`+"\n" {
		t.Fatalf("ValueError: %d %q", code, stderr)
	}
	for _, failure := range []error{pyError("OSError", errors.New("sensitive-disk-path")),
		&os.PathError{Op: "open", Path: "sensitive-disk-path", Err: os.ErrPermission},
		pyError("ReadError", tar.ErrHeader), pyError("ReadError", errors.New("sensitive-archive-payload"))} {
		code, stderr := run(failure)
		if code != 1 || !strings.Contains(stderr, "Operation failed; details suppressed.") || strings.Contains(stderr, "sensitive") {
			t.Fatalf("%v: %d %q", failure, code, stderr)
		}
	}
	code, stderr := run(pyError("RuntimeError", errors.New("unexpected-boom")))
	if code != 1 || stderr != "Traceback (most recent call last):\nRuntimeError: unexpected-boom\n" {
		t.Fatalf("RuntimeError: %d %q", code, stderr)
	}
}
