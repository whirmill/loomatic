#!/usr/bin/env python3
"""Bootstrap backups: one run directory under ~/.local/state/loomatic/backups, created only when needed,
and retention of the 10 most recent runs that never reaches outside the root. Temporary homes."""
from __future__ import annotations

import contextlib
import io
import os
import shutil
import tempfile
import tomllib
import unittest
from collections.abc import Iterable, Iterator
from datetime import datetime
from pathlib import Path
from typing import Any
from unittest.mock import patch

from bootstrap import BACKUP_ROOT, KEEP_RUNS, BootstrapApp, BootstrapError, prune_backups, run_backup_dir
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())


@contextlib.contextmanager
def watch_replacement(target: Path) -> Iterator[tuple[list[bool], list[Path]]]:
    """Record, for each os.replace onto target, whether target existed just before it, and every
    shutil.move away from target: a never-absent replacement has only the first, all True."""
    present: list[bool] = []
    moved: list[Path] = []
    real_replace, real_move = os.replace, shutil.move

    def replace(source: Any, destination: Any, **kwargs: Any) -> None:
        if Path(destination) == target:
            present.append(target.exists())
        real_replace(source, destination, **kwargs)

    def move(source: Any, destination: Any, *args: Any, **kwargs: Any) -> Any:
        if Path(source) == target:
            moved.append(Path(source))
        return real_move(source, destination, *args, **kwargs)

    with patch("os.replace", replace), patch("shutil.move", move):
        yield present, moved


def runs(home: Path, count: int) -> list[Path]:
    """`count` run directories, oldest first, each holding a file."""
    paths = []
    for index in range(count):
        run = home / BACKUP_ROOT / f"202611{index + 1:02d}-120000"
        (run / ".config").mkdir(parents=True)
        (run / ".config/old.toml").write_text(f"{index}\n")
        paths.append(run)
    return paths


