"""`lane watch`: the wait on several lanes."""
from __future__ import annotations

import argparse
import contextlib
import json
import math
import os
import signal
import sys
import threading
import time
from collections.abc import Callable
from pathlib import Path
from queue import Empty, Queue

from mux_shared import lane_env

from . import acks, ctx, lane_jobs, ledger, quota
from .checkpoints import checkpoint_text, urgent_kinds
from .config import (
    ASYNC_REFUSAL, CHECKPOINT_EXIT, CHECKPOINT_PATTERN, IDLE_GRACE_S, LANE_NAME, NOT_ARMED_EXIT, REMOTE_WATCH_SLACK_S, REPLACED_EXIT, STOPPED_FLUSH_TIMEOUT_S, WATCH_POLL_S,
    WATCH_REMOTE_POLL_S, WATCH_TICK_S,
)
from .ctx import CURRENT
from .errors import LaneError, Unreachable
from .backend import lane_backend, launcher_label, named
# Both backends now: backend.named() imports one on its first use, which must not fall inside a wait loop.
from . import backend_herdr, backend_rex  # noqa: F401
from .events import EventsUnavailable, Waker
from .following import COALESCE_S, MULTI_LANE_COALESCE_S, Held, follow_events, reconcile
from .forwarding import any_forwarded, fan_out_watch
from .engine import (
    ONCE, SETTLED_STATES, Tracker, Verdict, reported_of, result_unsettled_of, save_reported,
)
from .kinds import Outcome
from .processes import async_list, detach, own_group, replace_watch, running_watch, wake, watch_replaced_by
from .remote import remote
from .results import lane_result, result_step
from .state import (
    digest, lane_record, log, mark_seen, notify, recorded_result_file, replace_file, save_checkpoints, sent_marker,
    set_machine, state_path, try_locked, write_json,
)
from .texts import DIALOG_RULE, engine

STOP_SIGNALS = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)


def watch_name() -> str:
    """How a watch's messages begin: "Herdr watch" or "Rex watch" for `lane` on Herdr or Rex (its launcher's
    backend), "lane watch" for `lane` with no backend chosen (watching recorded lanes of either)."""
    return "lane watch" if ctx.LAUNCHER_BACKEND is None else f"{launcher_label()} watch"


def watch_spec(lane: str) -> dict:
    """What a watch judges a lane by, read from its send marker and start record (sent to a lane's machine)."""
    marker = sent_marker(lane)
    spec = marker.get("checkpoints") if isinstance(marker.get("checkpoints"), dict) else None
    file = recorded_result_file(lane)
    delivered = marker.get("delivered") if isinstance(marker.get("delivered"), dict) else None
    return {"lane": lane, "file": str(file) if file else None,
            "marker": {**{key: marker.get(key) for key in ("time", "file", "sha256")},
                       **({"delivered": delivered} if delivered else {}),
                       "reported": sorted(reported_of(marker))},
            "result_unsettled": result_unsettled_of(marker),
            "checkpoints": spec or {"lane": lane, "file": None, "pattern": CHECKPOINT_PATTERN, "log": 0, "lines": 0},
            "baseline": spec is None, "notice": True}


def spec_tracker(spec: dict) -> Tracker:
    """A watch's tracker of one lane on this machine: a result delivered before is complete, not news, and
    an idle lane is owed nothing before its first send. With no baseline from a send, the checkpoints
    there now are the baseline."""
    marker = {**(spec.get("marker") or {"time": 0.0}), "checkpoints": spec.get("checkpoints")}
    unsettled = (bool(spec["result_unsettled"]) if "result_unsettled" in spec
                 else result_unsettled_of(marker))
    tracker = Tracker(spec["lane"], Path(spec["file"]).expanduser() if spec.get("file") else None, marker,
                      owed=bool((spec.get("marker") or {}).get("time")), once_seen=True,
                      quiet_s=spec.get("quiet_s") if isinstance(spec.get("quiet_s"), (int, float)) else None,
                      idle_s=spec.get("idle_s") if isinstance(spec.get("idle_s"), (int, float)) else None,
                      notice=bool(spec.get("notice")), result_unsettled=unsettled)
    if spec.get("baseline"):
        tracker.baseline()
    return tracker


def lane_row(tracker: Tracker, verdict: Verdict, now: float) -> dict:
    """A lane's judged observation as one row of `remote poll`: the verdict, the clocks and what the watch
    saves (checkpoint counts, reported outcomes), plus the raw fields it was judged by. A row whose
    verdict ends also lists the lane's mux-jobs here (`jobs`, for the watch's closing Jobs note: read then, never
    a reason to end)."""
    news = tracker.news or {}
    job = verdict.job or (tracker.job() if tracker.state in SETTLED_STATES and verdict.kind != "result" else None)
    return {"lane": tracker.lane, "state": tracker.state, "error": tracker.error,
            "complete": verdict.kind == "result",
            "result": verdict.detail if verdict.kind == "result" and verdict.ends else None,
            "checkpoints": {"log": int(news.get("log") or 0), "lines": int(news.get("lines") or 0),
                            "texts": list(news.get("texts") or []),
                            "kinds": list(news.get("kinds") or []),
                            **({"checkpoint_t": when} if (when := epoch(news.get("checkpoint_t"))) is not None
                               else {})} if tracker.spec else None,
            "job": str(job) if job else None, "job_age_s": job.age_s if job else None,
            "verdict": {"kind": verdict.kind, "ends": verdict.ends, "detail": verdict.detail},
            "quiet_s": tracker.quiet_s(now), "idle_s": tracker.idle_s(now), "reported": sorted(tracker.reported),
            **({"jobs": lane_rows_safe(tracker.lane)} if verdict.ends else {})}


def epoch(value: object) -> float | None:
    """A checkpoint's lane-side time (checkpoints.checkpoint_news, or a lane machine's row) when it is a finite
    Unix epoch, else None (an older lane engine sends none)."""
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
        return None
    return float(value)


