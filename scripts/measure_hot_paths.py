#!/usr/bin/env python3
"""Measure Loomatic's Python hot paths: a baseline for before/after performance work (#92).

Everything runs in temporary homes and temporary Git repositories built from the test fixtures
(test_lane_exec_guard's Sandbox and Repos, test_lane_core's LifecycleTestCase, measure_engram_recall's
synthetic Engram store); the caller's lane, Rex, Herdr, Git and Engram environment is removed first, so the
real ~/.local/state/lane, the real Engram stores and real lanes are never read or touched. The Engram core is
a copy of the installed one (or --core PATH), used read-only.

Measurements (--only NAME, repeatable; default: all):

  git-direct         git rev-parse HEAD with no lane shims on PATH (the baseline)
  git-shim-fast      the same through the lane's git shim: its pure-shell fast path, no Python
  git-shim-guarded   the same with GIT_EDITOR=ed (not on the shim's plain-editor list), which sends the shim to the Python exec check (allowed)
  git-shim-refused   git push to a non-owning remote through the shim: refused by the exec check (exit 1)
  push-direct        a full git push to a local bare remote, outside a lane
  push-lane          the same push inside the lane: exec check plus the config-based pre-push guard
  pre-push-hook      the lane's pre-push hook command alone (lane_authority.py pre-push) on a pending update, with
                     the PATH git gives a hook (its exec-path first, ahead of the lane shims)
  engram-interpreter interpreter start (python -c pass)
  engram-imports     interpreter start plus importing the agent-memory CLI (engram_memory)
  engram-git         the recall's git calls in process (repository(recall=True), check_root() and changed_files(), as the CLI's recall)
  engram-core        the recall's locked core call in process (locked_command, root lock included)
  engram-cli         agent-memory recall through its launcher (a whole CLI run)
  engram-hook        agent-memory-hook on a SessionStart payload (the hook plus the CLI it starts)
  lane-status        lane status --json against a fake Herdr and an empty temporary lane state dir

Each measurement reports the median and p90 wall time of --repeat runs after --warmup unrecorded runs, and
the git processes one run starts through PATH (counted in one extra run, outside the timings, by a
`git` wrapper placed ahead of the real one; git's own internal helpers are not counted). A hook git runs
finds git through the exec-path git puts first on its PATH: push-lane's counting run alone points
GIT_EXEC_PATH at a copy of it whose `git` is a counting wrapper that skips git's own helper calls, so the
pre-push guard's git calls are counted too. A
measurement whose prerequisite is missing is reported as skipped with the reason; one whose command does
not behave as expected is reported as an error (exit 1). Nothing here compares a duration to a threshold.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import shlex
import shutil
import statistics
import subprocess
import sys
import sysconfig
import tempfile
import time
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / "scripts"
GUARD = ROOT / "mux/lib/lane_authority.py"
LANE_TOOL = ROOT / "mux/bin/lane"
ENGRAM_CLI = ROOT / "pi/.pi/agent/packages/engram-memory/cli"
ENGRAM_HOOK = ROOT / "engram/hooks/agent-memory-hook"
ENGRAM_LAUNCHER = ROOT / "engram/bin/agent-memory"
COUNT_LOG = "HOT_PATH_GIT_LOG"  # not GIT_*: Engram's git helper drops those
# The caller's environment that would route a measurement to real state: a lane's markers, shims and git hook,
# the multiplexers, the gate's and Engram's settings, and the XDG directories.
SCRUBBED_PREFIXES = ("LOOMATIC_", "DOTFILES_", "GIT_", "REX_", "HERDR_", "LANE_", "MUX_", "PI_ENGRAM", "XDG_",
                     "CLAUDE_", "CODEX_", "ANTIGRAVITY_", "PYTHON", "KUBECONFIG", "HELM_", "BASH_ENV", "ENV",
                     "ZDOTDIR")
# Exact keys the lane shim reads as git's editor, pager or askpass: a caller's value off its plain list (e.g.
# PAGER="less -FRX") would send git-shim-fast to the Python exec check.
SCRUBBED_KEYS = ("EDITOR", "VISUAL", "PAGER", "SSH_ASKPASS")
GIT_IDENTITY = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_AUTHOR_NAME": "bench",
                "GIT_AUTHOR_EMAIL": "bench@example.invalid", "GIT_COMMITTER_NAME": "bench",
                "GIT_COMMITTER_EMAIL": "bench@example.invalid", "GIT_TERMINAL_PROMPT": "0"}

MEASUREMENTS: dict[str, tuple[str, str]] = {
    "git-direct": ("lane", "git rev-parse HEAD, no lane shims on PATH"),
    "git-shim-fast": ("lane", "git rev-parse HEAD through the lane shim's shell fast path"),
    "git-shim-guarded": ("lane", "GIT_EDITOR=ed git rev-parse HEAD through the shim's Python exec check (allowed)"),
    "git-shim-refused": ("lane", "git push to a non-owning remote, refused by the shim's exec check"),
    "push-direct": ("lane", "git push of one new commit to a local bare remote, outside a lane"),
    "push-lane": ("lane", "the same push in the lane: exec check plus the pre-push guard (its git calls counted)"),
    "pre-push-hook": ("lane", "the lane's pre-push hook command alone, on a pending update, with a hook's PATH"),
    "engram-interpreter": ("engram", "interpreter start: python -c pass"),
    "engram-imports": ("engram", "interpreter start plus import engram_memory"),
    "engram-git": ("engram", "recall's git calls in process: repository(recall=True), check_root() and changed_files()"),
    "engram-core": ("engram", "recall's locked core call in process: locked_command()"),
    "engram-cli": ("engram", "agent-memory recall through its launcher"),
    "engram-hook": ("engram", "agent-memory-hook SessionStart (hook plus the CLI it starts)"),
    "lane-status": ("lane-status", "lane status --json, fake Herdr, empty temporary lane state"),
}
NEEDS_CORE = ("engram-core", "engram-cli", "engram-hook")


class MeasurementError(Exception):
    """A measured command did not behave as expected (not a timing: nothing here is a threshold)."""


@dataclass
class Result:
    name: str
    description: str
    status: str = "ok"  # ok, skipped or error
    reason: str | None = None
    samples_ms: list[float] = field(default_factory=list)
    git_processes: int | None = None
    git_calls: list[str] = field(default_factory=list)
    details: dict[str, Any] = field(default_factory=dict)

    def summary(self) -> dict[str, Any]:
        median = p90 = None
        if self.samples_ms:
            median = round(statistics.median(self.samples_ms), 2)
            p90 = round(percentile(self.samples_ms, 90), 2)
        return {"name": self.name, "description": self.description, "status": self.status, "reason": self.reason,
                "runs": len(self.samples_ms), "median_ms": median, "p90_ms": p90,
                "samples_ms": [round(value, 2) for value in self.samples_ms], "git_processes": self.git_processes,
                "git_calls": self.git_calls, "details": self.details}


def percentile(values: list[float], pct: int) -> float:
    """The pct-th percentile, linear between the closest ranks (the value itself for a single sample)."""
    if len(values) == 1:
        return values[0]
    return statistics.quantiles(values, n=100, method="inclusive")[pct - 1]


def clean_environment(home: Path, path: str) -> dict[str, str]:
    """os.environ without anything that routes to real lanes, multiplexers, Git hooks or Engram stores."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(SCRUBBED_PREFIXES) and key not in SCRUBBED_KEYS}
    env.update(HOME=str(home), PATH=path, XDG_STATE_HOME=str(home / ".local/state"),
               XDG_CONFIG_HOME=str(home / ".config"), XDG_DATA_HOME=str(home / ".local/share"),
               XDG_CACHE_HOME=str(home / ".cache"))
    return env


