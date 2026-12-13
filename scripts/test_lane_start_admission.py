#!/usr/bin/env python3
"""Issue #105: atomic lane start admission, expanded counts (coordinators + mirrors), lane-heavy breakdown and gated modes.

Hermetic tests against fake Herdr, fake Rex, fake SSH/zsh (remote --machine) and temporary LANE_HEAVY_DIR /
XDG_STATE_HOME / XDG_CONFIG_HOME / HOME. Never touches real lanes, panes, slots or user config.
"""
from __future__ import annotations

import concurrent.futures
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_HERDR_JSON, FAKE_REX, write_fakes  # noqa: E402
from gate_python import system_path  # noqa: E402
from test_lane_core import LifecycleTestCase, ROOT, TOOL, lane_events, no_auto_prune  # noqa: E402
from test_lane_machines import FAKE_CLAUDE, FAKE_SSH, FAKE_ZSH  # noqa: E402
from test_lane_rex import CALLER, HERDR_COORDINATOR, HERDR_LANE, SESSION, LaneRexTestCase  # noqa: E402
from test_lane_rex_remote import FAKE_SSH as FAKE_REX_SSH, FAKE_ZSH as FAKE_REX_ZSH  # noqa: E402

HEAVY_TOOL = ROOT / "mux/bin/lane-heavy"
GUARD_KEY = "lane_admission"
GUARD_ENV = "MUX_GUARD_LANE_ADMISSION"


# Wrapper around a real `herdr` fake script: serializes state.json reads/writes with an exclusive flock so
# concurrent `lane start` processes do not corrupt the fake's JSON file, and adds an optional delay on
# `tab create` (FAKE_TAB_DELAY_S) to keep earlier starts in-flight while later starts race admission.
LOCKED_HERDR_WRAPPER = r"""#!/usr/bin/env python3
import fcntl, os, subprocess, sys, time
from pathlib import Path

args = sys.argv[1:]
if args[:2] == ["tab", "create"] and (delay := float(os.environ.get("FAKE_TAB_DELAY_S") or 0)) > 0:
    time.sleep(delay)
lock_path = Path(os.environ["FAKE_STATE"]).with_suffix(".lock")
real = Path(__file__).with_name("herdr-real")
with lock_path.open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    done = subprocess.run([str(real), *args])
sys.exit(done.returncode)
"""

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

# Runs the real `lane-heavy status --json` in a subprocess (so real breakdown logic executes against the
# target machine's XDG_STATE_HOME and fake multiplexer), then pins `load` and `cores` so the test
# workstation's real load average never causes flakes.
PINNED_REAL_HEAVY = f"""#!/usr/bin/env python3
import json, os, subprocess, sys

env = dict(os.environ)
env.pop("LANE_HEAVY_BIN", None)
done = subprocess.run([sys.executable, {str(HEAVY_TOOL)!r}, "status", "--json"],
                      env=env, capture_output=True, text=True, timeout=30)
if done.returncode != 0:
    sys.stderr.write(done.stderr)
    sys.exit(done.returncode)
report = json.loads(done.stdout)
report["load"] = [float(os.environ.get("FAKE_LOAD", "0.1"))] * 3
report["cores"] = int(os.environ.get("FAKE_CORES", "8"))
print(json.dumps(report))
"""


def write_guard_config(config_root: Path, mode: str | None) -> Path:
    """Write `${config_root}/mux/config.toml` with `[guards] lane_admission = mode` (None removes the file)."""
    path = config_root / "mux/config.toml"
    path.parent.mkdir(parents=True, exist_ok=True)
    if mode is None:
        path.unlink(missing_ok=True)
    else:
        path.write_text(f'[guards]\n{GUARD_KEY} = "{mode}"\n')
    return path


def collect_int_fields(obj: object) -> list[tuple[str, int]]:
    """Every `(key.lower(), int_value)` pair in a JSON structure (bools excluded)."""
    found: list[tuple[str, int]] = []
    if isinstance(obj, dict):
        for key, value in obj.items():
            if type(value) is int:
                found.append((str(key).lower(), value))
            else:
                found.extend(collect_int_fields(value))
    elif isinstance(obj, list):
        for item in obj:
            found.extend(collect_int_fields(item))
    return found


def assert_breakdown_text(case: unittest.TestCase, text: str, *, lanes: int, coordinators: int, mirrors: int) -> None:
    """Assert `text` shows the live breakdown (local lanes, live coordinators, mirrored lanes)."""
    coord_pat = re.compile(
        rf"(?:\b{coordinators}\b[^\n\d]{{0,24}}coordinator|coordinator[^\n\d]{{0,16}}\b{coordinators}\b)", re.I,
    )
    mirror_pat = re.compile(
        rf"(?:\b{mirrors}\b[^\n\d]{{0,24}}mirror|mirror[^\n\d]{{0,16}}\b{mirrors}\b)", re.I,
    )
    lane_pat = re.compile(
        rf"(?:\b{lanes}\b[^\n\d]{{0,24}}(?:local\s+|live\s+)?lanes?\b(?!-heavy|_budget)"
        rf"|(?:local\s+|live\s+)?lanes?\b(?!-heavy|_budget)[^\n\d]{{0,16}}\b{lanes}\b)",
        re.I,
    )
    case.assertRegex(text, coord_pat, f"missing coordinator count {coordinators} in:\n{text}")
    case.assertRegex(text, mirror_pat, f"missing mirror count {mirrors} in:\n{text}")
    case.assertRegex(text, lane_pat, f"missing local lane count {lanes} in:\n{text}")


def assert_breakdown_json(case: unittest.TestCase, report: dict, *, lanes: int, coordinators: int, mirrors: int) -> None:
    """Assert `lane-heavy status --json` carries structured integer counts for lanes, coordinators and mirrors."""
    pairs = collect_int_fields(report)
    coord_vals = [val for key, val in pairs if "coordinator" in key]
    mirror_vals = [val for key, val in pairs if "mirror" in key]
    lane_vals = [val for key, val in pairs if "lane" in key and "budget" not in key]
    case.assertIn(coordinators, coord_vals, f"expected coordinator count {coordinators} in JSON fields {pairs}")
    case.assertIn(mirrors, mirror_vals, f"expected mirror count {mirrors} in JSON fields {pairs}")
    case.assertIn(lanes, lane_vals, f"expected local lane count {lanes} in JSON fields {pairs}")