class BackupDirectoryTests(unittest.TestCase):
    def test_run_directory_is_timestamped_under_the_state_root(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            now = datetime(2026, 11, 27, 9, 5, 7)
            first = run_backup_dir(home, now)
            self.assertEqual(first, home / ".local/state/loomatic/backups/20261127-090507")
            self.assertFalse(first.exists())  # named, not created
            self.assertEqual(run_backup_dir(home, now, "codex").name, "20261127-090507-codex")
            first.mkdir(parents=True)
            self.assertEqual(run_backup_dir(home, now).name, "20261127-090507-2")
            with self.assertRaises(ValueError):
                run_backup_dir(home, now, "../escape")

    def test_eleven_runs_keep_the_ten_most_recent_and_nothing_outside(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw)
            home = base / "home"
            outside = base / "outside"
            (outside / "keep").mkdir(parents=True)
            (outside / "keep/file").write_text("precious\n")
            paths = runs(home, KEEP_RUNS + 1)
            # The oldest run links out of the root: removing the run must leave the target alone.
            (paths[0] / "link").symlink_to(outside / "keep")
            root = home / BACKUP_ROOT
            # Entries that are not run directories stay, even when older by name.
            (root / "20200101-000000-alias").symlink_to(outside)
            (root / "notes.txt").write_text("mine\n")
            (root / "manual").mkdir()
            (home / ".dotfiles-prestow-20261101").mkdir()  # legacy, outside the root
            lines: list[str] = []
            removed = prune_backups(home, log=lines.append)
            self.assertEqual(removed, [paths[0].name])
            self.assertEqual(sorted(p.name for p in root.iterdir() if p.is_dir() and not p.is_symlink()),
                             sorted([*(p.name for p in paths[1:]), "manual"]))
            self.assertEqual((outside / "keep/file").read_text(), "precious\n")
            self.assertTrue((root / "20200101-000000-alias").is_symlink())
            self.assertTrue((root / "notes.txt").is_file())
            self.assertTrue((home / ".dotfiles-prestow-20261101").is_dir())
            self.assertEqual(len(lines), 1, lines)
            self.assertIn(f"Removed 1 old backup run(s) from {root}, keeping the 10 most recent: {paths[0].name}", lines[0])
            # Ten runs: nothing more to remove, and nothing said.
            lines.clear()
            self.assertEqual(prune_backups(home, log=lines.append), [])
            self.assertEqual(lines, [])

    def test_dry_run_names_without_removing_and_the_current_run_is_kept(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            paths = runs(home, KEEP_RUNS + 2)
            lines: list[str] = []
            self.assertEqual(prune_backups(home, dry_run=True, log=lines.append), [p.name for p in paths[:2]])
            self.assertTrue(all(p.is_dir() for p in paths))
            self.assertTrue(lines[0].startswith("Would remove 2 old backup run(s)"), lines)
            self.assertEqual(prune_backups(home, current=paths[0], log=lines.append), [paths[1].name])
            self.assertTrue(paths[0].is_dir())

    def test_a_symlinked_root_is_never_pruned(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw)
            elsewhere = base / "elsewhere"
            runs(elsewhere, KEEP_RUNS + 3)
            home = base / "home"
            (home / BACKUP_ROOT).parent.mkdir(parents=True)
            (home / BACKUP_ROOT).symlink_to(elsewhere / BACKUP_ROOT)
            lines: list[str] = []
            self.assertEqual(prune_backups(home, log=lines.append), [])
            self.assertEqual(len(os.listdir(elsewhere / BACKUP_ROOT)), KEEP_RUNS + 3)
            self.assertIn("not a real directory", lines[0])
            self.assertEqual(prune_backups(base / "absent", log=lines.append), [])  # no root: silent


# A single-file sync component; its install also writes its opt-in marker under .local.
POSTING = ".config/posting/config.yaml"


class InstallBackupTests(unittest.TestCase):
    def install(self, home: Path, *, dry_run: bool = False) -> tuple[BootstrapApp, str]:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            app.apply_install(components=["posting"], dependencies=[], skip_dependency_install=True, deps_only=False)
        return app, output.getvalue()

    def test_nothing_backed_up_creates_no_directory(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            app, _ = self.install(home)
            self.assertTrue((home / POSTING).is_file())
            self.assertFalse(app.backup_dir.exists())
            self.assertFalse((home / BACKUP_ROOT).exists())
            self.assertEqual(sorted(p.name for p in home.iterdir()), [".config", ".local"])

    def test_a_conflict_is_copied_into_this_runs_directory_mirroring_the_home(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            (home / POSTING).parent.mkdir(parents=True)
            (home / POSTING).write_text("# local\n")
            (home / POSTING).chmod(0o640)
            _, preview = self.install(home, dry_run=True)
            self.assertIn(f"to {home / BACKUP_ROOT}/", preview)
            self.assertFalse((home / BACKUP_ROOT).exists())
            # The live file stays until one rename replaces it.
            with watch_replacement(home / POSTING) as (present, moved):
                app, output = self.install(home)
            self.assertEqual((present, moved), ([True], []))
            self.assertEqual((home / POSTING).read_bytes(), (REPO / "dotfiles/posting/.config/posting/config.yaml").read_bytes())
            self.assertEqual(app.backup_dir.parent, home / BACKUP_ROOT)
            self.assertEqual((app.backup_dir / POSTING).read_text(), "# local\n")
            self.assertEqual((app.backup_dir / POSTING).stat().st_mode & 0o777, 0o640)
            self.assertIn(f"Backing up {home / POSTING} to {app.backup_dir / POSTING}", output)
            self.assertFalse(list(home.glob(".dotfiles-*")))

    def test_a_successful_install_prunes_and_a_failed_one_does_not(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            paths = runs(home, KEEP_RUNS + 1)
            app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
            with patch.object(app, "_apply_install", side_effect=BootstrapError("boom")), \
                    contextlib.redirect_stdout(io.StringIO()), self.assertRaises(BootstrapError):
                app.apply_install(components=["posting"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertTrue(all(p.is_dir() for p in paths))
            (home / POSTING).parent.mkdir(parents=True)
            (home / POSTING).write_text("# local\n")
            app, output = self.install(home)
            self.assertFalse(paths[0].exists())
            self.assertTrue(all(p.is_dir() for p in paths[2:]))
            # This run's directory is the newest and counts toward the ten.
            self.assertFalse(paths[1].exists())
            self.assertTrue(app.backup_dir.is_dir())
            self.assertIn(f"Removed 2 old backup run(s) from {home / BACKUP_ROOT}", output)


def snapshot_tree(root: Path) -> dict[str, tuple[str, bytes | str | None]]:
    """Snapshot every path under *root* without following symlinks."""
    state: dict[str, tuple[str, bytes | str | None]] = {}
    if not root.exists():
        return state
    for path in sorted(root.rglob("*"), key=lambda item: item.as_posix()):
        relative = path.relative_to(root).as_posix()
        if path.is_symlink():
            state[relative] = ("symlink", os.readlink(path))
        elif path.is_dir():
            state[relative] = ("dir", None)
        else:
            state[relative] = ("file", path.read_bytes())
    return state


def assert_logged_moved_to_backup(
    case: unittest.TestCase, output: str, paths: Iterable[Path], backup_dir: Path
) -> None:
    """Assert each removed path has a log line stating it moved to the backup (not plain deletion)."""
    lines = output.splitlines()
    for path in paths:
        matching = [line for line in lines if str(path) in line]
        case.assertTrue(matching, f"no log line mentioned removed unmanaged path {path}:\n{output}")
        case.assertTrue(
            any("mov" in line.lower() and ("backup" in line.lower() or str(backup_dir) in line) for line in matching),
            f"log lines for {path} did not say it moved to the backup: {matching!r}",
        )
        plain_remove = [
            line
            for line in matching
            if "removing unmanaged path" in line.lower()
            and "backup" not in line.lower()
            and str(backup_dir) not in line
        ]
        case.assertEqual(plain_remove, [], f"plain deletion log line remained for {path}: {plain_remove!r}")


class SyncedDirectoryRemovalBackupTests(unittest.TestCase):
    def build_fixture(
        self,
        root: Path,
        *,
        exclude: list[str] | None = None,
        extra_components: dict[str, Any] | None = None,
    ) -> tuple[Path, Path, dict[str, Any], Path, Path]:
        """Create a temporary repo and home with a fake delete=true synced directory component."""
        repo = root / "repo"
        home = root / "home"
        outside = root / "outside"
        source = repo / "editor/.config/editor"
        target = home / ".config/editor"

        (source / "lua/managed").mkdir(parents=True)
        (source / "init.lua").write_bytes(b"-- managed init\n")
        (source / "lua/managed/core.lua").write_bytes(b"return { managed = true }\n")

        (target / "plugins").mkdir(parents=True)
        (target / "lua/custom/nested").mkdir(parents=True)
        (target / "local").mkdir(parents=True)
        (target / "init.lua").write_bytes(b"-- previous init\n")
        (target / "unmanaged.lua").write_bytes(b"-- user top-level config\n")
        (target / "plugins/oil.lua").write_bytes(b"return { 'stevearc/oil.nvim' }\n")
        (target / "lua/custom/opencode.lua").write_bytes(b"return { 'opencode' }\n")
        (target / "lua/custom/nested/fff.lua").write_bytes(b"return { 'fff' }\n")
        (target / "local/machine.lua").write_bytes(b"-- excluded machine-local config\n")

        outside.mkdir(parents=True)
        (outside / "secret.lua").write_bytes(b"-- external target, must stay untouched\n")
        (target / "external-link.lua").symlink_to(outside / "secret.lua")

        (home / ".config/other").mkdir(parents=True)
        (home / ".config/other/untouched.txt").write_bytes(b"sibling config outside the plan\n")
        (home / ".unrelated.txt").write_bytes(b"home root file outside the plan\n")

        manifest: dict[str, Any] = {
            "components": {
                "editor": {
                    "kind": "sync",
                    "sync_roots": [
                        {
                            "source": "editor/.config/editor",
                            "target": "~/.config/editor",
                            "type": "dir",
                            "delete": True,
                            "exclude": list(exclude or []),
                        }
                    ],
                },
                **(extra_components or {}),
            }
        }
        return repo, home, manifest, target, outside

    def test_unmanaged_file_and_subdirectory_are_backed_up_with_home_relative_layout(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            repo, home, manifest, target, outside = self.build_fixture(Path(raw), exclude=["local/***"])
            moved_from_target: list[Path] = []
            real_move = shutil.move

            def watch_move(source: Any, destination: Any, *args: Any, **kwargs: Any) -> Any:
                source_path = Path(source)
                if source_path == target or target in source_path.parents:
                    moved_from_target.append(source_path)
                return real_move(source, destination, *args, **kwargs)

            app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
            output = io.StringIO()
            with patch("shutil.move", watch_move), contextlib.redirect_stdout(output):
                app.apply_install(
                    components=["editor"],
                    dependencies=[],
                    skip_dependency_install=True,
                    deps_only=False,
                )

            # Live target matches the managed source plus excluded paths; unmanaged paths are gone.
            self.assertEqual((target / "init.lua").read_bytes(), b"-- managed init\n")
            self.assertEqual((target / "lua/managed/core.lua").read_bytes(), b"return { managed = true }\n")
            self.assertEqual((target / "local/machine.lua").read_bytes(), b"-- excluded machine-local config\n")
            for removed in (
                target / "unmanaged.lua",
                target / "plugins",
                target / "lua/custom",
                target / "external-link.lua",
            ):
                self.assertFalse(removed.exists() or removed.is_symlink(), f"unmanaged path survived sync: {removed}")

            # Nothing outside the sync plan was modified or backed up.
            self.assertEqual((home / ".config/other/untouched.txt").read_bytes(), b"sibling config outside the plan\n")
            self.assertEqual((home / ".unrelated.txt").read_bytes(), b"home root file outside the plan\n")
            self.assertEqual((outside / "secret.lua").read_bytes(), b"-- external target, must stay untouched\n")

            # Every removed unmanaged path is copied into the run's backup directory with home-relative layout.
            self.assertEqual(app.backup_dir.parent, home / BACKUP_ROOT)
            self.assertTrue(app.backup_dir.is_dir(), f"run backup directory was not created: {app.backup_dir}")
            backed_up = app.backup_dir / ".config/editor"
            self.assertEqual((backed_up / "unmanaged.lua").read_bytes(), b"-- user top-level config\n")
            self.assertEqual((backed_up / "plugins/oil.lua").read_bytes(), b"return { 'stevearc/oil.nvim' }\n")
            self.assertEqual((backed_up / "lua/custom/opencode.lua").read_bytes(), b"return { 'opencode' }\n")
            self.assertEqual((backed_up / "lua/custom/nested/fff.lua").read_bytes(), b"return { 'fff' }\n")
            self.assertTrue((backed_up / "external-link.lua").is_symlink())
            self.assertEqual(os.readlink(backed_up / "external-link.lua"), str(outside / "secret.lua"))

            # Excluded and outside paths are not backed up, and no .1 collision duplicates were created.
            self.assertFalse((backed_up / "local").exists())
            self.assertFalse((app.backup_dir / ".config/other").exists())
            self.assertFalse((app.backup_dir / ".unrelated.txt").exists())
            collision_copies = [p for p in backed_up.rglob("*") if p.name.endswith(".1")]
            self.assertEqual(collision_copies, [], f"unexpected duplicate collision backups: {collision_copies!r}")

            # Live target paths were copied (not moved out before the root swap).
            self.assertEqual(moved_from_target, [], f"sync mutated live target via shutil.move: {moved_from_target!r}")

            # Log lines report moving the unmanaged paths to the backup.
            assert_logged_moved_to_backup(
                self,
                output.getvalue(),
                (target / "unmanaged.lua", target / "plugins", target / "lua/custom", target / "external-link.lua"),
                app.backup_dir,
            )

            # A repeat sync with no remaining unmanaged paths creates no new backup directory.
            repeat = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
            with contextlib.redirect_stdout(io.StringIO()):
                repeat.apply_install(
                    components=["editor"],
                    dependencies=[],
                    skip_dependency_install=True,
                    deps_only=False,
                )
            self.assertFalse(repeat.backup_dir.exists(), "clean repeat sync created an empty backup directory")

    def test_dry_run_synced_directory_removes_and_copies_nothing(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            repo, home, manifest, target, outside = self.build_fixture(Path(raw), exclude=["local/***"])
            before_home = snapshot_tree(home)
            before_outside = snapshot_tree(outside)

            app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=True)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.apply_install(
                    components=["editor"],
                    dependencies=[],
                    skip_dependency_install=True,
                    deps_only=False,
                )

            self.assertFalse(app.backup_dir.exists(), "dry run created a run backup directory")
            self.assertFalse((home / BACKUP_ROOT).exists(), "dry run created the backup root")
            self.assertEqual(snapshot_tree(home), before_home, "dry run modified the home directory")
            self.assertEqual(snapshot_tree(outside), before_outside, "dry run modified files outside home")
            assert_logged_moved_to_backup(
                self,
                output.getvalue(),
                (target / "unmanaged.lua", target / "plugins", target / "lua/custom", target / "external-link.lua"),
                app.backup_dir,
            )

    def test_a_failed_install_keeps_the_backups_of_the_unmanaged_paths_it_removed(self) -> None:
        # No rollback (#171, 8b): what a run moved out of a synced directory stays in its backup when a later
        # component fails, so nothing is lost.
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            (root / "repo").mkdir(parents=True)
            (root / "repo/later.conf").write_bytes(b"later=1\n")
            repo, home, manifest, target, outside = self.build_fixture(
                root,
                exclude=["local/***"],
                extra_components={
                    "later": {
                        "kind": "sync",
                        "sync_roots": [{"source": "later.conf", "target": "~/.config/later.conf", "type": "file"}],
                    }
                },
            )
            app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
            real_sync_component = app.sync_component
            verified_backup_before_failure = False

            def fail_on_later(name: str) -> None:
                nonlocal verified_backup_before_failure
                if name == "later":
                    self.assertFalse((target / "unmanaged.lua").exists())
                    self.assertFalse((target / "plugins").exists())
                    self.assertFalse((target / "lua/custom").exists())
                    backed_up = app.backup_dir / ".config/editor"
                    self.assertTrue(
                        (backed_up / "unmanaged.lua").is_file(),
                        f"unmanaged file was not backed up before later failure: {backed_up / 'unmanaged.lua'}",
                    )
                    self.assertEqual((backed_up / "unmanaged.lua").read_bytes(), b"-- user top-level config\n")
                    self.assertTrue(
                        (backed_up / "plugins/oil.lua").is_file(),
                        f"unmanaged subdirectory file was not backed up before later failure: {backed_up / 'plugins/oil.lua'}",
                    )
                    self.assertEqual(
                        (backed_up / "plugins/oil.lua").read_bytes(), b"return { 'stevearc/oil.nvim' }\n"
                    )
                    self.assertEqual(
                        (backed_up / "lua/custom/opencode.lua").read_bytes(), b"return { 'opencode' }\n"
                    )
                    self.assertEqual(
                        (backed_up / "lua/custom/nested/fff.lua").read_bytes(), b"return { 'fff' }\n"
                    )
                    verified_backup_before_failure = True
                    raise OSError("injected later component failure")
                real_sync_component(name)

            app.sync_component = fail_on_later  # type: ignore[method-assign]
            output = io.StringIO()
            with contextlib.redirect_stdout(output), self.assertRaisesRegex(
                OSError, "injected later component failure"
            ):
                app.apply_install(
                    components=["editor", "later"],
                    dependencies=[],
                    skip_dependency_install=True,
                    deps_only=False,
                )

            self.assertTrue(verified_backup_before_failure)
            # One line says how to recover: nothing rolled back, where the backups are, rerun the install.
            self.assertIn(
                "[bootstrap] The install did not finish: the files it already synced were not rolled back; the "
                f"replaced files are backed up in {app.backup_dir}; fix the error and rerun installer/sync.py install\n",
                output.getvalue(),
            )
            backed_up = app.backup_dir / ".config/editor"
            self.assertTrue((backed_up / "unmanaged.lua").is_file(), "the failed install removed its backup")
            self.assertEqual((backed_up / "unmanaged.lua").read_bytes(), b"-- user top-level config\n")
            self.assertEqual((backed_up / "plugins/oil.lua").read_bytes(), b"return { 'stevearc/oil.nvim' }\n")
            self.assertEqual((backed_up / "lua/custom/opencode.lua").read_bytes(), b"return { 'opencode' }\n")
            self.assertEqual((backed_up / "lua/custom/nested/fff.lua").read_bytes(), b"return { 'fff' }\n")
            self.assertEqual(os.readlink(backed_up / "external-link.lua"), str(outside / "secret.lua"))
            # The excluded machine-local path and everything outside the plan are untouched.
            self.assertEqual((target / "local/machine.lua").read_bytes(), b"-- excluded machine-local config\n")
            self.assertFalse((home / ".config/later.conf").exists())
            self.assertEqual((home / ".config/other/untouched.txt").read_bytes(), b"sibling config outside the plan\n")
            self.assertEqual((home / ".unrelated.txt").read_bytes(), b"home root file outside the plan\n")
            self.assertEqual((outside / "secret.lua").read_bytes(), b"-- external target, must stay untouched\n")


if __name__ == "__main__":
    unittest.main()
