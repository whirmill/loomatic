"""What a coordinator hands a lane: briefs, files, capabilities; reading its screen; its role, its coordinator
(`role`, `handover`) and a running session recorded as a lane (`adopt`).

`lane role`, `lane handover` and `lane adopt`: change a running lane's role, move it to another coordinator, or
record a session already running in a pane as a lane, each explicit, recorded in `lane history` and shown by
`lane status`.

`role` changes the recorded role only (routing metadata; the harness keeps running as it is). A writer or
test-author role is checked against the lane's branch as `start` checks it (starting.same_vendor_branch,
routing's candidate pick): the same vendor, or one that cannot be told, is refused unless --same-vendor-approved,
then printed (SAME VENDOR) and recorded. It never grants or removes coordinator status: a coordinator lane's grant
is bound at its start (api.coordinator_grant), so to or from `coordinator` is refused, naming `start --role
coordinator`.

`handover` moves a lane to another live coordinator pane or block (Rex or Herdr, judged on its own multiplexer) or
under a live coordinator lane (a sub-coordinator, by name): its record's coordinator, parent and depth change, in
one step. A root moving a lane of its own tree (its own, or one of its coordinator lane's) does so directly, as
`close` does (closing.ancestor); any other root goes through the gated lane_ownership guard (ownership.judge). A
coordinator lane moves only its own lanes (scope.check_scope), and only back up to its own coordinator. The
#115 rules hold at the destination: a coordinator lane never goes under another, and a lane under a coordinator
lane holds no capability beyond that lane's own.

`adopt` records a live harness session in a pane the caller names as a root's lane, without restarting it: the
exec-time guard (the lane's shims, its pre-push hook, its LOOMATIC_LANE variables) is set only when `start` runs a
harness and cannot be retrofitted into a running process, so the record says `guard: none`, shown by status and
history.
"""
from __future__ import annotations

import argparse
import base64
import contextlib
import json
import re
import secrets
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import unquote, urlparse

