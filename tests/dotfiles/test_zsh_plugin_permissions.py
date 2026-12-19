#!/usr/bin/env python3
"""Hermetic tests for the zsh plugin directories' permissions under umask 002 (issue #54): antidote (#256), the pinned
checkout ~/.antidote or mise's install behind ~/.local/share/antidote (#262). Each sync is the Go installer's, from the
checkout (#311: loomatic_testkit.go_installer; skipped without the pinned Go), with no network (NO_NETWORK)."""
from __future__ import annotations

import contextlib
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Iterator
from pathlib import Path

from loomatic_testkit import go_installer

ROOT = Path(__file__).resolve().parents[2]
# Every sync runs with no route to the network: a proxy on a closed local port for HTTP(S), and git limited to local
# repositories, so a fetch fails instead of reaching a server (the installer never fetches antidote: a manual step on
# access-only, mise's on an explicit full install).
NO_NETWORK = {"HTTP_PROXY": "http://127.0.0.1:9", "HTTPS_PROXY": "http://127.0.0.1:9", "ALL_PROXY": "http://127.0.0.1:9",
              "http_proxy": "http://127.0.0.1:9", "https_proxy": "http://127.0.0.1:9", "NO_PROXY": "",
              "GIT_ALLOW_PROTOCOL": "file"}
GROUP_OTHER_WRITE = stat.S_IWGRP | stat.S_IWOTH
ANTIDOTE_COMMIT = "db7fc72fe4def06248893584f43857c0858a7a3e"  # v2.4.0 (docs/bootstrap.md, antidote)


def bundle_home(home: Path) -> Path:
    """Where antidote clones its bundles by default (antidote home), on this platform."""
    return home / ("Library/Caches/antidote" if sys.platform == "darwin" else ".cache/antidote")


def make_antidote(home: Path, mode: int) -> Path:
    """~/.antidote checked out at its pin (antidote.zsh, functions/ and the detached HEAD) with mode on its directories."""
    antidote = make_dir(home / ".antidote", mode)
    (antidote / "antidote.zsh").write_text("# fixture\n", encoding="utf-8")
    make_dir(antidote / "functions", mode)
    make_dir(antidote / ".git", mode)
    (antidote / ".git/HEAD").write_text(f"{ANTIDOTE_COMMIT}\n", encoding="utf-8")
    return antidote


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


def mise_antidote(home: Path, mode: int) -> Path:
    """mise's install of antidote 2.4.0 under the home's MISE_DATA_DIR (antidote.zsh and functions/, mode on its
    directories), linked at ~/.local/share/antidote as the installer links it (#262)."""
    install = make_dir(home / ".local/share/mise/installs/http-antidote/2.4.0", mode)
    (install / "antidote.zsh").write_text("# fixture\n", encoding="utf-8")
    (make_dir(install / "functions", mode) / "antidote").write_text("# fixture\n", encoding="utf-8")
    (home / ".local/share/antidote").symlink_to(install, target_is_directory=True)
    return install


def run_zsh_sync(home: Path, *, dry_run: bool = False, explicit: bool = False, access_only: bool = False) -> str:
    """The zsh component's install: configuration only, or `explicit` (on the full profile its package step installs
    antidote with mise, #262: only a dry run here, never the host's mise); `access_only` as `install --profile
    access-only` runs it (no package step: antidote is a manual prerequisite, as antigen was, F5, #171, #256)."""
    assert not (explicit and not dry_run and not access_only), "an explicit full install would run the host's mise"
    args = ["install", "--yes", "--home", str(home), "--components", "zsh"]
    args += ["--profile", "access-only"] if access_only else []
    args += [] if explicit else ["--skip-dependency-install"]
    args += ["--dry-run"] if dry_run else []
    output = go_installer.run(*args, env={**os.environ, **NO_NETWORK}).stdout
    assert "Downloading" not in output, output
    return output


