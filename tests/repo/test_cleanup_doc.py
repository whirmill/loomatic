#!/usr/bin/env python3
"""docs/cleanup.md's commands, run as written (each `sh` block of the page, found by a marker it holds) by `sh` in a
temporary home: the removals of what the retired installer code would have retired (stage 8c, #171) take only what
they name, keep what is not theirs and never break a settings file."""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
DOC = ROOT / "docs/cleanup.md"


def blocks() -> list[str]:
    return re.findall(r"^```sh\n(.*?)^```$", DOC.read_text(encoding="utf-8"), re.M | re.S)


def block(marker: str) -> str:
    """The one `sh` block of the page that holds `marker`."""
    found = [text for text in blocks() if marker in text]
    if len(found) != 1:
        raise AssertionError(f"{len(found)} sh blocks of docs/cleanup.md hold {marker!r}")
    return found[0]


JQI = block("jqi() {")


class CleanupDocTests(unittest.TestCase):
    def setUp(self) -> None:
        jq = shutil.which("jq")
        self.assertIsNotNone(jq, "docs/cleanup.md's settings commands need jq on PATH")
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        base = Path(self.tmp.name).resolve()
        self.home, self.scratch, self.cwd = base / "home", base / "tmp", base / "cwd"
        for directory in (self.home, self.scratch, self.cwd):
            directory.mkdir()
        self.env = {"HOME": str(self.home), "TMPDIR": str(self.scratch), "LC_ALL": "C",
                    "PATH": system_path(Path(jq).parent)}

    def run_sh(self, script: str) -> subprocess.CompletedProcess[str]:
        """`script` after the page's jqi helper, by sh in the temporary home's environment."""
        return subprocess.run(["sh", "-c", f"{JQI}\n{script}"], cwd=self.cwd, env=self.env, capture_output=True,
                              text=True, check=False)

    def write_json(self, relative: str, value: object) -> Path:
        path = self.home / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")
        path.chmod(0o600)
        return path

    @staticmethod
    def read_json(path: Path) -> object:
        return json.loads(path.read_text(encoding="utf-8"))

    # The helper.

    def test_jqi_rewrites_in_place_keeping_the_mode(self) -> None:
        path = self.write_json("settings.json", {"a": 1, "b": 2})
        result = self.run_sh(f"jqi 'del(.a)' '{path}'")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.read_json(path), {"b": 2})
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(list(self.scratch.iterdir()), [])

    def test_jqi_reports_a_failed_jq_and_leaves_the_file(self) -> None:
        path = self.write_json("settings.json", {"a": 1})
        before = path.read_text(encoding="utf-8")
        result = self.run_sh(f"jqi '.a |= error(\"no\")' '{path}'; echo \"status=$?\"")
        self.assertNotIn("status=0", result.stdout)
        self.assertRegex(result.stdout, r"status=[1-9]")
        self.assertEqual(path.read_text(encoding="utf-8"), before)
        self.assertEqual(list(self.scratch.iterdir()), [])

    # Claude Code, Antigravity: the single-value removals.

    def test_the_effort_pin_goes_only_at_high(self) -> None:
        command = block("CLAUDE_CODE_EFFORT_LEVEL")
        for env, kept in (({"CLAUDE_CODE_EFFORT_LEVEL": "high", "X": "1"}, {"X": "1"}),
                          ({"CLAUDE_CODE_EFFORT_LEVEL": "max"}, {"CLAUDE_CODE_EFFORT_LEVEL": "max"})):
            with self.subTest(env=env):
                path = self.write_json(".claude/settings.json", {"env": env, "model": "m"})
                result = self.run_sh(command)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.read_json(path), {"env": kept, "model": "m"})
        path = self.write_json(".claude/settings.json", {"model": "m"})
        self.assertEqual(self.run_sh(command).returncode, 0)
        self.assertEqual(self.read_json(path), {"model": "m"})

    def test_antigravity_telemetry_goes_only_at_false(self) -> None:
        command = block("enableTelemetry")
        for settings, kept in (({"enableTelemetry": False, "x": 1}, {"x": 1}),
                               ({"enableTelemetry": True}, {"enableTelemetry": True}), ({"x": 1}, {"x": 1})):
            with self.subTest(settings=settings):
                path = self.write_json(".gemini/antigravity-cli/settings.json", settings)
                result = self.run_sh(command)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.read_json(path), kept)

    def test_antigravity_former_groups_go_and_the_rest_stays(self) -> None:
        path = self.write_json(".gemini/config/hooks.json", {"dotfiles-yolo": {"a": 1}, "loomatic-lane-authority": {},
                                                             "loomatic-engram": {"b": 2}, "mine": {"c": 3}})
        result = self.run_sh(block('"dotfiles-yolo"'))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.read_json(path), {"loomatic-engram": {"b": 2}, "mine": {"c": 3}})


if __name__ == "__main__":
    unittest.main()
