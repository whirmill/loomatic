"""The lane runner: what a Rex lane's window runs (docs/mux.md, "lane on Rex").

    lane_runner.py NAME --generation HEX [--cwd DIR] -- HARNESS [ARGS...]

`lane start` opens the window with this command and the lane's environment (LOOMATIC_LANE,
LOOMATIC_LANE_ALLOW, the harness defaults), then writes the
lane's start record. The runner:

1. waits up to LANE_START_READY_S (30 s) for that record: this lane's name, this block (REX_BLOCK) and
   this generation. Without it (the start failed or was replaced) it exits 1 and the window closes, so a
   failed start never leaves a harness behind. On a Rex host (a lane started from another machine with
   `--machine`) the record here is the lane's mirror (<lane>.mirror), which the coordinator publishes over
   SSH; either counts. With --cwd it also exits 1 unless it runs in DIR: Rex starts a terminal in the
   home directory, without an error, when its -c names no directory, and a harness must never run in the
   wrong checkout;
2. sets up the lane's exec-time guard from the guard beside it (lane_authority.lane_exec_setup: the
   git, gh, kubectl and helm shims first on PATH, and the lane's git pre-push hook), then runs the harness
   as the terminal's foreground job, in its own process group (Ctrl-C reaches the harness only, and Rex
   reports the harness as the block's foreground process). A guard that cannot be set up (missing, older,
   incomplete or failing) refuses the start: the runner logs why, exits 1 and the window closes, so no
   harness runs in a lane without its exec-time guard (fail closed);
3. when the harness exits, takes the terminal back, clears the block's program status (OSC 7501
   `state=clear`: Rex keeps the last report while the reporting pid lives on, and this pid becomes the
   shell), notes the exit in the lane log, and execs the user's login shell with the same environment:
   the block stays, like a Herdr pane after its agent exits, and a harness restarted there is still the
   lane for the authority guard.
"""
from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import stat
import os
import re
import signal
import sys
import time
from pathlib import Path

POLL_S = 0.1
CLEAR = "\x1b]7501;state=clear\x1b\\"


def state_dir() -> Path:
    """The lane state directory, as mux_shared.lane_state_dir names it (the runner imports nothing of the library
    before its guard is set up)."""
    return Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "lane"


def record_path(name: str) -> Path:
    return state_dir() / (re.sub(r"[^A-Za-z0-9_.-]", "_", name) + ".lane")


def own_record(name: str, generation: str, block: str | None) -> bool:
    """The lane's start record, or its mirror on a Rex host, names this generation and this block."""
    for path in (record_path(name), record_path(name).with_suffix(".mirror")):
        try:
            data = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if isinstance(data, dict) and data.get("generation") == generation and (
                not block or data.get("pane_id") == block):
            return True
    return False


def log(name: str, message: str) -> None:
    try:
        path = state_dir() / (re.sub(r"[^A-Za-z0-9_.-]", "_", name) + ".log")
        with path.open("a") as handle:
            handle.write(f"{time.strftime('%Y-%m-%d %H:%M:%S')} {message}\n")
    except OSError:
        pass


