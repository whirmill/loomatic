#!/usr/bin/env python3
"""Run the deterministic, source-only repository validation gate: pytest over scripts/, around it.

The suite is pytest's (pyproject.toml, scripts/conftest.py): the unittest and pytest tests under scripts/, and
through one shim (scripts/test_script_checks.py) the Node tests (scripts/test_*.mjs),
the source-only gate scripts (check_*.py) and the bootstrap dry run. Every test gets the hermetic environment
below (a temporary HOME of its own; no installed runtime, login, network or machine state), and the run fails if
a fake-rex process of it is left (check_fake_rex_orphans.py). pytest comes from this interpreter when it has
pytest and pytest-xdist, else from `uv run --locked` (the pyproject's dev group). `uv run pytest -n auto` runs the
same suite without the retry and the flags below.

--jobs N|auto (default auto) is pytest-xdist's -n (1: no workers, in process). Arguments after `--` go to pytest
as they are: `check_all.py -- scripts/test_forge_task.py -k finish` runs a selection (a lane runs the tests of its
area this way, or with `uv run pytest` directly).

A failed run is retried once (--no-retry: never): only the failed tests (their ids as scripts/conftest.py records
them, a unittest subTest's included), without workers, with the same environment. Passing then makes them flaky: the gate passes and ends with a `[check_all] FLAKY
<test>` line for each; failing again fails it. Pytest arguments that stop the run early (-x, --exitfirst,
--maxfail, --stepwise) turn the retry off: tests a stopped run never reached would otherwise pass unseen. Every
failure ends with `[check_all] FAILED <what>`.

With --changed [REF] it then adds the installed-runtime checks that the paths changed since REF (default
origin/main, uncommitted work included; with HEAD at REF, as on main after a merge, since HEAD's first parent) call
for: the Pi node checks, check_claude_runtime.py (the pinned claude
only), check_worktrunk_runtime.py, check_antigravity_runtime.py (offline), check_herdr_runtime.py and
check_rex_runtime.py (offline, never starting a Rex server). A check whose runtime is missing is reported as
skipped (Rex too where its rex shim finds no Rex.app), and the final runtime line names what passed and what was skipped. The machine report is not part of the
gate: run `python3 scripts/check_machines.py` for it (warnings only).

With --changed [REF] --runtime-only (a pull request's local gate) only the runtime checks run: CI
(.github/workflows/ci.yml, its pr-gate job: `check_all.py --impacted` on Ubuntu) runs the pytest suite and is its
gate on the pull request's head commit. It is refused without --changed and with --jobs, --machine-jobs, --machine,
--impacted or pytest arguments. It ends with `[check_all] RUNTIME-ONLY passed|FAILED ...`.

With --impacted [REF] (default origin/main, uncommitted work included; CI's pr-gate) the suite is only the test files
the paths changed since REF select through the declared map scripts/impacted_tests.toml, plus its always-on fast core;
pytest arguments after `--` follow them. It fails closed: a path the map does not cover, an infrastructure path (the
map's `full` list and the map itself) or a diff that cannot be read runs the full suite. It prints every changed path
with its reason and what it selected (`[check_all] IMPACTED ...` lines).

With workers, pytest-xdist distributes the tests with --dist=worksteal (an idle worker takes queued tests from a busy
one).

With --machine LABEL (repeatable; `all` for every enabled saved machine: Rex hosts with an ssh:// endpoint and
Herdr machines, this machine's backend first, one per SSH target) it also runs this gate on that machine over SSH: a snapshot of this worktree
(tracked and untracked, not ignored) in a temporary directory there, with a temporary HOME (uv's cache and Python
installs stay the machine's own), removed afterwards. The suites start before the local run and their lines
follow it; each runs with --machine-jobs as its --jobs (default: the value of --jobs) and the same pytest
arguments. Its result is a warning, never a failure: Linux parity is fixed when observed.
"""
from __future__ import annotations

import argparse
import ast
import importlib.util
import io
import json
import os
import re
import secrets
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
from collections.abc import Mapping
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from pathlib import Path

# This gate imports repository scripts from the checkout. Do not leave their
# bytecode in scripts/__pycache__ when the gate runs directly.
sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
# The saved machines (Rex hosts and Herdr machines, this machine's backend first): forge-task's own list, shared with
# the machine report.
sys.path.append(str(ROOT / "skills/forge-pr-workflow/scripts"))
# The saved machines' SSH conventions (a machine without zsh), shared with the lane tooling.
sys.path.append(str(ROOT / "mux/lib"))

from check_claude_runtime import pinned_claude  # noqa: E402
from check_rex_runtime import missing_rex_cli  # noqa: E402
from forge import machine_list  # noqa: E402
from lane_markers import without_lane_markers  # noqa: E402
from mux_shared import zsh_missing, zsh_missing_message  # noqa: E402


def repo_root() -> Path:
    return ROOT


def source_environment(environ: Mapping[str, str]) -> dict[str, str]:
    """The environment of the source checks."""
    env = dict(environ)
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    # Hermetic checks must not read the user's global Git config (~/.gitconfig and its local include).
    env["GIT_CONFIG_GLOBAL"] = "/dev/null"
    # Never the real Rex CLI: an install into a temporary home skips rex skill setup (rex_agents.py).
    env["LOOMATIC_REX_AGENT_SETUP"] = "0"
    # Nor the real Herdr CLI: it skips herdr integration install too (herdr_agents.py).
    env["LOOMATIC_HERDR_AGENT_SETUP"] = "0"
    # No Rex notice on the terminal the gate runs in (mux_shared.terminal_notice): a test opts in with its own pty.
    env["MUX_NOTICE_TTY"] = "none"
    return env


