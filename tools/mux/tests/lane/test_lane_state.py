#!/usr/bin/env python3
"""lane's state records: atomic writes, and the state directory's lock (re-entrant, bounded, traced on request).

Moved unchanged in meaning from test_lane_ledger.py when the delivery ledger retired (#234 B5): the lock users there
(the ledger's event appends) are state.update_record here, and a send refused on a busy lock writes no assignment
record and no usage-log row (it wrote no delivery record or event before).
"""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import signal
import stat
import subprocess
import sys
import threading
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import FAKE_CODEX, FAKE_HERDR_CLI, temporary_directory  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import ROOT, TOOL, lane_module, no_auto_prune, path_without_ff  # noqa: E402


class RecordWriteTests(unittest.TestCase):
    """The atomic record write every lane state record goes through."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name) / "lane"
        self.dir.mkdir()
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.tmp.name})
        patch.start()
        self.addCleanup(patch.stop)
        self.state = lane_module("state")

    def test_a_reader_never_sees_a_partial_record(self) -> None:
        record = self.dir / "lane-r/.meta/lane.json"
        record.parent.mkdir(parents=True)
        big = {"pane_id": "w1:p1", "allow": ["merge"], "pad": "x" * 400_000}
        self.state.write_json(record, {**big, "n": 0})
        writer = subprocess.Popen([sys.executable, "-c", (
            "import sys, pathlib; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "from mux_lane.state import write_json\n"
            "path, pad = pathlib.Path(sys.argv[2]), 'x' * 400_000\n"
            "for n in range(1, 300): write_json(path, {'pane_id': 'w1:p1', 'allow': ['merge'], 'pad': pad, 'n': n})\n"),
            str(ROOT / "tools/mux/lib"), str(record)])
        reads = 0
        while writer.poll() is None or reads == 0:
            data = json.loads(record.read_text())  # never empty, never truncated
            self.assertEqual(data["pad"], big["pad"])
            reads += 1
        self.assertEqual(writer.wait(timeout=60), 0)
        self.assertEqual(json.loads(record.read_text())["n"], 299)
        self.assertEqual(sorted(path.name for path in record.parent.iterdir()), ["lane.json"])  # no temporary left

    def test_a_failed_write_keeps_the_old_record_and_no_temporary(self) -> None:
        record = self.dir / "lane-f/.meta/lane.json"
        record.parent.mkdir(parents=True)
        self.state.write_json(record, {"pane_id": "w1:p1", "allow": []})
        self.assertEqual(record.stat().st_mode & 0o777, 0o644)
        with unittest.mock.patch.object(self.state.os, "fsync", side_effect=OSError("disk full")), \
                self.assertRaises(OSError):
            self.state.write_json(record, {"pane_id": "w1:p1", "allow": ["merge"]})
        self.assertEqual(json.loads(record.read_text()), {"pane_id": "w1:p1", "allow": []})
        self.assertEqual([path.name for path in record.parent.iterdir()], ["lane.json"])
        # update_record: a failed replace raises and keeps the old record, with no temporary left.
        with unittest.mock.patch.object(self.state.os, "replace", side_effect=OSError("read-only")), \
                self.assertRaises(OSError):
            self.state.update_record(record, lambda data: data.update(allow=["merge"]))
        self.assertEqual(json.loads(record.read_text())["allow"], [])
        self.assertEqual([path.name for path in record.parent.iterdir()], ["lane.json"])

    def test_update_record_skips_a_record_being_created_or_gone(self) -> None:
        record = self.dir / "lane-e/.meta/lane.json"
        record.parent.mkdir(parents=True)
        record.touch()  # start's O_EXCL placeholder: being created
        self.assertIsNone(self.state.update_record(record, lambda data: data.update(brief="b")))
        self.assertEqual(record.read_text(), "")
        record.unlink()
        self.assertIsNone(self.state.update_record(record, lambda data: data.update(brief="b")))
        self.assertFalse(record.exists())  # not brought back


class LockTests(unittest.TestCase):
    """The state directory's lock, through the record writes that take it."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name) / "lane"
        self.dir.mkdir()
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.tmp.name, "HERDR_PANE_ID": "w1:p1"})
        patch.start()
        self.addCleanup(patch.stop)
        self.state = lane_module("state")
        self.record = self.dir / "lane-l.lane"

    def test_the_lock_is_reentrant_and_still_excludes_other_processes(self) -> None:
        script = ("import pathlib, sys, time; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.state import records_locked, update_record\n"
                  "path = pathlib.Path(sys.argv[2])\n"
                  "with records_locked():\n"
                  "    with records_locked():\n"
                  "        update_record(path, lambda data: data['events'].append('send'))\n"
                  "    print('held', flush=True); time.sleep(1)\n"
                  "    update_record(path, lambda data: data['events'].append('close'))\n")
        self.state.write_json(self.record, {"events": []})
        holder = subprocess.Popen([sys.executable, "-c", script, str(ROOT / "tools/mux/lib"), str(self.record)],
                                  stdout=subprocess.PIPE, text=True, env={**os.environ})
        self.assertEqual(holder.stdout.readline().strip(), "held")
        self.state.update_record(self.record, lambda data: data["events"].append("start"))  # waits for the holder
        self.assertEqual(holder.wait(timeout=30), 0)
        holder.stdout.close()
        self.assertEqual(json.loads(self.record.read_text())["events"], ["send", "close", "start"])

    def test_the_lock_trace_records_waits_and_holds_only_when_asked(self) -> None:
        import fcntl
        trace = Path(self.tmp.name) / "lock trace.jsonl"
        self.state.write_json(self.record, {"events": []})
        self.state.update_record(self.record, lambda data: data["events"].append("start"))  # LOCK_TRACE unset: none
        self.assertFalse(trace.exists())
        # The holder lets go only once this process has asked for the lock (its first flock call), and
        # keeps it 0.3 s more: so this process waits at least that long, however loaded the machine.
        script = ("import sys, time; sys.path.insert(0, sys.argv[3]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.state import records_locked\n"
                  "with records_locked():\n"
                  "    print('held', flush=True); sys.stdin.readline(); time.sleep(0.3)\n")
        env = {**os.environ, **constants({"mux_lane.state.LOCK_TRACE": str(trace)})}
        holder = subprocess.Popen([sys.executable, "-c", script, "send", "a secret prompt", str(ROOT / "tools/mux/lib")],
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=env)
        self.addCleanup(holder.kill)
        self.assertEqual(holder.stdout.readline().strip(), "held")
        flock = fcntl.flock

        def asked(fd: int, operation: int) -> None:
            if not holder.stdin.closed:
                holder.stdin.close()  # the holder's readline returns: it releases 0.3 s later
            flock(fd, operation)

        with unittest.mock.patch.dict(os.environ, constants({"mux_lane.state.LOCK_TRACE": str(trace)})), \
                unittest.mock.patch.object(fcntl, "flock", asked):
            # waits for the holder, then holds the lock itself
            self.state.update_record(self.record, lambda data: data["events"].append("send"))
        self.assertTrue(holder.stdin.closed, "update_record never asked for the lock")
        self.assertEqual(holder.wait(timeout=30), 0)
        holder.stdout.close()
        rows = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertEqual(len(rows), 2, rows)
        held, waited = rows  # in the lock's order: the holder's row is written before it lets go
        self.assertEqual((held["pid"], held["who"]), (holder.pid, "-c send"))
        self.assertGreaterEqual(held["hold_s"], 0.3)
        self.assertEqual(waited["pid"], os.getpid())
        self.assertGreaterEqual(waited["wait_s"], 0.3)
        self.assertTrue(waited["where"].startswith("state.update_record:"), waited["where"])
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

        with unittest.mock.patch.dict(os.environ, constants({"mux_lane.state.LOCK_TRACE": str(trace)})), \
                unittest.mock.patch.object(self.state, "_trace_lock", probe):
            with self.state.records_locked():
                pass
            with self.state.try_locked() as locked:
                self.assertTrue(locked)
        self.assertEqual(held, [True, True])
        self.assertEqual([row["where"].split(":")[0] for row in map(json.loads, trace.read_text().splitlines())],
                         [f"{__name__}.test_a_lock_trace_row_is_written_before_the_lock_is_released"] * 2)

