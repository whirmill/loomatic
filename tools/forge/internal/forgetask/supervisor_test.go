package forgetask

// The former Python suite's (tools/forge/tests/test_forge_task.py, removed by #307) JobHoldingTests and
// SkillInvariantTests, and its repository post-merge command test, one to one. Its RemoteSupervisorTests ran on the
// legacy Python watchdog until the #311 cutover retired it; watchdog_test.go runs the same cases on the Go watchdog.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// jobHolding: finish's check before it removes a worktree, each backend's `mux-job status --json` the fake mux-job:
// absent mux-job and a backend whose tool is missing (exit 127) let it go on; a status that fails or answers garbage
// stops it.
type holdingCase struct {
	t          *testing.T
	base, tree string
	bin, spec  string
}

func newHolding(t *testing.T) *holdingCase {
	base := neutralDir(t)
	h := &holdingCase{t: t, base: base, bin: filepath.Join(base, "bin"), tree: filepath.Join(base, "wt-feat-x"),
		spec: filepath.Join(base, "spec.json")}
	must(t, os.MkdirAll(filepath.Join(h.tree, "src"), 0o755))
	must(t, os.MkdirAll(h.bin, 0o755))
	return h
}

type answer = jsonMap

func (h *holdingCase) holding(rex, herdr answer, installed bool) (string, error) {
	if installed {
		self, _ := os.Executable()
		_ = os.Symlink(self, filepath.Join(h.bin, "mux-job"))
	}
	missing := answer{"code": 127, "stdout": ""}
	if rex == nil {
		rex = missing
	}
	if herdr == nil {
		herdr = missing
	}
	writeJSON(h.spec, jsonMap{"rex": rex, "herdr": herdr})
	a := newApp(Deps{Environ: []string{"PATH=" + gokit.SystemPath(h.bin), "FAKE_MUX_JOB_SPEC=" + h.spec,
		fakesVariable + "=1"}})
	a.settings()
	return a.jobHolding(h.tree)
}

func (h *holdingCase) stopped(rex, herdr answer) string {
	h.t.Helper()
	_, err := h.holding(rex, herdr, true)
	var stop *Stop
	if !errors.As(err, &stop) {
		h.t.Fatalf("no Stop: the worktree would be removed (%v)", err)
	}
	return stop.Message
}

func jobs(rows ...any) answer {
	data, _ := json.Marshal(jsonMap{"jobs": rows})
	return answer{"code": 0, "stdout": string(data)}
}

func TestAbsentOrMissingMuxJobLetsFinishRemoveTheWorktree(t *testing.T) {
	h := newHolding(t)
	held, err := h.holding(nil, nil, false) // no mux-job on PATH: no job can run here
	must(t, err)
	equal(t, held, "")
	held, err = h.holding(nil, nil, true) // both backends' tools missing (exit 127)
	must(t, err)
	equal(t, held, "")
	held, err = h.holding(nil, jobs(jsonMap{"name": "old", "state": "done", "cwd": h.tree},
		jsonMap{"name": "far", "state": "running", "cwd": h.base}), true)
	must(t, err)
	equal(t, held, "")
}

func TestARunningJobInsideTheWorktreeHoldsIt(t *testing.T) {
	h := newHolding(t)
	held, err := h.holding(jobs(jsonMap{"name": "build", "state": "running", "cwd": filepath.Join(h.tree, "src")}), nil, true)
	must(t, err)
	equal(t, held, "mux-job build (rex, running in "+filepath.Join(h.tree, "src")+"; stop it with MUX_BACKEND=rex "+
		"mux-job stop build, or wait for it)")
}

// With loomux-job installed (#310) it asks that one, with both selection variables, and names it and the one it reads
// first in the description; mux-job only where that alone is installed (the cases above).
func TestARunningJobIsAskedOfLoomuxJobWhereItIsInstalled(t *testing.T) {
	h := newHolding(t)
	self, _ := os.Executable()
	must(t, os.Symlink(self, filepath.Join(h.bin, "loomux-job")))
	held, err := h.holding(nil, jobs(jsonMap{"name": "build", "state": "running", "cwd": h.tree}), false)
	must(t, err)
	equal(t, held, "loomux-job build (herdr, running in "+h.tree+"; stop it with LOOMUX_BACKEND=herdr "+
		"loomux-job stop build, or wait for it)")
}

