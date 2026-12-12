"""Multiplexer-neutral launchers: choose Rex or Herdr, then run the tool on that backend (docs/mux.md).

`lane` and `lane-heavy` run in-process on both backends (the lane engine, mux_lane, and mux_heavy). `mux-layout`,
`mux-service` and `mux-job` are the neutral names of `herdr-layout`, `herdr-service` and `herdr-job`: on the Herdr
backend they exec the Herdr tool unchanged, after mapping the neutral environment names onto the Herdr ones; on the
Rex backend they call `main(argv)` of the tool's `mux_rex` module; while that module is missing, they exit 69 and
say so. `mux backend` reports the choice and its source; `mux backend set rex|herdr` records this machine's choice.

There is no built-in backend (issue #142). Without a choice (no MUX_BACKEND, no Rex or Herdr session, no
`backend` in this machine's config.toml), a command that creates something (`lane start`, `mux-job run`,
`mux-service start`, `mux-layout`) exits 2 with the `mux backend set` hint, while a command keyed by an existing
record runs on that record's backend: a lane's start record names it (`lane` runs the lane engine with no
backend of its own), a job's or a service's record lives in its backend's state directory.
"""
from __future__ import annotations

import contextlib
import importlib
import json
import os
import re
import shutil
import stat
import sys
import tempfile
import tomllib
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path

BACKENDS = ("rex", "herdr")
SET_HINT = "mux backend set rex|herdr"
EX_UNAVAILABLE = 69
EX_USAGE = 2


@dataclass(frozen=True)
class Tool:
    herdr: str | None  # the Herdr command it runs on the Herdr backend; None: a recorded parity gap (exit 69)
    # the module whose main(argv) runs it on the Rex backend; None: the Herdr command on both (shared_module, when
    # set, takes precedence over both)
    rex_module: str | None
    rex_step: str  # where that module comes from
    shared_module: str | None = None  # module whose main(argv) runs in-process on both backends


TOOLS = {
    # lane: the lane engine in-process on both backends (run_lane); a lane's start record names its backend.
    "lane": Tool(None, "mux_rex.lane", "mux_lane"),
    "mux-layout": Tool("herdr-layout", "mux_rex.layout", "mux_rex.layout"),
    "mux-service": Tool("herdr-service", "mux_rex.service", "mux_rex.service"),
    # mux-job: both backends share mux_job's core; herdr-job runs mux_herdr.job.
    "mux-job": Tool("herdr-job", "mux_rex.job", "mux-job"),
    # mux_heavy's slots (/tmp/herdr-heavy-<uid>) are shared by Herdr and Rex lanes: one in-process module for both.
    "lane-heavy": Tool("herdr-heavy", None, "mux_heavy", shared_module="mux_heavy"),
}

# Where each backend keeps a tool's records, under ${XDG_STATE_HOME:-~/.local/state}: with no backend chosen, a
# command keyed by records runs on the backend holding them (record_backend). `lane` needs none of this: a lane's
# start record names its backend, and the lane engine follows it (run_lane with no backend).
RECORD_DIRS = {
    "mux-job": {"rex": ("mux-job", "rex"), "herdr": ("mux-job", "herdr")},
    "mux-service": {"rex": ("mux-service", "rex"), "herdr": ("herdr-service",)},
}
# Per tool and subcommand: the options that take a value (so the rest are record names), and whether the
# subcommand without names lists every record (else it takes names). A subcommand missing here (run, start, the
# hidden runners) creates something or belongs to a backend's own window: it needs a choice.
RECORD_NAME = re.compile(r"[a-z][a-z0-9-]{0,27}")  # a job's or a service's name (mux_job.core, mux_service.core)
RECORD_COMMANDS: dict[str, dict[str, tuple[frozenset[str], bool]]] = {
    "mux-job": {
        "wait": (frozenset({"--timeout-min", "--thread"}), False),
        "log": (frozenset({"--lines"}), False),
        "stop": (frozenset(), False),
        "status": (frozenset(), True),
        "clean": (frozenset(), True),
        "prune": (frozenset(), True),
    },
    "mux-service": {
        "stop": (frozenset({"--machine"}), False),
        "restart": (frozenset({"--workspace", "--session", "--machine"}), False),
        "list": (frozenset({"--machine"}), True),
    },
}

