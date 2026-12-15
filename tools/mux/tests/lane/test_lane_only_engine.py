#!/usr/bin/env python3
"""Black-box tests for PR 3 of #74: `lane` is the only lane engine name.

Covers:
- Remote wire: `lane remote <op> --protocol 6 --backend rex|herdr`, LANE_REMOTE_TOOL override,
  HERDR_LANE_REMOTE_TOOL ignored, and protocol 5 peer failure naming the machine and "mux component".
- Remote side: unchosen machine runs `lane remote version|preflight|dir|read --protocol 6 --backend ...`,
  mirror record backend wins over `--backend`, and `--protocol 5` returns protocol error JSON for 6.
- Mux-only machine: only the `mux` component synced (no ~/.local/lib/herdr, no herdr-* in bin) runs
  Rex `lane start`, `lane status`, `lane remote version`, and `lane close`.
- Herdr without `herdr-lane`: MUX_BACKEND=herdr runs `lane start/send/wait/close` without any `herdr-lane`
  on PATH or in ~/.local/bin, and `lane help all` contains no legacy lane or heavy names.
- Env policy: neutral LANE_* and LANE_GUARD_SETTLE_S take effect; HERDR_LANE_* and HERDR_LANEGUARD_SETTLE_S
  alone have no effect; launcher prints no "overrides" note.
- Bootstrap & retirement: `herdr/bin/herdr-lane` deleted and removed from manifest/install, fingerprinted in
  `installer/legacy/retired-paths.json`, exact copy retired to backup, edited copy preserved and reported, and
  `--changed-since` deleting `herdr/bin/herdr-lane` selects `mux` and `herdr`.
"""
from __future__ import annotations

import contextlib
import hashlib
import importlib.util
import io
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

import pytest

import fake_rex_hygiene as hygiene
import retired_paths
from bootstrap import BootstrapApp, load_manifest
from fake_mux_fixtures import FAKE_AGENT, FAKE_CODEX, FAKE_HERDR_SERVER, FAKE_REX, FAKE_SHELL, write_fakes
from gate_python import system_path
from history_fixtures import former_blob

REPO = Path(__file__).resolve().parents[4]
LANE = REPO / "tools/mux/bin/lane"
LANEGUARD = REPO / "tools/mux/herdr-plugins/laneguard/laneguard.py"
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
# Permanent main commit right before PR 3 removed herdr/bin/herdr-lane.
BASE_COMMIT = "5d3b1ff"
FORMER_HERDR_LANE_DIGEST = "8925034d89df3875c800070b346128e2cff44dd72e8199d81d4fa4eb1b1526e1"

FAKE_SSH_CAPTURE = r"""#!/usr/bin/env python3
import json, os, sys
argv = sys.argv[1:]
with open(os.environ["FAKE_SSH_LOG"], "a") as handle:
    handle.write(json.dumps(argv) + "\n")
print(os.environ.get("FAKE_SSH_STDOUT", '{"ok": false, "error": "sentinel-stop"}'))
sys.exit(int(os.environ.get("FAKE_SSH_EXIT", "0")))
"""

FAKE_WIRE_REX = r"""#!/usr/bin/env python3
import json, sys
args = [arg for arg in sys.argv[1:] if not arg.startswith("--autostart=")]
if args[:2] == ["hosts", "--json"]:
    print(json.dumps({"hosts": [{"label": "box2", "endpoints": ["ssh://me@box"]}]}))
    sys.exit(0)
if args[:2] == ["whoami", "--json"]:
    print(json.dumps({"block_id": "block:00", "window_id": "window:00", "session_id": "session:01"}))
    sys.exit(0)
if args[:2] == ["block", "inspect"]:
    print(json.dumps({"block": {"block_id": "block:00", "window_id": "window:00", "session_id": "session:01"}}))
    sys.exit(0)
print(json.dumps({}))
"""

FAKE_WIRE_HERDR = r"""#!/usr/bin/env python3
import json, sys
args = sys.argv[1:]
if args[:2] == ["machine", "list"]:
    print(json.dumps([{"id": "m1", "label": "box2", "target": "me@box", "enabled": True, "session": "default"}]))
    sys.exit(0)
if args[:2] == ["pane", "list"]:
    print(json.dumps({"result": {"panes": [{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1"}]}}))
    sys.exit(0)
if args[:2] == ["workspace", "list"]:
    print(json.dumps({"result": {"workspaces": [{"workspace_id": "w1", "label": "proj", "number": 1}]}}))
    sys.exit(0)
print(json.dumps({"result": {}}))
"""