def lane_rows_safe(lane: str) -> list[dict]:
    try:
        return lane_jobs.lane_rows(lane)
    except OSError:
        return []


def poll_lanes(specs: list) -> list[dict]:
    """`remote poll`: each lane of this machine judged once (engine), as rows (lane_row)."""
    rows = []
    for spec in specs if isinstance(specs, list) else []:
        if not isinstance(spec, dict) or not LANE_NAME.fullmatch(str(spec.get("lane") or "")):
            continue
        tracker = spec_tracker(spec)
        tracker.refresh()
        rows.append(lane_row(tracker, tracker.judge(), time.monotonic()))
    return rows


def follow_here(trackers: list[Tracker], deadline: float, alive: Callable[[], bool] | None = None,
                stop: Callable[[], bool] | None = None, tick: float | None = None,
                bus: bool = True, held: Held | None = None,
                linger: float = COALESCE_S) -> tuple[list[tuple[Tracker, Verdict]], str | None, str | None]:
    """This machine's lanes followed until one ends: on the event bus (following.follow_events, on the `held`
    subscription when given), else (no module, socket or method; or `bus` False) by polling them every
    WATCH_POLL_S, with no stream (the held one is dropped). Between polls `stop` is asked every `tick` s, at
    once when the held waker is set (without one, every held unwoken_tick s at most). A poll that finds a lane
    ended waits `linger` s (COALESCE_S) for the others, as a wake on the bus does (following.reconcile).
    Returns (the lanes that ended, why it stopped otherwise, why the event bus was not used)."""
    unavailable = None
    names = {tracker.backend for tracker in trackers}
    reason = (named(names.pop()).events_unavailable() if len(names) == 1
              else "lanes on more than one multiplexer (Herdr and Rex)")
    if bus and reason is None:
        try:
            found, error = follow_events(trackers, deadline, alive, stop=stop, tick=tick, held=held, linger=linger)
            return found, error, None
        except EventsUnavailable as error:
            unavailable = str(error)
    else:
        unavailable = reason if bus else None
    if held is not None:
        held.close()  # polled: no stream
    waker = held.waker if held is not None else None
    # Without a waker a machine's news is seen only between pauses: the held unwoken tick bounds them.
    step = (tick if waker is not None or held is None else held.tick(tick)) or WATCH_POLL_S
    while True:
        now = time.monotonic()
        for tracker in trackers:
            tracker.refresh()
        found = [(tracker, verdict) for tracker in trackers if (verdict := tracker.judge(now)).ends]
        if found:  # the others' news of the same second too, as on the event bus
            return reconcile(None, trackers, found, min(linger, max(0.0, deadline - now))), None, unavailable
        left = deadline - time.monotonic()
        if left <= 0:
            return [], "timeout", unavailable
        if alive and not alive():
            return [], "coordinator_gone", unavailable
        end = time.monotonic() + min(left, WATCH_POLL_S)
        while time.monotonic() < end:
            if stop and stop():
                return [], "stopped", unavailable
            pause = max(0.0, min(end - time.monotonic(), step))
            if waker is not None:
                waker.wait(pause)
            else:
                time.sleep(pause)


def checkpoint_target(spec: object) -> tuple:
    """What a checkpoint baseline counts: the lane's log (and the file and pattern a send marker of an older
    engine may carry)."""
    spec = spec if isinstance(spec, dict) else {}
    return spec.get("lane"), spec.get("file"), spec.get("pattern")


def row_verdict(row: dict) -> Verdict:
    """A row's verdict, as the lane's machine judged it (lane_row; Watch.worker refuses a row without one)."""
    given = row["verdict"]
    return Verdict(Outcome.of(given.get("kind")), bool(given.get("ends")), given.get("detail"))


def valid_row(row: object) -> bool:
    """Whether a `remote lanes` row carries the verdict and the reported outcomes lane_row gives."""
    return (isinstance(row, dict) and isinstance(row.get("verdict"), dict)
            and Outcome.of(row["verdict"].get("kind")) is not None and isinstance(row.get("reported"), list))


