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
from collections.abc import Iterator
from datetime import datetime
from pathlib import Path
from typing import Any
from unittest.mock import patch

from bootstrap import BACKUP_ROOT, KEEP_RUNS, BootstrapApp, BootstrapError, prune_backups, run_backup_dir

REPO = Path(__file__).resolve().parents[1]
MANIFEST = tomllib.loads((REPO / "config/bootstrap.toml").read_text())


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
            self.assertEqual((home / POSTING).read_bytes(), (REPO / "posting/.config/posting/config.yaml").read_bytes())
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


if __name__ == "__main__":
    unittest.main()
