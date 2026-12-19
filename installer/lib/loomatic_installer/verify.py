"""`sync.py verify`: the installed-runtime probes of installer/checks (7f), with --live the live ones (stage 15).

  sync.py verify [--changed [REF]] [--live]

Each probe checks a harness or tool as installed on this machine: the Pi node checks, check_claude_runtime.py (the
pinned claude only), check_worktrunk_runtime.py, check_antigravity_runtime.py (offline), check_herdr_runtime.py
(offline: the Herdr CLI, config and installed helpers, no server) and check_rex_runtime.py (offline, never starting a
Rex server). Bare verify contacts no multiplexer server and no account: it is the CI-safe one. One backend per machine
(#239): the rex and herdr probes run only where the home has that backend (its install record lists the component, or
the recorded profile names it as its mux_backend; with no record, the command on PATH decides), any other is skipped.
Without --changed every probe runs; with --changed [REF] (default origin/main, uncommitted work included; with HEAD at
REF, as on main after a merge, since HEAD's first parent) only those the paths changed since REF call for (RUNTIME; a
change of the manifest or installer/mise.toml counts when its diff names the tool as a whole word): a promotion pull
request's workstation gate, as `check_all.py --changed --runtime-only` ran them before 7f. A probe whose runtime is
missing is reported as skipped (Rex too where its rex shim finds no Rex.app), never as passing; a failed probe is
retried once at once (passing then, it is reported FLAKY). It ends with `[verify] passed|FAILED ...`. Exit: 0 passed
(skipped probes included), 1 a probe failed, 2 the changes since REF cannot be listed, 3 --live refused under CI or
GitHub Actions.

--live (explicit, on a workstation; refused when CI or GITHUB_ACTIONS is present, empty included) runs the same probes,
then the live ones (LIVE), each only
where this home has it: check_provider_smoke.py --provider rex|herdr --write for each backend the home has and whose
terminal is current (a recorded other backend is skipped, never passing; a Herdr pane wins over inherited Rex state),
with its read-only calls and a scratch mux-job and mux-service it opens and closes on the server already running (none
is ever started), and, for a component its install record lists, check_claude_auth.py (`claude auth status --json`
only), check_pi_credentials.py (Pi's local auth.json, offline) and the three Codex diagnostics (check_codex_agents.py
--runtime-models, check_codex_plugins.py, check_codex_skills.py: adapters for tests/repo's CLIs). No login, token
refresh, model prompt or install. A live probe whose command is missing, or whose component the record does not list,
is skipped (never passing); --changed selects live probes as it does the others, and they get the same retry.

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
    (the test kit's loomatic_testkit.environment.source_environment, which the installer's tests compare; the notice
    under loomux's name and its former one, read for one release, #310)."""
    return dict(environ) | {"PYTHONDONTWRITEBYTECODE": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                            "LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0",
                            "LOOMUX_NOTICE_TTY": "none", "MUX_NOTICE_TTY": "none"}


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


# The loomux unit's Go packages (#310: one binary, tools/loomux/cmd/loomux, whose name picks the command).
LOOMUX_PACKAGES = "tools/loomux/internal/"
# The lane engine `lane` runs and the packages it imports: its session hook, the heavy slots, the providers (the Rex
# client and the Herdr library among them) and the shared helpers, with the one binary's entry.
LANE_ENGINE = ("tools/loomux/cmd/loomux/", *(f"{LOOMUX_PACKAGES}{name}/" for name in (
    "lane", "lanesession", "heavy", "job", "provider", "pty", "pyjson", "shared")))
# loomux-job, which Pi's job_wait runs (check_pi_packages.mjs): the binary's entry, the dispatcher, the job and service
# cores, the runners (entries) and the providers they use.
MUX_JOB = ("tools/loomux/cmd/loomux/", *(f"{LOOMUX_PACKAGES}{name}/" for name in (
    "dispatch", "job", "service", "entries", "provider", "pty", "pyjson", "shared")))
