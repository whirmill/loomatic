"""Component sync, custom kinds, Herdr plugins and Rex agent setup."""
from __future__ import annotations

import os
import pwd
import shutil
from pathlib import Path

from bootstrap_journal import PROBE_TIMED_OUT, BootstrapError
from bootstrap_sync import atomic_write_bytes
from pi_config import (
    ASK_USER_CONFIG, ASK_USER_SOURCE, merge_ask_user_question as merge_pi_ask_user,
    load_settings as load_pi_settings, merge_api_keys as merge_pi_api_keys, merge_models as merge_pi_models,
    merge_settings as merge_pi_settings, merge_web_access as merge_pi_web_access, source_roots as
    pi_source_roots,
)
import colab_llm
from render_contracts import PROFILE, home_profile
import retired_paths
import herdr_agents
import rex_agents
import skill_selection

from .core import CUSTOM_KINDS, CustomKind, HERDR_PLUGINS, expand_user_path


class ComponentsMixin:
    def retire_fingerprinted_paths(self, component: str) -> None:
        # Only an exact formerly managed copy is retired; edited ones stay.
        exact, modified = retired_paths.split(self.repo_root, self.home, component)
        for path in modified:
            self.runner.log(f"Preserving modified retired path {path}; review and remove it manually")
        for path in exact:
            self.runner.log(f"Retiring fingerprint-matched path {path} into bootstrap backup")
            self.backup_path(path)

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
        if config["kind"] != "dependencies":  # that kind writes its marker itself, only with its dependencies
            self.write_installed_marker(name, config)

    def write_installed_marker(self, name: str, config: dict) -> None:
        """Write the opt-in marker (a state file under ~/.local/state/loomatic/ that only this bootstrap writes)
        once the component is installed: --changed-since picks the component where it exists. Never a file the
        tool itself creates (some write a default config on first launch), so a tool installed elsewhere is no
        opt-in."""
        marker = config.get("installed_marker")
        if not marker or self.runner.dry_run:
            return
        target = expand_user_path(marker, self.home)
        # Its text is for a reader: --changed-since and skill selection read only its existence, and a repeat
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
        self.retire_fingerprinted_paths(name)
        if name in skill_selection.TARGETS:
            self.retire_unselected_skills(name)
        if name == "git":
            self.seed_gitconfig_local_from_existing()
        if config["kind"] == "sync":
            zshrc = self.home / ".zshrc"
            # Antigen does not rebuild its bundle cache when ~/.zshrc changes; refresh_antigen_cache moves it aside.
            zshrc_changed = name == "zsh" and not self.files_match(self.repo_root / "dotfiles/zsh/.zshrc", zshrc)
            for sync_root in self.sync_roots_for_platform(config):
                source = self.repo_root / sync_root["source"]
                target = Path(sync_root["target"].replace("~", str(self.home)))
                if sync_root["type"] == "file":
                    self.sync_file(source, target, backup=bool(sync_root.get("backup")))
                else:
                    self.sync_directory(
                        source,
                        target,
                        delete=bool(sync_root.get("delete")),
                        exclude=list(sync_root.get("exclude", [])),
                    )
            if name == "zsh":
                self.refresh_antigen_cache(zshrc_changed)
            if name == "herdr":
                self.link_herdr_plugins()
                self.setup_herdr_agents()
            if name == "rex":
                self.setup_rex_agents()
            return
        if config["kind"] == "dependencies":
            if self.skip_dependency_install:
                self.runner.log(f"{name} syncs no files; its dependencies are skipped with dependency installation")
                return
            # It syncs no files: its marker is written once its dependencies are (skipped above without them).
            self.write_installed_marker(name, config)
            return
        if config["kind"] in CUSTOM_KINDS:
            self.sync_custom_component(CUSTOM_KINDS[config["kind"]])
            return
        raise BootstrapError(f"Unsupported component kind for {name}: {config['kind']}")

    def sync_custom_component(self, custom: CustomKind) -> None:
        if custom.style == "codex":
            self.sync_codex_component()
        elif custom.style == "pi":
            self.sync_pi_component()
        elif custom.style == "managed":
            options = {"optional": self.optional_skills()} if custom.skills else {}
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
            writes = kit.plan(self.repo_root, self.home)
            for item in writes:
                self.runner.log(f"{'Syncing' if item.content is not None else 'Removing'} {custom.label} file {item.path}")
            if not self.runner.dry_run:
                def note_write(item: colab_llm.Write) -> None:
                    if self._configuration_journal is None:
                        return
                    if item.content is None:
                        self._configuration_journal.note_delete(item.path)
                    else:
                        self._configuration_journal.note_write(item.path, item.content, item.mode)
                kit.apply(writes, on_write=note_write)

    def custom_component_problems(self, custom: CustomKind) -> list[str]:
        """What doctor reports for a custom component: missing sources or the error its plan raises."""
        if custom.style == "codex":
            required = [
                self.repo_root / "skills",
                self.repo_root / "dotfiles/codex/.codex/AGENTS.md",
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
            if custom.preflight:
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
        settings = self.home / ".pi/agent/settings.json"
        self.validate_pi_target(settings)
        merge_pi_settings(load_pi_settings(settings), load_pi_settings(self.repo_root / "dotfiles/pi/.pi/agent/settings.json"))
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

    def custom_component_paths(self, custom: CustomKind) -> list[Path]:
        """The home paths a custom component may write, for the rollback journal."""
        if custom.style == "codex":
            codex = self.home / ".codex"
            return [
                codex / relative
                for relative in (
                    "AGENTS.md", "config.local.toml", "config.local.example.toml", "skills",
                    "skill-catalog", "config.toml", "rules/default.rules",
                    "app-server-daemon/settings.json",
                )
            ]
        if custom.style == "pi":
            # A shared skill's whole directory, as before its files were synced one by one: a rollback also removes
            # the directories a failed run created.
            skills = self.home / ".pi/agent/skills"
            pi_paths = list(dict.fromkeys(
                skills / target.relative_to(skills).parts[0] if target.is_relative_to(skills) else target
                for _, target, _ in pi_source_roots(self.repo_root, self.home)))
            pi_paths.extend(skill_selection.optional_targets(self.repo_root, self.home, "pi"))
            pi_paths.extend(self.home / ".pi/agent" / name for name in ("settings.json", "models.json", "web-search.json"))
            pi_paths.append(self.home / ASK_USER_CONFIG)
            if self.pi_api_keys():
                pi_paths.append(self.pi_auth_target())
            # Materialization replaces ancestor links, not just managed files.
            # Journal the shallowest link itself, never its source descendants:
            # rollback must restore the link without writing into the checkout.
            links = {ancestor for target in pi_paths for ancestor in (target, *target.parents)
                     if ancestor.is_relative_to(self.home / ".pi") and ancestor.is_symlink()
                     and self.path_resolves_within_repo(ancestor)}
            links = {link for link in links if not any(parent in links for parent in link.parents)}
            return [*links, *(target for target in pi_paths if not any(target.is_relative_to(link) for link in links))]
        if custom.home_paths:
            return list(custom.module.paths(self.home))
        return list(custom.module.paths(self.repo_root, self.home))
