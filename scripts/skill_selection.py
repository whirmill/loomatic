#!/usr/bin/env python3
"""The one shared skill selection (skills/selection.toml) every harness installs from the skills/ tree.

[skills] maps each always-installed method skill to its exact source files (each list names SKILL.md).
[optional.<skill>] gates a skill on an opt-in component: `component` names it and `files` lists the files. Such a
skill is installed only where its component is installed: selected in the current bootstrap run, or its
installed marker (~/.local/state/loomatic/<component>.installed) or install record entry exists in the home (the
record also shows it through a former name, renamed_from, or the dependencies it adopts, adopts_dependencies).
Elsewhere a harness sync retires an exact managed copy (into the bootstrap backup) and keeps an edited one.
"""
from __future__ import annotations

import json
import os
import tomllib
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from bootstrap_manifest import recorded_components
from loomatic_paths import INSTALL_RECORD, STATE

SELECTION = "skills/selection.toml"
MANIFEST = "config/bootstrap.toml"
# Where each harness that copies exact files keeps the shared skills (Codex mirrors whole directories under a
# receipt, ~/.codex/skills/.loomatic-managed.json, and retires an unselected one itself: exact_copy over tree_files).
TARGETS = {"pi": ".pi/agent/skills", "claude": ".claude/skills", "antigravity": ".gemini/config/skills"}


@dataclass(frozen=True)
class Selection:
    skills: dict[str, tuple[str, ...]]  # always installed
    optional: dict[str, tuple[str, tuple[str, ...]]]  # skill -> (component, files)

    def files(self, name: str) -> tuple[str, ...]:
        return self.skills[name] if name in self.skills else self.optional[name][1]

    def every(self) -> list[str]:
        """Every skill a harness may install, always-installed first."""
        return [*self.skills, *self.optional]


def _files(value: object, where: str) -> tuple[str, ...]:
    if not isinstance(value, list) or "SKILL.md" not in value or len(set(value)) != len(value):
        raise ValueError(f"Invalid skill selection: {where} must list SKILL.md and each file once")
    for item in value:
        parts = item.split("/") if isinstance(item, str) else []
        if not parts or item.startswith("/") or any(part in {"", ".", ".."} for part in parts):
            raise ValueError(f"Invalid skill selection path in {where}: {item!r}")
    return tuple(value)


def _name(value: str) -> str:
    if not value or "/" in value or value in {".", ".."}:
        raise ValueError(f"Invalid skill name in the skill selection: {value!r}")
    return value


def load(repo: Path) -> Selection:
    data = tomllib.loads((repo / SELECTION).read_text())
    if not set(data) <= {"skills", "optional"} or not isinstance(data.get("skills"), dict):
        raise ValueError("Invalid skill selection sections: [skills] and optional [optional.<skill>] only")
    skills = {_name(name): _files(files, f"skills.{name}") for name, files in data["skills"].items()}
    raw_optional = data.get("optional", {})
    if not isinstance(raw_optional, dict):
        raise ValueError("Invalid skill selection section optional: must be a table of [optional.<skill>]")
    optional: dict[str, tuple[str, tuple[str, ...]]] = {}
    for name, entry in raw_optional.items():
        if not isinstance(entry, dict) or set(entry) != {"component", "files"} or not isinstance(entry["component"], str) \
                or not entry["component"]:
            raise ValueError(f"Invalid skill selection entry optional.{name}: needs component and files only")
        if name in skills:
            raise ValueError(f"Skill {name} is both always installed and optional")
        optional[_name(name)] = (entry["component"], _files(entry["files"], f"optional.{name}"))
    return Selection(skills, optional)


def manifest(repo: Path) -> dict[str, Any]:
    """The repository's bootstrap manifest ({} when it has none): renamed_from and adopts_dependencies decide
    whether a home has a component."""
    try:
        text = (repo / MANIFEST).read_text()
    except FileNotFoundError:
        return {}
    return tomllib.loads(text)


