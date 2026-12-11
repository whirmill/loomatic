#!/usr/bin/env python3
"""herdr-lane's answers to a harness's workspace-trust dialog (Claude, agy, Codex) and the trust a close forgets."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import threading
import tomllib
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import temporary_directory  # noqa: E402
from test_herdr_lane import GIT_ENV, LifecycleTestCase, ROOT, TOOL, git_repo, lane_module, no_auto_prune  # noqa: E402


class LifecycleTrustTests(LifecycleTestCase):
    """Trust dialogs at start, and what close forgets."""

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

    def test_agy_dialog_is_answered_under_the_rule_and_close_forgets_only_what_agy_saved(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        real = str(self.cwd.resolve())
        self.agy_settings().parent.mkdir(parents=True)
        self.agy_settings().write_text(json.dumps({"permissions": {"allow": ["command(git)"]},
                                                   "trustedWorkspaces": ["/elsewhere"], "unknownKey": [1]}))
        self.agy_settings().chmod(0o600)
        result = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                               FAKE_AGY_IGNORE_SETTINGS="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("workspace trust accepted: this machine's Claude trusts", result.stdout)
        self.assertEqual(self.keys(), ["enter"])  # "Yes" is agy's first option, already selected
        self.assertIn(real, json.loads(self.agy_settings().read_text())["trustedWorkspaces"])
        # the trust agy saved is the lane's doing: the close may forget it
        self.assertIs(json.loads((self.base / "xdg/herdr-lane/lane-a.lane").read_text())["startup_dialog"], True)
        closed = self.run_tool("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"agy no longer trusts {real}", closed.stdout)
        self.assertEqual(json.loads(self.agy_settings().read_text()),
                         {"permissions": {"allow": ["command(git)"]}, "trustedWorkspaces": ["/elsewhere"],
                          "unknownKey": [1]})
        self.assertEqual(self.agy_settings().stat().st_mode & 0o777, 0o600)
        # Without the rule the same dialog is left alone: exit 3, nothing saved.
        subprocess.run(["git", "-C", str(self.base / "main-checkout"), "remote", "set-url", "origin",
                        "git@github.com:owner/other.git"], check=True, env=GIT_ENV)
        refused = self.run_tool("start", "lane-b", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                                FAKE_AGY_IGNORE_SETTINGS="1")
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/owner/repo is trusted", refused.stderr)
        self.assertEqual(self.keys(), ["enter"])
        self.assertEqual(json.loads(self.agy_settings().read_text())["trustedWorkspaces"], ["/elsewhere"])

    def test_an_agy_lane_the_session_trust_took_through_forgets_no_trust_at_close(self) -> None:
        # No dialog at the start: agy saved nothing for the lane, so a trust the user gives the main checkout the
        # lane runs in by hand while it runs stays at close, though agy did not trust it at the lane's start.
        self.trust_setup("https://github.com/owner/repo")
        real = str(self.cwd.resolve())
        result = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("workspace trust accepted", result.stdout)
        self.assertEqual(self.keys(), [])
        record = json.loads((self.base / "xdg/herdr-lane/lane-a.lane").read_text())
        self.assertIn(real, record["agy_untrusted"])
        self.assertNotIn("startup_dialog", record)
        self.agy_settings().parent.mkdir(parents=True)
        by_hand = json.dumps({"trustedWorkspaces": ["/elsewhere", real], "other": 1})
        self.agy_settings().write_text(by_hand)
        closed = self.run_tool("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("agy no longer trusts", closed.stdout)
        self.assertNotIn("agy trust cleanup skipped", closed.stdout)
        self.assertEqual(self.agy_settings().read_text(), by_hand)

    def test_agy_dialog_with_its_cursor_on_no_is_moved_to_yes_then_confirmed(self) -> None:
        self.trust_setup("https://github.com/owner/repo")
        result = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                               FAKE_AGY_IGNORE_SETTINGS="1", FAKE_AGY_CURSOR="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.keys(), ["up", "enter"])  # to "Yes", seen there, confirmed
        self.assertIn(str(self.cwd.resolve()), json.loads(self.agy_settings().read_text())["trustedWorkspaces"])

    def test_agy_trust_cleanup_that_fails_never_undoes_the_close(self) -> None:
        # After the pane is gone the cleanup is best effort; the close still completes.
        self.trust_setup("https://github.com/owner/repo")
        real = str(self.cwd.resolve())
        self.agy_settings().parent.mkdir(parents=True)
        self.agy_settings().write_text(json.dumps({"trustedWorkspaces": ["/elsewhere"]}))
        result = self.run_tool("start", "lane-a", "--kind", "agy", "--cwd", str(self.cwd), FAKE_START="agy-trust",
                               FAKE_AGY_IGNORE_SETTINGS="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        saved = self.agy_settings().read_text()
        self.assertIn(real, json.loads(saved)["trustedWorkspaces"])
        self.agy_settings().parent.chmod(0o500)  # no scratch file can be made there
        try:
            closed = self.run_tool("close", "lane-a")
        finally:
            self.agy_settings().parent.chmod(0o755)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-a: pane w1:p2 closed and released", closed.stdout)
        self.assertIn("agy trust cleanup skipped (PermissionError", closed.stdout)
        self.assertIn(f"remove {real} from trustedWorkspaces in {self.agy_settings()}", closed.stdout)
        self.assertFalse((self.base / "xdg/herdr-lane/lane-a.lane").exists(), "the close's bookkeeping ran")
        self.assertEqual(self.agy_settings().read_text(), saved)
        self.assertEqual(sorted(path.name for path in self.agy_settings().parent.iterdir()), ["settings.json"])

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
        self.assertEqual(self.record("lane-b")["codex_untrusted"], [real])
        closed = self.run_tool("close", "lane-b")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("Codex no longer trusts", closed.stdout)  # nothing was saved, nothing to forget

    def test_codex_dialog_is_answered_under_the_rule_and_close_forgets_only_what_codex_saved(self) -> None:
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
        closed = self.run_tool("close", "lane-a")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"Codex no longer trusts {real}", closed.stdout)
        self.assertEqual(self.codex_config().read_text(), before)
        self.assertEqual(self.codex_config().stat().st_mode & 0o777, 0o600)
        self.assertEqual(sorted(path.name for path in self.codex_config().parent.iterdir()), ["config.toml"])
        # Without the rule the same dialog is left alone: exit 3, nothing saved.
        subprocess.run(["git", "-C", str(self.base / "main-checkout"), "remote", "set-url", "origin",
                        "git@github.com:owner/other.git"], check=True, env=GIT_ENV)
        refused = self.run_tool("start", "lane-b", "--kind", "codex", "--cwd", str(self.cwd), FAKE_START="codex-trust",
                                FAKE_CODEX_IGNORE_OVERRIDE="1")
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/owner/repo is trusted", refused.stderr)
        self.assertEqual(self.keys(), ["enter"])
        self.assertEqual(self.codex_config().read_text(), before)



class AgyTrustTests(unittest.TestCase):
    """agy's trusted workspaces: the close-side cleanup is serialised,
    best effort and fail safe; the start side records nothing it could not see; a peer's paths are complete."""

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

    def write(self, data: object) -> None:
        self.settings.write_text(json.dumps(data, ensure_ascii=False), encoding="utf-8")

    def saved(self) -> dict:
        return json.loads(self.settings.read_text(encoding="utf-8"))

    def leftovers(self) -> list[str]:
        return sorted(path.name for path in self.settings.parent.iterdir())

    def test_forget_removes_only_the_given_paths_keeping_keys_mode_and_non_ascii_entries(self) -> None:
        self.write({"model": "m", "trustedWorkspaces": ["/keep/é", "/wt/ä", "/wt/ä", 7], "other": {"k": "ü"}})
        self.settings.chmod(0o600)
        self.assertEqual(self.trust.agy_forget(["/wt/ä", "/absent"]), (["/wt/ä"], ""))  # a duplicate, once
        self.assertEqual(self.saved(), {"model": "m", "trustedWorkspaces": ["/keep/é", 7], "other": {"k": "ü"}})
        self.assertEqual(self.settings.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.leftovers(), ["settings.json"])
        self.assertEqual(self.trust.agy_forget(["/wt/ä"]), ([], ""))  # nothing left to remove
        self.settings.unlink()
        self.assertEqual(self.trust.agy_forget(["/wt/ä"]), ([], ""))  # no settings file

    def test_forget_writes_utf8_under_an_ascii_locale(self) -> None:
        self.write({"trustedWorkspaces": ["/keep/é", "/wt/ä"]})
        script = ("import json, sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.trust import agy_forget\nprint(json.dumps(agy_forget(['/wt/\\u00e4'])))\n")
        env = {**os.environ, "LC_ALL": "C", "LANG": "C", "PYTHONUTF8": "0", "PYTHONCOERCECLOCALE": "0",
               "PYTHONIOENCODING": "ascii"}
        done = subprocess.run([sys.executable, "-B", "-c", script, str(ROOT / "mux/lib")], env=env,
                              capture_output=True, text=True, timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(json.loads(done.stdout), [["/wt/ä"], ""])
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep/é"]})

    def test_forget_failures_are_reported_never_raised_and_leave_no_scratch(self) -> None:
        self.write({"trustedWorkspaces": ["/keep", "/wt"]})
        before = self.settings.read_text()
        with unittest.mock.patch.object(self.trust.tempfile, "mkstemp", side_effect=OSError(28, "No space left")):
            self.assertEqual(self.trust.agy_forget(["/wt"]), ([], "OSError: [Errno 28] No space left"))
        with unittest.mock.patch.object(self.trust.os, "replace", side_effect=PermissionError(13, "denied")):
            self.assertEqual(self.trust.agy_forget(["/wt"]), ([], "PermissionError: [Errno 13] denied"))
        encode = UnicodeEncodeError("ascii", "ä", 0, 1, "ordinal not in range(128)")
        with unittest.mock.patch.object(self.trust, "_forget_once", side_effect=encode):
            removed, problem = self.trust.agy_forget(["/wt"])
        self.assertEqual(removed, [])
        self.assertTrue(problem.startswith("UnicodeEncodeError: "), problem)
        self.assertEqual(self.settings.read_text(), before)
        self.assertEqual(self.leftovers(), ["settings.json"])
        for corrupt in (b"{not json", b"\xff\xfe{}", b""):  # unparseable, not UTF-8, truncated
            self.settings.write_bytes(corrupt)
            self.assertEqual(self.trust.agy_forget(["/wt"]), ([], "its settings are not valid UTF-8 JSON"))
            self.assertEqual(self.settings.read_bytes(), corrupt)
        self.write(["/wt"])  # not an object: nothing of the lane's to find
        self.assertEqual(self.trust.agy_forget(["/wt"]), ([], ""))

    def test_release_never_raises_and_says_what_to_remove_by_hand(self) -> None:
        record = {"kind": "agy", "agy_untrusted": ["/wt", "/private/wt"], "startup_dialog": True}
        with unittest.mock.patch.object(self.trust, "agy_forget", side_effect=RuntimeError("boom")):
            note = self.trust.agy_release(record)
        self.assertEqual(note, f"; agy trust cleanup skipped (RuntimeError: boom): remove /wt, /private/wt from "
                               f"trustedWorkspaces in {self.settings} if agy saved it")
        self.write({"trustedWorkspaces": ["/wt", "/wt", "/keep"]})
        self.assertEqual(self.trust.agy_release(record), "; agy no longer trusts /wt")  # duplicates said once
        self.assertEqual(self.trust.agy_release({"kind": "claude", "agy_untrusted": ["/keep"]}), "")
        self.assertEqual(self.trust.agy_release({"kind": "agy", "agy_untrusted": "/keep", "startup_dialog": True}), "")
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep"]})

    def test_release_forgets_nothing_after_a_start_without_a_dialog(self) -> None:
        # agy saves a trust only when its dialog is answered: without one at the start (or in a record from before
        # start noted it), a trust added meanwhile is not the lane's.
        self.write({"trustedWorkspaces": ["/main", "/keep"]})
        before = self.settings.read_text()
        record = {"kind": "agy", "agy_untrusted": ["/main"]}
        self.assertEqual(self.trust.trust_release(record), "")
        self.assertEqual(self.trust.trust_release({**record, "startup_dialog": False}), "")
        self.assertEqual(self.trust.trust_release({**record, "startup_dialog": "true"}), "")
        self.assertEqual(self.settings.read_text(), before)
        self.assertEqual(self.trust.trust_release({**record, "startup_dialog": True}), "; agy no longer trusts /main")
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep"]})

    def test_a_change_agy_makes_during_the_update_is_read_again_once(self) -> None:
        self.write({"trustedWorkspaces": ["/keep", "/wt"]})
        real = tempfile.mkstemp
        calls = []

        def agy_writes(*args, **kwargs):  # agy saves another answer between the read and the replace
            calls.append(1)
            self.write({"trustedWorkspaces": ["/keep", "/wt", f"/new{len(calls)}"]})
            return real(*args, **kwargs)

        with unittest.mock.patch.object(self.trust.tempfile, "mkstemp", side_effect=agy_writes):
            self.assertEqual(self.trust.agy_forget(["/wt"]), ([], "agy rewrote its settings during the update, twice"))
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep", "/wt", "/new2"]})  # agy's write stands
        self.assertEqual(self.leftovers(), ["settings.json"])
        calls.clear()
        once = [True]

        def agy_writes_once(*args, **kwargs):
            if once.pop() if once else False:
                self.write({"trustedWorkspaces": ["/keep", "/wt", "/new"], "added": 1})
            return real(*args, **kwargs)

        self.write({"trustedWorkspaces": ["/keep", "/wt"]})
        with unittest.mock.patch.object(self.trust.tempfile, "mkstemp", side_effect=agy_writes_once):
            self.assertEqual(self.trust.agy_forget(["/wt"]), (["/wt"], ""))
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep", "/new"], "added": 1})

    def test_concurrent_closers_take_turns_and_never_resurrect_an_entry(self) -> None:
        # Closer A holds the lock between its read and its replace; B waits for it.
        self.write({"trustedWorkspaces": ["/keep", "/wt/a", "/wt/b"]})
        real = tempfile.mkstemp
        paused, go = threading.Event(), threading.Event()

        def first_pauses(*args, **kwargs):
            if threading.current_thread().name == "closer-a":
                paused.set()
                go.wait(10)
            return real(*args, **kwargs)

        answers = {}

        def close(name: str, path: str) -> None:
            answers[name] = self.trust.agy_forget([path])

        with unittest.mock.patch.object(self.trust.tempfile, "mkstemp", side_effect=first_pauses):
            a = threading.Thread(target=close, args=("a", "/wt/a"), name="closer-a")
            a.start()
            self.assertTrue(paused.wait(10))
            b = threading.Thread(target=close, args=("b", "/wt/b"), name="closer-b")
            b.start()
            b.join(0.5)
            self.assertTrue(b.is_alive(), "B read nothing while A held the lock")
            go.set()
            a.join(10)
            b.join(10)
        self.assertEqual(answers, {"a": (["/wt/a"], ""), "b": (["/wt/b"], "")})
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep"]})
        # Across processes, all at once: every removal lands.
        paths = [f"/wt/{n}" for n in range(8)]
        self.write({"trustedWorkspaces": ["/keep", *paths]})
        script = ("import json, sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
                  "from mux_lane.trust import agy_forget\nprint(json.dumps(agy_forget([sys.argv[2]])))\n")
        closers = [subprocess.Popen([sys.executable, "-B", "-c", script, str(ROOT / "mux/lib"), path],
                                    stdout=subprocess.PIPE, text=True) for path in paths]
        outputs = [json.loads(closer.communicate(timeout=60)[0]) for closer in closers]
        self.assertEqual(outputs, [[[path], ""] for path in paths])
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep"]})
        self.assertTrue((self.base / "xdg/herdr-lane/.claims/.agy-settings.lock").exists())

    def test_a_lock_held_past_its_bound_skips_the_update(self) -> None:
        self.write({"trustedWorkspaces": ["/wt"]})
        with unittest.mock.patch.object(self.trust, "AGY_LOCK_S", 0.2), self.trust.agy_settings_locked() as held:
            self.assertTrue(held)
            answer = []
            other = threading.Thread(target=lambda: answer.append(self.trust.agy_forget(["/wt"])))
            other.start()
            other.join(10)
        self.assertEqual(answer, [([], "another close held the agy settings lock for over 0.2 s")])
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/wt"]})

    def test_settings_unreadable_at_start_record_nothing_close_could_remove(self) -> None:
        # Fail safe; only a missing file or key means "not trusted yet".
        cwd = str(self.base)
        self.assertEqual(self.trust.agy_untrusted(cwd), [cwd])  # no settings file yet
        self.write({"model": "m"})
        self.assertEqual(self.trust.agy_untrusted(cwd), [cwd])  # no trustedWorkspaces yet
        for unknown in ("{not json", "", "[]", '{"trustedWorkspaces": "x"}'):
            self.settings.write_text(unknown)
            self.assertEqual(self.trust.agy_untrusted(cwd), [], unknown)
        self.settings.write_bytes(b'{"trustedWorkspaces": ["\xff"]}')
        self.assertEqual(self.trust.agy_untrusted(cwd), [])
        self.settings.chmod(0o000)
        try:
            self.assertEqual(self.trust.agy_untrusted(cwd), [])
        finally:
            self.settings.chmod(0o600)
        # A pre-existing trust start could not see stays at close.
        self.write({"trustedWorkspaces": [cwd]})
        self.assertEqual(self.trust.agy_release({"kind": "agy"}), "")
        self.assertEqual(self.saved(), {"trustedWorkspaces": [cwd]})

    def test_a_linked_lane_path_is_noted_and_forgotten_in_both_forms(self) -> None:
        real = self.base / "real-wt"
        real.mkdir()
        link = self.base / "link-wt"
        link.symlink_to(real)
        self.assertEqual(self.trust.lane_paths(str(link)), [str(link), str(real)])
        self.write({"trustedWorkspaces": [str(real)]})
        self.assertEqual(self.trust.agy_untrusted(str(link)), [str(link)])
        self.write({"trustedWorkspaces": ["/keep", str(link), str(real)]})
        self.assertEqual(self.trust.agy_forget([str(link), str(real)]), ([str(link), str(real)], ""))
        self.assertEqual(self.saved(), {"trustedWorkspaces": ["/keep"]})

    def test_a_peer_lane_is_trusted_as_given_and_as_the_peer_resolves_it(self) -> None:
        # --wt-branch may name the worktree by a linked path there.
        real = self.base / "real-wt"
        real.mkdir()
        link = self.base / "link-wt"
        link.symlink_to(real)
        done = subprocess.run([sys.executable, "-B", str(TOOL), "remote", "origin", "--protocol", "5",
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
    """Codex's saved project trust: the session override's form, what a lane records at its start,
    and the close-side removal of only the [projects] tables Codex added, the rest of config.toml byte for byte."""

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

    def test_untrusted_lists_the_paths_without_an_entry_and_nothing_when_unreadable(self) -> None:
        main = git_repo(self.base / "main", "https://github.com/o/r")
        self.assertEqual(self.trust.codex_untrusted(str(main)), [str(main)])  # no config yet
        self.config.write_text(f'[projects."{main}"]\ntrust_level = "untrusted"\n')
        self.assertEqual(self.trust.codex_untrusted(str(main)), [])  # an entry, whatever its level: not the lane's
        self.config.write_text("[projects\nbroken")
        self.assertEqual(self.trust.codex_untrusted(str(main)), [])  # unknown: never remove what was not seen absent
        sub = main / "sub"
        sub.mkdir()
        self.config.write_text("")
        self.assertEqual(self.trust.codex_untrusted(str(sub)), [str(sub), str(main)])  # Codex saves the root

    def test_forget_removes_only_whole_trust_tables_keeping_every_other_line(self) -> None:
        text = ('# managed\nmodel = "m"\n\n[projects."/keep"]\ntrust_level = "trusted"\n\n'
                '[projects."/wt/ä.x"]\ntrust_level = "trusted"\n\n# my servers\n[mcp_servers.x]\ncommand = "x"\n'
                '\n[projects.\'/lit\']\ntrust_level = "trusted"\n')
        self.config.write_text(text, encoding="utf-8")
        self.config.chmod(0o600)
        self.assertEqual(self.trust.codex_forget(["/wt/ä.x", "/lit", "/absent"]), (["/wt/ä.x", "/lit"], ""))
        self.assertEqual(self.config.read_text(encoding="utf-8"),
                         '# managed\nmodel = "m"\n\n[projects."/keep"]\ntrust_level = "trusted"\n\n'
                         '# my servers\n[mcp_servers.x]\ncommand = "x"\n')
        self.assertEqual(self.config.stat().st_mode & 0o777, 0o600)
        self.assertEqual(sorted(path.name for path in self.config.parent.iterdir()), ["config.toml"])
        self.assertEqual(self.trust.codex_forget(["/wt/ä.x"]), ([], ""))  # nothing left to remove
        self.config.unlink()
        self.assertEqual(self.trust.codex_forget(["/wt/ä.x"]), ([], ""))  # no config

    def test_forget_never_removes_a_subtable_of_a_lane_path(self) -> None:
        text = '[projects."/wt".sub]\ntrust_level = "trusted"\n'
        self.config.write_text(text)
        self.assertEqual(self.trust.codex_forget(["/wt"])[0], [])
        self.assertEqual(self.config.read_text(), text)

    def test_forget_leaves_an_entry_it_did_not_write_and_reports_why(self) -> None:
        cases = {
            "more keys": '[projects."/wt"]\ntrust_level = "trusted"\nnote = "mine"\n',
            "an inline table": 'projects = { "/wt" = { trust_level = "trusted" } }\n',
            "dotted keys": '[projects]\n"/wt".trust_level = "trusted"\n',
            "not TOML": '[projects."/wt"\n',
        }
        for what, text in cases.items():
            self.config.write_text(text)
            removed, problem = self.trust.codex_forget(["/wt"])
            self.assertEqual(removed, [], what)
            self.assertTrue(problem, what)
            self.assertEqual(self.config.read_text(), text, what)

    def test_release_is_best_effort_and_names_what_to_remove_by_hand(self) -> None:
        self.config.write_text('[projects."/wt"]\ntrust_level = "trusted"\n')
        record = {"kind": "codex", "codex_untrusted": ["/wt"], "startup_dialog": True}
        with unittest.mock.patch.object(self.trust, "_codex_forget_once", side_effect=PermissionError("denied")):
            note = self.trust.trust_release(record)
        self.assertIn("Codex trust cleanup skipped (PermissionError: denied)", note)
        self.assertIn(f"remove the [projects] entries of /wt from {self.config}", note)
        self.assertEqual(self.trust.trust_release(record), "; Codex no longer trusts /wt")
        self.assertEqual(self.trust.trust_release({"kind": "claude", "codex_untrusted": ["/wt"]}), "")

    def test_forget_reports_a_lane_entry_that_is_no_table_beside_one_it_removed(self) -> None:
        # A standalone table for one lane path, an inline or dotted entry for another: the first goes, and the
        # second is named, not left silently.
        table = '[projects."/wt"]\ntrust_level = "trusted"\n'
        for what, other in (("inline", '[projects]\n"/a" = { trust_level = "trusted" }\n'),
                            ("dotted", 'projects."/a".trust_level = "trusted"\n')):
            with self.subTest(what):
                text = other + "\n" + table
                self.config.write_text(text)
                removed, problem = self.trust.codex_forget(["/wt", "/a"])
                self.assertEqual(removed, ["/wt"])
                self.assertEqual(problem, "its entry for /a is not a table of its own")
                self.assertNotIn('"/wt"', self.config.read_text())
                self.assertIn('"/a"', self.config.read_text())
                note = self.trust.trust_release({"kind": "codex", "codex_untrusted": ["/a"], "startup_dialog": True})
                self.assertIn("Codex trust cleanup skipped (its entry for /a is not a table of its own): remove the "
                              "[projects] entries of /a", note)

    def test_forget_leaves_an_empty_table_of_a_lane_path(self) -> None:
        text = '[projects."/wt"]\n\n[projects."/keep"]\ntrust_level = "trusted"\n'
        self.config.write_text(text)
        self.assertEqual(self.trust.codex_forget(["/wt"]), ([], "its entry for /wt holds no trust_level"))
        self.assertEqual(self.config.read_text(), text)

    def test_release_forgets_nothing_after_a_start_without_a_dialog(self) -> None:
        # Codex saves a trust only when its dialog is answered: without one at the start, a trust added
        # meanwhile (by hand, to the shared main checkout) is not the lane's.
        text = '[projects."/main"]\ntrust_level = "trusted"\n'
        self.config.write_text(text)
        record = {"kind": "codex", "codex_untrusted": ["/wt", "/main"]}
        self.assertEqual(self.trust.trust_release(record), "")
        self.assertEqual(self.trust.trust_release({**record, "startup_dialog": False}), "")
        self.assertEqual(self.config.read_text(), text)
        self.assertEqual(self.trust.trust_release({**record, "startup_dialog": True}), "; Codex no longer trusts /main")
        self.assertEqual(self.config.read_text(), "")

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
