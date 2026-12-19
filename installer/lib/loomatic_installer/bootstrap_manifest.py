from __future__ import annotations

import re
import sys
from collections.abc import Mapping
from typing import Any

from go_build import GO_PACKAGE
from loomatic_paths import STATE

# The package lists a component's `packages` names entries of (package_lists.SOURCES).
PACKAGE_SOURCES = ("brew", "distro", "mise", "uv")
# A sync root of this type builds a Go command of the repository with the pinned Go (bootstrap_app/gobuild.py): its
# source is the command's package, tools/<unit>/cmd/<binary>, its target the installed file.
GO_SYNC_ROOT = "go"



def go_links(root: dict[str, Any]) -> list[str]:
    """A go sync root's links (`links`, optional): other command names of the same binary, each a managed symlink
    beside its target (in the target's directory) to the target's file name."""
    return [str(link) for link in root.get("links", [])]


def valid_go_links(links: Any, target: str) -> bool:
    """Whether links are a go sync root's valid links: a list of distinct paths, each a file name in the target's
    directory other than the target's own."""
    if not isinstance(links, list) or not links:
        return False
    directory, _, own = target.rpartition("/")
    names = set()
    for link in links:
        if not isinstance(link, str) or "/" not in link:
            return False
        parent, _, name = link.rpartition("/")
        if parent != directory or name in ("", ".", "..", own) or name in names:
            return False
        names.add(name)
    return True

def platform_sync_roots(config: Mapping[str, Any], platform: str) -> list[dict[str, Any]]:
    """The sync roots of a component's config that apply on platform (their `platform` or `platforms`, else all)."""
    matched: list[dict[str, Any]] = []
    for sync_root in config.get("sync_roots", []):
        if sync_root.get("platform") and sync_root["platform"] != platform:
            continue
        if sync_root.get("platforms") and platform not in sync_root["platforms"]:
            continue
        matched.append(sync_root)
    return matched


def builds_go(config: Mapping[str, Any], platform: str) -> bool:
    """Whether the component builds a Go command on platform (a go sync root): it needs the pinned Go."""
    return any(root.get("type") == GO_SYNC_ROOT for root in platform_sync_roots(config, platform))


def installed_marker(name: str) -> str:
    """The opt-in marker of component name: a state file the bootstrap writes when it installs the component.
    Never one of its targets: a tool can write its own config on first launch, which would opt a home in."""
    return f"~/{STATE}/{name}.installed"


PINNED_COMPONENTS = "pinned_components"  # install record key: the machine's pinned selection (--pin-selection)


def pinned_components(record: dict[str, Any]) -> list[str] | None:
    """The component selection an install record pins (`install --components LIST --pin-selection`), or None when
    the machine follows the platform defaults. Present but not a list of names: [""], which no manifest has, so a
    caller validating the names refuses it."""
    pinned = record.get(PINNED_COMPONENTS) if isinstance(record, dict) else None
    if pinned is None:
        return None
    if not isinstance(pinned, list) or not all(isinstance(item, str) and item for item in pinned):
        return [""]
    return list(pinned)


def recorded_components(manifest: dict[str, Any], record: dict[str, Any]) -> set[str]:
    """The components an install record shows installed: those it names (a renamed component also by a former
    name, renamed_from) and those whose adopts_dependencies it lists every one of (a component that now carries
    what used to be a plain dependency: a home that installed the dependency has the component). Names the
    manifest no longer has stay in the set; callers intersect with the components they know."""
    components = manifest.get("components", {}) if isinstance(manifest, dict) else {}
    renamed = {former: name for name, config in components.items() for former in config.get("renamed_from") or []}
    named = record.get("components") if isinstance(record, dict) else None
    listed = record.get("dependencies") if isinstance(record, dict) else None
    dependencies = {item for item in listed or [] if isinstance(item, str)}
    found = {renamed.get(item, item) for item in named or [] if isinstance(item, str)}
    found.update(name for name, config in components.items()
                 if config.get("adopts_dependencies") and set(config["adopts_dependencies"]) <= dependencies)
    return found


def retired_dependencies(manifest: Mapping[str, Any]) -> dict[str, tuple[str, ...]]:
    """[retired.dependencies]: each former dependency name or alias -> the components that carry it now (an empty
    tuple: it is a documented manual step). A --dependencies or overlay [selection] dependencies entry naming one is
    accepted with a deprecation line (retired_dependency_notice); validate_manifest checks the table."""
    retired = manifest.get("retired")
    table = retired.get("dependencies") if isinstance(retired, dict) else None
    if not isinstance(table, dict):
        return {}
    return {name: tuple(item for item in carriers if isinstance(item, str))
            for name, carriers in table.items() if isinstance(carriers, list)}


