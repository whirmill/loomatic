#!/usr/bin/env python3
"""via-egress checks the reverse SOCKS forward, then proxies one command only; a local fake forward."""
from __future__ import annotations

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

ROOT = Path(__file__).resolve().parents[3]
TOOL = ROOT / "tools/helpers/bin/via-egress"
LEGACY_TOOL = ROOT / "tools/helpers/bin/via-mac-egress"


class FakeForward:
    """A listener on 127.0.0.1 that answers each SOCKS5 greeting (or something else) and closes."""

    def __init__(self, answer: bytes = bytes([5, 0])) -> None:
        self.server = socket.socket()
        self.server.bind(("127.0.0.1", 0))
        self.server.listen()
        self.port = self.server.getsockname()[1]
        self.answer = answer
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self) -> None:
        while True:
            try:
                conn, _ = self.server.accept()
            except OSError:
                return
            with conn:
                if conn.recv(3) == bytes([5, 1, 0]):
                    conn.sendall(self.answer)

    def close(self) -> None:
        self.server.close()


def closed_port(test: unittest.TestCase) -> int:
    """A port on 127.0.0.1 where nothing listens, held for the test: a bound socket that never listens refuses
    every connection, and no other process can bind the port meanwhile (a port freed and reused races)."""
    holder = socket.socket()
    test.addCleanup(holder.close)
    holder.bind(("127.0.0.1", 0))
    return holder.getsockname()[1]


