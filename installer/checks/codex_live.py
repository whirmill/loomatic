"""The shared forwarder of verify --live's three Codex adapters (check_codex_agents.py, check_codex_plugins.py,
check_codex_skills.py): each runs its repository CLI in tests/repo with this interpreter (stage 15, GF-1)."""
from __future__ import annotations

import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CLIS = ROOT / "tests/repo"


def command(script: str, arguments: list[str]) -> list[str]:
    """The repository CLI's command line: this interpreter, tests/repo/SCRIPT, the adapter's arguments."""
    return [sys.executable, str(CLIS / script), *arguments]


def forward(script: str, arguments: list[str]) -> int:
    """Run the repository CLI and return its exit status."""
    return subprocess.run(command(script, arguments), check=False).returncode
