#!/usr/bin/env python3
"""`lane close` on Rex."""
from __future__ import annotations

import contextlib
import json
import os
import re
import signal
import subprocess
import sys
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_core import usage_rows  # noqa: E402
from test_lane_close import detached_sleep, write_job  # noqa: E402
from test_lane_rex import HERDR_LANE, LaneRexTestCase  # noqa: E402


def _alive(pid: int) -> bool:
    import os
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


class LaneRexCloseTest(LaneRexTestCase):
    """close on Rex."""

    # close --------------------------------------------------------------------------------------

    def test_close_closes_the_block_and_releases_the_generation(self) -> None:
        record = self.start("lane-z")
        done = self.lane("close", "lane-z")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("closed and released", done.stdout)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])
        archived = json.loads((self.lanes / f".archive/lane-z-{record['generation']}/.meta/lane.json").read_text())
        self.assertEqual((archived["generation"], archived["pane_id"]), (record["generation"], record["pane_id"]))
        self.assertFalse((self.lanes / "lane-z/.meta/lane.json").exists())
        again = self.lane("close", "lane-z")
        self.assertNotEqual(again.returncode, 0)
        self.assertIn("not started by lane start", again.stdout)

    def test_close_closes_another_live_coordinators_lane(self) -> None:
        """#159: the coordinator that started a lane never blocks another pane's close."""
        record = self.start("lane-o")
        self.add_block("block:77-other")
        done = self.lane("close", "lane-o", REX_BLOCK="block:77-other")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("closed and released", done.stdout)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])

    def test_close_an_exited_harness_and_an_already_closed_block(self) -> None:
        record = self.start("lane-e")
        sent = self.lane("send", "lane-e", "exit", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        done = self.lane("close", "lane-e")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("closed and released", done.stdout)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])
        record = self.start("lane-f")
        subprocess.run([str(self.bin / "rex"), "block", "close", record["pane_id"]], env=self.env(), check=True)
        done = self.lane("close", "lane-f")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertFalse((self.lanes / "lane-f/.meta/lane.json").exists())

    def test_a_gone_block_with_a_block_carrying_its_label_names_rex_s_close(self) -> None:
        record = self.start("lane-l")
        subprocess.run([str(self.bin / "rex"), "block", "close", record["pane_id"]], env=self.env(), check=True)
        self.add_block("block:78-label", label="lane-l")
        done = self.lane("close", "lane-l")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("pane(s) block:78-label carry its label", done.stdout + done.stderr)
        self.assertIn("close it yourself (rex block close <id>)", done.stdout + done.stderr)
        self.assertNotIn("herdr pane close", done.stdout + done.stderr)
        self.assertTrue((self.lanes / "lane-l/.meta/lane.json").exists())

    def test_close_refuses_a_working_lane(self) -> None:
        self.start("lane-k")
        result = self.tmp / "result.md"
        sent = self.lane("send", "lane-k", f"work:30:{result}:RESULT: done", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        done = self.lane("close", "lane-k")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("still working", done.stdout)

    def test_close_force_closes_a_working_lane_and_an_unknown_one_needs_it(self) -> None:
        """#159 on Rex: --force closes a working lane; a harness that reports nothing (unknown) is refused."""
        working = self.start("lane-k")
        result = self.tmp / "result.md"
        sent = self.lane("send", "lane-k", f"work:30:{result}:RESULT: done", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        refused = self.lane("close", "lane-k")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("--force", refused.stdout)
        self.assertIn(working["pane_id"], self.rex_state()["blocks"])
        forced = self.lane("close", "lane-k", "--force")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("closed and released (--force)", forced.stdout)
        self.assertNotIn(working["pane_id"], self.rex_state()["blocks"])
        self.assertTrue((self.lanes / f".archive/lane-k-{working['generation']}").is_dir())
        last = usage_rows(self.lanes, "lane-k")[-1]  # the usage log (#234 B5: was the lane's .events)
        self.assertEqual((last["ev"], last.get("forced")), ("close", True))
        silent = self.start("lane-s", kind="codex", mode="silent")  # no report, no dialog: unknown
        unknown = self.lane("close", "lane-s")
        self.assertNotEqual(unknown.returncode, 0)
        self.assertIn("lane-s: its state is unknown", unknown.stdout)
        self.assertIn("--force", unknown.stdout)
        self.assertIn(silent["pane_id"], self.rex_state()["blocks"])
        closed = self.lane("close", "lane-s", "--force")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn(silent["pane_id"], self.rex_state()["blocks"])

    def test_rex_paths_name_lane_and_rex_never_herdr(self) -> None:
        """On Rex every hint names `lane`, every message says "Rex lane" or "Rex watch", and the
        program name is argv[0]'s (Herdr's own wording is test_lane_core.py's)."""
        herdr_words = re.compile(r"Herdr lane|Herdr watch|Lane watch")
        outputs: list[tuple[tuple[str, ...], str]] = []

        def ran(*args: str) -> subprocess.CompletedProcess[str]:
            done = self.lane(*args)
            outputs.append((args, done.stdout + done.stderr))
            return done

        self.start("lane-n")
        sent = ran("send", "lane-n", f"work:60:{self.tmp / 'lane-n.md'}:RESULT: done", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("Rex lane lane-n: sent (--no-wait). No wait is armed: lane wait lane-n, or lane watch.",
                      sent.stdout)
        quiet = ran("watch", "lane-n", "--timeout-min", "0.02", "--foreground")
        self.assertIn("Rex watch: no event from lane-n in 0.02 min. Inspect them (lane status)", quiet.stdout)
        refused = ran("close", "lane-n")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("close it with lane close lane-n --wait", refused.stdout + refused.stderr)
        task = self.tmp / "task.md"
        task.write_text("## Objective\nRead.\n\n## Acceptance\nA report.\n")
        briefed = ran("brief", "lane-n", "--task", str(task), "--read-only")
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        self.assertIn("next: lane send lane-n --brief", briefed.stdout)
        text = Path(briefed.stdout.split("brief: ", 1)[1].split("\n", 1)[0]).read_text()
        self.assertIn('run `lane checkpoint "<text>"`', text)
        outputs.append((("brief file",), text))
        index = ran("--help")
        self.assertTrue(index.stdout.startswith("usage: lane "), index.stdout[:200])
        self.assertIn("delegated Rex lanes", index.stdout)
        self.assertTrue(ran("send", "--help").stdout.startswith("usage: lane send "))
        everything = ran("help", "all").stdout
        self.assertIn("  lane start  <name>", everything)  # the synopsis: `help all` only since #234
        self.assertIn("== lane start", everything)
        self.assertIn("Rex lane <lane>: CHECKPOINT <text> (still <state>); re-arm: lane wait <lane>", everything)
        self.assertIn("lane/<lane>", everything, "a state path is no command word")
        ran("help")
        for args, output in outputs:
            with self.subTest(args=args):
                self.assertIsNone(herdr_words.search(output), output)
        herdr = self.lane("--help", tool=HERDR_LANE, MUX_BACKEND="herdr")
        self.assertTrue(herdr.stdout.startswith("usage: lane "), herdr.stdout[:200])
        self.assertIn("delegated Herdr lanes", herdr.stdout)


class LaneRexJobsTest(LaneRexTestCase):
    """A Rex lane's mux-jobs, as test_lane_close.py's LaneCloseJobsTests checks a Herdr lane's: close lists the
    running one with its stop command on its backend and leaves it running, its record mux-job's."""

    def running(self, name: str, lane: str = "lane-j") -> int:
        pid = detached_sleep()
        self.addCleanup(self.kill_group, pid)
        write_job(self.state_home, name, lane, "running", backend="rex", pid=pid, summary="pnpm test")
        return pid

    @staticmethod
    def kill_group(pid: int) -> None:
        with contextlib.suppress(ProcessLookupError, PermissionError):
            os.killpg(pid, signal.SIGKILL)

    def test_close_lists_its_running_job_with_the_rex_stop_command_and_leaves_it_running(self) -> None:
        record = self.start("lane-j")
        pid = self.running("build")
        write_job(self.state_home, "lint", "lane-j", "failed", backend="rex")
        done = self.lane("close", "lane-j")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("closed and released; its mux-job left running: build (running ", done.stdout)
        self.assertIn(", pnpm test; stop: MUX_BACKEND=rex mux-job stop build)", done.stdout)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])
        self.assertTrue(self.alive(pid))
        for name in ("build", "lint"):
            self.assertTrue((self.state_home / f"mux-job/rex/{name}.json").exists(), name)
        self.assertFalse((self.lanes / "lane-j/jobs").exists())

    @staticmethod
    def alive(pid: int) -> bool:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            return True
        return True


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
