package memory

// tools/engram/tests/test_engram_recall_perf.py, part 2: repository identity, commit and dirty recording, and a
// recall that stays light.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// test_repository_identity_linked_worktree_and_subdirectory
func TestRepositoryIdentityLinkedWorktreeAndSubdirectory(t *testing.T) {
	for _, test := range [][2]string{{"with-origin", "https://github.com/example/linked-app.git"}, {"no-origin", ""}} {
		t.Run(test[0], func(t *testing.T) {
			p := newPerf(t)
			label, origin := test[0], test[1]
			main := p.initRepo("linked-main-"+label, repoSpec{files: map[string]string{"sub/deep/file.txt": "hello\n"}, origin: origin,
				originRefs: origin != ""})
			linked := filepath.Join(p.base, "linked-wt-"+label)
			p.git(main, "worktree", "add", "-q", "-b", "wt-branch", linked)
			nested := filepath.Join(linked, "sub/deep")
			mainStatus := p.invoke(main, "", true, "status")
			var wantOrigin any
			identity := "local path"
			if origin != "" {
				wantOrigin, identity = "github.com/example/linked-app", "origin github.com/example/linked-app"
			}
			for _, entry := range []struct {
				status             m
				worktree, branch string
			}{{mainStatus, main, "main"}, {p.invoke(linked, "", true, "status"), linked, "wt-branch"},
				{p.invoke(nested, "", true, "status"), linked, "wt-branch"}} {
				info := entry.status["repository"].(m)
				if entry.status["enabled"] != true || entry.status["identity"] != identity || info["common_dir"] != filepath.Join(main, ".git") ||
					info["id"] != mainStatus["repository"].(m)["id"] || info["worktree"] != entry.worktree ||
					info["name"] != filepath.Base(entry.worktree) || info["origin"] != wantOrigin || info["branch"] != entry.branch {
					t.Fatalf("status: %v", entry.status)
				}
			}
			p.saveNote(main, "Shared note "+label, "shared/"+label, "Visible from every worktree ("+label+").", "", "")
			p.invoke(linked, "## Goal\nWorktree branch checkpoint "+label+".", true, "checkpoint")
			worktreeRecall := p.invoke(linked, "", true, "recall", "--source", "startup")
			if !reflect.DeepEqual(worktreeRecall, p.invoke(nested, "", true, "recall", "--source", "startup")) {
				t.Fatal("the subdirectory's recall differs")
			}
			mainRecall := p.invoke(main, "", true, "recall", "--source", "startup")
			if worktreeRecall["enabled"] != true || worktreeRecall["branch"] != "wt-branch" || worktreeRecall["checkpoint"] != true ||
				worktreeRecall["notes"] != 1.0 || !contains(worktreeRecall["text"].(string), "Shared note "+label, "Worktree branch checkpoint "+label+".") ||
				mainRecall["branch"] != "main" || mainRecall["checkpoint"] != false || !strings.Contains(mainRecall["text"].(string), "Shared note "+label) {
				t.Fatalf("recalls: %v / %v", worktreeRecall, mainRecall)
			}
			p.invoke(main, "", true, "disable", "--confirm") // the opt-out is the common dir's
			if got := p.invoke(linked, "", true, "recall", "--source", "startup"); !reflect.DeepEqual(got, m{"enabled": false}) {
				t.Fatalf("disabled: %v", got)
			}
			p.invoke(linked, "", true, "enable", "--confirm")
			if p.invoke(main, "", true, "recall", "--source", "startup")["enabled"] != true {
				t.Fatal("re-enabled")
			}
		})
	}
}

func (p *perf) content(cwd, topic string) string {
	p.t.Helper()
	return p.invoke(cwd, "", true, "read", "--topic", topic)["observation"].(m)["content"].(string)
}

