#!/usr/bin/env python3
"""Antigen cache refresh during zsh bootstrap (issue #49).

When the zsh component's sync changes ~/.zshrc, or when an existing ~/.antigen/init.zsh records
bundles that the managed dotfiles/zsh/.zshrc no longer bundles, the install moves ~/.antigen/init.zsh and
~/.antigen/init.zsh.zwc into the run's backup directory (home-relative layout) so Antigen rebuilds
the cache at the next shell. A matching cache is left alone when ~/.zshrc is unchanged, and a dry
run touches nothing. Hermetic: temporary homes only.
"""
from __future__ import annotations

import contextlib
import io
import re
import shutil
import tempfile
import tomllib
import unittest
from pathlib import Path

from bootstrap import BACKUP_ROOT, BootstrapApp

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text(encoding="utf-8"))
ANTIGEN_DIRECTIVE = re.compile(r"^\s*antigen\s+(use|bundle|theme)\s+([^\s#]+)")
FAKE_ZWC = b"\x07\x06\x05\x04fake-antigen-zwc"


def managed_antigen_directives() -> list[tuple[str, str]]:
    """Active `antigen use|bundle|theme` directives in the managed dotfiles/zsh/.zshrc."""
    directives: list[tuple[str, str]] = []
    for line in (REPO / "dotfiles/zsh/.zshrc").read_text(encoding="utf-8").splitlines():
        match = ANTIGEN_DIRECTIVE.match(line)
        if match:
            directives.append((match.group(1), match.group(2)))
    if not directives:
        raise AssertionError("expected antigen directives in dotfiles/zsh/.zshrc")
    return directives


def render_antigen_cache(home: Path, *, extra_omz_plugins: tuple[str, ...] = ()) -> str:
    """Render an Antigen v2 init.zsh cache for the managed dotfiles/zsh/.zshrc plus any extra oh-my-zsh plugins."""
    bundles_root = home / ".antigen/bundles"
    sources: list[str] = []
    records: list[str] = []
    zcache_sources: list[str] = []

    def add_omz_plugin(plugin: str) -> None:
        plugin_dir = bundles_root / "robbyrussell/oh-my-zsh/plugins" / plugin
        plugin_file = plugin_dir / f"{plugin}.plugin.zsh"
        sources.append(f"source '{plugin_file}';")
        records.append(f"'https://github.com/robbyrussell/oh-my-zsh.git plugins/{plugin} plugin true'")
        zcache_sources.extend((f"'{plugin_dir}'", f"'{plugin_file}'"))

    for kind, target in managed_antigen_directives():
        if kind == "use" and target == "oh-my-zsh":
            lib_dir = bundles_root / "robbyrussell/oh-my-zsh/lib"
            lib_file = lib_dir / "git.zsh"
            sources.append(f"source '{lib_file}';")
            records.append("'https://github.com/robbyrussell/oh-my-zsh.git lib plugin true'")
            zcache_sources.extend((f"'{lib_dir}'", f"'{lib_file}'"))
        elif kind == "bundle" and "/" not in target:
            add_omz_plugin(target)
        elif kind == "bundle":
            repo_name = target.rsplit("/", 1)[1]
            bundle_dir = bundles_root / target
            plugin_file = bundle_dir / f"{repo_name}.plugin.zsh"
            sources.append(f"source '{plugin_file}';")
            records.append(f"'https://github.com/{target}.git / plugin true'")
            zcache_sources.extend((f"'{bundle_dir}//'", f"'{bundle_dir}///{repo_name}.plugin.zsh'"))
        elif kind == "theme":
            repo_name = target.rsplit("/", 1)[1]
            bundle_dir = bundles_root / target
            theme_file = bundle_dir / f"{repo_name}.zsh-theme.antigen-compat"
            sources.append(f"source '{theme_file}';")
            records.append(f"'https://github.com/{target}.git / theme true'")
            zcache_sources.extend((f"'{bundle_dir}//'", f"'{bundle_dir}///{repo_name}.zsh-theme'"))

    for plugin in extra_omz_plugins:
        add_omz_plugin(plugin)

    lines = [
        "#-- START ZCACHE GENERATED FILE",
        "#-- ANTIGEN v2.2.2",
        *sources,
        "#--- BUNDLES END",
        f"typeset -gaU _ANTIGEN_BUNDLE_RECORD; _ANTIGEN_BUNDLE_RECORD=({' '.join(records)})",
        "typeset -g _ANTIGEN_CACHE_LOADED; _ANTIGEN_CACHE_LOADED=true",
        f"typeset -ga _ZCACHE_BUNDLE_SOURCE; _ZCACHE_BUNDLE_SOURCE=({' '.join(zcache_sources)})",
        "typeset -g _ANTIGEN_CACHE_VERSION; _ANTIGEN_CACHE_VERSION='v2.2.2'",
        "#-- END ZCACHE GENERATED FILE",
        "",
    ]
    return "\n".join(lines)