FAKE_CLAUDE_LOGGED_IN = r"""#!/bin/sh
if [ "$1" = "auth" ] && [ "$2" = "status" ]; then
  echo '{"loggedIn": true}'
  exit 0
fi
exit 0
"""

FAKE_READ_REX = r"""#!/usr/bin/env python3
import sys
args = [arg for arg in sys.argv[1:] if not arg.startswith("--autostart=")]
if args[:1] == ["capture"]:
    print("screen-from-rex")
    sys.exit(0)
sys.exit(1)
"""

FAKE_READ_HERDR = r"""#!/usr/bin/env python3
import sys
args = sys.argv[1:]
if args[:1] == ["--session"]:
    args = args[2:]
if args[:2] == ["agent", "read"]:
    print("screen-from-herdr")
    sys.exit(0)
sys.exit(1)
"""


def make_app(home: Path, *, repo: Path = REPO, dry_run: bool = False) -> BootstrapApp:
    return BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=dry_run)


def install_components(home: Path, components: tuple[str, ...]) -> tuple[BootstrapApp, str]:
    app = make_app(home)
    output = io.StringIO()
    with patch.object(app.runner, "run"), contextlib.redirect_stdout(output):
        app.apply_install(components=list(components), dependencies=[], skip_dependency_install=True, deps_only=False)
    return app, output.getvalue()


def clean_env(home: Path, *bin_dirs: Path, **extra: str) -> dict[str, str]:
    return {
        "HOME": str(home),
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_STATE_HOME": str(home / ".local/state"),
        "PATH": system_path(*bin_dirs),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "PYTHONDONTWRITEBYTECODE": "1",
        "LANE_AUTO_PRUNE": "0",
        "HERDR_LANE_AUTO_PRUNE": "0",
        **extra,
    }


def extract_remote_words(ssh_argv: list[str]) -> list[str]:
    """Extract the inner command words from `ssh ... <target> "zsh -lc '<command>'"`."""
    outer = shlex.split(ssh_argv[-1])
    assert outer[:2] == ["zsh", "-lc"] and len(outer) == 3, f"unexpected remote wrapper: {ssh_argv[-1]!r}"
    return shlex.split(outer[2])


def option_value(words: list[str], flag: str) -> str | None:
    if flag in words:
        idx = words.index(flag)
        if idx + 1 < len(words):
            return words[idx + 1]
    prefix = f"{flag}="
    for word in words:
        if word.startswith(prefix):
            return word[len(prefix):]
    return None


def parse_single_json_line(proc: subprocess.CompletedProcess[str]) -> dict:
    assert proc.returncode == 0, f"exit {proc.returncode}; stdout={proc.stdout!r}; stderr={proc.stderr!r}"
    lines = [line for line in proc.stdout.splitlines() if line.strip()]
    assert len(lines) == 1, f"expected exactly 1 JSON line on stdout, got {len(lines)}: {proc.stdout!r}"
    data = json.loads(lines[0])
    assert isinstance(data, dict), f"expected JSON object, got {data!r}"
    return data


