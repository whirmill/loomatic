"""The wait on one lane."""
from __future__ import annotations

import argparse
import contextlib
import time
from pathlib import Path
from typing import Any, assert_never, cast

from . import ctx, delivery, quota
from .api import mux_label, server_status_command, wait_state
from .backend import current
from .checkpoints import checkpoint_message, checkpoint_news, checkpoint_spec, checkpoint_text
from .closing import cascade, close_lane
from .delivery import View
from .config import (
    DONE_LINE, FILE_POLL_MS, IDLE_GRACE_S, KNOWN_SETTLED, RESUME_MS, SETTLE_MS, SETTLED_UNTIL,
)
from .engine import ONCE, Tracker, Verdict
from .errors import LaneError
from .events import EventsUnavailable
from .following import follow_events
from .kinds import Outcome, Submitted
from .results import before_send, read_result, result_step
from .state import log, rearm_command, state_path
from .texts import DIALOG_RULE, READ_RESULT, tool_words

# A send marker's `submitted` that shows the prompt was taken.
CONFIRMED = (Submitted.WORKING, Submitted.BLOCKED, Submitted.EXITED)


def submission_confirmed(marker: dict) -> bool:
    """Whether the wait may skip the RESUME_MS pre-wait for work: the send marker's
    `submitted` confirms the prompt was taken (working, blocked or exited), and the lane is not known to sit
    on a dialog since (the submission stopped on one, or the last outcome told was `blocked`): a re-armed
    wait after the coordinator answered it still lets the lane resume first, so a stale `blocked` never ends
    it. `unconfirmed` (nothing showed within the submit bound) and a marker that predates `submitted` keep
    the pre-wait."""
    submitted = Submitted.of(marker.get("submitted"))
    match submitted:
        case Submitted.WORKING | Submitted.BLOCKED | Submitted.EXITED:
            last = marker.get("last")
            kind = last.get("kind") if isinstance(last, dict) else None
            return (kind or submitted) != Submitted.BLOCKED
        case Submitted.UNCONFIRMED | None:
            return False
        case _:
            assert_never(submitted)


# A wait's (state, detail): the detail is a string or an object by state, as a remote watch's JSON answer
# carries it (Any: not modelled further).
WaitAnswer = tuple[str | None, Any]


def outcome(tracker: Tracker, verdict: Verdict) -> WaitAnswer:
    """A verdict as the wait's (state, detail): what lane_wait_message and a remote watch's answer carry."""
    match verdict.kind:
        case Outcome.CHECKPOINT:
            return "checkpoint", {**(tracker.news or {}), "state": verdict.detail or "unknown"}
        case Outcome.GONE:
            return None, "pane_gone"
        case Outcome.SETTLED:
            return verdict.detail or "idle", None
        case Outcome.FAILED | Outcome.QUIET:
            return verdict.kind.value, verdict.detail
        case Outcome.IDLE_ON_JOB if verdict.job:
            return "job", {"job": str(verdict.job), "age_s": verdict.job.age_s,
                           "idle_s": tracker.idle_s(time.monotonic()) or 0.0, "state": verdict.detail or "idle"}
        case Outcome.BLOCKED if verdict.detail != "blocked":
            return "blocked", verdict.detail  # the dialog text its multiplexer reported (Rex)
        case (Outcome.RESULT | Outcome.BLOCKED | Outcome.IDLE_ON_JOB | Outcome.IDLE | Outcome.WORKING
              | Outcome.ERROR):
            return verdict.kind.value, None  # result, blocked; the others never end a wait (Verdict.ends)
        case _:
            assert_never(verdict.kind)


def event_file_wait(lane: str, path: Path | None, marker: dict, deadline: float,
                    alive=None) -> WaitAnswer:
    """file_wait on Herdr's event bus: the lane judged (engine) on each state change of its pane.

    A lane ends its turn after writing its result, so the change to idle or done is the moment
    to look; FILE_BACKSTOP_S covers a transition that screen detection misses, and a pane that
    moves is followed (following.follow_events). Idle or done without the line is not the end
    (the lane may wait on its own background job) unless its screen ends on an error ("failed",
    with that line) or it stays so for IDLE_GRACE_S ("quiet", with its last screen line) while no
    own job of the lane runs (own_job): the grace counts from the last time one was seen. Without
    a file (path None) idle, done and blocked end it, like `herdr agent wait`, unless its own job
    runs. failed, quiet and settled come once per send (the marker's `reported`, kept in
    ctx.REPORTED for the caller) until the lane is seen working again. The marker's checkpoints
    are read at the same moments, the backstop at most CHECKPOINT_BACKSTOP_S: a new one ends it
    ("checkpoint", its details).
    """
    tracker = Tracker(lane, path, marker, notice=bool(marker.get("notice")))
    found, error = follow_events([tracker], deadline, alive, strict=True)
    ctx.REPORTED = sorted(tracker.reported)
    if found:
        return outcome(*found[0])
    # A harness gone before it was ever seen (it exited on its prompt) is the wait's pane_gone, as polled.
    return None, "pane_gone" if error == "agent_not_found" else error