def retired_dependency_notice(name: str, carriers: tuple[str, ...], where: str, instead: str, *,
                              no_components: str | None = None, ignored: str | None = None) -> str:
    """The deprecation line for retired dependency name used in where (--dependencies, an overlay selection).
    no_components: the run selects no component for it (doctor), said in that phrase ("doctor checks no component
    for a --dependencies name"); the line names the install command instead of claiming the carriers were selected.
    ignored: a command-line list leaves out the overlay's components for it, said in that phrase ("--components (or
    LOOMATIC_PACKAGES) chooses this run's components"); the line says none is added on this run and keeps the
    overlay fix."""
    if not carriers:
        return (f"{where}: {name!r} is no longer a dependency: it is a documented manual step now (docs/package-sources.md, "
                f"\"Package sources\"), so nothing is selected for it; drop it")
    listed = f"{'component' if len(carriers) == 1 else 'components'} {', '.join(carriers)}"
    named = ", ".join(carriers)
    command = f"installer/sync.py install --yes --components {','.join(carriers)}"
    moved = (f"{where}: {name!r} is no longer a dependency: the package lists install it with the {listed} "
             f"(docs/package-sources.md, \"Package sources\")")
    if ignored:
        return f"{moved}; {ignored}, so this run adds none of them for it; name {named} in {instead} and drop {name!r}"
    if no_components:
        return f"{moved}; {no_components}, so nothing is selected for it; install it with {command}"
    return f"{moved}, selected instead; name {named} in {instead} and drop {name!r}"


def warn_deprecated(message: str) -> None:
    """One deprecation line, on stderr: a JSON report on stdout stays parseable."""
    print(f"[bootstrap] Deprecated: {message}", file=sys.stderr)


# The retired dependency engine's tables (#239; every installer method retired in #171): nothing reads them, so a
# manifest declaring one (even empty) is refused rather than silently ignored.
RETIRED_TABLES = (("dependencies",), ("defaults", "dependencies"), ("aliases", "dependencies"))


