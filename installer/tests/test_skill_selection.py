#!/usr/bin/env python3
"""Optional shared skills follow their component in every harness (skills/selection.toml): adopted dependencies,
renamed components, retirement of exact copies (Codex included), skipped dependency installs and same-run delivery."""
from __future__ import annotations

import contextlib
import copy
import io
import json
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

import skill_selection
from bootstrap import BootstrapApp
from bootstrap_manifest import recorded_components, validate_manifest
from loomatic_paths import INSTALL_RECORD
from fixture_tree import fixture_repo, provide_fake_go

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
HARNESSES = ("claude", "codex", "pi", "antigravity")
SKILL_DIRS = {"claude": ".claude/skills", "codex": ".codex/skills", "pi": ".pi/agent/skills",
              "antigravity": ".gemini/config/skills"}
BOUND = {"browser-debug": "browser-debug", "semgrep": "semgrep", "api-probes": "posting", "discord": "discord"}


def record(home: Path, *, components: list[str] = (), dependencies: list[str] = ()) -> None:
    path = home / INSTALL_RECORD
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"format": 1, "commit": "0" * 40, "components": list(components),
                                "dependencies": list(dependencies)}))


class SkillSelectionTests(unittest.TestCase):
    def app(self, home: Path, repo: Path = REPO) -> BootstrapApp:
        return BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=False)

    def install(self, home: Path, components: list[str], *, skip: bool = True) -> BootstrapApp:
        app = self.app(home)
        with contextlib.redirect_stdout(io.StringIO()) as out:
            app.apply_install(components=components, dependencies=[], skip_dependency_install=skip, deps_only=False)
        app.log_text = out.getvalue()  # type: ignore[attr-defined]
        return app

    def test_each_tool_skill_is_bound_to_its_component(self) -> None:
        selection = skill_selection.load(REPO)
        self.assertEqual({name: component for name, (component, _) in selection.optional.items()}, BOUND)
        for component in BOUND.values():
            self.assertIn(component, MANIFEST["components"])
        for name in ("browser-debug", "semgrep"):
            config = MANIFEST["components"][name]
            self.assertEqual(config["kind"], "dependencies")
            # Its former dependency, now a package-list entry (#171, 8a): semgrep's uv-tools.toml entry, browser-debug's
            # mise.toml npm: key (playwright-cli, which [retired.dependencies] maps to it).
            self.assertEqual(config["packages"], {"semgrep": {"brew": ["mise"], "distro": ["mise"],
                                                              "mise": ["aqua:astral-sh/uv"], "uv": ["semgrep"]},
                                                  "browser-debug": {"brew": ["mise"], "distro": ["mise"],
                                                                    "mise": ["node", "npm:@playwright/cli"]}}[name])
            self.assertEqual(config["adopts_dependencies"], [name if name == "semgrep" else "playwright-cli"])
            self.assertEqual(MANIFEST["retired"]["dependencies"][config["adopts_dependencies"][0]], [name])
        self.assertNotIn("dependencies", MANIFEST["defaults"])  # no default dependency is left (#239)
        self.assertIn("browser-debug", MANIFEST["retired"]["dependencies"]["full"])

    def test_no_shared_text_names_an_optional_tool_conditionally(self) -> None:
        # A machine without the component has no instructions about its skill-bound tool (principle 2).
        texts = {path: path.read_text() for path in [*REPO.glob("contracts/**/*.md"),
                                                     *(REPO / "skills" / name / "SKILL.md"
                                                       for name in skill_selection.load(REPO).skills)]}
        for path, text in texts.items():
            lowered = text.lower()
            for word in ("semgrep", "playwright", "posting request", "browser-debug", "if installed"):
                self.assertNotIn(word, lowered, f"{path.relative_to(REPO)} mentions {word}")

    def test_adopts_dependencies_validation(self) -> None:
        self.assertEqual(validate_manifest(MANIFEST), [])
        for adopts in ([], ["missing"], "playwright-cli", ["semgrep"]):
            manifest = json.loads(json.dumps(MANIFEST))
            manifest["components"]["browser-debug"]["adopts_dependencies"] = adopts
            self.assertTrue(any("browser-debug.adopts_dependencies" in issue for issue in validate_manifest(manifest)),
                            adopts)
        manifest = json.loads(json.dumps(MANIFEST))
        manifest["components"]["zsh"]["adopts_dependencies"] = ["antigen"]  # a default component adopts nothing
        self.assertTrue(any("zsh.adopts_dependencies" in issue for issue in validate_manifest(manifest)))

    def test_a_record_with_the_dependency_has_the_component_everywhere(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            record(home, dependencies=["playwright-cli", "semgrep", "nvm"])
            self.assertEqual(recorded_components(MANIFEST, json.loads((home / INSTALL_RECORD).read_text())) & set(BOUND.values()),
                             {"browser-debug", "semgrep"})
            self.assertEqual(skill_selection.enabled_optional(REPO, home), {"browser-debug", "semgrep"})
            app = self.app(home)
            self.assertTrue({"browser-debug", "semgrep"} <= set(app.installed_opt_in_components()))
            record(home, dependencies=["nvm"])
            self.assertEqual(skill_selection.enabled_optional(REPO, home), set())
            self.assertFalse({"browser-debug", "semgrep"} & set(self.app(home).installed_opt_in_components()))

    def test_a_renamed_component_keeps_its_skill(self) -> None:
        manifest = {"components": {"new-name": {"renamed_from": ["old-name"]}}}
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            self.assertFalse(skill_selection.component_installed(home, "new-name", manifest))
            record(home, components=["old-name"])
            self.assertTrue(skill_selection.component_installed(home, "new-name", manifest))
            (home / INSTALL_RECORD).unlink()
            marker = home / ".local/state/loomatic/old-name.installed"
            marker.parent.mkdir(parents=True, exist_ok=True)
            marker.write_text("x\n")
            self.assertTrue(skill_selection.component_installed(home, "new-name", manifest))
            self.assertFalse(skill_selection.component_installed(home, "new-name"))  # without the manifest: own name only

    def test_a_recorded_adopted_dependency_keeps_its_skill_on_the_next_install(self) -> None:
        """An existing home (record: the former default playwright-cli, semgrep installed by hand) has the adopting
        components (installed_opt_in_components) and gets their skills in every harness on its next install."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            record(home, components=list(HARNESSES), dependencies=["playwright-cli", "semgrep"])
            provide_fake_go(home, REPO)  # agent-shell's, worktrunk's and browser-debug's Go commands (#308)
            self.assertTrue({"browser-debug", "semgrep"} <= set(self.app(home).installed_opt_in_components()))
            # The run syncs them. Hermetic: no Pi binary here or on CI, so its pinned-extension step is stubbed, and so
            # are the package-list steps (the harness CLIs' mise install).
            with patch.object(BootstrapApp, "install_pi_extensions"), patch.object(BootstrapApp, "install_package_lists"):
                self.install(home, [*HARNESSES, "browser-debug", "semgrep"], skip=False)
            for harness, directory in SKILL_DIRS.items():
                for name in ("browser-debug", "semgrep"):
                    self.assertEqual((home / directory / name / "SKILL.md").read_bytes(),
                                     (REPO / "skills" / name / "SKILL.md").read_bytes(), (harness, name))
                self.assertFalse((home / directory / "api-probes").exists(), harness)
            for name in ("browser-debug", "semgrep"):
                self.assertTrue((home / f".local/state/loomatic/{name}.installed").is_file())
            self.assertTrue({"browser-debug", "semgrep"} <= set(json.loads((home / INSTALL_RECORD).read_text())["components"]))

    def test_unselected_optional_skill_retires_exact_copies_and_keeps_edited_ones_in_every_harness(self) -> None:
        source = (REPO / "skills/semgrep/SKILL.md").read_bytes()
        for edited in (False, True):
            with self.subTest(edited=edited), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                record(home, dependencies=["semgrep"])  # adopted: every harness gets the skill
                self.install(home, list(HARNESSES))
                for directory in SKILL_DIRS.values():
                    self.assertEqual((home / directory / "semgrep/SKILL.md").read_bytes(), source)
                receipt = home / ".codex/skills/.loomatic-managed.json"
                self.assertIn("semgrep", json.loads(receipt.read_text())["managed_skill_dirs"])
                if edited:
                    for directory in SKILL_DIRS.values():
                        (home / directory / "semgrep/SKILL.md").write_bytes(source + b"local note\n")
                record(home, dependencies=[])
                app = self.install(home, list(HARNESSES))
                for harness, directory in SKILL_DIRS.items():
                    with self.subTest(harness=harness):
                        self.assertEqual((home / directory / "semgrep/SKILL.md").exists(), edited)
                        self.assertEqual((app.backup_dir / directory / "semgrep/SKILL.md").is_file(), not edited)
                        self.assertTrue((home / directory / "implementation/SKILL.md").is_file())
                # An edited Codex copy stays claimed by the receipt, so each later sync reports it again.
                self.assertEqual("semgrep" in json.loads(receipt.read_text())["managed_skill_dirs"], edited)
                self.assertEqual("Preserving modified optional skill" in app.log_text, edited)  # type: ignore[attr-defined]

    def test_a_skipped_dependency_install_neither_enables_nor_records_a_dependencies_component(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(home, ["claude", "browser-debug"], skip=True)
            self.assertFalse((home / ".claude/skills/browser-debug").exists())
            self.assertFalse((home / ".local/state/loomatic/browser-debug.installed").exists())
            self.assertNotIn("browser-debug", json.loads((home / INSTALL_RECORD).read_text())["components"])
            # A plain sync component (posting) syncs without dependencies: its optional skill comes with it.
            self.install(home, ["claude", "posting"], skip=True)
            self.assertTrue((home / ".claude/skills/api-probes/SKILL.md").is_file())

    def test_a_component_its_go_cannot_build_neither_enables_nor_records_itself(self) -> None:
        # A component with a go sync root (discord) the configuration-only sync stops (no pinned Go, gobuild.go_ready)
        # and that the home did not have brings nothing: no command, no marker, no record entry, no optional skill,
        # and no installed harness is pulled into the sync for it (skill_dependents).
        marker, binary = ".local/state/loomatic/discord.installed", ".local/bin/discord-bot"
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(home, ["claude"], skip=True)
            self.assertEqual(self.app(home).skill_dependents(["discord"], True), [])
            app = self.install(home, ["claude", "discord"], skip=True)
            self.assertEqual(app.stopped_components, {"discord"})
            self.assertFalse((home / ".claude/skills/discord").exists())
            self.assertFalse((home / binary).exists())
            self.assertFalse((home / marker).exists())
            self.assertNotIn("discord", json.loads((home / INSTALL_RECORD).read_text())["components"])
            # With the pinned Go there, the same sync builds its command and brings its skill.
            provide_fake_go(home, REPO)
            self.assertEqual(self.app(home).skill_dependents(["discord"], True), ["claude"])
            app = self.install(home, ["claude", "discord"], skip=True)
            self.assertEqual(app.stopped_components, set())
            self.assertTrue((home / ".claude/skills/discord/SKILL.md").is_file())
            self.assertTrue((home / binary).is_file())
            self.assertTrue((home / marker).is_file())
            self.assertIn("discord", json.loads((home / INSTALL_RECORD).read_text())["components"])

    def test_selecting_a_skill_component_alone_syncs_the_installed_harnesses(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = self.app(home)
            self.assertEqual(app.skill_dependents(["browser-debug"], False), [])  # no harness installed
            self.install(home, ["claude", "pi"])
            app = self.app(home)
            self.assertEqual(app.skill_dependents(["browser-debug"], False), ["claude", "pi"])
            self.assertEqual(app.skill_dependents(["browser-debug"], True), [])  # skipped: nothing enabled
            self.assertEqual(app.skill_dependents(["claude", "posting"], False), ["pi"])
            self.assertEqual(app.skill_dependents(["lazydocker"], False), [])  # carries no skill
            # A component a selected one implies counts too: here lazydocker implies browser-debug.
            implying = copy.deepcopy(MANIFEST)
            implying["components"]["lazydocker"]["implies"] = ["browser-debug"]
            app = BootstrapApp(repo_root=REPO, home=home, manifest=implying, dry_run=False)
            self.assertEqual(app.skill_dependents(["lazydocker"], False), ["claude", "pi"])
            record(home, dependencies=["playwright-cli"])
            self.assertEqual(self.app(home).skill_dependents(["browser-debug"], False), [])  # already enabled

    def test_every_harness_installs_the_forge_scripts_from_tools_forge_lib(self) -> None:
        # forge-task moved to tools/forge/lib (#174); the forge-pr-workflow skill keeps scripts/forge_task.py and
        # scripts/forge/* in every harness, sync after sync, and every file of the tool is assembled into it.
        lib = REPO / "tools/forge/lib"
        tool = {path.relative_to(lib).as_posix() for path in lib.rglob("*")
                if path.is_file() and "__pycache__" not in path.parts and path.suffix != ".pyc"}
        self.assertIn("forge_task.py", tool)
        self.assertIn("forge/__init__.py", tool)
        selection = skill_selection.load(REPO)
        self.assertEqual(selection.sources["forge-pr-workflow"],
                         {f"scripts/{item}": f"tools/forge/lib/{item}" for item in sorted(tool)})
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            for _ in range(2):
                self.install(home, list(HARNESSES))
                for harness, directory in SKILL_DIRS.items():
                    installed = home / directory / "forge-pr-workflow"
                    with self.subTest(harness=harness):
                        self.assertEqual({path.relative_to(installed).as_posix() for path in installed.rglob("*")
                                          if path.is_file()}, {"SKILL.md", *(f"scripts/{item}" for item in tool)})
                        for item in tool:
                            self.assertEqual((installed / "scripts" / item).read_bytes(), (lib / item).read_bytes(),
                                             item)
                        self.assertEqual((installed / "SKILL.md").read_bytes(),
                                         (REPO / "skills/forge-pr-workflow/SKILL.md").read_bytes())

    def assembly_repo(self, root: Path, files: str) -> Path:
        """A repository whose skill demo has its own SKILL.md and agents/ metadata and maps files from tools/."""
        repo = root / "repo"
        for relative, text in (("skills/demo/SKILL.md", "---\nname: demo\n---\n"),
                               ("skills/demo/agents/openai.yaml", "interface: {}\n"),
                               ("tools/demo/lib/run.py", "print('run')\n"),
                               ("tools/demo/lib/pkg/__init__.py", "")):
            (repo / relative).parent.mkdir(parents=True, exist_ok=True)
            (repo / relative).write_text(text)
        (repo / "skills/selection.toml").write_text(f"[skills]\ndemo = {files}\n")
        return repo

    def test_a_skill_file_from_an_external_source_must_be_a_file_under_tools(self) -> None:
        # The external-source form (#174, skill assembly): a tool's own file, mapped inside the skill.
        refused = {
            '{ path = "scripts/x.py", source = "../tools/x.py" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = "tools/../skills/x.py" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = "tools/a/../../x.py" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = "/repo/tools/x.py" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = "scripts/x.py" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = "tools" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = "tools//x.py" }': "is not a file under tools/",
            '{ path = "scripts/x.py", source = 1 }': "is not a file under tools/",
            '{ path = "scripts/x.py" }': "an external source is",
            '{ path = "scripts/x.py", source = "tools/x.py", mode = 1 }': "an external source is",
            '{ path = "SKILL.md", source = "tools/x.py" }': "SKILL.md comes from the skill's directory",
            '{ path = "../x.py", source = "tools/x.py" }': "Invalid skill selection path",
            '{ path = "/x.py", source = "tools/x.py" }': "Invalid skill selection path",
        }
        for entry, message in refused.items():
            with self.subTest(entry=entry), tempfile.TemporaryDirectory() as raw:
                repo = self.assembly_repo(Path(raw), f'["SKILL.md", {entry}]')
                with self.assertRaisesRegex(Exception, message) as caught:  # refused, never a crash
                    skill_selection.load(repo)
                self.assertIsInstance(caught.exception, ValueError)

    def test_an_external_source_must_resolve_to_a_file_inside_tools(self) -> None:
        # Resolved paths, not only their text: a directory, a missing file or a symlink leading out of tools/ is
        # refused before any sync.
        cases = {
            "directory": ("tools/demo/lib", None),
            "missing": ("tools/demo/lib/missing.py", None),
            "symlinked directory": ("tools/outside-dir/secret.py", ("tools/outside-dir", "outside")),
            "symlinked file": ("tools/demo/lib/link.py", ("tools/demo/lib/link.py", "outside/secret.py")),
        }
        for label, (source, link) in cases.items():
            with self.subTest(label), tempfile.TemporaryDirectory() as raw:
                repo = self.assembly_repo(Path(raw), f'["SKILL.md", {{ path = "scripts/x.py", source = "{source}" }}]')
                (repo / "outside").mkdir()
                (repo / "outside/secret.py").write_text("secret\n")
                if link:
                    (repo / link[0]).symlink_to(repo / link[1])
                with self.assertRaisesRegex(ValueError, "is not a file under tools/"):
                    skill_selection.whitelist(repo, Path(raw) / "home")

    def test_an_external_source_is_installed_at_its_path_inside_the_skill(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            repo = self.assembly_repo(root, '["SKILL.md", { path = "scripts/run.py", source = "tools/demo/lib/run.py" },'
                                            ' { path = "scripts/pkg/__init__.py", source = "tools/demo/lib/pkg/__init__.py" }]')
            home = root / "home"
            selection = skill_selection.load(repo)
            self.assertEqual(selection.files("demo"), ("SKILL.md", "scripts/run.py", "scripts/pkg/__init__.py"))
            self.assertEqual(skill_selection.whitelist(repo, home), [
                ("demo", Path("SKILL.md"), repo / "skills/demo/SKILL.md"),
                ("demo", Path("scripts/run.py"), repo / "tools/demo/lib/run.py"),
                ("demo", Path("scripts/pkg/__init__.py"), repo / "tools/demo/lib/pkg/__init__.py"),
            ])
            # Codex mirrors the assembled tree: the skill's directory (agents/ included) and the external files.
            self.assertEqual(skill_selection.assembled(repo, "demo"), {
                "SKILL.md": repo / "skills/demo/SKILL.md", "agents/openai.yaml": repo / "skills/demo/agents/openai.yaml",
                "scripts/pkg/__init__.py": repo / "tools/demo/lib/pkg/__init__.py",
                "scripts/run.py": repo / "tools/demo/lib/run.py",
            })
            app = BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=False)
            with contextlib.redirect_stdout(io.StringIO()):
                for _ in range(2):  # a second sync keeps the assembled files (delete=True mirrors the assembled tree)
                    app.sync_codex_skills()
            installed = home / ".codex/skills/demo"
            self.assertEqual(sorted(path.relative_to(installed).as_posix() for path in installed.rglob("*")
                                    if path.is_file()),
                             ["SKILL.md", "agents/openai.yaml", "scripts/pkg/__init__.py", "scripts/run.py"])
            self.assertEqual((installed / "scripts/run.py").read_text(), "print('run')\n")
            self.assertTrue(skill_selection.exact_copy(home, installed, skill_selection.assembled(repo, "demo")))
            # A file both in the skill's directory and mapped from an external source is refused.
            (repo / "skills/demo/scripts").mkdir()
            (repo / "skills/demo/scripts/run.py").write_text("print('shadow')\n")
            with self.assertRaisesRegex(ValueError, "is both in skills/demo and mapped from tools/demo/lib/run.py"):
                skill_selection.assembled(repo, "demo")


if __name__ == "__main__":
    unittest.main()
