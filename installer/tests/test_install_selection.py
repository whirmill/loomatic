#!/usr/bin/env python3
"""The machine's selection: the install record (installed components and opt-ins, dependencies, the pinned selection,
the remembered overlay; installer/lib/loomatic_installer/bootstrap_app/selection.py), the opt-in components a home
has, and the component registry the manifest is read through (bootstrap_app/core.py). Moved from
test_bootstrap_changed_since.py when the partial sync and the record's commit retired (#171, 8b); temporary homes."""
from __future__ import annotations

import contextlib
import io
import json
import subprocess
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import CUSTOM_KINDS, BootstrapApp, load_manifest, parse_args
from bootstrap_manifest import PINNED_COMPONENTS
from loomatic_paths import INSTALL_RECORD
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
SINGLE = {"components": {"single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed",
                                                                     "type": "file"}]}}}
# SINGLE with a dependencies table, so a recorded dependency is a known name the record keeps.
WITH_GIT = {**SINGLE, "dependencies": {"git": {}}}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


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
        # No manifest dependency is left (#171): a detect-only fixture one, tool, stands for a still-known dependency.
        manifest = {**MANIFEST, "dependencies": {"tool": {"detect_paths": ["~/.tool"]}}}
        self.write_record({"format": 1, "components": ["ghostty", "tmux", "vast-llm", "zsh"],
                           "dependencies": ["antigen", "ghostty-font", "tmux", "tool", "worktrunk"]})
        with contextlib.redirect_stdout(io.StringIO()):
            self.app(manifest=manifest).write_install_record(components=["herdr"], dependencies=[])
        written = json.loads(self.record.read_text())
        # A partial install keeps every still-known opt-in (vast-llm) and dependency (tool); tmux is gone too, and so
        # are worktrunk, a package-list key since #171, and antigen, a manual step since 8f.
        self.assertEqual((written["components"], written["dependencies"]),
                         (["herdr", "vast-llm", "zsh"], ["tool"]))

    def test_a_component_adopted_from_retired_dependencies_stays_recorded(self) -> None:
        # dive and the toolkit's tools were dependencies (#171, 8a): a record listing them shows their components
        # installed (adopts_dependencies), and a component-scoped write that drops the retired names keeps the
        # components by name, so the next install still has them.
        toolkit = MANIFEST["components"]["toolkit"]["adopts_dependencies"]
        self.write_record({"format": 1, "components": ["zsh"], "dependencies": ["dive", "worktrunk", *toolkit]})
        with contextlib.redirect_stdout(io.StringIO()):
            self.app().write_install_record(components=["git"], dependencies=[])
        written = json.loads(self.record.read_text())
        # worktrunk, a dependency until it moved to the package lists too (#171), drops with them.
        self.assertEqual((written["components"], written["dependencies"]),
                         (["dive", "git", "toolkit", "zsh"], []))
        self.assertTrue({"dive", "toolkit"} <= set(self.app().installed_opt_in_components()))

    def test_a_home_that_recorded_nvm_and_the_npm_clis_keeps_browser_debug_and_drops_the_names(self) -> None:
        # Node moved to mise (#171, 8a): nvm, curl, pi-coding-agent and playwright-cli are no dependency any more. A
        # record of a former default home lists them: browser-debug (it adopts playwright-cli) stays installed, by name
        # once written, and the retired names drop from the record (git and zsh too, the git and zsh components' now).
        self.write_record({"format": 1, "components": ["pi", "zsh"],
                           "dependencies": ["git", "zsh", "curl", "nvm", "pi-coding-agent", "playwright-cli"]})
        self.assertIn("browser-debug", self.app().installed_opt_in_components())
        with contextlib.redirect_stdout(io.StringIO()):
            self.app().write_install_record(components=["pi"], dependencies=[])
        written = json.loads(self.record.read_text())
        self.assertEqual((written["components"], written["dependencies"]),
                         (["browser-debug", "pi", "zsh"], []))
        self.assertIn("browser-debug", self.app().installed_opt_in_components())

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