# Neutral environment names and the Herdr names they stand for (longest prefix first), for the Herdr tools this
# launcher execs. A lane setting has one name, LANE_<X> (mux_shared.lane_env), with no Herdr name.
ENV_PREFIXES = (("LANE_HEAVY_", "HERDR_HEAVY_"), ("MUX_SERVICE_", "HERDR_SERVICE_"), ("MUX_JOB_", "HERDR_JOB_"))
ENV_NAMES = {"MUX_CALL_S": "HERDR_CALL_S"}
ENV_NAME = re.compile(r"[A-Z][A-Z0-9_]*")

USAGE = """usage: mux backend [--json]
       mux backend set rex|herdr
       mux handoff [OPTIONS] [TARGET]
       mux notify on|off|status|test

Subcommands:
  backend [--json]          Print the multiplexer backend (rex or herdr) and its source:
                            MUX_BACKEND, else HERDR_ENV=1, else REX_BLOCK,
                            else `backend` in ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml (this machine's
                            choice), else none: there is no built-in backend (`none`, exit 0; with --json
                            "backend": null). Without one, lane start, mux-job run, mux-service start and
                            mux-layout exit 2 with the fix; commands on existing lanes, jobs and services
                            run on their records' backend.
  backend set rex|herdr     Record this machine's choice in that config.toml (atomic; other keys and comments
                            are kept). It applies outside a Rex or Herdr session: inside one, the session decides.
  handoff [OPTIONS] [TARGET]
                            Break-glass coordinator handoff between Rex and Herdr (dry run by default;
                            run `mux handoff --help` for options).
  notify on|off|status|test Forward root-session questions to an ntfy server (off by default; never from a
                            lane; docs/notify.md; `mux notify --help`)."""


class MuxError(Exception):
    def __init__(self, message: str, status: int = 2) -> None:
        super().__init__(message)
        self.status = status


@dataclass(frozen=True)
class Selection:
    backend: str
    reason: str


def config_path(env: Mapping[str, str]) -> Path:
    base = env.get("XDG_CONFIG_HOME") or str(Path(env.get("HOME") or Path.home()) / ".config")
    return Path(base) / "mux" / "config.toml"


def select_backend(env: Mapping[str, str]) -> Selection | None:
    """The first of: MUX_BACKEND, a Herdr pane, a Rex terminal, the config file; None when none chooses (there is
    no built-in backend: callers stop with no_choice, or follow a record).

    A Herdr pane wins over a Rex terminal: Herdr running inside a Rex terminal inherits REX_BLOCK,
    while Rex starts its terminals from a login shell and never inherits HERDR_ENV.
    """
    explicit = env.get("MUX_BACKEND", "").strip()
    if explicit:
        if explicit not in BACKENDS:
            raise MuxError(f"MUX_BACKEND={explicit!r} is not one of {', '.join(BACKENDS)}")
        return Selection(explicit, "MUX_BACKEND")
    if env.get("HERDR_ENV") == "1":
        return Selection("herdr", "inside a Herdr pane (HERDR_ENV=1)")
    if env.get("REX_BLOCK"):
        return Selection("rex", "inside a Rex terminal (REX_BLOCK)")
    path = config_path(env)
    try:
        data = tomllib.loads(path.read_text())
    except FileNotFoundError:
        return None
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as exc:
        raise MuxError(f"cannot read {path}: {exc}") from exc
    value = data.get("backend")
    if value is None:
        return None
    if value not in BACKENDS:
        raise MuxError(f"{path}: backend = {value!r} is not one of {', '.join(BACKENDS)}")
    return Selection(value, str(path))


def no_choice(env: Mapping[str, str]) -> str:
    """Why there is no backend, and the fix: the text of every refusal for want of one."""
    return (f"no backend chosen (not inside Rex or Herdr, no MUX_BACKEND, no backend in {config_path(env)}); "
            f"there is no built-in one: run `{SET_HINT}` on this machine, or set MUX_BACKEND=rex|herdr")


TOP_LEVEL_BACKEND = re.compile(r"[ \t]*backend[ \t]*=")
TABLE_HEADER = re.compile(r"[ \t]*\[")


def config_with_backend(text: str, backend: str, where: Path | str) -> str:
    """The mux config text with its top-level `backend` set: the line replaced in place, or a new line before the
    first table; every other key and comment kept. Refuses (MuxError) a backend outside BACKENDS, text that is not
    valid TOML, and a file it cannot edit line by line (the result must parse to the same keys)."""
    if backend not in BACKENDS:
        raise MuxError(f"backend {backend!r} is not one of {', '.join(BACKENDS)}")
    try:
        before = tomllib.loads(text)
    except tomllib.TOMLDecodeError as exc:
        raise MuxError(f"cannot read {where}: {exc}; fix or remove it first") from exc
    line = f'backend = "{backend}"\n'
    lines = text.splitlines(keepends=True)
    if lines and not lines[-1].endswith("\n"):
        lines[-1] += "\n"
    at = next((index for index, item in enumerate(lines) if TABLE_HEADER.match(item)), len(lines))
    found = next((index for index, item in enumerate(lines[:at]) if TOP_LEVEL_BACKEND.match(item)), None)
    if found is None:
        lines.insert(at, line)
    else:
        lines[found] = line
    updated = "".join(lines)
    try:
        after = tomllib.loads(updated)
    except tomllib.TOMLDecodeError:
        after = None
    if after != {**before, "backend": backend}:
        raise MuxError(f"cannot set backend in {where} line by line: put `backend = \"{backend}\"` there by hand")
    return updated


