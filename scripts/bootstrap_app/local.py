"""Machine-local files: templates and zsh runtime artifacts."""
from __future__ import annotations

import shutil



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
