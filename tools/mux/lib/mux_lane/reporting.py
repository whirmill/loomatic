"""`lane status`."""
from __future__ import annotations

import argparse
import contextlib
import json
import math
import sys
from pathlib import Path

from . import ctx, usage
from .backend import LocalPanes, current_name, no_choice, pane_backend
from .api import caller_lane, coordinator_lane, heavy_report, lane_look, lane_screen, mux_label, server_status_command
from .checkpoints import checkpoint_news
from .config import SCREEN_TAIL
from .engine import SETTLED_STATES, Look, Verdict, judge, reported_of
from .errors import LaneError
from .jobs import Job, ProcessListing, own_job, own_mux_job
from .delivery import caller as delivery_caller, view as assignment_view
from .processes import any_wait
from .results import before_send, read_result, route_of, route_text
from .scope import is_child
from .state import flat_record_note, lane_records, last_line, state_path, use_record
from .texts import engine


def status(args: argparse.Namespace) -> int:
    """One row per lane `start` recorded: where it is, what Herdr says, its result and last event.

    By default the caller's own lanes (its pane is their coordinator) and the orphans of its
    workspace (their coordinator pane is gone); --all lists every record. Inside a lane, only
    that lane and the lanes under it. The lanes this machine forwarded to another are listed by
    one `status` there per machine (forwarding.status_rows); one that cannot be reached is listed as such.
    """
    here = LocalPanes()  # this machine's panes per multiplexer, each asked once
    # The caller's pane, on the launcher's multiplexer; none for `lane` with no backend chosen (outside any session):
    # every record is listed then, each judged on its own multiplexer.
    own = here.own(ctx.LAUNCHER_BACKEND) if ctx.LAUNCHER_BACKEND else None
    if ctx.LAUNCHER_BACKEND:
        here.live(ctx.LAUNCHER_BACKEND)
    mine = caller_lane(here)
    # A coordinator lane (its record's role) lists itself and the lanes under it; any other lane only itself.
    sub = coordinator_lane(mine)[0] if mine else None
    records = [(name, record, False) for name, record in lane_records()]
    if mine:
        below = descendants([(sub.name, {"pane_id": sub.pane})], records) if sub is not None else []
        records = [row for row in records if row[0] == mine and not row[1].get("machine")]
        records += below
    # (machine label, "" here; multiplexer) -> live panes, None if unreachable
    panes: dict[tuple[str, str], set[str] | None] = {}
    heavy: dict[str, dict | None] = {}
    shown = []
    for name, record, mirror in records:
        use_record(record)
        coordinator = record.get("coordinator")
        # A coordinator on its own multiplexer (a Herdr coordinator's lane listed by `lane` on Rex, or the reverse).
        # A coordinator on another machine (a start forwarded here) is never judged here either.
        orphaned = bool(coordinator and not mirror and not record.get("coordinator_machine")
                        and here.alive(coordinator) is False)
        if not (args.all or mine or not own):
            workspace = record.get("coordinator_workspace") or (None if record.get("machine")
                                                                else record.get("workspace_id"))
            ours = bool(coordinator) and (here.own(pane_backend(coordinator)) or {}).get("pane_id") == coordinator
            if not ours and not ((orphaned or not coordinator) and workspace == own["workspace_id"]):
                continue
        shown.append((name, record, mirror, coordinator, orphaned))
    if not (args.all or mine or not own):  # the tree: the lanes under the caller's coordinator lanes too
        tops = [row for row in shown if not row[1].get("machine")]
        unshown = [(name, record, False) for name, record in lane_records() if name not in {row[0] for row in shown}]
        shown += [(name, record, False, record.get("coordinator"), here.alive(record.get("coordinator")) is False)
                  for name, record, _ in descendants(tops, unshown)]
    shown = tree_order(shown)
    listing = ProcessListing()  # one `ps` for every lane here
    who = delivery_caller()  # whose cursors say what was told: the caller's ("default" keeps none)
    rows = []
    for name, record, _, coordinator, orphaned in shown:
        use_record(record)
        # A lane mirrored to another machine before #220 (its start record names the machine): not asked there.
        label = str(record["machine"]) if record.get("machine") else ""
        key = (label, current_name())  # the lane's own multiplexer (its record's backend)
        if key not in panes:
            panes[key] = None if label else here.live(key[1])
        if label not in heavy:
            heavy[label] = None if label else heavy_report()
        pane, state, agent_state, agent_error, note = record.get("pane_id"), None, None, None, None
        if panes[key] is None:
            state = (f"unknown: started on {label} before forwarding (#220): close it there by hand" if label
                     else f"unknown: {mux_label()} not reachable ({server_status_command(None)})")
        else:
            found, state, agent_error, note = lane_look(name)
            pane, agent_state = found or pane, state
            if not state:
                state = "no agent" if pane in panes[key] else "gone (close it to release the record)"
        # Its assignment record (delivery.py): the current result path and the send's time (no record: never sent to).
        # With this caller's cursor: the once-per-send outcomes it was told.
        assigned = assignment_view(name, who, record, ask=False)
        current_path = assigned.result_path()
        result_file = str(current_path) if current_path else None
        result = None
        fresh, sha = False, None
        marker = assigned.marker()
        if result_file:
            try:
                line, sha = read_result(Path(result_file))
                # The file as the last send found it (an addendum keeps the path): no result of that send.
                fresh = bool(line) and not before_send(marker, sha)
                result = (line if fresh else None) or (
                    f"{line} (from before the last send)" if line else
                    "no final RESULT: line" if sha is not None else "missing")
            except LaneError:
                result = "unknown (machine not reachable)"
        situation = None
        if panes[key] is not None:
            situation = lane_situation(name, pane, agent_state, agent_error, bool(result_file), fresh and result,
                                       marker, note,
                                       listing=listing)
        # A wait here by any caller, or one another machine forwarded here (held there: its `.remote-pid`).
        armed = any_wait(name)
        job = situation.job if situation else None
        told_result, owed = delivery((assigned.record or {}).get("delivered"), fresh, sha, situation, marker)
        marks = []
        if orphaned:
            marks.append(f"orphaned (coordinator pane {coordinator} gone)")
        if fresh and not armed and not told_result:
            marks.append("result unread (no wait armed)")
        flags, warnings = lane_flags(name, state, bool(armed), fresh, result_file, assigned.sent())
        marks += flags
        if mine and (sub is None or name == mine):
            warnings = []  # a lane never re-arms, nor waits on itself: the marks are enough for it
        busy = [slot for slot in (heavy[label] or {}).get("slots") or [] if slot.get("busy")]
        rows.append({"lane": name, "machine": label or None, "pane_id": pane, "kind": record.get("kind"),
                     "branch": record.get("branch"),  # recorded by a --wt-branch start: no multiplexer call
                     "role": record.get("role"), "route": route_of(record),  # the chain entry start took
                     # its place in the tree: 1 a root's lane, its coordinator lane's + 1 below (`parent`); none: 1
                     "depth": depth if type(depth := record.get("depth")) is int else 1,
                     "parent": record.get("parent"),
                     "state": state, "coordinator": coordinator, "orphaned": orphaned,
                     "own_job": str(job) if job else None,
                     "situation": situation.kind if situation else None, "marks": marks, "warnings": warnings,
                     "wait_armed": bool(armed), "result_file": result_file, "result": result,
                     # the last failed outcome its assignment record keeps (`lane reroute` reads it)
                     "failure": (assigned.record or {}).get("failure"),
                     "owed": owed,
                     "last_event": last_line(state_path(name, ".log"))[:200],
                     "heavy": [{key: slot.get(key) for key in ("slot", "pid", "command", "elapsed_s")}
                               for slot in busy if pane and slot.get("pane") == pane]})
    use_record({})
    if "" not in heavy:
        heavy[""] = heavy_report()
    forwarded_warnings: list[str] = []
    # The lanes this machine forwarded: one `status` per machine, there (fan-out). A plain lane has none under it.
    if ctx.FORWARDED is None and not (mine and sub is None):
        from .forwarding import status_rows
        coordinators = None  # every pointer: --all, or no caller pane
        if mine or (own and not args.all):  # the caller's tree: its pane and its shown local lanes' (coordinators)
            coordinators = {sub.pane if sub is not None else own["pane_id"]}
            coordinators |= {str(record["pane_id"]) for _, record, *_ in shown
                             if record.get("pane_id") and not record.get("machine")}
        found, forwarded_warnings = status_rows(coordinators)
        rows += found
    if flat := flat_record_note():  # the previous layout's records: named, never read (#234, 13d)
        forwarded_warnings.append(flat)
    # This machine's remote pause (pausing.py) and the caller's own pane, once: never in a status another machine
    # forwarded here (its rows; the caller is on that machine).
    note = mine_line = None
    if ctx.FORWARDED is None:
        from .pausing import status_note
        note = status_note()
        mine_line = own_pane_line(here)
    if args.json:
        print(json.dumps(rows, indent=2))
        if mine_line:
            print(mine_line, file=sys.stderr)  # stdout stays the rows' JSON
        for warning in forwarded_warnings:
            print(f"warning: {warning}", file=sys.stderr)
        if note:
            print(note, file=sys.stderr)  # stdout stays the rows' JSON
        return 0
    if mine_line:
        print(mine_line)
    if note:
        print(note)
    if not rows:
        print("no lanes recorded" + ("" if args.all or not own else f" for pane {own['pane_id']} (--all: every lane)"))
    for row in rows:
        where = f"  on {row['machine']}" if row["machine"] else ""
        shown = f" ({row['situation']})" if row["situation"] in SHOWN else ""
        print(f"{row['lane']}  {row['pane_id']}{where}  {row['kind']}  {row['state']}{shown}"
              + (f", own job {row['own_job']}" if row["own_job"] else "")
              + f"  wait {'armed' if row['wait_armed'] else 'none'}"
              + "".join(f"  [{mark}]" for mark in row["marks"]))
        if row["coordinator"] and row["coordinator"] != (own or {}).get("pane_id"):
            # Who started it, when not the caller: shown, never a refusal (any pane may send to or close it).
            print(f"  coordinator: {row['coordinator']}")
        if row["parent"]:
            print(f"  parent: {row['parent']} (depth {row['depth']})")
        if row["branch"]:
            print(f"  branch: {row['branch']}")
        if isinstance(row["route"], dict):
            print(f"  route: {route_text(row['role'], row['route'])}")
        if row["result_file"]:
            print(f"  result: {row['result_file']}: {row['result']}")
        if row["owed"]:
            print(f"  not told yet: {', '.join(row['owed'])}" + ("" if row["wait_armed"] else " (no wait armed)"))
        print(f"  last: {row['last_event'] or '(no log)'}")
        for slot in row["heavy"]:
            print(f"  heavy: slot {slot['slot']}  pid {slot['pid']}  {slot['elapsed_s']}s  {slot['command']}")
        for warning in row["warnings"]:
            print(f"  warning: {warning}")
    for label, report in sorted(heavy.items()):
        if report:
            busy = [slot for slot in report.get("slots") or [] if slot.get("busy")]
            print(f"lane-heavy{' on ' + label if label else ''}: {len(busy)}/{report.get('max')} slots busy, "
                  f"load {report['load'][0]:.1f} on {report.get('cores')} cores (lane-heavy status)")
    for warning in forwarded_warnings:
        print(f"warning: {warning}")
    flagged = [row["lane"] for row in rows if row["warnings"]]
    if flagged:
        print(f"warning: {len(flagged)} lane(s) need you: {', '.join(flagged)} (see each warning above)")
    return 0


