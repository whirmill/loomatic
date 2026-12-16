"""The one Rex CLI client of the mux tools: which `rex` to run, its arguments, its environment, its errors.

Every call runs `rex --autostart=false ...` (a mux tool never starts a Rex server). A call that names its block
explicitly (`block inspect|close|rename B`, `block call -b B`, `capture -b B`, `send-key -b B`,
`api call block.event`) runs without REX_BLOCK and REX_SESSION, so a block in another session (or moved to one)
still resolves; a call about the caller itself (`whoami`) keeps them (`keep_scope`).

Used by mux-service and mux-job on Rex (mux_rex/service.py, mux_rex/job.py, through `Client`), mux-layout on Rex
(`find_rex`), the lane engine's Rex backend (mux_lane/backend_rex.py: every rex call it makes, through `spawn` and
`bounded_call`, with its own error mapping). The process identity helpers (`pid_alive`,
`pid_identity`, `pid_started`, `parse_lstart`) are here too: a Rex service's runner is identified by its PID and
start time. Standard library only, plus mux_shared (the bundled CLI's path).
"""
from __future__ import annotations

import calendar
import json
import os
import shutil
import subprocess
import time
from collections.abc import Callable, Iterable, Mapping
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

import mux_shared

NOT_FOUND = 3  # rex's exit status for a target that does not exist
UNREACHABLE = 4  # ...for a server it could not reach (a host down, the network gone)
NO_AUTOSTART = "--autostart=false"
SCOPE_ENV = ("REX_BLOCK", "REX_SESSION")
REX_APP_BIN = mux_shared.REX_APP_BIN  # Rex's bundled CLI on macOS, relative to the home directory
LSTART_FORMAT = "%a %b %d %H:%M:%S %Y"  # `ps -o lstart=` with LC_ALL=C
DEFAULT_TIMEOUT_S = 30.0


class RexError(Exception):
    """A rex call that failed: its message and rex's exit status (None when it did not run)."""

    def __init__(self, message: str, status: int | None = None) -> None:
        super().__init__(message)
        self.status = status


# The binary ----------------------------------------------------------------------------------

def app_bin(env: Mapping[str, str] | None = None) -> Path:
    """The CLI inside Rex.app under this home (HOME from `env` when given)."""
    home = env.get("HOME") if env is not None else None
    return Path(home or Path.home()) / REX_APP_BIN


def find_rex(names: Iterable[str] = (), env: Mapping[str, str] | None = None, *, app: bool = True,
             executable: bool = False) -> str | None:
    """The first of the `names` variables that is set, else rex on PATH, else the one inside Rex.app (unless
    `app` is False; `executable`: only when it is executable); None when there is none. With `env`, its PATH and
    HOME are searched, else the process's."""
    source = os.environ if env is None else env
    for name in names:
        if source.get(name):
            return source[name]
    found = shutil.which("rex") if env is None else shutil.which("rex", path=env.get("PATH", os.defpath))
    if found:
        return found
    bundled = app_bin(env)
    if app and bundled.is_file() and (not executable or os.access(bundled, os.X_OK)):
        return str(bundled)
    return None


def command(binary: str, *args: str, route: Iterable[str] = ()) -> list[str]:
    """The argv of one rex call: never starts a server; `route` (`-S HOST --timeout=...`) before the command."""
    return [binary, NO_AUTOSTART, *route, *args]


# Rex hosts ----------------------------------------------------------------------------------

def ssh_target(endpoint: str) -> str | None:
    """`user@host` for ssh://user@host (the URI itself when it has a port, which ssh accepts); else None (no ssh://
    URI, no host, an option-like one, or whitespace or a control character in it)."""
    if not endpoint.lower().startswith("ssh://"):
        return None
    if any(char.isspace() or ord(char) < 32 or ord(char) == 127 for char in endpoint):
        # Whitespace or a control character (a NUL would make subprocess refuse the argv); checked before urlsplit,
        # which silently drops a tab, a CR or a LF anywhere in the URL and strips the C0 characters at its ends.
        return None
    try:
        parts = urlsplit(endpoint)
        port = parts.port
    except ValueError:
        return None
    if not parts.hostname or parts.netloc.startswith("-"):
        return None  # no host, or option-like
    return f"ssh://{parts.netloc}" if port else parts.netloc


