#!/usr/bin/env python3
"""Package-manager steps that need sudo in an unattended run: left for an interactive one, never run blind.

A fake sudo and fake package managers on a temporary PATH log every call; the home is temporary."""
from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest import mock

import bootstrap
import bootstrap_downloads
from bootstrap import BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.dependencies import PENDING_EXIT
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform
from gate_python import system_path

REPO = Path(__file__).resolve().parents[2]
SCRIPTS = Path(__file__).resolve().parents[2] / "installer/lib/loomatic_installer"

# sudo -n exits $FAKE_SUDO_N (0: passwordless); anything else runs as root would.
FAKE_SUDO = """#!/bin/sh
echo "sudo $*" >> "$FAKE_LOG"
if [ "$1" = "-n" ]; then exit "$FAKE_SUDO_N"; fi
exec "$@"
"""
# A package manager: its install subcommand puts each package's command in the fake bin. yay calls sudo itself, so
# without a password it fails as the real one does in an unattended run.
FAKE_MANAGER = """#!/bin/sh
echo "$(basename "$0") $*" >> "$FAKE_LOG"
case "$(basename "$0")" in yay) [ "$FAKE_SUDO_N" = 0 ] || [ "$FAKE_TTY" = 1 ] || exit 1 ;; esac
for arg in "$@"; do
  case "$arg" in -*|install|update) ;; *) printf '#!/bin/sh\\nexit 0\\n' > "$FAKE_BIN/$arg"; chmod +x "$FAKE_BIN/$arg" ;; esac
done
"""


def dependency(command: str, installer: str, *, requires: list[str] | None = None) -> dict[str, Any]:
    config: dict[str, Any] = {"detect_commands": [command],
                              "installers": {installer: {"method": "package-list", "packages": [command]}}}
    if requires:
        config["requires"] = requires
    return config


MANIFEST: dict[str, Any] = {
    "components": {},
    "dependencies": {
        "fake-btop": dependency("fake-btop", "yay"),
        "fake-pv": dependency("fake-pv", "yay"),
        "fake-jq": dependency("fake-jq", "brew"),  # no sudo: still installed
        "fake-viewer": dependency("fake-viewer", "brew", requires=["fake-btop"]),  # waits on a deferred requirement
        "fake-aptpkg": dependency("fake-aptpkg", "apt-get"),
        "fake-dnfpkg": dependency("fake-dnfpkg", "dnf"),
        "fake-pacpkg": dependency("fake-pacpkg", "pacman"),
    },
}


def linux() -> LinuxPlatform:
    platform = LinuxPlatform()
    platform.key, platform.installer_priority = "linux", ("apt-get", "dnf", "yay", "pacman", "brew")
    return platform


