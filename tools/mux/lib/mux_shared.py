"""What the lane tooling shares, whatever the multiplexer: the state library (atomic and private state files, the
state home, a pid's and an flock's liveness), the IO helpers (a file's last lines, a whole write), the SSH runner to a
saved machine (ssh_argv, ssh_run), a remote's `host/owner/repo` key, the Rex notices of lane commands and mux-job waits
(OSC 9 on the caller's terminal), a wait's asynchronous-list check and detach (async_list, detach), the file watcher
(FileWatcher), the exit-69 placeholder for an unimplemented combination (not_implemented), the two backends as the
code knows them: their capabilities (Capability, CAPABILITIES, require_capability: docs/mux.md's table) and each
tool's seams (SEAMS, seam_env), and the machine registry's records (Host, HostListing, host_listing_json over
bounded_run: the end of this file, for `mux hosts` and its per-backend listers).

Imported by the lane engine (mux_lane), mux-job, mux-service, the laneguard plugin, mux_heavy (which lane-heavy
runs), the notifier (mux_notify), the lane session hook (lane_session) and herdr_shared (which re-exports these names
for herdr-service); standard library only. Installed as ~/.local/lib/mux/mux_shared.py (mux component), beside every
one of them.
"""
from __future__ import annotations

import calendar
import contextlib
import enum
import fcntl
import json
import os
import re
import select
import selectors
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Any, NoReturn, TypeVar


# The state library ------------------------------------------------------------------------------------------


def state_home(env: Mapping[str, str] | None = None) -> Path:
    """${XDG_STATE_HOME:-$HOME/.local/state}: where every mux tool keeps its state (lane, mux-job, mux-service,
    herdr-service, mux-notify, the SSH sockets)."""
    source = os.environ if env is None else env
    return Path(source.get("XDG_STATE_HOME") or Path(source.get("HOME") or Path.home()) / ".local/state")


def replace_file(path: Path, data: str | bytes, *, fsync: bool = True, mode: int = 0o644) -> None:
    """Replace `path` with `data` atomically: a temporary file in the same directory, then `os.replace`.

    A reader in another process (laneguard, forge-task, git-ff-default, lane
    status, lane-heavy status) sees the old content or the new, never part of one; a write that fails leaves
    the old content and no temporary file. The temporary name starts with "." and ends with ".tmp", so no
    record glob (*.json) matches it; one a killed writer left inside a lane's directory goes with its
    archive. Ephemeral runtime records (such as /tmp slot files in mux_heavy) pass `fsync=False` to
    keep atomic replacement without paying for a disk flush. `mode`: the file's (write_private: 0600).
    """
    fd, scratch = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.", suffix=".tmp")
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(data.encode() if isinstance(data, str) else data)
            handle.flush()
            if fsync:
                os.fsync(handle.fileno())
            os.fchmod(handle.fileno(), mode)  # 0644 by default, as the records were before (mkstemp makes 0600)
        os.replace(scratch, path)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(scratch)
        raise


def write_json(path: Path, data: object, *, fsync: bool = True) -> None:
    """Write a JSON state record atomically (replace_file)."""
    replace_file(path, json.dumps(data), fsync=fsync)


def write_private(path: Path, data: str | bytes, *, fsync: bool = True) -> None:
    """Replace `path` with `data` atomically (replace_file), readable by this user only (0600): from its first byte,
    since the temporary file is made 0600."""
    replace_file(path, data, fsync=fsync, mode=0o600)


