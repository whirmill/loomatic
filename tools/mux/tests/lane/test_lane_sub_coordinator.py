#!/usr/bin/env python3
"""Sub-coordinators (coordinator lanes), simplified (#159, owner decision D3).

Pins:
- A `coordinator` lane starts lanes of its own: each records depth (its own + 1), parent and its pane as
  coordinator (the starter, shown by `lane status`); a lane started without the role starts none, with nothing
  created.
- One depth check on the start path, the setting LANE_MAX_DEPTH (default 1, one level below the root): a coordinator
  lane at depth d starts lanes when d <= LANE_MAX_DEPTH and a coordinator lane only when d + 1 <= LANE_MAX_DEPTH.
- With the setting raised, nested coordinator lanes are covered by the `lane status` tree, `close --cascade`
  (deepest first; a working lane leaves its coordinator open), ancestor close and question escalation.
- A remote coordinator lane (forwarded, #220) starts lanes on its machine through its record there.
Their fixtures, and the other-root drive, cross-multiplexer, close-on-done, status and admission pins on
Rex and Herdr: test_lane_sub_coordinator_tree.py.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import unittest

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_sub_coordinator_tree import (  # noqa: E402
    IN_HERDR_PANE_RUNNER, OTHER_HERDR_PANE, OTHER_HERDR_SESSION, HerdrSubTestCase, RemoteHerdrTestCase, set_pane_pid,
)
from test_lane_core import TOOL, no_auto_prune, usage_rows, watch_marker  # noqa: E402

NO_AUTO_PRUNE = no_auto_prune()
DEEPER = {"LANE_MAX_DEPTH": "2"}


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()


class HerdrSubCoordinatorTests(HerdrSubTestCase):
    """Local Herdr coordinator lanes: start, depth, tree, cascade, escalation."""

    def setUp(self) -> None:
        super().setUp()
        self.env.pop("LANE_MAX_DEPTH", None)

    def start_sub_child(self, parent_env: dict[str, str], name: str, **env: str) -> tuple[dict, dict[str, str]]:
        """A coordinator lane started by coordinator lane `parent_env`, its pane bound to this process."""
        res = self.run_tool("start", name, "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                            **{**parent_env, **env})
        self.assertEqual(res.returncode, 0, f"start coordinator child {name} failed:\n{res.stdout}{res.stderr}")
        rec = self.record(name)
        set_pane_pid(self.pane_pids, rec["pane_id"], os.getpid())
        return rec, self.lane_env(name, rec)

    def status_rows(self, **env: str) -> dict[str, dict]:
        res = self.run_tool("status", "--json", **env)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        return {row["lane"]: row for row in json.loads(res.stdout)}

    def assert_refused_nothing_created(self, res, name: str, context: str) -> str:
        line = self.assert_refused_one_line_root(res, context)
        self.assertEqual(self.calls_of("tab create"), [], context)
        self.assertFalse((self.lanes / f"{name}/.meta/lane.json").exists(), context)
        return line

    def test_coordinator_lane_starts_and_drives_a_lane_and_status_shows_the_starter(self) -> None:
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        plain_rec = self.record("plain-1")
        self.assertEqual((plain_rec.get("depth"), plain_rec.get("parent"), plain_rec.get("orchestrate")),
                         (1, None, None), plain_rec)
        sub_rec, sub_env = self.start_sub("sub-a")
        self.assertEqual((sub_rec.get("role"), sub_rec.get("orchestrate"), sub_rec.get("depth"),
                          sub_rec.get("parent"), sub_rec.get("coordinator")),
                         ("coordinator", True, 1, None, "w1:p1"), sub_rec)
        child_rec, _ = self.start_child(sub_env, "child-1")
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator"),
                          child_rec.get("orchestrate")), (2, "sub-a", sub_rec["pane_id"], None), child_rec)

        # It drives its lane: send, wait on its result, close.
        res_file = self.cwd / "child1-result.md"
        res_file.write_text("RESULT: done\n")
        sent = self.run_tool("send", "child-1", "work", "--no-wait", "--until-file", str(res_file), **sub_env)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        res_file.write_text("done now\nRESULT: done\n")
        future = time.time() + 5
        os.utime(res_file, (future, future))
        waited = self.run_tool("wait", "child-1", "--foreground", "--until-file", str(res_file), **sub_env)
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)

        # The starter is shown: each row's coordinator pane, a coordinator lane's lanes with their parent.
        rows = self.status_rows()
        self.assertEqual((rows["sub-a"]["coordinator"], rows["child-1"]["coordinator"], rows["child-1"]["parent"]),
                         ("w1:p1", sub_rec["pane_id"], "sub-a"), rows)
        self.assertIn("  parent: sub-a (depth 2)", self.run_tool("status").stdout)
        # Another root's coordinator lane and its lane stay out of this root's tree, in --all.
        other_root = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        _, other_env = self.start_sub("other-sub", **other_root)
        self.start_child(other_env, "other-child")
        self.assertFalse({"other-sub", "other-child"} & set(self.status_rows()))
        every = {row["lane"] for row in json.loads(self.run_tool("status", "--all", "--json").stdout)}
        self.assertTrue({"other-sub", "other-child"} <= every, every)

        closed = self.run_tool("close", "child-1", **sub_env)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.lanes / "child-1/.meta/lane.json").exists())

    def test_a_lane_without_the_coordinator_role_starts_none_with_nothing_created(self) -> None:
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        _, sub_env = self.start_sub("sub-a")
        child_rec, child_env = self.start_child(sub_env, "child-1")
        # Bound to this process like the sub: only the record's role refuses them, not the process tree.
        for rec in (self.record("plain-1"), child_rec):
            set_pane_pid(self.pane_pids, rec["pane_id"], os.getpid())
        self.calls.unlink(missing_ok=True)
        for label, env in (("root's plain lane", self.lane_env("plain-1", self.record("plain-1"))),
                           ("sub's plain lane", child_env), ("sub's plain lane, raised limit", {**child_env, **DEEPER})):
            with self.subTest(caller=label):
                res = self.run_tool("start", "nope", "--kind", "claude", "--cwd", str(self.cwd), "--force", **env)
                self.assert_refused_nothing_created(res, "nope", label)

    def test_a_lane_of_every_harness_without_the_role_starts_none(self) -> None:
        """#167: only the root and coordinator lanes start lanes, a plain role check on the caller's own record,
        whichever harness runs in the lane: a plain Claude Code, Codex, Antigravity or Pi lane's `start` is refused
        in one line naming a root, with nothing created (no tab, no record)."""
        starts = {"claude": (), "codex": (), "agy": ("--model", "gemini-3.8-flash-high"),
                  "pi": ("--model", "openai-codex/gpt-6.1-sol")}
        for kind, extra in starts.items():
            started = self.run_tool("start", f"plain-{kind}", "--kind", kind, "--cwd", str(self.cwd), "--force",
                                    *extra)
            self.assertEqual(started.returncode, 0, f"{kind}: {started.stdout}{started.stderr}")
            self.assertEqual(self.record(f"plain-{kind}")["kind"], kind)
        self.calls.unlink(missing_ok=True)
        for kind in starts:
            with self.subTest(harness=kind):
                env = self.lane_env(f"plain-{kind}", self.record(f"plain-{kind}"))
                res = self.run_tool("start", f"nope-{kind}", "--kind", "claude", "--cwd", str(self.cwd), "--force",
                                    **env)
                self.assert_refused_nothing_created(res, f"nope-{kind}", f"a plain {kind} lane")

    def test_lane_max_depth_bounds_the_start_default_one_level_below_the_root(self) -> None:
        _, sub_env = self.start_sub("sub-a")
        self.calls.unlink(missing_ok=True)
        # Default: the root's coordinator lane starts no coordinator lane.
        refused = self.run_tool("start", "sub-b", "--role", "coordinator", "--cwd", str(self.cwd), "--force", **sub_env)
        self.assertIn("LANE_MAX_DEPTH=1", self.assert_refused_nothing_created(refused, "sub-b", "default depth"))
        # Raised: it does, at depth 2.
        sub_b, sub_b_env = self.start_sub_child(sub_env, "sub-b", **DEEPER)
        self.assertEqual((sub_b.get("depth"), sub_b.get("parent"), sub_b.get("orchestrate"), sub_b.get("role")),
                         (2, "sub-a", True, "coordinator"), sub_b)
        # A coordinator lane's coordinator child starts no lane at the default depth (2 > 1) ...
        self.calls.unlink(missing_ok=True)
        refused = self.run_tool("start", "grand-1", "--kind", "claude", "--cwd", str(self.cwd), "--force", **sub_b_env)
        self.assertIn("depth 2", self.assert_refused_nothing_created(refused, "grand-1", "depth 2 at default"))
        # ... and does with the setting raised, one deeper, but no coordinator lane beyond it (3 > 2).
        grand, _ = self.start_child(sub_b_env, "grand-1", **DEEPER)
        self.assertEqual((grand.get("depth"), grand.get("parent"), grand.get("coordinator")),
                         (3, "sub-b", sub_b["pane_id"]), grand)
        self.calls.unlink(missing_ok=True)
        refused = self.run_tool("start", "sub-c", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                                **{**sub_b_env, **DEEPER})
        self.assert_refused_nothing_created(refused, "sub-c", "coordinator at depth 3")
        # LANE_MAX_DEPTH=0: a root starts no coordinator lane; a value that is not a whole number is refused.
        for value in ("0", "-1", "two"):
            with self.subTest(LANE_MAX_DEPTH=value):
                res = self.run_tool("start", "sub-z", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                                    LANE_MAX_DEPTH=value)
                self.assertNotEqual(res.returncode, 0, res.stdout + res.stderr)
                self.assertIn("LANE_MAX_DEPTH", res.stdout + res.stderr)
                self.assertFalse((self.lanes / "sub-z/.meta/lane.json").exists())

    def test_raised_limit_subtree_shows_in_the_tree_and_closes_by_cascade(self) -> None:
        sub_a, sub_env = self.start_sub("sub-a")
        self.start_child(sub_env, "child-a1")
        sub_b, sub_b_env = self.start_sub_child(sub_env, "sub-b", **DEEPER)
        grand, grand_env = self.start_child(sub_b_env, "grand-1", **DEEPER)
        self.start_child(sub_b_env, "grand-2", **DEEPER)
        subtree = {"sub-a", "child-a1", "sub-b", "grand-1", "grand-2"}

        # The tree: the root sees every level, a coordinator lane the lanes under it, a plain lane itself.
        rows = self.status_rows()
        self.assertEqual(set(rows), subtree, rows)
        self.assertEqual((rows["grand-1"]["depth"], rows["grand-1"]["parent"]), (3, "sub-b"))
        text = self.run_tool("status").stdout
        self.assertLess(text.index("sub-a "), text.index("sub-b "), text)
        self.assertLess(text.index("sub-b "), text.index("grand-1 "), text)
        self.assertIn("  parent: sub-b (depth 3)", text)
        self.assertEqual(set(self.status_rows(**sub_env)), subtree)
        self.assertEqual(set(self.status_rows(**sub_b_env)), {"sub-b", "grand-1", "grand-2"})
        self.assertEqual(set(self.status_rows(**grand_env)), {"grand-1"})

        # The root closes a lane two levels below it as its ancestor.
        anc = self.run_tool("close", "grand-2")
        self.assertEqual(anc.returncode, 0, anc.stdout + anc.stderr)

        # Plain close refuses; --cascade closes the deepest first, then each coordinator lane.
        refused = self.run_tool("close", "sub-a")
        self.assertIn("--cascade", self.assert_refused_clean(refused, "close sub-a with live lanes"))
        self.calls.unlink(missing_ok=True)
        cascaded = self.run_tool("close", "sub-a", "--cascade")
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        closes = self.calls_of("pane close")
        for rec in (grand, sub_b, sub_a):
            self.assertIn(f"herdr pane close {rec['pane_id']}", closes)
        order = [closes.index(f"herdr pane close {rec['pane_id']}") for rec in (grand, sub_b, sub_a)]
        self.assertEqual(order, sorted(order), closes)
        for name in subtree:
            self.assertFalse((self.lanes / f"{name}/.meta/lane.json").exists(), name)

    def test_cascade_leaves_a_coordinator_open_while_a_lane_works(self) -> None:
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, _ = self.start_child(sub_env, "child-1")
        self.set_status("child-1", "working")
        partial = self.run_tool("close", "sub-a", "--cascade")
        self.assertNotEqual(partial.returncode, 0, partial.stdout + partial.stderr)
        self.assertIn("child-1", partial.stdout + partial.stderr)
        self.assertTrue((self.lanes / "child-1/.meta/lane.json").exists())
        self.assertTrue((self.lanes / "sub-a/.meta/lane.json").exists(), "sub-a must stay open while a lane works")
        self.set_status("child-1", "idle")
        self.calls.unlink(missing_ok=True)
        cascaded = self.run_tool("close", "sub-a", "--cascade")
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        closes = self.calls_of("pane close")
        self.assertLess(closes.index(f"herdr pane close {child_rec['pane_id']}"),
                        closes.index(f"herdr pane close {sub_rec['pane_id']}"), closes)
        # #159: --force with --cascade applies to the lanes it closes first: a working one closes too.
        forced_rec, forced_env = self.start_sub("sub-f")
        working_rec, _ = self.start_child(forced_env, "child-f")
        self.set_status("child-f", "working")
        refused = self.run_tool("close", "sub-f", "--cascade")
        self.assertNotEqual(refused.returncode, 0, refused.stdout + refused.stderr)
        self.assertIn("child-f: still working", refused.stdout)
        self.assertIn("--force", refused.stdout)
        self.assertTrue((self.lanes / "sub-f/.meta/lane.json").exists())
        self.calls.unlink(missing_ok=True)
        forced = self.run_tool("close", "sub-f", "--cascade", "--force")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("child-f: pane", forced.stdout)
        self.assertFalse((self.lanes / "child-f/.meta/lane.json").exists())
        self.assertFalse((self.lanes / "sub-f/.meta/lane.json").exists())
        closes = self.calls_of("pane close")
        self.assertLess(closes.index(f"herdr pane close {working_rec['pane_id']}"),
                        closes.index(f"herdr pane close {forced_rec['pane_id']}"), closes)
        forced_child = usage_rows(self.lanes, "child-f")[-1]  # the usage log (#234 B5: was the lane's .events)
        self.assertEqual((forced_child["ev"], forced_child.get("forced")), ("close", True))

    def test_a_lanes_question_wakes_its_coordinator_lane_at_each_level(self) -> None:
        _, sub_env = self.start_sub("sub-a")
        sub_b, sub_b_env = self.start_sub_child(sub_env, "sub-b", **DEEPER)
        grand, grand_env = self.start_child(sub_b_env, "grand-1", **DEEPER)
        for parent_env, lane, lane_env, question in ((sub_b_env, "grand-1", grand_env, "which base, grand?"),
                                                     (sub_env, "sub-b", sub_b_env, "which base, sub-b?")):
            with self.subTest(lane=lane):
                watch = subprocess.Popen([sys.executable, str(TOOL), "watch", lane, "--foreground", "--timeout-min",
                                          "0.5"], env={**self.env, **parent_env}, stdout=subprocess.PIPE,
                                         stderr=subprocess.PIPE, text=True, start_new_session=True)
                self.addCleanup(hygiene.end_group, watch)
                deadline = time.monotonic() + 15
                while not watch_marker(self.lanes, lane).exists() and watch.poll() is None:
                    self.assertLess(time.monotonic(), deadline, f"the watch on {lane} never armed")
                    time.sleep(0.03)
                asked = self.run_tool("checkpoint", "--kind", "question", question, **lane_env)
                self.assertEqual(asked.returncode, 0, asked.stdout + asked.stderr)
                out, err = watch.communicate(timeout=40)
                self.assertIn(question, out + err)
                self.assertNotIn("timed out", out + err)


class RemoteHerdrSubCoordinatorTests(RemoteHerdrTestCase):
    """A remote coordinator lane (`--machine`, forwarded) on Herdr: its record there grants it on its machine."""

    def test_remote_herdr_sub_records_and_authorizes_children(self) -> None:
        """Starting a remote Herdr sub writes role=coordinator, orchestrate=true, depth=1 in its start record
        there and its pointer here; on the remote machine the sub starts depth-2 children by that record."""
        started = self.run_tool("start", "sub-r", "--role", "coordinator", "--machine", "box2",
                                "--cwd", str(self.worktree))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        rec = self.pointer("sub-r")
        mirror = json.loads((self.peer / "sub-r/.meta/lane.json").read_text())
        for where, data in (("pointer", rec), ("record there", mirror)):
            self.assertEqual(data.get("role"), "coordinator", f"{where}: {data!r}")
            self.assertIs(data.get("orchestrate"), True, f"{where}: {data!r}")
            self.assertEqual(data.get("depth"), 1, f"{where}: {data!r}")
            self.assertIsNone(data.get("parent"), f"{where}: {data!r}")

        # On the remote machine (sub-r.lane there, only its pointer here): sub-r starts child-r.
        peer_sub_env = {
            "XDG_STATE_HOME": str(self.peer.parent),
            "FAKE_ON_PEER": "1",
            "HERDR_PANE_ID": mirror["pane_id"],
            "FAKE_PANE": mirror["pane_id"],
            "LOOMATIC_LANE": "sub-r",
            "LOOMATIC_LANE_GENERATION": mirror["generation"],
        }
        child = self.run_in_pane(mirror["pane_id"], "start", "child-r", "--kind", "claude",
                                 "--cwd", str(self.worktree), **peer_sub_env)
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_rec = json.loads((self.peer / "child-r/.meta/lane.json").read_text())
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator")),
                         (2, "sub-r", mirror["pane_id"]), child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Remote sub cannot start a third level.
        self.assert_refused_one_line_root(
            self.run_in_pane(mirror["pane_id"], "start", "sub-nested", "--role", "coordinator",
                             "--cwd", str(self.worktree), **peer_sub_env),
            "remote herdr sub starting coordinator",
        )
        # Depth-2 child on the remote machine cannot orchestrate.
        self.assert_refused_one_line_root(
            self.run_in_pane(child_rec["pane_id"], "start", "grand-r", "--kind", "claude", "--cwd", str(self.worktree),
                             **{**peer_sub_env, "LOOMATIC_LANE": "child-r",
                                "LOOMATIC_LANE_GENERATION": child_rec["generation"]}),
            "remote herdr depth-2 child",
        )

    def test_remote_coordinator_lane_sees_wakes_for_and_cascade_closes_its_nested_lanes(self) -> None:
        """On its machine, with LANE_MAX_DEPTH raised, a remote coordinator lane starts a coordinator lane, sees
        it and its lane in `lane status`, wakes for its question and closes it with its lane by --cascade."""
        started = self.run_tool("start", "sub-r", "--role", "coordinator", "--machine", "box2",
                                "--cwd", str(self.worktree))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        mirror = json.loads((self.peer / "sub-r/.meta/lane.json").read_text())
        peer = {"XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1", **DEEPER}

        def inside(name: str, record: dict) -> dict[str, str]:
            return {**peer, "HERDR_PANE_ID": record["pane_id"], "FAKE_PANE": record["pane_id"],
                    "LOOMATIC_LANE": name, "LOOMATIC_LANE_GENERATION": record["generation"]}

        sub_env = inside("sub-r", mirror)
        res = self.run_in_pane(mirror["pane_id"], "start", "child-c", "--role", "coordinator",
                               "--cwd", str(self.worktree), **sub_env)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        child = json.loads((self.peer / "child-c/.meta/lane.json").read_text())
        self.assertEqual((child.get("depth"), child.get("parent"), child.get("orchestrate")), (2, "sub-r", True))
        child_env = inside("child-c", child)
        res = self.run_in_pane(child["pane_id"], "start", "grand-r", "--kind", "claude",
                               "--cwd", str(self.worktree), **child_env)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        grand = json.loads((self.peer / "grand-r/.meta/lane.json").read_text())
        self.assertEqual((grand.get("depth"), grand.get("parent")), (3, "child-c"))

        res = self.run_in_pane(mirror["pane_id"], "status", "--json", **sub_env)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertEqual({row["lane"] for row in json.loads(res.stdout)}, {"sub-r", "child-c", "grand-r"})

        watch = subprocess.Popen([sys.executable, "-c", IN_HERDR_PANE_RUNNER, str(self.pane_pids), mirror["pane_id"],
                                  sys.executable, str(TOOL), "watch", "child-c", "--foreground", "--timeout-min", "0.5"],
                                 env={**self.env, **sub_env}, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                 start_new_session=True)
        self.addCleanup(hygiene.end_group, watch)
        deadline = time.monotonic() + 15
        while not watch_marker(self.peer, "child-c").exists() and watch.poll() is None:
            self.assertLess(time.monotonic(), deadline, "the watch on child-c never armed")
            time.sleep(0.03)
        asked = self.run_in_pane(child["pane_id"], "checkpoint", "--kind", "question", "remote question?",
                                 **child_env)
        self.assertEqual(asked.returncode, 0, asked.stdout + asked.stderr)
        out, err = watch.communicate(timeout=40)
        self.assertIn("remote question?", out + err)

        res = self.run_in_pane(mirror["pane_id"], "close", "child-c", "--cascade", **sub_env)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertFalse((self.peer / "grand-r/.meta/lane.json").exists())
        self.assertFalse((self.peer / "child-c/.meta/lane.json").exists())


if __name__ == "__main__":
    unittest.main()
