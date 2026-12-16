#!/usr/bin/env python3
"""Upgrade of a Pi home synced before the Pi packages moved to pi-packages/ (#174, stage 7c).

Before, the baseline listed ./packages/engram-memory and ./packages/loomatic-core, and each GPU kit was its own package
(./packages/pi-colab, pi-vast, pi-azure: the plain source when its component enabled it, {"source": ...,
"extensions": []} inactive) with their runner in pi-gpu-common. Now the packages are pi-engram-memory, pi-loomatic-core,
pi-render and pi-gpu, whose three kit extensions are enabled one by one through the entry's `extensions` filter. A sync
migrates the exact old entries (installer/legacy/pi/retired-settings.toml lists them): a kit active before stays active, alone; anything
else the user wrote stays. The old package directories are left in place, inert (Pi loads only listed packages), for
manual removal (docs/bootstrap.md, Legacy cleanup).
"""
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
import tomllib
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

import pi_config
from bootstrap import BootstrapApp
from pi_config import load_settings, merge_settings

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
BASELINE = load_settings(REPO / "dotfiles/pi/.pi/agent/settings.json")
GPU = "./packages/pi-gpu"
# The develop tip right before the move: the layout a home synced from develop has.
PRE_CHANGE = "f033e6bc3b79520d4915fdaa33252bee1cbf691f"
# Its baseline's packages, exactly as that sync wrote them.
FORMER_PACKAGES: list[Any] = [
    "npm:@juicesharp/rpiv-ask-user-question@2.16.0", "./packages/engram-memory", "./packages/loomatic-core",
    "npm:pi-worktrunk@0.13.2", "./packages/pi-render", "npm:pi-web-access@0.48.0",
    {"source": "./packages/pi-colab", "extensions": []}, {"source": "./packages/pi-vast", "extensions": []},
    {"source": "./packages/pi-azure", "extensions": []}]
FORMER_DIRECTORIES = ("engram-memory", "loomatic-core", "pi-azure", "pi-colab", "pi-gpu-common", "pi-vast")
NEW_DIRECTORIES = ("pi-engram-memory", "pi-gpu", "pi-loomatic-core", "pi-render")
KITS = ("colab", "vast", "azure")
# The sources of the packages that moved: none may stay in an upgraded home's settings.
OLD_SOURCES = ("./packages/engram-memory", "./packages/loomatic-core", *(f"./packages/pi-{kit}" for kit in KITS))


def source_of(item: Any) -> Any:
    return item if isinstance(item, str) else item.get("source") if isinstance(item, dict) else None


def former(active: tuple[str, ...] = ()) -> list[Any]:
    """FORMER_PACKAGES with the kits in ACTIVE enabled as their components enabled them (the plain source)."""
    return [item["source"] if isinstance(item, dict) and item["source"].removeprefix("./packages/pi-") in active
            else item for item in FORMER_PACKAGES]


def gpu_entries(packages: list[Any]) -> list[Any]:
    return [item for item in packages if source_of(item) == GPU]


def old_entries(packages: list[Any]) -> list[Any]:
    """Entries naming a package directory that no longer exists in the repository."""
    return [item for item in packages if source_of(item) in OLD_SOURCES]


