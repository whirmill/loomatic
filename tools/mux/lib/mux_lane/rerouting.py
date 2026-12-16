"""`lane reroute`: restart a lane that failed on its route's quota or credit limit on its role's next route (#221).

Nothing does it by itself: a failed wait or watch names this one command (quota.recovery), and the coordinator runs
it. It needs the lane's last outcome since its start to be a recorded quota or credit failure (a `failed` event with
its `quota`, which a wait or watch writes), or an explicit --reason. It never moves a running lane: a working one is
refused, and the close refuses any lane it would have to stop. Then it closes the lane (a FAILED lane is settled: no
--force), starts the same name with the same --role, --cwd, worktree branch and machine, its role's chain walked
from the entry after the failed one (or --route N, that entry as it is), and resends its existing brief's kickoff,
telling a writer lane that the previous lane stopped on its quota and to run `git status` first. The send arms no
wait: its output names the wait to arm.
"""
from __future__ import annotations

import argparse
import shlex

from . import ctx, ledger
from .assignment import kickoff
from .config import CLOSE_WAIT_MIN
from .errors import LaneError
from .results import route_of
from .state import start_record, state_path, update_record

# The events that are a lane's outcome since its start, or start a new one (a send): the last one is its last outcome.
OUTCOMES = frozenset({"send", "result", "failed", "settled", "quiet", "blocked", "gone"})


def quota_failure(lane: str) -> dict | None:
    """The lane's last outcome since its start when it is a recorded quota or credit failure (a `failed` event
    carrying `quota`, quota.on_failure); None otherwise (none, or a later send, result or other outcome)."""
    rows = [row for row in ledger.since_start(ledger.events(lane)) if row.get("ev") in OUTCOMES]
    last = rows[-1] if rows else None
    return last if last is not None and last.get("ev") == "failed" and isinstance(last.get("quota"), dict) else None


def failed_index(record: dict) -> int:
    """The chain entry (1-based) the lane ran on: its record's `route`, entry 1 without one."""
    taken = route_of(record)
    index = taken.get("index") if taken is not None else None
    return index if type(index) is int and index >= 1 else 1


def writer(record: dict) -> bool:
    """Whether the lane is a writer: its brief said so (`brief_writer`), else, for a brief written before it was
    recorded, it started in its own worktree (--wt-branch)."""
    flag = record.get("brief_writer")
    return flag if isinstance(flag, bool) else bool(record.get("branch"))


def restart_note(name: str, why: str, writes: bool) -> str:
    """What the resent kickoff adds: the previous lane stopped on its quota; a writer runs `git status` first."""
    note = (f" The previous lane {name} stopped on its route's quota or credit limit ({why}) and was closed; you are "
            "its restart on another route of its role.")
    if writes:
        note += (" Its worktree and branch are kept as it left them, possibly mid-change: run `git status` first and "
                 "carry on from what is there.")
    return note


def reroute(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """`lane reroute <lane> [--route N] [--reason TEXT]`: close, restart on the role's next route, resend the brief."""
    from .cli import send_or_wait, start_main
    from .forwarding import checked_lane, pointer
    from .routing import plan
    name = args.lane
    remote = checked_lane(name)  # a lane on another machine: its pointer here
    record = remote or start_record(name)
    if not record:
        raise LaneError(f"{name}: no lane of that name is recorded here (nothing to reroute; {ctx.TOOL} start "
                        "--role starts one)")
    if record.get("coordinator_machine"):
        raise LaneError(f"{name} was started from {record['coordinator_machine']}: its coordinator reroutes it there "
                        f"({ctx.TOOL} reroute {name}); nothing was done")
    role = record.get("role")
    if not isinstance(role, str) or not role:
        raise LaneError(f"{name} was started without --role: no route chain to walk on; close it and start the work "
                        "again yourself; nothing was done")
    failure = quota_failure(name)
    reason = " ".join((args.reason or "").split())
    if failure is None and not reason:
        raise LaneError(f"{name}: its last outcome is no recorded quota or credit failure (a wait or watch records "
                        f"one): never rerouted on a guess; pass --reason TEXT to reroute it anyway; nothing was done")
    if failure is not None:
        spent = failure["quota"]
        why = f"{spent.get('key') or spent.get('error') or 'quota'}: {' '.join(str(failure.get('line') or '').split())}"
    else:
        why = reason
    why = why[:200]
    index = failed_index(record)
    cwd, branch = record.get("cwd"), record.get("branch")
    if not isinstance(cwd, str) or not cwd:
        raise LaneError(f"{name}: its record names no cwd; nothing was done")
    argv = ["start", name, "--role", role, "--cwd", cwd]
    if isinstance(branch, str) and branch:  # the same branch's worktree, kept as the lane left it
        argv += ["--wt-branch", branch]
    if remote is not None:
        argv += ["--machine", str(remote["machine"])]
    if args.route is not None:
        argv += ["--route", str(args.route)]
    start_args = parser.parse_args(argv)
    if args.route is None:
        start_args.walk_from = index  # 0-based: the entry after the failed one
    start_args.walk_why = f"lane reroute: {name} failed on route {index}: {why}"
    plan(start_args)  # refused before anything is closed: no route after it, an unreadable table, a bad --route
    # The start's own refusals, before anything is closed too: who may start lanes and how deep, a remote pause.
    from .api import start_role
    from .starting import depth_refusal
    start_role()
    if refusal := depth_refusal(name, role):
        raise LaneError(refusal)
    if remote is not None:
        from .pausing import start_refusal
        if refusal := start_refusal(None):
            raise LaneError(refusal)
    if remote is None:
        from .api import lane_agent
        from .backend import record_backend, using
        with using(record_backend(record)):
            _, state, _ = lane_agent(name)
        if state == "working":
            raise LaneError(f"{name} is working: {ctx.TOOL} reroute never moves a running lane; nothing was done")
    from .closing import close
    if close(argparse.Namespace(names=[name], wait=False, force=False, timeout_min=CLOSE_WAIT_MIN, cascade=False)):
        raise LaneError(f"{name} was not closed (above): nothing was restarted")
    try:
        code = start_main(start_args, parser)
    except LaneError as error:
        raise LaneError(f"{name} was closed, but its restart failed: {error}. Its worktree is kept; start it again "
                        f"yourself ({shlex.join([ctx.TOOL, *argv])})", error.code) from None
    if code:
        return code
    brief, result = record.get("brief"), record.get("brief_result")
    if not (isinstance(brief, str) and brief and isinstance(result, str) and result):
        print(f"{name} restarted; it had no brief from {ctx.TOOL} brief: send its prompt again yourself "
              f"({ctx.TOOL} send {name} <its prompt>)", flush=True)
        return 0
    writes = writer(record)
    fields = {"brief": brief, "brief_result": result, "brief_writer": writes}
    if remote is None:  # the new record keeps its brief: `send --brief` and a later reroute find it
        update_record(state_path(name, ".lane"), lambda data: data.update(fields))
        new = start_record(name) or {}
    else:
        from .forwarding import keep_brief
        keep_brief(name, fields)
        new = pointer(name) or {}
    text = kickoff({**new, **fields}) + restart_note(name, why, writes)
    sent = send_or_wait(parser.parse_args(["send", name, text, "--until-file", result, "--no-wait"]), parser)
    if sent == 0:
        print(f"next: arm a wait on it: {ctx.TOOL} wait {name} --until-file {shlex.quote(result)} (Claude Code: its "
              "own run_in_background command)", flush=True)
    return sent
