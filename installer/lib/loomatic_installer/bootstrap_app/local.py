"""Machine-local files: templates and zsh runtime artifacts."""
from __future__ import annotations

import os
import re
import shlex
import shutil
import stat
from pathlib import Path


# The zsh completion directories under the home that compinit audits: antigen's tree (its bundles go on fpath)
# and the fpath entries the managed zsh files add there (dotfiles/zsh/.config/zsh/env.zsh: prepend_fpath).
ZSH_AUDITED_TREES = (".antigen", ".docker/completions")
GROUP_OTHER_WRITE = stat.S_IWGRP | stat.S_IWOTH
ANTIGEN_CACHE = (".antigen/init.zsh", ".antigen/init.zsh.zwc")
# The oh-my-zsh repository Antigen's `use oh-my-zsh` and bare `bundle NAME` resolve to, under either name.
_OMZ_REPOS = {"robbyrussell/oh-my-zsh", "ohmyzsh/ohmyzsh"}
_DIRECTIVE = re.compile(r"^\s*antigen\s+(use|bundle|theme)\s+([^\s#]+)")
# Antigen is a manual prerequisite (F5, #171; docs/bootstrap.md, antigen): its self-contained bin/antigen.zsh at the
# v2.3.0 commit, checked against its sha256. The repository root's antigen.zsh is an 84-byte loader that sources
# bin/antigen.zsh beside it, so alone it defines nothing: the real file defines the antigen function.
ANTIGEN = ".antigen/antigen.zsh"
ANTIGEN_URL = ("https://raw.githubusercontent.com/zsh-users/antigen/235311dbd282bd18dce1e965b3e9ffb13af04da2/"
               "bin/antigen.zsh")
ANTIGEN_SHA256 = "0f4e32690e75ec2839dacfc2f63447a2a1fe80767f24a1210fa318ff2ae5035e"
ANTIGEN_MAX_BYTES = 1 << 20
_ANTIGEN_FUNCTION = re.compile(rb"^antigen\s*\(\)\s*\{", re.MULTILINE)  # antigen () {, however spaced
_RECORD = re.compile(r"^\s*typeset -gaU _ANTIGEN_BUNDLE_RECORD; _ANTIGEN_BUNDLE_RECORD=\((.*)\)\s*$", re.MULTILINE)


def _repo_key(url: str) -> str:
    """owner/repo of a bundle URL (a branch suffix dropped), with oh-my-zsh under one name."""
    name = url.split("|", 1)[0].removesuffix("/").removesuffix(".git")
    name = re.sub(r"^(?:https?://|git@)github\.com[/:]", "", name).lower()
    return "oh-my-zsh" if name in _OMZ_REPOS else name


def managed_antigen_bundles(zshrc: str) -> set[tuple[str, str]]:
    """The (repository, location) of every active `antigen use oh-my-zsh|bundle|theme` line of a zshrc."""
    bundles: set[tuple[str, str]] = set()
    for line in zshrc.splitlines():
        match = _DIRECTIVE.match(line)
        if not match:
            continue
        kind, target = match.groups()
        if kind == "use":
            if target == "oh-my-zsh":
                bundles.add(("oh-my-zsh", "lib"))
        elif "/" in target or ":" in target:
            bundles.add((_repo_key(target), "/"))
        else:
            bundles.add(("oh-my-zsh", f"plugins/{target}"))
    return bundles


def cached_antigen_bundles(cache: str) -> set[tuple[str, str]] | None:
    """The (repository, location) of every bundle an Antigen v2 init.zsh records; None when it records none."""
    match = _RECORD.search(cache)
    if match is None:
        return None
    try:
        records = shlex.split(match.group(1))
    except ValueError:
        return None
    bundles: set[tuple[str, str]] = set()
    for record in records:
        fields = record.split()
        if len(fields) < 2:
            return None
        bundles.add((_repo_key(fields[0]), fields[1]))
    return bundles


def antigen_command(platform_key: str) -> str:
    """The documented command that installs antigen into ~/.antigen (docs/bootstrap.md, antigen), for this platform's
    sha256 tool."""
    check = "shasum -a 256 -c -" if platform_key == "darwin" else "sha256sum -c -"
    return (f"mkdir -p ~/.antigen && curl -fsSL -o ~/.antigen/antigen.zsh.new {ANTIGEN_URL} && echo "
            f"\"{ANTIGEN_SHA256}  $HOME/.antigen/antigen.zsh.new\" | {check} && "
            "mv ~/.antigen/antigen.zsh.new ~/.antigen/antigen.zsh")


def is_real_antigen(path: Path) -> bool:
    """Whether path is antigen itself (a regular file of at most ANTIGEN_MAX_BYTES defining the antigen function), not
    the root loader, an empty placeholder or anything else). The read stops one byte past the bound, whatever size
    the file reports (a /proc file reports 0, a file can grow after a stat), and opens without blocking (a FIFO
    swapped in after the check is refused, never waited on)."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | getattr(os, "O_NOCTTY", 0))
    except OSError:
        return False
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            return False
        chunks: list[bytes] = []
        left = ANTIGEN_MAX_BYTES + 1
        while left and (chunk := os.read(fd, min(left, 1 << 16))):
            chunks.append(chunk)
            left -= len(chunk)
    except OSError:
        return False
    finally:
        os.close(fd)
    data = b"".join(chunks)
    return len(data) <= ANTIGEN_MAX_BYTES and _ANTIGEN_FUNCTION.search(data) is not None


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

    def check_antigen(self) -> None:
        """Antigen for the managed zsh files, then the completion directories hardened. Antigen is a manual
        prerequisite: every install (explicit or configuration-only) checks ~/.antigen/antigen.zsh is the real antigen
        and otherwise names the documented command; it never fetches antigen itself."""
        if not is_real_antigen(self.home / ANTIGEN):
            found = "is only a loader or not antigen" if (self.home / ANTIGEN).exists() else "is missing"
            self.runner.log(f"Manual step: antigen (~/{ANTIGEN}) {found}, so the managed zsh loads no plugins; install "
                            f"it (docs/bootstrap.md, antigen): {antigen_command(self.platform.key)}")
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

    def refresh_antigen_cache(self, zshrc_changed: bool) -> None:
        """Move Antigen's bundle cache into this run's backup when it may load retired bundles, so Antigen
        rebuilds it from the managed ~/.zshrc at the next shell: after the sync changed ~/.zshrc, or when the
        bundles it records differ from those the managed dotfiles/zsh/.zshrc declares. A matching cache stays."""
        cache = self.home / ANTIGEN_CACHE[0]
        if not cache.is_file():
            return
        if zshrc_changed:
            reason = "~/.zshrc changed"
        else:
            try:
                recorded = cached_antigen_bundles(cache.read_text(encoding="utf-8", errors="replace"))
                managed = managed_antigen_bundles((self.repo_root / "dotfiles/zsh/.zshrc").read_text(encoding="utf-8"))
            except OSError as error:
                self.runner.log(f"Warning: could not compare the antigen cache {cache}: {error}; leaving it")
                return
            if recorded is None:
                self.runner.log(f"Antigen cache {cache} records no bundle list; leaving it")
                return
            if recorded == managed:
                return
            reason = "its bundles differ from the managed ~/.zshrc"
        self.runner.log(f"Refreshing the antigen cache ({reason}); antigen rebuilds it at the next shell")
        for relative in ANTIGEN_CACHE:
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
