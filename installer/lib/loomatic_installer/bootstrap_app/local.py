"""Machine-local files: templates and zsh runtime artifacts."""
from __future__ import annotations

import os
import shutil
import stat
from pathlib import Path

from .core import EXPLICIT_INSTALL
from .packages import MISE_ANTIDOTE, lies_under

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
# antidote on the access-only profile (docs/package-sources.md, antidote), a manual prerequisite: v2.4.0 checked out at its
# commit into ~/.antidote, which git verifies by the commit's hash. The installer never fetches it: it reads the
# checkout's detached HEAD. ~/.zshrc falls back to it wherever ANTIDOTE_LINK is absent.
ANTIDOTE = ".antidote"
ANTIDOTE_URL = "https://github.com/mattmc3/antidote.git"
ANTIDOTE_VERSION = "v2.4.0"
ANTIDOTE_COMMIT = "db7fc72fe4def06248893584f43857c0858a7a3e"
# antidote on full profiles (#262): installer/mise.toml's MISE_ANTIDOTE (the same tag's source archive), installed by
# the zsh component's package step, which links ANTIDOTE_LINK to mise's install of it; ~/.zshrc sources the link first,
# so no shell runs mise to find antidote.
ANTIDOTE_LINK = ".local/share/antidote"
_HEAD_MAX_BYTES = 256


def antidote_command() -> str:
    """The documented command that checks antidote out at its pinned commit into ~/.antidote (docs/package-sources.md,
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


def mise_antidote_install(path: Path, installs: Path, version: str) -> str | None:
    """None when path, resolved, is mise's install of antidote at version: exactly <installs>/<tool>/<version> with
    installs resolved too (never installs itself, a tool's directory or anything deeper, which would bring other
    tools' installs along), holding antidote.zsh as a regular file, not a link; else what is wrong."""
    installs_real = Path(os.path.realpath(installs))
    target = Path(os.path.realpath(path))
    if (not version or target.name != version or not target.is_relative_to(installs_real)
            or len(target.relative_to(installs_real).parts) != 2):
        return f"does not point to mise's antidote {version} (under {installs})"
    script = target / "antidote.zsh"
    if script.is_symlink() or not script.is_file():
        return f"points to {target}, which holds no antidote.zsh"
    return None


def mise_antidote_state(link: Path, installs: Path, version: str) -> str | None:
    """None when link is a symlink to mise's install of antidote at version (mise_antidote_install), else what is
    wrong."""
    if not link.is_symlink():
        return "is not a link to mise's install" if os.path.lexists(link) else "is missing"
    return mise_antidote_install(link, installs, version)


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
        """antidote for the managed zsh files, then the completion directories hardened. Never fetches antidote.

        On a profile with package steps (full, or none named) antidote comes from mise: every install, explicit or
        configuration-only, checks that ANTIDOTE_LINK points to mise's install of installer/mise.toml's MISE_ANTIDOTE
        version, and otherwise names the explicit install that installs and links it. On a profile without them
        (access-only), antidote is a manual prerequisite: ~/.antidote must be antidote at its pinned commit, else the
        documented command is named."""
        if self.profile is None or self.profile.package_steps:
            version = self.package_lists().mise.get(MISE_ANTIDOTE, {}).get("version", "")
            problem = mise_antidote_state(self.home / ANTIDOTE_LINK, self.mise_installs(self.mise_data_env()), version)
            if problem is not None:
                checkout = antidote_state(self.home / ANTIDOTE)
                if checkout is None:
                    fallback = "~/.zshrc sources the pinned checkout ~/.antidote until then"
                elif checkout != "is missing":
                    fallback = f"~/.zshrc sources ~/{ANTIDOTE} until then, which {checkout}"
                else:
                    fallback = "the managed zsh loads no plugins until then"
                self.runner.log(f"antidote (~/{ANTIDOTE_LINK}) {problem}; an explicit install installs {MISE_ANTIDOTE} "
                                f"{version} from mise and links it there ({fallback}): {EXPLICIT_INSTALL}")
        else:
            problem = antidote_state(self.home / ANTIDOTE)
            if problem is not None:
                self.runner.log(f"Manual step: antidote (~/{ANTIDOTE}) {problem}, so the managed zsh loads no plugins; "
                                f"install it (docs/package-sources.md, antidote): {antidote_command()}")
        self.harden_zsh_completion_directories()

    def link_mise_antidote(self, mise: str, env: dict[str, str], cwd: Path) -> None:
        """Link ANTIDOTE_LINK to mise's install of MISE_ANTIDOTE (`mise where`), replacing a link to another of
        mise's installs and backing up anything else there into this run's backup. The link is created only when
        `mise where` shows an absolute path without `..` that resolves to mise's install of installer/mise.toml's
        version (mise_antidote_install); otherwise ANTIDOTE_LINK is left as it is, the refusal is logged and
        check_antidote names it. The new link is staged beside ANTIDOTE_LINK and renamed over it, so a starting shell
        never finds it absent. antidote has no executable to link into ~/.local/bin."""
        link = self.home / ANTIDOTE_LINK
        if self.runner.dry_run:
            self.runner.log(f"Would link {link} to mise's install of {MISE_ANTIDOTE}")
            return
        version = self.package_lists().mise.get(MISE_ANTIDOTE, {}).get("version", "")
        installs = self.mise_installs(env)
        result = self.runner.run([mise, "where", MISE_ANTIDOTE], cwd=cwd, env=env, capture_output=True)
        where = result.stdout.strip() if result.stdout else ""
        install = Path(where)
        if not where or not install.is_absolute() or ".." in install.parts:
            problem = "is not an absolute path without `..`"
        else:
            problem = mise_antidote_install(install, installs, version)
        if problem is not None:
            shown = repr(where) if where else "nothing"
            self.runner.log(f"{link} is left as it is: `mise where {MISE_ANTIDOTE}` shows {shown}, which {problem}")
            return
        if link.is_symlink() and os.readlink(link) == str(install):
            return
        self.ensure_directory(link.parent)
        if not (link.is_symlink() and lies_under(link, installs)):  # a link to another mise version: not backed up
            self.backup_before_replace(link)
        staged = link.with_name(f".{link.name}.{os.getpid()}")
        staged.unlink(missing_ok=True)
        staged.symlink_to(install)
        os.replace(staged, link)
        self.runner.log(f"{MISE_ANTIDOTE}: linked {link} to {install}")

    def zsh_audited_directories(self) -> list[Path]:
        """The real directories compinit audits in the managed trees under the home; never through a symlink.

        Each tree that exists as a real directory inside the home contributes itself and every directory beneath it
        (symlinks are not followed); an fpath entry's tree its parent too (compaudit checks each fpath entry's
        parent); the home itself is never included. The one link followed is ANTIDOTE_LINK, the installer's own, when
        it points to mise's install of antidote (mise_antidote_state): antidote puts that install's functions
        directory on fpath by its resolved path, and mise extracts it with the umask's mode.
        """
        home = self.home.resolve()
        antidote_home = ANTIDOTE_HOME.get(self.platform.key, ANTIDOTE_HOME_DEFAULT)
        trees = [(relative, False) for relative in (*ZSH_AUDITED_TREES, antidote_home)]
        trees += [(relative, True) for relative in ZSH_FPATH_ENTRIES]
        link = self.home / ANTIDOTE_LINK
        if link.is_symlink():
            version = self.package_lists().mise.get(MISE_ANTIDOTE, {}).get("version", "")
            if mise_antidote_state(link, self.mise_installs(self.mise_data_env()), version) is None:
                trees.append((os.path.realpath(link), False))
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
