"""The lane's exec-time environment: the shims first on PATH and the pre-push hook as git configuration, for a
lane's harness (lane_exec_env) and a service started from a lane (service_env).
"""
from __future__ import annotations

import os
import re
import shlex
import sys
from pathlib import Path

from .git_args import LANE_HOOK, SHIM_NAMES
from .lanes import LANE_VAR, UNNAMED_LANE


# The guard's entry point, lane_authority.py beside this package (the repository's mux/lib or ~/.local/lib/mux), as
# the shims, the lane's pre-push hook and direnv-child run it.
GUARD_FILE = Path(__file__).resolve().parents[1] / "lane_authority.py"


def shims_dir() -> Path:
    """The lane's shim directory: mux_lane/shims beside the guard (the repository's or ~/.local/lib/mux)."""
    return GUARD_FILE.parent / "mux_lane" / "shims"


SHIM_MARKER = "lane-shim.sh"  # what lane-shim.sh skips a PATH directory for: it holds the shims


def real_program(name: str, environ: dict[str, str]) -> str | None:
    """The real NAME the guard runs itself (its own git calls), never a lane shim: the first executable file NAME on
    environ's PATH (os.defpath when unset) outside the lane's shims, as lane-shim.sh resolves it (a directory holding
    lane-shim.sh is skipped), and outside shims_dir(); a link resolving into a shims directory is skipped too. Empty
    and relative PATH entries are skipped (the guard's own git never runs from wherever the command runs). Which
    directories are shims is never read from the environment (LOOMATIC_LANE_SHIMS or any other variable a lane sets):
    only shims_dir(), derived from the guard's own file, and the SHIM_MARKER every shim directory holds count, so a
    lane cannot make the guard skip the real NAME (git's exec path, the system's bin) for a forged one later on PATH.
    None when there is none: the caller refuses (fail closed)."""
    shims = {os.path.realpath(shims_dir())}

    def shim_directory(directory: str) -> bool:
        return os.path.realpath(directory) in shims or os.path.isfile(os.path.join(directory, SHIM_MARKER))

    for entry in environ.get("PATH", os.defpath).split(os.pathsep):
        if not entry or not os.path.isabs(entry) or shim_directory(entry):
            continue
        candidate = os.path.join(entry, name)
        if not (os.path.isfile(candidate) and os.access(candidate, os.X_OK)):
            continue
        if shim_directory(os.path.dirname(os.path.realpath(candidate))):
            continue
        return candidate
    return None


# How every exec-time entry point runs the guard (the shims, the pre-push hook, direnv-child): isolated (-I: no
# PYTHONPATH, PYTHONUSERBASE, PYTHONHOME or PYTHONSTARTUP, no user site, no script directory on sys.path, so no
# sitecustomize or usercustomize of the caller's runs first) and without bytecode (-B). lane-shim.sh's fast path
# compares the hook's command with this form.
GUARD_FLAGS = ("-I", "-B")


def git_config_count(text: str | None) -> int | None:
    """GIT_CONFIG_COUNT as git reads it (config.c: strtoul in base 10, then nothing after the digits): leading
    whitespace and one sign allowed, unset or empty is 0. None where git refuses the count (it then dies before it
    reads any configuration): no digits, anything after them, or a negative or too large value."""
    if text is None:
        return 0
    match = re.fullmatch(r"[ \t\n\v\f\r]*([+-]?)([0-9]+)", text)
    if match is None:
        return 0 if text == "" else None
    count = int(match.group(2))
    if match.group(1) == "-" and count:
        return None  # strtoul wraps it past INT_MAX: git refuses it
    return count if count <= 2**31 - 1 else None


def git_config_key(key: str) -> str:
    """A configuration key as git compares it: section and variable names lowercased, the subsection kept."""
    section, dot, rest = key.partition(".")
    if not dot:
        return key.lower()
    subsection, dot, variable = rest.rpartition(".")
    return f"{section.lower()}.{subsection}.{variable.lower()}" if dot else f"{section.lower()}.{rest.lower()}"


def guard_python(environ: dict[str, str]) -> str:
    """The Python a lane's shims run the guard on (LOOMATIC_LANE_PYTHON): this one when it is the interpreter the
    Loomatic bootstrap recorded (HOME's .local/lib/loomatic/python3, the same file through any link), else that
    recorded one, since lane-shim.sh honors no other (system review carbon-b F1); this one when none is recorded (the
    shims then refuse: fail closed)."""
    home = environ.get("HOME") or ""
    recorded = Path(home) / ".local/lib/loomatic/python3" if home else None
    if recorded is None or not (recorded.is_file() and os.access(recorded, os.X_OK)):
        return sys.executable
    try:
        if os.path.samefile(recorded, sys.executable):
            return sys.executable
    except OSError:
        pass
    return str(recorded)


