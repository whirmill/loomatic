"""The source-only gates, plain scripts by design, as pytest cases (stage 7f: script_checks.py's GATE_SCRIPTS, run by
scripts/test_script_checks.py until then): each runs from its repository path, one subprocess each, and fails with its
output. The Codex checks check the repository source only, not an installed Codex. check_lane_types.py, the mux unit's
gate, runs in unit-mux (it needs basedpyright), not here. Hermetic: the test kit's environment."""
from __future__ import annotations

import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
TIMEOUT = 900

# Each gate with its arguments.
GATE_SCRIPTS = (
    ("tests/repo/check_codex_agents.py",),
    ("tests/repo/check_codex_plugins.py", "--source-only"),
    ("tests/repo/check_codex_skills.py", "--source-only"),
    ("tests/repo/check_third_party.py",),
    ("tests/repo/check_external_model_policy.py",),
    ("tests/testkit/src/loomatic_testkit/check_gate_python.py",),
)


@pytest.mark.parametrize("command", GATE_SCRIPTS, ids=lambda command: Path(command[0]).name)
def test_gate_script(command: tuple[str, ...]) -> None:
    result = subprocess.run([sys.executable, str(ROOT / command[0]), *command[1:]], cwd=ROOT,
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                            errors="replace", timeout=TIMEOUT, check=False)
    if result.returncode:
        pytest.fail(f"{' '.join(command)} exited {result.returncode}:\n{result.stdout}", pytrace=False)
