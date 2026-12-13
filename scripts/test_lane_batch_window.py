#!/usr/bin/env python3
"""Tests for issue #131: 30 s default multi-lane batch window and batching ledger fields."""
from __future__ import annotations

import contextlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import threading
import time
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_CODEX, temporary_directory  # noqa: E402
from test_lane_core import ROOT, TOOL, lane_events, lane_module, no_auto_prune, path_without_ff  # noqa: E402
from test_lane_rex import CALLER, LaneRexTestCase, SESSION  # noqa: E402
from test_lane_rex_stream import Script, at  # noqa: E402
from test_lane_watch_batching import FAKE_HERDR  # noqa: E402


class FakeClock:
    """Fake time module for deterministic 30 s batch-window tests without real sleeps."""

    def __init__(self, start_mono: float = 1000.0, start_wall: float = 1797184800.0) -> None:
        self.start_mono = start_mono
        self.start_wall = start_wall
        self.now = start_mono

    def monotonic(self) -> float:
        return self.now

    def time(self) -> float:
        return self.start_wall + (self.now - self.start_mono)

    def sleep(self, seconds: float) -> None:
        self.now += max(0.0, seconds)

    @staticmethod
    def strftime(fmt: str, t=None) -> str:
        return time.strftime(fmt, t) if t is not None else time.strftime(fmt)


def iso_epoch(stamp: str) -> float:
    return datetime.fromisoformat(stamp).timestamp()


