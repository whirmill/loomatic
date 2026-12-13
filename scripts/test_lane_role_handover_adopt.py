#!/usr/bin/env python3
"""Issue #117: re-role, hand over and adopt lanes (#103 flexibility).

Pins:
- `lane role <lane> <role>`: updates a running lane's recorded role, status and history; re-evaluates
  writer/test-author vendor pairs (principle 13: refuses same-vendor or unknown-vendor conflict unless
  --same-vendor-approved, then proceeds with SAME VENDOR notice and records it; propagates re-roled
  test-author vendor metadata to subsequent starts on the branch); never grants or removes coordinator
  status (refuses `lane role <lane> coordinator` and demoting a coordinator lane, naming the way through);
  judged by `lane_ownership` and sub-coordinator subtree scope.
- `lane handover <lane> --to <pane|sub-lane>`: moves ownership in one command to another live coordinator
  pane/block or a live depth-1 coordinator lane (no literal `coordinator` keyword); ancestor root handing
  over any lane in its own tree (including its sub's children) is allowed directly; other callers go through
  the gated `lane_ownership` guard (default warn, enforce refuses naming --take-over, off silent); depth and
  capability-subset rules from #115 hold on destination; sub-coordinators never take over; recorded and
  reported on both sides (output, lane history, each involved sub-coordinator's history, and status; no
  notification side channel).
- `lane adopt <pane> --name <lane> [--role ...]`: records an existing live harness session as a lane of the
  caller without restarting it; states clearly that the exec-time guard cannot be retrofitted and records
  `guard: none` visibly in the record, `lane status` (text and --json) and `lane history` (text and --json);
  refuses a pane already belonging to a lane or mirror, duplicate/invalid names, dead panes, caller's own
  pane, `--role coordinator`, and any non-root caller (subs included); owner-opened peer roots stay allowed
  next to lanes.
- Rex and Herdr parity (including cross-backend handover) and CLI help text.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_coordination import FAKE_WT  # noqa: E402
from test_lane_core import (  # noqa: E402
    TOOL, LifecycleTestCase, git_repo, no_auto_prune,
)
from test_lane_rex import CALLER, HERDR_COORDINATOR, HERDR_LANE, SESSION, LaneRexTestCase  # noqa: E402
from test_lane_sub_coordinator import (  # noqa: E402
    clean_lane_env, python_shebang, rex_local_route_wrapper, run_in_herdr_pane, run_in_rex_block,
    set_pane_pid, wrap_executable, write_config,
)

NO_AUTO_PRUNE = no_auto_prune()

OTHER_HERDR_PANE = "w1:p99"
OTHER_HERDR_SESSION = "other-root-session"
THIRD_HERDR_PANE = "w1:p98"
THIRD_HERDR_SESSION = "third-root-session"
OTHER_REX_BLOCK = "block:99-root2"
THIRD_REX_BLOCK = "block:98-root3"

NORMAL_EVENTS = frozenset({"start", "send", "send-failed", "armed", "result", "checkpoint", "blocked", "gone",
                           "failed", "settled", "quiet", "job", "ended", "read", "ack", "close"})

FLEX_ROUTES = """[roles.coordinator]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.writer]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.review]
kind = "agy"
model = "gemini-4-neon-high"

[roles.ops]
kind = "codex"
effort = "medium"

[[roles.test-author]]
kind = "agy"
model = "gemini-4-neon-high"

[[roles.test-author]]
kind = "claude"
effort = "high"

[[roles.test-author]]
kind = "codex"
effort = "high"
"""


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


def non_empty_lines(result: subprocess.CompletedProcess[str]) -> list[str]:
    return [line for line in (result.stdout + "\n" + result.stderr).splitlines() if line.strip()]


def new_events(before: list[dict], after: list[dict]) -> list[dict]:
    return after[len(before):]


def non_normal_events(before: list[dict], after: list[dict]) -> list[dict]:
    return [row for row in after[len(before):] if row.get("ev") not in NORMAL_EVENTS]


def herdr_flex_wrapper(pids_path: Path) -> str:
    """Wrap FAKE_HERDR_SERVER with pane process-info (sub grants) and realistic agent get/rename for adopt."""
    return (
        python_shebang()
        + "import json, os, sys\n"
        + "from pathlib import Path\n"
        + f"DEFAULT_PIDS = {str(pids_path)!r}\n"
        + r'''
real = str(Path(__file__).with_name("herdr-real"))
args = sys.argv[1:]
rest = args
while len(rest) >= 2 and rest[0] in ("--session", "--machine"):
    rest = rest[2:]
if rest[:2] == ["pane", "process-info"]:
    pane = rest[rest.index("--pane") + 1] if "--pane" in rest and rest.index("--pane") + 1 < len(rest) else None
    pids_path = os.environ.get("FAKE_PANE_PIDS") or DEFAULT_PIDS
    if pane and pids_path and Path(pids_path).exists():
        try:
            pids = json.loads(Path(pids_path).read_text())
        except (OSError, ValueError):
            pids = {}
        if pane in pids:
            pid = pids[pane]
            if isinstance(pid, int):
                print(json.dumps({"result": {"process_info": {"shell_pid": pid}}}))
                sys.exit(0)
            print(json.dumps({"error": {"code": "pane_not_found"}}), file=sys.stderr)
            sys.exit(1)
if rest[:2] == ["agent", "get"] and len(rest) >= 3:
    state_file = os.environ.get("FAKE_STATE")
    if state_file and Path(state_file).exists():
        state = json.loads(Path(state_file).read_text())
        target = rest[2]
        pane = next((p for p in state["panes"] if p.get("agent") and (
            target == p["pane_id"] or (target == p["agent"] and not p.get("unnamed"))
        )), None)
        if pane is not None:
            with open(os.environ["FAKE_LOG"], "a") as log:
                log.write("herdr " + " ".join(args) + "\n")
            agent = {
                "name": None if pane.get("unnamed") else pane["agent"],
                "pane_id": pane["pane_id"],
                "agent_status": pane.get("status", "idle"),
            }
            if pane.get("kind"):
                agent["kind"] = pane["kind"]
            if pane.get("agent_session"):
                agent["agent_session"] = pane["agent_session"]
            print(json.dumps({"result": {"agent": agent}}))
            sys.exit(0)
if rest[:2] == ["agent", "rename"] and len(rest) >= 4:
    state_file = os.environ.get("FAKE_STATE")
    if state_file and Path(state_file).exists():
        state = json.loads(Path(state_file).read_text())
        pane = next((p for p in state["panes"] if p["pane_id"] == rest[2]), None)
        if pane is not None:
            with open(os.environ["FAKE_LOG"], "a") as log:
                log.write("herdr " + " ".join(args) + "\n")
            pane["agent"] = rest[3]
            pane.pop("unnamed", None)
            Path(state_file).write_text(json.dumps(state))
            print(json.dumps({"result": {"type": "ok"}}))
            sys.exit(0)
os.execv(real, [real, *args])
'''
    )


class _FlexAssertionsMixin:
    """Shared contract assertions across Herdr and Rex suites for #117."""

    def assert_not_missing_subcommand(self, result: subprocess.CompletedProcess[str], context: str = "") -> str:
        combined = result.stdout + result.stderr
        self.assertNotIn("invalid choice", combined.lower(),
                         f"{context}: subcommand missing from CLI parser:\n{combined}")
        return combined

    def assert_refused(self, result: subprocess.CompletedProcess[str], context: str = "") -> str:
        combined = self.assert_not_missing_subcommand(result, context)
        self.assertNotEqual(result.returncode, 0, f"{context}: expected non-zero refusal, got 0:\n{combined}")
        self.assertTrue(non_empty_lines(result), f"{context}: refusal printed nothing")
        return combined

    def assert_refused_one_line_root(self, result: subprocess.CompletedProcess[str], context: str = "") -> str:
        combined = self.assert_refused(result, context)
        lines = non_empty_lines(result)
        self.assertEqual(len(lines), 1, f"{context}: refusal must be one line:\n{combined}")
        self.assertRegex(lines[0], r"(?i)\broot\b",
                         f"{context}: refusal must name the way through (a root):\n{lines[0]}")
        return lines[0]

    def assert_refused_ownership(self, result: subprocess.CompletedProcess[str], owner: str, context: str = "") -> None:
        combined = self.assert_refused(result, context)
        lines = non_empty_lines(result)
        self.assertEqual(len(lines), 1, f"{context}: ownership refusal must be one line:\n{combined}")
        self.assertIn(owner, lines[0], f"{context}: ownership refusal must name owner {owner}:\n{combined}")
        self.assertIn("--take-over", lines[0], f"{context}: ownership refusal must name --take-over:\n{combined}")

    def assert_warned_and_recorded(self, result: subprocess.CompletedProcess[str], owner: str,
                                   before: list[dict], after: list[dict], context: str = "") -> None:
        combined = self.assert_not_missing_subcommand(result, context)
        self.assertEqual(result.returncode, 0, f"{context}: warn mode must proceed (exit 0):\n{combined}")
        warn_lines = [line for line in non_empty_lines(result)
                      if owner in line and "enforce" in line.lower()]
        self.assertEqual(len(warn_lines), 1,
                         f"{context}: warn mode must print one line naming {owner} and how to enforce:\n{combined}")
        self.assertRegex(warn_lines[0], r"lane_ownership|config\.toml|MUX_GUARD_LANE_OWNERSHIP",
                         f"{context}: warn line must say how to enforce:\n{warn_lines[0]}")
        guard_rows = [row for row in after[len(before):] if row.get("ev") == "guard"]
        self.assertTrue(guard_rows, f"{context}: warn mode must record a guard event in history: {after[len(before):]!r}")
        serialized = json.dumps(guard_rows)
        self.assertTrue(owner in serialized or "lane_ownership" in serialized,
                        f"{context}: recorded guard event must identify guard/owner: {guard_rows!r}")

    def assert_silent_off(self, result: subprocess.CompletedProcess[str], owner: str,
                          before: list[dict], after: list[dict], context: str = "") -> None:
        combined = self.assert_not_missing_subcommand(result, context)
        self.assertEqual(result.returncode, 0, f"{context}: off mode must proceed (exit 0):\n{combined}")
        self.assertNotIn("lane_ownership", combined, f"{context}: off mode must be silent:\n{combined}")
        self.assertNotIn("MUX_GUARD_LANE_OWNERSHIP", combined, f"{context}: off mode must be silent:\n{combined}")
        self.assertNotIn("enforce", combined.lower(), f"{context}: off mode must be silent:\n{combined}")
        guard_rows = [row for row in after[len(before):] if row.get("ev") == "guard"]
        self.assertEqual(guard_rows, [], f"{context}: off mode must record no guard event: {after[len(before):]!r}")


