"""The Herdr provider's own suite: its pane-state hook, the laneguard plugin (tools/mux/herdr-plugins/laneguard), a thin
Herdr hook that passes each event to the lane guard (mux_lane.guard) over HerdrProvider. Run as Herdr runs it (the
event in HERDR_PLUGIN_EVENT_JSON) against a fake herdr and a fake mux-service, no server; the handler's own cases are
test_lane_guard.py's, in process. Then herdr-service on the panes an older herdr-service started (their typed line's
hooks, LegacyServicePaneTests below). The Herdr provider's primitives are the contract suite's
(test_mux_provider_contract.py); its autoname plugin is test_herdr_autoname.py's."""
from __future__ import annotations

import contextlib
import hashlib
import importlib.machinery
import importlib.util
import io
import json
import os
import pty
import re
import secrets
import select
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import tomllib
import unittest
from pathlib import Path
from unittest import mock

import pytest

from fake_layouts import DESKTOP, FakeHerdr, layout
from gate_python import system_path
from loomatic_testkit.constants import constants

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
                    "FAKE_AGENTS": str(self.agents), "LANE_GUARD_SETTLE_S": "0",
                    **constants({"laneguard.LAUNCHER": str(base / "missing"),
                                 "mux_lane.guard.SERVICE_BIN": str(base / "mux-service")})}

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

# herdr-service on a pane an older herdr-service started (moved from test_herdr_service.py, #211) ----------------------
#
# Herdr's own: such a pane runs the line the older herdr-service typed into its shell (`{ herdr-service run ... } always
# { herdr-service exited ... --proto 2 }`, legacy_start below writes its record and line as it did); the line runs in
# zsh (`always`), one test drives it in an interactive zsh on a pty to press Ctrl-C. Its typed line's hooks, stop, list,
# restart and the laneguard hook keep working after the upgrade (mux_service.runner's legacy_* paths: Entry.legacy_hooks,
# herdr-service only); a stateful fake herdr, no server. A service the current herdr-service starts runs the generic
# runner: the generic suite's (test_mux_service_generic.py).

SERVICE_TOOL = ROOT / "tools/mux/bin/herdr-service"
ZSH = shutil.which("zsh") or "zsh"
SERVICE_HERDR = """#!/usr/bin/env python3
import fcntl, json, os, subprocess, sys, time
from pathlib import Path
path = os.environ["FAKE_STATE"]
lock_path = path + ".lock"
args = sys.argv[1:]
open(os.environ["FAKE_LOG"], "a").write(" ".join(args) + "\\n")
def norm_ws(state):
    raw = state.get("workspaces", [{"workspace_id": "w1", "label": "work"}, {"workspace_id": "w7"}])
    return [{"workspace_id": w} if isinstance(w, str) else dict(w) for w in raw]
def fail(code):
    print(json.dumps({"error": {"code": code}}), file=sys.stderr)
    sys.exit(1)
group, verb = args[0], args[1]
call = " ".join(args[:2])
if call == os.environ.get("FAKE_REPLACE_ON"):
    directory = Path(os.environ["XDG_STATE_HOME"]) / "herdr-service"
    with (directory / ".lock").open("a") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)  # no global lock across an RPC
        (directory / "web.json").write_text(os.environ["FAKE_REPLACEMENT"])
if call == os.environ.get("FAKE_LOCK_PROBE_ON"):  # is herdr-service's global record lock held across this call?
    with (Path(os.environ["XDG_STATE_HOME"]) / "herdr-service" / ".lock").open("a") as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            held = "free"
        except BlockingIOError:
            held = "held"
    open(os.environ["FAKE_LOG"], "a").write(f"probe: lock {held} during {call}\\n")
if call == os.environ.get("FAKE_FAIL_ON"):
    fail("injected_failure")
if (group, verb) == ("workspace", "create") and os.environ.get("FAKE_WS_CREATE_DELAY"):
    time.sleep(float(os.environ["FAKE_WS_CREATE_DELAY"]))
def run_locked():
    with open(lock_path, "a") as lk:
        fcntl.flock(lk, fcntl.LOCK_EX)
        state = json.load(open(path))
        def out(result, *, save=True):
            if save:
                tmp = f"{path}.{os.getpid()}.tmp"
                json.dump(state, open(tmp, "w"))
                os.replace(tmp, path)
            print(json.dumps({"result": result}))
        panes = state["panes"]
        ws_rows = norm_ws(state)
        ws_ids = {row["workspace_id"] for row in ws_rows}
        if (group, verb) == ("workspace", "list"):
            out({"workspaces": ws_rows}, save=False)
        elif (group, verb) == ("workspace", "create"):
            label = args[args.index("--label") + 1] if "--label" in args else None
            n = state.get("ws_serial", 0) + 1
            state["ws_serial"] = n
            wid = f"ws{n}"
            idle_pane = f"{wid}:idle"
            ws_rows.append({"workspace_id": wid, **({"label": label} if label else {})})
            state["workspaces"] = ws_rows
            panes[idle_pane] = {"fg": [], "tab": f"{wid}:t0", "shell": 9000 + n}
            ws_obj = {} if os.environ.get("FAKE_BAD_WS_SHAPE") == "1" else {"workspace_id": wid, **({"label": label} if label else {})}
            out({"workspace": ws_obj,
                 "tab": {"tab_id": f"{wid}:t0"}, "root_pane": {"pane_id": idle_pane}})
        elif (group, verb) == ("pane", "list"):
            out({"panes": [{"pane_id": p, "label": v.get("label"), "tab_id": v.get("tab")} for p, v in panes.items()]}, save=False)
        elif (group, verb) == ("pane", "get"):
            if args[2] not in panes:
                fail("pane_not_found")
            out({"pane": {"pane_id": args[2], "label": panes[args[2]].get("label")}}, save=False)
        elif (group, verb) == ("notification", "show"):
            out({})
        elif (group, verb) == ("tab", "create"):
            if args[args.index("--workspace") + 1] not in ws_ids:
                fail("workspace_not_found")
            n = len(state["created"]) + 1
            pane = f"w1:p{n}"
            state["created"].append(pane)
            panes[pane] = {"fg": [], "tab": f"w1:t{n}", "shell": 1000 + n}
            tmp = f"{path}.{os.getpid()}.tmp"
            json.dump(state, open(tmp, "w"))
            os.replace(tmp, path)
            return {"tab": {"tab_id": f"w1:t{n}"}, "root_pane": {"pane_id": pane}}
        elif (group, verb) == ("pane", "rename"):
            panes[args[2]]["label"] = args[3]
            out({})
        elif (group, verb) == ("pane", "send-keys"):
            if os.environ.get("FAKE_STUBBORN") != "1":
                panes[args[2]]["fg"] = []
            out({})
        elif (group, verb) == ("pane", "run"):
            if os.environ.get("FAKE_RUN_IDLE") != "1":  # 1: the typed command never begins
                panes[args[2]]["fg"] = [101]
            out({})
        elif (group, verb) == ("pane", "wait-output"):
            if os.environ.get("FAKE_READY") == "never":
                fail("timeout")
            elif os.environ.get("FAKE_MATCHED_RUNNER"):  # the first match: a line of the runner's header
                record = Path(os.environ["XDG_STATE_HOME"]) / "herdr-service" / (os.environ["FAKE_MATCHED_RUNNER"] + ".json")
                token = json.loads(record.read_text())["token"]
                out({"matched_line": f"herdr-service web ({token}): restart policy: runs once"}, save=False)
            else:
                out({})
        elif (group, verb) == ("pane", "process-info"):
            pane = args[args.index("--pane") + 1]
            if pane not in panes:
                fail("pane_not_found")
            shell = None if os.environ.get("FAKE_NO_SHELL_PID") else panes[pane].get("shell", 999)
            out({"process_info": {"shell_pid": shell, "foreground_processes": [{"pid": shell}] +
                                 [{"pid": p} for p in panes[pane]["fg"]]}}, save=False)
        elif (group, verb) == ("pane", "read"):
            print("\\n".join(state.get("output", {}).get(args[2]) or ["Traceback: port 8000 already in use"]))
        elif (group, verb) == ("pane", "close"):
            panes.pop(args[2], None)
            out({})
        else:
            fail("unexpected")
    return None
created_tab = run_locked()
if created_tab is not None:
    if old := os.environ.get("FAKE_CLOSED_DURING_CREATE"):
        subprocess.run([sys.executable, os.environ["FAKE_SERVICE_TOOL"], "closed", old], check=True)
    print(json.dumps({"result": created_tab}))
"""
# The login shell a lane service's pane execs once its command is over (herdr-service shell): it says what it got.
SERVICE_LOGIN_SHELL = """#!/bin/sh
printf 'login shell %s: %s %s\\n' "$0" "${PATH%%:*}" "${LOOMATIC_LANE-}"
"""
SERVICE_LANE = """#!/bin/sh
echo '{"pane_id": "w1:p0", "workspace_id": "w1"}'
"""
SERVICE_PS = """#!/bin/sh
[ "$1" = -p ] && [ "$3" = -o ] && [ "$4" = lstart= ] || exit 2
printf '%s\\n' "${FAKE_SHELL_BIRTH-Sun Jan 1 00:00:00 2023}"
"""