# ---------------------------------------------------------------------------
# A. Remote wire (PR 3)
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("backend", ("rex", "herdr"))
def test_remote_wire_uses_lane_protocol_6_and_backend(backend: str) -> None:
    """Coordinator remote calls run `lane remote <op> --protocol 6 --backend <b>`; LANE_REMOTE_TOOL overrides
    and HERDR_LANE_REMOTE_TOOL is ignored."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        bin_dir = root / "bin"
        write_fakes(bin_dir, {
            "ssh": FAKE_SSH_CAPTURE,
            "rex": FAKE_WIRE_REX,
            "herdr": FAKE_WIRE_HERDR,
        })
        ssh_log = root / "ssh.jsonl"
        base_extra = {"MUX_BACKEND": backend, "FAKE_SSH_LOG": str(ssh_log)}
        if backend == "rex":
            base_extra["REX_BLOCK"] = "block:00"
            base_extra["LANE_REX"] = str(bin_dir / "rex")
        else:
            base_extra["HERDR_PANE_ID"] = "w1:p1"

        # 1. Default remote tool word is `lane`, protocol 6, --backend <backend>.
        env = clean_env(home, bin_dir, **base_extra)
        proc = subprocess.run([str(LANE), "start", "demo", "--kind", "claude", "--cwd", "/remote/work",
                               "--machine", "box2"], env=env, capture_output=True, text=True, timeout=30)
        assert ssh_log.exists(), f"ssh was never called; rc={proc.returncode} stderr={proc.stderr!r}"
        calls = [json.loads(line) for line in ssh_log.read_text().splitlines() if line.strip()]
        assert calls, "expected at least one ssh call"
        for argv in calls:
            words = extract_remote_words(argv)
            assert words[:2] == ["lane", "remote"], f"expected `lane remote ...`, got {words!r}"
            assert "herdr-lane" not in words, f"legacy herdr-lane on wire: {words!r}"
            assert option_value(words, "--protocol") == "6", f"expected --protocol 6, got {words!r}"
            assert option_value(words, "--backend") == backend, f"expected --backend {backend}, got {words!r}"

        # 2. LANE_REMOTE_TOOL overrides the remote tool words.
        ssh_log.unlink()
        env_override = clean_env(home, bin_dir, LANE_REMOTE_TOOL="/custom/bin/lane-wrapper --flag", **base_extra)
        subprocess.run([str(LANE), "start", "demo", "--kind", "claude", "--cwd", "/remote/work",
                        "--machine", "box2"], env=env_override, capture_output=True, text=True, timeout=30)
        calls = [json.loads(line) for line in ssh_log.read_text().splitlines() if line.strip()]
        assert calls, "expected ssh call with LANE_REMOTE_TOOL"
        words = extract_remote_words(calls[0])
        assert words[:3] == ["/custom/bin/lane-wrapper", "--flag", "remote"], f"override not applied: {words!r}"
        assert option_value(words, "--protocol") == "6"
        assert option_value(words, "--backend") == backend

        # 3. HERDR_LANE_REMOTE_TOOL alone is ignored (hard cutover, no alias).
        ssh_log.unlink()
        env_legacy = clean_env(home, bin_dir, HERDR_LANE_REMOTE_TOOL="/stale/herdr-lane", **base_extra)
        subprocess.run([str(LANE), "start", "demo", "--kind", "claude", "--cwd", "/remote/work",
                        "--machine", "box2"], env=env_legacy, capture_output=True, text=True, timeout=30)
        calls = [json.loads(line) for line in ssh_log.read_text().splitlines() if line.strip()]
        assert calls, "expected ssh call with HERDR_LANE_REMOTE_TOOL"
        words = extract_remote_words(calls[0])
        assert words[:2] == ["lane", "remote"], f"legacy HERDR_LANE_REMOTE_TOOL was not ignored: {words!r}"


@pytest.mark.parametrize("backend", ("rex", "herdr"))
def test_remote_protocol_5_peer_fails_naming_machine_and_mux_component(backend: str) -> None:
    """A peer answering protocol 5 fails naming the machine and 'mux component', and does nothing else there."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        bin_dir = root / "bin"
        write_fakes(bin_dir, {
            "ssh": FAKE_SSH_CAPTURE,
            "rex": FAKE_WIRE_REX,
            "herdr": FAKE_WIRE_HERDR,
        })
        ssh_log = root / "ssh.jsonl"
        extra = {
            "MUX_BACKEND": backend,
            "FAKE_SSH_LOG": str(ssh_log),
            "FAKE_SSH_STDOUT": json.dumps({"error": "protocol", "protocol": 5}),
        }
        if backend == "rex":
            extra["REX_BLOCK"] = "block:00"
            extra["LANE_REX"] = str(bin_dir / "rex")
        else:
            extra["HERDR_PANE_ID"] = "w1:p1"

        proc = subprocess.run([str(LANE), "start", "demo", "--kind", "claude", "--cwd", "/remote/work",
                               "--machine", "box2"], env=clean_env(home, bin_dir, **extra),
                              capture_output=True, text=True, timeout=30)
        assert proc.returncode != 0
        combined = (proc.stdout + "\n" + proc.stderr).lower()
        assert "box2" in combined, f"missing machine name in: {combined!r}"
        assert "mux component" in combined, f"missing 'mux component' in: {combined!r}"
        assert "herdr component" not in combined, f"still mentions 'herdr component': {combined!r}"
        calls = [json.loads(line) for line in ssh_log.read_text().splitlines() if line.strip()]
        assert len(calls) == 1, f"expected peer mismatch to stop after 1 ssh call, got {len(calls)}"


