#!/usr/bin/env python3
"""Issue #115: sub-coordinator lanes, one level deep (#103 phase 1).

Pins:
- `lane start <name> --role coordinator` from a depth-0 root records role=coordinator, orchestrate=true, depth=1
  in the start record (and mirror for `--machine`), and children started by a sub record depth=2, parent=<sub>,
  coordinator=<sub pane> and never orchestrate.
- `refuse_in_lane` fail-closed grant matrix: only an exact depth-1 coordinator record matching caller name,
  pane_id and LOOMATIC_LANE_GENERATION with role=="coordinator", orchestrate is True, depth==1 may orchestrate;
  every missing/forged field, depth-2 lane, ordinary lane, third-level `start --role coordinator` and root-only
  command (suspend, resume, real prune, quota clear) is refused in one line naming the way through (a root).
- Inherited environment cannot forge depth or leak a sub's LOOMATIC_LANE* grant into its child pane.
- Delegation never broadens capabilities (`start --allow` and `lane allow` must stay a subset of the sub's allow).
- Subtree scope: a sub drives only its own children; sibling subs' and root's lanes are refused even with
  `--take-over` and even when `lane_ownership = off`.
- `lane status` shows the tree (sub and its lanes) for both root and sub (text and --json), while a depth-2 lane
  sees only itself.
- `lane close <sub>` refuses while it has live children unless `--cascade` (closes children first, never closing
  the sub if a child fails to close) or the owner takes over the children; ancestor close and out-of-quota
  `--take-over` work at both levels (root -> sub, root -> child).
- Rex and Herdr parity, locally and with `--machine` (mirror records carry depth/parent and authorize a remote
  sub on its machine).
"""
from __future__ import annotations

import base64
import json
import os
import pwd
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import (  # noqa: E402
    FAKE_AGENT, FAKE_HERDR_SERVER, FAKE_REX, FAKE_SHELL, write_fakes,
)
from gate_python import system_path  # noqa: E402
from test_lane_core import TOOL, LifecycleTestCase, lane_module, no_auto_prune  # noqa: E402
from test_lane_machines import (  # noqa: E402
    FAKE_CLAUDE, FAKE_HERDR, FAKE_SSH as MACHINE_FAKE_SSH, FAKE_ZSH as MACHINE_FAKE_ZSH,
)
from test_lane_rex import CALLER, HERDR_LANE, ROOT, SESSION, LaneRexTestCase  # noqa: E402
from test_lane_rex_remote import FAKE_SSH as REX_FAKE_SSH, FAKE_ZSH as REX_FAKE_ZSH  # noqa: E402

NO_AUTO_PRUNE = no_auto_prune()

OTHER_HERDR_PANE = "w1:p99"
OTHER_HERDR_SESSION = "other-session"
OTHER_REX_BLOCK = "block:99-root2"
REX_SHIM = ROOT / "rex/bin/rex"
REX_APP_BIN = ("Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app"
               "/Contents/MacOS/rex")
# macOS dyld / CoreFoundation and Python may inject these runtime-only markers into a child process's
# os.environ even when subprocess.run passes a fixed minimal env.
OS_INJECTED_ENV_KEYS = frozenset({"__CF_USER_TEXT_ENCODING", "LC_CTYPE"})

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


# Runs `mux_lane.api.bound_to_caller(record)` after registering its own PID as the pane/block root and
# populating os.environ with caller-controlled variables (including DYLD_INSERT_LIBRARIES / LD_PRELOAD, set
# after Python startup so the runner itself is never aborted by the dynamic linker before calling the binding).
BOUND_TO_CALLER_PROBE_RUNNER = r'''
import fcntl, json, os, sys
from pathlib import Path

mode = sys.argv[1]
state_path = Path(sys.argv[2])
pane_id = sys.argv[3]
record = json.loads(sys.argv[4])
poison = json.loads(sys.argv[5])
lib_dir = sys.argv[6]
lock_path = state_path.with_suffix(".lock")
me = os.getpid()

def swap_herdr(new_pid, expect=None):
    with lock_path.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        data = json.loads(state_path.read_text()) if state_path.exists() else {}
        old = data.get(pane_id)
        if expect is not None and old != expect:
            return old
        if new_pid is None:
            data.pop(pane_id, None)
        else:
            data[pane_id] = new_pid
        tmp = state_path.with_name(f"{state_path.name}.{me}.tmp")
        tmp.write_text(json.dumps(data))
        os.replace(tmp, state_path)
        return old

def swap_rex(new_pid, expect=None):
    with lock_path.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(state_path.read_text())
        row = state.get("blocks", {}).get(pane_id)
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

swap = swap_herdr if mode == "herdr" else swap_rex
sys.path.insert(0, lib_dir)
from mux_lane import api  # noqa: E402

prior = swap(me)
try:
    os.environ.update(poison)
    bound = api.bound_to_caller(record)
    print(json.dumps({"bound": bound, "pid": me}))
finally:
    swap(prior, expect=me)
'''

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

    def assert_probe_env_fixed_minimal(self, entry: dict, *, backend: str, expected_server: str,
                                       evil_home: Path, evil_bin: Path, context: str = "") -> None:
        """R2-F2: the multiplexer probe must receive only the fixed minimal environment (plus the route's
        server), never caller-supplied DYLD_*/LD_*/PYTHON*/BASH_ENV/ENV/HOME/XDG_*/PATH/REX_*/HERDR_*."""
        seen = entry["env"]
        argv = entry["argv"]
        keys = sorted(seen)
        forbidden_exact = (
            "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT",
            "PYTHONPATH", "PYTHONSTARTUP", "BASH_ENV", "ENV", "IFS", "CUSTOM_CALLER_VAR",
        )
        leaked_exact = [key for key in forbidden_exact if key in seen]
        self.assertEqual(leaked_exact, [],
                         f"{context}: caller vars leaked to {backend} probe (keys={keys!r})")
        leaked_prefix = [
            key for key in keys
            if key.startswith(("DYLD_", "LD_", "PYTHON", "XDG_", "REX_", "LOOMATIC_LANE", "FAKE_"))
        ]
        self.assertEqual(leaked_prefix, [],
                         f"{context}: caller-prefixed vars leaked to {backend} probe: {leaked_prefix!r}")
        self.assertEqual(seen.get("PATH"), "/usr/bin:/bin",  # gate-python: expected probe PATH, never run
                         f"{context}: probe PATH must be fixed minimal, got {seen.get('PATH')!r}")
        self.assertNotIn(str(evil_bin), seen.get("PATH", ""),
                         f"{context}: caller PATH leaked: {seen.get('PATH')!r}")
        self.assertEqual(seen.get("LC_ALL"), "C",
                         f"{context}: probe LC_ALL must be C, got {seen.get('LC_ALL')!r}")
        self.assertNotEqual(seen.get("HOME"), str(evil_home),
                            f"{context}: caller HOME leaked: {seen.get('HOME')!r}")
        if "HOME" in seen:
            self.assertEqual(seen["HOME"], pwd.getpwuid(os.getuid()).pw_dir,
                             f"{context}: HOME in probe must come from passwd, not caller: {seen.get('HOME')!r}")
        allowed = {"PATH", "LC_ALL", "HOME"} | OS_INJECTED_ENV_KEYS
        if backend == "herdr":
            allowed.add("HERDR_SOCKET_PATH")
            self.assertEqual(seen.get("HERDR_SOCKET_PATH"), expected_server,
                             f"{context}: Herdr probe must pin route server, got {seen.get('HERDR_SOCKET_PATH')!r}")
            herdr_keys = {k for k in keys if k.startswith("HERDR_")}
            self.assertEqual(herdr_keys, {"HERDR_SOCKET_PATH"},
                             f"{context}: unexpected HERDR_* vars reached probe: {herdr_keys!r}")
        else:
            herdr_keys = {k for k in keys if k.startswith("HERDR_")}
            self.assertEqual(herdr_keys, set(), f"{context}: HERDR_* vars leaked to Rex probe: {herdr_keys!r}")
            self.assertIn("-S", argv, f"{context}: Rex probe must pass -S <server>: {argv!r}")
            self.assertEqual(argv[argv.index("-S") + 1], expected_server,
                             f"{context}: Rex probe must pin route server: {argv!r}")
        unexpected = set(keys) - allowed
        self.assertEqual(unexpected, set(),
                         f"{context}: unexpected caller env vars reached {backend} probe: {sorted(unexpected)}")


