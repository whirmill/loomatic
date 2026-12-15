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
import json
import os
import shlex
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
    # rows 10-16; row 17 (az-log-analytics) is a manual step (docs/bootstrap.md, "az-log-analytics")
    "kubernetes-azure": {"mise": ["aqua:kubernetes/kubernetes/kubectl", "aqua:helm/helm", "aqua:Azure/kubelogin",
                                  "aqua:derailed/k9s", "aqua:stern/stern", "aqua:argoproj/argo-cd"],
                         "uv": ["azure-cli"], "brew": ["mise"], "distro": ["mise"]},
}
# The lists' entries, exactly.
BREW = {"installer/Brewfile": ['brew "mise"'], "installer/Brewfile.optional": []}
DISTRO = ["mise"]
# The key, its pin, and the executable the fake mise installs for it.
MISE = {"aqua:jesseduffield/lazydocker": "0.25.2", "aqua:kubernetes/kubernetes/kubectl": "1.37.4",
        "aqua:helm/helm": "4.3.3", "aqua:Azure/kubelogin": "0.2.22", "aqua:derailed/k9s": "0.60.0",
        "aqua:stern/stern": "1.35.0", "aqua:argoproj/argo-cd": "3.6.6"}
EXECUTABLES = {"aqua:jesseduffield/lazydocker": "lazydocker", "aqua:kubernetes/kubernetes/kubectl": "kubectl",
               "aqua:helm/helm": "helm", "aqua:Azure/kubelogin": "kubelogin", "aqua:derailed/k9s": "k9s",
               "aqua:stern/stern": "stern", "aqua:argoproj/argo-cd": "argocd"}
# Each mise key's locked downloads are its upstream's own release assets: Azure/kubelogin's, never int128's (F11).
MISE_URLS = {"aqua:jesseduffield/lazydocker": "https://github.com/jesseduffield/lazydocker/releases/download/v0.25.2/",
             "aqua:kubernetes/kubernetes/kubectl": "https://dl.k8s.io/v1.37.4/bin/",
             "aqua:helm/helm": "https://get.helm.sh/helm-v4.3.3-",
             "aqua:Azure/kubelogin": "https://github.com/Azure/kubelogin/releases/download/v0.2.22/",
             "aqua:derailed/k9s": "https://github.com/derailed/k9s/releases/download/v0.60.0/",
             "aqua:stern/stern": "https://github.com/stern/stern/releases/download/v1.35.0/",
             "aqua:argoproj/argo-cd": "https://github.com/argoproj/argo-cd/releases/download/v3.6.6/"}
# The manifest dependencies a component still takes for its package lists (uv runs uv-tools.toml until it moves).
COMPONENT_DEPENDENCIES = {"posting": ["uv"], "harlequin": ["uv"], "lazydocker": None, "kubernetes-azure": ["uv"]}
UV = {
    "posting": {"package": "posting==2.11.1", "python": "3.13", "exclude-newer": CUTOFF},
    "harlequin": {"package": "harlequin==2.18.0", "python": "3.13", "exclude-newer": CUTOFF,
                  "with": ["harlequin-postgres==1.6.0"]},
    # az extension add runs pip in az's environment (the manual az-log-analytics step).
    "azure-cli": {"package": "azure-cli==2.94.1", "python": "3.13", "exclude-newer": "2026-12-09T00:00:00Z",
                  "with": ["pip==26.3"]},
}
# Optional groups are opt-in components, never a platform default or an alias (G7).
OPT_IN = ("posting", "lazydocker", "harlequin", "kubernetes-azure")
# Former manifest dependencies whose install code left with their move (az-log-analytics: to a manual step).
MOVED = ("posting", "lazydocker", "harlequin", "kubectl", "helm", "kubelogin", "k9s", "stern", "argocd", "azure-cli",
         "az-log-analytics")
# The former names an overlay or --dependencies may still use -> the components carrying them now (empty: manual).
RETIRED = {"argocd": ["kubernetes-azure"], "az-log-analytics": [], "azure-cli": ["kubernetes-azure"],
           "helm": ["kubernetes-azure"], "k9s": ["kubernetes-azure"], "kubectl": ["kubernetes-azure"],
           "kubelogin": ["kubernetes-azure"], "kubernetes-azure": ["kubernetes-azure"], "stern": ["kubernetes-azure"]}
