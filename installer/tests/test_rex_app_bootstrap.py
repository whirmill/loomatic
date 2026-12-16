#!/usr/bin/env python3
"""Hermetic coverage for Rex.app from its official Homebrew cask (rex-app), a darwin-only dependency of the rex
component: --adopt on macOS, nothing on Linux (which keeps the pinned rex server), and a hint, not a failure,
on a Mac without Homebrew.

Nothing is installed for real: brew is never run (the runner is recorded) and shutil.which is patched."""
from __future__ import annotations

import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from runner import BootstrapError, RunResult
from bootstrap_manifest import validate_manifest

ROOT = Path(__file__).resolve().parents[2]
DOWNLOAD = "https://www.superlogical.com/rex/download"
BREW = "/opt/homebrew/bin/brew"


def manifest() -> dict:
    return load_manifest(ROOT / "installer/manifest.toml")


def app_for(home: Path, platform: str, *, dry_run: bool = False) -> BootstrapApp:
    app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest(), dry_run=dry_run)
    app.platform.key = platform
    return app


class RexAppManifestTests(unittest.TestCase):
    def test_rex_component_names_the_darwin_only_cask(self) -> None:
        data = manifest()
        self.assertEqual(validate_manifest(data), [])
        # The cask on macOS (limited by its `platforms`); the pinned server binary on Linux is the component's package
        # step (installer/mise.toml's http:rex, os = ["linux"]; test_package_lists.py holds it).
        self.assertEqual(data["components"]["rex"]["dependencies"], ["rex-app"])
        self.assertEqual(data["components"]["rex"]["packages"], {"mise": ["http:rex"], "distro": ["mise"]})
        dep = data["dependencies"]["rex-app"]
        self.assertEqual(dep["platforms"], ["darwin"])
        self.assertEqual(dep["installers"], {"darwin": {
            "method": "brew-cask", "package": "rex-app", "adopt": True,
            "without_homebrew": f"install Rex.app by hand from {DOWNLOAD} (it updates itself)"}})
        # Sparkle updates the app: no pin, no version probe, nothing that would upgrade it.
        self.assertFalse({"pinned_version", "minimum_version", "detect_commands", "version_command"} & set(dep))
        # Either cask counts: rex-app conflicts with rex-app@snapshot, so the stable one is never forced over it.
        self.assertEqual(sorted(Path(path).name for path in dep["detect_paths"]),
                         ["rex-app", "rex-app", "rex-app@snapshot", "rex-app@snapshot"])
        self.assertTrue(all("/Caskroom/" in path for path in dep["detect_paths"]))
        for platform, names in data["defaults"]["dependencies"].items():
            self.assertNotIn("rex-app", names, f"a {platform} default dependency outside the rex component")
        # Linux keeps the rex component, a default there, unchanged by the cask.
        self.assertIn("rex", data["defaults"]["components"]["linux"])

    def test_the_validator_rejects_a_bad_without_homebrew_hint(self) -> None:
        for installer in ({"method": "brew-cask", "package": "rex-app", "without_homebrew": ""},
                          {"method": "brew-cask", "package": "rex-app", "without_homebrew": ["by hand"]},
                          {"method": "package", "package": "rex-app", "without_homebrew": "by hand"}):
            with self.subTest(installer=installer):
                data = manifest()
                data["dependencies"]["rex-app"]["installers"]["darwin"] = installer
                self.assertIn("dependencies.rex-app.installers.darwin.without_homebrew must be a non-empty hint on a "
                              "brew-cask installer", validate_manifest(data))

    def test_the_validator_rejects_bad_platforms_and_adopt(self) -> None:
        # The kept rules of the deleted test_herdr_app_bootstrap.py (#171): a dependency's platforms, and a cask's
        # adopt (rex-app has both).
        for platforms in (["windows"], [], "darwin", ["darwin", "beos"]):
            with self.subTest(platforms=platforms):
                data = manifest()
                data["dependencies"]["rex-app"]["platforms"] = platforms
                self.assertIn("dependencies.rex-app.platforms must be a non-empty list of darwin, linux",
                              validate_manifest(data))
        for adopt in ("yes", 1, None):
            with self.subTest(adopt=adopt):
                data = manifest()
                data["dependencies"]["rex-app"]["installers"]["darwin"]["adopt"] = adopt
                self.assertIn("dependencies.rex-app.installers.darwin.adopt must be true or false",
                              validate_manifest(data))
        data = manifest()
        data["dependencies"]["rex-app"]["installers"]["darwin"]["adopt"] = False
        data["dependencies"]["rex-app"]["platforms"] = ["darwin", "linux"]
        self.assertEqual(validate_manifest(data), [])


