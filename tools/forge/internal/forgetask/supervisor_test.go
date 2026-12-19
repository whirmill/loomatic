package forgetask

// The former Python suite's (tools/forge/tests/test_forge_task.py, removed by #307) JobHoldingTests,
// RemoteSupervisorTests and SkillInvariantTests, and its repository post-merge command test, one to one.
// RemoteSupervisorTests run on the legacy Python watchdog finish still sends to a machine without the Go one (until
// stages 7+8); watchdog_test.go runs the same cases on the Go watchdog.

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

// supervisorHarness runs RemoteSupervisorTests' Python cases against the legacy supervisor source this package ships
// (argv[1]: that source's file; argv[2]: the case): that watchdog is Python that runs on a machine without the Go one,
// so its own tests stay Python, run by the Go suite on exactly the bytes forge-task sends.
const supervisorHarness = `
import json, signal, subprocess, sys, tempfile, unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

SOURCE = Path(sys.argv[1]).read_text()


class RemoteSupervisorTests(unittest.TestCase):
    sha = "a" * 40
    own_row = b"10 10 Ss\n"
    live_row = b"30 20 S\n"
    zombie_row = b"30 20 Z+\n"

    def setUp(self):
        self.remote = {"__name__": "fake_supervisor"}
        exec(SOURCE, self.remote)
        self.now = 0.0
        self.anchor, self.child = mock.Mock(pid=20), mock.Mock()
        self.process = mock.Mock(wraps=subprocess, TimeoutExpired=subprocess.TimeoutExpired,
                                 SubprocessError=subprocess.SubprocessError,
                                 run=mock.Mock(), Popen=mock.Mock(side_effect=[self.anchor, self.child]))
        self.killpg = mock.Mock(side_effect=self.check_anchor_pinned)
        home = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.remote.update(
            os=SimpleNamespace(getpid=lambda: 10, getpgrp=lambda: 10, killpg=self.killpg),
            subprocess=self.process,
            signal=SimpleNamespace(signal=mock.Mock(), SIGCHLD=signal.SIGCHLD, SIG_DFL=signal.SIG_DFL,
                                   SIGTERM=signal.SIGTERM, SIGKILL=signal.SIGKILL),
            time=SimpleNamespace(monotonic=lambda: self.now, sleep=self.advance),
            sys=SimpleNamespace(argv=["-c", json.dumps([self.sha, ["."], "command", 900, 60])],
                                version_info=sys.version_info, executable=sys.executable),
            Path=SimpleNamespace(home=lambda: home),
        )

    def advance(self, seconds):
        self.assertGreaterEqual(seconds, 0)
        self.now += seconds

    def check_anchor_pinned(self, pgid, sig):
        self.assertEqual(pgid, self.anchor.pid)
        self.anchor.wait.assert_not_called()
        self.anchor.poll.assert_not_called()
        self.anchor.kill.assert_not_called()

    def observe(self, *snapshots):
        results = iter(snapshots)

        def ps(argv, *, timeout, **kwargs):
            self.assertEqual(argv[0], "ps")
            self.assertEqual(timeout, 1)
            self.advance(0.25)
            snapshot = next(results)
            if isinstance(snapshot, Exception):
                raise snapshot
            return subprocess.CompletedProcess(argv, 0, stdout=snapshot)

        self.process.run.side_effect = ps

    def test_command_returning_at_deadline_keeps_its_exit_status(self):
        def finished(*, timeout):
            self.advance(timeout)
            return 17

        self.child.wait.side_effect = finished
        self.observe(self.own_row + b"20 20 S\n" + self.zombie_row)
        self.assertEqual(self.remote["supervise"](".", "command", 900, 60, None), "exit 17")
        self.assertEqual(self.now, 900.25)
        self.process.run.assert_called_once()
        self.killpg.assert_not_called()

    def test_live_descendant_at_deadline_is_signalled_with_anchor_pinned(self):
        def finished(*, timeout):
            self.advance(timeout)
            return 0

        self.child.wait.side_effect = finished
        live = self.own_row + self.live_row
        self.observe(live, live, self.own_row + self.zombie_row)
        self.assertEqual(self.remote["supervise"](".", "command", 900, 0.25, None), "timeout-kill")
        self.assertEqual(self.killpg.call_args_list, [mock.call(20, signal.SIGTERM), mock.call(20, signal.SIGKILL)])
        self.assertEqual(self.process.Popen.call_args_list[1].kwargs["process_group"], 20)

    def test_observer_lost_after_child_exit_does_not_poll_until_deadline(self):
        self.child.wait.return_value = 0
        self.observe(OSError("private ps diagnostics"))
        self.assertEqual(self.remote["supervise"](".", "command", 900, 60, None), "observation-lost")
        self.assertEqual(self.now, 60.25)
        self.process.run.assert_called_once()
        self.assertEqual(self.killpg.call_args_list, [mock.call(20, signal.SIGTERM), mock.call(20, signal.SIGKILL)])

    def test_observer_lost_during_term_grace_does_not_confirm_stop(self):
        def timed_out(*, timeout):
            self.advance(timeout)
            raise subprocess.TimeoutExpired("command", timeout)

        self.child.wait.side_effect = timed_out
        self.observe(b"incomplete snapshot\n")
        self.assertEqual(self.remote["supervise"](".", "command", 900, 60, None), "timeout-observation-lost")
        self.assertEqual(self.now, 960)
        self.process.run.assert_called_once()
        self.assertEqual(self.killpg.call_args_list, [mock.call(20, signal.SIGTERM), mock.call(20, signal.SIGKILL)])

    def test_preflight_rejects_failed_or_invalid_ps_without_launching(self):
        for invalid in (FileNotFoundError("ps"), subprocess.TimeoutExpired("ps", 1), b"", self.live_row,
                        self.own_row + b"30 20 INVALID\n"):
            with self.subTest(invalid=invalid):
                def ps(argv, **kwargs):
                    if argv[0] == "git":
                        return subprocess.CompletedProcess(argv, 0, stdout=self.sha.encode())
                    self.assertEqual(kwargs["timeout"], 1)
                    if isinstance(invalid, Exception):
                        raise invalid
                    return subprocess.CompletedProcess(argv, 0, stdout=invalid)

                self.process.run.side_effect = ps
                self.assertEqual(self.remote["main"](), "observation-unavailable")
                self.process.Popen.assert_not_called()
                self.killpg.assert_not_called()

    def test_log_footer_failure_preserves_status(self):
        # The supervisor's half of test_log_footer_failure_preserves_status_and_uses_a_fixed_warning: what main()
        # reports for each footer failure, printed for the Go half (machinePostMerge's summary of it).
        self.process.run.return_value = subprocess.CompletedProcess([], 0, stdout=self.sha.encode())
        self.remote["process_snapshot"] = mock.Mock(return_value=[self.own_row.split()])
        observed = []
        for status in ("exit 3", "timeout-term"):
            for operation in ("write", "__exit__"):  # close also flushes the buffered footer
                out = mock.MagicMock()
                out.__enter__.return_value = out
                getattr(out, operation).side_effect = OSError("private log diagnostics")
                self.remote.update(open=mock.Mock(return_value=out), supervise=mock.Mock(return_value=status))
                observed.append([status, operation, self.remote["main"]()])
        print("OBSERVED " + json.dumps(observed))


if __name__ == "__main__":
    case = sys.argv[2]
    result = unittest.TextTestRunner(stream=sys.stderr, verbosity=0).run(RemoteSupervisorTests(case))
    sys.exit(0 if result.wasSuccessful() else 1)
`

