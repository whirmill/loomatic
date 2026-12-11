#!/usr/bin/env python3
"""Herdr's event bus in the helpers: herdr_events, herdr-lane --until-file and herdr-service waits.

A fake Herdr server listens on a temporary Unix socket and speaks the
events.subscribe protocol (newline-delimited JSON); fake herdr CLIs answer the
rest. No live Herdr is touched.
"""
from __future__ import annotations

import importlib.util
import json
import os
import signal
import socket
import subprocess
import sys
import threading
import time
import unittest
import unittest.mock
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
LANE = ROOT / "herdr/bin/herdr-lane"
LANEGUARD = ROOT / "herdr/plugins/laneguard/laneguard.py"
SERVICE = ROOT / "herdr/bin/herdr-service"
spec = importlib.util.spec_from_file_location("herdr_events", ROOT / "herdr/lib/herdr_events.py")
events = importlib.util.module_from_spec(spec)
sys.modules["herdr_events"] = events  # dataclasses and typing resolve it there
spec.loader.exec_module(events)
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
import test_herdr_service as service_fakes  # noqa: E402  (module import: its tests are not re-run here)
from fake_mux_fixtures import FAKE_HERDR_EVENTS, owner_env, temporary_directory  # noqa: E402


class FakeServer:
    """Accepts subscriptions, records them and pushes events to every subscriber."""

    def __init__(self, path: Path, refuse: str | None = None) -> None:
        self.path, self.refuse = path, refuse
        self.requests: list[dict] = []
        self.clients: list[socket.socket] = []
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(str(path))
        self.server.listen()
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self) -> None:
        while True:
            try:
                conn, _ = self.server.accept()
            except OSError:
                return
            buffer = b""
            while b"\n" not in buffer:
                chunk = conn.recv(65536)
                if not chunk:
                    break
                buffer += chunk
            request = json.loads(buffer.split(b"\n")[0] or b"{}")
            self.requests.append(request)
            if self.refuse:
                conn.sendall((json.dumps({"id": request.get("id"), "error": {"code": self.refuse}}) + "\n").encode())
                conn.close()
                continue
            conn.sendall((json.dumps({"id": request.get("id"), "result": {"type": "subscription_started"}}) + "\n").encode())
            self.clients.append(conn)

    def wait_subscribers(self, count: int, seconds: float = 10) -> None:
        deadline = time.monotonic() + seconds
        while len(self.clients) < count and time.monotonic() < deadline:
            time.sleep(0.02)
        if len(self.clients) < count:
            raise AssertionError(f"{len(self.clients)} subscribers, expected {count}")

    def emit(self, event: str, **data: object) -> None:
        for conn in list(self.clients):
            try:
                conn.sendall((json.dumps({"event": event, "data": data}) + "\n").encode())
            except OSError:
                self.clients.remove(conn)
                conn.close()

    def subscriptions(self, index: int = -1) -> list[dict]:
        return self.requests[index]["params"]["subscriptions"]

    def close(self) -> None:
        for conn in self.clients:
            conn.close()
        self.server.close()


class Base(unittest.TestCase):
    def setUp(self) -> None:
        # Unix socket paths are short (104 bytes on macOS): keep the directory near /tmp.
        self.tmp = temporary_directory("ev-", dir="/tmp" if Path("/tmp").is_dir() else None)
        self.base = Path(self.tmp.name)
        self.sock = self.base / "h.sock"
        self.calls = self.base / "calls.log"
        self.server: FakeServer | None = None

    def tearDown(self) -> None:
        if self.server:
            self.server.close()
        self.tmp.cleanup()

    def lines(self) -> list[str]:
        return self.calls.read_text().splitlines() if self.calls.exists() else []

    def wait_for(self, condition, seconds: float = 10) -> None:
        deadline = time.monotonic() + seconds
        while not condition() and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(condition(), "condition never held")


