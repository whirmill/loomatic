"""The checks pytest runs as subprocesses (scripts/test_script_checks.py) instead of collecting them itself.

- GATE_SCRIPTS: the source-only gates (check_*.py), plain scripts by design; each by its repository path.
- Node tests: every test_*.mjs of NODE_TEST_DIRS, by repository path, run with the PATH node (TypeScript type
  stripping, Node >= 23.6). Stage 7 adds each moved .mjs test location here until its package workflow runs it.
"""
from __future__ import annotations

from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / "scripts"

# Each gate with its arguments (the codex ones check the repository source only, not an installed Codex).
GATE_SCRIPTS = (
    ("scripts/check_codex_agents.py",),
    ("scripts/check_codex_plugins.py", "--source-only"),
    ("scripts/check_codex_skills.py", "--source-only"),
    ("scripts/check_third_party.py",),
    ("scripts/check_external_model_policy.py",),
    ("tools/mux/tests/check_lane_types.py",),
    ("tests/testkit/src/loomatic_testkit/check_gate_python.py",),
)

# The directories whose test_*.mjs the legacy Node runner discovers (globs; pi-packages/*/test: the Pi packages'
# hermetic tests, #174).
NODE_TEST_DIRS = ("scripts", "tests/pi-testkit", "pi-packages/*/test")


def node_tests() -> list[str]:
    return sorted(path.relative_to(ROOT).as_posix() for directory in NODE_TEST_DIRS
                  for path in ROOT.glob(f"{directory}/test_*.mjs"))
