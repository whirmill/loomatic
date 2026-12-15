#!/usr/bin/env python3
"""The machine's selection: the install record (installed components and opt-ins, dependencies, the pinned selection,
the remembered overlay; installer/lib/loomatic_installer/bootstrap_app/selection.py), the opt-in components a home
has, and the component registry the manifest is read through (bootstrap_app/core.py). Moved from
test_bootstrap_changed_since.py when the partial sync and the record's commit retired (#171, 8b); temporary homes."""
from __future__ import annotations

import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path

from bootstrap import CUSTOM_KINDS, BootstrapApp, load_manifest, parse_args
from bootstrap_manifest import PINNED_COMPONENTS
from loomatic_paths import INSTALL_RECORD

REPO = Path(__file__).resolve().parents[2]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
SINGLE = {"components": {"single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed",
                                                                     "type": "file"}]}}}
# SINGLE with a dependencies table, so a recorded dependency is a known name the record keeps.
WITH_GIT = {**SINGLE, "dependencies": {"git": {}}}


class InstallRecordTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.home = self.root / "home"
        self.record = self.home / INSTALL_RECORD

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def app(self, *, dry_run: bool = False, repo: Path = REPO, manifest: dict | None = None) -> BootstrapApp:
        return BootstrapApp(repo_root=repo, home=self.home, manifest=MANIFEST if manifest is None else manifest,
                            dry_run=dry_run)

    def write_record(self, record: dict) -> None:
        self.record.parent.mkdir(parents=True, exist_ok=True)
        self.record.write_text(json.dumps(record))

    def test_the_record_adds_what_an_install_brought_and_a_dry_run_writes_nothing(self) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            self.app().write_install_record(components=["zsh"], dependencies=["git"])
        record = json.loads(self.record.read_text())
        self.assertEqual((record["components"], record["dependencies"]), (["zsh"], ["git"]))
        # A partial or files-only install adds what it installed.
        with contextlib.redirect_stdout(io.StringIO()):
            self.app().write_install_record(components=["herdr"], dependencies=[])
        self.assertEqual(json.loads(self.record.read_text())["components"], ["herdr", "zsh"])
        # A dry run writes nothing.
        with contextlib.redirect_stdout(io.StringIO()):
            self.app(dry_run=True).write_install_record(components=["git"], dependencies=[])
        self.assertNotIn("git", json.loads(self.record.read_text())["components"])

    def test_the_record_drops_names_the_manifest_no_longer_has(self) -> None:
        self.write_record({"format": 1, "components": ["ghostty", "tmux", "vast-llm", "zsh"],
                           "dependencies": ["btop", "ghostty-font", "tmux"]})
        with contextlib.redirect_stdout(io.StringIO()):
            self.app().write_install_record(components=["herdr"], dependencies=["git"])
        written = json.loads(self.record.read_text())
        # A partial install keeps every still-known opt-in (vast-llm) and dependency (btop); tmux is gone too.
        self.assertEqual((written["components"], written["dependencies"]),
                         (["herdr", "vast-llm", "zsh"], ["btop", "git"]))

    def test_a_record_an_earlier_loomatic_wrote_is_migrated_in_place(self) -> None:
        # The first configuration-only run on a home an earlier Loomatic installed keeps the machine's selection, read
        # as before, and drops the commit of the retired partial sync (#171, 8b).
        repo = self.root / "repo"
        repo.mkdir()
        (repo / "source").write_text("managed\n")
        overlay = {"path": str(self.root / "overlay"), "machine": "box2"}
        earlier = {"format": 1, "commit": "0123456789abcdef0123456789abcdef01234567", "time": "2026-01-01T00:00:00+00:00",
                   "repo": str(repo), "components": ["single"], "dependencies": ["git"],
                   PINNED_COMPONENTS: ["single"], "overlay": overlay}
        self.write_record(earlier)
        app = self.app(repo=repo, manifest=WITH_GIT)
        self.assertEqual(app.pinned_selection(), ["single"])
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
        migrated = json.loads(self.record.read_text())
        self.assertNotIn("commit", migrated)
        kept = ("format", "repo", "components", "dependencies", PINNED_COMPONENTS, "overlay")
        self.assertEqual({key: migrated[key] for key in kept}, {key: earlier[key] for key in kept})
        self.assertEqual(self.app(repo=repo, manifest=WITH_GIT).pinned_selection(), ["single"])
        # Migrated once: a repeat run leaves it byte-identical.
        before = self.record.read_bytes()
        with contextlib.redirect_stdout(io.StringIO()):
            self.app(repo=repo, manifest=WITH_GIT).apply_install(components=["single"], dependencies=[],
                                                               skip_dependency_install=True, deps_only=False)
        self.assertEqual(self.record.read_bytes(), before)

    def test_the_retired_partial_sync_option_is_refused(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as stop:
            parse_args(["install", "--changed-since", "installed"])
        self.assertEqual(stop.exception.code, 2)

    def mark(self, name: str) -> None:
        """Write the state file a bootstrap install of opt-in component name leaves behind."""
        marker = self.home / MANIFEST["components"][name]["installed_marker"][2:]
        marker.parent.mkdir(parents=True, exist_ok=True)
        marker.write_text(f"{name} installed by loomatic bootstrap\n")

    def test_opt_in_components_only_where_installed(self) -> None:
        names = ("vast-llm", "colab-llm", "posting", "lazydocker")
        self.assertFalse(set(names) & set(self.app().installed_opt_in_components()))
        # Files the tools (or another installer) write themselves opt no home in: a tool may write a default config
        # on first launch.
        for path in (".config/posting/config.yaml", ".local/share/vast-llm/x", ".local/share/colab-llm/x"):
            (self.home / path).parent.mkdir(parents=True, exist_ok=True)
            (self.home / path).write_text("x\n")
        self.assertFalse(set(names) & set(self.app().installed_opt_in_components()))
        # Only the state file a bootstrap install writes does, or the install record naming the component.
        for name in names[:-1]:
            self.mark(name)
        installed = self.app().installed_opt_in_components()
        self.assertTrue(set(names[:-1]) <= set(installed), installed)
        self.assertNotIn("lazydocker", installed)
        self.assertNotIn("kubernetes-azure", installed)
        self.write_record({"format": 1, "components": ["lazydocker"], "dependencies": []})
        self.assertIn("lazydocker", self.app().installed_opt_in_components())


class ComponentRegistryTests(unittest.TestCase):
    def test_the_custom_kind_registry_covers_the_manifest(self) -> None:
        kinds = {config["kind"] for config in MANIFEST["components"].values()} - {"sync", "dependencies"}
        self.assertEqual(kinds, set(CUSTOM_KINDS))
        for kind, custom in CUSTOM_KINDS.items():
            with self.subTest(kind=kind):
                self.assertTrue((REPO / (custom.installer if "/" in custom.installer
                                         else f"installer/lib/loomatic_installer/{custom.installer}")).is_file())
                self.assertIn(custom.style, ("codex", "pi", "managed", "kit"))
                self.assertEqual(custom.module is None, custom.style in ("codex", "pi"))
                if custom.module is not None:
                    self.assertEqual(Path(custom.module.__file__).name, Path(custom.installer).name)
                    self.assertTrue(custom.label)

    def test_nothing_brings_tmux_any_more(self) -> None:
        # The managed tmux profile and Ghostty are gone, and the GPU kits, tmux's last users, run their Pi jobs with
        # mux-job (pi-gpu/gpu-job.ts): no component, default, alias or kit names tmux.
        retired = {"tmux", "ghostty", "ghostty-font"}
        self.assertFalse(retired & set(MANIFEST["components"]))
        self.assertFalse(retired & set(MANIFEST["dependencies"]))
        for section in ("components", "dependencies"):
            for platform, names in MANIFEST["defaults"][section].items():
                with self.subTest(section=section, platform=platform):
                    self.assertFalse(retired & set(names))
        for alias, names in MANIFEST["aliases"]["dependencies"].items():
            with self.subTest(alias=alias):
                self.assertFalse(retired & set(names))
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw), manifest=MANIFEST, dry_run=True)
            for kit in ("colab-llm", "vast-llm", "azure-llm"):
                with self.subTest(kit=kit):
                    self.assertNotIn("tmux", app.component_dependencies([kit]))
                    self.assertNotIn("dependencies", MANIFEST["components"][kit])


if __name__ == "__main__":
    unittest.main()