class ModuleTests(Base):
    def test_subscribe_then_events_and_timeouts(self) -> None:
        self.server = FakeServer(self.sock)
        with events.Subscription([{"type": "pane.exited"}], path=self.sock) as sub:
            self.assertEqual(self.server.subscriptions(), [{"type": "pane.exited"}])
            self.assertIsNone(sub.next(0.05))
            self.server.wait_subscribers(1)
            self.server.emit("pane_exited", pane_id="w1:p2", workspace_id="w1")
            event = sub.next(5)
            self.assertEqual(event["event"], "pane_exited")
            self.assertEqual(events.pane_of(event), "w1:p2")
        self.assertEqual(events.pane_of({"event": "pane_updated", "data": {"pane": {"pane_id": "w1:p3"}}}), "w1:p3")

    def test_refusal_missing_socket_and_dropped_stream_are_unavailable(self) -> None:
        self.server = FakeServer(self.sock, refuse="unknown_method")
        with self.assertRaisesRegex(events.EventsUnavailable, "unknown_method"):
            events.Subscription([{"type": "pane.exited"}], path=self.sock)
        with self.assertRaises(events.EventsUnavailable):
            events.Subscription([], path=self.base / "missing.sock")
        self.server.close()
        self.sock.unlink()
        self.server = FakeServer(self.sock)
        sub = events.Subscription([], path=self.sock)
        self.server.wait_subscribers(1)
        self.server.clients[0].close()
        with self.assertRaises(events.EventsUnavailable):
            sub.next(5)
        sub.close()

    def test_a_waker_ends_a_wait_at_once_and_the_stream_still_delivers(self) -> None:
        # The Waker a watch's remote workers set (mux_lane.events): a held Herdr stream ends next() at once, as
        # RexStream does, instead of the watch falling back to a short tick.
        from test_herdr_lane import lane_module
        waker = lane_module("events").Waker()
        self.addCleanup(waker.close)
        self.server = FakeServer(self.sock)
        with events.Subscription([{"type": "pane.exited"}], path=self.sock) as sub:
            sub.wake_on(waker)
            self.server.wait_subscribers(1)
            threading.Timer(0.2, waker.set).start()
            started = time.monotonic()
            self.assertIsNone(sub.next(20))
            self.assertLess(time.monotonic() - started, 5)
            self.assertIsNone(sub.next(0.05))  # cleared: the next wait waits again
            self.server.emit("pane_exited", pane_id="w1:p2")
            self.assertEqual(events.pane_of(sub.next(5)), "w1:p2")

    def test_a_held_herdr_stream_takes_the_watch_waker(self) -> None:
        from test_herdr_lane import lane_module
        following = lane_module("following")
        backend = sys.modules["mux_lane.backend_herdr"]
        self.server = FakeServer(self.sock)
        waker = sys.modules["mux_lane.events"].Waker()
        self.addCleanup(waker.close)
        held = following.Held(waker)
        held.unwoken_tick = 2.0
        with unittest.mock.patch.dict(os.environ, {"HERDR_SOCKET_PATH": str(self.sock)}):
            stream, fresh = held.get(backend.HerdrBackend(), ["w1:p2"])
        self.addCleanup(held.close)
        self.assertTrue(fresh)
        self.assertIs(stream.waker, waker)
        self.assertTrue(held.wakes())
        self.assertEqual(held.tick(10), 10)  # the call's tick, not the unwoken one
        self.server.wait_subscribers(1)
        threading.Timer(0.2, waker.set).start()
        started = time.monotonic()
        self.assertIsNone(stream.next(20))
        self.assertLess(time.monotonic() - started, 5)

    def test_check_events_without_the_module_is_events_unavailable(self) -> None:
        # Both backends raise EventsUnavailable (the follower's polling fallback), never RuntimeError.
        from test_herdr_lane import lane_module
        backend = lane_module("backend_herdr")
        with unittest.mock.patch.object(backend, "EVENTS", None), self.assertRaises(backend.EventsUnavailable):
            backend.HerdrBackend().check_events()

    def test_socket_path_prefers_the_session_variable(self) -> None:
        old = os.environ.get("HERDR_SOCKET_PATH")
        try:
            os.environ["HERDR_SOCKET_PATH"] = str(self.sock)
            self.assertEqual(events.socket_path(), self.sock)
        finally:
            if old is None:
                os.environ.pop("HERDR_SOCKET_PATH", None)
            else:
                os.environ["HERDR_SOCKET_PATH"] = old


