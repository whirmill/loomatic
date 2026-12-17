#!/usr/bin/env python3
"""lane watch and wait delivery: precedence, replacement, the delivered result and stop order."""
from __future__ import annotations

import hashlib
import json
import os
import signal
import subprocess
import sys
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import temporary_directory  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import (  # noqa: E402
    ROOT, TOOL, assign, assignment, lane_module, no_auto_prune, path_without_ff, usage_rows, watch_marker,
)


class WatchDeliveryCorrectnessTests(unittest.TestCase):
    """Delivered.state & judge() precedence, 3-site delivery order, watch replacement,
    remote forwarding and slow remote("seen") non-blocking flush (Herdr backend)."""

    FAKE_STATE_HERDR = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

args = [a for a in sys.argv[1:] if a != "--json"]
state_dir = Path(os.environ["FAKE_STATE_DIR"])
if args[:2] == ["agent", "get"]:
    lane = args[2]
    st_file = state_dir / f"state-{lane}"
    status = st_file.read_text().strip() if st_file.exists() else "idle"
    print(json.dumps({"result": {"agent": {"name": lane, "pane_id": f"w1:p-{lane}", "agent_status": status}}}))
elif args[:2] == ["agent", "wait"]:
    lane = args[2]
    st_file = state_dir / f"state-{lane}"
    status = st_file.read_text().strip() if st_file.exists() else "idle"
    if "--until" in args and args[args.index("--until") + 1] == "blocked" and args.count("--until") == 1:
        print(json.dumps({"error": {"code": "timeout", "message": "timed out"}}), file=sys.stderr)
        sys.exit(1)
    if "--until" in args and args[args.index("--until") + 1] == "working":
        print(json.dumps({"error": {"code": "timeout", "message": "timed out"}}), file=sys.stderr)
        sys.exit(1)
    print(json.dumps({"result": {"agent": {"name": lane, "pane_id": f"w1:p-{lane}", "agent_status": status}}}))
elif args[:2] == ["agent", "read"]:
    print("● ready")
elif args[:2] == ["pane", "list"]:
    print(json.dumps({"result": {"panes": []}}))
else:
    print(json.dumps({"result": {}}))
