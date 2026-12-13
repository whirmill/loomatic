"""`lane status`."""
from __future__ import annotations

import argparse
import contextlib
import json
import math
import sys
import time
from pathlib import Path

from . import ctx, lane_jobs, ledger
from .acks import age, owed_line
from .backend import LocalPanes, current_name, pane_backend
from .api import caller_lane, coordinator_grant, heavy_report, lane_look, lane_screen, live_panes, mux_label, server_status_command
from .checkpoints import checkpoint_news
from .config import SCREEN_TAIL
from .engine import SETTLED_STATES, Look, Verdict, judge, reported_of
from .errors import LaneError, Unreachable
from .jobs import Job, ProcessListing, own_job
from .processes import running_wait
from .remote import remote
from .results import fallback_text, lane_result
from .scope import is_child
from .state import digest, lane_records, last_line, sent_marker, set_machine, state_path
from .texts import engine


def status(args: argparse.Namespace) -> int:
    """One row per lane `start` recorded: where it is, what Herdr says, its result and last event.

    By default the caller's own lanes (its pane is their coordinator) and the orphans of its
    workspace (their coordinator pane is gone); --all lists every record. Inside a lane, only
    that lane (its start record here, else its mirror record). Each lane is asked on its own
    machine; one that cannot be reached is listed as such.
    """
    here = LocalPanes()  # this machine's panes per multiplexer, each asked once
    # The caller's pane, on the launcher's multiplexer; none for `lane` with no backend chosen (outside any session):
    # every record is listed then, each judged on its own multiplexer.
    own = here.own(ctx.LAUNCHER_BACKEND) if ctx.LAUNCHER_BACKEND else None
    if ctx.LAUNCHER_BACKEND:
        here.live(ctx.LAUNCHER_BACKEND)
    mine = caller_lane(here)
    # A coordinator lane (its record grants it) lists itself and its own lanes; any other lane only itself.
    sub = coordinator_grant(mine, here)[0] if mine else None
    records = [(name, record, False) for name, record in lane_records()]
    if mine:
        children = [row for row in records if sub is not None and is_child(sub.name, sub.pane, row[1])]
        records = [row for row in records if row[0] == mine and not row[1].get("machine")] or [
            (name, record, True) for name, record in lane_records(".mirror") if name == mine]
        records += children
    # (machine label, "" here; multiplexer) -> live panes, None if unreachable
    panes: dict[tuple[str, str], set[str] | None] = {}
    heavy: dict[str, dict | None] = {}
    shown = []
    for name, record, mirror in records:
        set_machine({} if mirror else record)
        coordinator = record.get("coordinator")
        # A mirror's coordinator pane lives on another machine's server: never judged here. Any other is
        # judged on its own multiplexer (a Herdr coordinator's lane listed by `lane` on Rex, or the reverse).
        orphaned = bool(coordinator and not mirror and here.alive(coordinator) is False)
        if not (args.all or mine or not own):
            workspace = record.get("coordinator_workspace") or (None if record.get("machine")
                                                                else record.get("workspace_id"))
            ours = bool(coordinator) and (here.own(pane_backend(coordinator)) or {}).get("pane_id") == coordinator
            if not ours and not ((orphaned or not coordinator) and workspace == own["workspace_id"]):
                continue
        shown.append((name, record, mirror, coordinator, orphaned))
    if not (args.all or mine or not own):  # the tree: the lanes of the caller's coordinator lanes too
        shown += [(name, record, False, record.get("coordinator"), here.alive(record.get("coordinator")) is False)
                  for name, record in lane_records() if name not in {row[0] for row in shown}
                  and any(is_child(row[0], row[1].get("pane_id"), record) for row in shown if not row[1].get("machine"))]
    shown = tree_order(shown)
    # One `status-batch` per lane machine: its heavy report and every shown lane's result, checkpoints
    # and job in one SSH call; None (a peer without the op) falls back to the per-lane calls.
    batches: dict[str, dict | None] = {}
    listing = ProcessListing()  # one `ps` for every lane here
    rows = []
    for name, record, mirror, coordinator, orphaned in shown:
        set_machine({} if mirror else record)
        label = ctx.MACHINE["label"] if ctx.MACHINE else ""
        key = (label, current_name())  # the lane's own multiplexer (its record's backend), on its machine
        if label and label not in batches:
            batches[label] = machine_batch([batch_spec(row[0], row[1]) for row in shown
                                            if not row[2] and row[1].get("machine") == label])
        batch = batches.get(label)
        if key not in panes or label not in heavy:
            if key not in panes:
                if not label:
                    panes[key] = here.live(key[1])
                else:
                    try:
                        panes[key] = live_panes()
                    except LaneError:
                        panes[key] = None
            if batch is not None:
                heavy[label] = batch.get("heavy") or None
            else:
                try:
                    heavy[label] = (remote("heavy", timeout=60) or None) if ctx.MACHINE else heavy_report()
                except LaneError:
                    heavy[label] = None
        answered = batch_row(batch, name)
        pane, state, agent_state, agent_error, note = record.get("pane_id"), None, None, None, None
        if panes[key] is None:
            state = f"unknown: {label or mux_label()} not reachable ({server_status_command(label)})"
        else:
            found, state, agent_error, note = lane_look(name)
            pane, agent_state = found or pane, state
            if not state:
                state = "no agent" if pane in panes[key] else "gone (close it to release the record)"
        result_file = record.get("result_file")
        result = None
        fresh = False
        if result_file:
            try:
                marker = record.get("marker") if mirror else sent_marker(name)
                seen = (batch_answer(answered, "result") if answered is not None
                        else lane_result(Path(result_file), marker or {"time": 0.0}))
                fresh = bool(seen["line"])
                result = (seen["line"] if seen["line"] else f"{seen['final']} (from before the last send)"
                          if seen["final"] else "no final RESULT: line" if seen["exists"] else "missing")
            except LaneError:
                result = "unknown (machine not reachable)"
        marker = (record.get("marker") if mirror else sent_marker(name)) or {"time": 0.0}
        situation = None
        if panes[key] is not None:
            situation = lane_situation(name, pane, agent_state, agent_error, bool(result_file), fresh and result,
                                       marker, note,
                                       answered if answered is not None and pane == record.get("pane_id") else None,
                                       listing=listing)
        armed = running_wait(state_path(name, ".pid"), name) or running_wait(state_path(name, ".watch"), name)
        if not armed and mirror:  # the remote watch's pid file here
            armed = running_wait(state_path(name, ".remote-pid"), name)
        job = situation.job if situation else None
        told_result, owed = (True, []) if mirror else delivery(marker, fresh, result_file, situation)
        marks = []
        if orphaned:
            marks.append(f"orphaned (coordinator pane {coordinator} gone)")
        if fresh and not armed and not told_result:
            marks.append("result unread (no wait armed)")
        flags, warnings = lane_flags(name, state, bool(armed), fresh, result_file,
                                     0.0 if mirror else float(sent_marker(name).get("time") or 0))
        marks += flags
        if not mirror and (unacked := ledger.unacked(marker)) is not None:
            marks.append("RESULT UNACKED")
            warnings.append(f"{owed_line(name, unacked)} (or {ctx.TOOL} ack {name}): until then {ctx.TOOL} watch "
                            "and wait on it refuse to arm")
        if mine and (sub is None or name == mine):
            warnings = []  # a lane never re-arms, nor waits on itself: the marks are enough for it
        busy = [slot for slot in (heavy[label] or {}).get("slots") or [] if slot.get("busy")]
        # Its mux-jobs, on its machine: read here, or in that machine's status-batch row.
        jobs: list | None = None
        if not label:
            with contextlib.suppress(OSError):
                jobs = lane_jobs.lane_rows(name)
        elif answered is not None and isinstance(answered.get("jobs"), list):
            jobs = [job for job in answered["jobs"] if isinstance(job, dict)]
        rows.append({"lane": name, "machine": label or None, "pane_id": pane, "kind": record.get("kind"),
                     "branch": record.get("branch"),  # recorded by a --wt-branch start: no multiplexer call
                     "role": record.get("role"), "fallback": record.get("fallback"),  # the route start took
                     # its place in the tree: 1 a root's lane, 2 a coordinator lane's (`parent`); none recorded: 1
                     "depth": depth if type(depth := record.get("depth")) is int else 1,
                     "parent": record.get("parent"),
                     # "none": an adopted session (`lane adopt`), with no exec-time guard in its process tree
                     "guard": record.get("guard"),
                     "state": state, "coordinator": coordinator, "orphaned": orphaned,
                     "allow": record.get("allow") or [], "allow_changed": record.get("allow_changed"),
                     "own_job": str(job) if job else None,
                     "situation": situation.kind if situation else None, "marks": marks, "warnings": warnings,
                     "wait_armed": bool(armed), "result_file": result_file, "result": result,
                     "owed": owed, "told": None if mirror else told_summary(marker),
                     # None: none, or not known (a lane machine that does not list them)
                     "last_event": last_line(state_path(name, ".log"))[:200], "jobs": jobs or None,
                     "heavy": [{key: slot.get(key) for key in ("slot", "pid", "command", "elapsed_s")}
                               for slot in busy if pane and slot.get("pane") == pane]})
    set_machine({})
    if "" not in heavy:
        heavy[""] = heavy_report()
    # One footer warning per machine about mux-jobs that need someone: orphaned (their lane is gone) and
    # failure windows left open long (lane_jobs.footer); not inside a lane.
    job_warnings: list[str] = []
    if not mine:
        with contextlib.suppress(LaneError, OSError):
            job_warnings += lane_jobs.footer()
        for label, batch in sorted(batches.items()):
            if batch is not None and isinstance(batch.get("job_warnings"), list):
                job_warnings += [f"on {label}: {text}" for text in batch["job_warnings"] if isinstance(text, str)]
    if args.json:
        print(json.dumps(rows, indent=2))
        for warning in job_warnings:
            print(f"warning: {warning}", file=sys.stderr)
        return 0
    if not rows:
        print("no lanes recorded" + ("" if args.all or not own else f" for pane {own['pane_id']} (--all: every lane)"))
    for row in rows:
        where = f"  on {row['machine']}" if row["machine"] else ""
        shown = f" ({row['situation']})" if row["situation"] in SHOWN else ""
        print(f"{row['lane']}  {row['pane_id']}{where}  {row['kind']}  {row['state']}{shown}"
              + (f", own job {row['own_job']}" if row["own_job"] else "")
              + f"  wait {'armed' if row['wait_armed'] else 'none'}"
              + "".join(f"  [{mark}]" for mark in row["marks"]))
        if row["parent"]:
            print(f"  parent: {row['parent']} (depth {row['depth']})")
        if row["guard"] == "none":
            print(f"  guard: none (adopted with {ctx.TOOL} adopt: no exec-time guard in its pane)")
        if row["branch"]:
            print(f"  branch: {row['branch']}")
        if isinstance(row["fallback"], dict):
            print(f"  route: {fallback_text(row['role'], row['fallback'])}")
        if row["allow"] or row["allow_changed"]:
            changed = (f" (changed {time.strftime('%Y-%m-%d %H:%M', time.localtime(row['allow_changed']))} by "
                       f"{ctx.TOOL} allow)") if row["allow_changed"] else ""
            print(f"  allow: {','.join(row['allow']) or 'none'}{changed}")
        if row["result_file"]:
            print(f"  result: {row['result_file']}: {row['result']}")
        if row["told"]:
            told = row["told"]
            print(f"  told: {told['kind']} {age(told.get('t'))} via {told.get('via')}"
                  + (f" pid {told['pid']}" if told.get("pid") else "") + f" (event #{told.get('event')}, "
                  f"{ctx.TOOL} history {row['lane']})")
        if row["owed"]:
            print(f"  not told yet: {', '.join(row['owed'])}" + ("" if row["wait_armed"] else " (no wait armed)"))
        print(f"  last: {row['last_event'] or '(no log)'}")
        if row["jobs"]:
            print(f"  jobs: {lane_jobs.jobs_line(row['jobs'])}")
        for slot in row["heavy"]:
            print(f"  heavy: slot {slot['slot']}  pid {slot['pid']}  {slot['elapsed_s']}s  {slot['command']}")
        for warning in row["warnings"]:
            print(f"  warning: {warning}")
    for label, report in sorted(heavy.items()):
        if report:
            busy = [slot for slot in report.get("slots") or [] if slot.get("busy")]
            print(f"lane-heavy{' on ' + label if label else ''}: {len(busy)}/{report.get('max')} slots busy, "
                  f"load {report['load'][0]:.1f} on {report.get('cores')} cores (lane-heavy status)")
    for warning in job_warnings:
        print(f"warning: {warning}")
    flagged = [row["lane"] for row in rows if row["warnings"]]
    if flagged:
        print(f"warning: {len(flagged)} lane(s) need you: {', '.join(flagged)} (see each warning above)")
    return 0


