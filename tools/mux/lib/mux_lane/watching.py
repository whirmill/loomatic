"""`lane watch`: the wait on several lanes."""
from __future__ import annotations

import argparse
import contextlib
import json
import math
import os
import signal
import sys
import time
from collections.abc import Callable
from pathlib import Path

from . import ctx, delivery, quota, usage
from .checkpoints import checkpoint_text
from .config import (
    ASYNC_REFUSAL, CHECKPOINT_EXIT, CHECKPOINT_PATTERN, IDLE_GRACE_S, LANE_NAME, REPLACED_EXIT, WATCH_POLL_S,
    WATCH_TICK_S,
)
from .ctx import CURRENT
from .backend import lane_backend, launcher_label, named
# Both backends now: backend.named() imports one on its first use, which must not fall inside a wait loop.
from . import backend_herdr, backend_rex  # noqa: F401
from .errors import LaneError
from .events import EventsUnavailable, Waker
from .following import Held, follow_events, reconcile
from .forwarded import coordinator_pane
from .forwarding import any_forwarded, checked_lane, fan_out_watch, pointer
from .engine import SETTLED_STATES, Tracker, Verdict, reported_of, result_unsettled_of
from .processes import (
    NOTIFIED, QUEUED, async_list, detach, own_group, replace_watch, replaced_marker, running_watch, wake, watch_replaced_by,
)
from .results import result_step
from .state import arm_live, digest, lane_record, log, notify, recorded_result_file, state_path, write_json
from .texts import DIALOG_RULE

STOP_SIGNALS = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)


def watch_name() -> str:
    """How a watch's messages begin: "Herdr watch" or "Rex watch" for `lane` on Herdr or Rex (its launcher's
    backend), "lane watch" for `lane` with no backend chosen (watching recorded lanes of either)."""
    return "lane watch" if ctx.LAUNCHER_BACKEND is None else f"{launcher_label()} watch"


