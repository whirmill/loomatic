"""Every piece of third-party material carries its licence and notice.

The shared skills adapted from upstream need their licence and NOTICE files and a THIRD_PARTY_NOTICES.md row; every
file modified from an Apache-2.0 upstream carries a change notice in the file itself (section 4(b)).
"""
from __future__ import annotations

import shutil
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[2]
NOTICES = "THIRD_PARTY_NOTICES.md"
SHARED_NOTICES = {
    "skills/frontend-design": ("LICENSE.txt", "NOTICE"),
    "skills/modern-python": ("NOTICE",),
}
# Shared files modified from an Apache-2.0 upstream.
SHARED_APACHE_MODIFIED = ("skills/frontend-design/SKILL.md",)
CHANGE_NOTICE = "Modified by the Loomatic project (https://github.com/whirmill/loomatic)"
NOTICE_PREFIXES = ("<!--", "#")


def change_notice_problem(path: Path) -> str | None:
    """None when path opens with a prominent change notice, else what is wrong.

    The notice is the first non-empty line after any YAML frontmatter or shebang: an HTML comment in Markdown, a #
    comment elsewhere, naming CHANGE_NOTICE.
    """
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeDecodeError) as error:
        return f"unreadable: {error}"
    index = 0
    if lines and lines[0] == "---":
        closing = next((number for number in range(1, len(lines)) if lines[number] == "---"), None)
        if closing is None:
            return "unterminated YAML frontmatter"
        index = closing + 1
    elif lines and lines[0].startswith("#!"):
        index = 1
    while index < len(lines) and not lines[index].strip():
        index += 1
    first = lines[index] if index < len(lines) else ""
    if not (first.startswith(NOTICE_PREFIXES) and CHANGE_NOTICE in first):
        return f"no '{CHANGE_NOTICE}' change notice at the top (Apache-2.0 section 4(b))"
    return None


def problems(root: Path) -> list[str]:
    notices_path = root / NOTICES
    if not notices_path.is_file():
        return [f"{NOTICES} is missing"]
    notices = notices_path.read_text(encoding="utf-8")
    found: list[str] = []
    for directory, files in SHARED_NOTICES.items():
        for file_name in files:
            if not (root / directory / file_name).is_file():
                found.append(f"{directory}/{file_name} is missing")
        if f"`{directory}/" not in notices:
            found.append(f"{directory}: no row in {NOTICES}")
    for relative in SHARED_APACHE_MODIFIED:
        problem = change_notice_problem(root / relative)
        if problem:
            found.append(f"{relative}: {problem}")
    return found


def test_repository_third_party_material_is_complete() -> None:
    assert problems(REPO) == []


@pytest.fixture
def root(tmp_path: Path) -> Path:
    paths = [NOTICES, *SHARED_APACHE_MODIFIED,
             *(f"{directory}/{name}" for directory, names in SHARED_NOTICES.items() for name in names)]
    for relative in paths:
        (tmp_path / relative).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(REPO / relative, tmp_path / relative)
    return tmp_path


def test_copied_material_passes(root: Path) -> None:
    assert problems(root) == []


def test_missing_notices_file(root: Path) -> None:
    (root / NOTICES).unlink()
    assert problems(root) == [f"{NOTICES} is missing"]


@pytest.mark.parametrize("relative", [f"{directory}/{name}" for directory, names in SHARED_NOTICES.items()
                                      for name in names])
def test_missing_licence_or_notice_file(root: Path, relative: str) -> None:
    (root / relative).unlink()
    assert problems(root) == [f"{relative} is missing"]


@pytest.mark.parametrize("directory", SHARED_NOTICES)
def test_missing_notices_row(root: Path, directory: str) -> None:
    notices = root / NOTICES
    notices.write_text(notices.read_text(encoding="utf-8").replace(f"`{directory}/", "`elsewhere/"), encoding="utf-8")
    assert problems(root) == [f"{directory}: no row in {NOTICES}"]


@pytest.mark.parametrize(("text", "expected"), (
    (f"---\nname: x\n---\n\n<!-- {CHANGE_NOTICE} -->\nbody\n", None),
    (f"#!/bin/sh\n# {CHANGE_NOTICE}\n", None),
    (f"# {CHANGE_NOTICE}\n", None),
    ("---\nname: x\n", "unterminated YAML frontmatter"),
    ("---\nname: x\n---\nbody\n<!-- " + CHANGE_NOTICE + " -->\n", "change notice at the top"),
    (f"{CHANGE_NOTICE}\n", "change notice at the top"),
    ("", "change notice at the top"),
))
def test_change_notice_placement(tmp_path: Path, text: str, expected: str | None) -> None:
    path = tmp_path / "SKILL.md"
    path.write_text(text, encoding="utf-8")
    problem = change_notice_problem(path)
    if expected is None:
        assert problem is None
    else:
        assert problem is not None and expected in problem
