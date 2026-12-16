#!/usr/bin/env python3
"""check_provider_smoke.py (the provider live smoke, which replaced check_herdr_runtime.py, #211) against fakes.

--provider herdr, against a fake herdr and a fake Herdr socket: inside Herdr as before, outside Herdr (a Rex pane)
through the server `herdr status server --json` finds running, with the Herdr provider's read-only primitives there,
or the CLI help only when none runs; it never starts or stops a server. Offline, in a temporary HOME: `herdr config
check` on the managed config.toml, the installed Herdr helpers (mux_herdr, mux_job, herdr_shared, herdr_events)
against the repository (stale fails), the shared tools/mux/lib modules (stale warns). --provider rex, against a fake
rex: the Rex provider's read-only primitives through the server whoami reaches, or a pass that says none is."""
from __future__ import annotations

import importlib.util
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CHECK = ROOT / "installer/checks/check_provider_smoke.py"
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("check_provider_smoke", CHECK)
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)
PIN = check.PINNED
VALUES = ", ".join(sorted({value for values in check.VALUES.values() for value in values}))
# Every --help lists every flag the helpers pass, each with every value the check looks for.
HELP = "".join(f"{flag} <X>\n  possible values: {VALUES}\n\n"
               for flag in sorted({flag for flags in check.CLI.values() for flag in flags}))
FAKE = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
args = sys.argv[1:]
state = Path(os.environ["FAKE_HERDR_DIR"])
with open(state / "calls.log", "a") as log:
    log.write(" ".join(args) + "\n")
if args == ["--version"]:
    print("herdr " + os.environ["FAKE_HERDR_PIN"])
elif args[-1:] == ["--help"]:
    print((state / "help.txt").read_text())
else:
    answer = state / ("_".join(args).replace("-", "") + ".json")
    if not answer.is_file():
        sys.exit(2)
    print(answer.read_text())