# The mux component's sources (tools/loomux) that both backends' checks cover, as its Python sources did: the
# binary's entry, its packages and the orchestration skill; not git-ff-default's (gitff), the provider fakes, the
# example routing table or the documentation.
MUX = ("tools/loomux/cmd/loomux/", *(f"{LOOMUX_PACKAGES}{name}/" for name in (
    "autoname", "dispatch", "entries", "heavy", "job", "lane", "lanesession", "notify", "provider", "pty", "pyjson",
    "service", "shared", "smoke")), "skills/orchestration/")
# probe -> path prefixes that call for it, and the word (or words) whose whole-word mention in a diff of the manifest or
# installer/mise.toml (the pins moved to the package lists, #171) calls for it too.
# The installer's engine (ENGINE) and its runtime probes (CHECKS) by repository path (#174); ENGINE's harness_config.py
# and its harness package (the harness registry, #239) are imported by every harness's installer, so each calls for
# every one of their probes (HARNESS_CONFIG names both).
ENGINE = "installer/lib/loomatic_installer/"
CHECKS = "installer/checks/"
HARNESS_CONFIG = (f"{ENGINE}harness_config.py", f"{ENGINE}harness/")
RUNTIME = {
    # The memory CLI and its hook, Go commands (#306): their commands and packages, not the fake core of the tests.
    "pi": (("dotfiles/pi/", "pi-packages/", "skills/", "contracts/", "tools/engram/cmd/", "tools/engram/internal/memory/",
            "tools/engram/internal/hook/", "tools/engram/internal/pyjson/", *LANE_ENGINE, *MUX_JOB,
            f"{CHECKS}check_pi_", f"{ENGINE}pi_config.py", f"{ENGINE}skill_selection.py",
            "tests/pi-testkit/pi_sdk.mjs", "tests/pi-testkit/lane_markers.mjs", "tools/helpers/bin/safe-run",
            *HARNESS_CONFIG),
           "pi-coding-agent"),  # npm:@earendil-works/pi-coding-agent in installer/mise.toml
    "claude": (("dotfiles/claude/", "skills/", "contracts/", f"{ENGINE}claude_config.py", f"{ENGINE}skill_selection.py",
                f"{CHECKS}check_claude_runtime.py", *HARNESS_CONFIG),
               "claude-code"),  # aqua:anthropics/claude-code in installer/mise.toml
    "worktrunk": (("dotfiles/worktrunk/", f"{ENGINE}worktrunk_config.py", f"{CHECKS}check_worktrunk_runtime.py",
                   "tests/testkit/src/lane_markers.py", "tools/helpers/cmd/wt-hydrate/", "tools/helpers/internal/wthydrate/",
                   *HARNESS_CONFIG), "worktrunk"),
    # Both backends' checks cover all of MUX: the one binary both run; Herdr's also covers its plugins (herdr/plugins
    # before #174).
    "herdr": (("dotfiles/herdr/", *MUX, "tools/loomux/herdr-plugins/",
               "tools/helpers/cmd/via-egress/", "tools/helpers/internal/viaegress/",
               f"{CHECKS}check_herdr_runtime.py", f"{CHECKS}check_provider_smoke.py", f"{CHECKS}checkout_loomux.py",
               *HARNESS_CONFIG),
              "herdr"),
    # It copies the shared skills/ tree, the engram-memory skill (skills/engram-memory) included.
    "antigravity": (("dotfiles/antigravity/", "skills/",
                     f"{ENGINE}antigravity_config.py", f"{ENGINE}skill_selection.py",
                     f"{CHECKS}check_antigravity_runtime.py", *HARNESS_CONFIG),
                    ("antigravity", "antigravity-cli")),  # http:antigravity-cli in installer/mise.toml
    "rex": (("dotfiles/rex/", *MUX, "tools/helpers/bin/rex", "tools/helpers/cmd/rex-app-settings/",
            "tools/helpers/internal/rexappsettings/", f"{ENGINE}rex_", f"{CHECKS}check_rex_runtime.py", *HARNESS_CONFIG),
            "rex"),
}
# The components with a live probe only (verify --live), selected by --changed as RUNTIME's are.
LIVE_ONLY = {
    "codex": (("dotfiles/codex/", "skills/", "contracts/", f"{ENGINE}codex_source_inventory.py",
               f"{ENGINE}render_codex_config.py", f"{ENGINE}skill_selection.py", f"{ENGINE}bootstrap_app/codex.py",
               "tests/repo/check_codex_", "tests/repo/codex_prompt_skills.py", f"{CHECKS}check_codex_",
               f"{CHECKS}codex_live.py", *HARNESS_CONFIG),
              "codex"),  # aqua:openai/codex in installer/mise.toml
}
# component -> its live probes (installer/checks command lines), in this order. The backends' run for each backend the
# home has (home_backends); the harnesses' only for a component the install record lists (home_components).
LIVE = {
    "claude": (("check_claude_auth.py",),),
    "pi": (("check_pi_credentials.py",),),
    "codex": (("check_codex_agents.py", "--runtime-models"), ("check_codex_plugins.py",), ("check_codex_skills.py",)),
    "herdr": (("check_provider_smoke.py", "--provider", "herdr", "--write"),),
    "rex": (("check_provider_smoke.py", "--provider", "rex", "--write"),),
}
# component -> the paths that call for its live probes besides its RUNTIME (or LIVE_ONLY) entry: their own programs.
# check_provider_smoke.py imports checkout_loomux.py (the loomux binary built from the checkout).
LIVE_PATHS = {"claude": (f"{CHECKS}check_claude_auth.py",),
              "rex": (f"{CHECKS}check_provider_smoke.py", f"{CHECKS}checkout_loomux.py")}