class RegularFileLoader(importlib.machinery.SourceFileLoader):
    """lane_authority.py's loader, by the rules of the guard's own (lane_authority._RegularFileLoader, issue #124;
    the runner imports nothing of the library before its guard is set up): it reads the source or its pyc only when
    it is a regular file. A FIFO, device or directory planted at either is opened without blocking and refused
    (OSError) before any read: a refused pyc is skipped for the source, as the import system skips an unreadable
    one, and a refused source fails the setup, so nothing starts (fail closed). Read through the descriptor it
    checked, so the file cannot be swapped in between (issue #130). Only the source itself and a pyc of
    it in __pycache__ beside it are read, none of them through a symbolic link (O_NOFOLLOW,
    path_stats by lstat): a pyc elsewhere (a cache prefix) is refused for the source, and a linked source fails
    (issue #130)."""

    def path_stats(self, path: str) -> dict[str, float]:
        # The source's own entry, never a link's target: a linked source fails its stat, so no pyc is checked
        # against it and its read below fails the load.
        status = os.lstat(path)
        if not stat.S_ISREG(status.st_mode):
            raise OSError(f"the lane authority guard reads regular files only, not {path}")
        return {"mtime": status.st_mtime, "size": status.st_size}

    def get_data(self, path: str) -> bytes:
        folder, name = os.path.split(self.path)
        parent, cached = os.path.split(path)
        if path == self.path:
            steps = [name]
        elif (os.path.split(parent) == (folder, "__pycache__") and cached.startswith(name.rpartition(".")[0] + ".")
              and cached.endswith(".pyc")):
            steps = ["__pycache__", cached]
        else:  # a pyc elsewhere (a cache prefix) or any other file: never read
            raise OSError(f"the lane authority guard reads its own tree only, not {path}")
        cloexec = getattr(os, "O_CLOEXEC", 0)
        directory = os.open(folder, os.O_RDONLY | os.O_NOFOLLOW | getattr(os, "O_DIRECTORY", 0) | cloexec)
        try:
            for step in steps[:-1]:
                inner = os.open(step, os.O_RDONLY | os.O_NOFOLLOW | getattr(os, "O_DIRECTORY", 0) | cloexec,
                                dir_fd=directory)
                os.close(directory)
                directory = inner
            descriptor = os.open(steps[-1], os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW | cloexec, dir_fd=directory)
        finally:
            os.close(directory)
        try:
            if not stat.S_ISREG(os.fstat(descriptor).st_mode):
                raise OSError(f"the lane authority guard reads regular files only, not {path}")
            chunks = []
            while chunk := os.read(descriptor, 1 << 20):
                chunks.append(chunk)
            return b"".join(chunks)
        finally:
            os.close(descriptor)


class GuardSetupError(Exception):
    """The lane's exec-time guard cannot be set up here: the harness must not start."""


def exec_guard_env(name: str) -> dict[str, str]:
    """The lane's exec-time guard: its shims first on PATH and its pre-push hook, from the guard beside
    this runner (lane_authority.lane_exec_setup). GuardSetupError (logged) when that guard is missing, older (no
    lane_exec_setup), incomplete or fails, and when the lane's marker is absent (no LOOMATIC_LANE: this runner
    only ever starts a lane, so a lane start that lost its environment, or one from a coordinator older than the
    rename, would otherwise run the harness unguarded): the runner then starts nothing."""
    if not os.environ.get("LOOMATIC_LANE"):
        log(name, "exec-time guard not set up, nothing started: no lane marker (LOOMATIC_LANE) in the environment")
        raise GuardSetupError("no lane marker (LOOMATIC_LANE) in the runner's environment")
    try:
        path = Path(__file__).resolve().parents[1] / "lane_authority.py"
        spec = importlib.util.spec_from_file_location("lane_authority", path,
                                                      loader=RegularFileLoader("lane_authority", str(path)))
        if spec is None or spec.loader is None:
            raise ImportError("no lane_authority.py beside the runner")
        bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        # No caller's cache directory (PYTHONPYCACHEPREFIX, -X pycache_prefix): only the pyc beside the source
        # counts, as under the guard hooks' -I (issue #130).
        prefix, sys.pycache_prefix = sys.pycache_prefix, None
        try:
            try:
                module = exec_guard(spec)
            except (EOFError, ValueError, ImportError, TypeError):
                # An unreadable lane_authority.<tag>.pyc (truncated: EOFError; bad data: ValueError; a non-code
                # object: ImportError; an unhashable marshalled member: TypeError): once more from source, as the
                # guard's entry loads its package (os.devnull is never a directory, so no pyc is read there; none is
                # written). A second failure refuses the start (issue #118).
                sys.pycache_prefix = os.devnull
                module = exec_guard(spec)
        finally:
            sys.dont_write_bytecode, sys.pycache_prefix = bytecode, prefix
        return module.lane_exec_setup(dict(os.environ))
    except Exception as error:  # noqa: BLE001 - fail closed: no harness without the lane's exec-time guard
        log(name, f"exec-time guard not set up, nothing started: {error}")
        raise GuardSetupError(str(error)) from None


def exec_guard(spec):
    """A fresh module of `spec` (lane_authority.py) executed as lane_authority, or no such module."""
    module = importlib.util.module_from_spec(spec)
    sys.modules["lane_authority"] = module  # its dataclasses resolve their module there
    try:
        spec.loader.exec_module(module)
    except BaseException:
        sys.modules.pop("lane_authority", None)
        raise
    return module