def clean_cli_env(home: Path) -> dict[str, str]:
    env = {
        key: value
        for key, value in os.environ.items()
        if not key.startswith(("LOOMATIC_", "XDG_", "HERDR_", "REX_", "GIT_CONFIG"))
        and key not in ("CODEX_HOME", "PI_CODING_AGENT_DIR", "CLAUDE_CONFIG_DIR")
    }
    env["HOME"] = str(home)
    env["LOOMATIC_REX_AGENT_SETUP"] = "0"
    return env | NO_NETWORK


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


class ZshPluginPermissionsTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        go_installer.require_go()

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

    def test_existing_antidote_and_bundle_trees_remove_group_and_other_write_under_umask_002(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-tree-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            antidote = make_antidote(home, 0o775)
            antidote_functions = antidote / "functions"
            cache_parent = make_dir(bundle_home(home).parent, 0o775)
            bundles = make_dir(bundle_home(home), 0o775)
            github = make_dir(bundles / "github.com", 0o775)
            zsh_users = make_dir(github / "zsh-users", 0o775)
            completions = make_dir(zsh_users / "zsh-completions", 0o775)
            completions_src = make_dir(completions / "src", 0o777)
            (completions_src / "_example").write_text("#compdef example\n", encoding="utf-8")
            omz_git = make_dir(github / "ohmyzsh/ohmyzsh/plugins/git", 0o770)
            for parent in (github / "ohmyzsh", github / "ohmyzsh/ohmyzsh", github / "ohmyzsh/ohmyzsh/plugins"):
                os.chmod(parent, 0o775)
            private_cache = make_dir(bundles / "private-cache", 0o700)
            unrelated = make_dir(home / "unrelated-dir", 0o775)

            # The installer never fetches antidote (a manual step, as antigen was, #171 8f): the sync runs with no
            # network (NO_NETWORK) and downloads nothing.
            with process_umask(0o002):
                run_zsh_sync(home)

            dirs = real_directories_under(antidote) + real_directories_under(bundles)
            for directory in (antidote, antidote_functions, bundles, completions_src, omz_git, private_cache):
                self.assertIn(directory, dirs)
            for directory in dirs:
                self.assert_not_group_or_other_writable(directory)
            self.assertEqual((antidote / "antidote.zsh").read_text(encoding="utf-8"), "# fixture\n")
            self.assertEqual((completions_src / "_example").read_text(encoding="utf-8"), "#compdef example\n")
            self.assertEqual(mode_of(unrelated), 0o775, "unrelated directory in HOME was modified")
            # antidote's home is no fpath entry: compaudit never checks its parent, so the sync leaves it.
            self.assertEqual(mode_of(cache_parent), 0o775, "the bundle home's parent was modified")

    def test_managed_zsh_fpath_directories_under_home_are_hardened_and_absent_ones_not_created(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-fpath-present-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            make_antidote(home, 0o755)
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
            make_antidote(home, 0o755)

            with process_umask(0o002):
                run_zsh_sync(home)

            self.assertFalse((home / ".docker").exists(), "zsh sync created an absent ~/.docker directory")
            self.assertFalse(bundle_home(home).exists(), "zsh sync created an absent antidote home")

    def test_dry_run_changes_nothing_before_real_sync_hardens_permissions(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-dryrun-") as raw:
            root = Path(raw).resolve()
            # Existing antidote, bundles and fpath tree: dry run leaves every mode untouched; real run hardens them.
            home = make_dir(root / "home-existing", 0o755)
            antidote = make_antidote(home, 0o775)
            bundles = make_dir(bundle_home(home), 0o775)
            bundle_src = make_dir(bundles / "github.com/zsh-users/zsh-completions/src", 0o777)
            make_dir(home / ".docker", 0o755)
            docker_completions = make_dir(home / ".docker/completions", 0o775)

            with process_umask(0o002):
                run_zsh_sync(home, dry_run=True)

            self.assertEqual(mode_of(antidote), 0o775, "dry run modified ~/.antidote permissions")
            self.assertEqual(mode_of(bundles), 0o775, "dry run modified the antidote home's permissions")
            self.assertEqual(mode_of(bundle_src), 0o777, "dry run modified nested bundle permissions")
            self.assertEqual(mode_of(docker_completions), 0o775, "dry run modified ~/.docker/completions permissions")

            with process_umask(0o002):
                run_zsh_sync(home, dry_run=False)

            for directory in (*real_directories_under(antidote), *real_directories_under(bundles), docker_completions):
                self.assert_not_group_or_other_writable(directory)

            # Fresh home without antidote: neither a dry run nor a real explicit one creates ~/.antidote (on access-only
            # antidote is a manual prerequisite, as antigen was, F5, #171; the full profile's is mise's, #262).
            fresh_home = make_dir(root / "home-fresh", 0o755)
            for dry_run, access_only in ((True, False), (True, True), (False, True)):
                with process_umask(0o002):
                    run_zsh_sync(fresh_home, dry_run=dry_run, explicit=True, access_only=access_only)
                self.assertFalse((fresh_home / ".antidote").exists(), f"dry_run={dry_run} created ~/.antidote")
                self.assertFalse(os.path.lexists(fresh_home / ".local/share/antidote"), f"dry_run={dry_run} linked it")

    def test_every_sync_reports_a_missing_antidote_and_fetches_nothing(self) -> None:
        # On access-only antidote is a manual prerequisite (as antigen was, F5, #171): neither the configuration-only
        # sync nor an explicit install fetches it; a missing one is named, once, with the documented command (v2.4.0
        # checked out at its pinned commit), and the zsh trees are still hardened.
        for explicit in (False, True):
            with self.subTest(explicit=explicit), tempfile.TemporaryDirectory(prefix="zsh-antidote-manual-") as raw:
                home = make_dir(Path(raw).resolve() / "home", 0o755)
                make_dir(home / ".docker", 0o755)
                docker_completions = make_dir(home / ".docker/completions", 0o775)
                with process_umask(0o002):
                    output = run_zsh_sync(home, explicit=explicit, access_only=True)
                self.assertFalse((home / ".antidote").exists())
                named = [line for line in output.splitlines() if "antidote (~/.antidote) is missing" in line]
                self.assertEqual(len(named), 1, output)
                self.assertTrue(named[0].startswith("[bootstrap] Manual step: "), named[0])
                self.assertIn(f"https://github.com/mattmc3/antidote.git {ANTIDOTE_COMMIT} && ", named[0])
                self.assertIn(f"checkout -q --detach {ANTIDOTE_COMMIT}", named[0])
                self.assertNotIn("Downloading", output)
                self.assert_not_group_or_other_writable(docker_completions)

    def test_mises_antidote_behind_its_link_is_hardened_and_satisfies_compaudit(self) -> None:
        # #262: mise extracts antidote with the umask's mode, and antidote puts its install's functions directory on
        # fpath by the resolved path, so the sync hardens the install ~/.local/share/antidote points to (inside the
        # home, under mise's installs) and every directory beneath it; nothing above it, and no other link's target.
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-mise-") as raw:
            root = Path(raw).resolve()
            home = make_dir(root / "home", 0o755)
            install = mise_antidote(home, 0o775)
            os.chmod(install / "functions", 0o777)  # compaudit lets group write pass under a user private group
            versions = install.parent
            os.chmod(versions, 0o775)
            if shutil.which("zsh"):
                self.assertNotEqual(run_compaudit([install / "functions"]).returncode, 0, "the fixture is not flagged")
            with process_umask(0o002):
                output = run_zsh_sync(home, dry_run=True)
            self.assertEqual(mode_of(install), 0o775, "a dry run modified mise's antidote")
            self.assertIn("Would remove group/other write from 2 zsh completion directories", output)
            with process_umask(0o002):
                output = run_zsh_sync(home)
            for directory in real_directories_under(install):
                self.assert_not_group_or_other_writable(directory)
            self.assertEqual(mode_of(versions), 0o775, "the sync hardened above mise's antidote install")
            self.assertNotIn("antidote (~/", output)
            if shutil.which("zsh"):
                after = run_compaudit([install / "functions"])
                self.assertEqual((after.returncode, after.stdout.strip()), (0, ""), after.stdout + after.stderr)

            # A link outside mise's installs, or to a directory outside the home, is not followed.
            for case, target in (("outside mise's installs", make_dir(home / "my-antidote", 0o775)),
                                 ("outside the home", make_dir(root / "outside-antidote", 0o775))):
                with self.subTest(case):
                    (target / "antidote.zsh").write_text("# fixture\n", encoding="utf-8")
                    functions = make_dir(target / "functions", 0o775)
                    link = home / ".local/share/antidote"
                    link.unlink()
                    link.symlink_to(target, target_is_directory=True)
                    with process_umask(0o002):
                        output = run_zsh_sync(home)
                    self.assertEqual((mode_of(target), mode_of(functions)), (0o775, 0o775), case)
                    self.assertIn("antidote (~/.local/share/antidote) does not point to mise's antidote 2.4.0", output)

    def test_a_link_to_mises_installs_or_a_tools_directory_hardens_no_other_tool(self) -> None:
        # #262 review: only the pinned version's directory (<installs>/<tool>/2.4.0) is followed; a link to the installs
        # themselves, a tool's directory or anything deeper, holding antidote.zsh, is reported and hardens nothing of
        # mise's (another tool's install keeps its mode).
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-mise-depth-") as raw:
            home = make_dir(Path(raw).resolve() / "home", 0o755)
            installs = make_dir(home / ".local/share/mise/installs", 0o775)
            other = make_dir(make_dir(installs / "other-tool", 0o775) / "1.0", 0o775)
            install = mise_antidote(home, 0o775)
            os.chmod(install.parent, 0o775)
            link = home / ".local/share/antidote"
            for case, target in (("the installs themselves", installs), ("a tool's directory", install.parent),
                                 ("a directory named for the version", make_dir(installs / "2.4.0", 0o775)),
                                 ("deeper than a version", make_dir(install / "2.4.0", 0o775))):
                with self.subTest(case):
                    (target / "antidote.zsh").write_text("# fixture\n", encoding="utf-8")
                    link.unlink()
                    link.symlink_to(target, target_is_directory=True)
                    with process_umask(0o002):
                        output = run_zsh_sync(home)
                    self.assertEqual((mode_of(installs), mode_of(other), mode_of(other.parent), mode_of(install),
                                      mode_of(target)), (0o775,) * 5, case)
                    self.assertIn("antidote (~/.local/share/antidote) does not point to mise's antidote 2.4.0", output)

    def test_sync_never_touches_directories_outside_home_including_symlinks(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-outside-") as raw:
            root = Path(raw).resolve()
            # Case 1: symlinks inside the antidote home and at ~/.docker/completions pointing outside HOME.
            outside_bundle = make_dir(root / "outside-bundle", 0o775)
            outside_nested = make_dir(outside_bundle / "nested", 0o777)
            outside_docker = make_dir(root / "outside-docker", 0o775)
            sibling = make_dir(root / "sibling-outside", 0o775)

            home = make_dir(root / "home", 0o755)
            antidote = make_antidote(home, 0o775)
            bundles = make_dir(bundle_home(home), 0o775)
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

            for directory in (antidote, bundles, in_home_bundle):
                self.assert_not_group_or_other_writable(directory)
            self.assertTrue(bundle_link.is_symlink())
            self.assertTrue(broken_link.is_symlink())
            self.assertTrue(docker_link.is_symlink())
            self.assertEqual(mode_of(outside_bundle), 0o775, "sync followed symlink in the antidote home outside HOME")
            self.assertEqual(mode_of(outside_nested), 0o777, "sync walked symlinked directory outside HOME")
            self.assertEqual(mode_of(outside_docker), 0o775, "sync followed ~/.docker/completions symlink outside HOME")
            self.assertEqual(mode_of(sibling), 0o775, "sync touched unrelated directory outside HOME")

            # Case 2: ~/.antidote and the antidote home are symlinks pointing outside HOME.
            outside_antidote = make_dir(root / "outside-antidote", 0o775)
            (outside_antidote / "antidote.zsh").write_text("# outside\n", encoding="utf-8")
            outside_antidote_functions = make_dir(outside_antidote / "functions", 0o775)
            outside_bundles = make_dir(root / "outside-bundles", 0o775)
            outside_antidote_bundle = make_dir(outside_bundles / "github.com/pkg", 0o775)
            os.chmod(outside_bundles / "github.com", 0o775)

            home_linked = make_dir(root / "home-linked-antidote", 0o755)
            antidote_link = home_linked / ".antidote"
            antidote_link.symlink_to(outside_antidote, target_is_directory=True)
            bundles_link = bundle_home(home_linked)
            make_dir(bundles_link.parent, 0o755)
            bundles_link.symlink_to(outside_bundles, target_is_directory=True)
            make_dir(home_linked / ".docker", 0o755)
            real_docker_completions = make_dir(home_linked / ".docker/completions", 0o775)

            with process_umask(0o002):
                run_zsh_sync(home_linked)

            self.assert_not_group_or_other_writable(real_docker_completions)
            self.assertTrue(antidote_link.is_symlink())
            self.assertTrue(bundles_link.is_symlink())
            self.assertEqual(mode_of(outside_antidote), 0o775, "sync followed ~/.antidote symlink outside HOME")
            self.assertEqual(mode_of(outside_antidote_functions), 0o775, "sync descended through ~/.antidote symlink")
            self.assertEqual(mode_of(outside_bundles), 0o775, "sync followed the antidote home symlink outside HOME")
            self.assertEqual(
                mode_of(outside_antidote_bundle),
                0o775,
                "sync descended through the antidote home symlink outside HOME",
            )

    def test_cli_install_under_umask_002_hardens_tree_and_satisfies_compaudit(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-cli-") as raw:
            root = Path(raw).resolve()
            outside = make_dir(root / "outside", 0o775)
            home = make_dir(root / "home", 0o755)
            antidote = make_antidote(home, 0o775)
            antidote_functions = antidote / "functions"
            (antidote_functions / "antidote").write_text("# fixture\n", encoding="utf-8")
            bundles = make_dir(bundle_home(home), 0o775)
            github = make_dir(bundles / "github.com", 0o775)
            completions_src = make_dir(github / "zsh-users/zsh-completions/src", 0o777)
            for parent in (github / "zsh-users", github / "zsh-users/zsh-completions"):
                os.chmod(parent, 0o775)
            (completions_src / "_demo").write_text("#compdef demo\n", encoding="utf-8")
            git_plugin = make_dir(github / "ohmyzsh/ohmyzsh/plugins/git", 0o775)
            for parent in (github / "ohmyzsh", github / "ohmyzsh/ohmyzsh", github / "ohmyzsh/ohmyzsh/plugins"):
                os.chmod(parent, 0o775)
            (git_plugin / "_gitdemo").write_text("#compdef gitdemo\n", encoding="utf-8")
            (bundles / "ext-link").symlink_to(outside, target_is_directory=True)
            make_dir(home / ".docker", 0o755)
            docker_completions = make_dir(home / ".docker/completions", 0o775)
            (docker_completions / "_docker").write_text("#compdef docker\n", encoding="utf-8")

            fpath_dirs = [antidote_functions, completions_src, git_plugin, docker_completions]
            if shutil.which("zsh"):
                before = run_compaudit(fpath_dirs)
                self.assertNotEqual(
                    before.returncode,
                    0,
                    "fixture should be flagged by compaudit before zsh sync",
                )

            base_cmd = [
                str(ROOT / "installer/sync"),
                "install",
                "--yes",
                "--skip-dependency-install",
                "--components",
                "zsh",
                "--home",
                str(home),
            ]
            env = go_installer.wrapper_env(clean_cli_env(home))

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
            self.assertEqual(mode_of(antidote), 0o775, "CLI --dry-run modified ~/.antidote")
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

            for directory in (*real_directories_under(antidote), *real_directories_under(bundles), docker_completions):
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