def older_typed_line(name: str, data: dict, state: str | None) -> str:
    """The line an older herdr-service typed into its pane's shell (zsh): its runner and the command, the exit hook
    in `always`, the respawn loop, and for a lane's service its login shell after it."""
    prefix = f"XDG_STATE_HOME={shlex.quote(state)} " if state else ""
    token = ["--token", data["token"]]
    run = f"{prefix}{shlex.join([str(SERVICE_TOOL), 'run', name, *token, '--'])} {shlex.join(data['command'])}"
    hook = f"{prefix}{shlex.join([str(SERVICE_TOOL), 'exited', name])} $? {shlex.join(token)} --proto 2"
    lane = data.get("lane")
    shell = (f"exec {shlex.join([str(SERVICE_TOOL), 'shell', name, *token, '--lane', str(lane.get('name') or '')])}"
             if isinstance(lane, dict) else "")
    if not data.get("respawn"):
        return f"{{ {run} }} always {{ {hook}{'; ' + shell if shell else ''} }}"
    after = f"; (( _herdr_service_rc == 0 )) || {shell}" if shell else ""
    return (f"while :; do {{ {run} }} always {{ {hook} --respawn; _herdr_service_rc=$?{after} }}; "
            f"(( _herdr_service_rc == 0 )) || break; done")


class LegacyServicePaneTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        base = Path(self.tmp.name)
        (base / "bin").mkdir()
        for name, body in (("herdr", SERVICE_HERDR), ("lane", SERVICE_LANE), ("ps", SERVICE_PS),
                           ("login-shell", SERVICE_LOGIN_SHELL)):
            (base / "bin" / name).write_text(body)
            (base / "bin" / name).chmod(0o755)
        self.state, self.log = base / "state.json", base / "calls.log"
        self.state.write_text(json.dumps({"panes": {}, "created": []}))
        self.env = {**os.environ, "PATH": f"{base / 'bin'}:{os.environ['PATH']}", "FAKE_STATE": str(self.state),
                    "FAKE_LOG": str(self.log), "FAKE_SERVICE_TOOL": str(SERVICE_TOOL), "XDG_STATE_HOME": str(base / "xdg"),
                    "MUX_SERVICE_MACHINE": "", "SHELL": str(base / "bin/login-shell"),
                    # No event bus: these tests cover the fallback waits (test_herdr_events covers events).
                    "HERDR_SOCKET_PATH": str(base / "no-herdr.sock")}

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(SERVICE_TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    @property
    def xdg(self) -> str:
        return self.env["XDG_STATE_HOME"]

    def record(self, name: str) -> dict:
        return json.loads((Path(self.xdg) / "herdr-service" / f"{name}.json").read_text())

    def notifications(self) -> list[str]:
        return [c for c in self.calls() if c.startswith("notification show")]

    def finish(self, pane: str) -> None:
        """The service's command ends: only the shell holds the pane's foreground."""
        state = json.loads(self.state.read_text())
        state["panes"][pane]["fg"] = []
        self.state.write_text(json.dumps(state))

    def typed(self, pane: str) -> str:
        return next(c for c in self.calls() if c.startswith(f"pane run {pane} ")).removeprefix(f"pane run {pane} ")

    def run_in_pane(self, line: str, **env: str) -> subprocess.CompletedProcess[str]:
        """Run the line `start` typed into the pane, as the pane's shell (zsh) would."""
        return subprocess.run([ZSH, "-f", "-c", line], env={**self.env, **env}, capture_output=True, text=True,
                              timeout=60)

    def edit_record(self, name: str, change) -> None:
        """Change a record under herdr-service's own lock (a hook may be writing it)."""
        import fcntl
        directory = Path(self.xdg) / "herdr-service"
        with open(directory / ".lock", "a") as handle:
            fcntl.flock(handle, fcntl.LOCK_EX)
            path = directory / f"{name}.json"
            data = json.loads(path.read_text())
            change(data)
            path.write_text(json.dumps(data))

    def set_state(self, change) -> None:
        state = json.loads(self.state.read_text())
        change(state)
        self.state.write_text(json.dumps(state))

    def wait_for(self, check, timeout: float = 20) -> None:
        deadline = time.monotonic() + timeout
        while not check():
            if time.monotonic() > deadline:
                self.fail("timed out waiting")
            time.sleep(0.05)

    def calls(self) -> list[str]:
        return self.log.read_text().splitlines() if self.log.exists() else []

    def load_service(self):
        """Run one watch/stop step synchronously, with the same fake CLI as the subprocess tests."""
        self.enterContext(mock.patch.dict(os.environ, self.env))
        loader = importlib.machinery.SourceFileLoader("herdr_service_test", str(SERVICE_TOOL))
        spec = importlib.util.spec_from_loader(loader.name, loader)
        service = importlib.util.module_from_spec(spec)
        with mock.patch.object(sys, "dont_write_bytecode", True):
            loader.exec_module(service)
        return service

    def legacy_start(self, name: str, *argv: str, **env: str) -> None:
        """What an older herdr-service's `start` left (#211: the panes it started keep running after the upgrade):
        tab svc-<name> in the `services` workspace (or --workspace), its record with the shell's identity
        (pane_shell) and the line it typed into the pane's shell (logged as its `pane run`, which `typed` reads)."""
        split = argv.index("--")
        options, command = list(argv[:split]), list(argv[split + 1:])

        def option(flag: str, default=None):
            for alias in (flag, "--session" if flag == "--workspace" else flag):
                if alias in options:
                    return options[options.index(alias) + 1]
            return default

        cwd = str(Path(option("--cwd", "/tmp")).resolve())
        ready, respawn = option("--ready"), option("--respawn")
        workspace, label = option("--workspace"), "services"
        state = json.loads(self.state.read_text())
        rows = [{"workspace_id": w} if isinstance(w, str) else dict(w)
                for w in state.get("workspaces", [{"workspace_id": "w1", "label": "work"}, {"workspace_id": "w7"}])]
        if workspace and workspace != "services":
            label, override = next((row.get("label") for row in rows if row["workspace_id"] == workspace), None), True
        else:
            found = next((row for row in rows if row.get("label") == "services"), None)
            if not found:
                state["ws_serial"] = state.get("ws_serial", 0) + 1
                found = {"workspace_id": f"ws{state['ws_serial']}", "label": "services"}
                rows.append(found)
            workspace, override = found["workspace_id"], False
        state["workspaces"] = rows
        n = len(state["created"]) + 1
        pane, shell = f"w1:p{n}", 1000 + n
        state["created"].append(pane)
        idle = env.get("FAKE_RUN_IDLE") == "1"
        state["panes"][pane] = {"fg": [] if idle else [101], "tab": f"w1:t{n}", "shell": shell, "label": f"svc-{name}"}
        self.state.write_text(json.dumps(state))
        lane = env.get("LOOMATIC_LANE")
        data = {"cwd": cwd, "command": command, "ready": ready, "timeout_s": float(option("--timeout-s", 60)),
                "respawn": float(respawn) if respawn else None, "machine": None, "workspace_id": workspace,
                "session_label": label, "pane_id": pane, "tab_id": f"w1:t{n}",
                "pane_shell": [shell, "Sun Jan 1 00:00:00 2023"], "token": secrets.token_hex(16),
                "started_at": time.time(), "run_started_at": time.time(), "health": "up" if ready else "starting"}
        if data["timeout_s"] == int(data["timeout_s"]):
            data["timeout_s"] = int(data["timeout_s"])
        if override:
            data["workspace_override"] = True
        if lane is not None:
            data["lane"] = {"name": lane or "(unnamed)"}
        directory = Path(self.xdg) / "herdr-service"
        directory.mkdir(parents=True, exist_ok=True)
        (directory / f"{name}.json").write_text(json.dumps(data))
        with self.log.open("a") as log:
            log.write(f"pane run {pane} {older_typed_line(name, data, self.xdg)}\n")

    def move_web(self) -> None:
        def move(state: dict) -> None:
            state["panes"]["w2:p5"] = {**state["panes"].pop("w1:p1"), "tab": "w2:t3"}
        self.set_state(move)

    def test_the_runner_prints_a_header_and_the_hook_an_exit_line(self) -> None:
        self.legacy_start("once", "--cwd", "/tmp", "--", "sh", "-c", "exit 3")
        token = self.record("once")["token"]
        ran = self.run_in_pane(self.typed("w1:p1"))
        prefix = f"herdr-service once ({token}): "
        lines = [line.removeprefix(prefix) for line in ran.stdout.splitlines()]
        self.assertTrue(all(line.startswith(prefix) for line in ran.stdout.splitlines()), ran.stdout)
        self.assertRegex(lines[0], rf"^started \d{{4}}-\d\d-\d\d \d\d:\d\d:\d\d \(run 1\) in {re.escape(str(Path('/tmp').resolve()))}$")
        self.assertEqual(lines[1:], ["command: sh -c 'exit 3'",
                                     "restart policy: runs once, no respawn (start it again: herdr-service restart once)",
                                     "stop: herdr-service stop once",
                                     "exited with code 3; not run again (no --respawn; start it again: herdr-service "
                                     "restart once)"])
        # With --respawn, the hook says when it runs again; a signal is named.
        self.legacy_start("loop", "--cwd", "/tmp", "--respawn", "0.1", "--", "sleep", "9")
        token = self.record("loop")["token"]
        self.edit_record("loop", lambda data: data.update(run_started_at=time.time() - 3600))
        hook = self.run_tool("exited", "loop", "143", "--respawn", "--token", token)
        self.assertEqual(hook.returncode, 0, hook.stderr)
        self.assertEqual(hook.stdout, f"herdr-service loop ({token}): exited with code 143 (SIGTERM); runs again in "
                                      f"0.1 s (Ctrl-C stops it for good)\n")

    def test_stop_interrupts_waits_closes_and_verifies(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--", "sleep", "9")
        result = self.run_tool("stop", "web", "other")
        self.assertEqual(result.returncode, 1)
        self.assertIn("web: stopped, pane w1:p1 closed", result.stdout)
        self.assertIn("other: not started by herdr-service", result.stdout)
        self.assertIn("pane send-keys w1:p1 ctrl+c", self.calls())
        listed = self.run_tool("list")
        self.assertEqual(listed.stdout, "web\tstopped\t-\tsleep 9\trestart: herdr-service restart web\n")
        stopped = self.record("web")
        calls = self.calls()
        self.assertEqual(self.run_tool("stop", "web").returncode, 0)
        self.assertEqual(self.calls(), calls)
        self.assertEqual(self.record("web"), stopped)

    def test_a_pane_closed_while_the_command_runs_is_recorded_by_the_runner(self) -> None:
        """Issue #141 (as on Rex): the runner's own SIGHUP (its pane closed) records gone_at and tells once, without
        the laneguard plugin; a SIGHUP the command alone gets (a reload) is an exit like any other."""
        self.legacy_start("web", "--cwd", "/tmp", "--", "sleep", "30")
        token = self.record("web")["token"]
        before = self.record("web")["run_started_at"]
        runner = subprocess.Popen([sys.executable, str(SERVICE_TOOL), "run", "web", "--token", token, "--", "sleep", "30"],
                                  env={**self.env, "FAKE_LOCK_PROBE_ON": "notification show"},
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.addCleanup(runner.kill)
        self.wait_for(lambda: self.record("web")["run_started_at"] != before)
        time.sleep(0.2)  # its SIGHUP handler is set before the command starts
        runner.send_signal(signal.SIGHUP)
        self.assertEqual(runner.wait(timeout=30), 128 + signal.SIGHUP)
        self.assertTrue(self.record("web").get("gone_at"))
        # Told outside the record lock: a slow `herdr notification show` never blocks every other record write.
        self.assertEqual([c for c in self.calls() if c.startswith("probe:")],
                         ["probe: lock free during notification show"])
        self.assertEqual([c for c in self.notifications() if "its pane closed" in c],
                         [next(c for c in self.notifications() if "its pane closed" in c)])
        self.assertIn("Pane w1:p1 closed while the service ran", self.notifications()[-1])
        # The exit hook the dying pane may still run, and laneguard's `closed`, stay quiet.
        self.run_tool("exited", "web", "129", "--token", token, "--proto", "2")
        self.run_tool("closed", "w1:p1")
        self.assertEqual(len([c for c in self.notifications() if "its pane closed" in c]), 1)
        self.legacy_start("api", "--cwd", "/tmp", "--", "sleep", "30")
        token = self.record("api")["token"]
        reload = subprocess.run([sys.executable, str(SERVICE_TOOL), "run", "api", "--token", token, "--", "sh", "-c",
                                 "kill -HUP $$"], env=self.env, capture_output=True, text=True, timeout=30)
        self.assertEqual(reload.returncode, 128 + signal.SIGHUP)
        self.assertNotIn("gone_at", self.record("api"))

    def test_a_lane_services_pane_shell_keeps_the_lanes_markers_after_its_command(self) -> None:
        """Issue #141 (as the Rex runner's login shell): once a lane's service command is over, in `always` (a Ctrl-C
        too), the pane's shell is exec'd as a login shell with the lane's markers; a coordinator's service line is
        unchanged."""
        self.legacy_start("api", "--cwd", "/tmp", "--", "true", LOOMATIC_LANE="lane-z")
        token = self.record("api")["token"]
        line = self.typed("w1:p1")
        self.assertTrue(line.endswith(f"--proto 2; exec {SERVICE_TOOL} shell api --token {token} --lane lane-z }}"), line)
        ran = self.run_in_pane(line)
        self.assertTrue(ran.stdout.splitlines()[-1].endswith(" lane-z"), ran.stdout + ran.stderr)
        self.assertNotIn("mux_lane/shims", ran.stdout.splitlines()[-1])  # no exec-time guard (#167)
        self.legacy_start("db", "--cwd", "/tmp", "--respawn", "5", "--", "true", LOOMATIC_LANE="lane-z")
        self.assertIn("; _herdr_service_rc=$?; (( _herdr_service_rc == 0 )) || exec ", self.typed("w1:p2"))
        self.legacy_start("web", "--cwd", "/tmp", "--", "true")
        self.assertNotIn(" shell ", self.typed("w1:p3"))

    def test_a_service_that_ignores_ctrl_c_is_reported_not_killed(self) -> None:
        self.legacy_start("stubborn", "--cwd", "/tmp", "--", "./daemon")
        result = self.run_tool("stop", "stubborn", FAKE_STUBBORN="1", MUX_SERVICE_STOP_S="1")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("still running in w1:p1 after Ctrl-C", result.stdout)
        self.assertNotIn("pane close w1:p1", self.calls())
        self.assertIn("running", self.run_tool("list").stdout)

    def test_an_exit_on_its_own_notifies_records_and_lists_exited(self) -> None:
        self.legacy_start("tunnel", "--cwd", "/tmp", "--", "sh", "-c", "exit 3")
        self.finish("w1:p1")
        shell = self.run_in_pane(self.typed("w1:p1"))
        self.assertEqual(shell.stderr, "")
        record = self.record("tunnel")
        self.assertEqual((record["exit"]["code"], record["health"]), (3, "down"))
        self.assertLess(abs(record["exit"]["at"] - __import__("time").time()), 60)
        [shown] = self.notifications()
        self.assertIn("notification show Service tunnel exited --body Exit code 3 at ", shown)
        self.assertIn("pane w1:p1 is idle. Last output: Traceback: port 8000 already in use", shown)
        self.assertIn("Restart: herdr-service restart tunnel --sound request", shown)
        listed = self.run_tool("list").stdout
        self.assertRegex(listed, r"^tunnel\texited \(code 3 at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d, shell idle\)\tw1:p1\t"
                                 r"sh -c 'exit 3'\trestart: herdr-service restart tunnel; stop: herdr-service stop tunnel$")

    def test_a_stopped_service_exits_quietly(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--", "true")
        line = self.typed("w1:p1")
        self.assertEqual(self.run_tool("stop", "web").returncode, 0)
        stopped = self.record("web")
        self.run_in_pane(line)  # the stopped spec carries this token, but must not change
        self.assertEqual(self.record("web"), stopped)
        self.legacy_start("web", "--cwd", "/tmp", "--", "true")
        record = self.record("web")
        record["stopping_at"] = __import__("time").time()  # a stop in progress
        (Path(self.xdg) / "herdr-service/web.json").write_text(json.dumps(record))
        self.run_in_pane(self.typed("w1:p2"))
        self.assertNotIn("exit", self.record("web"))
        self.assertEqual(self.notifications(), [])
        self.assertIn("stopping", self.run_tool("list").stdout)
        self.run_in_pane(line)  # an older start's hook: its token is stale
        self.assertNotIn("exit", self.record("web"))
        self.assertEqual(self.notifications(), [])

    def test_respawn_backs_off_notifies_once_and_never_gives_up(self) -> None:
        # (What `start` printed, "respawns 0.1 s after each exit", is the generic suite's: test_mux_service_generic.)
        self.legacy_start("tunnel", "--cwd", "/tmp", "--respawn", "0.1", "--", "sh", "-c",
                          "echo run >> \"$RUNS\"; exit 255")
        line = self.typed("w1:p1")
        token = self.record("tunnel")["token"]
        self.assertTrue(line.startswith(f"while :; do {{ XDG_STATE_HOME={self.xdg} {SERVICE_TOOL} run tunnel --token {token} -- sh -c "), line)
        self.assertTrue(line.endswith(f" exited tunnel $? --token {token} --proto 2 --respawn; _herdr_service_rc=$? }}; "
                                      "(( _herdr_service_rc == 0 )) || break; done"), line)
        runs = Path(self.tmp.name) / "runs"
        shell = subprocess.Popen([ZSH, "-f", "-c", line], env={**self.env, "RUNS": str(runs),
                                 "MUX_SERVICE_BACKOFF_MAX_S": "0.4"}, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            self.wait_for(lambda: runs.exists() and len(runs.read_text().splitlines()) >= 6)
            record = self.record("tunnel")
            self.assertGreaterEqual(record["fast_exits"], 5)
            self.assertEqual((record["health"], record["delay"]), ("down", 0.4))  # 0.1, 0.2, 0.4, then the cap
            self.assertNotIn("gave_up", record)
            [shown] = self.notifications()  # down once, not once per exit
            self.assertIn("Service tunnel is down; restarting in 0.1 s --body Exit code 255 at ", shown)
            self.assertIn("(exit 1). Last output: Traceback: port 8000 already in use It keeps respawning (backoff up "
                          "to 0.4 s) and tells once it is back up. Stop it: herdr-service stop tunnel", shown)
            self.edit_record("tunnel", lambda data: data.update(stopping_at=time.time()))  # what `stop` marks first
            self.assertEqual(shell.wait(timeout=10), 0)  # the hook saw the mark and the loop broke
        finally:
            if shell.poll() is None:
                shell.kill()
            shell.communicate()
        self.assertEqual(len(self.notifications()), 1)

    def test_the_delay_doubles_per_fast_exit_and_resets_after_a_long_run(self) -> None:
        self.legacy_start("tunnel", "--cwd", "/tmp", "--respawn", "0.05", "--", "ssh", "-N", "box")
        token = self.record("tunnel")["token"]
        delays = []
        for long_run in (False, False, False, True, False):
            if long_run:
                self.edit_record("tunnel", lambda data: data.update(run_started_at=time.time() - 3600))
            result = self.run_tool("exited", "tunnel", "255", "--respawn", "--token", token, "--proto", "2")
            self.assertEqual(result.returncode, 0, result.stderr)  # run it again, after the delay it slept
            delays.append(self.record("tunnel")["delay"])
        self.assertEqual(delays, [0.05, 0.1, 0.2, 0.05, 0.05])
        shown = self.notifications()
        self.assertEqual(len(shown), 2)  # the first exit, and the one after the long run
        self.assertNotIn("next_run_at", self.record("tunnel"))
    def test_a_line_typed_by_an_older_herdr_service_still_respawns(self) -> None:
        """Protocol 1 (no --proto): its shell sleeps itself, so the hook answers at once; it never gives up."""
        self.legacy_start("tunnel", "--cwd", "/tmp", "--respawn", "5", "--", "ssh", "-N", "box")
        token = self.record("tunnel")["token"]
        self.edit_record("tunnel", lambda data: data.pop("health"))  # a record from before health was kept
        for _ in range(7):  # fast exits: the old hook gave up after 5
            started = time.monotonic()
            self.assertEqual(self.run_tool("exited", "tunnel", "255", "--respawn", "--token", token).returncode, 0)
            self.assertLess(time.monotonic() - started, 4)
        record = self.record("tunnel")
        self.assertEqual((record["exits"], record["fast_exits"], record["health"]), (7, 7, "down"))
        self.assertNotIn("next_run_at", record)
        self.assertEqual(len(self.notifications()), 1)
        listed = self.run_tool("list").stdout
        self.assertIn("tunnel\trunning, not ready again yet (respawn after 5 s; last exit code 255 at ", listed)
        self.assertIn("\tstop: herdr-service stop tunnel\n", listed)
    def test_replacement_during_stop_lookup_or_close_keeps_its_record(self) -> None:
        for call in ("pane get", "pane close"):
            with self.subTest(call=call):
                self.state.write_text(json.dumps({"panes": {}, "created": []}))
                (Path(self.xdg) / "herdr-service/web.json").unlink(missing_ok=True)
                self.legacy_start("web", "--cwd", "/tmp", "--", "old")
                replacement = {**self.record("web"), "token": "replacement", "stopping_at": 7}
                calls = len(self.calls())
                result = self.run_tool("stop", "web", FAKE_REPLACE_ON=call, FAKE_REPLACEMENT=json.dumps(replacement))
                self.assertEqual(result.returncode, 1, result)
                self.assertEqual(self.record("web"), replacement)
                if call == "pane get":
                    self.assertFalse(any(c.startswith(("pane send-keys", "pane close")) for c in self.calls()[calls:]))

    def test_closed_hook_cannot_mark_a_replacement_gone(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--", "old")
        active = self.record("web")
        for token in ("stale-token", active["token"]):  # even a current token cannot report a still-live pane
            self.assertEqual(self.run_tool("closed", "w1:p1", "--name", "web", "--token", token).returncode, 0)
            self.assertEqual(self.record("web"), active)
        self.set_state(lambda state: state["panes"].pop("w1:p1"))
        replacement = {**active, "token": "replacement"}
        self.assertEqual(self.run_tool("closed", "w1:p1", "--name", "web", "--token", active["token"],
                                       FAKE_REPLACE_ON="pane list", FAKE_REPLACEMENT=json.dumps(replacement)).returncode, 0)
        self.assertEqual(self.record("web"), replacement)
        self.assertEqual(self.notifications(), [])

    def test_a_closed_pane_notifies_once_and_not_after_a_stop_or_a_told_exit(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--", "sleep", "9")
        state = json.loads(self.state.read_text())
        state["panes"].pop("w1:p1")
        self.state.write_text(json.dumps(state))
        self.assertIn("web\tgone\tw1:p1\t", self.run_tool("list").stdout)
        for _ in range(2):  # pane.exited and pane.closed
            self.assertEqual(self.run_tool("closed", "w1:p1").returncode, 0)
        self.assertRegex(self.run_tool("list").stdout,
                         r"(?m)^web\tgone \(closed by hand at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d\)\tw1:p1\t")
        [shown] = self.notifications()
        self.assertIn("Service web: its pane closed --body Pane w1:p1 closed while the service ran", shown)
        self.assertIn("Restart: herdr-service restart web", shown)
        self.assertEqual(self.run_tool("closed", "w9:p9").returncode, 0)  # not a service pane
        self.legacy_start("api", "--cwd", "/tmp", "--", "./serve")
        token = self.record("api")["token"]
        self.finish("w1:p2")
        self.run_tool("exited", "api", "1", "--token", token)
        self.set_state(lambda state: state["panes"].pop("w1:p2"))
        self.run_tool("closed", "w1:p2")
        self.assertEqual(len(self.notifications()), 2)  # the exit, not the close after it
        self.legacy_start("db", "--cwd", "/tmp", "--", "./db")
        record = self.record("db")
        record["stopping_at"] = __import__("time").time()
        (Path(self.xdg) / "herdr-service/db.json").write_text(json.dumps(record))
        self.run_tool("closed", "w1:p3")
        self.assertEqual(len(self.notifications()), 2)

    def test_the_runner_notes_ctrl_c_even_when_the_command_exits_255(self) -> None:
        """ssh catches SIGINT and exits 255: only the runner can tell the exit was a Ctrl-C."""
        self.legacy_start("tunnel", "--cwd", "/tmp", "--respawn", "1", "--", "ssh", "-N", "box")
        token = self.record("tunnel")["token"]
        ready = Path(self.tmp.name) / "trapping"
        runner = subprocess.Popen([sys.executable, str(SERVICE_TOOL), "run", "tunnel", "--token", token, "--", "sh", "-c",
                                   f"trap 'exit 255' INT; : > {ready}; while :; do sleep 0.1; done"],
                                  env=self.env, start_new_session=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.wait_for(ready.exists)
        os.killpg(runner.pid, signal.SIGINT)  # what the terminal does on Ctrl-C: the whole foreground group
        runner.communicate(timeout=10)
        self.assertEqual(runner.returncode, 255)
        self.assertIn("interrupted_at", self.record("tunnel"))
        hook = self.run_tool("exited", "tunnel", "255", "--respawn", "--token", token, "--proto", "2")
        self.assertEqual(hook.returncode, 1)  # the loop breaks: never respawned
        record = self.record("tunnel")
        self.assertEqual(record["health"], "interrupted")
        [shown] = self.notifications()
        self.assertIn("Service tunnel interrupted by hand --body Ctrl-C at ", shown)
        self.assertIn("(exit code 255); not restarted.", shown)
        self.finish("w1:p1")
        self.assertIn("interrupted by hand (Ctrl-C)", self.run_tool("list").stdout)

    @unittest.skipUnless(shutil.which("zsh"), "zsh is the pane shell")
    def test_ctrl_c_typed_in_an_interactive_zsh_is_caught_and_not_respawned(self) -> None:
        self.legacy_start("tunnel", "--cwd", "/tmp", "--respawn", "0.2", "--", "sh", "-c",
                      "trap 'exit 255' INT; echo run >> \"$RUNS\"; while :; do sleep 0.1; done")
        line, runs = self.typed("w1:p1"), Path(self.tmp.name) / "runs"
        pid, fd = pty.fork()
        if pid == 0:
            os.execve(ZSH, [ZSH, "-f", "-i"], {**self.env, "RUNS": str(runs), "PS1": "% "})
        output = b""

        def pump(seconds: float) -> None:
            nonlocal output
            end = time.monotonic() + seconds
            while time.monotonic() < end:
                if select.select([fd], [], [], 0.05)[0]:
                    try:
                        output += os.read(fd, 4096)
                    except OSError:
                        return
        try:
            pump(0.5)
            os.write(fd, line.encode() + b"\n")
            deadline = time.monotonic() + 20
            while not runs.exists() and time.monotonic() < deadline:
                pump(0.1)
            pump(0.5)
            os.write(fd, b"\x03")
            pump(2)
            os.write(fd, b"echo LOOP-ENDED\n")
            pump(1.5)
        finally:
            with __import__("contextlib").suppress(OSError):
                os.write(fd, b"exit\n")
            pump(0.5)
            with __import__("contextlib").suppress(ChildProcessError, OSError):
                os.kill(pid, signal.SIGKILL)
                os.waitpid(pid, 0)
            os.close(fd)
        self.assertIn(b"LOOP-ENDED\r\n", output, output.decode(errors="replace")[-800:])
        self.assertEqual(len(runs.read_text().splitlines()), 1)
        self.assertEqual(self.record("tunnel")["health"], "interrupted")

    def test_back_up_when_the_ready_line_matches_again_on_a_new_run(self) -> None:
        self.legacy_start("tunnel", "--cwd", "/tmp", "--ready", "forward success", "--respawn", "1",
                      "--", "ssh", "-N", "box")
        token = self.record("tunnel")["token"]
        self.set_state(lambda state: state.setdefault("output", {}).update({"w1:p1": [
            "debug1: remote forward success for: listen 1080", "connect failed: Connection refused",
            "debug1: channel 0: free", "debug3: send packet: type 1"]}))
        self.edit_record("tunnel", lambda data: data.update(run_started_at=time.time() - 3600))
        self.assertEqual(self.run_tool("exited", "tunnel", "255", "--respawn", "--token", token).returncode, 0)
        [down] = self.notifications()
        self.assertIn("Last output: connect failed: Connection refused It keeps", down)  # not the debug lines
        runner = subprocess.Popen([sys.executable, str(SERVICE_TOOL), "run", "tunnel", "--token", token, "--", "sleep", "30"],
                                  env={**self.env, "MUX_SERVICE_POLL_S": "0.1"}, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True, start_new_session=True)
        try:
            header = [runner.stdout.readline().strip() for _ in range(4)]  # the header comes before the marker
            self.assertRegex(header[0], rf"^herdr-service tunnel \({token}\): started .* \(run 2\) in ")
            marker = runner.stdout.readline().strip()
            self.assertRegex(marker, rf"^herdr-service: tunnel run 2 \({token}\.\d+\)$")
            time.sleep(0.6)  # the old run's ready line, with no marker shown yet, is not this run's
            self.assertEqual(self.record("tunnel")["health"], "down")
            self.set_state(lambda state: state["output"].update({"w1:p1": [
                "debug1: remote forward success for: listen 1080", marker, "debug1: Authenticated",
                "debug1: remote forward success for: listen 1080"]}))
            self.wait_for(lambda: self.record("tunnel")["health"] == "up")
            self.wait_for(lambda: len(self.notifications()) == 2)  # told after the record is written
        finally:
            os.killpg(runner.pid, signal.SIGKILL)  # the runner and its sleep, which holds the pipes too
            runner.communicate()
        shown = self.notifications()
        self.assertEqual(len(shown), 2)
        self.assertIn("Service tunnel is back up --body Up again at ", shown[1])
        self.assertIn("down since ", shown[1])

    def test_a_moved_pane_is_followed_by_its_label(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--", "sleep", "9")
        self.move_web()
        listed = self.run_tool("list").stdout
        self.assertIn("web\trunning, not ready yet\tw2:p5\t", listed)
        self.assertEqual((self.record("web")["pane_id"], self.record("web")["tab_id"]), ("w2:p5", "w2:t3"))
        self.assertEqual(self.run_tool("closed", "w1:p1").returncode, 0)  # the old ID's close event
        self.assertEqual(self.notifications(), [])
        again = self.run_tool("start", "web", "--cwd", "/tmp", "--", "sleep", "9")
        self.assertEqual(again.returncode, 1)
        self.assertIn("web already has pane w2:p5 (running, not ready yet)", again.stderr)
        stopped = self.run_tool("stop", "web")
        self.assertIn("web: stopped, pane w2:p5 closed", stopped.stdout)
        self.assertIn("pane send-keys w2:p5 ctrl+c", self.calls())
        self.set_state(lambda state: state["panes"].update({"w1:p1": {"fg": [], "label": "svc-web"}}))
        self.set_state(lambda state: state["panes"].update({"w3:p1": {"fg": [], "label": "svc-other"}}))
        stray = self.run_tool("start", "web", "--cwd", "/tmp", "--", "sleep", "9")  # labeled, but not recorded
        self.assertEqual(stray.returncode, 1)
        self.assertIn("pane w1:p1 is labeled svc-web but herdr-service has no record of it", stray.stderr)
        self.assertFalse([c for c in self.calls() if c.startswith("tab create") and c.count("svc-web") and "w1:p1" in c])

    def test_an_id_reused_by_another_pane_is_never_signalled_or_closed(self) -> None:
        for label, birth in ((None, ""), ("someone-else", ""), ("svc-web", "Mon Jan 2 00:00:00 2023")):
            with self.subTest(label=label):
                self.state.write_text(json.dumps({"panes": {}, "created": []}))
                self.legacy_start("web", "--cwd", "/tmp", "--", "sleep", "9")
                self.set_state(lambda state: state["panes"]["w1:p1"].update(label=label))
                self.assertIn("web\tgone\tw1:p1", self.run_tool("list", FAKE_SHELL_BIRTH=birth).stdout)
                calls = len(self.calls())
                self.assertEqual(self.run_tool("stop", "web", FAKE_SHELL_BIRTH=birth).returncode, 0)
                self.assertFalse(any(c.startswith(("pane send-keys", "pane close")) for c in self.calls()[calls:]))
                self.assertIn("w1:p1", json.loads(self.state.read_text())["panes"])

    def test_stop_refuses_an_ambiguous_live_pane_at_its_stored_or_moved_id(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--", "sleep", "9")
        self.edit_record("web", lambda data: data.update(retry_spec={"command": ["old"], "workspace_id": "w7",
                                                                     "workspace_override": True}))
        before = self.record("web")
        for pane in ("w1:p1", "w2:p5"):
            if pane != "w1:p1":
                self.set_state(lambda state: state["panes"].update({pane: state["panes"].pop("w1:p1")}))
            for env in ({"FAKE_NO_SHELL_PID": "1"}, {"FAKE_SHELL_BIRTH": ""}, {"FAKE_SHELL_BIRTH": "not a timestamp"}):
                with self.subTest(pane=pane, probe=env):
                    calls = len(self.calls())
                    result = self.run_tool("stop", "web", **env)
                    self.assertEqual(result.returncode, 1, result)
                    self.assertIn(f"cannot verify shell identity for {pane}", result.stdout)
                    self.assertEqual(self.record("web"), before)
                    self.assertFalse(any(c.startswith(("pane send-keys", "pane close")) for c in self.calls()[calls:]))
                    self.assertIn(pane, json.loads(self.state.read_text())["panes"])
                    self.assertIn("web\tunknown (cannot verify shell identity", self.run_tool("list", **env).stdout)

    def test_an_unknown_hook_protocol_is_told_and_not_respawned(self) -> None:
        self.legacy_start("web", "--cwd", "/tmp", "--respawn", "1", "--", "./serve")
        token = self.record("web")["token"]
        result = self.run_tool("exited", "web", "1", "--respawn", "--token", token, "--proto", "2", "--future", "x")
        self.assertEqual(result.returncode, 1)
        [shown] = self.notifications()
        self.assertIn("Service web: its pane runs an unknown hook protocol 3", shown)
        self.assertIn("herdr-service restart web", shown)

    def test_bad_usage(self) -> None:
        self.assertEqual(self.run_tool("start", "web", "--cwd", "/tmp").returncode, 2)
        self.assertEqual(self.run_tool("start", "Web Server", "--cwd", "/tmp", "--", "x").returncode, 2)
        self.assertEqual(self.run_tool("start", "web", "--cwd", "/tmp", "--respawn", "0", "--", "x").returncode, 2)
        self.assertNotIn("exited", self.run_tool("--help").stdout.split("\n\n")[0])


# herdr-layout: the Herdr provider's layout (mux_herdr.layout) and its command (moved from test_herdr_layout.py, #211) ----
#
# Templates realized through moves Herdr accepts (a holding tab), collect and gather with Herdr's pickers (a popup),
# the review and ops presets in a new tab, its command line. The commands' lifecycle over both providers is the
# contract suite's layout cases; the planner, test_mux_layout_generic.py.

class HerdrPlacementTests(unittest.TestCase):
    def test_ratios_and_placements_rebuild_the_same_tree(self) -> None:
        """Herdr's moves carry no ratio: it sets the ratios afterwards, by path (mux_herdr.layout.placements; the
        planner's own, with the ratio, is test_mux_layout_generic.py's)."""
        target = layout.plan("main-left", "m", list("abcde"), DESKTOP)
        self.assertEqual(layout.ratios(target)[0], ([], layout.MAIN_SHARE_GRID))
        self.assertEqual([move[0] for move in layout.placements(target)], list("adbce"))
        self.assertEqual(layout.placements(target)[0], ("a", "right", "m"))


class RealizeTests(unittest.TestCase):
    def test_templates_keep_panes_and_end_in_the_planned_tree(self) -> None:
        start = layout.chain(["m", "a", "b", "c", "d"], "right")
        herdr = FakeHerdr({"t1": start, "user": "u"})
        for template in ("main-left", "main-top", "grid", "main-left"):
            with self.subTest(template=template):
                self.assertIn(template, layout.apply(herdr, template, "m"))
                tree = herdr.tree("t1")
                self.assertEqual(tree, layout.plan(template, "m", list("abcd"), DESKTOP))
                self.assertEqual(set(herdr.tabs), {"t1", "user"}, "holding tab left behind")
        self.assertEqual(herdr.tree("user"), "u")

    def test_reapplying_a_layout_only_rebalances(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "a", "b"], "right")})
        layout.apply(herdr, "main-left", "m")
        moves = len(herdr.moves)
        herdr.call("layout.set_split_ratio", tab_id="t1", path=[], ratio=0.8)
        layout.apply(herdr, "main-left", "m")
        self.assertEqual(len(herdr.moves), moves)
        self.assertEqual(herdr.tree("t1").ratio, layout.MAIN_SHARE)

    def test_main_need_not_be_first_and_keeps_others_in_order(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["a", "m", "b"], "down")})
        layout.apply(herdr, "main-left", "m")
        self.assertEqual(layout.shape(herdr.tree("t1")), ("right", "m", ("down", "a", "b")))

    def test_offload_gives_each_other_pane_its_own_named_tab(self) -> None:
        herdr = FakeHerdr({"t1": layout.plan("main-left", "m", list("abc"), DESKTOP)},
                          labels={"a": "feat-lane-tabs", "c": "x" * 40})
        self.assertEqual(layout.apply(herdr, "offload", "m"), "moved 3 pane(s) to their own tabs")
        self.assertEqual(herdr.tree("t1"), "m")
        self.assertEqual([(pane, dest["label"]) for pane, dest in herdr.moves],
                         [("a", "feat-lane-tabs"), ("b", "title b"), ("c", "x" * layout.LABEL_CHARS)])
        self.assertEqual(len(herdr.tabs), 4)
        self.assertEqual(layout.apply(herdr, "offload", "m"), "nothing to offload")


class CollectTests(unittest.TestCase):
    def test_collect_reverses_offload_and_keeps_the_users_focus(self) -> None:
        herdr = FakeHerdr({"t1": layout.plan("main-left", "m", list("ab"), DESKTOP), "user": "u"})
        layout.apply(herdr, "offload", "m")
        lanes = [tab for tab in herdr.tabs if tab not in ("t1", "user")]
        self.assertEqual(layout.collect(herdr, "m", lanes), "collected 2 pane(s) from 2 tab(s) beside m")
        self.assertEqual(herdr.tree("t1"), layout.plan("main-left", "m", list("ab"), DESKTOP))
        self.assertEqual(set(herdr.tabs), {"t1", "user"}, "emptied lane tabs close")
        self.assertIsNone(herdr.focused)

    def test_collect_appends_tabs_in_the_given_order_and_refuses_foreign_tabs(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "down"), "p": layout.chain(["a", "b"], "right"),
                           "q": "c"})
        layout.collect(herdr, "m", ["q", "p", "q"])
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "x", "c", "a", "b"])
        for tabs in (["t1"], ["nope"]):
            with self.subTest(tabs=tabs), self.assertRaises(layout.HerdrError):
                layout.collect(herdr, "m", tabs)

    def test_collect_takes_a_label_or_a_unique_id_suffix_as_on_rex(self) -> None:
        """Issue #141: collect's tabs, like Rex's, by full ID, unique ID suffix or unique label; an ambiguous or
        unknown one is refused before any move."""
        herdr = FakeHerdr({"t1": "m", "tab-p": "a", "tab-q": "b", "tab-r": "c"})
        herdr.tab_labels.update({"tab-p": "lanes", "tab-q": "docs", "tab-r": "docs"})
        self.assertEqual(layout.collect(herdr, "m", ["lanes", "-q"]), "collected 2 pane(s) from 2 tab(s) beside m")
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "a", "b"])
        herdr = FakeHerdr({"t1": "m", "one-q": "b", "two-q": "c"})
        herdr.tab_labels.update({"one-q": "docs", "two-q": "docs"})
        for value, message in (("docs", "matches more than one"), ("-q", "matches more than one"),
                               ("nope", "is not another tab of this workspace")):
            with self.subTest(value=value), self.assertRaisesRegex(layout.HerdrError, message):
                layout.collect(herdr, "m", [value])
        self.assertEqual(herdr.moves, [])

    def test_picker_toggles_tabs_and_applies_on_enter(self) -> None:
        herdr = FakeHerdr({"t1": "m", "p": "a", "q": layout.chain(["b", "c"], "down"), "r": "d"})
        out = io.StringIO()
        with mock.patch.object(layout, "read_key", side_effect=["1", "3", "1", "2", "\r"]), \
                contextlib.redirect_stdout(out):
            self.assertIn("from 2 tab(s)", layout.run(herdr, "collect", "m", []))
        self.assertIn("Q · 2 pane(s) · idle", out.getvalue())
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "b", "c", "d"])
        self.assertIn("p", herdr.tabs)
        for keys in (["1", "q"], ["\n"]):
            with self.subTest(keys=keys), mock.patch.object(layout, "read_key", side_effect=keys), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertIsNone(layout.run(herdr, "collect", "m", []), "cancel leaves the tabs alone")
        self.assertEqual(layout.run(FakeHerdr({"t1": "m"}), "collect", "m", []), "no other tab in this workspace")