def tree_order(shown: list[tuple]) -> list[tuple]:
    """Rows in order, each coordinator lane's own lanes right after it (scope.is_child)."""
    placed: set[str] = set()
    ordered: list[tuple] = []
    for row in shown:
        if row[0] in placed or any(is_child(other[0], other[1].get("pane_id"), row[1]) for other in shown):
            continue
        ordered.append(row)
        placed.add(row[0])
        for child in shown:
            if child[0] not in placed and is_child(row[0], row[1].get("pane_id"), child[1]):
                ordered.append(child)
                placed.add(child[0])
    return ordered + [row for row in shown if row[0] not in placed]


def delivery(marker: dict, fresh: bool, result_file: str | None, situation: Verdict | None) -> tuple[bool, list[str]]:
    """(whether this send's fresh result was told to the coordinator, what it was not told yet), from the
    delivery record (ledger) and the situation now. A told result rewritten since (another digest here) is
    news again; a remote one is judged by the record alone (its file stays there)."""
    told = marker.get("delivered")
    told_result = bool(told)
    if told and told.get("sha256") and result_file and not ctx.MACHINE:
        told_result = digest(Path(result_file)) == told["sha256"]
    owed = ["result"] if fresh and not told_result else []
    kind = situation.kind if situation else None
    if kind == "checkpoint":  # past the cursor: recorded after the last one told
        owed.append("checkpoint")
    elif kind in ("failed", "settled", "quiet") and kind not in reported_of(marker):
        owed.append(kind)
    return told_result, owed