# The caller's multiplexer session and harness homes, never inherited by the source checks.
CALLER_VARIABLES = ("HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER",
                    "REX_BIN_DIR", "REX_APP", "MUX_BACKEND", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR",
                    "PI_ENGRAM_HOME")


def hermetic_env(env: dict[str, str]) -> dict[str, str]:
    """The source checks' environment, without the caller's lane exec-time guard."""
    # A lane keeps its guard active in its own commands, but source checks must behave the same way inside and
    # outside that lane (lane_markers.py: its variables, shim PATH entries and Git hook pairs).
    env = without_lane_markers(env)

    # The tests give each fixture its own HOME; an XDG base directory set by the caller (CI runners set
    # XDG_CONFIG_HOME) would point readers such as the machine report back at the real home.
    for key in ("XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"):
        env.pop(key, None)

    # No test touches the real heavy slots: a caller's LANE_HEAVY_DIR goes and LANE_HEAVY_DIR_REQUIRED=1 refuses the
    # shared default; LANE_HEAVY_CPU_SAMPLE_S=0: no test samples the machine's real CPU (lane start's admission
    # then applies the load-average rule; the CPU tests inject their sample). The caller's multiplexer pane and the
    # harness homes go too (as on the --machine suites, REMOTE_SUITE): a test must not reach the caller's Rex or
    # Herdr session or real config.
    dropped = ("LANE_HEAVY_DIR", "LANE_HEAVY_DIR_REQUIRED", "LANE_HEAVY_CPU_SAMPLE_S", *CALLER_VARIABLES)
    return {key: value for key, value in env.items() if key not in dropped} | {"LANE_HEAVY_DIR_REQUIRED": "1",
                                                                               "LANE_HEAVY_CPU_SAMPLE_S": "0"}


FAILED = "[check_all] FAILED "
RETRY = "[check_all] RETRY "
FLAKY = "[check_all] FLAKY "
FLAKY_END = " (failed once, passed on retry)"
PASSED = "[check_all] Source checks passed"


@dataclass
class Retries:
    """Whether a failure gets its one retry, and what passed only on it (flaky)."""
    enabled: bool = True
    flaky: list[str] = field(default_factory=list)


def flaky_summary(flaky: list[str]) -> list[str]:
    """The gate's closing FLAKY lines: one per test or check that failed once and passed on its retry."""
    return [f"{FLAKY}{name}{FLAKY_END}" for name in dict.fromkeys(flaky)]


def check_name(command: list[str]) -> str:
    """The label of a check: its script's file name (the whole command when it has none)."""
    return next((Path(arg).name for arg in command[1:] if arg.endswith((".py", ".mjs"))), " ".join(command))


def run(command: list[str], *, env: dict[str, str], quiet: bool = False, retries: Retries | None = None) -> None:
    """A runtime check; with enabled `retries` a failure is retried once at once, with the same environment."""
    def attempt() -> int:
        if not quiet:
            return subprocess.run(command, cwd=ROOT, env=env, check=False).returncode
        result = subprocess.run(command, cwd=ROOT, env=env, text=True, capture_output=True, check=False)
        if result.returncode:
            print(result.stdout, end="", flush=True)
            print(result.stderr, end="", file=sys.stderr, flush=True)
        return result.returncode

    print(f"[check_all] Running: {' '.join(command)}", flush=True)
    code = attempt()
    if code and retries and retries.enabled:
        name = check_name(command)
        print(f"{RETRY}{name} (exit {code}); retrying it once", flush=True)
        code = attempt()
        if not code:
            retries.flaky.append(name)
            print(f"[check_all] passed {name} on retry", flush=True)
    if code:
        print(f"{FAILED}{check_name(command)} (exit {code})", flush=True)
        raise subprocess.CalledProcessError(code, command)


def jobs_value(value: str) -> str:
    """--jobs and --machine-jobs: `auto` (pytest-xdist's, resolved where the tests run) or a positive count."""
    if value == "auto":
        return value
    try:
        jobs = int(value)
    except ValueError:
        jobs = 0
    if jobs < 1:
        raise argparse.ArgumentTypeError(f"expected a positive count or auto, got {value!r}")
    return str(jobs)


def pytest_command() -> list[str]:
    """pytest from this interpreter when it has pytest-xdist too, else through uv (the locked dev group)."""
    if all(importlib.util.find_spec(name) for name in ("pytest", "xdist")):
        return [sys.executable, "-m", "pytest"]
    uv = shutil.which("uv")
    if uv is None:
        raise SystemExit("[check_all] pytest needs `uv` on PATH (uv run --locked, pyproject.toml's dev group) or a "
                         "python3 with pytest and pytest-xdist")
    return [uv, "run", "--locked", "python", "-m", "pytest"]


def failed_tests(cache: Path) -> list[str]:
    """The ids of the tests that failed in the last run, as scripts/conftest.py records them (FAILED_KEY; a subTest's
    failure included, which pytest's own --last-failed record leaves out)."""
    try:
        names = json.loads((cache / "v/check_all/failed").read_text())
    except (OSError, ValueError):
        return []
    return sorted(name for name in names if isinstance(name, str)) if isinstance(names, list) else []