CI_REFUSAL = 3


def live_table() -> dict[str, tuple[tuple[str, ...], str | tuple[str, ...]]]:
    """The selection table of the live probes: RUNTIME's and LIVE_ONLY's entries with LIVE_PATHS added."""
    return {name: ((*prefixes, *LIVE_PATHS.get(name, ())), words)
            for name, (prefixes, words) in {**RUNTIME, **LIVE_ONLY}.items() if name in LIVE}
# The multiplexer backends' probes, each named as its component and its backend (one backend per machine, #239).
BACKENDS = ("rex", "herdr")
_PROFILE_NAME = re.compile(r"[a-z][a-z0-9-]*")  # bootstrap_app.profiles' names


def install_record(home: Path) -> dict | None:
    """This home's install record (format 1), None when missing or unreadable."""
    try:
        record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    return record if isinstance(record, dict) and record.get("format") == 1 else None


def home_components(home: Path) -> set[str] | None:
    """The components this home's install record lists; None without a readable record."""
    record = install_record(home)
    if record is None:
        return None
    return {name for name in record.get("components") or [] if isinstance(name, str)}


def home_backends(home: Path, root: Path = ROOT) -> set[str] | None:
    """The multiplexer backends this home has, from its install record: the rex and herdr components it lists and the
    backend its profile names (mux_backend in installer/profiles: access-only's Rex is a manual step, no component);
    None without a readable record (no install here: the command on PATH decides, as before)."""
    record = install_record(home)
    if record is None:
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


def selected(paths: set[str], manifest_diff: str,
             table: Mapping[str, tuple[tuple[str, ...], str | tuple[str, ...]]] = RUNTIME) -> list[str]:
    """The probes of TABLE (RUNTIME's by default) the changed paths (or a diff of PIN_FILES naming the tool as a whole
    word) call for."""
    lines = [line for line in manifest_diff.splitlines() if line[:1] in "+-" and line[:3] not in ("+++", "---")]
    named = {name: re.compile("|".join(rf"(?<![\w-]){re.escape(word)}(?![\w-])"
                                       for word in ((words,) if isinstance(words, str) else words)))
             for name, (_, words) in table.items()}
    return [name for name, (prefixes, _) in table.items()
            if any(named[name].search(line) for line in lines) or any(path.startswith(prefixes) for path in paths)]


def pinned_claude() -> tuple[bool, str]:
    from check_claude_runtime import pinned_claude as probe  # installer/checks, on sys.path through sync.py

    return probe()


def missing_rex_cli() -> str | None:
    from check_rex_runtime import missing_rex_cli as probe  # installer/checks, on sys.path through sync.py

    return probe()