def own_pane_line(here: LocalPanes) -> str:
    """The caller's own pane on the launcher's multiplexer (`own pane: <id>  tab ..  workspace ..  label ..`), or
    `own pane: unknown (<why>)`: its multiplexer's error, or no backend chosen (never a refusal: status still lists
    the records)."""
    if not ctx.LAUNCHER_BACKEND:
        return f"own pane: unknown ({no_choice()})"
    pane = here.own(ctx.LAUNCHER_BACKEND)
    if pane is None:
        return f"own pane: unknown ({here.own_error(ctx.LAUNCHER_BACKEND) or 'no pane found'})"
    return f"own pane: {pane.get('pane_id')}" + "".join(
        f"  {word} {pane[key]}" for word, key in (("tab", "tab_id"), ("workspace", "workspace_id"), ("label", "label"))
        if pane.get(key))


def descendants(tops: list[tuple], rows: list[tuple]) -> list[tuple]:
    """The rows (name, record, ...) under the coordinator lanes `tops` (each (name, record with its pane_id, ...)),
    down the tree (scope.is_child), each once; a local coordinator lane's lanes only (a remote one's are on its
    machine)."""
    found: list[tuple] = []
    seen = {top[0] for top in tops}
    level = list(tops)
    while level:
        level = [row for row in rows if row[0] not in seen
                 and any(is_child(top[0], top[1].get("pane_id"), row[1]) for top in level)]
        seen.update(row[0] for row in level)
        found += level
        level = [row for row in level if not row[1].get("machine")]
    return found


