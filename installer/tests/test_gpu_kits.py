"""The GPU kit components (colab-llm, vast-llm, azure-llm) on the Go commands (#309, the gpu switchover).

A kit's go sync roots (gpu-provider, gpu-helper, gpu-eval, gpu-bench and its profiles command) are built into
~/.local/bin before its files, because the plan renders the kit's Pi models with that gpu-provider (`pi-models`); the
kit installs no Python helper any more, and the former ones go while unmodified. Without the pinned Go a kit is not
synced at all (go_only): a home of the Python era keeps its working kit as it is, and a fresh home gets none. The fixture
pinned Go (fixture_tree.FAKE_PINNED_GO) builds a gpu-provider script whose pi-models prints a fixture provider. Mirrored
by installer/internal/app/gpu_kits_test.go.
"""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError, load_manifest
from fixture_tree import fixture_repo, provide_fake_go

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
RECORD = ".local/state/loomatic/installed.json"
# kit -> (its provider, its Go commands, its port's default)
KITS = {
    "colab-llm": ("colab", ["gpu-provider", "gpu-helper", "gpu-eval", "colab-profiles"], "18000"),
    "vast-llm": ("vast", ["gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "vast-profiles"], "18081"),
    "azure-llm": ("azure", ["gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "azure-profiles"], "18082"),
}
FORMER_HELPERS = ("lib/gpu.py", "lib/gpu_common.py", "lib/serving.py", "lib/bench.py", "lib/vast_profiles.py")
ENVIRONMENT = {"PI_CODING_AGENT_DIR": "", "VAST_API_KEY": "", "FIXTURE_PI_MODELS_REFUSAL": ""}
PORTS = ("COLAB_LLM_PORT", "VAST_LLM_PORT", "AZURE_LLM_PORT")  # unset: each kit's default port
# The pi-gpu package a Python-era kit installed: its index.ts ran the kit's lib/gpu.py.
PI_GPU_FORMER = {name: f"// the Python-era pi-gpu {name}\n".encode()
                 for name in ("package.json", "README.md", "gpu-job.ts", "index.ts")}


def tree(root: Path) -> dict[str, bytes]:
    """Every file under root (relative path -> content), links as their target."""
    out: dict[str, bytes] = {}
    for path in sorted(root.rglob("*")):
        if path.is_symlink():
            out[str(path.relative_to(root))] = os.readlink(path).encode()
        elif path.is_file():
            out[str(path.relative_to(root))] = path.read_bytes()
    return out


class GPUKitTests(unittest.TestCase):
    def setUp(self) -> None:
        raw = tempfile.TemporaryDirectory(prefix="gpu-kits-")
        self.addCleanup(raw.cleanup)
        self.home = Path(raw.name).resolve() / "home"
        self.home.mkdir()

    def sync(self, components: list[str], *, dry_run: bool = False, **environment: str) -> tuple[BootstrapApp, str]:
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=dry_run)
        output = io.StringIO()
        env = {**ENVIRONMENT, "HOME": str(self.home), **environment}
        # No kit reads a credential; Pi's own sync reads none here (no key in this home).
        keys = {"return_value": {}} if "pi" in components else {"side_effect": AssertionError("credential read")}
        with contextlib.redirect_stdout(output), patch.dict(os.environ, env), \
                patch.object(BootstrapApp, "pi_api_keys", **keys):
            for name in PORTS:
                os.environ.pop(name, None)
            app.apply_install(components=components, dependencies=[], skip_dependency_install=True, deps_only=False)
        return app, output.getvalue()

    def recorded(self) -> list[str]:
        return json.loads((self.home / RECORD).read_text())["components"]

    def python_era_kit(self, *, modified: str = "", package: bool = False) -> Path:
        """A vast-llm kit as the Python era installed it: its code with the Python helpers (each in the receipt, one
        edited by hand when modified names it), its launcher, its marker and its install record; with package, its
        pi-gpu package too (the Python-era files PI_GPU_FORMER, in the receipt)."""
        code = self.home / ".local/share/vast-llm"
        hashes = {}
        if package:
            for name, content in PI_GPU_FORMER.items():
                target = self.home / ".pi/agent/packages/pi-gpu" / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(content)
                hashes[f"package/{name}"] = hashlib.sha256(content).hexdigest()
        for name in (*FORMER_HELPERS, "vast-llm"):
            content = f"# the former {name}\n".encode()
            (code / name).parent.mkdir(parents=True, exist_ok=True)
            (code / name).write_bytes(content if name != modified else b"# edited by hand\n")
            hashes[f"code/{name}"] = hashlib.sha256(content).hexdigest()
        launcher = self.home / ".local/bin/vast-llm"
        launcher.parent.mkdir(parents=True, exist_ok=True)
        launcher.write_text(f"#!/usr/bin/env bash\nexec '{code / 'vast-llm'}' \"$@\"\n")
        launcher.chmod(0o755)
        hashes["launcher"] = hashlib.sha256(launcher.read_bytes()).hexdigest()
        (code / ".loomatic-managed.json").write_text(json.dumps({"files": hashes}, indent=2, sort_keys=True) + "\n")
        marker = self.home / ".local/state/loomatic/vast-llm.installed"
        marker.parent.mkdir(parents=True, exist_ok=True)
        marker.write_text("vast-llm installed by loomatic bootstrap\n")
        (self.home / RECORD).write_text(json.dumps({"format": 1, "components": ["vast-llm"]}))
        return code

    def test_each_kit_builds_its_go_commands_first_then_syncs_its_files_and_the_rendered_pi_models(self) -> None:
        for kit, (provider, commands, port) in KITS.items():
            with self.subTest(kit=kit):
                self.setUp()
                provide_fake_go(self.home, REPO)
                app, output = self.sync([kit])
                for command in commands:
                    self.assertTrue((self.home / ".local/bin" / command).is_file(), command)
                code = self.home / ".local/share" / kit
                self.assertTrue((code / kit).is_file())
                self.assertEqual(sorted(path.name for path in code.rglob("*.py") if "remote" not in path.parts), [])
                lines = output.splitlines()
                built = min(index for index, line in enumerate(lines) if "built from ./tools/gpu/cmd/" in line)
                synced = min(index for index, line in enumerate(lines) if line.startswith("[bootstrap] Syncing")
                             and f"/.local/share/{kit}/" in line)
                self.assertLess(built, synced, output[-3000:])  # the Go commands first
                models = json.loads((self.home / ".pi/agent/models.json").read_text())["providers"][provider]
                self.assertEqual(models["baseUrl"], f"http://127.0.0.1:{port}/v1")
                self.assertEqual([model["id"] for model in models["models"]], [f"fixture-{kit}"])
                self.assertTrue((self.home / f".local/state/loomatic/{kit}.installed").is_file())
                self.assertIn(kit, self.recorded())
                self.assertNotIn(kit, app.stopped_components)

    def test_the_manifest_lists_each_kits_go_commands_as_targets_and_backup_targets(self) -> None:
        # PR #326 review #4: preview names the commands a kit builds into ~/.local/bin, and a conflicting file there
        # moves to the run's backup (install_go_binary).
        for kit, (_, commands, _) in KITS.items():
            with self.subTest(kit=kit):
                component = MANIFEST["components"][kit]
                roots = [root["target"] for root in component["sync_roots"] if root.get("type") == "go"]
                self.assertEqual(roots, [f"~/.local/bin/{command}" for command in commands])
                for target in roots:
                    self.assertIn(target, component["targets"])
                    self.assertIn(target, component["backup_targets"])

    def test_the_former_kits_python_helpers_go_while_unmodified_once_its_go_commands_build(self) -> None:
        code = self.python_era_kit(modified="lib/serving.py")
        provide_fake_go(self.home, REPO)
        self.sync(["vast-llm"])
        for name in FORMER_HELPERS:
            self.assertEqual((code / name).exists(), name == "lib/serving.py", name)
        self.assertTrue((self.home / ".local/bin/vast-profiles").is_file())

    def test_without_the_pinned_go_a_python_era_kit_stays_as_it_is_and_recorded(self) -> None:
        self.python_era_kit()
        before = tree(self.home)
        app, output = self.sync(["vast-llm"])
        lines = [line for line in output.splitlines() if "vast-llm" in line and "not synced" in line]
        self.assertEqual(len(lines), 1, output[-3000:])
        self.assertTrue(lines[0].startswith("[bootstrap] Configuration only: vast-llm not synced: its Go commands "
                                            "build with the pinned Go "), lines[0])
        self.assertTrue(lines[0].endswith("installer/sync.py install --yes --components vast-llm"), lines[0])
        after = tree(self.home)
        kit = [name for name in before if name.startswith((".local/share/vast-llm/", ".local/bin/", ".pi/"))]
        self.assertEqual({name: after.get(name) for name in kit}, {name: before[name] for name in kit})
        self.assertFalse(any(name.startswith((".local/bin/gpu-", ".pi/")) for name in after))
        self.assertIn("vast-llm", app.stopped_components)
        self.assertIn("vast-llm", self.recorded())

    def test_a_pi_sync_keeps_a_python_era_kits_pi_gpu_package_until_the_kit_builds_its_go_commands(self) -> None:
        # PR #326 review #2: the new index.ts runs ~/.local/bin/gpu-provider; replacing the Python-era one before the
        # kit builds it would leave /gpu without a kit (stop and down included) on a working kit.
        for components in (["pi", "vast-llm"], ["pi"]):
            with self.subTest(components=components):
                self.setUp()
                package = self.home / ".pi/agent/packages/pi-gpu"
                self.python_era_kit(package=True)
                _, output = self.sync(components)
                self.assertEqual({name: (package / name).read_bytes() for name in PI_GPU_FORMER}, PI_GPU_FORMER)
                self.assertIn(f"[bootstrap] Keeping the installed Pi package {package}: a GPU kit still runs on its "
                              "Python-era helpers (vast-llm); installer/sync.py install --yes --components vast-llm "
                              "builds its Go commands and replaces the package", output)
                self.assertTrue((self.home / ".pi/agent/AGENTS.md").is_file())  # the rest of Pi still syncs
        # With its Go commands the kit, synced after Pi, replaces the package and its receipt.
        provide_fake_go(self.home, REPO)
        self.sync(["pi", "vast-llm"])
        for name in PI_GPU_FORMER:
            self.assertEqual((package / name).read_bytes(), (REPO / "pi-packages/pi-gpu" / name).read_bytes(), name)
        receipt = json.loads((self.home / ".local/share/vast-llm/.loomatic-managed.json").read_text())["files"]
        self.assertEqual(receipt["package/index.ts"],
                         hashlib.sha256((REPO / "pi-packages/pi-gpu/index.ts").read_bytes()).hexdigest())
        # Then a Pi sync syncs it again; so does one in a home without a Python-era kit.
        (package / "README.md").write_bytes(b"stale\n")
        _, output = self.sync(["pi"])
        self.assertNotIn("Keeping the installed Pi package", output)
        self.assertEqual((package / "README.md").read_bytes(), (REPO / "pi-packages/pi-gpu/README.md").read_bytes())

    def test_without_the_pinned_go_the_preflight_leaves_a_stopped_kit_alone(self) -> None:
        # PR #326 review #3: a hand-edited Python-era kit this run leaves as it is (stopped_components) must not fail
        # the whole sync in the preflight.
        code = self.python_era_kit(modified="vast-llm")
        app, output = self.sync(["pi", "vast-llm"])
        self.assertIn("vast-llm", app.stopped_components)
        self.assertIn("Configuration only: vast-llm not synced: ", output)
        self.assertEqual((code / "vast-llm").read_bytes(), b"# edited by hand\n")
        self.assertTrue((self.home / ".pi/agent/AGENTS.md").is_file())

    def test_without_the_pinned_go_a_fresh_home_gets_no_kit_and_no_record(self) -> None:
        app, output = self.sync(["colab-llm"])
        self.assertIn("Configuration only: colab-llm not synced: ", output)
        self.assertFalse((self.home / ".local/share/colab-llm").exists())
        self.assertFalse((self.home / ".local/bin/colab-llm").exists())
        self.assertFalse((self.home / ".local/state/loomatic/colab-llm.installed").exists())
        self.assertNotIn("colab-llm", self.recorded())

    def test_a_refused_pi_models_stops_the_kit_before_any_of_its_files(self) -> None:
        provide_fake_go(self.home, REPO)
        with self.assertRaisesRegex(BootstrapError, "^Invalid VAST_LLM_PORT$"):
            self.sync(["vast-llm"], FIXTURE_PI_MODELS_REFUSAL="Invalid VAST_LLM_PORT")
        self.assertTrue((self.home / ".local/bin/gpu-provider").is_file())  # its Go commands came first
        self.assertFalse((self.home / ".local/share/vast-llm").exists())
        self.assertFalse((self.home / ".pi/agent/models.json").exists())

    def test_a_dry_run_names_the_go_builds_and_the_pi_models_and_writes_nothing(self) -> None:
        _, output = self.sync(["azure-llm"], dry_run=True)
        for command in KITS["azure-llm"][1]:
            self.assertIn(f"Would build {self.home}/.local/bin/{command} from ./tools/gpu/cmd/{command}", output)
        self.assertIn(f"Would render the azure provider's Pi models with {self.home}/.local/bin/gpu-provider pi-models "
                      f"and merge them into {self.home}/.pi/agent/models.json", output)
        self.assertEqual(tree(self.home), {})

    def test_the_former_colab_qwen_kit_moves_and_syncs_with_its_marker_only_with_its_go_commands(self) -> None:
        for relative in (".local/state/colab-qwen/ssh", ".local/share/colab-qwen", ".config/colab-qwen"):
            (self.home / relative).mkdir(parents=True)
        (self.home / ".local/state/colab-qwen/ssh/id_ed25519").write_text("not-a-key-test-fixture")
        marker = self.home / ".local/state/loomatic/colab-qwen.installed"
        marker.parent.mkdir(parents=True)
        marker.write_text("colab-qwen installed by loomatic bootstrap\n")
        # Without the pinned Go nothing moves: the kit stays as it is under its former name.
        _, output = self.sync(["colab-llm"])
        self.assertIn("Configuration only: colab-llm not synced: ", output)
        self.assertTrue((self.home / ".local/state/colab-qwen/ssh/id_ed25519").is_file())
        self.assertFalse((self.home / ".local/state/colab-llm").exists())
        provide_fake_go(self.home, REPO)
        _, output = self.sync(["colab-llm"])
        self.assertIn(f"Moving {self.home / '.local/state/colab-qwen'}", output)
        self.assertEqual((self.home / ".local/state/colab-llm/ssh/id_ed25519").read_text(), "not-a-key-test-fixture")
        self.assertTrue((self.home / ".local/share/colab-llm/colab-llm").is_file())
        self.assertTrue((self.home / ".local/state/loomatic/colab-llm.installed").is_file())

    def test_a_repository_target_under_a_symlinked_root_is_refused_as_the_repository(self) -> None:
        # #309: a checkout reached through a symlinked root (macOS /tmp is /private/tmp): a target inside it is refused
        # as a repository target, both sides resolved, never only as a symlinked path.
        import gpu_install
        link = self.home.parent / "linked-checkout"
        link.symlink_to(REPO)
        for agent in (link / "dotfiles/pi/.pi/agent", REPO / "dotfiles/pi/.pi/agent"):
            with self.subTest(agent=str(agent)), patch.dict(os.environ, {**ENVIRONMENT, "PI_CODING_AGENT_DIR": str(agent)}):
                with self.assertRaisesRegex(ValueError, "^Colab target must not be inside the repository$"):
                    gpu_install.plan(link, self.home, "colab-llm")

    def test_the_doctor_checks_a_kit_without_its_go_commands(self) -> None:
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        with patch.dict(os.environ, {**ENVIRONMENT, "HOME": str(self.home)}):
            report = app.doctor(components={"vast-llm"}, probe_installers=False)
        self.assertTrue(report["components"]["vast-llm"]["ok"], report["components"]["vast-llm"])
        self.assertEqual(tree(self.home), {})


if __name__ == "__main__":
    unittest.main()
