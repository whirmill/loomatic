#!/usr/bin/env python3
"""The neutral machine list (forge/machine_list.py): Rex hosts first, Herdr machines as the fallback, one per
SSH target, and its three users (forge-task finish is covered in test_forge_task.py); fake rex, herdr and ssh."""
from __future__ import annotations

import importlib
import json
import os
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True  # no __pycache__ in the skill or scripts
sys.path.insert(0, str(ROOT / "skills/forge-pr-workflow/scripts"))
sys.path.insert(0, str(ROOT / "scripts"))
machine_list = importlib.import_module("forge.machine_list")
check_machines = importlib.import_module("check_machines")
check_all = importlib.import_module("check_all")

# Each fake logs its argv, then answers from $FAKE_DIR/<name>.out (exit code in <name>.code, a delay in <name>.sleep).
FAKE = """#!/bin/sh
name=$(basename "$0")
printf '%s\\n' "$name $*" >> "$FAKE_DIR/calls.log"
[ -f "$FAKE_DIR/$name.sleep" ] && sleep "$(cat "$FAKE_DIR/$name.sleep")"
[ -f "$FAKE_DIR/$name.out" ] && cat "$FAKE_DIR/$name.out"
[ -f "$FAKE_DIR/$name.err" ] && cat "$FAKE_DIR/$name.err" >&2
exit "$(cat "$FAKE_DIR/$name.code" 2>/dev/null || echo 0)"
"""
# ssh -G TARGET: what ~/.ssh/config would resolve; `box` is an alias of me@box.tail1234.ts.net.
FAKE_SSH = """#!/bin/sh
printf '%s\\n' "ssh $*" >> "$FAKE_DIR/calls.log"
[ "$1" = -G ] || exit 255
case "$2" in
  box) printf 'user me\\nhostname box.tail1234.ts.net\\nport 22\\nidentityagent none\\n' ;;
  *@*) printf 'user %s\\nhostname %s\\nport 22\\nidentityagent none\\n' "${2%@*}" "${2#*@}" ;;
  *) printf 'user other\\nhostname %s\\nport 22\\nidentityagent none\\n' "$2" ;;
esac
"""
HOME_ENTRY = {"label": "", "endpoint": "unix:///tmp/rex.sock", "this_machine": True}


