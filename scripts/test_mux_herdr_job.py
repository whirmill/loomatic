#!/usr/bin/env python3
"""mux-job on Herdr (mux/lib/mux_herdr/job.py, herdr/bin/herdr-job) against a fake herdr CLI.

The mirror of test_mux_rex_job.py. The fake records every call and keeps its tabs and panes in a JSON state
file. `tab create` starts the pane's "shell": a process that reads the first line `pane run` types (through a
FIFO) and execs it with sh, so the runner keeps the shell's PID as it does in a real pane; its output goes to a
file. `pane close` hangs that pane's session up, as closing a Herdr pane does. Herdr's event bus is a fake
server on a Unix socket (or none, so the wait polls). So run, the runner, wait, status, log, stop and clean run
end to end, with temporary state only.
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import re
import shlex
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
from collections.abc import Iterator
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
LIB = ROOT / "mux/lib"
JOB = LIB / "mux_herdr/job.py"
TOOL = ROOT / "herdr/bin/herdr-job"
LAUNCHER = ROOT / "mux/bin/mux-job"
WORKSPACE = "w1"
CALLER = "w1:p1"

sys.dont_write_bytecode = True  # no __pycache__ in the repository
sys.path.insert(0, str(LIB))
from mux_herdr import job  # noqa: E402
from gate_python import system_path  # noqa: E402

FAKE_HERDR = r'''#!/usr/bin/env python3
import fcntl, json, os, signal, subprocess, sys
from pathlib import Path

STATE = Path(os.environ["FAKE_HERDR_STATE"])
signal.signal(signal.SIGHUP, signal.SIG_IGN)  # a runner closing its own pane hangs up its group, this call too
# The pane's shell: wait for the typed line, then run it as the shell would (exec keeps the PID).
SHELL = "IFS= read -r line < \"$FAKE_FIFO\"; rm -f \"$FAKE_FIFO\"; eval \"$line\""


def fail(code, message=""):
    print(json.dumps({"error": {"code": code, "message": message}}), file=sys.stderr)
    return 1


def ok(result):
    print(json.dumps({"id": "cli", "result": result}))
    return 0


def main(argv):
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(STATE.read_text())
        with open(state["log"], "a") as log:
            log.write(json.dumps(argv) + "\n")
        code = run(state, argv)
        # Atomically, under the lock: the test polls this file unlocked, and a truncate-then-write lets it read "".
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
    return code


def option(argv, flag):
    return argv[argv.index(flag) + 1] if flag in argv else None


def row(pane_id, pane):
    return {"pane_id": pane_id, "tab_id": pane["tab_id"], "workspace_id": pane["workspace_id"], "label": pane["label"]}


def run(state, argv):
    panes = state["panes"]
    alias = state.get("aliases", {})
    if argv[:2] in (["pane", "get"], ["pane", "close"], ["pane", "rename"], ["pane", "run"],
                    ["pane", "report-metadata"]) and len(argv) > 2 and argv[2] in alias:
        argv = [*argv[:2], alias[argv[2]], *argv[3:]]
    if argv[:2] == ["pane", "process-info"] and option(argv, "--pane") in alias:
        argv = ["pane", "process-info", "--pane", alias[option(argv, "--pane")]]
    if argv[:2] == ["workspace", "list"]:
        return ok({"workspaces": state.get("workspaces") or [{"workspace_id": state["workspace"], "label": "work"}]})
    if argv[:2] == ["pane", "get"]:
        if argv[2] == CALLER_PANE:
            return ok({"pane": {"pane_id": argv[2], "workspace_id": state["workspace"], "tab_id": "w1:t1"}})
        if argv[2] not in panes:
            return fail("pane_not_found")
        return ok({"pane": row(argv[2], panes[argv[2]])})
    if argv[:2] == ["pane", "list"]:
        return ok({"panes": [row(key, value) for key, value in panes.items()]})
    if argv[:2] == ["tab", "create"]:
        workspace, label, cwd = option(argv, "--workspace"), option(argv, "--label"), option(argv, "--cwd")
        if workspace != state["workspace"]:
            return fail("workspace_not_found")
        state["serial"] += 1
        pane, tab = f"{workspace}:p{state['serial'] + 1}", f"{workspace}:t{state['serial'] + 1}"
        fifo = Path(state["dir"]) / f"fifo-{state['serial']}"
        os.mkfifo(fifo)
        out = Path(state["dir"]) / f"{pane.replace(':', '_')}.out"
        base_env = dict(os.environ)
        if state.get("fresh_shell"):
            base_env = {k: v for k, v in base_env.items()
                        if not k.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_"))}
            base_env["PATH"] = os.pathsep.join(
                entry for entry in base_env.get("PATH", "").split(os.pathsep)
                if not entry.endswith("mux_lane/shims")
            )
        env = {**base_env, "HERDR_PANE_ID": pane, "HERDR_WORKSPACE_ID": workspace, "FAKE_FIFO": str(fifo)}
        with open(out, "ab") as handle:
            child = subprocess.Popen(["sh", "-c", SHELL], cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=handle,
                                     stderr=subprocess.STDOUT, start_new_session=True)
        panes[pane] = {"tab_id": tab, "workspace_id": workspace, "label": None, "pid": child.pid, "out": str(out),
                       "fifo": str(fifo), "tab_label": label}
        state["pids"].append(child.pid)
        return ok({"tab": {"tab_id": tab, "label": label}, "root_pane": {"pane_id": pane, "tab_id": tab}})
    if argv[:2] == ["pane", "rename"]:
        if argv[2] not in panes:
            return fail("pane_not_found")
        panes[argv[2]]["label"] = argv[3]
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "process-info"]:
        pane = option(argv, "--pane")
        if pane not in panes:
            return fail("pane_not_found")
        if state.get("no_pid"):
            return ok({"process_info": {"pane_id": pane}})
        return ok({"process_info": {"pane_id": pane, "shell_pid": panes[pane]["pid"]}})
    if argv[:2] == ["pane", "run"]:
        if argv[2] not in panes:
            return fail("pane_not_found")
        if state.get("refuse_run"):
            return fail("command_too_long")
        with open(panes[argv[2]]["fifo"], "w") as fifo:
            fifo.write(argv[3] + "\n")
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "close"]:
        if argv[2] not in panes:
            return fail("pane_not_found")
        try:
            os.killpg(panes[argv[2]]["pid"], signal.SIGHUP)
        except ProcessLookupError:
            pass
        del panes[argv[2]]
        return ok({"type": "ok"})
    if argv[:2] in (["pane", "report-metadata"], ["notification", "show"]):
        return ok({"type": "ok"})
    print(f"fake herdr: unexpected {argv}", file=sys.stderr)
    return 2


CALLER_PANE = os.environ.get("FAKE_HERDR_CALLER", "")
sys.exit(main(sys.argv[1:]))
'''

# The login shell a failed job's runner execs: it says so and keeps the pane busy.
FAKE_SHELL = "#!/bin/sh\necho 'fake shell idle'\nexec sleep 600\n"


class FakeEvents:
    """Herdr's event bus: answers events.subscribe and pushes events to every subscriber."""

    def __init__(self, path: Path) -> None:
        self.clients: list[socket.socket] = []
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(str(path))
        self.server.listen()
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self) -> None:
        while True:
            try:
                conn, _ = self.server.accept()
            except OSError:
                return
            buffer = b""
            while b"\n" not in buffer:
                chunk = conn.recv(65536)
                if not chunk:
                    break
                buffer += chunk
            request = json.loads(buffer.split(b"\n")[0] or b"{}")
            conn.sendall((json.dumps({"id": request.get("id"), "result": {"type": "subscription_started"}}) + "\n").encode())
            self.clients.append(conn)

    def emit(self, event: str, **data: object) -> None:
        for conn in list(self.clients):
            with_error = False
            try:
                conn.sendall((json.dumps({"event": event, "data": data}) + "\n").encode())
            except OSError:
                with_error = True
            if with_error:
                self.clients.remove(conn)

    def close(self) -> None:
        for conn in self.clients:
            conn.close()
        self.server.close()


