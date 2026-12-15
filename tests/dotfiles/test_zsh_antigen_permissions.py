#!/usr/bin/env python3
"""Hermetic tests for zsh/antigen directory permissions under umask 002 (issue #54)."""
from __future__ import annotations

import contextlib
import io
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Iterator
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = load_manifest(ROOT / "installer/manifest.toml")
GROUP_OTHER_WRITE = stat.S_IWGRP | stat.S_IWOTH


@contextlib.contextmanager
def process_umask(mask: int) -> Iterator[None]:
    previous = os.umask(mask)
    try:
        yield
    finally:
        os.umask(previous)


def mode_of(path: Path) -> int:
    return stat.S_IMODE(os.lstat(path).st_mode)


def real_directories_under(root: Path) -> list[Path]:
    """Return root and every non-symlink directory beneath it (never traversing symlinks)."""
    found: list[Path] = []
    if not root.exists() or root.is_symlink() or not root.is_dir():
        return found
    for current, dirnames, _filenames in os.walk(root, followlinks=False):
        current_path = Path(current)
        found.append(current_path)
        dirnames[:] = sorted(name for name in dirnames if not (current_path / name).is_symlink())
    return found


def make_dir(path: Path, mode: int) -> Path:
    path.mkdir(parents=True, exist_ok=True)
    os.chmod(path, mode)
    return path


def run_zsh_sync(home: Path, *, dry_run: bool = False, explicit: bool = False) -> str:
    """The zsh component's install: configuration only (no antigen download, #171), or `explicit`, which installs a
    missing antigen (the zsh component brings no other dependency)."""
    app = BootstrapApp(repo_root=ROOT, home=home, manifest=MANIFEST, dry_run=dry_run)
    output = io.StringIO()
    with contextlib.redirect_stdout(output):
        app.apply_install(
            components=["zsh"],
            dependencies=[],
            skip_dependency_install=not explicit,
            deps_only=False,
        )
    return output.getvalue()


def clean_cli_env(home: Path) -> dict[str, str]:
    env = {
        key: value
        for key, value in os.environ.items()
        if not key.startswith(("LOOMATIC_", "XDG_", "HERDR_", "REX_", "GIT_CONFIG"))
        and key not in ("CODEX_HOME", "PI_CODING_AGENT_DIR", "CLAUDE_CONFIG_DIR")
    }
    env["HOME"] = str(home)
    env["LOOMATIC_REX_AGENT_SETUP"] = "0"
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    return env


def run_compaudit(directories: list[Path]) -> subprocess.CompletedProcess[str]:
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    return subprocess.run(
        [zsh, "-fc", 'autoload -Uz compaudit; compaudit "$@"', "_", *(str(path) for path in directories)],
        capture_output=True,
        text=True,
        check=False,
        timeout=20,
    )


