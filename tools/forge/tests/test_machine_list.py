#!/usr/bin/env python3
"""The neutral machine list (forge/machine_list.py): Rex hosts and Herdr machines from the machine registry (`mux hosts
--json`, the repository's mux launcher), this machine's backend first, one per SSH target (its user, forge-task
finish, is covered in test_forge_task.py); fake rex, herdr and ssh (and a fake mux where the registry itself is the
case)."""
from __future__ import annotations

import importlib
import json
import os
import shlex
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[3]
sys.dont_write_bytecode = True  # no __pycache__ in the skill or scripts
machine_list = importlib.import_module("forge.machine_list")
MUX = ROOT / "tools/mux/bin/mux"
# The repository's mux launcher on this interpreter (3.11+), as forge-task finds the installed one: `mux` on PATH.
MUX_WRAPPER = f"#!/bin/sh\nexec {shlex.quote(sys.executable)} {shlex.quote(str(MUX))} \"$@\"\n"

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
EMPTY_REGISTRY = {"schema": 1, "backend": None, "listings": {
    "rex": {"command": "rex hosts", "status": "listed", "error": None},
    "herdr": {"command": "herdr machine list", "status": "listed", "error": None}}, "hosts": []}
# Rex's bundled CLI under HOME (mux_shared.REX_APP_BIN, which mux's rex lookup falls back to).
REX_APP_BIN = ("Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app"
               "/Contents/MacOS/rex")