def find_host(rows: object, label: str) -> tuple[dict[str, Any] | None, str | None]:
    """The host of `rex hosts --json`'s `hosts` labeled `label` (Rex 1.0.1 nests each one under "host"; labels ignore
    case) and its first usable ssh:// endpoint's target: (host, target), (host, None) without one, (None, None)."""
    hosts = [row["host"] if isinstance(row.get("host"), dict) else row
             for row in (rows if isinstance(rows, list) else []) if isinstance(row, dict)]
    found = next((host for host in hosts if str(host.get("label") or "").lower() == label.lower()), None)
    if found is None:
        return None, None
    endpoints = [item for item in found.get("endpoints") or [] if isinstance(item, str)]
    return found, next((value for value in map(ssh_target, endpoints) if value), None)


# Its environment ------------------------------------------------------------------------------

def has_explicit_block(args: tuple[str, ...]) -> bool:
    """True when `args` names an explicit block target rather than relying on REX_BLOCK/REX_SESSION."""
    if args[:2] in (("block", "inspect"), ("block", "close"), ("block", "rename")):
        index = 2
        while index < len(args):
            tok = args[index]
            if tok in ("-s", "--session", "-w", "--window"):
                index += 2
                continue
            if not tok.startswith("-"):
                return True
            index += 1
        return False
    if args[:2] == ("block", "call") or args[:1] in (("capture",), ("send-key",)):
        return any(tok in ("-b", "--block") or tok.startswith(("-b=", "--block=")) for tok in args)
    if args[:3] == ("api", "call", "block.event"):
        return True
    return False


def unscoped(env: Mapping[str, str] | None = None) -> dict[str, str]:
    """`env` (default: the process's) without REX_BLOCK and REX_SESSION."""
    return {key: value for key, value in (os.environ if env is None else env).items() if key not in SCOPE_ENV}


def scope_env(args: tuple[str, ...], *, keep_scope: bool = False) -> dict[str, str] | None:
    """Subprocess env for `rex`: strip REX_BLOCK/REX_SESSION on explicit block targets unless keep_scope; None
    (inherit) otherwise."""
    if keep_scope or not has_explicit_block(args):
        return None
    return unscoped()


# Calls ---------------------------------------------------------------------------------------

def call_name(args: tuple[str, ...]) -> str:
    """The first two words of a call, as its error messages name it."""
    return " ".join(args[:2])


def first_line(stderr: str, returncode: int) -> str:
    return (stderr.strip().splitlines() or [f"exit {returncode}"])[0]


def spawn(binary: str, *args: str, route: Iterable[str] = (), keep_scope: bool = False,
          stderr: int = subprocess.PIPE, preexec_fn: Callable[[], object] | None = None) -> subprocess.Popen[str]:
    """Start one rex call (`command`'s argv) with no stdin, its stdout (and, unless `stderr` says otherwise, its
    stderr) piped as text, REX_BLOCK/REX_SESSION stripped on an explicit block target (`scope_env`). OSError when it
    cannot start. The lane's event stream (`rex events`) and `bounded_call` run theirs through it."""
    return subprocess.Popen(command(binary, *args, route=route), stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=stderr, text=True, env=scope_env(args, keep_scope=keep_scope),
                            preexec_fn=preexec_fn)


def bounded_call(binary: str, *args: str, timeout: float, route: Iterable[str] = (), keep_scope: bool = False,
                 running: list[subprocess.Popen[str]] | None = None) -> tuple[subprocess.Popen[str], str, str]:
    """One rex call (`spawn`) bounded by `timeout`: the finished process, its stdout and its stderr, whatever its
    exit status. Past the bound it is killed and reaped, then subprocess.TimeoutExpired; OSError when it cannot
    start. `running` holds it while it runs (the lane's ctx.CURRENT, so a stop signal ends it with its caller)."""
    with spawn(binary, *args, route=route, keep_scope=keep_scope) as call:
        if running is not None:
            running.append(call)
        try:
            stdout, stderr = call.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            call.kill()
            call.wait()  # not communicate(): a child of it may still hold the pipes
            raise
        finally:
            if running is not None:
                running.remove(call)
    return call, stdout, stderr