def read_json(path: Path) -> dict | None:
    """A JSON state record, or None when it is missing, unreadable or not a JSON object."""
    try:
        data = json.loads(path.read_text())
    except (OSError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def pid_alive(pid: object) -> bool:
    """Whether a process with this pid exists (one of another user's counts; a reused pid counts too). Anything but
    a positive int (a bool, a string, a record's pid beyond the C int range) is no process."""
    if not isinstance(pid, int) or isinstance(pid, bool) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except (ProcessLookupError, OverflowError):
        return False
    except PermissionError:
        return True
    return True


LSTART_FORMAT = "%a %b %d %H:%M:%S %Y"  # `ps -o lstart=` in the C locale


def pid_identity(pid: object) -> tuple[bool, str]:
    """(alive and not a zombie, its start time as `ps -o lstart=` prints it in the C locale and UTC) via
    `ps -o stat=,lstart=` (macOS BSD ps and Linux procps-ng). A ps that cannot run counts as alive with no start
    time (conservative: never call a live runner dead)."""
    if not pid_alive(pid):
        return False, ""
    try:
        done = subprocess.run(["ps", "-o", "stat=,lstart=", "-p", str(pid)], capture_output=True, text=True,
                              timeout=10, check=False, env={**os.environ, "LC_ALL": "C", "TZ": "UTC"})
    except (OSError, subprocess.TimeoutExpired):
        return True, ""
    line = done.stdout.strip()
    if done.returncode != 0 or not line:
        return False, ""
    parts = line.split(None, 1)
    if parts[0].startswith("Z"):
        return False, ""
    return True, parts[1].strip() if len(parts) == 2 else ""


def pid_started(pid: object) -> str:
    """The process's start time in UTC (`ps -o lstart=`), or "" when it is gone."""
    alive, started = pid_identity(pid)
    return started if alive else ""


def parse_lstart(value: object) -> int | None:
    """A UTC `ps -o lstart=` time as epoch seconds, None when it does not parse."""
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        return calendar.timegm(time.strptime(value.strip(), LSTART_FORMAT))
    except ValueError:
        return None


def lock_held(path: Path) -> bool:
    """Whether a live process holds an flock on `path`: the kernel drops it when its holder dies, even by SIGKILL, and
    a recycled pid cannot hold it, so it is the liveness of whoever took it (a lane start's
    in-flight entry). The probe takes the lock for an instant when it is free; a missing or unopenable file is
    held by nobody."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_CLOEXEC)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return True
    except OSError:
        return False
    finally:
        os.close(fd)  # drops a lock taken just now
    return False


# IO helpers -------------------------------------------------------------------------------------------------


def tail_lines(path: Path, count: int) -> list[str]:
    """The last `count` lines of a file (all of them with count 0), read from the end; [] when it cannot be read."""
    try:
        with open(path, "rb") as handle:
            if count <= 0:
                return handle.read().decode(errors="replace").splitlines()
            handle.seek(0, os.SEEK_END)
            position = handle.tell()
            data = b""
            while position > 0 and data.count(b"\n") <= count:
                step = min(65536, position)
                position -= step
                handle.seek(position)
                data = handle.read(step) + data
    except OSError:
        return []
    return data.decode(errors="replace").splitlines()[-count:]


def write_fully(fd: int, data: bytes) -> None:
    """Write all of `data` to a blocking fd (os.write may take only part of it). write_all is the non-blocking,
    bounded one of a terminal notice."""
    view = memoryview(data)
    while view:
        view = view[os.write(fd, view):]


# SSH multiplexing: a short call shares one master connection per machine, kept SSH_CONTROL_PERSIST_S
# after its last session; a held stream gets a connection of its own.
SSH_CONTROL_PERSIST_S = 60
# A Unix socket address: 104 bytes with its NUL on macOS (108 on Linux). ssh binds "<ControlPath>.<16 random>"
# first, then links it to the ControlPath; %C is 40 hex digits (a hash of the local host, host, port, user and
# ProxyJump).
SSH_SOCKET_MAX = 103
SSH_CONTROL_SUFFIX = 1 + 40 + 1 + 16
SSH_CONTROL_TMP = Path("/tmp")


def ssh_control_dir() -> Path | None:
    """The private directory of the lane tooling's SSH master sockets, or None (no multiplexing).

    ${XDG_STATE_HOME:-~/.local/state}/mux-ssh when its socket paths fit a Unix socket address, else
    /tmp/mux-ssh-<uid> (a long HOME). Either must be a real directory of this user, mode 0700 (it is made so
    when missing); a path with characters ssh would expand or split (`%`, `$`, spaces) is skipped.
    """
    state = state_home()
    for directory in (state / "mux-ssh", SSH_CONTROL_TMP / f"mux-ssh-{os.getuid()}"):
        text = str(directory)
        if len(text) + SSH_CONTROL_SUFFIX > SSH_SOCKET_MAX or not re.fullmatch(r"/[A-Za-z0-9._/+-]+", text):
            continue
        try:
            directory.parent.mkdir(parents=True, exist_ok=True)
            with contextlib.suppress(FileExistsError):
                directory.mkdir(mode=0o700)
            info = os.lstat(directory)
        except OSError:
            continue
        if stat.S_ISDIR(info.st_mode) and info.st_uid == os.getuid() and not info.st_mode & 0o077:
            return directory
    return None


def ssh_control_options(held: bool) -> list[str]:
    """The ssh options of the multiplexing policy.

    A short call: `ControlMaster=auto` on `<ssh_control_dir()>/%C` with `ControlPersist` SSH_CONTROL_PERSIST_S,
    so a run of calls to one machine (a start, a status, the dashboard's refresh) pays one handshake; the
    first call's ssh backgrounds the master, and past sshd's MaxSessions (10) a call falls back to a
    connection of its own. A held stream (`held`: a remote `watch` or `lanes` that lasts the wait, a
    herdr-service command) and a machine without a usable socket directory: `ControlMaster=no` with
    `ControlPath=none`, a connection of its own even when ~/.ssh/config names a master. A held stream never
    takes one of the master's sessions, and the master ending never cuts it.
    """
    directory = None if held else ssh_control_dir()
    if directory is None:
        return ["-o", "ControlMaster=no", "-o", "ControlPath=none"]
    return ["-o", "ControlMaster=auto", "-o", f"ControlPath={directory}/%C",
            "-o", f"ControlPersist={SSH_CONTROL_PERSIST_S}"]


def ssh_argv(target: str, command: list[str], *, login: bool = True, held: bool = False) -> list[str]:
    """ssh to a saved machine running `command` there in a login zsh, for the machine's own PATH
    (~/.local/bin is not on a plain SSH command's PATH) and environment (~/.config/zsh/secrets.zsh).

    `login=False` skips the login shell (about 0.17 s per call on a Linux machine): only for a command
    whose first word is an absolute path and which needs neither that PATH nor secrets.zsh (the lane
    engine's direct Herdr CLI calls, with the herdr path the machine reported). BatchMode: never a password or
    host-key prompt. ConnectTimeout 10 s; keepalives every 15 s, four missed ones (about a minute) end a
    dead link. SSH's own failure is exit 255. Every caller uses these options; timeouts on the whole call
    are the caller's. `held`: a stream that lasts as long as its wait, on a connection of its own;
    otherwise the call shares the machine's master connection (ssh_control_options).
    """
    return ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15",
            "-o", "ServerAliveCountMax=4", *ssh_control_options(held), target,
            "zsh -lc " + shlex.quote(shlex.join(command)) if login else shlex.join(command)]


# A saved machine without zsh (umbrelOS drops it on every OS update) fails every login-zsh call with its login shell's
# "command not found" (exit 127). It is named as such, never as an SSH failure, and nothing falls back to another
# shell: the machine's PATH and secrets.zsh come from its login zsh (issue #2).
ZSH_MISSING_FIX = "install zsh there; on umbrelOS after every OS update: sudo apt-get install -y zsh"
ZSH_PROBE = ["sh", "-c", "command -v zsh"]
ZSH_PROBE_S = 30  # the probe's longest wait


def zsh_missing(argv: list[str], code: int, timeout: float = ZSH_PROBE_S,
                env: Mapping[str, str] | None = None) -> bool:
    """Whether the ssh call `argv` (a login-zsh one: its last word the remote command) failed because zsh is not
    installed there. Only an exit 127 is checked, then with one `sh -c 'command -v zsh'` over the same ssh options
    and target, in the call's environment `env` (None: this process's), within `timeout` s: zsh is missing when that
    probe ran and found none (neither 0 nor SSH's 255). A probe that cannot run or finish is not taken as missing
    zsh."""
    if code != 127:
        return False
    try:
        probe = subprocess.run([*argv[:-1], shlex.join(ZSH_PROBE)], stdin=subprocess.DEVNULL, capture_output=True,
                               text=True, timeout=timeout, env=env)
    except (OSError, subprocess.SubprocessError):
        return False
    return probe.returncode not in (0, 255) and not probe.stdout.strip()


def zsh_missing_message(label: str, target: str) -> str:
    """The error for a saved machine where SSH works but zsh is not installed, with its fix."""
    return (f"zsh is not installed on {label} ({target}), and every remote call runs in its login zsh "
            f"(SSH itself works). Remedy: {ZSH_MISSING_FIX}")


class SshError(Exception):
    """An SSH call that could not run or finish, or a saved machine without zsh: the message names the machine."""


def ssh_run(target: str, command: list[str], *, label: str | None = None, login: bool = True, held: bool = False,
            timeout: float | None = None, **run: Any) -> subprocess.CompletedProcess[Any]:
    """Run `command` on a saved machine (ssh_argv: its login zsh unless `login=False`; `held`, a connection of its
    own) and return the finished call, whatever its exit (SSH's own failure is 255: the caller's to name).

    SshError, naming the machine (`label`, else `target`), when ssh cannot start, when the call outlives `timeout`
    (None: no bound; the call is killed), or when a login-zsh call failed because zsh is missing there (zsh_missing,
    zsh_missing_message; its probe runs in the call's `env`, within `timeout` and at most ZSH_PROBE_S). `run` goes to
    subprocess.run (stdin, capture_output, text, input, env...)."""
    name = label or target
    argv = ssh_argv(target, command, login=login, held=held)
    try:
        done = subprocess.run(argv, timeout=timeout, **run)
    except subprocess.TimeoutExpired:
        raise SshError(f"ssh to {name} did not finish within {timeout:g} s") from None
    except OSError as error:
        raise SshError(f"ssh to {name} failed: {error}") from None
    probe_timeout = ZSH_PROBE_S if timeout is None else min(timeout, ZSH_PROBE_S)
    if login and zsh_missing(argv, done.returncode, probe_timeout, run.get("env")):
        raise SshError(zsh_missing_message(name, target))
    return done


def normalize_remote(url: str | None) -> str | None:
    """`host/owner/repo`, lowercase, for a network remote; None for a local path or file URL.

    The same as Engram's (tools/engram/lib/engram_app/base.py) and forge-task's
    (skills/forge-pr-workflow/scripts/forge/core.py), mirrored there because those are installed on their
    own; tests/repo/test_origin_normalization.py keeps them equal.
    """
    if not url or url.startswith(("file:", "/", ".")):
        return None
    match = re.fullmatch(r"(?:[a-z][a-z0-9+.-]*://)?(?:[^@/\s]+@)?([^/:\s]+)(?::\d+)?[:/](.+?)(?:\.git)?/*", url.strip(), re.I)
    if not match:
        return None
    name = f"{match[1]}/{match[2]}".lower()
    return name if re.fullmatch(r"[a-z0-9._-]+(/[a-z0-9._-]+)+", name) and ".." not in name else None


def not_implemented(feature: str, target: str, issue: str | None = None, *,
                    prog: str | None = None) -> NoReturn:
    """The exit-69 placeholder: a second-class combination a CLI subcommand cannot serve yet.

    Prints `not implemented yet on <target>: <feature>` and, when given, `issue: <issue>` on stderr (each line
    prefixed with `prog: ` when given), says it is not a lane result, and exits 69 (EX_UNAVAILABLE, the one mux_dispatch
    uses for a recorded parity gap). Hooks and extensions never call this: they no-op silently instead.
    """
    try:
        from mux_dispatch.core import EX_UNAVAILABLE
    except ImportError:  # a copy without the dispatcher beside it
        EX_UNAVAILABLE = 69
    lead = f"{prog}: " if prog else ""
    print(f"{lead}not implemented yet on {target}: {feature}", file=sys.stderr)
    if issue:
        print(f"{lead}issue: {issue}", file=sys.stderr)
    print(f"{lead}nothing was changed (not a lane result)", file=sys.stderr, flush=True)
    raise SystemExit(EX_UNAVAILABLE)


# Environment names ------------------------------------------------------------------------------------------

# A lane setting is LANE_<X>, one name whichever launcher (lane, mux-job, herdr-job) or backend runs; an empty
# value counts as unset.
LANE_PREFIX = "LANE_"
# The bound of one multiplexer call: the first set wins (the lane's own before the generic one).
CALL_S_NAMES = ("LANE_CALL_S", "MUX_CALL_S")


def first_env(names: tuple[str, ...], default: str | None = None, env: Mapping[str, str] | None = None) -> str | None:
    """The value of the first of `names` set to a non-empty value in `env` (os.environ), else `default`."""
    source = os.environ if env is None else env
    for name in names:
        value = source.get(name)
        if value:
            return value
    return default


def lane_env(suffix: str, default: str | None = None, env: Mapping[str, str] | None = None) -> str | None:
    """LANE_<suffix>, else `default`."""
    return first_env((LANE_PREFIX + suffix,), default, env)


def lane_env_float(suffix: str, default: float) -> float:
    """lane_env as a number (a value that is not one raises ValueError, as float() does)."""
    return float(lane_env(suffix) or default)


# A tuning value that is not a setting is a module constant. Only the test kit may change one, through its own seam:
# TEST_CONSTANTS holds a JSON object of "<module>.<CONSTANT>" overrides, read only while the test kit's marker
# (TEST_MARKER, the run's temporary HOME its pytest plugin sets) is set too.
TEST_CONSTANTS = "LOOMATIC_TEST_CONSTANTS"
TEST_MARKER = "LOOMATIC_TEST_HOME"
Constant = TypeVar("Constant", bool, int, float, str)


def constant(name: str, default: Constant, env: Mapping[str, str] | None = None) -> Constant:
    """The module constant `name` ("<module>.<CONSTANT>"): `default`, or the test kit's override (TEST_CONSTANTS,
    only with TEST_MARKER set) converted to the default's type."""
    source = os.environ if env is None else env
    raw = source.get(TEST_CONSTANTS)
    if not raw or not source.get(TEST_MARKER):
        return default
    overrides = json.loads(raw)
    if name not in overrides:
        return default
    return type(default)(overrides[name])


# ---------------------------------------------------------------- a service started from a lane

UNNAMED_LANE = "(unnamed)"  # a lane whose name is gone
LANE_VAR = "LOOMATIC_LANE"  # every lane variable: LOOMATIC_LANE<suffix> ("", "_GENERATION", "_SERVICE", ...)
# What only lane start (and a service it started) sets in a lane's environment; _SHIMS and _PYTHON only in a lane
# started before the lane authority guard's retirement (#167), whose exec-time guard set them.
LANE_MARKERS = tuple(LANE_VAR + suffix for suffix in ("_SHIMS", "_PYTHON", "_GENERATION", "_SERVICE"))
# What a lane started before the rename to Loomatic carries instead: never read for a lane's name or anything
# else, only counted as a mark of a lane whose name is gone (lane_caller), so such a lane is refused like one,
# never served as a root (fail closed).
FORMER_LANE_VAR = "DOTFILES_LANE"


def lane_var(suffix: str = "", env: Mapping[str, str] | None = None) -> str:
    """One lane variable, LOOMATIC_LANE<suffix>: its value, "" when unset."""
    source = os.environ if env is None else env
    return source.get(LANE_VAR + suffix) or ""


def former_lane_env(env: Mapping[str, str] | None = None) -> bool:
    """Whether a variable of a lane started before the rename is set (FORMER_LANE_VAR, FORMER_LANE_VAR_*)."""
    source = os.environ if env is None else env
    return any(value for key, value in source.items()
               if key == FORMER_LANE_VAR or key.startswith(FORMER_LANE_VAR + "_"))


def in_lane_env(env: Mapping[str, str] | None = None) -> bool:
    """Whether the environment marks a lane by its variables: LOOMATIC_LANE names one, or a lane started before
    the rename left its former variables (former_lane_env: a lane whose name is gone)."""
    return bool(lane_var("", env)) or former_lane_env(env)


def lane_marks(values: Mapping[str, str]) -> dict[str, str]:
    """The lane variables to export: {"": name, "_GENERATION": generation, ...} -> {"LOOMATIC_LANE": name, ...}."""
    return {LANE_VAR + suffix: value for suffix, value in values.items()}


def lane_caller(env: Mapping[str, str] | None = None) -> str | None:
    """The lane this process runs in, from its environment: LOOMATIC_LANE, else the lane whose record on this
    machine names the caller's pane (HERDR_PANE_ID or REX_BLOCK, as mux_lane.api.caller_lane reads it), else ""
    (a lane whose name is gone) when any other mark of a lane is there (LANE_MARKERS, a variable of a lane started
    before the rename); None outside a lane. Only lane start sets any of them."""
    source = os.environ if env is None else env
    named = lane_var("", source)
    if named:
        return named
    named = lane_of_pane(source)
    if named:
        return named
    if in_lane_env(source) or any(source.get(key) for key in LANE_MARKERS):
        return ""
    return None


def lane_state_dir(env: Mapping[str, str] | None = None) -> Path:
    """The lane engine's state directory, ${XDG_STATE_HOME:-~/.local/state}/lane: one directory per lane
    (LANE_META), the bare panes' records and the machine-wide entries. Every reader in the mux component uses this;
    the copies installed on their own (git-ff-default, the Rex lane runner) mirror the same literal."""
    return state_home(env) / "lane"


# One directory per lane (#234, 13d): <state>/lane/<name>/ holds the lane's files `put` copies and its --new-result
# files, and in its metadata directory (.meta, a dot name `put` cannot write) everything the engine keeps about it.
# LANE_FILES maps the suffix of each flat file of the previous layout (<state>/lane/<name><suffix>) to its name there.
# Only a lane name has a directory: any other target (a bare pane's ID) keeps the flat file.
LANE_META = ".meta"
LANE_FILES = {
    ".lane": "lane.json",  # the start record
    ".forward": "forward.json",  # the pointer to a lane on another machine
    ".session": "session",  # the session a lane's Codex or agy reported (lane_session.py)
    ".log": "log",  # the lane log
    ".checkpoints": "checkpoints",  # the lane's checkpoints (lane checkpoint)
    ".pid": "pid",  # a wait's pid marker of no caller (a forwarded wait's, a target with no record directory)
    ".replaced": "pid.replaced",
    ".watch": "watch",  # a watch's pid marker on a lane of another machine (its pointer here)
    ".watch.replaced": "watch.replaced",
    ".remote-pid": "remote-pid",  # a wait another machine forwarded here
}
LANE_DIR_NAME = re.compile(r"[a-z][a-z0-9_-]{0,31}")  # mux_lane.config.LANE_NAME


def lane_file(lane: str, suffix: str, env: Mapping[str, str] | None = None) -> Path:
    """Where the lane engine keeps `lane`'s file of this kind (a LANE_FILES suffix): in the lane's metadata directory
    for a lane name; flat (<state>/lane/<name><suffix>, the name made safe) for any other suffix or target."""
    directory = lane_state_dir(env)
    if suffix in LANE_FILES and LANE_DIR_NAME.fullmatch(lane):
        return directory / lane / LANE_META / LANE_FILES[suffix]
    return directory / (re.sub(r"[^A-Za-z0-9_.-]", "_", lane) + suffix)


def lane_records(suffix: str = ".lane", env: Mapping[str, str] | None = None) -> list[tuple[str, Path]]:
    """(lane, path) of every lane here with a file of this kind (".lane": a start record; ".forward": a pointer), by
    name. Never a flat file of the previous layout (flat_records)."""
    directory = lane_state_dir(env)
    try:
        names = sorted(path.name for path in directory.iterdir() if LANE_DIR_NAME.fullmatch(path.name))
    except OSError:
        return []
    return [(name, path) for name in names if (path := lane_file(name, suffix, env)).is_file()]


def flat_records(env: Mapping[str, str] | None = None) -> list[str]:
    """The lanes a flat start record or pointer of the previous layout (<name>.lane, <name>.forward) still names here:
    never read (the lane is invisible to this version), only named, so the user closes it with the previous version
    or removes the file."""
    try:
        paths = sorted(lane_state_dir(env).iterdir())
    except OSError:
        return []
    return [path.name for path in paths
            if path.suffix in (".lane", ".forward") and LANE_DIR_NAME.fullmatch(path.stem) and path.is_file()]


def lane_of_pane(env: Mapping[str, str]) -> str | None:
    """The lane whose start record here (in lane_state_dir) names the pane in env (HERDR_PANE_ID, REX_BLOCK); None for none.
    No multiplexer call: a pane ID that names a lane's pane only ever marks its caller as that lane."""
    panes = {env.get("HERDR_PANE_ID"), env.get("REX_BLOCK")} - {None, ""}
    if not panes:
        return None
    for lane, path in lane_records(".lane", env):
        data = read_json(path)
        if data is None or data.get("machine"):
            continue  # unreadable, or a lane mirrored to another machine before #220 (its pane lives there)
        if data.get("pane_id") in panes:
            return lane
    return None


def service_lane_env(lane: Mapping[str, object]) -> dict[str, str]:
    """What the command of a service started from `lane` (its record's `lane`, {"name"}; an older record's "allow"
    is ignored) adds to its environment: the lane's markers, LOOMATIC_LANE (never empty: UNNAMED_LANE for one whose
    name was gone) and LOOMATIC_LANE_SERVICE (a service window), so the lane's rules (notifications, direnv) hold
    there too."""
    name = lane.get("name")
    return lane_marks({"": name if isinstance(name, str) and name else UNNAMED_LANE, "_SERVICE": "1"})


def service_lane(given: Mapping[str, object] | None = None, env: Mapping[str, str] | None = None
                 ) -> dict[str, str] | None:
    """The lane a service starts for: the caller's own (lane_caller), else `given` (the lane a caller on another
    machine forwarded with --lane-guard, or a restart's recorded one), else None; its name, or the lane's
    unnamed marker (UNNAMED_LANE) for one whose name is gone."""
    source = os.environ if env is None else env
    name = lane_caller(source)
    if name is None and given is not None:
        name = str(given.get("name") or "")
    if name is None:
        return None
    return {"name": name or UNNAMED_LANE}


def call_s_env(env: Mapping[str, str] | None = None) -> str | None:
    """The raw call bound: LANE_CALL_S, else MUX_CALL_S, else None."""
    return first_env(CALL_S_NAMES, None, env)


# Notices on the caller's terminal (Rex: no notification call) -------------------------------------------

# MUX_NOTICE_TTY: the terminal a notice goes to. Unset or empty: on a Rex terminal (rex_terminal_caller), the Rex
# block's own terminal (block_terminal): the controlling terminal of the program Rex started in REX_BLOCK, as Rex
# reports it, when that program is this process or an ancestor; when Rex cannot say, the outermost terminal of the
# contiguous run of terminals up this process's chain (a harness's shell tool runs commands with no terminal or in a
# pty of its own, agy and Codex's unified_exec; the harness itself runs in its Rex block's). Elsewhere none. "none":
# no terminal notice (the hermetic checks set it). A detached wait sets it before it detaches (remember_terminal),
# since its grandchild has no terminal ancestor left, with MUX_NOTICE_TTY_ANCHOR: "<pid> <start time>" of the Rex
# block's program. A notice goes to a remembered terminal only while that process still runs there: once the block
# closed, the same device path may be another terminal's.
NOTICE_TTY = "MUX_NOTICE_TTY"
NOTICE_ANCHOR = "MUX_NOTICE_TTY_ANCHOR"
NOTICE_CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f]")
NOTICE_MAX = 400  # bytes of text (UTF-8), well under a terminal's input buffer
NOTICE_WRITE_S = 1.0  # how long a write may wait for a busy terminal to take the rest of the sequence
REX_PROCESS_S = 3.0  # how long Rex may take to say which program its block runs
REX_APP_BIN = ("Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app"
               "/Contents/MacOS/rex")
ANCESTRY_MAX = 32
NO_TERMINAL = {"", "?", "??", "-"}
# Set inside a multiplexer or a terminal nested in a Rex block (or reached with REX_BLOCK inherited): its nearest
# terminal is not the block's, so no terminal notice. SSH_ENV only where Rex did not vouch for the block's program.
NESTED_ENV = ("TMUX", "STY", "ZELLIJ", "HERDR_PANE_ID")
SSH_ENV = ("SSH_TTY", "SSH_CONNECTION")


def osc9(text: str) -> str:
    """An OSC 9 terminal notification: one line, control characters removed, at most NOTICE_MAX bytes of text."""
    line = NOTICE_CONTROL.sub(" ", " ".join(text.split()))
    if len(line.encode()) > NOTICE_MAX:
        line = line.encode()[:NOTICE_MAX - 3].decode(errors="ignore") + "..."
    return f"\x1b]9;{line}\x07"


def rex_terminal_caller() -> bool:
    """Whether the caller sits on a Rex terminal (REX_BLOCK), not in a multiplexer or another terminal program
    nested in it (Herdr, tmux, screen, zellij, TERM_PROGRAM other than Rex's): only there is the Rex block's
    terminal the caller's, and only Rex turns OSC 9 into a notification."""
    env = os.environ
    return (bool(env.get("REX_BLOCK")) and env.get("HERDR_ENV") != "1" and not any(env.get(k) for k in NESTED_ENV)
            and env.get("TERM_PROGRAM", "rex") in {"", "rex"})


def rex_block_program(block: str) -> int | None:
    """The pid of the program Rex started in `block` (`rex block call process`: child.pid); None when Rex cannot
    say (no rex, no server, an unknown block, a timeout)."""
    found = shutil.which("rex")
    bundled = Path.home() / REX_APP_BIN
    if not found and bundled.is_file() and os.access(bundled, os.X_OK):
        found = str(bundled)
    if not found:
        return None
    try:
        done = subprocess.run([found, "--autostart=false", "block", "call", "-b", block, "process"],
                              capture_output=True, text=True, timeout=REX_PROCESS_S, check=False,
                              stdin=subprocess.DEVNULL)
        child = json.loads(done.stdout).get("child") if done.returncode == 0 else None
    except (OSError, subprocess.SubprocessError, ValueError, AttributeError):
        return None
    pid = child.get("pid") if isinstance(child, dict) else None
    return pid if isinstance(pid, int) and not isinstance(pid, bool) and pid > 1 else None


def ps_env() -> dict[str, str]:
    return {**os.environ, "LC_ALL": "C"}


def device(tty: str) -> str:
    return tty if tty.startswith("/") else f"/dev/{tty}"


def process_table() -> dict[int, tuple[int, str, str]]:
    """pid -> (parent pid, terminal name as ps prints it, start time), from one `ps` call; empty when ps fails."""
    try:
        listing = subprocess.run(["ps", "-A", "-o", "pid=,ppid=,tty=,lstart="], capture_output=True, text=True,
                                 timeout=5, check=False, env=ps_env()).stdout
    except (OSError, subprocess.SubprocessError):
        return {}
    table = {}
    for line in listing.splitlines():
        fields = line.split(None, 3)
        if len(fields) >= 3 and fields[0].isdigit() and fields[1].isdigit():
            table[int(fields[0])] = (int(fields[1]), fields[2], " ".join(fields[3].split()) if len(fields) > 3 else "")
    return table


def ancestry(pid: int, table: dict[int, tuple[int, str, str]]) -> list[int]:
    """pid, its parent, ... as far as the table knows them (at most ANCESTRY_MAX, a loop ends it)."""
    chain: list[int] = []
    while pid in table and pid not in chain and len(chain) < ANCESTRY_MAX:
        chain.append(pid)
        if table[pid][0] in {0, pid}:
            break
        pid = table[pid][0]
    return chain


def terminal_anchor(pid: int, table: dict[int, tuple[int, str, str]],
                    root: int | None = None) -> tuple[str, int] | None:
    """The Rex block's terminal for process `pid`, and its anchor (the process whose life binds a remembered
    terminal to that block). With `root` (the block's program, as Rex says): its terminal when it is `pid` or an
    ancestor, else None. Without: up the chain, past the first processes with no terminal (a shell tool's
    commands), the outermost process of the contiguous run with one (a pty a harness gives its tools, then the
    harness and the block's program on the block's terminal; above it, a server with none)."""
    chain = ancestry(pid, table)
    if root is not None:
        return (device(table[root][1]), root) if root in chain and table[root][1] not in NO_TERMINAL else None
    outer = None
    for step in chain:
        if table[step][1] not in NO_TERMINAL:
            outer = step
        elif outer is not None:
            break
    return (device(table[outer][1]), outer) if outer is not None else None


def block_terminal(table: dict[int, tuple[int, str, str]]) -> tuple[str, int] | None:
    """The caller's Rex block terminal and its anchor (terminal_anchor): Rex's word for the block's program when
    it gives one; else, outside an SSH session, the outermost terminal of this process's chain."""
    if not table:
        return None
    root = rex_block_program(os.environ["REX_BLOCK"])
    if root is None and any(os.environ.get(k) for k in SSH_ENV):
        return None
    return terminal_anchor(os.getpid(), table, root)


def ancestor_terminal(pid: int, table: dict[int, tuple[int, str, str]]) -> str | None:
    """The device path of the Rex block terminal on the chain pid, its parent, ... (terminal_anchor)."""
    found = terminal_anchor(pid, table)
    return found[0] if found else None


def notice_terminal() -> str | None:
    """Where a notice goes: MUX_NOTICE_TTY, else on a Rex terminal the Rex block's terminal (block_terminal);
    None for no terminal."""
    chosen = os.environ.get(NOTICE_TTY, "")
    if chosen:
        return None if chosen == "none" else chosen
    found = block_terminal(process_table()) if rex_terminal_caller() else None
    return found[0] if found else None


def remember_terminal() -> None:
    """Before a wait detaches: keep the caller's terminal, and its anchor, for the notices the detached grandchild
    sends. An explicit MUX_NOTICE_TTY stays as it is."""
    if os.environ.get(NOTICE_TTY):
        return
    os.environ.pop(NOTICE_ANCHOR, None)
    table = process_table() if rex_terminal_caller() else {}
    found = block_terminal(table)
    if not found or not table[found[1]][2]:
        os.environ[NOTICE_TTY] = "none"
        return
    os.environ[NOTICE_TTY] = found[0]
    os.environ[NOTICE_ANCHOR] = f"{found[1]} {table[found[1]][2]}"


# A wait's process: the asynchronous-list check and the detach (lane wait/watch/send, mux-job wait) -----------


def async_list() -> bool:
    """Whether this runs as `... &` inside a compound command of a non-interactive shell.

    bash, zsh and dash start such an asynchronous list with SIGINT and SIGQUIT ignored (POSIX, job control off), and
    Python keeps an inherited SIG_IGN; a plain command and Claude Code's run_in_background keep both at their defaults
    (checked live, 2026-11-27). Read before any handler is installed. LANE_ASYNC_OK=1 (read on either backend) skips
    it for a harness that ignores both itself.
    """
    if lane_env("ASYNC_OK") == "1":
        return False
    return signal.getsignal(signal.SIGINT) == signal.SIG_IGN and signal.getsignal(signal.SIGQUIT) == signal.SIG_IGN


def detach(*, remember: bool = False) -> bool:
    """Detach a wait: True in the detached grandchild (its own session, stdio on /dev/null), False in the original
    process once the intermediate child is reaped. `remember`: keep the caller's terminal first (remember_terminal, a
    Rex caller), since the grandchild has no terminal ancestor left for its notices (terminal_notice)."""
    if remember:
        remember_terminal()
    child = os.fork()
    if child:
        os.waitpid(child, 0)
        return False
    os.setsid()
    if os.fork():
        os._exit(0)
    null = os.open(os.devnull, os.O_RDWR)
    for fd in (0, 1, 2):
        os.dup2(null, fd)
    if null > 2:
        os.close(null)
    return True


def anchor_holds(anchor: str, path: str) -> bool:
    """Whether the anchor ("<pid> <start time>") still runs, the same process (start time), on terminal `path`."""
    pid, _, started = anchor.partition(" ")
    if not pid.isdigit() or not started:
        return False
    try:
        found = subprocess.run(["ps", "-o", "tty=,lstart=", "-p", pid], capture_output=True, text=True, timeout=5,
                               check=False, env=ps_env()).stdout.split(None, 1)
    except (OSError, subprocess.SubprocessError):
        return False
    return (len(found) == 2 and found[0] not in NO_TERMINAL and device(found[0]) == path
            and " ".join(found[1].split()) == " ".join(started.split()))


def write_all(fd: int, data: bytes) -> bool:
    """Write all of `data` to a non-blocking fd, waiting at most NOTICE_WRITE_S for room: a terminal that took only
    part of an escape sequence would swallow what follows until it ends. A write that takes nothing ends it.
    select(), not poll(): macOS poll() does not wait on terminal devices; a fd past select's limit naps instead."""
    written = 0
    deadline = time.monotonic() + NOTICE_WRITE_S
    while written < len(data):
        try:
            took = os.write(fd, data[written:])
        except (BlockingIOError, InterruptedError):
            took = None
        if took == 0:
            return False
        written += took or 0
        left = deadline - time.monotonic()
        if written < len(data):
            if left <= 0:
                return False
            try:
                select.select([], [fd], [], left)
            except ValueError:  # fd >= FD_SETSIZE
                time.sleep(min(left, 0.01))
    return True


def terminal_notice(text: str) -> bool:
    """Show `text` as an OSC 9 notification on notice_terminal() (Rex turns it into a desktop notification for
    the block): a write of the whole sequence to a terminal device this user owns, a remembered one only while
    its anchor still runs on it. True when it was written."""
    path = notice_terminal()
    if not path or not path.startswith("/dev/"):
        return False
    anchor = os.environ.get(NOTICE_ANCHOR, "") if os.environ.get(NOTICE_TTY) else ""
    try:
        seen = os.lstat(path)
        if not stat.S_ISCHR(seen.st_mode):
            return False
        fd = os.open(path, os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
    except OSError:
        return False
    try:
        opened = os.fstat(fd)
        if not os.isatty(fd) or opened.st_uid != os.getuid() or opened.st_rdev != seen.st_rdev:
            return False
        if anchor and not anchor_holds(anchor, path):
            return False
        return write_all(fd, osc9(text).encode())
    except OSError:
        return False
    finally:
        os.close(fd)


# The file watcher ---------------------------------------------------------------------------------------------

WATCH_POLL_S = 0.25  # the stat poll's period (Linux, or a forced poll)
WATCH_BATCH = 32  # kqueue events read per call


def stat_key(path: Path) -> tuple[int, int, int, int] | None:
    """What a change to the file at `path` changes: (device, inode, mtime in ns, size); None when there is none."""
    try:
        info = os.stat(path)
    except OSError:
        return None
    return (info.st_dev, info.st_ino, info.st_mtime_ns, info.st_size)


def _kqueue_flags(*names: str) -> int:
    flags = 0
    for name in names:
        flags |= getattr(select, f"KQ_NOTE_{name}", 0)
    return flags


class FileWatcher:
    """Wake when one of `paths` changes: files in any directories, each existing or not yet. A change is a file
    created, written or appended to, atomically replaced (os.replace onto it), touched or removed.

    kqueue (macOS, BSD; unless `poll`): every target's parent directory, once each (an entry created, renamed or
    removed there: a creation, an atomic replace, a removal), and every existing target's own file (KQ_NOTE_WRITE
    and KQ_NOTE_EXTEND, an append or a write in place, which the directory never sees; KQ_NOTE_ATTRIB, a touch),
    registered again whenever its directory changes, so a file created or replaced since is the one watched. A
    directory event that left every target as it was (another file there) is no wake. A parent directory that cannot
    be opened (missing) makes the whole watch a stat poll.

    Elsewhere (Linux: no kqueue, as mux-job's wait has always run there) or with `poll`: stat() of every target
    every WATCH_POLL_S, a change of its device, inode, mtime or size being a wake.

    next(timeout) is True on a change, False when `timeout` s passed without one, None when the watch broke (a
    watched directory removed, the kqueue failed): it releases its descriptors then and stays broken, answering None
    from then on, and the caller falls back to its own poll. close() releases the descriptors; a closed watcher
    answers None."""

    DIRECTORY_FLAGS = ("WRITE", "RENAME", "ATTRIB", "EXTEND", "LINK", "DELETE", "REVOKE")
    FILE_FLAGS = ("WRITE", "EXTEND", "ATTRIB", "RENAME", "LINK", "DELETE", "REVOKE")
    GONE_FLAGS = ("DELETE", "REVOKE")

    def __init__(self, paths: Iterable[Path | str], *, poll: bool = False) -> None:
        self.paths = list(dict.fromkeys(Path(path) for path in paths))
        self._kq: select.kqueue | None = None  # type: ignore[name-defined]
        self._directories: dict[int, Path] = {}  # fd -> directory
        self._files: dict[Path, tuple[int, tuple[int, int]]] = {}  # target -> (fd, its (device, inode))
        self._mode = "poll"
        self._closed = False
        if not poll and hasattr(select, "kqueue") and hasattr(select, "KQ_FILTER_VNODE"):
            self._open_kqueue()
        # After the registration: a change from here on is either seen by kqueue or differs from this snapshot.
        self._snapshot = {path: stat_key(path) for path in self.paths}

    @property
    def mode(self) -> str:
        """"kqueue" or "poll"."""
        return self._mode

    def _register(self, fd: int, names: tuple[str, ...]) -> None:
        assert self._kq is not None
        event = select.kevent(fd, filter=select.KQ_FILTER_VNODE,  # type: ignore[attr-defined]
                              flags=select.KQ_EV_ADD | select.KQ_EV_CLEAR,  # type: ignore[attr-defined]
                              fflags=_kqueue_flags(*names))
        self._kq.control([event], 0, 0)

    @staticmethod
    def _open_watch_fd(path: Path, *, directory: bool) -> int:
        flags = getattr(os, "O_EVTONLY", os.O_RDONLY) | os.O_CLOEXEC | os.O_NONBLOCK
        if directory:
            flags |= getattr(os, "O_DIRECTORY", 0)
        return os.open(path, flags)

    def _open_kqueue(self) -> None:
        try:
            self._kq = select.kqueue()  # type: ignore[attr-defined]
            for directory in dict.fromkeys(path.parent for path in self.paths):
                fd = self._open_watch_fd(directory, directory=True)
                self._directories[fd] = directory
                self._register(fd, self.DIRECTORY_FLAGS)
            self._rearm()
        except OSError:
            self._release()
            return
        self._mode = "kqueue"

    def _rearm(self) -> None:
        """Watch each target's current file: a new one (created or replaced since) gets its own registration, a gone
        one's is dropped (closing its descriptor removes its kqueue filter)."""
        for path in self.paths:
            key = stat_key(path)
            current = self._files.get(path)
            if current is not None and key is not None and current[1] == key[:2] and self._linked(current[0]):
                continue  # still the file at the path (a removed one with its inode number reused is not)
            if current is not None:
                self._files.pop(path)
                with contextlib.suppress(OSError):
                    os.close(current[0])
            if key is None:
                continue
            try:
                fd = self._open_watch_fd(path, directory=False)
            except OSError:
                continue  # gone again, or unreadable: its directory still watches it
            try:
                info = os.fstat(fd)  # the file opened, even when it was replaced since the stat
                self._register(fd, self.FILE_FLAGS)
            except OSError:
                os.close(fd)
                continue
            self._files[path] = (fd, (info.st_dev, info.st_ino))

    @staticmethod
    def _linked(fd: int) -> bool:
        try:
            return os.fstat(fd).st_nlink > 0
        except OSError:
            return False

    def _changed(self) -> bool:
        changed = False
        for path in self.paths:
            key = stat_key(path)
            if key != self._snapshot.get(path):
                self._snapshot[path] = key
                changed = True
        return changed

    def next(self, timeout: float) -> bool | None:
        """Wait at most `timeout` s for a change: True, False (none), None (the watch broke)."""
        if self._closed:
            return None
        deadline = time.monotonic() + max(0.0, timeout)
        if self._mode == "poll":
            while True:
                if self._changed():
                    return True
                left = deadline - time.monotonic()
                if left <= 0:
                    return False
                time.sleep(min(left, WATCH_POLL_S))
        gone = _kqueue_flags(*self.GONE_FLAGS)
        while True:
            if self._kq is None:
                return None
            try:
                events = self._kq.control(None, WATCH_BATCH, max(0.0, deadline - time.monotonic()))
            except OSError:
                self._release()
                return None
            if not events:
                return False
            # A file's own event is a change; a directory's only when a target differs (another file there is not).
            touched = False
            for event in events:
                if event.ident in self._directories:
                    if event.fflags & gone:
                        self._release()
                        return None
                else:
                    touched = True
            self._rearm()
            if self._changed() or touched:
                return True
            if time.monotonic() >= deadline:
                return False

    def _release(self) -> None:
        kq, self._kq = self._kq, None
        if kq is not None:
            with contextlib.suppress(OSError):
                kq.close()
        for fd in [*self._directories, *(fd for fd, _ in self._files.values())]:
            with contextlib.suppress(OSError):
                os.close(fd)
        self._directories.clear()
        self._files.clear()

    def close(self) -> None:
        self._closed = True
        self._release()

    def __enter__(self) -> FileWatcher:
        return self

    def __exit__(self, *_: object) -> None:
        self.close()


# Backends: the two multiplexers as the code knows them ---------------------------------------------------------
#
# docs/mux.md, Parity between Rex and Herdr. Three things, for every mux tool (lane, mux-job, mux-service and the
# dispatcher):
#
# - BACKEND_NAMES: the backends, in no preferred order (alphabetical; neither is a default).
# - Capabilities: the backend-native extras of docs/mux.md's "Capability differences" table, one Capability per
#   row (its `row` is the start of the row's first cell, its `flag` the table's Flag column), and which backend has
#   each (CAPABILITIES; the table's Rex and Herdr cells begin with "yes" or "no" to match). Code that needs one asks
#   has_capability(), or require_capability(), which exits 69 (EX_UNAVAILABLE) naming the gap on a backend without
#   it: never an emulation.
# - Seams: per tool and backend, the variables that point it at its multiplexer CLI (`cli_env`, the first set wins,
#   else `cli` on PATH), the variables that say which pane or block it runs in (`pane_env`) and where it keeps its
#   records (`records`, under ${XDG_STATE_HOME:-~/.local/state}; mux_dispatch.core.RECORD_DIRS holds the same, as
#   the dispatcher imports nothing beside it). What runs it on each backend is mux_dispatch.core.TOOLS. seam_env()
#   builds the environment that runs a tool through its launcher (mux/bin/<tool>) on one backend against the CLIs
#   in a directory (a fake rex or herdr): one scenario, parameterised over BACKEND_NAMES, drives either backend's
#   fake.

BACKEND_NAMES = ("herdr", "rex")
BACKEND_LABELS = {"herdr": "Herdr", "rex": "Rex"}
EX_UNAVAILABLE = 69  # mux_dispatch.core.EX_UNAVAILABLE: a recorded gap, never a lane result
# Selects the backend of a mux tool before anything else (mux_dispatch.core.select_backend).
SELECT_ENV = "MUX_BACKEND"


class Capability(enum.Enum):
    """One row of docs/mux.md's capability table: `row` starts its first cell, `gap` says what is missing and what
    would close it, for require()'s refusal."""

    PROGRAM_STATUS = ("program-status", "Status of any program in the sidebar",
                      "status of any program (jobs, services, waits) in the sidebar; Herdr shows lifecycle only for "
                      "known agents (an upstream request)")
    PANE_STATE_HOOK = ("pane-state-hook", "A hook on a pane's state change",
                       "a hook on a pane's state change (Herdr's laneguard plugin); Rex runs no server hook on a "
                       "block's state")
    TIMER_CHECKS = ("timer-checks", "Timer-based checks",
                    "timer-based checks (a stalled lane, a fallback notice); neither backend runs them")
    LINUX_LOCAL_UI = ("linux-local-ui", "Local interface on Linux",
                      "a local interface on Linux; Rex on Linux is a server, driven from its apps or the CLI")
    NATIVE_APPS = ("native-apps", "Apps",
                   "native macOS and iOS apps; Herdr's own is its terminal UI")
    AGENT_BLOCKED_KIND = ("agent-blocked-kind", "agy's sign-in at `lane start`",
                          "why an agent is blocked (agy's sign-in, kind auth); Herdr's agent status has no blocked kind")

    def __init__(self, flag: str, row: str, gap: str) -> None:
        self.flag = flag
        self.row = row
        self.gap = gap


CAPABILITIES: dict[str, frozenset[Capability]] = {
    "herdr": frozenset({Capability.PANE_STATE_HOOK, Capability.LINUX_LOCAL_UI}),
    "rex": frozenset({Capability.PROGRAM_STATUS, Capability.NATIVE_APPS, Capability.AGENT_BLOCKED_KIND}),
}


def backend_capabilities(backend: str) -> frozenset[Capability]:
    """The capabilities of `backend`; KeyError for a name that is no backend."""
    return CAPABILITIES[backend]


def has_capability(backend: str, capability: Capability) -> bool:
    return capability in CAPABILITIES[backend]


def capability_gap(backend: str, capability: Capability, command: str) -> str:
    """The refusal of `command` on a backend without `capability`."""
    return (f"{command} needs {capability.gap}: the {BACKEND_LABELS[backend]} backend lacks capability {capability.flag} "
            "(docs/mux.md, Capability differences); it is not emulated")


def require_capability(backend: str, capability: Capability, command: str, *, prog: str | None = None) -> None:
    """Return when `backend` has `capability`; else print the gap and exit 69 (nothing changed, not a lane result)."""
    if not has_capability(backend, capability):
        refuse_capability(backend, capability, command, prog=prog)


def refuse_capability(backend: str, capability: Capability, command: str, *, prog: str | None = None) -> NoReturn:
    lead = f"{prog}: " if prog else ""
    print(f"{lead}{capability_gap(backend, capability, command)}", file=sys.stderr)
    print(f"{lead}nothing was changed (not a lane result)", file=sys.stderr, flush=True)
    raise SystemExit(EX_UNAVAILABLE)


# Seams ------------------------------------------------------------------------------------------------------

@dataclass(frozen=True)
class Seam:
    """How one tool finds its multiplexer on one backend."""

    cli: str  # the multiplexer CLI it calls ("" for none: a socket)
    cli_env: tuple[str, ...] = ()  # variables naming that CLI, the first set wins; else `cli` on PATH
    pane_env: tuple[str, ...] = ()  # variables naming the caller's pane or block (or the multiplexer's socket)
    records: tuple[str, ...] = ()  # the record directory under XDG_STATE_HOME; () for none of its own


# The `lane` records live in the lane state directory whatever the backend (each start record names its backend),
# and the lane engine's backends are mux_lane/backend_herdr.py and backend_rex.py (providers: mux_provider.LaneProvider).
SEAMS: dict[str, dict[str, Seam]] = {
    "lane": {
        "herdr": Seam("herdr", (), ("HERDR_PANE_ID", "HERDR_ENV")),
        "rex": Seam("rex", ("LANE_REX", "MUX_SERVICE_REX"), ("REX_BLOCK",)),
    },
    "mux-job": {
        "herdr": Seam("herdr", ("MUX_JOB_HERDR",), ("HERDR_PANE_ID", "HERDR_ENV"), ("mux-job", "herdr")),
        "rex": Seam("rex", ("MUX_JOB_REX",), ("REX_BLOCK",), ("mux-job", "rex")),
    },
    "mux-service": {
        "herdr": Seam("herdr", (), ("HERDR_PANE_ID", "HERDR_ENV"), ("herdr-service",)),
        "rex": Seam("rex", ("MUX_SERVICE_REX",), ("REX_BLOCK",), ("mux-service", "rex")),
    },
}


def seam(tool: str, backend: str) -> Seam:
    """The seam of `tool` on `backend`; KeyError for an unknown one."""
    return SEAMS[tool][backend]


def seam_env(tool: str, backend: str, bin_dir: str | os.PathLike[str], env: Mapping[str, str] | None = None, *,
             commands_dir: str | os.PathLike[str] | None = None) -> dict[str, str]:
    """The environment that runs `tool` through its launcher on `backend` against the multiplexer CLI in `bin_dir` (a
    fake rex or herdr, named as the seam's `cli`): `env` (default os.environ) with MUX_BACKEND set, `bin_dir` first
    on PATH (then `commands_dir`: where the launcher finds a Herdr command, herdr-service or herdr-job,
    when it is not beside the launcher, such as the repository's herdr/bin) and every `cli_env` variable naming
    `bin_dir/<cli>`. The other backend's pane variables are removed, so nothing but MUX_BACKEND picks the backend;
    the caller sets this backend's own (`pane_env`) when the scenario runs in a pane."""
    base = dict(os.environ if env is None else env)
    spec = seam(tool, backend)
    for other in BACKEND_NAMES:
        if other != backend:
            for name in seam(tool, other).pane_env:
                base.pop(name, None)
    base[SELECT_ENV] = backend
    directory = os.fspath(bin_dir)
    extra = [os.fspath(commands_dir)] if commands_dir is not None else []
    base["PATH"] = os.pathsep.join([directory, *extra, *([base["PATH"]] if base.get("PATH") else [])])
    if spec.cli:
        for name in spec.cli_env:
            base[name] = os.path.join(directory, spec.cli)
    return base


# The machine registry -----------------------------------------------------------------------------------------
# `mux hosts` (mux_dispatch/hosts.py) lists every backend's saved machines through one lister per backend
# (Provider.list_hosts(timeout, env) -> HostListing: mux_rex/provider.py, mux_herdr/provider.py). A lister never connects to a
# machine and never starts a server. docs/mux.md, Machine registry, documents the JSON these become.

HOST_KINDS = {"rex": "Rex host", "herdr": "Herdr machine"}  # one saved machine of each backend, in messages


@dataclass(frozen=True)
class Host:
    """One saved machine of one backend: its name (the backend's label), the backend's own key for it (`id`, None
    without one), whether it is enabled there, and the SSH target that drives it (None, with the reason in
    `unusable`, when it has none)."""

    backend: str
    name: str
    id: str | None
    enabled: bool
    ssh_target: str | None
    unusable: str | None = None


@dataclass(frozen=True)
class HostListing:
    """One backend's listing: `command` (as messages name it), `status` "listed", "missing" (its CLI is not
    installed: `error` says how it was looked for) or "failed" (`error` says why), and the hosts it listed."""

    backend: str
    command: str
    status: str
    error: str | None = None
    hosts: tuple[Host, ...] = ()


MAX_LISTING_BYTES = 4 << 20  # one listing command's stdout beyond this is a failure, not a host list
STDERR_KEEP_BYTES = 4096  # the start of a listing command's stderr kept for its error; the rest is read and dropped


class OutputTooLarge(Exception):
    """A bounded command printed more than its limit on stdout (bounded_run)."""


def bounded_run(argv: list[str], timeout: float, env: Mapping[str, str], limit: int) -> tuple[int, bytes, bytes]:
    """(exit status, stdout, the start of stderr) of argv, stdin closed. Raises subprocess.TimeoutExpired past
    `timeout` seconds and OutputTooLarge past `limit` bytes of stdout, the command killed either way: neither a hung
    nor a flooding command holds the caller or its memory. OSError when it cannot start."""
    process = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                               env=dict(env))
    deadline = time.monotonic() + timeout
    out, err = bytearray(), bytearray()
    with process, selectors.DefaultSelector() as selector:
        try:
            selector.register(process.stdout, selectors.EVENT_READ, out)  # type: ignore[arg-type]
            selector.register(process.stderr, selectors.EVENT_READ, err)  # type: ignore[arg-type]
            while selector.get_map():
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise subprocess.TimeoutExpired(argv, timeout)
                for key, _ in selector.select(remaining):
                    chunk = os.read(key.fd, 65536)
                    if not chunk:
                        selector.unregister(key.fileobj)
                    elif key.data is out:
                        out += chunk
                        if len(out) > limit:
                            raise OutputTooLarge(f"its output is over {limit} bytes")
                    else:
                        err += chunk[:max(0, STDERR_KEEP_BYTES - len(err))]
            status = process.wait(max(0.0, deadline - time.monotonic()))
        except BaseException:
            process.kill()  # never waits for the pipes: a child it left behind may still hold them
            process.wait()
            raise
    return status, bytes(out), bytes(err)


def host_listing_json(argv: list[str], backend: str, command: str, timeout: float, env: Mapping[str, str], *,
                      empty: Any, missing_status: int | None = None) -> tuple[Any, HostListing | None]:
    """(the parsed JSON stdout of a listing command, None), or (None, the HostListing of its failure). Bounded at
    `timeout` seconds and MAX_LISTING_BYTES of stdout, stdin closed; `missing_status`: an exit status that means the
    CLI is not really installed (the managed rex shim without Rex.app exits 127). Empty output is `empty` (the
    command's own shape with no rows); a literal JSON null is null, which the lister rejects as unexpected JSON."""
    kind = HOST_KINDS[backend]
    try:
        returncode, stdout, stderr = bounded_run(argv, timeout, env, MAX_LISTING_BYTES)
    except FileNotFoundError:
        return None, HostListing(backend, command, "missing", f"{argv[0]} not found")
    except subprocess.TimeoutExpired:
        return None, HostListing(backend, command, "failed",
                                 f"cannot list the saved {kind}s: {command} timed out after {timeout:g} s")
    except OutputTooLarge as error:
        return None, HostListing(backend, command, "failed", f"{command} failed: {error}")
    except (OSError, subprocess.SubprocessError, ValueError) as error:  # ValueError: a NUL in argv or env
        return None, HostListing(backend, command, "failed", f"cannot list the saved {kind}s: {error}")
    if missing_status is not None and returncode == missing_status:
        return None, HostListing(backend, command, "missing", f"{argv[0]} exited {missing_status} (not installed)")
    detail = " ".join(stderr.decode(errors="replace").split())[:200]
    if returncode != 0:
        return None, HostListing(backend, command, "failed", f"{command} failed: {detail or f'exit {returncode}'}")
    if not stdout.strip():
        return empty, None
    try:
        return json.loads(stdout), None
    except (ValueError, RecursionError):  # not UTF-8, not JSON, or nested past the parser's depth
        return None, HostListing(backend, command, "failed", f"{command} failed: its output is not JSON")