# pytest's short options that take a value: in a cluster (`-kx`) the rest is that value, not more flags
SHORT_WITH_VALUE = frozenset("cknmoprW")


def stops_early(extra: list[str]) -> str | None:
    """The pytest argument in `extra` that stops a run before every test ran (-x, --exitfirst, --maxfail,
    --stepwise), or None. Arguments after a bare `--` are positional and never count."""
    for arg in extra:
        if arg == "--":
            break
        if arg in ("--exitfirst", "--sw", "--stepwise", "--sw-skip", "--stepwise-skip") or arg.startswith("--maxfail"):
            return arg
        if arg.startswith("-") and not arg.startswith("--"):
            for letter in arg[1:]:
                if letter == "x":
                    return arg
                if letter in SHORT_WITH_VALUE:
                    break
    return None


def pytest_suite(jobs: str, extra: list[str], env: dict[str, str], retries: Retries) -> bool:
    """The pytest suite with `jobs` workers; a failure is retried once, only the failed tests (by id, without the
    caller's pytest arguments), without workers. Never when `extra` stops the run early (stops_early): a retry of
    only what failed would pass the gate over tests that never ran."""
    early = stops_early(extra)
    if early and retries.enabled:
        print(f"[check_all] {early} stops the run early: a failure is not retried", flush=True)
    with tempfile.TemporaryDirectory(prefix="loomatic-check-all-cache-") as raw:
        base = [*pytest_command(), "-o", f"cache_dir={raw}"]
        # worksteal: an idle worker takes queued tests from a busy one (the suite's durations are uneven)
        command = [*base, *([] if jobs == "1" else ["-n", jobs, "--dist=worksteal"]), *extra]
        print(f"[check_all] Running: {' '.join(command)}", flush=True)
        code = subprocess.run(command, cwd=ROOT, env=env, check=False).returncode
        failed = failed_tests(Path(raw))
        if code == 1 and failed and retries.enabled and not early:
            for test in failed:
                print(f"{RETRY}{test}", flush=True)
            retry = [*base, *failed]
            print(f"[check_all] Retrying the {len(failed)} failed without workers: {' '.join(retry)}", flush=True)
            code = subprocess.run(retry, cwd=ROOT, env=env, check=False).returncode
            if not code:
                retries.flaky.extend(failed)
            else:
                failed = failed_tests(Path(raw))
    if code:
        what = ", ".join(failed) if failed else f"pytest (exit {code})"
        print(f"{FAILED}{what}", flush=True)
        return False
    return True


# The lane engine `lane` runs, its helpers, the lane authority guard (mux component), the heavy-slot module its
# heavy_report() imports, the Rex client its Rex backend imports and the Herdr library its Herdr backend imports
LANE_ENGINE = ("mux/lib/mux_lane/", "mux/lib/mux_shared.py", "mux/lib/lane_auth/", "mux/lib/lane_authority.py",
               "mux/lib/lane_session.py", "mux/lib/mux_heavy.py", "mux/lib/mux_rex/client.py",
               "mux/lib/herdr_shared.py", "mux/lib/herdr_events.py")
# mux-job, which Pi's job_wait runs (check_pi_packages.mjs): its launchers, dispatcher, core and both backends (the
# Rex one with service's helpers, the service core they import and the Rex client)
MUX_JOB = ("mux/bin/mux-job", "mux/lib/mux_dispatch/", "mux/lib/mux_job/", "mux/lib/mux_rex/job.py",
           "mux/lib/mux_rex/service.py", "mux/lib/mux_rex/client.py", "mux/lib/mux_service/", "mux/lib/mux_herdr/",
           "herdr/bin/herdr-job")
# runtime check -> path prefixes that call for it (a bootstrap.toml change counts
# when its diff names the tool as a whole word). scripts/harness_config.py is imported by every harness's
# installer, so it calls for each of their checks.
HARNESS_CONFIG = "scripts/harness_config.py"
RUNTIME = {
    "pi": (("pi/", "skills/", "contracts/", "engram/", "mux/bin/lane", *LANE_ENGINE, *MUX_JOB,
            "scripts/check_pi_", "scripts/pi_config.py", "scripts/skill_selection.py", "scripts/pi_sdk.mjs",
            "scripts/lane_markers.mjs", HARNESS_CONFIG),
           "pi-coding-agent"),
    "claude": (("claude/", "skills/", "contracts/", "scripts/claude_config.py", "scripts/skill_selection.py",
                "scripts/check_claude_runtime.py", HARNESS_CONFIG),
               "claude-code"),
    "worktrunk": (("worktrunk/", "scripts/worktrunk_config.py", "scripts/check_worktrunk_runtime.py",
                   "scripts/lane_markers.py", HARNESS_CONFIG), "worktrunk"),
    # Both backends' checks cover all of mux/: their own packages, and the shared modules' installed copies.
    "herdr": (("herdr/", "mux/", "scripts/check_herdr_runtime.py", HARNESS_CONFIG), "herdr"),
    # It copies the shared skills/ tree and the Pi package's engram-memory skill too.
    "antigravity": (("antigravity/", "skills/", "pi/.pi/agent/packages/engram-memory/skills/",
                     "scripts/antigravity_config.py", "scripts/skill_selection.py",
                     "scripts/check_antigravity_runtime.py", HARNESS_CONFIG),
                    "antigravity"),
    "rex": (("rex/", "mux/", "scripts/rex_", "scripts/check_rex_runtime.py", HARNESS_CONFIG), "rex"),
}
# runtime check -> the command it needs on PATH, when not named after the check
COMMANDS = {"worktrunk": "wt", "antigravity": "agy"}
PI_CHECKS = ("check_pi_runtime.mjs", "check_pi_packages.mjs", "check_pi_engram_extension.mjs", "check_pi_render.mjs",
             "check_pi_background.mjs")