class LaneEventTests(Base):
    def setUp(self) -> None:
        super().setUp()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        (bin_dir / "herdr").write_text(FAKE_HERDR_EVENTS)
        (bin_dir / "herdr").chmod(0o755)
        self.result = self.base / "result.md"
        self.env = {**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}", "FAKE_LOG": str(self.calls),
                    "FAKE_DIR": str(self.base), "XDG_STATE_HOME": str(self.base / "state"),
                    "HERDR_SOCKET_PATH": str(self.sock), "FAKE_WAIT": "done"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "HERDR_LANE_FILE_BACKSTOP_S", "HERDR_LANE_IDLE_GRACE_S",
                    "HERDR_LANE_CHECKPOINT_BACKSTOP_S", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW"):
            self.env.pop(key, None)
        self.server = FakeServer(self.sock)

    def start(self, *extra: str, **env: str) -> subprocess.Popen[str]:
        return subprocess.Popen([sys.executable, str(LANE), "wait", "lane-e", "--foreground", "--timeout-min", "0.5",
                                 "--until-file", str(self.result), *extra], env={**self.env, **env},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

    def finish(self, process: subprocess.Popen[str]) -> str:
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 0, err)
        return out

    def test_the_result_file_is_read_on_the_lanes_state_change_not_on_a_timer(self) -> None:
        process = self.start(FAKE_WAIT="done")
        self.server.wait_subscribers(1)
        self.assertIn({"type": "pane.agent_status_changed", "pane_id": "w1:p1"}, self.server.subscriptions())
        time.sleep(0.3)  # no event yet: still waiting
        self.assertIsNone(process.poll())
        self.result.write_text("findings\nRESULT: done\n")
        written = time.monotonic()
        self.server.emit("pane_agent_status_changed", pane_id="w9:p9", workspace_id="w9", agent_status="idle")
        time.sleep(0.3)  # another pane's change: the lane is not judged on it
        self.assertIsNone(process.poll())
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="done")
        out = self.finish(process)
        self.assertIn(f"{self.result} ends with 'RESULT: done'. The lane is done.", out)
        # On the lane's own change, not on the checkpoint backstop (15 s, HERDR_LANE_CHECKPOINT_BACKSTOP_S).
        self.assertLess(time.monotonic() - written, 10)
        self.assertFalse([line for line in self.lines() if "--until blocked --timeout 5000" in line], self.lines())

    def test_a_blocked_event_ends_the_wait(self) -> None:
        process = self.start()
        self.server.wait_subscribers(1)
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="blocked")
        self.assertIn("Herdr lane lane-e settled: blocked.", self.finish(process))

    def test_a_lane_already_blocked_when_the_subscription_starts(self) -> None:
        self.assertIn("settled: blocked", self.finish(self.start(FAKE_AGENT_STATUS="blocked")))

    def test_a_pane_that_exits_ends_the_wait_at_once(self) -> None:
        process = self.start()
        self.server.wait_subscribers(1)
        (self.base / "gone").touch()
        self.server.emit("pane_exited", pane_id="w1:p1", workspace_id="w1")
        out = self.finish(process)
        self.assertIn("its pane exited or was closed before", out)
        self.assertIn("close lane-e releases the record", out)

    def test_a_moved_lane_is_followed_to_its_new_pane(self) -> None:
        process = self.start(FAKE_WAIT="idle")
        self.server.wait_subscribers(1)
        (self.base / "pane").write_text("w2:p5")
        self.server.emit("pane_moved", pane_id="w1:p1", workspace_id="w2")
        self.server.wait_subscribers(2)
        self.assertIn({"type": "pane.agent_status_changed", "pane_id": "w2:p5"}, self.server.subscriptions())
        self.result.write_text("RESULT: done\n")
        self.server.emit("pane_agent_status_changed", pane_id="w2:p5", workspace_id="w2", agent_status="idle")
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", self.finish(process))

    def test_a_lane_that_settles_on_an_error_ends_the_wait_at_once(self) -> None:
        screen = self.base / "screen"
        screen.write_text("› Read and follow the brief\n\n■ The 'gpt-5.6-sol' model is not supported when using "
                          "Codex with a ChatGPT account.\n› Ask Codex to do anything\n  gpt-5.6-sol high · ~/w\n")
        process = self.start()
        self.server.wait_subscribers(1)
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="idle")
        out = self.finish(process)
        self.assertIn("Herdr lane lane-e settled on a harness error before", out)
        self.assertIn("is not supported when using Codex with a ChatGPT account", out)
        # Already settled on the error when the wait subscribes: found at once too.
        self.assertIn("settled on a harness error", self.finish(self.start(FAKE_AGENT_STATUS="idle")))

    def test_a_lanes_own_words_and_tool_output_are_no_harness_error(self) -> None:
        # Bare words (forbidden, quota, not available, Error:) ended healthy waits.
        (self.base / "screen").write_text(
            "⎿  Error: connect ECONNREFUSED 127.0.0.1:5432\n"
            "● The endpoint returns 403 Forbidden for anonymous users; checking the fix.\n"
            "⏺ Bash(pnpm test) running in background · quota checks\n"
            "Error from server (Forbidden): pods is forbidden\n"
            "● I'll wait for the build; the API is not available until it starts.\n> \n")
        out = self.finish(self.start(FAKE_AGENT_STATUS="idle", HERDR_LANE_IDLE_GRACE_S="0.5"))
        self.assertIn("has been idle for", out)
        self.assertNotIn("harness error", out)

    def test_a_moved_lane_is_followed_by_the_real_move_payload(self) -> None:
        # herdr 0.9.5 (live, 2026-11-26): data.pane.pane_id is the new ID, previous_pane_id the old one.
        process = self.start(FAKE_WAIT="idle")
        self.server.wait_subscribers(1)
        (self.base / "pane").write_text("w2:p5")
        self.server.emit("pane_moved", pane={"pane_id": "w2:p5", "workspace_id": "w2"}, previous_pane_id="w1:p1",
                         previous_workspace_id="w1", type="pane_moved")
        self.server.wait_subscribers(2)
        self.assertIn({"type": "pane.agent_status_changed", "pane_id": "w2:p5"}, self.server.subscriptions())
        self.result.write_text("RESULT: done\n")
        self.server.emit("pane_agent_status_changed", pane_id="w2:p5", workspace_id="w2", agent_status="idle")
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", self.finish(process))

    def test_another_panes_exit_does_not_end_the_wait(self) -> None:
        process = self.start()
        self.server.wait_subscribers(1)
        self.server.emit("pane_closed", pane_id="w1:p7", workspace_id="w1")
        time.sleep(0.4)
        self.assertIsNone(process.poll())
        self.result.write_text("RESULT: done\n")
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="idle")
        self.assertIn("ends with 'RESULT: done'", self.finish(process))

    def test_a_quiet_lane_without_a_result_wakes_after_the_grace(self) -> None:
        (self.base / "screen").write_text("● Waiting for the build to finish\n> \n")
        started = time.monotonic()
        out = self.finish(self.start(FAKE_AGENT_STATUS="idle", HERDR_LANE_IDLE_GRACE_S="0.5"))
        self.assertLess(time.monotonic() - started, 20)
        self.assertIn("has been idle for 0.00833333 min without a RESULT: line", out)
        self.assertIn("its screen ends with '>'", out)
        self.assertIn(f"re-arm with herdr-lane wait lane-e --until-file {self.result}", out)

    def pane_tree(self, delay: float = 2.2) -> subprocess.Popen[str]:
        """A fake pane: its shell, a harness below it, and the background shell running `sleep` that the
        harness starts `delay` s after itself (0: with it, like an MCP server or startup helper)."""
        tree = subprocess.Popen(["sh", "-c", f"sh -c 'sleep {delay}; sh -c \"sleep 60; :\"; :'; :"],
                                start_new_session=True)
        (self.base / "shell_pid").write_text(str(tree.pid))
        self.addCleanup(lambda: (os.killpg(tree.pid, signal.SIGKILL), tree.wait()) if tree.poll() is None else None)
        time.sleep(delay + 0.3)  # the job shell runs
        return tree

    def sent_now(self) -> None:
        sent = self.base / "state/herdr-lane/lane-e.sent"
        sent.parent.mkdir(parents=True, exist_ok=True)
        sent.write_text(json.dumps({"time": time.time() - 1}))

    def test_a_lane_idle_on_its_own_background_job_keeps_the_wait(self) -> None:
        (self.base / "screen").write_text("⏺ gh pr checks --watch running in the background\n> \n")
        self.sent_now()
        tree = self.pane_tree()  # started after the send: this turn's job
        process = self.start(FAKE_AGENT_STATUS="idle", HERDR_LANE_IDLE_GRACE_S="0.5", HERDR_LANE_JOB_MIN_S="0",
                             HERDR_LANE_HARNESS_GRACE_S="1")
        time.sleep(2.5)  # five grace periods
        self.assertIsNone(process.poll())
        log = (self.base / "state/herdr-lane/lane-e.log").read_text()
        self.assertIn("idle on its own background job pid ", log)
        self.assertIn("(sh, sleep): still waiting", log)
        self.assertEqual(log.count("idle on its own background job"), 1)  # logged once per job
        self.assertIn("herdr pane process-info --pane w1:p1", self.lines())
        os.killpg(tree.pid, signal.SIGKILL)  # the job ends: the grace runs out from its last sighting
        tree.wait()
        out = self.finish(process)
        self.assertIn("has been idle for 0.00833333 min without a RESULT: line", out)
        self.assertIn("without a background job of its own", out)
        self.assertIn("herdr-lane read lane-e", out)

    def test_an_idle_lane_on_its_own_job_is_noticed_once_after_the_bound(self) -> None:
        """A stray job no longer holds the wait to its timeout: past HERDR_LANE_JOB_NOTICE_S a job
        notice (exit 4, like a checkpoint) names the job and its age, once per send; the lane is left as is."""
        (self.base / "screen").write_text("⏺ npm run dev running in the background\n> \n")
        self.sent_now()
        tree = self.pane_tree()
        env = {"FAKE_AGENT_STATUS": "idle", "HERDR_LANE_IDLE_GRACE_S": "0.5", "HERDR_LANE_JOB_MIN_S": "0",
               "HERDR_LANE_HARNESS_GRACE_S": "1", "HERDR_LANE_JOB_NOTICE_S": "1"}
        process = self.start(**env)
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 4, out + err)
        self.assertRegex(out, r"Herdr lane lane-e: JOB NOTICE: idle for 0 min on its own background job pid \d+ "
                              r"\(sh, sleep\), running 0 min, without a RESULT: line in ")
        self.assertIn(f"re-arm with herdr-lane wait lane-e --until-file {self.result}", out)
        sent = json.loads((self.base / "state/herdr-lane/lane-e.sent").read_text())
        self.assertEqual(sent["reported"], ["idle-on-job"])
        process = self.start(**env, FAKE_RESUME="timeout")  # re-armed on the still idle lane: no second notice
        time.sleep(2.5)
        self.assertIsNone(process.poll())
        os.killpg(tree.pid, signal.SIGKILL)
        tree.wait()
        self.assertIn("without a background job of its own", self.finish(process))

    def test_a_plain_wait_keeps_waiting_while_the_idle_lane_runs_its_own_job(self) -> None:
        """Without --until-file an idle lane on its own job is not settled: no `settled: idle`
        at each idle; it settles once the job ends and the grace runs out."""
        self.sent_now()
        tree = self.pane_tree()
        process = subprocess.Popen([sys.executable, str(LANE), "wait", "lane-e", "--foreground", "--timeout-min", "0.5"],
                                   env={**self.env, "FAKE_AGENT_STATUS": "idle", "HERDR_LANE_IDLE_GRACE_S": "0.5",
                                        "HERDR_LANE_JOB_MIN_S": "0", "HERDR_LANE_HARNESS_GRACE_S": "1"},
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        time.sleep(2.5)
        self.assertIsNone(process.poll())
        self.assertIn("idle on its own background job pid ", (self.base / "state/herdr-lane/lane-e.log").read_text())
        os.killpg(tree.pid, signal.SIGKILL)
        tree.wait()
        self.assertIn("Herdr lane lane-e settled: idle.", self.finish(process))

    def test_a_shell_started_with_the_harness_or_too_young_is_no_own_job(self) -> None:
        tree = self.pane_tree(delay=0)  # started with its harness: an MCP server or startup helper
        self.sent_now()
        started = time.monotonic()
        self.assertIn("has been idle for", self.finish(self.start(
            FAKE_AGENT_STATUS="idle", HERDR_LANE_IDLE_GRACE_S="0.5", HERDR_LANE_JOB_MIN_S="0",
            HERDR_LANE_HARNESS_GRACE_S="1")))
        self.assertLess(time.monotonic() - started, 10)
        os.killpg(tree.pid, signal.SIGKILL)
        tree.wait()
        # Started later but younger than HERDR_LANE_JOB_MIN_S (a status line, a hook): no job either.
        self.pane_tree()
        self.assertIn("has been idle for", self.finish(self.start(
            FAKE_AGENT_STATUS="idle", HERDR_LANE_IDLE_GRACE_S="0.5", HERDR_LANE_JOB_MIN_S="600",
            HERDR_LANE_HARNESS_GRACE_S="1")))

    def test_a_job_started_before_the_last_send_still_counts(self) -> None:
        """A lane starts its watch, the coordinator sends an addendum; the watch is still its job."""
        tree = self.pane_tree()
        time.sleep(1.1)
        (self.base / "state/herdr-lane").mkdir(parents=True, exist_ok=True)
        (self.base / "state/herdr-lane/lane-e.sent").write_text(json.dumps({"time": time.time()}))  # after the job
        process = self.start(FAKE_AGENT_STATUS="idle", HERDR_LANE_IDLE_GRACE_S="0.5", HERDR_LANE_JOB_MIN_S="0",
                             HERDR_LANE_HARNESS_GRACE_S="1")
        time.sleep(2)
        self.assertIsNone(process.poll())
        self.assertIn("idle on its own background job pid ", (self.base / "state/herdr-lane/lane-e.log").read_text())
        os.killpg(tree.pid, signal.SIGKILL)
        tree.wait()
        self.assertIn("without a background job of its own", self.finish(process))

    def test_working_again_within_the_grace_keeps_waiting(self) -> None:
        process = self.start(HERDR_LANE_IDLE_GRACE_S="1", HERDR_LANE_FILE_BACKSTOP_S="0.2")
        self.server.wait_subscribers(1)
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="idle")
        time.sleep(0.5)
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="working")
        time.sleep(1.2)
        self.assertIsNone(process.poll())  # a background job, not a stop
        self.result.write_text("RESULT: done\n")
        self.assertIn("ends with 'RESULT: done'", self.finish(process))

    def test_the_backstop_finds_a_result_without_any_event(self) -> None:
        process = self.start(HERDR_LANE_FILE_BACKSTOP_S="0.3", FAKE_WAIT="done")
        self.server.wait_subscribers(1)
        self.result.write_text("RESULT: BLOCKED need a decision\n")
        self.assertIn("ends with 'RESULT: BLOCKED need a decision'", self.finish(process))

    def checkpoint(self, text: str) -> None:
        path = self.base / "state/herdr-lane/lane-e.checkpoints"
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("a") as handle:
            handle.write(json.dumps({"time": "t", "pane": "w1:p1", "text": text}) + "\n")

    def plain(self, *extra: str, **env: str) -> subprocess.Popen[str]:
        """A wait without --until-file: the settle or a checkpoint ends it."""
        return subprocess.Popen([sys.executable, str(LANE), "wait", "lane-e", "--foreground", "--timeout-min", "0.5",
                                 *extra], env={**self.env, **env}, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                text=True)

    def test_without_a_result_file_a_checkpoint_ends_the_wait_and_the_lane_works_on(self) -> None:
        self.checkpoint("before this wait")
        process = self.plain(HERDR_LANE_CHECKPOINT_BACKSTOP_S="0.2")
        self.server.wait_subscribers(1)
        time.sleep(0.5)
        self.assertIsNone(process.poll())  # the earlier checkpoint is the baseline
        self.checkpoint("night lanes may be released")
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 4, err)
        self.assertIn("Herdr lane lane-e: CHECKPOINT night lanes may be released (still working); "
                      "re-arm: herdr-lane wait lane-e.", out)
        self.assertFalse([line for line in self.lines() if line.startswith("herdr agent wait lane-e --timeout")])

    def test_without_a_result_file_the_settle_still_ends_the_wait(self) -> None:
        process = self.plain()
        self.server.wait_subscribers(1)
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="working")
        time.sleep(0.2)
        self.assertIsNone(process.poll())
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="idle")
        self.assertIn("Herdr lane lane-e settled: idle.", self.finish(process))
        self.assertIn("settled: done", self.finish(self.plain(FAKE_AGENT_STATUS="done")))
        # --no-checkpoints: the plain `herdr agent wait` of before, no subscription.
        subscribed = len(self.server.requests)
        self.assertIn("settled: done", self.finish(self.plain("--no-checkpoints")))
        self.assertEqual(len(self.server.requests), subscribed)
        self.assertIn("herdr agent wait lane-e --timeout 30000", self.lines())

    def test_a_checkpoint_is_also_read_on_a_state_change(self) -> None:
        process = self.start(HERDR_LANE_CHECKPOINT_BACKSTOP_S="60")
        self.server.wait_subscribers(1)
        self.checkpoint("pick a port")
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="working")
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 4, err)
        self.assertIn(f"CHECKPOINT pick a port (still working); re-arm: herdr-lane wait lane-e --until-file {self.result}.",
                      out)

    def test_without_the_event_bus_it_polls_as_before(self) -> None:
        self.server.close()
        self.sock.unlink()
        self.server = FakeServer(self.sock, refuse="unknown_method")
        process = self.start()
        self.wait_for(lambda: any("--until blocked --timeout 5000" in line for line in self.lines()))
        self.result.write_text("RESULT: done\n")
        self.assertIn("ends with 'RESULT: done'", self.finish(process))
        log = (self.base / "state/herdr-lane/lane-e.log").read_text()
        self.assertIn("no Herdr events (events.subscribe refused (unknown_method)); polling the result file", log)


