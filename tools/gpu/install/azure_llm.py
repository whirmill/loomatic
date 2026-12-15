#!/usr/bin/env python3
"""Plan the opt-in azure-llm component without touching Azure, credentials or runtime state."""
from __future__ import annotations

import hashlib
import json
import os
import shlex
import sys
from pathlib import Path

# The same receipts, link checks, atomic writes and additive Pi merge as colab-llm and vast-llm.
GPU = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(GPU / "providers/colab/lib"))
sys.path.insert(0, str(GPU / "providers/azure/lib"))
from colab_profiles import allow_models, fingerprint, merge_models, read_object, safe_target  # noqa: E402
from colab_llm import PACKAGE, Write, agent_dir, apply, package_files, package_targets, read_receipt, receipt_paths, receipt_writes  # noqa: E402,F401  (apply and PACKAGE are part of this module's interface)
import azure_profiles  # noqa: E402
from pi_config import enable_gpu_kit  # noqa: E402

# Installed path -> repository source. The kit reuses vast-llm's instance scripts, profile validation, shared bash
# flow and bench: they are installed next to it, so azure-llm works without the vast-llm component.
SOURCES = {
    "azure-llm": "tools/gpu/providers/azure/azure-llm",
    "profiles.json": "tools/gpu/providers/azure/profiles.json",
    "lib/azure_profiles.py": "tools/gpu/providers/azure/lib/azure_profiles.py",
    "remote/azure_guard.py": "tools/gpu/providers/azure/remote/azure_guard.py",
    "remote/arm-guard-azure.sh": "tools/gpu/providers/azure/remote/arm-guard-azure.sh",
    "vast-profiles.json": "tools/gpu/providers/vast/profiles.json",
    "lib/flow.sh": "tools/gpu/lib/flow.sh",
    "lib/vast_profiles.py": "tools/gpu/providers/vast/lib/vast_profiles.py",
    "lib/vast_bench.py": "tools/gpu/providers/vast/lib/vast_bench.py",
    "lib/colab_profiles.py": "tools/gpu/providers/colab/lib/colab_profiles.py",
    "catalog.json": "tools/gpu/catalog/catalog.json",
    **{f"remote/{name}": f"tools/gpu/providers/vast/remote/{name}" for name in ("setup.sh", "fetch.py", "serve.sh", "sv.sh", "probe.sh", "guard.py")},
}
EXECUTABLE = {"azure-llm", "lib/azure_profiles.py", "lib/vast_profiles.py", "lib/vast_bench.py", "remote/setup.sh",
              "remote/serve.sh", "remote/probe.sh", "remote/arm-guard-azure.sh"}
# Seeded once, never overwritten or tracked: the user pins the one subscription the kit may use.
CONFIG_TEMPLATE = """\
# azure-llm machine-local settings: never committed (docs/azure-llm.md).
# subscription: the ID of the ONE subscription azure-llm may create resources in (az account list -o table).
# subscription_name: its exact name; azure-llm checks both against `az account show` before creating anything,
# and refuses any subscription whose name contains "production".
subscription = ""
subscription_name = ""
# region = "northeurope"   # optional: overrides the profiles' region
"""


def config_path(home: Path) -> Path:
    return home / ".config/azure-llm/config.toml"


def paths(repo: Path, home: Path) -> list[Path]:
    code = home / ".local/share/azure-llm"
    agent = agent_dir(home)
    return [*(code / name for name in SOURCES), *receipt_paths(code), home / ".local/bin/azure-llm",
            config_path(home), agent / "models.json", agent / "settings.json",
            *package_targets(agent)]


def plan(repo: Path, home: Path) -> list[Write]:
    code = home / ".local/share/azure-llm"
    agent = agent_dir(home)
    before = {}
    for path in paths(repo, home):
        safe_target(path)
        before[path] = fingerprint(path)
        if path.resolve().is_relative_to(repo.resolve()):
            raise ValueError("azure-llm target must not be inside the repository")
    hashes = read_receipt(code, "azure-llm")
    catalog = repo / "tools/gpu/catalog/catalog.json"
    # Never install profiles the launcher would reject.
    document = azure_profiles.load(repo / "tools/gpu/providers/azure/profiles.json", repo / "tools/gpu/providers/vast/profiles.json",
                                   catalog)
    desired = {f"code/{name}": (code / name, (repo / source).read_bytes(), 0o755 if name in EXECUTABLE else 0o644)
               for name, source in SOURCES.items()}
    launcher = f'#!/usr/bin/env bash\n# Managed azure-llm launcher by loomatic.\nexec {shlex.quote(str(code / "azure-llm"))} "$@"\n'
    desired["launcher"] = (home / ".local/bin/azure-llm", launcher.encode(), 0o755)
    desired.update(package_files(repo, agent))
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
                raise ValueError(f"Preserving modified/unmanaged azure-llm file; reconcile manually: {target}")
        writes.append(Write(target, content, mode))
    if not config_path(home).exists():
        writes.append(Write(config_path(home), CONFIG_TEMPLATE.encode(), 0o600))
    # Installing the component is the explicit opt-in: enable its extension of pi-gpu (the Pi baseline lists it inactive).
    settings = agent / "settings.json"
    current_settings = read_object(settings)
    merged_settings = allow_models(enable_gpu_kit(current_settings, "azure"), "azure/*")
    if merged_settings != current_settings:
        writes.append(Write(settings, (json.dumps(merged_settings, indent=2) + "\n").encode()))
    models = agent / "models.json"
    current_models = read_object(models)
    merged = merge_models(current_models, azure_profiles.provider(document, os.environ.get("AZURE_LLM_PORT", "18082")), name="azure")
    if merged != current_models:
        writes.append(Write(models, (json.dumps(merged, indent=2) + "\n").encode()))
    writes.extend(receipt_writes(code, new_hashes))
    if any(fingerprint(path) != value for path, value in before.items()):
        raise ValueError("azure-llm targets changed while planning; retry with one writer")
    return [Write(item.path, item.content, item.mode, before[item.path]) for item in writes]
