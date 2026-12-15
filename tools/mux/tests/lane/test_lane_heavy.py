#!/usr/bin/env python3
"""lane-heavy slots, waits, pass-through and the read-only Spotlight check; temporary LANE_HEAVY_DIR, fake mdutil/df."""
from __future__ import annotations

import contextlib
import importlib.machinery
import importlib.util
import io
import base64
import json
import os
import re
import select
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
                    "FAKE_SPOTLIGHT": "Indexing disabled.", "LANE_HEAVY_POLL_S": "0.05",
                    "LANE_HEAVY_MAX": "1", "HERDR_PANE_ID": "w1:p7", "LANE_HEAVY_CPU_SAMPLE_S": "0"}
        # LANE_HEAVY_CPU_SAMPLE_S=0: `status` never samples this machine's CPU (CpuSampleTests inject a sampler).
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
        self.assertIn("LANE_HEAVY_WAIT_MIN", result.stderr)
        # The environment default applies too, and 0 tries once.
        self.assertEqual(self.run_tool("touch", str(marker), LANE_HEAVY_WAIT_MIN="0").returncode, 75)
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
                os.environ.pop("LANE_HEAVY_DIR_REQUIRED", None)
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
        env.update({"LANE_HEAVY_DIR": str(self.dir), "LANE_HEAVY_MAX": "1", "LANE_HEAVY_POLL_S": "0.02"})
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

    def test_heavy_report_runs_in_process_unless_lane_heavy_bin_is_set(self) -> None:
        # 2.8: mux_lane.api.heavy_report() runs mux_heavy.status_report() in-process with 0 subprocesses,
        # and falls back to subprocess only when LANE_HEAVY_BIN is explicitly set.
        for lib in (str(ROOT / "tools/mux/lib"),):
            if lib not in sys.path:
                sys.path.insert(0, lib)
        from mux_lane import api as lane_api

        clean_env = {**self.env, "LANE_HEAVY_MAX": "3", "LANE_HEAVY_LANE_BUDGET": "7"}
        clean_env.pop("LANE_HEAVY_BIN", None)
        with (mock.patch.dict(os.environ, clean_env, clear=True),
              mock.patch("subprocess.run", side_effect=AssertionError("heavy_report spawned a subprocess")),
              mock.patch("subprocess.Popen", side_effect=AssertionError("heavy_report spawned a subprocess"))):
            report = lane_api.heavy_report()
        self.assertIsNotNone(report)
        assert report is not None
        self.assertEqual((report["dir"], report["max"], report["lane_budget"], report["lane_budget_source"],
                          report["spotlight"]),
                         (str(self.dir), 3, 7, "LANE_HEAVY_LANE_BUDGET", None))
        # LANE_HEAVY_DIR_REQUIRED without LANE_HEAVY_DIR returns None in-process without touching DEFAULT_DIR.
        req_env = {k: v for k, v in clean_env.items() if k != "LANE_HEAVY_DIR"} | {"LANE_HEAVY_DIR_REQUIRED": "1"}
        with (mock.patch.dict(os.environ, req_env, clear=True),
              mock.patch("subprocess.run", side_effect=AssertionError("heavy_report spawned a subprocess"))):
            self.assertIsNone(lane_api.heavy_report())
        # Explicit LANE_HEAVY_BIN falls back to subprocess.
        fake_bin = self.base / "fake-heavy.py"
        fake_bin.write_text('import json\nprint(json.dumps({"max": 99, "slots": [], "cores": 4, '
                            '"lane_budget": 11, "load": [0.1, 0.1, 0.1]}))\n')
        with mock.patch.dict(os.environ, {**clean_env, "LANE_HEAVY_BIN": str(fake_bin)}, clear=True):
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
        env = {key: value for key, value in self.env.items() if key != "LANE_HEAVY_BIN"}
        with mock.patch.dict(os.environ, env, clear=True):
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
        scripts_dir = str(ROOT / "scripts")
        if scripts_dir not in sys.path:
            sys.path.insert(0, scripts_dir)
        import bytecode_snapshot
        from bootstrap import BootstrapApp, load_manifest

        home = self.base / "installed-home"
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=load_manifest(ROOT / "config/bootstrap.toml"),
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
        with (mock.patch.dict(os.environ, {"LANE_HEAVY_DIR": str(self.dir), "LANE_HEAVY_MAX": "1"}),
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


class HermeticGuardTests(unittest.TestCase):
    """No test may use the real, shared slot directory /tmp/lane-heavy-<uid>."""

    def test_the_required_flag_refuses_the_default_directory(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            marker = Path(raw) / "ran"
            # No caller directory or slot.
            env = {key: value for key, value in os.environ.items()
                   if key not in ("LANE_HEAVY_DIR", "LANE_HEAVY_SLOT")} | {"LANE_HEAVY_DIR_REQUIRED": "1"}
            for tool in (TOOL,):
                for args in (("status", "--json"), ("status",), ("touch", str(marker))):
                    result = subprocess.run([sys.executable, str(tool), *args], env=env, cwd=raw, capture_output=True,
                                            text=True, timeout=30)
                    self.assertEqual(result.returncode, 2, (tool.name, result.stderr))
                    self.assertIn(f"refusing the shared default {DEFAULT_DIR}", result.stderr)
            self.assertFalse(marker.exists())
            explicit = subprocess.run([sys.executable, str(TOOL), "touch", str(marker)], cwd=raw, timeout=30,
                                      env=env | {"LANE_HEAVY_DIR": str(Path(raw) / "heavy")})
            self.assertEqual(explicit.returncode, 0)
            self.assertTrue(marker.exists())

    def test_the_gate_runs_every_test_with_the_guard(self) -> None:
        sys.path.insert(0, str(ROOT / "scripts"))
        import check_all

        env = check_all.hermetic_env({"LANE_HEAVY_DIR": "/shared/heavy", "LANE_HEAVY_DIR_REQUIRED": "", "PATH": "/bin"})
        self.assertEqual(env, {"PATH": "/bin", "LANE_HEAVY_DIR_REQUIRED": "1", "LANE_HEAVY_CPU_SAMPLE_S": "0"})
        source = (ROOT / "scripts/check_all.py").read_text()
        self.assertIn("pytest_suite(args.jobs, args.pytest_args, hermetic_env(env)", source)
        # A bare `pytest` run gets the same environment from the test kit's plugin.
        self.assertIn("hermetic_env(", (ROOT / "tests/testkit/src/loomatic_testkit/plugin.py").read_text())

    def test_every_test_that_runs_the_real_tool_sets_a_directory(self) -> None:
        # A test that runs the repository's lane-heavy must also set LANE_HEAVY_DIR; the gate's guard then
        # catches a call that slips through without it (lane swallows a failing status). Only a path that
        # resolves the executable counts; a bare source path used as data (check_all's registry map) does not.
        runs_tool = re.compile(r'with_name\("lane-heavy"\)|/\s*"tools/mux/bin/lane-heavy"')
        tests = [*(ROOT / "scripts").glob("test_*.py"), *(ROOT / "tools").glob("*/tests/**/test_*.py")]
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
    """The measured CPU use lane start admits on: the parsers on fixture text and status_report with an injected
    sampler (never this machine's real CPU or load)."""

    def setUp(self) -> None:
        self.module = load_tool()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        caller = {key: value for key, value in os.environ.items() if not key.startswith("LANE_HEAVY_")}
        self.env = {**caller, "LANE_HEAVY_DIR": str(Path(self.tmp.name) / "heavy")}

    def report(self, sampler, **settings: str) -> dict:
        with mock.patch.dict(os.environ, {**self.env, **settings}, clear=True):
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

    def test_status_report_carries_the_injected_sample_and_the_thresholds(self) -> None:
        windows: list[float] = []
        report = self.report(lambda window: (windows.append(window), (42.04, None))[1])
        self.assertEqual(windows, [1.0])
        self.assertEqual((report["cpu_busy_pct"], report["cpu_max_pct"], report["load_rise_pct"]), (42.0, 90.0, 10.0))
        self.assertNotIn("cpu_note", report)
        self.assertEqual(len(report["load"]), 3)  # the load average stays reported
        tuned = self.report(lambda window: (windows.append(window), (5.0, None))[1], LANE_HEAVY_CPU_SAMPLE_S="2",
                            LANE_HEAVY_MAX_CPU_PCT="75", LANE_HEAVY_LOAD_RISE_PCT="25")
        self.assertEqual((windows[-1], tuned["cpu_max_pct"], tuned["load_rise_pct"]), (2.0, 75.0, 25.0))

    def test_a_failed_disabled_or_misconfigured_sample_reports_none_with_a_note(self) -> None:
        failed = self.report(lambda window: (None, "sampling failed: boom"))
        self.assertIsNone(failed["cpu_busy_pct"])
        self.assertEqual(failed["cpu_note"], "sampling failed: boom")
        called: list[float] = []
        off = self.report(lambda window: (called.append(window), (1.0, None))[1], LANE_HEAVY_CPU_SAMPLE_S="0")
        self.assertEqual((called, off["cpu_busy_pct"]), ([], None))
        self.assertIn("LANE_HEAVY_CPU_SAMPLE_S=0: sampling off", off["cpu_note"])
        bad = self.report(lambda window: (3.0, None), LANE_HEAVY_MAX_CPU_PCT="lots", LANE_HEAVY_CPU_SAMPLE_S="99")
        self.assertEqual((bad["cpu_busy_pct"], bad["cpu_max_pct"], bad["cpu_sample_s"]), (3.0, 90.0, 1.0))
        self.assertIn("LANE_HEAVY_MAX_CPU_PCT='lots' is not a number; using 90", bad["cpu_note"])
        self.assertIn("LANE_HEAVY_CPU_SAMPLE_S=99 is above 10; using 1", bad["cpu_note"])
        for raw in ("nan", "inf", "-nan"):
            with self.subTest(raw=raw):
                odd = self.report(lambda window: (3.0, None), LANE_HEAVY_MAX_CPU_PCT=raw,
                                  LANE_HEAVY_LOAD_RISE_PCT=raw, LANE_HEAVY_CPU_SAMPLE_S=raw)
                self.assertEqual((odd["cpu_max_pct"], odd["load_rise_pct"], odd["cpu_sample_s"]), (90.0, 10.0, 1.0))
                self.assertIn(f"LANE_HEAVY_MAX_CPU_PCT={raw!r} is not a finite number; using 90", odd["cpu_note"])

    def test_load_verdict_names_the_signal_that_refuses(self) -> None:
        verdict = self.module.load_verdict
        base = {"cores": 8, "cpu_sample_s": 1.0, "cpu_max_pct": 90.0, "load_rise_pct": 10.0}
        self.assertEqual(verdict({**base, "load": [0.5, 0.5, 0.5], "cpu_busy_pct": 90.0})[1],
                         ["measured CPU 90% busy is at or above 90%"])
        self.assertEqual(verdict({**base, "load": [12.0, 8.0, 6.0], "cpu_busy_pct": 40.0})[1],
                         ["load 12.0 is above 8 cores and rising (5-min 8.0, rising)"])
        text, over, fallback = verdict({**base, "load": [12.0, 14.0, 9.0], "cpu_busy_pct": 40.0})
        self.assertEqual((text, over, fallback),
                         ("CPU 40% busy (1 s sample), load 12.0 on 8 cores (5-min 14.0, not rising)", [], None))
        text, over, fallback = verdict({"cores": 8, "load": [9.5, 20.0, 20.0], "cpu_busy_pct": None,
                                        "cpu_note": "sampling failed: boom"})
        self.assertEqual((text, over), ("9.5 on 8 cores", ["load 9.5 is above 8 cores"]))
        self.assertEqual(fallback, "CPU not sampled (sampling failed: boom): the load-average rule")

    def test_status_text_and_json_report_the_cpu_and_the_rule(self) -> None:
        env = {**self.env, "LANE_HEAVY_CPU_SAMPLE_S": "0"}
        shown = subprocess.run([sys.executable, str(TOOL), "status", "--json"], env=env, capture_output=True,
                               text=True, timeout=30)
        report = json.loads(shown.stdout)
        self.assertIn("cpu_busy_pct", report)
        self.assertIn("load", report)
        text = subprocess.run([sys.executable, str(TOOL), "status"], env=env, capture_output=True, text=True,
                              timeout=30).stdout
        self.assertIn("cpu: not sampled (LANE_HEAVY_CPU_SAMPLE_S=0: sampling off); lane start uses the "
                      "load-average rule", text)
        with mock.patch.dict(os.environ, self.env, clear=True), contextlib.redirect_stdout(io.StringIO()) as out, \
                mock.patch.object(self.module, "cpu_sample", lambda window: (95.0, None)), \
                mock.patch.object(self.module, "live_count", lambda: None):
            self.module.status(False)
        self.assertIn("cpu: 95% busy (1 s sample); lane start refuses at 90% busy", out.getvalue())
        self.assertIn("open no new lane: measured CPU 95% busy is at or above 90%", out.getvalue())


if __name__ == "__main__":
    unittest.main()
