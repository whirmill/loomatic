#!/usr/bin/env python3
"""`lane` on Rex under a held state lock: the bounded lock, batched flush, detached flusher and signal safety."""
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
from pathlib import Path

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_rex import LANE, LaneRexTestCase, ROOT  # noqa: E402


class RexBoundedLockAndSignalTests(LaneRexTestCase):
    """Bounded state lock, batched flush, detached flusher, signal masking,
    RexStream spawn safety, codex queue timeout, and 20-iteration SIGTERM storm on the Rex backend."""

    def setUp(self) -> None:
        super().setUp()
        self._holders: list[subprocess.Popen[str]] = []
        self.addCleanup(self._cleanup_holders)

    def _cleanup_holders(self) -> None:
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

    def start_lock_holder(self, hold_s: float = 30.0) -> subprocess.Popen[str]:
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
        proc = subprocess.Popen([sys.executable, "-c", script, str(self.lanes), str(hold_s)],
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
        path = self.lanes / f"{lane}.sent"
        return json.loads(path.read_text()) if path.exists() else {}

    def events(self, lane: str) -> list[dict]:
        path = self.lanes / f"{lane}.events"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def claims_flushes(self) -> list[Path]:
        claims = self.lanes / ".claims"
        return sorted(claims.glob("flush-*.json")) if claims.is_dir() else []

    def test_rex_send_with_lock_held_errors_cleanly_and_submits_nothing(self) -> None:
        self.start("lane-rb")
        before = len(self.calls())
        holder = self.start_lock_holder(30.0)
        try:
            for extra in (("--foreground",), ("--no-wait",)):
                with self.subTest(extra=extra):
                    started = time.monotonic()
                    res = self.lane("send", "lane-rb", "hello", *extra,
                                    **constants({"mux_lane.config.LOCK_TIMEOUT_S": 0.3}))
                    self.assertLess(time.monotonic() - started, 5.0)
                    self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
                    self.assertIn("state lock busy: nothing was sent", res.stderr)
                    self.assertIn("not a lane result", res.stderr)
            after_calls = self.calls()[before:]
            self.assertFalse(any(call[:3] == ["api", "call", "block.event"] for call in after_calls), after_calls)
            self.assertFalse((self.lanes / "lane-rb.sent").exists())
        finally:
            self.release_holder(holder)

    def test_rex_thirty_second_lock_holder_send_wait_watch_exit_under_12s_and_flusher_writes_once_in_order(self) -> None:
        # 1) `wait` under a held lock (bounded flush timeout -> exits promptly and spawns detached flusher)
        self.start("lane-rw")
        result_w = self.tmp / "rex-wait.md"
        sent_time = time.time() - 5.0
        (self.lanes / "lane-rw.sent").write_text(json.dumps({"v": 2, "time": sent_time, "send": 1, "file": str(result_w)}))
        holder = self.start_lock_holder(30.0)
        result_w.write_text("RESULT: done\n")
        started = time.monotonic()
        proc = subprocess.Popen([sys.executable, str(LANE), "wait", "lane-rw", "--foreground",
                                 "--until-file", str(result_w)],
                                env=self.env(LANE_FLUSH_TIMEOUT_S="0.5"),
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        out = proc.stdout.read()
        err = proc.stderr.read()
        proc.wait(timeout=15)
        proc.stdout.close()
        proc.stderr.close()
        elapsed = time.monotonic() - started
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("RESULT: done", out)
        self.assertLessEqual(elapsed, 12.0, f"Rex wait took {elapsed:.2f}s (> 12s)")
        self.assertIsNone(holder.poll())
        flushes = self.claims_flushes()
        self.assertEqual(len(flushes), 1, flushes)
        self.assertEqual(stat.S_IMODE(flushes[0].stat().st_mode), 0o600)
        payload = json.loads(flushes[0].read_text())
        self.assertEqual(payload["v"], 1)
        self.assertTrue(payload["by"])
        self.release_holder(holder)
        self.assertTrue(self.wait_until(lambda: bool(self.sent("lane-rw").get("delivered")) and not self.claims_flushes()),
                        "detached flusher did not flush Rex wait outcome")
        self.assertEqual(len([row for row in self.events("lane-rw") if row["ev"] == "result"]), 1)

        # 2) `send` where the 30 s lock holder starts before the result is written
        self.start("lane-rs")
        result_s = self.tmp / "rex-send.md"
        proc_s = subprocess.Popen(
            [sys.executable, str(LANE), "send", "lane-rs", f"work:0.3:{result_s}:RESULT: done",
             "--foreground", "--until-file", str(result_s), "--timeout-min", "1"],
            env=self.env(LANE_FLUSH_TIMEOUT_S="0.5"),
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        # The caller's wait marker beside the lane's assignment record (wait-<caller>.pid: #234 B4).
        self.assertTrue(self.wait_until(lambda: any((self.lanes / "lane-rs" / ".meta").glob("wait-*.pid"))),
                        "Rex send did not arm")
        holder_s = self.start_lock_holder(30.0)
        started_s = time.monotonic()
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
        self.assertTrue(self.wait_until(lambda: bool(self.sent("lane-rs").get("delivered")) and not self.claims_flushes()),
                        "detached flusher did not flush Rex send outcome")
        evs_s = [row["ev"] for row in self.events("lane-rs") if row["ev"] in ("send", "result")]
        self.assertEqual(evs_s, ["send", "result"])

        # 3) `watch` on 2 Rex lanes with a 30 s lock holder started before the results
        for name in ("lane-ra", "lane-rb2"):
            self.start(name)
            rpath = self.tmp / f"{name}.md"
            rec = self.record(name)
            rec["result_file"] = str(rpath)
            (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
            (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(rec))
            (self.lanes / f"{name}.sent").write_text(json.dumps({
                "v": 2, "time": sent_time, "send": 1, "file": str(rpath),
                "checkpoints": {"lane": name, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            }))
            rpath.write_text("RESULT: done\n")
        holder_m = self.start_lock_holder(30.0)
        started_m = time.monotonic()
        proc_m = subprocess.Popen(
            [sys.executable, str(LANE), "watch", "lane-ra", "lane-rb2", "--foreground"],
            env=self.env(LANE_FLUSH_TIMEOUT_S="0.5"),
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        out_m = proc_m.stdout.read()
        err_m = proc_m.stderr.read()
        proc_m.wait(timeout=15)
        proc_m.stdout.close()
        proc_m.stderr.close()
        elapsed_m = time.monotonic() - started_m
        self.assertEqual(proc_m.returncode, 0, out_m + err_m)
        self.assertIn("lane-ra", out_m)
        self.assertIn("lane-rb2", out_m)
        self.assertLessEqual(elapsed_m, 12.0)
        self.assertIsNone(holder_m.poll())
        self.assertEqual(len(self.claims_flushes()), 1)
        self.release_holder(holder_m)
        self.assertTrue(self.wait_until(lambda: (bool(self.sent("lane-ra").get("delivered"))
                                                 and bool(self.sent("lane-rb2").get("delivered"))
                                                 and not self.claims_flushes())),
                        "detached flusher did not flush Rex watch batch")

    def test_rex_watch_on_three_lanes_makes_one_lock_acquisition(self) -> None:
        lanes = ("lane-r1", "lane-r2", "lane-r3")
        sent_time = time.time() - 5.0
        for name in lanes:
            self.start(name)
            rpath = self.tmp / f"{name}.md"
            rec = self.record(name)
            rec["result_file"] = str(rpath)
            (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
            (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(rec))
            (self.lanes / f"{name}.sent").write_text(json.dumps({
                "v": 2, "time": sent_time, "send": 1, "file": str(rpath),
                "checkpoints": {"lane": name, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            }))
            rpath.write_text("RESULT: done\n")
        trace = self.tmp / "rex-watch-trace.jsonl"
        res = self.lane("watch", *lanes, "--foreground", **constants({"mux_lane.state.LOCK_TRACE": str(trace)}))
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        rows = [json.loads(line) for line in trace.read_text().splitlines()]
        flush_rows = [row for row in rows if row["where"].startswith("ledger.flush")]
        self.assertEqual(len(flush_rows), 1, rows)
        for name in lanes:
            self.assertTrue(self.sent(name).get("delivered"), name)
            self.assertEqual([row["ev"] for row in self.events(name) if row["ev"] == "result"], ["result"])

    def test_rex_sigterm_mid_flush_wait_and_watch_preserves_delivered_and_no_ended_stopped(self) -> None:
        sent_time = time.time() - 5.0
        for mode in ("wait", "watch"):
            with self.subTest(mode=mode):
                name = f"lane-sig-{mode}"
                self.start(name)
                rpath = self.tmp / f"{name}.md"
                rec = self.record(name)
                rec["result_file"] = str(rpath)
                (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
                (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(rec))
                (self.lanes / f"{name}.sent").write_text(json.dumps({
                    "v": 2, "time": sent_time, "send": 1, "file": str(rpath),
                    "checkpoints": {"lane": name, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
                }))
                rpath.write_text("RESULT: done\n")
                # Hold lock so the process blocks mid-flush right after printing; send SIGTERM as soon as stdout arrives.
                holder = self.start_lock_holder(30.0)
                cmd = ([sys.executable, str(LANE), "wait", name, "--foreground", "--until-file", str(rpath)]
                       if mode == "wait" else [sys.executable, str(LANE), "watch", name, "--foreground"])
                proc = subprocess.Popen(cmd, env=self.env(), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                assert proc.stdout is not None
                line = proc.stdout.readline()
                self.assertIn("RESULT: done", line)
                os.kill(proc.pid, signal.SIGTERM)
                time.sleep(0.15)
                self.release_holder(holder)
                rest = proc.stdout.read()
                err = proc.stderr.read()
                proc.wait(timeout=15)
                proc.stdout.close()
                proc.stderr.close()
                self.assertEqual(proc.returncode, 0, line + rest + err)
                self.assertTrue(self.wait_until(lambda: bool(self.sent(name).get("delivered"))),
                                f"{mode}: delivered missing after mid-flush SIGTERM")
                evs = self.events(name)
                self.assertTrue(any(row["ev"] == "result" for row in evs), evs)
                self.assertFalse(any(row["ev"] == "ended" and row.get("reason") == "stopped" for row in evs), evs)

    def test_rex_codex_queue_timeout_records_not_delivered_and_falls_back_to_a_notice(self) -> None:
        self.start("lane-rcq")
        rpath = self.tmp / "rex-cq.md"
        (self.lanes / "lane-rcq.sent").write_text(json.dumps({"v": 2, "time": time.time() - 5.0, "send": 1,
                                                              "file": str(rpath)}))
        rpath.write_text("RESULT: done\n")
        slow_bin = self.tmp / "slow-codex-bin"
        slow_bin.mkdir()
        (slow_bin / "codex").write_text("#!/bin/sh\nsleep 10\n")
        (slow_bin / "codex").chmod(0o755)
        started = time.monotonic()
        res = self.lane(
            "wait", "lane-rcq", "--until-file", str(rpath), "--thread", "thread-rex", "--no-detach",
            PATH=system_path(slow_bin, self.bin),
            **constants({"mux_lane.config.CODEX_QUEUE_TIMEOUT_S": 0.4}),
            CLAUDE_CODE_SESSION_ID="",
        )
        elapsed = time.monotonic() - started
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertLess(elapsed, 5.0, f"Rex codex queue did not time out promptly ({elapsed:.2f}s)")
        evs = self.events("lane-rcq")
        self.assertTrue(any(row["ev"] == "ended" and row.get("reason") == "not_delivered" for row in evs), evs)
        self.assertNotIn("delivered", self.sent("lane-rcq"))
        self.assertIn("notice: Lane lane-rcq needs its coordinator", res.stderr)
        self.assertFalse((self.lanes / "notices.jsonl").exists())  # no terminal: stderr and the log only
        # The wait's log says nobody got the notice, not that it fell back to one.
        log = (self.lanes / "lane-rcq/.meta/log").read_text()
        self.assertIn("Rex notification not shown: no Rex terminal took it (stderr only)", log)
        self.assertNotIn("fell back to a Rex notification", log)

    def test_rex_stream_sigterm_during_spawn_leaves_zero_orphans(self) -> None:
        # Minimal fake rex WITHOUT hygiene_guard() so it will stay alive forever unless killed by SIGTERM!
        pid_file = self.tmp / "bare-events.pid"
        bare_rex = self.tmp / "bare-rex"
        bare_rex.write_text(
            "#!/usr/bin/env python3\n"
            "import os, sys, time\n"
            "if 'events' in sys.argv:\n"
            f"    open({str(pid_file)!r}, 'w').write(str(os.getpid()))\n"
            "    while True:\n"
            "        time.sleep(10)\n"
        )
        bare_rex.chmod(0o755)
        driver = (
            "import contextlib, os, signal, subprocess, sys, time\n"
            "from pathlib import Path\n"
            f"sys.path.insert(0, {str(ROOT / 'tools/mux/lib')!r})\n"
            f"pid_file = Path({str(pid_file)!r})\n"
            "from mux_lane import backend_rex\n"
            "from mux_lane.ctx import CURRENT\n"
            "def stopped(signum, _frame):\n"
            "    for call in list(CURRENT):\n"
            "        with contextlib.suppress(OSError):\n"
            "            call.terminate()\n"
            "    os._exit(0)\n"
            "signal.signal(signal.SIGTERM, stopped)\n"
            "real_popen = subprocess.Popen\n"
            "def popen_then_sigterm(*args, **kwargs):\n"
            "    proc = real_popen(*args, **kwargs)\n"
            "    deadline = time.monotonic() + 5.0\n"
            "    while not pid_file.exists() and time.monotonic() < deadline:\n"
            "        time.sleep(0.02)\n"
            "    os.kill(os.getpid(), signal.SIGTERM)\n"
            "    return proc\n"
            "subprocess.Popen = popen_then_sigterm\n"
            "backend_rex.RexStream(['block:01'])\n"
        )
        res = subprocess.run([sys.executable, "-B", "-c", driver],
                             env={**self.env(), "LANE_REX": str(bare_rex)},
                             capture_output=True, text=True, timeout=15)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertTrue(self.wait_until(lambda: pid_file.exists(), timeout=5.0), "bare rex events did not write pid")
        events_pid = int(pid_file.read_text().strip())

        def dead() -> bool:
            try:
                os.kill(events_pid, 0)
                return False
            except ProcessLookupError:
                return True

        try:
            self.assertTrue(self.wait_until(dead, timeout=5.0),
                            f"RexStream left orphan rex events pid {events_pid} after SIGTERM during spawn")
        finally:
            hygiene.kill(events_pid)

    def test_rex_sigterm_storm_20_iterations_zero_orphans_and_no_lost_delivered(self) -> None:
        self.start("lane-storm")
        rpath = self.tmp / "storm-result.md"
        printed_count = 0
        for idx in range(20):
            sent_time = time.time() - 1.0
            (self.lanes / "lane-storm.sent").write_text(json.dumps({
                "v": 2, "time": sent_time, "send": idx + 1, "file": str(rpath),
                "checkpoints": {"lane": "lane-storm", "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            }))
            rpath.write_text(f"iteration {idx}\nRESULT: done\n")
            proc = subprocess.Popen(
                [sys.executable, str(LANE), "wait", "lane-storm", "--foreground", "--until-file", str(rpath)],
                env=self.env(LANE_FLUSH_TIMEOUT_S="2"),
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            # Jitter SIGTERM across startup, RexStream spawn, event stream, and delivery window.
            delay = (idx % 10) * 0.04
            if delay:
                time.sleep(delay)
            with contextlib.suppress(ProcessLookupError):
                os.kill(proc.pid, signal.SIGTERM)
            assert proc.stdout is not None and proc.stderr is not None
            out = proc.stdout.read()
            proc.stderr.read()
            proc.wait(timeout=15)
            proc.stdout.close()
            proc.stderr.close()
            if "RESULT: done" in out:
                printed_count += 1
                self.assertTrue(
                    self.wait_until(lambda: bool(self.sent("lane-storm").get("delivered")) and not self.claims_flushes(),
                                    timeout=10.0),
                    f"iteration {idx}: printed RESULT: done but lost delivered entry",
                )
                evs = [row for row in self.events("lane-storm") if row.get("pid") == proc.pid]
                self.assertFalse(any(row["ev"] == "ended" and row.get("reason") == "stopped" for row in evs),
                                 f"iteration {idx}: ended stopped after delivery: {evs}")
        # Verify 0 orphan `rex events` processes left after the 20-iteration SIGTERM storm.
        def no_rex_events() -> bool:
            return not any("events --all --json" in cmd for cmd in hygiene.carrying(str(self.tmp)).values())
        self.assertTrue(self.wait_until(no_rex_events, timeout=5.0),
                        f"orphan rex events left after storm: {hygiene.carrying(str(self.tmp))}")


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