class RexAppSelectionTests(unittest.TestCase):
    def test_darwin_selects_rex_app_and_linux_the_pinned_server(self) -> None:
        # The server binary on Linux is a package-list entry (the rex component's http:rex), not a dependency.
        for platform, expected, keys in (("darwin", ["rex-app"], []), ("linux", [], ["http:rex"])):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as raw:
                app = app_for(Path(raw), platform, dry_run=True)
                self.assertEqual(app.component_dependencies(["rex"]), expected)
                defaults = app.component_dependencies(app.resolve_components(None))
                self.assertEqual("rex-app" in defaults, platform == "darwin")
                installs: list[str] = []
                synced: list[str] = []
                app.platform.available_installers = lambda: []
                app.is_dependency_present = lambda name, config: False
                app.install_dependency = lambda name: installs.append(name)
                app.sync_component = lambda name: synced.append(name)
                app.print_next_steps = lambda selected: None
                steps: list[list[str]] = []
                app.install_package_lists = lambda components: steps.append(
                    app.package_selection(components)["mise"])
                app.apply_install(components=["rex"], dependencies=[], skip_dependency_install=False,
                                  deps_only=False)
                self.assertEqual((installs, synced, steps), (expected, ["rex"], [keys]))
                installs.clear()
                steps.clear()
                app.apply_install(components=["rex"], dependencies=[], skip_dependency_install=True,
                                  deps_only=False)
                self.assertEqual((installs, steps), ([], []), "--skip-dependency-install installed something")

    def test_linux_refuses_the_cask(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            app = app_for(Path(raw), "linux")
            app.run_dependency_installer = lambda *args: self.fail("an installer ran")
            with self.assertRaisesRegex(BootstrapError, "rex-app is installed on darwin only, not linux"):
                app.install_dependency("rex-app")


class RexAppCaskTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.home = Path(self.tmp.name).resolve()
        self.app = app_for(self.home, "darwin")
        self.casks = {token: self.home / "Caskroom" / token for token in ("rex-app", "rex-app@snapshot")}
        config = self.app.dependencies["rex-app"]
        self.config = {**config, "detect_paths": [str(path) for path in self.casks.values()]}  # the fixture's brew
        self.app.dependencies["rex-app"] = self.config
        self.calls: list[list[str]] = []
        self.logs: list[str] = []
        # brew creates the Caskroom entry; here the recorded call stands in for it.
        self.app.runner.run = lambda command, **kwargs: (
            self.calls.append(command), self.casks["rex-app"].mkdir(parents=True, exist_ok=True),
            RunResult(command=command, returncode=0))[-1]
        self.app.runner.log = self.logs.append

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def test_the_cask_is_installed_with_adopt_only_while_homebrew_lacks_it(self) -> None:
        with patch("shutil.which", side_effect=lambda name: BREW if name == "brew" else None):
            self.assertEqual(self.app.describe_dependency_method("rex-app", self.config),
                             "brew install --cask --adopt rex-app")
            self.app.install_dependency("rex-app")
            self.assertEqual(self.calls, [["brew", "install", "--cask", "--adopt", "rex-app"]])
            self.app.install_dependency("rex-app")  # Homebrew has it now: no upgrade, no second install
            self.assertEqual(len(self.calls), 1)

    def test_a_snapshot_cask_counts_as_installed(self) -> None:
        self.casks["rex-app@snapshot"].mkdir(parents=True)
        with patch("shutil.which", side_effect=lambda name: BREW if name == "brew" else None):
            self.app.install_dependency("rex-app")
        self.assertEqual(self.calls, [])

    def test_no_homebrew_warns_how_to_install_by_hand_and_goes_on(self) -> None:
        with patch("shutil.which", return_value=None):
            self.app.install_dependency("rex-app")  # no BootstrapError: the rex component's install goes on
        self.assertEqual(self.calls, [])
        warning = [line for line in self.logs if line.startswith("Warning: Homebrew is missing")]
        self.assertEqual(len(warning), 1, self.logs)
        self.assertIn(f"rex-app is not installed: install Rex.app by hand from {DOWNLOAD}", warning[0])

    def test_a_cask_without_the_hint_still_fails_without_homebrew(self) -> None:
        # rex-app without its without_homebrew hint: a cask that has none fails closed (herdr-app's was one).
        rex = self.app.dependencies["rex-app"]
        darwin = {key: value for key, value in rex["installers"]["darwin"].items() if key != "without_homebrew"}
        self.app.dependencies["rex-app"] = {**rex, "installers": {"darwin": darwin}}
        with patch("shutil.which", return_value=None), \
                self.assertRaisesRegex(BootstrapError, "Homebrew on macOS is required for the rex-app cask"):
            self.app.install_dependency("rex-app")


class RexAppRemedyTests(unittest.TestCase):
    def test_a_host_without_rex_installs_the_cask_on_macos_and_the_server_on_linux(self) -> None:
        """The remedy for a host without rex (docs/rex.md): `deps install --dependencies rex-app` on a Mac, which
        names the download page when Homebrew is missing, refused on Linux; there `install --components rex`, whose
        package step installs the server binary (installer/mise.toml's http:rex) on Linux only."""
        with tempfile.TemporaryDirectory() as raw:
            app = app_for(Path(raw), "darwin", dry_run=True)
            app.is_dependency_present = lambda name, config: True  # past the platform check, nothing installs
            try:
                app.install_dependency("rex-app")
            except BootstrapError as error:
                self.fail(f"rex-app is not installable on darwin: {error}")
            self.assertEqual(app.package_selection(["rex"])["mise"], [])
            app.platform.key = "linux"
            with self.assertRaisesRegex(BootstrapError, "rex-app is installed on darwin only, not linux"):
                app.install_dependency("rex-app")
            self.assertEqual(app.package_selection(["rex"]), {"brew": [], "distro": ["mise"], "mise": ["http:rex"],
                                                              "uv": []})
        hint = manifest()["dependencies"]["rex-app"]["installers"]["darwin"]["without_homebrew"]
        self.assertIn(DOWNLOAD, hint)


if __name__ == "__main__":
    unittest.main()
