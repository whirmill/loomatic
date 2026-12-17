#!/usr/bin/env python3
"""A start-time quota failure and `lane reroute` (issue #221, stage 11 PR3).

A harness that comes up on its own quota or credit error before any prompt (Rex: its program status `error`, or its
error line on the screen it was called ready on; Herdr: its first screen): the start rolls back (no pane, no record,
the worktree kept), sets the route's marker (source start) and, in an auto plan, walks on to the chain's next entry
inside `lane start`, recording the skip as "startup quota error: ..."; a pinned or role-less start, or one with no
entry left, stops. After the first prompt nothing is automatic: `lane reroute` closes a lane whose last outcome is a
recorded quota failure (or with --reason), starts the same name on its role's next route with its cwd, worktree and
machine, and resends its brief's kickoff with a note (a writer runs `git status` first); it never moves a running lane.
The forwarded cases are in test_lane_forwarding.py (ForwardedRouteTests). Fakes only: no live multiplexer, harness,
provider or user state is touched.
"""
from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
import tempfile
import time
import types
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_coordination import FAKE_WT  # noqa: E402
from test_lane_core import TOOL, LifecycleTestCase, assignment, lane_module, no_auto_prune  # noqa: E402
from test_lane_fallback import ALLOWANCE, REVIEW  # noqa: E402
from test_lane_rex import LaneRexTestCase  # noqa: E402

# agy's banner, as captured live (quota.DETECTORS), with its compact reset time.
AGY_BANNER = ("⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in "
              "34h46m5s")
AGY_KEY = "agy/gemini-4-neon-high"
# Antigravity first, Codex second.
AGY_CODEX = ('[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n'
             '[[roles.review.routes]]\nkind = "codex"\nmodel = "gpt-6.1-sol"\n')
TASK = "## Objective\n\nDo the thing.\n\n## Acceptance\n\nIt is done.\n"
# Codex, Antigravity, then Codex on another model: a middle entry that rolls back.
CODEX_AGY_CODEX = ('[[roles.review.routes]]\nkind = "codex"\nmodel = "gpt-6.1-sol"\n\n'
                   '[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n'
                   '[[roles.review.routes]]\nkind = "codex"\nmodel = "gpt-6.1-terra"\n')


