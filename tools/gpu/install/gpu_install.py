#!/usr/bin/env python3
"""Plan and apply an opt-in GPU kit component (colab-llm, vast-llm, azure-llm) from the one install spec, kits.toml.

The installer runs it for the manifest's sync_gpu_kit components: plan(repo, home, kit) lists the writes (and
removals) without touching anything, apply(writes) checks each target is still what the plan saw and writes it
atomically. Never touches a provider, a credential store or a kit's runtime state (the one secret a spec names is
copied from the environment or secrets.zsh, never logged). Replaces the three kit planners (colab_llm.py, vast_llm.py,
azure_llm.py) with the same receipts, link checks, atomic writes and additive Pi merge.
"""
from __future__ import annotations

import contextlib
import functools
import hashlib
import importlib
import json
import os
import shlex
import stat
import sys
import tomllib
from collections.abc import Callable
from dataclasses import dataclass, replace
from pathlib import Path
from types import ModuleType
from typing import Any

GPU = Path(__file__).resolve().parents[1]
SPEC_PATH = Path(__file__).resolve().parent / "kits.toml"
sys.path.insert(0, str(GPU / "lib"))
from gpu_common import (  # noqa: E402
    allow_models, fingerprint, merge_models, read_object, safe_target, write_private)
from gpu_common import configuration_lock as configuration_lock  # noqa: E402  (re-exported: bootstrap_app/install.py)
from loomatic_paths import RECEIPT_NAME  # noqa: E402
from pi_config import PACKAGE_FILES, PACKAGES_SOURCE, enable_gpu_kit, load_secrets  # noqa: E402



@functools.cache
def _spec() -> dict[str, Any]:
    """The install spec, read when first needed: importing this module (an installer preview does) reads no data."""
    return tomllib.loads(SPEC_PATH.read_text())


def __getattr__(name: str) -> Any:
    """SPEC (the parsed kits.toml) and KITS (its kit names), read lazily."""
    if name == "SPEC":
        return _spec()
    if name == "KITS":
        return tuple(_spec()["kits"])
    raise AttributeError(name)


# The GPU kits' one Pi package (pi-packages/pi-gpu): its /gpu extension and gpu-job.ts, the mux-job runner it imports
# by relative path. Every kit installs all of it and enables its extension (pi_config.enable_gpu_kit).
PACKAGE = PACKAGE_FILES["pi-gpu"]


@dataclass(frozen=True)
class Write:
    """One planned change: content written with mode, or the file removed when content is None."""
    path: Path
    content: bytes | None
    mode: int = 0o600
    previous: str | None = None


def spec(kit: str) -> dict[str, Any]:
    if kit not in _spec()["kits"]:
        raise ValueError(f"Unknown GPU kit {kit} (tools/gpu/install/kits.toml lists {', '.join(_spec()['kits'])})")
    return _spec()["kits"][kit]


def label(kit: str) -> str:
    """How the kit's messages name it (Colab, vast-llm, azure-llm)."""
    return spec(kit)["label"]


def files(kit: str) -> dict[str, tuple[str, bool]]:
    """Installed path (in the kit's code directory) -> (repository source, executable): its groups', then its own."""
    entry = spec(kit)
    result: dict[str, tuple[str, bool]] = {}
    for group in (*(_spec()["groups"][name] for name in entry.get("groups", [])), entry):
        for name, source in group.get("files", {}).items():
            result[name] = (source, name in group.get("executable", []))
    return result


def code_dir(home: Path, kit: str) -> Path:
    return home / ".local/share" / kit


def agent_dir(home: Path) -> Path:
    agent = Path(os.environ.get("PI_CODING_AGENT_DIR") or home / ".pi/agent").expanduser()
    if not agent.is_absolute() or ".." in agent.parts:
        raise ValueError("PI_CODING_AGENT_DIR must be an absolute path without '..'")
    return agent


def receipt_paths(code: Path) -> list[Path]:
    """A GPU kit's ownership receipt."""
    return [code / RECEIPT_NAME]


def read_receipt(code: Path, name: str) -> dict:
    """The receipt's file hashes."""
    hashes = read_object(code / RECEIPT_NAME).get("files", {})
    if not isinstance(hashes, dict):
        raise ValueError(f"Invalid {name} ownership receipt")
    return hashes


def receipt_writes(code: Path, hashes: dict[str, str]) -> list[Write]:
    """Write the receipt, unless it already says exactly that."""
    current = code / RECEIPT_NAME
    content = (json.dumps({"files": hashes}, indent=2, sort_keys=True) + "\n").encode()
    return [] if current.exists() and current.read_bytes() == content else [Write(current, content)]


