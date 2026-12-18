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
from .npm import NODE_SHIMS

# An install that left distro packages for the user (the installer never runs sudo) ends with this status once everything
# else is synced: EX_TEMPFAIL, which forge-task finish reports as a pending post-merge, a warning, not a failure.
PENDING_EXIT = 75
# Brewfile casks that another cask of Homebrew's stands in for: they conflict, so brew bundle would fail installing the
# listed one over it (Rex.app's snapshot channel).
CASK_ALTERNATIVES = {"rex-app": ("rex-app@snapshot",)}
# Distro entries a command satisfies too (local_command): mise may come from its documented installer instead of the
# distro, into ~/.local/bin.
SATISFIED_BY_COMMAND = {"mise": "mise"}
# The mise.toml key of uv: the uv tool installs run on it (uv_tools_install).
MISE_UV = "aqua:astral-sh/uv"
# The mise.toml key of antidote (the zsh component's, #262): no executable, so link_mise_tool links its install at
# ~/.local/share/antidote instead (link_mise_antidote).
MISE_ANTIDOTE = "http:antidote"
# The mise.toml keys whose tools came from Homebrew or the distro before #249: a copy of their executables that a
# package manager installed stays (the installer never removes one), and the install log names it with the command
# that would (report_system_copies). Their ~/.local/bin links come ahead of the system and Homebrew directories on the
# zsh configuration's PATH.
FORMER_SYSTEM_KEYS = frozenset({
    "aqua:astral-sh/uv", "aqua:mikefarah/yq", "github:ast-grep/ast-grep", "aqua:gitlab.com/gitlab-org/cli",
    "aqua:koalaman/shellcheck", "aqua:mvdan/sh", "aqua:rhysd/actionlint", "aqua:BurntSushi/ripgrep", "aqua:sharkdp/fd",
    "aqua:junegunn/fzf", "aqua:jqlang/jq", "aqua:cli/cli", "aqua:neovim/neovim", "aqua:tree-sitter/tree-sitter",
    "aqua:jesseduffield/lazygit", "aqua:LuaLS/lua-language-server", "aqua:artempyanykh/marksman", "aqua:sharkdp/bat",
    "aqua:direnv/direnv", "github:jgm/pandoc", "http:1password-cli"})
# Executables a Homebrew cask installed outside the Homebrew prefix (1password-cli's pkg puts op in /usr/local/bin).
CASK_EXECUTABLES = {"op": "1password-cli"}
STEPS = "brew bundle, the distro-package check, mise install --locked, uv tool install"
# Inherited mise variables that would add configuration to installer/mise.toml's (mise_environment drops them).
MISE_INHERITED = ("MISE_CONFIG_FILE", "MISE_ENV", "MISE_OVERRIDE_CONFIG_FILENAMES",
                  "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES", "MISE_SETTINGS")


def lies_under(link: Path, directory: Path) -> bool:
    """Whether link's target lies under directory, both sides with their symlinked parents resolved and `..` folded
    (the target itself is not followed: it may be missing, or a link of its own)."""
    target = link.parent / os.readlink(link)
    return (target.parent.resolve() / target.name).is_relative_to(directory.resolve())


