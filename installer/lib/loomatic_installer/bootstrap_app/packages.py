"""The package-list steps of an explicit install (#171, stage 8a): brew bundle, the distro-package check, mise install
--locked and uv tool install, for the entries the selected components name (package_lists.py). The
configuration-only sync (--skip-dependency-install) runs none of them, and the installer never runs sudo: a missing
distro package is reported with the exact command and the run ends pending (exit 75)."""
from __future__ import annotations

import os
import shutil
import tempfile
from collections.abc import Iterable
from pathlib import Path

import package_lists
from runner import BootstrapError, RunResult, shlex_quote

from .core import CONFIGURATION_ONLY, EXPLICIT_INSTALL

# Distro entries a command on PATH satisfies too: mise may come from its documented installer instead of the distro.
SATISFIED_BY_COMMAND = {"mise": "mise"}
STEPS = "brew bundle, the distro-package check, mise install --locked, uv tool install"


class PackagesMixin:
    def package_lists(self) -> package_lists.PackageLists:
        if getattr(self, "_package_lists", None) is None:
            self._package_lists = package_lists.load(self.repo_root)
        return self._package_lists

    def package_selection(self, components: Iterable[str]) -> dict[str, list[str]]:
        """The package-list entries the components need on this platform, per list (none: every list empty)."""
        names = [name for name in components if name in self.components]
        if not any(self.components[name].get("packages") for name in names):
            return {source: [] for source in package_lists.ORDER}
        return package_lists.selection(self.package_lists(), self.manifest, names, self.platform.key)

    def package_list_problems(self, components: Iterable[str]) -> list[str]:
        """The preflight's package-list issues: none unless a selected component names package-list entries."""
        if not any(self.components.get(name, {}).get("packages") for name in components):
            return []
        return package_lists.problems(self.package_lists(), self.manifest)

    def report_skipped_package_lists(self, components: Iterable[str]) -> None:
        """The configuration-only sync's one line for the package-list steps it skips (only when some are selected)."""
        selected = self.package_selection(components)
        if any(selected.values()):
            entries = ", ".join(entry for source in package_lists.ORDER for entry in selected[source])
            self.runner.log(f"{CONFIGURATION_ONLY} package lists skipped ({STEPS}: {entries}); an explicit install "
                            f"runs them: {EXPLICIT_INSTALL}")

    def install_package_lists(self, components: Iterable[str]) -> None:
        """Run the package-list steps for the components' entries, in package_lists.ORDER."""
        selected = self.package_selection(components)
        if not any(selected.values()):
            return
        self.brew_bundle(selected["brew"])
        self.check_distro_packages(selected["distro"])
        self.mise_install(selected["mise"])
        self.uv_tools_install(selected["uv"])

    def brew_bundle(self, names: list[str]) -> None:
        """brew bundle --no-upgrade with the selected Brewfile entries (a temporary Brewfile of just those lines)."""
        if not names:
            return
        if shutil.which("brew") is None and not self.runner.dry_run:
            raise BootstrapError(f"Homebrew is missing and the selection needs {', '.join(names)} from the "
                                 "installer's Brewfile: install Homebrew (https://brew.sh, docs/bootstrap.md "
                                 f"\"Bootstrap order\") and rerun {EXPLICIT_INSTALL}")
        lists = self.package_lists()
        with tempfile.TemporaryDirectory(prefix="bootstrap-brewfile-") as directory:
            brewfile = Path(directory) / "Brewfile"
            brewfile.write_text("".join(f"{lists.brew[name]}\n" for name in names))
            self.runner.run(["brew", "bundle", "install", "--no-upgrade", f"--file={brewfile}"])

    def check_distro_packages(self, names: list[str]) -> None:
        """Check the selected linux-packages.txt entries with pacman -T; never install them. What is missing goes to
        pending_packages: the end of the run names the exact sudo command and the run exits 75."""
        wanted = [name for name in names
                  if not (name in SATISFIED_BY_COMMAND and shutil.which(SATISFIED_BY_COMMAND[name]))]
        if not wanted:
            return
        if self.runner.dry_run:
            self.runner.log(f"Would check the distro packages {' '.join(wanted)} (pacman -T); never installs them")
            return
        pacman = shutil.which("pacman")
        if pacman is None:
            # installer/linux-packages.txt names Arch packages: elsewhere they are the user's to map and install.
            self.pending_packages.extend(name for name in wanted if name not in self.pending_packages)
            return
        result = self.runner.run([pacman, "-T", *wanted], capture_output=True, check=False, probe=True)
        if isinstance(result, RunResult) or result.returncode == 0:
            return
        if result.returncode != 127:  # pacman -T: 127 lists the unsatisfied packages, anything else is an error
            raise BootstrapError(f"pacman -T {' '.join(wanted)} failed ({result.returncode}): "
                                 f"{(result.stderr or result.stdout).strip()}")
        for name in result.stdout.split():
            if name not in self.pending_packages:
                self.pending_packages.append(name)

    def report_pending_packages(self) -> None:
        """The one line naming the missing distro packages and the command that installs them (exit 75 follows)."""
        if not self.pending_packages:
            return
        packages = " ".join(self.pending_packages)
        command = (f"sudo pacman -S --needed {packages}" if shutil.which("pacman") else
                   f"install {packages} with your distribution's package manager (installer/linux-packages.txt names "
                   "Arch packages; docs/bootstrap.md, \"apt and dnf hosts\")")
        home = "" if self.home == Path.home() else f" --home {shlex_quote(str(self.home))}"
        rerun = f"cd {shlex_quote(str(self.repo_root))} && python3 installer/sync.py install --yes{home}"
        self.runner.log(f"PENDING (distro packages the installer never installs, it runs no sudo): {command}; "
                        f"everything else is synced. Then rerun: {rerun}")

    def mise_environment(self) -> dict[str, str]:
        """mise reads only installer/mise.toml (as its global config, with mise.lock beside it) and, for a --home
        other than this user's, keeps its data, cache, state and config under that home."""
        env = {**os.environ, "MISE_GLOBAL_CONFIG_FILE": str(self.repo_root / package_lists.MISE_CONFIG),
               "MISE_LOCKED": "1", "MISE_YES": "1"}
        if self.home != Path.home():
            env.update(MISE_DATA_DIR=str(self.home / ".local/share/mise"), MISE_CACHE_DIR=str(self.home / ".cache/mise"),
                       MISE_STATE_DIR=str(self.home / ".local/state/mise"), MISE_CONFIG_DIR=str(self.home / ".config/mise"))
        return env

    def mise_install(self, keys: list[str]) -> None:
        """mise install --locked with the selected mise.toml keys, then their executables linked into ~/.local/bin."""
        if not keys:
            return
        mise = shutil.which("mise")
        if mise is None:
            if self.runner.dry_run:
                mise = "mise"
            elif "mise" in self.pending_packages:
                self.runner.log(f"Not installing {', '.join(keys)} now: mise is missing (pending above)")
                return
            else:
                raise BootstrapError(f"mise is missing and the selection needs {', '.join(keys)} from "
                                     "installer/mise.toml: install mise (docs/bootstrap.md, \"Bootstrap order\") and "
                                     f"rerun {EXPLICIT_INSTALL}")
        env = self.mise_environment()
        with tempfile.TemporaryDirectory(prefix="bootstrap-mise-") as directory:
            # From an empty directory: no project mise.toml or .tool-versions of the user's joins the run.
            self.runner.run([mise, "install", "--locked", *keys], cwd=Path(directory), env=env)
            for key in keys:
                self.link_mise_tool(mise, key, env, Path(directory))

    def link_mise_tool(self, mise: str, key: str, env: dict[str, str], cwd: Path) -> None:
        """Link each executable of key's installed version into ~/.local/bin, moving any other file there (a former
        archive install's link included) into this run's backup."""
        if self.runner.dry_run:
            self.runner.log(f"Would link the executables of {key} into {self.home / '.local/bin'}")
            return
        result = self.runner.run([mise, "bin-paths", key], cwd=cwd, env=env, capture_output=True)
        bin_dir = self.home / ".local/bin"
        data = env.get("MISE_DATA_DIR") or str(Path(env.get("XDG_DATA_HOME") or self.home / ".local/share") / "mise")
        installs = Path(data) / "installs"
        linked = []
        for line in result.stdout.splitlines():
            directory = Path(line.strip())
            if not line.strip() or not directory.is_dir():
                continue
            for executable in sorted(directory.iterdir()):
                if executable.name.startswith(".") or not executable.is_file() or not os.access(executable, os.X_OK):
                    continue
                link = bin_dir / executable.name
                if link.is_symlink() and os.readlink(link) == str(executable):
                    linked.append(executable.name)
                    continue
                self.ensure_directory(bin_dir)
                if link.is_symlink() and Path(os.readlink(link)).is_relative_to(installs):
                    link.unlink()  # this link to another mise version of it: replaced, not backed up
                else:
                    self.backup_path(link)
                link.symlink_to(executable)
                linked.append(executable.name)
        if not linked:
            raise BootstrapError(f"mise installed {key} but `mise bin-paths {key}` shows no executable to link")
        self.runner.log(f"{key}: linked {', '.join(linked)} into {bin_dir}")

    def uv_tools_install(self, names: list[str]) -> None:
        """uv tool install for each selected uv-tools.toml entry, at its pin, Python, cutoff and extra pins. Without
        --force: a ~/.local/bin executable uv does not manage stops the run (uv names it) instead of being replaced."""
        if not names:
            return
        local = self.home / ".local/bin/uv"
        uv = str(local) if local.is_file() else shutil.which("uv")
        if uv is None:
            if not self.runner.dry_run:
                raise BootstrapError(f"uv is missing and the selection needs {', '.join(names)} from "
                                     f"installer/uv-tools.toml: install uv and rerun {EXPLICIT_INSTALL}")
            uv = "uv"
        self.ensure_directory(self.home / ".local/bin")
        for name in names:
            tool = self.package_lists().uv[name]
            self.runner.run([
                "env", f"UV_TOOL_BIN_DIR={self.home / '.local/bin'}", f"UV_TOOL_DIR={self.home / '.local/share/uv/tools'}",
                uv, "tool", "install", "--no-progress", "--python", str(tool["python"]),
                "--exclude-newer", str(tool["exclude-newer"]),
                *(arg for extra in tool.get("with", []) for arg in ("--with", str(extra))), str(tool["package"]),
            ])