def component_installed(home: Path, component: str, known: dict[str, Any] | None = None) -> bool:
    """The component's installed marker (or a former name's, renamed_from) exists, or the last install's record
    shows it (bootstrap_manifest.recorded_components: named, by a former name too, or adopted from the
    dependencies it lists). known: the manifest (default: none, so only the name and its own marker count)."""
    known = known or {}
    config = known.get("components", {}).get(component, {})
    names = [component, *(config.get("renamed_from") or [])]
    if any(os.path.lexists(home / STATE / f"{name}.installed") for name in names):
        return True
    try:
        record = json.loads((home / INSTALL_RECORD).read_text())
    except (OSError, ValueError):
        return False
    return isinstance(record, dict) and component in recorded_components(known, record)


def enabled_optional(repo: Path, home: Path, components: Iterable[str] = ()) -> set[str]:
    """The optional skills whose component this run selects or this home has installed."""
    run = set(components)
    known = manifest(repo)
    return {name for name, (component, _) in load(repo).optional.items()
            if component in run or component_installed(home, component, known)}


def selected(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[str, tuple[str, ...]]]:
    """(skill, files) for this home: every always-installed skill, then the enabled optional ones (optional=None:
    the ones the home has installed)."""
    selection = load(repo)
    enabled = enabled_optional(repo, home) if optional is None else set(optional)
    return [*selection.skills.items(), *((name, files) for name, (_, files) in selection.optional.items()
                                         if name in enabled)]


def whitelist(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[str, Path]]:
    """(skill, relative file) pairs, as selected() orders them."""
    return [(name, Path(item)) for name, files in selected(repo, home, optional) for item in files]


def optional_targets(repo: Path, home: Path, harness: str) -> list[Path]:
    """The harness's directory of every optional skill: the paths a sync may write or retire."""
    return [home / TARGETS[harness] / name for name in load(repo).optional]


def unselected_copies(repo: Path, home: Path, harness: str,
                      optional: Iterable[str] | None = None) -> tuple[list[Path], list[Path]]:
    """The harness's copies of optional skills that are not enabled, split into exact managed copies (the
    selected files with the repository's content, nothing else, no symlink) and modified ones."""
    selection = load(repo)
    enabled = enabled_optional(repo, home) if optional is None else set(optional)
    exact: list[Path] = []
    modified: list[Path] = []
    for name, (_, files) in selection.optional.items():
        target = home / TARGETS[harness] / name
        if name in enabled or (not target.exists() and not target.is_symlink()):
            continue
        source = repo / "skills" / name
        (exact if exact_copy(home, target, source, files) else modified).append(target)
    return exact, modified


def tree_files(source: Path) -> tuple[str, ...]:
    """Every file under a skill's source directory (relative, sorted), without Python caches: what Codex, which
    mirrors whole skill directories, installs from it."""
    return tuple(sorted(path.relative_to(source).as_posix() for path in source.rglob("*")
                        if (path.is_symlink() or not path.is_dir())
                        and "__pycache__" not in path.relative_to(source).parts and path.suffix != ".pyc"))


def exact_copy(home: Path, target: Path, source: Path, files: tuple[str, ...]) -> bool:
    linked = any(parent.is_symlink() for parent in target.parents if parent.is_relative_to(home) and parent != home)
    if linked or target.is_symlink() or not target.is_dir():
        return False
    present = {path.relative_to(target).as_posix() for path in target.rglob("*") if path.is_symlink() or not path.is_dir()}
    if present != set(files):
        return False
    dirs = {path.relative_to(target).as_posix() for path in target.rglob("*") if path.is_dir() and not path.is_symlink()}
    expected_dirs = {parent.as_posix() for item in files for parent in Path(item).parents if parent != Path(".")}
    if dirs != expected_dirs:
        return False
    return all(not (target / item).is_symlink() and (target / item).is_file() and (source / item).is_file()
               and (target / item).read_bytes() == (source / item).read_bytes() for item in files)
