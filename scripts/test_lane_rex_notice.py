#!/usr/bin/env python3
"""Rex notices: the terminal notice of a lane's outcome, through a pty."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402
from test_lane_rex import LaneRexTestCase, ROOT  # noqa: E402


# A process with a controlling terminal (pty.fork: a Rex block's program, a harness) runs a command as its shell tool
# does: TOOL "pipe", in a new session with no terminal (Claude Code, Pi); TOOL "pty", in a pty of its own (agy,
# Codex's unified_exec). The command's notice must reach the block's terminal, never the tool's pty. With REMEMBER,
# the command remembers the terminal, hands it to a grandchild in its own session and exits, as a detached wait does:
# the grandchild (no terminal ancestor left) sends the notice, while the block's program (the anchor) still runs.
# The caller runs on a Rex terminal (REX_BLOCK); the fake rex on PATH answers `block call process` with ANSWER, where
# the block's program writes {"child": {"pid": <its pid>}} first (the fake may fail instead, or name another pid).
# Printed: the bytes the block's terminal got, as hex; the tool pty's are in DONE.tool.
PTY_PROBE = r"""
import os, pty, select, subprocess, sys, time
LIB, TEXT, REMEMBER, DONE, TOOL, ANSWER = sys.argv[1:7]
NOTICE = ("import sys; sys.path.insert(0, %r); import mux_shared; "
          "sys.exit(0 if mux_shared.terminal_notice(%r) else 3)" % (LIB, TEXT))
DETACH = ("import os, subprocess, sys; sys.path.insert(0, %r); import mux_shared; mux_shared.remember_terminal(); "
          "subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(0.3); ' + %r + '; '], "
          "start_new_session=True, stdin=subprocess.DEVNULL, stdout=open(%r, 'w'), stderr=subprocess.STDOUT)"
          % (LIB, NOTICE.replace("sys.exit(0 if", "print('sent' if").replace("else 3)", "else 'not sent')"), DONE))


def drain(master, pid):
    data = b""
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        ready, _, _ = select.select([master], [], [], 0.2)
        if ready:
            try:
                chunk = os.read(master, 4096)
            except OSError:
                break
            if not chunk:
                break
            data += chunk
        elif os.waitpid(pid, os.WNOHANG)[0]:
            break
    return data


pid, master = pty.fork()
if pid == 0:
    if not os.path.exists(ANSWER):
        with open(ANSWER, "w") as answer:
            answer.write('{"child": {"pid": %d}}' % os.getpid())
    inner = [sys.executable, "-B", "-c", DETACH if REMEMBER == "1" else NOTICE]
    if TOOL == "pty":
        tool, tool_master = pty.fork()
        if tool == 0:
            os.execv(sys.executable, inner)
        with open(DONE + ".tool", "w") as shown:
            shown.write(drain(tool_master, tool).hex())
        code = 0
    else:
        code = subprocess.run(inner, start_new_session=True, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL).returncode
    deadline = time.monotonic() + 20
    while REMEMBER == "1" and time.monotonic() < deadline:
        if os.path.exists(DONE):
            with open(DONE) as verdict:
                if verdict.read().strip() in {"sent", "not sent"}:
                    break
        time.sleep(0.05)
    os._exit(code)
