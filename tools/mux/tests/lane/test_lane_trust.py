#!/usr/bin/env python3
"""lane's answers to a harness's workspace-trust dialog (Claude, agy, Codex) and the session trust of agy and Codex."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tomllib
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import temporary_directory  # noqa: E402
from test_lane_core import GIT_ENV, LifecycleTestCase, TOOL, lane_module, no_auto_prune  # noqa: E402


class LifecycleTrustTests(LifecycleTestCase):
    """Trust dialogs at start; close never edits what a harness saved (#159)."""

    def test_trust_dialog_is_accepted_when_the_coordinator_trusts_the_same_repository(self) -> None:
        main = self.trust_setup("https://github.com/owner/repo")
        result = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="trust")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.keys(), ["down", "enter"])  # to "Yes", seen there, confirmed
        self.assertTrue(json.loads(self.state.read_text()).get("trusted"))
        self.assertIn(f"workspace trust accepted: this machine's Claude trusts {main}, a checkout of the same "
                      f"repository (github.com/owner/repo) as {self.cwd.resolve()} on this machine", result.stdout)
        self.assertIn("started lane-t", result.stdout)
        self.assertNotIn("someone@example.com", result.stdout + result.stderr)
        self.assertNotIn("secret", result.stdout + result.stderr)

    def test_trust_dialog_is_left_alone_without_a_trusted_checkout_of_that_repository(self) -> None:
        self.trust_setup("git@github.com:owner/other.git")
        result = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="trust")
        self.assertEqual(result.returncode, 3)
        self.assertIn("stopped on a dialog at startup", result.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/owner/repo is trusted", result.stderr)
        self.assertEqual(self.keys(), [])

    def test_trust_dialog_without_an_origin_or_on_another_dialog_exits_3(self) -> None:
        self.trust_setup("https://github.com/owner/repo", lane_origin=None)
        result = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="trust")
        self.assertEqual(result.returncode, 3)
        self.assertIn("has no network origin remote", result.stderr)
        other = self.run_tool("start", "lane-o", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="dialog")
        self.assertEqual(other.returncode, 3)
        self.assertRegex(other.stderr, r"lane-o \(w1:p\d+\) stopped on a dialog at startup: read it in full")
        self.assertNotIn("trust", other.stderr)
        self.assertEqual(self.keys(), [])

    def test_trust_is_never_confirmed_unless_the_cursor_is_seen_on_yes(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        result = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="trust",
                               FAKE_STUCK="1")
        self.assertEqual(result.returncode, 3)
        self.assertIn("nothing was confirmed", result.stderr)
        self.assertEqual(self.keys(), ["down"])

    def test_another_dialog_after_the_trust_dialog_exits_3(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        result = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="trust",
                               FAKE_AFTER="blocked")
        self.assertEqual(result.returncode, 3)
        self.assertIn("workspace trust accepted", result.stderr)
        self.assertIn("(another one)", result.stderr)

    def test_agy_lane_is_trusted_for_its_session_only_under_the_claude_rule(self) -> None:
        # agy's Default agent mode always, and the lane's trust only under the Claude trust rule.
        self.trust_setup("git@github.com:owner/other.git")
        refused = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust")
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("agy workspace trust not granted: no checkout with origin github.com/owner/repo", refused.stdout)
        self.assertIn("Antigravity's workspace-trust dialog, left unanswered", refused.stderr)
        self.assertEqual(self.agy_start_args()[:3], ["--dangerously-skip-permissions", "--settings", '{"agentMode":""}'])
        self.assertEqual(self.keys(), [])
        self.assertFalse(self.agy_settings().exists())
        main = self.base / "main-checkout"  # now a checkout of the lane's repository
        subprocess.run(["git", "-C", str(main), "remote", "set-url", "origin", "https://github.com/owner/repo"],
                       check=True, env=GIT_ENV)
        result = self.run_tool("start", "lane-b", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"agy workspace trusted for this session only: this machine's Claude trusts {main}", result.stdout)
        args = self.agy_start_args()
        self.assertEqual(json.loads(args[args.index("--settings") + 1]),
                         {"agentMode": "", "trustedWorkspaces": [str(self.cwd.resolve())]})
        self.assertNotIn("--mode", args)
        self.assertEqual(self.keys(), [])
        self.assertFalse(self.agy_settings().exists(), "session-only trust is never saved")

    def test_agy_dialog_is_answered_under_the_rule_and_close_keeps_what_agy_saved(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        real = str(self.cwd.resolve())
        self.agy_settings().parent.mkdir(parents=True)
        before = json.dumps({"permissions": {"allow": ["command(git)"]}, "trustedWorkspaces": ["/elsewhere"],
                             "unknownKey": [1]})
        self.agy_settings().write_text(before)
        self.agy_settings().chmod(0o600)
        result = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                               FAKE_AGY_IGNORE_SETTINGS="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("workspace trust accepted: this machine's Claude trusts", result.stdout)
        self.assertEqual(self.keys(), ["enter"])  # "Yes" is agy's first option, already selected
        self.assertIn(real, json.loads(self.agy_settings().read_text())["trustedWorkspaces"])
        saved = self.agy_settings().read_text()
        self.assertNotIn("startup_dialog", json.loads((self.base / "xdg/lane/lane-a.lane").read_text()))
        closed = self.run_tool("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("no longer trusts", closed.stdout)
        self.assertEqual(self.agy_settings().read_text(), saved)  # close never edits agy's settings (#159)
        # Without the rule the same dialog is left alone: exit 3, nothing saved (the user removed the trust first).
        self.agy_settings().write_text(before)
        subprocess.run(["git", "-C", str(self.base / "main-checkout"), "remote", "set-url", "origin",
                        "git@github.com:owner/other.git"], check=True, env=GIT_ENV)
        refused = self.run_tool("start", "lane-b", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                                FAKE_AGY_IGNORE_SETTINGS="1")
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/owner/repo is trusted", refused.stderr)
        self.assertEqual(self.keys(), ["enter"])
        self.assertEqual(self.agy_settings().read_text(), before)

    def test_agy_dialog_with_its_cursor_on_no_is_moved_to_yes_then_confirmed(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        result = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                               FAKE_AGY_IGNORE_SETTINGS="1", FAKE_AGY_CURSOR="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.keys(), ["up", "enter"])  # to "Yes", seen there, confirmed
        self.assertIn(str(self.cwd.resolve()), json.loads(self.agy_settings().read_text())["trustedWorkspaces"])

    def test_codex_lane_is_trusted_for_its_session_only_under_the_claude_rule(self) -> None:
        # Codex 0.174's folder-trust dialog comes even under the lane's bypass flags; the session's
        # -c projects={...} avoids it, never saved, and only under the Claude trust rule.
        self.trust_setup("git@github.com:owner/other.git")
        refused = self.run_tool("start", "lane-a", "--kind", "codex", "--cwd", str(self.cwd), FAKE_START="codex-trust")
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("Codex folder trust not granted: no checkout with origin github.com/owner/repo", refused.stdout)
        self.assertIn("Codex's workspace-trust dialog, left unanswered", refused.stderr)
        self.assertFalse(any(arg.startswith("projects=") for arg in self.agy_start_args()))
        self.assertEqual(self.keys(), [])
        self.assertFalse(self.codex_config().exists())
        main = self.base / "main-checkout"  # now a checkout of the lane's repository
        subprocess.run(["git", "-C", str(main), "remote", "set-url", "origin", "https://github.com/owner/repo"],
                       check=True, env=GIT_ENV)
        result = self.run_tool("start", "lane-b", "--kind", "codex", "--cwd", str(self.cwd), "--model", "gpt-6-luna",
                               "--effort", "high", FAKE_START="codex-trust")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"Codex folder trusted for this session only: this machine's Claude trusts {main}", result.stdout)
        real = str(self.cwd.resolve())
        self.assertEqual(self.agy_start_args(), [
            "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust",
            "-c", f'projects={{{json.dumps(real)}={{trust_level="trusted"}}}}', "-m", "gpt-6-luna",
            "-c", "model_reasoning_effort=high"])
        self.assertEqual(self.keys(), [])
        self.assertFalse(self.codex_config().exists(), "session-only trust is never saved")
        closed = self.run_tool("close", "lane-b")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)

    def test_codex_dialog_is_answered_under_the_rule_and_close_keeps_what_codex_saved(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        real = str(self.cwd.resolve())
        self.codex_config().parent.mkdir(parents=True)
        before = ('# managed\nmodel = "gpt-5.6-terra"\n\n[projects."/elsewhere"]\ntrust_level = "trusted"\n\n'
                  '# my servers\n[mcp_servers.x]\ncommand = "x"\n')
        self.codex_config().write_text(before)
        self.codex_config().chmod(0o600)
        # A Codex that does not take the session's trust: its dialog comes, answered under the rule.
        result = self.run_tool("start", "lane-a", "--kind", "codex", "--cwd", str(self.cwd), FAKE_START="codex-trust",
                               FAKE_CODEX_IGNORE_OVERRIDE="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("workspace trust accepted: this machine's Claude trusts", result.stdout)
        self.assertEqual(self.keys(), ["enter"])  # "1. Trust and continue" is Codex's first option, already selected
        self.assertIn(f'[projects."{real}"]', self.codex_config().read_text())
        saved = self.codex_config().read_text()
        closed = self.run_tool("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("no longer trusts", closed.stdout)
        self.assertEqual(self.codex_config().read_text(), saved)  # close never edits Codex's config (#159)
        # Without the rule the same dialog is left alone: exit 3, nothing saved (the user removed the trust first).
        self.codex_config().write_text(before)
        subprocess.run(["git", "-C", str(self.base / "main-checkout"), "remote", "set-url", "origin",
                        "git@github.com:owner/other.git"], check=True, env=GIT_ENV)
        refused = self.run_tool("start", "lane-b", "--kind", "codex", "--cwd", str(self.cwd), FAKE_START="codex-trust",
                                FAKE_CODEX_IGNORE_OVERRIDE="1")
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/owner/repo is trusted", refused.stderr)
        self.assertEqual(self.keys(), ["enter"])
        self.assertEqual(self.codex_config().read_text(), before)



class AgyTrustTests(unittest.TestCase):
    """agy's session trust: a lane's paths in both forms, a peer's complete; agy's own dialog."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        patch = unittest.mock.patch.dict(os.environ, {"HOME": str(self.base / "home"),
                                                      "XDG_STATE_HOME": str(self.base / "xdg")})
        patch.start()
        self.addCleanup(patch.stop)
        self.trust = lane_module("trust")
        self.ctx = sys.modules["mux_lane.ctx"]
        self.settings = self.base / "home/.gemini/antigravity-cli/settings.json"
        self.settings.parent.mkdir(parents=True)

    def test_a_linked_lane_path_has_both_forms(self) -> None:
        real = self.base / "real-wt"
        real.mkdir()
        link = self.base / "link-wt"
        link.symlink_to(real)
        self.assertEqual(self.trust.lane_paths(str(link)), [str(link), str(real)])

    def test_a_peer_lane_is_trusted_as_given_and_as_the_peer_resolves_it(self) -> None:
        # --wt-branch may name the worktree by a linked path there.
        real = self.base / "real-wt"
        real.mkdir()
        link = self.base / "link-wt"
        link.symlink_to(real)
        done = subprocess.run([sys.executable, "-B", str(TOOL), "remote", "origin", "--protocol", "6",
                               "--cwd", str(link)], capture_output=True, text=True, timeout=30, env=os.environ)
        self.assertEqual(done.returncode, 0, done.stderr)
        answer = json.loads(done.stdout)
        self.assertEqual(answer["real"], str(real))
        self.ctx.MACHINE = {"label": "box2"}
        self.addCleanup(setattr, self.ctx, "MACHINE", None)
        with unittest.mock.patch.object(self.trust, "claude_trusted_checkout", return_value="/main"), \
                unittest.mock.patch.object(self.trust, "remote", return_value={"origin": "https://github.com/o/r",
                                                                               "real": str(real)}):
            paths, note = self.trust.agy_seed(str(link))
        self.assertEqual(paths, [str(link), str(real)])
        self.assertIn("agy workspace trusted for this session only", note)
        with unittest.mock.patch.object(self.trust, "claude_trusted_checkout", return_value="/main"), \
                unittest.mock.patch.object(self.trust, "remote", return_value={"origin": "https://github.com/o/r"}):
            self.assertEqual(self.trust.agy_seed(str(link))[0], [str(link)])  # a peer before this fix

    def test_only_agys_own_trust_dialog_matches(self) -> None:
        dialog = [" Accessing workspace:", " /wt", " Do you trust the contents of this project?",
                  " Antigravity CLI requires permission to read, edit, and execute files here.",
                  " > Yes, I trust this folder", "   No, exit", "   ↑/↓ Navigate · enter Confirm"]
        strip = [line.strip() for line in dialog]
        self.assertEqual(self.trust.trust_dialog(strip, "agy"), (4, 4))
        on_no = [*strip[:4], "Yes, I trust this folder", "> No, exit", strip[6]]
        self.assertEqual(self.trust.trust_dialog(on_no, "agy"), (5, 4))
        others = {
            "a login prompt": ["Sign in to Antigravity", "> Sign in with Google", "  Use an API key",
                               "↑/↓ Navigate · enter Confirm"],
            "a second cursor": [*strip[:4], "> Yes, I trust this folder", "> No, exit", strip[6]],
            "no question": [strip[0], strip[1], *strip[3:]],
            "no footer": strip[:6],
            "Claude's dialog": [strip[0], strip[1], "Is this a project you created or one you trust?",
                                "❯ Yes, I trust this folder", "  No, exit", "Enter to confirm · Esc to cancel"],
        }
        for what, lines in others.items():
            self.assertIsNone(self.trust.trust_dialog(lines, "agy"), what)


class CodexTrustTests(unittest.TestCase):
    """Codex's session trust: the session override's form; Codex's own dialog."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.config = self.base / "codex/config.toml"
        self.config.parent.mkdir(parents=True)
        patch = unittest.mock.patch.dict(os.environ, {"HOME": str(self.base / "home"), "CODEX_HOME": str(self.config.parent),
                                                      "XDG_STATE_HOME": str(self.base / "xdg")})
        patch.start()
        self.addCleanup(patch.stop)
        self.trust = lane_module("trust")

    def test_the_session_override_is_one_inline_table_that_codex_parses(self) -> None:
        # A dotted -c key splits on the path's own dots (live, Codex 0.174.0): the whole table instead.
        paths = ["/tmp/example-repo.fix-x", '/odd "quoted" \\ ä', "/del\x7fchar"]
        value = self.trust.codex_session_override(paths)
        self.assertTrue(value.startswith("projects={"))
        self.assertEqual(tomllib.loads(value), {"projects": {path: {"trust_level": "trusted"} for path in paths}})

    def test_only_codexs_own_trust_dialog_matches(self) -> None:
        dialog = ["Folder access", "/wt", "Note: You’re in a subdirectory of a Git project. Trusting will apply to the",
                  "repository root:", "/main", "Trust this folder? Codex can read, edit, and run files here, subject to your",
                  "decision will be saved.", "› 1. Trust and continue", "2. Back to Agent Command Center",
                  "enter continue · esc back · ⌃c quit"]
        self.assertEqual(self.trust.trust_dialog(dialog, "codex"), (7, 7))
        others = {
            "an older Codex dialog": ["> You are in /wt", "Do you trust the contents of this directory?",
                                      "› 1. Yes, continue", "2. No, quit"],
            "the prompt": ["› Ask Codex to do anything", "GPT-6-Luna high · /wt"],
            "no footer": dialog[:-1],
            "agy's dialog": ["Accessing workspace:", "/wt", "Do you trust the contents of this project?",
                             "> Yes, I trust this folder", "No, exit", "↑/↓ Navigate · enter Confirm"],
        }
        for what, lines in others.items():
            self.assertIsNone(self.trust.trust_dialog(lines, "codex"), what)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