class _HerdrFlexBase(_FlexAssertionsMixin, LifecycleTestCase):
    """Shared Herdr harness for #117 role, handover and adopt tests."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        wrap_executable(self.bin_dir, "herdr", "herdr-real", herdr_flex_wrapper(self.pane_pids))
        self.env["FAKE_PANE_PIDS"] = str(self.pane_pids)
        self.config_home = self.base / "config"
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        self.env.pop("MUX_GUARD_LANE_OWNERSHIP", None)
        write_config(self.config_home, "mux/routing.toml", FLEX_ROUTES)
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        self.env["FAKE_WT_DIR"] = str(self.base)
        state = json.loads(self.state.read_text())
        state["panes"].extend([
            {"pane_id": OTHER_HERDR_PANE, "tab_id": "w1:t99", "workspace_id": "w1",
             "label": "other-root", "agent_session": {"value": OTHER_HERDR_SESSION}},
            {"pane_id": THIRD_HERDR_PANE, "tab_id": "w1:t98", "workspace_id": "w1",
             "label": "third-root", "agent_session": {"value": THIRD_HERDR_SESSION}},
        ])
        self.state.write_text(json.dumps(state))
        self.lanes = self.base / "xdg/lane"
        self.payload = self.base / "note.txt"
        self.payload.write_text("payload\n")

    def run_in_pane(self, pane_id: str, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return run_in_herdr_pane(self.pane_pids, pane_id, TOOL, args, {**self.env, **env})

    def lane_env(self, name: str, record: dict, **extra: str) -> dict[str, str]:
        return {
            "CLAUDE_CODE_SESSION_ID": "",
            "HERDR_PANE_ID": str(record["pane_id"]),
            "LOOMATIC_LANE": name,
            "LOOMATIC_LANE_GENERATION": str(record.get("generation", "")),
            "LOOMATIC_LANE_ALLOW": ",".join(record.get("allow") or []),
            **extra,
        }

    def start_lane(self, name: str, *extra: str, kind: str = "claude", **env: str) -> dict:
        args = ["start", name]
        if "--role" not in extra:
            args += ["--kind", kind]
        if "--cwd" not in extra:
            args += ["--cwd", str(self.cwd)]
        args += ["--force", *extra]
        res = self.run_tool(*args, **env)
        self.assertEqual(res.returncode, 0, f"start {name} failed:\n{res.stdout}{res.stderr}")
        return self.record(name)

    def start_sub(self, name: str, *extra: str, **env: str) -> tuple[dict, dict[str, str]]:
        rec = self.start_lane(name, "--role", "coordinator", *extra, **env)
        set_pane_pid(self.pane_pids, rec["pane_id"], os.getpid())
        return rec, self.lane_env(name, rec)

    def start_child(self, sub_rec: dict, sub_env: dict[str, str], name: str, *extra: str) -> tuple[dict, dict[str, str]]:
        args = ("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--force", *extra)
        res = self.run_in_pane(sub_rec["pane_id"], *args, **sub_env)
        self.assertEqual(res.returncode, 0, f"start child {name} failed:\n{res.stdout}{res.stderr}")
        rec = self.record(name)
        return rec, self.lane_env(name, rec)

    def history(self, lane: str) -> list[dict]:
        shown = self.run_tool("history", lane, "--json")
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return json.loads(shown.stdout)

    def status_rows(self, *extra: str, **env: str) -> dict[str, dict]:
        shown = self.run_tool("status", "--json", *extra, **env)
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return {row["lane"]: row for row in json.loads(shown.stdout)}

    def add_existing_pane(self, pane_id: str, *, label: str = "manual-claude", kind: str = "claude",
                          cwd: Path | None = None, workspace_id: str | None = None) -> None:
        state = json.loads(self.state.read_text())
        existing_ids = {p["pane_id"] for p in state["panes"]}
        self.assertNotIn(pane_id, existing_ids, f"fixture pane_id {pane_id} collides with an existing pane")
        ws = workspace_id if workspace_id is not None else (pane_id.partition(":")[0] or "w1")
        state["panes"].append({
            "pane_id": pane_id,
            "tab_id": f"{ws}:t-{pane_id.split(':')[-1]}",
            "workspace_id": ws,
            "label": label,
            "cwd": str(cwd or self.cwd),
            "foreground_cwd": str(cwd or self.cwd),
            "agent": label,
            "unnamed": True,
            "kind": kind,
            "status": "idle",
            "agent_session": {"source": f"herdr:{kind}", "agent": kind, "kind": "id", "value": f"sess-{pane_id}"},
        })
        self.state.write_text(json.dumps(state))


class HerdrLaneRoleTests(_HerdrFlexBase):
    """`lane role <lane> <role>` on Herdr."""

    def test_role_updates_record_status_and_history(self) -> None:
        self.start_lane("lane-r", kind="claude")
        self.assertIsNone(self.record("lane-r").get("role"))

        before = self.history("lane-r")
        changed = self.run_tool("role", "lane-r", "writer")
        combined = changed.stdout + changed.stderr
        self.assertEqual(changed.returncode, 0, combined)
        self.assertIn("lane-r", combined)
        self.assertIn("writer", combined)
        self.assertEqual(self.record("lane-r").get("role"), "writer")
        self.assertEqual(self.status_rows()["lane-r"].get("role"), "writer")

        added = non_normal_events(before, self.history("lane-r"))
        self.assertTrue(added, f"lane role must record a history event: {self.history('lane-r')!r}")
        serialized = json.dumps(added)
        self.assertIn("writer", serialized)
        self.assertIn("w1:p1", serialized)

        human = self.run_tool("history", "lane-r")
        self.assertEqual(human.returncode, 0, human.stdout + human.stderr)
        self.assertIn("writer", human.stdout)

        # Re-roling again updates record and appends another history event recording old -> new role.
        before2 = self.history("lane-r")
        changed2 = self.run_tool("role", "lane-r", "review")
        self.assertEqual(changed2.returncode, 0, changed2.stdout + changed2.stderr)
        self.assertEqual(self.record("lane-r").get("role"), "review")
        self.assertEqual(self.status_rows()["lane-r"].get("role"), "review")
        added2 = non_normal_events(before2, self.history("lane-r"))
        self.assertTrue(added2, "second re-role must append a history event")
        serialized2 = json.dumps(added2)
        self.assertIn("writer", serialized2)
        self.assertIn("review", serialized2)

    def test_role_vendor_recheck_writer_and_test_author_pairs(self) -> None:
        """Principle 13: same-vendor or unknown-vendor writer/test-author pair on a branch is refused unless
        --same-vendor-approved, then proceeds with SAME VENDOR notice and records it; cross-vendor succeeds and
        blocks a later same-vendor start on that branch."""
        repo = git_repo(self.base / "repo-vendor", None)

        # 1. Closed writer (anthropic) on feat/v1; another anthropic lane re-roled to test-author is refused unless approved.
        self.start_lane("impl-v1", "--role", "writer", "--wt-branch", "feat/v1", "--cwd", str(repo))
        self.assertEqual(self.run_tool("close", "impl-v1").returncode, 0)
        self.start_lane("cand-v1", "--wt-branch", "feat/v1", "--cwd", str(repo), kind="claude")

        before = self.history("cand-v1")
        refused = self.run_tool("role", "cand-v1", "test-author")
        out_refused = self.assert_refused(refused, "same-vendor re-role to test-author")
        self.assertIn("anthropic", out_refused.lower())
        self.assertIn("--same-vendor-approved", out_refused)
        self.assertNotEqual(self.record("cand-v1").get("role"), "test-author")
        self.assertEqual(new_events(before, self.history("cand-v1")), [])

        approved = self.run_tool("role", "cand-v1", "test-author", "--same-vendor-approved")
        out_approved = approved.stdout + approved.stderr
        self.assertEqual(approved.returncode, 0, out_approved)
        self.assertIn("SAME VENDOR", out_approved)
        rec_v1 = self.record("cand-v1")
        self.assertEqual(rec_v1.get("role"), "test-author")
        self.assertIsInstance(rec_v1.get("vendors"), dict, rec_v1)
        self.assertEqual(rec_v1["vendors"].get("author"), "anthropic")
        self.assertEqual(rec_v1["vendors"].get("implementer"), "anthropic")
        self.assertIs(rec_v1["vendors"].get("same_vendor_approved"), True)
        self.assertTrue(non_normal_events(before, self.history("cand-v1")))

        # 2. Live test-author (google) on feat/v2; a google lane re-roled to writer is refused unless approved.
        self.start_lane("cand-v2", "--wt-branch", "feat/v2", "--cwd", str(repo),
                        "--model", "gemini-4-neon-high", kind="agy")
        self.start_lane("tests-v2", "--role", "test-author", "--implementer-vendor", "anthropic",
                        "--wt-branch", "feat/v2", "--share-cwd", "--cwd", str(repo))
        self.assertEqual(self.record("tests-v2")["vendors"]["author"], "google")

        before_v2 = self.history("cand-v2")
        refused_v2 = self.run_tool("role", "cand-v2", "writer")
        out_v2 = self.assert_refused(refused_v2, "same-vendor re-role to writer")
        self.assertIn("google", out_v2.lower())
        self.assertIn("--same-vendor-approved", out_v2)
        self.assertNotEqual(self.record("cand-v2").get("role"), "writer")
        self.assertEqual(new_events(before_v2, self.history("cand-v2")), [])

        approved_v2 = self.run_tool("role", "cand-v2", "writer", "--same-vendor-approved")
        self.assertEqual(approved_v2.returncode, 0, approved_v2.stdout + approved_v2.stderr)
        self.assertIn("SAME VENDOR", approved_v2.stdout + approved_v2.stderr)
        self.assertEqual(self.record("cand-v2").get("role"), "writer")
        self.assertTrue(non_normal_events(before_v2, self.history("cand-v2")))

        # 3. Cross-vendor re-role to test-author succeeds without approval and blocks a later same-vendor start.
        self.start_lane("impl-v3", "--role", "writer", "--wt-branch", "feat/v3", "--cwd", str(repo))
        self.start_lane("cand-v3", "--wt-branch", "feat/v3", "--share-cwd", "--cwd", str(repo), kind="codex")
        ok_v3 = self.run_tool("role", "cand-v3", "test-author")
        out_v3 = ok_v3.stdout + ok_v3.stderr
        self.assertEqual(ok_v3.returncode, 0, out_v3)
        self.assertNotIn("SAME VENDOR", out_v3)
        rec_v3 = self.record("cand-v3")
        self.assertEqual(rec_v3.get("role"), "test-author")
        self.assertEqual((rec_v3.get("vendors") or {}).get("author"), "openai")

        # Close both lanes on feat/v3, then try starting a codex (openai) implementer on feat/v3 -> refused!
        self.assertEqual(self.run_tool("close", "cand-v3", "impl-v3").returncode, 0)
        blocked_start = self.run_tool("start", "impl-same-v3", "--kind", "codex",
                                      "--wt-branch", "feat/v3", "--cwd", str(repo), "--force")
        self.assertNotEqual(blocked_start.returncode, 0,
                            f"start after re-roled test-author must refuse same vendor:\n{blocked_start.stdout}{blocked_start.stderr}")
        self.assertIn("openai", (blocked_start.stdout + blocked_start.stderr).lower())
        self.assertFalse((self.lanes / "impl-same-v3.lane").exists())

        # 4. Unknown vendor (agy without --model) re-roled to writer against a google test-author -> refused unless approved.
        self.start_lane("cand-v4", "--wt-branch", "feat/v4", "--cwd", str(repo), kind="agy")
        self.start_lane("tests-v4", "--role", "test-author", "--implementer-vendor", "anthropic",
                        "--wt-branch", "feat/v4", "--share-cwd", "--cwd", str(repo))
        refused_unk = self.run_tool("role", "cand-v4", "writer")
        out_unk = self.assert_refused(refused_unk, "unknown-vendor re-role to writer")
        self.assertIn("--same-vendor-approved", out_unk)
        self.assertNotEqual(self.record("cand-v4").get("role"), "writer")

    def test_role_never_grants_or_removes_coordinator_status(self) -> None:
        """Coordinator promotion/demotion in place is refused, naming `lane start --role coordinator`."""
        self.start_lane("plain-1", kind="claude")
        sub_rec, sub_env = self.start_sub("sub-a")
        self.start_child(sub_rec, sub_env, "child-1")

        # Promoting a plain depth-1 lane to coordinator is refused.
        before_p = self.history("plain-1")
        promote = self.run_tool("role", "plain-1", "coordinator")
        out_p = self.assert_refused(promote, "promote plain lane to coordinator")
        self.assertIn("start", out_p.lower())
        self.assertIn("coordinator", out_p.lower())
        self.assertIsNone(self.record("plain-1").get("role"))
        self.assertFalse(self.record("plain-1").get("orchestrate"))
        self.assertEqual(new_events(before_p, self.history("plain-1")), [])

        # Demoting a coordinator lane to another role is refused.
        before_s = self.history("sub-a")
        demote = self.run_tool("role", "sub-a", "writer")
        out_s = self.assert_refused(demote, "demote coordinator lane to writer")
        self.assertIn("coordinator", out_s.lower())
        self.assertIn("start", out_s.lower())
        self.assertEqual(self.record("sub-a").get("role"), "coordinator")
        self.assertIs(self.record("sub-a").get("orchestrate"), True)
        self.assertEqual(new_events(before_s, self.history("sub-a")), [])

        # Promoting a depth-2 child to coordinator (from root or sub) is refused.
        for label, res in (
            ("root promote child", self.run_tool("role", "child-1", "coordinator")),
            ("sub promote child", self.run_in_pane(sub_rec["pane_id"], "role", "child-1", "coordinator", **sub_env)),
        ):
            self.assert_refused(res, label)
            self.assertIsNone(self.record("child-1").get("role"))
            self.assertFalse(self.record("child-1").get("orchestrate"))

    def test_role_ownership_guard_sub_scope_and_invalid_inputs(self) -> None:
        self.start_lane("lane-own", kind="claude")
        other_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}

        # Invalid role or unknown lane fails without side effects or guard warnings.
        before = self.history("lane-own")
        for label, argv in (("invalid role", ("role", "lane-own", "bogus")),
                            ("unknown lane", ("role", "ghost-lane", "writer"))):
            res = self.run_tool(*argv, **other_env)
            out = self.assert_refused(res, label)
            self.assertNotIn("lane_ownership", out)
        self.assertIsNone(self.record("lane-own").get("role"))
        self.assertEqual(new_events(before, self.history("lane-own")), [])

        # lane_ownership = enforce refuses another live coordinator; warn proceeds + records; off is silent; --take-over transfers.
        self.assert_refused_ownership(
            self.run_tool("role", "lane-own", "writer", MUX_GUARD_LANE_OWNERSHIP="enforce", **other_env),
            "w1:p1", "herdr enforce role",
        )
        self.assertIsNone(self.record("lane-own").get("role"))

        before_w = self.history("lane-own")
        warned = self.run_tool("role", "lane-own", "writer", **other_env)
        self.assert_warned_and_recorded(warned, "w1:p1", before_w, self.history("lane-own"), "herdr warn role")
        self.assertEqual(self.record("lane-own").get("role"), "writer")
        self.assertEqual(self.record("lane-own").get("coordinator"), "w1:p1")

        before_o = self.history("lane-own")
        off_res = self.run_tool("role", "lane-own", "review", MUX_GUARD_LANE_OWNERSHIP="off", **other_env)
        self.assert_silent_off(off_res, "w1:p1", before_o, self.history("lane-own"), "herdr off role")
        self.assertEqual(self.record("lane-own").get("role"), "review")
        self.assertEqual(self.record("lane-own").get("coordinator"), "w1:p1")

        taken = self.run_tool("role", "lane-own", "ops", "--take-over", MUX_GUARD_LANE_OWNERSHIP="enforce", **other_env)
        self.assertEqual(taken.returncode, 0, taken.stdout + taken.stderr)
        self.assertEqual(self.record("lane-own").get("coordinator"), OTHER_HERDR_PANE)
        self.assertEqual(self.record("lane-own").get("role"), "ops")

        # Sub-coordinator: may re-role its own child, refused on root/sibling lanes (even with guard off) or coordinator.
        sub_a_rec, sub_a_env = self.start_sub("sub-a")
        sub_b_rec, sub_b_env = self.start_sub("sub-b")
        child_a_rec, child_a_env = self.start_child(sub_a_rec, sub_a_env, "child-a")
        self.start_child(sub_b_rec, sub_b_env, "child-b")
        self.start_lane("root-l", kind="claude")

        ok_child = self.run_in_pane(sub_a_rec["pane_id"], "role", "child-a", "writer", **sub_a_env)
        self.assertEqual(ok_child.returncode, 0, ok_child.stdout + ok_child.stderr)
        self.assertEqual(self.record("child-a").get("role"), "writer")

        for target in ("root-l", "child-b", "sub-b"):
            refused = self.run_in_pane(sub_a_rec["pane_id"], "role", target, "review",
                                       MUX_GUARD_LANE_OWNERSHIP="off", **sub_a_env)
            self.assert_refused(refused, f"sub-a re-roling out-of-scope {target}")
        self.assertIsNone(self.record("root-l").get("role"))
        self.assertIsNone(self.record("child-b").get("role"))

        # Plain and depth-2 lanes cannot run `lane role` at all (refuse_in_lane).
        plain_env = self.lane_env("root-l", self.record("root-l"))
        self.assert_refused_one_line_root(self.run_tool("role", "root-l", "writer", **plain_env), "plain lane role")
        self.assert_refused_one_line_root(self.run_tool("role", "child-a", "review", **child_a_env), "depth-2 lane role")
        self.assertNotEqual(child_a_rec["pane_id"], sub_a_rec["pane_id"])


class HerdrLaneHandoverTests(_HerdrFlexBase):
    """`lane handover <lane> --to <pane|sub-lane>` on Herdr."""

    def test_handover_between_root_panes_records_reports_and_updates_ownership(self) -> None:
        self.start_lane("lane-h", kind="claude")
        self.calls.unlink(missing_ok=True)
        before = self.history("lane-h")

        moved = self.run_tool("handover", "lane-h", "--to", OTHER_HERDR_PANE)
        combined = moved.stdout + moved.stderr
        self.assertEqual(moved.returncode, 0, combined)
        for token in ("lane-h", "w1:p1", OTHER_HERDR_PANE):
            self.assertIn(token, combined, f"handover output must report {token}:\n{combined}")
        # Decision #3: no notification side channel.
        self.assertEqual(self.calls_of("notification show"), [], "handover must not emit a notification")

        rec = self.record("lane-h")
        self.assertEqual(rec.get("coordinator"), OTHER_HERDR_PANE)
        self.assertEqual(rec.get("coordinator_workspace"), "w1")
        self.assertIsNone(rec.get("parent"))
        self.assertEqual(rec.get("depth"), 1)

        # Recorded in lane history (JSON and human).
        after = self.history("lane-h")
        added = non_normal_events(before, after)
        self.assertTrue(added, f"handover must record a history event: {after!r}")
        serialized = json.dumps(added)
        self.assertIn("w1:p1", serialized)
        self.assertIn(OTHER_HERDR_PANE, serialized)
        human = self.run_tool("history", "lane-h")
        self.assertEqual(human.returncode, 0, human.stdout + human.stderr)
        self.assertIn(OTHER_HERDR_PANE, human.stdout)

        # Reflected in status on both sides.
        other_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        self.assertNotIn("lane-h", self.status_rows())
        self.assertIn("lane-h", self.status_rows(**other_env))

        # New owner drives cleanly in enforce mode; old owner is now refused naming new owner.
        self.assertEqual(
            self.run_tool("put", "lane-h", str(self.payload), "--name", "new.txt",
                          MUX_GUARD_LANE_OWNERSHIP="enforce", **other_env).returncode,
            0,
        )
        self.assert_refused_ownership(
            self.run_tool("put", "lane-h", str(self.payload), "--name", "old.txt",
                          MUX_GUARD_LANE_OWNERSHIP="enforce"),
            OTHER_HERDR_PANE, "old owner refused after handover",
        )

        # Target pane with no workspace_id clears stale coordinator_workspace.
        state = json.loads(self.state.read_text())
        state["panes"].append({
            "pane_id": "w1:p88", "tab_id": "w1:t88", "workspace_id": None,
            "label": "no-ws", "agent_session": {"value": "no-ws-sess"},
        })
        self.state.write_text(json.dumps(state))
        moved_nows = self.run_tool("handover", "lane-h", "--to", "w1:p88", **other_env)
        self.assertEqual(moved_nows.returncode, 0, moved_nows.stdout + moved_nows.stderr)
        self.assertEqual(self.record("lane-h").get("coordinator"), "w1:p88")
        self.assertFalse(self.record("lane-h").get("coordinator_workspace"))

    def test_handover_into_between_and_out_of_sub_coordinators(self) -> None:
        sub_a_rec, sub_a_env = self.start_sub("sub-a", "--allow", "merge,forge-ready")
        sub_b_rec, sub_b_env = self.start_sub("sub-b", "--allow", "merge")
        self.start_lane("lane-x", "--allow", "merge", kind="claude")
        self.calls.unlink(missing_ok=True)

        # 1. Root moves lane-x INTO sub-a (becomes depth=2, parent=sub-a, coordinator=sub-a pane).
        before_x = self.history("lane-x")
        before_a = self.history("sub-a")
        into_a = self.run_tool("handover", "lane-x", "--to", "sub-a")
        out_a = into_a.stdout + into_a.stderr
        self.assertEqual(into_a.returncode, 0, out_a)
        self.assertIn("lane-x", out_a)
        self.assertIn("w1:p1", out_a)
        self.assertTrue("sub-a" in out_a or sub_a_rec["pane_id"] in out_a, out_a)
        self.assertEqual(self.calls_of("notification show"), [])

        rec = self.record("lane-x")
        self.assertEqual((rec.get("coordinator"), rec.get("parent"), rec.get("depth")),
                         (sub_a_rec["pane_id"], "sub-a", 2), rec)
        self.assertFalse(rec.get("orchestrate"))

        # Recorded in BOTH lane-x's history and sub-a's history.
        ev_x = non_normal_events(before_x, self.history("lane-x"))
        ev_a = non_normal_events(before_a, self.history("sub-a"))
        self.assertTrue(ev_x, "handover into sub-a must be recorded in lane-x history")
        self.assertTrue(ev_a, "handover into sub-a must be recorded in sub-a history")
        self.assertIn("lane-x", json.dumps(ev_a))

        # Status reflects subtree for both sub-a and root; sub-a can drive lane-x; plain close sub-a refuses.
        sub_a_status = json.loads(self.run_in_pane(sub_a_rec["pane_id"], "status", "--json", **sub_a_env).stdout)
        sub_a_rows = {row["lane"]: row for row in sub_a_status}
        self.assertIn("lane-x", sub_a_rows)
        self.assertEqual((sub_a_rows["lane-x"].get("parent"), sub_a_rows["lane-x"].get("depth")), ("sub-a", 2))
        self.assertEqual(self.status_rows()["lane-x"].get("parent"), "sub-a")

        self.assertEqual(
            self.run_in_pane(sub_a_rec["pane_id"], "put", "lane-x", str(self.payload), "--name", "a.txt",
                             **sub_a_env).returncode,
            0,
        )
        self.assertNotEqual(self.run_tool("close", "sub-a").returncode, 0)

        # 2. Ancestor root moves lane-x from sub-a to sub-b directly, even under lane_ownership=enforce.
        before_x2 = self.history("lane-x")
        before_a2 = self.history("sub-a")
        before_b2 = self.history("sub-b")
        a_to_b = self.run_tool("handover", "lane-x", "--to", "sub-b", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(a_to_b.returncode, 0, a_to_b.stdout + a_to_b.stderr)
        self.assertEqual(
            (self.record("lane-x").get("coordinator"), self.record("lane-x").get("parent"), self.record("lane-x").get("depth")),
            (sub_b_rec["pane_id"], "sub-b", 2),
        )
        # Recorded in lane-x, sub-a (relinquished), and sub-b (received) histories.
        self.assertTrue(non_normal_events(before_x2, self.history("lane-x")))
        self.assertIn("lane-x", json.dumps(non_normal_events(before_a2, self.history("sub-a"))))
        self.assertIn("lane-x", json.dumps(non_normal_events(before_b2, self.history("sub-b"))))
        # sub-a loses scope; sub-b gains scope.
        self.assert_refused(
            self.run_in_pane(sub_a_rec["pane_id"], "put", "lane-x", str(self.payload), "--name", "no.txt", **sub_a_env),
            "sub-a driving lane-x after handover to sub-b",
        )
        self.assertEqual(
            self.run_in_pane(sub_b_rec["pane_id"], "put", "lane-x", str(self.payload), "--name", "b.txt",
                             **sub_b_env).returncode,
            0,
        )

        # 3. Ancestor root moves lane-x OUT of sub-b back to root pane w1:p1 directly in enforce mode.
        before_x3 = self.history("lane-x")
        before_b3 = self.history("sub-b")
        out_of_b = self.run_tool("handover", "lane-x", "--to", "w1:p1", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(out_of_b.returncode, 0, out_of_b.stdout + out_of_b.stderr)
        rec_after = self.record("lane-x")
        self.assertEqual(rec_after.get("coordinator"), "w1:p1")
        self.assertIsNone(rec_after.get("parent"))
        self.assertEqual(rec_after.get("depth"), 1)
        self.assertTrue(non_normal_events(before_x3, self.history("lane-x")))
        self.assertIn("lane-x", json.dumps(non_normal_events(before_b3, self.history("sub-b"))))
        # sub-b can no longer drive lane-x, and plain close sub-b now succeeds leaving lane-x alive.
        self.assert_refused(
            self.run_in_pane(sub_b_rec["pane_id"], "put", "lane-x", str(self.payload), "--name", "no2.txt", **sub_b_env),
            "sub-b driving lane-x after handover out",
        )
        self.assertEqual(self.run_tool("close", "sub-b").returncode, 0)
        self.assertTrue((self.lanes / "lane-x.lane").exists())

    def test_handover_depth_subset_sub_scope_and_invalid_targets(self) -> None:
        sub_a_rec, sub_a_env = self.start_sub("sub-a", "--allow", "merge")
        sub_b_rec, sub_b_env = self.start_sub("sub-b", "--allow", "merge")
        child_a_rec, child_a_env = self.start_child(sub_a_rec, sub_a_env, "child-a")
        self.start_child(sub_b_rec, sub_b_env, "child-b")
        self.start_lane("plain-w", "--role", "writer", kind="claude")
        self.start_lane("lane-priv", "--allow", "merge,push-force", kind="claude")

        # 1. Depth rule: moving a sub-coordinator under another sub-coordinator is refused.
        before_sb = self.history("sub-b")
        depth_bad = self.run_tool("handover", "sub-b", "--to", "sub-a")
        self.assert_refused(depth_bad, "handover sub under sub (depth > 2)")
        self.assertEqual((self.record("sub-b").get("coordinator"), self.record("sub-b").get("parent"),
                          self.record("sub-b").get("depth")), ("w1:p1", None, 1))
        self.assertEqual(new_events(before_sb, self.history("sub-b")), [])

        # 2. Subset rule: moving a lane with broader allow into sub-a is refused.
        before_priv = self.history("lane-priv")
        subset_bad = self.run_tool("handover", "lane-priv", "--to", "sub-a")
        self.assert_refused(subset_bad, "handover broadening capabilities into sub-a")
        self.assertEqual((self.record("lane-priv").get("coordinator"), self.record("lane-priv").get("parent")),
                         ("w1:p1", None))
        self.assertEqual(new_events(before_priv, self.history("lane-priv")), [])

        # 3. Non-coordinator target, depth-2 target, literal "coordinator" keyword (Option C), dead pane, missing lane.
        before_pw = self.history("plain-w")
        for label, argv in (
            ("non-coordinator lane target", ("handover", "lane-priv", "--to", "plain-w")),
            ("depth-2 child target", ("handover", "lane-priv", "--to", "child-a")),
            ("literal coordinator keyword refused", ("handover", "plain-w", "--to", "coordinator")),
            ("dead pane target", ("handover", "plain-w", "--to", "w1:p999")),
            ("missing lane", ("handover", "ghost-lane", "--to", OTHER_HERDR_PANE)),
        ):
            with self.subTest(case=label):
                self.assert_refused(self.run_tool(*argv), label)
        self.assertEqual(self.record("plain-w").get("coordinator"), "w1:p1")
        self.assertEqual(new_events(before_pw, self.history("plain-w")), [])

        # 4. Sub-coordinator never takes over another lane (even with lane_ownership=off or --take-over).
        for label, argv in (
            ("sub handover root lane to self", ("handover", "plain-w", "--to", "sub-a")),
            ("sub handover sibling child to self", ("handover", "child-b", "--to", "sub-a")),
            ("sub handover root lane with --take-over", ("handover", "plain-w", "--to", "sub-a", "--take-over")),
        ):
            with self.subTest(sub_case=label):
                res = self.run_in_pane(sub_a_rec["pane_id"], *argv, MUX_GUARD_LANE_OWNERSHIP="off", **sub_a_env)
                self.assert_refused(res, label)
        self.assertEqual(self.record("plain-w").get("coordinator"), "w1:p1")
        self.assertEqual(self.record("child-b").get("parent"), "sub-b")

        # 5. Sub-coordinator MAY hand its own child up to a live root pane (w1:p1).
        before_ca = self.history("child-a")
        before_sa = self.history("sub-a")
        hand_up = self.run_in_pane(sub_a_rec["pane_id"], "handover", "child-a", "--to", "w1:p1", **sub_a_env)
        self.assertEqual(hand_up.returncode, 0, hand_up.stdout + hand_up.stderr)
        self.assertEqual((self.record("child-a").get("coordinator"), self.record("child-a").get("parent"),
                          self.record("child-a").get("depth")), ("w1:p1", None, 1))
        self.assertTrue(non_normal_events(before_ca, self.history("child-a")))
        self.assertIn("child-a", json.dumps(non_normal_events(before_sa, self.history("sub-a"))))

        # 6. Plain/depth-2 lanes cannot run `lane handover`.
        self.assert_refused_one_line_root(
            self.run_tool("handover", "plain-w", "--to", OTHER_HERDR_PANE, **self.lane_env("plain-w", self.record("plain-w"))),
            "plain lane handover",
        )
        self.assert_refused_one_line_root(
            self.run_tool("handover", "child-b", "--to", OTHER_HERDR_PANE, **child_a_env),
            "depth-2 lane handover",
        )
        self.assertNotEqual(child_a_rec["pane_id"], sub_a_rec["pane_id"])

    def test_handover_gated_by_lane_ownership_guard_and_orphan(self) -> None:
        other_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        self.start_lane("other-l", kind="claude", **other_env)

        # Enforce refuses non-owner live root, naming owner and --take-over, with zero mutation.
        before = self.history("other-l")
        self.assert_refused_ownership(
            self.run_tool("handover", "other-l", "--to", THIRD_HERDR_PANE, MUX_GUARD_LANE_OWNERSHIP="enforce"),
            OTHER_HERDR_PANE, "herdr enforce handover",
        )
        self.assertEqual(self.record("other-l").get("coordinator"), OTHER_HERDR_PANE)
        self.assertEqual(new_events(before, self.history("other-l")), [])

        # Default warn mode proceeds, warns naming owner and enforce, records guard + handover events.
        warned = self.run_tool("handover", "other-l", "--to", THIRD_HERDR_PANE)
        self.assert_warned_and_recorded(warned, OTHER_HERDR_PANE, before, self.history("other-l"),
                                        "herdr warn handover")
        self.assertEqual(self.record("other-l").get("coordinator"), THIRD_HERDR_PANE)

        # Off mode proceeds silently without guard event.
        before_off = self.history("other-l")
        off_res = self.run_tool("handover", "other-l", "--to", OTHER_HERDR_PANE, MUX_GUARD_LANE_OWNERSHIP="off")
        self.assert_silent_off(off_res, THIRD_HERDR_PANE, before_off, self.history("other-l"), "herdr off handover")
        self.assertEqual(self.record("other-l").get("coordinator"), OTHER_HERDR_PANE)

        # --take-over succeeds in enforce mode and moves ownership to --to target.
        taken = self.run_tool("handover", "other-l", "--to", THIRD_HERDR_PANE, "--take-over",
                              MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(taken.returncode, 0, taken.stdout + taken.stderr)
        self.assertEqual(self.record("other-l").get("coordinator"), THIRD_HERDR_PANE)

        # Non-ancestor root trying to hand over another root's sub's child is refused in enforce mode.
        other_sub_rec, other_sub_env = self.start_sub("other-sub", **other_env)
        self.start_child(other_sub_rec, other_sub_env, "other-child")
        self.assert_refused_ownership(
            self.run_tool("handover", "other-child", "--to", "w1:p1", MUX_GUARD_LANE_OWNERSHIP="enforce"),
            other_sub_rec["pane_id"], "non-ancestor root handover of other root's sub child",
        )
        self.assertEqual(self.record("other-child").get("coordinator"), other_sub_rec["pane_id"])

        # Orphaned lane (its coordinator pane gone): any root hands it over freely in enforce mode.
        state = json.loads(self.state.read_text())
        state["panes"] = [p for p in state["panes"] if p["pane_id"] != THIRD_HERDR_PANE]
        self.state.write_text(json.dumps(state))
        before_orp = self.history("other-l")
        orp = self.run_tool("handover", "other-l", "--to", "w1:p1", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(orp.returncode, 0, orp.stdout + orp.stderr)
        self.assertEqual(self.record("other-l").get("coordinator"), "w1:p1")
        self.assertEqual([r for r in new_events(before_orp, self.history("other-l")) if r.get("ev") == "guard"], [])


class HerdrLaneAdoptTests(_HerdrFlexBase):
    """`lane adopt <pane> --name <lane> [--role ...]` on Herdr."""

    def test_adopt_existing_session_without_restart_guard_none_and_peer_roots(self) -> None:
        self.start_lane("normal-1", kind="claude")
        self.add_existing_pane("w2:p50", label="manual-1", kind="claude")
        self.add_existing_pane("w2:p60", label="manual-2", kind="claude")
        self.calls.unlink(missing_ok=True)

        adopted1 = self.run_tool("adopt", "w2:p50", "--name", "adopted-a")
        out1 = adopted1.stdout + adopted1.stderr
        self.assertEqual(adopted1.returncode, 0, out1)
        self.assertRegex(out1, r"(?i)guard:\s*none", f"adopt output must state guard: none:\n{out1}")
        self.assertRegex(out1, r"(?i)exec-time|retrofit", f"adopt output must explain exec-time guard cannot be retrofitted:\n{out1}")

        adopted2 = self.run_tool("adopt", "w2:p60", "--name", "adopted-r", "--role", "review")
        self.assertEqual(adopted2.returncode, 0, adopted2.stdout + adopted2.stderr)

        # Must NOT restart the harness or create/close tabs/panes.
        self.assertEqual(self.calls_of("tab create"), [], "adopt must not create a tab")
        self.assertEqual(self.calls_of("agent start"), [], "adopt must not start/restart an agent")
        self.assertEqual(self.calls_of("pane run"), [], "adopt must not run commands in the pane")
        self.assertEqual(self.calls_of("pane close"), [], "adopt must not close any pane")

        # Records carry guard="none", coordinator, depth=1, optional role.
        rec1 = self.record("adopted-a")
        self.assertEqual((rec1.get("pane_id"), rec1.get("coordinator"), rec1.get("guard"),
                          rec1.get("depth"), rec1.get("role")),
                         ("w2:p50", "w1:p1", "none", 1, None), rec1)
        self.assertFalse(rec1.get("orchestrate"))

        rec2 = self.record("adopted-r")
        self.assertEqual((rec2.get("pane_id"), rec2.get("coordinator"), rec2.get("guard"),
                          rec2.get("depth"), rec2.get("role")),
                         ("w2:p60", "w1:p1", "none", 1, "review"), rec2)

        # `guard: none` visible in `lane status` (--json and text).
        rows = self.status_rows()
        self.assertEqual(rows["adopted-a"].get("guard"), "none", rows["adopted-a"])
        self.assertEqual(rows["adopted-r"].get("guard"), "none", rows["adopted-r"])
        self.assertEqual(rows["adopted-r"].get("role"), "review", rows["adopted-r"])
        self.assertNotEqual(rows["normal-1"].get("guard"), "none", rows["normal-1"])
        status_text = self.run_tool("status").stdout
        self.assertIn("adopted-a", status_text)
        self.assertRegex(status_text, r"(?i)guard:\s*none", f"status text must show guard: none:\n{status_text}")

        # `guard: none` visible in `lane history` (--json and text).
        hist_json = self.history("adopted-a")
        self.assertTrue(hist_json, "adopted lane must have a history event")
        self.assertEqual(hist_json[0].get("guard"), "none", hist_json)
        hist_text = self.run_tool("history", "adopted-a")
        self.assertEqual(hist_text.returncode, 0, hist_text.stdout + hist_text.stderr)
        self.assertRegex(hist_text.stdout, r"(?i)guard:\s*none", f"history text must show guard: none:\n{hist_text.stdout}")

        # Adopted lane can be re-roled and handed over normally.
        self.assertEqual(self.run_tool("role", "adopted-a", "ops").returncode, 0)
        self.assertEqual(self.record("adopted-a").get("role"), "ops")
        self.assertEqual(self.run_tool("handover", "adopted-a", "--to", OTHER_HERDR_PANE).returncode, 0)
        self.assertEqual(self.record("adopted-a").get("coordinator"), OTHER_HERDR_PANE)

        # Owner-opened peer root (OTHER_HERDR_PANE, unadopted) stays allowed next to started, sub, and adopted lanes.
        self.start_sub("sub-a")
        peer_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        peer_status = self.run_tool("status", "--json", **peer_env)
        self.assertEqual(peer_status.returncode, 0, peer_status.stdout + peer_status.stderr)
        peer_started = self.run_tool("start", "peer-lane", "--kind", "claude", "--cwd", str(self.cwd),
                                     "--force", **peer_env)
        self.assertEqual(peer_started.returncode, 0, peer_started.stdout + peer_started.stderr)
        self.assertEqual(self.run_tool("close", "peer-lane", **peer_env).returncode, 0)

    def test_adopt_refusals_existing_lane_mirror_coordinator_role_and_root_only(self) -> None:
        existing_rec = self.start_lane("existing-1", kind="claude")
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, child_env = self.start_child(sub_rec, sub_env, "child-1")
        self.add_existing_pane("w2:p50", label="free-1")
        self.add_existing_pane("w2:p60", label="mirrored-1")
        self.add_existing_pane("w2:p70", label="free-2")

        # Write a mirror record naming w2:p60.
        (self.lanes / "remote-m.mirror").write_text(json.dumps({
            "pane_id": "w2:p60", "kind": "claude", "cwd": str(self.cwd),
            "coordinator": "w9:p1", "coordinator_host": "other-box", "generation": "gen-m",
        }))

        # 1. Pane already belonging to a recorded lane -> refused.
        ref_lane = self.run_tool("adopt", existing_rec["pane_id"], "--name", "dup-pane")
        self.assert_refused(ref_lane, "adopt pane already belonging to a lane")
        self.assertFalse((self.lanes / "dup-pane.lane").exists())

        # 2. Pane already belonging to a mirror record -> refused.
        ref_mirror = self.run_tool("adopt", "w2:p60", "--name", "dup-mirror")
        self.assert_refused(ref_mirror, "adopt pane already belonging to a mirror")
        self.assertFalse((self.lanes / "dup-mirror.lane").exists())

        # 3. Adopting an already-adopted pane a second time -> refused.
        self.assertEqual(self.run_tool("adopt", "w2:p50", "--name", "first-adopt").returncode, 0)
        ref_again = self.run_tool("adopt", "w2:p50", "--name", "second-adopt")
        self.assert_refused(ref_again, "adopt already-adopted pane twice")
        self.assertFalse((self.lanes / "second-adopt.lane").exists())

        # 4. Duplicate --name (lane or mirror), invalid --name, dead pane, caller's own pane -> refused.
        for label, argv in (
            ("duplicate lane name", ("adopt", "w2:p70", "--name", "existing-1")),
            ("duplicate mirror name", ("adopt", "w2:p70", "--name", "remote-m")),
            ("invalid lane name", ("adopt", "w2:p70", "--name", "BAD/NAME")),
            ("dead pane", ("adopt", "w1:p999", "--name", "ghost-adopt")),
            ("caller own pane", ("adopt", "w1:p1", "--name", "self-adopt")),
        ):
            with self.subTest(case=label):
                self.assert_refused(self.run_tool(*argv), label)
        for absent in ("ghost-adopt", "self-adopt"):
            self.assertFalse((self.lanes / f"{absent}.lane").exists())

        # 5. `--role coordinator` refused on adopt (Decision #4).
        ref_coord = self.run_tool("adopt", "w2:p70", "--name", "coord-adopt", "--role", "coordinator")
        out_coord = self.assert_refused(ref_coord, "adopt --role coordinator")
        self.assertIn("coordinator", out_coord.lower())
        self.assertFalse((self.lanes / "coord-adopt.lane").exists())

        # 6. Root-only (Decision #4): refused inside plain lane, valid depth-1 sub-coordinator, and depth-2 child.
        plain_env = self.lane_env("existing-1", existing_rec)
        for label, res in (
            ("plain lane adopt", self.run_tool("adopt", "w2:p70", "--name", "from-plain", **plain_env)),
            ("sub-coordinator adopt", self.run_in_pane(sub_rec["pane_id"], "adopt", "w2:p70", "--name", "from-sub", **sub_env)),
            ("depth-2 lane adopt", self.run_tool("adopt", "w2:p70", "--name", "from-child", **child_env)),
        ):
            with self.subTest(caller=label):
                self.assert_refused_one_line_root(res, label)
        for absent in ("from-plain", "from-sub", "from-child"):
            self.assertFalse((self.lanes / f"{absent}.lane").exists())
        self.assertNotEqual(child_rec["pane_id"], sub_rec["pane_id"])

    def test_cli_help_lists_role_handover_and_adopt(self) -> None:
        top = self.run_tool("--help")
        self.assertEqual(top.returncode, 0, top.stderr)
        for cmd in ("role", "handover", "adopt"):
            self.assertIn(cmd, top.stdout)

        role_h = self.run_tool("role", "--help")
        self.assertEqual(role_h.returncode, 0, role_h.stderr)
        self.assertIn("--same-vendor-approved", role_h.stdout)

        hand_h = self.run_tool("handover", "--help")
        self.assertEqual(hand_h.returncode, 0, hand_h.stderr)
        self.assertIn("--to", hand_h.stdout)

        adopt_h = self.run_tool("adopt", "--help")
        self.assertEqual(adopt_h.returncode, 0, adopt_h.stderr)
        self.assertIn("--name", adopt_h.stdout)
        self.assertRegex(adopt_h.stdout, r"(?i)guard:\s*none|exec-time")


class RexLaneRoleHandoverAdoptTests(_FlexAssertionsMixin, LaneRexTestCase):
    """Rex parity (and Rex <-> Herdr cross-backend handover) for #117."""

    def setUp(self) -> None:
        super().setUp()
        wrap_executable(self.bin, "rex", "rex-real", rex_local_route_wrapper(self.state))
        self.config_home = self.tmp / "config"
        write_config(self.config_home, "mux/routing.toml", FLEX_ROUTES)
        (self.bin / "wt").write_text(FAKE_WT)
        (self.bin / "wt").chmod(0o755)
        self.wt_log = self.tmp / "wt.log"
        self.add_block(OTHER_REX_BLOCK, label="root2")
        self.add_block(THIRD_REX_BLOCK, label="root3")
        self.payload = self.tmp / "note.txt"
        self.payload.write_text("rex payload\n")

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(
            XDG_CONFIG_HOME=str(self.config_home),
            FAKE_WT_DIR=str(self.tmp),
            FAKE_LOG=str(self.wt_log),
        )
        clean_lane_env(base)
        base.pop("MUX_GUARD_LANE_OWNERSHIP", None)
        return {**base, **extra}

    def lane_in_block(self, block_id: str, *args: str, **extra: str) -> subprocess.CompletedProcess[str]:
        return run_in_rex_block(self.state, block_id, HERDR_LANE, args, self.env(**extra))

    def sub_env(self, name: str, record: dict, **extra: str) -> dict[str, str]:
        return {
            "REX_BLOCK": str(record["pane_id"]),
            "LOOMATIC_LANE": name,
            "LOOMATIC_LANE_GENERATION": str(record.get("generation", "")),
            "LOOMATIC_LANE_ALLOW": ",".join(record.get("allow") or []),
            **extra,
        }

    def history(self, lane: str) -> list[dict]:
        shown = self.lane("history", lane, "--json")
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return json.loads(shown.stdout)

    def status_rows(self, *extra: str, **env: str) -> dict[str, dict]:
        shown = self.lane("status", "--json", *extra, **env)
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return {row["lane"]: row for row in json.loads(shown.stdout)}

    def spawn_existing_rex_block(self, block_id: str, *, kind: str = "claude", label: str = "manual-claude") -> int:
        """Start a real FAKE_AGENT process in an existing unadopted Rex block (no lane record)."""
        out = self.tmp / f"{block_id}.out"
        inp = self.tmp / f"{block_id}.in"
        inp.touch()
        agent_env = {**self.env(), "FAKE_AGENT_MODE": "idle", "FAKE_INPUT": str(inp), "REX_BLOCK": block_id}
        with out.open("ab") as handle:
            proc = subprocess.Popen(
                [str(self.bin / kind)], cwd=str(self.cwd), env=agent_env,
                stdin=subprocess.DEVNULL, stdout=handle, stderr=subprocess.STDOUT, start_new_session=True,
            )
        self.addCleanup(lambda p=proc.pid: hygiene.kill(p, group=True))
        with self.edit_state() as state:
            self.assertNotIn(block_id, state["blocks"], f"fixture block_id {block_id} collides with an existing block")
            state["blocks"][block_id] = {
                "window_id": f"window:{block_id.split(':')[-1]}",
                "session": SESSION,
                "pid": proc.pid,
                "out": str(out),
                "in": str(inp),
                "label": label,
                "cwd": str(self.cwd),
            }
            state["pids"].append(proc.pid)
        ready = self.wait_until(lambda: out.exists() and "state=idle" in out.read_text(errors="replace"), timeout=10.0)
        self.assertTrue(ready, f"fake agent in {block_id} never reported idle")
        return proc.pid

    def test_rex_role_updates_vendor_recheck_coordinator_refusal_and_ownership(self) -> None:
        repo = git_repo(self.tmp / "rex-repo", None)

        # Basic re-role on Rex updates record, status and history.
        self.start("rex-r", kind="claude")
        before = self.history("rex-r")
        ok = self.lane("role", "rex-r", "writer")
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertEqual(self.record("rex-r").get("role"), "writer")
        self.assertEqual(self.status_rows()["rex-r"].get("role"), "writer")
        self.assertTrue(non_normal_events(before, self.history("rex-r")))

        # Writer/test-author same-vendor conflict refused unless --same-vendor-approved.
        self.assertEqual(
            self.lane("start", "impl-rx", "--role", "writer", "--wt-branch", "feat/rx",
                      "--cwd", str(repo), "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        self.assertEqual(self.lane("close", "impl-rx").returncode, 0)
        self.assertEqual(
            self.lane("start", "cand-rx", "--kind", "claude", "--wt-branch", "feat/rx",
                      "--cwd", str(repo), "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        refused = self.lane("role", "cand-rx", "test-author")
        out_ref = self.assert_refused(refused, "rex same-vendor re-role to test-author")
        self.assertIn("--same-vendor-approved", out_ref)
        self.assertNotEqual(self.record("cand-rx").get("role"), "test-author")

        approved = self.lane("role", "cand-rx", "test-author", "--same-vendor-approved")
        self.assertEqual(approved.returncode, 0, approved.stdout + approved.stderr)
        self.assertIn("SAME VENDOR", approved.stdout + approved.stderr)
        self.assertEqual(self.record("cand-rx").get("role"), "test-author")
        self.assertIs((self.record("cand-rx").get("vendors") or {}).get("same_vendor_approved"), True)

        # Coordinator promotion & demotion refused.
        self.assertEqual(
            self.lane("start", "sub-rx", "--role", "coordinator", "--cwd", str(self.cwd),
                      "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        sub_rec = self.record("sub-rx")
        sub_env = self.sub_env("sub-rx", sub_rec)
        self.assert_refused(self.lane("role", "rex-r", "coordinator"), "rex promote to coordinator")
        self.assert_refused(self.lane("role", "sub-rx", "writer"), "rex demote coordinator")
        self.assertEqual(self.record("sub-rx").get("role"), "coordinator")
        self.assertIs(self.record("sub-rx").get("orchestrate"), True)

        # lane_ownership on Rex `lane role`.
        self.assert_refused_ownership(
            self.lane("role", "rex-r", "review", REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce"),
            CALLER, "rex enforce role",
        )
        before_w = self.history("rex-r")
        warned = self.lane("role", "rex-r", "review", REX_BLOCK=OTHER_REX_BLOCK)
        self.assert_warned_and_recorded(warned, CALLER, before_w, self.history("rex-r"), "rex warn role")
        self.assertEqual(self.record("rex-r").get("role"), "review")

        # Sub-coordinator can re-role own child, refused on root lane.
        self.assertEqual(
            self.lane_in_block(sub_rec["pane_id"], "start", "child-rx", "--kind", "claude",
                               "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **sub_env).returncode,
            0,
        )
        self.assertEqual(
            self.lane_in_block(sub_rec["pane_id"], "role", "child-rx", "ops", **sub_env).returncode,
            0,
        )
        self.assertEqual(self.record("child-rx").get("role"), "ops")
        self.assert_refused(
            self.lane_in_block(sub_rec["pane_id"], "role", "rex-r", "ops", MUX_GUARD_LANE_OWNERSHIP="off", **sub_env),
            "rex sub re-role root lane",
        )

    def test_rex_handover_root_sub_depth_subset_ownership_and_cross_backend(self) -> None:
        self.start("rex-h", kind="claude")
        self.assertEqual(
            self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge",
                      "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        self.assertEqual(
            self.lane("start", "sub-b", "--role", "coordinator", "--allow", "merge",
                      "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        sub_a = self.record("sub-a")
        sub_b = self.record("sub-b")
        sub_a_env = self.sub_env("sub-a", sub_a)

        # 1. Root CALLER -> OTHER_REX_BLOCK handover.
        before = self.history("rex-h")
        moved = self.lane("handover", "rex-h", "--to", OTHER_REX_BLOCK)
        self.assertEqual(moved.returncode, 0, moved.stdout + moved.stderr)
        self.assertEqual(self.record("rex-h").get("coordinator"), OTHER_REX_BLOCK)
        self.assertTrue(non_normal_events(before, self.history("rex-h")))
        self.assertNotIn("rex-h", self.status_rows())
        self.assertIn("rex-h", self.status_rows(REX_BLOCK=OTHER_REX_BLOCK))

        # lane_ownership enforce/warn/off when CALLER (now non-owner) tries to hand over rex-h.
        self.assert_refused_ownership(
            self.lane("handover", "rex-h", "--to", CALLER, MUX_GUARD_LANE_OWNERSHIP="enforce"),
            OTHER_REX_BLOCK, "rex enforce handover",
        )
        before_w = self.history("rex-h")
        warned = self.lane("handover", "rex-h", "--to", CALLER)
        self.assert_warned_and_recorded(warned, OTHER_REX_BLOCK, before_w, self.history("rex-h"), "rex warn handover")
        self.assertEqual(self.record("rex-h").get("coordinator"), CALLER)

        # 2. Into sub-a -> between sub-a and sub-b (ancestor direct in enforce) -> out to CALLER.
        before_sa = self.history("sub-a")
        self.assertEqual(self.lane("handover", "rex-h", "--to", "sub-a").returncode, 0)
        self.assertEqual((self.record("rex-h").get("coordinator"), self.record("rex-h").get("parent"),
                          self.record("rex-h").get("depth")), (sub_a["pane_id"], "sub-a", 2))
        self.assertIn("rex-h", json.dumps(non_normal_events(before_sa, self.history("sub-a"))))

        before_sb = self.history("sub-b")
        moved_ab = self.lane("handover", "rex-h", "--to", "sub-b", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(moved_ab.returncode, 0, moved_ab.stdout + moved_ab.stderr)
        self.assertEqual((self.record("rex-h").get("coordinator"), self.record("rex-h").get("parent"),
                          self.record("rex-h").get("depth")), (sub_b["pane_id"], "sub-b", 2))
        self.assertIn("rex-h", json.dumps(non_normal_events(before_sb, self.history("sub-b"))))

        moved_out = self.lane("handover", "rex-h", "--to", CALLER, MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(moved_out.returncode, 0, moved_out.stdout + moved_out.stderr)
        self.assertEqual((self.record("rex-h").get("coordinator"), self.record("rex-h").get("parent"),
                          self.record("rex-h").get("depth")), (CALLER, None, 1))

        # 3. Depth rule, subset rule, literal coordinator keyword, sub no-take-over.
        self.assert_refused(self.lane("handover", "sub-b", "--to", "sub-a"), "rex handover sub under sub")
        self.assertEqual(
            self.lane("start", "rex-priv", "--kind", "claude", "--allow", "merge,push-force",
                      "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        self.assert_refused(self.lane("handover", "rex-priv", "--to", "sub-a"), "rex handover subset rule")
        self.assert_refused(self.lane("handover", "rex-h", "--to", "coordinator"), "rex literal coordinator refused")
        self.assert_refused(
            self.lane_in_block(sub_a["pane_id"], "handover", "rex-h", "--to", "sub-a",
                               MUX_GUARD_LANE_OWNERSHIP="off", **sub_a_env),
            "rex sub cannot take over root lane",
        )

        # 4. Cross-backend handover: Rex lane -> live Herdr pane, and Herdr lane -> live Rex block.
        herdr_env = self.with_herdr(coordinator_alive=True, lanes=("herdr-l",))
        self.herdr_backend_lane_record("herdr-l", "w1:p2", coordinator=HERDR_COORDINATOR)

        rex_to_herdr = self.lane("handover", "rex-h", "--to", HERDR_COORDINATOR, **herdr_env)
        self.assertEqual(rex_to_herdr.returncode, 0, rex_to_herdr.stdout + rex_to_herdr.stderr)
        self.assertEqual(self.record("rex-h").get("coordinator"), HERDR_COORDINATOR)

        herdr_caller = {
            **herdr_env, "MUX_BACKEND": "herdr", "REX_BLOCK": "", "HERDR_ENV": "1",
            "HERDR_PANE_ID": HERDR_COORDINATOR, "CLAUDE_CODE_SESSION_ID": "herdr-coordinator-session",
        }
        herdr_to_rex = self.lane("handover", "herdr-l", "--to", CALLER, tool=HERDR_LANE, **herdr_caller)
        self.assertEqual(herdr_to_rex.returncode, 0, herdr_to_rex.stdout + herdr_to_rex.stderr)
        self.assertEqual(self.record("herdr-l").get("coordinator"), CALLER)

    def test_rex_adopt_without_restarting_guard_none_refusals_and_peer_roots(self) -> None:
        existing_rec = self.start("started-rx", kind="claude")
        self.assertEqual(
            self.lane("start", "sub-rx", "--role", "coordinator", "--cwd", str(self.cwd),
                      "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        sub_rec = self.record("sub-rx")
        sub_env = self.sub_env("sub-rx", sub_rec)

        pid1 = self.spawn_existing_rex_block("block:55-existing", kind="claude", label="manual-1")
        self.spawn_existing_rex_block("block:56-free", kind="claude", label="manual-2")
        self.spawn_existing_rex_block("block:57-mirror", kind="claude", label="mirrored")
        (self.lanes / "mirrored-rx.mirror").write_text(json.dumps({
            "pane_id": "block:57-mirror", "backend": "rex", "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "block:99-remote", "coordinator_host": "box2", "generation": "gm",
        }))

        # Clear Rex call log, adopt block:55-existing without restarting it.
        self.log.write_text("")
        adopted = self.lane("adopt", "block:55-existing", "--name", "adopted-rx", "--role", "review")
        out = adopted.stdout + adopted.stderr
        self.assertEqual(adopted.returncode, 0, out)
        self.assertRegex(out, r"(?i)guard:\s*none", f"rex adopt output must state guard: none:\n{out}")
        self.assertRegex(out, r"(?i)exec-time|retrofit", f"rex adopt output must explain exec-time guard cannot be retrofitted:\n{out}")

        # No window new / block close; original process still alive with exact same PID.
        calls = self.calls()
        self.assertFalse([c for c in calls if c[:2] == ["window", "new"]], f"rex adopt must not spawn window: {calls}")
        self.assertFalse([c for c in calls if c[:2] == ["block", "close"]], f"rex adopt must not close block: {calls}")
        os.kill(pid1, 0)

        rec = self.record("adopted-rx")
        self.assertEqual((rec.get("pane_id"), rec.get("backend"), rec.get("coordinator"),
                          rec.get("guard"), rec.get("role"), rec.get("depth")),
                         ("block:55-existing", "rex", CALLER, "none", "review", 1), rec)
        self.assertFalse(rec.get("orchestrate"))

        # `guard: none` visible in status (--json and text) and history (--json and text).
        rows = self.status_rows()
        self.assertEqual(rows["adopted-rx"].get("guard"), "none", rows["adopted-rx"])
        self.assertNotEqual(rows["started-rx"].get("guard"), "none", rows["started-rx"])
        status_text = self.lane("status").stdout
        self.assertIn("adopted-rx", status_text)
        self.assertRegex(status_text, r"(?i)guard:\s*none", status_text)

        hist_json = self.history("adopted-rx")
        self.assertTrue(hist_json)
        self.assertEqual(hist_json[0].get("guard"), "none", hist_json)
        hist_text = self.lane("history", "adopted-rx")
        self.assertEqual(hist_text.returncode, 0, hist_text.stdout + hist_text.stderr)
        self.assertRegex(hist_text.stdout, r"(?i)guard:\s*none", hist_text.stdout)

        # Refusals: already-lane block, already-adopted block, mirrored block, caller's own block, dead block, --role coordinator.
        for label, argv in (
            ("existing lane block", ("adopt", existing_rec["pane_id"], "--name", "dup-rx")),
            ("already adopted block", ("adopt", "block:55-existing", "--name", "dup-adopted")),
            ("mirrored block", ("adopt", "block:57-mirror", "--name", "dup-mirror")),
            ("caller own block", ("adopt", CALLER, "--name", "self-rx")),
            ("dead block", ("adopt", "block:99-missing", "--name", "ghost-rx")),
            ("role coordinator refused", ("adopt", "block:56-free", "--name", "coord-rx", "--role", "coordinator")),
        ):
            with self.subTest(case=label):
                self.assert_refused(self.lane(*argv), label)
        for absent in ("dup-rx", "dup-adopted", "dup-mirror", "self-rx", "ghost-rx", "coord-rx"):
            self.assertFalse((self.lanes / f"{absent}.lane").exists())

        # Root-only: sub-coordinator and plain lane refused.
        self.assert_refused_one_line_root(
            self.lane_in_block(sub_rec["pane_id"], "adopt", "block:56-free", "--name", "from-sub-rx", **sub_env),
            "rex sub adopt refused",
        )
        self.assertFalse((self.lanes / "from-sub-rx.lane").exists())

        # Owner-opened peer root (OTHER_REX_BLOCK, unadopted) stays allowed next to started, sub, and adopted lanes.
        peer_start = self.lane("start", "peer-rx", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", FAKE_AGENT_MODE="idle", REX_BLOCK=OTHER_REX_BLOCK)
        self.assertEqual(peer_start.returncode, 0, peer_start.stdout + peer_start.stderr)
        self.assertEqual(self.lane("close", "peer-rx", REX_BLOCK=OTHER_REX_BLOCK).returncode, 0)


if __name__ == "__main__":
    unittest.main()
