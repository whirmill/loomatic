#!/usr/bin/env python3
"""check_provider_smoke.py (the provider live smoke, #211; verify --live's since stage 15) and check_herdr_runtime.py
(its offline part, bare verify's herdr probe: no server contact) against fakes.

--provider herdr, against a fake herdr and a fake Herdr socket: inside Herdr as before, outside Herdr (a Rex pane)
through the server `herdr status server --json` finds running, with the Herdr provider's read-only primitives there,
or the CLI help only when none runs; it never starts or stops a server; the Herdr provider's input commands pinned to
their usage. Offline, in a temporary HOME: `herdr config check` on the managed config.toml, the installed Herdr helpers
(mux_herdr, mux_job, mux_provider, herdr_shared, herdr_events) against the repository (stale fails), the shared
tools/mux/lib modules (stale warns). --provider rex, against a fake rex: the Rex provider's read-only primitives through
the server whoami reaches, or a pass that says none is. --write against fake launchers: closed on a failure too, and a
ready pattern that never matches the typed command."""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock
from fixture_tree import fixture_repo

ROOT = fixture_repo()  # never the checkout's trees (#228)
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
HELP += "".join(f"{usage}\n\n" for usage in check.USAGE.values())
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
                result = {"events.subscribe": {"type": "subscription_started"}}.get(request["method"], {})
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
        self.answer("pane_get_w1:p1", {"result": {"pane": {**PANE, "label": "coord"}}})
        self.answer("workspace_list", {"result": {"workspaces": [{"workspace_id": "w1", "label": "work"}]}})
        (self.dir / "pane_read_w1:p1_source_recent_lines_200.json").write_text("$ make\nready\n")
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
                                          "plugin list --json", "config check", "machine list --json",
                                          "pane get w1:p1", "workspace list",
                                          "pane read w1:p1 --source recent --lines 200"}, commands)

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
        self.assertIn("herdr provider primitives list_hosts (1), list_panes (1), describe (work / coord), "
                      "capture (200 lines)", line)
        # The read a --ready poll makes (mux_service.core.READY_LINES), live: a --lines bound Herdr refuses fails here.
        self.assertIn("pane read w1:p1 --source recent --lines 200", self.calls())
        self.assertIn("events.subscribe", line)
        self.assertIn("autoname plugin linked without warnings", line)
        # The status's socket (no HERDR_SOCKET_PATH outside Herdr), its first pane: no current pane is asked for.
        method, params = self.server.calls[0]
        self.assertEqual(method, "events.subscribe")
        self.assertIn({"type": "pane.agent_status_changed", "pane_id": "w1:p1"}, params["subscriptions"])
        self.assertEqual([method for method, _ in self.server.calls], ["events.subscribe"])
        self.assertNotIn("pane current --current", self.calls())
        self.assert_never_starts_or_stops_a_server()

    def test_the_offline_herdr_runtime_check_contacts_no_server(self) -> None:
        # Bare verify's herdr probe (stage 15): inside Herdr with a server running it still reads only the CLI's
        # --version and --help and runs `herdr config check`; the server and its socket are verify --live's.
        result = self.run_check_offline(HERDR_ENV="1", HERDR_SOCKET_PATH=str(self.socket))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"[check_herdr_runtime] herdr {PIN}: CLI help; herdr config check; installed helpers match", result.stdout)
        self.assertEqual([call for call in self.calls() if not call.endswith("--help")], ["--version", "config check"])
        self.assertEqual(self.server.calls, [])

    def run_check_offline(self, **env: str) -> subprocess.CompletedProcess[str]:
        base = {key: value for key, value in os.environ.items()
                if key not in ("HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID")}
        base.update(PATH=f"{self.dir / 'bin'}:{os.environ['PATH']}", FAKE_HERDR_DIR=str(self.dir), HOME=str(self.home),
                    FAKE_HERDR_PIN=PIN, PYTHONDONTWRITEBYTECODE="1", **env)
        return subprocess.run([sys.executable, str(CHECK.with_name("check_herdr_runtime.py"))], capture_output=True,
                              text=True, env=base, timeout=60)

    def test_the_kinds_lanes_start_include_antigravity(self) -> None:
        self.assertEqual(check.VALUES[("agent", "start", "--kind")], ("claude", "codex", "pi", "agy"))
        for command in (("machine", "list"), ("machine", "status"), ("status", "server"), ("config", "check")):
            self.assertIn(command, check.CLI)
        (self.dir / "help.txt").write_text(HELP.replace("agy, ", ""))
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("herdr agent start --kind no longer accepts agy", result.stderr)

    def test_the_herdr_providers_input_commands_are_pinned_to_their_usage(self) -> None:
        # HerdrProvider.send_text and send_keys pass positional arguments: herdr 0.9.5's usage lines.
        self.assertEqual(check.CLI[("pane", "send-text")], ())
        self.assertEqual(check.USAGE, {("pane", "send-text"): "Usage: herdr pane send-text <PANE_ID> <TEXT>",
                                       ("pane", "send-keys"): "Usage: herdr pane send-keys <PANE_ID> <KEY>...",
                                       ("pane", "read"): "Usage: herdr pane read [OPTIONS] <PANE_ID>"})
        # HerdrProvider.capture: `pane read <PANE_ID> --source recent --lines N`.
        self.assertEqual(check.CLI[("pane", "read")], ("--source", "--lines"))
        self.assertEqual(check.VALUES[("pane", "read", "--source")], ("recent",))
        self.status(running=False)
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("pane send-text --help", self.calls())
        (self.dir / "help.txt").write_text(HELP.replace("<PANE_ID> <TEXT>", "--pane <PANE_ID> <TEXT>"))
        result = self.run_check()
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("herdr pane send-text no longer takes its arguments as the Herdr provider passes them", result.stderr)
        (self.dir / "help.txt").write_text(HELP.replace("pane read [OPTIONS] <PANE_ID>", "pane read <PANE_ID> [OPTIONS]"))
        result = self.run_check()
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("herdr pane read no longer takes its arguments as the Herdr provider passes them", result.stderr)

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
        self.assertIn("; herdr config check; installed helpers match (5 own,", result.stdout)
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
                              (".local/lib/mux/mux_provider.py", "tools/mux/lib/mux_provider.py in mux_provider.py"),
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

    def test_a_home_whose_install_record_has_no_mux_component_skips_the_installed_helpers(self) -> None:
        # One backend per machine (#239): a profile without lanes or mux tools has no ~/.local/lib/mux to check.
        self.status(running=False)
        shutil.rmtree(self.home / ".local/lib/mux")
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True, exist_ok=True)
        record.write_text(json.dumps({"format": 1, "profile": "access-only", "components": ["bash-login", "zsh"]}))
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("installed helpers skipped: the install record", result.stdout)
        # With the mux component recorded, the missing helpers fail as before.
        record.write_text(json.dumps({"format": 1, "components": ["herdr", "mux"]}))
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("is missing: install the mux and herdr components", result.stderr)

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
  *"capture -b block:01 --trim --unwrap") printf '$ make\nready\n' ;;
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
        # Bytecode another process left in the tree is not this check's: only a cache it would add counts.
        caches = set((ROOT / "tools/mux/lib").rglob("*.pyc"))
        result = self.run_check("--provider", "rex", FAKE_REX_UP="1", REX_BLOCK="block:01")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("rex: rex provider primitives list_hosts (1), list_panes (1), describe (work / coord), "
                      "capture (200 lines) passed", result.stdout)
        commands = [line.split(" ", 1)[1] for line in self.log.read_text().splitlines()]
        self.assertFalse([line for line in commands if " new" in line or " close" in line], commands)
        # It imports the repository's providers without writing their bytecode into the tree.
        self.assertEqual(set((ROOT / "tools/mux/lib").rglob("*.pyc")) - caches, set())

    def test_the_provider_is_required(self) -> None:
        result = self.run_check()
        self.assertEqual(result.returncode, 2)
        self.assertIn("--provider", result.stderr)