// test_repository_identity_detached_head_and_unborn_branch
func TestRepositoryIdentityDetachedHeadAndUnbornBranch(t *testing.T) {
	p := newPerf(t)
	repo := p.initRepo("detached-repo", repoSpec{files: map[string]string{"app.py": "x = 1\n"}, origin: "https://github.com/example/detached-app.git",
		originRefs: true})
	head := strings.TrimSpace(p.git(repo, "rev-parse", "HEAD"))
	p.git(repo, "checkout", "-q", "--detach", "HEAD")
	status := p.invoke(repo, "", true, "status")
	info := status["repository"].(m)
	if status["enabled"] != true || info["branch"] != nil || info["common_dir"] != filepath.Join(repo, ".git") || info["worktree"] != repo ||
		info["origin"] != "github.com/example/detached-app" {
		t.Fatalf("status: %v", status)
	}
	p.saveNote(repo, "Detached note", "state/detached", "Saved on detached HEAD.", "", "")
	if saved := p.content(repo, "state/detached"); !contains(saved, "Commit: "+head+"\n", "Branch: detached\n", "Dirty tracked files: False\n") {
		t.Fatalf("saved: %q", saved)
	}
	if cp := p.invoke(repo, "## Goal\nDetached checkpoint goal.", true, "checkpoint"); cp["topic"] != "sessions/detached" {
		t.Fatal(cp)
	}
	if saved := p.content(repo, "sessions/detached"); !contains(saved, "Commit: "+head+"\n", "Branch: detached\n") {
		t.Fatalf("checkpoint: %q", saved)
	}
	recalled := p.invoke(repo, "", true, "recall", "--source", "startup")
	if recalled["enabled"] != true || recalled["branch"] != nil || recalled["checkpoint"] != true || recalled["notes"] != 1.0 ||
		!contains(recalled["text"].(string), "Detached checkpoint goal.", "Detached note") {
		t.Fatalf("recall: %v", recalled)
	}
	unborn := p.initRepo("unborn-repo", repoSpec{})
	status = p.invoke(unborn, "", true, "status")
	info = status["repository"].(m)
	if status["enabled"] != true || info["branch"] != "main" || info["common_dir"] != filepath.Join(unborn, ".git") || info["worktree"] != unborn ||
		info["origin"] != nil {
		t.Fatalf("unborn status: %v", status)
	}
	p.saveNote(unborn, "Unborn note", "state/unborn", "Saved before first commit.", "", "")
	if saved := p.content(unborn, "state/unborn"); !contains(saved, "Commit: unborn\n", "Branch: main\n", "Dirty tracked files: False\n") {
		t.Fatalf("unborn saved: %q", saved)
	}
	if recalled := p.invoke(unborn, "", true, "recall", "--source", "startup"); recalled["enabled"] != true || recalled["branch"] != "main" ||
		recalled["notes"] != 1.0 || !strings.Contains(recalled["text"].(string), "Unborn note") {
		t.Fatalf("unborn recall: %v", recalled)
	}
}

// test_repository_identity_no_origin_local_origin_and_normalized_origin
func TestRepositoryIdentityNoOriginLocalOriginAndNormalizedOrigin(t *testing.T) {
	p := newPerf(t)
	none := p.initRepo("no-origin", repoSpec{files: map[string]string{"a.txt": "1\n"}})
	local := p.initRepo("local-origin", repoSpec{files: map[string]string{"b.txt": "2\n"}, origin: "/tmp/local-bare.git"})
	ssh := p.initRepo("ssh-origin", repoSpec{files: map[string]string{"c.txt": "3\n"}, origin: "git@github.com:Example/Shared-App.git"})
	https := p.initRepo("https-origin", repoSpec{files: map[string]string{"c.txt": "3\n"}, origin: "https://github.com/example/shared-app"})
	for _, repo := range []string{none, local} {
		if status := p.invoke(repo, "", true, "status"); status["repository"].(m)["origin"] != nil || status["identity"] != "local path" {
			t.Fatalf("status: %v", status)
		}
	}
	p.saveNote(none, "No-origin fact", "local/no-origin", "Only in no-origin.", "", "")
	if p.invoke(none, "", true, "recall", "--source", "startup")["notes"] != 1.0 || p.invoke(local, "", true, "recall", "--source", "startup")["notes"] != 0.0 {
		t.Fatal("path keys")
	}
	p.saveNote(ssh, "Origin-shared fact", "shared/origin", "Shared via normalized origin.", "", "")
	if recalled := p.invoke(https, "", true, "recall", "--source", "startup"); recalled["enabled"] != true || recalled["notes"] != 1.0 ||
		!strings.Contains(recalled["text"].(string), "Origin-shared fact") {
		t.Fatalf("https: %v", recalled)
	}
}

func (p *perf) refusedSave(cwd string) string {
	p.t.Helper()
	return p.invoke(cwd, "body", false, "save", "--title", "x", "--topic", "x/y", "--evidence", "x", "--confirm")["error"].(string)
}

// test_outside_git_bare_repository_and_bare_linked_worktree
func TestOutsideGitBareRepositoryAndBareLinkedWorktree(t *testing.T) {
	p := newPerf(t)
	outside := filepath.Join(p.base, "not-a-repo")
	os.Mkdir(outside, 0o755)
	seed := p.initRepo("bare-seed", repoSpec{files: map[string]string{"f.txt": "seed\n"}})
	bare := filepath.Join(p.base, "bare.git")
	p.git(p.base, "clone", "--bare", "-q", seed, bare)
	for _, dir := range []string{outside, bare, filepath.Join(seed, ".git")} {
		status := p.invoke(dir, "", true, "status")
		if got := p.invoke(dir, "", true, "recall", "--source", "startup"); !reflect.DeepEqual(got, m{"enabled": false}) ||
			status["enabled"] != false || status["repository"] != nil || !strings.Contains(p.refusedSave(dir), "Cannot establish the current Git repository") {
			t.Fatalf("%s: %v %v", dir, got, status)
		}
	}
	main, feat := filepath.Join(p.base, "bare-wt-main"), filepath.Join(p.base, "bare-wt-feat")
	p.git(bare, "worktree", "add", "-q", main, "main")
	p.git(bare, "worktree", "add", "-q", "-b", "feat/bare-wt", feat, "main")
	mainStatus, featStatus := p.invoke(main, "", true, "status"), p.invoke(feat, "", true, "status")
	a, b := mainStatus["repository"].(m), featStatus["repository"].(m)
	if mainStatus["enabled"] != true || featStatus["enabled"] != true || a["common_dir"] != bare || b["common_dir"] != bare || a["id"] != b["id"] ||
		a["worktree"] != main || b["worktree"] != feat || a["branch"] != "main" || b["branch"] != "feat/bare-wt" {
		t.Fatalf("bare worktrees: %v / %v", a, b)
	}
	p.saveNote(main, "Bare worktree fact", "bare/shared", "Shared across bare worktrees.", "", "")
	if recalled := p.invoke(feat, "", true, "recall", "--source", "startup"); recalled["enabled"] != true || recalled["branch"] != "feat/bare-wt" ||
		recalled["notes"] != 1.0 || !strings.Contains(recalled["text"].(string), "Bare worktree fact") {
		t.Fatalf("recall: %v", recalled)
	}
}

