"""The install transaction and its reports."""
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
from bootstrap_journal import ConfigurationJournal
from harness_config import (FORMER_HOOK_PYTHON, HOOK_PYTHON, bootstrap_python, former_hook_python_plan,
                            record_hook_python, retire_former_hook_python)
from render_codex_config import render_codex_config
from runner import BootstrapError
import colab_llm
import loomatic_paths
import retired_paths
import skill_selection

from .core import CONFIGURATION_ONLY, CUSTOM_KINDS, EXPLICIT_INSTALL, dedupe, sync_order
from .local import ANTIGEN_CACHE
from .overlay import MUX_BACKEND_LINUX, MUX_BACKEND_MEANING, configured_mux_backend

# One install per home at a time: post-merge syncs (local, and over SSH that can outlive their
# call) and manual installs would otherwise interleave journals and undo each other's writes.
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


@contextlib.contextmanager
def termination_deferred() -> Iterator[None]:
    """Hold SIGTERM and SIGHUP until the block ends, so a rollback or commit is never cut short."""
    previous = signal.pthread_sigmask(signal.SIG_BLOCK, TERMINATING_SIGNALS)
    try:
        yield
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, previous)


class InstallTerminated(SystemExit):
    """SIGTERM or SIGHUP during an install; exits with 128 + the signal after rollback and cleanup."""

    def __init__(self, signum: int) -> None:
        super().__init__(128 + signum)
        self.signum = signum


