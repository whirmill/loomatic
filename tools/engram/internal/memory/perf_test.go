package memory

// tools/engram/tests/test_engram_recall_perf.py, part 1: recall's Git budget and its output pinned byte for byte.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const maxRecallGitCalls = 6

type perf struct {
	*kit
}

func newPerf(t *testing.T) *perf {
	k := newKit(t)
	home := filepath.Join(k.base, "home")
	os.Mkdir(home, 0o755)
	k.env = k.with("HOME="+home, "PI_ENGRAM_SYNC=manual")
	k.fakeInstall(k.root, "fixture")
	return &perf{k}
}

type repoSpec struct {
	files       map[string]string
	origin      string
	originRefs  bool
	branch      string
	noCommitted bool
}

// initRepo is the suite's init_repo.
func (p *perf) initRepo(name string, spec repoSpec) string {
	p.t.Helper()
	repo := filepath.Join(p.base, name)
	os.MkdirAll(repo, 0o755)
	branch := or(spec.branch, "main")
	p.git(repo, "init", "-q")
	p.git(repo, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	if spec.origin != "" {
		p.git(repo, "remote", "add", "origin", spec.origin)
	}
	if len(spec.files) > 0 {
		for rel, body := range spec.files {
			write(p.t, filepath.Join(repo, rel), body)
		}
		p.git(repo, "add", "-A")
		p.git(repo, "commit", "-q", "-m", "initial")
		if spec.originRefs {
			p.git(repo, "update-ref", "refs/remotes/origin/"+branch, "HEAD")
			p.git(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)
		}
	}
	return repo
}

func (p *perf) saveNote(cwd, title, topic, text, kind, scope string) m {
	p.t.Helper()
	return p.invoke(cwd, text, true, "save", "--title", title, "--topic", topic, "--evidence", "Synthetic test fixture",
		"--type", or(kind, "decision"), "--scope", or(scope, "project"), "--confirm")
}

// recordingGit is a directory whose git logs each call's arguments to log, then runs the real git.
func (p *perf) recordingGit() (string, string) {
	p.t.Helper()
	dir, log := filepath.Join(p.base, "git-wrapper"), filepath.Join(p.base, "git-wrapper.log")
	real, err := lookPath("git", gokitPath(p.env))
	if err != nil {
		p.t.Fatal(err)
	}
	write(p.t, filepath.Join(dir, "git"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\nexec '"+real+"' \"$@\"\n")
	os.Chmod(filepath.Join(dir, "git"), 0o755)
	return dir, log
}

func gokitPath(env []string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			return value
		}
	}
	return ""
}

// insertRows puts (type, title, topic, content, updated_at) rows into a store the CLI created.
func (p *perf) insertRows(cwd string, rows [][5]string, scope string) {
	p.t.Helper()
	info := storeInfo(p.root, p.repository(cwd, false), or(scope, "project"), false)
	var values [][]any
	for _, row := range rows {
		values = append(values, []any{info.Project, or(scope, "project"), row[0], row[1], row[3], row[2], row[4]})
	}
	sqlExecArgs(p.t, filepath.Join(info.Dir, "data/engram.db"), "INSERT INTO observations(project,scope,type,title,content,"+
		"topic_key,revision_count,updated_at) VALUES(?,?,?,?,?,?,1,?)", values...)
}

// test_recall_spawns_at_most_six_git_subprocesses
func TestRecallSpawnsAtMostSixGitSubprocesses(t *testing.T) {
	p := newPerf(t)
	repo := p.initRepo("ordinary-worktree", repoSpec{files: map[string]string{"pkg/app.py": "print('ok')\n", "README.md": "# fixture\n"},
		origin: "https://github.com/example/engram-recall-perf.git", originRefs: true})
	p.saveNote(repo, "Use SQLite read-only path", "arch/storage", "Recall reads metadata straight from SQLite.", "decision", "")
	p.saveNote(repo, "Keep recall concise", "prefs/output", "Prefer single-line summaries.", "preference", "personal")
	p.invoke(repo, "## Goal\nCut recall latency on session start.\n## Progress\nBaseline measured.", true, "checkpoint")
	dir, log := p.recordingGit()
	payload := p.invokeEnv(p.with("PATH="+dir+string(os.PathListSeparator)+gokitPath(p.env)), repo, "", true, "recall", "--source", "startup")
	if payload["enabled"] != true || payload["checkpoint"] != true || payload["notes"] != 2.0 {
		t.Fatalf("recall: %v", payload)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal("the recording git was not run")
	}
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(calls) < 1 || len(calls) > maxRecallGitCalls {
		t.Fatalf("%d git calls:\n%s", len(calls), data)
	}
}

