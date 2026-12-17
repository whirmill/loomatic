"""The other machines after a merge: fast-forward and post-merge command."""
from __future__ import annotations

import json
import os
import re
import shlex
import signal
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from typing import Any

from .core import CONFIG, MachineSkip, Repo, Stop, normalize_remote, run
from .machine_list import KIND, SavedMachine, saved_machines
from .packages import Synced

# Each machine's two SSH calls: finding its checkouts, then git-ff-default (a whole run is bounded at 45 s); with
# [post_merge.skip], one more before them reads the machine's record.
# Machines run in parallel, so the step takes at most about LOCATE + FF seconds however many there are.
MACHINE_LOCATE_S = float(os.environ.get("FORGE_TASK_MACHINE_LOCATE_S") or 30)
MACHINE_FF_S = float(os.environ.get("FORGE_TASK_MACHINE_FF_S") or 90)


def ssh(target: str, script: str, timeout: float, shell: str = "zsh -lc",
        errors: str = "strict") -> subprocess.CompletedProcess[str]:
    """script in a login zsh on target (its own PATH), batch mode and bounded; Stop on failure to connect. shell
    "sh -c" runs it in a plain POSIX shell instead (skipped_by_record: a machine may have no zsh); errors is how its
    output decodes from UTF-8 ("replace": a file read there, which need not be UTF-8). The output keeps its bytes'
    line endings (no universal-newline translation), so its length is the remote output's: a CRLF-padded record over
    skipped_by_record's bound never shrinks below it.

    A connection of its own, never a master's session (`ControlMaster=no`, `ControlPath=none`, as the lane engine's
    held streams): the post-merge command lasts minutes, and the two short calls before it run once
    per machine per finish, in parallel across machines, so a shared master would save one handshake at most.
    """
    argv = ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=10",
            "-o", "ServerAliveCountMax=2", "-o", "ControlMaster=no", "-o", "ControlPath=none", target,
            f"{shell} {shlex.quote(script)}"]
    try:
        raw = subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        raise Stop(f"timed out after {timeout:g} s") from None
    except OSError as error:
        raise Stop(f"ssh is not available: {error}") from None
    except ValueError as error:  # an argument subprocess refuses (a NUL in the target or the script)
        raise Stop(f"cannot run ssh: {error}") from None
    result = subprocess.CompletedProcess(argv, raw.returncode, raw.stdout.decode("utf-8", errors),
                                         raw.stderr.decode("utf-8", errors))
    if result.returncode == 255:
        raise Stop(f"unreachable: {' '.join(result.stderr.split())[:200] or 'ssh exit 255'}")
    return result


POST_MERGE_LOG = "~/.cache/forge-task/post-merge-{sha}.log"
# After the [post_merge] timeout: SIGTERM to its process group, then SIGKILL after this grace.
# Generous on purpose: a command that cleans up on SIGTERM (this repository's install removes its
# staging and releases its lock) must not be killed in the middle of that cleanup.
POST_MERGE_GRACE_S = float(os.environ.get("FORGE_TASK_POST_MERGE_GRACE_S") or 60)


# A [post_merge] command exiting with this status (EX_TEMPFAIL) synced what it could and left steps for an
# interactive run (Loomatic's bootstrap: package-manager installs that need sudo): a warning, not a failure.
POST_MERGE_PENDING = 75


def post_merge_state(code: int) -> str:
    if code == 0:
        return "ok"
    if code == POST_MERGE_PENDING:
        return f"pending (exit {code}: steps left for an interactive run, see the log)"
    return f"failed (exit {code})"


def post_merge_summary(code: int, log: str, last: str) -> str:
    return f"post-merge {post_merge_state(code)}: {last.strip()[:200] or 'no output'}; log {log}"


def signal_group(process: subprocess.Popen[bytes], signum: int) -> None:
    try:
        os.killpg(process.pid, signum)
    except ProcessLookupError:
        pass  # the whole group has already exited


def stop_group(process: subprocess.Popen[bytes]) -> str:
    """SIGTERM to the command's process group, SIGKILL after POST_MERGE_GRACE_S; what happened."""
    signal_group(process, signal.SIGTERM)
    try:
        process.wait(timeout=POST_MERGE_GRACE_S)
        return "was stopped (SIGTERM)"
    except subprocess.TimeoutExpired:
        pass
    signal_group(process, signal.SIGKILL)
    try:
        process.wait(timeout=POST_MERGE_GRACE_S)
    except subprocess.TimeoutExpired:
        return f"did not exit {POST_MERGE_GRACE_S:g} s after SIGKILL either (pid {process.pid})"
    return f"was killed (SIGKILL, it ignored SIGTERM for {POST_MERGE_GRACE_S:g} s)"


