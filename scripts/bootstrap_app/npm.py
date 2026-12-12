"""npm, nvm and Python user tools."""
from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
from pathlib import Path
from typing import Any

import bootstrap_downloads  # called through the module: one patch point for tests
from bootstrap_journal import PROBE_TIMED_OUT, PROBE_TIMEOUT_ENV, BootstrapError, RunResult, probe_timeout, shlex_quote
from bootstrap_sync import atomic_write_bytes
from loomatic_paths import is_managed_shim, shim_header

from .core import parse_version, version_at_least


class NpmMixin:
    def nvm_meets_pin(self, config: dict[str, Any]) -> bool:
        """True when ~/.nvm/nvm.sh reports a version at or above the pinned nvm-install-script installer's.

        A bounded probe (also under --dry-run: it only sources nvm.sh with --no-use): an nvm.sh that
        cannot be read or sourced, a failing, timed-out or unparseable `nvm --version`, or an older nvm
        counts as not present, so install runs the pinned install.sh, which upgrades ~/.nvm in place.
        """
        pins = [str(installer["version"]).removeprefix("v") for installer in config.get("installers", {}).values()
                if installer.get("method") == "nvm-install-script" and installer.get("version")]
        if not pins:
            return True
        nvm_dir = self.home / ".nvm"
        env = {**os.environ, "NVM_DIR": str(nvm_dir)}
        result = self.runner.run(["bash", "-c", '. "$NVM_DIR/nvm.sh" --no-use && nvm --version'],
                                 capture_output=True, check=False, dry_run=False, probe=True, env=env)
        lines = result.stdout.strip().splitlines() if isinstance(result, subprocess.CompletedProcess) else []
        if result.returncode or not lines:
            return False
        try:
            return version_at_least(lines[-1].strip().removeprefix("v"), max(pins, key=parse_version))
        except ValueError:
            return False

    def install_nvm(self, *, version: str, revision: str, url: str, sha256: str) -> None:
        # Presence (nvm_meets_pin) is decided by install_dependency: an existing older or broken ~/.nvm is
        # upgraded in place by the pinned install.sh (git fetch of the revision, or its script download).
        nvm_dir = self.home / ".nvm"
        if self.runner.dry_run:
            self.runner.log(
                f"Would install nvm {version} to {nvm_dir} with PROFILE=/dev/null via the official install script"
            )
            return

        with tempfile.TemporaryDirectory(prefix="bootstrap-nvm-") as tempdir_str:
            tempdir = Path(tempdir_str)
            installer = tempdir / "install-nvm.sh"
            installer.write_bytes(bootstrap_downloads.fetch(url, sha256=sha256))
            installer.chmod(0o755)
            env = os.environ.copy()
            env["PROFILE"] = "/dev/null"
            env["NVM_DIR"] = str(nvm_dir)
            env["NVM_INSTALL_VERSION"] = revision
            self.runner.log("$ " + " ".join(shlex_quote(part) for part in ["bash", str(installer)]))
            subprocess.run(["bash", str(installer)], text=True, check=True, env=env)

    def write_browser_cli_shim(self, node: Path, cli: Path) -> None:
        if not node.is_file() or not cli.is_file():
            raise BootstrapError("Browser installation did not expose node and playwright-cli")
        target = self.home / ".local/bin/playwright-cli"
        if target.exists() or target.is_symlink():
            if target.is_symlink() or not is_managed_shim(target.read_text(), "browser"):
                raise BootstrapError("Refusing to overwrite unmanaged ~/.local/bin/playwright-cli")
        target.parent.mkdir(parents=True, exist_ok=True)
        body = f'{shim_header("browser")}exec {shlex_quote(str(node))} {shlex_quote(str(cli))} "$@"\n'
        atomic_write_bytes(target, body.encode(), mode=0o755)

    def npm_prefix_args(self, npm: str) -> list[str]:
        """`--prefix ~/.local` for a system npm whose global prefix the user cannot write (Linux /usr)
        or that is a Homebrew prefix on macOS (brew formulae own its bin).

        Never sudo, and never a prefix in ~/.npmrc: nvm refuses to work with one and
        offers to delete it at every interactive shell. Binaries land in ~/.local/bin.
        `npm prefix -g` is a bounded probe (also under --dry-run, it changes nothing); when it fails or
        times out npm keeps its own global prefix, as before the probe was bounded.
        """
        try:
            result = self.runner.run([npm, "prefix", "-g"], capture_output=True, check=False, dry_run=False, probe=True)
        except OSError:
            return []
        prefix = result.stdout.strip() if not isinstance(result, RunResult) and result.returncode == 0 else ""
        if not prefix:
            return []
        local = ["--prefix", str(self.home / ".local")]
        # Homebrew's node globals link into the brew prefix's bin, where formulae
        # (pi-coding-agent among them) own the same command names.
        if self.platform.key == "darwin" and (Path(prefix) / "bin/brew").is_file():
            return local
        modules = Path(prefix) / "lib/node_modules"
        if os.access(modules if modules.is_dir() else prefix, os.W_OK):
            return []
        return local

    def probe_path(self, command: list[str], what: str) -> Path:
        """The path a bounded probe prints (npm root -g, nvm which current); a timeout, a failure or no output
        raises a BootstrapError naming the probe, so no shim is written from an empty path."""
        result = self.runner.run(command, capture_output=True, check=False, probe=True)
        output = "" if isinstance(result, RunResult) else result.stdout.strip()
        if result.returncode == PROBE_TIMED_OUT:
            raise BootstrapError(f"{what} timed out after {probe_timeout():g}s ({PROBE_TIMEOUT_ENV} raises the bound); "
                                 "no shim was written")
        if result.returncode or not output:
            raise BootstrapError(f"{what} failed ({result.returncode}) or printed no path; no shim was written")
        return Path(output)

    def prepare_managed_npm_commands(self, config: dict[str, Any]) -> bool:
        """Clear ~/.local/bin for a managed_only npm install; True when a managed Pi shim was there.

        A foreign entry goes to the backup. Our own shim is removed (npm will not
        replace a file it did not link) and rewritten after the install.
        """
        target = self.home / ".local/bin/pi"
        had_shim = self.managed_shim_target(target) is not None and self.is_managed_path(config, target)
        self.backup_unmanaged_commands(config)
        if had_shim and not self.runner.dry_run:
            target.unlink()
        return had_shim

    def write_managed_pi_shim(self, config: dict[str, Any], node: Path) -> None:
        """Pin the Node that runs the managed Pi: replace npm's ~/.local/bin/pi link with the shim."""
        target = self.home / ".local/bin/pi"
        root = self.managed_command_root(config)
        if root is None:
            raise BootstrapError("pi-coding-agent has no managed npm root")
        cli = root / "dist/bundle/cli.js"
        if target.is_symlink():
            cli = Path(os.path.realpath(target))
            if not cli.is_relative_to(os.path.realpath(root)):
                raise BootstrapError(f"Refusing to replace {target}: it does not link into {root}")
            target.unlink()
        self.write_pi_cli_shim(node, cli)

    def pinned_pi_node(self, config: dict[str, Any] | None = None) -> Path | None:
        """The nvm Node the managed Pi shim must run (node_version), or None when Pi pins none."""
        version = (config or self.dependencies.get("pi-coding-agent", {})).get("node_version")
        return self.home / f".nvm/versions/node/v{version}/bin/node" if version else None

    def ensure_nvm_node(self, version: str) -> Path:
        """~/.nvm/versions/node/v<version>/bin/node, installed with nvm when missing (nvm keeps an existing default alias)."""
        node = self.home / f".nvm/versions/node/v{version}/bin/node"
        if node.is_file():
            return node
        nvm_script = self.home / ".nvm/nvm.sh"
        if not nvm_script.exists() and not self.runner.dry_run:
            raise BootstrapError(f"~/.nvm/nvm.sh is required to install Pi's pinned Node {version}")
        self.runner.run(["bash", "-lc", f"source {shlex_quote(str(nvm_script))} && nvm install {shlex_quote(version)}"])
        if not self.runner.dry_run and not node.is_file():
            raise BootstrapError(f"nvm install {version} did not produce {node}")
        return node

    def install_npm_global(self, packages: list[str], *, managed: dict[str, Any] | None = None,
                           before: str | None = None) -> None:
        """npm install -g, never sudo.

        managed is a managed_only dependency's config: its package then always goes
        to npm's --prefix ~/.local (~/.local/lib/node_modules/<package>, bins
        linked from ~/.local/bin), whichever npm runs, and never into a Homebrew
        or nvm prefix. before is npm's --before publish-date cutoff, so a pin
        resolves the same transitive packages on every machine.
        """
        browser_cli = any(package.startswith("@playwright/cli@") for package in packages)
        pi_cli = any(package.startswith("@earendil-works/pi-coding-agent@") for package in packages)
        if managed:
            self.prepare_managed_npm_commands(managed)
        local_prefix = ["--prefix", str(self.home / ".local")]
        cutoff = ["--before", before] if before else []
        if managed and pi_cli and managed.get("node_version"):
            # Pi's Node is pinned exactly: that nvm Node's own npm installs it and the shim runs it.
            node = self.ensure_nvm_node(str(managed["node_version"]))
            npm_cli = node.parent / "npm"
            self.runner.run(["env", f"PATH={node.parent}{os.pathsep}{os.environ.get('PATH', '')}", str(npm_cli),
                             "install", "-g", *local_prefix, *cutoff, *packages])
            if self.runner.dry_run:
                self.runner.log(f"Would pin {node} for the managed Pi with a ~/.local/bin/pi shim")
            else:
                self.write_managed_pi_shim(managed, node)
            return
        npm = shutil.which("npm")
        if pi_cli and npm and not self.runner.dry_run:
            node = shutil.which("node")
            # A failed or timed-out probe (PROBE_TIMED_OUT) counts as no usable Node: nvm's installs Pi.
            probe = self.runner.run([node, "--version"], capture_output=True, check=False, probe=True) if node else None
            if not probe or probe.returncode or not version_at_least(probe.stdout.strip().removeprefix("v"), "24.0.0"):
                npm = None
        if npm:
            prefix = local_prefix if managed else self.npm_prefix_args(npm)
            self.runner.run([npm, "install", "-g", *prefix, *cutoff, *packages])
            if managed:
                # Pi always runs on the probed Node >= 24, never on a project's Node: pin it in the shim.
                if pi_cli and not self.runner.dry_run:
                    self.write_managed_pi_shim(managed, Path(shutil.which("node") or "/nonexistent-node"))
                elif pi_cli:
                    self.runner.log("Would pin the PATH Node for the managed Pi with a ~/.local/bin/pi shim")
                return
            target = self.home / ".local/bin/playwright-cli"
            # Repair our own shim if an nvm upgrade removed its previous Node.
            if browser_cli and not self.runner.dry_run and target.is_file() and not target.is_symlink() and is_managed_shim(target.read_text(), "browser"):
                root = self.probe_path([npm, "root", "-g", *prefix], "npm root -g")
                node = Path(npm).parent / "node"
                if not node.is_file():
                    node = Path(shutil.which("node") or "/nonexistent-node")
                self.write_browser_cli_shim(node, root / "@playwright/cli/playwright-cli.js")
            pi_target = self.home / ".local/bin/pi"
            if pi_cli and not self.runner.dry_run and pi_target.is_file() and not pi_target.is_symlink() and is_managed_shim(pi_target.read_text(), "Pi"):
                root = self.probe_path([npm, "root", "-g", *prefix], "npm root -g")
                self.write_pi_cli_shim(Path(shutil.which("node") or "/nonexistent-node"), root / "@earendil-works/pi-coding-agent/dist/bundle/cli.js")
            return

        nvm_script = self.home / ".nvm/nvm.sh"
        if not nvm_script.exists():
            raise BootstrapError("npm or ~/.nvm/nvm.sh is required to install global npm dependencies")
        package_args = " ".join(shlex_quote(package) for package in packages)
        prefix_args = " ".join(shlex_quote(part) for part in local_prefix) + " " if managed else ""
        prefix_args += "".join(shlex_quote(part) + " " for part in cutoff)
        self.runner.run(["bash", "-lc", f"source {shlex_quote(str(nvm_script))} && nvm install --lts && npm install -g {prefix_args}{package_args}"])
        nvm_current = ["bash", "-lc", f"source {shlex_quote(str(nvm_script))} && nvm use --lts >/dev/null && nvm which current"]
        if managed and pi_cli:
            if self.runner.dry_run:
                self.runner.log("Would pin nvm's Node for the managed Pi with a ~/.local/bin/pi shim")
                return
            # The PATH Node is missing or too old for Pi: the shim runs nvm's.
            self.write_managed_pi_shim(managed, self.probe_path(nvm_current, "nvm which current"))
            return
        # A focused Codex install may run without nvm's bin on the parent PATH.
        if browser_cli:
            if self.runner.dry_run:
                self.runner.log("Would expose the nvm-installed browser CLI in ~/.local/bin")
                return
            node = self.probe_path(nvm_current, "nvm which current")
            self.write_browser_cli_shim(node, (node.parent / "playwright-cli").resolve())
        if pi_cli:
            if self.runner.dry_run:
                self.runner.log("Would expose the nvm-installed Pi CLI in ~/.local/bin")
                return
            node = self.probe_path(nvm_current, "nvm which current")
            self.write_pi_cli_shim(node, (node.parent / "pi").resolve())

    def write_pi_cli_shim(self, node: Path, cli: Path) -> None:
        target = self.home / ".local/bin/pi"
        if target.exists() or target.is_symlink():
            if target.is_symlink() or not is_managed_shim(target.read_text(), "Pi"):
                raise BootstrapError("Refusing to overwrite unmanaged ~/.local/bin/pi")
        target.parent.mkdir(parents=True, exist_ok=True)
        # Pi never self-updates here; its latest-version notice only nags (Homebrew's wrapper set this too).
        body = (f'{shim_header("Pi")}export PI_SKIP_VERSION_CHECK=1\n'
                f'exec {shlex_quote(str(node))} {shlex_quote(str(cli))} "$@"\n')
        atomic_write_bytes(target, body.encode(), mode=0o755)
