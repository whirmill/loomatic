#!/usr/bin/env python3
"""Worktrunk component: shared config, idempotent hook merge beside Engram/Herdr, pin."""
from __future__ import annotations

import contextlib
import io
import json
import os
import tempfile
import tomllib
import unittest
from pathlib import Path

import engram_config
import worktrunk_config
from bootstrap import BootstrapApp, BootstrapError

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
HERDR = {"type": "command", "command": "bash '/fixture/herdr-agent-state.sh' session", "timeout": 10}
CLAUDE_ASYNC_EVENTS = {"UserPromptSubmit", "Notification", "Stop"}
CLAUDE_SYNC_EVENTS = {"SessionEnd", "PermissionRequest", "PreToolUse", "WorktreeCreate", "WorktreeRemove"}
CLAUDE_EVENTS = CLAUDE_ASYNC_EVENTS | CLAUDE_SYNC_EVENTS
CODEX_EVENTS = {"UserPromptSubmit", "PermissionRequest", "Stop", "SessionEnd"}


def commands(hooks: dict, event: str) -> list[str]:
    return [hook["command"] for group in hooks.get(event, []) for hook in group["hooks"]]


def wt_hooks(hooks: dict, event: str) -> list[dict]:
    return [hook for group in hooks.get(event, []) for hook in group["hooks"]
            if hook["command"] in (worktrunk_config.CLAUDE_MARKER, worktrunk_config.CLAUDE_HOOK)]