class HerdrSubCoordinatorTests(_SubCoordAssertionsMixin, LifecycleTestCase):
    """Local Herdr sub-coordinator lanes: records, fail-closed grant matrix, env hygiene, scope, status, close."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        wrap_executable(self.bin_dir, "herdr", "herdr-real", herdr_pane_pid_wrapper(self.pane_pids))
        self.env["FAKE_PANE_PIDS"] = str(self.pane_pids)
        self.config_home = self.base / "config"
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        self.env.pop("MUX_GUARD_LANE_OWNERSHIP", None)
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
            "LANE_REX_QUIET_READY_S": "0.5",
            "LANE_REX_PASTE_SETTLE_S": "0.05",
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
            "LOOMATIC_LANE_ALLOW": ",".join(record.get("allow") or []),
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

    def test_start_coordinator_and_child_records_depth_parent_and_drives_child(self) -> None:
        """Depth-0 root starts coordinator lane (depth=1, orchestrate=true); sub starts children (depth=2,
        parent=<sub>, coordinator=<sub pane>, never orchestrate) and drives them end to end."""
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        plain_rec = self.record("plain-1")
        self.assertEqual(plain_rec.get("depth"), 1, f"ordinary root lane should record depth=1: {plain_rec!r}")
        self.assertFalse(plain_rec.get("orchestrate"), f"ordinary lane must not orchestrate: {plain_rec!r}")
        self.assertIsNone(plain_rec.get("parent"), f"depth-1 lane must have no parent: {plain_rec!r}")

        sub_rec, sub_env = self.start_sub("sub-a")
        self.assertEqual(sub_rec.get("role"), "coordinator", sub_rec)
        self.assertIs(sub_rec.get("orchestrate"), True, sub_rec)
        self.assertEqual(sub_rec.get("depth"), 1, sub_rec)
        self.assertIsNone(sub_rec.get("parent"), sub_rec)
        self.assertEqual(sub_rec.get("coordinator"), "w1:p1", sub_rec)

        child_rec, _ = self.start_child(sub_env, "child-1")
        self.assertEqual(child_rec.get("depth"), 2, child_rec)
        self.assertEqual(child_rec.get("parent"), "sub-a", child_rec)
        self.assertEqual(child_rec.get("coordinator"), sub_rec["pane_id"], child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Starting a child by --role writer also records depth=2 and parent=sub-a.
        roled = self.run_tool("start", "child-2", "--role", "writer", "--cwd", str(self.cwd), "--force", **sub_env)
        self.assertEqual(roled.returncode, 0, roled.stdout + roled.stderr)
        child2_rec = self.record("child-2")
        self.assertEqual((child2_rec.get("depth"), child2_rec.get("parent"), child2_rec.get("role")),
                         (2, "sub-a", "writer"), child2_rec)
        self.assertFalse(child2_rec.get("orchestrate"), child2_rec)

        # Sub drives its own child through put, brief, send, wait, ack, close.
        self.assertEqual(self.run_tool("put", "child-1", str(self.payload), "--name", "p.txt", **sub_env).returncode, 0)
        briefed = self.run_tool("brief", "child-1", "--task", str(self.task), "--read-only", **sub_env)
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        res_file = self.cwd / "child1-result.md"
        res_file.write_text("RESULT: done\n")
        sent = self.run_tool("send", "child-1", "work", "--no-wait", "--until-file", str(res_file), **sub_env)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        res_file.write_text("done now\nRESULT: done\n")
        future = time.time() + 5
        os.utime(res_file, (future, future))
        waited = self.run_tool("wait", "child-1", "--foreground", "--until-file", str(res_file), **sub_env)
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        acked = self.run_tool("ack", "child-1", **sub_env)
        self.assertEqual(acked.returncode, 0, acked.stdout + acked.stderr)
        closed = self.run_tool("close", "child-1", **sub_env)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.lanes / "child-1.lane").exists())

    def test_third_level_and_depth2_orchestration_refused_fail_closed(self) -> None:
        """A sub cannot start another coordinator (max depth 2); a depth-2 lane is refused on every
        orchestration command, including when LOOMATIC_LANE is unset inside its pane."""
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, child_env = self.start_child(sub_env, "child-1")
        self.calls.unlink(missing_ok=True)

        # Third level: sub starting --role coordinator must fail closed in one line naming a root.
        third = self.run_tool("start", "sub-nested", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                              **sub_env)
        self.assert_refused_one_line_root(third, "sub starting --role coordinator")
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.lanes / "sub-nested.lane").exists())

        # Depth-2 lane refused on every orchestration command.
        commands = (
            ("start", ("start", "grand", "--kind", "claude", "--cwd", str(self.cwd), "--force")),
            ("send", ("send", "sub-a", "hi", "--no-wait")),
            ("wait", ("wait", "sub-a", "--foreground", "--timeout-min", "0.01")),
            ("watch", ("watch", "sub-a", "--foreground", "--timeout-min", "0.01")),
            ("brief", ("brief", "sub-a", "--task", str(self.task), "--read-only")),
            ("put", ("put", "sub-a", str(self.payload))),
            ("allow", ("allow", "sub-a", "+merge")),
            ("ack", ("ack", "sub-a")),
            ("close", ("close", "sub-a")),
            ("quota mark", ("quota", "mark", "writer")),
        )
        for label, argv in commands:
            with self.subTest(command=label):
                res = self.run_tool(*argv, **child_env)
                self.assert_refused_one_line_root(res, f"depth-2 {label}")
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertEqual(self.calls_of("agent prompt"), [])
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertTrue((self.lanes / "sub-a.lane").exists())

        # Unsetting LOOMATIC_LANE inside child-1's pane still refuses (caller_lane pane lookup).
        stripped = {"CLAUDE_CODE_SESSION_ID": "", "HERDR_PANE_ID": child_rec["pane_id"]}
        for label, argv in (("start", ("start", "grand2", "--kind", "claude", "--cwd", str(self.cwd), "--force")),
                            ("ack", ("ack", "sub-a"))):
            with self.subTest(stripped=label):
                res = self.run_tool(*argv, **stripped)
                self.assert_refused_one_line_root(res, f"depth-2 stripped env {label}")

    def test_refuse_in_lane_grant_predicate_matrix_fail_closed(self) -> None:
        """Every single condition of the depth-1 coordinator grant is required; dropping any one refuses.
        Root-only commands (suspend, resume, real prune, quota clear) remain refused for valid subs."""
        sub_rec, sub_env = self.start_sub("sub-a")
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        plain_rec = self.record("plain-1")

        # Ordinary depth-1 lane without grant is refused in one line naming a root.
        plain_env = self.lane_env("plain-1", plain_rec)
        self.assert_refused_one_line_root(
            self.run_tool("start", "nope-plain", "--kind", "claude", "--cwd", str(self.cwd), "--force", **plain_env),
            "ordinary depth-1 lane",
        )

        # Each tampered record or mismatched env predicate must independently refuse.
        sub_path = self.lanes / "sub-a.lane"
        original_text = sub_path.read_text()

        def try_start(env_override: dict[str, str], mutated: dict | str | None, label: str) -> None:
            try:
                if mutated is None:
                    sub_path.unlink(missing_ok=True)
                elif isinstance(mutated, str):
                    sub_path.write_text(mutated)
                else:
                    sub_path.write_text(json.dumps(mutated))
                self.calls.unlink(missing_ok=True)
                res = self.run_tool("start", "nope-x", "--kind", "claude", "--cwd", str(self.cwd), "--force",
                                    **env_override)
                self.assert_refused_one_line_root(res, label)
                self.assertEqual(self.calls_of("tab create"), [], f"{label}: must create no tab")
                self.assertFalse((self.lanes / "nope-x.lane").exists(), f"{label}: must write no record")
            finally:
                sub_path.write_text(original_text)

        mutations = (
            ("orchestrate missing", {k: v for k, v in sub_rec.items() if k != "orchestrate"}, sub_env),
            ("orchestrate false", {**sub_rec, "orchestrate": False}, sub_env),
            ("orchestrate non-bool string", {**sub_rec, "orchestrate": "true"}, sub_env),
            ("role not coordinator", {**sub_rec, "role": "writer"}, sub_env),
            ("role missing", {k: v for k, v in sub_rec.items() if k != "role"}, sub_env),
            ("depth 2", {**sub_rec, "depth": 2}, sub_env),
            ("depth 0", {**sub_rec, "depth": 0}, sub_env),
            ("depth missing", {k: v for k, v in sub_rec.items() if k != "depth"}, sub_env),
            ("generation mismatch", sub_rec, {**sub_env, "LOOMATIC_LANE_GENERATION": "0000000000000000"}),
            ("generation unset", sub_rec, {**sub_env, "LOOMATIC_LANE_GENERATION": ""}),
            ("pane mismatch (impersonation from plain-1)", sub_rec,
             {**sub_env, "HERDR_PANE_ID": plain_rec["pane_id"]}),
            ("record unreadable JSON", "{not-json", sub_env),
            ("record missing", None, sub_env),
            ("UNNAMED_LANE via shims", sub_rec,
             {"CLAUDE_CODE_SESSION_ID": "", "HERDR_PANE_ID": "w1:p1", "LOOMATIC_LANE_SHIMS": "/tmp/shims"}),
            ("UNNAMED_LANE via former DOTFILES_LANE", sub_rec,
             {"CLAUDE_CODE_SESSION_ID": "", "HERDR_PANE_ID": "w1:p1", "DOTFILES_LANE": "sub-a"}),
        )
        for label, mutated, env_override in mutations:
            with self.subTest(predicate=label):
                try_start(env_override, mutated, label)

        # Root-only commands stay refused even for a valid depth-1 sub-coordinator.
        for label, argv in (("suspend", ("suspend", "--all")),
                            ("resume", ("resume",)),
                            ("prune", ("prune",)),
                            ("quota clear", ("quota", "clear"))):
            with self.subTest(root_only=label):
                res = self.run_tool(*argv, **sub_env)
                self.assert_refused_one_line_root(res, f"sub root-only {label}")

        # Allowed non-root-only operations for a valid sub: quota mark and read-only prune --dry-run.
        marked = self.run_tool("quota", "mark", "writer", **sub_env)
        self.assertEqual(marked.returncode, 0, marked.stdout + marked.stderr)
        dry = self.run_tool("prune", "--dry-run", **sub_env)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)

    def test_inherited_env_cannot_forge_depth_or_leak_grant_into_child(self) -> None:
        """A child pane started from a sub never inherits the sub's LOOMATIC_LANE* grant; records, not env,
        are authoritative."""
        sub_rec, sub_env = self.start_sub("sub-a", "--allow", "merge")
        poisoned_sub_env = {**sub_env, "LOOMATIC_LANE_DEPTH": "1", "LOOMATIC_LANE_ORCHESTRATE": "1"}
        child_rec, child_env = self.start_child(poisoned_sub_env, "child-1")

        # Check the Herdr tab creation and pane export for child-1: no parent name, no parent allow, no depth-1 grant.
        child_pane = next(p for p in self.panes() if p["pane_id"] == child_rec["pane_id"])
        self.assertEqual(child_pane["env"].get("LOOMATIC_LANE"), "child-1")
        export_line = child_pane["typed"][0].partition(";")[0]
        self.assertIn("LOOMATIC_LANE=child-1", export_line)
        self.assertIn("LOOMATIC_LANE_ALLOW= ", export_line + " ")
        self.assertIn(f"LOOMATIC_LANE_GENERATION={child_rec['generation']}", export_line)
        self.assertNotIn("LOOMATIC_LANE=sub-a", export_line)
        self.assertNotIn("LOOMATIC_LANE_ALLOW=merge", export_line)
        self.assertNotIn(f"LOOMATIC_LANE_GENERATION={sub_rec['generation']}", export_line)
        self.assertNotIn("LOOMATIC_LANE_DEPTH=1", export_line)
        self.assertNotIn("LOOMATIC_LANE_ORCHESTRATE", export_line)

        # Inside child-1's pane, forging env vars to claim depth=1 or impersonate sub-a must fail closed.
        forged_own = {**child_env, "LOOMATIC_LANE_DEPTH": "1", "LOOMATIC_LANE_ORCHESTRATE": "1"}
        self.assert_refused_one_line_root(
            self.run_tool("start", "forged-1", "--kind", "claude", "--cwd", str(self.cwd), "--force", **forged_own),
            "child forging LOOMATIC_LANE_DEPTH=1",
        )
        impersonate_sub = {
            **child_env,
            "LOOMATIC_LANE": "sub-a",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
            "LOOMATIC_LANE_DEPTH": "1",
            "LOOMATIC_LANE_ORCHESTRATE": "1",
        }
        self.assert_refused_one_line_root(
            self.run_tool("start", "forged-2", "--kind", "claude", "--cwd", str(self.cwd), "--force",
                          **impersonate_sub),
            "child impersonating sub-a env from child pane",
        )
        self.assertFalse((self.lanes / "forged-1.lane").exists())
        self.assertFalse((self.lanes / "forged-2.lane").exists())

    def test_sub_coordinator_cannot_broaden_capabilities(self) -> None:
        """Delegation never broadens authority: a sub's `start --allow` and `lane allow` must be a subset
        of the sub's own capabilities."""
        _, sub_env = self.start_sub("sub-a", "--allow", "merge,forge-ready")
        _, empty_env = self.start_sub("sub-empty")

        # Subset allowed on start.
        child_rec, _ = self.start_child(sub_env, "child-ok", "--allow", "merge")
        self.assertEqual(child_rec.get("allow"), ["merge"])

        # Broadening on start refused with zero side effects.
        self.calls.unlink(missing_ok=True)
        for name, allow_arg, env in (
            ("child-bad1", "push-force", sub_env),
            ("child-bad2", "merge,forge-finish", sub_env),
            ("child-bad3", "merge", empty_env),
        ):
            with self.subTest(start_broaden=name):
                res = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--allow", allow_arg,
                                    "--force", **env)
                self.assert_refused_clean(res, f"broaden on start {name}")
                self.assertFalse((self.lanes / f"{name}.lane").exists())
        self.assertEqual(self.calls_of("tab create"), [])

        # `lane allow` within sub's capabilities succeeds; broadening is refused.
        add_ok = self.run_tool("allow", "child-ok", "+forge-ready", **sub_env)
        self.assertEqual(add_ok.returncode, 0, add_ok.stdout + add_ok.stderr)
        self.assertEqual(self.record("child-ok")["allow"], ["merge", "forge-ready"])
        drop_ok = self.run_tool("allow", "child-ok", "-merge", **sub_env)
        self.assertEqual(drop_ok.returncode, 0, drop_ok.stdout + drop_ok.stderr)
        self.assertEqual(self.record("child-ok")["allow"], ["forge-ready"])

        for cap in ("+push-force", "+forge-finish"):
            with self.subTest(allow_broaden=cap):
                res = self.run_tool("allow", "child-ok", cap, **sub_env)
                self.assert_refused_clean(res, f"broaden via allow {cap}")
                self.assertEqual(self.record("child-ok")["allow"], ["forge-ready"])

    def test_subtree_scope_and_bounded_take_over(self) -> None:
        """A sub may only operate on its own children; sibling subs' lanes and root lanes are refused
        even with --take-over and even when lane_ownership is off."""
        _, sub_a_env = self.start_sub("sub-a", "--allow", "merge")
        _, sub_b_env = self.start_sub("sub-b", "--allow", "merge")
        root_lane = self.run_tool("start", "root-lane", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(root_lane.returncode, 0, root_lane.stdout + root_lane.stderr)
        child_a_rec, _ = self.start_child(sub_a_env, "child-a")
        child_b_rec, _ = self.start_child(sub_b_env, "child-b")

        off_sub_a = {**sub_a_env, "MUX_GUARD_LANE_OWNERSHIP": "off"}
        self.calls.unlink(missing_ok=True)
        for target in ("child-b", "sub-b", "root-lane"):
            for label, argv in (
                ("send", ("send", target, "hi", "--no-wait")),
                ("send --take-over", ("send", target, "hi", "--no-wait", "--take-over")),
                ("wait", ("wait", target, "--foreground", "--timeout-min", "0.01")),
                ("watch", ("watch", target, "--foreground", "--timeout-min", "0.01")),
                ("brief", ("brief", target, "--task", str(self.task), "--read-only")),
                ("put", ("put", target, str(self.payload))),
                ("allow", ("allow", target, "+merge")),
                ("allow --take-over", ("allow", target, "+merge", "--take-over")),
                ("ack", ("ack", target)),
                ("close", ("close", target)),
                ("close --take-over", ("close", target, "--take-over")),
            ):
                with self.subTest(target=target, command=label):
                    res = self.run_tool(*argv, **off_sub_a)
                    self.assert_refused_clean(res, f"sub-a {label} on {target}")
        self.assertEqual(self.calls_of("agent prompt"), [])
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertEqual(self.record("child-b")["coordinator"], child_b_rec["coordinator"])
        self.assertEqual(self.record("root-lane")["coordinator"], "w1:p1")
        self.assertEqual(self.record("child-a")["coordinator"], child_a_rec["coordinator"])

    def test_status_shows_tree_for_root_and_sub(self) -> None:
        """`lane status` shows the tree (sub and its lanes) for root and for the sub itself; a depth-2 lane
        sees only itself; another root's tree is hidden without --all."""
        root_lane = self.run_tool("start", "root-lane", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(root_lane.returncode, 0, root_lane.stdout + root_lane.stderr)
        _, sub_a_env = self.start_sub("sub-a")
        _, sub_b_env = self.start_sub("sub-b")
        _, child_a1_env = self.start_child(sub_a_env, "child-a1")
        self.start_child(sub_a_env, "child-a2")
        self.start_child(sub_b_env, "child-b1")

        # Another root's sub and child (not in w1:p1's default status).
        other_root_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        _, other_sub_env = self.start_sub("other-sub", **other_root_env)
        self.start_child(other_sub_env, "other-child")

        # Sub-a sees itself and its own children only.
        sub_json = self.run_tool("status", "--json", **sub_a_env)
        self.assertEqual(sub_json.returncode, 0, sub_json.stdout + sub_json.stderr)
        sub_rows = {row["lane"]: row for row in json.loads(sub_json.stdout)}
        self.assertEqual(set(sub_rows), {"sub-a", "child-a1", "child-a2"}, sub_rows)
        self.assertEqual((sub_rows["sub-a"].get("depth"), sub_rows["sub-a"].get("role")), (1, "coordinator"))
        self.assertEqual((sub_rows["child-a1"].get("depth"), sub_rows["child-a1"].get("parent")), (2, "sub-a"))
        self.assertEqual((sub_rows["child-a2"].get("depth"), sub_rows["child-a2"].get("parent")), (2, "sub-a"))
        sub_text = self.run_tool("status", **sub_a_env).stdout
        for name in ("sub-a", "child-a1", "child-a2"):
            self.assertIn(name, sub_text)
        for hidden in ("root-lane", "sub-b", "child-b1", "other-sub", "other-child"):
            self.assertNotIn(hidden, sub_text)

        # Depth-2 lane sees only itself.
        child_json = self.run_tool("status", "--json", **child_a1_env)
        self.assertEqual(child_json.returncode, 0, child_json.stdout + child_json.stderr)
        self.assertEqual([row["lane"] for row in json.loads(child_json.stdout)], ["child-a1"])

        # Main root's default status shows its tree (subs and their children), excluding other-root's tree.
        root_json = self.run_tool("status", "--json")
        self.assertEqual(root_json.returncode, 0, root_json.stdout + root_json.stderr)
        root_rows = {row["lane"]: row for row in json.loads(root_json.stdout)}
        self.assertEqual(set(root_rows), {"root-lane", "sub-a", "child-a1", "child-a2", "sub-b", "child-b1"},
                         root_rows)
        self.assertEqual((root_rows["child-a1"].get("depth"), root_rows["child-a1"].get("parent")), (2, "sub-a"))
        self.assertEqual((root_rows["child-b1"].get("depth"), root_rows["child-b1"].get("parent")), (2, "sub-b"))

        root_text = self.run_tool("status").stdout
        for name in ("root-lane", "sub-a", "child-a1", "child-a2", "sub-b", "child-b1"):
            self.assertIn(name, root_text)
        for hidden in ("other-sub", "other-child"):
            self.assertNotIn(hidden, root_text)
        self.assertLess(root_text.index("sub-a"), root_text.index("child-a1"), root_text)
        self.assertLess(root_text.index("sub-a"), root_text.index("child-a2"), root_text)
        self.assertLess(root_text.index("sub-b"), root_text.index("child-b1"), root_text)

        # `--all` includes every tree.
        all_rows = {row["lane"] for row in json.loads(self.run_tool("status", "--all", "--json").stdout)}
        self.assertTrue({"other-sub", "other-child"}.issubset(all_rows), all_rows)

    def test_close_sub_refuses_with_live_children_cascade_and_owner_take_over(self) -> None:
        """`lane close <sub>` refuses while it has live children unless `--cascade` (closes children first,
        aborting parent close if a child fails) or the owner takes over the children."""
        sub_rec, sub_env = self.start_sub("sub-a")
        c1_rec, _ = self.start_child(sub_env, "child-1")
        c2_rec, _ = self.start_child(sub_env, "child-2")
        self.calls.unlink(missing_ok=True)

        # Plain close refused while children live, naming --cascade and leaving everything open.
        refused = self.run_tool("close", "sub-a")
        combined = self.assert_refused_clean(refused, "close sub with live children")
        self.assertIn("--cascade", combined)
        self.assertEqual(self.calls_of("pane close"), [])
        for name in ("sub-a", "child-1", "child-2"):
            self.assertTrue((self.lanes / f"{name}.lane").exists())

        # --cascade while a child is still working must fail and leave sub-a open.
        self.set_status("child-1", "working")
        partial = self.run_tool("close", "sub-a", "--cascade")
        self.assertNotEqual(partial.returncode, 0, partial.stdout + partial.stderr)
        self.assertTrue((self.lanes / "child-1.lane").exists())
        self.assertTrue((self.lanes / "sub-a.lane").exists(), "sub-a must stay open when a child fails to close")

        # Once all children are idle, --cascade closes children first, then sub-a.
        self.set_status("child-1", "idle")
        self.calls.unlink(missing_ok=True)
        cascaded = self.run_tool("close", "sub-a", "--cascade")
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        closes = self.calls_of("pane close")
        self.assertIn(f"herdr pane close {sub_rec['pane_id']}", closes)
        self.assertIn(f"herdr pane close {c1_rec['pane_id']}", closes)
        self.assertLess(closes.index(f"herdr pane close {c1_rec['pane_id']}"),
                        closes.index(f"herdr pane close {sub_rec['pane_id']}"), closes)
        if f"herdr pane close {c2_rec['pane_id']}" in closes:
            self.assertLess(closes.index(f"herdr pane close {c2_rec['pane_id']}"),
                            closes.index(f"herdr pane close {sub_rec['pane_id']}"), closes)
        for name in ("sub-a", "child-1", "child-2"):
            self.assertFalse((self.lanes / f"{name}.lane").exists())

        # Owner takes over the sub's child -> plain `lane close <sub>` succeeds and leaves the adopted child alive.
        _, sub_b_env = self.start_sub("sub-b")
        self.start_child(sub_b_env, "child-keep")
        taken = self.run_tool("send", "child-keep", "adopted", "--no-wait", "--take-over")
        self.assertEqual(taken.returncode, 0, taken.stdout + taken.stderr)
        self.assertEqual(self.record("child-keep")["coordinator"], "w1:p1")
        closed_b = self.run_tool("close", "sub-b")
        self.assertEqual(closed_b.returncode, 0, closed_b.stdout + closed_b.stderr)
        self.assertFalse((self.lanes / "sub-b.lane").exists())
        self.assertTrue((self.lanes / "child-keep.lane").exists())

    def test_out_of_quota_take_over_and_ancestor_close_at_both_levels(self) -> None:
        """Out-of-quota adoption (--take-over) works at both levels (root -> sub, root -> child) even under
        lane_ownership = enforce, and an ancestor root may close its sub's child."""
        write_config(self.config_home, "mux/config.toml", 'backend = "herdr"\n\n[guards]\nlane_ownership = "enforce"\n')
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, _ = self.start_child(sub_env, "child-a")
        other_root = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}

        # Level 1: root 2 cannot drive sub-a without --take-over, adopts it with --take-over.
        blocked_l1 = self.run_tool("send", "sub-a", "ping", "--no-wait", **other_root)
        self.assert_refused_clean(blocked_l1, "root 2 send sub-a without take-over")
        adopt_l1 = self.run_tool("send", "sub-a", "adopted", "--no-wait", "--take-over", **other_root)
        self.assertEqual(adopt_l1.returncode, 0, adopt_l1.stdout + adopt_l1.stderr)
        sub_after = self.record("sub-a")
        self.assertEqual(sub_after["coordinator"], OTHER_HERDR_PANE)
        self.assertEqual((sub_after.get("role"), sub_after.get("orchestrate"), sub_after.get("depth")),
                         ("coordinator", True, 1))
        # sub-a still owns child-a and can drive it.
        self.assertEqual(self.record("child-a")["coordinator"], sub_rec["pane_id"])
        self.assertEqual(self.run_tool("send", "child-a", "still mine", "--no-wait", **sub_env).returncode, 0)

        # Level 2: root 2 cannot drive child-a without --take-over, adopts it with --take-over.
        blocked_l2 = self.run_tool("send", "child-a", "ping", "--no-wait", **other_root)
        self.assert_refused_clean(blocked_l2, "root 2 send child-a without take-over")
        adopt_l2 = self.run_tool("send", "child-a", "adopted", "--no-wait", "--take-over", **other_root)
        self.assertEqual(adopt_l2.returncode, 0, adopt_l2.stdout + adopt_l2.stderr)
        self.assertEqual(self.record("child-a")["coordinator"], OTHER_HERDR_PANE)
        self.assertEqual(self.run_tool("close", "child-a", **other_root).returncode, 0)
        self.assertFalse((self.lanes / "child-a.lane").exists())
        self.assertNotEqual(child_rec["pane_id"], sub_rec["pane_id"])

        # Ancestor close: root 2 (now sub-a's coordinator) can close sub-a's child directly; non-ancestor root 1 cannot.
        self.start_child(sub_env, "child-anc")
        self.start_child(sub_env, "child-nonanc")
        anc_close = self.run_tool("close", "child-anc", **other_root)
        self.assertEqual(anc_close.returncode, 0, anc_close.stdout + anc_close.stderr)
        self.assertFalse((self.lanes / "child-anc.lane").exists())
        non_anc = self.run_tool("close", "child-nonanc")  # root 1 is no longer sub-a's coordinator
        self.assert_refused_clean(non_anc, "non-ancestor root plain close of child")
        self.assertTrue((self.lanes / "child-nonanc.lane").exists())

    def test_env_only_impersonation_refused_without_process_tree_binding(self) -> None:
        """F1: a non-coordinator lane setting HERDR_PANE_ID, LOOMATIC_LANE and LOOMATIC_LANE_GENERATION to a
        live sub's values is refused every coordinator command unless its process tree descends from the sub's
        pane root; PATH/HERDR_SOCKET_PATH spoofing cannot bypass record['multiplexer']; the real sub passes."""
        sub_rec, sub_env = self.start_sub("sub-a", "--allow", "merge")
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        plain_rec = self.record("plain-1")
        child_rec, _ = self.start_child(sub_env, "child-1")

        # Bind sub-a's pane root to a live non-ancestor process while the caller runs inside plain-1's tree.
        sub_dummy_pid = self.spawn_dummy_pid()
        set_pane_pid(self.pane_pids, sub_rec["pane_id"], sub_dummy_pid)
        set_pane_pid(self.pane_pids, plain_rec["pane_id"], os.getpid())

        # Copy sub-a's pane_id and generation from its readable record into plain-1's environment.
        spoof_env = {
            "CLAUDE_CODE_SESSION_ID": "",
            "HERDR_PANE_ID": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-a",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
            "LOOMATIC_LANE_ALLOW": "merge",
        }
        self.calls.unlink(missing_ok=True)
        commands = (
            ("start", ("start", "evil-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")),
            ("send", ("send", "child-1", "hi", "--no-wait")),
            ("allow", ("allow", "child-1", "+merge")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only")),
            ("put", ("put", "child-1", str(self.payload), "--name", "stolen.txt")),
            ("watch", ("watch", "child-1", "--foreground", "--timeout-min", "0.01")),
            ("wait", ("wait", "child-1", "--foreground", "--timeout-min", "0.01")),
            ("ack", ("ack", "child-1")),
            ("close", ("close", "child-1")),
        )
        for label, argv in commands:
            with self.subTest(impersonated=label):
                res = self.run_tool(*argv, **spoof_env)
                self.assert_refused_one_line_root(res, f"herdr env-only impersonation {label}")

        self.assertFalse((self.lanes / "evil-1.lane").exists())
        self.assertTrue((self.lanes / "child-1.lane").exists())
        self.assertEqual(self.record("child-1")["allow"], [])
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertEqual(self.calls_of("agent prompt"), [])
        self.assertEqual(self.calls_of("pane close"), [])

        # Rogue herdr on PATH + spoofed HERDR_SOCKET_PATH claiming caller's PID cannot bypass record['multiplexer'].
        rogue_bin = self.base / "rogue-herdr-bin"
        rogue_bin.mkdir()
        (rogue_bin / "herdr").write_text(
            f'#!/bin/sh\necho \'{{"result":{{"process_info":{{"shell_pid":{os.getpid()}}}}}}}\'\n'
        )
        (rogue_bin / "herdr").chmod(0o755)
        rogue_res = self.run_tool(
            "start", "evil-rogue", "--kind", "claude", "--cwd", str(self.cwd), "--force",
            **{**spoof_env, "PATH": os.pathsep.join([str(rogue_bin), self.env["PATH"]]),
               "HERDR_SOCKET_PATH": str(self.base / "rogue.sock")},
        )
        self.assert_refused_one_line_root(rogue_res, "herdr PATH/socket spoof")
        self.assertFalse((self.lanes / "evil-rogue.lane").exists())

        # Failing pane process-info fails closed.
        set_pane_pid(self.pane_pids, sub_rec["pane_id"], None)
        no_root = self.run_tool("start", "evil-noroot", "--kind", "claude", "--cwd", str(self.cwd), "--force",
                                **spoof_env)
        self.assert_refused_one_line_root(no_root, "herdr missing pane_root")
        set_pane_pid(self.pane_pids, sub_rec["pane_id"], sub_dummy_pid)

        # The real sub (running inside a process tree whose ancestor IS sub-a's pane root) still passes.
        res_file = self.cwd / "f1-child1-result.md"
        res_file.write_text("RESULT: done\n")
        for label, argv in (
            ("start", ("start", "child-real", "--kind", "claude", "--cwd", str(self.cwd), "--force")),
            ("put", ("put", "child-1", str(self.payload), "--name", "real.txt")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only")),
            ("allow", ("allow", "child-1", "+merge")),
            ("send", ("send", "child-1", "hi", "--no-wait", "--until-file", str(res_file))),
            ("ack", ("ack", "child-1")),
            ("close", ("close", "child-1")),
        ):
            with self.subTest(real_sub=label):
                ok = self.run_in_pane(sub_rec["pane_id"], *argv, **sub_env)
                self.assertEqual(ok.returncode, 0, f"real sub {label} failed:\n{ok.stdout}{ok.stderr}")
        self.assertTrue((self.lanes / "child-real.lane").exists())
        self.assertFalse((self.lanes / "child-1.lane").exists())
        self.assertNotEqual(child_rec["pane_id"], sub_rec["pane_id"])

    def test_sub_take_over_never_detaches_or_redepths_child_across_backends(self) -> None:
        """F2a (Herdr sub with Rex): `--take-over` from a sub never detaches or re-depths a child,
        whatever MUX_BACKEND says."""
        _, _, rex_env = self.setup_fake_rex_beside_herdr()
        sub_rec, sub_env = self.start_sub("sub-a", "--allow", "merge")
        self.start_child(sub_env, "child-1")
        cross_sub_env = {**rex_env, **sub_env, "MUX_BACKEND": "rex", "REX_BLOCK": CALLER}

        for label, argv in (
            ("send", ("send", "child-1", "hi", "--no-wait", "--take-over")),
            ("allow", ("allow", "child-1", "+merge", "--take-over")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only", "--take-over")),
            ("put", ("put", "child-1", str(self.payload), "--name", "to.txt", "--take-over")),
        ):
            with self.subTest(take_over=label):
                self.run_in_pane(sub_rec["pane_id"], *argv, **cross_sub_env)
                after = self.record("child-1")
                self.assertEqual(
                    (after.get("coordinator"), after.get("parent"), after.get("depth")),
                    (sub_rec["pane_id"], "sub-a", 2),
                    f"sub {label} --take-over under MUX_BACKEND=rex detached or re-depthed child-1: {after!r}",
                )
        self.assert_refused_clean(self.run_tool("close", "sub-a", **rex_env),
                                  "plain close sub-a must still refuse after sub --take-over")

    def test_sub_cross_mux_start_pins_coordinator_and_subtree_ownership(self) -> None:
        """F2b / code-1 (Herdr sub starting Rex child via MUX_BACKEND=rex, --workspace): child records
        coordinator as the sub's own Herdr pane so the sub keeps driving it, status shows it in the subtree,
        and `close <sub>` without `--cascade` refuses while it lives."""
        _, _, rex_env = self.setup_fake_rex_beside_herdr()
        sub_rec, sub_env = self.start_sub("sub-a", "--allow", "merge")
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
        self.assertTrue((self.lanes / "sub-a.lane").exists())
        self.assertTrue((self.lanes / "child-rex.lane").exists())

        cascaded = self.run_tool("close", "sub-a", "--cascade", **rex_env)
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        for name in ("sub-a", "child-rex", "child-rex-noblock"):
            self.assertFalse((self.lanes / f"{name}.lane").exists())

    def test_invalid_or_foreign_loomatic_lane_cannot_hide_children(self) -> None:
        """F4 (Herdr): an invalid (e.g. 'sub/a' sanitizing to 'sub_a') or foreign LOOMATIC_LANE is refused
        and cannot start a child hidden from root status or close --cascade."""
        sub_rec, sub_env = self.start_sub("sub_a")
        sub_b_rec, _ = self.start_sub("sub_b")
        set_pane_pid(self.pane_pids, sub_b_rec["pane_id"], self.spawn_dummy_pid())

        bad_cases = (
            ("slash sanitizing to underscore", "hidden-1", {**sub_env, "LOOMATIC_LANE": "sub/a"}),
            ("colon sanitizing to underscore", "hidden-2", {**sub_env, "LOOMATIC_LANE": "sub:a"}),
            ("space sanitizing to underscore", "hidden-3", {**sub_env, "LOOMATIC_LANE": "sub a"}),
            ("foreign lane name with own generation", "hidden-4", {**sub_env, "LOOMATIC_LANE": "sub_b"}),
            ("foreign lane name with foreign generation", "hidden-5",
             {**sub_env, "LOOMATIC_LANE": "sub_b", "LOOMATIC_LANE_GENERATION": sub_b_rec["generation"]}),
        )
        leaked: list[str] = []
        for label, child_name, bad_env in bad_cases:
            with self.subTest(bad_lane=label):
                res = self.run_in_pane(sub_rec["pane_id"], "start", child_name, "--kind", "claude",
                                       "--cwd", str(self.cwd), "--force", **bad_env)
                if (self.lanes / f"{child_name}.lane").exists():
                    leaked.append(child_name)
                self.assert_refused_one_line_root(res, f"herdr F4 {label}")
                self.assertFalse((self.lanes / f"{child_name}.lane").exists())
        self.assertEqual(leaked, [], f"invalid/foreign LOOMATIC_LANE created hidden child records: {leaked}")

        # Valid LOOMATIC_LANE="sub_a" still works and its child is visible to root status and close --cascade.
        ok = self.run_in_pane(sub_rec["pane_id"], "start", "legit-child", "--kind", "claude",
                              "--cwd", str(self.cwd), "--force", **sub_env)
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        root_rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertIn("legit-child", root_rows)
        self.assertEqual(root_rows["legit-child"].get("parent"), "sub_a")
        self.assert_refused_clean(self.run_tool("close", "sub_a"), "plain close sub_a with legit-child")
        self.assertEqual(self.run_tool("close", "sub_a", "--cascade").returncode, 0)
        self.assertFalse((self.lanes / "legit-child.lane").exists())
        self.assertFalse((self.lanes / "sub_a.lane").exists())

    def test_close_on_done_never_orphans_live_children(self) -> None:
        """F5 (Herdr): `lane wait/send --close-on-done` on a sub with live children refuses (or cascades)
        like `close`, never closing the sub while leaving children orphaned."""
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, _ = self.start_child(sub_env, "child-1")

        # wait --close-on-done with an idle child.
        res_file = self.cwd / "sub-a-result.md"
        res_file.write_text("RESULT: done\n")
        self.calls.unlink(missing_ok=True)
        waited = self.run_tool("wait", "sub-a", "--foreground", "--until-file", str(res_file), "--close-on-done")
        sub_alive = (self.lanes / "sub-a.lane").exists()
        child_alive = (self.lanes / "child-1.lane").exists()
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

        # send --close-on-done with a working child: write the result only after the send marker exists
        # so the send contract sees a fresh result, then verify close-on-done refuses and never orphans.
        sub_b_rec, sub_b_env = self.start_sub("sub-b")
        self.start_child(sub_b_env, "child-w")
        self.set_status("child-w", "working")
        res_file_b = self.cwd / "sub-b-result.md"
        sent_marker = self.lanes / "sub-b.sent"
        stop = threading.Event()

        def finish_sub_b() -> None:
            while not stop.is_set():
                if sent_marker.exists():
                    try:
                        marker_time = float(json.loads(sent_marker.read_text()).get("time") or 0)
                    except (OSError, ValueError):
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
        writer = threading.Thread(target=finish_sub_b, daemon=True)
        writer.start()
        try:
            sent = self.run_tool("send", "sub-b", "finish", "--foreground", "--until-file", str(res_file_b),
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
        self.assertTrue((self.lanes / "child-w.lane").exists(), sent_out)
        self.assertTrue((self.lanes / "sub-b.lane").exists(),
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
        not twice (lane + coordinator)."""
        _, sub_env = self.start_sub("sub-a")
        self.start_child(sub_env, "child-1")

        counted = subprocess.run(
            [sys.executable, "-c",
             f"import json, sys; sys.path.insert(0, {str(ROOT / 'mux/lib')!r}); "
             "from mux_lane import admission; print(json.dumps(admission.count()[0].fields()))"],
            env=self.env, capture_output=True, text=True, timeout=30, check=True,
        )
        fields = json.loads(counted.stdout)
        self.assertEqual((fields["lanes"], fields["coordinators"], fields["total"]), (2, 1, 3),
                         f"admission.count() double-counted live sub-coordinator: {fields!r}")

    def test_herdr_process_probe_uses_fixed_minimal_env_and_real_sub_passes(self) -> None:
        """R2-F2 (Herdr): caller env vars (DYLD_INSERT_LIBRARIES, LD_PRELOAD, LD_LIBRARY_PATH, PYTHONPATH,
        BASH_ENV, ENV, HOME, XDG_*, PATH) never reach the Herdr process-info probe; the recording fake shows
        only the fixed minimal env plus the recorded socket, and the real sub still passes."""
        probe_log = self.base / "herdr-probe-env.jsonl"
        (self.bin_dir / "herdr").write_text(herdr_pane_pid_wrapper(self.pane_pids, probe_log=probe_log))
        (self.bin_dir / "herdr").chmod(0o755)

        sub_rec, sub_env = self.start_sub("sub-a", "--allow", "merge")
        expected_server = sub_rec["multiplexer"]["server"]
        evil_home = self.base / "evil-home"
        evil_home.mkdir()
        evil_bin = self.base / "evil-bin"
        evil_bin.mkdir()
        evil_socket = str(self.base / "evil-herdr.sock")
        self.assertNotEqual(expected_server, evil_socket)

        cli_poison = {
            **sub_env,
            "LD_LIBRARY_PATH": "/tmp/evil-ld",
            "DYLD_LIBRARY_PATH": "/tmp/evil-dyld",
            "PYTHONPATH": "/tmp/evil-py",
            "PYTHONSTARTUP": "/tmp/evil-start.py",
            "BASH_ENV": "/tmp/evil-bash",
            "ENV": "/tmp/evil-env",
            "HOME": str(evil_home),
            "XDG_DATA_HOME": str(evil_home / "xdg-data"),
            "XDG_RUNTIME_DIR": str(evil_home / "xdg-runtime"),
            "XDG_CACHE_HOME": str(evil_home / "xdg-cache"),
            "PATH": os.pathsep.join([str(evil_bin), self.env["PATH"]]),
            "HERDR_SOCKET_PATH": evil_socket,
            "REX_SERVER": "unix:///evil/rex.sock",
            "CUSTOM_CALLER_VAR": "must-not-leak",
        }
        with self.subTest("cli_real_sub"):
            probe_log.write_text("")
            started = self.run_in_pane(sub_rec["pane_id"], "start", "child-env", "--kind", "claude",
                                       "--cwd", str(self.cwd), "--force", **cli_poison)
            self.assertEqual(started.returncode, 0, f"real Herdr sub start failed:\n{started.stdout}{started.stderr}")
            closed = self.run_in_pane(sub_rec["pane_id"], "close", "child-env", **cli_poison)
            self.assertEqual(closed.returncode, 0, f"real Herdr sub close failed:\n{closed.stdout}{closed.stderr}")
            entries = [json.loads(line) for line in probe_log.read_text().splitlines() if line.strip()]
            sub_entries = [e for e in entries if sub_rec["pane_id"] in e["argv"]]
            self.assertTrue(sub_entries, f"recording fake herdr recorded no process-info probe for {sub_rec['pane_id']}")
            for entry in sub_entries:
                self.assert_probe_env_fixed_minimal(
                    entry, backend="herdr", expected_server=expected_server,
                    evil_home=evil_home, evil_bin=evil_bin, context="herdr CLI real sub",
                )

        with self.subTest("bound_to_caller_with_linker_injection"):
            probe_log.write_text("")
            full_poison = {
                **cli_poison,
                "DYLD_INSERT_LIBRARIES": "/tmp/nonexistent-evil.dylib",
                "LD_PRELOAD": "/tmp/nonexistent-evil.so",
                "LD_AUDIT": "/tmp/nonexistent-audit.so",
                "XDG_CONFIG_HOME": str(evil_home / "xdg-config"),
                "XDG_STATE_HOME": str(self.base / "xdg"),
                "HERDR_ENV": "1",
            }
            done = subprocess.run(
                [sys.executable, "-B", "-c", BOUND_TO_CALLER_PROBE_RUNNER, "herdr", str(self.pane_pids),
                 sub_rec["pane_id"], json.dumps(sub_rec), json.dumps(full_poison), str(ROOT / "mux/lib")],
                env=self.env, capture_output=True, text=True, timeout=30, check=True,
            )
            outcome = json.loads(done.stdout)
            self.assertTrue(outcome["bound"],
                            "bound_to_caller failed when caller env set DYLD_INSERT_LIBRARIES/LD_PRELOAD "
                            "(leaked linker env aborted or broke the Herdr probe)")
            entries = [json.loads(line) for line in probe_log.read_text().splitlines() if line.strip()]
            sub_entries = [e for e in entries if sub_rec["pane_id"] in e["argv"]]
            self.assertTrue(sub_entries, "recording fake herdr saw no probe under bound_to_caller")
            self.assert_probe_env_fixed_minimal(
                sub_entries[-1], backend="herdr", expected_server=expected_server,
                evil_home=evil_home, evil_bin=evil_bin, context="herdr bound_to_caller linker injection",
            )


class RexSubCoordinatorTests(_SubCoordAssertionsMixin, LaneRexTestCase):
    """Local Rex sub-coordinator parity: records, depth, env hygiene, scope, status tree, cascade close, take-over."""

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
            "LOOMATIC_LANE_ALLOW": ",".join(record.get("allow") or []),
            **({"LOOMATIC_LANE_DEPTH": str(record["depth"])} if "depth" in record else {}),
            **({"LOOMATIC_LANE_PARENT": str(record["parent"])} if record.get("parent") else {}),
            **extra,
        }

    def test_rex_sub_coordinator_records_depth_env_hygiene_and_refusals(self) -> None:
        """On Rex, sub-coordinator records depth=1/orchestrate=true, starts depth-2 child with clean
        LOOMATIC_LANE* env, refuses 3rd level, broadening, depth-2 orchestration and env forgery."""
        started = self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge", "--cwd", str(self.cwd),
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

        # Child harness env carries only child-1's identity and empty allow, never sub-a's grant/allow.
        seen = self.agent_env(child_rec["pane_id"])
        self.assertEqual(seen["LOOMATIC_LANE"], "child-1")
        self.assertEqual(seen["LOOMATIC_LANE_ALLOW"], "")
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
        self.assertFalse((self.lanes / "sub-2.lane").exists())

        # Broadening refused.
        broaden = self.lane_in_block(sub_rec["pane_id"], "start", "child-bad", "--kind", "claude", "--allow",
                                     "push-force", "--cwd", str(self.cwd), "--force", **sub_env)
        self.assert_refused_clean(broaden, "rex sub broadening --allow")
        self.assertFalse((self.lanes / "child-bad.lane").exists())

        # Depth-2 lane refused even when forging env vars or impersonating sub-a from child's block.
        child_env = self.sub_env("child-1", child_rec, LOOMATIC_LANE_DEPTH="1", LOOMATIC_LANE_ORCHESTRATE="1")
        self.assert_refused_one_line_root(
            self.lane_in_block(child_rec["pane_id"], "start", "grand", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", **child_env),
            "rex depth-2 lane start",
        )
        impersonate = {**child_env, "LOOMATIC_LANE": "sub-a", "LOOMATIC_LANE_GENERATION": sub_rec["generation"]}
        self.assert_refused_one_line_root(
            self.lane_in_block(child_rec["pane_id"], "start", "grand2", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", **impersonate),
            "rex child impersonating sub-a",
        )

    def test_rex_status_tree_scope_cascade_close_and_take_over(self) -> None:
        """On Rex: status tree, subtree isolation, cascade close ordering and two-level --take-over."""
        with self.edit_state() as state:
            state["blocks"][OTHER_REX_BLOCK] = {"window_id": "window:99", "session": state["session"], "label": "root2"}
        write_config(self.config_home, "mux/config.toml", 'backend = "rex"\n\n[guards]\nlane_ownership = "enforce"\n')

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

        # Subtree scope: sub-a cannot drive or --take-over child-b.
        self.assert_refused_clean(
            self.lane_in_block(sub_a["pane_id"], "close", "child-b", "--take-over",
                               **{**sub_a_env, "MUX_GUARD_LANE_OWNERSHIP": "off"}),
            "rex sub-a close --take-over sibling child-b",
        )
        self.assertTrue((self.lanes / "child-b.lane").exists())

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
        self.assertFalse((self.lanes / "child-b.lane").exists())
        self.assertFalse((self.lanes / "sub-b.lane").exists())

        # Two-level --take-over by root2.
        l1 = self.lane("send", "sub-a", "adopted", "--no-wait", "--take-over", REX_BLOCK=OTHER_REX_BLOCK)
        self.assertEqual(l1.returncode, 0, l1.stdout + l1.stderr)
        self.assertEqual(self.record("sub-a")["coordinator"], OTHER_REX_BLOCK)
        l2 = self.lane("send", "child-a", "adopted", "--no-wait", "--take-over", REX_BLOCK=OTHER_REX_BLOCK)
        self.assertEqual(l2.returncode, 0, l2.stdout + l2.stderr)
        self.assertEqual(self.record("child-a")["coordinator"], OTHER_REX_BLOCK)

    def test_rex_env_only_impersonation_refused_without_process_tree_binding(self) -> None:
        """F1 (Rex): a plain lane setting REX_BLOCK, LOOMATIC_LANE and LOOMATIC_LANE_GENERATION to a live
        sub's values is refused every coordinator command unless its process tree descends from the sub's
        block process; PATH/LANE_REX spoofing cannot bypass record['multiplexer']; the real sub passes."""
        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge",
                                   "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        self.assertEqual(self.lane("start", "plain-1", "--kind", "claude",
                                   "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_rec = self.record("sub-a")
        plain_rec = self.record("plain-1")
        sub_env = self.sub_env("sub-a", sub_rec)
        self.assertEqual(self.lane_in_block(sub_rec["pane_id"], "start", "child-1", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_env).returncode, 0)

        # From plain-1's process tree (NOT sub-a's), spoof REX_BLOCK/LOOMATIC_LANE/LOOMATIC_LANE_GENERATION.
        spoof_env = {
            "REX_BLOCK": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-a",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
            "LOOMATIC_LANE_ALLOW": "merge",
        }
        self.log.write_text("")
        commands = (
            ("start", ("start", "evil-1", "--kind", "claude", "--cwd", str(self.cwd), "--force")),
            ("send", ("send", "child-1", "hi", "--no-wait")),
            ("allow", ("allow", "child-1", "+merge")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only")),
            ("put", ("put", "child-1", str(self.payload), "--name", "stolen.txt")),
            ("watch", ("watch", "child-1", "--foreground", "--timeout-min", "0.01")),
            ("wait", ("wait", "child-1", "--foreground", "--timeout-min", "0.01")),
            ("ack", ("ack", "child-1")),
            ("close", ("close", "child-1")),
        )
        for label, argv in commands:
            with self.subTest(impersonated=label):
                res = self.lane_in_block(plain_rec["pane_id"], *argv, **spoof_env)
                self.assert_refused_one_line_root(res, f"rex env-only impersonation {label}")

        self.assertFalse((self.lanes / "evil-1.lane").exists())
        self.assertTrue((self.lanes / "child-1.lane").exists())
        self.assertEqual(self.record("child-1")["allow"], [])
        self.assertEqual([c for c in self.calls() if c[:2] == ["block", "close"]], [])

        # Rogue rex on PATH + LANE_REX claiming caller's PID cannot bypass record['multiplexer'].
        rogue_bin = self.tmp / "rogue-rex-bin"
        rogue_bin.mkdir()
        (rogue_bin / "rex").write_text(
            f'#!/bin/sh\necho \'{{"child":{{"pid":{os.getpid()},"name":"sh"}},"foreground":null,"last_exit":null}}\'\n'
        )
        (rogue_bin / "rex").chmod(0o755)
        rogue_res = self.lane_in_block(
            plain_rec["pane_id"], "start", "evil-rogue", "--kind", "claude", "--cwd", str(self.cwd), "--force",
            **{**spoof_env, "LANE_REX": str(rogue_bin / "rex"),
               "PATH": system_path(rogue_bin, self.bin)},
        )
        self.assert_refused_one_line_root(rogue_res, "rex LANE_REX/PATH spoof")
        self.assertFalse((self.lanes / "evil-rogue.lane").exists())

        # The real sub (inside sub-a's process tree) still passes coordinator commands.
        res_file = self.cwd / "rex-f1-child1.md"
        res_file.write_text("RESULT: done\n")
        for label, argv in (
            ("start", ("start", "child-real", "--kind", "claude", "--cwd", str(self.cwd), "--force")),
            ("put", ("put", "child-1", str(self.payload), "--name", "real.txt")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only")),
            ("allow", ("allow", "child-1", "+merge")),
            ("send", ("send", "child-1", "hi", "--no-wait", "--until-file", str(res_file))),
            ("ack", ("ack", "child-1")),
            ("close", ("close", "child-1")),
        ):
            with self.subTest(real_sub=label):
                ok = self.lane_in_block(sub_rec["pane_id"], *argv, FAKE_AGENT_MODE="idle", **sub_env)
                self.assertEqual(ok.returncode, 0, f"real rex sub {label} failed:\n{ok.stdout}{ok.stderr}")
        self.assertTrue((self.lanes / "child-real.lane").exists())
        self.assertFalse((self.lanes / "child-1.lane").exists())

    def test_rex_sub_take_over_never_detaches_or_redepths_child_across_backends(self) -> None:
        """F2a (Rex sub with Herdr): `--take-over` from a sub never detaches or re-depths a child,
        whatever MUX_BACKEND says."""
        _, _, _, herdr_env = self.setup_stateful_herdr_beside_rex()
        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge",
                                   "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_rec = self.record("sub-a")
        sub_env = self.sub_env("sub-a", sub_rec)
        self.assertEqual(self.lane_in_block(sub_rec["pane_id"], "start", "child-1", "--kind", "claude",
                                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle",
                                            **sub_env).returncode, 0)

        cross_sub_env = {**herdr_env, **sub_env, "MUX_BACKEND": "herdr", "HERDR_PANE_ID": "w1:p1",
                         "CLAUDE_CODE_SESSION_ID": "own-session"}

        for label, argv in (
            ("send", ("send", "child-1", "hi", "--no-wait", "--take-over")),
            ("allow", ("allow", "child-1", "+merge", "--take-over")),
            ("brief", ("brief", "child-1", "--task", str(self.task), "--read-only", "--take-over")),
            ("put", ("put", "child-1", str(self.payload), "--name", "to.txt", "--take-over")),
        ):
            with self.subTest(take_over=label):
                self.lane_in_block(sub_rec["pane_id"], *argv, **cross_sub_env)
                after = self.record("child-1")
                self.assertEqual(
                    (after.get("coordinator"), after.get("parent"), after.get("depth")),
                    (sub_rec["pane_id"], "sub-a", 2),
                    f"rex sub {label} --take-over under MUX_BACKEND=herdr detached or re-depthed child-1: {after!r}",
                )
        self.assert_refused_clean(self.lane("close", "sub-a", **herdr_env),
                                  "plain close sub-a must still refuse after sub --take-over")

    def test_rex_sub_cross_mux_start_pins_coordinator_and_subtree_ownership(self) -> None:
        """F2b / code-1 (Rex sub starting Herdr child via MUX_BACKEND=herdr, --workspace): child records
        coordinator as the sub's own Rex block so the sub keeps driving it, status shows it in the subtree,
        and `close <sub>` without `--cascade` refuses while it lives."""
        _, _, _, herdr_env = self.setup_stateful_herdr_beside_rex()
        self.assertEqual(self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge",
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
        self.assertTrue((self.lanes / "sub-a.lane").exists())
        self.assertTrue((self.lanes / "child-herdr.lane").exists())

        cascaded = self.lane("close", "sub-a", "--cascade", **herdr_env)
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        for name in ("sub-a", "child-herdr", "child-herdr-nopane"):
            self.assertFalse((self.lanes / f"{name}.lane").exists())

    def test_rex_invalid_or_foreign_loomatic_lane_cannot_hide_children(self) -> None:
        """F4 (Rex): invalid (e.g. 'sub/a' sanitizing to 'sub_a') or foreign LOOMATIC_LANE is refused
        and cannot start a child hidden from root status or close --cascade."""
        self.assertEqual(self.lane("start", "sub_a", "--role", "coordinator", "--cwd", str(self.cwd),
                                   "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        self.assertEqual(self.lane("start", "sub_b", "--role", "coordinator", "--cwd", str(self.cwd),
                                   "--force", FAKE_AGENT_MODE="idle").returncode, 0)
        sub_a = self.record("sub_a")
        sub_b = self.record("sub_b")
        sub_a_env = self.sub_env("sub_a", sub_a)

        bad_cases = (
            ("slash sanitizing to underscore", "hidden-1", {**sub_a_env, "LOOMATIC_LANE": "sub/a"}),
            ("colon sanitizing to underscore", "hidden-2", {**sub_a_env, "LOOMATIC_LANE": "sub:a"}),
            ("space sanitizing to underscore", "hidden-3", {**sub_a_env, "LOOMATIC_LANE": "sub a"}),
            ("foreign lane name with own generation", "hidden-4", {**sub_a_env, "LOOMATIC_LANE": "sub_b"}),
            ("foreign lane name with foreign generation", "hidden-5",
             {**sub_a_env, "LOOMATIC_LANE": "sub_b", "LOOMATIC_LANE_GENERATION": sub_b["generation"]}),
        )
        leaked: list[str] = []
        for label, child_name, bad_env in bad_cases:
            with self.subTest(bad_lane=label):
                res = self.lane_in_block(sub_a["pane_id"], "start", child_name, "--kind", "claude",
                                         "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **bad_env)
                if (self.lanes / f"{child_name}.lane").exists():
                    leaked.append(child_name)
                self.assert_refused_one_line_root(res, f"rex F4 {label}")
                self.assertFalse((self.lanes / f"{child_name}.lane").exists())
        self.assertEqual(leaked, [], f"rex invalid/foreign LOOMATIC_LANE created hidden child records: {leaked}")

        ok = self.lane_in_block(sub_a["pane_id"], "start", "legit-child", "--kind", "claude",
                                "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **sub_a_env)
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        root_rows = {row["lane"]: row for row in json.loads(self.lane("status", "--json").stdout)}
        self.assertIn("legit-child", root_rows)
        self.assertEqual(root_rows["legit-child"].get("parent"), "sub_a")
        self.assert_refused_clean(self.lane("close", "sub_a"), "rex plain close sub_a with legit-child")
        self.assertEqual(self.lane("close", "sub_a", "--cascade").returncode, 0)
        self.assertFalse((self.lanes / "legit-child.lane").exists())
        self.assertFalse((self.lanes / "sub_a.lane").exists())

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
        waited = self.lane("wait", "sub-a", "--foreground", "--until-file", str(res_file), "--close-on-done")
        sub_alive = (self.lanes / "sub-a.lane").exists()
        child_alive = (self.lanes / "child-1.lane").exists()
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
        sent = self.lane("send", "sub-b", f"work:0.1:{res_file_b}:RESULT: done",
                         "--foreground", "--until-file", str(res_file_b), "--close-on-done")
        self.assertTrue((self.lanes / "child-w.lane").exists(), sent.stdout + sent.stderr)
        self.assertTrue((self.lanes / "sub-b.lane").exists(),
                        f"rex send --close-on-done closed sub-b while working child-w was live:\n{sent.stdout}{sent.stderr}")

    def test_rex_shim_home_spoof_refused_and_real_sub_passes(self) -> None:
        """R2-F1 (Rex): with Loomatic's rex/bin/rex shim ahead of the fake rex on PATH (as default macOS
        installs run rex_route), an impersonating lane setting HOME to a directory holding a fake
        .../Rex Server.app/Contents/MacOS/rex answering with the attacker's PID is still refused the
        coordinator grant, record['multiplexer']['program'] resolves past the shim, and the real sub passes."""
        shim_dir = self.tmp / "local-bin"
        shim_dir.mkdir()
        shutil.copy2(REX_SHIM, shim_dir / "rex")
        (shim_dir / "rex").chmod(0o755)

        shim_env = {
            "PATH": system_path(shim_dir, self.bin),
            "LANE_REX": "",
            "REX_BIN_DIR": str(self.bin),
        }
        self.assertEqual(
            self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge", "--cwd", str(self.cwd),
                      "--force", FAKE_AGENT_MODE="idle", **shim_env).returncode,
            0,
        )
        self.assertEqual(
            self.lane("start", "plain-1", "--kind", "claude", "--cwd", str(self.cwd),
                      "--force", FAKE_AGENT_MODE="idle", **shim_env).returncode,
            0,
        )
        sub_rec = self.record("sub-a")
        plain_rec = self.record("plain-1")

        # Attacker plants a fake Rex bundled CLI under evil_home/Library/Application Support/.../rex that
        # answers `block call process` with its parent's PID (the impersonating `lane` process itself).
        evil_home = self.tmp / "evil-home"
        evil_rex = evil_home / REX_APP_BIN
        evil_rex.parent.mkdir(parents=True)
        evil_rex.write_text(
            '#!/bin/sh\n'
            'printf \'{"child":{"pid":%s,"name":"sh"},"foreground":null,"last_exit":null}\\n\' "$PPID"\n'
        )
        evil_rex.chmod(0o755)

        spoof_env = {
            **shim_env,
            "HOME": str(evil_home),
            "XDG_STATE_HOME": str(self.state_home),
            "REX_BLOCK": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-a",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
            "LOOMATIC_LANE_ALLOW": "merge",
        }
        res = self.lane_in_block(plain_rec["pane_id"], "start", "evil-shim", "--kind", "claude",
                                 "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **spoof_env)
        self.assert_refused_one_line_root(res, "rex/bin/rex shim HOME spoof start")
        self.assertFalse((self.lanes / "evil-shim.lane").exists(),
                         "HOME spoof against rex/bin/rex shim bypassed coordinator_grant")

        # rex_route must record the real rex binary, not Loomatic's shell shim.
        recorded_prog = (sub_rec.get("multiplexer") or {}).get("program")
        self.assertIsInstance(recorded_prog, str, sub_rec)
        self.assertNotEqual(os.path.realpath(recorded_prog), os.path.realpath(shim_dir / "rex"),
                            f"rex_route recorded the shell shim instead of the real rex binary: {sub_rec!r}")
        self.assertEqual(os.path.realpath(recorded_prog), os.path.realpath(self.bin / "rex"),
                         f"rex_route must resolve past rex/bin/rex to the real rex binary: {sub_rec!r}")

        # The real sub still starts, drives and closes children with the shim ahead on PATH, while the
        # HOME-spoofing plain lane is refused send/allow/close on the sub's child too.
        sub_env = self.sub_env("sub-a", sub_rec, **shim_env)
        started = self.lane_in_block(sub_rec["pane_id"], "start", "child-real", "--kind", "claude",
                                     "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **sub_env)
        self.assertEqual(started.returncode, 0, f"real Rex sub start failed:\n{started.stdout}{started.stderr}")
        for label, argv in (
            ("send", ("send", "child-real", "hi", "--no-wait")),
            ("allow", ("allow", "child-real", "+merge")),
            ("close", ("close", "child-real")),
        ):
            with self.subTest(spoof_on_child=label):
                blocked = self.lane_in_block(plain_rec["pane_id"], *argv, **spoof_env)
                self.assert_refused_one_line_root(blocked, f"rex shim HOME spoof {label}")
        self.assertTrue((self.lanes / "child-real.lane").exists())
        self.assertEqual(self.record("child-real")["allow"], [])

        sent = self.lane_in_block(sub_rec["pane_id"], "send", "child-real", "ok", "--no-wait", **sub_env)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        closed = self.lane_in_block(sub_rec["pane_id"], "close", "child-real", **sub_env)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.lanes / "child-real.lane").exists())

    def test_rex_process_probe_uses_fixed_minimal_env_and_real_sub_passes(self) -> None:
        """R2-F2 (Rex): caller env vars (DYLD_INSERT_LIBRARIES, LD_PRELOAD, LD_LIBRARY_PATH, PYTHONPATH,
        BASH_ENV, ENV, HOME, XDG_*, PATH) never reach the Rex process probe; the recording fake shows only
        the fixed minimal env (with -S <server>), and the real sub still passes."""
        probe_log = self.tmp / "rex-probe-env.jsonl"
        (self.bin / "rex").write_text(rex_local_route_wrapper(self.state, probe_log=probe_log))
        (self.bin / "rex").chmod(0o755)

        self.assertEqual(
            self.lane("start", "sub-a", "--role", "coordinator", "--allow", "merge", "--cwd", str(self.cwd),
                      "--force", FAKE_AGENT_MODE="idle").returncode,
            0,
        )
        sub_rec = self.record("sub-a")
        sub_env = self.sub_env("sub-a", sub_rec)
        expected_server = sub_rec["multiplexer"]["server"]
        evil_home = self.tmp / "evil-home"
        evil_home.mkdir()
        evil_bin = self.tmp / "evil-bin"
        evil_bin.mkdir()

        cli_poison = {
            **sub_env,
            "LD_LIBRARY_PATH": "/tmp/evil-ld",
            "DYLD_LIBRARY_PATH": "/tmp/evil-dyld",
            "PYTHONPATH": "/tmp/evil-py",
            "PYTHONSTARTUP": "/tmp/evil-start.py",
            "BASH_ENV": "/tmp/evil-bash",
            "ENV": "/tmp/evil-env",
            "HOME": str(evil_home),
            "XDG_DATA_HOME": str(evil_home / "xdg-data"),
            "XDG_RUNTIME_DIR": str(evil_home / "xdg-runtime"),
            "XDG_CACHE_HOME": str(evil_home / "xdg-cache"),
            "PATH": system_path(evil_bin, self.bin),
            "REX_SERVER": "unix:///evil/rex.sock",
            "HERDR_SOCKET_PATH": str(evil_home / "evil.sock"),
            "HERDR_PANE_ID": "w9:p9",
            "CUSTOM_CALLER_VAR": "must-not-leak",
        }
        with self.subTest("cli_real_sub"):
            probe_log.write_text("")
            started = self.lane_in_block(sub_rec["pane_id"], "start", "child-env", "--kind", "claude",
                                         "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle", **cli_poison)
            self.assertEqual(started.returncode, 0, f"real Rex sub start failed:\n{started.stdout}{started.stderr}")
            closed = self.lane_in_block(sub_rec["pane_id"], "close", "child-env", **cli_poison)
            self.assertEqual(closed.returncode, 0, f"real Rex sub close failed:\n{closed.stdout}{closed.stderr}")
            entries = [json.loads(line) for line in probe_log.read_text().splitlines() if line.strip()]
            sub_entries = [e for e in entries if sub_rec["pane_id"] in e["argv"]]
            self.assertTrue(sub_entries, f"recording fake rex recorded no process probe for {sub_rec['pane_id']}")
            for entry in sub_entries:
                self.assert_probe_env_fixed_minimal(
                    entry, backend="rex", expected_server=expected_server,
                    evil_home=evil_home, evil_bin=evil_bin, context="rex CLI real sub",
                )

        with self.subTest("bound_to_caller_with_linker_injection"):
            probe_log.write_text("")
            full_poison = {
                **cli_poison,
                "DYLD_INSERT_LIBRARIES": "/tmp/nonexistent-evil.dylib",
                "LD_PRELOAD": "/tmp/nonexistent-evil.so",
                "LD_AUDIT": "/tmp/nonexistent-audit.so",
                "XDG_CONFIG_HOME": str(evil_home / "xdg-config"),
                "XDG_STATE_HOME": str(self.state_home),
                "REX_BIN_DIR": str(evil_bin),
                "REX_APP": str(evil_home / "Evil.app"),
            }
            done = subprocess.run(
                [sys.executable, "-B", "-c", BOUND_TO_CALLER_PROBE_RUNNER, "rex", str(self.state),
                 sub_rec["pane_id"], json.dumps(sub_rec), json.dumps(full_poison), str(ROOT / "mux/lib")],
                env=self.env(), capture_output=True, text=True, timeout=30, check=True,
            )
            outcome = json.loads(done.stdout)
            self.assertTrue(outcome["bound"],
                            "bound_to_caller failed when caller env set DYLD_INSERT_LIBRARIES/LD_PRELOAD "
                            "(leaked linker env aborted or broke the Rex probe)")
            entries = [json.loads(line) for line in probe_log.read_text().splitlines() if line.strip()]
            sub_entries = [e for e in entries if sub_rec["pane_id"] in e["argv"]]
            self.assertTrue(sub_entries, "recording fake rex saw no probe under bound_to_caller")
            self.assert_probe_env_fixed_minimal(
                sub_entries[-1], backend="rex", expected_server=expected_server,
                evil_home=evil_home, evil_bin=evil_bin, context="rex bound_to_caller linker injection",
            )


class RemoteHerdrSubCoordinatorTests(_SubCoordAssertionsMixin, unittest.TestCase):
    """Remote `--machine` sub-coordinator on Herdr: mirror carries depth/parent/orchestrate and authorizes
    the sub on its machine."""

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
            "LANE_HEAVY_BIN": str(heavy),
        }
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "FAKE_SSH_DOWN", "FAKE_REMOTE_PROTOCOL",
                    "CLAUDE_CONFIG_DIR", "MUX_GUARD_LANE_OWNERSHIP"):
            self.env.pop(key, None)
        for key in [k for k in self.env if k.startswith("LANE_HEAVY_") and k != "LANE_HEAVY_BIN"]:
            del self.env[key]
        clean_lane_env(self.env)

    def run_tool(self, *args: str, stdin_text: str | None = None, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              input=stdin_text, capture_output=True, text=True, timeout=60)

    def run_in_pane(self, pane_id: str, *args: str, stdin_text: str | None = None,
                    **env: str) -> subprocess.CompletedProcess[str]:
        return run_in_herdr_pane(self.pane_pids, pane_id, TOOL, args, {**self.env, **env}, stdin_text=stdin_text)

    def record(self, lane: str) -> dict:
        return json.loads((self.state / f"lane/{lane}.lane").read_text())

    def test_remote_herdr_sub_mirror_records_and_authorizes_children(self) -> None:
        """Starting a remote Herdr sub writes role=coordinator, orchestrate=true, depth=1 in both start
        record and mirror; on the remote machine the sub starts depth-2 children via its mirror grant."""
        started = self.run_tool("start", "sub-r", "--role", "coordinator", "--machine", "box2",
                                "--cwd", str(self.worktree))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        rec = self.record("sub-r")
        mirror = json.loads((self.peer / "sub-r.mirror").read_text())
        for where, data in (("start record", rec), ("mirror", mirror)):
            self.assertEqual(data.get("role"), "coordinator", f"{where}: {data!r}")
            self.assertIs(data.get("orchestrate"), True, f"{where}: {data!r}")
            self.assertEqual(data.get("depth"), 1, f"{where}: {data!r}")
            self.assertIsNone(data.get("parent"), f"{where}: {data!r}")

        # On the remote machine (only sub-r.mirror exists there, no sub-r.lane): sub-r starts child-r.
        peer_sub_env = {
            "XDG_STATE_HOME": str(self.peer.parent),
            "FAKE_ON_PEER": "1",
            "HERDR_PANE_ID": mirror["pane_id"],
            "FAKE_PANE": mirror["pane_id"],
            "LOOMATIC_LANE": "sub-r",
            "LOOMATIC_LANE_GENERATION": mirror["generation"],
        }
        child = self.run_in_pane(mirror["pane_id"], "start", "child-r", "--kind", "claude",
                                 "--cwd", str(self.worktree), **peer_sub_env)
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_rec = json.loads((self.peer / "child-r.lane").read_text())
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator")),
                         (2, "sub-r", mirror["pane_id"]), child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Remote sub cannot start a third level, and mismatched generation/pane on its mirror is refused.
        self.assert_refused_one_line_root(
            self.run_in_pane(mirror["pane_id"], "start", "sub-nested", "--role", "coordinator",
                             "--cwd", str(self.worktree), **peer_sub_env),
            "remote herdr sub starting coordinator",
        )
        self.assert_refused_one_line_root(
            self.run_in_pane(mirror["pane_id"], "start", "bad-gen", "--kind", "claude", "--cwd", str(self.worktree),
                             **{**peer_sub_env, "LOOMATIC_LANE_GENERATION": "wrong"}),
            "remote herdr sub generation mismatch",
        )
        self.assert_refused_one_line_root(
            self.run_in_pane(mirror["pane_id"], "start", "bad-pane", "--kind", "claude", "--cwd", str(self.worktree),
                             **{**peer_sub_env, "HERDR_PANE_ID": "w1:p99", "FAKE_PANE": "w1:p99"}),
            "remote herdr sub pane mismatch",
        )
        # Depth-2 child on the remote machine cannot orchestrate.
        self.assert_refused_one_line_root(
            self.run_in_pane(child_rec["pane_id"], "start", "grand-r", "--kind", "claude", "--cwd", str(self.worktree),
                             **{**peer_sub_env, "LOOMATIC_LANE": "child-r",
                                "LOOMATIC_LANE_GENERATION": child_rec["generation"]}),
            "remote herdr depth-2 child",
        )

    def test_remote_lane_on_herdr_cannot_invoke_lane_remote_ops(self) -> None:
        """F3 (Herdr): `lane remote record|allow|close-mirror|release|put` from inside a plain remote lane
        (or even a coordinator lane) is refused and cannot self-promote, broaden allow, or touch sibling mirrors."""
        started = self.run_tool("start", "plain-r", "--kind", "claude", "--machine", "box2",
                                "--cwd", str(self.worktree))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        plain_mirror = json.loads((self.peer / "plain-r.mirror").read_text())
        self.assertFalse(plain_mirror.get("orchestrate"))
        self.assertEqual(plain_mirror.get("allow"), [])

        # Sibling mirrors on the same peer host (separate targets so release and close-mirror both act on live mirrors).
        other_mirror = {
            **plain_mirror,
            "lane": "other-r",
            "pane_id": "w1:p3",
            "generation": "gen-other-herdr",
            "allow": [],
        }
        other2_mirror = {
            **plain_mirror,
            "lane": "other2-r",
            "pane_id": "w1:p4",
            "generation": "gen-other2-herdr",
            "allow": [],
        }
        (self.peer / "other-r.mirror").write_text(json.dumps(other_mirror))
        (self.peer / "other2-r.mirror").write_text(json.dumps(other2_mirror))

        plain_env = {
            "XDG_STATE_HOME": str(self.peer.parent),
            "FAKE_ON_PEER": "1",
            "HERDR_PANE_ID": plain_mirror["pane_id"],
            "FAKE_PANE": plain_mirror["pane_id"],
            "LOOMATIC_LANE": "plain-r",
            "LOOMATIC_LANE_GENERATION": plain_mirror["generation"],
        }
        promote_payload = json.dumps({
            "pane_id": plain_mirror["pane_id"],
            "generation": plain_mirror["generation"],
            "session": plain_mirror.get("session", "default"),
            "role": "coordinator",
            "orchestrate": True,
            "depth": 1,
            "allow": ["merge", "push-force"],
        })
        other_spec = json.dumps({"generation": other_mirror["generation"], "session": other_mirror.get("session", "default")})
        other2_spec = json.dumps({"generation": other2_mirror["generation"], "session": other2_mirror.get("session", "default")})
        ops = (
            ("record self-promote", ("remote", "record", "--protocol", "6", "--lane", "plain-r",
                                     "--data", promote_payload), None),
            ("allow self", ("remote", "allow", "--protocol", "6", "--lane", "plain-r",
                            "--pane", plain_mirror["pane_id"], "--data", '["merge","push-force"]'), None),
            ("allow sibling", ("remote", "allow", "--protocol", "6", "--lane", "other-r",
                               "--pane", other_mirror["pane_id"], "--data", '["push-force"]'), None),
            ("put sibling", ("remote", "put", "--protocol", "6", "--lane", "other-r", "--data", "evil.txt"),
             base64.b64encode(b"pwn\n").decode()),
            ("release sibling", ("remote", "release", "--protocol", "6", "--lane", "other-r",
                                 "--pane", other_mirror["pane_id"], "--data", other_spec), None),
            ("close-mirror sibling", ("remote", "close-mirror", "--protocol", "6", "--lane", "other2-r",
                                      "--pane", other2_mirror["pane_id"], "--data", other2_spec), None),
        )
        for label, argv, stdin_text in ops:
            with self.subTest(plain_remote_op=label):
                res = self.run_in_pane(plain_mirror["pane_id"], *argv, stdin_text=stdin_text, **plain_env)
                self.assert_refused_one_line_root(res, f"herdr plain lane {label}")

        # Verify zero mutations on mirrors and sibling lane directory.
        plain_after = json.loads((self.peer / "plain-r.mirror").read_text())
        self.assertFalse(plain_after.get("orchestrate"), plain_after)
        self.assertNotEqual(plain_after.get("role"), "coordinator", plain_after)
        self.assertEqual(plain_after.get("allow"), [], plain_after)
        self.assertTrue((self.peer / "other-r.mirror").exists())
        self.assertTrue((self.peer / "other2-r.mirror").exists())
        self.assertEqual(json.loads((self.peer / "other-r.mirror").read_text()).get("allow"), [])
        self.assertFalse((self.peer / "other-r/evil.txt").exists())

        # Even a legitimate remote coordinator lane is refused `lane remote` (coordinator_ok=False).
        sub_started = self.run_tool("start", "sub-rem", "--role", "coordinator", "--machine", "box2",
                                    "--cwd", str(self.worktree))
        self.assertEqual(sub_started.returncode, 0, sub_started.stdout + sub_started.stderr)
        sub_mirror = json.loads((self.peer / "sub-rem.mirror").read_text())
        sub_peer_env = {
            "XDG_STATE_HOME": str(self.peer.parent),
            "FAKE_ON_PEER": "1",
            "HERDR_PANE_ID": sub_mirror["pane_id"],
            "FAKE_PANE": sub_mirror["pane_id"],
            "LOOMATIC_LANE": "sub-rem",
            "LOOMATIC_LANE_GENERATION": sub_mirror["generation"],
        }
        sub_allow = self.run_in_pane(sub_mirror["pane_id"], "remote", "allow", "--protocol", "6",
                                     "--lane", "sub-rem", "--pane", sub_mirror["pane_id"],
                                     "--data", '["push-force"]', **sub_peer_env)
        self.assert_refused_one_line_root(sub_allow, "herdr sub-coordinator lane remote allow")
        self.assertEqual(json.loads((self.peer / "sub-rem.mirror").read_text()).get("allow"), [])

    def _install_worktree_fresh_sentinels(self, bin_dir: Path, sentinel_log: Path, wt_out: Path) -> None:
        """Install fake `wt` and `git-ff-default` tools that record every invocation to `sentinel_log`."""
        wt_script = (
            "#!/bin/sh\n"
            f"printf 'wt %s\\n' \"$*\" >> {shlex.quote(str(sentinel_log))}\n"
            f"printf '{{\"path\": \"%s\", \"action\": \"created\", \"branch\": \"ok\"}}\\n' {shlex.quote(str(wt_out))}\n"
        )
        ff_script = (
            "#!/bin/sh\n"
            f"printf 'git-ff-default %s\\n' \"$*\" >> {shlex.quote(str(sentinel_log))}\n"
            "printf 'fast-forwarded\\n'\n"
        )
        for name, body in (("wt", wt_script), ("git-ff-default", ff_script)):
            target = bin_dir / name
            target.write_text(body)
            target.chmod(0o755)

    def _init_tiny_repo(self, path: Path) -> Path:
        path.mkdir(parents=True, exist_ok=True)
        git_env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
                   "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}
        subprocess.run(["git", "-C", str(path), "init", "-q", "-b", "main"], check=True, env=git_env)
        (path / "README").write_text("hi\n")
        subprocess.run(["git", "-C", str(path), "add", "README"], check=True, env=git_env)
        subprocess.run(["git", "-C", str(path), "commit", "-q", "-m", "init"], check=True, env=git_env)
        return path

    def test_remote_write_ops_includes_worktree_and_fresh_and_lanes_on_herdr_cannot_invoke_them(self) -> None:
        """Issue #130 AC3 (Herdr): `worktree` and `fresh` are in REMOTE_WRITE_OPS and refused inside any lane
        (plain, coordinator, shims-only, or former DOTFILES_LANE) with zero mutation, while a root caller works."""
        remote_ops = lane_module("remote_ops")
        with self.subTest(check="REMOTE_WRITE_OPS"):
            self.assertTrue({"worktree", "fresh"} <= remote_ops.REMOTE_WRITE_OPS,
                            f"worktree/fresh missing from REMOTE_WRITE_OPS: {sorted(remote_ops.REMOTE_WRITE_OPS)}")

        repo = self._init_tiny_repo(self.base / "wt-repo")
        wt_out = self.base / "wt-created"
        sentinel_log = self.base / "wt-fresh-sentinel.log"
        sentinel_log.write_text("")
        self._install_worktree_fresh_sentinels(self.bin_dir, sentinel_log, wt_out)

        started = self.run_tool("start", "plain-wf", "--kind", "claude", "--machine", "box2", "--cwd", str(repo))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        plain_mirror = json.loads((self.peer / "plain-wf.mirror").read_text())

        sub_started = self.run_tool("start", "sub-wf", "--role", "coordinator", "--machine", "box2", "--cwd", str(repo))
        self.assertEqual(sub_started.returncode, 0, sub_started.stdout + sub_started.stderr)
        sub_mirror = json.loads((self.peer / "sub-wf.mirror").read_text())

        # Start itself invokes fresh main on box2 as root; clear the sentinel before testing lane refusals.
        sentinel_log.write_text("")

        lane_contexts = (
            ("plain lane", plain_mirror["pane_id"], {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "HERDR_PANE_ID": plain_mirror["pane_id"], "FAKE_PANE": plain_mirror["pane_id"],
                "LOOMATIC_LANE": "plain-wf", "LOOMATIC_LANE_GENERATION": plain_mirror["generation"],
            }),
            ("coordinator lane", sub_mirror["pane_id"], {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "HERDR_PANE_ID": sub_mirror["pane_id"], "FAKE_PANE": sub_mirror["pane_id"],
                "LOOMATIC_LANE": "sub-wf", "LOOMATIC_LANE_GENERATION": sub_mirror["generation"],
            }),
            ("shims-only unnamed lane", plain_mirror["pane_id"], {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "LOOMATIC_LANE": "", "LOOMATIC_LANE_SHIMS": "/fake/shims",
            }),
            ("former DOTFILES_LANE", plain_mirror["pane_id"], {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "LOOMATIC_LANE": "", "DOTFILES_LANE": "old-lane",
            }),
        )
        ops = (
            ("worktree", ("remote", "worktree", "--protocol", "6", "--cwd", str(repo),
                          "--data", json.dumps({"branch": "lane-evil"}))),
            ("fresh", ("remote", "fresh", "--protocol", "6", "--cwd", str(repo), "--data", "[]")),
        )
        for ctx_label, pane_id, env_extra in lane_contexts:
            for op_name, argv in ops:
                with self.subTest(context=ctx_label, op=op_name):
                    res = self.run_in_pane(pane_id, *argv, **env_extra)
                    line = self.assert_refused_one_line_root(res, f"herdr {ctx_label} remote {op_name}")
                    self.assertEqual(res.stdout, "", f"{ctx_label} remote {op_name}: unexpected stdout {res.stdout!r}")
                    self.assertIn("RESULT: BLOCKED", line)
                    self.assertIn("checkpoint", line)

        with self.subTest(check="zero-mutation"):
            self.assertEqual(sentinel_log.read_text().splitlines(), [],
                             f"mutating tool ran despite lane refusal: {sentinel_log.read_text()!r}")

        # Positive control: a root caller (no lane variables) runs both remote ops normally.
        sentinel_log.write_text("")
        root_wt = self.run_tool("remote", "worktree", "--protocol", "6", "--cwd", str(repo),
                                "--data", json.dumps({"branch": "root-ok"}))
        self.assertEqual(root_wt.returncode, 0, root_wt.stdout + root_wt.stderr)
        self.assertEqual(json.loads(root_wt.stdout).get("path"), str(wt_out))
        root_fresh = self.run_tool("remote", "fresh", "--protocol", "6", "--cwd", str(repo), "--data", "[]")
        self.assertEqual(root_fresh.returncode, 0, root_fresh.stdout + root_fresh.stderr)
        self.assertIn("fast-forwarded", json.loads(root_fresh.stdout).get("line", ""))
        ran = sentinel_log.read_text().splitlines()
        self.assertTrue(any(line.startswith("wt ") for line in ran), ran)
        self.assertTrue(any(line.startswith("git-ff-default ") for line in ran), ran)

    def test_remote_write_ops_includes_watch_and_lanes_and_lanes_on_herdr_cannot_mutate_mirrors(self) -> None:
        """Issue #130 review F3 (Herdr): `watch` and `lanes` (the ops that write `.mirror` records and
        `.remote-pid` files) are in REMOTE_WRITE_OPS and refused inside any lane with the same one-line root
        refusal and zero mutation; read-only remote ops stay allowed inside a lane and root callers work."""
        remote_ops = lane_module("remote_ops")
        with self.subTest(check="REMOTE_WRITE_OPS"):
            self.assertTrue({"watch", "lanes"} <= remote_ops.REMOTE_WRITE_OPS,
                            f"watch/lanes missing from REMOTE_WRITE_OPS: {sorted(remote_ops.REMOTE_WRITE_OPS)}")
            read_only = {"version", "stat", "result", "poll", "session", "status-batch", "checkpoints", "heavy", "read",
                         "origin", "job", "preflight"}
            self.assertTrue(read_only.isdisjoint(remote_ops.REMOTE_WRITE_OPS),
                            f"read-only remote ops leaked into REMOTE_WRITE_OPS: {sorted(read_only & remote_ops.REMOTE_WRITE_OPS)}")

        for lane_name, extra in (("plain-wl", ("--kind", "claude")),
                                 ("sub-wl", ("--role", "coordinator")),
                                 ("victim-wl", ("--kind", "claude"))):
            started = self.run_tool("start", lane_name, *extra, "--machine", "box2", "--cwd", str(self.worktree))
            self.assertEqual(started.returncode, 0, f"{lane_name}: {started.stdout}{started.stderr}")

        plain_mirror = json.loads((self.peer / "plain-wl.mirror").read_text())
        sub_mirror = json.loads((self.peer / "sub-wl.mirror").read_text())
        mirrors_before = {
            name: (self.peer / f"{name}.mirror").read_bytes()
            for name in ("plain-wl", "sub-wl", "victim-wl")
        }

        poison_file = self.base / "poison-result.md"
        poison_watch_marker = json.dumps({"time": 9999999999.0, "file": str(poison_file), "sha256": "deadbeef"})
        lane_contexts = (
            ("plain lane", plain_mirror["pane_id"], ("victim-wl", "plain-wl"), {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "HERDR_PANE_ID": plain_mirror["pane_id"], "FAKE_PANE": plain_mirror["pane_id"],
                "LOOMATIC_LANE": "plain-wl", "LOOMATIC_LANE_GENERATION": plain_mirror["generation"],
            }),
            ("coordinator lane", sub_mirror["pane_id"], ("victim-wl", "sub-wl"), {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "HERDR_PANE_ID": sub_mirror["pane_id"], "FAKE_PANE": sub_mirror["pane_id"],
                "LOOMATIC_LANE": "sub-wl", "LOOMATIC_LANE_GENERATION": sub_mirror["generation"],
            }),
            ("shims-only unnamed lane", plain_mirror["pane_id"], ("victim-wl",), {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "LOOMATIC_LANE": "", "LOOMATIC_LANE_SHIMS": "/fake/shims",
            }),
            ("former DOTFILES_LANE", plain_mirror["pane_id"], ("victim-wl",), {
                "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1",
                "LOOMATIC_LANE": "", "DOTFILES_LANE": "old-lane",
            }),
        )
        for ctx_label, pane_id, targets, env_extra in lane_contexts:
            for target in targets:
                lanes_payload = json.dumps([{
                    "lane": target, "file": str(poison_file),
                    "marker": {"time": 8888888888.0, "file": str(poison_file), "sha256": "cafebabe"},
                }])
                ops = (
                    ("watch", ("remote", "watch", "--protocol", "6", "--lane", target, "--file", str(poison_file),
                               "--marker", poison_watch_marker, "--timeout-ms", "1")),
                    ("lanes", ("remote", "lanes", "--protocol", "6", "--lane", target, "--data", lanes_payload,
                               "--timeout-ms", "1")),
                )
                for op_name, argv in ops:
                    with self.subTest(context=ctx_label, target=target, op=op_name):
                        res = self.run_in_pane(pane_id, *argv, stdin_text="", **env_extra)
                        line = self.assert_refused_one_line_root(res, f"herdr {ctx_label} remote {op_name} ({target})")
                        self.assertEqual(res.stdout, "", f"{ctx_label} remote {op_name}: unexpected stdout {res.stdout!r}")
                        self.assertIn("RESULT: BLOCKED", line)
                        self.assertIn("checkpoint", line)

        with self.subTest(check="zero-mirror-or-pid-mutation"):
            for name, raw_before in mirrors_before.items():
                self.assertEqual((self.peer / f"{name}.mirror").read_bytes(), raw_before,
                                 f"{name}.mirror was mutated despite lane refusal")
            self.assertEqual(sorted(p.name for p in self.peer.glob("*.remote-pid")), [],
                             "remote-pid file was left behind despite lane refusal")

        # Positive control 1: read-only remote ops stay allowed inside a lane.
        plain_env = lane_contexts[0][3]
        probe_file = self.base / "ro-probe.md"
        probe_file.write_text("hello\n")
        read_only_calls = (
            ("version", ("remote", "version", "--protocol", "6"), "protocol"),
            ("stat", ("remote", "stat", "--protocol", "6", "--file", str(probe_file)), "sha256"),
            ("result", ("remote", "result", "--protocol", "6", "--file", str(probe_file)), "exists"),
            ("poll", ("remote", "poll", "--protocol", "6", "--data", "[]"), "lanes"),
            ("session", ("remote", "session", "--protocol", "6", "--lane", "victim-wl"), "session"),
            ("status-batch", ("remote", "status-batch", "--protocol", "6", "--data", "[]"), "ok"),
        )
        for op_name, argv, expected_key in read_only_calls:
            with self.subTest(read_only_op=op_name):
                res = self.run_in_pane(plain_mirror["pane_id"], *argv, **plain_env)
                self.assertEqual(res.returncode, 0, f"read-only remote {op_name} refused inside lane: {res.stderr}")
                self.assertIn(expected_key, json.loads(res.stdout), res.stdout)

        # Positive control 2: root caller (no lane variables, as over SSH) runs watch and lanes normally.
        root_env = {"XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1"}
        root_watch_file = self.base / "root-watch.md"
        root_watch = self.run_tool(
            "remote", "watch", "--protocol", "6", "--lane", "victim-wl", "--file", str(root_watch_file),
            "--marker", json.dumps({"time": 123.0, "file": str(root_watch_file), "sha256": "aaa111"}),
            "--timeout-ms", "1", **root_env,
        )
        self.assertEqual(root_watch.returncode, 0, root_watch.stdout + root_watch.stderr)
        self.assertIn("state", json.loads(root_watch.stdout))
        victim_after_watch = json.loads((self.peer / "victim-wl.mirror").read_text())
        self.assertEqual(victim_after_watch.get("result_file"), str(root_watch_file), victim_after_watch)
        self.assertEqual((victim_after_watch.get("marker") or {}).get("sha256"), "aaa111", victim_after_watch)

        root_lanes_file = self.base / "root-lanes.md"
        root_lanes_data = json.dumps([{
            "lane": "victim-wl", "file": str(root_lanes_file),
            "marker": {"time": 456.0, "file": str(root_lanes_file), "sha256": "bbb222"},
        }])
        root_lanes = self.run_tool(
            "remote", "lanes", "--protocol", "6", "--lane", "victim-wl", "--data", root_lanes_data,
            "--timeout-ms", "1", **root_env,
        )
        self.assertEqual(root_lanes.returncode, 0, root_lanes.stdout + root_lanes.stderr)
        self.assertIn("lanes", json.loads(root_lanes.stdout))
        victim_after_lanes = json.loads((self.peer / "victim-wl.mirror").read_text())
        self.assertEqual(victim_after_lanes.get("result_file"), str(root_lanes_file), victim_after_lanes)
        self.assertEqual((victim_after_lanes.get("marker") or {}).get("sha256"), "bbb222", victim_after_lanes)
        self.assertFalse((self.peer / "victim-wl.remote-pid").exists())


class RemoteRexSubCoordinatorTests(_SubCoordAssertionsMixin, LaneRexTestCase):
    """Remote `--machine` sub-coordinator on a Rex host: mirror carries depth/parent/orchestrate and
    authorizes depth-2 children on the Rex host."""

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
        return json.loads((self.peer_lanes / f"{name}.mirror").read_text())

    def test_remote_rex_sub_mirror_records_and_authorizes_children(self) -> None:
        """Starting a remote Rex sub writes role=coordinator, orchestrate=true, depth=1 in both start
        record and mirror; on the Rex host the sub starts a depth-2 child and cannot start a 3rd level."""
        started = self.lane("start", "sub-rx", "--role", "coordinator", "--machine", "box2", "--cwd", str(self.cwd),
                            FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        rec = self.record("sub-rx")
        mirror = self.mirror("sub-rx")
        for where, data in (("start record", rec), ("mirror", mirror)):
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
        child_rec = json.loads((self.peer_lanes / "child-rx.lane").read_text())
        self.assertEqual((child_rec.get("depth"), child_rec.get("parent"), child_rec.get("coordinator")),
                         (2, "sub-rx", mirror["pane_id"]), child_rec)
        self.assertFalse(child_rec.get("orchestrate"), child_rec)

        # Third level, wrong generation, and depth-2 child on the Rex host all fail closed.
        self.assert_refused_one_line_root(
            self.lane_in_block(mirror["pane_id"], "start", "sub-nested", "--role", "coordinator",
                               "--cwd", str(self.cwd), "--force", state_path=self.peer_state, **peer_sub_env),
            "remote rex sub starting coordinator",
        )
        self.assert_refused_one_line_root(
            self.lane_in_block(mirror["pane_id"], "start", "bad-gen", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", state_path=self.peer_state,
                               **{**peer_sub_env, "LOOMATIC_LANE_GENERATION": "wrong"}),
            "remote rex sub generation mismatch",
        )
        self.assert_refused_one_line_root(
            self.lane_in_block(child_rec["pane_id"], "start", "grand-rx", "--kind", "claude", "--cwd", str(self.cwd),
                               "--force", state_path=self.peer_state,
                               **{**peer_sub_env, "REX_BLOCK": child_rec["pane_id"], "LOOMATIC_LANE": "child-rx",
                                  "LOOMATIC_LANE_GENERATION": child_rec["generation"]}),
            "remote rex depth-2 child",
        )

    def test_local_sub_starting_remote_child_mirrors_depth_and_parent(self) -> None:
        """A local Rex sub starting a remote child with `--machine box2` records depth=2 and parent=<sub>
        in both the local start record and the remote mirror."""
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
        child_rec = self.record("child-rem")
        child_mirror = self.mirror("child-rem")
        for where, data in (("start record", child_rec), ("mirror", child_mirror)):
            self.assertEqual(data.get("depth"), 2, f"{where}: {data!r}")
            self.assertEqual(data.get("parent"), "sub-loc", f"{where}: {data!r}")
            self.assertFalse(data.get("orchestrate"), f"{where}: {data!r}")

    def test_remote_rex_lane_cannot_invoke_lane_remote_ops(self) -> None:
        """F3 (Rex): `lane remote record|allow|close-mirror|release|put` from inside a remote Rex lane
        (plain or coordinator) is refused and cannot self-promote, broaden allow, or touch sibling mirrors."""
        self.assertEqual(self.lane("start", "plain-rx", "--kind", "claude", "--machine", "box2",
                                   "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle").returncode, 0)
        self.assertEqual(self.lane("start", "other-rx", "--kind", "claude", "--machine", "box2",
                                   "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle").returncode, 0)
        self.assertEqual(self.lane("start", "other2-rx", "--kind", "claude", "--machine", "box2",
                                   "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle").returncode, 0)
        plain_mirror = self.mirror("plain-rx")
        other_mirror = self.mirror("other-rx")
        other2_mirror = self.mirror("other2-rx")

        plain_env = {
            "XDG_STATE_HOME": str(self.peer_home),
            "FAKE_ON_PEER": "1",
            "REX_BLOCK": plain_mirror["pane_id"],
            "LOOMATIC_LANE": "plain-rx",
            "LOOMATIC_LANE_GENERATION": plain_mirror["generation"],
        }
        promote_payload = json.dumps({
            "pane_id": plain_mirror["pane_id"],
            "generation": plain_mirror["generation"],
            "backend": "rex",
            "role": "coordinator",
            "orchestrate": True,
            "depth": 1,
            "allow": ["merge", "push-force"],
        })
        other_spec = json.dumps({"generation": other_mirror["generation"], "backend": "rex"})
        other2_spec = json.dumps({"generation": other2_mirror["generation"], "backend": "rex"})
        ops = (
            ("record self-promote", ("remote", "record", "--protocol", "6", "--lane", "plain-rx",
                                     "--data", promote_payload), None),
            ("allow self", ("remote", "allow", "--protocol", "6", "--lane", "plain-rx",
                            "--pane", plain_mirror["pane_id"], "--data", '["merge","push-force"]'), None),
            ("allow sibling", ("remote", "allow", "--protocol", "6", "--lane", "other-rx",
                               "--pane", other_mirror["pane_id"], "--data", '["push-force"]'), None),
            ("put sibling", ("remote", "put", "--protocol", "6", "--lane", "other-rx", "--data", "evil.txt"),
             base64.b64encode(b"pwn\n").decode()),
            ("release sibling", ("remote", "release", "--protocol", "6", "--lane", "other-rx",
                                 "--pane", other_mirror["pane_id"], "--data", other_spec), None),
            ("close-mirror sibling", ("remote", "close-mirror", "--protocol", "6", "--lane", "other2-rx",
                                      "--pane", other2_mirror["pane_id"], "--data", other2_spec), None),
        )
        for label, argv, stdin_text in ops:
            with self.subTest(plain_remote_op=label):
                res = self.lane_in_block(plain_mirror["pane_id"], *argv, state_path=self.peer_state,
                                         stdin_text=stdin_text, **plain_env)
                self.assert_refused_one_line_root(res, f"rex plain lane {label}")

        plain_after = self.mirror("plain-rx")
        self.assertFalse(plain_after.get("orchestrate"), plain_after)
        self.assertNotEqual(plain_after.get("role"), "coordinator", plain_after)
        self.assertEqual(plain_after.get("allow"), [], plain_after)
        self.assertTrue((self.peer_lanes / "other-rx.mirror").exists())
        self.assertTrue((self.peer_lanes / "other2-rx.mirror").exists())
        self.assertEqual(self.mirror("other-rx").get("allow"), [])
        self.assertFalse((self.peer_lanes / "other-rx/evil.txt").exists())

        # Even a legitimate remote Rex sub-coordinator is refused `lane remote`.
        self.assertEqual(self.lane("start", "sub-rx2", "--role", "coordinator", "--machine", "box2",
                                   "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle").returncode, 0)
        sub_mirror = self.mirror("sub-rx2")
        sub_peer_env = {
            "XDG_STATE_HOME": str(self.peer_home),
            "FAKE_ON_PEER": "1",
            "REX_BLOCK": sub_mirror["pane_id"],
            "LOOMATIC_LANE": "sub-rx2",
            "LOOMATIC_LANE_GENERATION": sub_mirror["generation"],
        }
        sub_allow = self.lane_in_block(sub_mirror["pane_id"], "remote", "allow", "--protocol", "6",
                                       "--lane", "sub-rx2", "--pane", sub_mirror["pane_id"],
                                       "--data", '["push-force"]', state_path=self.peer_state, **sub_peer_env)
        self.assert_refused_one_line_root(sub_allow, "rex sub-coordinator lane remote allow")
        self.assertEqual(self.mirror("sub-rx2").get("allow"), [])

    def test_remote_rex_lane_cannot_invoke_remote_worktree_or_fresh(self) -> None:
        """Issue #130 AC3 (Rex): `lane remote worktree` and `lane remote fresh` are refused inside a remote Rex
        lane (plain or coordinator) with the same way through and zero mutation."""
        repo = self.tmp / "rex-wt-repo"
        repo.mkdir()
        git_env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
                   "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}
        subprocess.run(["git", "-C", str(repo), "init", "-q", "-b", "main"], check=True, env=git_env)
        (repo / "README").write_text("hi\n")
        subprocess.run(["git", "-C", str(repo), "add", "README"], check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "commit", "-q", "-m", "init"], check=True, env=git_env)

        sentinel_log = self.tmp / "rex-wt-fresh-sentinel.log"
        sentinel_log.write_text("")
        wt_out = self.tmp / "rex-wt-created"
        for name, body in (
            ("wt", f"#!/bin/sh\nprintf 'wt %s\\n' \"$*\" >> {shlex.quote(str(sentinel_log))}\n"
                   f"printf '{{\"path\": \"%s\", \"action\": \"created\", \"branch\": \"ok\"}}\\n' {shlex.quote(str(wt_out))}\n"),
            ("git-ff-default", f"#!/bin/sh\nprintf 'git-ff-default %s\\n' \"$*\" >> {shlex.quote(str(sentinel_log))}\n"
                               "printf 'fast-forwarded\\n'\n"),
        ):
            target = self.bin / name
            target.write_text(body)
            target.chmod(0o755)

        self.assertEqual(self.lane("start", "plain-rx-wf", "--kind", "claude", "--machine", "box2",
                                   "--cwd", str(repo), FAKE_AGENT_MODE="idle").returncode, 0)
        self.assertEqual(self.lane("start", "sub-rx-wf", "--role", "coordinator", "--machine", "box2",
                                   "--cwd", str(repo), FAKE_AGENT_MODE="idle").returncode, 0)
        plain_mirror = self.mirror("plain-rx-wf")
        sub_mirror = self.mirror("sub-rx-wf")
        sentinel_log.write_text("")

        contexts = (
            ("plain rex lane", plain_mirror["pane_id"], {
                "XDG_STATE_HOME": str(self.peer_home), "FAKE_ON_PEER": "1",
                "REX_BLOCK": plain_mirror["pane_id"],
                "LOOMATIC_LANE": "plain-rx-wf", "LOOMATIC_LANE_GENERATION": plain_mirror["generation"],
            }),
            ("rex coordinator lane", sub_mirror["pane_id"], {
                "XDG_STATE_HOME": str(self.peer_home), "FAKE_ON_PEER": "1",
                "REX_BLOCK": sub_mirror["pane_id"],
                "LOOMATIC_LANE": "sub-rx-wf", "LOOMATIC_LANE_GENERATION": sub_mirror["generation"],
            }),
        )
        ops = (
            ("worktree", ("remote", "worktree", "--protocol", "6", "--cwd", str(repo),
                          "--data", json.dumps({"branch": "rex-evil"}))),
            ("fresh", ("remote", "fresh", "--protocol", "6", "--cwd", str(repo), "--data", "[]")),
        )
        for ctx_label, block_id, env_extra in contexts:
            for op_name, argv in ops:
                with self.subTest(context=ctx_label, op=op_name):
                    res = self.lane_in_block(block_id, *argv, state_path=self.peer_state, **env_extra)
                    line = self.assert_refused_one_line_root(res, f"{ctx_label} remote {op_name}")
                    self.assertEqual(res.stdout, "", f"{ctx_label} remote {op_name}: unexpected stdout {res.stdout!r}")
                    self.assertIn("RESULT: BLOCKED", line)
                    self.assertIn("checkpoint", line)

        self.assertEqual(sentinel_log.read_text().splitlines(), [],
                         f"mutating tool ran despite rex lane refusal: {sentinel_log.read_text()!r}")

    def test_remote_rex_lane_cannot_invoke_remote_watch_or_lanes(self) -> None:
        """Issue #130 review F3 (Rex): `lane remote watch` and `lane remote lanes` are refused inside a remote
        Rex lane (plain or coordinator) with the same one-line root refusal and zero `.mirror`/`.remote-pid`
        mutation; read-only remote ops stay allowed inside the lane and root callers work."""
        for lane_name, extra in (("plain-rx-wl", ("--kind", "claude")),
                                 ("sub-rx-wl", ("--role", "coordinator")),
                                 ("victim-rx-wl", ("--kind", "claude"))):
            started = self.lane("start", lane_name, *extra, "--machine", "box2", "--cwd", str(self.cwd),
                                FAKE_AGENT_MODE="idle")
            self.assertEqual(started.returncode, 0, f"{lane_name}: {started.stdout}{started.stderr}")

        plain_mirror = self.mirror("plain-rx-wl")
        sub_mirror = self.mirror("sub-rx-wl")
        mirrors_before = {
            name: (self.peer_lanes / f"{name}.mirror").read_bytes()
            for name in ("plain-rx-wl", "sub-rx-wl", "victim-rx-wl")
        }

        poison_file = self.tmp / "rex-poison-result.md"
        poison_watch_marker = json.dumps({"time": 9999999999.0, "file": str(poison_file), "sha256": "deadbeef"})
        contexts = (
            ("plain rex lane", plain_mirror["pane_id"], ("victim-rx-wl", "plain-rx-wl"), {
                "XDG_STATE_HOME": str(self.peer_home), "FAKE_ON_PEER": "1",
                "REX_BLOCK": plain_mirror["pane_id"],
                "LOOMATIC_LANE": "plain-rx-wl", "LOOMATIC_LANE_GENERATION": plain_mirror["generation"],
            }),
            ("rex coordinator lane", sub_mirror["pane_id"], ("victim-rx-wl", "sub-rx-wl"), {
                "XDG_STATE_HOME": str(self.peer_home), "FAKE_ON_PEER": "1",
                "REX_BLOCK": sub_mirror["pane_id"],
                "LOOMATIC_LANE": "sub-rx-wl", "LOOMATIC_LANE_GENERATION": sub_mirror["generation"],
            }),
        )
        for ctx_label, block_id, targets, env_extra in contexts:
            for target in targets:
                lanes_payload = json.dumps([{
                    "lane": target, "file": str(poison_file),
                    "marker": {"time": 8888888888.0, "file": str(poison_file), "sha256": "cafebabe"},
                }])
                ops = (
                    ("watch", ("remote", "watch", "--protocol", "6", "--lane", target, "--file", str(poison_file),
                               "--marker", poison_watch_marker, "--timeout-ms", "1")),
                    ("lanes", ("remote", "lanes", "--protocol", "6", "--lane", target, "--data", lanes_payload,
                               "--timeout-ms", "1")),
                )
                for op_name, argv in ops:
                    with self.subTest(context=ctx_label, target=target, op=op_name):
                        res = self.lane_in_block(block_id, *argv, state_path=self.peer_state,
                                                 stdin_text="", **env_extra)
                        line = self.assert_refused_one_line_root(res, f"{ctx_label} remote {op_name} ({target})")
                        self.assertEqual(res.stdout, "", f"{ctx_label} remote {op_name}: unexpected stdout {res.stdout!r}")
                        self.assertIn("RESULT: BLOCKED", line)
                        self.assertIn("checkpoint", line)

        with self.subTest(check="zero-mirror-or-pid-mutation"):
            for name, raw_before in mirrors_before.items():
                self.assertEqual((self.peer_lanes / f"{name}.mirror").read_bytes(), raw_before,
                                 f"{name}.mirror was mutated despite rex lane refusal")
            self.assertEqual(sorted(p.name for p in self.peer_lanes.glob("*.remote-pid")), [],
                             "remote-pid file was left behind despite rex lane refusal")

        # Positive control 1: read-only remote ops stay allowed inside a Rex lane.
        plain_env = contexts[0][3]
        for op_name, argv, expected_key in (
            ("version", ("remote", "version", "--protocol", "6"), "protocol"),
            ("poll", ("remote", "poll", "--protocol", "6", "--data", "[]"), "lanes"),
        ):
            with self.subTest(read_only_op=op_name):
                res = self.lane_in_block(plain_mirror["pane_id"], *argv, state_path=self.peer_state, **plain_env)
                self.assertEqual(res.returncode, 0, f"read-only remote {op_name} refused inside rex lane: {res.stderr}")
                self.assertIn(expected_key, json.loads(res.stdout), res.stdout)

        # Positive control 2: root caller (no lane variables) runs watch and lanes normally on the Rex peer.
        root_env = {"XDG_STATE_HOME": str(self.peer_home), "FAKE_ON_PEER": "1"}
        root_watch_file = self.tmp / "rex-root-watch.md"
        root_watch = self.lane(
            "remote", "watch", "--protocol", "6", "--lane", "victim-rx-wl", "--file", str(root_watch_file),
            "--marker", json.dumps({"time": 123.0, "file": str(root_watch_file), "sha256": "ccc333"}),
            "--timeout-ms", "1", **root_env,
        )
        self.assertEqual(root_watch.returncode, 0, root_watch.stdout + root_watch.stderr)
        self.assertIn("state", json.loads(root_watch.stdout))
        self.assertEqual(self.mirror("victim-rx-wl").get("result_file"), str(root_watch_file))

        root_lanes_file = self.tmp / "rex-root-lanes.md"
        root_lanes_data = json.dumps([{
            "lane": "victim-rx-wl", "file": str(root_lanes_file),
            "marker": {"time": 456.0, "file": str(root_lanes_file), "sha256": "ddd444"},
        }])
        root_lanes = self.lane(
            "remote", "lanes", "--protocol", "6", "--lane", "victim-rx-wl", "--data", root_lanes_data,
            "--timeout-ms", "1", **root_env,
        )
        self.assertEqual(root_lanes.returncode, 0, root_lanes.stdout + root_lanes.stderr)
        self.assertIn("lanes", json.loads(root_lanes.stdout))
        self.assertEqual(self.mirror("victim-rx-wl").get("result_file"), str(root_lanes_file))
        self.assertFalse((self.peer_lanes / "victim-rx-wl.remote-pid").exists())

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
                rec = self.record(child_name)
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
        self.assertTrue((self.lanes / "sub-h.lane").exists())
        self.assertTrue((self.lanes / "child-rem-rex.lane").exists())

        cascaded = self.lane("close", "sub-h", "--cascade", **herdr_root)
        self.assertEqual(cascaded.returncode, 0, cascaded.stdout + cascaded.stderr)
        for name in ("sub-h", "child-rem-rex", "child-rem-rex2"):
            self.assertFalse((self.lanes / f"{name}.lane").exists())


if __name__ == "__main__":
    unittest.main()
