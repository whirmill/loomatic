"""The component kinds and small helpers."""
from __future__ import annotations

import tomllib
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path
from types import ModuleType
from typing import Any

import antigravity_config
import claude_config
import engram_config
import gpu_install
import loomatic_paths
import orchestration_config
import worktrunk_config


def parse_version(value: str) -> tuple[int, ...]:
    """Parse a dotted numeric version for minimum-version comparisons."""
    parts = value.split(".")
    if not parts or any(not part.isdigit() for part in parts):
        raise ValueError(f"Invalid numeric version: {value}")
    return tuple(int(part) for part in parts)


def version_at_least(current: str, minimum: str) -> bool:
    current_parts = parse_version(current)
    minimum_parts = parse_version(minimum)
    width = max(len(current_parts), len(minimum_parts))
    return current_parts + (0,) * (width - len(current_parts)) >= minimum_parts + (0,) * (width - len(minimum_parts))



HERDR_PLUGINS = (".local/share/herdr/plugins/autoname", ".local/share/herdr/plugins/laneguard")
# The machine's selection record: {format, time, repo, components} with the remembered overlay and the
# pinned selection when set; its selection is what a configuration-only sync covers.
INSTALL_RECORD = loomatic_paths.INSTALL_RECORD
# A configuration-only run (install --skip-dependency-install) runs no package effect (#171, 8.1): it names each one it
# skips, in a line starting with CONFIGURATION_ONLY, with the explicit command (run from the checkout) that runs it.
CONFIGURATION_ONLY = "Configuration only:"
EXPLICIT_INSTALL = "installer/sync.py install --yes"


@dataclass(frozen=True)
class CustomKind:
    """A component kind that syncs more than its sync_roots: the one place that says which installer module
    renders it, and how sync and doctor handle it."""

    installer: str  # module that renders its files (an installer/lib/loomatic_installer name, or a repository path outside it)
    # codex, pi: BootstrapApp methods; managed: module.plan writes with backups; kit: module.plan(repo, home, component)
    # + module.apply(writes, component), the component's entry of its install spec (tools/gpu/install/kits.toml), its Pi
    # models rendered by the gpu-provider its go sync roots install (gpu_install.gpu_models)
    style: str
    module: ModuleType | None = None
    label: str = ""
    preflight: bool = False  # doctor calls module.plan(..., preflight=True)
    skills: bool = False  # module.plan(..., optional=<this run's enabled optional skills>) (skills/selection.toml)
    # module.plan(..., keep_former_hook=<BootstrapApp.keep_former_engram_hook()>) on a sync: the kinds writing the
    # Engram hook lines
    former_engram_hook: bool = False


CUSTOM_KINDS: dict[str, CustomKind] = {
    "sync_codex": CustomKind("render_codex_config.py", "codex"),
    "sync_pi": CustomKind("pi_config.py", "pi"),
    "sync_claude": CustomKind("claude_config.py", "managed", claude_config, "Claude", skills=True),
    "sync_antigravity": CustomKind("antigravity_config.py", "managed", antigravity_config, "Antigravity",
                                   preflight=True, skills=True, former_engram_hook=True),
    "sync_engram": CustomKind("engram_config.py", "managed", engram_config, "Engram", preflight=True,
                              former_engram_hook=True),
    "sync_worktrunk": CustomKind("worktrunk_config.py", "managed", worktrunk_config, "Worktrunk", preflight=True),
    "sync_orchestration": CustomKind("orchestration_config.py", "managed", orchestration_config, "Orchestration",
                                     preflight=True),
    # The GPU kits (colab-llm, vast-llm, azure-llm): one planner over one install spec, tools/gpu/install/kits.toml.
    "sync_gpu_kit": CustomKind("gpu_install.py", "kit", gpu_install, "GPU kit"),
}

def split_selector(raw: str) -> list[str]:
    tokens: list[str] = []
    for chunk in raw.replace(",", " ").split():
        token = chunk.strip()
        if token:
            tokens.append(token)
    return tokens


# Synced before every other component: the lane engine and the lane authority guard live in mux
# (~/.local/lib/mux), and the harness hooks the pi, claude, codex, orchestration and antigravity syncs
# write, and herdr's compatibility shim, run them. Synced later, those hooks would name a guard not there yet.
FIRST_SYNCED = ("mux",)


def sync_order(components: Iterable[str], last: Iterable[str] = ()) -> list[str]:
    """components in sync order: FIRST_SYNCED first, then the rest as given (stable), then LAST (as given).

    The installer passes the kit components as LAST: they add their entries to the Pi settings the pi
    component writes, so on a fresh home pi's scoped enabledModels must exist before they extend it."""
    items = list(components)
    tail = [name for name in last if name in items and name not in FIRST_SYNCED]
    return [*(name for name in FIRST_SYNCED if name in items),
            *(name for name in items if name not in FIRST_SYNCED and name not in tail), *tail]


def dedupe(items: Iterable[str]) -> list[str]:
    seen: set[str] = set()
    ordered: list[str] = []
    for item in items:
        if item in seen:
            continue
        seen.add(item)
        ordered.append(item)
    return ordered


def relative_string(path: Path) -> str:
    value = path.as_posix()
    return "" if value == "." else value


def load_manifest(path: Path) -> dict[str, Any]:
    with path.open("rb") as handle:
        return tomllib.load(handle)


def path_relative_to_home(path: Path, home: Path) -> Path:
    try:
        return path.relative_to(home)
    except ValueError:
        return Path(path.name)


def unique_backup_destination(destination: Path) -> Path:
    if not destination.exists() and not destination.is_symlink():
        return destination
    counter = 1
    while True:
        candidate = destination.with_name(f"{destination.name}.{counter}")
        if not candidate.exists() and not candidate.is_symlink():
            return candidate
        counter += 1


def expand_user_path(path: str, home: Path) -> Path:
    if path.startswith("~/"):
        return home / path[2:]
    if path == "~":
        return home
    return Path(path)
