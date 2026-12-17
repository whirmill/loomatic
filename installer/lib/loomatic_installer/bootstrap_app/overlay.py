"""The user's overlay: machine-local files from a directory of their own, installed over the managed baseline.

An overlay is a directory (often a private Git repository, never this one) holding OVERLAY_MANIFEST:

    format = 1

    [files]                              # every machine: target = source (relative to the overlay)
    "~/.config/loomatic/profile.toml" = "profile.toml"
    "~/.gitconfig.local" = "gitconfig.local"

    [machines.box2.files]                # only with --overlay-machine box2; wins over [files] for a target
    "~/.config/mux/routing.toml" = "box2/routing.toml"

    [selection]                          # optional components and dependencies to install with the defaults
    components = ["posting", "toolkit"]
    dependencies = ["full"]              # a dependency or a dependency alias

    [machines.box2.selection]            # added to [selection] with --overlay-machine box2
    components = ["lazydocker"]

A target must be one of ALLOWED_TARGETS, the machine-local files Loomatic reads and leaves to the user; secret
paths (DENIED_TARGETS, SECRET_PATTERNS) are refused by name before any file is read, and a source holding a
private key is refused without printing it. The files are copied (never linked) before the components sync:
the contracts render with the overlay's profile and the Codex config merges its config.local.toml in the same
run. A target whose
content changes is backed up first, like every other managed target; an identical one is left alone.

The selection (OverlaySelection) only names manifest items, never paths: an install without --components
(--dependencies) adds them to the platform defaults; the names are checked against the manifest by load_overlay,
every machine's section included, and a name the manifest renamed (renamed_from) maps to the current one.
"""
from __future__ import annotations

import fnmatch
import importlib.util
import os
import sys
import tomllib
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import billing_config
from bootstrap_manifest import retired_dependencies, retired_dependency_notice, warn_deprecated
from runner import BootstrapError
from bootstrap_sync import atomic_write_bytes
from render_contracts import INSTALLED as CONTRACTS, PROFILE, parse_profile

OVERLAY_MANIFEST = "loomatic-overlay.toml"
OVERLAY_FORMAT = 1
MAX_SOURCE_BYTES = 1 << 20  # a machine-local config file, not a payload
PRIVATE_KEY_MARKER = b"PRIVATE KEY-----"
MUX_BACKENDS = ("rex", "herdr")  # mux_dispatch.core.BACKENDS: the values `backend` in ~/.config/mux/config.toml takes
MUX_CONFIG = "~/.config/mux/config.toml"
MUX_BACKEND_SECTION = "--mux-backend"  # the OverlayFile.section of the file install --mux-backend writes
# What the choice means, shown by the TUI and the install's next steps (docs/mux.md, Backend choice).
MUX_BACKEND_MEANING = ("this machine's multiplexer outside a Rex or Herdr session (inside one, the session decides) "
                       "and the backend component its default install brings (one backend per machine; the other is "
                       "opt-in, and one the home has stays)")
MUX_BACKEND_LINUX = "on Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI"
# How a machine told nothing chooses its backend (and so the backend component its default selection installs).
MUX_BACKEND_CHOICE = ("install --yes --mux-backend rex|herdr (or `mux backend set rex|herdr`, then an install "
                      "brings its component)")


@dataclass(frozen=True)
class AllowedTarget:
    """A machine-local file an overlay may install: the mode a new file gets, how its content is checked,
    and the components that render from it, each with the home file showing it is installed (synced again when the
    overlay changes the file)."""

    mode: int
    check: str  # profile: the contract profile schema; mux-config: TOML with a valid backend; billing: the billing
    # overrides' schema (billing_config); toml: valid TOML; text: UTF-8
    dependents: tuple[tuple[str, str], ...] = ()  # (component, installed marker relative to the home)
    xdg_config: str | None = None  # the path under ${XDG_CONFIG_HOME:-~/.config} its reader uses


