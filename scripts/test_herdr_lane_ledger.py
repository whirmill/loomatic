#!/usr/bin/env python3
"""herdr-lane's records: atomic writes, the delivery ledger and event log, the bounded state lock and the detached flusher."""
from __future__ import annotations

import contextlib
import json
import os
import signal
import stat
import subprocess
import sys
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import FAKE_CODEX, FAKE_HERDR_CLI, temporary_directory  # noqa: E402
from test_herdr_lane import ROOT, TOOL, lane_events, lane_module, no_auto_prune, path_without_ff  # noqa: E402


class RecordWriteTests(unittest.TestCase):
    """The atomic record write every herdr-lane state record goes through."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name) / "herdr-lane"
        self.dir.mkdir()
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.tmp.name})
        patch.start()
        self.addCleanup(patch.stop)
        self.state = lane_module("state")

    def test_a_reader_never_sees_a_partial_record(self) -> None:
        record = self.dir / "lane-r.lane"
        big = {"pane_id": "w1:p1", "allow": ["merge"], "pad": "x" * 400_000}
        self.state.write_json(record, {**big, "n": 0})
        writer = subprocess.Popen([sys.executable, "-c", (
            "import sys, pathlib; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "from mux_lane.state import write_json\n"
            "path, pad = pathlib.Path(sys.argv[2]), 'x' * 400_000\n"
            "for n in range(1, 300): write_json(path, {'pane_id': 'w1:p1', 'allow': ['merge'], 'pad': pad, 'n': n})\n"),
            str(ROOT / "mux/lib"), str(record)])
        reads = 0
        while writer.poll() is None or reads == 0:
            data = json.loads(record.read_text())  # never empty, never truncated
            self.assertEqual(data["pad"], big["pad"])
            reads += 1
        self.assertEqual(writer.wait(timeout=60), 0)
        self.assertEqual(json.loads(record.read_text())["n"], 299)
        self.assertEqual(sorted(path.name for path in self.dir.iterdir()), ["lane-r.lane"])  # no temporary left

    def test_a_failed_write_keeps_the_old_record_and_no_temporary(self) -> None:
        record = self.dir / "lane-f.lane"
        self.state.write_json(record, {"pane_id": "w1:p1", "allow": []})
        self.assertEqual(record.stat().st_mode & 0o777, 0o644)
        with unittest.mock.patch.object(self.state.os, "fsync", side_effect=OSError("disk full")), \
                self.assertRaises(OSError):
            self.state.write_json(record, {"pane_id": "w1:p1", "allow": ["merge"]})
        self.assertEqual(json.loads(record.read_text()), {"pane_id": "w1:p1", "allow": []})
        self.assertEqual([path.name for path in self.dir.iterdir()], ["lane-f.lane"])
        self.assertFalse(self.state.set_record_allow(record, "w9:p9", ["merge"]))  # another pane's: untouched
        with unittest.mock.patch.object(self.state.os, "replace", side_effect=OSError("read-only")), \
                self.assertRaises(OSError):
            self.state.set_record_allow(record, "w1:p1", ["merge"])
        self.assertEqual(json.loads(record.read_text())["allow"], [])
        self.assertEqual([path.name for path in self.dir.iterdir()], ["lane-f.lane"])

    def test_update_record_skips_a_record_being_created_or_gone(self) -> None:
        record = self.dir / "lane-e.lane"
        record.touch()  # start's O_EXCL placeholder: being created
        self.assertIsNone(self.state.update_record(record, lambda data: data.update(brief="b")))
        self.assertEqual(record.read_text(), "")
        record.unlink()
        self.assertIsNone(self.state.update_record(record, lambda data: data.update(brief="b")))
        self.assertFalse(record.exists())  # not brought back


class LedgerTests(unittest.TestCase):
    """The delivery record (<lane>.sent) and the lane's event log (<lane>.events)."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name) / "herdr-lane"
        self.dir.mkdir()
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.tmp.name, "HERDR_PANE_ID": "w1:p1"})
        patch.start()
        self.addCleanup(patch.stop)
        self.ledger = lane_module("ledger")
        self.state = sys.modules["mux_lane.state"]
        self.ctx = sys.modules["mux_lane.ctx"]

    def sent(self) -> dict:
        return json.loads((self.dir / "lane-l.sent").read_text())

    def test_events_are_numbered_once_across_processes(self) -> None:
        script = ("import sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.ledger import told\n"
                  "for n in range(50): told('lane-l', 'checkpoint', 0.0, via='watch', pid=n)\n")
        writers = [subprocess.Popen([sys.executable, "-c", script, str(ROOT / "mux/lib")],
                                    env={**os.environ}) for _ in range(2)]
        self.assertEqual([writer.wait(timeout=60) for writer in writers], [0, 0])
        rows = self.ledger.events("lane-l")
        self.assertEqual([row["seq"] for row in rows], list(range(1, 101)))
        self.assertEqual(self.sent()["last"]["event"], 100)
        self.assertEqual({row["by"] for row in rows}, {"w1:p1"})

    def test_an_event_without_its_record_write_is_followed_by_the_next_seq(self) -> None:
        self.state.write_json(self.dir / "lane-l.sent", {"time": 5.0, "send": 1})
        self.ledger.append("lane-l", "send")
        self.ledger.append("lane-l", "result", via="wait")  # its record write never happened (a crash)
        seq = self.ledger.told("lane-l", "result", 5.0, via="wait", pid=7, delivered={"line": "RESULT: done"})
        self.assertEqual(seq, 3)
        self.assertEqual(self.sent()["delivered"], {"event": 3, "via": "wait", "pid": 7, "ack": True,
                                                    "line": "RESULT: done"})
        self.assertEqual(self.sent()["last"]["kind"], "result")

    def test_a_newer_send_keeps_its_record_and_the_event_says_stale(self) -> None:
        self.state.write_json(self.dir / "lane-l.sent", {"time": 9.0, "send": 4, "reported": []})
        self.ledger.told("lane-l", "quiet", 5.0, via="watch", reported={"quiet"})
        self.assertEqual(self.sent(), {"time": 9.0, "send": 4, "reported": []})
        self.assertTrue(self.ledger.events("lane-l")[-1]["stale"])
        self.assertNotIn("send", self.ledger.events("lane-l")[-1])

    def test_records_written_before_v2_are_read_and_updated(self) -> None:
        (self.dir / "lane-l.sent").write_text("12.5")  # a bare timestamp
        self.ledger.told("lane-l", "settled", 12.5, via="wait", reported={"settled"})
        self.assertEqual(self.sent()["reported"], ["settled"])
        self.state.write_json(self.dir / "lane-l.sent", {"time": 13.0, "idle_reported": True})
        self.ledger.told("lane-l", "quiet", 13.0, via="watch", reported={"quiet", "settled"})
        self.assertNotIn("idle_reported", self.sent())
        self.assertEqual(self.ledger.events("lane-x"), [])  # no log yet: no history

    def test_an_older_read_modify_write_keeps_the_new_keys(self) -> None:
        engine = lane_module("engine")
        self.state = sys.modules["mux_lane.state"]
        record = {"time": 3.0, "file": "/r.md", "sha256": "ab", "v": 2, "send": 2, "by": "w1:p1",
                  "delivered": {"event": 3}, "last": {"event": 3, "kind": "result"}}
        self.state.write_json(self.dir / "lane-l.sent", record)
        engine.save_reported("lane-l", 3.0, {"quiet"})
        self.state.save_checkpoints("lane-l", {"lane": "lane-l", "log": 2, "lines": 0})
        self.assertEqual(self.sent(), {**record, "reported": ["quiet"],
                                       "checkpoints": {"lane": "lane-l", "log": 2, "lines": 0}})

    def test_the_lock_is_reentrant_and_still_excludes_other_processes(self) -> None:
        script = ("import sys, time; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.state import records_locked\n"
                  "from mux_lane.ledger import append\n"
                  "with records_locked():\n"
                  "    with records_locked():\n"
                  "        append('lane-l', 'send')\n"
                  "    print('held', flush=True); time.sleep(1)\n"
                  "    append('lane-l', 'close')\n")
        holder = subprocess.Popen([sys.executable, "-c", script, str(ROOT / "mux/lib")], stdout=subprocess.PIPE,
                                  text=True, env={**os.environ})
        self.assertEqual(holder.stdout.readline().strip(), "held")
        self.ledger.append("lane-l", "start")  # waits for the holder's lock
        self.assertEqual(holder.wait(timeout=30), 0)
        holder.stdout.close()
        self.assertEqual([row["ev"] for row in self.ledger.events("lane-l")], ["send", "close", "start"])

    def test_the_lock_trace_records_waits_and_holds_only_when_asked(self) -> None:
        import fcntl
        trace = Path(self.tmp.name) / "lock trace.jsonl"
        self.ledger.append("lane-l", "start")  # HERDR_LANE_LOCK_TRACE unset: nothing is written
        self.assertFalse(trace.exists())
        # The holder lets go only once this process has asked for the lock (its first flock call), and
        # keeps it 0.3 s more: so this process waits at least that long, however loaded the machine.
        script = ("import sys, time; sys.path.insert(0, sys.argv[3]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.state import records_locked\n"
                  "with records_locked():\n"
                  "    print('held', flush=True); sys.stdin.readline(); time.sleep(0.3)\n")
        env = {**os.environ, "HERDR_LANE_LOCK_TRACE": str(trace)}
        holder = subprocess.Popen([sys.executable, "-c", script, "send", "a secret prompt", str(ROOT / "mux/lib")],
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=env)
        self.addCleanup(holder.kill)
        self.assertEqual(holder.stdout.readline().strip(), "held")
        flock = fcntl.flock

        def asked(fd: int, operation: int) -> None:
            if not holder.stdin.closed:
                holder.stdin.close()  # the holder's readline returns: it releases 0.3 s later
            flock(fd, operation)

        with unittest.mock.patch.dict(os.environ, {"HERDR_LANE_LOCK_TRACE": str(trace)}), \
                unittest.mock.patch.object(fcntl, "flock", asked):
            self.ledger.append("lane-l", "send")  # waits for the holder, then holds the lock itself
        self.assertTrue(holder.stdin.closed, "append never asked for the lock")
        self.assertEqual(holder.wait(timeout=30), 0)
        holder.stdout.close()
        rows = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertEqual(len(rows), 2, rows)
        held, waited = rows  # in the lock's order: the holder's row is written before it lets go
        self.assertEqual((held["pid"], held["who"]), (holder.pid, "-c send"))
        self.assertGreaterEqual(held["hold_s"], 0.3)
        self.assertEqual(waited["pid"], os.getpid())
        self.assertGreaterEqual(waited["wait_s"], 0.3)
        self.assertTrue(waited["where"].startswith("ledger."), waited["where"])
        self.assertEqual(set(waited), {"at", "pid", "who", "where", "thread", "wait_s", "hold_s"})
        self.assertNotIn("secret", trace.read_text())
        self.assertEqual(stat.S_IMODE(trace.stat().st_mode), 0o600)

    def test_a_lock_trace_row_is_written_before_the_lock_is_released(self) -> None:
        """Else a waiter could take the lock and write its row first: the rows would not follow the lock."""
        import fcntl
        trace = Path(self.tmp.name) / "trace.jsonl"
        write = self.state._trace_lock
        held: list[bool] = []

        def probe(*args, **kwargs) -> None:
            fd = os.open(self.dir, os.O_RDONLY)  # another descriptor: excluded while this process holds the lock
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                held.append(False)
            except BlockingIOError:
                held.append(True)
            finally:
                os.close(fd)
            write(*args, **kwargs)

        with unittest.mock.patch.dict(os.environ, {"HERDR_LANE_LOCK_TRACE": str(trace)}), \
                unittest.mock.patch.object(self.state, "_trace_lock", probe):
            with self.state.records_locked():
                pass
            with self.state.try_locked() as locked:
                self.assertTrue(locked)
        self.assertEqual(held, [True, True])
        self.assertEqual([row["where"].split(":")[0] for row in map(json.loads, trace.read_text().splitlines())],
                         [f"{__name__}.test_a_lock_trace_row_is_written_before_the_lock_is_released"] * 2)

    def test_staged_outcomes_are_written_only_once_delivered(self) -> None:
        self.state.write_json(self.dir / "lane-l.sent", {"time": 2.0, "send": 1})
        self.ledger.stage()
        self.ledger.tell("lane-l", "result", 2.0, via="wait", pid=9, delivered={"line": "RESULT: done"})
        self.ledger.note("lane-l", "close", pane="w1:p2")
        self.assertEqual(self.ledger.events("lane-l"), [])
        self.ledger.flush(False)
        self.assertIsNone(self.ctx.TOLD)
        rows = self.ledger.events("lane-l")
        self.assertEqual([(row["ev"], row.get("reason"), row.get("kind")) for row in rows],
                         [("ended", "not_delivered", "result"), ("close", None, None)])
        self.assertNotIn("delivered", self.sent())  # still owed
        self.ledger.stage()
        self.ledger.tell("lane-l", "result", 2.0, via="wait", pid=9, delivered={"line": "RESULT: done"})
        self.ledger.flush(True)
        self.assertEqual(self.sent()["delivered"]["event"], 3)

    def test_rows_of_an_older_lane_machine_are_logged_as_told(self) -> None:
        """A lane machine whose herdr-lane predates the engine sends raw rows (no verdict, no reported)."""
        watching = lane_module("watching")
        self.state = sys.modules["mux_lane.state"]
        self.state.write_json(self.dir / "fix-x.lane", {"pane_id": "w1:p2", "machine": "box2", "target": "me@box",
                                                        "result_file": "/remote/result.md"})
        self.state.write_json(self.dir / "fix-x.sent", {"time": 7.0, "send": 1, "file": "/remote/result.md"})
        watch = watching.Watch(["fix-x"], 1)
        spec = watching.watch_spec("fix-x")
        events = watch.take_rows("box2", [spec], [{"lane": "fix-x", "state": "blocked", "complete": False}])
        self.assertEqual([kind for kind, _ in events], ["blocked"])
        watch.clocks["fix-x"] = (10_000.0, time.monotonic())  # idle long past the grace, by this watch's clock
        events = watch.take_rows("box2", [spec], [{"lane": "fix-x", "state": "idle", "complete": False}])
        self.assertEqual([kind for kind, _ in events], ["quiet"])
        rows = self.ledger.events("fix-x")
        self.assertEqual([(row["ev"], row["via"], row["machine"], row["send"]) for row in rows],
                         [("blocked", "watch", "box2", 1), ("quiet", "watch", "box2", 1)])
        self.assertEqual(json.loads((self.dir / "fix-x.sent").read_text())["reported"], ["quiet"])

    def test_events_keep_lines_and_capped_texts_never_bodies(self) -> None:
        self.ledger.told("lane-l", "checkpoint", 0.0, via="watch", texts=["a  b\nc" * 200] * 10,
                         line="RESULT: done " + "x" * 1000)
        row = self.ledger.events("lane-l")[0]
        self.assertTrue(row["texts"][0].startswith("a b c"))
        self.assertLessEqual(sum(len(text) for text in row["texts"]), self.ledger.TEXT_MAX)
        self.assertEqual(len(row["line"]), self.ledger.DETAIL_MAX)
        self.ledger.append("lane-l", "close")
        with (self.dir / "lane-l.events").open("a") as handle:
            handle.write("not json\n")
        self.ledger.append("lane-l", "start")
        self.assertEqual([row["seq"] for row in self.ledger.events("lane-l")], [1, 2, 3])
        self.assertEqual([row["ev"] for row in self.ledger.since_start(self.ledger.events("lane-l"))], ["start"])