def assert_guard_warn_output(case: unittest.TestCase, stdout: str, stderr: str) -> None:
    """Assert a single warning line naming what would have been refused and how to enforce it."""
    combined = stdout + "\n" + stderr
    matches = [
        line for line in combined.splitlines()
        if "enforce" in line.lower() and (GUARD_KEY in line or GUARD_ENV in line)
    ]
    case.assertTrue(matches, f"expected a warning line naming {GUARD_KEY}/{GUARD_ENV} and enforce:\n{combined}")
    case.assertTrue(any("budget" in line.lower() for line in matches),
                    f"expected warning line to name the budget refusal:\n{matches}")


def assert_guard_silent(case: unittest.TestCase, stdout: str, stderr: str) -> None:
    """Assert `off` mode emits no guard warning about `lane_admission`."""
    combined = (stdout + "\n" + stderr).lower()
    case.assertNotIn(GUARD_KEY, combined, f"off mode must be silent, got:\n{stdout}\n{stderr}")
    case.assertNotIn(GUARD_ENV.lower(), combined, f"off mode must be silent, got:\n{stdout}\n{stderr}")
    case.assertNotIn("would have been refused", combined, f"off mode must be silent, got:\n{stdout}\n{stderr}")


def assert_history_records_guard_warn(case: unittest.TestCase, events: list[dict]) -> None:
    """Assert lane history records the `lane_admission` warning event."""
    blob = json.dumps(events).lower()
    case.assertIn(GUARD_KEY, blob, f"expected {GUARD_KEY} recorded in lane history: {events}")
    case.assertIn("warn", blob, f"expected warn mode recorded in lane history: {events}")


