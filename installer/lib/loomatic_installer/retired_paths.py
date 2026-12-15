#!/usr/bin/env python3
"""One fingerprint retirement manifest for every bootstrap component.

installer/legacy/retired-paths.json maps a component name (claude, codex, pi, ...) to
"~/"-relative targets that component formerly installed. A file lists the
SHA-256 of each formerly managed revision; a directory maps every relative file
to its SHA-256, or to the list of its formerly managed revisions' SHA-256. A
directory whose file set changed over its revisions lists one such map per file
set; any of them may match. Only an exact copy is retired (moved into the bootstrap backup);
anything else stays where it is and is reported. A retired pinned release directory under ~/.local/share
takes along the ~/.local/bin symbolic links that point into it (they would dangle without it).
"""
from __future__ import annotations

import hashlib
import json
import os
import re
from pathlib import Path
from typing import Any

from harness_config import ENV_PYTHON_SHEBANG, INSTALLED_LAUNCHER_LINE

MANIFEST = "installer/legacy/retired-paths.json"


def load(repo: Path) -> dict[str, dict[str, Any]]:
    path = repo / MANIFEST
    if not path.exists():
        return {}
    value = json.loads(path.read_text())
    if not isinstance(value, dict) or not all(isinstance(entries, dict) for entries in value.values()):
        raise ValueError("Retired path manifest must map component names to objects")
    return value


def target(home: Path, relative: str) -> Path:
    parts = relative[2:].split("/")
    if not relative.startswith("~/") or any(part in {"", ".", ".."} for part in parts):
        raise ValueError(f"Invalid retired path: {relative}")
    return home.joinpath(*parts)


def linked(home: Path, path: Path) -> bool:
    """A symlinked ancestor may point anywhere, even into the checkout."""
    return any(parent.is_symlink() for parent in path.parents if parent.is_relative_to(home) and parent != home)


def digest(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def digests(path: Path) -> set[str]:
    """digest(path), and for a launcher installed with the hooks' interpreter link as its first line
    (harness_config.installed_launcher) the digest of its repository form too: fingerprints are of sources."""
    data = path.read_bytes()
    found = {hashlib.sha256(data).hexdigest()}
    source = re.sub(INSTALLED_LAUNCHER_LINE.encode(), ENV_PYTHON_SHEBANG, data, count=1)
    if source != data:
        found.add(hashlib.sha256(source).hexdigest())
    return found


def accepted(fingerprint: Any) -> set[str]:
    """One SHA-256, or a list of the revisions it may match."""
    return {fingerprint} if isinstance(fingerprint, str) else set(fingerprint)


def matches(path: Path, fingerprint: Any) -> bool:
    if path.is_symlink():
        return False
    if isinstance(fingerprint, list) and fingerprint and all(isinstance(item, dict) for item in fingerprint):
        return any(matches(path, alternative) for alternative in fingerprint)  # one map per former file set
    if isinstance(fingerprint, dict):
        if not path.is_dir():
            return False
        files = {item.relative_to(path).as_posix(): item for item in path.rglob("*")
                 if item.is_symlink() or not item.is_dir()}
        return files.keys() == fingerprint.keys() and all(
            not item.is_symlink() and item.is_file() and digest(item) in accepted(fingerprint[name])
            for name, item in files.items())
    return path.is_file() and bool(digests(path) & accepted(fingerprint))


def bin_links(home: Path, directory: Path) -> list[Path]:
    """The symbolic links in ~/.local/bin pointing into directory, a release directory under ~/.local/share (the
    layout a pinned archive install creates); none when ~/.local/bin or an ancestor is itself a link."""
    bin_dir = home / ".local/bin"
    if not directory.is_relative_to(home / ".local/share") or linked(home, bin_dir / "-") or not bin_dir.is_dir():
        return []
    # Real paths: the link may name the home another way (/tmp or /private/tmp on macOS).
    real = Path(os.path.realpath(directory))
    found: list[Path] = []
    for entry in sorted(bin_dir.iterdir()):
        if entry.is_symlink() and Path(os.path.realpath(bin_dir / os.readlink(entry))).is_relative_to(real):
            found.append(entry)
    return found


def paths(repo: Path, home: Path, component: str) -> list[Path]:
    """Targets sync may move into the backup; a rollback must restore them."""
    listed = [path for path in (target(home, relative) for relative in load(repo).get(component, {}))
              if not linked(home, path)]
    return listed + [link for path in listed if path.is_dir() and not path.is_symlink()
                     for link in bin_links(home, path)]


def split(repo: Path, home: Path, component: str) -> tuple[list[Path], list[Path]]:
    """Split present targets into exact former copies and modified ones."""
    exact: list[Path] = []
    modified: list[Path] = []
    for relative, fingerprint in load(repo).get(component, {}).items():
        path = target(home, relative)
        if not path.exists() and not path.is_symlink():
            continue
        if not linked(home, path) and matches(path, fingerprint):
            exact.append(path)
            if path.is_dir():
                exact.extend(bin_links(home, path))
        else:
            modified.append(path)
    return exact, modified
