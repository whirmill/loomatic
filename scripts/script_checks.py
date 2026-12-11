"""The checks pytest runs as subprocesses (scripts/test_script_checks.py) instead of collecting them itself.

- GATE_SCRIPTS: the source-only gates (check_*.py), plain scripts by design.
- Node tests: every scripts/test_*.mjs, run with the PATH node (TypeScript type stripping, Node >= 23.6).
"""
from __future__ import annotations

from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / "scripts"

# Each gate with its arguments (the codex ones check the repository source only, not an installed Codex).
GATE_SCRIPTS = (
    ("check_codex_agents.py",),
    ("check_codex_plugins.py", "--source-only"),
    ("check_codex_skills.py", "--source-only"),
    ("check_third_party.py",),
    ("check_external_model_policy.py",),
    ("check_lane_types.py",),
    ("check_gate_python.py",),
)


def node_tests() -> list[str]:
    return sorted(path.name for path in SCRIPTS.glob("test_*.mjs"))