def told_summary(marker: dict) -> dict | None:
    """The last outcome told about this send (the record's `last`), with the told result's wait or watch pid."""
    last = marker.get("last")
    if not isinstance(last, dict) or not last.get("kind"):
        return None
    pid = (marker.get("delivered") or {}).get("pid") if (marker.get("delivered") or {}).get("event") == last.get("event") \
        else None
    return {**last, **({"pid": pid} if pid else {})}


def lane_flags(lane: str, state: str | None, armed: bool, fresh: bool, result_file: str | None,
               sent: float) -> tuple[list[str], list[str]]:
    """The status marks and warnings of a lane that waits for its coordinator or has nothing armed.

    blocked: waiting for input; working or blocked with no armed wait: nothing wakes the
    coordinator; idle or done after a send with no fresh RESULT: line and no wait: it may ask
    in prose or wait on its own job. A state that is unknown or gone flags nothing here.
    """
    rearm = f"{ctx.TOOL} wait {lane}" + (f" --until-file {result_file}" if result_file else "")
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
                   result: str | None, marker: dict, note: str | None = None, answered: dict | None = None, *,
                   listing: ProcessListing | None = None) -> Verdict:
    """The engine's verdict on the lane now, for `status`: a snapshot, so an idle lane counts as past its
    grace (Herdr keeps no state-change time) and nothing counts as reported. Its own job and checkpoints
    are read on its machine, its screen through Herdr there. `answered`: the lane's row of its machine's
    `status-batch` (computed for this pane), whose checkpoints and job stand for the per-lane calls. `listing`:
    the process listing status shares across its lanes here (jobs.ProcessListing)."""
    since = float(marker.get("time") or 0)
    spec = marker.get("checkpoints") if isinstance(marker.get("checkpoints"), dict) else None
    texts: list = []
    if spec:
        with contextlib.suppress(LaneError):
            texts = (batch_answer(answered, "checkpoints") if answered is not None
                     else remote("checkpoints", "--marker", json.dumps(spec), timeout=60) if ctx.MACHINE
                     else checkpoint_news(spec)).get("texts") or []
    job: list = []

    def own() -> Job | None:
        if not job:
            found = None
            if state in SETTLED_STATES and pane:
                with contextlib.suppress(LaneError):
                    if ctx.MACHINE:
                        answer = (batch_answer(answered, "job") if answered is not None
                                  else remote("job", "--pane", pane, "--data", str(since), timeout=60))
                        if answer.get("job"):
                            found = RemoteJob(str(answer["job"]), float(answer.get("age_s") or 0))
                    else:
                        found = own_job(pane, since, listing)
            job.append(found)
        return job[0]

    verdict = judge(Look(state, error, has_file, result if has_file else None, False, list(texts),
                         bool(since), math.inf, frozenset(),
                         lambda: (lane_screen(lane) or [])[-SCREEN_TAIL:], own,
                         failure=note if state in SETTLED_STATES else None, dialog=note if state == "blocked" else None))
    if verdict.job is None and state in SETTLED_STATES:
        verdict.job = own()
    return verdict


