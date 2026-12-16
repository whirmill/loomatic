"""The install run and its reports."""
from __future__ import annotations

import contextlib
import fcntl
import os
import shutil
import signal
import site
import sys
import time
from collections.abc import Callable, Iterable, Iterator
from pathlib import Path
from types import FrameType
from typing import Any

from bootstrap_backups import KEEP_RUNS, prune_backups
from harness_config import (HOOK_PYTHON, bootstrap_python, former_hook_python_plan, record_hook_python,
                            retire_former_hook_python)
from render_codex_config import render_codex_config
from runner import BootstrapError
import colab_llm
import loomatic_paths

from .core import CONFIGURATION_ONLY, CUSTOM_KINDS, EXPLICIT_INSTALL, dedupe, sync_order
from .profiles import missing_manual_steps
from .npm import RETIRED_NODE_COMMANDS, RETIRED_NODE_PATHS
from .overlay import MUX_BACKEND_LINUX, MUX_BACKEND_MEANING, configured_mux_backend

# One install per home at a time: post-merge syncs (local, and over SSH that can outlive their
# call) and manual installs would otherwise interleave their writes.
INSTALL_LOCK = f"{loomatic_paths.STATE}/{loomatic_paths.INSTALL_LOCK_NAME}"
LOCK_TIMEOUT_KNOB = "INSTALL_LOCK_TIMEOUT"
LOCK_TIMEOUT_ENV = loomatic_paths.knob_name(LOCK_TIMEOUT_KNOB)
DEFAULT_LOCK_TIMEOUT = 300.0
TERMINATING_SIGNALS = (signal.SIGTERM, signal.SIGHUP)
# Elixir left the defaults (docs/bootstrap.md, "Retired: delta, glow, Elixir, gh-dash, lnav and jless"). The
# ElixirLS release Loomatic unpacked itself is retired by fingerprint (installer/legacy/retired-paths.json); a package
# manager's or Mason's copy is never uninstalled: the first install after the change (its record still names these
# dependencies) prints how to.
RETIRED_ELIXIR = ("elixir", "lsp-elixir")
PACKAGE_REMOVAL = {"apt-get": "sudo apt-get remove {}", "dnf": "sudo dnf remove {}", "yay": "yay -Rs {}",
                   "pacman": "sudo pacman -Rs {}", "brew": "brew uninstall {}"}
# chafa (no consumer) and yaml-tools (yamllint and PyYAML in the user's Python; the standalone pinned yamllint
# replaces it) left the defaults (docs/bootstrap.md, "Retired: chafa and yaml-tools"), and are never uninstalled
# either: the same once-only notice names how to. Their distribution packages, per package manager.
RETIRED_PACKAGES = {
    "chafa": dict.fromkeys(PACKAGE_REMOVAL, "chafa"),
    "yaml-tools": {"apt-get": "yamllint python3-yaml", "dnf": "yamllint python3-pyyaml", "yay": "yamllint python-yaml",
                   "pacman": "yamllint python-yaml"},
}

# nvm retired for mise's Node (F7), and Pi and the Playwright CLI moved from npm install -g --prefix ~/.local to mise
# (#171): their former copies (npm.RETIRED_NODE_PATHS) are never deleted; report_retired_node names them once.
RETIRED_NODE = ("nvm", "pi-coding-agent", "playwright-cli")


def lock_timeout() -> float:
    """Seconds a second install waits for the lock (LOOMATIC_INSTALL_LOCK_TIMEOUT; default 300)."""
    found = loomatic_paths.knob(LOCK_TIMEOUT_KNOB)
    if found is None:
        return DEFAULT_LOCK_TIMEOUT
    variable, raw = found
    try:
        return max(0.0, float(raw))
    except ValueError:
        raise BootstrapError(f"{variable} must be a number of seconds, not {raw!r}") from None