class BoundedLockAndFlusherTests(unittest.TestCase):
    """Bounded records_locked/try_locked, batched flush, detached flusher, signal safety,
    autoprune flush sweep, and bounded codex queue timeout (Herdr backend)."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.base = Path(self.tmp.name)
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        for name, body in (("herdr", FAKE_HERDR_CLI), ("codex", FAKE_CODEX)):
            (bin_dir / name).write_text(body)
            (bin_dir / name).chmod(0o755)
        self.calls = self.base / "calls.log"
        self.state = self.base / "state"
        self.dir = self.state / "herdr-lane"
        self.dir.mkdir(parents=True)
        self.env = {**os.environ, "PATH": path_without_ff(bin_dir), "FAKE_LOG": str(self.calls),
                    "XDG_STATE_HOME": str(self.state), "FAKE_WAIT": "done", "CODEX_HOME": str(self.base / "codex-home"),
                    "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
                    "HERDR_LANE_AUTO_PRUNE": "0", "HERDR_PANE_ID": "w1:p7"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID",                     "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW", "HERDR_LANE_LOCK_TIMEOUT_S", "HERDR_LANE_FLUSH_TIMEOUT_S", "HERDR_LANE_FLUSHER_TIMEOUT_S",
                    "HERDR_LANE_LOCK_TRACE", "HERDR_LANE_CODEX_QUEUE_TIMEOUT_S"):
            self.env.pop(key, None)
        self._holders: list[subprocess.Popen[str]] = []

    def tearDown(self) -> None:
        for holder in self._holders:
            if holder.poll() is None:
                try:
                    if holder.stdin:
                        holder.stdin.close()
                    holder.wait(timeout=5)
                except (OSError, subprocess.SubprocessError):
                    holder.kill()
                    holder.wait()
            for stream in (holder.stdin, holder.stdout, holder.stderr):
                if stream:
                    with contextlib.suppress(OSError):
                        stream.close()
        self.tmp.cleanup()

    def start_lock_holder(self, hold_s: float = 30.0) -> subprocess.Popen[str]:
        """Hold the state dir flock for `hold_s` seconds (or until stdin closes)."""
        script = (
            "import fcntl, os, select, sys\n"
            "d = sys.argv[1]; hold = float(sys.argv[2])\n"
            "os.makedirs(d, exist_ok=True)\n"
            "fd = os.open(d, os.O_RDONLY)\n"
            "fcntl.flock(fd, fcntl.LOCK_EX)\n"
            "print('held', flush=True)\n"
            "select.select([sys.stdin], [], [], hold)\n"
            "os.close(fd)\n"
        )
        proc = subprocess.Popen([sys.executable, "-c", script, str(self.dir), str(hold_s)],
                                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self._holders.append(proc)
        assert proc.stdout is not None
        self.assertEqual(proc.stdout.readline().strip(), "held")
        return proc

    def release_holder(self, holder: subprocess.Popen[str]) -> None:
        if holder.stdin:
            with contextlib.suppress(OSError):
                holder.stdin.close()
        self.assertEqual(holder.wait(timeout=10), 0)

    def wait_until(self, predicate, timeout: float = 15.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.05)
        return predicate()

    def sent(self, lane: str) -> dict:
        path = self.dir / f"{lane}.sent"
        return json.loads(path.read_text()) if path.exists() else {}

    def claims_flushes(self) -> list[Path]:
        claims = self.dir / ".claims"
        return sorted(claims.glob("flush-*.json")) if claims.is_dir() else []

    def test_records_locked_timeout_try_locked_and_lock_trace(self) -> None:
        state_mod = lane_module("state", XDG_STATE_HOME=str(self.state))
        errors_mod = sys.modules["mux_lane.errors"]
        self.assertIn("LANE_LOCK_TRACE", state_mod.records_locked.__doc__ or "")  # alias HERDR_LANE_LOCK_TRACE
        self.assertIn("LANE_LOCK_TRACE", state_mod.try_locked.__doc__ or "")
        self.assertIn("LANE_LOCK_TRACE", state_mod._trace_lock.__doc__ or "")
        trace = self.base / "trace.jsonl"
        holder = self.start_lock_holder(30.0)
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state),
                                                   "HERDR_LANE_LOCK_TRACE": str(trace)}):
            with state_mod.try_locked() as locked:
                self.assertFalse(locked)
            started = time.monotonic()
            with self.assertRaises(errors_mod.StateLockBusy) as caught:
                with state_mod.records_locked(timeout=0.2):
                    self.fail("acquired lock while held")
            self.assertGreaterEqual(time.monotonic() - started, 0.15)
            self.assertIn("not a lane result", str(caught.exception))
            self.release_holder(holder)
            with state_mod.try_locked() as locked:
                self.assertTrue(locked)
                with state_mod.try_locked() as inner:
                    self.assertTrue(inner)
                with state_mod.records_locked(timeout=0.0):
                    pass
        rows = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertEqual(len(rows), 2, rows)
        self.assertTrue(rows[0].get("timeout"))
        self.assertGreaterEqual(rows[0]["wait_s"], 0.15)
        self.assertEqual(set(rows[1]), {"at", "pid", "who", "where", "thread", "wait_s", "hold_s"})

    def test_send_with_lock_held_errors_cleanly_and_submits_nothing(self) -> None:
        (self.dir / "lane-s.lane").write_text(json.dumps({"pane_id": "w1:p2", "kind": "claude"}))
        holder = self.start_lock_holder(30.0)
        try:
            for extra in (("--foreground",), ("--no-wait",)):
                with self.subTest(extra=extra):
                    started = time.monotonic()
                    res = subprocess.run([sys.executable, str(TOOL), "send", "lane-s", "hello", *extra],
                                         env={**self.env, "HERDR_LANE_LOCK_TIMEOUT_S": "0.3"},
                                         capture_output=True, text=True, timeout=15)
                    self.assertLess(time.monotonic() - started, 5.0)
                    self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
                    self.assertIn("state lock busy: nothing was sent", res.stderr)
                    self.assertIn("not a lane result", res.stderr)
            calls = self.calls.read_text().splitlines() if self.calls.exists() else []
            self.assertFalse(any("agent prompt" in line for line in calls), calls)
            self.assertFalse((self.dir / "lane-s.sent").exists())
            self.assertEqual(lane_events(self.dir, "lane-s"), [])
        finally:
            self.release_holder(holder)

    def test_thirty_second_lock_holder_send_wait_watch_exit_under_12s_and_flusher_writes_once_in_order(self) -> None:
        # 1) `wait` with a held lock started before the result (bounded flush timeout -> exits promptly)
        result_w = self.base / "wait-result.md"
        sent_time = time.time() - 5.0
        (self.dir / "lane-w.lane").write_text(json.dumps({"pane_id": "w1:p2", "kind": "claude",
                                                          "result_file": str(result_w)}))
        (self.dir / "lane-w.sent").write_text(json.dumps({"time": sent_time, "send": 1, "file": str(result_w)}))
        holder = self.start_lock_holder(30.0)
        result_w.write_text("RESULT: done\n")
        started = time.monotonic()
        proc = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-w", "--foreground",
                                 "--until-file", str(result_w)],
                                env={**self.env, "HERDR_LANE_FLUSH_TIMEOUT_S": "0.5"},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        out = proc.stdout.read()  # must reach EOF promptly even while detached flusher lives
        err = proc.stderr.read()
        proc.wait(timeout=15)
        proc.stdout.close()
        proc.stderr.close()
        elapsed = time.monotonic() - started
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("RESULT: done", out)
        self.assertLessEqual(elapsed, 12.0, f"wait took {elapsed:.2f}s (> 12s)")
        self.assertIsNone(holder.poll(), "holder must still hold the 30s lock after parent exited")
        flushes = self.claims_flushes()
        self.assertEqual(len(flushes), 1, flushes)
        self.assertEqual(stat.S_IMODE(flushes[0].stat().st_mode), 0o600)
        payload = json.loads(flushes[0].read_text())
        self.assertEqual(payload["v"], 1)
        self.assertTrue(payload["by"])
        self.release_holder(holder)
        self.assertTrue(self.wait_until(lambda: bool(self.sent("lane-w").get("delivered")) and not self.claims_flushes()),
                        "detached flusher did not flush wait outcome")
        rows = [row for row in lane_events(self.dir, "lane-w") if row["ev"] == "result"]
        self.assertEqual(len(rows), 1, rows)

        # 2) `send` where the 30 s lock holder starts AFTER send acquires lock, BEFORE result is written
        result_s = self.base / "send-result.md"
        (self.dir / "lane-s.lane").write_text(json.dumps({"pane_id": "w1:p3", "kind": "claude",
                                                          "result_file": str(result_s)}))
        proc_s = subprocess.Popen([sys.executable, str(TOOL), "send", "lane-s", "go", "--foreground",
                                   "--until-file", str(result_s)],
                                  env={**self.env, "HERDR_LANE_FLUSH_TIMEOUT_S": "0.5"},
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertTrue(self.wait_until(lambda: (self.dir / "lane-s.pid").exists()), "send did not arm wait")
        holder_s = self.start_lock_holder(30.0)
        started_s = time.monotonic()
        result_s.write_text("RESULT: done\n")
        out_s = proc_s.stdout.read()
        err_s = proc_s.stderr.read()
        proc_s.wait(timeout=15)
        proc_s.stdout.close()
        proc_s.stderr.close()
        elapsed_s = time.monotonic() - started_s
        self.assertEqual(proc_s.returncode, 0, out_s + err_s)
        self.assertIn("RESULT: done", out_s)
        self.assertLessEqual(elapsed_s, 12.0)
        self.assertIsNone(holder_s.poll())
        self.release_holder(holder_s)
        self.assertTrue(self.wait_until(lambda: bool(self.sent("lane-s").get("delivered")) and not self.claims_flushes()),
                        "detached flusher did not flush send outcome")
        evs_s = [row["ev"] for row in lane_events(self.dir, "lane-s")]
        self.assertEqual([ev for ev in evs_s if ev in ("send", "result")], ["send", "result"], evs_s)

        # 3) `watch` on 2 lanes with a 30 s lock holder started before the results
        for name in ("lane-a", "lane-b"):
            rpath = self.base / f"{name}.md"
            (self.dir / f"{name}.lane").write_text(json.dumps({"pane_id": f"w1:p{name[-1]}", "kind": "claude",
                                                               "result_file": str(rpath)}))
            (self.dir / f"{name}.sent").write_text(json.dumps({"time": sent_time, "send": 1, "file": str(rpath)}))
            rpath.write_text("RESULT: done\n")
        holder_m = self.start_lock_holder(30.0)
        started_m = time.monotonic()
        proc_m = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "lane-b", "--foreground"],
                                  env={**self.env, "HERDR_LANE_FLUSH_TIMEOUT_S": "0.5"},
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        out_m = proc_m.stdout.read()
        err_m = proc_m.stderr.read()
        proc_m.wait(timeout=15)
        proc_m.stdout.close()
        proc_m.stderr.close()
        elapsed_m = time.monotonic() - started_m
        self.assertEqual(proc_m.returncode, 0, out_m + err_m)
        self.assertIn("lane-a", out_m)
        self.assertIn("lane-b", out_m)
        self.assertLessEqual(elapsed_m, 12.0)
        self.assertIsNone(holder_m.poll())
        self.assertEqual(len(self.claims_flushes()), 1)  # one batched payload for both lanes
        self.release_holder(holder_m)
        self.assertTrue(self.wait_until(lambda: (bool(self.sent("lane-a").get("delivered"))
                                                 and bool(self.sent("lane-b").get("delivered"))
                                                 and not self.claims_flushes())),
                        "detached flusher did not flush watch batch")
        for name in ("lane-a", "lane-b"):
            self.assertEqual([row["ev"] for row in lane_events(self.dir, name) if row["ev"] == "result"], ["result"])

    def test_watch_on_three_lanes_makes_one_lock_acquisition(self) -> None:
        sent_time = time.time() - 5.0
        lanes = ("lane-1", "lane-2", "lane-3")
        for idx, name in enumerate(lanes, 2):
            rpath = self.base / f"{name}.md"
            (self.dir / f"{name}.lane").write_text(json.dumps({"pane_id": f"w1:p{idx}", "kind": "claude",
                                                               "result_file": str(rpath)}))
            (self.dir / f"{name}.sent").write_text(json.dumps({
                "time": sent_time, "send": 1, "file": str(rpath),
                "checkpoints": {"lane": name, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            }))
            rpath.write_text("RESULT: done\n")
        # Spy test: records_locked is called exactly once for a 3-lane watch flush.
        watching = lane_module("watching", XDG_STATE_HOME=str(self.state))
        state_mod = sys.modules["mux_lane.state"]
        ledger_mod = sys.modules["mux_lane.ledger"]
        cli_mod = lane_module("cli", XDG_STATE_HOME=str(self.state))
        watching = sys.modules["mux_lane.watching"]
        state_mod = sys.modules["mux_lane.state"]
        ledger_mod = sys.modules["mux_lane.ledger"]
        parser = cli_mod.build_parser()
        args = parser.parse_args(["watch", *lanes, "--foreground"])
        real_locked = state_mod.records_locked
        acquisitions = 0

        @contextlib.contextmanager
        def spy_locked(*a, **kw):
            nonlocal acquisitions
            if not getattr(state_mod._LOCK, "depth", 0):
                acquisitions += 1
            with real_locked(*a, **kw):
                yield

        with unittest.mock.patch.dict(os.environ, self.env), \
             unittest.mock.patch.object(state_mod, "records_locked", spy_locked), \
             unittest.mock.patch.object(ledger_mod, "records_locked", spy_locked), \
             unittest.mock.patch("builtins.print"):
            code = watching.watch_main(args, parser)
        self.assertEqual(code, 0)
        self.assertEqual(acquisitions, 1, f"expected 1 records_locked acquisition for 3-lane watch, got {acquisitions}")
        for name in lanes:
            self.assertTrue(self.sent(name).get("delivered"), name)

        # Trace verification on full CLI subprocess as well
        trace = self.base / "watch-trace.jsonl"
        for name in lanes:
            (self.dir / f"{name}.seen").unlink(missing_ok=True)
            (self.dir / f"{name}.sent").write_text(json.dumps({
                "time": sent_time, "send": 2, "file": str(self.base / f"{name}.md"),
                "checkpoints": {"lane": name, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            }))
        res = subprocess.run([sys.executable, str(TOOL), "watch", *lanes, "--foreground"],
                             env={**self.env, "HERDR_LANE_LOCK_TRACE": str(trace)},
                             capture_output=True, text=True, timeout=30)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        rows = [json.loads(line) for line in trace.read_text().splitlines()]
        flush_rows = [row for row in rows if row["where"].startswith("ledger.flush")]
        self.assertEqual(len(flush_rows), 1, rows)

    def test_sigterm_between_print_and_flush_and_mid_flush_cli_and_watching(self) -> None:
        sent_time = time.time() - 5.0
        for target in ("cli-between", "cli-mid", "watch-between", "watch-mid"):
            with self.subTest(target=target):
                lane = f"lane-{target}"
                rpath = self.base / f"{lane}.md"
                (self.dir / f"{lane}.lane").write_text(json.dumps({"pane_id": "w1:p2", "kind": "claude",
                                                                   "result_file": str(rpath)}))
                (self.dir / f"{lane}.sent").write_text(json.dumps({
                    "time": sent_time, "send": 1, "file": str(rpath),
                    "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
                }))
                rpath.write_text("RESULT: done\n")
                cli_mod = lane_module("cli", XDG_STATE_HOME=str(self.state))
                sending = sys.modules["mux_lane.sending"]
                watching = sys.modules["mux_lane.watching"]
                ledger_mod = sys.modules["mux_lane.ledger"]
                parser = cli_mod.build_parser()
                real_flush = ledger_mod.flush
                holder: subprocess.Popen[str] | None = None

                def print_then_sigterm(*a, **kw):
                    os.kill(os.getpid(), signal.SIGTERM)

                def flush_with_mid_sigterm(delivered, **kw):
                    nonlocal holder
                    import threading
                    # Hold the lock briefly from another process and send SIGTERM mid-flush.
                    holder = self.start_lock_holder(30.0)
                    def fire():
                        time.sleep(0.1)
                        os.kill(os.getpid(), signal.SIGTERM)
                        time.sleep(0.1)
                        self.release_holder(holder)
                    threading.Thread(target=fire, daemon=True).start()
                    return real_flush(delivered, **kw)

                with unittest.mock.patch.dict(os.environ, self.env):
                    if target.startswith("cli"):
                        args = parser.parse_args(["wait", lane, "--foreground", "--until-file", str(rpath)])
                        if target.endswith("between"):
                            with unittest.mock.patch("builtins.print", side_effect=print_then_sigterm):
                                code = sending.send_or_wait(args, parser)
                        else:
                            with unittest.mock.patch("builtins.print"), \
                                 unittest.mock.patch.object(ledger_mod, "flush", side_effect=flush_with_mid_sigterm):
                                code = sending.send_or_wait(args, parser)
                    else:
                        args = parser.parse_args(["watch", lane, "--foreground"])
                        if target.endswith("between"):
                            with unittest.mock.patch("builtins.print", side_effect=print_then_sigterm):
                                code = watching.watch_main(args, parser)
                        else:
                            with unittest.mock.patch("builtins.print"), \
                                 unittest.mock.patch.object(ledger_mod, "flush", side_effect=flush_with_mid_sigterm):
                                code = watching.watch_main(args, parser)
                self.assertEqual(code, 0)
                self.assertTrue(self.sent(lane).get("delivered"), f"{target}: missing delivered")
                rows = lane_events(self.dir, lane)
                self.assertTrue(any(row["ev"] == "result" for row in rows), rows)
                self.assertFalse(any(row["ev"] == "ended" and row.get("reason") == "stopped" for row in rows), rows)

    def test_flusher_with_closed_stdout_and_killpg_survival(self) -> None:
        rpath = self.base / "killpg-result.md"
        sent_time = time.time() - 5.0
        (self.dir / "lane-k.lane").write_text(json.dumps({"pane_id": "w1:p2", "kind": "claude",
                                                          "result_file": str(rpath)}))
        (self.dir / "lane-k.sent").write_text(json.dumps({"time": sent_time, "send": 1, "file": str(rpath)}))
        rpath.write_text("RESULT: done\n")
        holder = self.start_lock_holder(30.0)
        # Keep a sibling in the parent's process group so os.killpg(parent_pgid, SIGTERM) hits a live group.
        launcher = (
            "import os, subprocess, sys, time\n"
            "sibling = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)'])\n"
            "res = subprocess.run([sys.executable, sys.argv[1], 'wait', 'lane-k', '--foreground', "
            "'--until-file', sys.argv[2]], check=False)\n"
            "sys.exit(res.returncode)\n"
        )
        started = time.monotonic()
        parent = subprocess.Popen(
            [sys.executable, "-c", launcher, str(TOOL), str(rpath)],
            env={**self.env, "HERDR_LANE_FLUSH_TIMEOUT_S": "0.5"},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True,
        )
        parent_pgid = parent.pid
        # Wait until the parent finishes printing and spawning the flusher; wait's stdout closes at exit.
        # Since sibling keeps launcher's group alive, read line-by-line then killpg parent's group!
        assert parent.stdout is not None
        line = parent.stdout.readline()
        self.assertIn("RESULT: done", line)
        self.assertTrue(self.wait_until(lambda: bool(self.claims_flushes()), timeout=10.0),
                        "flush payload was not written")
        elapsed = time.monotonic() - started
        self.assertLessEqual(elapsed, 12.0)
        # Kill the entire parent process group — must NOT kill the detached flusher (different session)!
        os.killpg(parent_pgid, signal.SIGTERM)
        parent.wait(timeout=10)
        parent.stdout.close()
        parent.stderr.close()
        # Release lock: the detached flusher must still be alive and complete the flush!
        self.release_holder(holder)
        self.assertTrue(self.wait_until(lambda: bool(self.sent("lane-k").get("delivered")) and not self.claims_flushes()),
                        "detached flusher died on os.killpg of parent group")

    def test_newer_send_t2_before_flusher_t1_keeps_t2_intact_and_marks_t1_stale(self) -> None:
        ledger = lane_module("ledger", XDG_STATE_HOME=str(self.state))
        t1, t2 = 100.0, 200.0
        (self.dir / "lane-t.sent").write_text(json.dumps({"v": 2, "time": t1, "send": 1}))
        holder = self.start_lock_holder(30.0)
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"}):
            ledger.stage()
            ledger.tell("lane-t", "result", t1, via="wait", pid=42, delivered={"line": "RESULT: done"})
            self.assertFalse(ledger.flush(True, timeout=0.1, by="herdr-lane wait"))
        flushes = self.claims_flushes()
        self.assertEqual(len(flushes), 1)
        # Before the flusher runs, simulate a newer send T2 replacing .sent!
        (self.dir / "lane-t.sent").write_text(json.dumps({"v": 2, "time": t2, "send": 2, "by": "w1:p7"}))
        self.release_holder(holder)
        self.assertTrue(self.wait_until(lambda: not self.claims_flushes()), "flusher did not finish")
        # T2 stays completely intact; T1's event is recorded with stale=True.
        marker = self.sent("lane-t")
        self.assertEqual((marker["time"], marker["send"]), (t2, 2))
        self.assertNotIn("delivered", marker)
        rows = lane_events(self.dir, "lane-t")
        self.assertEqual(len(rows), 1, rows)
        self.assertEqual((rows[0]["ev"], rows[0].get("stale")), ("result", True))

    def test_second_concurrent_command_produces_at_most_duplicate_never_loss(self) -> None:
        ledger = lane_module("ledger", XDG_STATE_HOME=str(self.state))
        t1 = 100.0
        (self.dir / "lane-c.sent").write_text(json.dumps({"v": 2, "time": t1, "send": 1}))
        holder = self.start_lock_holder(30.0)
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"}):
            ledger.stage()
            ledger.tell("lane-c", "result", t1, via="wait", pid=42, delivered={"line": "RESULT: done"})
            self.assertFalse(ledger.flush(True, timeout=0.1, by="herdr-lane wait"))
        # Release lock and immediately have a second command deliver the same lane concurrently.
        self.release_holder(holder)
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"}):
            ledger.told("lane-c", "read", t1, via="result", pid=99, only_undelivered=True,
                        delivered={"line": "RESULT: done"})
        self.assertTrue(self.wait_until(lambda: not self.claims_flushes()), "flusher did not finish")
        self.assertTrue(self.sent("lane-c").get("delivered"), "delivered entry was lost")
        rows = lane_events(self.dir, "lane-c")
        self.assertEqual(len(rows), 2, rows)
        self.assertEqual({row["ev"] for row in rows}, {"result", "read"})

    def test_payload_v_by_mode_0600_unknown_v_autoprune_and_gone_state_dir(self) -> None:
        ledger = lane_module("ledger", XDG_STATE_HOME=str(self.state))
        auto = lane_module("autoprune")
        claims = self.dir / ".claims"
        claims.mkdir(parents=True, exist_ok=True)
        t1 = 50.0
        (self.dir / "lane-p.sent").write_text(json.dumps({"v": 2, "time": t1, "send": 1}))

        # 1) Unknown version v=99 refused and logged (by both run_flusher and autoprune), file NOT deleted
        unknown = claims / "flush-unknown.json"
        unknown.write_text(json.dumps({"v": 99, "by": "future-lane", "entries": [
            {"what": "event", "lane": "lane-p", "ev": "result", "fields": {}}
        ]}))
        old_ts = time.time() - 2 * 86_400
        os.utime(unknown, (old_ts, old_ts))
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}):
            self.assertEqual(ledger.run_flusher(unknown), 1)
        self.assertTrue(unknown.exists(), "unknown-version payload must not be deleted silently")
        self.assertEqual(lane_events(self.dir, "lane-p"), [])
        self.assertIn("unknown payload version 99", (claims / "flush.log").read_text())

        # 2) Valid v=1 payload >1 day old replayed by autoprune; fresh (<1 day) left alone
        old_valid = claims / "flush-old-valid.json"
        old_valid.write_text(json.dumps({"v": 1, "by": "herdr-lane wait", "entries": [
            {"what": "told", "lane": "lane-p", "ev": "result", "send_time": t1,
             "options": {"via": "wait", "pid": 7, "by": "w1:p7", "delivered": {"line": "RESULT: done"}}}
        ]}))
        os.utime(old_valid, (old_ts, old_ts))
        fresh_valid = claims / "flush-fresh.json"
        fresh_valid.write_text(json.dumps({"v": 1, "by": "herdr-lane wait", "entries": [
            {"what": "event", "lane": "lane-p", "ev": "ended", "fields": {"reason": "timeout"}}
        ]}))
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}):
            summary_line = auto.prune_once(14.0)
        self.assertFalse(old_valid.exists(), "old valid flush payload should be replayed and removed")
        self.assertTrue(fresh_valid.exists(), "fresh flush payload (<1 day) should be left alone")
        self.assertTrue(unknown.exists(), "unknown-version payload must remain after autoprune")
        self.assertTrue(self.sent("lane-p").get("delivered"))
        self.assertIn("1 replayed", summary_line)
        self.assertIn("1 refused", summary_line)
        self.assertIn("unknown payload version 99", summary_line)

        # 3) Flusher exits cleanly (0) when state_dir is gone and never recreates it
        gone_state = self.base / "gone-state"
        gone_payload = gone_state / "herdr-lane" / ".claims" / "flush-gone.json"
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(gone_state)}):
            self.assertEqual(ledger.run_flusher(gone_payload), 0)
        self.assertFalse(gone_state.exists())

    def test_codex_queue_timeout_records_not_delivered_and_triggers_notification_fallback(self) -> None:
        (self.dir / "lane-q.sent").write_text(json.dumps({"v": 2, "time": time.time() - 5.0, "send": 1}))
        started = time.monotonic()
        res = subprocess.run(
            [sys.executable, str(TOOL), "wait", "lane-q", "--thread", "thread-9", "--no-detach"],
            env={**self.env, "FAKE_CODEX_SLEEP": "10", "HERDR_LANE_CODEX_QUEUE_TIMEOUT_S": "0.4"},
            capture_output=True, text=True, timeout=15,
        )
        elapsed = time.monotonic() - started
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertLess(elapsed, 5.0, f"codex queue did not time out promptly ({elapsed:.2f}s)")
        rows = lane_events(self.dir, "lane-q")
        self.assertTrue(any(row["ev"] == "ended" and row.get("reason") == "not_delivered" for row in rows), rows)
        self.assertNotIn("delivered", self.sent("lane-q"))
        calls = self.calls.read_text().splitlines()
        self.assertTrue(any(line.startswith("herdr notification show ") for line in calls), calls)
        self.assertIn("codex queue timed out", (self.dir / "lane-q.log").read_text())


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
