"""`sync.py verify`: the installed-runtime probes of installer/checks (stage 7f; drift and --live come in stage 15).

  sync.py verify [--changed [REF]]

Each probe checks a harness or tool as installed on this machine: the Pi node checks, check_claude_runtime.py (the
pinned claude only), check_worktrunk_runtime.py, check_antigravity_runtime.py (offline), check_provider_smoke.py --provider herdr (the
Herdr provider's live smoke, read-only: it replaced check_herdr_runtime.py, #211) and check_rex_runtime.py (offline,
never starting a Rex server). One backend per machine (#239): the rex and herdr probes run only where the home has that
backend (its install record lists the component, or the recorded profile names it as its mux_backend; with no record,
the command on PATH decides), any other is skipped. Without --changed every probe runs; with --changed [REF]
(default origin/main, uncommitted work included; with HEAD at REF, as on main after a merge, since HEAD's first
parent) only those the paths changed since REF call for (RUNTIME; a change of the manifest or installer/mise.toml counts
when its diff names the tool as a whole word): a promotion pull request's workstation gate, as `check_all.py --changed --runtime-only` ran them
before 7f. A probe whose runtime is missing is reported as skipped (Rex too where its rex shim finds no Rex.app), never
as passing; a failed probe is retried once at once (passing then, it is reported FLAKY). It ends with
`[verify] passed|FAILED ...`. Exit: 0 passed (skipped probes included), 1 a probe failed, 2 the changes since REF
cannot be listed.

Standard library only, like sync.py: the probes' environment (probe_environment) is the test kit's source environment,
which the installer's tests keep equal.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tomllib
from collections.abc import Mapping
from dataclasses import dataclass, field
from pathlib import Path

from loomatic_paths import INSTALL_RECORD

ROOT = Path(__file__).resolve().parents[3]
PREFIX = "[verify] "
FAILED = f"{PREFIX}FAILED "
RETRY = f"{PREFIX}RETRY "
FLAKY = f"{PREFIX}FLAKY "
FLAKY_END = " (failed once, passed on retry)"


@dataclass
class Retries:
    """Whether a failure gets its one retry, and what passed only on it (flaky)."""
    enabled: bool = True
    flaky: list[str] = field(default_factory=list)


def flaky_summary(flaky: list[str]) -> list[str]:
    """The closing FLAKY lines: one per probe that failed once and passed on its retry."""
    return [f"{FLAKY}{name}{FLAKY_END}" for name in dict.fromkeys(flaky)]


def probe_environment(environ: Mapping[str, str]) -> dict[str, str]:
    """The probes' environment: no bytecode, no global Git config, no Rex or Herdr agent setup, no terminal notice
    (the test kit's loomatic_testkit.environment.source_environment, which the installer's tests compare)."""
    return dict(environ) | {"PYTHONDONTWRITEBYTECODE": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                            "LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0",
                            "MUX_NOTICE_TTY": "none"}


def check_name(command: list[str]) -> str:
    """The label of a probe: its script's file name (the whole command when it has none)."""
    return next((Path(arg).name for arg in command[1:] if arg.endswith((".py", ".mjs"))), " ".join(command))


