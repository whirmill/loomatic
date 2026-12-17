#!/usr/bin/env python3
"""Typed checkpoints (`checkpoint --kind`) and a watch that every outcome wakes at once (#107; batching retired, #234 B5).

The kept cases of test_lane_watch_batching.py: --kind recording and validation, and the wakes that were never batched
(blocked, result, failed, gone, the job notice, question and alert checkpoints), now with the summary checkpoint among
them.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_CODEX, temporary_directory  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import ROOT, TOOL, assign, lane_module, no_auto_prune, path_without_ff, watch_marker  # noqa: E402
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


class HerdrWatchWakeTests(unittest.TestCase):
    """Herdr backend: typed checkpoints, and every outcome waking a watch at once."""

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
            **constants({"mux_lane.config.WATCH_POLL_S": 0.1, "mux_lane.config.CHECKPOINT_BACKSTOP_S": 0.1}),
            "LANE_IDLE_GRACE_S": "600",
            "LANE_AUTO_PRUNE": "0",
        }
        for key in (
            "CODEX_THREAD_ID",
            "CLAUDE_CODE_SESSION_ID",
            "LOOMATIC_LANE",
            "REX_BLOCK",
            "MUX_BACKEND",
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
        (self.dir / f"{lane}/.meta").mkdir(parents=True, exist_ok=True)
        (self.dir / f"{lane}/.meta/lane.json").write_text(json.dumps(record))
        # Sent 5 s ago, its submission seen working, no checkpoint before it (its assignment record, #234 B5).
        assign(self.dir, lane, sent=time.time() - 5.0, result_file=result_file, submitted="working",
               checkpoints={"lane": lane, "file": None, "pattern": "^CHECKPOINT", "log": 0, "lines": 0},
               **(sent_extra or {}))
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
        def watch_file() -> Path:  # re-read: the marker's name is its watch's caller
            return watch_marker(self.dir, lane)

        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if watch_file().exists():
                return
            if proc.poll() is not None:
                out, err = proc.communicate(timeout=5)
                self.fail(f"watch exited ({proc.returncode}) before arming {lane}: {out}{err}")
            time.sleep(0.03)
        self.assertTrue(watch_file().exists(), f"watch never armed {lane}")

    def test_checkpoint_kind_records_summary_question_alert_default_and_rejects_invalid(self) -> None:
        self.make_lane("lane-k", self.base / "k.md", state="working")
        cp_path = self.dir / "lane-k/.meta/checkpoints"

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

    def test_every_outcome_wakes_a_watch_at_once(self) -> None:
        """Moved from test_lane_watch_batching.py's urgent-wake test (#234 B5): blocked, result, failed, gone and the job
        notice still wake at once, and so does a summary checkpoint, which a watch held before batching retired."""
        # 1) blocked dialog
        self.make_lane("lane-blk", self.base / "blk.md", state="working")
        self.make_lane("lane-idle2", self.base / "i2.md", state="working")
        proc = self.start_watch("lane-blk", "lane-idle2", "--foreground", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-blk")
        t0 = time.monotonic()
        self.set_state("lane-blk", "blocked")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("blocked", out)
        self.assertLess(time.monotonic() - t0, 8.0, "blocked dialog must wake at once")

        # 2) a summary checkpoint (a watch held it before #234 B5): at once, exit 4
        r_res = self.base / "res.md"
        self.make_lane("lane-res", r_res, state="working")
        proc = self.start_watch("lane-res", "lane-idle2", "--foreground", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-res")
        t0 = time.monotonic()
        self.assertEqual(self.checkpoint_as("lane-res", "--kind", "summary", "before result").returncode, 0)
        out, err = proc.communicate(timeout=45)  # past the 30 s a watch once held a summary: the bound below fails
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertIn("CHECKPOINT before result", out)
        self.assertLess(time.monotonic() - t0, 8.0, "a summary checkpoint must wake at once")

        # ...then the result (the checkpoint, given already, is not listed again)
        proc = self.start_watch("lane-res", "lane-idle2", "--foreground", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-res")
        t0 = time.monotonic()
        r_res.write_text("all good\nRESULT: done\n")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("ends with 'RESULT: done'", out)
        self.assertNotIn("before result", out)
        self.assertLess(time.monotonic() - t0, 8.0, "result must wake at once")

        # 3) failed lane (harness error on idle lane)
        self.make_lane("lane-fail", self.base / "fail.md", state="working")
        self.set_screen("lane-fail", "working...\nAPI Error: 529 overloaded\n")
        proc = self.start_watch("lane-fail", "lane-idle2", "--foreground", "--timeout-min", "0.5")
        self.wait_watch_armed(proc, "lane-fail")
        t0 = time.monotonic()
        self.set_state("lane-fail", "idle")
        out, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0, out + err)
        self.assertIn("settled on a harness error", out)
        self.assertLess(time.monotonic() - t0, 8.0, "failed lane must wake at once")

        # 4) gone lane
        self.make_lane("lane-gone", self.base / "gone.md", state="working")
        proc = self.start_watch("lane-gone", "lane-idle2", "--foreground", "--timeout-min", "0.5")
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
            "watch", "lane-job", "lane-idle2", "--foreground", "--timeout-min", "0.5",
            env_extra={"FAKE_SHELL_PID": "100", "LANE_JOB_NOTICE_S": "0.1"},
        )
        self.assertEqual(res.returncode, 4, res.stdout + res.stderr)
        self.assertIn("JOB NOTICE", res.stdout)
        self.assertLess(time.monotonic() - t0, 8.0, "job notice must wake at once")


class RexWatchWakeTests(LaneRexTestCase):
    """Rex backend: typed checkpoints, and every outcome waking a watch at once."""

    def start_watch(self, *args: str, **env: str) -> subprocess.Popen[str]:
        proc = subprocess.Popen(
            [sys.executable, str(LANE), "watch", *args],
            env=self.env(**constants({"mux_lane.config.CHECKPOINT_BACKSTOP_S": 0.1, "mux_lane.config.WATCH_POLL_S": 0.1}),
                         **env),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        self.addCleanup(hygiene.end_group, proc)
        return proc

    def checkpoint_in(self, lane: str, block: str, *args: str) -> subprocess.CompletedProcess[str]:
        return self.lane(
            "checkpoint",
            *args,
            REX_BLOCK=block,
            LOOMATIC_LANE=lane,
            CLAUDE_CODE_SESSION_ID="lane-session",
        )

    def wait_watch_armed(self, proc: subprocess.Popen[str], lane: str, timeout: float = 10.0) -> None:
        def watch_file() -> Path:  # re-read: the marker's name is its watch's caller
            return watch_marker(self.lanes, lane)

        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if watch_file().exists():
                return
            if proc.poll() is not None:
                out, err = proc.communicate(timeout=5)
                self.fail(f"Rex watch exited ({proc.returncode}) before arming {lane}: {out}{err}")
            time.sleep(0.03)
        self.assertTrue(watch_file().exists(), f"Rex watch never armed {lane}")

    def test_rex_checkpoint_kind_records_and_validates(self) -> None:
        block = self.start("lane-r")["pane_id"]
        cp_path = self.lanes / "lane-r/.meta/checkpoints"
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

    def test_rex_every_outcome_wakes_a_watch_at_once(self) -> None:
        """Moved from test_lane_watch_batching.py's Rex urgent-wake test (#234 B5): a summary checkpoint wakes at once
        too (a watch held it before batching retired)."""
        # A bound of 1 min: a loaded machine would have to stall a wake for a full minute to miss it.
        AT_ONCE = 60.0
        block_a = self.start("lane-a")["pane_id"]
        block_b = self.start("lane-b")["pane_id"]
        res_a, res_b = self.tmp / "lane-a.md", self.tmp / "lane-b.md"
        for name, path in (("lane-a", res_a), ("lane-b", res_b)):
            # Held on a gate the test never opens: a timed `work:60` result landed mid-test on a loaded machine
            # and was told by an earlier watch, so the next watch was refused as "not acknowledged".
            held = f"hold:{self.tmp / f'{name}.working'}:{self.tmp / f'{name}.gate'}:{path}:RESULT: done"
            self.name_result(name, path)
            sent = self.lane("send", name, held, "--no-wait")
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        # 1) a summary checkpoint wakes at once (a watch held it before #234 B5), then a question checkpoint.
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--timeout-min", "5")
        self.wait_watch_armed(proc, "lane-a")
        t_s = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "summary", "rex summary").returncode, 0)
        out, err = proc.communicate(timeout=120)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertLess(time.monotonic() - t_s, AT_ONCE)
        self.assertIn("rex summary", out)
        self.assertIn("Summary (1 event):", out)
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--timeout-min", "5")
        self.wait_watch_armed(proc, "lane-a")
        t_q = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-b", block_b, "--kind", "question", "rex urgent question").returncode, 0)
        out, err = proc.communicate(timeout=120)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertLess(time.monotonic() - t_q, AT_ONCE)
        self.assertIn("rex urgent question", out)

        # 2) alert checkpoint wakes at once.
        proc = self.start_watch("lane-a", "lane-b", "--foreground", "--timeout-min", "5")
        self.wait_watch_armed(proc, "lane-a")
        t_a = time.monotonic()
        self.assertEqual(self.checkpoint_in("lane-a", block_a, "--kind", "alert", "rex urgent alert").returncode, 0)
        out, err = proc.communicate(timeout=120)
        self.assertEqual(proc.returncode, 4, out + err)
        self.assertLess(time.monotonic() - t_a, AT_ONCE)
        self.assertIn("rex urgent alert", out)

        # 3) blocked dialog wakes at once.
        self.start("lane-blk")
        self.name_result("lane-blk", self.tmp / "blk.md")
        self.assertEqual(
            self.lane("send", "lane-blk", "block:Allow rm -rf build?", "--no-wait").returncode,
            0,
        )
        t_b = time.monotonic()
        blocked = self.lane("watch", "lane-blk", "lane-b", "--foreground", "--timeout-min", "5")
        self.assertEqual(blocked.returncode, 0, blocked.stdout + blocked.stderr)
        self.assertIn("Allow rm -rf build?", blocked.stdout)
        self.assertLess(time.monotonic() - t_b, AT_ONCE)

        # 4) result wakes at once.
        self.start("lane-res")
        r_res = self.tmp / "res.md"
        self.name_result("lane-res", r_res)
        self.assertEqual(
            self.lane("send", "lane-res", f"work:0.2:{r_res}:RESULT: done", "--no-wait").returncode,
            0,
        )
        t_r = time.monotonic()
        done = self.lane("watch", "lane-res", "lane-b", "--foreground", "--timeout-min", "5")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("ends with 'RESULT: done'", done.stdout)
        self.assertLess(time.monotonic() - t_r, AT_ONCE)

        # 5) failed lane (Pi structured harness error) wakes at once.
        self.start("lane-fail", kind="pi", model="openai-codex/gpt-6.1-sol")
        self.name_result("lane-fail", self.tmp / "fail.md")
        self.assertEqual(
            self.lane("send", "lane-fail", "error:insufficient balance", "--no-wait").returncode,
            0,
        )
        t_f = time.monotonic()
        failed = self.lane("watch", "lane-fail", "lane-b", "--foreground", "--timeout-min", "5")
        self.assertEqual(failed.returncode, 0, failed.stdout + failed.stderr)
        self.assertIn("settled on a harness error", failed.stdout)
        self.assertIn("insufficient balance", failed.stdout)
        self.assertLess(time.monotonic() - t_f, AT_ONCE)

        # 6) gone lane (harness exited) wakes at once.
        self.start("lane-gone")
        self.name_result("lane-gone", self.tmp / "gone.md")
        self.assertEqual(
            self.lane("send", "lane-gone", "exit", "--no-wait").returncode,
            0,
        )
        t_g = time.monotonic()
        gone = self.lane("watch", "lane-gone", "lane-b", "--foreground", "--timeout-min", "5")
        self.assertEqual(gone.returncode, 0, gone.stdout + gone.stderr)
        self.assertIn("no agent in its pane", gone.stdout)
        self.assertLess(time.monotonic() - t_g, AT_ONCE)


class CheckpointKindDocsAndBriefTests(unittest.TestCase):
    """The brief's standing rules and the CLI help name the checkpoint kinds; the watch help names no batching."""

    def test_standing_rules_tell_lanes_when_to_use_question_and_alert(self) -> None:
        texts = lane_module("texts")
        rules = texts.STANDING_RULES
        self.assertIn("lane checkpoint", rules)
        self.assertIn("--kind", rules)
        self.assertIn("question", rules)
        self.assertIn("alert", rules)

    def test_watch_and_checkpoint_help_document_kinds_and_no_batching(self) -> None:
        env = {**os.environ, "HERDR_ENV": "1"}
        env.pop("REX_BLOCK", None)
        watch_help = subprocess.run(
            [sys.executable, str(TOOL), "watch", "--help"],
            env=env, capture_output=True, text=True, timeout=15, check=False,
        )
        self.assertEqual(watch_help.returncode, 0, watch_help.stderr)
        self.assertNotIn("--coalesce-s", watch_help.stdout)
        self.assertNotIn("LANE_WATCH_COALESCE_S", watch_help.stdout)
        self.assertRegex(watch_help.stdout, r"at\s+once")

        cp_help = subprocess.run(
            [sys.executable, str(TOOL), "checkpoint", "--help"],
            env=env, capture_output=True, text=True, timeout=15, check=False,
        )
        self.assertEqual(cp_help.returncode, 0, cp_help.stderr)
        self.assertIn("--kind", cp_help.stdout)
        for kind in ("summary", "question", "alert"):
            self.assertIn(kind, cp_help.stdout)

    def test_docs_orchestration_documents_checkpoint_kinds_and_no_batching(self) -> None:
        """Re-pinned from test_lane_watch_batching.py's docs test (#234 B5): the runbooks name the checkpoint kinds and
        that every one wakes at once; neither names the retired batch window or its setting."""
        orch = (ROOT / "docs/orchestration.md").read_text()
        coord = (ROOT / "docs/orchestration-coordination.md").read_text()
        for text in (orch, coord):
            for kind in ("summary", "question", "alert"):
                self.assertIn(f"`{kind}`", text)
            self.assertRegex(text, r"every kind wakes the (wait|coordinator) at once")
            self.assertNotIn("LANE_WATCH_COALESCE_S", text)
            self.assertNotIn("--coalesce-s N", text)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