class FakeClockWatchWindowTests(unittest.TestCase):
    """Deterministic fake-clock tests of `watch_main` covering default 30 s multi-lane window,
    1 s single-lane default, CLI/env/0 overrides, urgent event release, and ledger fields."""

    LANES = {"lane-a": "block:01-a", "lane-b": "block:02-b", "lane-c": "block:03-c"}

    def setUp(self) -> None:
        lib = str(ROOT / "mux/lib")
        if lib not in sys.path:
            sys.path.insert(0, lib)
        sys.dont_write_bytecode = True
        from mux_lane import backend, backend_rex, cli, ctx, engine, events, following, ledger, results, state, watching
        self.m = mock.Mock(
            backend=backend,
            rex=backend_rex,
            cli=cli,
            ctx=ctx,
            engine=engine,
            events=events,
            following=following,
            ledger=ledger,
            results=results,
            state=state,
            watching=watching,
        )
        self.tmp = hygiene.mkdtemp("batch-win-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.xdg_state = self.tmp / "state"
        self.state_dir = self.xdg_state / "lane"
        self.state_dir.mkdir(parents=True)
        self.clock = FakeClock()
        self.start_at = self.clock.now
        self.states: dict[str, str] = {block: "working" for block in self.LANES.values()}
        self.notes: dict[str, str | None] = {block: None for block in self.LANES.values()}
        self.gone: set[str] = set()
        self.script: Script | None = None
        env_patch = {
            "XDG_STATE_HOME": str(self.xdg_state),
            "LANE_REX": "/usr/bin/true",
            "REX_BLOCK": CALLER,
            "LANE_AUTO_PRUNE": "0",
        }
        patches = [
            mock.patch.dict(os.environ, env_patch),
            mock.patch.object(ctx, "LAUNCHER_BACKEND", "rex"),
            mock.patch.object(ctx, "TOOL", "lane"),
            mock.patch.object(ctx, "BACKEND", None),
            mock.patch.object(ctx, "MACHINE", None),
            mock.patch.object(ctx, "TOLD", None),
            mock.patch.object(ctx, "SEEN", []),
            mock.patch.object(ctx, "WATCH_COALESCE_S", None),
            mock.patch.object(ctx, "WATCH_REARM", ""),
            mock.patch.object(ctx, "WATCH_LINES", {}),
            mock.patch.object(ctx, "DELIVERING", False),
            mock.patch.object(ctx, "STOPPING", False),
            mock.patch.object(ctx, "REPLACED_MARKERS", []),
            mock.patch.object(backend_rex, "rex_json", side_effect=self.answer),
            mock.patch.object(backend_rex, "rex_run", return_value=""),
            mock.patch.object(backend_rex.RexBackend, "subscribe", autospec=True, side_effect=self.subscribe),
            mock.patch.object(watching, "own_group", return_value=None),
            mock.patch.object(watching, "async_list", return_value=False),
        ]
        for name in ("following", "watching", "engine"):
            patches.append(mock.patch.object(getattr(self.m, name), "time", self.clock))
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        os.environ.pop("LANE_WATCH_COALESCE_S", None)
        os.environ.pop("HERDR_PANE_ID", None)
        os.environ.pop("HERDR_ENV", None)
        backend_rex.LOOKED.clear()
        self.addCleanup(backend_rex.LOOKED.clear)
        self.reset_lanes()

    def reset_lanes(self) -> None:
        self.clock.now = self.start_at
        self.states = {block: "working" for block in self.LANES.values()}
        self.notes = {block: None for block in self.LANES.values()}
        self.gone.clear()
        self.m.rex.LOOKED.clear()
        for path in self.state_dir.iterdir():
            if path.is_file():
                path.unlink()
        for lane, block in self.LANES.items():
            result = self.tmp / f"result-{lane}.md"
            result.write_text("Working on it.\n")
            self.m.state.write_json(
                self.state_dir / f"{lane}.lane",
                {
                    "backend": "rex",
                    "pane_id": block,
                    "tab_id": "window:01",
                    "workspace_id": SESSION,
                    "kind": "pi",
                    "cwd": str(self.tmp),
                    "coordinator": CALLER,
                    "started": 1.0,
                    "generation": f"gen-{lane}",
                    "result_file": str(result),
                },
            )
            self.m.state.write_json(
                self.state_dir / f"{lane}.sent",
                {
                    "v": 2,
                    "time": 1.0,
                    "send": 1,
                    "submitted": "working",
                    "file": str(result),
                    "sha256": None,
                    "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
                },
            )

    def answer(self, *args: str, **_: object) -> dict:
        if args[:2] == ("block", "call") and args[-1] == "program_status":
            block = args[args.index("-b") + 1]
            if block in self.gone:
                raise self.m.rex.RexError("rex block call failed (agent_not_found)", self.m.rex.NOT_FOUND)
            state = self.states[block]
            note = self.notes.get(block)
            record: dict = {"state": state, "app": "pi", "updated_at": at(1)}
            if note is not None:
                record["msg"] = note
            return {"records": [record]}
        if args[:2] == ("block", "call") and args[-1] == "process":
            block = args[args.index("-b") + 1]
            if block in self.gone:
                raise self.m.rex.RexError("rex block call failed (agent_not_found)", self.m.rex.NOT_FOUND)
            return {"child": {"pid": 10, "name": "python3"}, "foreground": {"pid": 11, "name": "pi"}, "last_exit": None}
        return {}

    def subscribe(self, _backend, panes: list[str]):
        if self.script is None:
            raise self.m.events.EventsUnavailable("no stream scripted")
        self.script.blocks = set(panes)
        return self.script

    def report(self, lane: str, state: str, *, note: str | None = None):
        block = self.LANES[lane]

        def action():
            self.states[block] = state
            self.notes[block] = note
            mapped_state = "idle" if state == "error" else state
            return self.m.backend.Event("state", {block}, state=mapped_state, note=note)

        return action

    def emit_checkpoint(
        self,
        lane: str,
        text: str,
        *,
        kind: str | None = "summary",
        stamp: str | None = "2026-12-13T18:00:10+0000",
        raw_line: str | None = None,
    ):
        block = self.LANES[lane]

        def action():
            cp_path = self.state_dir / f"{lane}.checkpoints"
            if raw_line is not None:
                line = raw_line
            else:
                entry: dict = {"pane": block, "text": text}
                if stamp is not None:
                    entry["time"] = stamp
                if kind is not None:
                    entry["kind"] = kind
                line = json.dumps(entry)
            with cp_path.open("a", encoding="utf-8") as handle:
                handle.write(line + "\n")
            return self.report(lane, "working")()

        return action

    def emit_result(self, lane: str):
        def action():
            (self.tmp / f"result-{lane}.md").write_text("All done.\nRESULT: done\n")
            return self.report(lane, "idle")()

        return action

    def emit_gone(self, lane: str):
        block = self.LANES[lane]

        def action():
            self.gone.add(block)
            return self.m.backend.Event("changed", {block}, moved=False)

        return action

    def run_watch_main(self, *argv: str, env_extra: dict[str, str | None] | None = None) -> tuple[int, str]:
        self.m.ctx.WATCH_COALESCE_S = None
        self.m.ctx.WATCH_REARM = ""
        self.m.ctx.TOLD = None
        self.m.ctx.SEEN = []
        self.m.ctx.WATCH_LINES = {}
        self.m.ctx.DELIVERING = False
        self.m.ctx.STOPPING = False
        self.m.ctx.REPLACED_MARKERS = []
        parser = self.m.cli.build_parser()
        args = parser.parse_args(["watch", *argv])
        buf = io.StringIO()
        saved: dict[str, str | None] = {}
        for key, value in (env_extra or {}).items():
            saved[key] = os.environ.get(key)
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
        try:
            with contextlib.redirect_stdout(buf):
                code = self.m.watching.watch_main(args, parser)
        finally:
            for key, old in saved.items():
                if old is None:
                    os.environ.pop(key, None)
                else:
                    os.environ[key] = old
        return code, buf.getvalue()

    def events_of(self, lane: str, ev: str | None = None) -> list[dict]:
        rows = self.m.ledger.events(lane)
        return [row for row in rows if ev is None or row.get("ev") == ev]

    def run_due(self, seconds: float, script: Script) -> None:
        FakeClock.sleep(self.clock, seconds)
        while script.actions and script.actions[0][0] <= self.clock.now:
            script.actions.pop(0)[1]()

    # Criterion 1 & 3: default 30 s multi-lane, 1 s single-lane, overrides -------------------------

    def test_multi_lane_watch_defaults_to_30s_window_and_records_ledger_fields(self) -> None:
        self.script = Script(self.clock)
        stamp_a = "2026-12-13T18:00:10+0000"
        stamp_b = "2026-12-13T18:00:28+0000"
        self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "step a", kind="summary", stamp=stamp_a))
        self.script.at(self.start_at + 20.0, self.emit_checkpoint("lane-b", "step b", kind="summary", stamp=stamp_b))

        code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "2")
        elapsed_from_first = self.clock.now - (self.start_at + 2.0)

        self.assertEqual(code, 4, out)
        self.assertIn("step a", out)
        self.assertIn("step b", out)
        self.assertIn("Summary (2 events):", out)
        self.assertGreaterEqual(elapsed_from_first, 29.0, f"expected ~30 s default multi-lane window, got {elapsed_from_first:.2f}s")
        self.assertLessEqual(elapsed_from_first, 31.0, f"exceeded 30 s default multi-lane window: {elapsed_from_first:.2f}s")

        # Default window is not repeated as an explicit --coalesce-s on Re-arm.
        rearm = [line for line in out.splitlines() if line.startswith("Re-arm:")]
        self.assertEqual(len(rearm), 1, out)
        self.assertNotIn("--coalesce-s", rearm[0])

        # Ledger: armed carries coalesce_s=30.0 on both lanes.
        for lane in ("lane-a", "lane-b"):
            armed = self.events_of(lane, "armed")
            self.assertEqual(len(armed), 1, armed)
            self.assertEqual(armed[0].get("coalesce_s"), 30.0, armed[0])

        # Ledger: checkpoint carries kinds, earliest lane-side checkpoint_t, and held_s.
        cp_a = self.events_of("lane-a", "checkpoint")
        cp_b = self.events_of("lane-b", "checkpoint")
        self.assertEqual(len(cp_a), 1, cp_a)
        self.assertEqual(len(cp_b), 1, cp_b)
        self.assertEqual(cp_a[0].get("kinds"), ["summary"], cp_a[0])
        self.assertEqual(cp_b[0].get("kinds"), ["summary"], cp_b[0])
        self.assertIsInstance(cp_a[0].get("checkpoint_t"), (int, float), cp_a[0])
        self.assertAlmostEqual(cp_a[0]["checkpoint_t"], iso_epoch(stamp_a), places=3)
        self.assertIsInstance(cp_b[0].get("checkpoint_t"), (int, float), cp_b[0])
        self.assertAlmostEqual(cp_b[0]["checkpoint_t"], iso_epoch(stamp_b), places=3)
        self.assertIsInstance(cp_a[0].get("held_s"), (int, float), cp_a[0])
        self.assertGreaterEqual(cp_a[0]["held_s"], 28.0, cp_a[0])
        self.assertLessEqual(cp_a[0]["held_s"], 31.0, cp_a[0])
        self.assertIsInstance(cp_b[0].get("held_s"), (int, float), cp_b[0])
        self.assertGreaterEqual(cp_b[0]["held_s"], 28.0, cp_b[0])
        self.assertLessEqual(cp_b[0]["held_s"], 31.0, cp_b[0])

    def test_three_lane_watch_with_blank_env_uses_30s_default(self) -> None:
        self.script = Script(self.clock)
        self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "three-a"))
        self.script.at(self.start_at + 25.0, self.emit_checkpoint("lane-c", "three-c"))

        code, out = self.run_watch_main(
            "lane-a", "lane-b", "lane-c", "--foreground", "--timeout-min", "2",
            env_extra={"LANE_WATCH_COALESCE_S": "   "},
        )
        elapsed_from_first = self.clock.now - (self.start_at + 1.0)

        self.assertEqual(code, 4, out)
        self.assertIn("three-a", out)
        self.assertIn("three-c", out)
        self.assertIn("Summary (2 events):", out)
        self.assertGreaterEqual(elapsed_from_first, 29.0)
        self.assertLessEqual(elapsed_from_first, 31.0)
        for lane in ("lane-a", "lane-b", "lane-c"):
            self.assertEqual(self.events_of(lane, "armed")[-1].get("coalesce_s"), 30.0)

    def test_single_lane_watch_keeps_1s_default_without_hold(self) -> None:
        self.script = Script(self.clock)
        stamp = "2026-12-13T18:01:00+0000"
        self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "solo summary", stamp=stamp))

        code, out = self.run_watch_main("lane-a", "--foreground", "--timeout-min", "2")
        elapsed_from_cp = self.clock.now - (self.start_at + 2.0)

        self.assertEqual(code, 4, out)
        self.assertIn("solo summary", out)
        self.assertLessEqual(elapsed_from_cp, 1.1, f"single-lane watch must not hold for 30 s, waited {elapsed_from_cp:.2f}s")

        armed = self.events_of("lane-a", "armed")[-1]
        self.assertEqual(armed.get("coalesce_s"), 1.0, armed)
        cp = self.events_of("lane-a", "checkpoint")[-1]
        self.assertEqual(cp.get("kinds"), ["summary"], cp)
        self.assertAlmostEqual(cp["checkpoint_t"], iso_epoch(stamp), places=3)
        self.assertNotIn("held_s", cp, f"no hold fired on single-lane watch: {cp}")

    def test_duplicate_single_lane_argument_keeps_1s_default(self) -> None:
        self.script = Script(self.clock)
        self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "dedup solo"))

        code, out = self.run_watch_main("lane-a", "lane-a", "--foreground", "--timeout-min", "2")
        elapsed_from_cp = self.clock.now - (self.start_at + 2.0)

        self.assertEqual(code, 4, out)
        self.assertIn("dedup solo", out)
        self.assertLessEqual(elapsed_from_cp, 1.1, f"duplicate single lane must use 1 s default, waited {elapsed_from_cp:.2f}s")
        self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 1.0)
        self.assertNotIn("held_s", self.events_of("lane-a", "checkpoint")[-1])

    def test_overrides_cli_flag_env_and_zero(self) -> None:
        # 1) --coalesce-s 0 disables both linger and batching on multi-lane watch; armed records 0.0.
        with self.subTest("cli_zero_multi"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "zero cli"))
            code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "2")
            self.assertEqual(code, 4, out)
            self.assertIn("zero cli", out)
            self.assertLessEqual(self.clock.now - (self.start_at + 2.0), 0.1)
            self.assertIn("--coalesce-s 0", out)
            armed = self.events_of("lane-a", "armed")[-1]
            self.assertIn("coalesce_s", armed, armed)
            self.assertEqual(armed["coalesce_s"], 0.0, armed)
            self.assertNotIn("held_s", self.events_of("lane-a", "checkpoint")[-1])

        # 2) LANE_WATCH_COALESCE_S=0 disables multi-lane default; armed records 0.0; Re-arm omits flag.
        with self.subTest("env_zero_multi"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "zero env"))
            code, out = self.run_watch_main(
                "lane-a", "lane-b", "--foreground", "--timeout-min", "2",
                env_extra={"LANE_WATCH_COALESCE_S": "0"},
            )
            self.assertEqual(code, 4, out)
            self.assertIn("zero env", out)
            self.assertLessEqual(self.clock.now - (self.start_at + 2.0), 0.1)
            self.assertNotIn("--coalesce-s", [line for line in out.splitlines() if line.startswith("Re-arm:")][0])
            armed = self.events_of("lane-a", "armed")[-1]
            self.assertIn("coalesce_s", armed, armed)
            self.assertEqual(armed["coalesce_s"], 0.0, armed)
            self.assertNotIn("held_s", self.events_of("lane-a", "checkpoint")[-1])

        # 3) LANE_WATCH_COALESCE_S=10 overrides 30 s default on multi-lane watch.
        with self.subTest("env_10_multi"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "env10 a"))
            self.script.at(self.start_at + 7.0, self.emit_checkpoint("lane-b", "env10 b"))
            code, out = self.run_watch_main(
                "lane-a", "lane-b", "--foreground", "--timeout-min", "2",
                env_extra={"LANE_WATCH_COALESCE_S": "10"},
            )
            elapsed = self.clock.now - (self.start_at + 1.0)
            self.assertEqual(code, 4, out)
            self.assertIn("env10 a", out)
            self.assertIn("env10 b", out)
            self.assertGreaterEqual(elapsed, 9.0)
            self.assertLessEqual(elapsed, 11.0)
            self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 10.0)
            cp_a = self.events_of("lane-a", "checkpoint")[-1]
            self.assertGreaterEqual(cp_a.get("held_s", -1), 8.5, cp_a)
            self.assertLessEqual(cp_a.get("held_s", 999), 11.0, cp_a)

        # 4) --coalesce-s 5 overrides LANE_WATCH_COALESCE_S=20.
        with self.subTest("cli_overrides_env"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "flag5 a"))
            self.script.at(self.start_at + 4.0, self.emit_checkpoint("lane-b", "flag5 b"))
            code, out = self.run_watch_main(
                "lane-a", "lane-b", "--foreground", "--coalesce-s", "5", "--timeout-min", "2",
                env_extra={"LANE_WATCH_COALESCE_S": "20"},
            )
            elapsed = self.clock.now - (self.start_at + 1.0)
            self.assertEqual(code, 4, out)
            self.assertIn("flag5 a", out)
            self.assertIn("flag5 b", out)
            self.assertGreaterEqual(elapsed, 4.0)
            self.assertLessEqual(elapsed, 6.0)
            self.assertIn("--coalesce-s 5", out)
            self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 5.0)
            cp_a = self.events_of("lane-a", "checkpoint")[-1]
            self.assertGreaterEqual(cp_a.get("held_s", -1), 3.5, cp_a)
            self.assertLessEqual(cp_a.get("held_s", 999), 6.0, cp_a)

        # 5) Explicit --coalesce-s 12 on a single-lane watch overrides its 1 s default.
        with self.subTest("cli_overrides_single_lane"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "solo hold"))
            code, out = self.run_watch_main("lane-a", "--foreground", "--coalesce-s", "12", "--timeout-min", "2")
            elapsed = self.clock.now - (self.start_at + 1.0)
            self.assertEqual(code, 4, out)
            self.assertIn("solo hold", out)
            self.assertGreaterEqual(elapsed, 10.5)
            self.assertLessEqual(elapsed, 12.5)
            self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 12.0)
            cp_a = self.events_of("lane-a", "checkpoint")[-1]
            self.assertGreaterEqual(cp_a.get("held_s", -1), 10.5, cp_a)
            self.assertLessEqual(cp_a.get("held_s", 999), 12.5, cp_a)

        # 6) Timeout bounds the default 30 s multi-lane hold and still records held_s.
        with self.subTest("timeout_bounds_30s_hold"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "flushed at timeout"))
            code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "0.1")
            self.assertEqual(code, 4, out)
            self.assertIn("flushed at timeout", out)
            self.assertLessEqual(self.clock.now - self.start_at, 6.2)
            self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 30.0)
            cp_a = self.events_of("lane-a", "checkpoint")[-1]
            self.assertGreaterEqual(cp_a.get("held_s", -1), 3.5, cp_a)
            self.assertLessEqual(cp_a.get("held_s", 999), 5.5, cp_a)

    def test_polled_multi_lane_watch_uses_30s_default_and_records_ledger_fields(self) -> None:
        self.script = None  # force polling fallback
        timetable = Script(self.clock)
        stamp_a = "2026-12-13T18:02:01+0000"
        stamp_b = "2026-12-13T18:02:18+0000"
        timetable.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "poll a", stamp=stamp_a))
        timetable.at(self.start_at + 18.0, self.emit_checkpoint("lane-b", "poll b", stamp=stamp_b))

        def sleep(seconds: float) -> None:
            self.run_due(seconds, timetable)

        def waits(_waker, timeout: float) -> bool:
            sleep(timeout)
            return False

        with mock.patch.object(self.clock, "sleep", side_effect=sleep), \
                mock.patch.object(self.m.events.Waker, "wait", autospec=True, side_effect=waits):
            code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "2")

        self.assertEqual(code, 4, out)
        self.assertIn("poll a", out)
        self.assertIn("poll b", out)
        self.assertIn("Summary (2 events):", out)
        # First poll sees lane-a at t+5 (WATCH_POLL_S=5), then holds 30 s total -> wake at t+35.
        self.assertGreaterEqual(self.clock.now - self.start_at, 33.0)
        self.assertLessEqual(self.clock.now - self.start_at, 36.5)
        self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 30.0)
        cp_a = self.events_of("lane-a", "checkpoint")[-1]
        self.assertEqual(cp_a.get("kinds"), ["summary"], cp_a)
        self.assertAlmostEqual(cp_a["checkpoint_t"], iso_epoch(stamp_a), places=3)
        self.assertGreaterEqual(cp_a.get("held_s", -1), 28.0, cp_a)

    # Criterion 2: urgent events never held beyond linger; release held checkpoints ----------------

    def _urgent_action(self, kind: str, lane: str, stamp: str):
        if kind == "result":
            return self.emit_result(lane), 0, "ends with 'RESULT: done'", "result"
        if kind == "blocked":
            return self.report(lane, "blocked", note="Approve deploy?"), 0, "Approve deploy?", "blocked"
        if kind == "question":
            return self.emit_checkpoint(lane, "which port?", kind="question", stamp=stamp), 4, "which port?", "checkpoint"
        if kind == "alert":
            return self.emit_checkpoint(lane, "build failed", kind="alert", stamp=stamp), 4, "build failed", "checkpoint"
        if kind == "failed":
            return self.report(lane, "error", note="API Error: 529 overloaded"), 0, "settled on a harness error", "failed"
        if kind == "gone":
            return self.emit_gone(lane), 0, "no agent in its pane", "gone"
        raise AssertionError(f"unknown urgent kind {kind}")

    def test_urgent_events_not_held_beyond_linger_under_default_30s_window(self) -> None:
        stamp = "2026-12-13T18:03:00+0000"
        for kind in ("result", "blocked", "question", "alert", "failed", "gone"):
            with self.subTest(urgent=kind):
                self.reset_lanes()
                self.script = Script(self.clock)
                action, expected_rc, expected_text, ledger_ev = self._urgent_action(kind, "lane-a", stamp)
                self.script.at(self.start_at + 2.0, action)

                code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "2")
                elapsed = self.clock.now - (self.start_at + 2.0)

                self.assertEqual(code, expected_rc, f"{kind}: {out}")
                self.assertIn(expected_text, out, f"{kind}: {out}")
                self.assertLessEqual(
                    elapsed,
                    self.m.following.COALESCE_S + 0.1,
                    f"{kind} must not be held beyond linger under 30 s default (waited {elapsed:.2f}s)",
                )
                self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 30.0)
                ev = self.events_of("lane-a", ledger_ev)[-1]
                self.assertNotIn("held_s", ev, f"urgent {kind} must carry no held_s: {ev}")
                if kind in ("question", "alert"):
                    self.assertEqual(ev.get("kinds"), [kind], ev)
                    self.assertAlmostEqual(ev["checkpoint_t"], iso_epoch(stamp), places=3)

    def test_urgent_events_release_held_checkpoints_under_default_30s_window(self) -> None:
        stamp_a = "2026-12-13T18:04:00+0000"
        stamp_b = "2026-12-13T18:04:08+0000"
        for kind in ("result", "blocked", "question", "alert", "failed", "gone"):
            with self.subTest(urgent=kind):
                self.reset_lanes()
                self.script = Script(self.clock)
                self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", f"held before {kind}", stamp=stamp_a))
                action_b, expected_rc, expected_text, ledger_ev = self._urgent_action(kind, "lane-b", stamp_b)
                self.script.at(self.start_at + 10.0, action_b)

                code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "2")
                elapsed_after_urgent = self.clock.now - (self.start_at + 10.0)

                self.assertEqual(code, expected_rc, f"{kind}: {out}")
                self.assertIn(f"held before {kind}", out, f"{kind}: missing held summary:\n{out}")
                self.assertIn(expected_text, out, f"{kind}: missing urgent event:\n{out}")
                self.assertIn("Summary (2 events):", out, f"{kind}:\n{out}")
                self.assertLessEqual(
                    elapsed_after_urgent,
                    self.m.following.COALESCE_S + 0.1,
                    f"{kind} must end the 30 s hold within linger (waited {elapsed_after_urgent:.2f}s)",
                )
                # Held summary checkpoint on lane-a carries kinds, checkpoint_t, and held_s (~8-9 s).
                cp_a = self.events_of("lane-a", "checkpoint")[-1]
                self.assertEqual(cp_a.get("kinds"), ["summary"], cp_a)
                self.assertAlmostEqual(cp_a["checkpoint_t"], iso_epoch(stamp_a), places=3)
                self.assertIsInstance(cp_a.get("held_s"), (int, float), cp_a)
                self.assertGreaterEqual(cp_a["held_s"], 7.5, cp_a)
                self.assertLessEqual(cp_a["held_s"], 9.5, cp_a)

                # Interrupting urgent event on lane-b carries NO held_s.
                ev_b = self.events_of("lane-b", ledger_ev)[-1]
                self.assertNotIn("held_s", ev_b, f"interrupting urgent {kind} must carry no held_s: {ev_b}")
                if kind in ("question", "alert"):
                    self.assertEqual(ev_b.get("kinds"), [kind], ev_b)
                    self.assertAlmostEqual(ev_b["checkpoint_t"], iso_epoch(stamp_b), places=3)

    def test_same_lane_urgent_checkpoint_releases_held_summary_with_held_s_only_on_held_event(self) -> None:
        self.script = Script(self.clock)
        stamp1 = "2026-12-13T18:05:00+0000"
        stamp2 = "2026-12-13T18:05:07+0000"
        self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "first summary", kind="summary", stamp=stamp1))
        self.script.at(self.start_at + 9.0, self.emit_checkpoint("lane-a", "later alert", kind="alert", stamp=stamp2))

        code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "2")
        self.assertEqual(code, 4, out)
        self.assertIn("first summary", out)
        self.assertIn("later alert", out)
        self.assertLessEqual(self.clock.now - (self.start_at + 9.0), self.m.following.COALESCE_S + 0.1)

        cps = self.events_of("lane-a", "checkpoint")
        self.assertEqual(len(cps), 2, cps)
        held_cp, urgent_cp = cps
        self.assertEqual(held_cp.get("kinds"), ["summary"], held_cp)
        self.assertAlmostEqual(held_cp["checkpoint_t"], iso_epoch(stamp1), places=3)
        self.assertGreaterEqual(held_cp.get("held_s", -1), 6.5, held_cp)
        self.assertLessEqual(held_cp.get("held_s", 999), 8.5, held_cp)

        self.assertEqual(urgent_cp.get("kinds"), ["alert"], urgent_cp)
        self.assertAlmostEqual(urgent_cp["checkpoint_t"], iso_epoch(stamp2), places=3)
        self.assertNotIn("held_s", urgent_cp, f"same-lane interrupting alert must carry no held_s: {urgent_cp}")

    def test_urgent_event_during_initial_linger_sets_no_held_s_on_summary(self) -> None:
        self.script = Script(self.clock)
        stamp = "2026-12-13T18:06:00+0000"
        self.script.at(self.start_at + 2.0, self.emit_checkpoint("lane-a", "summary during linger", stamp=stamp))
        self.script.at(self.start_at + 2.4, self.report("lane-b", "blocked", note="Confirm?"))

        code, out = self.run_watch_main("lane-a", "lane-b", "--foreground", "--timeout-min", "2")
        self.assertEqual(code, 0, out)
        self.assertIn("summary during linger", out)
        self.assertIn("Confirm?", out)
        self.assertLessEqual(self.clock.now - (self.start_at + 2.0), self.m.following.COALESCE_S + 0.1)
        # No hold ever started (urgent arrived inside the initial linger), so held_s is omitted on both.
        self.assertEqual(self.events_of("lane-a", "armed")[-1].get("coalesce_s"), 30.0)
        cp_a = self.events_of("lane-a", "checkpoint")[-1]
        blk_b = self.events_of("lane-b", "blocked")[-1]
        self.assertEqual(cp_a.get("kinds"), ["summary"], cp_a)
        self.assertAlmostEqual(cp_a["checkpoint_t"], iso_epoch(stamp), places=3)
        self.assertNotIn("held_s", cp_a, cp_a)
        self.assertNotIn("held_s", blk_b, blk_b)

    # Criterion 3: earliest checkpoint_t, timezones, and missing lane-side time --------------------

    def test_checkpoint_kinds_and_earliest_checkpoint_t_with_timezones_and_missing_times(self) -> None:
        # 1) Multiple checkpoints in one batch: earliest lane-side time across different timezone offsets.
        with self.subTest("earliest_across_timezones"):
            self.reset_lanes()
            self.script = Script(self.clock)
            # 19:00:05+0100 == 18:00:05Z (earlier); 18:00:20+0000 == 18:00:20Z (later).
            later_utc = "2026-12-13T18:00:20+0000"
            earlier_cet = "2026-12-13T19:00:05+0100"

            def write_both():
                self.emit_checkpoint("lane-a", "first text", kind="summary", stamp=later_utc)()
                return self.emit_checkpoint("lane-a", "second text", kind="question", stamp=earlier_cet)()

            self.script.at(self.start_at + 1.0, write_both)
            code, out = self.run_watch_main("lane-a", "--foreground", "--timeout-min", "1")
            self.assertEqual(code, 4, out)
            cp = self.events_of("lane-a", "checkpoint")[-1]
            self.assertEqual(cp.get("kinds"), ["summary", "question"], cp)
            self.assertIsInstance(cp.get("checkpoint_t"), (int, float), cp)
            self.assertAlmostEqual(cp["checkpoint_t"], iso_epoch(earlier_cet), places=3)

        # 2) Legacy non-JSON line: kinds=["summary"], checkpoint_t omitted.
        with self.subTest("legacy_plain_text_omits_checkpoint_t"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "", raw_line="legacy raw checkpoint"))
            code, out = self.run_watch_main("lane-a", "--foreground", "--timeout-min", "1")
            self.assertEqual(code, 4, out)
            cp = self.events_of("lane-a", "checkpoint")[-1]
            self.assertEqual(cp.get("kinds"), ["summary"], cp)
            self.assertNotIn("checkpoint_t", cp, cp)

        # 3) JSON entry with unparseable or missing time: kinds recorded, checkpoint_t omitted.
        with self.subTest("unparseable_time_omits_checkpoint_t"):
            self.reset_lanes()
            self.script = Script(self.clock)
            self.script.at(self.start_at + 1.0, self.emit_checkpoint("lane-a", "bad time", kind="alert", stamp="now"))
            code, out = self.run_watch_main("lane-a", "--foreground", "--timeout-min", "1")
            self.assertEqual(code, 4, out)
            cp = self.events_of("lane-a", "checkpoint")[-1]
            self.assertEqual(cp.get("kinds"), ["alert"], cp)
            self.assertNotIn("checkpoint_t", cp, cp)

        # 4) --checkpoint-file line alone: kinds=["summary"], checkpoint_t omitted.
        with self.subTest("checkpoint_file_omits_checkpoint_t"):
            self.reset_lanes()
            cp_file = self.tmp / "lane-a-notes.md"
            sent = json.loads((self.state_dir / "lane-a.sent").read_text())
            sent["checkpoints"] = {"lane": "lane-a", "file": str(cp_file), "pattern": "^CHECKPOINT", "log": 0, "lines": 0}
            (self.state_dir / "lane-a.sent").write_text(json.dumps(sent))
            self.script = Script(self.clock)

            def write_file():
                cp_file.write_text("CHECKPOINT from file only\n")
                return self.report("lane-a", "working")()

            self.script.at(self.start_at + 1.0, write_file)
            code, out = self.run_watch_main("lane-a", "--foreground", "--timeout-min", "1")
            self.assertEqual(code, 4, out)
            cp = self.events_of("lane-a", "checkpoint")[-1]
            self.assertEqual(cp.get("kinds"), ["summary"], cp)
            self.assertNotIn("checkpoint_t", cp, cp)

        # 5) Mix of --checkpoint-file line and timestamped log entry: checkpoint_t uses the valid log timestamp.
        with self.subTest("file_plus_timestamped_uses_known_time"):
            self.reset_lanes()
            cp_file = self.tmp / "lane-a-notes2.md"
            sent = json.loads((self.state_dir / "lane-a.sent").read_text())
            sent["checkpoints"] = {"lane": "lane-a", "file": str(cp_file), "pattern": "^CHECKPOINT", "log": 0, "lines": 0}
            (self.state_dir / "lane-a.sent").write_text(json.dumps(sent))
            valid_stamp = "2026-12-13T18:10:00+0000"
            self.script = Script(self.clock)

            def write_mix():
                cp_file.write_text("CHECKPOINT file line\n")
                return self.emit_checkpoint("lane-a", "logged line", kind="summary", stamp=valid_stamp)()

            self.script.at(self.start_at + 1.0, write_mix)
            code, out = self.run_watch_main("lane-a", "--foreground", "--timeout-min", "1")
            self.assertEqual(code, 4, out)
            cp = self.events_of("lane-a", "checkpoint")[-1]
            self.assertEqual(cp.get("kinds"), ["summary", "summary"], cp)
            self.assertAlmostEqual(cp["checkpoint_t"], iso_epoch(valid_stamp), places=3)