# Keys are written as in the manifest. Extend this table (with its docs/bootstrap.md row) to allow another file.
# The profile has two: its path and the former one (render_contracts reads that only when the new one is missing), so
# an overlay naming either works; one machine may not get both.
ALLOWED_TARGETS: dict[str, AllowedTarget] = {
    "~/" + PROFILE: AllowedTarget(0o644, "profile", dependents=tuple(CONTRACTS.items())),
    "~/.config/mux/routing.toml": AllowedTarget(0o644, "toml", xdg_config="mux/routing.toml"),
    # This machine's multiplexer backend outside a Rex or Herdr session (`mux backend set`, docs/mux.md).
    "~/.config/mux/config.toml": AllowedTarget(0o644, "mux-config", xdg_config="mux/config.toml"),
    "~/.codex/config.local.toml": AllowedTarget(0o600, "toml", dependents=(("codex", ".codex/config.toml"),)),
    # The Claude Code and Antigravity billing overrides (billing_config, issue #160), read only by their mergers.
    "~/" + billing_config.BILLING_LOCAL: AllowedTarget(0o644, "billing", dependents=(
        ("claude", ".claude/settings.json"), ("antigravity", ".gemini/antigravity-cli/settings.json"))),
    "~/.ssh/config.local": AllowedTarget(0o600, "text"),
    "~/.gitconfig.local": AllowedTarget(0o644, "text"),
    # direnv's user config: helper functions an .envrc calls (paths only, never secrets) and its [global] options.
    "~/.config/direnv/direnvrc": AllowedTarget(0o644, "text", xdg_config="direnv/direnvrc"),
    "~/.config/direnv/direnv.toml": AllowedTarget(0o644, "toml", xdg_config="direnv/direnv.toml"),
}
# Refused by name even if a future allow-list entry matched them: secrets stay outside any overlay.
DENIED_TARGETS = (
    "~/.config/zsh/secrets.zsh",
    "~/.claude.json",
    "~/.netrc",
    "~/.git-credentials",
    "~/.codex/auth.json",
    "~/.pi/agent/auth.json",
)
SECRET_PATTERNS = (
    "*secret*", "*token*", "*credential*", "*password*", "*auth.json", "*.pem", "*.key", "*.p12", "*.pfx",
    "id_*", "*_rsa", "*_ed25519", "*_ecdsa", "*.kubeconfig", "*session*",
)
SECRET_DIRECTORIES = ("~/.gnupg", "~/.aws", "~/.azure", "~/.kube", "~/.docker", "~/.config/gh", "~/.claude/projects",
                      "~/.codex/sessions", "~/.pi/agent/sessions")


@dataclass(frozen=True)
class OverlayFile:
    target_name: str  # as written in the manifest (an ALLOWED_TARGETS key)
    source: Path
    target: Path
    content: bytes
    mode: int
    section: str  # "files" or "machines.<label>.files"


SELECTION_KINDS = {"components": "component names", "dependencies": "dependency or dependency alias names"}
# Names Loomatic removed, per selection kind -> the docs/bootstrap.md section that says what replaced them. A selection
# (overlay or command line) naming one still fails closed, but says it was removed rather than unknown.
RETIRED = {"Ghostty and the tmux profile": {"components": ("ghostty", "tmux"), "dependencies": ("ghostty-font", "tmux")},
           "delta, glow, Elixir, gh-dash, lnav and jless": {
               "components": ("delta", "glow", "gh-dash", "lnav-jless"),
               "dependencies": ("delta", "glow", "gh-dash", "lnav", "jless", "elixir", "lsp-elixir")},
           "chafa and yaml-tools": {"dependencies": ("chafa", "yaml-tools")},
           "yazi": {"components": ("yazi",), "dependencies": ("yazi",)}}
RETIRED_NAMES = {kind: {name: f'docs/bootstrap.md, "Retired: {section}"' for section, kinds in RETIRED.items()
                        for name in kinds.get(kind, ())} for kind in SELECTION_KINDS}


def removed_names(kind: str, names: Iterable[str]) -> str:
    """Names of kind that Loomatic removed, said so with the section that explains each, or ''."""
    retired = RETIRED_NAMES.get(kind, {})
    return "; ".join(f"{name!r} was removed from Loomatic ({retired[name]})" for name in names if name in retired)


