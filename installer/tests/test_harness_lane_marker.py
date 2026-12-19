#!/usr/bin/env python3
"""The managed harness hooks read the lane marker: LOOMATIC_LANE, never the former DOTFILES_LANE (the lane session
hook records in a lane only, the root notifier runs for a root session only).

Hermetic: a temporary home, a python3 spy as the recorded interpreter; no real lane.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from gate_python import system_path
from fixture_tree import fixture_repo

ROOT = fixture_repo()  # never the checkout's trees (#228)


def clean_env(**extra: str) -> dict[str, str]:
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_", "HERDR_PANE_ID", "XDG_STATE_HOME",
                                  "REX_BLOCK"))}
    return {**env, **extra}


class HarnessLaneMarkerTests(unittest.TestCase):
    """Review of PR #160 (codex 2, gemini S2; PR-A2 folded in), after the rename: every installed harness hook (the
    lane session hook, the root notifier's gate, for Claude Code, Codex and Antigravity, and Codex's notify program)
    treats a session as a lane when LOOMATIC_LANE is set, whatever a former DOTFILES_LANE beside it says. Run end to
    end through sh, with a python3 spy as the recorded interpreter and the python3 on PATH. Mutation caught: any of
    them testing DOTFILES_LANE again, or LOOMATIC_LANE not at all (a lane is then a coordinator: no session recorded,
    its questions notified). Moved unchanged from the lane authority guard's suite, whose guard-hook case retired with the
    guard (#167)."""

    LANES = {"LOOMATIC_LANE": {"LOOMATIC_LANE": "lane-x"},
             "beside a former name": {"LOOMATIC_LANE": "lane-x", "DOTFILES_LANE": "lane-x"},
             "beside an empty former name": {"LOOMATIC_LANE": "lane-x", "DOTFILES_LANE": ""}}
    ROOTS = {"no name": {}, "empty": {"LOOMATIC_LANE": ""},
             "the former name only": {"LOOMATIC_LANE": "", "DOTFILES_LANE": "lane-x"}}

    def setUp(self) -> None:
        import harness_config
        self.hc = harness_config
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.spy_dir = self.base / "spy-bin"
        self.spy_dir.mkdir()
        self.log = self.base / "python-spy.log"
        self.spy = self.spy_dir / "python3"
        self.spy.write_text(f"#!/bin/sh\necho \"$*\" >> '{self.log}'\nexec '{sys.executable}' \"$@\"\n")
        self.spy.chmod(0o755)
        self.link(self.spy)
        for relative in (harness_config.LANE_SESSION, harness_config.NOTIFIER):  # stubs: they only show they ran
            (self.home / relative).parent.mkdir(parents=True, exist_ok=True)
            (self.home / relative).write_text("import sys\nsys.stdin.read()\nprint('{}')\n")
        config = self.base / "config/mux/notify.toml"
        config.parent.mkdir(parents=True)
        config.write_text("enabled = true\n")

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def link(self, target: Path) -> None:
        link = self.home / self.hc.HOOK_PYTHON
        link.parent.mkdir(parents=True, exist_ok=True)
        link.unlink(missing_ok=True)
        link.symlink_to(target)

    def run_sh(self, argv: list[str], payload: str, names: dict[str, str]) -> tuple[subprocess.CompletedProcess[str], bool]:
        """(result, whether python3 ran) of a hook command run as its harness runs it."""
        self.log.unlink(missing_ok=True)
        env = clean_env(HOME=str(self.home), XDG_CONFIG_HOME=str(self.base / "config"),
                        XDG_STATE_HOME=str(self.base / "state"), PATH=system_path(self.spy_dir), **names)
        result = subprocess.run(argv, input=payload, capture_output=True, text=True, env=env, timeout=60,
                                cwd=self.base, check=False)
        return result, self.log.exists()

    def payload(self, harness: str, command: str) -> str:
        if harness == "agy":
            return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command}},
                               "workspacePaths": [str(self.base)]})
        return json.dumps({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": str(self.base),
                           "tool_input": {"command": command}})

    def test_the_lane_session_hook_records_in_a_lane_only(self) -> None:
        for harness in ("codex", "agy"):
            command = ["sh", "-c", self.hc.lane_session_command(self.home, harness)]
            for label, names in {**self.LANES, **self.ROOTS}.items():
                with self.subTest(harness=harness, names=label):
                    result, ran = self.run_sh(command, "{}", names)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(ran, label in self.LANES)
                    if harness == "agy":
                        self.assertEqual(result.stdout.strip(), "{}")

    def test_the_root_notifier_runs_for_a_root_session_only(self) -> None:
        import tomllib
        notify = tomllib.loads((ROOT / "dotfiles/codex/.codex/config.toml").read_text())["notify"]
        commands = {"claude": ["sh", "-c", self.hc.notify_command(self.home, "claude")],
                    "agy": ["sh", "-c", self.hc.notify_command(self.home, "agy")],
                    "codex": [*notify, json.dumps({"type": "agent-turn-complete"})]}
        for harness, command in commands.items():
            for label, names in {**self.LANES, **self.ROOTS}.items():
                with self.subTest(harness=harness, names=label):
                    result, ran = self.run_sh(command, "{}", names)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(ran, label in self.ROOTS, "the notifier runs in a root session only")


    def test_the_loomux_binary_runs_the_hooks_before_the_former_python(self) -> None:
        # #310: with the loomux binary installed the hooks run it (its notifier and lane session entries), never the
        # former Python; the loomux notify.toml wins over the former one; a loomux that is no executable file falls
        # back to the Python (lane_marker_test.go's TestTheLoomuxBinaryRunsTheHooksBeforeTheFormerPython).
        import tomllib
        log = self.base / "loomux.log"
        binary = self.home / self.hc.LOOMUX
        binary.parent.mkdir(parents=True, exist_ok=True)
        binary.write_text(f"#!/bin/sh\necho \"$*\" >> '{log}'\ncat >/dev/null\nprintf '{{}}\\n'\n")
        binary.chmod(0o755)

        def ran() -> str:
            text = log.read_text().strip() if log.exists() else ""
            log.unlink(missing_ok=True)
            return text

        turn = json.dumps({"type": "agent-turn-complete"})
        notify = tomllib.loads((ROOT / "dotfiles/codex/.codex/config.toml").read_text())["notify"]
        commands = {"claude": ["sh", "-c", self.hc.notify_command(self.home, "claude")],
                    "agy": ["sh", "-c", self.hc.notify_command(self.home, "agy")],
                    "codex": [*notify, turn]}
        lane = self.LANES["LOOMATIC_LANE"]
        for harness, command in commands.items():
            with self.subTest(harness=harness):
                _, python = self.run_sh(command, "{}", {})
                self.assertEqual((ran(), python),
                                 (f"--as=loomux-notify hook {harness}" + (f" {turn}" if harness == "codex" else ""),
                                  False))
                _, python = self.run_sh(command, "{}", lane)
                self.assertEqual((ran(), python), ("", False), "no notifier runs in a lane")
        for harness in ("codex", "agy"):
            with self.subTest(harness=harness, hook="lane session"):
                result, python = self.run_sh(["sh", "-c", self.hc.lane_session_command(self.home, harness)], "{}", lane)
                self.assertEqual((ran(), python), (f"--as=lane-session {harness}", False))
                if harness == "agy":
                    self.assertEqual(result.stdout.strip(), "{}")
        # The loomux notify.toml, once there, decides: off here, though the former one says on.
        config = self.base / "config/loomux/notify.toml"
        config.parent.mkdir(parents=True)
        config.write_text("enabled = false\n")
        for harness, command in commands.items():
            with self.subTest(harness=harness, config="loomux off"):
                _, python = self.run_sh(command, "{}", {})
                self.assertEqual((ran(), python), ("", False))
        config.unlink()
        # A loomux that is no executable file: the former Python runs.
        binary.chmod(0o644)
        for harness, command in commands.items():
            with self.subTest(harness=harness, loomux="not executable"):
                _, python = self.run_sh(command, "{}", {})
                self.assertEqual((ran(), python), ("", True))


if __name__ == "__main__":
    unittest.main()
