#!/usr/bin/env python3
"""`install --changed-since REF` picks the default components whose sources changed; synthetic git repo."""
from __future__ import annotations

import contextlib
import io
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import bootstrap
import skill_selection
import bootstrap_app.install as bootstrap_install
from bootstrap import CUSTOM_KINDS, INSTALLER_CORE, BootstrapApp, load_manifest

REPO = Path(__file__).resolve().parents[2]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")


class ChangedSinceTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.env = {**os.environ, "GIT_CONFIG_GLOBAL": str(self.root / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"}
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.git("init", "-q", "-b", "main")
        self.write("installer/legacy/retired-paths.json", "{}\n")
        self.write("README.md", "x\n")
        self.commit("base")

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def git(self, *args: str) -> str:
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *args], cwd=self.repo, env=self.env,
                              check=True, capture_output=True, text=True).stdout.strip()

    def write(self, path: str, text: str) -> None:
        target = self.repo / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text)

    def commit(self, message: str) -> str:
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")

    def mark(self, name: str) -> None:
        """Write the state file a bootstrap install of opt-in component name leaves behind."""
        marker = self.root / "home" / MANIFEST["components"][name]["installed_marker"][2:]
        marker.parent.mkdir(parents=True, exist_ok=True)
        marker.write_text(f"{name} installed by loomatic bootstrap\n")

    def picked(self, ref: str) -> list[str]:
        app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=True)
        with contextlib.redirect_stdout(io.StringIO()):
            return app.components_changed_since(ref)

    def test_paths_map_to_components(self) -> None:
        base = self.git("rev-parse", "HEAD")
        self.assertEqual(self.picked(base), [])
        self.write("tools/mux/bin/herdr-service", "#!/bin/sh\n")
        self.write("docs/herdr.md", "doc\n")
        self.commit("herdr helper")
        self.assertEqual(self.picked(base), ["herdr"])
        self.write("skills/review/SKILL.md", "skill\n")
        self.commit("skill")
        self.assertEqual(set(self.picked(base)), {"herdr", "pi", "claude", "codex", "antigravity"})

    def test_moved_helpers_pick_the_component_that_installs_them(self) -> None:
        # The helper commands live in tools/helpers/bin (#174): a change to one still syncs the component that
        # installs it (the manifest's sync roots, the Pi and Worktrunk installers' own sources).
        for source, component in (("tools/helpers/bin/agent-aware-ssh-sign", "git"),
                                  ("tools/helpers/bin/wt-hydrate", "worktrunk"),
                                  ("tools/helpers/bin/safe-run", "pi"),
                                  ("tools/helpers/bin/rex", "rex"),
                                  ("tools/helpers/bin/rex-app-settings", "rex"),
                                  ("tools/helpers/bin/via-mac-egress", "herdr")):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"#!/bin/sh\necho {base}\n")
                self.commit(source)
                self.assertEqual(self.picked(base), [component])

    def test_the_moved_forge_scripts_sync_every_harness(self) -> None:
        # forge-task lives in tools/forge/lib (#174) and is assembled into the forge-pr-workflow skill of every harness:
        # a change to it still syncs each of them.
        for source in ("tools/forge/lib/forge_task.py", "tools/forge/lib/forge/core.py"):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"# {base}\n")
                self.commit(source)
                self.assertEqual(set(self.picked(base)), {"pi", "claude", "codex", "antigravity"})

    def test_moved_engram_sources_pick_the_components_that_install_them(self) -> None:
        # The memory CLI, its launchers and hook live in tools/engram and its skill in skills/engram-memory (#174): a
        # change to one still syncs each component that installs it; the tests and the bench install nothing.
        for source, components in (("tools/engram/bin/agent-memory", {"engram-memory"}),
                                   ("tools/engram/hooks/agent-memory-hook", {"engram-memory"}),
                                   ("tools/engram/lib/engram_memory.py", {"engram-memory", "pi"}),
                                   ("tools/engram/lib/engram_app/store.py", {"engram-memory", "pi"}),
                                   ("tools/engram/bin/pi-memory", {"pi"}),
                                   ("skills/engram-memory/SKILL.md",
                                    {"engram-memory", "pi", "claude", "codex", "antigravity"}),
                                   ("tools/engram/tests/test_engram_list.py", set()),
                                   ("tools/engram/bench/measure_engram_recall.py", set())):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"# {base}\n")
                self.commit(source)
                self.assertEqual(set(self.picked(base)), components)

    def test_moved_pi_packages_pick_the_components_that_install_them(self) -> None:
        # The Pi packages live in pi-packages/ (#174): the pi component installs each, and every GPU kit installs pi-gpu.
        for kit in ("colab-llm", "vast-llm", "azure-llm"):
            self.mark(kit)
        for source, components in (("pi-packages/pi-render/index.ts", {"pi"}),
                                   ("pi-packages/pi-loomatic-core/index.ts", {"pi"}),
                                   ("pi-packages/pi-engram-memory/extensions/engram.ts", {"pi"}),
                                   ("pi-packages/pi-gpu/vast/index.ts", {"pi", "colab-llm", "vast-llm", "azure-llm"})):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"// {base}\n")
                self.commit(source)
                self.assertEqual(set(self.picked(base)), components)

    def test_moved_mux_sources_pick_the_components_that_install_them(self) -> None:
        # The mux launchers, modules and Herdr plugins live in tools/mux, git-ff-default in tools/mux/bin and the
        # orchestration skill in skills/orchestration (#174): a change to one still syncs each component that installs
        # it; the example routing table, the member's pyproject and its tests install nothing.
        for source, components in (("tools/mux/bin/lane", {"mux"}), ("tools/mux/bin/lane-heavy", {"mux"}),
                                   ("tools/mux/bin/mux-job", {"mux"}), ("tools/mux/bin/mux", {"mux"}),
                                   ("tools/mux/lib/mux_lane/state.py", {"mux"}),
                                   ("tools/mux/lib/mux_shared.py", {"mux"}),
                                   ("tools/mux/lib/lane_session.py", {"mux"}),
                                   ("tools/mux/bin/herdr-job", {"herdr"}), ("tools/mux/bin/herdr-layout", {"herdr"}),
                                   ("tools/mux/bin/herdr-service", {"herdr"}),
                                   ("tools/mux/herdr-plugins/laneguard/laneguard.py", {"herdr"}),
                                   ("tools/mux/herdr-plugins/autoname/herdr-plugin.toml", {"herdr"}),
                                   ("tools/mux/bin/git-ff-default", {"git"}),
                                   ("skills/orchestration/SKILL.md",
                                    {"orchestration", "pi", "claude", "codex", "antigravity"}),
                                   ("tools/mux/routing.example.toml", set()),
                                   ("tools/mux/pyproject.toml", set()),
                                   ("tools/mux/tests/conftest.py", set()),
                                   ("tools/mux/tests/fakes/fake_rex_hygiene.py", set()),
                                   ("tools/mux/tests/lane/test_lane_core.py", set())):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"# {base}\n")
                self.commit(source)
                self.assertEqual(set(self.picked(base)), components)

    def test_moved_dotfiles_pick_the_components_that_install_them(self) -> None:
        # The configuration trees live in dotfiles/<tool> (#174): a change to one still syncs the component that
        # installs it (the manifest's sync roots, the harness and Worktrunk installers' own sources); the moved
        # configuration tests install nothing.
        for name in ("nvim", "ssh", "harlequin", "posting"):
            self.mark(name)  # opt-in: picked only where installed
        for source, components in (("dotfiles/zsh/.zshrc", {"zsh"}), ("dotfiles/zsh/.config/zsh/env.zsh", {"zsh"}),
                                   ("dotfiles/nvim/.config/nvim/init.lua", {"nvim"}),
                                   ("dotfiles/git/.gitconfig", {"git"}), ("dotfiles/ssh/.ssh/config", {"ssh"}),
                                   ("dotfiles/claude/.claude/settings.json", {"claude"}),
                                   ("installer/legacy/claude/retired-settings.toml", {"claude"}),
                                   ("dotfiles/codex/.codex/config.toml", {"codex"}),
                                   ("dotfiles/antigravity/.gemini/antigravity-cli/settings.json", {"antigravity"}),
                                   ("dotfiles/rex/.config/rex/init.lua", {"rex"}),
                                   ("dotfiles/herdr/.config/herdr/config.toml", {"herdr"}),
                                   ("dotfiles/worktrunk/.config/worktrunk/config.toml", {"worktrunk"}),
                                   ("dotfiles/harlequin/.config/harlequin/config.toml", {"harlequin"}),
                                   ("dotfiles/posting/.config/posting/config.yaml", {"posting"}),
                                   ("tests/dotfiles/test_zsh_startup.py", set()),
                                   ("tests/dotfiles/nvim_runtime_smoke.lua", set())):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"# {base}\n")
                self.commit(source)
                self.assertEqual(set(self.picked(base)), components)

    def test_the_moved_retirement_lists_pick_their_harness(self) -> None:
        # Each harness's retired-settings.toml left its configuration tree for installer/legacy/<harness> (#174): a
        # change to one still syncs that harness, as it did beside its tree.
        for harness in ("claude", "antigravity", "pi"):
            with self.subTest(harness=harness):
                base = self.git("rev-parse", "HEAD")
                self.write(f"installer/legacy/{harness}/retired-settings.toml", f"# {base}\n")
                self.commit(harness)
                self.assertEqual(self.picked(base), [harness])

    def test_moved_pi_configuration_picks_pi(self) -> None:
        # The Pi configuration left pi/ for dotfiles/pi, its provenance and project resources for skills/ (#174): a
        # change to one still syncs Pi.
        for source in ("dotfiles/pi/.pi/agent/settings.json", "dotfiles/pi/.pi/agent/AGENTS.md",
                       "dotfiles/pi/.config/rpiv-ask-user-question/config.json", "installer/legacy/pi/retired-settings.toml"):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"# {base}\n")
                self.commit(source)
                self.assertEqual(self.picked(base), ["pi"])
        for source in ("skills/PROVENANCE.md", "skills/project-resources/README.md"):
            with self.subTest(source=source):
                base = self.git("rev-parse", "HEAD")
                self.write(source, f"# {base}\n")
                self.commit(source)
                self.assertIn("pi", self.picked(base))

    def test_installer_modules_and_retired_paths_count(self) -> None:
        base = self.git("rev-parse", "HEAD")
        self.write("installer/lib/loomatic_installer/worktrunk_config.py", "# changed\n")
        self.write("installer/legacy/retired-paths.json", json.dumps({"engram-memory": {"~/.x": ["0" * 64]}}) + "\n")
        self.commit("installer and retirement")
        self.assertEqual(set(self.picked(base)), {"worktrunk", "engram-memory"})

    def test_modules_an_installer_imports_count_too(self) -> None:
        # The harness installers share harness_config: a change there re-syncs each importer,
        # directly, through another installer module or from a function-level import.
        self.write("installer/lib/loomatic_installer/antigravity_config.py", "from harness_config import lane_guard_command\n")
        self.write("installer/lib/loomatic_installer/claude_config.py", "from engram_config import merge_hooks\n")
        self.write("installer/lib/loomatic_installer/worktrunk_config.py", "import engram_config\n")
        self.write("installer/lib/loomatic_installer/engram_config.py", "def helper():\n    from harness_config import Write\n")
        self.write("installer/lib/loomatic_installer/harness_config.py", "# guard\n")
        self.write("installer/lib/loomatic_installer/pi_config.py", "import json\n")
        base = self.commit("installers")
        self.write("installer/lib/loomatic_installer/harness_config.py", "# guard answers a decision\n")
        self.commit("shared helper")
        self.assertEqual(set(self.picked(base)), {"claude", "antigravity", "engram-memory", "worktrunk"})
        base = self.git("rev-parse", "HEAD")
        self.write("installer/lib/loomatic_installer/pi_config.py", "import json  # changed\n")
        self.commit("pi only")
        self.assertEqual(self.picked(base), ["pi"])

    def test_paths_with_spaces_and_non_ascii_pick_their_component(self) -> None:
        # `git diff --name-only` split on whitespace lost a config path with a space (47c2ecf).
        spaced = "dotfiles/nvim/.config/nvim/after/ftplugin/with space.lua"
        self.mark("nvim")  # opt-in: picked only where installed
        for path, component in ((spaced, "nvim"), ("tools/mux/lib/mux_lane/données à part.py", "mux")):
            with self.subTest(path=path):
                base = self.git("rev-parse", "HEAD")
                self.write(path, f"{path}\n")
                self.commit(path)
                self.assertEqual(self.picked(base), [component])
        # A rename out of a component re-syncs it (the old path counts).
        base = self.git("rev-parse", "HEAD")
        self.git("mv", spaced, "with-space.lua")
        self.commit("move")
        self.assertEqual(self.picked(base), ["nvim"])

    def test_installer_core_changes_sync_every_installed_component(self) -> None:
        # bootstrap.py is split into bootstrap_journal.py, bootstrap_tui.py and bootstrap_app/;
        # the shared sync, download, manifest, retirement, platform and state-path modules count too.
        for path in ("installer/lib/loomatic_installer/bootstrap_sync.py", "installer/lib/loomatic_installer/retired_paths.py",
                     "installer/lib/loomatic_installer/bootstrap_downloads.py", "installer/lib/loomatic_installer/bootstrap_manifest.py",
                     "installer/lib/loomatic_installer/bootstrap_platforms/base.py", "installer/lib/loomatic_installer/bootstrap_app/selection.py",
                     "installer/lib/loomatic_installer/loomatic_paths.py"):
            self.assertIn(path, INSTALLER_CORE)
        self.mark("vast-llm")
        everything = [*self.app().default_components(), "vast-llm"]
        for module in INSTALLER_CORE:
            with self.subTest(module=module):
                base = self.git("rev-parse", "HEAD")
                self.write(module, f"# {module} changed\n")
                self.commit(module)
                app = self.app()
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    self.assertEqual(app.components_changed_since(base), everything)
                self.assertIn("The installer changed", output.getvalue())
        # Its dependencies: every used one (install_dependency skips those present), none an opt-in elsewhere uses.
        deps = self.deps(base)
        self.assertLessEqual({"claude-code", "pi-coding-agent", "codex-cli", "worktrunk", "git", "uv"}, set(deps))
        self.assertNotIn("kubectl", deps)

    def test_an_entry_point_change_syncs_every_installed_component(self) -> None:
        # installer/sync.py, the entry point that took over from scripts/bootstrap.py (#174), is installer core as the
        # former entry point was.
        self.assertIn("installer/sync.py", INSTALLER_CORE)
        self.mark("vast-llm")
        everything = [*self.app().default_components(), "vast-llm"]
        base = self.git("rev-parse", "HEAD")
        self.write("installer/sync.py", "# changed\n")
        self.commit("entry point")
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(self.app().components_changed_since(base), everything)

    def test_the_custom_kind_registry_covers_the_manifest(self) -> None:
        kinds = {config["kind"] for config in MANIFEST["components"].values()} - {"sync", "dependencies"}
        self.assertEqual(kinds, set(CUSTOM_KINDS))
        for kind, custom in CUSTOM_KINDS.items():
            with self.subTest(kind=kind):
                self.assertTrue((REPO / (custom.installer if "/" in custom.installer else f"installer/lib/loomatic_installer/{custom.installer}")).is_file())
                self.assertIn(custom.style, ("codex", "pi", "managed", "kit"))
                self.assertEqual(custom.module is None, custom.style in ("codex", "pi"))
                if custom.module is not None:
                    self.assertEqual(Path(custom.module.__file__).name, Path(custom.installer).name)
                    self.assertTrue(custom.label)
                for source in custom.sources:
                    self.assertTrue((REPO / source).exists(), source)
        # The real harness installers reach the shared harness_config module through their imports.
        app = BootstrapApp(repo_root=REPO, home=self.root / "home", manifest=MANIFEST, dry_run=True)
        for kind in ("sync_claude", "sync_antigravity", "sync_engram", "sync_worktrunk", "sync_orchestration"):
            with self.subTest(kind=kind):
                self.assertIn("installer/lib/loomatic_installer/harness_config.py", app.installer_paths(CUSTOM_KINDS[kind].installer))

    def test_an_installer_path_outside_the_repository_is_refused(self) -> None:
        app = BootstrapApp(repo_root=REPO, home=self.root / "home", manifest=MANIFEST, dry_run=True)
        for module in ("/etc/passwd", "../outside/planner.py", "tools/../../outside.py"):
            with self.subTest(module=module), self.assertRaises(ValueError):
                app.installer_paths(module)
        self.assertIn("tools/gpu/install/vast_llm.py", app.installer_paths("tools/gpu/install/vast_llm.py"))

    def test_opt_in_components_only_where_installed(self) -> None:
        base = self.git("rev-parse", "HEAD")
        self.write("tools/gpu/providers/vast/vast-llm", "#!/bin/sh\n")
        self.write("tools/gpu/install/colab_llm.py", "# changed\n")
        self.write("dotfiles/antigravity/.gemini/x", "x\n")
        self.write("dotfiles/posting/.config/posting/config.yaml", "theme: dark\n")
        self.commit("opt-in sources")
        names = ("vast-llm", "colab-llm", "posting", "lazydocker")
        picked = self.picked(base)
        for name in names:
            self.assertNotIn(name, picked)
        # Antigravity is a default harness like pi, claude and codex: picked with no installed marker.
        self.assertEqual(picked, ["antigravity"])
        # Files the tools (or another installer) write themselves opt no home in: a tool may write a default
        # config on first launch.
        home = self.root / "home"
        for path in (".config/posting/config.yaml",
                     ".local/share/vast-llm/x", ".local/share/colab-llm/x"):
            (home / path).parent.mkdir(parents=True, exist_ok=True)
            (home / path).write_text("x\n")
        picked = self.picked(base)
        for name in names:
            self.assertNotIn(name, picked)
        # Only the state file a bootstrap install writes does.
        for name in names:
            self.mark(name)
        picked = self.picked(base)
        for name in names[:-1]:  # lazydocker's sources did not change
            self.assertIn(name, picked)
        self.assertNotIn("lazydocker", picked)
        self.assertNotIn("kubernetes-azure", picked)

    def app(self) -> BootstrapApp:
        return BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=True)

    def deps(self, ref: str) -> list[str]:
        with contextlib.redirect_stdout(io.StringIO()):
            return self.app().dependencies_changed_since(ref)

    def test_manifest_tables_pick_components_and_dependencies(self) -> None:
        text = (REPO / "installer/manifest.toml").read_text()
        self.write("installer/manifest.toml", text)
        base = self.commit("manifest")
        self.assertEqual((self.picked(base), self.deps(base)), ([], []))
        # A harness pin bump: its dependency, not a component; a pin on an
        # opt-in component's dependency counts only where that component is installed.
        claude = MANIFEST["dependencies"]["claude-code"]["pinned_version"]
        kubectl = MANIFEST["dependencies"]["kubectl"]["pinned_version"]
        text = text.replace(f'pinned_version = "{claude}"', 'pinned_version = "9.9.9"', 1)
        text = text.replace(f'pinned_version = "{kubectl}"', 'pinned_version = "9.9.8"', 1)
        self.write("installer/manifest.toml", text)
        self.commit("pins")
        self.assertEqual(self.picked(base), [])
        self.assertEqual(self.deps(base), ["claude-code"])
        marker = self.root / "home" / MANIFEST["components"]["kubernetes-azure"]["installed_marker"][2:]
        marker.parent.mkdir(parents=True)
        marker.write_text("x\n")
        self.assertEqual(self.picked(base), [])
        self.assertEqual(sorted(self.deps(base)), ["claude-code", "kubectl"])
        # A component table change re-syncs that component.
        text = text.replace('label = "Kubernetes on Azure (AKS)"', 'label = "AKS"', 1)
        self.write("installer/manifest.toml", text)
        self.commit("component table")
        self.assertEqual(self.picked(base), ["kubernetes-azure"])

    def test_local_pi_lockfile_or_cutoff_changes_pick_the_pi_component(self) -> None:
        # The pi component's install step runs npm ci for local lockfiles: a new lockfile or cutoff re-runs it.
        text = (REPO / "installer/manifest.toml").read_text()
        self.write("installer/manifest.toml", text)
        self.write("pi-packages/pi-render/package-lock.json", "{}\n")
        base = self.commit("manifest and lockfile")
        self.assertEqual(self.picked(base), [])
        self.write("pi-packages/pi-render/package-lock.json", '{"lockfileVersion": 3}\n')
        lockfile = self.commit("lockfile")
        self.assertEqual(self.picked(base), ["pi"])
        cutoff = MANIFEST["components"]["pi"]["npm_before"]
        self.write("installer/manifest.toml", text.replace(f'npm_before = "{cutoff}"', 'npm_before = "2030-01-01T00:00:00Z"', 1))
        self.commit("cutoff")
        self.assertEqual(self.picked(lockfile), ["pi"])

    def test_the_install_record_is_the_installed_ref(self) -> None:
        with self.assertRaisesRegex(Exception, "no install record"):
            self.picked("installed")
        base = self.git("rev-parse", "HEAD")
        app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.write_install_record(components=["zsh"], dependencies=["git"], advance=True)
        record = json.loads((self.root / "home/.local/state/loomatic/installed.json").read_text())
        self.assertEqual((record["commit"], record["components"], record["dependencies"]), (base, ["zsh"], ["git"]))
        self.write("tools/mux/bin/herdr-service", "#!/bin/sh\n")
        moved = self.commit("herdr helper")
        self.assertEqual(self.picked("installed"), ["herdr"])
        # A partial or files-only install keeps the commit, adding what it installed.
        with contextlib.redirect_stdout(io.StringIO()):
            app.write_install_record(components=["herdr"], dependencies=[], advance=False)
        record = json.loads((self.root / "home/.local/state/loomatic/installed.json").read_text())
        self.assertEqual((record["commit"], record["components"]), (base, ["herdr", "zsh"]))
        # A later run records the HEAD it resolved.
        app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.write_install_record(components=[], dependencies=[], advance=True)
        self.assertEqual(json.loads((self.root / "home/.local/state/loomatic/installed.json").read_text())["commit"], moved)
        self.assertEqual(self.picked("installed"), [])
        # A dry run writes nothing.
        with contextlib.redirect_stdout(io.StringIO()):
            self.app().write_install_record(components=["git"], dependencies=[], advance=True)
        self.assertNotIn("git", json.loads((self.root / "home/.local/state/loomatic/installed.json").read_text())["components"])

    def test_the_record_stores_the_head_the_run_diffed_against(self) -> None:
        # A checkout that moves during the run must not record changes this run did not sync.
        record = self.root / "home/.local/state/loomatic/installed.json"
        base = self.git("rev-parse", "HEAD")
        app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.write_install_record(components=["zsh"], dependencies=[], advance=True)
        self.write("tools/mux/bin/herdr-service", "#!/bin/sh\n")
        diffed = self.commit("herdr helper")
        app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(app.components_changed_since("installed"), ["herdr"])
            self.write("dotfiles/git/.gitconfig", "[x]\n")
            moved = self.commit("lands while the run syncs")
            self.assertEqual(app.components_changed_since(base), ["herdr"])  # the run keeps its pinned HEAD
            app.write_install_record(components=["herdr"], dependencies=[], advance=True)
        self.assertEqual(json.loads(record.read_text())["commit"], diffed)
        self.assertEqual(self.picked("installed"), ["git"])  # the next run picks up what this one missed
        # A run without --changed-since records the HEAD it started at.
        self.write("dotfiles/git/.gitconfig", "[y]\n")
        self.commit("again")
        with contextlib.redirect_stdout(io.StringIO()):
            app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=False)
            started = app.pinned_head()
            self.write("dotfiles/git/.gitconfig", "[z]\n")
            self.assertNotEqual(self.commit("during a full install"), started)
            app.write_install_record(components=["git"], dependencies=[], advance=True)
        self.assertEqual(json.loads(record.read_text())["commit"], started)
        self.assertNotEqual(started, moved)

    def test_newly_required_existing_dependencies_are_installed(self) -> None:
        # An existing dependency joining an alias or a component table's list reaches every machine,
        # while the unchanged dependencies of a component picked by its files stay as they are.
        text = (REPO / "installer/manifest.toml").read_text()
        self.write("installer/manifest.toml", text)
        base = self.commit("manifest")
        for name in ("kubectl", "helm"):
            self.assertNotIn(name, self.app().used_dependencies())
        alias = 'agent-shell = ["uv",'
        self.assertIn(alias, text)
        self.write("installer/manifest.toml", text.replace(alias, 'agent-shell = ["kubectl", "uv",', 1))
        self.write("dotfiles/claude/.claude/x", "x\n")
        self.commit("kubectl joins the toolbelt")
        self.assertEqual(self.deps(base), ["kubectl"])
        self.assertIn("claude", self.picked(base))
        base = self.commit("next")
        table = "[components.git]\n"
        self.assertIn(table, text)
        self.write("installer/manifest.toml", text.replace(table, table + 'dependencies = ["helm"]\n', 1))
        self.commit("git names helm")
        self.assertEqual(self.deps(base), ["helm"])
        self.assertEqual(self.picked(base), ["git"])

    def test_promoting_opt_in_component_to_default_picks_its_dependencies(self) -> None:
        # Promoting an existing opt-in component into [defaults.components] must install its dependencies
        # under --changed-since on homes that never opted in, while homes that already had it skip them.
        promoted = (REPO / "installer/manifest.toml").read_text()
        before = promoted.replace('"claude", "antigravity",', '"claude",')
        self.assertNotEqual(before, promoted)
        self.write("installer/manifest.toml", before)
        base = self.commit("before antigravity default")
        self.write("installer/manifest.toml", promoted)
        self.commit("promote antigravity to default")
        self.assertIn("antigravity-cli", self.deps(base))
        record = self.root / "home/.local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "commit": base, "components": ["antigravity"], "dependencies": []}))
        self.assertNotIn("antigravity-cli", self.deps("installed"))

    def test_recorded_opt_in_components_count_as_installed(self) -> None:
        base = self.git("rev-parse", "HEAD")
        self.write("tools/gpu/providers/vast/vast-llm", "#!/bin/sh\n")
        self.commit("opt-in source")
        self.assertNotIn("vast-llm", self.picked(base))
        record = self.root / "home/.local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "commit": base, "components": ["vast-llm"], "dependencies": []}))
        self.assertIn("vast-llm", self.picked("installed"))

    def test_changed_since_installs_only_the_changed_dependencies(self) -> None:
        app = self.app()
        installed: list[str] = []
        app.doctor = lambda **kwargs: {"issues": []}
        app.install_dependency = installed.append
        app.sync_component = lambda name: None
        app.install_pi_extensions = lambda: None
        app.print_next_steps = lambda selected: None
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["claude", "herdr"], dependencies=["claude-code"], skip_dependency_install=False,
                              deps_only=False, only_dependencies=["claude-code"])
        # The picked components' own (unchanged) harnesses and toolbelt are not reinstalled.
        self.assertEqual(installed, ["claude-code"])
        installed.clear()
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["claude"], dependencies=[], skip_dependency_install=False, deps_only=False)
        self.assertIn("claude-code", installed)
        self.assertIn("worktrunk", installed)

    def test_nothing_brings_tmux_any_more(self) -> None:
        # The managed tmux profile and Ghostty are gone, and the GPU kits, tmux's last users, run their Pi jobs with
        # mux-job (pi-gpu/gpu-job.ts): no component, default, alias or kit names tmux.
        retired = {"tmux", "ghostty", "ghostty-font"}
        self.assertFalse(retired & set(MANIFEST["components"]))
        self.assertFalse(retired & set(MANIFEST["dependencies"]))
        for section in ("components", "dependencies"):
            for platform, names in MANIFEST["defaults"][section].items():
                with self.subTest(section=section, platform=platform):
                    self.assertFalse(retired & set(names))
        for alias, names in MANIFEST["aliases"]["dependencies"].items():
            with self.subTest(alias=alias):
                self.assertFalse(retired & set(names))
        app = self.app()
        self.mark("vast-llm")
        self.assertNotIn("tmux", self.app().used_dependencies())
        for kit in ("colab-llm", "vast-llm", "azure-llm"):
            with self.subTest(kit=kit):
                self.assertNotIn("tmux", app.component_dependencies([kit]))
                self.assertNotIn("dependencies", MANIFEST["components"][kit])

    def test_the_record_drops_names_the_manifest_no_longer_has(self) -> None:
        record = self.root / "home/.local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        base = self.git("rev-parse", "HEAD")
        record.write_text(json.dumps({"format": 1, "commit": base, "components": ["ghostty", "tmux", "vast-llm", "zsh"],
                                      "dependencies": ["btop", "ghostty-font", "tmux"]}))
        app = BootstrapApp(repo_root=self.repo, home=self.root / "home", manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.write_install_record(components=["herdr"], dependencies=["git"], advance=False)
        written = json.loads(record.read_text())
        # A partial install keeps every still-known opt-in (vast-llm) and dependency (btop); tmux is gone too.
        self.assertEqual((written["commit"], written["components"], written["dependencies"]),
                         (base, ["herdr", "vast-llm", "zsh"], ["btop", "git"]))

    def test_an_unknown_ref_fails_clearly(self) -> None:
        with self.assertRaisesRegex(Exception, "--changed-since nope"):
            self.picked("nope")

    def run_cli_install_stubbed(self, *extra_args: str) -> tuple[int, list[str], str]:
        home = self.root / "home"
        synced: list[str] = []
        clean_env = {
            key: value for key, value in os.environ.items()
            if not key.startswith(("LOOMATIC_", "XDG_")) and key not in ("CODEX_HOME", "PI_CODING_AGENT_DIR")
        }
        clean_env["HOME"] = str(home)
        output = io.StringIO()
        with (
            mock.patch.dict(os.environ, clean_env, clear=True),
            mock.patch.object(bootstrap, "__file__", str(self.repo / "installer/lib/loomatic_installer/bootstrap.py")),
            mock.patch.object(BootstrapApp, "doctor", return_value={"issues": []}),
            mock.patch.object(BootstrapApp, "install_dependency", return_value=None),
            mock.patch.object(BootstrapApp, "sync_component", autospec=True,
                              side_effect=lambda _self, name: synced.append(name)),
            mock.patch.object(BootstrapApp, "install_pi_extensions", return_value=None),
            mock.patch.object(BootstrapApp, "report_skipped_local_pi_dependencies", return_value=None),
            mock.patch.object(BootstrapApp, "install_antigen", return_value=None),
            mock.patch.object(BootstrapApp, "clear_zsh_runtime_artifacts", return_value=None),
            mock.patch.object(BootstrapApp, "ensure_local_templates", return_value=None),
            mock.patch.object(BootstrapApp, "print_next_steps", return_value=None),
            mock.patch.object(BootstrapApp, "record_hook_python", return_value=None),
            mock.patch.object(BootstrapApp, "apply_overlay", return_value=None),
            mock.patch.object(bootstrap_install, "render_codex_config", return_value=None),
            contextlib.redirect_stdout(output),
        ):
            code = bootstrap.main(["install", "--yes", "--home", str(home), *extra_args])
        return code, synced, output.getvalue()

    def test_full_install_does_not_lose_installed_opt_in_updates(self) -> None:
        # Regression (fable-b #6, carbon-b F8): a plain `install --yes` on a home with an installed
        # non-former_default opt-in component (vast-llm) must either sync that component too or keep
        # installed.json["commit"] at base so later `--changed-since installed` runs still see its update.
        self.assertFalse(MANIFEST["components"]["vast-llm"].get("former_default"))
        self.write("installer/manifest.toml", (REPO / "installer/manifest.toml").read_text())
        self.write("skills/selection.toml", (REPO / "skills/selection.toml").read_text())
        # The selection's external sources (#174: forge-task in tools/forge/lib) must exist where it maps them.
        for source in sorted({s for mapping in skill_selection.load(REPO).sources.values() for s in mapping.values()}):
            self.write(source, (REPO / source).read_text(encoding="utf-8"))
        base = self.commit("manifest")
        home = self.root / "home"
        record_path = home / ".local/state/loomatic/installed.json"
        record_path.parent.mkdir(parents=True, exist_ok=True)
        defaults = self.app().default_components()
        record_path.write_text(json.dumps({
            "format": 1, "commit": base, "components": [*defaults, "vast-llm"], "dependencies": [],
        }))
        self.mark("vast-llm")
        self.write("tools/gpu/providers/vast/vast-llm", "#!/bin/sh\necho updated\n")
        head = self.commit("update vast-llm")
        self.assertIn("vast-llm", self.picked("installed"))

        code, synced, output = self.run_cli_install_stubbed()
        self.assertEqual(code, 0, output)
        record = json.loads(record_path.read_text())
        still_pending = record["commit"] == base and "vast-llm" in self.picked("installed")
        self.assertTrue(
            "vast-llm" in synced or still_pending,
            f"full install --yes skipped vast-llm ({synced!r}) yet advanced installed.json commit "
            f"from {base[:12]} to {record['commit'][:12]} (head {head[:12]}), losing its update to --changed-since installed",
        )

    def test_an_empty_changed_since_is_still_the_configuration_only_sync(self) -> None:
        # Fail closed (#171, 8.1): an empty REF is the retired alias too, never an install with package effects.
        # Regression (fable-b #6): `--changed-since <REF>` where REF is newer than the recorded commit must not
        # advance installed.json["commit"] over unsynced commits. Since 8.1 (#171) the flag is a one-release alias of
        # the configuration-only sync: REF is ignored, every component of the selection is synced (herdr's change
        # included, no longer only REF..HEAD) and the record keeps its commit.
        self.write("installer/manifest.toml", (REPO / "installer/manifest.toml").read_text())
        self.write("skills/selection.toml", (REPO / "skills/selection.toml").read_text())
        # The selection's external sources (#174: forge-task in tools/forge/lib) must exist where it maps them.
        for source in sorted({s for mapping in skill_selection.load(REPO).sources.values() for s in mapping.values()}):
            self.write(source, (REPO / source).read_text(encoding="utf-8"))
        c1 = self.commit("base manifest")
        home = self.root / "home"
        record_path = home / ".local/state/loomatic/installed.json"
        record_path.parent.mkdir(parents=True, exist_ok=True)
        record_path.write_text(json.dumps({
            "format": 1, "commit": c1, "components": self.app().default_components(), "dependencies": [],
        }))
        self.write("tools/mux/bin/herdr-service", "#!/bin/sh\necho missed\n")
        self.commit("change herdr")
        self.write("dotfiles/git/.gitconfig", "[user]\n\tname = t\n")
        self.commit("change git")

        code, _, output = self.run_cli_install_stubbed("--changed-since", "")
        self.assertEqual(code, 0, output)
        self.assertIn("--changed-since is retired: this run is the configuration-only sync", output)

    def test_changed_since_newer_ref_does_not_advance_install_record(self) -> None:
        # Regression (fable-b #6): `--changed-since <REF>` where REF is newer than the recorded commit must not
        # advance installed.json["commit"] over unsynced commits. Since 8.1 (#171) the flag is a one-release alias of
        # the configuration-only sync: REF is ignored, every component of the selection is synced (herdr's change
        # included, no longer only REF..HEAD) and the record keeps its commit.
        self.write("installer/manifest.toml", (REPO / "installer/manifest.toml").read_text())
        self.write("skills/selection.toml", (REPO / "skills/selection.toml").read_text())
        # The selection's external sources (#174: forge-task in tools/forge/lib) must exist where it maps them.
        for source in sorted({s for mapping in skill_selection.load(REPO).sources.values() for s in mapping.values()}):
            self.write(source, (REPO / source).read_text(encoding="utf-8"))
        c1 = self.commit("base manifest")
        home = self.root / "home"
        record_path = home / ".local/state/loomatic/installed.json"
        record_path.parent.mkdir(parents=True, exist_ok=True)
        record_path.write_text(json.dumps({
            "format": 1, "commit": c1, "components": self.app().default_components(), "dependencies": [],
        }))
        self.write("tools/mux/bin/herdr-service", "#!/bin/sh\necho missed\n")
        c2 = self.commit("change herdr")
        self.write("dotfiles/git/.gitconfig", "[user]\n\tname = t\n")
        c3 = self.commit("change git")

        code, synced, output = self.run_cli_install_stubbed("--changed-since", c2)
        self.assertEqual(code, 0, output)
        self.assertIn(f"--changed-since is retired: this run is the configuration-only sync of the recorded selection "
                      f"(install --yes --skip-dependency-install; REF {c2} is ignored)", output)
        self.assertIn("git", synced)
        self.assertIn("herdr", synced)
        record = json.loads(record_path.read_text())
        self.assertEqual(
            record["commit"],
            c1,
            f"--changed-since {c2[:12]} (newer than recorded {c1[:12]}) advanced commit to {record['commit'][:12]} "
            f"(HEAD {c3[:12]})",
        )
        self.assertIn("herdr", self.picked("installed"))

if __name__ == "__main__":
    unittest.main()
