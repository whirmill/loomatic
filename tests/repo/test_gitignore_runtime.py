#!/usr/bin/env python3
"""Harness runtime, auth and machine-local overrides written into the checkout stay untracked; the portable
baselines stay versioned."""
from __future__ import annotations

import subprocess
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

IGNORED = (
    "dotfiles/codex/.codex/config.local.toml", "dotfiles/codex/.codex/auth.json",
    "dotfiles/claude/.claude/settings.local.json", "dotfiles/claude/.claude/.credentials.json", "dotfiles/claude/.claude/history.jsonl",
    "dotfiles/claude/.claude/projects/p/session.jsonl", "dotfiles/claude/.claude/sessions/s.json", "dotfiles/claude/.claude/todos/t.json",
    "dotfiles/antigravity/.gemini/oauth_creds.json", "dotfiles/antigravity/.gemini/installation_id", "dotfiles/antigravity/.gemini/tmp/x",
    "dotfiles/antigravity/.gemini/antigravity-cli/conversations/c.pb", "dotfiles/antigravity/.gemini/antigravity-cli/history.jsonl",
    "dotfiles/pi/.pi/agent/auth.json", "dotfiles/pi/.pi/agent/settings.local.json",
    "dotfiles/zsh/.config/zsh/secrets.zsh", "dotfiles/git/.gitconfig.local", "dotfiles/ssh/.ssh/config.local",
    # The installer suites' fixture Codex sources (#228): their negation re-includes caches, logs and OS noise.
    "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/__pycache__/x.cpython-313.pyc",
    "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/hooks/x.pyc", "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/.DS_Store",
    "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/rules/.DS_Store", "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/x.log",
)
VERSIONED = (
    "dotfiles/claude/.claude/settings.json", "dotfiles/claude/.claude/CLAUDE.md", "dotfiles/antigravity/.gemini/antigravity-cli/settings.json",
    "dotfiles/codex/.codex/config.toml", "dotfiles/codex/.codex/config.local.example.toml", "dotfiles/pi/.pi/agent/settings.json",
    "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/config.toml",
    "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/rules/default.rules",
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
