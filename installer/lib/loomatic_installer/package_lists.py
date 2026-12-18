"""The package lists (#171, stage 8a): installer/Brewfile and Brewfile.optional (macOS), installer/linux-packages.txt
(Linux, checked, never installed), installer/mise.toml with its mise.lock, and installer/uv-tools.toml.

A component names the entries it needs in the manifest, per list (`packages = { mise = [...], uv = [...] }`); this
module reads the lists, says which entries a selection needs on a platform, and finds what is inconsistent between
the manifest, the lists and the lock. Standard library only: no package manager is run here.
"""
from __future__ import annotations

import re
import tomllib
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from bootstrap_manifest import builds_go

BREWFILES = ("installer/Brewfile", "installer/Brewfile.optional")
LINUX_PACKAGES = "installer/linux-packages.txt"
MISE_CONFIG = "installer/mise.toml"
MISE_LOCK = "installer/mise.lock"
UV_TOOLS = "installer/uv-tools.toml"
# The lists a component's `packages` may name, and the platforms each serves (mise and uv: both).
SOURCES = {"brew": ("darwin",), "distro": ("linux",), "mise": ("darwin", "linux"), "uv": ("darwin", "linux")}
# The order an explicit install runs them in: the system packages first (they bring mise), then mise, then uv.
ORDER = ("brew", "distro", "mise", "uv")
# mise's name for each platform the bootstrap knows, and the platforms every mise.lock entry covers.
MISE_OS = {"darwin": "macos", "linux": "linux"}
# The `os` values mise knows: another one (darwin for macos) would match no platform and skip every checksum check.
MISE_OS_NAMES = ("linux", "macos", "windows")
LOCK_PLATFORMS = ("linux-arm64", "linux-x64", "macos-arm64", "macos-x64")
# mise 2026.11.8, the oldest in use, reads lockfile format 4 at most (docs/package-sources.md, "mise rules").
MAX_LOCKFILE_VERSION = 4
# Backends whose lock entry carries no per-platform download sha256: npm: (aube) locks the whole dependency graph in a
# sidecar directory beside mise.lock, recorded with its digest; go: builds from source with the host's Go, which checks
# every module against the Go checksum database.
SIDECAR_BACKENDS = ("npm:",)
SOURCE_BACKENDS = ("go:",)
# mise core tools (core:<name>, written bare): mise implements them itself, so a bare key is no registry short name. Node
# runs every npm: key: a component naming one names node too, and mise installs node before them (it refuses an npm:
# tool whose configured node is not installed yet).
CORE_TOOLS = ("node", "go")
NODE = "node"
# Go (core:go): the installer's build toolchain for the repository's Go commands (go_build.py), and the Go the go:
# keys (gopls) build with: a component naming one names go too, and mise installs go before them. The agent toolbelt
# (agent-shell) names it, so every harness machine has it; a selected component with a go sync root implies it
# (selection). It is not linked into ~/.local/bin: the go on PATH stays the user's.
GO = "go"
# mise itself, in the Brewfile and linux-packages.txt: what installs the mise keys (the implied go key's included).
MISE = "mise"
SIDECAR_FILES = ("package.json", "aube-lock.yaml")
UTC_TIMESTAMP = r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z"
EXACT_PIN = r"[A-Za-z0-9_.-]+==[0-9]+(?:\.[0-9]+)+"
# A mise.toml key's exact version: dotted numbers, or the full date a project names its releases by (marksman's
# 2026-02-08); never a prefix, a range or latest.
MISE_VERSION = r"[0-9]+(?:\.[0-9]+)+|[0-9]{4}-[0-9]{2}-[0-9]{2}"
BREW_LINE = re.compile(r'(brew|cask)\s+"([^"]+)"\s*(?:#.*)?')
DISTRO_NAME = re.compile(r"[a-z0-9@._+-]+")


@dataclass
class PackageLists:
    """The lists as read, and the problems met while reading them."""

    root: Path | None = None  # the repository the lists were read from (the npm sidecars sit beside mise.lock)
    brew: dict[str, str] = field(default_factory=dict)  # formula or cask name -> its Brewfile line
    distro: list[str] = field(default_factory=list)
    mise: dict[str, dict[str, Any]] = field(default_factory=dict)  # backend key -> {"version", "os"?}
    mise_lock: dict[str, Any] = field(default_factory=dict)
    uv: dict[str, dict[str, Any]] = field(default_factory=dict)  # tool name -> {"package", "python", ...}
    problems: list[str] = field(default_factory=list)

    def names(self, source: str) -> list[str]:
        return list(self.distro) if source == "distro" else list(getattr(self, source))


def _read_toml(path: Path, problems: list[str]) -> dict[str, Any]:
    try:
        with path.open("rb") as handle:
            return tomllib.load(handle)
    except (OSError, tomllib.TOMLDecodeError) as error:
        problems.append(f"{path.name}: {error}")
        return {}