class GitCounter:
    """A `git` wrapper on PATH that logs each argv and execs the real git."""

    def __init__(self, base: Path, real_git: str) -> None:
        self.base = base
        self.real_git = real_git
        self.dir = base / "count-git"
        self.dir.mkdir()
        self.log = base / "git-calls.log"
        wrapper = self.dir / "git"
        wrapper.write_text(f'#!/bin/sh\nprintf \'%s\\n\' "$*" >> "${COUNT_LOG}"\nexec {shlex.quote(real_git)} "$@"\n')
        wrapper.chmod(0o755)
        self.exec_dir: Path | None = None

    def env(self, env: dict[str, str], before: str) -> dict[str, str]:
        """ENV with the wrapper just ahead of the PATH entry `before` (the real git's directory)."""
        entries = env["PATH"].split(os.pathsep)
        index = entries.index(before)
        return {**env, "PATH": os.pathsep.join([*entries[:index], str(self.dir), *entries[index:]]),
                COUNT_LOG: str(self.log)}

    def exec_path_env(self, env: dict[str, str]) -> dict[str, str]:
        """ENV for a counting run whose git hooks' git calls are counted as well: GIT_EXEC_PATH is a copy of the real
        exec-path (every entry an absolute symlink, so git-remote-* and the other helpers still resolve) whose `git`
        is the counting wrapper; git puts it first on a hook's PATH. Never used for a timed run."""
        if self.exec_dir is None:
            real = subprocess.run([self.real_git, "--exec-path"], capture_output=True, text=True, check=True,
                                  env={key: value for key, value in env.items() if key != "GIT_EXEC_PATH"}
                                  ).stdout.strip()
            self.exec_dir = self.base / "count-exec-path"
            self.exec_dir.mkdir()
            for entry in Path(real).iterdir():
                if entry.name != "git":
                    (self.exec_dir / entry.name).symlink_to(os.path.realpath(entry))
            # Called by git itself (a helper such as pack-objects, whose parent is git): not counted, as in the
            # other runs; called by a hook (its parent the hook's program): counted.
            wrapper = self.exec_dir / "git"
            wrapper.write_text(f'#!/bin/sh\n_parent=$(ps -o comm= -p "$PPID" 2>/dev/null)\n'
                               f'case "${{_parent##*/}}" in git|git-*) ;; *) printf \'%s\\n\' "$*" >> "${COUNT_LOG}" ;; esac\n'
                               f'exec {shlex.quote(self.real_git)} "$@"\n')
            wrapper.chmod(0o755)
        return {**env, "GIT_EXEC_PATH": str(self.exec_dir)}

    def count(self, run: Callable[[], None]) -> tuple[int, list[str]]:
        self.log.write_text("")
        run()
        calls = self.log.read_text().splitlines()
        return len(calls), [subcommand(call) for call in calls]


