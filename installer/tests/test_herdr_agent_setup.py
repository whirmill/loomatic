#!/usr/bin/env python3
"""Hermetic regressions for the herdr component's `herdr integration install` step (herdr_agents.py).

A fake `herdr` on PATH answers `integration status` from $FAKE_HERDR_STATUS and records every call (its arguments
and the HOME it saw); `integration install` writes a marker file and exits $FAKE_HERDR_INSTALL_EXIT. The real
Herdr CLI never runs.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

import herdr_agents
from bootstrap import BootstrapApp
from gate_python import system_path

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
FAKE = f"""#!{sys.executable}
import json, os, sys
from pathlib import Path
with open(os.environ["FAKE_HERDR_LOG"], "a") as log:
    log.write(json.dumps({{"argv": sys.argv[1:], "home": os.environ["HOME"],
                          "leaked": sorted(set(os.environ) & {{"CLAUDE_CONFIG_DIR", "CODEX_HOME"}})}}) + "\\n")
if sys.argv[1:3] == ["integration", "status"]:
    print(os.environ.get("FAKE_HERDR_STATUS", ""))
    sys.exit(int(os.environ.get("FAKE_HERDR_STATUS_EXIT", "0")))
if sys.argv[1:3] == ["integration", "install"]:
    (Path(os.environ["HOME"]) / f"installed-{{sys.argv[3]}}").write_text("x")
    sys.exit(int(os.environ.get("FAKE_HERDR_INSTALL_EXIT", "0")))
