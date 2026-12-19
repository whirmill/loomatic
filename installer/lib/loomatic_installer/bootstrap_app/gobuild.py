"""The go sync roots (the Go port, #303/#304): a component's command built from the repository with the pinned Go.

A `type = "go"` sync root, on a component of any kind (a sync one's beside its other sync roots, a dependencies one's
as its only files, a custom kind's after its own files: wt-hydrate, focused-checks, browser-session), names a command
package (`source = "tools/<unit>/cmd/<binary>"`) and the file it installs
(`target`, ~/.local/bin/<binary>). Every install, the explicit one and the configuration-only sync (code arrives with
every merge), builds it with installer/mise.toml's go by its resolved path under mise's installs, never the go on
PATH (go_build.build_go_binary: offline from the module cache, reproducible, the warm build cache), then places the
binary as a managed real file: unchanged (and executable), it is left as it is; another file there moves to the run's
backup and the new one is renamed over it (install_go_binary, which a custom component kind calls for a command it
installs: it checks go_ready itself, so no caller can skip it). A selected component with a go sync root implies the
go key (and mise) on the explicit install (package_lists.selection); an explicit install whose selection has the go
key downloads the modules go.sum pins into the user's module cache in its package step, before any configuration is
written (go mod download, online: a failure stops the run there, prefetch_go_modules). On the configuration-only sync
a missing Go, or a module missing from the cache, skips that component's Go commands with one line naming the explicit
install, as the other skipped package steps do (the run goes on and exits 0): each keeps its former file, and the
component's other files still sync, marked and recorded as otherwise (owner, #308). A component that is nothing but
its Go commands (go_only: discord) is stopped whole instead and, where the home did not have it, not recorded. Either
way, one the home did not have brings none of its optional skills (go_unready, decided before the harnesses sync), on
every run until one builds its commands (the install record's go_skipped). An explicit install decides every selected
component's readiness before any configuration is written, so a missing pinned Go that is not pending stops it there.
"""
from __future__ import annotations

import filecmp
import os
import shutil
import tempfile
from collections.abc import Iterable
from pathlib import Path
from typing import Any

import engram_config
import package_lists
import skill_selection
from bootstrap_manifest import GO_SYNC_ROOT, go_links
from go_build import GO_BUILD_FLAGS, GoBuildError, build_go_binary, download_go_modules, go_modules_cached
from runner import BootstrapError

from .core import CONFIGURATION_ONLY, EXPLICIT_INSTALL


