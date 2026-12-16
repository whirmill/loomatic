#!/usr/bin/env python3
"""The Rex event stream's rules (RexStream, the waker, the watch's calls) on scripted streams."""
from __future__ import annotations

import contextlib
import io
import json
import math
import os
import queue
import shutil
import sys
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_rex import CALLER, ROOT, SESSION  # noqa: E402


def rex_line(block: str, name: str, payload: dict) -> str:
    """One `rex events --all --json` line: a block event of the test session."""
    return json.dumps({"type": "session_event", "payload": {"session_id": SESSION, "event": {
        "type": "block_event", "payload": {"block_id": block, "name": name, "payload": payload}}}})


def at(second: int, micro: int = 0) -> str:
    """An updated_at as Rex writes it (nanoseconds; datetime.fromisoformat truncates to microseconds)."""
    return f"2026-12-07T10:00:{second:02d}.{micro:06d}123+00:00"


def report_line(block: str, state: str, stamp: str, *, child: str = "", msg: str | None = None,
                kind: str | None = None) -> str:
    record = {"state": state, "app": "pi", "updated_at": stamp, **({"id": child} if child else {}),
              **({"msg": msg} if msg else {}), **({"kind": kind} if kind else {})}
    return rex_line(block, "program_status_changed", {"id": child, "record": record, "reason": "report"})