// supervisorCase runs one Python case of the harness on remotePostMerge and returns its stdout.
func supervisorCase(t *testing.T, name string) string {
	t.Helper()
	needPython(t)
	dir := neutralDir(t)
	source := filepath.Join(dir, "supervisor.py")
	must(t, os.WriteFile(source, []byte(remotePostMerge), 0o600))
	harness := filepath.Join(dir, "harness.py")
	must(t, os.WriteFile(harness, []byte(supervisorHarness), 0o600))
	command := exec.Command(remotePython, "-I", harness, source, name)
	command.Dir = dir
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, stderr.String())
	}
	return stdout.String()
}

func TestCommandReturningAtDeadlineKeepsItsExitStatus(t *testing.T) {
	supervisorCase(t, "test_command_returning_at_deadline_keeps_its_exit_status")
}

func TestLiveDescendantAtDeadlineIsSignalledWithAnchorPinned(t *testing.T) {
	supervisorCase(t, "test_live_descendant_at_deadline_is_signalled_with_anchor_pinned")
}

func TestObserverLostAfterChildExitDoesNotPollUntilDeadline(t *testing.T) {
	supervisorCase(t, "test_observer_lost_after_child_exit_does_not_poll_until_deadline")
}

func TestObserverLostDuringTermGraceDoesNotConfirmStop(t *testing.T) {
	supervisorCase(t, "test_observer_lost_during_term_grace_does_not_confirm_stop")
}

func TestPreflightRejectsFailedOrInvalidPSWithoutLaunching(t *testing.T) {
	supervisorCase(t, "test_preflight_rejects_failed_or_invalid_ps_without_launching")
}