def post_merge_here(repo: Repo, path: Path, merged: str) -> str:
    """The [post_merge] command in this machine's default checkout, bounded and never fatal."""
    assert repo.post_merge
    command, timeout = repo.post_merge
    log = Path(POST_MERGE_LOG.format(sha=merged[:12])).expanduser()
    try:
        log.parent.mkdir(parents=True, exist_ok=True)
        with log.open("w") as out:
            # [post_merge] is the repository's own command string (.agents/forge.toml), a shell command by
            # design, never input from elsewhere.
            # nosemgrep: subprocess-shell-true
            process = subprocess.Popen(command, shell=True, cwd=path, stdin=subprocess.DEVNULL, stdout=out,
                                       stderr=subprocess.STDOUT, start_new_session=True)
            try:
                code = process.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                return f"PostMerge here: timed out after {timeout:g} s and {stop_group(process)}; log {log}"
        lines = [line for line in log.read_text(errors="replace").splitlines() if line.strip()]
    except OSError as error:
        return f"PostMerge here: skipped ({error})"
    return f"PostMerge here: {post_merge_summary(code, str(log), lines[-1] if lines else '')}"


POST_MERGE_TRANSPORT_S = 30  # includes the bounded checkout probes on the target

# Ship the watchdog itself: the target's installed forge-task may still be the old version.
# The channel-side launcher just waits for one status. The watchdog has no channel fds and runs
# in a separate session, so a disconnect can't interrupt the deadline or the command's cleanup.
# The interpreter a Loomatic bootstrap records for its hooks (harness_config.HOOK_PYTHON), as a shell word.
RECORDED_PYTHON = '"$HOME/.local/lib/loomatic/python3"'

REMOTE_POST_MERGE_LAUNCHER = """
import subprocess, sys
result = subprocess.run([sys.executable, "-I", "-c", *sys.argv[1:]], start_new_session=True,
                        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
sys.stdout.buffer.write(b"\\n" + result.stdout)  # separate from any login shell output
sys.exit(result.returncode)
"""