'''

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.base = Path(self.tmp.name).resolve()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        (bin_dir / "herdr").write_text(self.FAKE_STATE_HERDR)
        (bin_dir / "herdr").chmod(0o755)
        self.state = self.base / "state"
        self.dir = self.state / "lane"
        self.dir.mkdir(parents=True)
        self.fake_states = self.base / "fake-states"
        self.fake_states.mkdir()
        self.env = {**os.environ, "PATH": path_without_ff(bin_dir), "XDG_STATE_HOME": str(self.state),
                    "FAKE_STATE_DIR": str(self.fake_states),
                    "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
                    **constants({"mux_lane.config.WATCH_POLL_S": 0.1}), "LANE_IDLE_GRACE_S": "600",
                    "HERDR_PANE_ID": "w1:p7"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE"):
            self.env.pop(key, None)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def set_state(self, lane: str, state: str) -> None:
        (self.fake_states / f"state-{lane}").write_text(state)

    def make_lane(self, lane: str, result_file: Path | None = None, *, state: str = "working",
                  sent_extra: dict | None = None) -> Path | None:
        self.set_state(lane, state)
        record = {"pane_id": f"w1:p-{lane}", "kind": "claude", "cwd": str(self.base), "coordinator": "w1:p7"}
        if result_file is not None:
            record["result_file"] = str(result_file)
        (self.dir / f"{lane}/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / f"{lane}/.meta/lane.json").write_text(json.dumps(record))
        # Sent 5 s ago: its assignment record (#234 B5; was the send marker).
        assign(self.dir, lane, sent=time.time() - 5.0, result_file=result_file, **(sent_extra or {}))
        return result_file

    def cursor(self, lane: str, who: str = "w1:p7") -> dict:
        """`who`'s cursor of the lane (what it was given of its send), {} without one."""
        path = self.dir / lane / ".meta" / f"cursor-{who}"
        return json.loads(path.read_text()) if path.exists() else {}

    def read_result(self, lane: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), "result", lane], env=self.env, capture_output=True,
                              text=True, timeout=20)

    def wait_until(self, predicate, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.03)
        return predicate()

    def test_judge_and_tracker_delivered_state_precedence(self) -> None:
        engine = lane_module("engine", LANE_IDLE_GRACE_S="300")
        Look = engine.Look
        # Legacy .sent (no delivered.state) counts as already settled.
        self.assertFalse(engine.result_unsettled_of({}))
        self.assertFalse(engine.result_unsettled_of({"delivered": {"line": "RESULT: done"}}))
        self.assertFalse(engine.result_unsettled_of({"delivered": {"line": "RESULT: done", "state": "idle"}}))
        self.assertFalse(engine.result_unsettled_of({"delivered": {"line": "RESULT: done", "state": "done"}}))
        self.assertTrue(engine.result_unsettled_of({"delivered": {"line": "RESULT: done", "state": "working"}}))
        # judge() precedence for delivered + result_unsettled:
        v_working = engine.judge(Look("working", has_file=True, result="RESULT: done", delivered=True,
                                      result_unsettled=True))
        self.assertEqual((v_working.kind, v_working.ends), ("working", False))
        v_settled = engine.judge(Look("idle", has_file=True, result="RESULT: done", delivered=True,
                                      result_unsettled=True))
        self.assertEqual((v_settled.kind, v_settled.ends), ("settled", True))
        v_again = engine.judge(Look("idle", has_file=True, result="RESULT: done", delivered=True,
                                    result_unsettled=True, reported=frozenset({"settled"})))
        self.assertEqual((v_again.kind, v_again.ends), ("settled", False))
        v_idle_told = engine.judge(Look("idle", has_file=True, result="RESULT: done", delivered=True,
                                        result_unsettled=False))
        self.assertEqual((v_idle_told.kind, v_idle_told.ends), ("result", False))
        v_new_sha = engine.judge(Look("idle", has_file=True, result="RESULT: done v2", delivered=False,
                                      result_unsettled=True, reported=frozenset({"settled"})))
        self.assertEqual((v_new_sha.kind, v_new_sha.ends), ("result", True))

    def test_live_gap_replay_and_rearm_matrix(self) -> None:
        # 1) Result told while working -> re-armed watch -> lane settles -> exactly one "settled"
        r1 = self.base / "r1.md"
        self.make_lane("lane-gap", r1, state="working")
        r1.write_text("draft\nRESULT: done\n")
        first = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.1"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertIn("ends with 'RESULT: done' (lane working)", first.stdout)
        self.assertEqual(self.cursor("lane-gap").get("state"), "working")
        self.assertEqual(assignment(self.dir, "lane-gap")["delivered"], hashlib.sha256(r1.read_bytes()).hexdigest())
        self.assertEqual(self.read_result("lane-gap").returncode, 0)
        # Re-arm while still working, then transition to idle -> exactly one "settled"
        second = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.2"],
                                  env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertTrue(self.wait_until(lambda: watch_marker(self.dir, "lane-gap").exists()))
        time.sleep(0.15)
        self.assertIsNone(second.poll(), "watch should stay silent while lane-gap is still working")
        self.set_state("lane-gap", "idle")
        out2, err2 = second.communicate(timeout=20)
        self.assertEqual(second.returncode, 0, err2)
        self.assertIn("Herdr lane lane-gap settled: idle", out2)
        self.assertIn("settled", self.cursor("lane-gap").get("reported", []))
        # 2) Re-arm after "settled" was told: the result and the settle given already are no news (silent)
        third = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.01"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(third.returncode, 0, third.stderr)
        self.assertIn("no event from lane-gap", third.stdout)
        # 3) New result SHA arrives -> reported normally
        r1.write_text("revised\nRESULT: done v2\n")
        fourth = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.1"],
                                env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(fourth.returncode, 0, fourth.stderr)
        self.assertIn("ends with 'RESULT: done v2' (lane idle)", fourth.stdout)
        self.assertEqual(self.cursor("lane-gap")["state"], "idle")
        # 4) Result told while idle -> re-arm -> silent (given already), whether read or not
        fifth = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.01"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(fifth.returncode, 0, fifth.stderr)
        self.assertIn("no event from lane-gap", fifth.stdout)
        self.assertEqual(self.read_result("lane-gap").returncode, 0)
        sixth = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.01"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(sixth.returncode, 0, sixth.stderr)
        self.assertIn("no event from lane-gap", sixth.stdout)
        # 5) Result told while working, lane already settled BEFORE re-arm -> "settled" at once
        r2 = self.base / "r2.md"
        self.make_lane("lane-now", r2, state="working")
        r2.write_text("RESULT: done\n")
        told = subprocess.run([sys.executable, str(TOOL), "watch", "lane-now", "--foreground", "--timeout-min", "0.1"],
                              env=self.env, capture_output=True, text=True, timeout=20)
        self.assertIn("ends with 'RESULT: done' (lane working)", told.stdout)
        self.assertEqual(self.read_result("lane-now").returncode, 0)
        self.set_state("lane-now", "done")
        started = time.monotonic()
        at_once = subprocess.run([sys.executable, str(TOOL), "watch", "lane-now", "--foreground", "--timeout-min", "0.2"],
                                 env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(at_once.returncode, 0, at_once.stderr)
        self.assertLess(time.monotonic() - started, 3.0)
        self.assertIn("Herdr lane lane-now settled: done", at_once.stdout)

    def test_a_watch_as_a_named_caller_is_replaced_by_its_own_and_kept_beside_anothers(self) -> None:
        """`lane watch --as NAME` outside a terminal owns its watch as that caller (#234 B4 review): its own covering
        watch replaces it (exit 5); another caller's watch on the same lane keeps a marker of its own, so the lane
        still shows a wait armed once the first one ended."""
        self.make_lane("lane-n", self.base / "rn.md", state="working")
        env = {key: value for key, value in self.env.items() if key != "HERDR_PANE_ID"}
        log = self.dir / "lane-n/.meta/log"

        def armed(count: int) -> bool:
            return log.exists() and log.read_text().count("watch armed lanes=lane-n") >= count

        def watch(name: str, minutes: str = "1") -> subprocess.Popen[str]:
            return subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-n", "--foreground", "--timeout-min",
                                     minutes, "--as", name], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                    text=True, start_new_session=True)
        first = watch("alice")
        self.addCleanup(hygiene.end_group, first)
        self.assertTrue(self.wait_until(lambda: armed(1)))
        other = watch("bob")
        self.addCleanup(hygiene.end_group, other)
        self.assertTrue(self.wait_until(lambda: armed(2)))
        self.assertIsNone(first.poll(), "another caller's watch never replaces it")
        again = watch("alice", "0.05")
        self.addCleanup(hygiene.end_group, again)
        self.assertTrue(self.wait_until(lambda: first.poll() is not None, 15), "its own covering watch never replaced it")
        out, err = first.communicate(timeout=5)
        self.assertEqual(first.returncode, 5, out + err)  # REPLACED_EXIT: its own caller's covering watch
        out, err = again.communicate(timeout=30)
        self.assertEqual(again.returncode, 0, out + err)
        status = subprocess.run([sys.executable, str(TOOL), "status", "--json"], env=env, capture_output=True,
                                text=True, timeout=20)
        self.assertIsNone(other.poll(), "bob's watch still runs")
        rows = {row["lane"]: row for row in json.loads(status.stdout)}
        self.assertTrue(rows["lane-n"]["wait_armed"], rows["lane-n"])
        other.terminate()
        other.communicate(timeout=10)

    def test_watch_replacement_superset_partial_overlap_foreign_and_staged_result(self) -> None:
        r_a, r_b, r_c = self.base / "ra.md", self.base / "rb.md", self.base / "rc.md"
        self.make_lane("lane-a", r_a, state="working")
        self.make_lane("lane-b", r_b, state="working")
        self.make_lane("lane-c", r_c, state="working")
        # Start watch 1 on lane-a
        w1 = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "--foreground", "--timeout-min", "1"],
                              env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertTrue(self.wait_until(lambda: watch_marker(self.dir, "lane-a").exists()))
        rec1 = json.loads(watch_marker(self.dir, "lane-a").read_text())
        self.assertEqual((rec1["pid"], rec1["lanes"], rec1["by"]), (w1.pid, ["lane-a"], "w1:p7"))
        # Superset re-arm by same coordinator on lane-a + lane-b -> replaces w1 cleanly, 1 stream left
        w2 = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "lane-b", "--foreground",
                               "--timeout-min", "1"], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True)
        out1, err1 = w1.communicate(timeout=15)
        self.assertEqual(w1.returncode, 5, out1 + err1)  # REPLACED_EXIT
        self.assertIn("not a lane result", out1.lower())
        # w2 writes one record per lane, lane-b's after lane-a's: wait for both.
        self.assertTrue(self.wait_until(lambda: all(watch_marker(self.dir, lane).exists()
                                                    and json.loads(watch_marker(self.dir, lane).read_text())["pid"] == w2.pid
                                                    for lane in ("lane-a", "lane-b"))))
        rec2 = json.loads(watch_marker(self.dir, "lane-b").read_text())
        self.assertEqual((rec2["pid"], rec2["lanes"], rec2["by"]), (w2.pid, ["lane-a", "lane-b"], "w1:p7"))
        self.assertIsNone(w2.poll())
        # Partial overlap by same coordinator (lane-b + lane-c) -> refused (exit 1) with union command
        partial = subprocess.run([sys.executable, str(TOOL), "watch", "lane-b", "lane-c", "--foreground",
                                  "--timeout-min", "0.1"], env=self.env, capture_output=True, text=True, timeout=15)
        self.assertEqual(partial.returncode, 1, partial.stdout + partial.stderr)
        self.assertIn("not a lane result", partial.stderr.lower())
        self.assertIn("lane watch lane-a lane-b lane-c", partial.stderr)
        self.assertIsNone(w2.poll(), "partial overlap must not stop the existing watch")
        # Two different coordinators -> no replacement and no refusal
        w_other = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.02"],
                                   env={**self.env, "HERDR_PANE_ID": "w2:p99"},
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        out_other, err_other = w_other.communicate(timeout=15)
        self.assertEqual(w_other.returncode, 0, out_other + err_other)
        self.assertIsNone(w2.poll(), "foreign coordinator must never replace w2")
        self.assertEqual(json.loads(watch_marker(self.dir, "lane-a").read_text())["pid"], w2.pid)
        # Clean up w2
        w2.terminate()
        w2.communicate(timeout=10)
        # Replaced watch with a staged result -> new watch reports it once; old watch exits 5 with "not a lane result"
        r_s = self.base / "rs.md"
        self.make_lane("lane-s", r_s, state="idle")
        r_s.write_text("RESULT: done\n")
        staged_ready = self.base / "staged.flag"
        # Run a real watch process that pauses right after Watch.run() stages the result (before print/DELIVERING).
        # Name the wrapper `lane` and pass `watch lane-s` in argv so ps/waits_on recognizes it as a live watch.
        pause_bin = self.base / "lane"
        pause_bin.write_text(
            f"#!{sys.executable}\n"
            f"import pathlib, sys, time\n"
            f"sys.path.insert(0, {str(ROOT / 'tools/mux/lib')!r}); sys.dont_write_bytecode = True\n"
            f"from mux_lane import cli, watching\n"
            f"real_watch = watching.watch\n"
            f"def paused_watch(lanes, mins):\n"
            f"    res = real_watch(lanes, mins)\n"
            f"    pathlib.Path({str(staged_ready)!r}).write_text('staged')\n"
            f"    time.sleep(30)\n"
            f"    return res\n"
            f"watching.watch = paused_watch\n"
            f"sys.exit(cli.main())\n"
        )
        pause_bin.chmod(0o755)
        old_staged = subprocess.Popen(
            [str(pause_bin), "watch", "lane-s", "--foreground", "--timeout-min", "0.5"],
            env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        def cleanup_staged() -> None:
            if old_staged.poll() is None:
                old_staged.kill()
                old_staged.wait()
        self.addCleanup(cleanup_staged)
        self.assertTrue(self.wait_until(staged_ready.exists, timeout=10.0), "old watch never staged result")
        # Superset replacement arrives while old watch has the staged result in ctx.DELIVERY!
        new_watch = subprocess.run([sys.executable, str(TOOL), "watch", "lane-s", "lane-c", "--foreground",
                                    "--timeout-min", "0.2"], env=self.env, capture_output=True, text=True, timeout=20)
        old_out, old_err = old_staged.communicate(timeout=15)
        self.assertEqual(old_staged.returncode, 5, old_out + old_err)
        self.assertIn("not a lane result", old_out.lower())
        self.assertNotIn("ends with 'RESULT: done'", old_out)
        self.assertEqual(new_watch.returncode, 0, new_watch.stderr)
        self.assertEqual(new_watch.stdout.count("ends with 'RESULT: done'"), 1, new_watch.stdout)
        # The replaced watch wrote nothing it never printed: one delivery, the new watch's.
        delivered = [row for row in usage_rows(self.dir, "lane-s") if row["ev"] == "deliver"]
        self.assertEqual([(row["outcome"], row["caller"]) for row in delivered], [("result", "w1:p7")])
        self.assertEqual(assignment(self.dir, "lane-s")["delivered"], hashlib.sha256(r_s.read_bytes()).hexdigest())

    def test_delivery_order_spies_both_sites(self) -> None:
        """Re-pinned from the ledger's print -> mark_seen -> flush (#234 B5): at both sites (watching.py, sending.py)
        the outcome is printed first, then its record and cursor are written (delivery.commit(True)), so a delivered
        result is on disk only once its caller had it."""
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"}):
            cli = lane_module("cli")
            sending = sys.modules["mux_lane.sending"]
            watching = sys.modules["mux_lane.watching"]
            waiting = sys.modules["mux_lane.waiting"]
            delivery = sys.modules["mux_lane.delivery"]

            def spied(lane: str, rpath: Path, order: list[str]):
                real_commit = delivery.commit

                def spy_print(*a, **kw):
                    order.append("print")
                    self.assertNotIn("delivered", {k for k, v in assignment(self.dir, lane).items() if v})

                def spy_commit(delivered, **kw):
                    order.append(f"commit:{delivered}")
                    return real_commit(delivered, **kw)
                return spy_print, spy_commit

            # Site 1 (watching.py)
            lane = "lane-wl"
            rpath = self.base / f"{lane}.md"
            self.make_lane(lane, rpath, state="idle")
            rpath.write_text("RESULT: done\n")
            order: list[str] = []
            spy_print, spy_commit = spied(lane, rpath, order)
            parser = cli.build_parser()
            args = parser.parse_args(["watch", lane, "--foreground", "--timeout-min", "0.1"])
            with unittest.mock.patch.object(watching, "print", side_effect=spy_print, create=True), \
                    unittest.mock.patch.object(delivery, "commit", side_effect=spy_commit), \
                    unittest.mock.patch.object(watching, "own_group"):
                self.assertEqual(watching.watch_main(args, parser), 0)
            self.assertEqual(order, ["print", "commit:True"])
            self.assertEqual(assignment(self.dir, lane)["delivered"], hashlib.sha256(rpath.read_bytes()).hexdigest())

            # Site 2 (waiting.py / sending.py)
            lane = "lane-tl"
            rpath = self.base / f"{lane}.md"
            self.make_lane(lane, rpath, state="idle")
            rpath.write_text("RESULT: done\n")
            order = []
            spy_print, spy_commit = spied(lane, rpath, order)
            args = parser.parse_args(["wait", lane, "--foreground", "--until-file", str(rpath), "--timeout-min", "0.1"])
            with unittest.mock.patch.object(waiting, "wait_state", return_value=("idle", None)), \
                    unittest.mock.patch.object(sending, "print", side_effect=spy_print, create=True), \
                    unittest.mock.patch.object(delivery, "commit", side_effect=spy_commit), \
                    unittest.mock.patch.object(sending, "own_group"):
                self.assertEqual(sending.send_or_wait(args, parser), 0)
            self.assertEqual(order, ["print", "commit:True"])
            self.assertEqual(assignment(self.dir, lane)["delivered"], hashlib.sha256(rpath.read_bytes()).hexdigest())

    def engine(self):
        """The engine loaded in this process, with this test's state directory and caller (undone at cleanup), and
        each call's maps and stop state cleared after it."""
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"})
        patch.start()
        self.addCleanup(patch.stop)
        cli = lane_module("cli")
        ctx = sys.modules["mux_lane.ctx"]
        handlers = {signum: signal.getsignal(signum) for signum in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)}

        def reset() -> None:
            for signum, handler in handlers.items():
                signal.signal(signum, handler)
            ctx.STOPPING = ctx.DELIVERING = False
            ctx.ARCHIVED.clear()
            getattr(ctx, "LIVE", {}).clear()
        self.addCleanup(reset)
        return cli, cli.build_parser(), sys.modules["mux_lane.sending"], sys.modules["mux_lane.watching"]

    def closed_elsewhere(self, lane: str, *, reopen: bool = False) -> Path:
        """Another process's `lane close`: the lane's directory renamed into the archive (this process records nothing
        of it); with `reopen`, a later start's fresh directory of the name. The archive's path."""
        archived = self.dir / ".archive" / f"{lane}-elsewhere"
        archived.parent.mkdir(exist_ok=True)
        os.rename(self.dir / lane, archived)
        if reopen:
            self.make_lane(lane, state="working")
        return archived

    def test_a_watch_never_writes_into_a_lane_another_process_closed_meanwhile(self) -> None:
        """#234 D2 review 2: a lane closed by another process while a watch runs has no late log line of it: its
        directory is never recreated, and a reopened lane's fresh directory gets no line of the earlier watch."""
        _, parser, _, watching = self.engine()
        self.make_lane("lane-a", state="working")
        self.make_lane("lane-b", state="working")
        archives: dict[str, Path] = {}

        def watched(lanes: list[str], minutes: float) -> tuple[str, int]:
            archives["lane-a"] = self.closed_elsewhere("lane-a")
            archives["lane-b"] = self.closed_elsewhere("lane-b", reopen=True)
            return "late watch outcome", 0
        args = parser.parse_args(["watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.1"])
        with unittest.mock.patch.object(watching, "watch", side_effect=watched), \
                unittest.mock.patch.object(watching, "own_group"):
            self.assertEqual(watching.watch_main(args, parser), 0)
        self.assertFalse(os.path.lexists(self.dir / "lane-a"), "a closed lane's directory was recreated")
        reopened = self.dir / "lane-b/.meta/log"
        self.assertNotIn("late watch outcome", reopened.read_text() if reopened.exists() else "")
        for lane, archived in archives.items():  # what it wrote while it was live stays there
            self.assertIn("watch armed lanes=lane-a,lane-b", (archived / ".meta/log").read_text(), lane)

    def test_a_wait_never_writes_into_a_lane_another_process_closed_meanwhile(self) -> None:
        """#234 D2 review 2: the same for `lane wait`: closed by another process meanwhile, its outcome line goes
        nowhere (no recreated directory), and a reopened lane's fresh directory gets none of it."""
        _, parser, sending, _ = self.engine()
        for reopen in (False, True):
            with self.subTest(reopen=reopen):
                lane = f"lane-{'r' if reopen else 'c'}"
                rpath = self.base / f"{lane}.md"
                self.make_lane(lane, rpath, state="working")
                args = parser.parse_args(["wait", lane, "--foreground", "--until-file", str(rpath), "--timeout-min",
                                          "0.1"])
                with unittest.mock.patch.object(sending, "wait_message", side_effect=lambda *a, **kw: (
                        self.closed_elsewhere(lane, reopen=reopen), "late wait outcome")[1]), \
                        unittest.mock.patch.object(sending, "own_group"):
                    self.assertEqual(sending.send_or_wait(args, parser), 0)
                log = self.dir / lane / ".meta/log"
                if reopen:
                    self.assertNotIn("late wait outcome", log.read_text() if log.exists() else "")
                else:
                    self.assertFalse(os.path.lexists(self.dir / lane), "a closed lane's directory was recreated")

    def test_a_wait_after_one_this_process_archived_writes_into_the_lane_reopened_since(self) -> None:
        """#234 D2 review 2: the archive this process moved a lane to is that call's only: a later wait on the lane
        reopened since logs its outcome in the live lane and releases its pid marker there, never in the archive."""
        _, parser, sending, _ = self.engine()
        pruning = sys.modules["mux_lane.pruning"]
        self.make_lane("lane-x", state="working")
        archived = pruning.archive("lane-x", "first")
        self.make_lane("lane-x", state="working")
        rpath = self.base / "lane-x.md"
        args = parser.parse_args(["wait", "lane-x", "--foreground", "--until-file", str(rpath), "--timeout-min", "0.1"])
        with unittest.mock.patch.object(sending, "wait_message", return_value="the reopened lane's outcome"), \
                unittest.mock.patch.object(sending, "own_group"):
            self.assertEqual(sending.send_or_wait(args, parser), 0)
        self.assertIn("the reopened lane's outcome", (self.dir / "lane-x/.meta/log").read_text())
        self.assertNotIn("the reopened lane's outcome", (archived / ".meta/log").read_text()
                         if (archived / ".meta/log").exists() else "")
        self.assertEqual(sorted(path.name for path in (self.dir / "lane-x/.meta").glob("wait-*.pid")), [])

    def test_a_wait_stopped_after_its_close_on_done_archived_the_lane_stops_in_the_archive(self) -> None:
        """#234 D2 review 2: a wait stopped (SIGTERM) once its --close-on-done archived the lane, while close's prune
        still runs, logs the stop and releases its pid marker in the archive: nothing recreates the lane's directory."""
        _, parser, sending, _ = self.engine()
        pruning = sys.modules["mux_lane.pruning"]
        rpath = self.base / "lane-s.md"
        self.make_lane("lane-s", rpath, state="idle")
        archives: list[Path] = []

        def closed_then_stopped(*_args, **_kwargs) -> str:
            archives.append(pruning.archive("lane-s", "stopped"))
            signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)
            return "never reached"
        args = parser.parse_args(["wait", "lane-s", "--foreground", "--until-file", str(rpath), "--timeout-min", "0.1",
                                  "--close-on-done"])
        with unittest.mock.patch.object(sending, "wait_message", side_effect=closed_then_stopped), \
                unittest.mock.patch.object(sending, "own_group"), \
                unittest.mock.patch.object(sending.os, "_exit", side_effect=SystemExit), \
                self.assertRaises(SystemExit):
            sending.send_or_wait(args, parser)
        [archived] = archives
        self.assertFalse(os.path.lexists(self.dir / "lane-s"), "the archived lane's directory was recreated")
        self.assertIn("stopped by SIGTERM", (archived / ".meta/log").read_text())
        self.assertEqual(sorted(path.name for path in (archived / ".meta").glob("wait-*.pid")), [])

    def test_two_lanes_ending_together_are_one_output_with_a_pruned_rearm(self) -> None:
        """Moved from ResultAckTests' incident test (#234 B5; its ack and refusal steps retired): two lanes that
        finish in the same poll are one watch output, each event in its own lane's log, the lane without one naming
        those that ended it; the settled lanes are pruned from the re-arm, and the record of each holds its result as
        delivered."""
        ra, rb = self.base / "a.md", self.base / "b.md"
        self.make_lane("lane-a", ra, state="idle")
        self.make_lane("lane-b", rb, state="idle")
        self.make_lane("lane-c", state="working")  # no result file: it reports by settling
        ra.write_text("findings a\nRESULT: done\n")
        rb.write_text("findings b\nRESULT: done\n")
        both = subprocess.run([sys.executable, str(TOOL), "watch", "lane-a", "lane-b", "lane-c", "--foreground",
                               "--timeout-min", "0.2"], env=self.env, capture_output=True, text=True, timeout=30)
        self.assertEqual(both.returncode, 0, both.stderr)
        self.assertEqual(both.stdout.count("ends with 'RESULT: done'"), 2, both.stdout)
        self.assertIn("Summary (2 events):\n"
                      "  lane-a: result 'RESULT: done' (lane idle): lane result lane-a\n"
                      "  lane-b: result 'RESULT: done' (lane idle): lane result lane-b\n"
                      "Re-arm: lane watch lane-c --timeout-min 0.2", both.stdout)  # settled lanes pruned
        log_a = (self.dir / "lane-a/.meta/log").read_text()
        self.assertIn("watch: Herdr lane lane-a:", log_a)
        self.assertNotIn("watch: Herdr lane lane-b:", log_a)
        self.assertIn("watch: Herdr lane lane-b:", (self.dir / "lane-b/.meta/log").read_text())
        self.assertIn("watch: ended by lane-a, lane-b (no event of its own)", (self.dir / "lane-c/.meta/log").read_text())
        for lane, path in (("lane-a", ra), ("lane-b", rb)):
            self.assertEqual(assignment(self.dir, lane)["delivered"], hashlib.sha256(path.read_bytes()).hexdigest())

    def test_a_result_told_while_working_keeps_its_lane_in_the_rearm(self) -> None:
        """Moved from ResultAckTests (#234 B5; its `Pending unacked:` and refusal steps retired): a result told while
        its lane still works keeps the lane in the re-arm, its settle still due."""
        rw = self.base / "w.md"
        self.make_lane("lane-w", rw, state="working")
        self.make_lane("lane-o", self.base / "o.md", state="working")
        rw.write_text("RESULT: done\n")
        told = subprocess.run([sys.executable, str(TOOL), "watch", "lane-w", "lane-o", "--foreground",
                               "--timeout-min", "0.2"], env=self.env, capture_output=True, text=True, timeout=30)
        self.assertEqual(told.returncode, 0, told.stderr)
        self.assertIn("Summary (1 event):\n  lane-w: result 'RESULT: done' (lane working): lane result lane-w",
                      told.stdout)
        self.assertNotIn("Pending unacked", told.stdout)
        self.assertIn("Re-arm: lane watch lane-w lane-o --timeout-min 0.2", told.stdout)  # its settle is due


class StopOrderTests(unittest.TestCase):
    """How a replacement stops a wait or watch, and what a call that died of a stop signal means to it."""

    def setUp(self) -> None:
        tmp = temporary_directory("hl-")
        self.addCleanup(tmp.cleanup)
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": tmp.name})
        patch.start()
        self.addCleanup(patch.stop)
        self.processes = lane_module("processes")
        self.ctx = sys.modules["mux_lane.ctx"]
        self.sent: list[tuple[str, int, int]] = []

    def signals(self, *, group: int):
        """os.kill/killpg recorded instead of sent; every pid but this process's own is in `group`."""
        own = os.getpgid(0)
        return unittest.mock.patch.multiple(
            self.processes.os, getpgid=lambda pid: own if pid == 0 else group,
            kill=lambda pid, signum: self.sent.append(("kill", pid, signum)),
            killpg=lambda pgid, signum: self.sent.append(("killpg", pgid, signum)))

    def test_a_replacement_signals_the_wait_before_its_group(self) -> None:
        """macOS's killpg reaches the group's members one at a time, newest (the herdr call) first: the wait
        is signalled on its own first, so its stop runs before it can read its call's death as a failure."""
        pid_path = self.processes.state_path("lane-o", ".pid")
        pid_path.parent.mkdir(parents=True)
        with self.signals(group=4242):
            self.assertEqual(self.processes.replace_running(pid_path, (4243, None), "lane wait"), 4243)
        self.assertEqual(self.sent, [("kill", 4243, signal.SIGTERM), ("killpg", 4242, signal.SIGTERM)])
        self.assertEqual(json.loads(pid_path.with_suffix(".replaced").read_text()),
                         {"pid": 4243, "by": "lane wait"})

    def test_a_watch_replacement_signals_the_watch_before_its_group(self) -> None:
        with self.signals(group=4242):
            self.assertEqual(self.processes.replace_watch(4243, ["lane-o"], "lane watch lane-o", wait_s=0), 4243)
        self.assertEqual(self.sent, [("kill", 4243, signal.SIGTERM), ("killpg", 4242, signal.SIGTERM)])
        self.assertEqual(json.loads(self.processes.state_path("lane-o", ".watch.replaced").read_text())["pid"], 4243)

    def test_a_call_stopped_by_a_signal_stops_this_process_only_when_its_marker_names_it(self) -> None:
        marker = self.processes.state_path("lane-o", ".replaced")
        marker.parent.mkdir(parents=True)
        received: list[int] = []
        old = signal.signal(signal.SIGTERM, lambda signum, _frame: received.append(signum))
        self.addCleanup(signal.signal, signal.SIGTERM, old)
        self.ctx.REPLACED_MARKERS = [marker]
        stopped = unittest.mock.Mock(returncode=-signal.SIGTERM)
        for record, expected in ((None, []), ({"pid": os.getpid() + 1}, []), ({"pid": os.getpid()}, [signal.SIGTERM])):
            with self.subTest(record=record):
                received.clear()
                if record is None:
                    marker.unlink(missing_ok=True)
                else:
                    marker.write_text(json.dumps(record))
                self.ctx.stopped_with(stopped)
                self.assertEqual(received, expected)
        received.clear()
        self.ctx.stopped_with(unittest.mock.Mock(returncode=1))  # a plain failure is never a stop
        self.ctx.stopped_with(unittest.mock.Mock(returncode=-signal.SIGKILL))
        self.assertEqual(received, [])


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