def batch_spec(name: str, record: dict) -> dict:
    """What `status-batch` reads for one remote lane: its result file against the send marker, its
    checkpoints past the marker's baseline and its own job in the recorded pane."""
    marker = sent_marker(name)
    checkpoints = marker.get("checkpoints")
    return {"lane": name, "file": record.get("result_file"), "marker": marker or {"time": 0.0},
            **({"checkpoints": checkpoints} if isinstance(checkpoints, dict) else {}),
            "pane": record.get("pane_id"), "since": float(marker.get("time") or 0)}


def machine_batch(specs: list[dict]) -> dict | None:
    """One `status-batch` on the current lane machine; {"unreachable": why} when SSH cannot reach it, None
    when the peer gives no usable answer (the per-lane calls then)."""
    try:
        answer = remote("status-batch", "--data", json.dumps(specs), timeout=60)
    except Unreachable as error:
        return {"unreachable": str(error), "heavy": None, "lanes": {}}
    except LaneError:
        return None
    return answer if answer.get("ok") is True and isinstance(answer.get("lanes"), dict) else None


def batch_row(batch: dict | None, lane: str) -> dict | None:
    """The lane's row of its machine's batch; None without a usable batch (the per-lane calls then)."""
    if batch is None:
        return None
    if batch.get("unreachable"):
        return {"error": batch["unreachable"]}
    row = batch["lanes"].get(lane)
    return row if isinstance(row, dict) else None