# ---------------------------------------------------------------------------
# B. Remote side (PR 3)
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("backend", ("rex", "herdr"))
@pytest.mark.parametrize("op", ("version", "preflight", "dir"))
def test_remote_side_unchosen_machine_accepts_protocol_6_and_backend(op: str, backend: str) -> None:
    """On a home with no MUX_BACKEND, no session and no mux config.toml, `lane remote version|preflight|dir
    --protocol 6 --backend rex|herdr` prints one JSON line and exits 0."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        work = root / "work"
        work.mkdir()
        bin_dir = root / "bin"
        write_fakes(bin_dir, {"claude": FAKE_CLAUDE_LOGGED_IN})
        heavy = root / "heavy"
        heavy.mkdir()
        env = clean_env(home, bin_dir, LANE_HEAVY_DIR=str(heavy))
        assert not (home / ".config/mux/config.toml").exists()

        argv = [str(LANE), "remote", op, "--protocol", "6", "--backend", backend]
        if op == "preflight":
            argv += ["--kind", "claude", "--cwd", str(work)]
        elif op == "dir":
            argv += ["--lane", "demo"]

        proc = subprocess.run(argv, env=env, capture_output=True, text=True, timeout=30)
        data = parse_single_json_line(proc)
        if op == "version":
            assert data.get("protocol") == 6, data
        elif op == "preflight":
            assert data.get("ok") is True and data.get("protocol") == 6, data
        else:
            expected_dir = (home / ".local/state/lane/demo").resolve()
            assert Path(data["dir"]).resolve() == expected_dir, data
            assert not (home / ".local/state/herdr-lane").exists()


@pytest.mark.parametrize(("mirror_backend", "flag_backend", "expected_screen"), (
    ("rex", "herdr", "screen-from-rex\n"),
    ("herdr", "rex", "screen-from-herdr\n"),
))
def test_remote_side_mirror_record_wins_over_backend_flag(
    mirror_backend: str, flag_backend: str, expected_screen: str,
) -> None:
    """On an unchosen machine, a mirror record naming the other backend wins over `--backend`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        state_lanes = home / ".local/state/lane"
        state_lanes.mkdir(parents=True)
        pane_id = "block:42" if mirror_backend == "rex" else "w1:p2"
        mirror = {"lane": "demo", "backend": mirror_backend, "pane_id": pane_id, "session": "default"}
        (state_lanes / "demo.mirror").write_text(json.dumps(mirror))

        bin_dir = root / "bin"
        write_fakes(bin_dir, {"rex": FAKE_READ_REX, "herdr": FAKE_READ_HERDR, "claude": FAKE_CLAUDE_LOGGED_IN})
        env = clean_env(home, bin_dir, LANE_REX=str(bin_dir / "rex"))

        # `dir` still succeeds cleanly when the mirror names the other backend.
        dir_proc = subprocess.run(
            [str(LANE), "remote", "dir", "--protocol", "6", "--backend", flag_backend, "--lane", "demo"],
            env=env, capture_output=True, text=True, timeout=30,
        )
        dir_data = parse_single_json_line(dir_proc)
        assert Path(dir_data["dir"]).resolve() == (state_lanes / "demo").resolve()

        # `read` exercises the active backend and proves the mirror's backend wins over `--backend`.
        read_proc = subprocess.run(
            [str(LANE), "remote", "read", "--protocol", "6", "--backend", flag_backend, "--lane", "demo"],
            env=env, capture_output=True, text=True, timeout=30,
        )
        read_data = parse_single_json_line(read_proc)
        assert read_data.get("text") == expected_screen, read_data


