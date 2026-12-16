#!/usr/bin/env python3
"""Migration of a Pi home from herdr-lane-wait and pi-rex-status to the one loomatic-core package (#130).

A home installed before the merge has both old package directories and their settings.json entries. The next sync
must leave only loomatic-core: installer/legacy/retired-paths.json archives each exact old directory into the bootstrap
backup, installer/legacy/pi/retired-settings.toml drops the two entries, and a directory with a user edit stays where it is.
"""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import tomllib
import unittest
import unittest.mock
from pathlib import Path
from typing import Any

import pi_config
import retired_paths
from bootstrap import BootstrapApp

REPO = Path(__file__).resolve().parents[2]
# The last main commit with the two packages: the pre-change layout the end-to-end test installs first.
PRE_CHANGE = "35dabe08d3bab8ce84afce3f3fe5715ddc3e4728"
OLD = {"herdr-lane-wait": "./packages/herdr-lane-wait", "pi-rex-status": "./packages/pi-rex-status"}
# Renamed pi-loomatic-core when the packages moved to pi-packages/ (#174).
CORE = "./packages/pi-loomatic-core"


def environment(home: Path) -> dict[str, str]:
    """The caller's environment for a temporary home: no XDG, Loomatic, Codex or Pi overrides, no provider keys."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("XDG_", "LOOMATIC_")) and key not in {"CODEX_HOME", "PI_CODING_AGENT_DIR"}}
    env.update(HOME=str(home), CLAUDE_CONFIG_DIR="", PYTHONDONTWRITEBYTECODE="1", OPENROUTER_API_KEY="",
               ANTHROPIC_API_KEY="", ZAI_API_KEY="")
    return env


def entry_point(repo: Path) -> Path:
    """That checkout's installer entry point: installer/sync.py since #174, scripts/bootstrap.py before (its
    forwarding stub retired in stage 8a)."""
    sync = repo / "installer/sync.py"
    return sync if sync.is_file() else repo / "scripts/bootstrap.py"

def install(repo: Path, home: Path) -> str:
    """Run that checkout's own bootstrap for the pi component into home; return its log."""
    result = subprocess.run([sys.executable, str(entry_point(repo)), "install", "--yes", "--packages", "pi",
                             "--skip-dependency-install", "--home", str(home)],
                            cwd=repo, capture_output=True, text=True, env=environment(home), timeout=300)
    if result.returncode != 0:
        raise AssertionError(f"bootstrap failed ({result.returncode}):\n{result.stdout[-4000:]}\n{result.stderr[-4000:]}")
    return result.stdout + result.stderr


def sources(settings: Path) -> list[str]:
    return [item if isinstance(item, str) else item["source"] for item in json.loads(settings.read_text())["packages"]]


def backups(home: Path, name: str) -> list[Path]:
    return sorted((home / ".local/state/loomatic/backups").glob(f"*/.pi/agent/packages/{name}"))


