#!/usr/bin/env python3
"""The package lists (#171, stage 8a) and the steps of an explicit install that read them.

The table below is the one manifest and package-list check: each 8a pull request moves its inventory rows
(docs/bootstrap.md, "Package sources") into it, and it holds the manifest's `packages`, installer/Brewfile and
Brewfile.optional, linux-packages.txt, mise.toml with mise.lock, and uv-tools.toml to exactly those rows. The steps run
against fake brew, mise, uv, pacman and sudo first on PATH, each recording its calls; homes and every MISE_* directory
are temporary, so the real ~/.local/share/mise is never touched.
"""
from __future__ import annotations

import contextlib
import importlib
import io
import os
import shutil
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import ModuleType
from typing import Any
from unittest import mock

import bootstrap
from bootstrap import BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.dependencies import PENDING_EXIT
from bootstrap_manifest import validate_manifest
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform
from gate_python import python_dir

ROOT = Path(__file__).resolve().parents[2]
INSTALLER = ROOT / "installer"
CUTOFF = "2026-12-01T00:00:00Z"
# Inventory rows moved so far: component -> its entries per list (row numbers of docs/bootstrap.md's inventory).
PACKAGES = {
    "posting": {"uv": ["posting"]},  # row 6
    "lazydocker": {"mise": ["aqua:jesseduffield/lazydocker"], "brew": ["mise"], "distro": ["mise"]},  # row 7
    "harlequin": {"uv": ["harlequin"]},  # row 9
}
# The lists' entries, exactly.
BREW = {"installer/Brewfile": ['brew "mise"'], "installer/Brewfile.optional": []}
DISTRO = ["mise"]
MISE = {"aqua:jesseduffield/lazydocker": "0.25.2"}
# Each mise key's locked downloads are its upstream's own release assets.
MISE_URLS = {"aqua:jesseduffield/lazydocker": "https://github.com/jesseduffield/lazydocker/releases/download/v0.25.2/"}
# The manifest dependencies a component still takes for its package lists (uv runs uv-tools.toml until it moves).
COMPONENT_DEPENDENCIES = {"posting": ["uv"], "harlequin": ["uv"], "lazydocker": None}
UV = {
    "posting": {"package": "posting==2.11.1", "python": "3.13", "exclude-newer": CUTOFF},
    "harlequin": {"package": "harlequin==2.18.0", "python": "3.13", "exclude-newer": CUTOFF,
                  "with": ["harlequin-postgres==1.6.0"]},
}
# Optional groups are opt-in components, never a platform default or an alias (G7).
OPT_IN = ("posting", "lazydocker", "harlequin")
# Former manifest dependencies whose install code left with their move.
MOVED = ("posting", "lazydocker", "harlequin")
LOCK_PLATFORMS = ("linux-arm64", "linux-x64", "macos-arm64", "macos-x64")
MISE_DIRS = ("MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR")
# The system tools the install and the fakes use, linked into a directory of their own: no system directory is on
# PATH, so a real mise, uv, brew, pacman or sudo of the machine is never found.
SYSTEM_TOOLS = ("sh", "env", "cat", "mkdir", "chmod", "basename", "git")
# Any download through Python's urllib fails fast instead of reaching the network.
NO_NETWORK = {name: "http://127.0.0.1:9" for name in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
                                                      "all_proxy", "ALL_PROXY")}

# Each fake appends its argv to $FAKE_LOG; mise also its view of the environment and working directory.
FAKE = """#!/bin/sh
printf '%s\\n' "$(basename "$0") $*" >> "$FAKE_LOG"
"""
FAKE_MISE = FAKE + """printf 'mise-env %s %s %s %s\\n' "$MISE_GLOBAL_CONFIG_FILE" "$MISE_LOCKED" "$MISE_DATA_DIR" "$PWD" >> "$FAKE_LOG"
case "$1" in
  install) mkdir -p "$FAKE_INSTALLS/lazydocker/0.25.2" && printf '#!/bin/sh\\necho lazydocker\\n' > "$FAKE_INSTALLS/lazydocker/0.25.2/lazydocker" && chmod 755 "$FAKE_INSTALLS/lazydocker/0.25.2/lazydocker" && printf 'license\\n' > "$FAKE_INSTALLS/lazydocker/0.25.2/LICENSE" ;;
  bin-paths) echo "$FAKE_INSTALLS/lazydocker/0.25.2" ;;
esac
"""
FAKE_UV = FAKE + """[ "$1" = "--version" ] && echo "uv 0.13.9"
[ "$1" = "tool" ] && printf 'uv-env %s %s\\n' "$UV_TOOL_DIR" "$UV_TOOL_BIN_DIR" >> "$FAKE_LOG"
exit 0
"""
# pacman -T prints the unsatisfied packages ($FAKE_MISSING) and exits 127 when there are any.
FAKE_PACMAN = FAKE + """if [ "$1" = "-T" ] && [ -n "$FAKE_MISSING" ]; then echo "$FAKE_MISSING"; exit 127; fi
exit 0
"""
FAKE_BREW = FAKE + """for arg in "$@"; do case "$arg" in --file=*) cat "${arg#--file=}" >> "$FAKE_LOG" ;; esac; done
"""


