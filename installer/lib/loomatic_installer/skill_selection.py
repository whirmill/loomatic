#!/usr/bin/env python3
"""The one shared skill selection (skills/selection.toml) every harness installs from the skills/ tree.

[skills] maps each always-installed method skill to its exact source files (each list names SKILL.md).
A file is a path inside skills/<skill>/, or (the external-source form, the skill assembly of #174) an inline table
`{ path = "<inside the skill>", source = "tools/<...>" }`: the skill's installed file at path comes from that
repository file under tools/ (SKILL.md never does). Every harness installs the assembled skill; Codex mirrors the
skill's directory with its external files added (assembled()).
[optional.<skill>] gates a skill on an opt-in component: `component` names it and `files` lists the files. Such a
skill is installed only where its component is installed: selected in the current bootstrap run, or its
installed marker (~/.local/state/loomatic/<component>.installed) or install record entry exists in the home (the
record also shows it through a former name, renamed_from, or the dependencies it adopts, adopts_dependencies),
unless the record lists it under go_skipped (GO_SKIPPED: recorded by a run that could not build its Go commands on a
home that did not have it, so no skill without its command until a run builds them). Elsewhere a harness sync retires an exact managed copy (into the bootstrap backup) and keeps an edited one.
"""
from __future__ import annotations

import json
import os
import tomllib
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from bootstrap_manifest import recorded_components
from harness.registry import HARNESSES
from loomatic_paths import INSTALL_RECORD, STATE

SELECTION = "skills/selection.toml"
MANIFEST = "installer/manifest.toml"
# Where each harness that copies exact files keeps the shared skills (Codex mirrors whole directories under a
# receipt, ~/.codex/skills/.loomatic-managed.json, and retires an unselected one itself: exact_copy over assembled).
TARGETS = {harness.key: harness.skills for harness in HARNESSES if harness.skills is not None}
# The one repository root an external source may name (a tool's own sources).
EXTERNAL_ROOT = "tools"
# The install record's list of components recorded while their Go commands were skipped on a home that did not
# have them (bootstrap_app.gobuild.go_unready): they bring no optional skill until a run builds their commands.
GO_SKIPPED = "go_skipped"


@dataclass(frozen=True)
class Selection:
    skills: dict[str, tuple[str, ...]]  # always installed
    optional: dict[str, tuple[str, tuple[str, ...]]]  # skill -> (component, files)
    sources: dict[str, dict[str, str]] = field(default_factory=dict)  # skill -> {file: its external source}

    def files(self, name: str) -> tuple[str, ...]:
        return self.skills[name] if name in self.skills else self.optional[name][1]

    def source(self, repo: Path, name: str, relative: str) -> Path:
        """Where the skill's file comes from: its external source, else skills/<name>/<relative>."""
        external = self.sources.get(name, {}).get(relative)
        if external is None:
            return repo / "skills" / name / relative
        # Resolved when used, not only checked as text: a symlink must not lead outside tools/, and the source must
        # be a file, so every harness's sync refuses the same bad mapping the same way.
        real = (repo / external).resolve()
        if not real.is_relative_to((repo / EXTERNAL_ROOT).resolve()) or not real.is_file():
            raise ValueError(f"Invalid skill selection source for {name}: {external!r} is not a file under "
                             f"{EXTERNAL_ROOT}/")
        return repo / external

    def every(self) -> list[str]:
        """Every skill a harness may install, always-installed first."""
        return [*self.skills, *self.optional]


def _relative(item: object) -> bool:
    parts = item.split("/") if isinstance(item, str) else []
    return bool(parts) and not item.startswith("/") and not any(part in {"", ".", ".."} for part in parts)


def _files(value: object, where: str) -> tuple[tuple[str, ...], dict[str, str]]:
    """The skill's files and the external source of each file that has one."""
    if not isinstance(value, list):
        raise ValueError(f"Invalid skill selection: {where} must list SKILL.md and each file once")
    files: list[object] = []
    sources: dict[str, str] = {}
    for item in value:
        if not isinstance(item, dict):
            files.append(item)
            continue
        if set(item) != {"path", "source"}:
            raise ValueError(f"Invalid skill selection entry in {where}: {item!r} (an external source is "
                             "{ path = ..., source = ... })")
        path, source = item["path"], item["source"]
        if not _relative(source) or source.split("/")[0] != EXTERNAL_ROOT or source.count("/") < 1:
            raise ValueError(f"Invalid skill selection source in {where}: {source!r} is not a file under "
                             f"{EXTERNAL_ROOT}/")
        if path == "SKILL.md":
            raise ValueError(f"Invalid skill selection source in {where}: SKILL.md comes from the skill's directory")
        files.append(path)
        if isinstance(path, str):
            sources[path] = source
    paths: list[str] = []
    for item in files:
        if not isinstance(item, str) or not _relative(item):
            raise ValueError(f"Invalid skill selection path in {where}: {item!r}")
        paths.append(item)
    if "SKILL.md" not in paths or len(set(paths)) != len(paths):
        raise ValueError(f"Invalid skill selection: {where} must list SKILL.md and each file once")
    return tuple(paths), sources


