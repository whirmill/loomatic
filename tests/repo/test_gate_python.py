"""The test kit's gate-python scan (loomatic_testkit.check_gate_python), run in-process: its probe must flag exactly
the expected lines, and no scanned test may put a system directory on a PATH ahead of the gate's python3."""
from __future__ import annotations

from loomatic_testkit import check_gate_python as gate


def test_probe_flags_exactly_its_flagged_lines() -> None:
    assert {line for line, _ in gate.findings(gate.PROBE, "<probe>")} == gate.PROBE_FLAGGED


def test_no_scanned_test_reaches_the_system_python_first() -> None:
    files = gate.scanned()
    assert files, "check_gate_python.scanned() found no file"
    problems = [f"{path.relative_to(gate.ROOT)}:{line}: {literal!r} puts a system directory on a PATH without the "
                "gate's python3: use gate_python.system_path() (or mark `# gate-python: <reason>`)"
                for path in files for line, literal in gate.findings(path.read_text(encoding="utf-8"), str(path))]
    assert problems == [], "\n".join(problems)
