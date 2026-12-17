#!/usr/bin/env python3
"""Issues #105 and #234: lane start's one cap, atomic: this machine's lanes (live ones and starts in flight, each once)
against lane-heavy's lane budget, and lane-heavy status's count of them.

The cap is the only admission rule (#234, stage 13a): no load or CPU refusal, no coordinator count, no lane_admission
guard; --force lifts only the cap (a taken name and a taken worktree stay refused, test_lane_coordination.py). A lane
another machine forwarded here (#220) counts as one of its lanes; a --machine start is admitted there
(test_lane_forwarding.py). Hermetic tests against fake Herdr, fake Rex and temporary LANE_HEAVY_DIR / XDG_STATE_HOME /
XDG_CONFIG_HOME / HOME. Never touches real lanes, panes, slots or user config.
"""
from __future__ import annotations

import concurrent.futures
import fcntl
import importlib
import os
import json
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_HERDR_JSON, FAKE_REX, guarded, write_fakes  # noqa: E402
from fake_provider import FakeProvider  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from gate_python import system_path  # noqa: E402
from test_lane_core import FAKE_HEAVY, LifecycleTestCase, ROOT, TOOL, lane_module, no_auto_prune  # noqa: E402
from test_lane_rex import CALLER, HERDR_COORDINATOR, SESSION, LaneRexTestCase  # noqa: E402

HEAVY_TOOL = ROOT / "tools/mux/bin/lane-heavy"
# A machine a load or CPU rule would call busy: the cap alone admits on it (#234).
LOADED = {"FAKE_LOAD": "9.5", "FAKE_CPU": "97"}


# Wrapper around a real `herdr` fake script: serializes state.json reads/writes with an exclusive flock so
# concurrent `lane start` processes do not corrupt the fake's JSON file, and adds an optional delay on
# `tab create` (FAKE_TAB_DELAY_S) or deterministic gate files on `tab create` / `agent get` so tests can
# hold a start in flight or inside its refusal hint while another start races admission.
LOCKED_HERDR_WRAPPER = r"""#!/usr/bin/env python3
import fcntl, os, subprocess, sys, time
from pathlib import Path


def wait_gate(done_var: str, release_var: str, timeout_s: float = 15.0) -> None:
    done, release = os.environ.get(done_var), os.environ.get(release_var)
    if not (done and release):
        return
    Path(done).write_text(str(os.getpid()))
    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline and not Path(release).exists():
        time.sleep(0.01)


args = sys.argv[1:]
if args[:2] == ["tab", "create"]:
    if (delay := float(os.environ.get("FAKE_TAB_DELAY_S") or 0)) > 0:
        time.sleep(delay)
    wait_gate("FAKE_TAB_GATE_DONE", "FAKE_TAB_GATE_RELEASE")
elif args[:2] == ["agent", "get"]:
    target = os.environ.get("FAKE_AGENT_GET_GATE_NAME")
    if not target or (len(args) > 2 and args[2] == target):
        wait_gate("FAKE_AGENT_GET_GATE_DONE", "FAKE_AGENT_GET_GATE_RELEASE")
lock_path = Path(os.environ["FAKE_STATE"]).with_suffix(".lock")
real = Path(__file__).with_name("herdr-real")
with lock_path.open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    done = subprocess.run([str(real), *args])
sys.exit(done.returncode)
"""

# Fake `rex` whose server is down (exit 4): logs every call so tests can pin the probe count.
FAKE_REX_DOWN = r"""#!/usr/bin/env python3
import json, os, sys
with open(os.environ["FAKE_REX_CALLS"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\n")
print("Error: could not reach Rex server", file=sys.stderr)
sys.exit(4)
"""

# A `herdr` whose server fails one `pane list` (FAKE_FAIL_ONCE names a flag file the heavy report below arms right
# before the admission count), then answers through the real fake (herdr-real).
FLAKY_HERDR_WRAPPER = r"""#!/usr/bin/env python3
import os, sys
from pathlib import Path
flag = Path(os.environ.get("FAKE_FAIL_ONCE") or "/nonexistent")
if sys.argv[1:3] == ["pane", "list"] and flag.exists():
    flag.unlink()
    print('{"error": {"code": "server_unreachable"}}')
    sys.exit(1)
os.execv(str(Path(__file__).with_name("herdr-real")), [str(Path(__file__).with_name("herdr-real")), *sys.argv[1:]])
"""
# The heavy report of a start, asked right before its admission count: arms FAKE_FAIL_ONCE on its first run only.
ARMING_HEAVY = FAKE_HEAVY + """
from pathlib import Path
flag = Path(os.environ["FAKE_FAIL_ONCE"])
armed = flag.with_suffix(".armed")
if not armed.exists():
    armed.touch()
    flag.touch()
"""

# Fake `rex` that hangs (unresponsive server): logs every call and sleeps until killed by CALL_S.
FAKE_REX_HANG = guarded(r"""#!/usr/bin/env python3
import json, os, sys, time
# @fake-mux-guard@
fixture_guard()
with open(os.environ["FAKE_REX_CALLS"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\n")
    log.flush()
time.sleep(float(os.environ.get("FAKE_REX_HANG_S") or 10.0))
""")

# Fake `rex` with sessions (FAKE_REX_SESSIONS of them) whose `rex ls` answers at once and whose every `block ls` is
# slow (FAKE_REX_BLOCK_S), each answering within its own LANE_CALL_S: logs every call. (A `block ls` past its own bound
# ends the listing there, rex_unresponsive; slow ones that answer are what only one bound for the count limits.)
FAKE_REX_SLOW_SESSIONS = guarded(r"""#!/usr/bin/env python3
import json, os, sys, time
# @fake-mux-guard@
fixture_guard()
with open(os.environ["FAKE_REX_CALLS"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\n")
    log.flush()
if "block" in sys.argv[1:]:
    time.sleep(float(os.environ.get("FAKE_REX_BLOCK_S") or 1.5))
    print(json.dumps({"blocks": []}))
    sys.exit(0)
sessions = int(os.environ.get("FAKE_REX_SESSIONS") or 4)
print(json.dumps({"sessions": [{"session_id": f"session:{idx}"} for idx in range(sessions)]}))
""")

# Wrapper around fake `rex`: adds an optional delay on `window new` (FAKE_WINDOW_DELAY_S) so concurrent
# starts remain in-flight while siblings race admission. (FAKE_REX itself already flocks its state file.)
DELAYED_REX_WRAPPER = r"""#!/usr/bin/env python3
import os, sys, time
from pathlib import Path

args = sys.argv[1:]
if args[:2] == ["window", "new"] and (delay := float(os.environ.get("FAKE_WINDOW_DELAY_S") or 0)) > 0:
    time.sleep(delay)
real = Path(__file__).with_name("rex-real")
os.execv(str(real), [str(real), *args])
"""

# Bounded N-way barrier around `claude auth status` (runs in `preflight`, before `start_on_route` / any
# state lock) so N concurrent `lane start` processes enter admission simultaneously without risking deadlock.
BARRIER_CLAUDE_WRAPPER = r"""#!/usr/bin/env python3
import os, sys, time
from pathlib import Path

args = sys.argv[1:]
barrier = os.environ.get("FAKE_BARRIER_DIR")
count = int(os.environ.get("FAKE_BARRIER_N") or 0)
if barrier and count > 1 and args[:2] == ["auth", "status"]:
    directory = Path(barrier)
    directory.mkdir(parents=True, exist_ok=True)
    (directory / f"{os.getpid()}.arrived").write_text("")
    deadline = time.monotonic() + float(os.environ.get("FAKE_BARRIER_TIMEOUT_S") or 5.0)
    while time.monotonic() < deadline:
        if len(list(directory.glob("*.arrived"))) >= count:
            break
        time.sleep(0.01)
real = Path(__file__).with_name("claude-real")
os.execv(str(real), [str(real), *args])
"""

def assert_lane_count_text(case: unittest.TestCase, text: str, *, lanes: int) -> None:
    """Assert `text` (a start's cap line, lane-heavy status) shows the lane count, and no coordinator count."""
    case.assertRegex(text, rf"(?:lanes on this machine: {lanes} |live: {lanes} lane\(s\))", text)
    case.assertNotIn("coordinator", text.lower(), text)
    case.assertNotIn("mirror", text.lower(), text)


def assert_lane_count_json(case: unittest.TestCase, report: dict, *, lanes: int) -> None:
    """Assert `lane-heavy status --json`'s `live` object is the lane count alone."""
    case.assertEqual(report.get("live"), {"lanes": lanes}, report.get("live"))