def changed_paths(root: Path, ref: str) -> tuple[set[str], str]:
    """The paths changed since the merge base of REF and HEAD (uncommitted and untracked included) and the
    manifest's diff. When HEAD is that merge base (the default branch right after a merge or a pull, HEAD at
    REF), the base is HEAD's first parent instead: the last commit's changes, a merge's whole branch."""
    git = ["git", "-C", str(root), "-c", "core.quotePath=false"]

    def out(*args: str) -> str:
        return subprocess.run([*git, *args], capture_output=True, text=True, check=True).stdout

    base = out("merge-base", ref, "HEAD").strip()
    if base == out("rev-parse", "HEAD").strip():
        parent = subprocess.run([*git, "rev-parse", "--verify", "--quiet", "HEAD^1"], capture_output=True, text=True,
                                check=False).stdout.strip()
        base = parent or base
    names = set()
    for args in (("diff", "--name-only", "-z", base), ("ls-files", "-z", "--others", "--exclude-standard")):
        names |= {name for name in out(*args).split("\0") if name}
    return names, out("diff", base, "--", "config/bootstrap.toml")


def selected(paths: set[str], manifest_diff: str) -> list[str]:
    """Runtime checks the changed paths (or a manifest diff naming the tool as a whole word) call for."""
    lines = [line for line in manifest_diff.splitlines() if line[:1] in "+-" and line[:3] not in ("+++", "---")]
    named = {name: re.compile(rf"(?<![\w-]){re.escape(dependency)}(?![\w-])")
             for name, (_, dependency) in RUNTIME.items()}
    return [name for name, (prefixes, _) in RUNTIME.items()
            if any(named[name].search(line) for line in lines) or any(path.startswith(prefixes) for path in paths)]


IMPACTED = "[check_all] IMPACTED "
# The path -> tests map of --impacted; a change to it (like to this gate) runs the full suite whatever it says.
IMPACTED_MAP = "scripts/impacted_tests.toml"


@dataclass
class Impact:
    """What --impacted runs: `tests` (repository-relative test files) or, when `full` names why, the whole suite;
    `reasons` holds one line per changed path."""
    tests: list[str] = field(default_factory=list)
    full: str = ""
    reasons: list[str] = field(default_factory=list)


def python_imports(path: Path) -> set[str]:
    """The top-level module names a Python file imports (anywhere in it; relative imports excluded)."""
    try:
        tree = ast.parse(path.read_bytes(), str(path))
    except (OSError, SyntaxError, ValueError):
        return set()
    names: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            names.update(alias.name.split(".")[0] for alias in node.names)
        elif isinstance(node, ast.ImportFrom) and not node.level and node.module:
            names.add(node.module.split(".")[0])
    return names