def file_wait(lane: str, path: Path | None, marker: dict, timeout: int,
              alive=None) -> WaitAnswer:
    """Until the result file is complete ("result") or the lane is blocked; idle and done do not count.

    Without a file, until the lane settles (idle, done or blocked). Either way a checkpoint
    newer than the marker's baseline ends it ("checkpoint", its details).
    A lane on another machine runs this there, in its own forwarded wait (forwarded.py); `alive`, when given,
    tells whether the waiter is still there.
    """
    ctx.REPORTED = None
    deadline = time.monotonic() + timeout / 1000
    mux = current()
    if mux.events_unavailable() is None:
        try:
            return event_file_wait(lane, path, marker, deadline, alive)
        except EventsUnavailable as error:
            log(state_path(lane, ".log"), f"no {mux.label} events ({error}); "
                + ("polling the result file" if path else "checkpoints are not watched"))
    if path is None:  # no polling loop of its own: without the event bus only the settle ends it
        return wait_state(lane, None, timeout)
    # Polling: `herdr agent wait --until blocked` paces it (and catches a dialog at once); after each
    # round the engine judges the lane as the event wait does.
    tracker = Tracker(lane, path, marker, notice=bool(marker.get("notice")))
    try:
        while True:
            if alive and not alive():
                return None, "coordinator_gone"
            tracker.refresh()
            verdict = tracker.judge()
            if verdict.ends:
                return outcome(tracker, verdict)
            left = round((deadline - time.monotonic()) * 1000)
            if left <= 0:
                return None, "timeout"
            state, error = wait_state(lane, ("blocked",), min(FILE_POLL_MS, left))
            if state or error != "timeout":  # blocked or gone: a result or checkpoint written before outranks it
                tracker.refresh()
                if (verdict := tracker.judge()).ends and verdict.kind in (Outcome.RESULT, Outcome.CHECKPOINT):
                    return outcome(tracker, verdict)
                return state, error
    finally:
        ctx.REPORTED = sorted(tracker.reported)


def tell(view: View, lane: str, kind: str, marker: dict, **options: object) -> None:
    """What this wait tells its caller about the lane's send: its assignment record and the caller's cursor
    (delivery), written once it has it."""
    delivery.stage(view, kind, via="wait", **options)


def finished(view: View, lane: str, path: Path, marker: dict, note: str, close_on_done: bool,
             reported: set[str] | None = None, *, snapshot: dict | None, seen: dict | None = None) -> str:
    """The result line is there: let the lane finish its turn, then report (and close). A result delivered before,
    though not to this caller, is given again, marked so (never lost for a caller whose cursor is gone).

    What it reports, delivers and closes on is one read of the file once the lane settled (read_result: its line and
    digest from the same bytes; a lane that rewrote it meanwhile is reported as it is now). A file with no RESULT: line
    then (being rewritten, or gone) is reported as `seen` found it (the caller's unread() answer, else read here
    before the settle)."""
    if seen is None:
        line, sha = read_result(path)
        seen = {"line": line, "sha256": sha}
    state, error = wait_state(lane, SETTLED_UNTIL, SETTLE_MS)
    if close_on_done and state == "unknown":
        # No report and nothing on its screen: it may still work. A close needs a known settled state (#159).
        known, _ = wait_state(lane, KNOWN_SETTLED, SETTLE_MS)
        state = known or state
    line, sha = read_result(path)
    if not line:
        line, sha = seen["line"], seen.get("sha256")
    line = line or "RESULT:"
    if state:
        after = f" The lane is {state}."
    elif error == "timeout":
        after = (f" The lane is still working {SETTLE_MS // 60_000} min later: stop it, or close it with "
                 f"{ctx.TOOL} close {lane} --wait.")
    else:
        after = f" The lane state is unknown ({error})."
    again = " (already delivered before: given again)" if view.delivered_elsewhere(sha) else ""
    message = (f"{mux_label()} lane {lane}: {path} ends with {line[:160]!r}{again}.{after}{note} "
               f"{result_step(lane, line, close_on_done)}")
    counts, texts = None, None
    if spec := marker.get("checkpoints"):  # recorded since the send, but the result came first
        with contextlib.suppress(LaneError):
            news = checkpoint_news(spec)
            if news.get("texts"):
                texts = list(news["texts"])
                message += f" Checkpoints since the send: {checkpoint_text(texts)}."
                counts = {**spec, "log": news.get("log", 0), "lines": news.get("lines", 0)}
    # Still working past the settle bound: told so, a re-armed wait reports its settle (engine.result_unsettled_of).
    tell(view, lane, "result", marker, line=line, sha256=sha, file=str(path),
         state=state or ("working" if error == "timeout" else None), checkpoints=counts, reported=reported)
    if close_on_done:
        if state == "unknown":
            message += (f" --close-on-done: left open: its state stayed unknown for {SETTLE_MS // 60_000} min (its "
                        f"harness reports none, so it may still work); inspect it ({ctx.TOOL} read {lane}), then "
                        f"close it with {ctx.TOOL} close {lane} --wait, or --force once you accept it.")
        elif DONE_LINE.match(line) and state in ("idle", "done"):
            try:
                # A coordinator lane with live lanes of its own is left open, as `close` without --cascade leaves it.
                _, close_message = cascade(lane, snapshot, argparse.Namespace(cascade=False)) or close_lane(
                    lane, snapshot)
            except (LaneError, OSError) as error:
                close_message = f"{lane}: close failed ({error})"
            message += " --close-on-done: " + close_message
        else:
            message += " --close-on-done: left open (not RESULT: done on an idle lane)."
    return message


