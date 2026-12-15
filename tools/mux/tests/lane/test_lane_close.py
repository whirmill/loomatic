#!/usr/bin/env python3
"""lane close: release, close --wait and --close-on-done, the claim, the lane's mux-jobs."""
from __future__ import annotations

import contextlib
import json
import os
import signal
import stat
import subprocess
import sys
import time
import types
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import temporary_directory  # noqa: E402
from test_lane_core import LifecycleTestCase, ROOT, lane_events, lane_module, no_auto_prune, wait_for  # noqa: E402


class LifecycleCloseTests(LifecycleTestCase):
    """close: what it closes, waits for, verifies and leaves."""

    def test_start_and_close_leave_a_foreign_empty_reservation_untouched(self) -> None:
        result = self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd),
                               FAKE_RECORD_HOOK="reserve:empty")
        self.assertIn("tab_create_failed", result.stderr)
        path = self.base / "xdg/lane/lane-r.lane"
        self.assertEqual(path.read_bytes(), b"")
        self.assertIn("empty or unreadable", self.run_tool("close", "lane-r").stdout)
        self.assertEqual(path.read_bytes(), b"")
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertFalse(path.with_suffix(".released").exists())

    def test_close_only_recorded_idle_lanes_and_verify_release(self) -> None:
        self.run_tool("start", "lane-c", "--kind", "claude", "--cwd", str(self.cwd))
        self.run_tool("start", "lane-w", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        result = self.run_tool("close", "lane-c", "lane-w", "coordinator")
        self.assertEqual(result.returncode, 1)
        self.assertIn("lane-c: pane w1:p2 closed and released", result.stdout)
        self.assertIn("lane-w: still working", result.stdout)
        self.assertIn("coordinator: not started by lane start", result.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator", "lane-w"])
        self.assertFalse(any("tab close" in line for line in self.calls.read_text().splitlines()))

    def test_a_gone_pane_with_a_pane_carrying_its_label_names_herdr_s_close(self) -> None:
        # The Herdr side of test_lane_rex_close's: the label is no proof, the user closes it with herdr's own.
        started = self.run_tool("start", "lane-l", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stderr)
        state = json.loads(self.state.read_text())
        state["panes"] = [p for p in state["panes"] if p.get("agent") != "lane-l"]
        state["panes"].append({"pane_id": "w1:p9", "tab_id": "w1:t9", "workspace_id": "w1", "label": "lane-l"})
        self.state.write_text(json.dumps(state))
        done = self.run_tool("close", "lane-l")
        self.assertEqual(done.returncode, 1)
        self.assertIn("pane(s) w1:p9 carry its label", done.stdout)
        self.assertIn("close it yourself (herdr pane close <id>)", done.stdout)
        self.assertTrue((self.base / "xdg/lane/lane-l.lane").exists())

    def test_start_begins_a_lanes_history_and_close_ends_it(self) -> None:
        directory = self.base / "xdg/lane"
        directory.mkdir(parents=True)
        # An earlier lane of that name, closed: its send marker is stale, its events an earlier incarnation.
        (directory / "lane-h.sent").write_text(json.dumps({"time": 1.0, "send": 1}))
        (directory / "lane-h.events").write_text(json.dumps({"seq": 1, "t": 1.0, "ev": "send"}) + "\n")
        result = self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((directory / "lane-h.sent").exists())
        rows = [json.loads(line) for line in (directory / "lane-h.events").read_text().splitlines()]
        self.assertEqual([(row["seq"], row["ev"]) for row in rows], [(1, "send"), (2, "start")])
        self.assertEqual((rows[1]["pane"], rows[1]["coordinator"], rows[1]["kind"], rows[1]["cwd"], rows[1]["by"]),
                         ("w1:p2", "w1:p1", "claude", str(self.cwd.resolve()), "w1:p1"))
        generation = self.record("lane-h")["generation"]
        self.assertRegex(generation, r"^[0-9a-f]{16}$")
        self.assertEqual(rows[1]["generation"], generation)
        self.assertEqual(self.run_tool("close", "lane-h").returncode, 0)
        last = json.loads((directory / "lane-h.events").read_text().splitlines()[-1])
        self.assertEqual((last["ev"], last["pane"], last["released"], last["generation"]),
                         ("close", "w1:p2", True, generation))
        marker_file = directory / "lane-h.released"
        marker = json.loads(marker_file.read_text())
        self.assertGreaterEqual(marker.pop("released_at"), rows[1]["started"])
        self.assertEqual(marker, {"v": 1, "lane": "lane-h", "pane_id": "w1:p2", "machine": None,
                                  "generation": generation})
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertNotEqual(self.record("lane-h")["generation"], generation)
        self.assertEqual(json.loads(marker_file.read_text())["generation"], generation)  # historical, not a new proof

    def test_close_starts_the_daily_auto_prune_in_the_background_unless_opted_out(self) -> None:
        directory = self.base / "xdg/lane"
        old = directory / "old-a"
        (old / "nested").mkdir(parents=True)
        (old / "nested/result.md").write_text("RESULT: done\n")
        when = time.time() - 30 * 86_400
        for path in (old / "nested/result.md", old / "nested", old):
            os.utime(path, (when, when))
        (directory / "old-a.released").write_text(json.dumps({"v": 1, "lane": "old-a", "generation": "g1",
                                                               "pane_id": "w1:p7", "machine": None,
                                                               "released_at": time.time() - 20 * 86_400}))
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(self.run_tool("close", "lane-h").returncode, 0)  # opted out (LANE_AUTO_PRUNE=0)
        self.assertFalse((directory / ".auto-prune").exists())
        self.assertTrue(old.is_dir())
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        closed = self.run_tool("close", "lane-h", LANE_AUTO_PRUNE="1")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertTrue(wait_for(directory / ".auto-prune/log"), "close started no background prune")
        self.assertFalse(os.path.lexists(old))
        log = (directory / ".auto-prune/log").read_text().splitlines()
        self.assertEqual(len(log), 1)
        self.assertIn("removed 1", log[0])
        self.assertIn("old-a", log[0])
        # Within the day, a later close starts nothing: the stamp holds.
        stamp = (directory / ".auto-prune/stamp").stat().st_mtime_ns
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(self.run_tool("close", "lane-h", LANE_AUTO_PRUNE="1").returncode, 0)
        time.sleep(0.5)
        self.assertEqual((directory / ".auto-prune/stamp").stat().st_mtime_ns, stamp)
        self.assertEqual(len((directory / ".auto-prune/log").read_text().splitlines()), 1)

    def test_close_wait_closes_a_lane_once_it_stops_working(self) -> None:
        self.run_tool("start", "lane-w", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        refused = self.run_tool("close", "lane-w")
        self.assertIn("lane-w: still working; stop it, or close it with lane close lane-w --wait", refused.stdout)
        late = self.run_tool("close", "lane-w", "--wait", "--timeout-min", "0.01", FAKE_SETTLE="timeout")
        self.assertEqual(late.returncode, 1)
        self.assertIn("lane-w: still working after 0.01 min; stop it before closing", late.stdout)
        closed = self.run_tool("close", "lane-w", "--wait")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertIn("lane-w: pane w1:p2 closed and released", closed.stdout)
        self.assertIn("herdr agent wait lane-w --until idle --until done --until blocked --until unknown --timeout 600000", self.calls.read_text())

    def test_close_force_closes_a_working_lane_and_its_history_records_forced(self) -> None:
        self.run_tool("start", "lane-w", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        refused = self.run_tool("close", "lane-w")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--wait", refused.stdout)
        self.assertIn("--force", refused.stdout)
        self.assertIn("lane-w", [p["label"] for p in self.panes()])
        forced = self.run_tool("close", "lane-w", "--force")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("lane-w: pane w1:p2 closed and released (--force)", forced.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])
        self.assertFalse((self.base / "xdg/lane/lane-w.lane").exists())
        self.assertTrue((self.base / "xdg/lane/lane-w.released").exists())  # released as a normal close
        last = lane_events(self.base / "xdg/lane", "lane-w")[-1]
        self.assertEqual((last["ev"], last["released"], last.get("forced")), ("close", True, True))
        self.assertIn("forced (--force)", self.run_tool("history", "lane-w").stdout)
        # A normal close records no `forced`.
        self.run_tool("start", "lane-i", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(self.run_tool("close", "lane-i").returncode, 0)
        self.assertNotIn("forced", lane_events(self.base / "xdg/lane", "lane-i")[-1])

    def test_an_unknown_lane_is_refused_without_force_and_wait_needs_a_known_state(self) -> None:
        # #159: a live harness whose state is unknown (no report, nothing read off its screen) may still work.
        self.run_tool("start", "lane-u", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="unknown")
        refused = self.run_tool("close", "lane-u")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("lane-u: its state is unknown", refused.stdout)
        self.assertIn("lane close lane-u --wait", refused.stdout)
        self.assertIn("--force", refused.stdout)
        self.assertEqual(self.calls_of("pane close"), [])
        late = self.run_tool("close", "lane-u", "--wait", "--timeout-min", "0.01")
        self.assertEqual(late.returncode, 1, late.stdout + late.stderr)
        self.assertIn("lane-u: its state is still unknown after 0.01 min", late.stdout)
        # A known settled state only, within what is left of the bound.
        self.assertRegex(self.calls.read_text(),
                         r"herdr agent wait lane-u --until idle --until done --until blocked --timeout \d+\n")
        self.assertEqual(self.calls_of("pane close"), [])
        settled = self.run_tool("close", "lane-u", "--wait", FAKE_UNKNOWN_SETTLES="idle")
        self.assertEqual(settled.returncode, 0, settled.stdout + settled.stderr)
        self.assertIn("lane-u: pane w1:p2 closed and released", settled.stdout)
        self.assertNotIn("forced", lane_events(self.base / "xdg/lane", "lane-u")[-1])
        self.run_tool("start", "lane-v", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="unknown")
        forced = self.run_tool("close", "lane-v", "--force")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("closed and released (--force)", forced.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])

    def test_close_wait_refuses_replacement_with_the_same_pane(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        result = self.run_tool("close", "lane-r", "--wait", FAKE_RECORD_HOOK="wait:replace")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("start record changed", result.stdout)
        self.assertEqual(self.record("lane-r")["generation"], "foreign-generation")
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertFalse((self.base / "xdg/lane/lane-r.released").exists())

    def test_close_wait_follows_a_named_pane_through_a_layout_move(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        result = self.run_tool("close", "lane-r", "--wait", FAKE_SETTLE="move")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(self.calls_of("pane close"), ["herdr pane close w2:p4"])
        marker = json.loads((self.base / "xdg/lane/lane-r.released").read_text())
        self.assertEqual(marker["pane_id"], "w1:p2")  # proof identifies the start, not the pane's last layout ID

    def test_close_wait_with_removed_record_leaves_pane_and_continues_names_and_prune(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        self.run_tool("start", "lane-next", "--kind", "claude", "--cwd", str(self.cwd))
        stale = self.base / "xdg/lane/stale.log"
        stale.touch()
        os.utime(stale, (1, 1))
        result = self.run_tool("close", "lane-r", "lane-next", "--wait", FAKE_RECORD_HOOK="wait:remove")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("lane-r: its start record is already gone", result.stdout)
        self.assertIn("lane-next: pane w1:p3 closed and released", result.stdout)
        self.assertEqual(self.calls_of("pane close"), ["herdr pane close w1:p3"])
        self.assertFalse(stale.exists())

    def test_close_finalization_preserves_a_replacement_and_checkpoints(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        path = self.base / "xdg/lane/lane-r.checkpoints"
        path.write_text("checkpoints\n")
        result = self.run_tool("close", "lane-r", FAKE_RECORD_HOOK="close:replace")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("start record changed", result.stdout)
        self.assertEqual(self.record("lane-r")["generation"], "foreign-generation")
        self.assertIn("w2:p4", {row["pane_id"] for row in self.panes()})
        self.assertEqual(path.read_text(), "checkpoints\n")
        self.assertFalse(path.with_suffix(".released").exists())
        self.assertEqual([row["ev"] for row in lane_events(path.parent, "lane-r")], ["start"])

    def test_close_finalization_with_removed_record_continues_other_names(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        self.run_tool("start", "lane-next", "--kind", "claude", "--cwd", str(self.cwd))
        result = self.run_tool("close", "lane-r", "lane-next", FAKE_RECORD_HOOK="close:remove")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("already gone", result.stdout)
        self.assertEqual([row["label"] for row in self.panes()], ["coordinator"])
        self.assertFalse((self.base / "xdg/lane/lane-r.released").exists())

    def test_close_claim_does_not_wedge_on_failure_or_process_exit(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        state = lane_module("state")
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}), state.lane_claim("lane-r"):
            result = self.run_tool("close", "lane-r")
            self.assertIn("another start or close owns this lane", result.stdout)
            self.assertEqual(self.calls_of("pane close"), [])
        failed = self.run_tool("close", "lane-r", FAKE_CLOSE="fail")
        self.assertIn("failed (refused)", failed.stdout)
        interrupted = subprocess.run([sys.executable, "-B", "-c",
                                      "import os\nfrom mux_lane.state import lane_claim\n"
                                      "with lane_claim('lane-r') as claimed: os._exit(9 if claimed else 8)"],
                                     env={**self.env, "PYTHONPATH": str(ROOT / "tools/mux/lib")}, timeout=10)
        self.assertEqual(interrupted.returncode, 9)
        self.assertEqual(self.run_tool("close", "lane-r").returncode, 0)

    def test_close_on_done_closes_only_after_result_done(self) -> None:
        self.run_tool("start", "lane-b", "--kind", "claude", "--cwd", str(self.cwd))
        blocked = self.result_file("RESULT: BLOCKED which database?\n")
        kept = self.run_tool("wait", "lane-b", "--until-file", str(blocked), "--close-on-done")
        self.assertIn("--close-on-done: left open", kept.stdout)
        self.assertIn("lane-b", [p["label"] for p in self.panes()])
        self.assertEqual(self.run_tool("result", "lane-b").returncode, 0)  # reading acknowledges it
        done = self.result_file("findings\n**RESULT: done**\n")
        # Claude Code (CLAUDE_CODE_SESSION_ID) waits in the foreground without --foreground.
        closed = self.run_tool("wait", "lane-b", "--until-file", str(done), "--close-on-done")
        self.assertIn("The lane is idle.", closed.stdout)
        self.assertIn("--close-on-done: lane-b: pane w1:p2 closed and released", closed.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])

    def test_close_on_done_never_closes_an_unknown_lane_and_waits_for_a_known_state(self) -> None:
        # #159: an unknown state is not idle; --close-on-done waits for idle, done or blocked, else reports it.
        self.run_tool("start", "lane-u", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="unknown")
        done = self.result_file("findings\nRESULT: done\n")
        kept = self.run_tool("wait", "lane-u", "--until-file", str(done), "--close-on-done")
        self.assertEqual(kept.returncode, 0, kept.stdout + kept.stderr)
        self.assertIn("--close-on-done: left open: its state stayed unknown", kept.stdout)
        self.assertIn("lane close lane-u --wait, or --force", kept.stdout)
        self.assertIn("lane-u", [p["label"] for p in self.panes()])
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.run_tool("result", "lane-u").returncode, 0)  # reading acknowledges it
        again = self.result_file("more findings\nRESULT: done\n")
        closed = self.run_tool("wait", "lane-u", "--until-file", str(again), "--close-on-done",
                               FAKE_UNKNOWN_SETTLES="idle")
        self.assertIn("The lane is idle.", closed.stdout)
        self.assertIn("--close-on-done: lane-u: pane w1:p2 closed and released", closed.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])

    def test_close_on_done_delivers_outcome_but_does_not_close_a_replacement_during_wait(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        path = self.cwd / "result.md"
        result = self.run_tool("wait", "lane-r", "--timeout-min", "0.1", "--until-file", str(path), "--close-on-done",
                               FAKE_RECORD_HOOK="file-wait:replace", FAKE_RESULT_PATH=str(path))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ends with 'RESULT: done'", result.stdout)
        # A different coordinator owns the replacement too; neither its route nor its permission is reopened.
        self.assertIn("start record changed", result.stdout)
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.record("lane-r")["generation"], "foreign-generation")
        self.assertEqual(lane_events(self.base / "xdg/lane", "lane-r")[-1]["ev"], "result")

    def test_another_live_coordinators_lane_is_driven_and_closed_and_status_shows_its_coordinator(self) -> None:
        """#159: the pane that started a lane (its record's `coordinator`) is shown, never a refusal: another pane
        sends to it without a warning or a guard event, and closes it, by hand or with --close-on-done."""
        state = json.loads(self.state.read_text())
        state["panes"].append({"pane_id": "w1:p9", "tab_id": "w1:t9", "workspace_id": "w1", "label": "other",
                               "agent_session": {"value": "other-session"}})
        self.state.write_text(json.dumps(state))
        self.run_tool("start", "lane-o", "--kind", "claude", "--cwd", str(self.cwd), CLAUDE_CODE_SESSION_ID="other-session")
        self.assertEqual(self.record("lane-o")["coordinator"], "w1:p9")
        self.assertEqual(self.run_tool("status", "--json").stdout.strip(), "[]")  # not this caller's lane
        listed = self.run_tool("status", "--all")
        self.assertIn("  coordinator: w1:p9", listed.stdout)
        sent = self.run_tool("send", "lane-o", "hello", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertNotIn("warning", sent.stderr)
        self.assertNotIn("guard", [row["ev"] for row in lane_events(self.base / "xdg/lane", "lane-o")])
        self.assertEqual(self.record("lane-o")["coordinator"], "w1:p9")  # sending never moves it
        checkpoints = self.base / "xdg/lane/lane-o.checkpoints"
        checkpoints.write_text('{"text": "x"}\n')
        closed = self.run_tool("close", "lane-o")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-o: pane w1:p3 closed and released", closed.stdout)
        self.assertFalse(checkpoints.exists())
        self.assertIn("closed pane w1:p3", (self.base / "xdg/lane/lane-o.log").read_text())
        self.run_tool("start", "lane-p", "--kind", "claude", "--cwd", str(self.cwd), CLAUDE_CODE_SESSION_ID="other-session")
        auto = self.run_tool("wait", "lane-p", "--until-file", str(self.result_file("RESULT: done\n")), "--close-on-done")
        self.assertIn("ends with 'RESULT: done'", auto.stdout)
        self.assertIn("--close-on-done: lane-p: pane ", auto.stdout)
        self.assertIn("closed and released", auto.stdout)
        self.assertFalse((self.base / "xdg/lane/lane-p.lane").exists())

    def test_an_orphaned_lane_is_marked_and_closes_freely(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        result = self.result_file("RESULT: done\n")
        self.run_tool("wait", "lane-r", "--until-file", str(result))
        record = self.record("lane-r")
        record["coordinator"] = "w1:p77"  # a coordinator pane that went away
        (self.base / "xdg/lane/lane-r.lane").write_text(json.dumps(record))
        os.utime(result, (time.time() + 5, time.time() + 5))
        (self.base / "xdg/lane/lane-r.sent").write_text(json.dumps({"time": time.time() - 60}))
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertTrue(row["orphaned"])
        self.assertEqual(row["marks"], ["orphaned (coordinator pane w1:p77 gone)", "result unread (no wait armed)"])
        text = self.run_tool("status").stdout
        self.assertIn("[orphaned (coordinator pane w1:p77 gone)]  [result unread (no wait armed)]", text)
        self.assertIn("lane-r: pane w1:p2 closed and released", self.run_tool("close", "lane-r").stdout)



def detached_sleep(seconds: int = 120) -> int:
    """A process in its own group whose parent exits at once (init reaps it, so a killed one is gone, not a
    zombie of this test): a running mux-job's runner and job group."""
    started = subprocess.run([sys.executable, "-c", "import subprocess, sys; print(subprocess.Popen(['sleep', "
                              f"'{seconds}'], start_new_session=True, stdout=subprocess.DEVNULL, "
                              "stderr=subprocess.DEVNULL).pid)"], capture_output=True, text=True, check=True)
    return int(started.stdout.strip())


def write_job(root: Path, name: str, lane: str | None, state: str, *, backend: str = "herdr", pid: int | None = None,
              log: bytes = b"", ended_ago: float = 60.0, **extra: object) -> Path:
    """A mux-job record (mux_job/core.py's layout) owned by `lane`, with its log and, when finished, its result."""
    directory = root / "mux-job" / backend
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    now = time.time()
    record: dict = {"name": name, "token": f"tok-{name}", "state": state, "summary": "pytest", "backend": backend,
                    "started_at": now - ended_ago - 30, "created_at": now - ended_ago - 31, "cwd": "/tmp",
                    **({"owner_lane": lane} if lane else {})}
    if state == "running":
        record.update(runner_pid=pid, job_pgid=pid)
    else:
        record.update(ended_at=now - ended_ago, duration_s=30.0, exit_code=0 if state == "done" else 1)
        (directory / f"{name}.result").write_text(f"mux-job {name}\nRESULT: {'done' if state == 'done' else 'BLOCKED exit 1'}\n")
    record.update(extra)
    (directory / f"{name}.json").write_text(json.dumps(record))
    (directory / f"{name}.log").write_bytes(log)
    return directory


class LaneJobsTests(unittest.TestCase):
    """A lane's mux-jobs: close refuses while one runs (--stop-jobs stops it), deletes the done ones
    and moves the others whole into the lane's directory; status lists them with one footer warning; the fake
    Herdr server of LifecycleTestCase."""
    base_setup = LifecycleTestCase.setUp
    tearDown = LifecycleTestCase.tearDown
    run_tool = LifecycleTestCase.run_tool
    panes = LifecycleTestCase.panes

    def setUp(self) -> None:
        self.base_setup()
        self.xdg = self.base / "xdg"
        self.env["MUX_JOB_STOP_S"] = "2"
        self.pids: list[int] = []
        self.addCleanup(self.kill_sleepers)

    def kill_sleepers(self) -> None:
        for pid in self.pids:
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(pid, signal.SIGKILL)

    def started(self, name: str = "lane-j") -> None:
        result = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 0, result.stderr)

    def running(self, name: str, lane: str = "lane-j") -> int:
        pid = detached_sleep()
        self.pids.append(pid)
        write_job(self.xdg, name, lane, "running", pid=pid, summary="pnpm test")
        return pid

    def test_herdr_backend_lanes_export_their_generation_for_mux_job(self) -> None:
        self.started()
        typed = next(p for p in self.panes() if p["label"] == "lane-j")["typed"][0]
        generation = json.loads((self.xdg / "lane/lane-j.lane").read_text())["generation"]
        self.assertIn(f" LOOMATIC_LANE_GENERATION={generation} ", typed)

    def test_close_is_refused_while_the_lane_owns_a_running_job(self) -> None:
        self.started()
        pid = self.running("build")
        write_job(self.xdg, "lint", "lane-j", "failed")
        result = self.run_tool("close", "lane-j")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("lane-j: refused: it still owns 1 running mux-job: build (running ", result.stdout)
        self.assertIn(": pnpm test)", result.stdout)
        self.assertIn("--stop-jobs", result.stdout)
        # Nothing was touched: the pane, the record, the job and the finished job's evidence.
        self.assertIn("lane-j", [p["label"] for p in self.panes()])
        self.assertTrue((self.xdg / "lane/lane-j.lane").exists())
        os.kill(pid, 0)
        self.assertTrue((self.xdg / "mux-job/herdr/lint.json").exists())
        self.assertFalse((self.xdg / "lane/lane-j/jobs").exists())
        # Another lane's running job is no reason to refuse this one.
        self.started("lane-k")
        self.assertEqual(self.run_tool("close", "lane-k").returncode, 0)

    def test_stop_jobs_stops_the_running_job_then_closes_and_keeps_its_evidence(self) -> None:
        self.started()
        pid = self.running("build")
        result = self.run_tool("close", "lane-j", "--stop-jobs")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("stopped 1 running mux-job (build)", result.stdout)
        with self.assertRaises(ProcessLookupError):
            os.kill(pid, 0)
        self.assertNotIn("lane-j", [p["label"] for p in self.panes()])
        archived = self.xdg / "lane/lane-j/jobs/build"
        self.assertTrue((archived / "build.json").exists())
        self.assertFalse((self.xdg / "mux-job/herdr/build.json").exists())
        self.assertIn("moved build (", result.stdout)
        self.assertIn(str(archived), result.stdout)

    def test_close_deletes_done_jobs_and_moves_the_others_whole_into_the_lane_directory(self) -> None:
        self.started()
        log = os.urandom(300_000) + b"\nlast line\n"
        write_job(self.xdg, "ok", "lane-j", "done", log=b"fine\n")
        write_job(self.xdg, "lint", "lane-j", "failed", log=log)
        (self.xdg / "mux-job/herdr/lint.log.1").write_bytes(b"older half\n")
        write_job(self.xdg, "halt", "lane-j", "stopped", backend="rex")
        write_job(self.xdg, "other", "lane-z", "failed")  # another lane's evidence
        write_job(self.xdg, "mine", None, "failed")  # the coordinator's own
        result = self.run_tool("close", "lane-j")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        jobs = self.xdg / "lane/lane-j/jobs"
        self.assertIn("pane w1:p2 closed and released; mux-jobs: removed 1 done (ok); moved ", result.stdout)
        self.assertIn(f"lint (failed) to {jobs / 'lint'}", result.stdout)
        self.assertIn(f"halt (stopped) to {jobs / 'halt'}", result.stdout)
        for suffix in (".json", ".log", ".result"):
            self.assertFalse((self.xdg / f"mux-job/herdr/ok{suffix}").exists(), suffix)
            self.assertFalse((self.xdg / f"mux-job/herdr/lint{suffix}").exists(), suffix)
        # Whole files, no truncation, the rotated part too; 0700 directories.
        self.assertEqual((jobs / "lint/lint.log").read_bytes(), log)
        self.assertEqual((jobs / "lint/lint.log.1").read_bytes(), b"older half\n")
        self.assertEqual(json.loads((jobs / "lint/lint.json").read_text())["owner_lane"], "lane-j")
        self.assertIn("RESULT: BLOCKED exit 1", (jobs / "lint/lint.result").read_text())
        self.assertTrue((jobs / "halt/halt.json").exists())
        for directory in (jobs, jobs / "lint", jobs / "halt"):
            self.assertEqual(stat.S_IMODE(directory.stat().st_mode), 0o700, directory)
        self.assertTrue((self.xdg / "mux-job/herdr/other.json").exists())
        self.assertTrue((self.xdg / "mux-job/herdr/mine.json").exists())
        # Moved before the release: the lane directory's prune evidence comes after every file in it.
        released = json.loads((self.xdg / "lane/lane-j.released").read_text())["released_at"]
        self.assertTrue(all(path.lstat().st_mtime <= released for path in jobs.rglob("*")))
        # A later lane of that name archiving a job of the same name keeps the first one.
        self.started()
        write_job(self.xdg, "lint", "lane-j", "gone")
        self.assertIn(f"lint (gone) to {jobs / 'lint-2'}", self.run_tool("close", "lane-j").stdout)
        self.assertEqual((jobs / "lint/lint.log").read_bytes(), log)

    def test_close_leaves_a_finished_job_whose_keep_open_window_may_be_open(self) -> None:
        self.started()
        # mux-job cannot tell whether its tab is open (this fake server answers no `pane get`): kept as an open
        # one is (LaneJobsUnitTests covers an answer of open and of closed).
        write_job(self.xdg, "debug", "lane-j", "failed", keep_open=True, pane_id="w1:p1", tab_id="w1:t1")
        result = self.run_tool("close", "lane-j")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("left debug (failed, its --keep-open window is open: mux-job clean debug)", result.stdout)
        self.assertTrue((self.xdg / "mux-job/herdr/debug.json").exists())

    def test_status_lists_each_lanes_jobs_and_one_footer_for_orphans(self) -> None:
        self.started()
        self.started("lane-k")
        self.running("build")
        write_job(self.xdg, "lint", "lane-j", "failed")
        quiet = self.run_tool("status")
        self.assertEqual(quiet.returncode, 0, quiet.stderr)
        lines = quiet.stdout.splitlines()
        jobs = [line for line in lines if line.startswith("  jobs: ")]
        self.assertEqual(len(jobs), 1, quiet.stdout)  # lane-k has none: no line
        self.assertRegex(jobs[0], r"^  jobs: build running \S+ \(pnpm test\); lint failed exit 1, 30\.0 s \(pytest\)$")
        self.assertNotIn("orphaned", quiet.stdout)
        rows = json.loads(self.run_tool("status", "--json").stdout)
        mine = next(row for row in rows if row["lane"] == "lane-j")
        self.assertEqual(sorted(job["name"] for job in mine["jobs"]), ["build", "lint"])
        self.assertIsNone(next(row for row in rows if row["lane"] == "lane-k")["jobs"])
        # Jobs whose lane is no longer open here: one footer warning, however many.
        write_job(self.xdg, "old", "gone-lane", "failed")
        write_job(self.xdg, "older", "gone-lane", "done")
        loud = self.run_tool("status").stdout
        footer = [line for line in loud.splitlines() if "orphaned" in line]
        self.assertEqual(len(footer), 1, loud)
        self.assertTrue(footer[0].startswith("warning: 2 orphaned mux-jobs whose lane is gone: "), footer[0])
        self.assertIn("old (lane gone-lane, failed)", footer[0])
        self.assertIn("mux-job clean <name>", footer[0])


class LaneJobsUnitTests(unittest.TestCase):
    """lane_jobs' rules a fake Herdr server cannot drive: a --keep-open window mux-job says is open or closed,
    the long-open footer, and the watch's passive Jobs note."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.xdg = Path(self.tmp.name)
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.xdg)})
        patch.start()
        self.addCleanup(patch.stop)
        self.jobs = lane_module("lane_jobs")

    def windows(self, open_: bool | None):
        """mux-job status --json answering every asked job's window as `open_`."""
        return unittest.mock.patch.object(self.jobs, "described", side_effect=lambda backend, names: {
            name: {"name": name, "state": "failed", "window_open": open_} for name in names})

    def test_archive_keeps_a_keep_open_job_while_its_window_is_open_and_moves_it_once_closed(self) -> None:
        write_job(self.xdg, "debug", "lane-j", "failed", keep_open=True, pane_id="w1:p5")
        with self.windows(True):
            note = self.jobs.archive("lane-j")
        self.assertIn("left debug (failed, its --keep-open window is open: mux-job clean debug)", note)
        self.assertTrue((self.xdg / "mux-job/herdr/debug.json").exists())
        with self.windows(False):
            note = self.jobs.archive("lane-j")
        self.assertIn("moved debug (failed) to ", note)
        self.assertTrue((self.xdg / "lane/lane-j/jobs/debug/debug.json").exists())

    def test_the_footer_flags_failure_windows_open_long_and_nothing_when_all_is_well(self) -> None:
        self.assertEqual(self.jobs.footer(), [])
        state = self.xdg / "lane"
        state.mkdir()
        (state / "lane-j.lane").write_text("{}")  # the owner lane is open: no orphan
        write_job(self.xdg, "debug", "lane-j", "failed", keep_open=True, pane_id="w1:p5", ended_ago=5 * 3600)
        write_job(self.xdg, "fresh", "lane-j", "failed", keep_open=True, pane_id="w1:p6", ended_ago=60)
        write_job(self.xdg, "ok", "lane-j", "done", keep_open=True, pane_id="w1:p7", ended_ago=5 * 3600)
        with self.windows(True):
            footer = self.jobs.footer()
        self.assertEqual(len(footer), 1)
        self.assertTrue(footer[0].startswith("1 failure window left open: debug (failed 5h00m ago)"), footer[0])
        with self.windows(False):
            self.assertEqual(self.jobs.footer(), [])

    def test_watch_adds_a_passive_jobs_note_for_the_lanes_it_told_about(self) -> None:
        watching = lane_module("watching")
        write_job(self.xdg, "lint", "lane-j", "failed")
        watch = watching.Watch(["lane-j", "lane-r", "lane-q"], 5)
        self.addCleanup(watch.held.close)
        self.assertEqual(watch.jobs_note(), "")
        watch.told = [("lane-j", "result", "idle", "lane-j: result"), ("lane-r", "settled", "idle", "lane-r: settled"),
                      ("lane-q", "settled", "idle", "lane-q: settled")]
        watch.where = {"lane-j": "", "lane-r": "box2", "lane-q": ""}
        watch.jobs = {"lane-r": [{"name": "build", "state": "running", "duration_s": 75, "summary": "pnpm test"}]}
        self.assertEqual(watch.jobs_note(), "Jobs: lane-j: lint failed exit 1, 30.0 s (pytest) | "
                                            "lane-r on box2: build running 1m15s (pnpm test)")
        text, _ = watch.ended([("lane-j", "lane-j: result")])
        summary = text.split("\nSummary", 1)[1]
        self.assertIn("\nJobs: lane-j: lint failed", summary)
        self.assertLess(summary.index("Jobs:"), summary.index("Pending unacked:"))

    def test_a_lane_machine_row_lists_jobs_only_with_an_outcome_never_as_one(self) -> None:
        watching = lane_module("watching")
        engine = lane_module("engine")
        write_job(self.xdg, "lint", "lane-j", "failed")
        tracker = types.SimpleNamespace(lane="lane-j", news=None, state="working", error=None, spec=None,
                                        reported=set(), job=lambda: None, quiet_s=lambda now: None,
                                        idle_s=lambda now: None)
        quiet = watching.lane_row(tracker, engine.Verdict("working", False), time.monotonic())
        self.assertNotIn("jobs", quiet)
        told = watching.lane_row(tracker, engine.Verdict("result", True, "RESULT: done"), time.monotonic())
        self.assertEqual([job["name"] for job in told["jobs"]], ["lint"])
        # A job's record changing is no outcome: the same lane, judged again, still does not end.
        write_job(self.xdg, "lint", "lane-j", "done")
        self.assertNotIn("jobs", watching.lane_row(tracker, engine.Verdict("working", False), time.monotonic()))


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
