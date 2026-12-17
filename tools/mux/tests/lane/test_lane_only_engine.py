#!/usr/bin/env python3
"""Black-box tests for PR 3 of #74: `lane` is the only lane engine name.

Covers:
- Forwarding wire (#220): `lane forwarded --interface 2` over SSH, the backend in the envelope, the REMOTE_TOOL
  constant's override, HERDR_LANE_REMOTE_TOOL ignored.
- Target side: an unchosen machine runs a forwarded command with the envelope's backend, a lane's start record
  naming the other backend wins; a retired `lane remote` call is answered with protocol 7 (sync).
- Mux-only machine: only the `mux` component synced (no ~/.local/lib/herdr, no herdr-* in bin) runs
  Rex `lane start`, `lane status`, `lane forwarded` (its interface check), and `lane close`.
- Herdr without `herdr-lane`: MUX_BACKEND=herdr runs `lane start/send/wait/close` without any `herdr-lane`
  on PATH or in ~/.local/bin, and `lane help all` contains no legacy lane or heavy names.
- Env policy: neutral LANE_* and LANE_GUARD_SETTLE_S take effect; HERDR_LANE_* and HERDR_LANEGUARD_SETTLE_S
  alone have no effect; launcher prints no "overrides" note.
- Bootstrap: `herdr/bin/herdr-lane` deleted and removed from manifest/install (an installed copy is removed by hand:
  docs/cleanup.md).
"""
from __future__ import annotations

import contextlib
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
from bootstrap import BootstrapApp, load_manifest
from fake_mux_fixtures import FAKE_AGENT, FAKE_CODEX, FAKE_HERDR_SERVER, FAKE_REX, FAKE_SHELL, write_fakes
from gate_python import system_path
from loomatic_testkit.constants import constants

REPO = Path(__file__).resolve().parents[4]
LANE = REPO / "tools/mux/bin/lane"
MANIFEST = load_manifest(REPO / "installer/manifest.toml")

FAKE_SSH_CAPTURE = r"""#!/usr/bin/env python3
import json, os, sys
argv = sys.argv[1:]
stdin = sys.stdin.readline()  # the forwarded command's envelope line
with open(os.environ["FAKE_SSH_LOG"], "a") as handle:
    handle.write(json.dumps({"argv": argv, "stdin": stdin}) + "\n")
print(os.environ.get("FAKE_SSH_STDOUT", "sentinel-stop"))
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
if args[:2] == ["agent", "get"]:  # no lane of that name here
    print(json.dumps({"error": {"code": "agent_not_found"}}), file=sys.stderr)
    sys.exit(1)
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
        # The panes' shell (conftest's stand-in): a send keys its record to its start time (#234 B5: refused without).
        **({"FAKE_SHELL_PID": os.environ["FAKE_SHELL_PID"]} if os.environ.get("FAKE_SHELL_PID") else {}),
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
# A. Forwarding wire (#220)
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("backend", ("rex", "herdr"))
def test_forwarded_wire_runs_lane_forwarded_with_its_interface_and_backend(backend: str) -> None:
    """A --machine command runs `lane forwarded --interface 2` there, the launcher's backend in its envelope;
    forwarding.REMOTE_TOOL overrides the words that run `lane` there and HERDR_LANE_REMOTE_TOOL is ignored."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        bin_dir = root / "bin"
        write_fakes(bin_dir, {"ssh": FAKE_SSH_CAPTURE, "rex": FAKE_WIRE_REX, "herdr": FAKE_WIRE_HERDR})
        ssh_log = root / "ssh.jsonl"
        base_extra = {"MUX_BACKEND": backend, "FAKE_SSH_LOG": str(ssh_log)}
        if backend == "rex":
            base_extra["REX_BLOCK"] = "block:00"
            base_extra["LANE_REX"] = str(bin_dir / "rex")
        else:
            base_extra["HERDR_PANE_ID"] = "w1:p1"

        def forwarded(**extra: str) -> tuple[list[str], dict]:
            ssh_log.unlink(missing_ok=True)
            try:
                proc = subprocess.run([str(LANE), "start", "demo", "--kind", "claude", "--cwd", "/remote/work",
                                       "--machine", "box2"], env=clean_env(home, bin_dir, **base_extra, **extra),
                                      stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=30)
            except subprocess.TimeoutExpired:
                raise AssertionError("the start wrote no envelope line on the ssh call's stdin") from None
            assert ssh_log.exists(), f"ssh was never called; rc={proc.returncode} stderr={proc.stderr!r}"
            [call] = [json.loads(line) for line in ssh_log.read_text().splitlines() if line.strip()]
            return extract_remote_words(call["argv"]), json.loads(call["stdin"])

        # 1. Default: `lane forwarded --interface 2`, the backend in the envelope, never on the command line.
        words, envelope = forwarded()
        assert words == ["lane", "forwarded", "--interface", "2"], words
        assert envelope["backend"] == backend and envelope["argv"][:2] == ["start", "demo"], envelope
        # 2. forwarding.REMOTE_TOOL overrides the words that run lane there.
        words, _ = forwarded(**constants({"mux_lane.forwarding.REMOTE_TOOL": "/custom/bin/lane-wrapper --flag"}))
        assert words == ["/custom/bin/lane-wrapper", "--flag", "forwarded", "--interface", "2"], words
        # 3. HERDR_LANE_REMOTE_TOOL alone is ignored (hard cutover, no alias).
        words, _ = forwarded(HERDR_LANE_REMOTE_TOOL="/stale/herdr-lane")
        assert words[:2] == ["lane", "forwarded"], f"legacy HERDR_LANE_REMOTE_TOOL was not ignored: {words!r}"