def _name(value: str) -> str:
    if not value or "/" in value or value in {".", ".."}:
        raise ValueError(f"Invalid skill name in the skill selection: {value!r}")
    return value


def load(repo: Path) -> Selection:
    data = tomllib.loads((repo / SELECTION).read_text())
    if not set(data) <= {"skills", "optional"} or not isinstance(data.get("skills"), dict):
        raise ValueError("Invalid skill selection sections: [skills] and optional [optional.<skill>] only")
    sources: dict[str, dict[str, str]] = {}
    skills: dict[str, tuple[str, ...]] = {}
    for name, files in data["skills"].items():
        skills[_name(name)], external = _files(files, f"skills.{name}")
        if external:
            sources[name] = external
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
        files, external = _files(entry["files"], f"optional.{name}")
        optional[_name(name)] = (entry["component"], files)
        if external:
            sources[name] = external
    return Selection(skills, optional, sources)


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


def go_skipped(home: Path) -> set[str]:
    """The components the home's install record lists under GO_SKIPPED: recorded without their Go commands, which
    no run has built since."""
    try:
        record = json.loads((home / INSTALL_RECORD).read_text())
    except (OSError, ValueError):
        return set()
    listed = record.get(GO_SKIPPED) if isinstance(record, dict) else None
    return {item for item in listed or [] if isinstance(item, str)} if isinstance(listed, list) else set()


def enabled_optional(repo: Path, home: Path, components: Iterable[str] = (), without: Iterable[str] = ()) -> set[str]:
    """The optional skills whose component this run selects or this home has installed. A component the home has
    only without its Go commands (go_skipped), or one in without (this run cannot build its Go commands and the home
    did not have it: its marker may be written mid-run), counts only when this run selects it."""
    run = set(components)
    off = set(without) | go_skipped(home)
    known = manifest(repo)
    return {name for name, (component, _) in load(repo).optional.items()
            if component in run or (component not in off and component_installed(home, component, known))}


def selected(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[str, tuple[str, ...]]]:
    """(skill, files) for this home: every always-installed skill, then the enabled optional ones (optional=None:
    the ones the home has installed)."""
    selection = load(repo)
    enabled = enabled_optional(repo, home) if optional is None else set(optional)
    return [*selection.skills.items(), *((name, files) for name, (_, files) in selection.optional.items()
                                         if name in enabled)]


def whitelist(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[str, Path, Path]]:
    """(skill, relative file, its source) triples, as selected() orders them: the source is the file's external
    source (the skill assembly) or skills/<skill>/<file>."""
    selection = load(repo)
    return [(name, Path(item), selection.source(repo, name, item))
            for name, files in selected(repo, home, optional) for item in files]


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
        sources = {item: selection.source(repo, name, item) for item in files}
        (exact if exact_copy(home, target, sources) else modified).append(target)
    return exact, modified


def tree_files(source: Path) -> tuple[str, ...]:
    """Every file under a skill's source directory (relative, sorted), without Python caches: what Codex, which
    mirrors whole skill directories, installs from it."""
    return tuple(sorted(path.relative_to(source).as_posix() for path in source.rglob("*")
                        if (path.is_symlink() or not path.is_dir())
                        and "__pycache__" not in path.relative_to(source).parts and path.suffix != ".pyc"))


def assembled(repo: Path, name: str) -> dict[str, Path]:
    """What Codex, which mirrors whole skill directories, installs for a skill: every file of skills/<name>
    (tree_files) and each external source of the selection at its path inside the skill. A path both in the
    directory and mapped from an external source is refused."""
    root = repo / "skills" / name
    files = {item: root / item for item in tree_files(root)}
    for item, source in load(repo).sources.get(name, {}).items():
        if item in files:
            raise ValueError(f"Invalid skill selection: {name}/{item} is both in skills/{name} and mapped from "
                             f"{source}")
        files[item] = repo / source
    return dict(sorted(files.items()))


def exact_copy(home: Path, target: Path, sources: Mapping[str, Path]) -> bool:
    """The target holds exactly these files (relative path -> its source), with their sources' content, and
    nothing else, no symlink."""
    files = tuple(sources)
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
    return all(not (target / item).is_symlink() and (target / item).is_file() and sources[item].is_file()
               and (target / item).read_bytes() == sources[item].read_bytes() for item in files)
