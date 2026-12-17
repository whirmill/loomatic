#!/usr/bin/env python3
"""`lane send` on Rex: the paste retry, submission resume and the calls a send makes."""
from __future__ import annotations

import json
import subprocess
import sys
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_rex import LaneRexTestCase, ROOT, SESSION  # noqa: E402


class PasteRetryTest(unittest.TestCase):
    def setUp(self) -> None:
        lib = str(ROOT / "tools/mux/lib")
        sys.path.insert(0, lib)
        sys.dont_write_bytecode = True
        try:
            from mux_lane import backend_rex
        finally:
            sys.path.remove(lib)
        self.backend_rex = backend_rex
        self.backend = backend_rex.RexBackend()

    def test_paste_skips_duplicate_call_when_inspect_returns_same_or_empty_session(self) -> None:
        not_found = self.backend_rex.RexError("not found", self.backend_rex.NOT_FOUND)
        for inspected in (SESSION, "", None):
            with self.subTest(inspected=inspected), \
                 mock.patch.object(self.backend_rex, "rex_run", side_effect=not_found) as run_mock, \
                 mock.patch.object(self.backend_rex, "rex_json", return_value={"session_id": inspected}):
                with self.assertRaises(self.backend_rex.RexError):
                    self.backend.paste("block:01", "hello", SESSION)
                self.assertEqual(run_mock.call_count, 1)

    def test_paste_retries_once_when_inspect_returns_different_session(self) -> None:
        not_found = self.backend_rex.RexError("not found", self.backend_rex.NOT_FOUND)
        with mock.patch.object(self.backend_rex, "rex_run", side_effect=[not_found, ""]) as run_mock, \
             mock.patch.object(self.backend_rex, "rex_json", return_value={"session_id": "session:02-moved"}):
            self.backend.paste("block:01", "hello", SESSION)
        self.assertEqual(run_mock.call_count, 2)
        first = json.loads(run_mock.call_args_list[0].args[3])
        second = json.loads(run_mock.call_args_list[1].args[3])
        self.assertEqual(first["session_id"], SESSION)
        self.assertEqual(second["session_id"], "session:02-moved")


