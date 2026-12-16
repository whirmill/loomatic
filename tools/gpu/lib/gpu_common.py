#!/usr/bin/env python3
"""The GPU kits' shared Python helpers (the generic layer, tools/gpu/lib): JSON objects, the shared model catalog
(tools/gpu/catalog), the additive Pi provider merge, and the link-checked, locked, atomic writes of the installer and
every kit's pi-sync. Each kit installs a copy in its own lib/; no kit reaches into another's. Never opens auth.json.
"""
from __future__ import annotations

import copy
import fcntl
import hashlib
import json
import os
import re
import tempfile
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path
from typing import Any


def read_object(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {}
    try:
        result = json.loads(path.read_text())
    except (ValueError, OSError):
        raise ValueError(f"Cannot read JSON object: {path} (contents suppressed)") from None
    if not isinstance(result, dict):
        raise ValueError(f"Expected JSON object: {path}")
    return result



CATALOG_NAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9._-]*")
CATALOG_REPO = re.compile(r"[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+")


def catalog_path() -> Path:
    """LLM_CATALOG, else the kit's installed copy, else the repository's tools/gpu/catalog/catalog.json."""
    if os.environ.get("LLM_CATALOG"):
        return Path(os.environ["LLM_CATALOG"])
    kit = Path(__file__).resolve().parents[1]
    installed = kit / "catalog.json"
    return installed if installed.exists() else kit / "catalog/catalog.json"


def load_catalog(path: Path | None = None) -> dict[str, Any]:
    """Pinned checkpoints defined once for both kits: repo, revision, files (size + SHA-256), entry, Pi metadata."""
    models = read_object(path or catalog_path()).get("models")
    if not isinstance(models, dict) or not models:
        raise ValueError("LLM catalog: missing models")
    for name, model in models.items():
        files = model.get("files") if isinstance(model, dict) else None
        if not CATALOG_NAME.fullmatch(name) or not CATALOG_REPO.fullmatch(str(model.get("repo", ""))) \
                or not re.fullmatch(r"[0-9a-f]{40}", str(model.get("revision", ""))) or not isinstance(files, list) or not files:
            raise ValueError(f"LLM catalog model {name}: needs repo, pinned revision and files")
        for item in files:
            path = str(item.get("path", ""))
            if path.startswith("/") or ".." in path.split("/") or not re.fullmatch(r"[0-9a-f]{64}", str(item.get("sha256", ""))) \
                    or not isinstance(item.get("bytes"), int) or item["bytes"] <= 0:
                raise ValueError(f"LLM catalog model {name}: invalid file entry")
        if model.get("entry") not in {item["path"] for item in files} or not isinstance(model.get("pi"), dict) \
                or not isinstance(model["pi"].get("name"), str):
            raise ValueError(f"LLM catalog model {name}: entry must be one of its files; Pi metadata with a name required")
    return models


def seed_fields(current: dict[str, Any], defaults: dict[str, Any]) -> dict[str, Any]:
    result = copy.deepcopy(current)
    for key, value in defaults.items():
        if key not in result:
            result[key] = copy.deepcopy(value)
        elif isinstance(value, dict) and isinstance(result[key], dict):
            result[key] = seed_fields(result[key], value)
    return result


def merge_models(current: dict[str, Any], desired: dict[str, Any], name: str = "colab") -> dict[str, Any]:
    """Fill missing fields/models of provider NAME, never overwrite local fields or other providers.

    Every kit merges its own provider (colab, vast, azure) with it."""
    result = copy.deepcopy(current)
    providers = result.setdefault("providers", {})
    if not isinstance(providers, dict):
        raise ValueError("Pi providers must be an object")
    entry = providers.setdefault(name, {})
    if not isinstance(entry, dict):
        raise ValueError(f"Pi {name} provider must be an object")
    models = entry.get("models", [])
    if not isinstance(models, list) or any(not isinstance(m, dict) or not isinstance(m.get("id"), str) for m in models):
        raise ValueError(f"Pi {name} models must have string IDs")
    if len({m["id"] for m in models}) != len(models):
        raise ValueError(f"Duplicate Pi {name} model IDs")
    defaults = {m["id"]: m for m in desired["models"]}
    merged = [seed_fields(model, defaults.pop(model["id"], {})) for model in models]
    merged.extend(defaults.values())
    providers[name] = seed_fields(entry, {k: v for k, v in desired.items() if k != "models"})
    providers[name]["models"] = merged
    return result


def allow_models(settings: dict[str, Any], pattern: str) -> dict[str, Any]:
    """Return settings whose existing enabledModels scope also matches PATTERN (a Pi glob like `vast/*`).

    Without an enabledModels list Pi offers every model, so none is created; local entries and order stay."""
    scope = settings.get("enabledModels")
    if scope is None:
        return settings
    if not isinstance(scope, list):
        raise ValueError("Pi enabledModels must be an array")
    return settings if pattern in scope else {**settings, "enabledModels": [*scope, pattern]}


def safe_target(path: Path) -> None:
    """Fail closed on links, including dangling links and ancestor links."""
    if not path.is_absolute():
        raise ValueError("Colab/Pi paths must be absolute")
    for parent in (path, *path.parents):
        if parent.is_symlink():
            raise ValueError(f"Refusing symlinked Colab/Pi path: {parent}")
    if path.exists() and not path.is_file():
        raise ValueError(f"Expected regular file: {path}")


@contextmanager
def configuration_lock(roots: list[Path]) -> Iterator[None]:
    """Serialize our installers/pi-sync; external editors still require one-writer discipline."""
    descriptors = []
    try:
        for root in sorted(set(roots)):
            digest = hashlib.sha256(str(root).encode()).hexdigest()
            lock = Path(tempfile.gettempdir()) / f"colab-llm-{os.getuid()}-{digest}.lock"
            fd = os.open(lock, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
            descriptors.append(fd)
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise ValueError("Another Colab configuration writer is active; retry later") from None
        yield
    finally:
        for fd in reversed(descriptors):
            os.close(fd)
        # Keep lock inodes: unlinking could split locks between waiting writers.


def fingerprint(path: Path) -> str | None:
    safe_target(path)
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.exists() else None


_UNCHECKED = object()


def write_private(path: Path, content: bytes, mode: int = 0o600, *, expected: str | None | object = _UNCHECKED) -> None:
    safe_target(path)
    if expected is not _UNCHECKED and fingerprint(path) != expected:
        raise ValueError(f"Colab target changed concurrently; retry with one writer: {path}")
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(prefix=".colab-", dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(content)
            os.fchmod(handle.fileno(), mode)
        if expected is not _UNCHECKED and fingerprint(path) != expected:
            raise ValueError(f"Colab target changed concurrently; retry with one writer: {path}")
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)
