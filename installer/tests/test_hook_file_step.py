#!/usr/bin/env python3
"""The one JSON hook-file step (harness_config.hook_file_write, with_hooks, #239 stage 15) and the exact harness
files (harness_files): what the Engram, Worktrunk, orchestration, Claude and Antigravity installers share. Their
components' own suites (test_retired_hooks, test_claude_bootstrap, test_worktrunk_bootstrap, test_orchestration,
test_antigravity_bootstrap) cover each use."""
from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

from fixture_tree import fixture_repo
from harness.registry import ANTIGRAVITY, CLAUDE, CODEX
from harness_config import harness_files, hook_file_write

ROOT = fixture_repo()  # never the checkout's trees (#228)
SECRET = "opaque-fixture-value"


def group(command: str) -> dict:
    return {"hooks": [{"type": "command", "command": command, "timeout": 10}]}


class HookFileStepTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.home = Path(self.temp.name)
        (self.home / ".codex").mkdir()
        self.script = self.home / ".local/lib/mux/lane_session.py"
        self.current = f"python3 -I '{self.script}' codex --now"
        self.managed = {"SessionStart": group(self.current)}

    def tearDown(self) -> None:
        self.temp.cleanup()

    def write(self, value: object) -> Path:
        path = self.home / CODEX.hooks
        path.write_text(json.dumps(value, indent=4) + "\n")
        return path

    def test_former_forms_go_the_users_stay_and_the_current_is_merged(self) -> None:
        former = f"python3 '{self.script}' codex"
        path = self.write({"top": 1, "hooks": {"SessionStart": [group("echo mine"), group(former)],
                                               "Stop": [group("echo stop")]}})
        write = hook_file_write(self.home, CODEX.hooks, self.managed, "Codex", scripts=(self.script,))
        self.assertEqual((write.path, write.mode), (path, 0o600))
        self.assertEqual(json.loads(write.content), {"top": 1, "hooks": {
            "SessionStart": [group("echo mine"), group(self.current)], "Stop": [group("echo stop")]}})
        # Without scripts nothing is dropped: the former form stays beside the current one.
        kept = hook_file_write(self.home, CODEX.hooks, self.managed, "Codex")
        self.assertEqual(json.loads(kept.content)["hooks"]["SessionStart"],
                         [group("echo mine"), group(former), group(self.current)])

    def test_an_unchanged_file_keeps_its_bytes(self) -> None:
        path = self.write({"hooks": {"SessionStart": [group(self.current)]}})
        write = hook_file_write(self.home, CODEX.hooks, self.managed, "Codex", scripts=(self.script,))
        self.assertEqual(write.content, path.read_bytes())

    def test_errors_name_the_file_never_its_contents(self) -> None:
        for kind, relative, words in (("Codex", CODEX.hooks, "Invalid Codex hooks.json JSON"),
                                      ("Claude", CLAUDE.hooks, "Invalid Claude settings JSON")):
            with self.subTest(kind):
                path = self.home / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text('{"env": "' + SECRET + '"')
                with self.assertRaisesRegex(ValueError, words) as caught:
                    hook_file_write(self.home, relative, self.managed, kind)
                self.assertNotIn(SECRET, str(caught.exception))
                path.write_text(json.dumps([SECRET]))
                with self.assertRaisesRegex(ValueError, "must be an? (JSON )?object") as caught:
                    hook_file_write(self.home, relative, self.managed, kind)
                self.assertNotIn(SECRET, str(caught.exception))


class HarnessFilesTests(unittest.TestCase):
    def test_contract_first_then_skills_under_the_harness_root(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            engram = ("skills/engram-memory/SKILL.md", "engram-memory")
            pairs = harness_files(ROOT, home, ANTIGRAVITY, (), (engram,))
            self.assertEqual(pairs[0], (ROOT / ANTIGRAVITY.contract, home / ANTIGRAVITY.installed_contract))
            self.assertTrue(all(target.is_relative_to(home / ANTIGRAVITY.skills) for _, target in pairs[1:]))
            self.assertEqual(pairs[-1], (ROOT / "skills/engram-memory/SKILL.md",
                                         home / ANTIGRAVITY.skills / "engram-memory/SKILL.md"))
            with self.assertRaisesRegex(ValueError, "^Duplicate Antigravity source whitelist target$"):
                harness_files(ROOT, home, ANTIGRAVITY, (), (engram, engram))
            with self.assertRaisesRegex(ValueError, "Codex installs no exact skill copies"):
                harness_files(ROOT, home, CODEX, ())


if __name__ == "__main__":
    unittest.main()