class Watch:
    """`lane watch`: the lanes, where each runs, and what the coordinator is told about them.

    `coalesce_s` is its batch window (`--coalesce-s`, LANE_WATCH_COALESCE_S, else default_window: 30 s over
    two or more lanes, COALESCE_S over one): a wake waits at most COALESCE_S for the other lanes' news
    (following.reconcile); when everything it found is summary checkpoints the watch holds them (`pending`)
    for the rest of the window, counted from that wake, and goes on following every lane, reporting them
    together at its end (or the watch's deadline). Any other event (a question or alert checkpoint, a result,
    a blocked, failed or gone lane, a job notice, settled or quiet) ends the hold at once, with everything
    held. Each checkpoint event a hold delayed gets `held_s` in the ledger: how long the hold lasted."""

    def __init__(self, lanes: list[str], minutes: float, coalesce_s: float = COALESCE_S, rearm: str = "") -> None:
        self.lanes = list(dict.fromkeys(lanes))
        self.minutes = minutes
        self.deadline = time.monotonic() + minutes * 60
        self.linger = min(COALESCE_S, coalesce_s)  # a wake's wait for the others' news
        self.batch_s = max(0.0, coalesce_s - self.linger)  # the hold of summary checkpoints after it
        self.rearm = rearm  # the re-arm command's extra options (an explicit --coalesce-s)
        self.pending: list[tuple[str, str]] = []  # the events held (summary checkpoints), in order
        self.hold_until: float | None = None  # when the hold ends (None: nothing held)
        self.hold_start: float | None = None  # when the hold began (the first wake's events taken)
        self.staged: list[dict] = []  # the ledger fields of the events told since the last hold
        self.delayed: list[dict] = []  # ...and of those a hold delayed (`held_s` once it ends)
        self.urgent = False  # an event that ends the hold at once was taken
        # A remote lane's checkpoint counts told in this watch (held), with the send and target they count for.
        self.baselines: dict[str, tuple[float, tuple, dict]] = {}
        self.resumes: list[threading.Event] = []  # machine threads stopped on held rows
        self.notes: list[str] = []
        self.dropped: set[str] = set()
        self.unreachable: set[str] = set()
        self.trackers: dict[str, Tracker] = {}  # lanes of this machine
        self.clocks: dict[str, tuple[float, float]] = {}  # a remote lane's quiet_s and when it was read
        self.idle: dict[str, tuple[float, float]] = {}  # ...and its idle_s
        self.waker: Waker | None = None  # a machine's thread sets it with its news: the local follow wakes at once
        with contextlib.suppress(OSError):  # no descriptor left: the follow keeps its short tick instead
            self.waker = Waker()
        self.held = Held(self.waker)  # this machine's lanes: one subscription across rounds and sends
        self.told: list[tuple[str, str, str | None, str]] = []  # (lane, kind, state, summary line), in order
        self.lines: dict[str, str] = {}  # each lane's own event message, for its .log
        # A told lane's machine label and, from a lane machine's row, its mux-jobs there (the Jobs note).
        self.where: dict[str, str] = {}
        self.jobs: dict[str, list] = {}

    def groups(self) -> dict[str, list[str]]:
        """The lanes still recorded, by machine label ("" here); lanes without a start record are dropped."""
        groups: dict[str, list[str]] = {}
        for lane in self.lanes:
            record = lane_record(lane) if state_path(lane, ".lane").exists() else {}
            if not record:
                if lane not in self.dropped:
                    self.dropped.add(lane)
                    self.trackers.pop(lane, None)
                    self.notes.append(f"{lane}: no start record here (closed, or never started here): dropped")
                continue
            groups.setdefault(record.get("machine") or "", []).append(lane)
        return groups

    def tracker(self, lane: str) -> Tracker:
        """This machine's lane, followed across polls and events; a new send starts a new tracker."""
        tracker = self.trackers.get(lane)
        if tracker is None or tracker.since != float(sent_marker(lane).get("time") or 0):
            spec = watch_spec(lane)
            tracker = self.trackers[lane] = spec_tracker(spec)
            if spec["baseline"]:  # no baseline from a send: this watch sets it, later checkpoints count
                save_checkpoints(lane, tracker.spec)
        return tracker

    def remote_specs(self, group: list[str]) -> list[dict]:
        specs = []
        now = time.monotonic()
        for lane in group:
            spec = watch_spec(lane)
            if lane in self.clocks:
                quiet, read = self.clocks[lane]
                spec["quiet_s"] = quiet + (now - read)
            if lane in self.idle:
                idle, read = self.idle[lane]
                spec["idle_s"] = idle + (now - read)
            told = self.baselines.get(lane)
            current = spec["checkpoints"]
            # Held checkpoints of this same send and target: only later ones are news (a newer send keeps its own).
            if told and not spec["baseline"] and told[:2] == (float(spec["marker"].get("time") or 0),
                                                               checkpoint_target(current)):
                counts = told[2]
                spec["checkpoints"] = {**current, "log": max(int(current.get("log") or 0), int(counts.get("log") or 0)),
                                       "lines": max(int(current.get("lines") or 0), int(counts.get("lines") or 0))}
            specs.append(spec)
        return specs

    def take_rows(self, label: str, specs: list[dict], rows: list) -> list[tuple[str, str]]:
        """A lane machine's rows: keep their clocks, baselines and reported outcomes, and report what ends."""
        events = []
        now = time.monotonic()
        set_machine(lane_record(specs[0]["lane"]) if specs else {})
        try:
            for spec, row in zip(specs, rows):
                if not isinstance(row, dict):
                    continue
                lane = spec["lane"]
                if isinstance(row.get("quiet_s"), (int, float)):
                    self.clocks[lane] = (float(row["quiet_s"]), now)
                else:
                    self.clocks.pop(lane, None)
                if isinstance(row.get("idle_s"), (int, float)):
                    self.idle[lane] = (float(row["idle_s"]), now)
                else:
                    self.idle.pop(lane, None)
                verdict = row_verdict(row)
                news = row.get("checkpoints") or {}
                counts = {**spec["checkpoints"], "log": int(news.get("log") or 0), "lines": int(news.get("lines") or 0)}
                if spec["baseline"]:  # this watch's baseline: later checkpoints count
                    save_checkpoints(lane, counts)
                reported = {str(kind) for kind in row["reported"]}
                tells = verdict.ends and not (spec["baseline"] and verdict.kind == "checkpoint")
                # The outcome reported once is saved with its event, once the coordinator has it.
                save_reported(lane, float(spec["marker"].get("time") or 0),
                              reported - {verdict.kind} if tells and verdict.kind in ONCE else reported)
                if row.get("error") and verdict.kind == "error":
                    self.notes.append(f"{lane}: {row['error']}")
                if tells and isinstance(row.get("jobs"), list):
                    self.jobs[lane] = [job for job in row["jobs"] if isinstance(job, dict)]
                if tells:
                    if verdict.kind in ("checkpoint", "result"):
                        # A held checkpoint is not asked for again (for this send and target only).
                        self.baselines[lane] = (float(spec["marker"].get("time") or 0),
                                                checkpoint_target(spec["checkpoints"]), counts)
                    events.append(self.event(lane, label, spec.get("file"), spec["marker"], verdict,
                                             row.get("state"), list(news.get("texts") or []),
                                             (row.get("job"), row.get("job_age_s"), row.get("idle_s")),
                                             reported=reported,
                                             checkpoints=counts if verdict.kind in ("checkpoint", "result") else None,
                                             kinds=news.get("kinds"), checkpoint_t=news.get("checkpoint_t")))
        finally:
            set_machine({})
        return events

    def local_events(self, found: list[tuple[Tracker, Verdict]]) -> list[tuple[str, str]]:
        """This machine's lanes that ended: their baselines, reported outcomes and events."""
        events = []
        for tracker, verdict in found:
            news = tracker.news or {}
            counts = None
            if verdict.kind in ("checkpoint", "result") and tracker.spec:
                counts = {**tracker.spec, "log": int(news.get("log") or 0), "lines": int(news.get("lines") or 0)}
                tracker.spec = dict(counts)  # a held checkpoint is no news again
                # ...but it may have shadowed the lane's state (a checkpoint outranks blocked, gone, failed...):
                # judged again at the next round's start, so a hold never delays or hides it.
                tracker.fresh = True
            # The outcome reported once is saved with its event, once the coordinator has it.
            save_reported(tracker.lane, tracker.since, tracker.reported - ({verdict.kind} & ONCE))
            job = (str(verdict.job), verdict.job.age_s, tracker.idle_s(time.monotonic())) if verdict.job else None
            events.append(self.event(tracker.lane, "", str(tracker.path) if tracker.path else None, tracker.marker,
                                     verdict, tracker.state, list(news.get("texts") or []), job,
                                     reported=set(tracker.reported), checkpoints=counts, kinds=news.get("kinds"),
                                     checkpoint_t=news.get("checkpoint_t")))
        return events

    def event(self, lane: str, label: str, file: str | None, marker: dict, verdict: Verdict, state: str | None,
              texts: list, job: tuple | None = None, reported: set[str] | None = None,
              checkpoints: dict | None = None, kinds: object = None,
              checkpoint_t: object = None) -> tuple[str, str]:
        """What the coordinator reads about one lane's outcome, staged for the lane's event log (ledger). Any
        but a checkpoint of summaries only (`kinds`; none from an older lane engine) ends a hold at once."""
        kind, message = self.message(lane, label, file, marker, verdict, state, texts, job)
        if kind != "checkpoint" or urgent_kinds(kinds):
            self.urgent = True
        spent: dict = {}
        if kind == "failed":  # a quota error: its marker here (the coordinator's), its recovery
            more, spent = quota.on_failure(lane, verdict.detail, "watch")
            message += more
        self.lines[lane] = message
        self.where[lane] = label
        self.told.append((lane, kind, state, self.summary_line(lane, label, kind, verdict, state)))
        fields: dict = {"state": state, "machine": label or None, "reported": reported, "checkpoints": checkpoints}
        if kind == "checkpoint":
            given = [str(item) for item in kinds] if isinstance(kinds, list) else None
            fields.update(kinds=given or None, checkpoint_t=epoch(checkpoint_t))
        if kind == "result":
            sha = None if label or not file else digest(Path(file))
            fields.update(line=verdict.detail, sha256=sha, file=file, texts=texts or None,
                          copy=str(state_path(lane, ".result.md")) if label else None,
                          delivered={"line": verdict.detail, "sha256": sha, "state": state, "file": file})
        elif kind == "checkpoint":
            fields.update(texts=texts)
        elif kind in ("failed", "quiet"):
            fields.update(line=verdict.detail, **spent)
        elif kind == "idle-on-job":
            text, age, idle = job or (None, None, None)
            fields.update(job=text, age_s=age, idle_s=idle)
        staged = ledger.tell(lane, "job" if kind == "idle-on-job" else kind, float(marker.get("time") or 0),
                             via="watch", pid=os.getpid(), **fields)
        if staged is not None and kind == "checkpoint":
            self.staged.append(staged)
        return kind, message

    def message(self, lane: str, label: str, file: str | None, marker: dict, verdict: Verdict, state: str | None,
                texts: list, job: tuple | None = None) -> tuple[str, str]:
        """What the coordinator reads about one lane's outcome (a remote result is copied here, marked delivered)."""
        where = f" on {label}" if label else ""
        mux = named(lane_backend(lane)).label  # "Herdr" or "Rex", by the lane's start record
        tool = ctx.TOOL
        kind = verdict.kind
        if kind == "result":
            path = Path(file or "")
            message = (f"{mux} lane {lane}: {path}{where} ends with {verdict.detail[:160]!r} (lane "
                       f"{state or 'unknown'}). {result_step(lane, verdict.detail)}")
            if texts:
                message += f" Checkpoints since the send: {checkpoint_text(texts)}."
            if ctx.MACHINE:
                with contextlib.suppress(LaneError, OSError):
                    text = lane_result(path, marker, text=True).get("text")
                    if text is not None:
                        replace_file(state_path(lane, ".result.md"), text)
                        message += f" Local copy: {state_path(lane, '.result.md')}."
                ctx.SEEN.append((lane, path, dict(ctx.MACHINE)))
            else:
                ctx.SEEN.append((lane, path, None))
            return kind, message
        if kind == "checkpoint":
            return kind, f"{mux} lane {lane}{where}: CHECKPOINT {checkpoint_text(texts)} (still {state or 'unknown'})."
        if kind == "blocked":
            dialog = f" The dialog says: {verdict.detail[:300]!r}." if verdict.detail and verdict.detail != "blocked" else ""
            return kind, (f"{mux} lane {lane}{where} is blocked (a dialog or question):{dialog} read it in full "
                          f"({tool} read {lane}): {DIALOG_RULE}. It ends every watch until then.")
        if kind == "gone":
            return kind, (f"{mux} lane {lane}{where}: no agent in its pane (its harness exited or the pane closed): "
                          f"read its result, then {tool} close {lane}.")
        if kind == "failed":
            before = f" before {file} ended with a RESULT: line" if file else ""
            return kind, (f"{mux} lane {lane}{where} settled on a harness error{before}: {(verdict.detail or '')[:200]!r}. "
                          f"Read its pane first ({tool} read {lane}); fix the cause or report it, then send again.")
        if kind == "idle-on-job":
            text, age, idle = job or (None, None, None)
            missing = f"without a RESULT: line in {file}" if file else "without settling"
            return kind, (f"{mux} lane {lane}{where}: JOB NOTICE: {state} for {float(idle or 0) / 60:.0f} min on its "
                          f"own background job {text}, running {float(age or 0) / 60:.0f} min, {missing}. Not settled, "
                          f"reported once per send: read its pane ({tool} read {lane}); if it still needs that "
                          "job, re-arm; if it waits on nothing (a stray watcher or dev server), answer or tell it to "
                          "stop the job.")
        if kind == "settled":
            if file:
                return kind, (f"{mux} lane {lane}{where} settled: {state}, with no background job of its own "
                              f"(its result in {file} was already delivered while it was working). Read its pane "
                              f"({tool} read {lane}) or close it ({tool} close {lane}).")
            return kind, (f"{mux} lane {lane}{where} settled: {state}, with no background job of its own (no result "
                          f"file to check: it reports in its pane or checkpoints). Read its pane ({tool} read "
                          f"{lane}).")
        # quiet
        tail = f"; its screen ends with {verdict.detail[:200]!r}" if verdict.detail else ""
        return kind, (f"{mux} lane {lane}{where} has been {state} for {IDLE_GRACE_S / 60:g} min without a RESULT: "
                      f"line in {file} and without a background job of its own{tail}: read its pane "
                      f"({tool} read {lane}).")

    def worker(self, label: str, group: list[str], machine: dict, queue: Queue) -> None:
        """One lane machine, in its own thread: one event-driven `lane remote lanes` call held there until an
        outcome or the deadline. Posts (label, what, ...) for the main thread, which alone writes state."""
        while True:
            left = self.deadline - time.monotonic()
            if left <= 0:
                return
            specs = self.remote_specs(group)
            try:
                answer = remote("lanes", "--lane", ",".join(group), "--data", json.dumps(specs),
                                "--timeout-ms", str(max(1, round(left * 1000))),
                                timeout=left + REMOTE_WATCH_SLACK_S, machine=machine)
                rows = answer.get("lanes")
                if not isinstance(rows, list) or not all(valid_row(row) for row in rows):
                    raise LaneError(f"{engine()} on {label} answered no lanes: sync the mux component there")
            except Unreachable as error:
                self.post(queue, (label, "unreachable", str(error)))
                time.sleep(min(WATCH_REMOTE_POLL_S, max(0.0, self.deadline - time.monotonic())))
                continue
            except LaneError as error:
                self.post(queue, (label, "fatal", str(error)))
                return
            resume = threading.Event()  # set by the main thread once it has taken these rows without an event
            self.post(queue, (label, "rows", specs, rows, resume))
            resume.wait()

    def post(self, queue: Queue, item: tuple) -> None:
        """A machine's thread's message for the main thread, which wakes at once (not at its tick)."""
        queue.put(item)
        if self.waker is not None:
            self.waker.set()

    def handle(self, item: tuple) -> list[tuple[str, str]]:
        """One message of a machine's thread: its rows judged into events, or a note."""
        label, what = item[0], item[1]
        if what == "rows":
            self.unreachable.discard(label)
            specs, rows = item[2], item[3]
            kept = [(spec, row) for spec, row in zip(specs, rows) if spec["lane"] not in self.dropped]
            events = self.take_rows(label, [spec for spec, _ in kept], [row for _, row in kept])
            if not events:
                item[4].set()  # nothing to report: that machine's thread carries on
            else:
                self.resumes.append(item[4])  # it carries on only if these events are held
            return events
        if what == "unreachable":
            if label not in self.unreachable:
                self.unreachable.add(label)
                self.notes.append(item[2])
        elif what == "note":
            self.notes.append(item[2])
        elif what == "fatal":
            raise LaneError(item[2])
        return []

    def signature(self, local: list[str]) -> tuple:
        """What changes when a lane is started, closed or sent to: its records' stats (nothing is read)."""
        rows: list[tuple | None] = []
        for lane, suffix in [(lane, ".lane") for lane in self.lanes] + [(lane, ".sent") for lane in local]:
            try:
                info = state_path(lane, suffix).stat()
                rows.append((info.st_ino, info.st_mtime_ns, info.st_size))
            except OSError:
                rows.append(None)
        return tuple(rows)

    def run(self) -> tuple[str, int]:
        """Follow the lanes until the first event: this machine's on the event bus (one subscription, held across
        rounds), each other machine through one held remote call (threads): (message, exit)."""
        try:
            return self.rounds()
        finally:
            self.held.close()
            if self.waker is not None:
                self.waker.close()

    def rounds(self) -> tuple[str, int]:
        queue: Queue = Queue()
        workers: set[str] = set()
        bus = True
        while True:
            if self.pending and self.hold_until is not None and time.monotonic() >= self.hold_until:
                return self.ended(self.pending)
            groups = self.groups()
            if not groups:
                if self.pending:
                    return self.ended(self.pending)
                return (f"{watch_name()}: no recorded lane left to watch. " + "; ".join(self.notes)), 0
            for label, group in groups.items():
                if label and label not in workers:
                    workers.add(label)
                    record = lane_record(group[0])
                    machine = {"label": record["machine"], "target": record.get("target") or ""}
                    threading.Thread(target=self.worker, args=(label, group, machine, queue), daemon=True).start()
            try:
                events = self.drain(queue, bool(self.pending))
            except LaneError as error:
                self.lines.clear()  # nothing was told: each lane's .log gets the error, not an untold event
                if ctx.TOLD is not None:  # outcomes taken before it are not in this message: still owed
                    ledger.flush(False)
                    ledger.stage()
                return f"{watch_name()}: {error}. Its lanes are not watched; nothing else was done.", 1
            if (events or self.urgent) and (ending := self.batch(events)) is not None:  # urgent: a fatal note
                return ending
            left = self.until() - time.monotonic()
            if left <= 0:
                return self.ended(self.pending) if self.pending else self.timed_out()
            local = groups.get("")
            if not local:
                self.held.close()  # no lane here left: its stream would only queue every block's events
                with contextlib.suppress(Empty):
                    queue.put(queue.get(timeout=left))
                continue
            trackers = [self.tracker(lane) for lane in local]
            sends = {tracker.lane: tracker.since for tracker in trackers}
            seen = [self.signature(local)]

            def changed() -> bool:  # a message from a machine, a lane closed or sent to: start over
                if not queue.empty():
                    return True
                now = self.signature(local)  # the records are read again only when their stats changed
                if now == seen[0]:
                    return False
                seen[0] = now
                return (self.groups().get("") != local
                        or any(float(sent_marker(lane).get("time") or 0) != since for lane, since in sends.items()))

            # A stream the waker cannot wake (an older herdr_events copy) keeps the short tick for a machine's news.
            self.held.unwoken_tick = 1.0 if workers else 2.0
            found, error, unavailable = follow_here(trackers, self.until(), stop=changed, tick=WATCH_TICK_S,
                                                    bus=bus, held=self.held, linger=self.linger)
            if unavailable and bus:
                bus = False
                for lane in local:
                    log(state_path(lane, ".log"), f"watch: no {named(lane_backend(lane)).label} events "
                                                  f"({unavailable}); polling every {WATCH_POLL_S:g} s")
            if error == "the lane pane kept moving":
                bus = False
                self.notes.append(f"{', '.join(local)}: {error}; polled from then on")
            ending = {id(tracker) for tracker, _ in found}  # local_events saves theirs with their events
            for tracker in trackers:
                if id(tracker) not in ending:
                    save_reported(tracker.lane, tracker.since, tracker.reported)
                if tracker.error and tracker.error != "agent_not_found" and not found:
                    self.notes.append(f"{tracker.lane}: {tracker.error}")
            if found:
                events = self.local_events(found)
                events += self.drain(queue, True)
                if (ending := self.batch(events)) is not None:
                    return ending
                continue
            if error == "timeout" and not self.pending:
                return self.timed_out()

    def drain(self, queue: Queue, taken: bool) -> list[tuple[str, str]]:
        """The machines' messages queued: their events. A machine's fatal error raises LaneError, unless events
        were `taken` (held, or this machine's this round): then it is noted and ends the hold with them."""
        events: list[tuple[str, str]] = []
        while not queue.empty():
            try:
                events += self.handle(queue.get())
            except LaneError as error:
                if not taken:
                    raise
                self.notes.append(f"{error}: its lanes are not watched")
                self.urgent = True
        return events

    def until(self) -> float:
        """Where this round's follow ends: the watch's deadline, or the end of a hold before it."""
        return self.deadline if self.hold_until is None else min(self.deadline, self.hold_until)

    def batch(self, events: list[tuple[str, str]]) -> tuple[str, int] | None:
        """Take a round's events: the watch's end (every event held so far and these) when one of them is urgent,
        the window is shorter than a wake's linger or the hold is over; else None, holding them (its machines'
        threads carry on: their held checkpoints are no news again)."""
        self.pending += events
        now = time.monotonic()
        if self.hold_until is None:
            self.hold_until = now + self.batch_s
            self.hold_start = now
        if self.urgent or now >= self.until():
            return self.ended(self.pending)
        self.delayed += self.staged  # held: these wait for the hold's end
        self.staged = []
        resumes, self.resumes = self.resumes, []
        for resume in resumes:
            resume.set()
        return None

    @staticmethod
    def summary_line(lane: str, label: str, kind: str, verdict: Verdict, state: str | None) -> str:
        """One event in the watch's closing summary: the lane, its outcome and what to run."""
        where = f" on {label}" if label else ""
        tool = ctx.TOOL
        if kind == "result":
            return (f"{lane}{where}: result {(verdict.detail or '')[:120]!r} (lane {state or 'unknown'}): "
                    f"{tool} result {lane}")
        if kind == "checkpoint":
            return f"{lane}{where}: checkpoint (still {state or 'unknown'})"
        if kind in ("blocked", "quiet", "idle-on-job"):
            return f"{lane}{where}: {'job notice' if kind == 'idle-on-job' else kind}: {tool} read {lane}"
        if kind == "failed":
            return f"{lane}{where}: failed {(verdict.detail or '')[:80]!r}: {tool} read {lane}"
        if kind == "gone":
            return f"{lane}{where}: gone: {tool} close {lane}"
        return f"{lane}{where}: settled ({state or 'unknown'})"

    def ended(self, events: list[tuple[str, str]]) -> tuple[str, int]:
        """Every event, then the closing block: the summary, the results still unacknowledged on
        the coordinator's other lanes (delivery records only) and the re-arm without the lanes that settled
        with their result or are gone."""
        if self.delayed and self.hold_start is not None:  # what a hold delayed: how long it lasted
            held_s = round(max(0.0, time.monotonic() - self.hold_start), 3)
            for fields in self.delayed:
                fields["held_s"] = held_s
            self.delayed = []
        tail = f" ({'; '.join(self.notes)})" if self.notes else ""
        text = "\n".join(message for _, message in events) + tail
        told = {lane for lane, *_ in self.told}
        settled = {lane for lane, kind, state, _ in self.told
                   if kind in ("settled", "gone") or (kind == "result" and state in SETTLED_STATES)}
        others = [lane for lane in self.lanes if lane not in self.dropped and lane not in settled
                  and (lane in told or not acks.finished(lane, sent_marker(lane)))]
        text += f"\nSummary ({len(self.told)} event{'s' if len(self.told) != 1 else ''}):"
        text += "".join(f"\n  {line}" for *_, line in self.told)
        if note := self.jobs_note():
            text += f"\n{note}"
        waiting = acks.pending(told)
        text += "\nPending unacked:" + (" none" if not waiting else "".join(f"\n  {line}" for line in waiting))
        if others:
            text += f"\nRe-arm: {ctx.TOOL} watch {' '.join(others)} --timeout-min {self.minutes:g}{self.rearm}"
        else:
            text += (f"\nRe-arm: nothing left to watch (every lane settled or is gone): read the results, then close "
                     f"the accepted lanes ({ctx.TOOL} close <lane>).")
        return text, CHECKPOINT_EXIT if all(kind in ("checkpoint", "idle-on-job") for kind, _ in events) else 0

    def jobs_note(self) -> str:
        """The closing summary's passive Jobs line: each told lane's mux-jobs on its machine, read now here (a
        lane machine's: from its row), "" when none has any. Job events never wake a watch."""
        parts = []
        for lane in dict.fromkeys(lane for lane, *_ in self.told):
            label = self.where.get(lane, "")
            rows = self.jobs.get(lane) if label else lane_rows_safe(lane)
            if rows:
                parts.append(f"{lane}{f' on {label}' if label else ''}: {lane_jobs.jobs_line(rows)}")
        return f"Jobs: {' | '.join(parts)}" if parts else ""

    def timed_out(self) -> tuple[str, int]:
        for lane in self.lanes:
            if lane not in self.dropped:
                ledger.note(lane, "ended", reason="timeout", via="watch", pid=os.getpid())
        tail = f" ({'; '.join(self.notes)})" if self.notes else ""
        return (f"{watch_name()}: no event from {', '.join(lane for lane in self.lanes if lane not in self.dropped)} in "
                f"{self.minutes:g} min{tail}. Inspect them ({ctx.TOOL} status), then re-arm or report."), 0