class StartupQuotaHerdrTests(LifecycleTestCase):
    """The start-time walk on Herdr's fake: `start_agent` reads the first screen once."""

    def setUp(self) -> None:
        super().setUp()
        self.table = self.routing(AGY_CODEX)

    def start(self, name: str, *flags: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", name, "--role", "review", "--cwd", str(self.cwd), *flags, **{**self.table, **env})

    def lane_record(self, name: str) -> dict:
        return json.loads((self.base / f"xdg/lane/{name}/.meta/lane.json").read_text())

    def markers(self) -> list[dict]:
        return json.loads(self.run_tool("quota", "--json", **self.table).stdout)

    def banner(self) -> dict[str, str]:
        return {"FAKE_SCREEN": "banner", "FAKE_BANNER": AGY_BANNER, "FAKE_BANNER_KIND": "agy"}

    def test_a_quota_banner_at_startup_rolls_back_marks_the_route_and_walks_on(self) -> None:
        result = self.start("rev-q", **self.banner())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"rev-q: {AGY_KEY} came up on a quota or credit error before any prompt: rolled back (no pane, "
                      f"no record): startup quota error: {AGY_KEY} reports Antigravity individual quota", result.stdout)
        [line] = [line for line in result.stdout.splitlines() if line.startswith("FALLBACK")]
        self.assertTrue(line.startswith("FALLBACK: role review: agy / gemini-4-neon-high -> route 2/2 codex / "
                                        "gpt-6.1-sol: skipped agy / gemini-4-neon-high (startup quota error: "
                                        f"{AGY_KEY} reports Antigravity individual quota (⚠ Individual quota "
                                        "reached."), line)
        self.assertEqual([("--kind agy" in call, "--kind codex" in call) for call in self.calls_of("agent start")],
                         [(True, False), (False, True)])
        self.assertEqual(self.calls_of("pane close"), ["herdr pane close w1:p2"])  # the first attempt's pane only
        self.assertEqual([pane.get("kind") for pane in self.panes()], [None, "codex"])
        record = self.lane_record("rev-q")
        self.assertEqual((record["kind"], record["route"]["index"]), ("codex", 2))
        [skip] = record["route"]["skipped"]
        self.assertTrue(skip["reason"].startswith(f"startup quota error: {AGY_KEY} reports Antigravity"), skip)
        [marker] = self.markers()
        self.assertEqual((marker["key"], marker["source"], marker["origin"], marker["lane"]),
                         (AGY_KEY, "start", "screen", "rev-q"))
        self.assertAlmostEqual(marker["until"], time.time() + 34 * 3600 + 46 * 60 + 5, delta=120)
        self.assertNotIn("in-flight", " ".join(path.name for path in (self.base / "xdg/lane").iterdir()))

    def test_a_pinned_or_role_less_start_on_a_startup_quota_banner_stops_rolled_back(self) -> None:
        for name, flags in (("rev-p", ("--route", "1")), ("rev-n", ("--no-fallback",)), ("rev-k", None)):
            with self.subTest(flags=flags):
                self.run_tool("quota", "clear", **self.table)
                if flags is None:
                    result = self.run_tool("start", name, "--kind", "agy", "--model", "gemini-4-neon-high", "--cwd",
                                           str(self.cwd), **self.banner())
                else:
                    result = self.start(name, *flags, **self.banner())
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(f"{name}: {AGY_KEY} came up on a quota or credit error before any prompt: rolled back "
                              "(no pane, no record)", result.stderr)
                self.assertNotIn("--kind codex", " ".join(self.calls_of("agent start")))
                self.assertFalse((self.base / f"xdg/lane/{name}/.meta/lane.json").exists())
                self.assertEqual([pane["pane_id"] for pane in self.panes()], ["w1:p1"])  # no leaked pane
                self.assertEqual([marker["key"] for marker in self.markers()], [AGY_KEY])

    def test_a_rolled_back_entry_prints_no_fallback_billing_or_route_line_of_its_own(self) -> None:
        # Entry 1 marked, entry 2 rolls back on its banner, entry 3 starts: one FALLBACK: line naming both skips and
        # the route taken, no line for entry 2 (#221 review: it was announced before its start rolled back).
        self.table = self.routing(CODEX_AGY_CODEX)
        self.assertEqual(self.run_tool("quota", "mark", "codex/gpt-6.1-sol", "--hours", "1", **self.table).returncode,
                         0)
        result = self.start("rev-m", "--share-cwd", **self.banner())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        [line] = [line for line in result.stdout.splitlines() if line.startswith("FALLBACK")]
        self.assertTrue(line.startswith("FALLBACK: role review: codex / gpt-6.1-sol -> route 3/3 codex / gpt-6.1-terra: "
                                        "skipped codex / gpt-6.1-sol (quota marker codex/gpt-6.1-sol until"), line)
        self.assertIn("; agy / gemini-4-neon-high (startup quota error: ", line)
        self.assertNotIn("role review route 2/3", result.stdout)
        self.assertIn("role review route 3/3: codex / gpt-6.1-terra", result.stdout)
        # The rollback's own line comes first, then the route taken, once.
        self.assertLess(result.stdout.index("rolled back (no pane, no record)"), result.stdout.index("FALLBACK:"))
        self.assertEqual(self.lane_record("rev-m")["route"]["index"], 3)
        # Pinned on entry 2, rolled back: nothing names a route taken.
        pinned = self.start("rev-n", "--route", "2", "--share-cwd", **self.banner())
        self.assertEqual(pinned.returncode, 1, pinned.stdout + pinned.stderr)
        self.assertNotIn("FALLBACK", pinned.stdout)
        self.assertNotIn("route 2/3", pinned.stdout)

    def test_no_entry_left_after_a_startup_quota_error_stops_naming_each(self) -> None:
        self.assertEqual(self.run_tool("quota", "mark", "codex/gpt-6.1-sol", "--hours", "1", **self.table).returncode, 0)
        result = self.start("rev-z", **self.banner())
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("role review: every route of its chain is skipped: agy / gemini-4-neon-high (startup quota "
                      f"error: {AGY_KEY} reports", result.stderr)
        self.assertIn("; codex / gpt-6.1-sol (quota marker codex/gpt-6.1-sol until", result.stderr)
        self.assertFalse((self.base / "xdg/lane/rev-z/.meta/lane.json").exists())
        self.assertEqual([pane["pane_id"] for pane in self.panes()], ["w1:p1"])

    def test_any_other_error_on_the_first_screen_leaves_the_lane_running(self) -> None:
        # Not a quota error of its harness (Codex's 401, another harness's banner): it starts as before, no marker.
        for name, env in (("rev-e", {"FAKE_SCREEN": "error"}), ("rev-b", {"FAKE_SCREEN": "banner",
                                                                           "FAKE_BANNER": AGY_BANNER})):
            with self.subTest(env=env):
                result = self.run_tool("start", name, "--kind", "codex", "--cwd", str(self.cwd), "--share-cwd", **env)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(self.lane_record(name)["kind"], "codex")
        self.assertEqual(self.markers(), [])


