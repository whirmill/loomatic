#!/usr/bin/env python3
"""Black-box tests for PR 4 of #74: neutral service/job/call settings only, no launcher env mapping.

Covers:
- Service knobs (`MUX_SERVICE_*`): `STOP_S`, `FAST_S`, `BACKOFF_MAX_S`, `POLL_S` take effect on both
  backends (`mux-service` on Rex, `mux-service` on Herdr, and `herdr-service` directly with fake `herdr`);
  `HERDR_SERVICE_*` alone has no effect (defaults used).
- Service machine (`MUX_SERVICE_MACHINE`): selects the machine label in hints/records on both backends and
  is forwarded over SSH by `herdr-service --machine`; `HERDR_SERVICE_MACHINE` alone has no effect.
- Job knobs (`MUX_JOB_*`) and `MUX_JOB_HERDR`: `POLL_S`, `STOP_S`, `PRUNE_DONE_H`, `AUTO_PRUNE`, etc. and
  `MUX_JOB_HERDR` take effect on `mux-job` (both backends) and `herdr-job`; `HERDR_JOB_*` and
  `HERDR_JOB_HERDR` alone have no effect.
- Call timeout (`LANE_CALL_S` / `MUX_CALL_S`): neutral names take effect in `mux_shared.call_s_env`,
  and end-to-end `lane status`'s own pane on both Rex and Herdr; `HERDR_CALL_S`
  alone has no effect (default 60 s used). `lane help all` names no legacy env vars.
- Launcher (`mux_dispatch`): passes the environment unchanged to `herdr-service`, `herdr-job`,
  `herdr-layout`, and `lane` — no env-name mapping, no overwriting of `HERDR_*`, no "overrides" note
  printed on stderr, and mapping helpers removed from `mux_dispatch.core`.
"""
from __future__ import annotations

import json
import shlex
import subprocess
import sys
import tempfile
import time
from pathlib import Path

from fake_mux_fixtures import mux_launchers
from gate_python import system_path

REPO = Path(__file__).resolve().parents[4]
MUX_BIN = REPO / "tools/mux/bin"
MUX_LIB = REPO / "tools/mux/lib"
HERDR_BIN = REPO / "tools/mux/bin"
LANE = MUX_BIN / "lane"
MUX_SERVICE = MUX_BIN / "mux-service"
MUX_JOB = MUX_BIN / "mux-job"
MUX_LAYOUT = MUX_BIN / "mux-layout"
HERDR_SERVICE = HERDR_BIN / "herdr-service"
HERDR_JOB = HERDR_BIN / "herdr-job"

FAKE_PS = """#!/bin/sh
[ "$1" = -p ] && [ "$3" = -o ] && [ "$4" = lstart= ] && { printf '%s\\n' "Sun Jan 1 00:00:00 2023"; exit 0; }
[ "$1" = -o ] && [ "$2" = stat=,lstart= ] && { printf '%s\\n' "S Sun Jan 1 00:00:00 2023"; exit 0; }
exit 2
"""

FAKE_SERVICE_REX = """#!/usr/bin/env python3
import json, os, sys

args = sys.argv[1:]
if args[:1] == ["--autostart=false"]:
    args = args[1:]
log_path = os.environ.get("FAKE_REX_LOG")
if log_path:
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(args) + "\\n")

if args[:2] == ["ls", "--json"]:
    print(json.dumps({"sessions": [{"session_id": "s:1", "label": "services"}]}))
elif args[:2] == ["window", "ls"]:
    print(json.dumps({"windows": []}))
elif args[:2] == ["window", "new"]:
    print(json.dumps({"window_id": "w:1", "block_ids": ["b:1"]}))
elif args[:2] == ["block", "inspect"]:
    print(json.dumps({"session_id": "s:1", "block": {"block_id": args[2], "window_id": "w:1"}}))
elif args[:2] == ["block", "call"] and args[-1] == "process":
    busy = os.environ.get("FAKE_REX_IDLE") != "1"
    print(json.dumps({"foreground": [{"pid": 101}] if busy else []}))
elif args[:1] == ["send-key"]:
    print("{}")
elif args[:2] == ["block", "close"]:
    print("{}")
elif args[:1] == ["capture"]:
    print("")
elif args[:2] == ["whoami", "--json"]:
    print(json.dumps({"session_id": "s:1", "block_id": os.environ.get("REX_BLOCK", "b:0")}))
else:
    print(f"fake rex: unexpected {args}", file=sys.stderr)
    sys.exit(2)
"""

FAKE_SERVICE_HERDR = """#!/usr/bin/env python3
import json, os, subprocess, sys
from pathlib import Path

args = sys.argv[1:]
log_path = os.environ.get("FAKE_HERDR_LOG")
if log_path:
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(args) + "\\n")

state_path = Path(os.environ["FAKE_HERDR_STATE"])
state = json.loads(state_path.read_text(encoding="utf-8"))
panes = state["panes"]

def save():
    state_path.write_text(json.dumps(state), encoding="utf-8")

def ok(result):
    print(json.dumps({"result": result}))

if args[:3] == ["machine", "list", "--json"]:
    print(json.dumps([{"label": "box2", "target": "me@box", "enabled": True}]))
elif args[:2] == ["workspace", "list"]:
    ok({"workspaces": [{"workspace_id": "w1", "label": "services"}]})
elif args[:2] == ["pane", "list"]:
    ok({"panes": [{"pane_id": pid, "tab_id": info["tab_id"], "label": info.get("label")}
                  for pid, info in panes.items()]})
elif args[:2] == ["pane", "get"]:
    if args[2] not in panes:
        print(json.dumps({"error": {"code": "pane_not_found"}}))
        sys.exit(1)
    info = panes[args[2]]
    ok({"pane": {"pane_id": args[2], "tab_id": info["tab_id"], "label": info.get("label")}})
elif args[:2] == ["tab", "create"]:
    state["serial"] = state.get("serial", 0) + 1
    n = state["serial"]
    pid, tid = f"w1:p{n}", f"w1:t{n}"
    # The tab's shell: it reads the line `pane run` types and evals it (the runner it execs keeps its PID).
    fifo = state_path.with_name(f"fifo-{os.getpid()}-{n}")
    os.mkfifo(fifo)
    shell = subprocess.Popen(["sh", "-c", 'IFS= read -r line < "$FAKE_FIFO"; eval "$line"'],
                             env={**os.environ, "HERDR_PANE_ID": pid, "FAKE_FIFO": str(fifo)},
                             stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                             start_new_session=True)
    panes[pid] = {"tab_id": tid, "label": None, "busy": False, "shell": shell.pid, "fifo": str(fifo)}
    save()
    ok({"tab": {"tab_id": tid}, "root_pane": {"pane_id": pid}})
elif args[:2] == ["pane", "rename"]:
    panes[args[2]]["label"] = args[3]
    save()
    ok({})
elif args[:2] == ["pane", "run"]:
    panes[args[2]]["busy"] = True
    save()
    if panes[args[2]].get("fifo"):
        with open(panes[args[2]]["fifo"], "w") as typed:
            typed.write(args[3] + "\\n")
    ok({})
elif args[:2] == ["pane", "send-keys"]:
    if os.environ.get("FAKE_HERDR_STUBBORN") != "1":
        panes[args[2]]["busy"] = False
        save()
    ok({})
elif args[:2] == ["pane", "close"]:
    closed = panes.pop(args[2], None)
    save()
    if closed and closed.get("shell"):
        try:
            os.killpg(closed["shell"], 9)
        except (ProcessLookupError, PermissionError):
            pass
    ok({})
elif args[:2] == ["pane", "process-info"]:
    pane = args[args.index("--pane") + 1]
    if pane not in panes:
        print(json.dumps({"error": {"code": "pane_not_found"}}))
        sys.exit(1)
    shell = panes[pane].get("shell", 1001)
    fg = [{"pid": shell}, {"pid": 101}] if panes[pane].get("busy") else [{"pid": shell}]
    ok({"process_info": {"pane_id": pane, "shell_pid": shell, "foreground_processes": fg}})
elif args[:2] == ["pane", "read"]:
    print("fake output")
elif args[:2] == ["notification", "show"]:
    ok({})
else:
    print(f"fake herdr: unexpected {args}", file=sys.stderr)
    sys.exit(2)
"""