def subcommand(argv: str) -> str:
    """git's subcommand and its first argument, without the global options before them (-C DIR, -c K=V, ...)."""
    words, index = argv.split(), 0
    while index < len(words) and words[index].startswith("-"):
        index += 2 if words[index] in ("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env") else 1
    return " ".join(words[index:index + 2])


Step = Callable[[], None]


def sample(result: Result, run: Step, warmup: int, repeat: int, before: Step | None = None,
           after: Step | None = None) -> None:
    """Time run() only: before() (setup) and after() (a check of what it did) stay outside the timing."""
    for index in range(warmup + repeat):
        if before:
            before()
        start = time.perf_counter()
        run()
        elapsed = (time.perf_counter() - start) * 1000
        if after:
            after()
        if index >= warmup:
            result.samples_ms.append(elapsed)


def run_checked(argv: list[str], env: dict[str, str], cwd: Path, *, code: int = 0, stdin: str = "",
                expect: str | None = None) -> subprocess.CompletedProcess[str]:
    """Run argv; MeasurementError unless it exits `code` (and prints `expect` on stdout or stderr)."""
    done = subprocess.run(argv, env=env, cwd=cwd, input=stdin, capture_output=True, text=True, timeout=120,
                          check=False)
    if done.returncode != code or (expect is not None and expect not in done.stdout + done.stderr):
        tail = (done.stderr or done.stdout).strip().splitlines()[-3:]
        raise MeasurementError(f"{' '.join(argv[:4])}: exit {done.returncode}, expected {code}"
                               + (f" and {expect!r}" if expect else "") + f": {' / '.join(tail)}")
    return done


def measure_one(result: Result, counter: GitCounter | None, run: Callable[[dict[str, str] | None], None],
                warmup: int, repeat: int, before: Step | None = None, after: Step | None = None) -> None:
    """Time run(None) over the repeats, then count git processes in one run(counted env) when a counter is given."""
    try:
        sample(result, lambda: run(None), warmup, repeat, before, after)
        if counter is not None:
            if before:
                before()
            result.git_processes, result.git_calls = counter.count(lambda: run({}))
            if after:
                after()
    except (MeasurementError, OSError, subprocess.SubprocessError, ValueError) as error:
        result.status, result.reason = "error", str(error)


# ---------------------------------------------------------------- lane guard


