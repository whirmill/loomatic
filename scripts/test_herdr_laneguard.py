#!/usr/bin/env python3
"""The laneguard Herdr plugin notifies only for a blocked lane with no armed wait, or a coordinator that
stops while lanes it started need a wait nobody armed, and hands a gone herdr-service pane to
`herdr-service closed`; fake herdr and herdr-service, no server."""
from __future__ import annotations

import ast
import hashlib
import importlib.machinery
import importlib.util
import json
import os
import subprocess
import threading
import time
import sys
import tempfile
import tomllib
import unittest
import unittest.mock
from pathlib import Path
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
PLUGIN = ROOT / "herdr/plugins/laneguard"
LANE_TOOL = ROOT / "herdr/bin/herdr-lane"
FAKE_HERDR = """#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "pane get") echo "{\\"result\\":{\\"pane\\":{\\"pane_id\\":\\"$3\\",\\"label\\":\\"${FAKE_LABEL}\\"}}}" ;;
  "agent get") [ -f "$FAKE_AGENTS/$3" ] || exit 1
    echo "{\\"result\\":{\\"agent\\":{\\"agent_status\\":\\"$(cat "$FAKE_AGENTS/$3")\\"}}}" ;;
esac
"""


class LaneguardTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        base = Path(self.tmp.name)
        self.herdr = base / "herdr"
        self.herdr.write_text(FAKE_HERDR)
        self.herdr.chmod(0o755)
        self.log = base / "calls.log"
        self.lanes = base / "state/herdr-lane"
        self.lanes.mkdir(parents=True)
        (self.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "kind": "codex"}))
        self.agents = base / "agents"  # agent name or pane ID -> its Herdr agent state
        self.agents.mkdir()
        self.services = base / "state/herdr-service"
        self.services.mkdir(parents=True)
        (self.services / "tunnel.json").write_text(json.dumps({"pane_id": "w1:p6", "command": ["ssh", "-N", "box"]}))
        self.service_bin = base / "herdr-service"
        self.service_bin.write_text('import os, sys\nopen(os.environ["FAKE_LOG"], "a").write("herdr-service " + " ".join(sys.argv[1:]) + " PATH=" + os.environ["PATH"].split(os.pathsep)[0] + "\\n")\n')
        self.env = {**os.environ, "HERDR_BIN_PATH": str(self.herdr), "FAKE_LOG": str(self.log),
                    "XDG_STATE_HOME": str(base / "state"), "HERDR_PLUGIN_STATE_DIR": str(base / "plugin"),
                    "FAKE_LABEL": "", "FAKE_AGENTS": str(self.agents), "HERDR_LANEGUARD_SETTLE_S": "0",
                    "LANE_GUARD_SETTLE_S": "",
                    "HERDR_SERVICE_BIN": str(base / "herdr-service"), "HERDR_LANE_BIN": str(LANE_TOOL)}
        self.sleepers: list[subprocess.Popen] = []

    def tearDown(self) -> None:
        for sleeper in self.sleepers:
            sleeper.kill()
            sleeper.wait()
        self.tmp.cleanup()

    def fire(self, pane: str, status: str, kind: str = "pane_agent_status_changed", prefix: str = "herdr notification",
             **env: str) -> list[str]:
        self.log.write_text("")
        event = {"event": kind, "data": {"pane_id": pane, "workspace_id": "w1", "agent_status": status}}
        result = subprocess.run([sys.executable, str(PLUGIN / "laneguard.py")], capture_output=True, text=True,
                                env={**self.env, "HERDR_PLUGIN_EVENT_JSON": json.dumps(event), **env}, timeout=30)
        self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))
        return [line for line in self.log.read_text().splitlines() if line.startswith(prefix)]

    def test_a_blocked_lane_without_a_wait_notifies_once_per_event(self) -> None:
        shown = self.fire("w1:p4", "blocked")
        self.assertEqual(len(shown), 1)
        self.assertIn("herdr notification show Lane fix-auth is blocked --body No herdr-lane wait is armed on fix-auth", shown[0])
        self.assertIn("herdr agent read fix-auth --source recent-unwrapped", shown[0])
        self.assertIn("herdr-lane wait fix-auth", shown[0])
        self.assertTrue(shown[0].endswith("--sound request"))

    def test_a_moved_lane_is_found_by_its_label(self) -> None:
        self.assertEqual(len(self.fire("w2:p9", "blocked", FAKE_LABEL="fix-auth")), 1)

    def test_an_armed_wait_other_states_and_other_panes_stay_silent(self) -> None:
        sleeper = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", "herdr-lane", "wait", "fix-auth"])
        self.sleepers.append(sleeper)
        (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": sleeper.pid, "until_file": None}))
        self.assertEqual(self.fire("w1:p4", "blocked"), [])
        (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": 999999, "until_file": None}))
        self.assertEqual(len(self.fire("w1:p4", "blocked")), 1)  # a dead wait does not count
        for status in ("idle", "working", "done", "unknown"):  # no result file recorded
            self.assertEqual(self.fire("w1:p4", status), [])
        self.assertEqual(self.fire("w1:p7", "blocked"), [])  # not a recorded lane

    def sleeper(self, *argv: str) -> int:
        process = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", *argv])
        self.sleepers.append(process)
        return process.pid

    def test_a_pid_file_counts_only_for_a_wait_on_that_lane(self) -> None:
        # A reused pid of another lane's wait, or of any herdr-lane command, is no armed wait.
        (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": self.sleeper("herdr-lane", "wait", "fix-auth-2")}))
        self.assertEqual(len(self.fire("w1:p4", "blocked")), 1)
        (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": self.sleeper("herdr-lane", "status")}))
        self.assertEqual(len(self.fire("w1:p4", "blocked")), 1)
        (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": self.sleeper("herdr-lane", "send", "fix-auth", "x")}))
        self.assertEqual(self.fire("w1:p4", "blocked"), [])

    def test_a_lane_started_from_another_machine_is_found_by_its_mirror_record(self) -> None:
        (self.lanes / "fix-db.mirror").write_text(json.dumps({"lane": "fix-db", "pane_id": "w3:p2", "machine": "box2",
                                                             "coordinator": "w9:p1", "coordinator_host": "mac"}))
        [shown] = self.fire("w3:p2", "blocked")
        self.assertIn("Lane fix-db is blocked on box2 (coordinator: mac)", shown)
        self.assertIn("herdr --machine box2 agent read fix-db --source recent-unwrapped", shown)
        self.assertIn("herdr-lane wait fix-db", shown)
        # Its remote watch here arms it.
        (self.lanes / "fix-db.remote-pid").write_text(json.dumps(
            {"pid": self.sleeper("herdr-lane", "remote", "watch", "--protocol", "2", "--lane", "fix-db"), "lane": "fix-db"}))
        self.assertEqual(self.fire("w3:p2", "blocked"), [])

    def test_a_start_record_of_a_lane_on_another_machine_never_matches_a_pane_here(self) -> None:
        (self.lanes / "far.lane").write_text(json.dumps({"pane_id": "w1:p9", "machine": "box2", "target": "me@box"}))
        self.assertEqual(self.fire("w1:p9", "blocked"), [])

    def test_the_record_pane_wins_over_a_label(self) -> None:
        (self.lanes / "other.lane").write_text(json.dumps({"pane_id": "w1:p8"}))
        [shown] = self.fire("w1:p8", "blocked", FAKE_LABEL="fix-auth")
        self.assertIn("Lane other is blocked", shown)

    def test_a_fresh_result_nobody_waits_for_notifies_once(self) -> None:
        result = Path(self.tmp.name) / "result.md"
        record = json.loads((self.lanes / "fix-auth.lane").read_text())
        (self.lanes / "fix-auth.lane").write_text(json.dumps({**record, "result_file": str(result)}))
        (self.lanes / "fix-auth.sent").write_text(json.dumps({"time": time.time() - 60}))
        self.assertEqual(self.fire("w1:p4", "idle"), [])  # no file yet
        result.write_text("findings\nRESULT: done\n")
        [shown] = self.fire("w1:p4", "idle")
        self.assertIn("Lane fix-auth has a result nobody is waiting for", shown)
        self.assertIn("ends with 'RESULT: done' and no herdr-lane wait is armed", shown)
        told = self.lanes / "fix-auth.announced"  # written atomically (mux_shared.replace_file), as herdr-lane does
        self.assertEqual((told.read_text(), told.stat().st_mode & 0o777), (hashlib.sha256(result.read_bytes()).hexdigest(), 0o644))
        # Told to the user, not delivered to the coordinator, so its next watch still reports it.
        self.assertFalse((self.lanes / "fix-auth.seen").exists())
        self.assertEqual(list(self.lanes.glob(".*.tmp")), [])
        self.assertEqual(self.fire("w1:p4", "done"), [])  # the same result: told once
        result.write_text("findings\nRESULT: BLOCKED which port?\n")
        self.assertEqual(len(self.fire("w1:p4", "idle")), 1)
        result.write_text("findings\nRESULT: done, delivered\n")
        (self.lanes / "fix-auth.seen").write_text(hashlib.sha256(result.read_bytes()).hexdigest())
        self.assertEqual(self.fire("w1:p4", "idle"), [])  # a wait delivered it a moment ago
        (self.lanes / "fix-auth.sent").write_text(json.dumps({"time": time.time() + 60}))  # a later send
        result.write_text("findings\nRESULT: BLOCKED which port? (old)\n")
        self.assertEqual(self.fire("w1:p4", "idle"), [])  # written before the last send: not fresh

    def test_a_later_send_with_the_same_result_text_is_announced_again(self) -> None:
        # Delivery is per send: the .seen digest of an earlier send's "RESULT: done" does not hide the next one.
        result = Path(self.tmp.name) / "result.md"
        record = json.loads((self.lanes / "fix-auth.lane").read_text())
        (self.lanes / "fix-auth.lane").write_text(json.dumps({**record, "result_file": str(result)}))
        sent = self.lanes / "fix-auth.sent"
        sent.write_text(json.dumps({"time": time.time() - 120}))
        result.write_text("RESULT: done\n")
        seen = self.lanes / "fix-auth.seen"
        seen.write_text(hashlib.sha256(result.read_bytes()).hexdigest())  # a wait delivered the first send's
        os.utime(seen, (time.time() - 60, time.time() - 60))
        self.assertEqual(self.fire("w1:p4", "idle"), [])
        sent.write_text(json.dumps({"time": time.time() - 30}))  # a second send, after that delivery
        os.utime(result, None)
        [shown] = self.fire("w1:p4", "idle")
        self.assertIn("Lane fix-auth has a result nobody is waiting for", shown)
        self.assertEqual(self.fire("w1:p4", "done"), [])  # told once for this send

    def test_a_gone_coordinator_pane_names_its_open_lanes_once(self) -> None:
        (self.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "coordinator": "w1:p1"}))
        (self.lanes / "far.lane").write_text(json.dumps({"pane_id": "w2:p2", "coordinator": "w1:p1", "machine": "box2"}))
        (self.lanes / "theirs.lane").write_text(json.dumps({"pane_id": "w1:p5", "coordinator": "w1:p2"}))
        [shown] = self.fire("w1:p1", "", kind="pane_exited")
        self.assertIn("Coordinator pane w1:p1 is gone with 2 open lane(s)", shown)
        self.assertIn("far (on box2), fix-auth", shown)
        self.assertNotIn("theirs", shown)
        self.assertEqual(self.fire("w1:p1", "", kind="pane_closed"), [])  # both events fire for one pane

    def test_a_gone_service_pane_goes_to_herdr_service_closed(self) -> None:
        for kind in ("pane_exited", "pane_closed"):
            [call] = self.fire("w1:p6", "", kind=kind, prefix="herdr-service")
            self.assertEqual(call, f"herdr-service closed w1:p6 PATH={self.herdr.parent}")
        self.assertEqual(self.fire("w1:p6", "", kind="pane_closed", prefix="herdr-service",
                                   HERDR_PLUGIN_EVENT="pane.closed"), [f"herdr-service closed w1:p6 PATH={self.herdr.parent}"])
        self.assertEqual(self.fire("w1:p4", "", kind="pane_closed", prefix="herdr"), [])  # a lane, not a service
        self.assertEqual(self.fire("w1:p6", "blocked", prefix="herdr-service"), [])  # other events do not reach it
        self.assertEqual(self.fire("w1:p6", "", kind="pane_closed", prefix="herdr",
                                   HERDR_SERVICE_BIN="/nonexistent", HOME=self.tmp.name, PATH=system_path()), [])

    def test_service_hook_passes_the_observed_generation_but_ignores_stopped_specs(self) -> None:
        record = self.services / "tunnel.json"
        data = {"pane_id": "w1:p6", "token": "generation", "command": ["ssh", "-N", "box"]}
        record.write_text(json.dumps(data))
        self.assertEqual(self.fire("w1:p6", "", kind="pane_closed", prefix="herdr-service"),
                         [f"herdr-service closed w1:p6 --name tunnel --token generation PATH={self.herdr.parent}"])
        # Even a retained/stale pane reference in a deliberately stopped record is not an owned pane.
        record.write_text(json.dumps({**data, "stopped_at": 1}))
        self.assertEqual(self.fire("w1:p6", "", kind="pane_exited", prefix="herdr-service"), [])

    def coordinate(self, states: dict[str, str], **lanes: dict) -> None:
        """Lanes started by coordinator pane w1:p1 (it is idle), and the Herdr agent states."""
        for lane, record in lanes.items():
            (self.lanes / f"{lane}.lane").write_text(json.dumps({"coordinator": "w1:p1", **record}))
        for name, state in {"w1:p1": "idle", **states}.items():
            (self.agents / name).write_text(state)

    def test_an_idle_coordinator_with_lanes_nobody_waits_on_notifies_once_per_spell(self) -> None:
        result = Path(self.tmp.name) / "result.md"
        self.coordinate({"fix-db": "working", "fix-ui": "blocked", "fix-old": "idle", "fix-new": "done"},
                        **{"fix-db": {"pane_id": "w1:p5"}, "fix-ui": {"pane_id": "w1:p6"},
                           "fix-old": {"pane_id": "w1:p7"}, "fix-new": {"pane_id": "w1:p8", "result_file": str(result)}})
        result.write_text("RESULT: done\n")
        (self.lanes / "theirs.lane").write_text(json.dumps({"pane_id": "w1:p9", "coordinator": "w1:p2"}))
        (self.agents / "theirs").write_text("working")
        [shown] = self.fire("w1:p1", "idle")
        self.assertIn("Coordinator pane w1:p1 stopped with 3 lane(s) nobody waits on", shown)
        self.assertIn("Lanes: fix-db (working), fix-new (done, result unread), fix-ui (blocked).", shown)
        self.assertIn("herdr-lane watch fix-db fix-new fix-ui ", shown)
        self.assertNotIn("fix-old", shown)  # settled, nothing unread
        self.assertNotIn("theirs", shown)  # another coordinator's lane
        self.assertEqual(self.fire("w1:p1", "done"), [])  # the same idle spell
        self.assertEqual(self.fire("w1:p1", "idle"), [])
        self.assertEqual(self.fire("w1:p1", "working"), [])  # it works again: the spell ends
        self.assertEqual(len(self.fire("w1:p1", "done")), 1)
        log = self.log.read_text()
        self.assertNotIn("send", log)  # never types into, focuses or closes a pane
        self.assertNotIn("focus", log)
        self.assertNotIn("close", log)

    def test_a_result_announced_to_the_user_is_still_unread_for_its_coordinator(self) -> None:
        """laneguard's own notice is no delivery; only a wait or watch (`.seen`) is."""
        result = Path(self.tmp.name) / "result.md"
        self.coordinate({"fix-new": "done"}, **{"fix-new": {"pane_id": "w1:p8", "result_file": str(result)}})
        (self.lanes / "fix-new.sent").write_text(json.dumps({"time": time.time() - 60}))
        result.write_text("RESULT: done\n")
        [told] = self.fire("w1:p8", "done")
        self.assertIn("Lane fix-new has a result nobody is waiting for", told)
        [shown] = self.fire("w1:p1", "idle")
        self.assertIn("Lanes: fix-new (done, result unread).", shown)
        self.assertEqual(self.fire("w1:p1", "working"), [])  # a new idle spell
        (self.lanes / "fix-new.seen").write_text(hashlib.sha256(result.read_bytes()).hexdigest())  # a watch told it
        self.assertEqual(self.fire("w1:p1", "idle"), [])

    def test_armed_lanes_settled_lanes_and_other_panes_stay_silent(self) -> None:
        self.coordinate({"fix-db": "working", "fix-ui": "blocked", "fix-old": "idle"},
                        **{"fix-db": {"pane_id": "w1:p5"}, "fix-ui": {"pane_id": "w1:p6"}, "fix-old": {"pane_id": "w1:p7"},
                           "fix-gone": {"pane_id": "w1:p8"}})
        (self.lanes / "fix-db.pid").write_text(json.dumps({"pid": self.sleeper("herdr-lane", "wait", "fix-db")}))
        (self.lanes / "fix-ui.watch").write_text(json.dumps({"pid": self.sleeper("herdr-lane", "watch", "fix-db", "fix-ui",
                                                                                   "--foreground"), "lane": "fix-ui"}))
        self.assertEqual(self.fire("w1:p1", "idle"), [])  # every open lane has a live wait or watch
        self.assertFalse(list(self.lanes.glob(".laneguard-idle-*")))
        (self.lanes / "fix-db.pid").unlink()
        (self.agents / "fix-db").write_text("idle")
        self.assertEqual(self.fire("w1:p1", "done"), [])  # no open lane needs a wait
        self.assertEqual(self.fire("w1:p3", "idle"), [])  # a pane that started no lane

    def test_a_wait_armed_or_work_resumed_during_the_settle_stays_silent(self) -> None:
        self.coordinate({"fix-db": "working"}, **{"fix-db": {"pane_id": "w1:p5"}})
        pid = self.sleeper("herdr-lane", "wait", "fix-db")
        timer = threading.Timer(0.3, lambda: (self.lanes / "fix-db.pid").write_text(json.dumps({"pid": pid})))
        timer.start()
        self.assertEqual(self.fire("w1:p1", "idle", HERDR_LANEGUARD_SETTLE_S="1.5"), [])
        timer.join()
        (self.lanes / "fix-db.pid").unlink()
        timer = threading.Timer(0.3, lambda: (self.agents / "w1:p1").write_text("working"))
        timer.start()
        self.assertEqual(self.fire("w1:p1", "idle", HERDR_LANEGUARD_SETTLE_S="1.5"), [])
        timer.join()
        (self.agents / "w1:p1").write_text("idle")
        started = time.monotonic()
        self.assertEqual(len(self.fire("w1:p1", "idle", HERDR_LANEGUARD_SETTLE_S="60")), 1)
        self.assertLess(time.monotonic() - started, 10)  # the settle is bounded

    def test_a_lane_whose_wait_is_armed_or_that_works_again_during_the_settle_stays_silent(self) -> None:
        """Issue #141 (as the Rex guard did): a blocked or settled lane is told only after the settle re-check, so a
        quick lane that settles before its send armed the wait (.pid written meanwhile) is no false alarm."""
        pid = self.sleeper("herdr-lane", "wait", "fix-auth")
        timer = threading.Timer(0.3, lambda: (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": pid})))
        timer.start()
        self.assertEqual(self.fire("w1:p4", "blocked", HERDR_LANEGUARD_SETTLE_S="1.5"), [])
        timer.join()
        (self.lanes / "fix-auth.pid").unlink()
        timer = threading.Timer(0.3, lambda: (self.agents / "w1:p4").write_text("working"))
        timer.start()
        self.assertEqual(self.fire("w1:p4", "blocked", HERDR_LANEGUARD_SETTLE_S="1.5"), [])
        timer.join()
        (self.agents / "w1:p4").write_text("blocked")
        self.assertEqual(len(self.fire("w1:p4", "blocked", HERDR_LANEGUARD_SETTLE_S="0.2")), 1)

    def test_the_neutral_settle_name_wins(self) -> None:
        """Issue #141: LANE_GUARD_SETTLE_S, then HERDR_LANEGUARD_SETTLE_S (the neutral name first, as everywhere)."""
        pid = self.sleeper("herdr-lane", "wait", "fix-auth")
        timer = threading.Timer(0.5, lambda: (self.lanes / "fix-auth.pid").write_text(json.dumps({"pid": pid})))
        timer.start()
        self.assertEqual(self.fire("w1:p4", "blocked", LANE_GUARD_SETTLE_S="1.5", HERDR_LANEGUARD_SETTLE_S="0"), [])
        timer.join()

    def test_a_lane_on_another_machine_is_named_as_far_as_local_records_allow(self) -> None:
        self.coordinate({}, far={"pane_id": "w1:p5", "machine": "box2", "target": "me@box"})
        (self.lanes / "fix-db.mirror").write_text(json.dumps({"pane_id": "w3:p2", "coordinator": "w1:p1",
                                                              "machine": "mac"}))  # w1:p1 of another server
        (self.agents / "fix-db").write_text("working")
        [shown] = self.fire("w1:p1", "idle")
        self.assertIn("Lanes: far (on box2, state not known here).", shown)
        self.assertIn("herdr-lane watch far ", shown)
        self.assertNotIn("fix-db", shown)
        self.assertNotIn("agent get far", self.log.read_text())  # its state is not asked of this server
        self.fire("w1:p1", "working")
        (self.lanes / "far.sent").write_text(json.dumps({"time": time.time() - 60}))
        (self.lanes / "far.result.md").write_text("RESULT: done\n")  # a wait delivered it since the last send
        self.assertEqual(self.fire("w1:p1", "idle"), [])
        (self.lanes / "far.watch").write_text(json.dumps({"pid": self.sleeper("herdr-lane", "watch", "far"), "lane": "far"}))
        (self.lanes / "far.result.md").unlink()
        self.assertEqual(self.fire("w1:p1", "idle"), [])  # its watch here arms it

    def test_internal_errors_in_the_coordinator_check_are_silent(self) -> None:
        self.coordinate({"fix-db": "working"}, **{"fix-db": {"pane_id": "w1:p5"}})
        self.assertEqual(self.fire("w1:p1", "idle", HERDR_BIN_PATH="/nonexistent/herdr"), [])
        self.lanes.chmod(0o555)  # the spell cannot be recorded
        try:
            self.assertEqual(self.fire("w1:p1", "idle"), [])
        finally:
            self.lanes.chmod(0o755)
        (self.lanes / "broken.lane").write_text("not json")
        self.assertEqual(len(self.fire("w1:p1", "idle")), 1)

    def test_failures_are_silent(self) -> None:
        self.assertEqual(self.fire("w1:p4", "blocked", HERDR_BIN_PATH="/nonexistent/herdr"), [])
        result = subprocess.run([sys.executable, str(PLUGIN / "laneguard.py")], capture_output=True, text=True,
                                env={**self.env, "HERDR_PLUGIN_EVENT_JSON": "not json"}, timeout=30)
        self.assertEqual((result.returncode, result.stderr), (0, ""))

    def test_without_the_herdr_lane_package_lane_notices_still_work(self) -> None:
        # No herdr-lane anywhere (HERDR_LANE_BIN missing, a PATH and home without it): the FALLBACK_* mirrors.
        bare = {"HERDR_LANE_BIN": str(Path(self.tmp.name) / "missing"), "HOME": str(Path(self.tmp.name) / "home"),
                "PATH": system_path()}
        self.assertEqual(len(self.fire("w1:p4", "blocked", **bare)), 1)
        self.assertEqual(len(self.fire("w2:p9", "blocked", FAKE_LABEL="fix-auth", **bare)), 1)
        (self.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "coordinator": "w1:p1"}))
        [shown] = self.fire("w1:p1", "", kind="pane_closed", **bare)
        self.assertIn("Coordinator pane w1:p1 is gone with 1 open lane(s)", shown)
        self.assertEqual((self.lanes / ".coordinator-gone-w1_p1").read_text(), "fix-auth")

    def test_the_fallbacks_mirror_the_herdr_lane_package(self) -> None:
        loader = importlib.machinery.SourceFileLoader("laneguard", str(PLUGIN / "laneguard.py"))
        guard = importlib.util.module_from_spec(importlib.util.spec_from_loader("laneguard", loader))
        loader.exec_module(guard)
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in the sources
        sys.path.insert(0, str(ROOT / "mux/lib"))
        try:
            config, state = (importlib.import_module(f"mux_lane.{name}") for name in ("config", "state"))
        finally:
            sys.path.remove(str(ROOT / "mux/lib"))
            sys.dont_write_bytecode = written
        self.assertEqual(guard.FALLBACK_LANE_NAME.pattern, config.LANE_NAME.pattern)
        (self.lanes / "bad.lane").write_text("{broken")
        (self.lanes / "list.lane").write_text("[]")
        (self.lanes / "far.mirror").write_text(json.dumps({"pane_id": "w2:p1", "machine": "m"}))
        with unittest.mock.patch.dict(os.environ, self.env):
            self.assertEqual(guard.fallback_state_dir(), state.state_dir())
            for suffix in (".lane", ".mirror"):
                self.assertEqual(guard.fallback_lane_records(suffix), state.lane_records(suffix))
            self.assertEqual(guard.herdr_lib_dir(), str(ROOT / "mux/lib"))  # with it, the package's own
            self.assertIs(guard.lane_name(), sys.modules["mux_lane.config"].LANE_NAME)

    def test_autoname_calls_herdr_like_laneguard(self) -> None:
        # Each plugin is installed on its own, without the Herdr library: herdr() is mirrored, kept equal here.
        def body(path: Path) -> str:
            [function] = [node for node in ast.parse(path.read_text()).body
                          if isinstance(node, ast.FunctionDef) and node.name == "herdr"]
            return ast.dump(ast.Module(body=function.body[1:], type_ignores=[]))  # without its docstring
        self.assertEqual(body(PLUGIN / "laneguard.py"), body(ROOT / "herdr/plugins/autoname/autoname.py"))

    def test_manifest_runs_on_agent_state_changes_and_gone_panes(self) -> None:
        manifest = tomllib.loads((PLUGIN / "herdr-plugin.toml").read_text())
        self.assertEqual(manifest["id"], "loomatic.laneguard")
        self.assertEqual([event["on"] for event in manifest["events"]],
                         ["pane.agent_status_changed", "pane.exited", "pane.closed"])
        for event in manifest["events"]:
            self.assertIn("$HERDR_PLUGIN_ROOT/laneguard.py", " ".join(event["command"]))


if __name__ == "__main__":
    unittest.main()
