"""The engram-memory component: its skill copies, its Go commands and its idempotent hook merge (#306).

The memory CLI and its hook are Go commands (tools/engram/cmd): the component's go sync roots build agent-memory, its
pi-memory alias (the same package) and agent-memory-hook into ~/.local/bin with the pinned Go (stood in for here,
provide_fake_go); the custom kind (engram_config.py) syncs the skill copies and merges the hook lines, which run the
installed Go hook. A home of an earlier sync (the Python hook on the recorded interpreter, or on a bare python3) gets
its lines replaced, exactly one of each. Without the pinned Go the configuration-only sync still syncs the skill and
the hooks, and a hook line never runs a missing file: it prints one line naming the explicit install (exit 2;
Antigravity: that line as an injected message and exit 0). Moved from tools/engram/tests/test_engram_bootstrap.py
(the installer-coupled tests) and tests/repo/test_python_hygiene.py (the engram hook command's fail-closed tests).
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import stat
import subprocess
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

import engram_config
import harness_config
from bootstrap import BootstrapApp, BootstrapError
from fixture_tree import fixture_repo, provide_fake_go

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
HERDR = {"type": "command", "command": "bash '/fixture/herdr-agent-state.sh' session", "timeout": 10}
COMMANDS = ("agent-memory", "pi-memory", "agent-memory-hook")
FORMER_LAUNCHER = b"#!/bin/sh\n# the former agent-memory launcher (Python)\n"
RECORD = ".local/state/loomatic/installed.json"


def hook_lines(home: Path) -> dict[str, list[str]]:
    """file:event -> the commands of every hook in the home's Claude settings and Codex hooks."""
    found: dict[str, list[str]] = {}
    for label, relative in (("claude", ".claude/settings.json"), ("codex", ".codex/hooks.json")):
        path = home / relative
        hooks = json.loads(path.read_text()).get("hooks", {}) if path.is_file() else {}
        for event, groups in hooks.items():
            found[f"{label}:{event}"] = [hook["command"] for group in groups for hook in group["hooks"]]
    return found