def package_lists() -> ModuleType:
    """The package_lists module; missing, the check fails as an assertion, not as a collection error."""
    try:
        return importlib.import_module("package_lists")
    except ImportError as error:
        raise AssertionError(f"installer/lib/loomatic_installer/package_lists.py is missing: {error}") from error


def read_toml(relative: str) -> dict[str, Any]:
    path = ROOT / relative
    if not path.is_file():
        raise AssertionError(f"{relative} is missing")
    return tomllib.loads(path.read_text())


def entries(relative: str) -> list[str]:
    path = ROOT / relative
    if not path.is_file():
        raise AssertionError(f"{relative} is missing")
    return [line.split("#", 1)[0].strip() for line in path.read_text().splitlines()
            if line.split("#", 1)[0].strip()]


class PackageListTableTests(unittest.TestCase):
    def test_the_manifest_and_the_lists_hold_exactly_the_moved_rows(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        self.assertEqual(validate_manifest(manifest), [])
        declared = {name: config["packages"] for name, config in manifest["components"].items()
                    if config.get("packages")}
        self.assertEqual(declared, PACKAGES)
        for name, wanted in COMPONENT_DEPENDENCIES.items():
            self.assertEqual(manifest["components"][name].get("dependencies"), wanted, name)
        for relative, lines in BREW.items():
            self.assertEqual(entries(relative), lines, relative)
        self.assertEqual(entries("installer/linux-packages.txt"), DISTRO)
        self.assertEqual(read_toml("installer/mise.toml"), {"tools": MISE})
        self.assertEqual(read_toml("installer/uv-tools.toml"), {"tools": UV})
        # The install code of a moved row left with it: no dependency table, alias or default names it.
        for name in MOVED:
            self.assertNotIn(name, manifest["dependencies"])
            for alias, names in manifest["aliases"]["dependencies"].items():
                self.assertNotIn(name, names, alias)
        for name in OPT_IN:
            for platform, names in manifest["defaults"]["components"].items():
                self.assertNotIn(name, names, f"{name} is a {platform} default")
        lists = package_lists()
        self.assertEqual(lists.problems(lists.load(ROOT), manifest), [])

    def test_the_mise_lock_is_readable_by_the_oldest_mise_and_covers_every_platform(self) -> None:
        lock = read_toml("installer/mise.lock")
        # mise 2026.11.8 reads lockfile format 4 at most (docs/bootstrap.md, "mise rules"): never mise lock --upgrade.
        self.assertLessEqual(lock["lockfile_version"], 4)
        for key, version in MISE.items():
            locked = [entry for entry in lock["tools"][key] if entry["version"] == version]
            self.assertEqual(len(locked), 1, key)
            for platform in LOCK_PLATFORMS:
                entry = locked[0].get(f"platforms.{platform}", {})
                self.assertRegex(entry.get("checksum", ""), r"^sha256:[0-9a-f]{64}$", f"{key} {platform}")
                self.assertTrue(entry.get("url", "").startswith(MISE_URLS[key]), f"{key} {platform}")

    def test_inconsistent_lists_are_problems(self) -> None:
        lists = package_lists()
        manifest = load_manifest(INSTALLER / "manifest.toml")
        cases = {
            "lockfile_version must be at most 4": ("installer/mise.lock", "lockfile_version = 4", "lockfile_version = 5"),
            "belongs to no component's packages": ("installer/linux-packages.txt", "\nmise\n", "\nmise\ngit\n"),
            "never a registry short name": ("installer/mise.toml", '"aqua:jesseduffield/lazydocker"', '"lazydocker"'),
            "tools.posting.package must be": ("installer/uv-tools.toml", "posting==2.11.1", "posting>=2.11.1"),
            "tools.posting.exclude-newer": ("installer/uv-tools.toml", f'exclude-newer = "{CUTOFF}"\n\n',
                                            'exclude-newer = "yesterday"\n\n'),
            "no sha256 checksum for linux-x64": ("installer/mise.lock", 'checksum = "sha256:0d9dbfc2',
                                                 'checksum = "md5:0d9dbfc2'),
        }
        for expected, (relative, old, new) in cases.items():
            with self.subTest(expected), tempfile.TemporaryDirectory() as raw:
                root = Path(raw)
                for name in ("Brewfile", "Brewfile.optional", "linux-packages.txt", "mise.toml", "mise.lock",
                             "uv-tools.toml"):
                    (root / "installer").mkdir(exist_ok=True)
                    shutil.copy(INSTALLER / name, root / "installer" / name)
                text = (root / relative).read_text()
                self.assertIn(old, text)
                (root / relative).write_text(text.replace(old, new, 1))
                found = lists.problems(lists.load(root), manifest)
                self.assertTrue(any(expected in issue for issue in found), found)


class PackageStepTests(unittest.TestCase):
    def setUp(self) -> None:
        tempdir = tempfile.TemporaryDirectory(prefix="package-lists-")
        self.addCleanup(tempdir.cleanup)
        self.root = Path(tempdir.name).resolve()
        self.home, self.bin, self.log = self.root / "home", self.root / "bin", self.root / "calls.log"
        self.home.mkdir()
        self.bin.mkdir()
        self.log.touch()
        self.tools = self.root / "tools"
        self.tools.mkdir()
        for tool in SYSTEM_TOOLS:
            found = shutil.which(tool)
            if found is None:
                raise AssertionError(f"{tool} is not on PATH: these tests need it")
            (self.tools / tool).symlink_to(found)
        self.installs = self.root / "mise/installs"
        self.missing = ""
        for name, body in (("mise", FAKE_MISE), ("uv", FAKE_UV), ("pacman", FAKE_PACMAN), ("brew", FAKE_BREW),
                           ("sudo", FAKE)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)

    def env(self, home: Path | None = None) -> dict[str, str]:
        isolated = {name: str(self.root / "mise" / name.lower()) for name in MISE_DIRS}
        return {"PATH": os.pathsep.join((str(self.bin), str(self.tools), str(python_dir()))), "HOME": str(home or self.home), "FAKE_LOG": str(self.log),
                "FAKE_INSTALLS": str(self.installs), "FAKE_MISSING": self.missing, **isolated, **NO_NETWORK}

    def calls(self, prefix: str = "") -> list[str]:
        return [line for line in self.log.read_text().splitlines() if line.startswith(prefix)]

    def install(self, platform: Any, components: str, *, home: Path | None = None,
                extra: tuple[str, ...] = ()) -> tuple[int, str]:
        output = io.StringIO()
        with mock.patch.dict(os.environ, self.env(home), clear=True), \
                mock.patch("bootstrap_app.selection.detect_platform", return_value=platform), \
                contextlib.redirect_stdout(output):
            try:
                code = bootstrap.main(["install", "--yes", "--home", str(self.home), "--components", components,
                                       "--dependencies", "none", *extra])
            except (BootstrapError, OSError) as error:  # a failed install: exit 1, as installer/sync.py reports it
                code = 1
                print(f"bootstrap error: {error}")
        return code, output.getvalue()

    @staticmethod
    def linux() -> LinuxPlatform:
        platform = LinuxPlatform()
        platform.key, platform.installer_priority = "linux", ("pacman",)
        return platform

    @staticmethod
    def macos() -> MacOSPlatform:
        platform = MacOSPlatform()
        platform.key, platform.installer_priority = "darwin", ("brew",)
        return platform

    def test_an_explicit_install_runs_mise_locked_and_uv_tools_for_the_selection_only(self) -> None:
        code, output = self.install(self.linux(), "lazydocker,posting,harlequin")
        self.assertEqual(code, 0, output[-3000:])
        # mise on PATH satisfies the distro mise entry: no package query, no sudo, no Homebrew.
        self.assertEqual(self.calls("pacman") + self.calls("sudo") + self.calls("brew"), [])
        self.assertEqual(self.calls("mise "), ["mise install --locked aqua:jesseduffield/lazydocker",
                                               "mise bin-paths aqua:jesseduffield/lazydocker"])
        seen = self.calls("mise-env ")
        self.assertTrue(seen, "mise did not run")
        config, locked, data, cwd = seen[0].split()[1:]
        self.assertEqual((config, locked), (str(INSTALLER / "mise.toml"), "1"))
        self.assertEqual(data, self.env()["MISE_DATA_DIR"])  # this user's home: the caller's MISE_* directories
        self.assertFalse(Path(cwd).resolve().is_relative_to(ROOT), "mise ran where a project config could join")
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [
            f"uv tool install --no-progress --python 3.13 --exclude-newer {CUTOFF} --with harlequin-postgres==1.6.0 "
            "harlequin==2.18.0",
            f"uv tool install --no-progress --python 3.13 --exclude-newer {CUTOFF} posting==2.11.1"])
        # uv's tool environments and their links are the home's.
        self.assertEqual(set(self.calls("uv-env ")), {f"uv-env {self.home}/.local/share/uv/tools {self.home}/.local/bin"})
        link = self.home / ".local/bin/lazydocker"
        self.assertTrue(link.is_symlink(), "lazydocker is not linked into ~/.local/bin")
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertFalse((self.home / ".local/bin/LICENSE").exists())
        self.assertTrue((self.home / ".local/state/loomatic/lazydocker.installed").is_file())
        self.assertTrue((self.home / ".config/posting/config.yaml").is_file())

    def test_a_former_archive_link_moves_to_the_backup(self) -> None:
        former = self.home / ".local/share/lazydocker/0.25.2/lazydocker"
        former.parent.mkdir(parents=True)
        former.write_text("#!/bin/sh\n")
        former.chmod(0o755)
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        link.symlink_to(former)
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertIn(f"Backing up {link} to ", output)

    def test_another_home_keeps_mise_state_under_it(self) -> None:
        other = self.root / "user"
        other.mkdir()
        code, output = self.install(self.linux(), "lazydocker", home=other)
        self.assertEqual(code, 0, output[-3000:])
        seen = self.calls("mise-env ")
        self.assertTrue(seen, "mise did not run")
        self.assertEqual(seen[0].split()[3], str(self.home / ".local/share/mise"))

    def test_a_missing_distro_package_is_named_with_its_command_and_the_run_is_pending(self) -> None:
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker,posting")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertEqual(self.calls("pacman"), ["pacman -T mise"])
        self.assertEqual(self.calls("sudo"), [], "the installer ran sudo")
        self.assertEqual(output.strip().splitlines()[-1],
                         "[bootstrap] PENDING (distro packages the installer never installs, it runs no sudo): "
                         "sudo pacman -S --needed mise; everything else is synced. Then rerun: "
                         f"cd {ROOT} && python3 installer/sync.py install --yes")
        self.assertIn("Not installing aqua:jesseduffield/lazydocker now: mise is missing", output)
        # The rest ran: posting from uv-tools.toml and its configuration.
        self.assertEqual(len([call for call in self.calls("uv ") if " tool install " in call]), 1)
        self.assertTrue((self.home / ".config/posting/config.yaml").is_file())

    def test_macos_bundles_only_the_selected_brewfile_entries(self) -> None:
        code, output = self.install(self.macos(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        self.assertRegex(bundle[0], r"^brew bundle install --no-upgrade --file=\S+/Brewfile$")
        log = self.log.read_text().splitlines()
        self.assertEqual(log[log.index(bundle[0]) + 1:log.index(bundle[0]) + 2], ['brew "mise"'])
        self.assertEqual(self.calls("pacman"), [])
        self.assertIn("mise install --locked aqua:jesseduffield/lazydocker", self.calls("mise "))

    def test_the_configuration_only_sync_runs_no_package_step(self) -> None:
        code, output = self.install(self.linux(), "lazydocker,posting,harlequin", extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        skipped = [line for line in output.splitlines() if "package lists skipped" in line]
        self.assertEqual(skipped, ["[bootstrap] Configuration only: package lists skipped (brew bundle, the "
                                   "distro-package check, mise install --locked, uv tool install: mise, "
                                   "aqua:jesseduffield/lazydocker, harlequin, posting); an explicit install runs them: "
                                   "installer/sync.py install --yes"])

    def test_a_selection_without_package_lists_runs_no_package_step(self) -> None:
        code, output = self.install(self.linux(), "git")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("mise") + self.calls("pacman") + self.calls("brew"), [])
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [])

    def test_a_dry_run_runs_no_package_manager(self) -> None:
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker,posting", extra=("--dry-run",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        self.assertIn("$ mise install --locked aqua:jesseduffield/lazydocker", output)
        self.assertIn("Would check the distro packages mise (pacman -T)", output)


class PackageSelectionTests(unittest.TestCase):
    def test_entries_follow_the_platform(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=manifest, dry_run=True)
            self.assertTrue(hasattr(app, "package_selection"), "the installer has no package-list selection")
            for platform, expected in (
                    ("linux", {"brew": [], "distro": ["mise"], "mise": ["aqua:jesseduffield/lazydocker"],
                               "uv": ["harlequin", "posting"]}),
                    ("darwin", {"brew": ["mise"], "distro": [], "mise": ["aqua:jesseduffield/lazydocker"],
                                "uv": ["harlequin", "posting"]})):
                app.platform.key = platform
                self.assertEqual(app.package_selection(["posting", "lazydocker", "harlequin", "git"]), expected)
            self.assertEqual(app.package_selection(["git", "zsh"]), {"brew": [], "distro": [], "mise": [], "uv": []})


if __name__ == "__main__":
    unittest.main()