class UnattendedSudoTests(unittest.TestCase):
    def setUp(self) -> None:
        tempdir = tempfile.TemporaryDirectory()
        self.addCleanup(tempdir.cleanup)
        self.root = Path(tempdir.name)
        self.home, self.bin, self.log = self.root / "home", self.root / "bin", self.root / "calls.log"
        self.bin.mkdir()
        self.log.touch()
        (self.bin / "sudo").write_text(FAKE_SUDO)
        for manager in ("yay", "apt-get", "dnf", "pacman", "brew"):
            (self.bin / manager).write_text(FAKE_MANAGER)
        for path in self.bin.iterdir():
            path.chmod(0o755)
        self.tty = False
        self.passwordless = False

    def env(self) -> contextlib.AbstractContextManager[Any]:
        return mock.patch.dict(os.environ, {"PATH": system_path(self.bin), "FAKE_LOG": str(self.log),
                                            "FAKE_BIN": str(self.bin), "FAKE_SUDO_N": "0" if self.passwordless else "1",
                                            "FAKE_TTY": "1" if self.tty else "0"})

    def app(self, platform: Any = None, *, dry_run: bool = False) -> BootstrapApp:
        app = BootstrapApp(repo_root=self.root / "repo", home=self.home, manifest=MANIFEST, dry_run=dry_run)
        app.platform = platform or linux()
        return app

    def calls(self) -> list[str]:
        return self.log.read_text().splitlines()

    def install(self, app: BootstrapApp, dependencies: list[str], **kwargs: Any) -> str:
        options: dict[str, Any] = {"components": [], "skip_dependency_install": False, "deps_only": True, **kwargs}
        app.doctor = lambda **_kwargs: {"issues": []}  # type: ignore[method-assign]
        for name in ("record_hook_python", "apply_overlay"):
            setattr(app, name, lambda: None)
        app.ensure_local_templates = lambda selected: None  # type: ignore[method-assign]
        app.print_next_steps = lambda selected: None  # type: ignore[method-assign]
        with self.env(), mock.patch("bootstrap_app.dependencies.stdin_is_terminal", return_value=self.tty), \
                contextlib.redirect_stdout(io.StringIO()) as output:
            app.apply_install(dependencies=dependencies, **options)
        return output.getvalue()

    def record(self) -> dict[str, Any]:
        return json.loads((self.home / ".local/state/loomatic/installed.json").read_text())

    def test_unattended_run_defers_sudo_steps_and_syncs_the_rest(self) -> None:
        app = self.app()
        output = self.install(app, ["fake-btop", "fake-pv", "fake-jq", "fake-viewer"])
        # Only the probe touched sudo; yay (which calls sudo itself) never ran.
        self.assertEqual([call for call in self.calls() if not call.startswith("brew ")], ["sudo -n true"])
        self.assertIn("brew install fake-jq", self.calls())
        self.assertTrue((self.bin / "fake-jq").exists())
        self.assertEqual(app.pending_sudo, {"fake-btop": ("yay", ["fake-btop"]), "fake-pv": ("yay", ["fake-pv"]), "fake-viewer": ("", ["fake-btop"])})
        last = output.strip().splitlines()[-1]
        self.assertEqual(last, f"[bootstrap] PENDING (needs sudo in an interactive run): yay -S --noconfirm fake-btop fake-pv; "
                               "and after them fake-viewer (needs fake-btop). Everything else is synced; the install record "
                               "does not count them as installed. Run in a terminal: "
                               f"cd {self.root / 'repo'} && python3 installer/sync.py install --yes --home {self.home}")
        self.assertEqual(output.count("PENDING"), 1)
        self.assertNotIn("still unavailable", output)

    def test_sudo_prefixed_package_managers_are_deferred(self) -> None:
        app = self.app()
        output = self.install(app, ["fake-aptpkg", "fake-dnfpkg", "fake-pacpkg"])
        self.assertEqual(self.calls(), ["sudo -n true"])  # asked once, never prompting
        self.assertIn("sudo apt-get install -y fake-aptpkg; sudo dnf install -y fake-dnfpkg; "
                      "sudo pacman -S --noconfirm fake-pacpkg", output)

    def test_passwordless_sudo_installs_unattended(self) -> None:
        self.passwordless = True
        app = self.app()
        output = self.install(app, ["fake-btop", "fake-aptpkg"])
        self.assertEqual(self.calls(), ["sudo -n true", "yay -Syu --noconfirm", "yay -S --noconfirm fake-btop",
                                        "sudo apt-get update", "apt-get update", "sudo apt-get install -y fake-aptpkg",
                                        "apt-get install -y fake-aptpkg"])
        self.assertEqual(app.pending_sudo, {})
        self.assertNotIn("PENDING", output)

    def test_interactive_run_prompts_as_today(self) -> None:
        self.tty = True  # sudo would prompt on the terminal; the fake runs the command
        app = self.app()
        output = self.install(app, ["fake-btop", "fake-aptpkg"])
        self.assertNotIn("sudo -n true", self.calls())
        self.assertIn("yay -S --noconfirm fake-btop", self.calls())
        self.assertIn("sudo apt-get install -y fake-aptpkg", self.calls())
        self.assertEqual(app.pending_sudo, {})
        self.assertNotIn("PENDING", output)

    def test_homebrew_needs_no_sudo(self) -> None:
        platform = MacOSPlatform()
        platform.key, platform.installer_priority = "darwin", ("brew",)
        app = self.app(platform)
        self.install(app, ["fake-jq"])
        self.assertEqual(self.calls(), ["brew install fake-jq"])

    def test_dry_run_probes_nothing(self) -> None:
        app = self.app(dry_run=True)
        output = self.install(app, ["fake-btop"])
        self.assertEqual(self.calls(), [])
        self.assertIn("$ yay -S --noconfirm fake-btop", output)
        self.assertEqual(app.pending_sudo, {})

    def test_record_stays_truthful_until_an_interactive_run(self) -> None:
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "commit": "old", "components": [], "dependencies": ["fake-pv"]}))
        app = self.app()
        app.pinned_head = lambda: "new"  # type: ignore[method-assign]
        output = self.install(app, ["fake-btop", "fake-jq"], deps_only=False, advance_record=True)
        self.assertIn("kept at old", output)
        self.assertEqual((self.record()["commit"], self.record()["dependencies"]), ("old", ["fake-jq", "fake-pv"]))
        # Run again with sudo usable: the commit advances and fake-btop counts as installed.
        self.passwordless = True
        app = self.app()
        app.pinned_head = lambda: "new"  # type: ignore[method-assign]
        self.install(app, ["fake-btop", "fake-jq"], deps_only=False, advance_record=True)
        self.assertEqual((self.record()["commit"], self.record()["dependencies"]), ("new", ["fake-btop", "fake-jq", "fake-pv"]))

    def test_main_exits_pending(self) -> None:
        def run(passwordless: bool) -> int:
            self.passwordless = passwordless
            with self.env(), mock.patch.object(bootstrap, "load_manifest", return_value=MANIFEST), \
                    mock.patch("bootstrap_app.selection.detect_platform", return_value=linux()), \
                    mock.patch("bootstrap_app.dependencies.stdin_is_terminal", return_value=False), \
                    mock.patch.object(BootstrapApp, "doctor", return_value={"issues": []}), \
                    contextlib.redirect_stdout(io.StringIO()):
                return bootstrap.main(["deps", "install", "--yes", "--home", str(self.home), "--dependencies", "fake-btop"])

        self.assertEqual(run(False), PENDING_EXIT)
        self.assertFalse((self.bin / "fake-btop").exists())
        self.assertEqual(run(True), 0)
        self.assertTrue((self.bin / "fake-btop").exists())

    def test_pty_stdin_without_controlling_tty_defers_sudo_as_pending(self) -> None:
        # Regression (carbon-b F5): when stdin (fd 0) is a PTY inherited without a controlling /dev/tty
        # (start_new_session=True -> ENXIO on /dev/tty), bootstrap must not treat stdin as an interactive
        # terminal capable of sudo password prompting; it must probe `sudo -n true` and defer with PENDING_EXIT.
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        probe_script = (
            "import contextlib, io, os, sys\n"
            "from unittest import mock\n"
            "sys.path.insert(0, sys.argv[1])\n"
            "import bootstrap\n"
            "from bootstrap import BootstrapApp\n"
            "from bootstrap_platforms.linux import LinuxPlatform\n"
            "plat = LinuxPlatform()\n"
            "plat.key, plat.installer_priority = 'linux', ('apt-get', 'dnf', 'yay', 'pacman', 'brew')\n"
            "manifest = {'components': {}, 'dependencies': {'fake-aptpkg': {\n"
            "    'detect_commands': ['fake-aptpkg'],\n"
            "    'installers': {'apt-get': {'method': 'package-list', 'packages': ['fake-aptpkg']}},\n"
            "}}}\n"
            "with mock.patch.object(bootstrap, 'load_manifest', return_value=manifest), \\\n"
            "     mock.patch('bootstrap_app.selection.detect_platform', return_value=plat), \\\n"
            "     mock.patch.object(BootstrapApp, 'doctor', return_value={'issues': []}), \\\n"
            "     contextlib.redirect_stdout(io.StringIO()):\n"
            "    rc = bootstrap.main(['deps', 'install', '--yes', '--home', sys.argv[2], '--dependencies', 'fake-aptpkg'])\n"
            "sys.exit(rc)\n"
        )
        # Simulate real sudo failing when /dev/tty cannot be opened (no interactive password prompt possible).
        (self.bin / "sudo").write_text(
            "#!/bin/sh\n"
            "echo \"sudo $*\" >> \"$FAKE_LOG\"\n"
            "if [ \"$1\" = \"-n\" ]; then exit 1; fi\n"
            "echo 'sudo: a terminal is required to read the password' >&2\n"
            "exit 1\n"
        )
        (self.bin / "sudo").chmod(0o755)
        env = {
            **os.environ,
            "PATH": system_path(self.bin),
            "FAKE_LOG": str(self.log),
            "FAKE_BIN": str(self.bin),
            "FAKE_SUDO_N": "1",
            "FAKE_TTY": "0",
        }
        try:
            done = subprocess.run(
                [sys.executable, "-c", probe_script, str(SCRIPTS), str(self.home)],
                stdin=slave,
                capture_output=True,
                text=True,
                env=env,
                start_new_session=True,
                timeout=30,
            )
        finally:
            os.close(slave)
        self.assertEqual(
            done.returncode,
            PENDING_EXIT,
            f"expected PENDING_EXIT ({PENDING_EXIT}) when fd 0 is a PTY with detached /dev/tty, "
            f"got exit {done.returncode}; calls={self.calls()!r}; stderr={done.stderr!r}",
        )
        self.assertEqual(self.calls(), ["sudo -n true"])

    def test_root_without_sudo_installs_linux_packages_directly(self) -> None:
        # Regression (fable-b #15): running as root (euid == 0) in a Linux container without `sudo`
        # must install packages directly instead of deferring as PENDING (unattended) or crashing
        # with FileNotFoundError (interactive).
        (self.bin / "sudo").unlink()
        tools = self.root / "no-sudo-tools"
        tools.mkdir()
        for tool in ("sh", "basename", "chmod"):
            found = shutil.which(tool, path=system_path())
            self.assertIsNotNone(found, f"missing system utility {tool}")
            (tools / tool).symlink_to(Path(found))
        no_sudo_path = f"{self.bin}:{tools}"

        for interactive in (False, True):
            with self.subTest(interactive=interactive):
                self.tty = interactive
                self.log.write_text("")
                target = self.bin / "fake-aptpkg"
                target.unlink(missing_ok=True)
                app = self.app()
                try:
                    with mock.patch("os.geteuid", return_value=0), \
                            mock.patch.dict(os.environ, {"PATH": no_sudo_path, "FAKE_LOG": str(self.log),
                                                         "FAKE_BIN": str(self.bin), "FAKE_SUDO_N": "1",
                                                         "FAKE_TTY": "1" if interactive else "0"}), \
                            mock.patch("bootstrap_app.dependencies.stdin_is_terminal", return_value=interactive), \
                            contextlib.redirect_stdout(io.StringIO()) as output:
                        app.doctor = lambda **_kwargs: {"issues": []}  # type: ignore[method-assign]
                        for name in ("record_hook_python", "apply_overlay"):
                            setattr(app, name, lambda: None)
                        app.ensure_local_templates = lambda selected: None  # type: ignore[method-assign]
                        app.print_next_steps = lambda selected: None  # type: ignore[method-assign]
                        app.apply_install(components=[], dependencies=["fake-aptpkg"],
                                          skip_dependency_install=False, deps_only=True)
                except FileNotFoundError as error:
                    self.fail(f"root install without sudo raised FileNotFoundError: {error}")
                self.assertEqual(app.pending_sudo, {}, f"root install deferred packages as PENDING: {output.getvalue()}")
                self.assertTrue(target.exists(), f"fake-aptpkg was not installed as root; calls={self.calls()!r}")
                self.assertFalse(any(call.startswith("sudo ") for call in self.calls()), self.calls())

    @staticmethod
    def _tar_gz_bytes(files: dict[str, bytes]) -> bytes:
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode="w:gz") as archive:
            for member_name, payload in files.items():
                info = tarfile.TarInfo(name=member_name)
                info.size = len(payload)
                info.mode = 0o755
                archive.addfile(info, io.BytesIO(payload))
        return buf.getvalue()

    def test_linux_gh_falls_back_to_verified_release_when_package_manager_fails(self) -> None:
        # Regression (carbon-b F15): [dependencies.gh] documents a Linux ~/.local/bin/gh fallback
        # ([dependencies.gh.installers.default], method = "gh-release"), but fallback_installer is
        # missing and package-manager failure raises BootstrapError before any fallback runs.
        real_manifest = load_manifest(REPO / "installer/manifest.toml")
        gh_archive = self._tar_gz_bytes({"gh_2.105.0_linux/bin/gh": b"#!/bin/sh\necho 'gh version 2.105.0'\n"})
        (self.bin / "apt-get").write_text(
            "#!/bin/sh\n"
            "echo \"apt-get $*\" >> \"$FAKE_LOG\"\n"
            "if [ \"$1\" = \"install\" ]; then exit 1; fi\n"
            "exit 0\n"
        )
        (self.bin / "apt-get").chmod(0o755)
        self.tty = True
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=real_manifest, dry_run=False)
        app.platform = linux()
        self.assertIsNotNone(
            app.fallback_dependency_installer(real_manifest["dependencies"]["gh"]),
            "[dependencies.gh] has no wired Linux fallback_installer despite documenting gh-release fallback",
        )
        real_which = shutil.which

        def fake_which(cmd: str, *args: Any, **kwargs: Any) -> str | None:
            if cmd == "gh":
                return None
            return real_which(cmd, *args, **kwargs)

        with self.env(), mock.patch("bootstrap_app.dependencies.stdin_is_terminal", return_value=True), \
                mock.patch("shutil.which", side_effect=fake_which), \
                mock.patch.object(bootstrap_downloads, "fetch", return_value=gh_archive), \
                contextlib.redirect_stdout(io.StringIO()):
            try:
                app.install_dependency("gh")
            except BootstrapError as error:
                self.fail(f"gh package failure did not fall back to Linux gh-release: {error}")
        self.assertTrue((self.home / ".local/bin/gh").is_file(), "gh fallback binary was not installed into ~/.local/bin/gh")

    def test_unattended_linux_uses_no_sudo_fallback_for_neovim_and_gh(self) -> None:
        # Regression (carbon-b F15): on unattended Linux without passwordless sudo, dependencies that
        # declare a verified no-sudo user-local Linux fallback (neovim -> linux-upstream, gh -> gh-release)
        # must run that fallback instead of deferring to pending_sudo.
        real_manifest = load_manifest(REPO / "installer/manifest.toml")
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=real_manifest, dry_run=False)
        app.platform = linux()
        nvim_bin_path = app.value_for_host(
            real_manifest["dependencies"]["neovim"]["installers"]["linux-upstream"]["binary_paths"],
            description="archive binary path",
        )
        nvim_archive = self._tar_gz_bytes({nvim_bin_path: b"#!/bin/sh\necho 'NVIM v0.12.6'\n"})
        gh_archive = self._tar_gz_bytes({"gh_2.105.0_linux/bin/gh": b"#!/bin/sh\necho 'gh version 2.105.0'\n"})

        def fake_fetch(url: str, *, sha256: str) -> bytes:
            return nvim_archive if "neovim" in url else gh_archive

        real_which = shutil.which

        def fake_which(cmd: str, *args: Any, **kwargs: Any) -> str | None:
            if cmd in ("nvim", "gh"):
                return None
            return real_which(cmd, *args, **kwargs)

        with self.env(), mock.patch("bootstrap_app.dependencies.stdin_is_terminal", return_value=False), \
                mock.patch("shutil.which", side_effect=fake_which), \
                mock.patch.object(bootstrap_downloads, "fetch", side_effect=fake_fetch), \
                contextlib.redirect_stdout(io.StringIO()):
            app.install_dependency("neovim")
            app.install_dependency("gh")

        self.assertNotIn("neovim", app.pending_sudo, "neovim was deferred to pending_sudo instead of using linux-upstream fallback")
        self.assertNotIn("gh", app.pending_sudo, "gh was deferred to pending_sudo instead of using gh-release fallback")
        self.assertTrue((self.home / ".local/bin/nvim").exists(), "neovim fallback link was not installed")
        self.assertTrue((self.home / ".local/bin/gh").is_file(), "gh fallback binary was not installed")


if __name__ == "__main__":
    unittest.main()
