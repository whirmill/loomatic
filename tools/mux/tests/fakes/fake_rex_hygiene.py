"""Process hygiene shared by the fake-rex suites (the lane suites, test_lane_rex*.py, and the provider contract suite):
a run prefix, the fakes' guard and strict session scoping, and a janitor.

- The run prefix. Every temporary directory of a suite starts with `fakerex-<run>-<suite pid>-`, where <run> is
  FAKE_REX_RUN (tools/mux/tests/conftest.py sets one per pytest run) or this process's pid. A process whose command line carries the
  prefix belongs to this run; check_fake_rex_orphans.py counts them after the suites, and nothing else.
- FAKE_GUARD, pasted into each fake rex (`# @fake-rex-hygiene@`): hygiene_guard() makes a long-lived fake
  (`rex events`) register its pid and end when its state file is gone, when its parent dies (it was reparented:
  getppid polled), when the suite process (FAKE_REX_OWNER) dies, or on EPIPE (SIGPIPE back to its default).
  strict_scope() is Rex's session scoping, ON by default (FAKE_REX_STRICT_SESSION=0 disables it): a block
  outside REX_BLOCK's (or REX_SESSION's) session is "not found" (exit 3) without `-s`, and `-s <session or
  block>` scopes the call.
- The janitor. install() starts one detached process per suite that holds the read end of a pipe. A clean exit
  (tearDownModule, atexit) writes "ok" first; on EOF without it (the suite was SIGKILLed) the janitor kills
  what the suite left: the registered pids and process groups, every process carrying the suite's prefix, and
  their descendants (a process group only when its leader is one of those, never the caller's), then removes the
  suite's temporary directories.
"""
from __future__ import annotations

import atexit
import contextlib
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

RUN = os.environ.get("FAKE_REX_RUN") or str(os.getpid())
RUN_PREFIX = f"fakerex-{RUN}-"  # every suite of this run
PREFIX = f"{RUN_PREFIX}{os.getpid()}-"  # this suite process
STRICT = "FAKE_REX_STRICT_SESSION"
MARKER = "# @fake-rex-hygiene@\n"

FAKE_GUARD = r'''
def hygiene_register(line):
    """Note a pid ("pid N") or process group ("pgid N [lstart]") for the suite's cleanups and janitor."""
    if os.environ.get("FAKE_REX_REGISTRY"):
        parts = line.split(None, 2)
        if len(parts) == 2 and parts[0] == "pgid" and parts[1].isdigit():
            import subprocess
            proc = subprocess.run(["ps", "-o", "lstart=", "-p", parts[1]], capture_output=True, text=True,
                                  check=False, env={**os.environ, "LC_ALL": "C", "TZ": "UTC"})
            started = proc.stdout.strip() if proc.returncode == 0 else ""
            if started:
                line = f"pgid {parts[1]} {started}"
        with open(os.environ["FAKE_REX_REGISTRY"], "a") as handle:
            handle.write(line + "\n")


def hygiene_guard():
    """A long-lived fake ends with its test: registered, and gone with its state file, its parent, its owner
    (the suite process) or its reader (EPIPE)."""
    import threading
    state = Path(os.environ["FAKE_REX_STATE"])
    parent, owner = os.getppid(), int(os.environ.get("FAKE_REX_OWNER") or 0)
    hygiene_register(f"pid {os.getpid()}")
    signal.signal(signal.SIGPIPE, signal.SIG_DFL)  # a write to a closed pipe ends it at once

    def gone():
        if not state.exists() or os.getppid() != parent:
            return True
        if owner:
            try:
                os.kill(owner, 0)
            except ProcessLookupError:
                return True
            except PermissionError:
                pass
        return False

    def watch():
        while not gone():
            time.sleep(0.2)
        os._exit(0)
    threading.Thread(target=watch, daemon=True).start()


def strict_scope(argv, blocks, home_session):
    """(argv without its -s, None) or (argv, 3) for a block outside the scope; argv as is when disabled (=0)."""
    if os.environ.get("FAKE_REX_STRICT_SESSION") == "0":
        return argv, None
    rest, scope = list(argv), None
    if rest[:1] == ["-s"]:
        scope, rest = rest[1], rest[2:]
    if rest[:2] in (["block", "inspect"], ["block", "close"], ["block", "rename"], ["block", "call"]) \
            or rest[:1] in (["capture"], ["send-key"]) or rest[:3] == ["api", "call", "block.event"]:
        if "-s" in rest:
            at = rest.index("-s")
            scope = rest[at + 1]
            del rest[at:at + 2]
        if rest[:3] == ["api", "call", "block.event"]:
            target = json.loads(rest[3]).get("block_id")
        elif "-b" in rest:
            target = rest[rest.index("-b") + 1]
        else:
            target = next((tok for tok in rest[2:] if tok.startswith("block:")),
                          rest[2] if len(rest) > 2 else None)
    else:
        return rest, None
    if scope is None:
        caller = os.environ.get("REX_BLOCK")
        if caller:
            session = (blocks.get(caller) or {}).get("session") or home_session
        elif os.environ.get("REX_SESSION"):
            session = os.environ["REX_SESSION"]
        else:
            return rest, None
    elif scope.startswith("block:"):
        if scope not in blocks:
            print(f'Error: block target "{scope}" not found', file=sys.stderr)
            return rest, 3
        session = blocks[scope].get("session")
    else:
        session = scope
    if target in blocks and blocks[target].get("session") != session:
        print(f'Error: block target "{target}" not found', file=sys.stderr)
        return rest, 3
    return rest, None
'''


