from __future__ import annotations

import re
import sys
from collections.abc import Mapping
from typing import Any

from loomatic_paths import STATE

NON_PACKAGE = {
    "archive-release",
    "download-file",
    "download-binary",
    "gh-release",
    "nvm-install-script",
}
FLOATING_URL_MARKERS = ("/latest/", "/main/", "/master/", "/HEAD/")
MANAGED_METHODS = {"archive-release", "uv-tool", "npm-global"}
# A dependency limited to some platforms (`platforms`) names these bootstrap platform keys.
PLATFORMS = {"darwin", "linux"}
# The package lists a component's `packages` names entries of (package_lists.SOURCES).
PACKAGE_SOURCES = ("brew", "distro", "mise", "uv")


def _is_digest(value: object) -> bool:
    return isinstance(value, str) and len(value) == 64 and all(char in "0123456789abcdef" for char in value.lower())


def _is_commit(value: object) -> bool:
    return isinstance(value, str) and len(value) == 40 and all(char in "0123456789abcdef" for char in value.lower())


def _installer_urls(installer: dict[str, Any]) -> list[str]:
    values: list[str] = []
    url = installer.get("url")
    if isinstance(url, str):
        values.append(url)
    urls = installer.get("urls", {})
    if isinstance(urls, dict):
        values.extend(value for value in urls.values() if isinstance(value, str))
    return values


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
                              alias: bool = False, no_components: str | None = None) -> str:
    """The deprecation line for retired dependency name used in where (--dependencies, an overlay selection).
    alias: name is still a dependency alias (full, base) whose other members it keeps selecting, so the line never
    says to drop it. no_components: the run selects no component for it (deps install, install --deps-only, doctor),
    said in that phrase ("deps install installs no component"); the line names the install command instead of
    claiming the carriers were selected."""
    if not carriers:
        return (f"{where}: {name!r} is no longer a dependency: it is a documented manual step now (docs/bootstrap.md, "
                f"\"Package sources\"), so nothing is selected for it; drop it")
    listed = ", ".join(carriers)
    noun = "component" if len(carriers) == 1 else "components"  # full and base: nvim and toolkit
    command = f"installer/sync.py install --yes --components {','.join(carriers)}"
    if alias:
        moved = (f"{where}: {name!r} is still a dependency alias, but part of it is no longer a dependency: the package "
                 f"lists install that part with the {noun} {listed} (docs/bootstrap.md, \"Package sources\")")
        if no_components:
            return (f"{moved}; {no_components}, so only the alias's remaining members are selected; install that part "
                    f"with {command}")
        return (f"{moved}, selected alongside the alias's remaining members; name {listed} in {instead} too and keep "
                f"{name!r} for its remaining members")
    moved = (f"{where}: {name!r} is no longer a dependency: the package lists install it with the {noun} {listed} "
             f"(docs/bootstrap.md, \"Package sources\")")
    if no_components:
        return f"{moved}; {no_components}, so nothing is selected for it; install it with {command}"
    return f"{moved}, selected instead; name {listed} in {instead} and drop {name!r}"


def warn_deprecated(message: str) -> None:
    """One deprecation line, on stderr: a JSON report on stdout stays parseable."""
    print(f"[bootstrap] Deprecated: {message}", file=sys.stderr)


