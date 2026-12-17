#!/usr/bin/env python3
"""lane prune: the archives of closed lanes older than --days go, nothing else (#234, 13d D2)."""
from __future__ import annotations

import argparse
import io
import json
import os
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
from test_lane_core import TOOL, lane_module, no_auto_prune  # noqa: E402


class PruneFixture(unittest.TestCase):
    """A temporary state directory with archived lanes, live lane directories and machine-wide entries."""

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
        self.archive_dir = self.dir / ".archive"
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
        if self.archive_dir.is_dir():
            self.archive_dir.chmod(0o755)
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def age(self, root: Path, seconds: float | None = None) -> None:
        """Every path of the tree (deepest first, no link followed) as old as `seconds` ago."""
        when = time.time() - (self.OLD if seconds is None else seconds)
        for path in sorted(root.rglob("*"), key=lambda item: -len(item.parts)):
            os.utime(path, (when, when), follow_symlinks=False)
        os.utime(root, (when, when), follow_symlinks=False)

    def archived(self, name: str, days_ago: float = 30) -> Path:
        """An archive as close leaves it: the lane's files and its .meta, archived `days_ago`."""
        directory = self.archive_dir / name
        (directory / "nested/deeper").mkdir(parents=True)
        (directory / ".meta").mkdir()
        (directory / ".meta/lane.json").write_text(json.dumps({"pane_id": "w1:p2", "generation": "g1"}))
        (directory / "brief.md").write_text("brief")
        (directory / "nested/deeper/result.md").write_text("RESULT: done\n")
        self.age(directory, days_ago * 86_400)
        return directory

    def machine_state(self) -> None:
        """What prune never removes, however old: a live lane's directory, one an older version left without a record,
        the usage log with its rotation and lock, the machine-wide dot entries and a flat file."""
        for name in ("live-c", "legacy-d"):
            (self.dir / name / ".meta").mkdir(parents=True)
            (self.dir / name / "brief.md").write_text("brief")
        (self.dir / "live-c/.meta/lane.json").write_text(json.dumps({"pane_id": "w1:p3", "generation": "g9"}))
        for name in ("events.jsonl", "events.jsonl.1", ".events.jsonl.lock", "old.sent"):
            (self.dir / name).write_text("{}\n")
        for name in (".claims/lane-x.lock", ".quota/claude.json", ".remote-pause/pause.json", ".pane/herdr-x/a.json"):
            (self.dir / name).parent.mkdir(parents=True, exist_ok=True)
            (self.dir / name).write_text("{}")
        for path in self.dir.iterdir():
            if path.name != ".archive":
                self.age(path, 400 * 86_400)

    def tree(self) -> dict[str, tuple[int, int]]:
        """Every path of the state and outside directories: (mtime_ns, mode), links not followed."""
        rows = {}
        for root in (self.dir, self.outside):
            for path in [root, *root.rglob("*")]:
                info = path.lstat()
                rows[str(path)] = (info.st_mtime_ns, info.st_mode)
        return rows

    def rows(self, *args: str, **env: str) -> dict[str, dict]:
        result = self.run_tool(*args, "--json", **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        shown = json.loads(result.stdout)
        self.assertIn("archives", shown)  # one row per archive (#234, 13d)
        return {row["name"]: row for row in shown["archives"]}

    def pruning(self):
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]})
        patch.start()
        self.addCleanup(patch.stop)
        return lane_module("pruning")

    def prune_here(self, pruning, days: float = 14.0) -> tuple[int, dict[str, dict]]:
        with unittest.mock.patch("sys.stdout", new_callable=io.StringIO) as out:
            code = pruning.prune_main(argparse.Namespace(days=days, dry_run=False, json=True))
        shown = json.loads(out.getvalue())
        self.assertIn("archives", shown)
        return code, {row["name"]: row for row in shown["archives"]}


