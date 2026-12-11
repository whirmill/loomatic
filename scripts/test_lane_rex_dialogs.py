#!/usr/bin/env python3
"""`lane` on Rex: startup dialogs and workspace trust (Claude, agy, Codex), agy's sign-in, and the trust a close forgets."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_rex import LaneRexTestCase  # noqa: E402


class LaneRexDialogTest(LaneRexTestCase):
    """Startup dialogs and workspace trust on Rex."""

    def test_claude_trust_dialog_is_answered_only_for_a_trusted_repository(self) -> None:
        subprocess.run(["git", "init", "-q", str(self.cwd)], check=True)
        subprocess.run(["git", "-C", str(self.cwd), "remote", "add", "origin", "git@github.com:o/r.git"], check=True)
        done = self.lane("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="trust")
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn("workspace-trust dialog, left unanswered", done.stderr)
        self.assertIn("lane read lane-t", done.stderr)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        trusted = self.tmp / "trusted"
        subprocess.run(["git", "init", "-q", str(trusted)], check=True)
        subprocess.run(["git", "-C", str(trusted), "remote", "add", "origin", "https://github.com/o/r"], check=True)
        config = self.tmp / "claude"
        config.mkdir()
        (config / ".claude.json").write_text(json.dumps({"projects": {str(trusted): {"hasTrustDialogAccepted": True}}}))
        done = self.lane("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="trust",
                         CLAUDE_CONFIG_DIR=str(config))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("workspace trust accepted", done.stdout)
        self.assertIn(["send-key", "-b", self.record("lane-u")["pane_id"], "up"], self.calls())
        self.assertIn("trusted", self.screen(self.record("lane-u")["pane_id"]))

    def agy_rule(self, trusted: bool) -> dict[str, str]:
        """The lane's repository (origin o/r) and a Claude config trusting a checkout of it, or of another."""
        subprocess.run(["git", "init", "-q", str(self.cwd)], check=True)
        subprocess.run(["git", "-C", str(self.cwd), "remote", "add", "origin", "git@github.com:o/r.git"], check=True)
        checkout = self.tmp / "trusted"
        subprocess.run(["git", "init", "-q", str(checkout)], check=True)
        subprocess.run(["git", "-C", str(checkout), "remote", "add", "origin",
                        "https://github.com/o/r" if trusted else "https://github.com/o/other"], check=True)
        config = self.tmp / "claude"
        config.mkdir()
        (config / ".claude.json").write_text(json.dumps({"projects": {str(checkout): {"hasTrustDialogAccepted": True}}}))
        return {"CLAUDE_CONFIG_DIR": str(config)}

    def agy_settings(self) -> Path:
        return self.home / ".gemini/antigravity-cli/settings.json"

    def test_agy_lane_is_trusted_for_its_session_only_under_the_claude_rule(self) -> None:
        # Default agent mode always; the trust only when this machine's Claude trusts the repository.
        env = self.agy_rule(trusted=False)
        done = self.lane("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_AGENT_MODE="agy-trust", **env)
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn("agy workspace trust not granted: no checkout with origin github.com/o/r is trusted", done.stdout)
        self.assertIn("Antigravity's workspace-trust dialog, left unanswered", done.stderr)
        argv = self.agent_env(self.record("lane-a")["pane_id"])["argv"]
        self.assertEqual(argv[:3], ["--dangerously-skip-permissions", "--settings", '{"agentMode":""}'])
        self.assertNotIn("--mode", argv)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertFalse(self.agy_settings().exists())

        # The same repository, now trusted by a checkout of it.
        shutil.rmtree(self.tmp / "claude")
        shutil.rmtree(self.tmp / "trusted")
        shutil.rmtree(self.cwd / ".git")
        env = self.agy_rule(trusted=True)
        done = self.lane("start", "lane-b", "--kind", "agy", "--cwd", str(self.cwd), "--share-cwd",
                         FAKE_AGENT_MODE="agy-trust", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-b"))
        self.assertIn("agy workspace trusted for this session only: this machine's Claude trusts", done.stdout)
        argv = self.agent_env(self.record("lane-b")["pane_id"])["argv"]
        settings = json.loads(argv[argv.index("--settings") + 1])
        self.assertEqual(settings["agentMode"], "")
        self.assertIn(os.path.realpath(self.cwd), settings["trustedWorkspaces"])
        self.assertIn("fake agy ready", self.screen(self.record("lane-b")["pane_id"]))
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertFalse(self.agy_settings().exists(), "session-only trust is never saved")
        self.assertEqual(self.record("lane-b")["agy_untrusted"], [os.path.realpath(self.cwd)])
        closed = self.lane("close", "lane-b")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("agy no longer trusts", closed.stdout)  # nothing was saved, nothing to forget

    def test_agy_dialog_is_answered_under_the_rule_and_close_forgets_only_what_agy_saved(self) -> None:
        env = self.agy_rule(trusted=True)
        real = os.path.realpath(self.cwd)
        self.agy_settings().parent.mkdir(parents=True)
        self.agy_settings().write_text(json.dumps({"model": "m", "permissions": {"allow": ["command(git)"]},
                                                   "trustedWorkspaces": ["/elsewhere"], "unknownKey": {"k": [1]}}))
        self.agy_settings().chmod(0o600)
        # An agy that does not take the session's trust for this path: its dialog comes, answered by the rule.
        done = self.lane("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_AGENT_MODE="agy-trust",
                         FAKE_AGY_IGNORE_SETTINGS="1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-a"))
        self.assertIn("workspace trust accepted: this machine's Claude trusts", done.stdout)
        block = self.record("lane-a")["pane_id"]
        self.assertEqual([call for call in self.calls() if call[0] == "send-key"], [["send-key", "-b", block, "enter"]])
        self.assertIn("trusted", self.screen(block))
        self.assertIn(real, json.loads(self.agy_settings().read_text())["trustedWorkspaces"])
        self.assertIs(self.record("lane-a")["startup_dialog"], True)  # the trust agy saves is the lane's doing
        closed = self.lane("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"agy no longer trusts {real}", closed.stdout)
        self.assertEqual(json.loads(self.agy_settings().read_text()),
                         {"model": "m", "permissions": {"allow": ["command(git)"]}, "trustedWorkspaces": ["/elsewhere"],
                          "unknownKey": {"k": [1]}})
        self.assertEqual(self.agy_settings().stat().st_mode & 0o777, 0o600)
        self.assertEqual([path.name for path in self.agy_settings().parent.iterdir()], ["settings.json"])

        # Trusted before the lane: kept at close.
        self.agy_settings().write_text(json.dumps({"trustedWorkspaces": [str(self.cwd), real]}))
        done = self.lane("start", "lane-b", "--kind", "agy", "--cwd", str(self.cwd), FAKE_AGENT_MODE="agy-trust",
                         FAKE_AGY_IGNORE_SETTINGS="1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("agy_untrusted", self.record("lane-b"))
        closed = self.lane("close", "lane-b")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("agy no longer trusts", closed.stdout)
        self.assertEqual(json.loads(self.agy_settings().read_text())["trustedWorkspaces"], [str(self.cwd), real])

    def test_agy_signing_in_at_startup_is_no_dialog_and_the_first_send_goes_through(self) -> None:
        # agy 1.5.25 reports blocked kind=auth "Sign in required" at every start, while its screen shows its
        # "Signing in..." spinner, until the next report (idle once signed in): start waits it out.
        env = self.agy_rule(trusted=True)
        done = self.lane("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), "--share-cwd",
                         FAKE_AGENT_MODE="agy-signin", FAKE_AGY_SIGNIN_S="2", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-a"))
        self.assertNotIn("dialog", done.stdout + done.stderr)
        block = self.record("lane-a")["pane_id"]
        self.assertIn("fake agy ready", self.screen(block))
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        sent = self.lane("send", "lane-a", "hello", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertNotIn("waiting on a dialog", sent.stdout + sent.stderr)
        self.assertIn("hello", (self.tmp / f"{block}.in").read_text())

    def test_a_signed_out_agy_exits_3_as_a_login_blocker_and_its_lane_stays(self) -> None:
        env = self.agy_rule(trusted=True)
        done = self.lane("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), "--share-cwd",
                         FAKE_AGENT_MODE="agy-signed-out", FAKE_AGY_SIGNIN_S="1", **env)
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn("agy is not signed in (auth: Sign in required) (login_required): a login blocker for the user",
                      done.stderr)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertIn("Sign in with Google", self.screen(self.record("lane-a")["pane_id"]))  # the lane stays

    def test_an_agy_lane_the_session_trust_took_through_forgets_no_trust_at_close(self) -> None:
        # No dialog at the start: agy saved nothing for the lane, so a trust the user gives by hand the main
        # checkout the lane shares while it runs stays at close, though agy did not trust it at the lane's start.
        env = self.agy_rule(trusted=True)
        real = os.path.realpath(self.cwd)
        done = self.lane("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), "--share-cwd",
                         FAKE_AGENT_MODE="agy-trust", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-a"))
        self.assertIn("agy workspace trusted for this session only", done.stdout)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertEqual(self.record("lane-a")["agy_untrusted"], [real])
        self.assertNotIn("startup_dialog", self.record("lane-a"))
        self.agy_settings().parent.mkdir(parents=True)
        by_hand = json.dumps({"trustedWorkspaces": ["/elsewhere", real], "other": 1})
        self.agy_settings().write_text(by_hand)
        closed = self.lane("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("agy no longer trusts", closed.stdout)
        self.assertNotIn("agy trust cleanup skipped", closed.stdout)
        self.assertEqual(self.agy_settings().read_text(), by_hand)

    def test_agy_dialog_without_the_rule_exits_3_unanswered(self) -> None:
        env = self.agy_rule(trusted=False)
        done = self.lane("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_AGENT_MODE="agy-trust",
                         FAKE_AGY_IGNORE_SETTINGS="1", **env)
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/o/r is trusted", done.stderr)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertFalse(self.agy_settings().exists())

    def codex_config(self) -> Path:
        return self.home / ".codex/config.toml"

    def test_codex_lane_is_trusted_for_its_session_only_under_the_claude_rule(self) -> None:
        # Codex 0.174 shows its folder-trust dialog under the lane's bypass flags (reported blocked);
        # the session's -c projects={...} avoids it, never saved, and only under the Claude trust rule.
        env = self.agy_rule(trusted=False)
        done = self.lane("start", "lane-a", "--kind", "codex", "--cwd", str(self.cwd), FAKE_AGENT_MODE="codex-folder",
                         **env)
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn("Codex folder trust not granted: no checkout with origin github.com/o/r is trusted", done.stdout)
        self.assertIn("Codex's workspace-trust dialog, left unanswered", done.stderr)
        argv = self.agent_env(self.record("lane-a")["pane_id"])["argv"]
        self.assertFalse(any(arg.startswith("projects=") for arg in argv))
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertFalse(self.codex_config().exists())

        shutil.rmtree(self.tmp / "claude")
        shutil.rmtree(self.tmp / "trusted")
        shutil.rmtree(self.cwd / ".git")
        env = self.agy_rule(trusted=True)
        done = self.lane("start", "lane-b", "--kind", "codex", "--cwd", str(self.cwd), "--share-cwd",
                         FAKE_AGENT_MODE="codex-folder", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-b"))
        self.assertIn("Codex folder trusted for this session only: this machine's Claude trusts", done.stdout)
        argv = self.agent_env(self.record("lane-b")["pane_id"])["argv"]
        override = argv[argv.index("-c") + 1]
        self.assertTrue(override.startswith("projects={"), argv)
        self.assertIn(json.dumps(os.path.realpath(self.cwd)) + '={trust_level="trusted"}', override)
        self.assertIn("fake codex ready", self.screen(self.record("lane-b")["pane_id"]))
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertFalse(self.codex_config().exists(), "session-only trust is never saved")
        self.assertEqual(self.record("lane-b")["codex_untrusted"], [os.path.realpath(self.cwd)])
        closed = self.lane("close", "lane-b")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("Codex no longer trusts", closed.stdout)  # nothing was saved, nothing to forget

    def test_codex_dialog_in_a_worktree_is_answered_under_the_rule_and_close_forgets_what_codex_saved(self) -> None:
        env = self.agy_rule(trusted=True)
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-C", str(self.cwd)]
        alone = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}  # no signing, no hooks
        subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "init"], check=True, env=alone)
        worktree = self.tmp / "project.wt"
        subprocess.run([*git, "worktree", "add", "-q", "-b", "wt", str(worktree)], check=True, env=alone)
        main, real = os.path.realpath(self.cwd), os.path.realpath(worktree)
        before = ('model = "m"\n\n[projects."/elsewhere"]\ntrust_level = "trusted"\n\n'
                  '# mine\n[mcp_servers.x]\ncommand = "x"\n')
        self.codex_config().parent.mkdir(parents=True)
        self.codex_config().write_text(before)
        self.codex_config().chmod(0o600)
        # A Codex that does not take the session's trust: its dialog comes, answered under the rule, and Codex
        # saves the trust for the repository root (the worktree's main checkout), as 0.174.0 does.
        done = self.lane("start", "lane-a", "--kind", "codex", "--cwd", str(worktree), FAKE_AGENT_MODE="codex-folder",
                         FAKE_CODEX_IGNORE_OVERRIDE="1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-a"))
        self.assertIn("workspace trust accepted: this machine's Claude trusts", done.stdout)
        block = self.record("lane-a")["pane_id"]
        self.assertEqual([call for call in self.calls() if call[0] == "send-key"], [["send-key", "-b", block, "enter"]])
        self.assertIn("trusted", self.screen(block))
        self.assertEqual(self.record("lane-a")["codex_untrusted"], [real, main])
        self.assertIs(self.record("lane-a")["startup_dialog"], True)  # the trust Codex saves is the lane's doing
        self.assertIn(f'[projects."{main}"]', self.codex_config().read_text())
        closed = self.lane("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"Codex no longer trusts {main}", closed.stdout)
        self.assertEqual(self.codex_config().read_text(), before)
        self.assertEqual(self.codex_config().stat().st_mode & 0o777, 0o600)

        # Trusted before the lane (Codex's saved root): no dialog, nothing recorded, kept at close.
        trusted = before + f'\n[projects."{main}"]\ntrust_level = "trusted"\n'
        self.codex_config().write_text(trusted)
        done = self.lane("start", "lane-b", "--kind", "codex", "--cwd", str(worktree), FAKE_AGENT_MODE="codex-folder",
                         FAKE_CODEX_IGNORE_OVERRIDE="1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-b"))
        self.assertEqual(self.record("lane-b")["codex_untrusted"], [real])
        closed = self.lane("close", "lane-b")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("Codex no longer trusts", closed.stdout)
        self.assertEqual(self.codex_config().read_text(), trusted)

    def test_a_codex_lane_the_session_trust_took_through_forgets_no_trust_at_close(self) -> None:
        # No dialog at the start: Codex saved nothing for the lane, so a trust the user gives the shared main
        # checkout by hand while the lane runs stays at close, though it had no entry at the lane's start.
        env = self.agy_rule(trusted=True)
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-C", str(self.cwd)]
        alone = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "init"], check=True, env=alone)
        worktree = self.tmp / "project.wt"
        subprocess.run([*git, "worktree", "add", "-q", "-b", "wt", str(worktree)], check=True, env=alone)
        main, real = os.path.realpath(self.cwd), os.path.realpath(worktree)
        done = self.lane("start", "lane-a", "--kind", "codex", "--cwd", str(worktree), FAKE_AGENT_MODE="codex-folder",
                         **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-a"))
        self.assertIn("Codex folder trusted for this session only", done.stdout)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertEqual(self.record("lane-a")["codex_untrusted"], [real, main])
        self.assertNotIn("startup_dialog", self.record("lane-a"))
        self.codex_config().parent.mkdir(parents=True)
        by_hand = f'[projects."{main}"]\ntrust_level = "trusted"\n'
        self.codex_config().write_text(by_hand)
        closed = self.lane("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("Codex no longer trusts", closed.stdout)
        self.assertNotIn("Codex trust cleanup skipped", closed.stdout)
        self.assertEqual(self.codex_config().read_text(), by_hand)

    def test_codex_dialog_without_the_rule_exits_3_unanswered(self) -> None:
        env = self.agy_rule(trusted=False)
        done = self.lane("start", "lane-a", "--kind", "codex", "--cwd", str(self.cwd), FAKE_AGENT_MODE="codex-folder",
                         FAKE_CODEX_IGNORE_OVERRIDE="1", **env)
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        # Answered by hand after the exit 3, its trust is the lane's doing: the close may forget it.
        self.assertIs(self.record("lane-a")["startup_dialog"], True)
        self.assertIn("left unanswered: no checkout with origin github.com/o/r is trusted", done.stderr)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertFalse(self.codex_config().exists())

    def test_a_codex_startup_dialog_is_reported_never_answered(self) -> None:
        done = self.lane("start", "lane-c", "--kind", "codex", "--cwd", str(self.cwd), FAKE_AGENT_MODE="codex-trust")
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr + self.start_evidence("lane-c"))
        self.assertIn("stopped on a dialog at startup", done.stderr)
        self.assertIn("lane read lane-c", done.stderr)
        self.assertFalse(any(call[0] == "send-key" for call in self.calls()))
        self.assertTrue((self.lanes / "lane-c.lane").exists(), "the lane stays for its coordinator")
        status = json.loads(self.lane("status", "--json").stdout)
        self.assertEqual(status[0]["state"], "blocked")


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