class GatherTests(unittest.TestCase):
    def test_gather_brings_a_tab_beside_the_chosen_pane(self) -> None:
        herdr = FakeHerdr({"t1": "m", "lanes": layout.chain(["a", "b"], "down"), "user": "u"})
        self.assertIn("gathered 2 pane(s) beside m", layout.gather(herdr, "a", "m"))
        self.assertEqual(herdr.tree("t1"), layout.plan("main-left", "m", list("ab"), DESKTOP))
        self.assertNotIn("lanes", herdr.tabs)
        self.assertEqual(herdr.focused, "m", "the user follows the panes back")

    def test_gather_keeps_destination_panes_first_and_refuses_its_own_tab(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "down"), "lanes": layout.chain(["a", "b"], "down")})
        layout.gather(herdr, "b", "m")
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "x", "a", "b"])
        with self.assertRaises(layout.HerdrError):
            layout.gather(herdr, "a", "m")

    def test_gather_refuses_another_workspace_before_any_move(self) -> None:
        herdr = FakeHerdr({"t1": "m", "lanes": layout.chain(["a", "b"], "down")})
        herdr.workspaces["t1"] = "w2"
        with self.assertRaisesRegex(layout.HerdrError, "another workspace"):
            layout.gather(herdr, "a", "m")
        self.assertEqual(herdr.moves, [])

    def test_gather_takes_a_pane_label_or_a_unique_id_suffix_as_on_rex(self) -> None:
        """Issue #141: gather's destination, like Rex's, by full ID, unique ID suffix or unique label, among the panes
        of this workspace's other tabs; an ambiguous one is refused before any move."""
        herdr = FakeHerdr({"t1": "pane-m", "lanes": layout.chain(["a", "b"], "down")}, labels={"pane-m": "coord"})
        self.assertIn("gathered 2 pane(s) beside pane-m", layout.gather(herdr, "a", "coord"))
        herdr = FakeHerdr({"t1": "pane-m", "lanes": layout.chain(["a", "b"], "down")})
        self.assertIn("beside pane-m", layout.gather(herdr, "a", "-m"))
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "right"), "lanes": "a", "far": "f"},
                          labels={"m": "dup", "x": "dup", "f": "away"})
        herdr.workspaces["far"] = "w2"
        for value, message in (("dup", "matches more than one"), ("away", "is not a pane of another tab"),
                               ("a", "already in this tab"), ("f", "another workspace")):
            with self.subTest(value=value), self.assertRaisesRegex(layout.HerdrError, message):
                layout.gather(herdr, "a", value)
        self.assertEqual(herdr.moves, [])

    def test_picker_lists_panes_of_other_tabs_and_runs_the_choice(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "right"), "lanes": layout.chain(["a", "b"], "down")})
        self.assertEqual(layout.destinations(herdr, "a"), [("m", "T1 · agent-m"), ("x", "T1 · agent-x")])
        with mock.patch.object(layout, "read_key", side_effect=["2"]), contextlib.redirect_stdout(io.StringIO()):
            self.assertIn("beside x", layout.run(herdr, "gather", "a", []))
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["x", "m", "a", "b"])
        self.assertEqual(layout.run(herdr, "gather", "m", []), "no pane in another tab of this workspace")
        herdr = FakeHerdr({"t1": "m", "lanes": "a"})
        with mock.patch.object(layout, "read_key", side_effect=["6", "q"]), contextlib.redirect_stdout(io.StringIO()):
            self.assertIsNone(layout.run(herdr, "menu", "a", []), "cancel leaves the tabs alone")
        self.assertEqual(herdr.moves, [])


