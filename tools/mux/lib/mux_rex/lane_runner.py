"""The lane runner: what a Rex lane's window runs (docs/mux.md, "lane on Rex").

    lane_runner.py NAME --generation HEX [--cwd DIR] -- HARNESS [ARGS...]

`lane start` opens the window with this command and the lane's environment (LOOMATIC_LANE, the harness
defaults), then writes the lane's start record. The runner:

1. waits up to START_READY_S (30 s) for that record: this lane's name, this block (REX_BLOCK) and
   this generation. Without it (the start failed or was replaced) it exits 1 and the window closes, so a
   failed start never leaves a harness behind (a start another machine forwarded here writes it here too).
   With --cwd it also exits 1 unless it runs in DIR: Rex starts a terminal in the
   home directory, without an error, when its -c names no directory, and a harness must never run in the
   wrong checkout;
2. checks the lane's marker (LOOMATIC_LANE: a start that lost its environment, or one from a coordinator older
   than the rename, starts nothing; the runner logs why, exits 1 and the window closes), then runs the harness
   as the terminal's foreground job, in its own process group (Ctrl-C reaches the harness only, and Rex
   reports the harness as the block's foreground process);
3. when the harness exits, takes the terminal back, clears the block's program status (OSC 7501
   `state=clear`: Rex keeps the last report while the reporting pid lives on, and this pid becomes the
   shell), notes the exit in the lane log, and execs the user's login shell with the same environment:
   the block stays, like a Herdr pane after its agent exits, and a harness restarted there is still the
   lane (its marker stays).
"""
from __future__ import annotations

import json
import os
import signal
import sys
import time
from pathlib import Path

POLL_S = 0.1
START_READY_S = 30.0  # how long the runner waits for the lane's start record (start_ready_s)
CLEAR = "\x1b]7501;state=clear\x1b\\"


def state_dir() -> Path:
    """The lane state directory, as mux_shared.lane_state_dir names it (the runner imports nothing of the
    library)."""
    return Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "lane"


def lane_file(name: str, file: str) -> Path:
    """The lane's file in its lane directory's metadata directory, as mux_shared.lane_file places it (LANE_FILES:
    "lane.json" the start record, "log" the lane log)."""
    return state_dir() / name / ".meta" / file


def start_ready_s() -> float:
    """START_READY_S, or the test kit's override: the seam of mux_shared.constant ("mux_rex.lane_runner.START_READY_S"
    in LOOMATIC_TEST_CONSTANTS while its marker, LOOMATIC_TEST_HOME, is set), read by hand like state_dir."""
    raw = os.environ.get("LOOMATIC_TEST_CONSTANTS")
    if not raw or not os.environ.get("LOOMATIC_TEST_HOME"):
        return START_READY_S
    return float(json.loads(raw).get("mux_rex.lane_runner.START_READY_S", START_READY_S))


def record_path(name: str) -> Path:
    return lane_file(name, "lane.json")


def own_record(name: str, generation: str, block: str | None) -> bool:
    """The lane's start record names this generation and this block."""
    for path in (record_path(name),):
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
        path = lane_file(name, "log")
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("a") as handle:
            handle.write(f"{time.strftime('%Y-%m-%d %H:%M:%S')} {message}\n")
    except OSError:
        pass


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


def missing_marker(name: str) -> str | None:
    """Why the runner starts nothing for lane `name` (logged), or None: the lane's marker (LOOMATIC_LANE) is missing
    from its environment, a start that lost it or one from a coordinator older than the rename (the former
    DOTFILES_LANE* only). The runner only ever starts a lane."""
    if os.environ.get("LOOMATIC_LANE"):
        return None
    log(name, "nothing started: no lane marker (LOOMATIC_LANE) in the environment")
    return "no lane marker (LOOMATIC_LANE) in the runner's environment"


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
    deadline = time.monotonic() + start_ready_s()
    while not own_record(name, generation, block):
        if time.monotonic() >= deadline:
            print(f"lane {name}: no start record of this lane (generation {generation}) appeared; nothing started",
                  file=sys.stderr)
            return 1
        time.sleep(POLL_S)
    if problem := missing_marker(name):
        print(f"lane {name}: {problem}; nothing started: start the lane again from a synced coordinator",
              file=sys.stderr)
        return 1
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