class GoBuildMixin:
    def go_sync_roots(self, config: dict[str, Any]) -> list[dict[str, Any]]:
        return [root for root in self.sync_roots_for_platform(config) if root.get("type") == GO_SYNC_ROOT]

    def mise_go(self) -> Path:
        """The go installer/mise.toml pins, by its resolved path under mise's installs (this run's mise data
        directory); it may not be installed yet."""
        version = str(self.package_lists().mise.get(package_lists.GO, {}).get("version", ""))
        if not version:
            raise BootstrapError(f"{package_lists.MISE_CONFIG} pins no {package_lists.GO}")
        return self.mise_installs(self.mise_data_env()) / package_lists.GO / version / "bin/go"

    def prefetch_go_modules(self) -> None:
        """The explicit install's package step for the go key: `go mod download` of the modules go.sum pins into the
        user's module cache (online, verified by go.sum and the checksum database), before any configuration is
        written, so a failed download stops the run with the home untouched. Skipped when the checkout has no go.mod
        or the pinned Go is not installed (mise left it pending: go_ready stops what needs it)."""
        if not (self.repo_root / "go.mod").is_file():
            return
        if self.runner.dry_run:
            self.runner.log("Would download the Go modules go.sum pins into the module cache (go mod download)")
            return
        go = self.mise_go()
        if not (go.is_file() and os.access(go, os.X_OK)):
            return
        download_go_modules(go, self.repo_root, os.environ, run=self.runner.run)
        self._go_modules_downloaded = True

    def go_only(self, name: str) -> bool:
        """Whether component name cannot sync without its Go commands on this platform: a sync component whose every
        sync root is a go one (discord), or a GPU kit (sync_gpu_kit, #309: its plan renders the Pi models with its
        gpu-provider and its launchers run its Go commands, so its files alone would replace a working kit of the
        Python era with one that cannot run). Without its Go it is stopped whole (go_ready): an existing install stays
        as it is."""
        config = self.components.get(name, {})
        roots = self.sync_roots_for_platform(config)
        if config.get("kind") == "sync_gpu_kit":
            return bool(self.go_sync_roots(config))
        return config.get("kind") == "sync" and bool(roots) and all(root.get("type") == GO_SYNC_ROOT for root in roots)

    def go_commands(self, name: str) -> str:
        """The names of component name's Go commands on this platform (its go sync roots' targets and their links), for
        a line."""
        return ", ".join(Path(path).name for root in self.go_sync_roots(self.components.get(name, {}))
                         for path in (root["target"], *go_links(root)))

    def go_ready(self, name: str) -> bool:
        """Whether component name's Go commands can be built now, decided once per run per component. A dry run
        always can (it only logs). Otherwise, without the pinned Go (or a module go.sum pins), the configuration-only
        sync skips the component's Go commands with one line naming the explicit install, and an explicit install
        whose package step left the component pending (mise missing) skips them too (the PENDING line names the
        rerun); any other explicit install fails before configuration (mise install --locked should have put it
        there). A skipped command keeps its former file. The component's other files still sync and it is marked and
        recorded as otherwise, unless it is nothing but its Go commands (go_only: discord): then it is stopped whole
        (stopped_components: nothing synced, not recorded where the home did not have it)."""
        if name not in self.go_ready_decided:
            self.go_ready_decided[name] = self._go_ready_now(name)
            if not self.go_ready_decided[name] and self.go_only(name):
                self.stopped_components.add(name)
        return self.go_ready_decided[name]

    def keep_former_engram_hook(self) -> bool:
        """Whether this run keeps the hook lines running the former Python hook (engram_config.plan's and
        antigravity_config.plan's keep_former_hook): a configuration-only sync, in a home that still has that hook,
        that cannot build the engram-memory component's Go commands (go_ready, decided here when not yet). As an
        existing former command stays while its Go cannot build, a working hook stays: the guarded Go line would
        only fail at every session until the explicit install. A fresh home, or an explicit install, gets the Go
        line; the first sync that builds the Go hook replaces the kept lines."""
        return (bool(getattr(self, "skip_dependency_install", False))
                and (self.home / engram_config.FORMER_HOOK_TARGET).is_file()
                and not self.go_ready(engram_config.COMPONENT))

    def go_unready(self, components: Iterable[str]) -> set[str]:
        """Those of components with a go sync root that the home does not have and whose Go commands this run cannot
        build (go_ready, decided now): they bring none of their optional skills (optional_skills, skill_dependents),
        no skill without its command. A home has one only without its commands while the install record lists it
        under go_skipped (a run recorded it so, write_install_record; none has built them since): it still counts as
        not having it. One the home has keeps its skill, as it keeps its former command. Ask once readiness is known:
        at any point of a configuration-only run, after the package step of an explicit one."""
        skipped = skill_selection.go_skipped(self.home)
        return {name for name in components
                if name in self.components and self.go_sync_roots(self.components[name])
                and (not self.has_component(name) or name in skipped) and not self.go_ready(name)}

    def _go_skipped(self, name: str, reason: str) -> str:
        """The line of component name whose Go commands are not built for reason (go_only: the whole component)."""
        if self.go_only(name):
            prefix = f"{CONFIGURATION_ONLY} {name} not synced" if self.skip_dependency_install else f"Not syncing {name}"
            return f"{prefix}: {reason}"
        prefix = f"{CONFIGURATION_ONLY} {name}" if self.skip_dependency_install else name
        return f"{prefix}: its Go commands {self.go_commands(name)} not built: {reason}"

    def _go_ready_now(self, name: str) -> bool:
        if self.runner.dry_run:
            return True
        go = self.mise_go()
        if go.is_file() and os.access(go, os.X_OK):
            return self.go_modules_ready(name, go)
        version = go.parent.parent.name
        if getattr(self, "skip_dependency_install", False):
            builds = "its Go commands build" if self.go_only(name) else "they build"
            self.runner.log(self._go_skipped(name, f"{builds} with the pinned Go {version} (installer/mise.toml), which "
                                                   f"is not at {go}; an explicit install puts it there: "
                                                   f"{EXPLICIT_INSTALL} --components {name}"))
            return False
        if name in self.pending_components:
            if self.go_only(name):
                self.runner.log(f"Not syncing {name} now: its Go commands wait on the pending packages above")
            else:
                self.runner.log(f"{name}: its Go commands {self.go_commands(name)} not built now: they wait on the "
                                "pending packages above")
            return False
        raise BootstrapError(f"{name}'s Go commands need the pinned Go {version} at {go}: {EXPLICIT_INSTALL} "
                             f"--components {name} installs it (mise install --locked)")

    def go_modules_ready(self, name: str, go: Path) -> bool:
        """The modules go.sum pins, in the user's module cache: an explicit install that downloaded them in its
        package step (prefetch_go_modules) has them; otherwise (the configuration-only sync, or an explicit install
        whose selection has no go key) this checks offline, once per run, that they are there, else skips component
        name's Go commands with one line naming the explicit install (go_ready). Nothing is downloaded here, mid-sync."""
        if getattr(self, "_go_modules_downloaded", False):
            return True
        if getattr(self, "_go_modules_cached", None) is None:
            self._go_modules_cached = go_modules_cached(go, self.repo_root, os.environ)
        if not self._go_modules_cached:
            self.runner.log(self._go_skipped(name, "the Go modules go.sum pins are not all in the module cache, and "
                                                   "this sync downloads nothing; an explicit install downloads them: "
                                                   f"{EXPLICIT_INSTALL} --components {name}"))
        return self._go_modules_cached

    def sync_go_roots(self, name: str, config: dict[str, Any]) -> None:
        """The go sync roots of a component whose kind syncs no other sync root (dependencies, a custom kind): each
        command built and installed at its target (sync_go_root)."""
        for root in self.go_sync_roots(config):
            self.sync_go_root(name, root["source"], self.home_path(root["target"]),
                              [self.home_path(link) for link in go_links(root)])

    def home_path(self, path: str) -> Path:
        return Path(path.replace("~", str(self.home)))

    def sync_go_root(self, name: str, source: str, target: Path, links: Iterable[Path] = ()) -> None:
        """A go sync root of component name: its command package built and installed at target (install_go_binary),
        then each of its links (sync_go_link) once the binary is there; without the pinned Go nothing is built or
        linked, so a former command at a link path stays and no link ever dangles."""
        if self.install_go_binary(name, source, target):
            for link in links:
                self.sync_go_link(link, target)

    def sync_go_link(self, link: Path, target: Path) -> None:
        """A managed symlink at link to target's file name (target is in link's directory): another command name of the
        same binary, which dispatches on its name. A correct link is left as it is; anything else there (a former
        launcher, a copy, another link) moves to the run's backup and the link is renamed over it, so the path is
        never absent; a dry run only says so."""
        if link.is_symlink() and os.readlink(link) == target.name:
            self.runner.log(f"{link} is current (a link to {target.name})")
            return
        if self.runner.dry_run:
            self.runner.log(f"Would link {link} to {target.name}")
            return
        if link.exists() or link.is_symlink():
            if link.is_dir() and not link.is_symlink():
                self.backup_path(link)
            else:
                self.backup_before_replace(link)
        self.runner.log(f"Linking {link} to {target.name}")
        staging = Path(tempfile.mkdtemp(prefix=f".{link.name}.", dir=str(link.parent)))
        try:
            (staging / link.name).symlink_to(target.name)
            os.replace(staging / link.name, link)
        finally:
            shutil.rmtree(staging, ignore_errors=True)
    def install_go_binary(self, component: str, package: str, target: Path) -> bool:
        """Build the command package (repository-relative, tools/<unit>/cmd/<binary>) of component with the pinned Go
        and place it at target as a managed real file; a dry run only says so. It checks go_ready(component) first, so
        a custom kind calling it cannot skip the check: False when the component is stopped (nothing built)."""
        if not self.go_ready(component):
            return False
        if self.runner.dry_run:
            self.runner.log(f"Would build {target} from ./{package} with the pinned Go {self.mise_go()} "
                            f"(go build {' '.join(GO_BUILD_FLAGS)})")
            return True
        self.materialize_repo_backed_target_path(target)
        self.ensure_directory(target.parent)
        staging = Path(tempfile.mkdtemp(prefix="bootstrap-go-"))
        try:
            try:
                built = build_go_binary(self.mise_go(), self.repo_root, package, staging / target.name, os.environ,
                                        run=self.runner.run)
            except GoBuildError as error:
                raise BootstrapError(str(error)) from error
            if (target.is_file() and not target.is_symlink() and filecmp.cmp(built, target, shallow=False)
                    and os.access(target, os.X_OK)):
                self.runner.log(f"{target} is current (built from ./{package})")
                return True
            if target.exists() or target.is_symlink():
                if target.is_dir() and not target.is_symlink():
                    self.backup_path(target)
                else:
                    self.backup_before_replace(target)
            self.runner.log(f"Installing {target} built from ./{package}")
            # Copied beside target, then one rename: the old file stays until the new one replaces it.
            with tempfile.NamedTemporaryFile(delete=False, dir=str(target.parent), prefix=f".{target.name}.") as handle:
                placed = Path(handle.name)
            try:
                shutil.copyfile(built, placed)
                placed.chmod(0o755)
                os.replace(placed, target)
            finally:
                if placed.exists():
                    placed.unlink()
        finally:
            shutil.rmtree(staging, ignore_errors=True)
        return True