class WatchEventTests(Base):
    """`herdr-lane watch` on Herdr's event bus: one subscription for every local lane."""

    def setUp(self) -> None:
        super().setUp()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        (bin_dir / "herdr").write_text(FAKE_HERDR_EVENTS)
        (bin_dir / "herdr").chmod(0o755)
        self.states = self.base / "state/herdr-lane"
        self.states.mkdir(parents=True)
        self.env = {**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}", "FAKE_LOG": str(self.calls),
                    "FAKE_DIR": str(self.base), "XDG_STATE_HOME": str(self.base / "state"),
                    "HERDR_SOCKET_PATH": str(self.sock), "HERDR_LANE_IDLE_GRACE_S": "600"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "HERDR_LANE_FILE_BACKSTOP_S",                     "HERDR_LANE_CHECKPOINT_BACKSTOP_S", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW", "HERDR_LANE_WATCH_POLL_S"):
            self.env.pop(key, None)
        self.server = FakeServer(self.sock)
        for lane, pane in (("lane-a", "w1:p1"), ("lane-b", "w1:p2")):
            (self.base / f"pane-{lane}").write_text(pane)
            (self.states / f"{lane}.lane").write_text(json.dumps({"pane_id": pane, "result_file": str(self.file(lane))}))
            (self.states / f"{lane}.sent").write_text(json.dumps({"time": time.time() - 5}))

    def file(self, lane: str) -> Path:
        return self.base / f"result-{lane}.md"

    def watch(self, **env: str) -> subprocess.Popen[str]:
        return subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                                 "--timeout-min", "0.5"], env={**self.env, **env}, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, text=True)

    def finish(self, process: subprocess.Popen[str], code: int = 0) -> str:
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, code, out + err)
        return out

    def agent_gets(self) -> int:
        return sum(line.startswith("herdr agent get") for line in self.lines())

    def test_one_subscription_and_the_lane_judged_on_its_event(self) -> None:
        process = self.watch()
        self.server.wait_subscribers(1)
        subscribed = self.server.subscriptions()
        for pane in ("w1:p1", "w1:p2"):
            self.assertIn({"type": "pane.agent_status_changed", "pane_id": pane}, subscribed)
        self.assertIn({"type": "pane.moved"}, subscribed)
        time.sleep(0.5)  # the states read once more after subscribing
        gets = self.agent_gets()
        time.sleep(1.2)  # no event: no polling of the lanes' states
        self.assertEqual(self.agent_gets(), gets)
        self.assertIsNone(process.poll())
        self.file("lane-b").write_text("RESULT: done\n")
        self.server.emit("pane_agent_status_changed", pane_id="w1:p2", workspace_id="w1", agent_status="idle")
        out = self.finish(process)
        self.assertIn(f"Herdr lane lane-b: {self.file('lane-b')} ends with 'RESULT: done' (lane idle).", out)
        self.assertNotIn("lane-a:", out)
        self.assertIn("Re-arm: herdr-lane watch lane-a --timeout-min 0.5", out)  # lane-b settled with it
        self.assertEqual(len(self.server.requests), 1)
        self.assertFalse(any("ps -A" in line for line in self.lines()))

    def test_two_lanes_that_finish_in_the_same_second_are_reported_together(self) -> None:
        """The wake on one lane drains the next second's events and reads every lane again."""
        process = self.watch()
        self.server.wait_subscribers(1)
        time.sleep(0.5)  # the states read once more after subscribing
        self.file("lane-a").write_text("RESULT: done\n")
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="idle")
        time.sleep(0.3)  # the other lane, a moment later: within the same second
        self.file("lane-b").write_text("RESULT: done, too\n")
        self.server.emit("pane_agent_status_changed", pane_id="w1:p2", workspace_id="w1", agent_status="idle")
        out = self.finish(process)
        self.assertIn(f"Herdr lane lane-a: {self.file('lane-a')} ends with 'RESULT: done'", out)
        self.assertIn(f"Herdr lane lane-b: {self.file('lane-b')} ends with 'RESULT: done, too'", out)
        self.assertEqual(out.count("\nRe-arm: "), 1)
        self.assertIn("Summary (2 events):", out)
        self.assertEqual(len(self.server.requests), 1)
        for lane in ("lane-a", "lane-b"):  # both delivered, neither acknowledged
            self.assertEqual(json.loads((self.states / f"{lane}.sent").read_text())["delivered"]["via"], "watch")
        process = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.02"], env=self.env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True)
        self.assertIn("not armed (not a lane result): 2 result(s)", self.finish(process, 2))
        subprocess.run([sys.executable, str(LANE), "ack", "lane-a", "lane-b"], env=self.env, check=True,
                       capture_output=True, timeout=30)
        process = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.02"], env=self.env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True)
        # Acknowledged: it arms again (lane-b's result came while it still looked working: its settle is due).
        self.assertIn("Herdr watch: no event from lane-a, lane-b", self.finish(process))

    def test_a_result_written_between_a_watch_and_its_rearm_is_reported_by_the_next_one(self) -> None:
        """lane-b finishes after the watch that reported lane-a exited and before the coordinator
        re-arms. laneguard, seeing no wait armed, tells the user; the re-armed watch still reports it, since
        the coordinator was told nothing."""
        process = self.watch()
        self.server.wait_subscribers(1)
        time.sleep(0.5)
        self.file("lane-a").write_text("RESULT: done\n")
        self.server.emit("pane_agent_status_changed", pane_id="w1:p1", workspace_id="w1", agent_status="idle")
        out = self.finish(process)
        self.assertIn("Herdr lane lane-a:", out)
        self.assertNotIn("lane-b:", out)
        self.assertFalse((self.states / "lane-b.watch").exists())  # nothing waits on lane-b now
        self.file("lane-b").write_text("RESULT: done\n")
        (self.base / "status-lane-b").write_text("idle")
        event = {"event": "pane_agent_status_changed",
                 "data": {"pane_id": "w1:p2", "workspace_id": "w1", "agent_status": "idle"}}
        guard = subprocess.run([sys.executable, str(LANEGUARD)], capture_output=True, text=True, timeout=30,
                               env={**self.env, "HERDR_BIN_PATH": str(self.base / "bin/herdr"),
                                    "HERDR_LANE_BIN": str(LANE), "HERDR_PLUGIN_STATE_DIR": str(self.base / "plugin"),
                                    "HERDR_LANEGUARD_SETTLE_S": "0", "HERDR_PLUGIN_EVENT_JSON": json.dumps(event)})
        self.assertEqual(guard.returncode, 0, guard.stderr)
        self.assertTrue(any("notification show Lane lane-b has a result nobody is waiting for" in line
                            for line in self.lines()))
        subprocess.run([sys.executable, str(LANE), "ack", "lane-a"], env=self.env, check=True, capture_output=True,
                       timeout=30)  # the coordinator read lane-a's
        process = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.1"], env=self.env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True)
        out = self.finish(process)
        self.assertIn(f"Herdr lane lane-b: {self.file('lane-b')} ends with 'RESULT: done'", out)
        self.assertNotIn("lane-a:", out)  # delivered by the first watch
        self.assertEqual(json.loads((self.states / "lane-b.sent").read_text())["delivered"]["via"], "watch")

    def test_the_backstop_finds_a_result_and_a_checkpoint_without_an_event(self) -> None:
        process = self.watch(HERDR_LANE_CHECKPOINT_BACKSTOP_S="0.3")
        self.server.wait_subscribers(1)
        with (self.states / "lane-a.checkpoints").open("a") as handle:
            handle.write(json.dumps({"time": "t", "pane": "w1:p1", "text": "pick a port"}) + "\n")
        out = self.finish(process, 4)
        self.assertIn("Herdr lane lane-a: CHECKPOINT pick a port (still working).", out)
        process = self.watch(HERDR_LANE_FILE_BACKSTOP_S="0.3")
        self.wait_for(lambda: len(self.server.requests) >= 2)
        self.file("lane-a").write_text("RESULT: BLOCKED need a decision\n")
        self.assertIn("ends with 'RESULT: BLOCKED need a decision'", self.finish(process))

    def test_a_blocked_event_a_moved_pane_and_a_gone_pane(self) -> None:
        process = self.watch()
        self.server.wait_subscribers(1)
        (self.base / "pane-lane-a").write_text("w2:p7")
        self.server.emit("pane_moved", pane={"pane_id": "w2:p7", "workspace_id": "w2"}, previous_pane_id="w1:p1")
        self.server.wait_subscribers(2)  # followed to its new pane
        self.assertIn({"type": "pane.agent_status_changed", "pane_id": "w2:p7"}, self.server.subscriptions())
        self.server.emit("pane_agent_status_changed", pane_id="w2:p7", workspace_id="w2", agent_status="blocked")
        out = self.finish(process)
        self.assertIn("Herdr lane lane-a is blocked (a dialog or question)", out)
        process = self.watch()
        self.wait_for(lambda: len(self.server.requests) >= 3)  # earlier subscribers may be pruned meanwhile
        time.sleep(0.2)
        (self.base / "gone-lane-b").touch()
        self.server.emit("pane_closed", pane_id="w1:p2", workspace_id="w1")
        out = self.finish(process)
        self.assertIn("Herdr lane lane-b: no agent in its pane (its harness exited or the pane closed)", out)
        self.assertNotIn("lane-a", out.splitlines()[0])

    def test_quiet_and_settled_after_the_grace_once_per_send(self) -> None:
        (self.states / "lane-b.lane").write_text(json.dumps({"pane_id": "w1:p2"}))  # no result file
        (self.base / "screen").write_text("● Waiting for review\n> \n")
        (self.base / "status-lane-a").write_text("idle")
        (self.base / "status-lane-b").write_text("idle")
        # A grace longer than the second a wake waits for the other lanes' news (COALESCE_S).
        out = self.finish(self.watch(HERDR_LANE_IDLE_GRACE_S="2"))
        self.assertIn("Herdr lane lane-b settled: idle, with no background job of its own", out)
        self.assertNotIn("lane-a", out.split("Re-arm")[0])  # still within its grace when lane-b settled
        out = self.finish(self.watch(HERDR_LANE_IDLE_GRACE_S="2"))
        self.assertIn(f"Herdr lane lane-a has been idle for 0.0333333 min without a RESULT: line in "
                      f"{self.file('lane-a')} and without a background job of its own; its screen ends with '>'", out)
        self.assertNotIn("lane-b settled", out)  # reported once per send
        process = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.03"], env={**self.env, "HERDR_LANE_IDLE_GRACE_S": "2"},
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertIn("Herdr watch: no event from lane-a, lane-b in 0.03 min", self.finish(process))

    def test_a_lane_idle_on_its_own_job_gets_one_notice(self) -> None:
        tree = subprocess.Popen(["sh", "-c", "sh -c 'sleep 1.2; sh -c \"sleep 60; :\"; :'; :"], start_new_session=True)
        self.addCleanup(lambda: (os.killpg(tree.pid, signal.SIGKILL), tree.wait()) if tree.poll() is None else None)
        (self.base / "shell_pid").write_text(str(tree.pid))
        time.sleep(1.5)
        (self.base / "status-lane-a").write_text("idle")
        env = {"HERDR_LANE_JOB_MIN_S": "0", "HERDR_LANE_HARNESS_GRACE_S": "1", "HERDR_LANE_JOB_NOTICE_S": "1"}
        out = self.finish(self.watch(**env), 4)  # only a notice: the lanes keep going, like a checkpoint
        self.assertRegex(out, r"Herdr lane lane-a: JOB NOTICE: idle for 0 min on its own background job pid \d+ "
                              r"\(sh, sleep\), running 0 min, without a RESULT: line in ")
        self.assertIn("idle on its own background job pid ", (self.states / "lane-a.log").read_text())
        process = subprocess.Popen([sys.executable, str(LANE), "watch", "lane-a", "lane-b", "--foreground",
                                    "--timeout-min", "0.04"], env={**self.env, **env}, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True)
        self.assertIn("Herdr watch: no event from lane-a, lane-b", self.finish(process))  # once per send

    def test_without_the_event_bus_it_polls_and_logs_it_once(self) -> None:
        self.server.close()
        self.sock.unlink()
        self.server = FakeServer(self.sock, refuse="unknown_method")
        process = self.watch(HERDR_LANE_WATCH_POLL_S="0.2")
        self.wait_for(lambda: self.agent_gets() >= 6)  # polled
        self.file("lane-a").write_text("RESULT: done\n")
        self.assertIn("ends with 'RESULT: done'", self.finish(process))
        log = (self.states / "lane-a.log").read_text()
        self.assertEqual(log.count("watch: no Herdr events (events.subscribe refused (unknown_method)); polling every "
                                   "0.2 s"), 1)


