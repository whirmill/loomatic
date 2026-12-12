#!/usr/bin/env python3
"""Root-only routing, canonical native skill sync and the Codex lane hooks; no CLI runs."""
from __future__ import annotations

import contextlib
import io
import json
import tempfile
import tomllib
import unittest
from pathlib import Path

from bootstrap import BootstrapApp
from harness_config import foreground_advice_hooks, lane_guard_command, lane_session_command
from render_codex_config import MANAGED_MARKER, render_codex_config

ROOT = Path(__file__).resolve().parents[1]
MANIFEST = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
SKILL = ROOT / "mux/skills/orchestration/SKILL.md"
TARGETS = (".agents/skills/orchestration/SKILL.md", ".claude/skills/orchestration/SKILL.md")


class RootOrchestrationTests(unittest.TestCase):
    def install(self, app: BootstrapApp, components: list[str]) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=components, dependencies=[], skip_dependency_install=True, deps_only=False)

    def test_one_canonical_skill_native_real_file_targets(self) -> None:
        self.assertEqual(MANIFEST["components"]["orchestration"]["kind"], "sync_orchestration")
        for platform in ("darwin", "linux", "default"):
            self.assertIn("orchestration", MANIFEST["defaults"]["components"][platform])
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            local = home / ".claude/skills/orchestration/local-note"
            local.parent.mkdir(parents=True)
            local.write_bytes(b"local extra")
            claude = json.dumps({"hooks": {"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "other-hook"}]}]}})
            (home / ".claude/settings.json").write_text(claude)
            (home / ".codex").mkdir()
            # The user's own group stays beside the managed ones.
            mine = {"matcher": "^Read$", "hooks": [{"type": "command", "command": "echo mine"}]}
            (home / ".codex/hooks.json").write_text(json.dumps({"hooks": {"PreToolUse": [mine]}, "keep": 1}))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=MANIFEST, dry_run=False)
            for _ in range(2):
                self.install(app, ["orchestration"])
                for name in TARGETS:
                    target = home / name
                    self.assertFalse(target.is_symlink())
                    self.assertEqual(target.read_bytes(), SKILL.read_bytes())
            self.assertEqual(local.read_bytes(), b"local extra")
            # Claude Code's settings belong to the claude component: this one leaves them as they were.
            self.assertEqual((home / ".claude/settings.json").read_text(), claude)
            # Codex keeps its other keys and gains the lane authority guard on Bash and the lane session hook.
            lane = {"matcher": "^Bash$", "hooks": [{"type": "command", "timeout": 15, "onFailure": "block",
                                                    "command": lane_guard_command(home, "codex")}]}
            session = {"hooks": [{"type": "command", "timeout": 10, "command": lane_session_command(home, "codex")}]}
            self.assertEqual(json.loads((home / ".codex/hooks.json").read_text()),
                             {"hooks": {"PreToolUse": [mine, lane, foreground_advice_hooks(home, "codex")["PreToolUse"]],
                                        "SessionStart": [session]}, "keep": 1})
            self.assertFalse((home / ".pi/agent/skills/orchestration").exists())
            self.assertFalse((home / ".codex/skills/orchestration").exists())

    def test_mux_syncs_before_the_components_whose_hooks_run_its_guard(self) -> None:
        """The guard the harness hooks invoke (~/.local/lib/mux) is synced before the hooks are rewired to it."""
        from bootstrap_app.core import sync_order
        self.assertEqual(sync_order(["pi", "claude", "herdr", "orchestration", "mux", "codex"])[0], "mux")
        self.assertEqual(sync_order(["pi", "claude"]), ["pi", "claude"])
        for platform, names in MANIFEST["defaults"]["components"].items():
            for hooked in ("codex", "pi", "claude", "herdr", "orchestration"):
                self.assertLess(names.index("mux"), names.index(hooked), (platform, hooked))

    def test_shared_sync_dry_run_and_rollback(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=MANIFEST, dry_run=True)
            self.install(app, ["orchestration"])
            self.assertFalse(home.exists())
            for name in TARGETS:
                path = home / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(b"local old skill")
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=MANIFEST, dry_run=False)
            sync = app.sync_component
            def fail(name: str) -> None:
                if name == "git":
                    raise OSError("injected after shared skill sync")
                sync(name)
            app.sync_component = fail
            with self.assertRaises(OSError):
                self.install(app, ["orchestration", "git"])
            for name in TARGETS:
                self.assertEqual((home / name).read_bytes(), b"local old skill")

    def test_scope_questions_results_and_cleanup_are_explicit(self) -> None:
        text = " ".join(SKILL.read_text().split())
        # CLI/token anchors only (size budget lives in test_skill_sizes.py; procedures live in lane).
        for marker in ("HERDR_ENV", "REX_BLOCK", "`lane start", "`lane brief", "`lane send",
                       "`lane wait`", "`lane close", "`RESULT: done` or `RESULT: BLOCKED <reason>`"):
            self.assertIn(marker, text)
        # Stated once, in the root contract (test_root_contracts.py checks it there): English with lanes,
        # the profile's language with the user, declined is not approval.
        for contract_rule in ("is in English", "Answer the user in", "Declined or deferred"):
            self.assertNotIn(contract_rule, text)

    def test_codex_lane_guard_group_is_replaced_by_the_fail_closed_one(self) -> None:
        """The group main wrote before Codex 0.173's onFailure is replaced in place, never duplicated; other
        PreToolUse groups and keys stay."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            command = lane_guard_command(home, "codex")
            other = {"matcher": "^apply_patch$", "hooks": [{"type": "command", "command": "other-hook"}]}
            previous = {"matcher": "^Bash$", "hooks": [{"type": "command", "command": command, "timeout": 15}]}
            hooks = home / ".codex/hooks.json"
            hooks.parent.mkdir()
            hooks.write_text(json.dumps({"hooks": {"PreToolUse": [other, previous]}, "keep": 1}))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=MANIFEST, dry_run=False)
            for _ in range(2):
                self.install(app, ["orchestration"])
                groups = json.loads(hooks.read_text())["hooks"]["PreToolUse"]
                self.assertEqual(groups, [other, {**previous, "hooks": [{**previous["hooks"][0], "onFailure": "block"}]},
                                          foreground_advice_hooks(home, "codex")["PreToolUse"]])
            self.assertEqual(json.loads(hooks.read_text())["keep"], 1)

    def test_codex_gets_the_lane_session_hook_once_beside_other_session_start_hooks(self) -> None:
        """SessionStart gains the lane session group (mux/lib/lane_session.py) once; Herdr's and Engram's stay."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            herdr = {"hooks": [{"type": "command", "command": "bash herdr-agent-state.sh session"}]}
            hooks = home / ".codex/hooks.json"
            hooks.parent.mkdir()
            hooks.write_text(json.dumps({"hooks": {"SessionStart": [herdr]}}))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=MANIFEST, dry_run=False)
            for _ in range(2):
                self.install(app, ["orchestration"])
                groups = json.loads(hooks.read_text())["hooks"]["SessionStart"]
                self.assertEqual(groups, [herdr, {"hooks": [{"type": "command", "timeout": 10,
                                                             "command": lane_session_command(home, "codex")}]}])
            command = lane_session_command(home, "codex")
            self.assertTrue(command.startswith('[ -n "${LOOMATIC_LANE:-}" ]'),
                            "outside a lane: no python3 starts")
            self.assertTrue(command.endswith("exit 0"), "it records only: never a refusal")

    def test_stale_codex_overlay_cannot_reenable_native_agents(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            config = home / ".codex/config.toml"
            config.parent.mkdir()
            config.write_text(MANAGED_MARKER + "\n[features]\nmulti_agent=true\nmulti_agent_v2=true\n")
            overlay = config.with_name("config.local.toml")
            original = '[features]\nmulti_agent=true\nmulti_agent_v2=true\n[env]\nLOCAL_VALUE="keep"\n'
            overlay.write_text(original)
            render_codex_config(ROOT, home, preserve_unmanaged=True)
            rendered = tomllib.loads(config.read_text())
            self.assertIs(rendered["features"]["multi_agent"], False)
            self.assertIs(rendered["features"]["multi_agent_v2"], False)
            self.assertEqual(rendered["env"]["LOCAL_VALUE"], "keep")
            self.assertEqual(overlay.read_text(), original)

    def test_harness_baselines_are_root_only(self) -> None:
        pi = json.loads((ROOT / "pi/.pi/agent/settings.json").read_text())
        self.assertFalse(any("subagent" in str(item) for item in pi["packages"]))
        claude = json.loads((ROOT / "claude/.claude/settings.json").read_text())
        self.assertIn("Agent", claude["permissions"]["deny"])
        codex = tomllib.loads((ROOT / "codex/.codex/config.toml").read_text())
        self.assertIs(codex["features"]["multi_agent"], False)
        self.assertIs(codex["features"]["multi_agent_v2"], False)


if __name__ == "__main__":
    unittest.main()
