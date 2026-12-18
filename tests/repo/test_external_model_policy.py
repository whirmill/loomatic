"""Codex's skill selection enables no Claude, Anthropic, Gemini or Antigravity integration, and zsh has no
tmux-agent wrappers.

Claude Code itself is a first-class harness with its own component; this only keeps other providers' integrations out
of the Codex baseline.
"""
from __future__ import annotations

import re
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[2]
FORBIDDEN_PROVIDERS = re.compile(r"claude|anthropic|gemini|antigravity", re.IGNORECASE)
FORBIDDEN_WRAPPERS = re.compile(r"codext|codex-tmux|CODEX_TMUX_AGENT|agent-team", re.IGNORECASE)
CHECKED = (
    ("skills/selection.toml", FORBIDDEN_PROVIDERS),
    ("dotfiles/zsh/.zshrc", FORBIDDEN_WRAPPERS),
)


def first_forbidden(text: str, pattern: re.Pattern[str]) -> str | None:
    """The first forbidden token of a text, with its line number, or None."""
    match = pattern.search(text)
    if match is None:
        return None
    return f"line {text.count(chr(10), 0, match.start()) + 1}: {match.group(0)!r}"


@pytest.mark.parametrize(("relative", "pattern"), CHECKED, ids=[relative for relative, _ in CHECKED])
def test_no_forbidden_integration(relative: str, pattern: re.Pattern[str]) -> None:
    found = first_forbidden((REPO / relative).read_text(encoding="utf-8"), pattern)
    assert found is None, f"{relative}: Codex selection enables another provider's integration ({found})"


@pytest.mark.parametrize(("text", "pattern"), (
    ('enabled = ["Claude-api"]', FORBIDDEN_PROVIDERS),
    ("# anthropic", FORBIDDEN_PROVIDERS),
    ("gemini-cli", FORBIDDEN_PROVIDERS),
    ("antigravity", FORBIDDEN_PROVIDERS),
    ("alias codext=codex", FORBIDDEN_WRAPPERS),
    ("codex-tmux() {}", FORBIDDEN_WRAPPERS),
    ("export codex_tmux_agent=1", FORBIDDEN_WRAPPERS),
    ("agent-team start", FORBIDDEN_WRAPPERS),
))
def test_patterns_catch_each_token(text: str, pattern: re.Pattern[str]) -> None:
    assert first_forbidden(f"ok\n{text}\n", pattern) is not None
    assert first_forbidden("codex = true\n", pattern) is None
