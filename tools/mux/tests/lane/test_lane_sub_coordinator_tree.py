#!/usr/bin/env python3
"""Coordinator lanes (sub-coordinators) on Rex, Herdr and remote machines: the fixtures test_lane_sub_coordinator.py
shares, and the pins beside its own (moved from the coordinator lanes' grant suite, whose grant cases retired with
the lane authority guard, #167: a coordinator lane is now a plain role check on its record).

Pins:
- The depth bound refuses a third level; inherited environment cannot forge depth or leak a sub's LOOMATIC_LANE*
  into its child pane; an invalid LOOMATIC_LANE cannot hide children.
- Another root driving and closing both levels, `--close-on-done` on a sub with live lanes, cross-multiplexer
  starts pinning the sub's pane, status self-warnings and admission counting, on Rex and Herdr.
- Remote: a remote Rex sub's record there (forwarded, #220) lets it start lanes there.
"""
from __future__ import annotations

import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import (  # noqa: E402
    FAKE_AGENT, FAKE_HERDR_SERVER, FAKE_REX, FAKE_SHELL, write_fakes,
)
from gate_python import system_path  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import TOOL, LifecycleTestCase, assign, no_auto_prune  # noqa: E402
from fake_forwarding import (  # noqa: E402
    FAKE_CLAUDE, FAKE_HERDR, MACHINE_SSH as MACHINE_FAKE_SSH, MACHINE_ZSH as MACHINE_FAKE_ZSH,
    REX_HOST_SSH as REX_FAKE_SSH, REX_HOST_ZSH as REX_FAKE_ZSH,
)
from test_lane_rex import CALLER, HERDR_LANE, ROOT, SESSION, LaneRexTestCase  # noqa: E402

NO_AUTO_PRUNE = no_auto_prune()

OTHER_HERDR_PANE = "w1:p99"
OTHER_HERDR_SESSION = "other-session"
OTHER_REX_BLOCK = "block:99-root2"

COORDINATOR_ROUTES = """[roles.coordinator]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.writer]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

[roles.ops]
kind = "codex"
effort = "medium"
"""


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()


def non_empty_lines(result: subprocess.CompletedProcess[str]) -> list[str]:
    return [line for line in (result.stdout + "\n" + result.stderr).splitlines() if line.strip()]


def clean_lane_env(env: dict[str, str]) -> None:
    """Drop outer lane/session variables so tests stay hermetic even when invoked from inside a real lane."""
    for key in list(env):
        if key.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_")):
            env.pop(key, None)


def write_config(config_root: Path, relative: str, text: str) -> Path:
    path = config_root / relative
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    return path


def python_shebang() -> str:
    """Direct realpath Python shebang (no spaces, avoids /usr/bin/python3 Apple CLT env injection under
    the probe's minimal system PATH)."""
    real = os.path.realpath(sys.executable)
    if " " not in real and len(real) <= 100:
        return f"#!{real}\n"
    return "#!/usr/bin/env python3\n"


def herdr_pane_pid_wrapper(pids_path: Path, probe_log: Path | None = None) -> str:
    return (
        python_shebang()
        + "import json, os, sys\n"
        + "from pathlib import Path\n"
        + f"DEFAULT_PIDS = {str(pids_path)!r}\n"
        + f"PROBE_LOG = {str(probe_log) if probe_log else ''!r}\n"
        + r'''
real = str(Path(__file__).with_name("herdr-real"))
args = sys.argv[1:]
rest = args
while len(rest) >= 2 and rest[0] in ("--session", "--machine"):
    rest = rest[2:]
if rest[:2] == ["pane", "process-info"]:
    if PROBE_LOG:
        with open(PROBE_LOG, "a") as fh:
            fh.write(json.dumps({"argv": args, "env": dict(os.environ)}) + "\n")
    pane = rest[rest.index("--pane") + 1] if "--pane" in rest and rest.index("--pane") + 1 < len(rest) else None
    pids_path = os.environ.get("FAKE_PANE_PIDS") or DEFAULT_PIDS
    if pane and pids_path and Path(pids_path).exists():
        try:
            pids = json.loads(Path(pids_path).read_text())
        except (OSError, ValueError):
            pids = {}
        if pane in pids:
            pid = pids[pane]
            if isinstance(pid, int):
                print(json.dumps({"result": {"process_info": {"shell_pid": pid}}}))
                sys.exit(0)
            print(json.dumps({"error": {"code": "pane_not_found"}}), file=sys.stderr)
            sys.exit(1)
os.execv(real, [real, *args])
'''
    )


def rex_local_route_wrapper(state_path: Path, peer_state_path: Path | None = None,
                            probe_log: Path | None = None) -> str:
    return (
        python_shebang()
        + "import json, os, sys\n"
        + "from pathlib import Path\n"
        + f"DEFAULT_STATE = {str(state_path)!r}\n"
        + f"PEER_STATE = {str(peer_state_path) if peer_state_path else ''!r}\n"
        + f"PROBE_LOG = {str(probe_log) if probe_log else ''!r}\n"
        + r'''
real = str(Path(__file__).with_name("rex-real"))
args = list(sys.argv[1:])
if PROBE_LOG and "process" in args and "block" in args and "call" in args:
    with open(PROBE_LOG, "a") as fh:
        fh.write(json.dumps({"argv": args, "env": dict(os.environ)}) + "\n")
# FAKE_REX reports endpoint "unix:///fake/rex/server.sock" from `whoami --json`, which guard_route()
# records in `multiplexer.server`. pane_argv() passes `-S unix:///fake/rex/server.sock` on local process-tree
# lookups, while FAKE_REX only accepts `-S box2`; strip only that exact local endpoint.
cleaned = []
i = 0
while i < len(args):
    if args[i] == "-S" and i + 1 < len(args) and args[i + 1] == "unix:///fake/rex/server.sock":
        i += 2
        continue
    cleaned.append(args[i])
    i += 1
env = dict(os.environ)
if "FAKE_REX_STATE" not in env:
    target = DEFAULT_STATE
    if PEER_STATE and "-b" in cleaned:
        idx = cleaned.index("-b")
        block = cleaned[idx + 1] if idx + 1 < len(cleaned) else ""
        try:
            peer_blocks = json.loads(Path(PEER_STATE).read_text()).get("blocks", {})
        except (OSError, ValueError):
            peer_blocks = {}
        if block in peer_blocks:
            target = PEER_STATE
    env["FAKE_REX_STATE"] = target
    if PEER_STATE:
        env.setdefault("FAKE_REX_PEER_STATE", PEER_STATE)
os.execve(sys.executable, [sys.executable, real, *cleaned], env)
'''
    )


SSH_STRIP_LANE_ENV_WRAPPER = r'''#!/usr/bin/env python3
import os, sys
from pathlib import Path

real = str(Path(__file__).with_name("ssh-real"))
env = dict(os.environ)
# Match real sshd: never forward local lane or multiplexer pane/session variables to the remote peer.
for key in list(env):
    if (key.startswith(("LOOMATIC_LANE", "DOTFILES_LANE"))
            or key in ("REX_BLOCK", "HERDR_PANE_ID", "HERDR_ENV",
                       "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "ANTIGRAVITY_CONVERSATION_ID")):
        env.pop(key, None)
os.execve(real, [real, *sys.argv[1:]], env)
'''

# Runs `lane *argv` as a real child of a helper process whose PID is temporarily registered as the pane's
# root process (Herdr FAKE_PANE_PIDS JSON or Rex state block["pid"]), then restores the prior PID in finally.
IN_HERDR_PANE_RUNNER = r'''
import fcntl, json, os, subprocess, sys
from pathlib import Path

pids_path = Path(sys.argv[1])
pane_id = sys.argv[2]
cmd = sys.argv[3:]
lock_path = pids_path.with_suffix(".lock")
me = os.getpid()


def swap(new_pid, expect=None):
    with lock_path.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        data = json.loads(pids_path.read_text()) if pids_path.exists() else {}
        old = data.get(pane_id)
        if expect is not None and old != expect:
            return old
        if new_pid is None:
            data.pop(pane_id, None)
        else:
            data[pane_id] = new_pid
        tmp = pids_path.with_name(f"{pids_path.name}.{me}.tmp")
        tmp.write_text(json.dumps(data))
        os.replace(tmp, pids_path)
        return old

prior = swap(me)
try:
    done = subprocess.run(cmd)
    sys.exit(done.returncode)
finally:
    swap(prior, expect=me)
'''