def default_window(lanes: list[str]) -> float:
    """A watch's batch window without --coalesce-s or LANE_WATCH_COALESCE_S: MULTI_LANE_COALESCE_S (30 s) over
    two or more lanes, COALESCE_S (1 s) over one."""
    return MULTI_LANE_COALESCE_S if len(set(lanes)) > 1 else COALESCE_S


def watch_window(lanes: list[str]) -> float:
    """This watch's batch window: ctx.WATCH_COALESCE_S when given, else default_window."""
    return default_window(lanes) if ctx.WATCH_COALESCE_S is None else ctx.WATCH_COALESCE_S


def watch(lanes: list[str], minutes: float) -> tuple[str, int]:
    """`lane watch`: until the first event of any lane, summary checkpoints batched up to watch_window:
    (message, exit); each lane's own event message in ctx.WATCH_LINES (for its .log)."""
    running = Watch(lanes, minutes, watch_window(lanes), ctx.WATCH_REARM)
    ctx.WATCH_LINES = running.lines
    return running.run()


def coalesce_window(given: float | None, parser: argparse.ArgumentParser) -> tuple[float | None, str]:
    """The watch's batch window: --coalesce-s, else LANE_WATCH_COALESCE_S, else None (default_window, by the
    lanes); a finite number of seconds >= 0 (else exit 2). With the re-arm command's extra options: an
    explicit --coalesce-s is kept."""
    if given is not None:
        source, value = "--coalesce-s", given
    else:
        raw = (lane_env("WATCH_COALESCE_S") or "").strip()
        if not raw:
            return None, ""
        source = "LANE_WATCH_COALESCE_S"
        try:
            value = float(raw)
        except ValueError:
            parser.error(f"{source} must be a number of seconds, not {raw!r}")
    if not math.isfinite(value) or value < 0:
        parser.error(f"{source} must be a finite number of seconds >= 0, not {value:g}")
    return value, (f" --coalesce-s {value:g}" if given is not None else "")


