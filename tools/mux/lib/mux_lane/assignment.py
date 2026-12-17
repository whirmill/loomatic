"""What a coordinator hands a lane: briefs, files, capabilities; reading its screen."""
from __future__ import annotations

import argparse
import contextlib
import itertools
import os
import re
import subprocess
import sys
import time
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from . import assignments, ctx
from .api import screen_text
from .assignments import Instance, reserved_dir
from .backend import current
from .config import LANE_NAME, PUT_MAX, PUT_NAME
from .errors import LaneError
from .state import (
    lane_dir, put_local, state_path, update_record, use_lane_record,
)
from .texts import COORDINATOR_RULE, STANDING_RULES, tool_words


def read_lane(lane: str, lines: int | None) -> int:
    """`lane read`: the lane's recent screen (a lane on another machine: forwarded there, cli)."""
    use_lane_record(lane)
    text, error = screen_text(lane, lines)
    if text is None:
        raise LaneError(f"cannot read lane {lane} ({error}): {ctx.TOOL} status shows whether its pane is gone")
    sys.stdout.write(text if text.endswith("\n") or not text else text + "\n")
    return 0


def put_data(lane: str, name: str, data: bytes) -> tuple[str, bool]:
    """Write `data` into the lane's directory here: (its path, whether it replaced one)."""
    target, replaced = put_local(lane, name, data)
    return str(target), replaced


def new_result_file(lane: str) -> Path:
    """A new task's result file in the lane's directory (here, where the lane runs): result-<time>-<seq>.md, its name
    reserved with O_EXCL under the lane's .meta/reserved (assignments.reserved_dir), so two allocated in the same
    second (or by two processes) never share it; a name already reserved, or a file already there, is skipped. The
    result file itself is not created: it stays missing until the lane writes it."""
    if not LANE_NAME.fullmatch(lane):
        raise LaneError("a new result file needs the lane's name, not a pane ID")
    directory = lane_dir(lane)
    reserved = reserved_dir(lane)
    reserved.mkdir(parents=True, exist_ok=True)
    stamp = time.strftime('%Y%m%d-%H%M%S')
    for seq in itertools.count(1):
        path = directory / f"result-{stamp}-{seq}.md"
        if os.path.lexists(path):
            continue
        try:
            os.close(os.open(reserved / path.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC, 0o600))
        except FileExistsError:
            continue
        if not os.path.lexists(path):  # nobody wrote it between the check and the reservation
            return path
    raise AssertionError("unreachable")


@dataclass
class Assigning:
    """One `lane send`'s assignment record (assignments.py), on the target's machine: where it lives, the pane instance
    it is keyed to, the record before this send (`prior`), and whether this send starts a new assignment (`rotating`):
    a new result path (--new-result, --brief, or --until-file naming a path other than the current one) does; plain
    contact (no path) and an addendum (the current path) keep the current one. begin() writes the snapshot before the
    submission; submitted() or restore() after it."""

    target: str
    directory: Path
    where: Instance
    prior: dict | None
    rotating: bool
    snapshot: dict | None = None
    before: dict | None = None

    def begin(self, result_path: Path | None, checkpoints: dict | None = None, sent: float | None = None,
              prior_result: dict | None = None) -> dict:
        """The snapshot, before the submission: a new assignment for `result_path` when rotating (or when the target
        has none yet), else the current one with this send's time (`sent`); `checkpoints`, this send's checkpoint
        baseline; `prior_result`, the result file it names and its digest now."""
        self.before, self.snapshot = assignments.begin(self.directory, self.where, self.target, rotating=self.rotating,
                                                       result_path=str(result_path) if result_path else None,
                                                       checkpoints=checkpoints, sent=sent, prior_result=prior_result)
        return self.snapshot

    def submitted(self, failure: str | None, shown: str | None) -> str:
        """After the submission: a failure before any input (nothing shown: the provider's contract, nothing was sent)
        puts the record before this send back, its send, path and cursors intact; else what the submission showed is
        kept (`unconfirmed`: it may have gone in, never retried; a failure once input may have entered is that too),
        and a new assignment's earlier cursors go. What happened, for the log."""
        if self.snapshot is None:
            return "no snapshot"
        if failure is not None and shown is None:
            kept = assignments.restore(self.directory, self.where, self.before, self.snapshot)
            return "not sent: the prior assignment restored" if kept else "not sent: a later send's record kept"
        assignments.submitted(self.directory, self.where, self.snapshot, shown,
                              rotated=self.snapshot.get("send_id") != (self.before or {}).get("send_id"))
        return f"{shown or 'submitted'}: send {self.snapshot['send_id']}"


