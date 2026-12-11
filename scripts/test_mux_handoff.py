#!/usr/bin/env python3
"""Break-glass coordinator handoff between Rex and Herdr (`mux handoff`).

Uses a fake `rex` CLI (with `fake_rex_hygiene.py` strict session scoping and janitor) and a fake `herdr`
CLI backed by JSON state files in a temporary directory. Covers:
- Rex -> Herdr and Herdr -> Rex end-to-end handoffs (with fake-Herdr `agent_session` round trip);
- dry-run default mutating nothing;
- allowlisted argv flag redaction and complete omission of environment variables;
- all four explicit refusals (LOOMATIC_LANE or a former lane variable, lane block/pane, missing/untrusted resume record, source still
  alive or record uncleared after grace period);
- exactly 1 unfocused target instance started in the preserved cwd;
- atomic `--adopt-lanes` under `mux_lane.state.records_locked()`.
No live Rex, Herdr, or agent is touched.
"""
from __future__ import annotations

import fcntl
import json
import os
import shutil
import subprocess
import sys
import threading
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MUX = ROOT / "mux/bin/mux"

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402

FAKE_REX = hygiene.fake(r'''#!/usr/bin/env python3
import fcntl, json, os, sys
from pathlib import Path

STATE = Path(os.environ["FAKE_REX_STATE"])
# @fake-rex-hygiene@


def locked(fn):
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(STATE.read_text())
        code, out, err = fn(state)
        # Atomically, under the lock: an unlocked reader never sees a truncated file.
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
        return code, out, err


def run(argv):
    rest = []
    i = 0
    while i < len(argv):
        tok = argv[i]
        if tok == "--autostart=false" or tok == "--autostart":
            i += 1
        elif tok in ("-S", "--server", "-C", "--client", "--timeout", "--color"):
            i += 2
        elif tok.startswith(("--timeout=", "--server=", "--client=", "--color=", "--autostart=")):
            i += 1
        else:
            rest.append(tok)
            i += 1

    def handle(state):
        blocks = state["blocks"]
        sessions = state["sessions"]
        home_session = next(iter(sessions), "session:main")
        scoped, err_code = strict_scope(rest, blocks, home_session)
        if err_code is not None:
            return err_code, "", ""
        args = scoped

        if args[:2] == ["ls", "--json"]:
            rows = [{"session_id": sid, "label": info["label"]} for sid, info in sessions.items()]
            return 0, json.dumps({"sessions": rows}), ""

        if args[:2] == ["block", "ls"]:
            sid = args[args.index("-s") + 1] if "-s" in args else None
            if sid not in sessions:
                return 3, "", f'Error: session "{sid}" not found\n'
            rows = [{"block_id": bid, "label": b.get("label", ""), "window_id": b.get("window_id", "window:1")}
                    for bid, b in blocks.items() if b.get("session") == sid]
            return 0, json.dumps({"blocks": rows}), ""

        if args[:2] == ["block", "inspect"]:
            bid = next((tok for tok in args[2:] if not tok.startswith("-")), None)
            if bid not in blocks:
                return 3, "", f'Error: block target "{bid}" not found\n'
            b = blocks[bid]
            return 0, json.dumps({
                "session_id": b["session"],
                "block": {"block_id": bid, "label": b.get("label", ""), "window_id": b.get("window_id", "window:1"),
                          "flavor": "com.superlogical.terminal.shell"},
            }), ""

        if args[:2] == ["block", "call"]:
            bid = args[args.index("-b") + 1]
            method = args[-1]
            if bid not in blocks:
                return 3, "", f'Error: block target "{bid}" not found\n'
            b = blocks[bid]
            if method == "process":
                return 0, json.dumps(b.get("process", {"last_exit": None})), ""
            if method == "program_resume_records":
                return 0, json.dumps({"records": b.get("resume_records", [])}), ""
            if method == "program_status":
                return 0, json.dumps({"records": b.get("status_records", [])}), ""
            if method == "pwd":
                return 0, json.dumps({"pwd": b.get("pwd")}), ""
            return 1, "", f"unknown method {method}\n"

        if args[:1] == ["send-key"]:
            bid = args[args.index("-b") + 1]
            key = args[-1]
            if bid not in blocks:
                return 3, "", f'Error: block target "{bid}" not found\n'
            state["mutations"].append({"op": "send-key", "block": bid, "key": key})
            b = blocks[bid]
            b["keys_sent"] = b.get("keys_sent", []) + [key]
            behavior = b.get("stop_behavior", "exit")

            def apply_exit(keep_resume=False, keep_status=False):
                if b.get("post_exit_process") is not None:
                    b["process"] = b["post_exit_process"]
                else:
                    child = (b.get("process") or {}).get("child") or {"pid": 100, "name": "zsh", "user_id": 501}
                    b["process"] = {"child": child, "foreground": child, "last_exit": None}
                if not keep_resume:
                    b["resume_records"] = []
                if not keep_status:
                    b["status_records"] = list(b.get("post_exit_status_records", []))

            if behavior == "exit":
                apply_exit()
            elif behavior == "exit_on_second_ctrl_c":
                if b["keys_sent"].count("ctrl+c") >= 2:
                    apply_exit()
            elif behavior == "exit_on_ctrl_d":
                if key == "ctrl+d":
                    apply_exit()
            elif behavior == "exit_keep_resume":
                apply_exit(keep_resume=True)
            elif behavior == "exit_keep_status":
                apply_exit(keep_status=True)
            elif behavior == "ignore":
                pass
            return 0, "", ""

        if args[:2] == ["window", "new"] or args[:1] == ["new"]:
            sep = args.index("--") if "--" in args else len(args)
            head, cmd = args[:sep], args[sep + 1:]
            cwd = head[head.index("-c") + 1] if "-c" in head else ""
            focused = "--focus=false" not in head
            if args[:2] == ["window", "new"]:
                sid = head[head.index("-s") + 1]
                if len(head) <= 2 or head[2].startswith("-"):
                    return 2, "", f"Error: unexpected flag as window label: {head[2] if len(head) > 2 else ''}\n"
                label = head[2]
                if sid not in sessions:
                    return 3, "", f'Error: session "{sid}" not found\n'
            else:
                if len(head) <= 1 or head[1].startswith("-"):
                    return 2, "", f"Error: unexpected flag as session label: {head[1] if len(head) > 1 else ''}\n"
                ws_label = head[1]
                label = head[head.index("--window") + 1] if "--window" in head else "win"
                if label.startswith("-"):
                    return 2, "", f"Error: unexpected flag as --window value: {label}\n"
                sid = f"session:new-{len(sessions) + 1}"
                sessions[sid] = {"label": ws_label}
            state["start_count"] += 1
            bid = f"block:rex-started-{state['start_count']}"
            wid = f"window:rex-started-{state['start_count']}"
            blocks[bid] = {
                "session": sid, "window_id": wid, "label": label, "cwd": cwd,
                "command": cmd, "focused": focused,
                "process": {"child": {"pid": 900 + state["start_count"], "name": "zsh", "user_id": 501},
                            "foreground": {"pid": 950 + state["start_count"], "name": Path(cmd[0]).name if cmd else "zsh", "user_id": 501},
                            "last_exit": None},
                "resume_records": [], "status_records": [],
            }
            state["mutations"].append({"op": "start", "block": bid, "session": sid, "label": label,
                                       "cwd": cwd, "command": cmd, "focused": focused})
            if args[:2] == ["window", "new"]:
                return 0, json.dumps({"window_id": wid, "block_ids": [bid]}), ""
            return 0, json.dumps({"session_id": sid, "initial_windows": [{"window_id": wid, "block_ids": [bid]}]}), ""

        return 1, "", f"unsupported fake rex command: {args}\n"

    return locked(handle)


code, out, err = run(sys.argv[1:])
if out:
    sys.stdout.write(out)
if err:
    sys.stderr.write(err)
sys.exit(code)
''')