def seed_zsh_home(home: Path, *, include_zshrc: bool = True, zshrc_text: str | None = None) -> None:
    """Populate a temporary home with the managed zsh files and an offline antigen.zsh stub."""
    for sync_root in MANIFEST["components"]["zsh"]["sync_roots"]:
        source = REPO / sync_root["source"]
        target = Path(sync_root["target"].replace("~", str(home), 1))
        if target == home / ".zshrc" and not include_zshrc:
            continue
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(source, target)
    if zshrc_text is not None:
        (home / ".zshrc").write_text(zshrc_text, encoding="utf-8")
    antigen = home / ".antigen/antigen.zsh"
    antigen.parent.mkdir(parents=True, exist_ok=True)
    antigen.write_text("# offline antigen stub\n", encoding="utf-8")


def write_antigen_cache(home: Path, content: str, *, with_zwc: bool = True) -> tuple[Path, Path]:
    """Write fake ~/.antigen/init.zsh (and optionally init.zsh.zwc) into home."""
    cache = home / ".antigen/init.zsh"
    zwc = home / ".antigen/init.zsh.zwc"
    cache.parent.mkdir(parents=True, exist_ok=True)
    cache.write_text(content, encoding="utf-8")
    if with_zwc:
        zwc.write_bytes(FAKE_ZWC)
    return cache, zwc


