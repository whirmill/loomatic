#!/usr/bin/env python3
from __future__ import annotations

import argparse
import json
from collections.abc import Iterable
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import tomllib

import skill_selection


class InventoryError(RuntimeError):
    pass


def repo_root() -> Path:
    return Path(__file__).resolve().parents[1]


def load_toml(path: Path) -> dict[str, Any]:
    with path.open("rb") as handle:
        return tomllib.load(handle)


@dataclass
class CodexSourceInventory:
    """Memoized shared skill selection for one bootstrap/check run.

    Codex loads the shared method skills of the harness-neutral skills/ tree that skills/selection.toml selects
    (skill_selection), each skill's whole directory (its agents/ metadata included); reading the selection once
    keeps a run from observing a different one midway.
    """

    repo_root: Path
    _skill_dirs: dict[str, Path] | None = field(default=None, init=False, repr=False)
    _optional: frozenset[str] = field(default=frozenset(), init=False, repr=False)

    def _load(self) -> dict[str, Path]:
        if self._skill_dirs is None:
            try:
                selection = skill_selection.load(self.repo_root)
            except (OSError, ValueError) as error:
                raise InventoryError(f"skills/selection.toml: {error}") from error
            names = selection.every()
            sources = collect_skill_sources(self.repo_root / "skills")
            missing = sorted(set(names) - set(sources))
            if missing:
                raise InventoryError(f"skills/selection.toml references missing skills: {', '.join(missing)}")
            self._skill_dirs = {name: sources[name] for name in names}
            self._optional = frozenset(selection.optional)
        return self._skill_dirs

    def selected_skill_dirs(self, optional: Iterable[str] | None = None) -> list[Path]:
        """Source directories of the selected skills, sorted by name; optional: the enabled optional skills
        (None: every one, the source view the checks validate)."""
        dirs = self._load()
        enabled = self._optional if optional is None else self._optional & set(optional)
        return [path for name, path in sorted(dirs.items()) if name not in self._optional or name in enabled]

    def selected_skill_names(self, optional: Iterable[str] | None = None) -> list[str]:
        return [path.name for path in self.selected_skill_dirs(optional)]


def collect_skill_sources(skills_root: Path) -> dict[str, Path]:
    if not skills_root.is_dir():
        return {}
    return {path.name: path for path in sorted(skills_root.iterdir()) if path.is_dir()}


def selected_skill_dirs(repo_root: Path) -> list[Path]:
    return CodexSourceInventory(repo_root).selected_skill_dirs()


def selected_skill_names(repo_root: Path) -> list[str]:
    return CodexSourceInventory(repo_root).selected_skill_names()


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="List the shared skills Codex gets (skills/selection.toml)."
    )
    parser.add_argument("--repo-root", type=Path, default=repo_root())
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    root = args.repo_root.resolve()
    payload = {
        "runtime_skills": selected_skill_names(root),
    }
    print(json.dumps(payload, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