def lane_exec_env(environ: dict[str, str], *, python: str | None = None) -> dict[str, str]:
    """What a lane's harness adds to its environment for the exec-time guard, from the environment it
    starts in: the shims first on PATH (once), LOOMATIC_LANE_SHIMS and LOOMATIC_LANE_PYTHON, and the lane's
    pre-push hook (LANE_HOOK) as git configuration in GIT_CONFIG_COUNT/KEY_n/VALUE_n, appended after the settings already there. git reads those pairs in order, the
    last value of a key winning: the hook's event is added unless there, its command unless the last one there is
    ours, and enabled=true unless the last `enabled` there is that, so no earlier pair (an .envrc's enabled=false
    or another command) disables or replaces it. The count is read as git reads it (git_config_count: " 0", "+0");
    one git refuses, or pairs that stop before it (a missing key or value: git dies too), make git run nothing, and
    are left alone. Every setting already there is kept."""
    shims = str(shims_dir())
    python = python or guard_python(environ)
    entries = [entry for entry in (environ.get("PATH") or "").split(os.pathsep)
               if not entry or os.path.realpath(entry) != os.path.realpath(shims)] if environ.get("PATH") else []
    env = {LANE_VAR + "_SHIMS": shims, LANE_VAR + "_PYTHON": python, "PATH": os.pathsep.join([shims, *entries])}
    count = git_config_count(environ.get("GIT_CONFIG_COUNT"))
    if count is None:
        return env
    command = f"{shlex.quote(python)} {' '.join(GUARD_FLAGS)} {shlex.quote(str(GUARD_FILE))} pre-push"
    raw: list[tuple[str, str]] = []
    for index in range(count):
        key, value = environ.get(f"GIT_CONFIG_KEY_{index}"), environ.get(f"GIT_CONFIG_VALUE_{index}")
        if key is None or value is None:
            return env  # git dies on it: nothing runs
        raw.append((key, value))
    pairs = [(git_config_key(key), value) for key, value in raw]
    last = {key: value for key, value in pairs}
    wanted = ((f"hook.{LANE_HOOK}.event", "pre-push", (f"hook.{LANE_HOOK}.event", "pre-push") in pairs),
              (f"hook.{LANE_HOOK}.command", command, last.get(f"hook.{LANE_HOOK}.command") == command),
              (f"hook.{LANE_HOOK}.enabled", "true", last.get(f"hook.{LANE_HOOK}.enabled") == "true"))
    for key, value, there in wanted:
        if not there:
            env[f"GIT_CONFIG_KEY_{count}"], env[f"GIT_CONFIG_VALUE_{count}"] = key, value
            count += 1
    env["GIT_CONFIG_COUNT"] = str(count)
    # git reads GIT_CONFIG_PARAMETERS (git -c, or an .envrc's export) after those pairs, so its values win: when it
    # is set, the hook's command and enabled=true end it too (the older 'key=value' form every git reads).
    inherited = environ.get("GIT_CONFIG_PARAMETERS") or ""
    parameters = inherited
    if parameters.strip():
        tail = " ".join("'" + f"hook.{LANE_HOOK}.{variable}={value}".replace("'", "'\\''") + "'"
                        for variable, value in (("command", command), ("enabled", "true")))
        if not parameters.endswith(tail):
            parameters = f"{parameters} {tail}"
    if parameters != inherited:
        env["GIT_CONFIG_PARAMETERS"] = parameters
    return env


def exec_guard_problem() -> str | None:
    """Why the lane's exec-time guard cannot be set up here (None: it can): a shim missing or not executable beside
    this file, or a Python older than 3.11."""
    shims = shims_dir()
    missing = [name for name in ("lane-shim.sh", *SHIM_NAMES) if not (shims / name).is_file()
               or (name != "lane-shim.sh" and not os.access(shims / name, os.X_OK))]
    if missing:
        return f"the lane's exec-time guard is incomplete here: {', '.join(missing)} missing in {shims}"
    if sys.version_info < (3, 11):
        return f"the lane's exec-time guard needs Python 3.11+, not {sys.executable}"
    return None


def lane_exec_setup(environ: dict[str, str], *, python: str | None = None) -> dict[str, str]:
    """lane_exec_env after checking the guard can be set up here (exec_guard_problem): RuntimeError otherwise. What
    starts a lane's harness (lane-env on Herdr, Rex's lane runner) and a service window use, so neither runs a
    command of a lane without its exec-time guard (fail closed)."""
    problem = exec_guard_problem()
    if problem:
        raise RuntimeError(problem)
    return lane_exec_env(environ, python=python)


def service_env(lane: dict, environ: dict[str, str], *, python: str | None = None) -> dict[str, str]:
    """What a service started from a lane (mux-service or herdr-service: the `lane` of its record, {"name"}; an
    older record's "allow" is ignored) adds to its command's environment, from the environment its window gives it:
    the lane's markers (LOOMATIC_LANE, never empty; LOOMATIC_LANE_ALLOW, always empty; LOOMATIC_LANE_SERVICE) and
    its exec-time guard (lane_exec_env: the shims first on PATH, the
    pre-push hook). The window is outside the lane's process tree, so the guard there holds no capability
    (exec_lane). Raises RuntimeError when the guard cannot be set up here (a shim missing beside this file, or a
    Python older than 3.11): the service then refuses to run the command."""
    problem = exec_guard_problem()
    if problem:
        raise RuntimeError(problem)
    name = lane.get("name")
    # Always a lane (UNNAMED_LANE for one whose name was gone at start), holding no capability: the window is
    # outside the lane's process tree, so the record's or the caller's allow list never counts there (lane allow,
    # forge-task ready/finish and the guards refuse; LOOMATIC_LANE_SERVICE says it is a service window).
    values = {"": name if isinstance(name, str) and name else UNNAMED_LANE, "_ALLOW": "", "_SERVICE": "1"}
    marks = {LANE_VAR + suffix: value for suffix, value in values.items()}
    return {**marks, **lane_exec_env({**environ, **marks}, python=python)}
