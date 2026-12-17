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
from pathlib import Path

from . import ctx
from .api import screen_text
from .assignments import reserved_dir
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