def lane_group(selected: list[str], base: Path, warmup: int, repeat: int, results: dict[str, Result]) -> None:
    try:
        import test_lane_exec_guard as fixtures
    except Exception as error:  # noqa: BLE001 - any import failure is the skip reason
        skip_all(selected, results, f"lane guard fixtures unavailable: {error}")
        return
    if not fixtures.REAL_GIT:
        skip_all(selected, results, "no git on PATH")
        return
    box = fixtures.Sandbox(base)
    repos = fixtures.Repos(base / "repos")
    counter = GitCounter(base, os.path.realpath(fixtures.REAL_GIT))
    real_dir = str(box.gitdir)
    lane_env = box.env()  # lane-x with no capability, its record and pre-push hook as lane start writes them
    plain_env = box.env(lane=False, PATH=box.path(shims=False))
    work = repos.work

    def git(env: dict[str, str], *args: str, code: int = 0, expect: str | None = None, hooks: bool = False,
            **extra: str) -> Callable[[dict[str, str] | None], None]:
        """hooks: the counting run also counts the git calls of the hooks git runs (counter.exec_path_env)."""
        def run(counted: dict[str, str] | None) -> None:
            chosen = {**env, **extra}
            if counted is not None:
                chosen = counter.env(chosen, real_dir)
                if hooks:
                    chosen = counter.exec_path_env(chosen)
            run_checked(["git", *args], chosen, work, code=code, expect=expect)
        return run

    counter_commits = iter(range(1_000_000))

    def new_commit() -> None:
        repos.commit(f"bench {next(counter_commits)}")

    def landed() -> None:
        if repos.remote_head("origin", "feat/x") != repos.git("rev-parse", "HEAD").stdout.strip():
            raise MeasurementError("the push did not update origin/feat/x")

    update = {"line": ""}

    def pending_update() -> None:
        """The ref update git would hand the hook: a local commit not pushed yet (made now, untimed, when the pushes
        measured before left none), over origin's."""
        local = repos.git("rev-parse", "HEAD").stdout.strip()
        remote = repos.remote_head("origin", "feat/x") or "0" * 40
        if local == remote:
            new_commit()
            local = repos.git("rev-parse", "HEAD").stdout.strip()
        update["line"] = f"refs/heads/feat/x {local} refs/heads/feat/x {remote}\n"

    # The PATH git gives a hook: its exec-path ahead of the pusher's PATH (the lane shims), so the hook's own git
    # calls reach the real git directly, not through the shim.
    exec_path = run_checked([str(box.gitdir / "git"), "--exec-path"], plain_env, work).stdout.strip()
    hook_env = {**lane_env, "PATH": os.pathsep.join([exec_path, lane_env["PATH"]])}

    def hook(counted: dict[str, str] | None) -> None:
        env = counter.env(hook_env, exec_path) if counted is not None else hook_env
        run_checked([sys.executable, "-I", "-B", str(GUARD), "pre-push", "origin", str(repos.bare["origin"])], env,
                    work, stdin=update["line"])

    push_origin = ("push", "-q", "origin", "feat/x")
    plans: dict[str, tuple[Callable[[dict[str, str] | None], None], Step | None, Step | None]] = {
        "git-direct": (git(plain_env, "rev-parse", "HEAD"), None, None),
        "git-shim-fast": (git(lane_env, "rev-parse", "HEAD"), None, None),
        "git-shim-guarded": (git(lane_env, "rev-parse", "HEAD", GIT_EDITOR="ed"), None, None),
        "git-shim-refused": (git(lane_env, "push", "-q", "backup", "feat/x", code=1,
                                 expect="lacks the push-mirror capability"), None, None),
        "push-direct": (git(plain_env, *push_origin), new_commit, landed),
        "push-lane": (git(lane_env, *push_origin, hooks=True), new_commit, landed),
        "pre-push-hook": (hook, pending_update, None),
    }
    for name in selected:
        run, before, after = plans[name]
        measure_one(results[name], counter, run, warmup, repeat, before, after)
    if "git-shim-guarded" in results:
        results["git-shim-guarded"].details["why_guarded"] = "GIT_EDITOR=ed is not on the shim's plain-editor list"


# ---------------------------------------------------------------- Engram