LOCK_PLATFORMS = ("linux-arm64", "linux-x64", "macos-arm64", "macos-x64")
MISE_DIRS = ("MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR")
# The system tools the install and the fakes use, linked into a directory of their own: no system directory is on
# PATH, so a real mise, uv, brew, pacman or sudo of the machine is never found.
SYSTEM_TOOLS = ("sh", "env", "cat", "mkdir", "chmod", "basename", "git", "ls")
# Any download through Python's urllib fails fast instead of reaching the network.
NO_NETWORK = {name: "http://127.0.0.1:9" for name in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
                                                      "all_proxy", "ALL_PROXY")}

# Each fake appends its argv to $FAKE_LOG; mise also its view of the environment and working directory, its whole
# environment at install ($FAKE_LOG.env) and what its configuration directory holds ($FAKE_LOG.config-dir). It installs
# under $MISE_DATA_DIR/installs, as mise does.
FAKE = """#!/bin/sh
printf '%s\\n' "$(basename "$0") $*" >> "$FAKE_LOG"
"""
FAKE_MISE = FAKE + """printf 'mise-env %s %s %s %s\\n' "$MISE_GLOBAL_CONFIG_FILE" "$MISE_LOCKED" "$MISE_DATA_DIR" "$PWD" >> "$FAKE_LOG"
installs="$MISE_DATA_DIR/installs"
tool() {
  case "$1" in
""" + "".join(f"    {key}) echo {EXECUTABLES[key]} {version} ;;\n" for key, version in MISE.items()) + """  esac
}
case "$1" in
  install) env > "$FAKE_LOG.env"; ls -A "$MISE_CONFIG_DIR" > "$FAKE_LOG.config-dir"; shift 2
    for key in "$@"; do
      set -- $(tool "$key"); dir="$installs/$1/$2"
      mkdir -p "$dir" && printf '#!/bin/sh\\necho %s\\n' "$1" > "$dir/$1" && chmod 755 "$dir/$1" && printf 'license\\n' > "$dir/LICENSE"
    done ;;
  bin-paths) set -- $(tool "$2"); echo "$installs/$1/$2" ;;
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
        self.assertEqual(manifest.get("retired", {}).get("dependencies"), RETIRED)
        lists = package_lists()
        self.assertEqual(lists.problems(lists.load(ROOT), manifest), [])

    def test_the_mise_lock_is_readable_by_the_oldest_mise_and_covers_every_platform(self) -> None:
        lock = read_toml("installer/mise.lock")
        # mise 2026.11.8 reads lockfile format 4 at most (docs/bootstrap.md, "mise rules"): never mise lock --upgrade.
        self.assertLessEqual(lock["lockfile_version"], 4)
        for key, version in MISE.items():
            self.assertIn(key, lock["tools"], "installer/mise.lock does not lock it")
            locked = [entry for entry in lock["tools"][key] if entry["version"] == version]
            self.assertEqual(len(locked), 1, key)
            for platform in LOCK_PLATFORMS:
                entry = locked[0].get(f"platforms.{platform}", {})
                self.assertRegex(entry.get("checksum", ""), r"^sha256:[0-9a-f]{64}$", f"{key} {platform}")
                self.assertTrue(entry.get("url", "").startswith(MISE_URLS[key]), f"{key} {platform}")

    def test_a_retired_dependency_maps_only_to_components_and_is_no_current_name(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        self.assertIn("dependencies", manifest.get("retired", {}), "installer/manifest.toml has no [retired.dependencies]")
        for mutate, expected in (
                (lambda retired: retired["dependencies"].__setitem__("git", []), "retired.dependencies.git is still"),
                (lambda retired: retired["dependencies"].__setitem__("agent-checks", []),
                 "retired.dependencies.agent-checks is still"),
                (lambda retired: retired["dependencies"].__setitem__("kubectl", ["kubectl"]),
                 "retired.dependencies.kubectl must list the component names"),
                (lambda retired: retired["dependencies"].__setitem__("helm", "kubernetes-azure"),
                 "retired.dependencies.helm must list the component names"),
                (lambda retired: retired.__setitem__("components", {}), "retired must hold only a dependencies table")):
            with self.subTest(expected):
                broken = load_manifest(INSTALLER / "manifest.toml")
                mutate(broken["retired"])
                self.assertTrue(any(expected in issue for issue in validate_manifest(broken)),
                                validate_manifest(broken))
        self.assertEqual(validate_manifest(manifest), [])

    def test_inconsistent_lists_are_problems(self) -> None:
        lists = package_lists()
        manifest = load_manifest(INSTALLER / "manifest.toml")
        lock_format = "lockfile_version must be an integer from 1 to 4"
        lazydocker = '"aqua:jesseduffield/lazydocker" = "0.25.2"'
        cases = [
            (lock_format, "installer/mise.lock", "lockfile_version = 4", "lockfile_version = 5"),
            (lock_format, "installer/mise.lock", "lockfile_version = 4", "lockfile_version = true"),
            (lock_format, "installer/mise.lock", "lockfile_version = 4", "lockfile_version = 0"),
            ("belongs to no component's packages", "installer/linux-packages.txt", "\nmise\n", "\nmise\ngit\n"),
            ("never a registry short name", "installer/mise.toml", '"aqua:jesseduffield/lazydocker"', '"lazydocker"'),
            # mise's name is macos: darwin would match no platform and skip every checksum check.
            ("os names darwin", "installer/mise.toml", lazydocker,
             '"aqua:jesseduffield/lazydocker" = { version = "0.25.2", os = ["linux", "darwin"] }'),
            ("tools.posting.package must be", "installer/uv-tools.toml", "posting==2.11.1", "posting>=2.11.1"),
            ("tools.posting.exclude-newer", "installer/uv-tools.toml", f'exclude-newer = "{CUTOFF}"\n\n',
             'exclude-newer = "yesterday"\n\n'),
            ("no sha256 checksum for linux-x64", "installer/mise.lock", 'checksum = "sha256:0d9dbfc2',
             'checksum = "md5:0d9dbfc2'),
        ]
        for expected, relative, old, new in cases:
            with self.subTest(expected, new=new), tempfile.TemporaryDirectory() as raw:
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
        self.installs = self.root / "mise/mise_data_dir/installs"  # under MISE_DATA_DIR (env), as mise installs
        self.missing = ""
        for name, body in (("mise", FAKE_MISE), ("uv", FAKE_UV), ("pacman", FAKE_PACMAN), ("brew", FAKE_BREW),
                           ("sudo", FAKE)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)

    def env(self, home: Path | None = None) -> dict[str, str]:
        isolated = {name: str(self.root / "mise" / name.lower()) for name in MISE_DIRS}
        return {"PATH": os.pathsep.join((str(self.bin), str(self.tools), str(python_dir()))),
                "HOME": str(home or self.home), "FAKE_LOG": str(self.log), "FAKE_MISSING": self.missing, **isolated,
                **NO_NETWORK}

    def calls(self, prefix: str = "") -> list[str]:
        return [line for line in self.log.read_text().splitlines() if line.startswith(prefix)]

    def install(self, platform: Any, components: str, *, home: Path | None = None,
                extra: tuple[str, ...] = (), home_arg: Path | None = None,
                environ: dict[str, str] | None = None) -> tuple[int, str]:
        return self.main(platform, ["install", "--yes", "--home", str(home_arg or self.home), "--components", components,
                                    "--dependencies", "none", *extra], home=home, environ=environ)

    def main(self, platform: Any, argv: list[str], *, home: Path | None = None,
             environ: dict[str, str] | None = None) -> tuple[int, str]:
        output = io.StringIO()
        with mock.patch.dict(os.environ, {**self.env(home), **(environ or {})}, clear=True), \
                mock.patch("bootstrap_app.selection.detect_platform", return_value=platform), \
                contextlib.redirect_stdout(output):
            try:
                code = bootstrap.main(argv)
            except (BootstrapError, OSError) as error:  # a failed install: exit 1, as installer/sync.py reports it
                code = 1
                print(f"bootstrap error: {error}")
        return code, output.getvalue()

    def record(self) -> dict[str, Any]:
        return json.loads((self.home / ".local/state/loomatic/installed.json").read_text())

    def rerun(self, platform: Any, output: str) -> tuple[int, str]:
        """Run the command the PENDING line prints (`cd <repo> && python3 installer/sync.py ...`) as printed."""
        line = output.strip().splitlines()[-1]
        command = line.partition("Then rerun: ")[2]
        directory, _, sync = command.partition(" && ")
        self.assertEqual(directory, f"cd {ROOT}", line)
        argv = shlex.split(sync)
        self.assertEqual(argv[:2], ["python3", "installer/sync.py"], line)
        return self.main(platform, argv[2:])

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

    def test_kubernetes_azure_installs_its_toolchain_from_mise_and_uv_tools(self) -> None:
        keys = PACKAGES["kubernetes-azure"]["mise"]
        for run in ("first", "repeat"):
            with self.subTest(run):
                self.log.write_text("")
                code, output = self.install(self.linux(), "kubernetes-azure")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("pacman") + self.calls("sudo") + self.calls("brew"), [])
                self.assertEqual(self.calls("mise "), [f"mise install --locked {' '.join(keys)}",
                                                       *(f"mise bin-paths {key}" for key in keys)])
                self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [
                    "uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-09T00:00:00Z --with pip==26.3 "
                    "azure-cli==2.94.1"])
                for key in keys:
                    name = EXECUTABLES[key]
                    self.assertEqual(os.readlink(self.home / ".local/bin" / name),
                                     str(self.installs / name / MISE[key] / name), key)
                self.assertFalse((self.home / ".local/bin/LICENSE").exists())
                self.assertTrue((self.home / ".local/state/loomatic/kubernetes-azure.installed").is_file())
                self.assertIn("kubernetes-azure", self.record()["components"])
                self.assertNotIn("Backing up", output)  # the repeat run replaces nothing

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

    def backups(self, name: str) -> list[Path]:
        """The files called name in the run backups (bootstrap backup directories under the state directory)."""
        return [path for path in (self.home / ".local/state").rglob(name) if "backup" in str(path)]

    def test_a_users_own_file_moves_to_the_backup(self) -> None:
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        link.write_text("#!/bin/sh\necho mine\n")
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertIn(f"Backing up {link} to ", output)
        self.assertEqual([path.read_text() for path in self.backups("lazydocker")], ["#!/bin/sh\necho mine\n"])

    def test_a_dangling_former_archive_link_moves_to_the_backup(self) -> None:
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        link.symlink_to(self.home / ".local/share/lazydocker/0.25.2/lazydocker")  # its directory already deleted
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertIn(f"Backing up {link} to ", output)
        self.assertEqual([os.readlink(path) for path in self.backups("lazydocker")],
                         [str(self.home / ".local/share/lazydocker/0.25.2/lazydocker")])

    def test_a_link_to_another_mise_version_is_replaced_without_a_backup(self) -> None:
        # MISE_DATA_DIR reached through a symlinked parent too (macOS's /var and /private/var): still mise's.
        alias = self.root / "alias"
        alias.symlink_to(self.installs.parent)
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        for case, installs, live in (("live", self.installs, True), ("dangling", self.installs, False),
                                     ("through a symlinked parent", alias / "installs", False)):
            with self.subTest(case):
                older = installs / "lazydocker/0.25.1/lazydocker"
                if live:
                    older.parent.mkdir(parents=True, exist_ok=True)
                    older.write_text("#!/bin/sh\n")
                link.unlink(missing_ok=True)
                link.symlink_to(older)
                code, output = self.install(self.linux(), "lazydocker")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
                self.assertNotIn("Backing up", output)
                if live:
                    shutil.rmtree(older.parent)
        self.assertEqual(self.backups("lazydocker"), [])

    def test_dangling_links_into_mise_installs_are_pruned_and_no_other_link(self) -> None:
        bin_dir = self.home / ".local/bin"
        bin_dir.mkdir(parents=True)
        alias = self.root / "alias"
        alias.symlink_to(self.installs.parent)
        live = self.installs / "other/1.0/other"
        live.parent.mkdir(parents=True)
        live.write_text("#!/bin/sh\n")
        links = {
            "gone": (self.installs / "gone/1.0/gone", False),  # a mise uninstall left it: pruned
            "gone-relative": (Path(os.path.relpath(self.installs / "gone/1.0/x", bin_dir)), False),
            "gone-aliased": (alias / "installs/gone/1.0/y", False),
            "other": (live, True),  # live: kept
            "elsewhere": (self.root / "elsewhere/missing", True),  # dangling, not mise's: kept
            "near-miss": (Path(f"{self.installs}-old/gone/1.0/gone"), True),  # beside installs, not under: kept
        }
        for name, (target, _) in links.items():
            (bin_dir / name).symlink_to(target)
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        for name, (target, kept) in links.items():
            self.assertEqual((bin_dir / name).is_symlink(), kept, name)
            if kept:
                self.assertEqual(os.readlink(bin_dir / name), str(target), name)
            else:
                self.assertIn(f"Removing {bin_dir / name}", output)
        self.assertTrue((bin_dir / "lazydocker").exists())
        self.assertEqual(self.backups("gone*") + self.backups("other") + self.backups("elsewhere"), [])

    def test_another_home_keeps_mise_state_under_it(self) -> None:
        other = self.root / "user"
        other.mkdir()
        code, output = self.install(self.linux(), "lazydocker", home=other)
        self.assertEqual(code, 0, output[-3000:])
        seen = self.calls("mise-env ")
        self.assertTrue(seen, "mise did not run")
        self.assertEqual(seen[0].split()[3], str(self.home / ".local/share/mise"))
        env = dict(line.split("=", 1) for line in Path(f"{self.log}.env").read_text().splitlines() if "=" in line)
        self.assertEqual(env["MISE_CACHE_DIR"], str(self.home / ".cache/mise"))
        self.assertEqual(env["MISE_STATE_DIR"], str(self.home / ".local/state/mise"))

    def test_the_same_home_through_a_symlink_is_this_users(self) -> None:
        alias = self.root / "home-alias"
        alias.symlink_to(self.home)
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker", home_arg=alias)
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertNotIn("--home", output.strip().splitlines()[-1])
        (self.bin / "mise").write_text(FAKE_MISE)
        (self.bin / "mise").chmod(0o755)
        code, output = self.install(self.linux(), "lazydocker", home_arg=alias)
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("mise-env ")[0].split()[3], self.env()["MISE_DATA_DIR"])

    def test_mise_reads_no_configuration_but_installer_mise_toml(self) -> None:
        inherited = {"MISE_CONFIG_FILE": str(self.root / "user-mise.toml"), "MISE_ENV": "work",
                     "MISE_OVERRIDE_CONFIG_FILENAMES": "custom.toml",
                     "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES": ".custom-versions", "MISE_SETTINGS": "{}",
                     "MISE_SYSTEM_CONFIG_FILE": str(self.root / "etc-mise.toml"),
                     "MISE_CEILING_PATHS": str(self.root / "nowhere")}
        config_dir = Path(self.env()["MISE_CONFIG_DIR"])
        (config_dir / "conf.d").mkdir(parents=True)
        (config_dir / "conf.d/user.toml").write_text('[tools]\nnode = "latest"\n')
        system = Path(inherited["MISE_SYSTEM_CONFIG_FILE"])
        system.write_text('[tools]\nnode = "latest"\n')
        code, output = self.install(self.linux(), "lazydocker", environ=inherited)
        self.assertEqual(code, 0, output[-3000:])
        env = dict(line.split("=", 1) for line in Path(f"{self.log}.env").read_text().splitlines() if "=" in line)
        for name in ("MISE_CONFIG_FILE", "MISE_ENV", "MISE_OVERRIDE_CONFIG_FILENAMES",
                     "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES", "MISE_SETTINGS"):
            self.assertNotIn(name, env)
        self.assertEqual(env["MISE_GLOBAL_CONFIG_FILE"], str(INSTALLER / "mise.toml"))
        # An empty configuration directory, no system file, and no config search above the run's scratch directory.
        scratch = Path(env["MISE_CEILING_PATHS"])
        self.assertNotEqual(scratch, Path(inherited["MISE_CEILING_PATHS"]))
        self.assertTrue(Path(env["PWD"]).is_relative_to(scratch), env["PWD"])
        self.assertTrue(Path(env["MISE_CONFIG_DIR"]).is_relative_to(scratch), env["MISE_CONFIG_DIR"])
        self.assertTrue(Path(env["MISE_SYSTEM_CONFIG_FILE"]).is_relative_to(scratch), env["MISE_SYSTEM_CONFIG_FILE"])
        self.assertEqual(Path(f"{self.log}.config-dir").read_text(), "")
        self.assertFalse(scratch.exists(), "the scratch directory outlived the run")

    def test_mise_in_local_bin_off_path_satisfies_the_distro_entry(self) -> None:
        # mise's own installer (https://mise.run) puts it in ~/.local/bin, not on PATH before ~/.zshenv is synced.
        local = self.home / ".local/bin/mise"
        local.parent.mkdir(parents=True)
        (self.bin / "mise").rename(local)
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("pacman"), [])
        self.assertEqual(self.calls("mise "), ["mise install --locked aqua:jesseduffield/lazydocker",
                                               "mise bin-paths aqua:jesseduffield/lazydocker"])
        self.assertTrue((self.home / ".local/bin/lazydocker").is_symlink())
        self.assertTrue(local.is_file() and not local.is_symlink())

    def test_a_missing_distro_package_is_named_with_its_command_and_the_run_is_pending(self) -> None:
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker,posting")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertEqual(self.calls("pacman"), ["pacman -T mise"])
        self.assertEqual(self.calls("sudo"), [], "the installer ran sudo")
        # lazydocker is no default: the rerun names it (and the run's own --dependencies), or it would never install.
        self.assertEqual(output.strip().splitlines()[-1],
                         "[bootstrap] PENDING (distro packages the installer never installs, it runs no sudo): "
                         "sudo pacman -S --needed mise; everything else is synced. Then rerun: "
                         f"cd {ROOT} && python3 installer/sync.py install --yes --components lazydocker "
                         "--dependencies none")
        self.assertIn("Not installing aqua:jesseduffield/lazydocker now: mise is missing", output)
        # The rest ran: posting from uv-tools.toml and its configuration.
        self.assertEqual(len([call for call in self.calls("uv ") if " tool install " in call]), 1)
        self.assertTrue((self.home / ".config/posting/config.yaml").is_file())
        # lazydocker's package step is pending: neither marked nor recorded as installed; posting is both.
        marker = self.home / ".local/state/loomatic/lazydocker.installed"
        self.assertFalse(marker.exists(), "lazydocker is marked installed while its package step is pending")
        self.assertNotIn("lazydocker", self.record()["components"])
        self.assertIn("posting", self.record()["components"])
        self.assertFalse((self.home / ".local/bin/lazydocker").exists())
        # Once mise is there, the printed command installs, links, marks and records it.
        (self.bin / "mise").write_text(FAKE_MISE)
        (self.bin / "mise").chmod(0o755)
        self.missing = ""
        code, output = self.rerun(self.linux(), output)
        self.assertEqual(code, 0, output[-3000:])
        self.assertIn("mise install --locked aqua:jesseduffield/lazydocker", self.calls("mise "))
        self.assertEqual(os.readlink(self.home / ".local/bin/lazydocker"),
                         str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertTrue(marker.is_file())
        self.assertIn("lazydocker", self.record()["components"])

    def test_a_pending_component_the_home_already_has_stays_marked_and_recorded(self) -> None:
        marker = self.home / ".local/state/loomatic/lazydocker.installed"
        marker.parent.mkdir(parents=True)
        marker.write_text("lazydocker installed by loomatic bootstrap\n")
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertTrue(marker.is_file())
        self.assertIn("lazydocker", self.record()["components"])
        # An explicit install without --components would still not run its package step: the rerun names it.
        self.assertTrue(output.strip().endswith("install --yes --components lazydocker --dependencies none"),
                        output.strip().splitlines()[-1])

    def test_without_pacman_the_packages_are_named_for_the_users_package_manager(self) -> None:
        (self.bin / "mise").unlink()
        (self.bin / "pacman").unlink()
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertIn("PENDING (distro packages the installer never installs, it runs no sudo): install mise with "
                      "your distribution's package manager", output.strip().splitlines()[-1])
        self.assertEqual(self.calls("sudo"), [])

    def test_a_failing_pacman_query_stops_the_run(self) -> None:
        (self.bin / "mise").unlink()
        (self.bin / "pacman").write_text(FAKE + "echo 'error: database is locked' >&2\nexit 1\n")
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 1, output[-3000:])
        self.assertIn("pacman -T mise failed (1): error: database is locked", output)
        self.assertFalse((self.home / ".local/state/loomatic/lazydocker.installed").exists())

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

    def test_macos_bundles_only_the_selected_entries_of_both_brewfiles(self) -> None:
        # A fixture with entries in both Brewfiles, each claimed by its own component: one selected, one bundled.
        repo = self.root / "repo"
        (repo / "installer").mkdir(parents=True)
        for name in ("linux-packages.txt", "mise.toml", "mise.lock", "uv-tools.toml"):
            shutil.copy(INSTALLER / name, repo / "installer" / name)
        (repo / "installer/Brewfile").write_text('brew "mise"\nbrew "fixture-core"\n')
        (repo / "installer/Brewfile.optional").write_text('# optional\ncask "fixture-optional"\n')
        manifest = load_manifest(INSTALLER / "manifest.toml")
        for name in ("fixture-core", "fixture-optional"):
            manifest["components"][name] = {**manifest["components"]["lazydocker"], "packages": {"brew": [name]}}
        lists = package_lists()
        self.assertEqual(lists.problems(lists.load(repo), manifest), [])
        for selected, line in (("fixture-optional", 'cask "fixture-optional"'), ("fixture-core", 'brew "fixture-core"')):
            with self.subTest(selected):
                self.log.write_text("")
                with mock.patch.dict(os.environ, self.env(), clear=True), \
                        mock.patch("bootstrap_app.selection.detect_platform", return_value=self.macos()), \
                        contextlib.redirect_stdout(io.StringIO()):
                    app = BootstrapApp(repo_root=repo, home=self.home, manifest=manifest, dry_run=False)
                    app.install_package_lists([selected, "git"])
                log = self.log.read_text().splitlines()
                self.assertRegex(log[0], r"^brew bundle install --no-upgrade --file=\S+/Brewfile$")
                self.assertEqual(log[1:], [line])  # the bundle's whole Brewfile, then no other call

    def test_the_configuration_only_sync_runs_no_package_step(self) -> None:
        code, output = self.install(self.linux(), "lazydocker,posting,harlequin,kubernetes-azure",
                                    extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        skipped = [line for line in output.splitlines() if "package lists skipped" in line]
        self.assertEqual(skipped, ["[bootstrap] Configuration only: package lists skipped (brew bundle, the "
                                   "distro-package check, mise install --locked, uv tool install: mise, "
                                   "aqua:kubernetes/kubernetes/kubectl, aqua:helm/helm, aqua:Azure/kubelogin, "
                                   "aqua:derailed/k9s, aqua:stern/stern, aqua:argoproj/argo-cd, "
                                   "aqua:jesseduffield/lazydocker, harlequin, azure-cli, posting); an explicit install "
                                   "runs them: installer/sync.py install --yes"])
        # A dependencies-kind component the home does not have yet is neither marked nor recorded.
        self.assertFalse((self.home / ".local/state/loomatic/kubernetes-azure.installed").exists())
        self.assertNotIn("kubernetes-azure", self.record()["components"])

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
            # Each list's entries once, by component name: kubernetes-azure's mise keys and mise itself.
            app.platform.key = "darwin"
            self.assertEqual(app.package_selection(["lazydocker", "kubernetes-azure"]),
                             {"brew": ["mise"], "distro": [], "uv": ["azure-cli"],
                              "mise": [*PACKAGES["kubernetes-azure"]["mise"], "aqua:jesseduffield/lazydocker"]})
            self.assertEqual(app.package_selection(["git", "zsh"]), {"brew": [], "distro": [], "mise": [], "uv": []})


if __name__ == "__main__":
    unittest.main()