def fake(script: str) -> str:
    """A fake rex with FAKE_GUARD pasted at its marker (after its imports)."""
    if MARKER not in script:
        raise ValueError("fake rex without the hygiene marker")
    return script.replace(MARKER, FAKE_GUARD, 1)


def mkdtemp(label: str) -> Path:
    """A suite's temporary directory, carrying this run's prefix."""
    return Path(tempfile.mkdtemp(prefix=f"{PREFIX}{label}"))


_registry: Path | None = None
_pipe: int | None = None
_janitor: subprocess.Popen | None = None


def registry() -> Path:
    global _registry
    if _registry is None:
        fd, raw = tempfile.mkstemp(prefix=f"{PREFIX}registry-")
        os.close(fd)
        _registry = Path(raw)
    return _registry


def env() -> dict[str, str]:
    """What every fake call's environment carries: the owner, the registry, the strict flag (on by default) and no
    terminal notice (MUX_NOTICE_TTY=none: a Rex notice never reaches the terminal the suite runs in)."""
    return {"FAKE_REX_OWNER": str(os.getpid()), "FAKE_REX_REGISTRY": str(registry()),
            STRICT: os.environ.get(STRICT, "1"), "MUX_NOTICE_TTY": "none"}


def lstart(pid: int) -> str:
    """Process start timestamp via `ps -o lstart=`, or "" if gone (macOS BSD ps + Linux procps-ng)."""
    if pid <= 0:
        return ""
    proc = subprocess.run(["ps", "-o", "lstart=", "-p", str(pid)], capture_output=True, text=True, check=False,
                          env={**os.environ, "LC_ALL": "C", "TZ": "UTC"})
    return proc.stdout.strip() if proc.returncode == 0 else ""


def register_group(pgid: int) -> None:
    """A process group the suite started itself (its leader carries no prefix), for the janitor."""
    started = lstart(pgid)
    line = f"pgid {pgid} {started}" if started else f"pgid {pgid}"
    with open(registry(), "a") as handle:
        handle.write(line + "\n")


def end_group(proc: subprocess.Popen) -> None:
    """A cleanup: SIGKILL a process started with start_new_session (a waiter and its `rex events`), then reap it."""
    if proc.returncode is None:
        kill(proc.pid, group=True)
        proc.wait()
        return
    if any(row[1] == proc.pid and PREFIX in row[2] for pid, row in processes().items() if pid != os.getpid()):
        kill(proc.pid, group=True)


def processes() -> dict[int, tuple[int, int, str]]:
    """pid -> (ppid, pgid, command line) of every process."""
    rows = subprocess.run(["ps", "-A", "-ww", "-o", "pid=,ppid=,pgid=,command="], capture_output=True, text=True,
                          check=False).stdout
    table = {}
    for line in rows.splitlines():
        parts = line.split(None, 3)
        if len(parts) >= 3 and all(part.isdigit() for part in parts[:3]):
            table[int(parts[0])] = (int(parts[1]), int(parts[2]), parts[3] if len(parts) == 4 else "")
    return table


def carrying(prefix: str, table: dict[int, tuple[int, int, str]] | None = None) -> dict[int, str]:
    """pid -> command line of the processes whose command line carries the prefix (this process excluded)."""
    table = processes() if table is None else table
    return {pid: row[2] for pid, row in table.items() if prefix in row[2] and pid != os.getpid()}