class MergeTests(unittest.TestCase):
    def test_the_former_baseline_is_exactly_the_old_registrations(self) -> None:
        retired = pi_config.retired_settings()
        for item in FORMER_PACKAGES:
            if item not in BASELINE["packages"]:
                self.assertIn(item, retired.packages)
        for kit in KITS:
            self.assertIn(f"./packages/pi-{kit}", retired.packages)

    def test_an_upgraded_core_home_ends_with_exactly_the_new_entries(self) -> None:
        current = {"packages": [*former(), "./packages/my-local"]}
        result = merge_settings(current, BASELINE)
        self.assertEqual(old_entries(result["packages"]), [])
        self.assertEqual(result["packages"], [*BASELINE["packages"], "./packages/my-local"])
        self.assertEqual(merge_settings(result, BASELINE), result)

    def test_an_upgraded_home_with_one_active_kit_keeps_exactly_that_kit_active(self) -> None:
        for kit in KITS:
            with self.subTest(kit=kit):
                result = merge_settings({"packages": former((kit,))}, BASELINE)
                self.assertEqual(gpu_entries(result["packages"]), [{"source": GPU, "extensions": [f"{kit}/index.ts"]}])
                self.assertEqual(old_entries(result["packages"]), [])
                self.assertEqual(merge_settings(result, BASELINE), result)
        result = merge_settings({"packages": former(("vast", "colab"))}, BASELINE)
        self.assertEqual(gpu_entries(result["packages"]),
                         [{"source": GPU, "extensions": ["colab/index.ts", "vast/index.ts"]}])

    def test_an_existing_pi_gpu_entry_keeps_its_place_options_and_filter(self) -> None:
        mine = {"source": GPU, "extensions": ["azure/index.ts"], "skills": []}
        result = merge_settings({"packages": ["npm:mine@1", mine, "./packages/pi-vast"]}, BASELINE)
        self.assertEqual(result["packages"][:2],
                         ["npm:mine@1", {"source": GPU, "extensions": ["azure/index.ts", "vast/index.ts"], "skills": []}])
        self.assertEqual(old_entries(result["packages"]), [])
        # A pi-gpu entry without a filter loads every kit already; it stays as it is.
        result = merge_settings({"packages": [GPU, "./packages/pi-colab"]}, BASELINE)
        self.assertEqual(gpu_entries(result["packages"]), [GPU])

    def test_other_forms_of_a_former_entry_stay_as_the_users(self) -> None:
        kept = [{"source": "./packages/pi-colab", "extensions": ["+index.ts"], "skills": []},
                {"source": "./packages/loomatic-core", "skills": []}]
        result = merge_settings({"packages": kept}, BASELINE)
        for item in kept:
            self.assertIn(item, result["packages"])
        self.assertEqual(gpu_entries(result["packages"]), [{"source": GPU, "extensions": []}])

    def test_a_kit_component_enables_only_its_extension_and_drops_its_own_former_entry(self) -> None:
        enable_gpu_kit = getattr(pi_config, "enable_gpu_kit", None)
        self.assertTrue(callable(enable_gpu_kit), "the kits' components enable their extension through pi_config")
        assert enable_gpu_kit is not None
        for kit in KITS:
            with self.subTest(kit=kit):
                inactive = {"packages": [{"source": GPU, "extensions": []}]}
                self.assertEqual(enable_gpu_kit(inactive, kit)["packages"],
                                 [{"source": GPU, "extensions": [f"{kit}/index.ts"]}])
                upgraded = enable_gpu_kit({"packages": former((kit,))}, kit)["packages"]
                self.assertNotIn(f"./packages/pi-{kit}", upgraded)
                self.assertEqual(gpu_entries(upgraded), [{"source": GPU, "extensions": [f"{kit}/index.ts"]}])
                # The other former entries are the Pi sync's to migrate.
                others = [f"./packages/pi-{other}" for other in KITS if other != kit]
                self.assertEqual([source_of(item) for item in old_entries(upgraded)],
                                 ["./packages/engram-memory", "./packages/loomatic-core", *others])


class FixtureUpgradeTests(unittest.TestCase):
    """A home as a sync from develop left it (its settings and package directories), synced by this checkout."""

    def test_sync_migrates_the_entries_and_leaves_the_old_directories(self) -> None:
        for active in ((), ("vast",)):
            with self.subTest(active=active), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                agent = home / ".pi/agent"
                for name in FORMER_DIRECTORIES:
                    (agent / "packages" / name).mkdir(parents=True)
                    (agent / "packages" / name / "index.ts").write_text(f"// {name} as a former sync left it\n")
                (agent / "settings.json").write_text(json.dumps({"theme": "local", "packages": former(active)}))
                app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
                components = ["pi", *(f"{kit}-llm" for kit in active)]
                with contextlib.redirect_stdout(io.StringIO()), \
                        patch.object(BootstrapApp, "pi_api_keys", return_value={}), \
                        patch.dict(os.environ, {"HOME": str(home), "PI_CODING_AGENT_DIR": "", "VAST_API_KEY": ""}):
                    app.apply_install(components=components, dependencies=[], skip_dependency_install=True,
                                      deps_only=False)
                packages = load_settings(agent / "settings.json")["packages"]
                self.assertEqual(old_entries(packages), [])
                self.assertEqual(gpu_entries(packages),
                                 [{"source": GPU, "extensions": [f"{kit}/index.ts" for kit in active]}])
                self.assertEqual([item for item in packages if source_of(item) != GPU],
                                 [item for item in BASELINE["packages"] if source_of(item) != GPU])
                self.assertEqual(sorted(path.name for path in (agent / "packages").iterdir()),
                                 sorted({*FORMER_DIRECTORIES, *NEW_DIRECTORIES}))
                for name in FORMER_DIRECTORIES:  # untouched, for manual cleanup
                    self.assertEqual((agent / "packages" / name / "index.ts").read_text(),
                                     f"// {name} as a former sync left it\n")


