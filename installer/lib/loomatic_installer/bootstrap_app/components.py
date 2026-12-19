"""Component sync, custom kinds, Herdr plugins and Rex agent setup."""
from __future__ import annotations

import os
import pwd
import shutil
from pathlib import Path
from typing import Any

from runner import PROBE_TIMED_OUT, BootstrapError
from bootstrap_manifest import GO_SYNC_ROOT, go_links
from bootstrap_sync import atomic_write_bytes
from pi_config import (
    ASK_USER_CONFIG, ASK_USER_SOURCE, merge_ask_user_question as merge_pi_ask_user,
    load_settings as load_pi_settings, merge_api_keys as merge_pi_api_keys, merge_models as merge_pi_models,
    merge_settings as merge_pi_settings, merge_web_access as merge_pi_web_access, source_roots as
    pi_source_roots,
)
from harness.registry import CODEX, PI
from render_contracts import PROFILE, home_profile
import herdr_agents
import rex_agents
import skill_selection

from .core import CUSTOM_KINDS, CustomKind, HERDR_PLUGINS, expand_user_path


class ComponentsMixin:
    def retire_unselected_skills(self, component: str) -> None:
        """Retire the harness's exact managed copy of an optional shared skill whose component is not installed
        (skills/selection.toml); an edited copy stays and is reported. Codex retires its own the same way (its receipt)."""
        exact, modified = skill_selection.unselected_copies(self.repo_root, self.home, component, self.optional_skills())
        for path in modified:
            self.runner.log(f"Preserving modified optional skill {path}; its component is not installed")
        for path in exact:
            self.runner.log(f"Retiring optional skill {path} (its component is not installed) into bootstrap backup")
            self.backup_path(path)

    def link_herdr_plugins(self) -> None:
        """Register the synced Herdr plugins; only Herdr's running server can, and setup never starts one."""
        for relative in HERDR_PLUGINS:
            root = self.home / relative
            link = ["herdr", "plugin", "link", str(root)]
            later = " ".join(link)
            # HOME may point at a temporary home (checks do that); only the account's own
            # home belongs to the live Herdr server, so compare with the password database.
            if self.home.resolve() != Path(pwd.getpwuid(os.getuid()).pw_dir).resolve() or not shutil.which("herdr"):
                self.runner.log(f"Link the Herdr plugin from that home's Herdr: {later}")
                continue
            # Bounded like a probe (no stdin, LOOMATIC_PROBE_TIMEOUT): a server that does not answer cannot hang
            # the sync. Relinking is idempotent and reloads a changed manifest.
            result = self.runner.run(link, check=False, capture_output=True, probe=True)
            if result.returncode != 0:
                self.runner.log(f"Herdr server not reachable; link the plugin later: {later}")

    def setup_herdr_agents(self) -> None:
        """Install Herdr's integration for each harness set up in the home that lacks a current one, with
        `herdr integration install` (herdr_agents.py). Never fatal: no Herdr is a skip, a Herdr error a warning."""
        switched_off = herdr_agents.disabled(os.environ)
        if switched_off:
            self.runner.log(f"Herdr agent setup skipped: {switched_off}")
            return
        herdr = herdr_agents.cli(os.environ)
        if herdr is None:
            self.runner.log("Herdr agent setup skipped: herdr is not on PATH")
            return
        env = herdr_agents.environment(self.home, os.environ)
        try:
            # Read-only and offline: a dry run asks too. Bounded like a probe (no stdin, LOOMATIC_PROBE_TIMEOUT).
            status = self.runner.run(herdr_agents.command(herdr, "status"), check=False, capture_output=True,
                                     dry_run=False, probe=True, env=env)
        except OSError as error:
            self.runner.log(f"Warning: herdr integration status could not start ({error.strerror or error}); "
                            "check it by hand: herdr integration status")
            return
        if status.returncode != 0:
            self.runner.log(f"Warning: herdr integration status failed (exit {status.returncode}); check it by hand: "
                            "herdr integration status")
            return
        targets = herdr_agents.wanted(self.home, status.stdout or "")
        if not targets:
            self.runner.log("Herdr agent setup: nothing to do (each harness here has Herdr's current integration)")
            return
        rerun = "; ".join(f"herdr integration install {target}" for target in targets)
        try:
            herdr_agents.check_targets(self.home, targets)
        except ValueError as error:
            self.runner.log(f"Warning: herdr integration install not run: {error}; then run it by hand: {rerun}")
            return
        if self.runner.dry_run:
            self.runner.log(f"Herdr agent setup (dry run): would install {', '.join(targets)}")
            return
        installed, failed = [], []
        for target in targets:
            try:
                result = self.runner.run(herdr_agents.command(herdr, "install", target), check=False,
                                         capture_output=True, probe=True, env=env)
            except OSError:
                failed.append(target)
                continue
            (installed if result.returncode == 0 else failed).append(target)
        if installed:
            self.runner.log(f"Herdr agent setup: installed {', '.join(installed)}"
                            + ("; Codex asks once to review the new hook, and approving it is yours"
                               if "codex" in installed else ""))
        if failed:
            self.runner.log(f"Warning: herdr integration install failed for {', '.join(failed)}; run it by hand: "
                            + "; ".join(f"herdr integration install {target}" for target in failed))

    def setup_rex_agents(self) -> None:
        """Install Rex's skill and SessionStart hooks for Claude Code, Codex and Pi with `rex skill setup`
        (rex_agents.py). Never fatal: no Rex is a skip with its reason, a Rex error a warning."""
        switched_off = rex_agents.disabled(os.environ)
        if switched_off:
            self.runner.log(f"Rex agent setup skipped: {switched_off}")
            return
        rex = rex_agents.cli(self.home, os.environ)
        if rex is None:
            self.runner.log(f"Rex agent setup skipped: no Rex CLI at {self.home / rex_agents.SHIM} or $REX_BIN_DIR/rex")
            return
        rerun = "rex skill setup --agent claude --agent codex --agent pi --session-naming=false"
        try:
            rex_agents.check_targets(self.home)
        except ValueError as error:
            self.runner.log(f"Warning: rex skill setup not run: {error}; then run it by hand: {rerun}")
            return
        try:
            # A dry run asks Rex what it would change, which writes nothing; bounded like a probe (no stdin).
            result = self.runner.run(rex_agents.command(rex, dry_run=self.runner.dry_run), check=False,
                                     capture_output=True, dry_run=False, probe=True,
                                     env=rex_agents.environment(self.home, os.environ))
        except OSError as error:
            self.runner.log(f"Warning: rex skill setup could not start ({error.strerror or error}); "
                            f"run it by hand: {rerun}")
            return
        detail = (result.stderr or "").strip().splitlines()[:1]
        reason = f": {detail[0]}" if detail else ""
        if result.returncode == rex_agents.MISSING:
            self.runner.log(f"Rex agent setup skipped: Rex is not installed{reason}")
            return
        if result.returncode == PROBE_TIMED_OUT:
            self.runner.log(f"Warning: rex skill setup timed out; run it by hand: {rerun}")
            return
        if result.returncode != 0:
            self.runner.log(f"Warning: rex skill setup failed (exit {result.returncode}){reason}; "
                            f"run it by hand: {rerun}")
            return
        try:
            self.runner.log(rex_agents.summary(result.stdout or ""))
        except ValueError as error:
            self.runner.log(f"Warning: {error}; check with rex skill status")

    def sync_component(self, name: str) -> None:
        self.sync_component_files(name)
        config = self.components[name]
        if name in self.stopped_components:  # nothing but Go commands, which could not be built (go_ready)
            return
        if config["kind"] != "dependencies":  # that kind writes its marker itself, only with its dependencies
            self.write_installed_marker(name, config)

    def write_installed_marker(self, name: str, config: dict) -> None:
        """Write the opt-in marker (a state file under ~/.local/state/loomatic/ that only this bootstrap writes)
        once the component is installed: the configuration-only sync keeps the component where it exists. Never a file the
        tool itself creates (some write a default config on first launch), so a tool installed elsewhere is no
        opt-in."""
        marker = config.get("installed_marker")
        if not marker or self.runner.dry_run:
            return
        if name in self.withheld_components:
            self.runner.log(f"{name}: not marked installed, its package step is pending (see the PENDING line)")
            return
        target = expand_user_path(marker, self.home)
        # Its text is for a reader: the selection and skill selection read only its existence, and a repeat
        # install rewrites one whose text differs.
        content = f"{name} installed by loomatic bootstrap\n".encode()
        try:
            if not target.is_symlink() and target.read_bytes() == content:
                return  # a repeat install leaves the home untouched
        except OSError:
            pass
        target.parent.mkdir(parents=True, exist_ok=True)
        atomic_write_bytes(target, content, mode=0o644)

    def sync_component_files(self, name: str) -> None:
        config = self.components[name]
        if name in skill_selection.TARGETS:
            self.retire_unselected_skills(name)
        if name == "git":
            self.seed_gitconfig_local_from_existing()
        if config["kind"] == "dependencies" and self.skip_dependency_install and not self.has_component(name):
            # Configuration only, a dependencies component the home does not have installs nothing, its Go commands
            # included (effective_components): no readiness to decide.
            self.runner.log(f"{name} syncs no files; its packages are skipped on a configuration-only run")
            return
        # A component that is nothing but its Go commands (go_only: discord) syncs nothing without the pinned Go to
        # build them. Any other component with go sync roots syncs its other files as usual and skips only its Go
        # commands, each keeping its former file (install_go_binary checks go_ready).
        if self.go_only(name) and not self.go_ready(name):
            return
        if config["kind"] == "sync":
            # antidote rebuilds its static bundle only when the plugin list is newer; refresh_antidote_static moves
            # it aside when this sync changes the list.
            plugins_changed = name == "zsh" and not self.files_match(self.repo_root / "dotfiles/zsh/.zsh_plugins.txt",
                                                                     self.home / ".zsh_plugins.txt")
            for sync_root in self.sync_roots_for_platform(config):
                source = self.repo_root / sync_root["source"]
                target = Path(sync_root["target"].replace("~", str(self.home)))
                if sync_root["type"] == "file":
                    self.sync_file(source, target, backup=bool(sync_root.get("backup")))
                elif sync_root["type"] == GO_SYNC_ROOT:
                    self.sync_go_root(name, sync_root["source"], target,
                                      [self.home_path(link) for link in go_links(sync_root)])
                elif sync_root.get("runs_go") and os.path.lexists(target) and not self.go_ready(name):
                    # Its files run the component's Go commands (Herdr's plugins, #310): while they cannot be built,
                    # the directory the home has stays as it is (its former files keep working), as a former command
                    # does; the first run that builds them replaces it.
                    self.runner.log(f"{target} stays as it is: its files run {self.go_commands(name)}, not built")
                else:
                    self.sync_directory(
                        source,
                        target,
                        delete=bool(sync_root.get("delete")),
                        exclude=list(sync_root.get("exclude", [])),
                    )
            if name == "zsh":
                self.refresh_antidote_static(plugins_changed)
            if name == "herdr":
                self.link_herdr_plugins()
                self.setup_herdr_agents()
            if name == "rex":
                self.setup_rex_agents()
            return
        if config["kind"] == "dependencies":
            # Its only files are its Go commands, built on every sync (code arrives with every merge).
            self.sync_go_roots(name, config)
            if self.skip_dependency_install:
                files = "builds only its Go commands" if self.go_sync_roots(config) else "syncs no files"
                self.runner.log(f"{name} {files}; its packages are skipped on a configuration-only run")
                return
            # Its marker is written once its packages are (skipped above without them).
            self.write_installed_marker(name, config)
            return
        if config["kind"] in CUSTOM_KINDS:
            custom = CUSTOM_KINDS[config["kind"]]
            if custom.style == "kit":
                # A GPU kit's Go commands first: its plan renders the Pi models with the gpu-provider they install.
                self.sync_go_roots(name, config)
                self.sync_custom_component(custom, name)
                return
            self.sync_custom_component(custom, name)
            # Then the Go commands it declares (go sync roots): its own files are synced before them.
            self.sync_go_roots(name, config)
            return
        raise BootstrapError(f"Unsupported component kind for {name}: {config['kind']}")

    def sync_custom_component(self, custom: CustomKind, name: str = "") -> None:
        if custom.style == "codex":
            self.sync_codex_component()
        elif custom.style == "pi":
            self.sync_pi_component()
        elif custom.style == "managed":
            options: dict[str, Any] = {"optional": self.optional_skills()} if custom.skills else {}
            if custom.former_engram_hook:
                options["keep_former_hook"] = self.keep_former_engram_hook()
            for item in custom.module.plan(self.repo_root, self.home, **options):
                self.runner.log(f"Syncing managed {custom.label} file {item.path}")
                if not self.runner.dry_run:
                    if item.path.exists():
                        # A copy: the live file stays until atomic_write_bytes replaces it in one rename.
                        self.backup_before_replace(item.path)
                    atomic_write_bytes(item.path, item.content, mode=item.mode)
            if notes := getattr(custom.module, "billing_notes", None):
                for note in notes(self.repo_root, self.home):  # an overridden billing default (billing_config)
                    self.runner.log(note)
        else:
            kit = custom.module
            provider = self.home / ".local/bin/gpu-provider"
            if self.runner.dry_run:
                # Nothing is built on a dry run: the plan leaves the Pi models out and says what the sync renders.
                models = None
                self.runner.log(f"Would render the {kit.spec(name)['provider']} provider's Pi models with {provider} "
                                f"pi-models and merge them into {kit.agent_dir(self.home) / 'models.json'}")
            else:
                models = kit.gpu_models(provider, self.repo_root, self.home)
            writes = kit.plan(self.repo_root, self.home, name, models)
            for item in writes:
                self.runner.log(f"{'Syncing' if item.content is not None else 'Removing'} {kit.label(name)} file {item.path}")
            if not self.runner.dry_run:
                kit.apply(writes, name)

    def custom_component_problems(self, custom: CustomKind, name: str = "") -> list[str]:
        """What doctor reports for a custom component: missing sources or the error its plan raises."""
        if custom.style == "codex":
            required = [
                self.repo_root / "skills",
                self.repo_root / CODEX.contract,
                self.repo_root / "skills/selection.toml",
                self.repo_root / "dotfiles/codex/.codex/config.local.example.toml",
                self.repo_root / "dotfiles/codex/.codex/rules/default.rules",
            ]
            missing = [str(source) for source in required if not source.exists()]
            try:  # the profile its root contract is rendered with
                self.check_contract_profile()
            except (ValueError, OSError) as error:
                missing.append(str(error))
            return missing
        if custom.style == "pi":
            try:
                self.check_pi_component()
            except (ValueError, OSError, KeyError, BootstrapError) as error:
                return [str(error)]
            return []
        options = {"optional": self.optional_skills()} if custom.skills else {}
        try:
            if getattr(custom.module, "CONTRACT", None):
                # The profile its root contract is rendered with: a preflight plan does not render it, and nothing
                # rolls back what the install wrote before a bad profile stops it.
                self.check_contract_profile()
            if custom.style == "kit":
                custom.module.plan(self.repo_root, self.home, name)
            elif custom.preflight:
                custom.module.plan(self.repo_root, self.home, preflight=True, **options)
            else:
                custom.module.plan(self.repo_root, self.home, **options)
        except (ValueError, OSError) as error:
            return [str(error)]
        return []

    def check_contract_profile(self) -> None:
        """The profile the root contracts render with: the overlay's when it brings one (checked when loaded, and
        written before the contracts render), else the home's."""
        written = {item.target for item in self.overlay.files} if self.overlay is not None else set()
        if self.home / PROFILE in written:
            return
        home_profile(self.home)

    def check_pi_component(self) -> None:
        self.check_contract_profile()  # the profile its root contract is rendered with
        roots = pi_source_roots(self.repo_root, self.home, self.optional_skills())
        for source, target, _ in roots:
            if not source.exists():
                raise ValueError(f"Missing Pi source: {source}")
            self.validate_pi_target(target)
        settings = self.home / PI.settings
        self.validate_pi_target(settings)
        merge_pi_settings(load_pi_settings(settings), load_pi_settings(self.repo_root / PI.settings_source))
        models = self.home / ".pi/agent/models.json"
        self.validate_pi_target(models)
        merge_pi_models(load_pi_settings(models), load_pi_settings(self.repo_root / "dotfiles/pi/.pi/agent/models.json"))
        web_access = self.home / ".pi/agent/web-search.json"
        self.validate_pi_target(web_access)
        merge_pi_web_access(load_pi_settings(web_access), load_pi_settings(self.repo_root / "dotfiles/pi/.pi/agent/web-search.json"))
        ask_user = self.home / ASK_USER_CONFIG
        self.validate_pi_target(ask_user)
        merge_pi_ask_user(load_pi_settings(ask_user), load_pi_settings(self.repo_root / ASK_USER_SOURCE))
        if self.pi_api_keys():
            merge_pi_api_keys(load_pi_settings(self.pi_auth_target()), self.pi_api_keys())
