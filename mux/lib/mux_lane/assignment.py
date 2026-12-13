"""What a coordinator hands a lane: briefs, files, capabilities; reading its screen."""
from __future__ import annotations

import argparse
import base64
import contextlib
import json
import re
import subprocess
import sys
import time
from pathlib import Path

from . import ctx
from .api import screen_text
from .backend import LocalPanes
from .config import CAPABILITIES, LANE_NAME, PUT_MAX, PUT_NAME
from .errors import LaneError
from .grants import check_widening
from .ownership import detached_fields, judge
from .remote import remote
from .state import (
    lane_dir, log, put_local, set_machine, set_record_allow, state_path, update_record, use_lane_machine,
)
from .texts import COORDINATOR_RULE, STANDING_RULES, engine, tool_words


def read_lane(lane: str, lines: int | None) -> int:
    """`lane read`: the lane's recent screen, read on the lane's machine."""
    use_lane_machine(lane)
    if ctx.MACHINE:
        answer = remote("read", "--lane", lane, *(["--lines", str(lines)] if lines else []), timeout=60)
        text, error = answer.get("text"), answer.get("error") or (None if "text" in answer else "no answer")
    else:
        text, error = screen_text(lane, lines)
    if text is None:
        where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
        raise LaneError(f"cannot read lane {lane}{where} ({error}): {ctx.TOOL} status shows whether its pane is gone")
    sys.stdout.write(text if text.endswith("\n") or not text else text + "\n")
    return 0


def put_data(lane: str, name: str, data: bytes) -> tuple[str, bool]:
    """Write `data` into the lane's directory on its machine: (path there, whether it replaced one)."""
    if not ctx.MACHINE:
        target, replaced = put_local(lane, name, data)
        return str(target), replaced
    if len(data) > PUT_MAX:
        raise LaneError(f"put: {len(data)} bytes is above the {PUT_MAX}-byte bound")
    answer = remote("put", "--lane", lane, "--data", name, data=base64.b64encode(data).decode(), timeout=120)
    if not answer.get("file"):
        raise LaneError(f"put on {ctx.MACHINE['label']} failed: {answer.get('error') or 'no answer'}")
    return answer["file"], bool(answer.get("replaced"))


def new_result_file(lane: str) -> Path:
    """A result file name for a new task, in the lane's directory on its machine."""
    if not LANE_NAME.fullmatch(lane):
        raise LaneError("a new result file needs the lane's name, not a pane ID")
    if ctx.MACHINE:
        directory = remote("dir", "--lane", lane, timeout=60).get("dir")
        if not directory:
            raise LaneError(f"{engine()} on {ctx.MACHINE['label']} allocated no directory (sync the mux component there)")
    else:
        directory = lane_dir(lane)
        directory.mkdir(parents=True, exist_ok=True)
    return Path(directory) / f"result-{time.strftime('%Y%m%d-%H%M%S')}.md"


def kickoff(record: dict) -> str:
    """The prompt that hands a lane its brief."""
    who = f"coordinator pane {record['coordinator']}" if record.get("coordinator") else "your coordinator"
    return (f"You are a delegated root for {who}. Read and follow {record['brief']}. Write your whole result to "
            f"{record['brief_result']}; its last line is `RESULT: done` or `RESULT: BLOCKED <reason>`.")


def brief(args: argparse.Namespace) -> int:
    """`lane brief`: the lane's assignment from the task and the standing rules, stored on its machine."""
    record = use_lane_machine(args.lane)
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
    if not branch and not ctx.MACHINE and cwd:
        with contextlib.suppress(OSError, subprocess.SubprocessError):
            branch = subprocess.run(["git", "-C", cwd, "branch", "--show-current"], capture_output=True, text=True,
                                    timeout=10).stdout.strip()
    if args.writes and not branch:
        raise LaneError("a writer's brief names its branch: pass --branch")
    # Every input is valid: the ownership guard now, and the record again (a --take-over names the new coordinator).
    if drive := judge("brief", args.lane, take_over_lane=args.take_over, here=getattr(args, "here", None)):
        drive.apply()
        record = use_lane_machine(args.lane)
    result = args.result or new_result_file(args.lane)
    forge = args.forge or ("commit locally only; no push, issue, PR or merge" if args.writes
                           else "none: no commit, push, issue, PR or merge")
    fields = [("Coordinator", (f"pane {record['coordinator']}" if record.get("coordinator") else "the pane that prompts you")
               + (", on another machine: reach it only through your result file and checkpoints" if ctx.MACHINE else "")),
              ("Machine", ctx.MACHINE["label"] if ctx.MACHINE else None), ("Working directory", cwd), ("Branch", branch),
              ("Ownership", "writer" if args.writes else "read-only: change nothing but your result file and checkpoints"),
              ("You may write", "; ".join(args.writes or []) or None), ("Forge and Git authority", forge),
              ("Granted capabilities", ", ".join(record.get("allow") or []) or None),
              ("Load these skills", ", ".join(args.skill or []) or None),
              ("Checks to run", "; ".join(args.check or []) or None),
              ("Shared or rate-limited services", "; ".join(args.service or []) or None)]
    text = (f"# Assignment: lane {args.lane}\n\n" + "".join(f"- {name}: {value}\n" for name, value in fields if value)
            + f"\n{task}\n\n## Standing rules\n\n" + tool_words(STANDING_RULES).format(result=result) + "\n"
            + (tool_words(COORDINATOR_RULE) + "\n" if record.get("orchestrate") is True else ""))
    path, _ = put_data(args.lane, f"brief-{time.strftime('%Y%m%d-%H%M%S')}.md", text.encode())
    # One locked read-modify-write: an `allow` since the record was read above is kept, and one now waits.
    record = update_record(state_path(args.lane, ".lane"), lambda data: data.update(brief=path, brief_result=str(result)))
    if record is None:
        raise LaneError(f"{args.lane}: its start record is gone (closed meanwhile?); the brief stays at {path}")
    where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
    print(f"brief: {path}{where}\nresult: {result}{where}\nprompt: {kickoff(record)}\n"
          f"next: {ctx.TOOL} send {args.lane} --brief --timeout-min <n> (Claude Code: its own run_in_background "
          "command; Pi: lane_wait with that prompt and result_file)")
    return 0