@contextlib.contextmanager
def signals_raise_termination() -> Iterator[None]:
    """Turn SIGTERM and SIGHUP into InstallTerminated, so the journal rollback and every finally run.

    Once one arrives, both are ignored until the install has unwound (a second signal must not
    interrupt the rollback); the previous handlers come back afterwards. Outside the main thread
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

    def configuration_rollback_paths(self, components: list[str]) -> list[Path]:
        """Return exactly the home paths this run may restore on failure."""
        def created_by_writing(path: Path) -> Path:
            """The topmost directory writing path creates, or path itself when its parent exists."""
            missing = [parent for parent in reversed(path.parents)
                       if parent.is_relative_to(self.home) and parent != self.home and not os.path.lexists(parent)]
            return missing[0] if missing else path

        # The run's backup directory, or the backup root a first backup creates: a rollback leaves no empty
        # ~/.local/state/loomatic/backups behind.
        paths: list[Path] = [created_by_writing(self.backup_dir)]
        # The hooks' interpreter link (HOOK_PYTHON), recorded before the components that run on it
        # (record_hook_python), or its topmost missing ancestor: a rollback also removes the directories recording
        # it created. The directory of the former link, which record_hook_python may remove, is restored too.
        paths.append(created_by_writing(self.home / HOOK_PYTHON))
        former = (self.home / FORMER_HOOK_PYTHON).parent
        if former.is_dir() and not former.is_symlink():
            paths.append(former)
        for name in components:
            config = self.components[name]
            paths.extend(retired_paths.paths(self.repo_root, self.home, name))
            if name in skill_selection.TARGETS and name != "pi":
                # An optional shared skill this run may install or retire, whatever the home had before
                # (Pi journals its optional skill targets inside custom_component_paths so ancestor repo
                # symlinks are filtered before rollback snapshots).
                paths.extend(skill_selection.optional_targets(self.repo_root, self.home, name))
            if config["kind"] == "sync":
                paths.extend(
                    Path(root["target"].replace("~", str(self.home)))
                    for root in self.sync_roots_for_platform(config)
                )
            elif config["kind"] in CUSTOM_KINDS:
                paths.extend(self.custom_component_paths(CUSTOM_KINDS[config["kind"]]))
            if config.get("installed_marker") and config["kind"] != "dependencies":
                # The opt-in marker its sync writes goes with its files: a failed run leaves the home not opted in.
                paths.append(Path(config["installed_marker"].replace("~", str(self.home), 1)))
        # These are created or seeded by the configuration phase, rather than
        # dependency installation.  Include them only when their component is
        # selected, and never journal ~/.local/bin or package-manager paths.
        selected = set(components)
        if "zsh" in selected:
            paths.extend((self.home / ".config/zsh/secrets.zsh", self.home / ".zshenv.zwc",
                          self.home / ".zprofile.zwc", self.home / ".zshrc.zwc",
                          *(self.home / relative for relative in ANTIGEN_CACHE)))
            paths.extend(self.home.glob(".zcompdump*"))
        if "git" in selected:
            paths.append(self.home / ".gitconfig.local")
        # The overlay's targets, or the topmost directory writing one creates (a new ~/.ssh goes on rollback too).
        paths.extend(created_by_writing(target) for target in self.overlay_target_paths())
        # Once each, in order: the backup root and the link can share their topmost missing ancestor.
        return list(dict.fromkeys(paths))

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
        if "zsh" in selected_components:
            steps.append('If your login shell is not zsh yet, run: chsh -s "$(command -v zsh)"')
            steps.append("Open a new zsh session or run: exec zsh")

        if not steps:
            print("\nBootstrap completed.\n")
            return

        next_steps = "\n".join(f"  {index}. {step}" for index, step in enumerate(steps, start=1))
        print(f"\nBootstrap completed.\n\nNext steps:\n{next_steps}\n")

    def record_hook_python(self) -> None:
        """Point ~/HOOK_PYTHON at the interpreter this run chose before its journal (hooks_python_target: the pinned
        CPython, else the link's working target or the interpreter running this install, the default when no run
        chose one): every managed hook and launcher runs on it, never on the python3 first on PATH (3.9 on macOS). Then the link an earlier sync kept at its former path
        (~/FORMER_HOOK_PYTHON) goes when it pointed at the same interpreter (retire_former_hook_python; anything
        else there is only named). Journaled with the configuration (configuration_rollback_paths); the doctor
        preflight (hook_python_problem) refused a conflict before anything was written."""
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
        only_dependencies: Iterable[str] | None = None,
        advance_record: bool = False,
    ) -> None:
        """Run one install transaction. A real run holds the home's install lock throughout, and
        SIGTERM/SIGHUP roll its configuration back before it exits with 128 + the signal; a dry run
        takes no lock."""
        if self.runner.dry_run:
            ConfigurationJournal.recover_orphans(self.home, log=self.runner.log, dry_run=True)
            self._locked_apply_install(components=components, dependencies=dependencies,
                                       skip_dependency_install=skip_dependency_install, deps_only=deps_only,
                                       only_dependencies=only_dependencies, advance_record=advance_record)
            return
        try:
            with signals_raise_termination(), install_lock(self.home, log=self.runner.log):
                # A run killed past its rollback (SIGKILL, a power loss) left its journal: restore the home from it
                # first, so this run starts from the home as it was, not half-synced.
                with termination_deferred():
                    ConfigurationJournal.recover_orphans(self.home, log=self.runner.log)
                self._locked_apply_install(components=components, dependencies=dependencies,
                                           skip_dependency_install=skip_dependency_install, deps_only=deps_only,
                                           only_dependencies=only_dependencies, advance_record=advance_record)
        except InstallTerminated as stop:
            self.runner.log(f"Install stopped by {signal.Signals(stop.signum).name}; its configuration was rolled back")
            raise

    def _locked_apply_install(
        self,
        *,
        components: list[str],
        dependencies: list[str],
        skip_dependency_install: bool,
        deps_only: bool,
        only_dependencies: Iterable[str] | None,
        advance_record: bool,
    ) -> None:
        # Every kit takes the lock colab-llm pi-sync takes: Pi's agent directory may be shared beyond this home.
        locking = bool(self.kit_components(components)) and not deps_only and not self.runner.dry_run
        only = None if only_dependencies is None else set(only_dependencies)
        try:
            lock = colab_llm.configuration_lock([self.home, colab_llm.agent_dir(self.home)]) if locking else contextlib.nullcontext()
            with lock:
                installed = self._apply_install(components=components, dependencies=dependencies,
                                                skip_dependency_install=skip_dependency_install, deps_only=deps_only,
                                                only_dependencies=only)
        except ValueError as error:
            raise BootstrapError(str(error)) from error
        self.report_retired_elixir()
        self.report_retired_packages()
        # A dependency left for an interactive run (pending_sudo) is not recorded as installed, and the commit stays
        # where it was. A dependencies-kind component is nothing but its dependencies: a configuration-only run
        # records only one the home already has (effective_components).
        self.write_install_record(components=[] if deps_only else self.effective_components(components,
                                                                                            skip_dependency_install),
                                  dependencies=[name for name in installed if name not in self.pending_sudo],
                                  advance=advance_record and not deps_only and not skip_dependency_install
                                  and not self.pending_sudo)
        # Only a successful run prunes: a failed one keeps every backup it may need.
        prune_backups(self.home, keep=KEEP_RUNS, current=self.backup_dir, dry_run=self.runner.dry_run,
                      log=self.runner.log)
        self.report_pending_sudo()  # last, so it is the line a post-merge summary shows

    def _apply_install(
        self,
        *,
        components: list[str],
        dependencies: list[str],
        skip_dependency_install: bool,
        deps_only: bool,
        only_dependencies: set[str] | None = None,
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
        if only_dependencies is not None:
            # --changed-since: only the dependencies whose manifest table changed are installed.
            dependencies = [name for name in dependencies if name in only_dependencies]
            selected_dependencies &= set(only_dependencies)
        if "zsh" in selected_components and not skip_dependency_install:
            selected_dependencies.add("antigen")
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
        # A renamed kit moves its former directories first (colab_llm.migrate), so that the preflight, the journal
        # and the sync see them under the new names; a refusal stops the run before anything is installed or written.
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
        elif not deps_only:
            self.runner.log(f"{CONFIGURATION_ONLY} dependency installation skipped; an explicit install runs it: "
                            f"{EXPLICIT_INSTALL}")

        installed = [] if skip_dependency_install else list(dependencies)
        if deps_only:
            return installed

        # The pinned CPython (python_pin.py), installed with uv when missing and verified, before the journal: uv's
        # install is an external effect like a dependency's (a rollback restores the link, not that directory), and
        # a download never runs with the configuration half-written. Any failure there only warns. A
        # configuration-only run installs nothing: it uses a verified one already there, else keeps the link.
        self._hooks_python = self.hooks_python_target()
        journal: ConfigurationJournal | None = None
        if not self.runner.dry_run:
            # Only the opt-in kit components may journal their explicit Pi files outside --home when
            # PI_CODING_AGENT_DIR points to another directory: the same set that takes the configuration lock.
            allowed = [path for name in self.kit_components(selected_components)
                       for path in CUSTOM_KINDS[self.components[name]["kind"]].module.paths(self.repo_root, self.home)]
            journal = ConfigurationJournal(self.home, self.configuration_rollback_paths(components), allowed_paths=allowed, conditional_paths=allowed)
        self._configuration_journal = journal
        try:
            if journal is not None:
                # Inside the try: a signal during begin() still removes the partial journal.
                journal.begin()
            # Before any component writes a hook, shim or launcher that runs on this link,
            # so no window, failure or kill leaves new commands pointing at a missing link. Atomic (a staged link
            # renamed over it) and journaled: a failed run restores the link as it was with the files using it.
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
                # Antigen is an external installer effect and intentionally
                # cannot be rolled back by the configuration journal (a configuration-only run only reports it).
                self.install_antigen()
                self.clear_zsh_runtime_artifacts()
            self.ensure_local_templates(selected_components)
        except BaseException:
            if journal is not None:
                try:
                    with termination_deferred():
                        journal.rollback()
                except OSError as rollback_error:
                    raise BootstrapError(f"Bootstrap configuration failed and rollback failed: {rollback_error}") from rollback_error
            raise
        else:
            if journal is not None:
                with termination_deferred():
                    journal.commit()
        finally:
            self._configuration_journal = None
        self.print_next_steps(selected_components)
        return installed