@contextlib.contextmanager
def install_lock(home: Path, *, log: Callable[[str], None], timeout: float | None = None) -> Iterator[None]:
    """Hold the home's advisory install lock (flock on ~/.local/state/loomatic/install.lock).

    A second install waits up to *timeout* seconds, saying so, then fails. The holder unlinks
    the file before releasing it, and a waiter keeps only a lock on the inode still at the path,
    so no two runs ever hold it at once; the directories it had to create go too, leaving the
    home as the install left it.
    """
    path = home / INSTALL_LOCK
    wait = lock_timeout() if timeout is None else timeout
    deadline = time.monotonic() + wait
    created: list[Path] = []
    announced = False
    while True:
        for directory in reversed([path.parent, *path.parent.parents]):
            if directory.exists():
                continue
            try:
                directory.mkdir()
            except FileExistsError:
                continue
            created.append(directory)
        try:
            fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
        except FileNotFoundError:
            continue  # A releasing holder removed a directory it had created; recreate it.
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            os.close(fd)
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise BootstrapError(f"Another bootstrap install is running in {home} (lock {path}); "
                                     f"gave up after {wait:g}s. Retry when it has finished.") from None
            if not announced:
                log(f"Another bootstrap install is running in {home}; waiting up to {wait:g}s for {path}")
                announced = True
            time.sleep(min(0.2, remaining))
            continue
        except BaseException:
            os.close(fd)
            raise
        try:
            current = os.stat(path, follow_symlinks=False)
        except FileNotFoundError:
            current = None
        if current is not None and os.path.samestat(os.fstat(fd), current):
            break
        os.close(fd)  # Locked an inode its holder had just unlinked: take the one at the path.
    try:
        yield
    finally:
        try:
            path.unlink(missing_ok=True)  # Still held: a waiter on this inode retries on a new one.
        finally:
            os.close(fd)
        for directory in reversed(created):
            try:
                directory.rmdir()
            except OSError:
                break  # Not empty: this install (or another) keeps files there.


class InstallTerminated(SystemExit):
    """SIGTERM or SIGHUP during an install; exits with 128 + the signal after cleanup."""

    def __init__(self, signum: int) -> None:
        super().__init__(128 + signum)
        self.signum = signum


@contextlib.contextmanager
def signals_raise_termination() -> Iterator[None]:
    """Turn SIGTERM and SIGHUP into InstallTerminated, so every finally runs: a directory sync's staging and
    a download's partial file are removed and the install lock is released.

    Once one arrives, both are ignored until the install has unwound (a second signal must not
    interrupt the cleanup); the previous handlers come back afterwards. Outside the main thread
    signal handlers cannot be set, and the previous behaviour is kept.
    """
    def terminate(signum: int, frame: FrameType | None) -> None:
        for number in TERMINATING_SIGNALS:
            signal.signal(number, signal.SIG_IGN)
        raise InstallTerminated(signum)

    previous: dict[int, Any] = {}
    try:
        for number in TERMINATING_SIGNALS:
            previous[number] = signal.signal(number, terminate)
    except ValueError:
        pass  # Not the main thread.
    try:
        yield
    finally:
        for number, handler in previous.items():
            signal.signal(number, handler)