@dataclass(frozen=True)
class SelectionCatalog:
    """The names a selection may use, from the bootstrap manifest: each accepted name -> the manifest items it
    selects (itself; a dependency alias's members; a former name's current one, renamed_from)."""

    components: Mapping[str, tuple[str, ...]]
    dependencies: Mapping[str, tuple[str, ...]]
    # [retired.dependencies]: a former dependency name or alias -> the components that carry it now (empty: a
    # documented manual step), accepted with a deprecation line.
    retired_dependencies: Mapping[str, tuple[str, ...]] = field(default_factory=dict)

    @classmethod
    def of(cls, manifest: Mapping[str, Any]) -> SelectionCatalog:
        def names(section: str, aliases: Mapping[str, Any]) -> dict[str, tuple[str, ...]]:
            items = manifest.get(section, {})
            known = {name: (name,) for name in items}
            for alias, members in aliases.items():  # an alias wins over a name, as in --dependencies
                if isinstance(members, list):
                    known[alias] = tuple(member for member in members if isinstance(member, str))
            for name, config in items.items():
                former = config.get("renamed_from") if isinstance(config, dict) else None
                for old in former if isinstance(former, list) else ():
                    if isinstance(old, str) and old not in known:
                        known[old] = (name,)
            return known
        aliases = manifest.get("aliases", {}).get("dependencies", {})
        return cls(names("components", {}), names("dependencies", aliases if isinstance(aliases, dict) else {}),
                   retired_dependencies(manifest))


@dataclass(frozen=True)
class RetiredName:
    """A retired dependency name ([retired.dependencies]) an overlay section's dependencies list names."""

    section: str
    name: str
    carriers: tuple[str, ...]  # the components carrying it now (empty: a documented manual step)
    alias: bool  # still a dependency alias (full, base), whose remaining members it keeps selecting

    def notice(self, ignored: str | None = None) -> str:
        """Its deprecation line; ignored: why this run adds no overlay component for it (a command-line list)."""
        return retired_dependency_notice(self.name, self.carriers, f"overlay: [{self.section}] dependencies",
                                         f"[{self.section}] components", alias=self.alias, ignored=ignored)


@dataclass(frozen=True)
class OverlaySelection:
    """The optional components and dependencies an overlay selects for this machine: [selection], then
    [machines.<label>.selection], as manifest names (aliases expanded, renamed names mapped), in order. The components
    its retired dependency names select are kept apart (retired_components): they come from a dependencies list, so
    either command-line list (--components or --dependencies) leaves them out."""

    components: tuple[str, ...] = ()
    dependencies: tuple[str, ...] = ()
    sections: tuple[str, ...] = ()  # the sections that contributed, for the log
    retired: tuple[RetiredName, ...] = ()  # the retired dependency names it mapped, once each
    retired_components: tuple[str, ...] = ()  # the components carrying them

    @property
    def deprecations(self) -> tuple[str, ...]:
        """One line per retired dependency name, as an install adding their components logs it."""
        return tuple(item.notice() for item in self.retired)

    def __bool__(self) -> bool:
        return bool(self.components or self.dependencies or self.retired_components)


@dataclass(frozen=True)
class OverlayPlan:
    root: Path
    machine: str | None
    files: tuple[OverlayFile, ...]
    selection: OverlaySelection = OverlaySelection()

    def changed(self) -> list[OverlayFile]:
        """The files whose target is missing or holds other bytes (read here only to compare, never shown)."""
        return [item for item in self.files if current_bytes(item.target) != item.content]


def current_bytes(path: Path) -> bytes | None:
    if path.is_symlink() or not path.is_file():
        return None
    try:
        return path.read_bytes()
    except OSError:
        return None


def secret_reason(name: str) -> str | None:
    """Why a target or source path looks like a secret (auth store, token, key, session), else None."""
    lowered = name.lower()
    if lowered in DENIED_TARGETS:
        return "a secrets file"
    if any(lowered == directory or lowered.startswith(directory + "/") for directory in SECRET_DIRECTORIES):
        return "inside a credentials directory"
    if lowered.startswith("~/.ssh/") and lowered != "~/.ssh/config.local":
        return "an SSH key or identity path"
    for part in Path(lowered).parts:
        for pattern in SECRET_PATTERNS:
            if fnmatch.fnmatchcase(part, pattern):
                return f"its name matches the secret pattern {pattern!r}"
    return None


