"""What to install: components, the retired dependency names that select them, and the install record (the
machine's selection)."""
from __future__ import annotations

import json
import os
from collections.abc import Iterable
from datetime import datetime
from pathlib import Path
from typing import Any

from bootstrap_backups import run_backup_dir
from bootstrap_manifest import (PINNED_COMPONENTS, installed_marker, pinned_components, platform_sync_roots,
                                recorded_components, retired_dependencies, retired_dependency_notice, warn_deprecated)
from bootstrap_platforms import detect_platform
from bootstrap_sync import atomic_write_bytes
from codex_source_inventory import CodexSourceInventory
import render_contracts
from runner import BootstrapError, Runner
import skill_selection

from .core import INSTALL_RECORD, dedupe, split_selector
from .overlay import MUX_BACKENDS, removed_names
from .profiles import RECORD_KEY, Profile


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
        # Codex source selection is stable within a bootstrap run.
        self._codex_sources = CodexSourceInventory(repo_root)
        # The components this install run selects: an optional shared skill (skills/selection.toml) follows its
        # component when the run selects it, before its installed marker exists.
        self._run_components: set[str] = set()
        self.skip_dependency_install = False
        self._pi_api_keys: dict[str, str] | None = None
        # The overlay the install record remembers after this run: unchanged (None), a new {path, machine}, or
        # forgotten ({}, `--overlay none`).
        self.overlay_record: dict[str, str] | None = None
        # The pinned selection the install record holds after this run (--pin-selection, --unpin-selection):
        # unchanged (None), a new list, or forgotten ([]).
        self.pinned_record: list[str] | None = None
        # linux-packages.txt entries an explicit install found missing (packages.py): it never installs them; the
        # end of the run names the sudo command and it exits 75 (PENDING_EXIT).
        self.pending_packages: list[str] = []
        # mise.toml keys an explicit install skipped because mise itself is pending (packages.py).
        self.deferred_mise_keys: list[str] = []
        # uv-tools.toml entries an explicit install skipped because uv is missing and mise's uv is deferred with it.
        self.deferred_uv_tools: list[str] = []
        # Selected components whose package step is pending (deferred_components), and those of them the home does not
        # have yet: neither marked nor recorded as installed by this run.
        self.pending_components: list[str] = []
        self.withheld_components: list[str] = []
        # Components a run left unsynced because their Go commands could not be built (gobuild.go_ready).
        self.stopped_components: set[str] = set()
        # go_ready's answer per component, decided once per run (its stop line printed once).
        self.go_ready_decided: dict[str, bool] = {}
        # The run's components whose Go commands it cannot build and that the home did not have (gobuild.go_unready,
        # set by apply_install before any harness syncs): no optional skill of theirs, whatever marker they get mid-run.
        self._go_unready: set[str] = set()
        # The --dependencies selector (retired names) the run was given, if any: a rerun that names components keeps it.
        self.explicit_dependencies: str | None = None
        # Components carrying the retired dependency names --dependencies gave ([retired.dependencies]).
        self.retired_dependency_components: list[str] = []
        # This install's profile (installer/profiles, profiles.py), recorded; None outside an install (doctor, list).
        self.profile: Profile | None = None
        # The ~/.local/bin commands this run moved off a former nvm or npm --prefix ~/.local copy (npm.py).
        self.retired_node_moved: list[str] = []
        # install --mux-backend: the backend this run is told (machine_mux_backend), set before the selection.
        self.told_mux_backend: str | None = None

    def ensure_directory(self, path: Path) -> None:
        if self.runner.dry_run:
            self.runner.log(f"Would create directory {path}")
            return
        path.mkdir(parents=True, exist_ok=True)

    @property
    def components(self) -> dict[str, dict[str, Any]]:
        return self.manifest.get("components", {})

    def default_components(self, manifest: dict[str, Any] | None = None) -> list[str]:
        """The platform defaults of manifest (default: the loaded one), with the component of the multiplexer backend
        this machine is told (one backend per machine, #239): the defaults name no backend (there is no built-in
        one), so a machine told nothing gets none from them."""
        manifest = self.manifest if manifest is None else manifest
        defaults = manifest.get("defaults", {}).get("components", {})
        names = list(defaults.get(self.platform.key, defaults.get("default", [])))
        backend = self.machine_mux_backend(self.told_mux_backend)  # OverlayMixin's
        if backend is not None and backend in manifest.get("components", {}) and backend not in names:
            names.append(backend)
        return names

    def kept_mux_backends(self, components: Iterable[str]) -> list[str]:
        """The backend components (rex, herdr) this home has (has_component: recorded or marked) that components
        lacks: an install without --components keeps them, so a sync never drops a backend a machine has (nothing is
        uninstalled; a development machine keeps Herdr beside Rex). None on a machine with a pinned selection: the pin
        says what it has."""
        if self.pinned_selection() is not None:
            return []
        selected = set(components)
        return [name for name in MUX_BACKENDS
                if name in self.components and name not in selected and self.has_component(name)]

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

    def effective_components(self, components: Iterable[str], skip_dependency_install: bool) -> list[str]:
        """The selected components a run actually installs: without dependency installation (configuration only) a
        dependencies-kind component the home does not have yet installs nothing (no marker, no record entry, no
        optional skill it would carry); one it has (recorded or marked) stays in the selection."""
        if not skip_dependency_install:
            return list(components)
        return [name for name in components if not (name in self.components
                                                    and self.components[name].get("kind") == "dependencies"
                                                    and not self.has_component(name))]

    def has_component(self, name: str) -> bool:
        """Whether the home has component name: the install record names it or its installed_marker exists."""
        marker = self.components.get(name, {}).get("installed_marker")
        return (name in recorded_components(self.manifest, self.read_install_record())
                or bool(marker and os.path.lexists(marker.replace("~", str(self.home), 1))))

    def is_own_home(self) -> bool:
        """Whether --home is this user's home (through a symlinked path too, as /var and /private/var on macOS)."""
        return self.home.resolve() == Path.home().resolve()

    def skill_dependents(self, components: Iterable[str], skip_dependency_install: bool) -> list[str]:
        """Installed harnesses this run does not sync that an optional skill newly enabled by its components must
        reach (skills/selection.toml): selecting such a component alone puts its skill in every installed harness
        in the same run, also when a selected component implies it (implies, expanded later by apply_install). A
        harness is installed where its root contract is."""
        selected = self.implied_components(components)
        run = self.effective_components(selected, skip_dependency_install)
        if skip_dependency_install:
            # Configuration only, Go readiness is known before the run (no package step installs Go): a component it
            # stops brings no skill that would pull harnesses in (go_unready; apply_install sets the mode again).
            self.skip_dependency_install = True
            unready = self.go_unready(run)
            run = [name for name in run if name not in unready]
        newly = (skill_selection.enabled_optional(self.repo_root, self.home, run)
                 - skill_selection.enabled_optional(self.repo_root, self.home))
        if not newly:
            return []
        return [name for name, contract in render_contracts.INSTALLED.items()
                if name in self.components and name not in selected and (self.home / contract).is_file()]

    def optional_skills(self) -> set[str]:
        """The optional shared skills this run installs: their component is selected or already installed, never one
        whose Go commands this run cannot build on a home that did not have it (go_unready: the marker its sync writes
        before a later harness syncs does not count)."""
        return skill_selection.enabled_optional(self.repo_root, self.home, self._run_components, self._go_unready)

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

    def write_install_record(self, *, components: list[str]) -> None:
        """Record what this install brought the home to: the machine's selection (components and opt-ins, the pinned
        selection, the remembered overlay, the profile), read by later installs. The overlay entry follows
        overlay_record. Names the manifest no longer has (a removed component) are dropped from the record, and so
        are the fields it no longer keeps (the commit of the retired partial sync, #171; the dependencies of the
        retired dependency engine, #239, read once for adopts_dependencies and the retired-tool notices): a record an
        earlier Loomatic wrote is migrated in place by the first run."""
        if self.runner.dry_run:
            return
        previous = self.read_install_record()
        on_disk = previous  # what the unchanged check compares with: previous is narrowed below (pin, profile)
        repinned = bool(self.pinned_record)
        if repinned:
            # A new pin starts the record afresh: it lists what the pinned selection brought, so a component the
            # machine had before is no longer synced, checked or counted as installed.
            previous = {key: value for key, value in previous.items() if key not in ("components", "dependencies")}
        if self.profile is not None and self.profile.components is not None:
            # A profile listing its components (access-only) records what it syncs: the components an earlier full
            # install recorded are no longer synced, checked or counted as installed on this home, and neither are
            # those its former dependencies adopt (adopts_dependencies), so the dependencies go before the record reads
            # them below, as for a new pin.
            kept = recorded_components(self.manifest, previous) & set(self.profile.components)
            previous = {**{key: value for key, value in previous.items() if key != "dependencies"},
                        "components": sorted(kept)}
        record = {
            "format": 1,
            "time": datetime.now().astimezone().isoformat(timespec="seconds"),
            "repo": str(self.repo_root),
            # A renamed component's former name becomes its current one (renamed_from), before unknown names drop.
            # A component the previous record shows by its former dependencies (adopts_dependencies, retired names
            # among them) is written by name; the record keeps no dependencies.
            "components": sorted(recorded_components(self.manifest, previous) & set(self.components)
                                 | set(components)),
        }
        overlay = previous.get("overlay") if self.overlay_record is None else self.overlay_record
        if overlay:
            record["overlay"] = overlay  # reapplied by later installs without --overlay (configuration-only too)
        profile = previous.get(RECORD_KEY) if self.profile is None else self.profile.name
        if profile:
            record[RECORD_KEY] = profile  # reapplied by later installs without --profile; forge-task skips access-only
        pinned = previous.get(PINNED_COMPONENTS) if self.pinned_record is None else self.pinned_record
        if pinned:
            record[PINNED_COMPONENTS] = pinned  # what later installs without --components select
        # Recorded without their Go commands on a home that did not have them (go_unready), until a run builds them:
        # their optional skills stay off on every run until then (skill_selection.enabled_optional, go_unready).
        built = {name for name, ready in self.go_ready_decided.items() if ready}
        skipped = ((skill_selection.go_skipped(self.home) | self._go_unready) - built) & set(record["components"])
        if skipped:
            record[skill_selection.GO_SKIPPED] = sorted(skipped)
        target = self.install_record_path()
        if target.exists() and {**on_disk, "time": None} == {**record, "time": None}:
            return  # unchanged: a repeat install leaves the home byte-identical
        target.parent.mkdir(parents=True, exist_ok=True)
        atomic_write_bytes(target, (json.dumps(record, indent=2, sort_keys=True) + "\n").encode(), mode=0o644)
        self.runner.log(f"Install record: {target}")

    def implied_components(self, components: Iterable[str]) -> list[str]:
        """components followed by those they imply (a component's `implies`, transitively), each once: a harness
        selects the agent-shell component, its toolbelt."""
        selected = dedupe(components)
        pending = list(selected)
        while pending:
            for name in self.components.get(pending.pop(0), {}).get("implies") or []:
                if name not in selected:
                    selected.append(name)
                    pending.append(name)
        return selected

    def sync_roots_for_platform(self, config: dict[str, Any]) -> list[dict[str, Any]]:
        return platform_sync_roots(config, self.platform.key)

    def resolve_components(self, raw: str | None) -> list[str]:
        return self._resolve_named_selection(
            raw,
            defaults=self.default_components(),
            names=list(self.components),
            kind="components",
        )

    def resolve_dependencies(self, raw: str | None, *, no_components: str | None = None) -> None:
        """--dependencies, now only retired dependency names ([retired.dependencies], #239: the dependency engine is
        retired): each is accepted with a deprecation line, and the components carrying it go to
        retired_dependency_components (install and preview add them). no_components: the mode adds no component
        (doctor), said in that phrase; the deprecation line then names the install command for the carriers
        instead. none selects nothing (no component either), as it does with any name it is given with; any other
        name fails closed, as an unknown dependency always did (BootstrapError, before anything is written)."""
        retired = retired_dependencies(self.manifest)
        tokens = split_selector(raw or "")
        if "none" in tokens:
            return
        # A name given twice is one retired name.
        moved = list(dict.fromkeys(token for token in tokens if token in retired))
        for token in moved:
            warn_deprecated(retired_dependency_notice(token, retired[token], "--dependencies", "--components",
                                                      no_components=no_components))
            self.retired_dependency_components = dedupe([*self.retired_dependency_components, *retired[token]])
        for token in tokens:
            if token in retired:
                continue
            if removed := removed_names("dependencies", [token]):
                raise BootstrapError(f"{removed}; drop it from the dependencies selection")
            raise BootstrapError(f"Unknown selection item: {token}")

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
            if token not in names:
                if removed := removed_names(kind, [token]):
                    raise BootstrapError(f"{removed}; drop it from the {kind} selection")
                raise BootstrapError(f"Unknown selection item: {token}")
            expanded.append(token)
        return dedupe(expanded)
