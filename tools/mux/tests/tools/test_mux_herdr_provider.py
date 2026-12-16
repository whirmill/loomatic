"""The Herdr provider's own suite: its pane-state hook, the laneguard plugin (tools/mux/herdr-plugins/laneguard), a thin
Herdr hook that passes each event to the lane guard (mux_lane.guard) over HerdrProvider. Run as Herdr runs it (the
event in HERDR_PLUGIN_EVENT_JSON) against a fake herdr and a fake mux-service, no server; the handler's own cases are
test_lane_guard.py's, in process."""
from __future__ import annotations

import hashlib
import json
import os
import shutil
import subprocess
import sys
import time
import tomllib
from pathlib import Path

import pytest

from gate_python import system_path

ROOT = Path(__file__).resolve().parents[4]
PLUGIN = ROOT / "tools/mux/herdr-plugins/laneguard"
# Herdr's answers: a pane's label (FAKE_LABEL), an agent's status by its name or pane (a file in FAKE_AGENTS).
FAKE_HERDR = """#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "pane get") echo "{\\"result\\":{\\"pane\\":{\\"pane_id\\":\\"$3\\",\\"label\\":\\"${FAKE_LABEL}\\"}}}" ;;
  "agent get") [ -f "$FAKE_AGENTS/$3" ] || { echo '{"error":{"code":"agent_not_found"}}'; exit 1; }
    echo "{\\"result\\":{\\"agent\\":{\\"agent_status\\":\\"$(cat "$FAKE_AGENTS/$3")\\"}}}" ;;
  "notification show") echo '{"result":{"type":"ok"}}' ;;
esac
"""
FAKE_SERVICE = """import os, sys
open(os.environ["FAKE_LOG"], "a").write("mux-service " + " ".join(sys.argv[1:]) + " MUX_BACKEND="
    + os.environ.get("MUX_BACKEND", "") + " PATH=" + os.environ["PATH"].split(os.pathsep)[0] + "\\n")
"""


class Hook:
    def __init__(self, base: Path) -> None:
        self.base = base
        self.bin = base / "bin"
        self.bin.mkdir()
        self.herdr = self.bin / "herdr"
        self.herdr.write_text(FAKE_HERDR)
        self.herdr.chmod(0o755)
        (base / "mux-service").write_text(FAKE_SERVICE)
        self.log = base / "calls.log"
        self.lanes = base / "state/lane"
        self.lanes.mkdir(parents=True)
        (self.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "kind": "codex"}))
        self.agents = base / "agents"
        self.agents.mkdir()
        self.services = base / "state/herdr-service"
        self.services.mkdir()
        (base / "home").mkdir()
        # A home and PATH without lane, herdr-service or mux-service: the plugin's library is the repository's.
        self.env = {"HOME": str(base / "home"), "PATH": system_path(), "HERDR_BIN_PATH": str(self.herdr),
                    "FAKE_LOG": str(self.log), "XDG_STATE_HOME": str(base / "state"), "FAKE_LABEL": "",
                    "FAKE_AGENTS": str(self.agents), "LANE_GUARD_SETTLE_S": "0", "LANE_BIN": str(base / "missing"),
                    "LANE_GUARD_SERVICE_BIN": str(base / "mux-service")}

    def fire(self, pane: str, status: str = "", kind: str = "pane_agent_status_changed", prefix: str = "herdr notification",
             plugin: Path = PLUGIN / "laneguard.py", **env: str) -> list[str]:
        self.log.write_text("")
        event = {"event": kind, "data": {"pane_id": pane, "workspace_id": "w1", "agent_status": status}}
        result = subprocess.run([sys.executable, str(plugin)], capture_output=True, text=True, timeout=30,
                                env={**self.env, "HERDR_PLUGIN_EVENT_JSON": json.dumps(event), **env})
        assert (result.returncode, result.stdout, result.stderr) == (0, "", "")
        return [line for line in self.log.read_text().splitlines() if line.startswith(prefix)]