def assert_history_records_force(case: unittest.TestCase, events: list[dict]) -> None:
    """Assert lane history records the `--force` way-through override."""
    blob = json.dumps(events).lower()
    case.assertIn("force", blob, f"expected --force override recorded in lane history: {events}")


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
    """Atomic admission, coordinator/mirror counts and gated modes on Herdr."""

    def setUp(self) -> None:
        super().setUp()
        self.config_home = self.base / "config"
        self.config_home.mkdir()
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        self.env.pop(GUARD_ENV, None)
        self.lanes = self.base / "xdg/lane"

    def history(self, lane: str) -> list[dict]:
        done = self.run_tool("history", lane, "--json")
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)

    def add_pane(self, pane: dict) -> None:
        state = json.loads(self.state.read_text())
        state["panes"].append(pane)
        self.state.write_text(json.dumps(state))

    def write_mirror(self, name: str, pane_id: str, coordinator: str = "remote:p1", **extra: object) -> None:
        self.lanes.mkdir(parents=True, exist_ok=True)
        record = {"pane_id": pane_id, "tab_id": "w9:t50", "workspace_id": "w9", "kind": "claude",
                  "cwd": str(self.cwd), "coordinator": coordinator, "coordinator_host": "other-box",
                  "allow": [], "started": time.time(), "generation": f"gen-{name}", **extra}
        (self.lanes / f"{name}.mirror").write_text(json.dumps(record))

    def test_guard_modes_config_and_env_override(self) -> None:
        # 1 live local lane + 1 live coordinator (w1:p1) = 2. Against budget 2, local count (1) < 2,
        # while expanded count (2) >= 2: governed by [guards] lane_admission / MUX_GUARD_LANE_ADMISSION.
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="5")
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertNotIn(GUARD_KEY, json.dumps(self.history("lane-1")).lower())
        self.assertNotIn("force", json.dumps(self.history("lane-1")).lower())

        # Default (no config.toml, no env -> warn): proceeds, prints one warning line, records in history.
        warned = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", FAKE_BUDGET="2")
        self.assertEqual(warned.returncode, 0, warned.stdout + warned.stderr)
        assert_guard_warn_output(self, warned.stdout, warned.stderr)
        assert_history_records_guard_warn(self, self.history("lane-2"))

        # Config `enforce`: 2 lanes + 1 coord = 3 >= budget 3 -> refused, naming --force, creating nothing.
        write_guard_config(self.config_home, "enforce")
        before_panes = len(self.panes())
        refused = self.run_tool("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd),
                                "--share-cwd", FAKE_BUDGET="3")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertEqual(len(self.panes()), before_panes)
        self.assertFalse((self.lanes / "lane-3.lane").exists())

        # Way through (`--force` under `enforce`): proceeds, reports --force, and records it in lane history.
        forced = self.run_tool("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", "--force", FAKE_BUDGET="3")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("--force", forced.stdout)
        assert_history_records_force(self, self.history("lane-3"))

        # Config `off`: 3 lanes + 1 coord = 4 >= budget 4 -> proceeds silently, no guard warning in history.
        write_guard_config(self.config_home, "off")
        silent = self.run_tool("start", "lane-4", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", FAKE_BUDGET="4")
        self.assertEqual(silent.returncode, 0, silent.stdout + silent.stderr)
        assert_guard_silent(self, silent.stdout, silent.stderr)
        self.assertNotIn(GUARD_KEY, json.dumps(self.history("lane-4")).lower())

        # Per-call env override: config=off overridden by env=enforce -> refuses.
        env_enforce = self.run_tool("start", "lane-5", "--kind", "claude", "--cwd", str(self.cwd),
                                    "--share-cwd", FAKE_BUDGET="5", **{GUARD_ENV: "enforce"})
        self.assertEqual(env_enforce.returncode, 1, env_enforce.stdout + env_enforce.stderr)
        self.assertIn("--force", env_enforce.stderr)
        self.assertFalse((self.lanes / "lane-5.lane").exists())

        # Per-call env override: config=enforce overridden by env=off -> proceeds silently.
        write_guard_config(self.config_home, "enforce")
        env_off = self.run_tool("start", "lane-5", "--kind", "claude", "--cwd", str(self.cwd),
                                "--share-cwd", FAKE_BUDGET="5", **{GUARD_ENV: "off"})
        self.assertEqual(env_off.returncode, 0, env_off.stdout + env_off.stderr)
        assert_guard_silent(self, env_off.stdout, env_off.stderr)

        # Per-call env override: config=enforce overridden by env=warn -> proceeds with warning + history.
        env_warn = self.run_tool("start", "lane-6", "--kind", "claude", "--cwd", str(self.cwd),
                                 "--share-cwd", FAKE_BUDGET="6", **{GUARD_ENV: "warn"})
        self.assertEqual(env_warn.returncode, 0, env_warn.stdout + env_warn.stderr)
        assert_guard_warn_output(self, env_warn.stdout, env_warn.stderr)
        assert_history_records_guard_warn(self, self.history("lane-6"))

        # Existing guards stay enforced even when `lane_admission = "off"` (local lanes >= budget; load > cores).
        existing_lanes = self.run_tool("start", "lane-ex1", "--kind", "claude", "--cwd", str(self.cwd),
                                       "--share-cwd", FAKE_BUDGET="5", **{GUARD_ENV: "off"})
        self.assertEqual(existing_lanes.returncode, 1, existing_lanes.stdout + existing_lanes.stderr)
        existing_load = self.run_tool("start", "lane-ex2", "--kind", "claude", "--cwd", str(self.cwd),
                                      "--share-cwd", FAKE_BUDGET="20", FAKE_LOAD="9.5", **{GUARD_ENV: "off"})
        self.assertEqual(existing_load.returncode, 1, existing_load.stdout + existing_load.stderr)

        # Fallback to ~/.config/mux/config.toml when XDG_CONFIG_HOME is unset.
        home_cfg = Path(self.env["HOME"]) / ".config"
        write_guard_config(home_cfg, "enforce")
        env_no_xdg = {key: val for key, val in self.env.items() if key != "XDG_CONFIG_HOME"}
        env_no_xdg["FAKE_BUDGET"] = "7"  # 6 lanes + 1 coord = 7 >= 7
        fallback = subprocess.run([sys.executable, str(TOOL), "start", "lane-fb", "--kind", "claude",
                                   "--cwd", str(self.cwd), "--share-cwd"],
                                  env=env_no_xdg, capture_output=True, text=True, timeout=30)
        self.assertEqual(fallback.returncode, 1, fallback.stdout + fallback.stderr)
        self.assertIn("--force", fallback.stderr)

    def test_coordinator_counting_distinct_orphaned_and_zero_lanes(self) -> None:
        # 0 live lanes -> 0 coordinators: budget 1 allows the very first lane even under enforce.
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd),
                              FAKE_BUDGET="1", **{GUARD_ENV: "enforce"})
        self.assertEqual(first.returncode, 0, first.stderr)

        # 1 live lane + 1 live coordinator (w1:p1) = 2: refused at budget 2, allowed at budget 3.
        refused = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd),
                                "--share-cwd", FAKE_BUDGET="2", **{GUARD_ENV: "enforce"})
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        allowed = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd),
                                "--share-cwd", FAKE_BUDGET="3", **{GUARD_ENV: "enforce"})
        self.assertEqual(allowed.returncode, 0, allowed.stderr)

        # 2 live lanes owned by the SAME coordinator (w1:p1) -> still 1 coordinator (total = 3).
        same_coord_refused = self.run_tool("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd),
                                           "--share-cwd", FAKE_BUDGET="3", **{GUARD_ENV: "enforce"})
        self.assertEqual(same_coord_refused.returncode, 1, same_coord_refused.stdout + same_coord_refused.stderr)

        # Second distinct live coordinator pane (w1:p99) starts a lane -> 3 lanes + 2 coords = 5.
        self.add_pane({"pane_id": "w1:p99", "tab_id": "w1:t99", "workspace_id": "w1", "label": "coordinator-2",
                       "agent_session": {"value": "coord-2-session"}})
        coord2 = self.run_tool("start", "lane-c2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                               FAKE_BUDGET="4", CLAUDE_CODE_SESSION_ID="coord-2-session", **{GUARD_ENV: "enforce"})
        self.assertEqual(coord2.returncode, 0, coord2.stderr)
        two_coords_refused = self.run_tool("start", "lane-4", "--kind", "claude", "--cwd", str(self.cwd),
                                           "--share-cwd", FAKE_BUDGET="5", **{GUARD_ENV: "enforce"})
        self.assertEqual(two_coords_refused.returncode, 1, two_coords_refused.stdout + two_coords_refused.stderr)

        # Orphaned live lane (live pane w1:p60, dead coordinator w1:p404): counts as +1 lane, +0 coordinators (total = 6).
        self.add_pane({"pane_id": "w1:p60", "tab_id": "w1:t60", "workspace_id": "w1", "label": "orphan-1",
                       "agent": "orphan-1", "status": "idle"})
        (self.lanes / "orphan-1.lane").write_text(json.dumps({
            "pane_id": "w1:p60", "tab_id": "w1:t60", "workspace_id": "w1", "kind": "claude", "cwd": str(self.cwd),
            "coordinator": "w1:p404", "coordinator_workspace": "w1", "allow": [], "started": time.time(),
            "generation": "gen-orphan",
        }))
        # Stale lane (dead pane w1:p505, live coordinator w1:p88): counts as +0 lanes, +0 coordinators.
        self.add_pane({"pane_id": "w1:p88", "tab_id": "w1:t88", "workspace_id": "w1", "label": "idle-coord",
                       "agent_session": {"value": "idle-coord-session"}})
        (self.lanes / "stale-1.lane").write_text(json.dumps({
            "pane_id": "w1:p505", "tab_id": "w1:t505", "workspace_id": "w1", "kind": "claude", "cwd": str(self.cwd),
            "coordinator": "w1:p88", "coordinator_workspace": "w1", "allow": [], "started": time.time(),
            "generation": "gen-stale",
        }))
        # Total is now 4 live lanes + 2 live coordinators = 6 (neither dead coordinator nor stale lane's coordinator counts).
        at_six = self.run_tool("start", "lane-at6", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", FAKE_BUDGET="6", **{GUARD_ENV: "enforce"})
        self.assertEqual(at_six.returncode, 1, at_six.stdout + at_six.stderr)
        at_seven = self.run_tool("start", "lane-at7", "--kind", "claude", "--cwd", str(self.cwd),
                                 "--share-cwd", FAKE_BUDGET="7", **{GUARD_ENV: "enforce"})
        self.assertEqual(at_seven.returncode, 0, at_seven.stderr)
        assert_breakdown_text(self, at_seven.stdout, lanes=4, coordinators=2, mirrors=0)

    def test_mirrored_lanes_live_vs_stale_and_start_message_breakdown(self) -> None:
        # 1 live local lane (coord w1:p1) + 1 live mirror (pane w1:p50) + 1 stale mirror (dead pane w1:p51) = 3 live.
        self.assertEqual(self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd),
                                       FAKE_BUDGET="5").returncode, 0)
        self.add_pane({"pane_id": "w1:p50", "tab_id": "w1:t50", "workspace_id": "w1", "label": "mir-live",
                       "agent": "mir-live", "status": "idle"})
        self.write_mirror("mir-live", "w1:p50")
        self.write_mirror("mir-stale", "w1:p51")

        # Under enforce: total 3 reaches budget 3 -> refused.
        refused = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd),
                                "--share-cwd", FAKE_BUDGET="3", **{GUARD_ENV: "enforce"})
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertFalse((self.lanes / "lane-2.lane").exists())

        # Under default warn: total 3 reaches budget 3 -> warns and proceeds, recording in history.
        warned = self.run_tool("start", "lane-warn", "--kind", "claude", "--cwd", str(self.cwd),
                               "--share-cwd", FAKE_BUDGET="3")
        self.assertEqual(warned.returncode, 0, warned.stdout + warned.stderr)
        assert_guard_warn_output(self, warned.stdout, warned.stderr)
        assert_history_records_guard_warn(self, self.history("lane-warn"))

        # Under enforce with budget 5 (now 2 local lanes + 1 coord + 1 mirror = 4 < 5): succeeds and prints breakdown.
        admitted = self.run_tool("start", "lane-ok", "--kind", "claude", "--cwd", str(self.cwd),
                                 "--share-cwd", FAKE_BUDGET="5", **{GUARD_ENV: "enforce"})
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_breakdown_text(self, admitted.stdout, lanes=2, coordinators=1, mirrors=1)

    def test_herdr_counts_cross_backend_rex_lanes_coordinators_and_mirrors(self) -> None:
        # A live Rex lane (+ its live Rex coordinator) and a live Rex mirror count when starting on Herdr.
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
        (self.lanes / "rex-l1.lane").write_text(json.dumps({
            "pane_id": "block:01-lane", "tab_id": "window:01", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.cwd), "coordinator": CALLER, "backend": "rex",
            "allow": [], "started": now, "generation": "gen-rexl1",
        }))
        (self.lanes / "rex-m1.mirror").write_text(json.dumps({
            "pane_id": "block:02-mir", "tab_id": "window:02", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "block:99-remote", "coordinator_host": "other-box", "backend": "rex",
            "allow": [], "started": now, "generation": "gen-rexm1",
        }))
        rex_env = {"FAKE_REX_STATE": str(rex_state), "LANE_REX": str(self.bin_dir / "rex")}
        # 1 Rex lane + 1 Rex coord + 1 Rex mirror = 3: refused at budget 3 under enforce, allowed at budget 4.
        refused = self.run_tool("start", "herdr-new", "--kind", "claude", "--cwd", str(self.cwd),
                                FAKE_BUDGET="3", **{GUARD_ENV: "enforce"}, **rex_env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        admitted = self.run_tool("start", "herdr-new", "--kind", "claude", "--cwd", str(self.cwd),
                                 FAKE_BUDGET="4", **{GUARD_ENV: "enforce"}, **rex_env)
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_breakdown_text(self, admitted.stdout, lanes=1, coordinators=1, mirrors=1)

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
            self.assertFalse((self.lanes / f"{name}.lane").exists(), f"refused start {name} leaked a record")
        lane_panes = [p["label"] for p in self.panes() if p["label"] in names]
        self.assertEqual(sorted(lane_panes), sorted(admitted))

        # With --force, all N concurrent starts are admitted even above budget.
        force_barrier = self.base / "barrier-force"
        force_names = [f"force-{i}" for i in range(1, 4)]

        def launch_force(name: str) -> subprocess.CompletedProcess[str]:
            return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd", "--force",
                                 FAKE_BUDGET="1", FAKE_TAB_DELAY_S="0.15",
                                 FAKE_BARRIER_DIR=str(force_barrier), FAKE_BARRIER_N=str(len(force_names)),
                                 **{GUARD_ENV: "enforce"})

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(force_names)) as pool:
            forced_results = dict(zip(force_names, pool.map(launch_force, force_names)))
        for name, res in forced_results.items():
            self.assertEqual(res.returncode, 0, f"{name}: {res.stdout}\n{res.stderr}")

    def test_atomic_concurrent_starts_enforced_with_in_flight_coordinator(self) -> None:
        install_concurrency_wrappers(self.bin_dir, "herdr")
        # 0 existing lanes, budget 2, enforce: the first reservation claims 1 in-flight lane + 1 live coordinator = 2,
        # so at most 1 of 3 concurrent starts is admitted.
        barrier = self.base / "barrier-enforce-zero"
        names = [f"enf0-{i}" for i in range(1, 4)]

        def launch(name: str) -> subprocess.CompletedProcess[str]:
            return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                 FAKE_BUDGET="2", FAKE_TAB_DELAY_S="0.25",
                                 FAKE_BARRIER_DIR=str(barrier), FAKE_BARRIER_N=str(len(names)),
                                 **{GUARD_ENV: "enforce"})

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names)) as pool:
            results = dict(zip(names, pool.map(launch, names)))

        admitted = [name for name, res in results.items() if res.returncode == 0]
        refused = [name for name, res in results.items() if res.returncode != 0]
        self.assertEqual(len(admitted), 1, f"expected 1 admitted (1 lane + 1 in-flight coord = budget 2), got {admitted}")
        self.assertEqual(len(refused), 2)
        for name in refused:
            self.assertEqual(results[name].returncode, 1, results[name].stderr)
            self.assertIn("--force", results[name].stderr)
            self.assertFalse((self.lanes / f"{name}.lane").exists())

        # Now 1 live lane + 1 live coord = 2; against budget 3 (K=1 free place), 3 concurrent starts admit exactly 1.
        barrier2 = self.base / "barrier-enforce-one"
        names2 = [f"enf1-{i}" for i in range(1, 4)]

        def launch2(name: str) -> subprocess.CompletedProcess[str]:
            return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                 FAKE_BUDGET="3", FAKE_TAB_DELAY_S="0.25",
                                 FAKE_BARRIER_DIR=str(barrier2), FAKE_BARRIER_N=str(len(names2)),
                                 **{GUARD_ENV: "enforce"})

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names2)) as pool:
            results2 = dict(zip(names2, pool.map(launch2, names2)))

        admitted2 = [name for name, res in results2.items() if res.returncode == 0]
        self.assertEqual(len(admitted2), 1, f"expected 1 admitted against K=1 free place, got {admitted2}")

        # A failed start rolls back its reservation so it does not consume budget afterwards.
        broken = self.run_tool("start", "broken-1", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                               FAKE_BUDGET="4", FAKE_START="broken", **{GUARD_ENV: "enforce"})
        self.assertEqual(broken.returncode, 1)
        self.assertFalse((self.lanes / "broken-1.lane").exists())
        recovered = self.run_tool("start", "after-broken", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                  FAKE_BUDGET="4", **{GUARD_ENV: "enforce"})
        self.assertEqual(recovered.returncode, 0, recovered.stdout + recovered.stderr)