class BoundedLockTests(unittest.TestCase):
    """Bounded records_locked/try_locked, and a send refused on a busy lock (Herdr backend)."""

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
        self.dir = self.state / "lane"
        self.dir.mkdir(parents=True)
        self.env = {**os.environ, "MUX_BACKEND": "herdr", "PATH": path_without_ff(bin_dir), "FAKE_LOG": str(self.calls),
                    "XDG_STATE_HOME": str(self.state), "FAKE_WAIT": "done", "CODEX_HOME": str(self.base / "codex-home"),
                    "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
                    "LANE_AUTO_PRUNE": "0", "HERDR_PANE_ID": "w1:p7"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE"):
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

    def test_records_locked_timeout_try_locked_and_lock_trace(self) -> None:
        state_mod = lane_module("state", XDG_STATE_HOME=str(self.state))
        errors_mod = sys.modules["mux_lane.errors"]
        for documented in (state_mod.records_locked, state_mod.try_locked, state_mod._trace_lock):
            self.assertIn("LOCK_TRACE=<path>", documented.__doc__ or "")  # the test constant, never LANE_LOCK_TRACE
            self.assertNotIn("LANE_LOCK_TRACE", documented.__doc__ or "")
        trace = self.base / "trace.jsonl"
        holder = self.start_lock_holder(30.0)
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), **constants({"mux_lane.state.LOCK_TRACE": str(trace)})}):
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
        (self.dir / "lane-s/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "lane-s/.meta/lane.json").write_text(json.dumps({"pane_id": "w1:p2", "kind": "claude"}))
        holder = self.start_lock_holder(30.0)
        try:
            for extra in (("--foreground",), ("--no-wait",)):
                with self.subTest(extra=extra):
                    started = time.monotonic()
                    res = subprocess.run([sys.executable, str(TOOL), "send", "lane-s", "hello", *extra],
                                         env={**self.env, **constants({"mux_lane.config.LOCK_TIMEOUT_S": 0.3})},
                                         capture_output=True, text=True, timeout=15)
                    self.assertLess(time.monotonic() - started, 5.0)
                    self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
                    self.assertIn("state lock busy: nothing was sent", res.stderr)
                    self.assertIn("not a lane result", res.stderr)
            calls = self.calls.read_text().splitlines() if self.calls.exists() else []
            self.assertFalse(any("agent prompt" in line for line in calls), calls)
            self.assertFalse((self.dir / "lane-s" / ".meta" / "assignment.json").exists())  # no record written
            self.assertFalse((self.dir / "events.jsonl").exists())  # nor any usage-log row
        finally:
            self.release_holder(holder)

    def test_a_stop_signal_after_the_outcome_is_printed_is_a_no_op_and_the_record_is_written(self) -> None:
        """Moved from test_lane_ledger.py's SIGTERM test (#234 B5): a SIGTERM while a wait or watch prints its outcome
        (between) or writes its record (mid, the lock briefly held by another process) neither stops it nor skips the
        write: exit 0, the record's `delivered` is the result's digest, and its log says no stop."""
        for target in ("cli-between", "cli-mid", "watch-between", "watch-mid"):
            with self.subTest(target=target):
                lane = f"lane-{target}"
                rpath = self.base / f"{lane}.md"
                (self.dir / f"{lane}/.meta").mkdir(parents=True, exist_ok=True)
                (self.dir / f"{lane}/.meta/lane.json").write_text(json.dumps({"pane_id": "w1:p2", "kind": "claude",
                                                                   "result_file": str(rpath)}))
                sent = subprocess.run([sys.executable, str(TOOL), "send", lane, "go", "--no-wait", "--until-file",
                                       str(rpath)], env=self.env, capture_output=True, text=True, timeout=30)
                self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
                # The pane identity a start records (B3): a watch finds the record with no provider call.
                keyed = json.loads((self.dir / lane / ".meta" / "assignment.json").read_text())
                start = json.loads((self.dir / f"{lane}/.meta/lane.json").read_text())
                (self.dir / f"{lane}/.meta/lane.json").write_text(json.dumps({**start, "server": keyed["server"],
                                                                    "instance": keyed["instance"]}))
                rpath.write_text("RESULT: done\n")
                cli_mod = lane_module("cli", XDG_STATE_HOME=str(self.state))
                sending = sys.modules["mux_lane.sending"]
                watching = sys.modules["mux_lane.watching"]
                delivery = sys.modules["mux_lane.delivery"]
                parser = cli_mod.build_parser()
                real_commit = delivery.commit

                def print_then_sigterm(*a, **kw):
                    if "RESULT: done" in " ".join(map(str, a)):  # the outcome's print, not an earlier note
                        os.kill(os.getpid(), signal.SIGTERM)

                def commit_with_mid_sigterm(delivered, **kw):
                    holder = self.start_lock_holder(30.0)

                    def fire():
                        time.sleep(0.1)
                        os.kill(os.getpid(), signal.SIGTERM)
                        time.sleep(0.1)
                        self.release_holder(holder)
                    threading.Thread(target=fire, daemon=True).start()
                    return real_commit(delivered, **kw)

                class Stopped(Exception):
                    """A stop the wait ran (its os._exit, which would end this test process silently)."""

                code = None
                with unittest.mock.patch.dict(os.environ, self.env), \
                        unittest.mock.patch("os._exit", side_effect=Stopped):
                    if target.startswith("cli"):
                        args = parser.parse_args(["wait", lane, "--foreground", "--until-file", str(rpath)])
                        main = sending.send_or_wait
                    else:
                        args = parser.parse_args(["watch", lane, "--foreground"])
                        main = watching.watch_main
                    with contextlib.suppress(Stopped):
                        if target.endswith("between"):
                            with unittest.mock.patch("builtins.print", side_effect=print_then_sigterm):
                                code = main(args, parser)
                        else:
                            with unittest.mock.patch("builtins.print"), \
                                 unittest.mock.patch.object(delivery, "commit", side_effect=commit_with_mid_sigterm):
                                code = main(args, parser)
                self.assertEqual(code, 0, f"{target}: a stop signal after the outcome was printed stopped it")
                record = json.loads((self.dir / lane / ".meta" / "assignment.json").read_text())
                self.assertEqual(record.get("delivered"), hashlib.sha256(rpath.read_bytes()).hexdigest(), target)
                self.assertNotIn("stopped by", (self.dir / f"{lane}/.meta/log").read_text(), target)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
