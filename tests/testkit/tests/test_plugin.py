"""The test kit's environment and pytest plugin: what every test and every process it starts inherits (the hermetic
environment, a temporary HOME, no caller multiplexer or harness variable). Moved with their meaning unchanged from
scripts/test_check_all.py when check_all.py retired (stage 7f, #174): plain pytest with the plugin is the gate."""
from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

from loomatic_testkit.environment import hermetic_env, source_environment


def test_the_hermetic_environment() -> None:
    env = hermetic_env(source_environment({
        "PATH": "/bin", "XDG_CONFIG_HOME": "/home/x/.config", "LANE_HEAVY_DIR": "/shared", "LOOMATIC_LANE": "l"}))
    assert env == {"PATH": "/bin", "PYTHONDONTWRITEBYTECODE": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                   "LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0",
                   "LOOMUX_NOTICE_TTY": "none", "MUX_NOTICE_TTY": "none"}


def test_the_run_points_lane_heavy_at_its_temporary_home() -> None:
    # #234 (stage 13c): no test touches the machine's real heavy slots because the plugin gives the run its own slot
    # directory inside its temporary HOME (no LANE_HEAVY_DIR_REQUIRED refusal), and no caller LANE_HEAVY_* reaches a
    # test: an outer `lane-heavy uv run pytest` exports LANE_HEAVY_SLOT and LANE_HEAVY_THREADS, and a nested
    # lane-heavy would believe it already holds a slot.
    home = os.environ["LOOMATIC_TEST_HOME"]
    assert os.environ.get("LANE_HEAVY_DIR") == str(Path(home) / "lane-heavy")
    assert sorted(key for key in os.environ if key.startswith("LANE_HEAVY_")) == ["LANE_HEAVY_DIR"]
    outer = {"PATH": "/bin", "LANE_HEAVY_SLOT": "1", "LANE_HEAVY_THREADS": "4", "LANE_HEAVY_MAX": "3",
             "LANE_HEAVY_LANE_BUDGET": "9", "LANE_HEAVY_DIR_REQUIRED": "1"}
    assert sorted(key for key in hermetic_env(outer) if key.startswith("LANE_HEAVY_")) == []


def test_hermetic_env_drops_an_inherited_test_constants() -> None:
    # The plugin sets the marker (LOOMATIC_TEST_HOME) that makes LOOMATIC_TEST_CONSTANTS live: a caller's (an outer
    # run's, a shell's) would change module constants across the whole run. Only a test sets its own.
    env = hermetic_env(source_environment({"PATH": "/bin", "LOOMATIC_TEST_CONSTANTS": '{"mux_lane.config.JOB_MIN_S": 0}',
                                           "LOOMATIC_TEST_HOME": "/tmp/outer-run"}))
    assert "LOOMATIC_TEST_CONSTANTS" not in env


def test_hermetic_env_strips_multiplexer_and_harness_variables() -> None:
    # fable-b #10: local hermetic_env drops the same multiplexer and harness overrides as REMOTE_SUITE.
    dirty = {
        "PATH": "/bin",
        "HERDR_ENV": "1",
        "HERDR_SOCKET_PATH": "/tmp/herdr.sock",
        "HERDR_PANE_ID": "w1:p1",
        "REX_BLOCK": "block:01",
        "REX_SESSION": "session:01",
        "REX_SERVER": "box",
        "REX_BIN_DIR": "/opt/rex",
        "REX_APP": "/Applications/Rex.app",
        "LOOMUX_BACKEND": "rex",
        "MUX_BACKEND": "rex",
        "CODEX_HOME": "/real/codex",
        "CLAUDE_CONFIG_DIR": "/real/claude",
        "PI_CODING_AGENT_DIR": "/real/pi",
        "PI_ENGRAM_HOME": "/real/engram",
    }
    cleaned = hermetic_env(source_environment(dirty))
    leaked = {key: cleaned[key] for key in dirty if key != "PATH" and key in cleaned}
    assert leaked == {}, f"hermetic_env leaked caller variables: {leaked}"


def test_conftest_isolates_home_and_strips_caller_mux_and_harness_vars(tmp_path: Path) -> None:
    # fable-b #10: the local pytest gate must not inherit the caller's real HOME or mux/harness variables. Any pytest
    # run of the workspace gets that from the testkit's plugin, loaded by its entry point alone (no -p, no PYTHONPATH).
    caller_home = tmp_path / "real-home"
    caller_home.mkdir()
    uv_cache = tmp_path / "uv-cache"
    uv_cache.mkdir()
    out_file = tmp_path / "observed.json"
    probe_vars = (
        "HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER",
        "REX_BIN_DIR", "REX_APP", "LOOMUX_BACKEND", "MUX_BACKEND", "CODEX_HOME", "CLAUDE_CONFIG_DIR",
        "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME",
    )
    (tmp_path / "test_probe.py").write_text(
        "import json, os\n"
        "from pathlib import Path\n"
        f"PROBE = {probe_vars!r}\n"
        "def test_env():\n"
        "    data = {\n"
        "        'home': os.environ.get('HOME'),\n"
        "        'uv_cache_dir': os.environ.get('UV_CACHE_DIR'),\n"
        "        'leaked': {k: os.environ[k] for k in PROBE if k in os.environ},\n"
        "    }\n"
        f"    Path({str(out_file)!r}).write_text(json.dumps(data))\n"
    )
    cache = tmp_path / "cache"
    caller_env = {
        **os.environ,
        "HOME": str(caller_home),
        "UV_CACHE_DIR": str(uv_cache),
        "HERDR_ENV": "1",
        "HERDR_SOCKET_PATH": "/tmp/herdr.sock",
        "HERDR_PANE_ID": "w1:p1",
        "REX_BLOCK": "block:01",
        "REX_SESSION": "session:01",
        "REX_SERVER": "box",
        "REX_BIN_DIR": "/opt/rex",
        "REX_APP": "/Applications/Rex.app",
        "LOOMUX_BACKEND": "rex",
        "MUX_BACKEND": "rex",
        "CODEX_HOME": str(caller_home / ".codex"),
        "CLAUDE_CONFIG_DIR": str(caller_home / ".claude"),
        "PI_CODING_AGENT_DIR": str(caller_home / ".pi/agent"),
        "PI_ENGRAM_HOME": str(caller_home / ".engram"),
    }
    result = subprocess.run(
        [sys.executable, "-m", "pytest", "-c", os.devnull, "--rootdir", str(tmp_path),
         "-o", f"cache_dir={cache}", "-q", str(tmp_path / "test_probe.py")],
        cwd=tmp_path, env=caller_env, capture_output=True, text=True, check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    observed = json.loads(out_file.read_text())
    assert observed["home"] and observed["home"] != str(caller_home), (
        f"the plugin inherited caller HOME {caller_home!s}"
    )
    assert observed["leaked"] == {}, f"the plugin leaked caller mux/harness vars: {observed['leaked']}"
    assert observed["uv_cache_dir"] == str(uv_cache)
