"""The Codex component: runtime skills, config and the app-server daemon."""
from __future__ import annotations

import errno
import json
import os
import pwd
import shutil
import tempfile
from pathlib import Path
from typing import Any

from runner import BootstrapError
from bootstrap_sync import atomic_write_bytes
import skill_selection
from loomatic_paths import RECEIPT_NAME
from render_contracts import installed_contract
from render_codex_config import billing_notes as codex_billing_notes, render_codex_config

from .core import path_relative_to_home, unique_backup_destination

# The receipt of the retired skill catalog (~/.codex/skill-catalog), retired before the project was renamed from
# dotfiles, so it only ever had this name: read only to remove what it lists (retire_codex_skill_catalog).
CATALOG_RECEIPT_NAME = ".dotfiles-managed.json"
# The Codex CLI's installer/mise.toml key (the codex component's package list): its version is the Codex pin.
CODEX_MISE_KEY = "aqua:openai/codex"


def valid_receipt_name(value: object) -> bool:
    """A single non-empty direct-child name: never the base, a parent, a nested or an absolute path."""
    return (
        isinstance(value, str)
        and value not in ("", ".", "..", RECEIPT_NAME, CATALOG_RECEIPT_NAME)
        and not any(separator in value for separator in ("/", "\\", "\0"))
    )


def managed_receipt_names(payload: object) -> set[str]:
    """The names a managed-skill receipt claims; malformed shapes and entries are ignored, never repaired."""
    if not isinstance(payload, dict):
        return set()
    names = payload.get("managed_skill_dirs", [])
    if not isinstance(names, list):
        return set()
    return {name for name in names if valid_receipt_name(name)}