func TestLogFooterFailurePreservesStatusAndUsesAFixedWarning(t *testing.T) {
	output := supervisorCase(t, "test_log_footer_failure_preserves_status")
	_, data, found := strings.Cut(output, "OBSERVED ")
	truth(t, found, output)
	var observed [][3]string
	must(t, json.Unmarshal([]byte(strings.TrimSpace(data)), &observed))
	equal(t, len(observed), 4)
	want := map[string]string{"exit 3": "failed (exit 3)", "timeout-term": "was stopped (SIGTERM)"}
	sha := strings.Repeat("a", 40)
	for _, entry := range observed {
		status, got := entry[0], entry[2]
		equal(t, got, status+" log-warning", entry)
		a := newApp(Deps{Environ: []string{"HOME=/nonexistent"}})
		a.settings()
		a.sshHook = func(string, string, float64) (*result, error) {
			return &result{0, "private login output\nforge-task-post-merge " + got + "\n", "private transport output"}, nil
		}
		summary := a.machinePostMerge("fake", []string{"."}, sha, PostMerge{"command", 900})
		contains(t, summary, want[status])
		truth(t, strings.HasSuffix(summary, " (status footer may be incomplete)"), summary)
		notContains(t, summary, "private")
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

func TestRepoPostMergeCommandUsesRecordedPythonWhenPathPython3IsOld(t *testing.T) {
	// Regression (fable-b #12): .agents/forge.toml's [post_merge].command prefers ~/.local/lib/loomatic/python3 over
	// an older python3 on PATH, and falls back to PATH's python3 when no recorded interpreter exists.
	needPython(t)
	text, err := os.ReadFile(filepath.Join(repoRoot(t), ".agents/forge.toml"))
	must(t, err)
	command := get(get(parsePolicy(t, string(text)), "post_merge"), "command").(string)
	root := neutralDir(t)
	repo, home, fakeBin := filepath.Join(root, "repo"), filepath.Join(root, "home"), filepath.Join(root, "bin")
	marker := filepath.Join(root, "ran.json")
	must(t, os.MkdirAll(filepath.Join(repo, "installer"), 0o755))
	must(t, os.MkdirAll(fakeBin, 0o755))
	must(t, os.WriteFile(filepath.Join(repo, "installer/sync.py"), []byte("import json, sys\nfrom pathlib import Path\n"+
		"Path("+pyStringLiteral(marker)+").write_text(json.dumps({'exe': sys.executable, 'argv': sys.argv[1:]}))\n"), 0o644))
	recorded := filepath.Join(home, ".local/lib/loomatic/python3")
	must(t, os.MkdirAll(filepath.Dir(recorded), 0o755))
	must(t, os.Symlink(remotePython, recorded))
	old := filepath.Join(fakeBin, "python3")
	must(t, os.WriteFile(old, []byte("#!/bin/sh\necho 'Python 3.9 lacks tomllib' >&2\nexit 1\n"), 0o755))
	env := []string{"HOME=" + home, "PATH=" + gokit.SystemPath(fakeBin)}
	want, _ := filepath.EvalSymlinks(remotePython)
	for _, shell := range [][]string{{"sh", "-c", command}, {"zsh", "-f", "-c", command}} {
		if _, err := exec.LookPath(shell[0]); err != nil {
			continue
		}
		_ = os.Remove(marker)
		run := exec.Command(shell[0], shell[1:]...)
		run.Dir, run.Env = repo, env
		output, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("[post_merge].command failed under %s with old PATH python3: %v: %s", shell[0], err, output)
		}
		var ran struct {
			Exe  string   `json:"exe"`
			Argv []string `json:"argv"`
		}
		data, err := os.ReadFile(marker)
		must(t, err)
		must(t, json.Unmarshal(data, &ran))
		exe, _ := filepath.EvalSymlinks(ran.Exe)
		equal(t, exe, want)
		equal(t, ran.Argv, []string{"install", "--yes", "--skip-dependency-install"})
	}
	// Fallback when no recorded interpreter exists: python3 on PATH.
	must(t, os.Remove(recorded))
	must(t, os.Remove(old))
	must(t, os.Symlink(remotePython, old))
	_ = os.Remove(marker)
	run := exec.Command("sh", "-c", command)
	run.Dir, run.Env = repo, env
	output, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("fallback: %v: %s", err, output)
	}
	truth(t, fileExists(marker))
}

func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }

// pyStringLiteral is a Python string literal of text (repr of a str).
func pyStringLiteral(text string) string { return repr(text) }