def run(command: list[str], *, env: dict[str, str], quiet: bool = False, retries: Retries | None = None) -> None:
    """A probe; with enabled `retries` a failure is retried once at once, with the same environment."""
    def attempt() -> int:
        if not quiet:
            return subprocess.run(command, cwd=ROOT, env=env, check=False).returncode
        result = subprocess.run(command, cwd=ROOT, env=env, text=True, capture_output=True, check=False)
        if result.returncode:
            print(result.stdout, end="", flush=True)
            print(result.stderr, end="", file=sys.stderr, flush=True)
        return result.returncode

    print(f"{PREFIX}Running: {' '.join(command)}", flush=True)
    code = attempt()
    if code and retries and retries.enabled:
        name = check_name(command)
        print(f"{RETRY}{name} (exit {code}); retrying it once", flush=True)
        code = attempt()
        if not code:
            retries.flaky.append(name)
            print(f"{PREFIX}passed {name} on retry", flush=True)
    if code:
        print(f"{FAILED}{check_name(command)} (exit {code})", flush=True)
        raise subprocess.CalledProcessError(code, command)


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
# probe -> path prefixes that call for it, and the word (or words) whose whole-word mention in a diff of the manifest or
# installer/mise.toml (the pins moved to the package lists, #171) calls for it too.
# The installer's engine (ENGINE) and its runtime probes (CHECKS) by repository path (#174); ENGINE's harness_config.py
# and its harness package (the harness registry, #239) are imported by every harness's installer, so each calls for
# every one of their probes (HARNESS_CONFIG names both).
ENGINE = "installer/lib/loomatic_installer/"
CHECKS = "installer/checks/"
HARNESS_CONFIG = (f"{ENGINE}harness_config.py", f"{ENGINE}harness/")
RUNTIME = {
    "pi": (("dotfiles/pi/", "pi-packages/", "skills/", "contracts/", "tools/engram/bin/", "tools/engram/hooks/",
            "tools/engram/lib/", "tools/mux/bin/lane", *LANE_ENGINE, *MUX_JOB,
            f"{CHECKS}check_pi_", f"{ENGINE}pi_config.py", f"{ENGINE}skill_selection.py",
            "tests/pi-testkit/pi_sdk.mjs", "tests/pi-testkit/lane_markers.mjs", "tools/helpers/bin/safe-run",
            "tools/forge/lib/", *HARNESS_CONFIG),
           "pi-coding-agent"),  # npm:@earendil-works/pi-coding-agent in installer/mise.toml
    "claude": (("dotfiles/claude/", "skills/", "contracts/", f"{ENGINE}claude_config.py", f"{ENGINE}skill_selection.py",
                "tools/forge/lib/", f"{CHECKS}check_claude_runtime.py", *HARNESS_CONFIG),
               "claude-code"),  # aqua:anthropics/claude-code in installer/mise.toml
    "worktrunk": (("dotfiles/worktrunk/", f"{ENGINE}worktrunk_config.py", f"{CHECKS}check_worktrunk_runtime.py",
                   "tests/testkit/src/lane_markers.py", "tools/helpers/bin/wt-hydrate", *HARNESS_CONFIG), "worktrunk"),
    # Both backends' checks cover all of MUX: their own packages, and the shared modules' installed copies; Herdr's
    # also covers its launchers and plugins (herdr/bin and herdr/plugins before #174).
    "herdr": (("dotfiles/herdr/", *MUX, "tools/mux/bin/herdr-", "tools/mux/herdr-plugins/",
               "tools/helpers/bin/via-egress", "tools/helpers/bin/via-mac-egress",
               f"{CHECKS}check_provider_smoke.py", *HARNESS_CONFIG),
              "herdr"),
    # It copies the shared skills/ tree, the engram-memory skill (skills/engram-memory) included.
    "antigravity": (("dotfiles/antigravity/", "skills/",
                     f"{ENGINE}antigravity_config.py", f"{ENGINE}skill_selection.py", "tools/forge/lib/",
                     f"{CHECKS}check_antigravity_runtime.py", *HARNESS_CONFIG),
                    ("antigravity", "antigravity-cli")),  # http:antigravity-cli in installer/mise.toml
    "rex": (("dotfiles/rex/", *MUX, "tools/helpers/bin/rex", f"{ENGINE}rex_", f"{CHECKS}check_rex_runtime.py",
            *HARNESS_CONFIG),
            "rex"),
}
# The multiplexer backends' probes, each named as its component and its backend (one backend per machine, #239).
BACKENDS = ("rex", "herdr")
_PROFILE_NAME = re.compile(r"[a-z][a-z0-9-]*")  # bootstrap_app.profiles' names


