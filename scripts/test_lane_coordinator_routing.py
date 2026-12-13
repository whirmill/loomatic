#!/usr/bin/env python3
"""Issue #128: starting a coordinator lane with explicit harness flags when routing.toml lacks [roles.coordinator].

Pins:
- With a routing table lacking [roles.coordinator], `lane start <name> --role coordinator --kind K --model M
  --effort E` starts a coordinator lane whose record carries role=coordinator, orchestrate=true, depth=1 and the
  explicit kind/model/effort (on both Herdr and Rex), and grants live sub-coordinator orchestration.
- With [roles.coordinator] present in routing.toml, existing behavior is unchanged: the route is used, matching
  --kind with explicit --model/--effort pins the primary, and an explicit --kind differing from the route is still
  refused even when --model and --effort are also passed.
- Without [roles.coordinator] and without explicit flags, start is refused cleanly with an error naming both ways
  (adding [roles.coordinator], or passing --kind/--model/--effort with --role coordinator).
- Other roles (e.g. writer, ops) without a route in routing.toml remain refused even when explicit
  --kind/--model/--effort are passed.
"""
from __future__ import annotations

import sys
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_core import TOOL, LifecycleTestCase, lane_events, no_auto_prune  # noqa: E402
from test_lane_rex import CALLER, LaneRexTestCase  # noqa: E402
from test_lane_sub_coordinator import (  # noqa: E402
    COORDINATOR_ROUTES,
    clean_lane_env,
    herdr_pane_pid_wrapper,
    run_in_herdr_pane,
    wrap_executable,
)

REVIEW_ONLY_ROUTES = """[roles.review]
kind = "agy"
model = "gemini-4-neon-high"
"""


def assert_missing_coordinator_route_error(test: unittest.TestCase, stderr: str) -> None:
    """Error for missing [roles.coordinator] without explicit flags must name both ways."""
    test.assertIn("[roles.coordinator]", stderr)
    test.assertRegex(stderr, r"(?i)\badd\b")
    for flag in ("--kind", "--model", "--effort"):
        test.assertIn(flag, stderr)
    test.assertRegex(stderr, r"--role[ =]coordinator")