def write_config(path: Path, text: str) -> None:
    """Write text to path atomically: a temporary file in the same directory, fsynced, then renamed over it.
    A new file gets mode 0644; an existing one keeps its mode."""
    mode = stat.S_IMODE(path.stat().st_mode) if path.exists() else 0o644
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temporary = tempfile.mkstemp(prefix=f".{path.name}.", suffix=".tmp", dir=path.parent)
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as stream:
            stream.write(text)
            stream.flush()
            os.fsync(stream.fileno())
        os.chmod(temporary, mode)
        os.replace(temporary, path)
    except BaseException:
        with contextlib.suppress(FileNotFoundError):
            os.unlink(temporary)
        raise


def set_backend(backend: str, env: Mapping[str, str]) -> int:
    """`mux backend set`: this machine's choice, in config_path(env)."""
    if backend not in BACKENDS:
        raise MuxError(f"backend {backend!r} is not one of {', '.join(BACKENDS)} (usage: {SET_HINT})")
    path = config_path(env)
    if path.is_symlink():
        raise MuxError(f"{path} is a symlink: set backend = \"{backend}\" in the file it points to, or replace the "
                       "link with a file")
    if path.exists() and not path.is_file():
        raise MuxError(f"{path} is not a regular file")
    try:
        text = path.read_text(encoding="utf-8") if path.exists() else ""
    except (OSError, UnicodeDecodeError) as exc:
        raise MuxError(f"cannot read {path}: {exc}") from exc
    updated = config_with_backend(text, backend, path)
    if updated == text:
        print(f"backend = \"{backend}\" already in {path}")
    else:
        try:
            write_config(path, updated)
        except OSError as exc:
            raise MuxError(f"cannot write {path}: {exc}") from exc
        print(f"backend = \"{backend}\" written to {path}")
    selection = select_backend(env)
    if selection is not None and selection.reason != str(path):
        print(f"here {selection.backend} still wins ({selection.reason}); this machine's choice applies outside a "
              "Rex or Herdr session and without MUX_BACKEND")
    return 0


def record_names(argv: list[str], valued: frozenset[str]) -> tuple[list[str], set[str]] | None:
    """The record names a subcommand's arguments (after the subcommand) give, and the options seen; None when
    they cannot be read without the backend's own parser (a value missing, `--`)."""
    names: list[str] = []
    options: set[str] = set()
    index = 0
    while index < len(argv):
        item = argv[index]
        if item == "--":
            return None
        if item.startswith("-"):
            option = item.split("=", 1)[0]
            options.add(option)
            if option in valued and "=" not in item:
                index += 1
                if index >= len(argv):
                    return None
        else:
            names.append(item)
        index += 1
    return names, options