def environment(home: Path) -> dict[str, str]:
    """The caller's environment for a temporary home: no XDG, Loomatic, Codex or Pi overrides, no provider keys."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("XDG_", "LOOMATIC_")) and key not in {"CODEX_HOME", "PI_CODING_AGENT_DIR"}}
    env.update(HOME=str(home), CLAUDE_CONFIG_DIR="", PYTHONDONTWRITEBYTECODE="1", OPENROUTER_API_KEY="",
               ANTHROPIC_API_KEY="", ZAI_API_KEY="", VAST_API_KEY="")
    return env


def entry_point(repo: Path) -> Path:
    """That checkout's installer entry point: installer/sync.py since #174, scripts/bootstrap.py before (its
    forwarding stub retired in stage 8a)."""
    sync = repo / "installer/sync.py"
    return sync if sync.is_file() else repo / "scripts/bootstrap.py"

def install(repo: Path, home: Path, packages: str) -> None:
    """Run that checkout's own bootstrap for PACKAGES into home."""
    result = subprocess.run([sys.executable, str(entry_point(repo)), "install", "--yes", "--packages",
                             packages, "--skip-dependency-install", "--home", str(home)],
                            cwd=repo, capture_output=True, text=True, env=environment(home), timeout=300)
    if result.returncode != 0:
        raise AssertionError(f"bootstrap failed ({result.returncode}):\n{result.stdout[-4000:]}\n{result.stderr[-4000:]}")


class StagedUpgradeTests(unittest.TestCase):
    """End to end: install the develop tip before the move (pi and vast-llm), then sync this checkout into that home."""

    def setUp(self) -> None:
        probe = subprocess.run(["git", "-C", str(REPO), "cat-file", "-e", f"{PRE_CHANGE}^{{commit}}"],
                               capture_output=True)
        if probe.returncode != 0:
            self.skipTest(f"pre-change commit {PRE_CHANGE[:12]} is not in this clone (shallow checkout)")
        self.base = Path(tempfile.mkdtemp()).resolve()  # macOS: /var is a symlink the installer refuses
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
        self.agent = self.home / ".pi/agent"

    def test_a_home_synced_from_develop_upgrades_with_its_kit_active(self) -> None:
        install(self.old_repo, self.home, "pi,vast-llm")
        before = load_settings(self.agent / "settings.json")["packages"]
        self.assertEqual(before, former(("vast",)))
        install(REPO, self.home, "pi,vast-llm")
        packages = load_settings(self.agent / "settings.json")["packages"]
        self.assertEqual(old_entries(packages), [])
        self.assertEqual(packages, [*[item for item in BASELINE["packages"] if source_of(item) != GPU],
                                    {"source": GPU, "extensions": ["vast/index.ts"]}])
        # The former directories stay, inert, for manual cleanup; the new ones are complete.
        self.assertEqual(sorted(path.name for path in (self.agent / "packages").iterdir()),
                         sorted({*FORMER_DIRECTORIES, *NEW_DIRECTORIES}))
        for name in NEW_DIRECTORIES:
            manifest = json.loads((self.agent / "packages" / name / "package.json").read_text())
            for extension in manifest["pi"]["extensions"]:
                self.assertTrue((self.agent / "packages" / name / extension).is_file(), f"{name}/{extension}")
        # pi-memory runs the renamed package's CLI.
        self.assertIn("/packages/pi-engram-memory/cli/engram_memory.py", (self.home / ".local/bin/pi-memory").read_text())
        # A second sync changes nothing more.
        settings = (self.agent / "settings.json").read_bytes()
        install(REPO, self.home, "pi,vast-llm")
        self.assertEqual((self.agent / "settings.json").read_bytes(), settings)


if __name__ == "__main__":
    unittest.main()