class ServiceEventTests(Base):
    def setUp(self) -> None:
        super().setUp()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        for name, body in (("herdr", service_fakes.FAKE_HERDR), ("herdr-lane", service_fakes.FAKE_LANE),
                           ("ps", service_fakes.FAKE_PS)):
            (bin_dir / name).write_text(body)
            (bin_dir / name).chmod(0o755)
        self.state = self.base / "state.json"
        self.state.write_text(json.dumps({"panes": {}, "created": []}))
        self.env = {**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}", "FAKE_STATE": str(self.state),
                    "FAKE_LOG": str(self.calls), "XDG_STATE_HOME": str(self.base / "xdg"),
                    "HERDR_SOCKET_PATH": str(self.sock)}
        self.server = FakeServer(self.sock)

    def tool(self, *args: str, **env: str) -> subprocess.Popen[str]:
        return subprocess.Popen([sys.executable, str(SERVICE), *args], env={**self.env, **env},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

    def typed(self, start: str) -> bool:
        """`start` typed this command into the pane (`<pane> <command>; `: inside the runner, before `always`)."""
        pane, command = start.split(" ", 1)
        return any(line.startswith(f"pane run {pane} ") and f" -- {command.removesuffix('; ')} }} always " in line
                   for line in self.lines())

    def set_foreground(self, pane: str, pids: list[int]) -> None:
        state = json.loads(self.state.read_text())
        state["panes"][pane]["fg"] = pids
        self.state.write_text(json.dumps(state))

    def test_ready_on_the_first_output_match(self) -> None:
        process = self.tool("start", "web", "--cwd", "/tmp", "--ready", "Listening", "--", "npm", "run", "dev")
        self.server.wait_subscribers(1)
        self.assertIn({"type": "pane.output_matched", "pane_id": "w1:p1", "source": "recent",
                       "match": {"type": "regex", "value": "Listening"}}, self.server.subscriptions())
        self.wait_for(lambda: self.typed("w1:p1 npm run dev; "))
        self.server.emit("pane.output_matched", pane_id="w1:p1", matched_line="Listening on :3000")
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 0, err)
        self.assertIn("started web", out)
        self.assertFalse([line for line in self.lines() if line.startswith("pane wait-output")])

    def test_a_pattern_that_matches_the_command_line_is_reported(self) -> None:
        process = self.tool("start", "web", "--cwd", "/tmp", "--ready", "dev", "--", "npm", "run", "dev")
        self.server.wait_subscribers(1)
        self.wait_for(lambda: self.typed("w1:p1 npm run dev; "))
        self.server.emit("pane.output_matched", pane_id="w1:p1", matched_line="❯ npm run dev")
        _, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 1)
        self.assertIn("matched the command line itself", err)

    def test_a_service_that_exits_before_ready_is_reported_at_once(self) -> None:
        process = self.tool("start", "api", "--cwd", "/tmp", "--ready", "ready", "--timeout-s", "20", "--", "./serve")
        self.server.wait_subscribers(1)
        self.wait_for(lambda: self.typed("w1:p1 ./serve; "))
        self.wait_for(lambda: json.loads(self.state.read_text())["panes"]["w1:p1"]["fg"] == [101])
        before = self.lines().count("pane process-info --pane w1:p1")
        self.server.emit("pane_updated", pane={"pane_id": "w1:p1"})  # busy: the command runs
        self.wait_for(lambda: self.lines().count("pane process-info --pane w1:p1") > before)
        self.set_foreground("w1:p1", [])
        self.server.emit("pane_updated", pane={"pane_id": "w1:p1"})
        started = time.monotonic()
        _, err = process.communicate(timeout=30)
        self.assertLess(time.monotonic() - started, 10)
        self.assertEqual(process.returncode, 1)
        self.assertIn("api exited before it was ready", err)
        self.assertIn("port 8000 already in use", err)

    def test_stop_checks_the_pane_only_when_it_changes(self) -> None:
        start = self.tool("start", "web", "--cwd", "/tmp", "--", "sleep", "9")
        start.communicate(timeout=30)
        self.assertEqual(start.returncode, 0)
        process = self.tool("stop", "web", FAKE_STUBBORN="1")
        self.server.wait_subscribers(1)
        self.wait_for(lambda: "pane send-keys w1:p1 ctrl+c" in self.lines())
        count = lambda: self.lines().count("pane process-info --pane w1:p1")
        sent = self.lines().index("pane send-keys w1:p1 ctrl+c")
        self.wait_for(lambda: self.lines()[sent + 1:].count("pane process-info --pane w1:p1") >= 2)
        before = count()
        time.sleep(0.7)  # a polling stop would query process-info again during this quiet period
        self.assertEqual(count(), before)
        self.set_foreground("w1:p1", [])
        self.server.emit("pane_updated", pane={"pane_id": "w1:p1"})
        out, err = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 0, err)
        self.assertIn("web: stopped, pane w1:p1 closed", out)
        self.assertGreater(count(), before)


# The suite process for the fakes' guards, for this module's tests only (a worker shares os.environ across modules).
OWNER = unittest.mock.patch.dict(os.environ, owner_env())


def setUpModule() -> None:
    OWNER.start()
    hygiene.install()


def tearDownModule() -> None:
    OWNER.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