def record_backend(tool: str, argv: list[str], env: Mapping[str, str]) -> Selection | None:
    """With no backend chosen: the backend a command keyed by records runs on, from where its records are.

    None when the launcher has nothing to run: a listing (mux-job status, clean, prune; mux-service list) with no
    record under either backend (it prints the empty answer itself). MuxError (exit 2, the `mux backend set` hint)
    for a command that creates something or needs a backend's own option (--machine, a backend's label), and for
    records that do not decide: a name recorded under neither backend or both, names on different backends, a
    listing with records under both."""
    commands = RECORD_COMMANDS.get(tool, {})
    sub = next((index for index, item in enumerate(argv) if not item.startswith("-")), None)
    spec = commands.get(argv[sub]) if sub is not None else None
    parsed = record_names(argv[sub + 1:], spec[0]) if spec is not None and sub is not None else None
    if spec is None or parsed is None or sub or "--machine" in parsed[1]:
        raise MuxError(no_choice(env), EX_USAGE)
    names, _ = parsed
    state = Path(env.get("XDG_STATE_HOME") or Path(env.get("HOME") or Path.home()) / ".local/state")
    places = {backend: state.joinpath(*parts) for backend, parts in RECORD_DIRS[tool].items()}
    if not names:
        if not spec[1]:
            raise MuxError(no_choice(env), EX_USAGE)
        holding = [backend for backend, place in places.items()
                   if place.is_dir() and any(path.is_file() for path in place.glob("*.json"))]
        if not holding:
            return None
        if len(holding) > 1:
            raise MuxError(f"records under both {' and '.join(holding)} ({', '.join(str(places[b]) for b in holding)}) "
                           f"and {no_choice(env)}", EX_USAGE)
        return Selection(holding[0], f"its records ({places[holding[0]]})")
    found = {name: [backend for backend, place in places.items()
                    if RECORD_NAME.fullmatch(name) and (place / f"{name}.json").is_file()] for name in names}
    for name, backends in found.items():
        if len(backends) != 1:
            where = "neither backend" if not backends else "both rex and herdr"
            raise MuxError(f"{name} is recorded under {where}, and {no_choice(env)}", EX_USAGE)
    chosen = {backends[0] for backends in found.values()}
    if len(chosen) > 1:
        split = ", ".join(f"{name}: {backends[0]}" for name, backends in found.items())
        raise MuxError(f"the records are on different backends ({split}): name one backend's at a time, or "
                       f"{no_choice(env)}", EX_USAGE)
    backend = chosen.pop()
    return Selection(backend, f"the record of {', '.join(found)} ({places[backend]})")


def empty_listing(tool: str, argv: list[str], env: Mapping[str, str]) -> int:
    """A listing with no record under either backend and none chosen: the empty answer, and the hint on stderr."""
    if tool == "mux-job" and "status" in argv and "--json" in argv:
        print(json.dumps({"jobs": []}, indent=2))
    print(f"{tool}: nothing recorded here; {no_choice(env)}", file=sys.stderr)
    return 0


def run_lane(argv: list[str], backend: str | None) -> int:
    """The lane engine's command line in this process (mux_lane, beside mux_dispatch), on either backend, with
    `backend` for new lanes and calls that name no recorded lane; None: no backend chosen, so only the commands keyed
    by a lane record run (mux_lane.ctx.LAUNCHER_BACKEND; `lane remote` takes its backend from --backend)."""
    if argv[:1] == ["guard"]:
        from mux_rex.lane import GUARD_RETIRED

        print(GUARD_RETIRED, file=sys.stderr)
        return 2
    mapped, notes = herdr_env(os.environ)
    for note in notes:
        print(f"lane: {note}", file=sys.stderr)
    os.environ.update(mapped)  # before mux_lane.config reads its tuning variables
    lib = Path(__file__).resolve().parents[1]
    if not (lib / "mux_lane").is_dir():
        raise MuxError("the mux_lane package is missing: sync the mux component (Loomatic bootstrap)", 1)
    if str(lib) not in sys.path:
        sys.path.insert(0, str(lib))
    from mux_lane import ctx
    from mux_lane.cli import main as lane_main

    ctx.LAUNCHER_BACKEND = backend
    ctx.TOOL = "lane"
    sys.argv = [sys.argv[0] if sys.argv and sys.argv[0] else "lane", *argv]
    return lane_main()


def help_without_choice(tool: str, env: Mapping[str, str]) -> int:
    """`<tool> --help` with no backend chosen (other than lane, whose engine has one help): what to run instead."""
    print(f"usage: {tool} ... ({no_choice(env)})\n\nEach backend's help: MUX_BACKEND=rex {tool} --help, "
          f"MUX_BACKEND=herdr {tool} --help. Without a choice, the commands on existing records still run on "
          "their records' backend (docs/mux.md, Backend choice).")
    return 0


def herdr_name(name: str) -> str | None:
    """The Herdr environment name a neutral one stands for, or None."""
    if name in ENV_NAMES:
        return ENV_NAMES[name]
    if not ENV_NAME.fullmatch(name):
        return None
    for neutral, herdr in ENV_PREFIXES:
        if name.startswith(neutral) and len(name) > len(neutral):
            return herdr + name[len(neutral):]
    return None


def herdr_env(env: Mapping[str, str]) -> tuple[dict[str, str], list[str]]:
    """env with each neutral name copied onto its Herdr name (the neutral value wins), and notes on conflicts."""
    mapped = dict(env)
    notes: list[str] = []
    for name, value in sorted(env.items()):
        target = herdr_name(name)
        if target is None:
            continue
        old = env.get(target)
        if old is not None and old != value:
            notes.append(f"{name}={value} overrides {target}={old}")
        mapped[target] = value
    return mapped, notes