def parse_object(text: str, fail: Callable[[], Exception]) -> dict[str, Any]:
    """A rex call's JSON output as an object ({} for empty output or a non-object); `fail()` is raised for
    output that is not JSON."""
    try:
        value = json.loads(text or "{}")
    except json.JSONDecodeError:
        raise fail() from None
    return value if isinstance(value, dict) else {}


class Client:
    """A tool's rex CLI: the variables that name it (`names`, first set wins), the hint when none is found, and
    the error its calls raise (`error(message, status)`)."""

    def __init__(self, names: tuple[str, ...], missing: str,
                 error: Callable[[str, int | None], Exception] = RexError) -> None:
        self.names = names
        self.missing = missing
        self.error = error

    def binary(self) -> str:
        found = find_rex(self.names)
        if not found:
            raise self.error(self.missing, None)
        return found

    def run(self, *args: str, timeout: float = DEFAULT_TIMEOUT_S, keep_scope: bool = False,
            route: Iterable[str] = ()) -> str:
        """Run a rex command (stdin closed) and return its stdout; a failure raises the client's error with rex's
        status (None when it did not run or timed out).

        Explicit block-targeted calls strip REX_BLOCK and REX_SESSION; caller-identity calls keep them. `route`
        (global options such as `--timeout=3s`) goes before the command, so the command is still judged by its
        own words."""
        try:
            done = subprocess.run(command(self.binary(), *args, route=route), stdin=subprocess.DEVNULL,
                                  capture_output=True, text=True, timeout=timeout, check=False,
                                  env=scope_env(args, keep_scope=keep_scope))
        except (OSError, subprocess.TimeoutExpired) as error:
            raise self.error(f"rex {call_name(args)}: {error}", None) from None
        if done.returncode != 0:
            raise self.error(f"rex {call_name(args)} failed: {first_line(done.stderr, done.returncode)}",
                             done.returncode)
        return done.stdout

    def json(self, *args: str, keep_scope: bool = False, timeout: float = DEFAULT_TIMEOUT_S,
             route: Iterable[str] = ()) -> dict[str, Any]:
        text = self.run(*args, keep_scope=keep_scope, timeout=timeout, route=route)
        return parse_object(text, lambda: self.error(f"rex {call_name(args)}: output is not JSON", None))

    def block_open(self, block: str | None) -> bool:
        """Whether Rex still finds the block (`block inspect`); the client's error when it cannot tell."""
        return self.block_window(block) is not None

    def block_window(self, block: str | None) -> str | None:
        """The window holding this block ("?" when Rex names none), or None when the block is gone."""
        if not block:
            return None
        try:
            info = self.json("block", "inspect", block, "--json")
        except Exception as error:
            if getattr(error, "status", None) == NOT_FOUND:
                return None
            raise
        return str((info.get("block") or {}).get("window_id") or "") or "?"


# Processes -----------------------------------------------------------------------------------

def pid_alive(pid: Any) -> bool:
    if not isinstance(pid, int) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def ps_env() -> dict[str, str]:
    """`ps` in the C locale and UTC, so `lstart` reads the same everywhere."""
    return {**os.environ, "LC_ALL": "C", "TZ": "UTC"}


def pid_identity(pid: Any) -> tuple[bool, str]:
    """(alive_not_zombie, lstart) via `ps -o stat=,lstart=` (macOS BSD ps + Linux procps-ng, UTC)."""
    if not pid_alive(pid):
        return False, ""
    try:
        done = subprocess.run(["ps", "-o", "stat=,lstart=", "-p", str(pid)], capture_output=True, text=True,
                              timeout=10, check=False, env=ps_env())
    except (OSError, subprocess.TimeoutExpired):
        return True, ""
    line = done.stdout.strip()
    if done.returncode != 0 or not line:
        return False, ""
    parts = line.split(None, 1)
    if parts[0].startswith("Z"):
        return False, ""
    return True, parts[1].strip() if len(parts) == 2 else ""


def pid_started(pid: Any) -> str:
    """Process start timestamp in UTC (`ps -o lstart=`), or "" if gone."""
    alive, started = pid_identity(pid)
    return started if alive else ""


def parse_lstart(value: Any) -> int | None:
    """Parse a UTC `ps -o lstart=` timestamp into epoch seconds, or None if unparseable."""
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        return calendar.timegm(time.strptime(value.strip(), LSTART_FORMAT))
    except ValueError:
        return None
