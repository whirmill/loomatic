#!/usr/bin/env python3
"""Black-box hermetic tests for whirmill/loomatic#106: fair FIFO lane-heavy slots, lane/project labels and LANE_HEAVY_THREADS."""
from __future__ import annotations

import base64
import json
import os
import re
import select
import shlex
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

from gate_python import system_path

ROOT = Path(__file__).resolve().parents[4]
TOOL = ROOT / "tools/mux/bin/lane-heavy"
DEFAULT_DIR = Path(f"/tmp/lane-heavy-{os.getuid()}")


class HeavyFifoTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.state_home = self.home / ".local/state"
        self.dir = self.base / "slots"
        self.home.mkdir()
        (self.home / ".config").mkdir()
        (self.state_home / "lane").mkdir(parents=True)
        self.assertNotEqual(self.dir, DEFAULT_DIR)
        # Clean environment: never inherit the caller's LANE_HEAVY_*, LOOMATIC_LANE*, HERDR_*, REX_*,
        # lane shims on PATH, GIT_CONFIG_KEY_* lane hooks, or thread-count env vars.
        self.env: dict[str, str] = {
            "HOME": str(self.home),
            "XDG_CONFIG_HOME": str(self.home / ".config"),
            "XDG_STATE_HOME": str(self.state_home),
            "PATH": system_path(),
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
            "LANE_HEAVY_DIR": str(self.dir),
            "LANE_HEAVY_POLL_S": "0.05",
            "LANE_HEAVY_MAX": "1",
            "GIT_CEILING_DIRECTORIES": str(self.base),
        }
        self.procs: list[subprocess.Popen] = []
        self.release_files: list[Path] = [self.base / "release"]

    def tearDown(self) -> None:
        for path in self.release_files:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.touch()
        for proc in self.procs:
            if proc.poll() is None:
                proc.kill()
            proc.communicate()
        self.tmp.cleanup()

    def run_tool(self, *args: str, cwd: Path | None = None, timeout: float = 30,
                 **env: str) -> subprocess.CompletedProcess[str]:
        merged = {**self.env, **env}
        for key, value in list(merged.items()):
            if value == "":
                merged.pop(key, None)
        return subprocess.run(
            [sys.executable, "-B", str(TOOL), *args],
            env=merged,
            cwd=cwd or self.base,
            capture_output=True,
            text=True,
            timeout=timeout,
        )

    def status(self, **env: str) -> dict:
        result = self.run_tool("status", "--json", **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)

    def busy(self, **env: str) -> int:
        return sum(1 for row in self.status(**env)["slots"] if row["busy"])

    def make_repo_and_worktree(self, repo_name: str, worktree_name: str) -> tuple[Path, Path]:
        """Create a real temporary Git repository and a worktree whose path does not contain repo_name."""
        repo = self.base / "repos" / repo_name
        worktree = self.base / "worktrees" / worktree_name
        repo.mkdir(parents=True)
        worktree.parent.mkdir(parents=True, exist_ok=True)
        git_env = {
            **self.env,
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
        }

        def git(cwd: Path, *args: str) -> None:
            subprocess.run(
                ["git", "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", *args],
                cwd=cwd,
                env=git_env,
                check=True,
                capture_output=True,
                text=True,
                timeout=30,
            )

        git(repo, "init", "-q", "-b", "main")
        git(repo, "commit", "-q", "--allow-empty", "-m", "init")
        git(repo, "worktree", "add", "-q", "-b", f"feat-{worktree_name}", str(worktree), "HEAD")
        self.assertNotIn(repo_name, str(worktree))
        return repo, worktree

    def hold(self, *command: str, release_file: Path | None = None, cwd: Path | None = None,
             **env: str) -> subprocess.Popen:
        """Start lane-heavy holding a slot until `release_file` exists (or for the given command)."""
        release = release_file or (self.base / "release")
        if release not in self.release_files:
            self.release_files.append(release)
        if not command:
            command = (
                sys.executable, "-I", "-B", "-c",
                "import os, time\n"
                "end = time.time() + 30\n"
                f"while not os.path.exists({str(release)!r}) and time.time() < end: time.sleep(0.02)\n",
            )
        merged = {**self.env, **env}
        for key, value in list(merged.items()):
            if value == "":
                merged.pop(key, None)
        before = self.busy(**{k: v for k, v in env.items() if k == "LANE_HEAVY_MAX"})
        proc = subprocess.Popen(
            [sys.executable, "-B", str(TOOL), "--", *command],
            env=merged,
            cwd=cwd or self.base,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        self.procs.append(proc)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if proc.poll() is not None:
                out, err = proc.communicate()
                self.fail(f"holder exited early ({proc.returncode}): stdout={out!r} stderr={err!r}")
            if self.busy(**{k: v for k, v in env.items() if k == "LANE_HEAVY_MAX"}) > before:
                return proc
            time.sleep(0.03)
        self.fail("the holder never took a slot")

    def start_waiter(
        self,
        label: str,
        order_log: Path,
        *,
        expected_waiting: int,
        release_file: Path | None = None,
        started_file: Path | None = None,
        hold_s: float = 0.05,
        extra_args: tuple[str, ...] = (),
        cwd: Path | None = None,
        record_meta: bool = False,
        still_waiting: tuple[subprocess.Popen, ...] = (),
        **env: str,
    ) -> subprocess.Popen:
        """Start a queued lane-heavy waiter and wait until its ticket file is present in the waiting queue."""
        if release_file is not None and release_file not in self.release_files:
            self.release_files.append(release_file)
        if record_meta:
            write_line = (
                f"payload = {{'label': {label!r}, 'nice': os.nice(0), "
                "'slot': os.environ.get('LANE_HEAVY_SLOT'), "
                "'threads': os.environ.get('LANE_HEAVY_THREADS')}\n"
                f"with open({str(order_log)!r}, 'a') as f: f.write(json.dumps(payload) + '\\n')\n"
            )
        else:
            write_line = f"with open({str(order_log)!r}, 'a') as f: f.write({(label + chr(10))!r})\n"
        touch_started = f"Path({str(started_file)!r}).touch()\n" if started_file else ""
        if release_file is not None:
            wait_step = (
                "end = time.time() + 30\n"
                f"while not os.path.exists({str(release_file)!r}) and time.time() < end: time.sleep(0.02)\n"
            )
        else:
            wait_step = f"time.sleep({hold_s!r})\n"
        script = (
            "import json, os, time\n"
            "from pathlib import Path\n"
            f"{touch_started}"
            f"{write_line}"
            f"{wait_step}"
        )
        merged = {**self.env, **env}
        for key, value in list(merged.items()):
            if value == "":
                merged.pop(key, None)
        proc = subprocess.Popen(
            [sys.executable, "-B", str(TOOL), *extra_args, "--", sys.executable, "-I", "-B", "-c", script],
            env=merged,
            cwd=cwd or self.base,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        self.procs.append(proc)
        waiting_dir = self.dir / "waiting"
        ticket = waiting_dir / f"{proc.pid}.json"
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            if proc.poll() is not None:
                out, err = proc.communicate()
                self.fail(f"waiter {label} exited early ({proc.returncode}): stdout={out!r} stderr={err!r}")
            if ticket.is_file() and len(list(waiting_dir.glob("*.json"))) >= expected_waiting:
                return proc
            for other in still_waiting:
                if other.poll() is not None:
                    out, err = other.communicate()
                    self.fail(
                        f"earlier waiter (pid {other.pid}) exited ({other.returncode}) before {label} queued: "
                        f"stdout={out!r} stderr={err!r}"
                    )
            time.sleep(0.01)
        self.fail(f"waiter {label} (pid {proc.pid}) never appeared in waiting queue: {self.status()['waiting']!r}")

    def test_waiters_are_served_in_fifo_order_despite_faster_polling(self) -> None:
        """Queued waiters are listed and served in arrival order (FIFO) even when later waiters poll faster,
        keeping nice, LANE_HEAVY_SLOT and LANE_HEAVY_THREADS semantics."""
        cores = getattr(os, "process_cpu_count", os.cpu_count)() or 1
        expected_nice = min(19, os.nice(0) + 10)
        order_log = self.base / "order.jsonl"
        _, wt_a = self.make_repo_and_worktree("alpha-repo", "wt-a")
        _, wt_b = self.make_repo_and_worktree("beta-repo", "wt-b")
        _, wt_c = self.make_repo_and_worktree("gamma-repo", "wt-c")

        holder = self.hold(HERDR_PANE_ID="w1:p1", LOOMATIC_LANE="holder-lane", cwd=wt_a)
        w1 = self.start_waiter(
            "W1", order_log, expected_waiting=1, cwd=wt_a, record_meta=True,
            LANE_HEAVY_POLL_S="1.5", HERDR_PANE_ID="w1:p2", LOOMATIC_LANE="lane-a",
        )
        w2 = self.start_waiter(
            "W2", order_log, expected_waiting=2, cwd=wt_b, record_meta=True,
            LANE_HEAVY_POLL_S="0.6", HERDR_PANE_ID="w1:p3", LOOMATIC_LANE="lane-b",
        )
        w3 = self.start_waiter(
            "W3", order_log, expected_waiting=3, cwd=wt_c, record_meta=True,
            LANE_HEAVY_POLL_S="0.02", HERDR_PANE_ID="w1:p4", LOOMATIC_LANE="lane-c",
        )

        # status reports waiters in FIFO arrival order (both JSON and text).
        report = self.status()
        self.assertEqual([row["pid"] for row in report["waiting"]], [w1.pid, w2.pid, w3.pid], report["waiting"])
        text = self.run_tool("status").stdout
        positions = []
        for proc in (w1, w2, w3):
            match = re.search(rf"\bpid {proc.pid}\b", text)
            self.assertIsNotNone(match, f"pid {proc.pid} missing from status:\n{text}")
            assert match is not None
            positions.append(match.start())
        self.assertEqual(positions, sorted(positions), text)

        (self.base / "release").touch()
        holder.wait(timeout=10)
        for name, proc in (("W1", w1), ("W2", w2), ("W3", w3)):
            out, err = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 0, f"{name} failed: stdout={out!r} stderr={err!r}")

        rows = [json.loads(line) for line in order_log.read_text().splitlines()]
        self.assertEqual([row["label"] for row in rows], ["W1", "W2", "W3"], rows)
        for row in rows:
            self.assertEqual(row["slot"], "1", row)
            self.assertEqual(row["nice"], expected_nice, row)
            self.assertEqual(row["threads"], str(max(1, cores // 1)), row)

    def test_new_arrival_cannot_barge_ahead_of_queued_waiter(self) -> None:
        """A newly arriving command (normal wait or --wait-min 0) cannot steal a just-freed slot ahead of
        a waiter already queued."""
        # Part A: a normal arrival queues behind W1 even when W1 has a slow poll interval.
        order_a = self.base / "order-a.log"
        release_a = self.base / "release-a"
        holder_a = self.hold(release_file=release_a)
        w1 = self.start_waiter("W1", order_a, expected_waiting=1, LANE_HEAVY_POLL_S="1.5")

        release_a.touch()
        holder_a.wait(timeout=10)
        late = self.run_tool(
            "--", sys.executable, "-I", "-B", "-c",
            f"open({str(order_a)!r}, 'a').write('late\\n')",
            LANE_HEAVY_POLL_S="0.02",
        )
        out1, err1 = w1.communicate(timeout=15)
        self.assertEqual(w1.returncode, 0, f"W1 failed: stdout={out1!r} stderr={err1!r}")
        self.assertEqual(late.returncode, 0, late.stderr)
        self.assertEqual(order_a.read_text().splitlines(), ["W1", "late"])

        # Part B: a --wait-min 0 probe right after the holder exits must fail (exit 75) instead of jumping ahead of W2.
        order_b = self.base / "order-b.log"
        release_b = self.base / "release-b"
        release_w2 = self.base / "release-w2"
        probe_ran = self.base / "probe-ran"
        holder_b = self.hold(release_file=release_b)
        w2 = self.start_waiter("W2", order_b, expected_waiting=1, release_file=release_w2, LANE_HEAVY_POLL_S="1.5")

        release_b.touch()
        holder_b.wait(timeout=10)
        probe = self.run_tool("--wait-min", "0", "--", "touch", str(probe_ran), LANE_HEAVY_POLL_S="0.02")
        self.assertEqual(probe.returncode, 75, f"expected EX_TEMPFAIL (75), got {probe.returncode}: {probe.stderr!r}")
        self.assertFalse(probe_ran.exists(), "--wait-min 0 barged ahead of queued waiter W2")

        release_w2.touch()
        out2, err2 = w2.communicate(timeout=15)
        self.assertEqual(w2.returncode, 0, f"W2 failed: stdout={out2!r} stderr={err2!r}")
        self.assertEqual(order_b.read_text().splitlines(), ["W2"])

    def test_multiple_slots_hand_freed_slot_to_head_of_fifo_queue(self) -> None:
        """With LANE_HEAVY_MAX=2, freeing one slot serves the first queued waiter while respecting slot count."""
        order_log = self.base / "order.log"
        release_1 = self.base / "release-1"
        release_2 = self.base / "release-2"
        release_w1 = self.base / "release-w1"
        w1_started = self.base / "w1-started"
        w2_started = self.base / "w2-started"

        h1 = self.hold(release_file=release_1, LANE_HEAVY_MAX="2")
        h2 = self.hold(release_file=release_2, LANE_HEAVY_MAX="2")
        self.assertEqual(self.busy(LANE_HEAVY_MAX="2"), 2)

        w1 = self.start_waiter(
            "W1", order_log, expected_waiting=1, release_file=release_w1, started_file=w1_started,
            LANE_HEAVY_MAX="2", LANE_HEAVY_POLL_S="1.5",
        )
        w2 = self.start_waiter(
            "W2", order_log, expected_waiting=2, started_file=w2_started,
            LANE_HEAVY_MAX="2", LANE_HEAVY_POLL_S="0.02",
        )

        # Free slot 1 only: W1 (head of queue) takes it while H2 still holds slot 2; W2 must wait.
        release_1.touch()
        h1.wait(timeout=10)
        deadline = time.monotonic() + 10
        while not w1_started.exists() and not w2_started.exists() and time.monotonic() < deadline:
            time.sleep(0.03)
        self.assertTrue(w1_started.exists(), "head waiter W1 did not get the freed slot")
        self.assertFalse(w2_started.exists(), "W2 jumped ahead of W1 or exceeded LANE_HEAVY_MAX=2")
        self.assertEqual(self.busy(LANE_HEAVY_MAX="2"), 2)

        release_w1.touch()
        release_2.touch()
        h2.wait(timeout=10)
        for name, proc in (("W1", w1), ("W2", w2)):
            out, err = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 0, f"{name} failed: stdout={out!r} stderr={err!r}")
        self.assertEqual(order_log.read_text().splitlines(), ["W1", "W2"])

    def test_sigkilled_head_waiter_leaves_queue_and_preserves_fifo_for_remaining_waiters(self) -> None:
        """A head waiter killed by SIGKILL (no cleanup) leaves the queue immediately; remaining waiters run in FIFO."""
        order_log = self.base / "order.log"
        holder = self.hold()
        w1 = self.start_waiter("W1", order_log, expected_waiting=1, LANE_HEAVY_POLL_S="1.5")
        w2 = self.start_waiter("W2", order_log, expected_waiting=2, LANE_HEAVY_POLL_S="1.5")
        w3 = self.start_waiter("W3", order_log, expected_waiting=3, LANE_HEAVY_POLL_S="0.02")

        w1.kill()
        w1.wait(timeout=5)
        live_pids = [row["pid"] for row in self.status()["waiting"]]
        self.assertNotIn(w1.pid, live_pids)

        (self.base / "release").touch()
        holder.wait(timeout=10)
        for name, proc in (("W2", w2), ("W3", w3)):
            out, err = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 0, f"{name} failed: stdout={out!r} stderr={err!r}")
        self.assertEqual(order_log.read_text().splitlines(), ["W2", "W3"])

    def test_timed_out_and_sigtermed_head_waiters_leave_queue_cleanly(self) -> None:
        """A head waiter that times out (exit 75) or receives SIGTERM leaves the queue so the next waiter runs in FIFO."""
        # Case A: timeout (EX_TEMPFAIL = 75).
        order_a = self.base / "order-a.log"
        release_a = self.base / "release-a"
        holder_a = self.hold(release_file=release_a)
        w1 = self.start_waiter(
            "W1", order_a, expected_waiting=1, extra_args=("--wait-min", "0.05"), LANE_HEAVY_POLL_S="0.05",
        )
        w2 = self.start_waiter(
            "W2", order_a, expected_waiting=2, still_waiting=(w1,), LANE_HEAVY_POLL_S="2.0",
        )

        _out1, err1 = w1.communicate(timeout=15)
        self.assertEqual(w1.returncode, 75, f"expected timeout exit 75, got {w1.returncode}: {err1!r}")
        self.assertIn("LANE_HEAVY_WAIT_MIN", err1)
        self.assertIn(f"pid {holder_a.pid}", err1)
        self.assertEqual([row["pid"] for row in self.status()["waiting"]], [w2.pid])

        release_a.touch()
        holder_a.wait(timeout=10)
        late = self.run_tool(
            "--", sys.executable, "-I", "-B", "-c",
            f"open({str(order_a)!r}, 'a').write('late\\n')",
            LANE_HEAVY_POLL_S="0.02",
        )
        out2, err2 = w2.communicate(timeout=15)
        self.assertEqual(w2.returncode, 0, f"W2 failed: stdout={out2!r} stderr={err2!r}")
        self.assertEqual(late.returncode, 0, late.stderr)
        self.assertEqual(order_a.read_text().splitlines(), ["W2", "late"])

        # Case B: SIGTERM while waiting.
        order_b = self.base / "order-b.log"
        release_b = self.base / "release-b"
        holder_b = self.hold(release_file=release_b)
        w_term = self.start_waiter("W_term", order_b, expected_waiting=1, LANE_HEAVY_POLL_S="1.5")
        w_next = self.start_waiter("W_next", order_b, expected_waiting=2, LANE_HEAVY_POLL_S="1.5")
        w_fast = self.start_waiter("W_fast", order_b, expected_waiting=3, LANE_HEAVY_POLL_S="0.02")

        w_term.send_signal(signal.SIGTERM)
        w_term.wait(timeout=10)
        release_b.touch()
        holder_b.wait(timeout=10)
        for name, proc in (("W_next", w_next), ("W_fast", w_fast)):
            out, err = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 0, f"{name} failed: stdout={out!r} stderr={err!r}")
        self.assertEqual(order_b.read_text().splitlines(), ["W_next", "W_fast"])

    def test_herdr_slots_and_waiters_record_lane_and_project_from_worktrees(self) -> None:
        """On Herdr, slots and waiters record their lane and Git repository project (including worktrees and
        subdirectories); `lane-heavy status` shows both from the records without spawning git, and Herdr queued
        metadata still sets and clears."""
        _, wt_holder = self.make_repo_and_worktree("falcon-repo", "wt-01")
        sub_holder = wt_holder / "packages" / "api"
        sub_holder.mkdir(parents=True)
        _, wt_waiter = self.make_repo_and_worktree("osprey-repo", "wt-02")

        herdr_log = self.base / "herdr.log"
        fake_herdr = self.base / "bin" / "herdr"
        fake_herdr.parent.mkdir(parents=True)
        fake_herdr.write_text(f"#!/bin/sh\necho \"herdr $*\" >> {str(herdr_log)!r}\n")
        fake_herdr.chmod(0o755)
        herdr_env = {
            "HERDR_BIN_PATH": str(fake_herdr),
            "HERDR_SOCKET_PATH": str(self.base / "herdr.sock"),
        }

        holder = self.hold(
            cwd=sub_holder, HERDR_PANE_ID="w1:p7", LOOMATIC_LANE="lane-falcon", **herdr_env,
        )
        order_log = self.base / "order.log"
        waiter = self.start_waiter(
            "waiter", order_log, expected_waiting=1, cwd=wt_waiter,
            HERDR_PANE_ID="w2:p3", LOOMATIC_LANE="lane-osprey", **herdr_env,
        )

        # Put a logging git trap ahead of PATH when calling `status`: status must read recorded labels, never run git.
        git_trap_log = self.base / "git-status-calls.log"
        git_trap_dir = self.base / "git-trap"
        git_trap_dir.mkdir()
        git_trap = git_trap_dir / "git"
        git_trap.write_text(f"#!/bin/sh\necho \"git $*\" >> {str(git_trap_log)!r}\nexit 99\n")
        git_trap.chmod(0o755)
        trap_path = f"{git_trap_dir}:{self.env['PATH']}"

        report = self.status(PATH=trap_path)
        busy = report["slots"][0]
        self.assertEqual(
            (busy.get("pid"), busy.get("pane"), busy.get("lane"), busy.get("project")),
            (holder.pid, "w1:p7", "lane-falcon", "falcon-repo"),
            busy,
        )
        self.assertEqual(len(report["waiting"]), 1, report["waiting"])
        queued = report["waiting"][0]
        self.assertEqual(
            (queued.get("pid"), queued.get("pane"), queued.get("lane"), queued.get("project")),
            (waiter.pid, "w2:p3", "lane-osprey", "osprey-repo"),
            queued,
        )

        text_proc = self.run_tool("status", PATH=trap_path)
        self.assertEqual(text_proc.returncode, 0, text_proc.stderr)
        lines = text_proc.stdout.splitlines()
        slot_lines = [line for line in lines if re.search(rf"slot 1\s+pid {holder.pid}\b", line)]
        self.assertEqual(len(slot_lines), 1, text_proc.stdout)
        self.assertIn("lane-falcon", slot_lines[0])
        self.assertIn("falcon-repo", slot_lines[0])
        wait_lines = [line for line in lines if re.search(rf"\bpid {waiter.pid}\b", line)]
        self.assertEqual(len(wait_lines), 1, text_proc.stdout)
        self.assertIn("lane-osprey", wait_lines[0])
        self.assertIn("osprey-repo", wait_lines[0])
        self.assertFalse(git_trap_log.exists(), f"status spawned git: {git_trap_log.read_text() if git_trap_log.exists() else ''}")

        (self.base / "release").touch()
        holder.wait(timeout=10)
        out, err = waiter.communicate(timeout=15)
        self.assertEqual(waiter.returncode, 0, f"waiter failed: stdout={out!r} stderr={err!r}")
        herdr_calls = herdr_log.read_text().splitlines()
        self.assertEqual(
            herdr_calls,
            [
                "herdr pane report-metadata w2:p3 --source lane-heavy --title heavy: queued (1 slots busy) "
                "--state-label working=heavy: queued",
                "herdr pane report-metadata w2:p3 --source lane-heavy --clear-title --clear-state-labels",
            ],
        )

    def test_rex_slots_and_waiters_record_lane_and_project_including_pane_record_lookup(self) -> None:
        """On Rex, slots and waiters record their lane (from LOOMATIC_LANE or from the lane's state record via
        REX_BLOCK) and repository project, show them in `lane-heavy status`, and preserve Rex OSC 7501 queued notices."""
        _, wt_holder = self.make_repo_and_worktree("merlin-repo", "wt-r1")
        _, wt_waiter = self.make_repo_and_worktree("kestrel-repo", "wt-r2")
        (self.state_home / "lane" / "rex-waiter.lane").write_text(
            json.dumps({"lane": "rex-waiter", "backend": "rex", "pane_id": "block:01-waiter"})
        )

        holder = self.hold(cwd=wt_holder, REX_BLOCK="block:01-holder", LOOMATIC_LANE="rex-holder")

        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        order_log = self.base / "order.log"
        # Waiter has REX_BLOCK matching rex-waiter.lane, with LOOMATIC_LANE unset.
        waiter = self.start_waiter(
            "rex-waiter", order_log, expected_waiting=1, cwd=wt_waiter,
            REX_BLOCK="block:01-waiter", MUX_NOTICE_TTY=os.ttyname(slave),
        )

        report = self.status()
        busy = report["slots"][0]
        self.assertEqual(
            (busy.get("pid"), busy.get("pane"), busy.get("lane"), busy.get("project")),
            (holder.pid, "block:01-holder", "rex-holder", "merlin-repo"),
            busy,
        )
        self.assertEqual(len(report["waiting"]), 1, report["waiting"])
        queued = report["waiting"][0]
        self.assertEqual(
            (queued.get("pid"), queued.get("pane"), queued.get("lane"), queued.get("project")),
            (waiter.pid, "block:01-waiter", "rex-waiter", "kestrel-repo"),
            queued,
        )

        text_proc = self.run_tool("status")
        self.assertEqual(text_proc.returncode, 0, text_proc.stderr)
        lines = text_proc.stdout.splitlines()
        slot_lines = [line for line in lines if re.search(rf"slot 1\s+pid {holder.pid}\b", line)]
        self.assertEqual(len(slot_lines), 1, text_proc.stdout)
        self.assertIn("block:01-holder", slot_lines[0])
        self.assertIn("rex-holder", slot_lines[0])
        self.assertIn("merlin-repo", slot_lines[0])
        wait_lines = [line for line in lines if re.search(rf"\bpid {waiter.pid}\b", line)]
        self.assertEqual(len(wait_lines), 1, text_proc.stdout)
        self.assertIn("block:01-waiter", wait_lines[0])
        self.assertIn("rex-waiter", wait_lines[0])
        self.assertIn("kestrel-repo", wait_lines[0])

        (self.base / "release").touch()
        holder.wait(timeout=10)
        out, err = waiter.communicate(timeout=15)
        self.assertEqual(waiter.returncode, 0, f"waiter failed: stdout={out!r} stderr={err!r}")

        written = b""
        while select.select([master], [], [], 0.2)[0]:
            written += os.read(master, 4096)
        records = re.findall(rb"\x1b\]7501;([^\x1b]*)\x1b\\", written)
        self.assertEqual(len(records), 2, written)
        working = dict(pair.split(b"=", 1) for pair in records[0].split(b":"))
        self.assertEqual((working[b"state"], working[b"app"]), (b"working", b"lane-heavy"))
        self.assertEqual(base64.b64decode(working[b"msg"]), b"heavy: queued (1 slots busy)")
        self.assertEqual(records[1], b"state=clear:id=" + working[b"id"])

    def test_outside_lane_and_non_git_directory_status_records_clean_empty_labels(self) -> None:
        """Outside any lane and outside any Git repository, slot records still include lane/project keys cleanly
        and `lane-heavy status` renders without literal 'None'."""
        plain = self.base / "plain-work"
        plain.mkdir()
        holder = self.hold(cwd=plain, HERDR_PANE_ID="w1:p9")

        report = self.status()
        busy = report["slots"][0]
        self.assertIn("lane", busy, busy)
        self.assertFalse(busy["lane"], busy)
        self.assertIn("project", busy, busy)
        self.assertIn(busy["project"], (None, ""), busy)

        text_proc = self.run_tool("status")
        self.assertEqual(text_proc.returncode, 0, text_proc.stderr)
        slot_lines = [line for line in text_proc.stdout.splitlines() if re.search(rf"slot 1\s+pid {holder.pid}\b", line)]
        self.assertEqual(len(slot_lines), 1, text_proc.stdout)
        self.assertNotIn("None", slot_lines[0])

    def test_slot_exports_lane_heavy_threads_hint_and_help_documents_it(self) -> None:
        """A command in a slot receives opt-in LANE_HEAVY_THREADS = max(1, cores // max_slots), preserved across
        nested lane-heavy calls, without forcing runner-specific thread env vars, and documented in --help."""
        cores = getattr(os, "process_cpu_count", os.cpu_count)() or 1
        default_max = max(2, round(cores / 4))
        probe = (
            "import json, os; print(json.dumps({"
            "'slot': os.environ.get('LANE_HEAVY_SLOT'), "
            "'threads': os.environ.get('LANE_HEAVY_THREADS'), "
            "'omp': os.environ.get('OMP_NUM_THREADS'), "
            "'rayon': os.environ.get('RAYON_NUM_THREADS'), "
            "'makeflags': os.environ.get('MAKEFLAGS')"
            "}))"
        )

        cases = (
            ("1", 1),
            ("2", 2),
            (str(cores + 5), cores + 5),  # more slots than cores -> floor at 1
            ("", default_max),            # default LANE_HEAVY_MAX
        )
        for max_env, effective_max in cases:
            with self.subTest(LANE_HEAVY_MAX=max_env or "<default>"):
                res = self.run_tool("--", sys.executable, "-I", "-B", "-c", probe, LANE_HEAVY_MAX=max_env)
                self.assertEqual(res.returncode, 0, res.stderr)
                seen = json.loads(res.stdout)
                self.assertEqual(seen["slot"], "1", seen)
                self.assertEqual(seen["threads"], str(max(1, cores // effective_max)), seen)
                self.assertIsNone(seen["omp"], seen)
                self.assertIsNone(seen["rayon"], seen)
                self.assertIsNone(seen["makeflags"], seen)

        # Nested lane-heavy inside an acquired slot passes through without deadlocking and keeps LANE_HEAVY_THREADS.
        nested = self.run_tool(
            "--", sys.executable, "-B", str(TOOL), "--", sys.executable, "-I", "-B", "-c", probe,
            LANE_HEAVY_MAX="2",
        )
        self.assertEqual(nested.returncode, 0, nested.stderr)
        seen_nested = json.loads(nested.stdout)
        self.assertEqual(seen_nested["slot"], "1", seen_nested)
        self.assertEqual(seen_nested["threads"], str(max(1, cores // 2)), seen_nested)

        # Documented in `lane-heavy --help`.
        helped = self.run_tool("--help")
        self.assertEqual(helped.returncode, 0, helped.stderr)
        self.assertIn("LANE_HEAVY_THREADS", helped.stdout)

    def test_zero_wait_probe_never_queues_or_notifies_and_does_not_block_free_slot(self) -> None:
        """A --wait-min 0 probe never creates a queue ticket or calls Herdr queued metadata, and another
        --wait-min 0 probe arriving once a slot frees runs (exiting as its command) even while a prior
        zero-wait probe was concurrently refused."""
        waiting_dir = self.dir / "waiting"
        release_holder = self.base / "release-holder"
        herdr_log = self.base / "herdr-zero.log"
        herdr_started = self.base / "herdr-started"
        herdr_release = self.base / "herdr-release"
        self.release_files.append(herdr_release)
        fake_herdr_py = self.base / "bin" / "herdr-slow.py"
        fake_herdr_py.parent.mkdir(parents=True, exist_ok=True)
        fake_herdr_py.write_text(
            "import os, sys, time\n"
            "from pathlib import Path\n"
            f"with open({str(herdr_log)!r}, 'a') as f:\n"
            "    f.write('herdr ' + ' '.join(sys.argv[1:]) + '\\n')\n"
            f"Path({str(herdr_started)!r}).touch()\n"
            "end = time.monotonic() + 3.0\n"
            f"while not os.path.exists({str(herdr_release)!r}) and time.monotonic() < end:\n"
            "    time.sleep(0.02)\n"
        )
        fake_herdr = self.base / "bin" / "herdr-slow"
        fake_herdr.write_text(
            f"#!/bin/sh\nexec {shlex.quote(sys.executable)} -I -B {shlex.quote(str(fake_herdr_py))} \"$@\"\n"
        )
        fake_herdr.chmod(0o755)
        herdr_env = {
            "HERDR_PANE_ID": "w1:p1",
            "HERDR_BIN_PATH": str(fake_herdr),
            "HERDR_SOCKET_PATH": str(self.base / "herdr.sock"),
        }

        holder = self.hold(release_file=release_holder)
        probe0_ran = self.base / "probe0-ran"
        probe0 = subprocess.Popen(
            [
                sys.executable, "-B", str(TOOL), "--wait-min", "0", "--",
                sys.executable, "-I", "-B", "-c", f"from pathlib import Path; Path({str(probe0_ran)!r}).touch()",
            ],
            env={**self.env, **herdr_env},
            cwd=self.base,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        self.procs.append(probe0)

        deadline = time.monotonic() + 10
        while probe0.poll() is None and not herdr_started.exists() and time.monotonic() < deadline:
            time.sleep(0.01)

        tickets_during_probe0 = sorted(p.name for p in waiting_dir.glob("*.json")) if waiting_dir.is_dir() else []

        release_holder.touch()
        holder.wait(timeout=10)
        probe1 = self.run_tool(
            "--wait-min", "0", "--",
            sys.executable, "-I", "-B", "-c", "print('probe1-ran'); raise SystemExit(7)",
        )
        herdr_release.touch()
        _out0, err0 = probe0.communicate(timeout=10)

        self.assertEqual(
            probe0.returncode, 75, f"expected probe0 EX_TEMPFAIL (75), got {probe0.returncode}: {err0!r}"
        )
        self.assertFalse(probe0_ran.exists(), "probe0 ran while the only slot was busy")
        self.assertEqual(
            probe1.returncode, 7,
            f"probe1 should run on the freed slot and exit as its command (7), got {probe1.returncode}: "
            f"stdout={probe1.stdout!r} stderr={probe1.stderr!r}",
        )
        self.assertEqual(probe1.stdout, "probe1-ran\n")
        self.assertEqual(tickets_during_probe0, [], f"--wait-min 0 created a queue ticket: {tickets_during_probe0}")
        self.assertFalse(
            waiting_dir.exists(),
            f"--wait-min 0 created waiting directory: "
            f"{[p.name for p in waiting_dir.iterdir()] if waiting_dir.is_dir() else ''}",
        )
        self.assertFalse(
            herdr_log.exists(),
            f"--wait-min 0 called Herdr queued notification: {herdr_log.read_text() if herdr_log.exists() else ''}",
        )

    def test_zero_wait_probe_never_emits_rex_queued_notice_or_ticket(self) -> None:
        """On Rex, neither --wait-min 0 nor LANE_HEAVY_WAIT_MIN=0 emits OSC 7501 queued notices or creates a
        waiting ticket."""
        waiting_dir = self.dir / "waiting"
        release_rex = self.base / "release-rex"
        holder_rex = self.hold(release_file=release_rex)
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        rex_env = {"REX_BLOCK": "block:01-zero", "MUX_NOTICE_TTY": os.ttyname(slave)}
        try:
            probe_flag = self.run_tool("--wait-min", "0", "--", "true", **rex_env)
            probe_env = self.run_tool("--", "true", LANE_HEAVY_WAIT_MIN="0", **rex_env)
        finally:
            release_rex.touch()
            holder_rex.wait(timeout=10)

        self.assertEqual(probe_flag.returncode, 75, probe_flag.stderr)
        self.assertEqual(probe_env.returncode, 75, probe_env.stderr)
        written = b""
        while select.select([master], [], [], 0.2)[0]:
            written += os.read(master, 4096)
        self.assertEqual(written, b"", f"--wait-min 0 wrote Rex OSC 7501 queued notice: {written!r}")
        self.assertFalse(waiting_dir.exists(), "--wait-min 0 / LANE_HEAVY_WAIT_MIN=0 created waiting directory")

    def test_bare_repository_records_project_label_without_dot_git(self) -> None:
        """Inside a bare Git repository (/x/beta.git or /x/beta.git/objects), the recorded project label is
        the repository name without '.git' (while inside a normal repo's .git dir it stays the repo name)."""
        bare = self.base / "bare" / "beta.git"
        bare.parent.mkdir(parents=True, exist_ok=True)
        git_env = {
            **self.env,
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
        }
        subprocess.run(
            ["git", "init", "-q", "--bare", "-b", "main", str(bare)],
            cwd=self.base,
            env=git_env,
            check=True,
            capture_output=True,
            text=True,
            timeout=30,
        )
        self.assertTrue((bare / "HEAD").is_file())
        self.assertTrue((bare / "objects").is_dir())
        self.assertTrue((bare / "refs").is_dir())

        normal_repo, _ = self.make_repo_and_worktree("alpha-repo", "wt-normal")

        git_trap_log = self.base / "git-bare-status.log"
        git_trap_dir = self.base / "git-trap-bare"
        git_trap_dir.mkdir()
        git_trap = git_trap_dir / "git"
        git_trap.write_text(f"#!/bin/sh\necho \"git $*\" >> {shlex.quote(str(git_trap_log))}\nexit 99\n")
        git_trap.chmod(0o755)
        trap_path = f"{git_trap_dir}:{self.env['PATH']}"

        cases = (
            ("bare_root", bare, "beta"),
            ("bare_objects", bare / "objects", "beta"),
            ("normal_dot_git", normal_repo / ".git", "alpha-repo"),
        )
        for name, cwd, expected_project in cases:
            with self.subTest(case=name, cwd=str(cwd)):
                release = self.base / f"release-{name}"
                holder = self.hold(cwd=cwd, release_file=release, HERDR_PANE_ID="w1:p5", LOOMATIC_LANE=f"lane-{name}")
                try:
                    report = self.status(PATH=trap_path)
                    busy = report["slots"][0]
                    self.assertEqual(busy.get("project"), expected_project, busy)
                    text_proc = self.run_tool("status", PATH=trap_path)
                    self.assertEqual(text_proc.returncode, 0, text_proc.stderr)
                    slot_lines = [
                        line for line in text_proc.stdout.splitlines()
                        if re.search(rf"slot 1\s+pid {holder.pid}\b", line)
                    ]
                    self.assertEqual(len(slot_lines), 1, text_proc.stdout)
                    self.assertIn(f"project {expected_project}", slot_lines[0])
                finally:
                    release.touch()
                    holder.wait(timeout=10)
        self.assertFalse(
            git_trap_log.exists(),
            f"status spawned git: {git_trap_log.read_text() if git_trap_log.exists() else ''}",
        )


if __name__ == "__main__":
    unittest.main()
