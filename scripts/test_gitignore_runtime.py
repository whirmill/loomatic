#!/usr/bin/env python3
"""Harness runtime, auth and machine-local overrides written into the checkout stay untracked; the portable
baselines stay versioned."""
from __future__ import annotations

import subprocess
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

IGNORED = (
    "codex/.codex/config.local.toml", "codex/.codex/auth.json",
    "claude/.claude/settings.local.json", "claude/.claude/.credentials.json", "claude/.claude/history.jsonl",
    "claude/.claude/projects/p/session.jsonl", "claude/.claude/sessions/s.json", "claude/.claude/todos/t.json",
    "antigravity/.gemini/oauth_creds.json", "antigravity/.gemini/installation_id", "antigravity/.gemini/tmp/x",
    "antigravity/.gemini/antigravity-cli/conversations/c.pb", "antigravity/.gemini/antigravity-cli/history.jsonl",
    "pi/.pi/agent/auth.json", "pi/.pi/agent/settings.local.json",
    "zsh/.config/zsh/secrets.zsh", "git/.gitconfig.local", "ssh/.ssh/config.local",
)
VERSIONED = (
    "claude/.claude/settings.json", "claude/.claude/CLAUDE.md", "antigravity/.gemini/antigravity-cli/settings.json",
    "codex/.codex/config.toml", "codex/.codex/config.local.example.toml", "pi/.pi/agent/settings.json",
)


def ignored(path: str) -> bool:
    # --no-index: judge the pattern, whether or not the path is tracked or exists.
    return subprocess.run(["git", "check-ignore", "-q", "--no-index", path], cwd=ROOT).returncode == 0


class GitignoreRuntimeTests(unittest.TestCase):
    def test_runtime_and_local_overrides_are_ignored(self) -> None:
        for path in IGNORED:
            with self.subTest(path=path):
                self.assertTrue(ignored(path))

    def test_baselines_stay_versioned(self) -> None:
        for path in VERSIONED:
            with self.subTest(path=path):
                self.assertFalse(ignored(path))
                self.assertTrue((ROOT / path).is_file())


if __name__ == "__main__":
    unittest.main()
