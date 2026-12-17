#!/usr/bin/env python3
"""`lane` on Rex under a held state lock: the bounded lock, outcomes printed before their records, and signal safety."""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import signal
import subprocess
import sys
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import assign, usage_rows  # noqa: E402
from test_lane_rex import LANE, LaneRexTestCase, ROOT  # noqa: E402


class RexBoundedLockAndSignalTests(LaneRexTestCase):
    """Bounded state lock, outcomes printed before their records under a held lock, signal masking,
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
        """The lane's assignment record, {} without one (#234 B5: was its send marker)."""
        path = self.lanes / lane / ".meta" / "assignment.json"
        return json.loads(path.read_text()) if path.exists() else {}

    def deliveries(self, lane: str) -> list[dict]:
        """The usage log's delivery rows of the lane (#234 B5: were its .events result rows)."""
        return [row for row in usage_rows(self.lanes, lane) if row["ev"] == "deliver"]

    def assigned(self, name: str, rpath: Path, sent_time: float, send_id: str | None = None) -> None:
        """A started lane given a task (its assignment record) whose result file is `rpath`."""
        rec = self.record(name)
        rec["result_file"] = str(rpath)
        (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(rec))
        assign(self.lanes, name, sent=sent_time, result_file=rpath, send_id=send_id,
               checkpoints={"lane": name, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0})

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
            self.assertEqual(self.sent("lane-rb"), {})
        finally:
            self.release_holder(holder)

    def test_rex_thirty_second_lock_holder_send_wait_watch_exit_promptly_and_the_next_wait_gives_it_again(self) -> None:
        """Re-pinned from the flusher (#234 B5): under a 30 s lock holder a wait, a send and a watch print their outcome
        and exit within the bounded lock wait; the record they could not write keeps the result undelivered, so the
        next wait gives it again once the lock is free (nothing lost, nothing written twice)."""
        bounded = {**constants({"mux_lane.config.LOCK_TIMEOUT_S": 0.5})}
        # 1) `wait` under a held lock
        self.start("lane-rw")
        result_w = self.tmp / "rex-wait.md"
        sent_time = time.time() - 5.0
        self.assigned("lane-rw", result_w, sent_time)
        holder = self.start_lock_holder(30.0)
        result_w.write_text("RESULT: done\n")
        started = time.monotonic()
        self.name_result("lane-rw", result_w)
        waited = self.lane("wait", "lane-rw", "--foreground", **bounded)
        elapsed = time.monotonic() - started
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        self.assertIn("RESULT: done", waited.stdout)
        self.assertLessEqual(elapsed, 12.0, f"Rex wait took {elapsed:.2f}s (> 12s)")
        self.assertIsNone(holder.poll())
        self.release_holder(holder)
        self.assertIsNone(self.sent("lane-rw")["delivered"], "the busy lock kept the record unwritten")
        again = self.lane("wait", "lane-rw", "--foreground", "--timeout-min", "0.2")
        self.assertIn("RESULT: done", again.stdout, again.stdout + again.stderr)
        self.assertEqual(self.sent("lane-rw")["delivered"], hashlib.sha256(result_w.read_bytes()).hexdigest())
        self.assertEqual(len(self.deliveries("lane-rw")), 1)

        # 2) `send` where the 30 s lock holder starts before the result is written
        self.start("lane-rs")
        result_s = self.tmp / "rex-send.md"
        self.name_result("lane-rs", result_s)
        proc_s = subprocess.Popen(
            [sys.executable, str(LANE), "send", "lane-rs", f"work:0.3:{result_s}:RESULT: done",
             "--foreground", "--timeout-min", "1"],
            env=self.env(**bounded), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        # The caller's wait marker beside the lane's assignment record (wait-<caller>.pid: #234 B4).
        self.assertTrue(self.wait_until(lambda: any((self.lanes / "lane-rs" / ".meta").glob("wait-*.pid"))),
                        "Rex send did not arm")
        holder_s = self.start_lock_holder(30.0)
        started_s = time.monotonic()
        out_s, err_s = proc_s.communicate(timeout=15)
        elapsed_s = time.monotonic() - started_s
        self.assertEqual(proc_s.returncode, 0, out_s + err_s)
        self.assertIn("RESULT: done", out_s)
        self.assertLessEqual(elapsed_s, 12.0)
        self.assertIsNone(holder_s.poll())
        self.release_holder(holder_s)
        self.assertEqual([row["outcome"] for row in usage_rows(self.lanes, "lane-rs") if row["ev"] == "send"],
                         ["working"])  # its submission, written before the lock holder
        self.assertEqual(self.deliveries("lane-rs"), [])
        again_s = self.lane("wait", "lane-rs", "--foreground", "--timeout-min", "0.2")
        self.assertIn("RESULT: done", again_s.stdout, again_s.stdout + again_s.stderr)
        self.assertEqual(len(self.deliveries("lane-rs")), 1)

        # 3) `watch` on 2 Rex lanes with a 30 s lock holder started before the results
        for name in ("lane-ra", "lane-rb2"):
            self.start(name)
            rpath = self.tmp / f"{name}.md"
            self.assigned(name, rpath, sent_time)
            rpath.write_text("RESULT: done\n")
        holder_m = self.start_lock_holder(30.0)
        started_m = time.monotonic()
        watched = self.lane("watch", "lane-ra", "lane-rb2", "--foreground", **bounded)
        elapsed_m = time.monotonic() - started_m
        self.assertEqual(watched.returncode, 0, watched.stdout + watched.stderr)
        self.assertIn("lane-ra", watched.stdout)
        self.assertIn("lane-rb2", watched.stdout)
        self.assertLessEqual(elapsed_m, 12.0)
        self.assertIsNone(holder_m.poll())
        self.release_holder(holder_m)
        again_m = self.lane("watch", "lane-ra", "lane-rb2", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(again_m.stdout.count("ends with 'RESULT: done'"), 2, again_m.stdout + again_m.stderr)
        for name in ("lane-ra", "lane-rb2"):
            self.assertTrue(self.sent(name)["delivered"], name)
            self.assertEqual(len(self.deliveries(name)), 1, name)

    def test_rex_watch_on_three_lanes_writes_each_record_once(self) -> None:
        """Re-pinned from the ledger's one flush per watch (#234 B5): a watch on three lanes that all finished writes
        each lane's record once (one locked write each, no repeat) and one delivery row each."""
        lanes = ("lane-r1", "lane-r2", "lane-r3")
        sent_time = time.time() - 5.0
        for name in lanes:
            self.start(name)
            rpath = self.tmp / f"{name}.md"
            self.assigned(name, rpath, sent_time)
            rpath.write_text("RESULT: done\n")
        trace = self.tmp / "rex-watch-trace.jsonl"
        res = self.lane("watch", *lanes, "--foreground", **constants({"mux_lane.state.LOCK_TRACE": str(trace)}))
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        rows = [json.loads(line) for line in trace.read_text().splitlines()]
        writes = [row for row in rows if row["where"].startswith("assignments.deliver")]
        self.assertEqual(len(writes), len(lanes), rows)
        for name in lanes:
            self.assertTrue(self.sent(name).get("delivered"), name)
            self.assertEqual([row["outcome"] for row in self.deliveries(name)], ["result"])

    def test_rex_sigterm_mid_flush_wait_and_watch_preserves_delivered_and_no_ended_stopped(self) -> None:
        sent_time = time.time() - 5.0
        for mode in ("wait", "watch"):
            with self.subTest(mode=mode):
                name = f"lane-sig-{mode}"
                self.start(name)
                rpath = self.tmp / f"{name}.md"
                self.assigned(name, rpath, sent_time)
                rpath.write_text("RESULT: done\n")
                # Hold lock so the process blocks writing its record right after printing; send SIGTERM as soon as
                # stdout arrives.
                holder = self.start_lock_holder(30.0)
                self.name_result(name, rpath)
                cmd = ([sys.executable, str(LANE), "wait", name, "--foreground"]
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
                                f"{mode}: delivered missing after a SIGTERM while writing it")
                self.assertEqual([row["outcome"] for row in self.deliveries(name)], ["result"])
                self.assertNotIn("stopped", (self.lanes / f"{name}/.meta/log").read_text().splitlines()[-1])

    def test_rex_codex_queue_timeout_records_not_delivered_and_falls_back_to_a_notice(self) -> None:
        self.start("lane-rcq")
        rpath = self.tmp / "rex-cq.md"
        self.assigned("lane-rcq", rpath, time.time() - 5.0)
        rpath.write_text("RESULT: done\n")
        slow_bin = self.tmp / "slow-codex-bin"
        slow_bin.mkdir()
        (slow_bin / "codex").write_text("#!/bin/sh\nsleep 10\n")
        (slow_bin / "codex").chmod(0o755)
        started = time.monotonic()
        self.name_result("lane-rcq", rpath)
        res = self.lane(
            "wait", "lane-rcq", "--thread", "thread-rex", "--no-detach",
            PATH=system_path(slow_bin, self.bin),
            **constants({"mux_lane.config.CODEX_QUEUE_TIMEOUT_S": 0.4}),
            CLAUDE_CODE_SESSION_ID="",
        )
        elapsed = time.monotonic() - started
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertLess(elapsed, 5.0, f"Rex codex queue did not time out promptly ({elapsed:.2f}s)")
        self.assertIsNone(self.sent("lane-rcq")["delivered"])  # not delivered: nothing written
        self.assertEqual(self.deliveries("lane-rcq"), [])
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
            self.assigned("lane-storm", rpath, time.time() - 1.0, send_id=f"send-{idx}")
            rpath.write_text(f"iteration {idx}\nRESULT: done\n")
            self.name_result("lane-storm", rpath)
            proc = subprocess.Popen(
                [sys.executable, str(LANE), "wait", "lane-storm", "--foreground"],
                env=self.env(),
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
                    self.wait_until(lambda: bool(self.sent("lane-storm").get("delivered")), timeout=10.0),
                    f"iteration {idx}: printed RESULT: done but lost delivered entry",
                )
                self.assertIn(f"send-{idx}", [row.get("send_id") for row in self.deliveries("lane-storm")], idx)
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
