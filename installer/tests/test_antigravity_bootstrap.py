#!/usr/bin/env python3
"""Hermetic Antigravity CLI baseline, preservation, hooks, installer and failure regressions."""
from __future__ import annotations

import contextlib
import io
import json
import re
import subprocess
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

import antigravity_config
import check_antigravity_runtime
import skill_selection
from bootstrap import BootstrapApp, BootstrapError
from harness_config import FORMER_HOOK_PYTHON, HOOK_PYTHON, hook_python_missing
from hook_fixtures import dual_lane_command, legacy_hook_command
from render_contracts import render

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
BASELINE = json.loads((REPO / antigravity_config.SETTINGS_SOURCE).read_text())
HERDR = {"herdr": {"PreInvocation": [{"command": "bash '/fixture/herdr-agent-state.sh' session", "timeout": 10,
                                      "type": "command"}]}}


class AntigravityBootstrapTests(unittest.TestCase):
    def app(self, home: Path, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, app: BootstrapApp, *, skip: bool = True) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["antigravity"], dependencies=[], skip_dependency_install=skip, deps_only=False)

    def seed(self, home: Path) -> tuple[Path, Path]:
        settings = home / antigravity_config.SETTINGS
        hooks = home / antigravity_config.HOOKS
        settings.parent.mkdir(parents=True)
        hooks.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"model": "Gemini 3.1 Pro (High)", "colorScheme": "dark",
                                        "permissions": {"deny": ["command(sudo)"]}}))
        # dotfiles-yolo: the group of the removed YOLO mode, dropped on sync.
        hooks.write_text(json.dumps({**HERDR, antigravity_config.ENGRAM_GROUP: {"SessionStart": []},
                                     "dotfiles-yolo": {"Stop": [{"type": "command", "command": "true"}]}}))
        return settings, hooks

    def test_default_component_baseline_and_exact_whitelist(self) -> None:
        # A default harness like pi, claude and codex: on every platform, with no opt-in installed marker.
        for platform in ("darwin", "linux", "default"):
            self.assertIn("antigravity", MANIFEST["defaults"]["components"][platform])
        self.assertEqual(MANIFEST["components"]["antigravity"]["kind"], "sync_antigravity")
        for harness in ("antigravity", "pi", "claude", "codex"):
            self.assertNotIn("installed_marker", MANIFEST["components"][harness])
        self.assertEqual(BASELINE["model"], "Gemini 4 Hydrogen (Medium)")
        self.assertIs(BASELINE["useG1Credits"], False)
        # Enter while busy joins the current turn (read after the current step): the soft steer of the
        # other harnesses; Alt+M queues for the end of the turn, Esc interrupts (docs/orchestration.md).
        self.assertEqual(BASELINE["queuedMessages"], "send-immediately")
        for key in ("toolPermission", "agentMode", "gcp", "modelProvider", "customModelsConfig"):
            self.assertNotIn(key, BASELINE, "permission mode, billing and providers stay user choices")
        pairs = antigravity_config.source_files(REPO, Path("/temporary/home"))
        self.assertTrue(all(source.is_file() for source, _ in pairs))
        self.assertEqual(pairs[0][1], Path("/temporary/home/.gemini/GEMINI.md"))
        skills = {target.relative_to("/temporary/home/.gemini/config/skills").parts[0] for _, target in pairs[1:]}
        # The shared method skills every harness gets (skills/selection.toml; discord only with its component), plus
        # memory (orchestration comes from ~/.agents/skills, which agy reads natively).
        self.assertEqual(skills, {*skill_selection.load(REPO).skills, "engram-memory"})
        with_discord = antigravity_config.source_files(REPO, Path("/temporary/home"), {"discord"})
        self.assertIn(Path("/temporary/home/.gemini/config/skills/discord/SKILL.md"),
                      [target for _, target in with_discord])

    def test_groups_written_on_the_former_interpreter_link_are_replaced_in_place(self) -> None:
        # Groups are keyed by name: a sync before the hooks' interpreter moved left each managed group running
        # the former link; the next sync replaces the group, never adds a second one.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            hooks = home / antigravity_config.HOOKS
            hooks.parent.mkdir(parents=True)
            managed = antigravity_config.managed_hooks(home)

            def legacy(node):
                if isinstance(node, dict):
                    return {key: legacy_hook_command(home, dual_lane_command(value)) if key == "command" else legacy(value)
                            for key, value in node.items()}
                return [legacy(item) for item in node] if isinstance(node, list) else node
            before = {**HERDR, **legacy(managed)}
            self.assertIn(str(home / FORMER_HOOK_PYTHON), json.dumps(before))
            hooks.write_text(json.dumps(before))
            self.install(self.app(home))
            groups = json.loads(hooks.read_text())
            self.assertEqual(groups, {**HERDR, **managed})
            self.assertNotIn(str(home / FORMER_HOOK_PYTHON), hooks.read_text())

    def test_groups_under_their_former_dotfiles_names_are_retired_not_doubled(self) -> None:
        """Review of PR #160 (PR-A2, Family 7): the groups are named loomatic-*; a sync before the rename left
        them as dotfiles-* (their commands testing DOTFILES_LANE alone, on either interpreter link). Sync drops the
        former names (RETIRED_GROUPS) and writes the new ones once, so no hook runs twice; drift names a leftover.
        The lane authority guard's group, under either name, is retired (#167): it goes too. Mutation caught: a
        former name missing from RETIRED_GROUPS."""
        from hook_fixtures import former_lane_command, lane_guard_command
        former = {"loomatic-engram": "dotfiles-engram", "loomatic-root-only": "dotfiles-root-only",
                  "loomatic-root-notify": "dotfiles-root-notify", "loomatic-lane-session": "dotfiles-lane-session"}
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            managed = antigravity_config.managed_hooks(home)
            self.assertEqual(set(managed), set(former))
            self.assertTrue(set(former.values()) <= set(antigravity_config.RETIRED_GROUPS))
            # The retired guard's group as the last sync before its retirement wrote it.
            guard = {"PreToolUse": [{"matcher": "run_command", "hooks": [
                {"type": "command", "command": lane_guard_command(home, "agy"), "timeout": 15}]}]}
            self.assertTrue({"loomatic-lane-authority", "dotfiles-lane-authority"}
                            <= set(antigravity_config.RETIRED_GROUPS))

            def old(node, form):
                if isinstance(node, dict):
                    return {key: form(value) if key == "command" else old(value, form) for key, value in node.items()}
                return [old(item, form) for item in node] if isinstance(node, list) else node
            for label, form in (("before the rename", lambda command: former_lane_command(dual_lane_command(command))),
                                ("before the link moved",
                                 lambda command: legacy_hook_command(home, dual_lane_command(command)))):
                with self.subTest(form=label):
                    hooks = home / antigravity_config.HOOKS
                    hooks.parent.mkdir(parents=True, exist_ok=True)
                    before = {**HERDR, **{former[name]: old(group, form) for name, group in managed.items()},
                              "dotfiles-lane-authority": old(guard, form)}
                    self.assertIn("${DOTFILES_LANE:-}", json.dumps(before))
                    self.assertNotIn("${LOOMATIC_LANE", json.dumps(before))
                    before["loomatic-lane-authority"] = guard
                    hooks.write_text(json.dumps(before))
                    self.assertIn("retired hook group dotfiles-lane-authority is still installed",
                                  check_antigravity_runtime.hook_problems(home, before))
                    for _ in range(2):
                        self.install(self.app(home))
                        self.assertEqual(json.loads(hooks.read_text()), {**HERDR, **managed})
                    self.assertEqual(check_antigravity_runtime.hook_problems(home, json.loads(hooks.read_text())), [])
            # During the rename the groups already had their loomatic-* names, their commands testing either lane
            # name: replaced in place by name, never doubled.
            hooks = home / antigravity_config.HOOKS
            during = {**HERDR, **{name: old(group, dual_lane_command) for name, group in managed.items()}}
            self.assertIn("${LOOMATIC_LANE:-${DOTFILES_LANE:-}}", json.dumps(during))
            hooks.write_text(json.dumps(during))
            for _ in range(2):
                self.install(self.app(home))
                self.assertEqual(json.loads(hooks.read_text()), {**HERDR, **managed})
            self.assertNotIn("DOTFILES_LANE", hooks.read_text())

    def test_fresh_repeat_and_local_preservation(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            settings, hooks = self.seed(home)
            (home / ".gemini/oauth_creds.json").write_text("{}")  # never read or touched
            self.install(self.app(home))
            self.assertEqual((home / ".gemini/GEMINI.md").read_text(), render("antigravity"))
            skill = home / ".gemini/config/skills/engram-memory/SKILL.md"
            self.assertEqual(skill.read_bytes(), (REPO / antigravity_config.SKILL_SOURCE).read_bytes())
            self.assertEqual((home / ".gemini/config/skills/forge-pr-workflow/scripts/forge_task.py").stat().st_mode & 0o777, 0o755)
            merged = json.loads(settings.read_text())
            self.assertEqual(merged, {**BASELINE, "colorScheme": "dark", "permissions": {"deny": ["command(sudo)"]}})
            groups = json.loads(hooks.read_text())
            self.assertEqual(set(groups), {"herdr", *antigravity_config.managed_hooks(home)})
            self.assertEqual(groups["herdr"], HERDR["herdr"])
            engram = groups[antigravity_config.ENGRAM_GROUP]["SessionStart"]
            # On the interpreter the bootstrap records, never a bare python3; without it the line on stderr
            # and as an injected message, exit 0 (agy expects JSON on every exit; memory never blocks).
            python = home / HOOK_PYTHON
            reply = json.dumps({"injectSteps": [{"systemMessage": {"systemMessage": hook_python_missing(home)}}]})
            self.assertEqual(engram, [{"type": "command", "timeout": 30,
                                       "command": f"[ -f '{python}' ] && [ -x '{python}' ] || {{ printf '%s\\n' "
                                                  f"'{hook_python_missing(home)}' >&2; printf '%s\\n' '{reply}'; "
                                                  f"exit 0; }}; '{python}' "
                                                  f"'{home}/.local/share/agent-memory/agent-memory-hook' antigravity"}])
            root_only = groups[antigravity_config.ROOT_ONLY_GROUP]["PreToolUse"]
            # Every native subagent, swarm and workflow tool of agy 1.5.28 (invoke/define/manage subagents,
            # send_message; the swarm coordinator's swarm, post_message, read_board, swarm_wait; run_workflow), and
            # nothing else, however agy applies the matcher (its docs do not say): searched unanchored, matched whole,
            # or wrapped in ^...$ or ^(?:...)$, the grouped, anchored matcher never denies a tool that only contains
            # one of the names (an MCP tool's send_message or post_message, browser_subagent, run_command).
            raw = root_only[0]["matcher"]
            self.assertEqual(raw, "^(invoke_subagent|define_subagent|manage_subagents|send_message|"
                                  "swarm|post_message|read_board|swarm_wait|run_workflow)$")
            appliers = {"search": re.compile(raw).search, "fullmatch": re.compile(raw).fullmatch,
                        "^...$": re.compile(f"^{raw}$").match, "^(?:...)$": re.compile(f"^(?:{raw})$").match}
            for how, applies in appliers.items():
                for tool in ("invoke_subagent", "define_subagent", "manage_subagents", "send_message", "swarm",
                             "post_message", "read_board", "swarm_wait", "run_workflow"):
                    self.assertTrue(applies(tool), (how, tool))
                for tool in ("run_command", "ask_question", "browser_subagent", "view_file", "swarm_worker",
                             "mcp__discord__send_message", "mcp_slack_post_message", "read_board_cache"):
                    self.assertFalse(applies(tool), (how, tool))
            reply = subprocess.run(["sh", "-c", root_only[0]["hooks"][0]["command"]], capture_output=True, text=True,
                                   check=True).stdout
            self.assertEqual(json.loads(reply)["decision"], "deny")
            self.assertEqual(settings.stat().st_mode & 0o777, 0o600)
            self.assertEqual((home / ".gemini/oauth_creds.json").read_text(), "{}")
            before = {path: path.stat().st_mtime_ns for path in home.rglob("*") if path.is_file()}
            self.assertEqual(antigravity_config.plan(REPO, home), [])
            self.install(self.app(home))
            self.assertEqual(before, {path: path.stat().st_mtime_ns for path in home.rglob("*") if path.is_file()})

    def test_retired_settings_drop_only_formerly_managed_values(self) -> None:
        retired = ((("oldTips",), (False,)), (("oldFlag",), (True,)), (("oldMode",), ("former",)))
        current = {"oldTips": False, "oldFlag": 1, "oldMode": "mine", "colorScheme": "dark"}
        merged = antigravity_config.merge_settings(current, BASELINE, retired)
        self.assertNotIn("oldTips", merged)  # the exact former value goes
        # A changed value (1 where true was managed, or another string) and unrelated keys stay.
        self.assertEqual(merged, {**BASELINE, "oldFlag": 1, "oldMode": "mine", "colorScheme": "dark"})
        self.assertEqual(antigravity_config.merge_settings(merged, BASELINE, retired), merged)
        with self.assertRaisesRegex(ValueError, "both managed and retired"):
            antigravity_config.merge_settings(current, BASELINE, ((("model",), (BASELINE["model"],)),))
        declared = antigravity_config.retired_settings(REPO / antigravity_config.RETIRED_SETTINGS)
        antigravity_config.merge_settings({}, BASELINE, declared)  # the declared list never clashes
        with tempfile.TemporaryDirectory() as raw:
            data = Path(raw) / "retired.toml"
            data.write_text('[[keys]]\npath = ["oldTips"]\nvalues = [false, true]\n')
            self.assertEqual(antigravity_config.retired_settings(data), ((("oldTips",), (False, True)),))
            for bad in ("", 'keys = []\nallow = []\n', 'keys = [{path = ["x"], values = []}]\n'):
                data.write_text(bad)
                with self.assertRaises(ValueError):
                    antigravity_config.retired_settings(data)
            # Through a real sync: the former value goes, a changed one survives a later sync.
            home = Path(raw, "home").resolve()
            settings, _ = self.seed(home)
            settings.write_text(json.dumps({"oldTips": False, "colorScheme": "dark"}))
            with patch.object(antigravity_config, "retired_settings", return_value=((("oldTips",), (False,)),)):
                self.install(self.app(home))
                self.assertEqual(json.loads(settings.read_text()), {**BASELINE, "colorScheme": "dark"})
                settings.write_text(json.dumps({**BASELINE, "oldTips": True}))
                self.install(self.app(home))
                self.assertTrue(json.loads(settings.read_text())["oldTips"])

    def test_dry_run_and_invalid_json_write_nothing(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(self.app(home, dry_run=True))
            self.assertFalse((home / ".gemini").exists())
            hooks = home / antigravity_config.HOOKS
            hooks.parent.mkdir(parents=True)
            hooks.write_text("{secret")
            with self.assertRaisesRegex(BootstrapError, "contents suppressed"):
                self.install(self.app(home))
            self.assertFalse((home / ".gemini/GEMINI.md").exists())
            self.assertEqual(hooks.read_text(), "{secret")

    def test_refuses_symlinked_targets_without_writes(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            elsewhere = home / "elsewhere"
            elsewhere.mkdir()
            (home / ".gemini").mkdir()
            (home / ".gemini/config").symlink_to(elsewhere)
            with self.assertRaisesRegex(BootstrapError, "symlinked Antigravity"):
                self.install(self.app(home))
            self.assertEqual(list(elsewhere.iterdir()), [])
            self.assertFalse((home / ".gemini/GEMINI.md").exists())

    def test_component_selects_cli_worktrunk_and_toolbelt_only_without_skip(self) -> None:
        for skip in (True, False):
            with self.subTest(skip=skip), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw))
                # Hermetic: no package manager runs here; the package-list steps are stubbed like the dependencies.
                with patch.object(app, "install_dependency") as install, \
                        patch.object(app, "install_package_lists") as package_lists:
                    self.install(app, skip=skip)
                self.assertEqual([call.args[0] for call in install.call_args_list], [])
                # The CLI itself, Worktrunk and the toolbelt (the agent-shell component it implies) come from the
                # package lists (installer/mise.toml and the others, #171), on an explicit install only.
                self.assertEqual([set(call.args[0]) for call in package_lists.call_args_list],
                                 [] if skip else [{"antigravity", "agent-shell"}])
                self.assertEqual(app.package_selection(["antigravity"])["mise"], ["http:antigravity-cli", "aqua:max-sixty/worktrunk"])
                self.assertEqual(app.implied_components(["antigravity"]), ["antigravity", "agent-shell"])

    def test_self_update_opt_out_is_exported_by_the_managed_shell_env(self) -> None:
        # antigravity.google/docs/cli/troubleshooting: set AGY_CLI_DISABLE_AUTO_UPDATE=true in the
        # shell profile; agy has no settings.json key for it.
        env = (REPO / "dotfiles/zsh/.config/zsh/env.zsh").read_text()
        self.assertIn("\nexport AGY_CLI_DISABLE_AUTO_UPDATE=true\n", env)
        self.assertNotIn("autoUpdate", json.dumps(BASELINE))

    def test_runtime_check_reads_a_synced_home_and_reports_drift(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            _, hooks = self.seed(home)
            self.install(self.app(home))
            installed = json.loads(hooks.read_text())
            self.assertEqual(check_antigravity_runtime.hook_problems(home, installed), [])
            problems, selected, unmanaged = check_antigravity_runtime.skill_problems(REPO, home)
            self.assertEqual((problems, unmanaged), ([], []))
            self.assertIn("engram-memory", selected)
            # Group order has no runtime effect and a sync keeps existing positions: never a problem.
            managed = antigravity_config.managed_hooks(home)
            reordered = {name: installed[name] for name in reversed(list(installed))}
            self.assertEqual(check_antigravity_runtime.hook_problems(home, reordered), [])
            # Drift: a changed group, a retired group, a missing group, a missing and an edited skill file.
            changed = {**installed, antigravity_config.NOTIFY_GROUP: {"PreToolUse": []}, "dotfiles-yolo": {}}
            self.assertEqual(check_antigravity_runtime.hook_problems(home, changed),
                             [f"hook group {antigravity_config.NOTIFY_GROUP} differs from the managed one",
                              "retired hook group dotfiles-yolo is still installed"])
            missing = {name: group for name, group in installed.items() if name != antigravity_config.ENGRAM_GROUP}
            self.assertEqual(check_antigravity_runtime.hook_problems(home, missing),
                             [f"hook group {antigravity_config.ENGRAM_GROUP} is missing"])
            self.assertEqual(list(managed), [antigravity_config.ENGRAM_GROUP, antigravity_config.ROOT_ONLY_GROUP,
                                             antigravity_config.NOTIFY_GROUP, antigravity_config.SESSION_GROUP])
            skills = home / antigravity_config.SKILLS_TARGET
            (skills / "review/SKILL.md").unlink()
            (skills / "exploration/SKILL.md").write_text("edited\n")
            (skills / "mine").mkdir()
            problems, _, unmanaged = check_antigravity_runtime.skill_problems(REPO, home)
            self.assertEqual(sorted(problems), [".gemini/config/skills/exploration/SKILL.md differs from "
                                                "skills/exploration/SKILL.md",
                                                ".gemini/config/skills/review/SKILL.md is missing or symlinked"])
            self.assertEqual(unmanaged, ["mine"])

    def test_runtime_check_accepts_only_the_managed_pinned_cli(self) -> None:
        pinned = check_antigravity_runtime.pinned_version(REPO)
        self.assertEqual(pinned, tomllib.loads((REPO / "installer/mise.toml").read_text())["tools"][
            "http:antigravity-cli"]["version"])
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            # mise's install at the pin (its data directory: MISE_DATA_DIR, else $XDG_DATA_HOME/mise, else
            # ~/.local/share/mise), which an explicit install links from ~/.local/bin/agy.
            binary = check_antigravity_runtime.managed_binary(home, pinned, {})
            self.assertEqual(binary, home / f".local/share/mise/installs/http-antigravity-cli/{pinned}/agy")
            self.assertEqual(check_antigravity_runtime.managed_binary(home, pinned, {"XDG_DATA_HOME": "/x"}),
                             Path(f"/x/mise/installs/http-antigravity-cli/{pinned}/agy"))
            self.assertEqual(check_antigravity_runtime.managed_binary(home, pinned, {"MISE_DATA_DIR": "/m"}),
                             Path(f"/m/installs/http-antigravity-cli/{pinned}/agy"))
            self.assertEqual(check_antigravity_runtime.cli_problems(home, pinned, None, "", {}), ["agy is not on PATH"])
            binary.parent.mkdir(parents=True)
            binary.write_text("#!/bin/sh\n")
            link = home / ".local/bin/agy"
            link.parent.mkdir(parents=True)
            link.symlink_to(binary)
            self.assertEqual(check_antigravity_runtime.cli_problems(home, pinned, str(link), f"{pinned}\n", {}), [])
            other = home / "elsewhere/agy"
            other.parent.mkdir()
            other.write_text("#!/bin/sh\n")
            problems = check_antigravity_runtime.cli_problems(home, pinned, str(other), "1.5.99\n", {})
            self.assertEqual(len(problems), 2)
            self.assertIn("is not the managed copy", problems[0])
            self.assertIn("not the pinned", problems[1])
            # The former archive install (~/.local/share/antigravity/<pin>) is no managed copy any more.
            former = home / f".local/share/antigravity/{pinned}/antigravity"
            former.parent.mkdir(parents=True)
            former.write_text("#!/bin/sh\n")
            link.unlink()
            link.symlink_to(former)
            self.assertIn("is not the managed copy",
                          check_antigravity_runtime.cli_problems(home, pinned, str(link), f"{pinned}\n", {})[0])

if __name__ == "__main__":
    unittest.main()
