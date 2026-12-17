#!/usr/bin/env python3
"""lane prune and the daily auto-prune."""
from __future__ import annotations

import contextlib
import json
import os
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
from fake_mux_fixtures import temporary_directory  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import TOOL, lane_module, no_auto_prune, wait_for  # noqa: E402


class PruneFixture(unittest.TestCase):
    """A temporary state directory with lane directories, for PruneTests and AutoPruneTests."""

    OLD = 30 * 86_400

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.base = Path(self.tmp.name).resolve()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        (bin_dir / "herdr").write_text("#!/bin/sh\necho '{\"error\":{\"code\":\"no_server\"}}' >&2\nexit 1\n")
        (bin_dir / "herdr").chmod(0o755)
        self.dir = self.base / "xdg/lane"
        self.dir.mkdir(parents=True)
        self.env = {**os.environ, "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
                    "XDG_STATE_HOME": str(self.base / "xdg"), "HOME": str(self.base / "home"),
                    "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock")}
        for key in ("LOOMATIC_LANE", "LANE_PRUNE_DAYS", "HERDR_PANE_ID"):
            self.env.pop(key, None)
        self.outside = self.base / "outside"
        self.outside.mkdir()
        (self.outside / "keep.md").write_text("not lane state")

    def tearDown(self) -> None:
        for path in self.base.rglob("*"):  # read-only directories left by a failed test
            if path.is_dir() and not path.is_symlink():
                path.chmod(0o755)
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def age(self, root: Path, seconds: float | None = None) -> None:
        """Every path of the tree (deepest first, no link followed) as old as `seconds` ago."""
        when = time.time() - (self.OLD if seconds is None else seconds)
        for path in sorted(root.rglob("*"), key=lambda item: -len(item.parts)):
            os.utime(path, (when, when), follow_symlinks=False)
        os.utime(root, (when, when))

    def lane(self, name: str, *, released: bool = True, generation: str = "g1", released_ago: float = 20 * 86_400,
             **evidence: object) -> Path:
        """A lane directory with a brief, a nested result, and (released) its evidence."""
        directory = self.dir / name
        (directory / "nested/deeper").mkdir(parents=True)
        (directory / "brief.md").write_text("brief")
        (directory / "nested/deeper/result.md").write_text("RESULT: done\n")
        self.age(directory)
        if released:
            (self.dir / f"{name}.released").write_text(json.dumps({
                "v": 1, "lane": name, "generation": generation, "pane_id": "w1:p2", "machine": None,
                "released_at": time.time() - released_ago, **evidence}))
        return directory

    def tree(self) -> dict[str, tuple[int, int]]:
        """Every path of the state and outside directories: (mtime_ns, mode), links not followed."""
        rows = {}
        for root in (self.dir, self.outside):
            for path in [root, *root.rglob("*")]:
                info = path.lstat()
                rows[str(path)] = (info.st_mtime_ns, info.st_mode)
        return rows

    def rows(self, *args: str) -> dict[str, dict]:
        result = self.run_tool(*args, "--json")
        self.assertEqual(result.returncode, 0, result.stderr)
        return {row["name"]: row for row in json.loads(result.stdout)["dirs"]}

    def fixtures(self) -> None:
        self.lane("done-a")
        self.lane("legacy-b", released=False)
        self.lane("live-c")
        (self.dir / "live-c/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "live-c/.meta/lane.json").write_text(json.dumps({"pane_id": "w1:p3", "generation": "g9"}))
        self.lane("reserved-d")
        (self.dir / "reserved-d/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "reserved-d/.meta/lane.json").touch()  # an empty O_EXCL reservation: a start in progress
        self.lane("pointer-e")  # a lane this machine forwarded to another: its pointer holds the name here
        (self.dir / "pointer-e/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "pointer-e/.meta/forward.json").write_text(json.dumps({"machine": "box2", "pane_id": "w1:p4"}))
        self.lane("fresh-f")
        (self.dir / "fresh-f/nested/deeper/new.md").write_text("late")
        self.age(self.dir / "fresh-f")  # its directories too; then only the nested file is a day old
        os.utime(self.dir / "fresh-f/nested/deeper/new.md", (time.time() - 86_400,) * 2)
        self.lane("after-g", released_ago=40 * 86_400)  # its files (30 days old) are younger than the release
        self.lane("writer-h")
        (self.dir / "other/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "other/.meta/lane.json").write_text(json.dumps({"pane_id": "w1:p5", "cwd": str(self.dir / "writer-h/wt")}))
        self.lane("ref-i")
        (self.dir / "other2.sent").write_text(json.dumps({"time": 1.0, "checkpoints": {
            "file": str(self.dir / "ref-i/nested/progress.md")}}))
        self.lane("wait-j")
        (self.dir / "wait-j/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "wait-j/.meta/pid").write_text(json.dumps({"pid": os.getpid(), "lane": "wait-j"}))
        self.lane("reuse-k")
        (self.dir / "reuse-k.events").write_text(json.dumps({"seq": 1, "t": time.time() - 86_400 * 2, "ev": "start",
                                                             "generation": "g2"}) + "\n")
        self.lane("remote-l", machine="box2")  # the coordinator's marker for a lane that ran there
        self.lane("wrong-m")
        (self.dir / "wrong-m.released").write_text(json.dumps({"v": 1, "lane": "other", "generation": "g1",
                                                              "released_at": 1.0}))
        (self.outside / "data").mkdir()
        (self.outside / "data/file.md").write_text("target of a symlink")
        self.age(self.outside)
        (self.dir / "link-n").symlink_to(self.outside / "data", target_is_directory=True)
        (self.dir / "link-n.released").write_text(json.dumps({"v": 1, "lane": "link-n", "generation": "g1",
                                                             "machine": None, "released_at": time.time() - 86_400}))
        # Inside the prunable lane: a link out (removed, its target kept) and read-only files and directories.
        (self.dir / "done-a/out").symlink_to(self.outside / "keep.md")
        (self.dir / "done-a/nested/locked.md").write_text("read-only")
        (self.dir / "done-a/nested/locked.md").chmod(0o444)
        self.age(self.dir / "done-a")
        (self.dir / "done-a/nested/deeper").chmod(0o555)



class PruneTests(PruneFixture):
    """`prune --dry-run` and `prune`: lane directories go only with positive release evidence (roadmap PR 7)."""

    def test_prune_dry_run_keeps_the_inventory_categories_and_release_candidates(self) -> None:
        self.fixtures()
        before = self.tree()
        rows = self.rows("prune", "--dry-run")
        self.assertEqual(self.tree(), before)
        counts = {state: sum(row["state"] == state for row in rows.values())
                  for state in {row["state"] for row in rows.values()}}
        # "other": the lane whose start record names writer-h's worktree, in its own lane directory (#234, 13d).
        self.assertEqual(counts, {"active": 4, "released": 7, "legacy": 3, "symlink": 1})
        self.assertEqual({name for name, row in rows.items() if row["prunable"]}, {"done-a"})

    def test_prune_dry_run_is_read_only_and_says_why_each_directory_stays(self) -> None:
        self.fixtures()
        before = self.tree()
        rows = self.rows("prune", "--dry-run")
        self.assertEqual(self.tree(), before)  # nothing created, removed, retimed or rechmodded
        expected = {
            "done-a": ("released", True, "released"), "legacy-b": ("legacy", False, "no release evidence"),
            "live-c": ("active", False, "start record (live-c/.meta/lane.json): the lane is live"),
            "reserved-d": ("active", False, "empty or unreadable start record"),
            "pointer-e": ("active", False, "pointer to another machine"),
            "fresh-f": ("released", False, "fresh-f/nested/deeper/new.md was written after its release"),
            "after-g": ("released", False, "was written after its release"),
            "writer-h": ("released", False, f"other/.meta/lane.json names {self.dir / 'writer-h/wt'}"),
            "other": ("active", False, "start record (other/.meta/lane.json): the lane is live"),
            "ref-i": ("released", False, "other2.sent names"), "wait-j": ("released", False, "a wait is armed"),
            "reuse-k": ("released", False, "name reused since its release"),
            "remote-l": ("legacy", False, "lane on box2, whose directory is there"),
            "wrong-m": ("legacy", False, "not this lane's"), "link-n": ("symlink", False, "never followed")}
        self.assertEqual(set(rows), set(expected))
        for name, (state, prunable, reason) in expected.items():
            with self.subTest(name=name):
                self.assertEqual((rows[name]["state"], rows[name]["prunable"]), (state, prunable), rows[name])
                self.assertIn(reason, rows[name]["reason"])
        # A fresh file within --days, not after the release (the release is newer than every file).
        (self.dir / "fresh-f.released").write_text(json.dumps({"v": 1, "lane": "fresh-f", "generation": "g1",
                                                              "machine": None, "released_at": time.time()}))
        self.assertIn("fresh-f/nested/deeper/new.md is newer than the cutoff",
                      self.rows("prune", "--dry-run")["fresh-f"]["reason"])
        self.assertTrue(self.rows("prune", "--dry-run", "--days", "0.5")["fresh-f"]["prunable"])

    def test_prune_removes_only_released_directories_and_keeps_everything_else_as_it_was(self) -> None:
        self.fixtures()
        untouched = self.tree()
        dry = self.rows("prune", "--dry-run")
        self.assertEqual(self.tree(), untouched)  # the dry run writes, retimes and rechmods nothing
        self.assertEqual([name for name, row in dry.items() if row["prunable"]], ["done-a"])
        before = {path: meta for path, meta in self.tree().items() if not path.startswith(str(self.dir / "done-a"))}
        result = self.run_tool("prune")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertRegex(result.stdout, r"done-a +released +\S+ \S+  removed: released ")
        self.assertIn("removed: 1", result.stdout)
        self.assertFalse(os.path.lexists(self.dir / "done-a"))
        after = self.tree()
        changed = {path for path in before if after.get(path) != before[path] and Path(path) != self.dir}
        self.assertEqual(changed, set())  # the state directory itself changed (an entry went); nothing else
        self.assertEqual((self.outside / "keep.md").read_text(), "not lane state")
        self.assertEqual((self.outside / "data/file.md").read_text(), "target of a symlink")
        self.assertTrue((self.dir / "done-a.released").exists())  # the flat prune removes it later
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])
        self.assertEqual(self.rows("prune", "--dry-run").keys(), dry.keys() - {"done-a"})

    def test_a_symlink_with_a_lanes_name_is_never_followed_for_its_records(self) -> None:
        """#234 (13d): a lane's records are in its directory's .meta; a symlink in the state directory with a lane's
        name is never entered for them, so a start record or a live wait outside the state directory holds nothing."""
        self.lane("done-a")
        foreign = self.outside / "foreign"
        (foreign / ".meta").mkdir(parents=True)
        (foreign / ".meta/lane.json").write_text(json.dumps({"pane_id": "w1:p9", "cwd": str(self.dir / "done-a/wt")}))
        (foreign / ".meta/pid").write_text(json.dumps({"pid": os.getpid(), "file": str(self.dir / "done-a/brief.md")}))
        (self.dir / "link-x").symlink_to(foreign, target_is_directory=True)
        row = self.rows("prune", "--dry-run")["done-a"]
        self.assertTrue(row["prunable"], row)
        self.assertNotIn("link-x", row["reason"])

    def test_prune_and_its_dry_run_work_inside_a_lane(self) -> None:
        """#167: prune works from any lane, its dry run changing nothing there either."""
        self.lane("done-a")
        self.assertEqual(self.run_tool("prune", "--dry-run", LOOMATIC_LANE="lane-x").returncode, 0)
        self.assertTrue((self.dir / "done-a").exists())
        self.assertEqual(self.run_tool("prune", "--dry-run").returncode, 0)
        self.assertTrue((self.dir / "done-a").exists())
        done = self.run_tool("prune", LOOMATIC_LANE="lane-x")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertFalse((self.dir / "done-a").exists())

    def test_days_must_be_finite_and_not_negative(self) -> None:
        directory = self.lane("done-a")
        (directory / "fresh.md").write_text("today")  # NaN would disable the cutoff and remove this
        for days in ("-1", "nan", "NaN", "inf", "-inf"):
            for command in ("prune",):
                with self.subTest(command=command, days=days):
                    result = self.run_tool(command, f"--days={days}")
                    self.assertEqual(result.returncode, 2, result.stdout)
                    self.assertIn("--days must be a finite number", result.stderr)
        refused = self.run_tool("prune", LANE_PRUNE_DAYS="nan")
        self.assertEqual(refused.returncode, 2, refused.stdout)
        self.assertTrue((directory / "fresh.md").exists())
        self.assertEqual(self.run_tool("prune").returncode, 0)
        self.assertTrue((directory / "fresh.md").exists())  # the cutoff still applies

    def test_evidence_must_be_strict_or_the_directory_stays_legacy(self) -> None:
        good = {"v": 1, "lane": "done-a", "generation": "g1", "pane_id": "w1:p2", "machine": None,
                "released_at": time.time() - 20 * 86_400}
        bad = {
            "v true": json.dumps({**good, "v": True}), "v 1.0": json.dumps({**good, "v": 1.0}),
            "v missing": json.dumps({key: value for key, value in good.items() if key != "v"}),
            "released_at NaN": json.dumps({**good, "released_at": float("nan")}),
            "released_at Infinity": json.dumps({**good, "released_at": float("inf")}),
            "released_at -Infinity": json.dumps({**good, "released_at": float("-inf")}),
            "released_at true": json.dumps({**good, "released_at": True}),
            "released_at a string": json.dumps({**good, "released_at": "2026-01-01"}),
            "released_at in the future": json.dumps({**good, "released_at": time.time() + 86_400}),
            "machine missing": json.dumps({key: value for key, value in good.items() if key != "machine"}),
            "machine false": json.dumps({**good, "machine": False}),
            "empty generation": json.dumps({**good, "generation": ""}),
            "not JSON": "{", "a list": "[]"}
        directory = self.lane("done-a", released=False)
        marker = self.dir / "done-a.released"
        for case, text in bad.items():
            with self.subTest(case):
                marker.write_text(text)
                row = self.rows("prune", "--dry-run")["done-a"]
                self.assertEqual((row["state"], row["prunable"]), ("legacy", False), row)
                self.assertEqual(self.run_tool("prune").returncode, 0)
                self.assertTrue(directory.exists())
        with self.subTest("a symlinked marker, even to valid evidence"):
            marker.unlink()
            (self.outside / "proof.json").write_text(json.dumps(good))
            marker.symlink_to(self.outside / "proof.json")
            row = self.rows("prune", "--dry-run")["done-a"]
            self.assertEqual((row["state"], row["reason"]), ("legacy", "release evidence is not a regular file: "
                                                                        "inventory only"))
            self.assertEqual(self.run_tool("prune").returncode, 0)
            self.assertTrue(directory.exists())
        with self.subTest("the same evidence as a regular file is enough"):
            marker.unlink()
            marker.write_text(json.dumps(good))
            self.assertTrue(self.rows("prune", "--dry-run")["done-a"]["prunable"])

    def test_a_reused_name_is_judged_by_generation_before_time(self) -> None:
        released_at = time.time() - 20 * 86_400
        cases = (  # (the last start's generation, its time relative to the release, kept as reused)
            ("g1", 0.0004, False),  # the released generation, its rounded time just after the release
            ("g2", -0.0004, True),  # a later generation, its rounded time not after it (or a clock step back)
            (None, 60.0, True), (None, -60.0, False), ("", 60.0, True))  # no generation: the time decides
        for generation, delta, kept in cases:
            with self.subTest(generation=generation, delta=delta):
                self.lane("done-a", released=False)
                (self.dir / "done-a.released").write_text(json.dumps({
                    "v": 1, "lane": "done-a", "generation": "g1", "machine": None, "released_at": released_at}))
                row = {"seq": 1, "t": released_at + delta, "ev": "start",
                       **({"generation": generation} if generation is not None else {})}
                (self.dir / "done-a.events").write_text(json.dumps(row) + "\n")
                result = self.rows("prune", "--dry-run")["done-a"]
                self.assertEqual(result["prunable"], not kept, result)
                if kept:
                    self.assertIn("name reused since its release", result["reason"])
                shutil.rmtree(self.dir / "done-a")

    def test_every_live_wait_pid_file_keeps_its_lane_and_a_dead_one_does_not(self) -> None:
        dead = subprocess.Popen([sys.executable, "-c", ""])
        dead.wait()
        for suffix in (".pid", ".watch", ".remote-pid"):
            for pid, kept in ((os.getpid(), True), (dead.pid, False)):
                for bare in (False, True):
                    with self.subTest(suffix=suffix, live=kept, bare=bare):
                        self.lane("done-a")
                        pid_file = self.dir / "done-a/.meta" / {".pid": "pid", ".watch": "watch",
                                                                ".remote-pid": "remote-pid"}[suffix]
                        pid_file.parent.mkdir()  # its metadata directory, from before its release (#234, 13d)
                        self.age(self.dir / "done-a")
                        pid_file.write_text(str(pid) if bare else json.dumps({"pid": pid, "lane": "done-a"}))
                        row = self.rows("prune", "--dry-run")["done-a"]
                        self.assertEqual(row["prunable"], not kept, row)
                        if kept:
                            self.assertEqual(row["reason"], f"a wait is armed on it (done-a/.meta/{pid_file.name})")
                        pid_file.unlink()
                        shutil.rmtree(self.dir / "done-a")

    def test_a_live_wait_of_another_lane_naming_a_path_inside_keeps_it(self) -> None:
        self.lane("done-a")
        (self.dir / "other/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "other/.meta/remote-pid").write_text(json.dumps({
            "pid": os.getpid(), "lane": "other", "file": str(self.dir / "done-a/nested/result.md")}))
        row = self.rows("prune", "--dry-run")["done-a"]
        self.assertFalse(row["prunable"])
        self.assertIn("other/.meta/remote-pid names", row["reason"])
        (self.dir / "other/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / "other/.meta/remote-pid").write_text(json.dumps({
            "pid": os.getpid(), "lane": "other", "file": str(self.dir / "done-ab/result.md")}))  # a sibling prefix
        self.assertTrue(self.rows("prune", "--dry-run")["done-a"]["prunable"])

    def test_the_lanes_own_metadata_written_after_its_release_never_holds_its_directory(self) -> None:
        """#234 (13d): the lane's metadata directory (.meta: its log, which its close writes after the release, its
        assignment record and cursors) is the engine's, never the lane's content: written after the release it holds
        nothing, while a file of the lane's own written then still does."""
        directory = self.lane("done-a")
        (directory / ".meta").mkdir()
        self.age(directory)
        (directory / ".meta/log").write_text("closed pane w1:p2\n")  # now: after the release
        (directory / ".meta/assignment.json").write_text("{}")
        row = self.rows("prune", "--dry-run")["done-a"]
        self.assertTrue(row["prunable"], row)
        self.assertLess(row["newest"], time.time() - 20 * 86_400, row)  # the lane's own files', never .meta's
        (directory / "late.md").write_text("the lane's own")
        row = self.rows("prune", "--dry-run")["done-a"]
        self.assertFalse(row["prunable"], row)
        self.assertIn("was written after its release", row["reason"])  # done-a itself (its new entry) or late.md

    def test_an_unreadable_directory_inside_keeps_the_lane_and_nothing_crashes(self) -> None:
        directory = self.lane("done-a")
        (directory / "nested/sealed").mkdir()
        self.age(directory)
        (directory / "nested/sealed").chmod(0o000)
        if os.access(directory / "nested/sealed", os.R_OK):
            self.skipTest("running as a user that reads mode-000 directories")
        for args in (("prune", "--dry-run"),):
            row = self.rows(*args)["done-a"]
            self.assertFalse(row["prunable"])
            self.assertIn("cannot read done-a/nested/sealed", row["reason"])
        self.assertEqual(self.run_tool("prune").returncode, 0)
        self.assertTrue((directory / "nested/sealed").exists())
        self.assertTrue((directory / "brief.md").exists())

    def test_no_state_directory_is_not_created_by_inventory_or_prune(self) -> None:
        self.dir.rmdir()
        for args in (("prune", "--dry-run"), ("prune",)):
            with self.subTest(args=args):
                result = self.run_tool(*args)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("no lane directories", result.stdout)
                self.assertFalse(self.dir.exists())

    def pruning(self):
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]})
        patch.start()
        self.addCleanup(patch.stop)
        return lane_module("pruning")

    def prune_here(self, pruning) -> int:
        return self.prune_rows(pruning)[0]

    def prune_rows(self, pruning) -> tuple[int, dict[str, dict]]:
        import argparse
        import io
        with unittest.mock.patch("sys.stdout", new_callable=io.StringIO) as out:
            code = pruning.prune_main(argparse.Namespace(days=14.0, dry_run=False, json=True))
        return code, {row["name"]: row for row in json.loads(out.getvalue())["dirs"]}

    def test_a_start_reopening_the_name_during_prune_keeps_the_directory(self) -> None:
        directory = self.lane("done-a")
        (directory / ".meta").mkdir()  # its metadata directory, from before its release (#234, 13d: its log)
        self.age(directory)
        pruning = self.pruning()
        scan = pruning.scan

        def reopen(*args, **kwargs):  # the scan runs outside the lock; a start reserves the name meanwhile
            (self.dir / "done-a/.meta").mkdir(parents=True, exist_ok=True)
            (self.dir / "done-a/.meta/lane.json").touch()
            return scan(*args, **kwargs)
        with unittest.mock.patch.object(pruning, "scan", reopen):
            code, rows = self.prune_rows(pruning)
        self.assertEqual(code, 0)
        self.assertFalse(rows["done-a"]["prunable"])
        self.assertIn("empty or unreadable start record", rows["done-a"]["reason"])
        self.assertTrue((directory / "nested/deeper/result.md").exists())

    def test_evidence_replaced_during_prune_keeps_the_directory(self) -> None:
        directory = self.lane("done-a")
        pruning = self.pruning()
        scan = pruning.scan

        def released_again(*args, **kwargs):
            (self.dir / "done-a.released").write_text(json.dumps({
                "v": 1, "lane": "done-a", "generation": "g2", "machine": None, "released_at": time.time() - 86_400 * 15}))
            return scan(*args, **kwargs)
        with unittest.mock.patch.object(pruning, "scan", released_again):
            code, rows = self.prune_rows(pruning)
        self.assertEqual((code, rows["done-a"]["prunable"]), (0, False))
        self.assertEqual(rows["done-a"]["reason"], "its release evidence changed meanwhile")
        self.assertTrue(directory.exists())

    def test_a_directory_replaced_by_a_file_during_prune_is_left_alone(self) -> None:
        directory = self.lane("done-a")
        pruning = self.pruning()
        scan = pruning.scan

        def replace(*args, **kwargs):
            found = scan(*args, **kwargs)
            shutil.rmtree(directory)
            directory.write_text("a file now")
            os.utime(directory, (time.time() - self.OLD,) * 2)  # as old as the directory was
            return found
        with unittest.mock.patch.object(pruning, "scan", replace):
            code, rows = self.prune_rows(pruning)
        self.assertEqual((code, rows["done-a"]["prunable"], rows["done-a"]["reason"]), (0, False, "not a directory"))
        self.assertEqual(directory.read_text(), "a file now")
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])

    def test_an_entry_vanishing_mid_scan_is_an_error_not_a_crash(self) -> None:
        directory = self.lane("done-a")
        pruning = self.pruning()
        real = os.scandir

        class Vanished:
            def __init__(self, path: str) -> None:
                self.path = path

            def stat(self, *, follow_symlinks: bool = True):
                raise FileNotFoundError(2, "No such file or directory", self.path)

        @contextlib.contextmanager
        def listing(path):
            with real(path) as entries:
                yield [Vanished(str(Path(path) / "gone.md")), *entries]
        with unittest.mock.patch.object(pruning.os, "scandir", listing):
            for full in (True, False):
                found = pruning.scan(directory, 0.0, float("inf"), full=full)
                self.assertEqual(found.error, "cannot read done-a/gone.md (No such file or directory)")
            self.assertEqual(pruning.scan(directory, 0.0, float("inf"), full=False).size, 0)  # stopped there

    def test_a_put_landing_before_the_rename_moves_the_directory_back(self) -> None:
        directory = self.lane("done-a")
        pruning = self.pruning()
        state = sys.modules["mux_lane.state"]
        quarantine = pruning.quarantine

        def put_then_rename(entry):
            state.put_local("done-a", "late.md", b"put during prune")
            return quarantine(entry)
        with unittest.mock.patch.object(pruning, "quarantine", put_then_rename):
            self.assertEqual(self.prune_here(pruning), 0)
        self.assertEqual((directory / "late.md").read_text(), "put during prune")
        self.assertTrue((directory / "nested/deeper/result.md").exists())
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])

    def test_a_put_after_the_rename_lands_in_a_new_directory_the_evidence_no_longer_covers(self) -> None:
        directory = self.lane("done-a")
        pruning = self.pruning()
        state = sys.modules["mux_lane.state"]
        scan, calls = pruning.scan, []

        def put_after_rename(root, *args, **kwargs):
            calls.append(root)
            if root.name.startswith(".prune-"):
                state.put_local("done-a", "late.md", b"put after the rename")
            return scan(root, *args, **kwargs)
        with unittest.mock.patch.object(pruning, "scan", put_after_rename):
            self.assertEqual(self.prune_here(pruning), 0)
        self.assertEqual(len(calls), 2)
        self.assertEqual(sorted(path.name for path in directory.iterdir()), ["late.md"])
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])
        rows = self.rows("prune", "--dry-run")
        self.assertFalse(rows["done-a"]["prunable"])
        self.assertIn("written after its release", rows["done-a"]["reason"])

    def test_a_put_into_a_recreated_name_keeps_the_quarantine_for_a_person(self) -> None:
        self.lane("done-a")
        pruning = self.pruning()
        state = sys.modules["mux_lane.state"]
        quarantine, moved = pruning.quarantine, []

        def put_both(entry):
            state.put_local("done-a", "late.md", b"in the old one")
            moved.append(quarantine(entry))
            state.put_local("done-a", "later.md", b"in a new one")
            return moved[0]
        with unittest.mock.patch.object(pruning, "quarantine", put_both):
            self.assertEqual(self.prune_here(pruning), 1)
        self.assertEqual((moved[0] / "late.md").read_text(), "in the old one")
        self.assertEqual((self.dir / "done-a/later.md").read_text(), "in a new one")
        self.assertEqual(self.rows("prune", "--dry-run")[moved[0].name]["state"], "quarantine")

    def test_the_flat_prune_keeps_release_evidence_while_its_directory_exists(self) -> None:
        self.lane("done-a", released_ago=self.OLD)
        self.lane("gone-b", released_ago=self.OLD)
        shutil.rmtree(self.dir / "gone-b")
        for name in ("done-a.released", "gone-b.released"):
            os.utime(self.dir / name, (time.time() - self.OLD,) * 2)
        self.pruning()
        sys.modules["mux_lane.state"].prune_state(14)
        self.assertTrue((self.dir / "done-a.released").exists())
        self.assertFalse((self.dir / "gone-b.released").exists())

    def test_survey_holds_judge_and_dry_run_take_no_records_lock(self) -> None:
        import fcntl
        self.fixtures()
        pruning = self.pruning()
        trace = self.base / "lock-trace.jsonl"
        fd = os.open(self.dir, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            traced = constants({"mux_lane.state.LOCK_TRACE": str(trace)})
            with unittest.mock.patch.dict(os.environ, traced):
                found = pruning.holds()
                self.assertIn("wait-j", found.waited)
                self.assertIn("writer-h", found.by_lane)
                entries = pruning.survey()
                self.assertTrue(entries)
                self.assertEqual(pruning.judge("done-a", self.dir / "done-a", found).state, "released")
                inv = self.run_tool("prune", "--dry-run", "--json", **traced)
                self.assertEqual(inv.returncode, 0, inv.stderr)
                dry = self.run_tool("prune", "--dry-run", "--json", **traced)
                self.assertEqual(dry.returncode, 0, dry.stderr)
        finally:
            os.close(fd)
        self.assertFalse(trace.exists(), "survey/holds/judge/inventory/prune --dry-run must not take records_locked")

    def test_concurrent_lock_probe_under_50ms_with_sleeping_realpath_on_500_sent(self) -> None:
        import fcntl
        import threading
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]})
        patch.start()
        self.addCleanup(patch.stop)
        auto = lane_module("autoprune")
        pruning = sys.modules["mux_lane.pruning"]
        PROBES = 10  # lock acquisitions the probe must make while the slow realpath runs
        for index in range(500):
            (self.dir / f"sent-{index:03d}.sent").write_text(json.dumps({
                "time": 1.0,
                "file": f"/nonexistent-slow-prefix/user/lane-{index:03d}/result.md",
            }))

        def run_with_probe(action) -> tuple[int, float]:
            stop = threading.Event()
            waits_ms: list[float] = []

            def probe() -> None:
                while not stop.is_set():
                    fd = os.open(self.dir, os.O_RDONLY)
                    try:
                        t0 = time.monotonic()
                        fcntl.flock(fd, fcntl.LOCK_EX)
                        waits_ms.append((time.monotonic() - t0) * 1000.0)
                    finally:
                        os.close(fd)
                    time.sleep(0.005)

            real_realpath = pruning.PathResolver.realpath
            slept = {"count": 0}

            def slow_realpath(resolver, raw: str) -> str:
                if raw == "/nonexistent-slow-prefix/user/lane-000/result.md":
                    slept["count"] += 1
                    # Stay slow until the probe has taken the lock PROBES times, not for a fixed time: the count no
                    # longer depends on the runner's speed. A prune holding the lock here blocks the probe until the
                    # deadline, and its wait fails the 50 ms bound below.
                    deadline = time.monotonic() + 5.0
                    while len(waits_ms) < PROBES and time.monotonic() < deadline:
                        time.sleep(0.01)
                return real_realpath(resolver, raw)

            thread = threading.Thread(target=probe, daemon=True)
            thread.start()
            try:
                with unittest.mock.patch.object(pruning.PathResolver, "realpath", slow_realpath):
                    action()
            finally:
                stop.set()
                thread.join(timeout=5)
            self.assertEqual(slept["count"], 1, "expected slow realpath once in survey and 0 times under lock")
            return len(waits_ms), max(waits_ms, default=0.0)

        self.lane("done-a")
        self.lane("done-b")
        count, max_wait = run_with_probe(lambda: self.assertEqual(self.prune_here(pruning), 0))
        self.assertGreaterEqual(count, PROBES)
        self.assertLessEqual(max_wait, 50.0, f"prune_main blocked lock probe for {max_wait:.1f} ms")
        self.assertFalse((self.dir / "done-a").exists())
        self.assertFalse((self.dir / "done-b").exists())

        self.lane("done-c")
        self.lane("done-d")
        count2, max_wait2 = run_with_probe(lambda: self.assertIn("removed 2", auto.prune_once(14.0)))
        self.assertGreaterEqual(count2, 10)
        self.assertLessEqual(max_wait2, 50.0, f"autoprune.prune_once blocked lock probe for {max_wait2:.1f} ms")
        self.assertFalse((self.dir / "done-c").exists())
        self.assertFalse((self.dir / "done-d").exists())

    def test_prefix_memoisation_lstats_each_prefix_at_most_once(self) -> None:
        from collections import Counter
        self.lane("done-a")
        for index in range(147):
            (self.dir / f"home-{index:03d}.sent").write_text(json.dumps({
                "time": 1.0,
                "home": f"/home/example-user/lane-{index:03d}/nested/result.md",
                "missing": f"/nonexistent-lstat-prefix/user/lane-{index:03d}/nested/result.md",
            }))
        pruning = self.pruning()
        real_lstat = os.lstat
        counts: Counter[str] = Counter()

        def counting_lstat(path, *args, **kwargs):
            counts[os.fspath(path)] += 1
            return real_lstat(path, *args, **kwargs)

        with unittest.mock.patch.object(pruning.os, "lstat", counting_lstat):
            self.assertEqual(self.prune_here(pruning), 0)
        self.assertFalse((self.dir / "done-a").exists())
        self.assertLessEqual(counts["/home/example-user"], 1, counts["/home/example-user"])
        self.assertLessEqual(counts["/nonexistent-lstat-prefix"], 1, counts["/nonexistent-lstat-prefix"])
        child_lstats = [p for p in counts if p.startswith("/nonexistent-lstat-prefix/")]
        self.assertEqual(child_lstats, [], f"ENOENT children should not be lstat'ed: {child_lstats[:5]}")

    def test_holds_that_stay_holds_self_ref_symlinks_and_var_alias(self) -> None:
        pruning = self.pruning()

        with self.subTest("self-reference does not mask a cross-lane reference"):
            self.lane("done-a")
            # "done-a.sent" sorts before "other.sent": self-ref must never shadow cross-lane ref.
            (self.dir / "done-a.sent").write_text(json.dumps({"time": 1.0, "file": str(self.dir / "done-a/brief.md")}))
            self.assertTrue(self.rows("prune", "--dry-run")["done-a"]["prunable"])  # self-ref alone does not hold
            (self.dir / "other.sent").write_text(json.dumps({"time": 1.0, "file": str(self.dir / "done-a/brief.md")}))
            row = self.rows("prune", "--dry-run")["done-a"]
            self.assertFalse(row["prunable"], row)
            self.assertIn("other.sent names", row["reason"])
            (self.dir / "done-a.sent").unlink()
            (self.dir / "other.sent").unlink()
            shutil.rmtree(self.dir / "done-a")

        with self.subTest("missing file under symlinked dir pointing into state dir"):
            self.lane("done-a")
            state_alias = self.outside / "state-alias"
            state_alias.symlink_to(self.dir, target_is_directory=True)
            (self.dir / "other.sent").write_text(json.dumps({
                "time": 1.0,
                "file": str(state_alias / "done-a/missing/sub/result.md"),
            }))
            row = self.rows("prune", "--dry-run")["done-a"]
            self.assertFalse(row["prunable"], row)
            self.assertIn("other.sent names", row["reason"])
            lane_alias = self.outside / "lane-alias"
            lane_alias.symlink_to(self.dir / "done-a", target_is_directory=True)
            (self.dir / "other.sent").write_text(json.dumps({
                "time": 1.0,
                "file": str(lane_alias / "not-there/result.md"),
            }))
            row = self.rows("prune", "--dry-run")["done-a"]
            self.assertFalse(row["prunable"], row)
            self.assertIn("other.sent names", row["reason"])
            (self.dir / "other.sent").unlink()
            shutil.rmtree(self.dir / "done-a")

        with self.subTest("symlink ref into a lane dir resolves final component"):
            self.lane("done-a")
            for link_name, target in (
                ("to-file", self.dir / "done-a/brief.md"),
                ("to-dir", self.dir / "done-a"),
                ("to-missing", self.dir / "done-a/not-yet.md"),
            ):
                link = self.outside / link_name
                link.symlink_to(target)
                (self.dir / "other.sent").write_text(json.dumps({"time": 1.0, "file": str(link)}))
                row = self.rows("prune", "--dry-run")["done-a"]
                self.assertFalse(row["prunable"], (link_name, row))
                self.assertIn("other.sent names", row["reason"])
            # A symlink loop does not hang or crash.
            (self.outside / "loop-a").symlink_to(self.outside / "loop-b")
            (self.outside / "loop-b").symlink_to(self.outside / "loop-a")
            (self.dir / "other.sent").write_text(json.dumps({"time": 1.0, "file": str(self.outside / "loop-a/x")}))
            self.assertTrue(self.rows("prune", "--dry-run")["done-a"]["prunable"])
            (self.dir / "other.sent").unlink()
            shutil.rmtree(self.dir / "done-a")

        with self.subTest("symlinked state_dir alias (and /var -> /private/var on macOS)"):
            self.lane("done-a")
            real_xdg = Path(os.path.realpath(self.env["XDG_STATE_HOME"]))
            alias_xdg = self.outside / "alias-xdg"
            alias_xdg.symlink_to(real_xdg, target_is_directory=True)
            pairs = [
                (alias_xdg, real_xdg / "lane/done-a/brief.md"),
                (real_xdg, alias_xdg / "lane/done-a/brief.md"),
                (real_xdg, alias_xdg / "lane/done-a"),
            ]
            # On macOS (/var -> /private/var), exercise the real /var <-> /private/var alias directly.
            norm_xdg = Path(os.path.normpath(self.env["XDG_STATE_HOME"]))
            if str(norm_xdg).startswith("/var/") and str(real_xdg).startswith("/private/var/"):
                pairs.extend([
                    (norm_xdg, real_xdg / "lane/done-a/brief.md"),
                    (real_xdg, norm_xdg / "lane/done-a/brief.md"),
                ])
            elif Path("/var").is_symlink() and os.path.realpath("/var") == "/private/var" and str(real_xdg).startswith("/private/var/"):
                var_xdg = Path("/" + str(real_xdg).removeprefix("/private/"))
                pairs.extend([
                    (var_xdg, real_xdg / "lane/done-a/brief.md"),
                    (real_xdg, var_xdg / "lane/done-a/brief.md"),
                ])
            for xdg_root, ref_path in pairs:
                (self.dir / "other.sent").write_text(json.dumps({"time": 1.0, "file": str(ref_path)}))
                with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(xdg_root)}):
                    entries = {entry.name: entry for entry in pruning.survey()}
                    self.assertIn("other.sent names", entries["done-a"].reason, (xdg_root, ref_path, entries["done-a"]))
            (self.dir / "other.sent").unlink()
            shutil.rmtree(self.dir / "done-a")

    def test_race_start_after_rename_removes_quarantine_and_keeps_new_generation(self) -> None:
        directory = self.lane("done-a")
        pruning = self.pruning()
        state = sys.modules["mux_lane.state"]
        real_scan = pruning.scan
        restarted = {"done": False}

        def start_after_rename(root, *args, **kwargs):
            if root.name.startswith(".prune-") and not restarted["done"]:
                restarted["done"] = True
                # Lock is released outside the locked pass: start acquires it and creates new generation.
                with state.records_locked():
                    (self.dir / "done-a/.meta").mkdir(parents=True, exist_ok=True)
                    state.write_json(self.dir / "done-a/.meta/lane.json", {"pane_id": "w1:p9", "generation": "g2"})
                (directory / "brief.md").parent.mkdir(parents=True, exist_ok=True)
                (directory / "brief.md").write_text("new generation brief")
            return real_scan(root, *args, **kwargs)

        with unittest.mock.patch.object(pruning, "scan", start_after_rename):
            self.assertEqual(self.prune_here(pruning), 0)
        self.assertTrue(restarted["done"])
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])
        self.assertEqual(json.loads((self.dir / "done-a/.meta/lane.json").read_text())["generation"], "g2")
        self.assertEqual((directory / "brief.md").read_text(), "new generation brief")

    def test_race_put_before_rename_restores_before_any_rmtree(self) -> None:
        self.lane("done-a")
        dir_b = self.lane("done-b")
        pruning = self.pruning()
        state = sys.modules["mux_lane.state"]
        real_quarantine = pruning.quarantine
        real_rmtree = pruning.shutil.rmtree
        restored_before_rmtree: list[bool] = []

        def put_on_b(entry):
            if entry.name == "done-b":
                state.put_local("done-b", "late.md", b"racing put")
            return real_quarantine(entry)

        def check_rmtree(path, *args, **kwargs):
            # done-b must already be restored back to its path before any rmtree runs.
            restored_before_rmtree.append((dir_b / "late.md").exists())
            return real_rmtree(path, *args, **kwargs)

        with (unittest.mock.patch.object(pruning, "quarantine", put_on_b),
              unittest.mock.patch.object(pruning.shutil, "rmtree", check_rmtree)):
            code, rows = self.prune_rows(pruning)
        self.assertEqual(code, 0)
        self.assertTrue(rows["done-a"]["prunable"])
        self.assertFalse(rows["done-b"]["prunable"])
        self.assertEqual(restored_before_rmtree, [True])
        self.assertFalse((self.dir / "done-a").exists())
        self.assertEqual((dir_b / "late.md").read_text(), "racing put")
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])

    def test_race_wait_or_watch_armed_after_survey_keeps_the_directory(self) -> None:
        pruning = self.pruning()
        for suffix in (".pid", ".watch", ".remote-pid"):
            with self.subTest(suffix=suffix):
                directory = self.lane("done-a")
                (directory / ".meta").mkdir()  # its metadata directory, from before its release (#234, 13d)
                self.age(directory)
                marker = directory / ".meta" / {".pid": "pid", ".watch": "watch", ".remote-pid": "remote-pid"}[suffix]
                real_scan = pruning.scan

                def arm_wait(*args, **kwargs):
                    marker.write_text(json.dumps({"pid": os.getpid(), "lane": "done-a"}))
                    return real_scan(*args, **kwargs)

                with unittest.mock.patch.object(pruning, "scan", arm_wait):
                    code, rows = self.prune_rows(pruning)
                self.assertEqual((code, rows["done-a"]["prunable"]), (0, False))
                self.assertIn(f"a wait is armed on it (done-a/.meta/{marker.name})", rows["done-a"]["reason"])
                self.assertTrue(directory.exists())
                marker.unlink()
                shutil.rmtree(directory)

    def test_race_sent_written_after_survey_keeps_target(self) -> None:
        pruning = self.pruning()
        state = sys.modules["mux_lane.state"]

        with self.subTest("new .sent written after survey"):
            directory = self.lane("done-a")
            real_scan = pruning.scan

            def write_new_sent(*args, **kwargs):
                state.write_json(self.dir / "late.sent", {"time": time.time(), "file": str(directory / "brief.md")})
                return real_scan(*args, **kwargs)

            with unittest.mock.patch.object(pruning, "scan", write_new_sent):
                code, rows = self.prune_rows(pruning)
            self.assertEqual((code, rows["done-a"]["prunable"]), (0, False))
            self.assertIn("late.sent names", rows["done-a"]["reason"])
            self.assertTrue(directory.exists())
            (self.dir / "late.sent").unlink()
            shutil.rmtree(directory)

        with self.subTest("cached .sent atomically rewritten after survey"):
            directory = self.lane("done-a")
            state.write_json(self.dir / "existing.sent", {"time": 1.0, "file": "/nonexistent-unrelated/a.md"})
            real_scan = pruning.scan

            def rewrite_sent(*args, **kwargs):
                state.write_json(self.dir / "existing.sent", {"time": 2.0, "file": str(directory / "brief.md")})
                return real_scan(*args, **kwargs)

            with unittest.mock.patch.object(pruning, "scan", rewrite_sent):
                code, rows = self.prune_rows(pruning)
            self.assertEqual((code, rows["done-a"]["prunable"]), (0, False))
            self.assertIn("existing.sent names", rows["done-a"]["reason"])
            self.assertTrue(directory.exists())
            (self.dir / "existing.sent").unlink()
            shutil.rmtree(directory)

    def test_race_concurrent_manual_prune_and_autoprune_no_crash(self) -> None:
        directory = self.lane("done-a")
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]})
        patch.start()
        self.addCleanup(patch.stop)
        auto = lane_module("autoprune")
        pruning = sys.modules["mux_lane.pruning"]
        real_scan = pruning.scan
        raced = {"done": False}

        def autoprune_wins_during_scan(*args, **kwargs):
            result = real_scan(*args, **kwargs)
            if not raced["done"]:
                raced["done"] = True
                # Simulate concurrent autoprune removing done-a before manual prune enters remove_all.
                line = auto.prune_once(14.0)
                self.assertIn("removed 1", line)
            return result

        with unittest.mock.patch.object(pruning, "scan", autoprune_wins_during_scan):
            code, rows = self.prune_rows(pruning)
        self.assertEqual(code, 0)
        self.assertFalse(rows["done-a"]["prunable"])
        self.assertIn("cannot read it", rows["done-a"]["reason"])
        self.assertFalse(directory.exists())
        self.assertFalse([path for path in self.dir.iterdir() if path.name.startswith(".prune-")])

    def test_race_interrupted_prune_leftovers_listed_and_never_removed(self) -> None:
        leftover = self.dir / ".prune-done-a-deadbeef"
        leftover.mkdir()
        (leftover / "brief.md").write_text("interrupted")
        self.age(leftover)
        (self.dir / "done-a.released").write_text(json.dumps({
            "v": 1, "lane": "done-a", "generation": "g1", "machine": None,
            "released_at": time.time() - 20 * 86_400,
        }))
        for args in (("prune", "--dry-run"),):
            row = self.rows(*args)[leftover.name]
            self.assertEqual((row["state"], row["prunable"]), ("quarantine", False))
            self.assertIn("left by an interrupted prune", row["reason"])
        self.assertEqual(self.run_tool("prune").returncode, 0)
        self.assertTrue(leftover.is_dir())
        auto = lane_module("autoprune")
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}):
            self.assertEqual(auto.run(14.0), 0)
        self.assertTrue(leftover.is_dir())
        self.assertIn("1 quarantine", (self.dir / ".auto-prune/log").read_text())