def tree_order(shown: list[tuple]) -> list[tuple]:
    """Rows in order, each coordinator lane's own lanes right after it (scope.is_child), down the tree."""
    placed: set[str] = set()
    ordered: list[tuple] = []

    def place(row: tuple) -> None:
        ordered.append(row)
        placed.add(row[0])
        for child in shown:
            if child[0] not in placed and is_child(row[0], row[1].get("pane_id"), child[1]):
                place(child)

    for row in shown:
        if row[0] in placed or any(is_child(other[0], other[1].get("pane_id"), row[1]) for other in shown):
            continue
        place(row)
    return ordered + [row for row in shown if row[0] not in placed]


def delivery(delivered: object, fresh: bool, sha: str | None, situation: Verdict | None,
             marker: dict) -> tuple[bool, list[str]]:
    """(whether this send's fresh result was given to a caller, what was not given yet), from the assignment record
    (its `delivered` digest: a result rewritten since is news again; `sha`, the result file's, read with its line) and
    the situation now: a checkpoint past the send's baseline, a once-per-send outcome the caller's cursor (`marker`)
    has not reported."""
    told_result = bool(fresh and sha is not None and isinstance(delivered, str) and sha == delivered)
    owed = ["result"] if fresh and not told_result else []
    kind = situation.kind if situation else None
    if kind == "checkpoint":  # past the send's checkpoint baseline
        owed.append("checkpoint")
    elif kind in ("failed", "settled", "quiet") and kind not in reported_of(marker):
        owed.append(kind)
    return told_result, owed


