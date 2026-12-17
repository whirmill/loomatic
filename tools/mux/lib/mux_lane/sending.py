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
import signal
import sys
import time
from pathlib import Path

from . import acks, ctx, delivery, ledger, usage
from .api import lane_agent, mux_label, submit
from .assignment import assigning, assignment_refusal, kickoff, new_result_file
from .backend import current
# Both backends now: backend.named() imports one on its first use, which must not fall inside a wait loop.
from . import backend_herdr, backend_rex  # noqa: F401
from .checkpoints import checkpoint_spec
from .config import (
    ASYNC_REFUSAL, CHECKPOINT_EXIT, LANE_NAME, NOT_ARMED_EXIT, REPLACED_EXIT,
    STOPPED_FLUSH_TIMEOUT_S,
)
from .ctx import CURRENT
from .errors import LaneError, StateLockBusy
from .forwarding import checked_lane, forward_wait, last_error
from .forwarding import send as forward_send
from .processes import (
    NOTIFIED, QUEUED, async_list, detach, own_group, replace_running, replaced_marker, running_wait, stopped_message,
    wake,
)
from .results import result_line
from .state import (
    digest, lane_record, lock_timeout, log, mark_seen, notify, rearm_command, recorded_result_file, records_locked,
    remember_result_file, sent_marker, use_record, start_record, state_path, write_json,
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


def send_or_wait(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """Submit a prompt (send), then wait on the lane here or in a detached process."""
    if args.timeout_min <= 0:
        parser.error("--timeout-min must be positive")
    ctx.DELIVERY, ctx.CHECKPOINTED, ctx.NOTICE = [], False, False  # this wait's own (one process may run several)
    try:  # who reads the outcome: its terminal, else --as NAME, else "default" (its cursor, its armed wait)
        who = delivery.assignments.caller(delivery.caller_env(), as_name=args.as_name)
    except LaneError as error:
        parser.error(str(error))
    # A lane on another machine (its pointer here): the send and the wait run there, in the foreground; the
    # pid, the detach and the Codex wake stay here (forwarding.py).
    remote = None if ctx.FORWARDED is not None or not LANE_NAME.fullmatch(args.lane) else checked_lane(args.lane)
    if args.command == "send":
        if [args.text is not None, args.text_file is not None, args.brief].count(True) != 1:
            parser.error("send takes the text, --file PATH or --brief, exactly one of them")
        if args.brief and remote is not None:
            if args.new_result or args.until_file:
                parser.error("--brief waits on the brief's result file: it excludes --new-result and --until-file")
        elif args.brief:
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
    # The path this send names itself (its assignment record's rules), before any default fills --until-file in.
    own_path = args.until_file if args.command == "send" and not args.brief else None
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
        # The file this wait names is the one judged.
        named = {args.lane: args.until_file.expanduser()} if args.until_file else None
        refused = acks.refusal([args.lane], "wait", lambda active: (
            f"{ctx.TOOL} wait {args.lane}" + (f" --until-file {args.until_file}" if args.until_file else "")),
            started=False, files=named)
        if refused is not None:
            print(refused, flush=True)
            log(state_path(args.lane, ".log"), f"wait not armed: {refused.splitlines()[0][:300]}")
            return NOT_ARMED_EXIT
    if args.until_file and remote is None and not args.until_file.expanduser().is_absolute():
        # Judged before any multiplexer call (a bare target's record key asks the provider below).
        parser.error("--until-file must be an absolute path: it resolves against your cwd, not the lane's")
    snapshot = start_record(args.lane)
    use_record(snapshot or {})
    # This caller's view of the target's assignment record (delivery.py): where its armed wait keeps its pid (one per
    # caller: only the same caller's new wait or send replaces it, exit 5) and, once sent, what the wait judges.
    view = delivery.View(args.lane, who) if remote is not None else delivery.view(args.lane, who, snapshot)
    pid_path = view.pid_path()
    running = running_wait(pid_path, args.lane)

    # Every argument is judged before anything changes (an invalid send changes no record, allocates nothing and
    # sends nothing).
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
        if remote is not None:  # a path on the lane's machine: `~` expands there
            if not (args.until_file.is_absolute() or str(args.until_file).startswith("~/")):
                parser.error(f"--until-file must be an absolute or ~/ path on {remote['machine']}")
        else:
            args.until_file = args.until_file.expanduser()
            if not args.until_file.is_absolute():
                parser.error("--until-file must be an absolute path: it resolves against your cwd, not the lane's")
    elif args.close_on_done and not (args.command == "send" and (args.new_result or (args.brief and remote))):
        parser.error("--close-on-done needs --until-file: only a RESULT: done line closes a lane")
    # The target's assignment record (assignments.py), here on its machine (a lane on another machine: there). Kept
    # only where the provider tells the pane's instance: one it cannot tell sends as before, with no record.
    plan = None
    if args.command == "send" and remote is None:
        brief_path = args.until_file if args.brief else None
        named_path = args.until_file if own_path is not None else None
        try:
            if view.error is not None:  # the provider could not tell the pane's instance (asked once, above)
                raise LaneError(view.error)
            if view.directory is not None and view.where is not None:
                plan = assigning(args.lane, snapshot, brief=brief_path, named=named_path, new_result=args.new_result,
                                 found=(view.directory, view.where))
        except (LaneError, OSError, ValueError) as error:  # the provider's (LaneError), or a state file's
            log(state_path(args.lane, ".log"), f"no assignment record: {error}")
        if plan is not None and (refused := assignment_refusal(plan, brief=brief_path, named=named_path)):
            parser.error(refused)
    # Checkpoints end every wait; only a caller that sets `no_checkpoints` on the namespace (a test: the flag is
    # removed since #138) gets the settle-only wait.
    checkpoints = not getattr(args, "no_checkpoints", False)
    if args.command == "send" and args.brief and remote is None:
        args.text = kickoff(lane_record(args.lane))

    path = state_path(args.lane, ".log")
    path.parent.mkdir(parents=True, exist_ok=True)
    if snapshot and current().restores_identity:
        # Herdr: gives a restarted harness its lane name back (restore_identity). Rex has no names to give back:
        # its send looks once itself.
        lane_agent(args.lane, record=snapshot)
    if args.command == "send" and remote is not None:
        submitted = forward_send(args, remote)
        if submitted.code == 2 and not submitted.refused:
            # Its arguments refused there (argparse: its assignment record's rules), before anything was sent: exit 2,
            # as a local send's; the message reached stderr already (forwarding.call streams it).
            log(path, f"send to {args.lane} refused on {remote['machine']}: {last_error(submitted)}")
            return 2
        if submitted.code != 0:
            failure = (submitted.stdout + submitted.stderr).strip() or f"send on {remote['machine']} failed"
            log(path, f"sent to {args.lane} on {remote['machine']}: {failure[:300]}")
            print(failure, file=None if args.foreground else sys.stderr)
            # A refusal there (a stale pointer: the name is another lane's) sent nothing and arms nothing: exit 1, as
            # a forwarded wait's; a failed submission keeps the local send's exit (0 with --foreground).
            return 1 if submitted.refused or not args.foreground else 0
        log(path, f"sent to {args.lane} on {remote['machine']}")
        if no_wait:
            print(submitted.stdout.rstrip("\n"))
            return 0
        if not args.until_file:  # the result file the send names there (its marker's)
            sent = (((submitted.trailer or {}).get("cursors") or {}).get(args.lane) or {}).get("sent") or {}
            if isinstance(sent.get("file"), str) and sent["file"]:
                args.until_file = Path(sent["file"])
    elif args.command == "send" and args.new_result:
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
    if args.command == "send" and remote is None:
        # A result file counts only once it is rewritten after this send (see --until-file).
        marker: dict[str, object] = {"time": time.time()}
        stale = None
        result_file = args.until_file or recorded_result_file(args.lane)
        if result_file:
            marker.update(file=str(result_file), sha256=digest(result_file))
            stale = result_line(result_file, {"time": 0.0})
        if result_file and stale:
            note += (f" {result_file} already ends with {stale[:80]!r} from before this send: only a rewrite "
                     "counts (a new task: send --new-result).")
        try:  # counted before the prompt goes in: every checkpoint after it is new
            spec = checkpoint_spec(args.lane, marker, fresh=True, watched=checkpoints)
        except LaneError as error:
            print(f"{mux_label()} lane {args.lane}: {error}; nothing was sent.", file=None if args.foreground else sys.stderr)
            return 0 if args.foreground else 1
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
                                    new_result=args.new_result or None, no_wait=no_wait or None, by=by)
                marker.update(v=ledger.RECORD_VERSION, send=seq, **({"by": by} if by else {}))
                write_json(state_path(args.lane, ".sent"), marker)
        except StateLockBusy:
            print(f"{mux_label()} lane {args.lane}: state lock busy: nothing was sent (not a lane result).",
                  file=sys.stderr)
            return 1
        if plan is not None:  # the snapshot, before the prompt goes in
            try:
                plan.begin(args.until_file, spec, float(marker["time"]))
            except (StateLockBusy, OSError) as error:
                log(path, f"no assignment record: {error}")
        failure, submitted_note, submitted = submit(args.lane, args.text)
        note += submitted_note
        if submitted and not failure:  # a failed send arms no wait: its marker stays as the old engine knows it
            record_submitted(args.lane, seq, submitted)
        if plan is not None and plan.snapshot is not None:
            try:
                log(path, f"assignment: {plan.submitted(failure, submitted)}")
            except (StateLockBusy, OSError) as error:
                log(path, f"assignment not updated after the submission: {error}")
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
        ctx.run_at_stop()
        os._exit(REPLACED_EXIT if f"(exit {REPLACED_EXIT}:" in message else 0)

    if args.foreground:
        own_group()
    elif not args.no_detach and not detach():
        print(f"armed: {ctx.TOOL} {args.command} {args.lane} wakes Codex thread {args.thread} "
              f"within {args.timeout_min:g} min; log {path}.{note}")
        return 0
    ctx.REPLACED_MARKERS = [replaced_marker(pid_path)]
    old_handlers = {signum: signal.signal(signum, stopped) for signum in STOP_SIGNALS}
    pid_path.parent.mkdir(parents=True, exist_ok=True)
    write_json(pid_path, {"pid": os.getpid(), "lane": args.lane,
                          "until_file": str(args.until_file) if args.until_file else None})
    ledger.append(args.lane, "armed", via="wait", pid=os.getpid(), timeout_min=args.timeout_min,
                  until_file=str(args.until_file) if args.until_file else None, by=ledger.coordinator_pane(),
                  best_effort=True)
    ledger.stage()  # what this wait tells is written once its coordinator has it
    if remote is None:  # what the wait judges: the record as this send (if any) left it
        view = delivery.reread(view)
        usage.record("arm", target=args.lane, send_id=view.send_id, caller=who, backend=current().name,
                     kind=(snapshot or {}).get("kind"))
    log(path, f"armed lane={args.lane} timeout={args.timeout_min:g}min pid={os.getpid()}"
              + ("" if args.foreground else f" thread={args.thread}")
              + (f" until_file={args.until_file}" if args.until_file else "")
              + (" close_on_done" if args.close_on_done else ""))
    pending = None
    if remote is not None:
        message, forwarded_code, pending = forward_wait(args, remote)
    else:
        message = wait_message(args.lane, args.timeout_min, note, args.until_file, args.close_on_done, checkpoints,
                               snapshot=snapshot, view=view)
    log(path, message)
    release_pid()
    seen_pending, ctx.SEEN = list(ctx.SEEN), []
    flush_by = f"{ctx.TOOL} {args.command}"
    ctx.DELIVERING = True
    old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, STOP_SIGNALS)
    try:
        announced = False
        if args.foreground:
            delivered = False
            try:
                print(message, flush=True)
                delivered = True
            except BrokenPipeError:
                delivered = False
            exit_code = CHECKPOINT_EXIT if ctx.CHECKPOINTED else 0
            if remote is not None and forwarded_code not in (0, CHECKPOINT_EXIT):
                exit_code = forwarded_code
        else:
            woken = wake(args.lane, args.thread, message, path,
                         ": job notice" if ctx.NOTICE else ": checkpoint" if ctx.CHECKPOINTED else " needs its coordinator")
            delivered, announced = woken == QUEUED, woken == NOTIFIED
            exit_code = 0
        if delivered:
            for seen_lane, seen_path, _ in seen_pending:
                mark_seen(seen_lane, seen_path)
        # The record's `delivered` and this caller's cursor, now that it has the outcome (only `announced`: a notice).
        delivery.commit(delivered, announced=announced)
        ledger.flush(delivered, by=flush_by)
        if delivered and pending is not None:  # the target's records of the delivered outcome, here
            pending.take()
    finally:
        # Unblock while ctx.DELIVERING is still True so any stop signal queued between print and flush
        # is drained by stopped() as a no-op; restore handlers before clearing ctx.DELIVERING.
        signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        signal.sigpending()
        for signum, prev in old_handlers.items():
            signal.signal(signum, prev)
        ctx.DELIVERING = False
    return exit_code
