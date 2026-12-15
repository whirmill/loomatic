"""Saved machines and `lane remote` calls over SSH."""
from __future__ import annotations

import json
import os
import shlex
import subprocess

import herdr_shared
import mux_shared

from . import ctx
from .backend import chosen_name
from .config import REMOTE_CALL_S, REMOTE_PROTOCOL
from .ctx import CURRENT, stopped_with
from .errors import LaneError, Unreachable
from .texts import engine


# The ops held open for a whole wait: `watch` (a remote lane's wait) and `lanes` (a coordinator's
# `watch` on that machine's lanes). They never share the master connection of the short ops.
HELD_OPS = frozenset({"watch", "lanes"})


def machine(label: str) -> dict:
    """A saved Herdr machine's label and SSH target."""
    try:
        return herdr_shared.saved_machine(label)
    except herdr_shared.HerdrError as error:
        raise LaneError(str(error)) from None


def close_capabilities(version: dict | None = None) -> tuple[bool, bool]:
    """Probe the peer's remote protocol version before using guarded close or its explicit-session form.

    `version`: an answer that already carries the version fields (a current peer's preflight), instead of
    a `version` call of its own."""
    if version is None or "protocol" not in version:
        version = remote("version", timeout=60)
    guarded = version.get("guarded_close", False)
    session_route = version.get("guarded_close_session", False)
    if (version.get("protocol") != REMOTE_PROTOCOL or not isinstance(guarded, bool)
            or not isinstance(session_route, bool) or (session_route and not guarded)):
        raise LaneError("peer did not confirm its close capabilities")
    return guarded, session_route


def remote(op: str, *args: str, timeout: float = REMOTE_CALL_S, data: str | None = None,
           machine: dict | None = None) -> dict:
    """`lane remote <op>` on the lane's machine, over one SSH session; its JSON answer.

    The SSH call is mux_shared.ssh_argv (a login shell, for the machine's own PATH). A held stream
    (HELD_OPS: it lasts as long as its wait) gets an SSH connection of its own; every other op shares the
    machine's master connection. Its stdin stays open: when this side goes away (a replaced
    wait), the remote end sees EOF and stops instead of running to its timeout. Every op is bounded (`timeout` s): a hung remote process is a LaneError, never an endless wait. `data`, when
    given, is written to its stdin instead (`put`), which then closes. `machine` names the lane
    machine instead of ctx.MACHINE (a watch's thread per machine). `--backend` names the lane's multiplexer (its
    record's, else the launcher's): the launcher's backend there, where a lane's own record still wins; with none
    known it is left out, and there only the ops keyed by a lane record run.
    """
    target, label = (machine or ctx.MACHINE)["target"], (machine or ctx.MACHINE)["label"]
    # LANE_REMOTE_TOOL: the command words that run the lane engine there, for a checkout under test on the lane's
    # machine (`env XDG_STATE_HOME=... /tmp/x/bin/lane`); default its installed `lane`.
    tool = shlex.split(mux_shared.lane_env("REMOTE_TOOL") or "lane")
    backend = chosen_name()
    command = [*tool, "remote", op, "--protocol", str(REMOTE_PROTOCOL), *(["--backend", backend] if backend else []),
               *args]
    argv = mux_shared.ssh_argv(target, command, held=op in HELD_OPS)
    # A pipe whose write end only this process holds: never written, closed when it exits.
    keep_read, keep_write = os.pipe() if data is None else (None, None)
    try:
        with subprocess.Popen(argv, stdin=keep_read if data is None else subprocess.PIPE, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True) as call:
            if keep_read is not None:
                os.close(keep_read)
                keep_read = None
            CURRENT.append(call)
            try:
                stdout, stderr = call.communicate(input=data, timeout=timeout)
            except subprocess.TimeoutExpired:
                call.kill()
                call.wait()
                raise LaneError(f"{ctx.TOOL} remote {op} on {label} did not answer within {timeout:g} s") from None
            finally:
                CURRENT.remove(call)
    except OSError as error:
        raise LaneError(f"ssh to {label} failed: {error}") from None
    finally:
        for fd in (keep_read, keep_write):
            if fd is not None:
                os.close(fd)
    stopped_with(call)
    detail = " ".join(stderr.split())[-300:]
    if call.returncode == 255:
        raise Unreachable(f"{label} ({target}) is not reachable over SSH: {detail}")
    if mux_shared.zsh_missing(argv, call.returncode):
        raise LaneError(f"{ctx.TOOL} remote {op}: {mux_shared.zsh_missing_message(label, target)}; nothing was done "
                        "there")
    lines = [line for line in stdout.splitlines() if line.strip()]
    try:
        answer = json.loads(lines[-1]) if lines else None
    except ValueError:
        answer = None
    if not isinstance(answer, dict):
        raise LaneError(f"{ctx.TOOL} remote {op} on {label} failed (exit {call.returncode}): "
                        f"{detail or 'no answer'}; is the mux component installed there?")
    if answer.get("error") == "protocol":
        theirs = answer.get("protocol")
        where = ("this machine" if isinstance(theirs, int) and theirs > REMOTE_PROTOCOL else label)
        raise LaneError(f"{engine()} on {label} speaks protocol {theirs}, this one {REMOTE_PROTOCOL}: sync the "
                        f"mux component on {where} (installer/sync.py install --yes --skip-dependency-install there); "
                        "nothing was done there")
    return answer
