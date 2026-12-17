"""The Codex root contract and baseline sources: no generated snapshots or agent-policies tree, a rendered AGENTS.md
within budget carrying the Codex orchestration markers, and personality = "none". The installed-runtime model check
stays in check_codex_agents.py --runtime-models."""
from __future__ import annotations

import shutil
from pathlib import Path

import pytest

import check_codex_agents as agents

REPO = Path(__file__).resolve().parents[2]
CODEX = "dotfiles/codex/.codex"


def test_repository_codex_contract_and_baseline_hold() -> None:
    assert agents.source_problems(REPO) == []


@pytest.fixture
def root(tmp_path: Path) -> Path:
    (tmp_path / CODEX).mkdir(parents=True)
    for name in ("AGENTS.md", "config.toml"):
        shutil.copyfile(REPO / CODEX / name, tmp_path / CODEX / name)
    return tmp_path


def test_copied_sources_pass(root: Path) -> None:
    assert agents.source_problems(root) == []


def test_generated_snapshots_and_agent_policies_are_retired(root: Path) -> None:
    (root / CODEX / "generated").mkdir()
    (root / CODEX / "agent-policies").mkdir()
    problems = agents.source_problems(root)
    assert any("generated Codex snapshots" in problem for problem in problems), problems
    assert any("agent-policies/ is retired" in problem for problem in problems), problems


def test_missing_contract(root: Path) -> None:
    (root / CODEX / "AGENTS.md").unlink()
    assert any("Missing AGENTS.md" in problem for problem in agents.source_problems(root))


def test_contract_budget(root: Path) -> None:
    contract = root / CODEX / "AGENTS.md"
    contract.write_text(contract.read_text(encoding="utf-8") + "x" * agents.AGENTS_MAX_BYTES, encoding="utf-8")
    assert any("below 6400 B" in problem for problem in agents.source_problems(root))


@pytest.mark.parametrize("marker", agents.AGENTS_MARKERS)
def test_each_orchestration_marker_is_required(root: Path, marker: str) -> None:
    contract = root / CODEX / "AGENTS.md"
    text = agents.normalized(contract.read_text(encoding="utf-8"))
    assert marker in text
    contract.write_text(text.replace(marker, "-"), encoding="utf-8")
    assert f"AGENTS.md missing orchestration markers: {marker}" in agents.source_problems(root)


def test_personality_none(root: Path) -> None:
    config = root / CODEX / "config.toml"
    text = config.read_text(encoding="utf-8")
    assert 'personality = "none"' in text
    config.write_text(text.replace('personality = "none"', 'personality = "pragmatic"'), encoding="utf-8")
    assert any("personality" in problem and "'pragmatic'" in problem for problem in agents.source_problems(root))