class HerdrCoordinatorExplicitRouteTests(LifecycleTestCase):
    """Coordinator explicit-flag routing on Herdr (issue #128)."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)

    def test_coordinator_without_route_starts_with_explicit_flags_while_other_roles_stay_refused(self) -> None:
        env = self.routing(REVIEW_ONLY_ROUTES)
        # Other roles missing from routing.toml stay refused even when explicit --kind/--model/--effort are passed.
        for role, name, kind, model, effort in (
            ("writer", "writer-no-route", "claude", "claude-opus-5-5", "high"),
            ("ops", "ops-no-route", "codex", "gpt-6.1-sol", "medium"),
        ):
            refused = self.run_tool(
                "start", name, "--role", role, "--kind", kind, "--model", model, "--effort", effort,
                "--cwd", str(self.cwd), **env,
            )
            self.assertNotEqual(refused.returncode, 0, f"{role}: {refused.stdout + refused.stderr}")
            self.assertIn(f"has no [roles.{role}]", refused.stderr)
            self.assertEqual(self.calls_of("tab create"), [], role)
            self.assertFalse((self.base / f"xdg/lane/{name}.lane").exists(), role)

        # Coordinator without [roles.coordinator] starts with explicit --kind/--model/--effort and keeps the grant.
        cases = (
            ("sub-claude", "claude", "claude-opus-5-5", "high", "--model claude-opus-5-5 --effort high"),
            ("sub-codex", "codex", "gpt-6.1-sol", "medium", "-m gpt-6.1-sol -c model_reasoning_effort=medium"),
        )
        for name, kind, model, effort, expected_tail in cases:
            started = self.run_tool(
                "start", name, "--role", "coordinator", "--kind", kind, "--model", model, "--effort", effort,
                "--cwd", str(self.cwd), **env,
            )
            self.assertEqual(started.returncode, 0, f"{kind}: {started.stdout + started.stderr}")
            rec = self.record(name)
            self.assertEqual(rec.get("role"), "coordinator", rec)
            self.assertIs(rec.get("orchestrate"), True, rec)
            self.assertEqual(rec.get("depth"), 1, rec)
            self.assertIsNone(rec.get("parent"), rec)
            self.assertEqual((rec.get("kind"), rec.get("model"), rec.get("effort")), (kind, model, effort), rec)
            start_call = self.calls_of("agent start")[-1]
            self.assertIn(f"--kind {kind}", start_call)
            self.assertTrue(start_call.endswith(expected_tail), start_call)
            start_events = [ev for ev in lane_events(self.base / "xdg/lane", name) if ev.get("ev") == "start"]
            self.assertTrue(start_events, name)
            self.assertEqual((start_events[-1].get("role"), start_events[-1].get("kind"),
                              start_events[-1].get("model")), ("coordinator", kind, model))

    def test_coordinator_with_route_unchanged_and_mismatched_kind_only_allowed_without_route(self) -> None:
        with_route = self.routing(COORDINATOR_ROUTES)

        # With [roles.coordinator] present: route is used as today.
        routed = self.run_tool("start", "sub-routed", "--role", "coordinator", "--cwd", str(self.cwd), **with_route)
        self.assertEqual(routed.returncode, 0, routed.stdout + routed.stderr)
        self.assertIn(f"role coordinator: claude / claude-opus-5-5 / high (from {with_route['XDG_CONFIG_HOME']}/mux/routing.toml)",
                      routed.stdout)
        routed_rec = self.record("sub-routed")
        self.assertEqual((routed_rec.get("role"), routed_rec.get("orchestrate"), routed_rec.get("depth"),
                          routed_rec.get("kind"), routed_rec.get("model"), routed_rec.get("effort")),
                         ("coordinator", True, 1, "claude", "claude-opus-5-5", "high"), routed_rec)
        self.assertTrue(self.calls_of("agent start")[-1].endswith("--model claude-opus-5-5 --effort high"))

        # Matching --kind with explicit --model/--effort overrides the route as today.
        pinned = self.run_tool(
            "start", "sub-pinned", "--role", "coordinator", "--kind", "claude", "--model", "opus",
            "--effort", "medium", "--cwd", str(self.cwd), **with_route,
        )
        self.assertEqual(pinned.returncode, 0, pinned.stdout + pinned.stderr)
        pinned_rec = self.record("sub-pinned")
        self.assertEqual((pinned_rec.get("role"), pinned_rec.get("orchestrate"), pinned_rec.get("depth"),
                          pinned_rec.get("kind"), pinned_rec.get("model"), pinned_rec.get("effort")),
                         ("coordinator", True, 1, "claude", "opus", "medium"), pinned_rec)
        self.assertTrue(self.calls_of("agent start")[-1].endswith("--model opus --effort medium"))

        # Differing --kind is still refused when [roles.coordinator] exists, even with --model and --effort.
        tabs_before = len(self.calls_of("tab create"))
        mismatch = self.run_tool(
            "start", "sub-codex", "--role", "coordinator", "--kind", "codex", "--model", "gpt-6.1-sol",
            "--effort", "high", "--cwd", str(self.cwd), **with_route,
        )
        self.assertNotEqual(mismatch.returncode, 0, mismatch.stdout + mismatch.stderr)
        self.assertIn("--kind codex differs from role coordinator's kind claude", mismatch.stderr)
        self.assertEqual(len(self.calls_of("tab create")), tabs_before)
        self.assertFalse((self.base / "xdg/lane/sub-codex.lane").exists())

        # Remove [roles.coordinator]: the exact same command now starts a coordinator lane on codex.
        without_route = self.routing(self.ROUTES)
        explicit = self.run_tool(
            "start", "sub-codex", "--role", "coordinator", "--kind", "codex", "--model", "gpt-6.1-sol",
            "--effort", "high", "--cwd", str(self.cwd), **without_route,
        )
        self.assertEqual(explicit.returncode, 0, explicit.stdout + explicit.stderr)
        explicit_rec = self.record("sub-codex")
        self.assertEqual((explicit_rec.get("role"), explicit_rec.get("orchestrate"), explicit_rec.get("depth"),
                          explicit_rec.get("kind"), explicit_rec.get("model"), explicit_rec.get("effort")),
                         ("coordinator", True, 1, "codex", "gpt-6.1-sol", "high"), explicit_rec)
        self.assertTrue(self.calls_of("agent start")[-1].endswith("-m gpt-6.1-sol -c model_reasoning_effort=high"))

    def test_coordinator_without_route_and_no_explicit_flags_refuses_naming_both_ways(self) -> None:
        env = self.routing(self.ROUTES)
        refused = self.run_tool("start", "sub-none", "--role", "coordinator", "--cwd", str(self.cwd), **env)
        self.assertNotEqual(refused.returncode, 0, refused.stdout + refused.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/sub-none.lane").exists())
        assert_missing_coordinator_route_error(self, refused.stderr)


class HerdrExplicitCoordinatorGrantTests(LifecycleTestCase):
    """A coordinator lane started with explicit flags (no [roles.coordinator] route) holds the real sub grant."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        wrap_executable(self.bin_dir, "herdr", "herdr-real", herdr_pane_pid_wrapper(self.pane_pids))
        self.env["FAKE_PANE_PIDS"] = str(self.pane_pids)

    def test_coordinator_started_with_explicit_flags_can_orchestrate_child_and_not_nest(self) -> None:
        env = self.routing(self.ROUTES)
        started = self.run_tool(
            "start", "sub-live", "--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
            "--effort", "high", "--cwd", str(self.cwd), "--force", **env,
        )
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        sub_rec = self.record("sub-live")
        self.assertEqual((sub_rec.get("role"), sub_rec.get("orchestrate"), sub_rec.get("depth"),
                          sub_rec.get("kind"), sub_rec.get("model"), sub_rec.get("effort")),
                         ("coordinator", True, 1, "claude", "claude-opus-5-5", "high"), sub_rec)

        sub_env = {
            **self.env,
            **env,
            "CLAUDE_CODE_SESSION_ID": "",
            "HERDR_PANE_ID": str(sub_rec["pane_id"]),
            "LOOMATIC_LANE": "sub-live",
            "LOOMATIC_LANE_GENERATION": str(sub_rec["generation"]),
            "LOOMATIC_LANE_ALLOW": "",
            "LOOMATIC_LANE_DEPTH": "1",
        }
        child = run_in_herdr_pane(
            self.pane_pids, str(sub_rec["pane_id"]), TOOL,
            ("start", "child-1", "--kind", "claude", "--cwd", str(self.cwd), "--force"),
            sub_env,
        )
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_rec = self.record("child-1")
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator")),
                         (2, "sub-live", sub_rec["pane_id"]), child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Third level stays refused even with explicit flags and no [roles.coordinator].
        nested = run_in_herdr_pane(
            self.pane_pids, str(sub_rec["pane_id"]), TOOL,
            ("start", "sub-nested", "--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
             "--effort", "high", "--cwd", str(self.cwd), "--force"),
            sub_env,
        )
        self.assertNotEqual(nested.returncode, 0, nested.stdout + nested.stderr)
        self.assertRegex(nested.stdout + nested.stderr, r"(?i)\broot\b")
        self.assertFalse((self.base / "xdg/lane/sub-nested.lane").exists())