func TestAFailingOrGarbageStatusKeepsTheWorktree(t *testing.T) {
	h := newHolding(t)
	kept := "the worktree was kept: rerun finish once mux-job status answers"
	for _, entry := range []struct {
		answer answer
		said   string
	}{{answer{"code": 1, "stdout": "", "stderr": "server down"}, "herdr: server down"},
		{answer{"code": 2, "stdout": ""}, "herdr: exit 2"},
		{answer{"code": 0, "stdout": "not json"}, "herdr: not json"},
		{answer{"code": 0, "stdout": "[]"}, "herdr: []"},
		{jobs("junk"), "herdr: "},
		{jobs(jsonMap{"name": "ok", "state": "done", "cwd": "/x"}, []any{"junk"}), "herdr: "}} {
		message := h.stopped(nil, entry.answer)
		contains(t, message, "cannot tell whether a mux-job uses "+h.tree+" (mux-job status, "+entry.said)
		contains(t, message, kept)
	}
}

// The skills keep authority and judgement; the command holds the mechanics. They call forge-task by name (the git
// component's Go command, #307), never the retired Python script.
func TestSkillsPointAtTheCommandAndKeepAuthorityLimits(t *testing.T) {
	root := repoRoot(t)
	forge, err := os.ReadFile(filepath.Join(root, "skills/forge-pr-workflow/SKILL.md"))
	must(t, err)
	finish, err := os.ReadFile(filepath.Join(root, "skills/finish-pr/SKILL.md"))
	must(t, err)
	for _, text := range []string{string(forge), string(finish)} {
		contains(t, text, "`forge-task finish")
		notContains(t, text, "forge_task.py")
		notContains(t, text, "python3")
	}
	contains(t, string(forge), "need separate authority")
	contains(t, string(finish), "mux-job run finish-pr-<pr> -- forge-task finish <pr> --head <sha>")
}

func TestRepositoryPolicyIsConfigWithoutAMirror(t *testing.T) {
	text, err := os.ReadFile(filepath.Join(repoRoot(t), ".agents/forge.toml"))
	must(t, err)
	data := parsePolicy(t, string(text))
	truth(t, !data.Has("mirror"))
	equal(t, get(get(data, "status"), "planned"), "Backlog")
}

func TestRepoPostMergeCommandRunsTheInstallerEntryPointWithoutAnyPython(t *testing.T) {
	// .agents/forge.toml's [post_merge].command runs installer/sync (#311: the Go installer's entry point) from the
	// checkout with the configuration-only sync's arguments, under sh and zsh, on a PATH without any python3 (it
	// replaced the recorded-Python command of fable-b #12, retired with the managed CPython).
	text, err := os.ReadFile(filepath.Join(repoRoot(t), ".agents/forge.toml"))
	must(t, err)
	command := get(get(parsePolicy(t, string(text)), "post_merge"), "command").(string)
	root := neutralDir(t)
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	marker := filepath.Join(root, "ran")
	must(t, os.MkdirAll(filepath.Join(repo, "installer"), 0o755))
	must(t, os.MkdirAll(home, 0o755))
	must(t, os.WriteFile(filepath.Join(repo, "installer/sync"), []byte("#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$@\" > "+
		shellQuote(marker)+"\n"), 0o755))
	env := []string{"HOME=" + home, "PATH=" + gokit.SystemPath()}
	for _, shell := range [][]string{{"sh", "-c", command}, {"zsh", "-f", "-c", command}} {
		if _, err := exec.LookPath(shell[0]); err != nil {
			continue
		}
		_ = os.Remove(marker)
		run := exec.Command(shell[0], shell[1:]...)
		run.Dir, run.Env = repo, env
		output, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("[post_merge].command failed under %s: %v: %s", shell[0], err, output)
		}
		data, err := os.ReadFile(marker)
		must(t, err)
		resolved, _ := filepath.EvalSymlinks(repo)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) == 0 || (lines[0] != repo && lines[0] != resolved) {
			t.Fatalf("ran in %q", lines)
		}
		equal(t, lines[1:], []string{"install", "--yes", "--skip-dependency-install"})
	}
	notContains(t, command, "python")
}

func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }
