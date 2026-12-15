#!/usr/bin/env python3
"""Plan the opt-in vast-llm component without touching Vast, credentials or runtime state."""
from __future__ import annotations

import hashlib
import json
import os
import shlex
import sys
from pathlib import Path

# The same receipts, link checks, atomic writes and additive Pi merge as colab-llm.
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "providers/colab/lib"))
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "providers/vast/lib"))
from colab_profiles import allow_models, enable_package, fingerprint, merge_models, read_object, safe_target  # noqa: E402
from colab_llm import PACKAGE, Write, agent_dir, apply, package_files, package_targets, read_receipt, receipt_paths, receipt_writes  # noqa: E402,F401  (apply and PACKAGE are part of this module's interface)
import vast_profiles  # noqa: E402
from pi_config import load_secrets  # noqa: E402

SOURCES = ("vast-llm", "lib/flow.sh", "lib/vast_profiles.py", "lib/vast_bench.py", "profiles.json", "remote/setup.sh",
           "remote/fetch.py", "remote/serve.sh", "remote/sv.sh", "remote/probe.sh", "remote/guard.py", "remote/arm-guard.sh")
EXECUTABLE = {"vast-llm", "lib/vast_profiles.py", "lib/vast_bench.py", "remote/setup.sh", "remote/serve.sh",
              "remote/probe.sh", "remote/arm-guard.sh"}


def source(repo: Path, name: str) -> Path:
    """The repository file installed as code/<name>: the kit's own, but the flow shared with azure-llm."""
    return repo / ("tools/gpu/lib/flow.sh" if name == "lib/flow.sh" else f"tools/gpu/providers/vast/{name}")


def key_path(home: Path) -> Path:
    """Where the vastai CLI reads its API key."""
    return home / ".config/vastai/vast_api_key"


def paths(repo: Path, home: Path) -> list[Path]:
    code = home / ".local/share/vast-llm"
    agent = agent_dir(home)
    return [*(code / name for name in SOURCES), code / "lib/colab_profiles.py", code / "catalog.json", *receipt_paths(code),
            home / ".local/bin/vast-llm", agent / "models.json", agent / "settings.json",
            *package_targets(agent, "pi-vast"), key_path(home)]


def plan(repo: Path, home: Path) -> list[Write]:
    code = home / ".local/share/vast-llm"
    agent = agent_dir(home)
    before = {}
    for path in paths(repo, home):
        safe_target(path)
        before[path] = fingerprint(path)
        if path.resolve().is_relative_to(repo.resolve()):
            raise ValueError("vast-llm target must not be inside the repository")
    hashes = read_receipt(code, "vast-llm")
    catalog = repo / "tools/gpu/catalog/catalog.json"
    vast_profiles.load(repo / "tools/gpu/providers/vast/profiles.json", catalog)  # never install profiles the launcher would reject
    desired = {f"code/{name}": (code / name, source(repo, name).read_bytes(), 0o755 if name in EXECUTABLE else 0o644)
               for name in SOURCES}
    desired["code/lib/colab_profiles.py"] = (code / "lib/colab_profiles.py",
                                             (repo / "tools/gpu/providers/colab/lib/colab_profiles.py").read_bytes(), 0o644)
    desired["code/catalog.json"] = (code / "catalog.json", catalog.read_bytes(), 0o644)
    launcher = f'#!/usr/bin/env bash\n# Managed vast-llm launcher by loomatic.\nexec {shlex.quote(str(code / "vast-llm"))} "$@"\n'
    desired["launcher"] = (home / ".local/bin/vast-llm", launcher.encode(), 0o755)
    desired.update(package_files(repo, agent, "pi-vast"))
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
                raise ValueError(f"Preserving modified/unmanaged vast-llm file; reconcile manually: {target}")
        writes.append(Write(target, content, mode))
    # Installing the component is the explicit opt-in: enable the package (the Pi baseline lists it inactive).
    settings = agent / "settings.json"
    current_settings = read_object(settings)
    # A scoped model picker (enabledModels) must also find the vast models, or `/model vast/...` matches nothing.
    merged_settings = allow_models(enable_package(current_settings, "./packages/pi-vast"), "vast/*")
    if merged_settings != current_settings:
        writes.append(Write(settings, (json.dumps(merged_settings, indent=2) + "\n").encode()))
    models = agent / "models.json"
    current_models = read_object(models)
    document = vast_profiles.load(repo / "tools/gpu/providers/vast/profiles.json", catalog)
    merged = merge_models(current_models, vast_profiles.provider(document, os.environ.get("VAST_LLM_PORT", "18081")), name="vast")
    if merged != current_models:
        writes.append(Write(models, (json.dumps(merged, indent=2) + "\n").encode()))
    # Like the Pi provider keys: VAST_API_KEY from the environment or ~/.config/zsh/secrets.zsh is the source of
    # truth; without one the CLI's own key file is left alone. Never in the receipt or any log line.
    secret = load_secrets(home, ("VAST_API_KEY",), "the Vast API key").get("VAST_API_KEY")
    if secret:
        key = key_path(home)
        if not key.exists() or key.read_bytes().strip() != secret.encode() or key.stat().st_mode & 0o777 != 0o600:
            writes.append(Write(key, secret.encode(), 0o600))
    writes.extend(receipt_writes(code, new_hashes))
    if any(fingerprint(path) != value for path, value in before.items()):
        raise ValueError("vast-llm targets changed while planning; retry with one writer")
    return [Write(item.path, item.content, item.mode, before[item.path]) for item in writes]