from . import ctx, ledger
from .api import recorded_lane, screen_text
from .backend import LocalPanes, named, pane_backend
from .closing import ancestor
from .config import (
    ACCESS, CANDIDATE_ROLES, CAPABILITIES, LANE_NAME, MAX_DEPTH, ORCHESTRATING_DEPTH, PUT_MAX, PUT_NAME, ROLES, VENDORS,
)
from .errors import LaneError
from .guard_route import ROUTE_KEY, guard_route
from .ownership import Drive, caller_pane, judge, live_owner, moved_pane_lane
from .remote import remote
from .routing import vendor
from .sessions import harness_kind
from .state import (
    identity_fields, lane_dir, lane_records, log, put_local, records_locked, same_identity, set_machine,
    set_record_allow, start_record, state_dir, state_path, update_record, use_lane_machine, write_json,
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
    if ctx.SUB is not None:  # a coordinator lane adds only capabilities of its own
        from .scope import check_sub_allow
        check_sub_allow(ctx.SUB, lane, [cap for cap in new if cap not in old])
    drive = judge("allow", lane, take_over_lane=take_over, here=here)
    set_machine(record)
    if ctx.MACHINE:  # the guard there reads the mirror record: change it first, or nothing
        answer = remote("allow", "--lane", lane, "--pane", str(record.get("pane_id")), "--data", json.dumps(new),
                        timeout=60)
        if not answer.get("changed"):
            raise LaneError(f"the mirror record of {lane} on {ctx.MACHINE['label']} is missing or names another pane: "
                            "its guard would not see the change; nothing was changed")
    if not set_record_allow(path, record.get("pane_id"), new):
        raise LaneError(f"{lane}: its start record could not be updated")
    log(state_path(lane, ".log"), f"allow {','.join(old) or 'none'} -> {','.join(new) or 'none'}")
    if drive:
        drive.apply()
    print(f"{lane}: capabilities {','.join(old) or 'none'} -> {','.join(new) or 'none'}; its lane authority guard "
          "applies them from its next command (LOOMATIC_LANE_ALLOW in its pane keeps the start value)")
    return 0


SAME_VENDOR = "SAME VENDOR, owner-approved (--same-vendor-approved): record the approval in the PR"
NO_GUARD = ("guard: none: the exec-time guard (the lane's shims, its pre-push hook, its LOOMATIC_LANE variables) "
            "is set only when `{tool} start` runs a harness and cannot be retrofitted into a running process; "
            "no capability is enforced in that pane")
IMPLEMENTER = "writer"  # the role a test author's implementer runs as (`start --role writer`)


def lane_snapshot(lane: str) -> dict:
    """The lane's start record here, or a LaneError naming why there is none (nothing changed)."""
    if not LANE_NAME.fullmatch(lane):
        raise LaneError(f"{lane!r} is not a lane name; nothing was changed")
    record = start_record(lane)
    if record is None:
        raise LaneError(f"{lane}: no start record here ({ctx.TOOL} status --all lists them); nothing was changed")
    if not record or not isinstance(record.get("pane_id"), str):
        raise LaneError(f"{lane}: its start record is empty or unreadable (a start still running?); nothing was "
                        "changed")
    return record


def by_pane(here: LocalPanes) -> str | None:
    """The caller's pane for the history (`by`): a coordinator lane's own pane, as its grant verified it (never
    a pane variable it sets, nor MUX_BACKEND), else a root's own pane, else its pane variable."""
    if ctx.SUB is not None:
        return ctx.SUB.pane
    return (caller_pane(here, None) or {}).get("pane_id") or ledger.coordinator_pane()


# role ----------------------------------------------------------------------------------------------------------


def branch_role_rows(branch: str, role: str) -> list[tuple[float, str, dict]]:
    """(time, lane, row) of every record here and every start, role or adopt event naming `role` on `branch`, the
    re-roled lane's own included (a lane that wrote the branch's code or tests counts as any other)."""
    rows: list[tuple[float, str, dict]] = []

    def consider(lane: str, row: dict, when: object) -> None:
        if row.get("role") == role and row.get("branch") == branch:
            rows.append((float(when) if isinstance(when, (int, float)) else 0.0, lane, row))
    for lane, record in lane_records():
        consider(lane, record, record.get("started"))
    for path in sorted(state_dir().glob("*.events")):
        lane = path.name.removesuffix(".events")
        for row in ledger.events(lane):
            if row.get("ev") in ("start", "role", "adopt"):
                consider(lane, row, row.get("started", row.get("t")))
    return sorted(rows, key=lambda item: item[0])


def branch_implementer(branch: str) -> tuple[str | None, str] | None:
    """(vendor, source) of the latest writer lane on `branch` here (its record, else its events); None for none."""
    rows = branch_role_rows(branch, IMPLEMENTER)
    if not rows:
        return None
    _, lane, row = rows[-1]
    kind, model = row.get("kind"), row.get("model")
    route = " / ".join(value for value in (kind, model) if isinstance(value, str) and value)
    return vendor(kind if isinstance(kind, str) else None, model if isinstance(model, str) else None), \
        f"lane {lane}: {route or 'no route recorded'}"


def vendor_check(lane: str, record: dict, role: str, approved: bool,
                 implementer: str | None) -> tuple[dict | None, bool]:
    """The writer/test-author vendor rule for a re-role or an adopt, as `start` applies it, before anything
    changes: (the `vendors` a test-author record carries, None for any other role; whether the owner's approval
    was used). Raises on a refusal. Fail closed: the lane's own earlier writer or test-author role on the branch
    counts; --implementer-vendor never overrides a writer of a known vendor recorded on the branch; a vendor that
    cannot be told (the lane's, or the branch's test author's) passes only with --same-vendor-approved."""
    kind, model = record.get("kind"), record.get("model")
    own = vendor(kind if isinstance(kind, str) else None, model if isinstance(model, str) else None)
    route = " / ".join(value for value in (kind, model) if isinstance(value, str) and value) or "no route recorded"
    branch = record.get("branch") if isinstance(record.get("branch"), str) else None
    approval = ("pass --same-vendor-approved once the owner approved it (record it in the PR)")
    if role in CANDIDATE_ROLES:
        found = branch_implementer(branch) if branch else None
        if found is not None and found[0] is not None:
            pair, source = found
            if implementer and implementer != pair:
                raise LaneError(f"{lane}: --implementer-vendor {implementer} differs from the vendor {pair} of the "
                                f"{IMPLEMENTER} recorded on branch {branch} ({source}): the recorded one counts; drop "
                                f"--implementer-vendor, or {approval}; nothing was changed")
        elif implementer:
            pair, source = implementer, "--implementer-vendor"
        elif found is None:
            where = f"on branch {branch}" if branch else "(it has no recorded branch)"
            raise LaneError(f"{lane}: no {IMPLEMENTER} lane recorded here {where} gives the implementer's vendor "
                            f"a {role} must differ from: pass --implementer-vendor {'|'.join(VENDORS)}; nothing "
                            "was changed")
        else:
            raise LaneError(f"{lane}: cannot tell the implementer's vendor ({found[1]}): pass --implementer-vendor "
                            f"{'|'.join(VENDORS)}; nothing was changed")
        conflict = own is None or own == pair
        if conflict and not approved:
            what = (f"the vendor of its route {route} cannot be told" if own is None
                    else f"its route {route} is of the implementer's vendor {pair} ({source})")
            raise LaneError(f"{lane}: a {role} is of another vendor than its implementer, and {what}: pick "
                            f"another lane, or {approval}; nothing was changed")
        return {"implementer": pair, "author": own, "source": source,
                **({"same_vendor_approved": True} if conflict else {})}, conflict
    if role != IMPLEMENTER or not branch:
        return None, False
    from .starting import branch_test_author  # start's own rule, on the branch's test author
    found_author = branch_test_author(branch)
    if found_author is None:
        return None, False
    author, tests = found_author
    if own is not None and author is not None and own != author:
        return None, False
    if not approved:
        what = (f"the vendor of its route {route} cannot be told" if own is None
                else "the test author's vendor cannot be told" if author is None
                else f"its route {route} is of that vendor")
        raise LaneError(f"{lane}: branch {branch} has test author {tests} of vendor {author or 'unknown'}, and "
                        f"{what}: an implementer is of another vendor than its test author; pick another lane, or "
                        f"{approval}; nothing was changed")
    return None, True


def check_role_change(lane: str, record: dict, role: str) -> None:
    """Coordinator status is never granted nor removed in place; an unknown role is refused."""
    if role not in ROLES:
        raise LaneError(f"{role!r} is not a role (known: {', '.join(ROLES)}); nothing was changed")
    if role == "coordinator":
        raise LaneError(f"{lane}: {ctx.TOOL} role never grants coordinator status (a coordinator lane's grant is bound "
                        f"when it starts): start one with {ctx.TOOL} start <name> --role coordinator; nothing was "
                        "changed")
    if record.get("role") == "coordinator" or record.get("orchestrate") is True:
        raise LaneError(f"{lane}: a coordinator lane keeps its role: {ctx.TOOL} role never removes coordinator "
                        f"status; close it and {ctx.TOOL} start the lane you need (a coordinator lane only with "
                        f"{ctx.TOOL} start --role coordinator); nothing was changed")


def role_main(args: argparse.Namespace) -> int:
    lane, role = args.lane, args.role
    if role not in ROLES:
        raise LaneError(f"{role!r} is not a role (known: {', '.join(ROLES)}); nothing was changed")
    record = lane_snapshot(lane)
    check_role_change(lane, record, role)
    old = record.get("role")
    if args.implementer_vendor and role not in CANDIDATE_ROLES:
        raise LaneError(f"--implementer-vendor goes with role {'|'.join(CANDIDATE_ROLES)}; nothing was changed")
    if role == old:
        print(f"{ctx.TOOL} role: {lane}: already role {role}; nothing changed")
        return 0
    vendors, approved = vendor_check(lane, record, role, args.same_vendor_approved, args.implementer_vendor)
    here = args.here
    drive = judge("role", lane, take_over_lane=args.take_over, here=here)
    if drive is not None:
        drive.apply()
        record = start_record(lane) or record

    def change(data: dict) -> bool:
        if not same_identity(data, record) or data.get("role") != old:
            return False
        data["role"] = role
        if vendors is not None:
            data["vendors"] = vendors
        else:
            data.pop("vendors", None)  # a test author's vendor pair, no longer its role
        return True

    with records_locked():
        if update_record(state_path(lane, ".lane"), change) is None:
            raise LaneError(f"{lane}: its start record changed or is gone; its role was not changed")
        ledger.append(lane, "role", role=role, previous=old, kind=record.get("kind"), model=record.get("model"),
                      branch=record.get("branch"), vendors=vendors, same_vendor_approved=approved or None,
                      started=time.time(), by=by_pane(here))
    log(state_path(lane, ".log"), f"role {old or 'none'} -> {role}" + (" (same vendor, owner-approved)" if approved
                                                                        else ""))
    print(f"{ctx.TOOL} role: {lane}: role {old or '(none)'} -> {role}")
    vendor_lines(lane, role, vendors, approved)
    return 0


def vendor_lines(lane: str, role: str | None, vendors: dict | None, approved: bool) -> None:
    """The VENDORS: line of a writer or test-author role vendor_check passed (SAME VENDOR when approval was used)."""
    if vendors is not None:
        print(f"VENDORS: role {role}: implementer {vendors['implementer']} ({vendors['source']}) -> {role} "
              f"{vendors['author'] or 'unknown'}" + (f" {SAME_VENDOR}" if approved else ""))
    elif approved:
        print(f"VENDORS: role {role}: {lane} shares its branch's test author vendor (or it cannot be told): "
              f"{SAME_VENDOR}")


# handover ------------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Destination:
    """Where a handover moves a lane: the coordinator pane, its workspace and, under a coordinator lane, that lane
    (its name and capabilities)."""
    pane: str
    workspace: str | None
    parent: str | None = None
    allow: tuple[str, ...] = ()


def pane_row(pane: str) -> dict:
    """The live pane's row on its own multiplexer: its workspace (Herdr workspace, Rex session) and tab."""
    if pane_backend(pane) == "rex":
        from .backend_rex import rex_json  # only once the pane is a Rex block
        info = rex_json("block", "inspect", pane, "--json", local=True)
        row = info.get("block") or {}
        return {"pane_id": pane, "tab_id": row.get("window_id"), "workspace_id": info.get("session_id"),
                "label": row.get("label")}
    return next((row for row in named("herdr").panes(local=True) if row.get("pane_id") == pane), {})


def coordinator_lane(name: str, here: LocalPanes) -> Destination:
    """A live coordinator lane here, as a handover destination (#115: depth 1, its grant recorded)."""
    record = start_record(name)
    if not record:
        raise LaneError(f"{name}: no lane of that name here; --to takes a live pane or block ID, or a coordinator "
                        "lane's name (no keyword: name the pane); nothing was changed")
    if (record.get("role") != "coordinator" or record.get("orchestrate") is not True
            or record.get("depth") != ORCHESTRATING_DEPTH):
        raise LaneError(f"{name}: not a coordinator lane (only a root's lane started with {ctx.TOOL} start --role "
                        "coordinator takes lanes); nothing was changed")
    if record.get("machine"):
        raise LaneError(f"{name}: a coordinator lane on {record['machine']}: its lanes are started there; nothing "
                        "was changed")
    pane = record.get("pane_id")
    if not isinstance(pane, str) or here.alive(pane) is not True:
        raise LaneError(f"{name}: its pane {pane} is not live here; nothing was changed")
    allow = record.get("allow")
    caps = tuple(cap for cap in allow if isinstance(cap, str)) if isinstance(allow, list) else ()
    workspace = record.get("workspace_id")
    return Destination(pane, workspace if isinstance(workspace, str) and workspace else None, name, caps)


def destination(target: str, lane: str, here: LocalPanes) -> Destination:
    """--to: a coordinator lane's name, else a live pane or block ID that is no lane's own."""
    if LANE_NAME.fullmatch(target):
        if target == lane:
            raise LaneError(f"{lane}: a lane never coordinates itself; nothing was changed")
        return coordinator_lane(target, here)
    alive = here.alive(target)
    if alive is not True:
        why = "cannot be asked" if alive is None else "is not a live pane or block"
        raise LaneError(f"{target}: {why} on {pane_backend(target).capitalize()} here; nothing was changed")
    if (owner := pane_lane(target)) is not None:
        if owner == lane:
            raise LaneError(f"{lane}: {target} is its own pane; a lane never coordinates itself; nothing was changed")
        record = start_record(owner) or {}
        if record.get("role") == "coordinator" and record.get("orchestrate") is True and not record.get("machine"):
            return coordinator_lane(owner, here)
        raise LaneError(f"{target}: the pane of lane {owner}, which never coordinates (only a root or a coordinator "
                        "lane does); nothing was changed")
    try:
        row = pane_row(target)
    except LaneError as error:
        raise LaneError(f"{target}: cannot read its pane ({error}); nothing was changed") from None
    workspace = row.get("workspace_id")
    return Destination(target, workspace if isinstance(workspace, str) and workspace else None)


def pane_lane(pane: str) -> str | None:
    """The lane a live pane here is: a local lane's or a mirrored lane's record names it, else (Herdr) the lane
    whose agent sits there now, its pane moved since its start (ownership.moved_pane_lane)."""
    if (owner := recorded_lane(pane)) is not None:
        return owner
    if pane_backend(pane) == "herdr" and (moved := moved_pane_lane(pane)) is not None:
        return moved[0]
    return None


def check_destination(lane: str, record: dict, dest: Destination) -> None:
    """#115 at the destination: a coordinator lane never goes under another; a lane under one stays within its
    capabilities; an adopted lane (guard: none, nothing enforces its capabilities) stays a root's."""
    if dest.parent is None:
        return
    if record.get("guard") == "none" or record.get("adopted") is True:
        raise LaneError(f"{lane}: an adopted lane (guard: none: no exec-time guard enforces its capabilities) stays "
                        f"a root's lane: hand it to a root's pane, or close it and have {dest.parent} {ctx.TOOL} "
                        "start the lane it needs; nothing was changed")
    if record.get("orchestrate") is True or record.get("role") == "coordinator":
        raise LaneError(f"{lane}: a coordinator lane never moves under another (max depth {MAX_DEPTH}: delegation "
                        "nests at most one coordinator level); hand it to a root's pane; nothing was changed")
    allow = record.get("allow")
    beyond = [cap for cap in allow if cap not in dest.allow] if isinstance(allow, list) else []
    if beyond:
        raise LaneError(f"{lane}: {','.join(beyond)} is beyond coordinator lane {dest.parent}'s own capabilities "
                        f"({','.join(dest.allow) or 'none'}): delegation never broadens authority; {ctx.TOOL} allow "
                        f"{lane} -CAP first, or grant {dest.parent} more; nothing was changed")


def check_sub_handover(lane: str, dest: Destination) -> None:
    """A coordinator lane hands its own lanes back up to its own coordinator only."""
    sub = ctx.SUB
    if sub is None:
        return
    if sub.mirror:  # its coordinator's pane is on the coordinator's machine: an ID here may only collide with it
        raise LaneError(f"{lane}: coordinator lane {sub.name} was started from another machine, where its coordinator "
                        "runs: no pane here is that coordinator; a root there moves its lanes; nothing was changed")
    record = start_record(sub.name) or {}
    above = record.get("coordinator")
    if dest.parent is not None or dest.pane != above:
        raise LaneError(f"{lane}: coordinator lane {sub.name} hands its lanes back up to its own coordinator "
                        f"({above or 'unknown'}) only; a root moves them anywhere else; nothing was changed")


def handover_main(args: argparse.Namespace) -> int:
    lane, here = args.lane, args.here
    record = lane_snapshot(lane)
    dest = destination(args.to, lane, here)
    check_destination(lane, record, dest)
    check_sub_handover(lane, dest)
    old, old_parent = record.get("coordinator"), record.get("parent")
    if dest.pane == old and dest.parent == old_parent:
        print(f"{ctx.TOOL} handover: {lane}: {dest.pane} is already its coordinator; nothing changed")
        return 0
    drive: Drive | None = None
    if ctx.SUB is None:
        owner = live_owner(record, here, strict=True)
        # A root's own tree (its lane, or its coordinator lane's): moved directly, as close does.
        if owner is not None and not ancestor(record, owner, here, strict=True):
            drive = judge("handover", lane, take_over_lane=args.take_over, here=here)
    took_over = drive is not None and drive.new is not None
    if drive is not None and not took_over:
        drive.apply()  # warn: one line and a guard event; the handover itself replaces the coordinator
    by = by_pane(here)

    def change(data: dict) -> bool:
        if not same_identity(data, record) or data.get("coordinator") != old or data.get("parent") != old_parent:
            return False
        data["coordinator"] = dest.pane
        if dest.parent is not None:
            data["parent"], data["depth"] = dest.parent, MAX_DEPTH
        else:
            data.pop("parent", None)
            data["depth"] = ORCHESTRATING_DEPTH
        if dest.workspace:
            data["coordinator_workspace"] = dest.workspace
        else:
            data.pop("coordinator_workspace", None)  # the old coordinator's: never kept for the new one
        return True

    with records_locked():  # the record and every history naming the move, in one order for every writer
        if update_record(state_path(lane, ".lane"), change) is None:
            raise LaneError(f"{lane}: its start record changed or is gone; nothing was handed over")
        # The lane's own history (no side), then each coordinator lane involved: released, received.
        for where, side in ((lane, None), (old_parent, "released"), (dest.parent, "received")):
            if isinstance(where, str) and where:
                ledger.append(where, "handover", side=side, moved=lane, owner=old, to=dest.pane, parent=old_parent,
                              to_parent=dest.parent, take_over=took_over or None, by=by)
    above = f" (lane of coordinator lane {dest.parent}, depth {MAX_DEPTH})" if dest.parent else ""
    before = f" (lane of coordinator lane {old_parent})" if old_parent else ""
    log(state_path(lane, ".log"), f"handover: coordinator {old or 'none'}{before} -> {dest.pane}{above}")
    print(f"{ctx.TOOL} handover: {lane}: coordinator {old or '(none)'}{before} -> {dest.pane}{above}"
          + (" (--take-over)" if took_over else ""))
    return 0


# adopt ---------------------------------------------------------------------------------------------------------


@dataclass(frozen=True)
class Session:
    """What a pane's multiplexer says about the harness session running there."""
    kind: str | None
    cwd: str | None
    tab: str | None
    workspace: str | None
    agent_name: str | None = None
    label: str | None = None  # the pane's label before adopt names it (restored if naming fails)


def herdr_session_in(pane: str) -> Session:
    from .backend_herdr import herdr_json  # only for a Herdr pane
    try:
        agent = herdr_json("agent", "get", pane, local=True).get("agent") or {}
    except LaneError as error:
        raise LaneError(f"{pane}: no harness session there that Herdr reports ({error}); nothing was changed") from None
    if agent.get("pane_id") not in (None, pane):
        raise LaneError(f"{pane}: Herdr reports its agent in pane {agent.get('pane_id')}; nothing was changed")
    session = agent.get("agent_session")
    # Herdr names the harness as it detects it (claude-code, antigravity-cli, ...): the lane kind it stands for.
    kind = harness_kind(agent.get("kind")) or harness_kind(session.get("agent") if isinstance(session, dict) else None)
    row = pane_row(pane)
    cwd = row.get("foreground_cwd") or row.get("cwd")
    name, label = agent.get("name"), row.get("label")
    return Session(kind, cwd if isinstance(cwd, str) else None, row.get("tab_id"), row.get("workspace_id"),
                   name if isinstance(name, str) and name else None, label if isinstance(label, str) else None)


def rex_session_in(block: str) -> Session:
    from .backend_rex import rex_json, root_status  # only for a Rex block
    try:
        process = rex_json("block", "call", "-b", block, "process", local=True)
        row = pane_row(block)
    except LaneError as error:
        raise LaneError(f"{block}: cannot read it on Rex ({error}); nothing was changed") from None
    # The foreground process as the harness runs it: its argv0, its name, or the script a runtime (node) runs.
    front = process.get("foreground")
    kind = next((found for field in ("argv0", "name", "script")
                 if (found := harness_kind(front.get(field)))), None) if isinstance(front, dict) else None
    with contextlib.suppress(LaneError):  # the app its harness reports its status as (Rex's program status)
        status = root_status(rex_json("block", "call", "-b", block, "program_status", local=True)) or {}
        kind = next((found for app in (status.get("effective_app"), status.get("app"))
                     if (found := harness_kind(app))), kind)
    cwd = None
    with contextlib.suppress(LaneError):
        url = rex_json("block", "call", "-b", block, "pwd", local=True).get("pwd")
        if isinstance(url, str) and url.startswith("file://"):
            cwd = unquote(urlparse(url).path) or None
    return Session(kind, cwd, row.get("tab_id"), row.get("workspace_id"))


def name_session(name: str, pane: str, label: str | None) -> None:
    """Give the pane's session the lane's name, as `start` names its own: a Rex block's label is the lane's (the
    block ID is its identity); on Herdr the pane's label (which tells a lane's own pane, api.caller_lane, so the
    adopted session never orchestrates) and its agent's name (Herdr finds a lane's agent by it). `label`: the
    Herdr pane's label before, put back when its agent cannot be named."""
    if pane_backend(pane) == "rex":
        from .backend_rex import rex_run
        rex_run("block", "rename", pane, name, local=True)
        return
    from .backend_herdr import herdr_json
    herdr_json("pane", "rename", pane, name, local=True)
    try:
        herdr_json("agent", "rename", pane, name, local=True)
    except LaneError:
        if label:
            with contextlib.suppress(LaneError):
                herdr_json("pane", "rename", pane, label, local=True)
        raise


def session_branch(cwd: str | None) -> str | None:
    """The branch checked out in the session's directory (the branch its vendor rule is judged on), if any."""
    if not cwd:
        return None
    with contextlib.suppress(OSError, subprocess.SubprocessError):
        done = subprocess.run(["git", "-C", cwd, "branch", "--show-current"], capture_output=True, text=True,
                              timeout=10, stdin=subprocess.DEVNULL, check=False)
        branch = done.stdout.strip() if done.returncode == 0 else ""
        return branch or None
    return None


def adopt_refusal(name: str, pane: str) -> str | None:
    """Why the name or the pane cannot become a lane here (under records_locked)."""
    if start_record(name) is not None:
        return f"{name}: a lane of that name is recorded here"
    if state_path(name, ".mirror").exists():
        return f"{name}: a lane of that name, started from another machine, runs here"
    if (owner := recorded_lane(pane)) is not None:
        return f"{pane}: already the pane of lane {owner}"
    coordinated = sorted(lane for lane, data in lane_records() if data.get("coordinator") == pane)
    if coordinated:
        return f"{pane}: the coordinator of lane(s) {', '.join(coordinated)}: a lane never coordinates"
    return None


def adopt_main(args: argparse.Namespace) -> int:
    name, pane, role = args.name, args.pane, args.role
    if not LANE_NAME.fullmatch(name):
        raise LaneError(f"--name {name!r}: a lane name matches [a-z][a-z0-9_-]{{0,31}}; nothing was changed")
    if role is not None:
        if role == "coordinator":
            raise LaneError(f"--role coordinator: a coordinator lane's grant is bound to the process tree its start "
                            f"creates, which an adopted session lacks: start one with {ctx.TOOL} start <name> --role "
                            "coordinator; nothing was changed")
        if role not in ROLES:
            raise LaneError(f"--role {role!r} is not a role (known: {', '.join(ROLES)}); nothing was changed")
    if args.kind is not None and args.kind not in ACCESS:
        raise LaneError(f"--kind {args.kind!r}: one of {', '.join(sorted(ACCESS))}; nothing was changed")
    here: LocalPanes = args.here
    backend = pane_backend(pane)
    own = caller_pane(here, backend)
    if own is None:
        raise LaneError("adopt needs your own pane (its coordinator), and none was found on Rex or Herdr here; "
                        "nothing was changed")
    mine = {pane_id for item in (here.own("rex"), here.own("herdr")) if item and (pane_id := item.get("pane_id"))}
    if pane in mine or pane == own["pane_id"]:
        raise LaneError(f"{pane}: your own pane; a coordinator never becomes its own lane; nothing was changed")
    alive = here.alive(pane)
    if alive is not True:
        why = "cannot be asked" if alive is None else "is not a live pane or block"
        raise LaneError(f"{pane}: {why} on {backend.capitalize()} here; nothing was changed")
    if backend == "herdr" and (moved := moved_pane_lane(pane)) is not None:  # a lane's agent, its pane moved
        raise LaneError(f"{pane}: already the pane of lane {moved[0]}; nothing was changed")
    with records_locked():
        if refusal := adopt_refusal(name, pane):
            raise LaneError(f"{refusal}; nothing was changed")
    session = rex_session_in(pane) if backend == "rex" else herdr_session_in(pane)
    if session.agent_name and session.agent_name != name:
        raise LaneError(f"{pane}: its agent is named {session.agent_name}; nothing was changed")
    kind = args.kind or session.kind
    if kind not in ACCESS:
        raise LaneError(f"{pane}: cannot tell its harness ({backend.capitalize()} reports "
                        f"{session.kind or 'none'}): pass --kind {'|'.join(sorted(ACCESS))}; nothing was changed")
    branch = session_branch(session.cwd)
    if args.implementer_vendor and role not in CANDIDATE_ROLES:
        raise LaneError(f"--implementer-vendor goes with --role {'|'.join(CANDIDATE_ROLES)}; nothing was changed")
    # The writer/test-author vendor rule, as start and role apply it, on the branch its session runs on.
    vendors, approved = vendor_check(name, {"kind": kind, **({"branch": branch} if branch else {})}, role,
                                     args.same_vendor_approved, args.implementer_vendor) if role else (None, False)
    data = {"pane_id": pane, "tab_id": session.tab, "workspace_id": session.workspace, "kind": kind,
            "cwd": session.cwd, "coordinator": own["pane_id"],
            "coordinator_workspace": own.get("workspace_id"), "allow": [], "started": time.time(),
            "generation": secrets.token_hex(8), **({"role": role} if role else {}), "depth": ORCHESTRATING_DEPTH,
            **({"branch": branch} if branch else {}), **({"vendors": vendors} if vendors is not None else {}),
            # Never started by `start`: no exec-time guard in its process tree (status and history show it).
            "guard": "none", "adopted": True, **({"backend": backend} if backend != "herdr" else {}),
            # The multiplexer route a started lane's record carries (null: none, which binds no pane), so the
            # exec-time guard never asks a caller's PATH for this pane's process (guard_route).
            ROUTE_KEY: guard_route(backend)}
    record = state_path(name, ".lane")
    record.parent.mkdir(parents=True, exist_ok=True)
    with records_locked():
        if refusal := adopt_refusal(name, pane):
            raise LaneError(f"{refusal}; nothing was changed")
        write_json(record, data)
    try:
        name_session(name, pane, session.label)
    except LaneError as error:
        with records_locked():
            if same_identity(start_record(name), data):
                record.unlink(missing_ok=True)
        raise LaneError(f"{name}: cannot name the session in {pane} ({error}); nothing was adopted") from None
    with records_locked():
        state_path(name, ".sent").unlink(missing_ok=True)  # an earlier lane of that name's send marker is stale
        ledger.append(name, "adopt", pane=pane, coordinator=own["pane_id"], kind=kind, cwd=session.cwd, role=role,
                      branch=branch, vendors=vendors, same_vendor_approved=approved or None, guard="none",
                      backend=backend, by=own["pane_id"], **identity_fields(data))
    log(state_path(name, ".log"), f"adopted pane {pane} kind={kind} (guard: none)")
    print(f"adopted {name}: pane {pane}, {kind}" + (f" in {session.cwd}" if session.cwd else "")
          + (f", role {role}" if role else "") + f", coordinator {own['pane_id']} (not restarted)")
    vendor_lines(name, role, vendors, approved)
    print(NO_GUARD.format(tool=ctx.TOOL))
    print(f"next: {ctx.TOOL} brief {name} and {ctx.TOOL} send {name} --brief, as for a started lane", file=sys.stderr)
    return 0
