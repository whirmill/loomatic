#!/usr/bin/env python3
"""`lane start --resume`, `lane suspend` and `lane resume` against the fake rex, fake agent and lane
runner of test_lane_rex.py and a fake herdr (Herdr lanes and coordinators, `resume --to herdr`).

Covers: the per-kind resume argv, its flags only from the start record, a lane's `wrapped` resume record; the
session ID kept out of logs, the ledger and the output; the snapshot round trip (0600, redacted, no env); the
refusal of a working lane without --interrupt; the lane session hook (what it records, through the installed hook
commands) and Codex/agy lanes on Rex resumed from it, refused without it (skipped with --skip-unresumable); Herdr
lanes (agent_session of their kind; a working one refused, interrupted, its mux-jobs left alone) and coordinators
(the handoff core) suspended and resumed, a mixed snapshot resumed each on its own multiplexer; the self-kill
refusal and --exclude-self; a coordinator Rex already restored adopted (no second one), one never stopped never
started again (on Rex or Herdr); a dry resume that changes nothing; blocks re-resolved by label; plain-shell cleanup
that spares a user's same-label shell; a lane keeping the coordinator that kept running; progress saved for a retry;
clean errors when Rex is unreachable; armed watches; a successful interrupt; same-mux and cross-mux (--to herdr)
resume; the exit-69 placeholder helper. No live Rex, Herdr or agent is touched.
"""
from __future__ import annotations

import io
import json
import os
import shlex
import stat
import subprocess
import sys
import time
import unittest
from contextlib import redirect_stderr
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(ROOT / "mux/lib"))
import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_rex import CALLER, LANE, SESSION, LaneRexBase  # noqa: E402

import mux_shared  # noqa: E402
from lane_auth.grants import record_allow  # noqa: E402
from mux_lane.errors import LaneError  # noqa: E402
from mux_lane.sessions import resume_argv, session_from_command, session_from_records, valid_session  # noqa: E402
from mux_lane.suspend import lane_workspace  # noqa: E402
from gate_python import system_path  # noqa: E402
from test_lane_authority import lane_authority  # noqa: E402
from test_lane_delegated_grants import load_forge_lanes  # noqa: E402

LANE_SESSION = "0d5c7c1e-lane-a-session"
CODEX_SESSION = "019a7c1e-codex-thread"
AGY_SESSION = "6b2f-agy-conversation"
LANE_SESSION_HOOK = ROOT / "mux/lib/lane_session.py"
COORD_SESSION = "7f00aa11-coordinator-session"
SECRET = "TOPSECRET-token-value"
# A coordinator harness: reports nothing, exits on Ctrl-C (as Claude Code does on a second one).
FAKE_COORDINATOR = r'''#!/usr/bin/env python3
import os, sys, time
from pathlib import Path
inbox = Path(os.environ["FAKE_INPUT"])
print("coordinator ready", flush=True)
while True:
    if "KEY:ctrl+c" in inbox.read_text():
        sys.exit(0)
    time.sleep(0.05)
'''
# agy's login check is `agy models`; everything else is the fake agent.
FAKE_AGY = '#!/bin/sh\nif [ "$1" = models ]; then echo "gemini-3.8"; exit 0; fi\nexec "$(dirname "$0")/claude" "$@"\n'
# Pi's login check with --model is `pi auth check`.
FAKE_PI = ('#!/bin/sh\nif [ "$1 $2" = "auth check" ]; then echo \'{"loggedIn": true}\'; exit 0; fi\n'
           'exec "$(dirname "$0")/claude" "$@"\n')
# Herdr: workspaces, tabs, panes and agents in a JSON file; every call logged. A pane's `agent` is its agent's
# name, `harness` (else `kind`) the harness Herdr detected, `agent_session` what its hook reported, `procs` its
# foreground processes; `stop: "exit"` makes its harness exit on Ctrl-C (agent and session cleared, a shell left);
# `on_escape` is the status an agent's Escape (`agent send-keys`) leaves it in (none: it keeps working).
FAKE_HERDR = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
path = Path(os.environ["FAKE_HERDR_STATE"])
state = json.loads(path.read_text())
args = sys.argv[1:]
state["calls"].append(args)
def out(result):
    path.write_text(json.dumps(state))
    print(json.dumps({"result": result}))
    sys.exit(0)
def fail(code):
    path.write_text(json.dumps(state))
    print(json.dumps({"error": {"code": code}}))
    sys.exit(1)
def pane(workspace, cwd):
    n = state["seq"] = state.get("seq", len(state["panes"])) + 1  # never an ID a closed pane had
    row = {"pane_id": f"w{workspace[1:]}:p{n}", "tab_id": f"{workspace}:t{n}", "workspace_id": workspace, "cwd": cwd}
    state["panes"].append(row)
    return row
verb = tuple(args[:2])
if verb == ("workspace", "list"):
    out({"workspaces": state["workspaces"]})
if verb == ("workspace", "create"):
    ws = f"w{len(state['workspaces']) + 1}"
    state["workspaces"].append({"workspace_id": ws, "label": args[args.index("--label") + 1]})
    row = pane(ws, args[args.index("--cwd") + 1])
    out({"workspace": {"workspace_id": ws}, "tab": {"tab_id": row["tab_id"]}, "root_pane": {"pane_id": row["pane_id"]}})
if verb == ("tab", "create"):
    row = pane(args[args.index("--workspace") + 1], args[args.index("--cwd") + 1])
    out({"tab": {"tab_id": row["tab_id"]}, "root_pane": {"pane_id": row["pane_id"]}})
if verb == ("pane", "rename"):
    next(p for p in state["panes"] if p["pane_id"] == args[2])["label"] = args[3]
    out({})
if verb == ("pane", "run"):
    next(p for p in state["panes"] if p["pane_id"] == args[2]).setdefault("typed", []).append(args[3])
    out({})
if verb == ("pane", "list"):
    out({"panes": state["panes"]})
def find(pane_id):
    return next((p for p in state["panes"] if p["pane_id"] == pane_id), None)
if verb == ("pane", "get"):
    row = find(args[2])
    out({"pane": row}) if row else fail("pane_not_found")
if verb == ("pane", "process-info"):
    row = find(args[args.index("--pane") + 1])
    if row is None:
        fail("pane_not_found")
    out({"process_info": {"shell_pid": 100, "foreground_processes": row.get("procs") or [{"pid": 100, "name": "zsh"}]}})
if verb == ("pane", "send-keys"):
    row = find(args[2])
    if row is None:
        fail("pane_not_found")
    row.setdefault("keys", []).extend(args[3:])
    if "ctrl+c" in args[3:] and row.get("stop") == "exit":
        for key in ("agent", "harness", "kind", "agent_session", "procs"):
            row.pop(key, None)
        row["status"] = "unknown"
    out({})
if verb == ("agent", "send-keys"):
    row = next((p for p in state["panes"] if args[2] in (p.get("agent"), p["pane_id"])), None)
    if row is None:
        fail("agent_not_found")
    row.setdefault("keys", []).extend(args[3:])
    if "escape" in args[3:] and row.get("on_escape"):
        row["status"] = row.pop("on_escape")
    out({})
if verb == ("pane", "close"):
    row = find(args[2])
    if row is None:
        fail("pane_not_found")
    state["panes"].remove(row)
    out({})
if verb == ("agent", "wait"):
    row = next((p for p in state["panes"] if args[2] in (p.get("agent"), p["pane_id"])), None)
    out({"agent": {"agent_status": row.get("status", "idle")}}) if row else fail("agent_not_found")
if verb == ("agent", "start"):
    row = next(p for p in state["panes"] if p["pane_id"] == args[args.index("--pane") + 1])
    row.update(agent=args[2], status="idle", argv=args[args.index("--") + 1:], kind=args[args.index("--kind") + 1])
    out({"agent": {"name": args[2], "pane_id": row["pane_id"]}})
if verb == ("agent", "get"):
    row = next((p for p in state["panes"] if (p.get("agent") or p.get("harness"))
                and args[2] in (p.get("agent"), p["pane_id"])), None)
    if row is None:
        fail("agent_not_found")
    out({"agent": {"name": row.get("agent"), "pane_id": row["pane_id"], "workspace_id": row.get("workspace_id"),
                   "agent": row.get("harness") or row.get("kind"), "agent_status": row.get("status", "idle"),
                   "agent_session": row.get("agent_session"), "cwd": row.get("cwd"),
                   "foreground_cwd": row.get("cwd")}})
if verb == ("agent", "read"):
    print("  Opus 5.5 · Claude Max")
    sys.exit(0)
fail("unexpected")
'''
# `lane` with hooks for a race: HOOK_MODEL_LINE runs while a start settles (in model_line, after its
# record and send marker are written), HOOK_AFTER_START once a start returned (to resume): Python, given `name`.
HOOKED_LANE = r'''import os, runpy, sys
sys.dont_write_bytecode = True
LANE = os.environ["HOOKED_LANE_TARGET"]
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(LANE)), "lib"))
import mux_lane.starting as starting
from mux_lane.state import state_path
real_model_line, real_start = starting.model_line, starting.start
def model_line(name, *args, **kwargs):
    if os.environ.get("HOOK_MODEL_LINE"):
        exec(os.environ["HOOK_MODEL_LINE"], {"name": name, "state_path": state_path})
    return real_model_line(name, *args, **kwargs)
def start(args):
    code = real_start(args)
    if os.environ.get("HOOK_AFTER_START"):
        exec(os.environ["HOOK_AFTER_START"], {"name": args.name, "state_path": state_path})
    return code
starting.model_line, starting.start = model_line, start
if os.environ.get("HOOK_SETUP"):
    exec(os.environ["HOOK_SETUP"], {})
sys.argv = [LANE, *sys.argv[1:]]
runpy.run_path(LANE, run_name="__main__")
'''
# A `lane wait` on a lane (by its command line) that, stopped, takes a second to flush the delivery it printed
# (FLUSH: the <lane>.sent to write) and exits: what suspend must wait for before it reads pending again.
SLOW_FLUSH_WAIT = r'''import os, signal, sys, time
from pathlib import Path
def stop(*_):
    time.sleep(1.0)
    Path(os.environ["SENT"]).write_text(Path(os.environ["FLUSH"]).read_text())
    sys.exit(5)
signal.signal(signal.SIGTERM, stop)
Path(os.environ["READY"]).write_text("ready")
while True:
    time.sleep(0.05)
