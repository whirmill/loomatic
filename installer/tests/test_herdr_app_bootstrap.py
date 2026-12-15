#!/usr/bin/env python3
"""Hermetic coverage for the opt-in herdr-app component: the Herdr app's cask on macOS, herdr-core on Linux.

Nothing is installed for real: brew is never run (the runner is recorded), and herdr-core's release manifest and
tarball are served by a fake urlopen, so its SHA-256 check runs for real against fixture bytes."""
from __future__ import annotations

import hashlib
import io
import json
import os
import tarfile
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_journal import BootstrapError, RunResult
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
MANIFEST_URL = "https://releases.herdr.dev/core/latest.json"
CORE = b"#!/bin/sh\necho 'hc 0.1.23'\n"
MARKER = "~/.local/state/loomatic/herdr-app.installed"


def manifest() -> dict:
    return load_manifest(ROOT / "installer/manifest.toml")


def tarball(binary: bytes = CORE) -> bytes:
    """A release tarball laid out as herdr-core's: the binary at the top level."""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        info = tarfile.TarInfo("herdr-core")
        info.size, info.mode = len(binary), 0o755
        archive.addfile(info, io.BytesIO(binary))
    return buffer.getvalue()


def release(data: bytes, *, digest: str | None = None, url: str | None = None) -> bytes:
    """latest.json in the shape releases.herdr.dev serves it."""
    targets = {f"linux-{arch}": {"url": url or f"https://releases.herdr.dev/core/0.1.23/herdr-core-linux-{arch}.tar.gz",
                                 "sha256": digest or hashlib.sha256(data).hexdigest()}
               for arch in ("x86_64", "aarch64")}
    return json.dumps({"version": "0.1.23", "generation": 1, "targets": targets}).encode()


class FakeResponse(io.BytesIO):
    def __enter__(self) -> FakeResponse:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()


class Server:
    """A fake urlopen: the bytes served per URL, and every URL asked for."""

    def __init__(self, files: dict[str, bytes]) -> None:
        self.files, self.asked = files, []

    def __call__(self, url: str, timeout: int = 0) -> FakeResponse:
        self.asked.append(url)
        if url not in self.files:
            raise OSError(f"no fixture for {url}")
        return FakeResponse(self.files[url])


class HerdrAppManifestTests(unittest.TestCase):
    def test_opt_in_component_and_its_platform_dependencies(self) -> None:
        data = manifest()
        self.assertEqual(validate_manifest(data), [])
        component = data["components"]["herdr-app"]
        self.assertEqual(component["kind"], "dependencies")
        self.assertEqual(component["dependencies"], ["herdr-app", "herdr-core"])
        self.assertEqual(component["installed_marker"], MARKER)
        for platform, names in data["defaults"]["components"].items():
            self.assertNotIn("herdr-app", names, f"a {platform} default")
        for platform, names in data["defaults"]["dependencies"].items():
            self.assertFalse({"herdr-app", "herdr-core"} & set(names), f"a {platform} default dependency")
        for alias, names in data["aliases"]["dependencies"].items():
            self.assertFalse({"herdr-app", "herdr-core"} & set(names), f"in alias {alias}")
        app_dep, core_dep = data["dependencies"]["herdr-app"], data["dependencies"]["herdr-core"]
        self.assertEqual((app_dep["platforms"], core_dep["platforms"]), (["darwin"], ["linux"]))
        # Nothing manages updates: no pin on either (the app and hc update update themselves).
        self.assertFalse({"pinned_version", "minimum_version"} & (set(app_dep) | set(core_dep)))
        # The cask counts as present only once Homebrew has it: a hand-installed app or a herdr-core is not.
        self.assertNotIn("detect_commands", app_dep)
        self.assertTrue(all(path.endswith("/Caskroom/herdr-app") for path in app_dep["detect_paths"]))
        self.assertEqual(app_dep["installers"], {"darwin": {"method": "brew-cask", "package": "herdr-app", "adopt": True}})
        self.assertEqual(core_dep["installers"], {"linux": {"method": "herdr-core-release", "manifest_url": MANIFEST_URL}})

    def test_the_validator_rejects_bad_platforms_and_manifest_urls(self) -> None:
        data = manifest()
        data["dependencies"]["herdr-core"]["platforms"] = ["windows"]
        data["dependencies"]["herdr-core"]["installers"]["linux"]["manifest_url"] = "http://releases.herdr.dev/x.json"
        data["dependencies"]["herdr-app"]["installers"]["darwin"]["adopt"] = "yes"
        issues = "\n".join(validate_manifest(data))
        self.assertIn("dependencies.herdr-core.platforms must be a non-empty list", issues)
        self.assertIn("dependencies.herdr-core.installers.linux.manifest_url must be an https URL", issues)
        self.assertIn("dependencies.herdr-app.installers.darwin.adopt must be true or false", issues)