class InstallMixin:
    def kit_components(self, components: Iterable[str]) -> list[str]:
        """The kit components (colab-llm, vast-llm, azure-llm...) among COMPONENTS: the opt-in ones
        that write Pi's files under the shared configuration lock, possibly outside --home (PI_CODING_AGENT_DIR)."""
        return [name for name in components
                if (kind := CUSTOM_KINDS.get(self.components[name]["kind"])) is not None and kind.style == "kit"]

    def report_retired_elixir(self) -> None:
        """Name the commands that remove the Elixir copies Loomatic no longer manages, once: only while the install
        record still lists elixir or lsp-elixir (the record this run writes drops them). Runs nothing."""
        if not set(RETIRED_ELIXIR) & set(self.read_install_record().get("dependencies") or []):
            return
        commands: list[str] = []
        brew = shutil.which("brew")
        if brew:  # <prefix>/bin/brew: the formulae Homebrew has, from <prefix>/opt (no brew process)
            opt = Path(brew).parent.parent / "opt"
            if formulae := [name for name in ("elixir-ls", "elixir") if (opt / name).exists()]:
                commands.append(PACKAGE_REMOVAL["brew"].format(" ".join(formulae)))
                if (opt / "erlang").exists():
                    commands.append("brew uninstall erlang (Homebrew refuses while another formula needs it)")
        managers = [name for name in self.platform.available_installers() if name != "brew"]
        if managers:  # a system copy: on PATH outside the home (Loomatic's own ElixirLS link is retired)
            packages = [name for name in ("elixir-ls", "elixir")
                        if (found := shutil.which(name)) and not Path(found).is_relative_to(self.home)
                        and (name == "elixir" or managers[0] == "yay")]
            if packages:
                commands.append(PACKAGE_REMOVAL[managers[0]].format(" ".join(packages)))
        if (self.home / ".local/share/nvim/mason/packages/elixir-ls").is_dir():
            commands.append('nvim --headless "+MasonUninstall elixir-ls" +qa')
        for command in commands:
            self.runner.log(f"Loomatic no longer installs Elixir or ElixirLS and never uninstalls them; if nothing "
                            f"else of yours uses them, remove them with: {command}")

    def report_retired_packages(self) -> None:
        """Name how to remove chafa and yaml-tools' packages, once: only while the install record still lists them
        (the record this run writes drops them). Copies under the home (Loomatic's own) are not packages. Runs
        nothing; PyYAML may have other users, so the notice says to check first."""
        recorded = set(RETIRED_PACKAGES) & set(self.read_install_record().get("dependencies") or [])
        if not recorded:
            return  # no package-manager probe for a run that has nothing to say
        managers = self.platform.available_installers()
        commands: list[str] = []
        for name in sorted(recorded):
            command = "chafa" if name == "chafa" else "yamllint"
            system = [copy for copy in self.command_copies(command) if not Path(copy).is_relative_to(self.home)]
            if system and managers and (packages := RETIRED_PACKAGES[name].get(managers[0])):
                commands.append(PACKAGE_REMOVAL[managers[0]].format(packages))
            if name == "yaml-tools" and (Path(site.getusersitepackages()) / "yamllint").is_dir():
                # Its pip --user install; the standalone yamllint moved the ~/.local/bin/yamllint script it left.
                commands.append(f"{Path(sys.executable).name} -m pip uninstall --break-system-packages yamllint PyYAML "
                                "(keep PyYAML if your own scripts import yaml)")
        for command in commands:
            self.runner.log(f"Loomatic no longer installs chafa or yaml-tools and never uninstalls them; if nothing "
                            f"else of yours uses them, remove them with: {command}")

    def report_retired_node(self, *, skip_dependency_install: bool = False) -> None:
        """Name the former nvm and npm copies under the home that nothing of Loomatic's uses any more, once: on the
        first install after the change (the record still lists nvm, pi-coding-agent or playwright-cli; the record this
        run writes drops them) and on the install that moves ~/.local/bin/pi or playwright-cli off them (the shims'
        targets, the paths on disk: a configuration-only sync before it already dropped the record's names). While a
        command still runs on them the notice names the explicit install that moves it and no removal (that install
        names it); on a configuration-only sync otherwise it names the explicit install before the removal (mise's
        Node is not installed yet). Runs nothing; ~/.nvm may hold Node versions of the user's own, so the notice says
        to check first."""
        recorded = set(RETIRED_NODE) & set(self.read_install_record().get("dependencies") or [])
        if not recorded and not self.retired_node_moved:
            return
        found = [f"~/{relative}" for relative in RETIRED_NODE_PATHS if (self.home / relative).exists()]
        if not found:
            return
        users = self.retired_node_users()
        notice = ("Loomatic no longer uses nvm or npm's ~/.local prefix (Node, Pi and the Playwright CLI come from mise) "
                  "and never deletes them")
        removal = f"if nothing else of yours uses them, remove them with: rm -rf {' '.join(found)}"
        if users:
            # Removing them now would break these commands: the install that moves them names the removal.
            install = f"{EXPLICIT_INSTALL} --components {','.join(RETIRED_NODE_COMMANDS[name] for name in users)}"
            verb, moved = ("runs", "it") if len(users) == 1 else ("run", "them")
            self.runner.log(f"{notice}, but ~/.local/bin/{' and ~/.local/bin/'.join(users)} still {verb} on "
                            f"{', '.join(found)}: keep them until an explicit install moves {moved} onto mise's Node "
                            f"({install}); that install names how to remove them")
        elif skip_dependency_install:
            # No command of ours runs on them, but mise's Node (the npm language servers' too) is not installed yet.
            self.runner.log(f"{notice}; first install mise's Node with {EXPLICIT_INSTALL}, then {removal}")
        else:
            self.runner.log(f"{notice}; {removal}")

    def build_selection_items(self) -> list[dict[str, Any]]:
        items: list[dict[str, Any]] = []
        for name, config in self.components.items():
            meta: list[str] = []
            if config.get("managed_sections"):
                meta.append(f"Managed sections: {', '.join(config['managed_sections'])}")
            if config.get("backup_targets"):
                meta.append(f"Backup targets: {len(config['backup_targets'])}")
            items.append(
                {
                    "name": name,
                    "section": "component",
                    "group": config.get("group", "core"),
                    "display_name": name,
                    "description": config.get("description", ""),
                    "consequences": list(config.get("consequences", [])),
                    "targets": list(config.get("targets", [])),
                    "backup_targets": list(config.get("backup_targets", [])),
                    "status": "",
                    "strategy": config.get("kind", "sync"),
                    "meta": meta,
                    "managed_sections": list(config.get("managed_sections", [])),
                }
            )

        for name, config in self.dependencies.items():
            meta = []
            if config.get("requires"):
                meta.append(f"Depends on: {', '.join(config['requires'])}")
            if config.get("detect_commands"):
                meta.append(f"Detects via: {', '.join(config['detect_commands'])}")
            if config.get("detect_paths"):
                meta.append(f"Detects paths: {', '.join(config['detect_paths'])}")
            items.append(
                {
                    "name": name,
                    "section": "dependency",
                    "group": config.get("group", "core"),
                    "display_name": name,
                    "description": config.get("description", ""),
                    "consequences": list(config.get("consequences", [])),
                    "targets": [],
                    "backup_targets": [],
                    "status": "ready" if self.is_dependency_present(name, config) else "missing",
                    "strategy": self.describe_dependency_method(name, config),
                    "meta": meta,
                    "managed_sections": [],
                }
            )
        return items

    def report_manual_steps(self) -> None:
        """One line per manual prerequisite of the profile this home lacks (profiles.missing_manual_steps)."""
        if self.profile is None:
            return
        for step in missing_manual_steps(self.profile, self.home):
            self.runner.log(f"Manual step: {step.name} is not installed ({', '.join(step.commands)} in ~/.local/bin "
                            f"or on PATH); see {step.step}")

    def print_next_steps(self, selected_components: set[str]) -> None:
        steps: list[str] = []
        if "zsh" in selected_components:
            steps.append("Fill in ~/.config/zsh/secrets.zsh")
        if "git" in selected_components:
            steps.append("Fill in ~/.gitconfig.local")
        if "ssh" in selected_components:
            steps.append("Fill in ~/.ssh/config.local")
        if "colab-llm" in selected_components:
            steps.append("Colab files only: see docs/colab-llm.md for explicit CLI install, SSH key and login; no GPU was started")
        if "vast-llm" in selected_components:
            steps.append("vast-llm files only: see docs/vast-llm.md for the API key and `vast-llm init-key`; nothing was rented")
        if "azure-llm" in selected_components:
            steps.append("azure-llm files only: pin the subscription in ~/.config/azure-llm/config.toml, then `az login` and "
                         "`azure-llm init-key` (docs/azure-llm.md); nothing was rented")
        if "mux" in selected_components and not self.runner.dry_run and configured_mux_backend(self.home) is None:
            steps.append(f"Choose {MUX_BACKEND_MEANING}: mux backend set rex|herdr (or install --mux-backend; "
                         f"{MUX_BACKEND_LINUX}). There is no built-in one: until then, outside a session, lane start, "
                         "mux-job run, mux-service start and mux-layout stop with this hint")
        if "bash-login" in selected_components:
            steps.append("Log in again: ~/.bash_profile starts zsh for interactive login shells")
        elif "zsh" in selected_components:
            steps.append('If your login shell is not zsh yet, run: chsh -s "$(command -v zsh)"')
            steps.append("Open a new zsh session or run: exec zsh")

        if not steps:
            print("\nBootstrap completed.\n")
            return

        next_steps = "\n".join(f"  {index}. {step}" for index, step in enumerate(steps, start=1))
        print(f"\nBootstrap completed.\n\nNext steps:\n{next_steps}\n")

    def record_hook_python(self) -> None:
        """Point ~/HOOK_PYTHON at the interpreter this run chose (hooks_python_target: the pinned
        CPython, else the link's working target or the interpreter running this install, the default when no run
        chose one): every managed hook and launcher runs on it, never on the python3 first on PATH (3.9 on macOS). Then the link an earlier sync kept at its former path
        (~/FORMER_HOOK_PYTHON) goes when it pointed at the same interpreter (retire_former_hook_python; anything
        else there is only named). The doctor preflight (hook_python_problem) refused a conflict before anything
        was written."""
        target = getattr(self, "_hooks_python", None) or bootstrap_python()
        link = self.home / HOOK_PYTHON
        targets = {target, *([os.readlink(link)] if link.is_symlink() else [])}
        if self.runner.dry_run:
            self.runner.log(f"[dry-run] Would record the hooks' Python: ~/{HOOK_PYTHON} -> {target}")
            remove, note = former_hook_python_plan(self.home, targets)
            if note:
                self.runner.log(f"[dry-run] Would remove {note}" if remove else f"WARNING: {note}")
            return
        if record_hook_python(self.home, target):
            self.runner.log(f"Recorded the hooks' Python: ~/{HOOK_PYTHON} -> {target}")
        note = retire_former_hook_python(self.home, targets)
        if note:
            self.runner.log(note if note.startswith("Removed ") else f"WARNING: {note}")

    def apply_install(
        self,
        *,
        components: list[str],
        dependencies: list[str],
        skip_dependency_install: bool,
        deps_only: bool,
    ) -> None:
        """Run one install. A real run holds the home's install lock throughout, and SIGTERM/SIGHUP stop it
        with 128 + the signal once its cleanups have run; a dry run takes no lock. A real run that fails or stops
        once it began writing the configuration says how to recover (recovery_note): nothing is rolled back."""
        if self.runner.dry_run:
            self._locked_apply_install(components=components, dependencies=dependencies,
                                       skip_dependency_install=skip_dependency_install, deps_only=deps_only)
            return
        self._configuration_started = False
        try:
            with signals_raise_termination(), install_lock(self.home, log=self.runner.log):
                self._locked_apply_install(components=components, dependencies=dependencies,
                                           skip_dependency_install=skip_dependency_install, deps_only=deps_only)
        except InstallTerminated as stop:
            self.runner.log(f"Install stopped by {signal.Signals(stop.signum).name}")
            self.recovery_note()
            raise
        except Exception:
            self.recovery_note()
            raise

    def recovery_note(self) -> None:
        """The one line a real install that failed or stopped after it began writing the configuration logs: what
        it synced stays (no rollback, #171), the pre-run copies are in this run's backup directory when it made one,
        and a rerun finishes the sync."""
        if not getattr(self, "_configuration_started", False):
            return
        backups = f"; the replaced files are backed up in {self.backup_dir}" if self.backup_dir.is_dir() else ""
        self.runner.log(f"The install did not finish: the files it already synced were not rolled back{backups}; "
                        "fix the error and rerun installer/sync.py install")

    def _locked_apply_install(
        self,
        *,
        components: list[str],
        dependencies: list[str],
        skip_dependency_install: bool,
        deps_only: bool,
    ) -> None:
        if not deps_only:
            # A harness brings its toolbelt: the components the selection implies (`implies`) join it.
            implied = self.implied_components(components)
            added = [name for name in implied if name not in components]
            # Configuration only, an implied component (dependencies-kind: validate_manifest) the home does not have
            # installs nothing and stays unrecorded (effective_components); one it has is kept.
            kept = self.effective_components(added, skip_dependency_install)
            if kept and not skip_dependency_install:
                self.runner.log(f"Implied components: also installing {', '.join(kept)}")
            elif kept:
                self.runner.log(f"Implied components: also keeping {', '.join(kept)} (the home has them)")
            if missing := [name for name in added if name not in kept]:
                self.runner.log(f"{CONFIGURATION_ONLY} implied components not installed: {', '.join(missing)}; an "
                                f"explicit install adds them: {EXPLICIT_INSTALL}")
            components = implied
        # Every kit takes the lock colab-llm pi-sync takes: Pi's agent directory may be shared beyond this home.
        locking = bool(self.kit_components(components)) and not deps_only and not self.runner.dry_run
        try:
            lock = colab_llm.configuration_lock([self.home, colab_llm.agent_dir(self.home)]) if locking else contextlib.nullcontext()
            with lock:
                installed = self._apply_install(components=components, dependencies=dependencies,
                                                skip_dependency_install=skip_dependency_install, deps_only=deps_only)
        except ValueError as error:
            raise BootstrapError(str(error)) from error
        self.report_retired_elixir()
        self.report_retired_packages()
        self.report_retired_node(skip_dependency_install=skip_dependency_install)
        # A dependency left for an interactive run (pending_sudo) is not recorded as installed, nor is a component
        # whose package step is pending and that the home did not have (withheld_components). A dependencies-kind
        # component is nothing but its dependencies: a configuration-only run records only one the home already has
        # (effective_components).
        recorded = [] if deps_only else [name for name in self.effective_components(components, skip_dependency_install)
                                         if name not in self.withheld_components]
        self.write_install_record(components=recorded,
                                  dependencies=[name for name in installed if name not in self.pending_sudo])
        # Only a successful run prunes: a failed one keeps every backup it may need.
        prune_backups(self.home, keep=KEEP_RUNS, current=self.backup_dir, dry_run=self.runner.dry_run,
                      log=self.runner.log)
        self.report_manual_steps()
        self.report_pending_sudo()  # last, so it is the line a post-merge summary shows
        self.report_pending_packages()

    def _apply_install(
        self,
        *,
        components: list[str],
        dependencies: list[str],
        skip_dependency_install: bool,
        deps_only: bool,
    ) -> list[str]:
        """Install, then sync; the dependencies installed (none when skipped)."""
        # Files-only syncs never touch running services such as the Codex app-server daemon.
        self.skip_dependency_install = skip_dependency_install
        selected_components = set() if deps_only else set(components)
        # The components this run brings to the home, which enable their optional skills (optional_skills).
        self._run_components = set(self.effective_components(selected_components, skip_dependency_install))
        selected_dependencies = set() if skip_dependency_install else set(dependencies)
        if not skip_dependency_install:
            required = self.component_dependencies(selected_components)
            dependencies = dedupe([*dependencies, *required])
            selected_dependencies.update(required)
        # A selected dependency may install its prerequisites even when they
        # were not explicitly selected. Preflight only that reachable set.
        pending = list(selected_dependencies)
        while pending:
            name = pending.pop()
            config = self.dependencies.get(name, {})
            requirements = config.get("requires", [])
            if not isinstance(requirements, list):
                continue
            for requirement in requirements:
                if not isinstance(requirement, str):
                    continue
                if requirement not in selected_dependencies:
                    selected_dependencies.add(requirement)
                    pending.append(requirement)
        # A renamed kit moves its former directories first (colab_llm.migrate), so that the preflight and the sync
        # see them under the new names; a refusal stops the run before anything is installed or written.
        for name in self.kit_components(selected_components):
            migrate = getattr(CUSTOM_KINDS[self.components[name]["kind"]].module, "migrate", None)
            if migrate is not None:
                migrate(self.home, dry_run=self.runner.dry_run, log=self.runner.log)
        report = self.doctor(
            components=selected_components,
            dependencies=selected_dependencies,
            probe_installers=bool(selected_dependencies),
        )
        if report["issues"]:
            raise BootstrapError("Bootstrap preflight failed: " + "; ".join(report["issues"]))
        if not deps_only and "codex" in selected_components:
            render_codex_config(self.repo_root, self.home, preserve_unmanaged=True, dry_run=True)
        if not skip_dependency_install:
            for dependency in dependencies:
                self.install_dependency(dependency)
            # The package lists after the manifest's dependencies (uv among them), before any configuration is written.
            self.install_package_lists(selected_components)
            self._run_components -= set(self.withheld_components)  # it brings none of its optional skills yet
        elif not deps_only and self.profile is not None and not self.profile.package_steps:
            self.runner.log(f"Profile {self.profile.name}: no package step runs (no dependency install, package list, "
                            "fetch or root command); a missing manual prerequisite is named with its step")
        elif not deps_only:
            self.runner.log(f"{CONFIGURATION_ONLY} dependency installation skipped; an explicit install runs it: "
                            f"{EXPLICIT_INSTALL}")
            self.report_skipped_package_lists(selected_components)

        installed = [] if skip_dependency_install else list(dependencies)
        if deps_only:
            return installed

        # The pinned CPython (python_pin.py), installed with uv when missing and verified, before any configuration
        # is written: uv's install is an external effect like a dependency's, and a download never runs with the
        # configuration half-written. Any failure there only warns. A configuration-only run installs nothing: it
        # uses a verified one already there, else keeps the link.
        self._hooks_python = self.hooks_python_target()
        self._configuration_started = True  # from here a failure leaves part of the configuration synced
        # Before any component writes a hook, shim or launcher that runs on this link, so no window, failure or kill
        # leaves new commands pointing at a missing link. Atomic: a staged link renamed over it.
        try:
            self.record_hook_python()
        except (OSError, ValueError) as error:
            raise BootstrapError(f"Bootstrap could not record the hooks' Python: {error}") from error
        # The user's overlay before the components: they render from its files (the contracts from its profile,
        # the Codex config from its config.local.toml), and the templates are seeded only where it wrote none.
        self.apply_overlay()
        for component in sync_order(components, last=self.kit_components(components)):
            self.sync_component(component)

        if "pi" in selected_components and not skip_dependency_install:
            self.install_pi_extensions()
        elif "pi" in selected_components:
            self.report_skipped_local_pi_dependencies()

        if "zsh" in selected_components:
            # Antigen is a manual prerequisite: every run checks it and names its command when it is missing.
            self.check_antigen()
            self.clear_zsh_runtime_artifacts()
        self.ensure_local_templates(selected_components)
        self.print_next_steps(selected_components)
        return installed