def lane_flags(lane: str, state: str | None, armed: bool, fresh: bool, result_file: str | None,
               sent: float) -> tuple[list[str], list[str]]:
    """The status marks and warnings of a lane that waits for its coordinator or has nothing armed.

    blocked: waiting for input; working or blocked with no armed wait: nothing wakes the
    coordinator; idle or done after a send with no fresh RESULT: line and no wait: it may ask
    in prose or wait on its own job. A state that is unknown or gone flags nothing here.
    """
    rearm = f"{ctx.TOOL} wait {lane}"
    marks: list[str] = []
    warnings: list[str] = []
    if state == "blocked":
        marks.append("WAITING FOR INPUT")
        warnings.append(f"{lane} waits for input: read it in full ({ctx.TOOL} read {lane}), answer within scope or "
                        f"ask the user, then re-arm with {rearm}")
    if state in ("working", "blocked") and not armed:
        marks.append("NO WAIT ARMED")
        warnings.append(f"{lane} is {state} and no wait is armed, so nothing wakes you when it ends or asks: arm "
                        f"{rearm} as its own background command (never `... &` in a compound command)")
    elif state in ("idle", "done") and not armed and not fresh and sent:
        marks.append("IDLE, NO RESULT")
        warnings.append(f"{lane} is {state} since its last send with no fresh RESULT: line and no wait armed: read "
                        f"it ({ctx.TOOL} read {lane}); answer a question, or re-arm with {rearm} if it waits on "
                        "its own job")
    return marks, warnings


SHOWN = ("result", "checkpoint", "failed", "settled", "quiet")  # situations status adds to the state