def validate_manifest(manifest: dict[str, Any]) -> list[str]:
    issues: list[str] = []
    dependencies = manifest.get("dependencies", {})
    for name, config in dependencies.items():
        if "depends_on" in config:
            issues.append(f"dependencies.{name}.depends_on is unsupported; use requires")
        requirements = config.get("requires", [])
        if not isinstance(requirements, list) or any(not isinstance(item, str) for item in requirements):
            issues.append(f"dependencies.{name}.requires must be a list of dependency names")
            requirements = []
        for requirement in requirements:
            if requirement not in dependencies:
                issues.append(f"dependencies.{name}.requires references unknown dependency {requirement}")
        # minimum_version is a floor; pinned_version is exact (older and newer are wrong).
        if config.get("minimum_version") and config.get("pinned_version"):
            issues.append(f"dependencies.{name} must define minimum_version or pinned_version, not both")
        bound = "pinned_version" if config.get("pinned_version") else "minimum_version"
        version_fields = ("version_command", "version_regex", bound)
        configured_version_fields = [field for field in version_fields if config.get(field)]
        if configured_version_fields and len(configured_version_fields) != len(version_fields):
            issues.append(f"dependencies.{name} must define version_command, version_regex, and minimum_version or pinned_version together")
        if len(configured_version_fields) == len(version_fields):
            try:
                pattern = re.compile(str(config["version_regex"]))
                if pattern.groups < 1:
                    issues.append(f"dependencies.{name}.version_regex must capture the numeric version")
            except re.error:
                issues.append(f"dependencies.{name}.version_regex is invalid")
            version = str(config[bound])
            if not version.split(".") or any(not part.isdigit() for part in version.split(".")):
                issues.append(f"dependencies.{name}.{bound} must be dotted numeric")
        if config.get("pinned_version"):
            for installer_name, installer in config.get("installers", {}).items():
                package = str(installer.get("package", ""))
                versions = [installer["version"]] if "version" in installer else []
                if installer.get("method") == "npm-global":
                    versions.append(package.rpartition("@")[2])
                    # A pin must resolve the same transitive set on every machine (npm --before).
                    if config.get("managed_only") and not installer.get("before"):
                        issues.append(f"dependencies.{name}.installers.{installer_name} must set before for a managed npm pin")
                if installer.get("method") == "uv-tool":
                    versions.append(package.partition("==")[2])
                    # A pin must resolve the same transitive set on every machine.
                    if not installer.get("exclude_newer"):
                        issues.append(f"dependencies.{name}.installers.{installer_name} must set exclude_newer for a pinned uv tool")
                if installer.get("method") in ("package", "brew-cask") or not versions:
                    issues.append(f"dependencies.{name}.installers.{installer_name} must install the pinned version")
                for version in versions:
                    if str(version) != str(config["pinned_version"]):
                        issues.append(f"dependencies.{name}.installers.{installer_name} installs {version}, not pinned {config['pinned_version']}")
                # A vendor that addresses its release artifacts by commit (Rex) names that commit instead: the
                # pin is the version, release_commit the build it is, and every URL must name one of them.
                commit = installer.get("release_commit")
                if commit is not None and not _is_commit(commit):
                    issues.append(f"dependencies.{name}.installers.{installer_name}.release_commit must be a 40-hex commit")
                for url in [installer.get("url"), *installer.get("urls", {}).values()]:
                    if url and f"{config['pinned_version']}" not in str(url) and not (
                            _is_commit(commit) and f"/{commit}/" in str(url)):
                        issues.append(f"dependencies.{name}.installers.{installer_name} URL is not version-exact: {url}")

        if config.get("managed_only"):
            # Only the bootstrap-managed copy behind ~/.local/bin satisfies the pin.
            installers = config.get("installers", {})
            if not config.get("pinned_version"):
                issues.append(f"dependencies.{name}.managed_only requires pinned_version")
            if set(installers) != {"default"} or installers["default"].get("method") not in MANAGED_METHODS:
                issues.append(f"dependencies.{name}.managed_only requires one default archive-release, uv-tool or npm-global installer")
            elif installers["default"].get("method") == "npm-global" and (
                    "packages" in installers["default"] or not installers["default"].get("package")):
                # The managed root is ~/.local/lib/node_modules/<package>: exactly one package.
                issues.append(f"dependencies.{name}.managed_only npm-global installs exactly one package")

        fallback = config.get("fallback_installer")
        fallback_names = fallback.values() if isinstance(fallback, dict) else ([fallback] if fallback else [])
        for fallback_name in fallback_names:
            if fallback_name not in config.get("installers", {}):
                issues.append(f"dependencies.{name}.fallback_installer references missing installer {fallback_name}")

        platforms = config.get("platforms")
        if platforms is not None and (not isinstance(platforms, list) or not platforms
                                      or any(item not in PLATFORMS for item in platforms)):
            issues.append(f"dependencies.{name}.platforms must be a non-empty list of {', '.join(sorted(PLATFORMS))}")

        node_version = config.get("node_version")
        if node_version is not None and (not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", str(node_version))
                                         or name != "pi-coding-agent"):
            # The Pi shim runs ~/.nvm/versions/node/v<node_version>/bin/node, the same on every machine.
            issues.append(f"dependencies.{name}.node_version must be an exact Node version, and only Pi has one")

        for installer_name, installer in config.get("installers", {}).items():
            before = installer.get("before")
            if before is not None and (installer.get("method") != "npm-global" or not re.fullmatch(
                    r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", str(before))):
                issues.append(f"dependencies.{name}.installers.{installer_name}.before must be a UTC timestamp like "
                              "2026-11-21T00:00:00Z on an npm-global installer")
            if installer.get("method") == "uv-tool":
                prefix = f"dependencies.{name}.installers.{installer_name}"
                if not re.fullmatch(r"[a-zA-Z0-9_.-]+==[0-9]+(?:\.[0-9]+)+", str(installer.get("package", ""))):
                    issues.append(f"{prefix}.package requires an exact numeric pin")
                if not re.fullmatch(r"[0-9]+\.[0-9]+", str(installer.get("python", ""))):
                    issues.append(f"{prefix}.python requires a major.minor version")
                if "uv" not in requirements:
                    issues.append(f"dependencies.{name}.requires must include uv")
                exclude_newer = installer.get("exclude_newer")
                if exclude_newer is not None and not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", str(exclude_newer)):
                    issues.append(f"{prefix}.exclude_newer must be a UTC timestamp like 2026-09-02T00:00:00Z")
            if installer.get("method") == "brew-cask" and not isinstance(installer.get("adopt", False), bool):
                issues.append(f"dependencies.{name}.installers.{installer_name}.adopt must be true or false")
            without_homebrew = installer.get("without_homebrew")
            if without_homebrew is not None and (installer.get("method") != "brew-cask"
                                                 or not isinstance(without_homebrew, str) or not without_homebrew.strip()):
                # The hint a Mac without Homebrew logs instead of failing: how to install the app by hand.
                issues.append(f"dependencies.{name}.installers.{installer_name}.without_homebrew must be a non-empty "
                              "hint on a brew-cask installer")
            if installer.get("method") == "herdr-core-release" and not str(
                    installer.get("manifest_url", "")).startswith("https://"):
                # The manifest gives each build's SHA-256: it is only as trustworthy as the https origin serving it.
                issues.append(f"dependencies.{name}.installers.{installer_name}.manifest_url must be an https URL")
            if installer.get("method") not in NON_PACKAGE:
                continue
            prefix = f"dependencies.{name}.installers.{installer_name}"
            urls = _installer_urls(installer)
            if not urls:
                issues.append(f"{prefix}.url or urls missing")
                continue
            if any(marker in url for marker in FLOATING_URL_MARKERS for url in urls):
                issues.append(f"{prefix} uses a floating download URL")
            if installer.get("method") in {"download-file", "nvm-install-script"} and not _is_commit(installer.get("revision")):
                issues.append(f"{prefix}.revision must be an immutable commit SHA")
            digest = installer.get("sha256")
            if isinstance(digest, str):
                if len(urls) != 1 or not _is_digest(digest):
                    issues.append(f"{prefix}.sha256 must be a SHA-256 digest for its single URL")
                continue
            if not isinstance(digest, dict):
                issues.append(f"{prefix}.sha256 missing")
                continue
            for url in urls:
                if not _is_digest(digest.get(url)):
                    issues.append(f"{prefix}.sha256 missing or invalid for {url}")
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
        # An existing home whose install record lists these dependencies counts as having the component: its own,
        # or former ones [retired.dependencies] maps to it.
        adopts = component.get("adopts_dependencies")
        if adopts is not None and (not isinstance(adopts, list) or not adopts or any(
                not isinstance(item, str) or (item not in (component.get("dependencies") or [])
                                              and name not in retired_names.get(item, ())) for item in adopts)
                or name in defaults):
            issues.append(f"components.{name}.adopts_dependencies must be a non-empty list of the opt-in "
                          "component's own dependencies or former ones [retired.dependencies] maps to it")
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
        wanted = component.get("dependencies")
        if wanted is None and (component.get("kind") != "dependencies" or component.get("packages")):
            continue
        if not isinstance(wanted, list) or not wanted or any(not isinstance(item, str) for item in wanted):
            issues.append(f"components.{name}.dependencies must be a non-empty list of dependency names")
            continue
        for item in wanted:
            if item not in dependencies:
                issues.append(f"components.{name}.dependencies references unknown dependency {item}")
    visited: set[str] = set()
    visiting: set[str] = set()

    def visit(name: str) -> None:
        if name in visiting:
            issues.append(f"dependencies.{name}.requires forms a cycle")
            return
        if name in visited:
            return
        visiting.add(name)
        requirements = dependencies[name].get("requires", [])
        if isinstance(requirements, list):
            for requirement in requirements:
                if isinstance(requirement, str) and requirement in dependencies:
                    visit(requirement)
        visiting.remove(name)
        visited.add(name)

    for name in dependencies:
        visit(name)
    # [retired.dependencies]: a former name or alias only (never a current one), each mapped to components.
    retired = manifest.get("retired", {})
    table = retired.get("dependencies", {}) if isinstance(retired, dict) else None
    if not isinstance(retired, dict) or set(retired) - {"dependencies"} or not isinstance(table, dict):
        issues.append("retired must hold only a dependencies table (former name = [components carrying it])")
        table = {}
    aliases = manifest.get("aliases", {}).get("dependencies", {})
    for name, carriers in table.items():
        # An alias may keep a key while it lists carriers: its packages that moved (full's toolkit tools).
        if name in dependencies or name in aliases and not carriers:
            issues.append(f"retired.dependencies.{name} is still a dependency or an alias")
        if not isinstance(carriers, list) or any(not isinstance(item, str) or item not in manifest.get("components", {})
                                                 for item in carriers):
            issues.append(f"retired.dependencies.{name} must list the component names carrying it (empty: a "
                          "documented manual step)")
    return issues