class PackagesMixin:
    def package_lists(self) -> package_lists.PackageLists:
        if getattr(self, "_package_lists", None) is None:
            self._package_lists = package_lists.load(self.repo_root)
        return self._package_lists

    def package_selection(self, components: Iterable[str]) -> dict[str, list[str]]:
        """The package-list entries the components need on this platform, per list (none: every list empty)."""
        names = [name for name in components if name in self.components]
        # A go sync root implies the go key (package_lists.selection).
        if not any(self.components[name].get("packages") or self.go_sync_roots(self.components[name]) for name in names):
            return {source: [] for source in package_lists.ORDER}
        return package_lists.selection(self.package_lists(), self.manifest, names, self.platform.key)

    def package_list_problems(self, components: Iterable[str]) -> list[str]:
        """The preflight's package-list issues: none unless a selected component names package-list entries."""
        if not any(self.components.get(name, {}).get("packages") or self.go_sync_roots(self.components.get(name, {}))
                   for name in components):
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
        if package_lists.GO in selected["mise"]:
            # The Go modules too, before any configuration is written (gobuild.prefetch_go_modules).
            self.prefetch_go_modules()
        self.uv_tools_install(selected["uv"])
        self.pending_components = self.deferred_components(components)
        # Not on the home yet: neither marked (write_installed_marker) nor recorded until its package step has run.
        self.withheld_components = [name for name in self.pending_components if not self.has_component(name)]

    def deferred_components(self, components: Iterable[str]) -> list[str]:
        """The components whose package step this run left pending: a distro entry missing (pending_packages), a
        mise entry skipped while mise is, or a uv tool skipped while mise's uv is."""
        pending, skipped, waiting = set(self.pending_packages), set(self.deferred_mise_keys), set(self.deferred_uv_tools)
        deferred = []
        for name in sorted(set(components)):
            selected = self.package_selection([name])
            if pending & set(selected["distro"]) or skipped & set(selected["mise"]) or waiting & set(selected["uv"]):
                deferred.append(name)
        return deferred

    def local_command(self, name: str) -> str | None:
        """name from ~/.local/bin, where mise's and uv's own installers put it (not on PATH before ~/.zshenv is
        synced), else from PATH."""
        local = self.home / ".local/bin" / name
        if local.is_file() and os.access(local, os.X_OK):
            return str(local)
        return shutil.which(name)

    def brew_bundle(self, names: list[str]) -> None:
        """brew bundle --no-upgrade with the selected Brewfile entries (a temporary Brewfile of just those lines)."""
        if not names:
            return
        brew = shutil.which("brew")
        if brew is None and not self.runner.dry_run:
            raise BootstrapError(f"Homebrew is missing and the selection needs {', '.join(names)} from the "
                                 "installer's Brewfile: install Homebrew (https://brew.sh, docs/package-sources.md "
                                 f"\"Bootstrap order\") and rerun {EXPLICIT_INSTALL}")
        if brew is not None:
            names = [name for name in names if not self.cask_alternative_installed(name, Path(brew))]
            if not names:
                return
        lists = self.package_lists()
        with tempfile.TemporaryDirectory(prefix="bootstrap-brewfile-") as directory:
            brewfile = Path(directory) / "Brewfile"
            brewfile.write_text("".join(f"{lists.brew[name]}\n" for name in names))
            self.runner.run(["brew", "bundle", "install", "--no-upgrade", f"--file={brewfile}"])

    def cask_alternative_installed(self, name: str, brew: Path) -> bool:
        """Whether Homebrew already has a cask standing in for Brewfile entry name (CASK_ALTERNATIVES), in the Caskroom
        of brew's prefix (brew is <prefix>/bin/brew); never runs brew to ask."""
        for alternative in CASK_ALTERNATIVES.get(name, ()):
            if (brew.parent.parent / "Caskroom" / alternative).is_dir():
                self.runner.log(f"Not installing the {name} cask: Homebrew has {alternative}, which conflicts with it")
                return True
        return False

    def check_distro_packages(self, names: list[str]) -> None:
        """Check the selected linux-packages.txt entries with pacman -T; never install them. What is missing goes to
        pending_packages: the end of the run names the exact sudo command and the run exits 75."""
        wanted = [name for name in names
                  if not (name in SATISFIED_BY_COMMAND and self.local_command(SATISFIED_BY_COMMAND[name]))]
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
        """The one line naming the missing distro packages, the command that installs them and the rerun that then
        installs the components waiting on them (exit 75 follows). An install without --components selects only the
        defaults (or the pinned selection) and the overlay's: a pending component outside the defaults is named."""
        if not self.pending_packages:
            return
        packages = " ".join(self.pending_packages)
        command = (f"sudo pacman -S --needed {packages}" if shutil.which("pacman") else
                   f"install {packages} with your distribution's package manager (installer/linux-packages.txt names "
                   "Arch packages; docs/package-sources.md, \"apt and dnf hosts\")")
        home = "" if self.is_own_home() else f" --home {shlex_quote(str(self.home))}"
        rerun = f"cd {shlex_quote(str(self.repo_root))} && python3 installer/sync.py install --yes{home}"
        if not set(self.pending_components) <= set(self.base_components()):
            rerun += f" --components {shlex_quote(','.join(self.pending_components))}"
            if self.explicit_dependencies is not None:
                rerun += f" --dependencies {shlex_quote(self.explicit_dependencies)}"
        self.runner.log(f"PENDING (distro packages the installer never installs, it runs no sudo): {command}; "
                        f"everything else is synced. Then rerun: {rerun}")

    def mise_data_env(self) -> dict[str, str]:
        """This environment without the inherited variables adding mise configuration; for a --home other than this
        user's, mise's data, cache and state under that home."""
        env = {name: value for name, value in os.environ.items() if name not in MISE_INHERITED}
        if not self.is_own_home():
            env.update(MISE_DATA_DIR=str(self.home / ".local/share/mise"), MISE_CACHE_DIR=str(self.home / ".cache/mise"),
                       MISE_STATE_DIR=str(self.home / ".local/state/mise"))
        return env

    def mise_environment(self, scratch: Path) -> dict[str, str]:
        """mise reads only installer/mise.toml (as its global config, with mise.lock beside it): its configuration
        directory is an empty one in scratch (no ~/.config/mise/conf.d or settings.toml), the system file a missing
        one, no config search goes above scratch, and inherited variables adding configuration are dropped. For a
        --home other than this user's, its data, cache and state go under that home (mise_data_env)."""
        config_dir = scratch / "config"
        config_dir.mkdir()
        env = self.mise_data_env()
        env.update(MISE_GLOBAL_CONFIG_FILE=str(self.repo_root / package_lists.MISE_CONFIG), MISE_LOCKED="1",
                   MISE_YES="1", MISE_CONFIG_DIR=str(config_dir), MISE_SYSTEM_CONFIG_FILE=str(config_dir / "system.toml"),
                   MISE_CEILING_PATHS=str(scratch))
        return env

    def mise_install(self, keys: list[str]) -> None:
        """mise install --locked with the selected mise.toml keys, then their executables linked into ~/.local/bin."""
        if not keys:
            return
        # Node and Go first: the npm: keys run on node (mise refuses one whose configured node is not installed yet),
        # the go: keys build with go.
        keys = sorted(keys, key=lambda key: {package_lists.NODE: 0, package_lists.GO: 1}.get(key, 2))
        mise = self.local_command("mise")
        if mise is None:
            if self.runner.dry_run:
                mise = "mise"
            elif "mise" in self.pending_packages:
                self.runner.log(f"Not installing {', '.join(keys)} now: mise is missing (pending above)")
                self.deferred_mise_keys.extend(keys)
                return
            else:
                raise BootstrapError(f"mise is missing and the selection needs {', '.join(keys)} from "
                                     "installer/mise.toml: install mise (docs/package-sources.md, \"Bootstrap order\") and "
                                     f"rerun {EXPLICIT_INSTALL}")
        with tempfile.TemporaryDirectory(prefix="bootstrap-mise-") as directory:
            scratch = Path(directory).resolve()  # macOS: /var is a symlink; MISE_CEILING_PATHS compares resolved paths
            env = self.mise_environment(scratch)
            # From an empty directory: no project mise.toml or .tool-versions of the user's joins the run.
            cwd = scratch / "work"
            cwd.mkdir()
            self.runner.run([mise, "install", "--locked", *keys], cwd=cwd, env=env)
            for key in keys:
                linked = self.link_mise_tool(mise, key, env, cwd)
                if key in FORMER_SYSTEM_KEYS:
                    self.report_system_copies(linked, env)
            self.prune_mise_links(env)

    def mise_installs(self, env: dict[str, str]) -> Path:
        """Where mise installs tool versions in env (MISE_DATA_DIR/installs)."""
        data = env.get("MISE_DATA_DIR") or str(Path(env.get("XDG_DATA_HOME") or self.home / ".local/share") / "mise")
        return Path(data) / "installs"

    def prune_mise_links(self, env: dict[str, str]) -> None:
        """Remove the ~/.local/bin links left dangling into mise's installs (a mise uninstall, a version that dropped
        an executable); every other link, dangling or not, and every file stay."""
        bin_dir = self.home / ".local/bin"
        if self.runner.dry_run or not bin_dir.is_dir():
            return
        installs = self.mise_installs(env)
        for link in sorted(bin_dir.iterdir()):
            if link.is_symlink() and not link.exists() and lies_under(link, installs):
                self.runner.log(f"Removing {link}: it points to a version mise no longer has")
                link.unlink()

    def link_mise_tool(self, mise: str, key: str, env: dict[str, str], cwd: Path) -> list[str]:
        """Link each executable of key's installed version into ~/.local/bin, moving any other file there (a former
        archive install's link included) into this run's backup; the names linked. A NODE_SHIMS key gets managed
        shims onto mise's Node instead (write_node_shims), MISE_ANTIDOTE its directory link (link_mise_antidote); go is
        not linked (the installer's build toolchain, gobuild.py)."""
        if key in NODE_SHIMS:
            self.write_node_shims(mise, key, env, cwd)
            return []
        if key == MISE_ANTIDOTE:
            self.link_mise_antidote(mise, env, cwd)
            return []
        if key == package_lists.GO:
            # The installer's build toolchain (gobuild.py), run by its resolved path: the go on PATH stays the user's.
            self.runner.log(f"{key}: the pinned Go builds the selected Go commands; not linked into "
                            f"{self.home / '.local/bin'}")
            return []
        if self.runner.dry_run:
            self.runner.log(f"Would link the executables of {key} into {self.home / '.local/bin'}")
            return []
        result = self.runner.run([mise, "bin-paths", key], cwd=cwd, env=env, capture_output=True)
        bin_dir = self.home / ".local/bin"
        installs = self.mise_installs(env)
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
                if link.is_symlink() and lies_under(link, installs):
                    link.unlink()  # this link to another mise version of it: replaced, not backed up
                else:
                    self.backup_path(link)
                link.symlink_to(executable)
                linked.append(executable.name)
        if not linked:
            raise BootstrapError(f"mise installed {key} but `mise bin-paths {key}` shows no executable to link")
        self.runner.log(f"{key}: linked {', '.join(linked)} into {bin_dir}")
        return linked

    def report_system_copies(self, names: Iterable[str], env: dict[str, str]) -> None:
        """One line per copy of a linked executable that a package manager installed, on PATH outside the home: it
        stays (the installer never removes one) behind mise's ~/.local/bin link, named with the command that removes
        it where the package is known (Homebrew's Cellar or Caskroom, pacman -Qqo). Runs no package change."""
        local_bin = os.path.realpath(self.home / ".local/bin")
        # The target home and, for a --home other than this user's, this user's own home too.
        homes = {Path(os.path.realpath(self.home)), Path(os.path.realpath(Path.home()))}
        installs = os.path.realpath(self.mise_installs(env))
        for name in names:
            for copy in self.command_copies(name):
                # Its directory resolved too: a home's own link to a file outside it (reached through a symlinked
                # home or not) is the user's, as a file under a home is.
                real, directory = Path(os.path.realpath(copy)), Path(os.path.realpath(Path(copy).parent))
                if (str(directory) == local_bin or real.is_relative_to(installs)
                        or any(directory.is_relative_to(home) or real.is_relative_to(home) for home in homes)):
                    continue  # mise's own link, or a copy of the user's under a home: no package's
                removal = self.system_copy_removal(name, Path(copy))
                self.runner.log(f"{name}: a system copy stays at {copy} (the installer never removes it; the zsh "
                                f"configuration puts mise's ~/.local/bin/{name} ahead of it on PATH); "
                                + (f"if nothing else of yours needs it, remove it with: {removal}" if removal else
                                   "remove it with the package manager that installed it if nothing else needs it"))

    def system_copy_removal(self, name: str, copy: Path) -> str | None:
        """The command that removes the package owning copy: a Homebrew formula or cask by the path it resolves to
        (or by CASK_EXECUTABLES for a cask that installs outside the prefix), else pacman's owner of the file; None
        when unknown."""
        parts = Path(os.path.realpath(copy)).parts
        for directory, command in (("Cellar", "brew uninstall {}"), ("Caskroom", "brew uninstall --cask {}")):
            if directory in parts[:-2]:
                return command.format(parts[parts.index(directory) + 1])
        brew = shutil.which("brew")
        cask = CASK_EXECUTABLES.get(name)
        if brew and cask and (Path(brew).parent.parent / "Caskroom" / cask).is_dir():
            return f"brew uninstall --cask {cask}"
        pacman = shutil.which("pacman") if self.platform.key == "linux" else None
        if pacman is None:
            return None
        result = self.runner.run([pacman, "-Qqo", str(copy)], capture_output=True, check=False, probe=True)
        if isinstance(result, RunResult) or result.returncode != 0 or not result.stdout.split():
            return None
        return f"sudo pacman -Rs {result.stdout.split()[0]}"

    def uv_tools_install(self, names: list[str]) -> None:
        """uv tool install for each selected uv-tools.toml entry, at its pin, Python, cutoff and extra pins. Without
        --force: a ~/.local/bin executable uv does not manage stops the run (uv names it) instead of being replaced."""
        if not names:
            return
        uv = self.local_command("uv")
        if uv is None:
            if not self.runner.dry_run and MISE_UV in self.deferred_mise_keys:
                # uv comes from mise (mise_install runs first): with mise pending, so are these.
                self.runner.log(f"Not installing {', '.join(names)} now: uv is missing (pending above with mise)")
                self.deferred_uv_tools.extend(names)
                return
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
