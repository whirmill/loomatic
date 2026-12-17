#!/usr/bin/env python3
"""`lane` on Rex: send, wait and watch, the event stream and its polling fallback, and watch delivery."""
from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import time
import unittest

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import lane_module, watch_marker  # noqa: E402
from test_lane_rex import CALLER, LANE, LaneRexTestCase, ROOT  # noqa: E402


class LaneRexWaitTest(LaneRexTestCase):
    """send, wait, watch on Rex."""

    # send, wait, watch --------------------------------------------------------------------------

    def test_resume_argv_for_each_harness_and_invalid_sessions(self) -> None:
        sessions = lane_module("sessions")
        resume_argv, valid_session = sessions.resume_argv, sessions.valid_session

        expected = {
            "claude": ["--resume", "s-1"],
            "pi": ["--session", "s-1"],
            "codex": ["resume", "s-1"],
            "agy": ["--conversation", "s-1"],
        }
        for kind, argv in expected.items():
            with self.subTest(kind=kind):
                self.assertEqual(resume_argv(kind, "s-1"), argv)
        self.assertEqual(resume_argv("pi", "/home/me/.pi/agent/sessions/x.jsonl")[1],
                         "/home/me/.pi/agent/sessions/x.jsonl")
        for bad in ("-x", "--last", "a b", "a\nb", "", "x" * 600):
            with self.subTest(session=bad):
                self.assertFalse(valid_session(bad))
                with self.assertRaises(ValueError):
                    resume_argv("claude", bad)
        with self.assertRaises(ValueError):
            resume_argv("bash", "s-1")

    def test_start_resume_uses_only_the_recorded_harness_arguments(self) -> None:
        expected = {
            "claude": ["--resume", "s-claude", "--permission-mode", "bypassPermissions", "--no-chrome",
                       "--model", "fable", "--effort", "high"],
            "codex": ["resume", "s-codex", "--dangerously-bypass-approvals-and-sandbox",
                      "--dangerously-bypass-hook-trust", "-m", "fable", "-c", "model_reasoning_effort=high"],
            "pi": ["--session", "s-pi", "--model", "openai-codex/fable", "--thinking", "high"],
            "agy": ["--conversation", "s-agy", "--dangerously-skip-permissions", "--settings", '{"agentMode":""}',
                    "--model", "fable", "--effort", "high"],
        }
        outputs = []
        for kind, argv in expected.items():
            name = f"lane-{kind}"
            # A resumed pi route names its <provider>/<model> (#160): a subscription provider here.
            model = "openai-codex/fable" if kind == "pi" else "fable"
            done = self.lane("start", name, "--kind", kind, "--cwd", str(self.cwd), "--model", model,
                             "--effort", "high", "--resume", f"s-{kind}",
                             FAKE_AGENT_MODE="silent" if kind == "codex" else "idle")
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence(name))
            self.assertIn("resuming its session", done.stdout)
            record = self.record(name)
            seen = self.agent_env(record["pane_id"])
            self.assertEqual(seen["argv"], argv, kind)
            self.assertEqual(seen["LOOMATIC_LANE"], name)
            self.assertEqual((record["resume"], record["model"], record["effort"]),
                             (f"s-{kind}", model, "high"))
            outputs.append(done.stdout + done.stderr)
        for path in self.lanes.rglob("*"):
            if path.is_file() and path.name != "lane.json":  # every file but the start records
                self.assertFalse(any(f"s-{kind}" in path.read_text(errors="replace") for kind in expected), path)
        self.assertFalse(any(f"s-{kind}" in text for text in outputs for kind in expected))
        events = [json.loads(line) for line in (self.lanes / "lane-claude.events").read_text().splitlines()]
        starts = [event for event in events if event.get("ev") == "start"]
        self.assertEqual(len(starts), 1)
        self.assertIs(starts[0].get("resumed"), True)

    def test_start_resume_rejects_bad_sessions_before_creating_a_lane(self) -> None:
        for bad in ("--last", "a b"):
            done = self.lane("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd), "--resume", bad)
            self.assertEqual(done.returncode, 2, done.stderr)
        self.assertFalse((self.lanes / "lane-x/.meta/lane.json").exists())
        self.assertEqual(self.calls(), [])

    def test_removed_checkpoint_flags_are_rejected_by_send_and_wait(self) -> None:
        parse_only = ("import sys; sys.path.insert(0, sys.argv.pop(1)); "
                      "from mux_lane.cli import build_parser; build_parser().parse_args(sys.argv[1:])")
        for command in ("send", "wait"):
            base = [command, "X"] + (["hi"] if command == "send" else [])
            for flag_args in (("--checkpoint-file", "/tmp/f"), ("--checkpoint-pattern", "x"),
                              ("--no-checkpoints",)):
                with self.subTest(command=command, flag=flag_args[0]):
                    try:
                        result = subprocess.run([sys.executable, "-c", parse_only, str(ROOT / "tools/mux/lib"),
                                                 *base, *flag_args], capture_output=True, text=True, timeout=10)
                    except subprocess.TimeoutExpired:
                        self.fail("accepted the removed flag")
                    self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                    self.assertIn("unrecognized arguments", result.stderr)

    def test_send_pastes_then_presses_enter_and_the_wait_reports_the_result(self) -> None:
        record = self.start("lane-w")
        block = record["pane_id"]
        result = self.tmp / "result.md"
        done = self.lane("send", "lane-w", f"work:0.5:{result}:RESULT: done", "--until-file", str(result),
                         "--timeout-min", "1")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("Rex lane lane-w", done.stdout)
        self.assertIn("RESULT: done", done.stdout)
        calls = self.calls()
        paste = next(i for i, call in enumerate(calls) if call[:3] == ["api", "call", "block.event"])
        self.assertEqual(json.loads(calls[paste][3])["event"],
                         {"type": "paste", "payload": {"text": f"work:0.5:{result}:RESULT: done"}})
        self.assertEqual(calls[paste + 1], ["send-key", "-b", block, "enter"])
        self.assertTrue(any(call[:1] == ["events"] for call in calls), "the wait follows Rex's events")

    def test_a_permission_dialog_wakes_the_wait_at_once_with_its_text(self) -> None:
        self.start("lane-b")
        result = self.tmp / "result.md"
        began = time.monotonic()
        done = self.lane("send", "lane-b", "block:Allow rm -rf build?", "--until-file", str(result),
                         "--timeout-min", "5")
        self.assertLess(time.monotonic() - began, 10, "no RESUME_MS delay before a dialog is reported")
        self.assertIn("settled: blocked", done.stdout)
        self.assertIn("permission: Allow rm -rf build?", done.stdout)
        refused = self.lane("send", "lane-b", "more", "--no-wait")
        self.assertIn("is waiting on a dialog, nothing was sent", refused.stdout + refused.stderr)
        self.assertIn("Allow rm -rf build?", refused.stdout + refused.stderr)

    def test_a_harness_error_ends_the_wait_as_failed(self) -> None:
        self.start("lane-p", kind="pi", model="openai-codex/gpt-6.1-sol")
        result = self.tmp / "result.md"
        done = self.lane("send", "lane-p", "error:insufficient balance", "--until-file", str(result),
                         "--timeout-min", "1")
        self.assertIn("settled on a harness error", done.stdout)
        self.assertIn("insufficient balance", done.stdout)

    def test_a_multi_line_prompt_is_one_paste_then_one_enter(self) -> None:
        record = self.start("lane-l")
        text = "first line\nsecond line"
        sent = self.lane("send", "lane-l", text, "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        calls = self.calls()
        pastes = [i for i, call in enumerate(calls) if call[:3] == ["api", "call", "block.event"]]
        self.assertEqual(len(pastes), 1)
        self.assertEqual(json.loads(calls[pastes[0]][3])["event"]["payload"]["text"], text)
        self.assertEqual([call for call in calls[pastes[0]:] if call[0] == "send-key"],
                         [["send-key", "-b", record["pane_id"], "enter"]])

    def test_a_prompt_that_shows_nothing_is_reported_as_a_timeout(self) -> None:
        self.start("lane-d", mode="deaf")
        sent = self.lane("send", "lane-d", "hello", "--no-wait", **constants({"mux_lane.backend_rex.SUBMIT_S": 0.4}))
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("showed no activity (timeout)", sent.stdout)

    def test_a_silent_harness_that_exits_on_its_prompt_is_seen_at_once(self) -> None:
        self.start("lane-s", kind="codex", mode="silent")
        began = time.monotonic()
        sent = self.lane("send", "lane-s", "exit", "--no-wait")
        self.assertLess(time.monotonic() - began, 30, "not the 60 s submission timeout")
        self.assertNotIn("showed no activity", sent.stdout + sent.stderr)

    def _assert_polling_fallback(
        self,
        name: str,
        *,
        expected_reason: str,
        max_elapsed: float | None = None,
        **extra_env: str,
    ) -> None:
        """Hold the fake work behind a gate until the wait logs its no-events fallback so the fake
        cannot finish during submit() and short-circuit file_wait() (#126)."""
        self.start(name)
        result = self.tmp / f"{name}.md"
        working, gate = self.tmp / f"{name}.working", self.tmp / f"{name}.gate"
        log = self.lanes / f"{name}/.meta/log"
        began = time.monotonic()
        waiting = subprocess.Popen(
            [sys.executable, str(LANE), "send", name,
             f"hold:{working}:{gate}:{result}:RESULT: done", "--until-file", str(result), "--timeout-min", "1"],
            env=self.env(**extra_env),
            text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True,
        )
        self.addCleanup(lambda: [stream.close() for stream in (waiting.stdout, waiting.stderr) if stream])
        self.addCleanup(hygiene.end_group, waiting)
        self.wait_until(
            lambda: waiting.poll() is not None or (log.exists() and "no Rex events" in log.read_text()),
            timeout=20,
        )
        logged = log.read_text() if log.exists() else ""
        if "no Rex events" not in logged:
            detail = "".join(waiting.communicate(timeout=5)) if waiting.poll() is not None else ""
            self.assertIn("no Rex events", logged, detail)
        gate.touch()
        out, err = waiting.communicate(timeout=40)
        self.assertEqual(waiting.returncode, 0, out + err)
        self.assertIn("RESULT: done", out, err)
        if max_elapsed is not None:
            self.assertLess(time.monotonic() - began, max_elapsed)
        logged = log.read_text()
        self.assertIn("no Rex events", logged)
        self.assertIn(expected_reason, logged)

    def test_an_event_stream_that_carries_nothing_falls_back_to_polling(self) -> None:
        self._assert_polling_fallback(
            "lane-v",
            expected_reason="rex events carried nothing",
            max_elapsed=40,
            FAKE_REX_EVENTS_HANG="1",
            **constants({"mux_rex.provider.STREAM_READY_S": 0.6}),
        )

    def test_an_event_stream_that_ends_mid_wait_falls_back_to_polling(self) -> None:
        self._assert_polling_fallback(
            "lane-u",
            expected_reason="rex events ended (the server went away?)",
            FAKE_REX_EVENTS_DIE_AFTER="0.3",
        )

    def test_close_on_done_closes_the_coordinators_own_lane(self) -> None:
        record = self.start("lane-c")
        result = self.tmp / "result.md"
        done = self.lane("send", "lane-c", f"work:0.5:{result}:RESULT: done", "--until-file", str(result),
                         "--timeout-min", "1", "--close-on-done")
        self.assertIn("--close-on-done: lane-c: pane", done.stdout, done.stderr)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])

    def test_a_replacement_by_the_same_caller_exits_5_and_another_callers_does_not(self) -> None:
        """Each caller's armed wait keeps its own marker beside the lane's assignment record (#234 B4): another
        caller's new wait leaves it running; the same caller's replaces it (exit 5, not a lane result)."""
        self.start("lane-p")
        result = self.tmp / "lane-p.md"
        sent = self.lane("send", "lane-p", f"work:60:{result}:RESULT: done", "--until-file", str(result), "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        meta = self.lanes / "lane-p" / ".meta"

        def wait(caller: str) -> subprocess.Popen[str]:
            proc = subprocess.Popen([sys.executable, str(LANE), "wait", "lane-p", "--timeout-min", "1"],
                                    env=self.env(REX_BLOCK=caller), text=True, stdout=subprocess.PIPE,
                                    stderr=subprocess.PIPE, start_new_session=True)
            self.addCleanup(hygiene.end_group, proc)
            self.addCleanup(lambda: [stream.close() for stream in (proc.stdout, proc.stderr) if stream])
            log = self.lanes / "lane-p/.meta/log"
            self.assertTrue(self.wait_until(lambda: f"armed lane=lane-p timeout=1min pid={proc.pid}" in log.read_text(),
                                            timeout=30), f"the wait of {caller} never armed")
            return proc
        first = wait(CALLER)
        other = wait("block:99-other")
        time.sleep(0.5)
        self.assertIsNone(first.poll(), "another caller's wait replaced this one")
        for caller, proc in ((CALLER, first), ("block:99-other", other)):  # one marker each
            marker = meta / f"wait-{caller}.pid"
            self.assertTrue(marker.exists(), caller)
            self.assertEqual(json.loads(marker.read_text())["pid"], proc.pid)
        third = wait(CALLER)
        out, err = first.communicate(timeout=30)
        self.assertEqual(first.returncode, 5, out + err)
        self.assertIn("replaced by a newer", out)
        self.assertIsNone(other.poll(), "the same caller's replacement stopped another caller's wait")
        self.assertIsNone(third.poll())

    def test_harness_exit_and_closed_block_end_the_wait_as_gone(self) -> None:
        record = self.start("lane-g")
        result = self.tmp / "result.md"
        done = self.lane("send", "lane-g", "exit", "--until-file", str(result), "--timeout-min", "1")
        self.assertIn("its pane exited or was closed", done.stdout, done.stderr)
        screen = self.screen(record["pane_id"])
        self.assertIn("fake shell", screen)
        self.assertIn("\x1b]7501;state=clear", screen)
        self.assertIn("exited (0)", (self.lanes / "lane-g/.meta/log").read_text())
        # A block closed by hand while the wait runs.
        record = self.start("lane-q")
        sent = self.lane("send", "lane-q", f"work:60:{result}:RESULT: done", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        waiting = subprocess.Popen([sys.executable, str(LANE), "wait", "lane-q", "--until-file", str(result),
                                    "--timeout-min", "1"], env=self.env(), text=True, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, start_new_session=True)
        self.addCleanup(hygiene.end_group, waiting)  # the wait and its rex events
        before = len(self.calls())
        # The wait runs: its pid file (the caller's, beside the lane's assignment record: #234 B4) and its event
        # stream are there.
        self.assertTrue(self.wait_until(lambda: any((self.lanes / "lane-q" / ".meta").glob("wait-*.pid"))
                                        and any(call[:1] == ["events"] for call in self.calls()[before:]),
                                        timeout=30), "the wait never started")
        time.sleep(0.3)
        subprocess.run([str(self.bin / "rex"), "block", "close", record["pane_id"]], env=self.env(), check=True)
        out, err = waiting.communicate(timeout=60)
        self.assertIn("its pane exited or was closed", out, err)

    def test_without_rex_events_the_wait_polls(self) -> None:
        self._assert_polling_fallback(
            "lane-n",
            expected_reason="rex events ended at once",
            FAKE_REX_NO_EVENTS="1",
        )

    def test_watch_reports_every_lane_that_finishes_in_the_same_second(self) -> None:
        results = {}
        for name in ("lane-x", "lane-y"):
            self.start(name)
            results[name] = self.tmp / f"{name}.md"
        # Both write their result at the same instant and settle once both are written (two agents
        # woken at one instant may write more than the coalescing second apart on a loaded machine; that later
        # result is the next watch's news, test_a_result_after_the_watch_ended_is_reported_by_the_next_one).
        finish = time.time() + 3
        for name, other in (("lane-x", "lane-y"), ("lane-y", "lane-x")):
            sent = self.lane("send", name, f"both:{finish}:{results[other]}:{results[name]}:RESULT: done",
                             "--until-file", str(results[name]), "--no-wait")
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        done = self.lane("watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground")
        self.assertEqual(done.stdout.count("ends with 'RESULT: done'"), 2, done.stdout + done.stderr)
        self.assertIn("lane-x", done.stdout)
        self.assertIn("lane-y", done.stdout)
        # The missed-result incident: one output with both, a summary of both; the coordinator reads only one.
        # Same-second events in any order: their order is not a contract (it flaked once in the gate).
        self.assertIn("Summary (2 events):\n", done.stdout)
        summary = done.stdout.split("Summary (2 events):\n", 1)[1]
        rows = summary.splitlines()[:2]
        for name in ("lane-x", "lane-y"):
            self.assertEqual(sum(row.startswith(f"  {name}: result 'RESULT: done' (lane ") for row in rows), 1,
                             done.stdout)
        self.assertIn("Pending unacked: none\n", done.stdout)
        self.assertIn("watch: Rex lane lane-x:", (self.lanes / "lane-x/.meta/log").read_text())
        self.assertNotIn("watch: Rex lane lane-x:", (self.lanes / "lane-y/.meta/log").read_text())
        self.assertEqual(self.lane("result", "lane-x").returncode, 0)
        self.start("lane-w")  # a working lane beside it
        sent = self.lane("send", "lane-w", f"work:60:{self.tmp / 'lane-w.md'}:RESULT: done", "--until-file",
                         str(self.tmp / "lane-w.md"), "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        before = len(self.calls())
        refused = self.lane("watch", "lane-y", "lane-w", "--timeout-min", "1", "--foreground")
        self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
        self.assertIn("not armed (not a lane result)", refused.stdout)
        self.assertIn("lane-y: 'RESULT: done' told", refused.stdout)
        self.assertNotIn("lane-x:", refused.stdout)
        self.assertRegex(refused.stdout, r"Then re-arm: lane watch (lane-y )?lane-w --timeout-min 1\n")
        self.assertEqual(self.calls()[before:], [], "the preflight asks Rex nothing (#167: no in-lane check either)")
        self.assertFalse(watch_marker(self.lanes, "lane-w").exists())
        rows = {row["lane"]: row for row in json.loads(self.lane("status", "--json").stdout)}
        self.assertIn("RESULT UNACKED", rows["lane-y"]["marks"])
        self.assertNotIn("RESULT UNACKED", rows["lane-x"]["marks"])

    def test_a_result_after_the_watch_ended_is_reported_by_the_next_one(self) -> None:
        # Each lane's delivery is its own (the per-lane cursor): a later result is news for the next watch.
        results = {}
        for name in ("lane-x", "lane-y"):
            self.start(name)
            results[name] = self.tmp / f"{name}.md"
        # lane-y finishes only once its gate exists: after the first watch has ended.
        working, gate = self.tmp / "lane-y.working", self.tmp / "lane-y.gate"
        for name, prompt in (("lane-x", f"work:0.3:{results['lane-x']}:RESULT: done"),
                             ("lane-y", f"hold:{working}:{gate}:{results['lane-y']}:RESULT: done")):
            sent = self.lane("send", name, prompt, "--until-file", str(results[name]), "--no-wait")
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        first = self.lane("watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground")
        self.assertIn("Rex lane lane-x", first.stdout)
        self.assertNotIn("Rex lane lane-y", first.stdout)
        # Not acknowledged yet: the re-arm exits 2 at once, naming it, with no Rex call.
        before = len(self.calls())
        refused = self.lane("watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground")
        self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
        self.assertIn("lane watch: not armed (not a lane result)", refused.stdout)
        self.assertIn("read it with lane result lane-x", refused.stdout)
        self.assertRegex(refused.stdout, r"Then re-arm: lane watch (lane-x )?lane-y --timeout-min 1\n")
        # No Rex call: the preflight makes none, and only `start` asks for the caller's lane (#167).
        self.assertEqual(self.calls()[before:], [])
        self.assertEqual(self.lane("result", "lane-x").returncode, 0)  # read: acknowledged
        gate.touch()
        second = self.lane("watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground")
        self.assertIn("Rex lane lane-y", second.stdout, second.stderr)
        self.assertNotIn("Rex lane lane-x", second.stdout)

    def test_a_later_result_with_the_same_text_is_still_news(self) -> None:
        # A delivered "RESULT: done" does not hide the next send's identical one (delivery is per send).
        self.start("lane-e")
        first, second = self.tmp / "first.md", self.tmp / "second.md"
        done = self.lane("send", "lane-e", f"work:0.5:{first}:RESULT: done", "--until-file", str(first),
                         "--timeout-min", "1")
        self.assertIn("RESULT: done", done.stdout, done.stderr)
        sent = self.lane("send", "lane-e", f"work:0.5:{second}:RESULT: done", "--until-file", str(second),
                         "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        # The fake writes the result before it reports done/idle. Wait for both so the watch starts settled.
        self.assertTrue(
            self.wait_until(
                lambda: second.exists() and any(
                    row["lane"] == "lane-e" and row["state"] in ("idle", "done")
                    for row in json.loads(self.lane("status", "--json", timeout=5.0).stdout)
                ),
                timeout=10.0,
            ),
            "lane-e did not write the second result and settle",
        )
        watched = self.lane("watch", "lane-e", "--timeout-min", "1", "--foreground")
        self.assertIn(f"{second} ends with 'RESULT: done'", watched.stdout, watched.stderr)
        self.assertIn("Summary (1 event):\n  lane-e: result 'RESULT: done' (lane ", watched.stdout)
        self.assertIn("Re-arm: nothing left to watch", watched.stdout)  # it settled with its result



class WatchDeliveryCorrectnessRexTest(LaneRexTestCase):
    """Delivered.state & judge() precedence, watch replacement, 1 stream left,
    partial overlap refusal, foreign coordinator isolation, and staged result handoff on Rex."""

    def wait_until(self, predicate, timeout: float = 15.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.05)
        return predicate()

    def sent(self, lane: str) -> dict:
        return json.loads((self.lanes / f"{lane}.sent").read_text())

    def events(self, lane: str) -> list[dict]:
        path = self.lanes / f"{lane}.events"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def test_rex_live_gap_replay_and_rearm_matrix(self) -> None:
        # 1) Result told while working -> re-armed watch -> lane settles -> exactly one "settled"
        self.start("lane-gap")
        gate1 = self.tmp / "gate-1"
        r1 = self.tmp / "gap-1.md"
        sent = self.lane("send", "lane-gap", f"early:{gate1}:{r1}:RESULT: done", "--until-file", str(r1), "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        first = self.lane("watch", "lane-gap", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        self.assertIn("ends with 'RESULT: done' (lane working)", first.stdout)
        self.assertEqual(self.sent("lane-gap")["delivered"]["state"], "working")
        self.assertTrue((self.lanes / "lane-gap.seen").exists())
        self.assertEqual(self.lane("result", "lane-gap").returncode, 0)  # read: the watch arms again
        # Re-arm watch while still working, then release gate -> exactly one "settled"
        second = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-gap", "--foreground", "--timeout-min", "0.5"],
                                  env=self.env(), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.addCleanup(hygiene.end_group, second)
        self.assertTrue(self.wait_until(lambda: watch_marker(self.lanes, "lane-gap").exists()))
        time.sleep(0.2)
        self.assertIsNone(second.poll(), "watch should wait while lane-gap is still working")
        gate1.write_text("settle")
        out2, err2 = second.communicate(timeout=30)
        self.assertEqual(second.returncode, 0, out2 + err2)
        self.assertIn("Rex lane lane-gap settled:", out2)
        self.assertIn("settled", self.sent("lane-gap").get("reported", []))
        # 2) Re-arm after "settled" was told, its result acknowledged: nothing can end it, exit 2
        third = self.lane("watch", "lane-gap", "--foreground", "--timeout-min", "0.02")
        self.assertEqual(third.returncode, 2, third.stdout + third.stderr)
        self.assertIn("lane-gap settled with a result you acknowledged", third.stdout)
        # 3) New result SHA -> reported normally
        r1.write_text("updated\nRESULT: done v2\n")
        fourth = self.lane("watch", "lane-gap", "--foreground", "--timeout-min", "0.2")
        self.assertEqual(fourth.returncode, 0, fourth.stdout + fourth.stderr)
        self.assertIn("ends with 'RESULT: done v2' (lane idle)", fourth.stdout)
        self.assertEqual(self.sent("lane-gap")["delivered"]["state"], "idle")
        # 4) Result told while idle -> re-arm -> refused until acknowledged, then nothing left
        fifth = self.lane("watch", "lane-gap", "--foreground", "--timeout-min", "0.02")
        self.assertEqual(fifth.returncode, 2, fifth.stdout + fifth.stderr)
        self.assertIn("lane-gap: 'RESULT: done v2' told", fifth.stdout)
        self.assertEqual(self.lane("result", "lane-gap").returncode, 0)
        sixth = self.lane("watch", "lane-gap", "--foreground", "--timeout-min", "0.02")
        self.assertEqual(sixth.returncode, 2, sixth.stdout + sixth.stderr)
        self.assertIn("settled with a result you acknowledged", sixth.stdout)
        # 5) Result told while working, lane already settled BEFORE re-arm -> "settled" at once
        self.start("lane-now")
        gate2 = self.tmp / "gate-2"
        r2 = self.tmp / "gap-2.md"
        sent2 = self.lane("send", "lane-now", f"early:{gate2}:{r2}:RESULT: done", "--until-file", str(r2), "--no-wait")
        self.assertEqual(sent2.returncode, 0, sent2.stdout + sent2.stderr)
        told2 = self.lane("watch", "lane-now", "--foreground", "--timeout-min", "0.5")
        self.assertIn("ends with 'RESULT: done' (lane working)", told2.stdout)
        self.assertEqual(self.lane("result", "lane-now").returncode, 0)
        gate2.write_text("settle")
        # Wait until lane-now is idle before re-arming
        self.assertTrue(self.wait_until(
            lambda: json.loads(self.lane("status", "--json").stdout)[1]["state"] in ("idle", "done")
            or any(row["lane"] == "lane-now" and row["state"] in ("idle", "done")
                   for row in json.loads(self.lane("status", "--json").stdout)),
            timeout=10.0,
        ))
        began = time.monotonic()
        at_once = self.lane("watch", "lane-now", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(at_once.returncode, 0, at_once.stdout + at_once.stderr)
        self.assertLess(time.monotonic() - began, 5.0)
        self.assertIn("Rex lane lane-now settled:", at_once.stdout)
        # 6) Legacy .sent (no delivered.state) -> re-arm -> silent
        self.start("lane-leg")
        r3 = self.tmp / "leg.md"
        r3.write_text("RESULT: done\n")
        sha3 = hashlib.sha256(r3.read_bytes()).hexdigest()
        rec3 = self.record("lane-leg")
        rec3["result_file"] = str(r3)
        (self.lanes / "lane-leg/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "lane-leg/.meta/lane.json").write_text(json.dumps(rec3))
        (self.lanes / "lane-leg.sent").write_text(json.dumps({
            "v": 2, "time": time.time() - 5.0, "send": 1, "file": str(r3),
            "delivered": {"event": 2, "via": "watch", "line": "RESULT: done", "sha256": sha3},
        }))
        (self.lanes / "lane-leg.seen").write_text(sha3)
        legacy = self.lane("watch", "lane-leg", "--foreground", "--timeout-min", "0.02")
        self.assertIn("no event from lane-leg", legacy.stdout)

    def test_rex_watch_replacement_superset_one_stream_partial_overlap_foreign_and_staged_result(self) -> None:
        self.start("lane-a")
        self.start("lane-b")
        self.start("lane-c")
        r_a, r_b = self.tmp / "ra.md", self.tmp / "rb.md"
        self.lane("send", "lane-a", f"work:60:{r_a}:RESULT: done", "--until-file", str(r_a), "--no-wait")
        self.lane("send", "lane-b", f"work:60:{r_b}:RESULT: done", "--until-file", str(r_b), "--no-wait")
        # Watch 1 on lane-a
        w1 = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "--foreground", "--timeout-min", "1"],
                              env=self.env(), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.addCleanup(hygiene.end_group, w1)
        self.assertTrue(self.wait_until(lambda: watch_marker(self.lanes, "lane-a").exists()))
        rec1 = json.loads(watch_marker(self.lanes, "lane-a").read_text())
        self.assertEqual((rec1["pid"], rec1["lanes"], rec1["by"]), (w1.pid, ["lane-a"], CALLER))
        # Superset re-arm on lane-a + lane-b -> replaces w1 cleanly, exactly 1 rex events stream left
        w2 = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                               "--timeout-min", "1"], env=self.env(), stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True)
        self.addCleanup(hygiene.end_group, w2)
        out1, err1 = w1.communicate(timeout=15)
        self.assertEqual(w1.returncode, 5, out1 + err1)  # REPLACED_EXIT
        self.assertIn("not a lane result", out1.lower())
        self.assertTrue(self.wait_until(lambda: watch_marker(self.lanes, "lane-a").exists()
                                        and json.loads(watch_marker(self.lanes, "lane-a").read_text())["pid"] == w2.pid))
        def one_stream() -> bool:
            streams = [cmd for cmd in hygiene.carrying(str(self.tmp)).values() if "events --all --json" in cmd]
            return len(streams) == 1
        self.assertTrue(self.wait_until(one_stream, timeout=5.0),
                        f"expected 1 rex events stream: {hygiene.carrying(str(self.tmp))}")
        # Partial overlap by same coordinator (lane-b + lane-c) -> exit 1 with exact `lane watch` union command
        partial = self.lane("watch", "lane-b", "lane-c", "--foreground", "--timeout-min", "0.1")
        self.assertEqual(partial.returncode, 1, partial.stdout + partial.stderr)
        self.assertIn("not a lane result", partial.stderr.lower())
        self.assertIn("lane watch lane-a lane-b lane-c", partial.stderr)
        self.assertIsNone(w2.poll(), "partial overlap must not stop w2")
        # Two different coordinators -> no replacement
        other = self.lane("watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.02",
                          REX_BLOCK="block:99-other")
        self.assertEqual(other.returncode, 0, other.stdout + other.stderr)
        self.assertIsNone(w2.poll(), "different coordinator must never replace w2")
        hygiene.end_group(w2)
        for stream in (w2.stdout, w2.stderr):
            if stream:
                stream.close()
        # Replaced watch with a staged result -> new watch reports it once; old watch exits 5 with "not a lane result"
        self.start("lane-s")
        r_s = self.tmp / "rs.md"
        self.lane("send", "lane-s", f"work:0.1:{r_s}:RESULT: done", "--until-file", str(r_s), "--no-wait")
        self.assertTrue(self.wait_until(r_s.exists, timeout=10.0))
        staged_flag = self.tmp / "rex-staged.flag"
        pause_bin = self.tmp / "lane"
        pause_bin.write_text(
            f"#!{sys.executable}\n"
            f"import pathlib, sys, time\n"
            f"sys.path.insert(0, {str(ROOT / 'tools/mux/lib')!r}); sys.dont_write_bytecode = True\n"
            f"from mux_lane import cli, ctx, watching\n"
            f"ctx.LAUNCHER_BACKEND, ctx.TOOL = 'rex', 'lane'\n"
            f"real_watch = watching.watch\n"
            f"def paused_watch(lanes, mins):\n"
            f"    res = real_watch(lanes, mins)\n"
            f"    pathlib.Path({str(staged_flag)!r}).write_text('staged')\n"
            f"    time.sleep(30)\n"
            f"    return res\n"
            f"watching.watch = paused_watch\n"
            f"sys.exit(cli.main())\n"
        )
        pause_bin.chmod(0o755)
        old_staged = subprocess.Popen(
            [str(pause_bin), "watch", "lane-s", "--foreground", "--timeout-min", "0.5"],
            env=self.env(), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        self.addCleanup(hygiene.end_group, old_staged)
        self.assertTrue(self.wait_until(staged_flag.exists, timeout=10.0), "old Rex watch never staged result")
        new_watch = self.lane("watch", "lane-s", "lane-c", "--foreground", "--timeout-min", "0.3")
        old_out, old_err = old_staged.communicate(timeout=15)
        self.assertEqual(old_staged.returncode, 5, old_out + old_err)
        self.assertIn("not a lane result", old_out.lower())
        self.assertNotIn("ends with 'RESULT: done'", old_out)
        self.assertEqual(new_watch.returncode, 0, new_watch.stdout + new_watch.stderr)
        self.assertEqual(new_watch.stdout.count("ends with 'RESULT: done'"), 1, new_watch.stdout)
        evs = self.events("lane-s")
        self.assertTrue(any(row["ev"] == "ended" and row.get("reason") == "not_delivered"
                            and row.get("kind") == "result" for row in evs), evs)
        self.assertEqual(len([row for row in evs if row["ev"] == "result"]), 1, evs)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