class ViaEgressTests(unittest.TestCase):
    def setUp(self) -> None:
        # Keep the base failure an assertion: the renamed public executable is the behavior under test.
        self.assertTrue(TOOL.is_file(), f"missing renamed executable: {TOOL}")

    def run_tool(self, *args: str, tool: Path = TOOL, input: str | None = None,
                 **env: str) -> subprocess.CompletedProcess[str]:
        base = {key: value for key, value in os.environ.items()
                if key.lower() not in ("https_proxy", "all_proxy")
                and not key.startswith(("VIA_EGRESS_", "VIA_MAC_EGRESS_"))}
        return subprocess.run([sys.executable, str(tool), *args], env={**base, **env}, input=input,
                              capture_output=True, text=True, timeout=30)

    def test_up_sets_the_proxy_for_that_command_only(self) -> None:
        forward = FakeForward()
        self.addCleanup(forward.close)
        result = self.run_tool("sh", "-c", 'printf "%s|%s|%s|%s|%s\\n" "$HTTPS_PROXY" "$https_proxy" "$ALL_PROXY" '
                               '"$all_proxy" "${HTTP_PROXY:-none}"', VIA_EGRESS_PORT=str(forward.port))
        self.assertEqual(result.returncode, 0, result.stderr)
        proxy = f"socks5h://127.0.0.1:{forward.port}"
        self.assertEqual(result.stdout, f"{proxy}|{proxy}|{proxy}|{proxy}|none\n")
        self.assertEqual(self.run_tool("sh", "-c", "exit 7", VIA_EGRESS_PORT=str(forward.port)).returncode, 7)
        check = self.run_tool("--check", VIA_EGRESS_PORT=str(forward.port), VIA_EGRESS_SERVICE="egress-x")
        self.assertEqual(check.returncode, 0, check.stderr)
        self.assertEqual(check.stdout, f"via-egress: forward up on 127.0.0.1:{forward.port} "
                                       "(mux-service egress-x on the egress machine)\n")
        missing = self.run_tool("no-such-command-xyz", VIA_EGRESS_PORT=str(forward.port))
        self.assertEqual(missing.returncode, 127)
        self.assertIn("cannot run no-such-command-xyz", missing.stderr)

    def test_legacy_shim_and_variables_remain_compatible_but_new_values_win(self) -> None:
        forward = FakeForward()
        self.addCleanup(forward.close)
        legacy_port = closed_port(self)
        # New values take precedence even when the release-compatibility values disagree.
        preferred = self.run_tool("--check", VIA_EGRESS_PORT=str(forward.port), VIA_MAC_EGRESS_PORT=str(legacy_port),
                                  VIA_EGRESS_SERVICE="egress-new", VIA_MAC_EGRESS_SERVICE="egress-old")
        self.assertEqual(preferred.returncode, 0, preferred.stderr)
        self.assertIn(f"127.0.0.1:{forward.port}", preferred.stdout)
        self.assertIn("egress-new", preferred.stdout)
        self.assertNotIn("egress-old", preferred.stdout)
        # With only the former variables set, both are still read for one release.
        former = self.run_tool("--check", VIA_MAC_EGRESS_PORT=str(forward.port), VIA_MAC_EGRESS_SERVICE="egress-old")
        self.assertEqual(former.returncode, 0, former.stderr)
        self.assertIn(f"127.0.0.1:{forward.port}", former.stdout)
        self.assertIn("egress-old", former.stdout)
        # The retired command remains a forwarding entry point and accepts its former variables for one release.
        legacy = self.run_tool("sh", "-c", 'read -r value; printf "%s|%s|%s" "$value" "$1" "$HTTPS_PROXY"; exit 7',
                               "_", "arg1", tool=LEGACY_TOOL, input="payload\n",
                               VIA_MAC_EGRESS_PORT=str(forward.port))
        self.assertEqual(legacy.returncode, 7, legacy.stderr)
        self.assertEqual(legacy.stdout, f"payload|arg1|socks5h://127.0.0.1:{forward.port}")

    def test_legacy_shim_reports_a_missing_or_unreadable_target(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            stub = Path(tmp).resolve() / "via-mac-egress"  # the stub resolves its own path (/private/var on macOS)
            shutil.copyfile(LEGACY_TOOL, stub)
            missing = self.run_tool("--check", tool=stub)
            self.assertEqual(missing.returncode, 127, missing.stderr)
            self.assertIn(f"cannot run {stub.with_name('via-egress')}", missing.stderr)
            target = stub.with_name("via-egress")
            target.write_text("#!/usr/bin/env python3\n")
            target.chmod(0)
            unreadable = self.run_tool("--check", tool=stub)
            self.assertEqual(unreadable.returncode, 127, unreadable.stderr)
            self.assertIn(f"cannot run {target}", unreadable.stderr)

    def test_down_names_the_restart_on_the_egress_machine_and_runs_nothing(self) -> None:
        port = closed_port(self)
        marker = Path(os.environ.get("TMPDIR", "/tmp")) / f"via-egress-ran-{os.getpid()}"
        result = self.run_tool("touch", str(marker), VIA_EGRESS_PORT=str(port), VIA_EGRESS_SERVICE="egress-socks-box")
        self.assertEqual(result.returncode, 69)
        self.assertIn(f"forward on 127.0.0.1:{port} is down", result.stderr)
        self.assertIn("Ask the coordinator to bring it back on the egress machine: "
                      "`mux-service restart egress-socks-box` if `mux-service list` there still shows it", result.stderr)
        self.assertIn("else start the forward again as it was set up on the egress machine (a reverse SOCKS forward kept "
                      'by a mux-service there; its setup is machine-local, see docs/orchestration.md, "Borrowed '
                      'network egress")', result.stderr)
        self.assertNotIn("herdr-service", result.stderr)
        self.assertNotIn("Mac", result.stderr)
        self.assertFalse(marker.exists())
        # Without VIA_EGRESS_SERVICE the name is never guessed from this host's name.
        default = self.run_tool("--check", VIA_EGRESS_PORT=str(port))
        self.assertEqual(default.returncode, 69)
        self.assertIn("`mux-service restart <the service forwarding this port (mux-service list there)>`", default.stderr)

    def test_a_stopped_record_does_not_make_a_missing_forward_usable(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp) / "herdr-service"
            state.mkdir()
            port = closed_port(self)
            (state / "egress-x.json").write_text(json.dumps({"stopped_at": 1, "command": [
                "ssh", "-N", "-R", f"127.0.0.1:{port}", "box"]}))
            result = self.run_tool("--check", XDG_STATE_HOME=tmp, VIA_EGRESS_PORT=str(port), VIA_EGRESS_SERVICE="egress-x")
            self.assertEqual(result.returncode, 69, result)
            self.assertIn("`mux-service restart egress-x` if `mux-service list` there still shows it "
                          "(including stopped or gone)", result.stderr)

    def test_a_listener_that_is_not_socks5_is_down(self) -> None:
        forward = FakeForward(answer=b"HTTP/1.1 400\r\n")
        self.addCleanup(forward.close)
        result = self.run_tool("--check", VIA_EGRESS_PORT=str(forward.port))
        self.assertEqual(result.returncode, 69)
        self.assertIn("is not a SOCKS5 forward", result.stderr)

    def test_usage(self) -> None:
        self.assertEqual(self.run_tool().returncode, 2)
        help_text = self.run_tool("--help").stdout
        self.assertIn("via-egress <command>", help_text)
        self.assertIn("including stopped or\ngone", help_text)
        self.assertNotIn("Mac", help_text)
        self.assertNotEqual(self.run_tool("--check", VIA_EGRESS_PORT="nope").returncode, 0)


if __name__ == "__main__":
    unittest.main()
