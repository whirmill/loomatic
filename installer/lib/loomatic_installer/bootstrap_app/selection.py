"""What to install: components, dependencies, the install record and --changed-since."""
from __future__ import annotations

import ast
import json
import os
import subprocess
import tomllib
from collections.abc import Iterable
from datetime import datetime
from pathlib import Path
from typing import Any

from bootstrap_backups import run_backup_dir
from bootstrap_manifest import PINNED_COMPONENTS, installed_marker, pinned_components, recorded_components
from bootstrap_journal import ConfigurationJournal
from bootstrap_platforms import detect_platform
from bootstrap_sync import atomic_write_bytes
from codex_source_inventory import CodexSourceInventory
import render_contracts
import retired_paths
from runner import BootstrapError, Runner
import skill_selection

from .core import CUSTOM_KINDS, ENGINE, INSTALLER_CORE, INSTALL_RECORD, dedupe, split_selector
from .overlay import removed_names


class SelectionMixin:
    def __init__(self, *, repo_root: Path, home: Path, manifest: dict[str, Any], dry_run: bool) -> None:
        self.repo_root = repo_root
        self.home = home
        self.manifest = manifest
        self.runner = Runner(dry_run=dry_run)
        self.platform = detect_platform()
        # This run's backups (~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>), created on first use; chosen
        # again after the install lock's state migration (InstallMixin.migrate_state).
        self.backup_dir = run_backup_dir(self.home)
        # Roots that have had their complete repo-backed-symlink inventory
        # checked during this bootstrap run.  A clean root need not be walked
        # again for every file that is synchronized beneath it.
        self._materialized_root_inventory: set[Path] = set()
        # Dependency detection can invoke verification commands; retain the
        # answer until an installer changes the machine state.  Codex source
        # selection is likewise stable within a bootstrap run.
        self._dependency_probe_cache: dict[str, bool] = {}
        # Last version each probed executable reported, for pin reports.
        self._dependency_versions: dict[str, str] = {}
        self._codex_sources = CodexSourceInventory(repo_root)
        # The components this install run selects: an optional shared skill (skills/selection.toml) follows its
        # component when the run selects it, before its installed marker exists.
        self._run_components: set[str] = set()
        self.skip_dependency_install = False
        self._pi_api_keys: dict[str, str] | None = None
        self._configuration_journal: ConfigurationJournal | None = None
        # HEAD as this run first resolved it (pinned_head): the --changed-since diff and the install record use it.
        self._pinned_head: tuple[str | None] | None = None
        # The overlay the install record remembers after this run: unchanged (None), a new {path, machine}, or
        # forgotten ({}, `--overlay none`).
        self.overlay_record: dict[str, str] | None = None
        # The pinned selection the install record holds after this run (--pin-selection, --unpin-selection):
        # unchanged (None), a new list, or forgotten ([]).
        self.pinned_record: list[str] | None = None
        # Dependencies whose package-manager install was left for an interactive run (it needs sudo, which this
        # unattended run cannot use): name -> (installer, packages), or ("", the pending requirements it waits on).
        self.pending_sudo: dict[str, tuple[str, list[str]]] = {}
        self._sudo_usable: bool | None = None

    def ensure_directory(self, path: Path) -> None:
        if self.runner.dry_run:
            self.runner.log(f"Would create directory {path}")
            return
        path.mkdir(parents=True, exist_ok=True)

    @property
    def components(self) -> dict[str, dict[str, Any]]:
        return self.manifest.get("components", {})

    @property
    def dependencies(self) -> dict[str, dict[str, Any]]:
        return self.manifest.get("dependencies", {})

    def default_components(self, manifest: dict[str, Any] | None = None) -> list[str]:
        manifest = self.manifest if manifest is None else manifest
        defaults = manifest.get("defaults", {}).get("components", {})
        return defaults.get(self.platform.key, defaults.get("default", []))

    def pinned_selection(self) -> list[str] | None:
        """This machine's pinned component selection (install --components LIST --pin-selection), or None when it
        follows the platform defaults: this run's new pin, else the install record's. A recorded name the manifest
        does not have (unknown, removed, retired) stops the install, as it would in --components; a former name
        (renamed_from) is its current one."""
        if self.pinned_record is not None:
            return self.pinned_record or None
        pinned = pinned_components(self.read_install_record())
        if pinned is None:
            return None
        renamed = self.renamed_components(self.manifest)
        names = dedupe(renamed.get(name, name) for name in pinned)
        unknown = [name for name in names if name not in self.components]
        if unknown or not names:
            # A retired name says where its removal is explained, as --components does; any other is unknown.
            what = "; ".join(removed_names("components", [name]) or f"unknown component {name!r}"
                             for name in unknown) or "no component"
            raise BootstrapError(f"the pinned selection in {self.install_record_path()} ({PINNED_COMPONENTS}) "
                                 f"names {what}; pin a valid one (install --yes --components LIST "
                                 "--pin-selection) or return to the defaults (install --yes --unpin-selection)")
        return names

    def base_components(self, manifest: dict[str, Any] | None = None) -> list[str]:
        """What an install without --components starts from: the pinned selection, else the platform defaults
        (read from manifest, default: the loaded one)."""
        pinned = self.pinned_selection()
        return pinned if pinned is not None else self.default_components(manifest)

    def component_sources(self, name: str) -> tuple[str, ...]:
        """Repository paths whose change means the component needs a sync."""
        config = self.components[name]
        roots = tuple(root["source"] for root in config.get("sync_roots", []))
        if name == "rex":  # it also runs rex skill setup
            roots += (f"{ENGINE}/rex_agents.py",)
        if name == "herdr":  # it also runs herdr integration install
            roots += (f"{ENGINE}/herdr_agents.py",)
        custom = CUSTOM_KINDS.get(config["kind"])
        return roots + (custom.sources if custom else ())

    def installer_paths(self, module: str) -> set[str]:
        """The installer module (a module name of the engine, ENGINE, or the repository path of one outside it: the
        gpu kits' planners in tools/gpu/install) and every module it imports from its own directory or ENGINE,
        transitively: a change to any of them changes what the component writes (the harness installers take
        their lane hook and shared writers from harness_config)."""
        if "/" in module and (module.startswith("/") or ".." in module.split("/")):
            raise ValueError(f"installer module {module!r} must be a repository-relative path without '..'")
        seen: set[str] = set()
        pending = [module if "/" in module else f"{ENGINE}/{module}"]
        while pending:
            path = pending.pop()
            if path in seen or path == f"{ENGINE}/bootstrap.py":
                continue
            seen.add(path)
            try:
                tree = ast.parse((self.repo_root / path).read_text())
            except (OSError, SyntaxError, ValueError):
                continue
            folders = dict.fromkeys((path.rpartition("/")[0], ENGINE))
            for node in ast.walk(tree):
                if isinstance(node, ast.Import):
                    imported = [alias.name for alias in node.names]
                elif isinstance(node, ast.ImportFrom) and node.module and not node.level:
                    imported = [node.module]
                else:
                    continue
                for top in (dotted.split(".")[0] for dotted in imported):
                    found = next((f"{folder}/{top}.py" for folder in folders
                                  if (self.repo_root / folder / f"{top}.py").is_file()), None)
                    if found:
                        pending.append(found)
        return seen

    def effective_components(self, components: Iterable[str], skip_dependency_install: bool) -> list[str]:
        """The selected components a run actually installs: without dependency installation (configuration only) a
        dependencies-kind component the home does not have yet installs nothing (no marker, no record entry, no
        optional skill it would carry); one it has (recorded or marked) stays in the selection."""
        if not skip_dependency_install:
            return list(components)
        recorded = recorded_components(self.manifest, self.read_install_record())

        def has(name: str, config: dict[str, Any]) -> bool:
            marker = config.get("installed_marker")
            return name in recorded or bool(marker and os.path.lexists(marker.replace("~", str(self.home), 1)))

        return [name for name in components if not (name in self.components
                                                    and self.components[name].get("kind") == "dependencies"
                                                    and not has(name, self.components[name]))]

    def skill_dependents(self, components: Iterable[str], skip_dependency_install: bool) -> list[str]:
        """Installed harnesses this run does not sync that an optional skill newly enabled by its components must
        reach (skills/selection.toml): selecting such a component alone puts its skill in every installed harness
        in the same run. A harness is installed where its root contract is."""
        selected = list(components)
        run = self.effective_components(selected, skip_dependency_install)
        newly = (skill_selection.enabled_optional(self.repo_root, self.home, run)
                 - skill_selection.enabled_optional(self.repo_root, self.home))
        if not newly:
            return []
        return [name for name, contract in render_contracts.INSTALLED.items()
                if name in self.components and name not in selected and (self.home / contract).is_file()]

    def optional_skills(self) -> set[str]:
        """The optional shared skills this run installs: their component is selected or already installed."""
        return skill_selection.enabled_optional(self.repo_root, self.home, self._run_components)

    @staticmethod
    def renamed_components(manifest: dict[str, Any]) -> dict[str, str]:
        """Former component name -> current one, from each component's renamed_from."""
        return {former: name for name, config in manifest.get("components", {}).items()
                for former in config.get("renamed_from") or []}

    def installed_opt_in_components(self, manifest: dict[str, Any] | None = None) -> list[str]:
        """Opt-in components this home already has: their installed_marker (the state file their install writes,
        never a path the tool can create itself) exists, or the install record shows them
        (bootstrap_manifest.recorded_components): it names them, a renamed component also by its former name
        (renamed_from, as its former marker), or it lists every dependency the component adopts
        (adopts_dependencies: a former plain dependency that now comes with the component)."""
        manifest = self.manifest if manifest is None else manifest
        pinned = self.pinned_selection()
        defaults = set(self.base_components(manifest))
        recorded = recorded_components(manifest, self.read_install_record())
        if pinned is not None:
            # A pinned machine has what its selection and the record since the pin show (an overlay selection
            # added on top); markers of components it had before the pin do not opt it back in.
            return [name for name in manifest.get("components", {}) if name not in defaults and name in recorded]

        def marked(name: str, config: dict[str, Any]) -> bool:
            markers = [config["installed_marker"]] if config.get("installed_marker") else []
            markers += [installed_marker(former) for former in config.get("renamed_from") or []]
            return any(os.path.lexists(marker.replace("~", str(self.home), 1)) for marker in markers)

        return [name for name, config in manifest.get("components", {}).items()
                if name not in defaults and (name in recorded or marked(name, config))]

    def kept_former_defaults(self) -> list[str]:
        """Former default components (former_default) this home already has (installed_opt_in_components): an
        install without --components keeps syncing them, so leaving the defaults takes nothing from a home. None on
        a machine with a pinned selection: the pin says what it has."""
        if self.pinned_selection() is not None:
            return []
        return [name for name in self.installed_opt_in_components() if self.components[name].get("former_default")]

    def install_record_path(self) -> Path:
        """Where this install writes its record."""
        return self.home / INSTALL_RECORD

    def read_install_record(self) -> dict[str, Any]:
        """The last install's record (INSTALL_RECORD), or {} when there is none (or it is unreadable)."""
        try:
            data = json.loads(self.install_record_path().read_text())
        except (OSError, ValueError):
            return {}
        return data if isinstance(data, dict) and data.get("format") == 1 else {}

    def repo_head(self) -> str | None:
        result = subprocess.run(["git", "-C", str(self.repo_root), "rev-parse", "--verify", "--quiet", "HEAD"],
                                capture_output=True, text=True)
        return result.stdout.strip() or None if result.returncode == 0 else None

    def pinned_head(self) -> str | None:
        """HEAD as this run first resolved it: the commit --changed-since diffs to and the install record stores,
        so a checkout that moves during the run never records changes this run did not sync."""
        if self._pinned_head is None:
            self._pinned_head = (self.repo_head(),)
        return self._pinned_head[0]

    def write_install_record(self, *, components: list[str], dependencies: list[str], advance: bool) -> None:
        """Record what this install brought the home to. The commit moves only when every installed component
        and its dependencies were brought to HEAD (a full or --changed-since install with dependencies); it is the
        HEAD the run pinned (pinned_head), not the one at its end. The overlay entry follows overlay_record.
        Names the manifest no longer has (a removed component or dependency) are dropped from the record."""
        if self.runner.dry_run:
            return
        previous = self.read_install_record()
        repinned = bool(self.pinned_record)
        if repinned:
            # A new pin starts the record afresh: it lists what the pinned selection brought, so a component or
            # dependency the machine had before is no longer synced, checked or counted as installed.
            previous = {key: value for key, value in previous.items() if key not in ("components", "dependencies")}
        head = self.pinned_head() if advance else None
        commit = head or previous.get("commit")
        record = {
            "format": 1,
            "commit": commit,
            "time": datetime.now().astimezone().isoformat(timespec="seconds"),
            "repo": str(self.repo_root),
            # A renamed component's former name becomes its current one (renamed_from), before unknown names drop.
            "components": sorted({self.renamed_components(self.manifest).get(name, name)
                                  for name in previous.get("components") or []} & set(self.components) | set(components)),
            "dependencies": sorted(set(previous.get("dependencies") or []) & set(self.dependencies)
                                   | set(dependencies)),
        }
        overlay = previous.get("overlay") if self.overlay_record is None else self.overlay_record
        if overlay:
            record["overlay"] = overlay  # reapplied by later installs without --overlay (--changed-since included)
        pinned = previous.get(PINNED_COMPONENTS) if self.pinned_record is None else self.pinned_record
        if pinned:
            record[PINNED_COMPONENTS] = pinned  # what later installs without --components select (--changed-since too)
        target = self.install_record_path()
        if target.exists() and {**previous, "time": None} == {**record, "time": None}:
            return  # unchanged: a repeat install leaves the home byte-identical
        target.parent.mkdir(parents=True, exist_ok=True)
        atomic_write_bytes(target, (json.dumps(record, indent=2, sort_keys=True) + "\n").encode(), mode=0o644)
        if advance and head:
            self.runner.log(f"Install record: {target} at {head[:12]}")
        else:
            self.runner.log(f"Install record: {target} kept at {(commit or 'no commit')[:12]} "
                            "(a partial or files-only install does not advance it)")

    def changed_since_covers_record(self, ref: str) -> bool:
        """Whether a --changed-since ref run brings the home to HEAD: ref is the commit the install record holds or
        one of its ancestors, so the changes it diffs include every one since the last full install. Without a
        recorded commit nothing says what the home had before ref, so it does not."""
        recorded = self.read_install_record().get("commit")
        if not isinstance(recorded, str) or not recorded:
            return False
        git = ["git", "-C", str(self.repo_root)]
        found = subprocess.run([*git, "rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}"], capture_output=True,
                               text=True)
        commit = found.stdout.strip()
        if found.returncode != 0 or not commit:
            return False
        if commit == recorded:
            return True
        return subprocess.run([*git, "merge-base", "--is-ancestor", commit, recorded], capture_output=True).returncode == 0

    def resolve_changed_since(self, ref: str) -> str:
        """REF itself, or for `installed` the commit the last full install recorded."""
        if ref != "installed":
            return ref
        commit = self.read_install_record().get("commit")
        if not commit:
            raise BootstrapError(f"--changed-since installed: no install record with a commit at "
                                 f"{self.install_record_path()}; "
                                 "run `bootstrap.py install --yes` once to write it")
        return str(commit)

    def manifests_at(self, ref: str) -> tuple[dict[str, Any], dict[str, Any]] | None:
        """installer/manifest.toml at ref and at the pinned HEAD, or None when either is missing or unreadable."""
        found = []
        for rev in (ref, self.pinned_head() or "HEAD"):
            shown = subprocess.run(["git", "-C", str(self.repo_root), "show", f"{rev}:installer/manifest.toml"],
                                   capture_output=True, text=True)
            try:
                found.append(tomllib.loads(shown.stdout) if shown.returncode == 0 else None)
            except tomllib.TOMLDecodeError:
                found.append(None)
        before, after = found
        return (before, after) if before is not None and after is not None else None

    @staticmethod
    def changed_tables(before: dict[str, Any], after: dict[str, Any], section: str) -> set[str]:
        """Names of the [section.NAME] tables that differ (added, removed or changed), defaults lists included."""
        old, new = before.get(section, {}), after.get(section, {})
        names = {name for name in set(old) | set(new) if old.get(name) != new.get(name)}
        old_defaults = before.get("defaults", {}).get(section, {})
        new_defaults = after.get("defaults", {}).get(section, {})
        for key in set(old_defaults) | set(new_defaults):
            names |= set(new_defaults.get(key, [])) - set(old_defaults.get(key, []))
        return names

    def component_dependencies(self, components: Iterable[str], manifest: dict[str, Any] | None = None) -> list[str]:
        """Dependencies a component selection installs with it (its harness, toolbelt and named dependencies),
        read from manifest (default: the loaded one)."""
        manifest = self.manifest if manifest is None else manifest
        aliases = manifest.get("aliases", {}).get("dependencies", {})
        toolbelt = [*aliases.get("agent-search", []), *aliases.get("agent-shell", []), *aliases.get("agent-checks", [])]
        implied = {
            "pi": ["pi-coding-agent", "worktrunk", *toolbelt],
            "herdr": ["herdr"],
            "worktrunk": ["worktrunk"],
            "claude": ["claude-code", "worktrunk", *toolbelt],
            "antigravity": ["antigravity-cli", "worktrunk", *toolbelt],
            "codex": ["codex-cli", "worktrunk", *toolbelt],
        }
        selected = set(components)
        required: list[str] = []
        for component in ("pi", "herdr", "worktrunk", "claude", "antigravity", "codex"):
            if component in selected:
                required.extend(implied.get(component, []))
        dependencies = manifest.get("dependencies", {})
        for component in sorted(selected):
            # Components such as kubernetes-azure name the dependencies they install; one limited to some
            # platforms (`platforms`, herdr-app's cask or herdr-core) only there.
            required.extend(name for name in manifest.get("components", {}).get(component, {}).get("dependencies", [])
                            if self.platform.key in dependencies.get(name, {}).get("platforms", [self.platform.key]))
        return dedupe(required)

    def dependency_closure(self, names: Iterable[str], manifest: dict[str, Any] | None = None) -> set[str]:
        dependencies = (self.manifest if manifest is None else manifest).get("dependencies", {})
        closure: set[str] = set()
        pending = list(names)
        while pending:
            name = pending.pop()
            if name in closure or name not in dependencies:
                continue
            closure.add(name)
            requirements = dependencies[name].get("requires", [])
            if isinstance(requirements, list):
                pending.extend(item for item in requirements if isinstance(item, str))
        return closure

    def used_dependencies(self, manifest: dict[str, Any] | None = None) -> set[str]:
        """Dependencies this home uses, per manifest (default: the loaded one): the defaults, those the default
        and installed opt-in components install, those the install record names, and their prerequisites."""
        manifest = self.manifest if manifest is None else manifest
        defaults = manifest.get("defaults", {}).get("dependencies", {})
        components = [*self.base_components(manifest), *self.installed_opt_in_components(manifest)]
        return self.dependency_closure([*defaults.get(self.platform.key, defaults.get("default", [])),
                                        *self.component_dependencies(components, manifest),
                                        *(self.read_install_record().get("dependencies") or [])], manifest)

    def dependencies_changed_since(self, ref: str) -> list[str]:
        """Dependencies this home uses (used_dependencies) whose manifest table (pin, installer, cutoff) changed
        since ref, or that the manifest newly requires (an alias, a component table's `dependencies` or a
        `requires` list now names it). An installer-core change returns every used dependency: the hard-coded
        harness and toolbelt mapping cannot be diffed, and install_dependency skips what is already present.
        Unchanged dependencies of a component picked only by its files are not returned.
        """
        ref = self.resolve_changed_since(ref)
        if self.installer_core_changed(self.changed_paths(ref)):
            used = self.used_dependencies()
            return [name for name in self.dependencies if name in used]
        manifests = self.manifests_at(ref)
        if manifests is None:
            return []
        before, after = manifests
        changed = self.changed_tables(before, after, "dependencies")
        used, previously = self.used_dependencies(after), self.used_dependencies(before)
        return [name for name in self.dependencies if name in used and (name in changed or name not in previously)]

    def changed_paths(self, ref: str) -> set[str]:
        """Repository paths that differ between ref and the pinned HEAD, read NUL-separated (spaces, non-ASCII);
        renames count as a deletion and an addition, so the old path's component is picked too."""
        result = subprocess.run(["git", "-C", str(self.repo_root), "diff", "--name-only", "-z", "--no-renames", ref,
                                 self.pinned_head() or "HEAD"], capture_output=True, text=True, encoding="utf-8",
                                errors="surrogateescape")
        if result.returncode != 0:
            raise BootstrapError(f"--changed-since {ref}: {result.stderr.strip() or 'git diff failed'}")
        return {path for path in result.stdout.split("\0") if path}

    @staticmethod
    def installer_core_changed(paths: set[str]) -> bool:
        return bool(paths.intersection(INSTALLER_CORE))

    def components_changed_since(self, ref: str) -> list[str]:
        """Default and installed opt-in components whose sources, installer modules (with the engine modules
        they import), retired paths or manifest table changed since ref (`installed`: the commit the last full
        install recorded); every one of them when the installer core changed (a files sync is idempotent)."""
        ref = self.resolve_changed_since(ref)
        paths = self.changed_paths(ref)
        candidates = [*self.base_components(), *self.installed_opt_in_components()]
        if self.installer_core_changed(paths):
            self.runner.log("The installer changed: every default (or pinned) and installed opt-in component is synced")
            return dedupe(candidates)
        git = ["git", "-C", str(self.repo_root)]
        retired: set[str] = set()
        if retired_paths.MANIFEST in paths:
            old = subprocess.run([*git, "show", f"{ref}:{retired_paths.MANIFEST}"], capture_output=True, text=True)
            before = json.loads(old.stdout) if old.returncode == 0 else {}
            after = retired_paths.load(self.repo_root)
            retired = {name for name in set(before) | set(after) if before.get(name) != after.get(name)}
        tables: set[str] = set()
        if "installer/manifest.toml" in paths:
            manifests = self.manifests_at(ref)
            tables = self.changed_tables(*manifests, "components") if manifests else set()
        chosen = []
        for name in candidates:
            prefixes = self.component_sources(name)
            custom = CUSTOM_KINDS.get(self.components[name]["kind"])
            module = custom.installer if custom else None
            if name in retired or name in tables or (module and self.installer_paths(module) & paths) or any(
                    path == prefix or path.startswith(prefix.rstrip("/") + "/") for prefix in prefixes for path in paths):
                chosen.append(name)
        return dedupe(chosen)

    def default_dependencies(self) -> list[str]:
        defaults = self.manifest.get("defaults", {}).get("dependencies", {})
        return defaults.get(self.platform.key, defaults.get("default", []))

    def dependency_aliases(self) -> dict[str, list[str]]:
        return self.manifest.get("aliases", {}).get("dependencies", {})

    def sync_roots_for_platform(self, config: dict[str, Any]) -> list[dict[str, Any]]:
        matched: list[dict[str, Any]] = []
        for sync_root in config.get("sync_roots", []):
            platform = sync_root.get("platform")
            platforms = sync_root.get("platforms")
            if platform and platform != self.platform.key:
                continue
            if platforms and self.platform.key not in platforms:
                continue
            matched.append(sync_root)
        return matched

    def resolve_components(self, raw: str | None) -> list[str]:
        return self._resolve_named_selection(
            raw,
            defaults=self.default_components(),
            names=list(self.components),
            aliases={},
            kind="components",
        )

    def resolve_dependencies(self, raw: str | None) -> list[str]:
        return self._resolve_named_selection(
            raw,
            defaults=self.default_dependencies(),
            names=list(self.dependencies),
            aliases=self.dependency_aliases(),
            kind="dependencies",
        )

    def platform_context(self) -> dict[str, str]:
        installers = self.platform.available_installers()
        return {
            "os": self.platform.key,
            "package_manager": installers[0] if installers else "",
        }

    def _resolve_named_selection(
        self,
        raw: str | None,
        *,
        defaults: list[str],
        names: list[str],
        aliases: dict[str, list[str]],
        kind: str,
    ) -> list[str]:
        if raw is None:
            return dedupe(defaults)

        tokens = split_selector(raw)
        if not tokens:
            return dedupe(defaults)
        if "none" in tokens:
            return []

        expanded: list[str] = []
        for token in tokens:
            if token == "default":
                expanded.extend(defaults)
                continue
            if token == "all":
                expanded.extend(names)
                continue
            if token in aliases:
                expanded.extend(aliases[token])
                continue
            if token not in names:
                if removed := removed_names(kind, [token]):
                    raise BootstrapError(f"{removed}; drop it from the {kind} selection")
                raise BootstrapError(f"Unknown selection item: {token}")
            expanded.append(token)
        return dedupe(expanded)
