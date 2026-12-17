#!/usr/bin/env python3
"""`mux hosts [--json]`, the machine registry (mux_dispatch/hosts.py over the providers' list_hosts):
its schema, each backend's lister, a missing or failing CLI, no backend chosen; through the launcher, against fake
rex and herdr. Its consumer, forge-task finish's machine list, is tested in tools/forge/tests/test_machine_list.py."""
from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

import mux_herdr.provider
import mux_rex.client
import mux_rex.provider
import mux_shared
from fake_mux_fixtures import mux_launchers
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[4]
DOC = ROOT / "docs/mux.md"
# Each fake logs its argv, then answers from $FAKE_DIR/<name>.out (exit code in <name>.code, a delay in <name>.sleep).
FAKE = """#!/bin/sh
name=$(basename "$0")
printf '%s\\n' "$name $*" >> "$FAKE_DIR/calls.log"
[ -f "$FAKE_DIR/$name.sleep" ] && sleep "$(cat "$FAKE_DIR/$name.sleep")"
[ -f "$FAKE_DIR/$name.out" ] && cat "$FAKE_DIR/$name.out"
[ -f "$FAKE_DIR/$name.err" ] && cat "$FAKE_DIR/$name.err" >&2
exit "$(cat "$FAKE_DIR/$name.code" 2>/dev/null || echo 0)"
"""
HOME_ENTRY = {"label": "", "endpoint": "unix:///tmp/rex.sock", "this_machine": True}
TAILNET = "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.tail1234.ts.net, unix:///tmp/rex.sock)"


def host(backend: str, name: str, target: str | None, *, id: str | None = None, enabled: bool = True,
         unusable: str | None = None) -> dict:
    return {"backend": backend, "name": name, "id": id, "enabled": enabled, "ssh_target": target, "unusable": unusable}