'''
PANE = {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": "/home/example-user",
        "foreground_cwd": "/home/example-user", "agent_status": "unknown"}
TAB = {"tab_id": "w1:t1", "label": "1", "workspace_id": "w1"}
PLUGINS = {"result": {"plugins": [{"plugin_id": "loomatic.autoname", "enabled": True},
                                  {"plugin_id": "loomatic.laneguard", "enabled": True}]}}


class FakeServer:
    """A Herdr socket answering the read-only methods and events.subscribe; it records each method and pane."""

    def __init__(self, path: Path) -> None:
        self.calls: list[tuple[str, dict]] = []
        self.listener = socket.socket(socket.AF_UNIX)
        self.listener.bind(str(path))
        self.listener.listen()
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self) -> None:
        while True:
            try:
                client, _ = self.listener.accept()
            except OSError:
                return
            with client:
                buffer = b""
                while not buffer.endswith(b"\n"):
                    chunk = client.recv(65536)
                    if not chunk:
                        break
                    buffer += chunk
                request = json.loads(buffer)
                self.calls.append((request["method"], request["params"]))
                result = {"pane.layout": {"layout": {"tab_id": "w1:t1", "workspace_id": "w1"}},
                          "events.subscribe": {"type": "subscription_started"}}.get(request["method"], {})
                client.sendall((json.dumps({"id": request["id"], "result": result}) + "\n").encode())

    def close(self) -> None:
        self.listener.close()


class HerdrRuntimeCheckTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="hrc-", dir="/tmp")  # a short path: AF_UNIX limits its length
        self.dir = Path(self.tmp.name)
        self.addCleanup(self.tmp.cleanup)
        (self.dir / "bin").mkdir()
        fake = self.dir / "bin/herdr"
        fake.write_text(FAKE)
        fake.chmod(0o755)
        (self.dir / "help.txt").write_text(HELP)
        self.socket = self.dir / "herdr.sock"
        self.server = FakeServer(self.socket)
        self.addCleanup(self.server.close)
        self.answer("pane_list", {"result": {"panes": [PANE]}})
        self.answer("tab_list", {"result": {"tabs": [TAB]}})
        self.answer("plugin_list_json", PLUGINS)
        self.answer("machine_list_json", [{"id": "m1", "label": "box2", "target": "me@box2.lan", "enabled": True}])
        self.status(running=True)
        (self.dir / "config_check.json").write_text("config: ok")
        # A home as the mux and herdr components install it.
        self.home = self.dir / "home"
        (self.home / ".config/herdr").mkdir(parents=True)
        shutil.copy(ROOT / "dotfiles/herdr/.config/herdr/config.toml", self.home / ".config/herdr/config.toml")
        (self.home / ".local/lib/mux").mkdir(parents=True)
        for entry in sorted((ROOT / "tools/mux/lib").iterdir()):
            if entry.is_dir() and entry.name != "__pycache__":
                shutil.copytree(entry, self.home / ".local/lib/mux" / entry.name,
                                ignore=shutil.ignore_patterns("__pycache__"))
            elif entry.suffix == ".py":
                shutil.copy(entry, self.home / ".local/lib/mux" / entry.name)

    def answer(self, name: str, data: dict) -> None:
        (self.dir / f"{name}.json").write_text(json.dumps(data))

    def status(self, running: bool, compatible: bool = True) -> None:
        self.answer("status_server_json", {"status": "running" if running else "not_running", "running": running,
                                           "version": PIN if running else None,
                                           "compatible": compatible if running else None,
                                           "endpoint_compatible": compatible if running else None,
                                           "socket": str(self.socket)})

    def run_check(self, **env: str) -> subprocess.CompletedProcess[str]:
        base = {key: value for key, value in os.environ.items()
                if key not in ("HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID")}
        base.update(PATH=f"{self.dir / 'bin'}:{os.environ['PATH']}", FAKE_HERDR_DIR=str(self.dir), HOME=str(self.home),
                    FAKE_HERDR_PIN=PIN, PYTHONDONTWRITEBYTECODE="1", **env)
        return subprocess.run([sys.executable, str(CHECK), "--provider", "herdr"], capture_output=True, text=True,
                              env=base, timeout=60)

    def calls(self) -> list[str]:
        return (self.dir / "calls.log").read_text().splitlines()

    def assert_never_starts_or_stops_a_server(self) -> None:
        commands = [call for call in self.calls() if not call.endswith("--help") and call != "--version"]
        self.assertTrue(set(commands) <= {"status server --json", "pane list", "tab list", "pane current --current",
                                          "plugin list --json", "config check", "machine list --json"}, commands)

    def test_outside_herdr_without_a_server_checks_the_cli_help_only_and_says_so(self) -> None:
        self.status(running=False)
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"herdr {PIN}: CLI help; outside Herdr, no Herdr server running at {self.socket}: JSON and "
                      "socket skipped (the expected state on a Rex-only machine", result.stdout)
        self.assertNotIn("pane list", self.calls())
        self.assertEqual(self.server.calls, [])
        self.assert_never_starts_or_stops_a_server()

    def test_outside_herdr_with_a_server_checks_it_through_its_socket(self) -> None:
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        line = result.stdout
        self.assertIn(f"outside Herdr, through the running server ({PIN})", line)
        self.assertIn("pane list label, pane list agent_session not checked (no row has one)", line)
        self.assertIn("socket pane.layout, layout.export, tab.list, pane.list", line)
        self.assertIn("herdr provider primitives list_hosts (1), list_panes (1)", line)
        self.assertIn("events.subscribe", line)
        self.assertIn("autoname plugin linked without warnings", line)
        # The status's socket (no HERDR_SOCKET_PATH outside Herdr), its first pane: no current pane is asked for.
        self.assertEqual(self.server.calls[0], ("pane.layout", {"pane_id": "w1:p1"}))
        self.assertEqual([method for method, _ in self.server.calls],
                         ["pane.layout", "layout.export", "tab.list", "pane.list", "events.subscribe"])
        self.assertNotIn("pane current --current", self.calls())
        self.assert_never_starts_or_stops_a_server()

    def test_the_kinds_lanes_start_include_antigravity(self) -> None:
        self.assertEqual(check.VALUES[("agent", "start", "--kind")], ("claude", "codex", "pi", "agy"))
        for command in (("machine", "list"), ("machine", "status"), ("status", "server"), ("config", "check")):
            self.assertIn(command, check.CLI)
        (self.dir / "help.txt").write_text(HELP.replace("agy, ", ""))
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("herdr agent start --kind no longer accepts agy", result.stderr)

    def test_the_workspace_tab_agent_and_session_commands_the_helpers_call_are_checked(self) -> None:
        # lane (project workspace, tab, agent rename and keys, a pinned session's socket), herdr-service,
        # mux-job (--workspace label) and Pi's /jobs focus call these.
        expected = {("workspace", "create"): ("--label", "--cwd", "--env", "--no-focus"), ("workspace", "list"): (),
                    ("tab", "create"): ("--workspace", "--label", "--cwd", "--env", "--no-focus"), ("tab", "focus"): (),
                    ("agent", "rename"): (), ("agent", "send-keys"): (), ("session", "list"): ("--json",)}
        for command, flags in expected.items():
            self.assertLessEqual(set(flags), set(check.CLI[command]), command)
        self.status(running=False)
        (self.dir / "help.txt").write_text(HELP.replace("--env <X>", "--other <X>"))
        result = self.run_check()
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("herdr workspace create lost --env", result.stderr)

    def test_config_check_runs_offline_and_its_issues_fail(self) -> None:
        self.status(running=False)
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("; herdr config check; installed helpers match (4 own,", result.stdout)
        self.assertIn("config check", self.calls())
        (self.dir / "config_check.json").unlink()  # the fake exits 2: issues found
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn(f"herdr config check {self.home / '.config/herdr/config.toml'} failed (exit 2)", result.stderr)
        # A managed copy that differs warns, with the sync; without one there is nothing to check.
        (self.dir / "config_check.json").write_text("config: ok")
        (self.home / ".config/herdr/config.toml").write_text("[ui]\n")
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("config.toml differs from dotfiles/herdr/.config/herdr/config.toml; sync it", result.stderr)
        self.assertIn("passed with 1 warning", result.stdout)
        (self.home / ".config/herdr/config.toml").unlink()
        self.run_check()
        self.assertEqual(self.calls().count("config check"), 3)
        self.assert_never_starts_or_stops_a_server()

    def test_stale_herdr_helpers_fail_and_stale_shared_modules_warn(self) -> None:
        self.status(running=False)
        for target, stale in ((".local/lib/mux/mux_herdr/job.py", "tools/mux/lib/mux_herdr in job.py"),
                              (".local/lib/mux/mux_job/core.py", "tools/mux/lib/mux_job in core.py"),
                              (".local/lib/mux/herdr_events.py", "tools/mux/lib/herdr_events.py in herdr_events.py")):
            with self.subTest(target=target):
                path = self.home / target
                kept = path.read_bytes()
                path.write_text("# stale\n")
                result = self.run_check()
                self.assertEqual(result.returncode, 1)
                self.assertIn(f"differs from {stale}; sync it", result.stderr)
                path.write_bytes(kept)
        shutil.rmtree(self.home / ".local/lib/mux/mux_herdr")
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("mux_herdr is missing: install the mux and herdr components", result.stderr)
        shutil.copytree(ROOT / "tools/mux/lib/mux_herdr", self.home / ".local/lib/mux/mux_herdr",
                        ignore=shutil.ignore_patterns("__pycache__"))
        # Shared modules warn; the other backend's package is check_rex_runtime.py's.
        (self.home / ".local/lib/mux/mux_lane/state.py").write_text("# stale\n")
        shutil.rmtree(self.home / ".local/lib/mux/mux_rex")
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("mux_lane differs from tools/mux/lib/mux_lane in state.py; sync it", result.stderr)
        self.assertNotIn("mux_rex", result.stderr)
        self.assertIn("passed with 1 warning", result.stdout)

    def test_a_plugin_not_linked_is_reported_beside_a_linked_one(self) -> None:
        # The former-id check (dotfiles.*) left in stage 8c (#171): docs/cleanup.md names the unlink command.
        self.answer("plugin_list_json", {"result": {"plugins": [{"plugin_id": "loomatic.laneguard"}]}})
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("autoname plugin not linked; laneguard plugin linked without warnings", result.stdout)
        self.assert_never_starts_or_stops_a_server()

    def test_outside_herdr_a_lost_field_or_an_incompatible_server_fails(self) -> None:
        self.answer("pane_list", {"result": {"panes": [{k: v for k, v in PANE.items() if k != "foreground_cwd"}]}})
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("herdr pane list JSON lost one of", result.stderr)
        self.status(running=True, compatible=False)
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn(f"the running Herdr server ({PIN}) is not compatible with herdr {PIN}", result.stderr)
        self.assert_never_starts_or_stops_a_server()

    def test_inside_herdr_its_own_pane_must_carry_a_label_and_an_agent_session(self) -> None:
        current = {**PANE, "label": "root", "agent_session": {"agent": "claude"}}
        self.answer("pane_current_current", {"result": {"pane": current}})
        self.answer("pane_list", {"result": {"panes": [PANE, current]}})
        result = self.run_check(HERDR_ENV="1", HERDR_SOCKET_PATH=str(self.socket))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("outside Herdr", result.stdout)
        self.assertNotIn("status server --json", self.calls())
        self.assertIn("pane current --current", self.calls())
        self.answer("pane_list", {"result": {"panes": [PANE]}})
        result = self.run_check(HERDR_ENV="1", HERDR_SOCKET_PATH=str(self.socket))
        self.assertEqual(result.returncode, 1)
        self.assertIn("herdr pane list JSON lost one of", result.stderr)


FAKE_REX = """#!/bin/sh
echo "rex $*" >> "$FAKE_REX_LOG"
case "$*" in
  *"whoami --json") [ -n "$FAKE_REX_UP" ] || { echo "Error: no Rex server" >&2; exit 4; }
    echo '{"session_id": "session:01", "block_id": "block:01"}' ;;
  *"hosts --json"*) echo '{"hosts": [{"host": {"id": "h1", "label": "box2", "endpoints": ["ssh://me@box2.lan"]}}]}' ;;
  *"window ls -s session:01 --json --short=false") echo '{"windows": [{"window_id": "window:01", "label": "w"}]}' ;;
  *"block inspect block:01 --json") echo '{"session_id": "session:01", "block": {"label": "coord"}}' ;;
  *"ls --json") echo '{"sessions": [{"session_id": "session:01", "label": "work"}]}' ;;
  *) exit 2 ;;
esac
"""


class RexProviderSmokeTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="prs-")
        self.dir = Path(self.tmp.name)
        self.addCleanup(self.tmp.cleanup)
        (self.dir / "bin").mkdir()
        (self.dir / "bin/rex").write_text(FAKE_REX)
        (self.dir / "bin/rex").chmod(0o755)
        self.log = self.dir / "calls.log"

    def run_check(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        # Bytecode allowed, as on a workstation: the check itself must not write any into the tree.
        base = {key: value for key, value in os.environ.items()
                if key not in ("REX_BLOCK", "REX_SESSION", "MUX_JOB_REX", "HERDR_ENV", "HERDR_PANE_ID",
                               "PYTHONDONTWRITEBYTECODE")}
        base.update(PATH=f"{self.dir / 'bin'}:{os.environ['PATH']}", FAKE_REX_LOG=str(self.log), HOME=str(self.dir),
                    **env)
        return subprocess.run([sys.executable, str(CHECK), *args], capture_output=True, text=True, env=base,
                              timeout=60)

    def test_without_a_reachable_server_it_says_so_and_passes_without_starting_one(self) -> None:
        result = self.run_check("--provider", "rex")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("rex: no Rex server reachable (Error: no Rex server): primitives skipped", result.stdout)
        self.assertTrue(all("--autostart=false" in line for line in self.log.read_text().splitlines()))

    def test_in_a_rex_terminal_it_runs_the_read_only_primitives(self) -> None:
        result = self.run_check("--provider", "rex", FAKE_REX_UP="1", REX_BLOCK="block:01")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("rex: rex provider primitives list_hosts (1), list_panes (1), describe (work / coord) passed",
                      result.stdout)
        commands = [line.split(" ", 1)[1] for line in self.log.read_text().splitlines()]
        self.assertFalse([line for line in commands if " new" in line or " close" in line], commands)
        # It imports the repository's providers without writing their bytecode into the tree.
        self.assertFalse(any((ROOT / "tools/mux/lib").rglob("__pycache__")))

    def test_the_provider_is_required(self) -> None:
        result = self.run_check()
        self.assertEqual(result.returncode, 2)
        self.assertIn("--provider", result.stderr)


if __name__ == "__main__":
    unittest.main()