@pytest.mark.parametrize("backend", ("rex", "herdr"))
def test_remote_side_protocol_5_returns_protocol_6_error(backend: str) -> None:
    """`lane remote version --protocol 5 --backend ...` returns protocol error JSON naming protocol 6."""
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve() / "home"
        home.mkdir()
        proc = subprocess.run(
            [str(LANE), "remote", "version", "--protocol", "5", "--backend", backend],
            env=clean_env(home), capture_output=True, text=True, timeout=30,
        )
        data = parse_single_json_line(proc)
        assert data == {"error": "protocol", "protocol": 6}, data


# ---------------------------------------------------------------------------
# C. Mux-only machine (Rex) and Herdr without herdr-lane
# ---------------------------------------------------------------------------


def test_mux_only_machine_runs_rex_lane_start_status_and_remote_version() -> None:
    """A Rex-only machine with only the `mux` component synced (no ~/.local/lib/herdr, no herdr-* in bin)
    runs `lane start`, `lane status`, `lane remote version` and `lane close`."""
    tmp = hygiene.mkdtemp("mux-only-")
    rex_state_file = tmp / "rex-state.json"
    try:
        home = tmp / "home"
        home.mkdir()
        install_components(home, ("mux",))
        assert not (home / ".local/lib/herdr").exists()
        assert list((home / ".local/bin").glob("herdr-*")) == []

        bin_dir = tmp / "bin"
        write_fakes(bin_dir, {"rex": FAKE_REX, "claude": FAKE_AGENT, "ksh": FAKE_SHELL})
        heavy = tmp / "heavy-status.py"
        heavy.write_text("import json\nprint(json.dumps({'load': [0.1], 'cores': 8, 'lane_budget': 6, "
                         "'slots': [], 'max': 2}))\n")
        cwd = tmp / "project"
        cwd.mkdir()
        rex_log = tmp / "rex.jsonl"
        rex_log.touch()
        rex_state_file.write_text(json.dumps({
            "session": "session:01-test", "serial": 0, "windows": [], "pids": [], "dir": str(tmp),
            "log": str(rex_log),
            "blocks": {"block:00-caller": {"window_id": "window:00", "session": "session:01-test", "label": "coord"}},
        }))

        env = clean_env(
            home, bin_dir, home / ".local/bin",
            FAKE_REX_STATE=str(rex_state_file),
            REX_BLOCK="block:00-caller",
            LANE_REX=str(bin_dir / "rex"),
            SHELL=str(bin_dir / "ksh"),
            CLAUDE_CODE_SESSION_ID="coord-session",
            LANE_REX_QUIET_READY_S="0.5",
            LANE_REX_PASTE_SETTLE_S="0.05",
            LANE_HEAVY_BIN=str(heavy),
            HERDR_HEAVY_BIN=str(heavy),
            FAKE_AGENT_MODE="idle",
            **hygiene.env(),
        )
        lane_bin = str(home / ".local/bin/lane")

        started = subprocess.run([lane_bin, "start", "demo", "--kind", "claude", "--cwd", str(cwd)],
                                 env=env, capture_output=True, text=True, timeout=60)
        assert started.returncode == 0, started.stdout + started.stderr

        status = subprocess.run([lane_bin, "status", "--json"], env=env, capture_output=True, text=True, timeout=30)
        assert status.returncode == 0, status.stdout + status.stderr
        rows = json.loads(status.stdout)
        names = [row["lane"] for row in rows] if isinstance(rows, list) else [row["lane"] for row in rows.get("lanes", [])]
        assert "demo" in names, f"demo missing from status: {status.stdout!r}"

        version = subprocess.run([lane_bin, "remote", "version", "--protocol", "6", "--backend", "rex"],
                                 env=clean_env(home, bin_dir, home / ".local/bin"),
                                 capture_output=True, text=True, timeout=30)
        assert parse_single_json_line(version).get("protocol") == 6

        closed = subprocess.run([lane_bin, "close", "demo"], env=env, capture_output=True, text=True, timeout=30)
        assert closed.returncode == 0, closed.stdout + closed.stderr

        assert (home / ".local/state/lane").is_dir()
        assert not (home / ".local/state/herdr-lane").exists()
    finally:
        if rex_state_file.exists():
            for pid in json.loads(rex_state_file.read_text()).get("pids", []):
                hygiene.kill(pid, group=True)
        harnesses = tmp / "harness.pids"
        if harnesses.exists():
            for pid in (int(line) for line in harnesses.read_text().split()):
                hygiene.kill(pid, group=True)
        hygiene.kill_registered(hygiene.registry(), tmp)
        shutil.rmtree(tmp, ignore_errors=True)


