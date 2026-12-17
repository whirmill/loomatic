"""Machine-local files: templates and zsh runtime artifacts."""
from __future__ import annotations

import os
import shutil
import stat
from pathlib import Path


# The zsh completion directories under the home that compinit audits, with every directory beneath them: antidote
# itself (its functions directory goes on fpath) and the home it clones its bundles into (they go on fpath), per
# platform as antidote defaults it (antidote home), and the fpath entries the managed zsh files add there
# (dotfiles/zsh/.config/zsh/env.zsh: prepend_fpath), whose parent compaudit checks too.
ZSH_AUDITED_TREES = (".antidote",)
ANTIDOTE_HOME = {"darwin": "Library/Caches/antidote"}
ANTIDOTE_HOME_DEFAULT = ".cache/antidote"
ZSH_FPATH_ENTRIES = (".docker/completions",)
GROUP_OTHER_WRITE = stat.S_IWGRP | stat.S_IWOTH
# antidote's static bundle of ~/.zsh_plugins.txt (and its compiled copy), which `antidote load` rebuilds only when the
# list is newer: the sync copies the list with its checkout's mtime, so a changed list moves it aside.
ANTIDOTE_STATIC = (".zsh_plugins.zsh", ".zsh_plugins.zsh.zwc")
# antidote is a manual prerequisite (docs/bootstrap.md, antidote): v2.4.0 checked out at its commit into ~/.antidote,
# which git verifies by the commit's hash (antidote publishes no release files and has no mise backend). The installer
# never fetches it: it reads the checkout's detached HEAD.
ANTIDOTE = ".antidote"
ANTIDOTE_URL = "https://github.com/mattmc3/antidote.git"
ANTIDOTE_VERSION = "v2.4.0"
ANTIDOTE_COMMIT = "db7fc72fe4def06248893584f43857c0858a7a3e"
_HEAD_MAX_BYTES = 256


def antidote_command() -> str:
    """The documented command that checks antidote out at its pinned commit into ~/.antidote (docs/bootstrap.md,
    antidote); it installs and moves an existing checkout alike."""
    return (f"git init -q ~/{ANTIDOTE} && git -C ~/{ANTIDOTE} fetch -q --depth 1 {ANTIDOTE_URL} {ANTIDOTE_COMMIT} && "
            f"git -C ~/{ANTIDOTE} -c advice.detachedHead=false checkout -q --detach {ANTIDOTE_COMMIT}")


def antidote_state(root: Path) -> str | None:
    """None when root is antidote at its pinned commit (its antidote.zsh a regular file, its .git/HEAD detached at
    ANTIDOTE_COMMIT), else what is wrong. HEAD is read up to a small bound without blocking: a FIFO is refused, never
    waited on."""
    if not (root / "antidote.zsh").is_file():
        return "is missing"
    try:
        fd = os.open(root / ".git/HEAD", os.O_RDONLY | os.O_NONBLOCK | getattr(os, "O_NOCTTY", 0))
    except OSError:
        return "is not a git checkout"
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            return "is not a git checkout"
        head = os.read(fd, _HEAD_MAX_BYTES + 1)
    except OSError:
        return "is not a git checkout"
    finally:
        os.close(fd)
    if head.strip() != ANTIDOTE_COMMIT.encode():
        return f"is not checked out at {ANTIDOTE_VERSION} ({ANTIDOTE_COMMIT})"
    return None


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

    def check_antidote(self) -> None:
        """antidote for the managed zsh files, then the completion directories hardened. antidote is a manual
        prerequisite: every install (explicit or configuration-only) checks ~/.antidote is antidote at its pinned
        commit and otherwise names the documented command; it never fetches antidote itself."""
        problem = antidote_state(self.home / ANTIDOTE)
        if problem is not None:
            self.runner.log(f"Manual step: antidote (~/{ANTIDOTE}) {problem}, so the managed zsh loads no plugins; "
                            f"install it (docs/bootstrap.md, antidote): {antidote_command()}")
        self.harden_zsh_completion_directories()

    def zsh_audited_directories(self) -> list[Path]:
        """The real directories compinit audits in the managed trees under the home; never through a symlink.

        Each tree that exists as a real directory inside the home contributes itself and every directory beneath it
        (symlinks are not followed); an fpath entry's tree its parent too (compaudit checks each fpath entry's
        parent); the home itself is never included.
        """
        home = self.home.resolve()
        antidote_home = ANTIDOTE_HOME.get(self.platform.key, ANTIDOTE_HOME_DEFAULT)
        trees = [(relative, False) for relative in (*ZSH_AUDITED_TREES, antidote_home)]
        trees += [(relative, True) for relative in ZSH_FPATH_ENTRIES]
        found: list[Path] = []
        for relative, with_parent in trees:
            root = self.home / relative
            if root.is_symlink() or not root.is_dir():
                continue
            resolved = root.resolve()
            if not resolved.is_relative_to(home) or resolved == home:
                continue
            parent = resolved.parent
            if with_parent and parent != home and parent not in found:
                found.append(parent)
            for current, dirnames, _filenames in os.walk(resolved, followlinks=False):
                current_path = Path(current)
                if current_path not in found:
                    found.append(current_path)
                dirnames[:] = [name for name in dirnames if not (current_path / name).is_symlink()]
        return found

    def harden_zsh_completion_directories(self) -> None:
        """Remove group and other write from the zsh trees compinit audits, so it never asks about insecure
        directories (git clones antidote and its bundles with the umask, group-writable under umask 002)."""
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
                self.repo_root / "dotfiles/zsh/.config/zsh/secrets.zsh.example",
                self.home / ".config/zsh/secrets.zsh",
                0o600,
            ),
            (
                "git",
                self.repo_root / "dotfiles/git/.gitconfig.local.example",
                self.home / ".gitconfig.local",
                0o644,
            ),
            (
                "ssh",
                self.repo_root / "dotfiles/ssh/.ssh/config.local.example",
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

    def refresh_antidote_static(self, plugins_changed: bool) -> None:
        """Move antidote's static bundle into this run's backup when the sync changed ~/.zsh_plugins.txt, so
        `antidote load` rebuilds it from the new list at the next shell: the synced list keeps its checkout's mtime,
        which need not be newer than the static file. An unchanged list leaves it."""
        present = [relative for relative in ANTIDOTE_STATIC if (self.home / relative).is_file()]
        if not plugins_changed or not present:
            return
        self.runner.log(f"Refreshing antidote's static bundle ~/{ANTIDOTE_STATIC[0]} (~/.zsh_plugins.txt changed); "
                        "antidote rebuilds it at the next shell")
        for relative in present:
            self.backup_path(self.home / relative)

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