REMOTE_POST_MERGE = """
import json, os, re, signal, subprocess, sys, time
from pathlib import Path


def process_snapshot():
    try:
        snapshot = subprocess.run(["ps", "-A", "-o", "pid=", "-o", "pgid=", "-o", "state="],
                                  stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=1)
    except (OSError, subprocess.TimeoutExpired):
        return None
    rows = [line.split() for line in snapshot.stdout.splitlines()]
    # Linux primary states and BSD state modifiers (e.g. Ss or Z+).
    if snapshot.returncode != 0 or not all(
            len(row) == 3 and row[0].isdigit() and row[1].isdigit()
            and re.fullmatch(rb"[DIKPRSTUWXZtx?][AELNSsVWXl<>+-]*", row[2]) for row in rows):
        return None
    # An empty or incomplete snapshot that cannot even see this watchdog is not usable.
    own_pid, own_group = str(os.getpid()).encode(), str(os.getpgrp()).encode()
    if not any(pid == own_pid and group == own_group for pid, group, _ in rows):
        return None
    return rows


def group_drained(pgid, deadline):
    # True: no live members; False: still live at deadline; None: observation lost.
    group_id = str(pgid).encode()
    while True:
        # A bounded snapshot gets a full chance even if child.wait used the last of
        # the command budget. An expired polling deadline does not make ps unreliable.
        rows = process_snapshot()
        if rows is None:
            return None
        # Ignore the anchor and exited zombies, which cannot do more work.
        if not any(group == group_id and pid != group_id and not state.startswith(b"Z")
                   for pid, group, state in rows):
            return True
        left = deadline - time.monotonic()
        if left <= 0:
            return False
        time.sleep(min(0.1, left))


def signal_group(pgid, sig):
    try:
        os.killpg(pgid, sig)
    except ProcessLookupError:
        pass


def supervise(path, command, timeout, grace, out):
    # A live or unreaped child reserves its PID, hence this process group's ID, even if
    # the shell exits first. Never poll or wait for the anchor before the last signal.
    signal.signal(signal.SIGCHLD, signal.SIG_DFL)
    anchor = subprocess.Popen([sys.executable, "-I", "-c", "import sys; sys.stdin.buffer.read(1)"],
                              process_group=0, stdin=subprocess.PIPE,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        deadline = time.monotonic() + timeout
        child = subprocess.Popen(["zsh", "-f", "-c", command], cwd=path, process_group=anchor.pid,
                                 stdin=subprocess.DEVNULL, stdout=out, stderr=subprocess.STDOUT)
        try:
            try:
                code = child.wait(timeout=max(0, deadline - time.monotonic()))
            except (OSError, subprocess.TimeoutExpired):
                drained = False
            else:
                drained = group_drained(anchor.pid, deadline)
                if drained is True:
                    return f"exit {code}"
            signal_group(anchor.pid, signal.SIGTERM)
            term_deadline = time.monotonic() + grace
            term = group_drained(anchor.pid, term_deadline) if drained is not None else None
            if term is True:
                return "timeout-term"
            if term is None:
                # If visibility failed, don't spin or skip the SIGTERM grace. We can
                # still signal this pinned group, but cannot confirm it stopped.
                time.sleep(max(0, term_deadline - time.monotonic()))
            signal_group(anchor.pid, signal.SIGKILL)
            killed = group_drained(anchor.pid, time.monotonic() + grace) if term is not None else None
            if killed is None:
                return "observation-lost" if drained is None else "timeout-observation-lost"
            return "timeout-kill" if killed else "timeout-unconfirmed"
        finally:
            child.poll()  # reap if exited, without extending a bounded wait
    finally:
        anchor.stdin.close()
        anchor.kill()
        anchor.wait(timeout=1)


def main():
    sha, paths, command, timeout, grace = json.loads(sys.argv[1])
    if not (re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", sha)
            and isinstance(paths, list)
            and all(isinstance(path, str) and path and chr(0) not in path for path in paths)
            and isinstance(command, str) and command.strip() and chr(0) not in command
            and type(timeout) in (float, int) and 0 < timeout <= 3600
            and type(grace) in (float, int) and 0 < grace <= 3600):
        return "invalid"
    if sys.version_info < (3, 11):
        return "python"
    deadline = time.monotonic() + 10
    for path in paths:
        left = deadline - time.monotonic()
        if left <= 0:
            return "checkout-probe"
        try:
            head = subprocess.run(["git", "-C", path, "rev-parse", "--verify", "HEAD"],
                                  stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=left)
        except (OSError, subprocess.TimeoutExpired):
            return "checkout-probe"
        if head.returncode == 0 and head.stdout.strip() == sha.encode("ascii"):
            break
    else:
        return "no-checkout"
    if process_snapshot() is None:
        return "observation-unavailable"
    log = Path.home() / ".cache/forge-task" / f"post-merge-{sha[:12]}.log"
    try:
        log.parent.mkdir(parents=True, exist_ok=True)
        out = open(log, "wb", opener=lambda path, flags: os.open(path, flags | os.O_APPEND, 0o600))
    except OSError:
        return "log"
    status = "supervisor-error"
    try:
        with out:
            try:
                status = supervise(path, command, timeout, grace, out)
            except (OSError, subprocess.SubprocessError):
                pass
            out.write(f"\\n[forge-task] {status}\\n".encode("ascii"))
    except OSError:  # optional status footer write or close/flush
        return status + " log-warning"
    return status


if __name__ == "__main__":
    try:
        status = main()
    except (ValueError, TypeError):
        status = "invalid"
    except OSError:
        status = "supervisor-error"
    print("forge-task-post-merge", status)
"""