def lane_situation(lane: str, pane: str | None, state: str | None, error: str | None, has_file: bool,
                   result: str | None, marker: dict, note: str | None = None, *,
                   listing: ProcessListing | None = None) -> Verdict:
    """The engine's verdict on the lane now, for `status`: a snapshot, so an idle lane counts as past its
    grace (Herdr keeps no state-change time) and nothing counts as reported. Its own job, checkpoints and
    screen are read here. `listing`: the process listing status shares across its lanes here
    (jobs.ProcessListing)."""
    since = float(marker.get("time") or 0)
    spec = marker.get("checkpoints") if isinstance(marker.get("checkpoints"), dict) else None
    texts: list = []
    if spec:
        with contextlib.suppress(LaneError):
            texts = checkpoint_news(spec).get("texts") or []
    job: list = []

    def own() -> Job | None:
        if not job:
            found = None
            if state in SETTLED_STATES and pane:
                with contextlib.suppress(LaneError):
                    found = own_job(pane, since, listing) or own_mux_job(lane, pane, since)
            job.append(found)
        return job[0]

    verdict = judge(Look(state, error, has_file, result if has_file else None, False, list(texts),
                         bool(since), math.inf, frozenset(),
                         lambda: (lane_screen(lane) or [])[-SCREEN_TAIL:], own,
                         failure=note if state in SETTLED_STATES else None, dialog=note if state == "blocked" else None))
    if verdict.job is None and state in SETTLED_STATES:
        verdict.job = own()
    return verdict


def event_line(row: dict) -> str:
    """One usage-log row as `history` prints it: time, event and what it says (never a body)."""
    ev = str(row.get("ev") or "?")
    parts: list[str] = []
    if ev == "start":
        parts.append(" ".join(str(row[key]) for key in ("kind", "backend") if row.get(key)))
        if row.get("forced"):
            parts.append("started with --force (over the lane cap)")
    elif ev == "send":
        parts.append({"failed": "not sent (the submission failed)"}.get(str(row.get("outcome")), str(row.get("outcome")
                                                                                                    or "submitted")))
        parts.append("wait armed" if row.get("armed") else "--no-wait")
    elif row.get("outcome"):
        parts.append(str(row["outcome"]) + (f" ({row['checkpoint_kind']})" if row.get("checkpoint_kind") else ""))
    if ev == "close" and row.get("forced"):
        parts.append("forced (--force)")
    if row.get("result_sha256"):
        parts.append(f"result {str(row['result_sha256'])[:12]}")
    if isinstance(row.get("latency_s"), (int, float)):
        parts.append(f"{row['latency_s']:g} s after it was written")
    about = [f"send {row['send_id']}" if row.get("send_id") else "",
             f"caller {row['caller']}" if row.get("caller") else ""]
    tail = ", ".join(item for item in about if item)
    return "  ".join(item for item in (str(row.get("ts") or "?"), ev, " ".join(part for part in parts if part),
                                         f"({tail})" if tail else "") if item)


def history(lane: str, every: bool, as_json: bool, lines: int) -> int:
    """`lane history`: the usage log's rows about the lane on this machine (usage.py: its start, sends, waits armed,
    outcomes delivered, close), from its last start on (`every`: all of them). A lane on another machine (its pointer
    here): there, where its start, sends and waits write them; a lane forwarded here from another machine: here."""
    from .forwarding import pointer
    rows = [row for row in usage.rows() if row.get("target") == lane]
    if not every:
        starts = [index for index, row in enumerate(rows) if row.get("ev") == "start"]
        rows = rows[starts[-1]:] if starts else rows
    if (far := pointer(lane)) is not None and not every:
        # Its rows are on its machine: an earlier lane of that name that ran here is --all's.
        hint = f"{lane}: it runs on {far['machine']}: its history is there: run {ctx.TOOL} history {lane} on {far['machine']}"
        print("[]" if as_json else hint)
        if as_json:
            print(hint, file=sys.stderr)
        return 0
    if not rows:
        if as_json:
            print("[]")
            return 0
        print(f"{lane}: no events in this machine's usage log ({usage.path()}); lanes before {engine()} kept only their "
              f"log: {state_path(lane, '.log')}")
        return 0
    shown = rows[-lines:]
    if as_json:
        print(json.dumps(shown, indent=2, ensure_ascii=False))
        return 0
    if len(rows) > len(shown):
        print(f"[... {len(rows) - len(shown)} earlier events; --lines N shows more]")
    for row in shown:
        print(event_line(row))
    return 0
