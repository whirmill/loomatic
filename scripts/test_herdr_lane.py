#!/usr/bin/env python3
"""herdr-lane starts, sends to, waits for, lists and closes lanes; fake herdr, codex, claude and pi, no server.

This file holds the polling-path send/wait tests (LaneTests) and the helpers and fixtures the other
test_herdr_lane_*.py files import: start, trust, close, status, coordination, prune, ledger, watch, engine.
"""
from __future__ import annotations

import contextlib
import hashlib
import importlib
import importlib.util
import json
import os
import re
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


ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / "herdr/bin/herdr-lane"
GIT_ENV = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
# The line a lane start types after the lane marker: the guard on the lane's machine sets up the shims and
# the pre-push hook from that shell's own environment, its errors in the lane's log there.
# The lane pane's guard setup: lane-env's exports evaluated, or (lane-env failing or printing nothing) the refusal on
# stderr and in the lane's log and the shell exited, so no harness starts there (fail closed).
# lane-env's output is checked line by line before the eval (only its own `export NAME=VALUE` lines), and the lane's
# shims must exist after it: frozen here, never derived from the code under test.
LANE_ENV_CHECK = ("{ printf '%s\\n' \"$_le\" | LC_ALL=C grep -vqE "
                  "'^export (PATH|LOOMATIC_LANE_[A-Z0-9_]+|GIT_CONFIG_[A-Z0-9_]+)=([A-Za-z0-9_@%+=:,./-]+|"
                  "('\"'\"'[^'\"'\"']*'\"'\"'|\"'\"'\"'\")+)$'; [ $? -eq 1 ]; } && eval \"$_le\" && "
                  "[ -d \"${LOOMATIC_LANE_SHIMS:-}\" ]")
LANE_ENV_LINE = re.compile(r' _le=\$\(\S+ -B \S+/mux/lib/lane_authority\.py lane-env </dev/null '
                           r'2>>(\S+/herdr-lane/[A-Za-z0-9_.-]+\.log)\) && \[ -n "\$_le" \] && '
                           + re.escape(LANE_ENV_CHECK) + r' \|\| '
                           r"\{ _le='lane: exec-time guard setup failed here [^']*'; printf '%s\\n' \"\$_le\" >&2; "
                           r"printf '%s\\n' \"\$_le\" >>\1 2>/dev/null; exit 1; \}; unset _le$")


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
CLI_COMMAND_MODULES = ("api", "assignment", "checkpoints", "closing", "processes", "pruning", "quota",
                       "remote_ops", "reporting", "results", "routing", "sending", "sessions", "starting", "suspend", "watching")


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
    sys.path.insert(0, str(ROOT / "mux/lib"))
    try:
        with unittest.mock.patch.dict(os.environ, env):
            module = importlib.import_module(f"mux_lane.{name}")
            if name == "cli":
                for command_module in CLI_COMMAND_MODULES:
                    importlib.import_module(f"mux_lane.{command_module}")
            return module
    finally:
        sys.path.remove(str(ROOT / "mux/lib"))
        sys.dont_write_bytecode = written