def machine_post_merge(target: str, paths: list[str], merged: str, post_merge: tuple[str, float]) -> str:
    """The [post_merge] command on target, in the first of its checkouts at the merge."""
    command, timeout = post_merge
    grace = POST_MERGE_GRACE_S
    if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", merged) or not (0 < timeout <= 3600 and 0 < grace <= 3600):
        return "post-merge skipped (invalid merge commit, timeout or grace)"
    log = POST_MERGE_LOG.format(sha=merged[:12])
    payload = json.dumps([merged, paths, command, timeout, grace])
    # The Python the target's bootstrap recorded (3.11+, as its hooks and launchers run on) before python3 on its
    # PATH, which on a Mac is often the system 3.9.
    script = (f'py={RECORDED_PYTHON}; [ -x "$py" ] || py=python3; exec "$py" '
              + shlex.join(["-I", "-c", REMOTE_POST_MERGE_LAUNCHER, REMOTE_POST_MERGE, payload]))
    try:
        result = ssh(target, script, timeout + 2 * grace + POST_MERGE_TRANSPORT_S)
    except (Stop, UnicodeError):
        return f"post-merge unconfirmed (SSH failed or timed out; log {log})"
    line = result.stdout.rstrip().rpartition("\n")[2]
    if result.returncode != 0 or not line.startswith("forge-task-post-merge "):
        return f"post-merge unconfirmed (no supervisor status; log {log})"
    status = line.removeprefix("forge-task-post-merge ").removesuffix(" log-warning")
    log_note = f"log {log}"
    if line.endswith(" log-warning"):
        log_note += " (status footer may be incomplete)"
    exits = re.fullmatch(r"exit (-?[0-9]{1,3})", status)
    if exits:
        code = int(exits[1])
        return f"post-merge {post_merge_state(code)}; {log_note}"
    timeouts = {
        "timeout-term": "was stopped (SIGTERM)",
        "timeout-kill": f"was killed (SIGKILL after {grace:g} s of SIGTERM grace)",
        "timeout-unconfirmed": f"was not confirmed stopped {grace:g} s after SIGKILL",
        "timeout-observation-lost": "was not confirmed stopped (process observation lost)",
    }
    if status in timeouts:
        return f"post-merge timed out after {timeout:g} s and {timeouts[status]}; {log_note}"
    skipped = {
        "invalid": "invalid supervisor input", "python": "target needs Python 3.11+",
        "no-checkout": "no checkout there is at the merge", "checkout-probe": "could not verify checkout HEAD",
        "observation-unavailable": "process observation via ps unavailable", "log": "could not open log",
    }.get(status)
    if skipped:
        return f"post-merge skipped ({skipped})"
    unconfirmed = {"observation-lost": "process observation lost", "supervisor-error": "supervisor error"}.get(status)
    if unconfirmed:
        return f"post-merge unconfirmed ({unconfirmed}; {log_note})"
    return f"post-merge unconfirmed (unknown supervisor status; log {log})"


SKIP_KEYS = {"file", "key", "values"}
SKIP_READ_BYTES = 65536  # of the machine's record: enough for a JSON object of a few keys


def parse_skip(post_merge: dict[str, Any]) -> MachineSkip | None:
    """The [post_merge.skip] table of a policy; None when absent."""
    if "skip" not in post_merge:
        return None
    table, where = post_merge["skip"], f"{CONFIG}: [post_merge.skip]"
    if not isinstance(table, dict) or set(table) != SKIP_KEYS:
        keys = ", ".join(sorted(table)) if isinstance(table, dict) else type(table).__name__
        raise Stop(f"{where} needs exactly file, key and values (got {keys})")
    file, key, values = table["file"], table["key"], table["values"]
    if not (isinstance(file, str) and file.startswith("~/") and file[2:].strip("/")
            and ".." not in file.split("/") and not any(c in file for c in "\0\n\r")):
        raise Stop(f"{where}: file must be a path under the home, as ~/PATH (got {file!r})")
    if not (isinstance(key, str) and key):
        raise Stop(f"{where}: key must be the record's key")
    if not (isinstance(values, list) and values and all(isinstance(v, str) and v for v in values)
            and len(set(values)) == len(values)):
        raise Stop(f"{where}: values must be a non-empty list of distinct strings")
    return MachineSkip(file, key, tuple(values))


def skipped_by_record(target: str, skip: MachineSkip) -> str | None:
    """Why target's own record skips it ([post_merge.skip]: its file names key = one of values), or None (no such
    file, larger than SKIP_READ_BYTES, not UTF-8 JSON, not an object, another value). Read with a plain sh, before
    anything needs the machine's zsh or tools, at most one byte past the bound: an oversized or endless file is
    never read whole, and never read as a record."""
    script = f'head -c {SKIP_READ_BYTES + 1} -- "$HOME"/{shlex.quote(skip.file[2:])} 2>/dev/null; true'
    result = ssh(target, script, MACHINE_LOCATE_S, shell="sh -c", errors="replace")
    if len(result.stdout.encode()) > SKIP_READ_BYTES or "\ufffd" in result.stdout:
        return None
    try:
        data = json.loads(result.stdout)
    except (ValueError, RecursionError):  # not JSON, or nested past the parser's depth
        return None
    value = data.get(skip.key) if isinstance(data, dict) else None
    if isinstance(value, str) and value in skip.values:
        return f"skipped ({skip.file} names {skip.key} {value})"
    return None