class RexCoordinatorExplicitRouteTests(LaneRexTestCase):
    """Rex parity for coordinator explicit-flag routing (issue #128)."""

    def test_rex_coordinator_without_route_explicit_flags_and_refusals(self) -> None:
        config = self.tmp / "config"
        (config / "mux").mkdir(parents=True)
        (config / "mux/routing.toml").write_text(REVIEW_ONLY_ROUTES)

        # Another role without a route remains refused even with explicit flags.
        refused_writer = self.lane(
            "start", "writer-rex", "--role", "writer", "--kind", "claude", "--model", "claude-opus-5-5",
            "--effort", "high", "--cwd", str(self.cwd), XDG_CONFIG_HOME=str(config),
        )
        self.assertNotEqual(refused_writer.returncode, 0, refused_writer.stdout + refused_writer.stderr)
        self.assertIn("has no [roles.writer]", refused_writer.stderr)
        self.assertFalse((self.lanes / "writer-rex.lane").exists())

        # Coordinator without [roles.coordinator] starts with explicit --kind/--model/--effort on Rex.
        started = self.lane(
            "start", "sub-rex", "--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
            "--effort", "high", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle", XDG_CONFIG_HOME=str(config),
        )
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr + self.start_evidence("sub-rex"))
        rec = self.record("sub-rex")
        self.assertEqual((rec.get("role"), rec.get("orchestrate"), rec.get("depth"), rec.get("parent"),
                          rec.get("coordinator"), rec.get("backend"), rec.get("kind"), rec.get("model"),
                          rec.get("effort")),
                         ("coordinator", True, 1, None, CALLER, "rex", "claude", "claude-opus-5-5", "high"), rec)
        self.assertEqual(self.agent_env(rec["pane_id"])["argv"][-4:],
                         ["--model", "claude-opus-5-5", "--effort", "high"])

        # Without explicit flags on Rex, refused naming both ways.
        refused_none = self.lane(
            "start", "sub-none", "--role", "coordinator", "--cwd", str(self.cwd), XDG_CONFIG_HOME=str(config),
        )
        self.assertNotEqual(refused_none.returncode, 0, refused_none.stdout + refused_none.stderr)
        self.assertFalse((self.lanes / "sub-none.lane").exists())
        assert_missing_coordinator_route_error(self, refused_none.stderr)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
