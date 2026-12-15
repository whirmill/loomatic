"""The component kinds and small helpers."""
from __future__ import annotations

import tomllib
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path
from types import ModuleType
from typing import Any

import antigravity_config
import azure_llm
import claude_config
import colab_llm
import engram_config
import loomatic_paths
import orchestration_config
import pi_config
import skill_selection
import vast_llm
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
# What the last install brought this home to: {format, commit, time, repo, components, dependencies}; its selection
# is what a configuration-only sync covers.
INSTALL_RECORD = loomatic_paths.INSTALL_RECORD
# A configuration-only run (install --skip-dependency-install) runs no package effect (#171, 8.1): it names each one it
# skips, in a line starting with CONFIGURATION_ONLY, with the explicit command (run from the checkout) that runs it.
CONFIGURATION_ONLY = "Configuration only:"
EXPLICIT_INSTALL = "installer/sync.py install --yes"


@dataclass(frozen=True)
class CustomKind:
    """A component kind that syncs more than its sync_roots: the one place that says what it reads,
    which installer module renders it, and how sync, doctor and the rollback journal handle it."""

    sources: tuple[str, ...]  # repository paths whose change needs a sync (--changed-since)
    installer: str  # module that renders its files (an installer/lib/loomatic_installer name, or a repository path outside it); its imports count too
    style: str  # codex, pi: BootstrapApp methods; managed: module.plan writes with backups; kit: module.plan + apply
    module: ModuleType | None = None
    label: str = ""
    preflight: bool = False  # doctor calls module.plan(..., preflight=True)
    home_paths: bool = False  # module.paths(home) instead of module.paths(repo_root, home)
    skills: bool = False  # module.plan(..., optional=<this run's enabled optional skills>) (skills/selection.toml)


# The GPU kits' Pi package (#174), which each kit installs whole.
GPU_PACKAGE = f"{pi_config.PACKAGES_SOURCE}/pi-gpu"
# Each harness's retirement list (installer/legacy/<harness>/retired-settings.toml, #174) is one of its sources, as it was
# beside its configuration tree.
CUSTOM_KINDS: dict[str, CustomKind] = {
    "sync_codex": CustomKind(("dotfiles/codex", "skills", *skill_selection.ASSEMBLED_SOURCES, "contracts"),
                             "render_codex_config.py", "codex"),
    "sync_pi": CustomKind(("dotfiles/pi", "installer/legacy/pi", pi_config.PACKAGES_SOURCE, "skills", *skill_selection.ASSEMBLED_SOURCES, "contracts", "tools/gpu/catalog",
                           pi_config.SAFE_RUN_SOURCE, pi_config.PI_MEMORY_SOURCE, "tools/engram/lib"), "pi_config.py", "pi"),
    "sync_claude": CustomKind(("dotfiles/claude", "installer/legacy/claude", "skills", *skill_selection.ASSEMBLED_SOURCES, "contracts"), "claude_config.py",
                              "managed", claude_config, "Claude", skills=True),
    "sync_antigravity": CustomKind(("dotfiles/antigravity", "installer/legacy/antigravity", "skills", *skill_selection.ASSEMBLED_SOURCES, "contracts",
                                    orchestration_config.SKILL, engram_config.SKILL_SOURCE),
                                   "antigravity_config.py", "managed", antigravity_config, "Antigravity",
                                   preflight=True, skills=True),
    "sync_engram": CustomKind(("tools/engram/bin/agent-memory", "tools/engram/hooks", "tools/engram/lib",
                               engram_config.SKILL_SOURCE),
                              "engram_config.py", "managed",
                              engram_config, "Engram", preflight=True, home_paths=True),
    "sync_worktrunk": CustomKind(("dotfiles/worktrunk", worktrunk_config.HYDRATE_SOURCE), "worktrunk_config.py", "managed",
                                 worktrunk_config, "Worktrunk", preflight=True, home_paths=True),
    "sync_orchestration": CustomKind((orchestration_config.SKILL,), "orchestration_config.py", "managed",
                                     orchestration_config, "Orchestration", preflight=True, home_paths=True),
    "sync_colab_llm": CustomKind(("tools/gpu/providers/colab", "tools/gpu/catalog", GPU_PACKAGE), "tools/gpu/install/colab_llm.py",
                                 "kit", colab_llm, "Colab"),
    # vast-llm ships colab_profiles.py and the shared flow too.
    "sync_vast_llm": CustomKind(("tools/gpu/providers/vast", "tools/gpu/lib/flow.sh", "tools/gpu/catalog",
                                 "tools/gpu/providers/colab/lib/colab_profiles.py", GPU_PACKAGE), "tools/gpu/install/vast_llm.py",
                                "kit", vast_llm, "vast-llm"),
    # azure-llm ships vast-llm's instance scripts, profiles, flow and bench, and colab_profiles.py.
    "sync_azure_llm": CustomKind(("tools/gpu/providers/azure", "tools/gpu/providers/vast", "tools/gpu/lib/flow.sh",
                                  "tools/gpu/catalog", "tools/gpu/providers/colab/lib/colab_profiles.py", GPU_PACKAGE),
                                 "tools/gpu/install/azure_llm.py", "kit", azure_llm, "azure-llm"),
}
# The installer itself, split across modules, with the shared modules every component's sync, download and
# retirement goes through: a change to any of them makes --changed-since sync every default and installed
# opt-in component and install the used dependencies that are missing.
# The engine's modules (installer/lib/loomatic_installer, #174), by repository path, and its entry point.
ENGINE = "installer/lib/loomatic_installer"
ENTRY_POINT = "installer/sync.py"
INSTALLER_CORE = (ENTRY_POINT, f"{ENGINE}/bootstrap.py", f"{ENGINE}/bootstrap_journal.py", f"{ENGINE}/bootstrap_tui.py",
                  f"{ENGINE}/bootstrap_backups.py", f"{ENGINE}/bootstrap_sync.py", f"{ENGINE}/bootstrap_downloads.py",
                  f"{ENGINE}/bootstrap_manifest.py", f"{ENGINE}/retired_paths.py", f"{ENGINE}/skill_selection.py",
                  f"{ENGINE}/loomatic_paths.py", f"{ENGINE}/runner.py",
                  *(f"{ENGINE}/bootstrap_app/{path.name}" for path in sorted(Path(__file__).parent.glob("*.py"))),
                  *(f"{ENGINE}/bootstrap_platforms/{path.name}"
                    for path in sorted((Path(__file__).parents[1] / "bootstrap_platforms").glob("*.py"))))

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