class FakeClock:
    """time.monotonic and time.sleep for the backend module: sleeping moves the clock."""

    def __init__(self) -> None:
        self.now = 1000.0

    def monotonic(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.now += max(0.0, seconds)


class SilentStream:
    """A stream that carries nothing: next(timeout) moves the fake clock by the timeout."""

    def __init__(self, clock: FakeClock) -> None:
        self.clock = clock

    def next(self, timeout: float):
        self.clock.sleep(timeout)
        return None

    def close(self) -> None:
        pass


class RexStreamRulesTest(unittest.TestCase):
    """The Rex stream rules against a spy rex: what each event costs in rex calls."""

    BLOCK = "block:01-lane"

    def setUp(self) -> None:
        lib = str(ROOT / "tools/mux/lib")
        sys.path.insert(0, lib)
        sys.dont_write_bytecode = True
        try:
            from mux_lane import backend_rex
        finally:
            sys.path.remove(lib)
        self.rex = backend_rex
        self.backend = backend_rex.RexBackend()
        self.rex.LOOKED.clear()
        self.addCleanup(self.rex.LOOKED.clear)
        self.records: list[dict] = []  # what program_status answers
        self.process: dict = {"child": {"pid": 10, "name": "python3"}, "foreground": {"pid": 11, "name": "pi"},
                              "last_exit": None}
        self.closed = False
        self.calls: list[tuple[str, ...]] = []
        self.globs = 0
        spy_json = mock.patch.object(self.rex, "rex_json", side_effect=self.answer)
        spy_run = mock.patch.object(self.rex, "rex_run", side_effect=self.run_rex)
        spy_records = mock.patch.object(self.rex, "lane_records", side_effect=self.lane_records)
        for spy in (spy_json, spy_run, spy_records):
            spy.start()
            self.addCleanup(spy.stop)

    # the spy rex ------------------------------------------------------------------------------------

    def answer(self, *args: str, **_: object) -> dict:
        self.calls.append(args)
        if self.closed:
            raise self.rex.RexError("rex block call failed (agent_not_found)", self.rex.NOT_FOUND)
        if args[:2] == ("block", "call") and args[-1] == "program_status":
            return {"records": list(self.records)}
        if args[:2] == ("block", "call") and args[-1] == "process":
            return self.process
        if args[:2] == ("block", "inspect"):
            return {"session_id": SESSION}
        return {}

    def run_rex(self, *args: str, **_: object) -> str:
        self.calls.append(args)
        return ""

    def lane_records(self, *_: object) -> list:
        self.globs += 1
        return []

    def status_calls(self) -> int:
        return sum(1 for call in self.calls if call[-1:] == ("program_status",))

    def stream(self, *lines: str, blocks: list[str] | None = None):
        """A RexStream with `lines` already queued and no rex events process behind it."""
        stream = self.rex.RexStream.__new__(self.rex.RexStream)
        stream.blocks = {self.BLOCK} if blocks is None else set(blocks)
        stream.lines = queue.Queue()
        stream.pending = []
        stream.proc = mock.Mock(poll=mock.Mock(return_value=0), stdout=None)
        for line in lines:
            stream.lines.put(line)
        return stream

    def root(self, state: str, stamp: str, **fields: str) -> dict:
        return {"state": state, "app": "pi", "updated_at": stamp, **fields}

    def wait(self, stream, until=None, timeout_ms: int = 3000):
        with mock.patch.object(self.rex, "RexStream", return_value=stream):
            return self.backend.wait_state(self.BLOCK, until, timeout_ms)

    # the rules ------------------------------------------------------------------------------------------

    def test_twenty_working_reports_then_idle_take_at_most_two_status_calls(self) -> None:
        self.records = [self.root("working", at(1))]
        lines = [report_line(self.BLOCK, "working", at(2 + n), msg=f"tool {n}") for n in range(20)]
        lines.append(report_line(self.BLOCK, "idle", at(30)))
        self.assertEqual(self.wait(self.stream(*lines)), ("idle", None))
        self.assertLessEqual(self.status_calls(), 2)
        self.assertEqual(self.status_calls(), 1, self.calls)  # measured: the look after subscribing only

    def test_a_stale_queued_idle_older_than_the_looks_working_does_not_end_a_settle_wait(self) -> None:
        self.records = [self.root("working", at(5))]
        stale = report_line(self.BLOCK, "idle", at(4))  # queued before the look, delivered after it
        self.assertEqual(self.wait(self.stream(stale), timeout_ms=600), (None, "timeout"))
        self.assertEqual(self.status_calls(), 1)

    def test_an_equal_timestamp_is_kept_and_a_strictly_older_one_dropped(self) -> None:
        self.rex.looked(self.BLOCK, self.root("working", at(5, 7)))
        older = report_line(self.BLOCK, "idle", at(5, 6))
        equal = report_line(self.BLOCK, "idle", at(5, 7))  # µs truncation: another report, the same time
        stream = self.stream(older, equal)
        event = stream.next(0.5)
        self.assertEqual((event.kind, event.state), ("state", "idle"))
        self.assertEqual(event.updated_at, self.rex.parse_stamp(at(5, 7)))
        self.assertIsNone(stream.next(0.05))  # the older one was dropped, not delayed
        # Through the settle wait: the equal one ends it, after the one look.
        self.records = [self.root("working", at(5, 7))]
        self.assertEqual(self.wait(self.stream(older, equal)), ("idle", None))
        self.assertEqual(self.status_calls(), 1)
        # Another report within the same µs (other nanoseconds), written as Z or in another offset, is equal;
        # a µs earlier in another offset is older.
        for stamp in ("2026-12-07T10:00:05.000007999+00:00", "2026-12-07T10:00:05.000007999Z",
                      "2026-12-07T11:00:05.000007500+01:00"):
            with self.subTest(stamp=stamp):
                self.assertEqual(self.rex.parse_stamp(stamp), self.rex.parse_stamp(at(5, 7)))
                event = self.stream(report_line(self.BLOCK, "idle", stamp)).next(0.5)
                self.assertEqual((event.kind, event.state), ("state", "idle"))
        earlier = report_line(self.BLOCK, "idle", "2026-12-07T11:00:05.000006999+01:00")
        self.assertIsNone(self.stream(earlier).next(0.05))

    def test_child_records_cost_no_rex_call(self) -> None:
        children = [report_line(self.BLOCK, "working", at(10 + n), child=f"lane-x{n}") for n in range(5)]
        stream = self.stream(*children)
        self.assertIsNone(stream.next(0.05))
        self.assertEqual(self.calls, [])
        # A wait hears them and stays on its one look; root() never stands a child record for the harness.
        self.records = [self.root("working", at(1)), {"id": "lane-x", "state": "idle", "updated_at": at(50)}]
        self.assertEqual(self.wait(self.stream(*children), timeout_ms=400), (None, "timeout"))
        self.assertEqual(self.status_calls(), 1)
        self.assertIsNone(self.rex.root_status({"records": [{"id": "lane-x", "state": "idle", "updated_at": at(50)}]}))
        # A child record whose id is in the record only (no outer id) is still a child's.
        inner = rex_line(self.BLOCK, "program_status_changed", {"reason": "report", "record": {
            "id": "lane-x", "state": "idle", "app": "pi", "updated_at": at(60)}})
        self.assertIsNone(self.stream(inner).next(0.05))

    def test_a_removal_of_child_ids_only_costs_no_look_and_any_other_removal_looks(self) -> None:
        stream = self.stream(rex_line(self.BLOCK, "program_status_removed", {"ids": ["lane-x"], "reason": "clear"}))
        self.assertIsNone(stream.next(0.05))
        self.assertEqual(self.calls, [])
        for payload in ({"ids": [""], "reason": "clear"}, {"ids": ["lane-x", ""]}, {"ids": []}, {"ids": "lane-x"},
                        {"reason": "owner_exited"}, {}):
            with self.subTest(payload=payload):
                event = self.stream(rex_line(self.BLOCK, "program_status_removed", payload)).next(0.5)
                self.assertEqual((event.kind, event.panes), ("changed", {self.BLOCK}))
        # In a wait: a child removal adds no look; the root's removal looks (and finds the harness gone).
        self.records = [self.root("working", at(1))]
        child_gone = rex_line(self.BLOCK, "program_status_removed", {"ids": ["lane-x"]})
        self.assertEqual(self.wait(self.stream(child_gone), timeout_ms=400), (None, "timeout"))
        self.assertEqual(self.status_calls(), 1)
        self.calls.clear()
        root_gone = rex_line(self.BLOCK, "program_status_removed", {"ids": [""], "reason": "clear"})

        def cleared(stream):
            stream.lines.put(root_gone)
            return stream
        self.process = {"child": {"pid": 10, "name": "zsh"}, "foreground": {"pid": 10, "name": "zsh"}}
        with mock.patch.object(self.backend, "status", side_effect=[self.root("working", at(1)), None]) as status:
            self.assertEqual(self.wait(cleared(self.stream())), (None, "pane_gone"))
        self.assertEqual(status.call_count, 2)

    def test_an_error_root_settles_as_failed_and_blocked_keeps_its_note(self) -> None:
        self.records = [self.root("working", at(1))]
        error = report_line(self.BLOCK, "error", at(2), msg="provider overloaded")
        self.assertEqual(self.wait(self.stream(error)), ("failed", "provider overloaded"))
        self.assertEqual(self.status_calls(), 1)
        self.calls.clear()
        self.rex.LOOKED.clear()
        dialog = report_line(self.BLOCK, "blocked", at(3), msg="Allow Bash?", kind="permission")
        self.assertEqual(self.wait(self.stream(dialog)), ("blocked", "permission: Allow Bash?"))
        self.records = [self.root("idle", at(1))]  # a wait for work ends on the dialog too
        self.assertEqual(self.wait(self.stream(dialog), until=("working",)), ("blocked", "permission: Allow Bash?"))

    def test_await_submitted_with_a_state_event_takes_at_most_one_status_call(self) -> None:
        before = self.root("idle", at(1))
        self.rex.looked(self.BLOCK, before)
        stream = self.stream(report_line(self.BLOCK, "working", at(2)))
        self.assertEqual(self.backend.await_submitted(self.BLOCK, {}, before, stream), "working")
        self.assertLessEqual(self.status_calls(), 1)
        self.assertEqual(self.status_calls(), 0, self.calls)  # measured
        dialog = self.stream(report_line(self.BLOCK, "blocked", at(3), msg="Allow?", kind="permission"))
        self.assertEqual(self.backend.await_submitted(self.BLOCK, {}, before, dialog), "blocked")
        # Child records are no submission; the root's removal looks and finds the harness gone.
        self.records = []
        self.process = {"child": {"pid": 10, "name": "zsh"}, "foreground": {"pid": 10, "name": "zsh"}}
        exited = self.stream(report_line(self.BLOCK, "working", at(4), child="lane-x"),
                             rex_line(self.BLOCK, "program_status_removed", {"ids": [""], "reason": "clear"}))
        self.assertEqual(self.backend.await_submitted(self.BLOCK, {}, before, exited), "exited")
        self.assertEqual(self.status_calls(), 1)

    def test_await_submitted_judges_an_equal_time_alike_on_the_stream_and_by_a_look(self) -> None:
        # `before` (idle) again, the same µs in other nanoseconds: no submission, as a look reading it would say.
        before = self.root("idle", at(1, 5))
        self.rex.looked(self.BLOCK, before)
        again = report_line(self.BLOCK, "idle", "2026-12-07T10:00:01.000005999+00:00")
        newer = report_line(self.BLOCK, "idle", at(1, 6))
        self.assertEqual(self.backend.await_submitted(self.BLOCK, {}, before, self.stream(again, newer)), "working")
        self.assertEqual(self.status_calls(), 0, self.calls)  # the equal one cost no look either
        self.records = [before]
        with mock.patch.object(self.rex, "SUBMIT_S", 0.3):
            self.assertIsNone(self.backend.await_submitted(self.BLOCK, {}, before, self.stream(again)))
            self.assertIsNone(self.backend.await_submitted(self.BLOCK, {}, before, None))  # the look path
        # Work or a dialog decides whatever its time.
        working = report_line(self.BLOCK, "working", at(1, 5))
        self.assertEqual(self.backend.await_submitted(self.BLOCK, {}, before, self.stream(working)), "working")

    def test_await_submitted_looks_every_five_seconds_of_silence(self) -> None:
        clock = FakeClock()
        before = self.root("idle", at(1))
        self.records = [before]
        with mock.patch.object(self.rex, "time", clock), mock.patch.object(self.rex, "SUBMIT_S", 20.0):
            self.assertIsNone(self.backend.await_submitted(self.BLOCK, {}, before, SilentStream(clock)))
        self.assertEqual(self.rex.SUBMIT_BACKSTOP_S, 5.0)
        self.assertEqual(self.status_calls(), 4, self.calls)  # at 5, 10, 15 and 20 s

    def test_block_of_honours_a_passed_record(self) -> None:
        record = {"backend": "rex", "pane_id": self.BLOCK, "kind": "pi"}
        self.assertEqual(self.backend.block_of(self.BLOCK, record), (self.BLOCK, record))
        self.records = [self.root("working", at(1))]
        self.assertEqual(self.backend.look(self.BLOCK, record=record)[1], "working")
        self.assertEqual(self.globs, 0)
        self.backend.block_of(self.BLOCK)
        self.assertEqual(self.globs, 1)  # without one the records are listed, as before
        # A block with no lane record: the empty record found once is passed on, never listed again.
        self.assertEqual(self.backend.block_of(self.BLOCK, {}), (self.BLOCK, {}))
        self.assertEqual(self.backend.look(self.BLOCK, record={})[1], "working")
        self.assertEqual(self.globs, 1)
        clock = FakeClock()
        with mock.patch.object(self.rex, "time", clock), \
                mock.patch.object(self.rex, "RexStream", return_value=SilentStream(clock)):
            self.assertEqual(self.backend.wait_state(self.BLOCK, None, 3 * 60_000), (None, "timeout"))
        self.assertEqual(self.globs, 2, self.calls)  # the wait's one lookup; its 4 looks list nothing
        self.assertEqual(self.status_calls(), 1 + 1 + 4)

    def test_session_destroyed_surfaces(self) -> None:
        line = json.dumps({"type": "session_destroyed", "payload": {"session_id": SESSION}})
        event = self.stream(line).next(0.5)
        self.assertEqual((event.kind, event.panes, event.destroyed), ("changed", {self.BLOCK}, SESSION))
        # A wait on a block of that session looks and ends as gone (Rex sent no block_closed).
        self.records = [self.root("working", at(1))]

        def destroyed(stream):
            original = stream.next

            def next_event(timeout):
                event = original(timeout)
                self.closed = True  # the session and its blocks are gone by the time the wait looks
                return event
            stream.next = next_event
            return stream
        self.assertEqual(self.wait(destroyed(self.stream(line))), (None, "pane_gone"))
        self.assertEqual(self.status_calls(), 2)

    def test_a_silent_block_is_looked_at_once_per_backstop(self) -> None:
        clock = FakeClock()
        self.records = [self.root("working", at(1))]
        if not os.environ.get("LANE_FILE_BACKSTOP_S"):
            self.assertEqual(self.rex.LOOK_BACKSTOP_S, 60)
        minutes = 5
        with mock.patch.object(self.rex, "time", clock), \
                mock.patch.object(self.rex, "RexStream", return_value=SilentStream(clock)):
            self.assertEqual(self.backend.wait_state(self.BLOCK, None, minutes * 60_000), (None, "timeout"))
        # One look after subscribing, then one per LOOK_BACKSTOP_S of silence.
        self.assertEqual(self.status_calls(), 1 + round(minutes * 60 / self.rex.LOOK_BACKSTOP_S), self.calls)

    def test_codex_root_reports_are_judged_like_every_harness(self) -> None:
        self.records = [{"state": "working", "app": "codex", "updated_at": at(1)}]
        done = rex_line(self.BLOCK, "program_status_changed", {"id": "", "reason": "report", "record": {
            "state": "done", "app": "codex", "updated_at": at(2)}})
        self.assertEqual(self.wait(self.stream(done)), ("done", None))
        self.assertEqual(self.status_calls(), 1)


class Script:
    """A held event stream for an in-process watch on a fake clock: `at(second, action)` runs the action when
    the clock reaches that second and returns its event (None: no event); next(timeout) moves the clock."""

    def __init__(self, clock: FakeClock) -> None:
        self.clock = clock
        self.actions: list[tuple[float, object]] = []
        self.closed = False
        self.waker = None
        self.blocks: set[str] = set()

    def at(self, second: float, action) -> None:
        self.actions.append((second, action))
        self.actions.sort(key=lambda item: item[0])

    def next(self, timeout: float):
        end = self.clock.now + max(0.0, timeout)
        if self.actions and self.actions[0][0] <= end:
            second, action = self.actions.pop(0)
            self.clock.now = max(self.clock.now, second)
            return action()
        self.clock.now = end
        return None

    def follow(self, blocks: list[str]) -> bool:
        self.blocks = set(blocks)
        return True

    def wake_on(self, waker) -> None:
        self.waker = waker

    def __enter__(self):
        return self

    def __exit__(self, *_: object) -> None:
        self.close()

    def close(self) -> None:
        self.closed = True


class FewerCallsWatchRexTest(unittest.TestCase):
    """In process: a watch's streams, rex calls and file reads on a fake clock, and start_agent's
    rounds, against a spy rex."""

    LANES = {"lane-a": "block:01-a", "lane-b": "block:02-b", "lane-c": "block:03-c"}

    def setUp(self) -> None:
        for lib in (ROOT / "tools/mux/lib",):
            if str(lib) not in sys.path:
                sys.path.insert(0, str(lib))
        sys.dont_write_bytecode = True
        from mux_lane import backend, backend_rex, ctx, engine, events, following, ledger, results, state, watching
        self.m = mock.Mock(backend=backend, rex=backend_rex, ctx=ctx, engine=engine, events=events,
                           following=following, ledger=ledger, results=results, state=state, watching=watching)
        self.tmp = hygiene.mkdtemp("lane rex ")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.state_dir = self.tmp / "state" / "lane"
        self.state_dir.mkdir(parents=True)
        self.clock = FakeClock()
        self.start_at = self.clock.now
        self.states = {block: "working" for block in self.LANES.values()}
        self.calls: list[tuple[str, ...]] = []
        self.reads: dict[str, int] = {}
        self.opened: list[Script] = []
        self.script: Script | None = None
        patches = [
            mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.tmp / "state"), "LANE_REX": "/usr/bin/true"}),
            mock.patch.object(ctx, "LAUNCHER_BACKEND", "rex"), mock.patch.object(ctx, "TOOL", "lane"),
            mock.patch.object(ctx, "BACKEND", None), mock.patch.object(ctx, "MACHINE", None),
            mock.patch.object(ctx, "TOLD", None), mock.patch.object(ctx, "SEEN", []),
            mock.patch.object(backend_rex, "rex_json", side_effect=self.answer),
            mock.patch.object(backend_rex, "rex_run", side_effect=self.run_rex),
            mock.patch.object(backend_rex.RexBackend, "subscribe", autospec=True, side_effect=self.subscribe),
        ]
        for name in ("following", "watching", "engine"):
            patches.append(mock.patch.object(getattr(self.m, name), "time", self.clock))
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        backend_rex.LOOKED.clear()
        self.addCleanup(backend_rex.LOOKED.clear)
        for lane, block in self.LANES.items():
            self.lane_record(lane, block)
            self.send(lane, 1.0)

    # the spies ------------------------------------------------------------------------------------------

    def answer(self, *args: str, **_: object) -> dict:
        self.calls.append(args)
        if args[:2] == ("block", "call") and args[-1] == "program_status":
            block = args[args.index("-b") + 1]
            return {"records": [{"state": self.states[block], "app": "pi", "updated_at": at(1)}]}
        if args[:2] == ("block", "call") and args[-1] == "process":
            return {"child": {"pid": 10, "name": "python3"}, "foreground": {"pid": 11, "name": "pi"}, "last_exit": None}
        return {}

    def run_rex(self, *args: str, **_: object) -> str:
        self.calls.append(args)
        return ""

    def subscribe(self, _backend, panes: list[str]):
        if self.script is None:
            raise self.m.events.EventsUnavailable("no stream scripted")
        self.script.blocks = set(panes)
        script = self.script
        self.opened.append(script)
        return script

    def counting_reads(self):
        """Every read of a file the watch judges by, counted by its kind (.sent, .lane, result, ...)."""
        reads, root = self.reads, self.tmp

        def kind(path: Path) -> str | None:
            path = Path(path)
            if root not in path.parents:
                return None
            return "result" if path.name.startswith("result-") else path.suffix

        real_text, real_bytes, real_open = Path.read_text, Path.read_bytes, Path.open
        inside = [0]  # read_text and read_bytes open the file themselves on some Pythons: one read each

        def count(path) -> None:
            if not inside[0] and (name := kind(path)) is not None:
                reads[name] = reads.get(name, 0) + 1

        def read_text(path, *args, **kwargs):
            count(path)
            inside[0] += 1
            try:
                return real_text(path, *args, **kwargs)
            finally:
                inside[0] -= 1

        def read_bytes(path, *args, **kwargs):
            count(path)
            inside[0] += 1
            try:
                return real_bytes(path, *args, **kwargs)
            finally:
                inside[0] -= 1

        def open_(path, mode="r", *args, **kwargs):
            if "r" in mode and "+" not in mode:
                count(path)
            return real_open(path, mode, *args, **kwargs)

        return contextlib.ExitStack(), [mock.patch.object(Path, "read_text", read_text),
                                        mock.patch.object(Path, "read_bytes", read_bytes),
                                        mock.patch.object(Path, "open", open_)]

    def status_calls(self) -> int:
        return sum(1 for call in self.calls if call[-1:] == ("program_status",))

    # lanes ------------------------------------------------------------------------------------------------

    def lane_record(self, lane: str, block: str, **extra: str) -> None:
        result = self.tmp / f"result-{lane}.md"
        record = {"backend": "rex", "pane_id": block, "tab_id": "window:01", "workspace_id": SESSION, "kind": "pi",
                  "cwd": str(self.tmp), "coordinator": CALLER, "started": 1.0, "generation": f"gen-{lane}",
                  "result_file": str(result), **extra}
        self.m.state.write_json(self.state_dir / f"{lane}.lane", record)
        result.write_text("Working on it.\n")  # no RESULT: line yet

    def send(self, lane: str, when: float) -> None:
        """A send marker as `send` writes it (a new send: a new tracker)."""
        result = self.tmp / f"result-{lane}.md"
        self.m.state.write_json(self.state_dir / f"{lane}.sent", {"time": when, "file": str(result), "sha256": None})

    def report(self, lane: str, state: str):
        """An action: the lane's harness reports `state` (a root report)."""
        def action():
            self.states[self.LANES[lane]] = state
            return self.m.backend.Event("state", {self.LANES[lane]}, state=state)
        return action

    def watch(self, lanes, minutes: float):
        watch = self.m.watching.Watch(list(lanes), minutes)
        return watch, watch.run()

    # the tests --------------------------------------------------------------------------------------------

    def test_an_idle_watch_of_three_working_lanes_reads_its_files_only_at_its_backstops(self) -> None:
        self.script = Script(self.clock)
        marks: dict[str, dict[str, int]] = {}
        for second in range(1, 30):
            for lane in self.LANES:
                self.script.at(self.start_at + second, self.report(lane, "working"))  # working -> working
        self.script.at(self.start_at + 1.5, lambda: marks.setdefault("first", dict(self.reads)) and None)
        self.script.at(self.start_at + 29.5, lambda: marks.setdefault("last", dict(self.reads)) and None)
        stack, spies = self.counting_reads()
        with stack:
            for spy in spies:
                stack.enter_context(spy)
            _, (message, code) = self.watch(self.LANES, 0.5)
        self.assertIn("no event from", message)
        self.assertEqual(code, 0)
        self.assertEqual(len(self.opened), 1)
        first, last = marks["first"], marks["last"]
        during = {kind: last.get(kind, 0) - first.get(kind, 0) for kind in set(first) | set(last)}
        # 84 working -> working reports over 28 s: no `.sent` or `.lane` read at all, each result file and
        # checkpoint log only at the checkpoint backstop (CHECKPOINT_BACKSTOP_S, 15 s), no rex call either.
        self.assertEqual(during.get(".sent", 0), 0, during)
        self.assertEqual(during.get(".lane", 0), 0, during)
        backstops = math.ceil(28 / self.m.following.CHECKPOINT_BACKSTOP_S)
        self.assertLessEqual(during.get("result", 0), len(self.LANES) * backstops, during)
        self.assertLessEqual(during.get(".checkpoints", 0), len(self.LANES) * backstops, during)
        self.assertLessEqual(sum(self.reads.values()), 80, self.reads)  # the round's start and the timeout's end
        self.assertEqual(self.status_calls(), 2 * len(self.LANES), self.calls)  # one round: the look and its re-read
        print(f"\n[rex-calls] idle 3-lane watch, 30 s: file reads {dict(sorted(self.reads.items()))}, during the working "
              f"stretch {dict(sorted(during.items()))}; rex calls {len(self.calls)}", file=sys.stderr)

    def test_a_result_written_while_working_is_judged_at_the_next_sighting_not_the_backstop(self) -> None:
        self.script = Script(self.clock)
        result = self.tmp / "result-lane-b.md"
        for second in range(1, 30):
            self.script.at(self.start_at + second, self.report("lane-b", "working"))
        self.script.at(self.start_at + 3.5, lambda: result.write_text("Done.\nRESULT: done\n") and None)
        self.m.ledger.stage()
        stack, spies = self.counting_reads()
        with stack:
            for spy in spies:
                stack.enter_context(spy)
            _, (message, _) = self.watch(self.LANES, 0.5)
        self.assertIn("ends with 'RESULT: done'", message)
        self.assertLess(self.clock.now - self.start_at, 4 + self.m.following.COALESCE_S + 0.01,
                        "at the working report after the write (4 s), not at the 15 s backstop")
        # The working -> working reports before the write read nothing: the result files are read at the start,
        # by lane-b's judge once its stat changed (with its digest), by the coalescing re-read and the message.
        self.assertLessEqual(self.reads.get("result", 0), 8, self.reads)  # measured: 8

    def test_a_watch_across_three_sends_keeps_one_stream(self) -> None:
        self.script = Script(self.clock)
        for number, second in enumerate((5, 10, 15), 2):
            def resend(number=number, second=second):
                self.send("lane-a", float(number))
                return self.report("lane-a", "working")()
            self.script.at(self.start_at + second, resend)
        watch, (message, _) = self.watch(self.LANES, 0.5)
        self.assertIn("no event from", message)
        self.assertEqual(len(self.opened), 1, "one stream across the sends")
        self.assertTrue(self.opened[0].closed, "closed when the watch ends")
        self.assertEqual(watch.trackers["lane-a"].since, 4.0, "the third send is followed")
        # One look per lane and round (4 rounds), and one re-read after the only subscription.
        self.assertEqual(self.status_calls(), 4 * len(self.LANES) + len(self.LANES), self.calls)
        print(f"\n[rex-calls] watch across 3 sends: {len(self.opened)} stream, {self.status_calls()} program_status",
              file=sys.stderr)

    def test_degraded_mode_opens_no_stream_per_round(self) -> None:
        self.script = Script(self.clock)

        def dies():
            raise self.m.events.EventsUnavailable("rex events ended (the server went away?)")
        self.script.at(self.start_at + 3, dies)
        sends = iter((2.0, 3.0))

        def waits(_waker, timeout: float) -> bool:  # the polling watch's pause, on the fake clock
            before = self.clock.now
            self.clock.sleep(timeout)
            for second in (10, 20):
                if before < self.start_at + second <= self.clock.now:
                    self.send("lane-b", next(sends))
            return False
        with mock.patch.object(self.m.events.Waker, "wait", autospec=True, side_effect=waits):
            watch, (message, _) = self.watch(self.LANES, 0.5)
        self.assertIn("no event from", message)
        self.assertEqual(len(self.opened), 1, "the stream that died, and none in any polled round after it")
        self.assertTrue(self.opened[0].closed)
        self.assertEqual(watch.trackers["lane-b"].since, 3.0, "the polled rounds still follow the sends")

    def test_the_last_local_lane_closed_drops_the_held_stream_while_remote_lanes_remain(self) -> None:
        self.lane_record("lane-r", "block:09-r", machine="box2", target="me@box2.lan")
        self.send("lane-r", 1.0)
        self.script = Script(self.clock)

        def close_lane_a():
            (self.state_dir / "lane-a.lane").unlink()  # `lane close lane-a` (its record; no event about it yet)
        self.script.at(self.start_at + 2, close_lane_a)
        seen: list[bool] = []

        def remote(op: str, *args: str, **_: object) -> dict:
            if op != "lanes":
                return {}
            limit = time.monotonic() + 5  # real time: the main thread waits on the machine's news alone
            while not self.script.closed and time.monotonic() < limit:
                time.sleep(0.01)
            seen.append(self.script.closed)
            return {"lanes": [{"lane": "lane-r", "state": "idle", "error": None, "complete": True,
                               "result": "RESULT: done", "checkpoints": None, "job": None, "quiet_s": 0.0,
                               "idle_s": 0.0, "reported": [],
                               "verdict": {"kind": "result", "ends": True, "detail": "RESULT: done"}}]}
        self.m.ledger.stage()
        with mock.patch.object(self.m.watching, "remote", side_effect=remote), \
                mock.patch.object(self.m.results, "remote", side_effect=remote):
            _, (message, _) = self.watch(["lane-a", "lane-r"], 0.5)
        self.assertIn("on box2 ends with 'RESULT: done'", message)
        self.assertEqual(len(self.opened), 1)
        self.assertEqual(seen, [True], "the stream is closed once no local lane is left, not when the watch ends")

    def test_a_watch_with_no_waker_polls_at_the_unwoken_tick(self) -> None:
        tracker = self.m.watching.Watch(["lane-a"], 0.5).tracker("lane-a")
        held = self.m.following.Held(None)  # Waker() failed: nothing can wake a pause
        held.unwoken_tick = 1.0  # a machine's thread posts its news
        held.stream = stream = Script(self.clock)
        pauses: list[float] = []

        def sleep(seconds: float) -> None:
            pauses.append(seconds)
            FakeClock.sleep(self.clock, seconds)
        news = self.start_at + 3.2  # a machine's news, seen when `stop` is asked next
        with mock.patch.object(self.clock, "sleep", side_effect=sleep):
            found, error, _ = self.m.watching.follow_here(
                [tracker], self.clock.now + 30, stop=lambda: self.clock.now >= news,
                tick=self.m.watching.WATCH_TICK_S, bus=False, held=held)
        self.assertEqual((found, error), ([], "stopped"))
        self.assertTrue(stream.closed, "polled: the held stream is dropped")
        self.assertTrue(pauses and max(pauses) <= 1.0, pauses)
        self.assertLess(self.clock.now - news, 1.0 + 1e-9, "seen within the unwoken tick, not at WATCH_POLL_S")

    def test_a_polled_watch_drops_the_held_stream_even_when_its_first_poll_ends_it(self) -> None:
        (self.tmp / "result-lane-a.md").write_text("Done.\nRESULT: done\n")
        self.states[self.LANES["lane-a"]] = "idle"
        tracker = self.m.watching.Watch(["lane-a"], 0.5).tracker("lane-a")
        held = self.m.following.Held(None)
        held.stream = stream = Script(self.clock)
        found, error, _ = self.m.watching.follow_here([tracker], self.clock.now + 30, bus=False, held=held)
        self.assertEqual([verdict.kind for _, verdict in found], ["result"], (found, error))
        self.assertTrue(stream.closed)

    def finishes(self, lane: str):
        """An action: the lane writes its RESULT: line and reports idle (the event)."""
        def action():
            (self.tmp / f"result-{lane}.md").write_text("Done.\nRESULT: done\n")
            return self.report(lane, "idle")()
        return action

    def run_due(self, seconds: float, script: Script | None = None) -> None:
        """A sleep on the fake clock that runs the actions of `script` (the watch's) it passes (their events go
        nowhere)."""
        script = script or self.script
        FakeClock.sleep(self.clock, seconds)
        while script.actions and script.actions[0][0] <= self.clock.now:
            script.actions.pop(0)[1]()

    def assert_both_in_one_watch(self, message: str, by: float) -> None:
        self.assertIn("Summary (2 events):\n", message)
        for lane in ("lane-a", "lane-b"):
            self.assertIn(f"result-{lane}.md ends with 'RESULT: done'", message)
        self.assertLessEqual(self.clock.now - self.start_at, by + 1e-6, "within the coalescing second")

    def test_a_polled_watch_reports_two_lanes_that_finish_in_the_same_second(self) -> None:
        """Without an event stream a poll can fall between two lanes' results of the same second
        (lane-a at 4.9 s, lane-b at 5.4 s, the poll at 5 s); it waits COALESCE_S for the others as a wake on
        the stream does, and one watch reports both."""
        timetable = Script(self.clock)  # no stream: self.script stays None, so subscribe refuses (polled)
        timetable.at(self.start_at + 4.9, self.finishes("lane-a"))
        timetable.at(self.start_at + 5.4, self.finishes("lane-b"))

        def sleep(seconds: float) -> None:
            self.run_due(seconds, timetable)

        def waits(_waker, timeout: float) -> bool:  # the polled watch's pause, on the fake clock
            sleep(timeout)
            return False
        self.m.ledger.stage()
        with mock.patch.object(self.clock, "sleep", side_effect=sleep), \
                mock.patch.object(self.m.events.Waker, "wait", autospec=True, side_effect=waits):
            _, (message, _) = self.watch(["lane-a", "lane-b"], 0.5)
        self.assertEqual(self.opened, [], "polled")
        self.assert_both_in_one_watch(message, 5 + self.m.following.COALESCE_S)

    def test_a_wake_within_the_coalescing_second_does_not_cut_it_short(self) -> None:
        """A next() woken early within the second a wake on lane-a waits for the others (a
        machine's news) waits on: lane-b's result 0.6 s later is in the same watch."""
        self.script = Script(self.clock)
        self.script.at(self.start_at + 2, self.finishes("lane-a"))
        self.script.at(self.start_at + 2.3, lambda: None)  # woken: next() returns no event
        self.script.at(self.start_at + 2.6, self.finishes("lane-b"))
        self.m.ledger.stage()
        _, (message, _) = self.watch(["lane-a", "lane-b"], 0.5)
        self.assert_both_in_one_watch(message, 2 + self.m.following.COALESCE_S)

    def test_a_stream_that_ends_within_the_coalescing_second_sleeps_the_rest(self) -> None:
        """The stream ending within that second does not end it: the rest is slept, then lane-b,
        whose result came 0.6 s after lane-a's, is read again and reported with it."""
        self.script = Script(self.clock)
        self.script.at(self.start_at + 2, self.finishes("lane-a"))

        def ends():
            raise self.m.events.EventsUnavailable("rex events ended (the server went away?)")
        self.script.at(self.start_at + 2.3, ends)
        self.script.at(self.start_at + 2.6, self.finishes("lane-b"))
        self.m.ledger.stage()
        with mock.patch.object(self.clock, "sleep", side_effect=self.run_due):
            _, (message, _) = self.watch(["lane-a", "lane-b"], 0.5)
        self.assert_both_in_one_watch(message, 2 + self.m.following.COALESCE_S)

    def test_a_remote_worker_result_wakes_the_watch_at_once_not_at_its_tick(self) -> None:
        self.assertEqual(self.m.watching.WATCH_TICK_S, 10)
        for patch in (mock.patch.object(self.m.watching, "time", time), mock.patch.object(self.m.following, "time", time),
                      mock.patch.object(self.m.engine, "time", time)):
            patch.start()
            self.addCleanup(patch.stop)
        self.lane_record("lane-r", "block:09-r", machine="box2", target="me@box2.lan")
        self.send("lane-r", 1.0)
        stream = self.m.rex.RexStream.__new__(self.m.rex.RexStream)  # a silent stream with its reader's pipe
        stream.blocks, stream.lines, stream.pending = {self.LANES["lane-a"]}, queue.Queue(), []
        stream._ready = os.pipe()
        stream._reading = False  # no reader thread: close() (the watch's end) closes both ends
        stream.proc = mock.Mock(poll=mock.Mock(return_value=0), stdout=None)
        answered: list[float] = []

        def remote(op: str, *args: str, **_: object) -> dict:
            if op != "lanes":
                return {}
            time.sleep(0.3)
            answered.append(time.monotonic())
            return {"lanes": [{"lane": "lane-r", "state": "idle", "error": None, "complete": True,
                               "result": "RESULT: done", "checkpoints": None, "job": None, "quiet_s": 0.0,
                               "idle_s": 0.0, "reported": [],
                               "verdict": {"kind": "result", "ends": True, "detail": "RESULT: done"}}]}
        self.m.ledger.stage()
        self.script = stream
        with mock.patch.object(self.m.watching, "remote", side_effect=remote), \
                mock.patch.object(self.m.results, "remote", side_effect=remote):
            began = time.monotonic()
            _, (message, _) = self.watch(["lane-a", "lane-r"], 1)
            ended = time.monotonic()
        self.assertIn("on box2 ends with 'RESULT: done'", message)
        self.assertEqual(len(answered), 1)
        self.assertLess(ended - answered[0], 1.0, "woken by the worker, not at the 10 s tick")
        self.assertLess(ended - began, 5.0)
        print(f"\n[rex-calls] remote worker result -> watch exit: {ended - answered[0]:.3f} s", file=sys.stderr)

    def test_a_watch_across_three_sends_keeps_one_live_rex_stream_woken_by_its_lines(self) -> None:
        """The held-stream reuse on a real RexStream (its reader's pipe, follow, wake_on and next on the watch's
        Waker) rather than the Script stub: three sends, then the lane's result, on one stream."""
        for patch in (mock.patch.object(self.m.watching, "time", time), mock.patch.object(self.m.following, "time", time),
                      mock.patch.object(self.m.engine, "time", time)):
            patch.start()
            self.addCleanup(patch.stop)
        block = self.LANES["lane-a"]
        stream = self.m.rex.RexStream.__new__(self.m.rex.RexStream)  # its reader is the test: lines and their signal
        stream.blocks, stream.lines, stream.pending = None, queue.Queue(), []
        stream._ready = os.pipe()
        stream._reading = False  # no reader thread: close() (the watch's end) closes both ends
        stream.proc = mock.Mock(poll=mock.Mock(return_value=0), stdout=None)
        followed: list[set[str] | None] = []
        real_follow = stream.follow

        def follow(blocks: list[str]) -> bool:
            followed.append(set(blocks))
            return real_follow(blocks)
        stream.follow = follow

        def push(state: str, second: int) -> None:
            stream.lines.put(report_line(block, state, at(second)))
            stream._signal(stream._ready)

        def lane_works() -> None:
            for number in (2, 3, 4):  # `lane send lane-a`: its marker, then the harness reports working
                time.sleep(0.3)
                self.send("lane-a", float(number))
                push("working", 10 + number)
            time.sleep(0.3)
            (self.tmp / "result-lane-a.md").write_text("Done.\nRESULT: done\n")
            self.states[block] = "idle"
            push("idle", 20)
        self.m.ledger.stage()
        self.script = stream
        worker = threading.Thread(target=lane_works, daemon=True)
        began = time.monotonic()
        worker.start()
        watch, (message, _) = self.watch(["lane-a"], 1)
        ended = time.monotonic()
        worker.join(5)
        self.assertIn("ends with 'RESULT: done'", message)
        self.assertEqual(len(self.opened), 1, "one stream across the sends")
        self.assertIs(stream.waker, watch.waker, "the watch's waker ends a wait on it")
        self.assertIsNone(stream._ready, "closed when the watch ends")
        self.assertEqual(watch.trackers["lane-a"].since, 4.0, "the third send is followed")
        self.assertEqual(followed, [], "the same pane each round: no retarget needed")
        self.assertLess(ended - began, 5.0, "woken by its lines, not at the 10 s tick")
        self.assertLessEqual(self.status_calls(), 4 + 1, self.calls)  # a look per round, one re-read after subscribing
        print(f"\n[rex-calls] live RexStream watch across 3 sends: {len(self.opened)} stream, {self.status_calls()} "
              f"program_status, {ended - began:.2f} s", file=sys.stderr)

    def test_start_agent_asks_one_process_and_one_capture_per_round(self) -> None:
        backend = self.m.rex.RexBackend()
        block = self.LANES["lane-a"]

        def answer(*args: str, **kwargs: object) -> dict:
            if args[-1:] == ("program_status",):  # a harness that reports nothing at startup
                self.calls.append(args)
                return {"records": []}
            return self.answer(*args, **kwargs)

        def screen(*args: str, **_: object) -> str:
            self.calls.append(args)
            return "pi v1\n> \n" if args[:1] == ("capture",) else ""
        with mock.patch.object(self.m.rex, "rex_json", side_effect=answer), \
                mock.patch.object(self.m.rex, "rex_run", side_effect=screen), \
                mock.patch.object(self.m.rex, "time", self.clock), \
                mock.patch.object(self.m.rex, "QUIET_READY_S", 2.0), \
                mock.patch.object(self.m.rex, "RexStream", return_value=SilentStream(self.clock)):
            backend.start_agent("lane-a", "pi", block, {}, [])
        rounds = self.status_calls()
        processes = sum(1 for call in self.calls if call[-1:] == ("process",))
        captures = sum(1 for call in self.calls if call[:1] == ("capture",))
        self.assertGreaterEqual(rounds, 5, self.calls)  # still for 2 s at a round per half second
        self.assertEqual(processes, rounds, self.calls)
        self.assertEqual(captures, rounds, self.calls)
        print(f"\n[rex-calls] start_agent (silent harness, 2 s still): {rounds} rounds, {processes} process, "
              f"{captures} capture", file=sys.stderr)