def batch_answer(row: dict, op: str) -> dict:
    """One op's answer in a batch row, raising LaneError where the per-lane op would have failed."""
    if row.get("error"):
        raise LaneError(str(row["error"]))
    answer = row.get(op)
    if not isinstance(answer, dict):
        raise LaneError(f"status-batch answered no {op}")
    if answer.get("ok") is False:
        raise LaneError(str(answer.get("error") or f"{op} failed"))
    return answer


class RemoteJob(Job):
    """A job as a lane machine names it (its text only, and its age when the answer gives one)."""

    def __new__(cls, text: str, age_s: float) -> RemoteJob:
        job = super().__new__(cls, 0, "", None, age_s)
        job.text = text
        return job

    def __str__(self) -> str:
        return self.text


def event_line(row: dict) -> str:
    """One event as `history` prints it: time, seq, kind, who and what (never a body)."""
    moment = row.get("t")
    when = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(moment)) if isinstance(moment, (int, float)) else "?"
    ev = str(row.get("ev") or "?")
    who = f"via {row['via']}" + (f" {row['pid']}" if row.get("pid") else "") if row.get("via") else ""
    parts: list[str] = []
    if ev == "start":
        parts.append(f"pane {row.get('pane')} {row.get('kind') or ''} in {row.get('cwd')}".replace("  ", " "))
        if row.get("machine"):
            parts.append(f"on {row['machine']}")
        if isinstance(row.get("fallback"), dict):
            parts.append(fallback_text(row.get("role"), row["fallback"]))
    elif ev == "failed" and isinstance(row.get("quota"), dict):
        parts.append(repr(row.get("line") or ""))
        spent = row["quota"]
        parts.append(f"QUOTA marker {spent.get('key')}" if "until" in spent
                     else f"QUOTA{' ' + spent['key'] if spent.get('key') else ''}, no marker ({spent.get('error')})")
    elif ev == "send":
        parts += [f"result file {row['file']}" if row.get("file") else "no result file",
                  *(["(it already ended with a RESULT: line)"] if row.get("stale") else []),
                  *(["--new-result"] if row.get("new_result") else []), *(["--no-wait"] if row.get("no_wait") else [])]
    elif ev == "armed":
        parts += [f"{row.get('timeout_min')} min"] + ([f"until {row['until_file']}"] if row.get("until_file") else []) \
            + ([f"lanes {','.join(row['lanes'])}"] if row.get("lanes") else [])
    elif ev in ("result", "read"):
        parts.append(repr(row.get("line") or "RESULT:"))
        if row.get("texts"):
            parts.append(f"checkpoints {' | '.join(row['texts'])}")
        if row.get("copy"):
            parts.append(f"copy {row['copy']}")
    elif ev == "ack":
        parts.append(repr(row.get("line") or "RESULT:") + (f" (told in event #{row['of']})" if row.get("of") else ""))
    elif ev == "checkpoint":
        parts.append(" | ".join(row.get("texts") or []) or "(empty)")
    elif ev in ("failed", "quiet"):
        parts.append(repr(row.get("line") or ""))
    elif ev == "job":
        parts.append(f"{row.get('job')}, running {float(row.get('age_s') or 0) / 60:.0f} min")
    elif ev == "ended":
        parts.append(str(row.get("reason")) + (f" ({row['kind']} not delivered: still owed)" if row.get("kind") else ""))
        parts += [f"by {row['replaced_by']}"] if row.get("replaced_by") else []
        parts += [str(row["signal"])] if row.get("signal") else []
        parts += [str(row["detail"])] if row.get("detail") else []
    elif ev == "guard":
        where = f" on {row.get('owner_host') or 'another machine'}" if row.get("mirror") else ""
        parts.append(f"{row.get('guard')} {row.get('mode')}: {row.get('command')} on coordinator {row.get('owner')}"
                     f"{where}'s lane")
    elif ev == "adopt":
        parts.append(f"pane {row.get('pane')} {row.get('kind') or ''}".rstrip()
                     + (f" in {row['cwd']}" if row.get("cwd") else "")
                     + (f", role {row['role']}" if row.get("role") else "")
                     + f", coordinator {row.get('coordinator')}, guard: {row.get('guard') or 'none'} (not restarted)")
    elif ev == "role":
        parts.append(f"{row.get('previous') or '(none)'} -> {row.get('role')}"
                     + (" (SAME VENDOR, owner-approved)" if row.get("same_vendor_approved") else ""))
    elif ev == "handover":
        before = f" (under {row['parent']})" if row.get("parent") else ""
        after = f" (under {row['to_parent']})" if row.get("to_parent") else ""
        parts.append((f"{row.get('side')} lane {row.get('moved')}: " if row.get("side") else "")
                     + f"coordinator {row.get('owner') or '(none)'}{before} -> {row.get('to')}{after}"
                     + (" (--take-over)" if row.get("take_over") else ""))
    elif ev == "take-over":
        parts.append(f"{row.get('command')} --take-over: coordinator {row.get('owner') or '(none)'} -> {row.get('to')}")
    elif ev == "send-failed":
        parts.append(str(row.get("failure") or ""))
    elif ev == "admission":  # a lane_admission warning, or a refusal passed with --force
        if row.get("guard"):
            parts.append(f"{row['guard']} {row.get('mode')}")
        parts.append("; ".join(str(reason) for reason in row.get("over") or []) or "within budget")
        if isinstance(row.get("live"), dict) and "total" in row["live"]:
            live = row["live"]
            parts.append(f"(live {live.get('lanes')} lane(s) + {live.get('coordinators')} coordinator(s) + "
                         f"{live.get('mirrors')} mirrored = {live['total']}, budget {row.get('budget')})")
        if row.get("forced"):
            parts.append(f"started with {row['forced']}")
    elif ev == "close":
        parts.append(f"pane {row.get('pane')}" + (f" on {row['machine']}" if row.get("machine") else "")
                     + ("" if row.get("released") else f": {row.get('failure') or 'not released there'}"))
    if row.get("state") and ev in ("checkpoint", "blocked", "settled", "result", "job"):
        parts.append(f"(lane {row['state']})")
    if row.get("machine") and ev not in ("start", "close"):
        parts.append(f"on {row['machine']}")
    about = [f"send #{row['send']}" if row.get("send") else "", "stale send" if row.get("stale") and ev != "send" else "",
             f"by {row['by']}" if row.get("by") else ""]
    tail = ", ".join(item for item in about if item)
    return "  ".join(item for item in (when, f"#{row.get('seq')}", ev, who, " ".join(parts),
                                         f"({tail})" if tail else "") if item)


def history(lane: str, every: bool, as_json: bool, lines: int) -> int:
    """`lane history`: the lane's event log on this machine (the coordinator's)."""
    rows = ledger.events(lane)
    if not every:
        rows = ledger.since_start(rows)
    if not rows:
        mirror = state_path(lane, ".mirror")
        if mirror.exists() and not state_path(lane, ".lane").exists():
            host = None
            with contextlib.suppress(OSError, ValueError, AttributeError):
                host = json.loads(mirror.read_text()).get("coordinator_host")
            print(f"{lane}: its history is on its coordinator's machine ({host or 'another machine'}): "
                  f"run {ctx.TOOL} history {lane} there")
            return 0
        if as_json:
            print("[]")
            return 0
        print(f"{lane}: no events recorded here (lanes before {engine()} kept only their log: "
              f"{state_path(lane, '.log')})")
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
