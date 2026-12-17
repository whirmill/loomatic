#!/usr/bin/env python3
"""lane-heavy slots, waits, pass-through, lane and project labels, the threads hint and the read-only Spotlight check;
temporary LANE_HEAVY_DIR, fake mdutil/df."""
from __future__ import annotations

import contextlib
import fcntl
import importlib.machinery
import importlib.util
import io
import base64
import json
import os
import re
import select
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from types import ModuleType
from unittest import mock

from gate_python import system_path
from loomatic_testkit.constants import constants

ROOT = Path(__file__).resolve().parents[4]
TOOL = ROOT / "tools/mux/bin/lane-heavy"
MODULE = ROOT / "tools/mux/lib/mux_heavy.py"
DEFAULT_DIR = Path(f"/tmp/lane-heavy-{os.getuid()}")
FAKE_MDUTIL = """#!/bin/sh
echo "mdutil $*" >> "$FAKE_LOG"
echo "$2:"
printf '\\t%s\\n' "$FAKE_SPOTLIGHT"
"""
FAKE_DF = """#!/bin/sh
echo "df $*" >> "$FAKE_LOG"
echo "Filesystem 512-blocks Used Available Capacity Mounted on"
echo "/dev/disk7s1 100 50 50 50% $FAKE_MOUNT"
"""


def load_tool() -> ModuleType:
    """mux_heavy as a module, for in-process checks that must not run it against any real directory."""
    mux_lib = str(ROOT / "tools/mux/lib")
    if mux_lib not in sys.path:
        sys.path.insert(0, mux_lib)
    loader = importlib.machinery.SourceFileLoader("mux_heavy_test", str(MODULE))
    module = importlib.util.module_from_spec(importlib.util.spec_from_loader("mux_heavy_test", loader))
    sys.modules["mux_heavy_test"] = module  # dataclasses and typing resolve it there
    loader.exec_module(module)
    return module