class MuxHostsTest(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.bin = self.base / "bin"
        self.bin.mkdir()
        self.home = self.base / "home"
        self.home.mkdir()
        self.launchers = mux_launchers(self.base / "launchers")

    def write_fake(self, name: str) -> None:
        (self.bin / name).write_text(FAKE)
        (self.bin / name).chmod(0o755)

    def herdr(self, rows: object, code: int = 0) -> None:
        self.write_fake("herdr")
        (self.base / "herdr.out").write_text(rows if isinstance(rows, str) else json.dumps(rows))
        (self.base / "herdr.code").write_text(str(code))

    def rex(self, hosts: object, code: int = 0, *, flat: bool = False) -> None:
        """`rex hosts --json` in Rex 1.0.1's shape: each host nested under "host" (flat: the bare rows)."""
        self.write_fake("rex")
        if isinstance(hosts, list) and not flat:
            hosts = [{"host": row, "from": "home", "held": False} if isinstance(row, dict) else row for row in hosts]
        (self.base / "rex.out").write_text(json.dumps({"home": HOME_ENTRY, "hash": "h", "hosts": hosts}))
        (self.base / "rex.code").write_text(str(code))

    def run_hosts(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        # No REX_BLOCK, HERDR_ENV, MUX_BACKEND or config unless a case sets one: no backend chosen.
        base = {"PATH": system_path(self.bin), "HOME": str(self.home), "FAKE_DIR": str(self.base)}
        return subprocess.run([sys.executable, str(self.launchers / "mux"), "hosts", *args], env={**base, **env},
                              capture_output=True, text=True, check=False, timeout=60)

    def registry(self, *args: str, status: int = 0, **env: str) -> dict:
        done = self.run_hosts("--json", *args, **env)
        self.assertEqual(done.returncode, status, done.stderr)
        return json.loads(done.stdout)

    def calls(self) -> list[str]:
        log = self.base / "calls.log"
        return log.read_text().splitlines() if log.exists() else []

    def test_both_backends_listed_in_backends_order_and_never_merged(self) -> None:
        self.rex([{"id": "host:01a2", "label": "box3", "endpoints": ["box3.tail1234.ts.net", "ssh://me@box3"]},
                  {"label": "port", "endpoints": ["ssh://me@port.example:2222"]},
                  {"label": "tailnet", "endpoints": ["tailnet.tail1234.ts.net", "unix:///tmp/rex.sock"]},
                  {"label": "bare", "endpoints": None},
                  {"label": "evil", "endpoints": ["ssh://-oProxyCommand=x"]},
                  {"label": "self", "this_machine": True, "endpoints": ["ssh://me@self"]}])
        self.herdr([{"id": "m1", "label": "box2", "target": "me@box2", "enabled": True},
                    {"id": "m2", "target": "me@m2", "enabled": False}, {"id": "m3", "label": "no-target"},
                    {"target": "me@box3"}, {"id": "m4", "label": "opt", "target": "-oProxyCommand=x"}])
        document = self.registry(MUX_BACKEND="herdr")
        self.assertEqual(document["schema"], 1)
        self.assertEqual(document["backend"], "herdr")
        self.assertEqual(document["listings"], {
            "rex": {"command": "rex hosts", "status": "listed", "error": None},
            "herdr": {"command": "herdr machine list", "status": "listed", "error": None}})
        self.assertEqual(document["hosts"], [
            host("rex", "box3", "me@box3", id="host:01a2"),
            host("rex", "port", "ssh://me@port.example:2222"),
            host("rex", "tailnet", None, unusable=TAILNET),
            host("rex", "bare", None, unusable="no ssh:// endpoint to drive it over SSH (endpoints: none)"),
            host("rex", "evil", None, unusable="no ssh:// endpoint to drive it over SSH (endpoints: "
                                               "ssh://-oProxyCommand=x)"),  # an option-like target never reaches ssh
            host("herdr", "box2", "me@box2", id="m1"),
            host("herdr", "m2", "me@m2", id="m2", enabled=False),
            host("herdr", "me@box3", "me@box3"),  # the same machine as rex's box3: both kept, unmerged
            host("herdr", "opt", None, id="m4", unusable="its SSH target is not usable")])
        # Never starts a Rex server, never connects to a machine.
        self.assertEqual(sorted(self.calls()), ["herdr machine list --json",
                                                "rex hosts --json --autostart=false --timeout=10s"])

    def test_rex_1_0_1_nested_rows_flat_rows_and_disabled_hosts(self) -> None:
        self.rex([{"label": "flat", "endpoints": ["ssh://me@flat"]},
                  {"label": "paused", "endpoints": ["ssh://me@paused"], "enabled": False},
                  {"label": "gone", "endpoints": ["ssh://me@gone"], "disabled": True},
                  {"label": "self", "this_machine": True, "endpoints": ["ssh://me@self"]}], flat=True)
        self.assertEqual(self.registry(status=0, MUX_BACKEND="rex")["hosts"], [
            host("rex", "flat", "me@flat"), host("rex", "paused", "me@paused", enabled=False),
            host("rex", "gone", "me@gone", enabled=False)])

    def test_rex_from_the_app_bundle(self) -> None:
        # rex not on PATH: the one inside Rex.app under HOME (client.find_rex; moved from the retired mux-layout
        # suite's test_rex_from_the_app_bundle, #251).
        self.rex([{"label": "box", "endpoints": ["ssh://me@box"]}])
        bundled = self.home / mux_shared.REX_APP_BIN
        bundled.parent.mkdir(parents=True)
        (self.bin / "rex").rename(bundled)
        document = self.registry(MUX_BACKEND="rex")
        self.assertEqual(document["listings"]["rex"]["status"], "listed")
        self.assertEqual(document["hosts"], [host("rex", "box", "me@box")])

    def test_no_backend_chosen_still_lists_and_an_invalid_choice_is_none_with_a_warning(self) -> None:
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        self.rex([])
        document = self.registry()
        self.assertEqual((document["backend"], document["hosts"]), (None, [host("herdr", "m1", "me@m1", id="m1")]))
        self.assertEqual(self.registry(REX_BLOCK="block:1")["backend"], "rex")
        config = self.home / ".config/mux/config.toml"
        config.parent.mkdir(parents=True)
        config.write_text('backend = "herdr"\n')
        self.assertEqual(self.registry()["backend"], "herdr")
        for text in ('backend = "tmux"\n', "backend = \n"):
            config.write_text(text)
            done = self.run_hosts("--json")
            self.assertEqual((done.returncode, json.loads(done.stdout)["backend"]), (0, None), done.stderr)
            self.assertIn("mux hosts: no backend:", done.stderr)
        done = self.run_hosts("--json", MUX_BACKEND="tmux")
        self.assertEqual((done.returncode, len(json.loads(done.stdout)["hosts"])), (0, 1))
        self.assertIn("MUX_BACKEND='tmux' is not one of rex, herdr", done.stderr)

    def test_a_missing_cli_fails_clearly(self) -> None:
        # One backend's CLI missing: its listing says so, the other is listed, exit 0 unless it is the chosen one.
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        done = self.run_hosts("--json")
        self.assertEqual(done.returncode, 0, done.stderr)
        document = json.loads(done.stdout)
        self.assertEqual(document["listings"]["rex"],
                         {"command": "rex hosts", "status": "missing", "error": "rex not found (PATH, Rex.app)"})
        self.assertEqual(len(document["hosts"]), 1)
        self.assertIn("mux hosts: rex hosts: not installed: rex not found", done.stderr)
        done = self.run_hosts("--json", MUX_BACKEND="rex")
        self.assertEqual(done.returncode, 69)
        self.assertIn("rex hosts: not installed (this machine's backend)", done.stderr)
        self.assertEqual(len(json.loads(done.stdout)["hosts"]), 1)
        # The managed rex shim without Rex.app (exit 127) is no Rex at all.
        self.rex([], code=127)
        self.assertEqual(self.registry(status=0)["listings"]["rex"]["status"], "missing")
        # Neither installed: exit 69 naming both, the JSON still printed.
        for name in ("rex", "herdr"):
            (self.bin / name).unlink()
        done = self.run_hosts("--json")
        self.assertEqual(done.returncode, 69)
        self.assertEqual(json.loads(done.stdout)["listings"]["herdr"],
                         {"command": "herdr machine list", "status": "missing", "error": "herdr not found on PATH"})
        self.assertIn("neither rex nor herdr is installed", done.stderr)
        done = self.run_hosts()
        self.assertEqual((done.returncode, done.stdout), (69, "no saved Rex host or Herdr machine\n"))

    def test_a_failing_or_hung_cli_is_an_error_for_its_backend_only(self) -> None:
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        self.rex([], code=1)
        (self.base / "rex.err").write_text("rex: cannot reach the server\n")
        done = self.run_hosts("--json")
        self.assertEqual(done.returncode, 1)
        document = json.loads(done.stdout)
        self.assertEqual(document["listings"]["rex"], {"command": "rex hosts", "status": "failed",
                                                       "error": "rex hosts failed: rex: cannot reach the server"})
        self.assertEqual([row["name"] for row in document["hosts"]], ["m1"])
        self.assertIn("mux hosts: rex hosts: rex hosts failed: rex: cannot reach the server", done.stderr)
        (self.base / "rex.code").write_text("0")
        (self.base / "rex.out").write_text("not json")
        self.assertEqual(self.registry(status=1)["listings"]["rex"]["error"], "rex hosts failed: its output is not JSON")
        (self.base / "rex.out").write_text(json.dumps({"hosts": "nope"}))
        self.assertEqual(self.registry(status=1)["listings"]["rex"]["error"], "rex hosts failed: unexpected JSON")
        self.herdr({"not": "a list"})
        self.assertEqual(self.registry(status=1)["listings"]["herdr"]["error"], "herdr machine list failed: unexpected JSON")
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        (self.base / "herdr.sleep").write_text("5")
        started = time.monotonic()
        document = self.registry("--timeout", "0.5", status=1)
        self.assertLess(time.monotonic() - started, 4)
        self.assertEqual(document["listings"]["herdr"]["error"],
                         "cannot list the saved Herdr machines: herdr machine list timed out after 0.5 s")
        self.assertEqual(document["hosts"], [])
        self.assertEqual(self.run_hosts("--timeout", "0").returncode, 2)

    def test_a_literal_json_null_is_unexpected_json_and_empty_output_no_rows(self) -> None:
        # As forge's own listing did before mux hosts: an empty output is no rows, a JSON null is not a host list.
        self.write_fake("rex")
        (self.base / "rex.out").write_text("null")
        self.herdr("null")
        document = self.registry(status=1)
        self.assertEqual({name: listing["error"] for name, listing in document["listings"].items()},
                         {"rex": "rex hosts failed: unexpected JSON",
                          "herdr": "herdr machine list failed: unexpected JSON"})
        (self.base / "rex.out").write_text("")
        self.herdr("")
        document = self.registry(status=0)
        self.assertEqual(({listing["status"] for listing in document["listings"].values()}, document["hosts"]),
                         ({"listed"}, []))

    def test_hostile_cli_output_is_a_failed_listing_never_a_crash(self) -> None:
        # Not UTF-8, nested past the JSON parser's depth, a failure whose stderr is not UTF-8: each is that backend's
        # failed listing, and mux still prints its document.
        self.write_fake("rex")
        (self.base / "rex.out").write_text("[" * 100_000)
        self.write_fake("herdr")
        (self.base / "herdr.out").write_bytes(b"\x80\x81 not utf-8")
        document = self.registry(status=1)
        self.assertEqual({name: listing["error"] for name, listing in document["listings"].items()},
                         {"rex": "rex hosts failed: its output is not JSON",
                          "herdr": "herdr machine list failed: its output is not JSON"})
        (self.base / "herdr.err").write_bytes(b"boom \xff\n")
        (self.base / "herdr.code").write_text("1")
        self.assertEqual(self.registry(status=1)["listings"]["herdr"]["error"], "herdr machine list failed: boom \ufffd")

    def test_a_flooding_cli_is_cut_at_the_output_cap(self) -> None:
        # A CLI that never stops printing is killed once past MAX_LISTING_BYTES, long before the timeout.
        (self.bin / "herdr").write_text("#!/bin/sh\nexec yes '[1]'\n")
        (self.bin / "herdr").chmod(0o755)
        started = time.monotonic()
        document = self.registry("--timeout", "20", status=1)
        self.assertLess(time.monotonic() - started, 15)
        self.assertEqual(document["listings"]["herdr"]["error"],
                         f"herdr machine list failed: its output is over {mux_shared.MAX_LISTING_BYTES} bytes")

    def test_the_timeout_is_a_finite_bounded_number_of_seconds(self) -> None:
        self.herdr([])
        for value in ("inf", "+inf", "nan", "-1", "0", "1e9"):
            done = self.run_hosts("--json", "--timeout", value)
            self.assertEqual(done.returncode, 2, (value, done.stderr))
            self.assertIn("not a positive number of seconds", done.stderr)
        self.assertEqual(self.run_hosts("--json", "--timeout", "86400").returncode, 0)

    def test_herdr_without_a_path_is_looked_up_on_the_default_path(self) -> None:
        # As rex's lookup (client.find_rex): an environment without PATH searches os.defpath, never the current dir.
        (self.bin / "herdr").write_text('#!/bin/sh\necho \'[{"id": "m1", "target": "me@m1"}]\'\n')
        (self.bin / "herdr").chmod(0o755)
        with mock.patch.object(os, "defpath", str(self.bin)):
            listing = mux_herdr.provider.HerdrProvider("mux-hosts").list_hosts(10, {"HOME": str(self.home)})
        self.assertEqual((listing.status, [host.ssh_target for host in listing.hosts]), ("listed", ["me@m1"]))

    def test_the_herdr_listing_reads_path_never_herdr_bin_path(self) -> None:
        # As Rex's listing reads no variable: HERDR_BIN_PATH (a Herdr pane's own herdr) is not the registry's CLI.
        (self.bin / "herdr").write_text('#!/bin/sh\necho \'[{"id": "m1", "target": "me@m1"}]\'\n')
        (self.bin / "herdr").chmod(0o755)
        other = self.base / "pane-herdr"
        other.write_text('#!/bin/sh\necho \'[{"id": "m2", "target": "me@m2"}]\'\n')
        other.chmod(0o755)
        listing = mux_herdr.provider.HerdrProvider("mux-hosts").list_hosts(
            10, {"PATH": str(self.bin), "HOME": str(self.home), "HERDR_BIN_PATH": str(other)})
        self.assertEqual((listing.status, [host.ssh_target for host in listing.hosts]), ("listed", ["me@m1"]))

    def test_a_target_with_a_nul_or_a_control_character_is_listed_unusable(self) -> None:
        # "\u0000" is valid inside a JSON string, and subprocess refuses an argv holding a NUL: never an ssh_target.
        self.rex([{"label": "nul", "endpoints": ["ssh://me@a\u0000b", "ssh://me@nul2"]},
                  {"label": "bell", "endpoints": ["ssh://me@a\u0007b"]}])
        self.herdr([{"id": "m1", "label": "nul", "target": "me@a\u0000b"}, {"id": "m2", "target": "me@a\u001bb"},
                    {"id": "m3", "target": "me@ok"}])
        hosts = self.registry()["hosts"]
        self.assertEqual([(row["backend"], row["name"], row["ssh_target"]) for row in hosts], [
            ("rex", "nul", "me@nul2"), ("rex", "bell", None), ("herdr", "nul", None), ("herdr", "m2", None),
            ("herdr", "m3", "me@ok")])
        self.assertEqual(mux_herdr.provider.usable_target("me@a\x00b"), None)
        self.assertEqual(mux_rex.client.ssh_target("ssh://me@a\x00b"), None)
        # urlsplit silently drops a tab, a CR or a LF (and strips C0 characters at the ends): rejected before it.
        for endpoint in ("ssh://me@a\nb", "ssh://me@a\rb", "ssh://me@a\tb", "ssh://me@ab\n", "ssh://me@a b",
                         "ssh://me@ab/\x7f"):
            self.assertEqual(mux_rex.client.ssh_target(endpoint), None, repr(endpoint))
        for target in ("me@a\nb", "me@a\rb", "me@a\tb", "me@a b"):
            self.assertEqual(mux_herdr.provider.usable_target(target), None, repr(target))
        self.assertEqual(mux_rex.client.ssh_target("ssh://me@ab"), "me@ab")

    def test_a_listing_command_subprocess_refuses_is_a_failed_listing(self) -> None:
        # A NUL in its environment (a direct caller's env, never os.environ): the listing fails, nothing raises.
        self.write_fake("rex")
        listing = mux_rex.provider.RexProvider("mux-hosts").list_hosts(
            10, {"PATH": str(self.bin), "HOME": str(self.home), "BAD": "a\x00b"})
        self.assertEqual(listing.status, "failed")
        self.assertIn("cannot list the saved Rex hosts", listing.error or "")

    def test_the_plain_listing(self) -> None:
        self.rex([{"label": "box3", "endpoints": ["ssh://me@box3"]},
                  {"label": "tailnet", "endpoints": ["tailnet.tail1234.ts.net", "unix:///tmp/rex.sock"]}])
        self.herdr([{"id": "m2", "label": "longer-name", "target": "me@m2", "enabled": False}])
        done = self.run_hosts()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout.splitlines(), [
            "rex    box3         me@box3",
            f"rex    tailnet      -  ({TAILNET})",
            "herdr  longer-name  me@m2  (disabled)"])

    def test_docs_describe_the_schema(self) -> None:
        """docs/mux.md's Machine registry section names every key `mux hosts --json` prints."""
        text = DOC.read_text()
        self.assertIn("\n## Machine registry\n", text)
        section = text[text.index("\n## Machine registry\n"):]
        section = section[:section.index("\n## ", 1)]
        self.rex([{"label": "box3", "endpoints": ["ssh://me@box3"]}])
        document = self.registry()
        keys = {*document, *document["listings"]["rex"], *document["hosts"][0]}
        documented = set(re.findall(r'"([a-z_]+)"', section))
        self.assertLessEqual(keys, documented)
        self.assertLessEqual({"listed", "missing", "failed"}, documented)


if __name__ == "__main__":
    unittest.main()