def kill(pid: int, *, group: bool = False) -> None:
    try:
        (os.killpg if group else os.kill)(pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass


def kill_registered(path: Path, tmp: Path) -> None:
    """A test's cleanup: SIGKILL the registered fakes, and the registered process groups whose leader is a fake,
    that are still that test's (their command line names its temporary directory): a reused pid is never
    touched."""
    if not path.exists():
        return
    mine = carrying(str(tmp))
    for line in path.read_text().splitlines():
        parts = line.split(None, 2)
        if len(parts) >= 2 and parts[0] in ("pid", "pgid") and parts[1].isdigit() and int(parts[1]) in mine:
            kill(int(parts[1]), group=parts[0] == "pgid")


def sweep(prefix: str, path: Path | None, spare: set[int]) -> int:
    """Kill what a dead suite left; the count of processes found. `spare`: process groups never killed."""
    found = 0
    for _ in range(3):
        table = processes()
        roots = set(carrying(prefix, table))
        groups: set[int] = set()
        if path is not None and path.exists():
            for line in path.read_text().splitlines():
                parts = line.split(None, 2)
                if len(parts) < 2 or not parts[1].isdigit():
                    continue
                kind, pid = parts[0], int(parts[1])
                if kind == "pgid" and pid not in spare and pid not in groups:
                    recorded = parts[2].strip() if len(parts) == 3 else ""
                    has_prefix = any(p != os.getpid() and row[1] == pid and prefix in row[2]
                                     for p, row in table.items())
                    if has_prefix or (recorded and pid in table and lstart(pid) == recorded):
                        groups.add(pid)
                elif kind == "pid" and pid in table and prefix in table[pid][2]:
                    roots.add(pid)
        roots |= {pid for pid, row in table.items() if row[1] in groups}
        children: dict[int, list[int]] = {}
        for pid, row in table.items():
            children.setdefault(row[0], []).append(pid)
        doomed, todo = set(), list(roots)
        while todo:
            pid = todo.pop()
            if pid in doomed or pid in (os.getpid(), 1):
                continue
            doomed.add(pid)
            todo += children.get(pid, [])
        groups |= {table[pid][1] for pid in doomed if table[pid][1] in doomed}
        groups -= spare
        if not doomed and not groups:
            break
        found += len(doomed)
        for pgid in groups:
            kill(pgid, group=True)
        for pid in doomed:
            kill(pid)
        time.sleep(0.2)
    return found


def janitor() -> int:
    """The detached janitor (FAKE_REX_JANITOR=<prefix>): wait for the suite's pipe to end, sweep unless it said ok."""
    prefix, path = os.environ["FAKE_REX_JANITOR"], Path(os.environ["FAKE_REX_JANITOR_REGISTRY"])
    spare = {int(group) for group in os.environ.get("FAKE_REX_JANITOR_SPARE", "").split(",") if group}
    data = b""
    while chunk := sys.stdin.buffer.read(64):
        data += chunk
    if data != b"ok":
        sweep(prefix, path, spare | {os.getpgrp()})
        for left in Path(tempfile.gettempdir()).glob(f"{prefix}*"):  # the dead suite's temporary directories
            if left.is_dir() and not left.is_symlink():
                shutil.rmtree(left, ignore_errors=True)
    path.unlink(missing_ok=True)
    return 0


def install() -> None:
    """Start this suite's janitor (once); setUpModule calls it."""
    global _pipe, _janitor
    if _pipe is not None:
        return
    read, write = os.pipe()
    spare = {os.getpgrp()}
    with contextlib.suppress(OSError):
        spare.add(os.getpgid(os.getppid()))
    # The prefix travels in the environment: the janitor's own command line must not carry it.
    child_env = {**os.environ, "FAKE_REX_JANITOR": PREFIX, "FAKE_REX_JANITOR_REGISTRY": str(registry()),
                 "FAKE_REX_JANITOR_SPARE": ",".join(str(group) for group in sorted(spare))}
    _janitor = subprocess.Popen([sys.executable, "-I", "-B", __file__], stdin=read, stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, env=child_env, start_new_session=True, close_fds=True)
    os.close(read)
    _pipe = write
    atexit.register(finish)


def finish() -> None:
    """A clean end: the janitor leaves everything to the tests' own cleanups (and the orphan check)."""
    global _pipe
    if _pipe is None:
        return
    try:
        os.write(_pipe, b"ok")
    except OSError:
        pass
    os.close(_pipe)
    _pipe = None
    if _janitor is not None:
        with contextlib.suppress(subprocess.TimeoutExpired):
            _janitor.wait(timeout=5)


if __name__ == "__main__":
    raise SystemExit(janitor())