class RetirementManifestTests(unittest.TestCase):
    """Source-only: the retirement entries cover exactly the two old packages' managed files."""

    def test_the_former_gpu_job_runner_is_retired_by_every_component_that_installed_it(self) -> None:
        # pi-gpu-common/tmux-job.ts (now gpu-job.ts) was installed by the Pi baseline and by each GPU kit: each of
        # them retires the same last managed copy, and none still installs that name.
        former = "~/.pi/agent/packages/pi-gpu-common/tmux-job.ts"
        manifest = retired_paths.load(REPO)
        digests = {component: manifest.get(component, {}).get(former)
                   for component in ("pi", "colab-llm", "vast-llm", "azure-llm")}
        self.assertEqual(len(set(digests.values())), 1, digests)
        self.assertRegex(digests["pi"], r"^[0-9a-f]{64}$")
        with tempfile.TemporaryDirectory() as raw:
            targets = {target for _, target, _ in pi_config.source_roots(REPO, Path(raw))}
            self.assertIn(Path(raw) / ".pi/agent/packages/pi-gpu/gpu-job.ts", targets)  # pi-gpu since #174
            self.assertNotIn(Path(raw) / ".pi/agent/packages/pi-gpu-common/tmux-job.ts", targets)
        # The last committed copy (before the commit that removed it) is an exact match; an edited one is kept.
        source = "pi/.pi/agent/packages/pi-gpu-common/tmux-job.ts"
        removed = subprocess.run(["git", "-C", str(REPO), "log", "--diff-filter=D", "--format=%H", "-1", "--", source],
                                 capture_output=True, text=True, check=True).stdout.strip()
        if not removed:
            self.skipTest("no history with tmux-job.ts in this checkout")
        last = subprocess.run(["git", "-C", str(REPO), "show", f"{removed}^:{source}"], capture_output=True,
                              check=True).stdout
        self.assertEqual(hashlib.sha256(last).hexdigest(), digests["pi"])
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            path = home / ".pi/agent/packages/pi-gpu-common/tmux-job.ts"
            path.parent.mkdir(parents=True)
            path.write_bytes(last)
            for component in digests:
                self.assertEqual(retired_paths.split(REPO, home, component), ([path], []), component)
            path.write_bytes(last + b"// mine\n")
            self.assertEqual(retired_paths.split(REPO, home, "pi"), ([], [path]))

    def test_retired_directories_list_the_old_file_sets(self) -> None:
        manifest = retired_paths.load(REPO)["pi"]
        # The old packages' directories; pi-gpu-common's former runner file is the next test's.
        entries = {relative: value for relative, value in manifest.items()
                   if relative.startswith("~/.pi/agent/packages/") and isinstance(value, dict)}
        self.assertEqual(set(entries), {f"~/.pi/agent/packages/{name}" for name in OLD})
        with tempfile.TemporaryDirectory() as raw:
            core = {target.relative_to(Path(raw) / ".pi/agent/packages/pi-loomatic-core").as_posix()
                    for _, target, _ in pi_config.source_roots(REPO, Path(raw))
                    if target.is_relative_to(Path(raw) / ".pi/agent/packages/pi-loomatic-core")}
        # loomatic-core is herdr-lane-wait plus pi-rex-status's index.ts as rex-status.ts, less lane-authority.ts
        # (retired with the lane authority guard, #167).
        self.assertEqual(set(entries["~/.pi/agent/packages/herdr-lane-wait"]),
                         (core - {"rex-status.ts"}) | {"lane-authority.ts"})
        self.assertEqual(set(entries["~/.pi/agent/packages/pi-rex-status"]), {"package.json", "README.md", "index.ts"})
        for files in entries.values():
            for digest in files.values():
                self.assertRegex(digest, r"^[0-9a-f]{64}$")

    def test_retired_settings_drop_both_entries_and_the_baseline_has_the_core(self) -> None:
        retired = tomllib.loads((REPO / "installer/legacy/pi/retired-settings.toml").read_text())
        self.assertLessEqual(set(OLD.values()), {item for item in retired["packages"] if isinstance(item, str)})
        baseline = sources(REPO / "dotfiles/pi/.pi/agent/settings.json")
        self.assertIn(CORE, baseline)
        self.assertFalse(set(OLD.values()) & set(baseline))
        self.assertFalse((REPO / "dotfiles/pi/.pi/agent/packages/herdr-lane-wait").exists())
        self.assertFalse((REPO / "dotfiles/pi/.pi/agent/packages/pi-rex-status").exists())