def own_group() -> None:
    """In the forked harness: lead a process group of its own (the parent sets it too, whichever runs first).

    macOS refuses the child's setpgid(0, 0) with EPERM now and then (about 0.3% of starts) when the
    parent's setpgid(pid, pid) is setting the same group at that moment: the group is then set already, so that
    EPERM is success. Any other failure, or an EPERM that left the child outside its own group, is raised."""
    try:
        os.setpgid(0, 0)
    except PermissionError:
        if os.getpgrp() != os.getpid():
            raise


def run_harness(argv: list[str]) -> int:
    """The harness as the terminal's foreground job; its exit status (-N for signal N, as
    os.waitstatus_to_exitcode gives it)."""
    try:
        tty = os.open("/dev/tty", os.O_RDWR)
    except OSError:
        tty = None
    signal.signal(signal.SIGTTOU, signal.SIG_IGN)
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    signal.signal(signal.SIGQUIT, signal.SIG_IGN)
    pid = os.fork()
    if pid == 0:  # the harness: its own group, in front, default signals
        try:
            own_group()
            if tty is not None:
                os.tcsetpgrp(tty, os.getpgrp())
            for number in (signal.SIGTTOU, signal.SIGINT, signal.SIGQUIT):
                signal.signal(number, signal.SIG_DFL)
            os.execvp(argv[0], argv)
        except OSError as error:
            print(f"lane runner: cannot run {argv[0]}: {error}", file=sys.stderr)
        os._exit(127)
    try:
        os.setpgid(pid, pid)
    except OSError:
        pass  # the child set it first
    if tty is not None:
        try:
            os.tcsetpgrp(tty, pid)
        except OSError:
            pass
    while True:
        try:
            _, status = os.waitpid(pid, 0)
            break
        except ChildProcessError:
            status = 0
            break
        except InterruptedError:
            continue
    if tty is not None:
        try:
            os.tcsetpgrp(tty, os.getpgrp())
        except OSError:
            pass
        os.close(tty)
    return os.waitstatus_to_exitcode(status) if status else 0


def main(argv: list[str]) -> int:
    if "--" not in argv or len(argv) < 5 or argv[1] != "--generation":
        print("usage: lane_runner.py NAME --generation HEX [--cwd DIR] -- HARNESS [ARGS...]", file=sys.stderr)
        return 2
    name, generation = argv[0], argv[2]
    options = argv[3:argv.index("--")]
    harness = argv[argv.index("--") + 1:]
    if not harness or (options and (len(options) != 2 or options[0] != "--cwd")):
        print("usage: lane_runner.py NAME --generation HEX [--cwd DIR] -- HARNESS [ARGS...]", file=sys.stderr)
        return 2
    if options and os.path.realpath(os.getcwd()) != os.path.realpath(options[1]):
        print(f"lane {name}: running in {os.getcwd()}, not the lane's {options[1]} (missing there?); nothing started",
              file=sys.stderr)
        return 1
    block = os.environ.get("REX_BLOCK")
    deadline = time.monotonic() + float(os.environ.get("LANE_START_READY_S") or 30)
    while not own_record(name, generation, block):
        if time.monotonic() >= deadline:
            print(f"lane {name}: no start record of this lane (generation {generation}) appeared; nothing started",
                  file=sys.stderr)
            return 1
        time.sleep(POLL_S)
    try:
        guard_env = exec_guard_env(name)
    except GuardSetupError as error:
        print(f"lane {name}: cannot set up the lane's exec-time guard ({error}); nothing started (fail closed): "
              "rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic "
              "checkout on this machine (mux component), then start the lane again", file=sys.stderr)
        return 1
    os.environ.update(guard_env)  # the harness, and the shell after it, keep it
    code = run_harness(harness)
    sys.stdout.write(CLEAR)
    sys.stdout.flush()
    log(name, f"its harness ({os.path.basename(harness[0])}) exited ({code}); a login shell holds its block")
    # Flushed: the exec below drops anything still buffered (a block-buffered stdout that is no terminal).
    print(f"\nlane {name}: {os.path.basename(harness[0])} exited ({code}); this is the lane's shell", flush=True)
    shell = os.environ.get("SHELL") or "/bin/zsh"
    signal.signal(signal.SIGINT, signal.SIG_DFL)
    signal.signal(signal.SIGQUIT, signal.SIG_DFL)
    signal.signal(signal.SIGTTOU, signal.SIG_DFL)
    os.execv(shell, ["-" + os.path.basename(shell)])
    return 0  # not reached


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