class AntigenCacheRefreshTests(unittest.TestCase):
    def install(self, home: Path, *, components: list[str] | None = None, dry_run: bool = False) -> tuple[BootstrapApp, str]:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            app.apply_install(
                components=["zsh"] if components is None else components,
                dependencies=[],
                skip_dependency_install=True,
                deps_only=False,
            )
        return app, output.getvalue()

    def test_stale_cache_is_moved_to_backup_when_zshrc_is_unchanged(self) -> None:
        self.assertNotIn(("bundle", "tmux"), managed_antigen_directives())
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-stale-") as raw:
            home = Path(raw)
            seed_zsh_home(home)
            stale_text = render_antigen_cache(home, extra_omz_plugins=("tmux",))
            cache, zwc = write_antigen_cache(home, stale_text, with_zwc=True)

            app, _ = self.install(home)

            self.assertFalse(cache.exists(), "stale ~/.antigen/init.zsh must be moved aside")
            self.assertFalse(zwc.exists(), "stale ~/.antigen/init.zsh.zwc must be moved aside")
            self.assertEqual(app.backup_dir.parent, home / BACKUP_ROOT)
            self.assertEqual((app.backup_dir / ".antigen/init.zsh").read_text(encoding="utf-8"), stale_text)
            self.assertEqual((app.backup_dir / ".antigen/init.zsh.zwc").read_bytes(), FAKE_ZWC)
            self.assertTrue((home / ".antigen/antigen.zsh").is_file(), "antigen.zsh itself must remain installed")

    def test_stale_cache_without_zwc_is_moved_to_backup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-no-zwc-") as raw:
            home = Path(raw)
            seed_zsh_home(home)
            stale_text = render_antigen_cache(home, extra_omz_plugins=("tmux",))
            cache, zwc = write_antigen_cache(home, stale_text, with_zwc=False)

            app, _ = self.install(home)

            self.assertFalse(cache.exists(), "stale ~/.antigen/init.zsh must be moved aside")
            self.assertFalse(zwc.exists())
            self.assertEqual((app.backup_dir / ".antigen/init.zsh").read_text(encoding="utf-8"), stale_text)
            self.assertFalse((app.backup_dir / ".antigen/init.zsh.zwc").exists())
            self.assertTrue((home / ".antigen/antigen.zsh").is_file())

    def test_zshrc_change_moves_matching_cache_to_backup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-zshrc-change-") as raw:
            home = Path(raw)
            old_zshrc = "# previous managed zshrc\n"
            seed_zsh_home(home, zshrc_text=old_zshrc)
            current_text = render_antigen_cache(home)
            cache, zwc = write_antigen_cache(home, current_text, with_zwc=True)

            app, _ = self.install(home)

            self.assertEqual((home / ".zshrc").read_bytes(), (REPO / "dotfiles/zsh/.zshrc").read_bytes())
            self.assertEqual((app.backup_dir / ".zshrc").read_text(encoding="utf-8"), old_zshrc)
            self.assertFalse(cache.exists(), "changing ~/.zshrc must move ~/.antigen/init.zsh to backup")
            self.assertFalse(zwc.exists(), "changing ~/.zshrc must move ~/.antigen/init.zsh.zwc to backup")
            self.assertEqual(app.backup_dir.parent, home / BACKUP_ROOT)
            self.assertEqual((app.backup_dir / ".antigen/init.zsh").read_text(encoding="utf-8"), current_text)
            self.assertEqual((app.backup_dir / ".antigen/init.zsh.zwc").read_bytes(), FAKE_ZWC)
            self.assertTrue((home / ".antigen/antigen.zsh").is_file())

    def test_zshrc_creation_moves_existing_cache_to_backup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-zshrc-new-") as raw:
            home = Path(raw)
            seed_zsh_home(home, include_zshrc=False)
            current_text = render_antigen_cache(home)
            cache, zwc = write_antigen_cache(home, current_text, with_zwc=True)

            app, _ = self.install(home)

            self.assertEqual((home / ".zshrc").read_bytes(), (REPO / "dotfiles/zsh/.zshrc").read_bytes())
            self.assertFalse(cache.exists(), "installing ~/.zshrc must move an existing ~/.antigen/init.zsh to backup")
            self.assertFalse(zwc.exists(), "installing ~/.zshrc must move an existing ~/.antigen/init.zsh.zwc to backup")
            self.assertEqual((app.backup_dir / ".antigen/init.zsh").read_text(encoding="utf-8"), current_text)
            self.assertEqual((app.backup_dir / ".antigen/init.zsh.zwc").read_bytes(), FAKE_ZWC)

    def test_current_cache_is_left_alone_when_zshrc_is_unchanged(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-current-") as raw:
            home = Path(raw)
            seed_zsh_home(home)
            current_text = render_antigen_cache(home)
            cache, zwc = write_antigen_cache(home, current_text, with_zwc=True)

            app, _ = self.install(home)

            self.assertTrue(cache.is_file(), "a matching ~/.antigen/init.zsh must be left alone")
            self.assertTrue(zwc.is_file(), "a matching ~/.antigen/init.zsh.zwc must be left alone")
            self.assertEqual(cache.read_text(encoding="utf-8"), current_text)
            self.assertEqual(zwc.read_bytes(), FAKE_ZWC)
            self.assertFalse(app.backup_dir.exists(), "no backup directory should be created when nothing is moved")
            self.assertFalse((home / BACKUP_ROOT).exists())

    def test_dry_run_touches_nothing_for_stale_cache_and_zshrc_change(self) -> None:
        for scenario in ("stale_cache", "zshrc_changed"):
            with self.subTest(scenario=scenario), tempfile.TemporaryDirectory(prefix=f"zsh-antigen-dry-{scenario}-") as raw:
                home = Path(raw)
                old_zshrc = "# previous managed zshrc\n" if scenario == "zshrc_changed" else None
                seed_zsh_home(home, zshrc_text=old_zshrc)
                cache_text = render_antigen_cache(
                    home,
                    extra_omz_plugins=("tmux",) if scenario == "stale_cache" else (),
                )
                cache, zwc = write_antigen_cache(home, cache_text, with_zwc=True)

                dry_app, _ = self.install(home, dry_run=True)

                self.assertTrue(cache.is_file(), "dry run must leave ~/.antigen/init.zsh in place")
                self.assertTrue(zwc.is_file(), "dry run must leave ~/.antigen/init.zsh.zwc in place")
                self.assertEqual(cache.read_text(encoding="utf-8"), cache_text)
                self.assertEqual(zwc.read_bytes(), FAKE_ZWC)
                if old_zshrc is not None:
                    self.assertEqual((home / ".zshrc").read_text(encoding="utf-8"), old_zshrc)
                self.assertFalse(dry_app.backup_dir.exists(), "dry run must not create a backup directory")
                self.assertFalse((home / BACKUP_ROOT).exists(), "dry run must not create the backup root")

                real_app, _ = self.install(home, dry_run=False)

                self.assertFalse(cache.exists(), "real install after dry run must move ~/.antigen/init.zsh")
                self.assertFalse(zwc.exists(), "real install after dry run must move ~/.antigen/init.zsh.zwc")
                self.assertEqual((real_app.backup_dir / ".antigen/init.zsh").read_text(encoding="utf-8"), cache_text)
                self.assertEqual((real_app.backup_dir / ".antigen/init.zsh.zwc").read_bytes(), FAKE_ZWC)

    def test_unrelated_component_leaves_stale_antigen_cache_alone(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-other-") as raw:
            home = Path(raw)
            stale_text = render_antigen_cache(home, extra_omz_plugins=("tmux",))
            cache, zwc = write_antigen_cache(home, stale_text, with_zwc=True)

            app, _ = self.install(home, components=["posting"])

            self.assertTrue(cache.is_file())
            self.assertTrue(zwc.is_file())
            self.assertEqual(cache.read_text(encoding="utf-8"), stale_text)
            self.assertEqual(zwc.read_bytes(), FAKE_ZWC)
            self.assertFalse(app.backup_dir.exists())


if __name__ == "__main__":
    unittest.main()