class ProviderWriteTerminalGuardTests(unittest.TestCase):
    """The direct --write guard uses the providers' own_workspace terminal identity before opening anything."""

    def main(self, provider: str, env: dict[str, str]) -> tuple[int | None, str, mock.Mock]:
        output = io.StringIO()
        write = mock.Mock(return_value="write smoke")
        with (mock.patch.dict(os.environ, env, clear=True),
              mock.patch.object(check, f"{provider}_smoke", return_value=(["read-only"], [])),
              mock.patch.object(check, "write_smoke", write),
              contextlib.redirect_stderr(output)):
            try:
                result = check.main(["--provider", provider, "--write"])
            except SystemExit as error:
                result = error.code
        return result, output.getvalue(), write

    def test_herdr_write_requires_a_pane_id_not_herdr_env(self) -> None:
        result, error, write = self.main("herdr", {"HERDR_ENV": "1"})

        self.assertEqual(result, 1)
        self.assertIn("HERDR_PANE_ID is unset", error)
        write.assert_not_called()

    def test_herdr_write_proceeds_from_its_own_pane_with_an_inherited_rex_block(self) -> None:
        result, error, write = self.main("herdr", {"HERDR_PANE_ID": "w1:p1", "REX_BLOCK": "block:01"})

        self.assertEqual(result, 0, error)
        write.assert_called_once_with("herdr")

    def test_rex_write_refuses_a_herdr_pane_even_with_its_inherited_block(self) -> None:
        result, error, write = self.main("rex", {"HERDR_PANE_ID": "w1:p1", "REX_BLOCK": "block:01"})

        self.assertEqual(result, 1)
        self.assertIn("current Herdr pane owns it", error)
        write.assert_not_called()

    def test_rex_write_proceeds_when_only_herdr_env_is_inherited(self) -> None:
        result, error, write = self.main("rex", {"HERDR_ENV": "1", "REX_BLOCK": "block:01"})

        self.assertEqual(result, 0, error)
        write.assert_called_once_with("rex")