// test_recall_output_matches_pinned_baseline_across_sources
func TestRecallOutputMatchesPinnedBaselineAcrossSources(t *testing.T) {
	p := newPerf(t)
	repo := p.initRepo("repo-main", repoSpec{files: map[string]string{"pkg/app.py": "print('ok')\n", "README.md": "# fixture\n"},
		origin: "https://github.com/example/engram-recall-perf.git", originRefs: true})
	p.saveNote(repo, "Use SQLite read-only path", "arch/storage", "Recall reads metadata straight from SQLite.\nSecond line stays hidden.", "decision", "")
	p.saveNote(repo, "Sequential git calls dominate startup", "git/batching", "Batch rev-parse queries into one call.\nExtra detail line.", "discovery", "")
	p.saveNote(repo, "Keep recall concise", "prefs/output", "Prefer single-line summaries.", "preference", "personal")
	p.invoke(repo, "## Goal\nCut recall latency on session start.\n## Progress\nMeasured sequential git calls.\nNext step is batching rev-parse.", true, "checkpoint")
	notes := "Durable notes, newest first (3 of 3; `agent-memory read <ref>` for full text):\n" +
		"- [discovery] Sequential git calls dominate startup (project:2, git/batching): Batch rev-parse queries into one call.\n" +
		"- [decision] Use SQLite read-only path (project:1, arch/storage): Recall reads metadata straight from SQLite.\n" +
		"- [preference] Keep recall concise (personal:1, prefs/output): Prefer single-line summaries."
	pointer := "Last checkpoint for this branch (project:3, fixture-002): Cut recall latency on session start.\n" +
		"Full text: `agent-memory read project:3`.\n"
	for _, test := range []struct{ source, text string }{
		{"startup", pointer + "\n" + notes},
		{"resume", pointer + "Measured sequential git calls.\nNext step is batching rev-parse.\n\n" + notes},
		{"compact", "Last checkpoint for this branch (project:3, fixture-002)\nFull text: `agent-memory read project:3`.\n\n" + notes},
	} {
		want := m{"enabled": true, "repository": "repo-main", "branch": "main", "notes": 3.0, "checkpoint": true,
			"sync_warning": nil, "memory_is_authority": false, "text": test.text, "context": Protocol + "\n\n" + test.text}
		if got := p.invoke(repo, "", true, "recall", "--source", test.source); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s:\n%v\nwant\n%v", test.source, got, want)
		}
	}
}

// test_recall_relevance_output_pins_branch_uncommitted_and_untracked_changes
func TestRecallRelevanceOutputPinsBranchUncommittedAndUntrackedChanges(t *testing.T) {
	p := newPerf(t)
	repo := p.initRepo("repo-relevance", repoSpec{files: map[string]string{"pkg/alpha.py": "a = 1\n", "docs/beta.md": "beta\n",
		"other.txt": "other\n"}, origin: "https://github.com/example/engram-relevance.git", originRefs: true})
	p.git(repo, "checkout", "-q", "-b", "feat/perf-check")
	write(t, filepath.Join(repo, "pkg/alpha.py"), "a = 2\n")
	p.git(repo, "commit", "-q", "-am", "update alpha")
	p.saveNote(repo, "Anchor note", "anchor/init", "Initializes the fixture store.", "decision", "")
	rows := [][5]string{
		{"decision", "Alpha module invariant", "pkg/alpha", "Keep pkg/alpha invariants intact.", "fixture-001"},
		{"discovery", "Beta doc caveat", "area/beta-doc", "Edit `docs/beta.md:3` carefully.", "fixture-002"},
		{"discovery", "Gamma untracked hint", "area/gamma-dir", "See `pkg/gamma.toml` layout.", "fixture-003"},
		{"decision", "Unrelated note", "area/zeta", "Nothing about these files.", "fixture-004"},
	}
	for index := range 60 {
		rows = append(rows, [5]string{"decision", fmt.Sprintf("Filler %02d", index), fmt.Sprintf("filler/item-%02d", index),
			fmt.Sprintf("Filler body %02d.", index), fmt.Sprintf("fixture-1%02d", index)})
	}
	p.insertRows(repo, rows, "")
	p.invoke(repo, "## Goal\nVerify relevance slots stay identical.", true, "checkpoint")
	committed := p.invoke(repo, "", true, "recall", "--source", "startup")
	if committed["enabled"] != true || committed["branch"] != "feat/perf-check" || committed["checkpoint"] != true || committed["notes"] != 65.0 ||
		!strings.Contains(committed["text"].(string), "On this branch's changed files (1 of 1):\n"+
			"- [decision] Alpha module invariant (project:2, pkg/alpha): Keep pkg/alpha invariants intact.") {
		t.Fatalf("committed: %v", committed)
	}
	write(t, filepath.Join(repo, "docs/beta.md"), "beta modified\n")
	uncommitted := p.invoke(repo, "", true, "recall", "--source", "startup")["text"].(string)
	if !strings.Contains(uncommitted, "On this branch's changed files (2 of 2):\n"+
		"- [discovery] Beta doc caveat (project:3, area/beta-doc): Edit `docs/beta.md:3` carefully.\n"+
		"- [decision] Alpha module invariant (project:2, pkg/alpha): Keep pkg/alpha invariants intact.") || strings.Contains(uncommitted, "Unrelated note") {
		t.Fatalf("uncommitted: %s", uncommitted)
	}
	p.git(repo, "checkout", "--", "docs/beta.md")
	p.git(repo, "checkout", "-q", "main")
	write(t, filepath.Join(repo, "pkg/gamma.toml"), "k = 1\n")
	untracked := p.invoke(repo, "", true, "recall", "--source", "startup")
	if untracked["branch"] != "main" || untracked["checkpoint"] != false || !strings.Contains(untracked["text"].(string),
		"On this branch's changed files (1 of 1):\n- [discovery] Gamma untracked hint (project:4, area/gamma-dir): See `pkg/gamma.toml` layout.") {
		t.Fatalf("untracked: %v", untracked)
	}
}