class WakerRexStreamTest(unittest.TestCase):
    """events.Waker on a RexStream: a set waker ends a wait at once; queued lines still come first."""

    def setUp(self) -> None:
        lib = str(ROOT / "tools/mux/lib")
        if lib not in sys.path:
            sys.path.insert(0, lib)
        from mux_lane import backend_rex, events
        self.rex, self.events = backend_rex, events

    def stream(self):
        stream = self.rex.RexStream.__new__(self.rex.RexStream)
        stream.blocks, stream.lines, stream.pending = {"block:01-lane"}, queue.Queue(), []
        stream._ready = os.pipe()
        stream._reading = False  # close() closes both ends
        stream.proc = mock.Mock(poll=mock.Mock(return_value=0), stdout=None)
        self.addCleanup(stream.close)
        return stream

    def test_a_close_before_the_reader_runs_leaves_no_pipe_end_open(self) -> None:
        """The stream that carries nothing is closed in __init__ before its reader thread ran:
        the reader, run after it, still closes the pipe's write end."""
        pipes: list[tuple[int, int]] = []
        closed: set[int] = set()
        deferred: list[threading.Thread] = []
        real_pipe, real_close = os.pipe, os.close

        def pipe() -> tuple[int, int]:
            pipes.append(real_pipe())
            return pipes[-1]

        def close(fd: int) -> None:
            real_close(fd)
            closed.add(fd)

        class Thread(threading.Thread):  # started only once __init__ has given up
            def start(self) -> None:
                deferred.append(self)
        proc = mock.Mock(poll=mock.Mock(return_value=0), stdout=io.StringIO(""))
        stream = self.rex.rex_provider  # the stream itself is the Rex provider's (mux_rex.provider.RexStream)
        with mock.patch.object(stream.os, "pipe", side_effect=pipe), \
                mock.patch.object(stream.os, "close", side_effect=close), \
                mock.patch.object(stream.threading, "Thread", Thread), \
                mock.patch.object(stream.subprocess, "Popen", return_value=proc), \
                mock.patch.object(self.rex, "rex_bin", return_value="/usr/bin/true"), \
                mock.patch.object(self.rex, "rex_run", return_value=""), \
                mock.patch.object(stream, "STREAM_READY_S", 0.05), \
                mock.patch.object(stream, "STREAM_REPROBE_S", 0.01):
            with self.assertRaises(self.events.EventsUnavailable):
                self.rex.RexStream(["block:01-lane"])
            self.assertEqual(len(pipes), 1)
            self.assertEqual(closed & set(pipes[0]), {pipes[0][0]}, "close() leaves the write end to the reader")
            for thread in deferred:
                thread.run()
        self.assertEqual(closed & set(pipes[0]), set(pipes[0]))

    def test_a_set_waker_ends_next_at_once_and_a_line_still_wakes_it(self) -> None:
        waker = self.events.Waker()
        self.addCleanup(waker.close)
        stream = self.stream()
        stream.wake_on(waker)
        threading.Timer(0.2, waker.set).start()
        began = time.monotonic()
        self.assertIsNone(stream.next(10))
        self.assertLess(time.monotonic() - began, 1.0)
        line = report_line("block:01-lane", "idle", at(5))

        def put() -> None:
            stream.lines.put(line)
            stream._signal(stream._ready)
        threading.Timer(0.2, put).start()
        began = time.monotonic()
        event = stream.next(10)
        self.assertEqual((event.kind, event.state), ("state", "idle"))
        self.assertLess(time.monotonic() - began, 1.0)
        self.assertTrue(stream.follow(["block:02-other"]))
        stream.lines.put(line)
        stream._signal(stream._ready)
        self.assertIsNone(stream.next(0.2), "a line about a block it no longer follows is no event")


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