class Fakes(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.bin = self.base / "bin"
        self.bin.mkdir()
        (self.base / "ssh").mkdir()
        self.write_fake("ssh", FAKE_SSH)
        self.write_fake("mux", MUX_WRAPPER)
        # This machine's backend decides the precedence (mux hosts' `backend`): never the caller's pane. These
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

    def local(self, **env: str) -> str | None:
        """This machine's backend as the list sees it (mux hosts' `backend`), with env over the fixture's."""
        with mock.patch.dict(os.environ, env):
            return machine_list.saved_machines().local

    def test_this_machines_backend_follows_mux_backend_selection(self) -> None:
        home = self.base / "home"
        config = home / ".config/mux/config.toml"
        del os.environ["MUX_BACKEND"]
        self.assertIsNone(self.local())  # no choice: there is no built-in backend
        config.parent.mkdir(parents=True)
        config.write_text('backend = "herdr"\n')
        self.assertEqual(self.local(), "herdr")
        self.assertEqual(self.local(REX_BLOCK="block:1"), "rex")
        self.assertEqual(self.local(REX_BLOCK="b", HERDR_ENV="1"), "herdr")
        self.assertEqual(self.local(HERDR_ENV="1", MUX_BACKEND="rex"), "rex")
        xdg = self.base / "xdg"
        (xdg / "mux").mkdir(parents=True)
        (xdg / "mux/config.toml").write_text('backend = "rex"\n')
        self.assertEqual(self.local(XDG_CONFIG_HOME=str(xdg)), "rex")
        # Never fails: an invalid value or file is no choice (`mux backend` is where it is reported), and the
        # machines are still listed.
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        for text in ('backend = "tmux"\n', "backend = \n"):
            config.write_text(text)
            listing = machine_list.saved_machines()
            self.assertEqual((listing.local, [m.name for m in listing.machines]), (None, ["m1 (Herdr machine)"]))
        self.assertIsNone(self.local(MUX_BACKEND="tmux"))
        # The list follows it: this machine's config, with no MUX_BACKEND or pane.
        config.write_text('backend = "herdr"\n')
        self.both()
        self.assertEqual(machine_list.saved_machines().machines[0].name, "box")
        # No choice: no source is this machine's, so every entry names its source; the shared target is kept once,
        # in the fixed BACKENDS order, and records the other source.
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

    # The differences from forge's own discovery before `mux hosts` (#211), each pinned: kept where the registry's
    # behavior is the safer one, restored where it was not.

    def test_an_invalid_mux_backend_is_no_choice_even_in_a_pane(self) -> None:
        # Kept: an invalid MUX_BACKEND is no choice, as `mux backend` reports it, never overridden by the pane.
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        with mock.patch.dict(os.environ, {"MUX_BACKEND": "tmux", "REX_BLOCK": "block:1"}):
            listing = machine_list.saved_machines()
        self.assertEqual((listing.local, [m.name for m in listing.machines]), (None, ["m1 (Herdr machine)"]))

    def test_the_rex_inside_rex_app_lists_without_rex_on_path(self) -> None:
        # Kept: rex is looked up as every mux Rex command looks it up (PATH, then Rex.app under HOME), so saved Rex
        # hosts are not silently missing on a Mac whose PATH lacks the rex shim.
        app_rex = self.base / "home" / REX_APP_BIN
        app_rex.parent.mkdir(parents=True)
        self.rex([{"label": "box3", "endpoints": ["ssh://me@box3"]}])
        (self.bin / "rex").rename(app_rex)
        listing = machine_list.saved_machines()
        self.assertEqual((listing.missing, [(m.label, m.target) for m in listing.machines]),
                         ({"herdr"}, [("box3", "me@box3")]))

    def test_an_option_like_rex_endpoint_with_a_port_is_skipped(self) -> None:
        # Kept, stricter: ssh://-o...:PORT was passed on as a target before; no option-like host reaches ssh.
        self.rex([{"label": "evil", "endpoints": ["ssh://-oProxyCommand=x:2222"]},
                  {"label": "good", "endpoints": ["ssh://me@good:2222"]}])
        names = {m.label: m for m in machine_list.saved_machines().machines}
        self.assertIsNone(names["evil"].target)
        self.assertIn("ssh://-oProxyCommand=x:2222", names["evil"].skipped)
        self.assertEqual(names["good"].target, "ssh://me@good:2222")

    def test_a_literal_json_null_listing_is_an_error_and_empty_output_no_machine(self) -> None:
        # Restored: a JSON null from rex or herdr is unexpected JSON (it listed nothing, silently, under mux hosts).
        self.write_fake("rex")
        (self.base / "rex.out").write_text("null")
        self.herdr(None)
        listing = machine_list.saved_machines()
        self.assertEqual((listing.machines, listing.errors), ([], {
            "rex": "rex hosts failed: unexpected JSON", "herdr": "herdr machine list failed: unexpected JSON"}))
        (self.base / "rex.out").write_text("")
        (self.base / "herdr.out").write_text("")
        listing = machine_list.saved_machines()
        self.assertEqual((listing.machines, listing.errors, listing.missing), ([], {}, set()))

    def test_the_callers_environment_is_the_whole_lookups(self) -> None:
        # Kept: saved_machines(env) finds mux, rex and herdr, and picks the backend, from env alone, never mixing in
        # this process's PATH.
        self.herdr([{"id": "m1", "label": "m1", "target": "me@m1"}])
        env = dict(os.environ)
        with mock.patch.dict(os.environ, {"PATH": system_path()}):
            listing = machine_list.saved_machines(env)
        self.assertEqual((listing.errors, [m.name for m in listing.machines]), ({}, ["m1"]))

    def test_no_cli_at_all_lists_nothing(self) -> None:
        listing = machine_list.saved_machines()
        self.assertEqual((listing.machines, listing.errors, listing.missing), ([], {}, {"rex", "herdr"}))
        self.assertEqual(listing.kinds(), "Herdr machine or Rex host")  # both named, this machine's first


class RegistryTests(Fakes):
    """forge reads the machine registry, `mux hosts --json`, and nothing else: a fake mux and no rex or herdr."""

    def registry(self, document: object, code: int = 0, err: str = "") -> None:
        self.write_fake("mux")
        (self.base / "mux.out").write_text(document if isinstance(document, str) else json.dumps(document))
        (self.base / "mux.code").write_text(str(code))
        (self.base / "mux.err").write_text(err)

    def test_the_list_is_the_registry_mux_prints(self) -> None:
        self.registry({"schema": 1, "backend": "rex", "listings": {
            "rex": {"command": "rex hosts", "status": "listed", "error": None},
            "herdr": {"command": "herdr machine list", "status": "listed", "error": None}}, "hosts": [
            {"backend": "rex", "name": "box3", "id": "host:01", "enabled": True, "ssh_target": "me@box3",
             "unusable": None},
            {"backend": "rex", "name": "tailnet", "id": None, "enabled": False, "ssh_target": None,
             "unusable": "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.example)"},
            {"backend": "herdr", "name": "box2", "id": "m1", "enabled": True, "ssh_target": "me@box2",
             "unusable": None}]})
        with mock.patch.object(machine_list, "LIST_TIMEOUT_S", 12):
            listing = machine_list.saved_machines()
        self.assertEqual(self.calls()[:1], ["mux hosts --json --timeout=12"])
        self.assertEqual(self.summary(listing), [
            ("box3", "rex", "me@box3", True, None, None),  # Rex is this machine's backend: plain labels, first
            ("tailnet", "rex", None, False, None, "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.example)"),
            ("box2 (Herdr machine)", "herdr", "me@box2", True, "m1", None)])
        self.assertEqual((listing.local, listing.errors, listing.missing), ("rex", {}, set()))
        self.assertFalse(any(call.startswith(("rex", "herdr")) for call in self.calls()))

    def test_a_listing_mux_reports_missing_or_failed_is_that_sources_only(self) -> None:
        self.registry({"schema": 1, "backend": None, "listings": {
            "rex": {"command": "rex hosts", "status": "missing", "error": "rex not found (PATH, Rex.app)"},
            "herdr": {"command": "herdr machine list", "status": "failed",
                      "error": "herdr machine list failed: boom"}}, "hosts": []}, code=1)
        listing = machine_list.saved_machines()
        self.assertEqual((listing.machines, listing.errors, listing.missing),
                         ([], {"herdr": "herdr machine list failed: boom"}, {"rex"}))

    def test_no_usable_registry_is_one_error_and_no_machine(self) -> None:
        (self.bin / "mux").unlink()
        listing = machine_list.saved_machines()
        self.assertEqual(listing.machines, [])
        self.assertIn("mux not found", listing.errors.get("mux", ""))
        self.registry("", code=2, err="usage: mux backend [--json]\n")  # a mux without `hosts`
        self.assertEqual(machine_list.saved_machines().errors, {"mux": "mux hosts failed: usage: mux backend [--json]"})
        self.registry({"schema": 2, "listings": {}, "hosts": []})
        self.assertEqual(machine_list.saved_machines().errors, {"mux": "mux hosts failed: unexpected JSON"})
        self.registry("not json", code=0)  # exit 0, garbage
        self.assertEqual(machine_list.saved_machines().errors, {"mux": "mux hosts failed: its output is not JSON"})
        self.registry({"schema": 1, "backend": None, "listings": {}, "hosts": []})
        (self.base / "mux.sleep").write_text("5")  # a hung mux: bounded by forge's own wait
        with mock.patch.object(machine_list, "LIST_TIMEOUT_S", 0.2), mock.patch.object(machine_list, "MUX_MARGIN_S", 0.2):
            started = time.monotonic()
            listing = machine_list.saved_machines()
        self.assertLess(time.monotonic() - started, 4)
        self.assertEqual((listing.machines, listing.errors),
                         ([], {"mux": "cannot list the saved machines: mux hosts timed out after 0.4 s"}))

    def test_an_exit_status_mux_hosts_never_documents_is_no_registry(self) -> None:
        # 0, 1 and 69 come with its document; any other (a crash, a signal) is a failure, whatever it printed.
        self.registry(EMPTY_REGISTRY, code=3, err="Traceback: boom\n")
        self.assertEqual(machine_list.saved_machines().errors, {"mux": "mux hosts failed: Traceback: boom"})
        for code in (0, 1, 69):
            self.registry(EMPTY_REGISTRY, code=code)
            self.assertEqual(machine_list.saved_machines().errors, {}, code)

    def test_unparseable_registry_output_is_one_error_never_a_crash(self) -> None:
        self.registry("[" * 100_000)  # nested past the JSON parser's depth
        self.assertEqual(machine_list.saved_machines().errors, {"mux": "mux hosts failed: its output is not JSON"})
        self.write_fake("mux")
        (self.base / "mux.out").write_bytes(b"\x80\x81 not utf-8")
        (self.base / "mux.err").write_bytes(b"warn \xff\n")
        self.assertEqual(machine_list.saved_machines().errors,
                         {"mux": "mux hosts failed: its output is not JSON (warn \ufffd)"})

    def test_a_flooding_mux_is_cut_at_the_output_cap(self) -> None:
        self.write_fake("mux", "#!/bin/sh\nexec yes '{}'\n")
        with mock.patch.object(machine_list, "LIST_TIMEOUT_S", 10), mock.patch.object(machine_list, "MUX_MARGIN_S", 5):
            started = time.monotonic()
            listing = machine_list.saved_machines()
        self.assertLess(time.monotonic() - started, 10)
        self.assertEqual(listing.errors, {"mux": "mux hosts failed: its output is over 16777216 bytes"})

    def test_a_host_mux_gives_an_unusable_target_or_no_boolean_enabled_is_skipped(self) -> None:
        # The trust boundary: forge checks each host again, as it passes the target to ssh.
        def row(name: str, target: object, enabled: object = True) -> dict:
            return {"backend": "herdr", "name": name, "id": name, "enabled": enabled, "ssh_target": target,
                    "unusable": None}
        self.registry({**EMPTY_REGISTRY, "backend": "herdr", "hosts": [
            row("opt", "-oProxyCommand=x"), row("blank", "   "), row("space", "me@a b"), row("empty", ""),
            row("number", 42), row("padded", " me@padded "), row("null-on", "me@n", None), row("zero-on", "me@z", 0),
            row("text-on", "me@t", "yes"), row("off", "me@off", False), row("good", "me@good")]})
        unusable = "its SSH target from mux hosts is not usable: "
        self.assertEqual(self.summary(machine_list.saved_machines()), [
            ("opt", "herdr", None, True, "opt", unusable + '"-oProxyCommand=x"'),
            ("blank", "herdr", None, True, "blank", unusable + '"   "'),
            ("space", "herdr", None, True, "space", unusable + '"me@a b"'),
            ("empty", "herdr", None, True, "empty", unusable + '""'),
            ("number", "herdr", None, True, "number", unusable + "42"),
            ("padded", "herdr", "me@padded", True, "padded", None),
            ("null-on", "herdr", None, True, "null-on", "its `enabled` from mux hosts is not a boolean: null"),
            ("zero-on", "herdr", None, True, "zero-on", "its `enabled` from mux hosts is not a boolean: 0"),
            ("text-on", "herdr", None, True, "text-on", 'its `enabled` from mux hosts is not a boolean: "yes"'),
            ("off", "herdr", "me@off", False, "off", None),
            ("good", "herdr", "me@good", True, "good", None)])
        self.assertFalse(any(call.startswith("ssh") for call in self.calls()))  # one source: no ssh -G at all

    def test_a_target_with_a_nul_or_a_control_character_is_unusable_and_nothing_raises(self) -> None:
        # "\u0000" is valid inside a JSON string, and subprocess refuses an argv holding a NUL (ValueError: embedded
        # null byte): such a target is skipped, never passed to ssh, and saved_machines() still never raises.
        def row(name: str, target: str) -> dict:
            return {"backend": "herdr", "name": name, "id": name, "enabled": True, "ssh_target": target,
                    "unusable": None}
        self.registry({**EMPTY_REGISTRY, "backend": "herdr", "hosts": [
            row("nul", "me@a\x00b"), row("bell", "me@a\x07b"), row("delete", "me@a\x7fb"), row("good", "me@good")]})
        unusable = "its SSH target from mux hosts is not usable: "
        self.assertEqual(self.summary(machine_list.saved_machines()), [
            ("nul", "herdr", None, True, "nul", unusable + json.dumps("me@a\x00b")),
            ("bell", "herdr", None, True, "bell", unusable + json.dumps("me@a\x07b")),
            ("delete", "herdr", None, True, "delete", unusable + json.dumps("me@a\x7fb")),
            ("good", "herdr", "me@good", True, "good", None)])

    def test_resolve_and_ssh_take_a_target_subprocess_refuses_as_a_failure(self) -> None:
        # Past usable_target (a direct caller): `ssh -G` with a NUL falls back to the target's own parts, and ssh()
        # stops with the reason, neither raising ValueError.
        self.assertEqual(machine_list.resolve("me@a\x00b"), ("me", "a\x00b", "22"))
        machines = importlib.import_module("forge.machines")
        with self.assertRaisesRegex(machines.Stop, "cannot run ssh"):
            machines.ssh("me@a\x00b", "true", 5)


if __name__ == "__main__":
    unittest.main()