def load(repo_root: Path) -> PackageLists:
    lists = PackageLists(root=repo_root)
    for relative in BREWFILES:
        try:
            text = (repo_root / relative).read_text()
        except OSError as error:
            lists.problems.append(f"{relative}: {error}")
            continue
        for number, raw in enumerate(text.splitlines(), start=1):
            line = raw.strip()
            if not line or line.startswith("#"):
                continue
            match = BREW_LINE.fullmatch(line)
            if match is None:
                lists.problems.append(f"{relative}:{number}: only `brew \"name\"` and `cask \"name\"` lines are read")
                continue
            if match.group(2) in lists.brew:
                lists.problems.append(f"{relative}:{number}: {match.group(2)} is listed twice")
            lists.brew[match.group(2)] = f'{match.group(1)} "{match.group(2)}"'
    try:
        text = (repo_root / LINUX_PACKAGES).read_text()
    except OSError as error:
        lists.problems.append(f"{LINUX_PACKAGES}: {error}")
        text = ""
    for number, raw in enumerate(text.splitlines(), start=1):
        line = raw.split("#", 1)[0].strip()
        if not line:
            continue
        if not DISTRO_NAME.fullmatch(line) or line in lists.distro:
            lists.problems.append(f"{LINUX_PACKAGES}:{number}: one distinct package name per line, not {line!r}")
            continue
        lists.distro.append(line)
    mise = _read_toml(repo_root / MISE_CONFIG, lists.problems)
    for key, value in (mise.get("tools") or {}).items():
        options = dict(value) if isinstance(value, dict) else {"version": value}
        lists.mise[key] = options
    lists.mise_lock = _read_toml(repo_root / MISE_LOCK, lists.problems)
    uv_tools = _read_toml(repo_root / UV_TOOLS, lists.problems)
    for name, value in (uv_tools.get("tools") or {}).items():
        lists.uv[name] = dict(value) if isinstance(value, dict) else {}
    return lists


def component_packages(manifest: dict[str, Any], name: str) -> dict[str, list[str]]:
    """The package-list entries component name declares, per list (empty when it declares none)."""
    declared = manifest.get("components", {}).get(name, {}).get("packages") or {}
    return {source: list(declared.get(source) or []) for source in ORDER if declared.get(source)}


def mise_platforms(options: dict[str, Any]) -> tuple[str, ...]:
    """The bootstrap platforms a mise.toml tool installs on (its `os` option, else every one)."""
    allowed = options.get("os")
    if not allowed:
        return tuple(MISE_OS)
    return tuple(platform for platform, mise_os in MISE_OS.items() if mise_os in allowed)


def selection(lists: PackageLists, manifest: dict[str, Any], components: list[str] | set[str],
              platform: str) -> dict[str, list[str]]:
    """The entries the components need on platform, per list in ORDER, each once (by component name, then as
    the component lists them)."""
    selected: dict[str, list[str]] = {source: [] for source in ORDER}
    for name in sorted(components):
        for source, entries in component_packages(manifest, name).items():
            if platform not in SOURCES[source]:
                continue
            for entry in entries:
                if source == "mise" and platform not in mise_platforms(lists.mise.get(entry, {})):
                    continue
                if entry not in selected[source]:
                    selected[source].append(entry)
        if (builds_go(manifest.get("components", {}).get(name, {}), platform)
                and platform in mise_platforms(lists.mise.get(GO, {}))):
            # The implied go key, and mise that installs it from the platform's system list (the Brewfile or
            # linux-packages.txt), as a component naming a mise key declares it.
            if GO not in selected["mise"]:
                selected["mise"].append(GO)
            for source in ("brew", "distro"):
                if (platform in SOURCES[source] and MISE in lists.names(source)
                        and MISE not in selected[source]):
                    selected[source].append(MISE)
    return selected


def uses_package_lists(manifest: dict[str, Any]) -> bool:
    return any(config.get("packages") for config in manifest.get("components", {}).values())


