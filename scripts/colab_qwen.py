#!/usr/bin/env python3
"""Plan the opt-in Colab component without touching runtime or credentials."""
from __future__ import annotations

import hashlib
import json
import os
import shlex
import sys
from collections.abc import Callable
from dataclasses import dataclass, replace
from pathlib import Path

# Share exactly the same provider merge with the installed pi-sync command.
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "colab-qwen/lib"))
from colab_profiles import allow_models, enable_package, fingerprint, load_profiles, merge_models, provider, read_object, safe_target, write_private
from colab_profiles import configuration_lock as configuration_lock  # re-exported: bootstrap_app/install.py uses it
from loomatic_paths import RECEIPT_NAME

SOURCES = ("colab-llm", "ssh_config", "lib/colab_profiles.py", "lib/hfsize.py", "lib/proxy.sh",
           "remote/setup.sh", "remote/serve.sh", "remote/probe.sh", "remote/cache.sh")


@dataclass(frozen=True)
class Write:
    """One planned change: content written with mode, or the file removed when content is None."""
    path: Path
    content: bytes | None
    mode: int = 0o600
    previous: str | None = None


def receipt_paths(code: Path) -> list[Path]:
    """A GPU kit's ownership receipt."""
    return [code / RECEIPT_NAME]


def read_receipt(code: Path, label: str) -> dict:
    """The receipt's file hashes."""
    hashes = read_object(code / RECEIPT_NAME).get("files", {})
    if not isinstance(hashes, dict):
        raise ValueError(f"Invalid {label} ownership receipt")
    return hashes


def receipt_writes(code: Path, hashes: dict[str, str]) -> list[Write]:
    """Write the receipt, unless it already says exactly that."""
    current = code / RECEIPT_NAME
    content = (json.dumps({"files": hashes}, indent=2, sort_keys=True) + "\n").encode()
    return [] if current.exists() and current.read_bytes() == content else [Write(current, content)]


def agent_dir(home: Path) -> Path:
    agent = Path(os.environ.get("PI_CODING_AGENT_DIR") or home / ".pi/agent").expanduser()
    if not agent.is_absolute() or ".." in agent.parts:
        raise ValueError("PI_CODING_AGENT_DIR must be an absolute path without '..'")
    return agent


PACKAGE = ("package.json", "README.md", "index.ts")
# The tmux job runner every GPU kit's index.ts imports by relative path: not a Pi package, installed with each kit
# (pi-colab, pi-vast, pi-azure), so a home that enables only one of them still loads it.
GPU_COMMON = ("tmux-job.ts",)


def package_targets(agent: Path, package: str) -> list[Path]:
    """The installed files of a GPU kit's Pi package and of the shared runner it imports."""
    return [*(agent / "packages" / package / name for name in PACKAGE),
            *(agent / "packages/pi-gpu-common" / name for name in GPU_COMMON)]


def package_files(repo: Path, agent: Path, package: str) -> dict[str, tuple[Path, bytes, int]]:
    """Receipt name -> (target, content, mode) for a GPU kit's Pi package and the shared runner."""
    source = repo / "pi/.pi/agent/packages"
    files = {f"package/{name}": (agent / "packages" / package / name, (source / package / name).read_bytes(), 0o644)
             for name in PACKAGE}
    files.update({f"common/{name}": (agent / "packages/pi-gpu-common" / name,
                                     (source / "pi-gpu-common" / name).read_bytes(), 0o644) for name in GPU_COMMON})
    return files


def paths(repo: Path, home: Path) -> list[Path]:
    code = home / ".local/share/colab-qwen"
    config = home / ".config/colab-qwen"
    agent = agent_dir(home)
    return [*(code / name for name in SOURCES), code / "catalog.json", code / "profiles.example.json",
            code / "system-append.example.md", *receipt_paths(code),
            config / "profiles.json", config / "system-append.md",
            home / ".local/bin/colab-llm", agent / "models.json", agent / "settings.json",
            *package_targets(agent, "pi-colab")]


