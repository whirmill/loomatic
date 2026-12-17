"""Following lanes on Herdr's event bus until the engine reports one: the loop `wait` and `watch` share."""
from __future__ import annotations

import contextlib
import math
import time
from collections.abc import Callable

from mux_provider import EventStream

from .api import lane_look, look_time
from .backend import named, using
from .config import CHECKPOINT_BACKSTOP_S, FILE_BACKSTOP_S, REMOTE_BACKSTOP_S
from .engine import Tracker, Verdict
from .kinds import Outcome
from .events import EventsUnavailable, Waker

# How long a wake that ends a watch of several lanes waits for the others' news before it reports: the default
# of a one-lane `watch --coalesce-s` (LANE_WATCH_COALESCE_S), and the most any wake waits (a watch holds summary
# checkpoints the rest of a longer window itself: watching.Watch).
COALESCE_S = 1.0
# The default batch window of a watch over two or more lanes: its summary checkpoints held up to 30 s (#131).
MULTI_LANE_COALESCE_S = 30.0
RECONNECTS = 3  # how often one follow subscribes again after its stream dropped, before it falls back to polling


class Held:
    """A follower's subscription kept across its rounds (a watch across sends): the same stream
    while the lanes' backend stays, about the new panes when it can follow them (RexStream.follow), else a new
    one. A stream that fails is dropped (the caller polls); `waker` ends a wait on it at once."""

    def __init__(self, waker: Waker | None = None) -> None:
        self.waker = waker
        self.unwoken_tick: float | None = None  # the tick while the stream cannot be woken (Herdr's), else the call's
        self.stream: EventStream | None = None
        self.backend: str | None = None
        self.panes: list[str] | None = None
        self.opened = 0  # streams subscribed (a watch across sends: 1)

    def get(self, mux, panes: list[str]) -> tuple[EventStream, bool]:
        """(the stream about `panes`, whether it is new: the states are read once more after subscribing)."""
        if self.stream is not None and self.backend == mux.name:
            if panes == self.panes:
                return self.stream, False
            follow = getattr(self.stream, "follow", None)
            if follow is not None and follow(panes):
                self.panes = panes
                return self.stream, False
        self.close()
        self.stream = stream = mux.events(panes)
        self.backend, self.panes = mux.name, panes
        self.opened += 1
        if self.waker is not None and hasattr(stream, "wake_on"):
            stream.wake_on(self.waker)
        return stream, True

    def wakes(self) -> bool:
        """The held stream ends a wait when the waker is set (else the follower bounds its waits by its tick)."""
        return self.waker is not None and getattr(self.stream, "waker", None) is self.waker

    def tick(self, tick: float | None) -> float | None:
        """The follower's tick on this stream: the call's when the waker wakes it, else unwoken_tick."""
        if self.wakes() or self.unwoken_tick is None:
            return tick
        return min(tick or math.inf, self.unwoken_tick)

    def close(self) -> None:
        stream, self.stream, self.panes = self.stream, None, None
        if stream is not None:
            with contextlib.suppress(Exception):
                stream.__exit__(None, None, None)


@contextlib.contextmanager
def opened(mux, panes: list[str], held: Held | None):
    """The round's stream: a held one (kept when the round ends, dropped when it fails), else a new one."""
    if held is None:
        with mux.events(panes) as events:
            yield events, True
        return
    events, fresh = held.get(mux, panes)
    try:
        yield events, fresh
    except BaseException:
        held.close()
        raise


def trackers_backend(trackers: list[Tracker]):
    """The one backend all these lanes run on; EventsUnavailable when they are spread over two (polled)."""
    names = {tracker.backend for tracker in trackers}
    if len(names) != 1:
        raise EventsUnavailable("lanes on more than one multiplexer (Herdr and Rex): polled")
    return named(names.pop())