class ImpactMap:
    """The declared map (IMPACTED_MAP) over this checkout's files: the module index of its [modules] roots and the
    tests' sources, read once."""

    def __init__(self, root: Path) -> None:
        import tomllib

        self.root = root
        data = tomllib.loads((root / IMPACTED_MAP).read_text())
        self.full: tuple[str, ...] = (*data.get("full", []), IMPACTED_MAP)
        self.fast_core: list[str] = list(data.get("fast_core", []))
        self.paths: dict[str, list[str]] = dict(data.get("paths", {}))
        self.roots: list[str] = list(data.get("modules", {}).get("roots", []))
        scripts = root / "scripts"
        self.tests = sorted(f"scripts/{path.name}" for path in scripts.glob("test_*.py"))
        self.sources = {test: (root / test).read_text(errors="replace") for test in self.tests}
        self.node_sources = [path.read_text(errors="replace") for path in sorted(scripts.glob("test_*.mjs"))]
        # module name -> its files, and file -> the module names it imports, over every [modules] root
        self.modules: dict[str, set[str]] = {}
        self.imports: dict[str, set[str]] = {}
        for base in self.roots:
            directory = root / base
            if not directory.is_dir():
                continue
            for path in directory.rglob("*.py"):
                if "__pycache__" in path.parts:
                    continue
                relative = path.relative_to(root).as_posix()
                inner = path.relative_to(directory).parts
                self.modules.setdefault(inner[0].removesuffix(".py"), set()).add(relative)
                self.imports[relative] = python_imports(path)

    def module_of(self, path: str) -> str | None:
        """The importable top-level name of a .py path under a [modules] root, or None."""
        if not path.endswith(".py"):
            return None
        for base in self.roots:
            if path.startswith(base + "/"):
                return path.removeprefix(base + "/").split("/")[0].removesuffix(".py")
        return None

    # How many import hops a test may be from a changed module: the tests importing it, and those importing a module
    # that imports it. Deeper chains run through the entry points (bootstrap.py imports nearly every module), which
    # would select most of the suite for any change; the main-gate's full suite covers them.
    IMPORT_DEPTH = 2

    def importers(self, module: str) -> set[str]:
        """The test files that import `module`, directly or through one other indexed module (IMPORT_DEPTH)."""
        seen, layer, tests = {module}, {module}, set()
        for _ in range(self.IMPORT_DEPTH):
            following: set[str] = set()
            for file, names in self.imports.items():
                if not names & layer:
                    continue
                if file in self.sources:
                    tests.add(file)
                elif (user := self.module_of(file)) and user not in seen:
                    seen.add(user)
                    following.add(user)
            layer = following
        return tests

    def referencing(self, pattern: str) -> set[str]:
        """The test files whose source matches `pattern`; the Node tests' through scripts/test_script_checks.py."""
        found = {test for test, text in self.sources.items() if re.search(pattern, text)}
        if any(re.search(pattern, text) for text in self.node_sources):
            found.add("scripts/test_script_checks.py")
        return found

    def globbed(self, patterns: list[str]) -> set[str]:
        return {path.relative_to(self.root).as_posix() for pattern in patterns for path in self.root.glob(pattern)
                if path.is_file()}

    def select(self, path: str) -> tuple[set[str] | None, str]:
        """The tests a changed path selects and why; None when it needs the full suite."""
        if any(path == prefix or (prefix.endswith("/") and path.startswith(prefix)) for prefix in self.full):
            return None, "infrastructure: full suite"
        tests: set[str] = set()
        why: list[str] = []
        covered = False
        if path.startswith("scripts/test_") and path.endswith(".py"):
            tests.add(path)
            covered = True
            why.append("a test file")
        prefixes = [prefix for prefix in self.paths if path.startswith(prefix)]
        for prefix in prefixes:
            tests |= self.globbed(self.paths[prefix])
        if prefixes:
            covered = True
            why.append("map " + ", ".join(prefixes))
        if (module := self.module_of(path)) and (users := self.importers(module)):
            tests |= users
            why.append(f"imports of {module}")
            covered = covered or path.startswith("scripts/")
        top, _, rest = path.partition("/")
        if path.startswith("scripts/") and "/" not in rest:
            name = re.escape(rest)
            if found := self.referencing(rf"(?<![\w.-]){name}(?![\w-])"):
                tests |= found
                covered = True
                why.append(f"tests naming {rest}")
        elif rest and top != "scripts":
            name = re.escape(top)
            if found := self.referencing(rf"[\"'/ ]{name}/|[\"']{name}[\"']"):
                tests |= found
                why.append(f"tests naming {top}/")
        if not covered:
            return None, f"not covered by {IMPACTED_MAP}: full suite"
        return tests, "; ".join(why) or "fast core"


def impacted(root: Path, ref: str) -> Impact:
    """The tests the paths changed since REF select (impacted_tests.toml); fail closed to the full suite."""
    try:
        paths, _ = changed_paths(root, ref)
    except (subprocess.CalledProcessError, OSError) as error:
        return Impact(full=f"the changes since {ref} could not be read ({error}): full suite")
    mapping = ImpactMap(root)
    result = Impact()
    selected_tests: set[str] = set(mapping.fast_core)
    for path in sorted(paths):
        tests, why = mapping.select(path)
        if tests is None:
            result.reasons.append(f"{path}: {why}")
            result.full = result.full or f"{path} ({why})"
            continue
        selected_tests |= tests
        result.reasons.append(f"{path}: {why} -> {len(tests)} test file(s)")
    # A deleted test file selects nothing to run.
    result.tests = sorted(test for test in selected_tests if (root / test).is_file())
    return result


def impacted_arguments(root: Path, ref: str) -> list[str]:
    """The pytest arguments of --impacted REF (its test files; none for the full suite), after printing why."""
    impact = impacted(root, ref)
    print(f"{IMPACTED}paths changed since {ref}: {len(impact.reasons)}", flush=True)
    for line in impact.reasons:
        print(f"{IMPACTED}  {line}", flush=True)
    if impact.full:
        print(f"{IMPACTED}selected the full suite: {impact.full}", flush=True)
        return []
    print(f"{IMPACTED}selected {len(impact.tests)} test file(s) (the fast core included): "
          f"{' '.join(impact.tests)}", flush=True)
    return impact.tests


def runtime_checks(root: Path, ref: str, env: dict[str, str],
                   retries: Retries | None = None) -> tuple[list[str], list[str]]:
    """The runtime checks the changes since REF need; (passed, skipped). A failed check raises (after its retry)."""
    passed: list[str] = []
    skipped: list[str] = []
    for name in selected(*changed_paths(root, ref)):
        if name == "pi":
            if not shutil.which("node") or not shutil.which("pi"):
                print("[check_all] Skipped Pi runtime checks: node or pi is not installed")
                skipped.append(name)
                continue
            for check in PI_CHECKS:
                run(["node", str(root / "scripts" / check)], env=env, quiet=True, retries=retries)
        elif name == "claude" and not (claude := pinned_claude())[0]:
            print(f"[check_all] Skipped check_claude_runtime.py: {claude[1]}")
            skipped.append(name)
            continue
        elif name == "rex" and shutil.which("rex") and (why := missing_rex_cli()):
            # The managed rex shim on a Mac without Rex.app: no Rex to check here (Herdr may be its backend).
            print(f"[check_all] Skipped check_rex_runtime.py: {why}")
            skipped.append(name)
            continue
        elif not shutil.which(COMMANDS.get(name, name)):
            print(f"[check_all] Skipped {name} runtime check: {COMMANDS.get(name, name)} is not installed")
            skipped.append(name)
            continue
        else:
            run([sys.executable, str(root / "scripts" / f"check_{name}_runtime.py")], env=env, retries=retries)
        passed.append(name)
    print(runtime_summary(ref, passed, skipped))
    return passed, skipped