class RexAdmissionTests(LaneRexTestCase):
    """Atomic admission, coordinator/mirror/cross-backend counts and gated modes on Rex."""

    def setUp(self) -> None:
        super().setUp()
        self.config_home = self.tmp / "config"
        self.config_home.mkdir()

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(XDG_CONFIG_HOME=str(self.config_home))
        base.pop(GUARD_ENV, None)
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

    def write_rex_mirror(self, name: str, block_id: str) -> None:
        self.lanes.mkdir(parents=True, exist_ok=True)
        record = {"pane_id": block_id, "tab_id": "window:80", "workspace_id": SESSION, "kind": "claude",
                  "cwd": str(self.cwd), "coordinator": "block:99-remote", "coordinator_host": "other-box",
                  "backend": "rex", "allow": [], "started": time.time(), "generation": f"gen-{name}"}
        (self.lanes / f"{name}.mirror").write_text(json.dumps(record))

    def test_rex_guard_modes_config_env_and_force_way_through(self) -> None:
        self.set_budget(5)
        self.start("lane-1")

        # 1 Rex lane + 1 live coordinator (CALLER) = 2; budget 2 triggers the new gate.
        self.set_budget(2)
        warned = self.lane("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                           FAKE_AGENT_MODE="idle")
        self.assertEqual(warned.returncode, 0, warned.stdout + warned.stderr)
        assert_guard_warn_output(self, warned.stdout, warned.stderr)
        assert_history_records_guard_warn(self, self.history("lane-2"))

        # Config enforce: 2 lanes + 1 coord = 3 >= budget 3 -> refused, no block/record leaked.
        write_guard_config(self.config_home, "enforce")
        self.set_budget(3)
        blocks_before = set(self.rex_state()["blocks"])
        refused = self.lane("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                            FAKE_AGENT_MODE="idle")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertEqual(set(self.rex_state()["blocks"]), blocks_before)
        self.assertFalse((self.lanes / "lane-3.lane").exists())

        # --force way through under enforce: succeeds, reports --force, records in history.
        forced = self.lane("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd", "--force",
                           FAKE_AGENT_MODE="idle")
        self.assertEqual(forced.returncode, 0, forced.stdout + forced.stderr)
        self.assertIn("--force", forced.stdout)
        assert_history_records_force(self, self.history("lane-3"))

        # Config off: 3 lanes + 1 coord = 4 >= budget 4 -> silent.
        write_guard_config(self.config_home, "off")
        self.set_budget(4)
        silent = self.lane("start", "lane-4", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                           FAKE_AGENT_MODE="idle")
        self.assertEqual(silent.returncode, 0, silent.stdout + silent.stderr)
        assert_guard_silent(self, silent.stdout, silent.stderr)
        self.assertNotIn(GUARD_KEY, json.dumps(self.history("lane-4")).lower())

        # Env override: off -> enforce refuses; enforce -> off is silent.
        self.set_budget(5)
        env_refused = self.lane("start", "lane-5", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                                FAKE_AGENT_MODE="idle", **{GUARD_ENV: "enforce"})
        self.assertEqual(env_refused.returncode, 1, env_refused.stdout + env_refused.stderr)
        write_guard_config(self.config_home, "enforce")
        env_silent = self.lane("start", "lane-5", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                               FAKE_AGENT_MODE="idle", **{GUARD_ENV: "off"})
        self.assertEqual(env_silent.returncode, 0, env_silent.stdout + env_silent.stderr)
        assert_guard_silent(self, env_silent.stdout, env_silent.stderr)

        # Existing local-lanes guard still refuses even with lane_admission=off.
        self.set_budget(5)  # 5 local live lanes already exist
        existing = self.lane("start", "lane-ex", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                             FAKE_AGENT_MODE="idle", **{GUARD_ENV: "off"})
        self.assertEqual(existing.returncode, 1, existing.stdout + existing.stderr)

    def test_rex_coordinators_mirrors_cross_backend_and_breakdown(self) -> None:
        # 1 live Rex lane (coord CALLER) + 1 live Herdr lane (coord HERDR_COORDINATOR)
        # + 1 live Rex mirror + 1 stale Rex mirror + 1 live Herdr mirror = 2 lanes + 2 coords + 2 mirrors = 6.
        self.set_budget(10)
        self.start("rex-1")
        herdr = self.with_herdr(coordinator_alive=True, lanes=("herdr-1", "herdr-mir"))
        self.herdr_backend_lane_record("herdr-1", "w1:p2", coordinator=HERDR_COORDINATOR)
        (self.lanes / "herdr-mir.mirror").write_text(json.dumps({
            "pane_id": "w1:p3", "tab_id": "w1:t3", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "w9:p9", "coordinator_host": "other-box",
            "allow": [], "started": time.time(), "generation": "gen-hmir",
        }))
        self.add_block("block:80-mir", label="rex-mir")
        self.write_rex_mirror("rex-mir", "block:80-mir")
        self.write_rex_mirror("rex-stale-mir", "block:81-dead")

        self.set_budget(6)
        refused = self.lane("start", "rex-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                            FAKE_AGENT_MODE="idle", **{GUARD_ENV: "enforce"}, **herdr)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertFalse((self.lanes / "rex-2.lane").exists())

        self.set_budget(7)
        admitted = self.lane("start", "rex-2", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                             FAKE_AGENT_MODE="idle", **{GUARD_ENV: "enforce"}, **herdr)
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_breakdown_text(self, admitted.stdout, lanes=2, coordinators=2, mirrors=2)

    def test_rex_atomic_concurrent_starts(self) -> None:
        install_concurrency_wrappers(self.bin, "rex")
        # Default warn: local lane budget (2) is always enforced atomically -> 2 of 4 admitted.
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
            self.assertFalse((self.lanes / f"{name}.lane").exists())
        blocks = {b["label"] for b in self.rex_state()["blocks"].values() if b["label"] in names}
        self.assertEqual(blocks, set(admitted))

        # Enforce mode: currently 2 live lanes + 1 live coordinator = 3; budget 4 leaves K = 1 free place.
        self.set_budget(4)
        barrier2 = self.tmp / "rex-barrier-enforce"
        names2 = [f"renf-{i}" for i in range(1, 4)]

        def launch2(name: str) -> subprocess.CompletedProcess[str]:
            return self.lane("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd",
                             FAKE_AGENT_MODE="idle", FAKE_WINDOW_DELAY_S="0.25",
                             FAKE_BARRIER_DIR=str(barrier2), FAKE_BARRIER_N=str(len(names2)),
                             **{GUARD_ENV: "enforce"})

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(names2)) as pool:
            results2 = dict(zip(names2, pool.map(launch2, names2)))

        admitted2 = [name for name, res in results2.items() if res.returncode == 0]
        self.assertEqual(len(admitted2), 1, f"expected 1 admitted on Rex against K=1 free place, got {admitted2}")


class RemoteRexAdmissionTests(LaneRexTestCase):
    """Remote `--machine` start on a Rex host counts that host's live lanes, coordinators and mirrors."""

    def setUp(self) -> None:
        super().setUp()
        for name, body in (
            ("ssh", FAKE_REX_SSH),
            ("zsh", FAKE_REX_ZSH),
            ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{HERDR_LANE}" "$@"\n'),
        ):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        self.peer_home = self.tmp / "peer-state"
        self.peer_lanes = self.peer_home / "lane"
        self.peer_dir = self.tmp / "peer"
        self.peer_dir.mkdir()
        self.peer_state = self.tmp / "rex-peer-state.json"
        self.peer_log = self.tmp / "rex-peer-calls.jsonl"
        self.peer_log.touch()
        self.ssh_log = self.tmp / "ssh-calls.log"
        self.peer_state.write_text(json.dumps({
            "session": None, "sessions": [], "prefix": "p", "serial": 0, "windows": [], "pids": [],
            "dir": str(self.peer_dir), "log": str(self.peer_log), "blocks": {},
        }))
        self.config_home = self.tmp / "config"
        self.config_home.mkdir()
        self.heavy_dir = self.tmp / "heavy-dir"
        self.heavy_dir.mkdir()
        self.pinned_heavy = self.tmp / "pinned-real-heavy.py"
        self.pinned_heavy.write_text(PINNED_REAL_HEAVY)
        self.pinned_heavy.chmod(0o755)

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
            LANE_HEAVY_DIR=str(self.heavy_dir),
            LANE_HEAVY_BIN=str(self.pinned_heavy),
        )
        base.pop(GUARD_ENV, None)
        return {**base, **extra}

    def remote_start(self, name: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.lane("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--machine", "box2",
                         FAKE_AGENT_MODE="idle", **env)

    def test_rex_remote_machine_counts_target_lanes_coordinators_and_mirrors(self) -> None:
        # Seed box2 (peer_state + peer_lanes) with:
        # - 1 live local lane (`peer-local`, pane `block:p10`) owned by live coordinator `block:p01` on box2
        # - 1 live mirror (`peer-mir`, pane `block:p20`) started from some other machine (its coordinator is not on box2)
        # - 1 stale mirror (`peer-dead`, pane `block:p99`, not in peer_state)
        # Caller's local machine has 0 records for box2. Target box2 total = 1 lane + 1 coord + 1 mirror = 3.
        with self.edit_state(self.peer_state) as peer:
            peer["blocks"]["block:p01"] = {"window_id": "window:p01", "session": "session:p1", "label": "peer-coord"}
            peer["blocks"]["block:p10"] = {"window_id": "window:p10", "session": "session:p1", "label": "peer-local"}
            peer["blocks"]["block:p20"] = {"window_id": "window:p20", "session": "session:p1", "label": "peer-mir"}
        self.peer_lanes.mkdir(parents=True, exist_ok=True)
        (self.peer_lanes / "peer-local.lane").write_text(json.dumps({
            "pane_id": "block:p10", "tab_id": "window:p10", "workspace_id": "session:p1", "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "block:p01", "backend": "rex",
            "allow": [], "started": time.time(), "generation": "gen-plocal",
        }))
        (self.peer_lanes / "peer-mir.mirror").write_text(json.dumps({
            "pane_id": "block:p20", "tab_id": "window:p20", "workspace_id": "session:p1", "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "block:other-host", "coordinator_host": "third-box", "backend": "rex",
            "allow": [], "started": time.time(), "generation": "gen-pmir",
        }))
        (self.peer_lanes / "peer-dead.mirror").write_text(json.dumps({
            "pane_id": "block:p99", "tab_id": "window:p99", "workspace_id": "session:p1", "kind": "claude",
            "cwd": str(self.cwd), "coordinator": "block:other-host", "coordinator_host": "third-box", "backend": "rex",
            "allow": [], "started": time.time(), "generation": "gen-pdead",
        }))

        # Under enforce with budget 3 on box2: refused naming --force.
        refused = self.remote_start("remote-new", LANE_HEAVY_LANE_BUDGET="3", **{GUARD_ENV: "enforce"})
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertFalse((self.lanes / "remote-new.lane").exists())

        # Under default warn with budget 3: proceeds, prints warning, records in history.
        warned = self.remote_start("remote-warn", LANE_HEAVY_LANE_BUDGET="3")
        self.assertEqual(warned.returncode, 0, warned.stdout + warned.stderr)
        assert_guard_warn_output(self, warned.stdout, warned.stderr)
        assert_history_records_guard_warn(self, lane_events(self.lanes, "remote-warn"))

        # Under enforce with budget 5 (box2 now has 1 local + 1 coord + 2 mirrors = 4 < 5): succeeds and shows breakdown.
        admitted = self.remote_start("remote-ok", LANE_HEAVY_LANE_BUDGET="5", **{GUARD_ENV: "enforce"})
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_breakdown_text(self, admitted.stdout, lanes=1, coordinators=1, mirrors=2)


# Stateful Herdr fake for remote `--machine box2` admission tests: serves `box2`'s live panes from
# FAKE_PEER_PANES_JSON when called on the peer (FAKE_ON_PEER=1 or --machine box2).
REMOTE_HERDR_ADMISSION_FAKE = r"""#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

args = sys.argv[1:]
where = "box2" if os.environ.get("FAKE_ON_PEER") else "local"
if args[:1] == ["--machine"]:
    where, args = args[1], args[2:]
elif args[:1] == ["--session"]:
    args = args[2:]

def out(result):
    print(json.dumps({"result": result}))

def fail(code):
    print(json.dumps({"error": {"code": code}}), file=sys.stderr)
    sys.exit(1)

cmd = " ".join(args[:2])
peer_file = Path(os.environ["FAKE_PEER_PANES_JSON"])

if cmd == "machine list":
    print(json.dumps([{"id": "abc", "label": "box2", "target": "me@box", "enabled": True, "session": "default"}]))
elif cmd == "pane list":
    if where == "local":
        out({"panes": [{"pane_id": "w9:p1", "workspace_id": "w9", "tab_id": "w9:t1", "label": "coordinator"}]})
    else:
        out({"panes": json.loads(peer_file.read_text())})
elif cmd == "workspace list":
    if where == "local":
        out({"workspaces": [{"workspace_id": "w9", "label": "example-repo", "number": 1}]})
    else:
        out({"workspaces": [{"workspace_id": "w1", "label": "example-repo", "number": 1}]})
elif cmd == "tab create":
    panes = json.loads(peer_file.read_text())
    n = len(panes) + 20
    pane = {"pane_id": f"w1:p{n}", "tab_id": f"w1:t{n}", "workspace_id": "w1", "label": None}
    panes.append(pane)
    peer_file.write_text(json.dumps(panes))
    out({"tab": {"tab_id": pane["tab_id"]}, "root_pane": {"pane_id": pane["pane_id"]}})
elif cmd == "pane rename":
    panes = json.loads(peer_file.read_text())
    for p in panes:
        if p["pane_id"] == args[2]:
            p["label"] = args[3]
    peer_file.write_text(json.dumps(panes))
    out({"pane": {}})
elif cmd == "pane run":
    pass
elif cmd == "agent get":
    fail("agent_not_found")
elif cmd == "agent start":
    out({"agent": {"name": args[2], "pane_id": args[args.index("--pane") + 1]}})
elif cmd == "agent read":
    print("  Opus 5.5 · Claude Max")
elif cmd == "session list":
    print(json.dumps({"sessions": [{"name": "default", "default": True, "running": True, "socket_path": "/fake/default.sock"}]}))
else:
    out({})
"""


class RemoteHerdrAdmissionTests(unittest.TestCase):
    """Remote `--machine` start on a Herdr host counts that host's live lanes, coordinators and mirrors."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.bin_dir = self.base / "bin"
        self.bin_dir.mkdir()
        for name, body in (
            ("herdr", REMOTE_HERDR_ADMISSION_FAKE),
            ("ssh", FAKE_SSH),
            ("zsh", FAKE_ZSH),
            ("claude", FAKE_CLAUDE),
            ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{TOOL}" "$@"\n'),
        ):
            (self.bin_dir / name).write_text(body)
            (self.bin_dir / name).chmod(0o755)
        self.state = self.base / "state"
        self.peer_state = self.base / "peer-state"
        self.peer_lanes = self.peer_state / "lane"
        self.peer_lanes.mkdir(parents=True)
        self.config_home = self.base / "config"
        self.config_home.mkdir()
        self.heavy_dir = self.base / "heavy"
        self.heavy_dir.mkdir()
        self.worktree = self.base / "worktree"
        self.worktree.mkdir()
        self.peer_panes = self.base / "peer-panes.json"
        self.peer_panes.write_text(json.dumps([
            {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "peer-coord"},
            {"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "label": "peer-local"},
            {"pane_id": "w1:p3", "tab_id": "w1:t3", "workspace_id": "w1", "label": "peer-mir"},
        ]))
        self.pinned_heavy = self.base / "pinned-real-heavy.py"
        self.pinned_heavy.write_text(PINNED_REAL_HEAVY)
        self.pinned_heavy.chmod(0o755)
        self.env = {
            **os.environ,
            "MUX_BACKEND": "herdr",
            "PATH": system_path(self.bin_dir),
            "HOME": str(self.base / "home"),
            "XDG_STATE_HOME": str(self.state),
            "XDG_CONFIG_HOME": str(self.config_home),
            "FAKE_DIR": str(self.base),
            "FAKE_LOG": str(self.base / "calls.log"),
            "FAKE_PEER_STATE": str(self.peer_state),
            "FAKE_COORD_STATE": str(self.state),
            "FAKE_PEER_PANES_JSON": str(self.peer_panes),
            "HERDR_SOCKET_PATH": str(self.base / "no.sock"),
            "HERDR_PANE_ID": "w9:p1",
            "LANE_HEAVY_DIR": str(self.heavy_dir),
            "LANE_HEAVY_BIN": str(self.pinned_heavy),
        }
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW",
                    GUARD_ENV, "REX_BLOCK", "HERDR_BIN_PATH"):
            self.env.pop(key, None)
        for key in [k for k in self.env if k.startswith("LANE_HEAVY_") and k not in ("LANE_HEAVY_DIR", "LANE_HEAVY_BIN")]:
            del self.env[key]

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def test_herdr_remote_machine_counts_target_lanes_coordinators_and_mirrors(self) -> None:
        # Target box2 has: 1 live local lane + 1 live coordinator + 1 live mirror = 3 (plus 1 stale mirror ignored).
        (self.peer_lanes / "peer-local.lane").write_text(json.dumps({
            "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.worktree), "coordinator": "w1:p1", "coordinator_workspace": "w1",
            "allow": [], "started": time.time(), "generation": "gen-hlocal",
        }))
        (self.peer_lanes / "peer-mir.mirror").write_text(json.dumps({
            "pane_id": "w1:p3", "tab_id": "w1:t3", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.worktree), "coordinator": "w8:p1", "coordinator_host": "third-box",
            "allow": [], "started": time.time(), "generation": "gen-hmir",
        }))
        (self.peer_lanes / "peer-dead.mirror").write_text(json.dumps({
            "pane_id": "w1:p99", "tab_id": "w1:t99", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.worktree), "coordinator": "w8:p1", "coordinator_host": "third-box",
            "allow": [], "started": time.time(), "generation": "gen-hdead",
        }))

        # Under enforce with budget 3 on box2: refused naming --force.
        refused = self.run_tool("start", "hremote-new", "--kind", "claude", "--cwd", str(self.worktree),
                                "--machine", "box2", LANE_HEAVY_LANE_BUDGET="3", **{GUARD_ENV: "enforce"})
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("--force", refused.stderr)
        self.assertFalse((self.state / "lane/hremote-new.lane").exists())

        # Under default warn with budget 3: proceeds, warns, records in history.
        warned = self.run_tool("start", "hremote-warn", "--kind", "claude", "--cwd", str(self.worktree),
                               "--machine", "box2", LANE_HEAVY_LANE_BUDGET="3")
        self.assertEqual(warned.returncode, 0, warned.stdout + warned.stderr)
        assert_guard_warn_output(self, warned.stdout, warned.stderr)
        assert_history_records_guard_warn(self, lane_events(self.state / "lane", "hremote-warn"))

        # Under enforce with budget 5 (box2 now has 1 local + 1 coord + 2 mirrors = 4 < 5): succeeds and shows breakdown.
        admitted = self.run_tool("start", "hremote-ok", "--kind", "claude", "--cwd", str(self.worktree),
                                 "--machine", "box2", LANE_HEAVY_LANE_BUDGET="5", **{GUARD_ENV: "enforce"})
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        assert_breakdown_text(self, admitted.stdout, lanes=1, coordinators=1, mirrors=2)


class LaneHeavyStatusBreakdownTests(unittest.TestCase):
    """Real `lane-heavy status` (text and --json) reports the live lanes, coordinators and mirrors breakdown."""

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

    def test_lane_heavy_status_shows_breakdown_on_herdr(self) -> None:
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
            ("lane-orphan", "w1:p11", "w1:p404"),  # dead coordinator -> 0 coord
            ("lane-dead", "w1:p505", "w1:p1"),     # dead lane -> 0 lane
        ):
            (self.lanes / f"{name}.lane").write_text(json.dumps({
                "pane_id": pane, "tab_id": "w1:t1", "workspace_id": "w1", "kind": "claude",
                "cwd": str(self.tmp), "coordinator": coord, "allow": [], "started": now, "generation": f"g-{name}",
            }))
        for name, pane in (("mir-live", "w1:p20"), ("mir-dead", "w1:p21")):
            (self.lanes / f"{name}.mirror").write_text(json.dumps({
                "pane_id": pane, "tab_id": "w1:t20", "workspace_id": "w1", "kind": "claude",
                "cwd": str(self.tmp), "coordinator": "w9:p9", "coordinator_host": "other",
                "allow": [], "started": now, "generation": f"g-{name}",
            }))

        env = self.base_env(self.bin, FAKE_HERDR_STATE=str(self.herdr_state))
        text_res = self.run_heavy("status", env=env)
        self.assertEqual(text_res.returncode, 0, text_res.stderr)
        assert_breakdown_text(self, text_res.stdout, lanes=4, coordinators=2, mirrors=1)

        json_res = self.run_heavy("status", "--json", env=env)
        self.assertEqual(json_res.returncode, 0, json_res.stderr)
        assert_breakdown_json(self, json.loads(json_res.stdout), lanes=4, coordinators=2, mirrors=1)

    def test_lane_heavy_status_shows_breakdown_on_rex_and_cross_backend(self) -> None:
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
        (self.lanes / "rex-a.lane").write_text(json.dumps({
            "pane_id": "block:01-lane", "tab_id": "window:01", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": CALLER, "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexa",
        }))
        (self.lanes / "rex-dead.lane").write_text(json.dumps({
            "pane_id": "block:99-dead", "tab_id": "window:99", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": CALLER, "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexd",
        }))
        (self.lanes / "rex-mir.mirror").write_text(json.dumps({
            "pane_id": "block:02-mir", "tab_id": "window:02", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": "block:99-remote", "coordinator_host": "other", "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexmir",
        }))
        (self.lanes / "rex-mir-dead.mirror").write_text(json.dumps({
            "pane_id": "block:98-dead", "tab_id": "window:98", "workspace_id": SESSION, "kind": "claude",
            "cwd": str(self.tmp), "coordinator": "block:99-remote", "coordinator_host": "other", "backend": "rex",
            "allow": [], "started": now, "generation": "g-rexmd",
        }))

        rex_env = self.base_env(self.bin, FAKE_REX_STATE=str(self.rex_state), LANE_REX=str(self.bin / "rex"))
        text_res = self.run_heavy("status", env=rex_env)
        self.assertEqual(text_res.returncode, 0, text_res.stderr)
        assert_breakdown_text(self, text_res.stdout, lanes=1, coordinators=1, mirrors=1)
        json_res = self.run_heavy("status", "--json", env=rex_env)
        self.assertEqual(json_res.returncode, 0, json_res.stderr)
        assert_breakdown_json(self, json.loads(json_res.stdout), lanes=1, coordinators=1, mirrors=1)

        # Cross-backend: add a live Herdr lane + live Herdr coordinator alongside Rex -> (2 lanes, 2 coords, 1 mirror).
        write_fakes(self.bin, {"herdr": FAKE_HERDR_JSON})
        self.herdr_state.write_text(json.dumps({
            "panes": [
                {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "hcoord"},
                {"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "label": "hlane"},
            ],
            "agents": [],
            "log": str(self.herdr_log),
        }))
        (self.lanes / "hlane.lane").write_text(json.dumps({
            "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.tmp), "coordinator": "w1:p1", "allow": [], "started": now, "generation": "g-hlane",
        }))
        both_env = self.base_env(self.bin, FAKE_REX_STATE=str(self.rex_state), LANE_REX=str(self.bin / "rex"),
                                 FAKE_HERDR_STATE=str(self.herdr_state))
        both_text = self.run_heavy("status", env=both_env)
        self.assertEqual(both_text.returncode, 0, both_text.stderr)
        assert_breakdown_text(self, both_text.stdout, lanes=2, coordinators=2, mirrors=1)
        both_json = self.run_heavy("status", "--json", env=both_env)
        self.assertEqual(both_json.returncode, 0, both_json.stderr)
        assert_breakdown_json(self, json.loads(both_json.stdout), lanes=2, coordinators=2, mirrors=1)

    def test_lane_heavy_status_empty_state_degrades_gracefully(self) -> None:
        # No records and no multiplexer on PATH: status succeeds with a 0/0/0 breakdown.
        env = self.base_env()
        text_res = self.run_heavy("status", env=env)
        self.assertEqual(text_res.returncode, 0, text_res.stderr)
        assert_breakdown_text(self, text_res.stdout, lanes=0, coordinators=0, mirrors=0)
        json_res = self.run_heavy("status", "--json", env=env)
        self.assertEqual(json_res.returncode, 0, json_res.stderr)
        assert_breakdown_json(self, json.loads(json_res.stdout), lanes=0, coordinators=0, mirrors=0)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