def package_targets(agent: Path) -> list[Path]:
    """The installed files of the GPU kits' Pi package."""
    return [agent / "packages/pi-gpu" / name for name in PACKAGE]


def package_files(repo: Path, agent: Path) -> dict[str, tuple[Path, bytes, int]]:
    """Receipt name -> (target, content, mode) for the GPU kits' Pi package."""
    source = repo / PACKAGES_SOURCE / "pi-gpu"
    return {f"package/{name}": (agent / "packages/pi-gpu" / name, (source / name).read_bytes(), 0o644)
            for name in PACKAGE}


def retired(home: Path, kit: str) -> dict[str, Path]:
    """Receipt name -> installed path of what a former version of the kit installed and this one does not."""
    code, agent = code_dir(home, kit), agent_dir(home)
    return {**{f"code/{name}": code / name for name in spec(kit).get("retired", [])},
            **{f"package/{name}": agent / "packages/pi-gpu" / name for name in _spec()["package"]["retired"]}}


def former_dirs(kit: str) -> tuple[str, ...]:
    """The home-relative directories of the kit's former name (state, code, config), if it was renamed."""
    old = spec(kit).get("renamed", {}).get("from")
    return (f".local/state/{old}", f".local/share/{old}", f".config/{old}") if old else ()


def models_module(kit: str) -> ModuleType:
    """The provider module (tools/gpu/providers/<provider>/lib) whose pi_models renders the kit's Pi provider."""
    lib = GPU / "providers" / spec(kit)["provider"] / "lib"
    if str(lib) not in sys.path:
        sys.path.insert(0, str(lib))
    return importlib.import_module(spec(kit)["models"])


def paths(repo: Path, home: Path, kit: str) -> list[Path]:
    """Every path the kit's plan reads or writes."""
    entry, code, agent = spec(kit), code_dir(home, kit), agent_dir(home)
    secret = [home / entry["secret"]["target"]] if "secret" in entry else []
    return [*(code / name for name in files(kit)), *receipt_paths(code), home / ".local/bin" / kit,
            *(home / seed["target"] for seed in entry.get("seeds", [])), agent / "models.json", agent / "settings.json",
            *package_targets(agent), *secret, *retired(home, kit).values()]


def _live(path: Path) -> list[Path]:
    """What in a former state directory belongs to something still running: a Pi job's record (a job of the former
    runner, or one not stopped yet) or a socket (the SSH control master of an open tunnel)."""
    found = []
    for item in path.rglob("*"):
        try:
            mode = item.lstat().st_mode
        except OSError:
            continue
        if stat.S_ISSOCK(mode) or (item.parent == path and item.name.startswith("job-") and item.suffix == ".json"):
            found.append(item)
    return found


def migrate(home: Path, kit: str, *, dry_run: bool, log: Callable[[str], None]) -> list[tuple[Path, Path]]:
    """Move a renamed kit's former directories to its names before it syncs (kits.toml `renamed`): one atomic rename
    each, only when the new name does not exist (its mode, the SSH key and the records move as they are; nothing is
    copied or overwritten). Stops (ValueError) when both exist, when a former one is a symlink or not a directory,
    or while the former state holds a job record or a live socket. Returns the moves (planned, on a dry run)."""
    if not (formers := former_dirs(kit)):
        return []
    entry = spec(kit)
    old_name, name = entry["renamed"]["from"], label(kit)
    moves = []
    for relative in formers:
        old = home / relative
        new = old.with_name(old.name.replace(old_name, kit))
        if not os.path.lexists(old):
            continue
        if old.is_symlink() or not old.is_dir():
            raise ValueError(f"Not moving {old} (a symlink or not a directory) to {new}: move or remove it by hand")
        if os.path.lexists(new):
            raise ValueError(f"Both {old} and {new} exist (the {name} kit is {kit} now): keep one, merging by "
                             "hand what you need (the SSH key in state/ssh, profiles, records), then sync again")
        if relative.startswith(".local/state/") and (live := _live(old)):
            raise ValueError(f"{old} still holds {', '.join(str(item.relative_to(old)) for item in live[:3])}: stop "
                             f"the {name} job and close the tunnel first ({entry['renamed']['stop']}; an SSH control "
                             "socket ends within 15 min), then sync again")
        moves.append((old, new))
    for old, new in moves:
        log(f"{'Would move' if dry_run else 'Moving'} {old} to {new} (the {name} kit is {kit} now)")
        if not dry_run:
            os.rename(old, new)
    return moves


