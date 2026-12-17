#!/usr/bin/env python3
"""lane status (with the caller's own pane), the usage log's jq recipe, read and checkpoint."""
from __future__ import annotations

import hashlib
import json
import re
import shutil
import subprocess
import sys
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from gate_python import system_path
from loomatic_testkit.constants import constants
from test_lane_core import LifecycleTestCase, ROOT, TOOL, no_auto_prune, usage_rows  # noqa: E402

RECIPE_DOC = ROOT / "docs/orchestration-coordination.md"


def usage_recipe() -> str:
    """The usage-log jq recipe (#234 C1): RECIPE_DOC's one `sh` block defining lane_timeline and lane_starts."""
    blocks = re.findall(r"^```sh\n(.*?)^```$", RECIPE_DOC.read_text(encoding="utf-8"), re.M | re.S)
    found = [block for block in blocks if "lane_timeline() {" in block and "lane_starts() {" in block]
    assert len(found) == 1, f"{len(found)} sh blocks of {RECIPE_DOC.name} define lane_timeline and lane_starts"
    return found[0]


class LifecycleStatusTests(LifecycleTestCase):
    """status, the usage log's jq recipe, read, checkpoint."""

    def test_status_names_your_own_pane_by_session_not_the_inherited_pane_id(self) -> None:
        """#234: `status` names the caller's own pane (the retired `whoami`'s): its agent session's pane, never the
        inherited HERDR_PANE_ID (w9:p9 here); with --json on stderr, stdout the rows' JSON alone; one it cannot tell
        is "unknown" with the reason, never a refusal."""
        result = self.run_tool("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[0],
                         "own pane: w1:p1  tab w1:t1  workspace w1  label coordinator", result.stdout)
        # agy exports its conversation, the session Herdr records for it.
        agy = self.run_tool("status", CLAUDE_CODE_SESSION_ID="", ANTIGRAVITY_CONVERSATION_ID="own-session")
        self.assertEqual(agy.stdout.splitlines()[:1], ["own pane: w1:p1  tab w1:t1  workspace w1  label coordinator"],
                         agy.stdout + agy.stderr)
        as_json = self.run_tool("status", "--json")
        self.assertEqual(json.loads(as_json.stdout), [])
        self.assertIn("own pane: w1:p1  tab w1:t1", as_json.stderr)
        lost = self.run_tool("status", CLAUDE_CODE_SESSION_ID="other", HERDR_PANE_ID="w9:p9")
        self.assertEqual(lost.returncode, 0, lost.stderr)
        self.assertTrue(lost.stdout.startswith("own pane: unknown (cannot find your own Herdr pane"), lost.stdout)
        self.assertIn("Pass --workspace", lost.stdout.splitlines()[0])

    def test_a_flat_record_from_the_previous_layout_is_named_not_read(self) -> None:
        """#234 (13d): a lane's start record is in its lane directory (<lane>/.meta/lane.json); a flat <lane>.lane or
        <lane>.forward the previous layout left is never read as a lane: `status` lists no row for it and names the
        file with what to do, and `start` refuses its name (the lane it names may still run) before opening a tab."""
        lanes = self.base / "xdg/lane"
        lanes.mkdir(parents=True)
        (lanes / "lane-old.lane").write_text(json.dumps({
            "pane_id": "w1:p5", "coordinator": "w1:p1", "kind": "claude", "cwd": str(self.cwd), "backend": "herdr",
            "generation": "0" * 16, "started": 1.0}))
        (lanes / "lane-far.forward").write_text(json.dumps({"machine": "box2", "pane_id": "w1:p6", "target": "box2"}))
        as_json = self.run_tool("status", "--all", "--json")
        self.assertEqual(as_json.returncode, 0, as_json.stderr)
        self.assertEqual(json.loads(as_json.stdout), [])
        self.assertIn("warning: lane-far.forward, lane-old.lane in ", as_json.stderr)
        self.assertIn("never read by this version: close that lane with the previous version, or remove the file",
                      as_json.stderr)
        shown = self.run_tool("status", "--all")
        self.assertIn("lane-old.lane", shown.stdout)
        self.assertNotIn("lane-old  w1:p5", shown.stdout)
        refused = self.run_tool("start", "lane-old", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("lane-old: lane-old.lane in ", refused.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        # Refused first, before its workspace, cwd, billing or login is checked: no other error names it.
        for name, flat in (("lane-old", "lane-old.lane"), ("lane-far", "lane-far.forward")):
            with self.subTest(name=name):
                early = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.base / "absent"),
                                      "--workspace", "no-such-workspace")
                self.assertEqual(early.returncode, 1, early.stdout + early.stderr)
                self.assertEqual(early.stderr.strip().splitlines()[-1:], [
                    f"lane start: {name}: {flat} in {lanes}: a lane record of the previous layout (before one directory "
                    "per lane), never read by this version: close that lane with the previous version, or remove "
                    "the file"], early.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        started = self.run_tool("start", "lane-new", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stderr)
        self.assertTrue((lanes / "lane-new/.meta/lane.json").is_file())
        self.assertFalse((lanes / "lane-new.lane").exists())
        self.assertEqual(json.loads((lanes / "lane-old.lane").read_text())["pane_id"], "w1:p5")  # never touched

    def test_an_unknown_own_pane_explains_the_recovery(self) -> None:
        result = self.run_tool("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd),
                               CLAUDE_CODE_SESSION_ID="other", HERDR_PANE_ID="w9:p9")
        self.assertEqual(result.returncode, 1)
        self.assertIn("Pass --workspace", result.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        explicit = self.run_tool("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd), "--workspace", "w1",
                                 CLAUDE_CODE_SESSION_ID="other", HERDR_PANE_ID="w9:p9")
        self.assertEqual(explicit.returncode, 0, explicit.stderr)

    def test_status_of_a_lane_on_an_unreachable_local_herdr_names_herdr_status(self) -> None:
        started = self.run_tool("start", "lane-s", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stderr)
        real = self.bin_dir / "herdr-real"
        (self.bin_dir / "herdr").rename(real)
        (self.bin_dir / "herdr").write_text('#!/bin/sh\nif [ -n "$FAKE_DOWN" ]; then echo \'{"error":{"code":'
                                           f'"server_unreachable"}}}}\' >&2; exit 1; fi\nexec "{real}" "$@"\n')
        (self.bin_dir / "herdr").chmod(0o755)
        rows = json.loads(self.run_tool("status", "--all", "--json", FAKE_DOWN="1").stdout)
        self.assertEqual([(row["lane"], row["state"]) for row in rows],
                         [("lane-s", "unknown: Herdr not reachable (herdr status)")])

    def test_status_lists_own_workspace_lanes_with_state_and_result(self) -> None:
        self.run_tool("start", "lane-s", "--kind", "claude", "--cwd", str(self.cwd))
        # Started from outside any pane (no coordinator) into another workspace: not this caller's.
        self.run_tool("start", "lane-o", "--kind", "codex", "--cwd", str(self.cwd), "--workspace", "w2",
                      CLAUDE_CODE_SESSION_ID="other", HERDR_PANE_ID="w9:p9")
        self.run_tool("start", "lane-g", "--kind", "pi", "--model", "openai-codex/gpt-6.1-sol", "--cwd", str(self.cwd))
        self.name_result("lane-s", self.result_file("RESULT: done\n"))
        self.run_tool("wait", "lane-s")
        state = json.loads(self.state.read_text())
        state["panes"] = [p for p in state["panes"] if p.get("agent") != "lane-g"]
        self.state.write_text(json.dumps(state))
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertEqual(sorted(rows), ["lane-g", "lane-s"])
        self.assertEqual(rows["lane-s"]["state"], "idle")
        self.assertEqual(rows["lane-s"]["result"], "RESULT: done")
        self.assertFalse(rows["lane-s"]["wait_armed"])
        self.assertIn("ends with 'RESULT: done'", rows["lane-s"]["last_event"])
        self.assertTrue(rows["lane-g"]["state"].startswith("gone"))
        everything = self.run_tool("status", "--all").stdout
        self.assertIn("lane-o  w1:p3  codex  idle  wait none", everything)
        self.assertIn(f"result: {self.cwd / 'result.md'}: RESULT: done", everything)
        # The next task's own result file (#234 B9: no longer the old file's line marked as from before the send).
        self.run_tool("send", "lane-s", "task 2", "--new-result", "--timeout-min", "0.01")
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertEqual(rows["lane-s"]["result"], "missing")
        self.assertNotEqual(rows["lane-s"]["result_file"], str(self.cwd / "result.md"))

    def test_status_shows_the_lane_heavy_slot_a_lane_holds(self) -> None:
        self.run_tool("start", "lane-h", "--kind", "claude", "--cwd", str(self.cwd))
        pane = next(p["pane_id"] for p in self.panes() if p.get("label") == "lane-h")
        release = self.cwd / "release"
        heavy = TOOL.with_name("lane-heavy")
        holder = subprocess.Popen([sys.executable, str(heavy), sys.executable, "-c",
                                   "import os, time\nend = time.time() + 30\n"
                                   f"while not os.path.exists({str(release)!r}) and time.time() < end: time.sleep(0.05)"],
                                  env={**self.env, "HERDR_PANE_ID": pane, "LANE_HEAVY_MAX": "2"}, cwd=self.cwd)
        try:
            deadline = time.monotonic() + 10
            while not list(Path(self.env["LANE_HEAVY_DIR"]).glob("slot-*.json")) and time.monotonic() < deadline:
                time.sleep(0.05)
            real = {"LANE_HEAVY_MAX": "2", **constants({"mux_lane.api.HEAVY_BIN": str(heavy), "mux_heavy.CPU_SAMPLE_S": 0})}
            rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json", **real).stdout)}
            self.assertEqual([(slot["slot"], slot["pid"]) for slot in rows["lane-h"]["heavy"]], [(1, holder.pid)])
            text = self.run_tool("status", **real).stdout
            self.assertIn(f"  heavy: slot 1  pid {holder.pid}", text)
            self.assertIn("lane-heavy: 1/2 slots busy, load", text)
        finally:
            release.touch()
            holder.wait(timeout=10)

    def test_status_flags_lanes_waiting_for_input_or_without_a_wait(self) -> None:
        for lane in ("lane-b", "lane-w", "lane-i", "lane-a", "lane-q"):
            self.assertEqual(self.run_tool("start", lane, "--kind", "claude", "--cwd", str(self.cwd), "--force")
                             .returncode, 0)
        result = self.result_file("findings\n")
        self.name_result("lane-i", result)
        self.run_tool("send", "lane-i", "go", "--timeout-min", "0.01")
        self.set_status("lane-b", "blocked")
        self.set_status("lane-w", "working")
        self.set_status("lane-a", "working")
        # lane-a has an armed wait: a live process that is a lane wait on it.
        armed = subprocess.Popen(["sh", "-c", "sleep 30; :", "lane", "wait", "lane-a"])
        try:
            pid = self.base / "xdg/lane/lane-a/.meta/pid"
            pid.write_text(json.dumps({"pid": armed.pid, "lane": "lane-a"}))
            rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
            self.assertEqual(rows["lane-b"]["marks"], ["WAITING FOR INPUT", "NO WAIT ARMED"])
            self.assertIn("lane read lane-b", rows["lane-b"]["warnings"][0])
            self.assertEqual(rows["lane-w"]["marks"], ["NO WAIT ARMED"])
            self.assertIn("never `... &`", rows["lane-w"]["warnings"][0])
            self.assertEqual(rows["lane-i"]["marks"], ["IDLE, NO RESULT"])
            self.assertIn("re-arm with lane wait lane-i", rows["lane-i"]["warnings"][0])
            self.assertNotIn("--until-file", rows["lane-i"]["warnings"][0])
            self.assertEqual((rows["lane-a"]["marks"], rows["lane-a"]["warnings"], rows["lane-a"]["wait_armed"]),
                             ([], [], True))
            self.assertEqual(rows["lane-q"]["marks"], [])  # idle and never sent to: nothing to flag
            text = self.run_tool("status").stdout
            self.assertIn("lane-b  w1:p2  claude  blocked  wait none  [WAITING FOR INPUT]  [NO WAIT ARMED]", text)
            self.assertIn("  warning: lane-w is working and no wait is armed", text)
            self.assertTrue(text.rstrip().endswith("warning: 3 lane(s) need you: lane-b, lane-i, lane-w "
                                                   "(see each warning above)"), text)
            # A fresh result with no wait is "result unread", not "idle, no result".
            result.write_text("RESULT: done\n")
            rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
            self.assertEqual(rows["lane-i"]["marks"], ["result unread (no wait armed)"])
        finally:
            armed.kill()
            armed.wait()

    def test_status_flags_only_what_the_coordinator_was_not_told(self) -> None:
        """A result a wait delivered is no "result unread" once that wait is gone (#234 B5: delivered is read, no
        RESULT UNACKED or told line; the record's `delivered` and the caller's cursor say it)."""
        self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        result = self.result_file("")
        # Given a task first: its assignment record keeps what was delivered (a lane never sent to has none).
        self.name_result("lane-t", result)
        self.assertEqual(self.run_tool("send", "lane-t", "go", "--no-wait").returncode, 0)
        time.sleep(0.01)
        result.write_text("RESULT: done\n")
        told = self.run_tool("wait", "lane-t")
        self.assertIn("ends with 'RESULT: done'", told.stdout)
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["marks"], row["owed"]), ([], []))
        self.assertNotIn("told", row)
        text = self.run_tool("status").stdout
        self.assertNotIn("UNACKED", text)
        self.assertNotIn("not told yet", text)
        self.assertEqual(self.run_tool("result", "lane-t").returncode, 0)
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["marks"], row["owed"]), ([], []))
        # Rewritten since it was told: news again.
        result.write_text("more\nRESULT: done\n")
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["marks"], row["owed"]), (["result unread (no wait armed)"], ["result"]))
        self.assertIn("  not told yet: result (no wait armed)", self.run_tool("status").stdout)
        # A once-per-send outcome already told is not owed again; one never told is. A lane given a task with no
        # result file (its assignment names none: an addendum to lane-t would keep lane-t's).
        self.run_tool("close", "lane-t")
        self.run_tool("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        record = self.record("lane-u")
        record.pop("result_file", None)
        (self.base / "xdg/lane/lane-u/.meta/lane.json").write_text(json.dumps(record))
        self.run_tool("send", "lane-u", "go", "--no-wait")
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["situation"], row["owed"]), ("settled", ["settled"]))
        # Told to this caller (w9:p9): its cursor of the send holds it (#234 B5: was the send marker's `reported`).
        meta = self.base / "xdg/lane/lane-u/.meta"
        held = json.loads((meta / "assignment.json").read_text())
        (meta / "cursor-w9:p9").write_text(json.dumps({"caller": "w9:p9", "send_id": held["send_id"],
                                                       "sent": held["sent"], "reported": ["settled"]}))
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["situation"], row["owed"]), ("settled", []))

    def recipe(self, script: str, drop: str | None = None) -> subprocess.CompletedProcess[str]:
        """`script` after docs/orchestration-coordination.md's usage-log jq recipe (its `sh` block; without its lines
        holding `drop`), run by `sh` in this test's environment: its state directory, jq on PATH."""
        jq = shutil.which("jq")
        self.assertIsNotNone(jq, "the usage-log recipe needs jq on PATH")
        recipe = "\n".join(line for line in usage_recipe().splitlines() if drop is None or drop not in line)
        env = {**self.env, "PATH": system_path(Path(jq).parent), "LC_ALL": "C"}
        return subprocess.run(["sh", "-c", f"{recipe}\n{script}"], env=env, capture_output=True, text=True,
                              check=False, timeout=60)

    def test_the_documented_jq_recipe_shows_a_lanes_timeline_and_a_days_starts(self) -> None:
        """#234 C1: `lane history` retired; the usage log's rows about a lane (start, send, wait armed, delivered
        outcome, close: never a body) are read by the documented jq recipe, here on the log these commands wrote:
        a lane's timeline since its last start (every lane of that name without the rindex line), the rotation
        first and a line that is not JSON skipped, and a day's starts (today by default; `forced` for a start over the
        cap; a start row without a string time skipped). The log alone, before its first rotation, is no error."""
        lanes = self.base / "xdg/lane"
        self.run_tool("start", "lane-y", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        sent = self.run_tool("send", "lane-y", "the prompt body", "--no-wait", "--new-result")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        result = Path(json.loads((lanes / "lane-y/.meta/assignment.json").read_text())["result_path"])
        time.sleep(0.01)
        result.write_text("secret body line\nRESULT: done\n")  # the lane's result
        waited = self.run_tool("wait", "lane-y", "--timeout-min", "0.5")
        self.assertIn("RESULT: done", waited.stdout, waited.stdout + waited.stderr)
        sha = hashlib.sha256(result.read_bytes()).hexdigest()
        rows = usage_rows(lanes, "lane-y")
        self.assertEqual([row["ev"] for row in rows], ["start", "send", "arm", "deliver"])  # arm: the wait
        self.assertEqual((rows[0]["kind"], rows[0]["backend"], rows[0]["caller"]), ("claude", "herdr", "w1:p1"))
        self.assertEqual((rows[1]["caller"], rows[1]["armed"]), ("w9:p9", False))
        self.assertEqual((rows[3]["outcome"], rows[3].get("result_sha256"), rows[3]["caller"]), ("result", sha, "w9:p9"))
        for text in ("secret body", "the prompt body"):
            self.assertNotIn(text, (lanes / "events.jsonl").read_text())
        timeline = self.recipe("lane_timeline lane-y")
        self.assertEqual(timeline.returncode, 0, timeline.stderr)
        shown = [line.split("\t") for line in timeline.stdout.splitlines()]
        self.assertEqual([(when, ev) for when, ev, _ in shown], [(row["ts"], row["ev"]) for row in rows])
        self.assertLessEqual({"kind=claude", "backend=herdr", "caller=w1:p1"}, set(shown[0][2].split(" ")))
        self.assertLessEqual({"outcome=result", f"result_sha256={sha}", "caller=w9:p9"}, set(shown[3][2].split(" ")))
        self.assertNotIn("machine=", timeline.stdout)
        # No rotation yet (no events.jsonl.1): the recipe's reader still succeeds.
        self.assertFalse((lanes / "events.jsonl.1").exists())
        self.assertEqual(self.recipe("usage_log > /dev/null && echo read").stdout, "read\n")
        # The log rotated (events.jsonl.1), a line that is not JSON, start rows without a string time, a second lane
        # of that name and another lane, started over the cap (lane-y live, a budget of 1) with --force.
        self.run_tool("close", "lane-y")
        (lanes / "events.jsonl").rename(lanes / "events.jsonl.1")
        with (lanes / "events.jsonl.1").open("a") as log:
            log.write('not json\n{"ev": "start"}\n{"ev": "start", "ts": 5, "target": {"x": 1}}\n')
        self.run_tool("start", "lane-y", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        over = self.run_tool("start", "lane-z", "--kind", "codex", "--cwd", str(self.cwd), "--share-cwd", "--force",
                             FAKE_BUDGET="1")
        self.assertIn("at the cap, started with --force", over.stdout, over.stdout + over.stderr)
        rows = usage_rows(lanes, "lane-y")
        self.assertEqual([row["ev"] for row in rows], ["start"])  # the earlier ones are in events.jsonl.1 now
        timeline = self.recipe("lane_timeline lane-y")
        self.assertEqual([line.split("\t")[:2] for line in timeline.stdout.splitlines()], [[rows[0]["ts"], "start"]])
        whole = self.recipe("lane_timeline lane-y", drop="rindex")
        self.assertEqual([line.split("\t")[1] for line in whole.stdout.splitlines()],
                         ["start", "send", "arm", "deliver", "close", "start"], whole.stderr)
        # A day's starts: the three, with harness, backend, caller and `forced` as their rows say (each day they fall
        # on, should the test cross a UTC midnight); none on another day.
        rotated = [json.loads(line) for line in (lanes / "events.jsonl.1").read_text().splitlines()[:-3]]
        starts = [row for row in [*rotated, *usage_rows(lanes)] if row["ev"] == "start"]
        self.assertEqual([(row["target"], bool(row.get("forced"))) for row in starts],
                         [("lane-y", False), ("lane-y", False), ("lane-z", True)])
        listed: list[str] = []
        for day in sorted({row["ts"][:10] for row in starts}):
            done = self.recipe(f"lane_starts {day}")
            self.assertEqual(done.returncode, 0, done.stderr)
            listed += done.stdout.splitlines()
        self.assertEqual(listed, ["\t".join((row["ts"], row["target"], row["kind"], row["backend"], row["caller"],
                                             "forced" if row.get("forced") else "")) for row in starts])
        self.assertEqual([line.split("\t")[-1] for line in listed], ["", "", "forced"])
        none = self.recipe("lane_starts 1999-01-01")
        self.assertEqual((none.returncode, none.stdout), (0, ""), none.stderr)
        self.assertEqual(self.recipe('[ "$(lane_starts)" = "$(lane_starts "$(date -u +%F)")" ] && echo same').stdout,
                         "same\n")

    def test_read_prints_the_lanes_recent_screen(self) -> None:
        self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        result = self.run_tool("read", "lane-r", "--lines", "40")
        self.assertEqual((result.returncode, result.stdout), (0, "  Opus 5.5 · Claude Max\n"), result.stderr)
        self.assertEqual(self.calls_of("agent read")[-1], "herdr agent read lane-r --source recent-unwrapped --lines 40")
        # Read-only: it runs inside a lane too.
        self.assertEqual(self.run_tool("read", "lane-r", LOOMATIC_LANE="lane-r").returncode, 0)
        self.assertEqual(self.run_tool("read", "lane-r", "--lines", "0").returncode, 2)

    def test_checkpoint_from_a_lane_pane_records_and_notifies_on_its_machine(self) -> None:
        self.assertEqual(self.run_tool("start", "lane-c", "--kind", "claude", "--cwd", str(self.cwd)).returncode, 0)
        pane = self.panes()[-1]["pane_id"]
        lane_env = {"CLAUDE_CODE_SESSION_ID": "lane-session", "HERDR_PANE_ID": pane}
        result = self.run_tool("checkpoint", "night lanes may be released", **lane_env)
        self.assertEqual(result.returncode, 0, result.stderr)
        log = self.base / "xdg/lane/lane-c/.meta/checkpoints"
        self.assertIn(f"checkpoint recorded for lane lane-c in {log}", result.stdout)
        self.assertIn("Keep working.", result.stdout)
        entry = json.loads(log.read_text().splitlines()[-1])
        self.assertEqual((entry["pane"], entry["text"]), (pane, "night lanes may be released"))
        self.assertIn("herdr notification show Lane lane-c: checkpoint --body night lanes may be released",
                      self.calls_of("notification"))
        # On a lane's machine the start record lives with the coordinator: the agent name suffices.
        (self.base / "xdg/lane/lane-c/.meta/lane.json").unlink()
        text = self.base / "decision.md"
        text.write_text("pick a db:\npostgres or sqlite\n")
        remote = self.run_tool("checkpoint", "--file", str(text), **lane_env)
        self.assertEqual(remote.returncode, 0, remote.stderr)
        self.assertEqual(json.loads(log.read_text().splitlines()[-1])["text"], "pick a db:\npostgres or sqlite")

    def test_checkpoint_finds_a_local_lane_by_its_record_when_its_agent_has_no_name(self) -> None:
        self.assertEqual(self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd)).returncode, 0)
        state = json.loads(self.state.read_text())
        state["panes"][-1]["unnamed"] = True
        self.state.write_text(json.dumps(state))
        pane = state["panes"][-1]["pane_id"]
        result = self.run_tool("checkpoint", "x", CLAUDE_CODE_SESSION_ID="lane-session", HERDR_PANE_ID=pane)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.base / "xdg/lane/lane-r/.meta/checkpoints").exists())

    def test_checkpoint_outside_a_lane_explains_and_fails(self) -> None:
        coordinator = self.run_tool("checkpoint", "x")  # the coordinator's own pane: no agent name, no record
        self.assertEqual(coordinator.returncode, 1)
        self.assertIn("pane w1:p1 is not a lane", coordinator.stderr)
        self.assertIn("lane start names a lane's agent after the lane", coordinator.stderr)
        nowhere = self.run_tool("checkpoint", "x", CLAUDE_CODE_SESSION_ID="other", HERDR_PANE_ID="w7:p7")
        self.assertEqual(nowhere.returncode, 1)
        self.assertIn("not run from a Herdr pane", nowhere.stderr)
        self.assertIn("HERDR_PANE_ID=w7:p7", nowhere.stderr)
        for args in ((), ("x", "--file", "y"), ("  ",)):
            with self.subTest(args=args):
                self.assertEqual(self.run_tool("checkpoint", *args).returncode, 2)
        # No checkpoints file anywhere: a lane's (<lane>/.meta/checkpoints, #234) nor a flat one.
        self.assertEqual(list((self.base / "xdg/lane").rglob("*checkpoints*")), [])
        self.assertEqual(self.calls_of("notification"), [])

    def test_status_after_an_addendum_judges_the_lane_not_the_result_before_it(self) -> None:
        """#234 B9 review (blocking 1): after an addendum over a delivered `RESULT: BLOCKED`, the file unchanged, `lane
        status` takes that line for no result of the addendum (the record's `at_send`): an idle lane is "IDLE, NO
        RESULT", a blocked one is blocked, nothing is owed as a result; the lane's rewrite is news again."""
        self.run_tool("start", "lane-z", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        result = self.name_result("lane-z", self.result_file("RESULT: BLOCKED which port?\n"))
        told = self.run_tool("wait", "lane-z", "--timeout-min", "0.05")
        self.assertIn("ends with 'RESULT: BLOCKED which port?'", told.stdout, told.stdout + told.stderr)
        self.assertEqual(self.run_tool("send", "lane-z", "use 8080", "--no-wait").returncode, 0)
        self.set_status("lane-z", "idle")
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertNotEqual(row["situation"], "result", row)
        self.assertIn("IDLE, NO RESULT", row["marks"], row)
        self.assertNotIn("result", row["owed"], row)
        self.assertEqual(row["result"], "RESULT: BLOCKED which port? (from before the last send)", row)
        self.set_status("lane-z", "blocked")
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["situation"], row["marks"][:1]), ("blocked", ["WAITING FOR INPUT"]), row)
        self.set_status("lane-z", "idle")
        result.write_text("port 8080 set\nRESULT: done\n")
        [row] = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual((row["situation"], row["owed"], row["result"]), ("result", ["result"], "RESULT: done"), row)

    def test_send_waits_on_the_current_assignment_path(self) -> None:
        """Re-pinned from the recorded --until-file default (#234 B9): a plain send (an addendum) waits on the result
        file its lane's assignment record names, never on a start record's `result_file` an older engine kept; the
        line a wait gave this caller before does not count again, and idle alone does not end it."""
        self.run_tool("start", "lane-s", "--kind", "claude", "--cwd", str(self.cwd))
        older = self.base / "older-result.md"
        older.write_text("RESULT: done\n")
        start = self.base / "xdg/lane/lane-s/.meta/lane.json"
        start.write_text(json.dumps({**json.loads(start.read_text()), "result_file": str(older)}))
        result = self.result_file("RESULT: BLOCKED which port?\n")
        self.name_result("lane-s", result)
        told = self.run_tool("wait", "lane-s", "--timeout-min", "0.05")
        self.assertIn(f"{result} ends with 'RESULT: BLOCKED which port?'", told.stdout, told.stdout + told.stderr)
        sent = self.run_tool("send", "lane-s", "use 8080", "--timeout-min", "0.02")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("timed out", sent.stdout)  # the old BLOCKED line does not count, and idle alone does not end it
        self.assertIn("re-arm with lane wait lane-s or report", sent.stdout)
        self.assertNotIn(str(older), sent.stdout + sent.stderr)
        record = json.loads((self.base / "xdg/lane/lane-s/.meta/assignment.json").read_text())
        self.assertEqual(record["result_path"], str(result))


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