def provider_write_terminal_reason(name: str, environ: Mapping[str, str]) -> str | None:
    """The provider smoke's terminal guard, loaded only when a live backend probe needs it.

    installer/checks is deliberately absent from the loomatic-installer wheel; sync.py adds it to sys.path before a
    live check, as it does for pinned_claude() and missing_rex_cli().
    """
    from check_provider_smoke import provider_write_terminal_reason as smoke_terminal_reason

    return smoke_terminal_reason(name, environ)


def runtime_checks(root: Path, ref: str | None, env: dict[str, str], retries: Retries | None = None,
                   home: Path | None = None, *, live: bool = False) -> tuple[list[str], list[str]]:
    """The probes the changes since REF need (every probe when REF is None), then with LIVE the live ones (live_checks);
    (passed, skipped). A backend's probe runs only where HOME (default: this user's) has that backend (home_backends).
    A failed probe raises (after its retry); so does a failure to list the changes (git's CalledProcessError, cmd[0]
    "git")."""
    passed: list[str] = []
    skipped: list[str] = []
    home = Path.home() if home is None else home
    backends = home_backends(home, root)
    changes = changed_paths(root, ref) if ref else None
    for name in (selected(*changes) if changes else list(RUNTIME)):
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
            run([sys.executable, str(root / CHECKS / f"check_{name}_runtime.py")], env=env, retries=retries)
        passed.append(name)
    if live:
        live_checks(root, changes, env, retries, home, backends, passed, skipped)
    print(runtime_summary(ref, passed, skipped))
    return passed, skipped


def live_reason(name: str, components: set[str] | None, backends: set[str] | None,
                environ: Mapping[str, str]) -> str | None:
    """Why component NAME's live probes do not run on this home (None: they run): a backend this home does not have,
    a harness its install record does not list, or a missing command."""
    if name in BACKENDS:
        if backends is None:
            return "this home has no install record naming its components"
        if name not in backends:
            return f"this home's install record has no {name} backend"
        if name == "rex" and shutil.which("rex") and (why := missing_rex_cli()):
            return why
        if why := provider_write_terminal_reason(name, environ):
            return why
    elif components is None:
        return "this home has no install record naming its components"
    elif name not in components:
        return f"this home's install record does not select the {name} component"
    if not shutil.which(name):
        return f"{name} is not installed"
    return None


def live_checks(root: Path, changes: tuple[set[str], str] | None, env: dict[str, str], retries: Retries | None,
                home: Path, backends: set[str] | None, passed: list[str], skipped: list[str]) -> None:
    """verify --live's probes (LIVE), for the components the changes call for (every one without CHANGES), each only
    where this home has it (live_reason); appended to PASSED and SKIPPED as "<name> live" ("codex", whose probes are
    live only). A failed probe raises (after its retry)."""
    names = selected(*changes, live_table()) if changes else list(LIVE)
    components = home_components(home)
    for name in LIVE:
        if name not in names:
            continue
        label = name if name in LIVE_ONLY else f"{name} live"
        if why := live_reason(name, components, backends, env):
            print(f"{PREFIX}Skipped {name} live check: {why}")
            skipped.append(label)
            continue
        for script, *arguments in LIVE[name]:
            run([sys.executable, str(root / CHECKS / script), *arguments], env=env, retries=retries)
        passed.append(label)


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
    parser.add_argument("--live", action="store_true",
                        help="also the live probes, on a workstation only (refused when CI or GITHUB_ACTIONS is set): "
                             "provider smoke with --write on its running server (never started), claude auth status, "
                             "Pi's local credentials and the Codex diagnostics, for the components this home has")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None, program: str = "sync.py verify") -> int:
    args = parse(sys.argv[1:] if argv is None else argv, program)
    if args.live and any(name in os.environ for name in ("CI", "GITHUB_ACTIONS")):
        # A hard boundary, not a workflow convention: live probes contact servers and accounts (stage 15, VL-3).
        print(f"{PREFIX}refusing --live: CI or GITHUB_ACTIONS is set ({program} --live runs on a workstation only; "
              "bare verify is the CI one)", file=sys.stderr, flush=True)
        return CI_REFUSAL
    retries = Retries(enabled=not args.no_retry)
    env = probe_environment(os.environ)
    closing = summary(None)
    try:
        try:
            passed, skipped = runtime_checks(ROOT, args.changed, env, retries, live=args.live)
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
