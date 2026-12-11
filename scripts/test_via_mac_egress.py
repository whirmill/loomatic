#!/usr/bin/env python3
"""via-mac-egress checks the reverse SOCKS forward, then sets the proxy for one command only; a local fake forward."""
from __future__ import annotations

import json
import os
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / "herdr/bin/via-mac-egress"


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


class ViaMacEgressTests(unittest.TestCase):
    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        base = {key: value for key, value in os.environ.items()
                if key.lower() not in ("https_proxy", "all_proxy") and not key.startswith("VIA_MAC_EGRESS_")}
        return subprocess.run([sys.executable, str(TOOL), *args], env={**base, **env}, capture_output=True,
                              text=True, timeout=30)

    def test_up_sets_the_proxy_for_that_command_only(self) -> None:
        forward = FakeForward()
        self.addCleanup(forward.close)
        result = self.run_tool("sh", "-c", 'printf "%s|%s|%s|%s|%s\\n" "$HTTPS_PROXY" "$https_proxy" "$ALL_PROXY" '
                               '"$all_proxy" "${HTTP_PROXY:-none}"', VIA_MAC_EGRESS_PORT=str(forward.port))
        self.assertEqual(result.returncode, 0, result.stderr)
        proxy = f"socks5h://127.0.0.1:{forward.port}"
        self.assertEqual(result.stdout, f"{proxy}|{proxy}|{proxy}|{proxy}|none\n")
        self.assertEqual(self.run_tool("sh", "-c", "exit 7", VIA_MAC_EGRESS_PORT=str(forward.port)).returncode, 7)
        check = self.run_tool("--check", VIA_MAC_EGRESS_PORT=str(forward.port), VIA_MAC_EGRESS_SERVICE="egress-x")
        self.assertEqual(check.returncode, 0, check.stderr)
        self.assertEqual(check.stdout, f"via-mac-egress: forward up on 127.0.0.1:{forward.port} "
                                       "(mux-service egress-x on the Mac)\n")
        missing = self.run_tool("no-such-command-xyz", VIA_MAC_EGRESS_PORT=str(forward.port))
        self.assertEqual(missing.returncode, 127)
        self.assertIn("cannot run no-such-command-xyz", missing.stderr)

    def test_down_names_the_restart_on_the_coordinators_machine_and_runs_nothing(self) -> None:
        port = closed_port(self)
        marker = Path(os.environ.get("TMPDIR", "/tmp")) / f"via-mac-egress-ran-{os.getpid()}"
        result = self.run_tool("touch", str(marker), VIA_MAC_EGRESS_PORT=str(port),
                               VIA_MAC_EGRESS_SERVICE="egress-socks-box")
        self.assertEqual(result.returncode, 69)
        self.assertIn(f"forward on 127.0.0.1:{port} is down", result.stderr)
        self.assertIn("Ask the coordinator to bring it back on its machine (the Mac): "
                      "`mux-service restart egress-socks-box` if `mux-service list` there still shows it", result.stderr)
        self.assertIn("else start the forward again as it was set up on that machine (a reverse SOCKS forward kept "
                      'by a mux-service there; its setup is machine-local, see docs/orchestration.md, "Borrowed '
                      'network egress")', result.stderr)
        self.assertNotIn("herdr-service", result.stderr)
        # The section it names exists.
        self.assertIn("\n### Borrowed network egress\n", (ROOT / "docs/orchestration.md").read_text())
        self.assertFalse(marker.exists())
        # Without VIA_MAC_EGRESS_SERVICE the name is never guessed from this host's name.
        default = self.run_tool("--check", VIA_MAC_EGRESS_PORT=str(port))
        self.assertEqual(default.returncode, 69)
        self.assertIn("`mux-service restart <the service forwarding this port (mux-service list there)>`", default.stderr)

    def test_a_stopped_record_does_not_make_a_missing_forward_usable(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp) / "herdr-service"
            state.mkdir()
            port = closed_port(self)
            (state / "egress-x.json").write_text(json.dumps({"stopped_at": 1, "command": [
                "ssh", "-N", "-R", f"127.0.0.1:{port}", "box"]}))
            result = self.run_tool("--check", XDG_STATE_HOME=tmp, VIA_MAC_EGRESS_PORT=str(port), VIA_MAC_EGRESS_SERVICE="egress-x")
            self.assertEqual(result.returncode, 69, result)
            self.assertIn("`mux-service restart egress-x` if `mux-service list` there still shows it "
                          "(including stopped or gone)", result.stderr)

    def test_a_listener_that_is_not_socks5_is_down(self) -> None:
        forward = FakeForward(answer=b"HTTP/1.1 400\r\n")
        self.addCleanup(forward.close)
        result = self.run_tool("--check", VIA_MAC_EGRESS_PORT=str(forward.port))
        self.assertEqual(result.returncode, 69)
        self.assertIn("is not a SOCKS5 forward", result.stderr)

    def test_usage(self) -> None:
        self.assertEqual(self.run_tool().returncode, 2)
        help_text = self.run_tool("--help").stdout
        self.assertIn("via-mac-egress <command>", help_text)
        self.assertIn("including stopped or\ngone", help_text)
        self.assertNotEqual(self.run_tool("--check", VIA_MAC_EGRESS_PORT="nope").returncode, 0)


if __name__ == "__main__":
    unittest.main()
