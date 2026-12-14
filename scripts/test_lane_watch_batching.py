#!/usr/bin/env python3
"""Tests for issue #107: `lane watch --coalesce-s`, `LANE_WATCH_COALESCE_S`, and typed checkpoints."""
from __future__ import annotations

import base64
import json
import os
import signal
import subprocess
import sys
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_CODEX, temporary_directory  # noqa: E402
from test_herdr_events import FakeServer  # noqa: E402
from test_lane_core import ROOT, TOOL, lane_module, no_auto_prune, path_without_ff  # noqa: E402
from test_lane_rex import LANE, LaneRexTestCase  # noqa: E402


FAKE_HERDR = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

args = [a for a in sys.argv[1:] if a != "--json"]
state_dir = Path(os.environ["FAKE_STATE_DIR"])


def lane_of(target: str) -> str:
    return target[len("w1:p-"):] if target.startswith("w1:p-") else target


if args[:2] == ["agent", "get"]:
    lane = lane_of(args[2])
    st_file = state_dir / f"state-{lane}"
    status = st_file.read_text().strip() if st_file.exists() else "idle"
    if status == "gone":
        print(json.dumps({"error": {"code": "agent_not_found", "message": "not found"}}), file=sys.stderr)
        sys.exit(1)
    print(json.dumps({"result": {"agent": {"name": lane, "pane_id": f"w1:p-{lane}", "agent_status": status}}}))
elif args[:2] == ["agent", "wait"]:
    lane = lane_of(args[2])
    st_file = state_dir / f"state-{lane}"
    status = st_file.read_text().strip() if st_file.exists() else "idle"
    if status == "gone":
        print(json.dumps({"error": {"code": "agent_not_found", "message": "not found"}}), file=sys.stderr)
        sys.exit(1)
    if "--until" in args and args[args.index("--until") + 1] in ("blocked", "working") and args.count("--until") == 1:
        print(json.dumps({"error": {"code": "timeout", "message": "timed out"}}), file=sys.stderr)
        sys.exit(1)
    print(json.dumps({"result": {"agent": {"name": lane, "pane_id": f"w1:p-{lane}", "agent_status": status}}}))
elif args[:2] == ["agent", "read"]:
    lane = lane_of(args[2])
    screen = state_dir / f"screen-{lane}"
    print(screen.read_text() if screen.exists() else "● ready")
