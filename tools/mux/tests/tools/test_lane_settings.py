"""The lane tools read only the documented LANE_* settings (#234, stage 13c): ten LANE_* and at most three
LANE_HEAVY_*, plus the transitional ones until the mechanism each belongs to retires. Every other bound is a module
constant (mux_shared.constant) that only the test kit's seam changes (no document names the seam nor a former
setting: tests/repo/test_lane_settings_docs.py)."""
from __future__ import annotations

import ast
import importlib.util
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from unittest import mock

import mux_shared
from loomatic_testkit import plugin
from loomatic_testkit.constants import TEST_CONSTANTS, TEST_MARKER, constants

ROOT = Path(__file__).resolve().parents[4]
LIB = ROOT / "tools/mux/lib"
LANEGUARD = ROOT / "tools/mux/herdr-plugins/laneguard/laneguard.py"
RUNNER = LIB / "mux_rex/lane_runner.py"

DOCUMENTED = frozenset({
    "LANE_MAX_DEPTH", "LANE_CALL_S", "LANE_IDLE_GRACE_S", "LANE_PRUNE_DAYS", "LANE_QUOTA_HOURS",
    "LANE_FORWARD_TIMEOUT_S", "LANE_ASYNC_OK", "LANE_FILE_BACKSTOP_S", "LANE_JOB_NOTICE_S", "LANE_GUARD_SETTLE_S",
})
HEAVY = frozenset({"LANE_HEAVY_DIR", "LANE_HEAVY_MAX", "LANE_HEAVY_LANE_BUDGET"})
# Still read until the #234 entry named retires its mechanism; that entry removes the name here.
TRANSITIONAL = {
    "LANE_WATCH_COALESCE_S": "B5", "LANE_FLUSH_TIMEOUT_S": "B5", "LANE_FLUSHER_TIMEOUT_S": "B5",
    "LANE_CODEX_QUEUE_TIMEOUT_S": "B8", "LANE_AUTO_PRUNE": "D2",
    **dict.fromkeys(("LANE_HEAVY_DIR_REQUIRED", "LANE_HEAVY_POLL_S", "LANE_HEAVY_NICE", "LANE_HEAVY_WAIT_MIN",
                     "LANE_HEAVY_CPU_SAMPLE_S", "LANE_HEAVY_MAX_CPU_PCT", "LANE_HEAVY_LOAD_RISE_PCT",
                     "LANE_HEAVY_BIN"), "P2"),
}
# Not settings: what lane-heavy exports to the command it runs (mux_heavy.SLOT_ENV, THREADS_ENV), and the variables
# that locate a multiplexer CLI (mux_shared.SEAMS), like MUX_JOB_REX and MUX_SERVICE_REX do for their tools.
EXPORTED = frozenset({"LANE_HEAVY_SLOT", "LANE_HEAVY_THREADS"})
LOCATORS = frozenset(name for backends in mux_shared.SEAMS.values() for seam in backends.values()
                     for name in seam.cli_env if name.startswith("LANE_"))
NAME = re.compile(r"LANE_[A-Z0-9_]*[A-Z0-9]")
# The readers that take a suffix: mux_shared.lane_env/lane_env_float (LANE_<X>), mux_heavy.heavy_env/env_number/
# bounded_setting (LANE_HEAVY_<X>).
SUFFIX_READERS = {"lane_env": "LANE_", "lane_env_float": "LANE_", "heavy_env": "LANE_HEAVY_",
                  "env_number": "LANE_HEAVY_", "bounded_setting": "LANE_HEAVY_"}


def names_read(path: Path) -> set[str]:
    """The LANE_* names one source file reads: a whole-string constant that is such a name, a suffix one of the
    SUFFIX_READERS takes, or a suffix added to mux_heavy's ENV_PREFIX."""
    tree = ast.parse(path.read_text(), str(path))
    found: set[str] = set()
    consumed: set[int] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Call) and node.args and isinstance(node.args[0], ast.Constant):
            reader = node.func.attr if isinstance(node.func, ast.Attribute) else getattr(node.func, "id", "")
            if reader in SUFFIX_READERS and isinstance(node.args[0].value, str):
                found.add(SUFFIX_READERS[reader] + node.args[0].value)
                consumed.add(id(node.args[0]))
        elif (isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add) and isinstance(node.left, ast.Name)
              and node.left.id == "ENV_PREFIX" and isinstance(node.right, ast.Constant)):
            found.add("LANE_HEAVY_" + str(node.right.value))
            consumed.add(id(node.right))
    for node in ast.walk(tree):
        if (isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in consumed
                and NAME.fullmatch(node.value)):
            found.add(node.value)
    return found