class PruneTests(PruneFixture):
    """`prune --dry-run` and `prune`: only archives older than --days go."""

    def test_dry_run_is_read_only_and_says_which_archives_would_go(self) -> None:
        self.archived("old-a-g1", 30)
        self.archived("fresh-b-g2", 2)
        self.archived(".removing-gone-e-g3-0a1b2c3d", 0)  # an interrupted removal: finished whatever its age
        self.machine_state()
        before = self.tree()
        rows = self.rows("prune", "--dry-run")
        self.assertEqual(self.tree(), before)  # nothing created, removed, retimed or rechmodded
        self.assertEqual(set(rows), {"old-a-g1", "fresh-b-g2", ".removing-gone-e-g3-0a1b2c3d"})  # archives only
        self.assertEqual({name for name, row in rows.items() if row["prunable"]},
                         {"old-a-g1", ".removing-gone-e-g3-0a1b2c3d"})
        self.assertIn("archived within 14 days", rows["fresh-b-g2"]["reason"])
        self.assertIn("an interrupted removal", rows[".removing-gone-e-g3-0a1b2c3d"]["reason"])
        self.assertTrue(self.rows("prune", "--dry-run", "--days", "1")["fresh-b-g2"]["prunable"])
        self.assertFalse(self.rows("prune", "--dry-run", "--days", "3", LANE_PRUNE_DAYS="1")["fresh-b-g2"]["prunable"])
        self.assertTrue(self.rows("prune", "--dry-run", LANE_PRUNE_DAYS="1")["fresh-b-g2"]["prunable"])
        text = self.run_tool("prune", "--dry-run")
        self.assertEqual(text.returncode, 0, text.stderr)
        self.assertRegex(text.stdout, r"old-a-g1 +would remove: archived \d{4}-\d\d-\d\d")
        self.assertRegex(text.stdout, r"fresh-b-g2 +kept: archived within 14 days")
        self.assertIn("would remove: 2", text.stdout)
        self.assertEqual(self.tree(), before)

    def test_prune_removes_only_old_archives_and_leaves_everything_else_as_it_was(self) -> None:
        old = self.archived("old-a-g1", 30)
        self.archived("fresh-b-g2", 2)
        self.machine_state()
        # Inside the old archive: a link out (removed, its target kept), read-only files and directories.
        (old / "out").symlink_to(self.outside / "keep.md")
        (old / "nested/locked.md").write_text("read-only")
        (old / "nested/locked.md").chmod(0o444)
        (old / "nested/deeper").chmod(0o555)
        # An old link in the archive itself: removed, never followed.
        (self.outside / "data").mkdir()
        (self.outside / "data/file.md").write_text("target of a symlink")
        (old / "nested/dirlink").symlink_to(self.outside / "data", target_is_directory=True)  # unlinked, not followed
        (self.archive_dir / "link-f-g4").symlink_to(self.outside / "data", target_is_directory=True)
        self.age(old)
        when = time.time() - self.OLD
        os.utime(self.archive_dir / "link-f-g4", (when, when), follow_symlinks=False)
        before = {path: meta for path, meta in self.tree().items()
                  if not path.startswith((str(old), str(self.archive_dir / "link-f-g4")))}
        result = self.run_tool("prune")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertRegex(result.stdout, r"old-a-g1 +removed: archived ")
        self.assertIn("removed: 2", result.stdout)
        self.assertFalse(os.path.lexists(old))
        self.assertFalse(os.path.lexists(self.archive_dir / "link-f-g4"))
        after = self.tree()
        changed = {path for path in before if after.get(path) != before[path] and Path(path) != self.archive_dir}
        self.assertEqual(changed, set())  # the archive directory itself changed (entries went); nothing else
        self.assertEqual((self.outside / "keep.md").read_text(), "not lane state")
        self.assertEqual((self.outside / "data/file.md").read_text(), "target of a symlink")
        self.assertEqual([path.name for path in self.archive_dir.iterdir()], ["fresh-b-g2"])  # no claim left

    def test_prune_and_its_dry_run_work_inside_a_lane(self) -> None:
        """#167: prune works from any lane, its dry run changing nothing there either."""
        old = self.archived("done-a-g1")
        self.assertEqual(self.run_tool("prune", "--dry-run", LOOMATIC_LANE="lane-x").returncode, 0)
        self.assertTrue(old.exists())
        self.assertEqual(self.run_tool("prune", "--dry-run").returncode, 0)
        self.assertTrue(old.exists())
        done = self.run_tool("prune", LOOMATIC_LANE="lane-x")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertFalse(old.exists())

    def test_days_must_be_finite_and_not_negative(self) -> None:
        fresh = self.archived("done-a-g1", 0)  # NaN would disable the cutoff and remove this
        for days in ("-1", "nan", "NaN", "inf", "-inf"):
            with self.subTest(days=days):
                result = self.run_tool("prune", f"--days={days}")
                self.assertEqual(result.returncode, 2, result.stdout)
                self.assertIn("--days must be a finite number", result.stderr)
        refused = self.run_tool("prune", LANE_PRUNE_DAYS="nan")
        self.assertEqual(refused.returncode, 2, refused.stdout)
        self.assertTrue(fresh.exists())
        self.assertEqual(self.run_tool("prune").returncode, 0)
        self.assertTrue(fresh.exists())  # the cutoff still applies

    def test_an_archive_that_cannot_be_removed_is_reported_and_nothing_crashes(self) -> None:
        sealed = self.archived("sealed-a-g1")
        (sealed / "nested/sealed").mkdir()
        (sealed / "nested/sealed/inside.md").write_text("x")
        self.age(sealed)
        (sealed / "nested/sealed").chmod(0o000)
        if os.access(sealed / "nested/sealed", os.R_OK):
            self.skipTest("running as a user that reads mode-000 directories")
        stuck = self.archived("stuck-b-g2")
        self.archive_dir.chmod(0o555)  # no archive can be claimed (renamed) here
        result = self.run_tool("prune")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        self.assertRegex(result.stdout, r"stuck-b-g2 +not removed: cannot claim it \(Permission denied\)")
        self.assertTrue((stuck / "brief.md").exists())
        self.assertTrue((sealed / "brief.md").exists())
        self.archive_dir.chmod(0o755)
        done = self.run_tool("prune")  # an unreadable directory inside is made writable and removed with its archive
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual(list(self.archive_dir.iterdir()), [])

    def test_an_archive_without_owner_access_is_still_locked_claimed_and_removed(self) -> None:
        closed = self.archived("closed-a-g1")
        closed.chmod(0o000)  # prune's lock opens the directory: made owner rwx first, as the walk does
        if os.access(closed, os.R_OK):
            self.skipTest("running as a user that reads mode-000 directories")
        result = self.run_tool("prune")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertRegex(result.stdout, r"closed-a-g1 +removed: archived ")
        self.assertEqual(list(self.archive_dir.iterdir()), [])

    def test_no_state_directory_is_not_created_by_prune_or_its_dry_run(self) -> None:
        self.dir.rmdir()
        for args in (("prune", "--dry-run"), ("prune",)):
            with self.subTest(args=args):
                result = self.run_tool(*args)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("no archived lane directories", result.stdout)
                self.assertFalse(self.dir.exists())

    def test_two_prunes_never_remove_one_archive_twice_and_an_interrupted_removal_is_finished(self) -> None:
        taken = self.archived("taken-a-g1")
        left = self.archived(".removing-half-b-g2-0a1b2c3d", 0)  # an interrupted removal: its mtime is fresh
        (left / "brief.md").unlink()
        self.archived("old-c-g3")
        pruning = self.pruning()
        real = pruning.entries

        def other_prune_first():
            found = real()
            os.rename(taken, taken.with_name(".removing-taken-a-g1-ffffffff"))  # another prune claimed it meanwhile
            return found
        with unittest.mock.patch.object(pruning, "entries", other_prune_first):
            code, rows = self.prune_here(pruning)
        self.assertEqual(code, 0)
        self.assertNotIn("failure", rows["taken-a-g1"])  # the other prune's: skipped, never an error
        self.assertTrue(rows["old-c-g3"]["removed"] and rows[".removing-half-b-g2-0a1b2c3d"]["removed"], rows)
        self.assertEqual([path.name for path in self.archive_dir.iterdir()], [".removing-taken-a-g1-ffffffff"])
        code, rows = self.prune_here(pruning)  # that one's removal, interrupted, is finished by the next prune
        self.assertEqual((code, list(self.archive_dir.iterdir())), (0, []))

    def test_a_prune_skips_an_archive_another_prune_is_removing(self) -> None:
        """#234 D2 review: an archive another prune holds (its flock on the directory: taken before its claim, kept
        through its removal) is skipped, never removed twice nor counted by this prune; once that prune is gone
        (its lock with it) the next prune finishes it."""
        import fcntl
        busy = self.archived(".removing-busy-a-g1-0a1b2c3d", 0)  # claimed: another prune is removing it
        held = self.archived("held-b-g2")  # locked by another prune about to claim it
        self.archived("old-c-g3")
        pruning = self.pruning()
        fds = [os.open(path, os.O_RDONLY) for path in (busy, held)]
        try:
            for fd in fds:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}):
                self.assertEqual(pruning.after_close(), "; pruned 1 archive older than 14 days")  # old-c-g3 only
            self.assertEqual(sorted(path.name for path in self.archive_dir.iterdir()),
                             [".removing-busy-a-g1-0a1b2c3d", "held-b-g2"])
            self.assertTrue((busy / "nested/deeper/result.md").exists() and (held / "brief.md").exists())
            code, rows = self.prune_here(pruning)
            self.assertEqual(code, 0)
            for name in (".removing-busy-a-g1-0a1b2c3d", "held-b-g2"):
                self.assertFalse(rows[name]["removed"], rows)
                self.assertNotIn("failure", rows[name])
                self.assertEqual(rows[name]["reason"], "taken by another prune")
            self.assertTrue(busy.exists() and held.exists())
        finally:
            for fd in fds:
                os.close(fd)
        code, rows = self.prune_here(pruning)
        self.assertEqual((code, list(self.archive_dir.iterdir())), (0, []))
        self.assertTrue(rows["held-b-g2"]["removed"] and rows[".removing-busy-a-g1-0a1b2c3d"]["removed"], rows)

    def test_prune_and_its_dry_run_take_no_records_lock(self) -> None:
        import fcntl
        self.archived("old-a-g1")
        self.machine_state()
        trace = self.base / "lock-trace.jsonl"
        fd = os.open(self.dir, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)  # held by another command: prune neither waits for it nor takes it
            traced = constants({"mux_lane.state.LOCK_TRACE": str(trace)})
            dry = self.run_tool("prune", "--dry-run", "--json", **traced)
            self.assertEqual(dry.returncode, 0, dry.stderr)
            done = self.run_tool("prune", **traced)
            self.assertEqual(done.returncode, 0, done.stderr)
        finally:
            os.close(fd)
        self.assertFalse((self.archive_dir / "old-a-g1").exists())
        self.assertFalse(trace.exists(), "prune and prune --dry-run must not take records_locked")

    def test_the_usage_log_and_every_other_state_file_stay_however_old(self) -> None:
        self.machine_state()
        before = self.tree()
        for args in (("prune", "--days", "0"), ("prune", "--dry-run", "--days", "0")):
            with self.subTest(args=args):
                result = self.run_tool(*args)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("no archived lane directories", result.stdout)
                self.assertEqual(self.tree(), before)


