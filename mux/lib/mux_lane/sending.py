"""`lane send` and `wait`: submit a prompt, then wait on the lane here or in a detached process.

The command line (cli.py) imports this module when it dispatches send or wait. Everything the wait and its
stop handler use is imported here, at module level, before any wait loop runs or a handler is installed: a
long-lived wait never loads a module after a sync swapped the files.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import shlex
import signal
import sys
import time
from pathlib import Path

from . import acks, ctx, ledger
from .api import lane_agent, mux_label, submit
from .assignment import kickoff, new_result_file
from .backend import current
# Both backends now: backend.named() imports one on its first use, which must not fall inside a wait loop.
from . import backend_herdr, backend_rex  # noqa: F401
from .checkpoints import checkpoint_spec
from .config import (
    ASYNC_REFUSAL, CHECKPOINT_EXIT, LANE_NAME, NOT_ARMED_EXIT, REMOTE_SEEN_TIMEOUT_S, REPLACED_EXIT,
    STOPPED_FLUSH_TIMEOUT_S,
)
from .ctx import CURRENT
from .errors import LaneError, StateLockBusy
from .ownership import judge
from .processes import async_list, detach, own_group, replace_running, running_wait, stopped_message, wake
from .remote import remote
from .results import result_line
from .state import (
    digest, lane_record, lock_timeout, log, mark_seen, notify, rearm_command, recorded_result_file, records_locked,
    remember_result_file, sent_marker, set_machine, start_record, state_path, write_json,
)
from .waiting import wait_message

STOP_SIGNALS = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)


def record_submitted(lane: str, seq: int, submitted: str) -> None:
    """Keep what the submission showed in this send's marker (`submitted`: working, blocked, exited or
    unconfirmed), which a later wait reads to skip the pre-wait for work. Best effort: a busy
    lock or a newer send leaves the marker as it is, and that wait keeps the pre-wait."""
    with contextlib.suppress(StateLockBusy, OSError), records_locked(timeout=lock_timeout()):
        marker = sent_marker(lane)
        if marker.get("send") == seq:
            marker["submitted"] = submitted
            write_json(state_path(lane, ".sent"), marker)


def checkpoint_flags(args: argparse.Namespace) -> str:
    """The checkpoint options of this send or wait, as its re-arm command repeats them."""
    if args.no_checkpoints:
        return " --no-checkpoints"
    if not args.checkpoint_file:
        return ""
    return f" --checkpoint-file {args.checkpoint_file}" + (
        f" --checkpoint-pattern {shlex.quote(args.checkpoint_pattern)}" if args.checkpoint_pattern else "")


def send_or_wait(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """Submit a prompt (send), then wait on the lane here or in a detached process."""
    if args.timeout_min <= 0:
        parser.error("--timeout-min must be positive")
    if args.command == "send":
        if [args.text is not None, args.text_file is not None, args.brief].count(True) != 1:
            parser.error("send takes the text, --file PATH or --brief, exactly one of them")
        if args.brief:
            if args.new_result or args.until_file:
                parser.error("--brief waits on the brief's result file: it excludes --new-result and --until-file")
            record = lane_record(args.lane)
            if not record.get("brief") or not record.get("brief_result"):
                parser.error(f"--brief: no brief for {args.lane} ({ctx.TOOL} brief writes it)")
            args.text, args.until_file = kickoff(record), Path(record["brief_result"])
        if args.text_file is not None:
            try:
                args.text = args.text_file.expanduser().read_text(encoding="utf-8-sig").rstrip()
            except (OSError, UnicodeDecodeError) as error:
                parser.error(f"--file {args.text_file}: {error}")
            if not args.text.strip():
                parser.error(f"--file {args.text_file} is empty: nothing to send")
    no_wait = args.command == "send" and args.no_wait
    if no_wait and (args.close_on_done or args.foreground or args.thread):
        parser.error("--no-wait arms no wait: it excludes --close-on-done, --foreground and --thread")
    if args.command == "send" and args.new_result and args.until_file:
        parser.error("--new-result allocates the result file: it excludes --until-file")
    if not no_wait and not args.foreground and not args.thread:
        args.thread = os.environ.get("CODEX_THREAD_ID")
        # Claude Code wakes on a background command's exit: the foreground wait is its only mode.
        args.foreground = not args.thread and bool(os.environ.get("CLAUDE_CODE_SESSION_ID"))
    if not no_wait and not args.foreground and not args.thread:
        parser.error("no Codex thread: run it from a Codex shell command or pass --thread; "
                     "Claude Code (CLAUDE_CODE_SESSION_ID), Pi (the lane_wait tool) and Antigravity wait with --foreground")
    if args.foreground and async_list():
        refused = f"{ctx.TOOL} {args.command} {args.lane}: {ASYNC_REFUSAL}"
        print(refused, file=sys.stderr)
        # The job's stderr is often lost with it: say it where the coordinator and the user look too.
        log(state_path(args.lane, ".log"), f"refused {args.command}: run as `... &` in a compound shell command")
        notify(f"{ctx.TOOL} {args.command} {args.lane} refused", "It ran as `... &` inside a compound shell command; "
               "nothing was sent. Run one command per lane (or send --no-wait).")
        return 1
    if args.command == "wait" and LANE_NAME.fullmatch(args.lane):
        # Before any multiplexer call or replaced wait: a result printed and not acknowledged.
        # The file this wait names is the one judged; the re-arm keeps its checkpoint flags.
        named = {args.lane: args.until_file.expanduser()} if args.until_file else None
        refused = acks.refusal([args.lane], "wait", lambda active: (
            f"{ctx.TOOL} wait {args.lane}" + (f" --until-file {args.until_file}" if args.until_file else "")
            + checkpoint_flags(args)), started=False, files=named)
        if refused is not None:
            print(refused, flush=True)
            log(state_path(args.lane, ".log"), f"wait not armed: {refused.splitlines()[0][:300]}")
            return NOT_ARMED_EXIT
    snapshot = start_record(args.lane)
    set_machine(snapshot or {})
    pid_path = state_path(args.lane, ".pid")
    running = running_wait(pid_path, args.lane)

    # Every argument is judged before the ownership guard and before anything changes (a refused or invalid
    # send changes no record, allocates nothing and sends nothing).
    note = ""
    if args.command == "send" and args.new_result and not LANE_NAME.fullmatch(args.lane):
        parser.error("--new-result needs the lane's name, not a pane ID")
    if args.command == "send" and not args.new_result and not args.until_file and running and running[1]:
        args.until_file = Path(running[1])
        note = f" Kept --until-file {args.until_file} from the wait this send replaced."
    elif args.command == "send" and not args.new_result and not args.until_file and (
            recorded := recorded_result_file(args.lane)):
        # A plain wait would end at the first idle: wait on the file the lane writes.
        args.until_file = recorded
        note = f" Waits on the recorded result file {recorded} (--until-file default)."
    if args.until_file:
        if ctx.MACHINE:  # a path on the lane's machine: `~` expands there
            if not (args.until_file.is_absolute() or str(args.until_file).startswith("~/")):
                parser.error(f"--until-file must be an absolute or ~/ path on {ctx.MACHINE['label']}")
        else:
            args.until_file = args.until_file.expanduser()
            if not args.until_file.is_absolute():
                parser.error("--until-file must be an absolute path: it resolves against your cwd, not the lane's")
    elif args.close_on_done and not (args.command == "send" and args.new_result):
        parser.error("--close-on-done needs --until-file: only a RESULT: done line closes a lane")
    checkpoints: dict | None = None
    if args.no_checkpoints:
        if args.checkpoint_file or args.checkpoint_pattern:
            parser.error("--no-checkpoints excludes --checkpoint-file and --checkpoint-pattern")
        ctx.REARM_EXTRA = checkpoint_flags(args)
    else:
        if args.checkpoint_pattern is not None:
            if not args.checkpoint_file:
                parser.error("--checkpoint-pattern needs --checkpoint-file")
            try:
                re.compile(args.checkpoint_pattern)
            except re.error as error:
                parser.error(f"--checkpoint-pattern: {error}")
        if args.checkpoint_file:
            if ctx.MACHINE:
                if not (args.checkpoint_file.is_absolute() or str(args.checkpoint_file).startswith("~/")):
                    parser.error(f"--checkpoint-file must be an absolute or ~/ path on {ctx.MACHINE['label']}")
            else:
                args.checkpoint_file = args.checkpoint_file.expanduser()
                if not args.checkpoint_file.is_absolute():
                    parser.error("--checkpoint-file must be an absolute path: it resolves against your cwd, not the lane's")
            ctx.REARM_EXTRA = checkpoint_flags(args)
        checkpoints = {"file": str(args.checkpoint_file) if args.checkpoint_file else None,
                       "pattern": args.checkpoint_pattern}
    if args.command == "send":
        try:  # the lane_ownership guard (a LaneError: refused, nothing changed)
            if drive := judge("send", args.lane, take_over_lane=args.take_over, here=getattr(args, "here", None)):
                drive.apply()
                snapshot = start_record(args.lane)
        except LaneError as error:
            print(f"{ctx.TOOL} send: {error}", file=sys.stderr)
            return error.code
        if args.brief:  # from the record as it is now: a --take-over names the new coordinator
            args.text = kickoff(lane_record(args.lane))

    path = state_path(args.lane, ".log")
    path.parent.mkdir(parents=True, exist_ok=True)
    if snapshot and current().restores_identity:
        # Herdr: gives a restarted harness its lane name back (restore_identity). Rex has no names to give back:
        # its send looks once itself.
        lane_agent(args.lane, record=snapshot)
    if args.command == "send" and args.new_result:
        try:
            args.until_file = new_result_file(args.lane)
        except (LaneError, OSError) as error:
            print(f"{mux_label()} lane {args.lane}: no result file allocated ({error}); nothing was sent.", file=sys.stderr)
            return 1
        args.text += (f"\n\nWrite your whole result to {args.until_file}, in English; its last line is "
                      "`RESULT: done` or `RESULT: BLOCKED <reason>`, with nothing after it.")
        note = f" New result file {args.until_file}."
    if args.command == "wait" and args.until_file:
        remember_result_file(args.lane, args.until_file)
    if args.command == "send":
        # A result file counts only once it is rewritten after this send (see --until-file).
        marker: dict[str, object] = {"time": time.time()}
        stale = None
        result_file = args.until_file or recorded_result_file(args.lane)
        if result_file and ctx.MACHINE:
            # The lane's machine judges the file: its clock and its copy of the file.
            try:
                seen = remote("stat", "--file", str(result_file), timeout=60)
            except LaneError as error:
                print(f"{mux_label()} lane {args.lane}: {error}; nothing was sent.", file=None if args.foreground else sys.stderr)
                return 0 if args.foreground else 1
            marker.update(time=seen["now"], file=seen["file"], sha256=seen["sha256"])
            stale = seen.get("final")
        elif result_file:
            marker.update(file=str(result_file), sha256=digest(result_file))
            stale = result_line(result_file, {"time": 0.0})
        if result_file and stale:
            note += (f" {result_file} already ends with {stale[:80]!r} from before this send: only a rewrite "
                     "counts (a new task: send --new-result).")
        try:  # counted before the prompt goes in: every checkpoint after it is new
            spec, off = checkpoint_spec(args.lane, checkpoints, marker, fresh=True)
        except LaneError as error:
            print(f"{mux_label()} lane {args.lane}: {error}; nothing was sent.", file=None if args.foreground else sys.stderr)
            return 0 if args.foreground else 1
        note += off
        if spec:
            marker["checkpoints"] = spec
        by = ledger.coordinator_pane()
        try:
            with records_locked(timeout=lock_timeout()):  # a wait saving its checkpoint baseline keeps this marker
                if args.until_file:
                    remember_result_file(args.lane, args.until_file)
                ledger.acknowledge(args.lane, via="send")  # a new task: the last result was handled
                # The delivery record of this send (ledger): a new one, so nothing is told about it yet.
                seq = ledger.append(args.lane, "send", file=marker.get("file"), sha256=marker.get("sha256"),
                                    stale=bool(stale) or None,
                                    until_file=str(args.until_file) if args.until_file else None,
                                    new_result=args.new_result or None, no_wait=no_wait or None,
                                    machine=ctx.MACHINE["label"] if ctx.MACHINE else None, by=by)
                marker.update(v=ledger.RECORD_VERSION, send=seq, **({"by": by} if by else {}))
                write_json(state_path(args.lane, ".sent"), marker)
        except StateLockBusy:
            print(f"{mux_label()} lane {args.lane}: state lock busy: nothing was sent (not a lane result).",
                  file=sys.stderr)
            return 1
        failure, submitted_note, submitted = submit(args.lane, args.text)
        note += submitted_note
        if submitted:
            record_submitted(args.lane, seq, submitted)
        log(path, f"sent to {args.lane}" + (f": {failure}" if failure else note))
        if failure:
            ledger.append(args.lane, "send-failed", send=seq, failure=failure, by=by, best_effort=True)
            if args.foreground:
                print(failure)
            else:
                print(failure, file=sys.stderr)
            return 0 if args.foreground else 1
        if no_wait:
            if running and running[1] and args.until_file and running[1] != str(args.until_file):
                after = (f" The armed wait (pid {running[0]}) watches {running[1]}, not {args.until_file}: re-arm "
                         f"with {rearm_command(args.lane, args.until_file)}.")
            elif running:
                after = f" The armed wait (pid {running[0]}) carries on."
            else:
                after = f" No wait is armed: {ctx.TOOL} wait {args.lane}" + (
                    f" --until-file {args.until_file}" if args.until_file else "") + f", or {ctx.TOOL} watch."
            print(f"{mux_label()} lane {args.lane}: sent (--no-wait).{note}{after}")
            return 0

    by = f"{ctx.TOOL} {args.command}" + (f" --until-file {args.until_file}" if args.until_file else "")
    replaced = replace_running(pid_path, running, by)
    if replaced:
        log(path, f"replaced the earlier wait pid={replaced}")
    def release_pid() -> None:
        with contextlib.suppress(OSError, ValueError):
            if json.loads(pid_path.read_text()).get("pid") == os.getpid():
                pid_path.unlink()

    def stopped(signum: int, _frame: object) -> None:
        if ctx.DELIVERING or ctx.STOPPING:
            return
        ctx.STOPPING = True
        # Claude Code's TaskStop and a session end send SIGTERM to the whole process tree (live check,
        # 2026-11-26): log it and drop the pid file, so nobody counts this wait as armed any more.
        for call in list(CURRENT):
            with contextlib.suppress(OSError):
                call.terminate()
        message = stopped_message(args.lane, pid_path, args.until_file)
        log(path, f"stopped by {signal.Signals(signum).name}: {message}")
        if ctx.TOLD is None:
            ledger.stage()
        replaced_by = re.search(r"replaced by a newer `([^`]*)`", message)
        ledger.note(args.lane, "ended", reason="replaced" if replaced_by else "stopped",
                    replaced_by=replaced_by.group(1) if replaced_by else None,
                    signal=signal.Signals(signum).name, via="wait", pid=os.getpid(), by=ledger.coordinator_pane())
        ledger.flush(False, timeout=STOPPED_FLUSH_TIMEOUT_S, by=f"{ctx.TOOL} {args.command} stopped")
        release_pid()
        if args.foreground:
            with contextlib.suppress(OSError, ValueError):
                print(message, flush=True)
        os._exit(REPLACED_EXIT if f"(exit {REPLACED_EXIT}:" in message else 0)

    if args.foreground:
        own_group()
    elif not args.no_detach and not detach():
        print(f"armed: {ctx.TOOL} {args.command} {args.lane} wakes Codex thread {args.thread} "
              f"within {args.timeout_min:g} min; log {path}.{note}")
        return 0
    ctx.REPLACED_MARKERS = [pid_path.with_suffix(".replaced")]
    old_handlers = {signum: signal.signal(signum, stopped) for signum in STOP_SIGNALS}
    write_json(pid_path, {"pid": os.getpid(), "lane": args.lane,
                          "until_file": str(args.until_file) if args.until_file else None})
    ledger.append(args.lane, "armed", via="wait", pid=os.getpid(), timeout_min=args.timeout_min,
                  until_file=str(args.until_file) if args.until_file else None, by=ledger.coordinator_pane(),
                  best_effort=True)
    ledger.stage()  # what this wait tells is written once its coordinator has it
    log(path, f"armed lane={args.lane} timeout={args.timeout_min:g}min pid={os.getpid()}"
              + ("" if args.foreground else f" thread={args.thread}")
              + (f" until_file={args.until_file}" if args.until_file else "")
              + (" close_on_done" if args.close_on_done else ""))
    message = wait_message(args.lane, args.timeout_min, note, args.until_file, args.close_on_done, checkpoints,
                           snapshot=snapshot)
    log(path, message)
    release_pid()
    seen_pending, ctx.SEEN = list(ctx.SEEN), []
    flush_by = f"{ctx.TOOL} {args.command}"
    ctx.DELIVERING = True
    old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, STOP_SIGNALS)
    try:
        if args.foreground:
            delivered = False
            try:
                print(message, flush=True)
                delivered = True
            except BrokenPipeError:
                delivered = False
            exit_code = CHECKPOINT_EXIT if ctx.CHECKPOINTED else 0
        else:
            delivered = wake(args.lane, args.thread, message, path,
                             ": job notice" if ctx.NOTICE else ": checkpoint" if ctx.CHECKPOINTED else " needs its coordinator")
            exit_code = 0
        if delivered:
            for seen_lane, seen_path, seen_machine in seen_pending:
                if seen_machine is None:
                    mark_seen(seen_lane, seen_path)
        ledger.flush(delivered, by=flush_by)
    finally:
        # Unblock while ctx.DELIVERING is still True so any stop signal queued between print and flush
        # is drained by stopped() as a no-op; restore handlers before clearing ctx.DELIVERING.
        signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        signal.sigpending()
        for signum, prev in old_handlers.items():
            signal.signal(signum, prev)
        ctx.DELIVERING = False
    if delivered:
        for seen_lane, seen_path, seen_machine in seen_pending:
            if seen_machine is not None:
                with contextlib.suppress(LaneError):
                    remote("seen", "--lane", seen_lane, "--file", str(seen_path),
                           timeout=REMOTE_SEEN_TIMEOUT_S, machine=seen_machine)
    return exit_code