def follow_events(trackers: list[Tracker], deadline: float, alive: Callable[[], bool] | None = None,
                  strict: bool = False, stop: Callable[[], bool] | None = None,
                  tick: float | None = None, held: Held | None = None,
                  linger: float = COALESCE_S) -> tuple[list[tuple[Tracker, Verdict]], str | None]:
    """Judge the lanes on each state change of their panes, at the backstops and when a grace runs out.

    One subscription of the lanes' backend covers every lane's pane: its state changes, plus pane exits,
    closes and moves (backend events, normalized); the states are read once more after subscribing (a
    change before it is never lost). A pane that moves gets a new ID: its agent is followed there with a
    new subscription. Every FILE_BACKSTOP_S the states are read again (a transition screen detection
    missed). A lane is judged (its result file and checkpoints read) when what is seen of it changes (state,
    error, note or pane), at an event about it once those files' stats changed (a working lane reported
    working again costs no read), when its idle grace or job notice falls due, and every
    CHECKPOINT_BACKSTOP_S while a lane watches checkpoints (else FILE_BACKSTOP_S). `alive` and `stop` are asked at each wake, at least every REMOTE_BACKSTOP_S and `tick`
    s. A `held` subscription (a watch's) outlives the call: the next call on the same backend reuses it, and
    its waker ends a wait on it at once. Each wake that ends the wait (Herdr and Rex alike) first
    takes every event already queued and reads every lane again, so lanes that settle together are all
    reported (within `linger` s: COALESCE_S, less for a watch with a shorter window). Returns (the lanes
    whose outcome ends the wait, None) or ([], why): timeout, coordinator_gone (`alive`), stopped (`stop`,
    checked every `tick` s), a lane's error before it was ever seen (`strict`, a single-lane wait), or the
    lane pane kept moving. Raises EventsUnavailable without the stream (module,
    socket or method).
    """
    mux = trackers_backend(trackers)
    with using(mux.name):
        mux.check_events()
        return follow_on(mux, trackers, deadline, alive, strict, stop, tick, held, linger)


def follow_on(mux, trackers: list[Tracker], deadline: float, alive: Callable[[], bool] | None, strict: bool,
              stop: Callable[[], bool] | None, tick: float | None,
              held: Held | None = None, linger: float = COALESCE_S) -> tuple[list[tuple[Tracker, Verdict]], str | None]:
    files = min(FILE_BACKSTOP_S, CHECKPOINT_BACKSTOP_S if any(tracker.spec for tracker in trackers) else math.inf)
    reconnects = 0
    for _ in range(5 * max(1, len(trackers)) + RECONNECTS):  # resubscriptions after pane moves and dropped streams
        for tracker in trackers:
            tracker.refresh()
        if strict and trackers[0].error:
            return ahead(trackers[0])
        panes = sorted({tracker.pane for tracker in trackers if tracker.pane})
        try:
            found = follow_round(mux, trackers, panes, deadline, alive, strict, stop, tick, held, linger, files)
        except Dropped as dropped:
            reconnects += 1
            if reconnects > RECONNECTS:  # it keeps dropping: the caller polls, with the stream's own reason
                raise dropped.error from None
            continue  # subscribe again, then read every lane again
        if found is not None:
            return found
    return [], "the lane pane kept moving"


def ahead(tracker: Tracker) -> tuple[list[tuple[Tracker, Verdict]], str | None]:
    """A single-lane wait whose lane errs (gone, or its multiplexer cannot tell): its result or checkpoint, written
    before, is the outcome first (a lane writes its result, then exits); else that error."""
    verdict = tracker.judge()
    if verdict.ends and verdict.kind in (Outcome.RESULT, Outcome.CHECKPOINT):
        return [(tracker, verdict)], None
    return [], tracker.error


class Dropped(Exception):
    """The held stream dropped mid-wait (next() raised EventsUnavailable, kept as `error`): subscribe again."""

    def __init__(self, error: Exception) -> None:
        super().__init__(str(error))
        self.error = error