def resolve_target(name: str, home: Path, env: Mapping[str, str]) -> Path:
    """The installed path of an allowed target under home; an XDG target follows XDG_CONFIG_HOME like its reader,
    and must stay inside home."""
    allowed = ALLOWED_TARGETS[name]
    if allowed.xdg_config is not None and env.get("XDG_CONFIG_HOME"):
        base = Path(env["XDG_CONFIG_HOME"])
        if not base.is_absolute():
            raise BootstrapError(f"overlay: XDG_CONFIG_HOME must be absolute for {name} (it is {base})")
        target = base / allowed.xdg_config
        if not target.resolve(strict=False).is_relative_to(home.resolve(strict=False)):
            raise BootstrapError(f"overlay: {name} resolves to {target} through XDG_CONFIG_HOME, outside --home {home}; "
                                 "unset XDG_CONFIG_HOME or point it inside the home")
        return target
    return home / name[2:]


def read_source(root: Path, relative: object, target_name: str) -> tuple[Path, bytes]:
    """The source file named for target_name, read after its path checks: a relative path inside the overlay, a
    regular file (no symlink anywhere below the overlay root), not secret-looking, small, no private key."""
    where = f"overlay target {target_name}"
    if not isinstance(relative, str) or not relative.strip():
        raise BootstrapError(f"{where}: the source must be a non-empty path relative to the overlay")
    candidate = Path(relative)
    if candidate.is_absolute() or ".." in candidate.parts:
        raise BootstrapError(f"{where}: the source {relative!r} must stay inside the overlay (no absolute path or ..)")
    if reason := secret_reason(candidate.as_posix()):
        raise BootstrapError(f"{where}: refused source {relative!r}, {reason}; secrets never go in an overlay")
    current = root
    for part in candidate.parts:
        current = current / part
        if current.is_symlink():
            raise BootstrapError(f"{where}: the source {relative!r} goes through a symlink ({current}); "
                                 "use regular files inside the overlay")
    if not current.is_file():
        raise BootstrapError(f"{where}: the source {current} is missing or not a regular file")
    size = current.stat().st_size
    if size > MAX_SOURCE_BYTES:
        raise BootstrapError(f"{where}: the source {current} is {size} bytes (limit {MAX_SOURCE_BYTES})")
    content = current.read_bytes()
    if PRIVATE_KEY_MARKER in content:
        raise BootstrapError(f"{where}: refused source {current}, it holds a private key; secrets never go in an overlay")
    return current, content


def check_content(name: str, source: Path, content: bytes) -> None:
    """Refuse content its reader would reject, before anything is written; errors name the file, never its text."""
    check = ALLOWED_TARGETS[name].check
    try:
        text = content.decode("utf-8")
    except UnicodeDecodeError:
        raise BootstrapError(f"overlay: {source} (for {name}) is not UTF-8 text") from None
    if check == "profile":
        try:
            parse_profile(text, str(source))
        except ValueError as error:
            raise BootstrapError(f"overlay: {error}") from None
    elif check in ("toml", "mux-config"):
        try:
            data = tomllib.loads(text)
        except tomllib.TOMLDecodeError as error:
            raise BootstrapError(f"overlay: {source} (for {name}) is not valid TOML ({error})") from None
        if check == "mux-config" and data.get("backend") not in MUX_BACKENDS:
            raise BootstrapError(f"overlay: {source} (for {name}) needs backend = \"rex\" or \"herdr\" "
                                 "(this machine's multiplexer outside a session; docs/mux.md, Backend choice)")
    elif check == "billing":
        try:
            billing_config.parse_overrides(text)
        except ValueError as error:
            raise BootstrapError(f"overlay: {source} (for {name}): {error}") from None


def file_table(value: object, section: str) -> dict[str, object]:
    if not isinstance(value, dict):
        raise BootstrapError(f"overlay: [{section}] must be a table of target = source")
    return value