class PresetTests(unittest.TestCase):
    """review and ops against the fake: the panes, their lines, notes for missing tools, no focus."""

    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="herdr layout presets "))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        self.state = self.tmp / "state"
        self.worktree = self.tmp / "worktree"
        (self.worktree / ".git").mkdir(parents=True)

    def tools(self, *names: str) -> None:
        for name in names:
            path = self.bin / name
            path.write_text("#!/bin/sh\n")
            path.chmod(0o755)

    def run_preset(self, herdr: FakeHerdr, *argv: str, cwd: Path | None = None) -> str:
        env = {"PATH": str(self.bin), "HOME": str(self.tmp / "home"), "XDG_STATE_HOME": str(self.state)}
        with mock.patch.dict("os.environ", env, clear=True), \
                mock.patch.object(layout.os, "getcwd", return_value=str(cwd or self.worktree)):
            result = layout.run(herdr, argv[0], "m", list(argv[1:]))
        assert result is not None
        return result

    def assert_no_focus(self, herdr: FakeHerdr) -> None:
        self.assertNotIn("pane.focus", herdr.calls)
        self.assertIsNone(herdr.focused)

    def test_presets_match_the_shared_module(self) -> None:
        self.assertEqual(layout.PRESETS, layout.load_presets().PRESETS)

    def test_review_opens_lazygit_and_nvim_in_a_new_tab(self) -> None:
        self.tools("lazygit", "nvim")
        result = self.worktree / "result-1.md"
        result.write_text("RESULT: done\n")
        herdr = FakeHerdr({"t1": "m"})
        report = self.run_preset(herdr, "review", "result-1.md")
        self.assertEqual(report, "review: opened lazygit, nvim in tab review:result-1, focus unchanged")
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "review:result-1")
        git, viewer = layout.leaves(herdr.tree(tab))
        self.assertEqual(layout.shape(herdr.tree(tab)), ("right", git, viewer))
        self.assertEqual((herdr.labels[git], herdr.typed[git]), ("review:lazygit", "lazygit"))
        self.assertEqual((herdr.labels[viewer], herdr.typed[viewer]), ("review:nvim", f"nvim -R '{result.resolve()}'"))
        self.assertEqual(herdr.tree("t1"), "m")
        self.assert_no_focus(herdr)
        self.assertEqual(self.run_preset(herdr, "review", "result-1.md"),
                         "review is already open: tab review:result-1 (close it to open it again)")

    def test_review_notes_missing_nvim_and_a_directory_outside_git(self) -> None:
        self.tools("lazygit")
        (self.state / "lane").mkdir(parents=True)
        outside = self.tmp / "plain"
        outside.mkdir()
        herdr = FakeHerdr({"t1": "m"})
        self.run_preset(herdr, "review", cwd=outside)
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "review")
        git, viewer = layout.leaves(herdr.tree(tab))
        self.assertIn("not a Git worktree", herdr.typed[git])
        self.assertIn("nvim is not installed", herdr.typed[viewer])
        self.assertIn("default dependency", herdr.typed[viewer])

    def test_review_without_a_file_browses_the_lane_results(self) -> None:
        self.tools("lazygit", "nvim")
        (self.state / "lane").mkdir(parents=True)
        herdr = FakeHerdr({"t1": "m"})
        self.run_preset(herdr, "review")
        viewer = layout.leaves(herdr.tree(next(iter(set(herdr.tabs) - {"t1"}))))[1]
        self.assertEqual(herdr.typed[viewer], f"nvim -R '{self.state / 'lane'}'")

    def test_review_of_a_missing_file_opens_nothing(self) -> None:
        herdr = FakeHerdr({"t1": "m"})
        with self.assertRaisesRegex(layout.HerdrError, "review: no such file: nope.md"):
            self.run_preset(herdr, "review", "nope.md")
        self.assertEqual(list(herdr.tabs), ["t1"])
        self.assertEqual(herdr.typed, {})

    def test_ops_opens_btop_logs_and_services_in_a_new_tab(self) -> None:
        self.tools("btop", "watch", "mux-service")
        jobs = self.state / "mux-job" / "herdr"
        jobs.mkdir(parents=True)
        (jobs / "build.log").write_text("ok\n")
        herdr = FakeHerdr({"t1": "m"})
        self.assertEqual(self.run_preset(herdr, "ops"),
                         "ops: opened btop, logs, services in tab ops, focus unchanged")
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "ops")
        btop, logs, services = layout.leaves(herdr.tree(tab))
        self.assertEqual(layout.shape(herdr.tree(tab)), ("right", btop, ("down", logs, services)))
        self.assertEqual(herdr.typed, {btop: "btop", logs: f"tail -n 20 -F '{jobs}'/*.log",
                                       services: "watch -n 10 mux-service list"})
        self.assertEqual([herdr.labels[pane] for pane in (btop, logs, services)],
                         ["ops:btop", "ops:logs", "ops:services"])
        self.assert_no_focus(herdr)
        self.assertEqual(self.run_preset(herdr, "ops"), "ops is already open: tab ops (close it to open it again)")

    def test_ops_notes_each_missing_tool(self) -> None:
        herdr = FakeHerdr({"t1": "m"})
        report = self.run_preset(herdr, "ops")
        self.assertTrue(report.endswith("; a note instead of: btop, logs, services"), report)
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "ops")
        btop, logs, services = (herdr.typed[pane] for pane in layout.leaves(herdr.tree(tab)))
        self.assertIn("btop is not installed", btop)
        # The toolkit is a component since its packages moved to the package lists (#171, 8a).
        self.assertIn("installer/sync.py install --yes --components toolkit", btop)
        self.assertIn("no mux-job logs yet", logs)
        self.assertIn("watch is not installed", services)
        self.assertIn("--components toolkit", services)