class FixtureMigrationTests(unittest.TestCase):
    """Without git history (CI's shallow clone): old directories with fixture files under the manifest's real paths
    and file sets, their digests swapped into a copy of the repository, synced by this checkout's bootstrap."""

    def test_sync_retires_exact_fixtures_keeps_an_edited_one_and_drops_both_entries(self) -> None:
        for edited in (False, True):
            with self.subTest(edited=edited), tempfile.TemporaryDirectory() as raw:
                repo, home = Path(raw) / "repo", Path(raw) / "home"
                # tools/helpers/bin: safe-run; tools/forge/lib: forge-pr-workflow's scripts; tools/engram: the memory CLI (#174)
                for tree in ("dotfiles/pi", "pi-packages", "skills", "contracts", "tools/helpers/bin", "tools/forge/lib",
                             "tools/engram"):
                    shutil.copytree(REPO / tree, repo / tree)
                manifest = retired_paths.load(REPO)
                packages = home / ".pi/agent/packages"
                for name in OLD:
                    relative = f"~/.pi/agent/packages/{name}"
                    for file in manifest["pi"][relative]:
                        content = f"{name}/{file} as last managed\n".encode()
                        (packages / name / file).parent.mkdir(parents=True, exist_ok=True)
                        (packages / name / file).write_bytes(content)
                        manifest["pi"][relative][file] = hashlib.sha256(content).hexdigest()
                (repo / "installer/legacy").mkdir(parents=True)
                (repo / retired_paths.MANIFEST).write_text(json.dumps(manifest))
                baseline: dict[str, Any] = json.loads((REPO / "dotfiles/pi/.pi/agent/settings.json").read_text())
                index = baseline["packages"].index(CORE)
                baseline["packages"][index:index + 1] = [*OLD.values(), "./packages/my-local"]
                (home / ".pi/agent/settings.json").write_text(json.dumps(baseline, indent=2) + "\n")
                if edited:
                    (packages / "herdr-lane-wait/local.ts").write_text("unknown local work\n")
                bootstrap_manifest = tomllib.loads((REPO / "installer/manifest.toml").read_text())
                app = BootstrapApp(repo_root=repo, home=home, manifest=bootstrap_manifest, dry_run=False)
                with unittest.mock.patch.dict("os.environ", {"OPENROUTER_API_KEY": "", "ANTHROPIC_API_KEY": "",
                                                             "ZAI_API_KEY": ""}), \
                        contextlib.redirect_stdout(io.StringIO()) as log:
                    app.apply_install(components=["pi"], dependencies=[], skip_dependency_install=True, deps_only=False)
                listed = sources(home / ".pi/agent/settings.json")
                self.assertEqual(listed.count(CORE), 1)
                self.assertFalse(set(OLD.values()) & set(listed), listed)
                self.assertIn("./packages/my-local", listed)
                self.assertTrue((packages / "pi-loomatic-core/rex-status.ts").is_file())
                self.assertFalse((packages / "pi-rex-status").exists())
                self.assertEqual(len(list(app.backup_dir.glob(".pi/agent/packages/pi-rex-status"))), 1)
                kept = list(app.backup_dir.glob(".pi/agent/packages/herdr-lane-wait"))
                if edited:
                    self.assertEqual((packages / "herdr-lane-wait/local.ts").read_text(), "unknown local work\n")
                    self.assertEqual(kept, [])
                    self.assertIn(f"Preserving modified retired path {packages / 'herdr-lane-wait'}", log.getvalue())
                else:
                    self.assertFalse((packages / "herdr-lane-wait").exists())
                    self.assertEqual(len(kept), 1)
                    self.assertTrue((kept[0] / "index.ts").is_file())


