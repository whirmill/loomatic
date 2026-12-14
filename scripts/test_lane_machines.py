#!/usr/bin/env python3
"""lane on another saved Herdr machine: routing, records, remote checks and refusals.

Fakes: `herdr` (records whether each call went through --machine), `ssh` (runs the
remote command here, or fails like an unreachable host), `zsh` (a plain sh, so no
login files are read) and `claude` (a logged-in CLI). The "remote" lane is
this checkout's. No live Herdr or network is touched.
"""
from __future__ import annotations

import fcntl
import json
import os
import re
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

from test_lane_core import LANE_ENV_CHECK, lane_module  # noqa: E402

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / "mux/bin/lane"
# No background auto-prune unless a test asks for it (LANE_AUTO_PRUNE=1). Set for this module's
# tests only (setUpModule/tearDownModule), never at import: a worker shares os.environ across modules.
NO_AUTO_PRUNE = unittest.mock.patch.dict(os.environ, {"LANE_AUTO_PRUNE": "0"})

# The lane pane's refusal when its exec-time guard cannot be set up (backend_herdr.GUARD_SETUP_FAILED), frozen here.
GUARD_SETUP_REFUSAL = ("lane: exec-time guard setup failed here (lane-env failed or printed nothing), harness not "
                       "started (fail closed): rerun python3 scripts/bootstrap.py install --yes "
                       "--skip-dependency-install from the Loomatic checkout on this machine, then start the lane again")


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()


FAKE_HERDR = r'''#!/usr/bin/env python3
import glob, json, os, subprocess, sys
from pathlib import Path
args = sys.argv[1:]
where = "box2" if os.environ.get("FAKE_ON_PEER") else "local"
saved_session = os.environ.get("FAKE_SAVED_SESSION", "default")
session = "default"
if args[:1] == ["--machine"]:
    where, args = args[1], args[2:]
    session = saved_session
elif args[:1] == ["--session"]:
    session, args = args[1], args[2:]
open(os.environ["FAKE_LOG"], "a").write(f"{where}: herdr {' '.join(args)}\n")
with open(os.environ["FAKE_ROUTE_LOG"], "a") as routes:
    routes.write(f"{where}/{session}: {' '.join(args)}\n")
def session_file(name):
    suffix = "." + session if session != "default" else ""
    return str(Path(os.environ["FAKE_DIR"]) / (name + suffix))
def out(result):
    print(json.dumps({"result": result}))
def fail(code):
    print(json.dumps({"error": {"code": code}}), file=sys.stderr); sys.exit(1)
gone = os.path.exists(session_file("gone"))
pane = os.environ.get("FAKE_PANE", "w1:p2")
cmd = " ".join(args[:2])
if cmd == "machine list":
    saved = {"id": "abc", "label": "box2", "target": os.environ.get("FAKE_SAVED_TARGET", "me@box"), "enabled": True}
    if not os.environ.get("FAKE_NO_SAVED_SESSION"):
        saved["session"] = saved_session
    print(json.dumps([saved, {"id": "def", "label": "off", "target": "me@off", "enabled": False, "session": "default"}]))
elif cmd == "pane list":
    if os.environ.get("FAKE_BAD_PANE_LIST") and os.environ.get("FAKE_ON_PEER"):
        out({})
    else:
        out({"panes": [] if gone and where != "local" else [{"pane_id": pane if where != "local" else "w9:p1",
             "workspace_id": "w9", "agent_session": None, "label": os.environ.get("FAKE_PANE_LABEL")}]})
elif cmd == "workspace list":
    if where == "local":
        out({"workspaces": [{"workspace_id": "w9", "label": "example-repo", "number": 3}]})
    else:
        rows = [{"workspace_id": "w2", "label": "~", "number": 1}]
        if not os.environ.get("FAKE_NO_PROJECT") or os.path.exists(os.environ["FAKE_DIR"] + "/project"):
            rows.append({"workspace_id": "w1", "label": "example-repo", "number": 2})
        out({"workspaces": rows})
elif cmd == "workspace create":
    open(os.environ["FAKE_DIR"] + "/project", "w").close()
    out({"workspace": {"workspace_id": "w1"}, "tab": {"tab_id": "w1:t1"}, "root_pane": {"pane_id": "w1:p2"}})
elif cmd == "tab rename":
    out({})
elif cmd == "tab create":
    out({"tab": {"tab_id": "w1:t2"}, "root_pane": {"pane_id": "w1:p2"}})
elif cmd == "agent get" and not (os.path.exists(session_file("started-" + args[2]))
                                 or (":" in args[2] and glob.glob(session_file("started-*")))):
    fail("agent_not_found")  # no agent of that name before `agent start`
elif cmd == "agent start" and os.environ.get("FAKE_TRUST") and not os.path.exists(os.environ["FAKE_DIR"] + "/trusted"):
    open(session_file("started-" + args[2]), "w").close()
    fail("agent_not_ready")
elif cmd == "agent read" and os.environ.get("FAKE_TRUST") == "agy" and not os.path.exists(
        os.environ["FAKE_DIR"] + "/trusted"):  # agy 1.5.25's dialog: "Yes" first and selected
    print("Accessing workspace:\n/remote/worktree\nDo you trust the contents of this project?\n"
          "> Yes, I trust this folder\n  No, exit\n↑/↓ Navigate · enter Confirm")
elif cmd == "agent read" and os.environ.get("FAKE_TRUST") and not os.path.exists(os.environ["FAKE_DIR"] + "/trusted"):
    cursor = os.path.exists(os.environ["FAKE_DIR"] + "/cursor")
    print(" Accessing workspace:\n /remote/worktree\n Quick safety check: Is this a project you created or one you "
          "trust? (Like your own code.)\n Security guide\n" + (" ❯" if not cursor else "  ") + " No, exit\n"
          + (" ❯" if cursor else "  ") + " Yes, I trust this folder\n Enter to confirm · Esc to cancel")
elif cmd == "agent send-keys":
    for key in args[3:]:
        if key == "down":
            open(os.environ["FAKE_DIR"] + "/cursor", "w").close()
        elif key == "enter" and (os.path.exists(os.environ["FAKE_DIR"] + "/cursor")
                                 or os.environ.get("FAKE_TRUST") == "agy"):
            open(os.environ["FAKE_DIR"] + "/trusted", "w").close()
    out({"type": "ok"})
elif cmd in ("pane rename", "agent start", "pane close"):
    if cmd == "agent start":
        if os.environ.get("FAKE_START_FAIL"):
            fail("agent_launch_failed")
        open(session_file("started-" + args[2]), "w").close()
    if cmd == "pane close":
        if os.environ.get("FAKE_CONTEND_DURING_CLOSE"):
            base = Path(os.environ["XDG_STATE_HOME"]) / "lane"
            current = json.loads((base / "fix-x.mirror").read_text())
            def rpc(op, *args):
                result = subprocess.run(["lane", "remote", op, "--protocol", "6", "--lane", "fix-x", *args],
                                        capture_output=True, text=True, check=True, timeout=5)
                return json.loads(result.stdout)
            release = rpc("release", "--pane", pane, "--data",
                          json.dumps({"generation": current["generation"], "session": session}))
            record = rpc("record", "--data", json.dumps({"pane_id": "w1:p8", "generation": "other"}))
            Path(os.environ["FAKE_DIR"], "contenders.json").write_text(json.dumps([release, record]))
        open(session_file("gone"), "w").close()
    out({})
elif cmd == "pane run":  # no JSON answer, like herdr 0.9.5
    pass
elif cmd == "agent read":
    print("Opus 5.5 · Claude Max")
elif cmd == "agent get":
    settled = os.path.exists(session_file("settled"))
    # FAKE_AGENT_SESSION: the session its harness hook reported to Herdr (lane suspend reads it).
    reported = ({"agent_session": {"source": "herdr:claude", "agent": "claude", "kind": "id",
                                   "value": os.environ["FAKE_AGENT_SESSION"]}}
                if os.environ.get("FAKE_AGENT_SESSION") and ":" not in args[2] else {})
    fail("agent_not_found") if gone else out({"agent": {"pane_id": pane, "name": args[2] if reported else None,
        "agent_status": "idle" if settled else os.environ.get("FAKE_STATE", "idle"), **reported}})
elif cmd == "agent wait":
    if "--until" in args and args[args.index("--until") + 1] == "blocked" and args.count("--until") == 1:
        fail("timeout")
    if "--until" in args and args[args.index("--until") + 1] == "working":
        out({"agent": {"agent_status": "working"}})
    elif os.environ.get("FAKE_SETTLE_ON_CLOSE"):
        Path(session_file("settled")).touch()
        out({"agent": {"agent_status": "idle"}})
    else:
        out({"agent": {"agent_status": os.environ.get("FAKE_STATE", "idle")}})
elif cmd == "agent prompt":
    out({"agent": {"agent_status": "working"}})
elif cmd == "session list" and not os.environ.get("FAKE_NO_SESSIONS"):  # this Herdr's sockets (a route)
    print(json.dumps({"sessions": [{"name": name, "default": name == "default", "running": True,
                                    "socket_path": f"/fake/{where}/{name}.sock"} for name in ("default", "review")]}))
else:
    fail("unexpected")
'''
FAKE_SSH = r'''#!/bin/sh
# FAKE_SSH_ARGV: every call's whole argv, one line each, its words separated by \037.
if [ -n "$FAKE_SSH_ARGV" ]; then printf '%s\037' "$@" >> "$FAKE_SSH_ARGV"; echo >> "$FAKE_SSH_ARGV"; fi
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box port 22: Connection refused" >&2; exit 255; fi
# Without a login shell (a direct herdr call by its absolute path) the command runs as the peer at once.
case "$last" in "zsh -lc "*) ;; *) export XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 ;; esac
exec sh -c "$last"
'''
FAKE_ZSH = r'''#!/bin/sh
# zsh -lc '<command>': run it with sh, optionally pretending the remote speaks another protocol.
[ "$1" = "-lc" ] || exit 2
command="$2"
# A lane there of another protocol answers only with its own.
if [ -n "$FAKE_REMOTE_PROTOCOL" ]; then echo "{\"error\": \"protocol\", \"protocol\": $FAKE_REMOTE_PROTOCOL}"; exit 0; fi
# An older lane there: it knows no origin, fresh, checkpoints, read, lanes or status-batch op (argparse
# refuses them).
if [ -n "$FAKE_OLD" ]; then case "$command" in *"remote origin"*|*"remote fresh"*|*"remote checkpoints"*|*"remote read"*|*"remote lanes"*|*"remote status-batch"*)
  echo "lane remote: error: argument op: invalid choice" >&2; exit 2 ;; esac; fi
# FAKE_NO_BATCH: a peer without status-batch alone (its other ops answer).
case "$command" in *"remote status-batch"*) if [ -n "$FAKE_NO_BATCH" ]; then
  echo "lane remote: error: argument op: invalid choice" >&2; exit 2; fi ;; esac
case "$command" in *"remote release"*|*"remote close-mirror"*)
  if [ -n "$FAKE_ASSERT_NAME_RESERVED" ] && [ ! -s "$XDG_STATE_HOME/lane/fix-x.lane" ]; then
    echo '{"ok":false,"released":false,"error":"coordinator lost its reservation before release"}'; exit 0
  fi
esac
export XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1
case "$command" in
  *"remote seen"*)
    if [ -n "$FAKE_SLOW_SEEN" ]; then
      python3 -c 'import json, os, pathlib, time
sent = json.loads((pathlib.Path(os.environ["FAKE_COORD_STATE"]) / "lane/fix-x.sent").read_text())
pathlib.Path(os.environ["FAKE_DIR"], "seen-saw-delivered.json").write_text(json.dumps({"delivered": bool(sent.get("delivered"))}))
time.sleep(float(os.environ["FAKE_SLOW_SEEN"]))'
    fi ;;
  *"remote preflight"*)
    # A preflight without the version fields, heavy report and herdr path (FAKE_OLD, or the FAKE_RELEASE peers
    # whose `version` answers differently): the coordinator asks `version` and `heavy` on their own. FAKE_NO_GUARD:
    # a preflight that reports no lane authority guard there (a peer whose mux component is missing or older).
    # FAKE_GUARD_UNCHECKED: its guard with valid absolute paths but no lane_env_checked (a peer synced before the
    # complete lane-env check: origin/main's lane-env exported a shims directory with a shim missing).
    if [ -n "$FAKE_OLD$FAKE_BARE_PREFLIGHT$FAKE_NO_GUARD$FAKE_GUARD_UNCHECKED" ] || [ "$FAKE_RELEASE" = old ] || [ "$FAKE_RELEASE" = unscoped ]; then
      sh -c "$command" | python3 -c 'import json, os, sys
answer = json.loads(sys.stdin.read().splitlines()[-1])
bare = os.environ.get("FAKE_OLD") or os.environ.get("FAKE_BARE_PREFLIGHT") or os.environ.get("FAKE_RELEASE") in ("old", "unscoped")
for key in ("protocol", "guarded_close", "guarded_close_session", "rex_mirror", "heavy", "herdr") if bare else (): answer.pop(key, None)
if os.environ.get("FAKE_NO_GUARD"): answer.pop("guard", None)
if os.environ.get("FAKE_GUARD_UNCHECKED"): answer["guard"].pop("lane_env_checked", None)
print(json.dumps(answer))'; exit 0
    fi ;;
  *"remote version"*)
    if [ "$FAKE_RELEASE" = old ]; then echo '{"protocol":6}'; exit 0; fi
    if [ "$FAKE_RELEASE" = unscoped ]; then echo '{"protocol":6,"guarded_close":true}'; exit 0; fi
    # A guarded peer from before lane jobs: it advertises no lane_jobs.
    if [ "$FAKE_RELEASE" = nojobs ]; then echo '{"protocol":6,"guarded_close":true,"guarded_close_session":true,"rex_mirror":true}'; exit 0; fi ;;
  *"remote release"*)
    if [ "$FAKE_RELEASE" = old ]; then exec python3 "$FAKE_DIR/old-release.py"; fi ;;
  *"remote close-mirror"*)
    case "$FAKE_RELEASE" in
      old) echo 'unsupported close-mirror' >&2; exit 2 ;;
      refusal) echo '{"ok":false,"closed":false,"released":true,"error":"peer refused"}'; exit 0 ;;
      wrong-generation) echo '{"ok":true,"closed":true,"pane":"w1:p2","released":true,"session":"default","generation":"wrong"}'; exit 0 ;;
      wrong-absence-generation) echo '{"ok":true,"absent":true,"closed":false,"pane":"w1:p2","released":false,"session":"default","generation":"wrong"}'; exit 0 ;;
      lost-reply) sh -c "$command" >/dev/null || exit $?; echo 'SSH connection lost after peer call' >&2; exit 255 ;;
    esac ;;
esac
exec sh -c "$command"
'''
FAKE_CLAUDE = '#!/bin/sh\necho \'{"loggedIn": true}\'\n'


def detached_sleep(seconds: int = 120) -> int:
    """A process in its own group whose parent exits at once: a running mux-job's runner and job group."""
    started = subprocess.run([sys.executable, "-c", "import subprocess; print(subprocess.Popen(['sleep', "
                              f"'{seconds}'], start_new_session=True, stdout=subprocess.DEVNULL, "
                              "stderr=subprocess.DEVNULL).pid)"], capture_output=True, text=True, check=True)
    return int(started.stdout.strip())


