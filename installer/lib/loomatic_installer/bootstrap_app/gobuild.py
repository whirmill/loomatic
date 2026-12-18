"""The go sync roots (the Go port, #303/#304): a component's command built from the repository with the pinned Go.

A `type = "go"` sync root names a command package (`source = "tools/<unit>/cmd/<binary>"`) and the file it installs
(`target`, ~/.local/bin/<binary>). Every install, the explicit one and the configuration-only sync (code arrives with
every merge), builds it with installer/mise.toml's go by its resolved path under mise's installs, never the go on
PATH: `go build -trimpath -buildvcs=false -o <staging file> ./<source>` from the checkout, offline (GO_ENVIRONMENT: no
toolchain or module download, the committed vendor/, no workspace, no cgo, no go env file), then places the binary
as a managed real file: unchanged, it is left as it is; another file there moves to the run's backup and the new one
is renamed over it. A selected component with a go sync root implies the go key on the explicit install
(package_lists.selection); on the configuration-only sync a missing Go stops that component with one line naming the
explicit install, as the other skipped package steps do (the run goes on and exits 0).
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
from runner import BootstrapError

from .core import CONFIGURATION_ONLY, EXPLICIT_INSTALL

# The environment of every Go build: the pinned toolchain only, the vendored modules only, no go.work, no cgo (a
# static binary needs no C toolchain), and no go env file of the user's (GOENV=off). Every inherited GO* and CGO_*
# variable is dropped first (a GOROOT, GOOS or GOFLAGS of the caller's would change what is built).
GO_ENVIRONMENT = {"GOTOOLCHAIN": "local", "GOFLAGS": "-mod=vendor", "GOWORK": "off", "CGO_ENABLED": "0",
                  "GOENV": "off"}
GO_BUILD_FLAGS = ("-trimpath", "-buildvcs=false")


def go_environment(environ: dict[str, str] | os._Environ[str]) -> dict[str, str]:
    """environ without its GO* and CGO_* variables, with GO_ENVIRONMENT."""
    env = {key: value for key, value in environ.items() if not key.startswith(("GO", "CGO_"))}
    env.update(GO_ENVIRONMENT)
    return env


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
            return True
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

    def sync_go_root(self, source: str, target: Path) -> None:
        """Build the command package source (repository-relative) with the pinned Go and place it at target."""
        package = f"./{source}"
        if self.runner.dry_run:
            self.runner.log(f"Would build {target} from {package} with the pinned Go {self.mise_go()} "
                            f"(go build {' '.join(GO_BUILD_FLAGS)})")
            return
        self.materialize_repo_backed_target_path(target)
        self.ensure_directory(target.parent)
        staging = Path(tempfile.mkdtemp(prefix="bootstrap-go-"))
        try:
            built = staging / target.name
            self.runner.run([str(self.mise_go()), "build", *GO_BUILD_FLAGS, "-o", str(built), package],
                            cwd=self.repo_root, env=go_environment(os.environ))
            if not built.is_file():
                raise BootstrapError(f"go build wrote no {built} for {package}")
            if target.is_file() and not target.is_symlink() and filecmp.cmp(built, target, shallow=False):
                self.runner.log(f"{target} is current (built from {package})")
                return
            if target.exists() or target.is_symlink():
                if target.is_dir() and not target.is_symlink():
                    self.backup_path(target)
                else:
                    self.backup_before_replace(target)
            self.runner.log(f"Installing {target} built from {package}")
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