@pytest.fixture
def hook(tmp_path: Path) -> Hook:
    return Hook(tmp_path)


def test_the_plugin_keeps_its_id_events_launcher_and_one_installed_root() -> None:
    """Upgraded homes: the same plugin id at the same installed root, so `herdr plugin link` updates the one link in
    place (never two plugins); the same events, each through the recorded-Python launcher."""
    manifest = tomllib.loads((PLUGIN / "herdr-plugin.toml").read_text())
    assert manifest["id"] == "loomatic.laneguard"
    assert [event["on"] for event in manifest["events"]] == ["pane.agent_status_changed", "pane.exited", "pane.closed"]
    launcher = ("py=\"$HOME/.local/lib/loomatic/python3\"; [ -f \"$py\" ] && [ -x \"$py\" ] || py=python3; "
                "exec \"$py\" \"$HERDR_PLUGIN_ROOT/laneguard.py\"")
    assert [event["command"] for event in manifest["events"]] == [["/bin/sh", "-c", launcher]] * 3
    roots = [root for root in tomllib.loads((ROOT / "installer/manifest.toml").read_text())["components"]["herdr"]
             ["sync_roots"] if root["source"].startswith("tools/mux/herdr-plugins/laneguard")]
    assert roots == [{"source": "tools/mux/herdr-plugins/laneguard", "target": "~/.local/share/herdr/plugins/laneguard",
                      "type": "dir", "delete": True}]
    ids = [tomllib.loads(path.read_text())["id"] for path in (ROOT / "tools/mux/herdr-plugins").glob("*/herdr-plugin.toml")]
    assert ids.count("loomatic.laneguard") == 1


def test_a_blocked_lane_with_no_wait_is_a_herdr_notification(hook: Hook) -> None:
    [shown] = hook.fire("w1:p4", "blocked")
    assert shown.startswith("herdr notification show Lane fix-auth is blocked --body No lane wait is armed on "
                            "fix-auth. Read the dialog in full: herdr agent read fix-auth --source recent-unwrapped;")
    assert shown.endswith("then re-arm: lane wait fix-auth. --sound request")
    assert "herdr agent get fix-auth" in hook.log.read_text()  # asked by the agent's name first


def test_a_gone_service_pane_goes_to_mux_service_closed_on_herdr_unless_stopped_deliberately(hook: Hook) -> None:
    record = hook.services / "tunnel.json"
    record.write_text(json.dumps({"pane_id": "w1:p6", "token": "generation", "command": ["ssh", "-N", "box"]}))
    called = f"mux-service closed w1:p6 --name tunnel --token generation MUX_BACKEND=herdr PATH={hook.bin}"
    for kind in ("pane_exited", "pane_closed"):
        assert hook.fire("w1:p6", kind=kind, prefix="mux-service") == [called]
    assert hook.fire("w1:p6", kind="pane_closed", prefix="mux-service", HERDR_PLUGIN_EVENT="pane.closed") == [called]
    assert hook.fire("w1:p6", "blocked", prefix="mux-service") == []  # other events do not reach it
    record.write_text(json.dumps({"pane_id": "w1:p6", "token": "generation", "stopped_at": 1}))
    assert hook.fire("w1:p6", kind="pane_exited", prefix="mux-service") == []  # a deliberate stop


def test_a_long_notice_reaches_herdr_uncut(hook: Hook) -> None:
    """Herdr shortens a notification body to 400 characters unless asked for the whole (HerdrProvider.notify); the
    lane guard's notices end with the command to type, so they reach Herdr whole, as the plugin's always did."""
    result = hook.base / f"{'long-result-file-name-' * 6}result.md"
    (hook.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "result_file": str(result)}))
    (hook.lanes / "fix-auth.sent").write_text(json.dumps({"time": time.time() - 60}))
    result.write_text(f"findings\nRESULT: BLOCKED {'a reason that goes on ' * 10}\n")
    [shown] = hook.fire("w1:p4", "idle")
    body = shown.split(" --body ", 1)[1].removesuffix(" --sound request")
    assert len(body) > 400
    assert body.startswith(f"{result} ends with 'RESULT: BLOCKED a reason that goes on")
    assert body.endswith("Pane: herdr agent read fix-auth --source recent-unwrapped.")


