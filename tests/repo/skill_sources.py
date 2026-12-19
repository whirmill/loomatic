"""The shared skills' selection (skills/selection.toml) for the repository's checks (#311: the installer's Python
skill_selection and codex_source_inventory they imported are the Go installer's skills and codexinv packages now).

load() reads the selection as the installer does: [skills] (name = [files]) always installed, [optional.<name>]
(component, files) where its component is installed. selected_skill_dirs() is the source view the checks validate
(every selected skill's directory, sorted by name; optional: only those optional ones); installed_skill_names() asks
the installer which ones a home has (`installer/sync codex-source-inventory --home HOME`, the live checks only).
Standard library only: the CLIs beside it import it.
"""
from __future__ import annotations

import json
import subprocess
import tomllib
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SELECTION = "skills/selection.toml"


@dataclass(frozen=True)
class Selection:
    skills: dict[str, tuple[str, ...]]  # always installed: name -> files
    optional: dict[str, tuple[str, tuple[str, ...]]]  # name -> (component, files)

    def every(self) -> list[str]:
        return [*self.skills, *self.optional]


def _files(entry: object) -> tuple[str, ...]:
    return tuple(item if isinstance(item, str) else item["path"] for item in entry)  # type: ignore[union-attr]


def load(repo: Path = ROOT) -> Selection:
    data = tomllib.loads((repo / SELECTION).read_text(encoding="utf-8"))
    skills = {name: _files(files) for name, files in data["skills"].items()}
    optional = {name: (entry["component"], _files(entry.get("files", [])))
                for name, entry in data.get("optional", {}).items()}
    return Selection(skills, optional)


def selected_skill_dirs(repo: Path = ROOT, optional: Iterable[str] | None = None) -> list[Path]:
    """The selected skills' source directories, sorted by name; optional: the enabled optional skills (None: every
    one). A selected skill without its directory is an error, as the installer's inventory reports it."""
    selection = load(repo)
    names = selection.every()
    missing = sorted(name for name in names if not (repo / "skills" / name).is_dir())
    if missing:
        raise ValueError(f"skills/selection.toml references missing skills: {', '.join(missing)}")
    enabled = set(selection.optional) if optional is None else set(optional)
    return [repo / "skills" / name for name in sorted(names) if name not in selection.optional or name in enabled]


def installed_skill_names(repo: Path, home: Path) -> list[str]:
    """The shared skills a sync installs into home (its enabled optional ones), from the installer itself."""
    result = subprocess.run([str(repo / "installer/sync"), "codex-source-inventory", "--home", str(home)],
                            capture_output=True, text=True, check=True, stdin=subprocess.DEVNULL)
    return list(json.loads(result.stdout)["runtime_skills"])
