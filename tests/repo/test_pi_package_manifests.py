#!/usr/bin/env python3
"""Local package contracts; no registry access."""
from __future__ import annotations
import json
import re
import tempfile
import unittest
from pathlib import Path

from pi_config import PACKAGE_FILES, package_identity, source_roots

ROOT = Path(__file__).resolve().parents[2]
PACKAGES = ROOT / "pi-packages"
SCOPE = "@whirmill/"


def package_sources(baseline: dict) -> list[str]:
    """Each settings package entry's source, string or {"source": ...} object, as pi_config reads it."""
    return [entry if isinstance(entry, str) else entry["source"] for entry in baseline["packages"]]


def present(folder: str, item: str) -> bool:
    """A package path exists in the package as installed. pi-engram-memory's cli/ and skills/ are assembled at install
    from tools/engram/lib and skills/engram-memory (#174, pi_config.source_roots): its paths are checked there (each
    installed file's source exists); the other packages' inside the repository package."""
    package = PACKAGES / folder
    if folder != "pi-engram-memory":
        return (package / item).exists()
    home = Path("/temporary/home")
    target = home / ".pi/agent/packages" / folder
    files = {installed.relative_to(target).as_posix(): source
             for source, installed, _ in source_roots(ROOT, home, optional=()) if installed.is_relative_to(target)}
    item = item.removeprefix("./").rstrip("/")
    found = [source for name, source in files.items() if name == item or name.startswith(item + "/")]
    return bool(found) and all(source.exists() for source in found)


def npm_name(source: str) -> str:
    """The package name of an npm:<name>[@version] source, as bootstrap identifies it."""
    return package_identity(source).removeprefix("npm:")