# ---------------------------------------------------------------------------
# B. Target side (#220)
# ---------------------------------------------------------------------------


def run_forwarded(env: dict[str, str], envelope: dict) -> tuple[subprocess.CompletedProcess[str], dict]:
    """`lane forwarded --interface 2` with this envelope on stdin: (the run, its trailer)."""
    proc = subprocess.run([str(LANE), "forwarded", "--interface", "2"],
                          input=json.dumps({"nonce": "0" * 32, **envelope}) + "\n",
                          env=env, capture_output=True, text=True, timeout=30)
    last = proc.stdout.rstrip("\n").split("\n")[-1]  # str.splitlines would also split at the trailer's \x1e
    assert last.startswith("\x1elane-forwarded "), f"no trailer: {proc.stdout!r} {proc.stderr!r}"
    return proc, json.loads(last.removeprefix("\x1elane-forwarded "))


@pytest.mark.parametrize(("record_backend", "envelope_backend", "expected_screen"), (
    ("rex", "herdr", "screen-from-rex\n"),
    ("herdr", "rex", "screen-from-herdr\n"),
))
def test_forwarded_command_on_an_unchosen_machine_drives_a_lane_through_its_records_backend(
    record_backend: str, envelope_backend: str, expected_screen: str,
) -> None:
    """On a machine with no MUX_BACKEND, no session and no mux config.toml, a forwarded command runs with the
    envelope's backend, and a lane's start record naming the other backend wins over it."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        state_lanes = home / ".local/state/lane"
        state_lanes.mkdir(parents=True)
        pane_id = "block:42" if record_backend == "rex" else "w1:p2"
        record = {"lane": "demo", "backend": record_backend, "pane_id": pane_id, "session": "default",
                  "generation": "g1", "coordinator": "w9:p1", "coordinator_machine": "mac"}
        (state_lanes / "demo/.meta").mkdir(parents=True, exist_ok=True)
        (state_lanes / "demo/.meta/lane.json").write_text(json.dumps(record))
        bin_dir = root / "bin"
        write_fakes(bin_dir, {"rex": FAKE_READ_REX, "herdr": FAKE_READ_HERDR, "claude": FAKE_CLAUDE_LOGGED_IN})
        env = clean_env(home, bin_dir, LANE_REX=str(bin_dir / "rex"))
        assert not (home / ".config/mux/config.toml").exists()
        caller = {"machine": "mac", "pane": "w9:p1", "target": "box2"}
        read, trailer = run_forwarded(env, {"argv": ["read", "demo"], "backend": envelope_backend, "caller": caller})
        assert (read.returncode, trailer["code"]) == (0, 0), read.stderr
        assert read.stdout.split("\n")[0] + "\n" == expected_screen, read.stdout


def test_a_retired_remote_call_is_told_to_sync() -> None:
    """`lane remote <op> --protocol 6 ...` (a coordinator from before forwarding) is answered with protocol 7, which
    it does not speak: it stops naming the machine to sync and does nothing here."""
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve() / "home"
        home.mkdir()
        for op in ("version", "preflight", "watch"):
            proc = subprocess.run([str(LANE), "remote", op, "--protocol", "6", "--backend", "rex", "--lane", "x"],
                                  env=clean_env(home), capture_output=True, text=True, timeout=30)
            assert parse_single_json_line(proc) == {"error": "protocol", "protocol": 7}, op
        assert not (home / ".local/state/lane").exists() or not any((home / ".local/state/lane").iterdir())


def test_remote_pause_resume_and_status_are_never_taken_for_the_retired_protocol() -> None:
    """`lane remote pause|resume|status` (pausing.py) share the retired command's name: without `--protocol` they run,
    while a retired call (one of its ops, or `--protocol`) is still answered with protocol 7."""
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve() / "home"
        home.mkdir()
        env = {**clean_env(home), "MUX_BACKEND": "herdr"}

        def lane(*args: str) -> subprocess.CompletedProcess[str]:
            return subprocess.run([str(LANE), "remote", *args], env=env, capture_output=True, text=True, timeout=30)

        assert lane("status", "--json").stdout.strip() == "null"
        paused = lane("pause", "cutover")
        assert paused.returncode == 0, paused.stderr
        assert json.loads(lane("status", "--json").stdout)["reason"] == "cutover"
        for retired in (("status", "--protocol", "6"), ("status-batch", "--protocol", "6"), ("version",)):
            assert parse_single_json_line(lane(*retired)) == {"error": "protocol", "protocol": 7}, retired
        assert lane("resume").returncode == 0
        assert lane("status", "--json").stdout.strip() == "null"
        wrong = lane("pase")
        assert wrong.returncode == 2 and "invalid choice: 'pase'" in wrong.stderr, wrong.stderr


# ---------------------------------------------------------------------------
# C. Mux-only machine (Rex) and Herdr without herdr-lane
# ---------------------------------------------------------------------------


def test_mux_only_machine_runs_rex_lane_start_status_and_forwarded() -> None:
    """A Rex-only machine with only the `mux` component synced (no ~/.local/lib/herdr, no herdr-* in bin)
    runs `lane start`, `lane status`, `lane forwarded` (its interface check) and `lane close`."""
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
            **constants({"mux_lane.backend_rex.QUIET_READY_S": 0.5, "mux_lane.backend_rex.PASTE_SETTLE_S": 0.05,
                         "mux_lane.api.HEAVY_BIN": str(heavy)}),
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

        # The lane a forwarded command reaches there (#220): it names its interface to a caller with another one.
        version = subprocess.run([lane_bin, "forwarded", "--interface", "0"], input="",
                                 env=clean_env(home, bin_dir, home / ".local/bin"),
                                 capture_output=True, text=True, timeout=30)
        assert version.returncode == 2, version.stdout + version.stderr
        last = version.stdout.rstrip("\n").split("\n")[-1]
        assert last.startswith("\x1elane-forwarded "), version.stdout + version.stderr
        trailer = json.loads(last.removeprefix("\x1elane-forwarded "))
        assert (trailer["error"], trailer["theirs"]) == ("interface", 2)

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
            **constants({"mux_lane.api.HEAVY_BIN": str(heavy)}),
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

        # 3. HERDR_LANE_REX alone is ignored by `lane status`'s own pane on Rex (`lane whoami` until #234).
        bin_dir = root / "bin"
        write_fakes(bin_dir, {"rex": FAKE_WIRE_REX})
        listed = subprocess.run(
            [str(LANE), "status"],
            env=clean_env(home, bin_dir, MUX_BACKEND="rex", REX_BLOCK="block:00",
                          HERDR_LANE_REX="/nonexistent/stale-rex"),
            capture_output=True, text=True, timeout=30,
        )
        assert listed.returncode == 0, listed.stderr
        own = listed.stdout.splitlines()[:1]
        assert own and own[0].startswith("own pane: block:00"), f"HERDR_LANE_REX affected the own pane: {listed!r}"


def test_laneguard_settle_uses_lane_guard_settle_s_only() -> None:
    """Laneguard settle delay honors LANE_GUARD_SETTLE_S and ignores HERDR_LANEGUARD_SETTLE_S (the lane guard's,
    mux_lane.guard, which the laneguard plugin passes its events to)."""
    from mux_lane import guard as module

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


