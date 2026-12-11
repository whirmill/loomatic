#!/usr/bin/env python3
"""herdr-lane watch and wait delivery: precedence, replacement, result acknowledgement and stop order."""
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
from test_herdr_lane import ROOT, TOOL, lane_events, lane_module, no_auto_prune, path_without_ff  # noqa: E402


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
        self.dir = self.state / "herdr-lane"
        self.dir.mkdir(parents=True)
        self.fake_states = self.base / "fake-states"
        self.fake_states.mkdir()
        self.env = {**os.environ, "PATH": path_without_ff(bin_dir), "XDG_STATE_HOME": str(self.state),
                    "FAKE_STATE_DIR": str(self.fake_states),
                    "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
                    "HERDR_LANE_WATCH_POLL_S": "0.1", "HERDR_LANE_IDLE_GRACE_S": "600",
                    "HERDR_LANE_AUTO_PRUNE": "0", "HERDR_PANE_ID": "w1:p7"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW"):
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
        (self.dir / f"{lane}.lane").write_text(json.dumps(record))
        sent = {"v": 2, "time": time.time() - 5.0, "send": 1,
                **({"file": str(result_file)} if result_file else {}), **(sent_extra or {})}
        (self.dir / f"{lane}.sent").write_text(json.dumps(sent))
        return result_file

    def sent(self, lane: str) -> dict:
        return json.loads((self.dir / f"{lane}.sent").read_text())

    def wait_until(self, predicate, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.03)
        return predicate()

    def ack(self, lane: str) -> int:
        """The coordinator acknowledges the lane's delivered result, so a watch arms again."""
        return subprocess.run([sys.executable, str(TOOL), "ack", lane], env=self.env, capture_output=True,
                              timeout=20).returncode

    def test_judge_and_tracker_delivered_state_precedence(self) -> None:
        engine = lane_module("engine", HERDR_LANE_IDLE_GRACE_S="300")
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
        self.assertEqual(self.sent("lane-gap")["delivered"]["state"], "working")
        self.assertTrue((self.dir / "lane-gap.seen").exists())
        self.assertEqual(self.ack("lane-gap"), 0)  # read: the watch arms again
        # Re-arm while still working, then transition to idle -> exactly one "settled"
        second = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.2"],
                                  env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertTrue(self.wait_until(lambda: (self.dir / "lane-gap.watch").exists()))
        time.sleep(0.15)
        self.assertIsNone(second.poll(), "watch should stay silent while lane-gap is still working")
        self.set_state("lane-gap", "idle")
        out2, err2 = second.communicate(timeout=20)
        self.assertEqual(second.returncode, 0, err2)
        self.assertIn("Herdr lane lane-gap settled: idle", out2)
        self.assertIn("settled", self.sent("lane-gap").get("reported", []))
        # 2) Re-arm after "settled" was told, its result acknowledged: nothing can end it, exit 2 at once
        third = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.01"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(third.returncode, 2, third.stderr)
        self.assertIn("lane-gap settled with a result you acknowledged", third.stdout)
        # 3) New result SHA arrives -> reported normally
        r1.write_text("revised\nRESULT: done v2\n")
        fourth = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.1"],
                                env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(fourth.returncode, 0, fourth.stderr)
        self.assertIn("ends with 'RESULT: done v2' (lane idle)", fourth.stdout)
        self.assertEqual(self.sent("lane-gap")["delivered"]["state"], "idle")
        # 4) Result told while idle -> re-arm -> refused until acknowledged, then nothing left to watch
        fifth = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.01"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(fifth.returncode, 2, fifth.stderr)
        self.assertIn("lane-gap: 'RESULT: done v2' told", fifth.stdout)
        self.assertEqual(self.ack("lane-gap"), 0)
        sixth = subprocess.run([sys.executable, str(TOOL), "watch", "lane-gap", "--foreground", "--timeout-min", "0.01"],
                               env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(sixth.returncode, 2, sixth.stderr)
        self.assertIn("settled with a result you acknowledged", sixth.stdout)
        # 5) Result told while working, lane already settled BEFORE re-arm -> "settled" at once
        r2 = self.base / "r2.md"
        self.make_lane("lane-now", r2, state="working")
        r2.write_text("RESULT: done\n")
        told = subprocess.run([sys.executable, str(TOOL), "watch", "lane-now", "--foreground", "--timeout-min", "0.1"],
                              env=self.env, capture_output=True, text=True, timeout=20)
        self.assertIn("ends with 'RESULT: done' (lane working)", told.stdout)
        self.assertEqual(self.ack("lane-now"), 0)
        self.set_state("lane-now", "done")
        started = time.monotonic()
        at_once = subprocess.run([sys.executable, str(TOOL), "watch", "lane-now", "--foreground", "--timeout-min", "0.2"],
                                 env=self.env, capture_output=True, text=True, timeout=20)
        self.assertEqual(at_once.returncode, 0, at_once.stderr)
        self.assertLess(time.monotonic() - started, 3.0)
        self.assertIn("Herdr lane lane-now settled: done", at_once.stdout)
        # 6) Legacy .sent (no delivered.state) -> re-arm -> silent
        r3 = self.base / "r3.md"
        r3.write_text("RESULT: done\n")
        sha3 = hashlib.sha256(r3.read_bytes()).hexdigest()
        self.make_lane("lane-leg", r3, state="idle",
                       sent_extra={"delivered": {"event": 2, "via": "watch", "line": "RESULT: done", "sha256": sha3}})
        (self.dir / "lane-leg.seen").write_text(sha3)
        legacy = subprocess.run([sys.executable, str(TOOL), "watch", "lane-leg", "--foreground", "--timeout-min", "0.01"],
                                env=self.env, capture_output=True, text=True, timeout=20)
        self.assertIn("no event from lane-leg", legacy.stdout)

    def test_watch_replacement_superset_partial_overlap_foreign_and_staged_result(self) -> None:
        r_a, r_b, r_c = self.base / "ra.md", self.base / "rb.md", self.base / "rc.md"
        self.make_lane("lane-a", r_a, state="working")
        self.make_lane("lane-b", r_b, state="working")
        self.make_lane("lane-c", r_c, state="working")
        # Start watch 1 on lane-a
        w1 = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "--foreground", "--timeout-min", "1"],
                              env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertTrue(self.wait_until(lambda: (self.dir / "lane-a.watch").exists()))
        rec1 = json.loads((self.dir / "lane-a.watch").read_text())
        self.assertEqual((rec1["pid"], rec1["lanes"], rec1["by"]), (w1.pid, ["lane-a"], "w1:p7"))
        # Superset re-arm by same coordinator on lane-a + lane-b -> replaces w1 cleanly, 1 stream left
        w2 = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "lane-b", "--foreground",
                               "--timeout-min", "1"], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True)
        out1, err1 = w1.communicate(timeout=15)
        self.assertEqual(w1.returncode, 5, out1 + err1)  # REPLACED_EXIT
        self.assertIn("not a lane result", out1.lower())
        # w2 writes one record per lane, lane-b's after lane-a's: wait for both.
        self.assertTrue(self.wait_until(lambda: all((self.dir / f"{lane}.watch").exists()
                                                    and json.loads((self.dir / f"{lane}.watch").read_text())["pid"] == w2.pid
                                                    for lane in ("lane-a", "lane-b"))))
        rec2 = json.loads((self.dir / "lane-b.watch").read_text())
        self.assertEqual((rec2["pid"], rec2["lanes"], rec2["by"]), (w2.pid, ["lane-a", "lane-b"], "w1:p7"))
        self.assertIsNone(w2.poll())
        # Partial overlap by same coordinator (lane-b + lane-c) -> refused (exit 1) with union command
        partial = subprocess.run([sys.executable, str(TOOL), "watch", "lane-b", "lane-c", "--foreground",
                                  "--timeout-min", "0.1"], env=self.env, capture_output=True, text=True, timeout=15)
        self.assertEqual(partial.returncode, 1, partial.stdout + partial.stderr)
        self.assertIn("not a lane result", partial.stderr.lower())
        self.assertIn("herdr-lane watch lane-a lane-b lane-c", partial.stderr)
        self.assertIsNone(w2.poll(), "partial overlap must not stop the existing watch")
        # Two different coordinators -> no replacement and no refusal
        w_other = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.02"],
                                   env={**self.env, "HERDR_PANE_ID": "w2:p99"},
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        out_other, err_other = w_other.communicate(timeout=15)
        self.assertEqual(w_other.returncode, 0, out_other + err_other)
        self.assertIsNone(w2.poll(), "foreign coordinator must never replace w2")
        self.assertEqual(json.loads((self.dir / "lane-a.watch").read_text())["pid"], w2.pid)
        # Clean up w2
        w2.terminate()
        w2.communicate(timeout=10)
        # Replaced watch with a staged result -> new watch reports it once; old watch exits 5 with "not a lane result"
        r_s = self.base / "rs.md"
        self.make_lane("lane-s", r_s, state="idle")
        r_s.write_text("RESULT: done\n")
        staged_ready = self.base / "staged.flag"
        # Run a real watch process that pauses right after Watch.run() stages the result (before print/DELIVERING).
        # Name the wrapper `herdr-lane` and pass `watch lane-s` in argv so ps/waits_on recognizes it as a live watch.
        pause_bin = self.base / "herdr-lane"
        pause_bin.write_text(
            f"#!{sys.executable}\n"
            f"import pathlib, sys, time\n"
            f"sys.path.insert(0, {str(ROOT / 'mux/lib')!r}); sys.dont_write_bytecode = True\n"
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
        # Superset replacement arrives while old watch has the staged result in ctx.TOLD + ctx.SEEN!
        new_watch = subprocess.run([sys.executable, str(TOOL), "watch", "lane-s", "lane-c", "--foreground",
                                    "--timeout-min", "0.2"], env=self.env, capture_output=True, text=True, timeout=20)
        old_out, old_err = old_staged.communicate(timeout=15)
        self.assertEqual(old_staged.returncode, 5, old_out + old_err)
        self.assertIn("not a lane result", old_out.lower())
        self.assertNotIn("ends with 'RESULT: done'", old_out)
        self.assertEqual(new_watch.returncode, 0, new_watch.stderr)
        self.assertEqual(new_watch.stdout.count("ends with 'RESULT: done'"), 1, new_watch.stdout)
        evs = lane_events(self.dir, "lane-s")
        self.assertTrue(any(row["ev"] == "ended" and row.get("reason") == "not_delivered"
                            and row.get("kind") == "result" for row in evs), evs)
        self.assertEqual(len([row for row in evs if row["ev"] == "result"]), 1, evs)

    def test_delivery_order_spies_all_three_sites_and_slow_remote_seen(self) -> None:
        # Spy exact order at all 3 sites: watching.py, waiting.py (cli.py), remote_ops.py.
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"}):
            cli = lane_module("cli")
            sending = sys.modules["mux_lane.sending"]
            watching = sys.modules["mux_lane.watching"]
            waiting = sys.modules["mux_lane.waiting"]
            remote_ops = sys.modules["mux_lane.remote_ops"]
            ledger = sys.modules["mux_lane.ledger"]
            state = sys.modules["mux_lane.state"]
            ctx = sys.modules["mux_lane.ctx"]

            # Hold the state directory flock in a helper process while checking mark_seen is lock-free.
            def run_watch_site(remote_machine: dict | None, slow_seen: bool = False) -> list[str]:
                lane = "lane-wr" if remote_machine else "lane-wl"
                rpath = self.base / f"{lane}.md"
                rpath.write_text("RESULT: done\n")
                self.make_lane(lane, rpath, state="idle")
                order: list[str] = []
                real_mark_seen = watching.mark_seen
                real_flush = ledger.flush
                flush_done = {"delivered_on_disk": False}

                def spy_print(*a, **kw):
                    order.append("print")

                def spy_mark_seen(l, p):
                    order.append("mark_seen")
                    real_mark_seen(l, p)

                def spy_flush(delivered, **kw):
                    order.append(f"flush:{delivered}")
                    res = real_flush(delivered, **kw)
                    flush_done["delivered_on_disk"] = bool(self.sent(lane).get("delivered"))
                    return res

                def spy_remote(op, *a, **kw):
                    if op == "seen":
                        self.assertTrue(flush_done["delivered_on_disk"], "local flush must complete before remote('seen')")
                        if slow_seen:
                            time.sleep(0.3)
                        order.append("remote:seen")
                        return {"ok": True}
                    return {"ok": True}

                def fake_watch(lanes, mins):
                    ctx.SEEN.append((lane, rpath, remote_machine))
                    ledger.tell(lane, "result", self.sent(lane)["time"], via="watch", pid=os.getpid(),
                                line="RESULT: done", state="idle",
                                delivered={"line": "RESULT: done", "state": "idle"})
                    return f"Herdr lane {lane}: {rpath} ends with 'RESULT: done'", 0

                parser = cli.build_parser()
                args = parser.parse_args(["watch", lane, "--foreground", "--timeout-min", "0.1"])
                with unittest.mock.patch.object(watching, "watch", side_effect=fake_watch), \
                        unittest.mock.patch.object(watching, "print", side_effect=spy_print, create=True), \
                        unittest.mock.patch.object(watching, "mark_seen", side_effect=spy_mark_seen), \
                        unittest.mock.patch.object(watching, "remote", side_effect=spy_remote), \
                        unittest.mock.patch.object(ledger, "flush", side_effect=spy_flush), \
                        unittest.mock.patch.object(watching, "own_group"):
                    rc = watching.watch_main(args, parser)
                self.assertEqual(rc, 0)
                return order

            # Site 1 (watching.py): local & remote
            self.assertEqual(run_watch_site(None), ["print", "mark_seen", "flush:True"])
            self.assertEqual(run_watch_site({"label": "box2", "target": "me@box"}, slow_seen=True),
                             ["print", "flush:True", "remote:seen"])

            # Verify mark_seen() itself is lock-free (succeeds immediately while directory flock is held!)
            r_lf = self.base / "lockfree.md"
            r_lf.write_text("RESULT: done\n")
            holder_script = (
                "import fcntl, os, select, sys\n"
                "fd = os.open(sys.argv[1], os.O_RDONLY); fcntl.flock(fd, fcntl.LOCK_EX)\n"
                "print('held', flush=True); select.select([sys.stdin], [], [], 10); os.close(fd)\n"
            )
            holder = subprocess.Popen([sys.executable, "-c", holder_script, str(self.dir)],
                                      stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
            try:
                assert holder.stdout is not None
                self.assertEqual(holder.stdout.readline().strip(), "held")
                t0 = time.monotonic()
                state.mark_seen("lane-lf", r_lf)
                self.assertLess(time.monotonic() - t0, 1.0)
                self.assertTrue((self.dir / "lane-lf.seen").exists())
            finally:
                if holder.stdin:
                    holder.stdin.close()
                if holder.stdout:
                    holder.stdout.close()
                holder.wait(timeout=10)

            # Site 2 (waiting.py / cli.py): local & remote
            def run_wait_site(remote_machine: dict | None, slow_seen: bool = False) -> list[str]:
                lane = "lane-tr" if remote_machine else "lane-tl"
                rpath = self.base / f"{lane}.md"
                rpath.write_text("RESULT: done\n")
                self.make_lane(lane, rpath, state="idle")
                if remote_machine:
                    rec = json.loads((self.dir / f"{lane}.lane").read_text())
                    rec.update(machine=remote_machine["label"], target=remote_machine["target"])
                    (self.dir / f"{lane}.lane").write_text(json.dumps(rec))
                order: list[str] = []
                real_mark_seen = sending.mark_seen
                real_flush = ledger.flush
                flush_done = {"delivered_on_disk": False}

                def spy_print(*a, **kw):
                    order.append("print")

                def spy_mark_seen(l, p):
                    order.append("mark_seen")
                    real_mark_seen(l, p)

                def spy_flush(delivered, **kw):
                    order.append(f"flush:{delivered}")
                    res = real_flush(delivered, **kw)
                    flush_done["delivered_on_disk"] = bool(self.sent(lane).get("delivered"))
                    return res

                def spy_remote(op, *a, **kw):
                    if op == "seen":
                        self.assertTrue(flush_done["delivered_on_disk"], "local flush must complete before remote('seen')")
                        if slow_seen:
                            time.sleep(0.3)
                        order.append("remote:seen")
                        return {"ok": True}
                    if op == "result":
                        return {"file": str(rpath), "exists": True, "line": "RESULT: done", "final": "RESULT: done",
                                "text": "RESULT: done\n"}
                    return {"ok": True}

                parser = cli.build_parser()
                args = parser.parse_args(["wait", lane, "--foreground", "--until-file", str(rpath),
                                          "--no-checkpoints", "--timeout-min", "0.1"])
                with unittest.mock.patch.object(sending, "lane_agent", return_value=("w1:p1", "idle", None)), \
                        unittest.mock.patch.object(waiting, "wait_state", return_value=("idle", None)), \
                        unittest.mock.patch.object(waiting, "lane_result",
                                                   return_value={"file": str(rpath), "exists": True,
                                                                 "line": "RESULT: done", "text": "RESULT: done\n"}), \
                        unittest.mock.patch.object(sending, "print", side_effect=spy_print, create=True), \
                        unittest.mock.patch.object(sending, "mark_seen", side_effect=spy_mark_seen), \
                        unittest.mock.patch.object(sending, "remote", side_effect=spy_remote), \
                        unittest.mock.patch.object(ledger, "flush", side_effect=spy_flush), \
                        unittest.mock.patch.object(sending, "own_group"):
                    rc = sending.send_or_wait(args, parser)
                self.assertEqual(rc, 0)
                return order

            self.assertEqual(run_wait_site(None), ["print", "mark_seen", "flush:True"])
            self.assertEqual(run_wait_site({"label": "box2", "target": "me@box"}, slow_seen=True),
                             ["print", "flush:True", "remote:seen"])

            # Site 3 (remote_ops.py remote_watch): NEVER calls mark_seen!
            r_rw = self.base / "rw.md"
            r_rw.write_text("RESULT: done\n")
            seen_calls: list[tuple] = []
            with unittest.mock.patch.object(remote_ops, "file_wait", return_value=("result", None)), \
                    unittest.mock.patch.object(remote_ops, "mark_seen",
                                               side_effect=lambda *a: seen_calls.append(a)):
                ans = remote_ops.remote_watch("lane-rw", r_rw, {"time": 1.0}, 1000)
            self.assertEqual(ans["state"], "result")
            self.assertEqual(seen_calls, [])
            self.assertFalse((self.dir / "lane-rw.seen").exists())

    def test_watch_spec_forwards_delivered_and_result_unsettled_for_remote_poll(self) -> None:
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"}):
            watching = lane_module("watching")
            r_rem = self.base / "rem.md"
            r_rem.write_text("RESULT: done\n")
            sha = hashlib.sha256(r_rem.read_bytes()).hexdigest()
            self.make_lane("fix-rem", r_rem, state="idle", sent_extra={
                "delivered": {"event": 2, "via": "watch", "line": "RESULT: done", "state": "working"},
            })
            rec = json.loads((self.dir / "fix-rem.lane").read_text())
            rec.update(machine="box2", target="me@box")
            (self.dir / "fix-rem.lane").write_text(json.dumps(rec))
            (self.dir / "fix-rem.seen").write_text(sha)
            spec = watching.watch_spec("fix-rem")
            self.assertTrue(spec["result_unsettled"])
            self.assertEqual(spec["marker"]["delivered"]["state"], "working")
            # Modern peer (poll_lanes): yields "settled" once
            with unittest.mock.patch.object(sys.modules["mux_lane.engine"], "lane_look",
                                            return_value=("w1:p2", "idle", None, None)), \
                    unittest.mock.patch.object(sys.modules["mux_lane.engine"], "lane_screen", return_value=[]), \
                    unittest.mock.patch.object(sys.modules["mux_lane.engine"], "own_job", return_value=None):
                rows = watching.poll_lanes([spec])
            self.assertEqual(rows[0]["verdict"]["kind"], "settled")
            self.assertTrue(rows[0]["verdict"]["ends"])
            self.assertIn("settled", rows[0]["reported"])
            # Legacy peer raw row (no verdict key) judged by row_verdict: still yields "settled"!
            v_legacy = watching.row_verdict({"lane": "fix-rem", "state": "idle", "complete": True, "result": None},
                                            spec, 0.0)
            self.assertEqual((v_legacy.kind, v_legacy.ends), ("settled", True))



class ResultAckTests(unittest.TestCase):
    """A printed result is delivered, not handled. watch and wait refuse to arm (exit 2, not a lane
    result) while a lane named holds a delivered result not acknowledged, or when every lane named settled with
    an acknowledged one; a watch ends with a summary, the pending unacknowledged results and a pruned re-arm.
    Herdr fakes, no event bus (the watch polls); every fake herdr call is logged."""

    FAKE_STATE_HERDR = WatchDeliveryCorrectnessTests.FAKE_STATE_HERDR.replace(
        'args = [a for a in sys.argv[1:] if a != "--json"]\n',
        'args = [a for a in sys.argv[1:] if a != "--json"]\n'
        'with open(os.environ["FAKE_CALLS"], "a") as calls:\n'
        '    calls.write(json.dumps([os.environ.get("FAKE_CALLER", ""), *args]) + "\\n")\n', 1)
    set_state = WatchDeliveryCorrectnessTests.set_state
    make_lane = WatchDeliveryCorrectnessTests.make_lane
    sent = WatchDeliveryCorrectnessTests.sent
    wait_until = WatchDeliveryCorrectnessTests.wait_until
    tearDown = WatchDeliveryCorrectnessTests.tearDown

    def setUp(self) -> None:
        WatchDeliveryCorrectnessTests.setUp(self)
        self.calls_log = self.base / "herdr-calls.jsonl"
        self.calls_log.touch()
        self.env["FAKE_CALLS"] = str(self.calls_log)

    def calls(self, caller: str = "preflight") -> list[list[str]]:
        """The fake herdr calls of the commands run with FAKE_CALLER=caller (not a running watch's), but the
        `pane list` of the in-lane check every coordinator command makes first (refuse_in_lane)."""
        rows = [json.loads(line) for line in self.calls_log.read_text().splitlines()]
        return [row[1:] for row in rows if row[0] == caller and row[1:] != ["pane", "list"]]

    def run_lane(self, *args: str, caller: str = "") -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, "FAKE_CALLER": caller},
                              capture_output=True, text=True, timeout=30)

    def test_unacked_matrix_and_acknowledge(self) -> None:
        ledger = lane_module("ledger")
        unacked = ledger.unacked
        self.assertIsNone(unacked({"time": 1.0}))
        # Delivered before acknowledgements existed (no `ack`): acknowledged, so an upgrade blocks nobody.
        self.assertIsNone(unacked({"delivered": {"event": 3, "line": "RESULT: done", "sha256": "a"}}))
        owed = {"event": 3, "line": "RESULT: done", "sha256": "a", "ack": True}
        self.assertEqual(unacked({"delivered": owed}), owed)
        self.assertIsNone(unacked({"delivered": owed, "acked": {"event": 3}}))
        self.assertIsNone(unacked({"delivered": owed, "acked": {"event": 9, "sha256": "a"}}))  # read before told
        self.assertEqual(unacked({"delivered": owed, "acked": {"event": 2, "sha256": "b"}}), owed)
        remote = {"event": 4, "line": "RESULT: done", "sha256": None, "ack": True}  # a remote result: no digest
        self.assertEqual(unacked({"delivered": remote, "acked": {"event": 2, "sha256": None}}), remote)
        # acknowledge: `acked` plus an `ack` event in one lock; nothing owed, nothing written.
        self.make_lane("lane-k", self.base / "k.md", state="idle",
                       sent_extra={"delivered": {**owed, "state": "idle"}})
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}):
            self.assertEqual(ledger.acknowledge("lane-k", via="ack")["event"], 3)
            self.assertIsNone(ledger.acknowledge("lane-k", via="ack"))
        acked = self.sent("lane-k")["acked"]
        self.assertEqual((acked["event"], acked["sha256"], acked["via"]), (3, "a", "ack"))
        self.assertEqual([(row["ev"], row["via"], row["of"]) for row in lane_events(self.dir, "lane-k")],
                         [("ack", "ack", 3)])

    def test_incident_two_results_one_read_blocks_the_next_watch(self) -> None:
        ra, rb = self.base / "a.md", self.base / "b.md"
        self.make_lane("lane-a", ra, state="idle")
        self.make_lane("lane-b", rb, state="idle")
        self.make_lane("lane-c", state="working")  # no result file: it reports by settling
        ra.write_text("findings a\nRESULT: done\n")
        rb.write_text("findings b\nRESULT: done\n")
        # Both lanes finished in the same poll: one watch output holds both events, then the closing block.
        both = self.run_lane("watch", "lane-a", "lane-b", "lane-c", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(both.returncode, 0, both.stderr)
        self.assertEqual(both.stdout.count("ends with 'RESULT: done'"), 2, both.stdout)
        self.assertIn("Summary (2 events):\n"
                      "  lane-a: result 'RESULT: done' (lane idle): herdr-lane result lane-a\n"
                      "  lane-b: result 'RESULT: done' (lane idle): herdr-lane result lane-b\n"
                      "Pending unacked: none\n"
                      "Re-arm: herdr-lane watch lane-c --timeout-min 0.2", both.stdout)  # settled lanes pruned
        # Each lane's own event in its own log; the lane without one names those that ended the watch.
        log_a = (self.dir / "lane-a.log").read_text()
        self.assertIn("watch: Herdr lane lane-a:", log_a)
        self.assertNotIn("watch: Herdr lane lane-b:", log_a)
        self.assertIn("watch: Herdr lane lane-b:", (self.dir / "lane-b.log").read_text())
        self.assertIn("watch: ended by lane-a, lane-b (no event of its own)", (self.dir / "lane-c.log").read_text())
        for lane in ("lane-a", "lane-b"):
            self.assertTrue(self.sent(lane)["delivered"]["ack"])
            self.assertNotIn("acked", self.sent(lane))
        # The coordinator reads only lane-a (the incident's `tail -3 | head -1`): `result` acknowledges it.
        read = self.run_lane("result", "lane-a")
        self.assertEqual(read.returncode, 0, read.stderr)
        self.assertEqual(self.sent("lane-a")["acked"]["via"], "result")
        self.assertIn(("ack", "result"), [(row["ev"], row.get("via")) for row in lane_events(self.dir, "lane-a")])
        # A running watch of this coordinator on lane-c, which the refused re-arm must leave alone.
        running = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-c", "--foreground", "--timeout-min",
                                    "1"], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.addCleanup(lambda: running.poll() is None and running.kill())
        self.assertTrue(self.wait_until(lambda: (self.dir / "lane-c.watch").exists()))
        self.assertEqual(self.calls(), [])
        # The next watch including lane-b, beside a working lane: exit 2 at once, naming it; nothing armed.
        refused = self.run_lane("watch", "lane-b", "lane-c", "--foreground", "--timeout-min", "0.5",
                                caller="preflight")
        self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
        self.assertIn("herdr-lane watch: not armed (not a lane result): 1 result(s)", refused.stdout)
        self.assertRegex(refused.stdout, r"  lane-b: 'RESULT: done' told \d+ s ago via watch \(event #\d+\): "
                                         r"read it with herdr-lane result lane-b")
        self.assertIn("Then re-arm: herdr-lane watch lane-c --timeout-min 0.5", refused.stdout)
        # Alone, too; and a wait on it.
        alone = self.run_lane("watch", "lane-b", "--foreground", "--timeout-min", "0.5", caller="preflight")
        self.assertEqual(alone.returncode, 2, alone.stdout + alone.stderr)
        self.assertIn("Then nothing is left to watch", alone.stdout)
        waited = self.run_lane("wait", "lane-b", "--until-file", str(rb), "--foreground", "--timeout-min", "0.5",
                               caller="preflight")
        self.assertEqual(waited.returncode, 2, waited.stdout + waited.stderr)
        self.assertIn("herdr-lane wait: not armed (not a lane result)", waited.stdout)
        self.assertFalse((self.dir / "lane-b.pid").exists())
        self.assertEqual(self.calls(), [], "the preflight asks no multiplexer")
        self.assertIsNone(running.poll(), "the running watch is left untouched")
        self.assertEqual(json.loads((self.dir / "lane-c.watch").read_text())["pid"], running.pid)
        self.assertIn("watch not armed:", (self.dir / "lane-b.log").read_text())
        # status flags it, counted with the lanes that need the coordinator.
        rows = {row["lane"]: row for row in json.loads(self.run_lane("status", "--json").stdout)}
        self.assertIn("RESULT UNACKED", rows["lane-b"]["marks"])
        self.assertNotIn("RESULT UNACKED", rows["lane-a"]["marks"])
        self.assertTrue(any("herdr-lane ack lane-b" in warning for warning in rows["lane-b"]["warnings"]))
        listing = self.run_lane("status").stdout
        self.assertIn("[RESULT UNACKED]", listing)
        self.assertRegex(listing, r"warning: \d+ lane\(s\) need you: [^\n]*lane-b")
        # lane-c settles: the running watch reports it, lists lane-b as pending, and has nothing to re-arm.
        self.set_state("lane-c", "idle")
        out, err = running.communicate(timeout=20)
        self.assertEqual(running.returncode, 0, err)
        self.assertIn("Herdr lane lane-c settled: idle", out)
        self.assertRegex(out, r"Summary \(1 event\):\n  lane-c: settled \(idle\)\nPending unacked:\n  lane-b: "
                              r"'RESULT: done' told [^\n]*herdr-lane result lane-b\nRe-arm: nothing left to watch")
        # ack acknowledges without reading; then every lane named settled with its result: exit 2, no wait.
        acked = self.run_lane("ack", "lane-b", "lane-a")
        self.assertEqual(acked.returncode, 0, acked.stderr)
        self.assertIn("lane-b: acknowledged 'RESULT: done' (told via watch", acked.stdout)
        self.assertIn("lane-a: no unacknowledged result", acked.stdout)
        settled = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5",
                                caller="preflight")
        self.assertEqual(settled.returncode, 2, settled.stdout + settled.stderr)
        self.assertIn("not armed (not a lane result): lane-a, lane-b settled with a result you acknowledged",
                      settled.stdout)
        self.assertEqual(self.calls(), [])
        self.assertNotIn("RESULT UNACKED", self.run_lane("status").stdout)

    def test_a_result_told_while_working_keeps_its_lane_in_the_rearm(self) -> None:
        rw = self.base / "w.md"
        self.make_lane("lane-w", rw, state="working")
        self.make_lane("lane-o", self.base / "o.md", state="working")
        self.make_lane("lane-p", self.base / "p.md", state="idle",  # another open lane, its result never read
                       sent_extra={"delivered": {"event": 1, "line": "RESULT: BLOCKED why", "ack": True,
                                                 "state": "idle"}})
        rw.write_text("RESULT: done\n")
        told = self.run_lane("watch", "lane-w", "lane-o", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(told.returncode, 0, told.stderr)
        self.assertIn("Summary (1 event):\n  lane-w: result 'RESULT: done' (lane working): herdr-lane result lane-w",
                      told.stdout)
        self.assertIn("Pending unacked:\n  lane-p: 'RESULT: BLOCKED why' told at an unknown time via a wait or "
                      "watch (event #1): read it with herdr-lane result lane-p", told.stdout)
        self.assertIn("Re-arm: herdr-lane watch lane-w lane-o --timeout-min 0.2", told.stdout)  # its settle is due
        refused = self.run_lane("watch", "lane-w", "lane-o", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(refused.returncode, 2)
        self.assertIn("Then re-arm: herdr-lane watch lane-w lane-o --timeout-min 0.2", refused.stdout)

    def test_a_delivery_before_the_upgrade_never_blocks(self) -> None:
        legacy = {"event": 2, "via": "watch", "pid": 1, "line": "RESULT: done", "sha256": None, "state": "working"}
        self.make_lane("lane-l", self.base / "l.md", state="working", sent_extra={"delivered": legacy})
        waited = self.run_lane("watch", "lane-l", "--foreground", "--timeout-min", "0.01")
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        self.assertIn("no event from lane-l", waited.stdout)
        self.assertNotIn("RESULT UNACKED", self.run_lane("status").stdout)

    def test_send_and_close_acknowledge(self) -> None:
        owed = {"event": 5, "line": "RESULT: done", "sha256": None, "ack": True, "state": "idle"}
        self.make_lane("lane-s", self.base / "s.md", state="idle", sent_extra={"delivered": owed})
        self.run_lane("send", "lane-s", "next task", "--no-wait")
        self.assertIn(("ack", "send", 5), [(row["ev"], row.get("via"), row.get("of"))
                                           for row in lane_events(self.dir, "lane-s")])
        self.assertNotIn("delivered", self.sent("lane-s"))  # the new send's record
        self.make_lane("lane-z", self.base / "z.md", state="idle", sent_extra={"delivered": owed})
        closing = lane_module("closing")
        state = sys.modules["mux_lane.state"]
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}):
            snapshot = state.start_record("lane-z")
            closing.finish_close("lane-z", snapshot, snapshot["pane_id"], closed=False, released=False,
                                 verified=False, absent=True)
        self.assertEqual(self.sent("lane-z")["acked"]["via"], "close")
        self.assertEqual([row["ev"] for row in lane_events(self.dir, "lane-z")], ["ack", "close"])

    def bare(self, lane: str, result_file: Path, *, state: str = "idle", **delivered: object) -> dict:
        """An agent `start` never recorded (Pi's lane_wait without start): a delivery record, no start record."""
        self.set_state(lane, state)
        body = {"event": 3, "via": "wait", "line": "RESULT: done", "ack": True, "state": state,
                "file": str(result_file), **delivered}
        (self.dir / f"{lane}.sent").write_text(json.dumps({"v": 2, "time": 0.0, "delivered": body}))
        return body

    def in_process(self, name: str):
        """A lane module run here against this test's state directory (call it inside self.here()); the
        whole engine is loaded, so the others are in sys.modules."""
        lane_module("cli", XDG_STATE_HOME=str(self.state))
        return sys.modules[f"mux_lane.{name}"]

    def here(self):
        return unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state), "HERDR_PANE_ID": "w1:p7"})

    def test_a_bare_agent_reads_and_rewaits_its_result(self) -> None:
        # A delivery records its file, so `result` works without a start record, and a
        # rewritten file (or another --until-file) arms the wait.
        rr = self.base / "r.md"
        rr.write_text("findings\nRESULT: done\n")
        self.bare("lane-r", rr, sha256=hashlib.sha256(rr.read_bytes()).hexdigest())
        refused = self.run_lane("wait", "lane-r", "--until-file", str(rr), "--foreground", "--timeout-min", "0.2",
                                caller="preflight")
        self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
        self.assertRegex(refused.stdout, r"lane-r: 'RESULT: done' told [^\n]*read it with herdr-lane result lane-r\n")
        read = self.run_lane("result", "lane-r")
        self.assertEqual(read.returncode, 0, read.stderr)
        self.assertIn("findings", read.stdout)
        self.assertEqual(self.sent("lane-r")["acked"]["via"], "result")
        settled = self.run_lane("wait", "lane-r", "--until-file", str(rr), "--foreground", "--timeout-min", "0.2",
                                caller="preflight")
        self.assertEqual(settled.returncode, 2, settled.stdout + settled.stderr)
        self.assertIn("Send it a new task (herdr-lane send <lane>), or wait on another result file", settled.stdout)
        self.assertNotIn("herdr-lane close", settled.stdout)  # no start record: nothing to close
        self.assertEqual(self.calls(), [], "the preflight asks no multiplexer")
        with self.here():
            acks = self.in_process("acks")
            self.assertIsNotNone(acks.refusal(["lane-r"], "wait", lambda _: "", started=False))
            # Another --until-file is judged, not the delivered one: missing or different, the wait arms.
            other = self.base / "other.md"
            self.assertIsNone(acks.refusal(["lane-r"], "wait", lambda _: "", started=False, files={"lane-r": other}))
            other.write_text("RESULT: done\n")
            self.assertIsNone(acks.refusal(["lane-r"], "wait", lambda _: "", started=False, files={"lane-r": other}))
            rr.write_text("findings v2\nRESULT: done\n")  # rewritten: news, the wait arms
            self.assertIsNone(acks.refusal(["lane-r"], "wait", lambda _: "", started=False))

    def test_only_a_proven_settled_result_refuses(self) -> None:
        # A deleted or unreadable file, a delivery without digest or file, legacy records
        # included, never count as finished.
        ra = self.base / "a.md"
        ra.write_text("RESULT: done\n")
        sha = hashlib.sha256(ra.read_bytes()).hexdigest()
        delivered = {"event": 3, "line": "RESULT: done", "sha256": sha, "state": "idle"}
        self.make_lane("lane-a", ra, state="idle",
                       sent_extra={"delivered": {**delivered, "ack": True}, "acked": {"event": 3, "sha256": sha}})
        self.make_lane("lane-l", ra, state="idle", sent_extra={"delivered": delivered})  # legacy: no ack
        self.make_lane("lane-n", ra, state="idle", sent_extra={"delivered": {**delivered, "sha256": None}})
        with self.here():
            acks = self.in_process("acks")
            marker = sys.modules["mux_lane.state"].sent_marker
            self.assertTrue(acks.finished("lane-a", marker("lane-a")))
            self.assertTrue(acks.finished("lane-l", marker("lane-l")))
            self.assertFalse(acks.finished("lane-n", marker("lane-n")), "no digest: not proven")
            ra.unlink()
            for lane in ("lane-a", "lane-l"):
                self.assertFalse(acks.finished(lane, marker(lane)), f"{lane}: a deleted file is not proven")
                self.assertIsNone(acks.refusal([lane], "watch", lambda _: ""))
            ra.mkdir()  # unreadable as a file
            self.assertFalse(acks.finished("lane-a", marker("lane-a")))

    def test_a_wait_ignores_what_a_closed_lane_left_behind(self) -> None:
        # Close removes the start record but leaves <lane>.sent for a while.
        rc = self.base / "c.md"
        rc.write_text("RESULT: done\n")
        sha = hashlib.sha256(rc.read_bytes()).hexdigest()
        legacy = {"event": 3, "line": "RESULT: done", "sha256": sha, "state": "idle"}  # closed before the upgrade
        self.make_lane("lane-c", rc, state="idle", sent_extra={"delivered": legacy})
        self.make_lane("lane-v", rc, state="idle", sent_extra={"delivered": {**legacy, "ack": True}})
        with self.here():
            acks, closing = self.in_process("acks"), sys.modules["mux_lane.closing"]
            state = sys.modules["mux_lane.state"]
            self.assertIsNotNone(acks.refusal(["lane-c"], "wait", lambda _: "", started=False))
            for lane in ("lane-c", "lane-v"):
                snapshot = state.start_record(lane)
                closing.finish_close(lane, snapshot, snapshot["pane_id"], closed=False, released=False,
                                     verified=False, absent=True)
                self.assertIsNone(acks.refusal([lane], "wait", lambda _: "", started=False), lane)
            # Fails open: an agent reusing the closed name without `start` is not held to its delivery either;
            # a new start makes the lane count again.
            state.write_json(self.dir / "lane-c.sent", {"v": 2, "time": 0.0, "delivered": {
                **legacy, "ack": True, "event": 99}})
            self.assertIsNone(acks.refusal(["lane-c"], "wait", lambda _: "", started=False))
            ledger = sys.modules["mux_lane.ledger"]
            ledger.append("lane-c", "start")
            self.assertIsNotNone(acks.refusal(["lane-c"], "wait", lambda _: "", started=False))
        closed = self.run_lane("wait", "lane-v", "--until-file", str(rc), "--foreground", "--timeout-min", "0.01")
        self.assertNotEqual(closed.returncode, 2, closed.stdout + closed.stderr)

    def test_close_on_done_acknowledges_the_result_it_closes_on(self) -> None:
        # The outcome is staged until the coordinator has it; the close's acknowledgement
        # is staged after it, so the record on disk ends acknowledged and the log holds result, ack.
        rd = self.base / "d.md"
        rd.write_text("RESULT: done\n")
        self.make_lane("lane-d", rd, state="idle")
        with self.here():
            ledger = self.in_process("ledger")
            closing, state = sys.modules["mux_lane.closing"], sys.modules["mux_lane.state"]
            send_time = float(state.sent_marker("lane-d")["time"])
            ledger.stage()
            ledger.tell("lane-d", "result", send_time, via="wait", pid=1, line="RESULT: done", sha256="x",
                        delivered={"line": "RESULT: done", "sha256": "x", "state": "idle", "file": str(rd)})
            snapshot = state.start_record("lane-d")
            closing.finish_close("lane-d", snapshot, snapshot["pane_id"], closed=True, released=False,
                                 verified=False)
            ledger.flush(True)
        marker = self.sent("lane-d")
        self.assertEqual(marker["delivered"]["file"], str(rd))
        self.assertEqual((marker["acked"]["via"], marker["acked"]["event"]), ("close", marker["delivered"]["event"]))
        self.assertEqual([row["ev"] for row in lane_events(self.dir, "lane-d")], ["close", "result", "ack"])
        self.assertIsNone(sys.modules["mux_lane.ledger"].unacked(marker))
        # Not delivered (the coordinator never had it): no delivery, the staged ack is a no-op.
        self.make_lane("lane-e", rd, state="idle")
        with self.here():
            ledger = self.in_process("ledger")
            state = sys.modules["mux_lane.state"]
            ledger.stage()
            ledger.tell("lane-e", "result", float(state.sent_marker("lane-e")["time"]), via="wait", pid=1,
                        delivered={"line": "RESULT: done", "sha256": "x", "state": "idle"})
            ledger.acknowledge("lane-e", via="close")
            ledger.flush(False)
        self.assertNotIn("delivered", self.sent("lane-e"))
        self.assertEqual([row["ev"] for row in lane_events(self.dir, "lane-e")], ["ended"])

    def test_a_rewritten_result_read_again_is_acknowledged(self) -> None:
        # `result` of v2 after v1 was acknowledged acknowledges v2's digest.
        rv = self.base / "v.md"
        rv.write_text("v1\nRESULT: done\n")
        sha1 = hashlib.sha256(rv.read_bytes()).hexdigest()
        self.make_lane("lane-v", rv, state="idle", sent_extra={
            "delivered": {"event": 3, "line": "RESULT: done", "sha256": sha1, "state": "idle", "ack": True},
            "acked": {"event": 3, "sha256": sha1, "via": "result"}})
        rv.write_text("v2\nRESULT: done\n")
        sha2 = hashlib.sha256(rv.read_bytes()).hexdigest()
        read = self.run_lane("result", "lane-v")
        self.assertEqual(read.returncode, 0, read.stderr)
        self.assertEqual(self.sent("lane-v")["acked"]["sha256"], sha2)
        self.assertEqual(self.sent("lane-v")["delivered"]["sha256"], sha1)
        refused = self.run_lane("watch", "lane-v", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
        self.assertIn("lane-v settled with a result you acknowledged", refused.stdout)

    def test_ack_is_refused_in_a_lane_and_fails_loudly(self) -> None:
        owed = {"event": 5, "line": "RESULT: done", "sha256": None, "ack": True, "state": "idle"}
        self.make_lane("lane-q", self.base / "q.md", state="idle", sent_extra={"delivered": owed})
        inside = subprocess.run([sys.executable, str(TOOL), "ack", "lane-q"], capture_output=True, text=True,
                                env={**self.env, "LOOMATIC_LANE": "lane-x", "FAKE_CALLER": "preflight"}, timeout=30)
        self.assertEqual(inside.returncode, 1, inside.stdout + inside.stderr)
        self.assertIn("refused inside lane lane-x", inside.stderr)
        self.assertNotIn("acked", self.sent("lane-q"))
        self.assertEqual(self.calls(), [], "no multiplexer call")
        script = ("import fcntl, os, sys, time\nfd = os.open(sys.argv[1], os.O_RDONLY)\n"
                  "fcntl.flock(fd, fcntl.LOCK_EX)\nprint('held', flush=True)\nsys.stdin.read()\n")
        lock = subprocess.Popen([sys.executable, "-c", script, str(self.dir)], stdin=subprocess.PIPE,
                                stdout=subprocess.PIPE, text=True)
        self.addCleanup(lambda: lock.poll() is None and lock.kill())
        self.assertEqual(lock.stdout.readline().strip(), "held")
        began = time.monotonic()
        busy = subprocess.run([sys.executable, str(TOOL), "ack", "lane-q"], capture_output=True, text=True,
                              env={**self.env, "HERDR_LANE_LOCK_TIMEOUT_S": "0.3"}, timeout=30)
        lock.stdin.close()
        lock.wait(timeout=10)
        lock.stdout.close()
        self.assertLess(time.monotonic() - began, 10)
        self.assertEqual(busy.returncode, 1, busy.stdout + busy.stderr)
        self.assertIn("lane-q: not acknowledged (state lock busy", busy.stderr)
        self.assertNotIn("nothing to do", busy.stdout)
        self.assertNotIn("acked", self.sent("lane-q"))

    def test_a_refused_wait_rearms_with_its_checkpoint_flags(self) -> None:
        rw, cp = self.base / "w.md", self.base / "cp.log"
        self.make_lane("lane-w", rw, state="working", sent_extra={
            "delivered": {"event": 2, "line": "RESULT: done", "sha256": None, "ack": True, "state": "working"}})
        refused = self.run_lane("wait", "lane-w", "--until-file", str(rw), "--checkpoint-file", str(cp),
                                "--checkpoint-pattern", "^NOTE", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
        self.assertIn(f"Then re-arm: herdr-lane wait lane-w --until-file {rw} --checkpoint-file {cp} "
                      "--checkpoint-pattern '^NOTE'", refused.stdout)
        quiet = self.run_lane("wait", "lane-w", "--until-file", str(rw), "--no-checkpoints", "--foreground",
                              "--timeout-min", "0.2")
        self.assertIn(f"Then re-arm: herdr-lane wait lane-w --until-file {rw} --no-checkpoints", quiet.stdout)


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
            self.assertEqual(self.processes.replace_running(pid_path, (4243, None), "herdr-lane wait"), 4243)
        self.assertEqual(self.sent, [("kill", 4243, signal.SIGTERM), ("killpg", 4242, signal.SIGTERM)])
        self.assertEqual(json.loads(pid_path.with_suffix(".replaced").read_text()),
                         {"pid": 4243, "by": "herdr-lane wait"})

    def test_a_watch_replacement_signals_the_watch_before_its_group(self) -> None:
        with self.signals(group=4242):
            self.assertEqual(self.processes.replace_watch(4243, ["lane-o"], "herdr-lane watch lane-o", wait_s=0), 4243)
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
