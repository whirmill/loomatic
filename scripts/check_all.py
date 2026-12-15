#!/usr/bin/env python3
"""Run the deterministic, source-only repository validation gate: pytest over its testpaths, around it.

The suite is pytest's (pyproject.toml's testpaths: scripts/ and the moved stage 7 test locations; the testkit's pytest
plugin and tools/mux/tests/conftest.py): the unittest and pytest tests, and through one shim
(scripts/test_script_checks.py) the Node tests (scripts/test_*.mjs, tests/pi-testkit/test_*.mjs), the source-only gate scripts (check_*.py) and the
bootstrap dry run. Every test gets the hermetic environment
of the test kit (loomatic_testkit.environment; a temporary HOME of its own; no installed runtime, login, network or machine state), and the run fails if
a fake-rex process of it is left (check_fake_rex_orphans.py). pytest comes from this interpreter when it has
pytest and pytest-xdist, else from `uv run --locked` (the pyproject's dev group). `uv run pytest -n auto` runs the
same suite without the retry and the flags below.

--jobs N|auto (default auto) is pytest-xdist's -n (1: no workers, in process). Arguments after `--` go to pytest
as they are: `check_all.py -- tools/forge/tests/test_forge_task.py -k finish` runs a selection (a lane runs the tests of its
area this way, or with `uv run pytest` directly).

A failed run is retried once (--no-retry: never): only the failed tests (their ids as the testkit plugin records
them, a unittest subTest's included), without workers, with the same environment. Passing then makes them flaky: the gate passes and ends with a `[check_all] FLAKY
<test>` line for each; failing again fails it. Pytest arguments that stop the run early (-x, --exitfirst,
--maxfail, --stepwise) turn the retry off: tests a stopped run never reached would otherwise pass unseen. Every
failure ends with `[check_all] FAILED <what>`.

With --changed [REF] it then adds the installed-runtime checks that the paths changed since REF (default
origin/main, uncommitted work included; with HEAD at REF, as on main after a merge, since HEAD's first parent) call
for: the Pi node checks, check_claude_runtime.py (the pinned claude
only), check_worktrunk_runtime.py, check_antigravity_runtime.py (offline), check_herdr_runtime.py and
check_rex_runtime.py (offline, never starting a Rex server). A check whose runtime is missing is reported as
skipped (Rex too where its rex shim finds no Rex.app), and the final runtime line names what passed and what was skipped.

With --changed [REF] --runtime-only (a promotion pull request's local gate) only the runtime checks run: CI
(.github/workflows/ci.yml, its pr-gate job: ruff and the full suite on Ubuntu) runs the pytest suite and is its
gate on the pull request's head commit. It is refused without --changed and with --jobs or pytest arguments. It ends
with `[check_all] RUNTIME-ONLY passed|FAILED ...`.

With workers, pytest-xdist distributes the tests with --dist=worksteal (an idle worker takes queued tests from a busy
one).
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
from dataclasses import dataclass, field
from pathlib import Path

# This gate imports repository scripts from the checkout. Do not leave their
# bytecode in scripts/__pycache__ when the gate runs directly.
sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
sys.path.append(str(ROOT / "tools/mux/lib"))
# The runtime probes (installer/checks, #174): pinned_claude and missing_rex_cli below.
sys.path.append(str(ROOT / "installer/checks"))
# The test kit's environment helpers (tests/testkit), importable whether or not this interpreter is the workspace's.
sys.path.append(str(ROOT / "tests/testkit/src"))

from check_claude_runtime import pinned_claude  # noqa: E402
from check_rex_runtime import missing_rex_cli  # noqa: E402
# The source checks' environment: the pytest plugin (loomatic_testkit.plugin) gives every test the same one.
from loomatic_testkit.environment import CALLER_VARIABLES, hermetic_env, source_environment  # noqa: E402,F401


def repo_root() -> Path:
    return ROOT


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
    """--jobs: `auto` (pytest-xdist's, resolved where the tests run) or a positive count."""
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
    """The ids of the tests that failed in the last run, as the testkit's plugin records them (FAILED_KEY; a subTest's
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


# The lane engine `lane` runs, its helpers, the heavy-slot module its heavy_report() imports, the Rex client its Rex
# backend imports and the Herdr library its Herdr backend imports
LANE_ENGINE = ("tools/mux/lib/mux_lane/", "tools/mux/lib/mux_shared.py",
               "tools/mux/lib/lane_session.py", "tools/mux/lib/mux_heavy.py", "tools/mux/lib/mux_rex/client.py",
               "tools/mux/lib/herdr_shared.py", "tools/mux/lib/herdr_events.py")
# mux-job, which Pi's job_wait runs (check_pi_packages.mjs): its launchers, dispatcher, core and both backends (the
# Rex one with service's helpers, the service core they import and the Rex client)
MUX_JOB = ("tools/mux/bin/mux-job", "tools/mux/lib/mux_dispatch/", "tools/mux/lib/mux_job/",
           "tools/mux/lib/mux_rex/job.py", "tools/mux/lib/mux_rex/service.py", "tools/mux/lib/mux_rex/client.py",
           "tools/mux/lib/mux_service/", "tools/mux/lib/mux_herdr/", "tools/mux/bin/herdr-job")
# The mux component's sources (tools/mux, #174) that both backends' checks cover, as mux/ did: the lane, lane-heavy and
# mux* launchers, the modules and the orchestration skill; not git-ff-default, the example routing table or the tests.
MUX = ("tools/mux/bin/lane", "tools/mux/bin/mux", "tools/mux/lib/", "skills/orchestration/")
# runtime check -> path prefixes that call for it (a bootstrap.toml change counts
# when its diff names the tool as a whole word). The installer's engine (ENGINE) and its runtime probes (CHECKS) by
# repository path (#174); ENGINE's harness_config.py is imported by every harness's installer, so it calls for each of
# their checks; each harness's retirement list (installer/legacy/<harness>/) calls for its check, as it did beside the
# harness's configuration tree.
ENGINE = "installer/lib/loomatic_installer/"
CHECKS = "installer/checks/"
HARNESS_CONFIG = f"{ENGINE}harness_config.py"
RUNTIME = {
    "pi": (("dotfiles/pi/", "pi-packages/", "skills/", "contracts/", "tools/engram/bin/", "tools/engram/hooks/", "tools/engram/lib/",
            "tools/mux/bin/lane", *LANE_ENGINE, *MUX_JOB,
            f"{CHECKS}check_pi_", f"{ENGINE}pi_config.py", f"{ENGINE}skill_selection.py", "installer/legacy/pi/", "tests/pi-testkit/pi_sdk.mjs",
            "tests/pi-testkit/lane_markers.mjs", "tools/helpers/bin/safe-run", "tools/forge/lib/", HARNESS_CONFIG),
           "pi-coding-agent"),
    "claude": (("dotfiles/claude/", "skills/", "contracts/", f"{ENGINE}claude_config.py", f"{ENGINE}skill_selection.py",
                "tools/forge/lib/", f"{CHECKS}check_claude_runtime.py", "installer/legacy/claude/", HARNESS_CONFIG),
               "claude-code"),
    "worktrunk": (("dotfiles/worktrunk/", f"{ENGINE}worktrunk_config.py", f"{CHECKS}check_worktrunk_runtime.py",
                   "tests/testkit/src/lane_markers.py", "tools/helpers/bin/wt-hydrate", HARNESS_CONFIG), "worktrunk"),
    # Both backends' checks cover all of MUX: their own packages, and the shared modules' installed copies; Herdr's
    # also covers its launchers and plugins (herdr/bin and herdr/plugins before #174).
    "herdr": (("dotfiles/herdr/", *MUX, "tools/mux/bin/herdr-", "tools/mux/herdr-plugins/", "tools/helpers/bin/via-mac-egress",
               f"{CHECKS}check_herdr_runtime.py", HARNESS_CONFIG),
              "herdr"),
    # It copies the shared skills/ tree, the engram-memory skill (skills/engram-memory) included.
    "antigravity": (("dotfiles/antigravity/", "skills/",
                     f"{ENGINE}antigravity_config.py", f"{ENGINE}skill_selection.py", "tools/forge/lib/",
                     f"{CHECKS}check_antigravity_runtime.py", "installer/legacy/antigravity/", HARNESS_CONFIG),
                    "antigravity"),
    "rex": (("dotfiles/rex/", *MUX, "tools/helpers/bin/rex", f"{ENGINE}rex_", f"{CHECKS}check_rex_runtime.py",
            HARNESS_CONFIG),
            "rex"),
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
    return names, out("diff", base, "--", "installer/manifest.toml")


def selected(paths: set[str], manifest_diff: str) -> list[str]:
    """Runtime checks the changed paths (or a manifest diff naming the tool as a whole word) call for."""
    lines = [line for line in manifest_diff.splitlines() if line[:1] in "+-" and line[:3] not in ("+++", "---")]
    named = {name: re.compile(rf"(?<![\w-]){re.escape(dependency)}(?![\w-])")
             for name, (_, dependency) in RUNTIME.items()}
    return [name for name, (prefixes, _) in RUNTIME.items()
            if any(named[name].search(line) for line in lines) or any(path.startswith(prefixes) for path in paths)]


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
                run(["node", str(root / CHECKS / check)], env=env, quiet=True, retries=retries)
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
            run([sys.executable, str(root / CHECKS / f"check_{name}_runtime.py")], env=env, retries=retries)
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


RUNTIME_ONLY = "[check_all] RUNTIME-ONLY "
NOT_HERE = "the pytest suite not run here, CI is its gate"


def runtime_only_refusal(args: argparse.Namespace) -> str | None:
    """Why the parsed flags cannot run with --runtime-only, or None."""
    if not args.changed:
        return "--runtime-only needs --changed [REF]: it runs only the runtime checks the changes since REF need"
    given = {"--jobs": args.jobs is not None, "pytest arguments": bool(args.pytest_args)}
    clashes = [flag for flag, present in given.items() if present]
    if clashes:
        return (f"--runtime-only runs no pytest suite, so it refuses {', '.join(clashes)} (CI runs the suite; the "
                "full gate, --changed, runs on the default branch)")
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
    ours, pytest_args = (argv[:argv.index("--")], argv[argv.index("--") + 1:]) if "--" in argv else (argv, [])
    args = parser.parse_args(ours)
    args.pytest_args = pytest_args
    if args.runtime_only and (refusal := runtime_only_refusal(args)):
        parser.error(refusal)
    args.jobs = args.jobs or "auto"
    return args


def main(argv: list[str] | None = None) -> int:
    args = parse(sys.argv[1:] if argv is None else argv)
    retries = Retries(enabled=not args.no_retry)
    env = source_environment(os.environ)
    # One run id for every test of this gate: the orphan check counts that prefix's processes only.
    env.setdefault("FAKE_REX_RUN", f"{os.getpid()}{secrets.token_hex(3)}")
    closing = runtime_only_summary(None) if args.runtime_only else None
    try:
        if args.runtime_only:
            try:
                passed, skipped = runtime_checks(ROOT, args.changed, env, retries)
            except subprocess.CalledProcessError as error:
                closing = runtime_only_summary(None, failed=check_name(list(map(str, error.cmd))))
                raise
            closing = runtime_only_summary(passed, skipped)
            return 0
        return local_gate(args, retries, env)
    except subprocess.CalledProcessError:  # a failed runtime check, already labelled FAILED
        return 1
    finally:  # passed or failed, the gate ends with what was flaky, then what --runtime-only ran
        for line in flaky_summary(retries.flaky):
            print(line, flush=True)
        if closing is not None:
            print(closing, flush=True)


def local_gate(args: argparse.Namespace, retries: Retries, env: dict[str, str]) -> int:
    """The pytest suite and, with --changed, the runtime checks."""
    if not pytest_suite(args.jobs, args.pytest_args, hermetic_env(env), retries):
        return 1
    print(PASSED, flush=True)
    if args.changed:
        runtime_checks(ROOT, args.changed, env, retries)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