class RemoteBatchWindowLedgerTests(unittest.TestCase):
    """Remote lanes: `poll_lanes` forwards `checkpoint_t`, multi-lane remote watch defaults to 30 s,
    records `coalesce_s`, `kinds`, `checkpoint_t`, `held_s`, and stays compatible with older peers."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("rbl-", dir="/tmp" if Path("/tmp").is_dir() else None)
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.state = self.base / "state"
        self.dir = self.state / "lane"
        self.dir.mkdir(parents=True)
        self.m = lane_module(
            "cli",
            XDG_STATE_HOME=str(self.state),
            LANE_WATCH_POLL_S="0.05",
            LANE_WATCH_REMOTE_POLL_S="0.05",
            LANE_IDLE_GRACE_S="600",
            LANE_AUTO_PRUNE="0",
            HERDR_SOCKET_PATH=str(self.base / "no-herdr.sock"),
        )
        self.watching = sys.modules["mux_lane.watching"]
        self.engine = sys.modules["mux_lane.engine"]
        self.results = sys.modules["mux_lane.results"]
        self.ctx = sys.modules["mux_lane.ctx"]
        self.ledger = sys.modules["mux_lane.ledger"]
        self.cli = sys.modules["mux_lane.cli"]
        patches = [
            mock.patch.dict(os.environ, {
                "XDG_STATE_HOME": str(self.state),
                "HERDR_ENV": "1",
                "HERDR_PANE_ID": "w1:p7",
                "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
                "LANE_AUTO_PRUNE": "0",
            }),
            mock.patch.object(self.ctx, "LAUNCHER_BACKEND", "herdr"),
            mock.patch.object(self.ctx, "TOOL", "lane"),
            mock.patch.object(self.ctx, "BACKEND", None),
            mock.patch.object(self.ctx, "MACHINE", None),
            mock.patch.object(self.ctx, "TOLD", None),
            mock.patch.object(self.ctx, "SEEN", []),
            mock.patch.object(self.ctx, "WATCH_COALESCE_S", None),
            mock.patch.object(self.ctx, "WATCH_REARM", ""),
            mock.patch.object(self.ctx, "WATCH_LINES", {}),
            mock.patch.object(self.ctx, "DELIVERING", False),
            mock.patch.object(self.ctx, "STOPPING", False),
            mock.patch.object(self.ctx, "REPLACED_MARKERS", []),
            mock.patch.object(self.watching, "own_group", return_value=None),
            mock.patch.object(self.watching, "async_list", return_value=False),
            mock.patch.object(self.engine, "lane_look", return_value=("w1:p-k", "working", None, None)),
            mock.patch.object(self.engine, "lane_screen", return_value=["● ready"]),
        ]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        os.environ.pop("LANE_WATCH_COALESCE_S", None)
        os.environ.pop("REX_BLOCK", None)

    def make_remote_lane(self, lane: str, machine: str = "box2") -> None:
        res_file = self.base / f"{lane}.md"
        (self.dir / f"{lane}.lane").write_text(json.dumps({
            "pane_id": f"w1:p-{lane}", "kind": "claude", "cwd": str(self.base),
            "coordinator": "w1:p7", "machine": machine, "target": f"me@{machine}.lan",
            "result_file": str(res_file),
        }))
        (self.dir / f"{lane}.sent").write_text(json.dumps({
            "v": 2, "time": 100.0, "send": 1, "submitted": "working",
            "file": str(res_file),
            "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        }))

    @staticmethod
    def remote_row(
        lane: str,
        *,
        state: str = "working",
        kind: str = "working",
        ends: bool = False,
        detail: str | None = None,
        checkpoints: dict | None = None,
    ) -> dict:
        return {
            "lane": lane,
            "state": state,
            "error": None,
            "complete": kind == "result",
            "result": detail if kind == "result" and ends else None,
            "checkpoints": checkpoints,
            "job": None,
            "job_age_s": None,
            "verdict": {"kind": kind, "ends": ends, "detail": detail},
            "quiet_s": None,
            "idle_s": None,
            "reported": [],
        }

    def test_poll_lanes_includes_earliest_checkpoint_t_and_omits_when_unknown(self) -> None:
        res_file = self.base / "lane-k.md"
        (self.dir / "lane-k.lane").write_text(json.dumps({
            "pane_id": "w1:p-k", "kind": "claude", "cwd": str(self.base),
            "coordinator": "w1:p7", "result_file": str(res_file),
        }))
        (self.dir / "lane-k.sent").write_text(json.dumps({
            "v": 2, "time": 100.0, "send": 1, "submitted": "working", "file": str(res_file),
            "checkpoints": {"lane": "lane-k", "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        }))
        t_early = "2026-12-13T18:20:05+0000"
        t_late = "2026-12-13T18:20:19+0000"
        with (self.dir / "lane-k.checkpoints").open("w", encoding="utf-8") as handle:
            handle.write(json.dumps({"time": t_early, "pane": "w1:p-k", "kind": "summary", "text": "one"}) + "\n")
            handle.write(json.dumps({"time": t_late, "pane": "w1:p-k", "kind": "question", "text": "two"}) + "\n")

        rows = self.watching.poll_lanes([self.watching.watch_spec("lane-k")])
        self.assertEqual(len(rows), 1)
        cps = rows[0]["checkpoints"]
        self.assertEqual(cps["kinds"], ["summary", "question"], cps)
        self.assertIsInstance(cps.get("checkpoint_t"), (int, float), cps)
        self.assertAlmostEqual(cps["checkpoint_t"], iso_epoch(t_early), places=3)

        # Unparseable time only -> checkpoint_t omitted (or None).
        (self.dir / "lane-k.checkpoints").write_text(
            json.dumps({"time": "not-a-timestamp", "pane": "w1:p-k", "kind": "summary", "text": "x"}) + "\n"
        )
        rows2 = self.watching.poll_lanes([self.watching.watch_spec("lane-k")])
        self.assertIsNone(rows2[0]["checkpoints"].get("checkpoint_t"), rows2[0]["checkpoints"])

    def test_remote_multi_lane_watch_defaults_to_30s_and_records_ledger_fields(self) -> None:
        self.make_remote_lane("lane-r1")
        self.make_remote_lane("lane-r2")
        remote_cp_t = datetime(2026, 12, 13, 18, 30, 0, tzinfo=timezone.utc).timestamp()
        stop_bg = threading.Event()
        self.addCleanup(stop_bg.set)
        calls = 0

        def fake_remote(op: str, *args: str, **_: object) -> dict:
            nonlocal calls
            if op != "lanes":
                return {}
            calls += 1
            if calls == 1:
                return {"lanes": [
                    self.remote_row(
                        "lane-r1",
                        kind="checkpoint",
                        ends=True,
                        detail="working",
                        checkpoints={
                            "log": 1,
                            "lines": 0,
                            "texts": ["remote held summary"],
                            "kinds": ["summary"],
                            "checkpoint_t": remote_cp_t,
                        },
                    ),
                    self.remote_row("lane-r2"),
                ]}
            if calls == 2:
                # Hold briefly so held_s is strictly positive, then interrupt with urgent blocked.
                time.sleep(0.15)
                return {"lanes": [
                    self.remote_row("lane-r1"),
                    self.remote_row("lane-r2", state="blocked", kind="blocked", ends=True, detail="Approve remote?"),
                ]}
            stop_bg.wait(timeout=5.0)
            return {"lanes": [self.remote_row("lane-r1"), self.remote_row("lane-r2")]}

        parser = self.cli.build_parser()
        args = parser.parse_args(["watch", "lane-r1", "lane-r2", "--foreground", "--timeout-min", "1"])
        buf = io.StringIO()
        t0 = time.monotonic()
        with mock.patch.object(self.watching, "remote", side_effect=fake_remote), \
                mock.patch.object(self.results, "remote", side_effect=fake_remote), \
                contextlib.redirect_stdout(buf):
            code = self.watching.watch_main(args, parser)
        elapsed = time.monotonic() - t0
        out = buf.getvalue()

        self.assertEqual(code, 0, out)
        self.assertIn("remote held summary", out)
        self.assertIn("Approve remote?", out)
        self.assertLess(elapsed, 5.0, f"urgent remote blocked must interrupt default 30 s hold, took {elapsed:.2f}s")

        for lane in ("lane-r1", "lane-r2"):
            armed = [row for row in self.ledger.events(lane) if row.get("ev") == "armed"]
            self.assertEqual(armed[-1].get("coalesce_s"), 30.0, armed)
        cp_r1 = [row for row in self.ledger.events("lane-r1") if row.get("ev") == "checkpoint"][-1]
        self.assertEqual(cp_r1.get("kinds"), ["summary"], cp_r1)
        self.assertAlmostEqual(cp_r1["checkpoint_t"], remote_cp_t, places=3)
        self.assertIsInstance(cp_r1.get("held_s"), (int, float), cp_r1)
        self.assertGreater(cp_r1["held_s"], 0.05, cp_r1)
        blk_r2 = [row for row in self.ledger.events("lane-r2") if row.get("ev") == "blocked"][-1]
        self.assertNotIn("held_s", blk_r2, blk_r2)

    def test_remote_older_peer_omitting_checkpoint_t_still_records_held_s(self) -> None:
        self.make_remote_lane("lane-o1")
        self.make_remote_lane("lane-o2")
        stop_bg = threading.Event()
        self.addCleanup(stop_bg.set)
        calls = 0

        def fake_remote(op: str, *args: str, **_: object) -> dict:
            nonlocal calls
            if op != "lanes":
                return {}
            calls += 1
            if calls == 1:
                # Older remote peer: omits both checkpoint_t and kinds.
                return {"lanes": [
                    self.remote_row(
                        "lane-o1",
                        kind="checkpoint",
                        ends=True,
                        detail="working",
                        checkpoints={"log": 1, "lines": 0, "texts": ["older peer sum"]},
                    ),
                    self.remote_row("lane-o2"),
                ]}
            if calls == 2:
                time.sleep(0.15)
                return {"lanes": [
                    self.remote_row("lane-o1"),
                    self.remote_row("lane-o2", state="blocked", kind="blocked", ends=True, detail="Confirm?"),
                ]}
            stop_bg.wait(timeout=5.0)
            return {"lanes": [self.remote_row("lane-o1"), self.remote_row("lane-o2")]}

        parser = self.cli.build_parser()
        args = parser.parse_args(["watch", "lane-o1", "lane-o2", "--foreground", "--timeout-min", "1"])
        buf = io.StringIO()
        with mock.patch.object(self.watching, "remote", side_effect=fake_remote), \
                mock.patch.object(self.results, "remote", side_effect=fake_remote), \
                contextlib.redirect_stdout(buf):
            code = self.watching.watch_main(args, parser)
        self.assertEqual(code, 0, buf.getvalue())
        cp_o1 = [row for row in self.ledger.events("lane-o1") if row.get("ev") == "checkpoint"][-1]
        self.assertNotIn("checkpoint_t", cp_o1, cp_o1)
        self.assertGreater(cp_o1.get("held_s", 0), 0.05, cp_o1)


class HerdrBatchWindowCliTests(unittest.TestCase):
    """Real subprocess CLI checks on Herdr (fast urgent/single/zero cases, no 30 s sleeps)."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hbw-", dir="/tmp" if Path("/tmp").is_dir() else None)
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.bin_dir = self.base / "bin"
        self.bin_dir.mkdir()
        (self.bin_dir / "herdr").write_text(FAKE_HERDR)
        (self.bin_dir / "herdr").chmod(0o755)
        (self.bin_dir / "codex").write_text(FAKE_CODEX)
        (self.bin_dir / "codex").chmod(0o755)
        self.state = self.base / "state"
        self.dir = self.state / "lane"
        self.dir.mkdir(parents=True)
        self.fake_states = self.base / "fake-states"
        self.fake_states.mkdir()
        self.env = {
            **os.environ,
            "PATH": path_without_ff(self.bin_dir),
            "XDG_STATE_HOME": str(self.state),
            "FAKE_STATE_DIR": str(self.fake_states),
            "FAKE_LOG": str(self.base / "codex.log"),
            "HERDR_ENV": "1",
            "HERDR_PANE_ID": "w1:p7",
            "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
            "LANE_WATCH_POLL_S": "0.1",
            "LANE_CHECKPOINT_BACKSTOP_S": "0.1",
            "LANE_IDLE_GRACE_S": "600",
            "LANE_AUTO_PRUNE": "0",
        }
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW",
                    "REX_BLOCK", "MUX_BACKEND", "LANE_WATCH_COALESCE_S"):
            self.env.pop(key, None)

    def make_lane(self, lane: str) -> None:
        (self.fake_states / f"state-{lane}").write_text("working")
        res_file = self.base / f"{lane}.md"
        (self.dir / f"{lane}.lane").write_text(json.dumps({
            "pane_id": f"w1:p-{lane}", "kind": "claude", "cwd": str(self.base),
            "coordinator": "w1:p7", "result_file": str(res_file),
        }))
        (self.dir / f"{lane}.sent").write_text(json.dumps({
            "v": 2, "time": time.time() - 5.0, "send": 1, "submitted": "working", "file": str(res_file),
            "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        }))

    def run_lane(self, *args: str, env_extra: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(TOOL), *args],
            env={**self.env, **(env_extra or {})},
            capture_output=True,
            text=True,
            timeout=20.0,
            check=False,
        )

    def checkpoint_as(self, lane: str, *args: str) -> subprocess.CompletedProcess[str]:
        return self.run_lane("checkpoint", *args, env_extra={"HERDR_PANE_ID": f"w1:p-{lane}", "LOOMATIC_LANE": lane})

    def test_herdr_cli_records_armed_coalesce_s_and_checkpoint_fields(self) -> None:
        self.make_lane("lane-a")
        self.make_lane("lane-b")

        # 1) Multi-lane default watch + urgent alert: wakes promptly, armed coalesce_s == 30.0, no held_s.
        before = time.time() - 2.0
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "alert", "herdr urgent").returncode, 0)
        after = time.time() + 2.0
        res = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(res.returncode, 4, res.stdout + res.stderr)
        self.assertIn("herdr urgent", res.stdout)
        for lane in ("lane-a", "lane-b"):
            armed = [row for row in lane_events(self.dir, lane) if row.get("ev") == "armed"]
            self.assertEqual(armed[-1].get("coalesce_s"), 30.0, armed)
        cp = [row for row in lane_events(self.dir, "lane-a") if row.get("ev") == "checkpoint"][-1]
        self.assertEqual(cp.get("kinds"), ["alert"], cp)
        self.assertIsInstance(cp.get("checkpoint_t"), (int, float), cp)
        self.assertGreaterEqual(cp["checkpoint_t"], before)
        self.assertLessEqual(cp["checkpoint_t"], after)
        self.assertNotIn("held_s", cp, cp)

        # 2) Single-lane default watch + summary: wakes promptly, armed coalesce_s == 1.0, no held_s.
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "herdr solo").returncode, 0)
        solo = self.run_lane("watch", "lane-a", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(solo.returncode, 4, solo.stdout + solo.stderr)
        armed_solo = [row for row in lane_events(self.dir, "lane-a") if row.get("ev") == "armed"][-1]
        self.assertEqual(armed_solo.get("coalesce_s"), 1.0, armed_solo)
        cp_solo = [row for row in lane_events(self.dir, "lane-a") if row.get("ev") == "checkpoint"][-1]
        self.assertEqual(cp_solo.get("kinds"), ["summary"], cp_solo)
        self.assertIsInstance(cp_solo.get("checkpoint_t"), (int, float), cp_solo)
        self.assertNotIn("held_s", cp_solo, cp_solo)

        # 3) Multi-lane --coalesce-s 0 + summary: wakes promptly, armed coalesce_s == 0.0, no held_s.
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "herdr zero").returncode, 0)
        zero = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.5")
        self.assertEqual(zero.returncode, 4, zero.stdout + zero.stderr)
        armed_zero = [row for row in lane_events(self.dir, "lane-a") if row.get("ev") == "armed"][-1]
        self.assertEqual(armed_zero.get("coalesce_s"), 0.0, armed_zero)
        self.assertNotIn("held_s", [row for row in lane_events(self.dir, "lane-a") if row.get("ev") == "checkpoint"][-1])


