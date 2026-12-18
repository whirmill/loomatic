"""The Codex skill sources: no retired skill tree or manifest, every workflow skill selected with a matching name and
no stale sub-agent wording, and the baseline turning off the bundled .system skills by name. The installed-runtime
checks (layout, prompt discovery, budget) stay in check_codex_skills.py without --source-only."""
from __future__ import annotations

import tomllib
from pathlib import Path

import pytest

import check_codex_skills as skills

REPO = Path(__file__).resolve().parents[2]


def test_repository_skill_sources_hold() -> None:
    assert skills.source_problems(REPO) == []


@pytest.mark.parametrize(("relative", "message"), skills.RETIRED_PATHS, ids=[path for path, _ in skills.RETIRED_PATHS])
def test_retired_paths_must_not_return(tmp_path: Path, relative: str, message: str) -> None:
    root = tmp_path / "repo"
    (root / relative).mkdir(parents=True)
    assert skills.retired_path_problems(root) == [f"{message}: {root / relative}"]


def test_retired_paths_are_absent_from_the_repository() -> None:
    assert skills.retired_path_problems(REPO) == []


def test_workflow_skills_are_selected() -> None:
    selected = {path.name for path in skills.selected_skill_dirs(REPO)}
    assert sorted(skills.WORKFLOW_SKILLS - selected) == []


def test_baseline_turns_off_the_system_skills() -> None:
    with (REPO / "dotfiles/codex/.codex/config.toml").open("rb") as handle:
        disabled = skills.disabled_skill_names(tomllib.load(handle))
    assert sorted(set(skills.DISABLED_SYSTEM_SKILLS) - disabled) == []


def test_disabled_skill_names_last_entry_wins_and_ignores_path_selectors() -> None:
    config = {"skills": {"config": [
        {"name": "alpha", "enabled": False},
        {"name": "beta", "enabled": False},
        {"name": "beta", "enabled": True},
        {"path": "/x/SKILL.md", "name": "gamma", "enabled": False},
        {"name": "delta", "enabled": "no"},
    ]}}
    assert skills.disabled_skill_names(config) == {"alpha"}
    assert skills.disabled_skill_names({"skills": {"config": "bad"}}) == set()


def test_orchestrating_skill_name_and_stale_wording(tmp_path: Path) -> None:
    source = tmp_path / "review"
    source.mkdir()
    assert skills.orchestrating_skill_problems(source) == ["Missing source SKILL.md for orchestrating skill: review"]
    (source / "SKILL.md").write_text("---\nname: review\n---\nPlain method.\n", encoding="utf-8")
    assert skills.orchestrating_skill_problems(source) == []
    for marker in skills.STALE_ORCHESTRATION_MARKERS:
        (source / "SKILL.md").write_text(f"---\nname: reviewer\n---\n{marker}\n", encoding="utf-8")
        assert skills.orchestrating_skill_problems(source) == [
            "review: frontmatter name must match directory name, got 'reviewer'",
            f"review: stale sub-agent orchestration wording: {marker}",
        ]