class Fakes(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.bin = self.base / "bin"
        self.bin.mkdir()
        (self.base / "ssh").mkdir()
        self.write_fake("ssh", FAKE_SSH)
        # This machine's backend decides the precedence (machine_list.local_backend): never the caller's pane. These
        # fixtures pin herdr (the list's former order, Herdr machines unadorned); the precedence tests change it.
        env = {"PATH": system_path(self.bin), "FAKE_DIR": str(self.base), "HOME": str(self.base / "home"),
               "XDG_STATE_HOME": str(self.base / "state"), "MUX_BACKEND": "herdr"}
        patcher = mock.patch.dict(os.environ, env)
        patcher.start()
        self.addCleanup(patcher.stop)
        for name in ("REX_BLOCK", "HERDR_ENV", "XDG_CONFIG_HOME"):
            os.environ.pop(name, None)
        self.addCleanup(self.tmp.cleanup)

    def write_fake(self, name: str, body: str = FAKE) -> None:
        (self.bin / name).write_text(body)
        (self.bin / name).chmod(0o755)

    def herdr(self, rows: object, code: int = 0) -> None:
        self.write_fake("herdr")
        (self.base / "herdr.out").write_text(json.dumps(rows))
        (self.base / "herdr.code").write_text(str(code))

    def rex(self, hosts: object, code: int = 0, *, flat: bool = False) -> None:
        """`rex hosts --json` in Rex 1.0.1's shape: each host nested under "host" (flat: the bare rows)."""
        self.write_fake("rex")
        if isinstance(hosts, list) and not flat:
            hosts = [{"host": row, "from": "home", "held": False} if isinstance(row, dict) else row for row in hosts]
        (self.base / "rex.out").write_text(json.dumps({"home": HOME_ENTRY, "hash": "h", "hosts": hosts}))
        (self.base / "rex.code").write_text(str(code))

    def calls(self) -> list[str]:
        log = self.base / "calls.log"
        return log.read_text().splitlines() if log.exists() else []

    def summary(self, listing: machine_list.MachineList) -> list[tuple]:
        return [(m.name, m.source, m.target, m.enabled, m.herdr_id, m.skipped) for m in listing.machines]


class MachineListTests(Fakes):
    def test_herdr_only_is_todays_list_and_a_missing_rex_is_silent(self) -> None:
        self.herdr([{"id": "m1", "label": "box2", "target": "me@box2", "enabled": True},
                    {"id": "m2", "target": "me@m2", "enabled": False}, {"id": "m3", "label": "no-target"}])
        listing = machine_list.saved_machines()
        self.assertEqual(self.summary(listing), [("box2", "herdr", "me@box2", True, "m1", None),
                                                 ("m2", "herdr", "me@m2", False, "m2", None)])
        self.assertEqual((listing.errors, listing.missing), ({}, {"rex"}))
        self.assertEqual((listing.kinds(), listing.listings()), ("Herdr machine", "herdr machine list"))
        self.assertFalse(any(call.startswith("ssh") for call in self.calls()))  # no dedupe needed, no ssh -G

    def test_rex_only_never_autostarts_and_skips_a_host_without_ssh(self) -> None:
        self.rex([{"label": "box3", "endpoints": ["box3.tail1234.ts.net", "ssh://me@box3"]},
                  {"label": "port", "endpoints": ["ssh://me@port.example:2222"]},
                  {"label": "tailnet", "endpoints": ["tailnet.tail1234.ts.net", "unix:///tmp/rex.sock"]},
                  {"label": "bare", "endpoints": None},
                  {"label": "evil", "endpoints": ["ssh://-oProxyCommand=x"]},
                  {"label": "self", "this_machine": True, "endpoints": ["ssh://me@self"]}])
        listing = machine_list.saved_machines()
        self.assertEqual(self.calls()[0], "rex hosts --json --autostart=false --timeout=10s")
        self.assertEqual(listing.missing, {"herdr"})
        names = {m.label: m for m in listing.machines}
        self.assertEqual(list(names), ["box3", "port", "tailnet", "bare", "evil"])  # never the home or itself
        self.assertEqual(names["box3"].target, "me@box3")
        self.assertEqual(names["box3"].name, "box3 (Rex host)")
        self.assertEqual(names["port"].target, "ssh://me@port.example:2222")
        self.assertIsNone(names["tailnet"].target)
        self.assertEqual(names["tailnet"].skipped, "no ssh:// endpoint to drive it over SSH (endpoints: "
                                                   "tailnet.tail1234.ts.net, unix:///tmp/rex.sock)")
        self.assertIn("endpoints: none", names["bare"].skipped)
        self.assertIsNone(names["evil"].target)  # an option-like target never reaches ssh
        self.assertEqual(machine_list.saved_machines().kinds(), "Rex host")

    def test_rex_1_0_1_nested_rows_and_flat_rows_both_list(self) -> None:
        # The real `rex hosts --json` of Rex 1.0.1 (a reader of flat rows only listed no real host).
        self.write_fake("rex")
        (self.base / "rex.out").write_text(json.dumps({
            "home": {**HOME_ENTRY, "reached": True},
            "hosts": [{"host": {"id": "host:01a2", "label": "box2", "endpoints": ["ssh://me@192.0.2.10"],
                                "added_from": "mac", "updated_at": "2026-12-05T02:29:29Z"},
                       "from": "home", "held": False}],
            "warnings": []}))
        (self.base / "rex.code").write_text("0")
        self.assertEqual(self.summary(machine_list.saved_machines()),
                         [("box2 (Rex host)", "rex", "me@192.0.2.10", True, None, None)])
        self.rex([{"label": "flat", "endpoints": ["ssh://me@flat"]},
                  {"label": "self", "this_machine": True, "endpoints": ["ssh://me@self"]}], flat=True)
        self.assertEqual(self.summary(machine_list.saved_machines()),
                         [("flat (Rex host)", "rex", "me@flat", True, None, None)])

    def both(self) -> None:
        self.herdr([{"id": "h-box", "label": "box", "target": "box", "enabled": True},
                    {"id": "h-other", "label": "other", "target": "me@other", "enabled": True}])
        self.rex([{"label": "Box", "endpoints": ["ssh://me@box.tail1234.ts.net"]},
                  {"label": "solo", "endpoints": ["ssh://me@solo"]},
                  {"label": "box-tailnet", "endpoints": ["box.tail1234.ts.net"]}])

    def test_both_dedupe_by_resolved_ssh_target_and_this_machines_backend_comes_first(self) -> None:
        self.both()
        tailnet = "no ssh:// endpoint to drive it over SSH (endpoints: box.tail1234.ts.net)"
        os.environ["MUX_BACKEND"] = "rex"
        listing = machine_list.saved_machines()
        self.assertEqual(self.summary(listing), [
            ("Box", "rex", "me@box.tail1234.ts.net", True, "h-box", None),  # Herdr's alias of it
            ("solo", "rex", "me@solo", True, None, None),
            ("box-tailnet", "rex", None, True, None, tailnet),
            ("other (Herdr machine)", "herdr", "me@other", True, "h-other", None)])
        self.assertEqual(listing.machines[0].also, "herdr")
        self.assertTrue(listing.machines[0].matches("h-box"))
        self.assertEqual((listing.kinds(), listing.listings()),
                         ("Rex host or Herdr machine", "rex hosts, herdr machine list"))
        # The same lists with Herdr chosen: the mirror image, the Herdr machine wins the shared target.
        os.environ["MUX_BACKEND"] = "herdr"
        listing = machine_list.saved_machines()
        self.assertEqual(self.summary(listing), [
            ("box", "herdr", "box", True, "h-box", None),
            ("other", "herdr", "me@other", True, "h-other", None),
            ("solo (Rex host)", "rex", "me@solo", True, None, None),
            ("box-tailnet (Rex host)", "rex", None, True, None, tailnet)])
        self.assertEqual(listing.machines[0].also, "rex")
        self.assertEqual((listing.kinds(), listing.listings()),
                         ("Herdr machine or Rex host", "herdr machine list, rex hosts"))

    def test_local_backend_follows_mux_backend_selection(self) -> None:
        home = self.base / "home"
        config = home / ".config/mux/config.toml"
        env = {"HOME": str(home)}
        self.assertEqual(machine_list.local_backend(env), (None, None))  # no choice: there is no built-in backend
        config.parent.mkdir(parents=True)
        config.write_text('backend = "herdr"\n')
        self.assertEqual(machine_list.local_backend(env), ("herdr", str(config)))
        self.assertEqual(machine_list.local_backend({**env, "REX_BLOCK": "block:1"}), ("rex", "a Rex terminal"))
        self.assertEqual(machine_list.local_backend({**env, "REX_BLOCK": "b", "HERDR_ENV": "1"}),
                         ("herdr", "a Herdr pane"))
        self.assertEqual(machine_list.local_backend({**env, "HERDR_ENV": "1", "MUX_BACKEND": "rex"}),
                         ("rex", "MUX_BACKEND"))
        xdg = self.base / "xdg"
        (xdg / "mux").mkdir(parents=True)
        (xdg / "mux/config.toml").write_text('backend = "rex"\n')
        self.assertEqual(machine_list.local_backend({**env, "XDG_CONFIG_HOME": str(xdg)}),
                         ("rex", str(xdg / "mux/config.toml")))
        # Never raises: an invalid value or file is no choice (`mux backend` is where it is reported).
        for text in ('backend = "tmux"\n', "backend = \n"):
            config.write_text(text)
            self.assertEqual(machine_list.local_backend(env), (None, None))
        self.assertEqual(machine_list.local_backend({**env, "MUX_BACKEND": "tmux"}), (None, None))
        # The list follows it: this machine's config, with no MUX_BACKEND or pane.
        config.write_text('backend = "herdr"\n')
        del os.environ["MUX_BACKEND"]
        self.both()
        self.assertEqual(machine_list.saved_machines().machines[0].name, "box")
        # No choice: no source is this machine's, so every entry names its source; the shared target is kept once,
        # in the fixed BACKENDS order, and records the other source (the machine report judges it by both).
        config.unlink()
        listing = machine_list.saved_machines()
        self.assertIsNone(listing.local)
        self.assertEqual([machine.name for machine in listing.machines],
                         ["Box (Rex host)", "solo (Rex host)", "box-tailnet (Rex host)", "other (Herdr machine)"])
        self.assertEqual((listing.machines[0].also, listing.machines[0].herdr_id), ("herdr", "h-box"))

    def test_disabled_entries_stay_listed_as_disabled(self) -> None:
        self.herdr([{"id": "off", "label": "off", "target": "me@off", "enabled": False}])
        self.rex([{"label": "paused", "endpoints": ["ssh://me@paused"], "enabled": False},
                  {"label": "gone", "endpoints": ["ssh://me@gone"], "disabled": True}])
        listing = machine_list.saved_machines()
        self.assertEqual([(m.label, m.enabled) for m in listing.machines],
                         [("off", False), ("paused", False), ("gone", False)])

    def test_a_failing_or_hung_cli_is_an_error_for_its_source_only(self) -> None:
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        self.rex([], code=1)
        (self.base / "rex.err").write_text("rex: cannot reach the server\n")
        listing = machine_list.saved_machines()
        self.assertEqual(listing.errors, {"rex": "rex hosts failed: rex: cannot reach the server"})
        self.assertEqual([m.label for m in listing.machines], ["m1"])
        (self.base / "rex.code").write_text("127")  # the managed shim without Rex.app: no Rex at all
        listing = machine_list.saved_machines()
        self.assertEqual((listing.errors, listing.missing), ({}, {"rex"}))
        (self.base / "rex.code").write_text("0")
        (self.base / "rex.out").write_text("not json")
        self.assertEqual(machine_list.saved_machines().errors, {"rex": "rex hosts failed: its output is not JSON"})
        (self.base / "rex.out").write_text(json.dumps({"hosts": "nope"}))
        self.assertEqual(machine_list.saved_machines().errors, {"rex": "rex hosts failed: unexpected JSON"})
        (self.base / "herdr.sleep").write_text("5")
        with mock.patch.object(machine_list, "LIST_TIMEOUT_S", 0.5):
            started = time.monotonic()
            listing = machine_list.saved_machines()
        self.assertLess(time.monotonic() - started, 4)
        self.assertEqual(listing.errors["herdr"],
                         "cannot list the saved Herdr machines: herdr machine list timed out after 0.5 s")
        self.assertEqual(listing.machines, [])

    def test_no_cli_at_all_lists_nothing(self) -> None:
        listing = machine_list.saved_machines()
        self.assertEqual((listing.machines, listing.errors, listing.missing), ([], {}, {"rex", "herdr"}))
        self.assertEqual(listing.kinds(), "Herdr machine or Rex host")  # both named, this machine's first


class UsersTests(Fakes):
    """check_all.py --machine and the machine report on the same list."""

    def test_check_all_saved_targets(self) -> None:
        self.herdr([{"id": "m1", "label": "box2", "target": "me@box2", "enabled": True},
                    {"id": "m2", "label": "off", "target": "me@off", "enabled": False}])
        targets, warnings = check_all.saved_targets(["all"])
        self.assertEqual((targets, warnings), ([("box2", "me@box2")], []))
        self.assertEqual(check_all.saved_targets(["off", "m1"]), ([("off", "me@off"), ("box2", "me@box2")], []))
        # Herdr only: the same wording as before Rex hosts.
        self.assertEqual(check_all.saved_targets(["nowhere"])[1],
                         ["WARNING machine nowhere: not a saved Herdr machine (herdr machine list)"])
        self.rex([{"label": "box3", "endpoints": ["ssh://me@box3"]},
                  {"label": "tailnet", "endpoints": ["tailnet.tail1234.ts.net"]}])
        targets, warnings = check_all.saved_targets(["all"])
        self.assertEqual(targets, [("box2", "me@box2"), ("box3 (Rex host)", "me@box3")])
        self.assertEqual(warnings, ["WARNING machine tailnet (Rex host): skipped (no ssh:// endpoint to drive it "
                                    "over SSH (endpoints: tailnet.tail1234.ts.net))"])
        self.assertEqual(check_all.saved_targets(["nowhere"])[1], [
            "WARNING machine nowhere: not a saved Herdr machine or Rex host (herdr machine list, rex hosts)"])
        (self.base / "herdr.code").write_text("1")
        targets, warnings = check_all.saved_targets(["box3"])
        self.assertEqual(targets, [("box3 (Rex host)", "me@box3")])
        self.assertEqual(warnings, ["WARNING --machine: herdr machine list failed: exit 1"])

    def test_machine_report_probes_a_rex_host_without_herdr_status(self) -> None:
        self.herdr([{"id": "m1", "label": "box2", "target": "me@box2", "enabled": True},
                    {"id": "m2", "label": "down", "target": "me@down", "enabled": True},
                    {"id": "m3", "label": "box3-herdr", "target": "me@box3", "enabled": True}])
        self.rex([{"label": "box3", "endpoints": ["ssh://me@box3"]},
                  {"label": "tailnet", "endpoints": ["tailnet.tail1234.ts.net"]},
                  {"label": "paused", "endpoints": ["ssh://me@paused"], "enabled": False}])
        # `herdr machine status --json`: this fake answers the list for any herdr call, so give status rows instead.
        # box3's Herdr server is stopped: with Rex chosen here, a Rex host is still probed (Rex lanes need its Rex
        # server only) and Herdr's state is a note.
        status = [{"id": "m1", "status": "reachable"}, {"id": "m2", "status": "unreachable", "error": "timeout"},
                  {"id": "m3", "status": "offline"}]
        os.environ["MUX_BACKEND"] = "rex"
        with mock.patch.object(check_machines, "herdr_states", return_value=({r["id"]: r for r in status}, None)):
            machines, lines = check_machines.saved_machines()
        self.assertEqual([(m.label, m.target, m.herdr, m.rex_host, m.herdr_state, m.rex_note) for m in machines],
                         [("box3", "me@box3", False, True, "offline", False),
                          ("box2 (Herdr machine)", "me@box2", True, False, None, False)])
        self.assertEqual(lines, ["machine tailnet: skipped (no ssh:// endpoint to drive it over SSH "
                                 "(endpoints: tailnet.tail1234.ts.net))",
                                 "machine paused: disabled",
                                 "WARNING machine down (Herdr machine): unreachable (timeout); lanes cannot run there"])
        # The mirror with Herdr chosen here: box3 is Herdr's (box3-herdr); its Herdr being down is the warning, yet
        # it is still probed since Rex saved it too, its Rex checks being notes.
        os.environ["MUX_BACKEND"] = "herdr"
        with mock.patch.object(check_machines, "herdr_states", return_value=({r["id"]: r for r in status}, None)):
            machines, lines = check_machines.saved_machines()
        self.assertEqual([(m.label, m.target, m.herdr, m.rex_host, m.herdr_state, m.rex_note) for m in machines],
                         [("box2", "me@box2", True, False, None, False),
                          ("box3-herdr", "me@box3", False, False, None, True)])
        self.assertIn("WARNING machine box3-herdr: offline; Herdr lanes cannot run there (Rex saved it too: probed, "
                      "its Rex checks are notes)", lines)
        self.assertIn("WARNING machine down: unreachable (timeout); lanes cannot run there", lines)
        # Rex hosts only: no herdr machine status call at all.
        (self.bin / "herdr").unlink()
        with mock.patch.object(check_machines, "herdr_states", side_effect=AssertionError("called")):
            machines, _ = check_machines.saved_machines()
        self.assertEqual([m.label for m in machines], ["box3 (Rex host)"])


if __name__ == "__main__":
    unittest.main()
