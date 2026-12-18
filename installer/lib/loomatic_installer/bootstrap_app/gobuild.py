"""The go sync roots (the Go port, #303/#304): a component's command built from the repository with the pinned Go.

A `type = "go"` sync root names a command package (`source = "tools/<unit>/cmd/<binary>"`) and the file it installs
(`target`, ~/.local/bin/<binary>). Every install, the explicit one and the configuration-only sync (code arrives with
every merge), builds it with installer/mise.toml's go by its resolved path under mise's installs, never the go on
PATH (go_build.build_go_binary: offline from the module cache, reproducible, the warm build cache), then places the
binary as a managed real file: unchanged, it is left as it is; another file there moves to the run's backup and the
new one is renamed over it (install_go_binary, which a custom component kind calls for a command it installs). A
selected component with a go sync root implies the go key on the explicit install (package_lists.selection), which
also downloads the modules go.sum pins into the user's module cache once before its first build (go mod download,
online). On the configuration-only sync a missing Go, or a module missing from the cache, stops that component with
one line naming the explicit install, as the other skipped package steps do (the run goes on and exits 0).
"""
from __future__ import annotations

import filecmp
import os
import shutil
import tempfile
from pathlib import Path
from typing import Any

import package_lists
from bootstrap_manifest import GO_SYNC_ROOT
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

    def go_ready(self, name: str) -> bool:
        """Whether component name's go sync roots can be built now. A dry run always can (it only logs). Otherwise,
        without the pinned Go: the configuration-only sync stops the component with one line naming the explicit
        install; an explicit install whose package step left the component pending (mise missing) stops it too (the
        PENDING line names the rerun); any other explicit install fails (mise install --locked should have put it
        there)."""
        if self.runner.dry_run:
            return True
        go = self.mise_go()
        if go.is_file() and os.access(go, os.X_OK):
            return self.go_modules_ready(name, go)
        version = go.parent.parent.name
        if getattr(self, "skip_dependency_install", False):
            self.runner.log(f"{CONFIGURATION_ONLY} {name} not synced: its Go commands build with the pinned Go "
                            f"{version} (installer/mise.toml), which is not at {go}; an explicit install puts it "
                            f"there: {EXPLICIT_INSTALL} --components {name}")
            return False
        if name in self.pending_components:
            self.runner.log(f"Not syncing {name} now: its Go commands wait on the pending packages above")
            return False
        raise BootstrapError(f"{name}'s Go commands need the pinned Go {version} at {go}: {EXPLICIT_INSTALL} "
                             f"--components {name} installs it (mise install --locked)")

    def go_modules_ready(self, name: str, go: Path) -> bool:
        """The modules go.sum pins, in the user's module cache: the explicit install downloads them once per run (a
        failure stops it); the configuration-only sync checks offline that they are there, else stops component name
        with one line naming the explicit install."""
        if not getattr(self, "skip_dependency_install", False):
            if not getattr(self, "_go_modules_downloaded", False):
                download_go_modules(go, self.repo_root, os.environ, run=self.runner.run)
                self._go_modules_downloaded = True
            return True
        if getattr(self, "_go_modules_cached", None) is None:
            self._go_modules_cached = go_modules_cached(go, self.repo_root, os.environ)
        if not self._go_modules_cached:
            self.runner.log(f"{CONFIGURATION_ONLY} {name} not synced: the Go modules go.sum pins are not all in the "
                            f"module cache, and this sync downloads nothing; an explicit install downloads them: "
                            f"{EXPLICIT_INSTALL} --components {name}")
        return self._go_modules_cached

    def sync_go_root(self, source: str, target: Path) -> None:
        """A go sync root: its command package built and installed at target (install_go_binary)."""
        self.install_go_binary(source, target)

    def install_go_binary(self, package: str, target: Path) -> None:
        """Build the command package (repository-relative, tools/<unit>/cmd/<binary>) with the pinned Go and place it
        at target as a managed real file; a dry run only says so. The caller checks go_ready first."""
        if self.runner.dry_run:
            self.runner.log(f"Would build {target} from ./{package} with the pinned Go {self.mise_go()} "
                            f"(go build {' '.join(GO_BUILD_FLAGS)})")
            return
        self.materialize_repo_backed_target_path(target)
        self.ensure_directory(target.parent)
        staging = Path(tempfile.mkdtemp(prefix="bootstrap-go-"))
        try:
            try:
                built = build_go_binary(self.mise_go(), self.repo_root, package, staging / target.name, os.environ,
                                        run=self.runner.run)
            except GoBuildError as error:
                raise BootstrapError(str(error)) from error
            if target.is_file() and not target.is_symlink() and filecmp.cmp(built, target, shallow=False):
                self.runner.log(f"{target} is current (built from ./{package})")
                return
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