def herdr_tool(name: str, here: Path, env: Mapping[str, str]) -> str:
    """The Herdr command next to this launcher (both live in ~/.local/bin), else on PATH."""
    sibling = here / name
    if sibling.is_file() and os.access(sibling, os.X_OK):
        return str(sibling)
    found = shutil.which(name, path=env.get("PATH", os.defpath))
    if found:
        return found
    raise MuxError(f"{name} not found: sync the herdr component (Loomatic bootstrap) or choose MUX_BACKEND=rex", 127)


def run_shared(tool: str, module_name: str, argv: list[str], env: Mapping[str, str]) -> int:
    mapped, notes = herdr_env(env)
    for note in notes:
        print(f"{tool}: {note}", file=sys.stderr)
    os.environ.update(mapped)
    try:
        module = importlib.import_module(module_name)
    except ModuleNotFoundError as exc:
        if exc.name not in (module_name, module_name.split(".")[0]):
            raise
        raise MuxError(f"its {module_name} module is missing: sync the mux component (Loomatic bootstrap)", 1) from exc
    result = module.main(argv)
    return 0 if result is None else int(result)


def run_rex(tool: str, spec: Tool, argv: list[str]) -> int:
    assert spec.rex_module is not None
    try:
        module = importlib.import_module(spec.rex_module)
    except ModuleNotFoundError as exc:
        if exc.name not in (spec.rex_module, spec.rex_module.split(".")[0]):
            raise
        raise MuxError(f"the Rex backend of {tool} is not available yet ({spec.rex_step}); "
                       "run it from a Herdr pane or set MUX_BACKEND=herdr", EX_UNAVAILABLE) from exc
    result = module.main(argv)
    return 0 if result is None else int(result)


def mux_command(argv: list[str], env: Mapping[str, str]) -> int:
    if argv in (["-h"], ["--help"]):
        print(USAGE)
        return 0
    if argv and argv[0] == "handoff":
        from . import handoff
        return handoff.main(argv[1:], env)
    if argv and argv[0] == "notify":
        import mux_notify  # mux/lib (or ~/.local/lib/mux), on sys.path through the launcher
        return mux_notify.command(argv[1:])
    if argv[:2] == ["backend", "set"] and len(argv) == 3:
        return set_backend(argv[2], env)
    if not argv or argv[0] != "backend" or argv[1:] not in ([], ["--json"]):
        print(USAGE, file=sys.stderr)
        return 2
    selection = select_backend(env)
    if argv[1:] == ["--json"]:
        print(json.dumps({"backend": selection.backend if selection else None,
                          "reason": selection.reason if selection else None, "config": str(config_path(env))}))
    elif selection is None:
        print(f"none ({no_choice(env)})")
    else:
        print(f"{selection.backend} ({selection.reason})")
    return 0


def main(tool: str, argv: list[str], here: Path) -> int:
    env = dict(os.environ)
    try:
        if tool == "mux":
            return mux_command(argv, env)
        spec = TOOLS.get(tool)
        if spec is None:
            raise MuxError(f"unknown launcher name {tool!r} (expected one of {', '.join(['mux', *TOOLS])})")
        if tool == "lane":
            chosen = select_backend(env)  # None: each lane's record names its backend
            return run_lane(argv, chosen.backend if chosen else None)
        if spec.shared_module is not None:
            return run_shared(tool, spec.shared_module, argv, env)
        selection = select_backend(env)
        if selection is None:
            if argv[:1] in (["-h"], ["--help"]):
                return help_without_choice(tool, env)
            if tool not in RECORD_DIRS:
                raise MuxError(no_choice(env), EX_USAGE)
            selection = record_backend(tool, argv, env)
            if selection is None:
                return empty_listing(tool, argv, env)
        if selection.backend == "herdr" and spec.herdr is None:
            raise MuxError(f"{tool} has no Herdr backend (Rex only; backend herdr: {selection.reason}): run it in a "
                           "Rex terminal or with MUX_BACKEND=rex, or use herdr-service or a Herdr pane instead",
                           EX_UNAVAILABLE)
        if selection.backend == "herdr" or spec.rex_module is None:
            assert spec.herdr is not None
            path = herdr_tool(spec.herdr, here, env)
            mapped, notes = herdr_env(env)
            for note in notes:
                print(f"{tool}: {note}", file=sys.stderr)
            sys.stdout.flush()
            os.execve(path, [spec.herdr, *argv], mapped)
        return run_rex(tool, spec, argv)
    except MuxError as exc:
        print(f"{tool}: {exc}", file=sys.stderr)
        return exc.status