def runtime_summary(ref: str, passed: list[str], skipped: list[str]) -> str:
    """The gate's final runtime line: what ran and passed, what was skipped; never "passed" for a skipped check."""
    if not passed and not skipped:
        return f"[check_all] No runtime checks selected for paths changed since {ref}"
    ran = f"passed: {', '.join(passed)}" if passed else "none ran"
    rest = f"; skipped (not passing): {', '.join(skipped)}" if skipped else ""
    return f"[check_all] Runtime checks for paths changed since {ref}: {ran}{rest}"


def ssh_command(target: str, script: str, *options: str) -> list[str]:
    """ssh argv running `script` on a saved machine in a login zsh (its PATH), never prompting (BatchMode)."""
    return ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", *options, target, "zsh -lc " + shlex.quote(script)]


# Runs on the saved machine in a login zsh: clone this repository's history from the bundle in
# the payload, lay this worktree's files over it (deletions included) and commit them there (no
# signing, no identity of the user's), then run the gate with a temporary HOME and no XDG or
# harness overrides pointing into the real one; uv keeps the machine's cache and Python installs. The directory is
# removed on exit. remote_script() ends it with the gate's own flags.
REMOTE_SUITE = r"""
d=$(mktemp -d "${TMPDIR:-/tmp}/loomatic-check.XXXXXX") || exit 97
trap 'rm -rf "$d"' EXIT
tar -xf - -C "$d" || exit 98
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export UV_CACHE_DIR="${UV_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/uv}"
export UV_PYTHON_INSTALL_DIR="${UV_PYTHON_INSTALL_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/uv/python}"
git clone -q "$d/history.bundle" "$d/repo" || exit 96
cd "$d/repo" && git ls-files -z | xargs -0 rm -f && (cd "$d/tree" && tar -cf - .) | tar -xf - || exit 95
git add -A && { git diff --cached --quiet || git -c user.name=check -c user.email=check@localhost \
  -c commit.gpgsign=false commit -qm "worktree snapshot"; } || exit 94
mkdir "$d/home" || exit 99
env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u XDG_STATE_HOME -u XDG_CACHE_HOME -u PI_ENGRAM_HOME -u CODEX_HOME \
  -u CLAUDE_CONFIG_DIR -u PI_CODING_AGENT_DIR -u HERDR_ENV -u HERDR_SOCKET_PATH -u HERDR_PANE_ID \
  -u REX_BLOCK -u REX_SESSION -u REX_SERVER -u REX_BIN_DIR -u REX_APP -u MUX_BACKEND \
  -u LOOMATIC_LANE -u LOOMATIC_LANE_ALLOW -u LOOMATIC_LANE_SHIMS -u LOOMATIC_LANE_GENERATION -u LOOMATIC_LANE_PYTHON \
  -u LOOMATIC_LANE_SERVICE -u DOTFILES_LANE -u DOTFILES_LANE_ALLOW -u DOTFILES_LANE_SHIMS -u DOTFILES_LANE_GENERATION \
  -u DOTFILES_LANE_PYTHON -u DOTFILES_LANE_SERVICE HOME="$d/home" \
  PYTHONDONTWRITEBYTECODE=1 python3 scripts/check_all.py"""


def remote_script(retry: bool, jobs: str = "auto", extra: list[str] | None = None) -> str:
    """The remote suite's script: --no-retry carries over, --machine-jobs becomes its --jobs (`auto` resolves on
    the remote machine's CPUs) and the pytest arguments follow `--`."""
    return (REMOTE_SUITE + ("" if retry else " --no-retry") + f" --jobs {shlex.quote(jobs)}"
            + (" -- " + shlex.join(extra) if extra else "") + "\n")


def saved_targets(labels: list[str]) -> tuple[list[tuple[str, str]], list[str]]:
    """(name, ssh target) for each named saved machine (this machine's backend first; `all`: every enabled
    one), and warnings."""
    listing = machine_list.saved_machines()
    warnings = [f"WARNING --machine: {error}" for error in listing.errors.values()]
    found = []
    for label in labels:
        matches = [row for row in listing.machines if row.enabled] if label == "all" else \
            [row for row in listing.machines if row.matches(label)]
        if not matches and not listing.errors:
            warnings.append(f"WARNING machine {label}: not a saved {listing.kinds()} ({listing.listings()})")
        elif not matches:
            warnings.append(f"WARNING machine {label}: not found in the saved machines that could be listed")
        for row in matches:
            if row.target and not row.skipped:
                found.append((row.name, row.target))
            else:
                warnings.append(f"WARNING machine {row.name}: skipped ({row.skipped})")
    return list(dict.fromkeys(found)), list(dict.fromkeys(warnings))


