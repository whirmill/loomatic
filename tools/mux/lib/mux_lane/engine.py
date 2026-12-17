"""A lane's situation, decided one way for `wait`, `watch` and `status` (forwarded ones too, on a lane's machine).

`judge` classifies one observation of a lane into exactly one outcome; a `Tracker` follows one
lane across observations (events, backstops or polls) and keeps what an observation alone does
not know: how long the lane has been idle, whether its own background job was seen, and which
once-per-send outcomes it has already reported. The result file with the target's assignment record
(delivery.View.marker: the send's time and the caller's cursor; a target without a record, the legacy
send marker) is the truth; the agent state is a hint (idle or done is no proof of success), and a lane
is never touched here.
"""
from __future__ import annotations

import contextlib
import time
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from pathlib import Path

from .api import lane_look, lane_screen, look_time
from .backend import lane_backend, using
from .checkpoints import checkpoint_counts, checkpoint_news
from .config import ERROR_LINE, ERROR_TAIL, IDLE_GRACE_S, JOB_NOTICE_S, SCREEN_TAIL
from .jobs import Job, own_job, own_mux_job
from .kinds import Outcome
from .results import result_line
from .state import digest, log, sent_marker, state_path, try_locked, write_json

SETTLED_STATES = ("idle", "done")
# Every outcome, most important first. The first seven end a wait or a watch (when not reported yet,
# see ONCE); idle-on-job only as the notice past JOB_NOTICE_S; idle, working and error never: the lane is
# still on its way, or unseen.
OUTCOMES: tuple[Outcome, ...] = tuple(Outcome)
# Reported once per send: a re-armed wait or watch stays silent on them until the lane is seen working again
# (or a new send). blocked and gone are reported every time (the lane needs its coordinator until then).
ONCE: frozenset[Outcome] = frozenset((Outcome.FAILED, Outcome.SETTLED, Outcome.QUIET, Outcome.IDLE_ON_JOB))


@dataclass
class Look:
    """One observation of a lane, with its expensive parts (screen, own job) asked for only when needed."""
    state: str | None
    error: str | None = None  # the `herdr agent get` error, agent_not_found when its agent is gone
    has_file: bool = False  # a result file is watched
    result: str | None = None  # its fresh RESULT: line (written after the last send)
    delivered: bool = False  # that line was already delivered (a watch reports each result once)
    checkpoints: list[str] = field(default_factory=list)  # texts recorded past the baseline
    owed: bool = True  # a task was sent (a watch reports idle lanes only after a send; a wait always)
    quiet_s: float | None = None  # how long it has been idle with no own job seen (None: not idle)
    reported: frozenset[str] = frozenset()
    screen: Callable[[], list[str]] = lambda: []  # its last screen lines
    job: Callable[[], Job | None] = lambda: None
    grace_s: float = IDLE_GRACE_S
    idle_s: float | None = None  # how long it has been idle, own job or not (None: not idle)
    notice: bool = False  # an idle lane on its own job past notice_s ends it once (the caller asked for it)
    notice_s: float = JOB_NOTICE_S
    failure: str | None = None  # the harness error its multiplexer reported (Rex: Pi's `error`), when settled
    dialog: str | None = None  # the dialog text its multiplexer reported (Rex: Claude's `blocked`)
    result_unsettled: bool = False  # the delivered result was told while the lane was still unsettled (e.g. working)


@dataclass
class Verdict:
    kind: Outcome
    ends: bool  # the wait or watch reports it now
    detail: str | None = None  # the RESULT: line, the harness error line, the settled state, the last screen line
    job: Job | None = None


def harness_error(lines: list[str]) -> str | None:
    """A harness error marker on one of the last ERROR_TAIL screen lines (never the lane's own words)."""
    return next((line for line in reversed(lines[-ERROR_TAIL:]) if ERROR_LINE.match(line)), None)