elif args[:2] == ["pane", "list"]:
    panes = [{"pane_id": "w1:p7", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coordinator"}]
    for st_file in sorted(state_dir.glob("state-*")):
        lane = st_file.name[len("state-"):]
        panes.append({"pane_id": f"w1:p-{lane}", "tab_id": f"w1:t-{lane}", "workspace_id": "w1", "label": lane})
    print(json.dumps({"result": {"panes": panes}}))
elif args[:2] == ["pane", "process-info"]:
    shell_pid = os.environ.get("FAKE_SHELL_PID")
    if shell_pid:
        print(json.dumps({"result": {"process_info": {"shell_pid": int(shell_pid)}}}))
    else:
        print(json.dumps({"result": {}}))
else:
    print(json.dumps({"result": {}}))
'''


class HerdrWatchBatchingTests(unittest.TestCase):
    """Herdr backend: typed checkpoints, `--coalesce-s`, `LANE_WATCH_COALESCE_S`, urgent wakeups,
    event-bus and polling modes, and unaffected harness wake paths."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("wb-", dir="/tmp" if Path("/tmp").is_dir() else None)
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.bin_dir = self.base / "bin"
        self.bin_dir.mkdir()
        herdr_bin = self.bin_dir / "herdr"
        herdr_bin.write_text(FAKE_HERDR)
        herdr_bin.chmod(0o755)
        codex_bin = self.bin_dir / "codex"
        codex_bin.write_text(FAKE_CODEX)
        codex_bin.chmod(0o755)
        self.codex_log = self.base / "codex.log"
        self.state = self.base / "state"
        self.dir = self.state / "lane"
        self.dir.mkdir(parents=True)
        self.fake_states = self.base / "fake-states"
        self.fake_states.mkdir()
        self.env = {
            **os.environ,
            "PATH": path_without_ff(self.bin_dir),
            "XDG_STATE_HOME": str(self.state),
            "FAKE_STATE_DIR": str(self.fake_states),
            "FAKE_LOG": str(self.codex_log),
            "HERDR_ENV": "1",
            "HERDR_PANE_ID": "w1:p7",
            "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
            "LANE_WATCH_POLL_S": "0.1",
            "LANE_CHECKPOINT_BACKSTOP_S": "0.1",
            "LANE_IDLE_GRACE_S": "600",
            "LANE_AUTO_PRUNE": "0",
        }
        for key in (
            "CODEX_THREAD_ID",
            "CLAUDE_CODE_SESSION_ID",
            "LOOMATIC_LANE",
            "LOOMATIC_LANE_ALLOW",
            "REX_BLOCK",
            "MUX_BACKEND",
            "LANE_WATCH_COALESCE_S",
        ):
            self.env.pop(key, None)

    def set_state(self, lane: str, state: str) -> None:
        (self.fake_states / f"state-{lane}").write_text(state)

    def set_screen(self, lane: str, text: str) -> None:
        (self.fake_states / f"screen-{lane}").write_text(text)

    def make_lane(
        self,
        lane: str,
        result_file: Path | None = None,
        *,
        state: str = "working",
        sent_extra: dict | None = None,
    ) -> Path | None:
        self.set_state(lane, state)
        record = {"pane_id": f"w1:p-{lane}", "kind": "claude", "cwd": str(self.base), "coordinator": "w1:p7"}
        if result_file is not None:
            record["result_file"] = str(result_file)
        (self.dir / f"{lane}.lane").write_text(json.dumps(record))
        sent = {
            "v": 2,
            "time": time.time() - 5.0,
            "send": 1,
            "submitted": "working",
            "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            **({"file": str(result_file)} if result_file else {}),
            **(sent_extra or {}),
        }
        (self.dir / f"{lane}.sent").write_text(json.dumps(sent))
        return result_file

    def run_lane(self, *args: str, env_extra: dict[str, str] | None = None, timeout: float = 30.0) -> subprocess.CompletedProcess[str]:
        env = {**self.env, **(env_extra or {})}
        return subprocess.run(
            [sys.executable, str(TOOL), *args],
            env=env,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )

    def start_watch(self, *args: str, env_extra: dict[str, str] | None = None) -> subprocess.Popen[str]:
        env = {**self.env, **(env_extra or {})}
        proc = subprocess.Popen(
            [sys.executable, str(TOOL), "watch", *args],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        self.addCleanup(hygiene.end_group, proc)
        return proc

    def start_watch_default_backstop(self, *args: str, env_extra: dict[str, str] | None = None) -> subprocess.Popen[str]:
        """Start `lane watch` without pinning LANE_CHECKPOINT_BACKSTOP_S low (uses the 15 s default)."""
        env = {**self.env, **(env_extra or {})}
        env.pop("LANE_CHECKPOINT_BACKSTOP_S", None)
        proc = subprocess.Popen(
            [sys.executable, str(TOOL), "watch", *args],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        self.addCleanup(hygiene.end_group, proc)
        return proc

    def checkpoint_as(self, lane: str, *args: str) -> subprocess.CompletedProcess[str]:
        return self.run_lane(
            "checkpoint",
            *args,
            env_extra={"HERDR_PANE_ID": f"w1:p-{lane}", "LOOMATIC_LANE": lane},
        )

    def wait_until(self, predicate, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.03)
        return predicate()

    def wait_watch_armed(self, proc: subprocess.Popen[str], lane: str, timeout: float = 10.0) -> None:
        watch_file = self.dir / f"{lane}.watch"
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if watch_file.exists():
                return
            if proc.poll() is not None:
                out, err = proc.communicate(timeout=5)
                self.fail(f"watch exited ({proc.returncode}) before arming {lane}: {out}{err}")
            time.sleep(0.03)
        self.assertTrue(watch_file.exists(), f"watch never armed {lane}")

    def wait_subscribers_or_exit(self, server: FakeServer, proc: subprocess.Popen[str], count: int, timeout: float = 10.0) -> None:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if len(server.clients) >= count:
                return
            if proc.poll() is not None:
                out, err = proc.communicate(timeout=5)
                self.fail(f"event-bus watch exited ({proc.returncode}) before subscribing: {out}{err}")
            time.sleep(0.03)
        self.assertGreaterEqual(len(server.clients), count, f"{len(server.clients)} subscribers, expected {count}")

    def test_checkpoint_kind_records_summary_question_alert_default_and_rejects_invalid(self) -> None:
        self.make_lane("lane-k", self.base / "k.md", state="working")
        cp_path = self.dir / "lane-k.checkpoints"

        for kind, text in (("summary", "step 1 done"), ("question", "which port?"), ("alert", "migration failed")):
            res = self.checkpoint_as("lane-k", "--kind", kind, text)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            entry = json.loads(cp_path.read_text().splitlines()[-1])
            self.assertEqual((entry.get("kind"), entry.get("text")), (kind, text), entry)

        # Default kind stays summary (backward-compatible with existing lanes and briefs).
        default_res = self.checkpoint_as("lane-k", "implicit summary")
        self.assertEqual(default_res.returncode, 0, default_res.stdout + default_res.stderr)
        default_entry = json.loads(cp_path.read_text().splitlines()[-1])
        self.assertEqual(default_entry.get("text"), "implicit summary")
        self.assertEqual(default_entry.get("kind", "summary"), "summary")

        # --file pairs with --kind.
        note_file = self.base / "question.md"
        note_file.write_text("pick postgres or sqlite?\n")
        file_res = self.checkpoint_as("lane-k", "--kind", "question", "--file", str(note_file))
        self.assertEqual(file_res.returncode, 0, file_res.stdout + file_res.stderr)
        file_entry = json.loads(cp_path.read_text().splitlines()[-1])
        self.assertEqual((file_entry.get("kind"), file_entry.get("text")), ("question", "pick postgres or sqlite?"))

        # Unknown --kind is rejected without appending.
        before_lines = cp_path.read_text().splitlines()
        bad = self.checkpoint_as("lane-k", "--kind", "urgent", "nope")
        self.assertEqual(bad.returncode, 2, bad.stdout + bad.stderr)
        self.assertEqual(cp_path.read_text().splitlines(), before_lines)

    def test_watch_coalesce_s_validation_and_zero_immediate_wake(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")
        for bad in ("-1", "nan", "inf"):
            res = self.run_lane("watch", "lane-a", "--foreground", "--coalesce-s", bad, "--timeout-min", "0.1")
            self.assertEqual(res.returncode, 2, f"--coalesce-s {bad}: {res.stdout}{res.stderr}")
            self.assertNotIn("unrecognized arguments", res.stderr, f"--coalesce-s {bad}: {res.stderr}")

        # --coalesce-s 0 is accepted and wakes immediately on a summary checkpoint without waiting 1 s.
        cp = self.checkpoint_as("lane-a", "--kind", "summary", "instant note")
        self.assertEqual(cp.returncode, 0, cp.stderr)
        started = time.monotonic()
        res = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.2")
        elapsed = time.monotonic() - started
        self.assertEqual(res.returncode, 4, res.stdout + res.stderr)
        self.assertIn("instant note", res.stdout)
        self.assertLess(elapsed, 4.0)

    def test_watch_batches_summary_and_legacy_checkpoints_up_to_coalesce_s(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", "3.0", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-a")

        t0 = time.monotonic()
        cp_a = self.checkpoint_as("lane-a", "--kind", "summary", "summary from a")
        self.assertEqual(cp_a.returncode, 0, cp_a.stderr)

        # Past the old fixed 1.0 s COALESCE_S: watch must still be holding the summary checkpoint.
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "watch woke early instead of holding summary checkpoint for --coalesce-s")

        # Append a legacy checkpoint entry with no `kind` key: must default to summary and batch too.
        legacy = {"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "pane": "w1:p-lane-b", "text": "legacy from b"}
        with (self.dir / "lane-b.checkpoints").open("a") as handle:
            handle.write(json.dumps(legacy) + "\n")

        out, err = proc.communicate(timeout=20)
        elapsed = time.monotonic() - t0
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertGreaterEqual(elapsed, 2.3, f"woke too early ({elapsed:.2f}s) for --coalesce-s 3.0")
        self.assertIn("summary from a", out)
        self.assertIn("legacy from b", out)
        self.assertIn("Summary (2 events):", out)

        # Both checkpoint baselines advanced: a short re-arm does not repeat either checkpoint.
        again = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.01")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        self.assertIn("no event from", again.stdout)

    def test_watch_env_var_batches_and_cli_flag_overrides_it(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")

        # 1) LANE_WATCH_COALESCE_S without --coalesce-s holds and batches default (summary) checkpoints.
        proc = self.start_watch(
            "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5",
            env_extra={"LANE_WATCH_COALESCE_S": "3.0"},
        )
        self.wait_watch_armed(proc, "lane-a")
        t0 = time.monotonic()
        self.assertEqual(self.checkpoint_as("lane-a", "env summary a").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "LANE_WATCH_COALESCE_S=3.0 must hold summary checkpoint past 1 s")
        self.assertEqual(self.checkpoint_as("lane-b", "env summary b").returncode, 0)
        out, err = proc.communicate(timeout=20)
        elapsed = time.monotonic() - t0
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertGreaterEqual(elapsed, 2.3, f"woke too early ({elapsed:.2f}s) for LANE_WATCH_COALESCE_S=3.0")
        self.assertIn("env summary a", out)
        self.assertIn("env summary b", out)
        self.assertIn("Summary (2 events):", out)

        # 2) Explicit --coalesce-s 0 overrides a long LANE_WATCH_COALESCE_S=25 (owner way through).
        self.assertEqual(self.checkpoint_as("lane-a", "override now").returncode, 0)
        t1 = time.monotonic()
        overridden = self.run_lane(
            "watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.5",
            env_extra={"LANE_WATCH_COALESCE_S": "25"},
        )
        self.assertEqual(overridden.returncode, 4, overridden.stdout + overridden.stderr)
        self.assertIn("override now", overridden.stdout)
        self.assertLess(time.monotonic() - t1, 6.0, "--coalesce-s 0 must override LANE_WATCH_COALESCE_S=25")

    def test_watch_coalesce_window_is_bounded_by_timeout_and_delivers_held_summary(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")
        self.assertEqual(self.checkpoint_as("lane-a", "held before timeout").returncode, 0)
        started = time.monotonic()
        res = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.03")
        elapsed = time.monotonic() - started
        self.assertEqual(res.returncode, 4, res.stdout + res.stderr)
        self.assertIn("held before timeout", res.stdout)
        self.assertLess(elapsed, 8.0, "watch must flush held summary checkpoint at timeout rather than waiting 25 s")

    def test_urgent_checkpoints_question_and_alert_wake_at_once(self) -> None:
        for kind in ("question", "alert"):
            lane_a, lane_b = f"lane-{kind}-a", f"lane-{kind}-b"
            self.make_lane(lane_a, self.base / f"{lane_a}.md", state="working")
            self.make_lane(lane_b, self.base / f"{lane_b}.md", state="working")
            proc = self.start_watch(lane_a, lane_b, "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
            self.wait_watch_armed(proc, lane_a)
            t0 = time.monotonic()
            cp = self.checkpoint_as(lane_a, "--kind", kind, f"urgent {kind} text")
            self.assertEqual(cp.returncode, 0, cp.stderr)
            out, err = proc.communicate(timeout=20)
            elapsed = time.monotonic() - t0
            self.assertEqual(proc.returncode, 4, out + err)
            self.assertIn(f"urgent {kind} text", out)
            self.assertLess(elapsed, 8.0, f"{kind} checkpoint must wake at once despite --coalesce-s 25")

    def test_urgent_checkpoint_interrupts_held_summary_cross_lane_and_same_lane(self) -> None:
        # Cross-lane: lane-a emits summary (held), then lane-b emits question -> wakes at once with both.
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-a")
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "held summary a").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "summary checkpoint must still be held")
        t_urgent = time.monotonic()
        self.assertEqual(self.checkpoint_as("lane-b", "--kind", "question", "urgent question b").returncode, 0)
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertLess(time.monotonic() - t_urgent, 8.0, "question must interrupt held summary at once")
        self.assertIn("held summary a", out)
        self.assertIn("urgent question b", out)
        self.assertIn("Summary (2 events):", out)

        # Same-lane: lane-a emits summary (held), then lane-a itself emits alert -> wakes at once with both.
        proc2 = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc2, "lane-a")
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "same-lane note").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc2.poll(), "summary checkpoint must still be held")
        t_alert = time.monotonic()
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "alert", "same-lane alert").returncode, 0)
        out2, err2 = proc2.communicate(timeout=20)
        self.assertEqual(proc2.returncode, 4, out2 + err2)
        self.assertLess(time.monotonic() - t_alert, 8.0, "same-lane alert must interrupt held summary at once")
        self.assertIn("same-lane note", out2)
        self.assertIn("same-lane alert", out2)

    def test_blocked_result_failed_gone_and_job_notice_wake_at_once_regardless_of_coalesce_s(self) -> None:
        # 1) blocked dialog
        self.make_lane("lane-blk", self.base / "blk.md", state="working")
        self.make_lane("lane-idle2", self.base / "i2.md", state="working")
        proc = self.start_watch("lane-blk", "lane-idle2", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-blk")
        t0 = time.monotonic()
        self.set_state("lane-blk", "blocked")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("blocked", out)
        self.assertLess(time.monotonic() - t0, 8.0, "blocked dialog must wake at once")

        # 2) result (interrupting a held summary checkpoint on the same lane)
        r_res = self.base / "res.md"
        self.make_lane("lane-res", r_res, state="working")
        proc = self.start_watch("lane-res", "lane-idle2", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-res")
        self.assertEqual(self.checkpoint_as("lane-res", "--kind", "summary", "before result").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "summary checkpoint must still be held before result arrives")
        t0 = time.monotonic()
        r_res.write_text("all good\nRESULT: done\n")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("ends with 'RESULT: done'", out)
        self.assertIn("before result", out)
        self.assertLess(time.monotonic() - t0, 8.0, "result must wake at once")

        # 3) failed lane (harness error on idle lane)
        self.make_lane("lane-fail", self.base / "fail.md", state="working")
        self.set_screen("lane-fail", "working...\nAPI Error: 529 overloaded\n")
        proc = self.start_watch("lane-fail", "lane-idle2", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-fail")
        t0 = time.monotonic()
        self.set_state("lane-fail", "idle")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("settled on a harness error", out)
        self.assertLess(time.monotonic() - t0, 8.0, "failed lane must wake at once")

        # 4) gone lane
        self.make_lane("lane-gone", self.base / "gone.md", state="working")
        proc = self.start_watch("lane-gone", "lane-idle2", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-gone")
        t0 = time.monotonic()
        self.set_state("lane-gone", "gone")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("no agent in its pane", out)
        self.assertLess(time.monotonic() - t0, 8.0, "gone lane must wake at once")

        # 5) job notice (idle-on-job past LANE_JOB_NOTICE_S)
        ps_bin = self.bin_dir / "ps"
        ps_bin.write_text(
            "#!/bin/sh\n"
            'if [ "$*" = "-A -o pid=,ppid=,etime=,comm=" ]; then\n'
            "  printf '%s\\n' '  100     1  1-02:00:00 -zsh' '  200   100  1-01:59:58 claude' "
            "'  400   200    03:00:00 /bin/zsh' '  402   400    03:00:00 node'\n"
            "  exit 0\n"
            "fi\n"
            'exec /bin/ps "$@"\n'
        )
        ps_bin.chmod(0o755)
        self.make_lane("lane-job", self.base / "job.md", state="idle")
        t0 = time.monotonic()
        res = self.run_lane(
            "watch", "lane-job", "lane-idle2", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5",
            env_extra={"FAKE_SHELL_PID": "100", "LANE_JOB_NOTICE_S": "0.1"},
        )
        self.assertEqual(res.returncode, 4, res.stdout + res.stderr)
        self.assertIn("JOB NOTICE", res.stdout)
        self.assertLess(time.monotonic() - t0, 8.0, "job notice must wake at once")

    def test_herdr_event_bus_batches_summary_and_wakes_immediately_on_urgent(self) -> None:
        sock = self.base / "herdr.sock"
        server = FakeServer(sock)
        self.addCleanup(server.close)
        bus_env = {"HERDR_SOCKET_PATH": str(sock)}
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")

        # Event-bus batching of two summary checkpoints.
        proc = self.start_watch(
            "lane-a", "lane-b", "--foreground", "--coalesce-s", "3.0", "--timeout-min", "0.5",
            env_extra=bus_env,
        )
        self.wait_subscribers_or_exit(server, proc, 1)
        t0 = time.monotonic()
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "bus summary a").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "event-bus watch must hold summary checkpoint past 1 s")
        self.assertEqual(self.checkpoint_as("lane-b", "--kind", "summary", "bus summary b").returncode, 0)
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertGreaterEqual(time.monotonic() - t0, 2.3)
        self.assertIn("bus summary a", out)
        self.assertIn("bus summary b", out)
        self.assertIn("Summary (2 events):", out)

        # Event-bus urgent wake interrupting a held summary checkpoint.
        proc2 = self.start_watch(
            "lane-a", "lane-b", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5",
            env_extra=bus_env,
        )
        self.wait_subscribers_or_exit(server, proc2, 2)
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "bus held summary").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc2.poll(), "event-bus watch must hold summary checkpoint")
        t_urgent = time.monotonic()
        self.set_state("lane-b", "blocked")
        server.emit("pane_agent_status_changed", pane_id="w1:p-lane-b", workspace_id="w1", agent_status="blocked")
        out2, err2 = proc2.communicate(timeout=20)
        self.assertEqual(proc2.returncode, 0, out2 + err2)
        self.assertLess(time.monotonic() - t_urgent, 8.0, "blocked event on bus must wake at once")
        self.assertIn("bus held summary", out2)
        self.assertIn("lane-b is blocked", out2)
        self.assertIn("Summary (2 events):", out2)

    def test_pi_lane_wait_claude_and_codex_wake_paths_unaffected(self) -> None:
        r_pi = self.base / "pi.md"
        self.make_lane("lane-pi", r_pi, state="working")
        self.make_lane("lane-other", self.base / "other.md", state="working")

        # 1) Pi's lane_wait runs `lane wait <lane> --foreground --until-file <path>`:
        #    LANE_WATCH_COALESCE_S=25 must NOT delay single-lane `lane wait`, even on a summary checkpoint.
        self.assertEqual(self.checkpoint_as("lane-pi", "--kind", "summary", "pi summary").returncode, 0)
        t0 = time.monotonic()
        waited = self.run_lane(
            "wait", "lane-pi", "--foreground", "--until-file", str(r_pi), "--timeout-min", "0.5",
            env_extra={"LANE_WATCH_COALESCE_S": "25"},
        )
        self.assertEqual(waited.returncode, 4, waited.stdout + waited.stderr)
        self.assertIn("CHECKPOINT", waited.stdout)
        self.assertIn("pi summary", waited.stdout)
        self.assertLess(time.monotonic() - t0, 8.0, "lane wait (Pi lane_wait path) must not wait for LANE_WATCH_COALESCE_S")

        # 2) Claude Code wake path: CLAUDE_CODE_SESSION_ID implies --foreground without passing it.
        self.assertEqual(self.checkpoint_as("lane-pi", "--kind", "alert", "claude alert").returncode, 0)
        t1 = time.monotonic()
        claude_watch = self.run_lane(
            "watch", "lane-pi", "lane-other", "--coalesce-s", "25", "--timeout-min", "0.5",
            env_extra={"CLAUDE_CODE_SESSION_ID": "claude-coord-1"},
        )
        self.assertEqual(claude_watch.returncode, 4, claude_watch.stdout + claude_watch.stderr)
        self.assertIn("claude alert", claude_watch.stdout)
        self.assertLess(time.monotonic() - t1, 8.0)

        # 3) Codex wake path: detached `lane watch --thread` wakes via `codex queue`.
        def cleanup_detached() -> None:
            watch_file = self.dir / "lane-pi.watch"
            if watch_file.exists():
                try:
                    pid = json.loads(watch_file.read_text()).get("pid")
                    if isinstance(pid, int):
                        os.kill(pid, signal.SIGTERM)
                except (OSError, ValueError):
                    pass

        self.addCleanup(cleanup_detached)
        armed = self.run_lane(
            "watch", "lane-pi", "lane-other", "--thread", "thread-42", "--coalesce-s", "25", "--timeout-min", "0.5",
        )
        self.assertEqual(armed.returncode, 0, armed.stdout + armed.stderr)
        self.assertIn("armed:", armed.stdout)
        self.assertTrue(self.wait_until(lambda: (self.dir / "lane-pi.watch").exists()), "detached watch never armed")
        t2 = time.monotonic()
        self.assertEqual(self.checkpoint_as("lane-pi", "--kind", "question", "codex question").returncode, 0)
        self.assertTrue(
            self.wait_until(lambda: self.codex_log.exists() and "codex question" in self.codex_log.read_text(), timeout=10.0),
            f"codex queue never received urgent checkpoint; log={self.codex_log.read_text() if self.codex_log.exists() else '(missing)'}",
        )
        self.assertLess(time.monotonic() - t2, 8.0)
        self.assertIn("codex queue --thread thread-42 --message", self.codex_log.read_text())

    def test_herdr_event_bus_default_backstop_summary_then_urgent_state_wakes_at_once(self) -> None:
        """Blocking 1 (Herdr event bus): with the default 15 s checkpoint backstop, a lane that emits a
        summary checkpoint and then turns blocked / gone / failed / settled / quiet / idle-on-job must wake
        `lane watch --coalesce-s N` at once and report both the held summary and the urgent state."""
        self.make_lane("lane-other", self.base / "other-sh.md", state="working")

        ps_bin = self.bin_dir / "ps"
        ps_bin.write_text(
            "#!/bin/sh\n"
            'if [ "$*" = "-A -o pid=,ppid=,etime=,comm=" ]; then\n'
            "  printf '%s\\n' '  100     1  1-02:00:00 -zsh' '  200   100  1-01:59:58 claude' "
            "'  400   200    03:00:00 /bin/zsh' '  402   400    03:00:00 node'\n"
            "  exit 0\n"
            "fi\n"
            'exec /bin/ps "$@"\n'
        )
        ps_bin.chmod(0o755)

        cases = (
            ("blocked", True, {}, 0, "lane-sh-blocked is blocked"),
            ("gone", True, {}, 0, "no agent in its pane"),
            ("failed", True, {}, 0, "settled on a harness error"),
            ("settled", False, {}, 0, "lane-sh-settled settled:"),
            ("quiet", True, {"LANE_IDLE_GRACE_S": "0"}, 0, "without a RESULT: line"),
            ("idle-on-job", True, {"FAKE_SHELL_PID": "100", "LANE_JOB_NOTICE_S": "0", "LANE_IDLE_GRACE_S": "600"}, 4, "JOB NOTICE"),
        )
        for outcome, has_file, extra_env, expected_rc, expected_text in cases:
            with self.subTest(outcome=outcome):
                lane = f"lane-sh-{outcome}"
                self.make_lane(lane, self.base / f"{lane}.md" if has_file else None, state="working")
                if outcome == "failed":
                    self.set_screen(lane, "working...\nAPI Error: 529 overloaded\n")
                else:
                    self.set_screen(lane, "● ready")
                sock = self.base / f"herdr-shadow-{outcome}.sock"
                server = FakeServer(sock)
                proc = None
                try:
                    proc = self.start_watch_default_backstop(
                        lane, "lane-other", "--foreground", "--coalesce-s", "8", "--timeout-min", "0.5",
                        env_extra={"HERDR_SOCKET_PATH": str(sock), **extra_env},
                    )
                    self.wait_subscribers_or_exit(server, proc, 1)
                    time.sleep(0.15)
                    summary_text = f"herdr sum before {outcome}"
                    self.assertEqual(self.checkpoint_as(lane, "--kind", "summary", summary_text).returncode, 0)
                    t0 = time.monotonic()
                    if outcome == "blocked":
                        self.set_state(lane, "blocked")
                        server.emit("pane_agent_status_changed", pane_id=f"w1:p-{lane}", workspace_id="w1", agent_status="blocked")
                    elif outcome == "gone":
                        self.set_state(lane, "gone")
                        server.emit("pane_exited", pane_id=f"w1:p-{lane}", workspace_id="w1")
                    else:
                        self.set_state(lane, "idle")
                        server.emit("pane_agent_status_changed", pane_id=f"w1:p-{lane}", workspace_id="w1", agent_status="idle")
                    out, err = proc.communicate(timeout=20)
                    elapsed = time.monotonic() - t0
                    self.assertEqual(proc.returncode, expected_rc, f"{outcome}: rc={proc.returncode} elapsed={elapsed:.2f}s\n{out}{err}")
                    self.assertIn(summary_text, out, f"{outcome}: missing held summary\n{out}{err}")
                    self.assertIn(expected_text, out, f"{outcome}: missing urgent state\n{out}{err}")
                    self.assertLess(elapsed, 6.0, f"{outcome}: delayed {elapsed:.2f}s despite urgent state")
                finally:
                    if proc is not None:
                        hygiene.end_group(proc)
                    server.close()

    def test_watch_env_coalesce_s_rejects_invalid_values(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        for bad in ("abc", "-1", "nan", "inf", "-inf"):
            with self.subTest(value=bad):
                res = self.run_lane(
                    "watch", "lane-a", "--foreground", "--timeout-min", "0.1",
                    env_extra={"LANE_WATCH_COALESCE_S": bad},
                )
                self.assertEqual(res.returncode, 2, f"LANE_WATCH_COALESCE_S={bad}: {res.stdout}{res.stderr}")
                self.assertIn("LANE_WATCH_COALESCE_S", res.stderr)

        # Whitespace-only LANE_WATCH_COALESCE_S is treated as unset (defaults cleanly).
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "alert", "blank env ok").returncode, 0)
        ok = self.run_lane(
            "watch", "lane-a", "--foreground", "--timeout-min", "0.2",
            env_extra={"LANE_WATCH_COALESCE_S": "   "},
        )
        self.assertEqual(ok.returncode, 4, ok.stdout + ok.stderr)
        self.assertIn("blank env ok", ok.stdout)

    def test_rearm_keeps_explicit_coalesce_s_and_omits_env_only(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")

        # 1) Explicit --coalesce-s 5 is preserved in Re-arm:.
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "alert", "rearm flag 5").returncode, 0)
        res5 = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "5", "--timeout-min", "0.5")
        self.assertEqual(res5.returncode, 4, res5.stdout + res5.stderr)
        self.assertIn("Re-arm: lane watch lane-a lane-b --timeout-min 0.5 --coalesce-s 5", res5.stdout)

        # 2) Explicit --coalesce-s 0 is preserved in Re-arm:.
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "rearm flag 0").returncode, 0)
        res0 = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.5")
        self.assertEqual(res0.returncode, 4, res0.stdout + res0.stderr)
        self.assertIn("Re-arm: lane watch lane-a lane-b --timeout-min 0.5 --coalesce-s 0", res0.stdout)

        # 3) Env-only LANE_WATCH_COALESCE_S omits --coalesce-s from Re-arm:.
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "alert", "rearm env only").returncode, 0)
        res_env = self.run_lane(
            "watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5",
            env_extra={"LANE_WATCH_COALESCE_S": "5"},
        )
        self.assertEqual(res_env.returncode, 4, res_env.stdout + res_env.stderr)
        rearm_lines = [line for line in res_env.stdout.splitlines() if line.startswith("Re-arm:")]
        self.assertEqual(len(rearm_lines), 1, res_env.stdout)
        self.assertIn("lane watch lane-a lane-b --timeout-min 0.5", rearm_lines[0])
        self.assertNotIn("--coalesce-s", rearm_lines[0])

    def test_stop_and_replace_during_hold_preserve_checkpoint_baseline_for_rearm(self) -> None:
        self.make_lane("lane-a", self.base / "a.md", state="working")
        self.make_lane("lane-b", self.base / "b.md", state="working")

        # 1) SIGTERM during an active hold leaves .sent["checkpoints"] unadvanced and delivers on re-arm.
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-a")
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "held before sigterm").returncode, 0)
        time.sleep(1.4)
        self.assertIsNone(proc.poll(), "watch must still be holding summary checkpoint before SIGTERM")
        proc.send_signal(signal.SIGTERM)
        out, err = proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("stopped by SIGTERM", out)
        sent_after_stop = json.loads((self.dir / "lane-a.sent").read_text())
        self.assertEqual(sent_after_stop["checkpoints"]["log"], 0, sent_after_stop)
        rearmed = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.2")
        self.assertEqual(rearmed.returncode, 4, rearmed.stdout + rearmed.stderr)
        self.assertIn("held before sigterm", rearmed.stdout)

        # 2) Replacing a watch during an active hold also preserves the held summary for the replacement.
        proc1 = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", "25", "--timeout-min", "0.5")
        self.wait_watch_armed(proc1, "lane-a")
        self.assertEqual(self.checkpoint_as("lane-a", "--kind", "summary", "held before replace").returncode, 0)
        time.sleep(1.4)
        self.assertIsNone(proc1.poll(), "watch must still be holding summary checkpoint before replacement")
        proc2 = self.run_lane("watch", "lane-a", "lane-b", "--foreground", "--coalesce-s", "0", "--timeout-min", "0.2")
        out1, err1 = proc1.communicate(timeout=10)
        self.assertEqual(proc1.returncode, 5, out1 + err1)
        self.assertIn("replaced by", out1)
        self.assertEqual(proc2.returncode, 4, proc2.stdout + proc2.stderr)
        self.assertIn("held before replace", proc2.stdout)


class RexWatchBatchingTests(LaneRexTestCase):
    """Rex backend: typed checkpoints, event-stream and polling batching, and immediate urgent wakes."""

    def start_watch(self, *args: str, **env: str) -> subprocess.Popen[str]:
        proc = subprocess.Popen(
            [sys.executable, str(LANE), "watch", *args],
            env=self.env(LANE_CHECKPOINT_BACKSTOP_S="0.1", LANE_WATCH_POLL_S="0.1", **env),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        self.addCleanup(hygiene.end_group, proc)
        return proc

    def start_watch_default_backstop(self, *args: str, **env: str) -> subprocess.Popen[str]:
        """Start Rex `lane watch` with the default 15 s checkpoint backstop (not pinned low)."""
        proc = subprocess.Popen(
            [sys.executable, str(LANE), "watch", *args],
            env=self.env(**env),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        self.addCleanup(hygiene.end_group, proc)
        return proc

    def emit_rex_report(
        self,
        block: str,
        state: str,
        *,
        app: str = "claude",
        msg: str | None = None,
        kind: str | None = None,
    ) -> None:
        pairs = [f"state={state}", f"app={app}"]
        if kind:
            pairs.append(f"kind={kind}")
        if msg:
            pairs.append("msg=" + base64.b64encode(msg.encode()).decode())
        with (self.tmp / f"{block}.out").open("a") as handle:
            handle.write("\x1b]7501;" + ":".join(pairs) + "\x1b\\")

    def wait_events_subscribed(
        self,
        proc: subprocess.Popen[str],
        lane: str,
        prior_events: int,
        num_lanes: int,
        timeout: float = 10.0,
    ) -> None:
        watch_file = self.lanes / f"{lane}.watch"
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if proc.poll() is not None:
                out, err = proc.communicate(timeout=5)
                self.fail(f"Rex watch exited ({proc.returncode}) before subscribing: {out}{err}")
            calls = self.calls()
            event_indices = [i for i, call in enumerate(calls) if call[:1] == ["events"]]
            if watch_file.exists() and len(event_indices) > prior_events:
                after = calls[event_indices[-1] + 1:]
                refreshes = sum(1 for call in after if call[:2] == ["block", "call"] and call[-1:] == ["program_status"])
                if refreshes >= num_lanes:
                    return
            time.sleep(0.03)
        self.fail(f"Rex watch never subscribed to events for {lane}")

    def checkpoint_in(self, lane: str, block: str, *args: str) -> subprocess.CompletedProcess[str]:
        return self.lane(
            "checkpoint",
            *args,
            REX_BLOCK=block,
            LOOMATIC_LANE=lane,
            CLAUDE_CODE_SESSION_ID="lane-session",
        )

    def wait_watch_armed(self, proc: subprocess.Popen[str], lane: str, timeout: float = 10.0) -> None:
        watch_file = self.lanes / f"{lane}.watch"
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if watch_file.exists():
                return
            if proc.poll() is not None:
                out, err = proc.communicate(timeout=5)
                self.fail(f"Rex watch exited ({proc.returncode}) before arming {lane}: {out}{err}")
            time.sleep(0.03)
        self.assertTrue(watch_file.exists(), f"Rex watch never armed {lane}")

    def test_rex_checkpoint_kind_records_and_validates(self) -> None:
        block = self.start("lane-r")["pane_id"]
        cp_path = self.lanes / "lane-r.checkpoints"
        for kind, text in (("summary", "rex step 1"), ("question", "rex choice?"), ("alert", "rex failure")):
            res = self.checkpoint_in("lane-r", block, "--kind", kind, text)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            entry = json.loads(cp_path.read_text().splitlines()[-1])
            self.assertEqual((entry.get("kind"), entry.get("text")), (kind, text), entry)

        default_res = self.checkpoint_in("lane-r", block, "rex default")
        self.assertEqual(default_res.returncode, 0, default_res.stdout + default_res.stderr)
        default_entry = json.loads(cp_path.read_text().splitlines()[-1])
        self.assertEqual(default_entry.get("text"), "rex default")
        self.assertEqual(default_entry.get("kind", "summary"), "summary")

        bad = self.checkpoint_in("lane-r", block, "--kind", "bogus", "nope")
        self.assertEqual(bad.returncode, 2, bad.stdout + bad.stderr)

    def test_rex_event_stream_and_polling_batch_summary_checkpoints(self) -> None:
        block_a = self.start("lane-a")["pane_id"]
        block_b = self.start("lane-b")["pane_id"]
        for name in ("lane-a", "lane-b"):
            sent = self.lane(
                "send", name, f"work:60:{self.tmp / f'{name}.md'}:RESULT: done",
                "--until-file", str(self.tmp / f"{name}.md"), "--no-wait",
            )
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        # 1) Rex event stream with --coalesce-s 3.0 batches default + explicit summary checkpoints.
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", "3.0", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-a")
        t0 = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "rex stream sum a").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "Rex event-stream watch must hold summary checkpoint past 1 s")
        self.assertEqual(self.checkpoint_in("lane-b", block_b, "--kind", "summary", "rex stream sum b").returncode, 0)
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertGreaterEqual(time.monotonic() - t0, 2.3)
        self.assertIn("rex stream sum a", out)
        self.assertIn("rex stream sum b", out)
        self.assertIn("Summary (2 events):", out)

        # 2) Rex polling fallback (FAKE_REX_NO_EVENTS=1) honors LANE_WATCH_COALESCE_S=3.0 too.
        proc2 = self.start_watch(
            "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5",
            FAKE_REX_NO_EVENTS="1",
            LANE_WATCH_COALESCE_S="3.0",
        )
        self.wait_watch_armed(proc2, "lane-a")
        t1 = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "summary", "rex poll sum a").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc2.poll(), "Rex polled watch must hold summary checkpoint past 1 s")
        self.assertEqual(self.checkpoint_in("lane-b", block_b, "rex poll sum b").returncode, 0)
        out2, err2 = proc2.communicate(timeout=20)
        self.assertEqual(proc2.returncode, 4, out2 + err2)
        self.assertGreaterEqual(time.monotonic() - t1, 2.3)
        self.assertIn("rex poll sum a", out2)
        self.assertIn("rex poll sum b", out2)
        self.assertIn("Summary (2 events):", out2)

    def test_rex_urgent_events_wake_at_once_regardless_of_coalesce_s(self) -> None:
        # A batch window of 5 min against a bound of 1 min: an urgent wake held for the window would miss the bound
        # by 4 min, and a loaded machine would have to stall a wake for a full minute to miss it as well (the window
        # was 25 s against 8 s, which 8 s of load could cross).
        WINDOW, AT_ONCE = "300", 60.0
        block_a = self.start("lane-a")["pane_id"]
        block_b = self.start("lane-b")["pane_id"]
        res_a, res_b = self.tmp / "lane-a.md", self.tmp / "lane-b.md"
        for name, path in (("lane-a", res_a), ("lane-b", res_b)):
            # Held on a gate the test never opens: a timed `work:60` result landed mid-test on a loaded machine
            # and was told by an earlier watch, so the next watch was refused as "not acknowledged".
            held = f"hold:{self.tmp / f'{name}.working'}:{self.tmp / f'{name}.gate'}:{path}:RESULT: done"
            sent = self.lane("send", name, held, "--until-file", str(path), "--no-wait")
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        # 1) question checkpoint interrupts a held summary checkpoint on the other lane.
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", WINDOW, "--timeout-min", "5")
        self.wait_watch_armed(proc, "lane-a")
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "summary", "rex held summary").returncode, 0)
        time.sleep(1.3)
        self.assertIsNone(proc.poll(), "Rex watch must hold summary checkpoint")
        t_q = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-b", block_b, "--kind", "question", "rex urgent question").returncode, 0)
        out, err = proc.communicate(timeout=120)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertLess(time.monotonic() - t_q, AT_ONCE)
        self.assertIn("rex held summary", out)
        self.assertIn("rex urgent question", out)
        self.assertIn("Summary (2 events):", out)

        # 2) alert checkpoint wakes at once.
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--coalesce-s", WINDOW, "--timeout-min", "5")
        self.wait_watch_armed(proc, "lane-a")
        t_a = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "alert", "rex urgent alert").returncode, 0)
        out, err = proc.communicate(timeout=120)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertLess(time.monotonic() - t_a, AT_ONCE)
        self.assertIn("rex urgent alert", out)

        # 3) blocked dialog wakes at once.
        self.start("lane-blk")
        self.assertEqual(
            self.lane("send", "lane-blk", "block:Allow rm -rf build?", "--until-file", str(self.tmp / "blk.md"), "--no-wait").returncode,
            0,
        )
        t_b = time.monotonic()
        blocked = self.lane("watch", "lane-blk", "lane-b", "--foreground", "--coalesce-s", WINDOW, "--timeout-min", "5")
        self.assertEqual(blocked.returncode, 0, blocked.stdout + blocked.stderr)
        self.assertIn("Allow rm -rf build?", blocked.stdout)
        self.assertLess(time.monotonic() - t_b, AT_ONCE)

        # 4) result wakes at once.
        self.start("lane-res")
        r_res = self.tmp / "res.md"
        self.assertEqual(
            self.lane("send", "lane-res", f"work:0.2:{r_res}:RESULT: done", "--until-file", str(r_res), "--no-wait").returncode,
            0,
        )
        t_r = time.monotonic()
        done = self.lane("watch", "lane-res", "lane-b", "--foreground", "--coalesce-s", WINDOW, "--timeout-min", "5")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("ends with 'RESULT: done'", done.stdout)
        self.assertLess(time.monotonic() - t_r, AT_ONCE)

        # 5) failed lane (Pi structured harness error) wakes at once.
        self.start("lane-fail", kind="pi")
        self.assertEqual(
            self.lane("send", "lane-fail", "error:insufficient balance", "--until-file", str(self.tmp / "fail.md"), "--no-wait").returncode,
            0,
        )
        t_f = time.monotonic()
        failed = self.lane("watch", "lane-fail", "lane-b", "--foreground", "--coalesce-s", WINDOW, "--timeout-min", "5")
        self.assertEqual(failed.returncode, 0, failed.stdout + failed.stderr)
        self.assertIn("settled on a harness error", failed.stdout)
        self.assertIn("insufficient balance", failed.stdout)
        self.assertLess(time.monotonic() - t_f, AT_ONCE)

        # 6) gone lane (harness exited) wakes at once.
        self.start("lane-gone")
        self.assertEqual(
            self.lane("send", "lane-gone", "exit", "--until-file", str(self.tmp / "gone.md"), "--no-wait").returncode,
            0,
        )
        t_g = time.monotonic()
        gone = self.lane("watch", "lane-gone", "lane-b", "--foreground", "--coalesce-s", WINDOW, "--timeout-min", "5")
        self.assertEqual(gone.returncode, 0, gone.stdout + gone.stderr)
        self.assertIn("no agent in its pane", gone.stdout)
        self.assertLess(time.monotonic() - t_g, AT_ONCE)

    def test_rex_event_stream_default_backstop_summary_then_urgent_state_wakes_at_once(self) -> None:
        """Blocking 1 (Rex event stream): with the default 15 s checkpoint backstop, a lane that emits a
        summary checkpoint and then turns blocked / gone / failed / settled / quiet / idle-on-job must wake
        `lane watch --coalesce-s N` at once and report both the held summary and the urgent state."""
        block_b = self.start("lane-rx-other")["pane_id"]
        self.emit_rex_report(block_b, "working")
        (self.lanes / "lane-rx-other.sent").write_text(json.dumps({
            "v": 2, "time": time.time() - 5.0, "send": 1, "submitted": "working",
            "file": str(self.tmp / "rx-other.md"),
            "checkpoints": {"lane": "lane-rx-other", "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        }))

        cases = (
            ("blocked", "claude", True, {}, 0, "lane-rx-blocked is blocked"),
            ("gone", "claude", True, {}, 0, "no agent in its pane"),
            ("failed", "pi", True, {}, 0, "settled on a harness error"),
            ("settled", "claude", False, {}, 0, "lane-rx-settled settled:"),
            ("quiet", "claude", True, {"LANE_IDLE_GRACE_S": "0"}, 0, "without a RESULT: line"),
            ("idle-on-job", "claude", True, {"LANE_JOB_NOTICE_S": "0", "LANE_IDLE_GRACE_S": "600"}, 4, "JOB NOTICE"),
        )
        for outcome, kind, has_file, extra_env, expected_rc, expected_text in cases:
            with self.subTest(outcome=outcome):
                lane = f"lane-rx-{outcome}"
                rec = self.start(lane, kind=kind)
                block = rec["pane_id"]
                ps_bin = self.bin / "ps"
                proc = None
                try:
                    if has_file:
                        res_path = self.tmp / f"{lane}.md"
                        rec["result_file"] = str(res_path)
                        (self.lanes / f"{lane}.lane").write_text(json.dumps(rec))
                    else:
                        res_path = None
                    self.emit_rex_report(block, "working", app=kind)
                    (self.lanes / f"{lane}.sent").write_text(json.dumps({
                        "v": 2, "time": time.time() - 5.0, "send": 1, "submitted": "working",
                        **({"file": str(res_path)} if res_path else {}),
                        "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
                    }))
                    if outcome == "idle-on-job":
                        runner_pid = self.rex_state()["blocks"][block]["pid"]
                        ps_bin.write_text(
                            "#!/bin/sh\n"
                            'if [ "$*" = "-A -o pid=,ppid=,etime=,comm=" ]; then\n'
                            f"  printf '%s\\n' '  {runner_pid}     1  1-02:00:00 python3' "
                            f"'  999001 {runner_pid}  1-01:59:58 claude' "
                            "'  999002 999001    03:00:00 /bin/zsh' "
                            "'  999003 999002    03:00:00 node'\n"
                            "  exit 0\n"
                            "fi\n"
                            'exec /bin/ps "$@"\n'
                        )
                        ps_bin.chmod(0o755)
                    prior_events = sum(1 for call in self.calls() if call[:1] == ["events"])
                    proc = self.start_watch_default_backstop(
                        lane, "lane-rx-other", "--foreground", "--coalesce-s", "8", "--timeout-min", "0.5",
                        **extra_env,
                    )
                    self.wait_events_subscribed(proc, lane, prior_events, num_lanes=2)
                    time.sleep(0.15)
                    summary_text = f"rex sum before {outcome}"
                    self.assertEqual(self.checkpoint_in(lane, block, "--kind", "summary", summary_text).returncode, 0)
                    t0 = time.monotonic()
                    if outcome == "blocked":
                        self.emit_rex_report(block, "blocked", app=kind, msg="Allow rm -rf build?", kind="permission")
                    elif outcome == "gone":
                        with (self.tmp / f"{block}.in").open("a") as handle:
                            handle.write("exit\n")
                    elif outcome == "failed":
                        self.emit_rex_report(block, "error", app="pi", msg="insufficient balance")
                    else:
                        self.emit_rex_report(block, "idle", app=kind)
                    out, err = proc.communicate(timeout=20)
                    elapsed = time.monotonic() - t0
                    self.assertEqual(proc.returncode, expected_rc, f"{outcome}: rc={proc.returncode} elapsed={elapsed:.2f}s\n{out}{err}")
                    self.assertIn(summary_text, out, f"{outcome}: missing held summary\n{out}{err}")
                    self.assertIn(expected_text, out, f"{outcome}: missing urgent state\n{out}{err}")
                    self.assertLess(elapsed, 6.0, f"{outcome}: delayed {elapsed:.2f}s despite urgent state")
                finally:
                    if proc is not None:
                        hygiene.end_group(proc)
                    if ps_bin.exists():
                        ps_bin.unlink()
                    self.lane("close", lane)


class RemoteWatchBatchingTests(unittest.TestCase):
    """Remote-lane batching, fatal remote errors during a hold, baseline scoping across sends,
    checkpoint `kinds`, deduplication via `self.baselines`, and older peers omitting `kinds`."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("rwb-", dir="/tmp" if Path("/tmp").is_dir() else None)
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.state = self.base / "state"
        self.dir = self.state / "lane"
        self.dir.mkdir(parents=True)
        self.local_states: dict[str, str] = {}
        self.m = lane_module(
            "cli",
            XDG_STATE_HOME=str(self.state),
            LANE_WATCH_POLL_S="0.05",
            LANE_WATCH_REMOTE_POLL_S="0.05",
            LANE_IDLE_GRACE_S="600",
            LANE_AUTO_PRUNE="0",
            HERDR_SOCKET_PATH=str(self.base / "no-herdr.sock"),
        )
        self.watching = sys.modules["mux_lane.watching"]
        self.engine = sys.modules["mux_lane.engine"]
        self.results = sys.modules["mux_lane.results"]
        self.ctx = sys.modules["mux_lane.ctx"]
        self.ledger = sys.modules["mux_lane.ledger"]
        self.errors = sys.modules["mux_lane.errors"]
        patches = [
            mock.patch.dict(os.environ, {
                "XDG_STATE_HOME": str(self.state),
                "HERDR_ENV": "1",
                "HERDR_PANE_ID": "w1:p7",
                "HERDR_SOCKET_PATH": str(self.base / "no-herdr.sock"),
                "LANE_AUTO_PRUNE": "0",
            }),
            mock.patch.object(self.ctx, "LAUNCHER_BACKEND", "herdr"),
            mock.patch.object(self.ctx, "TOOL", "lane"),
            mock.patch.object(self.ctx, "BACKEND", None),
            mock.patch.object(self.ctx, "MACHINE", None),
            mock.patch.object(self.ctx, "TOLD", None),
            mock.patch.object(self.ctx, "SEEN", []),
            mock.patch.object(self.ctx, "WATCH_COALESCE_S", None),
            mock.patch.object(self.ctx, "WATCH_REARM", ""),
            mock.patch.object(self.engine, "lane_look", side_effect=self._lane_look),
            mock.patch.object(self.engine, "lane_screen", return_value=["● ready"]),
        ]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        self.ledger.stage()

    def _lane_look(self, lane: str) -> tuple[str | None, str | None, str | None, str | None]:
        state = self.local_states.get(lane, "working")
        if state == "gone":
            return None, None, "agent_not_found", None
        return f"w1:p-{lane}", state, None, None

    def make_local_lane(self, lane: str, *, state: str = "working", sent_time: float = 100.0) -> None:
        self.local_states[lane] = state
        res_file = self.base / f"{lane}.md"
        (self.dir / f"{lane}.lane").write_text(json.dumps({
            "pane_id": f"w1:p-{lane}", "kind": "claude", "cwd": str(self.base),
            "coordinator": "w1:p7", "result_file": str(res_file),
        }))
        (self.dir / f"{lane}.sent").write_text(json.dumps({
            "v": 2, "time": sent_time, "send": 1, "submitted": "working",
            "file": str(res_file),
            "checkpoints": {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        }))

    def make_remote_lane(
        self,
        lane: str,
        *,
        machine: str = "box2",
        sent_time: float = 100.0,
        checkpoints: dict | None = None,
    ) -> None:
        res_file = self.base / f"{lane}.md"
        (self.dir / f"{lane}.lane").write_text(json.dumps({
            "pane_id": f"w1:p-{lane}", "kind": "claude", "cwd": str(self.base),
            "coordinator": "w1:p7", "machine": machine, "target": f"me@{machine}.lan",
            "result_file": str(res_file),
        }))
        (self.dir / f"{lane}.sent").write_text(json.dumps({
            "v": 2, "time": sent_time, "send": 1, "submitted": "working",
            "file": str(res_file),
            "checkpoints": checkpoints or {"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        }))

    def write_checkpoint(self, lane: str, text: str, kind: str | None = "summary") -> None:
        entry: dict = {"time": "2026-12-13T10:00:00+0000", "pane": f"w1:p-{lane}", "text": text}
        if kind is not None:
            entry["kind"] = kind
        with (self.dir / f"{lane}.checkpoints").open("a") as handle:
            handle.write(json.dumps(entry) + "\n")

    @staticmethod
    def remote_row(
        lane: str,
        *,
        state: str = "working",
        kind: str = "working",
        ends: bool = False,
        detail: str | None = None,
        checkpoints: dict | None = None,
    ) -> dict:
        return {
            "lane": lane,
            "state": state,
            "error": None,
            "complete": kind == "result",
            "result": detail if kind == "result" and ends else None,
            "checkpoints": checkpoints,
            "job": None,
            "job_age_s": None,
            "verdict": {"kind": kind, "ends": ends, "detail": detail},
            "quiet_s": None,
            "idle_s": None,
            "reported": [],
        }

    def test_remote_fatal_error_while_local_summary_held_ends_hold_and_reports_error(self) -> None:
        """Non-blocking 1: a remote machine's fatal LaneError arriving while a local summary checkpoint is
        taken/held must not be silently swallowed; it must end the hold at once and report the error."""
        # 1) Fatal remote error queued while follow_here() is returning/reconciling a local summary checkpoint.
        self.make_local_lane("lane-a", state="working")
        self.make_local_lane("lane-b", state="working")
        self.make_remote_lane("lane-r", machine="box2")
        self.write_checkpoint("lane-a", "local summary during fatal", kind="summary")

        def remote_fatal_during_reconcile(op: str, *args: str, **_: object) -> dict:
            if op == "lanes":
                # Fires inside reconcile()'s 1.0 s linger so ("box2", "fatal", ...) is in queue when found returns.
                time.sleep(0.2)
                raise self.errors.LaneError("box2 protocol mismatch")
            return {}

        watch = self.watching.Watch(["lane-a", "lane-b", "lane-r"], minutes=0.5, coalesce_s=8.0)
        t0 = time.monotonic()
        with mock.patch.object(self.watching, "remote", side_effect=remote_fatal_during_reconcile), \
                mock.patch.object(self.results, "remote", side_effect=remote_fatal_during_reconcile):
            message, _code = watch.run()
        elapsed = time.monotonic() - t0
        self.assertIn("box2 protocol mismatch", message, f"fatal error was swallowed:\n{message}")
        self.assertLess(elapsed, 4.5, f"fatal remote error delayed {elapsed:.2f}s instead of ending hold at once")

        # 2) Fatal remote error arriving mid-hold (after the local summary is already held).
        self.ledger.stage()
        self.write_checkpoint("lane-a", "local summary before mid-hold fatal", kind="summary")
        sent = json.loads((self.dir / "lane-a.sent").read_text())
        sent["checkpoints"]["log"] = 1
        (self.dir / "lane-a.sent").write_text(json.dumps(sent))

        def remote_fatal_mid_hold(op: str, *args: str, **_: object) -> dict:
            if op == "lanes":
                time.sleep(1.3)
                raise self.errors.LaneError("box2 mid-hold fatal")
            return {}

        watch2 = self.watching.Watch(["lane-a", "lane-b", "lane-r"], minutes=0.5, coalesce_s=8.0)
        t1 = time.monotonic()
        with mock.patch.object(self.watching, "remote", side_effect=remote_fatal_mid_hold), \
                mock.patch.object(self.results, "remote", side_effect=remote_fatal_mid_hold):
            message2, _code2 = watch2.run()
        elapsed2 = time.monotonic() - t1
        self.assertIn("box2 mid-hold fatal", message2, message2)
        self.assertLess(elapsed2, 4.5, f"mid-hold fatal error delayed {elapsed2:.2f}s")

    def test_remote_baselines_do_not_roll_back_across_newer_send(self) -> None:
        """Non-blocking 2: remote self.baselines must be scoped to the send marker so a newer send's
        checkpoint baseline is never rolled back, and pre-send checkpoints are not reported under send #2."""
        # 1) Direct remote_specs() verification after a held checkpoint followed by a newer send.
        self.make_remote_lane(
            "lane-r",
            sent_time=100.0,
            checkpoints={"lane": "lane-r", "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        )
        watch = self.watching.Watch(["lane-r"], minutes=0.5, coalesce_s=10.0)
        specs1 = watch.remote_specs(["lane-r"])
        row1 = self.remote_row(
            "lane-r",
            kind="checkpoint",
            ends=True,
            detail="working",
            checkpoints={"log": 1, "lines": 0, "texts": ["send1 cp1"], "kinds": ["summary"]},
        )
        watch.take_rows("box2", specs1, [row1])

        # Same send (time=100.0): held baseline advances log to 1 so poll #2 does not repeat send1 cp1.
        same_send_spec = watch.remote_specs(["lane-r"])[0]["checkpoints"]
        self.assertEqual((same_send_spec["log"], same_send_spec["lines"]), (1, 0), same_send_spec)

        # Newer send #2 (time=200.0) with log=2 and a new --checkpoint-file at lines=5: must NOT roll back to 1/0.
        cp_file = str(self.base / "notes.md")
        self.make_remote_lane(
            "lane-r",
            sent_time=200.0,
            checkpoints={"lane": "lane-r", "file": cp_file, "pattern": "^CHECKPOINT", "log": 2, "lines": 5},
        )
        next_send_spec = watch.remote_specs(["lane-r"])[0]["checkpoints"]
        self.assertEqual((next_send_spec["log"], next_send_spec["lines"]), (2, 5), next_send_spec)

        # Newer send #3 (time=300.0) with same file=None and higher log=3: must NOT roll back to 1.
        self.make_remote_lane(
            "lane-r",
            sent_time=300.0,
            checkpoints={"lane": "lane-r", "file": None, "pattern": "^CHECKPOINT", "log": 3, "lines": 0},
        )
        third_send_spec = watch.remote_specs(["lane-r"])[0]["checkpoints"]
        self.assertEqual((third_send_spec["log"], third_send_spec["lines"]), (3, 0), third_send_spec)

        # 2) End-to-end Watch.run(): pre-send-#2 checkpoint must not be reported under send #2 during a hold.
        self.ledger.stage()
        self.make_remote_lane(
            "lane-r2",
            sent_time=100.0,
            checkpoints={"lane": "lane-r2", "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
        )
        remote_log = ["send1 cp1"]
        seen_spec_logs: list[int] = []
        poll_count = 0

        def remote_peer(op: str, *args: str, **_: object) -> dict:
            nonlocal poll_count
            if op != "lanes":
                return {}
            poll_count += 1
            specs = json.loads(args[args.index("--data") + 1])
            spec_log = int(specs[0]["checkpoints"]["log"])
            seen_spec_logs.append(spec_log)
            if poll_count == 1:
                # Deliver send1 cp1; before poll #2, lane-r2 writes pre-send2 cp2 and receives send #2 (log=2).
                row = self.remote_row(
                    "lane-r2",
                    kind="checkpoint",
                    ends=True,
                    detail="working",
                    checkpoints={"log": 1, "lines": 0, "texts": remote_log[spec_log:], "kinds": ["summary"]},
                )
                remote_log.append("pre-send2 cp2")
                self.make_remote_lane(
                    "lane-r2",
                    sent_time=200.0,
                    checkpoints={"lane": "lane-r2", "file": None, "pattern": "^CHECKPOINT", "log": 2, "lines": 0},
                )
                return {"lanes": [row]}
            # Poll #2+: evaluate remote_log against the baseline the coordinator actually sent.
            fresh = remote_log[spec_log:]
            if fresh:
                return {"lanes": [self.remote_row(
                    "lane-r2",
                    kind="checkpoint",
                    ends=True,
                    detail="working",
                    checkpoints={"log": len(remote_log), "lines": 0, "texts": fresh, "kinds": ["summary"] * len(fresh)},
                )]}
            time.sleep(0.2)
            return {"lanes": [self.remote_row("lane-r2")]}

        watch_e2e = self.watching.Watch(["lane-r2"], minutes=0.5, coalesce_s=2.0)
        with mock.patch.object(self.watching, "remote", side_effect=remote_peer), \
                mock.patch.object(self.results, "remote", side_effect=remote_peer):
            message, code = watch_e2e.run()
        self.assertEqual(code, 4, message)
        self.assertGreaterEqual(len(seen_spec_logs), 2, seen_spec_logs)
        self.assertEqual(seen_spec_logs[1], 2, f"poll #2 rolled baseline back: {seen_spec_logs}")
        self.assertIn("send1 cp1", message)
        self.assertNotIn("pre-send2 cp2", message, f"pre-send-#2 checkpoint leaked into send #2:\n{message}")

    def test_remote_batching_kinds_dedup_urgent_and_older_peer_without_kinds(self) -> None:
        """Finding 3: poll_lanes emits checkpoints.kinds, remote summary checkpoints batch without
        duplication across polls, older remote peers omitting `kinds` batch as summaries, and urgent
        remote checkpoints (question/alert) and events (blocked) end a hold at once."""
        # 1) poll_lanes / lane_row emits `checkpoints.kinds` for typed, legacy, and --checkpoint-file lines.
        self.make_local_lane("lane-k", state="working")
        cp_file = self.base / "cp-file.md"
        cp_file.write_text("CHECKPOINT from file\n")
        self.write_checkpoint("lane-k", "typed summary", kind="summary")
        self.write_checkpoint("lane-k", "typed question", kind="question")
        self.write_checkpoint("lane-k", "legacy no kind", kind=None)
        spec = {
            **self.watching.watch_spec("lane-k"),
            "checkpoints": {"lane": "lane-k", "file": str(cp_file), "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
            "baseline": False,
        }
        rows = self.watching.poll_lanes([spec])
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["checkpoints"]["texts"], ["typed summary", "typed question", "legacy no kind", "from file"])
        self.assertEqual(rows[0]["checkpoints"]["kinds"], ["summary", "question", "summary", "summary"])

        # 2) Remote summary batching + self.baselines no-dup + older peer omitting `kinds`.
        self.ledger.stage()
        self.make_remote_lane("lane-r1")
        self.make_remote_lane("lane-r2")
        r1_logs: list[int] = []
        poll_n = 0

        def remote_batch(op: str, *args: str, **_: object) -> dict:
            nonlocal poll_n
            if op != "lanes":
                return {}
            poll_n += 1
            specs = json.loads(args[args.index("--data") + 1])
            by_lane = {s["lane"]: s for s in specs}
            r1_logs.append(int(by_lane["lane-r1"]["checkpoints"]["log"]))
            if poll_n == 1:
                return {"lanes": [
                    self.remote_row(
                        "lane-r1", kind="checkpoint", ends=True, detail="working",
                        checkpoints={"log": 1, "lines": 0, "texts": ["remote sum 1"], "kinds": ["summary"]},
                    ),
                    self.remote_row("lane-r2"),
                ]}
            if poll_n == 2:
                time.sleep(0.3)
                # Older remote peer: omits "kinds" from checkpoints -> must be treated as summary and batched.
                return {"lanes": [
                    self.remote_row("lane-r1"),
                    self.remote_row(
                        "lane-r2", kind="checkpoint", ends=True, detail="working",
                        checkpoints={"log": 1, "lines": 0, "texts": ["older peer sum 2"]},
                    ),
                ]}
            time.sleep(0.3)
            return {"lanes": [self.remote_row("lane-r1"), self.remote_row("lane-r2")]}

        watch_batch = self.watching.Watch(["lane-r1", "lane-r2"], minutes=0.5, coalesce_s=3.0)
        t0 = time.monotonic()
        with mock.patch.object(self.watching, "remote", side_effect=remote_batch), \
                mock.patch.object(self.results, "remote", side_effect=remote_batch):
            msg_batch, code_batch = watch_batch.run()
        elapsed_batch = time.monotonic() - t0
        self.assertEqual(code_batch, 4, msg_batch)
        self.assertGreaterEqual(elapsed_batch, 1.8, f"older-peer/remote summary woke too early ({elapsed_batch:.2f}s)")
        self.assertGreaterEqual(len(r1_logs), 2, r1_logs)
        self.assertEqual(r1_logs[1], 1, f"self.baselines failed to advance lane-r1 log across polls: {r1_logs}")
        self.assertIn("remote sum 1", msg_batch)
        self.assertIn("older peer sum 2", msg_batch)
        self.assertEqual(msg_batch.count("remote sum 1"), 1, msg_batch)
        self.assertIn("Summary (2 events):", msg_batch)

        # 3) Urgent remote checkpoints (question, alert) and urgent remote event (blocked) end a hold at once.
        urgent_cases = (
            ("question", 4, self.remote_row(
                "lane-r2", kind="checkpoint", ends=True, detail="working",
                checkpoints={"log": 1, "lines": 0, "texts": ["remote urgent question"], "kinds": ["question"]},
            ), "remote urgent question"),
            ("alert", 4, self.remote_row(
                "lane-r2", kind="checkpoint", ends=True, detail="working",
                checkpoints={"log": 1, "lines": 0, "texts": ["remote urgent alert"], "kinds": ["alert"]},
            ), "remote urgent alert"),
            ("blocked", 0, self.remote_row(
                "lane-r2", state="blocked", kind="blocked", ends=True, detail="Approve remote deploy?",
            ), "Approve remote deploy?"),
        )
        for name, expected_rc, urgent_row, expected_text in urgent_cases:
            with self.subTest(urgent=name):
                self.ledger.stage()
                self.make_remote_lane("lane-r1")
                self.make_remote_lane("lane-r2")
                calls = 0

                def remote_urgent(op: str, *args: str, _urgent_row=urgent_row, **_: object) -> dict:
                    nonlocal calls
                    if op != "lanes":
                        return {}
                    calls += 1
                    if calls == 1:
                        return {"lanes": [
                            self.remote_row(
                                "lane-r1", kind="checkpoint", ends=True, detail="working",
                                checkpoints={"log": 1, "lines": 0, "texts": [f"held remote sum {name}"], "kinds": ["summary"]},
                            ),
                            self.remote_row("lane-r2"),
                        ]}
                    if calls == 2:
                        time.sleep(0.2)
                        return {"lanes": [self.remote_row("lane-r1"), _urgent_row]}
                    time.sleep(0.2)
                    return {"lanes": [self.remote_row("lane-r1"), self.remote_row("lane-r2")]}

                watch_u = self.watching.Watch(["lane-r1", "lane-r2"], minutes=0.5, coalesce_s=20.0)
                tu = time.monotonic()
                with mock.patch.object(self.watching, "remote", side_effect=remote_urgent), \
                        mock.patch.object(self.results, "remote", side_effect=remote_urgent):
                    msg_u, code_u = watch_u.run()
                elapsed_u = time.monotonic() - tu
                self.assertEqual(code_u, expected_rc, msg_u)
                self.assertIn(f"held remote sum {name}", msg_u)
                self.assertIn(expected_text, msg_u)
                self.assertIn("Summary (2 events):", msg_u)
                self.assertLess(elapsed_u, 4.5, f"urgent remote {name} delayed {elapsed_u:.2f}s")


class WatchBatchingDocsAndBriefTests(unittest.TestCase):
    """Acceptance criterion 3: brief standing rules, CLI help, and orchestration docs."""

    def test_standing_rules_tell_lanes_when_to_use_question_and_alert(self) -> None:
        texts = lane_module("texts")
        rules = texts.STANDING_RULES
        self.assertIn("lane checkpoint", rules)
        self.assertIn("--kind", rules)
        self.assertIn("question", rules)
        self.assertIn("alert", rules)

    def test_watch_and_checkpoint_help_document_batching_and_kinds(self) -> None:
        env = {**os.environ, "HERDR_ENV": "1"}
        env.pop("REX_BLOCK", None)
        watch_help = subprocess.run(
            [sys.executable, str(TOOL), "watch", "--help"],
            env=env, capture_output=True, text=True, timeout=15, check=False,
        )
        self.assertEqual(watch_help.returncode, 0, watch_help.stderr)
        self.assertIn("--coalesce-s", watch_help.stdout)
        self.assertIn("LANE_WATCH_COALESCE_S", watch_help.stdout)
        self.assertRegex(watch_help.stdout.lower(), r"batch|coalesce")
        self.assertIn("summary", watch_help.stdout)

        cp_help = subprocess.run(
            [sys.executable, str(TOOL), "checkpoint", "--help"],
            env=env, capture_output=True, text=True, timeout=15, check=False,
        )
        self.assertEqual(cp_help.returncode, 0, cp_help.stderr)
        self.assertIn("--kind", cp_help.stdout)
        for kind in ("summary", "question", "alert"):
            self.assertIn(kind, cp_help.stdout)

    def test_docs_orchestration_documents_batching_and_checkpoint_kinds(self) -> None:
        orch = (ROOT / "docs/orchestration.md").read_text()
        coord = (ROOT / "docs/orchestration-coordination.md").read_text()
        self.assertIn("--coalesce-s", orch)
        self.assertIn("question", orch)
        self.assertIn("alert", orch)
        self.assertIn("LANE_WATCH_COALESCE_S", orch + "\n" + coord)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