def put(lane: str, source: Path, name: str | None, *, take_over: bool = False, here: LocalPanes | None = None) -> int:
    """`lane put`: copy a local file into the lane's directory on the lane's machine."""
    if not use_lane_machine(lane):
        raise LaneError(f"{lane}: no start record here ({ctx.TOOL} start creates it)")
    try:
        data = source.expanduser().read_bytes()
    except OSError as error:
        raise LaneError(f"cannot read {source}: {error}") from None
    name = name or source.name
    if not PUT_NAME.fullmatch(name):  # as the lane's machine judges it (put_local), before the ownership guard
        raise LaneError(f"put: the file name {name!r} must match {PUT_NAME.pattern} (no directories)")
    if len(data) > PUT_MAX:
        raise LaneError(f"put: {len(data)} bytes is above the {PUT_MAX}-byte bound")
    if drive := judge("put", lane, take_over_lane=take_over, here=here):
        drive.apply()
    target, replaced = put_data(lane, name, data)
    where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
    print(f"{target}{where}" + (" (replaced the earlier copy)" if replaced else ""))
    return 0


def allow(lane: str, changes: list[str], *, take_over: bool = False, here: LocalPanes | None = None) -> int:
    """`lane allow`: change a running lane's capabilities; its guard reads them from the record.

    The ownership guard judges once the changes are valid (a refusal changes nothing) and its verdict (a
    take-over, a warning) is recorded once the change is through: on a remote lane only after its machine took
    it, so an unreachable machine leaves the coordinator as it was."""
    path = state_path(lane, ".lane")
    try:
        record = json.loads(path.read_text())
    except (OSError, ValueError):
        raise LaneError(f"{lane}: no start record here ({ctx.TOOL} start creates it)") from None
    old = [cap for cap in record.get("allow") or [] if cap in CAPABILITIES]
    caps = set(old)
    for change in changes:
        sign, cap = change[:1], change[1:]
        if sign not in ("+", "-") or cap not in CAPABILITIES:
            raise LaneError(f"allow takes +CAP or -CAP, not {change!r} (known: {', '.join(CAPABILITIES)})")
        caps = caps | {cap} if sign == "+" else caps - {cap}
    new = sorted(caps, key=CAPABILITIES.index)
    added = [cap for cap in new if cap not in old]
    fields: dict = {}
    if ctx.SUB is not None and added:
        # A coordinator lane adds only what it may pass on now (its own, within its grant), and its lane's whole new
        # set is judged so (PR #135 review F6): the fields re-stamped (its current grant and expiry) never cover a
        # capability it kept from an earlier, narrowed or expired one. A removal alone only narrows: nothing re-stamped.
        from .scope import check_sub_allow
        fields = check_sub_allow(ctx.SUB, lane, new, cwd=record.get("cwd"), remote=bool(record.get("machine")))
        fields = fields if new else {}
    drive = judge("allow", lane, take_over_lane=take_over, here=here)
    if ctx.SUB is None and drive is not None and drive.new is not None and record.get("parent"):
        # A root taking over a coordinator lane's lane (allow --take-over): it leaves that lane's grant first
        # (ownership.detached_fields: what still holds, nothing resurrected), then takes what the root adds.
        held, detached = detached_fields(record)
        new = [cap for cap in new if cap in held or cap in added]
        fields = detached if not record.get("machine") else {}  # a mirror keeps its own expiry there
    elif ctx.SUB is None:  # a root widens a lane under a grant (a coordinator lane or its lanes) only within it
        check_widening(lane, record, added)
    set_machine(record)
    if ctx.MACHINE:  # the guard there reads the mirror record: change it first, or nothing
        answer = remote("allow", "--lane", lane, "--pane", str(record.get("pane_id")), "--data", json.dumps(new),
                        *(["--marker", json.dumps(fields)] if fields else []), timeout=60)
        if not answer.get("changed"):
            raise LaneError(f"the mirror record of {lane} on {ctx.MACHINE['label']} is missing or names another pane: "
                            "its guard would not see the change; nothing was changed")
    if not set_record_allow(path, record.get("pane_id"), new, fields):
        raise LaneError(f"{lane}: its start record could not be updated")
    log(state_path(lane, ".log"), f"allow {','.join(old) or 'none'} -> {','.join(new) or 'none'}")
    if drive:
        drive.apply()
    print(f"{lane}: capabilities {','.join(old) or 'none'} -> {','.join(new) or 'none'}; its lane authority guard "
          "applies them from its next command (LOOMATIC_LANE_ALLOW in its pane keeps the start value)")
    return 0