class CloseBoundTests(PruneFixture):
    """close's prune (pruning.after_close), in process: bounded by count and time, never with a cutoff under a day."""

    def after_close(self, pruning, **overrides: object) -> str:
        with unittest.mock.patch.dict(os.environ, constants({f"mux_lane.config.{key}": value
                                                             for key, value in overrides.items()})):
            return pruning.after_close()

    def test_close_removes_at_most_its_count_oldest_first_and_starts_none_past_its_bound(self) -> None:
        for number, days in enumerate((40, 30, 20, 2)):
            self.archived(f"lane-{number}-g{number}", days)
        pruning = self.pruning()
        self.assertEqual(self.after_close(pruning, PRUNE_BOUND_S=0.0), "")  # no time left: none started
        self.assertEqual(len(list(self.archive_dir.iterdir())), 4)
        self.assertEqual(self.after_close(pruning, PRUNE_AT_CLOSE=2), "; pruned 2 archives older than 14 days")
        self.assertEqual(sorted(path.name for path in self.archive_dir.iterdir()), ["lane-2-g2", "lane-3-g3"])
        self.assertEqual(self.after_close(pruning), "; pruned 1 archive older than 14 days")
        self.assertEqual(self.after_close(pruning), "")
        self.assertEqual([path.name for path in self.archive_dir.iterdir()], ["lane-3-g3"])

    def test_a_zero_time_bound_starts_no_removal_even_within_one_clock_tick(self) -> None:
        self.archived("lane-a-g1", 40)
        pruning = self.pruning()
        with unittest.mock.patch.object(pruning.time, "monotonic", return_value=1000.0):  # the clock never ticks
            self.assertEqual(self.after_close(pruning, PRUNE_BOUND_S=0.0), "")
        self.assertTrue((self.archive_dir / "lane-a-g1").exists())

    def test_a_cutoff_under_a_day_or_not_finite_prunes_nothing_at_close(self) -> None:
        self.archived("lane-a-g1", 0.6)
        for days in ("0.5", "0", "nan", "-1"):
            with self.subTest(days=days):
                pruning = lane_module("pruning", XDG_STATE_HOME=self.env["XDG_STATE_HOME"], LANE_PRUNE_DAYS=days)
                with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}):
                    self.assertEqual(pruning.after_close(), "")
                self.assertTrue((self.archive_dir / "lane-a-g1").exists())