class PackageManifestTests(unittest.TestCase):
    def test_local_packages_are_not_publishable(self):
        for folder, name in (("pi-engram-memory", "pi-engram-memory"), ("pi-gpu", "pi-gpu"),
                             ("pi-loomatic-core", "pi-loomatic-core"), ("pi-render", "pi-render")):
            package = PACKAGES / folder
            info = json.loads((package / "package.json").read_text())
            self.assertEqual(info["name"], SCOPE + name)
            self.assertTrue(info["private"], "Local sources must not be published accidentally")
            self.assertNotIn("publishConfig", info)
            self.assertTrue((package / "README.md").is_file())
            self.assertNotIn("scripts", info)
            self.assertNotIn(".npmrc", info["files"])
            self.assertFalse((package / ".npmrc").exists())
            for file in info["files"]:
                self.assertTrue(present(folder, file), file)
            for dependency in info.get("dependencies", {}):
                self.assertFalse(dependency.startswith("@earendil-works/pi-"))
            for paths in info["pi"].values():
                for item in paths:
                    self.assertTrue(present(folder, item))

    def test_no_registry_release_receipts_or_former_scope(self):
        # Local packages are never published: no release receipts in the tree,
        # and the settings baseline installs none of them from a registry.
        self.assertFalse((ROOT / "dotfiles/pi/package-releases.json").exists())
        baseline = json.loads((ROOT / "dotfiles/pi/.pi/agent/settings.json").read_text())
        local = {json.loads(path.read_text())["name"] for path in PACKAGES.glob("*/package.json")}
        self.assertTrue(local)
        for name in local:
            self.assertTrue(name.startswith(SCOPE), name)
        # npm:<name>[@version], scoped or not; compare the unscoped package name.
        registry = {npm_name(source).rsplit("/", 1)[-1] for source in package_sources(baseline)
                    if source.startswith("npm:")}
        self.assertFalse(registry & {name.removeprefix(SCOPE) for name in local})

    def test_render_dependencies_are_exact_pins_locked_by_their_lockfile(self):
        package = PACKAGES / "pi-render"
        info = json.loads((package / "package.json").read_text())
        lock = json.loads((package / "package-lock.json").read_text())
        self.assertEqual(lock["name"], info["name"])
        self.assertEqual(lock["packages"][""]["name"], info["name"])
        self.assertEqual(info["dependencies"], {"@shikijs/engine-javascript": "4.6.0", "@shikijs/langs": "4.6.0",
                                                "@shikijs/primitive": "4.6.0"})
        self.assertEqual(info["pi"], {"extensions": ["./index.ts"]})
        self.assertEqual(lock["lockfileVersion"], 3)
        self.assertEqual(lock["packages"][""]["dependencies"], info["dependencies"])
        installed = {key.removeprefix("node_modules/"): value for key, value in lock["packages"].items() if key}
        for name, version in info["dependencies"].items():
            self.assertEqual(installed[name]["version"], version)
        for name, entry in installed.items():
            self.assertEqual(entry.get("license"), "MIT", name)
            self.assertTrue(entry["resolved"].startswith("https://registry.npmjs.org/"), name)
            self.assertTrue(entry["integrity"].startswith("sha512-"), name)
            self.assertFalse(entry.get("hasInstallScript"), name)
        self.assertFalse((package / "node_modules").exists(), "node_modules must never be committed")

    def test_core_registers_both_former_packages_entry_points_in_load_order(self):
        # herdr-lane-wait's entry points, then pi-rex-status's index.ts (now rex-status.ts), as the two loaded.
        info = json.loads((PACKAGES / "pi-loomatic-core/package.json").read_text())
        self.assertEqual(info["pi"], {"extensions": ["./index.ts", "./blocked.ts", "./root-notify.ts",
                                                     "./herdr-status.ts", "./background.ts", "./sanitize-context.ts",
                                                     "./rex-status.ts"]})
        sources = {path.name for path in (PACKAGES / "pi-loomatic-core").iterdir()}
        self.assertEqual(set(info["files"]), sources - {"package.json", "test"})  # test/: its hermetic tests

    def test_gpu_kits_share_one_unpackaged_dependency_free_runner(self):
        common = PACKAGES / "pi-gpu"
        # One package: the one /gpu extension and the runner, which is not an extension; every file is installed.
        info = json.loads((common / "package.json").read_text())
        self.assertEqual(info["pi"], {"extensions": ["./index.ts"]})
        self.assertEqual({path.relative_to(common).as_posix() for path in common.rglob("*")
                          if path.is_file() and path.relative_to(common).parts[0] != "test"},
                         set(PACKAGE_FILES["pi-gpu"]))
        source = (common / "gpu-job.ts").read_text()
        imports = re.findall(r'^import (type )?.* from "([^"]+)";$', source, re.MULTILINE)
        # Pi loads .ts directly: Node built-ins only, plus Pi's own types (erased at load).
        self.assertEqual({name for kind, name in imports if not kind and not name.startswith("node:")}, set())
        self.assertEqual({name for kind, name in imports if kind}, {"@earendil-works/pi-coding-agent"})
        baseline = json.loads((ROOT / "dotfiles/pi/.pi/agent/settings.json").read_text())
        self.assertIn({"source": "./packages/pi-gpu", "extensions": []}, baseline["packages"])
        index = (common / "index.ts").read_text()
        self.assertIn('from "./gpu-job.ts";', index)
        for moved in ("setInterval", '"mux-job"', "env -i", "MUX_BACKEND", "function active(", "tmux"):
            self.assertNotIn(moved, index, f"the extension duplicates the runner's {moved}")
        # No TypeScript port of the provider logic (D20, #227): the providers, their commands, arguments, guards and
        # launchers are the Python provider interface's (tools/gpu/lib/gpu.py), which the extension only asks.
        for provider_logic in ("colab", "vast", "azure", "--hours", "--yes", "offers", "profiles.json", "T4"):
            self.assertFalse(provider_logic in index.split("*/", 1)[1], f"index.ts holds provider logic: {provider_logic}")
        self.assertIn('"describe"', index)
        self.assertIn('"plan"', index)
        # The Pi baseline syncs the runner with the kits it serves.
        with tempfile.TemporaryDirectory() as home:
            targets = {target for _, target, _ in source_roots(ROOT, Path(home), optional=())}
            for name in PACKAGE_FILES["pi-gpu"]:
                self.assertIn(Path(home) / ".pi/agent/packages/pi-gpu" / name, targets)

    def test_native_delegation_is_off(self):
        baseline = json.loads((ROOT / "dotfiles/pi/.pi/agent/settings.json").read_text())
        self.assertFalse(any("subagent" in str(p) for p in baseline["packages"]))

    def test_memory_is_skill_only_and_not_a_child_skill(self):
        info = json.loads((PACKAGES / "pi-engram-memory/package.json").read_text())
        self.assertEqual(info["pi"], {"extensions": ["./extensions/engram.ts"], "skills": ["./skills"]})
        source = (PACKAGES / "pi-engram-memory/extensions/engram.ts").read_text()
        self.assertNotIn("registerTool", source)
        self.assertNotIn("session_before_compact", source)
        self.assertNotIn("dependencies", info)
        baseline = json.loads((ROOT / "dotfiles/pi/.pi/agent/settings.json").read_text())
        self.assertIn("./packages/pi-engram-memory", baseline["packages"])
        self.assertNotIn("./packages/pi-subagent-policy", baseline["packages"])
        self.assertFalse(any(source.startswith("npm:" + SCOPE) for source in package_sources(baseline)))
        self.assertNotIn("engram-memory", (ROOT / "skills/selection.toml").read_text())
        self.assertFalse((ROOT / ".pi/skills/engram-pilot/SKILL.md").exists())


if __name__ == "__main__":
    unittest.main()
