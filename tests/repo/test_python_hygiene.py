#!/usr/bin/env python3
"""Interpreter hygiene of the checkout (moved from installer/tests by #228).

The installer is Go since #311 (installer/sync, the wrapper that builds and runs it): its former entry point
installer/sync.py, a forwarding stub for one release, runs on any python3, an old one too (a fake python3 reporting
3.9 first on PATH stands for macOS's /usr/bin/python3), and an install through it writes no bytecode into the
checkout. Hermetic: temporary homes only. The mux and herdr components' Python launchers and Herdr plugin scripts,
which ran on the recorded interpreter (~/.local/lib/loomatic/python3) or again on it from an old python3, became the
loomux binary (#310: its plugin commands run it, or nothing, tools/loomux/internal/lane/laneguard_test.go), as
Engram's did (#306).
"""
from __future__ import annotations

import ast
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[2]

from loomatic_testkit import go_installer  # noqa: E402

# A python3 that runs the script it is given as Python 3.9 would see itself (version_info and version), on the
# real interpreter: a launcher's version check takes it for macOS's /usr/bin/python3.
FAKE_OLD = """#!/bin/sh
exec '{real}' -c 'import runpy, sys
sys.version_info = (3, 9, 6, "final", 0)
sys.version = "3.9.6 (fake) [Clang]"
sys.argv = sys.argv[2:] if sys.argv[1:2] == ["-B"] else sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")' "$@"
"""
def clean_env(**extra: str) -> dict[str, str]:
    """The environment without the lane variables of the session running the test (its own lane, if any), the Pi
    locations that would send a run to the real agent directory or memory home, CI runner flags, nor anything that
    chooses a multiplexer backend (the session's, LOOMUX_BACKEND or its former MUX_BACKEND, a config home with the
    user's loomux/config.toml)."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("LOOMATIC_LANE", "GIT_CONFIG_"))
           and key not in ("HERDR_PANE_ID", "HERDR_ENV", "REX_BLOCK", "REX_SESSION", "LOOMUX_BACKEND", "MUX_BACKEND",
                           "XDG_CONFIG_HOME", "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME", "CI", "GITHUB_ACTIONS")}
    for shims in {os.environ.get("LOOMATIC_LANE_SHIMS")} - {None, ""}:
        env["PATH"] = os.pathsep.join(entry for entry in env.get("PATH", "").split(os.pathsep)
                                      if os.path.realpath(entry) != os.path.realpath(shims))
    return {**env, "PYTHONDONTWRITEBYTECODE": "1", **extra}


class Base(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="py-hygiene-")
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.bin = self.base / "old-bin"
        self.bin.mkdir()
        self.write(self.bin / "python3", FAKE_OLD.format(real=sys.executable))

    def tearDown(self) -> None:
        self.tmp.cleanup()

    @staticmethod
    def write(path: Path, text: str) -> Path:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        path.chmod(0o755)
        return path

    def old_env(self, **extra: str) -> dict[str, str]:
        """HOME the temporary home and the fake 3.9 python3 first on PATH."""
        env = clean_env(HOME=str(self.home), **extra)
        return {**env, "PATH": f"{self.bin}{os.pathsep}{env.get('PATH', '')}"}


class EntryPointTests(Base):
    def test_the_former_entry_point_forwards_on_an_old_python(self) -> None:
        # installer/sync.py (#174; a forwarding stub since #311), in syntax Python 3.9 reads, needs no newer Python:
        # it runs installer/sync with its arguments, under its own name.
        sync = ROOT / "installer/sync.py"
        self.assertTrue(sync.is_file(), sync)
        ast.parse(sync.read_text(), feature_version=(3, 9))
        result = subprocess.run(["python3", str(sync), "--help"], capture_output=True, text=True,
                                env=go_installer.wrapper_env(self.old_env()), timeout=600)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("\nusage: sync.py [-h]", result.stdout, result.stdout[:400])
        self.assertNotIn("Python", result.stderr)

class GateTests(Base):
    def test_clean_env_points_no_run_at_the_real_pi_locations(self) -> None:
        # A run here would read the real agent directory or memory home, or the user's multiplexer backend, and
        # ambient CI flags must not leak into local-mode gate tests.
        from unittest import mock
        names = ("PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME", "LOOMATIC_LANE", "HERDR_PANE_ID", "REX_BLOCK",
                 "LOOMUX_BACKEND", "MUX_BACKEND", "CI", "GITHUB_ACTIONS")
        with mock.patch.dict(os.environ, dict.fromkeys(names, str(self.base / "real"))):
            env = clean_env()
        self.assertEqual([name for name in names if name in env], [])


class CheckoutBytecodeTests(Base):
    """An install writes no bytecode into the checkout, on a temporary copy of the checkout's files (tracked or not
    ignored), never on the checkout itself. (The suites whose guards watched a checkout directory went with their
    Python: the GPU kits', Go since #309, compare the remote scripts' caches in tools/gpu/internal/kits; mux's with
    the loomux switchover, #310.)"""

    def setUp(self) -> None:
        super().setUp()
        self.checkout = self.base / "checkout"
        listed = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                                capture_output=True, check=True).stdout
        for name in filter(None, listed.decode().split("\0")):
            source = ROOT / name
            if not os.path.lexists(source):  # deleted in the working tree
                continue
            target = self.checkout / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source, target, follow_symlinks=False)
        # As a user runs it: bytecode writes on, unlike the checks' own environment.
        self.env = {key: value for key, value in clean_env(HOME=str(self.home), LOOMATIC_REX_AGENT_SETUP="0").items()
                    if key != "PYTHONDONTWRITEBYTECODE"}

    def caches(self) -> list[str]:
        return sorted(str(path.relative_to(self.checkout)) for path in self.checkout.rglob("__pycache__"))

    def test_an_install_writes_no_bytecode_into_the_checkout(self) -> None:
        self.assertEqual(self.caches(), [])
        done = subprocess.run([sys.executable, str(self.checkout / "installer/sync.py"), "install", "--yes",
                               "--skip-dependency-install", "--home", str(self.home)],
                              cwd=self.checkout, capture_output=True, text=True, env=go_installer.wrapper_env(self.env),
                              timeout=600)
        self.assertEqual(done.returncode, 0, done.stdout[-2000:] + done.stderr[-2000:])
        self.assertTrue((self.home / ".local/state/loomatic/installed.json").is_file(), "the install ran")
        self.assertEqual(self.caches(), [], "the install wrote bytecode into the checkout")


if __name__ == "__main__":
    unittest.main()
