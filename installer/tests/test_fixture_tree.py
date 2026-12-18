#!/usr/bin/env python3
"""The fixture repository's switch (installer/tests/fixture_tree.py, #228): LOOMATIC_INSTALLER_TREES selects the
checkout's own trees with "checkout" and refuses any other value, so a misspelled switch never reruns the fixture
where pr-gate means the real trees; and its executables (#244): each one the installer copies keeps an interpreter
line and its mode, and the rex shim's stand-in runs $REX_BIN_DIR/rex as the real shim does."""
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import fixture_tree
import gate_python


def fixture() -> Path:
    """The fixture repository itself, whatever the caller's switch."""
    with mock.patch.dict(os.environ):
        os.environ.pop(fixture_tree.TREES, None)
        return fixture_tree.fixture_repo()


class TreeSwitchTests(unittest.TestCase):
    def test_checkout_selects_the_checkout(self) -> None:
        with mock.patch.dict(os.environ, {fixture_tree.TREES: "checkout"}):
            self.assertEqual(fixture_tree.fixture_repo(), fixture_tree.CHECKOUT)

    def test_an_unknown_value_is_refused(self) -> None:
        for value in ("real", "1", "Checkout", "fixture"):
            with self.subTest(value), mock.patch.dict(os.environ, {fixture_tree.TREES: value}):
                with self.assertRaisesRegex(ValueError, fixture_tree.TREES):
                    fixture_tree.fixture_repo()


class StubTests(unittest.TestCase):
    def test_a_go_sync_roots_source_stubs_as_a_main_package_of_the_fixture_module(self) -> None:
        # A component's go sync root (the Go port, #303): its stand-in must be a package a Go build accepts.
        with tempfile.TemporaryDirectory() as scratch:
            repo = Path(scratch).resolve()
            source = repo / "tools/demo/cmd/demo"
            fixture_tree.write_stub(repo, source, "go", True)
            self.assertEqual(sorted(path.name for path in source.iterdir()), ["main.go"])
            self.assertIn("package main\n", (source / "main.go").read_text(encoding="utf-8"))
            self.assertEqual((repo / "go.mod").read_text(encoding="utf-8"), fixture_tree.GO_MOD_STUB)
            # A second command keeps the one go.mod; an existing source is left as it is.
            (repo / "go.mod").write_text("module kept\n", encoding="utf-8")
            fixture_tree.write_stub(repo, repo / "tools/demo/cmd/other", "go", True)
            fixture_tree.write_stub(repo, source, "go", True)
            self.assertEqual((repo / "go.mod").read_text(encoding="utf-8"), "module kept\n")
            self.assertTrue((repo / "tools/demo/cmd/other/main.go").is_file())


class ExecutableTests(unittest.TestCase):
    def test_every_executable_the_installer_copies_can_run(self) -> None:
        # An executable without an interpreter line fails with ENOEXEC (Exec format error) once installed: the rex
        # shim did on macOS only, the platform its sync root is for (#244).
        repo = fixture()
        executables = [source for source, kind, executable in fixture_tree.sources(repo)
                       if kind == "file" and executable]
        self.assertIn(repo / "tools/helpers/bin/rex", executables)
        for source in executables:
            with self.subTest(source=str(source.relative_to(repo))):
                self.assertTrue(source.is_file())
                self.assertTrue(os.access(source, os.X_OK), "not executable")
                self.assertEqual(source.read_bytes()[:2], b"#!", "no interpreter line")

    def test_the_rex_shim_runs_rex_bin_dir_and_exits_127_without_it(self) -> None:
        # The managed shim (~/.local/bin/rex on macOS) the rex suites install: it must reach their fake Rex CLI,
        # never the machine's Rex.app.
        shim = fixture() / "tools/helpers/bin/rex"
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch).resolve()
            fake = root / "fake-bin/rex"
            fake.parent.mkdir()
            fake.write_text(f"#!{sys.executable}\nimport sys\nprint(' '.join(sys.argv[1:]))\n")
            fake.chmod(0o755)
            base = {"PATH": gate_python.system_path(), "HOME": str(root)}
            cases = {"rex bin dir": ({"REX_BIN_DIR": str(fake.parent)}, 0, "skill setup --json\n", ""),
                     "no rex bin dir": ({}, 127, "", "rex: no Rex CLI found (fixture shim)\n"),
                     "no rex in it": ({"REX_BIN_DIR": str(root)}, 127, "", "rex: no Rex CLI found (fixture shim)\n"),
                     "itself": ({"REX_BIN_DIR": str(shim.parent)}, 127, "", "rex: no Rex CLI found (fixture shim)\n")}
            for name, (extra, code, stdout, stderr) in cases.items():
                with self.subTest(name):
                    try:
                        result = subprocess.run([str(shim), "skill", "setup", "--json"], env=base | extra,
                                                stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                                timeout=30, check=False)
                    except OSError as error:
                        self.fail(f"the fixture rex shim cannot start: {error}")
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (code, stdout, stderr))


if __name__ == "__main__":
    unittest.main()