class RexBatchWindowCliTests(LaneRexTestCase):
    """Real subprocess CLI checks on Rex (fast urgent/single cases, no 30 s sleeps)."""

    def checkpoint_in(self, lane: str, block: str, *args: str) -> subprocess.CompletedProcess[str]:
        return self.lane(
            "checkpoint", *args,
            REX_BLOCK=block, LOOMATIC_LANE=lane, CLAUDE_CODE_SESSION_ID="lane-session",
        )

    def test_rex_cli_records_armed_coalesce_s_and_checkpoint_fields(self) -> None:
        block_a = self.start("lane-a")["pane_id"]
        self.start("lane-b")
        for name in ("lane-a", "lane-b"):
            sent = self.lane(
                "send", name, f"work:60:{self.tmp / f'{name}.md'}:RESULT: done",
                "--until-file", str(self.tmp / f"{name}.md"), "--no-wait",
            )
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        # 1) Multi-lane default watch + urgent question: armed coalesce_s == 30.0, kinds, checkpoint_t, no held_s.
        before = time.time() - 2.0
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "question", "rex question").returncode, 0)
        after = time.time() + 2.0
        res = self.lane(
            "watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5",
            LANE_CHECKPOINT_BACKSTOP_S="0.1", LANE_WATCH_POLL_S="0.1",
        )
        self.assertEqual(res.returncode, 4, res.stdout + res.stderr)
        self.assertIn("rex question", res.stdout)
        for lane in ("lane-a", "lane-b"):
            armed = [row for row in lane_events(self.lanes, lane) if row.get("ev") == "armed"]
            self.assertEqual(armed[-1].get("coalesce_s"), 30.0, armed)
        cp = [row for row in lane_events(self.lanes, "lane-a") if row.get("ev") == "checkpoint"][-1]
        self.assertEqual(cp.get("kinds"), ["question"], cp)
        self.assertIsInstance(cp.get("checkpoint_t"), (int, float), cp)
        self.assertGreaterEqual(cp["checkpoint_t"], before)
        self.assertLessEqual(cp["checkpoint_t"], after)
        self.assertNotIn("held_s", cp, cp)

        # 2) Single-lane default watch + summary: armed coalesce_s == 1.0, kinds, checkpoint_t, no held_s.
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "summary", "rex solo").returncode, 0)
        solo = self.lane(
            "watch", "lane-a", "--foreground", "--timeout-min", "0.5",
            LANE_CHECKPOINT_BACKSTOP_S="0.1", LANE_WATCH_POLL_S="0.1",
        )
        self.assertEqual(solo.returncode, 4, solo.stdout + solo.stderr)
        armed_solo = [row for row in lane_events(self.lanes, "lane-a") if row.get("ev") == "armed"][-1]
        self.assertEqual(armed_solo.get("coalesce_s"), 1.0, armed_solo)
        cp_solo = [row for row in lane_events(self.lanes, "lane-a") if row.get("ev") == "checkpoint"][-1]
        self.assertEqual(cp_solo.get("kinds"), ["summary"], cp_solo)
        self.assertIsInstance(cp_solo.get("checkpoint_t"), (int, float), cp_solo)
        self.assertNotIn("held_s", cp_solo, cp_solo)