def watch_spec(lane: str, view: delivery.View | None = None) -> dict:
    """What a watch judges a lane by: its assignment record as this caller sees it (`view`: its current result path,
    the send's time and the caller's cursor), else its start record (no send)."""
    marker = view.marker() if view is not None else {"time": 0.0}
    spec = marker.get("checkpoints") if isinstance(marker.get("checkpoints"), dict) else None
    file = (view.result_path() if view is not None else None) or recorded_result_file(lane)
    delivered = marker.get("delivered") if isinstance(marker.get("delivered"), dict) else None
    return {"lane": lane, "file": str(file) if file else None,
            "marker": {**{key: marker.get(key) for key in ("time", "file", "sha256", "assigned") if key in marker},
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
                      owed=bool((spec.get("marker") or {}).get("time")),
                      quiet_s=spec.get("quiet_s") if isinstance(spec.get("quiet_s"), (int, float)) else None,
                      idle_s=spec.get("idle_s") if isinstance(spec.get("idle_s"), (int, float)) else None,
                      notice=bool(spec.get("notice")), result_unsettled=unsettled)
    if spec.get("baseline"):
        tracker.baseline()
    return tracker


def epoch(value: object) -> float | None:
    """A checkpoint's lane-side time (checkpoints.checkpoint_news, or a lane machine's row) when it is a finite
    Unix epoch, else None (an older lane engine sends none)."""
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
        return None
    return float(value)


def follow_here(trackers: list[Tracker], deadline: float, alive: Callable[[], bool] | None = None,
                stop: Callable[[], bool] | None = None, tick: float | None = None,
                bus: bool = True, held: Held | None = None) -> tuple[list[tuple[Tracker, Verdict]], str | None, str | None]:
    """This machine's lanes followed until one ends: on the event bus (following.follow_events, on the `held`
    subscription when given), else (no module, socket or method; or `bus` False) by polling them every
    WATCH_POLL_S, with no stream (the held one is dropped). Between polls `stop` is asked every `tick` s, at
    once when the held waker is set (without one, every held unwoken_tick s at most). A poll that finds a lane
    ended judges the others once more, as a wake on the bus does (following.reconcile).
    Returns (the lanes that ended, why it stopped otherwise, why the event bus was not used)."""
    unavailable = None
    names = {tracker.backend for tracker in trackers}
    reason = (named(names.pop()).events_unavailable() if len(names) == 1
              else "lanes on more than one multiplexer (Herdr and Rex)")
    if bus and reason is None:
        try:
            found, error = follow_events(trackers, deadline, alive, stop=stop, tick=tick, held=held)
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
            return reconcile(trackers, found, now), None, unavailable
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


class Watch:
    """`lane watch`: the lanes, where each runs, and what the caller is told about them. It ends at the first wake
    that finds an outcome, whatever its kind (a checkpoint, a result, a blocked, failed or gone lane, a job notice,
    settled or quiet): that wake's outcomes (every other lane judged once more with it: following.reconcile), with a
    summary and one re-arm line. Nothing is held or batched."""

    def __init__(self, lanes: list[str], minutes: float, who: str = "default") -> None:
        self.lanes = list(dict.fromkeys(lanes))
        self.who = who  # the caller: each lane's cursor it judges by and advances (delivery.py)
        self.views: dict[str, delivery.View] = {}  # this machine's lanes' assignment records, as this caller sees them
        self.minutes = minutes
        self.deadline = time.monotonic() + minutes * 60
        self.notes: list[str] = []
        self.dropped: set[str] = set()
        self.trackers: dict[str, Tracker] = {}  # lanes of this machine
        # The held stream's waker: a stream that takes one (Rex's) waits its whole tick, one that cannot (Herdr's)
        # is asked every unwoken_tick s whether a lane was closed or sent to meanwhile.
        self.waker: Waker | None = None
        with contextlib.suppress(OSError):  # no descriptor left: the follow keeps its short tick instead
            self.waker = Waker()
        self.held = Held(self.waker)  # this machine's lanes: one subscription across rounds and sends
        self.held.unwoken_tick = 2.0
        self.told: list[tuple[str, str, str | None, str]] = []  # (lane, kind, state, summary line), in order
        self.lines: dict[str, str] = {}  # each lane's own event message, for its .log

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
            if record.get("machine"):  # a lane mirrored to another machine before #220: its route is retired
                if lane not in self.dropped:
                    self.dropped.add(lane)
                    self.notes.append(f"{lane}: started on {record['machine']} before forwarding (#220): watch it "
                                      "there; dropped")
                continue
            groups.setdefault("", []).append(lane)
        return groups

    def tracker(self, lane: str) -> Tracker:
        """This machine's lane, followed across polls and events; a new send starts a new tracker."""
        tracker = self.trackers.get(lane)
        if tracker is None or tracker.since != self.sent(lane):
            # A lane whose start recorded its pane's identity (no provider call per round): its record.
            view = self.views[lane] = delivery.view(lane, self.who, ask=False)
            tracker = self.trackers[lane] = spec_tracker(watch_spec(lane, view))
        return tracker

    def sent(self, lane: str) -> float:
        """When the lane was last sent to: its assignment record's time (0 without one)."""
        return delivery.sent_time(lane)

    def local_events(self, found: list[tuple[Tracker, Verdict]]) -> list[tuple[str, str]]:
        """This machine's lanes that ended: their baselines, reported outcomes and events."""
        events = []
        for tracker, verdict in found:
            news = tracker.news or {}
            counts = None
            if verdict.kind in ("checkpoint", "result") and tracker.spec:
                counts = {**tracker.spec, "log": int(news.get("log") or 0), "lines": int(news.get("lines") or 0)}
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
        """What the caller reads about one lane's outcome, staged for its record and cursor (delivery)."""
        kind, message = self.message(lane, label, file, marker, verdict, state, texts, job)
        spent: dict = {}
        if kind == "failed":  # a quota error: its marker here (the coordinator's), its recovery
            more, spent = quota.on_failure(lane, verdict.detail, "watch")
            message += more
        self.lines[lane] = message
        self.told.append((lane, kind, state, self.summary_line(lane, label, kind, verdict, state)))
        fields: dict = {"state": state, "machine": label or None, "reported": reported, "checkpoints": checkpoints}
        if kind == "checkpoint":
            given = [str(item) for item in kinds] if isinstance(kinds, list) else None
            fields.update(kinds=given or None, checkpoint_t=epoch(checkpoint_t))
        if kind == "result":
            sha = None if label or not file else digest(Path(file))
            fields.update(line=verdict.detail, sha256=sha, file=file)
        elif kind == "checkpoint":
            fields.update(texts=texts)
        elif kind in ("failed", "quiet"):
            fields.update(line=verdict.detail, **spent)
        elif kind == "idle-on-job":
            text, age, idle = job or (None, None, None)
            fields.update(job=text, age_s=age, idle_s=idle)
        if not label and (view := self.views.get(lane)) is not None:  # this machine's lane: its record and cursor
            delivery.stage(view, "job" if kind == "idle-on-job" else kind, via="watch", **fields)
        return kind, message

    def message(self, lane: str, label: str, file: str | None, marker: dict, verdict: Verdict, state: str | None,
                texts: list, job: tuple | None = None) -> tuple[str, str]:
        """What the coordinator reads about one lane's outcome."""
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

    def signature(self, local: list[str]) -> tuple:
        """What changes when a lane is started, closed or sent to: its records' stats (nothing is read): the start
        record and the assignment record."""
        rows: list[tuple | None] = []
        paths = [state_path(lane, ".lane") for lane in self.lanes] + [delivery.record_file(lane) for lane in local]
        for path in paths:
            try:
                info = path.stat() if path is not None else None
                if info is None:
                    rows.append(None)
                    continue
                rows.append((info.st_ino, info.st_mtime_ns, info.st_size))
            except OSError:
                rows.append(None)
        return tuple(rows)

    def run(self) -> tuple[str, int]:
        """Follow the lanes until the first event on the event bus (one subscription, held across rounds): (message,
        exit). Lanes on other machines are watched there (forwarding.fan_out_watch)."""
        try:
            return self.rounds()
        finally:
            self.held.close()
            if self.waker is not None:
                self.waker.close()

    def rounds(self) -> tuple[str, int]:
        bus = True
        while True:
            groups = self.groups()
            if not groups:
                return (f"{watch_name()}: no recorded lane left to watch. " + "; ".join(self.notes)), 0
            if time.monotonic() >= self.deadline:
                return self.timed_out()
            local = groups[""]
            trackers = [self.tracker(lane) for lane in local]
            sends = {tracker.lane: tracker.since for tracker in trackers}
            seen = [self.signature(local)]

            def changed() -> bool:  # a lane closed or sent to: start over
                now = self.signature(local)  # the records are read again only when their stats changed
                if now == seen[0]:
                    return False
                seen[0] = now
                return (self.groups().get("") != local
                        or any(self.sent(lane) != since for lane, since in sends.items()))

            found, error, unavailable = follow_here(trackers, self.deadline, stop=changed, tick=WATCH_TICK_S,
                                                    bus=bus, held=self.held)
            if unavailable and bus:
                bus = False
                for lane in local:
                    log(state_path(lane, ".log"), f"watch: no {named(lane_backend(lane)).label} events "
                                                  f"({unavailable}); polling every {WATCH_POLL_S:g} s")
            if error == "the lane pane kept moving":
                bus = False
                self.notes.append(f"{', '.join(local)}: {error}; polled from then on")
            for tracker in trackers:
                if tracker.error and tracker.error != "agent_not_found" and not found:
                    self.notes.append(f"{tracker.lane}: {tracker.error}")
            if found:
                return self.ended(self.local_events(found))
            if error == "timeout":
                return self.timed_out()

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
        """Every event, then the closing block: the summary and the re-arm of every lane without an outcome that ends
        its work here (all but those that settled with their result, settled or are gone): one with no event in this
        watch is still working, or holds a result nobody has read, and is never dropped from it (#234). A watch another
        machine forwarded here names them in its trailer too (`rearm`), for the caller's one re-arm line."""
        tail = f" ({'; '.join(self.notes)})" if self.notes else ""
        text = "\n".join(message for _, message in events) + tail
        settled = {lane for lane, kind, state, _ in self.told
                   if kind in ("settled", "gone") or (kind == "result" and state in SETTLED_STATES)}
        others = [lane for lane in self.lanes if lane not in self.dropped and lane not in settled]
        if ctx.FORWARD_RESULT is not None:
            ctx.FORWARD_RESULT["rearm"] = others
        text += f"\nSummary ({len(self.told)} event{'s' if len(self.told) != 1 else ''}):"
        text += "".join(f"\n  {line}" for *_, line in self.told)
        if others:
            text += f"\nRe-arm: {ctx.TOOL} watch {' '.join(others)} --timeout-min {self.minutes:g}"
        else:
            text += (f"\nRe-arm: nothing left to watch (every lane settled or is gone): read the results, then close "
                     f"the accepted lanes ({ctx.TOOL} close <lane>).")
        return text, CHECKPOINT_EXIT if all(kind in ("checkpoint", "idle-on-job") for kind, _ in events) else 0

    def timed_out(self) -> tuple[str, int]:
        tail = f" ({'; '.join(self.notes)})" if self.notes else ""
        return (f"{watch_name()}: no event from {', '.join(lane for lane in self.lanes if lane not in self.dropped)} in "
                f"{self.minutes:g} min{tail}. Inspect them ({ctx.TOOL} status), then re-arm or report."), 0


def watch(lanes: list[str], minutes: float) -> tuple[str, int]:
    """`lane watch`: until the first wake with an outcome of any lane, each outcome at once: (message, exit); each
    lane's own event message in ctx.WATCH_LINES (for its .log); judged by ctx.CALLER's cursors."""
    running = Watch(lanes, minutes, ctx.CALLER)
    ctx.WATCH_LINES = running.lines
    return running.run()


def watch_owner(thread: str | None = None) -> str | None:
    """Coordinator identity for watch replacement: its pane (HERDR_PANE_ID / REX_BLOCK), else its --as NAME (the
    caller, ctx.CALLER), else Codex thread. The shared "default" caller owns no watch."""
    named = ctx.CALLER if ctx.CALLER != delivery.assignments.DEFAULT_CALLER else None
    return coordinator_pane() or named or (f"thread:{thread}" if thread else None)


def watch_marker(lane: str) -> Path:
    """Where this caller's watch on `lane` keeps its pid: watch-<caller>.pid in the lane's metadata directory; a watch
    another machine forwarded here, and one on a lane of another machine (its pointer here), keep the legacy
    `.meta/watch` (state_path)."""
    if ctx.FORWARDED is not None or pointer(lane) is not None:
        return state_path(lane, ".watch")
    return delivery.assignments.watch_marker(delivery.assignments.lane_meta(lane), ctx.CALLER)


def watch_main(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """`lane watch` in the caller's mode: foreground (Claude Code, Pi, Antigravity) or detached
    with a Codex wake, like `wait`. Each lane's watch marker (this caller's: watch_marker) names it while it runs
    (status, laneguard)."""
    if args.timeout_min <= 0:
        parser.error("--timeout-min must be positive")
    ctx.DELIVERY = []
    ctx.clear_call()  # this watch's own (one process may run several)
    try:  # who reads the outcomes: each lane's cursor it judges by
        ctx.CALLER = delivery.assignments.caller(delivery.caller_env(), as_name=args.as_name)
    except LaneError as error:
        parser.error(str(error))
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
    if ctx.FORWARDED is None:  # a name both here and forwarded is refused before anything, as by every command
        for lane in lanes:
            checked_lane(lane)
    log_path = state_path(lanes[0], ".log")
    if args.foreground and async_list():
        print(f"{ctx.TOOL} watch: {ASYNC_REFUSAL}", file=sys.stderr)
        notify(f"{ctx.TOOL} watch refused", "It ran as `... &` inside a compound shell command: run it as its own "
               "command.")
        return 1
    owner = watch_owner(args.thread)
    same_watches: dict[int, list[str]] = {}
    foreign_lanes: set[str] = set()
    for lane in lanes:
        running = running_watch(watch_marker(lane), lane)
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
        if replace_watch(old_pid, old_lanes, replacement_cmd,
                         markers=[replaced_marker(watch_marker(lane)) for lane in old_lanes]):
            for lane in old_lanes:
                log(state_path(lane, ".log"), f"watch replaced pid={old_pid} by pid={os.getpid()}")
    if not args.foreground and not detach():
        print(f"armed: {ctx.TOOL} watch {' '.join(lanes)} wakes Codex thread {args.thread} within "
              f"{args.timeout_min:g} min; log {log_path}.")
        return 0
    owned_lanes = [lane for lane in lanes if lane not in foreign_lanes]
    pid_files = [watch_marker(lane) for lane in owned_lanes]
    replaced_markers = [replaced_marker(watch_marker(lane)) for lane in lanes]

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
        replaced_by = watch_replaced_by(lanes, replaced_markers)
        release()
        ctx.DELIVERY = []  # nothing it staged reached its caller
        if args.foreground:
            with contextlib.suppress(OSError, ValueError):
                if replaced_by:
                    print(f"{watch_name()} on {' '.join(lanes)}: replaced by a newer `{replaced_by}`, which carries "
                          f"on (exit {REPLACED_EXIT}: not a lane result, ignore it).", flush=True)
                else:
                    print(f"{watch_name()} on {' '.join(lanes)}: stopped by {signal.Signals(signum).name}. Not a lane "
                          "result: re-arm it if the lanes still work.", flush=True)
        ctx.run_at_stop()
        os._exit(REPLACED_EXIT if replaced_by else 0)

    ctx.REPLACED_MARKERS = replaced_markers
    old_handlers = {signum: signal.signal(signum, stopped) for signum in STOP_SIGNALS}
    for lane, pid_file in zip(owned_lanes, pid_files):
        with contextlib.suppress(OSError):
            pid_file.parent.mkdir(parents=True, exist_ok=True)
            write_json(pid_file, {"pid": os.getpid(), "lane": lane, "lanes": lanes,
                                  **({"by": owner} if owner else {})})
            log(state_path(lane, ".log"), f"watch armed lanes={','.join(lanes)} timeout={args.timeout_min:g}min "
                                          f"pid={os.getpid()}")
    for lane in lanes:  # armed: a lane closed from now on by another process is never written into again
        arm_live(lane)
    for lane in lanes:
        if not pointer(lane):  # a lane of another machine: its watch there writes its row
            usage.record("arm", target=lane, caller=ctx.CALLER, kind=lane_record(lane).get("kind"))
    ctx.WATCH_LINES = {}
    pending = []
    try:
        if any_forwarded(lanes):  # lanes on other machines: one watch per machine, the first outcome ends them all
            message, code, pending = fan_out_watch(lanes, args.timeout_min)
        else:
            message, code = watch(lanes, args.timeout_min)
    finally:
        release()
    own_lines = dict(ctx.WATCH_LINES)
    for lane in lanes:  # each lane's own event; the others name the lanes that ended this watch
        line = own_lines.get(lane) or (f"ended by {', '.join(own_lines)} (no event of its own)" if own_lines
                                       else message.splitlines()[0])
        log(state_path(lane, ".log"), f"watch: {line[:300]}")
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
            exit_code = code
        else:
            woken = wake(",".join(lanes)[:60], args.thread, message, log_path, ": watch event")
            delivered, announced = woken == QUEUED, woken == NOTIFIED
            exit_code = 0
        # Each lane's record and this caller's cursor, now that it has the outcomes (only `announced`: a notice).
        delivery.commit(delivered, announced=announced)
        if delivered:  # the forwarded groups' records of the delivered outcomes, here
            for taken in pending:
                taken.take()
        elif announced:  # a notification told the user instead: the local group's results stay unread, announced
            for taken in pending:
                taken.announce()
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        signal.sigpending()
        for signum, prev in old_handlers.items():
            signal.signal(signum, prev)
        ctx.DELIVERING = False
        ctx.clear_call()  # its maps end with it: a later call of this process never inherits them
    return exit_code