// test_save_and_checkpoint_record_commit_and_dirty_tracked_files
func TestSaveAndCheckpointRecordCommitAndDirtyTrackedFiles(t *testing.T) {
	p := newPerf(t)
	repo := p.initRepo("dirty-check-repo", repoSpec{files: map[string]string{"tracked.txt": "v1\n"}, origin: "https://github.com/example/dirty-check.git",
		originRefs: true})
	first := strings.TrimSpace(p.git(repo, "rev-parse", "HEAD"))
	check := func(title, topic string, parts ...string) {
		t.Helper()
		p.saveNote(repo, title, topic, title+".", "", "")
		if content := p.content(repo, topic); !contains(content, parts...) {
			t.Fatalf("%s: %q", topic, content)
		}
	}
	check("Clean state", "state/clean", "Commit: "+first+"\n", "Branch: main\n", "Dirty tracked files: False\n")
	write(t, filepath.Join(repo, "untracked.txt"), "not tracked\n")
	check("Untracked only", "state/untracked", "Dirty tracked files: False\n")
	os.Remove(filepath.Join(repo, "untracked.txt"))
	write(t, filepath.Join(repo, "tracked.txt"), "v2-unstaged\n")
	check("Dirty unstaged", "state/dirty-unstaged", "Commit: "+first+"\n", "Dirty tracked files: True\n")
	p.git(repo, "add", "tracked.txt")
	check("Dirty staged", "state/dirty-staged", "Dirty tracked files: True\n")
	p.git(repo, "commit", "-q", "-m", "v2")
	second := strings.TrimSpace(p.git(repo, "rev-parse", "HEAD"))
	if second == first {
		t.Fatal("no new commit")
	}
	check("Committed v2", "state/v2", "Commit: "+second+"\n", "Dirty tracked files: False\n")
	p.invoke(repo, "## Goal\nCheckpoint commit metadata check.", true, "checkpoint")
	if content := p.content(repo, "sessions/main"); !contains(content, "Commit: "+second+"\n", "Branch: main\n") {
		t.Fatalf("checkpoint: %q", content)
	}
}

// recallStaysLight runs recall with a download that fails the test: the Python's "no urllib.request, ssl or tarfile
// import" (a compiled binary has no lazy imports) becomes "recall never reaches the installer or the network".
func (p *perf) recallStaysLight(cwd string, enabled bool) m {
	p.t.Helper()
	var stdout, stderr bytes.Buffer
	tty := false
	code := Main([]string{"recall", "--source", "startup"}, Deps{Environ: p.env, Cwd: cwd, Stdin: strings.NewReader(""),
		StdinIsTerminal: &tty, Stdout: &stdout, Stderr: &stderr, Executable: "/usr/bin/false",
		Download: func(string, int64) ([]byte, error) {
			p.t.Error("recall downloaded")
			return nil, os.ErrPermission
		}})
	var payload m
	if code != 0 || json.Unmarshal(stdout.Bytes(), &payload) != nil || payload["enabled"] != enabled {
		p.t.Fatalf("recall: %d %s %s", code, stdout.String(), stderr.String())
	}
	return payload
}

// test_recall_does_not_import_urllib_request_ssl_or_tarfile
func TestRecallNeverReachesTheInstaller(t *testing.T) {
	p := newPerf(t)
	repo := p.initRepo("import-check-repo", repoSpec{files: map[string]string{"pkg/app.py": "ok = True\n"},
		origin: "https://github.com/example/import-check.git", originRefs: true})
	p.saveNote(repo, "Project note", "imports/project", "Stored in SQLite.", "", "")
	p.saveNote(repo, "Personal note", "imports/personal", "Personal SQLite.", "", "personal")
	p.invoke(repo, "## Goal\nVerify recall imports stay light.", true, "checkpoint")
	if payload := p.recallStaysLight(repo, true); payload["checkpoint"] != true || payload["notes"] != 2.0 {
		t.Fatalf("recall: %v", payload)
	}
}

// test_recall_outside_git_does_not_import_urllib_request_ssl_or_tarfile
func TestRecallOutsideGitNeverReachesTheInstaller(t *testing.T) {
	p := newPerf(t)
	outside := filepath.Join(p.base, "import-check-outside")
	os.Mkdir(outside, 0o755)
	p.recallStaysLight(outside, false)
}