class AutoPruneTests(PruneFixture):
    """Automatic prune: what `prune` would remove, at most once a day, in the background."""

    def autoprune(self):
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]})
        patch.start()
        self.addCleanup(patch.stop)
        return lane_module("autoprune")

    def log_lines(self) -> list[str]:
        path = self.dir / ".auto-prune/log"
        return path.read_text().splitlines() if path.exists() else []

    def test_auto_prune_removes_exactly_what_prune_would_and_logs_it(self) -> None:
        self.fixtures()
        would = [name for name, row in self.rows("prune", "--dry-run").items() if row["prunable"]]
        self.assertEqual(would, ["done-a"])
        before = {path: meta for path, meta in self.tree().items() if not path.startswith(str(self.dir / "done-a"))
                  and not path.startswith(str(self.dir / ".auto-prune"))}
        auto = self.autoprune()
        self.assertEqual(auto.run(14.0), 0)
        self.assertFalse(os.path.lexists(self.dir / "done-a"))
        after = self.tree()
        self.assertEqual({path for path in before if after.get(path) != before[path] and Path(path) != self.dir}, set())
        [line] = self.log_lines()
        self.assertRegex(line, r"removed 1 \(\S+ \S+\) in [0-9.]+ s: done-a \(")
        # Active: live-c, reserved-d, pointer-e, other (its record names writer-h's worktree: #234 13d, in its own lane
        # directory); legacy (never removed): legacy-b, remote-l (another machine's), wrong-m; released but held:
        # fresh-f, after-g, writer-h, ref-i, wait-j, reuse-k; symlink: link-n.
        self.assertRegex(line, r"; kept: 4 active, 3 legacy, 6 released, 1 symlink; lock_ms=([0-9.]+)$")
        lock_ms = float(re.search(r"lock_ms=([0-9.]+)$", line).group(1))
        self.assertLess(lock_ms, 50.0)
        self.assertNotIn("legacy-b", line)
        # Not due again within a day: the stamp of that run holds, nothing else is scanned or logged.
        self.lane("done-z")
        self.assertEqual(auto.run(14.0), 0)
        self.assertTrue((self.dir / "done-z").exists())
        self.assertEqual(len(self.log_lines()), 1)
        self.assertEqual(self.rows("prune", "--dry-run").keys() & {".auto-prune"}, set())  # never listed as a directory

    def test_legacy_state_without_evidence_stays_inventory_only(self) -> None:
        for name in ("legacy-a", "legacy-b"):
            self.lane(name, released=False)
        self.lane("other-c", machine="box2")
        auto = self.autoprune()
        self.assertEqual(auto.run(14.0), 0)
        self.assertTrue(all((self.dir / name).is_dir() for name in ("legacy-a", "legacy-b", "other-c")))
        self.assertIn("removed 0", self.log_lines()[-1])
        self.assertIn("3 legacy", self.log_lines()[-1])
        self.assertIn("lock_ms=0.0", self.log_lines()[-1])

    def test_both_callers_batch_remove_all_in_one_locked_pass_and_log_lock_ms(self) -> None:
        import argparse
        import io
        auto = self.autoprune()
        pruning = sys.modules["mux_lane.pruning"]
        real_locked = pruning.records_locked
        acquisitions = {"count": 0}

        @contextlib.contextmanager
        def counting_locked():
            acquisitions["count"] += 1
            with real_locked():
                yield

        for index in range(5):
            self.lane(f"batch-a-{index}")
        with (unittest.mock.patch.object(pruning, "records_locked", counting_locked),
              unittest.mock.patch("sys.stdout", new_callable=io.StringIO)):
            code = pruning.prune_main(argparse.Namespace(days=14.0, dry_run=False, json=True))
        self.assertEqual(code, 0)
        self.assertEqual(acquisitions["count"], 1, "prune_main must batch all removals into one locked pass")

        acquisitions["count"] = 0
        for index in range(5):
            self.lane(f"batch-b-{index}")
        with unittest.mock.patch.object(pruning, "records_locked", counting_locked):
            self.assertEqual(auto.run(14.0), 0)
        self.assertEqual(acquisitions["count"], 1, "autoprune.prune_once must batch all removals into one locked pass")
        [line] = self.log_lines()
        self.assertIn("removed 5", line)
        match = re.search(r"; lock_ms=([0-9.]+)$", line)
        self.assertIsNotNone(match, line)
        self.assertLess(float(match.group(1)), 50.0, line)

    def test_trigger_is_rate_limited_and_honours_the_opt_out(self) -> None:
        self.lane("done-a")
        auto = self.autoprune()
        with unittest.mock.patch.object(auto.subprocess, "Popen") as spawn:
            spawn.return_value.returncode = 0  # the /bin/sh that backgrounds the run
            for value in ("0", "off", "False", "no"):
                with unittest.mock.patch.dict(os.environ, {"LANE_AUTO_PRUNE": value}):
                    self.assertFalse(auto.trigger())
            spawn.assert_not_called()
            with unittest.mock.patch.dict(os.environ, {"LANE_AUTO_PRUNE": "1"}):
                self.assertTrue(auto.trigger())  # no stamp yet: due
                self.assertEqual(spawn.call_count, 1)
                command, options = spawn.call_args.args[0], spawn.call_args.kwargs
                self.assertEqual(command[:8], ["/bin/sh", "-c", '"$@" &', "sh", sys.executable, "-I", "-B", "-c"])
                self.assertTrue(options["start_new_session"])
                self.assertEqual((options["stdin"], options["stdout"], options["stderr"]), (subprocess.DEVNULL,) * 3)
                stamp = self.dir / ".auto-prune/stamp"
                stamp.parent.mkdir()
                stamp.touch()
                self.assertFalse(auto.trigger())  # ran within the day
                os.utime(stamp, (time.time() - 86_400 - 5,) * 2)
                self.assertTrue(auto.trigger())
                os.utime(stamp, (time.time() + 7_200,) * 2)  # dated ahead: the clock stepped back
                self.assertTrue(auto.trigger())
                self.assertEqual(spawn.call_count, 3)
                shutil.rmtree(self.dir)
                self.assertFalse(auto.trigger())  # no state directory: nothing to prune, nothing created
                self.assertFalse(self.dir.exists())

    def test_a_held_lock_or_a_bad_cutoff_removes_nothing(self) -> None:
        import fcntl
        self.lane("done-a")
        auto = self.autoprune()
        (self.dir / ".auto-prune").mkdir()
        with open(self.dir / ".auto-prune/lock", "w") as held:
            fcntl.flock(held, fcntl.LOCK_EX)
            self.assertEqual(auto.run(14.0), 0)
        self.assertFalse((self.dir / ".auto-prune/stamp").exists())
        self.assertTrue((self.dir / "done-a").exists())
        for days in (float("nan"), float("inf"), 0.5, -1.0):
            with self.subTest(days=days):
                (self.dir / ".auto-prune/stamp").unlink(missing_ok=True)
                self.assertEqual(auto.run(days), 0)
                self.assertTrue((self.dir / "done-a").exists())
                self.assertIn("skipped: LANE_PRUNE_DAYS=", self.log_lines()[-1])  # the neutral name

    def test_the_background_child_runs_detached_and_logs(self) -> None:
        self.lane("done-a")
        self.lane("legacy-b", released=False)
        auto = self.autoprune()
        with unittest.mock.patch.dict(os.environ, {"LANE_AUTO_PRUNE": "1"}):
            started = time.monotonic()
            self.assertTrue(auto.trigger())
            self.assertLess(time.monotonic() - started, 1.0)  # returns without waiting for the run
        self.assertTrue(wait_for(self.dir / ".auto-prune/log"), "the background run wrote no log")
        self.assertFalse(os.path.lexists(self.dir / "done-a"))
        self.assertTrue((self.dir / "legacy-b").is_dir())
        self.assertIn("removed 1", self.log_lines()[-1])

    def test_measured_cost_of_200_released_and_100_legacy_directories(self) -> None:
        """The cost to know before enabling it: printed, and loosely bounded."""
        payload = b"x" * 6_000
        released_ago = time.time() - 20 * 86_400
        old = time.time() - self.OLD
        for index in range(300):
            name = f"{'done' if index < 200 else 'legacy'}-{index:03d}"
            directory = self.dir / name
            (directory / "nested").mkdir(parents=True)
            for part in range(8):
                (directory / f"put-{part}.md").write_bytes(payload)
            (directory / "nested/result.md").write_bytes(payload)
            for path in (*directory.rglob("*"), directory):
                os.utime(path, (old, old))
            if index < 200:
                (self.dir / f"{name}.released").write_text(json.dumps({
                    "v": 1, "lane": name, "generation": f"g{index}", "pane_id": "w1:p2", "machine": None,
                    "released_at": released_ago}))
        auto = self.autoprune()
        started = time.monotonic()
        self.assertTrue(auto.due())
        check = time.monotonic() - started  # what close pays when no run is due: one stat
        started = time.monotonic()
        self.assertEqual(auto.run(14.0), 0)
        elapsed = time.monotonic() - started
        line = self.log_lines()[-1]
        self.assertRegex(line, r"removed 200 \(")
        self.assertIn("kept: 100 legacy", line)
        self.assertEqual(sorted(path.name for path in self.dir.iterdir() if path.is_dir() and not path.name.startswith(".")),
                         [f"legacy-{index:03d}" for index in range(200, 300)])
        started = time.monotonic()
        self.assertFalse(auto.due())
        check = max(check, time.monotonic() - started)
        print(f"\nauto-prune cost, 200 released + 100 legacy: run {elapsed:.3f} s; trigger check {check * 1e6:.0f} us; "
              f"{line.split(': ', 1)[0].split(' ', 2)[2]}", file=sys.stderr)
        self.assertLess(elapsed, 30)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