def test_a_gone_coordinator_pane_is_told_once_for_both_events(hook: Hook) -> None:
    (hook.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "coordinator": "w1:p1"}))
    [shown] = hook.fire("w1:p1", kind="pane_exited")
    assert "Coordinator pane w1:p1 is gone with 1 open lane(s) --body Lanes it started: fix-auth." in shown
    assert hook.fire("w1:p1", kind="pane_closed") == []


def test_a_result_a_wait_delivered_keeps_a_late_idle_event_silent(hook: Hook) -> None:
    """Announced versus delivered (1), end to end: the user notice is `.announced`; `.seen` (a wait delivered it)
    keeps a late idle event silent."""
    result = hook.base / "result.md"
    (hook.lanes / "fix-auth.lane").write_text(json.dumps({"pane_id": "w1:p4", "result_file": str(result)}))
    (hook.lanes / "fix-auth.sent").write_text(json.dumps({"time": time.time() - 60}))
    result.write_text("findings\nRESULT: done\n")
    [shown] = hook.fire("w1:p4", "idle")
    assert "Lane fix-auth has a result nobody is waiting for" in shown
    assert (hook.lanes / "fix-auth.announced").read_text() == hashlib.sha256(result.read_bytes()).hexdigest()
    assert not (hook.lanes / "fix-auth.seen").exists()
    result.write_text("findings\nRESULT: done, delivered\n")
    (hook.lanes / "fix-auth.seen").write_text(hashlib.sha256(result.read_bytes()).hexdigest())
    assert hook.fire("w1:p4", "idle") == []


def test_a_result_told_only_to_the_user_is_still_unread_for_its_coordinator(hook: Hook) -> None:
    """Announced versus delivered (2), end to end: after only the user notice, the coordinator's idle notice lists the
    result as unread until a wait delivers it."""
    result = hook.base / "result.md"
    (hook.lanes / "fix-new.lane").write_text(json.dumps({"pane_id": "w1:p8", "coordinator": "w1:p1",
                                                         "result_file": str(result)}))
    (hook.lanes / "fix-new.sent").write_text(json.dumps({"time": time.time() - 60}))
    for name, state in (("fix-new", "done"), ("w1:p1", "idle")):
        (hook.agents / name).write_text(state)
    result.write_text("RESULT: done\n")
    assert len(hook.fire("w1:p8", "done")) == 1
    [shown] = hook.fire("w1:p1", "idle")
    assert "--body Lanes: fix-new (done, result unread)." in shown
    hook.fire("w1:p1", "working")
    (hook.lanes / "fix-new.seen").write_text(hashlib.sha256(result.read_bytes()).hexdigest())
    assert hook.fire("w1:p1", "idle") == []


def test_failures_and_a_missing_library_are_silent(hook: Hook) -> None:
    assert hook.fire("w1:p4", "blocked", HERDR_BIN_PATH=str(hook.base / "no-herdr")) == []
    result = subprocess.run([sys.executable, str(PLUGIN / "laneguard.py")], capture_output=True, text=True, timeout=30,
                            env={**hook.env, "HERDR_PLUGIN_EVENT_JSON": "not json"})
    assert (result.returncode, result.stdout, result.stderr) == (0, "", "")
    alone = hook.base / "plugins/laneguard"  # installed on its own, no lane library anywhere
    alone.mkdir(parents=True)
    shutil.copy(PLUGIN / "laneguard.py", alone)
    assert hook.fire("w1:p4", "blocked", prefix="herdr", plugin=alone / "laneguard.py") == []
    assert os.listdir(alone) == ["laneguard.py"]