class RerouteHerdrTests(LifecycleTestCase):
    """`lane reroute` on Herdr's fake."""

    def setUp(self) -> None:
        super().setUp()
        self.table = self.routing(AGY_CODEX)

    def lane_cmd(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool(*args, **{**self.table, **env})

    def lane_record(self, name: str) -> dict:
        return json.loads((self.base / f"xdg/lane/{name}/.meta/lane.json").read_text())

    def briefed(self, name: str, *ownership: str, **env: str) -> dict:
        started = self.lane_cmd("start", name, "--role", "review", "--cwd", str(self.cwd), "--share-cwd", **env)
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        task = self.base / "task.md"
        task.write_text(TASK)
        brief = self.lane_cmd("brief", name, "--task", str(task), *ownership)
        self.assertEqual(brief.returncode, 0, brief.stdout + brief.stderr)
        return self.lane_record(name)

    def fail_on_quota(self, name: str) -> None:
        failed = self.lane_cmd("send", name, "go", "--foreground", FAKE_SCREEN="banner", FAKE_BANNER=AGY_BANNER)
        self.assertIn(f"QUOTA: {AGY_KEY} reports Antigravity individual quota", failed.stdout, failed.stderr)
        # The failed outcome names the exact command.
        self.assertIn(f"Recovery, never automatic: lane reroute {name} (it closes {name}, runs lane start {name} "
                      f"--role review --cwd {self.cwd.resolve()} walking the chain from route 2 on, and resends its existing "
                      "brief (", failed.stdout)

    def test_reroute_closes_restarts_on_the_next_route_and_resends_the_brief(self) -> None:
        before = self.briefed("rev-r", "--writes", "src", "--branch", "feat/x")
        self.assertIs(before.get("brief_writer"), True)
        self.fail_on_quota("rev-r")
        done = self.lane_cmd("reroute", "rev-r")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("rev-r: pane w1:p2 closed and released", done.stdout)
        self.assertIn("FALLBACK: role review: agy / gemini-4-neon-high -> route 2/2 codex / gpt-6.1-sol: skipped agy / "
                      f"gemini-4-neon-high (lane reroute: rev-r failed on route 1: {AGY_KEY}: ⚠ Individual quota "
                      "reached.", done.stdout)
        record = self.lane_record("rev-r")
        self.assertEqual((record["kind"], record["route"]["index"], os.path.realpath(record["cwd"])),
                         ("codex", 2, os.path.realpath(self.cwd)))  # the same directory (/private/var on macOS)
        self.assertEqual((record["brief"], record["brief_result"], record["brief_writer"]),
                         (before["brief"], before["brief_result"], True))
        prompt = self.calls_of("agent prompt rev-r")[-1]
        self.assertIn(f"Read and follow {before['brief']}. Write your whole result to {before['brief_result']};",
                      prompt)
        self.assertIn("The previous lane rev-r stopped on its route's quota or credit limit (agy/gemini-4-neon-high: "
                      "⚠ Individual quota reached.", prompt)
        self.assertIn("run `git status` first", prompt)
        self.assertIn("next: arm a wait on it: lane wait rev-r (Claude Code", done.stdout)
        # Its kickoff is the brief's (`send --brief`, #234 B9): the assignment record names the brief's result file.
        self.assertEqual(assignment(self.base / "xdg/lane", "rev-r")["result_path"], before["brief_result"])
        # Now on its chain's last entry: a second reroute is refused before anything is closed.
        again = self.lane_cmd("reroute", "rev-r", "--reason", "again")
        self.assertEqual(again.returncode, 1, again.stdout + again.stderr)
        self.assertIn("has no route after route 2/2", again.stderr)
        self.assertEqual(self.lane_record("rev-r")["generation"], record["generation"])
        self.assertEqual(len(self.calls_of("pane close")), 1)
        # A new brief is a new task: its kickoff carries no restart note.
        task = self.base / "task.md"
        self.assertEqual(self.lane_cmd("brief", "rev-r", "--task", str(task), "--read-only").returncode, 0)
        self.assertEqual(self.lane_cmd("send", "rev-r", "--brief", "--no-wait").returncode, 0)
        self.assertNotIn("The previous lane rev-r stopped", self.calls_of("agent prompt rev-r")[-1])

    def test_reroute_refuses_before_the_close_when_the_briefs_result_file_is_there(self) -> None:
        """#234 B9: the restart's kickoff waits on the brief's result file, which a wait judges by its content alone:
        one the stopped lane wrote already is refused before anything is closed, naming it."""
        before = self.briefed("rev-e", "--read-only")
        self.fail_on_quota("rev-e")
        Path(before["brief_result"]).write_text("partial\nRESULT: BLOCKED quota\n")
        done = self.lane_cmd("reroute", "rev-e")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn(f"its brief's result file {before['brief_result']} is there already", done.stderr)
        self.assertIn("nothing was done", done.stderr)
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.lane_record("rev-e")["generation"], before["generation"])

    def test_a_restart_stopped_on_a_startup_dialog_keeps_its_brief_and_says_what_to_send(self) -> None:
        before = self.briefed("rev-d", "--writes", "src", "--branch", "feat/x")
        self.fail_on_quota("rev-d")
        done = self.lane_cmd("reroute", "rev-d", FAKE_START="dialog")
        self.assertEqual(done.returncode, 3, done.stdout + done.stderr)
        self.assertIn("rev-d was closed and restarted on its role's next route, but stopped before any prompt: ",
                      done.stderr)
        self.assertNotIn("its restart failed", done.stderr)
        self.assertIn("then resend its brief with the restart note: lane send rev-d --brief", done.stderr)
        record = self.lane_record("rev-d")  # it runs, on the new route, with its brief
        self.assertEqual((record["kind"], record["route"]["index"]), ("codex", 2))
        self.assertEqual((record["brief"], record["brief_result"], record["brief_writer"]),
                         (before["brief"], before["brief_result"], True))
        self.assertEqual(self.calls_of("agent prompt rev-d"), self.calls_of("agent prompt rev-d")[:1])  # no kickoff

    def test_reroute_refuses_before_the_close_when_every_route_left_is_marked(self) -> None:
        before = self.briefed("rev-z", "--read-only")
        self.fail_on_quota("rev-z")
        self.assertEqual(self.lane_cmd("quota", "mark", "codex/gpt-6.1-sol", "--hours", "1").returncode, 0)
        refused = self.lane_cmd("reroute", "rev-z")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("rev-z: every route of role review after route 1 has a quota marker: codex / gpt-6.1-sol (quota "
                      "marker codex/gpt-6.1-sol until", refused.stderr)
        self.assertIn("nothing was done", refused.stderr)
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.lane_record("rev-z")["generation"], before["generation"])

    def test_a_read_only_lane_gets_no_git_status_and_route_n_takes_that_entry(self) -> None:
        self.briefed("rev-o", "--read-only")
        self.fail_on_quota("rev-o")
        done = self.lane_cmd("reroute", "rev-o", "--route", "2")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("-> route 2/2 codex / gpt-6.1-sol: --route 2", done.stdout)
        prompt = self.calls_of("agent prompt rev-o")[-1]
        self.assertIn("The previous lane rev-o stopped on its route's quota or credit limit", prompt)
        self.assertNotIn("git status", prompt)

    def test_reroute_refuses_without_a_quota_failure_a_role_or_on_a_working_lane(self) -> None:
        self.briefed("rev-n", "--read-only")
        refused = self.lane_cmd("reroute", "rev-n")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("rev-n: its last outcome is no recorded quota or credit failure", refused.stderr)
        self.assertIn("pass --reason TEXT", refused.stderr)
        working = self.lane_cmd("start", "rev-w", "--role", "review", "--cwd", str(self.cwd), "--share-cwd",
                           FAKE_STATUS="working")
        self.assertEqual(working.returncode, 0, working.stdout + working.stderr)
        busy = self.lane_cmd("reroute", "rev-w", "--reason", "by hand")
        self.assertEqual(busy.returncode, 1, busy.stdout + busy.stderr)
        self.assertIn("rev-w is working: lane reroute never moves a running lane", busy.stderr)
        plain = self.lane_cmd("start", "rev-k", "--kind", "codex", "--cwd", str(self.cwd), "--share-cwd")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        unrouted = self.lane_cmd("reroute", "rev-k", "--reason", "by hand")
        self.assertEqual(unrouted.returncode, 1)
        self.assertIn("rev-k was started without --role", unrouted.stderr)
        missing = self.lane_cmd("reroute", "rev-x", "--reason", "by hand")
        self.assertEqual(missing.returncode, 1)
        self.assertIn("rev-x: no lane of that name is recorded here", missing.stderr)
        self.assertEqual(self.calls_of("pane close"), [])
        for name in ("rev-n", "rev-w", "rev-k"):
            self.assertTrue((self.base / f"xdg/lane/{name}/.meta/lane.json").exists(), name)
        # --reason stands in for the recorded failure.
        forced = self.lane_cmd("reroute", "rev-n", "--reason", "its provider said so on its screen")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("(lane reroute: rev-n failed on route 1: its provider said so on its screen)", forced.stdout)
        self.assertEqual(self.lane_record("rev-n")["kind"], "codex")