'''


class SessionCoreTest(unittest.TestCase):
    """The per-kind argv and the session read back from a resume command (in process)."""

    def test_per_kind_resume_argv(self) -> None:
        self.assertEqual(resume_argv("claude", "s-1"), ["--resume", "s-1"])
        self.assertEqual(resume_argv("pi", "s-1"), ["--session", "s-1"])
        self.assertEqual(resume_argv("codex", "s-1"), ["resume", "s-1"])
        self.assertEqual(resume_argv("agy", "s-1"), ["--conversation", "s-1"])
        self.assertEqual(resume_argv("pi", "/home/me/.pi/agent/sessions/x.jsonl")[1], "/home/me/.pi/agent/sessions/x.jsonl")
        for bad in ("-x", "--last", "a b", "a\nb", "", "x" * 600):
            self.assertFalse(valid_session(bad), bad)
            with self.assertRaises(ValueError):
                resume_argv("claude", bad)
        with self.assertRaises(ValueError):
            resume_argv("bash", "s-1")

    def test_a_wrapped_record_still_yields_the_session_and_nothing_else(self) -> None:
        wrapped = {"chosen": True, "untrusted_reason": "wrapped", "program": "claude",
                   "command": ["claude", "--resume", LANE_SESSION, "--permission-mode", "bypassPermissions",
                               "--append-system-prompt", SECRET]}
        self.assertEqual(session_from_records("claude", [wrapped]), LANE_SESSION)
        self.assertEqual(session_from_command("claude", ["/usr/local/bin/claude", f"--resume={LANE_SESSION}"]), LANE_SESSION)
        self.assertEqual(session_from_command("claude", ["claude", "-r", LANE_SESSION]), LANE_SESSION)
        self.assertEqual(session_from_command("pi", ["pi", "--session", LANE_SESSION]), LANE_SESSION)
        self.assertEqual(session_from_command("codex", ["codex", "resume", LANE_SESSION, "-m", "x"]), LANE_SESSION)
        self.assertEqual(session_from_command("codex", ["codex", "resume", "--all", LANE_SESSION]), LANE_SESSION)
        self.assertIsNone(session_from_command("codex", ["codex", "resume", "--last"]))
        self.assertIsNone(session_from_command("codex", ["codex", "resume", "-m", "x", LANE_SESSION]))
        self.assertIsNone(session_from_command("codex", ["codex", "resume"]))
        self.assertEqual(session_from_command("agy", ["agy", "--conversation", LANE_SESSION]), LANE_SESSION)
        self.assertIsNone(session_from_command("claude", ["claude", "--resume", "--model"]))
        self.assertIsNone(session_from_command("claude", ["claude", "--", "--resume", "x"]))
        self.assertIsNone(session_from_records("pi", [wrapped]), "another harness's record is not this lane's")
        self.assertEqual(session_from_records("claude", [{"chosen": False, "program": "claude", "command": ["claude", "--resume", "old"]},
                                                         wrapped]), LANE_SESSION, "the chosen record first")

    def test_the_placeholder_helper_exits_69(self) -> None:
        err = io.StringIO()
        with redirect_stderr(err), self.assertRaises(SystemExit) as done:
            mux_shared.not_implemented("another example", "rex", "https://example.invalid/issues/1",
                                       prog="lane suspend")
        self.assertEqual(done.exception.code, 69)
        lines = err.getvalue().splitlines()
        self.assertEqual(lines[0], "lane suspend: not implemented yet on rex: another example")
        self.assertEqual(lines[1], "lane suspend: issue: https://example.invalid/issues/1")
        self.assertIn("not a lane result", lines[2])
        err = io.StringIO()
        with redirect_stderr(err), self.assertRaises(SystemExit) as done:
            mux_shared.not_implemented("an example", "herdr", prog="lane suspend")
        self.assertEqual(done.exception.code, 69)
        lines = err.getvalue().splitlines()
        self.assertEqual(lines[0], "lane suspend: not implemented yet on herdr: an example")
        self.assertIn("not a lane result", lines[1], "no issue line without an issue")
        self.assertEqual(len(lines), 2)


class LaneSessionHookTest(unittest.TestCase):
    """The lane session hook (mux/lib/lane_session.py) through the hook commands the bootstrap installs
    (harness_config.lane_session_command), in a temporary home: what it records, and that it never fails."""

    def setUp(self) -> None:
        import tempfile
        from harness_config import HOOK_PYTHON, LANE_SESSION as HOOK
        self.tmp = Path(tempfile.mkdtemp(prefix="lane-session-hook-"))
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(self.tmp)], check=False))
        self.home = self.tmp / "home"
        (self.home / HOOK).parent.mkdir(parents=True)
        (self.home / HOOK).write_bytes(LANE_SESSION_HOOK.read_bytes())
        (self.home / HOOK_PYTHON).parent.mkdir(parents=True)
        (self.home / HOOK_PYTHON).symlink_to(sys.executable)
        self.lanes = self.home / ".local/state/lane"
        self.lanes.mkdir(parents=True)
        for name, kind in (("lane-x", "codex"), ("lane-g", "agy")):
            (self.lanes / f"{name}.lane").write_text(json.dumps({"kind": kind, "generation": f"gen-{name}",
                                                                 "pane_id": f"block:{name}"}))

    def run_hook(self, harness: str, payload: object, lane: str | None, **env: str) -> subprocess.CompletedProcess[str]:
        from harness_config import lane_session_command
        base = {"PATH": system_path(), "HOME": str(self.home)}
        if lane:
            base.update(LOOMATIC_LANE=lane, LOOMATIC_LANE_GENERATION=f"gen-{lane}")
        raw = payload if isinstance(payload, str) else json.dumps(payload)
        return subprocess.run(["sh", "-c", lane_session_command(self.home, harness)], input=raw, text=True,
                              capture_output=True, env={**base, **env}, timeout=30, cwd=self.tmp)

    def session(self, lane: str) -> dict | None:
        path = self.lanes / f"{lane}.session"
        return json.loads(path.read_text()) if path.exists() else None

    def test_the_lanes_own_harness_records_its_session_0600(self) -> None:
        done = self.run_hook("codex", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION,
                                       "cwd": "/home/example-user/tree"}, "lane-x")
        self.assertEqual((done.returncode, done.stdout, done.stderr), (0, "", ""))
        data = self.session("lane-x")
        self.assertEqual((data["harness"], data["session"], data["generation"], data["cwd"], data["pane_id"]),
                         ("codex", CODEX_SESSION, "gen-lane-x", "/home/example-user/tree", "block:lane-x"))
        self.assertEqual(stat.S_IMODE((self.lanes / "lane-x.session").stat().st_mode), 0o600)
        # Codex passes CODEX_THREAD_ID to its own hooks too: equal to its session, it is still the lane's.
        done = self.run_hook("codex", {"hook_event_name": "SessionStart", "session_id": "019b-after-clear"},
                             "lane-x", CODEX_THREAD_ID="019b-after-clear")
        self.assertEqual(self.session("lane-x")["session"], "019b-after-clear", "a newer report replaces it")
        done = self.run_hook("agy", {"conversationId": AGY_SESSION}, "lane-g")
        self.assertEqual((done.returncode, done.stdout), (0, "{}\n"))
        self.assertEqual(self.session("lane-g")["session"], AGY_SESSION)

    def test_only_the_lane_name_records(self) -> None:
        """The hook reads LOOMATIC_LANE and LOOMATIC_LANE_GENERATION; a former DOTFILES_LANE* (a lane started before
        the rename) records nothing. Mutation caught: reading a name or a generation from the former variables."""
        from unittest import mock
        import lane_session
        payload = json.dumps({"hook_event_name": "SessionStart", "session_id": CODEX_SESSION})
        with mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.home / ".local/state")}):
            for env in ({"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_GENERATION": "gen-lane-x"},
                        {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_GENERATION": "gen-lane-x", "DOTFILES_LANE": "lane-g",
                         "DOTFILES_LANE_GENERATION": "older"}):
                with self.subTest(env=env):
                    self.assertEqual(lane_session.record("codex", payload, env), self.lanes / "lane-x.session")
                    (self.lanes / "lane-x.session").unlink()
            for env in ({"DOTFILES_LANE": "lane-x", "DOTFILES_LANE_GENERATION": "gen-lane-x"},
                        {"LOOMATIC_LANE": "lane-x", "DOTFILES_LANE_GENERATION": "gen-lane-x"}):
                with self.subTest(env=env):
                    self.assertIsNone(lane_session.record("codex", payload, env))
                    self.assertIsNone(self.session("lane-x"))

    def test_nothing_else_is_recorded_and_the_harness_never_fails(self) -> None:
        cases = [
            ("codex", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION}, None, {}),  # not a lane
            ("codex", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION}, "lane-x",
             {"CODEX_THREAD_ID": "parent"}),  # a Codex nested in the lane
            ("codex", {"hook_event_name": "Stop", "session_id": CODEX_SESSION}, "lane-x", {}),  # another event
            ("codex", {"hook_event_name": "SessionStart", "session_id": "--last"}, "lane-x", {}),  # an option
            ("codex", {"hook_event_name": "SessionStart", "session_id": "a b"}, "lane-x", {}),
            ("codex", "not json", "lane-x", {}),
            ("codex", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION}, "lane-g", {}),  # agy's lane
            ("codex", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION}, "lane-x",
             {"LOOMATIC_LANE_GENERATION": "older"}),  # another generation
            ("codex", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION}, "lane-nope", {}),
            ("agy", {"conversationId": AGY_SESSION}, "lane-g", {"ANTIGRAVITY_CONVERSATION_ID": "parent"}),
            ("agy", {"conversationId": ""}, "lane-g", {}),
            ("agy", [], "lane-g", {}),
        ]
        for harness, payload, lane, env in cases:
            with self.subTest(harness=harness, payload=payload, lane=lane, env=env):
                done = self.run_hook(harness, payload, lane, **env)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertEqual(done.stdout, "{}\n" if harness == "agy" else "")
                self.assertIsNone(self.session("lane-x"))
                self.assertIsNone(self.session("lane-g"))
        from harness_config import HOOK_PYTHON
        (self.home / HOOK_PYTHON).unlink()  # no interpreter: nothing recorded, never a refusal
        for harness, lane in (("codex", "lane-x"), ("agy", "lane-g")):
            done = self.run_hook(harness, {"session_id": CODEX_SESSION, "conversationId": AGY_SESSION}, lane)
            self.assertEqual((done.returncode, done.stdout), (0, "{}\n" if harness == "agy" else ""))
        self.assertEqual(list(self.lanes.glob("*.session")), [])


class LaneSuspendBase(LaneRexBase):
    def setUp(self) -> None:
        super().setUp()
        for name, body in (("agy", FAKE_AGY), ("pi", FAKE_PI), ("coordinator", FAKE_COORDINATOR)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)

    # fixtures -----------------------------------------------------------------------------------------

    def change(self, edit) -> None:
        state = self.rex_state()
        edit(state)
        self.state.write_text(json.dumps(state))

    def rex(self, *args: str) -> str:
        done = subprocess.run([str(self.bin / "rex"), *args], env=self.env(), text=True, capture_output=True,
                              timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        return done.stdout

    def coordinator(self, label: str = "coord") -> str:
        """A coordinator block running a harness with a chosen, trusted resume record (an env secret too)."""
        opened = json.loads(self.rex("window", "new", label, "-s", SESSION, "-c", str(self.cwd), "--focus=false",
                                     "--json", "--", str(self.bin / "coordinator")))
        block = opened["block_ids"][0]
        self.rex("block", "rename", block, label)
        pid = self.rex_state()["blocks"][block]["pid"]
        record = {"chosen": True, "trusted": True, "program": "claude", "cwd": str(self.cwd),
                  "command": ["claude", "--resume", COORD_SESSION, "--append-system-prompt", SECRET],
                  "env": [f"API_TOKEN={SECRET}"], "owner": {"pid": pid, "name": "claude"}}
        self.change(lambda state: state["blocks"][block].update(resume_records=[record]))
        deadline = time.monotonic() + 10
        while "coordinator ready" not in self.screen(block) and time.monotonic() < deadline:
            time.sleep(0.05)
        return block

    def lane_with_session(self, name: str, coordinator: str, *extra: str, kind: str = "claude",
                          session: str = LANE_SESSION, mode: str = "idle") -> dict:
        done = self.lane("start", name, "--kind", kind, "--cwd", str(self.cwd), "--allow", "merge", *extra,
                         FAKE_AGENT_MODE=mode, REX_BLOCK=coordinator)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence(name))
        record = self.record(name)
        wrapped = {"chosen": True, "untrusted_reason": "wrapped", "program": kind, "cwd": str(self.cwd),
                   "command": [kind, *resume_argv(kind, session), "--append-system-prompt", SECRET]}
        self.change(lambda state: state["blocks"][record["pane_id"]].update(resume_records=[wrapped]))
        return record

    def live_block(self, block: str, label: str, argv: list[str], records: list[dict] | None = None, *,
                   cwd: Path | None = None, session: str = SESSION, starting: bool = False) -> None:
        """A block Rex restored after a restart: its own process (a harness, or a plain shell)."""
        child = subprocess.Popen(argv, start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        hygiene.register_group(child.pid)
        self.addCleanup(lambda: (hygiene.kill(child.pid, group=True), child.wait()))
        self.change(lambda state: (state["blocks"].__setitem__(block, {
            "window_id": f"window:{block[-4:]}", "session": session, "label": label, "pid": child.pid,
            "resume_records": records or [], "cwd": str(cwd) if cwd else None, "starting": starting}),
            state["pids"].append(child.pid)))

    def fake_herdr(self) -> tuple[dict, Path]:
        """A fake herdr with one workspace labeled like the test's Rex session: (its env, its state file)."""
        herdr_bin = self.tmp / "fake-herdr"
        herdr_bin.mkdir()
        (herdr_bin / "herdr").write_text(FAKE_HERDR)
        (herdr_bin / "herdr").chmod(0o755)
        herdr_state = self.tmp / "herdr.json"
        herdr_state.write_text(json.dumps({"workspaces": [{"workspace_id": "w1", "label": "test"}], "panes": [],
                                           "calls": []}))
        return {"PATH": system_path(herdr_bin, self.bin), "FAKE_HERDR_STATE": str(herdr_state)}, herdr_state

    def herdr_world(self, *, lane_session: dict | None = None) -> tuple[dict, Path]:
        """A fake herdr running a Claude Code coordinator (pane w1:p1, unnamed, exits on Ctrl-C) and the Herdr lane
        lane-h for it (pane w1:p2), each with the agent_session its hook reported; lane-h's start record.
        `lane_session`: lane-h's agent_session instead (an empty dict: none)."""
        env, herdr_state = self.fake_herdr()
        state = json.loads(herdr_state.read_text())
        state["seq"] = 10
        state["panes"] = [
            {"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": str(self.cwd), "label": "coord",
             "harness": "claude", "status": "idle", "stop": "exit", "procs": [{"pid": 4242, "name": "claude"}],
             "agent_session": {"source": "herdr:claude", "agent": "claude", "kind": "id", "value": COORD_SESSION}},
            {"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "cwd": str(self.cwd), "label": "lane-h",
             "agent": "lane-h", "kind": "claude", "status": "idle",
             "agent_session": ({"source": "herdr:claude", "agent": "claude", "kind": "id", "value": LANE_SESSION}
                               if lane_session is None else lane_session or None)}]
        herdr_state.write_text(json.dumps(state))
        self.herdr_backend_lane_record("lane-h", "w1:p2", coordinator="w1:p1")
        return env, herdr_state

    def edit_snapshot(self, edit) -> None:
        data = json.loads(self.snapshot().read_text())
        edit(data)
        self.snapshot().write_text(json.dumps(data))

    def mutating_calls(self, since: int) -> list[list[str]]:
        """The rex calls after the first `since` that change something (a dry run makes none)."""
        changing = (["block", "close"], ["window", "new"], ["new"], ["send-key"], ["block", "rename"], ["api", "call"])
        return [call for call in self.calls()[since:] if any(call[:len(verb)] == verb for verb in changing)]

    def arm(self, *argv: str, block: str, marker: str) -> subprocess.Popen:
        """A foreground `lane wait` or `lane watch` armed by `block`, once its pid file exists."""
        armed = subprocess.Popen([sys.executable, str(LANE), *argv, "--foreground", "--timeout-min", "5"],
                                 env=self.env(REX_BLOCK=block), text=True, stdout=subprocess.PIPE,
                                 stderr=subprocess.STDOUT, start_new_session=True)
        self.addCleanup(lambda: (hygiene.end_group(armed) if armed.poll() is None else None, armed.stdout.close()))
        deadline = time.monotonic() + 20
        while not (self.lanes / marker).exists() and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue((self.lanes / marker).exists(), marker)
        return armed

    def snapshot(self) -> Path:
        return self.lanes / ".suspend" / "snapshot.json"

    def window_news(self) -> list[list[str]]:
        return [call for call in self.calls() if call[:2] == ["window", "new"] or call[:1] == ["new"]]

    def alive(self, block: str) -> bool:
        pid = self.rex_state()["blocks"].get(block, {}).get("pid")
        if not pid:
            return False
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
        return bool(state) and not state.startswith("Z")

    def no_session_ids_outside_records(self, *outputs: str) -> None:
        """The session IDs are in the start records and the 0600 snapshot only: not in a log, the ledger, a
        lane directory or any output."""
        for path in self.lanes.rglob("*"):
            if path.is_file() and path.suffix != ".lane" and ".suspend" not in path.parts:
                text = path.read_text(errors="replace")
                for session in (LANE_SESSION, COORD_SESSION):
                    self.assertNotIn(session, text, path)
        for text in outputs:
            for session in (LANE_SESSION, COORD_SESSION):
                self.assertNotIn(session, text)


class LaneStartResumeTest(LaneSuspendBase):
    def test_start_resume_per_kind_with_flags_only_from_the_start(self) -> None:
        expected = {
            "claude": ["--resume", "s-claude", "--permission-mode", "bypassPermissions", "--no-chrome",
                       "--model", "fable", "--effort", "high"],
            "codex": ["resume", "s-codex", "--dangerously-bypass-approvals-and-sandbox",
                      "--dangerously-bypass-hook-trust", "-m", "fable", "-c", "model_reasoning_effort=high"],
            "pi": ["--session", "s-pi", "--model", "fable", "--thinking", "high"],
            # agy also gets the session-only settings every agy lane does: resuming adds no more than a start.
            "agy": ["--conversation", "s-agy", "--dangerously-skip-permissions", "--settings", '{"agentMode":""}',
                    "--model", "fable", "--effort", "high"],
        }
        outputs = []
        for kind, argv in expected.items():
            name = f"lane-{kind}"
            done = self.lane("start", name, "--kind", kind, "--cwd", str(self.cwd), "--model", "fable",
                             "--effort", "high", "--resume", f"s-{kind}",
                             FAKE_AGENT_MODE="silent" if kind == "codex" else "idle")
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence(name))
            self.assertIn("resuming its session", done.stdout)
            record = self.record(name)
            seen = self.agent_env(record["pane_id"])
            self.assertEqual(seen["argv"], argv, kind)
            self.assertEqual(seen["LOOMATIC_LANE"], name)
            self.assertEqual((record["resume"], record["model"], record["effort"]), (f"s-{kind}", "fable", "high"))
            outputs.append(done.stdout + done.stderr)
        for path in self.lanes.rglob("*"):  # the IDs are in the start records only
            if path.is_file() and path.suffix != ".lane":
                self.assertFalse(any(f"s-{kind}" in path.read_text(errors="replace") for kind in expected), path)
        self.assertFalse(any(f"s-{kind}" in text for text in outputs for kind in expected))
        events = [json.loads(line) for line in (self.lanes / "lane-claude.events").read_text().splitlines()]
        starts = [event for event in events if event.get("ev") == "start"]
        self.assertEqual(len(starts), 1)
        self.assertIs(starts[0].get("resumed"), True)

    def test_a_bad_session_is_refused_before_anything(self) -> None:
        for bad in ("--last", "a b"):
            done = self.lane("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd), "--resume", bad)
            self.assertEqual(done.returncode, 2, done.stderr)
        self.assertFalse((self.lanes / "lane-x.lane").exists())
        self.assertEqual(self.window_news(), [])


class LaneSuspendTest(LaneSuspendBase):
    def test_suspend_and_resume_on_rex_round_trip(self) -> None:
        coord = self.coordinator()
        old = self.lane_with_session("lane-a", coord, "--model", "fable", "--effort", "high")
        dry = self.lane("suspend", "--all")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would suspend lane lane-a", dry.stdout)
        self.assertIn(f"would suspend coordinator {coord}", dry.stdout)
        self.assertTrue((self.lanes / "lane-a.lane").exists())
        self.assertFalse(self.snapshot().exists())
        self.assertTrue(self.alive(coord))

        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("lane-a: pane", done.stdout)
        self.assertIn(f"coordinator {coord}: stopped", done.stdout)
        self.assertFalse((self.lanes / "lane-a.lane").exists(), "a normal close released the lane")
        self.assertTrue((self.lanes / "lane-a.released").exists())
        self.assertNotIn(old["pane_id"], self.rex_state()["blocks"])
        self.assertFalse(self.alive(coord), "the coordinator was stopped")
        self.assertIn(["send-key", "-b", coord, "ctrl+c"], [c[:4] for c in self.calls() if c[:1] == ["send-key"]])
        # The snapshot: 0600 in a 0700 directory, with the sessions and the start flags, no env, no secret.
        mode = stat.S_IMODE(self.snapshot().stat().st_mode)
        self.assertEqual(mode, 0o600)
        self.assertEqual(stat.S_IMODE(self.snapshot().parent.stat().st_mode), 0o700)
        raw = self.snapshot().read_text()
        self.assertNotIn(SECRET, raw)
        self.assertNotIn('"env"', raw)
        snap = json.loads(raw)
        [lane] = snap["lanes"]
        self.assertEqual((lane["session"], lane["model"], lane["effort"], lane["allow"]),
                         (LANE_SESSION, "fable", "high", ["merge"]))
        [coordinator] = snap["coordinators"]
        self.assertEqual(coordinator["session"], COORD_SESSION)
        self.assertEqual(coordinator["command"][:3], ["claude", "--resume", COORD_SESSION])
        self.assertIn("<redacted>", coordinator["command"])
        again = self.lane("suspend", "--all", "--yes")
        self.assertEqual(again.returncode, 1)
        self.assertIn("a suspend snapshot is pending", again.stderr)

        before = len(self.window_news())
        dry = self.lane("resume")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would start lane-a on rex", dry.stdout)
        self.assertEqual(len(self.window_news()), before, "a dry run starts nothing")

        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        news = self.window_news()[before:]
        self.assertEqual(len(news), 2, "one coordinator and one lane, nothing else")
        coordinator_now = next(line.split()[3] for line in back.stdout.splitlines()
                               if line.startswith(f"coordinator {coord}: started"))
        self.assertEqual(self.agent_env(coordinator_now)["argv"], ["--resume", COORD_SESSION])
        self.assertIn(f"closed coordinator {coord}'s old block (a plain shell)", back.stdout)
        self.assertNotIn(coord, self.rex_state()["blocks"])
        record = self.record("lane-a")
        self.assertEqual(record["coordinator"], coordinator_now)
        self.assertNotEqual(record["generation"], old["generation"])
        seen = self.agent_env(record["pane_id"])
        self.assertEqual(seen["argv"], ["--resume", LANE_SESSION, "--permission-mode", "bypassPermissions",
                                        "--no-chrome", "--model", "fable", "--effort", "high"])
        self.assertEqual((seen["LOOMATIC_LANE"], seen["LOOMATIC_LANE_ALLOW"], seen["LOOMATIC_LANE_GENERATION"]),
                         ("lane-a", "merge", record["generation"]))
        self.assertIn(f"re-arm in {coordinator_now}: lane watch lane-a", back.stdout)
        self.assertFalse(self.snapshot().exists())
        self.assertEqual(len(list((self.lanes / ".suspend").glob("resumed-*.json"))), 1)
        self.no_session_ids_outside_records(dry.stdout, done.stdout, done.stderr, back.stdout, back.stderr)

    def delivered_unread(self, name: str, coordinator: str) -> Path:
        """The lane's result, printed to its coordinator by a wait and not read: owed until `result`/`ack`."""
        result = self.tmp / f"{name}.md"
        sent = self.lane("send", name, f"work:0.3:{result}:RESULT: done", "--until-file", str(result),
                         "--timeout-min", "1", REX_BLOCK=coordinator)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("RESULT: done", sent.stdout)
        return result

    def marks(self, name: str, coordinator: str) -> list[str]:
        rows = {row["lane"]: row for row in json.loads(self.lane("status", "--json", REX_BLOCK=coordinator).stdout)}
        return rows[name]["marks"]

    def acks(self, name: str) -> list[dict]:
        rows = [json.loads(line) for line in (self.lanes / f"{name}.events").read_text().splitlines()]
        return [row for row in rows if row.get("ev") == "ack"]

    def test_an_unacked_result_stays_pending_across_suspend_and_resume(self) -> None:
        # A live check found it: suspend's close used to acknowledge it, so the resumed lane lost it.
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        result = self.delivered_unread("lane-a", coord)
        self.assertIn("RESULT UNACKED", self.marks("lane-a", coord))
        note = "note: 1 result(s) not acknowledged yet: they stay pending after resume: lane-a"
        dry = self.lane("suspend", "--all")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn(note, dry.stdout, "a note, not a refusal")
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn(note, done.stdout)
        self.assertEqual(self.acks("lane-a"), [], "suspend's close acknowledges nothing")
        self.assertEqual(stat.S_IMODE(self.snapshot().stat().st_mode), 0o600)
        raw = self.snapshot().read_text()
        self.assertNotIn(SECRET, raw)
        self.assertNotIn('"env"', raw)
        [lane] = json.loads(raw)["lanes"]
        self.assertEqual(lane["pending"]["delivered"]["line"], "RESULT: done")
        for session in (LANE_SESSION, COORD_SESSION):  # session IDs never enter the pending delivery
            self.assertNotIn(session, json.dumps(lane["pending"]))

        dry_back = self.lane("resume")
        self.assertEqual(dry_back.returncode, 0, dry_back.stdout + dry_back.stderr)
        self.assertIn("its unacknowledged result pending again", dry_back.stdout)
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn("lane-a: its unacknowledged result is pending again: read it with lane result lane-a",
                      back.stdout)
        now = self.record("lane-a")["coordinator"]
        self.assertNotEqual(now, coord)
        rows = {row["lane"]: row for row in json.loads(self.lane("status", "--json", REX_BLOCK=now).stdout)}
        self.assertIn("RESULT UNACKED", rows["lane-a"]["marks"])
        self.assertEqual(rows["lane-a"]["result_file"], str(result))
        watch = self.lane("watch", "lane-a", "--timeout-min", "1", "--foreground", REX_BLOCK=now)
        self.assertEqual(watch.returncode, 2, watch.stdout + watch.stderr)
        self.assertIn("not armed (not a lane result)", watch.stdout)
        self.assertIn("lane-a: 'RESULT: done' told", watch.stdout)
        wait = self.lane("wait", "lane-a", "--until-file", str(result), "--timeout-min", "1", "--foreground",
                         REX_BLOCK=now)
        self.assertEqual(wait.returncode, 2, wait.stdout + wait.stderr)
        self.assertFalse((self.lanes / "lane-a.watch").exists() or (self.lanes / "lane-a.pid").exists())
        read = self.lane("result", "lane-a", REX_BLOCK=now)
        self.assertEqual(read.returncode, 0, read.stdout + read.stderr)
        self.assertIn("RESULT: done", read.stdout)
        self.assertEqual([row.get("via") for row in self.acks("lane-a")], ["result"])
        self.assertNotIn("RESULT UNACKED", self.marks("lane-a", now))
        self.no_session_ids_outside_records(dry.stdout, done.stdout, done.stderr, back.stdout, back.stderr,
                                            watch.stdout, wait.stdout, read.stdout)

    def suspended_with_pending(self) -> tuple[str, Path]:
        """lane-a suspended (with its coordinator) holding a delivered, unacknowledged result: (coordinator,
        its result file)."""
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        result = self.delivered_unread("lane-a", coord)
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("pending", json.loads(self.snapshot().read_text())["lanes"][0])
        return coord, result

    def hooked(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        """`lane` with a race's hooks (HOOKED_LANE)."""
        tool = self.tmp / "hooked-lane.py"
        tool.write_text(HOOKED_LANE)
        return self.lane(*args, tool=tool, HOOKED_LANE_TARGET=str(LANE), **env)

    def acknowledged_while_suspended(self, command: str) -> None:
        # `lane ack` or `lane result` while suspended; resume used to write the old record back.
        self.suspended_with_pending()
        read = self.lane(command, "lane-a")
        self.assertEqual(read.returncode, 0, read.stdout + read.stderr)
        self.assertEqual([row.get("via") for row in self.acks("lane-a")], [command])
        dry = self.lane("resume")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would start lane-a", dry.stdout)
        self.assertNotIn("pending again", dry.stdout, "a dry run never claims an acknowledged result is owed")
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertNotIn("pending again", back.stdout)
        self.assertIn("lane-a: its result was acknowledged while it was suspended: nothing pending", back.stdout)
        now = self.record("lane-a")["coordinator"]
        self.assertNotIn("RESULT UNACKED", self.marks("lane-a", now))
        self.assertFalse((self.lanes / "lane-a.sent").exists(), "a resumed lane starts with no send")
        self.assertEqual(len(self.acks("lane-a")), 1, "acknowledged once")

    def test_a_result_acked_while_suspended_is_not_owed_again(self) -> None:
        self.acknowledged_while_suspended("ack")

    def test_a_result_read_while_suspended_is_not_owed_again(self) -> None:
        self.acknowledged_while_suspended("result")

    def test_a_send_while_the_resumed_lane_settles_keeps_its_marker(self) -> None:
        # A send landing after the start (while it settles) was overwritten by the restore.
        _, result = self.suspended_with_pending()
        later = self.tmp / "next.md"
        hook = ("import json, time\n"
                f"state_path(name, '.sent').write_text(json.dumps({{'time': time.time(), 'send': 'concurrent', "
                f"'file': {str(later)!r}}}))\n"
                "record = json.loads(state_path(name, '.lane').read_text())\n"
                f"record['result_file'] = {str(later)!r}\n"
                "state_path(name, '.lane').write_text(json.dumps(record))\n")
        back = self.hooked("resume", "--yes", HOOK_MODEL_LINE=hook)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn("lane-a: its unacknowledged result is pending again", back.stdout)
        sent = json.loads((self.lanes / "lane-a.sent").read_text())
        self.assertEqual(sent.get("send"), "concurrent", "the later send's marker is kept")
        self.assertEqual(self.record("lane-a")["result_file"], str(later))
        self.assertNotEqual(str(later), str(result))

    def test_a_lane_restarted_once_resume_started_it_is_left_alone(self) -> None:
        # A lane of that name closed and started again by someone else after resume's start returned.
        self.suspended_with_pending()
        hook = ("import json\n"
                "record = json.loads(state_path(name, '.lane').read_text())\n"
                "record.update(generation='someone-else', started=record['started'] + 1)\n"
                "record.pop('result_file', None)\n"
                "state_path(name, '.lane').write_text(json.dumps(record))\n"
                "state_path(name, '.sent').unlink(missing_ok=True)\n")
        back = self.hooked("resume", "--yes", HOOK_AFTER_START=hook)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertFalse((self.lanes / "lane-a.sent").exists(), "nothing written onto another start")
        record = self.record("lane-a")
        self.assertEqual(record["generation"], "someone-else")
        self.assertNotIn("result_file", record)

    def test_resume_notes_the_delivered_result_file_over_the_snapshot_one(self) -> None:
        # The delivery's file is the one owed (a later wait's), not the start record's older one.
        _, result = self.suspended_with_pending()
        self.assertEqual(json.loads(self.snapshot().read_text())["lanes"][0]["pending"]["delivered"]["file"],
                         str(result))
        self.edit_snapshot(lambda data: data["lanes"][0].update(result_file=str(self.tmp / "older.md")))
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(self.record("lane-a")["result_file"], str(result))

    def test_a_restore_that_cannot_write_says_so_and_the_lane_runs(self) -> None:
        # The OSError fallback of the restore.
        _, result = self.suspended_with_pending()
        setup = ("import mux_lane.suspend as suspend\n"
                 "real = suspend.write_json\n"
                 "def write_json(path, data, **options):\n"
                 "    if str(path).endswith('.sent'):\n"
                 "        raise OSError(28, 'No space left on device')\n"
                 "    return real(path, data, **options)\n"
                 "suspend.write_json = write_json\n")
        back = self.hooked("resume", "--yes", HOOK_SETUP=setup)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertNotIn("Traceback", back.stderr)
        self.assertIn(f"lane-a: its unacknowledged result could not be made pending again ([Errno 28] No space "
                      f"left on device): read it in {result}", back.stdout)
        self.assertTrue((self.lanes / "lane-a.lane").exists(), "the lane runs")
        self.assertFalse((self.lanes / "lane-a.sent").exists())

    def test_a_pending_that_is_no_delivery_record_restores_nothing(self) -> None:
        # A hand-edited snapshot is no traceback.
        self.suspended_with_pending()
        self.edit_snapshot(lambda data: data["lanes"][0].update(pending="garbage"))
        dry = self.lane("resume")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertNotIn("pending again", dry.stdout)
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertNotIn("Traceback", back.stderr)
        self.assertTrue((self.lanes / "lane-a.lane").exists())
        self.assertFalse((self.lanes / "lane-a.sent").exists())

    def test_suspend_waits_for_a_stopped_wait_to_flush_its_delivery(self) -> None:
        # A wait stopped while it flushes the result it printed; suspend read pending before it exited.
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        self.delivered_unread("lane-a", coord)
        sent = self.lanes / "lane-a.sent"
        flushed = self.tmp / "flushed.sent"
        flushed.write_text(sent.read_text())
        before = json.loads(sent.read_text())
        before.pop("delivered")  # as before the wait flushed what it printed
        sent.write_text(json.dumps(before))
        fake = self.tmp / "fake-wait" / "lane"
        fake.parent.mkdir()
        fake.write_text(SLOW_FLUSH_WAIT)
        ready = self.tmp / "wait-ready"
        child = subprocess.Popen([sys.executable, str(fake), "wait", "lane-a"], start_new_session=True,
                                 env={**self.env(), "SENT": str(sent), "FLUSH": str(flushed), "READY": str(ready)},
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        hygiene.register_group(child.pid)
        self.addCleanup(lambda: (hygiene.kill(child.pid, group=True), child.wait()))
        deadline = time.monotonic() + 10
        while not ready.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        (self.lanes / "lane-a.pid").write_text(json.dumps({"pid": child.pid, "lane": "lane-a"}))
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("not acknowledged yet", done.stdout, "nothing owed when the plan was read")
        self.assertEqual(child.wait(timeout=10), 5)
        [lane] = json.loads(self.snapshot().read_text())["lanes"]
        self.assertEqual(lane.get("pending", {}).get("delivered", {}).get("line"), "RESULT: done",
                         "read again once the stopped wait flushed and exited")

    def test_a_suspend_without_unacked_results_notes_nothing_and_resume_restores_nothing(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        self.delivered_unread("lane-a", coord)
        self.assertEqual(self.lane("ack", "lane-a", REX_BLOCK=coord).returncode, 0)
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("not acknowledged yet", done.stdout)
        self.assertNotIn("pending", json.loads(self.snapshot().read_text())["lanes"][0])
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertNotIn("pending again", back.stdout)
        now = self.record("lane-a")["coordinator"]
        self.assertNotIn("RESULT UNACKED", self.marks("lane-a", now))
        self.assertFalse((self.lanes / "lane-a.sent").exists(), "a resumed lane starts with no send")

    def test_suspend_leaves_the_lanes_mux_jobs_as_they_are(self) -> None:
        # Unlike close: nothing is refused, stopped, deleted or moved; resume finds its jobs where they were.
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        jobs = self.state_home / "mux-job/rex"
        jobs.mkdir(parents=True, mode=0o700)
        sleeper = subprocess.run([sys.executable, "-c", "import subprocess; print(subprocess.Popen(['sleep', '120'], "
                                  "start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).pid)"],
                                 capture_output=True, text=True, check=True)
        pid = int(sleeper.stdout)
        self.addCleanup(lambda: subprocess.run(["kill", "-9", f"-{pid}"], capture_output=True, check=False))
        now = time.time()
        for name, extra in (("build", {"state": "running", "runner_pid": pid, "job_pgid": pid}),
                            ("ok", {"state": "done", "exit_code": 0, "ended_at": now}),
                            ("lint", {"state": "failed", "exit_code": 1, "ended_at": now})):
            (jobs / f"{name}.json").write_text(json.dumps({"name": name, "token": name, "owner_lane": "lane-a",
                                                           "started_at": now - 60, **extra}))
            (jobs / f"{name}.log").write_text("output\n")
        before = sorted(path.name for path in jobs.iterdir())
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("mux-job", done.stdout)
        self.assertEqual(sorted(path.name for path in jobs.iterdir()), before)
        os.kill(pid, 0)  # still running
        self.assertFalse((self.lanes / "lane-a/jobs").exists())

    def test_the_users_close_still_acknowledges_an_unread_result(self) -> None:
        # Normal lane close still acknowledges delivered results; only suspend's own close leaves the result pending.
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        self.delivered_unread("lane-a", coord)
        closed = self.lane("close", "lane-a", REX_BLOCK=coord)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertEqual([row.get("via") for row in self.acks("lane-a")], ["close"])

    def test_a_restored_coordinator_is_adopted_and_plain_shells_are_closed(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        done = self.lane("suspend", "lane-a", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        # A Rex restart: new block IDs; the coordinator resumed natively (its trusted record), the lane's block a
        # plain shell (a wrapped harness never resumes), both found by label.
        restored = {"chosen": True, "trusted": True, "program": "claude", "cwd": str(self.cwd),
                    "command": ["claude", "--resume", COORD_SESSION]}
        self.live_block("block:90-restored", "coord", [sys.executable, "-c", "import time; time.sleep(600)"],
                        [restored])
        shell = ["/bin/sh", "-c", "while :; do sleep 1; done"]
        self.live_block("block:91-shell", "lane-a", shell, cwd=self.cwd)
        # Never the lane's: a user's shell labeled like it in another directory, or in another Rex session, and
        # a block still starting (no process, no exit yet).
        elsewhere = self.tmp / "elsewhere"
        elsewhere.mkdir()
        self.change(lambda state: state.__setitem__("sessions", [{"session_id": SESSION, "label": "test"},
                                                                 {"session_id": "session:02-other", "label": "other"}]))
        self.live_block("block:92-user", "lane-a", shell, cwd=elsewhere)
        self.live_block("block:93-other", "lane-a", shell, cwd=self.cwd, session="session:02-other")
        self.live_block("block:94-starting", "lane-a", shell, cwd=self.cwd, starting=True)
        # A dry run adopts and closes nothing: it says what it would do.
        calls = len(self.calls())
        dry = self.lane("resume")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn(f"coordinator {coord}: would adopt block:90-restored (already running)", dry.stdout)
        self.assertIn("would close block:91-shell: lane-a's old block (a plain shell)", dry.stdout)
        self.assertIn("would start lane-a on rex", dry.stdout)
        self.assertEqual(self.mutating_calls(calls), [])
        self.assertTrue(self.snapshot().exists())
        self.assertNotIn('"resumed"', self.snapshot().read_text())
        self.assertTrue({coord, "block:90-restored", "block:91-shell"} <= set(self.rex_state()["blocks"]))
        before = len(self.window_news())
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn(f"coordinator {coord}: adopted block:90-restored (already running)", back.stdout)
        self.assertEqual(len(self.window_news()) - before, 1, "only the lane: no second coordinator")
        self.assertIn("closed lane-a's old block (a plain shell)", back.stdout)
        blocks = self.rex_state()["blocks"]
        self.assertNotIn("block:91-shell", blocks)
        self.assertIn("block:90-restored", blocks)
        for kept in ("block:92-user", "block:93-other", "block:94-starting"):
            self.assertIn(kept, blocks, "a user's shell is never closed")
        self.assertEqual(self.mutating_calls(calls).count(["block", "close", "block:91-shell"]), 1)
        self.assertEqual(self.record("lane-a")["coordinator"], "block:90-restored")

    def test_a_working_lane_is_refused_without_interrupt(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        result = self.tmp / "r.md"
        sent = self.lane("send", "lane-a", f"work:120:{result}:RESULT: done", "--no-wait", REX_BLOCK=coord)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        done = self.lane("suspend", "lane-a", "--yes", "--wait-settled", "0.5")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("lane-a still working after 0.5 s; nothing was stopped", done.stderr)
        self.assertIn("not a lane result", done.stderr)
        self.assertTrue((self.lanes / "lane-a.lane").exists())
        self.assertFalse(self.snapshot().exists())
        self.assertTrue(self.alive(coord))
        interrupted = self.lane("suspend", "lane-a", "--yes", "--wait-settled", "0", "--interrupt",
                                LANE_SUSPEND_INTERRUPT_S="1")
        # The fake agent ignores Escape mid-turn: the interrupt is sent, the lane still works, nothing is closed.
        self.assertIn(["send-key", "-b", self.record("lane-a")["pane_id"], "escape"],
                      [c[:4] for c in self.calls() if c[:1] == ["send-key"]])
        self.assertEqual(interrupted.returncode, 1, interrupted.stdout + interrupted.stderr)
        self.assertTrue((self.lanes / "lane-a.lane").exists())

    def hook(self, harness: str, name: str, payload: dict, **env: str) -> subprocess.CompletedProcess[str]:
        """The lane session hook as the lane's own harness runs it: in the lane's environment, the payload on stdin."""
        record = self.record(name)
        base = {"PATH": system_path(), "HOME": str(self.home), "XDG_STATE_HOME": str(self.state_home),
                "LOOMATIC_LANE": name, "LOOMATIC_LANE_GENERATION": record["generation"]}
        return subprocess.run([sys.executable, str(LANE_SESSION_HOOK), harness], input=json.dumps(payload),
                              env={**base, **env}, text=True, capture_output=True, timeout=30)

    def codex_and_agy_lanes(self, coordinator: str = CALLER) -> Path:
        """lane-c (Claude Code, with its block's record), lane-x (Codex) and lane-g (agy, in another worktree)."""
        self.lane_with_session("lane-c", coordinator)
        done = self.lane("start", "lane-x", "--kind", "codex", "--cwd", str(self.cwd), "--model", "fable",
                         FAKE_AGENT_MODE="silent", REX_BLOCK=coordinator)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        other = self.tmp / "agy-tree"
        other.mkdir()
        done = self.lane("start", "lane-g", "--kind", "agy", "--cwd", str(other), REX_BLOCK=coordinator)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-g"))
        return other

    def test_codex_and_agy_on_rex_resume_the_session_their_hook_recorded(self) -> None:
        coord = self.coordinator()
        other = self.codex_and_agy_lanes(coord)
        hooked = self.hook("codex", "lane-x", {"hook_event_name": "SessionStart", "source": "startup",
                                               "session_id": CODEX_SESSION, "cwd": str(self.cwd)})
        self.assertEqual((hooked.returncode, hooked.stdout), (0, ""))
        hooked = self.hook("agy", "lane-g", {"conversationId": AGY_SESSION, "transcriptPath": "/x"})
        self.assertEqual((hooked.returncode, hooked.stdout.strip()), (0, "{}"))
        self.assertEqual(stat.S_IMODE((self.lanes / "lane-x.session").stat().st_mode), 0o600)
        dry = self.lane("suspend", "--all", REX_BLOCK="block:none")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        for name in ("lane-c", "lane-x", "lane-g"):
            self.assertIn(f"would suspend lane {name}:", dry.stdout)
        done = self.lane("suspend", "--all", "--yes", REX_BLOCK="block:none")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("not implemented", done.stdout + done.stderr)
        sessions = {lane["name"]: lane["session"] for lane in json.loads(self.snapshot().read_text())["lanes"]}
        self.assertEqual(sessions, {"lane-c": LANE_SESSION, "lane-x": CODEX_SESSION, "lane-g": AGY_SESSION})
        for name in sessions:
            self.assertFalse((self.lanes / f"{name}.lane").exists(), name)
        back = self.lane("resume", "--yes", REX_BLOCK="block:none", FAKE_AGENT_MODE="silent")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        codex = self.agent_env(self.record("lane-x")["pane_id"])["argv"]
        self.assertEqual(codex[:2], ["resume", CODEX_SESSION])
        self.assertIn("fable", codex, "its flags from the start record")
        agy = self.record("lane-g")
        self.assertEqual(self.agent_env(agy["pane_id"])["argv"][:2], ["--conversation", AGY_SESSION])
        self.assertEqual(agy["cwd"], os.path.realpath(other))  # macOS: /var is /private/var
        self.no_session_ids_outside_records(dry.stdout, done.stdout, done.stderr, back.stdout, back.stderr)
        for text in (dry.stdout, done.stdout, done.stderr, back.stdout, back.stderr):
            self.assertNotIn(CODEX_SESSION, text)
            self.assertNotIn(AGY_SESSION, text)

    def test_codex_and_agy_without_a_hook_session_are_refused_unless_skipped(self) -> None:
        self.codex_and_agy_lanes()
        # Not the lane's own: a nested Codex (its parent's CODEX_THREAD_ID), a Codex report in the agy lane, an
        # agy report of another generation.
        self.hook("codex", "lane-x", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION},
                  CODEX_THREAD_ID="parent-thread")
        self.hook("codex", "lane-g", {"hook_event_name": "SessionStart", "session_id": CODEX_SESSION})
        self.hook("agy", "lane-g", {"conversationId": AGY_SESSION}, LOOMATIC_LANE_GENERATION="older")
        self.assertFalse((self.lanes / "lane-x.session").exists())
        self.assertFalse((self.lanes / "lane-g.session").exists())
        refused = self.lane("suspend", "--all", "--yes", REX_BLOCK="block:none")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertNotIn("not implemented", refused.stderr)
        self.assertIn("not a lane result", refused.stderr)
        self.assertIn("lane lane-x (codex): its lane session hook recorded no session (Codex writes it at "
                      "SessionStart", refused.stderr)
        self.assertIn("codex resume <session-id>", refused.stderr)
        self.assertIn("lane lane-g (agy): its lane session hook recorded no session", refused.stderr)
        self.assertIn("agy --conversation <conversation-id>", refused.stderr)
        self.assertTrue((self.lanes / "lane-c.lane").exists())
        self.assertFalse(self.snapshot().exists())
        skipped = self.lane("suspend", "--all", "--yes", "--skip-unresumable", REX_BLOCK="block:none")
        self.assertEqual(skipped.returncode, 0, skipped.stdout + skipped.stderr)
        self.assertFalse((self.lanes / "lane-c.lane").exists())
        self.assertTrue((self.lanes / "lane-x.lane").exists(), "the Codex lane keeps running")
        self.assertTrue((self.lanes / "lane-g.lane").exists(), "the agy lane keeps running")
        self.assertIn(f"coordinator {CALLER} keeps running: its lanes lane-g, lane-x are not suspended", skipped.stdout)
        # Resumed from another terminal: the lane keeps the coordinator that kept running, not the caller.
        back = self.lane("resume", "--yes", REX_BLOCK="block:none")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(self.record("lane-c")["coordinator"], CALLER)
        self.assertEqual(self.record("lane-c")["coordinator_workspace"], SESSION)
        self.assertIn(f"re-arm in {CALLER}: lane watch lane-c", back.stdout)

    def test_a_codex_lane_on_another_machine_is_refused_by_name(self) -> None:
        self.codex_and_agy_lanes()
        record = self.record("lane-x")
        (self.lanes / "lane-x.lane").write_text(json.dumps({**record, "machine": "box2", "target": "me@box"}))
        refused = self.lane("suspend", "lane-x", "--yes", REX_BLOCK="block:none")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("lane lane-x (codex) runs on box2, where its session file is", refused.stderr)

    def test_the_caller_never_stops_itself_unless_excluded(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        refused = self.lane("suspend", "--all", "--yes", REX_BLOCK=coord)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn(f"refused: you run in coordinator {coord}, which this suspend would stop", refused.stderr)
        self.assertTrue((self.lanes / "lane-a.lane").exists())
        self.assertTrue(self.alive(coord))
        done = self.lane("suspend", "--all", "--yes", "--exclude-self", REX_BLOCK=coord)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn(f"coordinator {coord}: left running (--exclude-self)", done.stdout)
        self.assertFalse((self.lanes / "lane-a.lane").exists())
        self.assertTrue(self.alive(coord))
        before = len(self.window_news())
        back = self.lane("resume", "--yes", REX_BLOCK=coord)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn(f"coordinator {coord}: adopted {coord} (already running)", back.stdout)
        self.assertEqual(len(self.window_news()) - before, 1)
        self.assertEqual(self.record("lane-a")["coordinator"], coord)
        self.assertIn(coord, self.rex_state()["blocks"], "its own block is never closed")

    def test_a_coordinator_never_stopped_and_gone_is_not_started_again(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        done = self.lane("suspend", "--all", "--yes", "--exclude-self", REX_BLOCK=coord)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.rex("block", "close", coord)  # its owner closed it meanwhile
        before = len(self.window_news())
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn(f"coordinator {coord}: the suspend did not stop it and its block is gone: not started again",
                      back.stdout)
        self.assertEqual(len(self.window_news()) - before, 1, "only the lane")
        self.assertEqual(self.record("lane-a")["coordinator"], CALLER, "the caller, as a plain start records")
        self.assertFalse(self.snapshot().exists(), "nothing left to resume")

    def test_progress_is_saved_after_each_start_so_a_retry_starts_no_duplicate(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        self.lane_with_session("lane-b", coord, session="1e2f-lane-b-session")
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.edit_snapshot(lambda data: data["lanes"][1].update(session="-bad"))  # lane-b: a ValueError in start
        before = len(self.window_news())
        first = self.lane("resume", "--yes")
        self.assertEqual(first.returncode, 1, first.stdout + first.stderr)
        self.assertNotIn("Traceback", first.stdout + first.stderr)
        self.assertIn("lane-b: not resumed:", first.stdout)
        self.assertIn("resume incomplete: see the lines above (not a lane result)", first.stdout)
        self.assertEqual(len(self.window_news()) - before, 2, "the coordinator and lane-a")
        self.assertFalse((self.lanes / "lane-b.lane").exists())
        snap = json.loads(self.snapshot().read_text())
        self.assertIs(snap["coordinators"][0].get("resumed"), True)
        self.assertEqual([lane.get("resumed") for lane in snap["lanes"]], [True, None])
        self.edit_snapshot(lambda data: data["lanes"][1].update(session="1e2f-lane-b-session"))
        again = self.lane("resume", "--yes")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        self.assertEqual(len(self.window_news()) - before, 3, "lane-b only: no second coordinator")
        self.assertEqual(self.record("lane-b")["coordinator"], snap["coordinators"][0]["now"])
        self.assertFalse(self.snapshot().exists())

    def test_rex_unreachable_is_a_clean_error(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        gone = {"MUX_HANDOFF_REX": str(self.tmp / "no-such-rex")}
        refused = self.lane("suspend", "--all", "--yes", **gone)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertNotIn("Traceback", refused.stderr)
        self.assertIn("not a lane result", refused.stderr)
        self.assertTrue((self.lanes / "lane-a.lane").exists())
        self.assertTrue(self.alive(coord))
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        back = self.lane("resume", "--yes", **gone)
        self.assertEqual(back.returncode, 1, back.stdout + back.stderr)
        self.assertNotIn("Traceback", back.stderr)
        self.assertRegex(back.stderr, r"resume: rex ls --json: .*not a lane result")
        self.assertTrue(self.snapshot().exists())

    def test_a_successful_interrupt_prints_the_continue_prompt_with_its_result_file(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        result = self.tmp / "r.md"
        record = json.loads((self.lanes / "lane-a.lane").read_text())
        (self.lanes / "lane-a.lane").write_text(json.dumps({**record, "result_file": str(result)}))
        sent = self.lane("send", "lane-a", f"work:3:{result}:RESULT: done", "--no-wait", REX_BLOCK=coord)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        done = self.lane("suspend", "lane-a", "--yes", "--wait-settled", "0", "--interrupt",
                         LANE_SUSPEND_INTERRUPT_S="20")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("interrupted mid-turn: lane-a", done.stdout)
        [lane] = json.loads(self.snapshot().read_text())["lanes"]
        self.assertEqual((lane.get("interrupted"), lane.get("result_file")), (True, str(result)))
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        until = shlex.quote(str(result))
        self.assertIn(f"lane-a was interrupted mid-turn: lane send lane-a 'continue' --until-file {until}", back.stdout)

    def test_the_branch_is_recorded_again(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        record = json.loads((self.lanes / "lane-a.lane").read_text())
        (self.lanes / "lane-a.lane").write_text(json.dumps({**record, "branch": "feat/x"}))
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(self.record("lane-a").get("branch"), "feat/x")
        self.assertNotIn("worktree:", back.stdout, "its worktree is never switched")

    def test_an_armed_watch_is_stopped_and_lanes_it_leaves_are_named_to_re_arm(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        self.lane_with_session("lane-b", coord, session="1e2f-lane-b-session")
        wider = self.arm("watch", "lane-a", "lane-b", block=coord, marker="lane-b.watch")
        done = self.lane("suspend", "lane-a", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("armed watch on lane-a lane-b", done.stdout)
        self.assertIn("(re-arm it then for lane-b, which keep running)", done.stdout)
        self.assertIn(f"re-arm now in {coord}: lane watch lane-b (still running; its watch also covered lane-a)",
                      done.stdout)
        self.assertIn(f"coordinator {coord} keeps running: its lanes lane-b are not suspended", done.stdout)
        told = wider.communicate(timeout=30)[0]
        self.assertEqual(wider.returncode, 5, told)
        self.assertIn("replaced by a newer `lane suspend`", told)
        self.assertNotIn("no agent in its pane", told, "no false event about the suspended lane")
        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(self.record("lane-a")["coordinator"], coord)
        self.assertIn(f"re-arm in {coord}: lane watch lane-a", back.stdout)

    def test_a_gone_rex_coordinator_block_is_named_a_block(self) -> None:
        # The Rex side of test_a_gone_herdr_coordinator_pane_is_named_a_pane.
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        self.rex("block", "close", coord)
        done = self.lane("suspend", "--all")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn(f"coordinator {coord}: its block is gone (nothing to stop)", done.stdout)

    def test_suspend_and_resume_keeps_grant_and_expires_and_never_resurrects_expired_or_revoked(self) -> None:
        """PR #135 sec F5 (Rex): `lane suspend`/`resume` preserve `grant` and `expires` on the snapshot and
        resumed records; a resumed lane with an expired or revoked grant holds no grant-derived capability."""
        coord = self.coordinator()
        now = time.time()
        future = now + 3600.0
        past = now - 3600.0
        grants_dir = self.lanes / "grants"
        grants_dir.mkdir(parents=True, exist_ok=True)
        (grants_dir / "G-act.json").write_text(json.dumps({
            "id": "G-act", "issued_at": now - 60, "expires_at": future,
            "capabilities": ["merge"], "repo": "*", "revoked_at": None,
        }))
        (grants_dir / "G-exp.json").write_text(json.dumps({
            "id": "G-exp", "issued_at": past - 3600, "expires_at": past,
            "capabilities": ["merge"], "repo": "*", "revoked_at": None,
        }))
        (grants_dir / "G-rev.json").write_text(json.dumps({
            "id": "G-rev", "issued_at": now - 60, "expires_at": future,
            "capabilities": ["merge"], "repo": "*", "revoked_at": now - 10,
        }))

        for name, session, grant_id, exp in (
            ("lane-act", "0d5c7c1e-lane-act", "G-act", future),
            ("lane-exp", "0d5c7c1e-lane-exp", "G-exp", past),
            ("lane-rev", "0d5c7c1e-lane-rev", "G-rev", future),
        ):
            self.lane_with_session(name, coord, session=session)
            rec_path = self.lanes / f"{name}.lane"
            rec = json.loads(rec_path.read_text())
            rec.update(allow=["merge"], grant=grant_id, expires=exp)
            rec_path.write_text(json.dumps(rec))

        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        snap = json.loads(self.snapshot().read_text())
        by_name = {row["name"]: row for row in snap["lanes"]}
        for name, grant_id in (("lane-act", "G-act"), ("lane-exp", "G-exp"), ("lane-rev", "G-rev")):
            self.assertEqual(by_name[name].get("grant"), grant_id, f"snapshot dropped grant on {name}: {by_name[name]!r}")
            self.assertIsNotNone(by_name[name].get("expires"), f"snapshot dropped expires on {name}: {by_name[name]!r}")

        back = self.lane("resume", "--yes")
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)

        forge_lanes = load_forge_lanes()
        # Active grant: kept time-bound and revocable on the resumed record.
        act_rec = self.record("lane-act")
        self.assertEqual(act_rec.get("grant"), "G-act", f"resumed active lane dropped grant: {act_rec!r}")
        self.assertIsNotNone(act_rec.get("expires"), f"resumed active lane dropped expires: {act_rec!r}")
        self.assertEqual(record_allow(act_rec, mirror=False, state=self.lanes), {"merge"})

        # Expired and revoked grants: resumed lanes must hold NO grant-derived capability.
        for name in ("lane-exp", "lane-rev"):
            rec = self.record(name)
            self.assertEqual(record_allow(rec, mirror=False, state=self.lanes), set(),
                             f"resumed {name} resurrected grant-derived capability: {rec!r}")
            check_env = {
                "XDG_STATE_HOME": str(self.lanes.parent),
                "LOOMATIC_LANE": name,
                "LOOMATIC_LANE_ALLOW": "merge",
                "REX_BLOCK": str(rec["pane_id"]),
            }
            self.assertEqual(lane_authority.lane_allows(check_env)[1], set(),
                             f"text guard must deny resumed {name}: {rec!r}")
            self.assertEqual(forge_lanes.recorded_lane_allow(name, check_env), set(),
                             f"forge.lanes must deny resumed {name}: {rec!r}")

class LaneSuspendOnHerdrTest(LaneSuspendBase):
    def test_a_herdr_backend_lane_and_coordinator_round_trip(self) -> None:
        env, herdr_state = self.herdr_world()
        dry = self.lane("suspend", "--all", **env)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would suspend lane lane-h: claude in", dry.stdout)
        self.assertIn("pane w1:p2, session found", dry.stdout)
        self.assertIn("would suspend coordinator w1:p1: claude", dry.stdout)
        self.assertFalse(self.snapshot().exists())
        self.assertEqual(len(json.loads(herdr_state.read_text())["panes"]), 2, "a dry run stops nothing")

        done = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("coordinator w1:p1: stopped (claude)", done.stdout)
        self.assertFalse((self.lanes / "lane-h.lane").exists(), "a normal close released the lane")
        state = json.loads(herdr_state.read_text())
        self.assertIn(["pane", "close", "w1:p2"], state["calls"])
        [old] = state["panes"]  # the coordinator's pane, a plain shell now
        self.assertEqual((old["pane_id"], old.get("agent_session"), old["keys"][0]), ("w1:p1", None, "ctrl+c"))
        self.assertEqual(stat.S_IMODE(self.snapshot().stat().st_mode), 0o600)
        snap = json.loads(self.snapshot().read_text())
        self.assertEqual(snap["backend"], "herdr")
        [lane] = snap["lanes"]
        self.assertEqual((lane["backend"], lane["session"], lane["session_label"], lane["coordinator"]),
                         ("herdr", LANE_SESSION, "test", "w1:p1"))
        [coordinator] = snap["coordinators"]
        self.assertEqual((coordinator["backend"], coordinator["session"], coordinator["stopped"]),
                         ("herdr", COORD_SESSION, True))

        before = len(json.loads(herdr_state.read_text())["calls"])
        dry = self.lane("resume", **env)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would start claude on herdr", dry.stdout)
        self.assertIn("would start lane-h on herdr", dry.stdout)
        changing = {("tab", "create"), ("workspace", "create"), ("pane", "run"), ("pane", "close"), ("agent", "start")}
        self.assertFalse([c for c in json.loads(herdr_state.read_text())["calls"][before:] if tuple(c[:2]) in changing])

        back = self.lane("resume", "--yes", **env)  # no --to: each comes back on its own multiplexer
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(self.window_news(), [], "nothing on Rex")
        state = json.loads(herdr_state.read_text())
        self.assertIn("closed coordinator w1:p1's old pane (a plain shell)", back.stdout)
        self.assertFalse(any(row["pane_id"] == "w1:p1" for row in state["panes"]))
        [coordinator_now, lane_now] = state["panes"]
        self.assertEqual(coordinator_now["workspace_id"], "w1", "its workspace, found by label")
        self.assertEqual(coordinator_now["typed"], [f" claude --resume {COORD_SESSION}"])
        self.assertEqual(lane_now["argv"], ["--resume", LANE_SESSION, "--permission-mode", "bypassPermissions",
                                            "--no-chrome"])
        record = self.record("lane-h")
        self.assertEqual((record["pane_id"], record["coordinator"], record["workspace_id"], record.get("backend")),
                         (lane_now["pane_id"], coordinator_now["pane_id"], "w1", None))
        self.assertIn(f"re-arm in {coordinator_now['pane_id']}: lane watch lane-h", back.stdout)
        self.assertFalse(self.snapshot().exists())
        self.no_session_ids_outside_records(dry.stdout, done.stdout, done.stderr, back.stdout, back.stderr)

    def set_lane_pane(self, herdr_state: Path, **fields) -> None:
        state = json.loads(herdr_state.read_text())
        next(row for row in state["panes"] if row["pane_id"] == "w1:p2").update(fields)
        herdr_state.write_text(json.dumps(state))

    def test_a_working_herdr_backend_lane_is_refused_without_interrupt_and_an_interrupt_needs_a_continue(self) -> None:
        env, herdr_state = self.herdr_world()
        self.set_lane_pane(herdr_state, status="working")
        done = self.lane("suspend", "lane-h", "--yes", "--wait-settled", "0.5", **env)
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("lane-h still working after 0.5 s; nothing was stopped", done.stderr)
        self.assertIn("not a lane result", done.stderr)
        self.assertTrue((self.lanes / "lane-h.lane").exists())
        self.assertFalse(self.snapshot().exists())
        self.assertEqual(len(json.loads(herdr_state.read_text())["panes"]), 2, "nothing was stopped")
        # An agent that ignores Escape mid-turn: the interrupt is sent through Herdr, the lane still works.
        ignored = self.lane("suspend", "lane-h", "--yes", "--wait-settled", "0", "--interrupt",
                            LANE_SUSPEND_INTERRUPT_S="1", **env)
        self.assertEqual(ignored.returncode, 1, ignored.stdout + ignored.stderr)
        self.assertIn("lane-h still works after an interrupt; nothing was closed", ignored.stderr)
        state = json.loads(herdr_state.read_text())
        self.assertIn(["agent", "send-keys", "lane-h", "escape"], state["calls"])
        self.assertNotIn(["pane", "close", "w1:p2"], state["calls"])
        self.assertTrue((self.lanes / "lane-h.lane").exists())
        self.assertFalse(self.snapshot().exists())
        # One that ends its turn on Escape: suspended, its resume prints the continue prompt with its result file.
        result = self.tmp / "r.md"
        record = self.record("lane-h")
        (self.lanes / "lane-h.lane").write_text(json.dumps({**record, "result_file": str(result)}))
        self.set_lane_pane(herdr_state, on_escape="idle")
        done = self.lane("suspend", "lane-h", "--yes", "--wait-settled", "0", "--interrupt",
                         LANE_SUSPEND_INTERRUPT_S="5", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("interrupted mid-turn: lane-h", done.stdout)
        [lane] = json.loads(self.snapshot().read_text())["lanes"]
        self.assertEqual((lane.get("interrupted"), lane.get("result_file"), lane["backend"]),
                         (True, str(result), "herdr"))
        back = self.lane("resume", "--yes", **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        until = shlex.quote(str(result))
        self.assertIn(f"lane-h was interrupted mid-turn: lane send lane-h 'continue' --until-file {until}", back.stdout)

    def test_suspend_leaves_a_herdr_backend_lanes_mux_jobs_as_they_are(self) -> None:
        # As on Rex: nothing is refused, stopped, deleted or moved (unlike close).
        env, _ = self.herdr_world()
        jobs = self.state_home / "mux-job/herdr"
        jobs.mkdir(parents=True, mode=0o700)
        sleeper = subprocess.run([sys.executable, "-c", "import subprocess; print(subprocess.Popen(['sleep', '120'], "
                                  "start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).pid)"],
                                 capture_output=True, text=True, check=True)
        pid = int(sleeper.stdout)
        self.addCleanup(lambda: subprocess.run(["kill", "-9", f"-{pid}"], capture_output=True, check=False))
        now = time.time()
        for name, extra in (("build", {"state": "running", "runner_pid": pid, "job_pgid": pid, "tab_id": "w1:t9"}),
                            ("ok", {"state": "done", "exit_code": 0, "ended_at": now}),
                            ("lint", {"state": "failed", "exit_code": 1, "ended_at": now})):
            (jobs / f"{name}.json").write_text(json.dumps({"name": name, "token": name, "owner_lane": "lane-h",
                                                           "started_at": now - 60, **extra}))
            (jobs / f"{name}.log").write_text("output\n")
        before = sorted(path.name for path in jobs.iterdir())
        done = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertNotIn("mux-job", done.stdout)
        self.assertEqual(sorted(path.name for path in jobs.iterdir()), before)
        os.kill(pid, 0)  # still running
        self.assertFalse((self.lanes / "lane-h/jobs").exists())

    def test_a_mixed_suspend_resumes_each_on_its_own_multiplexer(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        env, herdr_state = self.herdr_world()
        done = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        snap = json.loads(self.snapshot().read_text())
        self.assertIsNone(snap["backend"], "mixed: each entry names its own")
        self.assertEqual(sorted(c["backend"] for c in snap["coordinators"]), ["herdr", "rex"])
        before = len(self.window_news())
        back = self.lane("resume", "--yes", **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(len(self.window_news()) - before, 2, "the Rex coordinator and lane-a, on Rex")
        self.assertTrue(self.record("lane-a")["pane_id"].startswith("block:"))
        self.assertEqual(self.record("lane-a").get("backend"), "rex")
        state = json.loads(herdr_state.read_text())
        self.assertEqual([row["pane_id"] for row in state["panes"]], ["w1:p11", "w1:p12"], "lane-h's two, on Herdr")
        self.assertEqual(self.record("lane-h")["pane_id"], "w1:p12")

    def test_a_herdr_backend_lane_with_no_session_of_its_kind_is_refused(self) -> None:
        env, herdr_state = self.herdr_world(lane_session={"source": "herdr:codex", "agent": "codex", "kind": "id",
                                                          "value": LANE_SESSION})
        refused = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("lane lane-h (claude): its pane w1:p2 reports no session yet", refused.stderr)
        self.assertIn("claude --resume <session-id>", refused.stderr)
        self.assertNotIn("not implemented yet", refused.stderr)
        self.assertTrue((self.lanes / "lane-h.lane").exists())
        self.assertFalse(self.snapshot().exists())
        self.assertEqual(len(json.loads(herdr_state.read_text())["panes"]), 2, "nothing stopped")
        # The session its start resumed counts, before any report.
        record = self.record("lane-h")
        (self.lanes / "lane-h.lane").write_text(json.dumps({**record, "resume": "5a5a-started-session"}))
        dry = self.lane("suspend", "--all", **env)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would suspend lane lane-h", dry.stdout)

    def test_a_herdr_coordinator_without_agent_session_is_refused(self) -> None:
        env, herdr_state = self.herdr_world()
        state = json.loads(herdr_state.read_text())
        state["panes"][0]["agent_session"] = None
        herdr_state.write_text(json.dumps(state))
        refused = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("unresumable: coordinator w1:p1: refused: Herdr pane w1:p1 has no agent_session record",
                      refused.stderr)
        self.assertTrue((self.lanes / "lane-h.lane").exists())
        skipped = self.lane("suspend", "--all", "--yes", "--skip-unresumable", **env)
        self.assertEqual(skipped.returncode, 0, skipped.stdout + skipped.stderr)
        self.assertIn("skipped w1:p1: left running", skipped.stdout)
        self.assertFalse((self.lanes / "lane-h.lane").exists())
        self.assertEqual(json.loads(herdr_state.read_text())["panes"][0].get("harness"), "claude", "still running")

    def test_a_herdr_coordinator_never_stops_itself_and_is_adopted(self) -> None:
        env, herdr_state = self.herdr_world()
        refused = self.lane("suspend", "--all", "--yes", HERDR_PANE_ID="w1:p1", **env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("refused: you run in coordinator w1:p1", refused.stderr)
        done = self.lane("suspend", "--all", "--yes", "--exclude-self", HERDR_PANE_ID="w1:p1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("coordinator w1:p1: left running (--exclude-self)", done.stdout)
        back = self.lane("resume", "--yes", HERDR_PANE_ID="w1:p1", **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn("coordinator w1:p1: adopted w1:p1 (already running)", back.stdout)
        state = json.loads(herdr_state.read_text())
        self.assertEqual([row["pane_id"] for row in state["panes"]], ["w1:p1", "w1:p11"], "only the lane is new")
        self.assertEqual(self.record("lane-h")["coordinator"], "w1:p1")


    def test_an_unacked_herdr_result_stays_pending_across_suspend_and_resume(self) -> None:
        # The Herdr side of test_an_unacked_result_stays_pending_across_suspend_and_resume.
        env, herdr_state = self.herdr_world()
        own = {"REX_BLOCK": "", "HERDR_PANE_ID": "w1:p1", **env}
        result = self.tmp / "lane-h.md"
        result.write_text("findings\nRESULT: done\n")
        told = self.lane("wait", "lane-h", "--until-file", str(result), "--timeout-min", "0.2", "--foreground", **own)
        self.assertEqual(told.returncode, 0, told.stdout + told.stderr)
        self.assertIn("RESULT: done", told.stdout)
        note = "note: 1 result(s) not acknowledged yet: they stay pending after resume: lane-h"
        done = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn(note, done.stdout)
        self.assertEqual(self.herdr_acks("lane-h"), [], "suspend's close acknowledges nothing")
        [lane] = json.loads(self.snapshot().read_text())["lanes"]
        self.assertEqual(lane["pending"]["delivered"]["line"], "RESULT: done")
        back = self.lane("resume", "--yes", **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn("lane-h: its unacknowledged result is pending again: read it with lane result lane-h",
                      back.stdout)
        now = self.record("lane-h")["coordinator"]
        read = self.lane("result", "lane-h", **{**env, "REX_BLOCK": "", "HERDR_PANE_ID": now})
        self.assertEqual(read.returncode, 0, read.stdout + read.stderr)
        self.assertEqual([row.get("via") for row in self.herdr_acks("lane-h")], ["result"])
        self.no_session_ids_outside_records(done.stdout, done.stderr, back.stdout, back.stderr, read.stdout)

    def herdr_acks(self, name: str) -> list[dict]:
        rows = [json.loads(line) for line in (self.lanes / f"{name}.events").read_text().splitlines()]
        return [row for row in rows if row.get("ev") == "ack"]

    def test_a_gone_herdr_coordinator_is_gone_on_herdr_without_rex(self) -> None:
        # Left running (--exclude-self), then its pane closed; Rex is down: Herdr itself says it is gone.
        env, herdr_state = self.herdr_world()
        done = self.lane("suspend", "--all", "--yes", "--exclude-self", HERDR_PANE_ID="w1:p1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        state = json.loads(herdr_state.read_text())
        state["panes"] = [row for row in state["panes"] if row["pane_id"] != "w1:p1"]
        herdr_state.write_text(json.dumps(state))
        back = self.lane("resume", "--yes", FAKE_REX_STATE=str(self.tmp / "no-rex.json"), **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn("(their coordinator w1:p1 is gone; they report to you now)", back.stdout)
        self.assertNotIn("Rex cannot be asked", back.stdout)

    def test_a_gone_herdr_coordinator_pane_is_named_a_pane(self) -> None:
        env, herdr_state = self.herdr_world()
        state = json.loads(herdr_state.read_text())
        state["panes"] = [row for row in state["panes"] if row["pane_id"] != "w1:p1"]
        herdr_state.write_text(json.dumps(state))
        done = self.lane("suspend", "--all", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("coordinator w1:p1: its pane is gone (nothing to stop)", done.stdout)

    def test_herdr_suspend_and_resume_keeps_grant_and_never_resurrects_expired(self) -> None:
        """PR #135 sec F5 (Herdr): suspending and resuming a Herdr lane carrying an expired grant preserves
        grant metadata and never resurrects grant-derived capabilities."""
        env, _ = self.herdr_world()
        now = time.time()
        past = now - 3600.0
        grants_dir = self.lanes / "grants"
        grants_dir.mkdir(parents=True, exist_ok=True)
        (grants_dir / "G-hexp.json").write_text(json.dumps({
            "id": "G-hexp", "issued_at": past - 3600, "expires_at": past,
            "capabilities": ["merge"], "repo": "*", "revoked_at": None,
        }))
        rec_path = self.lanes / "lane-h.lane"
        rec = json.loads(rec_path.read_text())
        rec.update(allow=["merge"], grant="G-hexp", expires=past)
        rec_path.write_text(json.dumps(rec))

        done = self.lane("suspend", "--all", "--yes", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        snap = json.loads(self.snapshot().read_text())
        [lane_snap] = snap["lanes"]
        self.assertEqual(lane_snap.get("grant"), "G-hexp", f"Herdr snapshot dropped grant: {lane_snap!r}")
        self.assertIsNotNone(lane_snap.get("expires"), f"Herdr snapshot dropped expires: {lane_snap!r}")

        back = self.lane("resume", "--yes", **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        resumed = self.record("lane-h")
        self.assertEqual(record_allow(resumed, mirror=False, state=self.lanes), set(),
                         f"resumed Herdr lane resurrected expired grant: {resumed!r}")
        check_env = {
            "XDG_STATE_HOME": str(self.lanes.parent),
            "LOOMATIC_LANE": "lane-h",
            "LOOMATIC_LANE_ALLOW": "merge",
            "HERDR_PANE_ID": str(resumed["pane_id"]),
        }
        self.assertEqual(lane_authority.lane_allows(check_env)[1], set())
        self.assertEqual(load_forge_lanes().recorded_lane_allow("lane-h", check_env), set())

class LaneResumeToHerdrTest(LaneSuspendBase):
    def test_dry_run_to_herdr_from_outside_reports_a_missing_target_workspace(self) -> None:
        """Outside-Herdr dry resume must account for the workspace a stopped coordinator would create."""
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        env, herdr_state = self.fake_herdr()
        state = json.loads(herdr_state.read_text())
        state["workspaces"] = []
        herdr_state.write_text(json.dumps(state))

        dry = self.lane("resume", "--to", "herdr", REX_BLOCK=CALLER, **env)

        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would start lane-a on herdr", dry.stdout)
        self.assertNotIn("lane-a: not resumed:", dry.stdout)
        self.assertIn("would start claude on herdr", dry.stdout)
        self.assertIn("in a new Herdr workspace", dry.stdout)
        self.assertIn("dry run: nothing was started or closed", dry.stdout)

    def test_resume_does_not_name_a_gone_coordinator_in_the_rearm_hint(self) -> None:
        """After a left-running coordinator disappears, re-arm must not name its dead block."""
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        done = self.lane("suspend", "--all", "--yes", "--exclude-self", REX_BLOCK=coord)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.rex("block", "close", coord)

        back = self.lane("resume", "--yes")

        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertNotIn(f"re-arm in {coord}: ", back.stdout)
        self.assertIn(f"re-arm in your pane: lane watch lane-a (their coordinator {coord} is gone", back.stdout)

    def test_lane_workspace_reports_missing_herdr_workspace_outside_herdr(self) -> None:
        """Cover lane_workspace's outside-Herdr missing-workspace LaneError path."""
        env, herdr_state = self.fake_herdr()
        state = json.loads(herdr_state.read_text())
        state["workspaces"] = []
        herdr_state.write_text(json.dumps(state))

        with self.assertRaisesRegex(LaneError, "no Herdr workspace labeled 'test'.*run outside Herdr"):
            lane_workspace({"session_label": "test", "cwd": str(self.cwd)}, "herdr", self.env(**env))

    def test_a_coordinator_left_running_is_never_started_again_on_herdr(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord)
        done = self.lane("suspend", "--all", "--yes", "--exclude-self", REX_BLOCK=coord)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        env, herdr_state = self.fake_herdr()
        before = len(self.window_news())
        back = self.lane("resume", "--to", "herdr", "--yes", REX_BLOCK=coord, **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertIn(f"coordinator {coord}: adopted {coord} (already running; on rex, not moved)", back.stdout)
        self.assertEqual(len(self.window_news()), before, "nothing new on Rex")
        state = json.loads(herdr_state.read_text())
        [lane] = state["panes"]  # the lane only: no second coordinator on Herdr
        self.assertEqual(lane["workspace_id"], "w1", "Herdr's workspace for the session, not the Rex session ID")
        self.assertFalse(any(call[:2] == ["workspace", "create"] for call in state["calls"]))
        record = self.record("lane-a")
        self.assertEqual((record["pane_id"], record["coordinator"]), (lane["pane_id"], coord))
        self.assertTrue(self.alive(coord))

    def test_a_rex_snapshot_resumes_on_herdr(self) -> None:
        coord = self.coordinator()
        self.lane_with_session("lane-a", coord, "--model", "fable")
        done = self.lane("suspend", "--all", "--yes")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        env, herdr_state = self.fake_herdr()
        before = len(self.window_news())
        back = self.lane("resume", "--to", "herdr", "--yes", **env)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(len(self.window_news()), before, "nothing new on Rex")
        state = json.loads(herdr_state.read_text())
        [coordinator, lane] = state["panes"]
        self.assertEqual(coordinator["typed"], [f" claude --resume {COORD_SESSION}"])
        self.assertEqual(lane["argv"], ["--resume", LANE_SESSION, "--permission-mode", "bypassPermissions",
                                        "--no-chrome", "--model", "fable"])
        self.assertTrue(any("LOOMATIC_LANE=lane-a" in typed for typed in lane["typed"]))
        record = self.record("lane-a")
        self.assertEqual((record["pane_id"], record["coordinator"], record.get("backend")),
                         (lane["pane_id"], coordinator["pane_id"], None))
        self.assertIn(f"re-arm in {coordinator['pane_id']}: lane watch lane-a", back.stdout)
        self.no_session_ids_outside_records(back.stdout, back.stderr)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