class MigrationTests(unittest.TestCase):
    """End to end: install the pre-change checkout, then sync this one into the same temporary home."""

    def setUp(self) -> None:
        probe = subprocess.run(["git", "-C", str(REPO), "cat-file", "-e", f"{PRE_CHANGE}^{{commit}}"],
                               capture_output=True)
        if probe.returncode != 0:
            self.skipTest(f"pre-change commit {PRE_CHANGE[:12]} is not in this clone (shallow checkout)")
        self.base = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.base, ignore_errors=True)
        self.old_repo = self.base / "old"
        self.old_repo.mkdir()
        archive = self.base / "old.tar"
        with archive.open("wb") as stream:
            subprocess.run(["git", "-C", str(REPO), "archive", "--format=tar", PRE_CHANGE], stdout=stream, check=True)
        with tarfile.open(archive) as tar:
            tar.extractall(self.old_repo, filter="data")
        self.home = self.base / "home"
        self.home.mkdir()
        self.packages = self.home / ".pi/agent/packages"
        self.settings = self.home / ".pi/agent/settings.json"

    def pre_change_install(self) -> None:
        install(self.old_repo, self.home)
        for name, entry in OLD.items():
            self.assertTrue((self.packages / name / "package.json").is_file(), name)
            self.assertIn(entry, sources(self.settings))
        self.assertFalse((self.packages / "loomatic-core").exists())
        # A package the user added stays through the migration.
        settings: dict[str, Any] = json.loads(self.settings.read_text())
        settings["packages"].append("./packages/my-local")
        self.settings.write_text(json.dumps(settings, indent=2) + "\n")

    def assert_core_installed(self) -> None:
        listed = sources(self.settings)
        self.assertEqual(listed.count(CORE), 1)
        self.assertFalse(set(OLD.values()) & set(listed), listed)
        self.assertIn("./packages/my-local", listed)
        manifest = json.loads((self.packages / "pi-loomatic-core/package.json").read_text())
        for entry in manifest["pi"]["extensions"]:
            self.assertTrue((self.packages / "pi-loomatic-core" / entry).is_file(), entry)

    def test_exact_old_packages_move_into_the_backup(self) -> None:
        self.pre_change_install()
        # The manifest's fingerprints are those of the files the pre-change bootstrap installed.
        manifest = retired_paths.load(REPO)["pi"]
        for name in OLD:
            installed = {path.relative_to(self.packages / name).as_posix(): hashlib.sha256(path.read_bytes()).hexdigest()
                         for path in (self.packages / name).rglob("*") if path.is_file()}
            self.assertEqual(installed, manifest[f"~/.pi/agent/packages/{name}"], name)
        log = install(REPO, self.home)
        # The pre-change install's other package directories stay, inert, for manual cleanup (#174, docs/bootstrap.md).
        self.assertEqual(sorted(path.name for path in self.packages.iterdir()),
                         ["engram-memory", "pi-azure", "pi-colab", "pi-engram-memory", "pi-gpu", "pi-loomatic-core",
                          "pi-render", "pi-vast"])
        self.assert_core_installed()
        for name in OLD:
            self.assertIn(f"Retiring fingerprint-matched path {self.packages / name}", log)
            saved = backups(self.home, name)
            self.assertEqual(len(saved), 1, name)
            self.assertTrue((saved[0] / "package.json").is_file())
        # A second sync changes nothing more.
        again = install(REPO, self.home)
        self.assertNotIn("Retiring fingerprint-matched path", again)
        self.assert_core_installed()

    def test_an_edited_old_package_stays_and_is_reported(self) -> None:
        self.pre_change_install()
        edited = self.packages / "herdr-lane-wait/index.ts"
        edited.write_text(edited.read_text() + "// local edit\n")
        log = install(REPO, self.home)
        self.assertTrue(edited.read_text().endswith("// local edit\n"), "a user edit is never deleted")
        self.assertIn(f"Preserving modified retired path {self.packages / 'herdr-lane-wait'}", log)
        self.assertEqual(backups(self.home, "herdr-lane-wait"), [])
        # The untouched one still goes; Pi no longer loads the kept directory, its settings entry is retired.
        self.assertFalse((self.packages / "pi-rex-status").exists())
        self.assertEqual(len(backups(self.home, "pi-rex-status")), 1)
        self.assert_core_installed()


if __name__ == "__main__":
    unittest.main()