def judge(look: Look) -> Verdict:
    """The lane's outcome, by precedence: a fresh result wins over a checkpoint (which the result's outcome
    lists), a checkpoint over a dialog (its outcome names the state), then blocked, gone, and for an idle
    or done lane: a harness error, its own job, settled (no result file, or a result delivered while the lane
    was still unsettled) or quiet (past the grace)."""
    if look.result and not (look.delivered and look.result_unsettled):
        return Verdict(Outcome.RESULT, not look.delivered, look.result)
    if look.checkpoints:
        return Verdict(Outcome.CHECKPOINT, True, look.state or "unknown")
    if look.state == "blocked":
        return Verdict(Outcome.BLOCKED, True, look.dialog or "blocked")
    if look.error == "agent_not_found":
        return Verdict(Outcome.GONE, True)
    if look.error:
        return Verdict(Outcome.ERROR, False, look.error)
    if look.state not in SETTLED_STATES:
        return Verdict(Outcome.WORKING, False, look.state)
    if not look.owed:
        return Verdict(Outcome.IDLE, False, look.state)

    def once(kind: Outcome) -> bool:
        return kind not in look.reported

    if failure := look.failure or harness_error(look.screen()):
        return Verdict(Outcome.FAILED, once(Outcome.FAILED), failure)
    if job := look.job():
        due = look.notice and look.idle_s is not None and look.idle_s >= look.notice_s
        return Verdict(Outcome.IDLE_ON_JOB, due and once(Outcome.IDLE_ON_JOB), look.state, job)
    if not look.has_file or (look.delivered and look.result_unsettled):
        return Verdict(Outcome.SETTLED, once(Outcome.SETTLED), look.state)
    if look.quiet_s is not None and look.quiet_s >= look.grace_s:
        return Verdict(Outcome.QUIET, once(Outcome.QUIET), (look.screen() or ["(empty screen)"])[-1])
    return Verdict(Outcome.IDLE, False, look.state)


def result_unsettled_of(marker: dict) -> bool:
    """Whether this send's delivered result was told while the lane was still unsettled (e.g. working).
    A legacy `.sent` without `delivered.state` counts as already settled."""
    delivered = marker.get("delivered")
    if not isinstance(delivered, dict):
        return False
    state = delivered.get("state")
    return isinstance(state, str) and bool(state) and state not in SETTLED_STATES


def reported_of(marker: dict) -> set[str]:
    """The once-per-send outcomes already reported for this send (`idle_reported`: an earlier watch's flag)."""
    kinds = {str(kind) for kind in marker.get("reported") or [] if isinstance(kind, str)}
    return kinds | ({"settled", "quiet"} if marker.get("idle_reported") else set())


def save_reported(lane: str, sent: float, kinds: set[str]) -> None:
    """Keep the reported outcomes in the send marker (best-effort via try_locked; a newer send keeps its own).

    Fast-checks the marker before locking so an unchanged set acquires no lock at all."""
    with contextlib.suppress(OSError):
        current = sent_marker(lane)
        if float(current.get("time") or 0) != sent or (reported_of(current) == kinds and "idle_reported" not in current):
            return
        with try_locked() as locked:
            if not locked:
                return
            marker = sent_marker(lane)
            if float(marker.get("time") or 0) != sent or (reported_of(marker) == kinds and "idle_reported" not in marker):
                return
            marker.pop("idle_reported", None)
            marker["reported"] = sorted(kinds)
            write_json(state_path(lane, ".sent"), marker)