def wait_message(lane: str, minutes: float, note: str = "", close_on_done: bool = False, checkpoints: bool = True, *,
                 snapshot: dict | None, view: View | None = None) -> str:
    """The wait's outcome; a lane machine that cannot be reached is reported, the lane untouched."""
    try:
        return lane_wait_message(lane, minutes, note, close_on_done, checkpoints, snapshot=snapshot, view=view)
    except LaneError as error:
        rearm = rearm_command(lane)
        return (f"{mux_label()} lane {lane}: {error}.{note} The lane itself was not touched and may still work: "
                f"check {mux_label()} ({server_status_command(None)}), then re-arm with {rearm}.")


def lane_wait_message(lane: str, minutes: float, note: str, close_on_done: bool, checkpoints: bool = True, *,
                      snapshot: dict | None, view: View | None = None) -> str:
    """Let the lane resume, run the bounded wait and describe its outcome. The target's assignment record (`view`,
    read now when not given) names what is judged: its current result path (a wait re-arms on it and never allocates
    one; none: the wait ends when the lane settles); the send's time; this caller's cursor (the result it was given
    is no news)."""
    timeout = round(minutes * 60_000)
    rearm = rearm_command(lane)
    view = view or delivery.view(lane, delivery.caller(), snapshot)
    marker = view.marker()
    result_file = view.result_path()
    spec = checkpoint_spec(lane, marker, watched=checkpoints)
    if spec:
        marker["checkpoints"] = spec
    else:
        marker.pop("checkpoints", None)
    marker["notice"] = True  # the job notice
    prior = marker.get("delivered")

    def unread() -> dict | None:
        """The result file's line and digest (one read) when it holds a result of the last send (its digest is not
        the file as that send found it: before_send) this caller was not given yet."""
        if result_file is None:
            return None
        line, sha = read_result(result_file)
        if line and not before_send(marker, sha) and sha != (prior.get("sha256") if isinstance(prior, dict) else None):
            return {"line": line, "sha256": sha}
        return None
    if (seen := unread()) is not None:
        # A fresh result this caller was not given yet: at once (a re-armed wait over it returns it again).
        return finished(view, lane, cast(Path, result_file), marker, note, close_on_done, snapshot=snapshot, seen=seen)
    error: Any  # the wait's detail (WaitAnswer), a string or an object by state
    if submission_confirmed(marker):
        resumed, error = None, None
    else:
        resumed, error = wait_state(lane, ("working",), min(RESUME_MS, timeout))
    if resumed == "blocked":  # on a dialog already (Rex ends this wait there): the wait below reports it at once
        error = None
    if resumed == "working":  # a new stretch of work: what it reported once is news again
        marker["reported"] = sorted(set(marker.get("reported") or []) - ONCE)
        marker.pop("idle_reported", None)
    reported = None
    if error in (None, "timeout"):
        if result_file or spec or view.assigned:  # the engine: a target with a record too (a bare pane, no file)
            state, error = file_wait(lane, result_file, marker, timeout)
            if ctx.REPORTED is not None:
                # The outcome this wait reports once is kept in the caller's cursor, once it has it.
                reported = set(ctx.REPORTED)
            if state == "result":
                # A result is the outcome of a watched file only.
                return finished(view, lane, cast(Path, result_file), marker, note, close_on_done, reported, snapshot=snapshot)
            if state == "checkpoint" and isinstance(error, dict):
                # A checkpoint is the outcome of a watched spec only.
                tell(view, lane, "checkpoint", marker, texts=list(error.get("texts") or []), state=error.get("state"),
                     checkpoints={**cast(dict, spec), "log": error.get("log", 0), "lines": error.get("lines", 0)},
                     reported=reported, kinds=error.get("kinds"))
                return checkpoint_message(lane, error, note)
        else:
            state, error = wait_state(lane, None, timeout)
        told = {"reported": reported}
        if state == "failed":
            spent, fields = quota.on_failure(lane, error, "wait")  # a quota error: its marker, its recovery
            tell(view, lane, "failed", marker, line=error, **told, **fields)
            before = f" before {result_file} ended with a RESULT: line" if result_file else ""
            return (f"{mux_label()} lane {lane} settled on a harness error{before}: "
                    f"{error[:200]!r}.{note} Read its pane first ({ctx.TOOL} read {lane}): if it only waits on "
                    f"its own job, re-arm with {rearm}; otherwise fix the cause or report it, then send again."
                    + spent)
        if state == "job" and isinstance(error, dict):
            tell(view, lane, "job", marker, job=error.get("job"), age_s=error.get("age_s"), idle_s=error.get("idle_s"),
                 state=error.get("state"), **told)
            ctx.CHECKPOINTED = ctx.NOTICE = True
            return job_message(lane, result_file, error, note, rearm)
        if state == "quiet":
            tell(view, lane, "quiet", marker, line=error, **told)
            return (f"{mux_label()} lane {lane} has been idle for {IDLE_GRACE_S / 60:g} min without a RESULT: line in "
                    f"{result_file} and without a background job of its own; its screen ends with {error[:200]!r}."
                    f"{note} Read its pane ({ctx.TOOL} read {lane}): if it still waits on a job of its own, "
                    f"re-arm with {rearm}; otherwise answer or report.")
        if state:
            if state == "blocked":
                dialog = f" The dialog says: {error[:300]!r}." if isinstance(error, str) and error else ""
                tell(view, lane, "blocked", marker, **told, **({"dialog": error[:300]} if dialog else {}))
                return (f"{mux_label()} lane {lane} settled: blocked.{dialog}{note} Read the dialog in full "
                        f"({ctx.TOOL} read {lane}): {DIALOG_RULE}. Then re-arm with {rearm}.")
            tell(view, lane, "settled", marker, state=state, **told)
            return f"{mux_label()} lane {lane} settled: {state}.{note} {tool_words(READ_RESULT).format(lane=lane)}"
    if error == "pane_gone" and (seen := unread()) is not None:  # it wrote its result, then exited (the pre-wait)
        return finished(view, lane, cast(Path, result_file), marker, note, close_on_done, snapshot=snapshot, seen=seen)
    if error == "pane_gone":
        tell(view, lane, "gone", marker)
    if error == "timeout":
        return (f"{mux_label()} lane {lane}: the {minutes:g}-minute wait timed out.{note} "
                f"Inspect the lane, then re-arm with {rearm} or report; never drop it.")
    if error == "coordinator_gone":
        return f"{mux_label()} lane {lane}: the waiting coordinator went away.{note}"
    if error and error.startswith(current().unresponsive):
        server = server_status_command(None)
        return (f"{mux_label()} lane {lane}: {mux_label()} did not "
                f"answer in time ({current().unresponsive}).{note} The lane itself was not touched and may still work: "
                f"check the server ({server}), then re-arm with {rearm}.")
    if error == "pane_gone":
        before = f" before {result_file} ended with a RESULT: line" if result_file else ""
        return (f"{mux_label()} lane {lane}: its pane exited or was closed{before}.{note} Read its result, then "
                f"{ctx.TOOL} status; close {lane} releases the record.")
    return f"{mux_label()} lane {lane}: the wait failed ({error}).{note} Inspect the lane and its pane."


def job_message(lane: str, result_file: Path | None, found: dict, note: str, rearm: str) -> str:
    """The job notice: idle past JOB_NOTICE_S on its own background job, not settled (exit 4, like a checkpoint)."""
    missing = f"without a RESULT: line in {result_file}" if result_file else "without settling"
    return (f"{mux_label()} lane {lane}: JOB NOTICE: {found.get('state') or 'idle'} for "
            f"{float(found.get('idle_s') or 0) / 60:.0f} min on its own background job {found.get('job')}, running "
            f"{float(found.get('age_s') or 0) / 60:.0f} min, {missing}.{note} Not settled, reported once per send: "
            f"read its pane ({ctx.TOOL} read {lane}); if it still needs that job, re-arm with {rearm}; if it waits on "
            "nothing (a stray watcher or dev server), answer or tell it to stop the job.")
