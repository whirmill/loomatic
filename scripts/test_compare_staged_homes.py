"""compare_staged_homes.py's comparison, on two hand-made homes (no install runs): each side's own source and home
paths compare equal, the install record and backups are left out, and a changed content, executable bit, link target
or a path on one side only is reported."""
from __future__ import annotations

from pathlib import Path

import compare_staged_homes as staged


def side(root: Path, name: str) -> tuple[Path, Path]:
    source, home = root / name / "src", root / name / "home"
    (source / "skills").mkdir(parents=True)
    (home / ".local/bin").mkdir(parents=True)
    (home / ".local/state/loomatic/backups/run").mkdir(parents=True)
    (home / ".local/state/loomatic/installed.json").write_text(f'{{"run": "{name}"}}\n')
    (home / ".local/state/loomatic/backups/run/old").write_text(name)
    (home / ".config").mkdir()
    (home / ".config/tool.toml").write_text(f'home = "{home}"\nsource = "{source}"\n')
    (home / ".local/bin/tool").write_text("#!/bin/sh\n")
    (home / ".local/bin/tool").chmod(0o755)
    (home / "skills").symlink_to(source / "skills")
    return source, home


def snapshots(tmp_path: Path) -> tuple[Path, Path]:
    return side(tmp_path, "base")[1], side(tmp_path, "head")[1]


def compare(tmp_path: Path) -> list[str]:
    return staged.differences(staged.snapshot(tmp_path / "base/home", tmp_path / "base/src"),
                              staged.snapshot(tmp_path / "head/home", tmp_path / "head/src"))


def test_equal_homes_compare_equal_whatever_their_paths_and_run(tmp_path: Path) -> None:
    snapshots(tmp_path)
    found = staged.snapshot(tmp_path / "base/home", tmp_path / "base/src")
    assert found["skills"] == ("link", "<SRC>/skills")
    assert ".local/state/loomatic/installed.json" not in found
    assert not any(path.startswith(".local/state/loomatic/backups") for path in found)
    assert compare(tmp_path) == []


def test_every_kind_of_change_is_reported(tmp_path: Path) -> None:
    _, head = snapshots(tmp_path)
    (head / ".config/tool.toml").write_text("changed\n")
    (head / ".local/bin/tool").chmod(0o644)
    (head / "skills").unlink()
    (head / "skills").symlink_to(tmp_path / "elsewhere")
    (head / ".config/new").write_text("x")
    (tmp_path / "base/home/.config/gone").write_text("x")
    lines = compare(tmp_path)
    assert [line.split(" (")[0] for line in lines] == [
        "only in base: .config/gone",
        "only in head: .config/new",
        "differs: .config/tool.toml",
        "differs: .local/bin/tool",
        "differs: skills",
    ], lines