def machine_fast_forward(target: str, origin: str, local_path: Path, merged: str | None = None,
                         post_merge: tuple[str, float] | None = None,
                         skip: MachineSkip | None = None) -> tuple[str, tuple[str, ...]]:
    """git-ff-default on target's checkouts of origin: its lines, or why it was skipped; then the
    [post_merge] command when there is one. With the checkouts it synced: none when it was skipped, or when the
    post-merge command was. With skip ([post_merge.skip]), a machine whose own record names one of its values is
    skipped first, with that reason (no fast-forward, no post-merge command).

    The checkouts are found on that machine, under its own $SOURCES_ROOT/*/* (env.zsh
    exports it in the login zsh; ~/Sources when unset) and at this checkout's path when
    that exists there, by normalized origin; paths are never mapped.
    """
    if skip and (reason := skipped_by_record(target, skip)):
        return reason, ()
    found = ssh(target, "root=${SOURCES_ROOT:-$HOME/Sources}; print -r -- \"#root\"$'\\t'\"${root/#$HOME/~}\"; "
                        f"for d in $root/*/*(N/) {shlex.quote(str(local_path))}; do "
                        "[[ -d $d/.git ]] && print -r -- \"$d\"$'\\t'\"$(git -C \"$d\" config --get remote.origin.url)\"; "
                        "done; true", MACHINE_LOCATE_S)
    paths: list[str] = []
    root = "~/Sources"
    for line in found.stdout.splitlines():
        path, _, url = line.partition("\t")
        if path == "#root":
            root = url or root
        elif path and path not in paths and normalize_remote(url) == origin:
            paths.append(path)
    if not paths:
        return f"skipped (no checkout of {origin} under {root} or at {local_path})", ()
    result = ssh(target, "command -v git-ff-default >/dev/null || { print -r -- 'git-ff-default not installed'; "
                         "exit 127; }; git-ff-default " + shlex.join(paths), MACHINE_FF_S)
    text = "; ".join(line.strip() for line in result.stdout.splitlines() if line.strip())[:400]
    if result.returncode == 127 and "not installed" in result.stdout:
        return "skipped (git-ff-default not installed there)", ()
    if result.returncode != 0:
        detail = text or " ".join(result.stderr.split())[-200:] or "no output"
        return f"skipped (git-ff-default exit {result.returncode}: {detail})", ()
    text = text or "git-ff-default printed nothing"
    if post_merge and merged:
        ran = machine_post_merge(target, paths, merged, post_merge)
        text += "; " + ran
        if ran.startswith("post-merge skipped"):
            return text, ()
    return text, tuple(paths)


def fast_forward_machines(repo: Repo, path: Path, merged: str | None = None) -> list[str]:
    """sync_machines' lines."""
    return sync_machines(repo, path, merged)[0]


def sync_machines(repo: Repo, path: Path, merged: str | None = None) -> tuple[list[str], list[Synced]]:
    """The same repository's checkouts on each enabled saved machine (Rex hosts and Herdr machines, this
    machine's backend first; machine_list), read afresh every run: the `Machine` lines and each machine's outcome
    (the checkouts it synced, or why it was skipped).

    No saved machine: nothing to report. Never fatal; machines run in parallel.
    """
    listing = saved_machines()
    if not listing.machines:
        return [f"Machines skipped ({error})" for error in listing.errors.values()], []
    lines = [f"Machines  {KIND[source]}s not listed ({error})" for source, error in listing.errors.items()]
    raw = run("git", "config", "--get", f"remote.{repo.remote}.url", cwd=path, check=False).stdout.strip()
    origin = normalize_remote(raw)

    def one(machine: SavedMachine) -> tuple[str, tuple[str, ...]]:
        if not machine.enabled:
            return f"skipped (disabled in {'Rex' if machine.source == 'rex' else 'Herdr'})", ()
        if machine.skipped or not machine.target:
            return f"skipped ({machine.skipped})", ()
        if not origin:
            return f"skipped ({repo.remote} is not a network remote, so no checkout there can be matched)", ()
        try:
            return machine_fast_forward(machine.target, origin, path, merged, repo.post_merge, repo.machine_skip)
        except Stop as error:
            return f"skipped ({error})", ()

    with ThreadPoolExecutor(max_workers=min(8, len(listing.machines))) as pool:
        results = list(pool.map(one, listing.machines))
    return (lines + [f"Machine  {machine.name}: {line}" for machine, (line, _) in zip(listing.machines, results)],
            [Synced(machine.name, checkouts, None if checkouts else skip_reason(line))
             for machine, (line, checkouts) in zip(listing.machines, results)])


def skip_reason(line: str) -> str:
    """Why a machine's line skipped it: the loop's reason, or the post-merge command's."""
    if line.startswith("skipped (") and line.endswith(")"):
        return line[len("skipped ("):-1]
    ran = line.rpartition("; post-merge skipped (")[2]
    return f"the post-merge command was skipped: {ran[:-1]}" if ran != line else line