def problems(lists: PackageLists, manifest: dict[str, Any]) -> list[str]:
    """What is wrong between the manifest's `packages`, the lists and mise.lock (empty: consistent)."""
    issues = list(lists.problems)
    claimed: dict[str, set[str]] = {source: set() for source in ORDER}
    for name in manifest.get("components", {}):
        for source, entries in component_packages(manifest, name).items():
            for entry in entries:
                claimed[source].add(entry)
                if entry not in lists.names(source):
                    issues.append(f"components.{name}.packages.{source} names {entry}, which its list does not have")
            if source == "mise" and NODE not in entries and any(entry.startswith(SIDECAR_BACKENDS) for entry in entries):
                issues.append(f"components.{name}.packages.mise names npm: keys without {NODE}, which runs them and "
                              "mise installs first")
            if source == "mise" and GO not in entries and any(entry.startswith(SOURCE_BACKENDS) for entry in entries):
                issues.append(f"components.{name}.packages.mise names go: keys without {GO}, which builds them and "
                              "mise installs first")
    for source in ORDER:
        for entry in lists.names(source):
            if entry not in claimed[source]:
                issues.append(f"{source} list entry {entry} belongs to no component's packages")
    version = lists.mise_lock.get("lockfile_version")
    if isinstance(version, bool) or not isinstance(version, int) or not 1 <= version <= MAX_LOCKFILE_VERSION:
        issues.append(f"{MISE_LOCK}: lockfile_version must be an integer from 1 to {MAX_LOCKFILE_VERSION} (mise "
                      f"2026.11.8 reads no newer format; lock with the oldest mise in use), not {version!r}")
    locked = lists.mise_lock.get("tools") or {}
    for key, options in lists.mise.items():
        pinned = str(options.get("version", ""))
        allowed = options.get("os")
        if allowed is not None and (not isinstance(allowed, list) or not allowed):
            issues.append(f"{MISE_CONFIG}: {key} os must be a list of {', '.join(MISE_OS_NAMES)}, not {allowed!r}")
        for name in allowed if isinstance(allowed, list) else []:
            if name not in MISE_OS_NAMES:
                issues.append(f"{MISE_CONFIG}: {key} os names {name}, which mise does not know "
                              f"({', '.join(MISE_OS_NAMES)})")
        if ":" not in key and key not in CORE_TOOLS:
            issues.append(f"{MISE_CONFIG}: {key} must name its backend (aqua:, github:, npm:...), never a registry "
                          "short name")
        if not re.fullmatch(MISE_VERSION, pinned):
            issues.append(f"{MISE_CONFIG}: {key} must pin an exact version, not {pinned!r}")
        entries = [entry for entry in locked.get(key) or [] if str(entry.get("version")) == pinned]
        if len(entries) != 1:
            issues.append(f"{MISE_LOCK}: {key} {pinned} must be locked exactly once (mise lock, never --upgrade)")
            continue
        if key.startswith(SIDECAR_BACKENDS):
            issues.extend(sidecar_problems(lists, key, pinned, options, entries[0]))
            continue
        if key.startswith(SOURCE_BACKENDS):
            continue
        for platform in LOCK_PLATFORMS:
            if platform.split("-")[0] not in (MISE_OS[name] for name in mise_platforms(options)):
                continue
            locked_platform = entries[0].get(f"platforms.{platform}") or {}
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", str(locked_platform.get("checksum", ""))):
                issues.append(f"{MISE_LOCK}: {key} {pinned} has no sha256 checksum for {platform}")
    for name, options in lists.uv.items():
        package = str(options.get("package", ""))
        if not re.fullmatch(EXACT_PIN, package) or package.partition("==")[0] != name:
            issues.append(f"{UV_TOOLS}: tools.{name}.package must be {name}==<exact version>, not {package!r}")
        if not re.fullmatch(r"[0-9]+\.[0-9]+", str(options.get("python", ""))):
            issues.append(f"{UV_TOOLS}: tools.{name}.python must be a major.minor version")
        if not re.fullmatch(UTC_TIMESTAMP, str(options.get("exclude-newer", ""))):
            issues.append(f"{UV_TOOLS}: tools.{name}.exclude-newer must be a UTC timestamp like 2026-12-01T00:00:00Z")
        extras = options.get("with", [])
        if not isinstance(extras, list) or any(not re.fullmatch(EXACT_PIN, str(item)) for item in extras):
            issues.append(f"{UV_TOOLS}: tools.{name}.with must list exact pins")
        unknown = set(options) - {"package", "python", "exclude-newer", "with"}
        if unknown:
            issues.append(f"{UV_TOOLS}: tools.{name} has unknown keys {', '.join(sorted(unknown))}")
    return issues


def sidecar_problems(lists: PackageLists, key: str, pinned: str, options: dict[str, Any],
                     entry: dict[str, Any]) -> list[str]:
    """An npm: key's lock: its minimum_release_age cutoff in mise.toml, and the aube sidecar mise.lock records (a
    directory beside it with the graph's package.json and aube-lock.yaml, and its digest)."""
    issues = []
    if not re.fullmatch(UTC_TIMESTAMP, str(options.get("minimum_release_age", ""))):
        issues.append(f"{MISE_CONFIG}: {key} must set minimum_release_age to a UTC timestamp like "
                      "2026-12-01T00:00:00Z (the former npm --before cutoff)")
    aube = entry.get("aube") if isinstance(entry.get("aube"), dict) else {}
    path = str(aube.get("path", ""))
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", str(aube.get("digest", ""))) or not path:
        issues.append(f"{MISE_LOCK}: {key} {pinned} has no aube sidecar with a sha256 digest")
        return issues
    sidecar = Path(path)
    if sidecar.is_absolute() or ".." in sidecar.parts or sidecar.parts[:2] != (".mise", "locks"):
        issues.append(f"{MISE_LOCK}: {key} {pinned} sidecar {path} must be a .mise/locks directory beside it")
    elif lists.root is not None:
        directory = lists.root / Path(MISE_LOCK).parent / sidecar
        missing = [name for name in SIDECAR_FILES if not (directory / name).is_file()]
        if missing:
            issues.append(f"{MISE_LOCK}: {key} {pinned} sidecar {path} lacks {', '.join(missing)}")
    return issues