def home_backends(home: Path, root: Path = ROOT) -> set[str] | None:
    """The multiplexer backends this home has, from its install record: the rex and herdr components it lists and the
    backend its profile names (mux_backend in installer/profiles: access-only's Rex is a manual step, no component);
    None without a readable record (no install here: the command on PATH decides, as before)."""
    try:
        record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if not isinstance(record, dict) or record.get("format") != 1:
        return None
    found = {name for name in record.get("components") or [] if name in BACKENDS}
    profile = record.get("profile")
    if isinstance(profile, str) and _PROFILE_NAME.fullmatch(profile):
        try:
            backend = tomllib.loads((root / "installer/profiles" / f"{profile}.toml").read_text(encoding="utf-8"))
        except (OSError, ValueError):
            backend = {}
        if backend.get("mux_backend") in BACKENDS:
            found.add(backend["mux_backend"])
    return found


# The files whose diff calls for a probe naming its tool (RUNTIME's words).
PIN_FILES = ("installer/manifest.toml", "installer/mise.toml")
# probe -> the command it needs on PATH, when not named after the probe
COMMANDS = {"worktrunk": "wt", "antigravity": "agy"}
# probe -> its command line under installer/checks, when not check_<name>_runtime.py
SCRIPTS = {"herdr": ("check_provider_smoke.py", "--provider", "herdr")}
PI_CHECKS = ("check_pi_runtime.mjs", "check_pi_packages.mjs", "check_pi_engram_extension.mjs", "check_pi_render.mjs",
             "check_pi_background.mjs")


def changed_paths(root: Path, ref: str) -> tuple[set[str], str]:
    """The paths changed since the merge base of REF and HEAD (uncommitted and untracked included) and the diff of
    the files that hold pins (PIN_FILES: the manifest and installer/mise.toml, #171). When HEAD is that merge base (the
    default branch right after a merge or a pull, HEAD at REF), the base is HEAD's first parent instead: the last
    commit's changes, a merge's whole branch."""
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
    return names, out("diff", base, "--", *PIN_FILES)


def selected(paths: set[str], manifest_diff: str) -> list[str]:
    """The probes the changed paths (or a diff of PIN_FILES naming the tool as a whole word) call for."""
    lines = [line for line in manifest_diff.splitlines() if line[:1] in "+-" and line[:3] not in ("+++", "---")]
    named = {name: re.compile("|".join(rf"(?<![\w-]){re.escape(word)}(?![\w-])"
                                       for word in ((words,) if isinstance(words, str) else words)))
             for name, (_, words) in RUNTIME.items()}
    return [name for name, (prefixes, _) in RUNTIME.items()
            if any(named[name].search(line) for line in lines) or any(path.startswith(prefixes) for path in paths)]


def pinned_claude() -> tuple[bool, str]:
    from check_claude_runtime import pinned_claude as probe  # installer/checks, on sys.path through sync.py

    return probe()


def missing_rex_cli() -> str | None:
    from check_rex_runtime import missing_rex_cli as probe  # installer/checks, on sys.path through sync.py

    return probe()


