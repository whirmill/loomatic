#!/usr/bin/env python3
"""docs/cleanup.md's commands, run as written (each `sh` block of the page, found by a marker it holds) by `sh` in a
temporary home: the removals of what the retired installer code would have retired (stage 8c, #171) take only what
they name, keep what is not theirs and never break a settings file."""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
DOC = ROOT / "docs/cleanup.md"


def blocks() -> list[str]:
    return re.findall(r"^```sh\n(.*?)^```$", DOC.read_text(encoding="utf-8"), re.M | re.S)


def block(marker: str) -> str:
    """The one `sh` block of the page that holds `marker`."""
    found = [text for text in blocks() if marker in text]
    if len(found) != 1:
        raise AssertionError(f"{len(found)} sh blocks of docs/cleanup.md hold {marker!r}")
    return found[0]


JQI = block("jqi() {")


class CleanupDocTests(unittest.TestCase):
    def setUp(self) -> None:
        jq = shutil.which("jq")
        self.assertIsNotNone(jq, "docs/cleanup.md's settings commands need jq on PATH")
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        base = Path(self.tmp.name).resolve()
        self.home, self.scratch, self.cwd = base / "home", base / "tmp", base / "cwd"
        for directory in (self.home, self.scratch, self.cwd):
            directory.mkdir()
        self.env = {"HOME": str(self.home), "TMPDIR": str(self.scratch), "LC_ALL": "C",
                    "PATH": system_path(Path(jq).parent)}

    def run_sh(self, script: str) -> subprocess.CompletedProcess[str]:
        """`script` after the page's jqi helper, by sh in the temporary home's environment."""
        return subprocess.run(["sh", "-c", f"{JQI}\n{script}"], cwd=self.cwd, env=self.env, capture_output=True,
                              text=True, check=False)

    def test_the_former_forge_scripts_go_and_the_skill_stays(self) -> None:
        # #307: the forge-pr-workflow skill's former Python command (scripts/forge_task.py, scripts/forge/ and its
        # bytecode) goes from every harness's copy; its SKILL.md, a file someone added and other skills stay.
        script = block('"$skills/forge-pr-workflow/scripts/forge_task.py"')
        kept = []
        for skills in (".claude/skills", ".codex/skills", ".pi/agent/skills", ".gemini/config/skills"):
            skill = self.home / skills / "forge-pr-workflow"
            for relative in ("scripts/forge_task.py", "scripts/forge/__init__.py", "scripts/forge/core.py",
                             "scripts/__pycache__/forge_task.cpython-314.pyc", "SKILL.md"):
                (skill / relative).parent.mkdir(parents=True, exist_ok=True)
                (skill / relative).write_text("x\n", encoding="utf-8")
            kept += [skill / "SKILL.md", self.home / skills / "implementation/SKILL.md"]
            kept[-1].parent.mkdir(parents=True)
            kept[-1].write_text("x\n", encoding="utf-8")
        mine = self.home / ".claude/skills/forge-pr-workflow/scripts/mine.sh"
        mine.write_text("x\n", encoding="utf-8")
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        for skills in (".codex/skills", ".pi/agent/skills", ".gemini/config/skills"):
            self.assertFalse((self.home / skills / "forge-pr-workflow/scripts").exists(), skills)
        self.assertEqual(sorted(path.name for path in mine.parent.iterdir()), ["mine.sh"])
        self.assertTrue(all(path.is_file() for path in kept))

    def test_the_gpu_kits_python_caches_go_and_edited_helpers_are_listed_once_gpu_provider_is_installed(self) -> None:
        # #309: a kit's former bytecode cache goes, and each Python helper the sync kept (edited by hand) is named,
        # only where gpu-provider is installed; the helpers themselves, the remote scripts and other files stay.
        script = block('"$HOME/.local/share/$kit/lib"')
        lib = self.home / ".local/share/vast-llm/lib"
        cache = lib / "__pycache__/vast_profiles.cpython-314.pyc"
        kept = (lib / "vast_profiles.py", lib / "flow.sh", self.home / ".local/share/vast-llm/remote/guard.py")
        for path in (cache, *kept):
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("x\n", encoding="utf-8")
        # Without gpu-provider (a sync that could not build it): the kit still runs its Python, nothing goes.
        result = self.run_sh(script)
        self.assertEqual((result.returncode, result.stdout), (0, ""), result.stderr)
        self.assertTrue(cache.is_file())
        provider = self.home / ".local/bin/gpu-provider"
        provider.parent.mkdir(parents=True)
        provider.write_text("go\n", encoding="utf-8")
        provider.chmod(0o755)
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, f"edited by hand, kept: {lib / 'vast_profiles.py'}\n")
        self.assertFalse(cache.parent.exists())
        self.assertTrue(all(path.is_file() for path in kept))

    def test_the_former_engram_python_cli_goes_once_the_go_hook_is_installed(self) -> None:
        # #306: the Python CLI an earlier sync copied into ~/.local/share/agent-memory (its modules, hook and bytecode)
        # goes, and the directory once empty, only where the Go hook is installed; a file someone added there, the
        # Go commands and the memory stores stay.
        script = block('"$HOME/.local/share/agent-memory"')
        share = self.home / ".local/share/agent-memory"
        former = ("engram_memory.py", "agent-memory-hook", "engram_app/__init__.py", "engram_app/store.py",
                  "engram_app/__pycache__/store.cpython-314.pyc", "__pycache__/engram_memory.cpython-314.pyc")

        def lay_out() -> None:
            for relative in former:
                (share / relative).parent.mkdir(parents=True, exist_ok=True)
                (share / relative).write_text("x\n", encoding="utf-8")

        store = self.home / ".local/share/pi-engram-memory/projects/p/data/engram.db"
        store.parent.mkdir(parents=True)
        store.write_text("db\n", encoding="utf-8")
        lay_out()
        # Without the Go hook (a sync that could not build it): nothing goes, the former launchers still need it.
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(all((share / relative).is_file() for relative in former))
        hook = self.home / ".local/bin/agent-memory-hook"
        hook.parent.mkdir(parents=True)
        hook.write_text("go\n", encoding="utf-8")
        hook.chmod(0o755)
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(share.exists())
        lay_out()
        (share / "mine.txt").write_text("x\n", encoding="utf-8")
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(sorted(path.name for path in share.iterdir()), ["mine.txt"])
        self.assertTrue(hook.is_file() and store.is_file())

    def test_the_former_mux_python_goes_once_loomux_is_installed_and_lane_links_to_it(self) -> None:
        # #310: mux's Python library goes, and its directories once empty, only where the loomux binary is installed
        # and `lane` is its link (no launcher or hook still runs the Python); a file someone added there stays.
        script = block('lib="$HOME/.local/lib/mux"')
        lib = self.home / ".local/lib/mux"
        former = ("mux_shared.py", "lane_authority.py", "lane_session.py", "mux_notify.py", "mux_lane/__init__.py",
                  "mux_lane/engine.py", "mux_lane/__pycache__/engine.cpython-314.pyc", "__pycache__/mux_shared.cpython-314.pyc")

        def lay_out() -> None:
            for relative in former:
                (lib / relative).parent.mkdir(parents=True, exist_ok=True)
                (lib / relative).write_text("x\n", encoding="utf-8")

        lay_out()
        bin_dir = self.home / ".local/bin"
        bin_dir.mkdir(parents=True)
        (bin_dir / "lane").write_text("#!/usr/bin/env python3\n# the former lane\n", encoding="utf-8")
        (bin_dir / "lane").chmod(0o755)
        loomux = bin_dir / "loomux"
        loomux.write_text("binary\n", encoding="utf-8")
        loomux.chmod(0o755)
        # loomux built but `lane` still the former launcher (a sync that never linked it): nothing goes.
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(all((lib / relative).is_file() for relative in former))
        (bin_dir / "lane").unlink()
        (bin_dir / "lane").symlink_to("loomux")
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(lib.exists())
        lay_out()
        (lib / "mux_lane/mine.txt").write_text("x\n", encoding="utf-8")
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([path.relative_to(lib).as_posix() for path in lib.rglob("*")], ["mux_lane", "mux_lane/mine.txt"])
        self.assertTrue(loomux.is_file())
        # Without the binary (a Go-less sync): nothing goes.
        lay_out()
        loomux.unlink()
        result = self.run_sh(script)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(all((lib / relative).is_file() for relative in former))

    def write_json(self, relative: str, value: object) -> Path:
        path = self.home / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")
        path.chmod(0o600)
        return path

    @staticmethod
    def read_json(path: Path) -> object:
        return json.loads(path.read_text(encoding="utf-8"))

    # The helper.

    def test_jqi_rewrites_in_place_keeping_the_mode(self) -> None:
        path = self.write_json("settings.json", {"a": 1, "b": 2})
        result = self.run_sh(f"jqi 'del(.a)' '{path}'")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.read_json(path), {"b": 2})
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(list(self.scratch.iterdir()), [])

    def test_jqi_reports_a_failed_jq_and_leaves_the_file(self) -> None:
        path = self.write_json("settings.json", {"a": 1})
        before = path.read_text(encoding="utf-8")
        result = self.run_sh(f"jqi '.a |= error(\"no\")' '{path}'; echo \"status=$?\"")
        self.assertNotIn("status=0", result.stdout)
        self.assertRegex(result.stdout, r"status=[1-9]")
        self.assertEqual(path.read_text(encoding="utf-8"), before)
        self.assertEqual(list(self.scratch.iterdir()), [])

    # Claude Code, Antigravity: the single-value removals.

    def test_the_effort_pin_goes_only_at_high(self) -> None:
        command = block("CLAUDE_CODE_EFFORT_LEVEL")
        for env, kept in (({"CLAUDE_CODE_EFFORT_LEVEL": "high", "X": "1"}, {"X": "1"}),
                          ({"CLAUDE_CODE_EFFORT_LEVEL": "max"}, {"CLAUDE_CODE_EFFORT_LEVEL": "max"})):
            with self.subTest(env=env):
                path = self.write_json(".claude/settings.json", {"env": env, "model": "m"})
                result = self.run_sh(command)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.read_json(path), {"env": kept, "model": "m"})
        path = self.write_json(".claude/settings.json", {"model": "m"})
        self.assertEqual(self.run_sh(command).returncode, 0)
        self.assertEqual(self.read_json(path), {"model": "m"})

    def test_antigravity_telemetry_goes_only_at_false(self) -> None:
        command = block("enableTelemetry")
        for settings, kept in (({"enableTelemetry": False, "x": 1}, {"x": 1}),
                               ({"enableTelemetry": True}, {"enableTelemetry": True}), ({"x": 1}, {"x": 1})):
            with self.subTest(settings=settings):
                path = self.write_json(".gemini/antigravity-cli/settings.json", settings)
                result = self.run_sh(command)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.read_json(path), kept)

    def test_antigravity_former_groups_go_and_the_rest_stays(self) -> None:
        path = self.write_json(".gemini/config/hooks.json", {"dotfiles-yolo": {"a": 1}, "loomatic-lane-authority": {},
                                                             "loomatic-engram": {"b": 2}, "mine": {"c": 3}})
        result = self.run_sh(block('"dotfiles-yolo"'))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.read_json(path), {"loomatic-engram": {"b": 2}, "mine": {"c": 3}})

    # The pinned release directories and their ~/.local/bin links.

    def test_release_links_go_only_while_they_point_into_their_release(self) -> None:
        share, bin_dir = self.home / ".local/share", self.home / ".local/bin"
        bin_dir.mkdir(parents=True)
        for release in ("delta/0.23.0", "glow/3.1.0", "yazi/26.9.1", "lnav/0.14.1"):
            (share / release).mkdir(parents=True)
            (share / release / release.split("/")[0]).write_text("binary\n", encoding="utf-8")
        links = {"delta": f"{share}/delta/0.23.0/delta",            # absolute, as the archive installer wrote it
                 "glow": "../share/glow/3.1.0/glow",                  # relative, by hand
                 "yazi": "/opt/homebrew/bin/yazi",                    # a package manager's
                 "lnav": "../share/lnav/9.9/lnav",                    # another release
                 "jless": "jless-mine"}                               # yours
        for name, target in links.items():
            (bin_dir / name).symlink_to(target)
        self.run_sh(block("for release in"))
        self.assertEqual(sorted(path.name for path in bin_dir.iterdir()), ["jless", "lnav", "yazi"])
        self.assertEqual(sorted(path.name for path in share.iterdir()), ["delta", "glow", "lnav", "yazi"])
        self.assertEqual([path for path in share.glob("*/*")], [])

    def test_the_tfswitch_link_goes_only_while_it_points_into_its_mise_install(self) -> None:
        # The retired tfswitch component (#255): its marker and its mise install go (mise stubbed: the command it runs is
        # recorded), and its ~/.local/bin link only while it points into that install.
        command = 'mise() { echo "mise $*" >> "$HOME/mise-calls"; }\n' + block("terraform-switcher")
        installs = self.home / ".local/share/mise/installs"
        bin_dir, marker = self.home / ".local/bin", self.home / ".local/state/loomatic/tfswitch.installed"
        for target, kept in ((f"{installs}/github-warrensbox-terraform-switcher/1.21.0/tfswitch", False),
                             ("/opt/homebrew/bin/tfswitch", True), ("tfswitch-mine", True)):
            with self.subTest(target=target):
                bin_dir.mkdir(parents=True, exist_ok=True)
                marker.parent.mkdir(parents=True, exist_ok=True)
                marker.write_text("", encoding="utf-8")
                (bin_dir / "tfswitch").unlink(missing_ok=True)
                (bin_dir / "tfswitch").symlink_to(target)
                (self.home / "mise-calls").unlink(missing_ok=True)
                result = self.run_sh(command)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((bin_dir / "tfswitch").is_symlink(), kept)
                self.assertFalse(marker.exists())
                self.assertEqual((self.home / "mise-calls").read_text(encoding="utf-8"),
                                 "mise uninstall github:warrensbox/terraform-switcher@1.21.0\n")

    # The Codex skill catalog.

    def test_the_skill_catalog_goes_with_what_its_receipt_lists_only(self) -> None:
        catalog = self.home / ".codex/skill-catalog"
        for name in ("a", "b", "keep"):
            (catalog / name).mkdir(parents=True)
        outside = self.home / ".codex/x"
        outside.mkdir()
        self.write_json(".codex/skill-catalog/.dotfiles-managed.json", {"managed_skill_dirs": [
            "a", "b", "../x", "", ".", ".."]})
        result = self.run_sh(block("managed_skill_dirs"))
        self.assertIn("Directory not empty", result.stderr)  # rmdir: what the receipt does not list stays
        self.assertEqual(sorted(path.name for path in catalog.iterdir()), ["keep"])
        self.assertTrue(outside.is_dir())

    def test_a_receipt_that_names_itself_goes_last_with_the_catalog(self) -> None:
        catalog = self.home / ".codex/skill-catalog"
        (catalog / "a").mkdir(parents=True)
        self.write_json(".codex/skill-catalog/.dotfiles-managed.json",
                        {"managed_skill_dirs": [".dotfiles-managed.json", "a"]})
        result = self.run_sh(block("managed_skill_dirs"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(os.path.lexists(catalog), "the catalog stays")

    # Pi's former package directories.

    def test_pi_former_package_directories_go_and_the_shell_stays_where_it_was(self) -> None:
        packages = self.home / ".pi/agent/packages"
        for name in ("loomatic-core", "pi-gpu-common", "pi-loomatic-core", "pi-gpu"):
            (packages / name).mkdir(parents=True)
        result = self.run_sh(block("pi-gpu-common") + '\npwd')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(sorted(path.name for path in packages.iterdir()), ["pi-gpu", "pi-loomatic-core"])
        self.assertEqual(result.stdout.splitlines()[-1], str(self.cwd), "the command left the caller's directory")

    # The hooks' former interpreter link.

    def former_interpreter(self, make) -> tuple[Path, subprocess.CompletedProcess[str]]:
        current = self.home / ".local/lib/loomatic/python3"
        current.parent.mkdir(parents=True)
        current.symlink_to("/usr/bin/python3")
        former = self.home / ".local/lib/dotfiles/python3"
        former.parent.mkdir(parents=True)
        make(former)
        return former, self.run_sh(block('rmdir -- "$HOME/.local/lib/dotfiles"'))

    def test_the_former_interpreter_link_goes_while_it_points_where_the_current_one_does(self) -> None:
        former, result = self.former_interpreter(lambda path: path.symlink_to("/usr/bin/python3"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(os.path.lexists(former.parent))

    def test_anything_else_at_the_former_interpreter_path_stays(self) -> None:
        makes = {"a link elsewhere": lambda path: path.symlink_to("/opt/python3/bin/python3"),
                 "a dangling link elsewhere": lambda path: path.symlink_to("../loomatic/python3.old"),
                 "a file": lambda path: path.write_text("mine\n", encoding="utf-8")}
        for name, make in makes.items():
            with self.subTest(name):
                self.tmp.cleanup()
                self.setUp()
                former, _ = self.former_interpreter(make)
                self.assertTrue(os.path.lexists(former), "removed though it is not the former link")

    # Claude Code and Codex: the retired scripts' hook entries.

    def hook(self, script: str) -> dict:
        return {"type": "command", "command": f"'{self.home}/.local/lib/loomatic/python3' -I '{self.home}/{script}'"}

    def test_retired_hook_entries_go_and_every_other_hook_stays(self) -> None:
        advice, guard = self.hook(".local/lib/mux/foreground_advice.py"), self.hook(".local/lib/mux/lane_authority.py")
        unattended = self.hook(".local/lib/herdr/unattended.py")
        former = {"type": "command", "command": f"'{self.home}/.local/lib/dotfiles/python3' -I '/x/engram_hook.py'"}
        mine = {"type": "command", "command": "my-hook"}
        prompt = {"type": "prompt", "prompt": "Is the task done?"}
        agent = {"type": "agent", "agent": "reviewer"}
        hooks = {"PreToolUse": [{"matcher": "^Bash$", "hooks": [advice]},
                                {"matcher": "^(Bash|Edit)$", "description": "mine", "hooks": [mine, guard, prompt]},
                                {"matcher": "^Edit$", "hooks": []}],
                 "Stop": [{"hooks": [unattended, former]}],
                 "SubagentStop": [{"hooks": [agent]}],
                 "SessionStart": [{"hooks": [mine]}, {"matcher": "x"}]}
        kept = {"PreToolUse": [{"matcher": "^(Bash|Edit)$", "description": "mine", "hooks": [mine, prompt]},
                               {"matcher": "^Edit$", "hooks": []}],
                "SubagentStop": [{"hooks": [agent]}],
                "SessionStart": [{"hooks": [mine]}, {"matcher": "x"}]}
        claude = self.write_json(".claude/settings.json", {"model": "m", "hooks": hooks})
        codex = self.write_json(".codex/hooks.json", {"hooks": hooks})
        result = self.run_sh(block("foreground_advice|lane_authority"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, "")
        self.assertEqual(self.read_json(claude), {"model": "m", "hooks": kept})
        self.assertEqual(self.read_json(codex), {"hooks": kept})

    def test_settings_without_a_hooks_object_stay_as_they_are(self) -> None:
        for settings in ({"model": "m"}, {"hooks": None}, {"hooks": []}, {"hooks": {"Stop": None}}):
            with self.subTest(settings=settings):
                claude = self.write_json(".claude/settings.json", settings)
                codex = self.write_json(".codex/hooks.json", settings)
                result = self.run_sh(block("foreground_advice|lane_authority"))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.read_json(claude), settings)
                self.assertEqual(self.read_json(codex), settings)

    # Pi: the package entries and the dropped models, and a settings.json without the key.

    PI_SETTINGS = ".pi/agent/settings.json"

    def test_pi_former_package_entries_go_and_other_forms_stay(self) -> None:
        mine = {"source": "./packages/pi-colab", "extensions": ["colab/index.ts"]}
        path = self.write_json(self.PI_SETTINGS, {"packages": [
            "./packages/herdr-lane-wait", "./packages/pi-loomatic-core", {"source": "./packages/pi-vast",
                                                                          "extensions": []}, mine, "npm:x"]})
        result = self.run_sh(block(".packages"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.read_json(path), {"packages": ["./packages/pi-loomatic-core", mine, "npm:x"]})

    def test_pi_dropped_models_go_from_both_keys(self) -> None:
        path = self.write_json(self.PI_SETTINGS, {
            "enabledModels": ["zai/glm-5.3", "anthropic/claude-opus-5-5"],
            "modelThinkingLevels": {"anthropic/claude-opus-5": "high", "anthropic/claude-opus-5-5": "high"}})
        result = self.run_sh(block(".enabledModels"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.read_json(path), {"enabledModels": ["anthropic/claude-opus-5-5"],
                                                "modelThinkingLevels": {"anthropic/claude-opus-5-5": "high"}})

    def test_pi_settings_without_the_key_stay_as_they_are(self) -> None:
        """A key the settings do not hold is never written (Pi's merge refuses a `null` packages or enabledModels
        on the next sync), and its absence is no error."""
        cases = ((".packages", {"theme": "dark"}),
                 (".enabledModels", {"theme": "dark"}),
                 (".enabledModels", {"enabledModels": ["zai/glm-5.3"]}),
                 (".enabledModels", {"modelThinkingLevels": {"zai/glm-5.3": "low", "m": "high"}}))
        for marker, settings in cases:
            with self.subTest(marker=marker, settings=settings):
                path = self.write_json(self.PI_SETTINGS, settings)
                result = self.run_sh(block(marker))
                self.assertEqual(result.returncode, 0, result.stderr)
                kept = self.read_json(path)
                self.assertNotIn(None, kept.values())
                self.assertEqual(set(kept), set(settings))


# What the installer, its probes and its runbooks said the retired code did, which no code does since stage 8c (#171):
# (file, claim), matched with whitespace runs folded to one space.
RETIRED_CLAIMS = (
    ("installer/manifest.toml", "the retired lane authority guard's and foreground advice's hook groups are dropped"),
    ("docs/codex.md", "leave `~/.codex/hooks.json` at the next sync"),
    ("docs/discord.md", "an unedited `~/.local/bin/discord` of the former name moves into the bootstrap backup"),
    ("docs/antigravity.md", "with no retired group"),
    ("tools/installer/internal/checks/antigravity.go", "and no retired group"),
    ("docs/bootstrap.md", "Retirement tests that rebuild formerly installed files from pre-snapshot Git history"),
)


class RetiredClaimTests(unittest.TestCase):
    def test_no_runbook_or_manifest_says_the_installer_still_retires(self) -> None:
        for relative, claim in RETIRED_CLAIMS:
            with self.subTest(relative):
                text = " ".join((ROOT / relative).read_text(encoding="utf-8").split())
                self.assertFalse(claim in text, f"{relative} still says: {claim}")


if __name__ == "__main__":
    unittest.main()