FAKE_JOB_HERDR = """#!/usr/bin/env python3
import json, os, sys

args = sys.argv[1:]
marker = os.environ.get("FAKE_HERDR_MARKER")
if marker:
    with open(marker, "a", encoding="utf-8") as handle:
        handle.write(os.path.basename(sys.argv[0]) + "\\n")
log_path = os.environ.get("FAKE_HERDR_LOG")
if log_path:
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(args) + "\\n")

def ok(result):
    print(json.dumps({"id": "cli", "result": result}))

if args[:2] == ["workspace", "list"]:
    ok({"workspaces": [{"workspace_id": "w1", "label": "work"}]})
elif args[:2] == ["pane", "list"]:
    ok({"panes": []})
elif args[:2] == ["pane", "get"]:
    ok({"pane": {"pane_id": args[2], "workspace_id": "w1", "tab_id": "w1:t1", "label": ""}})
elif args[:2] == ["tab", "create"]:
    ok({"tab": {"tab_id": "w1:t2"}, "root_pane": {"pane_id": "w1:p2", "tab_id": "w1:t2"}})
elif args[:2] == ["pane", "rename"]:
    ok({"type": "ok"})
elif args[:2] == ["pane", "process-info"]:
    ok({"process_info": {"pane_id": args[args.index("--pane") + 1], "shell_pid": 2002}})
elif args[:2] == ["pane", "run"]:
    ok({"type": "ok"})
elif args[:2] in (["pane", "close"], ["pane", "report-metadata"], ["notification", "show"]):
    ok({"type": "ok"})
else:
    print(f"fake job herdr: unexpected {args}", file=sys.stderr)
    sys.exit(2)
"""

FAKE_SSH = """#!/bin/sh
for last; do :; done
printf '%s\\n' "$last"
"""

FAKE_ENV_DUMP_TOOL = """#!/usr/bin/env python3
import os, sys

print("tool=" + os.path.basename(sys.argv[0]))
for key in sorted(os.environ):
    if key.startswith(("HERDR_", "MUX_", "LANE_")):
        print(f"env={key}={os.environ[key]}")
"""

FAKE_SLOW_REX = """#!/usr/bin/env python3
import json, os, sys, time

time.sleep(float(os.environ.get("FAKE_SLEEP_S", "0.8")))
args = sys.argv[1:]
if args[:1] == ["--autostart=false"]:
    args = args[1:]
if args[:2] == ["block", "inspect"]:
    print(json.dumps({"session_id": "s:1", "block": {"block_id": args[2], "window_id": "w:1"}}))
    sys.exit(0)
if args[:2] == ["whoami", "--json"]:
    print(json.dumps({"session_id": "s:1", "block_id": os.environ.get("REX_BLOCK", "b:1")}))
    sys.exit(0)
print(f"fake slow rex: unexpected {args}", file=sys.stderr)
sys.exit(2)
"""

FAKE_SLOW_HERDR = """#!/usr/bin/env python3
import json, os, sys, time

time.sleep(float(os.environ.get("FAKE_SLEEP_S", "0.8")))
args = sys.argv[1:]
if args[:2] == ["pane", "list"]:
    print(json.dumps({"result": {"panes": [{"pane_id": "w1:p1", "workspace_id": "w1", "tab_id": "w1:t1"}]}}))
    sys.exit(0)
if args[:2] == ["pane", "get"]:
    print(json.dumps({"result": {"pane": {"pane_id": args[2], "workspace_id": "w1", "tab_id": "w1:t1"}}}))
    sys.exit(0)
print(f"fake slow herdr: unexpected {args}", file=sys.stderr)
sys.exit(2)
"""

FAKE_REX_ENV_DUMP = """#!/usr/bin/env python3
import json, os, sys

dump = os.environ.get("FAKE_ENV_DUMP")
if dump:
    with open(dump, "w", encoding="utf-8") as handle:
        json.dump({k: v for k, v in os.environ.items() if k.startswith(("HERDR_", "MUX_", "LANE_"))}, handle)
args = sys.argv[1:]
if args[:1] == ["--autostart=false"]:
    args = args[1:]
if args[:2] == ["block", "inspect"]:
    print(json.dumps({"session_id": "s:1", "block": {"block_id": args[2], "window_id": "w:1"}}))
    sys.exit(0)
if args[:2] == ["whoami", "--json"]:
    print(json.dumps({"session_id": "s:1", "block_id": os.environ.get("REX_BLOCK", "b:1")}))
    sys.exit(0)
print(f"fake env-dump rex: unexpected {args}", file=sys.stderr)
sys.exit(2)
"""