def engram_group(selected: list[str], base: Path, warmup: int, repeat: int, results: dict[str, Result],
                 core: Path | None, notes: int) -> None:
    try:
        import measure_engram_recall as recall_bench
    except Exception as error:  # noqa: BLE001 - any import failure is the skip reason
        skip_all(selected, results, f"Engram CLI modules unavailable: {error}")
        return
    memory = recall_bench.memory
    real_git = shutil.which("git")
    if real_git is None:
        skip_all(selected, results, "no git on PATH")
        return
    home = base / "engram-home"
    home.mkdir()
    python = home / ".local/lib/loomatic/python3"  # what the agent-memory launcher runs
    python.parent.mkdir(parents=True)
    python.symlink_to(sys.executable)
    installed = home / ".local/share/agent-memory"  # where the hook finds the CLI, as the bootstrap installs it
    shutil.copytree(ENGRAM_CLI, installed, ignore=shutil.ignore_patterns("__pycache__"))
    root = home / ".local/share/pi-engram-memory"
    real_dir = base / "engram-git"
    real_dir.mkdir()
    (real_dir / "git").symlink_to(os.path.realpath(real_git))
    from gate_python import system_path

    env = clean_environment(home, system_path(real_dir))
    env.update(PI_ENGRAM_HOME=str(root), PI_ENGRAM_SYNC="manual")
    counter = GitCounter(base, os.path.realpath(real_git))
    setup_env = {**env, **GIT_IDENTITY}
    origin, checkout = base / "engram-origin.git", base / "engram-checkout"

    def setup_git(*args: str, cwd: Path = base) -> None:
        subprocess.run([real_git, *args], cwd=cwd, env=setup_env, capture_output=True, check=True)

    setup_git("init", "-q", "--bare", "-b", "main", str(origin))
    setup_git("clone", "-q", str(origin), str(checkout))
    (checkout / "README.md").write_text("bench\n")
    setup_git("add", ".", cwd=checkout)
    setup_git("commit", "-qm", "init", cwd=checkout)
    setup_git("push", "-q", "origin", "HEAD:main", cwd=checkout)
    setup_git("remote", "set-head", "origin", "main", cwd=checkout)
    setup_git("switch", "-q", "-c", "feat/bench", cwd=checkout)
    (checkout / "changed.py").write_text("x = 1\n")
    setup_git("add", ".", cwd=checkout)
    setup_git("commit", "-qm", "change", cwd=checkout)
    (checkout / "untracked.txt").write_text("u\n")

    have_core = core is not None and core.is_file()
    with mock.patch.dict(os.environ, env, clear=True):
        memory.check_root(root)
        repo = memory.repository(checkout)
        if have_core:
            assert core is not None
            recall_bench.install_core(root, core)
            recall_bench.populate(root, repo, notes, base)
    for name in selected:
        if name in NEEDS_CORE and not have_core:
            results[name].status = "skipped"
            results[name].reason = f"no Engram core binary at {core} (pass --core PATH)" if core else \
                "no Engram core binary found (pass --core PATH)"
    namespace = argparse.Namespace(command="recall", source="startup")

    def in_process(call: Callable[[], Any]) -> Callable[[dict[str, str] | None], None]:
        def run(counted: dict[str, str] | None) -> None:
            chosen = counter.env(env, str(real_dir)) if counted is not None else env
            with mock.patch.dict(os.environ, chosen, clear=True):
                call()
        return run

    changed: list[str] = []

    def git_phase() -> None:
        nonlocal changed
        found = memory.repository(checkout, recall=True)  # what the CLI's recall asks (engram_app.commands.execute)
        memory.check_root(root, found)  # the recall's root check: at most one git call (engram_app.commands.execute)
        changed = memory.changed_files(found)

    def core_phase() -> None:
        value = memory.locked_command(namespace, root, repo, changed)
        if not isinstance(value, dict) or not value.get("enabled"):
            raise MeasurementError(f"locked recall returned {str(value)[:120]}")

    def subprocess_run(argv: list[str], *, stdin: str = "", expect: str | None = None
                       ) -> Callable[[dict[str, str] | None], None]:
        def run(counted: dict[str, str] | None) -> None:
            chosen = counter.env(env, str(real_dir)) if counted is not None else env
            run_checked(argv, chosen, checkout, stdin=stdin, expect=expect)
        return run

    payload = json.dumps({"hook_event_name": "SessionStart", "source": "startup", "cwd": str(checkout)})
    plans: dict[str, Callable[[dict[str, str] | None], None]] = {
        "engram-interpreter": subprocess_run([sys.executable, "-c", "pass"]),
        "engram-imports": subprocess_run([sys.executable, "-c", "import sys; sys.dont_write_bytecode = True; "
                                          f"sys.path.insert(0, {str(installed)!r}); import engram_memory"]),
        "engram-git": in_process(git_phase),
        "engram-core": in_process(core_phase),
        "engram-cli": subprocess_run([str(ENGRAM_LAUNCHER), "recall", "--source", "startup"], expect='"enabled": true'),
        "engram-hook": subprocess_run([sys.executable, str(ENGRAM_HOOK)], stdin=payload, expect="additionalContext"),
    }
    with mock.patch.dict(os.environ, env, clear=True):
        changed = memory.changed_files(repo)  # engram-core alone still gets the recall's real changed list
    for name in selected:
        if results[name].status == "skipped":
            continue
        measure_one(results[name], counter, plans[name], warmup, repeat)
    if "engram-imports" in results and "engram-interpreter" in results:
        imports, start = results["engram-imports"], results["engram-interpreter"]
        if imports.samples_ms and start.samples_ms:
            imports.details["imports_only_median_ms"] = round(
                statistics.median(imports.samples_ms) - statistics.median(start.samples_ms), 2)
    for name in ("engram-core", "engram-cli", "engram-hook"):
        if name in results and results[name].status == "ok":
            results[name].details["notes"] = notes
    if "engram-git" in results:
        results["engram-git"].details["changed_files"] = len(changed)