def wait_for_file(path: Path, timeout_s: float = 10.0) -> bool:
    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline:
        if path.exists():
            return True
        time.sleep(0.01)
    return path.exists()


def run_lane_with_lock_wait(env: dict[str, str], lock_wait_s: float, *args: str,
                            timeout: float = 30.0) -> subprocess.CompletedProcess[str]:
    """Run the real `lane` launcher with a shortened `mux_lane.admission.LOCK_WAIT_S` for lock-starvation tests."""
    code = (
        "import sys; from pathlib import Path; "
        f"sys.path.insert(0, {str(ROOT / 'tools/mux/lib')!r}); "
        "import mux_lane.admission as _adm; "
        f"_adm.LOCK_WAIT_S = {lock_wait_s!r}; "
        "from mux_dispatch.core import main; "
        f"sys.exit(main('lane', sys.argv[1:], Path({str(ROOT / 'tools/mux/bin')!r})))"
    )
    return subprocess.run([sys.executable, "-c", code, *args], env=env, capture_output=True, text=True, timeout=timeout)


def install_concurrency_wrappers(bin_dir: Path, backend: str) -> None:
    """Install barrier wrapper on `claude` and flock/delay wrapper on `herdr` or `rex`."""
    claude = bin_dir / "claude"
    claude_real = bin_dir / "claude-real"
    if not claude_real.exists():
        claude.rename(claude_real)
        claude.write_text(BARRIER_CLAUDE_WRAPPER)
        claude.chmod(0o755)
    if backend == "herdr":
        herdr = bin_dir / "herdr"
        herdr_real = bin_dir / "herdr-real"
        if not herdr_real.exists():
            herdr.rename(herdr_real)
            herdr.write_text(LOCKED_HERDR_WRAPPER)
            herdr.chmod(0o755)
    else:
        rex = bin_dir / "rex"
        rex_real = bin_dir / "rex-real"
        if not rex_real.exists():
            rex.rename(rex_real)
            rex.write_text(DELAYED_REX_WRAPPER)
            rex.chmod(0o755)


