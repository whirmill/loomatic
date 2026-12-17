"""`lane reroute`: restart a lane that failed on its route's quota or credit limit on its role's next route (#221).

Nothing does it by itself: a failed wait or watch names this one command (quota.recovery), and the coordinator runs
it. It needs the lane's last outcome to be a recorded quota or credit failure (its assignment record's `failure` with
its `quota`, which a wait or watch writes), or an explicit --reason, and an entry after the failed one that no
unexpired quota marker names (all checked before anything is closed). It never moves a running lane: a working one is
refused, and the close refuses any lane it would have to stop. Then it closes the lane (a FAILED lane is settled: no
--force), starts the same name with the same --role, --cwd, worktree branch and machine, its role's chain walked
from the entry after the failed one (or --route N, that entry as it is), its brief kept in the new record (there, for
a forwarded lane), and resends its existing brief (`send --brief`: the brief's kickoff with the restart note the new
record keeps, `brief_note`), telling a writer lane that the previous lane stopped on its quota and to run `git status`
first; the brief's result file must not be there yet (a local lane's is checked before anything is closed). The send arms no wait: its output names the wait to arm. A restart stopped
on a startup dialog or sign-in (exit 3) runs: its error names the kickoff to send once that is handled.
"""
from __future__ import annotations

import argparse
import json
import os
import shlex

from . import ctx, delivery
from .config import CLOSE_WAIT_MIN
from .errors import LaneError
from .results import route_of
from .state import start_record

def quota_failure(lane: str, remote: dict | None = None) -> dict | None:
    """The lane's last outcome when it is a recorded quota or credit failure (quota.on_failure's `quota` with its
    line); None otherwise (none, or a later send, result or other outcome). The lane's assignment record keeps it in
    `failure` (a wait or watch writes it once its caller has the outcome; every send and any later outcome clear it),
    on the lane's machine: here, or for a lane on another machine (`remote`, its pointer) there, read through its
    `status --json` row. A lane with no record has none."""
    if remote is not None:
        failure = remote_failure(lane, remote)
    else:
        found = delivery.view(lane, delivery.assignments.DEFAULT_CALLER)
        failure = (found.record or {}).get("failure") if found.assigned else None
    return failure if isinstance(failure, dict) and isinstance(failure.get("quota"), dict) else None


def remote_failure(lane: str, pointer: dict) -> object:
    """The `failure` of a lane on another machine: its row of one `status --json --all` there (the instance the
    pointer binds); None when that machine does not answer or lists no such lane."""
    from .forwarding import SHORT_S, Command, call, expected, target_of

    command = Command(["status", "--json", "--all"], lanes=[lane], expect={lane: expected(pointer)})
    try:
        answer = call(target_of(pointer), command, timeout=SHORT_S, relay=False)
        rows = json.loads(answer.stdout or "[]")
    except (LaneError, ValueError):
        return None
    for row in rows if isinstance(rows, list) else []:
        if isinstance(row, dict) and row.get("lane") == lane and row.get("pane_id") == pointer.get("pane_id"):
            return row.get("failure")
    return None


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


def earlier_whys(record: dict) -> list[str]:
    """Why the lane's own start skipped each entry before the one it ran on (its record's `route`), in order."""
    taken = route_of(record)
    skipped = taken.get("skipped") if taken is not None else None
    return [str(item.get("reason") or "") for item in skipped if isinstance(item, dict)] if isinstance(
        skipped, list) else []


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
    failure = quota_failure(name, remote)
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
    start_args.walk_earlier = earlier_whys(record)
    planned = plan(start_args)  # refused before anything is closed: no route after it, a bad table or --route
    if planned is not None and planned.mode == "auto":  # every entry left marked: refused before the close too
        from . import quota
        from .starting import marker_text
        left = [(route, quota.active(route.kind, route.model)) for route in planned.routes[planned.first:]]
        if left and all(marker for _, marker in left):
            raise LaneError(f"{name}: every route of role {role} after route {index} has a quota marker: "
                            + "; ".join(f"{route.shown()} ({marker_text(marker)})" for route, marker in left)
                            + f"; nothing was done ({ctx.TOOL} reroute {name} once one clears, or --route N starts a "
                            "marked entry anyway)")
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
    brief, result = record.get("brief"), record.get("brief_result")
    has_brief = isinstance(brief, str) and bool(brief) and isinstance(result, str) and bool(result)
    writes = writer(record)
    # The restart's kickoff is its brief's (`send --brief`, on the new record), with the restart note added.
    fields = ({"brief": brief, "brief_result": result, "brief_writer": writes,
               "brief_note": restart_note(name, why, writes)} if has_brief else {})
    if has_brief and remote is None and os.path.lexists(str(result)):
        # A brief's result path is never reused (assignment.assignment_refusal): a wait could not tell its content from
        # the restart's result. Judged here before anything is closed; a lane on another machine is judged there.
        raise LaneError(f"{name}: its brief's result file {result} is there already (the stopped lane wrote it), so "
                        f"the restart could not wait on it: read it ({ctx.TOOL} result {name}), move it aside, then "
                        f"reroute again, or close the lane and `{ctx.TOOL} brief` a new task; nothing was done")
    # The new record keeps its brief (forwarded: in the start envelope, for the record there): `send --brief` and a
    # later reroute find it, even when the start stops on a dialog (exit 3).
    start_args.keep_brief = fields or None
    from .closing import close
    backend = ctx.BACKEND
    try:
        if close(argparse.Namespace(names=[name], wait=False, force=False, timeout_min=CLOSE_WAIT_MIN,
                                    cascade=False)):
            raise LaneError(f"{name} was not closed (above): nothing was restarted")
    finally:
        ctx.BACKEND = backend  # the close used the old record's backend; the start takes the launcher's
    try:
        code = start_main(start_args, parser)
    except LaneError as error:
        new = (start_record(name) if remote is None else pointer(name)) if error.code == 3 else None
        if new:  # it runs on the new route, stopped on a startup dialog or sign-in before any prompt: no new start
            if fields:
                then = (f"then resend its brief with the restart note: "
                        f"{shlex.join([ctx.TOOL, 'send', name, '--brief'])}")
            else:
                then = f"then send its prompt again yourself ({ctx.TOOL} send {name} <its prompt>)"
            raise LaneError(f"{name} was closed and restarted on its role's next route, but stopped before any "
                            f"prompt: {error}. Handle that first, {then}", 3) from None
        raise LaneError(f"{name} was closed, but its restart failed: {error}. Its worktree is kept; start it again "
                        f"yourself ({shlex.join([ctx.TOOL, *argv])})", error.code) from None
    if code:
        return code
    if not fields:
        print(f"{name} restarted; it had no brief from {ctx.TOOL} brief: send its prompt again yourself "
              f"({ctx.TOOL} send {name} <its prompt>)", flush=True)
        return 0
    if remote is not None:  # its record there has the brief (the envelope); the pointer keeps it too, should that lane
        from .forwarding import keep_brief  # predate it
        keep_brief(name, fields)
    sent = send_or_wait(parser.parse_args(["send", name, "--brief", "--no-wait"]), parser)
    if sent == 0:
        print(f"next: arm a wait on it: {ctx.TOOL} wait {name} (Claude Code: its own run_in_background command)",
              flush=True)
    return sent