class SubmissionResumeRexTest(LaneRexTestCase):
    """The send marker on Rex keeps what the submission showed, and a later wait skips the
    pre-wait for work only when it was confirmed."""

    def spy_lane(self) -> tuple[Path, Path]:
        """A `lane` that logs when the wait calls wait_state and file_wait (seconds since it started)."""
        spy = self.tmp / "spy.jsonl"
        script = self.tmp / "lane-spy"
        script.write_text(
            f"#!{sys.executable}\n"
            "import json, sys, time\n"
            "T0 = time.monotonic()\n"
            f"sys.path.insert(0, {str(ROOT / 'tools/mux/lib')!r}); sys.dont_write_bytecode = True\n"
            "from mux_lane import cli, ctx, waiting\n"
            "ctx.LAUNCHER_BACKEND, ctx.TOOL = 'rex', 'lane'\n"
            "def note(**row):\n"
            f"    with open({str(spy)!r}, 'a') as handle:\n"
            "        handle.write(json.dumps({**row, 't': time.monotonic() - T0}) + '\\n')\n"
            "real_state, real_file = waiting.wait_state, waiting.file_wait\n"
            "def wait_state(lane, until, timeout):\n"
            "    note(call='wait_state', until=list(until) if until else None)\n"
            "    return real_state(lane, until, timeout)\n"
            "def file_wait(*args, **kwargs):\n"
            "    note(call='file_wait')\n"
            "    return real_file(*args, **kwargs)\n"
            "waiting.wait_state, waiting.file_wait = wait_state, file_wait\n"
            "sys.exit(cli.main())\n")
        script.chmod(0o755)
        return script, spy

    def spied(self, spy: Path) -> list[dict]:
        rows = [json.loads(line) for line in spy.read_text().splitlines()] if spy.exists() else []
        spy.unlink(missing_ok=True)
        return rows

    def sent(self, lane: str) -> dict:
        """The lane's assignment record (#234 B5: was its send marker)."""
        return json.loads(self.record_path(lane).read_text())

    def record_path(self, lane: str) -> Path:
        return self.lanes / lane / ".meta" / "assignment.json"

    def test_a_confirmed_submission_lets_a_rearmed_wait_skip_the_pre_wait(self) -> None:
        self.start("lane-c")
        result = self.tmp / "result-c.md"
        sent = self.lane("send", "lane-c", "hello", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertEqual(self.sent("lane-c")["submitted"], "working")
        script, spy = self.spy_lane()
        waited = self.lane("wait", "lane-c", "--until-file", str(result), "--foreground", "--timeout-min", "0.03",
                           tool=script)
        self.assertIn("timed out", waited.stdout, waited.stdout + waited.stderr)
        rows = self.spied(spy)
        self.assertNotIn(["working"], [row.get("until") for row in rows], rows)
        # The idle lane is watched at once, not after the 20 s pre-wait: the file wait is the wait's first call, with
        # no wait_state before it (a load-proof order, not a wall-clock bound on the process's start-up).
        self.assertEqual(rows[0]["call"], "file_wait", rows)
        self.assertNotIn("wait_state", [row["call"] for row in rows], rows)

    def test_an_unconfirmed_or_legacy_submission_keeps_the_pre_wait(self) -> None:
        self.start("lane-d", mode="deaf")
        sent = self.lane("send", "lane-d", "hello", "--no-wait", **constants({"mux_lane.backend_rex.SUBMIT_S": 1}))
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("showed no activity", sent.stdout)
        self.assertEqual(self.sent("lane-d")["submitted"], "unconfirmed")
        script, spy = self.spy_lane()
        self.lane("wait", "lane-d", "--foreground", "--timeout-min", "0.02", tool=script)
        self.assertEqual(self.spied(spy)[0].get("until"), ["working"])
        marker = self.sent("lane-d")
        marker["submitted"] = None  # a record whose submission showed nothing yet
        self.record_path("lane-d").write_text(json.dumps(marker))
        self.lane("wait", "lane-d", "--foreground", "--timeout-min", "0.02", tool=script)
        self.assertEqual(self.spied(spy)[0].get("until"), ["working"])

    def test_send_no_wait_then_an_immediate_wait_gives_no_false_settle(self) -> None:
        self.start("lane-n")
        work = self.tmp / "work-n.txt"
        sent = self.lane("send", "lane-n", f"work:2:{work}:finished", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertEqual(self.sent("lane-n")["submitted"], "working")
        began = time.monotonic()
        waited = self.lane("wait", "lane-n", "--foreground", "--timeout-min", "1")
        self.assertRegex(waited.stdout, r"settled: (done|idle)", waited.stdout + waited.stderr)
        self.assertTrue(work.exists() and "finished" in work.read_text(), "settled before the work was done")
        self.assertGreater(time.monotonic() - began, 1.0)


class FewerCallsSendRexTest(LaneRexTestCase):
    """Against the fake rex: what `send` and `close` cost in rex calls."""

    def send_calls(self, lane: str, *args: str, **env: str) -> tuple[subprocess.CompletedProcess[str], list[list[str]]]:
        before = len(self.calls())
        sent = self.lane("send", lane, *args, **env)
        return sent, self.calls()[before:]

    def test_send_asks_program_status_once_with_no_look_before_it_and_the_session_from_the_record(self) -> None:
        record = self.start("lane-s")
        block = record["pane_id"]
        sent, calls = self.send_calls("lane-s", "hello", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("sent (--no-wait)", sent.stdout)
        status = [call for call in calls if call[-1:] == ["program_status"]]
        self.assertEqual(status, [["block", "call", "-b", block, "program_status"]], calls)
        self.assertFalse([call for call in calls if call[-1:] == ["process"] or call[:1] == ["capture"]], calls)
        # The lane's session comes from its record: no inspect of its block (the caller's own block is asked once,
        # who is sending).
        self.assertFalse([call for call in calls if call[:3] == ["block", "inspect", block]], calls)
        self.assertLessEqual(len([call for call in calls if call[:2] == ["block", "inspect"]]), 1, calls)
        paste = [call for call in calls if call[:3] == ["api", "call", "block.event"]]
        self.assertEqual(len(paste), 1, calls)
        self.assertEqual(json.loads(paste[0][3])["session_id"], record["workspace_id"])
        self.assertEqual([call for call in calls if call[0] == "send-key"], [["send-key", "-b", block, "enter"]])
        self.assertEqual(len([call for call in calls if call[:1] == ["events"]]), 1, calls)
        whoami = [call for call in calls if call[:1] == ["whoami"]]
        self.assertTrue(1 <= len(whoami) <= 2, calls)  # the stream's readiness probe stays (and its one retry)
        self.assertLessEqual(len(calls), 6, calls)  # 7 previously (a second program_status)
        print(f"\n[rex-calls] send --no-wait on a reporting harness: {len(calls)} rex calls: "
              f"{[' '.join(call[:2]) for call in calls]}", file=sys.stderr)

    def test_a_send_to_a_silent_harness_looks_on_from_the_status_it_read(self) -> None:
        record = self.start("lane-q", mode="silent")
        block = record["pane_id"]
        sent, calls = self.send_calls("lane-q", "hello", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        before_paste = calls[:next(i for i, call in enumerate(calls) if call[:3] == ["api", "call", "block.event"])]
        # `before` (no root record) is reused: the look goes on to the processes and the screen, no second status.
        self.assertEqual([call for call in before_paste if call[-1:] == ["program_status"]],
                         [["block", "call", "-b", block, "program_status"]], calls)
        self.assertEqual(len([call for call in before_paste if call[-1:] == ["process"]]), 1, calls)
        self.assertLessEqual(len([call for call in before_paste if call[:1] == ["capture"]]), 1, calls)

    def test_start_call_count_bound(self) -> None:
        """`lane start` end to end against the fake rex (the in-process bound is per start_agent round): each
        round of its readiness loop asks the harness's state, its processes and its screen once."""
        for mode in ("idle", "silent"):
            with self.subTest(mode=mode):
                before = len(self.calls())
                self.start(f"lane-{mode[0]}", mode=mode)
                calls = self.calls()[before:]
                block = self.record(f"lane-{mode[0]}")["pane_id"]
                mine = [call for call in calls if block in call]
                status = len([call for call in mine if call[-1:] == ["program_status"]])
                process = len([call for call in mine if call[-1:] == ["process"]])
                capture = len([call for call in mine if call[:1] == ["capture"]])
                self.assertGreaterEqual(status, 1, calls)
                self.assertLessEqual(process, status, calls)
                self.assertLessEqual(capture, status + 1, calls)  # and the start's final screen check
                self.assertEqual(len([call for call in calls if call[:1] == ["events"]]), 1, calls)
                print(f"\n[rex-calls] start ({mode} harness): {len(calls)} rex calls, {status} program_status, "
                      f"{process} process, {capture} capture", file=sys.stderr)

    def test_close_call_count_bound(self) -> None:
        block = self.start("lane-z")["pane_id"]
        before = len(self.calls())
        closed = self.lane("close", "lane-z")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        calls = self.calls()[before:]
        self.assertIn(["block", "close", block], calls)
        self.assertEqual(len([call for call in calls if call[:2] == ["block", "close"]]), 1, calls)
        self.assertFalse([call for call in calls if call[:1] == ["events"]], calls)  # no stream to close a lane
        self.assertLessEqual(len([call for call in calls if call[-1:] == ["program_status"]]), 2, calls)
        self.assertLessEqual(len(calls), 11, calls)  # measured: 11, as before
        print(f"\n[rex-calls] close: {len(calls)} rex calls: {[' '.join(call[:2]) for call in calls]}", file=sys.stderr)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
