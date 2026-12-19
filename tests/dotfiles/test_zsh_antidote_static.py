#!/usr/bin/env python3
"""antidote's static bundle refresh during zsh bootstrap (issue #49, antidote since #256).

`antidote load` rebuilds ~/.zsh_plugins.zsh only when ~/.zsh_plugins.txt is newer, and the sync copies the list with
its checkout's mtime. So when the zsh component's sync changes (or creates) ~/.zsh_plugins.txt, the install moves
~/.zsh_plugins.zsh and ~/.zsh_plugins.zsh.zwc into the run's backup directory (home-relative layout) and antidote
rebuilds the bundle at the next shell. An unchanged list leaves it, a dry run touches nothing, and another component
leaves it. Hermetic: temporary homes only; each install is the Go installer's configuration-only sync from the
checkout (#311: loomatic_testkit.go_installer; skipped without the pinned Go).
"""
from __future__ import annotations

import shutil
import tempfile
import tomllib
import unittest
from pathlib import Path

from loomatic_testkit import go_installer

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text(encoding="utf-8"))
PLUGINS = REPO / "dotfiles/zsh/.zsh_plugins.txt"
# The install's backups, one directory per run that backs something up (tools/installer/internal/paths).
BACKUP_ROOT = Path(".local/state/loomatic/backups")
FAKE_ZWC = b"\x07\x06\x05\x04fake-antidote-zwc"
STATIC = 'source "$HOME/.cache/antidote/github.com/ohmyzsh/ohmyzsh/plugins/tmux/tmux.plugin.zsh"\n'


def seed_zsh_home(home: Path, *, plugins_text: str | None = None, include_plugins: bool = True,
                  zshrc_text: str | None = None) -> None:
    """Populate a temporary home with the managed zsh files, optionally a former or no plugin list."""
    sources = [sync_root["source"] for sync_root in MANIFEST["components"]["zsh"]["sync_roots"]]
    assert "dotfiles/zsh/.zsh_plugins.txt" in sources, sources
    for sync_root in MANIFEST["components"]["zsh"]["sync_roots"]:
        target = Path(sync_root["target"].replace("~", str(home), 1))
        if target == home / ".zsh_plugins.txt" and not include_plugins:
            continue
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPO / sync_root["source"], target)
    if plugins_text is not None:
        (home / ".zsh_plugins.txt").write_text(plugins_text, encoding="utf-8")
    if zshrc_text is not None:
        (home / ".zshrc").write_text(zshrc_text, encoding="utf-8")


def write_static(home: Path, *, with_zwc: bool = True) -> tuple[Path, Path]:
    """Write a fake static bundle ~/.zsh_plugins.zsh (and optionally its .zwc) into home."""
    static, zwc = home / ".zsh_plugins.zsh", home / ".zsh_plugins.zsh.zwc"
    static.write_text(STATIC, encoding="utf-8")
    if with_zwc:
        zwc.write_bytes(FAKE_ZWC)
    return static, zwc


class Run:
    """One install's backup directory (the run's own, the newest under BACKUP_ROOT; a path that does not exist when
    the run backed nothing up) and its output."""

    def __init__(self, home: Path, before: set[Path], output: str) -> None:
        created = sorted(set((home / BACKUP_ROOT).glob("*")) - before) if (home / BACKUP_ROOT).is_dir() else []
        self.backup_dir = created[-1] if created else home / BACKUP_ROOT / "(none)"
        self.output = output


class AntidoteStaticRefreshTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        go_installer.require_go()

    def install(self, home: Path, *, components: list[str] | None = None, dry_run: bool = False) -> tuple[Run, str]:
        before = set((home / BACKUP_ROOT).glob("*")) if (home / BACKUP_ROOT).is_dir() else set()
        args = ["install", "--yes", "--skip-dependency-install", "--home", str(home), "--components",
                ",".join(["zsh"] if components is None else components)]
        result = go_installer.run(*args, *(["--dry-run"] if dry_run else []))
        run = Run(home, before, result.stdout)
        return run, run.output

    def test_plugins_change_moves_static_bundle_to_backup(self) -> None:
        for with_zwc in (True, False):
            with self.subTest(with_zwc=with_zwc), tempfile.TemporaryDirectory(prefix="zsh-antidote-change-") as raw:
                home = Path(raw)
                old_plugins = "ohmyzsh/ohmyzsh path:plugins/tmux\n"
                seed_zsh_home(home, plugins_text=old_plugins)
                static, zwc = write_static(home, with_zwc=with_zwc)

                app, output = self.install(home)

                self.assertEqual((home / ".zsh_plugins.txt").read_bytes(), PLUGINS.read_bytes())
                self.assertEqual((app.backup_dir / ".zsh_plugins.txt").read_text(encoding="utf-8"), old_plugins)
                self.assertFalse(static.exists(), "a changed ~/.zsh_plugins.txt must move ~/.zsh_plugins.zsh aside")
                self.assertFalse(zwc.exists())
                self.assertEqual(app.backup_dir.parent, home / BACKUP_ROOT)
                self.assertEqual((app.backup_dir / ".zsh_plugins.zsh").read_text(encoding="utf-8"), STATIC)
                self.assertEqual((app.backup_dir / ".zsh_plugins.zsh.zwc").exists(), with_zwc)
                if with_zwc:
                    self.assertEqual((app.backup_dir / ".zsh_plugins.zsh.zwc").read_bytes(), FAKE_ZWC)
                self.assertIn("Refreshing antidote's static bundle", output)

    def test_plugins_creation_moves_existing_static_bundle_to_backup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-new-") as raw:
            home = Path(raw)
            seed_zsh_home(home, include_plugins=False)
            static, zwc = write_static(home)

            app, _ = self.install(home)

            self.assertEqual((home / ".zsh_plugins.txt").read_bytes(), PLUGINS.read_bytes())
            self.assertFalse(static.exists(), "installing ~/.zsh_plugins.txt must move an existing static bundle aside")
            self.assertFalse(zwc.exists())
            self.assertEqual((app.backup_dir / ".zsh_plugins.zsh").read_text(encoding="utf-8"), STATIC)
            self.assertEqual((app.backup_dir / ".zsh_plugins.zsh.zwc").read_bytes(), FAKE_ZWC)

    def test_static_bundle_is_left_alone_when_plugins_are_unchanged(self) -> None:
        # Even when ~/.zshrc changes: only the plugin list decides what the static bundle holds.
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-current-") as raw:
            home = Path(raw)
            seed_zsh_home(home, zshrc_text="# previous managed zshrc\n")
            static, zwc = write_static(home)

            app, _ = self.install(home)

            self.assertEqual((home / ".zshrc").read_bytes(), (REPO / "dotfiles/zsh/.zshrc").read_bytes())
            self.assertTrue(static.is_file() and zwc.is_file(), "an unchanged list must leave the static bundle")
            self.assertEqual(static.read_text(encoding="utf-8"), STATIC)
            self.assertEqual(zwc.read_bytes(), FAKE_ZWC)
            self.assertFalse((app.backup_dir / ".zsh_plugins.zsh").exists())

        with tempfile.TemporaryDirectory(prefix="zsh-antidote-same-") as raw:
            home = Path(raw)
            seed_zsh_home(home)
            static, zwc = write_static(home)

            app, _ = self.install(home)

            self.assertTrue(static.is_file() and zwc.is_file(), "an unchanged list must leave the static bundle")
            self.assertEqual(static.read_text(encoding="utf-8"), STATIC)
            self.assertEqual(zwc.read_bytes(), FAKE_ZWC)
            self.assertFalse(app.backup_dir.exists(), "no backup directory should be created when nothing is moved")
            self.assertFalse((home / BACKUP_ROOT).exists())

    def test_dry_run_touches_nothing_before_a_real_run_moves_it(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-dry-") as raw:
            home = Path(raw)
            old_plugins = "ohmyzsh/ohmyzsh path:plugins/tmux\n"
            seed_zsh_home(home, plugins_text=old_plugins)
            static, zwc = write_static(home)

            dry_app, _ = self.install(home, dry_run=True)

            self.assertEqual(static.read_text(encoding="utf-8"), STATIC, "dry run must leave ~/.zsh_plugins.zsh")
            self.assertEqual(zwc.read_bytes(), FAKE_ZWC, "dry run must leave ~/.zsh_plugins.zsh.zwc")
            self.assertEqual((home / ".zsh_plugins.txt").read_text(encoding="utf-8"), old_plugins)
            self.assertFalse(dry_app.backup_dir.exists(), "dry run must not create a backup directory")
            self.assertFalse((home / BACKUP_ROOT).exists(), "dry run must not create the backup root")

            real_app, _ = self.install(home, dry_run=False)

            self.assertFalse(static.exists(), "real install after dry run must move ~/.zsh_plugins.zsh")
            self.assertFalse(zwc.exists(), "real install after dry run must move ~/.zsh_plugins.zsh.zwc")
            self.assertEqual((real_app.backup_dir / ".zsh_plugins.zsh").read_text(encoding="utf-8"), STATIC)
            self.assertEqual((real_app.backup_dir / ".zsh_plugins.zsh.zwc").read_bytes(), FAKE_ZWC)

    def test_unrelated_component_leaves_static_bundle_alone(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-other-") as raw:
            home = Path(raw)
            (home / ".zsh_plugins.txt").write_text("ohmyzsh/ohmyzsh path:plugins/tmux\n", encoding="utf-8")
            static, zwc = write_static(home)

            app, _ = self.install(home, components=["posting"])

            self.assertTrue(static.is_file() and zwc.is_file(), "another component must leave the static bundle")
            self.assertEqual(static.read_text(encoding="utf-8"), STATIC)
            self.assertEqual(zwc.read_bytes(), FAKE_ZWC)
            self.assertFalse(app.backup_dir.exists())


if __name__ == "__main__":
    unittest.main()