def follow_round(mux, trackers: list[Tracker], panes: list[str], deadline: float, alive: Callable[[], bool] | None,
                 strict: bool, stop: Callable[[], bool] | None, tick: float | None, held: Held | None,
                 linger: float, files: float) -> tuple[list[tuple[Tracker, Verdict]], str | None] | None:
    """One subscription's round: its outcome, or None when a lane's pane moved (subscribe again)."""
    with opened(mux, panes, held) as (events, fresh):
        if fresh:  # the states and files may have changed before the subscription started: read them once more
            for tracker in trackers:
                tracker.refresh()
                tracker.fresh = True  # judged again too (a reconnect: a result written while the stream was down)
        if strict and trackers[0].error and trackers[0].error != "agent_not_found":
            return ahead(trackers[0])
        # alive() and stop() are asked at least this often
        ask = min(REMOTE_BACKSTOP_S if alive else math.inf, (held.tick(tick) if held else tick) or math.inf)
        read = judged = time.monotonic()
        moved = any(tracker.pane and tracker.pane not in panes for tracker in trackers)
        while not moved:
            now = time.monotonic()
            if now - judged >= files:  # the result files and checkpoints, even with nothing seen
                judged = now
                for tracker in trackers:
                    tracker.fresh = True
            found = [(tracker, verdict) for tracker in trackers
                     if tracker.owes_judging(now) and (verdict := tracker.judge(now)).ends]
            if found:
                return reconcile(events, trackers, found, min(linger, max(0.0, deadline - now))), None
            left = deadline - now
            if left <= 0:
                return [], "timeout"
            if alive and not alive():
                return [], "coordinator_gone"
            if stop and stop():
                return [], "stopped"
            if now - read >= FILE_BACKSTOP_S:
                read = now
                for tracker in trackers:
                    tracker.refresh()
                moved = any(tracker.pane and tracker.pane not in panes for tracker in trackers)
                continue
            dues = [due - now for tracker in trackers if (due := tracker.due()) is not None]
            try:
                event = events.next(max(0.0, min([left, ask, files - (now - judged),
                                                  FILE_BACKSTOP_S - (now - read), *dues])))
            except EventsUnavailable as error:
                if held is not None:
                    held.close()
                raise Dropped(error) from None
            if event is None:
                continue
            moved = take(event, trackers) or moved
    return None


def take(event, trackers: list[Tracker]) -> bool:
    """Apply one event to the lanes it names; True when a lane's agent turned up in another pane."""
    moved = False
    if event.kind == "changed":
        for tracker in [tracker for tracker in trackers if tracker.pane in event.panes]:
            found_pane, state, error, note = lane_look(tracker.lane)
            if found_pane and found_pane != tracker.pane:
                moved = True  # same agent, new pane ID
            if found_pane or (error == "agent_not_found" and not event.moved):
                tracker.see(state, error, found_pane, note=note, at=look_time(found_pane))
        return moved
    at = event.updated_at.timestamp() if event.updated_at is not None else None
    for tracker in trackers:
        if event.state and tracker.pane in event.panes:
            tracker.see(event.state, note=event.note, at=at)
    return moved


def reconcile(events, trackers: list[Tracker], found: list[tuple[Tracker, Verdict]],
              linger: float) -> list[tuple[Tracker, Verdict]]:
    """Before a wake reports: the events of the next `linger` seconds (at most COALESCE_S) and every one already
    queued, then every other lane read again and judged, so lanes that settle or write their result within
    the same second are reported together (the verdicts already found stand). The whole `linger` is waited
    for: a next() woken early (a machine's news) waits on, and without events (`events` None: a polled
    follower) or once the stream ends, the rest is slept."""
    if len(trackers) > 1:
        end = time.monotonic() + linger
        with contextlib.suppress(EventsUnavailable):
            while events is not None and (left := end - time.monotonic()) > 0:
                if (event := events.next(left)) is not None:
                    take(event, trackers)
        if (left := end - time.monotonic()) > 0:
            time.sleep(left)
    ended = {id(tracker) for tracker, _ in found}
    now = time.monotonic()
    for tracker in trackers:
        if id(tracker) not in ended:
            tracker.refresh()
            if (verdict := tracker.judge(now)).ends:
                found.append((tracker, verdict))
    return found