def pane_identity(provider: assignments.Identifies, pane: str) -> dict[str, str]:
    """The pane's server and instance for its start record ({"server", "instance"}), which a lane's sends key their
    assignment record with; {} when the provider cannot tell (best effort: a start never fails for it)."""
    try:
        where = assignments.instance_of(provider, pane)
    except (LaneError, OSError, ValueError):
        return {}
    return {"server": where.server, "instance": where.instance} if where is not None else {}


def send_target(target: str, record: Mapping[str, Any] | None) -> tuple[Path, Instance] | None:
    """Where `target`'s assignment record lives, and the pane instance it is keyed to: a lane's (a start record here)
    in its lane directory, keyed to its recorded pane with the server and instance its start recorded (no multiplexer
    call; a record without them, from an older start: asked as a bare pane's, and when the provider no longer knows its
    recorded pane, the pane its agent name finds now: a Herdr pane moved to a new ID); a bare pane's (a pane ID, or an
    agent name, with no start record: a hand-opened pane) under the state directory's .pane, its identity asked on
    each send. None when the pane is gone or no agent has the name (a send is then refused); the provider's error
    (LaneError) when it cannot tell its server or the pane's instance."""
    provider = current()
    pane = (record or {}).get("pane_id")
    if not record:
        pane = provider.named_agent(target) if LANE_NAME.fullmatch(target) else target
    if not isinstance(pane, str) or not pane:
        return None
    server, instance = (record or {}).get("server"), (record or {}).get("instance")
    if isinstance(server, str) and server and isinstance(instance, str) and instance:
        return assignments.lane_meta(target), Instance(provider.name, server, pane, instance)
    where = assignments.instance_of(provider, pane)
    if where is None and record and LANE_NAME.fullmatch(target):
        moved = provider.named_agent(target)  # the submission follows the lane's agent name: so does its record
        if isinstance(moved, str) and moved and moved != pane:
            where = assignments.instance_of(provider, moved)
    if where is None:
        return None
    return (assignments.lane_meta(target) if record else assignments.pane_meta(where)), where


def assigning(target: str, record: Mapping[str, Any] | None, *, brief: Path | None, named: Path | None,
              new_result: bool, found: tuple[Path, Instance] | None = None) -> Assigning | None:
    """This send's assignment record (None when its target has no pane instance: then no record is kept); a LaneError
    from the provider when it cannot tell. `brief`: the --brief result path; `named`: the path --until-file named;
    `found`: send_target's answer when the caller has it already (None: asked here)."""
    found = found or send_target(target, record)
    if found is None:
        return None
    directory, where = found
    prior = assignments.current(directory, where)
    current_path = (prior or {}).get("result_path")
    rotating = new_result or brief is not None or (named is not None and str(named) != current_path)
    return Assigning(target, directory, where, prior, rotating)


def assignment_refusal(plan: Assigning, *, brief: Path | None, named: Path | None) -> str | None:
    """Why this send is refused, judged before anything changes; None when it is not. Against the target's current
    assignment only (with none recorded yet, as one sent before records existed, only a brief whose result file is
    there already is refused: a brief never answers a task sent before): a brief is sent once per assignment (its
    result path the current one: the brief went already), and a new assignment never takes a result path already used
    (a file there already: its content would read as this send's result)."""
    if plan.prior is None:
        return used(brief) if brief is not None and os.path.lexists(brief) else None
    current_path = plan.prior.get("result_path")
    if brief is not None and str(brief) == current_path:
        return (f"--brief: the brief was sent already (send {plan.prior['send_id']}, result {brief}): send an addendum "
                f"without --brief, or `{ctx.TOOL} brief` a new task")
    path = brief if brief is not None else named if plan.rotating else None
    return used(path) if path is not None and os.path.lexists(path) else None


def used(path: Path) -> str:
    """The refusal of a result path already used."""
    return (f"{path} is already used (the file is there: its content would read as this send's result): name a new "
            "file, or send --new-result")


def kickoff(record: dict) -> str:
    """The prompt that hands a lane its brief."""
    who = f"coordinator pane {record['coordinator']}" if record.get("coordinator") else "your coordinator"
    return (f"You are a delegated root for {who}. Read and follow {record['brief']}. Write your whole result to "
            f"{record['brief_result']}; its last line is `RESULT: done` or `RESULT: BLOCKED <reason>`.")