class CommandLineTests(unittest.TestCase):
    def test_usage_and_environment_errors(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(layout.main([]), 2)
            self.assertEqual(layout.main(["spiral"]), 2)
            self.assertEqual(layout.main(["main-left", "m"]), 2)
            self.assertEqual(layout.main(["gather", "m", "x"]), 2)
            self.assertEqual(layout.main(["menu", "x"]), 2)
            self.assertEqual(layout.main(["ops", "x"]), 2)
            self.assertEqual(layout.main(["review", "a.md", "b.md"]), 2)
            with mock.patch.dict("os.environ", {}, clear=True):
                self.assertEqual(layout.main(["main-left"]), 2)
        # Issue #141: -h and --help print the usage and the help on stdout and exit 0, as mux-layout on Rex.
        for flag in ("-h", "--help"):
            with self.subTest(flag=flag), contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(layout.main([flag]), 0)
            self.assertTrue(out.getvalue().startswith("usage: herdr-layout "), out.getvalue())
            self.assertIn("Arrange the panes of one Herdr tab", out.getvalue())


    def test_mux_layout_runs_herdr_layout_on_the_herdr_backend(self) -> None:
        """Issue #141: mux-layout with MUX_BACKEND=herdr execs herdr-layout (its sibling or on PATH); --help answers."""
        import os
        import subprocess
        root = Path(__file__).resolve().parents[4]
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "herdr-layout").symlink_to(root / "tools/mux/bin/herdr-layout")
            env = {"PATH": f"{tmp}:{os.environ.get('PATH', '')}", "HOME": tmp, "MUX_BACKEND": "herdr"}
            done = subprocess.run([sys.executable, str(root / "tools/mux/bin/mux-layout"), "--help"], env=env,
                                  capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertTrue(done.stdout.startswith("usage: herdr-layout "), done.stdout)