class RerouteEngineTests(unittest.TestCase):
    """`lane reroute` in process, its collaborators stubbed: what the restart inherits from the close."""

    def test_the_restart_runs_on_the_launchers_backend_never_the_closed_records(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            cli = lane_module("cli", XDG_STATE_HOME=tmp)
            modules = {name: sys.modules[f"mux_lane.{name}"]
                       for name in ("api", "closing", "ctx", "forwarding", "rerouting", "routing", "starting")}
            ctx, seen = modules["ctx"], []

            def close(_args: argparse.Namespace) -> int:
                ctx.BACKEND = "rex"  # what closing.close_lane leaves behind (use_record of a Rex record)
                return 0

            def start_main(_args: argparse.Namespace, _parser: argparse.ArgumentParser) -> int:
                seen.append(ctx.BACKEND)
                return 5

            record = {"pane_id": "w1:p2", "role": "review", "cwd": tmp}
            failure = {"ev": "failed", "line": "limit", "quota": {"key": "agy/gemini-4-neon-high"}}
            with unittest.mock.patch.object(modules["forwarding"], "checked_lane", return_value=None), \
                    unittest.mock.patch.object(modules["rerouting"], "start_record", return_value=record), \
                    unittest.mock.patch.object(modules["rerouting"], "quota_failure", return_value=failure), \
                    unittest.mock.patch.object(modules["routing"], "plan",
                                               return_value=types.SimpleNamespace(mode="pinned")), \
                    unittest.mock.patch.object(modules["api"], "start_role", return_value=None), \
                    unittest.mock.patch.object(modules["starting"], "depth_refusal", return_value=None), \
                    unittest.mock.patch.object(modules["api"], "lane_agent", return_value=(None, "idle", None)), \
                    unittest.mock.patch.object(modules["closing"], "close", close), \
                    unittest.mock.patch.object(cli, "start_main", start_main), \
                    unittest.mock.patch.object(ctx, "BACKEND", None):
                code = modules["rerouting"].reroute(argparse.Namespace(lane="rev-b", route=2, reason=None),
                                                    cli.build_parser())
        self.assertEqual((code, seen), (5, [None]))

    def test_quota_help_names_every_marker_source(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:  # a clean environment: no user state, no pane variables
            env = {"PATH": os.environ["PATH"], "HOME": tmp, "XDG_STATE_HOME": tmp, "XDG_CONFIG_HOME": tmp}
            shown = subprocess.run([sys.executable, str(TOOL), "quota", "--help"], capture_output=True, text=True,
                                   timeout=30, env=env)
        self.assertEqual(shown.returncode, 0, shown.stderr)
        flat = " ".join(shown.stdout.split())
        self.assertIn("`quota` lists each marker's source (wait, watch, start or mark; structured or screen)", flat)


class StartupQuotaRexTests(LaneRexTestCase):
    """The start-time walk on Rex's fake: an `error` report is no readiness, and the screen it was called ready on is
    checked; then `lane reroute` on Rex."""

    def setUp(self) -> None:
        super().setUp()
        (self.home / ".config/mux").mkdir(parents=True)
        (self.home / ".config/mux/routing.toml").write_text(REVIEW)  # pi first, agy second

    def markers(self) -> list[dict]:
        return [json.loads(path.read_text()) for path in sorted((self.lanes / ".quota").glob("*.json"))]

    def lane_blocks(self) -> list[str]:
        return [block for block, data in self.rex_state()["blocks"].items() if data.get("label") != "coordinator"]

    def test_a_structured_quota_error_at_startup_rolls_back_keeps_the_worktree_and_walks_on(self) -> None:
        (self.bin / "wt").write_text(FAKE_WT)
        (self.bin / "wt").chmod(0o755)
        repo = self.tmp / "repo"
        subprocess.run(["git", "init", "-q", str(repo)], check=True)
        tree = self.tmp / "wt-feat-x"
        done = self.lane("start", "rev-x", "--role", "review", "--cwd", str(repo), "--wt-branch", "feat/x",
                         FAKE_AGENT_MODE="idle", FAKE_AGENT_MODE_PI="start-error", FAKE_START_TEXT=ALLOWANCE,
                         FAKE_WT_DIR=str(self.tmp), FAKE_LOG=str(self.tmp / "wt.log"))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("rev-x"))
        self.assertIn("rev-x: pi/google-ai-ultra/gemini-4-neon came up on a quota or credit error before any prompt: "
                      f"rolled back (no pane, no record; its worktree {tree} is kept)", done.stdout)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "
                      "gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (startup quota error: "
                      "pi/google-ai-ultra/gemini-4-neon reports Google AI Ultra allowance", done.stdout)
        record = self.record("rev-x")
        self.assertEqual((record["kind"], record["cwd"], record["branch"], record["route"]["index"]),
                         ("agy", str(tree), "feat/x", 2))
        self.assertTrue(tree.is_dir())
        self.assertEqual(self.lane_blocks(), [record["pane_id"]])  # the rolled-back block is gone
        [marker] = self.markers()
        self.assertEqual((marker["key"], marker["source"], marker["origin"]),
                         ("pi/google-ai-ultra/gemini-4-neon", "start", "structured"))
        self.assertAlmostEqual(marker["until"], time.time() + 5 * 3600 + 18 * 60, delta=120)

    def test_a_silent_harness_on_its_quota_banner_pinned_stops_rolled_back(self) -> None:
        done = self.lane("start", "rev-y", "--role", "review", "--route", "2", "--cwd", str(self.cwd),
                         FAKE_AGENT_MODE="idle", FAKE_AGENT_MODE_AGY="start-banner", FAKE_START_TEXT=AGY_BANNER)
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn(f"rev-y: {AGY_KEY} came up on a quota or credit error before any prompt: rolled back (no pane, "
                      "no record)", done.stderr)
        self.assertFalse((self.lanes / "rev-y/.meta/lane.json").exists())
        self.assertNotIn("FALLBACK", done.stdout)  # nothing runs on route 2: no line names it taken
        self.assertEqual(self.lane_blocks(), [])
        [marker] = self.markers()
        self.assertEqual((marker["key"], marker["source"], marker["origin"]), (AGY_KEY, "start", "screen"))
        self.assertAlmostEqual(marker["until"], time.time() + 34 * 3600 + 46 * 60 + 5, delta=120)

    def test_a_metered_entry_rolled_back_at_startup_prints_no_billing_line(self) -> None:
        # Its billing: line comes once the lane runs on it (#221 review: it came before the rollback).
        (self.home / ".config/mux/routing.toml").write_text(
            '[billing]\nmetered = "listed"\n[[billing.listed]]\nrole = "review"\nprovider = "openrouter-alt"\n'
            'model = "vendor/model-a"\n\n[[roles.review.routes]]\nkind = "pi"\nmodel = "openrouter-alt/vendor/model-a"\n'
            '\n[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n')
        done = self.lane("start", "rev-m", "--role", "review", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle",
                         FAKE_AGENT_MODE_PI="start-error", FAKE_START_TEXT=ALLOWANCE)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("rev-m"))
        self.assertIn("rev-m: pi/openrouter-alt/vendor/model-a came up on a quota or credit error before any prompt: "
                      "rolled back", done.stdout)
        self.assertNotIn("billing:", done.stdout)
        [line] = [line for line in done.stdout.splitlines() if line.startswith("FALLBACK")]
        self.assertIn("-> route 2/2 agy / gemini-4-neon-high: skipped pi / openrouter-alt/vendor/model-a (startup "
                      "quota error: ", line)
        self.assertEqual(self.record("rev-m")["kind"], "agy")

    def test_reroute_on_rex_restarts_a_failed_lane_on_its_next_route_with_its_brief(self) -> None:
        started = self.lane("start", "rev-p", "--role", "review", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr + self.start_evidence("rev-p"))
        old = self.record("rev-p")
        task = self.tmp / "task.md"
        task.write_text(TASK)
        brief = self.lane("brief", "rev-p", "--task", str(task), "--read-only")
        self.assertEqual(brief.returncode, 0, brief.stdout + brief.stderr)
        result = self.record("rev-p")["brief_result"]
        self.name_result("rev-p", Path(result))
        failed = self.lane("send", "rev-p", f"error:{ALLOWANCE}", "--timeout-min", "1")
        self.assertIn("Recovery, never automatic: lane reroute rev-p (", failed.stdout, failed.stderr)
        done = self.lane("reroute", "rev-p", FAKE_AGENT_MODE="idle")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("rev-p"))
        record = self.record("rev-p")
        self.assertEqual((record["kind"], record["route"]["index"]), ("agy", 2))
        self.assertNotIn(old["pane_id"], self.rex_state()["blocks"])
        self.assertTrue(self.wait_until(lambda: "The previous lane rev-p stopped on its route's quota"
                                        in self.screen(record["pane_id"])), self.screen(record["pane_id"]))
        self.assertIn("> You are a delegated root", self.screen(record["pane_id"]))
        self.assertNotIn("git status", self.screen(record["pane_id"]))


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