print(drain(master, pid).hex())
"""
FAKE_PROBE_REX = """#!/bin/sh
echo "$*" >> "$PROBE_REX_ARGS"
[ -n "$PROBE_REX_FAIL" ] && exit 1
cat "$PROBE_REX_ANSWER"
"""


class RexNoticeTest(LaneRexTestCase):
    """A Rex lane notice is an OSC 9 notification on the caller's terminal, never an unread line in notices.jsonl:
    the retired lane guard's spool is gone, so nothing is spooled even with a leftover guard lock held."""

    def terminal(self) -> tuple[int, str]:
        """A pty standing for the caller's Rex block: its master (to read what was shown) and its slave's path."""
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        return master, os.ttyname(slave)

    def shown(self, master: int, timeout: float = 5) -> bytes:
        import select
        data = b""
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            ready, _, _ = select.select([master], [], [], 0.1)
            if not ready:
                if data:
                    break
                continue
            data += os.read(master, 4096)
        return data

    def hold_guard_lock(self) -> None:
        """A leftover lock of the retired lane guard (its exclusive flock on lane-guard/lock): it changes nothing."""
        import fcntl
        lock = self.state_home / "lane-guard/lock"
        lock.parent.mkdir(parents=True, exist_ok=True)
        handle = lock.open("a+")
        self.addCleanup(handle.close)
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        handle.write(json.dumps({"pid": os.getpid(), "block": "block:99-guard", "started": time.time()}))
        handle.flush()

    def test_a_checkpoint_is_an_osc9_notification_on_the_callers_terminal_and_is_not_spooled(self) -> None:
        record = self.start("lane-n")
        master, tty = self.terminal()
        noted = self.lane("checkpoint", "need a decision", REX_BLOCK=record["pane_id"], LOOMATIC_LANE="lane-n",
                          CLAUDE_CODE_SESSION_ID="lane-session", MUX_NOTICE_TTY=tty)
        self.assertEqual(noted.returncode, 0, noted.stderr)
        self.assertIn(b"\x1b]9;Lane lane-n: checkpoint: need a decision\x07", self.shown(master))
        self.assertIn("notice: Lane lane-n: checkpoint: need a decision", noted.stderr)
        self.assertFalse((self.lanes / "notices.jsonl").exists())

    def test_with_no_terminal_nothing_is_spooled_even_with_a_leftover_guard_lock(self) -> None:
        record = self.start("lane-g")
        env = {"REX_BLOCK": record["pane_id"], "LOOMATIC_LANE": "lane-g", "CLAUDE_CODE_SESSION_ID": "lane-session"}
        alone = self.lane("checkpoint", "nobody reads a spool", MUX_NOTICE_TTY="none", **env)
        self.assertEqual(alone.returncode, 0, alone.stderr)
        self.assertIn("notice: Lane lane-g: checkpoint: nobody reads a spool", alone.stderr)
        self.assertFalse((self.lanes / "notices.jsonl").exists())
        gone = self.lane("checkpoint", "a vanished terminal", MUX_NOTICE_TTY=str(self.tmp / "no-such-tty"), **env)
        self.assertEqual(gone.returncode, 0, gone.stderr)
        self.assertFalse((self.lanes / "notices.jsonl").exists())
        self.hold_guard_lock()
        held = self.lane("checkpoint", "no guard relays this", MUX_NOTICE_TTY="none", **env)
        self.assertEqual(held.returncode, 0, held.stderr)
        self.assertIn("notice: Lane lane-g: checkpoint: no guard relays this", held.stderr)
        self.assertFalse((self.lanes / "notices.jsonl").exists())

    def test_a_notice_shown_on_the_terminal_is_not_spooled_even_with_a_leftover_guard_lock(self) -> None:
        record = self.start("lane-t")
        self.hold_guard_lock()
        master, tty = self.terminal()
        noted = self.lane("checkpoint", "once is enough", REX_BLOCK=record["pane_id"], LOOMATIC_LANE="lane-t",
                          CLAUDE_CODE_SESSION_ID="lane-session", MUX_NOTICE_TTY=tty)
        self.assertEqual(noted.returncode, 0, noted.stderr)
        self.assertIn(b"\x1b]9;Lane lane-t: checkpoint: once is enough\x07", self.shown(master))
        self.assertFalse((self.lanes / "notices.jsonl").exists())

    def test_a_codex_wake_that_fails_falls_back_to_the_callers_terminal(self) -> None:
        self.start("lane-cq")
        master, tty = self.terminal()
        rpath = self.tmp / "cq.md"
        (self.lanes / "lane-cq.sent").write_text(json.dumps({"v": 2, "time": time.time() - 5.0, "send": 1,
                                                             "file": str(rpath)}))
        rpath.write_text("RESULT: done\n")
        failing = self.tmp / "failing-codex-bin"
        failing.mkdir()
        (failing / "codex").write_text("#!/bin/sh\necho 'no app-server' >&2\nexit 1\n")
        (failing / "codex").chmod(0o755)
        res = self.lane("wait", "lane-cq", "--until-file", str(rpath), "--thread", "thread-cq", "--no-detach",
                        PATH=system_path(failing, self.bin), CLAUDE_CODE_SESSION_ID="", MUX_NOTICE_TTY=tty)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn(b"\x1b]9;Lane lane-cq needs its coordinator", self.shown(master))
        self.assertFalse((self.lanes / "notices.jsonl").exists())
        self.assertIn("fell back to a Rex notification", (self.lanes / "lane-cq.log").read_text())

    def test_an_osc9_notice_is_one_line_without_control_characters_and_bounded(self) -> None:
        shared = self.shared()
        self.assertEqual(shared.osc9("a\x1b]0;evil\x07 b\n c"), "\x1b]9;a ]0;evil  b c\x07")
        self.assertEqual(len(shared.osc9("x" * 1000)), len("\x1b]9;\x07") + 400)

    def test_an_osc9_notice_is_bounded_in_bytes_so_one_write_takes_it_whole(self) -> None:
        # 400 characters of multibyte text were up to 1,600 bytes.
        shared = self.shared()
        for text in ("\u00e9" * 1000, "\U0001f600" * 1000, "x" * 399 + "\u00e9" * 5):
            sequence = shared.osc9(text).encode()
            self.assertLessEqual(len(sequence), len(b"\x1b]9;\x07") + shared.NOTICE_MAX, text[:5])
            self.assertTrue(sequence.startswith(b"\x1b]9;") and sequence.endswith(b"...\x07"))
            sequence.decode()  # never cut inside a character

    def test_a_busy_terminal_gets_the_rest_of_the_sequence_never_half_of_it(self) -> None:
        # A short non-blocking write is finished, within NOTICE_WRITE_S.
        shared = self.shared()
        master, tty = self.terminal()
        writes: list[bytes] = []
        real_write = os.write

        def short_write(fd: int, data: bytes) -> int:
            if not writes:
                writes.append(data[:5])
                return real_write(fd, data[:5])
            if len(writes) == 1:
                writes.append(b"")
                raise BlockingIOError
            writes.append(data)
            return real_write(fd, data)

        with mock.patch.dict(os.environ, {"MUX_NOTICE_TTY": tty}), \
             mock.patch.object(shared.os, "write", side_effect=short_write):
            self.assertTrue(shared.terminal_notice("split notice: whole"))
        self.assertEqual(len(writes), 3, writes)
        self.assertIn(b"\x1b]9;split notice: whole\x07", self.shown(master))

    def test_the_rex_blocks_terminal_is_its_programs_or_the_outermost_up_the_chain(self) -> None:
        shared = self.shared()
        start = "Mon Dec  7 16:53:11 2026"
        # A pipe tool's command (no terminal) under a harness on the block's terminal, under Rex (none).
        table = {40: (30, "??", start), 30: (20, "?", start), 20: (10, "ttys006", start),
                 10: (5, "ttys006", "Mon Dec  7 09:00:00 2026"), 5: (1, "??", start), 1: (0, "??", start)}
        self.assertEqual(shared.ancestor_terminal(40, table), "/dev/ttys006")
        self.assertEqual(shared.terminal_anchor(40, table), ("/dev/ttys006", 10))
        self.assertEqual(shared.terminal_anchor(40, table, root=10), ("/dev/ttys006", 10))
        self.assertEqual(shared.terminal_anchor(40, table, root=20), ("/dev/ttys006", 20))
        # A tool's own pty (agy, Codex unified_exec) is not the block's terminal.
        nested = {7374: (78211, "ttys010", start), 78211: (77471, "ttys003", start),
                  77471: (80795, "ttys003", "Mon Dec  7 09:00:00 2026"), 80795: (1, "??", start), 1: (0, "??", start)}
        self.assertEqual(shared.terminal_anchor(7374, nested), ("/dev/ttys003", 77471))
        self.assertEqual(shared.terminal_anchor(7374, nested, root=77471), ("/dev/ttys003", 77471))
        # Rex's program for the block: not on the caller's chain, or with no terminal: none.
        self.assertIsNone(shared.terminal_anchor(7374, nested, root=80795))
        self.assertIsNone(shared.terminal_anchor(7374, nested, root=4242))
        self.assertIsNone(shared.terminal_anchor(40, table, root=30))
        self.assertEqual(shared.terminal_anchor(20, {20: (10, "pts/3", start)}), ("/dev/pts/3", 20))
        self.assertIsNone(shared.ancestor_terminal(40, {40: (30, "??", ""), 30: (1, "-", ""), 1: (0, "?", "")}))
        self.assertIsNone(shared.ancestor_terminal(5, {5: (6, "?", ""), 6: (5, "?", "")}))  # a loop ends, bounded
        self.assertEqual(shared.terminal_anchor(5, {5: (6, "pts/1", ""), 6: (5, "pts/1", "")})[0], "/dev/pts/1")
        self.assertIsNone(shared.ancestor_terminal(99, table))

    def test_rex_names_the_blocks_program_or_nothing(self) -> None:
        shared = self.shared()
        fake = self.tmp / "rex-process-bin"
        fake.mkdir()
        (fake / "rex").write_text('#!/bin/sh\necho "$*" > "$PROBE_REX_ARGS"\nprintf %s "$PROBE_REX_OUT"\n'
                                  'exit "${PROBE_REX_EXIT:-0}"\n')
        (fake / "rex").chmod(0o755)
        cases = (('{"child": {"pid": 55203, "name": "claude"}, "foreground": {"pid": 9}}', "0", 55203),
                 ('{"child": {"pid": 55203}}', "3", None), ('{"child": null}', "0", None), ("not json", "0", None),
                 ('["child"]', "0", None), ('{"child": {"pid": true}}', "0", None), ('{"child": {"pid": 1}}', "0", None),
                 ('{"child": {"pid": "55203"}}', "0", None))
        for out, code, expected in cases:
            env = {"PATH": system_path(fake), "PROBE_REX_ARGS": str(self.tmp / "rex-process.args"),
                   "PROBE_REX_OUT": out, "PROBE_REX_EXIT": code}
            with mock.patch.dict(os.environ, env):
                self.assertEqual(shared.rex_block_program("block:01-x"), expected, (out, code))
        self.assertEqual((self.tmp / "rex-process.args").read_text().split(),
                         ["--autostart=false", "block", "call", "-b", "block:01-x", "process"])
        with mock.patch.dict(os.environ, {"PATH": str(self.tmp / "empty-bin"), "HOME": str(self.tmp)}):
            self.assertIsNone(shared.rex_block_program("block:01-x"))  # no rex at all

    def test_only_a_rex_terminal_caller_gets_a_terminal_notice(self) -> None:
        # No REX_BLOCK (a Herdr pane, a plain SSH session, another terminal) or a
        # multiplexer nested in the Rex block: no terminal is looked for, nothing is remembered;
        # nor zellij, a Herdr pane, another terminal program (TERM_PROGRAM), or an SSH session Rex does not
        # vouch for.
        shared = self.shared()
        table = {os.getpid(): (7, "ttys042", "Mon Dec  7 10:00:00 2026"), 7: (1, "ttys042", "Mon Dec  7 09:00:00 2026"),
                 1: (0, "??", "Mon Dec  7 08:00:00 2026")}
        clean = {k: v for k, v in os.environ.items()
                 if k not in {"MUX_NOTICE_TTY", "MUX_NOTICE_TTY_ANCHOR", "REX_BLOCK", "HERDR_ENV", "HERDR_PANE_ID",
                              "TMUX", "STY", "ZELLIJ", "TERM_PROGRAM", "SSH_TTY", "SSH_CONNECTION"}}
        rex = {"REX_BLOCK": "block:01-x"}
        for extra in ({}, rex | {"HERDR_ENV": "1"}, rex | {"TMUX": "/t,1,0"}, rex | {"STY": "1.pts"},
                      {"HERDR_ENV": "1", "HERDR_PANE_ID": "p1"}, rex | {"HERDR_PANE_ID": "p1"},
                      rex | {"ZELLIJ": "0"}, rex | {"TERM_PROGRAM": "iTerm.app"}, rex | {"TERM_PROGRAM": "vscode"}):
            with mock.patch.dict(os.environ, clean | extra, clear=True), \
                 mock.patch.object(shared, "process_table", return_value=table) as listed, \
                 mock.patch.object(shared, "rex_block_program", return_value=7) as asked:
                self.assertIsNone(shared.notice_terminal(), extra)
                self.assertFalse(shared.terminal_notice("never shown"), extra)
                shared.remember_terminal()
                self.assertEqual(os.environ.get("MUX_NOTICE_TTY"), "none", extra)
                self.assertNotIn("MUX_NOTICE_TTY_ANCHOR", os.environ, extra)
                listed.assert_not_called()
                asked.assert_not_called()
        ssh = {"SSH_TTY": "/dev/ttys042", "SSH_CONNECTION": "10.0.0.1 5 10.0.0.2 22"}
        for extra, program, expected in ((rex | {"TERM_PROGRAM": "rex"}, 7, "/dev/ttys042"), (rex, None, "/dev/ttys042"),
                                         (rex | ssh, None, None), (rex | ssh, 7, "/dev/ttys042"),
                                         (rex, 4242, None)):
            with mock.patch.dict(os.environ, clean | extra, clear=True), \
                 mock.patch.object(shared, "process_table", return_value=table), \
                 mock.patch.object(shared, "rex_block_program", return_value=program) as asked:
                self.assertEqual(shared.notice_terminal(), expected, (extra, program))
                asked.assert_called_with("block:01-x")
                shared.remember_terminal()
                self.assertEqual(os.environ["MUX_NOTICE_TTY"], expected or "none", (extra, program))
                if expected:
                    self.assertEqual(os.environ["MUX_NOTICE_TTY_ANCHOR"], "7 Mon Dec  7 09:00:00 2026")
                    shared.remember_terminal()  # a remembered (or explicit) terminal stays
                    self.assertEqual(os.environ["MUX_NOTICE_TTY_ANCHOR"], "7 Mon Dec  7 09:00:00 2026")
                else:
                    self.assertNotIn("MUX_NOTICE_TTY_ANCHOR", os.environ)

    def test_a_remembered_terminal_whose_anchor_is_gone_or_elsewhere_gets_nothing(self) -> None:
        # A closed block's pty number is soon another terminal's; the detached wait
        # writes only while the anchor process (same pid and start time) still runs on that terminal.
        shared = self.shared()
        master, tty = self.terminal()
        gone = subprocess.run([sys.executable, "-c", "import os; print(os.getpid())"], capture_output=True,
                              text=True, check=True).stdout.strip()
        mine = subprocess.run(["ps", "-o", "lstart=", "-p", str(os.getpid())], capture_output=True, text=True,
                              check=True, env={**os.environ, "LC_ALL": "C"}).stdout.strip()
        for anchor in (f"{gone} {mine}",  # exited
                       f"{os.getpid()} {mine}",  # alive, but not on this terminal
                       f"{os.getpid()} Mon Jan  1 00:00:00 2001",  # a reused pid: another start time
                       "garbage", f"{os.getpid()}"):
            with mock.patch.dict(os.environ, {"MUX_NOTICE_TTY": tty, "MUX_NOTICE_TTY_ANCHOR": anchor}):
                self.assertFalse(shared.terminal_notice("to a stranger"), anchor)
        self.assertEqual(self.shown(master, timeout=0.5), b"")

    def test_a_remembered_terminal_whose_anchor_started_at_another_time_gets_nothing(self) -> None:
        # The anchor's pid runs on the very terminal, but its start time differs (a
        # reused pid): only the start time comparison refuses it; the same answer with its own time is shown.
        shared = self.shared()
        master, tty = self.terminal()
        started = "Mon Dec  7 09:00:00 2026"
        real_run = subprocess.run

        def ps(argv, *args, **kwargs):
            if argv[:2] == ["ps", "-o"]:
                return subprocess.CompletedProcess(argv, 0, f"{tty.removeprefix('/dev/')} {started}\n", "")
            return real_run(argv, *args, **kwargs)

        with mock.patch.object(shared.subprocess, "run", side_effect=ps):
            for anchor in ("4242 Mon Jan  1 00:00:00 2001", "4242 Mon Dec  7 09:00:01 2026"):
                with mock.patch.dict(os.environ, {"MUX_NOTICE_TTY": tty, "MUX_NOTICE_TTY_ANCHOR": anchor}):
                    self.assertFalse(shared.terminal_notice("to a reused pid"), anchor)
            self.assertEqual(self.shown(master, timeout=0.5), b"")
            with mock.patch.dict(os.environ, {"MUX_NOTICE_TTY": tty, "MUX_NOTICE_TTY_ANCHOR": f"4242 {started}"}):
                self.assertTrue(shared.terminal_notice("to the anchor's block"))
        self.assertIn(b"\x1b]9;to the anchor's block\x07", self.shown(master))

    def test_a_write_that_takes_nothing_or_a_fd_past_select_ends_or_naps(self) -> None:
        # os.write() == 0 ends the write at once (no spin until NOTICE_WRITE_S); a fd select
        # cannot watch (ValueError) naps instead of escaping as an exception.
        shared = self.shared()
        with mock.patch.object(shared.os, "write", return_value=0) as wrote:
            began = time.monotonic()
            self.assertFalse(shared.write_all(99, b"\x1b]9;x\x07"))
            self.assertLess(time.monotonic() - began, 0.5)
            self.assertEqual(wrote.call_count, 1)
        taken = iter([3, 4])
        with mock.patch.object(shared.os, "write", side_effect=lambda fd, data: next(taken)), \
             mock.patch.object(shared.select, "select", side_effect=ValueError("filedescriptor out of range")):
            self.assertTrue(shared.write_all(4096, b"\x1b]9;x\x07"))

    def test_only_a_character_device_under_dev_is_opened(self) -> None:
        # A regular file, a FIFO or a symlink is refused before any open().
        shared = self.shared()
        master, tty = self.terminal()
        plain = self.tmp / "plain"
        plain.write_text("")
        fifo = self.tmp / "fifo"
        os.mkfifo(fifo)
        link = self.tmp / "link-to-tty"
        link.symlink_to(tty)
        with mock.patch.object(shared.os, "open", side_effect=AssertionError("opened")) as opened:
            for path in (plain, fifo, link, Path("/dev/stdin"), Path("/dev/no-such-device"), Path("relative")):
                with mock.patch.dict(os.environ, {"MUX_NOTICE_TTY": str(path)}):
                    self.assertFalse(shared.terminal_notice("not a terminal"), path)
            opened.assert_not_called()
        with mock.patch.dict(os.environ, {"MUX_NOTICE_TTY": "/dev/null"}):
            self.assertFalse(shared.terminal_notice("a device but no terminal"))
        self.assertEqual(plain.read_text(), "")
        self.assertEqual(self.shown(master, timeout=0.5), b"")

    def test_a_detaching_rex_wait_remembers_the_terminal_before_it_forks(self) -> None:
        # The wiring of processes.detach (lane wait/watch); mux-job's is in
        # test_mux_rex_job.py.
        lib = str(ROOT / "mux/lib")
        sys.path.insert(0, lib)
        try:
            from mux_lane import processes
        finally:
            sys.path.remove(lib)
        order: list[str] = []

        class Forked(Exception):
            pass

        def fork() -> int:
            order.append("fork")
            raise Forked

        for name, expected in (("rex", ["remember", "fork"]), ("herdr", ["fork"])):
            order.clear()
            with mock.patch.object(processes, "current_name", return_value=name), \
                 mock.patch.object(processes.mux_shared, "remember_terminal",
                                   side_effect=lambda: order.append("remember")), \
                 mock.patch.object(processes.os, "fork", side_effect=fork), self.assertRaises(Forked):
                processes.detach()
            self.assertEqual(order, expected, name)

    def run_pty_probe(self, text: str, remember: bool, tool: str = "pipe", rex: str = "block") -> bytes:
        """The probe's block terminal bytes; rex: "block" (Rex names the block's program), "fails" or "other"."""
        probe = self.tmp / f"probe-{tool}-{rex}-{int(remember)}"
        (probe / "bin").mkdir(parents=True)
        (probe / "bin/rex").write_text(FAKE_PROBE_REX)
        (probe / "bin/rex").chmod(0o755)
        answer = probe / "answer.json"
        if rex == "other":
            answer.write_text('{"child": {"pid": 999999}}')
        dropped = {"MUX_NOTICE_TTY", "MUX_NOTICE_TTY_ANCHOR", "HERDR_ENV", "HERDR_PANE_ID", "TMUX", "STY", "ZELLIJ",
                   "SSH_TTY", "SSH_CONNECTION", "PROBE_REX_FAIL"}
        env = {k: v for k, v in os.environ.items() if k not in dropped}
        env |= {"PYTHONDONTWRITEBYTECODE": "1", "REX_BLOCK": "block:01-probe", "TERM_PROGRAM": "rex",
                "PATH": f"{probe / 'bin'}:{os.environ.get('PATH', system_path())}",
                "PROBE_REX_ARGS": str(probe / "rex.args"), "PROBE_REX_ANSWER": str(answer)}
        if rex == "fails":
            env["PROBE_REX_FAIL"] = "1"
        self.probe_done = probe / "probe.done"
        # A new session: the probe has no terminal, so nothing above the test pty can be taken for the block's
        # (the gate's or a developer's terminal never gets a notice).
        done = subprocess.run([sys.executable, "-B", "-c", PTY_PROBE, str(ROOT / "mux/lib"), text,
                               "1" if remember else "0", str(self.probe_done), tool, str(answer)],
                              env=env, capture_output=True, text=True, timeout=60, check=False,
                              start_new_session=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("block call -b block:01-probe process", (probe / "rex.args").read_text())
        tool_shown = Path(f"{self.probe_done}.tool")
        if tool == "pty":
            self.assertNotIn(b"\x1b]9;", bytes.fromhex(tool_shown.read_text().strip()))  # never the tool's pty
        return bytes.fromhex(done.stdout.strip())

    def test_a_command_with_no_terminal_reaches_its_rex_blocks_terminal(self) -> None:
        for rex in ("block", "fails"):
            self.assertIn(b"\x1b]9;walk probe: from a shell tool\x07",
                          self.run_pty_probe("walk probe: from a shell tool", remember=False, rex=rex), rex)

    def test_a_command_in_a_tools_own_pty_reaches_the_rex_blocks_terminal(self) -> None:
        # agy (and Codex's unified_exec) run a command in a pty of their own; the
        # nearest terminal was that pty, whose reader is the harness, not Rex.
        for rex in ("block", "fails"):
            self.assertIn(b"\x1b]9;pty probe: from a tool pty\x07",
                          self.run_pty_probe("pty probe: from a tool pty", remember=False, tool="pty", rex=rex), rex)

    def test_a_detached_process_uses_the_terminal_remembered_before_it_detached(self) -> None:
        # The anchor (the block's program) still runs: the remembered terminal is the caller's, from a pipe tool or
        # from a tool's own pty (whose command, the old anchor, exits at once).
        for tool, rex in (("pipe", "block"), ("pty", "block"), ("pty", "fails")):
            shown = self.run_pty_probe("detached probe: a wait woke nobody", remember=True, tool=tool, rex=rex)
            self.assertEqual(self.probe_done.read_text().strip(), "sent", (tool, rex))
            self.assertIn(b"\x1b]9;detached probe: a wait woke nobody\x07", shown, (tool, rex))

    def test_a_block_whose_program_is_not_the_callers_ancestor_gets_nothing(self) -> None:
        # Rex vouches for another program (REX_BLOCK inherited by a process outside that block): no terminal.
        for remember in (False, True):
            shown = self.run_pty_probe("stranger probe", remember=remember, tool="pty", rex="other")
            self.assertNotIn(b"\x1b]9;", shown, remember)
            if remember:
                self.assertEqual(self.probe_done.read_text().strip(), "not sent")

    def shared(self):
        lib = str(ROOT / "mux/lib")
        sys.path.insert(0, lib)
        try:
            import mux_shared
        finally:
            sys.path.remove(lib)
        return mux_shared


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