IN_REX_BLOCK_RUNNER = r'''
import fcntl, json, os, subprocess, sys
from pathlib import Path

state_path = Path(sys.argv[1])
block_id = sys.argv[2]
cmd = sys.argv[3:]
lock_path = state_path.with_suffix(".lock")
me = os.getpid()


def swap(new_pid, expect=None):
    with lock_path.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(state_path.read_text())
        row = state.get("blocks", {}).get(block_id)
        if row is None:
            return None
        old = row.get("pid")
        if expect is not None and old != expect:
            return old
        if new_pid is None:
            row.pop("pid", None)
        else:
            row["pid"] = new_pid
        tmp = state_path.with_name(f"{state_path.name}.{me}.tmp")
        tmp.write_text(json.dumps(state))
        os.replace(tmp, state_path)
        return old

prior = swap(me)
try:
    done = subprocess.run(cmd)
    sys.exit(done.returncode)
finally:
    swap(prior, expect=me)
'''


def wrap_executable(bin_dir: Path, name: str, real_name: str, wrapper_body: str) -> None:
    target = bin_dir / name
    real = bin_dir / real_name
    target.rename(real)
    target.write_text(wrapper_body)
    target.chmod(0o755)


def set_pane_pid(pids_path: Path, pane_id: str, pid: int | None) -> None:
    data = json.loads(pids_path.read_text()) if pids_path.exists() else {}
    if pid is None:
        data[pane_id] = None
    else:
        data[pane_id] = pid
    tmp = pids_path.with_name(f"{pids_path.name}.{os.getpid()}.tmp")
    tmp.write_text(json.dumps(data))
    os.replace(tmp, pids_path)


def run_in_herdr_pane(pids_path: Path, pane_id: str, tool: Path, args: tuple[str, ...], env: dict[str, str],
                      *, timeout: float = 60, stdin_text: str | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, "-c", IN_HERDR_PANE_RUNNER, str(pids_path), pane_id, sys.executable, str(tool), *args],
        env=env, input=stdin_text, capture_output=True, text=True, timeout=timeout, start_new_session=True,
    )


def run_in_rex_block(state_path: Path, block_id: str, tool: Path, args: tuple[str, ...], env: dict[str, str],
                     *, timeout: float = 90, stdin_text: str | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, "-c", IN_REX_BLOCK_RUNNER, str(state_path), block_id, sys.executable, str(tool), *args],
        env=env, input=stdin_text, capture_output=True, text=True, timeout=timeout, start_new_session=True,
    )


class _SubCoordAssertionsMixin:
    """Shared assertions across Herdr, Rex and remote suites."""

    def assert_refused_one_line_root(self, result: subprocess.CompletedProcess[str], context: str = "") -> str:
        combined = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0, f"{context}: expected non-zero refusal, got 0:\n{combined}")
        lines = non_empty_lines(result)
        self.assertEqual(len(lines), 1, f"{context}: refusal must be one line:\n{combined}")
        self.assertRegex(lines[0], r"(?i)\broot\b",
                         f"{context}: refusal must name the way through (start from a root):\n{lines[0]}")
        self.assertNotIn("delegation never nests", lines[0].lower(),
                         f"{context}: retired wording 'delegation never nests' must not appear:\n{lines[0]}")
        return lines[0]

    def assert_refused_clean(self, result: subprocess.CompletedProcess[str], context: str = "") -> str:
        combined = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0, f"{context}: expected refusal, got 0:\n{combined}")
        lines = non_empty_lines(result)
        self.assertTrue(lines, f"{context}: refusal printed nothing")
        return combined




class HerdrSubTestCase(_SubCoordAssertionsMixin, LifecycleTestCase):
    """Local Herdr sub-coordinator fixtures (no tests of its own)."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        wrap_executable(self.bin_dir, "herdr", "herdr-real", herdr_pane_pid_wrapper(self.pane_pids))
        self.env["FAKE_PANE_PIDS"] = str(self.pane_pids)
        self.config_home = self.base / "config"
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)
        state = json.loads(self.state.read_text())
        state["panes"].append({
            "pane_id": OTHER_HERDR_PANE, "tab_id": "w1:t99", "workspace_id": "w1",
            "label": "other-root", "agent_session": {"value": OTHER_HERDR_SESSION},
        })
        self.state.write_text(json.dumps(state))
        self.lanes = self.base / "xdg/lane"
        self.task = self.base / "task.md"
        self.task.write_text("## Objective\nDo work.\n\n## Acceptance\nTests pass.\n")
        self.payload = self.base / "note.txt"
        self.payload.write_text("payload\n")

    def spawn_dummy_pid(self) -> int:
        proc = subprocess.Popen(["sleep", "60"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

        def stop() -> None:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=5)

        self.addCleanup(stop)
        return proc.pid

    def run_in_pane(self, pane_id: str, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return run_in_herdr_pane(self.pane_pids, pane_id, TOOL, args, {**self.env, **env})

    def setup_fake_rex_beside_herdr(self) -> tuple[Path, Path, dict[str, str]]:
        """A fake Rex server beside Herdr for cross-multiplexer sub-coordinator tests."""
        rex_bin = self.base / "rex-bin"
        rex_dir = self.base / "rex-work"
        rex_dir.mkdir(exist_ok=True)
        write_fakes(rex_bin, {"rex": FAKE_REX, "claude": FAKE_AGENT, "ksh": FAKE_SHELL})
        rex_state = self.base / "rex-state.json"
        wrap_executable(rex_bin, "rex", "rex-real", rex_local_route_wrapper(rex_state))
        rex_log = self.base / "rex-calls.jsonl"
        rex_log.touch()
        rex_state.write_text(json.dumps({
            "session": SESSION, "serial": 0, "windows": [], "pids": [], "dir": str(rex_dir), "log": str(rex_log),
            "blocks": {CALLER: {"window_id": "window:00", "session": SESSION, "label": "coordinator"}},
        }))

        def cleanup_rex() -> None:
            if rex_state.exists():
                pids = list(json.loads(rex_state.read_text()).get("pids", []))
                harnesses = rex_dir / "harness.pids"
                if harnesses.exists():
                    pids += [int(line) for line in harnesses.read_text().split()]
                for pid in pids:
                    hygiene.kill(pid, group=True)
            hygiene.kill_registered(hygiene.registry(), rex_dir)

        self.addCleanup(cleanup_rex)
        rex_env = {
            "PATH": system_path(rex_bin, self.bin_dir),
            "LANE_REX": str(rex_bin / "rex"),
            "FAKE_REX_STATE": str(rex_state),
            "SHELL": str(rex_bin / "ksh"),
            "FAKE_AGENT_MODE": "idle",
            **constants({"mux_lane.backend_rex.QUIET_READY_S": 0.5, "mux_lane.backend_rex.PASTE_SETTLE_S": 0.05}),
            **hygiene.env(),
        }
        return rex_bin, rex_state, rex_env

    def lane_env(self, name: str, record: dict, **extra: str) -> dict[str, str]:
        """Environment simulating a command run from inside lane `name`'s own Herdr pane."""
        env = {
            "CLAUDE_CODE_SESSION_ID": "",
            "HERDR_PANE_ID": str(record["pane_id"]),
            "LOOMATIC_LANE": name,
            "LOOMATIC_LANE_GENERATION": str(record.get("generation", "")),
            **({"LOOMATIC_LANE_DEPTH": str(record["depth"])} if "depth" in record else {}),
            **({"LOOMATIC_LANE_PARENT": str(record["parent"])} if record.get("parent") else {}),
        }
        return {**env, **extra}

    def start_sub(self, name: str, *extra: str, **env: str) -> tuple[dict, dict[str, str]]:
        res = self.run_tool("start", name, "--role", "coordinator", "--cwd", str(self.cwd), "--force", *extra, **env)
        self.assertEqual(res.returncode, 0, f"start sub {name} failed:\n{res.stdout}{res.stderr}")
        rec = self.record(name)
        set_pane_pid(self.pane_pids, rec["pane_id"], os.getpid())
        return rec, self.lane_env(name, rec)

    def start_child(self, sub_env: dict[str, str], name: str, *extra: str, **env: str) -> tuple[dict, dict[str, str]]:
        res = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--force", *extra,
                            **{**sub_env, **env})
        self.assertEqual(res.returncode, 0, f"start child {name} failed:\n{res.stdout}{res.stderr}")
        rec = self.record(name)
        return rec, self.lane_env(name, rec)