def brief(args: argparse.Namespace) -> int:
    """`lane brief`: the lane's assignment from the task and the standing rules, stored on its machine."""
    record = use_lane_record(args.lane)
    if not record.get("pane_id"):
        raise LaneError(f"{args.lane}: no start record here ({ctx.TOOL} start creates it)")
    try:
        task = args.task.expanduser().read_text(encoding="utf-8-sig").strip()
    except (OSError, UnicodeDecodeError) as error:
        raise LaneError(f"cannot read {args.task}: {error}") from None
    missing = [name for name in ("Objective", "Acceptance")
               if not re.search(rf"^#+\s*{name}\b", task, re.I | re.M)]
    if missing:
        raise LaneError(f"{args.task} has no section headed {' or '.join(missing)} (`## Objective`, `## Acceptance`)")
    cwd, branch = record.get("cwd"), args.branch or record.get("branch")
    if not branch and cwd:
        with contextlib.suppress(OSError, subprocess.SubprocessError):
            branch = subprocess.run(["git", "-C", cwd, "branch", "--show-current"], capture_output=True, text=True,
                                    timeout=10).stdout.strip()
    if args.writes and not branch:
        raise LaneError("a writer's brief names its branch: pass --branch")
    result = args.result or new_result_file(args.lane)
    forge = args.forge or ("commit locally only; no push, issue, PR or merge" if args.writes
                           else "none: no commit, push, issue, PR or merge")
    # A lane started from another machine (forwarded, #220): its coordinator is there.
    remote = bool(record.get("coordinator_machine"))
    fields = [("Coordinator", (f"pane {record['coordinator']}" if record.get("coordinator") else "the pane that prompts you")
               + (", on another machine: reach it only through your result file and checkpoints" if remote else "")),
              ("Machine", record.get("machine_label") if remote else None), ("Working directory", cwd), ("Branch", branch),
              ("Ownership", "writer" if args.writes else "read-only: change nothing but your result file and checkpoints"),
              ("You may write", "; ".join(args.writes or []) or None), ("Forge and Git authority", forge),
              ("Load these skills", ", ".join(args.skill or []) or None),
              ("Checks to run", "; ".join(args.check or []) or None),
              ("Shared or rate-limited services", "; ".join(args.service or []) or None)]
    text = (f"# Assignment: lane {args.lane}\n\n" + "".join(f"- {name}: {value}\n" for name, value in fields if value)
            + f"\n{task}\n\n## Standing rules\n\n" + tool_words(STANDING_RULES).format(result=result) + "\n"
            + (tool_words(COORDINATOR_RULE) + "\n" if record.get("orchestrate") is True else ""))
    path, _ = put_data(args.lane, f"brief-{time.strftime('%Y%m%d-%H%M%S')}.md", text.encode())
    # One locked read-modify-write: a concurrent record change since the record was read above is kept.
    record = update_record(state_path(args.lane, ".lane"), lambda data: data.update(
        brief=path, brief_result=str(result), brief_writer=bool(args.writes)))  # brief_writer: `lane reroute`'s note
    if record is None:
        raise LaneError(f"{args.lane}: its start record is gone (closed meanwhile?); the brief stays at {path}")
    where = f" on {record['machine_label']}" if remote and record.get("machine_label") else ""
    print(f"brief: {path}{where}\nresult: {result}{where}\nprompt: {kickoff(record)}\n"
          f"next: {ctx.TOOL} send {args.lane} --brief --timeout-min <n> (Claude Code: its own run_in_background "
          "command; Pi: lane_wait with brief)")
    return 0


def put(lane: str, source: Path, name: str | None) -> int:
    """`lane put`: copy a file into the lane's directory (from another machine: forwarded here, its bytes in the
    envelope)."""
    if not use_lane_record(lane):
        raise LaneError(f"{lane}: no start record here ({ctx.TOOL} start creates it)")
    try:
        data = source.expanduser().read_bytes()
    except OSError as error:
        raise LaneError(f"cannot read {source}: {error}") from None
    name = name or source.name
    if not PUT_NAME.fullmatch(name):  # as the lane's machine judges it (put_local)
        raise LaneError(f"put: the file name {name!r} must match {PUT_NAME.pattern} (no directories)")
    if len(data) > PUT_MAX:
        raise LaneError(f"put: {len(data)} bytes is above the {PUT_MAX}-byte bound")
    target, replaced = put_data(lane, name, data)
    record = use_lane_record(lane)
    where = f" on {record['machine_label']}" if record.get("coordinator_machine") and record.get("machine_label") else ""
    print(f"{target}{where}" + (" (replaced the earlier copy)" if replaced else ""))
    return 0