def test_herdr_backend_without_herdr_lane_start_send_wait_close_and_help() -> None:
    """With MUX_BACKEND=herdr and no `herdr-lane` on PATH or in ~/.local/bin, `lane start/send/wait/close`
    all work, and `lane help all` contains none of herdr-lane, HERDR_LANE_, herdr-heavy, HERDR_HEAVY_."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        install_components(home, ("mux",))
        assert not (home / ".local/bin/herdr-lane").exists()

        bin_dir = root / "bin"
        write_fakes(bin_dir, {"herdr": FAKE_HERDR_SERVER, "codex": FAKE_CODEX})
        state_file = root / "herdr-state.json"
        state_file.write_text(json.dumps({
            "panes": [{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coord",
                       "agent_session": {}}],
        }))
        heavy = root / "heavy-status.py"
        heavy.write_text("import json\nprint(json.dumps({'load': [0.1], 'cores': 8, 'lane_budget': 6, "
                         "'slots': [], 'max': 2}))\n")
        cwd = root / "project"
        cwd.mkdir()

        env = clean_env(
            home, bin_dir, home / ".local/bin",
            MUX_BACKEND="herdr",
            HERDR_PANE_ID="w1:p1",
            HERDR_SOCKET_PATH=str(root / "no-herdr.sock"),
            FAKE_STATE=str(state_file),
            FAKE_LOG=str(root / "herdr.log"),
            CODEX_HOME=str(root / "codex-home"),
            CLAUDE_CODE_SESSION_ID="coord-session",
            LANE_HEAVY_BIN=str(heavy),
            HERDR_HEAVY_BIN=str(heavy),
        )
        assert shutil.which("herdr-lane", path=env["PATH"]) is None
        lane_bin = str(home / ".local/bin/lane")

        for cmd in (
            [lane_bin, "start", "demo", "--kind", "codex", "--cwd", str(cwd)],
            [lane_bin, "send", "demo", "hello", "--foreground"],
            [lane_bin, "wait", "demo", "--foreground"],
            [lane_bin, "close", "demo"],
        ):
            proc = subprocess.run(cmd, env=env, capture_output=True, text=True, timeout=30)
            assert proc.returncode == 0, f"{cmd} failed: stdout={proc.stdout!r} stderr={proc.stderr!r}"

        assert (home / ".local/state/lane").is_dir()
        assert not (home / ".local/state/herdr-lane").exists()

        for backend_extra in ({"MUX_BACKEND": "herdr"}, {"MUX_BACKEND": "rex"}, {}):
            help_env = clean_env(home, bin_dir, home / ".local/bin", **backend_extra)
            shown = subprocess.run([lane_bin, "help", "all"], env=help_env, capture_output=True, text=True, timeout=30)
            assert shown.returncode == 0, shown.stderr
            for forbidden in ("herdr-lane", "HERDR_LANE_", "herdr-heavy", "HERDR_HEAVY_"):
                assert forbidden not in shown.stdout, (
                    f"{forbidden!r} still appears in `lane help all` ({backend_extra})"
                )


# ---------------------------------------------------------------------------
# D. Env policy (PR 3)
# ---------------------------------------------------------------------------


def test_lane_env_neutral_works_and_herdr_lane_aliases_ignored() -> None:
    """LANE_* takes effect; HERDR_LANE_* alone has no effect; launcher prints no 'overrides' note."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()

        # 1. PRUNE_DAYS via `lane prune --dry-run --help` (default 14).
        neutral = subprocess.run([str(LANE), "prune", "--dry-run", "--help"],
                                 env=clean_env(home, LANE_PRUNE_DAYS="3"),
                                 capture_output=True, text=True, timeout=30)
        assert neutral.returncode == 0, neutral.stderr
        assert "(default 3)" in neutral.stdout, neutral.stdout

        legacy_only = subprocess.run([str(LANE), "prune", "--dry-run", "--help"],
                                     env=clean_env(home, HERDR_LANE_PRUNE_DAYS="1"),
                                     capture_output=True, text=True, timeout=30)
        assert legacy_only.returncode == 0, legacy_only.stderr
        assert "(default 14)" in legacy_only.stdout, f"HERDR_LANE_PRUNE_DAYS was not ignored: {legacy_only.stdout!r}"

        both = subprocess.run([str(LANE), "prune", "--dry-run", "--help"],
                              env=clean_env(home, LANE_PRUNE_DAYS="5", HERDR_LANE_PRUNE_DAYS="1"),
                              capture_output=True, text=True, timeout=30)
        assert both.returncode == 0, both.stderr
        assert "(default 5)" in both.stdout, both.stdout
        assert "overrides" not in both.stderr, f"unexpected overrides note on stderr: {both.stderr!r}"

        # 2. LANE_CALL_S takes effect; HERDR_LANE_CALL_S alone is ignored.
        probe = (
            f"import sys, json; sys.path.insert(0, {str(REPO / 'tools/mux/lib')!r}); "
            "import mux_shared; "
            "print(json.dumps({"
            "'call_s_neutral': mux_shared.call_s_env({'LANE_CALL_S': '12'}), "
            "'call_s_legacy': mux_shared.call_s_env({'HERDR_LANE_CALL_S': '12'}), "
            "'lane_env_neutral': mux_shared.lane_env('ASYNC_OK', env={'LANE_ASYNC_OK': '1'}), "
            "'lane_env_legacy': mux_shared.lane_env('ASYNC_OK', env={'HERDR_LANE_ASYNC_OK': '1'}), "
            "'rex_neutral': mux_shared.lane_env('REX', env={'LANE_REX': '/custom/rex'}), "
            "'rex_legacy': mux_shared.lane_env('REX', env={'HERDR_LANE_REX': '/custom/rex'})"
            "}))"
        )
        res = subprocess.run([sys.executable, "-I", "-B", "-c", probe], env=clean_env(home),
                             capture_output=True, text=True, timeout=30)
        assert res.returncode == 0, res.stderr
        values = json.loads(res.stdout)
        assert values["call_s_neutral"] == "12"
        assert values["call_s_legacy"] is None, f"HERDR_LANE_CALL_S was not ignored: {values}"
        assert values["lane_env_neutral"] == "1"
        assert values["lane_env_legacy"] is None, f"HERDR_LANE_ASYNC_OK was not ignored: {values}"
        assert values["rex_neutral"] == "/custom/rex"
        assert values["rex_legacy"] is None, f"HERDR_LANE_REX was not ignored: {values}"

        # 3. HERDR_LANE_REX alone is ignored by `lane whoami` on Rex.
        bin_dir = root / "bin"
        write_fakes(bin_dir, {"rex": FAKE_WIRE_REX})
        whoami = subprocess.run(
            [str(LANE), "whoami"],
            env=clean_env(home, bin_dir, MUX_BACKEND="rex", REX_BLOCK="block:00",
                          HERDR_LANE_REX="/nonexistent/stale-rex"),
            capture_output=True, text=True, timeout=30,
        )
        assert whoami.returncode == 0, f"HERDR_LANE_REX affected lane whoami: {whoami.stderr!r}"