class WorktrunkBootstrapTests(unittest.TestCase):
    def install(self, home: Path, components: list[str], *, dry_run: bool = False) -> None:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=components, dependencies=[], skip_dependency_install=True, deps_only=False)

    def seed(self, home: Path) -> tuple[Path, Path]:
        claude = home / ".claude/settings.json"
        codex = home / ".codex/hooks.json"
        claude.parent.mkdir(parents=True)
        codex.parent.mkdir(parents=True)
        claude.write_text(json.dumps({"theme": "dark", "hooks": {
            "Stop": [{"hooks": [HERDR]}], "SessionStart": [{"hooks": [HERDR]}]}}))
        codex.write_text(json.dumps({"hooks": {"Stop": [{"hooks": [HERDR]}]}}))
        return claude, codex

    def test_component_is_default_and_pin_supports_the_claude_hook(self) -> None:
        for platform in ("darwin", "linux", "default"):
            defaults = MANIFEST["defaults"]["components"][platform]
            self.assertIn("worktrunk", defaults)
            # Hooks merge into files the harness components own; sync after them.
            for owner in ("codex", "claude", "engram-memory"):
                self.assertLess(defaults.index(owner), defaults.index("worktrunk"))
        installer = MANIFEST["dependencies"]["worktrunk"]["installers"]["default"]
        # `wt config plugins claude hook` first shipped in 0.81.0.
        self.assertEqual(installer["version"], "0.84.0")
        self.assertTrue(all("/v0.84.0/" in url for url in installer["urls"].values()))
        self.assertEqual(set(installer["sha256"]), set(installer["urls"].values()))
        self.assertTrue((REPO / worktrunk_config.CONFIG_SOURCE).is_file())

    def test_shared_config_template(self) -> None:
        config = tomllib.loads((REPO / worktrunk_config.CONFIG_SOURCE).read_text())
        self.assertEqual(config, {"worktree-path": "{{ repo_path }}/../{{ repo }}.{{ branch | sanitize }}"})

    def test_install_merges_hooks_beside_engram_and_herdr_and_repeats_cleanly(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            claude, codex = self.seed(home)
            self.install(home, ["engram-memory", "worktrunk"])
            settings = json.loads(claude.read_text())
            hooks = settings["hooks"]
            self.assertEqual(settings["theme"], "dark")
            self.assertTrue(CLAUDE_EVENTS <= set(hooks))
            self.assertEqual(commands(hooks, "Stop"), [HERDR["command"], worktrunk_config.CLAUDE_MARKER])
            self.assertEqual(commands(hooks, "SessionStart"),
                             [HERDR["command"], engram_config.hook_command(home, "claude")])
            for event in ("WorktreeCreate", "WorktreeRemove"):
                # Without `|| true`: a failed Worktrunk creation must not fall back to git.
                self.assertEqual(commands(hooks, event), [worktrunk_config.CLAUDE_HOOK])
            for event in CLAUDE_ASYNC_EVENTS:
                self.assertEqual([hook.get("async") for hook in wt_hooks(hooks, event)], [True])
            for event in CLAUDE_SYNC_EVENTS:
                self.assertTrue(all("async" not in hook for hook in wt_hooks(hooks, event)))
            self.assertEqual(hooks["PreToolUse"][0]["matcher"], "AskUserQuestion")
            codex_hooks = json.loads(codex.read_text())["hooks"]
            self.assertTrue(CODEX_EVENTS <= set(codex_hooks))
            self.assertEqual(commands(codex_hooks, "Stop"), [HERDR["command"], worktrunk_config.CODEX_WAITING])
            self.assertEqual(commands(codex_hooks, "UserPromptSubmit"), [worktrunk_config.CODEX_WORKING])
            self.assertEqual(commands(codex_hooks, "SessionEnd"), [worktrunk_config.CODEX_CLEAR])
            config = home / worktrunk_config.CONFIG_TARGET
            self.assertEqual(config.read_bytes(), (REPO / worktrunk_config.CONFIG_SOURCE).read_bytes())
            hydrate = home / worktrunk_config.HYDRATE_TARGET
            source = (REPO / worktrunk_config.HYDRATE_SOURCE).read_bytes()
            self.assertTrue(source.startswith(b"#!/usr/bin/env python3\n"))
            expected_shebang = b"#!" + os.fsencode(home / ".local/lib/loomatic/python3") + b"\n"
            self.assertEqual(hydrate.read_bytes(), expected_shebang + source.removeprefix(b"#!/usr/bin/env python3\n"))
            self.assertEqual(hydrate.stat().st_mode & 0o777, 0o755)
            self.assertEqual(claude.stat().st_mode & 0o777, 0o600)
            before = {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in worktrunk_config.paths(home)}
            self.install(home, ["engram-memory", "worktrunk"])
            self.assertEqual(before, {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in before})
            self.assertEqual(worktrunk_config.plan(REPO, home), [])

    def test_local_config_edit_is_backed_up_and_replaced(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            config = home / worktrunk_config.CONFIG_TARGET
            config.parent.mkdir(parents=True)
            config.write_text('worktree-path = ".worktrees/{{ branch }}"\n')
            self.install(home, ["worktrunk"])
            self.assertEqual(config.read_bytes(), (REPO / worktrunk_config.CONFIG_SOURCE).read_bytes())
            backups = list(home.glob(".local/state/loomatic/backups/*/**/config.toml"))
            self.assertEqual([path.read_text() for path in backups], ['worktree-path = ".worktrees/{{ branch }}"\n'])

    def test_invalid_hooks_and_symlinks_fail_before_writes(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            codex = home / ".codex/hooks.json"
            codex.parent.mkdir(parents=True)
            codex.write_text('{"hooks": []}')
            with self.assertRaises(BootstrapError):
                self.install(home, ["worktrunk"])
            self.assertEqual(codex.read_text(), '{"hooks": []}')
            self.assertFalse((home / worktrunk_config.CONFIG_TARGET).exists())
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            home.mkdir()
            outside = Path(raw).resolve() / "outside"
            outside.mkdir()
            (home / ".config").symlink_to(outside)
            with self.assertRaises(BootstrapError):
                self.install(home, ["worktrunk"])
            self.assertEqual(list(outside.iterdir()), [])

    def test_archive_upgrade_relinks_only_the_managed_command(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
            share = home / ".local/share/worktrunk"
            for version in ("0.80.0", "0.81.0"):
                binary = share / version / "pkg/wt"
                binary.parent.mkdir(parents=True)
                binary.write_text(f"#!/bin/sh\necho {version}\n")
            link = home / ".local/bin/wt"
            link.parent.mkdir(parents=True)
            link.symlink_to(share / "0.80.0/pkg/wt")
            install = dict(url="https://example.invalid/wt.tar.xz", name="worktrunk", version="0.81.0",
                           binary_path="pkg/wt", command="wt", ignore_detected_command=True)
            with contextlib.redirect_stdout(io.StringIO()):
                app.install_archive_release(**install)
            self.assertEqual(link.resolve(), (share / "0.81.0/pkg/wt").resolve())
            # A command the bootstrap does not own is never replaced.
            link.unlink()
            foreign = home / "elsewhere/wt"
            foreign.parent.mkdir()
            foreign.write_text("#!/bin/sh\n")
            link.symlink_to(foreign)
            with contextlib.redirect_stdout(io.StringIO()):
                app.install_archive_release(**install)
            self.assertEqual(link.resolve(), foreign.resolve())

    def test_claude_async_sync_split_and_upgrade_idempotency(self) -> None:
        self.assertEqual(CLAUDE_ASYNC_EVENTS & CLAUDE_SYNC_EVENTS, set())
        self.assertEqual(set(worktrunk_config.managed_hooks("claude")), CLAUDE_EVENTS)
        for event, group in worktrunk_config.managed_hooks("codex").items():
            for hook in group["hooks"]:
                self.assertNotIn("async", hook, f"Codex {event} hook must stay synchronous")

        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            claude = home / ".claude/settings.json"
            claude.parent.mkdir(parents=True)
            bash_guard = {"matcher": "^Bash$", "hooks": [{"type": "command", "command": "guard-bash", "timeout": 15}]}
            # Seed pre-upgrade synchronous Worktrunk hooks (plus a duplicate UserPromptSubmit) beside local hooks.
            legacy_hooks = {
                "UserPromptSubmit": [
                    {"hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]},
                    {"hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]},
                ],
                "Notification": [{"matcher": "", "hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]}],
                "PreToolUse": [
                    {"matcher": "AskUserQuestion", "hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]},
                    bash_guard,
                ],
                "PermissionRequest": [{"matcher": "", "hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]}],
                "Stop": [
                    {"hooks": [HERDR]},
                    {"hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]},
                ],
                "SessionEnd": [{"matcher": "", "hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_MARKER}]}],
                "WorktreeCreate": [{"hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_HOOK}]}],
                "WorktreeRemove": [{"hooks": [{"type": "command", "command": worktrunk_config.CLAUDE_HOOK}]}],
            }
            claude.write_text(json.dumps({"theme": "dark", "hooks": legacy_hooks}))

            self.install(home, ["worktrunk"])
            hooks = json.loads(claude.read_text())["hooks"]

            for event in CLAUDE_ASYNC_EVENTS:
                entries = wt_hooks(hooks, event)
                self.assertEqual(len(entries), 1, f"{event} must have exactly one Worktrunk hook after upgrade")
                self.assertIs(entries[0].get("async"), True, f"{event} Worktrunk hook must set async: true")
            for event in CLAUDE_SYNC_EVENTS:
                entries = wt_hooks(hooks, event)
                self.assertEqual(len(entries), 1, f"{event} must have exactly one Worktrunk hook after upgrade")
                self.assertNotIn("async", entries[0], f"{event} Worktrunk hook must stay synchronous")

            self.assertEqual(hooks["Notification"][0]["matcher"], "")
            self.assertEqual(commands(hooks, "Stop"), [HERDR["command"], worktrunk_config.CLAUDE_MARKER])
            self.assertEqual(hooks["Stop"][0], {"hooks": [HERDR]})
            self.assertEqual(hooks["PreToolUse"][1], bash_guard)

            before = (claude.read_bytes(), claude.stat().st_mtime_ns)
            self.install(home, ["worktrunk"])
            self.assertEqual(before, (claude.read_bytes(), claude.stat().st_mtime_ns))
            self.assertEqual(worktrunk_config.plan(REPO, home), [])

    def test_dry_run_writes_nothing(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            self.install(home, ["worktrunk"], dry_run=True)
            self.assertFalse(home.exists())


if __name__ == "__main__":
    unittest.main()