def snapshot(root: Path) -> bytes:
    """A tar of HEAD's history (history.bundle; tests read old commits) and of this worktree's tracked and
    untracked files under tree/ (ignored ones excluded, deleted ones absent)."""
    names = subprocess.run(["git", "-C", str(root), "ls-files", "-co", "--exclude-standard", "-z"], capture_output=True,
                           check=True).stdout.decode().split("\0")
    with tempfile.TemporaryDirectory(prefix="loomatic-snapshot-") as raw:
        bundle = Path(raw) / "history.bundle"
        subprocess.run(["git", "-C", str(root), "bundle", "create", "--quiet", str(bundle), "HEAD"], check=True,
                       capture_output=True)
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w") as archive:
            archive.add(bundle, arcname="history.bundle")
            for name in names:
                path = root / name
                if name and (path.is_file() or path.is_symlink()):
                    archive.add(path, arcname=f"tree/{name}", recursive=False)
        return buffer.getvalue()


def labelled(out: str, prefix: str, end: str = "") -> str:
    """The names a gate's output gives on its own `prefix` lines (a test's output quoting it is indented)."""
    return ", ".join(dict.fromkeys(line.removeprefix(prefix).removesuffix(end) for line in out.splitlines()
                                   if line.startswith(prefix) and line.endswith(end)))


REMOTE_TIMEOUT = 1800


def suite_line(label: str, code: int, out: str) -> str:
    """The --machine line of a remote suite that ended with `code` and printed `out`."""
    flaky = labelled(out, FLAKY, FLAKY_END)
    if code == 0 and PASSED in out:
        summary = [line.strip("= ") for line in out.splitlines() if line.startswith("=") and " in " in line]
        return (f"machine {label}: hermetic suite passed ({summary[-1] if summary else 'pytest'}"
                f"{'; flaky: ' + flaky if flaky else ''})")
    if code == 255:
        return f"WARNING machine {label}: unreachable over SSH ({' '.join(out.split())[-200:]})"
    at = labelled(out, FAILED)
    tail = "\n".join(f"    {line}" for line in out.strip().splitlines()[-25:])
    return (f"WARNING machine {label}: hermetic suite failed (exit {code})"
            f"{' at ' + at if at else ''}{'; flaky: ' + flaky if flaky else ''}\n{tail}")


class RemoteSuites:
    """The --machine suites, started in the background before the local run so they run alongside it: their
    lines stay buffered until report() prints them, after the local part; cancel() (an interrupt) stops them."""

    def __init__(self, root: Path, labels: list[str], *, retry: bool = True, jobs: str = "auto",
                 extra: list[str] | None = None) -> None:
        self.root, self.labels, self.retry, self.jobs, self.extra = root, labels, retry, jobs, extra
        self.lines: list[str] = []
        self.error: BaseException | None = None
        self.cancelled = threading.Event()
        self.processes: list[subprocess.Popen[bytes]] = []
        self.lock = threading.Lock()
        self.thread = threading.Thread(target=self.main, name="check_all --machine", daemon=True)

    def start(self) -> None:
        self.thread.start()

    def main(self) -> None:
        try:
            targets, warnings = saved_targets(self.labels)
            payload = snapshot(self.root) if targets else b""
            with ThreadPoolExecutor(max_workers=max(1, min(4, len(targets)))) as pool:
                self.lines = list(pool.map(lambda item: self.one(*item, payload), targets)) + warnings
        except BaseException as error:  # raised again by report(), in the gate's thread
            self.error = error

    def one(self, label: str, target: str, payload: bytes) -> str:
        stopped = f"WARNING machine {label}: hermetic suite stopped (the gate was interrupted)"
        command = ssh_command(target, remote_script(self.retry, self.jobs, self.extra), "-o",
                              "ServerAliveInterval=15")
        with self.lock:
            if self.cancelled.is_set():
                return stopped
            try:
                process = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                           stderr=subprocess.PIPE)
            except OSError as error:
                return f"WARNING machine {label}: ssh failed ({error})"
            self.processes.append(process)
        try:
            stdout, stderr = process.communicate(payload, timeout=REMOTE_TIMEOUT)
        except subprocess.TimeoutExpired:
            process.kill()
            process.communicate()
            return f"WARNING machine {label}: hermetic suite timed out after {REMOTE_TIMEOUT} s"
        if self.cancelled.is_set():
            return stopped
        if zsh_missing(command, process.returncode):
            return f"WARNING machine {label}: {zsh_missing_message(label, target)}"
        return suite_line(label, process.returncode, (stdout + stderr).decode(errors="replace"))

    def report(self) -> None:
        """Wait for the suites and print their lines (a crash of the runner, e.g. the snapshot, raises here)."""
        self.thread.join()
        if self.error is not None:
            raise self.error
        for line in self.lines:
            print(f"[check_all] {line}", flush=True)

    def cancel(self) -> None:
        """Stop the suites (their ssh), without waiting for them."""
        with self.lock:
            self.cancelled.set()
            for process in self.processes:
                if process.poll() is None:
                    process.terminate()
        print("[check_all] --machine suites stopped: the gate was interrupted", flush=True)


RUNTIME_ONLY = "[check_all] RUNTIME-ONLY "
NOT_HERE = "the pytest suite not run here, CI is its gate"