def test_laneguard_settle_uses_lane_guard_settle_s_only() -> None:
    """Laneguard settle delay honors LANE_GUARD_SETTLE_S and ignores HERDR_LANEGUARD_SETTLE_S."""
    spec = importlib.util.spec_from_file_location("_test_laneguard_settle", LANEGUARD)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)

    with patch.dict(os.environ, {"LANE_GUARD_SETTLE_S": "0.5"}, clear=True):
        assert module.settle_s() == 0.5
    with patch.dict(os.environ, {"HERDR_LANEGUARD_SETTLE_S": "0.5"}, clear=True):
        assert module.settle_s() == 3.0, "HERDR_LANEGUARD_SETTLE_S must be ignored"


# ---------------------------------------------------------------------------
# E. Bootstrap & retirement (PR 3)
# ---------------------------------------------------------------------------


def test_herdr_lane_removed_from_repo_manifest_and_install() -> None:
    """`herdr/bin/herdr-lane` is deleted, removed from `installer/manifest.toml`, and never installed."""
    herdr = MANIFEST["components"]["herdr"]
    assert not (REPO / "herdr/bin/herdr-lane").exists()
    assert "~/.local/bin/herdr-lane" not in herdr.get("targets", [])
    assert "~/.local/bin/herdr-lane" not in herdr.get("backup_targets", [])
    assert not any(
        root.get("target") == "~/.local/bin/herdr-lane" or root.get("source") == "herdr/bin/herdr-lane"
        for root in herdr.get("sync_roots", [])
    )
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_components(home, ("mux", "herdr"))
        assert not (home / ".local/bin/herdr-lane").exists()
        assert (home / ".local/bin/lane").is_file()