def runtime_checks(root: Path, ref: str | None, env: dict[str, str],
                   retries: Retries | None = None, home: Path | None = None) -> tuple[list[str], list[str]]:
    """The probes the changes since REF need (every probe when REF is None); (passed, skipped). A backend's probe runs
    only where HOME (default: this user's) has that backend (home_backends). A failed probe raises (after its retry); so
    does a failure to list the changes (git's CalledProcessError, cmd[0] "git")."""
    passed: list[str] = []
    skipped: list[str] = []
    backends = home_backends(Path.home() if home is None else home, root)
    for name in (selected(*changed_paths(root, ref)) if ref else list(RUNTIME)):
        if name in BACKENDS and backends is not None and name not in backends:
            # One backend per machine: never a failure for the backend this machine does not install.
            print(f"{PREFIX}Skipped {name} runtime check: this home's install record has no {name} backend")
            skipped.append(name)
            continue
        if name == "pi":
            if not shutil.which("node") or not shutil.which("pi"):
                print(f"{PREFIX}Skipped Pi runtime checks: node or pi is not installed")
                skipped.append(name)
                continue
            for check in PI_CHECKS:
                run(["node", str(root / CHECKS / check)], env=env, quiet=True, retries=retries)
        elif name == "claude" and not (claude := pinned_claude())[0]:
            print(f"{PREFIX}Skipped check_claude_runtime.py: {claude[1]}")
            skipped.append(name)
            continue
        elif name == "rex" and shutil.which("rex") and (why := missing_rex_cli()):
            # The managed rex shim on a Mac without Rex.app: no Rex to check here (Herdr may be its backend).
            print(f"{PREFIX}Skipped check_rex_runtime.py: {why}")
            skipped.append(name)
            continue
        elif not shutil.which(COMMANDS.get(name, name)):
            print(f"{PREFIX}Skipped {name} runtime check: {COMMANDS.get(name, name)} is not installed")
            skipped.append(name)
            continue
        else:
            script, *arguments = SCRIPTS.get(name, (f"check_{name}_runtime.py",))
            run([sys.executable, str(root / CHECKS / script), *arguments], env=env, retries=retries)
        passed.append(name)
    print(runtime_summary(ref, passed, skipped))
    return passed, skipped


def runtime_summary(ref: str | None, passed: list[str], skipped: list[str]) -> str:
    """The runtime line: what ran and passed, what was skipped; never "passed" for a skipped probe."""
    scope = f" for paths changed since {ref}" if ref else ""
    if not passed and not skipped:
        return f"{PREFIX}No runtime checks selected{scope}"
    ran = f"passed: {', '.join(passed)}" if passed else "none ran"
    rest = f"; skipped (not passing): {', '.join(skipped)}" if skipped else ""
    return f"{PREFIX}Runtime checks{scope}: {ran}{rest}"


def summary(passed: list[str] | None, skipped: list[str] | None = None, failed: str = "") -> str:
    """The closing line: what passed, what was skipped (never passing), or where it failed."""
    if passed is None:
        where = f" at {failed}" if failed else " (it did not finish)"
        return f"{PREFIX}FAILED{where}"
    if passed or skipped:
        ran = f"runtime checks passed: {', '.join(passed) or 'none'}"
        rest = f"; skipped (not passing): {', '.join(skipped or [])}" if skipped else ""
    else:
        ran, rest = "no runtime check selected", ""
    return f"{PREFIX}passed ({ran}{rest})"


def parse(argv: list[str], program: str = "sync.py verify") -> argparse.Namespace:
    parser = argparse.ArgumentParser(prog=program, description=__doc__.split("\n\n")[0])
    parser.add_argument("--changed", nargs="?", const="origin/main", metavar="REF",
                        help="only the probes the changes since REF call for (default origin/main); without it, every "
                             "probe")
    parser.add_argument("--no-retry", action="store_true", help="fail on a probe's first failure (no retry)")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None, program: str = "sync.py verify") -> int:
    args = parse(sys.argv[1:] if argv is None else argv, program)
    retries = Retries(enabled=not args.no_retry)
    env = probe_environment(os.environ)
    closing = summary(None)
    try:
        try:
            passed, skipped = runtime_checks(ROOT, args.changed, env, retries)
        except subprocess.CalledProcessError as error:
            if error.cmd[0] == "git":
                print(f"{PREFIX}cannot list the changes since {args.changed}: {(error.stderr or '').strip() or error}",
                      file=sys.stderr, flush=True)
                closing = summary(None, failed=f"the changes since {args.changed}")
                return 2
            closing = summary(None, failed=check_name(list(map(str, error.cmd))))
            return 1
        closing = summary(passed, skipped)
        return 0
    finally:  # passed or failed, it ends with what was flaky, then the closing line
        for line in flaky_summary(retries.flaky):
            print(line, flush=True)
        print(closing, flush=True)