# mux-job and mux-service as --write runs them (check.TOOLS): each call logged with the bytecode setting it got; the
# call named in FAKE_TOOLS_FAIL ("mux-job wait") exits 1.
FAKE_TOOL = r"""#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
tool, args = Path(sys.argv[0]).name, sys.argv[1:]
with open(os.environ["FAKE_TOOLS_LOG"], "a") as log:
    log.write(json.dumps({"argv": [tool, *args], "bytecode": os.environ.get("PYTHONDONTWRITEBYTECODE")}) + "\n")
if f"{tool} {args[0]}" == os.environ.get("FAKE_TOOLS_FAIL"):
    sys.exit(1)
if tool == "mux-job" and args[0] == "wait":
    print(f"{args[1]}-job\nRESULT: done")
elif tool == "mux-job" and args[0] == "status":
    print(json.dumps({"jobs": [{"state": "done"}]}))
elif tool == "mux-service" and args[0] == "list":
    print(os.environ["FAKE_TOOLS_TAG"])
"""


class WriteSmokeTests(unittest.TestCase):
    """--write against fake launchers, in process, on the Rex provider (its own session from the fake rex)."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="pws-")
        self.dir = Path(self.tmp.name)
        self.addCleanup(self.tmp.cleanup)
        (self.dir / "bin").mkdir()
        (self.dir / "bin/rex").write_text(FAKE_REX)
        (self.dir / "bin/rex").chmod(0o755)
        (self.dir / "tools").mkdir()
        for name in ("mux-job", "mux-service"):
            (self.dir / "tools" / name).write_text(FAKE_TOOL)
        self.log = self.dir / "tools.jsonl"

    def write(self, **env: str) -> list[dict]:
        keep = {key: value for key, value in os.environ.items()
                if key not in ("REX_BLOCK", "REX_SESSION", "MUX_JOB_REX", "HERDR_ENV", "HERDR_PANE_ID",
                               "PYTHONDONTWRITEBYTECODE")}
        keep.update(PATH=f"{self.dir / 'bin'}:{os.environ['PATH']}", FAKE_REX_LOG=str(self.dir / "rex.log"),
                    FAKE_REX_UP="1", REX_BLOCK="block:01", FAKE_TOOLS_LOG=str(self.log),
                    FAKE_TOOLS_TAG=f"smoke-{os.getpid()}", **env)
        with mock.patch.dict(os.environ, keep, clear=True), mock.patch.object(check, "TOOLS", self.dir / "tools"):
            self.line = check.write_smoke("rex")
        return self.calls()

    def calls(self) -> list[dict]:
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []

    def test_it_runs_job_and_service_without_bytecode_and_a_ready_pattern_off_the_command_line(self) -> None:
        tag = f"smoke-{os.getpid()}"
        calls = self.write()
        self.assertEqual([row["argv"][:2] for row in calls],
                         [["mux-job", "run"], ["mux-job", "wait"], ["mux-job", "status"], ["mux-job", "clean"],
                          ["mux-service", "start"], ["mux-service", "list"], ["mux-service", "stop"]])
        self.assertEqual({row["bytecode"] for row in calls}, {"1"})
        start = calls[4]["argv"]
        ready, command = start[start.index("--ready") + 1], start[start.index("--") + 1:]
        self.assertIn("session:01", start)  # its own session, from rex whoami
        # Herdr's recent output holds the typed command line: the pattern must not match it, only the output.
        self.assertIsNone(re.search(ready, shlex.join(command)), (ready, command))
        printed = subprocess.run(command[:2] + [command[2].replace("exec sleep 600", "exit 0")], capture_output=True,
                                 text=True, check=True).stdout
        self.assertRegex(printed, ready)
        self.assertEqual(printed, f"{tag}-up\n")

    def test_a_failed_service_step_still_stops_the_service_it_started(self) -> None:
        with self.assertRaises(SystemExit):
            self.write(FAKE_TOOLS_FAIL="mux-service list")
        argv = [row["argv"] for row in self.calls()]
        tag = f"smoke-{os.getpid()}"
        self.assertEqual(argv[-1], ["mux-service", "stop", tag])
        self.assertNotIn(["mux-job", "stop", tag], argv)  # the job was cleaned already: nothing of it to close

    def test_a_failed_job_step_stops_and_cleans_the_job_and_starts_no_service(self) -> None:
        with self.assertRaises(SystemExit):
            self.write(FAKE_TOOLS_FAIL="mux-job wait")
        argv = [row["argv"] for row in self.calls()]
        tag = f"smoke-{os.getpid()}"
        self.assertEqual(argv[-2:], [["mux-job", "stop", tag], ["mux-job", "clean", tag]])
        self.assertFalse([row for row in argv if row[0] == "mux-service"])


if __name__ == "__main__":
    unittest.main()