def selection_table(value: object, section: str, catalog: SelectionCatalog | None) -> dict[str, tuple[Any, ...]]:
    """[section] as kind -> the manifest names it selects. Only components and dependencies lists of names are
    accepted; with a catalog every name must be one the manifest knows (refused with the valid ones), or a retired
    dependency name ([retired.dependencies]), which selects the components carrying it instead ("retired", once
    each, RetiredName)."""
    if not isinstance(value, dict):
        raise BootstrapError(f"overlay: [{section}] must be a table with components and dependencies lists")
    unknown = sorted(set(value) - set(SELECTION_KINDS))
    if unknown:
        raise BootstrapError(f"overlay: [{section}]: unknown keys {', '.join(unknown)} "
                             f"(known: {', '.join(SELECTION_KINDS)})")
    chosen: dict[str, tuple[Any, ...]] = {"retired": ()}
    for kind in SELECTION_KINDS:
        names = value.get(kind, [])
        if not isinstance(names, list) or any(not isinstance(name, str) or not name.strip() for name in names):
            raise BootstrapError(f"overlay: [{section}] {kind} must be a list of {SELECTION_KINDS[kind]}")
        if catalog is None:
            chosen[kind] = tuple(names)
            continue
        known: Mapping[str, tuple[str, ...]] = getattr(catalog, kind)
        retired = catalog.retired_dependencies if kind == "dependencies" else {}
        # A retired alias (full) also keeps selecting its remaining members.
        # Never a dependency (validate_manifest), maybe an alias; a name listed twice is one retired name.
        moved = list(dict.fromkeys(name for name in names if name in retired))
        if moved:
            chosen["retired"] = tuple(RetiredName(section, name, retired[name], name in known) for name in moved)
            names = [name for name in names if name not in moved or name in known]
        missing = [name for name in names if name not in known]
        if removed := removed_names(kind, missing):
            # Fail closed like any unknown name, but name the removal and the fix.
            raise BootstrapError(f"overlay: [{section}] {kind}: {removed}; drop it from the overlay selection")
        if missing:
            raise BootstrapError(f"overlay: [{section}] {kind}: unknown {', '.join(repr(name) for name in missing)} "
                                 f"(valid: {', '.join(sorted(known))})")
        chosen[kind] = tuple(item for name in names for item in known[name])
    return chosen