sys.exit(0)
"""
STATUS = """pi: not installed (/h/.pi/agent/extensions/herdr-agent-state.ts)
omp: not installed (/h/.omp/agent/extensions/herdr-omp-agent-state.ts)
claude: current (v11) (/h/.claude/hooks/herdr-agent-state.sh)
codex: outdated (v9) (/h/.codex/herdr-agent-state.sh)
antigravity-cli: not installed (/h/.gemini/config/hooks/herdr-agent-state.sh)
letta (experimental): not installed (/h/.letta/hooks/herdr-agent-session.sh)"""


class HerdrAgentSetupTests(unittest.TestCase):
    def setUp(self) -> None:
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        root = Path(scratch.name).resolve()
        self.home = root / "home"
        for directory in herdr_agents.TARGETS.values():  # every default harness set up here
            (self.home / directory).mkdir(parents=True)
        self.fake_dir = root / "fake-bin"
        self.fake_dir.mkdir()
        (self.fake_dir / "herdr").write_text(FAKE)
        (self.fake_dir / "herdr").chmod(0o755)
        self.log = root / "calls.jsonl"
        environment = patch.dict(os.environ, {"PATH": system_path(self.fake_dir), "FAKE_HERDR_LOG": str(self.log),
                                              "FAKE_HERDR_STATUS": STATUS, "CODEX_HOME": str(root / "elsewhere"),
                                              "LOOMATIC_PROBE_TIMEOUT": "20"})
        environment.start()
        self.addCleanup(environment.stop)
        for name in ("FAKE_HERDR_STATUS_EXIT", "FAKE_HERDR_INSTALL_EXIT", "CLAUDE_CONFIG_DIR",
                     herdr_agents.SWITCH):
            os.environ.pop(name, None)

    def app(self, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=dry_run)

    def setup_output(self, *, dry_run: bool = False) -> str:
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app(dry_run=dry_run).setup_herdr_agents()
        return output.getvalue()

    def calls(self) -> list[dict[str, Any]]:
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []

    def lines(self, output: str) -> list[str]:
        return [line for line in output.splitlines() if not line.startswith("[bootstrap] $")]

    def test_installs_only_what_is_missing_or_outdated_for_the_harnesses_here(self) -> None:
        output = self.setup_output()
        self.assertEqual([call["argv"] for call in self.calls()],
                         [["integration", "status"], ["integration", "install", "codex"],
                          ["integration", "install", "pi"], ["integration", "install", "antigravity-cli"]])
        self.assertTrue(all(call["home"] == str(self.home) and call["leaked"] == [] for call in self.calls()))
        self.assertEqual(self.lines(output), [
            "[bootstrap] Herdr agent setup: installed codex, pi, antigravity-cli; Codex asks once to review the new "
            "hook, and approving it is yours"])
        # A harness not set up here gets nothing; every current one is never rewritten.
        self.log.unlink()
        (self.home / ".gemini/config").rmdir()
        os.environ["FAKE_HERDR_STATUS"] = STATUS.replace("outdated (v9)", "current (v10)").replace(
            "pi: not installed", "pi: current (v9)")
        self.assertEqual(self.lines(self.setup_output()), [
            "[bootstrap] Herdr agent setup: nothing to do (each harness here has Herdr's current integration)"])
        self.assertEqual([call["argv"] for call in self.calls()], [["integration", "status"]])

    def test_status_lines_parse_with_and_without_versions(self) -> None:
        self.assertEqual(herdr_agents.states(STATUS), {
            "pi": "not installed", "omp": "not installed", "claude": "current", "codex": "outdated",
            "antigravity-cli": "not installed", "letta": "not installed"})
        # A target this Herdr does not list is left alone.
        self.assertEqual(herdr_agents.wanted(self.home, "claude: not installed (/x)"), ["claude"])

    def test_dry_run_asks_the_status_and_installs_nothing(self) -> None:
        output = self.setup_output(dry_run=True)
        self.assertEqual([call["argv"] for call in self.calls()], [["integration", "status"]])
        self.assertIn("[bootstrap] Herdr agent setup (dry run): would install codex, pi, antigravity-cli", output)
        self.assertFalse(list(self.home.glob("installed-*")))

    def test_the_switch_and_no_herdr_skip_the_step(self) -> None:
        for value in ("0", ""):
            with self.subTest(value=value), patch.dict(os.environ, {herdr_agents.SWITCH: value}):
                self.assertIn(f"Herdr agent setup skipped: {herdr_agents.SWITCH}={value}\n", self.setup_output())
        with patch.dict(os.environ, {"PATH": system_path()}):
            self.assertIn("Herdr agent setup skipped: herdr is not on PATH", self.setup_output())
        self.assertEqual(self.calls(), [])

    def test_herdr_errors_are_warnings(self) -> None:
        with patch.dict(os.environ, {"FAKE_HERDR_STATUS_EXIT": "1"}):
            self.assertIn("Warning: herdr integration status failed (exit 1)", self.setup_output())
        with patch.dict(os.environ, {"FAKE_HERDR_INSTALL_EXIT": "3"}):
            output = self.setup_output()
        self.assertIn("Warning: herdr integration install failed for codex, pi, antigravity-cli; run it by hand: "
                      "herdr integration install codex;", output)

    def test_symlinked_targets_are_refused_before_herdr_installs(self) -> None:
        outside = self.home.parent / "outside"
        outside.mkdir()
        (self.home / ".codex/hooks.json").symlink_to(outside / "hooks.json")
        output = self.setup_output()
        self.assertIn("Warning: herdr integration install not run:", output)
        self.assertEqual([call["argv"] for call in self.calls()], [["integration", "status"]])

    def test_the_component_runs_the_step_after_its_sync(self) -> None:
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().apply_install(components=["herdr"], dependencies=[], skip_dependency_install=True,
                                     deps_only=False)
        self.assertIn("[bootstrap] Herdr agent setup: installed codex, pi, antigravity-cli", output.getvalue())
        # --changed-since: a change to the step's module re-syncs the herdr component.
        self.assertIn("installer/lib/loomatic_installer/herdr_agents.py", self.app().component_sources("herdr"))
        self.assertTrue(any("herdr integration install" in line
                            for line in MANIFEST["components"]["herdr"]["consequences"]))


if __name__ == "__main__":
    unittest.main()