class ArchiveTests(PruneFixture):
    """pruning.archive and the archive's listing, in process: what close moves, where, and when it is old."""

    def lane(self, name: str, days_ago: float = 30) -> Path:
        """A lane's directory with its .meta, as old as `days_ago` (writes inside .meta never touch its mtime)."""
        directory = self.dir / name
        (directory / ".meta").mkdir(parents=True)
        (directory / ".meta/lane.json").write_text(json.dumps({"pane_id": "w1:p2", "generation": "g1"}))
        (directory / "brief.md").write_text("brief")
        self.age(directory, days_ago * 86_400)
        return directory

    def test_an_old_lane_directory_is_archived_young_before_a_concurrent_prune_can_see_it(self) -> None:
        """#234 D2 review: the archive's age is set before the move, so a prune right after it keeps it."""
        self.lane("lane-a")
        pruning = self.pruning()
        real, pending, seen = os.rename, [True], []

        def rename_then_prune(source, target):
            real(source, target)
            if pending:  # a prune running right after the move, before archive returns
                pending.pop()
                seen.append(pruning.prune(1.0))
        with unittest.mock.patch.object(pruning.os, "rename", rename_then_prune):
            target = pruning.archive("lane-a", "g1")
        self.assertEqual(target, self.archive_dir / "lane-a-g1")
        self.assertEqual([entry.name for entry in seen[0].removed], [])
        self.assertTrue((target / "brief.md").exists())
        self.assertGreater(target.lstat().st_mtime, time.time() - 600)
        self.assertFalse(os.path.lexists(self.dir / "lane-a"))

    def test_a_link_in_place_of_the_lane_directory_is_left_alone(self) -> None:
        (self.outside / "lane-dir").mkdir()
        (self.outside / "lane-dir/brief.md").write_text("not this lane's")
        (self.dir / "lane-b").symlink_to(self.outside / "lane-dir", target_is_directory=True)
        pruning = self.pruning()
        self.assertIsNone(pruning.archive("lane-b", "g1"))
        self.assertIsNone(pruning.archive("lane-none", "g1"))  # no directory: nothing to move
        self.assertTrue((self.dir / "lane-b").is_symlink())
        self.assertEqual((self.outside / "lane-dir/brief.md").read_text(), "not this lane's")
        self.assertFalse(os.path.lexists(self.archive_dir))  # nothing archived, so no archive made

    def test_archive_names_clashing_unsafe_or_missing_generations(self) -> None:
        pruning = self.pruning()
        names = []
        for generation in ("g1", "g1", "g1", "a-b/c.d", None):
            self.lane("lane-c", 0)
            names.append(pruning.archive("lane-c", generation).name)
        self.assertEqual(names[:4], ["lane-c-g1", "lane-c-g1.2", "lane-c-g1.3", "lane-c-a_b_c_d"])
        self.assertRegex(names[4], r"^lane-c-\d{14}$")  # no generation: the time of the close
        self.assertEqual({path.name for path in pruning.archived("lane-c")}, set(names))
        self.assertFalse(os.path.lexists(self.dir / "lane-c"))

    def test_an_entry_without_a_hyphen_is_no_lanes_archive(self) -> None:
        for name in ("solo", "solo-g1"):
            (self.archive_dir / name).mkdir(parents=True)
        pruning = self.pruning()
        self.assertEqual([path.name for path in pruning.archived("solo")], ["solo-g1"])
        self.assertEqual(pruning.lane_of("solo"), "")

    def test_a_linked_archive_is_never_followed(self) -> None:
        """#234 D2 review: an archive that is a link (to a directory elsewhere) is never followed: archive refuses to
        move a lane into it, the listing is empty, prune and close's prune remove nothing there."""
        elsewhere = self.outside / "elsewhere"
        (elsewhere / "victim-a-g1").mkdir(parents=True)
        (elsewhere / "victim-a-g1/keep.md").write_text("not an archive")
        self.age(elsewhere / "victim-a-g1")
        self.archive_dir.symlink_to(elsewhere, target_is_directory=True)
        self.lane("lane-d")
        pruning = self.pruning()
        with self.assertRaises(NotADirectoryError):
            pruning.archive("lane-d", "g1")
        self.assertTrue((self.dir / "lane-d/brief.md").exists())
        self.assertEqual(pruning.archived("victim-a"), [])
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]}):
            self.assertEqual(pruning.after_close(),
                             "; archives not pruned (the archive is no real directory: a link is never followed)")
        for args in (("prune",), ("prune", "--dry-run"), ("prune", "--days", "0")):
            with self.subTest(args=args):
                result = self.run_tool(*args)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertNotIn("Traceback", result.stderr)
                self.assertIn(f"{self.archive_dir}: the archive is no real directory", result.stderr)
        self.assertEqual([path.name for path in elsewhere.iterdir()], ["victim-a-g1"])
        self.assertEqual((elsewhere / "victim-a-g1/keep.md").read_text(), "not an archive")
        self.assertTrue(self.archive_dir.is_symlink())


    def test_a_dangling_link_or_a_file_as_the_archive_is_refused_as_no_real_directory(self) -> None:
        """#234 D2 review 2: a dangling link or a file in the archive's place is refused before anything is made
        there, with the same error as a link to a directory; the lane's directory stays."""
        pruning = self.pruning()
        for kind in ("dangling link", "file"):
            with self.subTest(kind=kind):
                if kind == "file":
                    self.archive_dir.write_text("not an archive")
                else:
                    self.archive_dir.symlink_to(self.outside / "missing", target_is_directory=True)
                self.lane("lane-e")
                try:
                    with self.assertRaises(OSError) as refused:
                        pruning.archive("lane-e", "g1")
                    self.assertIsInstance(refused.exception, NotADirectoryError)
                    self.assertIn("the archive is no real directory", str(refused.exception))
                    self.assertTrue((self.dir / "lane-e/brief.md").exists())
                    self.assertFalse(os.path.lexists(self.outside / "missing"))
                finally:
                    self.archive_dir.unlink()
                    shutil.rmtree(self.dir / "lane-e")

NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