def flock_held(path: Path) -> bool:
    """Whether another process holds flock(2) on path (the probe takes and drops it when it is free)."""
    fd = os.open(path, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return True
    finally:
        os.close(fd)
    return False


def dead_pid() -> int:
    """The PID of a process that has exited and been reaped."""
    process = subprocess.Popen(["true"])
    process.wait()
    return process.pid


class HeavyTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        for name, body in (("mdutil", FAKE_MDUTIL), ("df", FAKE_DF)):
            (bin_dir / name).write_text(body)
            (bin_dir / name).chmod(0o755)
        self.log = self.base / "calls.log"
        self.dir = self.base / "tmp" / "lane-heavy"
        caller = {key: value for key, value in os.environ.items() if not key.startswith("LANE_HEAVY_")}
        self.env = {**caller, "LANE_HEAVY_DIR": str(self.dir), "PATH": f"{bin_dir}:{os.environ['PATH']}",
                    "FAKE_LOG": str(self.log), "FAKE_MOUNT": "/Volumes/Example Disk",
                    "FAKE_SPOTLIGHT": "Indexing disabled.", "LANE_HEAVY_MAX": "1", "HERDR_PANE_ID": "w1:p7",
                    **constants({"mux_heavy.POLL_S": 0.05, "mux_heavy.CPU_SAMPLE_S": 0})}
        # CPU_SAMPLE_S 0: `status` never samples this machine's CPU (CpuSampleTests inject a sampler).
        # No live Herdr: the queued-slot metadata goes nowhere unless a test fakes herdr.
        # The machine's own settings (secrets.zsh exports LANE_HEAVY_LANE_BUDGET) must not leak into the defaults tested here.
        for name in ("HERDR_SOCKET_PATH", "HERDR_BIN_PATH"):
            self.env.pop(name, None)
        (self.base / "tmp").mkdir()
        self.assertNotEqual(self.dir, DEFAULT_DIR)  # every run here uses the temporary directory
        self.holders: list[subprocess.Popen] = []

    def tearDown(self) -> None:
        (self.base / "release").touch()  # ends the commands holders started
        for holder in self.holders:
            if holder.poll() is None:
                holder.kill()
            holder.communicate()  # also closes its pipes
        self.tmp.cleanup()

    def run_tool(self, *args: str, tool: Path = TOOL, timeout: float = 30,
                 **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(tool), *args], env={**self.env, **env}, cwd=self.base,
                              capture_output=True, text=True, timeout=timeout)

    def hold(self, *command: str, tool: Path = TOOL, **env: str) -> subprocess.Popen:
        """Start lane-heavy holding a slot until `release` exists (or for the given command)."""
        release = self.base / "release"
        command = command or (sys.executable, "-c", "import os, time\nend = time.time() + 30\n"
                              f"while not os.path.exists({str(release)!r}) and time.time() < end: time.sleep(0.05)")
        before = self.busy()
        holder = subprocess.Popen([sys.executable, str(tool), *command], env={**self.env, **env}, cwd=self.base,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.holders.append(holder)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if self.busy() > before:
                return holder
            time.sleep(0.05)
        self.fail("the holder never took a slot")

    def busy(self) -> int:
        return sum(row["busy"] for row in self.status()["slots"])

    def status(self, **env: str) -> dict:
        result = self.run_tool("status", "--json", **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)

    def test_output_exit_code_and_nice_are_the_commands(self) -> None:
        result = self.run_tool("--", "sh", "-c", "echo out; echo err >&2; exit 7")
        self.assertEqual((result.returncode, result.stdout, result.stderr), (7, "out\n", "err\n"))
        expected = min(19, os.nice(0) + 10)
        nice = self.run_tool(sys.executable, "-c", "import os; print(os.nice(0), os.environ['LANE_HEAVY_SLOT'])")
        self.assertEqual(nice.stdout.split(), [str(expected), "1"])
        missing = self.run_tool("no-such-command-lane-heavy")
        self.assertEqual(missing.returncode, 127)
        self.assertIn("command not found", missing.stderr)
        self.assertEqual(self.run_tool("--", "status").returncode, 127)  # a command named status, after --

    def test_death_by_signal_is_passed_on_and_the_slot_is_released(self) -> None:
        self.assertEqual(self.run_tool("sh", "-c", "kill -TERM $$").returncode, -signal.SIGTERM)
        holder = self.hold()
        holder.send_signal(signal.SIGTERM)  # forwarded to the command
        holder.wait(timeout=10)
        self.assertEqual(holder.returncode, -signal.SIGTERM)
        self.assertFalse(any(row["busy"] for row in self.status()["slots"]))

    def test_a_crashing_command_exits_128_plus_signal_without_crashing_lane_heavy(self) -> None:
        # One crash only, of sh: every crash leaves a report, and a Python crash on macOS also a dialog.
        holder = self.hold("sh", "-c", "sleep 0.5; kill -ABRT $$")
        holder.wait(timeout=10)
        self.assertEqual(holder.returncode, 128 + signal.SIGABRT)  # not -SIGABRT: lane-heavy was not killed
        self.assertFalse(any(row["busy"] for row in self.status()["slots"]))

    def test_a_queued_command_shows_in_its_herdr_pane_and_clears_it(self) -> None:
        herdr = self.base / "bin/herdr"
        herdr.write_text('#!/bin/sh\necho "herdr $*" >> "$FAKE_LOG"\n')
        herdr.chmod(0o755)
        self.hold()
        result = self.run_tool("--wait-min", "0.005", "true", HERDR_BIN_PATH=str(herdr),
                               HERDR_SOCKET_PATH=str(self.base / "herdr.sock"))
        self.assertEqual(result.returncode, 75)
        calls = [line for line in self.log.read_text().splitlines() if line.startswith("herdr ")]
        self.assertEqual(calls, [
            "herdr pane report-metadata w1:p7 --source lane-heavy --title heavy: queued (1 slots busy) "
            "--state-label working=heavy: queued",
            "herdr pane report-metadata w1:p7 --source lane-heavy --clear-title --clear-state-labels"])
        # Outside Herdr (no socket) nothing is reported.
        self.log.write_text("")
        self.run_tool("--wait-min", "0.005", "true", HERDR_BIN_PATH=str(herdr))
        self.assertNotIn("herdr ", self.log.read_text())

    def test_on_rex_a_queued_command_is_a_child_record_and_its_block_holds_the_slot(self) -> None:
        """Issue #141: lane-heavy on Rex names the holder's block (REX_BLOCK) as Herdr names its pane, and a queued
        wait shows as an OSC 7501 child record on the block's terminal (never the root record), then clears."""
        rex = {"HERDR_PANE_ID": "", "REX_BLOCK": "block:01-holder"}
        holder = self.hold(**rex)
        busy = self.status()["slots"][0]
        self.assertEqual((busy["pid"], busy["pane"]), (holder.pid, "block:01-holder"))
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        result = self.run_tool("--wait-min", "0.005", "true", MUX_NOTICE_TTY=os.ttyname(slave), **rex)
        self.assertEqual(result.returncode, 75, result.stderr)
        written = b""
        while select.select([master], [], [], 0.2)[0]:
            written += os.read(master, 4096)
        records = re.findall(rb"\x1b\]7501;([^\x1b]*)\x1b\\", written)
        self.assertEqual(len(records), 2, written)
        working = dict(pair.split(b"=", 1) for pair in records[0].split(b":"))
        self.assertEqual((working[b"state"], working[b"app"]), (b"working", b"lane-heavy"))
        self.assertTrue(working[b"id"].startswith(b"lane-heavy-"))
        self.assertEqual(base64.b64decode(working[b"msg"]), b"heavy: queued (1 slots busy)")
        self.assertEqual(records[1], b"state=clear:id=" + working[b"id"])
        self.assertIn("slot 1: pid", result.stderr)
        self.assertIn("block:01-holder", result.stderr)

    def test_busy_slots_wait_then_time_out_without_running(self) -> None:
        self.hold()
        marker = self.base / "ran"
        result = self.run_tool("--wait-min", "0.005", "touch", str(marker))
        self.assertEqual(result.returncode, 75)
        self.assertFalse(marker.exists())
        self.assertIn("no free slot (1 busy); waiting up to 0.005 min", result.stderr)
        self.assertIn("the command did not run", result.stderr)
        self.assertIn(f"slot 1: pid {self.holders[0].pid}", result.stderr)
        self.assertIn("wait longer (--wait-min N)", result.stderr)
        # It leaves no waiting marker behind.
        report = self.status()
        self.assertEqual((report["waiting"], report["stale_waiting"]), ([], []))
        self.assertEqual(list((self.dir / "waiting").glob("*.json")), [])
        # The default applies too, and 0 tries once.
        self.assertEqual(self.run_tool("touch", str(marker), **constants({"mux_heavy.WAIT_MIN": 0}, self.env))
                         .returncode, 75)
        # A command inside a slot that calls lane-heavy again does not wait for itself.
        nested = self.run_tool("--wait-min", "0", "echo", "inner", LANE_HEAVY_SLOT="1")
        self.assertEqual((nested.returncode, nested.stdout), (0, "inner\n"))

    def test_a_waiter_runs_once_a_slot_frees_and_status_lists_it(self) -> None:
        holder = self.hold()
        waiter = subprocess.Popen([sys.executable, str(TOOL), "echo", "after"], env=self.env, cwd=self.base,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.holders.append(waiter)
        deadline = time.monotonic() + 10
        while not self.status()["waiting"] and time.monotonic() < deadline:
            time.sleep(0.05)
        report = self.status()
        busy = report["slots"][0]
        self.assertEqual((busy["slot"], busy["busy"], busy["pid"], busy["pane"], busy["cwd"]),
                         (1, True, holder.pid, "w1:p7", str(self.base)))
        self.assertTrue(busy["command"].startswith(sys.executable))
        self.assertGreaterEqual(busy["elapsed_s"], 0)
        self.assertEqual([row["command"] for row in report["waiting"]], ["echo after"])
        text = self.run_tool("status").stdout
        self.assertIn("slots: 1/1 busy", text)
        self.assertIn(f"dir: {self.dir} (from LANE_HEAVY_DIR)", text)
        self.assertIn(f"slot 1  pid {holder.pid}", text)
        self.assertIn("waiting: 1", text)
        self.assertIn(f"on {report['cores']} cores; setup budget about {report['lane_budget']} lanes", text)
        (self.base / "release").touch()
        out, err = waiter.communicate(timeout=10)
        self.assertEqual((waiter.returncode, out), (0, "after\n"))
        self.assertIn("waiting up to 30 min", err)
        self.assertEqual(self.status()["waiting"], [])

    def test_a_waiter_takes_no_ticket_and_the_freed_slot_goes_to_a_live_waiter(self) -> None:
        # #234 (stage 13c): no FIFO queue. A waiter writes a plain marker (no "seq" ticket, no flock on it, no queue
        # lock) for status and the notice, removes the marker of a dead waiter, and takes the slot once it frees.
        self.dir.mkdir(mode=0o700)
        (self.dir / "waiting").mkdir(mode=0o700)
        gone = dead_pid()
        dead = self.dir / "waiting" / f"{gone}.json"
        dead.write_text(json.dumps({"pid": gone, "command": "killed", "started": time.time() - 60, "seq": 1}))
        holder = self.hold()
        waiter = subprocess.Popen([sys.executable, str(TOOL), "echo", "freed"], env=self.env, cwd=self.base,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.holders.append(waiter)
        marker = self.dir / "waiting" / f"{waiter.pid}.json"
        deadline = time.monotonic() + 10
        while not marker.exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        info = json.loads(marker.read_text())
        self.assertEqual((info["pid"], info["command"]), (waiter.pid, "echo freed"))
        self.assertNotIn("seq", info)
        self.assertFalse(flock_held(marker))
        self.assertFalse((self.dir / "queue.lock").exists())
        self.assertFalse(dead.exists())  # the dead waiter's marker is gone
        self.assertEqual([row["pid"] for row in self.status()["waiting"]], [waiter.pid])
        (self.base / "release").touch()
        holder.wait(timeout=10)
        out, err = waiter.communicate(timeout=10)
        self.assertEqual((waiter.returncode, out), (0, "freed\n"), err)
        self.assertNotIn("first come", err)
        self.assertFalse(marker.exists())
        self.assertEqual(self.status()["waiting"], [])

    def test_the_slot_of_a_killed_owner_is_free_at_once(self) -> None:
        pid_file = self.base / "command.pid"
        holder = self.hold(sys.executable, "-c", f"import os, time; open({str(pid_file)!r}, 'w').write(str(os.getpid()));"
                                                 " time.sleep(30)")
        holder.kill()  # SIGKILL: no cleanup runs; the kernel drops the lock
        holder.wait()
        try:
            result = self.run_tool("--wait-min", "0", "echo", "reclaimed")
            self.assertEqual((result.returncode, result.stdout), (0, "reclaimed\n"))
            self.assertFalse(any(row["busy"] for row in self.status()["slots"]))
        finally:
            deadline = time.monotonic() + 5
            while not pid_file.exists() and time.monotonic() < deadline:
                time.sleep(0.05)
            if pid_file.exists():  # the orphaned command, by its own pid
                os.kill(int(pid_file.read_text()), signal.SIGKILL)

    def test_lane_budget_override_and_its_fallbacks(self) -> None:
        cores = getattr(os, "process_cpu_count", os.cpu_count)() or 1
        default = max(1, int(cores / 1.5))
        report = self.status(LANE_HEAVY_LANE_BUDGET="9")
        self.assertEqual((report["lane_budget"], report["lane_budget_source"]), (9, "LANE_HEAVY_LANE_BUDGET"))
        self.assertNotIn("lane_budget_note", report)
        self.assertIn("setup budget about 9 lanes (from LANE_HEAVY_LANE_BUDGET)",
                      self.run_tool("status", LANE_HEAVY_LANE_BUDGET="9").stdout)
        for empty in ("", "  "):  # secrets.zsh's optional toggle exports it empty: the default
            report = self.status(LANE_HEAVY_LANE_BUDGET=empty)
            self.assertEqual((report["lane_budget"], report["lane_budget_source"]), (default, "default"))
        for bad in ("0", "nine", "2.5"):  # ignored with a note, never an error: status keeps working
            result = self.run_tool("status", "--json", LANE_HEAVY_LANE_BUDGET=bad)
            self.assertEqual(result.returncode, 0, result.stderr)
            report = json.loads(result.stdout)
            self.assertEqual((report["lane_budget"], report["lane_budget_source"]), (default, "default"))
            self.assertIn("LANE_HEAVY_LANE_BUDGET", report["lane_budget_note"])
        self.assertIn("lane budget: LANE_HEAVY_LANE_BUDGET='0' must be at least 1; using the default",
                      self.run_tool("status", LANE_HEAVY_LANE_BUDGET="0").stdout)
        self.assertEqual(self.run_tool("true", LANE_HEAVY_LANE_BUDGET="nine").returncode, 0)  # runs are unaffected

    def test_a_held_slot_runs_at_once_and_the_command_gets_lane_heavy_slot(self) -> None:
        show = (sys.executable, "-c", "import os; print(os.environ.get('LANE_HEAVY_SLOT'))")
        self.hold()  # the only slot (LANE_HEAVY_MAX=1) is busy: only a command already in a slot runs now
        result = self.run_tool("--wait-min", "0", *show, LANE_HEAVY_SLOT="5")
        self.assertEqual((result.returncode, result.stdout), (0, "5\n"), result.stderr)
        (self.base / "release").touch()
        self.holders[0].communicate(timeout=30)
        result = self.run_tool(*show)  # a fresh slot: exported as LANE_HEAVY_SLOT (wt-hydrate reads it)
        self.assertEqual((result.returncode, result.stdout), (0, "1\n"), result.stderr)

    def test_slot_count_default_and_validation(self) -> None:
        cores = getattr(os, "process_cpu_count", os.cpu_count)() or 1
        self.assertEqual(self.status(LANE_HEAVY_MAX="")["max"], max(2, round(cores / 4)))
        self.assertEqual(len(self.status(LANE_HEAVY_MAX="3")["slots"]), 3)
        self.assertEqual(self.status(LANE_HEAVY_MAX="3")["lane_budget"], max(1, int(cores / 1.5)))
        for bad in ("0", "two"):
            result = self.run_tool("true", LANE_HEAVY_MAX=bad)
            self.assertEqual(result.returncode, 2)
            self.assertIn("LANE_HEAVY_MAX", result.stderr)
        self.assertEqual(self.run_tool("--wait-min", "x", "true").returncode, 2)
        self.assertEqual(self.run_tool().returncode, 2)
        # Slots held under a larger LANE_HEAVY_MAX still show under a smaller one.
        self.hold(LANE_HEAVY_MAX="2")
        self.hold(LANE_HEAVY_MAX="2")
        self.assertEqual([(row["slot"], row["busy"]) for row in self.status()["slots"]], [(1, True), (2, True)])

    def test_the_slot_directory_ignores_tmpdir(self) -> None:
        # The default is the same whatever TMPDIR a (sandboxed) harness sets; resolved in-process, so the
        # real default directory is never read or created here.
        module = load_tool()
        for tmpdir in (str(self.base / "a"), str(self.base / "b")):
            with mock.patch.dict(os.environ, {"TMPDIR": tmpdir}):
                os.environ.pop("LANE_HEAVY_DIR", None)
                self.assertEqual(module.state_dir(), (DEFAULT_DIR, "default"))
        # Two sessions with different TMPDIR share the slots of one LANE_HEAVY_DIR.
        self.hold(TMPDIR=str(self.base / "a"))
        marker = self.base / "ran"
        result = self.run_tool("--wait-min", "0", "touch", str(marker), TMPDIR=str(self.base / "b"))
        self.assertEqual(result.returncode, 75)
        self.assertFalse(marker.exists())

    def test_an_unusable_or_unsafe_directory_is_refused_without_running(self) -> None:
        marker = self.base / "ran"
        (self.base / "file").write_text("")
        for path, message in ((self.base / "file" / "sub", "cannot use the slot directory"),
                              (self.base / "file", "is not a directory")):
            result = self.run_tool("touch", str(marker), LANE_HEAVY_DIR=str(path))
            self.assertEqual(result.returncode, 2, result.stderr)
            self.assertIn(message, result.stderr)
            self.assertFalse(marker.exists())
        self.assertIn("set LANE_HEAVY_DIR to a directory every session can write",
                      self.run_tool("true", LANE_HEAVY_DIR=str(self.base / "file" / "sub")).stderr)
        # The predictable default in /tmp is refused when it is a symlink (checked in-process on a stand-in path).
        module = load_tool()
        link = self.base / "link"
        link.symlink_to(self.base)
        module.state_dir = lambda: (link, "default")
        with self.assertRaisesRegex(module.HeavyError, "is a symlink"):
            module.slot_dir(create=True)
        module.state_dir = lambda: (link, "LANE_HEAVY_DIR")  # an explicit choice may be a symlink
        self.assertEqual(module.slot_dir(create=True), link)

    @unittest.skipUnless(sys.platform == "darwin", "Spotlight is macOS only")
    def test_doctor_warns_about_spotlight_and_never_changes_it(self) -> None:
        on = self.run_tool("doctor", str(self.base), FAKE_SPOTLIGHT="Indexing enabled.")
        self.assertEqual(on.returncode, 1)
        self.assertIn("warning: Spotlight indexes /Volumes/Example Disk", on.stdout)
        self.assertIn("sudo mdutil -i off '/Volumes/Example Disk'", on.stdout)
        self.assertIn("sudo mdutil -X '/Volumes/Example Disk'", on.stdout)
        self.assertIn("sudo mdutil -i on '/Volumes/Example Disk'", on.stdout)
        self.assertIn("never runs these", on.stdout)
        off = self.run_tool("doctor", FAKE_SPOTLIGHT="Indexing and searching disabled.")
        self.assertEqual((off.returncode, off.stdout), (0, "ok: Spotlight indexing is off for /Volumes/Example Disk\n"))
        unknown = self.run_tool("doctor", FAKE_SPOTLIGHT="Error: unknown indexing state.")
        self.assertEqual(unknown.returncode, 0)
        self.assertIn("unknown: cannot tell", unknown.stdout)
        system = self.run_tool("doctor", FAKE_SPOTLIGHT="Indexing enabled.", FAKE_MOUNT="/System/Volumes/Data")
        self.assertEqual(system.returncode, 1)
        self.assertIn("Search Privacy", system.stdout)
        self.assertNotIn("sudo mdutil", system.stdout)
        calls = self.log.read_text().splitlines()
        mdutil_calls = [call for call in calls if call.startswith("mdutil ")]
        df_calls = [call for call in calls if call.startswith("df ")]
        self.assertTrue(mdutil_calls and df_calls, calls)
        self.assertTrue(all(call.startswith("mdutil -s ") for call in mdutil_calls), mdutil_calls)

    def test_status_and_run_spawn_no_df_or_mdutil(self) -> None:
        # 2.8: status and slot runs never spawn df or mdutil (doctor runs them when explicitly asked).
        self.log.write_text("")
        for tool in (TOOL,):
            report = json.loads(self.run_tool("status", "--json", tool=tool, FAKE_SPOTLIGHT="Indexing enabled.").stdout)
            self.assertIsNone(report["spotlight"])
            text = self.run_tool("status", tool=tool, FAKE_SPOTLIGHT="Indexing enabled.")
            self.assertEqual(text.returncode, 0, text.stderr)
            self.assertNotIn("spotlight:", text.stdout)
            ran = self.run_tool("true", tool=tool, FAKE_SPOTLIGHT="Indexing enabled.")
            self.assertEqual(ran.returncode, 0, ran.stderr)
        calls = [line for line in self.log.read_text().splitlines() if line.startswith(("df ", "mdutil "))]
        self.assertEqual(calls, [], f"status/run must not spawn df or mdutil: {calls}")

    def test_slot_json_writes_skip_fsync_but_stay_atomic(self) -> None:
        # 2.8: /tmp slot JSON writes use atomic os.replace without os.fsync.
        module = load_tool()
        replaced: list[Path] = []
        real_replace = os.replace

        def record_replace(src: object, dst: object, *args: object, **kwargs: object) -> None:
            replaced.append(Path(str(dst)))
            real_replace(src, dst, *args, **kwargs)

        # In-process: a caller's LANE_HEAVY_* (a gate run under lane-heavy holds a slot and exports
        # LANE_HEAVY_SLOT) must not reach run(), which would pass straight through without its slot directory.
        env = {key: value for key, value in os.environ.items() if not key.startswith("LANE_HEAVY_")}
        env.update({"LANE_HEAVY_DIR": str(self.dir), "LANE_HEAVY_MAX": "1", **constants({"mux_heavy.POLL_S": 0.02})})
        with (mock.patch.dict(os.environ, env, clear=True),
              mock.patch("os.fsync", side_effect=AssertionError("mux_heavy must not fsync /tmp slot JSON")),
              mock.patch("os.replace", side_effect=record_replace)):
            self.assertEqual(module.run(["true"]), 0)
            # Also exercise the waiting marker write path (waiting/<pid>.json) without fsync.
            fd = module.try_lock(self.dir / "slot-1.lock")
            self.assertIsNotNone(fd)
            try:
                with contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(module.run(["--wait-min", "0.001", "true"]), module.EX_TEMPFAIL)
            finally:
                os.close(fd)
        names = [path.name for path in replaced]
        self.assertIn("slot-1.json", names)
        self.assertIn(f"{os.getpid()}.json", names)

    def test_lane_heavy_runs_in_one_python_process(self) -> None:
        # 2.8 + 5.10c: lane-heavy runs in 1 Python process (no double-Python exec).
        py_log = self.base / "python-invocations.log"
        py_bin = self.base / "py-bin"
        py_bin.mkdir()
        shim = py_bin / "python3"
        shim.write_text(f"#!/bin/sh\necho \"$*\" >> {str(py_log)!r}\nexec {sys.executable!r} \"$@\"\n")
        shim.chmod(0o755)
        env = {**self.env, "PATH": f"{py_bin}:{ROOT / 'tools/mux/bin'}:{self.env['PATH']}"}
        for tool in (TOOL,):
            for args in (("true",), ("status", "--json")):
                py_log.write_text("")
                done = subprocess.run([str(tool), *args], env=env, cwd=self.base, capture_output=True, text=True,
                                      timeout=30)
                self.assertEqual(done.returncode, 0, f"{tool.name} {args}: {done.stderr}")
                invocations = py_log.read_text().splitlines()
                self.assertEqual(len(invocations), 1, f"{tool.name} {args} spawned {len(invocations)} Pythons: {invocations}")

    def test_heavy_report_runs_in_process_unless_its_bin_constant_is_set(self) -> None:
        # 2.8: mux_lane.api.heavy_report() runs mux_heavy.status_report() in-process with 0 subprocesses,
        # and falls back to subprocess only when the HEAVY_BIN constant (the test kit's seam) names a script.
        for lib in (str(ROOT / "tools/mux/lib"),):
            if lib not in sys.path:
                sys.path.insert(0, lib)
        from mux_lane import api as lane_api

        clean_env = {**self.env, "LANE_HEAVY_MAX": "3", "LANE_HEAVY_LANE_BUDGET": "7"}
        with (mock.patch.dict(os.environ, clean_env, clear=True),
              mock.patch("subprocess.run", side_effect=AssertionError("heavy_report spawned a subprocess")),
              mock.patch("subprocess.Popen", side_effect=AssertionError("heavy_report spawned a subprocess"))):
            report = lane_api.heavy_report()
        self.assertIsNotNone(report)
        assert report is not None
        self.assertEqual((report["dir"], report["max"], report["lane_budget"], report["lane_budget_source"],
                          report["spotlight"]),
                         (str(self.dir), 3, 7, "LANE_HEAVY_LANE_BUDGET", None))
        # An explicit HEAVY_BIN falls back to subprocess.
        fake_bin = self.base / "fake-heavy.py"
        fake_bin.write_text('import json\nprint(json.dumps({"max": 99, "slots": [], "cores": 4, '
                            '"lane_budget": 11, "load": [0.1, 0.1, 0.1]}))\n')
        with mock.patch.dict(os.environ, {**clean_env, **constants({"mux_lane.api.HEAVY_BIN": str(fake_bin)},
                                                                   clean_env)}, clear=True):
            override = lane_api.heavy_report()
        self.assertEqual(override, {"max": 99, "slots": [], "cores": 4, "lane_budget": 11, "load": [0.1, 0.1, 0.1]})

    def test_a_slot_record_with_an_out_of_range_pid_is_not_busy(self) -> None:
        # os.kill raises OverflowError on a pid beyond the C int range: alive() says not alive, so status, the
        # in-process heavy_report() and both CLIs still report; any other in-process failure degrades to None.
        for lib in (str(ROOT / "tools/mux/lib"),):
            if lib not in sys.path:
                sys.path.insert(0, lib)
        import mux_heavy
        from mux_lane import api as lane_api

        self.dir.mkdir(parents=True)
        (self.dir / "slot-1.json").write_text(json.dumps({"pid": 10**30, "command": "x", "started": 0}))
        self.assertFalse(mux_heavy.alive(10**30))
        with mock.patch.dict(os.environ, self.env, clear=True):
            report = lane_api.heavy_report()
            assert report is not None
            self.assertEqual([(row["slot"], row["busy"]) for row in report["slots"]], [(1, False)])
            with mock.patch.object(mux_heavy, "status_report", side_effect=RuntimeError("boom")):
                self.assertIsNone(lane_api.heavy_report())
        for tool in (TOOL,):
            result = self.run_tool("status", "--json", tool=tool)
            self.assertEqual(result.returncode, 0, (tool.name, result.stderr))
            self.assertFalse(json.loads(result.stdout)["slots"][0]["busy"])

    def test_installed_lane_heavy_works(self) -> None:
        # Bootstrap installs mux_heavy.py in ~/.local/lib/mux; the installed lane-heavy holds slots and writes no bytecode.
        import bytecode_snapshot
        from bootstrap import BootstrapApp, load_manifest

        home = self.base / "installed-home"
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=load_manifest(ROOT / "installer/manifest.toml"),
                           dry_run=False)
        with mock.patch.object(app.runner, "run"), contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["mux", "herdr"], dependencies=[], skip_dependency_install=True,
                              deps_only=False)
        self.assertTrue((home / ".local/lib/mux/mux_heavy.py").is_file())
        for cache in list((home / ".local/lib/mux").rglob("__pycache__")):  # the install's: every import misses
            shutil.rmtree(cache)
        before = bytecode_snapshot.snapshot(home / ".local/lib/mux")
        installed_lane = home / ".local/bin/lane-heavy"
        self.assertTrue(os.access(installed_lane, os.X_OK), installed_lane)
        done = self.run_tool("true", tool=installed_lane)
        self.assertEqual(done.returncode, 0, done.stderr)
        holder = self.hold(tool=installed_lane)
        self.assertEqual(self.run_tool("--wait-min", "0", "true", tool=installed_lane).returncode, 75)
        (self.base / "release").touch()
        holder.wait(timeout=10)
        self.assertEqual(bytecode_snapshot.written(before, home / ".local/lib/mux"), [])

    def test_status_only_observes(self) -> None:
        # A stale slot record and a stale waiting marker (their processes were SIGKILLed before cleanup), a
        # live waiter's marker, and a lock someone else holds without a record yet: status takes no lock and
        # removes nothing, and reports the stale entries as stale.
        self.dir.mkdir(mode=0o700)
        (self.dir / "waiting").mkdir(mode=0o700)
        gone = dead_pid()
        stale_slot = self.dir / "slot-1.json"
        stale_slot.write_text(json.dumps({"pid": gone, "command": "killed", "started": time.time() - 5}))
        above = self.dir / "slot-3.json"  # recorded under a larger LANE_HEAVY_MAX
        above.write_text(json.dumps({"pid": gone, "command": "killed too", "started": time.time()}))
        stale_marker = self.dir / "waiting" / f"{gone}.json"
        stale_marker.write_text(json.dumps({"pid": gone, "command": "gave up", "started": time.time()}))
        live_marker = self.dir / "waiting" / f"{os.getpid()}.json"
        live_marker.write_text(json.dumps({"pid": os.getpid(), "command": "waits", "started": time.time()}))
        before = sorted(path.name for path in self.dir.rglob("*"))
        report = self.status()
        self.assertEqual([(row["slot"], row["busy"], row.get("stale", False)) for row in report["slots"]],
                         [(1, False, True), (3, False, True)])
        self.assertEqual([row["command"] for row in report["waiting"]], ["waits"])
        self.assertEqual([row["command"] for row in report["stale_waiting"]], ["gave up"])
        text = self.run_tool("status").stdout
        self.assertIn("slots: 0/1 busy", text)
        self.assertIn(f"slot 1  free (stale record of exited pid {gone}", text)
        self.assertIn("stale: 1 waiting marker(s) of exited processes", text)
        self.assertEqual(sorted(path.name for path in self.dir.rglob("*")), before)  # nothing removed or created
        # In-process: no flock, no unlink, whatever status finds.
        module = load_tool()
        output = io.StringIO()
        with (mock.patch.dict(os.environ, {"LANE_HEAVY_DIR": str(self.dir), "LANE_HEAVY_MAX": "1",
                                           **constants({"mux_heavy.CPU_SAMPLE_S": 0})}),
              mock.patch.object(module, "cpu_sample", side_effect=AssertionError("status sampled this machine's CPU")),
              mock.patch.object(module.fcntl, "flock", side_effect=AssertionError("status took a lock")),
              mock.patch.object(module.os, "unlink", side_effect=AssertionError("status removed a file")),
              mock.patch.object(Path, "unlink", side_effect=AssertionError("status removed a file")),
              contextlib.redirect_stdout(output)):
            self.assertEqual(module.status(True), 0)
        self.assertEqual(json.loads(output.getvalue())["stale_waiting"][0]["pid"], gone)
        # The owners clean up: the slot's next holder replaces (then removes) its record, and the next command
        # that waits removes dead markers but not live ones.
        self.assertEqual(self.run_tool("true").returncode, 0)
        self.assertFalse(stale_slot.exists())
        self.hold()
        self.assertEqual(self.run_tool("--wait-min", "0.005", "true").returncode, 75)
        self.assertFalse(stale_marker.exists())
        self.assertTrue(live_marker.exists())

    def test_status_lists_live_waiters_oldest_first(self) -> None:
        # #234: without FIFO tickets status still orders the waiters by their start (JSON and text), whatever order
        # the directory lists their markers in.
        (self.dir / "waiting").mkdir(parents=True, mode=0o700)
        sleepers = [subprocess.Popen(["sleep", "30"]) for _ in range(3)]
        self.addCleanup(lambda: [(sleeper.kill(), sleeper.wait()) for sleeper in sleepers])
        now = time.time()
        for sleeper, name, age in zip(sleepers, ("middle", "oldest", "newest"), (20, 30, 10), strict=True):
            (self.dir / "waiting" / f"{sleeper.pid}.json").write_text(
                json.dumps({"pid": sleeper.pid, "command": name, "started": now - age}))
        order = ["oldest", "middle", "newest"]
        self.assertEqual([row["command"] for row in self.status()["waiting"]], order)
        text = self.run_tool("status").stdout
        self.assertIn("waiting: 3", text)
        lines = text.splitlines()
        listed = lines[lines.index("waiting: 3") + 1:][:3]
        self.assertEqual([line.rsplit("  ", 1)[-1] for line in listed], order, text)

    def test_term_or_hup_while_waiting_removes_the_marker_and_dies_of_it(self) -> None:
        # #234: a waiter stopped by TERM or HUP leaves no waiting marker behind (only SIGKILL does), and dies of
        # the signal as before.
        holder = self.hold()
        for signum in (signal.SIGTERM, signal.SIGHUP):
            with self.subTest(signal=signum.name):
                waiter = subprocess.Popen([sys.executable, str(TOOL), "echo", "never"], env=self.env, cwd=self.base,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                self.holders.append(waiter)
                marker = self.dir / "waiting" / f"{waiter.pid}.json"
                deadline = time.monotonic() + 10
                while not marker.exists() and time.monotonic() < deadline:
                    time.sleep(0.02)
                self.assertTrue(marker.exists())
                waiter.send_signal(signum)
                out, _err = waiter.communicate(timeout=10)
                self.assertEqual((waiter.returncode, out), (-signum, ""))
                self.assertFalse(marker.exists())
                self.assertEqual(self.status()["stale_waiting"], [])
        self.assertIsNone(holder.poll())

    def test_a_waiter_that_ignores_hup_keeps_waiting(self) -> None:
        # Under nohup (HUP ignored) a hangup does not end the wait: the waiter runs its command once a slot frees.
        self.hold()
        waiter = subprocess.Popen(["sh", "-c", 'trap "" HUP; exec "$@"', "sh", sys.executable, str(TOOL), "echo",
                                   "kept"], env=self.env, cwd=self.base, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True)
        self.holders.append(waiter)
        marker = self.dir / "waiting" / f"{waiter.pid}.json"
        deadline = time.monotonic() + 10
        while not marker.exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        waiter.send_signal(signal.SIGHUP)
        time.sleep(0.3)
        self.assertIsNone(waiter.poll())
        self.assertTrue(marker.exists())
        (self.base / "release").touch()
        out, err = waiter.communicate(timeout=10)
        self.assertEqual((waiter.returncode, out), (0, "kept\n"), err)
        self.assertFalse(marker.exists())

    def test_every_run_removes_the_markers_of_dead_waiters(self) -> None:
        # #234: a run that takes a free slot at once also removes a SIGKILLed waiter's marker, so an idle machine's
        # status shows no stale waiter; a live waiter's marker stays.
        (self.dir / "waiting").mkdir(parents=True, mode=0o700)
        gone = dead_pid()
        dead = self.dir / "waiting" / f"{gone}.json"
        dead.write_text(json.dumps({"pid": gone, "command": "killed", "started": time.time()}))
        live = self.dir / "waiting" / f"{os.getpid()}.json"
        live.write_text(json.dumps({"pid": os.getpid(), "command": "waits", "started": time.time()}))
        self.assertEqual(self.run_tool("--wait-min", "0", "true").returncode, 0)
        self.assertFalse(dead.exists())
        self.assertTrue(live.exists())
        self.assertEqual(self.status()["stale_waiting"], [])

    def test_a_waiter_takes_whichever_of_two_busy_slots_frees(self) -> None:
        # Two slots, both busy: the waiter runs in the one whose holder ends, while the other holder keeps its own.
        release_one, release_two = self.base / "release-1", self.base / "release-2"

        def holding(release: Path) -> tuple[str, ...]:
            return (sys.executable, "-c", "import os, time\nend = time.time() + 30\n"
                    f"while not os.path.exists({str(release)!r}) and time.time() < end: time.sleep(0.05)")

        first = self.hold(*holding(release_one), LANE_HEAVY_MAX="2")
        second = self.hold(*holding(release_two), LANE_HEAVY_MAX="2")
        slot_of = {row["pid"]: row["slot"] for row in self.status(LANE_HEAVY_MAX="2")["slots"]}
        waiter = subprocess.Popen([sys.executable, str(TOOL), sys.executable, "-c",
                                   "import os; print(os.environ['LANE_HEAVY_SLOT'])"],
                                  env={**self.env, "LANE_HEAVY_MAX": "2"}, cwd=self.base, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True)
        self.holders.append(waiter)
        deadline = time.monotonic() + 10
        while not self.status(LANE_HEAVY_MAX="2")["waiting"] and time.monotonic() < deadline:
            time.sleep(0.05)
        release_two.touch()
        second.wait(timeout=10)
        out, err = waiter.communicate(timeout=10)
        self.assertEqual((waiter.returncode, out), (0, f"{slot_of[second.pid]}\n"), err)
        self.assertIsNone(first.poll())
        release_one.touch()

    def test_a_held_lock_without_a_record_is_not_probed(self) -> None:
        # Status used to try each lock; now a lock taken a moment before its record is written reads as free,
        # and status does not get in the way of the process taking it.
        self.dir.mkdir(mode=0o700)
        module = load_tool()
        with mock.patch.dict(os.environ, {"LANE_HEAVY_DIR": str(self.dir)}):
            fd = module.try_lock(self.dir / "slot-1.lock")
            self.assertIsNotNone(fd)
            try:
                self.assertEqual([(row["slot"], row["busy"]) for row in self.status()["slots"]], [(1, False)])
            finally:
                os.close(fd)


class HeavyLabelTests(unittest.TestCase):
    """Moved from test_lane_heavy_fifo.py (#106) when the FIFO queue retired (#234): lane and project labels of slots
    and waiters, the LANE_HEAVY_THREADS hint and the zero-wait probe; a clean environment of the test's own."""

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
            **constants({"mux_heavy.POLL_S": 0.05}),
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
        """Start a lane-heavy waiter and wait until its marker file is present in the waiting directory."""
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
        self.fail(f"waiter {label} (pid {proc.pid}) never appeared among the waiters: {self.status()['waiting']!r}")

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
        (self.state_home / "lane" / "rex-waiter/.meta").mkdir(parents=True)
        (self.state_home / "lane" / "rex-waiter/.meta/lane.json").write_text(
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
        """A --wait-min 0 probe never creates a waiting marker or calls Herdr queued metadata, and another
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
        self.assertEqual(tickets_during_probe0, [], f"--wait-min 0 created a waiting marker: {tickets_during_probe0}")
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
        """On Rex, neither --wait-min 0 nor a WAIT_MIN of 0 emits OSC 7501 queued notices or creates a
        waiting marker."""
        waiting_dir = self.dir / "waiting"
        release_rex = self.base / "release-rex"
        holder_rex = self.hold(release_file=release_rex)
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        rex_env = {"REX_BLOCK": "block:01-zero", "MUX_NOTICE_TTY": os.ttyname(slave)}
        try:
            probe_flag = self.run_tool("--wait-min", "0", "--", "true", **rex_env)
            probe_env = self.run_tool("--", "true", **constants({"mux_heavy.WAIT_MIN": 0}, self.env), **rex_env)
        finally:
            release_rex.touch()
            holder_rex.wait(timeout=10)

        self.assertEqual(probe_flag.returncode, 75, probe_flag.stderr)
        self.assertEqual(probe_env.returncode, 75, probe_env.stderr)
        written = b""
        while select.select([master], [], [], 0.2)[0]:
            written += os.read(master, 4096)
        self.assertEqual(written, b"", f"--wait-min 0 wrote Rex OSC 7501 queued notice: {written!r}")
        self.assertFalse(waiting_dir.exists(), "--wait-min 0 / WAIT_MIN 0 created waiting directory")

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


class HermeticGuardTests(unittest.TestCase):
    """No test may use the real, shared slot directory /tmp/lane-heavy-<uid>."""

    def test_the_gate_runs_every_test_with_its_own_slot_directory(self) -> None:
        from loomatic_testkit.environment import hermetic_env

        env = hermetic_env({"LANE_HEAVY_DIR": "/shared/heavy", "LANE_HEAVY_SLOT": "1", "PATH": "/bin"})
        self.assertEqual(env, {"PATH": "/bin"})
        # Every pytest run (a unit workflow's, a lane's, the nightly's) gets that environment from the test kit's
        # plugin, which then points LANE_HEAVY_DIR inside the run's temporary home.
        self.assertIn("hermetic_env(", (ROOT / "tests/testkit/src/loomatic_testkit/plugin.py").read_text())
        self.assertEqual(os.environ["LANE_HEAVY_DIR"], str(Path(os.environ["LOOMATIC_TEST_HOME"]) / "lane-heavy"))

    def test_every_test_that_runs_the_real_tool_sets_a_directory(self) -> None:
        # A test that runs the repository's lane-heavy with an environment of its own must also set LANE_HEAVY_DIR
        # (one built without it would reach the real slots; the test kit sets the run's only in the environment it
        # gives). Only a path that resolves the executable counts; a bare source path used as data (a registry map)
        # does not.
        runs_tool = re.compile(r'with_name\("lane-heavy"\)|/\s*"tools/mux/bin/lane-heavy"')
        tests = [*(ROOT / "tests").glob("**/test_*.py"), *(ROOT / "installer/tests").glob("test_*.py"),
                 *(ROOT / "tools").glob("*/tests/**/test_*.py"), *(ROOT / "pi-packages").glob("*/test/test_*.py")]
        users = [path for path in sorted(tests) if runs_tool.search(path.read_text())]
        self.assertIn(Path(__file__).resolve(), users)
        missing = [path.name for path in users if "LANE_HEAVY_DIR" not in path.read_text()]
        self.assertEqual(missing, [])


# /proc/stat's aggregate line, 1 s apart: user nice system idle iowait irq softirq steal guest guest_nice. Guest time is
# already in user and nice, so the 50 guest ticks of the second read must not count twice.
PROC_STAT_BEFORE = """cpu  1000 100 500 8000 400 0 50 0 0 0
cpu0 500 50 250 4000 200 0 25 0 0 0
intr 12345
"""
PROC_STAT_AFTER = """cpu  1400 100 700 8200 500 0 100 0 50 0
cpu0 700 50 350 4100 250 0 50 0 25 0
"""
# `iostat -n 0 -c 2 -w 1` on macOS: the first row since boot, the second over the window.
IOSTAT_TEXT = """      cpu    load average
 us sy id   1m   5m   15m
  6  5 89  2.09 2.46 2.43
 96  3  1  2.09 2.46 2.43
"""


class CpuSampleTests(unittest.TestCase):
    """The measured CPU use status shows (lane start does not read it, #234): the parsers on fixture text and
    status_report with an injected sampler (never this machine's real CPU or load)."""

    def setUp(self) -> None:
        self.module = load_tool()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        caller = {key: value for key, value in os.environ.items() if not key.startswith("LANE_HEAVY_")}
        self.env = {**caller, "LANE_HEAVY_DIR": str(Path(self.tmp.name) / "heavy")}

    def report(self, sampler, **overrides: float) -> dict:
        """status_report with the injected sampler, the module constants `overrides` ("CPU_SAMPLE_S": 2) set."""
        seam = constants({f"mux_heavy.{name}": value for name, value in overrides.items()}) if overrides else {}
        with mock.patch.dict(os.environ, {**self.env, **seam}, clear=True):
            return self.module.status_report(cpu=True, sampler=sampler)

    def test_proc_stat_busy_is_the_total_minus_idle_and_iowait(self) -> None:
        # Deltas: user 400, system 200, idle 200, iowait 100, softirq 50 (guest 50 already in user): total 950, of
        # which idle and iowait 300, so 650 busy; counting guest again would give 700 of 1000.
        busy = self.module.proc_stat_busy(PROC_STAT_BEFORE, PROC_STAT_AFTER)
        self.assertAlmostEqual(busy, 100.0 * 650 / 950)
        self.assertIsNone(self.module.proc_stat_busy("intr 1\n", PROC_STAT_AFTER))
        self.assertIsNone(self.module.proc_stat_busy(PROC_STAT_AFTER, PROC_STAT_AFTER))  # no time passed

    def test_iostat_busy_reads_the_window_row_not_the_since_boot_row(self) -> None:
        self.assertEqual(self.module.iostat_busy(IOSTAT_TEXT), 99.0)
        one_row = "\n".join(IOSTAT_TEXT.splitlines()[:3])
        self.assertIsNone(self.module.iostat_busy(one_row))  # only the since-boot figure
        self.assertIsNone(self.module.iostat_busy("iostat: no such option\n"))
        self.assertIsNone(self.module.iostat_busy(IOSTAT_TEXT.replace(" 96  3  1 ", " 96  3  x ")))

    def test_status_report_carries_the_injected_sample(self) -> None:
        windows: list[float] = []
        report = self.report(lambda window: (windows.append(window), (42.04, None))[1])
        self.assertEqual(windows, [1.0])
        self.assertEqual(report["cpu_busy_pct"], 42.0)
        self.assertNotIn("cpu_note", report)
        self.assertEqual(len(report["load"]), 3)  # the load average stays reported
        tuned = self.report(lambda window: (windows.append(window), (5.0, None))[1], CPU_SAMPLE_S=2)
        self.assertEqual((windows[-1], tuned["cpu_sample_s"]), (2.0, 2.0))

    def test_a_failed_or_disabled_sample_reports_none_with_a_note(self) -> None:
        failed = self.report(lambda window: (None, "sampling failed: boom"))
        self.assertIsNone(failed["cpu_busy_pct"])
        self.assertEqual(failed["cpu_note"], "sampling failed: boom")
        called: list[float] = []
        off = self.report(lambda window: (called.append(window), (1.0, None))[1], CPU_SAMPLE_S=0)
        self.assertEqual((called, off["cpu_busy_pct"]), ([], None))
        self.assertEqual(off["cpu_note"], "sampling off")

    def test_status_text_and_json_report_the_cpu_as_information_only(self) -> None:
        env = {**self.env, **constants({"mux_heavy.CPU_SAMPLE_S": 0})}
        shown = subprocess.run([sys.executable, str(TOOL), "status", "--json"], env=env, capture_output=True,
                               text=True, timeout=30)
        report = json.loads(shown.stdout)
        self.assertIn("cpu_busy_pct", report)
        self.assertIn("load", report)
        text = subprocess.run([sys.executable, str(TOOL), "status"], env=env, capture_output=True, text=True,
                              timeout=30).stdout
        self.assertIn("cpu: not sampled (sampling off) (shown only: lane start does "
                      "not read the load or the CPU)", text)
        with mock.patch.dict(os.environ, self.env, clear=True), contextlib.redirect_stdout(io.StringIO()) as out, \
                mock.patch.object(self.module, "cpu_sample", lambda window: (95.0, None)), \
                mock.patch.object(self.module, "live_count", lambda: None):
            self.module.status(False)
        self.assertIn("cpu: 95% busy (1 s sample) (shown only: lane start does not read the load or the CPU)",
                      out.getvalue())
        self.assertNotIn("open no new lane", out.getvalue())


if __name__ == "__main__":
    unittest.main()
