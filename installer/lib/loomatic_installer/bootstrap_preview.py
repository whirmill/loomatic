"""Project declared bootstrap selections without consulting the target filesystem."""
from __future__ import annotations

import json
from pathlib import Path
from typing import Any

from bootstrap_app.core import dedupe, split_selector
from bootstrap_app.selection import SelectionMixin
from bootstrap_platforms import detect_platform


class _ManifestSelection(SelectionMixin):
    def __init__(self, manifest: dict[str, Any]) -> None:
        # Only the inputs to the pure selection methods. Do not initialize an
        # install run (no home, repo inventory, runner or probes).
        self.manifest = manifest
        self.platform = detect_platform()
        # Components carrying the retired dependency names resolve_dependencies was given ([retired.dependencies]).
        self.retired_dependency_components: list[str] = []


def _destination(declared: str, home: Path) -> dict[str, Any]:
    # Compose paths lexically. Leave dynamic templates and paths outside the
    # supported ~/ form unresolved; never use expanduser(), resolve() or stat().
    path = None
    if declared.startswith("~/") and not any(char in declared[2:] for char in "$~"):
        relative = Path(declared[2:])
        if not relative.is_absolute() and ".." not in relative.parts:
            path = str(home / relative)
    return {"declared": declared, "path": path}


def build_preview(
    manifest: dict[str, Any], home: Path, *, components_raw: str | None, dependencies_raw: str | None,
) -> dict[str, Any]:
    selection = _ManifestSelection(manifest)
    selected_components = selection.resolve_components(components_raw)
    selected_dependencies = selection.resolve_dependencies(dependencies_raw)
    # A retired dependency name selects the components that carry it now, as install does.
    selected_components = dedupe([*selected_components, *selection.retired_dependency_components])
    # And the components the selection implies (a harness its toolbelt), as install does.
    selected_components = selection.implied_components(selected_components)
    components = {}
    for name in selected_components:
        config = selection.components[name]
        kind = config["kind"]
        if kind == "sync":
            projection = "platform_sync_roots"
            destinations = [
                {**_destination(root["target"], home), "type": root["type"], "delete": bool(root.get("delete"))}
                for root in selection.sync_roots_for_platform(config)
            ]
        else:
            projection = "declared_summary"
            destinations = [_destination(target, home) for target in config.get("targets", [])]
        components[name] = {
            "kind": kind,
            "description": config.get("description"),
            "projection": projection,
            "destinations": destinations,
            "managed_sections": config.get("managed_sections", []),
            "dependencies": selection.component_dependencies([name]),
            # The package-list entries it names (installer/Brewfile, linux-packages.txt, mise.toml, uv-tools.toml).
            "packages": {source: list(entries) for source, entries in (config.get("packages") or {}).items()},
        }

    candidate_names = selection.dependency_closure([
        *selected_dependencies, *(dep for component in components.values() for dep in component["dependencies"]),
    ])
    dependencies = {
        name: {
            "description": config.get("description"),
            "selected": name in selected_dependencies,
            "requires": config.get("requires", []),
            "pinned_version": config.get("pinned_version"),
            "minimum_version": config.get("minimum_version"),
        }
        for name, config in selection.dependencies.items() if name in candidate_names
    }
    return {
        "platform": selection.platform.key,
        "home": str(home),
        "target_state": "not_inspected",
        "selection": {
            "components": "explicit" if split_selector(components_raw or "") else "platform_default",
            "dependencies": "explicit" if split_selector(dependencies_raw or "") else "platform_default",
        },
        "components": components,
        "dependencies": dependencies,
        "limitations": [
            "Target paths and symlinks were not inspected. This is not a diff, a preflight or a safety check.",
            "Destinations are not exhaustive: custom merges, retirements, backups and other install effects "
            "are not projected. Runtime path overrides are not evaluated.",
            "Dependency availability, installer choice and conditional actions (such as zsh's Antigen install) "
            "are not evaluated. These are candidates, not predictions of what will be installed.",
        ],
    }


def print_preview(report: dict[str, Any], output_format: str) -> None:
    if output_format == "json":
        print(json.dumps(report, indent=2, sort_keys=True))
        return

    print(f"Bootstrap preview ({report['platform']}): {report['home']}")
    print(f"Components ({report['selection']['components'].replace('_', ' ')}):")
    if not report["components"]:
        print("  (none)")
    for name, config in report["components"].items():
        print(f"  {name} [{config['kind']}]: {config['description'] or ''}")
        if config["projection"] == "declared_summary":
            print("    Declared summary only (not a projected action list)")
        for destination in config["destinations"]:
            if destination["path"] is None:
                print(f"    {destination['declared']} (unresolved)")
            else:
                delete = " (declares stale-path removal)" if destination.get("delete") else ""
                print(f"    {destination['path']}{delete}")
        if config["managed_sections"]:
            print(f"    Managed categories: {', '.join(config['managed_sections'])}")
        if config["dependencies"]:
            print(f"    Component dependencies: {', '.join(config['dependencies'])}")
        if config["packages"]:
            print("    Package lists: " + "; ".join(f"{source} {', '.join(entries)}"
                                                   for source, entries in config["packages"].items()))
    print(f"Dependency candidates (selection: {report['selection']['dependencies'].replace('_', ' ')}):")
    if not report["dependencies"]:
        print("  (none)")
    for name, config in report["dependencies"].items():
        version = f" = {config['pinned_version']}" if config["pinned_version"] else (
            f" >= {config['minimum_version']}" if config["minimum_version"] else ""
        )
        reason = "selected" if config["selected"] else "component dependency or prerequisite"
        requires = f"; requires {', '.join(config['requires'])}" if config["requires"] else ""
        print(f"  {name}{version} ({reason}{requires})")
    print("Limits:")
    for limitation in report["limitations"]:
        print(f"  - {limitation}")