def write_job(root: Path, name: str, lane: str | None, state: str, *, pid: int | None = None, log: bytes = b"",
              **extra: object) -> None:
    """A Herdr mux-job record (mux_job/core.py's layout) owned by `lane`, in the state directory `root`."""
    directory = root / "mux-job/herdr"
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    now = time.time()
    record: dict = {"name": name, "token": f"tok-{name}", "state": state, "summary": "pytest", "started_at": now - 90,
                    **({"owner_lane": lane} if lane else {})}
    if state == "running":
        record.update(runner_pid=pid, job_pgid=pid)
    else:
        record.update(ended_at=now - 60, duration_s=30.0, exit_code=0 if state == "done" else 1)
    (directory / f"{name}.json").write_text(json.dumps({**record, **extra}))
    (directory / f"{name}.log").write_bytes(log)


class MachineLaneTests(unittest.TestCase):
    _class_tmp: tempfile.TemporaryDirectory[str]
    _git_empty: Path
    _git_origin: Path

    @classmethod
    def setUpClass(cls) -> None:
        super().setUpClass()
        cls._class_tmp = tempfile.TemporaryDirectory()
        base = Path(cls._class_tmp.name).resolve()
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        cls._git_empty = base / "git-empty"
        subprocess.run(["git", "init", "-q", str(cls._git_empty)], check=True, env=git_env)
        cls._git_origin = base / "git-origin"
        shutil.copytree(cls._git_empty, cls._git_origin)
        subprocess.run(["git", "-C", str(cls._git_origin), "remote", "add", "origin",
                        "git@github.com:example-user/example-repo.git"], check=True, env=git_env)

    @classmethod
    def tearDownClass(cls) -> None:
        cls._class_tmp.cleanup()
        super().tearDownClass()

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        bin_dir = self.base / "bin"
        bin_dir.mkdir()
        for name, body in (("herdr", FAKE_HERDR), ("ssh", FAKE_SSH), ("zsh", FAKE_ZSH), ("claude", FAKE_CLAUDE),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{TOOL}" "$@"\n')):
            (bin_dir / name).write_text(body)
            (bin_dir / name).chmod(0o755)
        self.calls = self.base / "calls.log"
        self.routes = self.base / "routes.log"
        self.state = self.base / "state"
        self.peer = self.base / "peer-state/lane"
        self.worktree = self.base / "remote-worktree"
        self.worktree.mkdir()
        self.result = self.base / "result.md"
        self.env = {**os.environ, "MUX_BACKEND": "herdr", "PATH": f"{bin_dir}:{os.environ['PATH']}", "FAKE_LOG": str(self.calls),
                    "FAKE_DIR": str(self.base), "XDG_STATE_HOME": str(self.state), "FAKE_PEER_STATE": str(self.peer.parent),
                    "FAKE_COORD_STATE": str(self.state), "FAKE_ROUTE_LOG": str(self.routes),
                    "HERDR_SOCKET_PATH": str(self.base / "no.sock"), "HERDR_PANE_ID": "w9:p1"}
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "FAKE_SSH_DOWN", "FAKE_REMOTE_PROTOCOL", "CLAUDE_CONFIG_DIR",
                    "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW"):
            self.env.pop(key, None)
        # The caller's heavy settings must not leak in.
        for key in [key for key in self.env if key.startswith("LANE_HEAVY_")]:
            del self.env[key]
        # No installed git-ff-default: tests mock it in bin.
        self.bin_dir = bin_dir
        self.env["PATH"] = os.pathsep.join([str(bin_dir), *(d for d in os.environ["PATH"].split(os.pathsep)
                                                            if d and not (Path(d) / "git-ff-default").exists())])
        self.env["HOME"] = str(self.base / "home")
        heavy = self.base / "heavy-status.py"
        heavy.write_text('import json, os\nprint(json.dumps({"max": 4, "slots": [], "cores": 16, "lane_budget": 10, '
                         '"load": [float(os.environ.get("FAKE_LOAD", "0.5"))] * 3}))\n')
        self.env["LANE_HEAVY_BIN"] = str(heavy)
        (self.base / "old-release.py").write_text(
            "import json, os\nfrom pathlib import Path\n"
            "mirror = Path(os.environ['XDG_STATE_HOME']) / 'lane/fix-x.mirror'\n"
            "ok = json.loads(mirror.read_text())['pane_id'] == 'w1:p2'\n"
            "if ok: mirror.unlink(); mirror.with_suffix('.checkpoints').unlink(missing_ok=True)\n"
            "print(json.dumps({'ok': True, 'released': ok}))\n")

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def peer_op(self, op: str, *args: str) -> dict:
        return json.loads(self.run_tool("remote", op, "--protocol", "6", *args,
                                        XDG_STATE_HOME=str(self.peer.parent), FAKE_ON_PEER="1").stdout)

    def lines(self) -> list[str]:
        return self.calls.read_text().splitlines() if self.calls.exists() else []

    def record(self, lane: str = "fix-x") -> dict:
        return json.loads((self.state / f"lane/{lane}.lane").read_text())

    def start(self, **env: str) -> subprocess.CompletedProcess[str]:
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2", **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result

    def test_start_checks_there_places_there_and_records_the_machine(self) -> None:
        result = self.start()
        self.assertIn("started fix-x: tab w1:t2, pane w1:p2 on box2", result.stdout)
        self.assertIn("login ok (claude) on box2", result.stdout)
        record = self.record()
        started = record.pop("started")
        generation = record.pop("generation")
        self.assertIsInstance(started, float)
        self.assertRegex(generation, r"^[0-9a-f]{16}$")
        self.assertEqual(record, {
            "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude",
            "cwd": str(self.worktree), "coordinator": "w9:p1", "coordinator_workspace": "w9", "allow": [],
            "depth": 1, "machine": "box2", "target": "me@box", "session": "default"})
        # The fake peer uses its own state directory (including independent name claims).
        mirror = json.loads((self.peer / "fix-x.mirror").read_text())
        self.assertEqual((mirror["lane"], mirror["pane_id"], mirror["machine"], mirror["coordinator"]),
                         ("fix-x", "w1:p2", "box2", "w9:p1"))
        self.assertIn("coordinator_host", mirror)
        self.assertEqual((mirror["generation"], mirror["started"], mirror["session"]), (generation, started, "default"))
        # The exec-time guard's route there, resolved by the peer; the coordinator's record carries none.
        self.assertEqual(mirror["multiplexer"]["server"], "/fake/box2/default.sock")
        self.assertIn("load on box2: 0.5 on 16 cores", result.stdout)
        # One pane run: the lane marker and the lane's harness defaults in one export, then the exec-time
        # guard, set up by the guard installed there from that shell's environment.
        self.assertIn("box2: herdr pane run w1:p2  export LOOMATIC_LANE=fix-x LOOMATIC_LANE_ALLOW= "
                      f"LOOMATIC_LANE_GENERATION={generation} "
                      "ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0; "
                      # The guard the peer's preflight reported there (its Python, its lane_authority.py), as a Rex
                      # host's runner path; its errors in the lane's log there.
                      f'_le=$({sys.executable} -B {ROOT}/mux/lib/lane_authority.py lane-env </dev/null '
                      f'2>>{self.peer}/fix-x.log) && [ -n "$_le" ] && {LANE_ENV_CHECK} || '
                      # A guard that cannot be set up there: the refusal, on stderr and in that log, and the
                      # shell exited, so no harness starts in the pane (fail closed).
                      f"{{ _le='{GUARD_SETUP_REFUSAL}'; printf '%s\\n' \"$_le\" >&2; "
                      f"printf '%s\\n' \"$_le\" >>{self.peer}/fix-x.log 2>/dev/null; exit 1; }}; unset _le",
                      self.lines())
        self.assertEqual(sum(line.startswith("box2: herdr pane run") for line in self.lines()), 1)
        calls = self.lines()
        preflight = next(line for line in calls if line.startswith("ssh me@box:"))
        self.assertIn("zsh -lc", preflight)
        self.assertIn("lane remote preflight --protocol 6 --backend herdr --kind claude --cwd", preflight)
        # Every Herdr call about the lane goes to the machine; finding the coordinator stays here.
        self.assertIn("local: herdr pane list", calls)
        self.assertIn(f"box2: herdr tab create --workspace w1 --label fix-x --cwd {self.worktree} "
                      "--env LOOMATIC_LANE=fix-x --no-focus", calls)
        for verb in ("workspace list", "pane rename w1:p2 fix-x", "agent start fix-x", "agent read fix-x"):
            self.assertTrue(any(line.startswith(f"box2: herdr {verb}") for line in calls), verb)

    def test_fresh_main_runs_there_before_the_root_starts(self) -> None:
        tool = self.bin_dir / "git-ff-default"
        tool.write_text('#!/bin/sh\necho "ff $*" >> "$FAKE_LOG"\necho "example-repo: main already up to date"\n')
        tool.chmod(0o755)
        result = self.start()
        self.assertIn("fresh main: example-repo: main already up to date (on box2)", result.stdout)
        calls = self.lines()
        fresh = next(n for n, line in enumerate(calls) if "lane remote fresh --protocol 6 --backend herdr --cwd" in line)
        self.assertEqual(calls[fresh + 1], f"ff {self.worktree}")
        self.assertLess(fresh, next(n for n, line in enumerate(calls) if line.startswith("box2: herdr agent start")))

    def test_trust_reads_the_origin_there_and_answers_there(self) -> None:
        for path in (self.worktree, self.base / "main"):
            shutil.copytree(self._git_origin, path, dirs_exist_ok=True)
        (self.base / "home").mkdir()
        (self.base / "home/.claude.json").write_text(json.dumps({"projects": {
            str(self.base / "main"): {"hasTrustDialogAccepted": True}}}))
        result = self.start_with(FAKE_TRUST="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"workspace trust accepted: this machine's Claude trusts {self.base / 'main'}, a checkout of the "
                      f"same repository (github.com/example-user/example-repo) as {self.worktree} on box2", result.stdout)
        calls = self.lines()
        self.assertTrue(any("lane remote origin --protocol 6 --backend herdr --cwd" in line for line in calls))
        self.assertIn("box2: herdr agent send-keys fix-x down", calls)
        self.assertIn("box2: herdr agent send-keys fix-x enter", calls)

    def agy_lane_there(self, **env: str) -> tuple[subprocess.CompletedProcess, str, str]:
        """Start an agy lane fix-y on box2 under the trust rule, in a --wt-branch worktree the peer names by a linked
        path: (the start, that linked path, its resolved path)."""
        for path in (self.worktree, self.base / "main"):
            shutil.copytree(self._git_origin, path, dirs_exist_ok=True)
        (self.base / "home").mkdir()
        (self.base / "home/.claude.json").write_text(json.dumps({"projects": {
            str(self.base / "main"): {"hasTrustDialogAccepted": True}}}))
        agy = self.bin_dir / "agy"
        agy.write_text('#!/bin/sh\nprintf "gemini-4-neon\\tGemini 4 Neon\\n"\n')
        agy.chmod(0o755)
        wt = self.bin_dir / "wt"  # the worktree, a checkout of the same repository, reported by a linked path
        wt.write_text('#!/bin/sh\nrm -rf "$FAKE_DIR/tree" "$FAKE_DIR/tree-link"\n'
                      'cp -R "$2" "$FAKE_DIR/tree" && ln -s "$FAKE_DIR/tree" "$FAKE_DIR/tree-link"\n'
                      'printf \'{"action":"created","branch":"feat/y","path":"%s","base_branch":"main"}\\n\' '
                      '"$FAKE_DIR/tree-link"\n')
        wt.chmod(0o755)
        result = self.run_tool("start", "fix-y", "--kind", "agy", "--cwd", str(self.worktree), "--machine", "box2",
                               "--wt-branch", "feat/y", **env)
        return result, str(self.base / "tree-link"), str(self.base / "tree")

    def test_an_agy_lane_there_is_trusted_in_both_path_forms_and_its_saved_trust_forgotten_there(self) -> None:
        # agy's trust on a remote Herdr: --wt-branch there names the worktree by a linked path; the session's trust
        # lists it as given and as the peer resolves it. Its dialog comes anyway (FAKE_TRUST), answered under the
        # rule: the coordinator's close tells the peer, whose close forgets what agy saved there.
        result, link, real = self.agy_lane_there(FAKE_TRUST="agy")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("workspace trust accepted", result.stdout)
        self.assertIn("box2: herdr agent send-keys fix-y enter", self.lines())
        self.assertNotIn("box2: herdr agent send-keys fix-y down", self.lines())
        self.assertIs(self.record("fix-y")["startup_dialog"], True)
        self.assertIn(f"agy workspace trusted for this session only: this machine's Claude trusts {self.base / 'main'}",
                      result.stdout)
        start = next(line for line in self.lines() if line.startswith("box2: herdr agent start fix-y"))
        settings_arg = start.split(" --settings ", 1)[1].split(" ", 1)[0]
        self.assertEqual(json.loads(settings_arg), {"agentMode": "", "trustedWorkspaces": [link, real]})
        self.assertNotIn("agy_untrusted", self.record("fix-y"))
        self.assertEqual(json.loads((self.peer / "fix-y.mirror").read_text())["agy_untrusted"], [link, real])
        saved = self.base / "home/.gemini/antigravity-cli/settings.json"  # as agy saves a trust answer there
        saved.parent.mkdir(parents=True)
        saved.write_text(json.dumps({"trustedWorkspaces": ["/elsewhere", real], "other": 1}))
        closed = self.run_tool("close", "fix-y")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"fix-y: pane w1:p2 on box2 closed and released; agy no longer trusts {real}", closed.stdout)
        self.assertEqual(json.loads(saved.read_text()), {"trustedWorkspaces": ["/elsewhere"], "other": 1})

    def test_an_agy_lane_there_the_session_trust_took_through_forgets_no_trust_at_close(self) -> None:
        # No dialog at the start: agy saved nothing for the lane, so a trust the user adds there by hand while the
        # lane runs stays at the peer's close, though agy did not trust that path at the lane's start.
        result, link, real = self.agy_lane_there()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("workspace trust accepted", result.stdout)
        self.assertNotIn("startup_dialog", self.record("fix-y"))
        self.assertEqual(json.loads((self.peer / "fix-y.mirror").read_text())["agy_untrusted"], [link, real])
        saved = self.base / "home/.gemini/antigravity-cli/settings.json"
        saved.parent.mkdir(parents=True)
        by_hand = json.dumps({"trustedWorkspaces": ["/elsewhere", link, real], "other": 1})
        saved.write_text(by_hand)
        closed = self.run_tool("close", "fix-y")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("fix-y: pane w1:p2 on box2 closed and released", closed.stdout)
        self.assertNotIn("agy no longer trusts", closed.stdout)
        self.assertNotIn("agy trust cleanup skipped", closed.stdout)
        self.assertEqual(saved.read_text(), by_hand)

    def test_the_peer_notes_what_its_agy_does_not_trust_ignoring_the_coordinators_list(self) -> None:
        # A coordinator can never name entries for the peer's close to remove.
        saved = self.base / "home/.gemini/antigravity-cli/settings.json"
        saved.parent.mkdir(parents=True)
        saved.write_text(json.dumps({"trustedWorkspaces": ["/elsewhere"]}))
        record = {"pane_id": "w1:p2", "generation": "a1b2c3d4e5f60718", "kind": "agy", "cwd": str(self.worktree),
                  "agy_untrusted": ["/elsewhere"]}
        self.assertIs(self.peer_op("record", "--lane", "fix-z", "--data", json.dumps(record)).get("ok"), True)
        self.assertEqual(json.loads((self.peer / "fix-z.mirror").read_text())["agy_untrusted"], [str(self.worktree)])
        saved.write_text(json.dumps({"trustedWorkspaces": ["/elsewhere", str(self.worktree)]}))
        self.assertIs(self.peer_op("record", "--lane", "fix-z", "--data", json.dumps(record)).get("ok"), True)
        # The same lane recording again keeps what the peer noted at its first record.
        self.assertEqual(json.loads((self.peer / "fix-z.mirror").read_text())["agy_untrusted"], [str(self.worktree)])
        saved.write_text(json.dumps({"trustedWorkspaces": [str(self.worktree)]}))
        other = {**record, "cwd": str(self.base), "generation": "0f1e2d3c4b5a6978", "pane_id": "w1:p3"}
        self.assertIs(self.peer_op("record", "--lane", "fix-w", "--data", json.dumps(other)).get("ok"), True)
        self.assertEqual(json.loads((self.peer / "fix-w.mirror").read_text())["agy_untrusted"], [str(self.base)])
        self.assertEqual(json.loads(saved.read_text()), {"trustedWorkspaces": [str(self.worktree)]})

    def test_the_peer_records_its_own_multiplexer_route_never_the_wires(self) -> None:
        # The mirror names the multiplexer the exec-time guard asks there, as the peer reaches it: its
        # herdr by absolute path and the socket of the mirror's session; whatever the coordinator sends is replaced.
        herdr = str((self.bin_dir / "herdr").absolute())
        wire = {"program": "/evil/herdr", "server": "/evil.sock", "session": "default"}
        record = {"pane_id": "w1:p2", "generation": "a1b2c3d4e5f60718", "multiplexer": wire}
        answer = self.peer_op("record", "--lane", "fix-z", "--data", json.dumps(record))
        self.assertEqual((answer.get("ok"), answer.get("guard_route")), (True, True))
        self.assertEqual(json.loads((self.peer / "fix-z.mirror").read_text())["multiplexer"],
                         {"program": herdr, "server": "/fake/box2/default.sock", "session": "default"})
        other = {**record, "pane_id": "w1:p3", "generation": "0f1e2d3c4b5a6978", "session": "review"}
        self.assertIs(self.peer_op("record", "--lane", "fix-w", "--data", json.dumps(other)).get("ok"), True)
        self.assertEqual(json.loads((self.peer / "fix-w.mirror").read_text())["multiplexer"],
                         {"program": herdr, "server": "/fake/box2/review.sock", "session": "review"})
        # A session this Herdr does not have: a null route (no capability at exec time), never the wire's.
        third = {**record, "pane_id": "w1:p4", "generation": "1f1e2d3c4b5a6978", "session": "gone"}
        answer = self.peer_op("record", "--lane", "fix-v", "--data", json.dumps(third))
        self.assertEqual((answer.get("ok"), answer.get("guard_route")), (True, False))
        mirror = json.loads((self.peer / "fix-v.mirror").read_text())
        self.assertIn("multiplexer", mirror)
        self.assertIsNone(mirror["multiplexer"])

    def test_a_peer_without_a_route_warns_a_lane_with_capabilities(self) -> None:
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               "--allow", "merge", FAKE_NO_SESSIONS="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("warning: box2 cannot find its multiplexer for fix-x's mirror: its capabilities (merge) hold "
                      "in the text guard only, not at exec time", result.stdout)
        self.assertIsNone(json.loads((self.peer / "fix-x.mirror").read_text())["multiplexer"])

    def test_coordinator_without_guard_route_warns_even_without_allow_while_plain_stays_silent(self) -> None:
        """Issue #130 AC6 (Herdr remote & local): starting --role coordinator with no --allow prints a warning
        naming that the lane cannot orchestrate when the multiplexer route is missing (peer guard_route=False
        at starting.py:661 or local route=None at starting.py:621); non-coordinator lanes with no --allow stay
        silent."""
        empty_cfg = self.base / "empty-cfg"
        empty_cfg.mkdir()

        # 1. Remote coordinator start with no --allow and peer guard_route: False -> must warn.
        rem_sub = self.run_tool(
            "start", "sub-rem", "--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
            "--effort", "high", "--cwd", str(self.worktree), "--machine", "box2",
            FAKE_NO_SESSIONS="1", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertEqual(rem_sub.returncode, 0, rem_sub.stdout + rem_sub.stderr)
        self.assertIsNone(json.loads((self.peer / "sub-rem.mirror").read_text())["multiplexer"])
        rem_sub_out = rem_sub.stdout + rem_sub.stderr
        with self.subTest(case="remote-coordinator-no-allow"):
            self.assertRegex(rem_sub_out, r"(?i)warning:", rem_sub_out)
            self.assertRegex(rem_sub_out, r"(?i)orchestrat", rem_sub_out)
            self.assertIn("sub-rem", rem_sub_out)
            self.assertIn("box2", rem_sub_out)

        # 2. Remote non-coordinator start with no --allow and peer guard_route: False -> stays silent.
        rem_plain = self.run_tool(
            "start", "plain-rem", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
            "--share-cwd", FAKE_NO_SESSIONS="1", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertEqual(rem_plain.returncode, 0, rem_plain.stdout + rem_plain.stderr)
        self.assertIsNone(json.loads((self.peer / "plain-rem.mirror").read_text())["multiplexer"])
        rem_plain_out = (rem_plain.stdout + rem_plain.stderr).lower()
        with self.subTest(case="remote-plain-no-allow-silent"):
            self.assertNotIn("cannot find", rem_plain_out)
            self.assertNotIn("orchestrat", rem_plain_out)

        # 3. Local coordinator start with no --allow and local route is None -> must warn.
        loc_sub = self.run_tool(
            "start", "sub-loc", "--role", "coordinator", "--kind", "claude", "--model", "claude-opus-5-5",
            "--effort", "high", "--cwd", str(self.worktree), "--share-cwd",
            FAKE_NO_SESSIONS="1", HERDR_SOCKET_PATH="", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertEqual(loc_sub.returncode, 0, loc_sub.stdout + loc_sub.stderr)
        self.assertIsNone(self.record("sub-loc")["multiplexer"])
        loc_sub_out = loc_sub.stdout + loc_sub.stderr
        with self.subTest(case="local-coordinator-no-allow"):
            self.assertRegex(loc_sub_out, r"(?i)warning:", loc_sub_out)
            self.assertRegex(loc_sub_out, r"(?i)orchestrat", loc_sub_out)
            self.assertIn("sub-loc", loc_sub_out)

        # 4. Local non-coordinator start with no --allow and local route is None -> stays silent.
        loc_plain = self.run_tool(
            "start", "plain-loc", "--kind", "claude", "--cwd", str(self.worktree), "--share-cwd",
            FAKE_NO_SESSIONS="1", HERDR_SOCKET_PATH="", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertEqual(loc_plain.returncode, 0, loc_plain.stdout + loc_plain.stderr)
        self.assertIsNone(self.record("plain-loc")["multiplexer"])
        loc_plain_out = (loc_plain.stdout + loc_plain.stderr).lower()
        with self.subTest(case="local-plain-no-allow-silent"):
            self.assertNotIn("cannot find", loc_plain_out)
            self.assertNotIn("orchestrat", loc_plain_out)

    def test_an_older_herdr_backend_lane_there_skips_fresh_main_and_leaves_the_dialog(self) -> None:
        tool = self.bin_dir / "git-ff-default"
        tool.write_text("#!/bin/sh\necho never\n")
        tool.chmod(0o755)
        result = self.start_with(FAKE_TRUST="1", FAKE_OLD="1")
        self.assertEqual(result.returncode, 3)
        self.assertIn("fix-x (w1:p2) stopped on a dialog at startup: read it in full with herdr --machine box2 agent read",
                      result.stderr)
        self.assertIn("the origin of", result.stderr)
        self.assertIn("could not be read", result.stderr)
        self.assertFalse([line for line in self.lines() if "send-keys" in line])
        self.assertIn("fresh main skipped on box2", result.stdout)

    def start_with(self, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                             **env)

    def test_a_missing_project_workspace_is_created_there_without_focus(self) -> None:
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               FAKE_NO_PROJECT="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.lines()
        # Its first tab hosts the lane: its shell starts with the lane's marker (no .envrc loads there).
        self.assertIn(f"box2: herdr workspace create --label example-repo --cwd {self.worktree} --env LOOMATIC_LANE=fix-x "
                      "--no-focus", calls)
        self.assertIn("box2: herdr tab rename w1:t1 fix-x", calls)  # its first tab hosts the lane
        self.assertFalse([line for line in calls if "tab create" in line])
        self.assertEqual((self.record()["workspace_id"], self.record()["tab_id"]), ("w1", "w1:t1"))
        # The next lane of the project joins it.
        again = self.run_tool("start", "fix-y", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                              FAKE_NO_PROJECT="1")
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertIn(f"box2: herdr tab create --workspace w1 --label fix-y --cwd {self.worktree} "
                      "--env LOOMATIC_LANE=fix-y --no-focus", self.lines())

    def test_a_failed_start_after_creating_the_project_workspace_closes_it_there(self) -> None:
        # The workspace (its root pane the lane's) exists before the worktree and cwd checks: a refusal there
        # closes it again instead of leaking it. The cwd is no repository, so the remote worktree fails.
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               "--wt-branch", "feat/x", FAKE_NO_PROJECT="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("worktree for feat/x", result.stderr)
        calls = self.lines()
        self.assertTrue(any("herdr workspace create" in line for line in calls))
        self.assertFalse([line for line in calls if "agent start" in line])
        self.assertIn("box2: herdr pane close w1:p2", calls)
        self.assertFalse((self.state / "lane/fix-x.lane").exists())

    def test_a_peer_without_a_reported_guard_is_refused_before_anything_starts(self) -> None:
        """A peer whose preflight reports no lane authority guard (its mux component missing or older) never gets a
        lane: no python3 on its PATH stands in for the guard (fail closed), and nothing is created there."""
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               FAKE_NO_GUARD="1")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("box2: its preflight reported no lane authority guard", result.stderr)
        self.assertIn("sync that machine", result.stderr)
        calls = self.lines()
        self.assertFalse([line for line in calls if "workspace create" in line or "pane run" in line
                          or "agent start" in line], "\n".join(calls))
        self.assertFalse((self.state / "lane/fix-x.lane").exists())

    def test_a_peer_whose_lane_env_predates_the_complete_check_is_refused_before_anything_starts(self) -> None:
        """A peer synced before lane-env checked each shim reports a guard with valid absolute paths, but its
        lane-env would export a shims directory missing git: refused without lane_env_checked (fail closed), and
        nothing is created there. The same peer, current, starts."""
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               FAKE_GUARD_UNCHECKED="1")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("box2: its lane authority guard predates the complete exec-time guard check", result.stderr)
        self.assertIn("sync that machine", result.stderr)
        calls = self.lines()
        self.assertFalse([line for line in calls if "workspace create" in line or "pane run" in line
                          or "agent start" in line], "\n".join(calls))
        self.assertFalse((self.state / "lane/fix-x.lane").exists())
        self.start()
        self.assertTrue([line for line in self.lines() if "pane run" in line and "lane_authority.py lane-env" in line])

    def test_a_lane_on_a_machine_is_suspended_and_resumed_there_by_its_reported_session(self) -> None:
        # Herdr reads the lane's agent_session there (herdr --machine), so a remote lane suspends and resumes on
        # its machine, as a Rex host's lane does (test_lane_rex_remote).
        self.start()
        (self.base / "started-fix-x").touch()
        session = {"FAKE_AGENT_SESSION": "5e55-10a1-remote"}
        dry = self.run_tool("suspend", "fix-x", "--skip-unresumable", **session)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would suspend lane fix-x: claude", dry.stdout)
        done = self.run_tool("suspend", "fix-x", "--yes", "--skip-unresumable", **session)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertFalse((self.state / "lane/fix-x.lane").exists())
        self.assertTrue(any("lane remote close-mirror --protocol 6 --backend herdr --lane fix-x" in line for line in self.lines()))
        for closed in ("gone", "started-fix-x"):  # its pane closed there: a new one opens on resume
            (self.base / closed).unlink(missing_ok=True)
        back = self.run_tool("resume", "--yes", **session)
        self.assertEqual(back.returncode, 0, back.stdout + back.stderr)
        self.assertEqual(self.record()["machine"], "box2")
        started = [line for line in self.lines() if line.startswith("box2: herdr agent start fix-x")]
        self.assertTrue(started[-1].endswith("-- --resume 5e55-10a1-remote --permission-mode bypassPermissions "
                                             "--no-chrome"), started[-1])
        self.assertNotIn("5e55-10a1-remote", dry.stdout + done.stdout + back.stdout)

    def test_start_refusals_name_the_machine(self) -> None:
        missing = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/no/such/dir", "--machine", "box2")
        self.assertEqual(missing.returncode, 1)
        self.assertIn("box2: /no/such/dir is not a directory on this machine", missing.stderr)
        unknown = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "nowhere")
        self.assertIn("no saved Herdr machine 'nowhere'", unknown.stderr)
        self.assertIn("herdr machine add <ssh-target> --label nowhere", unknown.stderr)
        disabled = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "off")
        self.assertIn("the Herdr machine off is disabled", disabled.stderr)
        down = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "box2", FAKE_SSH_DOWN="1")
        self.assertIn("box2 (me@box) is not reachable over SSH", down.stderr)
        older = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "box2",
                              FAKE_REMOTE_PROTOCOL="2")
        self.assertIn("the lane engine on box2 speaks protocol 2, this one 6: sync the mux component on box2",
                      older.stderr)
        self.assertIn("nothing was done there", older.stderr)
        previous = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "box2",
                                 FAKE_REMOTE_PROTOCOL="3")  # the protocol before `lane start --resume`
        self.assertIn("the lane engine on box2 speaks protocol 3, this one 6: sync the mux component on box2",
                      previous.stderr)
        # The protocol before the one-call preflight (no version fields in preflight, no status-batch): refused before anything.
        before = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "box2",
                               FAKE_REMOTE_PROTOCOL="4")
        self.assertIn("the lane engine on box2 speaks protocol 4, this one 6: sync the mux component on box2",
                      before.stderr)
        self.assertIn("nothing was done there", before.stderr)
        newer = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", "/tmp", "--machine", "box2",
                              FAKE_REMOTE_PROTOCOL="7")
        self.assertIn("speaks protocol 7, this one 6: sync the mux component on this machine", newer.stderr)
        self.assertFalse((self.state / "lane/fix-x.lane").exists())
        self.assertFalse(any(line.startswith("box2: herdr tab create") for line in self.lines()))

    def test_a_signed_out_agy_there_points_to_the_headless_signin_on_linux_only(self) -> None:
        # agy over SSH on a Linux machine signed in only from its desktop keyring: "not logged in" there. The refusal
        # names the headless sign-in section on Linux and not on macOS (each CI runner covers its own platform: the
        # fake remote runs here); the login stays the user's. A local check never names it.
        agy = self.bin_dir / "agy"
        agy.write_text('#!/bin/sh\necho "You are not logged into Antigravity." >&2\nexit 1\n')
        agy.chmod(0o755)
        pointer = 'see docs/antigravity.md, "Linux: sign in for headless use"'
        result = self.run_tool("start", "fix-x", "--kind", "agy", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("box2: agy is not logged in: You are not logged into Antigravity.",
                      result.stderr)
        self.assertIn("Login belongs to the user.", result.stderr)
        if sys.platform.startswith("linux"):
            self.assertIn(pointer, result.stderr)
        else:
            self.assertNotIn(pointer, result.stderr)
        self.assertFalse((self.state / "lane/fix-x.lane").exists())
        self.assertFalse(any(line.startswith("box2: herdr tab create") for line in self.lines()))
        # The remedy itself, for both platforms whichever runs the test.
        lib = str(ROOT / "mux/lib")
        sys.path.insert(0, lib)
        try:
            from mux_lane.starting import login_remedy
        finally:
            sys.path.remove(lib)
        self.assertIn(pointer, login_remedy("agy", True, "linux"))
        self.assertEqual(login_remedy("agy", True, "darwin"), "")
        self.assertEqual(login_remedy("agy", False, "linux"), "")
        self.assertEqual(login_remedy("claude", True, "linux"), "")

    def test_until_file_is_judged_there_copied_here_and_closes_there(self) -> None:
        self.start()
        self.result.write_text("findings\nRESULT: done\n")
        out = self.run_tool("send", "fix-x", "go", "--foreground", "--timeout-min", "0.05",
                            "--until-file", str(self.result), "--close-on-done")
        self.assertEqual(out.returncode, 0, out.stderr)
        # The send marker came from the lane's machine, so this (unchanged) file is the old result.
        self.assertIn("the 0.05-minute wait timed out", out.stdout)
        sent = json.loads((self.state / "lane/fix-x.sent").read_text())
        self.assertEqual(sent["file"], str(self.result))
        self.assertTrue(any("lane remote stat --protocol 6 --backend herdr --file" in line for line in self.lines()))
        self.assertTrue(any("lane remote watch --protocol 6 --backend herdr --lane fix-x" in line for line in self.lines()))
        # The lane rewrites it: the next wait finds it there, copies it here and closes the lane there.
        time.sleep(0.01)
        self.result.write_text("new findings\nRESULT: done\n")
        generation = self.record()["generation"]
        out = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.5", "--until-file", str(self.result),
                            "--close-on-done", FAKE_ASSERT_NAME_RESERVED="1")
        self.assertIn(f"{self.result} on box2 ends with 'RESULT: done'. The lane is idle.", out.stdout)
        copy = self.state / "lane/fix-x.result.md"
        self.assertEqual(copy.read_text(), "new findings\nRESULT: done\n")
        self.assertIn(f"Local copy: {copy}.", out.stdout)
        self.assertIn("--close-on-done: fix-x: pane w1:p2 on box2 closed and released", out.stdout)
        self.assertIn("box2: herdr pane close w1:p2", self.lines())
        self.assertFalse((self.state / "lane/fix-x.lane").exists())
        self.assertTrue(any("lane remote close-mirror --protocol 6 --backend herdr --lane fix-x --pane w1:p2" in line
                            for line in self.lines()))
        self.assertFalse(any("lane remote release" in line for line in self.lines()))
        self.assertFalse((self.peer / "fix-x.mirror").exists())
        # Close is recorded before the name can be reused; the result counts as told only once delivered.
        rows = [json.loads(line) for line in (self.state / "lane/fix-x.events").read_text().splitlines()]
        # The close acknowledges the result it closes on, once that is delivered.
        self.assertEqual([row["ev"] for row in rows][-4:], ["armed", "close", "result", "ack"])
        self.assertEqual((rows[-2]["machine"], rows[-2]["copy"], rows[-2]["via"]), ("box2", str(copy), "wait"))
        self.assertNotIn("sha256", rows[-2])
        self.assertEqual((rows[-1]["via"], rows[-1]["of"]), ("close", rows[-2]["seq"]))
        self.assertEqual((rows[-3]["generation"], rows[-3]["released"]), (generation, True))
        marker = json.loads((self.state / "lane/fix-x.sent").read_text())
        self.assertEqual((marker["acked"]["via"], marker["acked"]["event"]), ("close", rows[-2]["seq"]))
        proof = json.loads((self.state / "lane/fix-x.released").read_text())
        self.assertEqual((proof["v"], proof["generation"], proof["pane_id"], proof["machine"]),
                         (1, generation, "w1:p2", "box2"))
        self.assertGreaterEqual(proof["released_at"], rows[0]["started"])

    def test_the_remote_watch_arms_the_lane_there_and_records_its_result_file(self) -> None:
        self.start()
        wait = subprocess.Popen([sys.executable, str(TOOL), "send", "fix-x", "go", "--foreground", "--timeout-min", "0.5",
                                 "--until-file", str(self.result)], env={**self.env, "FAKE_STATE": "working"},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        pid_file = self.peer / "fix-x.remote-pid"
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline and not pid_file.exists():
            time.sleep(0.1)
        armed = json.loads(pid_file.read_text())
        self.assertEqual(armed["lane"], "fix-x")
        command = subprocess.run(["ps", "-ww", "-o", "command=", "-p", str(armed["pid"])], capture_output=True, text=True).stdout
        self.assertIn("remote watch --protocol 6 --backend herdr --lane fix-x", command)
        mirror = json.loads((self.peer / "fix-x.mirror").read_text())
        self.assertEqual(mirror["result_file"], str(self.result))
        self.assertIn("sha256", mirror["marker"])
        self.result.write_text("RESULT: done\n")
        out, err = wait.communicate(timeout=60)
        self.assertIn("ends with 'RESULT: done'", out, err)
        self.assertFalse(pid_file.exists())
        self.assertTrue((self.peer / "fix-x.seen").exists())  # delivered: laneguard there stays quiet

    def test_release_there_removes_only_the_mirror_of_its_pane(self) -> None:
        mirror = self.peer / "fix-z.mirror"
        mirror.parent.mkdir(parents=True)
        mirror.write_text(json.dumps({"lane": "fix-z", "pane_id": "w1:p8"}))
        def release(pane: str, **identity: object) -> dict:
            return self.peer_op("release", "--lane", "fix-z", "--pane", pane,
                                *(["--data", json.dumps(identity)] if identity else []))
        self.assertEqual(release("w1:p2"), {"ok": True, "released": False})  # another lane's record of that name
        self.assertTrue(mirror.exists())
        self.assertEqual(release("w1:p8"), {"ok": True, "released": True})
        self.assertFalse(mirror.exists())
        mirror.write_text(json.dumps({"pane_id": "w1:p8", "started": 2.5}))
        self.assertFalse(release("w1:p8")["released"])  # do not downgrade a legacy record with `started` either
        self.assertFalse(release("w1:p8", started=1.5)["released"])
        self.assertTrue(release("w1:p8", started=2.5)["released"])
        mirror.write_text(json.dumps({"pane_id": "w1:p8", "started": 2.5, "generation": "current"}))
        for identity in ({}, {"started": 2.5}, {"generation": "other", "started": 2.5}):
            self.assertFalse(release("w1:p8", **identity)["released"])
        self.assertEqual(release("w1:p8", generation="current"),
                         {"ok": True, "released": True, "generation": "current"})

    def test_old_coordinator_can_leave_an_unstamped_mirror_for_operator_recovery(self) -> None:
        self.start()
        directory = self.state / "lane"
        mirror = self.peer / "fix-x.mirror"
        legacy = json.loads(mirror.read_text())
        legacy.pop("generation")
        legacy.pop("session")
        mirror.write_text(json.dumps(legacy))
        self.checkpoint("left by the old coordinator")
        # Baseline close has removed the pane and .lane; its release supplies only the pane ID.
        (self.base / "gone").touch()
        (directory / "fix-x.lane").unlink()
        args = ("--lane", "fix-x", "--pane", legacy["pane_id"])
        self.assertEqual(self.peer_op("release", *args), {"ok": True, "released": False})
        self.assertEqual(json.loads(mirror.read_text()), legacy)
        data = json.dumps({"pane_id": "w1:p8", "generation": "replacement", "session": "default"})
        refused = self.peer_op("record", "--lane", "fix-x", "--data", data)
        self.assertIn("missing or invalid Herdr session route", refused["error"])
        # On a known default route, after the operator's independent checks, exact timestamp release works.
        self.assertEqual(self.peer_op("release", *args, "--data", json.dumps({
            "started": legacy["started"], "session": "default"})), {"ok": True, "released": True})
        self.assertFalse(mirror.exists())
        self.assertFalse((self.peer / "fix-x.checkpoints").exists())
        self.assertFalse((directory / "fix-x.released").exists())
        self.assertTrue(self.peer_op("record", "--lane", "fix-x", "--data", data)["ok"])
        self.assertFalse(any(": herdr pane close " in line for line in self.lines()))

    def test_an_unreachable_machine_during_a_wait_is_reported_not_dropped(self) -> None:
        self.start()
        out = self.run_tool("wait", "fix-x", "--foreground", "--until-file", str(self.result), FAKE_SSH_DOWN="1")
        self.assertIn("box2 (me@box) is not reachable over SSH", out.stdout)
        self.assertIn("The lane itself was not touched", out.stdout)
        self.assertIn("check box2 (herdr machine status box2)", out.stdout)  # the machine's own check, named
        self.assertIn(f"re-arm with lane wait fix-x --until-file {self.result}", out.stdout)
        sent = self.run_tool("send", "fix-x", "go", "--foreground", "--until-file", str(self.result), FAKE_SSH_DOWN="1")
        self.assertIn("is not reachable over SSH", sent.stdout)
        self.assertIn("nothing was sent", sent.stdout)
        self.assertFalse(any("agent prompt" in line for line in self.lines()))

    def test_status_asks_each_lane_on_its_machine(self) -> None:
        self.start()
        self.result.write_text("RESULT: BLOCKED need the db name\n")
        self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.02", "--until-file", str(self.result),
                      FAKE_STATE="working")
        rows = json.loads(self.run_tool("status", "--json").stdout)
        self.assertEqual(len(rows), 1)
        self.assertEqual((rows[0]["machine"], rows[0]["pane_id"], rows[0]["result"]),
                         ("box2", "w1:p2", "RESULT: BLOCKED need the db name"))
        down = json.loads(self.run_tool("status", "--json", FAKE_SSH_DOWN="1").stdout)
        self.assertEqual(down[0]["result"], "unknown (machine not reachable)")

    def ssh_calls(self, since: int = 0) -> list[str]:
        return [line for line in self.lines()[since:] if line.startswith("ssh ")]

    def test_ssh_call_budget_of_a_remote_start_and_status(self) -> None:
        """15 SSH calls per remote start before (preflight, version, heavy, two pane lists, two pane runs),
        10 after, 3 of them in a login shell; one `status-batch` per machine instead of heavy plus per-lane calls."""
        self.start()
        calls = self.ssh_calls()
        self.assertEqual(len(calls), 10, "\n".join(calls))
        login = [line for line in calls if "zsh -lc" in line]
        self.assertEqual([line.split("lane remote ")[1].split()[0] for line in login],
                         ["preflight", "fresh", "record"])
        # Every other call is a direct herdr call by the path the preflight reported, without a login shell.
        herdr = str(self.bin_dir / "herdr")
        self.assertTrue(all(line.startswith(f"ssh me@box: {herdr} --session default ") for line in calls
                            if line not in login), "\n".join(calls))
        self.assertFalse(any("remote version" in line or "remote heavy" in line for line in calls))
        # A result there, recorded by a wait: the wait reads it there once for its line, once with its text.
        self.result.write_text("RESULT: BLOCKED need the db name\n")
        before = len(self.lines())
        self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "2", "--until-file", str(self.result))
        self.assertEqual(sum("lane remote result" in line for line in self.ssh_calls(before)), 2)
        for lane in ("fix-y", "fix-z"):
            started = self.run_tool("start", lane, "--kind", "claude", "--cwd", str(self.worktree), "--machine",
                                    "box2", "--share-cwd")
            self.assertEqual(started.returncode, 0, started.stderr)
        before = len(self.lines())
        batched = self.run_tool("status", "--json")
        self.assertEqual(batched.returncode, 0, batched.stderr)
        calls = self.ssh_calls(before)
        self.assertEqual(len(calls), 1, "\n".join(calls))
        self.assertIn("zsh -lc 'lane remote status-batch --protocol 6 --backend herdr --data", calls[0])
        rows = {row["lane"]: row for row in json.loads(batched.stdout)}
        self.assertEqual(set(rows), {"fix-x", "fix-y", "fix-z"})
        self.assertEqual(rows["fix-x"]["result"], "RESULT: BLOCKED need the db name")
        # A peer that refuses status-batch: the per-lane calls, the same rows.
        before = len(self.lines())
        fallback = self.run_tool("status", "--json", FAKE_NO_BATCH="1")
        self.assertEqual(fallback.returncode, 0, fallback.stderr)
        calls = self.ssh_calls(before)
        self.assertIn("lane remote heavy", calls[1])
        self.assertTrue(any("lane remote result" in line for line in calls))
        self.assertGreater(len(calls), 2)
        def steady(text: str) -> str:  # the ages move between the two calls, across units on a loaded machine
            return re.sub(r"\d+(?:\.\d+)? (?:s|min|h) ago", "N ago", text)
        self.assertEqual(steady(fallback.stdout), steady(batched.stdout))
        # Unreachable: one failed call, each lane unknown.
        before = len(self.lines())
        down = json.loads(self.run_tool("status", "--json", FAKE_SSH_DOWN="1").stdout)
        self.assertEqual(len(self.ssh_calls(before)), 1)
        self.assertEqual({row["lane"]: row["result"] for row in down},
                         {"fix-x": "unknown (machine not reachable)", "fix-y": None, "fix-z": None})

    def ssh_argvs(self, log: Path) -> list[list[str]]:
        return [["ssh", *line.split("\037")[:-1]] for line in log.read_text().splitlines()] if log.exists() else []

    def test_short_calls_share_a_master_connection_and_held_streams_have_their_own(self) -> None:
        """Every short call (a start's, a status) carries ControlMaster=auto on <state>/mux-ssh/%C with a
        bounded ControlPersist; the held streams (`remote watch`, `remote lanes`) ControlMaster=no on no path."""
        short_root = Path(tempfile.mkdtemp(dir="/tmp"))  # macOS's TMPDIR would push the sockets past 104 bytes
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(short_root)], check=True))
        self.state = short_root / "state"
        argv_log = self.base / "ssh-argv.log"
        self.env.update(XDG_STATE_HOME=str(self.state), FAKE_COORD_STATE=str(self.state), FAKE_SSH_ARGV=str(argv_log))
        self.start()
        sockets = self.state / "mux-ssh"
        self.assertEqual(stat.S_IMODE(sockets.stat().st_mode), 0o700)
        shared = ["-o", "ControlMaster=auto", "-o", f"ControlPath={sockets}/%C", "-o", "ControlPersist=60"]
        own = ["-o", "ControlMaster=no", "-o", "ControlPath=none"]

        def options(argv: list[str]) -> list[str]:  # the -o pairs after the fixed BatchMode/timeouts/keepalives
            return argv[9:-2]
        calls = self.ssh_argvs(argv_log)
        self.assertEqual(len(calls), 10)
        for argv in calls:
            self.assertEqual(argv[:9], ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o",
                                        "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4"])
            self.assertEqual((options(argv), argv[-2]), (shared, "me@box"), argv)
        argv_log.unlink()
        self.assertEqual(self.run_tool("status", "--json").returncode, 0)
        self.assertEqual([options(argv) for argv in self.ssh_argvs(argv_log)], [shared])
        # A remote lane's wait: its short calls share the master, its held `remote watch` does not.
        argv_log.unlink()
        out = self.run_tool("send", "fix-x", "go", "--foreground", "--timeout-min", "0.02", "--until-file",
                            str(self.result), FAKE_STATE="working")
        self.assertIn("the 0.02-minute wait timed out", out.stdout, out.stderr)
        held = [argv for argv in self.ssh_argvs(argv_log) if "lane remote watch" in argv[-1]]
        self.assertEqual([options(argv) for argv in held], [own])
        self.assertTrue(all(options(argv) == shared for argv in self.ssh_argvs(argv_log) if argv not in held))
        # A coordinator's watch: the held `remote lanes` stream has its own connection too.
        argv_log.unlink()
        self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "0.02", FAKE_STATE="working")
        lanes = [argv for argv in self.ssh_argvs(argv_log) if "lane remote lanes" in argv[-1]]
        self.assertEqual([options(argv) for argv in lanes], [own])

    def test_the_control_path_fits_a_socket_address_for_a_long_home(self) -> None:
        """With a long HOME the sockets move to /tmp/mux-ssh-<uid>; the ControlPath, with ssh's temporary
        `.<16 random>` suffix and %C's 40 hex digits, stays under macOS's 104-byte socket address."""
        sys.path.insert(0, str(ROOT / "mux/lib"))
        self.addCleanup(sys.path.remove, str(ROOT / "mux/lib"))
        import mux_shared
        short_root = Path(tempfile.mkdtemp(dir="/tmp"))
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(short_root)], check=True))
        long_home = self.base / ("h" * 90) / "home"

        def control_path(**env: str) -> str | None:
            with unittest.mock.patch.dict(os.environ, env), \
                    unittest.mock.patch.object(mux_shared, "SSH_CONTROL_TMP", short_root):
                if "XDG_STATE_HOME" not in env:
                    os.environ.pop("XDG_STATE_HOME", None)
                argv = mux_shared.ssh_argv("me@box", ["lane", "remote", "version"])
            paths = [word.removeprefix("ControlPath=") for word in argv if word.startswith("ControlPath=")]
            self.assertEqual(len(paths), 1, argv)
            return None if paths[0] == "none" else paths[0]

        fallback = control_path(HOME=str(long_home))
        self.assertEqual(fallback, f"{short_root}/mux-ssh-{os.getuid()}/%C")
        self.assertLess(len(fallback.replace("%C", "0" * 40).encode()) + len(".0123456789abcdef"), 104)
        self.assertFalse((long_home / ".local/state/mux-ssh").exists())
        # A short state directory keeps them there.
        self.assertEqual(control_path(HOME=str(long_home), XDG_STATE_HOME=str(short_root / "s")),
                         f"{short_root}/s/mux-ssh/%C")
        # The /tmp fallback must be this user's own private directory: else no multiplexing at all.
        (short_root / f"mux-ssh-{os.getuid()}").chmod(0o755)
        self.assertIsNone(control_path(HOME=str(long_home)))
        # A held stream never gets a ControlPath.
        argv = mux_shared.ssh_argv("me@box", ["lane", "remote", "watch"], held=True)
        self.assertEqual(argv[9:13], ["-o", "ControlMaster=no", "-o", "ControlPath=none"])

    def test_a_status_batch_answers_each_lanes_checkpoints_and_job_there(self) -> None:
        self.start()
        (self.peer / "fix-x.checkpoints").write_text("first\nsecond\n")
        answer = self.peer_op("status-batch", "--data", json.dumps([
            {"lane": "fix-x", "file": str(self.result), "marker": {"time": 0.0}, "checkpoints": {"lane": "fix-x", "log": 1, "lines": 0},
             "pane": "w1:p2", "since": 0.0}, {"lane": "../bad"}, "junk"]))
        # Each lane's mux-jobs there and that machine's job warnings ride along: none here.
        self.assertEqual(set(answer), {"ok", "heavy", "lanes", "job_warnings"})
        self.assertEqual(answer["job_warnings"], [])
        self.assertEqual(answer["heavy"]["cores"], 16)
        row = answer["lanes"]["fix-x"]
        self.assertEqual(row["result"], {"file": str(self.result), "exists": False, "line": None, "final": None,
                                         "text": None})
        self.assertEqual(row["checkpoints"]["texts"], ["second"])
        self.assertEqual(row["job"], {"job": None, "age_s": None})  # never sent to: no job of its own
        self.assertEqual(row["jobs"], [])
        self.assertEqual(set(answer["lanes"]), {"fix-x"})

    def test_a_preflight_without_the_version_fields_asks_version_and_heavy_and_logs_in(self) -> None:
        """A peer whose preflight carries no version fields, heavy report or herdr path (an older copy during a
        rolling sync): the separate `version` and `heavy` calls, and every herdr call in a login shell."""
        result = self.start(FAKE_BARE_PREFLIGHT="1")
        self.assertIn("load on box2: 0.5 on 16 cores", result.stdout)
        calls = self.ssh_calls()
        self.assertTrue(any("lane remote version --protocol 6 --backend herdr" in line for line in calls))
        self.assertTrue(any("lane remote heavy --protocol 6 --backend herdr" in line for line in calls))
        self.assertTrue(all("zsh -lc" in line for line in calls), "\n".join(calls))
        self.assertEqual(len(calls), 12)

    def test_read_routes_to_the_lanes_machine_over_ssh(self) -> None:
        self.start()
        out = self.run_tool("read", "fix-x", "--lines", "20")
        self.assertEqual((out.returncode, out.stdout), (0, "Opus 5.5 · Claude Max\n"), out.stderr)
        calls = self.lines()
        self.assertTrue(any(line.startswith("ssh me@box:") and "zsh -lc" in line
                            and "lane remote read --protocol 6 --backend herdr --lane fix-x --lines 20" in line for line in calls))
        # Read there by that machine's own Herdr.
        self.assertEqual(calls[-1], "box2: herdr agent read fix-x --source recent-unwrapped --lines 20")
        down = self.run_tool("read", "fix-x", FAKE_SSH_DOWN="1")
        self.assertEqual(down.returncode, 1)
        self.assertIn("box2 (me@box) is not reachable over SSH", down.stderr)

    def test_status_flags_remote_lanes_waiting_or_without_a_wait(self) -> None:
        self.start()
        rows = json.loads(self.run_tool("status", "--json", FAKE_STATE="blocked").stdout)
        self.assertEqual((rows[0]["machine"], rows[0]["marks"]), ("box2", ["WAITING FOR INPUT", "NO WAIT ARMED"]))
        working = self.run_tool("status", FAKE_STATE="working").stdout
        self.assertIn("fix-x  w1:p2  on box2  claude  working  wait none  [NO WAIT ARMED]", working)
        self.assertIn("warning: 1 lane(s) need you: fix-x", working)
        self.assertEqual(json.loads(self.run_tool("status", "--json").stdout)[0]["marks"], [])  # idle, never sent to

    def test_start_there_honors_the_lane_budget_override_there(self) -> None:
        # The remote lane runs the real lane-heavy there, whose environment (a login zsh, which reads
        # secrets.zsh) sets the override; --force: the real load must not decide it.
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               "--force", LANE_HEAVY_BIN=str(TOOL.with_name("lane-heavy")),
                               LANE_HEAVY_LANE_BUDGET="3", LANE_HEAVY_DIR=str(self.base / "heavy"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("0 live lane(s) of this machine there (budget 3 from LANE_HEAVY_LANE_BUDGET)", result.stdout)
        # The report rides on the preflight, in its login shell: no `heavy` call of its own.
        self.assertTrue(any("zsh -lc 'lane remote preflight --protocol 6 --backend herdr" in line for line in self.lines()))
        self.assertFalse(any("lane remote heavy" in line for line in self.lines()))

    def test_close_handles_the_lanes_jobs_on_its_machine(self) -> None:
        self.start()
        peer = self.peer.parent  # the lane machine's XDG_STATE_HOME
        pid = detached_sleep()
        self.addCleanup(self.kill, pid)
        write_job(peer, "build", "fix-x", "running", pid=pid, summary="pnpm test")
        write_job(peer, "ok", "fix-x", "done")
        log = os.urandom(200_000)
        write_job(peer, "lint", "fix-x", "failed", log=log)
        refused = self.run_tool("close", "fix-x")
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("fix-x: refused: it still owns 1 running mux-job: build (running ", refused.stdout)
        self.assertFalse(any(": herdr pane close " in line for line in self.lines()))
        self.assertTrue((self.peer / "fix-x.mirror").exists())
        self.assertTrue((self.state / "lane/fix-x.lane").exists())
        self.assertTrue(self.alive(pid))
        self.assertTrue((peer / "mux-job/herdr/lint.json").exists())
        closed = self.run_tool("close", "fix-x", "--stop-jobs", MUX_JOB_STOP_S="2")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("fix-x: pane w1:p2 on box2 closed and released; stopped 1 running mux-job (build); "
                      "mux-jobs: removed 1 done (ok); moved ", closed.stdout)
        self.assertFalse(self.alive(pid))
        jobs = self.peer / "fix-x/jobs"  # there, in the lane's directory on its machine
        self.assertIn(f"lint (failed) to {jobs / 'lint'}", closed.stdout)
        self.assertEqual((jobs / "lint/lint.log").read_bytes(), log)
        self.assertTrue((jobs / "build/build.json").exists())
        self.assertEqual(stat.S_IMODE((jobs / "lint").stat().st_mode), 0o700)
        self.assertFalse((peer / "mux-job/herdr/ok.json").exists())
        self.assertFalse((self.state / "lane/fix-x/jobs").exists())  # nothing here
        self.assertFalse((self.peer / "fix-x.mirror").exists())

    def test_a_peer_before_lane_jobs_closes_as_before_and_says_its_jobs_were_left(self) -> None:
        self.start()
        write_job(self.peer.parent, "lint", "fix-x", "failed")
        closed = self.run_tool("close", "fix-x", FAKE_RELEASE="nojobs")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("fix-x: pane w1:p2 on box2 closed and released; its mux-jobs on box2 were left as they are "
                      "(its lane engine predates lane jobs: sync the mux component there)", closed.stdout)
        close = next(line for line in self.lines() if "remote close-mirror" in line)
        self.assertNotIn("jobs", close)
        self.assertTrue((self.peer.parent / "mux-job/herdr/lint.json").exists())

    def test_status_lists_a_remote_lanes_jobs_and_that_machines_orphans(self) -> None:
        self.start()
        write_job(self.peer.parent, "lint", "fix-x", "failed")
        write_job(self.peer.parent, "old", "gone-lane", "failed")
        result = self.run_tool("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("  jobs: lint failed exit 1, 30.0 s (pytest)\n", result.stdout)
        footer = [line for line in result.stdout.splitlines() if "orphaned" in line]
        self.assertEqual(footer, [line for line in footer if line.startswith(
            "warning: on box2: 1 orphaned mux-job whose lane is gone: old (lane gone-lane, failed)")])
        self.assertEqual(len(footer), 1, result.stdout)

    @staticmethod
    def kill(pid: int) -> None:
        try:
            os.killpg(pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass

    @staticmethod
    def alive(pid: int) -> bool:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        return True

    def test_close_refuses_a_working_lane_there(self) -> None:
        self.start()
        refused = self.run_tool("close", "fix-x", FAKE_STATE="working")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("still working", refused.stdout)
        self.assertNotIn("box2: herdr pane close w1:p2", self.lines())
        closed = self.run_tool("close", "fix-x")
        self.assertIn("fix-x: pane w1:p2 on box2 closed and released", closed.stdout)

    def test_close_logs_its_event_here_even_when_the_release_there_fails(self) -> None:
        self.start()
        events = self.state / "lane/fix-x.events"
        start = json.loads(events.read_text().splitlines()[0])
        self.assertEqual((start["ev"], start["machine"], start["pane"]), ("start", "box2", "w1:p2"))
        closed = self.run_tool("close", "fix-x", FAKE_SSH_DOWN="1")
        self.assertEqual(closed.returncode, 1, closed.stdout)
        self.assertIn("mirror release not confirmed on box2", closed.stdout)
        self.assertNotIn("closed and released", closed.stdout)
        last = json.loads(events.read_text().splitlines()[-1])
        self.assertEqual((last["ev"], last["machine"], last["released"], last["generation"]),
                         ("close", "box2", False, start["generation"]))
        self.assertIn("not reachable", last["failure"])
        self.assertFalse((events.parent / "fix-x.released").exists())
        self.assertTrue((self.peer / "fix-x.mirror").exists())
        self.assertTrue((events.parent / "fix-x.lane").exists())
        self.assertFalse(any(": herdr pane close " in line for line in self.lines()))

    def assert_close_did_not_touch_pane(self, closed: subprocess.CompletedProcess[str], expected: str) -> None:
        self.assertEqual(closed.returncode, 1, closed.stdout)
        self.assertIn(expected, closed.stdout)
        self.assertFalse((self.base / "gone").exists())
        self.assertFalse(any(": herdr pane close " in line for line in self.lines()))
        directory = self.state / "lane"
        event = json.loads((directory / "fix-x.events").read_text().splitlines()[-1])
        self.assertEqual((event["ev"], event["released"], event["generation"]),
                         ("close", False, self.record()["generation"]))
        self.assertIn(expected, event["failure"])

    def test_close_cannot_touch_a_replacement_mirror_or_pane(self) -> None:
        self.start()
        original = self.record()
        mirror = self.peer / "fix-x.mirror"
        self.checkpoint("kept")
        proof = self.state / "lane/fix-x.released"
        proof.write_text('{"generation":"historical"}')
        for pane in ("w1:p2", "w8:p1"):
            with self.subTest(pane=pane):
                # The live agent is a replacement with the same name, even if Herdr reused the pane ID.
                replacement = {**json.loads(mirror.read_text()), "generation": "other", "pane_id": pane}
                mirror.write_text(json.dumps(replacement))
                self.routes.unlink()
                closed = self.run_tool("close", "fix-x", FAKE_ASSERT_NAME_RESERVED="1", FAKE_PANE=pane)
                self.assert_close_did_not_touch_pane(closed, "peer mirror is missing or has a different identity")
                self.assertFalse(any(line.startswith("box2/") for line in self.routes.read_text().splitlines()))
                self.assertEqual(self.record(), original)
                self.assertEqual(json.loads(mirror.read_text()), replacement)
                self.assertTrue((self.peer / "fix-x.checkpoints").exists())
                self.assertEqual(json.loads(proof.read_text()), {"generation": "historical"})

    def test_guarded_close_uses_the_non_default_start_route_even_if_saved_machine_changes(self) -> None:
        self.start(FAKE_SAVED_SESSION="review")
        (self.base / "started-fix-x").touch()  # default session has its own agent of the same name and pane ID
        self.assertEqual(self.record()["session"], "review")
        self.assertEqual(json.loads((self.peer / "fix-x.mirror").read_text())["session"], "review")
        closed = self.run_tool("close", "fix-x", FAKE_SAVED_SESSION="default", FAKE_SAVED_TARGET="me@remapped")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertTrue((self.base / "gone.review").exists())
        self.assertFalse((self.base / "gone").exists())
        routes = self.routes.read_text().splitlines()
        self.assertTrue(any(line.startswith("box2/review: agent start fix-x") for line in routes))
        self.assertEqual([line for line in routes if ": pane close " in line], ["box2/review: pane close w1:p2"])
        self.assertFalse(any("ssh me@remapped:" in line for line in self.lines()))
        self.assertTrue((self.state / "lane/fix-x.released").exists())

    def test_a_lanes_wait_read_status_and_watch_there_run_on_its_non_default_session(self) -> None:
        # Start pinned the lane to the saved machine's session "review": the peer's own calls for its
        # wait, read, status and watch go there too, never to the default session a plain herdr call reaches.
        review = {"FAKE_SAVED_SESSION": "review"}
        self.start(**review)
        self.routes.unlink()
        sent = self.run_tool("send", "fix-x", "go", "--foreground", "--timeout-min", "0.5", **review)
        self.assertEqual(sent.returncode, 0, sent.stderr)
        self.assertIn("Herdr lane fix-x settled: idle.", sent.stdout)
        read = self.run_tool("read", "fix-x", "--lines", "20", **review)
        self.assertEqual((read.returncode, read.stdout), (0, "Opus 5.5 · Claude Max\n"), read.stderr)
        self.assertTrue(any("lane remote read" in line for line in self.lines()))
        rows = json.loads(self.run_tool("status", "--json", **review).stdout)
        self.assertEqual((rows[0]["lane"], rows[0]["state"]), ("fix-x", "idle"))
        watched = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "0.05", **review)
        self.assertEqual(watched.returncode, 0, watched.stderr)
        self.assertTrue(any("lane remote lanes" in line or "lane remote poll" in line
                            for line in self.lines()))
        peer = [line for line in self.routes.read_text().splitlines() if line.startswith("box2/")]
        self.assertTrue(any(line.startswith("box2/review: agent wait fix-x") for line in peer), "\n".join(peer))
        self.assertTrue(any(line.startswith("box2/review: agent read fix-x") for line in peer), "\n".join(peer))
        # Every call but the session listing (where the event bus finds review's socket) is review's.
        self.assertIn("box2/default: session list --json", peer)
        self.assertEqual([line for line in peer if not line.startswith("box2/review: ")
                          and not line.endswith(": session list --json")], [])
        # The peer side runs them with an explicit --session (the coordinator's own calls use --machine).
        self.assertTrue(any(line.startswith("box2: herdr agent wait fix-x") for line in self.lines()))

    def test_a_pinned_session_follows_events_on_that_sessions_socket(self) -> None:
        backend = lane_module("backend_herdr")
        listed = {"sessions": [{"name": "default", "default": True, "socket_path": "/run/default.sock"},
                               {"name": "review", "default": False, "socket_path": "/run/review.sock"}]}
        done = subprocess.CompletedProcess([], 0, json.dumps(listed), "")
        with unittest.mock.patch.dict(os.environ, {"HERDR_SOCKET_PATH": "/run/inherited.sock"}), \
                unittest.mock.patch("shutil.which", return_value="/usr/bin/herdr"), \
                unittest.mock.patch("subprocess.run", return_value=done):
            self.assertEqual(backend.events_socket(), Path("/run/inherited.sock"))
            with backend.pinned_herdr("review"):
                self.assertEqual(backend.events_socket(), Path("/run/review.sock"))
            with backend.mirror_route({"pane_id": "w1:p2", "machine": "box2", "session": "review"}):
                self.assertEqual(backend.events_socket(), Path("/run/review.sock"))
            # A Rex mirror, the default session and no mirror pin nothing.
            for record in ({"backend": "rex", "session": "review"}, {"session": "default"}, None):
                with backend.mirror_route(record):
                    self.assertEqual(backend.events_socket(), Path("/run/inherited.sock"), record)
            with self.assertRaises(backend.LaneError), backend.mirror_route({"session": "../x"}):
                pass

    def test_peer_refuses_a_matching_generation_recorded_on_a_different_session(self) -> None:
        self.start(FAKE_SAVED_SESSION="review")
        (self.base / "started-fix-x").touch()
        mirror = self.peer / "fix-x.mirror"
        data = {**json.loads(mirror.read_text()), "session": "default"}
        mirror.write_text(json.dumps(data))
        self.checkpoint("kept")
        closed = self.run_tool("close", "fix-x")
        self.assert_close_did_not_touch_pane(closed, "different identity or session")
        self.assertEqual(json.loads(mirror.read_text()), data)
        self.assertTrue((self.peer / "fix-x.checkpoints").exists())
        self.assertFalse((self.state / "lane/fix-x.released").exists())
        self.assertFalse((self.base / "gone.review").exists())

    def test_peer_claim_refuses_close_without_touching_the_pane(self) -> None:
        self.start()
        mirror = self.peer / "fix-x.mirror"
        original = mirror.read_bytes()
        self.checkpoint("kept")
        with (self.peer / ".claims/fix-x.lock").open("r+b") as claim:
            fcntl.flock(claim, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assert_close_did_not_touch_pane(self.run_tool("close", "fix-x"), "peer lane name is busy")
        self.assertEqual(mirror.read_bytes(), original)
        self.assertTrue((self.peer / "fix-x.checkpoints").exists())
        self.assertFalse((self.state / "lane/fix-x.released").exists())

    def test_peer_claim_blocks_publish_and_release_through_the_actual_pane_close(self) -> None:
        self.start()
        self.checkpoint("clear on close")
        closed = self.run_tool("close", "fix-x", "--wait", FAKE_STATE="working", FAKE_SETTLE_ON_CLOSE="1",
                               FAKE_CONTEND_DURING_CLOSE="1")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertTrue(any("box2: herdr agent wait fix-x --until idle" in line for line in self.lines()))
        release, record = json.loads((self.base / "contenders.json").read_text())
        self.assertEqual(release, {"ok": False, "released": False, "error": "peer lane name is busy"})
        self.assertEqual(record, {"ok": False, "error": "peer lane name is busy"})
        self.assertFalse((self.peer / "fix-x.mirror").exists())
        self.assertFalse((self.peer / "fix-x.checkpoints").exists())
        self.assertTrue((self.state / "lane/fix-x.released").exists())

    def test_remote_starter_does_not_launch_when_peer_refuses_publication(self) -> None:
        claims = self.peer / ".claims"
        claims.mkdir(parents=True)
        with (claims / "fix-x.lock").open("wb") as claim:
            fcntl.flock(claim, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("cannot record its mirror on box2: peer lane name is busy", result.stderr)
        self.assertFalse(any(": herdr agent start " in line for line in self.lines()))
        self.assertFalse((self.peer / "fix-x.mirror").exists())
        self.assertFalse((self.state / "lane/fix-x.lane").exists())

    def test_peer_only_replaces_an_old_mirror_after_its_agent_and_pane_are_gone(self) -> None:
        self.start()
        original = (self.peer / "fix-x.mirror").read_bytes()
        data = json.dumps({"pane_id": "w1:p8", "generation": "other"})
        refused = self.peer_op("record", "--lane", "fix-x", "--data", data)
        self.assertFalse(refused["ok"])
        self.assertEqual((self.peer / "fix-x.mirror").read_bytes(), original)
        (self.base / "gone").touch()
        published = self.peer_op("record", "--lane", "fix-x", "--data", data)
        self.assertTrue(published["ok"], published)
        self.assertEqual(json.loads((self.peer / "fix-x.mirror").read_text())["generation"], "other")

    def test_peer_liveness_check_uses_the_prior_mirrors_non_default_route(self) -> None:
        self.start(FAKE_SAVED_SESSION="review")
        original = (self.peer / "fix-x.mirror").read_bytes()
        self.routes.unlink()
        data = json.dumps({"pane_id": "w1:p8", "generation": "other", "session": "default"})
        refused = self.peer_op("record", "--lane", "fix-x", "--data", data)
        self.assertFalse(refused["ok"])
        self.assertIn("prior mirror's agent", refused["error"])
        # The record op first resolves this machine's own Herdr route for the mirror, then checks liveness.
        self.assertEqual(self.routes.read_text().splitlines(),
                         ["box2/default: session list --json", "box2/review: agent get fix-x"])
        self.assertEqual((self.peer / "fix-x.mirror").read_bytes(), original)

    def test_start_refuses_a_peer_with_unscoped_guarded_publication(self) -> None:
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               FAKE_SAVED_SESSION="review", FAKE_RELEASE="unscoped")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("peer cannot verify the Herdr session when publishing a mirror", result.stderr)
        self.assertFalse(any(": herdr tab create " in line for line in self.lines()))
        self.assertFalse((self.peer / "fix-x.mirror").exists())

    def test_guarded_peer_follows_a_moved_pane_of_the_matching_generation(self) -> None:
        self.start()
        closed = self.run_tool("close", "fix-x", FAKE_PANE="w8:p1")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertIn("box2: herdr pane close w8:p1", self.lines())
        proof = json.loads((self.state / "lane/fix-x.released").read_text())
        self.assertEqual(proof["pane_id"], "w1:p2")

    def test_a_legacy_remote_lane_closes_by_started_and_pane_without_proof(self) -> None:
        self.start()
        directory = self.state / "lane"
        for file in (directory / "fix-x.lane", self.peer / "fix-x.mirror"):
            data = json.loads(file.read_text())
            data.pop("generation")
            data.pop("session")
            file.write_text(json.dumps(data))
        closed = self.run_tool("close", "fix-x")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertFalse((self.peer / "fix-x.mirror").exists())
        self.assertFalse((directory / "fix-x.released").exists())
        event = json.loads((directory / "fix-x.events").read_text().splitlines()[-1])
        self.assertEqual((event["released"], event["recorded_pane"], event["started"]), (True, "w1:p2", data["started"]))
        self.assertNotIn("generation", event)

    def test_route_less_legacy_close_refuses_a_changed_target_or_non_default_mapping(self) -> None:
        self.start()
        local = self.state / "lane/fix-x.lane"
        data = self.record()
        data.pop("session")
        local.write_text(json.dumps(data))
        for route in ({"FAKE_SAVED_SESSION": "review"}, {"FAKE_SAVED_TARGET": "me@remapped"}, {"FAKE_NO_SAVED_SESSION": "1"}):
            self.assert_close_did_not_touch_pane(self.run_tool("close", "fix-x", **route), "legacy lane has no pinned session")
        self.assertTrue((self.peer / "fix-x.mirror").exists())

    def test_a_pane_only_ack_from_an_old_peer_is_not_generation_proof(self) -> None:
        self.start()
        closed = self.run_tool("close", "fix-x", FAKE_RELEASE="old", FAKE_ASSERT_NAME_RESERVED="1")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertIn("acknowledged release without verifying the generation", closed.stdout)
        directory = self.state / "lane"
        self.assertFalse((self.peer / "fix-x.mirror").exists())
        self.assertFalse((directory / "fix-x.released").exists())
        calls = self.lines()
        action = calls.index("box2: herdr pane close w1:p2")
        release = next(i for i, line in enumerate(calls) if "lane remote release" in line)
        self.assertLess(action, release)
        self.assertFalse(any("lane remote close-mirror" in line for line in calls))
        self.assertIs(json.loads((directory / "fix-x.events").read_text().splitlines()[-1])["released"], True)

    def test_old_peer_fallback_pins_the_original_target_and_session(self) -> None:
        self.start(FAKE_SAVED_SESSION="review", FAKE_RELEASE="old")
        (self.base / "started-fix-x").touch()
        self.calls.unlink()
        self.routes.unlink()
        closed = self.run_tool("close", "fix-x", FAKE_RELEASE="old",
                               FAKE_SAVED_TARGET="me@remapped", FAKE_SAVED_SESSION="default")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        self.assertTrue((self.base / "gone.review").exists())
        self.assertFalse((self.base / "gone").exists())
        self.assertTrue(any(line.startswith("ssh me@box:") and "herdr --session review pane close" in line
                            for line in self.lines()))
        self.assertFalse(any("ssh me@remapped:" in line for line in self.lines()))
        self.assertFalse((self.state / "lane/fix-x.released").exists())

    def test_old_peer_fallback_does_not_follow_another_pane(self) -> None:
        self.start()
        closed = self.run_tool("close", "fix-x", FAKE_RELEASE="old", FAKE_PANE="w8:p1")
        self.assert_close_did_not_touch_pane(closed, "the peer does not verify moved panes")
        self.assertFalse(any("lane remote release" in line for line in self.lines()))
        self.assertTrue((self.peer / "fix-x.mirror").exists())
        self.assertFalse((self.state / "lane/fix-x.released").exists())

    def test_ambiguous_or_missing_remote_release_cannot_write_proof(self) -> None:
        self.start()
        directory = self.state / "lane"
        (self.peer / "fix-x.mirror").unlink()
        for reply, reason in (("refusal", "peer refused"), ("", "peer mirror is missing")):
            with self.subTest(reply=reply):
                self.assert_close_did_not_touch_pane(self.run_tool("close", "fix-x", FAKE_RELEASE=reply), reason)
                self.assertFalse((directory / "fix-x.released").exists())
        for reply in ("wrong-generation", "wrong-absence-generation"):
            self.assert_close_did_not_touch_pane(self.run_tool("close", "fix-x", FAKE_RELEASE=reply),
                                                "peer did not confirm the requested identity")
            self.assertTrue((directory / "fix-x.lane").exists())
            self.assertFalse((directory / "fix-x.released").exists())

    def test_lost_close_reply_allows_only_unverified_coordinator_cleanup_on_retry(self) -> None:
        self.start(FAKE_SAVED_SESSION="review")
        directory = self.state / "lane"
        generation = self.record()["generation"]
        (self.base / "started-fix-x").touch()  # the default session still has this agent and pane ID
        first = self.run_tool("close", "fix-x", FAKE_RELEASE="lost-reply")
        self.assertEqual(first.returncode, 1, first.stdout)
        self.assertIn("SSH connection lost after peer call", first.stdout)
        self.assertTrue((self.base / "gone.review").exists())
        self.assertFalse((self.peer / "fix-x.mirror").exists())
        self.assertEqual(self.record()["generation"], generation)
        self.assertFalse((directory / "fix-x.released").exists())
        self.checkpoint("keep this file even if the mirror is missing")
        self.routes.unlink()
        retry = self.run_tool("close", "fix-x", "--wait", FAKE_SAVED_TARGET="me@remapped", FAKE_SAVED_SESSION="default")
        self.assertEqual(retry.returncode, 1, retry.stdout)
        self.assertIn("removed only its matching start record", retry.stdout)
        self.assertIn("pane close and mirror release were not confirmed", retry.stdout)
        self.assertFalse((directory / "fix-x.lane").exists())
        self.assertFalse((directory / "fix-x.released").exists())
        self.assertTrue((self.peer / "fix-x.checkpoints").exists())
        self.assertFalse((self.base / "gone").exists())
        self.assertEqual([line for line in self.routes.read_text().splitlines() if line.startswith("box2/")],
                         ["box2/review: agent get fix-x", "box2/review: pane list"])
        self.assertFalse(any("ssh me@remapped:" in line for line in self.lines()))
        event = json.loads((directory / "fix-x.events").read_text().splitlines()[-1])
        self.assertEqual((event["ev"], event["generation"], event["released"]), ("close", generation, False))
        self.assertIn("not confirmed", event["failure"])

    def test_missing_mirror_preserves_record_for_moved_agent_ambiguous_pane_or_bad_list(self) -> None:
        self.start()
        mirror = self.peer / "fix-x.mirror"
        mirror.unlink()
        original = self.record()
        closed = self.run_tool("close", "fix-x", FAKE_PANE="w8:p1")
        self.assert_close_did_not_touch_pane(closed, "named agent still exists")
        (self.base / "started-fix-x").unlink()
        for env, reason in (({}, "recorded pane still exists"),
                            ({"FAKE_PANE": "w8:p1", "FAKE_PANE_LABEL": "fix-x"}, "a pane carries its label"),
                            ({"FAKE_BAD_PANE_LIST": "1"}, "pane list could not be checked")):
            with self.subTest(env=env):
                self.assert_close_did_not_touch_pane(self.run_tool("close", "fix-x", **env), reason)
                self.assertEqual(self.record(), original)
        # An existing but unreadable mirror is not absence, even if the pane is gone.
        mirror.write_text("not JSON")
        (self.base / "gone").touch()
        self.routes.unlink()
        closed = self.run_tool("close", "fix-x")
        self.assertEqual(closed.returncode, 1, closed.stdout)
        self.assertIn("mirror is unreadable; left untouched", closed.stdout)
        self.assertEqual(self.record(), original)
        self.assertEqual(mirror.read_text(), "not JSON")
        self.assertFalse((self.state / "lane/fix-x.released").exists())
        self.assertFalse(any(line.startswith("box2/") for line in self.routes.read_text().splitlines()))

    def test_peer_can_confirm_a_pane_closed_even_when_it_cannot_remove_the_mirror(self) -> None:
        self.start()
        (self.peer / "fix-x.checkpoints").mkdir()  # existing cleanup cannot unlink a directory
        closed = self.run_tool("close", "fix-x")
        self.assertEqual(closed.returncode, 1, closed.stdout)
        self.assertIn("pane w1:p2 on box2 closed; mirror release not confirmed", closed.stdout)
        self.assertIn("box2: herdr pane close w1:p2", self.lines())
        self.assertTrue((self.peer / "fix-x.mirror").exists())
        directory = self.state / "lane"
        self.assertFalse((directory / "fix-x.lane").exists())
        self.assertFalse((directory / "fix-x.released").exists())
        self.assertIs(json.loads((directory / "fix-x.events").read_text().splitlines()[-1])["released"], False)

    def test_remote_start_rollback_removes_its_generation_without_release_evidence(self) -> None:
        directory = self.state / "lane"
        self.checkpoint("from earlier")
        result = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               FAKE_START_FAIL="1", FAKE_ASSERT_NAME_RESERVED="1")
        self.assertIn("agent_launch_failed", result.stderr)
        for file in (directory / "fix-x.lane", self.peer / "fix-x.mirror", directory / "fix-x.released"):
            self.assertFalse(file.exists())
        self.assertTrue((self.peer / "fix-x.checkpoints").exists())

    def peer_rows(self, *args: str) -> dict[str, dict]:
        """`inventory` or `prune` run on the lane's machine (its own state directory)."""
        result = self.run_tool(*args, "--json", XDG_STATE_HOME=str(self.peer.parent), FAKE_ON_PEER="1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return {row["name"]: row for row in json.loads(result.stdout)["dirs"]}

    def put_there(self) -> Path:
        source = self.base / "brief.md"
        source.write_text("the brief")
        put = self.run_tool("put", "fix-x", str(source))
        self.assertEqual(put.returncode, 0, put.stderr)
        self.assertTrue((self.peer / "fix-x/brief.md").exists())
        return self.peer / "fix-x"

    def test_release_there_records_evidence_where_the_lanes_directory_is_and_prune_runs_there(self) -> None:
        self.start()
        generation = self.record()["generation"]
        directory = self.put_there()
        self.assertEqual(self.peer_rows("inventory")["fix-x"]["state"], "active")  # its mirror record
        closed = self.run_tool("close", "fix-x")
        self.assertEqual(closed.returncode, 0, closed.stdout)
        proof = json.loads((self.peer / "fix-x.released").read_text())
        self.assertGreater(proof.pop("released_at"), directory.stat().st_mtime)
        self.assertEqual(proof, {"v": 1, "lane": "fix-x", "generation": generation, "pane_id": "w1:p2",
                                 "machine": None, "mirror": True, "coordinator_host": proof["coordinator_host"]})
        here = json.loads((self.state / "lane/fix-x.released").read_text())
        self.assertEqual((here["generation"], here["machine"]), (generation, "box2"))
        # There: released, kept while its files are newer than --days, removed when they are not.
        row = self.peer_rows("inventory")["fix-x"]
        self.assertEqual((row["state"], row["prunable"], row["generation"]), ("released", False, generation))
        self.assertIn("newer than the cutoff", row["reason"])
        self.assertIn("fix-x", self.peer_rows("prune", "--days", "0"))
        self.assertFalse(directory.exists())
        # Here: the coordinator's marker names the lane's machine, so a directory of that name here stays.
        (self.state / "lane/fix-x").mkdir()
        result = self.run_tool("prune", "--json")
        self.assertEqual(result.returncode, 0, result.stderr)
        row = json.loads(result.stdout)["dirs"][0]
        self.assertEqual((row["name"], row["state"], row["prunable"]), ("fix-x", "legacy", False))
        self.assertIn("lane on box2", row["reason"])
        self.assertTrue((self.state / "lane/fix-x").exists())

    def test_failed_absent_stale_or_unconfirmed_release_there_writes_no_evidence(self) -> None:
        def assert_no_evidence_there(state: str) -> None:
            self.assertFalse((self.peer / "fix-x.released").exists())
            row = self.peer_rows("prune", "--days", "0")["fix-x"]
            self.assertEqual((row["state"], row["prunable"]), (state, False))
            self.assertTrue((self.peer / "fix-x/brief.md").exists())

        with self.subTest("the mirror release fails there"):
            self.start()
            self.put_there()
            (self.peer / "fix-x.checkpoints").mkdir()  # cleanup cannot unlink a directory: the release fails
            self.assertEqual(self.run_tool("close", "fix-x").returncode, 1)
            self.assertTrue((self.peer / "fix-x.mirror").exists())
            assert_no_evidence_there("active")
            (self.peer / "fix-x.checkpoints").rmdir()
            (self.peer / "fix-x.mirror").unlink()
            (self.base / "gone").unlink()
            (self.base / "started-fix-x").unlink(missing_ok=True)
        with self.subTest("the mirror is absent there: an absence check is no release"):
            self.start()
            (self.peer / "fix-x.mirror").unlink()
            (self.base / "started-fix-x").unlink()
            (self.base / "gone").touch()
            closed = self.run_tool("close", "fix-x")
            self.assertIn("removed only its matching start record", closed.stdout)
            self.assertFalse((self.state / "lane/fix-x.released").exists())
            assert_no_evidence_there("legacy")
            (self.base / "gone").unlink()
        with self.subTest("a start never confirmed"):
            self.start()
            record = self.record()
            (self.state / "lane/fix-x.lane").write_text(json.dumps({**record, "starting": True}))
            closed = self.run_tool("close", "fix-x")
            self.assertEqual(closed.returncode, 0, closed.stdout)
            self.assertFalse((self.peer / "fix-x.mirror").exists())
            self.assertFalse((self.state / "lane/fix-x.released").exists())
            assert_no_evidence_there("legacy")
            (self.base / "gone").unlink()
            (self.base / "started-fix-x").unlink(missing_ok=True)
        with self.subTest("a start rolled back"):
            self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                          FAKE_START_FAIL="1")
            self.assertFalse((self.peer / "fix-x.mirror").exists())
            assert_no_evidence_there("legacy")
        with self.subTest("a stale legacy mirror stays live there"):
            (self.peer / "fix-x.mirror").write_text(json.dumps({"lane": "fix-x", "pane_id": "w1:p8", "started": 2.5}))
            assert_no_evidence_there("active")

    def test_only_an_attested_guarded_close_writes_evidence_there(self) -> None:
        """Mixed versions: an older coordinator (no "confirmed" field, or `remote release` after closing the
        pane itself) never makes the lane's machine write evidence; the field must be literally true."""
        for how, op, extra in (("an older coordinator's close-mirror", "close-mirror", {}),
                               ("a non-boolean confirmation", "close-mirror", {"confirmed": "yes"}),
                               ("remote release, even attested", "release", {"confirmed": True}),
                               ("an attested guarded close", "close-mirror", {"confirmed": True})):
            with self.subTest(how):
                self.start()
                record = self.record()
                self.put_there()
                payload = {**{key: record[key] for key in ("generation", "started")}, "session": "default", **extra}
                args = ["--lane", "fix-x", "--pane", "w1:p2", "--data", json.dumps(payload)]
                answer = self.peer_op(op, *args, *(["--timeout-ms", "0"] if op == "close-mirror" else []))
                self.assertEqual((answer.get("ok"), answer.get("released")), (True, True), answer)
                self.assertFalse((self.peer / "fix-x.mirror").exists())
                proof = self.peer / "fix-x.released"
                if extra.get("confirmed") is True and op == "close-mirror":
                    self.assertEqual(json.loads(proof.read_text())["generation"], record["generation"])
                    self.assertEqual(self.peer_rows("inventory")["fix-x"]["state"], "released")
                else:
                    self.assertFalse(proof.exists())
                    self.assertEqual(self.peer_rows("inventory")["fix-x"]["state"], "legacy")
                proof.unlink(missing_ok=True)
                (self.state / "lane/fix-x.lane").unlink()  # the coordinator's side, closed by hand here
                (self.base / "started-fix-x").unlink(missing_ok=True)
                (self.base / "gone").unlink(missing_ok=True)

    def test_a_guarded_close_there_starts_that_machines_daily_auto_prune(self) -> None:
        old = self.peer / "old-a"
        old.mkdir(parents=True)
        (old / "result.md").write_text("RESULT: done\n")
        when = time.time() - 30 * 86_400
        for path in (old / "result.md", old):
            os.utime(path, (when, when))
        (self.peer / "old-a.released").write_text(json.dumps({"v": 1, "lane": "old-a", "generation": "g1",
                                                              "pane_id": "w1:p7", "machine": None,
                                                              "released_at": time.time() - 20 * 86_400}))
        (self.peer / "legacy-b").mkdir()
        os.utime(self.peer / "legacy-b", (when, when))
        self.start()
        record = self.record()
        self.put_there()
        payload = {**{key: record[key] for key in ("generation", "started")}, "session": "default", "confirmed": True}
        result = self.run_tool("remote", "close-mirror", "--protocol", "6", "--lane", "fix-x", "--pane", "w1:p2",
                               "--data", json.dumps(payload), "--timeout-ms", "0", XDG_STATE_HOME=str(self.peer.parent),
                               FAKE_ON_PEER="1", LANE_AUTO_PRUNE="1")
        self.assertEqual(json.loads(result.stdout).get("released"), True, result.stdout + result.stderr)
        log = self.peer / ".auto-prune/log"
        deadline = time.monotonic() + 15
        while not log.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertTrue(log.exists(), "the guarded close started no auto-prune there")
        self.assertFalse(os.path.lexists(old))
        self.assertTrue((self.peer / "legacy-b").is_dir())  # no evidence: inventory only
        self.assertTrue((self.peer / "fix-x").is_dir())  # just released: newer than the cutoff
        self.assertIn("removed 1", log.read_text())

    def test_the_coordinator_attests_only_a_confirmed_start(self) -> None:
        for starting in (False, True):
            with self.subTest(starting=starting):
                self.start()
                if starting:
                    record = self.record()
                    (self.state / "lane/fix-x.lane").write_text(json.dumps({**record, "starting": True}))
                self.assertEqual(self.run_tool("close", "fix-x").returncode, 0)
                sent = [line for line in self.lines() if "remote close-mirror" in line][-1]
                self.assertEqual('"confirmed": true' in sent, not starting, sent)
                (self.peer / "fix-x.released").unlink(missing_ok=True)
                (self.base / "gone").unlink(missing_ok=True)
                (self.base / "started-fix-x").unlink(missing_ok=True)

    def test_local_lanes_never_touch_ssh_or_machine(self) -> None:
        result = self.run_tool("wait", "lane-l", "--foreground", "--timeout-min", "0.02")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse([line for line in self.lines() if line.startswith("ssh") or line.startswith("box2")])

    def checkpoint(self, text: str) -> None:
        """What `lane checkpoint` appends on the lane's machine."""
        self.peer.mkdir(parents=True, exist_ok=True)
        path = self.peer / "fix-x.checkpoints"
        with path.open("a") as handle:
            handle.write(json.dumps({"time": "t", "pane": "w1:p2", "text": text}) + "\n")

    def test_a_checkpoint_on_the_lanes_machine_ends_the_wait_here(self) -> None:
        self.start()
        self.checkpoint("from before")
        wait = subprocess.Popen([sys.executable, str(TOOL), "send", "fix-x", "go", "--foreground", "--timeout-min", "0.5",
                                 "--until-file", str(self.result)], env={**self.env, "FAKE_STATE": "working"},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline and not any("remote watch" in line for line in self.lines()):
            time.sleep(0.1)
        self.checkpoint("night lanes may be released")
        out, err = wait.communicate(timeout=60)
        self.assertEqual(wait.returncode, 4, err)
        self.assertIn("Herdr lane fix-x: CHECKPOINT night lanes may be released (still working); "
                      f"re-arm: lane wait fix-x --until-file {self.result}.", out)
        calls = self.lines()
        baseline = next(n for n, line in enumerate(calls) if "lane remote checkpoints --protocol 6 --backend herdr --marker" in line)
        self.assertLess(baseline, next(n for n, line in enumerate(calls) if line.startswith("box2: herdr agent prompt")))
        sent = json.loads((self.state / "lane/fix-x.sent").read_text())
        self.assertEqual(sent["checkpoints"], {"lane": "fix-x", "file": None, "pattern": "^CHECKPOINT", "log": 2,
                                               "lines": 0})
        # A result that overtakes a checkpoint there names it here.
        self.checkpoint("pick a port")
        self.result.write_text("RESULT: done\n")
        done = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.5", "--until-file", str(self.result))
        self.assertIn("ends with 'RESULT: done'. The lane is idle.", done.stdout)
        self.assertIn("Checkpoints since the send: pick a port.", done.stdout)

    def lane_checkpoint(self, text: str) -> subprocess.CompletedProcess[str]:
        """`lane checkpoint` run by the lane in its own pane on its machine, where only the mirror record
        names it (the start record is the coordinator's) and its agent carries no lane name."""
        return self.run_tool("checkpoint", text, XDG_STATE_HOME=str(self.peer.parent), FAKE_ON_PEER="1",
                             HERDR_PANE_ID="w1:p2", LOOMATIC_LANE="fix-x")

    def test_a_remote_lanes_own_checkpoint_is_recorded_there_and_wakes_the_wait_and_watch_here(self) -> None:
        # The checkpoint command found its lane only by agent name or start record, never by the mirror.
        self.start()
        task = self.base / "task.md"
        task.write_text("## Objective\nx\n## Acceptance\ny\n")
        brief = self.run_tool("brief", "fix-x", "--task", str(task), "--read-only", "--result", str(self.result))
        self.assertEqual(brief.returncode, 0, brief.stderr)
        briefed = next(self.peer.glob("fix-x/brief-*.md")).read_text()
        self.assertIn("on another machine: reach it only through your result file and checkpoints", briefed)
        self.assertIn('run `lane checkpoint "<text>"` and carry on', briefed)  # the command run below
        wait = subprocess.Popen([sys.executable, str(TOOL), "send", "fix-x", "go", "--foreground", "--timeout-min", "0.5",
                                 "--until-file", str(self.result)], env={**self.env, "FAKE_STATE": "working"},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline and not any("remote watch" in line for line in self.lines()):
            time.sleep(0.1)
        noted = self.lane_checkpoint("which port, 8080 or 9090?")
        self.assertEqual(noted.returncode, 0, noted.stderr)
        self.assertIn(f"checkpoint recorded for lane fix-x in {self.peer / 'fix-x.checkpoints'}", noted.stdout)
        out, err = wait.communicate(timeout=60)
        self.assertEqual(wait.returncode, 4, err)
        self.assertIn("Herdr lane fix-x: CHECKPOINT which port, 8080 or 9090? (still working); "
                      f"re-arm: lane wait fix-x --until-file {self.result}.", out)
        # The coordinator's watch reports the next one, with its text; the log stays on the lane's machine.
        self.assertEqual(self.lane_checkpoint("8080 is taken: using 9090").returncode, 0)
        watched = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "0.3", FAKE_STATE="working")
        self.assertEqual(watched.returncode, 4, watched.stdout + watched.stderr)
        self.assertIn("8080 is taken: using 9090", watched.stdout)
        self.assertNotIn("which port", watched.stdout)  # told once: the wait above moved the baseline
        self.assertEqual([json.loads(line)["text"] for line in (self.peer / "fix-x.checkpoints").read_text().splitlines()],
                         ["which port, 8080 or 9090?", "8080 is taken: using 9090"])
        self.assertFalse((self.state / "lane/fix-x.checkpoints").exists())
        # A pane no record here names is still no lane.
        stray = self.run_tool("checkpoint", "x", XDG_STATE_HOME=str(self.peer.parent), FAKE_ON_PEER="1",
                              HERDR_PANE_ID="w1:p7", FAKE_PANE="w1:p7")
        self.assertEqual(stray.returncode, 1, stray.stdout)
        self.assertIn("pane w1:p7 is not a lane", stray.stderr)

    def test_without_a_result_file_a_remote_lane_is_watched_there(self) -> None:
        self.start()
        out = self.run_tool("send", "fix-x", "go", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertIn("Herdr lane fix-x settled: idle.", out.stdout)
        watch = next(line for line in self.lines() if "lane remote watch" in line)
        self.assertNotIn("--file", watch)
        self.assertIn("box2: herdr agent wait fix-x --timeout 30000", self.lines())  # no event bus in the fake

    def test_a_herdr_mirror_is_never_released_as_a_rex_one(self) -> None:
        # The peer also keeps Rex mirrors (scripts/test_lane_rex.py): its version says so, and a Rex route never
        # matches a Herdr mirror of the same name and identity.
        self.assertIs(self.peer_op("version")["rex_mirror"], True)
        self.peer.mkdir(parents=True)
        mirror = self.peer / "fix-r.mirror"
        mirror.write_text(json.dumps({"lane": "fix-r", "pane_id": "w1:p8", "generation": "g", "session": "default"}))
        refused = self.peer_op("release", "--lane", "fix-r", "--pane", "w1:p8", "--data",
                               json.dumps({"generation": "g", "backend": "rex"}))
        self.assertEqual(refused, {"ok": True, "released": False})
        self.assertTrue(mirror.exists())
        released = self.peer_op("release", "--lane", "fix-r", "--pane", "w1:p8", "--data",
                                json.dumps({"generation": "g", "session": "default"}))
        self.assertIs(released["released"], True)

    def test_a_remote_watch_stops_when_its_coordinator_goes_away(self) -> None:
        result = subprocess.run([sys.executable, str(TOOL), "remote", "watch", "--protocol", "6", "--lane", "fix-x",
                                 "--file", str(self.result), "--timeout-ms", "20000"], env=self.env,
                                stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=30)
        self.assertEqual(json.loads(result.stdout), {"state": None, "error": "coordinator_gone", "reported": []})
        version = subprocess.run([sys.executable, str(TOOL), "remote", "version", "--protocol", "2"], env=self.env,
                                 capture_output=True, text=True, timeout=30)
        self.assertEqual(json.loads(version.stdout), {"error": "protocol", "protocol": 6})


    def test_a_brief_and_its_result_file_are_on_the_lanes_machine(self) -> None:
        self.start()
        task = self.base / "task.md"
        task.write_text("## Objective\n\nx\n\n## Acceptance\n\ny\n")
        made = self.run_tool("brief", "fix-x", "--task", str(task), "--read-only")
        self.assertEqual(made.returncode, 0, made.stderr)
        record = self.record()
        self.assertIn(f"brief: {record['brief']} on box2\nresult: {record['brief_result']} on box2", made.stdout)
        text = Path(record["brief"]).read_text()
        self.assertIn("- Machine: box2", text)
        self.assertIn("on another machine: reach it only through your result file and checkpoints", text)
        for op in ("remote dir", "remote put"):
            self.assertTrue(any(f"lane {op}" in line for line in self.lines()), op)

    def test_put_new_result_watch_result_and_allow_work_on_the_machine(self) -> None:
        """A remote lane is set up, watched, read and granted through lane alone."""
        self.start()
        lanes = self.state / "lane"
        brief = self.base / "brief.md"
        brief.write_text("the brief\n")
        put = self.run_tool("put", "fix-x", str(brief))
        self.assertEqual(put.returncode, 0, put.stderr)
        self.assertEqual(put.stdout.strip(), f"{self.peer / 'fix-x/brief.md'} on box2")
        self.assertEqual((self.peer / "fix-x/brief.md").read_text(), "the brief\n")
        self.assertTrue(any("lane remote put --protocol 6 --backend herdr --lane fix-x --data brief.md" in line
                            for line in self.lines()))
        sent = self.run_tool("send", "fix-x", "do it", "--no-wait", "--new-result")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        result = Path(self.record()["result_file"])
        self.assertEqual(result.parent, self.peer / "fix-x")
        self.assertTrue(any("lane remote dir" in line for line in self.lines()))
        watcher = subprocess.Popen([sys.executable, str(TOOL), "watch", "fix-x", "--foreground", "--timeout-min", "0.3"],
                                   env={**self.env, "LANE_WATCH_REMOTE_POLL_S": "0.3", "LANE_WATCH_POLL_S": "0.2",
                                        "LANE_IDLE_GRACE_S": "600"}, stdout=subprocess.PIPE, text=True)
        # One held call there, which names itself as the lane's wait for laneguard there.
        deadline = time.monotonic() + 15
        while not (self.peer / "fix-x.remote-pid").exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertTrue((self.peer / "fix-x.remote-pid").exists())
        result.write_text("changed x\nRESULT: done\n")
        out, _ = watcher.communicate(timeout=60)
        self.assertEqual(watcher.returncode, 0, out)
        self.assertIn(f"Herdr lane fix-x: {result} on box2 ends with 'RESULT: done' (lane idle).", out)
        self.assertIn(f"Local copy: {lanes / 'fix-x.result.md'}.", out)
        held = [line for line in self.lines() if "lane remote lanes" in line]
        self.assertEqual(len(held), 1, held)
        self.assertIn("--lane fix-x --data", held[0])
        self.assertFalse(any("lane remote poll" in line for line in self.lines()))
        self.assertFalse((self.peer / "fix-x.remote-pid").exists())
        shown = self.run_tool("result", "fix-x")
        self.assertEqual(shown.returncode, 0, shown.stderr)
        self.assertIn(f"{result} on box2: complete: ends with 'RESULT: done'", shown.stdout)
        self.assertIn("changed x", shown.stdout)
        granted = self.run_tool("allow", "fix-x", "+merge")
        self.assertEqual(granted.returncode, 0, granted.stderr)
        self.assertEqual(json.loads((self.peer / "fix-x.mirror").read_text())["allow"], ["merge"])
        self.assertEqual(self.record()["allow"], ["merge"])

    def test_start_wt_branch_makes_the_worktree_on_the_machine(self) -> None:
        wt = self.bin_dir / "wt"
        wt.write_text('#!/bin/sh\necho "wt $*" >> "$FAKE_LOG"\nmkdir -p "$FAKE_DIR/tree"\n'
                      'printf \'{"action":"created","branch":"feat/y","path":"%s","base_branch":"main"}\\n\' '
                      '"$FAKE_DIR/tree"\n')
        wt.chmod(0o755)
        shutil.copytree(self._git_empty, self.worktree, dirs_exist_ok=True)
        result = self.run_tool("start", "fix-y", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                               "--wt-branch", "feat/y")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"worktree: created feat/y at {self.base / 'tree'} from main", result.stdout)
        self.assertTrue(any("lane remote worktree --protocol 6 --backend herdr --cwd" in line for line in self.lines()))
        self.assertEqual(self.record("fix-y")["cwd"], str(self.base / "tree"))
        [row] = json.loads(self.run_tool("status", "--json").stdout)  # the branch on a remote lane
        self.assertEqual((row["machine"], row["branch"]), ("box2", "feat/y"))
        self.assertIn("  branch: feat/y", self.run_tool("status").stdout)
        self.assertIn(f"box2: herdr tab create --workspace w1 --label fix-y --cwd {self.base / 'tree'} "
                      "--env LOOMATIC_LANE=fix-y --no-focus",
                      self.lines())

    def test_start_wt_branch_tracks_a_branch_only_origin_has_on_the_machine(self) -> None:
        """A missing --wt-branch on a remote lane: the peer fetches origin/B and tracks it; a second base is refused there."""
        wt = self.bin_dir / "wt"  # wt -C <repo> switch [--create] B ...: a tracking branch when origin/B exists
        wt.write_text('#!/bin/sh\necho "wt $*" >> "$FAKE_LOG"\nmkdir -p "$FAKE_DIR/tree"\n'
                      'case " $* " in *" --create "*) from="";; *) git -C "$2" branch -q --track "$4" "origin/$4"; '
                      'from=",\\"from_remote\\":\\"origin/$4\\"";; esac\n'
                      'printf \'{"action":"created","branch":"%s","path":"%s"%s}\\n\' "$4" "$FAKE_DIR/tree" "$from"\n')
        wt.chmod(0o755)
        git = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t",
               "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}
        upstream = self.base / "upstream"
        subprocess.run(["git", "init", "-q", str(upstream)], check=True, env=git)
        subprocess.run(["git", "-C", str(upstream), "commit", "-q", "--allow-empty", "-m", "init"], check=True, env=git)
        repo = self.base / "remote-repo"
        subprocess.run(["git", "clone", "-q", str(upstream), str(repo)], check=True, env=git)
        subprocess.run(["git", "-C", str(upstream), "branch", "feat/r"], check=True, env=git)  # pushed elsewhere later
        env = {"GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        refused = self.run_tool("start", "fix-r0", "--kind", "claude", "--cwd", str(repo), "--machine", "box2",
                                "--wt-branch", "feat/r", "--base", "origin/main", **env)
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("two candidate bases", refused.stderr)
        self.assertTrue(any("lane remote worktree --protocol 6 --backend herdr --cwd" in line for line in self.lines()))
        self.assertFalse(any(line.startswith("wt ") for line in self.lines()))
        result = self.run_tool("start", "fix-r", "--kind", "claude", "--cwd", str(repo), "--machine", "box2",
                               "--wt-branch", "feat/r", **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"worktree: created feat/r at {self.base / 'tree'} from origin/feat/r, tracking origin/feat/r",
                      result.stdout)
        self.assertIn(f"wt -C {repo} switch feat/r --no-cd --no-hooks --format json", self.lines())
        self.assertEqual(self.record("fix-r")["cwd"], str(self.base / "tree"))

    def test_coordinator_killed_between_remote_answer_and_print_leaves_result_unread_on_peer(self) -> None:
        self.start()
        self.run_tool("send", "fix-x", "go", "--no-wait", "--until-file", str(self.result))
        self.result.write_text("RESULT: done\n")
        # Direct remote watch (with open coordinator stdin) returns "result" without writing fix-x.seen on the peer.
        marker = json.loads((self.state / "lane/fix-x.sent").read_text())
        keep_r, keep_w = os.pipe()
        try:
            rw = subprocess.Popen(
                [sys.executable, str(TOOL), "remote", "watch", "--protocol", "6", "--lane", "fix-x",
                 "--file", str(self.result), "--marker", json.dumps(marker), "--timeout-ms", "5000"],
                env={**self.env, "XDG_STATE_HOME": str(self.peer.parent), "FAKE_ON_PEER": "1"},
                stdin=keep_r, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            os.close(keep_r)
            keep_r = -1
            rw_out, rw_err = rw.communicate(timeout=30)
        finally:
            if keep_r >= 0:
                os.close(keep_r)
            os.close(keep_w)
        self.assertEqual(rw.returncode, 0, rw_err)
        ans = json.loads(rw_out)
        self.assertEqual(ans["state"], "result", ans)
        self.assertFalse((self.peer / "fix-x.seen").exists())
        # Kill the coordinator process right after wait_message() returns (after remote answer, before print).
        kill_script = (
            "import os, signal, sys\n"
            "sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "from mux_lane import cli, sending\n"
            "real_wait_message = sending.wait_message\n"
            "def kill_before_print(*a, **kw):\n"
            "    msg = real_wait_message(*a, **kw)\n"
            "    os.kill(os.getpid(), signal.SIGKILL)\n"
            "    return msg\n"
            "sending.wait_message = kill_before_print\n"
            "sys.argv = ['lane', 'wait', 'fix-x', '--foreground', '--until-file', sys.argv[2], '--timeout-min', '0.1']\n"
            "sys.exit(cli.main())\n"
        )
        killed = subprocess.run([sys.executable, "-c", kill_script, str(ROOT / "mux/lib"), str(self.result)],
                                env=self.env, capture_output=True, text=True, timeout=30)
        self.assertEqual(killed.returncode, -signal.SIGKILL)
        self.assertEqual(killed.stdout, "")
        # Result MUST still be unread on the lane machine!
        self.assertFalse((self.peer / "fix-x.seen").exists())

    def test_slow_remote_seen_does_not_delay_local_flush(self) -> None:
        self.start()
        self.run_tool("send", "fix-x", "go", "--no-wait", "--until-file", str(self.result))
        self.result.write_text("RESULT: done\n")
        out = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "0.2",
                            LANE_WATCH_REMOTE_POLL_S="0.2", LANE_WATCH_POLL_S="0.1",
                            FAKE_SLOW_SEEN="0.5")
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertIn("ends with 'RESULT: done'", out.stdout)
        # When `remote seen` started on the peer, local `.sent["delivered"]` was ALREADY flushed on disk!
        saw = json.loads((self.base / "seen-saw-delivered.json").read_text())
        self.assertTrue(saw["delivered"], "local flush must complete before remote('seen') runs")
        self.assertTrue((self.peer / "fix-x.seen").exists())

    def test_remote_watch_rearm_settled_after_result_told_while_working(self) -> None:
        for mode_env in ({},):
            with self.subTest(mode_env=mode_env):
                # Every watch that must end on its news has 2 min for it (12 s could pass before a loaded machine
                # ran the remote call); only the silent one below waits out a short timeout, as its point is.
                (self.state / "lane/fix-x.lane").unlink(missing_ok=True)
                (self.state / "lane/fix-x.sent").unlink(missing_ok=True)
                (self.peer / "fix-x.mirror").unlink(missing_ok=True)
                (self.peer / "fix-x.seen").unlink(missing_ok=True)
                (self.base / "started-fix-x").unlink(missing_ok=True)
                self.result.unlink(missing_ok=True)
                self.start()
                self.run_tool("send", "fix-x", "go", "--no-wait", "--until-file", str(self.result))
                self.result.write_text("RESULT: done\n")
                common = {"LANE_WATCH_REMOTE_POLL_S": "0.2", "LANE_WATCH_POLL_S": "0.1",
                          "LANE_IDLE_GRACE_S": "600", **mode_env}
                first = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "2",
                                      FAKE_STATE="working", **common)
                self.assertEqual(first.returncode, 0, first.stderr)
                self.assertIn("ends with 'RESULT: done' (lane working)", first.stdout)
                self.assertEqual(json.loads((self.state / "lane/fix-x.sent").read_text())["delivered"]["state"],
                                 "working")
                self.assertTrue((self.peer / "fix-x.seen").exists())
                # Not acknowledged yet: the re-arm is refused at once, then `ack` lets it arm.
                refused = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "2",
                                        FAKE_STATE="idle", **common)
                self.assertEqual(refused.returncode, 2, refused.stdout + refused.stderr)
                self.assertIn("fix-x: 'RESULT: done' told", refused.stdout)
                self.assertEqual(self.run_tool("ack", "fix-x").returncode, 0)
                # Lane settles -> re-armed watch reports "settled" once
                settled = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "2",
                                        FAKE_STATE="idle", **common)
                self.assertEqual(settled.returncode, 0, settled.stderr)
                self.assertIn("Herdr lane fix-x on box2 settled: idle", settled.stdout)
                self.assertIn("settled", json.loads((self.state / "lane/fix-x.sent").read_text())["reported"])
                # Further re-arm -> silent (a remote lane is never "finished" here: its file there may change)
                silent = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "0.02",
                                       FAKE_STATE="idle", **common)
                self.assertIn("no event from fix-x", silent.stdout)
                # New result SHA -> reported normally
                self.result.write_text("v2\nRESULT: done v2\n")
                newer = self.run_tool("watch", "fix-x", "--foreground", "--timeout-min", "2",
                                      FAKE_STATE="idle", **common)
                self.assertIn("ends with 'RESULT: done v2' (lane idle)", newer.stdout)


if __name__ == "__main__":
    unittest.main()
