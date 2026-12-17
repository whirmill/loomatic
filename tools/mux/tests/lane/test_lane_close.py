#!/usr/bin/env python3
"""lane close: release (its directory archived, old archives pruned), close --wait and --close-on-done, the claim, the
lane's mux-jobs listed."""
from __future__ import annotations

import contextlib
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
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import LifecycleTestCase, ROOT, lane_module, no_auto_prune, usage_rows  # noqa: E402


class LifecycleCloseTests(LifecycleTestCase):
    """close: what it closes, waits for, verifies and leaves."""

    def test_start_and_close_leave_a_foreign_empty_reservation_untouched(self) -> None:
        result = self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd),
                               FAKE_RECORD_HOOK="reserve:empty")
        self.assertIn("tab_create_failed", result.stderr)
        path = self.base / "xdg/lane/lane-r/.meta/lane.json"
        self.assertEqual(path.read_bytes(), b"")
        self.assertIn("empty or unreadable", self.run_tool("close", "lane-r").stdout)
        self.assertEqual(path.read_bytes(), b"")
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertFalse((self.base / "xdg/lane/.archive").exists())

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
        self.assertTrue((self.base / "xdg/lane/lane-l/.meta/lane.json").exists())

    def test_start_begins_a_lanes_history_and_close_ends_it(self) -> None:
        """Re-pinned from the per-lane event log to the usage log (#234 B5): a start writes a `start` row, a close a
        `close` row (released), each naming the lane, its harness and backend; the old log is left as it was."""
        directory = self.base / "xdg/lane"
        directory.mkdir(parents=True)
        # An earlier lane of that name, closed: its legacy event log is no longer written.
        (directory / "lane-h.events").write_text(json.dumps({"seq": 1, "t": 1.0, "ev": "send"}) + "\n")
        result = self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len((directory / "lane-h.events").read_text().splitlines()), 1)
        [start] = usage_rows(directory, "lane-h")
        self.assertEqual((start["ev"], start["kind"], start["backend"]), ("start", "claude", "herdr"))
        self.assertNotIn("forced", start)
        generation = self.record("lane-h")["generation"]
        self.assertRegex(generation, r"^[0-9a-f]{16}$")
        self.assertEqual(self.run_tool("close", "lane-h").returncode, 0)
        last = usage_rows(directory, "lane-h")[-1]
        self.assertEqual((last["ev"], last["outcome"], last["kind"]), ("close", "released", "claude"))
        self.assertEqual([row["ev"] for row in usage_rows(directory, "lane-h")], ["start", "close"])
        archived = directory / f".archive/lane-h-{generation}"
        self.assertEqual(json.loads((archived / ".meta/lane.json").read_text())["generation"], generation)
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertNotEqual(self.record("lane-h")["generation"], generation)
        self.assertEqual(json.loads((archived / ".meta/lane.json").read_text())["generation"], generation)  # kept

    def archives(self) -> list[str]:
        folder = self.base / "xdg/lane/.archive"
        return sorted(path.name for path in folder.iterdir()) if folder.is_dir() else []

    def old_archive(self, name: str, days: float) -> Path:
        archived = self.base / "xdg/lane/.archive" / name
        (archived / "nested").mkdir(parents=True)
        (archived / "nested/result.md").write_text("RESULT: done\n")
        when = time.time() - days * 86_400
        for path in (archived / "nested/result.md", archived / "nested", archived):
            os.utime(path, (when, when))
        return archived

    def test_close_archives_and_prunes_synchronously_within_its_bound(self) -> None:
        """#234 (13d, D2): close moves the lane's directory to the archive, its files and .meta with it, then removes at
        most PRUNE_AT_CLOSE archives older than LANE_PRUNE_DAYS, oldest first, before it returns: nothing runs later."""
        for name, days in (("old-a-g1", 40), ("old-b-g2", 30), ("old-c-g3", 20), ("new-d-g4", 2)):
            self.old_archive(name, days)
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        generation = self.record("lane-h")["generation"]
        lane = self.base / "xdg/lane/lane-h"
        (lane / "brief.md").write_text("the brief")
        closed = self.run_tool("close", "lane-h", **constants({"mux_lane.config.PRUNE_AT_CLOSE": 2}))
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-h: pane w1:p2 closed and released; pruned 2 archives older than 14 days", closed.stdout)
        self.assertFalse(os.path.lexists(lane))
        archived = self.base / f"xdg/lane/.archive/lane-h-{generation}"
        self.assertEqual((archived / "brief.md").read_text(), "the brief")
        self.assertEqual(json.loads((archived / ".meta/lane.json").read_text())["generation"], generation)
        self.assertIn("closed pane w1:p2", (archived / ".meta/log").read_text())
        self.assertEqual(self.archives(), ["lane-h-" + generation, "new-d-g4", "old-c-g3"])
        self.assertFalse((self.base / "xdg/lane/.auto-prune").exists())  # no background run, no stamp
        # A later close takes the rest within its bound; a cutoff under a day removes nothing.
        self.run_tool("start", "lane-i", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(self.run_tool("close", "lane-i", LANE_PRUNE_DAYS="0.5").returncode, 0)
        self.assertIn("old-c-g3", self.archives())
        self.run_tool("start", "lane-j", "--kind", "claude", "--cwd", str(self.cwd))
        later = self.run_tool("close", "lane-j")
        self.assertIn("; pruned 1 archive older than 14 days", later.stdout)
        self.assertNotIn("old-c-g3", self.archives())
        self.assertIn("new-d-g4", self.archives())

    def test_a_reopened_name_gets_a_fresh_directory_and_its_claim_holds_across_the_move(self) -> None:
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        first = self.record("lane-h")["generation"]
        lane = self.base / "xdg/lane/lane-h"
        (lane / "old.md").write_text("the first lane's")
        claim = self.base / "xdg/lane/.claims/lane-h.lock"
        state = lane_module("state")
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}), \
                state.lane_claim("lane-h") as claimed:
            self.assertTrue(claimed)
            refused = self.run_tool("close", "lane-h")
            self.assertIn("another start or close owns this lane", refused.stdout)
            self.assertTrue((lane / "old.md").exists())  # not archived under another's claim
        inode = claim.stat().st_ino
        self.assertEqual(self.run_tool("close", "lane-h").returncode, 0)
        self.assertEqual(claim.stat().st_ino, inode)  # the claim's lock is outside the moved directory
        started = self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stderr)
        self.assertNotEqual(self.record("lane-h")["generation"], first)
        self.assertFalse((lane / "old.md").exists())  # a fresh directory
        self.assertEqual((self.base / f"xdg/lane/.archive/lane-h-{first}/old.md").read_text(), "the first lane's")
        self.assertEqual(claim.stat().st_ino, inode)
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}), \
                state.lane_claim("lane-h") as claimed:
            self.assertTrue(claimed)
            self.assertIn("another start or close owns this lane", self.run_tool("close", "lane-h").stdout)
        self.assertEqual(self.run_tool("close", "lane-h").returncode, 0)
        self.assertEqual(len([name for name in self.archives() if name.startswith("lane-h-")]), 2)

    def test_close_on_done_writes_the_wait_outcome_into_the_archive_never_into_a_recreated_directory(self) -> None:
        """#234 D2 review: once --close-on-done archived the lane, its wait's outcome line goes to the archive's log
        and its pid marker is released there: nothing recreates the lane's directory, so its next start finds it
        fresh."""
        self.run_tool("start", "lane-p", "--kind", "claude", "--cwd", str(self.cwd))
        generation = self.record("lane-p")["generation"]
        lane = self.base / "xdg/lane/lane-p"
        self.name_result("lane-p", self.result_file("RESULT: done\n"))
        auto = self.run_tool("wait", "lane-p", "--close-on-done")
        self.assertEqual(auto.returncode, 0, auto.stdout + auto.stderr)
        self.assertIn("--close-on-done: lane-p: pane w1:p2 closed and released", auto.stdout)
        self.assertFalse(os.path.lexists(lane))
        archived = self.base / f"xdg/lane/.archive/lane-p-{generation}"
        log = (archived / ".meta/log").read_text()
        self.assertIn("closed pane w1:p2", log)
        self.assertIn("ends with 'RESULT: done'", log.split("closed pane w1:p2", 1)[1])  # the outcome, after it
        self.assertEqual([path.name for path in (archived / ".meta").iterdir() if path.name.endswith(".pid")], [])
        started = self.run_tool("start", "lane-p", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stderr)
        self.assertNotIn("RESULT: done", (lane / ".meta/log").read_text() if (lane / ".meta/log").exists() else "")

    def test_close_never_follows_a_linked_archive_and_still_releases_the_lane(self) -> None:
        """#234 D2 review: with the archive a link to a directory elsewhere, close moves nothing into it: the lane is
        released (its start record goes), its directory stays and the close says so; close's prune touches nothing."""
        elsewhere = self.base / "elsewhere"
        elsewhere.mkdir()
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        lane = self.base / "xdg/lane/lane-h"
        (lane / "brief.md").write_text("the brief")
        (self.base / "xdg/lane/.archive").symlink_to(elsewhere, target_is_directory=True)
        closed = self.run_tool("close", "lane-h")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-h: pane w1:p2 closed and released (its directory could not be archived: the archive is no "
                      f"real directory: a link is never followed; it stays in {lane})", closed.stdout)
        self.assertIn("; archives not pruned (the archive is no real directory", closed.stdout)
        self.assertEqual(list(elsewhere.iterdir()), [])
        self.assertEqual((lane / "brief.md").read_text(), "the brief")
        self.assertFalse((lane / ".meta/lane.json").exists())  # released: its record goes all the same
        self.assertIn("closed pane w1:p2", (lane / ".meta/log").read_text())

    def test_lane_result_of_an_archived_lane_says_where_its_files_are(self) -> None:
        self.run_tool("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd))
        generation = self.record("lane-x")["generation"]
        lane = self.base / "xdg/lane/lane-x"
        (lane / "result.md").write_text("findings\nRESULT: done\n")
        self.assertEqual(self.run_tool("close", "lane-x").returncode, 0)
        archived = self.base / f"xdg/lane/.archive/lane-x-{generation}"
        bare = self.run_tool("result", "lane-x")
        self.assertEqual(bare.returncode, 1, bare.stdout + bare.stderr)
        self.assertIn(f"lane lane-x is closed: its files are archived in {archived}", bare.stderr)
        named = self.run_tool("result", "lane-x", "--file", str(lane / "result.md"))
        self.assertEqual(named.returncode, 1, named.stdout + named.stderr)
        self.assertIn(f"its result file: lane result lane-x --file {archived / 'result.md'}", named.stderr)
        read = self.run_tool("result", "lane-x", "--file", str(archived / "result.md"))
        self.assertEqual(read.returncode, 0, read.stdout + read.stderr)
        self.assertIn("RESULT: done", read.stdout)
        self.assertFalse(os.path.lexists(lane))  # reading it recreated nothing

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
        self.assertFalse((self.base / "xdg/lane/lane-w/.meta/lane.json").exists())
        self.assertEqual(len(self.archives()), 1)  # released as a normal close: its directory archived
        last = usage_rows(self.base / "xdg/lane", "lane-w")[-1]
        self.assertEqual((last["ev"], last["outcome"], last.get("forced")), ("close", "released", True))
        self.assertIn("forced (--force)", self.run_tool("history", "lane-w").stdout)
        # A normal close records no `forced`.
        self.run_tool("start", "lane-i", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(self.run_tool("close", "lane-i").returncode, 0)
        self.assertNotIn("forced", usage_rows(self.base / "xdg/lane", "lane-i")[-1])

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
        self.assertNotIn("forced", usage_rows(self.base / "xdg/lane", "lane-u")[-1])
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
        self.assertEqual(self.archives(), [])

    def test_close_wait_follows_a_named_pane_through_a_layout_move(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        result = self.run_tool("close", "lane-r", "--wait", FAKE_SETTLE="move")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(self.calls_of("pane close"), ["herdr pane close w2:p4"])
        archived = self.base / "xdg/lane/.archive" / self.archives()[0]
        record = json.loads((archived / ".meta/lane.json").read_text())
        self.assertEqual(record["pane_id"], "w1:p2")  # the archive keeps the start's record, not the last layout ID

    def test_close_wait_with_removed_record_leaves_pane_and_continues_names(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), FAKE_STATUS="working")
        self.run_tool("start", "lane-next", "--kind", "claude", "--cwd", str(self.cwd))
        result = self.run_tool("close", "lane-r", "lane-next", "--wait", FAKE_RECORD_HOOK="wait:remove")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("lane-r: its start record is already gone", result.stdout)
        self.assertIn("lane-next: pane w1:p3 closed and released", result.stdout)
        self.assertEqual(self.calls_of("pane close"), ["herdr pane close w1:p3"])

    def test_close_finalization_preserves_a_replacement_and_checkpoints(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        path = self.base / "xdg/lane/lane-r/.meta/checkpoints"
        path.write_text("checkpoints\n")
        result = self.run_tool("close", "lane-r", FAKE_RECORD_HOOK="close:replace")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("start record changed", result.stdout)
        self.assertEqual(self.record("lane-r")["generation"], "foreign-generation")
        self.assertIn("w2:p4", {row["pane_id"] for row in self.panes()})
        self.assertEqual(path.read_text(), "checkpoints\n")
        self.assertEqual(self.archives(), [])
        self.assertEqual([row["ev"] for row in usage_rows(self.base / "xdg/lane", "lane-r")], ["start"])  # no close row

    def test_close_finalization_with_removed_record_continues_other_names(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        self.run_tool("start", "lane-next", "--kind", "claude", "--cwd", str(self.cwd))
        result = self.run_tool("close", "lane-r", "lane-next", FAKE_RECORD_HOOK="close:remove")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("already gone", result.stdout)
        self.assertEqual([row["label"] for row in self.panes()], ["coordinator"])
        self.assertEqual([name for name in self.archives() if name.startswith("lane-r-")], [])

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
        self.name_result("lane-b", blocked)
        kept = self.run_tool("wait", "lane-b", "--close-on-done")
        self.assertIn("--close-on-done: left open", kept.stdout)
        self.assertIn("lane-b", [p["label"] for p in self.panes()])
        self.assertEqual(self.run_tool("result", "lane-b").returncode, 0)  # reading acknowledges it
        done = self.result_file("findings\n**RESULT: done**\n")
        # Claude Code (CLAUDE_CODE_SESSION_ID) waits in the foreground without --foreground.
        self.name_result("lane-b", done)
        closed = self.run_tool("wait", "lane-b", "--close-on-done")
        self.assertIn("The lane is idle.", closed.stdout)
        self.assertIn("--close-on-done: lane-b: pane w1:p2 closed and released", closed.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])

    def test_close_on_done_never_closes_an_unknown_lane_and_waits_for_a_known_state(self) -> None:
        # #159: an unknown state is not idle; --close-on-done waits for idle, done or blocked, else reports it.
        self.run_tool("start", "lane-u", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="unknown")
        done = self.result_file("findings\nRESULT: done\n")
        self.name_result("lane-u", done)
        kept = self.run_tool("wait", "lane-u", "--close-on-done")
        self.assertEqual(kept.returncode, 0, kept.stdout + kept.stderr)
        self.assertIn("--close-on-done: left open: its state stayed unknown", kept.stdout)
        self.assertIn("lane close lane-u --wait, or --force", kept.stdout)
        self.assertIn("lane-u", [p["label"] for p in self.panes()])
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.run_tool("result", "lane-u").returncode, 0)  # reading acknowledges it
        again = self.result_file("more findings\nRESULT: done\n")
        self.name_result("lane-u", again)
        closed = self.run_tool("wait", "lane-u", "--close-on-done",
                               FAKE_UNKNOWN_SETTLES="idle")
        self.assertIn("The lane is idle.", closed.stdout)
        self.assertIn("--close-on-done: lane-u: pane w1:p2 closed and released", closed.stdout)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])

    def test_close_on_done_delivers_outcome_but_does_not_close_a_replacement_during_wait(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        path = self.cwd / "result.md"
        self.name_result("lane-r", path)
        result = self.run_tool("wait", "lane-r", "--timeout-min", "0.1", "--close-on-done",
                               FAKE_RECORD_HOOK="file-wait:replace", FAKE_RESULT_PATH=str(path))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ends with 'RESULT: done'", result.stdout)
        # A different coordinator owns the replacement too; neither its route nor its permission is reopened.
        self.assertIn("start record changed", result.stdout)
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.record("lane-r")["generation"], "foreign-generation")
        self.assertEqual([row["ev"] for row in usage_rows(self.base / "xdg/lane", "lane-r")],
                         ["start", "arm", "deliver"])  # its wait armed and delivered; no close row: the replacement
        # is not closed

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
        self.assertEqual([row["ev"] for row in usage_rows(self.base / "xdg/lane", "lane-o")], ["start", "send"])
        self.assertEqual(self.record("lane-o")["coordinator"], "w1:p9")  # sending never moves it
        checkpoints = self.base / "xdg/lane/lane-o/.meta/checkpoints"
        checkpoints.write_text('{"text": "x"}\n')
        closed = self.run_tool("close", "lane-o")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-o: pane w1:p3 closed and released", closed.stdout)
        self.assertFalse(checkpoints.exists())  # gone from the name: moved with its directory to the archive
        archived = self.base / "xdg/lane/.archive" / next(name for name in self.archives() if name.startswith("lane-o-"))
        self.assertIn("closed pane w1:p3", (archived / ".meta/log").read_text())
        self.run_tool("start", "lane-p", "--kind", "claude", "--cwd", str(self.cwd), CLAUDE_CODE_SESSION_ID="other-session")
        self.name_result("lane-p", self.result_file("RESULT: done\n"))
        auto = self.run_tool("wait", "lane-p", "--close-on-done")
        self.assertIn("ends with 'RESULT: done'", auto.stdout)
        self.assertIn("--close-on-done: lane-p: pane ", auto.stdout)
        self.assertIn("closed and released", auto.stdout)
        self.assertFalse((self.base / "xdg/lane/lane-p/.meta/lane.json").exists())
        self.assertFalse(os.path.lexists(self.base / "xdg/lane/lane-p"))  # nothing recreated it (#234 D2 review)

    def test_an_orphaned_lane_is_marked_and_closes_freely(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        result = self.result_file("RESULT: done\n")
        self.name_result("lane-r", result)  # its result, which no wait gave yet
        record = self.record("lane-r")
        record["coordinator"] = "w1:p77"  # a coordinator pane that went away
        (self.base / "xdg/lane/lane-r/.meta").mkdir(parents=True, exist_ok=True)
        (self.base / "xdg/lane/lane-r/.meta/lane.json").write_text(json.dumps(record))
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
    (directory / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
    (directory / f"{name}/.meta/log").write_bytes(log)
    return directory


class LaneCloseJobsTests(unittest.TestCase):
    """A lane's mux-jobs are not tied to it (#220): close lists the running ones of this lane instance with their
    stop command and leaves every job and record to mux-job; the fake Herdr server of LifecycleTestCase."""
    base_setup = LifecycleTestCase.setUp
    tearDown = LifecycleTestCase.tearDown
    run_tool = LifecycleTestCase.run_tool
    panes = LifecycleTestCase.panes

    def setUp(self) -> None:
        self.base_setup()
        self.xdg = self.base / "xdg"
        self.pids: list[int] = []
        self.addCleanup(self.kill_sleepers)

    def kill_sleepers(self) -> None:
        for pid in self.pids:
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(pid, signal.SIGKILL)

    def started(self, name: str = "lane-j") -> None:
        result = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 0, result.stderr)

    def running(self, name: str, lane: str = "lane-j", **extra: object) -> int:
        pid = detached_sleep()
        self.pids.append(pid)
        write_job(self.xdg, name, lane, "running", pid=pid, summary="pnpm test", **extra)
        return pid

    def test_herdr_backend_lanes_export_their_generation_for_mux_job(self) -> None:
        self.started()
        typed = next(p for p in self.panes() if p["label"] == "lane-j")["typed"][0]
        generation = json.loads((self.xdg / "lane/lane-j/.meta/lane.json").read_text())["generation"]
        self.assertIn(f" LOOMATIC_LANE_GENERATION={generation} ", typed)

    def test_close_lists_its_running_jobs_with_their_stop_command_and_leaves_them_running(self) -> None:
        self.started()
        generation = json.loads((self.xdg / "lane/lane-j/.meta/lane.json").read_text())["generation"]
        pid = self.running("build", owner_generation=generation)
        self.running("old", owner_generation="an-earlier-start")  # an earlier lane of that name: not this one's
        self.running("theirs", lane="lane-z")  # another lane's
        write_job(self.xdg, "lint", "lane-j", "failed", owner_generation=generation)  # finished: not listed
        result = self.run_tool("close", "lane-j")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("lane-j: pane w1:p2 closed and released; its mux-job left running: build (running ",
                      result.stdout)
        self.assertIn(", pnpm test; stop: MUX_BACKEND=herdr mux-job stop build)", result.stdout)
        for other in ("old", "theirs", "lint"):
            self.assertNotIn(f"{other} (", result.stdout)
        self.assertNotIn("lane-j", [p["label"] for p in self.panes()])
        self.assertFalse((self.xdg / "lane/lane-j/.meta/lane.json").exists())
        # The job runs on, and mux-job keeps every record; nothing is moved into the lane's directory.
        os.kill(pid, 0)
        for name in ("build", "old", "theirs", "lint"):
            self.assertTrue((self.xdg / f"mux-job/herdr/{name}.json").exists(), name)
        self.assertFalse((self.xdg / "lane/lane-j/jobs").exists())
        # A lane with no running job of its own closes with no note.
        self.started("lane-k")
        other = self.run_tool("close", "lane-k")
        self.assertEqual(other.returncode, 0, other.stdout + other.stderr)
        self.assertNotIn("left running", other.stdout)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
