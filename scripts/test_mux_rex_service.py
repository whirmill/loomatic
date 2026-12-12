#!/usr/bin/env python3
"""mux-service on Rex (mux/lib/mux_rex/service.py) against a fake rex CLI.

The fake records every call and keeps its sessions, windows and blocks in a JSON state file. Its
`window new` really starts the window's command (the runner) in its own process group, with its output
in a file that `capture` prints (program status reports stripped, as Rex's text capture does);
`send-key ctrl+c` interrupts that process group and `block close` hangs it up. So start, the runner's
readiness watch, respawn, Ctrl-C, stop and restart run end to end, with temporary state only.
"""
from __future__ import annotations

import base64
import calendar
import contextlib
import fcntl
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import time
import unittest
from collections.abc import Iterator
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
LIB = ROOT / "mux/lib"
SERVICE = LIB / "mux_rex/service.py"
LAUNCHER = ROOT / "mux/bin/mux-service"
SESSION = "session:01-test"
CALLER = "block:00-caller"
OSC = re.compile(r"\x1b\]7501;([^\x1b\x07]*)(?:\x1b\\|\x07)")
OSC9 = re.compile(r"\x1b\]9;([^\x07]*)\x07")

sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "scripts"))
import bytecode_snapshot  # noqa: E402
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402

# mux-service never follows `rex events`, so this fake has no event stream to guard: each call ends at once. It
# still registers the windows' process groups and has the strict session scoping (FAKE_REX_STRICT_SESSION).
FAKE_REX = hygiene.fake(r'''#!/usr/bin/env python3
import fcntl, json, os, re, signal, subprocess, sys, time
from pathlib import Path

STATE = Path(os.environ["FAKE_REX_STATE"])
OSC = re.compile(r"\x1b\](?:7501|9);[^\x1b\x07]*(?:\x1b\\|\x07)")
# @fake-rex-hygiene@


def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    try:  # a zombie of ours counts as gone
        return os.waitpid(pid, os.WNOHANG) == (0, 0)
    except ChildProcessError:
        return True


def main(argv):
    raw = list(argv)
    if os.environ.get("FAKE_REX_REQUIRE_AUTOSTART") == "1" and raw[:1] != ["--autostart=false"]:
        print(f"fake rex: missing --autostart=false in {raw}", file=sys.stderr)
        return 2
    if argv[:1] == ["--autostart=false"]:
        argv = argv[1:]
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(STATE.read_text())
        with open(state["log"], "a") as log:
            log.write(json.dumps(raw) + "\n")
        argv, code = strict_scope(argv, state["blocks"], state["session"])
        code = run(state, argv) if code is None else code
        # Atomically, under the lock: the test polls this file unlocked, and a truncate-then-write lets it read "".
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
    return code


def missing(block):
    print(f'Error: block target "{block}" not found', file=sys.stderr)
    return 3


def option(argv, flag):
    return argv[argv.index(flag) + 1] if flag in argv else None


def run(state, argv):
    blocks = state["blocks"]
    if argv[:2] == ["whoami", "--json"]:
        if not os.environ.get("REX_BLOCK"):
            print("Error: no session", file=sys.stderr)
            return 1
        print(json.dumps({"session_id": state["session"], "block_id": os.environ["REX_BLOCK"]}))
        return 0
    if argv[:2] == ["ls", "--json"]:
        print(json.dumps({"sessions": state.get("sessions", [])}))
        return 0
    if argv[:2] == ["hosts", "--json"]:
        print(json.dumps({"hosts": state.get("hosts", [])}))
        return 0
    if argv[:2] == ["window", "ls"]:
        session = option(argv, "-s")
        sessions = state.get("sessions", [])
        if session and state.get("strict_sessions") and not any(s.get("session_id") == session for s in sessions):
            print(f'Error: session target "{session}" not found', file=sys.stderr)
            return 3
        wins = [w for w in state["windows"] if w["session"] == session]
        if not wins and (session in state.get("windowless_sessions", []) or state.get("windowless_error")):
            print("Error: session has no windows", file=sys.stderr)
            return 1
        print(json.dumps({"windows": wins}))
        return 0
    if argv[:1] == ["new"]:
        if state.get("fail_window_new") or state.get("fail_new"):
            print("Error: refused", file=sys.stderr)
            return 1
        delay = float(state.get("new_delay_s") or 0)
        if delay > 0:
            time.sleep(delay)
        split = argv.index("--")
        options, command = argv[1:split], argv[split + 1:]
        cwd, win_label = option(options, "-c"), option(options, "--window")
        env = dict(os.environ)
        rest = list(options)
        while "--env" in rest:
            at = rest.index("--env")
            key, _, value = rest[at + 1].partition("=")
            env[key] = value
            del rest[at:at + 2]
        sess_label = [word for word in rest if not word.startswith("-") and word not in (cwd, win_label)][0]
        state["serial"] += 1
        n = state["serial"]
        session, block, window = f"session:{n:02d}-{sess_label}", f"block:{n:02d}", f"window:{n:02d}"
        env["REX_BLOCK"] = block
        out = Path(state["dir"]) / f"{block}.out"
        with open(out, "ab") as handle:
            child = subprocess.Popen(command, cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=handle,
                                     stderr=subprocess.STDOUT, start_new_session=True)
        hygiene_register(f"pgid {child.pid}")
        state.setdefault("sessions", []).append({"session_id": session, "label": sess_label})
        blocks[block] = {"window_id": window, "session": session, "pid": child.pid, "out": str(out)}
        state["windows"].append({"window_id": window, "label": win_label, "session": session})
        state["pids"].append(child.pid)
        made = {"window_id": window, "block_ids": [block], "revision": n}
        print(json.dumps({"session_id": session, "initial_windows": [made]}))
        return 0
    if argv[:2] == ["window", "new"]:
        if state.get("fail_window_new"):
            print("Error: refused", file=sys.stderr)
            return 1
        split = argv.index("--")
        options, command = argv[2:split], argv[split + 1:]
        session, cwd = option(options, "-s"), option(options, "-c")
        sessions = state.get("sessions", [])
        if session and state.get("strict_sessions") and not any(s.get("session_id") == session for s in sessions):
            print(f'Error: session target "{session}" not found', file=sys.stderr)
            return 3
        env = dict(os.environ)
        rest = list(options)
        while "--env" in rest:
            at = rest.index("--env")
            key, _, value = rest[at + 1].partition("=")
            env[key] = value
            del rest[at:at + 2]
        label = [word for word in rest if not word.startswith("-") and word not in (session, cwd)][0]
        state["serial"] += 1
        block, window = f"block:{state['serial']:02d}", f"window:{state['serial']:02d}"
        env["REX_BLOCK"] = block
        out = Path(state["dir"]) / f"{block}.out"
        with open(out, "ab") as handle:
            child = subprocess.Popen(command, cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=handle,
                                     stderr=subprocess.STDOUT, start_new_session=True)
        hygiene_register(f"pgid {child.pid}")
        blocks[block] = {"window_id": window, "session": session, "pid": child.pid, "out": str(out)}
        state["windows"].append({"window_id": window, "label": label, "session": session})
        if session in state.get("windowless_sessions", []):
            state["windowless_sessions"].remove(session)
        state["pids"].append(child.pid)
        print(json.dumps({"window_id": window, "block_ids": [block], "revision": state["serial"]}))
        return 0
    if argv[:2] == ["block", "inspect"]:
        block = argv[2]
        if block not in blocks:
            return missing(block)
        print(json.dumps({"block": {"block_id": block, "window_id": blocks[block]["window_id"]}}))
        return 0
    if argv[:2] == ["block", "call"]:
        block = option(argv, "-b")
        if block not in blocks:
            return missing(block)
        pid = blocks[block].get("pid")
        running = alive(pid) if pid else blocks[block].get("running", True)
        print(json.dumps({"foreground": {"pid": pid or 1, "name": "x"} if running else None,
                          "last_exit": None if running else {"code": 0}}))
        return 0
    if argv[0] == "capture":
        block = option(argv, "-b")
        if block not in blocks:
            return missing(block)
        text = Path(blocks[block]["out"]).read_text(errors="replace") if blocks[block].get("out") else ""
        print(OSC.sub("", text).rstrip("\n"))
        return 0
    if argv[0] == "send-key":
        block = option(argv, "-b")
        if block not in blocks:
            return missing(block)
        if argv[-1] == "ctrl+c" and blocks[block].get("pid") and not state.get("ignore_ctrl_c"):
            try:
                os.killpg(blocks[block]["pid"], signal.SIGINT)
            except (ProcessLookupError, PermissionError):
                pass
        return 0
    if argv[:2] == ["block", "close"]:
        block = argv[2]
        if block not in blocks:
            return missing(block)
        if blocks[block].get("pid"):
            try:
                os.killpg(blocks[block]["pid"], signal.SIGHUP)
            except (ProcessLookupError, PermissionError):
                pass
        window = blocks.pop(block)["window_id"]
        state["windows"] = [w for w in state["windows"] if w["window_id"] != window]
        return 0
    print(f"fake rex: unexpected {argv}", file=sys.stderr)
    return 2


sys.exit(main(sys.argv[1:]))
''')

# The login shell the runner execs when the service ends for good: it says so and keeps the window busy.
FAKE_SHELL = "#!/bin/sh\necho 'fake shell idle'\nexec sleep 600\n"


def reports(text: str) -> list[tuple[str, str]]:
    """(state, decoded msg) of every program status report in the output."""
    found = []
    for body in OSC.findall(text):
        pairs = dict(pair.split("=", 1) for pair in body.split(":"))
        msg = base64.b64decode(pairs["msg"]).decode() if "msg" in pairs else ""
        found.append((pairs["state"], msg))
    return found


class RexServiceTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = hygiene.mkdtemp("mux rex service ")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.addCleanup(self.kill_spawned)
        self.state_home = self.tmp / "state"
        self.cwd = self.tmp / "project dir"
        self.cwd.mkdir()
        self.rex = self.tmp / "bin/rex"
        self.rex.parent.mkdir()
        self.rex.write_text(FAKE_REX)
        self.rex.chmod(0o755)
        self.shell = self.tmp / "bin/fake-shell"
        self.shell.write_text(FAKE_SHELL)
        self.shell.chmod(0o755)
        self.state = self.tmp / "rex-state.json"
        self.log = self.tmp / "rex-calls.jsonl"
        self.log.touch()
        self.save({"session": SESSION, "sessions": [{"session_id": SESSION, "label": "work"}], "serial": 0,
                   "blocks": {}, "windows": [], "pids": [], "dir": str(self.tmp), "log": str(self.log)})

    def save(self, state: dict) -> None:
        self.state.write_text(json.dumps(state))  # setUp only, before any process; changes go through edit_state

    def load(self) -> dict:
        # Safe unlocked: the fake replaces the state file atomically.
        return json.loads(self.state.read_text())

    @contextlib.contextmanager
    def edit_state(self) -> Iterator[dict]:
        """Change the fake's state under its lock and replace it atomically, as the fake does: a supervisor may be
        calling the fake at the same time."""
        with self.state.with_suffix(".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            state = json.loads(self.state.read_text())
            yield state
            scratch = self.state.with_name(self.state.name + ".tmp")
            scratch.write_text(json.dumps(state))
            os.replace(scratch, self.state)

    def kill_spawned(self) -> None:
        for pid in self.load()["pids"]:
            try:
                os.killpg(pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):
                pass

    def env(self, **extra: str) -> dict[str, str]:
        base = {"PATH": system_path(), "HOME": str(self.tmp / "home"), "XDG_STATE_HOME": str(self.state_home),
                "MUX_SERVICE_REX": str(self.rex), "FAKE_REX_STATE": str(self.state),
                "FAKE_REX_REQUIRE_AUTOSTART": "1", "SHELL": str(self.shell),
                "REX_BLOCK": CALLER, "MUX_SERVICE_POLL_S": "0.05", "MUX_SERVICE_FAST_S": "1",
                "MUX_SERVICE_BACKOFF_MAX_S": "0.4", "MUX_SERVICE_STOP_S": "5", **hygiene.env()}
        base.update(extra)
        return {key: value for key, value in base.items() if value != ""}

    def cli(self, *args: str, program: Path = SERVICE, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, "-B", str(program), *args], env=self.env(**env), text=True,
                              capture_output=True, check=False, timeout=60)

    def start(self, name: str, *command: str, ready: str | None = None, respawn: str | None = None,
              timeout: str = "10", **env: str) -> subprocess.CompletedProcess[str]:
        args = ["start", name, "--cwd", str(self.cwd), "--timeout-s", timeout]
        if ready:
            args += ["--ready", ready]
        if respawn:
            args += ["--respawn", respawn]
        return self.cli(*args, "--", *command, **env)

    def raw_calls(self) -> list[list[str]]:
        return [json.loads(line) for line in self.log.read_text().splitlines() if line.strip()]

    def calls(self, *prefix: str) -> list[list[str]]:
        rows = [row[1:] if row[:1] == ["--autostart=false"] else row for row in self.raw_calls()]
        return [row for row in rows if row[:len(prefix)] == list(prefix)]

    def record(self, name: str) -> dict | None:
        path = self.state_home / "mux-service/rex" / f"{name}.json"
        return json.loads(path.read_text()) if path.exists() else None

    def output(self, block: str) -> str:
        path = self.tmp / f"{block}.out"
        return path.read_text(errors="replace") if path.exists() else ""

    def wait_for(self, check, timeout: float = 10.0, what: str = "condition"):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = check()
            if value:
                return value
            time.sleep(0.05)
        self.fail(f"timed out waiting for {what}")

    def until_up(self, gate: Path, limit_s: int = 60) -> str:
        """A shell fragment for a command that prints its --ready line and then exits: it holds each run
        until the runner has reported it up (one idle or done report per run in the block's output) and
        the test has created gate, at most limit_s seconds. The runner sees the ready line only through a
        `rex capture` poll and `start` polls the record, so a command that exits a fixed sleep after its
        ready line races both and, under load, "exited before it was ready"."""
        out = f'{shlex.quote(str(self.tmp))}/"$REX_BLOCK".out'
        ups = f"ups=$(grep -Eo 'state=(idle|done)' {out} | wc -l)"
        runs = f"runs=$(grep -Eo '[)]: run [0-9]+ ' {out} | wc -l)"  # macOS wc pads: compare unquoted
        return (f"n=0; until {{ {ups}; {runs}; [ $ups -ge $runs ] && [ -e {shlex.quote(str(gate))} ]; }} "
                f"|| [ $n -ge {limit_s * 20} ]; do sleep 0.05; n=$((n+1)); done")

    def assert_stopped(self, name: str) -> dict:
        """`stop` keeps a stopped record: the launch specification `restart` needs, no block or runner."""
        record = self.record(name)
        self.assertIsNotNone(record, f"{name}: stop keeps a stopped record")
        assert record is not None
        self.assertTrue(record.get("stopped_at"), record)
        for key in ("block_id", "window_id", "runner_pid", "runner_started", "shell_pid", "stopping_at", "gone_at"):
            self.assertNotIn(key, record)
        self.assertTrue(record.get("cwd") and record.get("command"), record)
        return record

    def stop(self, name: str) -> subprocess.CompletedProcess[str]:
        done = self.cli("stop", name)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        return done

    # Start -----------------------------------------------------------------------------------

    def test_start_with_ready_opens_services_session_and_waits(self) -> None:
        done = self.start("web", "sh", "-c", "sleep 0.3; echo 'serving on 127.0.0.1:8000'; exec sleep 600",
                          ready=r"serving on \S+")
        self.assertEqual(done.returncode, 0, done.stderr)
        svc_session = "session:01-services"
        self.assertIn(f"started web: session {svc_session}, window window:01, block block:01; "
                      "stop with: mux-service stop web", done.stdout)
        self.assertEqual(len(self.calls("whoami")), 0, "default start targets 'services' without whoami")
        self.assertEqual(len(self.calls("new")), 1, "first service creates 'services' directly with no idle shell")
        self.assertEqual(len(self.calls("window", "new")), 0)
        new = self.calls("new")[0]
        split = new.index("--")
        options, command = new[:split], new[split + 1:]
        self.assertEqual(options[:6], ["new", "services", "--window", "svc-web", "-c", str(self.cwd.resolve())])
        for flag in ("--interactive", "--json", f"MUX_SERVICE_REX={self.rex}",
                     f"XDG_STATE_HOME={self.state_home}", "MUX_SERVICE_FAST_S=1", "MUX_SERVICE_POLL_S=0.05"):
            self.assertIn(flag, options)
        # The runner keeps the window by exec'ing a login shell; --keep-open would leave a dead block behind.
        self.assertNotIn("--keep-open", options)
        record = self.record("web")
        assert record is not None
        self.assertEqual(command[:5], [sys.executable, "-B", str(SERVICE), "run", "web"])
        self.assertEqual(command[5:8], ["--token", record["token"], "--"])
        self.assertEqual(command[8:], ["sh", "-c", "sleep 0.3; echo 'serving on 127.0.0.1:8000'; exec sleep 600"])
        self.assertEqual((record["health"], record["block_id"], record["window_id"], record["session_id"],
                          record["session_label"]),
                         ("up", "block:01", "window:01", svc_session, "services"))
        self.assertEqual(record["backend"], "rex")
        self.assertEqual([state for state, _ in reports(self.output("block:01"))], ["working", "idle"])
        self.assertEqual(OSC9.findall(self.output("block:01")), [])
        # Second service reuses the existing 'services' session via window new --focus=false.
        done2 = self.start("worker", "sh", "-c", "exec sleep 600")
        self.assertEqual(done2.returncode, 0, done2.stderr)
        self.assertEqual(len(self.calls("new")), 1, "second service reuses 'services'")
        wnew = self.calls("window", "new")[0]
        wopts = wnew[:wnew.index("--")]
        self.assertEqual(wopts[:5], ["window", "new", "svc-worker", "-s", svc_session])
        self.assertIn("--focus=false", wopts)
        self.assertNotIn("--keep-open", wopts)
        self.assertIn("--interactive", wopts)
        self.assertEqual(self.record("worker")["session_id"], svc_session)
        self.assertEqual(self.record("worker")["session_label"], "services")
        listing = self.cli("list")
        self.assertRegex(listing.stdout, r"(?m)^web\trunning\tblock:01\tsh -c .*\tstop: mux-service stop web$")
        self.stop("worker")
        self.stop("web")

    def test_start_refuses_open_names_strays_and_bad_input(self) -> None:
        self.assertEqual(self.start("api", "sh", "-c", "exec sleep 600").returncode, 0)
        svc_session = self.record("api")["session_id"]
        done = self.start("api", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 1)
        self.assertIn("api already has block block:01 (running, not ready yet); restart it: mux-service restart api",
                      done.stderr)
        with self.edit_state() as state:
            state["windows"].append({"window_id": "window:99", "label": "svc-stray", "session": svc_session})
        done = self.start("stray", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIn("window window:99 is labeled svc-stray but mux-service has no record of it", done.stderr)
        done = self.cli("start", "nowhere", "--cwd", str(self.tmp / "missing"), "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIn("is not a directory", done.stderr)
        done = self.start("bad", "true", ready="(")
        self.assertEqual(done.returncode, 1)
        self.assertIn("is not a valid regex", done.stderr)
        self.assertEqual(self.start("Bad_Name", "true").returncode, 2)
        self.assertEqual(self.cli("start", "x", "--cwd", str(self.cwd), "--respawn", "0", "--", "true").returncode, 2)
        # Works outside a Rex terminal (no REX_BLOCK, no REX_SESSION) without --workspace!
        done = self.start("outside", "sh", "-c", "exec sleep 600", REX_BLOCK="", REX_SESSION="")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual(self.record("outside")["session_label"], "services")
        self.stop("outside")
        with self.edit_state() as state:
            state["fail_window_new"] = True
        done = self.cli("start", "refused", "--cwd", str(self.cwd), "--workspace", "session:other", "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIsNone(self.record("refused"), "a window that was not created leaves no record")
        self.stop("api")

    def test_a_lane_service_runs_with_the_lanes_exec_time_guard(self) -> None:
        """Issue #56: started from a lane, the record keeps the lane and the runner gives the command the lane's
        exec-time guard (its shims first on PATH, its pre-push hook), whatever the window's environment holds."""
        shims = LIB / "mux_lane/shims"
        gate = self.tmp / "printed"
        probe = ("printf '%s\\n' \"${PATH%%:*}\" \"$LOOMATIC_LANE\" \"$GIT_CONFIG_KEY_0\" \"[$LOOMATIC_LANE_ALLOW]\" "
                 "\"$LOOMATIC_LANE_SERVICE\" \"[$DOTFILES_LANE$DOTFILES_LANE_ALLOW$DOTFILES_LANE_SERVICE]\"; "
                 f": > {shlex.quote(str(gate))}; exec sleep 600")
        # Started from a lane: the window gets its markers under the current names only.
        done = self.start("web", "sh", "-c", probe, LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="merge")
        self.assertEqual(done.returncode, 0, done.stderr)
        # No allow list recorded, and none in the window (security review of PR #68, finding 1).
        self.assertEqual(self.record("web")["lane"], {"name": "lane-x", "allow": ""})
        self.wait_for(gate.exists, what="the service's output")
        token = self.record("web")["token"]  # the runner's own lines carry it: the header, the exit line
        lines = [line for line in OSC.sub("", self.output("block:01")).splitlines() if line.strip() and token not in line]
        self.assertEqual(lines[:6], [str(shims), "lane-x", "hook.loomatic-lane-guard.event", "[]", "1",
                                     "[]"], lines)
        # A coordinator's restart keeps the lane the service was started for; a coordinator's own service has none.
        restarted = self.cli("restart", "web")
        self.assertEqual(restarted.returncode, 0, restarted.stderr)
        self.assertEqual(self.record("web")["lane"], {"name": "lane-x", "allow": ""})
        # A lane whose name is gone (env -u LOOMATIC_LANE) still starts a lane's service: the unnamed marker, from
        # its _SHIMS, or from a former variable of a lane started before the rename.
        for marker in ({"LOOMATIC_LANE_SHIMS": str(shims)}, {"DOTFILES_LANE": "lane-x"}):
            with self.subTest(marker=marker):
                unnamed = self.start("esc", "sh", "-c", "exec sleep 600", LOOMATIC_LANE="",
                                     LOOMATIC_LANE_ALLOW="merge", **marker)
                self.assertEqual(unnamed.returncode, 0, unnamed.stderr)
                self.assertEqual(self.record("esc")["lane"], {"name": "(unnamed)", "allow": ""})
                self.stop("esc")
        self.assertEqual(self.start("api", "sh", "-c", "exec sleep 600").returncode, 0)
        self.assertNotIn("lane", self.record("api"))
        self.stop("api")
        self.stop("web")

    def machine_fakes(self) -> dict[str, str]:
        """A Rex host box2 (Rex 1.0.1's nested rows; a local endpoint first, then its ssh:// one), a host with no
        ssh:// endpoint, and an ssh that logs its argv and prints the remote command (exit 255 when down)."""
        with self.edit_state() as state:
            state["hosts"] = [{"host": {"label": "Box2", "endpoints": ["local://", "ssh://me@box"]}},
                              {"label": "lanonly", "endpoints": ["tcp://10.0.0.2:7000"]}]
        ssh = self.rex.parent / "ssh"
        ssh.write_text('#!/bin/sh\nfor last; do :; done\necho "ssh $*" >> "$FAKE_SSH_LOG"\n'
                       '[ -n "$FAKE_SSH_DOWN" ] && { echo "ssh: connect to host box: Connection refused" >&2; exit 255; }\n'
                       'echo "remote ran: $last"\n')
        ssh.chmod(0o755)
        return {"PATH": f"{ssh.parent}:{system_path()}", "FAKE_SSH_LOG": str(self.tmp / "ssh.log")}

    def test_machine_runs_the_whole_command_on_the_rex_host(self) -> None:
        """Issue #141: --machine names a Rex host (rex hosts); mux-service runs there over SSH, with the Rex backend,
        so its window, records and runner live on the host. The same CLI as herdr-service --machine."""
        env = self.machine_fakes()
        started = self.cli("start", "web", "--machine", "box2", "--cwd", "~/src/app", "--ready", "Listening on",
                           "--", "npm", "run", "dev", **env)
        self.assertEqual(started.returncode, 0, started.stderr)
        self.assertEqual(started.stdout.strip(), "remote ran: zsh -lc 'env MUX_BACKEND=rex MUX_SERVICE_MACHINE=Box2 "
                         "mux-service start web --cwd '\"'\"'~/src/app'\"'\"' --ready '\"'\"'Listening on'\"'\"' "
                         "-- npm run dev'")
        ssh = (self.tmp / "ssh.log").read_text()
        self.assertTrue(ssh.startswith("ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 "
                                       "-o ServerAliveCountMax=4 -o ControlMaster=no -o ControlPath=none me@box "), ssh)
        # Nothing opened here: the only local rex call is the host lookup.
        self.assertEqual([row for row in self.calls() if row[:1] != ["hosts"]], [])
        self.assertIsNone(self.record("web"))
        for args, remote in ((("list", "--machine", "box2"), "list"),
                             (("stop", "web", "api", "--machine", "box2"), "stop web api"),
                             (("restart", "web", "--m", "box2"), "restart web"),
                             (("start", "web", "--cwd", "/tmp", "--mac=box2", "--", "echo", "hi"),
                              "start web --cwd /tmp -- echo hi"),
                             (("start", "web", "--cwd", "/tmp", "--m", "box3", "--machine", "box2", "--", "echo", "hi"),
                              "start web --cwd /tmp -- echo hi")):
            with self.subTest(args=args):
                done = self.cli(*args, **env)
                self.assertEqual(done.stdout.strip(), "remote ran: zsh -lc 'env MUX_BACKEND=rex "
                                 f"MUX_SERVICE_MACHINE=Box2 mux-service {remote}'", done.stderr)
        # From a lane: its name goes as the hidden --lane-guard on start and restart, never its allow list.
        lane = {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": "merge"}
        started = self.cli("start", "web", "--machine", "box2", "--cwd", "/srv", "--", "npm", "run", "dev", **env, **lane)
        self.assertIn("mux-service start web --cwd /srv --lane-guard=lane-x -- npm run dev'", started.stdout)
        restarted = self.cli("restart", "web", "--machine", "box2", **env, **lane)
        self.assertIn("mux-service restart web --lane-guard=lane-x'", restarted.stdout)
        self.assertNotIn("merge", started.stdout + restarted.stdout)
        self.assertEqual(self.cli("stop", "web", "--machine", "box2", FAKE_SSH_DOWN="1", **env).returncode, 255)
        unknown = self.cli("list", "--machine", "nowhere", **env)
        self.assertEqual(unknown.returncode, 1)
        self.assertIn("no Rex host 'nowhere' (rex hosts)", unknown.stderr)
        no_ssh = self.cli("list", "--machine", "lanonly", **env)
        self.assertEqual(no_ssh.returncode, 1)
        self.assertIn("has no usable ssh:// endpoint (tcp://10.0.0.2:7000)", no_ssh.stderr)
        # A bad name is refused here, before anything goes to the host.
        self.assertEqual(self.cli("stop", "../escape", "--machine", "box2", **env).returncode, 2)

    def test_on_the_host_hints_name_the_machine_and_a_forwarded_lane_is_kept(self) -> None:
        """What --machine runs on the host: hints name `--machine <host>`, and --lane-guard (start and restart) is
        the lane the service runs for, unless the caller is in a lane itself."""
        host = {"MUX_SERVICE_MACHINE": "box2"}
        started = self.start("web", "sh", "-c", "exec sleep 600", **host)
        self.assertEqual(started.returncode, 0, started.stderr)
        self.assertIn("stop with: mux-service stop web --machine box2", started.stdout)
        self.assertEqual(self.record("web")["machine"], "box2")
        self.assertIn("\tstop: mux-service stop web --machine box2", self.cli("list", **host).stdout)
        again = self.start("web", "true", **host)
        self.assertIn("restart it: mux-service restart web --machine box2", again.stderr)
        restarted = self.cli("restart", "web", "--lane-guard=lane-x", "--lane-allow=merge", **host)
        self.assertEqual(restarted.returncode, 0, restarted.stderr)
        self.assertEqual(self.record("web")["lane"], {"name": "lane-x", "allow": ""})
        self.assertEqual(self.cli("stop", "web", **host).returncode, 0)
        self.assertIn("\trestart: mux-service restart web --machine box2", self.cli("list", **host).stdout)

    def test_exit_before_ready_and_ready_timeout(self) -> None:
        done = self.start("boom", "sh", "-c", "echo 'cannot bind'; exit 4", ready="listening")
        self.assertEqual(done.returncode, 1)
        self.assertIn("boom exited before it was ready (exit code 4)", done.stderr)
        self.assertIn("cannot bind", done.stderr)
        self.assertEqual(reports(self.output("block:01"))[-1][0], "error")
        done = self.start("slow", "sh", "-c", "exec sleep 600", ready="listening", timeout="0.6")
        self.assertEqual(done.returncode, 1)
        self.assertIn("slow not ready after 0.6 s; it is still running", done.stderr)
        self.assertIn("running", self.cli("list").stdout)
        self.stop("slow")
        self.stop("boom")

    # The runner ------------------------------------------------------------------------------

    def test_the_runner_prints_a_header_on_every_run_and_a_line_on_every_exit(self) -> None:
        # A silent command (caffeinate) leaves the window empty but for the runner's own lines, which carry its token.
        # Run 1 ends by a signal; run 2 lasts until the stop.
        marker = self.tmp / "ran-once"
        command = f"[ -e {shlex.quote(str(marker))} ] && exec sleep 600; touch {shlex.quote(str(marker))}; sleep 0.3; kill -TERM $$"
        done = self.start("quiet", "sh", "-c", command, respawn="0.1")
        self.assertEqual(done.returncode, 0, done.stderr)
        token = self.record("quiet")["token"]
        self.wait_for(lambda: "(run 2) in " in self.output("block:01"), what="the second run's header")
        self.assertEqual(self.cli("stop", "quiet").returncode, 0)
        lines = [line for line in OSC9.sub("", OSC.sub("", self.output("block:01"))).splitlines() if line.strip()]
        prefix = f"mux-service quiet ({token}): "
        self.assertTrue(all(line.startswith(prefix) for line in lines), lines)
        lines = [line.removeprefix(prefix) for line in lines]
        self.assertRegex(lines[0], rf"^started \d{{4}}-\d\d-\d\d \d\d:\d\d:\d\d \(run 1\) in {re.escape(str(self.cwd.resolve()))}$")
        self.assertEqual(lines[1], f"command: {shlex.join(['sh', '-c', command])}")
        self.assertRegex(lines[2], r"^restart policy: respawns 0.1 s after each exit \(doubling up to [0-9.]+ s while it "
                                   r"exits within [0-9.]+ s\); a Ctrl-C by hand ends it$")
        self.assertEqual(lines[3], "stop: mux-service stop quiet")
        self.assertRegex(lines[4], r"^exited with code 143 \(SIGTERM\); runs again in [0-9.]+ s \(Ctrl-C stops it for good\)$")
        self.assertRegex(lines[5], r"^started .* \(run 2\) in ")
        # The stop's Ctrl-C, or a run ending by itself as the stop comes: either way, stopped.
        self.assertRegex(lines[-1], r"^exited with code (130 \(SIGINT\)|143 \(SIGTERM\)); not run again \(stopped by "
                                    r"mux-service stop\)$")

        done = self.start("once", "sh", "-c", "sleep 0.5; exit 3")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.wait_for(lambda: (r := self.record("once")) and r.get("shell_pid"), what="the shell")
        out = self.output(self.record("once")["block_id"])
        self.assertIn("restart policy: runs once, no respawn (start it again: mux-service restart once)", out)
        self.assertIn("exited with code 3; not run again (no --respawn; start it again: mux-service restart once)", out)

    def test_exit_is_reported_once_and_the_window_keeps_a_shell(self) -> None:
        gate = self.tmp / "go"
        done = self.start("once", "sh", "-c", f"echo ready; {self.until_up(gate)}; echo 'bye now'; exit 3",
                          ready="^ready$")
        self.assertEqual(done.returncode, 0, done.stderr)
        gate.touch()
        record = self.wait_for(lambda: (r := self.record("once")) and r.get("shell_pid") and r, what="the shell")
        self.assertEqual((record["health"], record["exit"]["code"], record["exits"]), ("down", 3, 1))
        out = self.output("block:01")
        self.wait_for(lambda: "fake shell idle" in self.output("block:01"), what="the shell's output")
        states = reports(out)
        self.assertEqual([state for state, _ in states], ["working", "idle", "error"])
        self.assertIn("once exited with code 3 at", states[-1][1])
        self.assertIn("Last output: bye now. Restart: mux-service restart once", states[-1][1])
        osc9 = OSC9.findall(out)
        self.assertEqual(len(osc9), 1, out)
        self.assertIn("once exited with code 3 at", osc9[0])
        listing = self.cli("list").stdout
        self.assertIn("once\texited (code 3 at ", listing)
        self.assertIn("shell idle)\tblock:01\t", listing)
        self.assertIn("restart: mux-service restart once; stop: mux-service stop once", listing)

        # restart: stops the idle window and starts again with the recorded settings in "services".
        gate.unlink()
        done = self.cli("restart", "once")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("once: stopped, block block:01 closed", done.stdout)
        self.assertIn("started once: session session:01-services, window window:02, block block:02", done.stdout)
        first = self.calls("new")[0]
        second = self.calls("window", "new")[0]
        self.assertEqual(first[first.index("--"):first.index("--token")], second[second.index("--"):second.index("--token")])
        self.assertEqual(first[-4:], second[-4:])
        new = self.record("once")
        assert new is not None
        self.assertEqual((new["ready"], new["cwd"], new["timeout_s"], new["session_id"], new["session_label"]),
                         ("^ready$", str(self.cwd.resolve()), 10.0, "session:01-services", "services"))
        self.assertNotEqual(new["token"], record["token"])
        self.cli("stop", "once")

    def test_respawn_reports_down_and_back_up_with_backoff(self) -> None:
        # Each run exits once it is reported up: down, then back up, every run however slow the polls are.
        gate = self.tmp / "go"
        done = self.start("flaky", "sh", "-c", f"echo listening; {self.until_up(gate)}; exit 3",
                          ready="listening", respawn="0.1")
        self.assertEqual(done.returncode, 0, done.stderr)
        gate.touch()
        self.assertIn("respawns 0.1 s after each exit", done.stdout)
        self.wait_for(lambda: (r := self.record("flaky")) and r.get("exits", 0) >= 3, timeout=60, what="three exits")
        states = [state for state, _ in reports(self.output("block:01"))]
        self.assertEqual(states[:4], ["working", "idle", "error", "done"])
        msgs = dict(reversed(reports(self.output("block:01"))))
        self.assertIn("flaky is down: exit code 3 at", msgs["error"])
        self.assertIn("restarting in 0.1 s", msgs["error"])
        self.assertIn("flaky is back up at", msgs["done"])
        record = self.record("flaky")
        assert record is not None
        self.assertLessEqual(record.get("delay", 0), 0.4)
        self.assertEqual(len(self.calls("new")) + len(self.calls("window", "new")), 1, "respawn stays in the same window")
        osc9 = OSC9.findall(self.output("block:01"))
        self.assertGreaterEqual(len(osc9), 1, "unexpected down transition emits OSC 9")
        self.assertIn("flaky is down: exit code 3 at", osc9[0])
        done = self.stop("flaky")
        self.assertIn("flaky: stopped, block block:01 closed", done.stdout)
        self.assert_stopped("flaky")
        tail = reports(self.output("block:01"))[-1]
        self.assertNotEqual(tail, ("idle", ""), "a stop is not reported as interrupted")
        self.assertFalse([msg for state, msg in reports(self.output("block:01")) if "interrupted by hand" in msg])

    def test_ctrl_c_by_hand_stops_it_for_good(self) -> None:
        done = self.start("dev", "sh", "-c", "echo ready; exec sleep 600", ready="ready", respawn="0.1")
        self.assertEqual(done.returncode, 0, done.stderr)
        pid = self.load()["blocks"]["block:01"]["pid"]
        os.killpg(pid, signal.SIGINT)  # what a Ctrl-C typed in the window does
        record = self.wait_for(lambda: (r := self.record("dev")) and r.get("shell_pid") and r, what="the shell")
        self.assertEqual((record["health"], record["exits"], record["exit"]["code"]), ("interrupted", 1, 130))
        self.assertNotIn("next_run_at", record)
        last = reports(self.output("block:01"))[-1]
        self.assertEqual(last[0], "idle")
        self.assertIn("dev interrupted by hand at", last[1])
        self.assertIn("not restarted", last[1])
        self.assertEqual(OSC9.findall(self.output("block:01")), [], "Ctrl-C by hand emits no unexpected-termination OSC 9")
        time.sleep(0.5)
        self.assertEqual(self.record("dev")["exits"], 1, "never respawned")
        self.assertIn("interrupted by hand (Ctrl-C)", self.cli("list").stdout)
        self.stop("dev")

    def test_stop_gives_up_when_ctrl_c_is_ignored_and_reports_gone(self) -> None:
        self.assertEqual(self.start("stuck", "sh", "-c", "exec sleep 600").returncode, 0)
        with self.edit_state() as state:
            state["ignore_ctrl_c"] = True
        done = self.cli("stop", "stuck", MUX_SERVICE_STOP_S="0.5")
        self.assertEqual(done.returncode, 1)
        self.assertIn("stuck: still running in block:01 after Ctrl-C", done.stdout)
        self.assertNotIn("stopping_at", self.record("stuck") or {})
        # Closed by hand: the runner notes it and emits OSC 9 + error, list flags gone (closed by hand), start may reuse.
        self.assertEqual(subprocess.run([str(self.rex), "--autostart=false", "block", "close", "block:01"],
                                        env=self.env(REX_BLOCK="", REX_SESSION="")).returncode, 0)
        self.wait_for(lambda: (self.record("stuck") or {}).get("gone_at"), what="gone_at")
        listing = self.cli("list").stdout
        self.assertRegex(listing, r"^stuck\tgone \(closed by hand at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d\)\tblock:01\t")
        osc9 = OSC9.findall(self.output("block:01"))
        self.assertEqual(len(osc9), 1, self.output("block:01"))
        self.assertIn("stuck terminated unexpectedly (window closed by hand at", osc9[0])
        self.assertEqual(self.cli("stop", "unknown").stdout, "unknown: not started by mux-service\n")
        with self.edit_state() as state:
            state["ignore_ctrl_c"] = False
        self.assertEqual(self.start("stuck", "sh", "-c", "exec sleep 600").returncode, 0)
        self.stop("stuck")

    def test_stop_keeps_a_stopped_record_so_restart_works_and_a_second_stop_is_harmless(self) -> None:
        """Issue #141: as on Herdr, `stop` keeps the launch specification: `list` says stopped with the restart
        command, a second `stop` is harmless (no rex call), and `restart` starts it again."""
        self.assertEqual(self.start("web", "sh", "-c", "exec sleep 600").returncode, 0)
        self.assertIn("web: stopped, block block:01 closed", self.stop("web").stdout)
        stopped = self.assert_stopped("web")
        self.assertEqual(self.cli("list").stdout,
                         "web\tstopped\t-\tsh -c 'exec sleep 600'\trestart: mux-service restart web\n")
        before = len(self.raw_calls())
        again = self.cli("stop", "web")
        self.assertEqual((again.returncode, again.stdout), (0, "web: already stopped\n"), again.stderr)
        self.assertEqual(len(self.raw_calls()), before, "a stopped service is not looked up again")
        self.assertEqual(self.record("web"), stopped)
        restarted = self.cli("restart", "web")
        self.assertEqual(restarted.returncode, 0, restarted.stdout + restarted.stderr)
        self.assertIn("started web: session", restarted.stdout)
        record = self.record("web")
        self.assertEqual((record["block_id"], record["command"]), ("block:02", ["sh", "-c", "exec sleep 600"]))
        self.assertRegex(self.cli("list").stdout, r"^web\trunning(, not ready yet)?\tblock:02\t")
        self.stop("web")

    def test_every_action_checks_the_name(self) -> None:
        """Issue #141: a name that is not lowercase kebab is a usage error on every action, as on Herdr: `stop
        ../escape` never reaches a file beside the records."""
        outside = self.state_home / "mux-service/escape.json"
        outside.parent.mkdir(parents=True)
        outside.write_text(json.dumps({"backend": "rex", "block_id": "block:99", "gone_at": 1.0, "token": "t",
                                       "cwd": str(self.cwd), "command": ["true"]}))
        for args in (("stop", "../escape"), ("stop", "ok", "../escape"), ("restart", "../escape"),
                     ("start", "../escape", "--cwd", str(self.cwd), "--", "true"),
                     ("run", "../escape", "--token", "t", "--", "true")):
            with self.subTest(args=args):
                done = self.cli(*args)
                self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
                self.assertIn("the name must be lowercase kebab", done.stderr)
        self.assertTrue(outside.exists())
        self.assertEqual(self.raw_calls(), [])

    def test_one_start_stop_or_restart_of_a_name_at_a_time(self) -> None:
        """Issue #141: start, stop and restart of one name take its operation lock, as on Herdr; another name is
        not held up."""
        self.assertEqual(self.start("web", "sh", "-c", "exec sleep 600").returncode, 0)
        records = self.state_home / "mux-service/rex"
        with open(records / ".web.operation.lock", "a") as held:
            fcntl.flock(held, fcntl.LOCK_EX)
            for args in (("stop", "web"), ("restart", "web"), ("start", "web", "--cwd", str(self.cwd), "--", "true")):
                with self.subTest(args=args):
                    done = self.cli(*args)
                    self.assertEqual(done.returncode, 1)
                    self.assertIn("web: another start, stop or restart is in progress", done.stdout + done.stderr)
            self.assertEqual(self.start("api", "sh", "-c", "exec sleep 600").returncode, 0)
            self.stop("api")
        self.assertRegex(self.cli("list").stdout, r"(?m)^web\trunning")
        self.stop("web")

    # Dedicated "services" session, concurrency, recovery, override & upgrade path ------------

    def test_concurrent_starts_create_exactly_one_services_session(self) -> None:
        with self.edit_state() as state:
            state["new_delay_s"] = 0.25
        p1 = subprocess.Popen([sys.executable, "-B", str(SERVICE), "start", "alpha", "--cwd", str(self.cwd),
                               "--timeout-s", "10", "--", "sh", "-c", "exec sleep 600"],
                              env=self.env(), text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        p2 = subprocess.Popen([sys.executable, "-B", str(SERVICE), "start", "beta", "--cwd", str(self.cwd),
                               "--timeout-s", "10", "--", "sh", "-c", "exec sleep 600"],
                              env=self.env(), text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        out1, err1 = p1.communicate(timeout=30)
        out2, err2 = p2.communicate(timeout=30)
        self.assertEqual(p1.returncode, 0, out1 + err1)
        self.assertEqual(p2.returncode, 0, out2 + err2)
        services_sessions = [s for s in self.load()["sessions"] if s.get("label") == "services"]
        self.assertEqual(len(services_sessions), 1, f"expected exactly 1 services session: {services_sessions}")
        self.assertEqual(len(self.calls("new")), 1)
        self.assertEqual(len(self.calls("window", "new")), 1)
        sid = services_sessions[0]["session_id"]
        self.assertEqual(self.record("alpha")["session_id"], sid)
        self.assertEqual(self.record("beta")["session_id"], sid)
        self.assertEqual(self.record("alpha")["session_label"], "services")
        self.assertEqual(self.record("beta")["session_label"], "services")
        self.stop("alpha")
        self.stop("beta")

    def test_services_session_closed_by_hand_is_recreated_cleanly(self) -> None:
        with self.edit_state() as state:
            state["strict_sessions"] = True
        self.assertEqual(self.start("first", "sh", "-c", "exec sleep 600").returncode, 0)
        old_sid = self.record("first")["session_id"]
        self.stop("first")
        # Simulate user closing the "services" session by hand.
        with self.edit_state() as state:
            state["sessions"] = [s for s in state["sessions"] if s.get("session_id") != old_sid]
        done = self.start("second", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        new_sid = self.record("second")["session_id"]
        self.assertNotEqual(new_sid, old_sid)
        self.assertEqual(self.record("second")["session_label"], "services")
        self.assertEqual(len([s for s in self.load()["sessions"] if s.get("label") == "services"]), 1)
        self.stop("second")

    def test_windowless_services_session_is_reused(self) -> None:
        with self.edit_state() as state:
            state["strict_sessions"] = True
            state["sessions"].append({"session_id": "session:77-services", "label": "services"})
            state["windowless_sessions"] = ["session:77-services"]
        done = self.start("reused", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual(self.calls("new"), [], "windowless services session must be reused, not duplicated")
        wnew = self.calls("window", "new")[0]
        self.assertIn("-s", wnew)
        self.assertEqual(wnew[wnew.index("-s") + 1], "session:77-services")
        self.assertIn("--focus=false", wnew)
        self.assertEqual(self.record("reused")["session_id"], "session:77-services")
        self.assertEqual(self.record("reused")["session_label"], "services")
        self.stop("reused")

    def test_override_flags_and_upgrade_path_from_caller_session(self) -> None:
        # 1) Override via --workspace and --session (by ID and by label).
        with self.edit_state() as state:
            state["sessions"].append({"session_id": "session:02-custom", "label": "custom"})
        done = self.cli("start", "pinned", "--cwd", str(self.cwd), "--session", "custom", "--timeout-s", "10",
                        "--", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        rec = self.record("pinned")
        assert rec is not None
        self.assertEqual((rec["session_id"], rec["session_label"], rec["workspace_override"]),
                         ("session:02-custom", "custom", True))
        # restart preserves an explicit override unless another override is passed.
        restarted = self.cli("restart", "pinned")
        self.assertEqual(restarted.returncode, 0, restarted.stdout + restarted.stderr)
        self.assertEqual(self.record("pinned")["session_id"], "session:02-custom")
        self.stop("pinned")

        # 2) Upgrade path: legacy service running in caller's session (no workspace_override / session_label).
        legacy_proc = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(hygiene.end_group, legacy_proc)
        with self.edit_state() as state:
            state["blocks"]["block:88"] = {"window_id": "window:88", "session": SESSION, "pid": legacy_proc.pid,
                                           "out": ""}
            state["windows"].append({"window_id": "window:88", "label": "svc-legacy", "session": SESSION})
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        (records / "legacy.json").write_text(json.dumps({
            "backend": "rex", "block_id": "block:88", "window_id": "window:88", "session_id": SESSION,
            "cwd": str(self.cwd), "command": ["sh", "-c", "exec sleep 600"], "ready": None, "timeout_s": 10,
            "respawn": None, "token": "legacy99", "started_at": time.time(), "run_started_at": time.time(),
            "health": "up", "runner_pid": legacy_proc.pid, "runner_started": hygiene.lstart(legacy_proc.pid),
        }))
        # Listed cleanly and never duplicated by start.
        self.assertRegex(self.cli("list").stdout, r"(?m)^legacy\trunning\tblock:88\t")
        dup = self.start("legacy", "sh", "-c", "exec sleep 600")
        self.assertEqual(dup.returncode, 1)
        self.assertIn("legacy already has block block:88", dup.stderr)
        # Restart stops it in caller's session and moves it into "services"!
        moved = self.cli("restart", "legacy")
        self.assertEqual(moved.returncode, 0, moved.stdout + moved.stderr)
        self.assertNotIn("block:88", self.load()["blocks"])
        after = self.record("legacy")
        assert after is not None
        self.assertNotEqual(after["session_id"], SESSION)
        self.assertEqual(after["session_label"], "services")
        self.assertNotIn("workspace_override", after)
        self.stop("legacy")

    def test_restart_pinned_session_missing_fails_before_stop(self) -> None:
        with self.edit_state() as state:
            state["sessions"].append({"session_id": "session:02-custom", "label": "custom"})
        done = self.cli("start", "pinned", "--cwd", str(self.cwd), "--session", "custom", "--timeout-s", "10",
                        "--", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        # `start` returns while the record may still say starting; the runner marks it up a moment later,
        # and under load that write lands after this snapshot, so wait for it before comparing records.
        before = self.wait_for(lambda: (r := self.record("pinned")) and r.get("health") == "up" and r,
                               what="the pinned service up")
        block = before["block_id"]
        # Remove the pinned session while the service is still live.
        with self.edit_state() as state:
            state["sessions"] = [s for s in state["sessions"] if s.get("session_id") != "session:02-custom"]
        # Restart without a new override must fail BEFORE stopping and keep the existing record + live block.
        failed = self.cli("restart", "pinned")
        self.assertEqual(failed.returncode, 1)
        self.assertIn("session 'session:02-custom' no longer exists", failed.stderr)
        self.assertEqual(self.record("pinned"), before)
        self.assertIn(block, self.load()["blocks"])
        # Restart with a nonexistent explicit override also fails before stopping.
        bad_override = self.cli("restart", "pinned", "--workspace", "session:99-missing")
        self.assertEqual(bad_override.returncode, 1)
        self.assertIn("session 'session:99-missing' no longer exists", bad_override.stderr)
        self.assertEqual(self.record("pinned"), before)
        self.assertIn(block, self.load()["blocks"])
        # Restart with a current session succeeds and re-pins it there.
        moved = self.cli("restart", "pinned", "--workspace", SESSION)
        self.assertEqual(moved.returncode, 0, moved.stdout + moved.stderr)
        self.assertEqual(self.record("pinned")["session_id"], SESSION)
        self.assertTrue(self.record("pinned")["workspace_override"])
        self.stop("pinned")

    def test_services_label_is_the_unpinned_default(self) -> None:
        with self.edit_state() as state:
            state["strict_sessions"] = True
            state["sessions"].append({"session_id": "session:02-custom", "label": "custom"})
        done = self.cli("start", "pinned", "--cwd", str(self.cwd), "--session", "custom", "--timeout-s", "10",
                        "--", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertTrue(self.record("pinned")["workspace_override"])
        # `restart --workspace services` unpins it and creates "services", which does not exist yet.
        moved = self.cli("restart", "pinned", "--workspace", "services")
        self.assertEqual(moved.returncode, 0, moved.stdout + moved.stderr)
        self.assertEqual([call[1] for call in self.calls("new")], ["services"])
        after = self.record("pinned")
        assert after is not None
        self.assertEqual(after["session_label"], "services")
        self.assertNotEqual(after["session_id"], "services")
        self.assertNotIn("workspace_override", after)
        # `start --session services` is the plain default too: it reuses the session, unpinned.
        done = self.cli("start", "other", "--cwd", str(self.cwd), "--session", "services", "--timeout-s", "10",
                        "--", "sh", "-c", "exec sleep 600")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertEqual(len(self.calls("new")), 1)
        other = self.record("other")
        assert other is not None
        self.assertEqual((other["session_id"], other["session_label"]), (after["session_id"], "services"))
        self.assertNotIn("workspace_override", other)
        self.stop("other")
        self.stop("pinned")

    def test_failed_start_keeps_the_closed_by_hand_record_and_its_restart_spec(self) -> None:
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        old = {"backend": "rex", "block_id": "block:92", "window_id": "window:92", "session_id": SESSION,
               "session_label": "services", "cwd": str(self.cwd), "command": ["sh", "-c", "exec sleep 600"],
               "ready": None, "timeout_s": 10, "respawn": None, "token": "t1", "gone_at": time.time()}
        (records / "hand.json").write_text(json.dumps(old))
        with self.edit_state() as state:
            state["strict_sessions"] = True
        # Fails before writing a record: an explicit session that does not exist.
        done = self.cli("start", "hand", "--cwd", str(self.tmp), "--workspace", "session:99-missing", "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertEqual(self.record("hand"), old)
        # Fails after writing the new record: rex refuses the window, and the old record is put back.
        with self.edit_state() as state:
            state["fail_new"] = True
        done = self.cli("start", "hand", "--cwd", str(self.tmp), "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertEqual(self.record("hand"), old)
        self.assertRegex(self.cli("list").stdout, r"(?m)^hand\tgone \(closed by hand at [^)]+\)\tblock:92\t")
        # The kept spec still restarts it.
        with self.edit_state() as state:
            state["fail_new"] = False
        again = self.cli("restart", "hand")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        after = self.record("hand")
        assert after is not None
        self.assertEqual((after["cwd"], after["command"], after["session_label"]),
                         (str(self.cwd.resolve()), ["sh", "-c", "exec sleep 600"], "services"))
        self.assertNotIn("gone_at", after)
        self.stop("hand")

    def test_session_missing_error_checks_status_and_session_text(self) -> None:
        sys.path.insert(0, str(LIB))
        from mux_rex import service
        self.assertTrue(service._session_missing_error(
            service.ServiceError('rex window failed: Error: session target "session:01" not found', service.NOT_FOUND)
        ))
        self.assertFalse(service._session_missing_error(
            service.ServiceError('rex window failed: Error: command not found', 1)
        ))
        self.assertFalse(service._session_missing_error(
            service.ServiceError('rex window failed: Error: session target "session:01" not found', 1)
        ))
        self.assertFalse(service._session_missing_error(
            service.ServiceError('rex block failed: Error: block target "block:01" not found', service.NOT_FOUND)
        ))

    def test_list_distinguishes_stopped_from_closed_by_hand_and_clean_exit_emits_no_osc9(self) -> None:
        # Clean exit 0 without --respawn emits OSC 7501 done only, no OSC 9.
        gate = self.tmp / "ok-gate"
        self.assertEqual(self.start("clean", "sh", "-c", f"echo ready; {self.until_up(gate)}; exit 0",
                                    ready="^ready$").returncode, 0)
        gate.touch()
        self.wait_for(lambda: (r := self.record("clean")) and r.get("shell_pid"), what="clean shell_pid")
        out = self.output("block:01")
        self.assertEqual([s for s, _ in reports(out)], ["working", "idle", "done"])
        self.assertEqual(OSC9.findall(out), [], "clean exit 0 must not emit unexpected-termination OSC 9")
        self.stop("clean")

        # List clearly distinguishes stopped_at, gone_at (closed by hand), and plain gone (no gone_at).
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        base = {"backend": "rex", "window_id": "window:90", "session_id": SESSION, "cwd": str(self.cwd),
                "command": ["sleep", "60"], "token": "t1"}
        (records / "clean-stopped.json").write_text(json.dumps({**base, "block_id": "block:90",
                                                                "stopped_at": time.time()}))
        (records / "vanished.json").write_text(json.dumps({**base, "block_id": "block:91"}))
        (records / "hand-closed.json").write_text(json.dumps({**base, "block_id": "block:92",
                                                              "gone_at": time.time()}))
        # Rex no longer finds the block, but its recorded runner (this live process, same start time) still runs:
        # the block left its session, detached; the service is not gone.
        runner = subprocess.Popen(["sleep", "60"])
        self.addCleanup(runner.wait)
        self.addCleanup(runner.kill)
        started = subprocess.run(["ps", "-o", "lstart=", "-p", str(runner.pid)], capture_output=True, text=True,
                                 env={**os.environ, "TZ": "UTC", "LC_ALL": "C"}).stdout.strip()
        (records / "detached.json").write_text(json.dumps({**base, "block_id": "block:93", "runner_pid": runner.pid,
                                                           "runner_started": started}))
        listing = self.cli("list").stdout
        self.assertIn("clean-stopped\tstopped\tblock:90\t", listing)
        self.assertIn("vanished\tgone\tblock:91\t", listing)
        self.assertIn(f"detached\trunning, detached (Rex no longer finds block block:93; runner pid {runner.pid} still "
                      f"runs)\tblock:93\tsleep 60\tstop: kill {runner.pid} (its runner), then mux-service stop "
                      "detached\n", listing)
        # Its runner ended: gone, as before.
        runner.kill()
        runner.wait()
        self.assertIn("detached\tgone\tblock:93\t", self.cli("list").stdout)
        self.assertRegex(listing, r"(?m)^hand-closed\tgone \(closed by hand at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d\)\tblock:92\t")

    # Cross-session scoping and stop safety ---------------------------------------------------

    def test_cross_session_list_status_tail_and_stop(self) -> None:
        other = "session:02-other"
        done = self.cli("start", "cross", "--cwd", str(self.cwd), "--workspace", other, "--ready", "ready-cross",
                        "--timeout-s", "10", "--", "sh", "-c", "echo ready-cross; echo hello-other; exec sleep 600",
                        REX_SESSION=SESSION)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        record = self.record("cross")
        assert record is not None
        block = record["block_id"]
        self.assertEqual(record["session_id"], other)
        self.assertTrue(record.get("runner_started"), "runner start timestamp is recorded")
        # From caller in SESSION (both REX_BLOCK and REX_SESSION set to SESSION):
        listing = self.cli("list", REX_SESSION=SESSION)
        self.assertEqual(listing.returncode, 0, listing.stderr)
        self.assertRegex(listing.stdout, rf"^cross\trunning\t{re.escape(block)}\t")
        # Direct status (state_of) and tail cross-session under strict scoping:
        probe = (f"import json, sys; sys.path.insert(0, {str(LIB)!r}); from mux_rex import service; "
                 f"rec = service.read_record('cross'); "
                 f"print(json.dumps({{'state': list(service.state_of('cross', rec)), "
                 f"'tail': service.tail(rec['block_id'])}}))")
        inspected = subprocess.run([sys.executable, "-B", "-c", probe], env=self.env(REX_SESSION=SESSION),
                                   capture_output=True, text=True, check=True, timeout=30)
        info = json.loads(inspected.stdout)
        self.assertEqual(info["state"], ["running", True])
        self.assertIn("hello-other", info["tail"])
        # Stop from SESSION closes the block in session:02-other and removes the record.
        stopped = self.cli("stop", "cross", REX_SESSION=SESSION)
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertIn(f"cross: stopped, block {block} closed", stopped.stdout)
        self.assertNotIn(block, self.load()["blocks"])
        self.assert_stopped("cross")

    def test_stop_refuses_while_runner_identity_lives_and_block_unverified(self) -> None:
        self.assertEqual(self.start("alive", "sh", "-c", "exec sleep 600").returncode, 0)
        record = self.record("alive")
        assert record is not None
        self.assertTrue(record.get("runner_pid") and record.get("runner_started"))
        # Hide the block from Rex state while the runner process is still alive (09:45 bug scenario).
        with self.edit_state() as state:
            saved_block = state["blocks"].pop("block:01")
        refused = self.cli("stop", "alive")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("is still alive", refused.stdout)
        self.assertIn("record kept", refused.stdout)
        kept = self.record("alive")
        self.assertIsNotNone(kept)
        self.assertNotIn("stopping_at", kept or {})
        # start also refuses to overwrite a live runner's record.
        clobber = self.start("alive", "sh", "-c", "exec sleep 600")
        self.assertEqual(clobber.returncode, 1)
        self.assertIn("still alive", clobber.stderr)
        # Restore the block so stop can verify it closed and clean up.
        with self.edit_state() as state:
            state["blocks"]["block:01"] = saved_block
        self.stop("alive")
        self.assert_stopped("alive")

    def test_reused_pid_with_different_start_time_does_not_block_stop(self) -> None:
        unrelated = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(hygiene.end_group, unrelated)
        real_started = hygiene.lstart(unrelated.pid)
        self.assertTrue(real_started)
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        base = {"backend": "rex", "window_id": "window:99", "session_id": SESSION, "cwd": str(self.cwd),
                "command": ["sleep", "600"], "token": "deadbeef", "runner_pid": unrelated.pid}
        # Different start time (reused PID): stop succeeds and drops the stale record without touching the process.
        (records / "reused.json").write_text(json.dumps({**base, "block_id": "block:99",
                                                          "runner_started": "Thu Jan  1 00:00:00 1970"}))
        done = self.cli("stop", "reused")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assert_stopped("reused")
        self.assertIsNone(unrelated.poll(), "reused PID belongs to another process and must stay alive")
        # Matching start time (same runner identity): stop refuses and keeps the record.
        (records / "same.json").write_text(json.dumps({**base, "block_id": "block:98",
                                                        "runner_started": real_started}))
        refused = self.cli("stop", "same")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIsNotNone(self.record("same"))

    def test_legacy_record_without_runner_started_reused_and_live_pid(self) -> None:
        unrelated = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(hygiene.end_group, unrelated)
        real_started = hygiene.lstart(unrelated.pid)
        self.assertTrue(real_started)
        cur_ts = calendar.timegm(time.strptime(real_started, "%a %b %d %H:%M:%S %Y"))
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        base = {"backend": "rex", "window_id": "window:99", "session_id": SESSION, "cwd": str(self.cwd),
                "command": ["sleep", "600"], "token": "legacy01", "runner_pid": unrelated.pid}
        # Legacy record (no runner_started) with a reused PID started well after started_at:
        # stop succeeds and unlinks without killing the unrelated process.
        (records / "legacy-reused.json").write_text(json.dumps({**base, "block_id": "block:91",
                                                                "started_at": cur_ts - 3600,
                                                                "run_started_at": cur_ts - 3600}))
        done = self.cli("stop", "legacy-reused")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assert_stopped("legacy-reused")
        self.assertIsNone(unrelated.poll(), "reused PID belongs to another process and must stay alive")
        # start is also not blocked by a legacy record whose PID was reused after started_at.
        (records / "legacy-start.json").write_text(json.dumps({**base, "block_id": "block:92",
                                                               "started_at": cur_ts - 3600}))
        started = self.start("legacy-start", "sh", "-c", "exec sleep 600")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.stop("legacy-start")
        # Legacy record (no runner_started) with a live PID started at/before started_at:
        # stop refuses, keeps the record, and includes the record path + recovery hint.
        live_path = records / "legacy-live.json"
        live_path.write_text(json.dumps({**base, "block_id": "block:93", "started_at": cur_ts}))
        refused = self.cli("stop", "legacy-live")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIsNotNone(self.record("legacy-live"))
        self.assertIn(str(live_path), refused.stdout)
        self.assertIn(f"confirm/kill pid {unrelated.pid}", refused.stdout)
        self.assertIn("remove", refused.stdout)

    def test_runner_started_tolerance_for_ntp_drift_and_far_off_timestamp(self) -> None:
        unrelated = subprocess.Popen(["sleep", "600"], start_new_session=True)
        self.addCleanup(hygiene.end_group, unrelated)
        real_started = hygiene.lstart(unrelated.pid)
        self.assertTrue(real_started)
        cur_ts = calendar.timegm(time.strptime(real_started, "%a %b %d %H:%M:%S %Y"))
        fmt = lambda ts: time.strftime("%a %b %d %H:%M:%S %Y", time.gmtime(ts))
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        base = {"backend": "rex", "window_id": "window:99", "session_id": SESSION, "cwd": str(self.cwd),
                "command": ["sleep", "600"], "token": "drift001", "runner_pid": unrelated.pid}
        # Within ±2 s tolerance (Linux procps-ng btime NTP step): still counts as alive -> stop refuses.
        for label, delta in (("drift-plus2", 2), ("drift-minus2", -2)):
            (records / f"{label}.json").write_text(json.dumps({**base, "block_id": "block:94",
                                                               "runner_started": fmt(cur_ts + delta)}))
            refused = self.cli("stop", label)
            self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
            self.assertIsNotNone(self.record(label))
        # Outside ±2 s tolerance (or far off): counts as reused -> stop succeeds and unlinks.
        for label, delta in (("drift-plus3", 3), ("drift-far", -3600)):
            (records / f"{label}.json").write_text(json.dumps({**base, "block_id": "block:95",
                                                               "runner_started": fmt(cur_ts + delta)}))
            done = self.cli("stop", label)
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            self.assert_stopped(label)
        self.assertIsNone(unrelated.poll())

    def test_moved_block_still_lists_and_stops_cleanly(self) -> None:
        self.assertEqual(self.start("moved", "sh", "-c", "echo moved-ready; exec sleep 600",
                                    ready="moved-ready").returncode, 0)
        # Move the running block to another session while its record still names SESSION.
        with self.edit_state() as state:
            state["blocks"]["block:01"]["session"] = "session:02-other"
            for window in state["windows"]:
                if window["window_id"] == "window:01":
                    window["session"] = "session:02-other"
        listing = self.cli("list", REX_SESSION=SESSION)
        self.assertEqual(listing.returncode, 0, listing.stderr)
        self.assertRegex(listing.stdout, r"^moved\trunning\tblock:01\t")
        stopped = self.cli("stop", "moved", REX_SESSION=SESSION)
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertNotIn("block:01", self.load()["blocks"])
        self.assert_stopped("moved")

    def test_stop_reads_record_first_and_every_call_passes_autostart_false(self) -> None:
        records = self.state_home / "mux-service/rex"
        records.mkdir(parents=True, exist_ok=True)
        base = {"backend": "rex", "window_id": "window:99", "session_id": SESSION, "cwd": str(self.cwd),
                "command": ["sleep", "600"], "token": "rec001"}

        # 1a) Record already marked gone_at (closed by hand, runner dead): marked stopped with 0 rex calls.
        (records / "done-gone.json").write_text(json.dumps({**base, "block_id": "block:92",
                                                            "gone_at": time.time() - 5}))
        before = len(self.raw_calls())
        done = self.cli("stop", "done-gone")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assert_stopped("done-gone")
        self.assertEqual(len(self.raw_calls()), before, "stop done-gone must not call rex")

        # 1b) Record marked stopped_at (runner dead) with an OPEN block: skips Ctrl-C and process
        # poll, closes the open block, verifies it gone, and keeps a stopped record.
        with self.edit_state() as state:
            state["blocks"]["block:91"] = {"window_id": "window:91", "session": SESSION, "running": False}
            state["windows"].append({"window_id": "window:91", "label": "svc-stopped-open", "session": SESSION})
        (records / "stopped-open.json").write_text(json.dumps({**base, "window_id": "window:91",
                                                               "block_id": "block:91",
                                                               "stopped_at": time.time() - 5}))
        before = len(self.raw_calls())
        done = self.cli("stop", "stopped-open")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assert_stopped("stopped-open")
        self.assertNotIn("block:91", self.load()["blocks"], "stopped_at with open block must close it")
        open_calls = [row[1:] for row in self.raw_calls()[before:]]
        self.assertEqual([c for c in open_calls if c[:1] == ["send-key"]], [])
        self.assertEqual([c for c in open_calls if c[:2] == ["block", "call"]], [])
        self.assertIn(["block", "close", "block:91"], open_calls)
        self.assertGreaterEqual(open_calls.count(["block", "inspect", "block:91", "--json"]), 2)

        # 1c) Record marked stopped_at (runner dead) whose block is already closed: skips Ctrl-C,
        # process poll and block close, verifies gone, and keeps a stopped record.
        (records / "stopped-closed.json").write_text(json.dumps({**base, "block_id": "block:93",
                                                                 "stopped_at": time.time() - 5}))
        before = len(self.raw_calls())
        done = self.cli("stop", "stopped-closed")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assert_stopped("stopped-closed")
        closed_calls = [row[1:] for row in self.raw_calls()[before:]]
        self.assertEqual([c for c in closed_calls if c[:1] == ["send-key"]], [])
        self.assertEqual([c for c in closed_calls if c[:2] == ["block", "call"]], [])
        self.assertEqual([c for c in closed_calls if c[:2] == ["block", "close"]], [])
        self.assertIn(["block", "inspect", "block:93", "--json"], closed_calls)

        # 2) Exited service sitting at idle shell (shell_pid set): skips send-key and block call process.
        gate = self.tmp / "idle-gate"
        self.assertEqual(self.start("exited", "sh", "-c", f"echo up; {self.until_up(gate)}; exit 0",
                                    ready="^up$").returncode, 0)
        gate.touch()
        self.wait_for(lambda: (r := self.record("exited")) and r.get("shell_pid"), what="shell_pid")
        before = len(self.raw_calls())
        self.stop("exited")
        stop_calls = [row[1:] for row in self.raw_calls()[before:]]
        self.assertEqual([c for c in stop_calls if c[:1] == ["send-key"]], [])
        self.assertEqual([c for c in stop_calls if c[:2] == ["block", "call"]], [])

        # 3) Active running service stop: wait_until_idle reads the record (0 block call process polls)
        # and flushes OSC 7501 clear before closing the block.
        self.assertEqual(self.start("active", "sh", "-c", "echo ready; exec sleep 600", ready="ready").returncode, 0)
        before = len(self.raw_calls())
        self.stop("active")
        active_calls = [row[1:] for row in self.raw_calls()[before:]]
        self.assertEqual([c for c in active_calls if c[:2] == ["block", "call"]], [])
        self.assertEqual(reports(self.output("block:02"))[-1][0], "clear")
        self.assertEqual(OSC9.findall(self.output("block:02")), [], "deliberate stop emits no OSC 9")

        # Every single rex invocation passed --autostart=false.
        raw = self.raw_calls()
        self.assertTrue(raw)
        self.assertTrue(all(row[:1] == ["--autostart=false"] for row in raw), raw)

    # Through the neutral launcher --------------------------------------------------------------

    def test_launcher_runs_the_rex_backend(self) -> None:
        before = bytecode_snapshot.snapshot(LIB)  # what this run writes, not what another left
        done = self.cli("list", program=LAUNCHER, MUX_BACKEND="rex")
        self.assertEqual((done.returncode, done.stdout, done.stderr), (0, "", ""))
        done = self.cli("--help", program=LAUNCHER, MUX_BACKEND="rex")
        self.assertEqual(done.returncode, 0)
        self.assertIn("Rex backend of mux-service", done.stdout)
        self.assertEqual(bytecode_snapshot.written(before, LIB), [], "no bytecode in the repository")


class ProgramStatusTest(unittest.TestCase):
    def test_reports_follow_the_protocol(self) -> None:
        sys.path.insert(0, str(LIB))
        sys.dont_write_bytecode = True
        try:
            from mux_rex import service
        finally:
            sys.path.remove(str(LIB))
        report = service.program_status("error", "web is down:\texit 3\n" + "x" * 600)
        self.assertTrue(report.startswith("\x1b]7501;state=error:app=mux-service:msg="))
        self.assertTrue(report.endswith("\x1b\\"))
        body = OSC.fullmatch(report)
        assert body is not None
        self.assertRegex(body.group(1), r"^(?:[a-z]+=[A-Za-z0-9_.,+/=-]*)(?::[a-z]+=[A-Za-z0-9_.,+/=-]*)*$")
        msg = reports(report)[0][1]
        self.assertFalse(re.search(r"[\x00-\x1f\x7f-\x9f]", msg))
        self.assertTrue(msg.startswith("web is down: exit 3 x"))
        self.assertLessEqual(len(msg), 400)
        self.assertEqual(service.program_status("clear"), "\x1b]7501;state=clear\x1b\\")
        note = service.osc9("web down:\texit 3\n" + "x" * 500)
        self.assertTrue(note.startswith("\x1b]9;") and note.endswith("\x07"))
        payload = OSC9.fullmatch(note)
        assert payload is not None
        self.assertLessEqual(len(payload.group(1)), 400)
        self.assertFalse(re.search(r"[\x00-\x1f\x7f-\x9f]", payload.group(1)))
        self.assertEqual(service.respawn_delay({"respawn": 2, "fast_exits": 3}, True), 8)
        self.assertEqual(service.respawn_delay({"respawn": 2, "fast_exits": 30}, True), 300)
        self.assertEqual(service.respawn_delay({"respawn": 500, "fast_exits": 3}, True), 500)
        self.assertEqual(service.respawn_delay({"respawn": 2, "fast_exits": 0}, False), 2)


class RunnerIdentityTest(unittest.TestCase):
    def setUp(self) -> None:
        sys.path.insert(0, str(LIB))
        sys.dont_write_bytecode = True
        try:
            from mux_rex import client, service
        finally:
            sys.path.remove(str(LIB))
        self.service = service
        self.client = client  # pid_alive and pid_identity live in the Rex client

    def test_lstart_tolerance_and_string_fallback(self) -> None:
        base = "Mon Dec  7 02:00:10 2026"
        with mock.patch.object(self.service, "pid_identity", return_value=(True, base)):
            self.assertTrue(self.service.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:08 2026"}))
            self.assertTrue(self.service.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:12 2026"}))
            self.assertFalse(self.service.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:07 2026"}))
            self.assertFalse(self.service.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:13 2026"}))
            # Unparseable recorded stamp falls back to exact string comparison.
            self.assertFalse(self.service.runner_alive({"runner_pid": 42, "runner_started": "not-a-date"}))
        with mock.patch.object(self.service, "pid_identity", return_value=(True, "weird-format")):
            self.assertTrue(self.service.runner_alive({"runner_pid": 42, "runner_started": "weird-format"}))
            self.assertFalse(self.service.runner_alive({"runner_pid": 42, "runner_started": "other-format"}))

    def test_zombie_process_counts_as_dead(self) -> None:
        # Real unwaited child enters zombie state (stat starts with Z) until reaped.
        zombie = subprocess.Popen([sys.executable, "-c", "pass"])
        self.addCleanup(zombie.wait)
        deadline = time.monotonic() + 5.0
        while time.monotonic() < deadline:
            out = subprocess.run(["ps", "-o", "stat=", "-p", str(zombie.pid)],
                                 capture_output=True, text=True, check=False).stdout.strip()
            if out.startswith("Z"):
                break
            time.sleep(0.02)
        self.assertEqual(self.service.pid_identity(zombie.pid), (False, ""))
        self.assertFalse(self.service.runner_alive({"runner_pid": zombie.pid}))
        # Also verify stat prefix Z+ via mocked ps output.
        fake = subprocess.CompletedProcess(["ps"], 0, stdout="Z+   Mon Dec  7 02:00:10 2026\n", stderr="")
        with mock.patch.object(self.client, "pid_alive", return_value=True), \
             mock.patch.object(self.service.subprocess, "run", return_value=fake):
            self.assertEqual(self.service.pid_identity(99999), (False, ""))
            self.assertFalse(self.service.runner_alive({"runner_pid": 99999}))

    def test_ps_failure_conservatively_counts_as_alive(self) -> None:
        for error in (OSError("ps missing"), subprocess.TimeoutExpired(["ps"], 10)):
            with self.subTest(error=type(error).__name__), \
                 mock.patch.object(self.client, "pid_alive", return_value=True), \
                 mock.patch.object(self.service.subprocess, "run", side_effect=error):
                self.assertEqual(self.service.pid_identity(99999), (True, ""))
                self.assertTrue(self.service.runner_alive({"runner_pid": 99999,
                                                           "runner_started": "Mon Dec  7 02:00:10 2026"}))
                self.assertTrue(self.service.runner_alive({"runner_pid": 99999, "started_at": 1.0}))


class RunnerFinishTest(unittest.TestCase):
    def setUp(self) -> None:
        sys.path.insert(0, str(LIB))
        sys.dont_write_bytecode = True
        try:
            from mux_rex import service
        finally:
            sys.path.remove(str(LIB))
        self.service = service
        self.tmp = hygiene.mkdtemp("mux rex finish ")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.state_home = self.tmp / "state"

    def test_finish_with_stopping_set_skips_execv_pops_runner_and_writes_stopped_at(self) -> None:
        name, token = "race-stop", "tok-stop"
        with mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state_home)}):
            self.service.write_record(name, {
                "backend": "rex", "block_id": "block:10", "window_id": "window:10",
                "session_id": SESSION, "cwd": str(self.tmp), "command": ["sleep", "60"],
                "token": token, "runner_pid": os.getpid(), "runner_started": "Mon Dec  7 02:00:10 2026",
            })
            # Simulate stop's set_stopping(True) landing right before finish()'s decision lock.
            self.service.set_stopping(name, True)
            runner = self.service.Runner(name, token, ["sleep", "60"])
            events: list[str] = []

            def spy_report(state: str, msg: str = "") -> None:
                # Clear must flush before stopped_at is recorded.
                rec = self.service.read_record(name) or {}
                self.assertNotIn("stopped_at", rec)
                events.append(f"report:{state}")

            with mock.patch.object(self.service, "report", side_effect=spy_report), \
                 mock.patch.object(self.service.os, "execv", side_effect=AssertionError("os.execv must not run")):
                code = runner.finish(0)
            self.assertEqual(code, 0)
            self.assertEqual(events, ["report:clear"])
            final = self.service.read_record(name)
            assert final is not None
            self.assertIn("stopped_at", final)
            self.assertNotIn("runner_pid", final)
            self.assertNotIn("runner_started", final)
            self.assertNotIn("shell_pid", final)
            self.assertFalse(self.service.runner_alive(final))

    def test_finish_normal_exit_records_shell_pid_in_single_lock_before_execv(self) -> None:
        name, token = "race-exec", "tok-exec"
        with mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state_home)}):
            self.service.write_record(name, {
                "backend": "rex", "block_id": "block:11", "window_id": "window:11",
                "session_id": SESSION, "cwd": str(self.tmp), "command": ["true"],
                "token": token, "runner_pid": os.getpid(), "runner_started": "Mon Dec  7 02:00:10 2026",
            })
            runner = self.service.Runner(name, token, ["true"])
            real_locked = self.service.locked
            lock_calls = 0

            def counting_locked():
                nonlocal lock_calls
                lock_calls += 1
                cm = real_locked()

                class Wrapper:
                    def __enter__(self_cm):
                        return cm.__enter__()

                    def __exit__(self_cm, exc_type, exc, tb):
                        res = cm.__exit__(exc_type, exc, tb)
                        # Simulate set_stopping(True) landing immediately after the lock releases.
                        if lock_calls == 1:
                            data = self.service.read_record(name)
                            assert data is not None
                            data["stopping_at"] = time.time()
                            self.service.write_record(name, data)
                        return res

                return Wrapper()

            exec_seen: list[dict] = []

            def fake_execv(shell: str, argv: list[str]) -> None:
                rec = self.service.read_record(name)
                assert rec is not None
                exec_seen.append(dict(rec))

            with mock.patch.object(self.service, "locked", side_effect=counting_locked), \
                 mock.patch.object(self.service.os, "execv", side_effect=fake_execv):
                code = runner.finish(0)
            self.assertEqual(code, 0)
            self.assertEqual(lock_calls, 1, "normal finish must decide and record shell_pid in one lock")
            self.assertEqual(len(exec_seen), 1)
            rec = exec_seen[0]
            self.assertEqual(rec.get("shell_pid"), os.getpid())
            self.assertNotIn("runner_pid", rec)
            self.assertNotIn("runner_started", rec)
            self.assertFalse(self.service.runner_alive(rec))

    def test_finish_refuses_unguarded_shell_when_lane_service_guard_fails(self) -> None:
        """carbon-b F6: when service_guard_env fails for a lane-owned Rex service, Runner.finish must fail closed
        (exit 126, never exec an unguarded interactive login shell), matching herdr-service."""
        name, token = "lane-guard-fail", "tok-lane-fail"
        with mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state_home)}):
            self.service.write_record(name, {
                "backend": "rex", "block_id": "block:12", "window_id": "window:12",
                "session_id": SESSION, "cwd": str(self.tmp), "command": ["true"],
                "token": token, "runner_pid": os.getpid(), "runner_started": "Mon Dec  7 02:00:10 2026",
                "lane": {"name": "lane-x", "allow": ""},
            })
            runner = self.service.Runner(name, token, ["true"])
            with mock.patch.object(self.service.mux_shared, "service_guard_env",
                                   side_effect=RuntimeError("missing lane shims")), \
                 mock.patch.object(self.service.os, "execv",
                                   side_effect=AssertionError("os.execv must not open an unguarded shell")), \
                 mock.patch.object(self.service.os, "execve",
                                   side_effect=AssertionError("os.execve must not open an unguarded shell")):
                code = runner.finish(126)
            self.assertEqual(code, 126)

    def test_finish_applies_lane_guard_env_before_execing_shell(self) -> None:
        """carbon-b F6: a lane-owned Rex service's post-exit login shell must carry the lane's exec-time guard
        even when the runner's outer environment lacks LOOMATIC_LANE."""
        name, token = "lane-guard-ok", "tok-lane-ok"
        shims = str(LIB / "mux_lane/shims")
        clean = {k: v for k, v in os.environ.items()
                 if not k.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_"))}
        clean["XDG_STATE_HOME"] = str(self.state_home)
        seen_env: list[dict[str, str]] = []

        def fake_execv(_shell: str, _argv: list[str]) -> None:
            seen_env.append(dict(os.environ))

        def fake_execve(_shell: str, _argv: list[str], env: dict[str, str]) -> None:
            seen_env.append(dict(env))

        with mock.patch.dict(os.environ, clean, clear=True):
            self.service.write_record(name, {
                "backend": "rex", "block_id": "block:13", "window_id": "window:13",
                "session_id": SESSION, "cwd": str(self.tmp), "command": ["true"],
                "token": token, "runner_pid": os.getpid(), "runner_started": "Mon Dec  7 02:00:10 2026",
                "lane": {"name": "lane-x", "allow": ""},
            })
            runner = self.service.Runner(name, token, ["true"])
            with mock.patch.object(self.service.os, "execv", side_effect=fake_execv), \
                 mock.patch.object(self.service.os, "execve", side_effect=fake_execve):
                runner.finish(0)
        self.assertEqual(len(seen_env), 1)
        self.assertEqual(seen_env[0].get("LOOMATIC_LANE"), "lane-x")
        self.assertEqual(seen_env[0].get("LOOMATIC_LANE_ALLOW"), "")
        self.assertEqual(seen_env[0].get("LOOMATIC_LANE_SHIMS"), shims)
        self.assertEqual((seen_env[0].get("PATH") or "").split(os.pathsep)[0], shims)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