class HerdrAppSelectionTests(unittest.TestCase):
    def app(self, home: Path, platform: str, *, dry_run: bool = True) -> BootstrapApp:
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest(), dry_run=dry_run)
        app.platform.key = platform
        return app

    def test_each_platform_selects_only_its_program_and_nothing_by_default(self) -> None:
        for platform, expected in (("darwin", ["herdr-app"]), ("linux", ["herdr-core"])):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw), platform)
                self.assertEqual(app.component_dependencies(["herdr-app"]), expected)
                self.assertNotIn("herdr-app", app.resolve_components(None))
                self.assertFalse({"herdr-app", "herdr-core"} & set(app.resolve_dependencies(None)))
                self.assertFalse({"herdr-app", "herdr-core"} & set(app.component_dependencies(app.resolve_components(None))))
                installs: list[str] = []
                synced: list[str] = []
                app.platform.available_installers = lambda: []
                app.is_dependency_present = lambda name, config: False
                app.install_dependency = lambda name: installs.append(name)
                app.sync_component = lambda name: synced.append(name)
                app.print_next_steps = lambda selected: None
                app.apply_install(components=["herdr-app"], dependencies=[], skip_dependency_install=False,
                                  deps_only=False)
                self.assertEqual((installs, synced), (expected, ["herdr-app"]))
                installs.clear()
                app.apply_install(components=["herdr-app"], dependencies=[], skip_dependency_install=True,
                                  deps_only=False)
                self.assertEqual(installs, [], "--skip-dependency-install installed something")

    def test_a_dependency_of_the_other_platform_is_refused(self) -> None:
        for platform, other in (("darwin", "herdr-core"), ("linux", "herdr-app")):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw), platform)
                app.run_dependency_installer = lambda *args: self.fail("an installer ran")
                with self.assertRaisesRegex(BootstrapError, f"{other} is installed on .* only, not {platform}"):
                    app.install_dependency(other)

    def test_the_marker_is_written_only_with_its_dependencies(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = self.app(home, "linux", dry_run=False)
            marker = home / MARKER[2:]
            self.assertEqual(app.installed_opt_in_components(), [])
            app.skip_dependency_install = True
            app.sync_component("herdr-app")
            self.assertFalse(marker.exists(), "marker written without its dependencies")
            app.skip_dependency_install = False
            app.sync_component("herdr-app")
            self.assertEqual(marker.read_text(), "herdr-app installed by loomatic bootstrap\n")
            self.assertEqual(app.installed_opt_in_components(), ["herdr-app"])


class HerdrAppCaskTests(unittest.TestCase):
    def test_the_cask_is_installed_with_adopt_only_while_homebrew_lacks_it(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest(), dry_run=False)
            app.platform.key = "darwin"
            calls: list[list[str]] = []
            config = app.dependencies["herdr-app"]
            caskroom = home / "Caskroom/herdr-app"
            app.dependencies["herdr-app"] = {**config, "detect_paths": [str(caskroom)]}  # the fixture's Homebrew
            # brew creates the Caskroom entry; here the recorded call stands in for it.
            app.runner.run = lambda command, **kwargs: (calls.append(command), caskroom.mkdir(parents=True),
                                                        RunResult(command=command, returncode=0))[-1]
            with patch("shutil.which", side_effect=lambda name: "/opt/homebrew/bin/brew" if name == "brew" else None):
                self.assertEqual(app.describe_dependency_method("herdr-app", config), "brew install --cask --adopt herdr-app")
                app.install_dependency("herdr-app")
                self.assertEqual(calls, [["brew", "install", "--cask", "--adopt", "herdr-app"]])
                app.install_dependency("herdr-app")  # Homebrew has it now: no upgrade, no second install
                self.assertEqual(len(calls), 1)

    def test_no_homebrew_is_an_error_not_another_installer(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=manifest(), dry_run=False)
            app.platform.key = "darwin"
            with patch("shutil.which", return_value=None), \
                    self.assertRaisesRegex(BootstrapError, "Homebrew on macOS is required for the herdr-app cask"):
                app.run_dependency_installer("herdr-app", "darwin", app.dependencies["herdr-app"]["installers"]["darwin"])


class HerdrCoreTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.home = Path(self.tmp.name).resolve() / "home"
        self.home.mkdir()
        self.app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest(), dry_run=False)
        self.app.platform.key = "linux"
        self.commands: list[list[str]] = []
        run = self.app.runner.run
        self.app.runner.run = lambda command, **kwargs: (self.commands.append(list(command)), run(command, **kwargs))[1]
        self.installer = self.app.dependencies["herdr-core"]["installers"]["linux"]
        self.bin = self.home / ".local/bin"

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def install(self, files: dict[str, bytes], *, machine: str = "x86_64", path: str | None = None) -> Server:
        server = Server(files)
        self.app.invalidate_dependency_probe("herdr-core")  # each call stands for a new bootstrap run
        with patch("bootstrap_downloads.urllib.request.urlopen", server), \
                patch("os.uname", return_value=SimpleNamespace(machine=machine)), \
                patch.dict(os.environ, {"PATH": path or system_path(self.bin)}):
            self.app.install_dependency("herdr-core")
        return server

    def test_a_fresh_install_verifies_the_build_and_links_hc_without_starting_a_server(self) -> None:
        for machine, arch in (("x86_64", "x86_64"), ("aarch64", "aarch64")):
            with self.subTest(machine=machine):
                for name in ("herdr-core", "hc"):
                    (self.bin / name).unlink(missing_ok=True)
                self.commands.clear()
                data = tarball()
                url = f"https://releases.herdr.dev/core/0.1.23/herdr-core-linux-{arch}.tar.gz"
                server = self.install({MANIFEST_URL: release(data), url: data}, machine=machine)
                self.assertEqual(server.asked, [MANIFEST_URL, url])  # exactly the manifest's build
                core = self.bin / "herdr-core"
                self.assertEqual(core.read_bytes(), CORE)
                self.assertTrue(os.access(core, os.X_OK))
                self.assertEqual(os.readlink(self.bin / "hc"), "herdr-core")
                self.assertFalse([c for c in self.commands if "server" in c], f"a server command ran: {self.commands}")
                # Present now: a second install fetches nothing (hc update owns updates).
                self.assertEqual(self.install({}, machine=machine).asked, [])

    def test_a_checksum_mismatch_installs_nothing(self) -> None:
        data = tarball()
        url = "https://releases.herdr.dev/core/0.1.23/herdr-core-linux-x86_64.tar.gz"
        tampered = release(data, digest=hashlib.sha256(b"another build").hexdigest())
        with self.assertRaisesRegex(BootstrapError, "SHA-256 mismatch .*nothing was installed"):
            self.install({MANIFEST_URL: tampered, url: data})
        self.assertFalse(os.path.lexists(self.bin / "herdr-core"))
        self.assertFalse(os.path.lexists(self.bin / "hc"))

    def test_a_build_outside_the_release_origin_is_refused(self) -> None:
        data = tarball()
        for url in ("https://mirror.example/herdr-core.tar.gz", "http://releases.herdr.dev/core/0.1.23/x.tar.gz"):
            with self.subTest(url=url), self.assertRaisesRegex(BootstrapError, "Refusing the herdr-core build"):
                self.install({MANIFEST_URL: release(data, url=url), url: data})
            self.assertFalse(os.path.lexists(self.bin / "herdr-core"))

    def test_an_existing_hc_is_never_replaced(self) -> None:
        data = tarball()
        url = "https://releases.herdr.dev/core/0.1.23/herdr-core-linux-x86_64.tar.gz"
        self.bin.mkdir(parents=True)
        own = self.bin / "hc"
        own.write_text("#!/bin/sh\necho window manager hc\n")
        self.install({MANIFEST_URL: release(data), url: data})
        self.assertEqual(own.read_text(), "#!/bin/sh\necho window manager hc\n")
        self.assertFalse(own.is_symlink())
        # An hc elsewhere on PATH (a window manager's) gets no link beside herdr-core either.
        own.unlink()
        (self.bin / "herdr-core").unlink()
        elsewhere = self.home.parent / "wm-bin"
        elsewhere.mkdir()
        (elsewhere / "hc").write_text("#!/bin/sh\n")
        (elsewhere / "hc").chmod(0o755)
        self.install({MANIFEST_URL: release(data), url: data}, path=system_path(self.bin, elsewhere))
        self.assertTrue((self.bin / "herdr-core").is_file())
        self.assertFalse(os.path.lexists(own))

    def test_a_working_herdr_core_elsewhere_is_left_to_its_owner(self) -> None:
        packaged = self.home.parent / "pkg-bin"
        packaged.mkdir()
        (packaged / "herdr-core").write_bytes(CORE)
        (packaged / "herdr-core").chmod(0o755)
        self.assertEqual(self.install({}, path=system_path(self.bin, packaged)).asked, [])
        self.assertFalse(os.path.lexists(self.bin / "herdr-core"))

    def test_herdr_core_is_not_installed_by_the_bootstrap_on_macos(self) -> None:
        self.app.platform.key = "darwin"
        with self.assertRaisesRegex(BootstrapError, "on Linux x86_64/aarch64 only"):
            self.app.install_herdr_core(self.installer)


if __name__ == "__main__":
    unittest.main()
