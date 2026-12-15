#!/usr/bin/env python3
"""Codex's skill and MCP selections enable no Claude, Anthropic or Gemini integration, and zsh has no tmux-agent wrappers.

Claude Code itself is a first-class harness with its own component; this only keeps
other providers' integrations out of the Codex baseline.
"""
from __future__ import annotations

import re
import sys
from pathlib import Path


FORBIDDEN = re.compile(r"claude|anthropic|gemini|antigravity", re.IGNORECASE)


def root() -> Path:
    return Path(__file__).resolve().parents[2]


def fail(message: str) -> None:
    print(f"[check_external_model_policy] {message}", file=sys.stderr)
    raise SystemExit(1)


def reject_text(path: Path, pattern: re.Pattern[str] = FORBIDDEN) -> None:
    text = path.read_text(encoding="utf-8")
    match = pattern.search(text)
    if match:
        fail(f"{path.relative_to(root())}: Codex selection enables another provider's integration ({match.group(0)!r})")


def main() -> int:
    repo = root()
    reject_text(repo / "skills/selection.toml")
    reject_text(
        repo / "dotfiles/zsh/.zshrc",
        re.compile(r"codext|codex-tmux|CODEX_TMUX_AGENT|agent-team", re.IGNORECASE),
    )

    print("[check_external_model_policy] Codex selections and zsh wrapper checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