class Tracker:
    """One lane followed by a wait or a watch, on the machine where the lane runs.

    `see` takes each observed state; `judge` decides with the result file and checkpoints read now.
    Herdr keeps no state-change time, so the idle clock starts at the first idle or done this
    tracker sees (or the seed a coordinator passes on, `quiet_s`). The screen and the own job are
    read once per idle stretch and again when the grace runs out (`due`); a job seen restarts the
    grace. `reported` drops its kinds when the lane is seen working: a new idle stretch is news.
    `fresh` says what is seen of it changed since it was last judged; a sighting (an event about it) with
    nothing new judges it only when its files' stats changed since (the result file, the checkpoint log and
    file): a follower reads no file for a working lane reported working again.
    A marker from the assignment record (`assigned`) judges a result by the caller's cursor alone (the result
    it was given, `delivered`), never by another caller's `.seen`; a settled state its multiplexer stamped
    before the send (see `at`) is the idle before the submission, never this send's.
    """

    def __init__(self, lane: str, path: Path | None, marker: dict, *, owed: bool = True, once_seen: bool = False,
                 quiet_s: float | None = None, idle_s: float | None = None, notice: bool = False,
                 result_unsettled: bool | None = None) -> None:
        self.lane, self.path, self.marker = lane, path, marker
        self.backend = lane_backend(lane)  # its start record's multiplexer: every read goes there
        self.note: str | None = None  # what its multiplexer said with the state (harness error, dialog text)
        spec = marker.get("checkpoints")
        self.spec = spec if isinstance(spec, dict) and (spec.get("lane") or spec.get("file")) else None
        self.since = float(marker.get("time") or 0)
        self.owed = owed
        self.once_seen = once_seen  # a result a wait or watch delivered already is no news (watch)
        self.assigned = bool(marker.get("assigned"))  # judged by the assignment record and this caller's cursor
        self.result_unsettled = result_unsettled_of(marker) if result_unsettled is None else bool(result_unsettled)
        self.reported = reported_of(marker)
        self.pane: str | None = None
        self.state: str | None = None
        self.error: str | None = None
        self.notice = notice
        self.idle_since: float | None = None
        self.quiet_from: float | None = None
        self.seed = (quiet_s, idle_s)
        self.probed: float | None = None  # when the screen and the job were last read (None: read them)
        self._screen: list[str] | None = None
        self._job: Job | None = None
        self._job_read = False
        self.noted: str | None = None  # the own job last logged
        self.news: dict | None = None  # the last checkpoint reading (counts and texts)
        self.fresh = True  # seen differently since the last judge (or never judged)
        self.sighted = False  # seen (an event or a look) since the last judge, maybe the same
        self.judged_files: tuple | None = None  # files_stat() at the last judge

    @contextlib.contextmanager
    def on_backend(self) -> Iterator[None]:
        """The calls inside on the lane's multiplexer."""
        with using(self.backend):
            yield

    def refresh(self) -> None:
        """Ask Herdr for the lane's pane and state now."""
        with self.on_backend():
            pane, state, error, note = lane_look(self.lane)
            at = look_time(pane)  # when the report it read was made (Rex), so a pre-submit idle is told apart
        self.see(state, error, pane, note=note, at=at)

    def see(self, state: str | None, error: str | None = None, pane: str | None = None,
            now: float | None = None, note: str | None = None, at: float | None = None) -> None:
        """Take one observed state. `at`: when its multiplexer stamped the report (a Unix epoch; None when it keeps
        no time): a settled state stamped before the send (`since`) is the pre-submit idle, ignored."""
        if at is not None and state in SETTLED_STATES and at < self.since:
            if pane and pane != self.pane:  # where it is still counts (a follower subscribes to its pane)
                self.pane, self.fresh = pane, True
            self.sighted = True
            return
        now = time.monotonic() if now is None else now
        if (state, error, note) != (self.state, self.error, self.note) or (pane and pane != self.pane):
            self.fresh = True
        self.sighted = True
        if pane:
            self.pane = pane
        self.state, self.error, self.note = state, error, note
        if state in SETTLED_STATES:
            if self.quiet_from is None:  # a new idle stretch
                quiet, idle = self.seed
                self.idle_since = now - max(idle or 0, quiet or 0)
                self.quiet_from = now - (quiet if quiet is not None else idle or 0)
                self.probed = None
        else:
            if state == "working":
                self.reported -= ONCE
            self.quiet_from = self.idle_since = None
        self.seed = (None, None)

    def quiet_s(self, now: float) -> float | None:
        return None if self.quiet_from is None else max(0.0, now - self.quiet_from)

    def idle_s(self, now: float) -> float | None:
        return None if self.idle_since is None else max(0.0, now - self.idle_since)

    def due(self) -> float | None:
        """When this lane's outcome may change without an event: the end of its idle grace, or the
        job notice's bound."""
        if self.quiet_from is None or self.idle_since is None:
            return None
        moments = [self.quiet_from + IDLE_GRACE_S]
        if self.notice and "idle-on-job" not in self.reported:
            moments.append(self.idle_since + JOB_NOTICE_S)
        moments = [moment for moment in moments if self.probed is None or moment > self.probed]
        return min(moments) if moments else None

    def files_stat(self) -> tuple:
        """The stats of the files it is judged by (nothing is read): a change there is news at the next sighting."""
        paths = [self.path] if self.path else []
        if self.spec and self.spec.get("lane"):
            paths.append(state_path(str(self.spec["lane"]), ".checkpoints"))
        if self.spec and self.spec.get("file"):
            paths.append(Path(str(self.spec["file"])).expanduser())
        rows: list[tuple | None] = []
        for path in paths:
            try:
                info = path.stat()
                rows.append((info.st_ino, info.st_mtime_ns, info.st_size))
            except OSError:
                rows.append(None)
        return tuple(rows)

    def owes_judging(self, now: float) -> bool:
        """Whether a follower judges it now: seen differently since the last judge, a due moment passed, or
        sighted again with its files changed (a checkpoint or a result written while it keeps working)."""
        due = self.due()
        if self.fresh or (due is not None and due <= now):
            return True
        if self.sighted:
            self.sighted = False
            return self.files_stat() != self.judged_files
        return False

    def screen(self) -> list[str]:
        if self._screen is None:
            with self.on_backend():
                self._screen = (lane_screen(self.lane) or [])[-SCREEN_TAIL:]
        return self._screen

    def job(self) -> Job | None:
        if not self._job_read:
            self._job_read = True
            with self.on_backend():
                self._job = own_job(self.pane or "", self.since) or own_mux_job(self.lane, self.pane, self.since)
            if self._job:
                self.quiet_from = time.monotonic()  # the grace counts from the last time a job was seen
                if str(self._job) != self.noted:
                    log(state_path(self.lane, ".log"), f"idle on its own background job {self._job}: still waiting")
                    self.noted = str(self._job)
        return self._job

    def baseline(self) -> None:
        """Count the checkpoints there are now: only later ones are news (a watch with no baseline from a send)."""
        if self.spec:
            self.spec = {**self.spec, **checkpoint_counts(self.spec)}

    def judge(self, now: float | None = None) -> Verdict:
        now = time.monotonic() if now is None else now
        self.fresh = self.sighted = False
        self.judged_files = self.files_stat()  # before reading: a write during the read is news next time
        if self.quiet_from is not None and (self.probed is None or (self.due() or now + 1) <= now):
            self._screen, self._job, self._job_read, self.probed = None, None, False, now
        result, delivered = None, False
        if self.path:
            result = result_line(self.path, self.marker)
            if result and self.assigned:
                # This caller's cursor: the result it was given (every caller gets each result once).
                prior = self.marker.get("delivered")
                delivered = (isinstance(prior, dict) and bool(prior.get("sha256"))
                             and digest(self.path) == prior.get("sha256"))
            elif result and self.once_seen:
                current_sha = digest(self.path)
                with contextlib.suppress(OSError):
                    seen = state_path(self.lane, ".seen")
                    # Delivered: this content, marked after the last send (an earlier send's identical
                    # result, such as a bare "RESULT: done", is not this one).
                    delivered = (current_sha is not None and seen.read_text() == current_sha
                                 and seen.stat().st_mtime >= self.since)
                if not delivered and current_sha is not None:
                    prior = self.marker.get("delivered")
                    if isinstance(prior, dict) and prior.get("sha256") and current_sha == prior.get("sha256"):
                        delivered = True
        self.news = checkpoint_news(self.spec) if self.spec else None
        verdict = judge(Look(self.state, self.error, bool(self.path), result, delivered,
                             list((self.news or {}).get("texts") or []), self.owed, self.quiet_s(now),
                             frozenset(self.reported), self.screen, self.job, idle_s=self.idle_s(now),
                             notice=self.notice, failure=self.note if self.state in SETTLED_STATES else None,
                             dialog=self.note if self.state == "blocked" else None,
                             result_unsettled=self.result_unsettled))
        if verdict.ends and verdict.kind in ONCE:
            self.reported.add(verdict.kind.value)
        return verdict