class HerdrSubCoordinatorTests(HerdrSubTestCase):
    """Local Herdr sub-coordinator lanes: depth-2 refusals, env hygiene, another root, cross-multiplexer starts,
    close-on-done, status warnings, admission."""

    def test_third_level_and_depth2_orchestration_refused_fail_closed(self) -> None:
        """A sub cannot start another coordinator (max depth 2); a depth-2 lane starts no lane, including when
        LOOMATIC_LANE is unset inside its pane, while its other lane commands work (#167)."""
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, child_env = self.start_child(sub_env, "child-1")
        self.calls.unlink(missing_ok=True)

        # Third level: sub starting --role coordinator must fail closed in one line naming a root.
        third = self.run_tool("start", "sub-nested", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                              **sub_env)
        self.assert_refused_one_line_root(third, "sub starting --role coordinator")
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.lanes / "sub-nested/.meta/lane.json").exists())

        # A depth-2 lane starts nothing (the role check: no coordinator record), with nothing created.
        res = self.run_tool("start", "grand", "--kind", "claude", "--cwd", str(self.cwd), "--force", **child_env)
        self.assert_refused_one_line_root(res, "depth-2 start")
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.lanes / "grand/.meta/lane.json").exists())
        # Every other lane command works from any lane (#167): the depth-2 lane sends to, briefs and puts a file
        # for its coordinator lane, which stays where it is.
        for label, argv in (("send", ("send", "sub-a", "hi", "--no-wait")),
                            ("brief", ("brief", "sub-a", "--task", str(self.task), "--read-only")),
                            ("put", ("put", "sub-a", str(self.payload)))):
            with self.subTest(command=label):
                res = self.run_tool(*argv, **child_env)
                self.assertEqual(res.returncode, 0, f"depth-2 {label}:\n{res.stdout}{res.stderr}")
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertTrue((self.lanes / "sub-a/.meta/lane.json").exists())

        # Unsetting LOOMATIC_LANE inside child-1's pane still refuses (caller_lane pane lookup).
        stripped = {"CLAUDE_CODE_SESSION_ID": "", "HERDR_PANE_ID": child_rec["pane_id"]}
        for label, argv in (("start", ("start", "grand2", "--kind", "claude", "--cwd", str(self.cwd), "--force")),):
            with self.subTest(stripped=label):
                res = self.run_tool(*argv, **stripped)
                self.assert_refused_one_line_root(res, f"depth-2 stripped env {label}")

    def test_inherited_env_cannot_forge_depth_or_leak_grant_into_child(self) -> None:
        """A child pane started from a sub never inherits the sub's LOOMATIC_LANE* variables; its own record, not
        a depth or orchestrate variable, decides its role."""
        sub_rec, sub_env = self.start_sub("sub-a")
        poisoned_sub_env = {**sub_env, "LOOMATIC_LANE_DEPTH": "1", "LOOMATIC_LANE_ORCHESTRATE": "1"}
        child_rec, child_env = self.start_child(poisoned_sub_env, "child-1")

        # Check the Herdr tab creation and pane export for child-1: no parent name, generation or depth.
        child_pane = next(p for p in self.panes() if p["pane_id"] == child_rec["pane_id"])
        self.assertEqual(child_pane["env"].get("LOOMATIC_LANE"), "child-1")
        export_line = child_pane["typed"][0].partition(";")[0]
        self.assertIn("LOOMATIC_LANE=child-1", export_line)
        self.assertIn(f"LOOMATIC_LANE_GENERATION={child_rec['generation']}", export_line)
        self.assertNotIn("LOOMATIC_LANE=sub-a", export_line)
        self.assertNotIn(f"LOOMATIC_LANE_GENERATION={sub_rec['generation']}", export_line)
        self.assertNotIn("LOOMATIC_LANE_DEPTH=1", export_line)
        self.assertNotIn("LOOMATIC_LANE_ORCHESTRATE", export_line)

        # Inside child-1's pane, variables claiming depth=1 or the coordinator role change nothing.
        forged_own = {**child_env, "LOOMATIC_LANE_DEPTH": "1", "LOOMATIC_LANE_ORCHESTRATE": "1"}
        self.assert_refused_one_line_root(
            self.run_tool("start", "forged-1", "--kind", "claude", "--cwd", str(self.cwd), "--force", **forged_own),
            "child forging LOOMATIC_LANE_DEPTH=1",
        )
        self.assertFalse((self.lanes / "forged-1/.meta/lane.json").exists())

    def test_another_root_drives_and_closes_a_sub_and_its_child(self) -> None:
        """#159: who started a lane never blocks another root: root 2 sends to sub-a and to its child, which stay
        where they are in the tree (their records unchanged), and closes the child, then the sub."""
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, _ = self.start_child(sub_env, "child-a")
        other_root = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        for target in ("sub-a", "child-a"):
            sent = self.run_tool("send", target, "from root 2", "--no-wait", **other_root)
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
            self.assertNotIn("warning", sent.stderr)
        self.assertEqual(self.record("sub-a")["coordinator"], "w1:p1")
        self.assertEqual((self.record("child-a")["coordinator"], self.record("child-a")["parent"]),
                         (sub_rec["pane_id"], "sub-a"))
        # sub-a still owns child-a and can drive it.
        self.assertEqual(self.run_tool("send", "child-a", "still mine", "--no-wait", **sub_env).returncode, 0)
        closed = self.run_tool("close", "child-a", **other_root)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.lanes / "child-a/.meta/lane.json").exists())
        self.assertNotEqual(child_rec["pane_id"], sub_rec["pane_id"])
        closed = self.run_tool("close", "sub-a", **other_root)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.lanes / "sub-a/.meta/lane.json").exists())

    def test_sub_drive_never_detaches_or_redepths_child_across_backends(self) -> None:
        """F2a (Herdr sub with Rex): a sub's drive never detaches or re-depths a child, whatever MUX_BACKEND says."""
        _, _, rex_env = self.setup_fake_rex_beside_herdr()
        sub_rec, sub_env = self.start_sub("sub-a")
        self.start_child(sub_env, "child-1")
        cross_sub_env = {**rex_env, **sub_env, "MUX_BACKEND": "rex", "REX_BLOCK": CALLER}

        for label, argv in (
            ("send", ("send", "child-1", "hi", "--no-wait")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only")),
            ("put", ("put", "child-1", str(self.payload), "--name", "to.txt")),
        ):
            with self.subTest(drive=label):
                self.run_in_pane(sub_rec["pane_id"], *argv, **cross_sub_env)
                after = self.record("child-1")
                self.assertEqual(
                    (after.get("coordinator"), after.get("parent"), after.get("depth")),
                    (sub_rec["pane_id"], "sub-a", 2),
                    f"sub {label} under MUX_BACKEND=rex detached or re-depthed child-1: {after!r}",
                )
        self.assert_refused_clean(self.run_tool("close", "sub-a", **rex_env),
                                  "plain close sub-a must still refuse while child-1 lives")

    def test_sub_cross_mux_start_pins_coordinator_and_subtree_ownership(self) -> None:
        """F2b / code-1 (Herdr sub starting Rex child via MUX_BACKEND=rex, --workspace): child records
        coordinator as the sub's own Herdr pane so the sub keeps driving it, status shows it in the subtree,
        and `close <sub>` without `--cascade` refuses while it lives."""
        _, _, rex_env = self.setup_fake_rex_beside_herdr()
        sub_rec, sub_env = self.start_sub("sub-a")
        cross_sub_env = {**rex_env, **sub_env, "MUX_BACKEND": "rex", "REX_BLOCK": CALLER}

        for child_name, extra_env in (("child-rex", cross_sub_env),
                                      ("child-rex-noblock", {**cross_sub_env, "REX_BLOCK": ""})):
            with self.subTest(cross_start=child_name):
                started = self.run_in_pane(
                    sub_rec["pane_id"], "start", child_name, "--kind", "claude", "--workspace", SESSION,
                    "--cwd", str(self.cwd), "--force", **extra_env,
                )
                self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
                rec = self.record(child_name)
                self.assertEqual(
                    (rec.get("coordinator"), rec.get("parent"), rec.get("depth"), rec.get("backend")),
                    (sub_rec["pane_id"], "sub-a", 2, "rex"),
                    f"{child_name} must pin coordinator to sub-a's pane: {rec!r}",
                )

        # Sub keeps driving the cross-mux child, status shows it in the subtree, plain close sub-a refuses.
        sent = self.run_in_pane(sub_rec["pane_id"], "send", "child-rex", "hi", "--no-wait", **rex_env, **sub_env)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        sub_status = self.run_in_pane(sub_rec["pane_id"], "status", "--json", **rex_env, **sub_env)
        self.assertEqual(sub_status.returncode, 0, sub_status.stdout + sub_status.stderr)
        sub_rows = {row["lane"]: row for row in json.loads(sub_status.stdout)}
        self.assertTrue({"sub-a", "child-rex", "child-rex-noblock"}.issubset(sub_rows), sub_rows)
        self.assertEqual(sub_rows["child-rex"].get("parent"), "sub-a")

        root_status = self.run_tool("status", "--json", **rex_env)
        self.assertEqual(root_status.returncode, 0, root_status.stdout + root_status.stderr)
        root_rows = {row["lane"]: row for row in json.loads(root_status.stdout)}
        self.assertTrue({"sub-a", "child-rex", "child-rex-noblock"}.issubset(root_rows), root_rows)

        refused = self.run_tool("close", "sub-a", **rex_env)
        self.assertIn("--cascade", self.assert_refused_clean(refused, "plain close sub-a with live Rex children"))
        self.assertTrue((self.lanes / "sub-a/.meta/lane.json").exists())
        self.assertTrue((self.lanes / "child-rex/.meta/lane.json").exists())

        cascaded = self.run_tool("close", "sub-a", "--cascade", **rex_env)
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        for name in ("sub-a", "child-rex", "child-rex-noblock"):
            self.assertFalse((self.lanes / f"{name}/.meta/lane.json").exists())

    def test_invalid_loomatic_lane_cannot_hide_children(self) -> None:
        """F4 (Herdr): an invalid LOOMATIC_LANE (e.g. 'sub/a' sanitizing to 'sub_a') is refused and cannot start a
        child hidden from root status or close --cascade."""
        sub_rec, sub_env = self.start_sub("sub_a")

        bad_cases = (
            ("slash sanitizing to underscore", "hidden-1", {**sub_env, "LOOMATIC_LANE": "sub/a"}),
            ("colon sanitizing to underscore", "hidden-2", {**sub_env, "LOOMATIC_LANE": "sub:a"}),
            ("space sanitizing to underscore", "hidden-3", {**sub_env, "LOOMATIC_LANE": "sub a"}),
        )
        leaked: list[str] = []
        for label, child_name, bad_env in bad_cases:
            with self.subTest(bad_lane=label):
                res = self.run_in_pane(sub_rec["pane_id"], "start", child_name, "--kind", "claude",
                                       "--cwd", str(self.cwd), "--force", **bad_env)
                if (self.lanes / f"{child_name}/.meta/lane.json").exists():
                    leaked.append(child_name)
                self.assert_refused_one_line_root(res, f"herdr F4 {label}")
                self.assertFalse((self.lanes / f"{child_name}/.meta/lane.json").exists())
        self.assertEqual(leaked, [], f"invalid LOOMATIC_LANE created hidden child records: {leaked}")

        # Valid LOOMATIC_LANE="sub_a" still works and its child is visible to root status and close --cascade.
        ok = self.run_in_pane(sub_rec["pane_id"], "start", "legit-child", "--kind", "claude",
                              "--cwd", str(self.cwd), "--force", **sub_env)
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        root_rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertIn("legit-child", root_rows)
        self.assertEqual(root_rows["legit-child"].get("parent"), "sub_a")
        self.assert_refused_clean(self.run_tool("close", "sub_a"), "plain close sub_a with legit-child")
        self.assertEqual(self.run_tool("close", "sub_a", "--cascade").returncode, 0)
        self.assertFalse((self.lanes / "legit-child/.meta/lane.json").exists())
        self.assertFalse((self.lanes / "sub_a/.meta/lane.json").exists())

    def test_close_on_done_never_orphans_live_children(self) -> None:
        """F5 (Herdr): `lane wait/send --close-on-done` on a sub with live children refuses (or cascades)
        like `close`, never closing the sub while leaving children orphaned."""
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, _ = self.start_child(sub_env, "child-1")

        # wait --close-on-done with an idle child.
        res_file = self.cwd / "sub-a-result.md"
        res_file.write_text("RESULT: done\n")
        self.calls.unlink(missing_ok=True)
        self.name_result("sub-a", res_file)
        waited = self.run_tool("wait", "sub-a", "--foreground", "--close-on-done")
        sub_alive = (self.lanes / "sub-a/.meta/lane.json").exists()
        child_alive = (self.lanes / "child-1/.meta/lane.json").exists()
        self.assertFalse(child_alive and not sub_alive,
                         f"wait --close-on-done orphaned live child-1:\n{waited.stdout}{waited.stderr}")
        if sub_alive:
            self.assertTrue(child_alive)
            self.assertNotIn(f"herdr pane close {sub_rec['pane_id']}", self.calls_of("pane close"))
            self.assertIn("--close-on-done", waited.stdout + waited.stderr)
            self.assertIn("child-1", waited.stdout + waited.stderr)
            self.assertIn("--cascade", waited.stdout + waited.stderr)
        else:
            closes = self.calls_of("pane close")
            self.assertLess(closes.index(f"herdr pane close {child_rec['pane_id']}"),
                            closes.index(f"herdr pane close {sub_rec['pane_id']}"), closes)

        # send --close-on-done with a working child: write the result only after the send's own snapshot is in the
        # assignment record (a send time other than name_result's: the file as the send found it is no result of it,
        # #234 B9 at_send; B5: was its send marker) so the send contract sees a fresh result, then verify
        # close-on-done refuses and never orphans.
        sub_b_rec, sub_b_env = self.start_sub("sub-b")
        self.start_child(sub_b_env, "child-w")
        self.set_status("child-w", "working")
        res_file_b = self.cwd / "sub-b-result.md"
        sent_marker = self.lanes / "sub-b" / ".meta" / "assignment.json"
        stop = threading.Event()

        def finish_sub_b() -> None:
            while not stop.is_set():
                if sent_marker.exists():
                    try:
                        marker_time = float(json.loads(sent_marker.read_text()).get("sent") or 0)
                    except (OSError, ValueError):
                        stop.wait(0.02)
                        continue
                    if marker_time == named:  # name_result's record: the send's snapshot is not there yet
                        stop.wait(0.02)
                        continue
                    tmp_res = res_file_b.with_suffix(".tmp")
                    tmp_res.write_text("done\nRESULT: done\n")
                    mtime = max(time.time(), marker_time + 1.0)
                    os.utime(tmp_res, (mtime, mtime))
                    os.replace(tmp_res, res_file_b)
                    return
                stop.wait(0.02)

        self.calls.unlink(missing_ok=True)
        self.name_result("sub-b", res_file_b)
        named = float(json.loads(sent_marker.read_text()).get("sent") or 0)
        writer = threading.Thread(target=finish_sub_b, daemon=True)
        writer.start()
        try:
            sent = self.run_tool("send", "sub-b", "finish", "--foreground",
                                 "--close-on-done")
        finally:
            stop.set()
            writer.join(timeout=5)
        sent_out = sent.stdout + sent.stderr
        self.assertEqual(sent.returncode, 0, sent_out)
        self.assertIn("ends with 'RESULT: done'", sent_out)
        self.assertIn("--close-on-done", sent_out)
        self.assertIn("child-w", sent_out)
        self.assertIn("--cascade", sent_out)
        self.assertNotIn(f"herdr pane close {sub_b_rec['pane_id']}", self.calls_of("pane close"))
        self.assertTrue((self.lanes / "child-w/.meta/lane.json").exists(), sent_out)
        self.assertTrue((self.lanes / "sub-b/.meta/lane.json").exists(),
                        f"send --close-on-done closed sub-b while working child-w was live:\n{sent_out}")
        self.assertNotEqual(sub_b_rec["pane_id"], sub_rec["pane_id"])

    def test_sub_status_suppresses_self_warnings(self) -> None:
        """Non-blocking #2: `lane status` inside a coordinator lane suppresses self-directed warnings on
        the sub's own row while keeping actionable warnings for its children."""
        sub_rec, sub_env = self.start_sub("sub-a")
        self.start_child(sub_env, "child-1")

        self.assertEqual(self.run_tool("send", "sub-a", "work", "--no-wait").returncode, 0)
        self.assertEqual(self.run_in_pane(sub_rec["pane_id"], "send", "child-1", "work", "--no-wait",
                                          **sub_env).returncode, 0)

        sub_status = self.run_in_pane(sub_rec["pane_id"], "status", "--json", **sub_env)
        self.assertEqual(sub_status.returncode, 0, sub_status.stdout + sub_status.stderr)
        rows = {row["lane"]: row for row in json.loads(sub_status.stdout)}
        self.assertEqual(rows["sub-a"]["warnings"], [],
                         f"sub-a status must not emit self-directed warnings: {rows['sub-a']!r}")
        self.assertTrue(rows["child-1"]["warnings"],
                        f"sub-a status must keep actionable warnings for its child: {rows['child-1']!r}")

    def test_admission_counts_live_sub_with_children_once(self) -> None:
        """Non-blocking #4: `admission.count()` counts a live sub-coordinator with children once (as a lane),
        not twice; the count is lanes only (#234): the sub and its child, never their coordinators."""
        _, sub_env = self.start_sub("sub-a")
        self.start_child(sub_env, "child-1")

        counted = subprocess.run(
            [sys.executable, "-c",
             f"import json, sys; sys.path.insert(0, {str(ROOT / 'tools/mux/lib')!r}); "
             "from mux_lane import admission; print(json.dumps(admission.report_fields()))"],
            env=self.env, capture_output=True, text=True, timeout=30, check=True,
        )
        fields = json.loads(counted.stdout)
        self.assertEqual(fields, {"lanes": 2}, f"admission.count() double-counted live sub-coordinator: {fields!r}")


class RexSubTestCase(_SubCoordAssertionsMixin, LaneRexTestCase):
    """Local Rex sub-coordinator fixtures (no tests of its own)."""

    def setUp(self) -> None:
        super().setUp()
        wrap_executable(self.bin, "rex", "rex-real", rex_local_route_wrapper(self.state))
        self.config_home = self.tmp / "config"
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)
        self.task = self.tmp / "task.md"
        self.task.write_text("## Objective\nDo work.\n\n## Acceptance\nTests pass.\n")
        self.payload = self.tmp / "note.txt"
        self.payload.write_text("payload\n")

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(XDG_CONFIG_HOME=str(self.config_home))
        clean_lane_env(base)
        return {**base, **extra}

    def lane_in_block(self, block_id: str, *args: str, state_path: Path | None = None,
                      stdin_text: str | None = None, **extra: str) -> subprocess.CompletedProcess[str]:
        return run_in_rex_block(state_path or self.state, block_id, HERDR_LANE, args, self.env(**extra),
                                stdin_text=stdin_text)

    def setup_stateful_herdr_beside_rex(self) -> tuple[Path, Path, Path, dict[str, str]]:
        """A stateful FAKE_HERDR_SERVER beside Rex for cross-multiplexer sub-coordinator tests."""
        herdr_bin = self.tmp / "herdr-srv-bin"
        herdr_bin.mkdir(exist_ok=True)
        (herdr_bin / "herdr").write_text(FAKE_HERDR_SERVER)
        (herdr_bin / "herdr").chmod(0o755)
        pane_pids = self.tmp / "herdr-srv-pids.json"
        pane_pids.write_text("{}")
        wrap_executable(herdr_bin, "herdr", "herdr-real", herdr_pane_pid_wrapper(pane_pids))
        herdr_state = self.tmp / "herdr-srv-state.json"
        herdr_state.write_text(json.dumps({"panes": [{
            "pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1",
            "label": "coordinator", "agent_session": {"value": "own-session"},
        }]}))
        herdr_log = self.tmp / "herdr-srv-calls.log"
        herdr_env = {
            "PATH": system_path(herdr_bin, self.bin),
            "FAKE_STATE": str(herdr_state),
            "FAKE_LOG": str(herdr_log),
            "FAKE_PANE_PIDS": str(pane_pids),
            "HERDR_SOCKET_PATH": str(self.tmp / "no-herdr.sock"),
        }
        return herdr_bin, herdr_state, pane_pids, herdr_env

    def sub_env(self, name: str, record: dict, **extra: str) -> dict[str, str]:
        return {
            "REX_BLOCK": str(record["pane_id"]),
            "LOOMATIC_LANE": name,
            "LOOMATIC_LANE_GENERATION": str(record.get("generation", "")),
            **({"LOOMATIC_LANE_DEPTH": str(record["depth"])} if "depth" in record else {}),
            **({"LOOMATIC_LANE_PARENT": str(record["parent"])} if record.get("parent") else {}),
            **extra,
        }