class OptInConfigTests(unittest.TestCase):
    """The opt-in posting and harlequin components' managed configs: synced as real files to their per-platform
    paths, a local copy backed up, the sync marking the component installed. Moved unchanged from
    test_posting_bootstrap.py and test_lazydocker_harlequin_bootstrap.py when their packages moved to the package
    lists (#171, 8a; test_package_lists.py covers the packages)."""

    POSTING = ("dotfiles/posting/.config/posting/config.yaml", "~/.config/posting/config.yaml")
    HARLEQUIN = "dotfiles/harlequin/.config/harlequin/config.toml"
    HARLEQUIN_TARGETS = {"darwin": "~/Library/Application Support/harlequin/config.toml",
                         "linux": "~/.config/harlequin/config.toml"}

    def test_the_components_sync_their_configs_and_mark_themselves(self) -> None:
        for name in ("posting", "harlequin", "lazydocker"):
            self.assertEqual(MANIFEST["components"][name]["installed_marker"],
                             f"~/.local/state/loomatic/{name}.installed", name)
        posting = MANIFEST["components"]["posting"]
        source, target = self.POSTING
        self.assertEqual((posting["kind"], posting["targets"]), ("sync", [target]))
        roots = posting["sync_roots"]
        self.assertTrue(len(roots) == 1 and roots[0]["source"] == source and roots[0]["target"] == target
                        and roots[0]["type"] == "file" and roots[0]["backup"] and "platform" not in roots[0], roots)
        harlequin = MANIFEST["components"]["harlequin"]
        self.assertEqual(harlequin["kind"], "sync")
        self.assertEqual(sorted(harlequin["targets"]), sorted(self.HARLEQUIN_TARGETS.values()))
        roots = {root["platform"]: root for root in harlequin["sync_roots"]}
        self.assertTrue(len(harlequin["sync_roots"]) == 2 and set(roots) == set(self.HARLEQUIN_TARGETS), roots)
        for platform, root in roots.items():
            self.assertTrue(root["source"] == self.HARLEQUIN and root["target"] == self.HARLEQUIN_TARGETS[platform]
                            and root["type"] == "file" and root["backup"], root)
        lazydocker = MANIFEST["components"]["lazydocker"]
        self.assertEqual((lazydocker["kind"], lazydocker["targets"]), ("dependencies", [lazydocker["installed_marker"]]))

    def test_the_managed_configs_keep_their_guards(self) -> None:
        posting = (REPO / self.POSTING[0]).read_text()
        for line in ("theme: dracula", "use_host_environment: false", "hide_secrets_in_value_preview: true"):
            self.assertIn(line, posting)
        text = (REPO / self.HARLEQUIN).read_text()
        self.assertEqual(tomllib.loads(text), {"default_profile": "local", "profiles": {
            "local": {"adapter": "postgres", "host": "127.0.0.1", "theme": "dracula"}}})
        # The exact table above admits no user, password, passfile or conn_str key; no URL hides in a comment either.
        self.assertNotIn("://", text)

    def test_the_configs_sync_to_the_platform_path_with_a_backup(self) -> None:
        for platform in ("darwin", "linux"):
            for name, source, target in (("posting", *self.POSTING),
                                         ("harlequin", self.HARLEQUIN, self.HARLEQUIN_TARGETS[platform])):
                with self.subTest(platform=platform, name=name), tempfile.TemporaryDirectory() as raw:
                    home = Path(raw).resolve()
                    app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
                    app.platform.key = platform
                    self.assertNotIn(name, app.installed_opt_in_components())  # not on a fresh home
                    local = home / target[2:]
                    local.parent.mkdir(parents=True)
                    local.write_text("local\n")
                    with contextlib.redirect_stdout(io.StringIO()):
                        app.sync_component(name)
                    self.assertEqual(local.read_text(), (REPO / source).read_text())
                    self.assertFalse(local.is_symlink())
                    if name == "harlequin":
                        other = next(path for key, path in self.HARLEQUIN_TARGETS.items() if key != platform)
                        self.assertFalse((home / other[2:]).exists(), "the other platform's path was written")
                    backups = [path for path in app.backup_dir.rglob(local.name) if path.is_file()]
                    self.assertEqual([path.read_text() for path in backups], ["local\n"])
                    self.assertEqual(app.installed_opt_in_components(), [name])