# ---------------------------------------------------------------- lane status


def lane_status_group(selected: list[str], base: Path, warmup: int, repeat: int, results: dict[str, Result]
                      ) -> None:
    try:
        from test_lane_core import LifecycleTestCase
    except Exception as error:  # noqa: BLE001 - any import failure is the skip reason
        skip_all(selected, results, f"lane fixtures unavailable: {error}")
        return
    real_git = shutil.which("git")
    if real_git is None:
        skip_all(selected, results, "no git on PATH")
        return
    case = LifecycleTestCase()
    case.setUp()
    try:
        real_dir = base / "status-git"
        real_dir.mkdir()
        (real_dir / "git").symlink_to(os.path.realpath(real_git))
        from gate_python import system_path

        home = Path(case.env["HOME"])
        env = clean_environment(home, system_path(case.bin_dir, real_dir))
        # The fixture's own fake-Herdr settings, the lane state under its temporary XDG_STATE_HOME.
        env.update({key: value for key, value in case.env.items()
                    if key in ("MUX_BACKEND", "FAKE_LOG", "FAKE_STATE", "XDG_STATE_HOME", "CLAUDE_CODE_SESSION_ID",
                               "HERDR_PANE_ID", "HERDR_SOCKET_PATH", "LANE_HEAVY_DIR", "LANE_HEAVY_BIN")})
        env["LANE_AUTO_PRUNE"] = "0"  # no background prune started by a measured run
        counter = GitCounter(base, os.path.realpath(real_git))

        def run(counted: dict[str, str] | None) -> None:
            chosen = counter.env(env, str(real_dir)) if counted is not None else env
            done = run_checked([sys.executable, str(LANE_TOOL), "status", "--json"], chosen, case.cwd)
            lanes = json.loads(done.stdout or "[]")
            results["lane-status"].details["lanes"] = len(lanes)

        measure_one(results["lane-status"], counter, run, warmup, repeat)
        results["lane-status"].details["backend"] = "fake Herdr (test_lane_core FAKE_HERDR_SERVER)"
    finally:
        case.tearDown()


# ---------------------------------------------------------------- driver


def skip_all(names: list[str], results: dict[str, Result], reason: str) -> None:
    for name in names:
        results[name].status, results[name].reason = "skipped", reason


def default_core() -> Path | None:
    """The installed pinned Engram core (read-only: it is copied into the temporary memory home)."""
    try:
        import measure_engram_recall as recall_bench

        memory = recall_bench.memory
        return memory.runtime_dir(memory.memory_root()) / "engram"
    except Exception:  # noqa: BLE001 - no core is a skip reason, reported per measurement
        return None


def interpreter() -> dict[str, Any]:
    return {"executable": sys.executable, "resolved": os.path.realpath(sys.executable),
            "version": sys.version.split()[0], "implementation": sys.implementation.name,
            "cache_tag": sys.implementation.cache_tag, "platform": sysconfig.get_platform(),
            "dont_write_bytecode": sys.dont_write_bytecode}