class RexSubCoordinatorTests(RexSubTestCase):
    """Local Rex sub-coordinator parity: records, env hygiene, refusals, status tree, cascade close, another root."""

    def test_rex_sub_coordinator_records_depth_env_hygiene_and_refusals(self) -> None:
        """On Rex, sub-coordinator records depth=1/orchestrate=true, starts depth-2 child with clean
        LOOMATIC_LANE* env, refuses the 3rd level and a depth-2 start, whatever depth variables say."""
        started = self.lane("start", "sub-a", "--role", "coordinator", "--cwd", str(self.cwd),
                            "--force", FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        sub_rec = self.record("sub-a")
        self.assertEqual((sub_rec.get("role"), sub_rec.get("orchestrate"), sub_rec.get("depth"),
                          sub_rec.get("parent"), sub_rec.get("coordinator"), sub_rec.get("backend")),
                         ("coordinator", True, 1, None, CALLER, "rex"), sub_rec)

        sub_env = self.sub_env("sub-a", sub_rec, LOOMATIC_LANE_DEPTH="1", LOOMATIC_LANE_ORCHESTRATE="1")
        child = self.lane_in_block(sub_rec["pane_id"], "start", "child-1", "--kind", "claude", "--cwd", str(self.cwd),
                                   "--force", FAKE_AGENT_MODE="idle", **sub_env)
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_rec = self.record("child-1")
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator"),
                          child_rec.get("backend")),
                         (2, "sub-a", sub_rec["pane_id"], "rex"), child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Child harness env carries only child-1's identity, never sub-a's.
        seen = self.agent_env(child_rec["pane_id"])
        self.assertEqual(seen["LOOMATIC_LANE"], "child-1")
        self.assertEqual(seen["LOOMATIC_LANE_GENERATION"], child_rec["generation"])
        self.assertNotEqual(seen["LOOMATIC_LANE_GENERATION"], sub_rec["generation"])
        window_calls = [call for call in self.calls() if call[:2] == ["window", "new"] and "child-1" in call]
        self.assertTrue(window_calls, self.calls())
        env_flags = [window_calls[-1][i + 1] for i, w in enumerate(window_calls[-1][:-1]) if w == "--env"]
        self.assertNotIn("LOOMATIC_LANE_DEPTH=1", env_flags)
        self.assertNotIn("LOOMATIC_LANE_ORCHESTRATE=1", env_flags)

        # Third level refused.
        third = self.lane_in_block(sub_rec["pane_id"], "start", "sub-2", "--role", "coordinator",
                                   "--cwd", str(self.cwd), "--force", **sub_env)
        self.assert_refused_one_line_root(third, "rex sub starting --role coordinator")
        self.assertFalse((self.lanes / "sub-2/.meta/lane.json").exists())

        # Depth-2 lane refused, whatever depth variables it sets.
        child_env = self.sub_env("child-1", child_rec, LOOMATIC_LANE_DEPTH="1", LOOMATIC_LANE_ORCHESTRATE="1")
        self.assert_refused_one_line_root(
            self.lane_in_block(child_rec["pane_id"], "start", "grand", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", **child_env),
            "rex depth-2 lane start",
        )

    def test_rex_status_tree_cascade_close_and_another_root(self) -> None:
        """On Rex: status tree, cascade close ordering, and another root driving both levels without moving
        them (#159)."""
        with self.edit_state() as state:
            state["blocks"][OTHER_REX_BLOCK] = {"window_id": "window:99", "session": state["session"], "label": "root2"}
        write_config(self.config_home, "mux/config.toml", 'backend = "rex"\n')

        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                                   FAKE_AGENT_MODE="idle").returncode, 0)
        self.assertEqual(self.lane("start", "sub-b", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                                   FAKE_AGENT_MODE="idle").returncode, 0)
        sub_a = self.record("sub-a")
        sub_b = self.record("sub-b")
        sub_a_env = self.sub_env("sub-a", sub_a)
        sub_b_env = self.sub_env("sub-b", sub_b)
        self.assertEqual(self.lane_in_block(sub_a["pane_id"], "start", "child-a", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_a_env).returncode, 0)
        self.assertEqual(self.lane_in_block(sub_b["pane_id"], "start", "child-b", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_b_env).returncode, 0)
        child_b = self.record("child-b")

        # Status tree for root and sub-a.
        root_rows = {row["lane"]: row for row in json.loads(self.lane("status", "--json").stdout)}
        self.assertEqual(set(root_rows), {"sub-a", "child-a", "sub-b", "child-b"}, root_rows)
        self.assertEqual((root_rows["child-a"].get("depth"), root_rows["child-a"].get("parent")), (2, "sub-a"))
        sub_rows = {row["lane"]: row for row in json.loads(
            self.lane_in_block(sub_a["pane_id"], "status", "--json", **sub_a_env).stdout)}
        self.assertEqual(set(sub_rows), {"sub-a", "child-a"}, sub_rows)

        # Plain close sub-b refuses while child-b is live; --cascade closes child-b before sub-b.
        refused = self.lane("close", "sub-b")
        self.assertIn("--cascade", self.assert_refused_clean(refused, "rex plain close sub-b"))
        self.log.write_text("")
        cascaded = self.lane("close", "sub-b", "--cascade")
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        closed_blocks = [call[2] for call in self.calls() if call[:2] == ["block", "close"]]
        self.assertIn(child_b["pane_id"], closed_blocks)
        self.assertIn(sub_b["pane_id"], closed_blocks)
        self.assertLess(closed_blocks.index(child_b["pane_id"]), closed_blocks.index(sub_b["pane_id"]), closed_blocks)
        self.assertFalse((self.lanes / "child-b/.meta/lane.json").exists())
        self.assertFalse((self.lanes / "sub-b/.meta/lane.json").exists())

        # root2 drives both levels; their coordinators stay the panes that started them.
        coordinators = (self.record("sub-a")["coordinator"], self.record("child-a")["coordinator"])
        l1 = self.lane("send", "sub-a", "from root2", "--no-wait", REX_BLOCK=OTHER_REX_BLOCK)
        self.assertEqual(l1.returncode, 0, l1.stdout + l1.stderr)
        l2 = self.lane("send", "child-a", "from root2", "--no-wait", REX_BLOCK=OTHER_REX_BLOCK)
        self.assertEqual(l2.returncode, 0, l2.stdout + l2.stderr)
        self.assertEqual((self.record("sub-a")["coordinator"], self.record("child-a")["coordinator"]), coordinators)

    def test_rex_sub_drive_never_detaches_or_redepths_child_across_backends(self) -> None:
        """F2a (Rex sub with Herdr): a sub's drive never detaches or re-depths a child, whatever MUX_BACKEND says."""
        _, _, _, herdr_env = self.setup_stateful_herdr_beside_rex()
        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator",
                                   "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_rec = self.record("sub-a")
        sub_env = self.sub_env("sub-a", sub_rec)
        self.assertEqual(self.lane_in_block(sub_rec["pane_id"], "start", "child-1", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_env).returncode, 0)

        cross_sub_env = {**herdr_env, **sub_env, "MUX_BACKEND": "herdr", "HERDR_PANE_ID": "w1:p1",
                         "CLAUDE_CODE_SESSION_ID": "own-session"}

        for label, argv in (
            ("send", ("send", "child-1", "hi", "--no-wait")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only")),
            ("put", ("put", "child-1", str(self.payload), "--name", "to.txt")),
        ):
            with self.subTest(drive=label):
                self.lane_in_block(sub_rec["pane_id"], *argv, **cross_sub_env)
                after = self.record("child-1")
                self.assertEqual(
                    (after.get("coordinator"), after.get("parent"), after.get("depth")),
                    (sub_rec["pane_id"], "sub-a", 2),
                    f"rex sub {label} under MUX_BACKEND=herdr detached or re-depthed child-1: {after!r}",
                )
        self.assert_refused_clean(self.lane("close", "sub-a", **herdr_env),
                                  "plain close sub-a must still refuse while child-1 lives")

    def test_rex_sub_cross_mux_start_pins_coordinator_and_subtree_ownership(self) -> None:
        """F2b / code-1 (Rex sub starting Herdr child via MUX_BACKEND=herdr, --workspace): child records
        coordinator as the sub's own Rex block so the sub keeps driving it, status shows it in the subtree,
        and `close <sub>` without `--cascade` refuses while it lives."""
        _, _, _, herdr_env = self.setup_stateful_herdr_beside_rex()
        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator",
                                   "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_rec = self.record("sub-a")
        sub_env = self.sub_env("sub-a", sub_rec)
        cross_sub_env = {**herdr_env, **sub_env, "MUX_BACKEND": "herdr", "HERDR_PANE_ID": "w1:p1",
                         "CLAUDE_CODE_SESSION_ID": "own-session"}

        for child_name, extra_env in (
            ("child-herdr", cross_sub_env),
            ("child-herdr-nopane", {**cross_sub_env, "HERDR_PANE_ID": "", "CLAUDE_CODE_SESSION_ID": ""}),
        ):
            with self.subTest(cross_start=child_name):
                started = self.lane_in_block(
                    sub_rec["pane_id"], "start", child_name, "--kind", "claude", "--workspace", "w1",
                    "--cwd", str(self.cwd), "--force", **extra_env,
                )
                self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
                rec = self.record(child_name)
                self.assertEqual(
                    (rec.get("coordinator"), rec.get("parent"), rec.get("depth")),
                    (sub_rec["pane_id"], "sub-a", 2),
                    f"{child_name} must pin coordinator to sub-a's Rex block: {rec!r}",
                )

        sent = self.lane_in_block(sub_rec["pane_id"], "send", "child-herdr", "hi", "--no-wait",
                                  **herdr_env, **sub_env)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        sub_status = self.lane_in_block(sub_rec["pane_id"], "status", "--json", **herdr_env, **sub_env)
        self.assertEqual(sub_status.returncode, 0, sub_status.stdout + sub_status.stderr)
        sub_rows = {row["lane"]: row for row in json.loads(sub_status.stdout)}
        self.assertTrue({"sub-a", "child-herdr", "child-herdr-nopane"}.issubset(sub_rows), sub_rows)
        self.assertEqual(sub_rows["child-herdr"].get("parent"), "sub-a")

        refused = self.lane("close", "sub-a", **herdr_env)
        self.assertIn("--cascade", self.assert_refused_clean(refused, "plain close rex sub-a with live Herdr children"))
        self.assertTrue((self.lanes / "sub-a/.meta/lane.json").exists())
        self.assertTrue((self.lanes / "child-herdr/.meta/lane.json").exists())

        cascaded = self.lane("close", "sub-a", "--cascade", **herdr_env)
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        for name in ("sub-a", "child-herdr", "child-herdr-nopane"):
            self.assertFalse((self.lanes / f"{name}/.meta/lane.json").exists())

    def test_rex_invalid_loomatic_lane_cannot_hide_children(self) -> None:
        """F4 (Rex): an invalid LOOMATIC_LANE (e.g. 'sub/a' sanitizing to 'sub_a') is refused and cannot start a
        child hidden from root status or close --cascade."""
        self.assertEqual(self.lane("start", "sub_a", "--role", "coordinator", "--cwd", str(self.cwd),
                                   "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_a = self.record("sub_a")
        sub_a_env = self.sub_env("sub_a", sub_a)

        bad_cases = (
            ("slash sanitizing to underscore", "hidden-1", {**sub_a_env, "LOOMATIC_LANE": "sub/a"}),
            ("colon sanitizing to underscore", "hidden-2", {**sub_a_env, "LOOMATIC_LANE": "sub:a"}),
            ("space sanitizing to underscore", "hidden-3", {**sub_a_env, "LOOMATIC_LANE": "sub a"}),
        )
        leaked: list[str] = []
        for label, child_name, bad_env in bad_cases:
            with self.subTest(bad_lane=label):
                res = self.lane_in_block(sub_a["pane_id"], "start", child_name, "--kind", "claude",
                                         "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **bad_env)
                if (self.lanes / f"{child_name}/.meta/lane.json").exists():
                    leaked.append(child_name)
                self.assert_refused_one_line_root(res, f"rex F4 {label}")
                self.assertFalse((self.lanes / f"{child_name}/.meta/lane.json").exists())
        self.assertEqual(leaked, [], f"rex invalid LOOMATIC_LANE created hidden child records: {leaked}")

        ok = self.lane_in_block(sub_a["pane_id"], "start", "legit-child", "--kind", "claude",
                                "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **sub_a_env)
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        root_rows = {row["lane"]: row for row in json.loads(self.lane("status", "--json").stdout)}
        self.assertIn("legit-child", root_rows)
        self.assertEqual(root_rows["legit-child"].get("parent"), "sub_a")
        self.assert_refused_clean(self.lane("close", "sub_a"), "rex plain close sub_a with legit-child")
        self.assertEqual(self.lane("close", "sub_a", "--cascade").returncode, 0)
        self.assertFalse((self.lanes / "legit-child/.meta/lane.json").exists())
        self.assertFalse((self.lanes / "sub_a/.meta/lane.json").exists())

    def test_rex_close_on_done_never_orphans_live_children(self) -> None:
        """F5 (Rex): `lane wait/send --close-on-done` on a sub with live children refuses (or cascades)
        like `close`, never closing the sub while leaving children orphaned."""
        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator", "--cwd", str(self.cwd),
                                   "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_rec = self.record("sub-a")
        sub_env = self.sub_env("sub-a", sub_rec)
        self.assertEqual(self.lane_in_block(sub_rec["pane_id"], "start", "child-1", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_env).returncode, 0)
        child_rec = self.record("child-1")

        # wait --close-on-done with an idle child.
        res_file = self.cwd / "rex-sub-a-result.md"
        res_file.write_text("RESULT: done\n")
        self.log.write_text("")
        self.name_result("sub-a", res_file)
        waited = self.lane("wait", "sub-a", "--foreground", "--close-on-done")
        sub_alive = (self.lanes / "sub-a/.meta/lane.json").exists()
        child_alive = (self.lanes / "child-1/.meta/lane.json").exists()
        self.assertFalse(child_alive and not sub_alive,
                         f"rex wait --close-on-done orphaned live child-1:\n{waited.stdout}{waited.stderr}")
        if sub_alive:
            self.assertTrue(child_alive)
            closed_blocks = [c[2] for c in self.calls() if c[:2] == ["block", "close"]]
            self.assertNotIn(sub_rec["pane_id"], closed_blocks)
            self.assertIn("--close-on-done", waited.stdout + waited.stderr)
            self.assertIn("child-1", waited.stdout + waited.stderr)
        else:
            closed_blocks = [c[2] for c in self.calls() if c[:2] == ["block", "close"]]
            self.assertLess(closed_blocks.index(child_rec["pane_id"]),
                            closed_blocks.index(sub_rec["pane_id"]), closed_blocks)

        # send --close-on-done with a working child: neither refusal nor cascade may close sub-b.
        self.assertEqual(self.lane("start", "sub-b", "--role", "coordinator", "--cwd", str(self.cwd),
                                   "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_b = self.record("sub-b")
        sub_b_env = self.sub_env("sub-b", sub_b)
        self.assertEqual(self.lane_in_block(sub_b["pane_id"], "start", "child-w", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_b_env).returncode, 0)
        held_ready = self.tmp / "child-w-ready"
        held_release = self.tmp / "child-w-release"
        held_out = self.tmp / "child-w-result.md"
        self.addCleanup(held_release.touch)
        self.assertEqual(self.lane_in_block(
            sub_b["pane_id"], "send", "child-w", f"hold:{held_ready}:{held_release}:{held_out}:RESULT: done",
            "--no-wait", **sub_b_env,
        ).returncode, 0)
        self.assertTrue(self.wait_until(held_ready.exists), "child-w did not enter working state")

        res_file_b = self.cwd / "rex-sub-b-result.md"
        self.name_result("sub-b", res_file_b)
        sent = self.lane("send", "sub-b", f"work:0.1:{res_file_b}:RESULT: done",
                         "--foreground", "--close-on-done")
        self.assertTrue((self.lanes / "child-w/.meta/lane.json").exists(), sent.stdout + sent.stderr)
        self.assertTrue((self.lanes / "sub-b/.meta/lane.json").exists(),
                        f"rex send --close-on-done closed sub-b while working child-w was live:\n{sent.stdout}{sent.stderr}")


class RemoteHerdrTestCase(_SubCoordAssertionsMixin, unittest.TestCase):
    """Remote `--machine` lanes on Herdr: fixtures (no tests of its own)."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.bin_dir = self.base / "bin"
        self.bin_dir.mkdir()
        for name, body in (("herdr", FAKE_HERDR), ("ssh", MACHINE_FAKE_SSH), ("zsh", MACHINE_FAKE_ZSH),
                           ("claude", FAKE_CLAUDE),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{TOOL}" "$@"\n')):
            (self.bin_dir / name).write_text(body)
            (self.bin_dir / name).chmod(0o755)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        wrap_executable(self.bin_dir, "herdr", "herdr-real", herdr_pane_pid_wrapper(self.pane_pids))
        wrap_executable(self.bin_dir, "ssh", "ssh-real", SSH_STRIP_LANE_ENV_WRAPPER)
        self.calls = self.base / "calls.log"
        self.routes = self.base / "routes.log"
        self.state = self.base / "state"
        self.peer = self.base / "peer-state/lane"
        self.worktree = self.base / "remote-worktree"
        self.worktree.mkdir()
        self.config_home = self.base / "config"
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)
        heavy = self.base / "heavy-status.py"
        heavy.write_text('import json, os\nprint(json.dumps({"max": 4, "slots": [], "cores": 16, "lane_budget": 10, '
                         '"load": [float(os.environ.get("FAKE_LOAD", "0.5"))] * 3}))\n')
        path = os.pathsep.join([str(self.bin_dir), *(d for d in os.environ["PATH"].split(os.pathsep)
                                                     if d and not (Path(d) / "git-ff-default").exists())])
        self.env = {
            **os.environ, "MUX_BACKEND": "herdr", "PATH": path, "HOME": str(self.base / "home"),
            "XDG_CONFIG_HOME": str(self.config_home), "XDG_STATE_HOME": str(self.state),
            "FAKE_LOG": str(self.calls), "FAKE_DIR": str(self.base), "FAKE_PEER_STATE": str(self.peer.parent),
            "FAKE_COORD_STATE": str(self.state), "FAKE_ROUTE_LOG": str(self.routes),
            "FAKE_PANE_PIDS": str(self.pane_pids),
            "HERDR_SOCKET_PATH": str(self.base / "no.sock"), "HERDR_PANE_ID": "w9:p1",
            **constants({"mux_lane.api.HEAVY_BIN": str(heavy)}),
        }
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "FAKE_SSH_DOWN", "CLAUDE_CONFIG_DIR"):
            self.env.pop(key, None)
        for key in [k for k in self.env if k.startswith("LANE_HEAVY_")]:
            del self.env[key]
        clean_lane_env(self.env)

    def run_tool(self, *args: str, stdin_text: str | None = None, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              input=stdin_text, capture_output=True, text=True, timeout=60)

    def run_in_pane(self, pane_id: str, *args: str, stdin_text: str | None = None,
                    **env: str) -> subprocess.CompletedProcess[str]:
        return run_in_herdr_pane(self.pane_pids, pane_id, TOOL, args, {**self.env, **env}, stdin_text=stdin_text)

    def record(self, lane: str) -> dict:
        return json.loads((self.state / f"lane/{lane}/.meta/lane.json").read_text())

    def pointer(self, lane: str) -> dict:
        """A forwarded lane's pointer here (#220): its machine and the identity of its record there."""
        return json.loads((self.state / f"lane/{lane}/.meta/forward.json").read_text())


class RemoteRexTestCase(_SubCoordAssertionsMixin, LaneRexTestCase):
    """Remote `--machine` lanes on a Rex host: fixtures (no tests of its own)."""

    def setUp(self) -> None:
        super().setUp()
        self.peer_state = self.tmp / "rex-peer-state.json"
        wrap_executable(self.bin, "rex", "rex-real", rex_local_route_wrapper(self.state, self.peer_state))
        for name, body in (("ssh", REX_FAKE_SSH), ("zsh", REX_FAKE_ZSH),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{HERDR_LANE}" "$@"\n')):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        wrap_executable(self.bin, "ssh", "ssh-real", SSH_STRIP_LANE_ENV_WRAPPER)
        self.peer_home = self.tmp / "peer-state"
        self.peer_lanes = self.peer_home / "lane"
        self.peer_dir = self.tmp / "peer"
        self.peer_dir.mkdir()
        self.peer_log = self.tmp / "rex-peer-calls.jsonl"
        self.peer_log.touch()
        self.ssh_log = self.tmp / "ssh-calls.log"
        self.peer_state.write_text(json.dumps({
            "session": None, "sessions": [], "prefix": "p", "serial": 0, "windows": [], "pids": [],
            "dir": str(self.peer_dir), "log": str(self.peer_log), "blocks": {},
        }))
        self.config_home = self.tmp / "config"
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)

    def kill_spawned(self) -> None:
        super().kill_spawned()
        if self.peer_state.exists():
            for pid in json.loads(self.peer_state.read_text()).get("pids", []):
                try:
                    os.killpg(pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    def name_result(self, name: str, path: Path) -> Path:
        """Lane `name`'s assignment record on the Rex host (its lane directory there), naming `path` as its result file
        (LaneRexTestCase.name_result's, for a lane on another machine); the cursors kept here go too. `path`."""
        local = (self.lanes / name / ".meta" / "lane.json").exists()  # a lane started here: its record is here
        for meta in (self.peer_lanes / name / ".meta", self.lanes / name / ".meta"):
            for cursor in meta.glob("cursor-*"):
                cursor.unlink()
        assign(self.lanes if local else self.peer_lanes, name, sent=time.time(), result_file=path,
               send_id=f"send-{name}-{time.monotonic_ns()}")
        return path

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(
            FAKE_REX_PEER_STATE=str(self.peer_state),
            FAKE_PEER_XDG=str(self.peer_home),
            FAKE_SSH_LOG=str(self.ssh_log),
            XDG_CONFIG_HOME=str(self.config_home),
        )
        clean_lane_env(base)
        return {**base, **extra}

    def lane_in_block(self, block_id: str, *args: str, state_path: Path | None = None,
                      stdin_text: str | None = None, **extra: str) -> subprocess.CompletedProcess[str]:
        return run_in_rex_block(state_path or self.state, block_id, HERDR_LANE, args, self.env(**extra),
                                stdin_text=stdin_text)

    def mirror(self, name: str) -> dict:
        """The lane's start record on the Rex host (forwarded there, #220)."""
        return json.loads((self.peer_lanes / f"{name}/.meta/lane.json").read_text())

    def pointer(self, name: str) -> dict:
        """A forwarded lane's pointer here: its machine and the identity of its record there."""
        return json.loads((self.lanes / f"{name}/.meta/forward.json").read_text())


class RemoteRexSubCoordinatorTests(RemoteRexTestCase):
    """Remote `--machine` sub-coordinator on a Rex host (forwarded, #220): its record there carries
    depth/parent/orchestrate and authorizes depth-2 children on the Rex host."""

    def test_remote_rex_sub_records_and_authorizes_children(self) -> None:
        """Starting a remote Rex sub writes role=coordinator, orchestrate=true, depth=1 in its record there and
        its pointer here; on the Rex host the sub starts a depth-2 child and cannot start a 3rd level."""
        started = self.lane("start", "sub-rx", "--role", "coordinator", "--machine", "box2", "--cwd", str(self.cwd),
                            FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        rec = self.pointer("sub-rx")
        mirror = self.mirror("sub-rx")
        for where, data in (("pointer", rec), ("record there", mirror)):
            self.assertEqual(data.get("role"), "coordinator", f"{where}: {data!r}")
            self.assertIs(data.get("orchestrate"), True, f"{where}: {data!r}")
            self.assertEqual(data.get("depth"), 1, f"{where}: {data!r}")
            self.assertIsNone(data.get("parent"), f"{where}: {data!r}")

        peer_sub_env = {
            "XDG_STATE_HOME": str(self.peer_home),
            "FAKE_ON_PEER": "1",
            "REX_BLOCK": mirror["pane_id"],
            "LOOMATIC_LANE": "sub-rx",
            "LOOMATIC_LANE_GENERATION": mirror["generation"],
        }
        child = self.lane_in_block(mirror["pane_id"], "start", "child-rx", "--kind", "claude", "--cwd", str(self.cwd),
                                   "--force", state_path=self.peer_state, FAKE_AGENT_MODE="idle", **peer_sub_env)
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_rec = json.loads((self.peer_lanes / "child-rx/.meta/lane.json").read_text())
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator")),
                         (2, "sub-rx", mirror["pane_id"]), child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Third level and depth-2 child on the Rex host are refused.
        self.assert_refused_one_line_root(
            self.lane_in_block(mirror["pane_id"], "start", "sub-nested", "--role", "coordinator",
                               "--cwd", str(self.cwd), "--force", state_path=self.peer_state, **peer_sub_env),
            "remote rex sub starting coordinator",
        )
        self.assert_refused_one_line_root(
            self.lane_in_block(child_rec["pane_id"], "start", "grand-rx", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", state_path=self.peer_state,
                               **{**peer_sub_env, "REX_BLOCK": child_rec["pane_id"], "LOOMATIC_LANE": "child-rx",
                                  "LOOMATIC_LANE_GENERATION": child_rec["generation"]}),
            "remote rex depth-2 child",
        )

    def test_local_sub_starting_remote_child_records_depth_and_parent(self) -> None:
        """A local Rex sub starting a remote child with `--machine box2` records depth=2 and parent=<sub>
        in both its pointer here and its record there."""
        sub = self.lane("start", "sub-loc", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                        FAKE_AGENT_MODE="idle")
        self.assertEqual(sub.returncode, 0, sub.stdout + sub.stderr)
        sub_rec = self.record("sub-loc")
        sub_env = {
            "REX_BLOCK": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-loc",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
        }
        child = self.lane_in_block(sub_rec["pane_id"], "start", "child-rem", "--kind", "claude", "--machine", "box2",
                                   "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **sub_env)
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_rec = self.pointer("child-rem")
        child_mirror = self.mirror("child-rem")
        for where, data in (("pointer", child_rec), ("record there", child_mirror)):
            self.assertEqual(data.get("depth"), 2, f"{where}: {data!r}")
            self.assertEqual(data.get("parent"), "sub-loc", f"{where}: {data!r}")
            self.assertFalse(data.get("orchestrate"), f"{where}: {data!r}")

    def test_local_herdr_sub_starting_remote_rex_child_pins_coordinator(self) -> None:
        """F2b (`--machine` across multiplexers): a local Herdr sub starting a remote Rex child
        (`MUX_BACKEND=rex --machine box2`) pins coordinator to the sub's own Herdr pane so the sub drives it,
        status shows it in the subtree, and plain `close <sub>` refuses while it lives."""
        herdr_bin = self.tmp / "herdr-srv-bin"
        herdr_bin.mkdir(exist_ok=True)
        (herdr_bin / "herdr").write_text(FAKE_HERDR_SERVER)
        (herdr_bin / "herdr").chmod(0o755)
        pane_pids = self.tmp / "herdr-srv-pids.json"
        pane_pids.write_text("{}")
        wrap_executable(herdr_bin, "herdr", "herdr-real", herdr_pane_pid_wrapper(pane_pids))
        herdr_state = self.tmp / "herdr-srv-state.json"
        herdr_state.write_text(json.dumps({"panes": [{
            "pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1",
            "label": "coordinator", "agent_session": {"value": "own-session"},
        }]}))
        herdr_log = self.tmp / "herdr-srv-calls.log"
        dual_env = {
            "PATH": system_path(herdr_bin, self.bin),
            "FAKE_STATE": str(herdr_state),
            "FAKE_LOG": str(herdr_log),
            "FAKE_PANE_PIDS": str(pane_pids),
            "HERDR_SOCKET_PATH": str(self.tmp / "no-herdr.sock"),
        }
        herdr_root = {**dual_env, "MUX_BACKEND": "herdr", "HERDR_PANE_ID": "w1:p1",
                      "CLAUDE_CODE_SESSION_ID": "own-session"}

        sub = self.lane("start", "sub-h", "--role", "coordinator", "--cwd", str(self.cwd), "--force", **herdr_root)
        self.assertEqual(sub.returncode, 0, sub.stdout + sub.stderr)
        sub_rec = self.record("sub-h")
        sub_h_env = {
            **dual_env,
            "CLAUDE_CODE_SESSION_ID": "",
            "HERDR_PANE_ID": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-h",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
        }

        # Start remote Rex child on box2 both with inherited REX_BLOCK=CALLER and with REX_BLOCK unset.
        for child_name, rex_block in (("child-rem-rex", CALLER), ("child-rem-rex2", "")):
            with self.subTest(remote_cross_start=child_name):
                started = run_in_herdr_pane(
                    pane_pids, sub_rec["pane_id"], HERDR_LANE,
                    ("start", child_name, "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd), "--force"),
                    self.env(**{**sub_h_env, "MUX_BACKEND": "rex", "REX_BLOCK": rex_block,
                                "FAKE_AGENT_MODE": "idle"}),
                )
                self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
                rec = self.pointer(child_name)
                self.assertEqual(
                    (rec.get("coordinator"), rec.get("parent"), rec.get("depth"), rec.get("machine"),
                     rec.get("backend")),
                    (sub_rec["pane_id"], "sub-h", 2, "box2", "rex"),
                    f"{child_name} must pin coordinator to sub-h's Herdr pane: {rec!r}",
                )

        # Sub-h drives its remote Rex child, status shows it in subtree, plain close sub-h refuses.
        sent = run_in_herdr_pane(
            pane_pids, sub_rec["pane_id"], HERDR_LANE,
            ("send", "child-rem-rex", "hi", "--no-wait"),
            self.env(**{**sub_h_env, "MUX_BACKEND": "herdr"}),
        )
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        sub_status = run_in_herdr_pane(
            pane_pids, sub_rec["pane_id"], HERDR_LANE,
            ("status", "--json"),
            self.env(**{**sub_h_env, "MUX_BACKEND": "herdr"}),
        )
        self.assertEqual(sub_status.returncode, 0, sub_status.stdout + sub_status.stderr)
        sub_rows = {row["lane"]: row for row in json.loads(sub_status.stdout)}
        self.assertTrue({"sub-h", "child-rem-rex", "child-rem-rex2"}.issubset(sub_rows), sub_rows)
        self.assertEqual(sub_rows["child-rem-rex"].get("parent"), "sub-h")

        refused = self.lane("close", "sub-h", **herdr_root)
        self.assertIn("--cascade", self.assert_refused_clean(refused, "plain close sub-h with remote Rex children"))
        self.assertTrue((self.lanes / "sub-h/.meta/lane.json").exists())
        self.assertTrue((self.lanes / "child-rem-rex/.meta/forward.json").exists())

        cascaded = self.lane("close", "sub-h", "--cascade", **herdr_root)
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        self.assertFalse((self.lanes / "sub-h/.meta/lane.json").exists())
        for name in ("child-rem-rex", "child-rem-rex2"):
            self.assertFalse((self.lanes / f"{name}/.meta/forward.json").exists())
            self.assertFalse((self.peer_lanes / f"{name}/.meta/lane.json").exists())


if __name__ == "__main__":
    unittest.main()