def validate_manifest(manifest: dict[str, Any]) -> list[str]:
    issues: list[str] = []
    for path in RETIRED_TABLES:
        parent = manifest.get(path[0]) if len(path) > 1 else manifest
        if isinstance(parent, dict) and path[-1] in parent:
            issues.append(f"[{'.'.join(path)}] is retired (the dependency engine, #239): a component's packages (the "
                          "package lists) install a tool, or docs/bootstrap.md names it as a manual step; "
                          "[retired.dependencies] maps a former name to the components carrying it")
    default_lists = manifest.get("defaults", {}).get("components", {}).values()
    defaults = {item for names in default_lists for item in names}
    for name, component in manifest.get("components", {}).items():
        # The configuration-only sync keeps an opt-in component only where its marker shows it installed.
        marker = component.get("installed_marker")
        if (default_lists and name not in defaults and component.get("kind") != "dependencies"
                and marker is None):
            issues.append(f"components.{name}.installed_marker missing: an opt-in component that syncs files needs one")
        elif marker is not None and marker != installed_marker(name):
            # Only the bootstrap writes this state file, never a config the tool creates itself on first launch.
            issues.append(f"components.{name}.installed_marker must be {installed_marker(name)}, "
                          "a state file only the bootstrap writes")
    for name, component in manifest.get("components", {}).items():
        # A renamed component names its former names: the install record and the former marker map to it.
        former = component.get("renamed_from")
        if former is not None and (not isinstance(former, list) or not former
                                   or any(not isinstance(item, str) or item in manifest.get("components", {})
                                          or item == name for item in former)):
            issues.append(f"components.{name}.renamed_from must be a non-empty list of former names no component has")
    retired_names = retired_dependencies(manifest)
    for name, component in manifest.get("components", {}).items():
        # An existing home whose install record lists these former dependencies counts as having the component.
        adopts = component.get("adopts_dependencies")
        if adopts is not None and (not isinstance(adopts, list) or not adopts or any(
                not isinstance(item, str) or name not in retired_names.get(item, ()) for item in adopts)
                or name in defaults):
            issues.append(f"components.{name}.adopts_dependencies must be a non-empty list of former dependencies "
                          "[retired.dependencies] maps to the opt-in component")
    for name, component in manifest.get("components", {}).items():
        # Components selecting it selects too (a harness its toolbelt, agent-shell).
        implies = component.get("implies")
        if implies is not None and (not isinstance(implies, list) or not implies or any(
                not isinstance(item, str) or item == name or item not in manifest.get("components", {})
                for item in implies)):
            issues.append(f"components.{name}.implies must be a non-empty list of other components")
        elif implies is not None and any(manifest["components"][item].get("kind") != "dependencies"
                                         for item in implies):
            # A configuration-only sync installs no package and records no dependencies-kind component the home
            # lacks (effective_components); a file-syncing one would be synced and recorded unasked.
            issues.append(f"components.{name}.implies must name dependencies-kind components only")
    implied_visited: set[str] = set()
    implied_visiting: set[str] = set()

    def visit_implied(name: str) -> None:
        # a -> b -> a (or longer): selection would stop, but the manifest is refused like a requires cycle.
        if name in implied_visiting:
            issues.append(f"components.{name}.implies forms a cycle")
            return
        if name in implied_visited:
            return
        implied_visiting.add(name)
        implies = manifest["components"][name].get("implies")
        if isinstance(implies, list):
            for item in implies:
                if isinstance(item, str) and item != name and item in manifest["components"]:
                    visit_implied(item)
        implied_visiting.remove(name)
        implied_visited.add(name)

    for name in manifest.get("components", {}):
        visit_implied(name)
    for name, component in manifest.get("components", {}).items():
        # A former default: an install without --components keeps it where the home has it (its marker or record).
        former_default = component.get("former_default")
        if former_default is not None and (former_default is not True or name in defaults
                                           or not component.get("installed_marker")):
            issues.append(f"components.{name}.former_default must be true, on an opt-in component with an "
                          "installed_marker")
    for name, component in manifest.get("components", {}).items():
        # The npm --before cutoff for the lockfiles of local Pi packages (npm ci in install_pi_extensions).
        npm_before = component.get("npm_before")
        if npm_before is not None and (component.get("kind") != "sync_pi" or not re.fullmatch(
                r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", str(npm_before))):
            issues.append(f"components.{name}.npm_before must be a UTC timestamp like 2026-11-03T00:00:00Z "
                          "on the sync_pi component")
    for name, component in manifest.get("components", {}).items():
        # The package-list entries it installs (package_lists.py checks them against the lists themselves).
        packages = component.get("packages")
        if packages is not None and (not isinstance(packages, dict) or not packages or any(
                source not in PACKAGE_SOURCES or not isinstance(entries, list) or not entries
                or any(not isinstance(entry, str) or not entry for entry in entries)
                for source, entries in packages.items())):
            issues.append(f"components.{name}.packages must map {', '.join(PACKAGE_SOURCES)} to non-empty lists "
                          "of package-list entries")
    for name, component in manifest.get("components", {}).items():
        # A component names no dependency (#239): what it installs is its packages, which a dependencies-kind
        # component (it syncs no files) cannot do without.
        if "dependencies" in component:
            issues.append(f"components.{name}.dependencies is retired (the dependency engine, #239): name the "
                          "package-list entries it installs in packages")
        elif component.get("kind") == "dependencies" and not component.get("packages"):
            issues.append(f"components.{name}.packages is required: a dependencies-kind component installs only "
                          "its packages")
    for name, component in manifest.get("components", {}).items():
        # A go sync root: a component's command package, built into a file under the home. A sync component may have
        # any sync root; one of another kind (dependencies, a custom kind) only go sync roots, the one kind its own
        # sync does not handle (bootstrap_app/components.py builds them for it).
        for root in component.get("sync_roots", []):
            if root.get("type") != GO_SYNC_ROOT:
                if component.get("kind") != "sync":
                    issues.append(f"components.{name}.sync_roots: a {component.get('kind')} component has only go "
                                  f"sync roots, not {root.get('type')!r} {root.get('source')!r}")
                elif "runs_go" in root and (root.get("type") != "dir" or root["runs_go"] is not True or not any(
                        other.get("type") == GO_SYNC_ROOT for other in component.get("sync_roots", []))):
                    # runs_go: a directory whose files run the component's Go commands (Herdr's plugins, #310)
                    issues.append(f"components.{name}.sync_roots: runs_go = true is a dir sync root's of a component "
                                  f"with a go sync root, not {root.get('type')!r} {root.get('source')!r}")
                continue
            source, target = str(root.get("source", "")), str(root.get("target", ""))
            if (not GO_PACKAGE.fullmatch(source) or not target.startswith("~/")
                    or ".." in target.split("/") or target.endswith("/")
                    or set(root) - {"type", "source", "target", "links", "platform", "platforms"}):
                issues.append(f"components.{name}.sync_roots: a go sync root builds source "
                              "tools/<unit>/cmd/<binary> into the file target (~/...), with no other key than "
                              f"links, platform or platforms, not {source!r} -> {target!r}")
            elif "links" in root and not valid_go_links(root["links"], target):
                issues.append(f"components.{name}.sync_roots: the links of the go sync root {target!r} must be a list "
                              "of distinct other file names in its directory (~/.../<name>)")
    # [retired.dependencies]: each former dependency name or alias, mapped to the components carrying it now.
    retired = manifest.get("retired", {})
    table = retired.get("dependencies", {}) if isinstance(retired, dict) else None
    if not isinstance(retired, dict) or set(retired) - {"dependencies"} or not isinstance(table, dict):
        issues.append("retired must hold only a dependencies table (former name = [components carrying it])")
        table = {}
    for name, carriers in table.items():
        if not isinstance(carriers, list) or any(not isinstance(item, str) or item not in manifest.get("components", {})
                                                 for item in carriers):
            issues.append(f"retired.dependencies.{name} must list the component names carrying it (empty: a "
                          "documented manual step)")
    return issues
