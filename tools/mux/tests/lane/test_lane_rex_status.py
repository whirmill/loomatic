#!/usr/bin/env python3
"""`lane` on Rex: status (with its own-pane line), read, checkpoint, lanes across Rex and Herdr, cross-session scoping and moved blocks."""
from __future__ import annotations

import json
import os
import signal
import subprocess
import sys
import time
import unittest

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_rex import CALLER, HERDR_COORDINATOR, HERDR_LANE, LaneRexTestCase, SESSION  # noqa: E402


class LaneRexStatusTest(LaneRexTestCase):
    """status, read, checkpoint, nesting and cross-session scoping on Rex."""

    # status, read, checkpoint, nesting ------------------------------------------------------

    def test_the_coordinator_pane_is_found_from_either_launcher(self) -> None:
        # A Rex coordinator running lane (or a Herdr one running lane on Rex): its own pane, by the other
        # multiplexer's variable, so a watch replacement and the unacked results keep to its own lanes.
        from unittest import mock
        from test_lane_core import lane_module
        ledger = lane_module("ledger")
        ctx = sys.modules["mux_lane.ctx"]
        for default, env, expected in (
                ("herdr", {"REX_BLOCK": CALLER}, CALLER),
                ("rex", {"HERDR_PANE_ID": HERDR_COORDINATOR}, HERDR_COORDINATOR),
                ("herdr", {"REX_BLOCK": CALLER, "HERDR_PANE_ID": HERDR_COORDINATOR}, HERDR_COORDINATOR),
                ("rex", {"REX_BLOCK": CALLER, "HERDR_PANE_ID": HERDR_COORDINATOR}, CALLER),
                ("rex", {}, None)):
            clean = {key: value for key, value in os.environ.items() if key not in ("REX_BLOCK", "HERDR_PANE_ID")}
            with mock.patch.dict(os.environ, {**clean, **env}, clear=True), \
                    mock.patch.object(ctx, "LAUNCHER_BACKEND", default):
                self.assertEqual(ledger.coordinator_pane(), expected, (default, env))

    def test_lane_from_a_rex_coordinator_lists_only_its_own_unacked_results(self) -> None:
        from unittest import mock
        from test_lane_core import lane_module
        acks = lane_module("acks")
        ctx = sys.modules["mux_lane.ctx"]
        records = [("mine", {"coordinator": CALLER}), ("theirs", {"coordinator": "block:99-other"})]
        with mock.patch.dict(os.environ, {"REX_BLOCK": CALLER}), mock.patch.dict(os.environ, {}, clear=False) as env, \
                mock.patch.object(ctx, "LAUNCHER_BACKEND", "herdr"), \
                mock.patch.object(acks, "lane_records", return_value=records), \
                mock.patch.object(acks, "sent_marker", return_value={}), \
                mock.patch.object(acks.ledger, "unacked", return_value={"line": "RESULT: done"}), \
                mock.patch.object(acks, "owed_line", side_effect=lambda lane, *_: lane):
            env.pop("HERDR_PANE_ID", None)
            self.assertEqual(acks.pending(set()), ["mine"])

    def test_one_watch_follows_a_rex_lane_and_a_herdr_backend_lane_by_polling(self) -> None:
        # Lanes on both multiplexers in one watch: no single event stream covers them, so the watch polls each on
        # its own multiplexer, reports the Herdr lane's end and leaves the Rex lane to re-arm.
        block = self.start("lane-r")["pane_id"]
        self.herdr_backend_lane_record("herdr-x", "w1:p2", coordinator=CALLER)
        herdr = self.with_herdr(lanes=())  # its agent is gone: the watch reports it
        before = len(self.calls())
        done = self.lane("watch", "lane-r", "herdr-x", "--foreground", "--timeout-min", "0.5", **herdr)
        self.assertIn("Herdr lane herdr-x: no agent in its pane", done.stdout, done.stdout + done.stderr)
        self.assertIn("herdr-x: gone: lane close herdr-x", done.stdout)
        self.assertIn("Re-arm: lane watch lane-r", done.stdout)
        herdr_calls = [json.loads(line) for line in self.herdr_log.read_text().splitlines()]
        self.assertIn(["agent", "get", "herdr-x"], [call[:3] for call in herdr_calls])
        self.assertTrue(any(block in call for call in self.calls()[before:]), "the Rex lane asked on Rex")
        self.assertFalse(any("herdr-x" in call for call in self.calls()[before:]), "the Herdr lane never on Rex")

    def test_status_read_own_pane_and_checkpoint(self) -> None:
        record = self.start("lane-r")
        block = record["pane_id"]
        rows = json.loads(self.lane("status", "--json").stdout)
        self.assertEqual([(row["lane"], row["state"]) for row in rows], [("lane-r", "idle")])
        self.assertIn("fake agent ready", self.lane("read", "lane-r").stdout)
        mine = self.lane("status").stdout.splitlines()[0]  # the caller's own pane (`whoami` until #234)
        self.assertEqual(mine, f"own pane: {CALLER}  tab window:00  workspace {SESSION}  label coordinator")
        noted = self.lane("checkpoint", "need a decision", REX_BLOCK=block, LOOMATIC_LANE="lane-r",
                          CLAUDE_CODE_SESSION_ID="lane-session")
        self.assertEqual(noted.returncode, 0, noted.stderr)
        self.assertIn("checkpoint recorded for lane lane-r", noted.stdout)
        self.assertIn("need a decision", (self.lanes / "lane-r/.meta/checkpoints").read_text())
        self.assertIn("notice: Lane lane-r: checkpoint: need a decision", noted.stderr)
        self.assertFalse((self.lanes / "notices.jsonl").exists())  # the retired lane guard's spool is gone
        nested = self.lane("start", "lane-n", "--kind", "claude", "--cwd", str(self.cwd), REX_BLOCK=block,
                           LOOMATIC_LANE="lane-r")
        self.assertNotEqual(nested.returncode, 0)
        self.assertIn("refused inside lane lane-r", nested.stderr)
        self.assertIn("lane checkpoint", nested.stderr)

    def test_lane_drives_a_rex_lane_by_its_record(self) -> None:
        self.start("lane-h")
        done = self.lane("read", "lane-h", tool=HERDR_LANE, MUX_BACKEND="herdr", REX_BLOCK="", HERDR_ENV="1")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("fake agent ready", done.stdout)

    def test_an_exited_block_rex_keeps_open_has_no_agent(self) -> None:
        # The block's process is gone and Rex keeps the block (close_on_exit false): no agent, not unknown.
        record = self.start("lane-k")
        block = record["pane_id"]
        process = json.loads(subprocess.run([str(self.bin / "rex"), "block", "call", "-b", block, "process"],
                                            env=self.env(), capture_output=True, text=True, check=True).stdout)
        for pid in {process["child"]["pid"], process["foreground"]["pid"]}:
            os.killpg(pid, signal.SIGKILL)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            done = subprocess.run([str(self.bin / "rex"), "block", "call", "-b", block, "process"], env=self.env(),
                                  capture_output=True, text=True, check=True)
            if json.loads(done.stdout)["child"] is None:
                break
            time.sleep(0.1)
        rows = json.loads(self.lane("status", "--json").stdout)
        self.assertEqual(rows[0]["state"], "no agent")

    def test_lane_status_judges_a_rex_lane_on_rex(self) -> None:
        self.start("lane-h")
        # Herdr is down: the Rex lane is still asked on Rex, and its live Rex coordinator is no orphan.
        done = self.lane("status", "--all", "--json", tool=HERDR_LANE, MUX_BACKEND="herdr", REX_BLOCK="", HERDR_ENV="1")
        rows = json.loads(done.stdout)
        self.assertEqual([(row["lane"], row["state"], row["orphaned"]) for row in rows], [("lane-h", "idle", False)])
        # Herdr is up and the harness exited: its block lives on (no agent), never judged by Herdr's panes.
        sent = self.lane("send", "lane-h", "exit", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        herdr = self.with_herdr()
        done = self.lane("status", "--all", "--json", tool=HERDR_LANE, MUX_BACKEND="herdr", REX_BLOCK="", HERDR_PANE_ID=HERDR_COORDINATOR,
                         **herdr)
        rows = json.loads(done.stdout)
        self.assertEqual([(row["state"], row["orphaned"]) for row in rows], [("no agent", False)])
        # Its Rex coordinator's block is gone: an orphan.
        with self.edit_state() as state:
            del state["blocks"][CALLER]
        done = self.lane("status", "--all", "--json", tool=HERDR_LANE, MUX_BACKEND="herdr", REX_BLOCK="", HERDR_PANE_ID=HERDR_COORDINATOR,
                         **herdr)
        self.assertTrue(json.loads(done.stdout)[0]["orphaned"])

    def test_lane_on_rex_status_judges_a_herdr_backend_lane_on_herdr(self) -> None:
        self.herdr_backend_lane_record("herdr-x", "w1:p2")
        herdr = self.with_herdr(lanes=("herdr-x",))
        rows = json.loads(self.lane("status", "--all", "--json", **herdr).stdout)
        self.assertEqual([(row["lane"], row["state"], row["orphaned"]) for row in rows], [("herdr-x", "idle", False)])
        # Rex is not reachable: the Herdr lane is still asked on Herdr.
        done = self.lane("status", "--all", "--json", FAKE_REX_STATE=str(self.tmp / "no-rex.json"), **herdr)
        rows = json.loads(done.stdout)
        self.assertEqual([(row["state"], row["orphaned"]) for row in rows], [("idle", False)])
        # Its Herdr coordinator pane is gone: an orphan.
        herdr = self.with_herdr(coordinator_alive=False, lanes=("herdr-x",))
        rows = json.loads(self.lane("status", "--all", "--json", **herdr).stdout)
        self.assertTrue(rows[0]["orphaned"])

    def test_with_no_backend_chosen_record_keyed_commands_follow_their_records(self) -> None:
        # No built-in backend. Outside any session, without MUX_BACKEND or this machine's config (HOME
        # is a temporary one without config.toml), `lane` runs each lane's command on its record's backend, and
        # stops what needs a backend of its own (start, reroute) with exit 2 and the fix, before doing anything.
        record = self.start("lane-r")  # a Rex lane, started from its Rex coordinator's block
        self.herdr_backend_lane_record("herdr-x", "w1:p2")
        herdr = self.with_herdr(lanes=("herdr-x",))
        none = {"REX_BLOCK": "", **herdr}
        self.assertFalse((self.home / ".config/mux/config.toml").exists())
        rows = json.loads(self.lane("status", "--json", **none).stdout)  # every record: there is no own pane
        self.assertEqual(sorted((row["lane"], row["state"]) for row in rows), [("herdr-x", "idle"), ("lane-r", "idle")])
        self.assertIn("fake agent ready", self.lane("read", "lane-r", **none).stdout)
        result = self.tmp / "result.md"
        result.write_text("all good\nRESULT: done\n")
        done = self.lane("result", "lane-r", "--file", str(result), **none)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("RESULT: done", done.stdout)
        # send and its wait: through Rex, the record's backend (the outcome names it).
        sent = self.tmp / "sent.md"
        done = self.lane("send", "lane-r", f"work:0.3:{sent}:RESULT: done", "--until-file", str(sent),
                         "--timeout-min", "1", **none)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("Rex lane lane-r", done.stdout)
        self.assertIn("RESULT: done", done.stdout)
        # watch: the Herdr lane on Herdr (its agent gone, reported at once).
        self.with_herdr(lanes=())
        done = self.lane("watch", "herdr-x", "--foreground", "--timeout-min", "0.5", **none)
        self.assertIn("Herdr lane herdr-x: no agent in its pane", done.stdout, done.stdout + done.stderr)
        before = len(self.calls())
        refused = self.lane("start", "lane-new", "--kind", "claude", "--cwd", str(self.cwd), **none)
        self.assertEqual((refused.returncode, refused.stdout), (2, ""))
        self.assertIn("lane start: no backend chosen", refused.stderr)
        self.assertIn("run `mux backend set rex|herdr`", refused.stderr)
        self.assertEqual(self.calls()[before:], [], "a refused command calls no multiplexer")
        # status names no own pane then, with the fix, and lists the records (#234: `whoami` exited 2 here).
        listed = self.lane("status", **none)
        self.assertEqual(listed.returncode, 0, listed.stderr)
        self.assertTrue(listed.stdout.startswith("own pane: unknown (no backend chosen"), listed.stdout)
        self.assertIn("run `mux backend set rex|herdr`", listed.stdout.splitlines()[0])
        self.assertFalse((self.lanes / "lane-new/.meta/lane.json").exists())
        # A lane name with no record has no backend either.
        refused = self.lane("read", "lane-none", **none)
        self.assertEqual(refused.returncode, 2, refused.stderr)
        self.assertIn("no lane record names one", refused.stderr)
        # close: each on its own multiplexer.
        for name in ("lane-r", "herdr-x"):
            done = self.lane("close", name, **none)
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])
        self.assertFalse((self.lanes / "herdr-x/.meta/lane.json").exists())

    def test_close_from_rex_closes_a_live_herdr_coordinators_lane(self) -> None:
        """#159: a live Herdr coordinator never blocks a close from a Rex pane."""
        self.herdr_backend_lane_record("herdr-x", "w1:p2")
        herdr = self.with_herdr(lanes=("herdr-x",))
        done = self.lane("close", "herdr-x", **herdr)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("closed and released", done.stdout)
        # Its coordinator itself (a Herdr pane running `lane` on Rex) may close it.
        self.herdr_backend_lane_record("herdr-y", "w1:p2")
        herdr = self.with_herdr(lanes=("herdr-y",))
        done = self.lane("close", "herdr-y", HERDR_PANE_ID=HERDR_COORDINATOR, **herdr)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        # Its coordinator pane gone: anyone may release it.
        self.herdr_backend_lane_record("herdr-z", "w1:p2")
        herdr = self.with_herdr(coordinator_alive=False, lanes=("herdr-z",))
        done = self.lane("close", "herdr-z", **herdr)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)

    def test_lane_close_from_herdr_closes_a_live_rex_coordinators_lane(self) -> None:
        """#159: a live Rex coordinator never blocks a close from a Herdr pane outside its terminal."""
        record = self.start("lane-h")
        herdr = self.with_herdr()
        done = self.lane("close", "lane-h", tool=HERDR_LANE, MUX_BACKEND="herdr", REX_BLOCK="", HERDR_PANE_ID=HERDR_COORDINATOR,
                         **herdr)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])

    def test_a_lane_without_its_marker_cannot_start_lanes_through_the_other_launcher(self) -> None:
        # LOOMATIC_LANE is unset (a stripped environment): the caller's own pane is found on its multiplexer.
        record = self.start("lane-m")
        nested = self.lane("start", "nested-1", "--kind", "claude", "--cwd", str(self.cwd), tool=HERDR_LANE,
                           MUX_BACKEND="herdr", REX_BLOCK=record["pane_id"], CLAUDE_CODE_SESSION_ID="lane-session")
        self.assertNotEqual(nested.returncode, 0)
        self.assertIn("refused inside lane lane-m", nested.stderr)
        self.herdr_backend_lane_record("herdr-x", "w1:p2")
        herdr = self.with_herdr(lanes=("herdr-x",))
        nested = self.lane("start", "nested-2", "--kind", "claude", "--cwd", str(self.cwd), REX_BLOCK="",
                           HERDR_PANE_ID="w1:p2", MUX_BACKEND="rex", CLAUDE_CODE_SESSION_ID="lane-session", **herdr)
        self.assertNotEqual(nested.returncode, 0)
        self.assertIn("refused inside lane herdr-x", nested.stderr)
        self.assertFalse((self.lanes / "nested-1/.meta/lane.json").exists() or (self.lanes / "nested-2/.meta/lane.json").exists())

    def test_a_rex_start_counts_live_herdr_backend_lanes(self) -> None:
        self.herdr_backend_lane_record("herdr-w", "w1:p2")
        herdr = self.with_herdr(lanes=("herdr-w",))
        heavy = self.tmp / "lane-heavy"
        heavy.write_text("import json\nprint(json.dumps({'load': [0.1], 'cores': 8, 'lane_budget': 1, "
                         "'slots': [], 'max': 2}))\n")
        done = self.lane("start", "lane-b", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle",
                         **constants({"mux_lane.api.HEAVY_BIN": str(heavy)}), **herdr)
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("1 lane(s) reach the cap of 1", done.stderr)
        self.assertIn("herdr-w (idle", done.stderr)
        done = self.lane("start", "lane-w", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle",
                         **herdr)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn(f"warning: lane herdr-w already works in {os.path.realpath(self.cwd)}: one writer per worktree", done.stdout)  # macOS: /var -> /private/var

    # cross-session scoping and moved blocks -----------------------------------------------------

    def test_cross_session_look_send_and_close(self) -> None:
        other = "session:02-other"
        with self.edit_state() as state:
            state["sessions"] = [{"session_id": SESSION, "label": "test"}, {"session_id": other, "label": "other"}]
        started = self.lane("start", "lane-other", "--kind", "claude", "--cwd", str(self.cwd),
                            "--workspace", other, FAKE_AGENT_MODE="idle", REX_SESSION=SESSION)
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        record = self.record("lane-other")
        block = record["pane_id"]
        self.assertEqual(record["workspace_id"], other)
        # own_pane (status's own pane line) keeps REX_BLOCK and REX_SESSION.
        mine = self.lane("status", REX_SESSION=SESSION).stdout.splitlines()[0]
        self.assertTrue(mine.startswith(f"own pane: {CALLER}  "), mine)
        self.assertIn(f"  workspace {SESSION}  ", mine)
        # look (via status) and read from SESSION on a lane in session:02-other:
        rows = json.loads(self.lane("status", "--json", REX_SESSION=SESSION).stdout)
        self.assertEqual([(row["lane"], row["state"]) for row in rows], [("lane-other", "idle")])
        self.assertIn("fake agent ready", self.lane("read", "lane-other", REX_SESSION=SESSION).stdout)
        # send from SESSION to lane in session:02-other:
        result = self.tmp / "cross-result.md"
        sent = self.lane("send", "lane-other", f"work:0.2:{result}:RESULT: done", "--until-file", str(result),
                         "--timeout-min", "1", REX_SESSION=SESSION)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("RESULT: done", sent.stdout)
        # close from SESSION closes the block in session:02-other and releases the record:
        closed = self.lane("close", "lane-other", REX_SESSION=SESSION)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn(block, self.rex_state()["blocks"])
        self.assertFalse((self.lanes / "lane-other/.meta/lane.json").exists())

    def test_moved_block_event_not_found_inspects_and_retries(self) -> None:
        other = "session:02-other"
        record = self.start("lane-moved")
        block = record["pane_id"]
        self.assertEqual(record["workspace_id"], SESSION)
        # Move the block to another session after start (record still names SESSION).
        with self.edit_state() as state:
            state["sessions"] = [{"session_id": SESSION, "label": "test"}, {"session_id": other, "label": "other"}]
            state["blocks"][block]["session"] = other
            for window in state["windows"]:
                if window["window_id"] == record["tab_id"]:
                    window["session"] = other
        before_calls = len(self.calls())
        result = self.tmp / "moved-result.md"
        sent = self.lane("send", "lane-moved", f"work:0.2:{result}:RESULT: done", "--until-file", str(result),
                         "--timeout-min", "1", REX_SESSION=SESSION)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("RESULT: done", sent.stdout)
        send_calls = self.calls()[before_calls:]
        pastes = [i for i, call in enumerate(send_calls) if call[:3] == ["api", "call", "block.event"]]
        self.assertEqual(len(pastes), 2, send_calls)
        self.assertEqual(json.loads(send_calls[pastes[0]][3])["session_id"], SESSION)
        self.assertEqual(json.loads(send_calls[pastes[1]][3])["session_id"], other)
        between = send_calls[pastes[0] + 1:pastes[1]]
        self.assertIn(["block", "inspect", block, "--json"], between)
        closed = self.lane("close", "lane-moved", REX_SESSION=SESSION)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn(block, self.rex_state()["blocks"])


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