FAKE_HERDR = r'''#!/usr/bin/env python3
import fcntl, json, os, sys
from pathlib import Path

STATE = Path(os.environ["FAKE_HERDR_STATE"])


def locked(fn):
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(STATE.read_text())
        code, payload = fn(state)
        # Atomically, under the lock: an unlocked reader never sees a truncated file.
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
        return code, payload


def ok(result):
    return 0, {"id": "fake", "result": result}


def err(code_str, message=""):
    return 1, {"id": "fake", "error": {"code": code_str, "message": message or code_str}}


def opt(args, flag, default=None):
    return args[args.index(flag) + 1] if flag in args else default


def all_opts(args, flag):
    out = []
    for idx, tok in enumerate(args):
        if tok == flag and idx + 1 < len(args):
            out.append(args[idx + 1])
    return out


def run(args):
    def handle(state):
        workspaces = state["workspaces"]
        panes = state["panes"]

        if args[:2] == ["workspace", "list"]:
            rows = [{"workspace_id": wid, "label": w["label"]} for wid, w in workspaces.items()]
            return ok({"type": "workspace_list", "workspaces": rows})

        if args[:2] == ["workspace", "create"]:
            if state.get("fail_create_stderr"):
                return 2, {"__raw_stderr__": state["fail_create_stderr"]}
            label = opt(args, "--label", "ws")
            cwd = opt(args, "--cwd", "")
            env_vars = all_opts(args, "--env")
            focused = "--no-focus" not in args
            wid = f"w{len(workspaces) + 1}"
            tid = f"{wid}:t1"
            pid = f"{wid}:p1"
            workspaces[wid] = {"label": label}
            panes[pid] = {
                "pane_id": pid, "tab_id": tid, "workspace_id": wid, "label": label,
                "cwd": cwd, "foreground_cwd": cwd, "agent": None, "agent_session": None,
                "agent_status": "unknown", "focused": focused, "env": env_vars,
                "process_info": {"pane_id": pid, "shell_pid": 500, "foreground_processes": [{"pid": 500, "name": "zsh"}]},
            }
            state["mutations"].append({"op": "workspace_create", "workspace_id": wid, "pane_id": pid,
                                       "label": label, "cwd": cwd, "focused": focused, "env": env_vars})
            return ok({"type": "workspace_created", "workspace": {"workspace_id": wid, "label": label},
                       "tab": {"tab_id": tid}, "root_pane": {"pane_id": pid}})

        if args[:2] == ["tab", "create"]:
            if state.get("fail_create_stderr"):
                return 2, {"__raw_stderr__": state["fail_create_stderr"]}
            wid = opt(args, "--workspace")
            if wid not in workspaces:
                return err("workspace_not_found")
            label = opt(args, "--label", "tab")
            cwd = opt(args, "--cwd", "")
            env_vars = all_opts(args, "--env")
            focused = "--no-focus" not in args
            idx = len(panes) + 1
            tid = f"{wid}:t{idx}"
            pid = f"{wid}:p{idx}"
            panes[pid] = {
                "pane_id": pid, "tab_id": tid, "workspace_id": wid, "label": label,
                "cwd": cwd, "foreground_cwd": cwd, "agent": None, "agent_session": None,
                "agent_status": "unknown", "focused": focused, "env": env_vars,
                "process_info": {"pane_id": pid, "shell_pid": 500 + idx,
                                 "foreground_processes": [{"pid": 500 + idx, "name": "zsh"}]},
            }
            state["mutations"].append({"op": "tab_create", "workspace_id": wid, "pane_id": pid,
                                       "label": label, "cwd": cwd, "focused": focused, "env": env_vars})
            return ok({"type": "tab_created", "tab": {"tab_id": tid}, "root_pane": {"pane_id": pid}})

        if args[:2] == ["pane", "rename"]:
            pid, label = args[2], args[3]
            if pid not in panes:
                return err("pane_not_found")
            panes[pid]["label"] = label
            state["mutations"].append({"op": "pane_rename", "pane_id": pid, "label": label})
            return ok({"type": "pane_info", "pane": panes[pid]})

        if args[:2] == ["pane", "run"]:
            pid, cmd = args[2], " ".join(args[3:])
            if pid not in panes:
                return err("pane_not_found")
            state["start_count"] += 1
            panes[pid]["ran"] = panes[pid].get("ran", []) + [cmd]
            state["mutations"].append({"op": "pane_run", "pane_id": pid, "command": cmd,
                                       "cwd": panes[pid]["cwd"], "focused": panes[pid]["focused"]})
            return ok({"type": "ok"})

        if args[:2] == ["pane", "list"]:
            return ok({"type": "pane_list", "panes": list(panes.values())})

        if args[:2] == ["pane", "get"]:
            pid = args[2]
            if pid not in panes:
                return err("pane_not_found")
            return ok({"type": "pane_info", "pane": panes[pid]})

        if args[:2] == ["pane", "process-info"]:
            pid = opt(args, "--pane")
            if pid not in panes:
                return err("pane_not_found")
            return ok({"type": "pane_process_info", "process_info": panes[pid]["process_info"]})

        if args[:2] == ["pane", "report-agent-session"]:
            source = opt(args, "--source")
            agent = opt(args, "--agent")
            sid = opt(args, "--agent-session-id")
            spath = opt(args, "--agent-session-path")
            # Positional pane_id is the first non-option argument after "report-agent-session"
            idx = 2
            pid = None
            while idx < len(args):
                tok = args[idx]
                if tok == "--":
                    break
                if tok in ("--source", "--agent", "--seq", "--agent-session-id", "--agent-session-path",
                           "--session-start-source"):
                    idx += 2
                    continue
                pid = tok
                break
            if pid not in panes:
                return err("pane_not_found")
            kind = "path" if spath else "id"
            value = spath or sid
            panes[pid]["agent"] = agent
            panes[pid]["agent_status"] = "idle"
            panes[pid]["agent_session"] = {"source": source, "agent": agent, "kind": kind, "value": value}
            return ok({"type": "pane_info", "pane": panes[pid]})

        if args[:2] == ["agent", "get"]:
            target = args[2]
            found = panes.get(target)
            if found is None:
                found = next((p for p in panes.values() if p.get("name") == target), None)
            if found is None or not found.get("agent"):
                return err("agent_not_found")
            agent_info = {
                "pane_id": found["pane_id"], "tab_id": found["tab_id"], "workspace_id": found["workspace_id"],
                "name": found.get("name"), "agent": found.get("agent"),
                "agent_session": found.get("agent_session"), "agent_status": found.get("agent_status", "idle"),
                "cwd": found.get("cwd"), "foreground_cwd": found.get("foreground_cwd"),
                "focused": found.get("focused", False),
            }
            return ok({"type": "agent_info", "agent": agent_info})

        if args[:2] == ["pane", "send-keys"]:
            pid = args[2]
            keys = args[3:]
            if pid not in panes:
                return err("pane_not_found")
            state["mutations"].append({"op": "send-keys", "pane_id": pid, "keys": keys})
            p = panes[pid]
            p["keys_sent"] = p.get("keys_sent", []) + keys
            behavior = p.get("stop_behavior", "exit")

            def apply_exit(keep_session=False):
                shell_pid = p["process_info"]["shell_pid"]
                p["process_info"]["foreground_processes"] = [{"pid": shell_pid, "name": "zsh"}]
                if not keep_session:
                    p["agent"] = None
                    p["agent_session"] = None
                    p["agent_status"] = "unknown"

            if behavior == "exit":
                apply_exit()
            elif behavior == "exit_on_second_ctrl_c":
                if p["keys_sent"].count("ctrl+c") >= 2:
                    apply_exit()
            elif behavior == "exit_on_ctrl_d":
                if "ctrl+d" in keys:
                    apply_exit()
            elif behavior == "exit_keep_session":
                apply_exit(keep_session=True)
            elif behavior == "ignore":
                pass
            return ok({"type": "ok"})

        return err("unsupported", f"unsupported fake herdr command: {args}")

    return locked(handle)


code, payload = run(sys.argv[1:])
if isinstance(payload, dict) and "__raw_stderr__" in payload:
    sys.stderr.write(payload["__raw_stderr__"] + "\n")
    sys.exit(code)
stream = sys.stdout if code == 0 else sys.stderr
stream.write(json.dumps(payload) + "\n")
sys.exit(code)
'''


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


class MuxHandoffTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = hygiene.mkdtemp("handoff-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.state_home = self.tmp / "state"
        self.state_home.mkdir()
        self.cwd = self.tmp / "project"
        self.cwd.mkdir()

        self.rex_bin = self.bin / "rex"
        self.rex_bin.write_text(FAKE_REX)
        self.rex_bin.chmod(0o755)
        self.herdr_bin = self.bin / "herdr"
        self.herdr_bin.write_text(FAKE_HERDR)
        self.herdr_bin.chmod(0o755)

        self.rex_state = self.tmp / "rex.json"
        self.herdr_state = self.tmp / "herdr.json"
        self.write_rex(self.default_rex_state())
        self.write_herdr(self.default_herdr_state())

    def default_rex_state(self) -> dict:
        return {
            "start_count": 0,
            "mutations": [],
            "sessions": {"session:proj": {"label": "project"}},
            "blocks": {
                "block:coord": {
                    "session": "session:proj",
                    "window_id": "window:coord",
                    "label": "coord",
                    "pwd": f"file://mac{self.cwd}",
                    "process": {
                        "child": {"pid": 100, "name": "zsh", "user_id": 501, "cwd": str(self.cwd)},
                        "foreground": {"pid": 200, "name": "claude", "user_id": 501, "cwd": str(self.cwd)},
                        "last_exit": None,
                    },
                    "resume_records": [{
                        "chosen": True,
                        "trusted": True,
                        "program": "claude",
                        "rule": "claude",
                        "cwd": str(self.cwd),
                        "command": ["claude", "--resume", "sess-abc-123", "--model", "opus"],
                        "env": ["CLAUDE_CONFIG_DIR=/tmp/c", "SECRET_TOKEN=never-print-this-env"],
                        "owner": {"pid": 200, "name": "claude"},
                        "reported_at": "2026-12-07T08:00:00Z",
                    }],
                    "status_records": [{"app": "claude-code", "state": "idle", "owner": {"pid": 200, "name": "claude"},
                                        "updated_at": "2026-12-07T08:00:01Z"}],
                },
            },
        }

    def default_herdr_state(self) -> dict:
        return {
            "start_count": 0,
            "mutations": [],
            "workspaces": {"w1": {"label": "project"}},
            "panes": {
                "w1:p1": {
                    "pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1",
                    "label": "coord-herdr", "name": "coord-agent",
                    "cwd": str(self.cwd), "foreground_cwd": str(self.cwd),
                    "agent": "claude", "agent_status": "idle", "focused": True,
                    "agent_session": {"source": "herdr:claude", "agent": "claude", "kind": "id", "value": "sess-h-999"},
                    "process_info": {
                        "pane_id": "w1:p1", "shell_pid": 300,
                        "foreground_processes": [{"pid": 301, "name": "claude"}],
                    },
                },
            },
        }

    @staticmethod
    def replace_state(path: Path, data: dict) -> None:
        """Replace a fake's state under its lock and atomically, as the fake writes it."""
        with path.with_suffix(".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            scratch = path.with_name(path.name + ".tmp")
            scratch.write_text(json.dumps(data))
            os.replace(scratch, path)

    def write_rex(self, data: dict) -> None:
        self.replace_state(self.rex_state, data)

    def read_rex(self) -> dict:
        return json.loads(self.rex_state.read_text())

    def write_herdr(self, data: dict) -> None:
        self.replace_state(self.herdr_state, data)

    def read_herdr(self) -> dict:
        return json.loads(self.herdr_state.read_text())

    def lane_dir(self) -> Path:
        path = self.state_home / "herdr-lane"
        path.mkdir(parents=True, exist_ok=True)
        return path

    def write_lane_record(self, name: str, record: dict, *, suffix: str = ".lane") -> Path:
        path = self.lane_dir() / f"{name}{suffix}"
        path.write_text(json.dumps(record))
        return path

    def env(self, **extra: str) -> dict[str, str]:
        base = {
            "PATH": system_path(self.bin),
            "HOME": str(self.home),
            "XDG_STATE_HOME": str(self.state_home),
            "FAKE_REX_STATE": str(self.rex_state),
            "FAKE_HERDR_STATE": str(self.herdr_state),
            "MUX_HANDOFF_POLL_S": "0.02",
            "MUX_HANDOFF_NO_APP_FALLBACK": "1",
            "PYTHONDONTWRITEBYTECODE": "1",
            **hygiene.env(),
        }
        return {**base, **extra}

    def run_handoff(self, *args: str, **extra_env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, "-B", str(MUX), "handoff", *args],
            env=self.env(**extra_env), capture_output=True, text=True, check=False,
        )

    # 1. Rex -> Herdr end-to-end ---------------------------------------------------------------------

    def test_rex_to_herdr_end_to_end(self) -> None:
        # Works over SSH (no REX_BLOCK / HERDR_PANE_ID set): target inferred from block: ID.
        res = self.run_handoff("block:coord", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertFalse(data["dry_run"])
        self.assertEqual(data["source"]["backend"], "rex")
        self.assertEqual(data["source"]["id"], "block:coord")
        self.assertEqual(data["target"]["backend"], "herdr")
        self.assertEqual(data["target"]["workspace_id"], "w1")
        self.assertEqual(data["cwd"], str(self.cwd))
        self.assertEqual(data["command"], ["claude", "--resume", "sess-abc-123", "--model", "opus"])
        self.assertNotIn("env", data)
        self.assertNotIn("never-print-this-env", res.stdout + res.stderr)
        self.assertNotIn("SECRET_TOKEN", res.stdout + res.stderr)

        # Source stopped, exactly 1 unfocused target started in same cwd, trusted env passed privately.
        herdr = self.read_herdr()
        self.assertEqual(herdr["start_count"], 1)
        tab_creates = [m for m in herdr["mutations"] if m["op"] == "tab_create"]
        self.assertEqual(len(tab_creates), 1)
        self.assertFalse(tab_creates[0]["focused"])
        self.assertEqual(tab_creates[0]["cwd"], str(self.cwd))
        self.assertIn("CLAUDE_CONFIG_DIR=/tmp/c", tab_creates[0]["env"])
        runs = [m for m in herdr["mutations"] if m["op"] == "pane_run"]
        self.assertEqual(len(runs), 1)
        self.assertIn("claude --resume sess-abc-123 --model opus", runs[0]["command"])

        rex = self.read_rex()
        self.assertTrue(any(m["op"] == "send-key" and m["block"] == "block:coord" for m in rex["mutations"]))
        self.assertEqual(rex["blocks"]["block:coord"]["resume_records"], [])

    def test_rex_to_herdr_creates_workspace_when_empty(self) -> None:
        herdr = self.read_herdr()
        herdr["workspaces"] = {}
        herdr["panes"] = {}
        self.write_herdr(herdr)

        res = self.run_handoff("--from", "rex", "coord", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertEqual(data["target"]["id"], "w1:p1")
        herdr_after = self.read_herdr()
        self.assertEqual(herdr_after["start_count"], 1)
        creates = [m for m in herdr_after["mutations"] if m["op"] == "workspace_create"]
        self.assertEqual(len(creates), 1)
        self.assertFalse(creates[0]["focused"])
        self.assertEqual(creates[0]["cwd"], str(self.cwd))

    # 2. Herdr -> Rex end-to-end + fake-Herdr agent_session round trip -------------------------------

    def test_herdr_agent_session_round_trip_and_herdr_to_rex(self) -> None:
        cases = [
            ("claude", "herdr:claude", ["--agent-session-id", "cl-sess-42"], ["claude", "--resume", "cl-sess-42"]),
            ("codex", "herdr:codex", ["--agent-session-id", "cx-thread-7"], ["codex", "resume", "cx-thread-7"]),
            ("pi", "herdr:pi", ["--agent-session-path", "/tmp/pi-sess.jsonl"], ["pi", "--session", "/tmp/pi-sess.jsonl"]),
            ("agy", "herdr:antigravity_cli", ["--agent-session-id", "agy-conv-9"], ["agy", "--conversation", "agy-conv-9"]),
        ]
        for agent, source, sess_flags, expected_cmd in cases:
            with self.subTest(agent=agent):
                self.write_rex(self.default_rex_state())
                herdr = self.default_herdr_state()
                herdr["panes"]["w1:p1"]["agent"] = None
                herdr["panes"]["w1:p1"]["agent_session"] = None
                self.write_herdr(herdr)

                # Round-trip through fake `herdr pane report-agent-session` -> `herdr agent get` -> `mux handoff`.
                rep = subprocess.run(
                    [str(self.herdr_bin), "pane", "report-agent-session", "--source", source,
                     "--agent", agent, *sess_flags, "w1:p1"],
                    env=self.env(), capture_output=True, text=True, check=False,
                )
                self.assertEqual(rep.returncode, 0, rep.stderr)
                got = subprocess.run([str(self.herdr_bin), "agent", "get", "w1:p1"],
                                     env=self.env(), capture_output=True, text=True, check=False)
                self.assertEqual(got.returncode, 0, got.stderr)
                session_readback = json.loads(got.stdout)["result"]["agent"]["agent_session"]
                self.assertEqual(session_readback["agent"], agent)

                res = self.run_handoff("w1:p1", "--yes", "--json")
                self.assertEqual(res.returncode, 0, res.stderr)
                data = json.loads(res.stdout)
                self.assertEqual(data["source"]["backend"], "herdr")
                self.assertEqual(data["target"]["backend"], "rex")
                self.assertEqual(data["cwd"], str(self.cwd))
                self.assertEqual(data["command"], expected_cmd)

                rex = self.read_rex()
                self.assertEqual(rex["start_count"], 1)
                starts = [m for m in rex["mutations"] if m["op"] == "start"]
                self.assertEqual(len(starts), 1)
                self.assertFalse(starts[0]["focused"])
                self.assertEqual(starts[0]["cwd"], str(self.cwd))
                self.assertEqual(starts[0]["command"], expected_cmd)

    def test_herdr_to_rex_creates_session_when_empty(self) -> None:
        rex = self.read_rex()
        rex["sessions"] = {}
        rex["blocks"] = {}
        self.write_rex(rex)

        res = self.run_handoff("--to", "rex", "--yes", "--json", HERDR_ENV="1", HERDR_PANE_ID="w1:p1")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertEqual(data["target"]["id"], "block:rex-started-1")
        rex_after = self.read_rex()
        self.assertEqual(rex_after["start_count"], 1)
        self.assertEqual(rex_after["mutations"][-1]["cwd"], str(self.cwd))

    # 3. Dry run mutates nothing & redacts flags / omits env -----------------------------------------

    def test_dry_run_mutates_nothing_and_redacts_flags_and_omits_env(self) -> None:
        rex = self.read_rex()
        rex["blocks"]["block:coord"]["resume_records"][0]["command"] = [
            "claude", "--resume", "sess-abc-123", "--model", "opus", "--effort=high",
            "--api-key", "sk-secret-value-1", "--token=ghp_secret_value_2",
            "-H", "Authorization: Bearer secret-3", "extra-secret-positional",
        ]
        rex["blocks"]["block:coord"]["resume_records"][0]["env"] = [
            "ANTHROPIC_API_KEY=sk-ant-very-secret",
            "GH_TOKEN=ghp_very_secret",
        ]
        self.write_rex(rex)
        lane_path = self.write_lane_record("lane-dry", {"pane_id": "block:lane-1", "coordinator": "block:coord"})

        # Both human-readable and --json dry runs mutate nothing and leak zero secrets/env.
        for extra in ((), ("--json",)):
            res = self.run_handoff("block:coord", "--adopt-lanes", *extra)
            self.assertEqual(res.returncode, 0, res.stderr)
            combined = res.stdout + res.stderr
            for secret in ("sk-secret-value-1", "ghp_secret_value_2", "secret-3", "extra-secret-positional",
                           "--api-key", "--token", "ANTHROPIC_API_KEY", "sk-ant-very-secret", "GH_TOKEN",
                           "ghp_very_secret"):
                self.assertNotIn(secret, combined)
            self.assertIn("sess-abc-123", res.stdout)
            self.assertIn("--model", res.stdout)
            self.assertIn("opus", res.stdout)
            self.assertIn("--effort=high", res.stdout)
            self.assertIn("<redacted>", res.stdout)

        json_res = self.run_handoff("block:coord", "--adopt-lanes", "--json")
        payload = json.loads(json_res.stdout)
        self.assertTrue(payload["dry_run"])
        self.assertEqual(payload["command"], [
            "claude", "--resume", "sess-abc-123", "--model", "opus", "--effort=high",
            "<redacted>", "<redacted>", "<redacted>", "<redacted>",
        ])
        self.assertNotIn("env", payload)
        self.assertEqual(payload["lanes"], ["lane-dry"])

        # Zero mutations anywhere!
        self.assertEqual(self.read_rex()["mutations"], [])
        self.assertEqual(self.read_rex()["start_count"], 0)
        self.assertEqual(self.read_herdr()["mutations"], [])
        self.assertEqual(self.read_herdr()["start_count"], 0)
        self.assertEqual(json.loads(lane_path.read_text())["coordinator"], "block:coord")

    def test_codex_dash_c_config_is_redacted(self) -> None:
        rex = self.read_rex()
        rex["blocks"]["block:coord"]["resume_records"][0]["program"] = "codex"
        rex["blocks"]["block:coord"]["resume_records"][0]["command"] = [
            "codex", "resume", "thread-42", "-c", "api_key=sk-codex-secret", "--model", "gpt-5", "prompt-secret",
        ]
        self.write_rex(rex)

        res = self.run_handoff("block:coord", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertEqual(data["command"], ["codex", "resume", "thread-42", "<redacted>", "--model", "gpt-5", "<redacted>"])
        self.assertNotIn("sk-codex-secret", res.stdout + res.stderr)
        self.assertNotIn("prompt-secret", res.stdout + res.stderr)

    # 4. The four explicit refusals ------------------------------------------------------------------

    def test_refusal_1_inside_a_lane(self) -> None:
        # LOOMATIC_LANE, or only the former DOTFILES_LANE of a lane started before the rename (a lane whose name is
        # gone): refused either way.
        for name, marker in (("LOOMATIC_LANE", "(LOOMATIC_LANE is set)"),
                             ("DOTFILES_LANE", "of a lane started before the rename is set")):
            with self.subTest(name=name):
                res = self.run_handoff("block:coord", "--yes", **{name: "worker-1"})
                self.assertNotEqual(res.returncode, 0)
                self.assertIn(marker, res.stderr)
                self.assertIn("not a lane result", res.stderr)
                self.assertEqual(self.read_rex()["mutations"], [])
                self.assertEqual(self.read_herdr()["start_count"], 0)

    def test_refusal_2_targeting_lane_block_or_pane(self) -> None:
        # Rex lane by .lane record
        self.write_lane_record("worker-rex", {"pane_id": "block:coord", "backend": "rex", "coordinator": "block:other"})
        res = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("worker-rex", res.stderr)
        self.assertIn("not a lane result", res.stderr)
        self.assertEqual(self.read_rex()["mutations"], [])
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # Rex lane by lane_runner.py process even without a record
        (self.lane_dir() / "worker-rex.lane").unlink()
        rex = self.read_rex()
        rex["blocks"]["block:coord"]["process"]["child"]["script"] = "/Users/x/.local/lib/mux/mux_rex/lane_runner.py"
        self.write_rex(rex)
        res_runner = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res_runner.returncode, 0)
        self.assertIn("lane_runner.py", res_runner.stderr)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # Herdr lane by .lane record
        self.write_lane_record("worker-herdr", {"pane_id": "w1:p1", "backend": "herdr", "coordinator": "w1:p9"})
        res_h = self.run_handoff("w1:p1", "--yes")
        self.assertNotEqual(res_h.returncode, 0)
        self.assertIn("worker-herdr", res_h.stderr)
        self.assertEqual(self.read_herdr()["mutations"], [])
        self.assertEqual(self.read_rex()["start_count"], 0)

    def test_refusal_3_missing_or_untrusted_resume_record(self) -> None:
        # (a) Rex: no resume records at all -> refuses with harness manual hint
        rex = self.read_rex()
        rex["blocks"]["block:coord"]["resume_records"] = []
        self.write_rex(rex)
        res = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("claude --resume", res.stderr)
        self.assertIn("not a lane result", res.stderr)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (b) Rex: chosen record is untrusted -> refuses naming untrusted_reason + manual hint
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["resume_records"][0]["trusted"] = False
        rex["blocks"]["block:coord"]["resume_records"][0]["untrusted_reason"] = "flag_not_listed"
        self.write_rex(rex)
        res_u = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res_u.returncode, 0)
        self.assertIn("flag_not_listed", res_u.stderr)
        self.assertIn("claude --resume", res_u.stderr)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (c) Herdr: missing agent_session -> refuses with manual hint
        herdr = self.default_herdr_state()
        herdr["panes"]["w1:p1"]["agent_session"] = None
        self.write_herdr(herdr)
        res_h = self.run_handoff("w1:p1", "--yes")
        self.assertNotEqual(res_h.returncode, 0)
        self.assertIn("claude --resume", res_h.stderr)
        self.assertEqual(self.read_rex()["start_count"], 0)

    def test_refusal_4_source_still_alive_or_record_uncleared_after_grace(self) -> None:
        # (a) Rex source ignores stop -> refuses after grace, 0 Herdr instances started
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["stop_behavior"] = "ignore"
        self.write_rex(rex)
        res = self.run_handoff("block:coord", "--yes", "--grace", "0.15")
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("still alive", res.stderr)
        self.assertIn("not a lane result", res.stderr)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (b) Rex process exits, but resume record stays -> refuses, 0 Herdr instances started
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["stop_behavior"] = "exit_keep_resume"
        self.write_rex(rex)
        res_r = self.run_handoff("block:coord", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_r.returncode, 0)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (c) Rex process exits, but status record stays -> refuses, 0 Herdr instances started
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["stop_behavior"] = "exit_keep_status"
        self.write_rex(rex)
        res_s = self.run_handoff("block:coord", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_s.returncode, 0)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (d) Herdr source ignores stop -> refuses after grace, 0 Rex instances started
        herdr = self.default_herdr_state()
        herdr["panes"]["w1:p1"]["stop_behavior"] = "ignore"
        self.write_herdr(herdr)
        res_h = self.run_handoff("w1:p1", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_h.returncode, 0)
        self.assertIn("still alive", res_h.stderr)
        self.assertEqual(self.read_rex()["start_count"], 0)

        # (e) Herdr process exits, but agent_session stays -> refuses, 0 Rex instances started
        herdr = self.default_herdr_state()
        herdr["panes"]["w1:p1"]["stop_behavior"] = "exit_keep_session"
        self.write_herdr(herdr)
        res_hs = self.run_handoff("w1:p1", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_hs.returncode, 0)
        self.assertEqual(self.read_rex()["start_count"], 0)

    # 5. Atomic --adopt-lanes under records_locked() -------------------------------------------------

    def test_adopt_lanes_updates_owned_lanes_atomically(self) -> None:
        a = self.write_lane_record("lane-a", {"pane_id": "block:la", "coordinator": "block:coord",
                                              "coordinator_workspace": "session:proj"})
        b = self.write_lane_record("lane-b", {"pane_id": "block:lb", "coordinator": "block:coord",
                                              "coordinator_workspace": "session:proj"})
        other = self.write_lane_record("lane-other", {"pane_id": "block:lo", "coordinator": "block:someone-else",
                                                      "coordinator_workspace": "session:other"})

        res = self.run_handoff("block:coord", "--yes", "--adopt-lanes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        new_id = data["target"]["id"]
        self.assertEqual(data["lanes"], ["lane-a", "lane-b"])
        for path in (a, b):
            rec = json.loads(path.read_text())
            self.assertEqual(rec["coordinator"], new_id)
            self.assertEqual(rec["coordinator_workspace"], "w1")
        self.assertEqual(json.loads(other.read_text())["coordinator"], "block:someone-else")

    def test_adopt_lanes_honors_records_locked(self) -> None:
        a = self.write_lane_record("lane-a", {"pane_id": "block:la", "coordinator": "block:coord"})
        b = self.write_lane_record("lane-b", {"pane_id": "block:lb", "coordinator": "block:coord"})

        # Hold the lane state directory flock briefly: adoption waits for release, then updates both atomically.
        fd = os.open(self.lane_dir(), os.O_RDONLY)
        fcntl.flock(fd, fcntl.LOCK_EX)
        seen_during_lock: list[tuple[str, str]] = []

        def release_later() -> None:
            time.sleep(0.2)
            seen_during_lock.append((json.loads(a.read_text())["coordinator"],
                                     json.loads(b.read_text())["coordinator"]))
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)

        t = threading.Thread(target=release_later)
        t.start()
        try:
            res = self.run_handoff("block:coord", "--yes", "--adopt-lanes", "--json",
                                   HERDR_LANE_LOCK_TIMEOUT_S="2")
        finally:
            t.join()
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(seen_during_lock, [("block:coord", "block:coord")])
        new_id = json.loads(res.stdout)["target"]["id"]
        self.assertEqual(json.loads(a.read_text())["coordinator"], new_id)
        self.assertEqual(json.loads(b.read_text())["coordinator"], new_id)

        # If lock stays held past timeout, adopt fails cleanly with StateLockBusy ("not a lane result").
        self.write_rex(self.default_rex_state())
        self.write_lane_record("lane-a", {"pane_id": "block:la", "coordinator": "block:coord"})
        fd2 = os.open(self.lane_dir(), os.O_RDONLY)
        fcntl.flock(fd2, fcntl.LOCK_EX)
        try:
            busy = self.run_handoff("block:coord", "--yes", "--adopt-lanes", HERDR_LANE_LOCK_TIMEOUT_S="0.15")
        finally:
            fcntl.flock(fd2, fcntl.LOCK_UN)
            os.close(fd2)
        self.assertNotEqual(busy.returncode, 0)
        self.assertIn("state lock busy", busy.stderr)
        self.assertIn("not a lane result", busy.stderr)

    # 6. Preflight before stopping source ------------------------------------------------------------

    def test_herdr_to_rex_adopt_lanes_and_dry_run(self) -> None:
        a = self.write_lane_record("lane-h1", {"pane_id": "w1:p9", "coordinator": "w1:p1",
                                               "coordinator_workspace": "w1"})
        other = self.write_lane_record("lane-h2", {"pane_id": "w1:p8", "coordinator": "w1:p2",
                                                   "coordinator_workspace": "w1"})

        dry = self.run_handoff("w1:p1", "--adopt-lanes", "--json")
        self.assertEqual(dry.returncode, 0, dry.stderr)
        dry_data = json.loads(dry.stdout)
        self.assertTrue(dry_data["dry_run"])
        self.assertEqual(dry_data["lanes"], ["lane-h1"])
        self.assertEqual(self.read_herdr()["mutations"], [])
        self.assertEqual(self.read_rex()["mutations"], [])
        self.assertEqual(json.loads(a.read_text())["coordinator"], "w1:p1")

        live = self.run_handoff("w1:p1", "--yes", "--adopt-lanes", "--json")
        self.assertEqual(live.returncode, 0, live.stderr)
        live_data = json.loads(live.stdout)
        self.assertEqual(live_data["lanes"], ["lane-h1"])
        self.assertEqual(json.loads(a.read_text())["coordinator"], live_data["target"]["id"])
        self.assertEqual(json.loads(a.read_text())["coordinator_workspace"], "session:proj")
        self.assertEqual(json.loads(other.read_text())["coordinator"], "w1:p2")

    def test_herdr_refuses_flag_like_session_value_and_unsupported_agent(self) -> None:
        for bad_session in (
            {"source": "herdr:claude", "agent": "claude", "kind": "id", "value": "--dangerously-inject"},
            {"source": "herdr:unknown", "agent": "unknown-agent", "kind": "id", "value": "sess-1"},
        ):
            herdr = self.default_herdr_state()
            herdr["panes"]["w1:p1"]["agent_session"] = bad_session
            self.write_herdr(herdr)
            res = self.run_handoff("w1:p1", "--yes")
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("not a lane result", res.stderr)
            self.assertEqual(self.read_rex()["start_count"], 0)

    def test_rex_cross_session_strict_scope_handoff(self) -> None:
        rex = self.default_rex_state()
        rex["sessions"]["session:other"] = {"label": "other"}
        rex["blocks"]["block:caller-elsewhere"] = {
            "session": "session:other", "window_id": "window:other", "label": "elsewhere",
            "process": {"last_exit": None}, "resume_records": [], "status_records": [],
        }
        self.write_rex(rex)

        # Caller is in session:other (REX_BLOCK set), handing off block:coord in session:proj.
        res = self.run_handoff("block:coord", "--yes", "--json", REX_BLOCK="block:caller-elsewhere")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(self.read_herdr()["start_count"], 1)

    def test_preflight_failure_does_not_stop_source(self) -> None:
        # Unknown target --workspace fails before stopping source.
        res = self.run_handoff("block:coord", "--yes", "--workspace", "does-not-exist")
        self.assertNotEqual(res.returncode, 0)
        self.assertEqual(self.read_rex()["mutations"], [])
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # Missing cwd on disk fails before stopping source.
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["resume_records"][0]["cwd"] = str(self.tmp / "gone-dir")
        self.write_rex(rex)
        res_cwd = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res_cwd.returncode, 0)
        self.assertEqual(self.read_rex()["mutations"], [])
        self.assertEqual(self.read_herdr()["start_count"], 0)

    # 7. Regression tests ---------------------------------------------------------------------------

    def test_rex_macos_login_parent_layout_succeeds_without_ctrl_d(self) -> None:
        rex = self.default_rex_state()
        block = rex["blocks"]["block:coord"]
        block["process"] = {
            "child": {"pid": 100, "name": "login", "user_id": 501, "cwd": str(self.cwd)},
            "ancestors": [
                {"pid": 101, "name": "zsh", "user_id": 501},
                {"pid": 100, "name": "login", "user_id": 501},
            ],
            "foreground": {"pid": 102, "name": "node", "user_id": 501, "cwd": str(self.cwd)},
            "last_exit": None,
        }
        block["post_exit_process"] = {
            "child": {"pid": 100, "name": "login", "user_id": 501, "cwd": str(self.cwd)},
            "ancestors": [{"pid": 100, "name": "login", "user_id": 501}],
            "foreground": {"pid": 101, "name": "zsh", "user_id": 501, "cwd": str(self.cwd)},
            "last_exit": None,
        }
        block["resume_records"][0]["program"] = "pi"
        block["resume_records"][0]["command"] = ["pi", "--session", "/tmp/pi-sess.jsonl"]
        block["resume_records"][0]["owner"] = {"pid": 102, "name": "node"}
        block["status_records"] = [{"app": "pi", "state": "idle", "owner": {"pid": 102, "name": "node"}}]
        self.write_rex(rex)

        res = self.run_handoff("block:coord", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        rex_after = self.read_rex()
        self.assertIn("block:coord", rex_after["blocks"])
        self.assertEqual(rex_after["blocks"]["block:coord"]["keys_sent"], ["ctrl+c"])
        self.assertNotIn("ctrl+d", rex_after["blocks"]["block:coord"]["keys_sent"])
        self.assertEqual(self.read_herdr()["start_count"], 1)

    def test_never_sends_ctrl_d_when_harness_exits_on_ctrl_c(self) -> None:
        # (a) Rex harness exits on the 2nd ctrl+c -> never sends ctrl+d.
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["stop_behavior"] = "exit_on_second_ctrl_c"
        self.write_rex(rex)
        res = self.run_handoff("block:coord", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(self.read_rex()["blocks"]["block:coord"]["keys_sent"], ["ctrl+c", "ctrl+c"])
        self.assertEqual(self.read_herdr()["start_count"], 1)

        # (b) Rex harness exits on 1st ctrl+c but resume record stays -> refuses WITHOUT sending ctrl+d to zsh!
        self.write_herdr(self.default_herdr_state())
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["stop_behavior"] = "exit_keep_resume"
        self.write_rex(rex)
        res_keep = self.run_handoff("block:coord", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_keep.returncode, 0)
        self.assertEqual(self.read_rex()["blocks"]["block:coord"]["keys_sent"], ["ctrl+c"])
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (c) Herdr harness exits on the 2nd ctrl+c -> never sends ctrl+d.
        self.write_rex(self.default_rex_state())
        herdr = self.default_herdr_state()
        herdr["panes"]["w1:p1"]["stop_behavior"] = "exit_on_second_ctrl_c"
        self.write_herdr(herdr)
        res_h = self.run_handoff("w1:p1", "--yes", "--json")
        self.assertEqual(res_h.returncode, 0, res_h.stderr)
        self.assertEqual(self.read_herdr()["panes"]["w1:p1"]["keys_sent"], ["ctrl+c", "ctrl+c"])
        self.assertEqual(self.read_rex()["start_count"], 1)

        # (d) Herdr harness exits on 1st ctrl+c but agent_session stays -> refuses WITHOUT sending ctrl+d to zsh!
        self.write_rex(self.default_rex_state())
        herdr = self.default_herdr_state()
        herdr["panes"]["w1:p1"]["stop_behavior"] = "exit_keep_session"
        self.write_herdr(herdr)
        res_hk = self.run_handoff("w1:p1", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_hk.returncode, 0)
        self.assertEqual(self.read_herdr()["panes"]["w1:p1"]["keys_sent"], ["ctrl+c"])
        self.assertEqual(self.read_rex()["start_count"], 0)

        # (e) Harness genuinely stays running after 2nd ctrl+c -> sends ctrl+d and succeeds.
        self.write_herdr(self.default_herdr_state())
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["stop_behavior"] = "exit_on_ctrl_d"
        self.write_rex(rex)
        res_d = self.run_handoff("block:coord", "--yes", "--grace", "0.6", "--json")
        self.assertEqual(res_d.returncode, 0, res_d.stderr)
        self.assertEqual(self.read_rex()["blocks"]["block:coord"]["keys_sent"], ["ctrl+c", "ctrl+c", "ctrl+d"])
        self.assertEqual(self.read_herdr()["start_count"], 1)

    def test_rex_unrelated_root_program_status_does_not_block(self) -> None:
        # (a) Unrelated root record (different owner pid AND different app) must NOT block handoff.
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["post_exit_status_records"] = [
            {"app": "shell-integration", "state": "idle", "owner": {"pid": 100, "name": "zsh"}},
        ]
        self.write_rex(rex)
        res = self.run_handoff("block:coord", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(self.read_herdr()["start_count"], 1)

        # (b) Source's own root record (matching app even without matching owner pid) STILL blocks.
        self.write_herdr(self.default_herdr_state())
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["post_exit_status_records"] = [
            {"app": "shell-integration", "state": "idle", "owner": {"pid": 100, "name": "zsh"}},
            {"app": "claude-code", "state": "idle"},
        ]
        self.write_rex(rex)
        res_own_app = self.run_handoff("block:coord", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_own_app.returncode, 0)
        self.assertEqual(self.read_herdr()["start_count"], 0)

        # (c) Root record owned by source.owner_pid STILL blocks even under a wrapper app name.
        self.write_herdr(self.default_herdr_state())
        rex = self.default_rex_state()
        rex["blocks"]["block:coord"]["post_exit_status_records"] = [
            {"app": "wrapper", "state": "idle", "owner": {"pid": 200, "name": "claude"}},
        ]
        self.write_rex(rex)
        res_own_pid = self.run_handoff("block:coord", "--yes", "--grace", "0.15")
        self.assertNotEqual(res_own_pid.returncode, 0)
        self.assertEqual(self.read_herdr()["start_count"], 0)

    def test_herdr_create_failure_never_leaks_rex_env_secrets(self) -> None:
        # (a) Failing `herdr tab create` echoes raw stderr with --env secret -> handoff suppresses it.
        herdr = self.default_herdr_state()
        herdr["fail_create_stderr"] = "error: invalid value 'SECRET_TOKEN=never-print-this-env' for '--env <KEY=VALUE>'"
        self.write_herdr(herdr)
        res_tab = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res_tab.returncode, 0)
        self.assertIn("exit 2", res_tab.stderr)
        self.assertNotIn("SECRET_TOKEN", res_tab.stdout + res_tab.stderr)
        self.assertNotIn("never-print-this-env", res_tab.stdout + res_tab.stderr)

        # (b) Failing `herdr workspace create` echoes raw stderr with --env secret -> handoff suppresses it.
        self.write_rex(self.default_rex_state())
        herdr_empty = self.default_herdr_state()
        herdr_empty["workspaces"] = {}
        herdr_empty["panes"] = {}
        herdr_empty["fail_create_stderr"] = "error: rejected --env SECRET_TOKEN=never-print-this-env"
        self.write_herdr(herdr_empty)
        res_ws = self.run_handoff("block:coord", "--yes")
        self.assertNotEqual(res_ws.returncode, 0)
        self.assertIn("exit 2", res_ws.stderr)
        self.assertNotIn("SECRET_TOKEN", res_ws.stdout + res_ws.stderr)
        self.assertNotIn("never-print-this-env", res_ws.stdout + res_ws.stderr)

    def test_codex_resume_flag_clears_positional_allowlist(self) -> None:
        rex = self.read_rex()
        rex["blocks"]["block:coord"]["resume_records"][0]["program"] = "codex"
        rex["blocks"]["block:coord"]["resume_records"][0]["command"] = [
            "codex", "resume", "--last", "my secret prompt",
        ]
        self.write_rex(rex)

        res = self.run_handoff("block:coord", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertEqual(data["command"], ["codex", "resume", "--last", "<redacted>"])
        self.assertNotIn("my secret prompt", res.stdout + res.stderr)

    def test_leading_dash_labels_are_sanitized_for_rex(self) -> None:
        # (a) Leading '-' pane label into existing Rex session.
        herdr = self.default_herdr_state()
        herdr["panes"]["w1:p1"]["label"] = "-evil-flag"
        self.write_herdr(herdr)
        res = self.run_handoff("w1:p1", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        rex_after = self.read_rex()
        starts = [m for m in rex_after["mutations"] if m["op"] == "start"]
        self.assertEqual(len(starts), 1)
        self.assertEqual(starts[0]["label"], "handoff-evil-flag")
        self.assertFalse(starts[0]["label"].startswith("-"))

        # (b) Leading '-' workspace label and pane label creating a new Rex session.
        rex = self.default_rex_state()
        rex["sessions"] = {}
        rex["blocks"] = {}
        self.write_rex(rex)
        herdr = self.default_herdr_state()
        herdr["workspaces"]["w1"]["label"] = "-bad-ws"
        herdr["panes"]["w1:p1"]["label"] = "--flag"
        self.write_herdr(herdr)
        res_new = self.run_handoff("w1:p1", "--yes", "--json")
        self.assertEqual(res_new.returncode, 0, res_new.stderr)
        rex_after = self.read_rex()
        new_sid = json.loads(res_new.stdout)["target"]["workspace_id"]
        self.assertEqual(rex_after["sessions"][new_sid]["label"], "handoff-bad-ws")
        starts = [m for m in rex_after["mutations"] if m["op"] == "start"]
        self.assertEqual(starts[0]["label"], "handoff-flag")

    def test_unmatched_target_workspace_creates_new_instead_of_reusing_first(self) -> None:
        # (a) Rex -> Herdr: existing Herdr workspace has a different label -> creates a new dedicated workspace.
        herdr = self.default_herdr_state()
        herdr["workspaces"] = {"w1": {"label": "lane-other"}}
        herdr["panes"] = {}
        self.write_herdr(herdr)
        res = self.run_handoff("block:coord", "--yes", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertEqual(data["target"]["workspace_id"], "w2")
        herdr_after = self.read_herdr()
        self.assertEqual(herdr_after["workspaces"]["w2"]["label"], "project")
        self.assertEqual([m["op"] for m in herdr_after["mutations"] if m["op"] in ("workspace_create", "tab_create")],
                         ["workspace_create"])

        # (b) Herdr -> Rex: existing Rex session has a different label -> creates a new dedicated session.
        self.write_herdr(self.default_herdr_state())
        rex = self.default_rex_state()
        rex["sessions"] = {"session:lane": {"label": "lane-other"}}
        rex["blocks"] = {}
        self.write_rex(rex)
        res_r = self.run_handoff("w1:p1", "--yes", "--json")
        self.assertEqual(res_r.returncode, 0, res_r.stderr)
        data_r = json.loads(res_r.stdout)
        new_sid = data_r["target"]["workspace_id"]
        self.assertNotEqual(new_sid, "session:lane")
        rex_after = self.read_rex()
        self.assertEqual(rex_after["sessions"][new_sid]["label"], "project")


class SharedResumeCoreTest(unittest.TestCase):
    """`mux handoff` and `lane start --resume` share one per-kind resume argv (mux_lane.sessions)."""

    def test_herdr_resume_command_uses_the_lane_resume_argv(self) -> None:
        sys.path.insert(0, str(ROOT / "mux/lib"))
        from mux_dispatch import handoff
        from mux_lane.sessions import resume_argv
        for agent, kind in (("claude", "claude"), ("codex", "codex"), ("pi", "pi"), ("antigravity-cli", "agy")):
            built = handoff.build_herdr_resume_command({"agent": agent, "kind": "id", "source": "x", "value": "s-1"})
            self.assertEqual(built, (kind, [kind, *resume_argv(kind, "s-1")]))
        self.assertIsNone(handoff.build_herdr_resume_command({"agent": "bash", "kind": "id", "value": "s-1"}))


if __name__ == "__main__":
    unittest.main()