def runtime_only_refusal(args: argparse.Namespace) -> str | None:
    """Why the parsed flags cannot run with --runtime-only, or None."""
    if not args.changed:
        return "--runtime-only needs --changed [REF]: it runs only the runtime checks the changes since REF need"
    given = {"--jobs": args.jobs is not None, "--machine-jobs": args.machine_jobs is not None,
             "--machine": bool(args.machine), "--impacted": args.impacted is not None,
             "pytest arguments": bool(args.pytest_args)}
    clashes = [flag for flag, present in given.items() if present]
    if clashes:
        return (f"--runtime-only runs no pytest suite, so it refuses {', '.join(clashes)} (CI runs the suite; the "
                "full gate, --changed --machine LABEL, runs on the default branch)")
    return None


def runtime_only_summary(passed: list[str] | None, skipped: list[str] | None = None, failed: str = "") -> str:
    """The closing line of --runtime-only: what passed, what was skipped (never passing), or where it failed."""
    if passed is None:
        where = f" at {failed}" if failed else " (it did not finish)"
        return f"{RUNTIME_ONLY}FAILED{where}; {NOT_HERE}"
    if passed or skipped:
        ran = f"runtime checks passed: {', '.join(passed) or 'none'}"
        rest = f"; skipped (not passing): {', '.join(skipped)}" if skipped else ""
    else:
        ran, rest = "no runtime check selected", ""
    return f"{RUNTIME_ONLY}passed ({ran}{rest}; {NOT_HERE})"


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0],
                                     usage="%(prog)s [options] [-- PYTEST-ARGS...]")
    parser.add_argument("--jobs", type=jobs_value, metavar="N|auto",
                        help="pytest-xdist workers (default auto: one per CPU; 1: none)")
    parser.add_argument("--no-retry", action="store_true",
                        help="fail on the first failure instead of retrying the failed tests once (flaky when they "
                             "pass)")
    parser.add_argument("--changed", nargs="?", const="origin/main", metavar="REF",
                        help="also run the installed-runtime checks the changes since REF need (default origin/main)")
    parser.add_argument("--runtime-only", action="store_true",
                        help="with --changed: only the runtime checks, no pytest suite; for a pull request, whose "
                             "suite CI gates")
    parser.add_argument("--impacted", nargs="?", const="origin/main", metavar="REF",
                        help="run only the test files the changes since REF select (default origin/main; "
                             "scripts/impacted_tests.toml), the full suite when one is not covered")
    parser.add_argument("--machine", action="append", default=[], metavar="LABEL",
                        help="also run this gate on a saved machine (Rex host or Herdr machine) over SSH, as a "
                             "warning (repeatable; `all` for every enabled one)")
    parser.add_argument("--machine-jobs", type=jobs_value, metavar="N|auto",
                        help="the --jobs of the --machine suites (default: the value of --jobs)")
    ours, pytest_args = (argv[:argv.index("--")], argv[argv.index("--") + 1:]) if "--" in argv else (argv, [])
    args = parser.parse_args(ours)
    args.pytest_args = pytest_args
    if args.runtime_only and (refusal := runtime_only_refusal(args)):
        parser.error(refusal)
    args.machine_jobs = args.machine_jobs or args.jobs or "auto"
    args.jobs = args.jobs or "auto"
    return args


def main(argv: list[str] | None = None) -> int:
    args = parse(sys.argv[1:] if argv is None else argv)
    retries = Retries(enabled=not args.no_retry)
    env = source_environment(os.environ)
    # One run id for every test of this gate: the orphan check counts that prefix's processes only.
    env.setdefault("FAKE_REX_RUN", f"{os.getpid()}{secrets.token_hex(3)}")
    closing = runtime_only_summary(None) if args.runtime_only else None
    if args.impacted is not None:
        args.pytest_args = [*impacted_arguments(ROOT, args.impacted), *args.pytest_args]
    try:
        if args.runtime_only:
            try:
                passed, skipped = runtime_checks(ROOT, args.changed, env, retries)
            except subprocess.CalledProcessError as error:
                closing = runtime_only_summary(None, failed=check_name(list(map(str, error.cmd))))
                raise
            closing = runtime_only_summary(passed, skipped)
            return 0
        if not args.machine:
            return local_gate(args, retries, env)
        remote = RemoteSuites(ROOT, args.machine, retry=retries.enabled, jobs=args.machine_jobs,
                              extra=args.pytest_args)
        remote.start()
        print(f"[check_all] Started: --machine suites ({', '.join(args.machine)}; --jobs {args.machine_jobs} there) "
              "alongside the local run; their lines follow it", flush=True)
        try:
            code = local_gate(args, retries, env)
        except Exception:  # a failed runtime check raises: the remote suites are still reported
            remote.report()
            raise
        except BaseException:  # an interrupt stops them
            remote.cancel()
            raise
        remote.report()
        return code
    except subprocess.CalledProcessError:  # a failed runtime check, already labelled FAILED
        return 1
    finally:  # passed or failed, the gate ends with what was flaky, then what --runtime-only ran
        for line in flaky_summary(retries.flaky):
            print(line, flush=True)
        if closing is not None:
            print(closing, flush=True)


def local_gate(args: argparse.Namespace, retries: Retries, env: dict[str, str]) -> int:
    """This machine's part: the pytest suite and, with --changed, the runtime checks."""
    if not pytest_suite(args.jobs, args.pytest_args, hermetic_env(env), retries):
        return 1
    print(PASSED, flush=True)
    if args.changed:
        runtime_checks(ROOT, args.changed, env, retries)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