class ZshAntigenPermissionsTests(unittest.TestCase):
    def assert_not_group_or_other_writable(self, path: Path) -> None:
        mode = mode_of(path)
        self.assertEqual(
            mode & GROUP_OTHER_WRITE,
            0,
            f"{path} is still group/other writable (mode {oct(mode)})",
        )
        if path.is_dir() and not path.is_symlink():
            self.assertEqual(
                mode & stat.S_IRWXU,
                stat.S_IRWXU,
                f"{path} lost owner rwx bits (mode {oct(mode)})",
            )

    def test_fresh_antigen_install_under_umask_002_is_not_group_or_other_writable(self) -> None:
        installer = MANIFEST["dependencies"]["antigen"]["installers"]["default"]
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-fresh-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            with process_umask(0o002), patch("bootstrap_downloads.fetch", return_value=b"# fake antigen\n") as fetch:
                run_zsh_sync(home, explicit=True)
            fetch.assert_called_once_with(installer["url"], sha256=installer["sha256"])
            antigen_dir = home / ".antigen"
            antigen_script = antigen_dir / "antigen.zsh"
            self.assertTrue(antigen_dir.is_dir() and not antigen_dir.is_symlink())
            self.assertEqual(antigen_script.read_bytes(), b"# fake antigen\n")
            self.assert_not_group_or_other_writable(antigen_dir)
            self.assert_not_group_or_other_writable(antigen_script)

    def test_existing_antigen_bundle_tree_removes_group_and_other_write_under_umask_002(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-tree-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            antigen = make_dir(home / ".antigen", 0o775)
            (antigen / "antigen.zsh").write_text("# existing antigen\n", encoding="utf-8")
            bundles = make_dir(antigen / "bundles", 0o775)
            zsh_users = make_dir(bundles / "zsh-users", 0o775)
            completions = make_dir(zsh_users / "zsh-completions", 0o775)
            completions_src = make_dir(completions / "src", 0o777)
            (completions_src / "_example").write_text("#compdef example\n", encoding="utf-8")
            omz_git = make_dir(bundles / "robbyrussell/oh-my-zsh/plugins/git", 0o770)
            for parent in (
                bundles / "robbyrussell",
                bundles / "robbyrussell/oh-my-zsh",
                bundles / "robbyrussell/oh-my-zsh/plugins",
            ):
                os.chmod(parent, 0o775)
            private_cache = make_dir(antigen / "private-cache", 0o700)
            unrelated = make_dir(home / "unrelated-dir", 0o775)

            with process_umask(0o002), patch(
                "bootstrap_downloads.fetch",
                side_effect=AssertionError("antigen was re-downloaded when already present"),
            ):
                run_zsh_sync(home)

            dirs = real_directories_under(antigen)
            self.assertIn(antigen, dirs)
            self.assertIn(completions_src, dirs)
            self.assertIn(omz_git, dirs)
            self.assertIn(private_cache, dirs)
            for directory in dirs:
                self.assert_not_group_or_other_writable(directory)
            self.assertEqual((antigen / "antigen.zsh").read_text(encoding="utf-8"), "# existing antigen\n")
            self.assertEqual((completions_src / "_example").read_text(encoding="utf-8"), "#compdef example\n")
            self.assertEqual(mode_of(unrelated), 0o775, "unrelated directory in HOME was modified")

    def test_managed_zsh_fpath_directories_under_home_are_hardened_and_absent_ones_not_created(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-fpath-present-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            antigen = make_dir(home / ".antigen", 0o755)
            (antigen / "antigen.zsh").write_text("# fixture\n", encoding="utf-8")
            make_dir(home / ".docker", 0o755)
            docker_completions = make_dir(home / ".docker/completions", 0o775)
            docker_nested = make_dir(docker_completions / "extra", 0o777)
            (docker_completions / "_docker").write_text("#compdef docker\n", encoding="utf-8")

            with process_umask(0o002):
                run_zsh_sync(home)

            self.assert_not_group_or_other_writable(docker_completions)
            self.assert_not_group_or_other_writable(docker_nested)
            self.assertEqual((docker_completions / "_docker").read_text(encoding="utf-8"), "#compdef docker\n")

        with tempfile.TemporaryDirectory(prefix="zsh-fpath-absent-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            antigen = make_dir(home / ".antigen", 0o755)
            (antigen / "antigen.zsh").write_text("# fixture\n", encoding="utf-8")

            with process_umask(0o002):
                run_zsh_sync(home)

            self.assertFalse((home / ".docker").exists(), "zsh sync created an absent ~/.docker directory")

    def test_dry_run_changes_nothing_before_real_sync_hardens_permissions(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-dryrun-") as raw:
            root = Path(raw).resolve()
            # Existing antigen and fpath tree: dry run leaves every mode untouched; real run hardens them.
            home = make_dir(root / "home-existing", 0o755)
            antigen = make_dir(home / ".antigen", 0o775)
            (antigen / "antigen.zsh").write_text("# fixture\n", encoding="utf-8")
            bundles = make_dir(antigen / "bundles", 0o775)
            bundle_src = make_dir(bundles / "zsh-users/zsh-completions/src", 0o777)
            make_dir(home / ".docker", 0o755)
            docker_completions = make_dir(home / ".docker/completions", 0o775)

            with process_umask(0o002):
                run_zsh_sync(home, dry_run=True)

            self.assertEqual(mode_of(antigen), 0o775, "dry run modified ~/.antigen permissions")
            self.assertEqual(mode_of(bundles), 0o775, "dry run modified ~/.antigen/bundles permissions")
            self.assertEqual(mode_of(bundle_src), 0o777, "dry run modified nested bundle permissions")
            self.assertEqual(mode_of(docker_completions), 0o775, "dry run modified ~/.docker/completions permissions")

            with process_umask(0o002):
                run_zsh_sync(home, dry_run=False)

            for directory in (*real_directories_under(antigen), docker_completions):
                self.assert_not_group_or_other_writable(directory)

            # Fresh home without antigen: dry run creates nothing; real run installs with safe directory mode.
            fresh_home = make_dir(root / "home-fresh", 0o755)
            with process_umask(0o002), patch(
                "bootstrap_downloads.fetch",
                side_effect=AssertionError("dry run fetched antigen"),
            ):
                run_zsh_sync(fresh_home, dry_run=True, explicit=True)
            self.assertFalse((fresh_home / ".antigen").exists(), "dry run created ~/.antigen")

            with process_umask(0o002), patch("bootstrap_downloads.fetch", return_value=b"# fresh\n"):
                run_zsh_sync(fresh_home, dry_run=False, explicit=True)
            self.assertTrue((fresh_home / ".antigen/antigen.zsh").is_file())
            self.assert_not_group_or_other_writable(fresh_home / ".antigen")

    def test_configuration_only_sync_reports_a_missing_antigen_and_downloads_nothing(self) -> None:
        # #171, 8.1: the configuration-only sync (skip_dependency_install) never downloads antigen; a missing one is
        # named, once, with the explicit command that installs it, and the zsh trees are still hardened.
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-config-only-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            make_dir(home / ".docker", 0o755)
            docker_completions = make_dir(home / ".docker/completions", 0o775)
            with process_umask(0o002), patch(
                "bootstrap_downloads.fetch",
                side_effect=AssertionError("a configuration-only sync downloaded antigen"),
            ):
                output = run_zsh_sync(home)
            self.assertFalse((home / ".antigen").exists())
            named = [line for line in output.splitlines() if "antigen is not installed" in line]
            self.assertEqual(len(named), 1, output)
            self.assertTrue(named[0].startswith("[bootstrap] Configuration only: "), named[0])
            self.assertIn("installer/sync.py deps install --yes --dependencies antigen", named[0])
            self.assert_not_group_or_other_writable(docker_completions)

    def test_sync_never_touches_directories_outside_home_including_symlinks(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-outside-") as raw:
            root = Path(raw).resolve()
            # Case 1: symlinks inside ~/.antigen and at ~/.docker/completions pointing outside HOME.
            outside_bundle = make_dir(root / "outside-bundle", 0o775)
            outside_nested = make_dir(outside_bundle / "nested", 0o777)
            outside_docker = make_dir(root / "outside-docker", 0o775)
            sibling = make_dir(root / "sibling-outside", 0o775)

            home = make_dir(root / "home", 0o755)
            antigen = make_dir(home / ".antigen", 0o775)
            (antigen / "antigen.zsh").write_text("# fixture\n", encoding="utf-8")
            bundles = make_dir(antigen / "bundles", 0o775)
            in_home_bundle = make_dir(bundles / "in-home-bundle", 0o775)
            bundle_link = bundles / "external-bundle"
            bundle_link.symlink_to(outside_bundle, target_is_directory=True)
            broken_link = bundles / "broken-link"
            broken_link.symlink_to(root / "does-not-exist")
            make_dir(home / ".docker", 0o755)
            docker_link = home / ".docker/completions"
            docker_link.symlink_to(outside_docker, target_is_directory=True)

            with process_umask(0o002):
                run_zsh_sync(home)

            for directory in (antigen, bundles, in_home_bundle):
                self.assert_not_group_or_other_writable(directory)
            self.assertTrue(bundle_link.is_symlink())
            self.assertTrue(broken_link.is_symlink())
            self.assertTrue(docker_link.is_symlink())
            self.assertEqual(mode_of(outside_bundle), 0o775, "sync followed symlink inside ~/.antigen outside HOME")
            self.assertEqual(mode_of(outside_nested), 0o777, "sync walked symlinked directory outside HOME")
            self.assertEqual(mode_of(outside_docker), 0o775, "sync followed ~/.docker/completions symlink outside HOME")
            self.assertEqual(mode_of(sibling), 0o775, "sync touched unrelated directory outside HOME")

            # Case 2: ~/.antigen itself is a symlink pointing outside HOME.
            outside_antigen = make_dir(root / "outside-antigen", 0o775)
            (outside_antigen / "antigen.zsh").write_text("# outside\n", encoding="utf-8")
            outside_antigen_bundle = make_dir(outside_antigen / "bundles/pkg", 0o775)
            os.chmod(outside_antigen / "bundles", 0o775)

            home_linked = make_dir(root / "home-linked-antigen", 0o755)
            antigen_link = home_linked / ".antigen"
            antigen_link.symlink_to(outside_antigen, target_is_directory=True)
            make_dir(home_linked / ".docker", 0o755)
            real_docker_completions = make_dir(home_linked / ".docker/completions", 0o775)

            with process_umask(0o002):
                run_zsh_sync(home_linked)

            self.assert_not_group_or_other_writable(real_docker_completions)
            self.assertTrue(antigen_link.is_symlink())
            self.assertEqual(mode_of(outside_antigen), 0o775, "sync followed ~/.antigen symlink outside HOME")
            self.assertEqual(
                mode_of(outside_antigen_bundle),
                0o775,
                "sync descended through ~/.antigen symlink outside HOME",
            )

    def test_cli_install_under_umask_002_hardens_tree_and_satisfies_compaudit(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-cli-") as raw:
            root = Path(raw).resolve()
            outside = make_dir(root / "outside", 0o775)
            home = make_dir(root / "home", 0o755)
            antigen = make_dir(home / ".antigen", 0o775)
            (antigen / "antigen.zsh").write_text("# fixture\n", encoding="utf-8")
            bundles = make_dir(antigen / "bundles", 0o775)
            completions_src = make_dir(bundles / "zsh-users/zsh-completions/src", 0o777)
            for parent in (bundles / "zsh-users", bundles / "zsh-users/zsh-completions"):
                os.chmod(parent, 0o775)
            (completions_src / "_demo").write_text("#compdef demo\n", encoding="utf-8")
            git_plugin = make_dir(bundles / "robbyrussell/oh-my-zsh/plugins/git", 0o775)
            for parent in (
                bundles / "robbyrussell",
                bundles / "robbyrussell/oh-my-zsh",
                bundles / "robbyrussell/oh-my-zsh/plugins",
            ):
                os.chmod(parent, 0o775)
            (git_plugin / "_gitdemo").write_text("#compdef gitdemo\n", encoding="utf-8")
            (bundles / "ext-link").symlink_to(outside, target_is_directory=True)
            make_dir(home / ".docker", 0o755)
            docker_completions = make_dir(home / ".docker/completions", 0o775)
            (docker_completions / "_docker").write_text("#compdef docker\n", encoding="utf-8")

            fpath_dirs = [completions_src, git_plugin, docker_completions]
            if shutil.which("zsh"):
                before = run_compaudit(fpath_dirs)
                self.assertNotEqual(
                    before.returncode,
                    0,
                    "fixture should be flagged by compaudit before zsh sync",
                )

            base_cmd = [
                sys.executable,
                str(ROOT / "installer/sync.py"),
                "install",
                "--yes",
                "--skip-dependency-install",
                "--components",
                "zsh",
                "--home",
                str(home),
            ]
            env = clean_cli_env(home)

            dry = subprocess.run(
                [*base_cmd, "--dry-run"],
                env=env,
                capture_output=True,
                text=True,
                check=False,
                timeout=60,
                umask=0o002,
            )
            self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
            self.assertEqual(mode_of(antigen), 0o775, "CLI --dry-run modified ~/.antigen")
            self.assertEqual(mode_of(completions_src), 0o777, "CLI --dry-run modified bundle dir")
            self.assertEqual(mode_of(docker_completions), 0o775, "CLI --dry-run modified ~/.docker/completions")

            real = subprocess.run(
                base_cmd,
                env=env,
                capture_output=True,
                text=True,
                check=False,
                timeout=60,
                umask=0o002,
            )
            self.assertEqual(real.returncode, 0, real.stdout + real.stderr)

            for directory in (*real_directories_under(antigen), docker_completions):
                self.assert_not_group_or_other_writable(directory)
            self.assertEqual(mode_of(outside), 0o775, "CLI install modified symlink target outside HOME")

            if shutil.which("zsh"):
                after = run_compaudit(fpath_dirs)
                self.assertEqual(
                    after.returncode,
                    0,
                    f"compaudit still flagged directories after zsh sync:\nstdout: {after.stdout}\nstderr: {after.stderr}",
                )
                self.assertEqual(after.stdout.strip(), "", after.stdout)
                self.assertEqual(after.stderr.strip(), "", after.stderr)


if __name__ == "__main__":
    unittest.main()
