#!/usr/bin/env python3
"""lane starts, sends to, waits for, lists and closes lanes; fake herdr, codex, claude and pi, no server.

This file holds the polling-path send/wait tests (LaneTests) and the helpers and fixtures the other
test_lane_*.py files import: start, trust, close, status, coordination, prune, state, watch, engine.
"""
from __future__ import annotations

import contextlib
import hashlib
import importlib
import importlib.util
import json
import re
import os
import signal
import subprocess
import sys
import time
import unittest
import unittest.mock
from pathlib import Path
from typing import Any

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import (  # noqa: E402
    FAKE_CODEX, FAKE_HERDR_CLI, FAKE_HERDR_SERVER, owner_env, temporary_directory,
)
from loomatic_testkit.constants import constants, merged  # noqa: E402


ROOT = Path(__file__).resolve().parents[4]
TOOL = ROOT / "tools/mux/bin/lane"
GIT_ENV = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}


def path_without_ff(bin_dir: Path) -> str:
    """The test PATH: fakes first, and no installed git-ff-default (tests mock it)."""
    rest = [d for d in os.environ["PATH"].split(os.pathsep) if d and not (Path(d) / "git-ff-default").exists()]
    return os.pathsep.join([str(bin_dir), *rest])


def git_repo(path: Path, origin: str | None) -> Path:
    path.mkdir(parents=True, exist_ok=True)
    subprocess.run(["git", "init", "-q", str(path)], check=True, env=GIT_ENV)
    if origin:
        subprocess.run(["git", "-C", str(path), "remote", "add", "origin", origin], check=True, env=GIT_ENV)
    return path


# The modules cli.py imports at dispatch (send and wait: sending), loaded together by lane_module("cli").
CLI_COMMAND_MODULES = ("api", "assignment", "checkpoints", "closing", "forwarded", "forwarding", "pausing", "processes",
                       "pruning", "quota", "reporting", "rerouting", "results", "routing", "sending", "sessions",
                       "starting", "watching")


def pid_alive(pid: int) -> bool:
    """Whether `pid` still runs (a detached process: reparented, so reaped as soon as it exits)."""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True

def lane_module(name: str, **env: str):
    """A module of the lane engine (mux_lane), freshly imported: its constants read the environment. `cli`
    imports each command's modules when it dispatches it: lane_module("cli") loads them all, as
    if every command had run, so the tests find the whole engine in sys.modules."""
    for loaded in [key for key in sys.modules if key.split(".")[0] == "mux_lane"]:
        del sys.modules[loaded]
    written, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in the sources
    sys.path.insert(0, str(ROOT / "tools/mux/lib"))
    try:
        with unittest.mock.patch.dict(os.environ, env):
            module = importlib.import_module(f"mux_lane.{name}")
            if name == "cli":
                for command_module in CLI_COMMAND_MODULES:
                    importlib.import_module(f"mux_lane.{command_module}")
            return module
    finally:
        sys.path.remove(str(ROOT / "tools/mux/lib"))
        sys.dont_write_bytecode = written


def watch_marker(lanes: Path, lane: str) -> Path:
    """Where a running `lane watch` marks `lane` (#234 B4): its caller's `.meta/watch-<caller>.pid` beside the lane's
    record (the first, by name, when several callers watch it); a path that never exists while none does."""
    meta = lanes / lane / ".meta"
    found = sorted(meta.glob("watch-*.pid"))
    return found[0] if found else meta / "watch-none.pid"


def usage_rows(directory: Path, target: str | None = None) -> list[dict]:
    """The usage log's rows (<state>/lane/events.jsonl, usage.py) in a state directory, a target's only when named."""
    path = directory / "events.jsonl"
    rows = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
    return [row for row in rows if target is None or row.get("target") == target]


def assignment(directory: Path, lane: str) -> dict:
    """A lane's assignment record (<state>/lane/<lane>/.meta/assignment.json), {} without one."""
    path = directory / lane / ".meta" / "assignment.json"
    return json.loads(path.read_text()) if path.exists() else {}


def cursor(directory: Path, lane: str, who: str) -> dict:
    """`who`'s cursor of the lane's current send (<state>/lane/<lane>/.meta/cursor-<who>), {} without one or for an
    earlier send or send time (an addendum: what delivery.advance starts afresh)."""
    path = directory / lane / ".meta" / f"cursor-{who}"
    held = json.loads(path.read_text()) if path.exists() else {}
    record = assignment(directory, lane)
    same = held.get("send_id") and (held.get("send_id"), held.get("sent")) == (record.get("send_id"), record.get("sent"))
    return held if same else {}


def assign(directory: Path, lane: str, *, sent: float, result_file: Path | None = None,
           checkpoints: dict | None = None, submitted: str | None = None, delivered: str | None = None,
           send_id: str | None = None) -> dict:
    """Write a lane's assignment record as a send's (assignments.begin, then submitted), keyed to the pane identity its
    start record names: a server and an instance are added to the start record when it has none, so the lane engine
    finds the record with no multiplexer call. `sent`: the send's time; `submitted`: what its submission showed."""
    start_path = directory / lane / ".meta" / "lane.json"
    start = json.loads(start_path.read_text())
    start.setdefault("server", "fake-server")
    start.setdefault("instance", f"fake-instance-{lane}")
    start_path.write_text(json.dumps(start))
    record = {"v": 1, "target": lane, "provider": start.get("backend") or "herdr", "server": start["server"],
              "pane": start["pane_id"], "instance": start["instance"], "send_id": send_id or f"send-{lane}",
              "result_path": str(result_file) if result_file else None, "sent": sent, "submitted": submitted,
              "checkpoints": checkpoints, "announced": None, "delivered": delivered, "failure": None,
              "updated": time.time()}
    meta = directory / lane / ".meta"
    meta.mkdir(parents=True, exist_ok=True)
    (meta / "assignment.json").write_text(json.dumps(record))
    return record


def identity_calls(agent: str, pane: str = "w1:p1") -> list[str]:
    """The herdr calls a send to a bare agent (no start record) makes first, for its assignment record's key: the
    agent's pane (`agent get`), then that pane's instance (`pane process-info`; stage 13 B3, #234)."""
    return [f"herdr agent get {agent}", f"herdr pane process-info --pane {pane}"]


class LaneTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        base = Path(self.tmp.name)
        bin_dir = base / "bin"
        bin_dir.mkdir()
        for name, body in (("herdr", FAKE_HERDR_CLI), ("codex", FAKE_CODEX)):
            (bin_dir / name).write_text(body)
            (bin_dir / name).chmod(0o755)
        self.calls = base / "calls.log"
        self.state = base / "state"
        self.env = {**os.environ, "MUX_BACKEND": "herdr", "PATH": path_without_ff(bin_dir), "FAKE_LOG": str(self.calls),
                    "XDG_STATE_HOME": str(self.state), "FAKE_WAIT": "done", "CODEX_HOME": str(base / "codex-home"),
                    # No event bus: these tests cover the polling path (test_herdr_events covers events).
                    "HERDR_SOCKET_PATH": str(base / "no-herdr.sock"),
                    # The caller: a coordinator pane keeps its own cursor (the shared "default" replays, #234 B4).
                    "HERDR_PANE_ID": "w9:p9"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE"):
            self.env.pop(key, None)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=30)

    def lines(self) -> list[str]:
        return self.calls.read_text().splitlines() if self.calls.exists() else []

    def log(self, lane: str) -> str:
        return (self.state / f"lane/{lane}/.meta/log").read_text()

    def wait_for(self, condition, seconds: float = 15) -> None:
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline and not condition():
            time.sleep(0.1)

    def test_send_submits_with_the_activity_gate_then_waits_in_two_phases(self) -> None:
        # An unconfirmed submission (stalled): the wait lets the lane resume first, then the settled wait.
        result = self.run_tool("send", "lane-a", "do it", "--timeout-min", "2", "--no-detach", CODEX_THREAD_ID="thread-1",
                               FAKE_SUBMIT="stalled")
        self.assertEqual(result.returncode, 0, result.stderr)
        get, info, prompt, resume, wait, screen, queue = self.lines()
        self.assertEqual([get, info], identity_calls("lane-a"))
        self.assertEqual(prompt, "herdr agent prompt lane-a do it --wait --until working --until blocked --timeout 60000")
        self.assertEqual(resume, "herdr agent wait lane-a --until working --timeout 20000")
        self.assertEqual(wait, "herdr agent wait lane-a --until idle --until done --until blocked --until unknown --timeout 120000")
        # Settled: its screen is read for a harness error (Rex's wait_state reports one as "failed").
        self.assertEqual(screen, "herdr agent read lane-a --source recent-unwrapped")
        self.assertTrue(queue.startswith("codex queue --thread thread-1 --message Herdr lane lane-a settled: done."), queue)
        self.assertIn("settled: done", self.log("lane-a"))

    def test_foreground_prints_the_outcome_for_claude_and_pi(self) -> None:
        result = self.run_tool("wait", "lane-f", "--foreground", "--timeout-min", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Herdr lane lane-f settled: done.", result.stdout)
        self.assertFalse(any(line.startswith("codex") for line in self.lines()))

    def test_stalled_submission_is_waited_on_and_reported(self) -> None:
        result = self.run_tool("send", "lane-s", "x", "--foreground", FAKE_SUBMIT="stalled")
        self.assertIn("settled: done.", result.stdout)
        self.assertIn("agent_prompt_stalled", result.stdout)
        self.assertIn("inspect before resending", result.stdout)

    # The assignment record: what the submission showed, and the pre-wait for work it lets a later wait skip.

    def record_path(self, target: str) -> Path | None:
        """Where the target's assignment record is (a bare agent's under .pane/, a lane's in its directory)."""
        for path in sorted((self.state / "lane").glob("**/assignment.json")):
            if json.loads(path.read_text()).get("target") == target:
                return path
        return None

    def record(self, target: str) -> dict:
        path = self.record_path(target)
        return json.loads(path.read_text()) if path is not None else {}

    def new_task(self, lane: str, text: str = "task", **env: str) -> Path:
        """`send <lane> <text> --new-result --no-wait`: the result file the lane's assignment record names now, which a
        wait waits on (#234 B9: no command names a path). The calls log starts afresh after it."""
        sent = self.run_tool("send", lane, text, "--no-wait", "--new-result", **env)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.calls.unlink(missing_ok=True)
        return Path(self.record(lane)["result_path"])

    def wait_pids(self) -> list[Path]:
        """Every caller's armed-wait marker in the state directory (assignments.wait_marker)."""
        return sorted((self.state / "lane").glob("**/wait-*.pid"))

    def test_a_confirmed_submission_lets_a_rearmed_wait_skip_the_pre_wait(self) -> None:
        # The send's own wait after a confirmed submission (plain contact: no result file): the settled wait at once.
        self.run_tool("send", "lane-c", "x", "--foreground", "--timeout-min", "1")
        self.assertEqual(self.lines(), [*identity_calls("lane-c"),
                                        "herdr agent prompt lane-c x --wait --until working --until blocked "
                                        "--timeout 60000", "herdr agent wait lane-c --until idle --until done "
                                        "--until blocked --until unknown --timeout 60000",
                                        "herdr agent read lane-c --source recent-unwrapped"])
        result_file = self.new_task("lane-c", "x")
        self.assertEqual(self.record("lane-c")["submitted"], "working")
        began = time.monotonic()
        # The lane is idle (agent get) and never resumes (a pre-wait for work would time out): a re-armed wait
        # that still ran the pre-wait would show it in the calls below.
        waited = self.run_tool("wait", "lane-c", "--foreground",
                               "--timeout-min", "1", FAKE_STATUS="idle", FAKE_RESUME="timeout", FAKE_WAIT="idle",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", waited.stdout, waited.stdout + waited.stderr)
        self.assertNotIn("herdr agent wait lane-c --until working --timeout 20000", self.lines())
        # The idle lane's file wait is the first thing it does after its record's key (a bare agent's, each wait: stage
        # 13 B4): a look (an idle lane's screen and its own jobs too), then the polls (--until blocked).
        self.assertEqual(self.lines()[:6], [*identity_calls("lane-c"), "herdr agent get lane-c",
                                            "herdr agent read lane-c --source recent-unwrapped",
                                            "herdr pane process-info --pane w1:p1",
                                            "herdr agent wait lane-c --until blocked --timeout 5000"], self.lines())
        self.assertLess(time.monotonic() - began, 5)

    def test_an_unconfirmed_legacy_or_dialog_submission_keeps_the_pre_wait(self) -> None:
        resume = "herdr agent wait lane-u --until working --timeout 20000"
        sent = self.run_tool("send", "lane-u", "x", "--no-wait", FAKE_SUBMIT="stalled")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        self.assertEqual(self.record("lane-u")["submitted"], "unconfirmed")
        self.calls.unlink()
        self.run_tool("wait", "lane-u", "--foreground", "--timeout-min", "1")
        self.assertEqual(self.lines()[:3], [*identity_calls("lane-u"), resume])  # after its record's key (B4)
        # A record with no `submitted`; a submission that stopped on a dialog, and a confirmed one whose last outcome
        # given to this caller (its cursor) was a dialog (the coordinator answered it): the lane resumes first.
        path = self.record_path("lane-u")
        assert path is not None
        for submitted, last in ((None, None), ("blocked", None), ("working", "blocked")):
            with self.subTest(submitted=submitted, last=last):
                record = {**json.loads(path.read_text()), "submitted": submitted}
                path.write_text(json.dumps(record))
                cursor = path.with_name("cursor-w9:p9")
                cursor.unlink(missing_ok=True)
                if last:
                    cursor.write_text(json.dumps({"caller": "w9:p9", "send_id": record["send_id"],
                                                  "sent": record["sent"], "kind": last}))
                self.calls.unlink()
                self.run_tool("wait", "lane-u", "--foreground", "--timeout-min", "1")
                self.assertEqual(self.lines()[:3], [*identity_calls("lane-u"), resume])

    def test_send_no_wait_then_an_immediate_wait_gives_no_false_settle(self) -> None:
        result_file = self.new_task("lane-n", "x")
        self.assertEqual(self.record("lane-n")["submitted"], "working")
        # The wait skips the pre-wait and finds the lane idle at each look (FAKE_STATUS) before its result:
        # idle is no end (no settle, no quiet: the grace is minutes), only the result written on the second
        # poll ends it.
        waited = self.run_tool("wait", "lane-n", "--foreground", "--timeout-min", "1",
                               FAKE_STATUS="idle", FAKE_RESUME="timeout", FAKE_WAIT="idle",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", waited.stdout, waited.stdout + waited.stderr)
        self.assertNotIn("settled", waited.stdout)
        self.assertNotIn("quiet", waited.stdout)
        polls = [line for line in self.lines() if line == "herdr agent wait lane-n --until blocked --timeout 5000"]
        self.assertEqual(len(polls), 2, self.lines())  # it was idle through the first poll and did not end there
        self.assertNotIn("herdr agent wait lane-n --until working --timeout 20000", self.lines())

    def test_a_send_writes_its_assignment_record_and_a_usage_row(self) -> None:
        """Re-pinned from the delivery record (`.sent`) and event log (#234 B5): a send keeps its assignment record
        (the result path, what the submission showed; no file content since #234 B9) and one usage-log row (no body); a
        send that never went in is a `failed` row and leaves the record's send as it was."""
        sent = self.run_tool("send", "lane-s", "the prompt text", "--no-wait", "--new-result", HERDR_PANE_ID="w1:p7")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        record = self.record("lane-s")
        self.assertEqual(record["submitted"], "working")
        self.assertEqual(Path(record["result_path"]).parent, self.state / "lane" / "lane-s")
        self.assertNotIn("prior_result", record)
        self.assertFalse((self.state / "lane/lane-s.sent").exists())
        self.assertFalse((self.state / "lane/lane-s.events").exists())
        [row] = usage_rows(self.state / "lane", "lane-s")
        self.assertEqual((row["ev"], row["send_id"], row["caller"], row["outcome"], row["armed"]),
                         ("send", record["send_id"], "w1:p7", "working", False))
        self.assertNotIn("the prompt text", (self.state / "lane/events.jsonl").read_text())
        failed = self.run_tool("send", "lane-s", "x", "--no-wait", FAKE_SUBMIT="blocked", HERDR_PANE_ID="w1:p7")
        self.assertEqual(failed.returncode, 1)
        self.assertEqual(usage_rows(self.state / "lane", "lane-s")[-1]["outcome"], "failed")
        self.assertEqual(self.record("lane-s")["send_id"], record["send_id"])  # not sent: the prior send kept

    def test_a_lane_on_a_dialog_gets_nothing_and_no_wait(self) -> None:
        result = self.run_tool("send", "lane-d", "x", "--foreground", FAKE_SUBMIT="blocked")
        self.assertIn("is waiting on a dialog, nothing was sent", result.stdout)
        self.assertEqual(self.lines()[:2], identity_calls("lane-d"))
        self.assertEqual(len(self.lines()), 3)
        detached = self.run_tool("send", "lane-d", "x", "--thread", "t", FAKE_SUBMIT="blocked")
        self.assertEqual(detached.returncode, 1)
        self.assertIn("waiting on a dialog", detached.stderr)

    def test_timeout_asks_to_inspect_and_rearm(self) -> None:
        self.run_tool("wait", "lane-b", "--thread", "t", "--timeout-min", "0.5", "--no-detach", FAKE_WAIT="timeout")
        queue = self.lines()[-1]
        self.assertIn("the 0.5-minute wait timed out", queue)
        self.assertIn("re-arm with lane wait lane-b or report", queue)

    def test_a_lane_that_never_resumes_still_gets_the_settled_wait(self) -> None:
        # A stale blocked/idle state, or a lane that settled before the wait.
        self.run_tool("wait", "lane-r", "--thread", "t", "--no-detach", FAKE_RESUME="timeout", FAKE_WAIT="blocked")
        self.assertEqual(self.lines()[:2], identity_calls("lane-r"))  # a bare agent's record key, first (B4)
        self.assertEqual(self.lines()[3], "herdr agent wait lane-r --until idle --until done --until blocked --until unknown --timeout 3600000")
        self.assertIn("settled: blocked", self.lines()[-1])

    def test_a_missing_lane_is_reported_without_the_settled_wait(self) -> None:
        # A gone agent is the wait's pane_gone, as on Rex: the lane is recorded gone, never a failed wait.
        self.run_tool("wait", "lane-g", "--thread", "t", "--no-detach", FAKE_RESUME="missing")
        self.assertEqual(self.lines()[:2], identity_calls("lane-g"))  # a bare agent's record key, first (B4)
        self.assertEqual(len(self.lines()), 4)
        self.assertIn("its pane exited or was closed", self.lines()[-1])

    def test_a_settled_wait_on_a_harness_error_is_failed(self) -> None:
        # As Rex's wait_state reports Pi's error: a lane idle on a harness error marker settled on that error.
        real = Path(self.tmp.name) / "bin/herdr-real"
        herdr = Path(self.tmp.name) / "bin/herdr"
        herdr.rename(real)
        herdr.write_text('#!/bin/sh\nif [ "$1 $2" = "agent read" ]; then echo "herdr $*" >> "$FAKE_LOG"; '
                         'printf "● Working on it\\n■ stream error: unexpected status 401 Unauthorized\\n'
                         '› Ask Codex to do anything\\n"; exit 0; fi\n'
                         f'exec "{real}" "$@"\n')
        herdr.chmod(0o755)
        out = self.run_tool("wait", "lane-e", "--foreground", FAKE_WAIT="idle")
        self.assertIn("settled on a harness error: '■ stream error: unexpected status 401 Unauthorized'", out.stdout)
        self.assertIn("herdr agent read lane-e --source recent-unwrapped", self.lines())

    def test_a_result_file_wait_ignores_idle_and_ends_at_the_final_result_line(self) -> None:
        """Re-pinned from --until-file (#234 B9): the wait on the result file a --new-result send allocated. Bounded
        (0.25 min) below the subprocess timeout, so a wait that never sees the line fails by assertion."""
        result_file = self.new_task("lane-u", FAKE_SUBMIT="stalled")  # unconfirmed: the wait's pre-wait runs
        result_file.write_text("RESULT: an earlier draft\nstill working\n")
        result = self.run_tool("wait", "lane-u", "--foreground", "--timeout-min", "0.25",
                               FAKE_RESULT_FILE=str(result_file),
                               FAKE_RESULT_TEXT="```\nfindings\n**RESULT: done**, see above\n```\n")
        self.assertIn(f"{result_file} ends with '**RESULT: done**, see above'. The lane is done.", result.stdout)
        self.assertEqual(self.lines().count("herdr agent wait lane-u --until blocked --timeout 5000"), 2)
        for bound in (3600000, 15000):  # never a plain state wait (the default bound's, or this wait's)
            self.assertNotIn("herdr agent wait lane-u --until idle --until done --until blocked --until unknown "
                             f"--timeout {bound}", self.lines())
        # The line alone does not end the wait: the lane gets to finish its turn first.
        self.assertEqual(self.lines()[-1], "herdr agent wait lane-u --until idle --until done --until blocked --until unknown --timeout 300000")
        self.assertIn(f"result={result_file}", self.log("lane-u"))

    def test_an_answered_result_does_not_end_the_wait_after_the_next_send(self) -> None:
        """The answer to a RESULT: BLOCKED a wait gave this caller is an addendum (the same assignment and result file):
        its wait does not end on the line it answered, only on the lane's rewrite (#234 B9: the caller's cursor, no
        file time)."""
        result_file = self.new_task("lane-x")
        result_file.write_text("RESULT: BLOCKED need the database name\n")
        told = self.run_tool("wait", "lane-x", "--foreground", "--timeout-min", "0.5")
        self.assertIn("ends with 'RESULT: BLOCKED need the database name'", told.stdout, told.stdout + told.stderr)
        self.calls.unlink()
        result = self.run_tool("send", "lane-x", "use db main", "--foreground",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("ends with 'RESULT: done'", result.stdout)
        self.assertEqual(self.lines()[:2], identity_calls("lane-x"))  # a bare agent: its record's key, each send
        self.assertTrue(self.lines()[2].startswith("herdr agent prompt lane-x use db main"))

    def test_a_complete_result_file_only_waits_for_the_turn_to_end(self) -> None:
        result_file = self.new_task("lane-z", "go")
        result_file.write_text("RESULT: done\n")
        result = self.run_tool("wait", "lane-z", "--foreground")
        self.assertIn("ends with 'RESULT: done'. The lane is done.", result.stdout)
        # Marked as delivered (the assignment record's `delivered`, #234 B5: was `.seen`), so laneguard never calls
        # it unread after this wait is gone.
        self.assertEqual(self.record("lane-z")["delivered"], hashlib.sha256(result_file.read_bytes()).hexdigest())
        self.assertEqual(self.lines(), [*identity_calls("lane-z"), "herdr agent wait lane-z --until idle --until done "
                                        "--until blocked --until unknown --timeout 300000"])

    def test_a_lane_still_working_after_its_result_line_is_reported_with_close_wait(self) -> None:
        result_file = self.new_task("lane-z")
        result_file.write_text("RESULT: done\n")
        result = self.run_tool("wait", "lane-z", "--foreground", FAKE_WAIT="timeout")
        self.assertIn("ends with 'RESULT: done'. The lane is still working 5 min later", result.stdout)
        self.assertIn("lane close lane-z --wait", result.stdout)

    def test_a_reused_lane_ignores_the_previous_result_even_when_touched(self) -> None:
        """A reused lane's new task (--new-result) waits on a new result file: the previous task's, even rewritten,
        is never this task's result (#234 B9: by the assignment record, not the file's time or content)."""
        result_file = self.new_task("lane-t", "task 1")
        result_file.write_text("RESULT: done\n")
        # The lane rewrites the old content unchanged: still the previous task's result.
        result = self.run_tool("send", "lane-t", "task 2", "--foreground", "--timeout-min", "0.05", "--new-result",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("the 0.05-minute wait timed out", result.stdout)
        self.assertNotEqual(self.record("lane-t")["result_path"], str(result_file))

    def test_a_result_file_wait_ends_at_blocked_a_failure_or_the_timeout(self) -> None:
        """Re-pinned from --until-file (#234 B9): the wait on the result file a --new-result send allocated."""
        missing = self.new_task("lane-v")
        blocked = self.run_tool("wait", "lane-v", "--foreground", FAKE_BLOCKED="blocked")
        self.assertIn("settled: blocked", blocked.stdout)
        self.assertIn("goes to the user with your question tool", blocked.stdout)
        gone = self.run_tool("wait", "lane-v", "--foreground", FAKE_BLOCKED="missing")
        self.assertIn(f"its pane exited or was closed before {missing} ended with a RESULT: line", gone.stdout)
        self.new_task("lane-w")
        late = self.run_tool("wait", "lane-w", "--foreground", "--timeout-min", "0.02")
        self.assertIn("the 0.02-minute wait timed out", late.stdout)
        self.assertIn("re-arm with lane wait lane-w or report", late.stdout)

    def test_until_file_is_an_unknown_option_on_send_and_wait(self) -> None:
        """#234 B9: no command names a result path (the assignment record keeps it): --until-file is refused as an
        unknown option on send and on wait (exit 2), before any multiplexer call."""
        path = str(Path(self.tmp.name) / "result.md")
        for argv in (("send", "lane-y", "go", "--until-file", path, "--no-wait"),
                     ("wait", "lane-y", "--until-file", path, "--foreground", "--timeout-min", "0.01")):
            with self.subTest(argv=argv):
                result = self.run_tool(*argv)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("unrecognized arguments: --until-file", result.stderr)
        self.assertEqual(self.lines(), [])

    def test_missing_binaries_are_logged_not_lost(self) -> None:
        path = str(Path(self.env["PATH"].split(":")[0]).with_name("empty"))
        result = self.run_tool("wait", "lane-h", "--thread", "t", "--no-detach", PATH=path)
        self.assertEqual(result.returncode, 0, result.stderr)
        log = self.log("lane-h")
        self.assertIn("the wait failed", log)
        self.assertIn("codex queue failed", log)
        self.assertIn("Herdr notification failed", log)

    def test_rearming_replaces_the_running_detached_wait(self) -> None:
        # The first wait's lane never settles while the test runs (no fixed delay a loaded machine could
        # outlast): only the replacement ends it. The release lets it end anyway if the test fails first.
        release = Path(self.tmp.name) / "release"
        first = self.run_tool("wait", "lane-i", "--thread", "t", FAKE_HOLD=str(release))
        try:
            self.assertEqual(first.returncode, 0, first.stderr)
            self.wait_for(lambda: bool(self.wait_pids()))
            [pid_file] = self.wait_pids()
            old = json.loads(pid_file.read_text())["pid"]
            second = self.run_tool("wait", "lane-i", "--thread", "t")
            self.assertEqual(second.returncode, 0, second.stderr)
            self.wait_for(lambda: any(line.startswith("codex queue") for line in self.lines()))
            self.wait_for(lambda: "stopped by SIGTERM" in self.log("lane-i"))
        finally:
            release.touch()
        # Both waits are detached: each writes its record and log after the events above, so tearDown removes
        # the state directory only once both are gone.
        waits = {int(pid) for pid in re.findall(r"armed lane=lane-i .*?pid=(\d+)", self.log("lane-i"))}
        self.assertEqual(len(waits), 2, self.log("lane-i"))
        self.wait_for(lambda: not any(pid_alive(pid) for pid in waits))
        self.assertFalse([pid for pid in waits if pid_alive(pid)], "both waits exit")
        queues = [line for line in self.lines() if line.startswith("codex queue")]
        self.assertEqual(len(queues), 1, self.lines())
        self.assertIn(f"replaced the earlier wait pid={old}", self.log("lane-i"))
        self.assertIn("replaced by a newer `lane wait`", self.log("lane-i"))

    def test_a_herdr_call_stopped_before_its_wait_is_the_wait_stopped_not_a_failure(self) -> None:
        """A replacement writes the wait's marker before any signal: a herdr call that died of SIGTERM while that
        marker names its wait was stopped with it, never reported as the wait failing (exit -15)."""
        # No pane identity (FAKE_SHELL_PID ""): the wait keeps the flat <lane>.pid the fake's marker sits beside.
        result = self.run_tool("wait", "lane-replaced", "--foreground", FAKE_STOP="replaced", FAKE_SHELL_PID="")
        self.assertEqual(result.returncode, 5, result.stdout + result.stderr)  # REPLACED_EXIT
        self.assertIn("replaced by a newer `lane wait`", result.stdout)
        self.assertNotIn("the wait failed", result.stdout + self.log("lane-replaced"))
        self.assertIn("stopped by SIGTERM", self.log("lane-replaced"))
        self.assertFalse((self.state / "lane/lane-replaced/.meta/pid").exists())

    def test_an_agent_get_stopped_by_a_replacement_is_the_wait_stopped(self) -> None:
        """As a stopped `agent wait` above, and as Rex's rex_run: a JSON call (`agent get`, the polled wait's look)
        that died of SIGTERM while the replacement marker names this wait ends the wait replaced, not failed."""
        real = Path(self.tmp.name) / "bin/herdr-real"
        herdr = Path(self.tmp.name) / "bin/herdr"
        herdr.rename(real)
        # The look's `agent get` (the second: the first is the record key's), stopped once the replacement marker
        # (FAKE_GET_STOP, beside the wait's own marker) names this wait.
        herdr.write_text('#!/bin/sh\nif [ "$1 $2" = "agent get" ] && [ -n "$FAKE_GET_STOP" ]; then\n'
                         '  n=$(($(cat "$FAKE_GET_STOP.count" 2>/dev/null || echo 0) + 1)); '
                         'echo $n > "$FAKE_GET_STOP.count"\n'
                         '  if [ $n -ge 2 ]; then printf \'{"pid": %s, "by": "lane wait"}\' "$PPID" '
                         '> "$FAKE_GET_STOP"; kill -TERM $$; fi\nfi\n'
                         'if [ -n "$FAKE_STDIN_PROBE" ]; then cat >> "$FAKE_STDIN_PROBE"; fi\n'
                         f'exec "{real}" "$@"\n')
        herdr.chmod(0o755)
        self.new_task("lane-g")  # its result file: a polled wait looks at the lane (#234 B9: no --until-file)
        record = self.record_path("lane-g")
        assert record is not None
        result = self.run_tool("wait", "lane-g", "--foreground",
                               FAKE_GET_STOP=str(record.with_name("wait-w9:p9.replaced")))
        self.assertEqual(result.returncode, 5, result.stdout + result.stderr)  # REPLACED_EXIT
        self.assertIn("replaced by a newer `lane wait`", result.stdout)
        self.assertIn("stopped by SIGTERM", self.log("lane-g"))
        # Every herdr call runs with no stdin: over SSH a remote op's stdin is its coordinator's session.
        probe = Path(self.tmp.name) / "stdin-probe"
        subprocess.run([sys.executable, str(TOOL), "wait", "lane-p", "--foreground", "--timeout-min", "0.01"],
                       env={**self.env, "FAKE_STDIN_PROBE": str(probe)},
                       input="the coordinator's stdin\n", capture_output=True, text=True, timeout=30)
        self.assertTrue(probe.exists())
        self.assertEqual(probe.read_text(), "")

    def test_a_herdr_call_killed_on_its_own_is_the_wait_failing(self) -> None:
        """Someone else killing only the wait's herdr call (no replacement marker, or one naming another process)
        is a failure its coordinator hears, never a stop."""
        for mode in ("alone", "other"):
            with self.subTest(mode=mode):
                lane = f"lane-{mode}"
                result = self.run_tool("wait", lane, "--foreground", FAKE_STOP=mode, FAKE_SHELL_PID="")
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertIn(f"Herdr lane {lane}: the wait failed (exit -15)", result.stdout)
                self.assertNotIn("stopped", result.stdout + self.log(lane))

    def test_a_second_stop_signal_during_the_stop_is_the_same_stop(self) -> None:
        """The replacement's own SIGTERM reaching the wait while it already stops (its herdr call died first)
        never runs the stop again: that second run found the marker taken and logged the wait as stopped."""
        import fcntl
        release = Path(self.tmp.name) / "release"
        wait = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-n", "--foreground"],
                                env={**self.env, "FAKE_HOLD": str(release), "FAKE_STOP": "replaced",
                                     "FAKE_SHELL_PID": ""},  # no pane identity: the flat marker the fake writes
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.addCleanup(wait.kill)
        self.wait_for(lambda: any(line.endswith("--timeout 3600000") for line in self.lines()))  # holding
        self.assertTrue((self.state / "lane/lane-n/.meta/pid").exists())  # armed
        lock = os.open(self.state / "lane", os.O_RDONLY)
        try:
            fcntl.flock(lock, fcntl.LOCK_EX)  # held while the stop runs, after its log line
            release.touch()  # the herdr call dies of SIGTERM: the wait stops, as replaced
            self.wait_for(lambda: "replaced by a newer" in self.log("lane-n"))
            with contextlib.suppress(ProcessLookupError):
                os.kill(wait.pid, signal.SIGTERM)  # the replacement's own signal, during the stop
        finally:
            os.close(lock)
        out, err = wait.communicate(timeout=30)
        self.assertEqual(wait.returncode, 5, out + err)  # REPLACED_EXIT
        self.assertIn("replaced by a newer `lane wait`", out)
        self.assertNotIn("this wait was stopped", self.log("lane-n"))
        self.assertEqual(self.log("lane-n").count("stopped by"), 1)  # one stop, run once

    def test_a_stopped_foreground_wait_says_so_and_ends_its_herdr_call(self) -> None:
        child = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-k", "--foreground"],
                                 env={**self.env, "FAKE_DELAY": "30"}, stdout=subprocess.PIPE, text=True)
        self.wait_for(lambda: any(line.endswith("--timeout 3600000") for line in self.lines()))
        child.send_signal(signal.SIGTERM)
        out, _ = child.communicate(timeout=10)
        self.assertIn("this wait was stopped. Not a lane result: re-arm with lane wait lane-k", out)
        self.assertEqual(child.returncode, 0)
        sleeping = subprocess.run(["pgrep", "-f", f"{self.calls.parent}/bin/herdr agent wait lane-k"],
                                  capture_output=True, text=True).stdout
        self.assertEqual(sleeping.strip(), "")
        # Logged, and its pid file gone: nobody counts it as armed (Claude Code's TaskStop sends SIGTERM).
        self.assertIn("stopped by SIGTERM: Herdr lane lane-k: this wait was stopped", self.log("lane-k"))
        self.assertEqual(self.wait_pids(), [])

    def test_a_stale_pid_file_is_no_armed_wait_and_is_removed(self) -> None:
        sleeper = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", "lane", "wait", "lane-p2"])
        try:
            pid_file = self.state / "lane/lane-p/.meta/pid"
            pid_file.parent.mkdir(parents=True, exist_ok=True)
            pid_file.write_text(json.dumps({"pid": sleeper.pid, "until_file": None}))  # a reused pid: another lane's
            # No pane identity (FAKE_SHELL_PID ""): the wait's marker is that flat <lane>.pid.
            result = self.run_tool("wait", "lane-p", "--foreground", "--timeout-min", "0.02", FAKE_SHELL_PID="")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIsNone(sleeper.poll(), "a wait on another lane must never be stopped")
            self.assertNotIn("replaced the earlier wait", self.log("lane-p"))
            self.assertFalse(pid_file.exists())
        finally:
            sleeper.kill()
            sleeper.wait()

    def test_a_send_replaces_a_wait_and_keeps_its_result_file(self) -> None:
        """A send (an addendum) replaces the caller's armed wait and waits on the same result file: the assignment's
        (#234 B9: no longer the replaced wait's --until-file)."""
        result_file = self.new_task("lane-q")
        first = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-q", "--foreground"], env=self.env,
                                 stdout=subprocess.PIPE, text=True)
        self.wait_for(lambda: "--until blocked" in "\n".join(self.lines()))
        second = self.run_tool("send", "lane-q", "also fix the docs", "--foreground",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        out, _ = first.communicate(timeout=10)
        self.assertIn("replaced by a newer `lane send`, which carries on", out)
        self.assertIn("not an event, ignore it", out)
        self.assertEqual(first.returncode, 5)  # REPLACED_EXIT
        self.assertIn(f"{result_file} ends with 'RESULT: done'. The lane is done.", second.stdout)

    def test_claude_code_waits_in_the_foreground_without_flags(self) -> None:
        result = self.run_tool("wait", "lane-l", CLAUDE_CODE_SESSION_ID="session")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Herdr lane lane-l settled: done.", result.stdout)
        self.assertFalse(any(line.startswith("codex") for line in self.lines()))
        # A Codex thread still wins: the wait detaches and wakes it.
        self.run_tool("wait", "lane-l", "--no-detach", CLAUDE_CODE_SESSION_ID="session", CODEX_THREAD_ID="t")
        self.assertTrue(self.lines()[-1].startswith("codex queue --thread t"), self.lines())

    def test_send_file_submits_the_file_text_so_quoting_never_breaks(self) -> None:
        prompt = Path(self.tmp.name) / "prompt.md"
        prompt.write_text("Don't stop: it's \"quoted\", $HOME and `ticks`.\n\n")
        result = self.run_tool("send", "lane-q", "--file", str(prompt), "--foreground")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.lines()[:2], identity_calls("lane-q"))
        self.assertEqual(self.lines()[2], "herdr agent prompt lane-q Don't stop: it's \"quoted\", $HOME and `ticks`. "
                                          "--wait --until working --until blocked --timeout 60000")
        self.assertIn("settled: done", result.stdout)

    def test_send_takes_the_text_or_a_file_never_both_or_neither(self) -> None:
        prompt = Path(self.tmp.name) / "prompt.md"
        prompt.write_text("go")
        empty = Path(self.tmp.name) / "empty.md"
        empty.write_text("\n  \n")
        for args, message in ((("lane-q", "text", "--file", str(prompt)), "exactly one"),
                              (("lane-q",), "exactly one"),
                              (("lane-q", "--file", str(empty)), "is empty"),
                              (("lane-q", "--file", str(Path(self.tmp.name) / "missing.md")), "No such file")):
            with self.subTest(args=args):
                result = self.run_tool("send", *args, "--foreground")
                self.assertEqual(result.returncode, 2)
                self.assertIn(message, result.stderr)
        self.assertEqual(self.lines(), [])

    def test_close_on_done_needs_a_result_file(self) -> None:
        result = self.run_tool("wait", "lane-o", "--foreground", "--close-on-done")
        self.assertEqual(result.returncode, 2)
        self.assertIn("--close-on-done needs a result file", result.stderr)

    def test_failed_wake_falls_back_to_a_herdr_notification(self) -> None:
        self.run_tool("wait", "lane-c", "--thread", "t", "--no-detach", FAKE_CODEX_EXIT="1")
        self.assertTrue(self.lines()[-1].startswith("herdr notification show Lane lane-c needs its coordinator"))
        # The coordinator never had it: the next wait tells it again.
        self.run_tool("wait", "lane-c", "--thread", "t", "--no-detach")
        self.assertTrue(self.lines()[-1].startswith("codex queue --thread t --message Herdr lane lane-c settled"),
                        self.lines()[-1])

    def test_without_thread_or_foreground_points_to_the_wakers(self) -> None:
        result = self.run_tool("wait", "lane-d")
        self.assertEqual(result.returncode, 2)
        self.assertIn("--foreground", result.stderr)
        self.assertEqual(self.lines(), [])

    def test_detached_wait_outlives_the_caller(self) -> None:
        # The lane settles only once the test releases it (no fixed delay a loaded machine could outlast): the
        # caller returning while its wait still holds is the proof that it does not wait for it.
        release = Path(self.tmp.name) / "release"
        waits: set[int] = set()
        try:
            result = self.run_tool("send", "lane-e", "go", "--thread", "t", FAKE_HOLD=str(release))
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("armed: lane send lane-e", result.stdout)
            self.wait_for(lambda: bool(self.wait_pids()))
            waits = {json.loads(path.read_text())["pid"] for path in self.wait_pids()}
            self.assertTrue(waits and all(pid_alive(pid) for pid in waits), "the detached wait still holds")
            self.assertFalse(any(line.startswith("codex") for line in self.lines()))
        finally:
            release.touch()
        self.wait_for(lambda: any(line.startswith("codex queue") for line in self.lines()))
        self.assertTrue(any(line.startswith("codex queue --thread t") for line in self.lines()), self.lines())
        # After waking Codex the detached wait still writes its log, record and cursor: tearDown removes
        # the state directory only once it is gone (else "Directory not empty", or a state directory
        # recreated after it).
        self.wait_for(lambda: not any(pid_alive(pid) for pid in waits))
        self.assertFalse([pid for pid in waits if pid_alive(pid)], "the detached wait exits")

    def checkpoint(self, lane: str, text: str) -> None:
        """What `lane checkpoint` appends (LifecycleStatusTests in test_lane_status.py cover the command itself)."""
        path = self.state / f"lane/{lane}/.meta/checkpoints"
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("a") as handle:
            handle.write(json.dumps({"time": "2026-11-26T18:36:00+0100", "pane": "w1:p1", "text": text}) + "\n")

    def armed(self, lane: str) -> bool:
        path = self.state / f"lane/{lane}/.meta/log"
        return path.exists() and "armed" in path.read_text()

    def background(self, *args: str, **env: str) -> subprocess.Popen[str]:
        return subprocess.Popen([sys.executable, str(TOOL), *args], env={**self.env, **env},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

    def test_a_checkpoint_ends_the_wait_without_settling_and_counts_once(self) -> None:
        self.checkpoint("lane-k", "from an earlier assignment")  # before the send: never counted
        wait = self.background("send", "lane-k", "go", "--foreground", "--timeout-min", "0.5", "--new-result")
        self.wait_for(lambda: self.armed("lane-k"))
        result_file = Path(self.record("lane-k")["result_path"])
        self.checkpoint("lane-k", "night lanes may be\nreleased")
        out, err = wait.communicate(timeout=30)
        self.assertEqual(wait.returncode, 4, err)
        self.assertIn("Herdr lane lane-k: CHECKPOINT night lanes may be released (still working); "
                      "re-arm: lane wait lane-k.", out)
        self.assertNotIn("earlier assignment", out)
        self.assertIn("CHECKPOINT night lanes", self.log("lane-k"))
        # Re-armed, the same checkpoint does not end the wait again; the next one does.
        again = self.run_tool("wait", "lane-k", "--foreground", "--timeout-min", "0.02")
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertIn("the 0.02-minute wait timed out", again.stdout)
        self.checkpoint("lane-k", "second decision")
        self.checkpoint("lane-k", "third decision")
        both = self.run_tool("wait", "lane-k", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(both.returncode, 4, both.stderr)
        self.assertIn("CHECKPOINT second decision | third decision (still working)", both.stdout)
        # A final RESULT: line still wins over a checkpoint, and the outcome lists the ones it overtook.
        self.checkpoint("lane-k", "fourth")
        result_file.write_text("RESULT: done\n")
        done = self.run_tool("wait", "lane-k", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("ends with 'RESULT: done'", done.stdout)
        self.assertIn("Checkpoints since the send: fourth.", done.stdout)
        # Re-pinned from the delivery record and event log (#234 B5): this caller's cursor consumed every checkpoint
        # and holds the result; each outcome was delivered once (the usage log's rows), the result's digest in the
        # record's `delivered`.
        path = self.record_path("lane-k")
        assert path is not None
        record, cursor = json.loads(path.read_text()), json.loads(path.with_name("cursor-w9:p9").read_text())
        self.assertEqual(cursor["checkpoints"]["log"], 5)
        self.assertEqual((cursor["kind"], cursor["result"], cursor["line"]),
                         ("result", hashlib.sha256(b"RESULT: done\n").hexdigest(), "RESULT: done"))
        self.assertEqual(record["delivered"], hashlib.sha256(b"RESULT: done\n").hexdigest())
        told = [row for row in usage_rows(self.state / "lane") if row["ev"] == "deliver"]
        self.assertEqual([(row["outcome"], row["caller"], row["send_id"]) for row in told],
                         [("checkpoint", "w9:p9", record["send_id"]), ("checkpoint", "w9:p9", record["send_id"]),
                          ("result", "w9:p9", record["send_id"])])
        self.assertEqual(len([row for row in usage_rows(self.state / "lane") if row["ev"] == "arm"]), 4)

    def test_a_checkpoint_wakes_codex_with_the_outcome(self) -> None:
        self.run_tool("send", "lane-x", "go", "--thread", "t", "--no-detach", "--timeout-min", "0.02",
                      "--new-result")  # the send's record and baseline
        self.checkpoint("lane-x", "pick a db")
        result = self.run_tool("wait", "lane-x", "--thread", "t", "--no-detach", "--timeout-min", "0.5")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.lines()[-1].startswith("codex queue --thread t --message Herdr lane lane-x: CHECKPOINT "
                                                    "pick a db (still working)"), self.lines()[-1])
        self.checkpoint("lane-x", "and a port")
        self.run_tool("wait", "lane-x", "--thread", "t", "--no-detach", "--timeout-min", "0.5", FAKE_CODEX_EXIT="1")
        self.assertTrue(self.lines()[-1].startswith("herdr notification show Lane lane-x: checkpoint --body Herdr lane "
                                                    "lane-x: CHECKPOINT and a port"), self.lines()[-1])

    def in_async_list(self, shell: str, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        """Run lane as `... &` inside a compound command of a non-interactive shell."""
        command = " ".join([sys.executable, str(TOOL), *args])
        return subprocess.run([shell, "-c", f"{command} & wait $!"], env={**self.env, **env},
                              capture_output=True, text=True, timeout=30)

    def test_a_foreground_wait_backgrounded_with_amp_is_refused_and_sends_nothing(self) -> None:
        shells = [shell for shell in ("sh", "bash", "zsh") if subprocess.run(["sh", "-c", f"command -v {shell}"],
                                                                         capture_output=True).returncode == 0]
        for shell in shells:
            with self.subTest(shell=shell):
                for argv in (("send", "lane-b", "go", "--foreground"), ("wait", "lane-b", "--foreground")):
                    result = self.in_async_list(shell, *argv)
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn("refused: this runs as `... &` inside a compound shell command", result.stderr)
                    self.assertIn("one run_in_background command each. Nothing was sent.", result.stderr)
                    # nothing sent, nothing waited on; only the refusal shown as a Herdr notification
                    self.assertEqual([line for line in self.lines() if "notification show" not in line], [])
                    self.assertTrue(any("notification show lane" in line for line in self.lines()))
                    self.calls.unlink(missing_ok=True)
                # Claude Code's implied foreground is refused the same way.
                implied = self.in_async_list(shell, "send", "lane-b", "go", CLAUDE_CODE_SESSION_ID="s1")
                self.assertEqual(implied.returncode, 1)
                self.assertEqual([line for line in self.lines() if "notification show" not in line], [])
        # The escape hatch, and a detached Codex wait, which wakes its thread itself.
        for name in ("LANE_ASYNC_OK",):
            allowed = self.in_async_list("sh", "wait", "lane-b", "--foreground", "--timeout-min", "0.05",
                                         **{name: "1"})
            self.assertIn("settled: done", allowed.stdout, name)
        codex = self.in_async_list("sh", "wait", "lane-b", "--no-detach", "--timeout-min", "0.05",
                                   CODEX_THREAD_ID="thread-1")
        self.assertEqual(codex.returncode, 0, codex.stderr)
        self.assertTrue(any(line.startswith("codex queue --thread thread-1") for line in self.lines()))
        # A plain command (and Claude Code's run_in_background, checked live) keeps the signals: no refusal.
        plain = self.run_tool("wait", "lane-b", "--foreground", "--timeout-min", "0.05")
        self.assertIn("settled: done", plain.stdout)

    def test_without_a_result_file_or_the_event_bus_only_the_settle_ends_the_wait(self) -> None:
        result = self.run_tool("send", "lane-z", "go", "--foreground", "--timeout-min", "1")
        self.assertIn("settled: done", result.stdout)
        self.assertIn("no Herdr events", self.log("lane-z"))
        self.assertIn("checkpoints are not watched", self.log("lane-z"))


# lane-heavy status --json with a load and cores the test sets (FAKE_LOAD, FAKE_CORES; FAKE_LOAD5 the 5-minute load,
# else FAKE_LOAD), and the measured CPU fields only when asked: FAKE_CPU (busy percentage; FAKE_RISE the rise margin)
# or FAKE_CPU_NOTE (a failed sample).
FAKE_HEAVY = """import json, os
load = float(os.environ.get("FAKE_LOAD", "0.5"))
report = {"max": 3, "slots": [], "load": [load, float(os.environ.get("FAKE_LOAD5") or load), load],
          "cores": int(os.environ.get("FAKE_CORES", "8")), "lane_budget": int(os.environ.get("FAKE_BUDGET", "5"))}
if os.environ.get("FAKE_CPU") or os.environ.get("FAKE_CPU_NOTE"):
    report.update({"cpu_busy_pct": float(os.environ["FAKE_CPU"]) if os.environ.get("FAKE_CPU") else None,
                   "cpu_sample_s": 1.0, "cpu_max_pct": 90.0, "load_rise_pct": float(os.environ.get("FAKE_RISE", "10")),
                   **({"cpu_note": os.environ["FAKE_CPU_NOTE"]} if os.environ.get("FAKE_CPU_NOTE") else {})})
print(json.dumps(report))
"""


class LifecycleTestCase(unittest.TestCase):
    """The fake Herdr server (FAKE_HERDR_SERVER) and the helpers of the lifecycle tests (start, trust, close,
    status) and of CoordinationTests and LaneJobsTests; no test of its own."""
    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        base = Path(self.tmp.name)
        bin_dir = base / "bin"
        bin_dir.mkdir()
        (bin_dir / "herdr").write_text(FAKE_HERDR_SERVER)
        for name, body in (("claude", 'echo \'{"loggedIn": \'"${FAKE_LOGIN:-true}"\'}\''),
                           ("codex", "echo 'Logged in using ChatGPT'"), ("pi", 'echo "pi $*" >> "$FAKE_LOG"'),
                           ("agy", 'echo "agy $*" >> "$FAKE_LOG"; [ "${FAKE_LOGIN:-true}" = true ] && '
                                   'printf "gemini-3.8-flash-high\\tGemini 3.8 Flash (High)\\n"')):
            (bin_dir / name).write_text(f"#!/bin/sh\n{body}\n")
        for tool in bin_dir.iterdir():
            tool.chmod(0o755)
        self.state = base / "state.json"
        own = {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coordinator",
               "agent_session": {"value": "own-session"}}
        self.state.write_text(json.dumps({"panes": [own]}))
        self.calls = base / "calls.log"
        self.env = {**os.environ, "MUX_BACKEND": "herdr", "PATH": path_without_ff(bin_dir), "FAKE_LOG": str(self.calls),
                    "FAKE_STATE": str(self.state), "XDG_STATE_HOME": str(base / "xdg"), "HOME": str(base / "home"),
                    "CLAUDE_CODE_SESSION_ID": "own-session", "HERDR_PANE_ID": "w9:p9",
                    "HERDR_SOCKET_PATH": str(base / "no-herdr.sock")}
        for key in ("CODEX_THREAD_ID", "LOOMATIC_LANE"):
            self.env.pop(key, None)
        # The caller's heavy settings must not leak in (the test's own LANE_HEAVY_DIR is set below).
        for key in [key for key in self.env if key.startswith("LANE_HEAVY_")]:
            del self.env[key]
        self.env.pop("CLAUDE_CONFIG_DIR", None)
        self.env.pop("CODEX_HOME", None)  # Codex's config: ~/.codex/config.toml in the test's HOME
        (base / "heavy-status.py").write_text(FAKE_HEAVY)
        self.env["LANE_HEAVY_DIR"] = str(base / "heavy")
        self.env.update(constants({"mux_lane.api.HEAVY_BIN": str(base / "heavy-status.py")}))
        self.base, self.bin_dir = base, bin_dir
        self.cwd = base / "worktree"
        self.cwd.mkdir()

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env=merged(self.env, env),
                              capture_output=True, text=True, timeout=30)

    def calls_of(self, verb: str) -> list[str]:
        lines = self.calls.read_text().splitlines() if self.calls.exists() else []
        return [line for line in lines if line.startswith(f"herdr {verb}")]

    def panes(self) -> list[dict]:
        return json.loads(self.state.read_text())["panes"]

    def routing(self, text: str | None) -> dict[str, str]:
        """An environment whose routing table (${XDG_CONFIG_HOME}/mux/routing.toml) holds text; None: no table."""
        config = Path(self.tmp.name) / "config"
        table = config / "mux/routing.toml"
        table.parent.mkdir(parents=True, exist_ok=True)
        table.unlink(missing_ok=True)
        if text is not None:
            table.write_text(text)
        return {"XDG_CONFIG_HOME": str(config)}

    ROUTES = """[roles.writer]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.review]
kind = "agy"
model = "gemini-4-neon-high"

[roles.ops]
kind = "pi"
model = "openai-codex/gpt-6.1-sol"
effort = "high"
"""

    def result_file(self, text: str) -> Path:
        path = self.cwd / "result.md"
        path.write_text(text)
        return path

    def name_result(self, name: str, path: Path) -> Path:
        """Lane `name`'s assignment record naming `path` as its result file, as a `send --new-result` or `--brief`
        before leaves it (#234 B9: no command names a path): a new assignment, every caller's cursor dropped; the
        lane's next plain send keeps it. `path`."""
        lanes = self.base / "xdg" / "lane"
        for cursor in (lanes / name / ".meta").glob("cursor-*"):
            cursor.unlink()
        assign(lanes, name, sent=time.time(), result_file=path, send_id=f"send-{name}-{time.monotonic_ns()}")
        return path

    def set_status(self, lane: str, status: str) -> None:
        state = json.loads(self.state.read_text())
        next(p for p in state["panes"] if p.get("agent") == lane)["status"] = status
        self.state.write_text(json.dumps(state))

    def trust_setup(self, coordinator_origin: str, lane_origin: str | None = "git@github.com:Owner/Repo.git") -> Path:
        """The lane's repository and the coordinator's Claude config trusting another checkout."""
        git_repo(self.cwd, lane_origin)
        main = git_repo(self.base / "main-checkout", coordinator_origin)
        loose = self.base / "not-a-checkout"
        loose.mkdir()
        home = self.base / "home"
        home.mkdir(exist_ok=True)
        (home / ".claude.json").write_text(json.dumps({
            "oauthAccount": {"emailAddress": "someone@example.com"},
            "projects": {str(loose): {"hasTrustDialogAccepted": True},
                         str(self.base / "untrusted"): {"hasTrustDialogAccepted": False},
                         str(main): {"hasTrustDialogAccepted": True, "allowedTools": ["Bash(secret:*)"]}}}))
        return main

    def keys(self) -> list[str]:
        return [line.split(" ", 4)[-1] for line in self.calls_of("agent send-keys")]

    def agy_settings(self) -> Path:
        return self.base / "home/.gemini/antigravity-cli/settings.json"

    def agy_start_args(self) -> list[str]:
        args = json.loads(Path(f"{self.calls}.argv").read_text().splitlines()[-1])
        return args[args.index("--") + 1:]

    def fake_ff(self, body: str) -> None:
        tool = self.bin_dir / "git-ff-default"
        tool.write_text(f'#!/bin/sh\necho "git-ff-default $*" >> "$FAKE_LOG"\n{body}\n')
        tool.chmod(0o755)

    def codex_config(self) -> Path:
        return self.base / "home/.codex/config.toml"

    def record(self, lane: str) -> dict:
        return json.loads((self.base / f"xdg/lane/{lane}/.meta/lane.json").read_text())


def wait_for(path: Path, seconds: float = 15) -> bool:
    """Poll for a file a background process writes last."""
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if path.exists():
            return True
        time.sleep(0.05)
    return path.exists()


def no_auto_prune() -> Any:
    """The suite process for the fakes' guards (owner_env; the name is from the daily auto-prune it also turned off,
    retired with #234 D2: close's prune is synchronous and bounded). Each test_lane_*.py module starts its own in
    setUpModule and stops it in tearDownModule, never at import: a worker shares os.environ across modules."""
    return unittest.mock.patch.dict(os.environ, owner_env())


class HerdrSubmitTests(unittest.TestCase):
    """HerdrBackend.submit's answer once its one `herdr agent prompt --wait` call fails (#234 B3 review)."""

    def test_a_prompt_call_killed_past_its_bound_is_unconfirmed_and_a_refusal_sent_nothing(self) -> None:
        backend_herdr = lane_module("backend_herdr")
        backend = backend_herdr.HerdrBackend()
        with unittest.mock.patch.object(backend_herdr, "herdr", return_value=(None, "herdr_unresponsive")):
            failure, note, shown = backend.submit("lane-a", "do it")
        self.assertEqual((note, shown), ("", "unconfirmed"))
        self.assertIn("(herdr_unresponsive)", failure or "")
        self.assertIn("it may still have been delivered", failure or "")
        for refused in ("agent_not_found", "agent_blocked"):  # Herdr's own answer: the prompt never went in
            with unittest.mock.patch.object(backend_herdr, "herdr", return_value=(None, refused)):
                failure, _, shown = backend.submit("lane-a", "do it")
            self.assertIsNone(shown, refused)
            self.assertTrue(failure, refused)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