class RetiredPackageNoticeTests(unittest.TestCase):
    """The once-only notice for the retired chafa and yaml-tools dependencies, moved unchanged from
    test_toolkit_bootstrap.py when the toolkit moved to the package lists (#171, 8a)."""

    def test_chafa_and_yaml_tools_are_retired_with_a_once_only_notice(self) -> None:
        data = MANIFEST
        ensure(not {"chafa", "yaml-tools"} & set(data["dependencies"]), "chafa or yaml-tools is still a dependency")
        for name, config in data["dependencies"].items():
            for installer in config.get("installers", {}).values():
                ensure(installer.get("method") != "python-user", f"{name} still installs with pip --user")
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home, system = root / "home", root / "usr/bin"
            system.mkdir(parents=True)
            for command in ("chafa", "yamllint"):
                (system / command).write_text("#!/bin/sh\n")
                (system / command).chmod(0o755)
            user_site = root / "user-site"
            (user_site / "yamllint").mkdir(parents=True)
            app = BootstrapApp(repo_root=REPO, home=home, manifest=data, dry_run=False)
            record = app.install_record_path()
            record.parent.mkdir(parents=True)
            record.write_text(json.dumps({"format": 1, "components": ["zsh"], "dependencies": ["git", "chafa", "yaml-tools"]}))

            def notices(installers: list[str]) -> list[str]:
                output = io.StringIO()
                with contextlib.redirect_stdout(output), patch.dict("os.environ", {"PATH": str(system)}), \
                        patch.object(app.platform, "available_installers", return_value=installers), \
                        patch("site.getusersitepackages", return_value=str(user_site)), \
                        patch("subprocess.run", side_effect=AssertionError("a process ran")):
                    app.report_retired_packages()
                return [line.split("remove them with: ", 1)[1] for line in output.getvalue().splitlines()
                        if "remove them with: " in line]

            pip = notices(["brew"])[-1]
            ensure(notices(["brew"])[0] == "brew uninstall chafa" and "-m pip uninstall --break-system-packages yamllint PyYAML" in pip,
                   f"macOS: {notices(['brew'])}")
            ensure(notices(["apt-get"])[:2] == ["sudo apt-get remove chafa", "sudo apt-get remove yamllint python3-yaml"],
                   f"apt: {notices(['apt-get'])}")
            ensure(notices(["pacman"])[:2] == ["sudo pacman -Rs chafa", "sudo pacman -Rs yamllint python-yaml"],
                   f"pacman: {notices(['pacman'])}")
            with contextlib.redirect_stdout(io.StringIO()):
                app.write_install_record(components=["zsh"], dependencies=["git"])
            ensure(notices(["brew"]) == [], "the notice repeats after the record dropped chafa and yaml-tools")
        ensure(subprocess.run(["git", "grep", "-l", "-E", r"^[[:space:]]*(import yaml|from yaml import)", "--", "*.py"], cwd=REPO,
                              capture_output=True, text=True).stdout == "", "a script imports PyYAML, which no default installs")

    def test_the_former_nvm_and_npm_copies_get_a_once_only_notice(self) -> None:
        # nvm retired for mise's node and Pi and the Playwright CLI left npm's ~/.local prefix (#171, F7): the first
        # install after the change names the copies under the home nothing uses, never deletes them, then stays quiet.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            for relative in (".nvm/nvm.sh", ".local/lib/node_modules/@earendil-works/pi-coding-agent/package.json"):
                (home / relative).parent.mkdir(parents=True)
                (home / relative).write_text("{}\n")
            app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
            ensure(callable(getattr(app, "report_retired_node", None)), "the install has no notice for nvm's copies")
            record = app.install_record_path()
            record.parent.mkdir(parents=True)
            record.write_text(json.dumps({"format": 1, "components": ["pi"],
                                          "dependencies": ["git", "nvm", "pi-coding-agent", "playwright-cli"]}))

            def notices() -> list[str]:
                output = io.StringIO()
                with contextlib.redirect_stdout(output), patch("subprocess.run", side_effect=AssertionError("a process ran")):
                    app.report_retired_node()
                return [line for line in output.getvalue().splitlines() if "no longer uses nvm" in line]

            found = notices()
            ensure(len(found) == 1 and found[0].endswith(
                "remove them with: rm -rf ~/.nvm ~/.local/lib/node_modules/@earendil-works/pi-coding-agent"), found)
            ensure((home / ".nvm/nvm.sh").is_file(), "the notice deleted ~/.nvm")
            with contextlib.redirect_stdout(io.StringIO()):
                app.write_install_record(components=["pi"], dependencies=["git"])
            ensure(notices() == [], "the notice repeats after the record dropped nvm and the npm CLIs")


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