def load_overlay(root: Path, home: Path, *, machine: str | None = None,
                 env: Mapping[str, str] | None = None, catalog: SelectionCatalog | None = None) -> OverlayPlan:
    """Read and check the overlay at root for home: every refusal happens here, before an install writes anything.
    catalog (SelectionCatalog.of(the bootstrap manifest)) checks the selection's names; without it only its shape."""
    environ = os.environ if env is None else env
    root = root.expanduser()
    if not root.is_dir():
        raise BootstrapError(f"overlay: {root} is not a directory")
    root = root.resolve()
    manifest_path = root / OVERLAY_MANIFEST
    if manifest_path.is_symlink() or not manifest_path.is_file():
        raise BootstrapError(f"overlay: {manifest_path} is missing or not a regular file (docs/bootstrap.md, Overlay)")
    try:
        manifest = tomllib.loads(manifest_path.read_text(encoding="utf-8"))
    except (tomllib.TOMLDecodeError, UnicodeDecodeError) as error:
        raise BootstrapError(f"overlay: {manifest_path} is not valid TOML ({error})") from None
    unknown = sorted(set(manifest) - {"format", "files", "selection", "machines"})
    if unknown:
        raise BootstrapError(f"overlay: {manifest_path}: unknown keys {', '.join(unknown)} "
                             "(known: format, files, selection, machines)")
    if manifest.get("format") != OVERLAY_FORMAT:
        raise BootstrapError(f"overlay: {manifest_path}: needs format = {OVERLAY_FORMAT}")
    machines = manifest.get("machines", {})
    if not isinstance(machines, dict):
        raise BootstrapError(f"overlay: {manifest_path}: [machines] must hold one [machines.<label>] table each, "
                             "with a files and/or a selection table")
    sections: list[tuple[str, dict[str, object]]] = [("files", file_table(manifest.get("files", {}), "files"))]
    selections = [("selection", selection_table(manifest.get("selection", {}), "selection", catalog))]
    for label, table in machines.items():
        if not isinstance(table, dict) or set(table) - {"files", "selection"}:
            raise BootstrapError(f"overlay: {manifest_path}: [machines.{label}] may hold only a files and a "
                                 "selection table")
        # Every section is checked, the other machines' too: a refused target or name fails on any machine.
        sections.append((f"machines.{label}.files", file_table(table.get("files", {}), f"machines.{label}.files")))
        selections.append((f"machines.{label}.selection",
                           selection_table(table.get("selection", {}), f"machines.{label}.selection", catalog)))
    for section, table in sections:
        for name in table:
            if reason := secret_reason(name):
                raise BootstrapError(f"overlay: [{section}] refuses {name}, {reason}; secrets never go in an overlay")
            if name not in ALLOWED_TARGETS:
                raise BootstrapError(f"overlay: [{section}] refuses {name}: not a machine-local target Loomatic knows "
                                     f"(allowed: {', '.join(ALLOWED_TARGETS)})")
    if machine is not None and machines and machine not in machines:
        # Fail closed: a mistyped or stale label would otherwise install only the common [files] and [selection],
        # silently leaving out what that machine needs (or, for a target in both, putting another machine's file
        # there).
        raise BootstrapError(f"overlay: {manifest_path}: machine label {machine!r} matches no [machines.<label>] table "
                             f"(labels: {', '.join(sorted(machines))}); pass one of them with --overlay-machine, or "
                             f"add [machines.{machine}.files] or [machines.{machine}.selection]")
    chosen = dict(sections[0][1])
    origin = {name: "files" for name in chosen}
    if machine is not None:
        section = f"machines.{machine}.files"
        table = next((table for name, table in sections if name == section), None)
        if table is not None:
            chosen.update(table)
            origin.update({name: section for name in table})
    files = []
    for name in ALLOWED_TARGETS:  # a stable order, whatever the manifest's
        if name not in chosen:
            continue
        source, content = read_source(root, chosen[name], name)
        check_content(name, source, content)
        target = resolve_target(name, home, environ)
        files.append(OverlayFile(name, source, target, content, ALLOWED_TARGETS[name].mode, origin[name]))
    # The selection adds up: the common one, then this machine's (never another machine's).
    applied = [(section, table) for section, table in selections
               if section == "selection" or machine is not None and section == f"machines.{machine}.selection"]
    retired_names = tuple(item for _, table in applied for item in table["retired"])
    selection = OverlaySelection(
        components=tuple(dict.fromkeys(name for _, table in applied for name in table["components"])),
        dependencies=tuple(dict.fromkeys(name for _, table in applied for name in table["dependencies"])),
        # A section of manual-step retired names alone (no carrier) selects nothing: it is no contributor to name.
        sections=tuple(section for section, table in applied
                       if table["components"] or table["dependencies"]
                       or any(item.carriers for item in table["retired"])),
        retired=retired_names,
        retired_components=tuple(dict.fromkeys(name for item in retired_names for name in item.carriers)))
    return OverlayPlan(root, machine, tuple(files), selection)


def mux_dispatch_core(repo_root: Path) -> Any:
    """tools/mux/lib/mux_dispatch/core.py of this checkout, loaded on its own (no sys.path change): `mux backend set`'s
    editor, so the bootstrap and the command write the same file the same way."""
    name = "loomatic_bootstrap_mux_dispatch_core"
    if name in sys.modules:
        return sys.modules[name]
    spec = importlib.util.spec_from_file_location(name, repo_root / "tools/mux/lib/mux_dispatch/core.py")
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def configured_mux_backend(home: Path, env: Mapping[str, str] | None = None) -> str | None:
    """The backend this home's mux config sets (None when it sets none, or cannot be read: the TUI then offers it)."""
    try:
        target = resolve_target(MUX_CONFIG, home, os.environ if env is None else env)
        value = tomllib.loads(target.read_text(encoding="utf-8")).get("backend")
    except (BootstrapError, OSError, UnicodeDecodeError, tomllib.TOMLDecodeError):
        return None
    return value if value in MUX_BACKENDS else None