class HerdrAdmissionTests(LifecycleTestCase):
    """The cap on Herdr: atomic, lanes only (forwarded and cross-backend ones included), its probes bounded."""

    def setUp(self) -> None:
        super().setUp()
        self.config_home = self.base / "config"
        self.config_home.mkdir()
        self.env["PATH"] = system_path(self.bin_dir)
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        # The caller's lane markers (a delegated lane's pane exports them) are not this test's.
        for key in ("LANE_REX", "MUX_SERVICE_REX", "LANE_CALL_S", "MUX_CALL_S", "REX_BLOCK",
                    "LOOMATIC_LANE_GENERATION", "LOOMATIC_LANE_SHIMS"):
            self.env.pop(key, None)
        self.env.update(hygiene.env())
        self.lanes = self.base / "xdg/lane"

    def history(self, lane: str) -> list[dict]:
        done = self.run_tool("history", lane, "--json")
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)

    def add_pane(self, pane: dict) -> None:
        state = json.loads(self.state.read_text())
        state["panes"].append(pane)
        self.state.write_text(json.dumps(state))

    def write_forwarded(self, name: str, pane_id: str, coordinator: str = "w1:p88", **extra: object) -> None:
        """The start record of a lane another machine forwarded here (#220): its coordinator is that machine's pane
        (an ID this server may know too)."""
        self.lanes.mkdir(parents=True, exist_ok=True)
        record = {"pane_id": pane_id, "tab_id": "w9:t50", "workspace_id": "w9", "kind": "claude",
                  "cwd": str(self.cwd), "coordinator": coordinator, "coordinator_machine": "other-box",
                  "allow": [], "started": time.time(), "generation": f"gen-{name}", **extra}
        (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(record))

    def admission_entries(self) -> list[Path]:
        return sorted((self.lanes / ".admission").glob("*.json"))

    def test_the_count_is_live_lanes_only_never_their_coordinators(self) -> None:
        # #234: lanes only. A live lane counts whatever its coordinator (live, gone, or another one), a lane whose pane
        # is gone counts nothing, and no coordinator pane counts (the caller w1:p1 and w1:p99 are live).
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="1")
        self.assertEqual(first.returncode, 0, first.stderr)
        assert_lane_count_text(self, first.stdout, lanes=0)
        self.add_pane({"pane_id": "w1:p99", "tab_id": "w1:t99", "workspace_id": "w1", "label": "coordinator-2",
                       "agent_session": {"value": "coord-2-session"}})
        coord2 = self.run_tool("start", "lane-c2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                               FAKE_BUDGET="2", CLAUDE_CODE_SESSION_ID="coord-2-session")
        self.assertEqual(coord2.returncode, 0, coord2.stdout + coord2.stderr)
        assert_lane_count_text(self, coord2.stdout, lanes=1)
        # Orphaned live lane (live pane w1:p60, dead coordinator w1:p404): one more lane.
        self.add_pane({"pane_id": "w1:p60", "tab_id": "w1:t60", "workspace_id": "w1", "label": "orphan-1",
                       "agent": "orphan-1", "status": "idle"})
        (self.lanes / "orphan-1/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "orphan-1/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w1:p60", "tab_id": "w1:t60", "workspace_id": "w1", "kind": "claude", "cwd": str(self.cwd),
            "coordinator": "w1:p404", "coordinator_workspace": "w1", "allow": [], "started": time.time(),
            "generation": "gen-orphan",
        }))
        # Stale lane (dead pane w1:p505, live coordinator w1:p88): nothing.
        self.add_pane({"pane_id": "w1:p88", "tab_id": "w1:t88", "workspace_id": "w1", "label": "idle-coord",
                       "agent_session": {"value": "idle-coord-session"}})
        (self.lanes / "stale-1/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "stale-1/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w1:p505", "tab_id": "w1:t505", "workspace_id": "w1", "kind": "claude", "cwd": str(self.cwd),
            "coordinator": "w1:p88", "coordinator_workspace": "w1", "allow": [], "started": time.time(),
            "generation": "gen-stale",
        }))
        at_three = self.run_tool("start", "lane-at3", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                 FAKE_BUDGET="3")
        self.assertEqual(at_three.returncode, 1, at_three.stdout + at_three.stderr)
        self.assertIn("this machine is at its lane cap: 3 lane(s) reach the cap of 3", at_three.stderr)
        self.assertIn("--force", at_three.stderr)
        self.assertFalse((self.lanes / "lane-at3/.meta/lane.json").exists())
        at_four = self.run_tool("start", "lane-at4", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                FAKE_BUDGET="4")
        self.assertEqual(at_four.returncode, 0, at_four.stdout + at_four.stderr)
        assert_lane_count_text(self, at_four.stdout, lanes=3)

    def test_forwarded_lanes_live_vs_stale_count_as_lanes_never_their_coordinator(self) -> None:
        # 1 live local lane + 1 live forwarded lane (pane w1:p50) + 1 stale one (dead pane w1:p51) = 2 lanes: the
        # forwarded lanes' coordinator w1:p88 is another machine's pane (this server has a w1:p88: it does not count).
        self.assertEqual(self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd),
                                       FAKE_BUDGET="5").returncode, 0)
        self.add_pane({"pane_id": "w1:p50", "tab_id": "w1:t50", "workspace_id": "w1", "label": "fwd-live",
                       "agent": "fwd-live", "status": "idle"})
        self.add_pane({"pane_id": "w1:p88", "tab_id": "w1:t88", "workspace_id": "w1", "label": "same-id-here"})
        self.write_forwarded("fwd-live", "w1:p50")
        self.write_forwarded("fwd-stale", "w1:p51")

        refused = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                FAKE_BUDGET="2")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("2 lane(s) reach the cap of 2", refused.stderr)
        self.assertFalse((self.lanes / "lane-2/.meta/lane.json").exists())
        admitted = self.run_tool("start", "lane-ok", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                 FAKE_BUDGET="3")
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_lane_count_text(self, admitted.stdout, lanes=2)

    def test_herdr_counts_cross_backend_rex_lanes(self) -> None:
        # A live Rex lane and a live Rex lane forwarded here count when starting on Herdr; their coordinators do not.
        write_fakes(self.bin_dir, {"rex": FAKE_REX})
        rex_state = self.base / "rex-state.json"
        rex_log = self.base / "rex-calls.jsonl"
        rex_log.touch()
        rex_state.write_text(json.dumps({
            "session": SESSION, "serial": 0, "windows": [], "pids": [], "dir": str(self.base),
            "log": str(rex_log),
            "blocks": {
                CALLER: {"window_id": "window:00", "session": SESSION, "label": "rex-coord"},
                "block:01-lane": {"window_id": "window:01", "session": SESSION, "label": "rex-l1"},
                "block:02-mir": {"window_id": "window:02", "session": SESSION, "label": "rex-m1"},
            },
        }))
        self.lanes.mkdir(parents=True, exist_ok=True)
        now = time.time()
        (self.lanes / "rex-l1/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "rex-l1/.meta/lane.json").write_text(json.dumps({
            "pane_id": "block:01-lane", "tab_id": "window:01", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.cwd), "coordinator": CALLER, "backend": "rex",
            "allow": [], "started": now, "generation": "gen-rexl1",
        }))
        (self.lanes / "rex-m1/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "rex-m1/.meta/lane.json").write_text(json.dumps({
            "pane_id": "block:02-mir", "tab_id": "window:02", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "block:99-remote", "coordinator_machine": "other-box",
            "backend": "rex", "allow": [], "started": now, "generation": "gen-rexm1",
        }))
        rex_env = {"FAKE_REX_STATE": str(rex_state), "LANE_REX": str(self.bin_dir / "rex")}
        refused = self.run_tool("start", "herdr-new", "--kind", "claude", "--cwd", str(self.cwd),
                                FAKE_BUDGET="2", **rex_env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("2 lane(s) reach the cap of 2", refused.stderr)
        admitted = self.run_tool("start", "herdr-new", "--kind", "claude", "--cwd", str(self.cwd),
                                 FAKE_BUDGET="3", **rex_env)
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_lane_count_text(self, admitted.stdout, lanes=2)

    def test_two_concurrent_starts_for_one_free_slot_admit_exactly_one_however_loaded_the_machine(self) -> None:
        # #234: the cap is the only rule. One live lane, budget 2 (one free slot), a machine a load or CPU rule would
        # call busy and a live coordinator: two starts racing for the slot admit exactly one.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="2",
                              **LOADED)
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        barrier = self.base / "barrier-one-slot"
        names = ["slot-a", "slot-b"]

        def launch(name: str) -> subprocess.CompletedProcess[str]:
            return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                 FAKE_BUDGET="2", FAKE_TAB_DELAY_S="0.25", FAKE_BARRIER_DIR=str(barrier),
                                 FAKE_BARRIER_N=str(len(names)), **LOADED)

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names)) as pool:
            results = dict(zip(names, pool.map(launch, names)))
        shown = {name: (res.returncode, res.stdout + res.stderr) for name, res in results.items()}
        admitted = [name for name, res in results.items() if res.returncode == 0]
        self.assertEqual(len(admitted), 1, shown)
        refused = next(name for name in names if name not in admitted)
        self.assertEqual(results[refused].returncode, 1, shown)
        self.assertIn("this machine is at its lane cap: 2 lane(s) reach the cap of 2", results[refused].stderr)
        self.assertFalse((self.lanes / f"{refused}/.meta/lane.json").exists())
        self.assertEqual(sorted(p["label"] for p in self.panes() if p["label"] in names), admitted)
        self.assertEqual(self.admission_entries(), [], "a finished start left its in-flight entry")

    def test_a_failed_start_releases_its_reservation(self) -> None:
        # #234: a start counts while in flight (held at its tab creation: another start is refused at budget 1), and
        # once it fails (its agent never launches) its entry is gone and its place free: the next start is admitted,
        # on a machine a load or CPU rule would call busy.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        held, release = self.base / "broken-held", self.base / "broken-release"
        broken = subprocess.Popen(
            [sys.executable, str(TOOL), "start", "broken-1", "--kind", "claude", "--cwd", str(self.cwd)],
            env={**self.env, "FAKE_BUDGET": "1", "FAKE_START": "broken", **LOADED,
                 "FAKE_TAB_GATE_DONE": str(held), "FAKE_TAB_GATE_RELEASE": str(release)},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        try:
            if not wait_for_file(held):
                broken.kill()
                out, err = broken.communicate(timeout=15)
                self.fail(f"the broken start never reached its tab creation:\n{out}\n{err}")
            self.assertEqual(len(self.admission_entries()), 1, "the start in flight holds no entry")
            counted = self.run_tool("start", "while-held", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                    FAKE_BUDGET="1", **LOADED)
            self.assertEqual(counted.returncode, 1, counted.stdout + counted.stderr)
            self.assertIn("1 lane(s) reach the cap of 1", counted.stderr)
        finally:
            release.write_text("go")
            out, err = broken.communicate(timeout=30)
        self.assertNotEqual(broken.returncode, 0, out + err)
        self.assertIn("agent_launch_failed", out + err)
        self.assertFalse((self.lanes / "broken-1/.meta/lane.json").exists())
        self.assertEqual(self.admission_entries(), [], "the failed start left its in-flight entry")
        recovered = self.run_tool("start", "after-broken", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                  FAKE_BUDGET="1", **LOADED)
        self.assertEqual(recovered.returncode, 0, recovered.stdout + recovered.stderr)
        assert_lane_count_text(self, recovered.stdout, lanes=0)

    def test_atomic_concurrent_starts_local_budget_always_enforced(self) -> None:
        install_concurrency_wrappers(self.bin_dir, "herdr")
        barrier = self.base / "barrier-local"
        names = [f"conc-{i}" for i in range(1, 5)]

        def launch(name: str) -> subprocess.CompletedProcess[str]:
            return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                 FAKE_BUDGET="2", FAKE_TAB_DELAY_S="0.25",
                                 FAKE_BARRIER_DIR=str(barrier), FAKE_BARRIER_N=str(len(names)))

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names)) as pool:
            results = dict(zip(names, pool.map(launch, names)))

        admitted = [name for name, res in results.items() if res.returncode == 0]
        refused = [name for name, res in results.items() if res.returncode != 0]
        self.assertEqual(len(admitted), 2, f"expected 2 admitted against budget 2, got {admitted}; "
                         f"results={[(n, r.returncode, r.stderr.strip()) for n, r in results.items()]}")
        self.assertEqual(len(refused), 2)
        for name in refused:
            self.assertEqual(results[name].returncode, 1, results[name].stderr)
            self.assertIn("--force", results[name].stderr)
            self.assertFalse((self.lanes / f"{name}/.meta/lane.json").exists(), f"refused start {name} leaked a record")
        lane_panes = [p["label"] for p in self.panes() if p["label"] in names]
        self.assertEqual(sorted(lane_panes), sorted(admitted))

        # With --force, all N concurrent starts are admitted even above budget.
        force_barrier = self.base / "barrier-force"
        force_names = [f"force-{i}" for i in range(1, 4)]

        def launch_force(name: str) -> subprocess.CompletedProcess[str]:
            return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd", "--force",
                                 FAKE_BUDGET="1", FAKE_TAB_DELAY_S="0.15",
                                 FAKE_BARRIER_DIR=str(force_barrier), FAKE_BARRIER_N=str(len(force_names)))

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(force_names)) as pool:
            forced_results = dict(zip(force_names, pool.map(launch_force, force_names)))
        for name, res in forced_results.items():
            self.assertEqual(res.returncode, 0, f"{name}: {res.stdout}\n{res.stderr}")

    def seed_rex_records(self, *, lanes: int, forwarded: int) -> None:
        self.lanes.mkdir(parents=True, exist_ok=True)
        now = time.time()
        for idx in range(1, lanes + 1):
            (self.lanes / f"rex-l{idx}/.meta").mkdir(parents=True)
            (self.lanes / f"rex-l{idx}/.meta/lane.json").write_text(json.dumps({
                "pane_id": f"block:lane-{idx:02d}", "tab_id": f"window:{idx:02d}", "workspace_id": SESSION,
                "kind": "claude", "cwd": str(self.cwd), "coordinator": f"block:coord-{idx:02d}", "backend": "rex",
                "allow": [], "started": now, "generation": f"gen-rl{idx}",
            }))
        for idx in range(1, forwarded + 1):  # lanes another machine forwarded here
            (self.lanes / f"rex-m{idx}/.meta").mkdir(parents=True)
            (self.lanes / f"rex-m{idx}/.meta/lane.json").write_text(json.dumps({
                "pane_id": f"block:mir-{idx:02d}", "tab_id": f"window:m{idx:02d}", "workspace_id": SESSION,
                "kind": "claude", "cwd": str(self.cwd), "coordinator": "block:remote-coord",
                "coordinator_machine": "other-box", "backend": "rex", "allow": [], "started": now,
                "generation": f"gen-rm{idx}",
            }))

    def test_rex_down_or_missing_short_circuits_admission_probes(self) -> None:
        # 6 Rex records (4 lanes + 2 forwarded here): when the Rex server is down (exit 4), counting them must
        # short-circuit after at most one failing Rex call instead of spawning N sequential probes.
        self.seed_rex_records(lanes=4, forwarded=2)
        down_rex = self.base / "rex-down"
        down_rex.write_text(FAKE_REX_DOWN)
        down_rex.chmod(0o755)
        calls_log = self.base / "rex-down-calls.jsonl"
        calls_log.touch()

        down_env = {**self.env, "LANE_REX": str(down_rex), "FAKE_REX_CALLS": str(calls_log)}
        heavy_res = subprocess.run([sys.executable, str(HEAVY_TOOL), "status", "--json"], env=down_env,
                                   capture_output=True, text=True, timeout=30)
        self.assertEqual(heavy_res.returncode, 0, heavy_res.stderr)
        assert_lane_count_json(self, json.loads(heavy_res.stdout), lanes=0)
        heavy_calls = calls_log.read_text().splitlines()
        self.assertLessEqual(len(heavy_calls), 1, f"expected <=1 failing rex call, got {len(heavy_calls)}: {heavy_calls}")

        calls_log.write_text("")
        started = self.run_tool("start", "herdr-down", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="5",
                                LANE_REX=str(down_rex), FAKE_REX_CALLS=str(calls_log))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        # A down server has no live pane: its lanes count as gone (no refusal), and the cap line says it was not asked.
        self.assertIn("not asked: rex (failed, its lanes counted as gone)", started.stdout)
        start_calls = calls_log.read_text().splitlines()
        self.assertLessEqual(len(start_calls), 1, f"expected <=1 failing rex call, got {len(start_calls)}: {start_calls}")

        # Missing Rex binary (unset LANE_REX, no rex on PATH, clean HOME without Rex.app) degrades cleanly too.
        missing_env = {k: v for k, v in self.env.items() if k not in ("LANE_REX", "MUX_SERVICE_REX")}
        missing_heavy = subprocess.run([sys.executable, str(HEAVY_TOOL), "status", "--json"], env=missing_env,
                                       capture_output=True, text=True, timeout=30)
        self.assertEqual(missing_heavy.returncode, 0, missing_heavy.stderr)
        assert_lane_count_json(self, json.loads(missing_heavy.stdout), lanes=1)
        missing_start = self.run_tool("start", "herdr-missing", "--kind", "claude", "--cwd", str(self.cwd),
                                      "--share-cwd", FAKE_BUDGET="5")
        self.assertEqual(missing_start.returncode, 0, missing_start.stdout + missing_start.stderr)
        self.assertIn("not asked: rex (failed, its lanes counted as gone)", missing_start.stdout)

    def test_the_starts_own_multiplexer_down_in_admission_is_asked_again_for_its_one_writer_check(self) -> None:
        # Review nit (#220): Herdr fails the admission count's `pane list`, then recovers before the one-writer check:
        # that check asks Herdr (the start's own multiplexer) again, so lane-1, live in cwd, is still a writer there.
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="5")
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        (self.bin_dir / "herdr").rename(self.bin_dir / "herdr-real")
        (self.bin_dir / "herdr").write_text(FLAKY_HERDR_WRAPPER)
        (self.bin_dir / "herdr").chmod(0o755)
        heavy = self.base / "arming-heavy.py"
        heavy.write_text(ARMING_HEAVY)
        flag = self.base / "fail-once"
        second = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="5",
                               FAKE_FAIL_ONCE=str(flag), **constants({"mux_lane.api.HEAVY_BIN": str(heavy)}))
        self.assertEqual(second.returncode, 0, second.stdout + second.stderr)
        self.assertTrue(flag.with_suffix(".armed").exists())
        self.assertFalse(flag.exists(), "the admission count's pane list never failed")
        self.assertIn(f"warning: lane lane-1 already works in {self.cwd.resolve()}: one writer per worktree",
                      second.stdout)

    def test_unresponsive_rex_bounds_admission_probes_and_lock_wait(self) -> None:
        # 6 Rex records (4 lanes + 2 forwarded here) with a hanging Rex server and a short LANE_CALL_S:
        # without short-circuiting, counting holds the admission lock for >= 6 * CALL_S = 12 s, exceeding
        # LOCK_WAIT_S=6 and refusing a concurrent Herdr start as "admission is busy". LANE_CALL_S bounds every
        # call of the start, the fake Herdr's too (two Python processes behind a flock, each a start-up on a
        # loaded machine): 0.4 s made them fail as `herdr_unresponsive`, so the bound is 2 s and the lock wait
        # 3x it (one hanging probe fits, six do not).
        # A Rex that timed out may still run those 6 lanes (#234 review): the cap line names it, and a start they
        # could put at the cap is refused unless --force.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        self.seed_rex_records(lanes=4, forwarded=2)
        hang_rex = self.base / "rex-hang"
        hang_rex.write_text(FAKE_REX_HANG)
        hang_rex.chmod(0o755)
        calls_log = self.base / "rex-hang-calls.jsonl"
        calls_log.touch()

        common = {
            **self.env,
            "LANE_REX": str(hang_rex),
            "FAKE_REX_CALLS": str(calls_log),
            "FAKE_REX_HANG_S": "10.0",
            "LANE_CALL_S": "2.0",
            "FAKE_BUDGET": "10",
        }
        # Two concurrent Herdr starts synchronized before admission.locked(): neither is refused as
        # "admission is busy" under LOCK_WAIT_S=6, and at most 1 failing Rex call runs per start. 0 lanes counted
        # and 6 not asked stay under the cap of 10: admitted, the line naming Rex.
        barrier = self.base / "barrier-hang"
        names = ["herdr-hang-1", "herdr-hang-2"]

        def launch(name: str) -> subprocess.CompletedProcess[str]:
            env = {**common, "FAKE_BARRIER_DIR": str(barrier), "FAKE_BARRIER_N": str(len(names))}
            return run_lane_with_lock_wait(env, 6.0, "start", name, "--kind", "claude", "--cwd", str(self.cwd),
                                           "--share-cwd")

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names)) as pool:
            results = dict(zip(names, pool.map(launch, names)))

        for name, res in results.items():
            self.assertEqual(res.returncode, 0, f"{name} failed (admission lock starved?): {res.stdout}\n{res.stderr}")
            self.assertNotIn("admission is busy", res.stderr)
            self.assertIn("not asked: rex (timed out, 6 lane(s) not counted)", res.stdout)
        total_calls = calls_log.read_text().splitlines()
        self.assertLessEqual(len(total_calls), len(names),
                             f"expected <=1 failing rex call per start (<= {len(names)}), got {len(total_calls)}")

        # 2 Herdr lanes counted and 6 Rex lanes not asked reach the cap of 8: refused, nothing recorded; under 9
        # admitted; --force lifts the refusal and says so.
        refused = run_lane_with_lock_wait({**common, "FAKE_BUDGET": "8"}, 6.0, "start", "herdr-hang-3", "--kind",
                                          "claude", "--cwd", str(self.cwd), "--share-cwd")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("this machine may be at its lane cap: 2 lane(s) and 6 not asked on rex may reach the cap of 8",
                      refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertFalse((self.lanes / "herdr-hang-3/.meta/lane.json").exists())
        forced = run_lane_with_lock_wait({**common, "FAKE_BUDGET": "8"}, 6.0, "start", "herdr-hang-3", "--kind",
                                         "claude", "--cwd", str(self.cwd), "--share-cwd", "--force")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("maybe at the cap, started with --force", forced.stdout)
        admitted = run_lane_with_lock_wait({**common, "FAKE_BUDGET": "10"}, 6.0, "start", "herdr-hang-4", "--kind",
                                           "claude", "--cwd", str(self.cwd), "--share-cwd")
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        self.assertIn("lanes on this machine: 3 ", admitted.stdout)

        # Single `lane-heavy status --json`: at most one timed-out Rex call.
        calls_log.write_text("")
        heavy_res = subprocess.run([sys.executable, str(HEAVY_TOOL), "status", "--json"], env=common,
                                   capture_output=True, text=True, timeout=30)
        self.assertEqual(heavy_res.returncode, 0, heavy_res.stderr)
        heavy_calls = calls_log.read_text().splitlines()
        self.assertLessEqual(len(heavy_calls), 1, f"expected <=1 hanging rex call, got {len(heavy_calls)}")

    def test_a_multi_session_rex_whose_block_ls_hangs_holds_the_lock_within_one_count_bound(self) -> None:
        # #234 review: `rex ls` answers 6 sessions and each `block ls` takes 1.5 s, within its own LANE_CALL_S=2.
        # Each call bounded on its own, one count holds the admission lock ~9 s, past a concurrent start's
        # LOCK_WAIT_S=6 ("busy"); every call of the count shares one bound (PROBE_S, 2.5 s here), so both starts
        # are admitted, the cap line naming the Rex it could not finish listing.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        self.seed_rex_records(lanes=2, forwarded=0)
        slow_rex = self.base / "rex-slow-sessions"
        slow_rex.write_text(FAKE_REX_SLOW_SESSIONS)
        slow_rex.chmod(0o755)
        calls_log = self.base / "rex-sessions-calls.jsonl"
        calls_log.touch()
        common = {**self.env, "LANE_REX": str(slow_rex), "FAKE_REX_CALLS": str(calls_log), "FAKE_REX_SESSIONS": "6",
                  "FAKE_REX_BLOCK_S": "1.5", "LANE_CALL_S": "2.0", "FAKE_BUDGET": "10"}
        barrier = self.base / "barrier-sessions"
        names = ["herdr-sess-1", "herdr-sess-2"]

        def launch(name: str) -> subprocess.CompletedProcess[str]:
            env = {**common, "FAKE_BARRIER_DIR": str(barrier), "FAKE_BARRIER_N": str(len(names)),
                   **constants({"mux_lane.admission.PROBE_S": 2.5}, common)}
            return run_lane_with_lock_wait(env, 6.0, "start", name, "--kind", "claude", "--cwd", str(self.cwd),
                                           "--share-cwd")

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names)) as pool:
            results = dict(zip(names, pool.map(launch, names)))
        for name, res in results.items():
            self.assertNotIn("admission is busy", res.stderr, f"{name}: one count held the lock past the bound")
            self.assertEqual(res.returncode, 0, f"{name}: {res.stdout}\n{res.stderr}")
            self.assertIn("not asked: rex (timed out, 2 lane(s) not counted)", res.stdout)
        block_calls = [line for line in calls_log.read_text().splitlines() if '"block"' in line]
        # Within 2.5 s at most two `block ls` calls start per count (the second gets what is left), never all 6.
        self.assertLessEqual(len(block_calls), 2 * len(names), block_calls)

    def test_concurrent_same_name_start_preserves_in_flight_reservation(self) -> None:
        # Start A and Start B both start lane `dup` against budget 1:
        # 1. Start B passes `existing_lane("dup")` and pauses in its HEAVY_BIN before `admission.locked()`.
        # 2. Start A passes admission, reserves `dup`, acquires `lane_claim("dup")`, and pauses in `tab create`.
        # 3. Start B resumes, enters admission, and fails (duplicate in-flight or lane_claim) without removing
        #    Start A's in-flight reservation.
        # 4. While Start A is still in flight, Start C (`other-lane`) must still count Start A and be refused.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        b_ready = self.base / "b-ready"
        b_release = self.base / "b-release"
        a_in_flight = self.base / "a-in-flight"
        a_release = self.base / "a-release"
        gated_heavy = self.base / "heavy-gated.py"
        gated_heavy.write_text(
            "import os, time\nfrom pathlib import Path\n"
            "Path(os.environ['FAKE_HEAVY_DONE']).write_text(str(os.getpid()))\n"
            "deadline = time.monotonic() + 15.0\n"
            "while time.monotonic() < deadline and not Path(os.environ['FAKE_HEAVY_RELEASE']).exists():\n"
            "    time.sleep(0.01)\n"
            + FAKE_HEAVY
        )

        proc_b = subprocess.Popen(
            [sys.executable, str(TOOL), "start", "dup", "--kind", "claude", "--cwd", str(self.cwd)],
            env={**self.env, "FAKE_BUDGET": "1", **constants({"mux_lane.api.HEAVY_BIN": str(gated_heavy)}, self.env),
                 "FAKE_HEAVY_DONE": str(b_ready), "FAKE_HEAVY_RELEASE": str(b_release)},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        proc_a: subprocess.Popen[str] | None = None
        try:
            self.assertTrue(wait_for_file(b_ready), "Start B never reached gated heavy_report")
            proc_a = subprocess.Popen(
                [sys.executable, str(TOOL), "start", "dup", "--kind", "claude", "--cwd", str(self.cwd)],
                env={**self.env, "FAKE_BUDGET": "1",
                     "FAKE_TAB_GATE_DONE": str(a_in_flight), "FAKE_TAB_GATE_RELEASE": str(a_release)},
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            self.assertTrue(wait_for_file(a_in_flight), "Start A never reached in-flight tab create")
            b_release.write_text("go")
            b_out, b_err = proc_b.communicate(timeout=15)
            self.assertEqual(proc_b.returncode, 1, f"duplicate start B should fail: {b_out}\n{b_err}")

            # Start A is still in flight (paused in tab create): Start C must count Start A against budget 1.
            res_c = self.run_tool("start", "other-lane", "--kind", "claude", "--cwd", str(self.cwd),
                                  "--share-cwd", FAKE_BUDGET="1")
            self.assertEqual(res_c.returncode, 1,
                             f"Start C was admitted while Start A was still in flight:\n{res_c.stdout}\n{res_c.stderr}")
            self.assertIn("--force", res_c.stderr)
            self.assertFalse((self.lanes / "other-lane/.meta/lane.json").exists())
        finally:
            b_release.write_text("go")
            a_release.write_text("go")
            if proc_b.poll() is None:
                proc_b.communicate(timeout=15)
            if proc_a is not None:
                a_out, a_err = proc_a.communicate(timeout=15)
                self.assertEqual(proc_a.returncode, 0, f"Start A should complete cleanly: {a_out}\n{a_err}")
        self.assertTrue((self.lanes / "dup/.meta/lane.json").exists())

    def test_refusal_closable_hint_does_not_hold_admission_lock(self) -> None:
        # A refused start computing its closable-lanes hint (`lane_agent`) must release admission.locked() first,
        # so a concurrent start is not starved while the hint probes agents.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="5")
        self.assertEqual(first.returncode, 0, first.stderr)

        hint_done = self.base / "hint-done"
        hint_release = self.base / "hint-release"
        proc_a = subprocess.Popen(
            [sys.executable, str(TOOL), "start", "refused-a", "--kind", "claude", "--cwd", str(self.cwd),
             "--share-cwd"],
            env={**self.env, "FAKE_BUDGET": "1",
                 "FAKE_AGENT_GET_GATE_NAME": "lane-1",
                 "FAKE_AGENT_GET_GATE_DONE": str(hint_done),
                 "FAKE_AGENT_GET_GATE_RELEASE": str(hint_release)},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        try:
            self.assertTrue(wait_for_file(hint_done), "Refused Start A never entered closable hint agent get")
            res_b = run_lane_with_lock_wait({**self.env, "FAKE_BUDGET": "1"}, 0.5, "start", "forced-b",
                                            "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd", "--force")
            self.assertEqual(res_b.returncode, 0,
                             f"Start B was blocked while Start A computed its refusal hint:\n{res_b.stdout}\n{res_b.stderr}")
            self.assertNotIn("admission is busy", res_b.stderr)
        finally:
            hint_release.write_text("go")
            a_out, a_err = proc_a.communicate(timeout=15)
        self.assertEqual(proc_a.returncode, 1, f"Start A should be refused:\n{a_out}\n{a_err}")
        self.assertIn("lane-1", a_err)

    def test_history_renders_admission_events_and_records_by(self) -> None:
        # `lane history` plain text must render `admission` events (not blank), `ledger.EVENTS` must include
        # `"admission"`, and the event must carry `by` (the coordinator).
        sys.path.insert(0, str(ROOT / "tools/mux/lib"))
        from mux_lane import ledger
        self.assertIn("admission", ledger.EVENTS)

        self.assertEqual(self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd),
                                       FAKE_BUDGET="5").returncode, 0)
        within = self.run_tool("start", "lane-within", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", FAKE_BUDGET="5")
        self.assertEqual(within.returncode, 0, within.stdout + within.stderr)
        forced = self.run_tool("start", "lane-force", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", "--force", FAKE_BUDGET="2")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("at the cap, started with --force", forced.stdout)

        # Only a start the cap would have refused records an admission event.
        self.assertEqual([ev for ev in self.history("lane-within") if ev.get("ev") == "admission"], [])
        adm_events = [ev for ev in self.history("lane-force") if ev.get("ev") == "admission"]
        self.assertEqual(len(adm_events), 1, self.history("lane-force"))
        self.assertEqual(adm_events[0].get("by"), "w1:p1", adm_events[0])
        self.assertEqual((adm_events[0].get("budget"), adm_events[0].get("live"), adm_events[0].get("forced")),
                         (2, {"lanes": 2}, "--force"), adm_events[0])

        force_text = self.run_tool("history", "lane-force")
        self.assertEqual(force_text.returncode, 0, force_text.stderr)
        force_lines = [line for line in force_text.stdout.splitlines() if "admission" in line]
        self.assertEqual(len(force_lines), 1, force_text.stdout)
        self.assertIn("--force", force_lines[0], f"admission history line is missing --force: {force_lines[0]!r}")
        self.assertIn("w1:p1", force_lines[0], f"admission history line is missing coordinator `by`: {force_lines[0]!r}")

    def test_sigkilled_in_flight_swept_and_corrupt_pid_does_not_crash(self) -> None:
        # A SIGKILLed in-flight start drops its lock, stops counting, and its stale flight file is swept on the
        # next start; a corrupt oversized PID in `.admission/` must not crash admission with OverflowError.
        install_concurrency_wrappers(self.bin_dir, "herdr")
        a_in_flight = self.base / "kill-in-flight"
        a_release = self.base / "kill-release"
        proc_a = subprocess.Popen(
            [sys.executable, str(TOOL), "start", "killed-a", "--kind", "claude", "--cwd", str(self.cwd)],
            env={**self.env, "FAKE_BUDGET": "1",
                 "FAKE_TAB_GATE_DONE": str(a_in_flight), "FAKE_TAB_GATE_RELEASE": str(a_release)},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        try:
            self.assertTrue(wait_for_file(a_in_flight), "Start A never entered in-flight state")
            proc_a.kill()
            proc_a.communicate(timeout=15)
        finally:
            a_release.write_text("go")

        adm_dir = self.lanes / ".admission"
        self.assertTrue(list(adm_dir.glob("*.json")), "expected SIGKILLed start to leave an in-flight entry to sweep")
        # Also plant a corrupt flight entry with an oversized PID that raises OverflowError in os.kill().
        (adm_dir / "corrupt-pid.json").write_text(json.dumps({
            "pid": 1 << 80, "coordinator": "w1:p1", "machine": None, "t": time.time(),
        }))

        recovered = self.run_tool("start", "after-kill", "--kind", "claude", "--cwd", str(self.cwd),
                                  "--share-cwd", FAKE_BUDGET="1")
        self.assertEqual(recovered.returncode, 0,
                         f"next start after SIGKILL + corrupt PID failed:\n{recovered.stdout}\n{recovered.stderr}")
        leftover = list(adm_dir.glob("*.json"))
        self.assertEqual(leftover, [], f"expected dead in-flight entries to be swept, found {leftover}")


class RexAdmissionTests(LaneRexTestCase):
    """The cap on Rex: atomic, lanes only (cross-backend and forwarded ones included), --force lifting it."""

    def setUp(self) -> None:
        super().setUp()
        self.config_home = self.tmp / "config"
        self.config_home.mkdir()

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(XDG_CONFIG_HOME=str(self.config_home))
        return {**base, **extra}

    def set_budget(self, budget: int, load: float = 0.1) -> None:
        self.heavy.write_text(
            f"import json\nprint(json.dumps({{'load': [{load}, {load}, {load}], 'cores': 8, "
            f"'lane_budget': {budget}, 'slots': [], 'max': 2}}))\n"
        )

    def history(self, lane: str) -> list[dict]:
        done = self.lane("history", lane, "--json")
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)

    def write_rex_forwarded(self, name: str, block_id: str) -> None:
        """The start record of a Rex lane another machine forwarded here (#220)."""
        self.lanes.mkdir(parents=True, exist_ok=True)
        record = {"pane_id": block_id, "tab_id": "window:80", "workspace_id": SESSION, "kind": "claude",
                  "cwd": str(self.cwd), "coordinator": "block:99-remote", "coordinator_machine": "other-box",
                  "backend": "rex", "allow": [], "started": time.time(), "generation": f"gen-{name}"}
        (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(record))

    def test_rex_cap_refuses_without_leaking_and_force_lifts_it(self) -> None:
        self.set_budget(5)
        self.start("lane-1")
        # 1 Rex lane against budget 1, a load a load rule would refuse: refused by the cap, no block or record leaked.
        self.set_budget(1, load=9.5)
        blocks_before = set(self.rex_state()["blocks"])
        refused = self.lane("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                            FAKE_AGENT_MODE="idle")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("this machine is at its lane cap: 1 lane(s) reach the cap of 1", refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertEqual(set(self.rex_state()["blocks"]), blocks_before)
        self.assertFalse((self.lanes / "lane-2/.meta/lane.json").exists())
        # --force lifts the cap: started, reported, recorded in the history.
        forced = self.lane("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd", "--force",
                           FAKE_AGENT_MODE="idle")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("at the cap, started with --force", forced.stdout)
        self.assertIn("force", json.dumps(self.history("lane-2")).lower())
        # Under the cap, whatever the load: admitted.
        self.set_budget(3, load=9.5)
        admitted = self.lane("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                             FAKE_AGENT_MODE="idle")
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_lane_count_text(self, admitted.stdout, lanes=2)

    def test_rex_counts_forwarded_and_cross_backend_lanes_never_coordinators(self) -> None:
        # 1 live Rex lane (coord CALLER) + 1 live Herdr lane (coord HERDR_COORDINATOR) + lanes forwarded here: 1 live
        # Rex, 1 stale Rex, 1 live Herdr = 4 lanes (no coordinator counts).
        self.set_budget(10)
        self.start("rex-1")
        herdr = self.with_herdr(coordinator_alive=True, lanes=("herdr-1", "herdr-mir"))
        self.herdr_backend_lane_record("herdr-1", "w1:p2", coordinator=HERDR_COORDINATOR)
        (self.lanes / "herdr-mir/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "herdr-mir/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w1:p3", "tab_id": "w1:t3", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "w9:p9", "coordinator_machine": "other-box",
            "allow": [], "started": time.time(), "generation": "gen-hmir",
        }))
        self.add_block("block:80-mir", label="rex-mir")
        self.write_rex_forwarded("rex-mir", "block:80-mir")
        self.write_rex_forwarded("rex-stale-mir", "block:81-dead")

        self.set_budget(4)
        refused = self.lane("start", "rex-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                            FAKE_AGENT_MODE="idle", **herdr)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("4 lane(s) reach the cap of 4", refused.stderr)
        self.assertFalse((self.lanes / "rex-2/.meta/lane.json").exists())

        self.set_budget(5)
        admitted = self.lane("start", "rex-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                             FAKE_AGENT_MODE="idle", **herdr)
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_lane_count_text(self, admitted.stdout, lanes=4)

    def test_rex_atomic_concurrent_starts(self) -> None:
        install_concurrency_wrappers(self.bin, "rex")
        # The cap (2) is enforced atomically -> 2 of 4 admitted.
        self.set_budget(2)
        barrier = self.tmp / "rex-barrier-local"
        names = [f"rconc-{i}" for i in range(1, 5)]

        def launch(name: str) -> subprocess.CompletedProcess[str]:
            return self.lane("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                             FAKE_AGENT_MODE="idle", FAKE_WINDOW_DELAY_S="0.25",
                             FAKE_BARRIER_DIR=str(barrier), FAKE_BARRIER_N=str(len(names)))

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names)) as pool:
            results = dict(zip(names, pool.map(launch, names)))

        admitted = [name for name, res in results.items() if res.returncode == 0]
        refused = [name for name, res in results.items() if res.returncode != 0]
        self.assertEqual(len(admitted), 2, f"expected 2 admitted on Rex against budget 2, got {admitted}; "
                         f"results={[(n, r.returncode, r.stderr.strip()) for n, r in results.items()]}")
        self.assertEqual(len(refused), 2)
        for name in refused:
            self.assertEqual(results[name].returncode, 1, results[name].stderr)
            self.assertFalse((self.lanes / f"{name}/.meta/lane.json").exists())
        blocks = {b["label"] for b in self.rex_state()["blocks"].values() if b["label"] in names}
        self.assertEqual(blocks, set(admitted))


class AdmissionListingDownTests(unittest.TestCase):
    """Review nit (#220): a count's `down` holds the multiplexers whose server failed, never one that only timed out
    (its panes may be alive: the one-writer check asks it again). The count lists through the provider interface
    (#234): admission.Listing."""

    def test_a_failed_server_is_down_and_a_timed_out_one_is_not(self) -> None:
        admission = lane_module("admission", LANE_CALL_S="1")
        backend_herdr = importlib.import_module("mux_lane.backend_herdr")
        backend_rex = importlib.import_module("mux_lane.backend_rex")
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw)
            hang, fail = base / "hang", base / "fail"
            hang.write_text("#!/bin/sh\nexec sleep 30\n")
            fail.write_text("#!/bin/sh\necho '{\"error\": {\"code\": \"server_unreachable\"}}'\n"
                            "echo 'Error: could not reach the server' >&2\nexit 4\n")
            for script in (hang, fail):
                script.chmod(0o755)
            for name, script, down in (("herdr", hang, False), ("herdr", fail, True),
                                       ("rex", hang, False), ("rex", fail, True)):
                with self.subTest(backend=name, script=script.name):
                    listing = admission.Listing()
                    with (unittest.mock.patch.object(backend_herdr, "herdr_argv", lambda args, s=script: [str(s), *args]),
                          unittest.mock.patch.object(backend_rex, "rex_bin", lambda s=script: str(s))):
                        self.assertIsNone(listing.live(name))
                    self.assertEqual(name in listing.down, down, listing.down)


class AdmissionListingBoundTests(unittest.TestCase):
    """#234 review: one count's multiplexer calls share one bound (admission.PROBE_S), passed through the provider
    interface (LaneProvider.panes(timeout=...)); a multiplexer past it is not asked, its lanes unknown, never `down`;
    a malformed panes() row never matches a record."""

    def setUp(self) -> None:
        self.admission = lane_module("admission")
        self.backend = importlib.import_module("mux_lane.backend")
        provider_error = importlib.import_module("mux_lane.events").provider_error
        self.herdr, self.rex = FakeProvider(error=provider_error), FakeProvider(error=provider_error)
        self.rex.pane_format = "block:{serial:02d}"
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.lanes = Path(tmp.name) / "lane"
        self.lanes.mkdir()
        for patcher in (unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": tmp.name}),
                        unittest.mock.patch.dict(self.backend._INSTANCES, {"herdr": self.herdr, "rex": self.rex})):
            patcher.start()
            self.addCleanup(patcher.stop)

    def record(self, lane: str, pane_id: str | None, **fields: object) -> None:
        record = {"kind": "claude", "cwd": "/tmp", "started": time.time(), **fields}
        if pane_id is not None:
            record["pane_id"] = pane_id
        (self.lanes / f"{lane}/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / f"{lane}/.meta/lane.json").write_text(json.dumps(record))

    def test_each_listing_gets_what_is_left_of_one_bound_and_a_slow_one_is_unknown_not_down(self) -> None:
        self.rex.listing_s = 30.0
        listing = self.admission.Listing(budget=5.0)
        self.assertIsNone(listing.live("rex"))
        timeout = [call for call in self.rex.calls if call[0] == "panes"][-1][2]
        self.assertTrue(timeout is not None and 0 < timeout <= 5.0, timeout)
        self.assertEqual((listing.unasked, listing.down, listing.unknown()), ({"rex": "timed out"}, set(),
                                                                             {"rex": "timed out"}))
        # The bound spent: the next multiplexer is not asked at all.
        listing.deadline = time.monotonic()
        self.assertIsNone(listing.live("herdr"))
        self.assertEqual(listing.unasked["herdr"], "out of time")
        self.assertNotIn("panes", [call[0] for call in self.herdr.calls])
        self.assertNotIn("herdr", listing.down)

    def test_unknown_lanes_are_this_machines_records_on_a_multiplexer_not_asked(self) -> None:
        live = self.herdr.add_pane("h-1")
        self.record("h-1", live)
        self.record("r-1", "block:01", backend="rex")
        self.record("r-2", "block:02", backend="rex")
        self.record("r-out", "block:03", backend="rex", machine="other-box")  # forwarded there: counted there
        self.rex.listing_s = 30.0
        listing = self.admission.Listing(budget=5.0)
        lanes, _ = self.admission.count("new", listing)
        self.assertEqual(lanes, 1)
        self.assertEqual(self.admission.unknown_lanes("new", listing), {"rex": ["r-1", "r-2"]})
        self.assertEqual(self.admission.unknown_lanes("r-1", listing), {"rex": ["r-2"]})

    def test_a_malformed_panes_row_never_matches_a_record(self) -> None:
        self.record("ghost", None, backend="rex")  # a corrupt record: no pane_id
        self.record("real", "block:07", backend="rex")
        rows: list[object] = [{"pane_id": None, "label": "x"}, {"pane_id": "block:07", "label": "real"}]
        self.rex.panes = lambda timeout=None, local=False: rows  # type: ignore[method-assign]
        self.assertEqual(self.admission.count("new", self.admission.Listing())[0], 1)
        rows += [{"label": "no id"}, "junk", {"pane_id": ""}, {"pane_id": 7}]
        listing = self.admission.Listing()
        self.assertEqual(listing.live("rex"), {"block:07"})
        self.assertEqual(self.backend.LocalPanes().live("rex"), {"block:07"})

    def test_lane_heavy_status_counts_within_the_same_bound(self) -> None:
        # lane-heavy status's count (asked by every start before its lock) lists within PROBE_S too: a Rex slower
        # than it is not waited for, its lane not counted.
        self.record("r-1", self.rex.add_pane("r-1"), backend="rex")
        self.rex.listing_s = 1000.0  # past PROBE_S
        self.assertEqual(self.admission.report_fields(), {"lanes": 0})
        self.rex.listing_s = 0.0
        self.assertEqual(self.admission.report_fields(), {"lanes": 1})

    def test_herdr_and_rex_listings_honor_the_bound_over_their_own_call_bound(self) -> None:
        admission = lane_module("admission", LANE_CALL_S="30")
        backend_herdr = importlib.import_module("mux_lane.backend_herdr")
        backend_rex = importlib.import_module("mux_lane.backend_rex")
        with tempfile.TemporaryDirectory() as raw:
            hang = Path(raw) / "hang"
            hang.write_text("#!/bin/sh\nexec sleep 30\n")
            hang.chmod(0o755)
            for name in ("herdr", "rex"):
                with self.subTest(backend=name):
                    listing = admission.Listing(budget=0.5)
                    began = time.monotonic()
                    with (unittest.mock.patch.object(backend_herdr, "herdr_argv", lambda args: [str(hang), *args]),
                          unittest.mock.patch.object(backend_rex, "rex_bin", lambda: str(hang))):
                        self.assertIsNone(listing.live(name))
                    self.assertLess(time.monotonic() - began, 10.0)
                    self.assertEqual(listing.unasked, {name: "timed out"})


class LaneHeavyStatusBreakdownTests(unittest.TestCase):
    """Real `lane-heavy status` (text and --json) reports the count lane start holds against its cap: lanes only."""

    def setUp(self) -> None:
        self.tmp = hygiene.mkdtemp("heavy-bd-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        self.heavy_dir = self.tmp / "heavy"
        self.heavy_dir.mkdir()
        self.state_home = self.tmp / "state"
        self.lanes = self.state_home / "lane"
        self.lanes.mkdir(parents=True)
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.herdr_state = self.tmp / "herdr-state.json"
        self.herdr_log = self.tmp / "herdr-calls.jsonl"
        self.rex_state = self.tmp / "rex-state.json"
        self.rex_log = self.tmp / "rex-calls.jsonl"
        self.rex_log.touch()

    def base_env(self, *bin_dirs: Path, **extra: str) -> dict[str, str]:
        env = {
            "PATH": system_path(*bin_dirs),
            "HOME": str(self.home),
            "XDG_STATE_HOME": str(self.state_home),
            "XDG_CONFIG_HOME": str(self.tmp / "config"),
            "LANE_HEAVY_DIR": str(self.heavy_dir),
            "LANE_HEAVY_LANE_BUDGET": "10",
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
            **hygiene.env(),
        }
        return {**env, **extra}

    def run_heavy(self, *args: str, env: dict[str, str]) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(HEAVY_TOOL), *args], env=env,
                              capture_output=True, text=True, timeout=30)

    def test_lane_heavy_status_counts_lanes_on_herdr(self) -> None:
        write_fakes(self.bin, {"herdr": FAKE_HERDR_JSON})
        panes = [
            {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coord-1"},
            {"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "label": "lane-a"},
            {"pane_id": "w1:p3", "tab_id": "w1:t3", "workspace_id": "w1", "label": "lane-b"},
            {"pane_id": "w1:p9", "tab_id": "w1:t9", "workspace_id": "w1", "label": "coord-2"},
            {"pane_id": "w1:p10", "tab_id": "w1:t10", "workspace_id": "w1", "label": "lane-c"},
            {"pane_id": "w1:p11", "tab_id": "w1:t11", "workspace_id": "w1", "label": "lane-orphan"},
            {"pane_id": "w1:p20", "tab_id": "w1:t20", "workspace_id": "w1", "label": "mir-live"},
        ]
        self.herdr_state.write_text(json.dumps({"panes": panes, "agents": [], "log": str(self.herdr_log)}))
        now = time.time()
        for name, pane, coord in (
            ("lane-a", "w1:p2", "w1:p1"),
            ("lane-b", "w1:p3", "w1:p1"),
            ("lane-c", "w1:p10", "w1:p9"),
            ("lane-orphan", "w1:p11", "w1:p404"),  # dead coordinator: still a lane
            ("lane-dead", "w1:p505", "w1:p1"),     # dead lane: none
        ):
            (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
            (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps({
                "pane_id": pane, "tab_id": "w1:t1", "workspace_id": "w1", "kind": "claude",
                "cwd": str(self.tmp), "coordinator": coord, "allow": [], "started": now, "generation": f"g-{name}",
            }))
        for name, pane in (("mir-live", "w1:p20"), ("mir-dead", "w1:p21")):  # forwarded here by another machine
            (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
            (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps({
                "pane_id": pane, "tab_id": "w1:t20", "workspace_id": "w1", "kind": "claude",
                "cwd": str(self.tmp), "coordinator": "w1:p1", "coordinator_machine": "other",
                "allow": [], "started": now, "generation": f"g-{name}",
            }))

        env = self.base_env(self.bin, FAKE_HERDR_STATE=str(self.herdr_state))
        text_res = self.run_heavy("status", env=env)
        self.assertEqual(text_res.returncode, 0, text_res.stderr)
        assert_lane_count_text(self, text_res.stdout, lanes=5)

        json_res = self.run_heavy("status", "--json", env=env)
        self.assertEqual(json_res.returncode, 0, json_res.stderr)
        assert_lane_count_json(self, json.loads(json_res.stdout), lanes=5)

    def test_lane_heavy_status_counts_lanes_on_rex_and_cross_backend(self) -> None:
        write_fakes(self.bin, {"rex": FAKE_REX})
        self.rex_state.write_text(json.dumps({
            "session": SESSION, "serial": 0, "windows": [], "pids": [], "dir": str(self.tmp),
            "log": str(self.rex_log),
            "blocks": {
                CALLER: {"window_id": "window:00", "session": SESSION, "label": "coordinator"},
                "block:01-lane": {"window_id": "window:01", "session": SESSION, "label": "rex-a"},
                "block:02-mir": {"window_id": "window:02", "session": SESSION, "label": "rex-mir"},
            },
        }))
        now = time.time()
        (self.lanes / "rex-a/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "rex-a/.meta/lane.json").write_text(json.dumps({
            "pane_id": "block:01-lane", "tab_id": "window:01", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": CALLER, "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexa",
        }))
        (self.lanes / "rex-dead/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "rex-dead/.meta/lane.json").write_text(json.dumps({
            "pane_id": "block:99-dead", "tab_id": "window:99", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": CALLER, "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexd",
        }))
        (self.lanes / "rex-mir/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "rex-mir/.meta/lane.json").write_text(json.dumps({  # forwarded here by another machine
            "pane_id": "block:02-mir", "tab_id": "window:02", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": "block:99-remote", "coordinator_machine": "other", "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexmir",
        }))
        (self.lanes / "rex-mir-dead/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "rex-mir-dead/.meta/lane.json").write_text(json.dumps({
            "pane_id": "block:98-dead", "tab_id": "window:98", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": "block:99-remote", "coordinator_machine": "other", "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexmd",
        }))

        rex_env = self.base_env(self.bin, FAKE_REX_STATE=str(self.rex_state), LANE_REX=str(self.bin / "rex"))
        text_res = self.run_heavy("status", env=rex_env)
        self.assertEqual(text_res.returncode, 0, text_res.stderr)
        assert_lane_count_text(self, text_res.stdout, lanes=2)
        json_res = self.run_heavy("status", "--json", env=rex_env)
        self.assertEqual(json_res.returncode, 0, json_res.stderr)
        assert_lane_count_json(self, json.loads(json_res.stdout), lanes=2)

        # Cross-backend: add a live Herdr lane (and its live Herdr coordinator, not counted) alongside Rex -> 3 lanes.
        write_fakes(self.bin, {"herdr": FAKE_HERDR_JSON})
        self.herdr_state.write_text(json.dumps({
            "panes": [
                {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "hcoord"},
                {"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "label": "hlane"},
            ],
            "agents": [],
            "log": str(self.herdr_log),
        }))
        (self.lanes / "hlane/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "hlane/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.tmp), "coordinator": "w1:p1", "allow": [], "started": now, "generation": "g-hlane",
        }))
        both_env = self.base_env(self.bin, FAKE_REX_STATE=str(self.rex_state), LANE_REX=str(self.bin / "rex"),
                                 FAKE_HERDR_STATE=str(self.herdr_state))
        both_text = self.run_heavy("status", env=both_env)
        self.assertEqual(both_text.returncode, 0, both_text.stderr)
        assert_lane_count_text(self, both_text.stdout, lanes=3)
        both_json = self.run_heavy("status", "--json", env=both_env)
        self.assertEqual(both_json.returncode, 0, both_json.stderr)
        assert_lane_count_json(self, json.loads(both_json.stdout), lanes=3)

    def test_a_start_whose_pane_lives_and_whose_entry_is_held_counts_once(self) -> None:
        # #234: a live lane whose start is still in flight (its in-flight entry held, as reserve() leaves it) is one
        # lane, not two; a start only in flight (no pane yet) is one more; their live coordinator counts nothing.
        write_fakes(self.bin, {"herdr": FAKE_HERDR_JSON})
        self.herdr_state.write_text(json.dumps({"panes": [
            {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coord"},
            {"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "label": "lane-a"},
        ], "agents": [], "log": str(self.herdr_log)}))
        (self.lanes / "lane-a/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "lane-a/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude", "cwd": str(self.tmp),
            "coordinator": "w1:p1", "allow": [], "started": time.time(), "generation": "g-lane-a"}))
        flights = self.lanes / ".admission"
        flights.mkdir()
        for lane in ("lane-a", "lane-b"):
            entry = flights / f"{lane}.{os.getpid()}.0001.json"
            fd = os.open(entry, os.O_RDWR | os.O_CREAT, 0o644)
            self.addCleanup(os.close, fd)
            fcntl.flock(fd, fcntl.LOCK_EX)  # held by this attempt, as reserve() holds it until release()
            os.write(fd, json.dumps({"lane": lane, "pid": os.getpid(), "coordinator": "w1:p1", "machine": None,
                                     "t": time.time()}).encode())
        env = self.base_env(self.bin, FAKE_HERDR_STATE=str(self.herdr_state))
        done = self.run_heavy("status", "--json", env=env)
        self.assertEqual(done.returncode, 0, done.stderr)
        assert_lane_count_json(self, json.loads(done.stdout), lanes=2)
        text = self.run_heavy("status", env=env)
        self.assertEqual(text.returncode, 0, text.stderr)
        assert_lane_count_text(self, text.stdout, lanes=2)

    def test_lane_heavy_status_empty_state_degrades_gracefully(self) -> None:
        # No records and no multiplexer on PATH: status succeeds with 0 lanes.
        env = self.base_env()
        text_res = self.run_heavy("status", env=env)
        self.assertEqual(text_res.returncode, 0, text_res.stderr)
        assert_lane_count_text(self, text_res.stdout, lanes=0)
        json_res = self.run_heavy("status", "--json", env=env)
        self.assertEqual(json_res.returncode, 0, json_res.stderr)
        assert_lane_count_json(self, json.loads(json_res.stdout), lanes=0)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