class HerdrJobTest(unittest.TestCase):
    def setUp(self) -> None:
        # Unix socket paths are short (104 bytes on macOS): keep the directory near /tmp.
        self.tmp = Path(tempfile.mkdtemp(prefix="mhj-", dir="/tmp" if Path("/tmp").is_dir() else None))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.addCleanup(self.kill_spawned)
        self.state_home = self.tmp / "state"
        self.cwd = self.tmp / "project dir"
        self.cwd.mkdir()
        bin_dir = self.tmp / "bin"
        bin_dir.mkdir()
        for name, text in (("herdr", FAKE_HERDR), ("fake-shell", FAKE_SHELL)):
            (bin_dir / name).write_text(text)
            (bin_dir / name).chmod(0o755)
        (bin_dir / "herdr-job").symlink_to(TOOL)
        # herdr-job's shebang finds python3 on PATH (mux-job execs it): this Python, not an older system one.
        (bin_dir / "python3").symlink_to(sys.executable)
        self.herdr, self.shell, self.bin = bin_dir / "herdr", bin_dir / "fake-shell", bin_dir
        self.state = self.tmp / "herdr-state.json"
        self.log = self.tmp / "herdr-calls.jsonl"
        self.log.touch()
        self.state.write_text(json.dumps({"workspace": WORKSPACE, "serial": 0, "panes": {}, "pids": [],
                                          "dir": str(self.tmp), "log": str(self.log)}))

    def load(self) -> dict:
        # Safe unlocked: the fake replaces the state file atomically.
        return json.loads(self.state.read_text())

    @contextlib.contextmanager
    def edit_state(self) -> Iterator[dict]:
        """Change the fake's state under its lock and replace it atomically, as the fake does: a runner may be
        calling the fake at the same time."""
        with self.state.with_suffix(".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            state = json.loads(self.state.read_text())
            yield state
            scratch = self.state.with_name(self.state.name + ".tmp")
            scratch.write_text(json.dumps(state))
            os.replace(scratch, self.state)

    def kill_spawned(self) -> None:
        # A runner may still be closing its Herdr pane after the job record becomes final; the fake replaces its
        # state atomically, so this read never sees a half-written file.
        for pid in self.load()["pids"]:
            try:
                os.killpg(pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):
                pass
        directory = self.state_home / "mux-job/herdr"
        for path in directory.glob("*.json") if directory.is_dir() else []:
            pgid = json.loads(path.read_text()).get("job_pgid")
            if pgid:
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    def env(self, **extra: str) -> dict[str, str]:
        base = {"PATH": system_path(self.bin), "HOME": str(self.tmp / "home"),
                "XDG_STATE_HOME": str(self.state_home), "HERDR_JOB_HERDR": str(self.herdr),
                "FAKE_HERDR_STATE": str(self.state), "FAKE_HERDR_CALLER": CALLER, "SHELL": str(self.shell),
                "HERDR_ENV": "1", "HERDR_PANE_ID": CALLER, "HERDR_SOCKET_PATH": str(self.tmp / "none.sock"),
                "HERDR_JOB_POLL_S": "0.05", "HERDR_JOB_STOP_S": "0.5", "HERDR_JOB_CLOSE_DELAY_S": "0"}
        base.update(extra)
        return {key: value for key, value in base.items() if value != ""}

    def cli(self, *args: str, program: Path = JOB, timeout: float = 60, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, "-B", str(program), *args], env=self.env(**env), text=True,
                              capture_output=True, check=False, timeout=timeout)

    def run_job(self, name: str, *command: str, extra: tuple[str, ...] = (), **env: str) -> subprocess.CompletedProcess[str]:
        done = self.cli("run", name, "--cwd", str(self.cwd), *extra, "--", *command, **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        return done

    def wait(self, *names: str, **env: str) -> subprocess.CompletedProcess[str]:
        done = self.cli("wait", *names, "--foreground", "--timeout-min", "1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        return done

    def calls(self, *prefix: str) -> list[list[str]]:
        rows = [json.loads(line) for line in self.log.read_text().splitlines()]
        return [row for row in rows if row[:len(prefix)] == list(prefix)]

    def files(self, name: str, suffix: str) -> Path:
        return self.state_home / "mux-job/herdr" / f"{name}{suffix}"

    def record(self, name: str) -> dict:
        return json.loads(self.files(name, ".json").read_text())

    def output(self, pane: str) -> str:
        path = self.tmp / f"{pane.replace(':', '_')}.out"
        return path.read_text(errors="replace") if path.exists() else ""

    def raw_output(self, block: str) -> bytes:
        """The window's bytes, line ends unchanged."""
        path = self.tmp / f"{block.replace(':', '_')}.out"
        return path.read_bytes() if path.exists() else b""

    def wait_for(self, check, timeout: float = 10.0, what: str = "condition"):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = check()
            if value:
                return value
            time.sleep(0.05)
        self.fail(f"timed out waiting for {what}")

    def mode(self, path: Path) -> int:
        return stat.S_IMODE(path.stat().st_mode)

    def notices(self) -> list[tuple[str, str, str]]:
        return [(row[2], row[row.index("--body") + 1], row[row.index("--sound") + 1])
                for row in self.calls("notification", "show")]

    # run and wait --------------------------------------------------------------------------

    def test_success_records_the_result_and_closes_its_tab(self) -> None:
        started = self.run_job("build", "sh", "-c", "echo compiling; echo 'secret=hunter2' >&2; echo ok")
        log, result = self.files("build", ".log"), self.files("build", ".result")
        self.assertIn(f"started job build: sh in tab job-build (pane w1:p2, tab w1:t2, workspace {WORKSPACE})",
                      started.stdout)
        self.assertIn(f"log: {log}\nresult: {result}\n", started.stdout)
        create = self.calls("tab", "create")[0]
        self.assertEqual(create, ["tab", "create", "--workspace", WORKSPACE, "--label", "job-build", "--cwd",
                                  str(self.cwd.resolve()), "--no-focus"])
        self.assertEqual(self.calls("pane", "rename"), [["pane", "rename", "w1:p2", "job-build"]])
        typed = self.calls("pane", "run")[0]
        token = self.record("build")["token"]
        # Only the runner is typed (no command, so no secret in the shell's history), with its environment.
        self.assertTrue(typed[3].startswith("exec env "), typed)
        words = shlex.split(typed[3])
        self.assertEqual(words[-7:], [sys.executable, "-B", str(JOB), "runner", "build", "--token", token])
        self.assertNotIn("hunter2", typed[3])
        # The neutral names, as the runner reads them first (issue #141).
        for assignment in (f"MUX_JOB_HERDR={self.herdr}", f"XDG_STATE_HOME={self.state_home}",
                           "MUX_JOB_POLL_S=0.05", "MUX_JOB_CLOSE_DELAY_S=0"):
            self.assertIn(assignment, words)
        waited = self.wait("build")
        text = result.read_text()
        self.assertEqual(waited.stdout.rstrip("\n"), text.rstrip("\n"))
        self.assertRegex(text, r"^mux-job build: exit 0 after \d+\.\d s \(sh\)\n")
        self.assertIn("last 3 lines of output:\n  compiling\n  secret=hunter2\n  ok\nRESULT: done\n", text)
        self.assertEqual(log.read_text(), "compiling\nsecret=hunter2\nok\n")
        self.assertEqual(self.mode(self.state_home / "mux-job/herdr"), 0o700)
        for path in (log, result, self.files("build", ".json")):
            self.assertEqual(self.mode(path), 0o600, path)
        record = self.record("build")
        self.assertEqual((record["state"], record["exit_code"], record["pane_id"], record["backend"]),
                         ("done", 0, "w1:p2", "herdr"))
        self.assertEqual(record["pane_pid"], self.load()["pids"][0])  # the runner kept the pane shell's PID
        # Auto-close: the runner closed its own pane after exit 0.
        self.wait_for(lambda: "w1:p2" not in self.load()["panes"], what="the tab to close")
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w1:p2"])
        titles = [row[row.index("--title") + 1] for row in self.calls("pane", "report-metadata") if "--title" in row]
        self.assertEqual(len(titles), 2)
        self.assertTrue(titles[0].startswith("job-build: sh running since"), titles)
        self.assertTrue(titles[1].startswith("job-build: sh finished at"), titles)
        self.assertEqual({row[row.index("--source") + 1] for row in self.calls("pane", "report-metadata")},
                         {"loomatic:mux-job"})
        notes = self.notices()
        self.assertEqual([(title, sound) for title, _, sound in notes], [("Job build done", "done")])
        for title, body, _ in notes:
            self.assertNotIn("hunter2", title + body)
            self.assertTrue(body.startswith("build: sh finished at"), body)
        listing = self.cli("status")
        self.assertRegex(listing.stdout, r"^build\tdone \(exit 0, \d+\.\d s\)\tsh\ttab closed\towner w1:p1\t"
                                         r"log: mux-job log build\n$")
        self.assertEqual(record["owner_pane"], CALLER)
        rows = json.loads(self.cli("status", "build", "--json").stdout)["jobs"]
        self.assertEqual((rows[0]["state"], rows[0]["window_open"], rows[0]["result"], rows[0]["pane_id"]),
                         ("done", False, str(result), "w1:p2"))

    def test_failure_closes_its_tab_after_the_notification(self) -> None:
        self.run_job("tests", "sh", "-c", "echo 'FAILED 2 tests'; exit 3")
        waited = self.wait("tests")
        self.assertIn("mux-job tests: exit 3 after", waited.stdout)
        self.assertTrue(waited.stdout.endswith("  FAILED 2 tests\nRESULT: BLOCKED exit 3\n"), waited.stdout)
        # The failure notification first, then the runner closes its own tab; log and result stay.
        self.wait_for(lambda: "w1:p2" not in self.load()["panes"], what="the failed job's tab to close")
        rows = [json.loads(line) for line in self.log.read_text().splitlines()]
        notice = next(at for at, row in enumerate(rows) if row[:2] == ["notification", "show"])
        closed = next(at for at, row in enumerate(rows) if row[:2] == ["pane", "close"])
        self.assertLess(notice, closed)
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w1:p2"])
        notes = self.notices()
        self.assertEqual([(title, sound) for title, _, sound in notes], [("Job tests failed", "request")])
        self.assertIn("tests: sh failed at", notes[0][1])
        self.assertIn("closing this tab (the log and result stay: mux-job log tests)", self.output("w1:p2"))
        self.assertNotIn("fake shell idle", self.output("w1:p2"))
        self.assertRegex(self.cli("status", "tests").stdout, r"^tests\tfailed \(exit 3, .*\)\tsh\ttab closed\t")
        cleaned = self.cli("clean")
        self.assertEqual(cleaned.returncode, 0, cleaned.stderr)
        self.assertEqual(cleaned.stdout, "tests: failed; no tab; removed tests.log, tests.result, tests.json\n")
        self.assertEqual(self.cli("status").stdout, "")

    def test_keep_open_keeps_a_failed_tab(self) -> None:
        self.run_job("tests", "sh", "-c", "exit 3", extra=("--keep-open",))
        self.assertIn("RESULT: BLOCKED exit 3", self.wait("tests").stdout)
        self.wait_for(lambda: "fake shell idle" in self.output("w1:p2"), what="the login shell")
        self.assertIn("w1:p2", self.load()["panes"])
        self.assertEqual(self.calls("pane", "close"), [])
        self.assertIn("this tab stays open (--keep-open; close it: mux-job clean tests)", self.output("w1:p2"))
        cleaned = self.cli("clean", "tests")
        self.assertEqual(cleaned.stdout, "tests: failed; tab closed; removed tests.log, tests.result, tests.json\n")
        self.assertNotIn("w1:p2", self.load()["panes"])

    def test_keep_open_and_clean_keep_files(self) -> None:
        self.run_job("docs", "true", extra=("--keep-open",))
        self.wait("docs")
        self.wait_for(lambda: "fake shell idle" in self.output("w1:p2"), what="the login shell")
        self.assertIn("w1:p2", self.load()["panes"])
        cleaned = self.cli("clean", "docs", "--keep-files")
        self.assertEqual(cleaned.stdout, "docs: done; tab closed; files kept\n")
        self.assertTrue(self.files("docs", ".result").exists())

    def test_a_running_job_is_refused_and_a_finished_one_replaced(self) -> None:
        gate = self.tmp / "gate"
        self.run_job("api", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done; exit 1",
                     extra=("--keep-open",))
        again = self.cli("run", "api", "--", "true")
        self.assertEqual(again.returncode, 1)
        self.assertIn("api is still", again.stderr)
        self.assertIn("mux-job stop api", again.stderr)
        gate.touch()
        self.wait("api")
        self.wait_for(lambda: "fake shell idle" in self.output("w1:p2"), what="the login shell")
        replaced = self.run_job("api", "sh", "-c", "echo second")
        self.assertIn("(closed the tab of its previous run, failed)", replaced.stdout)
        self.assertNotIn("w1:p2", self.load()["panes"])
        self.assertIn("  second\nRESULT: done", self.wait("api").stdout)

    def test_a_stray_pane_with_the_label_is_refused(self) -> None:
        with self.edit_state() as state:
            state["panes"]["w1:p77"] = {"tab_id": "w1:t77", "workspace_id": WORKSPACE, "label": "job-web", "pid": 1,
                                        "out": "", "fifo": ""}
        done = self.cli("run", "web", "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIn("pane w1:p77 is labeled job-web but mux-job has no record of it", done.stderr)
        self.assertFalse(self.files("web", ".json").exists())
        self.assertEqual(self.calls("tab", "create"), [])

    def test_a_failed_launch_closes_its_tab_and_drops_the_record(self) -> None:
        with self.edit_state() as state:
            state["refuse_run"] = True
        done = self.cli("run", "bad", "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIn("herdr pane run failed (command_too_long)", done.stderr)
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w1:p2"])
        self.assertFalse(self.files("bad", ".json").exists())

    def test_wait_on_several_reports_the_first_and_the_rest(self) -> None:
        gate = self.tmp / "gate"
        self.run_job("fast", "sh", "-c", "echo quick")
        self.run_job("slow", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done")
        waited = self.wait("fast", "slow")
        self.assertIn("mux-job fast: exit 0", waited.stdout)
        self.assertTrue(waited.stdout.endswith("Still running: slow; wait on them: mux-job wait slow\n"), waited.stdout)
        timed = self.cli("wait", "slow", "--foreground", "--timeout-min", "0.005")
        self.assertEqual(timed.returncode, 0)
        self.assertIn("mux-job wait: slow still running after 0.005 min.", timed.stdout)
        gate.touch()
        self.assertIn("mux-job slow: exit 0", self.wait("slow").stdout)

    def test_wait_wakes_on_the_record_as_on_rex_without_herdr_events(self) -> None:
        """Issue #141: the wait watches the job's record (mux_job.core.StateFileWatcher, as on Rex), so a --keep-open
        job (its pane stays open) wakes it at once, with no Herdr event socket and a 30 s poll."""
        gate = self.tmp / "gate"
        self.run_job("ev", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done",
                     extra=("--keep-open",))
        for label, extra in (("native", {}), ("stat-poll", {"MUX_JOB_WAIT_STAT_POLL": "1"})):
            with self.subTest(label):
                waiter = subprocess.Popen([sys.executable, "-B", str(JOB), "wait", "ev", "--foreground"],
                                          env=self.env(HERDR_JOB_POLL_S="30", **extra), text=True,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.addCleanup(waiter.kill)
                time.sleep(1.0)  # the wait is watching (its backstop is 5 s, its poll 30 s)
                if not gate.exists():
                    gate.touch()
                    self.wait_for(lambda: self.record("ev").get("state") == "done", what="the job to finish")
                else:  # the second wait: the record changes again (a clean of another job is not news)
                    record = self.files("ev", ".json")
                    record.write_text(record.read_text())
                began = time.monotonic()
                out, err = waiter.communicate(timeout=20)
                self.assertLess(time.monotonic() - began, 3.0, "woken by the record, not the backstop")
                self.assertIn("mux-job ev: exit 0", out, err)
        self.assertEqual(self.calls("events"), [])

    def test_wait_modes_refusal_and_codex_thread(self) -> None:
        self.run_job("unit", "true")
        missing = self.cli("wait", "unit", CLAUDE_CODE_SESSION_ID="", CODEX_THREAD_ID="")
        self.assertEqual(missing.returncode, 2)
        self.assertIn("no Codex thread", missing.stderr)
        implied = self.cli("wait", "unit", "--timeout-min", "1", CLAUDE_CODE_SESSION_ID="s1")
        self.assertEqual(implied.returncode, 0, implied.stderr)
        self.assertIn("RESULT: done", implied.stdout)
        command = f"{shlex.quote(sys.executable)} -B {shlex.quote(str(JOB))} wait unit --foreground & wait"
        refused = subprocess.run(["sh", "-c", command], env=self.env(), text=True, capture_output=True, timeout=30)
        self.assertIn("refused: this runs as `... &`", refused.stderr)
        self.assertNotIn("RESULT", refused.stdout)
        unknown = self.cli("wait", "nope", "--foreground")
        self.assertEqual(unknown.returncode, 1)
        self.assertIn("no job named nope", unknown.stderr)
        # A Codex thread the wait cannot wake (no codex here): spooled, logged and shown as a Herdr notification.
        armed = self.cli("wait", "unit", "--thread", "thread-9")
        self.assertEqual(armed.returncode, 0, armed.stderr)
        self.wait_for(lambda: [n for n in self.notices() if "could not wake Codex thread thread-9" in n[0]],
                      what="the notice")
        self.assertIn("RESULT: done", [n for n in self.notices() if "thread-9" in n[0]][0][1])
        wait_log = self.state_home / "mux-job/herdr/wait.log"
        self.wait_for(lambda: wait_log.exists() and "codex queue --thread thread-9 failed" in wait_log.read_text(),
                      what="the Codex wait log entry")

    # status, log, stop ---------------------------------------------------------------------

    def test_stop_kills_the_process_group_and_closes_the_tab(self) -> None:
        marker = self.tmp / "child.pid"
        # The job's own exit is its foreground sleep's, which only the stop ends: a bare `wait` returned 0 as soon as
        # the background child ended for any reason, and a runner slowed by load then recorded that exit 0 as the
        # stopped job's (test_a_job_that_ends_on_its_own_during_a_stop_keeps_its_own_exit_code).
        self.run_job("server", "sh", "-c", f"sleep 600 & echo $! > {shlex.quote(str(marker))}; exec sleep 600")
        self.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the job to start")
        self.wait_for(lambda: self.record("server").get("job_pgid"), what="the job's process group")
        grandchild = int(marker.read_text())
        self.assertRegex(self.cli("status", "server").stdout, r"^server\trunning \(.*\)\tsh\ttab open\towner w1:p1\t"
                                                                    r"wait: ")
        done = self.cli("stop", "server")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertRegex(done.stdout, r"^server: stopped \(exit 143\); tab closed; log ")
        record = self.record("server")
        self.assertEqual((record["state"], record["exit_code"]), ("stopped", 143))
        self.assertTrue(self.files("server", ".result").read_text().endswith("RESULT: BLOCKED exit 143\n"))
        self.wait_for(lambda: not alive(grandchild), what="the background child to die with its group")
        self.assertNotIn("w1:p2", self.load()["panes"])
        self.assertEqual(self.notices(), [])  # a stop shows nothing
        cleared = [row for row in self.calls("pane", "report-metadata") if "--clear-title" in row]
        self.assertEqual(len(cleared), 1)
        self.assertIn("already stopped", self.cli("stop", "server").stdout)

    def test_a_job_that_ends_on_its_own_during_a_stop_keeps_its_own_exit_code(self) -> None:
        # The ordering behind `stopped (exit 0)` under load: the job's command ends by itself (here its `wait`
        # returns 0 once its background child is gone) before the stop's signal, and its runner records that end
        # only after the stop marked the record. The stop reports the job's own exit, never a made-up 143, and the
        # run is never done. A paused runner, resumed once the record carries the stop, pins the ordering.
        marker = self.tmp / "child.pid"
        self.run_job("server", "sh", "-c", f"sleep 600 & echo $! > {shlex.quote(str(marker))}; wait")
        self.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the job to start")
        pgid = self.wait_for(lambda: self.record("server").get("job_pgid"), what="the job's process group")
        runner = self.record("server")["runner_pid"]
        os.kill(runner, signal.SIGSTOP)
        self.addCleanup(lambda: os.kill(runner, signal.SIGCONT) if alive(runner) else None)
        os.kill(int(marker.read_text()), signal.SIGKILL)  # the background child ends, not through the stop
        self.wait_for(lambda: not alive(pgid), what="the job's own command to exit")
        resumed = threading.Event()

        def resume_once_stopping() -> None:
            deadline = time.monotonic() + 60
            try:
                while time.monotonic() < deadline and not self.record("server").get("stopping_at"):
                    time.sleep(0.05)
                resumed.set()
            finally:
                os.kill(runner, signal.SIGCONT)

        threading.Thread(target=resume_once_stopping, daemon=True).start()
        done = self.cli("stop", "server")
        self.assertTrue(resumed.is_set())
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertRegex(done.stdout, r"^server: stopped \(exit 0\); tab closed; log ")
        record = self.record("server")
        self.assertEqual((record["state"], record["exit_code"]), ("stopped", 0))
        self.assertTrue(self.files("server", ".result").read_text().endswith("RESULT: BLOCKED stopped (exit 0)\n"))

    def test_stop_kills_a_grandchild_that_ignores_sigterm(self) -> None:
        marker = self.tmp / "gc.pid"
        ignorer = f"{shlex.quote(sys.executable)} -c 'import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(600)'"
        self.run_job("stubborn", "sh", "-c", f"{ignorer} >/dev/null 2>&1 & echo $! > {shlex.quote(str(marker))}; wait")
        self.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the grandchild")
        pgid = self.wait_for(lambda: self.record("stubborn").get("job_pgid"), what="the job's process group")
        grandchild = int(marker.read_text())
        self.assertEqual(os.getpgid(grandchild), pgid)
        time.sleep(0.3)  # the grandchild has set its SIGTERM handler
        done = self.cli("stop", "stubborn", HERDR_JOB_STOP_S="0.3")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.wait_for(lambda: not alive(grandchild), timeout=5, what="SIGKILL to reach the grandchild")
        self.assertEqual(self.record("stubborn")["state"], "stopped")

    def test_a_caught_stop_or_hangup_is_never_result_done(self) -> None:
        self.run_job("graceful", "sh", "-c", "trap 'exit 0' TERM; echo up; while :; do sleep 0.05; done")
        self.wait_for(lambda: "up" in self.files("graceful", ".log").read_text(), what="the job to start")
        self.assertEqual(self.cli("stop", "graceful").returncode, 0)
        record = self.record("graceful")
        self.assertEqual((record["state"], record["exit_code"]), ("stopped", 0))
        self.assertTrue(self.files("graceful", ".result").read_text().endswith("RESULT: BLOCKED stopped (exit 0)\n"))
        self.run_job("hup", "sh", "-c", "trap 'exit 0' HUP; echo up; while :; do sleep 0.05; done")
        self.wait_for(lambda: "up" in self.files("hup", ".log").read_text(), what="the job to start")
        pane = self.record("hup")["pane_id"]
        closed = subprocess.run([str(self.herdr), "pane", "close", pane], env=self.env(), capture_output=True,
                                text=True, timeout=30)
        self.assertEqual(closed.returncode, 0, closed.stderr)
        waited = self.wait("hup")
        self.assertTrue(waited.stdout.endswith("RESULT: BLOCKED gone (exit 0)\n"), waited.stdout)
        self.assertEqual(self.record("hup")["state"], "gone")
        self.assertNotIn("Job hup done", [title for title, _, _ in self.notices()])

    def test_stop_before_the_runner_starts_runs_nothing_and_records_the_stop(self) -> None:
        token = "feedc0de"
        directory = self.state_home / "mux-job/herdr"
        directory.mkdir(parents=True, mode=0o700)
        record = {"backend": "herdr", "name": "early", "token": token, "cwd": str(self.cwd), "command": ["sh"],
                  "summary": "sh", "keep_open": False, "created_at": time.time() - 2, "state": "starting"}
        (directory / "early.json").write_text(json.dumps(record))
        stopped = self.cli("stop", "early")
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertIn("early: stopped (exit 143)", stopped.stdout)
        row = json.loads(self.cli("status", "early", "--json").stdout)["jobs"][0]
        self.assertEqual((row["state"], row["exit_code"]), ("stopped", 143))
        marker = self.tmp / "ran"
        state = json.loads((directory / "early.json").read_text())
        state["command"] = ["sh", "-c", f"touch {shlex.quote(str(marker))}"]
        (directory / "early.json").write_text(json.dumps(state))
        late = self.cli("runner", "early", "--token", token, HERDR_PANE_ID="")
        self.assertEqual(late.returncode, 143, late.stdout + late.stderr)
        self.assertIn("stopped by mux-job stop before it started; not running it", late.stdout)
        self.assertFalse(marker.exists())
        after = self.record("early")
        self.assertEqual((after["state"], after["exit_code"]), ("stopped", 143))
        self.assertIsNone(after.get("runner_pid"))

    def test_the_runner_takes_its_command_from_the_record(self) -> None:
        # Nothing but the record names the command: a typed line without one runs exactly the recorded argv.
        self.run_job("argv", "sh", "-c", "printf '%s|' \"$@\"", "argv0", "a b", "$HOME", "*")
        self.wait("argv")
        self.assertEqual(self.files("argv", ".log").read_text(), "a b|$HOME|*|")

    def test_the_job_writes_to_a_terminal_colors_in_the_window_plain_lines_in_the_log(self) -> None:
        # Python block-buffers a pipe: on its terminal it prints line by line, its lines come while it runs.
        script = ("import os, sys, time\n"
                  "print('\\x1b[1;32mgreen\\x1b[0m' if sys.stdout.isatty() and sys.stderr.isatty() else 'no tty')\n"
                  "print('size', *os.get_terminal_size(1))\n"
                  "print('NO_COLOR=' + os.environ.get('NO_COLOR', '(unset)'))\n"
                  "print('pagers', os.environ.get('PAGER'), os.environ.get('GIT_PAGER'))\n"
                  "print('progress 10%\\rprogress 100%')\n"
                  "print('on stderr', file=sys.stderr)\n"
                  "time.sleep(600)\n")
        self.run_job("tty", sys.executable, "-c", script, NO_COLOR="1", PAGER="less", GIT_PAGER="less")
        window = self.record("tty")['pane_id']
        self.wait_for(lambda: "on stderr" in self.output(window), what="the job's output in its window")
        # Unchanged: the colors, the terminal's CRLF, the progress bar's CR.
        raw = self.raw_output(window)
        self.assertIn(b"\x1b[1;32mgreen\x1b[0m\r\n", raw)
        self.assertIn(b"progress 10%\rprogress 100%\r\n", raw)
        expected = "green\nsize 80 24\nNO_COLOR=1\npagers cat cat\nprogress 100%\non stderr\n"
        log = self.files("tty", ".log")
        self.wait_for(lambda: log.read_text() == expected, what=f"the plain log, now {log.read_text()!r}")
        self.assertEqual(self.cli("log", "tty", "--lines", "2").stdout, "progress 100%\non stderr\n")
        self.assertEqual(self.cli("stop", "tty").returncode, 0)
        self.assertEqual(self.record("tty")["state"], "stopped")
        self.assertIn("  progress 100%\n  on stderr\nRESULT: BLOCKED exit 143", self.files("tty", ".result").read_text())

    def test_a_grandchild_writing_to_stdout_does_not_hold_the_runner(self) -> None:
        self.run_job("chatty", "sh", "-c", "(while :; do echo tick; sleep 0.05; done) & echo started; exit 0")
        began = time.monotonic()
        waited = self.wait("chatty")
        self.assertLess(time.monotonic() - began, 10.0)
        self.assertTrue(waited.stdout.endswith("RESULT: done\n"), waited.stdout)
        # Its terminal went away with the runner: the grandchild still writing to it hung up.
        pgid = self.record("chatty")["job_pgid"]
        self.wait_for(lambda: not group_alive(pgid), what="the grandchild's hangup")

    def test_reused_runner_pid_is_gone_and_stop_never_signals_unrelated_group(self) -> None:
        # Regression (fable-b #5): a stale Herdr job record whose runner_pid/job_pgid were reused by an
        # unrelated process must report `gone` and never signal that unrelated group on `stop`.
        self.run_job("stale", "sleep", "600")
        old_pgid = self.wait_for(lambda: self.record("stale").get("job_pgid"), what="stale job pgid")
        rec = self.record("stale")
        old_runner = rec["runner_pid"]
        for target_pid in (old_pgid, old_runner):
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(target_pid, signal.SIGKILL)
        self.wait_for(lambda: not alive(old_runner) and not group_alive(old_pgid), what="old job exit")

        unrelated = subprocess.Popen(["sleep", "600"], start_new_session=True)

        def cleanup_unrelated() -> None:
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(unrelated.pid, signal.SIGKILL)
            with contextlib.suppress(OSError):
                unrelated.wait(timeout=5)

        self.addCleanup(cleanup_unrelated)
        old_ts = time.time() - 10 * 86400
        lstart_re = re.compile(r"^[A-Z][a-z]{2} [A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d \d{4}$")
        for key, value in list(rec.items()):
            if isinstance(value, str) and lstart_re.match(value.strip()):
                rec[key] = "Thu Jan  1 00:00:00 1970"
        rec.update(runner_pid=unrelated.pid, job_pgid=unrelated.pid, started_at=old_ts,
                   created_at=old_ts, state="running")
        self.files("stale", ".json").write_text(json.dumps(rec))

        status = self.cli("status", "--json")
        self.assertEqual(status.returncode, 0, status.stdout + status.stderr)
        rows = {row["name"]: row for row in json.loads(status.stdout)["jobs"]}
        self.assertEqual(rows["stale"]["state"], "gone", f"reused PID misreported as {rows['stale']['state']!r}")

        stopped = self.cli("stop", "stale")
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertIsNone(unrelated.poll(), "herdr-job stop killed an unrelated process group via reused PID")

    def test_wait_foreground_closes_its_watcher_on_a_signal(self) -> None:
        self.run_job("long", "sleep", "600")
        for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            with self.subTest(signal=signum.name):
                waiter = subprocess.Popen([sys.executable, "-B", str(JOB), "wait", "long", "--foreground"],
                                          env=self.env(HERDR_JOB_POLL_S="30"), text=True,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.addCleanup(waiter.kill)
                time.sleep(0.5)
                os.kill(waiter.pid, signum)
                out, err = waiter.communicate(timeout=20)
                self.assertEqual(waiter.returncode, 0, err)
                self.assertIn(f"stopped by {signum.name}; the jobs were not touched", out)
        self.assertEqual(self.record("long")["state"], "running")

    def test_ctrl_c_reaches_the_job(self) -> None:
        self.run_job("hold", "sleep", "600")
        pgid = self.wait_for(lambda: self.record("hold").get("job_pgid"), what="the job's process group")
        os.killpg(pgid, signal.SIGINT)
        self.assertIn("RESULT: BLOCKED exit 130", self.wait("hold").stdout)
        self.assertEqual(self.record("hold")["state"], "failed")

    def test_a_moved_pane_is_followed_by_label_and_shell(self) -> None:
        # herdr-layout moved the tab's pane: a new ID, the same shell (PID) and label.
        self.run_job("moved", "sleep", "600")
        self.wait_for(lambda: self.record("moved").get("job_pgid"), what="the job to start")
        with self.edit_state() as state:
            state["panes"]["w1:p9"] = state["panes"].pop("w1:p2")
            state["panes"]["w1:p9"]["tab_id"] = "w1:t9"
        row = json.loads(self.cli("status", "moved", "--json").stdout)["jobs"][0]
        self.assertEqual((row["window_open"], row["state"]), (True, "running"))
        self.assertEqual((row["pane_id"], row["tab_id"], row["workspace_id"]), ("w1:p9", "w1:t9", WORKSPACE))
        self.assertEqual((self.record("moved")["pane_id"], self.record("moved")["tab_id"]), ("w1:p9", "w1:t9"))
        # A pane with the label whose shell is another is not the job's.
        with self.edit_state() as state:
            state["panes"]["w1:p10"] = {**state["panes"]["w1:p9"], "pid": 1}
        done = self.cli("stop", "moved")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w1:p9"])
        self.assertIn("w1:p10", self.load()["panes"])

    def test_a_moved_pane_closes_itself_and_reports_where_it_is(self) -> None:
        # The runner's inherited HERDR_PANE_ID (w1:p2) is gone after the move: its title and auto-close follow
        # the pane by label and shell PID.
        gate = self.tmp / "gate"
        self.run_job("roam", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done")
        self.wait_for(lambda: self.record("roam").get("job_pgid"), what="the job to start")
        with self.edit_state() as state:
            state["panes"]["w1:p9"] = {**state["panes"].pop("w1:p2"), "tab_id": "w1:t9"}
        gate.touch()
        self.assertIn("RESULT: done", self.wait("roam").stdout)
        self.wait_for(lambda: "w1:p9" not in self.load()["panes"], what="the moved tab to close itself")
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w1:p9"])
        titles = [(row[2], row[row.index("--title") + 1]) for row in self.calls("pane", "report-metadata")
                  if "--title" in row]
        self.assertEqual(titles[-1][0], "w1:p9")
        self.assertTrue(titles[-1][1].startswith("job-roam: sh finished at"), titles)

    def test_a_moved_pane_answering_its_former_id_is_recorded_where_it_is(self) -> None:
        # Herdr 0.9.5 answers a moved pane's former ID (pane get, process-info, close) with the moved pane: the
        # record follows to its current IDs on the first read.
        self.run_job("alias", "sleep", "600")
        self.wait_for(lambda: self.record("alias").get("job_pgid"), what="the job to start")
        with self.edit_state() as state:
            state["panes"]["w2:p1"] = {**state["panes"].pop("w1:p2"), "tab_id": "w2:t1", "workspace_id": "w2"}
            state["aliases"] = {"w1:p2": "w2:p1"}
        row = json.loads(self.cli("status", "alias", "--json").stdout)["jobs"][0]
        self.assertEqual((row["window_open"], row["pane_id"], row["tab_id"], row["workspace_id"]),
                         (True, "w2:p1", "w2:t1", "w2"))
        self.assertEqual(self.record("alias")["pane_id"], "w2:p1")
        self.assertEqual(self.cli("stop", "alias").returncode, 0)
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w2:p1"])

    def test_an_id_reused_by_another_pane_is_never_closed(self) -> None:
        # Herdr reuses pane IDs (after a restart): a pane with the job's old ID that is not the job's (another
        # label, or the label with another shell) is never closed by clean, a new run or stop.
        holder = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(holder.wait)
        self.addCleanup(holder.kill)
        with self.edit_state() as state:
            state["pids"].append(holder.pid)
        for label in ("user-editor", "job-build"):
            with self.subTest(label=label):
                self.run_job("build", "false", extra=("--keep-open",))
                pane = self.record("build")["pane_id"]
                self.wait("build")
                self.wait_for(lambda pane=pane: "fake shell idle" in self.output(pane), what="the login shell")
                with self.edit_state() as state:
                    state["panes"][pane] = {**state["panes"][pane], "label": label, "pid": holder.pid}
                self.assertEqual(self.cli("status", "build").stdout.split("\t")[3], "tab closed")
                cleaned = self.cli("clean", "build")
                self.assertEqual(cleaned.returncode, 0, cleaned.stdout + cleaned.stderr)
                self.assertEqual(cleaned.stdout, "build: failed; no tab; removed build.log, build.result, build.json\n")
                self.assertIn(pane, self.load()["panes"])
                self.assertEqual(self.calls("pane", "close"), [])
                with self.edit_state() as state:
                    del state["panes"][pane]  # the user closes their own pane
        # A new run over a failed one whose ID another pane took: the run replaces the record, not that pane.
        self.run_job("api", "false", extra=("--keep-open",))
        self.wait("api")
        self.wait_for(lambda: "fake shell idle" in self.output(self.record("api")["pane_id"]), what="the login shell")
        pane = self.record("api")["pane_id"]
        with self.edit_state() as state:
            state["panes"][pane] = {**state["panes"][pane], "label": "user-editor", "pid": holder.pid}
        replaced = self.run_job("api", "true")
        self.assertNotIn("closed the tab of its previous run", replaced.stdout)
        self.assertIn(pane, self.load()["panes"])
        self.assertNotIn(pane, [row[2] for row in self.calls("pane", "close")])
        self.wait("api")

    def test_a_launch_without_a_shell_pid_is_refused(self) -> None:
        # No shell PID, nothing could ever prove the tab is the job's: the launch fails and closes its new tab.
        with self.edit_state() as state:
            state["no_pid"] = True
        done = self.cli("run", "nopid", "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIn("names no shell for w1:p2", done.stderr)
        self.assertEqual([row[2] for row in self.calls("pane", "close")], ["w1:p2"])
        self.assertFalse(self.files("nopid", ".json").exists())

    def test_stop_escalates_on_a_group_the_runner_names_after_the_stop_read_the_record(self) -> None:
        # The race: the runner records job_pgid just after `stop` read the record without it. The group ignores
        # SIGTERM and SIGHUP; the stop still kills it.
        directory = self.state_home / "mux-job/herdr"
        directory.mkdir(parents=True, mode=0o700)
        path = directory / "race.json"
        path.write_text(json.dumps({"backend": "herdr", "name": "race", "token": "abad1dea", "cwd": str(self.cwd),
                                    "command": ["sh"], "summary": "sh", "keep_open": False, "state": "running",
                                    "created_at": time.time() - 2, "started_at": time.time() - 1,
                                    "runner_pid": os.getpid()}))
        path.chmod(0o600)
        pid = stubborn_group()
        named = threading.Event()

        def runner_names_the_group() -> None:
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                data = json.loads(path.read_text())
                if data.get("stopping_at"):
                    data["job_pgid"] = pid
                    temp = path.with_suffix(".tmp")
                    temp.write_text(json.dumps(data))
                    temp.replace(path)
                    named.set()
                    return
                time.sleep(0.01)

        thread = threading.Thread(target=runner_names_the_group, daemon=True)
        thread.start()
        done = self.cli("stop", "race", HERDR_JOB_STOP_S="0.3")
        thread.join(5)
        self.assertTrue(named.is_set())
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.wait_for(lambda: not alive(pid), timeout=5, what="SIGKILL to reach the late-named group")
        self.assertEqual(self.record("race")["state"], "stopped")

    def test_log_lines_and_cap(self) -> None:
        script = "i=0; while [ $i -lt 400 ]; do echo \"line $i $(printf '%040d' 0)\"; i=$((i+1)); done"
        self.run_job("big", "sh", "-c", script, HERDR_JOB_LOG_MAX_BYTES="8192")
        self.wait("big")
        log, older = self.files("big", ".log"), self.files("big", ".log.1")
        self.assertTrue(older.exists())
        self.assertLessEqual(log.stat().st_size + older.stat().st_size, 8192 + 200)
        self.assertTrue(log.read_text().startswith("[mux-job: earlier output is in big.log.1; older output was dropped]\n"))
        tail = self.cli("log", "big", "--lines", "2")
        self.assertEqual([line.split()[1] for line in tail.stdout.splitlines()], ["398", "399"])

    def test_a_missing_program_fails_with_127(self) -> None:
        self.run_job("ghost", "no-such-program-xyz")
        self.assertIn("RESULT: BLOCKED exit 127", self.wait("ghost").stdout)
        self.assertIn("cannot run no-such-program-xyz", self.files("ghost", ".log").read_text())

    def test_names_and_usage(self) -> None:
        self.assertEqual(self.cli("run", "Bad_Name", "--", "true").returncode, 2)
        self.assertEqual(self.cli("run", "ok").returncode, 2)
        self.assertEqual(self.cli("status", "nope").returncode, 1)
        self.assertEqual(self.cli("log", "nope").returncode, 1)
        outside = self.cli("run", "x", "--", "true", HERDR_PANE_ID="")
        self.assertEqual(outside.returncode, 1)
        self.assertIn("pass --workspace (an ID or a label)", outside.stderr)
        explicit = self.cli("run", "x", "--workspace", WORKSPACE, "--", "true", HERDR_PANE_ID="")
        self.assertEqual(explicit.returncode, 0, explicit.stderr)

    def test_workspace_takes_an_id_or_a_label_as_on_rex(self) -> None:
        """Issue #141: --workspace by ID, else by a unique label (Rex takes a session's ID or label); `tab create`
        gets the ID. An unknown or ambiguous label opens nothing."""
        labeled = self.cli("run", "x", "--cwd", str(self.cwd), "--workspace", "work", "--", "true", HERDR_PANE_ID="")
        self.assertEqual(labeled.returncode, 0, labeled.stderr)
        self.assertEqual(self.calls("tab", "create")[-1][:4], ["tab", "create", "--workspace", WORKSPACE])
        self.wait("x")
        state = json.loads(self.state.read_text())
        state["workspaces"] = [{"workspace_id": WORKSPACE, "label": "work"}, {"workspace_id": "w2", "label": "work"}]
        self.state.write_text(json.dumps(state))
        before = len(self.calls("tab", "create"))
        for value, message in (("work", "labels more than one Herdr workspace (w1, w2): pass its ID"),
                               ("nowhere", "no Herdr workspace 'nowhere'")):
            with self.subTest(value=value):
                done = self.cli("run", "y", "--workspace", value, "--", "true", HERDR_PANE_ID="")
                self.assertEqual(done.returncode, 1)
                self.assertIn(message, done.stderr)
        self.assertEqual(len(self.calls("tab", "create")), before)

    def test_notify_is_accepted_and_the_end_is_notified_either_way(self) -> None:
        """Issue #141 (docs/mux.md: Herdr always notifies, so --notify changes nothing there)."""
        self.run_job("quiet", "true")
        self.run_job("loud", "true", extra=("--notify",))
        # wait returns at the first of its jobs to end, and a runner notifies after it records its end.
        self.wait("quiet")
        self.wait("loud")
        self.wait_for(lambda: len(self.notices()) >= 2, what="both end notifications")
        self.assertEqual(sorted(title for title, _, _ in self.notices()), ["Job loud done", "Job quiet done"])

    def test_the_neutral_knob_wins_over_its_herdr_alias(self) -> None:
        with mock.patch.dict(os.environ, {"MUX_JOB_STOP_S": "3", "HERDR_JOB_STOP_S": "7", "HERDR_JOB_POLL_S": "9",
                                          "MUX_JOB_HERDR": "/neutral/herdr", "HERDR_JOB_HERDR": "/alias/herdr"}):
            backend = job.Herdr()
            self.assertEqual((backend.knob("STOP_S"), backend.knob("POLL_S")), (3.0, 9.0))
            self.assertEqual(job.herdr_bin(), "/neutral/herdr")

    def test_stop_reads_the_record_first_with_no_herdr_call_when_already_done(self) -> None:
        """Parity with test_mux_rex_job's record-first stop."""
        self.run_job("done", "true")
        self.wait("done")
        self.wait_for(lambda: self.calls("pane", "close"), what="the runner closing its tab")
        time.sleep(0.3)
        before = len(self.calls())
        stopped = self.cli("stop", "done")
        self.assertEqual(stopped.returncode, 0, stopped.stderr)
        self.assertEqual(len(self.calls()), before, self.calls()[before:])

    # ownership and expiry (the rules are the core's, test_mux_rex_job.py covers them in full) ----------

    def open_lane(self, lane: str) -> Path:
        directory = self.state_home / "herdr-lane"
        directory.mkdir(parents=True, exist_ok=True)
        path = directory / f"{lane}.mirror"
        path.write_text(json.dumps({"lane": lane, "generation": "g1"}))
        return path

    def names(self) -> list[str]:
        return sorted(path.stem for path in (self.state_home / "mux-job/herdr").glob("*.json"))

    def test_owner_lane_clean_and_overwrite_guard_on_herdr(self) -> None:
        lane = self.open_lane("lane-b")
        self.run_job("theirs", "false", LOOMATIC_LANE="lane-b", LOOMATIC_LANE_GENERATION="g1")
        self.run_job("gone", "true", extra=("--workspace", WORKSPACE), HERDR_PANE_ID="w9:p9")
        for name in ("theirs", "gone"):  # wait ends at the first of its jobs
            self.wait(name)
        record = self.record("theirs")
        self.assertEqual((record["owner_lane"], record["owner_generation"], record["owner_pane"]),
                         ("lane-b", "g1", CALLER))
        owners = {row.split("\t")[0]: row.split("\t")[4] for row in self.cli("status").stdout.splitlines()}
        self.assertEqual(owners, {"theirs": "owner lane-b", "gone": "owner w9:p9 (pane gone)"})
        refused = self.cli("run", "theirs", "--", "true", LOOMATIC_LANE="lane-a")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("theirs is a finished job (failed) of lane lane-b, which is still open", refused.stderr)
        self.assertIn("for example theirs-2", refused.stderr)
        cleaned = self.cli("clean", LOOMATIC_LANE="lane-a")
        self.assertEqual(cleaned.stdout.splitlines()[-1][:36], "left 2 jobs of other owners alone (i")
        self.assertEqual(self.names(), ["gone", "theirs"])
        lane.unlink()
        owners = {row.split("\t")[0]: row.split("\t")[4] for row in self.cli("status").stdout.splitlines()}
        self.assertEqual(owners["theirs"], "owner lane-b (closed)")
        self.run_job("theirs", "true", LOOMATIC_LANE="lane-a")
        self.wait("theirs")

    def test_prune_and_the_automatic_prune_switch_on_herdr(self) -> None:
        directory = self.state_home / "mux-job/herdr"
        directory.mkdir(parents=True, mode=0o700)
        ended = time.time() - 9 * 86400

        def expired(name: str) -> None:
            (directory / f"{name}.json").write_text(json.dumps({"name": name, "token": "t", "state": "failed",
                                                                 "ended_at": ended, "summary": "sh"}))

        expired("old")
        self.assertEqual(self.cli("prune", "--dry-run").stdout.split(";")[0], "old: failed, ended 9.0 d ago (expired)")
        for env in ({"HERDR_JOB_AUTO_PRUNE": "0"}, {"MUX_JOB_AUTO_PRUNE": "0"}):
            with self.subTest(env=env):
                self.cli("clean", "nope", **env)  # a named clean (a bare one would take the failed job itself)
                self.assertEqual(self.names(), ["old"])
        cleaned = self.cli("clean", "nope")
        self.assertIn("mux-job: pruned 1 expired job (old;", cleaned.stderr)
        self.assertEqual(self.names(), [])

    # the launchers -------------------------------------------------------------------------

    def test_herdr_job_and_mux_job_on_the_herdr_backend(self) -> None:
        direct = self.cli("run", "tool", "--", "true", program=TOOL)
        self.assertEqual(direct.returncode, 0, direct.stderr)
        self.assertIn("RESULT: done", self.cli("wait", "tool", "--foreground", program=TOOL).stdout)
        # mux-job in a Herdr pane execs herdr-job (found on PATH), mapping MUX_JOB_* onto HERDR_JOB_*.
        in_lane = self.cli("run", "lint", "--", "true", program=LAUNCHER, LOOMATIC_LANE="lane-x",
                           LOOMATIC_LANE_ALLOW="", MUX_BACKEND="", HERDR_JOB_POLL_S="", MUX_JOB_POLL_S="0.05")
        self.assertEqual(in_lane.returncode, 0, in_lane.stderr)
        self.assertIn("in tab job-lint", in_lane.stdout)
        self.assertIn("RESULT: done", self.cli("wait", "lint", "--foreground", program=LAUNCHER,
                                               LOOMATIC_LANE="lane-x", MUX_BACKEND="herdr").stdout)
        typed = self.calls("pane", "run")[-1][3]
        self.assertIn("MUX_JOB_POLL_S=0.05", shlex.split(typed))
        listing = self.cli("status", program=LAUNCHER, MUX_BACKEND="herdr")
        self.assertEqual(listing.returncode, 0, listing.stderr)
        self.assertEqual(sorted(line.split("\t")[0] for line in listing.stdout.splitlines()), ["lint", "tool"])

    def test_summaries_match_the_rex_backend(self) -> None:
        self.assertEqual(job.summarize(["env", "A=1", "pnpm", "test", "--", "--token=x"]), "pnpm test")
        self.assertFalse(hasattr(job.core, "B"), "no module-global backend: JobCore(backend) holds it")

    def test_fable_b4_lane_job_runs_with_lane_exec_guard_in_fresh_shell(self) -> None:
        """fable-b #4 (Herdr): a job started from a lane must run with the lane's exec-time guard and lane markers
        even when the job's Herdr tab starts as a fresh shell without caller lane variables."""
        with self.edit_state() as state:
            state["fresh_shell"] = True
        shims = str(LIB / "mux_lane/shims")
        probe = ("import json, os, sys; "
                 "open(sys.argv[1], 'w').write(json.dumps({"
                 "'path0': (os.environ.get('PATH') or '').split(os.pathsep)[0], "
                 "'lane': os.environ.get('LOOMATIC_LANE'), "
                 "'allow': os.environ.get('LOOMATIC_LANE_ALLOW'), "
                 "'shims': os.environ.get('LOOMATIC_LANE_SHIMS'), "
                 "'keys': [v for k, v in sorted(os.environ.items()) if k.startswith('GIT_CONFIG_KEY_')]"
                 "}))")
        lane_out = self.tmp / "lane-env.json"
        self.run_job("guarded", sys.executable, "-c", probe, str(lane_out),
                     LOOMATIC_LANE="lane-a", LOOMATIC_LANE_ALLOW="merge")
        self.wait("guarded")
        seen = json.loads(lane_out.read_text())
        self.assertEqual(seen["path0"], shims, seen)
        self.assertEqual(seen["lane"], "lane-a", seen)
        self.assertEqual(seen["allow"], "", seen)
        self.assertEqual(seen["shims"], shims, seen)
        self.assertIn("hook.loomatic-lane-guard.event", seen["keys"], seen)

        # A coordinator's job stays unguarded.
        coord_out = self.tmp / "coord-env.json"
        self.run_job("coord", sys.executable, "-c", probe, str(coord_out))
        self.wait("coord")
        coord_seen = json.loads(coord_out.read_text())
        self.assertIsNone(coord_seen["lane"], coord_seen)
        self.assertNotEqual(coord_seen["path0"], shims, coord_seen)


def stubborn_group() -> int:
    """A process ignoring SIGTERM and SIGHUP in its own process group (pgid == pid), orphaned so launchd or init
    reaps it once killed: its PID."""
    ignorer = (f"{shlex.quote(sys.executable)} -c 'import signal, time; "
               "signal.signal(signal.SIGTERM, signal.SIG_IGN); signal.signal(signal.SIGHUP, signal.SIG_IGN); "
               "time.sleep(600)'")
    out = subprocess.run([sys.executable, "-c", "import subprocess, sys; "
                          "p = subprocess.Popen(sys.argv[1], shell=True, start_new_session=True, "
                          "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL); "
                          "print(p.pid)", f"exec {ignorer}"], capture_output=True, text=True, check=True, timeout=30)
    time.sleep(0.5)  # its handlers are set
    return int(out.stdout.strip())


def alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    try:  # a zombie is gone too
        state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    except OSError:
        return True
    return bool(state) and not state.startswith("Z")



def group_alive(pgid: int) -> bool:
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True

if __name__ == "__main__":
    unittest.main()