def test_retired_paths_manifest_fingerprints_herdr_lane() -> None:
    """`installer/legacy/retired-paths.json` fingerprints `~/.local/bin/herdr-lane` with its pre-PR-3 SHA-256."""
    manifest = retired_paths.load(REPO)
    target = "~/.local/bin/herdr-lane"
    entries = [manifest.get(comp, {}).get(target) for comp in ("mux", "herdr") if target in manifest.get(comp, {})]
    assert entries, f"{target} missing from installer/legacy/retired-paths.json under mux or herdr"
    assert any(FORMER_HERDR_LANE_DIGEST in retired_paths.accepted(entry) for entry in entries), (
        f"{target} does not match pre-PR-3 SHA-256 {FORMER_HERDR_LANE_DIGEST}"
    )


def test_retirement_exact_and_edited_herdr_lane_copies() -> None:
    """Exact installed old `~/.local/bin/herdr-lane` moves to backup; edited copy stays and is reported."""
    former = former_blob(REPO, BASE_COMMIT, "herdr/bin/herdr-lane")
    assert hashlib.sha256(former).hexdigest() == FORMER_HERDR_LANE_DIGEST
    relative = ".local/bin/herdr-lane"

    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        target = home / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(former)
        app, output = install_components(home, ("mux",))
        assert not target.exists(), f"{target} was not retired"
        assert (app.backup_dir / relative).read_bytes() == former
        assert f"Retiring fingerprint-matched path {target}" in output

    edited = former + b"# local edit\n"
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        target = home / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(edited)
        _app, output = install_components(home, ("mux",))
        assert target.exists() and target.read_bytes() == edited, f"edited {target} was not preserved"
        assert f"Preserving modified retired path {target}" in output


def test_changed_since_herdr_lane_deletion_selects_mux_and_herdr() -> None:
    """`--changed-since` with a diff deleting `herdr/bin/herdr-lane` selects `mux` and `herdr`."""
    base_manifest = former_blob(REPO, BASE_COMMIT, "config/bootstrap.toml")
    base_retired = former_blob(REPO, BASE_COMMIT, "config/retired-paths.json")
    base_tool = former_blob(REPO, BASE_COMMIT, "herdr/bin/herdr-lane")

    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        repo = root / "repo"
        home = root / "home"
        repo.mkdir()
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": str(root / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"}

        def git(*args: str) -> str:
            return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *args], cwd=repo, env=git_env,
                                  check=True, capture_output=True, text=True).stdout.strip()

        def write_bytes(rel: str, data: bytes) -> None:
            path = repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)

        git("init", "-q", "-b", "main")
        write_bytes("installer/manifest.toml", base_manifest)
        write_bytes("installer/legacy/retired-paths.json", base_retired)
        write_bytes("herdr/bin/herdr-lane", base_tool)
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        base_ref = git("rev-parse", "HEAD")

        git("rm", "-q", "herdr/bin/herdr-lane")
        write_bytes("installer/manifest.toml", (REPO / "installer/manifest.toml").read_bytes())
        write_bytes("installer/legacy/retired-paths.json", (REPO / "installer/legacy/retired-paths.json").read_bytes())
        git("add", "-A")
        git("commit", "-q", "-m", "delete herdr-lane")

        app = make_app(home, repo=repo, dry_run=True)
        with contextlib.redirect_stdout(io.StringIO()):
            picked = app.components_changed_since(base_ref)
        assert {"mux", "herdr"} <= set(picked), f"picked={picked!r}"
