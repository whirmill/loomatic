#!/usr/bin/env python3
"""check_rex_runtime.py against a fake rex and a temporary HOME: every call passes --autostart=false, a broken
init.lua, a stale mux_rex, a lost CLI flag or (on Linux) another version than the pin fails, and the skill status,
a stale shared tools/mux/lib module and (on macOS) a Rex.app past the pin only warn."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
import unittest.mock
from pathlib import Path
from gate_python import system_path
from fixture_tree import fixture_repo

ROOT = fixture_repo()  # never the checkout's trees (#228)
CHECK = ROOT / "installer/checks/check_rex_runtime.py"
import check_rex_runtime  # noqa: E402
# Every --help lists every flag the helpers pass (FAKE_REX_LOST drops one).
HELP = "\n".join(sorted({flag for flags in check_rex_runtime.CLI.values() for flag in flags}))
FAKE = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
with open(os.environ["FAKE_REX_LOG"], "a") as log:
    log.write(json.dumps(args) + "\n")
if args[:1] != ["--autostart=false"]:
    sys.exit(99)
args = args[1:]
if args[-1:] == ["--help"]:
    lost = os.environ.get("FAKE_REX_LOST", "")
    print("\n".join(line for line in os.environ["FAKE_REX_HELP"].splitlines() if line != lost))
elif args[:1] == ["version"]:
    print(json.dumps({"rex_version": os.environ.get("FAKE_REX_VERSION", "1.0.1")}))
elif args[:2] == ["config", "check"]:
    bad = os.environ.get("FAKE_REX_CONFIG") == "error"
    print(json.dumps({"exists": True, "bindings": 3, "actions": [],
                      "diagnostics": [{"severity": "error", "message": "syntax error"}] if bad else []}))
    sys.exit(1 if bad else 0)
elif args[:2] == ["skill", "status"]:
    state = os.environ.get("FAKE_REX_SKILL", "current")
    print(json.dumps({"harnesses": [
        {"id": "claude", "detected": True, "items": [{"kind": "skill", "state": state}, {"kind": "hook", "state": "current"}]},
        {"id": "codex", "detected": True, "items": [{"kind": "skill", "state": "current"}, {"kind": "hook", "state": state}]},
        {"id": "pi", "detected": False, "items": []}]}))
else:
    sys.exit(2)
'''


class RexRuntimeCheckTests(unittest.TestCase):
    def run_check(self, **env: str) -> tuple[subprocess.CompletedProcess[str], list[list[str]]]:
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw).resolve()
            home, bin_dir = base / "home", base / "bin"
            bin_dir.mkdir()
            fake = bin_dir / "rex"
            fake.write_text(FAKE)
            fake.chmod(0o755)
            (home / ".config/rex").mkdir(parents=True)
            shutil.copy(ROOT / "dotfiles/rex/.config/rex/init.lua", home / ".config/rex/init.lua")
            (home / ".local/lib/mux").mkdir(parents=True)
            for entry in sorted((ROOT / "tools/mux/lib").iterdir()):  # as the mux component installs it
                if entry.is_dir() and entry.name != "__pycache__":
                    shutil.copytree(entry, home / ".local/lib/mux" / entry.name,
                                    ignore=shutil.ignore_patterns("__pycache__"))
                elif entry.suffix == ".py":
                    shutil.copy(entry, home / ".local/lib/mux" / entry.name)
            if env.pop("stale", ""):
                (home / ".local/lib/mux/mux_rex/lane.py").write_text("# stale\n")
            if env.pop("stale_provider", ""):
                (home / ".local/lib/mux/mux_provider.py").write_text("# stale\n")
            if env.pop("missing_provider", ""):
                (home / ".local/lib/mux/mux_provider.py").unlink()
            if env.pop("no_mux_lib", ""):
                shutil.rmtree(home / ".local/lib/mux")
            if record := env.pop("record", ""):
                (home / ".local/state/loomatic").mkdir(parents=True)
                (home / ".local/state/loomatic/installed.json").write_text(record)
            if env.pop("stale_shared", ""):
                (home / ".local/lib/mux/mux_service/core.py").write_text("# stale\n")
                (home / ".local/lib/mux/mux_notify.py").unlink()
            log = base / "calls.jsonl"
            result = subprocess.run([sys.executable, str(CHECK)], capture_output=True, text=True,
                                    env={**os.environ, "HOME": str(home), "PATH": system_path(bin_dir),
                                         "FAKE_REX_LOG": str(log), "FAKE_REX_HELP": HELP, **env})
            calls = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
            return result, calls

    def test_passes_and_never_autostarts(self) -> None:
        result, calls = self.run_check()
        self.assertEqual(result.returncode, 0, result.stderr)
        report = json.loads(result.stdout)
        self.assertEqual((report["status"], report["warnings"], report["checks"]["version"]), ("PASS", 0, "1.0.1"))
        self.assertEqual(report["checks"]["skill"]["pi"], "not detected")
        self.assertEqual([call[1:3] for call in calls if call[-1] != "--help"],
                         [["version", "--json"], ["config", "check"], ["skill", "status"]])
        self.assertEqual([call[1:-1] for call in calls if call[-1] == "--help"],
                         [list(command) for command in check_rex_runtime.CLI])
        self.assertEqual(report["checks"]["cli"], f"{len(check_rex_runtime.CLI)} commands")
        self.assertTrue(all(call[0] == "--autostart=false" for call in calls))

    def test_config_error_fails(self) -> None:
        result, _ = self.run_check(FAKE_REX_CONFIG="error")
        self.assertEqual(result.returncode, 1)
        self.assertIn("syntax error", result.stderr)

    def test_stale_mux_rex_fails(self) -> None:
        result, _ = self.run_check(stale="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("differs from tools/mux/lib/mux_rex in lane.py", result.stderr)

    def test_an_access_only_home_without_the_mux_component_passes(self) -> None:
        # One backend per machine (#239): access-only's Rex is a manual step beside zsh and bash-login, with no mux
        # component, so its ~/.local/lib/mux checks are skipped, missing or left stale by an earlier install.
        access_only = json.dumps({"format": 1, "profile": "access-only", "components": ["bash-login", "zsh"]})
        for case in ({"no_mux_lib": "1"}, {"stale": "1"}):
            with self.subTest(case=case):
                result, _ = self.run_check(record=access_only, **case)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("lists no mux component", json.loads(result.stdout)["checks"]["mux_rex"])
        # A record that lists the mux component still checks it.
        result, _ = self.run_check(record=json.dumps({"format": 1, "components": ["mux", "rex"]}), stale="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("differs from tools/mux/lib/mux_rex in lane.py", result.stderr)

    def test_a_stale_or_missing_provider_interface_fails(self) -> None:
        # mux_rex and mux_job import mux_provider.py unconditionally: it is no shared module that only warns.
        result, _ = self.run_check(stale_provider="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("mux_provider.py differs from tools/mux/lib/mux_provider.py in mux_provider.py", result.stderr)
        result, _ = self.run_check(missing_provider="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("mux_provider.py is missing: install the mux component", result.stderr)

    def test_a_flag_the_helpers_pass_lost_from_its_help_fails(self) -> None:
        result, _ = self.run_check(FAKE_REX_LOST="--unwrap")
        self.assertEqual(result.returncode, 1)
        self.assertIn("rex capture lost --unwrap", result.stderr)

    def test_the_env_and_keep_open_flags_of_new_blocks_are_checked(self) -> None:
        # A lane's runner and a mux-job or mux-service record get their environment through --env on
        # `rex new`/`rex window new`.
        for command in (("new",), ("window", "new")):
            self.assertLessEqual({"--env", "--keep-open"}, set(check_rex_runtime.CLI[command]))
        for flag in ("--env", "--keep-open"):
            result, _ = self.run_check(FAKE_REX_LOST=flag)
            self.assertEqual(result.returncode, 1, result.stdout)
            self.assertIn(f"rex new lost {flag}", result.stderr)

    def test_a_stale_shared_mux_module_only_warns(self) -> None:
        result, _ = self.run_check(stale_shared="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)["warnings"], 2)
        self.assertIn("differs from tools/mux/lib/mux_service in core.py", result.stderr)
        self.assertIn("mux_notify.py is missing: install the mux component", result.stderr)

    def test_a_version_past_the_pin_fails_on_linux_and_warns_on_macos(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            fake = Path(raw) / "rex"
            fake.write_text(FAKE)
            fake.chmod(0o755)
            env = {"FAKE_REX_LOG": str(Path(raw) / "calls.jsonl"), "FAKE_REX_VERSION": "9.9.9"}
            with unittest.mock.patch.dict(os.environ, env):
                warnings: list[str] = []
                self.assertEqual(check_rex_runtime.check_version(str(fake), warnings, "darwin"), "9.9.9")
                self.assertEqual(warnings, [f"Rex.app reports rex 9.9.9, the Linux pin is {check_rex_runtime.PIN}: "
                                            "move the pin with it (docs/rex.md)"])
                with self.assertRaisesRegex(check_rex_runtime.CheckError, "rex 9.9.9 is not the pinned rex"):
                    check_rex_runtime.check_version(str(fake), [], "linux")
                os.environ["FAKE_REX_VERSION"] = check_rex_runtime.PIN
                self.assertEqual(check_rex_runtime.check_version(str(fake), warnings, "linux"), check_rex_runtime.PIN)
                self.assertEqual(len(warnings), 1)

    def test_outdated_skill_only_warns(self) -> None:
        result, _ = self.run_check(FAKE_REX_SKILL="outdated")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)["warnings"], 2)
        self.assertIn("claude skill is outdated", result.stderr)
        self.assertIn("codex hook is outdated", result.stderr)

    def test_missing_rex_fails(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            result = subprocess.run([sys.executable, str(CHECK)], capture_output=True, text=True,
                                    env={**os.environ, "HOME": raw, "PATH": raw})
        self.assertEqual(result.returncode, 1)
        self.assertIn("rex is not on PATH", result.stderr)
        # The rex component brings Rex.app (its rex-app cask): no "install it by hand".
        self.assertIn("Rex.app from the rex-app cask (python3 installer/sync.py install --yes --components rex)",
                      result.stderr)

    def test_the_shim_without_rex_app_is_a_missing_rex_cli(self) -> None:
        # installer/sync.py verify skips the check there (missing_rex_cli); run by hand, it still fails with the remedy.
        import check_rex_runtime
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw).resolve()
            shim = base / "rex"
            # As the managed shim (tools/helpers/bin/rex) ends when it finds no Rex CLI: its own exit 127 (the real one would
            # find a Rex.app this test machine may have in /Applications).
            shim.write_text("#!/bin/sh\necho 'rex: no Rex CLI found; install Rex.app' >&2\nexit 127\n")
            shim.chmod(0o755)
            # That the real shim ends so: tests/repo/test_installer_sources.py (#228).
            env = {"HOME": str(base / "home"), "PATH": system_path(base)}
            with unittest.mock.patch.dict(os.environ, env):
                for name in ("REX_BIN_DIR", "REX_APP"):
                    os.environ.pop(name, None)
                why = check_rex_runtime.missing_rex_cli()
                self.assertIsNotNone(why)
                self.assertIn(f"the rex on PATH ({shim}) finds no Rex CLI: Rex.app is not installed", why)
                self.assertEqual(check_rex_runtime.missing_rex_cli(str(shim)), why)
                result = subprocess.run([sys.executable, str(CHECK)], capture_output=True, text=True,
                                        env=dict(os.environ))
                self.assertEqual(result.returncode, 1)
                self.assertIn("found no Rex CLI (exit 127)", result.stderr)
                # A working rex (the fake) is not missing; no rex at all is.
                shim.write_text(FAKE)
                os.environ["FAKE_REX_LOG"] = str(base / "calls.jsonl")
                self.assertIsNone(check_rex_runtime.missing_rex_cli())
                shim.unlink()
                self.assertEqual(check_rex_runtime.missing_rex_cli(), "rex is not installed")


if __name__ == "__main__":
    unittest.main()