class BatchWindowDocsTests(unittest.TestCase):
    """Criterion 4: docs/orchestration.md, the orchestration skill, and `lane watch --help`."""

    def test_docs_orchestration_names_default_and_override(self) -> None:
        orch = (ROOT / "docs/orchestration.md").read_text(encoding="utf-8")
        bullets = re.findall(r"(?m)^-\s+[^\n]*(?:\n  [^\n]*)*", orch)
        matching = [b for b in bullets if "--coalesce-s" in b]
        self.assertTrue(matching, "docs/orchestration.md must document --coalesce-s")
        block = "\n".join(matching)
        self.assertRegex(block, r"\b30\s*s\b", f"multi-lane 30 s default missing from docs/orchestration.md:\n{block}")
        self.assertRegex(block, r"\b1\s*s\b", f"single-lane 1 s default missing from docs/orchestration.md:\n{block}")
        self.assertIn("--coalesce-s", block)
        self.assertIn("LANE_WATCH_COALESCE_S", block)
        self.assertRegex(block, r"\b0\b", f"0 disable override missing from docs/orchestration.md:\n{block}")

    def test_orchestration_skill_names_default_and_override(self) -> None:
        skill = (ROOT / "mux/skills/orchestration/SKILL.md").read_text(encoding="utf-8")
        self.assertRegex(skill, r"\b30\s*s\b", "orchestration skill must name the 30 s default batch window")
        self.assertRegex(
            skill,
            r"--coalesce-s|LANE_WATCH_COALESCE_S",
            "orchestration skill must name the batch window override (--coalesce-s / LANE_WATCH_COALESCE_S)",
        )

    def test_watch_help_names_30s_multi_lane_default(self) -> None:
        env = {**os.environ, "HERDR_ENV": "1"}
        env.pop("REX_BLOCK", None)
        res = subprocess.run(
            [sys.executable, str(TOOL), "watch", "--help"],
            env=env,
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("--coalesce-s", res.stdout)
        self.assertIn("LANE_WATCH_COALESCE_S", res.stdout)
        self.assertRegex(res.stdout, r"\b30(?:\s*s)?\b", f"lane watch --help must document the 30 s multi-lane default:\n{res.stdout}")


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