def watch_refusal(lanes: list[str], minutes: float) -> str | None:
    """Why this watch must not arm (acks.refusal): its pruned re-arm keeps the --timeout-min."""
    return acks.refusal(lanes, "watch", lambda active: (f"{ctx.TOOL} watch {' '.join(active)} --timeout-min {minutes:g}"
                                                         f"{ctx.WATCH_REARM}"))


def watch_owner(thread: str | None = None) -> str | None:
    """Coordinator identity for watch replacement: its pane (HERDR_PANE_ID / REX_BLOCK), else Codex thread."""
    return ledger.coordinator_pane() or (f"thread:{thread}" if thread else None)


def watch_main(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """`lane watch` in the caller's mode: foreground (Claude Code, Pi, Antigravity) or detached
    with a Codex wake, like `wait`. Each lane's <lane>.watch names it while it runs (status, laneguard)."""
    if args.timeout_min <= 0:
        parser.error("--timeout-min must be positive")
    ctx.WATCH_COALESCE_S, ctx.WATCH_REARM = coalesce_window(args.coalesce_s, parser)
    bad = [lane for lane in args.lanes if not LANE_NAME.fullmatch(lane)]
    if bad:
        parser.error(f"watch takes lane names, not {', '.join(bad)}")
    if not args.foreground and not args.thread:
        args.thread = os.environ.get("CODEX_THREAD_ID")
        args.foreground = not args.thread and bool(os.environ.get("CLAUDE_CODE_SESSION_ID"))
    if not args.foreground and not args.thread:
        parser.error("no Codex thread: run it from a Codex shell command or pass --thread; "
                     "Claude Code, Pi and Antigravity watch with --foreground")
    lanes = list(dict.fromkeys(args.lanes))
    log_path = state_path(lanes[0], ".log")
    if args.foreground and async_list():
        print(f"{ctx.TOOL} watch: {ASYNC_REFUSAL}", file=sys.stderr)
        notify(f"{ctx.TOOL} watch refused", "It ran as `... &` inside a compound shell command: run it as its own "
               "command.")
        return 1
    # Before anything replaces the running watch: results printed and not acknowledged.
    if (refused := watch_refusal(lanes, args.timeout_min)) is not None:
        print(refused, flush=True)
        for lane in lanes:
            log(state_path(lane, ".log"), f"watch not armed: {refused.splitlines()[0][:300]}")
        return NOT_ARMED_EXIT
    owner = watch_owner(args.thread)
    same_watches: dict[int, list[str]] = {}
    foreign_lanes: set[str] = set()
    for lane in lanes:
        running = running_watch(state_path(lane, ".watch"), lane)
        if not running or running["pid"] == os.getpid():
            continue
        other_by = running.get("by")
        if owner and other_by and other_by == owner:
            same_watches.setdefault(running["pid"], list(running.get("lanes") or [lane]))
        else:
            foreign_lanes.add(lane)
    new_set = set(lanes)
    partial = [(pid, old_lanes) for pid, old_lanes in same_watches.items() if not (set(old_lanes) <= new_set)]
    if partial:
        covered = list(dict.fromkeys(lane for _, old_lanes in partial for lane in old_lanes))
        union = sorted(new_set | set(covered))
        pids = ", ".join(str(pid) for pid, _ in partial)
        union_cmd = f"{ctx.TOOL} watch {' '.join(union)}"
        print(
            f"{ctx.TOOL} watch: refused: your running watch (pid {pids}) already watches {', '.join(covered)}, "
            f"which partially overlaps {', '.join(lanes)} (not a lane result). "
            f"Run the union instead: {union_cmd}",
            file=sys.stderr,
        )
        return 1
    if args.foreground:
        own_group()
    replacement_cmd = f"{ctx.TOOL} watch {' '.join(lanes)}"
    for old_pid, old_lanes in same_watches.items():
        if replace_watch(old_pid, old_lanes, replacement_cmd):
            for lane in old_lanes:
                log(state_path(lane, ".log"), f"watch replaced pid={old_pid} by pid={os.getpid()}")
    if not args.foreground and not detach():
        print(f"armed: {ctx.TOOL} watch {' '.join(lanes)} wakes Codex thread {args.thread} within "
              f"{args.timeout_min:g} min; log {log_path}.")
        return 0
    owned_lanes = [lane for lane in lanes if lane not in foreign_lanes]
    pid_files = [state_path(lane, ".watch") for lane in owned_lanes]

    def release() -> None:
        for pid_file in pid_files:
            with contextlib.suppress(OSError, ValueError):
                if json.loads(pid_file.read_text()).get("pid") == os.getpid():
                    pid_file.unlink()

    def stopped(signum: int, _frame: object) -> None:
        if ctx.DELIVERING or ctx.STOPPING:
            return
        ctx.STOPPING = True
        for call in list(CURRENT):
            with contextlib.suppress(OSError):
                call.terminate()
        replaced_by = watch_replaced_by(lanes)
        release()
        if ctx.TOLD is None:
            ledger.stage()
        for lane in lanes:
            ledger.note(lane, "ended", reason="replaced" if replaced_by else "stopped",
                        replaced_by=replaced_by, signal=signal.Signals(signum).name, via="watch",
                        pid=os.getpid(), by=ledger.coordinator_pane())
        ledger.flush(False, timeout=STOPPED_FLUSH_TIMEOUT_S, by=f"{ctx.TOOL} watch stopped")
        if args.foreground:
            with contextlib.suppress(OSError, ValueError):
                if replaced_by:
                    print(f"{watch_name()} on {' '.join(lanes)}: replaced by a newer `{replaced_by}`, which carries "
                          f"on (exit {REPLACED_EXIT}: not a lane result, ignore it).", flush=True)
                else:
                    print(f"{watch_name()} on {' '.join(lanes)}: stopped by {signal.Signals(signum).name}. Not a lane "
                          "result: re-arm it if the lanes still work.", flush=True)
        os._exit(REPLACED_EXIT if replaced_by else 0)

    ctx.REPLACED_MARKERS = [state_path(lane, ".watch.replaced") for lane in lanes]
    old_handlers = {signum: signal.signal(signum, stopped) for signum in STOP_SIGNALS}
    for lane, pid_file in zip(owned_lanes, pid_files):
        with contextlib.suppress(OSError):
            pid_file.parent.mkdir(parents=True, exist_ok=True)
            write_json(pid_file, {"pid": os.getpid(), "lane": lane, "lanes": lanes,
                                  **({"by": owner} if owner else {})})
            log(state_path(lane, ".log"), f"watch armed lanes={','.join(lanes)} timeout={args.timeout_min:g}min "
                                          f"pid={os.getpid()}")
    with contextlib.suppress(OSError), try_locked() as locked:
        if locked:
            by = ledger.coordinator_pane()
            for lane in lanes:
                ledger.append(lane, "armed", via="watch", pid=os.getpid(), timeout_min=args.timeout_min,
                              lanes=lanes if len(lanes) > 1 else None, coalesce_s=float(watch_window(lanes)),
                              by=by)
    ledger.stage()  # what this watch tells is written once its coordinator has it
    ctx.WATCH_LINES = {}
    pending = []
    try:
        if any_forwarded(lanes):  # lanes on other machines: one watch per machine, the first outcome ends them all
            message, code, pending = fan_out_watch(lanes, args.timeout_min, ctx.WATCH_REARM)
        else:
            message, code = watch(lanes, args.timeout_min)
    finally:
        release()
    own_lines = dict(ctx.WATCH_LINES)
    for lane in lanes:  # each lane's own event; the others name the lanes that ended this watch
        line = own_lines.get(lane) or (f"ended by {', '.join(own_lines)} (no event of its own)" if own_lines
                                       else message.splitlines()[0])
        log(state_path(lane, ".log"), f"watch: {line[:300]}")
    seen_pending, ctx.SEEN = list(ctx.SEEN), []
    flush_by = f"{ctx.TOOL} watch"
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
            exit_code = code
        else:
            delivered = wake(",".join(lanes)[:60], args.thread, message, log_path, ": watch event")
            exit_code = 0
        if delivered:
            for seen_lane, seen_path, _ in seen_pending:
                mark_seen(seen_lane, seen_path)
        ledger.flush(delivered, by=flush_by)
        if delivered:  # the forwarded groups' records of the delivered outcomes, here
            for taken in pending:
                taken.take()
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        signal.sigpending()
        for signum, prev in old_handlers.items():
            signal.signal(signum, prev)
        ctx.DELIVERING = False
    return exit_code
