"""Machine-local files: templates and zsh runtime artifacts."""
from __future__ import annotations

import os
import shutil
import stat
from pathlib import Path

# The zsh completion directories under the home that compinit audits: antigen's tree (its bundles go on fpath)
# and the fpath entries the managed zsh files add there (zsh/.config/zsh/env.zsh: prepend_fpath).
ZSH_AUDITED_TREES = (".antigen", ".docker/completions")
GROUP_OTHER_WRITE = stat.S_IWGRP | stat.S_IWOTH


class LocalMixin:
    def seed_gitconfig_local_from_existing(self) -> None:
        gitconfig = self.home / ".gitconfig"
        gitconfig_local = self.home / ".gitconfig.local"
        if gitconfig.exists() and not gitconfig.is_symlink() and not gitconfig_local.exists():
            self.runner.log(f"Seeding {gitconfig_local} from existing {gitconfig}")
            if self.runner.dry_run:
                return
            self.ensure_directory(gitconfig_local.parent)
            shutil.copy2(gitconfig, gitconfig_local)

    def install_antigen(self) -> None:
        self.install_dependency("antigen")
        self.harden_zsh_completion_directories()

    def zsh_audited_directories(self) -> list[Path]:
        """The real directories compinit audits in the managed trees under the home; never through a symlink.

        Each tree that exists as a real directory inside the home contributes itself, every directory beneath it
        (symlinks are not followed) and its parent (compaudit checks each fpath entry's parent too); the home itself
        is never included.
        """
        home = self.home.resolve()
        found: list[Path] = []
        for relative in ZSH_AUDITED_TREES:
            root = self.home / relative
            if root.is_symlink() or not root.is_dir():
                continue
            resolved = root.resolve()
            if not resolved.is_relative_to(home) or resolved == home:
                continue
            parent = resolved.parent
            if parent != home and parent not in found:
                found.append(parent)
            for current, dirnames, _filenames in os.walk(resolved, followlinks=False):
                current_path = Path(current)
                if current_path not in found:
                    found.append(current_path)
                dirnames[:] = [name for name in dirnames if not (current_path / name).is_symlink()]
        return found

    def harden_zsh_completion_directories(self) -> None:
        """Remove group and other write from the zsh trees compinit audits, so it never asks about insecure
        directories (antigen clones its bundles with the umask, group-writable under umask 002)."""
        writable: list[tuple[Path, int]] = []
        for directory in self.zsh_audited_directories():
            info = os.lstat(directory)
            if stat.S_ISDIR(info.st_mode) and info.st_mode & GROUP_OTHER_WRITE:
                writable.append((directory, stat.S_IMODE(info.st_mode)))
        if not writable:
            return
        verb = "Would remove" if self.runner.dry_run else "Removing"
        self.runner.log(f"{verb} group/other write from {len(writable)} zsh completion directories so compinit trusts them")
        if self.runner.dry_run:
            return
        for directory, mode in writable:
            os.chmod(directory, mode & ~GROUP_OTHER_WRITE)

    def ensure_local_templates(self, selected_components: set[str]) -> None:
        templates = [
            (
                "zsh",
                self.repo_root / "zsh/.config/zsh/secrets.zsh.example",
                self.home / ".config/zsh/secrets.zsh",
                0o600,
            ),
            (
                "git",
                self.repo_root / "git/.gitconfig.local.example",
                self.home / ".gitconfig.local",
                0o644,
            ),
            (
                "ssh",
                self.repo_root / "ssh/.ssh/config.local.example",
                self.home / ".ssh/config.local",
                0o600,
            ),
        ]
        for component, source, target, mode in templates:
            if component not in selected_components:
                continue
            if target.exists():
                continue
            self.runner.log(f"Creating local template {target}")
            if self.runner.dry_run:
                continue
            self.ensure_directory(target.parent)
            shutil.copy2(source, target)
            target.chmod(mode)

    def clear_zsh_runtime_artifacts(self) -> None:
        stale_paths = [
            self.home / ".zshenv.zwc",
            self.home / ".zprofile.zwc",
            self.home / ".zshrc.zwc",
        ]
        stale_paths.extend(sorted(self.home.glob(".zcompdump*")))
        removed = False
        for path in stale_paths:
            if not path.exists():
                continue
            removed = True
            self.runner.log(f"Removing stale zsh runtime artifact {path}")
            if not self.runner.dry_run:
                path.unlink()
        if not removed:
            self.runner.log("No stale zsh runtime artifacts found")