@contextlib.contextmanager
def isolated(base: Path) -> Iterator[None]:
    """os.environ without the caller's lane, multiplexer, Git or Engram settings for the whole run."""
    home = base / "home"
    home.mkdir()
    env = clean_environment(home, os.pathsep.join(entry for entry in os.environ.get("PATH", "").split(os.pathsep)
                                                  if entry and not (Path(entry) / "lane-shim.sh").exists()))
    with mock.patch.dict(os.environ, env, clear=True):
        yield


def run(selected: list[str], warmup: int, repeat: int, core: Path | None, notes: int) -> list[Result]:
    results = {name: Result(name, MEASUREMENTS[name][1]) for name in selected}
    if str(SCRIPTS) not in sys.path:
        sys.path.insert(0, str(SCRIPTS))
    sys.dont_write_bytecode = True  # the fixtures are imported from scripts/: no __pycache__ there
    if core is None:
        core = default_core()  # before the environment is isolated: the installed core's real location
    with tempfile.TemporaryDirectory(prefix="hot-paths-") as raw:
        base = Path(raw).resolve()
        with isolated(base):
            groups: dict[str, Callable[[list[str], Path], None]] = {
                "lane": lambda names, directory: lane_group(names, directory, warmup, repeat, results),
                "engram": lambda names, directory: engram_group(names, directory, warmup, repeat, results, core,
                                                                notes),
                "lane-status": lambda names, directory: lane_status_group(names, directory, warmup, repeat,
                                                                          results),
            }
            for group, runner in groups.items():
                names = [name for name in selected if MEASUREMENTS[name][0] == group]
                if not names:
                    continue
                directory = base / group
                directory.mkdir()
                try:
                    runner(names, directory)
                except Exception as error:  # noqa: BLE001 - a broken setup is reported, never a crash
                    for name in names:
                        if results[name].status == "ok" and not results[name].samples_ms:
                            results[name].status, results[name].reason = "error", f"setup failed: {error!r}"
    return [results[name] for name in selected]


def table(report: dict[str, Any]) -> str:
    info = report["interpreter"]
    lines = [f"interpreter: {info['resolved']} ({info['version']}, cache tag {info['cache_tag']})",
             f"warmup {report['warmup']}, repeat {report['repeat']}",
             "| measurement | median ms | p90 ms | git procs | status |", "|---|---|---|---|---|"]
    for row in report["measurements"]:
        status = row["status"] if row["status"] == "ok" else f"{row['status']}: {row['reason']}"
        extra = row["details"].get("imports_only_median_ms")
        if extra is not None:
            status += f" (imports alone ~{extra} ms)"
        lines.append(f"| {row['name']} | {fmt(row['median_ms'])} | {fmt(row['p90_ms'])} | "
                     f"{fmt(row['git_processes'])} | {status} |")
    return "\n".join(lines)


def fmt(value: object) -> str:
    return "-" if value is None else str(value)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--repeat", type=int, default=10, help="recorded runs per measurement (default 10)")
    parser.add_argument("--warmup", type=int, default=2, help="unrecorded runs first (default 2)")
    parser.add_argument("--only", action="append", choices=list(MEASUREMENTS), metavar="NAME",
                        help="run only this measurement (repeatable)")
    parser.add_argument("--core", type=Path, help="Engram core binary (default: the installed pinned core, copied)")
    parser.add_argument("--engram-notes", type=int, default=100, help="synthetic project notes (default 100)")
    parser.add_argument("--json", action="store_true", help="print one JSON document instead of a table")
    args = parser.parse_args()
    if args.repeat < 1 or args.warmup < 0 or args.engram_notes < 1:
        parser.error("--repeat and --engram-notes must be at least 1, --warmup at least 0")
    selected = list(dict.fromkeys(args.only or MEASUREMENTS))
    results = run(selected, args.warmup, args.repeat, args.core, args.engram_notes)
    report = {"interpreter": interpreter(), "repeat": args.repeat, "warmup": args.warmup,
              "measurements": [result.summary() for result in results]}
    print(json.dumps(report, indent=2) if args.json else table(report))
    return 1 if any(result.status == "error" for result in results) else 0


if __name__ == "__main__":
    raise SystemExit(main())