class EngramBootstrapTests(unittest.TestCase):
    def app(self, home: Path, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, home: Path, *, dry_run: bool = False, go: bool = True,
                components: tuple[str, ...] = ("engram-memory",)) -> str:
        """A configuration-only sync of components (engram-memory) into home; go: with the pinned Go (stood in for)."""
        if go and not dry_run:
            provide_fake_go(home, REPO)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app(home, dry_run=dry_run).apply_install(
                components=list(components), dependencies=[], skip_dependency_install=True, deps_only=False)
        return output.getvalue()

    def seed(self, home: Path) -> tuple[Path, Path]:
        claude = home / ".claude/settings.json"
        codex = home / ".codex/hooks.json"
        claude.parent.mkdir(parents=True)
        codex.parent.mkdir(parents=True)
        claude.write_text(json.dumps({"theme": "dark", "hooks": {"SessionStart": [
            {"matcher": "^(startup|resume)$", "hooks": [HERDR]}]}}))
        codex.write_text(json.dumps({"hooks": {"SessionStart": [{"hooks": [HERDR]}]}}))
        return claude, codex

    # test_engram_bootstrap.py::test_component_is_default_and_sources_exist (the installer's half; the real sources'
    # half is tests/repo/test_engram_component.py)
    def test_component_is_default_and_declares_its_go_commands(self) -> None:
        for platform in ("darwin", "linux", "default"):
            self.assertIn("engram-memory", MANIFEST["defaults"]["components"][platform])
        component = MANIFEST["components"]["engram-memory"]
        self.assertEqual(component["kind"], "sync_engram")
        self.assertEqual([(root["type"], root["source"], root["target"]) for root in component["sync_roots"]],
                         [("go", "tools/engram/cmd/agent-memory", "~/.local/bin/agent-memory"),
                          ("go", "tools/engram/cmd/agent-memory", "~/.local/bin/pi-memory"),
                          ("go", "tools/engram/cmd/agent-memory-hook", "~/.local/bin/agent-memory-hook")])
        for target in ("~/.local/bin/agent-memory", "~/.local/bin/pi-memory", "~/.local/bin/agent-memory-hook"):
            self.assertIn(target, component["targets"])
            self.assertIn(target, component["backup_targets"])
        # No Python CLI is installed any more.
        self.assertFalse([target for target in component["targets"] if "share/agent-memory" in target])
        self.assertEqual({source for source, _, _ in engram_config.FILES}, {engram_config.SKILL_SOURCE})

    # test_engram_bootstrap.py::test_component_installs_pi_skill_and_pi_memory_alias_to_shared_cli
    def test_component_installs_the_pi_skill_and_builds_pi_memory_from_the_one_cli(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            go = provide_fake_go(home, REPO)
            builds: list[list[str]] = []
            app = self.app(home)
            real_run = app.runner.run

            def run(command: list[str], **kwargs: object) -> object:
                if Path(str(command[0])) == go:
                    builds.append([str(part) for part in command])
                return real_run(command, **kwargs)

            with patch.object(app.runner, "run", side_effect=run), contextlib.redirect_stdout(io.StringIO()):
                app.apply_install(components=["engram-memory"], dependencies=[], skip_dependency_install=True,
                                  deps_only=False)
            skill = home / ".pi/agent/skills/engram-memory/SKILL.md"
            self.assertEqual(skill.read_bytes(), (REPO / engram_config.SKILL_SOURCE).read_bytes())
            # pi-memory is the same command as agent-memory (one package, its usage names it): no second CLI.
            packages = {Path(command[command.index("-o") + 1]).name: command[-1] for command in builds}
            self.assertEqual(packages, {"agent-memory": "./tools/engram/cmd/agent-memory",
                                        "pi-memory": "./tools/engram/cmd/agent-memory",
                                        "agent-memory-hook": "./tools/engram/cmd/agent-memory-hook"})
            for name in COMMANDS:
                command = home / ".local/bin" / name
                self.assertEqual(command.read_text(), "fixture go build\n", name)
                self.assertEqual(stat.S_IMODE(command.stat().st_mode), 0o755, name)
            self.assertFalse((home / ".local/share/agent-memory").exists(), "no Python CLI is installed")

    # test_engram_bootstrap.py::test_install_merges_hooks_preserving_others_and_repeats_cleanly
    def test_install_merges_hooks_preserving_others_and_repeats_cleanly(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            claude, codex = self.seed(home)
            self.install(home)
            command = engram_config.hook_command(home, "claude")
            settings = json.loads(claude.read_text())
            self.assertEqual(settings["theme"], "dark")
            start = settings["hooks"]["SessionStart"]
            self.assertEqual(start[0]["hooks"], [HERDR])
            self.assertEqual([group["hooks"][0]["command"] for group in start[1:]], [command])
            self.assertEqual(settings["hooks"]["PostCompact"][0]["hooks"][0]["command"], command)
            codex_hooks = json.loads(codex.read_text())["hooks"]["SessionStart"]
            self.assertEqual(codex_hooks[0]["hooks"], [HERDR])
            self.assertEqual(codex_hooks[1]["hooks"][0]["command"], engram_config.hook_command(home, "codex"))
            for _, target, mode in engram_config.FILES:
                self.assertEqual((home / target).stat().st_mode & 0o777, mode, target)
            watched = [*engram_config.paths(home), *(home / ".local/bin" / name for name in COMMANDS)]
            before = {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in watched}
            self.install(home)
            self.assertEqual(before, {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in before})
            self.assertEqual(engram_config.plan(REPO, home), [])

    def test_a_fresh_home_gets_the_go_hook_lines(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(home)
            claude, codex = (engram_config.hook_command(home, harness) for harness in ("claude", "codex"))
            self.assertEqual(hook_lines(home), {"claude:SessionStart": [claude], "claude:PostCompact": [claude],
                                                "codex:SessionStart": [codex]})
            hook = home / ".local/bin/agent-memory-hook"
            for harness, command in (("claude", claude), ("codex", codex)):
                self.assertTrue(command.startswith(f"[ -f '{hook}' ] && [ -x '{hook}' ] || {{ "), command)
                self.assertTrue(command.endswith(f"; }}; '{hook}' {harness}"), command)
                self.assertNotIn(harness_config.HOOK_PYTHON, command)
                self.assertNotIn(engram_config.FORMER_HOOK_TARGET, command)
            self.assertTrue(hook.is_file())

    def test_an_earlier_syncs_python_hook_lines_are_replaced_by_exactly_one_go_line(self) -> None:
        # The Python hook's every form an earlier sync wrote: on the recorded interpreter (with its fail-closed
        # check) and on a bare python3. Each goes; the Go line takes its place once; unrelated hooks stay.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            former = home / engram_config.FORMER_HOOK_TARGET
            python = home / harness_config.HOOK_PYTHON

            def python_line(harness: str) -> str:
                return (f"{harness_config.hook_python_check(home, harness_config.hook_python_refusal(home))}; "
                        f"'{python}' '{former}' {harness}")

            def group(command: str, matcher: str | None = None) -> dict:
                hooks = {"hooks": [{"type": "command", "command": command, "timeout": 30}]}
                return {"matcher": matcher, **hooks} if matcher else hooks

            claude, codex = home / ".claude/settings.json", home / ".codex/hooks.json"
            claude.parent.mkdir(parents=True)
            codex.parent.mkdir(parents=True)
            matcher = "^(startup|resume|clear|compact)$"
            claude.write_text(json.dumps({"hooks": {
                "SessionStart": [group(python_line("claude"), matcher), {"hooks": [HERDR]},
                                 group(engram_config.former_hook_command(home, "claude"), matcher)],
                "PostCompact": [group(python_line("claude"))]}}))
            codex.write_text(json.dumps({"hooks": {"SessionStart": [
                group(engram_config.former_hook_command(home, "codex")), group(python_line("codex"))]}}))
            # The former Python files stay where they are (docs/cleanup.md); only their lines go.
            former.parent.mkdir(parents=True)
            former.write_text("#!/usr/bin/env python3\n# the former hook\n")
            self.install(home)
            go_claude, go_codex = (engram_config.hook_command(home, harness) for harness in ("claude", "codex"))
            self.assertEqual(hook_lines(home), {"claude:SessionStart": [HERDR["command"], go_claude],
                                                "claude:PostCompact": [go_claude], "codex:SessionStart": [go_codex]})
            self.assertTrue(former.is_file())
            self.assertEqual(engram_config.plan(REPO, home), [], "a second sync changes nothing")

    # test_engram_bootstrap.py::test_changed_managed_group_is_replaced_not_duplicated
    def test_changed_managed_group_is_replaced_not_duplicated(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            stale = {"hooks": [{"type": "command", "command": engram_config.hook_command(home, "codex"), "timeout": 5}]}
            merged = harness_config.merge_hooks({"SessionStart": [{"hooks": [HERDR]}, stale, stale]},
                                                engram_config.managed_hooks(home, "codex"), "Codex")
            self.assertEqual(len(merged["SessionStart"]), 2)
            self.assertEqual(merged["SessionStart"][1]["hooks"][0]["timeout"], 30)

    # test_engram_bootstrap.py::test_invalid_state_and_symlinks_fail_before_writes
    def test_invalid_state_and_symlinks_fail_before_writes(self) -> None:
        for body in ("{broken", '{"hooks": []}', '{"hooks": {"SessionStart": {}}}'):
            with self.subTest(body=body), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                codex = home / ".codex/hooks.json"
                codex.parent.mkdir(parents=True)
                codex.write_text(body)
                with self.assertRaises(BootstrapError):
                    self.install(home)
                self.assertEqual(codex.read_text(), body)
                for name in COMMANDS:
                    self.assertFalse((home / ".local/bin" / name).exists(), name)
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            (home / ".claude").mkdir(parents=True)
            outside = Path(raw).resolve() / "outside"
            outside.mkdir()
            (home / ".claude/skills").symlink_to(outside)
            with self.assertRaises(BootstrapError):
                self.install(home)
            self.assertEqual(list(outside.iterdir()), [])
            for name in COMMANDS:
                self.assertFalse((home / ".local/bin" / name).exists(), name)

    # test_engram_bootstrap.py::test_dry_run_writes_nothing
    def test_dry_run_writes_nothing(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            self.install(home, dry_run=True)
            self.assertFalse(home.exists())

    def test_without_the_pinned_go_the_skill_and_hooks_sync_and_a_former_command_stays(self) -> None:
        # An existing home of the Python era, on a sync that cannot build the Go commands (no pinned Go): its
        # launchers stay (they run the former Python CLI, left in place), the skill and the hooks sync, and the
        # hook lines are the Go hook's, which fail closed with one line until an explicit install builds it.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            launchers = []
            for name in ("agent-memory", "pi-memory"):
                launcher = home / ".local/bin" / name
                launcher.parent.mkdir(parents=True, exist_ok=True)
                launcher.write_bytes(FORMER_LAUNCHER)
                launcher.chmod(0o755)
                launchers.append(launcher)
            claude, codex = self.seed(home)
            # A temporary home's pinned Go is under its own mise data directory: none here.
            output = self.install(home, go=False)
            lines = [line for line in output.splitlines() if "engram-memory: its Go commands" in line]
            self.assertEqual(len(lines), 1, output[-3000:])
            self.assertTrue(lines[0].startswith("[bootstrap] Configuration only: engram-memory: its Go commands "
                                                "agent-memory, pi-memory, agent-memory-hook not built: "), lines[0])
            self.assertTrue(lines[0].endswith("installer/sync.py install --yes --components engram-memory"), lines[0])
            for launcher in launchers:
                self.assertEqual(launcher.read_bytes(), FORMER_LAUNCHER)
            self.assertFalse((home / ".local/bin/agent-memory-hook").exists())
            self.assertEqual((home / ".claude/skills/engram-memory/SKILL.md").read_bytes(),
                             (REPO / engram_config.SKILL_SOURCE).read_bytes())
            go_claude = engram_config.hook_command(home, "claude")
            self.assertEqual(hook_lines(home)["claude:SessionStart"], [HERDR["command"], go_claude])
            record = json.loads((home / RECORD).read_text())
            self.assertIn("engram-memory", record["components"])
            # A home that did not have the component (no install record naming it) records it as go_skipped.
            self.assertIn("engram-memory", record["go_skipped"])
            ran = subprocess.run(["sh", "-c", go_claude], input="{}", capture_output=True, text=True, timeout=30,
                                 env={"PATH": os.defpath, "HOME": str(home)})
            self.assertEqual((ran.returncode, ran.stdout, ran.stderr.strip()),
                             (2, "", engram_config.hook_missing(home)))

    def test_without_the_pinned_go_a_home_with_the_python_hook_keeps_its_hook_lines_until_go_builds(self) -> None:
        # An existing home of the Python era (its install record names engram-memory, the former hook is there and
        # its lines run it): a configuration-only sync that cannot build the Go commands leaves the Claude, Codex and
        # Antigravity lines running the Python hook as they are, as the former launchers stay; a hook file without
        # such a line gets the Go line. The first sync that builds the Go hook replaces them.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            former = home / engram_config.FORMER_HOOK_TARGET
            python = home / harness_config.HOOK_PYTHON
            refusal = harness_config.hook_python_refusal(home)

            def python_line(harness: str) -> str:
                return f"{harness_config.hook_python_check(home, refusal)}; '{python}' '{former}' {harness}"

            def group(command: str, matcher: str | None = None) -> dict:
                hooks = {"hooks": [{"type": "command", "command": command, "timeout": 30}]}
                return {"matcher": matcher, **hooks} if matcher else hooks

            claude, codex = self.seed(home)
            matcher = "^(startup|resume|clear|compact)$"
            claude.write_text(json.dumps({"theme": "dark", "hooks": {
                "SessionStart": [{"hooks": [HERDR]}, group(python_line("claude"), matcher)],
                "PostCompact": [group(python_line("claude"))]}}))
            codex.write_text(json.dumps({"hooks": {"SessionStart": [group(f"python3 '{former}' codex")]}}))
            antigravity = home / ".gemini/config/hooks.json"
            antigravity.parent.mkdir(parents=True)
            engram_group = {"SessionStart": [{"type": "command", "command": python_line("antigravity"), "timeout": 30}]}
            antigravity.write_text(json.dumps({"local": {"SessionStart": [HERDR]}, "loomatic-engram": engram_group}))
            former.parent.mkdir(parents=True)
            former.write_text("#!/usr/bin/env python3\n# the former hook\n")
            record = home / RECORD
            record.parent.mkdir(parents=True)
            record.write_text(json.dumps({"format": 1, "components": ["engram-memory"]}))
            before = {path: path.read_bytes() for path in (claude, codex)}
            output = self.install(home, go=False, components=("engram-memory", "antigravity"))
            self.assertEqual(sum("engram-memory: its Go commands" in line for line in output.splitlines()), 1,
                             output[-3000:])
            for path, content in before.items():
                self.assertEqual(path.read_bytes(), content, path)
            hooks = json.loads(antigravity.read_text())
            self.assertEqual(hooks["loomatic-engram"], engram_group)
            self.assertEqual(hooks["local"], {"SessionStart": [HERDR]})
            # The skill still syncs; an existing home keeps the component recorded, not as go_skipped.
            self.assertEqual((home / ".claude/skills/engram-memory/SKILL.md").read_bytes(),
                             (REPO / engram_config.SKILL_SOURCE).read_bytes())
            written = json.loads(record.read_text())
            self.assertIn("engram-memory", written["components"])
            self.assertNotIn("engram-memory", written.get("go_skipped", []))
            # A hook file without a line running the Python hook gets the Go line.
            codex.write_text(json.dumps({"hooks": {"SessionStart": [{"hooks": [HERDR]}]}}))
            self.install(home, go=False)
            self.assertEqual(hook_lines(home)["codex:SessionStart"],
                             [HERDR["command"], engram_config.hook_command(home, "codex")])
            self.assertEqual(claude.read_bytes(), before[claude])
            # Once the pinned Go builds the hook, the Go lines replace the kept ones.
            self.install(home, components=("engram-memory", "antigravity"))
            go_claude = engram_config.hook_command(home, "claude")
            self.assertEqual(hook_lines(home), {"claude:SessionStart": [HERDR["command"], go_claude],
                                                "claude:PostCompact": [go_claude],
                                                "codex:SessionStart": [HERDR["command"],
                                                                       engram_config.hook_command(home, "codex")]})
            self.assertEqual(json.loads(antigravity.read_text())["loomatic-engram"]["SessionStart"][0]["command"],
                             engram_config.hook_command(home, "antigravity"))


    def test_without_the_pinned_go_python_hook_lines_without_the_python_hook_become_the_go_line(self) -> None:
        # Lines running the Python hook where its file is gone (no working hook to keep): the Go line, as on a fresh
        # home, also without the pinned Go.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            former = home / engram_config.FORMER_HOOK_TARGET
            claude, codex = self.seed(home)
            codex.write_text(json.dumps({"hooks": {"SessionStart": [
                {"hooks": [{"type": "command", "command": f"python3 '{former}' codex", "timeout": 30}]}]}}))
            self.install(home, go=False)
            self.assertEqual(hook_lines(home)["codex:SessionStart"], [engram_config.hook_command(home, "codex")])


class HookCommandTests(unittest.TestCase):
    """The engram hook command, through sh as the harnesses run it (moved from tests/repo/test_python_hygiene.py's
    HookTests, which ran the Python hook on the recorded interpreter: now the Go hook, run as itself)."""

    def setUp(self) -> None:
        self.base = Path(tempfile.mkdtemp(prefix="engram-hook-")).resolve()
        self.addCleanup(subprocess.run, ["rm", "-rf", str(self.base)], check=False)
        self.home = self.base / "home"
        self.home.mkdir()
        self.hook = self.home / engram_config.HOOK_TARGET

    def run_command(self, command: str, stdin: str = "{}") -> subprocess.CompletedProcess[str]:
        return subprocess.run(["sh", "-c", command], input=stdin, capture_output=True, text=True, timeout=30,
                              env={"PATH": os.defpath, "HOME": str(self.home)})

    def put_hook(self) -> None:
        self.hook.parent.mkdir(parents=True, exist_ok=True)
        self.hook.write_text("#!/bin/sh\nprintf 'hook ran on %s\\n' \"$1\"\n")
        self.hook.chmod(0o755)

    # test_python_hygiene.py::HookTests::test_the_engram_hook_fails_closed_without_the_recorded_python
    def test_the_engram_hook_fails_closed_without_the_installed_hook(self) -> None:
        for harness in ("claude", "codex"):
            command = engram_config.hook_command(self.home, harness)
            self.assertNotIn(harness_config.HOOK_PYTHON, command)
            missing = self.run_command(command)
            self.assertEqual((missing.returncode, missing.stdout), (2, ""))
            self.assertEqual(missing.stderr.strip(), engram_config.hook_missing(self.home))
        self.put_hook()
        ran = self.run_command(engram_config.hook_command(self.home, "claude"))
        self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "hook ran on claude"), ran.stderr)

    # test_python_hygiene.py::HookTests::test_the_antigravity_engram_hook_answers_json_without_the_recorded_python
    def test_the_antigravity_engram_hook_answers_json_without_the_installed_hook(self) -> None:
        # Antigravity expects a JSON object on every SessionStart exit and memory never blocks a session: the line
        # goes to stderr and, as an injected system message, to the session; exit 0.
        command = engram_config.hook_command(self.home, "antigravity")
        missing = self.run_command(command)
        self.assertEqual(missing.returncode, 0, missing.stderr)
        self.assertEqual(missing.stderr.strip(), engram_config.hook_missing(self.home))
        self.assertEqual(json.loads(missing.stdout),
                         {"injectSteps": [{"systemMessage": {"systemMessage": engram_config.hook_missing(self.home)}}]})
        self.put_hook()
        ran = self.run_command(command)
        self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "hook ran on antigravity"), ran.stderr)

    # test_python_hygiene.py::HookTests::test_a_directory_at_the_link_fails_closed_in_every_hook
    def test_a_directory_or_a_file_without_x_at_the_hook_fails_closed(self) -> None:
        # `[ -x ]` holds on a directory, so a bare test would run it (exit 126, which Claude Code takes for a
        # non-blocking error). The hook must be an executable file.
        self.hook.mkdir(parents=True)
        missing = self.run_command(engram_config.hook_command(self.home, "claude"))
        self.assertEqual((missing.returncode, missing.stderr.strip()), (2, engram_config.hook_missing(self.home)))
        self.hook.rmdir()
        self.put_hook()
        self.hook.chmod(0o644)
        missing = self.run_command(engram_config.hook_command(self.home, "codex"))
        self.assertEqual((missing.returncode, missing.stderr.strip()), (2, engram_config.hook_missing(self.home)))

    # test_python_hygiene.py::HookTests::test_the_fail_closed_line_names_one_command_that_restores_the_link
    def test_the_fail_closed_line_names_the_explicit_install_of_the_component(self) -> None:
        missing = engram_config.hook_missing(self.home)
        self.assertIn(str(self.hook), missing)
        self.assertIn("python3 installer/sync.py install --yes --components engram-memory", missing)
        self.assertNotIn("'", missing)  # it is single-quoted in the command

    def test_a_home_that_cannot_be_quoted_is_refused(self) -> None:
        for harness in ("claude", "codex", "antigravity"):
            with self.assertRaises(ValueError):
                engram_config.hook_command(Path("/tmp/it's"), harness)


if __name__ == "__main__":
    unittest.main()
