"""Install profiles (installer/profiles/<name>.toml): what an install may select and whether it runs package steps.

full selects the manifest's platform defaults and runs the package steps on explicit installs; a profile with a
components list (access-only) syncs exactly those, runs no package step (no package list, dependency install, fetch
or root command) and names its manual prerequisites. A profile may name its multiplexer backend (mux_backend: the
owner's selection for its machines, not a built-in default; access-only: rex): an install it selects defaults for
brings that backend's component when nothing else tells the machine one, and `sync.py verify` probes only that backend
on its homes. The install record keeps the profile, so later installs without --profile reapply it."""
from __future__ import annotations

import os
import re
import shutil
import tomllib
from dataclasses import dataclass
from pathlib import Path
from typing import Any

PROFILES = "installer/profiles"
DEFAULT_PROFILE = "full"
RECORD_KEY = "profile"
_NAME = re.compile(r"[a-z][a-z0-9-]*")
_KEYS = {"description", "components", "package_steps", "manual", "mux_backend"}
MUX_BACKENDS = ("rex", "herdr")  # the backends a profile may name: overlay.MUX_BACKENDS, each a component's name
_MANUAL_KEYS = {"name", "commands", "step"}


@dataclass(frozen=True)
class ManualStep:
    """A manual prerequisite of a profile: present when one of commands is in ~/.local/bin or on PATH."""
    name: str
    commands: tuple[str, ...]
    step: str  # where its documented command is (docs/bootstrap.md and the section)


@dataclass(frozen=True)
class Profile:
    name: str
    description: str
    components: tuple[str, ...] | None  # None: the manifest's platform defaults, any component selectable
    package_steps: bool                 # False: no package list, dependency install, fetch or root command
    manual: tuple[ManualStep, ...] = ()
    mux_backend: str | None = None      # its machines' multiplexer backend (rex or herdr); None: the machine's choice

    @property
    def restricted(self) -> bool:
        return self.components is not None


def profile_names(repo_root: Path) -> list[str]:
    return sorted(path.stem for path in (repo_root / PROFILES).glob("*.toml"))


# full without its file: a tree with no installer/profiles (a test's fixture tree) installs as it did before profiles
# (the checkout's full.toml says the same, tested).
FULL = Profile(DEFAULT_PROFILE, "Every component.", None, True)


def load_profile(repo_root: Path, name: str, manifest: dict[str, Any]) -> Profile:
    """Profile name, validated against the manifest's components; ValueError names what is wrong."""
    names = profile_names(repo_root)
    if name == DEFAULT_PROFILE and not (repo_root / PROFILES).is_dir():
        return FULL
    if name not in names:
        raise ValueError(f"unknown profile {name!r} (profiles: {', '.join(names) or 'none'}; {PROFILES})")
    where = f"{PROFILES}/{name}.toml"
    try:
        data = tomllib.loads((repo_root / where).read_text(encoding="utf-8"))
    except (OSError, UnicodeError, tomllib.TOMLDecodeError) as error:
        raise ValueError(f"{where}: unreadable: {error}") from error
    return parse_profile(name, data, manifest, where)


def parse_profile(name: str, data: dict[str, Any], manifest: dict[str, Any], where: str) -> Profile:
    if not _NAME.fullmatch(name):
        raise ValueError(f"{where}: a profile name is lowercase letters, digits and dashes")
    if unknown := sorted(set(data) - _KEYS):
        raise ValueError(f"{where}: unknown keys {', '.join(unknown)}")
    description, package_steps = data.get("description"), data.get("package_steps")
    if not (isinstance(description, str) and description.strip()):
        raise ValueError(f"{where}: description must be a non-empty string")
    if not isinstance(package_steps, bool):
        raise ValueError(f"{where}: package_steps must be true or false")
    components = data.get("components")
    if components is not None:
        known = manifest.get("components", {})
        if not (isinstance(components, list) and components and all(isinstance(c, str) for c in components)
                and len(set(components)) == len(components)):
            raise ValueError(f"{where}: components must be a non-empty list of distinct component names")
        if missing := [c for c in components if c not in known]:
            raise ValueError(f"{where}: unknown components {', '.join(missing)}")
        if kinds := [c for c in components if known[c].get("kind") == "dependencies" and not package_steps]:
            raise ValueError(f"{where}: {', '.join(kinds)} install packages only, which package_steps = false never runs")
        components = tuple(components)
    elif not package_steps:
        raise ValueError(f"{where}: a profile without package steps lists its components")
    manual = data.get("manual", [])
    if not isinstance(manual, list):
        raise ValueError(f"{where}: manual must be a list of [[manual]] tables")
    steps = []
    for entry in manual:
        if not (isinstance(entry, dict) and set(entry) == _MANUAL_KEYS):
            raise ValueError(f"{where}: each [[manual]] has exactly name, commands and step")
        commands = entry["commands"]
        if not (isinstance(entry["name"], str) and entry["name"] and isinstance(entry["step"], str) and entry["step"]
                and isinstance(commands, list) and commands
                and all(isinstance(c, str) and c and "/" not in c for c in commands)):
            raise ValueError(f"{where}: [[manual]] {entry.get('name')!r}: name, step and command names (no path)")
        steps.append(ManualStep(entry["name"], tuple(commands), entry["step"]))
    mux_backend = data.get("mux_backend")
    if mux_backend is not None and (mux_backend not in MUX_BACKENDS or mux_backend not in manifest.get("components", {})):
        raise ValueError(f"{where}: mux_backend must be one of {', '.join(MUX_BACKENDS)} (a manifest component)")
    if mux_backend is not None and (other := [step.name for step in steps for backend in MUX_BACKENDS
                                              if backend != mux_backend and backend in step.commands]):
        raise ValueError(f"{where}: mux_backend is {mux_backend}, but [[manual]] {', '.join(other)} names the other "
                         "backend (one backend per machine)")
    return Profile(name, description.strip(), components, package_steps, tuple(steps), mux_backend)


def missing_manual_steps(profile: Profile, home: Path) -> list[ManualStep]:
    """The profile's manual prerequisites this home lacks: none of their commands in ~/.local/bin or on PATH."""
    def present(command: str) -> bool:
        local = home / ".local/bin" / command
        return (local.is_file() and os.access(local, os.X_OK)) or shutil.which(command) is not None
    return [step for step in profile.manual if not any(present(command) for command in step.commands)]