def plan(repo: Path, home: Path, kit: str) -> list[Write]:
    entry, name = spec(kit), label(kit)
    code, agent = code_dir(home, kit), agent_dir(home)
    before = {}
    for path in paths(repo, home, kit):
        safe_target(path)
        before[path] = fingerprint(path)
        if path.resolve().is_relative_to(repo.resolve()):
            raise ValueError(f"{name} target must not be inside the repository")
    # A dry run before a renamed kit's move (migrate) reads the receipt where it still is.
    former = home / former_dirs(kit)[1] if former_dirs(kit) else None
    moved = code.exists() or former is None or not former.is_dir() or former.is_symlink()
    hashes = read_receipt(code if moved else former, name)
    port_name, port_default = entry["port"]
    # Never install profiles the launcher would reject: the provider's Pi models validate them first.
    pi_provider = models_module(kit).pi_models(repo, home, os.environ.get(port_name, port_default))
    desired = {f"code/{target}": (code / target, (repo / source).read_bytes(), 0o755 if executable else 0o644)
               for target, (source, executable) in files(kit).items()}
    launcher = f'#!/usr/bin/env bash\n# Managed {kit} launcher by loomatic.\nexec {shlex.quote(str(code / kit))} "$@"\n'
    desired["launcher"] = (home / ".local/bin" / kit, launcher.encode(), 0o755)
    desired.update(package_files(repo, agent))
    writes: list[Write] = []
    new_hashes = {}
    for key, (target, content, mode) in desired.items():
        digest = hashlib.sha256(content).hexdigest()
        new_hashes[key] = digest
        if target.exists():
            current = hashlib.sha256(target.read_bytes()).hexdigest()
            if current == digest:
                continue
            if current != hashes.get(key):
                raise ValueError(f"Preserving modified/unmanaged {name} file; reconcile manually: {target}")
        writes.append(Write(target, content, mode))
    # What a former version installed and this one does not: removed only while it is exactly what the receipt says.
    for key, target in retired(home, kit).items():
        if key not in desired and target.is_file() and hashlib.sha256(target.read_bytes()).hexdigest() == hashes.get(key):
            writes.append(Write(target, None))
    for seed in entry.get("seeds", []):
        target = home / seed["target"]
        if not target.exists() and not ("unless" in seed and (home / seed["unless"]).exists()):
            writes.append(Write(target, (repo / seed["source"]).read_bytes()))
    # Installing the component is the explicit opt-in: enable the pi-gpu extension (the Pi baseline lists it inactive),
    # and let a scoped model picker (enabledModels) find the provider's models, or `/model <provider>/...` matches nothing.
    provider = entry["provider"]
    settings = agent / "settings.json"
    current_settings = read_object(settings)
    merged_settings = allow_models(enable_gpu_kit(current_settings, provider), f"{provider}/*")
    if merged_settings != current_settings:
        writes.append(Write(settings, (json.dumps(merged_settings, indent=2) + "\n").encode()))
    models = agent / "models.json"
    current_models = read_object(models)
    merged = merge_models(current_models, pi_provider, name=provider)
    if merged != current_models:
        writes.append(Write(models, (json.dumps(merged, indent=2) + "\n").encode()))
    if "secret" in entry:
        # The environment or ~/.config/zsh/secrets.zsh is the source of truth; without one the target is left alone.
        # Never in the receipt or any log line.
        secret = load_secrets(home, (entry["secret"]["name"],), entry["secret"]["label"]).get(entry["secret"]["name"])
        key = home / entry["secret"]["target"]
        if secret and (not key.exists() or key.read_bytes().strip() != secret.encode()
                       or key.stat().st_mode & 0o777 != 0o600):
            writes.append(Write(key, secret.encode(), 0o600))
    writes.extend(receipt_writes(code, new_hashes))
    if any(fingerprint(path) != value for path, value in before.items()):
        raise ValueError(f"{name} targets changed while planning; retry with one writer")
    return [replace(item, previous=before[item.path]) for item in writes]


def apply(writes: list[Write], kit: str = "") -> None:
    """Write the plan: the complete plan is checked before the first write, then each target again at replacement."""
    name = label(kit) if kit else "GPU kit"
    for item in writes:
        if fingerprint(item.path) != item.previous:
            raise ValueError(f"{name} target changed since planning; retry with one writer: {item.path}")
    for item in writes:
        if item.content is None:
            safe_target(item.path)
            if fingerprint(item.path) != item.previous:
                raise ValueError(f"{name} target changed concurrently; retry with one writer: {item.path}")
            item.path.unlink(missing_ok=True)
            with contextlib.suppress(OSError):  # a retired extension's directory, once empty
                item.path.parent.rmdir()
        else:
            write_private(item.path, item.content, item.mode, expected=item.previous)