class CodexMixin:
    def _read_managed_codex_receipt(self, state_path: Path) -> set[str] | None:
        if not state_path.is_file():
            return None
        try:
            payload = json.loads(state_path.read_text())
        except (ValueError, RecursionError, OSError):  # ValueError covers JSONDecodeError, UnicodeError and the int digit limit
            return None
        if not isinstance(payload, dict) or not isinstance(payload.get("managed_skill_dirs", []), list):
            return None
        return managed_receipt_names(payload)

    def load_managed_codex_skills(self, state_path: Path) -> set[str]:
        names = self._read_managed_codex_receipt(state_path)
        return set() if names is None else names

    def write_json_file(self, path: Path, payload: dict[str, Any]) -> None:
        if self.runner.dry_run:
            return
        atomic_write_bytes(path, (json.dumps(payload, indent=2, sort_keys=True) + "\n").encode())

    def sync_codex_skills(self) -> None:
        self._sync_managed_skill_dirs(
            self.home / ".codex/skills",
            self._codex_sources.selected_skill_dirs(self.optional_skills()),
        )

    def retire_codex_skill_catalog(self) -> None:
        """Remove what the retired skill catalog's receipt claims in ~/.codex/skill-catalog, then the receipt.

        The catalog (promotable, bundle and fetched skills) is no longer installed. Only the valid direct-child
        names its receipt (CATALOG_RECEIPT_NAME) lists are removed, as a stale catalog entry was before; the
        directory goes only once empty, so anything else in it stays. Without a receipt nothing is touched.
        Copies a bundle or individual activation put into ~/.codex/skills were never in a receipt and stay.
        """
        catalog = self.home / ".codex/skill-catalog"
        receipt = catalog / CATALOG_RECEIPT_NAME
        if catalog.is_symlink() or not catalog.is_dir() or receipt.is_symlink() or not receipt.is_file():
            return
        names = self._read_managed_codex_receipt(receipt)
        if names is None:
            return
        for name in sorted(names):
            entry = catalog / name
            if not entry.exists() and not entry.is_symlink():
                continue
            self.runner.log(f"Removing retired Codex skill catalog entry {entry}")
            if self.runner.dry_run:
                continue
            if entry.is_dir() and not entry.is_symlink():
                shutil.rmtree(entry)
            else:
                entry.unlink()
        self.runner.log(f"Removing the retired Codex skill catalog receipt {receipt}")
        if self.runner.dry_run:
            return
        receipt.unlink()
        try:
            catalog.rmdir()
        except OSError as error:
            if error.errno in (errno.ENOTEMPTY, errno.EEXIST):
                self.runner.log(f"Keeping {catalog}: it holds entries the retired catalog did not manage")
            else:
                self.runner.log(f"Keeping {catalog}: {error}")
        else:
            self.runner.log(f"Removed the retired Codex skill catalog {catalog}")

    def _sync_managed_skill_dirs(self, target_base: Path, skill_sources: list[Path]) -> None:
        """Mirror skill_sources into target_base and record them in its .loomatic-managed.json receipt.

        Stale entries the previous receipt claims are removed; a symlink that does not resolve to its
        source is kept. With no sources the receipt is left as it was.
        """
        self.ensure_directory(target_base)

        state_path = target_base / RECEIPT_NAME
        desired_names = {source_dir.name for source_dir in skill_sources}
        previous_names = self.load_managed_codex_skills(state_path)

        selection = skill_selection.load(self.repo_root)
        optional = set(selection.optional)
        kept: set[str] = set()
        for stale_name in sorted(previous_names - desired_names):
            stale_path = target_base / stale_name
            if not stale_path.exists() and not stale_path.is_symlink():
                continue
            source = self.repo_root / "skills" / stale_name
            if stale_name in optional and source.is_dir():
                # An optional skill whose component is not installed, as the other harnesses retire it: an exact
                # copy of its source goes to the bootstrap backup, an edited one stays (and stays in the receipt).
                if skill_selection.exact_copy(self.home, stale_path,
                                              skill_selection.assembled(self.repo_root, stale_name)):
                    self.runner.log(f"Retiring optional skill {stale_path} (its component is not installed) "
                                    "into bootstrap backup")
                    self.backup_path(stale_path)
                else:
                    self.runner.log(f"Preserving modified optional skill {stale_path}; its component is not installed")
                    kept.add(stale_name)
                continue
            self.runner.log(f"Removing stale managed Codex skill {stale_path}")
            if self.runner.dry_run:
                continue
            if stale_path.is_dir() and not stale_path.is_symlink():
                shutil.rmtree(stale_path)
            else:
                stale_path.unlink()

        if not skill_sources:
            return

        with tempfile.TemporaryDirectory(prefix="loomatic-codex-skills-") as staging:
            for source_dir in skill_sources:
                self._mirror_skill_dir(target_base, source_dir, selection, Path(staging))

        self.write_json_file(state_path, {"managed_skill_dirs": sorted(desired_names | kept)})

    def _mirror_skill_dir(self, target_base: Path, source_dir: Path, selection: skill_selection.Selection,
                          staging: Path) -> None:
        """Mirror one selected skill (delete=True) from its assembled tree: its directory as it is, or, when the
        selection maps files from external sources into it (the skill assembly), a staged copy of the directory
        with those files added (skill_selection.assembled), so the mirror never deletes them."""
        target_dir = target_base / source_dir.name
        if target_dir.is_symlink():
            try:
                target_resolved = target_dir.resolve(strict=True)
            except OSError:
                self.runner.log(f"Keeping broken skill symlink {target_dir}")
                return
            if target_resolved != source_dir.resolve():
                self.runner.log(f"Keeping unmanaged skill symlink {target_dir}")
                return
            self.runner.log(f"Expanding repo-backed skill symlink {target_dir}")
            if not self.runner.dry_run:
                target_dir.unlink()

        tree = source_dir
        if selection.sources.get(source_dir.name):
            tree = staging / source_dir.name
            for relative, origin in skill_selection.assembled(self.repo_root, source_dir.name).items():
                (tree / relative).parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(origin, tree / relative, follow_symlinks=False)
        self.ensure_directory(target_dir)
        self.sync_directory(tree, target_dir, delete=True, exclude=[])

    def sync_codex_component(self) -> None:
        source_root = self.repo_root / "dotfiles/codex/.codex"
        target_root = self.home / ".codex"
        self.ensure_directory(target_root)
        # The root contract, rendered with this home's profile (installer/sync.py render-contracts).
        self.sync_rendered(installed_contract(self.repo_root, self.home, "codex"), target_root / "AGENTS.md",
                           source=source_root / "AGENTS.md", backup=False)
        self.sync_file(
            source_root / "config.local.example.toml",
            target_root / "config.local.example.toml",
            backup=False,
        )
        self.sync_codex_skills()
        self.retire_codex_skill_catalog()
        message = render_codex_config(
            self.repo_root,
            self.home,
            preserve_unmanaged=True,
            dry_run=self.runner.dry_run,
        )
        self.runner.log(message)
        for note in codex_billing_notes(self.repo_root, self.home):
            self.runner.log(note)
        self.seed_codex_default_rules()
        self.disable_codex_daemon_updater()
        self.pin_codex_daemon()

    def disable_codex_daemon_updater(self) -> None:
        """Own one leaf of the app-server daemon settings: updater.autoUpdateEnabled = false.

        The daemon's detached updater otherwise reinstalls the latest standalone
        package hourly (codex-rs/app-server-daemon/README.md); other keys stay.
        """
        target = self.home / ".codex/app-server-daemon/settings.json"
        if target.is_symlink():
            raise BootstrapError(f"Refusing to write symlinked {target}")
        current: dict[str, Any] = {}
        if target.exists():
            try:
                current = json.loads(target.read_text())
            except (UnicodeError, json.JSONDecodeError):
                raise BootstrapError(f"Invalid Codex daemon settings JSON; contents suppressed: {target}") from None
            if not isinstance(current, dict) or not isinstance(current.get("updater", {}), dict):
                raise BootstrapError(f"Codex daemon settings must be an object with an updater object: {target}")
        if current.get("updater", {}).get("autoUpdateEnabled") is False:
            return
        value = {**current, "updater": {**current.get("updater", {}), "autoUpdateEnabled": False}}
        self.runner.log(f"Disabling the Codex app-server daemon auto-updater in {target}")
        if self.runner.dry_run:
            return
        target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)  # Codex keeps it private
        content = (json.dumps(value, indent=2) + "\n").encode()
        atomic_write_bytes(target, content, mode=0o600)

    def codex_daemon_state(self) -> dict[str, Any] | None:
        """The app-server daemon's selected package, or None when no daemon was ever set up.

        Mirrors codex-rs/app-server-daemon/src/managed_install.rs package_root: the
        dedicated package when it has a selection, else whichever root the daemon's
        pid/log artifacts name (settings.json alone is not a daemon).
        """
        codex = self.home / ".codex"
        dedicated, state = codex / "packages/app-server-daemon", codex / "app-server-daemon"

        def present(path: Path) -> bool:
            return path.exists() or path.is_symlink()

        if present(dedicated / "current") or any(present(state / name) for name in (
                "daemon.pid", "daemon.stderr.log", "daemon-updater.pid", "daemon-updater.stderr.log")):
            root = dedicated
        elif any(present(state / name) for name in (
                "app-server.pid", "app-server.stderr.log", "app-server-updater.pid", "app-server-updater.stderr.log")):
            root = codex / "packages/standalone"  # a legacy daemon serving the standalone CLI package
        else:
            return None
        version = None
        try:
            manifest = json.loads((root / "current/codex-package.json").read_text())
            if isinstance(manifest, dict) and manifest.get("version"):
                version = str(manifest["version"])
        except (OSError, UnicodeError, json.JSONDecodeError):
            pass
        # The installer's latest-channel marker; an explicit (pinned) selection clears it.
        follows_latest = present(root / "auto-update-version")
        pinned = self.codex_pin()
        return {
            "package": str(root),
            "release": os.path.realpath(root / "current") if present(root / "current") else None,
            "version": version,
            "follows_latest": follows_latest,
            "exact": version == pinned and not follows_latest and root == dedicated,
        }

    def codex_pin(self) -> str:
        """The Codex CLI pin: its installer/mise.toml version."""
        return str(self.package_lists().mise[CODEX_MISE_KEY]["version"])

    def pinned_codex_package(self) -> Path | None:
        """A complete codex-package at the pin: the one ~/.local/bin/codex (else PATH's codex) runs from, the mise
        install an explicit install links there."""
        pinned = self.codex_pin()
        resolved = self.resolved_dependency_command("codex")
        candidates = [Path(os.path.realpath(resolved)).parent.parent] if resolved else []
        for candidate in candidates:
            try:
                manifest = json.loads((candidate / "codex-package.json").read_text())
            except (OSError, UnicodeError, json.JSONDecodeError):
                continue
            if isinstance(manifest, dict) and str(manifest.get("version")) == pinned and (candidate / "bin/codex").is_file():
                return candidate
        return None

    def pin_codex_daemon(self) -> None:
        """Select the pinned Codex package for the app-server daemon, which serves its own copy.

        Uses the official `codex app-server daemon update --from-cli --yes` ("Copy and pin
        this CLI package", codex-rs/cli/src/main.rs): it copies the invoking package into
        packages/app-server-daemon, clears the latest-channel marker, stops the updater and
        restarts app-server only if it was running, with the saved remote-control setting.
        Never starts a daemon that does not exist, and only for the account's real home.
        """
        state = self.codex_daemon_state()
        if state is None or state["exact"]:
            return
        pinned = self.codex_pin()
        selected = f"{state['version'] or 'an unreadable version'}{' on the latest channel' if state['follows_latest'] else ''}"
        update = ["app-server", "daemon", "update", "--from-cli", "--yes"]
        if self.runner.dry_run:
            self.runner.log(f"Would pin the Codex app-server daemon package ({selected}) to {pinned} with codex {' '.join(update)}")
            return
        if self.skip_dependency_install:
            self.runner.log(f"The Codex app-server daemon package is {selected}, not pinned {pinned}; "
                            "a run that installs dependencies pins it (files-only syncs leave the daemon alone)")
            return
        if self.home.resolve() != Path(pwd.getpwuid(os.getuid()).pw_dir).resolve():
            self.runner.log(f"The Codex app-server daemon package in {self.home} is {selected}, not pinned {pinned}; "
                            f"only the real home's daemon is changed. There, with Codex {pinned} in ~/.local/bin: "
                            f"~/.local/bin/codex {' '.join(update)}")
            return
        source = self.pinned_codex_package()
        if source is None:
            self.runner.log(f"WARNING: no complete Codex {pinned} package to pin the app-server daemon from "
                            f"(it is {selected}); install the codex component's CLI (an explicit install, installer/mise.toml), "
                            "then rerun")
            return
        dedicated = self.home / ".codex/packages/app-server-daemon"
        backup = None
        if dedicated.is_dir() and not dedicated.is_symlink():
            # Upstream prunes older releases after a new selection: keep a copy of all of them.
            backup = unique_backup_destination(self.backup_dir / path_relative_to_home(dedicated, self.home))
            self.ensure_directory(backup.parent)
            self.runner.log(f"Backing up {dedicated} to {backup}")
            shutil.copytree(dedicated, backup, symlinks=True)
        self.runner.log(f"Pinning the Codex app-server daemon package ({selected}) to {pinned} from {source}; "
                        "a running daemon restarts (queued work may be interrupted), a stopped one stays stopped")
        result = self.runner.run(["env", f"CODEX_HOME={self.home / '.codex'}", str(source / "bin/codex"), *update],
                                 check=False, capture_output=True)
        after = self.codex_daemon_state()
        if result.returncode == 0 and after and after["exact"]:
            self.runner.log(f"Codex app-server daemon package pinned: {after['version']} at {after['release']}")
            return
        detail = (result.stderr or result.stdout or "").strip().splitlines()[-3:]
        restore = (f" To restore the previous package: codex app-server daemon stop; move {dedicated} aside; "
                   f"cp -a {backup} {dedicated}; codex app-server daemon start." if backup else "")
        self.runner.log(f"WARNING: pinning the Codex app-server daemon package failed (exit {result.returncode}; "
                        f"now {after['version'] if after else 'absent'}): {' / '.join(detail) or 'no output'}.{restore}")

    def seed_codex_default_rules(self) -> None:
        source = self.repo_root / "dotfiles/codex/.codex/rules/default.rules"
        target = self.home / ".codex/rules/default.rules"
        self.ensure_directory(target.parent)
        if target.is_symlink():
            self.runner.log(f"Replacing symlinked {target} with a machine-local copy")
            if not self.runner.dry_run:
                target.unlink()
                shutil.copy2(source, target)
                target.chmod(0o644)
            return
        if target.exists():
            return
        self.runner.log(f"Seeding {target} from template")
        if self.runner.dry_run:
            return
        shutil.copy2(source, target)
        target.chmod(0o644)