def write_script(path: Path, body: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(body, encoding="utf-8")
    path.chmod(0o755)
    return path


def clean_env(home: Path, *bin_dirs: Path, **extra: str) -> dict[str, str]:
    return {
        "HOME": str(home),
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_STATE_HOME": str(home / ".local/state"),
        "PATH": system_path(*bin_dirs),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "PYTHONDONTWRITEBYTECODE": "1",
        "MUX_NOTICE_TTY": "none",
        "HERDR_SOCKET_PATH": str(home / "no-herdr.sock"),
        "LANE_AUTO_PRUNE": "0",
        **extra,
    }


def run_probe(code: str, env: dict[str, str]) -> dict:
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env,
                          capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, f"probe failed ({proc.returncode}): stderr={proc.stderr!r} stdout={proc.stdout!r}"
    return json.loads(proc.stdout)


def list_state_column(stdout: str, service_name: str) -> str:
    for line in stdout.splitlines():
        cols = line.split("\t")
        if cols and cols[0] == service_name and len(cols) >= 2:
            return cols[1]
    raise AssertionError(f"service {service_name!r} missing from list output: {stdout!r}")


# ---------------------------------------------------------------------------
# A. Service knobs: MUX_SERVICE_<knob> only on both backends + herdr-service
# ---------------------------------------------------------------------------


def test_service_knobs_stop_s_neutral_only_on_rex() -> None:
    """On Rex, `mux-service` honors `MUX_SERVICE_STOP_S` and ignores `HERDR_SERVICE_STOP_S` alone."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, work = root / "home", root / "bin", root / "work"
        home.mkdir()
        work.mkdir()
        write_script(bin_dir / "rex", FAKE_SERVICE_REX)
        write_script(bin_dir / "ps", FAKE_PS)
        base_env = clean_env(home, bin_dir, MUX_BACKEND="rex")

        state_dir = home / ".local/state/mux-service/rex"
        state_dir.mkdir(parents=True)
        record = {
            "cwd": str(work), "command": ["sleep", "9"], "ready": None, "timeout_s": 60,
            "respawn": 5.0, "session_id": "s:1", "window_id": "w:1", "block_id": "b:1",
            "token": "tok-rex", "started_at": time.time() - 40, "run_started_at": time.time() - 40,
            "health": "up", "stopping_at": time.time() - 35.0,
        }
        (state_dir / "web.json").write_text(json.dumps(record), encoding="utf-8")

        # Neutral STOP_S=1 -> 35 < 31 is False -> "running...".
        neutral_list = subprocess.run([str(MUX_SERVICE), "list"],
                                      env={**base_env, "MUX_SERVICE_STOP_S": "1"},
                                      capture_output=True, text=True, timeout=30)
        assert neutral_list.returncode == 0, neutral_list.stderr
        assert list_state_column(neutral_list.stdout, "web").startswith("running"), neutral_list.stdout

        # Neutral STOP_S=0.1 bounds `stop` on a stubborn block.
        started = time.monotonic()
        stubborn = subprocess.run([str(MUX_SERVICE), "stop", "web"],
                                  env={**base_env, "MUX_SERVICE_STOP_S": "0.1"},
                                  capture_output=True, text=True, timeout=10)
        elapsed = time.monotonic() - started
        assert stubborn.returncode == 1, stubborn.stdout + stubborn.stderr
        assert "still running" in stubborn.stdout, stubborn.stdout
        assert elapsed < 3.0, f"MUX_SERVICE_STOP_S=0.1 took {elapsed:.2f}s"

        # Restore stopping_at = now - 35 s for the legacy-ignored checks.
        (state_dir / "web.json").write_text(json.dumps(record), encoding="utf-8")
        neutral_bad = subprocess.run([str(MUX_SERVICE), "list"],
                                     env={**base_env, "MUX_SERVICE_STOP_S": "bogus"},
                                     capture_output=True, text=True, timeout=30)
        assert "not a number" in neutral_bad.stdout, neutral_bad.stdout

        # Legacy HERDR_SERVICE_STOP_S alone -> default STOP_S=15 -> 35 < 45 -> "stopping".
        legacy_list = subprocess.run([str(MUX_SERVICE), "list"],
                                     env={**base_env, "HERDR_SERVICE_STOP_S": "1"},
                                     capture_output=True, text=True, timeout=30)
        assert legacy_list.returncode == 0, legacy_list.stderr
        assert list_state_column(legacy_list.stdout, "web") == "stopping", (
            f"HERDR_SERVICE_STOP_S alone took effect on Rex instead of default 15 s: {legacy_list.stdout!r}"
        )

        legacy_bad = subprocess.run([str(MUX_SERVICE), "list"],
                                    env={**base_env, "HERDR_SERVICE_STOP_S": "bogus"},
                                    capture_output=True, text=True, timeout=30)
        assert legacy_bad.returncode == 0 and "not a number" not in legacy_bad.stdout, (
            f"HERDR_SERVICE_STOP_S='bogus' was parsed: {legacy_bad.stdout!r} {legacy_bad.stderr!r}"
        )


def test_service_knobs_start_run_and_core_neutral_only_on_rex() -> None:
    """On Rex, `mux-service start`, `run`, and `CORE.knob` honor `MUX_SERVICE_*` and ignore `HERDR_SERVICE_*`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, work = root / "home", root / "bin", root / "work"
        home.mkdir()
        work.mkdir()
        log_path = root / "rex.log"
        write_script(bin_dir / "rex", FAKE_SERVICE_REX)
        write_script(bin_dir / "ps", FAKE_PS)
        base_env = clean_env(home, bin_dir, MUX_BACKEND="rex", FAKE_REX_LOG=str(log_path))
        state_dir = home / ".local/state/mux-service/rex"
        state_dir.mkdir(parents=True)

        # 1. Neutral `start` forwards MUX_SERVICE_* knobs to `rex window new`.
        subprocess.run([str(MUX_SERVICE), "start", "api", "--cwd", str(work), "--timeout-s", "0.05", "--", "true"],
                       env={**base_env, "MUX_SERVICE_STOP_S": "2", "MUX_SERVICE_FAST_S": "12",
                            "MUX_SERVICE_BACKOFF_MAX_S": "45", "MUX_SERVICE_POLL_S": "0.2"},
                       capture_output=True, text=True, timeout=15)
        calls = [json.loads(line) for line in log_path.read_text().splitlines() if line]
        win_new = [c for c in calls if c[:2] == ["window", "new"]]
        assert win_new, f"expected window new call: {calls}"
        for flag in ("MUX_SERVICE_STOP_S=2", "MUX_SERVICE_FAST_S=12",
                     "MUX_SERVICE_BACKOFF_MAX_S=45", "MUX_SERVICE_POLL_S=0.2"):
            assert flag in win_new[-1], f"missing {flag} in window new: {win_new[-1]}"

        # 2. Neutral `run` header reflects MUX_SERVICE_FAST_S & MUX_SERVICE_BACKOFF_MAX_S.
        run_rec = {
            "cwd": str(work), "command": ["sh", "-c", "exit 130"], "ready": None, "timeout_s": 60,
            "respawn": 5.0, "session_id": "s:1", "window_id": "w:1", "block_id": "b:1",
            "token": "tok-run", "started_at": time.time(), "run_started_at": time.time(), "health": "up",
        }
        (state_dir / "hdr.json").write_text(json.dumps(run_rec), encoding="utf-8")
        neutral_run = subprocess.run(
            [str(MUX_SERVICE), "run", "hdr", "--token", "tok-run", "--", "sh", "-c", "exit 130"],
            env={**base_env, "MUX_SERVICE_FAST_S": "12", "MUX_SERVICE_BACKOFF_MAX_S": "45"},
            capture_output=True, text=True, timeout=15,
        )
        assert "doubling up to 45 s while it exits within 12 s" in neutral_run.stdout, neutral_run.stdout

        # 3. Legacy HERDR_SERVICE_* alone has no effect on `start`, `run`, or `CORE.knob`.
        (state_dir / "api.json").unlink(missing_ok=True)
        log_path.write_text("", encoding="utf-8")
        subprocess.run([str(MUX_SERVICE), "start", "api", "--cwd", str(work), "--timeout-s", "0.05", "--", "true"],
                       env={**base_env, "HERDR_SERVICE_STOP_S": "2", "HERDR_SERVICE_FAST_S": "12",
                            "HERDR_SERVICE_BACKOFF_MAX_S": "45", "HERDR_SERVICE_POLL_S": "0.2"},
                       capture_output=True, text=True, timeout=15)
        calls = [json.loads(line) for line in log_path.read_text().splitlines() if line]
        win_new = [c for c in calls if c[:2] == ["window", "new"]]
        assert win_new, f"expected window new call: {calls}"
        for name in ("STOP_S", "FAST_S", "BACKOFF_MAX_S", "POLL_S"):
            assert not any(tok.startswith(f"MUX_SERVICE_{name}=") or tok.startswith(f"HERDR_SERVICE_{name}=")
                           for tok in win_new[-1]), (
                f"HERDR_SERVICE_{name} leaked into window new env: {win_new[-1]}"
            )

        (state_dir / "hdr.json").write_text(json.dumps(run_rec), encoding="utf-8")
        legacy_run = subprocess.run(
            [str(MUX_SERVICE), "run", "hdr", "--token", "tok-run", "--", "sh", "-c", "exit 130"],
            env={**base_env, "HERDR_SERVICE_FAST_S": "12", "HERDR_SERVICE_BACKOFF_MAX_S": "45"},
            capture_output=True, text=True, timeout=15,
        )
        assert "doubling up to 300 s while it exits within 60 s" in legacy_run.stdout, (
            f"HERDR_SERVICE_FAST_S/BACKOFF_MAX_S took effect on Rex: {legacy_run.stdout!r}"
        )

        probe = (
            f"import json, sys; sys.path.insert(0, {str(MUX_LIB)!r}); "
            "from mux_rex import service; "
            "print(json.dumps({k: service.CORE.knob(k) for k in ('STOP_S', 'FAST_S', 'BACKOFF_MAX_S', 'POLL_S')}))"
        )
        got_neutral = run_probe(probe, {**base_env, "MUX_SERVICE_STOP_S": "3", "MUX_SERVICE_FAST_S": "11",
                                        "MUX_SERVICE_BACKOFF_MAX_S": "40", "MUX_SERVICE_POLL_S": "0.25"})
        assert got_neutral == {"STOP_S": 3.0, "FAST_S": 11.0, "BACKOFF_MAX_S": 40.0, "POLL_S": 0.25}
        got_legacy = run_probe(probe, {**base_env, "HERDR_SERVICE_STOP_S": "3", "HERDR_SERVICE_FAST_S": "11",
                                       "HERDR_SERVICE_BACKOFF_MAX_S": "40", "HERDR_SERVICE_POLL_S": "0.25"})
        assert got_legacy == {"STOP_S": 15.0, "FAST_S": 60.0, "BACKOFF_MAX_S": 300.0, "POLL_S": 1.0}, (
            f"HERDR_SERVICE_* affected mux_rex.service knobs: {got_legacy}"
        )


def test_service_knobs_stop_s_neutral_only_on_herdr_and_direct() -> None:
    """On Herdr (`mux-service` with `MUX_BACKEND=herdr` and `herdr-service` directly with fake `herdr`),
    `MUX_SERVICE_STOP_S` takes effect and `HERDR_SERVICE_STOP_S` alone has no effect."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, work = root / "home", root / "bin", root / "work"
        home.mkdir()
        work.mkdir()
        herdr_state_file = root / "herdr-state.json"
        herdr_state_file.write_text(json.dumps({
            "serial": 1,
            "panes": {"w1:p1": {"tab_id": "w1:t1", "label": "svc-web", "busy": True}},
        }), encoding="utf-8")
        write_script(bin_dir / "herdr", FAKE_SERVICE_HERDR)
        write_script(bin_dir / "ps", FAKE_PS)
        base_env = clean_env(home, bin_dir, HERDR_BIN, FAKE_HERDR_STATE=str(herdr_state_file),
                             FAKE_HERDR_STUBBORN="1")

        state_dir = home / ".local/state/herdr-service"
        state_dir.mkdir(parents=True)
        record = {
            "cwd": str(work), "command": ["sleep", "9"], "ready": None, "timeout_s": 60,
            "respawn": 5.0, "workspace_id": "w1", "machine": None,
            "pane_id": "w1:p1", "tab_id": "w1:t1",
            "pane_shell": [1001, "Sun Jan 1 00:00:00 2023"],
            "token": "tok-herdr", "started_at": time.time() - 40, "run_started_at": time.time() - 40,
            "health": "up", "stopping_at": time.time() - 35.0,
        }
        (state_dir / "web.json").write_text(json.dumps(record), encoding="utf-8")

        for label, tool, extra in (
            ("mux-service(herdr)", MUX_SERVICE, {"MUX_BACKEND": "herdr"}),
            ("herdr-service(direct)", HERDR_SERVICE, {}),
        ):
            env = {**base_env, **extra}

            # Neutral STOP_S=1 takes effect and neutral STOP_S=0.1 bounds stubborn `stop`.
            neutral = subprocess.run([str(tool), "list"], env={**env, "MUX_SERVICE_STOP_S": "1"},
                                     capture_output=True, text=True, timeout=30)
            assert neutral.returncode == 0, f"{label}: {neutral.stderr}"
            assert list_state_column(neutral.stdout, "web").startswith("running"), f"{label}: {neutral.stdout!r}"

            started = time.monotonic()
            stubborn = subprocess.run([str(tool), "stop", "web"],
                                      env={**env, "MUX_SERVICE_STOP_S": "0.1"},
                                      capture_output=True, text=True, timeout=10)
            elapsed = time.monotonic() - started
            assert stubborn.returncode == 1, f"{label}: {stubborn.stdout} {stubborn.stderr}"
            assert "still running" in stubborn.stdout, f"{label}: {stubborn.stdout!r}"
            assert elapsed < 3.0, f"{label}: MUX_SERVICE_STOP_S=0.1 took {elapsed:.2f}s"
            (state_dir / "web.json").write_text(json.dumps(record), encoding="utf-8")

            neutral_bad = subprocess.run([str(tool), "list"], env={**env, "MUX_SERVICE_STOP_S": "bogus"},
                                         capture_output=True, text=True, timeout=30)
            assert "not a number" in neutral_bad.stdout, f"{label}: {neutral_bad.stdout!r}"

            # Legacy HERDR_SERVICE_STOP_S alone is ignored (default 15 s -> "stopping").
            legacy = subprocess.run([str(tool), "list"], env={**env, "HERDR_SERVICE_STOP_S": "1"},
                                    capture_output=True, text=True, timeout=30)
            assert legacy.returncode == 0, f"{label}: {legacy.stderr}"
            assert list_state_column(legacy.stdout, "web") == "stopping", (
                f"{label}: HERDR_SERVICE_STOP_S alone took effect instead of default 15 s: {legacy.stdout!r}"
            )

            legacy_bad = subprocess.run([str(tool), "list"], env={**env, "HERDR_SERVICE_STOP_S": "bogus"},
                                        capture_output=True, text=True, timeout=30)
            assert legacy_bad.returncode == 0 and "not a number" not in legacy_bad.stdout, (
                f"{label}: HERDR_SERVICE_STOP_S='bogus' was parsed: {legacy_bad.stdout!r} {legacy_bad.stderr!r}"
            )

            both = subprocess.run([str(tool), "list"],
                                  env={**env, "MUX_SERVICE_STOP_S": "1", "HERDR_SERVICE_STOP_S": "9"},
                                  capture_output=True, text=True, timeout=30)
            assert both.returncode == 0, f"{label}: {both.stderr}"
            assert list_state_column(both.stdout, "web").startswith("running"), f"{label}: {both.stdout!r}"
            assert "overrides" not in both.stderr, f"{label}: unexpected overrides note: {both.stderr!r}"


def test_service_knobs_run_and_core_neutral_only_on_herdr_and_direct() -> None:
    """On Herdr (`mux-service` with `MUX_BACKEND=herdr` and `herdr-service` directly with fake `herdr`),
    `run` and `CORE.knob` honor `MUX_SERVICE_*` and ignore `HERDR_SERVICE_*`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, work = root / "home", root / "bin", root / "work"
        home.mkdir()
        work.mkdir()
        herdr_state_file = root / "herdr-state.json"
        herdr_state_file.write_text(json.dumps({
            "serial": 1,
            "panes": {"w1:p1": {"tab_id": "w1:t1", "label": "svc-web", "busy": True}},
        }), encoding="utf-8")
        write_script(bin_dir / "herdr", FAKE_SERVICE_HERDR)
        write_script(bin_dir / "ps", FAKE_PS)
        base_env = clean_env(home, bin_dir, HERDR_BIN, FAKE_HERDR_STATE=str(herdr_state_file))

        state_dir = home / ".local/state/herdr-service"
        state_dir.mkdir(parents=True)
        record = {
            "cwd": str(work), "command": ["true"], "ready": None, "timeout_s": 60,
            "respawn": 5.0, "workspace_id": "w1", "machine": None,
            "pane_id": "w1:p1", "tab_id": "w1:t1",
            "pane_shell": [1001, "Sun Jan 1 00:00:00 2023"],
            "token": "tok-herdr", "started_at": time.time(), "run_started_at": time.time(), "health": "up",
        }
        (state_dir / "web.json").write_text(json.dumps(record), encoding="utf-8")

        for label, tool, extra in (
            ("mux-service(herdr)", MUX_SERVICE, {"MUX_BACKEND": "herdr"}),
            ("herdr-service(direct)", HERDR_SERVICE, {}),
        ):
            env = {**base_env, **extra}
            neutral_run = subprocess.run([str(tool), "run", "web", "--token", "tok-herdr", "--", "true"],
                                         env={**env, "MUX_SERVICE_FAST_S": "12", "MUX_SERVICE_BACKOFF_MAX_S": "45"},
                                         capture_output=True, text=True, timeout=15)
            assert neutral_run.returncode == 0, f"{label}: {neutral_run.stderr}"
            assert "doubling up to 45 s while it exits within 12 s" in neutral_run.stdout, (
                f"{label}: {neutral_run.stdout!r}"
            )
            legacy_run = subprocess.run([str(tool), "run", "web", "--token", "tok-herdr", "--", "true"],
                                        env={**env, "HERDR_SERVICE_FAST_S": "12", "HERDR_SERVICE_BACKOFF_MAX_S": "45"},
                                        capture_output=True, text=True, timeout=15)
            assert legacy_run.returncode == 0, f"{label}: {legacy_run.stderr}"
            assert "doubling up to 300 s while it exits within 60 s" in legacy_run.stdout, (
                f"{label}: HERDR_SERVICE_FAST_S/BACKOFF_MAX_S took effect: {legacy_run.stdout!r}"
            )

        probe = (
            "import importlib.machinery, importlib.util, json; "
            f"loader = importlib.machinery.SourceFileLoader('hs', {str(HERDR_SERVICE)!r}); "
            "spec = importlib.util.spec_from_loader(loader.name, loader); "
            "mod = importlib.util.module_from_spec(spec); loader.exec_module(mod); "
            "print(json.dumps({k: mod.CORE.knob(k) for k in ('STOP_S', 'FAST_S', 'BACKOFF_MAX_S', 'POLL_S')}))"
        )
        got_neutral = run_probe(probe, {**base_env, "MUX_SERVICE_STOP_S": "3", "MUX_SERVICE_FAST_S": "11",
                                        "MUX_SERVICE_BACKOFF_MAX_S": "40", "MUX_SERVICE_POLL_S": "0.25"})
        assert got_neutral == {"STOP_S": 3.0, "FAST_S": 11.0, "BACKOFF_MAX_S": 40.0, "POLL_S": 0.25}
        got_legacy = run_probe(probe, {**base_env, "HERDR_SERVICE_STOP_S": "3", "HERDR_SERVICE_FAST_S": "11",
                                       "HERDR_SERVICE_BACKOFF_MAX_S": "40", "HERDR_SERVICE_POLL_S": "0.25"})
        assert got_legacy == {"STOP_S": 15.0, "FAST_S": 60.0, "BACKOFF_MAX_S": 300.0, "POLL_S": 1.0}, (
            f"HERDR_SERVICE_* affected herdr-service knobs: {got_legacy}"
        )


def test_service_machine_env_list_and_start_neutral_only() -> None:
    """`MUX_SERVICE_MACHINE` sets the machine in `list` hints and `start` records on both backends;
    `HERDR_SERVICE_MACHINE` alone has no effect."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, work = root / "home", root / "bin", root / "work"
        home.mkdir()
        work.mkdir()
        herdr_state_file = root / "herdr-state.json"
        herdr_state_file.write_text(json.dumps({
            "serial": 1,
            "panes": {"w1:p1": {"tab_id": "w1:t1", "label": "svc-web", "busy": True}},
        }), encoding="utf-8")
        write_script(bin_dir / "rex", FAKE_SERVICE_REX)
        write_script(bin_dir / "herdr", FAKE_SERVICE_HERDR)
        write_script(bin_dir / "ps", FAKE_PS)

        rex_state = home / ".local/state/mux-service/rex"
        rex_state.mkdir(parents=True)
        (rex_state / "web.json").write_text(json.dumps({
            "cwd": str(work), "command": ["sleep", "9"], "ready": None, "timeout_s": 60,
            "respawn": None, "session_id": "s:1", "window_id": "w:1", "block_id": "b:1",
            "token": "tok-r", "started_at": time.time(), "run_started_at": time.time(), "health": "up",
        }), encoding="utf-8")

        herdr_state = home / ".local/state/herdr-service"
        herdr_state.mkdir(parents=True)
        (herdr_state / "web.json").write_text(json.dumps({
            "cwd": str(work), "command": ["sleep", "9"], "ready": None, "timeout_s": 60,
            "respawn": None, "workspace_id": "w1", "machine": None,
            "pane_id": "w1:p1", "tab_id": "w1:t1",
            "pane_shell": [1001, "Sun Jan 1 00:00:00 2023"],
            "token": "tok-h", "started_at": time.time(), "run_started_at": time.time(), "health": "up",
        }), encoding="utf-8")

        base_env = clean_env(home, bin_dir, HERDR_BIN, FAKE_HERDR_STATE=str(herdr_state_file))

        # 1. `herdr-service start` succeeds against fake herdr and honors MUX_SERVICE_MACHINE only.
        herdr_state_file.write_text(json.dumps({"serial": 0, "panes": {}}), encoding="utf-8")
        s_neutral = subprocess.run([str(HERDR_SERVICE), "start", "api", "--cwd", str(work), "--", "sleep", "9"],
                                   env={**base_env, "MUX_SERVICE_MACHINE": "box2"},
                                   capture_output=True, text=True, timeout=30)
        assert s_neutral.returncode == 0, s_neutral.stderr
        assert "--machine box2" in s_neutral.stdout, (
            f"herdr-service start ignored MUX_SERVICE_MACHINE=box2: {s_neutral.stdout!r}"
        )
        assert json.loads((herdr_state / "api.json").read_text())["machine"] == "box2"

        herdr_state_file.write_text(json.dumps({"serial": 0, "panes": {}}), encoding="utf-8")
        (herdr_state / "api.json").unlink()
        s_legacy = subprocess.run([str(HERDR_SERVICE), "start", "api", "--cwd", str(work), "--", "sleep", "9"],
                                  env={**base_env, "HERDR_SERVICE_MACHINE": "box2"},
                                  capture_output=True, text=True, timeout=30)
        assert s_legacy.returncode == 0, s_legacy.stderr
        assert "--machine" not in s_legacy.stdout, f"HERDR_SERVICE_MACHINE leaked into start output: {s_legacy.stdout!r}"
        assert json.loads((herdr_state / "api.json").read_text())["machine"] is None
        (herdr_state / "api.json").unlink()

        # 2. `list` hints honor MUX_SERVICE_MACHINE and ignore HERDR_SERVICE_MACHINE on both backends + direct.
        herdr_state_file.write_text(json.dumps({
            "serial": 1,
            "panes": {"w1:p1": {"tab_id": "w1:t1", "label": "svc-web", "busy": True}},
        }), encoding="utf-8")
        for label, tool, extra in (
            ("mux-service(rex)", MUX_SERVICE, {"MUX_BACKEND": "rex"}),
            ("mux-service(herdr)", MUX_SERVICE, {"MUX_BACKEND": "herdr"}),
            ("herdr-service(direct)", HERDR_SERVICE, {}),
        ):
            env = {**base_env, **extra}
            neutral = subprocess.run([str(tool), "list"], env={**env, "MUX_SERVICE_MACHINE": "box2"},
                                     capture_output=True, text=True, timeout=30)
            assert neutral.returncode == 0, f"{label}: {neutral.stderr}"
            assert "--machine box2" in neutral.stdout, (
                f"{label}: MUX_SERVICE_MACHINE=box2 did not take effect: {neutral.stdout!r}"
            )
            legacy = subprocess.run([str(tool), "list"], env={**env, "HERDR_SERVICE_MACHINE": "box2"},
                                    capture_output=True, text=True, timeout=30)
            assert legacy.returncode == 0, f"{label}: {legacy.stderr}"
            assert "--machine" not in legacy.stdout, (
                f"{label}: HERDR_SERVICE_MACHINE alone took effect: {legacy.stdout!r}"
            )


def test_service_machine_ssh_forwarding_neutral_only() -> None:
    """`--machine <label>` on Herdr forwards `MUX_SERVICE_MACHINE=<label>` over SSH, never `HERDR_SERVICE_MACHINE`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir = root / "home", root / "bin"
        home.mkdir()
        herdr_state_file = root / "herdr-state.json"
        herdr_state_file.write_text(json.dumps({"serial": 0, "panes": {}}), encoding="utf-8")
        write_script(bin_dir / "herdr", FAKE_SERVICE_HERDR)
        write_script(bin_dir / "ssh", FAKE_SSH)
        base_env = clean_env(home, bin_dir, HERDR_BIN, FAKE_HERDR_STATE=str(herdr_state_file))

        for label, tool, extra in (
            ("mux-service(herdr)", MUX_SERVICE, {"MUX_BACKEND": "herdr"}),
            ("herdr-service(direct)", HERDR_SERVICE, {}),
        ):
            forwarded = subprocess.run([str(tool), "list", "--machine", "box2"],
                                       env={**base_env, **extra},
                                       capture_output=True, text=True, timeout=30)
            assert forwarded.returncode == 0, f"{label}: {forwarded.stderr}"
            assert "MUX_SERVICE_MACHINE=box2" in forwarded.stdout, (
                f"{label}: --machine did not forward MUX_SERVICE_MACHINE=box2: {forwarded.stdout!r}"
            )
            assert "HERDR_SERVICE_MACHINE" not in forwarded.stdout, (
                f"{label}: --machine still forwarded HERDR_SERVICE_MACHINE: {forwarded.stdout!r}"
            )


# ---------------------------------------------------------------------------
# B. Job knobs: MUX_JOB_* and MUX_JOB_HERDR only
# ---------------------------------------------------------------------------


def test_job_knobs_run_prune_and_core_neutral_only() -> None:
    """`MUX_JOB_*` takes effect on both backends (`mux-job` and `herdr-job`); `HERDR_JOB_*` alone has no effect."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, work = root / "home", root / "bin", root / "work"
        home.mkdir()
        work.mkdir()
        herdr_log = root / "herdr.log"
        write_script(bin_dir / "herdr", FAKE_JOB_HERDR)
        write_script(bin_dir / "rex", FAKE_SERVICE_REX)
        base_env = clean_env(home, bin_dir, HERDR_BIN, HERDR_PANE_ID="w1:p0", FAKE_HERDR_LOG=str(herdr_log))

        # 1. `run` typed line on Herdr (`mux-job` with MUX_BACKEND=herdr and `herdr-job` directly):
        for label, tool, extra in (
            ("mux-job(herdr)", MUX_JOB, {"MUX_BACKEND": "herdr"}),
            ("herdr-job(direct)", HERDR_JOB, {}),
        ):
            env = {**base_env, **extra}
            herdr_log.write_text("", encoding="utf-8")
            n_run = subprocess.run(
                [str(tool), "run", "neutral-k", "--cwd", str(work), "--", "true"],
                env={**env, "MUX_JOB_POLL_S": "0.25", "MUX_JOB_STOP_S": "2"},
                capture_output=True, text=True, timeout=30,
            )
            assert n_run.returncode == 0, f"{label}: {n_run.stderr}"
            runs = [json.loads(line) for line in herdr_log.read_text().splitlines() if line]
            typed = [c[3] for c in runs if c[:2] == ["pane", "run"]]
            assert typed, f"{label}: missing pane run call: {runs}"
            tokens = shlex.split(typed[-1])
            assert "MUX_JOB_POLL_S=0.25" in tokens, f"{label}: MUX_JOB_POLL_S missing: {tokens}"
            assert "MUX_JOB_STOP_S=2" in tokens, f"{label}: MUX_JOB_STOP_S missing: {tokens}"

            herdr_log.write_text("", encoding="utf-8")
            l_run = subprocess.run(
                [str(tool), "run", "legacy-k", "--cwd", str(work), "--", "true"],
                env={**env, "HERDR_JOB_POLL_S": "0.25", "HERDR_JOB_STOP_S": "2"},
                capture_output=True, text=True, timeout=30,
            )
            assert l_run.returncode == 0, f"{label}: {l_run.stderr}"
            runs = [json.loads(line) for line in herdr_log.read_text().splitlines() if line]
            typed = [c[3] for c in runs if c[:2] == ["pane", "run"]]
            assert typed, f"{label}: missing pane run call: {runs}"
            tokens = shlex.split(typed[-1])
            assert not any(t.startswith(("MUX_JOB_POLL_S=", "MUX_JOB_STOP_S=", "HERDR_JOB_")) for t in tokens), (
                f"{label}: HERDR_JOB_* leaked into runner env: {tokens}"
            )
            for job_file in (home / ".local/state/mux-job/herdr").glob("*.json"):
                job_file.unlink()

        # 2. `PRUNE_DONE_H` numeric knob on Herdr (`mux-job`, `herdr-job`) and Rex (`mux-job`):
        two_hours_ago = time.time() - 2 * 3600.0
        for label, backend_dir, tool, extra in (
            ("mux-job(herdr)", "herdr", MUX_JOB, {"MUX_BACKEND": "herdr"}),
            ("herdr-job(direct)", "herdr", HERDR_JOB, {}),
            ("mux-job(rex)", "rex", MUX_JOB, {"MUX_BACKEND": "rex"}),
        ):
            jdir = home / ".local/state/mux-job" / backend_dir
            jdir.mkdir(parents=True, exist_ok=True)
            (jdir / "recent.json").write_text(json.dumps({
                "name": "recent", "token": "t", "state": "done", "ended_at": two_hours_ago, "summary": "true",
            }), encoding="utf-8")
            env = {**base_env, **extra}
            n_prune = subprocess.run([str(tool), "prune", "--dry-run"],
                                     env={**env, "MUX_JOB_PRUNE_DONE_H": "1"},
                                     capture_output=True, text=True, timeout=30)
            assert n_prune.returncode == 0, f"{label}: {n_prune.stderr}"
            assert "recent:" in n_prune.stdout and "(expired)" in n_prune.stdout, (
                f"{label}: MUX_JOB_PRUNE_DONE_H=1 did not take effect: {n_prune.stdout!r}"
            )
            l_prune = subprocess.run([str(tool), "prune", "--dry-run"],
                                     env={**env, "HERDR_JOB_PRUNE_DONE_H": "1"},
                                     capture_output=True, text=True, timeout=30)
            assert l_prune.returncode == 0, f"{label}: {l_prune.stderr}"
            assert "recent:" not in l_prune.stdout, (
                f"{label}: HERDR_JOB_PRUNE_DONE_H alone took effect: {l_prune.stdout!r}"
            )
            (jdir / "recent.json").unlink()

        # 3. `AUTO_PRUNE` switch on Herdr (`herdr-job` and `mux-job`):
        nine_days_ago = time.time() - 9 * 86400.0
        jdir = home / ".local/state/mux-job/herdr"
        for label, tool, extra in (
            ("mux-job(herdr)", MUX_JOB, {"MUX_BACKEND": "herdr"}),
            ("herdr-job(direct)", HERDR_JOB, {}),
        ):
            env = {**base_env, **extra}
            (jdir / ".pruned").unlink(missing_ok=True)
            (jdir / "stale.json").write_text(json.dumps({
                "name": "stale", "token": "t", "state": "failed", "ended_at": nine_days_ago, "summary": "false",
            }), encoding="utf-8")
            subprocess.run([str(tool), "clean", "nope"], env={**env, "MUX_JOB_AUTO_PRUNE": "0"},
                           capture_output=True, text=True, timeout=30)
            assert (jdir / "stale.json").exists(), f"{label}: MUX_JOB_AUTO_PRUNE=0 did not suppress auto-prune"

            (jdir / ".pruned").unlink(missing_ok=True)
            subprocess.run([str(tool), "clean", "nope"], env={**env, "HERDR_JOB_AUTO_PRUNE": "0"},
                           capture_output=True, text=True, timeout=30)
            assert not (jdir / "stale.json").exists(), (
                f"{label}: HERDR_JOB_AUTO_PRUNE=0 alone suppressed auto-prune instead of being ignored"
            )

        # 4. Exact knob values in both mux_herdr.job.job_core() and mux_rex.job.job_core().
        probe = (
            f"import json, sys; sys.path.insert(0, {str(MUX_LIB)!r}); "
            "from mux_herdr import job as hj; from mux_rex import job as rj; "
            "ks = ('POLL_S', 'STOP_S', 'LOG_MAX_BYTES', 'CLOSE_DELAY_S', 'PRUNE_DONE_H'); "
            "print(json.dumps({'herdr': {k: hj.job_core().knob(k) for k in ks}, "
            "'rex': {k: rj.job_core().knob(k) for k in ks}}))"
        )
        got_neutral = run_probe(probe, {**base_env, "MUX_JOB_POLL_S": "0.25", "MUX_JOB_STOP_S": "3",
                                        "MUX_JOB_LOG_MAX_BYTES": "8192", "MUX_JOB_CLOSE_DELAY_S": "0.1",
                                        "MUX_JOB_PRUNE_DONE_H": "2"})
        expected_custom = {"POLL_S": 0.25, "STOP_S": 3.0, "LOG_MAX_BYTES": 8192.0,
                           "CLOSE_DELAY_S": 0.1, "PRUNE_DONE_H": 2.0}
        assert got_neutral == {"herdr": expected_custom, "rex": expected_custom}

        got_legacy = run_probe(probe, {**base_env, "HERDR_JOB_POLL_S": "0.25", "HERDR_JOB_STOP_S": "3",
                                       "HERDR_JOB_LOG_MAX_BYTES": "8192", "HERDR_JOB_CLOSE_DELAY_S": "0.1",
                                       "HERDR_JOB_PRUNE_DONE_H": "2"})
        expected_defaults = {"POLL_S": 1.0, "STOP_S": 10.0, "LOG_MAX_BYTES": 64.0 * 1024 * 1024,
                             "CLOSE_DELAY_S": 0.5, "PRUNE_DONE_H": 24.0}
        assert got_legacy == {"herdr": expected_defaults, "rex": expected_defaults}, (
            f"HERDR_JOB_* affected job knobs: {got_legacy}"
        )


def test_job_herdr_cli_env_neutral_only() -> None:
    """`MUX_JOB_HERDR` selects the `herdr` CLI; `HERDR_JOB_HERDR` alone has no effect."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir, alt_dir, work = root / "home", root / "bin", root / "alt", root / "work"
        home.mkdir()
        work.mkdir()
        marker = root / "used.log"
        write_script(bin_dir / "herdr", FAKE_JOB_HERDR)
        custom_herdr = write_script(alt_dir / "custom-herdr", FAKE_JOB_HERDR)

        base_env = clean_env(home, bin_dir, HERDR_BIN, HERDR_PANE_ID="w1:p0", FAKE_HERDR_MARKER=str(marker))
        for label, tool, extra in (
            ("mux-job(herdr)", MUX_JOB, {"MUX_BACKEND": "herdr"}),
            ("herdr-job(direct)", HERDR_JOB, {}),
        ):
            marker.write_text("", encoding="utf-8")
            res = subprocess.run(
                [str(tool), "run", "cli-n", "--cwd", str(work), "--", "true"],
                env={**base_env, **extra, "MUX_JOB_HERDR": str(custom_herdr)},
                capture_output=True, text=True, timeout=30,
            )
            assert res.returncode == 0, f"{label}: {res.stderr}"
            used = set(marker.read_text().splitlines())
            assert used == {"custom-herdr"}, f"{label}: MUX_JOB_HERDR was not used: {used}"
            for job_file in (home / ".local/state/mux-job/herdr").glob("*.json"):
                job_file.unlink()

            marker.write_text("", encoding="utf-8")
            ignored = subprocess.run(
                [str(tool), "run", "cli-l", "--cwd", str(work), "--", "true"],
                env={**base_env, **extra, "HERDR_JOB_HERDR": "/nonexistent/stale-herdr"},
                capture_output=True, text=True, timeout=30,
            )
            assert ignored.returncode == 0, f"{label}: HERDR_JOB_HERDR broke PATH lookup: {ignored.stderr}"
            used = set(marker.read_text().splitlines())
            assert used == {"herdr"}, f"{label}: expected PATH herdr, got {used}"
            for job_file in (home / ".local/state/mux-job/herdr").glob("*.json"):
                job_file.unlink()

            no_herdr_env = clean_env(home, HERDR_BIN, HERDR_PANE_ID="w1:p0", FAKE_HERDR_MARKER=str(marker), **extra)
            missing = subprocess.run(
                [str(tool), "run", "cli-m", "--cwd", str(work), "--", "true"],
                env={**no_herdr_env, "HERDR_JOB_HERDR": str(custom_herdr)},
                capture_output=True, text=True, timeout=30,
            )
            assert missing.returncode != 0, f"{label}: HERDR_JOB_HERDR alone supplied herdr CLI"
            assert "herdr not found" in missing.stderr, f"{label}: {missing.stderr!r}"

        seam_probe = (
            f"import json, sys; sys.path.insert(0, {str(MUX_LIB)!r}); "
            "import mux_shared; "
            "print(json.dumps({'cli_env': list(mux_shared.seam('mux-job', 'herdr').cli_env)}))"
        )
        assert run_probe(seam_probe, base_env) == {"cli_env": ["MUX_JOB_HERDR"]}


# ---------------------------------------------------------------------------
# C. Call timeout: LANE_CALL_S / MUX_CALL_S only; HERDR_CALL_S alone ignored
# ---------------------------------------------------------------------------


def test_call_timeout_helpers_and_help_neutral_only() -> None:
    """`mux_shared.CALL_S_NAMES`, `call_s_env` and `lane help all` drop `HERDR_CALL_S`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        base_env = clean_env(home)

        probe = (
            f"import json, sys; sys.path.insert(0, {str(MUX_LIB)!r}); "
            "import mux_shared; "
            "print(json.dumps({"
            "'names': list(mux_shared.CALL_S_NAMES), "
            "'lane_wins': mux_shared.call_s_env({'LANE_CALL_S': '2', 'MUX_CALL_S': '4', 'HERDR_CALL_S': '8'}), "
            "'mux_only': mux_shared.call_s_env({'MUX_CALL_S': '4', 'HERDR_CALL_S': '8'}), "
            "'herdr_only': mux_shared.call_s_env({'HERDR_CALL_S': '4'})"
            "}))"
        )
        got = run_probe(probe, base_env)
        assert got["names"] == ["LANE_CALL_S", "MUX_CALL_S"], f"CALL_S_NAMES still has legacy entry: {got['names']}"
        assert got["lane_wins"] == "2"
        assert got["mux_only"] == "4"
        assert got["herdr_only"] is None, f"HERDR_CALL_S was not ignored by call_s_env: {got}"

        help_out = subprocess.run([str(LANE), "help", "all"], env=base_env,
                                  capture_output=True, text=True, timeout=30)
        assert help_out.returncode == 0, help_out.stderr
        for forbidden in ("HERDR_CALL_S", "HERDR_SERVICE_", "HERDR_JOB_"):
            assert forbidden not in help_out.stdout, f"{forbidden} still appears in `lane help all`"


def test_call_timeout_end_to_end_lane_status_own_pane_neutral_only() -> None:
    """End-to-end `lane status`'s own pane (the retired `lane whoami`'s, #234) on Rex and Herdr honors
    `LANE_CALL_S`/`MUX_CALL_S` and ignores `HERDR_CALL_S`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir = root / "home", root / "bin"
        home.mkdir()
        write_script(bin_dir / "rex", FAKE_SLOW_REX)
        write_script(bin_dir / "herdr", FAKE_SLOW_HERDR)
        base_env = clean_env(home, bin_dir, FAKE_SLEEP_S="0.8")

        for backend, extra, err_token in (
            ("rex", {"MUX_BACKEND": "rex", "REX_BLOCK": "b:1"}, "rex_unresponsive"),
            ("herdr", {"MUX_BACKEND": "herdr", "HERDR_PANE_ID": "w1:p1", "HERDR_ENV": "1"}, "herdr_unresponsive"),
        ):
            env = {**base_env, **extra}
            def own_pane(extra_env: dict[str, str]) -> str:
                done = subprocess.run([str(LANE), "status"], env={**env, **extra_env},
                                      capture_output=True, text=True, timeout=30)
                assert done.returncode == 0, f"{backend}: status failed: {done.stderr!r}"
                return (done.stdout.splitlines() or [""])[0]

            # Baseline: with default timeout (60 s), the 0.8 s fake answers the own-pane lookup.
            baseline = own_pane({})
            assert baseline.startswith("own pane: ") and "unknown" not in baseline, f"{backend}: {baseline!r}"

            for var in ("LANE_CALL_S", "MUX_CALL_S"):
                timed_out = own_pane({var: "0.15"})
                assert timed_out.startswith("own pane: unknown ("), f"{backend}: {var}=0.15 did not time out: {timed_out!r}"
                assert err_token in timed_out, f"{backend} ({var}): {timed_out!r}"

            legacy_ok = own_pane({"HERDR_CALL_S": "0.15"})
            assert "unknown" not in legacy_ok, (
                f"{backend}: HERDR_CALL_S=0.15 alone caused timeout instead of default 60 s: {legacy_ok!r}"
            )


# ---------------------------------------------------------------------------
# D. Launcher (mux_dispatch): passes env unchanged, no mapping, no "overrides"
# ---------------------------------------------------------------------------


def test_launcher_passes_env_unchanged_without_mapping_or_override_notes() -> None:
    """`mux_dispatch` passes env unchanged to `herdr-service`, `herdr-job`, `herdr-layout`, and `lane`:
    no env-name mapping, no overwriting `HERDR_*`, no 'overrides' note on stderr."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir = root / "home", root / "bin"
        home.mkdir()
        for tool in ("herdr-service", "herdr-job", "herdr-layout"):
            write_script(bin_dir / tool, FAKE_ENV_DUMP_TOOL)
        write_script(bin_dir / "rex", FAKE_REX_ENV_DUMP)
        base_env = clean_env(home, bin_dir)
        # The repository's launchers without the Herdr commands beside them: the fakes above are what they run (#174).
        launchers = mux_launchers(root / "launchers")
        mux_service, mux_job, mux_layout = (launchers / name for name in ("mux-service", "mux-job", "mux-layout"))

        # 1. Neutral vars only: passed through unchanged; zero HERDR_SERVICE_*/HERDR_JOB_*/HERDR_CALL_S injected.
        neutral_vars = {
            "MUX_BACKEND": "herdr",
            "MUX_SERVICE_STOP_S": "3",
            "MUX_SERVICE_MACHINE": "box2",
            "MUX_JOB_STOP_S": "2",
            "MUX_JOB_POLL_S": "0.5",
            "MUX_CALL_S": "4",
        }
        for launcher, expected_tool in (
            (mux_service, "herdr-service"),
            (mux_job, "herdr-job"),
            (mux_layout, "herdr-layout"),
        ):
            done = subprocess.run([str(launcher), "status"], env={**base_env, **neutral_vars},
                                  capture_output=True, text=True, timeout=30)
            assert done.returncode == 0, f"{launcher.name}: {done.stderr}"
            assert done.stderr == "", f"{launcher.name}: unexpected stderr: {done.stderr!r}"
            lines = done.stdout.splitlines()
            assert lines[0] == f"tool={expected_tool}", lines
            received = dict(line.removeprefix("env=").split("=", 1) for line in lines[1:] if line.startswith("env="))
            for key, value in neutral_vars.items():
                assert received.get(key) == value, f"{launcher.name}: {key} not passed unchanged: {received}"
            for forbidden in ("HERDR_SERVICE_STOP_S", "HERDR_SERVICE_MACHINE",
                              "HERDR_JOB_STOP_S", "HERDR_JOB_POLL_S", "HERDR_CALL_S"):
                assert forbidden not in received, f"{launcher.name}: launcher synthesized {forbidden}: {received}"

        # 2. Conflicting neutral + legacy vars: no "overrides" note on stderr, and legacy vars arrive untouched.
        conflicting = {
            "MUX_BACKEND": "herdr",
            "MUX_SERVICE_STOP_S": "3", "HERDR_SERVICE_STOP_S": "7",
            "MUX_JOB_STOP_S": "3", "HERDR_JOB_STOP_S": "2",
            "MUX_CALL_S": "5", "HERDR_CALL_S": "9",
        }
        for launcher in (mux_service, mux_job, mux_layout):
            done = subprocess.run([str(launcher), "status"], env={**base_env, **conflicting},
                                  capture_output=True, text=True, timeout=30)
            assert done.returncode == 0, f"{launcher.name}: {done.stderr}"
            assert done.stderr == "", f"{launcher.name}: unexpected stderr (overrides note?): {done.stderr!r}"
            received = dict(line.removeprefix("env=").split("=", 1)
                            for line in done.stdout.splitlines() if line.startswith("env="))
            for key, value in conflicting.items():
                assert received.get(key) == value, (
                    f"{launcher.name}: {key} was modified ({received.get(key)!r} != {value!r})"
                )

        # 3. Mapping helpers deleted from mux_dispatch.core.
        probe = (
            f"import json, sys; sys.path.insert(0, {str(MUX_LIB)!r}); "
            "from mux_dispatch import core; "
            "print(json.dumps({n: hasattr(core, n) for n in ('ENV_PREFIXES', 'ENV_NAMES', 'herdr_name', 'herdr_env')}))"
        )
        helpers = run_probe(probe, base_env)
        assert not any(helpers.values()), f"mux_dispatch.core still defines mapping helpers: {helpers}"


def test_launcher_lane_passes_env_unchanged_without_override_notes() -> None:
    """`lane` (`mux_dispatch.core.run_lane`) passes env unchanged and prints no 'overrides' note."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home, bin_dir = root / "home", root / "bin"
        home.mkdir()
        write_script(bin_dir / "rex", FAKE_REX_ENV_DUMP)
        dump_file = root / "rex-env.json"
        lane_env = clean_env(
            home, bin_dir,
            MUX_BACKEND="rex",
            REX_BLOCK="b:1",
            FAKE_ENV_DUMP=str(dump_file),
            MUX_SERVICE_STOP_S="3", HERDR_SERVICE_STOP_S="7",
            MUX_JOB_STOP_S="3", HERDR_JOB_STOP_S="2",
            MUX_CALL_S="5", HERDR_CALL_S="9",
        )
        lane_res = subprocess.run([str(LANE), "status"], env=lane_env,
                                  capture_output=True, text=True, timeout=30)
        assert lane_res.returncode == 0, lane_res.stderr
        assert lane_res.stderr == "", f"lane printed unexpected stderr (overrides note?): {lane_res.stderr!r}"
        rex_seen = json.loads(dump_file.read_text(encoding="utf-8"))
        assert rex_seen.get("HERDR_CALL_S") == "9", f"lane overwrote HERDR_CALL_S: {rex_seen}"
        assert rex_seen.get("HERDR_JOB_STOP_S") == "2", f"lane overwrote HERDR_JOB_STOP_S: {rex_seen}"
        assert rex_seen.get("HERDR_SERVICE_STOP_S") == "7", f"lane overwrote HERDR_SERVICE_STOP_S: {rex_seen}"