def plan(repo: Path, home: Path) -> list[Write]:
    code = home / ".local/share/colab-qwen"
    config = home / ".config/colab-qwen"
    agent = agent_dir(home)
    before = {}
    for path in paths(repo, home):
        safe_target(path)
        before[path] = fingerprint(path)
        if path.resolve().is_relative_to(repo.resolve()):
            raise ValueError("Colab target must not be inside the repository")
    hashes = read_receipt(code, "Colab")
    desired = {f"code/{name}": (code / name, (repo / "colab-qwen" / name).read_bytes(),
                                0o755 if name in {"colab-llm", "lib/proxy.sh"} else 0o644)
               for name in SOURCES}
    # The shared model catalog (llm-catalog/), read by the profiles that reference models by name.
    desired["code/catalog.json"] = (code / "catalog.json", (repo / "llm-catalog/catalog.json").read_bytes(), 0o644)
    for name, source in (("profiles.example.json", "profiles.json"), ("system-append.example.md", "system-append.md")):
        desired[f"code/{name}"] = (code / name, (repo / "colab-qwen" / source).read_bytes(), 0o644)
    launcher = f'#!/usr/bin/env bash\n# Managed Colab launcher by loomatic.\nexec {shlex.quote(str(code / "colab-llm"))} "$@"\n'
    desired["launcher"] = (home / ".local/bin/colab-llm", launcher.encode(), 0o755)
    desired.update(package_files(repo, agent, "pi-colab"))
    writes: list[Write] = []
    new_hashes = {}
    for name, (target, content, mode) in desired.items():
        digest = hashlib.sha256(content).hexdigest()
        new_hashes[name] = digest
        if target.exists():
            current = hashlib.sha256(target.read_bytes()).hexdigest()
            if current == digest:
                continue
            if current != hashes.get(name):
                raise ValueError(f"Preserving modified/unmanaged Colab file; reconcile manually: {target}")
        writes.append(Write(target, content, mode))
    for filename in ("profiles.json", "system-append.md"):
        target = config / filename
        if not target.exists() and not (filename == "system-append.md" and (config / f"{filename}.off").exists()):
            writes.append(Write(target, (repo / "colab-qwen" / filename).read_bytes()))
    settings = agent / "settings.json"
    current_settings = read_object(settings)
    # A scoped model picker (enabledModels) must also find the colab models, or `/model colab/...` matches nothing.
    merged_settings = allow_models(enable_package(current_settings, "./packages/pi-colab"), "colab/*")
    if merged_settings != current_settings:
        writes.append(Write(settings, (json.dumps(merged_settings, indent=2) + "\n").encode()))
    profile_path = config / "profiles.json" if (config / "profiles.json").exists() else repo / "colab-qwen/profiles.json"
    document = load_profiles(profile_path, repo / "llm-catalog/catalog.json")
    models = agent / "models.json"
    current_models = read_object(models)
    merged = merge_models(current_models, provider(document, os.environ.get("COLAB_LLM_PORT", "18000")))
    if merged != current_models:
        writes.append(Write(models, (json.dumps(merged, indent=2) + "\n").encode()))
    writes.extend(receipt_writes(code, new_hashes))
    if any(fingerprint(path) != value for path, value in before.items()):
        raise ValueError("Colab targets changed while planning; retry with one writer")
    return [replace(item, previous=before[item.path]) for item in writes]


def apply(writes: list[Write], *, on_write: Callable[[Write], None] | None = None) -> None:
    # Validate the complete plan before the first write, then check again at replacement.
    for item in writes:
        if fingerprint(item.path) != item.previous:
            raise ValueError(f"Colab target changed since planning; retry with one writer: {item.path}")
    for item in writes:
        if item.content is None:
            safe_target(item.path)
            if fingerprint(item.path) != item.previous:
                raise ValueError(f"Colab target changed concurrently; retry with one writer: {item.path}")
            item.path.unlink(missing_ok=True)
        else:
            write_private(item.path, item.content, item.mode, expected=item.previous)
        if on_write is not None:
            on_write(item)