def lane_sources() -> list[Path]:
    return sorted([*LIB.rglob("*.py"), LANEGUARD])


def test_lane_reads_only_the_documented_settings() -> None:
    assert len(DOCUMENTED) <= 10 and len(HEAVY) <= 3
    read: dict[str, list[str]] = {}
    for path in lane_sources():
        for name in names_read(path):
            read.setdefault(name, []).append(str(path.relative_to(ROOT)))
    allowed = DOCUMENTED | HEAVY | set(TRANSITIONAL) | EXPORTED | LOCATORS
    assert {name: where for name, where in read.items() if name not in allowed} == {}
    # Each allowed name is still read: a retired one leaves this list with its mechanism.
    assert sorted(allowed - set(read)) == []
    assert LOCATORS == {"LANE_REX"}


def test_each_setting_is_documented_and_named_in_lane_help() -> None:
    docs = (ROOT / "docs/mux.md").read_text()
    state_help = (LIB / "mux_lane/texts.py").read_text()
    assert sorted(name for name in DOCUMENTED | HEAVY if f"`{name}`" not in docs) == []
    assert sorted(name for name in DOCUMENTED if name not in state_help) == []


def probe(env: dict[str, str]) -> dict[str, float]:
    script = ("import json, sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
              "from mux_lane import config\n"
              "print(json.dumps({'JOB_MIN_S': config.JOB_MIN_S, 'IDLE_GRACE_S': config.IDLE_GRACE_S}))\n")
    base = {key: value for key, value in os.environ.items()
            if key not in (TEST_CONSTANTS, TEST_MARKER, "LANE_JOB_MIN_S", "LANE_IDLE_GRACE_S")}
    done = subprocess.run([sys.executable, "-c", script, str(LIB)], env={**base, **env}, capture_output=True,
                          text=True, timeout=60, check=False)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


def test_a_module_constant_ignores_its_former_setting_and_follows_only_the_test_kits_seam() -> None:
    assert probe({})["JOB_MIN_S"] == 30.0
    assert probe({"LANE_JOB_MIN_S": "7"})["JOB_MIN_S"] == 30.0  # no longer a setting
    seam = constants({"mux_lane.config.JOB_MIN_S": 7})
    assert probe(seam)["JOB_MIN_S"] == 7.0
    assert probe({TEST_CONSTANTS: seam[TEST_CONSTANTS]})["JOB_MIN_S"] == 30.0  # without the test kit's marker
    assert probe({"LANE_IDLE_GRACE_S": "7"})["IDLE_GRACE_S"] == 7.0  # a setting is still read


def test_the_seam_has_the_test_kits_names() -> None:
    assert (mux_shared.TEST_CONSTANTS, mux_shared.TEST_MARKER) == (TEST_CONSTANTS, plugin.TEST_HOME)
    assert TEST_MARKER == plugin.TEST_HOME
    assert os.environ.get(TEST_MARKER)  # the plugin set it for this run


def load(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_the_runner_and_laneguard_read_the_seam_by_hand_alike() -> None:
    runner = load("lane_runner_under_test", RUNNER)
    guard = load("laneguard_under_test", LANEGUARD)
    seam = constants({"mux_rex.lane_runner.START_READY_S": 0.5, "laneguard.LAUNCHER": "/x/lane"})
    with mock.patch.dict(os.environ, seam):
        assert (runner.start_ready_s(), guard.launcher()) == (0.5, "/x/lane")
        os.environ.pop(TEST_MARKER)
        assert (runner.start_ready_s(), guard.launcher()) == (30.0, "")
    with mock.patch.dict(os.environ, {"LANE_START_READY_S": "0.5", "LANE_BIN": "/x/lane"}):
        os.environ.pop(TEST_CONSTANTS, None)
        assert (runner.start_ready_s(), guard.launcher()) == (30.0, "")