def lane_events(directory: Path, lane: str) -> list[dict]:
    """A lane's event log (<lane>.events) in a state directory."""
    path = directory / f"{lane}.events"
    return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []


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
        self.env = {**os.environ, "PATH": path_without_ff(bin_dir), "FAKE_LOG": str(self.calls),
                    "XDG_STATE_HOME": str(self.state), "FAKE_WAIT": "done", "CODEX_HOME": str(base / "codex-home"),
                    # No event bus: these tests cover the polling path (test_herdr_events covers events).
                    "HERDR_SOCKET_PATH": str(base / "no-herdr.sock")}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW"):
            self.env.pop(key, None)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=30)

    def lines(self) -> list[str]:
        return self.calls.read_text().splitlines() if self.calls.exists() else []

    def log(self, lane: str) -> str:
        return (self.state / f"herdr-lane/{lane}.log").read_text()

    def wait_for(self, condition, seconds: float = 15) -> None:
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline and not condition():
            time.sleep(0.1)

    def test_send_submits_with_the_activity_gate_then_waits_in_two_phases(self) -> None:
        # An unconfirmed submission (stalled): the wait lets the lane resume first, then the settled wait.
        result = self.run_tool("send", "lane-a", "do it", "--timeout-min", "2", "--no-detach", CODEX_THREAD_ID="thread-1",
                               FAKE_SUBMIT="stalled")
        self.assertEqual(result.returncode, 0, result.stderr)
        prompt, resume, wait, screen, queue = self.lines()
        self.assertEqual(prompt, "herdr agent prompt lane-a do it --wait --until working --until blocked --timeout 60000")
        self.assertEqual(resume, "herdr agent wait lane-a --until working --timeout 20000")
        self.assertEqual(wait, "herdr agent wait lane-a --timeout 120000")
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

    # The send marker: what the submission showed, and the pre-wait for work it lets a later wait skip.

    def sent(self, lane: str) -> dict:
        return json.loads((self.state / f"herdr-lane/{lane}.sent").read_text())

    def test_a_confirmed_submission_lets_a_rearmed_wait_skip_the_pre_wait(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        sent = self.run_tool("send", "lane-c", "x", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        self.assertEqual(self.sent("lane-c")["submitted"], "working")
        self.calls.unlink()
        began = time.monotonic()
        # The lane is idle (agent get) and never resumes (a pre-wait for work would time out): a re-armed wait
        # that still ran the pre-wait would show it in the calls below.
        waited = self.run_tool("wait", "lane-c", "--foreground", "--until-file", str(result_file),
                               "--timeout-min", "1", FAKE_STATUS="idle", FAKE_RESUME="timeout", FAKE_WAIT="idle",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", waited.stdout, waited.stdout + waited.stderr)
        self.assertNotIn("herdr agent wait lane-c --until working --timeout 20000", self.lines())
        # The idle lane's file wait is the first thing it does: a look (an idle lane's screen and its own jobs
        # too), then the polls (--until blocked).
        self.assertEqual(self.lines()[:4], ["herdr agent get lane-c",
                                            "herdr agent read lane-c --source recent-unwrapped",
                                            "herdr pane process-info --pane w1:p1",
                                            "herdr agent wait lane-c --until blocked --timeout 5000"], self.lines())
        self.assertLess(time.monotonic() - began, 5)
        # The send's own wait after a confirmed submission: the settled wait at once.
        self.calls.unlink()
        self.run_tool("send", "lane-c", "x", "--foreground", "--timeout-min", "1")
        self.assertEqual(self.lines(), ["herdr agent prompt lane-c x --wait --until working --until blocked "
                                        "--timeout 60000", "herdr agent wait lane-c --timeout 60000",
                                        "herdr agent read lane-c --source recent-unwrapped"])

    def test_an_unconfirmed_legacy_or_dialog_submission_keeps_the_pre_wait(self) -> None:
        resume = "herdr agent wait lane-u --until working --timeout 20000"
        sent = self.run_tool("send", "lane-u", "x", "--no-wait", FAKE_SUBMIT="stalled")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        self.assertEqual(self.sent("lane-u")["submitted"], "unconfirmed")
        self.calls.unlink()
        self.run_tool("wait", "lane-u", "--foreground", "--timeout-min", "1")
        self.assertEqual(self.lines()[0], resume)
        # A marker written before `submitted`; a submission that stopped on a dialog, and a confirmed one whose
        # last outcome told was a dialog (the coordinator answered it): the lane resumes first.
        for change in ({"submitted": None, "last": None}, {"submitted": "blocked", "last": None},
                       {"submitted": "working", "last": {"event": 9, "kind": "blocked", "via": "wait"}}):
            with self.subTest(change=change):
                marker = {**self.sent("lane-u"), **change}
                for key in [key for key, value in change.items() if value is None]:
                    marker.pop(key)
                (self.state / "herdr-lane/lane-u.sent").write_text(json.dumps(marker))
                self.calls.unlink()
                self.run_tool("wait", "lane-u", "--foreground", "--timeout-min", "1")
                self.assertEqual(self.lines()[0], resume)

    def test_send_no_wait_then_an_immediate_wait_gives_no_false_settle(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        sent = self.run_tool("send", "lane-n", "x", "--no-wait", "--until-file", str(result_file))
        self.assertEqual(sent.returncode, 0, sent.stderr)
        self.assertEqual(self.sent("lane-n")["submitted"], "working")
        # The wait skips the pre-wait and finds the lane idle at each look (FAKE_STATUS) before its result:
        # idle is no end (no settle, no quiet: the grace is minutes), only the result written on the second
        # poll ends it.
        self.calls.unlink()
        waited = self.run_tool("wait", "lane-n", "--foreground", "--until-file", str(result_file), "--timeout-min", "1",
                               FAKE_STATUS="idle", FAKE_RESUME="timeout", FAKE_WAIT="idle",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", waited.stdout, waited.stdout + waited.stderr)
        self.assertNotIn("settled", waited.stdout)
        self.assertNotIn("quiet", waited.stdout)
        polls = [line for line in self.lines() if line == "herdr agent wait lane-n --until blocked --timeout 5000"]
        self.assertEqual(len(polls), 2, self.lines())  # it was idle through the first poll and did not end there
        self.assertNotIn("herdr agent wait lane-n --until working --timeout 20000", self.lines())

    def events(self, lane: str) -> list[dict]:
        path = self.state / f"herdr-lane/{lane}.events"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def test_a_send_is_a_new_delivery_record_with_its_event(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        result_file.write_text("old\nRESULT: done\n")
        sent = self.run_tool("send", "lane-s", "the prompt text", "--no-wait", "--until-file", str(result_file),
                             HERDR_PANE_ID="w1:p7")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        record = json.loads((self.state / "herdr-lane/lane-s.sent").read_text())
        # The keys an older reader (laneguard, the lane's machine) judges by keep their meaning; `submitted`
        # (what the submission showed) is added after the prompt went in.
        self.assertEqual(set(record), {"time", "file", "sha256", "checkpoints", "v", "send", "by", "submitted"})
        self.assertEqual(record["submitted"], "working")
        self.assertEqual((record["file"], record["v"], record["send"], record["by"]), (str(result_file), 2, 1, "w1:p7"))
        [event] = self.events("lane-s")
        self.assertEqual((event["ev"], event["seq"], event["by"], event["file"], event["sha256"], event["stale"],
                          event["no_wait"]), ("send", 1, "w1:p7", str(result_file), record["sha256"], True, True))
        self.assertNotIn("the prompt text", (self.state / "herdr-lane/lane-s.events").read_text())
        failed = self.run_tool("send", "lane-s", "x", "--no-wait", FAKE_SUBMIT="blocked", HERDR_PANE_ID="w1:p7")
        self.assertEqual(failed.returncode, 1)
        self.assertEqual([(row["ev"], row.get("send")) for row in self.events("lane-s")][1:],
                         [("send", None), ("send-failed", 2)])
        self.assertIn("dialog", self.events("lane-s")[-1]["failure"])

    def test_a_lane_on_a_dialog_gets_nothing_and_no_wait(self) -> None:
        result = self.run_tool("send", "lane-d", "x", "--foreground", FAKE_SUBMIT="blocked")
        self.assertIn("is waiting on a dialog, nothing was sent", result.stdout)
        self.assertEqual(len(self.lines()), 1)
        detached = self.run_tool("send", "lane-d", "x", "--thread", "t", FAKE_SUBMIT="blocked")
        self.assertEqual(detached.returncode, 1)
        self.assertIn("waiting on a dialog", detached.stderr)

    def test_timeout_asks_to_inspect_and_rearm(self) -> None:
        self.run_tool("wait", "lane-b", "--thread", "t", "--timeout-min", "0.5", "--no-detach", FAKE_WAIT="timeout")
        queue = self.lines()[-1]
        self.assertIn("the 0.5-minute wait timed out", queue)
        self.assertIn("re-arm with herdr-lane wait lane-b or report", queue)

    def test_a_lane_that_never_resumes_still_gets_the_settled_wait(self) -> None:
        # A stale blocked/idle state, or a lane that settled before the wait.
        self.run_tool("wait", "lane-r", "--thread", "t", "--no-detach", FAKE_RESUME="timeout", FAKE_WAIT="blocked")
        self.assertEqual(self.lines()[1], "herdr agent wait lane-r --timeout 3600000")
        self.assertIn("settled: blocked", self.lines()[-1])

    def test_a_missing_lane_is_reported_without_the_settled_wait(self) -> None:
        # A gone agent is the wait's pane_gone, as on Rex: the lane is recorded gone, never a failed wait.
        self.run_tool("wait", "lane-g", "--thread", "t", "--no-detach", FAKE_RESUME="missing")
        self.assertEqual(len(self.lines()), 2)
        self.assertIn("its pane exited or was closed", self.lines()[-1])
        self.assertEqual(lane_events(self.state / "herdr-lane", "lane-g")[-1]["ev"], "gone")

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
        out = self.run_tool("wait", "lane-e", "--foreground", "--no-checkpoints", FAKE_WAIT="idle")
        self.assertIn("settled on a harness error: '■ stream error: unexpected status 401 Unauthorized'", out.stdout)
        self.assertIn("herdr agent read lane-e --source recent-unwrapped", self.lines())
        self.assertEqual(lane_events(self.state / "herdr-lane", "lane-e")[-1]["ev"], "failed")

    def test_until_file_ignores_idle_and_ends_at_the_final_result_line(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        result_file.write_text("RESULT: an earlier draft\nstill working\n")
        result = self.run_tool("wait", "lane-u", "--foreground", "--until-file", str(result_file),
                               FAKE_RESULT_FILE=str(result_file),
                               FAKE_RESULT_TEXT="```\nfindings\n**RESULT: done**, see above\n```\n")
        self.assertIn(f"{result_file} ends with '**RESULT: done**, see above'. The lane is done.", result.stdout)
        self.assertEqual(self.lines().count("herdr agent wait lane-u --until blocked --timeout 5000"), 2)
        self.assertNotIn("herdr agent wait lane-u --timeout 3600000", self.lines())
        # The line alone does not end the wait: the lane gets to finish its turn first.
        self.assertEqual(self.lines()[-1], "herdr agent wait lane-u --until idle --until done --until blocked --until unknown --timeout 300000")
        self.assertIn(f"until_file={result_file}", self.log("lane-u"))

    def test_an_answered_result_does_not_end_the_wait_after_the_next_send(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        result_file.write_text("RESULT: BLOCKED need the database name\n")
        os.utime(result_file, (time.time() - 60, time.time() - 60))
        result = self.run_tool("send", "lane-x", "use db main", "--foreground", "--until-file", str(result_file),
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("ends with 'RESULT: done'", result.stdout)
        self.assertTrue(self.lines()[0].startswith("herdr agent prompt lane-x use db main"))

    def test_a_complete_result_file_only_waits_for_the_turn_to_end(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        result_file.write_text("RESULT: done\n")
        result = self.run_tool("wait", "lane-z", "--foreground", "--until-file", str(result_file))
        self.assertIn("ends with 'RESULT: done'. The lane is done.", result.stdout)
        # Marked as delivered, so laneguard never calls it unread after this wait is gone.
        import hashlib
        self.assertEqual((self.state / "herdr-lane/lane-z.seen").read_text(),
                         hashlib.sha256(result_file.read_bytes()).hexdigest())
        self.assertEqual(self.lines(), ["herdr agent wait lane-z --until idle --until done --until blocked --until unknown --timeout 300000"])

    def test_a_lane_still_working_after_its_result_line_is_reported_with_close_wait(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        result_file.write_text("RESULT: done\n")
        result = self.run_tool("wait", "lane-z", "--foreground", "--until-file", str(result_file), FAKE_WAIT="timeout")
        self.assertIn("ends with 'RESULT: done'. The lane is still working 5 min later", result.stdout)
        self.assertIn("herdr-lane close lane-z --wait", result.stdout)

    def test_a_reused_lane_ignores_the_previous_result_even_when_touched(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        result_file.write_text("RESULT: done\n")
        os.utime(result_file, (time.time() - 60, time.time() - 60))
        # The lane rewrites the old content unchanged: still the previous task's result.
        result = self.run_tool("send", "lane-t", "task 2", "--foreground", "--timeout-min", "0.05",
                               "--until-file", str(result_file),
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        self.assertIn("the 0.05-minute wait timed out", result.stdout)
        marker = json.loads((self.state / "herdr-lane/lane-t.sent").read_text())
        self.assertEqual(marker["file"], str(result_file))

    def test_until_file_ends_at_blocked_a_failure_or_the_timeout(self) -> None:
        missing = str(Path(self.tmp.name) / "missing.md")
        blocked = self.run_tool("wait", "lane-v", "--foreground", "--until-file", missing, FAKE_BLOCKED="blocked")
        self.assertIn("settled: blocked", blocked.stdout)
        self.assertIn("goes to the user with your question tool", blocked.stdout)
        gone = self.run_tool("wait", "lane-v", "--foreground", "--until-file", missing, FAKE_BLOCKED="missing")
        self.assertIn(f"its pane exited or was closed before {missing} ended with a RESULT: line", gone.stdout)
        self.assertEqual(lane_events(self.state / "herdr-lane", "lane-v")[-1]["ev"], "gone")
        late = self.run_tool("wait", "lane-w", "--foreground", "--timeout-min", "0.02", "--until-file", missing)
        self.assertIn("the 0.02-minute wait timed out", late.stdout)
        self.assertIn(f"re-arm with herdr-lane wait lane-w --until-file {missing}", late.stdout)

    def test_until_file_needs_an_absolute_path(self) -> None:
        result = self.run_tool("wait", "lane-y", "--foreground", "--until-file", "scratch/result.md")
        self.assertEqual(result.returncode, 2)
        self.assertIn("absolute path", result.stderr)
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
            pid_file = self.state / "herdr-lane/lane-i.pid"
            self.wait_for(pid_file.exists)
            old = json.loads(pid_file.read_text())["pid"]
            second = self.run_tool("wait", "lane-i", "--thread", "t")
            self.assertEqual(second.returncode, 0, second.stderr)
            self.wait_for(lambda: any(line.startswith("codex queue") for line in self.lines()))
            self.wait_for(lambda: any(row.get("ev") == "ended" and row.get("pid") == old
                                      for row in self.events("lane-i")))
        finally:
            release.touch()
        # Both waits are detached: each writes its ledger and log after the events above, so tearDown removes
        # the state directory only once both are gone.
        waits = {row["pid"] for row in self.events("lane-i") if row["ev"] == "armed"}
        self.wait_for(lambda: not any(pid_alive(pid) for pid in waits))
        self.assertFalse([pid for pid in waits if pid_alive(pid)], "both waits exit")
        queues = [line for line in self.lines() if line.startswith("codex queue")]
        self.assertEqual(len(queues), 1, self.lines())
        self.assertIn(f"replaced the earlier wait pid={old}", self.log("lane-i"))
        ended = [row for row in self.events("lane-i") if row["ev"] == "ended"]
        self.assertEqual([(row.get("reason"), row.get("pid"), row.get("replaced_by")) for row in ended],
                         [("replaced", old, "herdr-lane wait")])

    def test_a_herdr_call_stopped_before_its_wait_is_the_wait_stopped_not_a_failure(self) -> None:
        """A replacement writes the wait's marker before any signal: a herdr call that died of SIGTERM while that
        marker names its wait was stopped with it, never reported as the wait failing (exit -15)."""
        result = self.run_tool("wait", "lane-replaced", "--foreground", FAKE_STOP="replaced")
        self.assertEqual(result.returncode, 5, result.stdout + result.stderr)  # REPLACED_EXIT
        self.assertIn("replaced by a newer `herdr-lane wait`", result.stdout)
        self.assertNotIn("the wait failed", result.stdout + self.log("lane-replaced"))
        self.assertEqual([(row["ev"], row.get("reason"), row.get("signal")) for row in self.events("lane-replaced")],
                         [("armed", None, None), ("ended", "replaced", "SIGTERM")])
        self.assertFalse((self.state / "herdr-lane/lane-replaced.pid").exists())

    def test_an_agent_get_stopped_by_a_replacement_is_the_wait_stopped(self) -> None:
        """As a stopped `agent wait` above, and as Rex's rex_run: a JSON call (`agent get`, the polled wait's look)
        that died of SIGTERM while the replacement marker names this wait ends the wait replaced, not failed."""
        real = Path(self.tmp.name) / "bin/herdr-real"
        herdr = Path(self.tmp.name) / "bin/herdr"
        herdr.rename(real)
        herdr.write_text('#!/bin/sh\nif [ "$1 $2" = "agent get" ] && [ -n "$FAKE_GET_STOP" ]; then\n'
                         '  printf \'{"pid": %s, "by": "herdr-lane wait"}\' "$PPID" '
                         '> "$XDG_STATE_HOME/herdr-lane/$3.replaced"; kill -TERM $$\nfi\n'
                         'if [ -n "$FAKE_STDIN_PROBE" ]; then cat >> "$FAKE_STDIN_PROBE"; fi\n'
                         f'exec "{real}" "$@"\n')
        herdr.chmod(0o755)
        missing = str(Path(self.tmp.name) / "missing.md")
        result = self.run_tool("wait", "lane-g", "--foreground", "--until-file", missing, FAKE_GET_STOP="1")
        self.assertEqual(result.returncode, 5, result.stdout + result.stderr)  # REPLACED_EXIT
        self.assertIn("replaced by a newer `herdr-lane wait`", result.stdout)
        self.assertEqual(self.events("lane-g")[-1].get("reason"), "replaced")
        # Every herdr call runs with no stdin: over SSH a remote op's stdin is its coordinator's session.
        probe = Path(self.tmp.name) / "stdin-probe"
        subprocess.run([sys.executable, str(TOOL), "wait", "lane-p", "--foreground", "--timeout-min", "0.01",
                        "--until-file", missing], env={**self.env, "FAKE_STDIN_PROBE": str(probe)},
                       input="the coordinator's stdin\n", capture_output=True, text=True, timeout=30)
        self.assertTrue(probe.exists())
        self.assertEqual(probe.read_text(), "")

    def test_a_herdr_call_killed_on_its_own_is_the_wait_failing(self) -> None:
        """Someone else killing only the wait's herdr call (no replacement marker, or one naming another process)
        is a failure its coordinator hears, never a stop."""
        for mode in ("alone", "other"):
            with self.subTest(mode=mode):
                lane = f"lane-{mode}"
                result = self.run_tool("wait", lane, "--foreground", FAKE_STOP=mode)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertIn(f"Herdr lane {lane}: the wait failed (exit -15)", result.stdout)
                self.assertNotIn("stopped", result.stdout + self.log(lane))
                self.assertEqual([(row["ev"], row.get("reason"), row.get("detail")) for row in self.events(lane)],
                                 [("armed", None, None), ("ended", "error", "exit -15")])

    def test_a_second_stop_signal_during_the_stop_is_the_same_stop(self) -> None:
        """The replacement's own SIGTERM reaching the wait while it already stops (its herdr call died first)
        never runs the stop again: that second run found the marker taken and logged the wait as stopped."""
        import fcntl
        release = Path(self.tmp.name) / "release"
        wait = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-n", "--foreground"],
                                env={**self.env, "FAKE_HOLD": str(release), "FAKE_STOP": "replaced"},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.addCleanup(wait.kill)
        self.wait_for(lambda: any(line.endswith("--timeout 3600000") for line in self.lines()))  # holding
        self.assertEqual([row["ev"] for row in self.events("lane-n")], ["armed"])
        lock = os.open(self.state / "herdr-lane", os.O_RDONLY)
        try:
            fcntl.flock(lock, fcntl.LOCK_EX)  # the stop's ledger flush waits here, after its log line
            release.touch()  # the herdr call dies of SIGTERM: the wait stops, as replaced
            self.wait_for(lambda: "replaced by a newer" in self.log("lane-n"))
            with contextlib.suppress(ProcessLookupError):
                os.kill(wait.pid, signal.SIGTERM)  # the replacement's own signal, during the stop
        finally:
            os.close(lock)
        out, err = wait.communicate(timeout=30)
        self.assertEqual(wait.returncode, 5, out + err)  # REPLACED_EXIT
        self.assertIn("replaced by a newer `herdr-lane wait`", out)
        self.assertNotIn("this wait was stopped", self.log("lane-n"))
        self.wait_for(lambda: len(self.events("lane-n")) > 1)  # a flush past its bound is a detached flusher's
        self.assertEqual([(row["ev"], row.get("reason")) for row in self.events("lane-n")],
                         [("armed", None), ("ended", "replaced")])

    def test_a_stopped_foreground_wait_says_so_and_ends_its_herdr_call(self) -> None:
        child = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-k", "--foreground"],
                                 env={**self.env, "FAKE_DELAY": "30"}, stdout=subprocess.PIPE, text=True)
        self.wait_for(lambda: any(line.endswith("--timeout 3600000") for line in self.lines()))
        child.send_signal(signal.SIGTERM)
        out, _ = child.communicate(timeout=10)
        self.assertIn("this wait was stopped. Not a lane result: re-arm with herdr-lane wait lane-k", out)
        self.assertEqual(child.returncode, 0)
        sleeping = subprocess.run(["pgrep", "-f", f"{self.calls.parent}/bin/herdr agent wait lane-k"],
                                  capture_output=True, text=True).stdout
        self.assertEqual(sleeping.strip(), "")
        # Logged, and its pid file gone: nobody counts it as armed (Claude Code's TaskStop sends SIGTERM).
        self.assertIn("stopped by SIGTERM: Herdr lane lane-k: this wait was stopped", self.log("lane-k"))
        self.assertFalse((self.state / "herdr-lane/lane-k.pid").exists())
        self.assertEqual([(row["ev"], row.get("reason"), row.get("signal")) for row in self.events("lane-k")],
                         [("armed", None, None), ("ended", "stopped", "SIGTERM")])

    def test_a_stale_pid_file_is_no_armed_wait_and_is_removed(self) -> None:
        sleeper = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", "herdr-lane", "wait", "lane-p2"])
        try:
            pid_file = self.state / "herdr-lane/lane-p.pid"
            pid_file.parent.mkdir(parents=True, exist_ok=True)
            pid_file.write_text(json.dumps({"pid": sleeper.pid, "until_file": None}))  # a reused pid: another lane's
            result = self.run_tool("wait", "lane-p", "--foreground", "--timeout-min", "0.02")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIsNone(sleeper.poll(), "a wait on another lane must never be stopped")
            self.assertNotIn("replaced the earlier wait", self.log("lane-p"))
            self.assertFalse(pid_file.exists())
        finally:
            sleeper.kill()
            sleeper.wait()

    def test_a_send_replaces_a_wait_and_keeps_its_result_file(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        first = subprocess.Popen([sys.executable, str(TOOL), "wait", "lane-q", "--foreground",
                                  "--until-file", str(result_file)], env=self.env, stdout=subprocess.PIPE, text=True)
        self.wait_for(lambda: "--until blocked" in "\n".join(self.lines()))
        second = self.run_tool("send", "lane-q", "also fix the docs", "--foreground",
                               FAKE_RESULT_FILE=str(result_file), FAKE_RESULT_TEXT="RESULT: done")
        out, _ = first.communicate(timeout=10)
        self.assertIn(f"replaced by a newer `herdr-lane send --until-file {result_file}`, which carries on", out)
        self.assertIn("not an event, ignore it", out)
        self.assertEqual(first.returncode, 5)  # REPLACED_EXIT
        self.assertIn(f"ends with 'RESULT: done'. The lane is done. Kept --until-file {result_file}", second.stdout)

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
        self.assertEqual(self.lines()[0], "herdr agent prompt lane-q Don't stop: it's \"quoted\", $HOME and `ticks`. "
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
        self.assertIn("--close-on-done needs --until-file", result.stderr)

    def test_failed_wake_falls_back_to_a_herdr_notification(self) -> None:
        self.run_tool("wait", "lane-c", "--thread", "t", "--no-detach", FAKE_CODEX_EXIT="1")
        self.assertTrue(self.lines()[-1].startswith("herdr notification show Lane lane-c needs its coordinator"))
        # The coordinator never had it: logged as not delivered, the record tells nothing (still owed).
        self.assertEqual([(row["ev"], row.get("reason"), row.get("kind")) for row in self.events("lane-c")],
                         [("armed", None, None), ("ended", "not_delivered", "settled")])
        self.assertNotIn("last", json.loads((self.state / "herdr-lane/lane-c.sent").read_text()))
        self.run_tool("wait", "lane-c", "--thread", "t", "--no-detach")
        self.assertEqual(self.events("lane-c")[-1]["ev"], "settled")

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
            self.assertIn("armed: herdr-lane send lane-e", result.stdout)
            self.wait_for(lambda: any(row["ev"] == "armed" for row in self.events("lane-e")))
            waits = {row["pid"] for row in self.events("lane-e") if row["ev"] == "armed"}
            self.assertTrue(waits and all(pid_alive(pid) for pid in waits), "the detached wait still holds")
            self.assertFalse(any(line.startswith("codex") for line in self.lines()))
        finally:
            release.touch()
        self.wait_for(lambda: any(line.startswith("codex queue") for line in self.lines()))
        self.assertTrue(any(line.startswith("codex queue --thread t") for line in self.lines()), self.lines())
        # After waking Codex the detached wait still writes its log, ledger and send record: tearDown removes
        # the state directory only once it is gone (else "Directory not empty", or a state directory
        # recreated after it).
        self.wait_for(lambda: not any(pid_alive(pid) for pid in waits))
        self.assertFalse([pid for pid in waits if pid_alive(pid)], "the detached wait exits")

    def checkpoint(self, lane: str, text: str) -> None:
        """What `herdr-lane checkpoint` appends (LifecycleStatusTests in test_herdr_lane_status.py cover the command itself)."""
        path = self.state / f"herdr-lane/{lane}.checkpoints"
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("a") as handle:
            handle.write(json.dumps({"time": "2026-11-26T18:36:00+0100", "pane": "w1:p1", "text": text}) + "\n")

    def armed(self, lane: str) -> bool:
        path = self.state / f"herdr-lane/{lane}.log"
        return path.exists() and "armed" in path.read_text()

    def checkpoint_baseline(self, lane: str, pattern: str) -> bool:
        """The lane's send marker keeps a checkpoint baseline counted for this pattern (a wait saved it)."""
        try:
            marker = json.loads((self.state / f"herdr-lane/{lane}.sent").read_text())
        except (OSError, ValueError):
            return False
        return (marker.get("checkpoints") or {}).get("pattern") == pattern

    def background(self, *args: str, **env: str) -> subprocess.Popen[str]:
        return subprocess.Popen([sys.executable, str(TOOL), *args], env={**self.env, **env},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

    def test_a_checkpoint_ends_the_wait_without_settling_and_counts_once(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        self.checkpoint("lane-k", "from an earlier assignment")  # before the send: never counted
        wait = self.background("send", "lane-k", "go", "--foreground", "--timeout-min", "0.5",
                               "--until-file", str(result_file))
        self.wait_for(lambda: self.armed("lane-k"))
        self.checkpoint("lane-k", "night lanes may be\nreleased")
        out, err = wait.communicate(timeout=30)
        self.assertEqual(wait.returncode, 4, err)
        self.assertIn("Herdr lane lane-k: CHECKPOINT night lanes may be released (still working); "
                      f"re-arm: herdr-lane wait lane-k --until-file {result_file}.", out)
        self.assertNotIn("earlier assignment", out)
        self.assertIn("CHECKPOINT night lanes", self.log("lane-k"))
        # Re-armed, the same checkpoint does not end the wait again; the next one does.
        again = self.run_tool("wait", "lane-k", "--foreground", "--timeout-min", "0.02", "--until-file", str(result_file))
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertIn("the 0.02-minute wait timed out", again.stdout)
        self.checkpoint("lane-k", "second decision")
        self.checkpoint("lane-k", "third decision")
        both = self.run_tool("wait", "lane-k", "--foreground", "--timeout-min", "0.5", "--until-file", str(result_file))
        self.assertEqual(both.returncode, 4, both.stderr)
        self.assertIn("CHECKPOINT second decision | third decision (still working)", both.stdout)
        # A final RESULT: line still wins over a checkpoint, and the outcome lists the ones it overtook.
        self.checkpoint("lane-k", "fourth")
        result_file.write_text("RESULT: done\n")
        done = self.run_tool("wait", "lane-k", "--foreground", "--timeout-min", "0.5", "--until-file", str(result_file))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("ends with 'RESULT: done'", done.stdout)
        self.assertIn("Checkpoints since the send: fourth.", done.stdout)
        record = json.loads((self.state / "herdr-lane/lane-k.sent").read_text())
        self.assertEqual(record["checkpoints"]["log"], 5)
        # Each outcome told once, by the wait that told it; the record keeps the result told for this send.
        rows = self.events("lane-k")
        told = [row for row in rows if row["ev"] in ("checkpoint", "result")]
        self.assertEqual([(row["ev"], row["via"], row.get("texts")) for row in told],
                         [("checkpoint", "wait", ["night lanes may be released"]),
                          ("checkpoint", "wait", ["second decision", "third decision"]),
                          ("result", "wait", ["fourth"])])
        self.assertTrue(all(isinstance(row["pid"], int) and row["send"] == 1 for row in told))
        self.assertIn(("ended", "timeout"), [(row["ev"], row.get("reason")) for row in rows])
        self.assertEqual(len([row for row in rows if row["ev"] == "armed"]), 4)
        self.assertEqual((record["delivered"]["line"], record["delivered"]["sha256"], record["delivered"]["event"]),
                         ("RESULT: done", told[-1]["sha256"], told[-1]["seq"]))
        self.assertEqual(record["delivered"]["sha256"], hashlib.sha256(b"RESULT: done\n").hexdigest())
        self.assertEqual(record["last"]["kind"], "result")

    def test_a_checkpoint_file_line_appended_after_the_send_ends_the_wait(self) -> None:
        progress = Path(self.tmp.name) / "progress.md"
        progress.write_text("CHECKPOINT old news\n")
        result_file = Path(self.tmp.name) / "result.md"
        wait = self.background("send", "lane-p", "go", "--foreground", "--timeout-min", "0.5",
                               "--until-file", str(result_file), "--checkpoint-file", str(progress))
        self.wait_for(lambda: self.armed("lane-p"))
        with progress.open("a") as handle:
            handle.write("step 3 done\n- CHECKPOINT: night lanes may be released\nCHECKPOINT rc tagged\n")
        out, err = wait.communicate(timeout=30)
        self.assertEqual(wait.returncode, 4, err)
        self.assertIn("CHECKPOINT rc tagged (still working); re-arm: herdr-lane wait lane-p --until-file "
                      f"{result_file} --checkpoint-file {progress}.", out)
        self.assertNotIn("old news", out)
        self.assertNotIn("night lanes", out)  # not at the start of the line: the default pattern skips it
        # Another pattern than the send's counts from when the wait arms; it is repeated in the re-arm command.
        (self.state / "herdr-lane/lane-p.log").write_text("")
        custom = self.background("wait", "lane-p", "--foreground", "--timeout-min", "0.5", "--until-file",
                                 str(result_file), "--checkpoint-file", str(progress),
                                 "--checkpoint-pattern", "DECIDE|CHECKPOINT:")
        # A wait (not a send) counts its baseline after it logs "armed": append only once the send marker keeps it,
        # or under load the line lands before the count and never ends the wait.
        self.wait_for(lambda: self.armed("lane-p") and self.checkpoint_baseline("lane-p", "DECIDE|CHECKPOINT:"))
        with progress.open("a") as handle:
            handle.write("- DECIDE: which db\n")
        out, err = custom.communicate(timeout=30)
        self.assertEqual(custom.returncode, 4, err)
        self.assertIn("CHECKPOINT - DECIDE: which db", out)
        self.assertIn(f"--checkpoint-file {progress} --checkpoint-pattern 'DECIDE|CHECKPOINT:'.", out)
        self.assertNotIn("night lanes", out)  # it matches, but it was there when the wait armed

    def test_no_checkpoints_restores_the_settle_only_wait(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        wait = self.background("send", "lane-n", "go", "--foreground", "--timeout-min", "0.03",
                               "--until-file", str(result_file), "--no-checkpoints")
        self.wait_for(lambda: self.armed("lane-n"))
        self.checkpoint("lane-n", "ignored")
        out, _ = wait.communicate(timeout=30)
        self.assertEqual(wait.returncode, 0)
        self.assertIn(f"re-arm with herdr-lane wait lane-n --until-file {result_file} --no-checkpoints", out)
        self.assertNotIn("CHECKPOINT", out)
        for args, message in ((("--no-checkpoints", "--checkpoint-file", str(result_file)), "excludes"),
                              (("--checkpoint-pattern", "x"), "needs --checkpoint-file"),
                              (("--checkpoint-file", "relative.md"), "must be an absolute path"),
                              (("--checkpoint-file", str(result_file), "--checkpoint-pattern", "("), "--checkpoint-pattern")):
            with self.subTest(args=args):
                refused = self.run_tool("wait", "lane-n", "--foreground", *args)
                self.assertEqual(refused.returncode, 2)
                self.assertIn(message, refused.stderr)

    def test_a_checkpoint_wakes_codex_with_the_outcome(self) -> None:
        result_file = Path(self.tmp.name) / "result.md"
        self.run_tool("send", "lane-x", "go", "--thread", "t", "--no-detach", "--timeout-min", "0.02",
                      "--until-file", str(result_file))  # the send marker and baseline
        self.checkpoint("lane-x", "pick a db")
        result = self.run_tool("wait", "lane-x", "--thread", "t", "--no-detach", "--timeout-min", "0.5",
                               "--until-file", str(result_file))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.lines()[-1].startswith("codex queue --thread t --message Herdr lane lane-x: CHECKPOINT "
                                                    "pick a db (still working)"), self.lines()[-1])
        self.checkpoint("lane-x", "and a port")
        self.run_tool("wait", "lane-x", "--thread", "t", "--no-detach", "--timeout-min", "0.5",
                      "--until-file", str(result_file), FAKE_CODEX_EXIT="1")
        self.assertTrue(self.lines()[-1].startswith("herdr notification show Lane lane-x: checkpoint --body Herdr lane "
                                                    "lane-x: CHECKPOINT and a port"), self.lines()[-1])

    def in_async_list(self, shell: str, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        """Run herdr-lane as `... &` inside a compound command of a non-interactive shell."""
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
                    self.assertTrue(any("notification show herdr-lane" in line for line in self.lines()))
                    self.calls.unlink(missing_ok=True)
                # Claude Code's implied foreground is refused the same way.
                implied = self.in_async_list(shell, "send", "lane-b", "go", CLAUDE_CODE_SESSION_ID="s1")
                self.assertEqual(implied.returncode, 1)
                self.assertEqual([line for line in self.lines() if "notification show" not in line], [])
        # The escape hatch, and a detached Codex wait, which wakes its thread itself.
        for name in ("LANE_ASYNC_OK", "HERDR_LANE_ASYNC_OK"):  # the neutral name or its alias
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


# herdr-heavy status --json with a load and cores the test sets (FAKE_LOAD, FAKE_CORES).
FAKE_HEAVY = """import json, os
print(json.dumps({"max": 3, "slots": [], "load": [float(os.environ.get("FAKE_LOAD", "0.5"))] * 3,
                  "cores": int(os.environ.get("FAKE_CORES", "8")), "lane_budget": int(os.environ.get("FAKE_BUDGET", "5"))}))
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
        self.env = {**os.environ, "PATH": path_without_ff(bin_dir), "FAKE_LOG": str(self.calls),
                    "FAKE_STATE": str(self.state), "XDG_STATE_HOME": str(base / "xdg"), "HOME": str(base / "home"),
                    "CLAUDE_CODE_SESSION_ID": "own-session", "HERDR_PANE_ID": "w9:p9",
                    "HERDR_HEAVY_DIR": str(base / "heavy"), "HERDR_SOCKET_PATH": str(base / "no-herdr.sock")}
        for key in ("CODEX_THREAD_ID", "HERDR_HEAVY_SLOT", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW"):
            self.env.pop(key, None)
        # mux_heavy reads LANE_HEAVY_* before HERDR_HEAVY_*: the caller's heavy settings must not leak in.
        for key in [key for key in self.env if key.startswith("LANE_HEAVY_")]:
            del self.env[key]
        for key in ("HERDR_HEAVY_LANE_BUDGET", "HERDR_HEAVY_MAX"):
            self.env.pop(key, None)
        self.env.pop("CLAUDE_CONFIG_DIR", None)
        self.env.pop("CODEX_HOME", None)  # Codex's config: ~/.codex/config.toml in the test's HOME
        (base / "heavy-status.py").write_text(FAKE_HEAVY)
        self.env["HERDR_HEAVY_BIN"] = str(base / "heavy-status.py")
        self.base, self.bin_dir = base, bin_dir
        self.cwd = base / "worktree"
        self.cwd.mkdir()

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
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

[roles.harness-verify]
kind = "pi"
model = "openrouter/deepseek/deepseek-v4.1-flash"
effort = "high"
"""

    def result_file(self, text: str) -> Path:
        path = self.cwd / "result.md"
        path.write_text(text)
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
        return json.loads((self.base / f"xdg/herdr-lane/{lane}.lane").read_text())


def wait_for(path: Path, seconds: float = 15) -> bool:
    """Poll for a file a background process writes last."""
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if path.exists():
            return True
        time.sleep(0.05)
    return path.exists()


def no_auto_prune() -> Any:
    """No background auto-prune in the tests that do not ask for it (AutoPruneTests and one close test do), and the
    suite process for the fakes' guards. Each test_herdr_lane*.py module starts its own in setUpModule and stops it
    in tearDownModule, never at import: a worker shares os.environ across modules."""
    return unittest.mock.patch.dict(os.environ, {"HERDR_LANE_AUTO_PRUNE": "0", **owner_env()})


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