class OverlayMixin:
    overlay: OverlayPlan | None = None
    mux_backend_file: OverlayFile | None = None  # what install --mux-backend (or the TUI's choice) writes

    def machine_mux_backend(self, given: str | None = None) -> str | None:
        """The backend this machine is told (one backend per machine, #239): given (install --mux-backend), else the
        overlay's mux config (validated by load_overlay), else this home's (`mux backend set`), else the install
        profile's mux_backend (the owner's selection for its machines); None when nothing tells it: there is no
        built-in one."""
        if given in MUX_BACKENDS:
            return given
        for item in self.overlay.files if self.overlay is not None else ():
            if item.target_name == MUX_CONFIG:
                try:
                    value = tomllib.loads(item.content.decode("utf-8")).get("backend")
                except (UnicodeDecodeError, tomllib.TOMLDecodeError):
                    value = None
                return value if value in MUX_BACKENDS else None
        profile = getattr(self, "profile", None)  # SelectionMixin's: None outside an install
        return configured_mux_backend(self.home) or (profile.mux_backend if profile is not None else None)

    def set_overlay(self, root: Path, machine: str | None) -> OverlayPlan:
        self.overlay = load_overlay(root, self.home, machine=machine, catalog=SelectionCatalog.of(self.manifest))
        known = f" (machine {machine})" if machine else ""
        self.runner.log(f"Overlay {self.overlay.root}{known}: "
                        f"{', '.join(item.target_name for item in self.overlay.files) or 'no files'}")
        if machine is not None and not any(item.section != "files" for item in self.overlay.files):
            # Only an overlay with no machine tables at all, or an empty one for this label: load_overlay refuses
            # a label that matches none of them.
            self.runner.log(f"Overlay: no [machines.{machine}.files] entries; the common [files] apply")
        return self.overlay

    def overlay_selection(self) -> OverlaySelection:
        return self.overlay.selection if self.overlay is not None else OverlaySelection()

    def selectable_here(self, dependency: str) -> bool:
        """A dependency limited to other platforms (`platforms`) is left out of an overlay selection on this one."""
        platforms = self.dependencies.get(dependency, {}).get("platforms")
        return not platforms or self.platform.key in platforms

    def add_overlay_selection(self, components: list[str], dependencies: list[str], *, components_given: bool,
                              dependencies_given: bool) -> tuple[list[str], list[str]]:
        """components and dependencies with the overlay's selection added, each unless the command line (or its
        environment knob) chose that list: the selection adds to the platform defaults, never replaces them. The
        components its retired dependency names select come from a dependencies list: either command-line list leaves
        them out, and their deprecation lines (one per name, on stderr) say so."""
        selection = self.overlay_selection()
        # The command-line list that leaves the retired names' components out, if any.
        given = ("--components (or LOOMATIC_PACKAGES)", "components") if components_given else (
            ("--dependencies (or LOOMATIC_DEPENDENCIES)", "dependencies") if dependencies_given else None)
        ignored = f"{given[0]} chooses this run's {given[1]}" if given else None
        for item in selection.retired:
            warn_deprecated(item.notice(ignored if item.carriers else None))
        if not selection:
            return components, dependencies
        where = " and ".join(f"[{section}]" for section in selection.sections)
        if selection.components and components_given:
            self.runner.log(f"Overlay selection {where}: components not added, --components (or "
                            "LOOMATIC_PACKAGES) chooses them")
        if selection.retired_components and given:
            self.runner.log(f"Overlay selection {where}: components {', '.join(selection.retired_components)} "
                            f"for its retired dependency names not added, {given[0]} chooses the {given[1]}")
        candidates = [*(() if components_given else selection.components),
                      *(() if given else selection.retired_components)]
        if candidates:
            added = [name for name in dict.fromkeys(candidates) if name not in components]
            components = [*components, *added]
            self.runner.log(f"Overlay selection {where}: components {', '.join(added) or 'none new'} "
                            "added to the defaults")
        if selection.dependencies:
            if dependencies_given:
                self.runner.log(f"Overlay selection {where}: dependencies not added, --dependencies (or "
                                "LOOMATIC_DEPENDENCIES) chooses them")
            else:
                elsewhere = [name for name in selection.dependencies if not self.selectable_here(name)]
                added = [name for name in selection.dependencies
                         if name not in dependencies and name not in elsewhere]
                dependencies = [*dependencies, *added]
                self.runner.log(f"Overlay selection {where}: dependencies {', '.join(added) or 'none new'} "
                                "added to the defaults")
                if elsewhere:
                    self.runner.log(f"Overlay selection: {', '.join(elsewhere)} not installed on "
                                    f"{self.platform.key} (limited to other platforms)")
        return components, dependencies

    def set_mux_backend(self, backend: str) -> None:
        """Plan `backend = "<backend>"` in this home's mux config: written by apply_overlay (backed up, atomic), other keys kept; nothing when it already says so. Every refusal happens here, before any write."""
        if backend not in MUX_BACKENDS:
            raise BootstrapError(f"--mux-backend {backend!r}: expected one of {', '.join(MUX_BACKENDS)}")
        if self.overlay is not None and any(item.target_name == MUX_CONFIG for item in self.overlay.files):
            raise BootstrapError(f"--mux-backend and the overlay both write {MUX_CONFIG}: keep one (the overlay's "
                                 "file, or --overlay none)")
        target = resolve_target(MUX_CONFIG, self.home, os.environ)
        if target.is_symlink() or (target.exists() and not target.is_file()):
            raise BootstrapError(f"--mux-backend: {target} is a symlink or not a regular file; set backend = "
                                 f"\"{backend}\" there yourself, or replace it with a file")
        try:
            text = target.read_text(encoding="utf-8") if target.exists() else ""
        except (OSError, UnicodeDecodeError) as error:
            raise BootstrapError(f"--mux-backend: cannot read {target} ({error})") from None
        core = mux_dispatch_core(self.repo_root)
        try:
            updated = core.config_with_backend(text, backend, target)
        except core.MuxError as error:
            raise BootstrapError(f"--mux-backend: {error}") from None
        if updated == text:
            self.runner.log(f"Mux backend: {target} already sets backend = \"{backend}\"")
            self.mux_backend_file = None
            return
        self.runner.log(f"Mux backend: backend = \"{backend}\" in {target}, {MUX_BACKEND_MEANING}")
        self.mux_backend_file = OverlayFile(MUX_CONFIG, target, target, updated.encode("utf-8"),
                                            ALLOWED_TARGETS[MUX_CONFIG].mode, MUX_BACKEND_SECTION)

    def overlay_files(self) -> list[OverlayFile]:
        """The overlay's files, then the mux config --mux-backend writes (never both: set_mux_backend refuses)."""
        files = list(self.overlay.files) if self.overlay else []
        return files + ([self.mux_backend_file] if self.mux_backend_file else [])

    def overlay_dependents(self, components: Iterable[str]) -> list[str]:
        """Installed components rendering from an overlay file this run changes that are not selected yet: the
        contracts after a profile change, the Codex config after a config.local.toml change."""
        if self.overlay is None:
            return []
        selected = set(components)
        extra: list[str] = []
        for item in self.overlay.changed():
            for name, marker in ALLOWED_TARGETS[item.target_name].dependents:
                if name not in selected and name not in extra and name in self.components and (self.home / marker).exists():
                    extra.append(name)
        return extra

    def apply_overlay(self) -> None:
        """Write the overlay's files (and --mux-backend's mux config): same symlink rules and backups as other
        targets, one atomic rename each."""
        for item in self.overlay_files():
            target = item.target
            self.materialize_repo_backed_target_path(target)
            if target.is_symlink() and self.path_resolves_within_repo(target):
                self.materialize_repo_backed_symlink(target)
            current = current_bytes(target)
            mode = item.mode
            if current is not None:
                mode &= target.stat().st_mode & 0o777  # never looser than the file it replaces
                if current == item.content:
                    self.runner.log(f"Overlay file {target} unchanged ({item.section})")
                    continue
            if target.is_dir() and not target.is_symlink():
                self.backup_path(target)
            elif target.exists() or target.is_symlink():
                self.backup_before_replace(target)
            parent = target.parent
            if not parent.exists():
                self.ensure_directory(parent)
                if parent == self.home / ".ssh" and not self.runner.dry_run:
                    parent.chmod(0o700)
            if item.section == MUX_BACKEND_SECTION:
                self.runner.log(f"Writing the mux backend choice to {target} ({MUX_BACKEND_SECTION})")
            else:
                self.runner.log(f"Installing overlay file {target} from {item.source} ({item.section})")
            if self.runner.dry_run:
                continue
            atomic_write_bytes(target, item.content, mode=mode)
