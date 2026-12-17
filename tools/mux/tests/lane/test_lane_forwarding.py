#!/usr/bin/env python3
"""Remote lanes by forwarding (#220, D16): `--machine` and every later command on a remote lane run in the target's
own `lane`, over SSH, with this machine's cursors.

Pins:
- The target comes from `mux hosts` (box2, SSH target me@box: the label is not the host name) and runs `lane forwarded
  --interface N`; the command's words, the coordinator (this machine and its pane: never a pane variable there) and its
  local files travel on stdin, so spaces and shell words arrive as typed and no local path is read there.
- A missing `lane` there, an unreachable host and a hung target are told apart and bounded; another interface is
  refused there before anything is done, naming the machine to sync.
- The pointer binds the name to the block there: a reused name is refused, and `close` drops the stale pointer.
- A forwarded wait runs in the foreground there against this machine's cursor and never advances a cursor of the
  target's; the cursor here advances only for a delivered outcome. A watch over several machines ends the
  others on the first outcome; a Codex thread is woken here.
- Interface 2 (#234 B7): a lane's assignment record stays on its machine, which writes `delivered` once it handed the
  outcome over; the caller's cursor of it is kept here, beside the pointer, only once the outcome was delivered here
  (a connection lost in between: the re-armed wait returns the result again). A machine on interface 1 is refused on
  either side.
- Billing and login are checked there (its settings), the role is resolved here (never there), and the trust decision
  is the coordinator's, each tested in both directions of disagreement.
- Rex and Herdr: a Rex host forwards the same way.

Fakes: fake_forwarding (Herdr answering as this machine or box2, ssh, zsh, claude); the Rex host fixture of
test_lane_sub_coordinator_tree. No live multiplexer or network is touched.
"""
from __future__ import annotations

import argparse
import contextlib
import hashlib
import io
import json
import errno
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_forwarding import FAKE_HERDR, FORWARD_SSH, FORWARD_ZSH  # noqa: E402
from loomatic_testkit.constants import constants, merged  # noqa: E402
from test_lane_sub_coordinator_tree import RemoteRexTestCase, wrap_executable  # noqa: E402
from test_lane_coordination import FAKE_WT, kill_group  # noqa: E402
from test_lane_core import TOOL, assign, assignment, git_repo, no_auto_prune, usage_rows  # noqa: E402

ROOT = Path(__file__).resolve().parents[4]
LIB = ROOT / "tools/mux/lib"
NO_AUTO_PRUNE = no_auto_prune()

# A target lane engine speaking another interface (FAKE_INTERFACE), as a checkout of another version would.
OTHER_INTERFACE = f'''#!{sys.executable}
import os, sys
sys.path.insert(0, {str(LIB)!r})
import mux_lane.config as config
config.FORWARD_INTERFACE = int(os.environ["FAKE_INTERFACE"])
from mux_lane import ctx
ctx.LAUNCHER_BACKEND = "herdr"
from mux_lane.cli import main
sys.exit(main())
'''
# A target lane engine from before forwarding: argparse knows no `forwarded` command.
BEFORE_FORWARDING = '''#!/bin/sh
echo "usage: lane [-h] <command> ..." >&2
echo "lane: error: argument <command>: invalid choice: 'forwarded' (choose from 'start', 'close', 'remote')" >&2
exit 2
'''
# ssh whose connection drops once the forwarded command there ended (FAKE_SSH_CUT): the command ran and printed its
# outcome there, none of its output reaches here, and ssh exits 255 as on a dropped connection.
CUT_SSH = """#!/bin/sh
uncut="$(dirname "$0")/ssh-uncut"
if [ -n "$FAKE_SSH_CUT" ]; then "$uncut" "$@" > /dev/null; echo "Connection to box2 closed by remote host." >&2; exit 255; fi
exec "$uncut" "$@"
"""
# The lane's machine's login shell with a pane variable of its own (a terminal there, SendEnv), FAKE_PEER_REX_BLOCK.
LEAKY_ZSH = """#!/bin/sh
if [ -n "$FAKE_PEER_REX_BLOCK" ]; then export REX_BLOCK="$FAKE_PEER_REX_BLOCK"; fi
exec "$(dirname "$0")/zsh-unleaked" "$@"
"""
# A Pi that logs each call (with where it ran) and is logged in, except on box2 with FAKE_PEER_PI_LOGGED_OUT.
FAKE_PI = '''#!/bin/sh
if [ -n "$FAKE_ON_PEER" ]; then where=box2; else where=local; fi
echo "$where: pi $*" >> "$FAKE_DIR/pi.log"
if [ -n "$FAKE_ON_PEER" ] && [ -n "$FAKE_PEER_PI_LOGGED_OUT" ]; then echo '{"status": "not_ready"}'; exit 1; fi
echo '{"status": "ready"}'
'''
# claude: logged in, except on box2 with FAKE_PEER_LOGGED_OUT.
FAKE_CLAUDE_PEER = """#!/bin/sh
if [ -n "$FAKE_ON_PEER" ] && [ -n "$FAKE_PEER_LOGGED_OUT" ]; then echo '{"loggedIn": false}'; exit 1; fi
echo '{"loggedIn": true}'
"""
# codex queue: logs where it ran and the message.
FAKE_CODEX = '''#!/usr/bin/env python3
import json, os, sys
with open(os.environ["FAKE_DIR"] + "/codex.log", "a") as log:
    log.write(json.dumps({"peer": bool(os.environ.get("FAKE_ON_PEER")), "argv": sys.argv[1:]}) + "\\n")
'''
ROUTES = '''[roles.review]
kind = "pi"
model = "openrouter/vendor/model-a"
'''
PEER_ROUTES = '''[roles.review]
kind = "claude"
model = "claude-other"
'''
LISTED = '''
[billing]
metered = "listed"

[[billing.listed]]
role = "review"
provider = "openrouter"
model = "vendor/model-a"
'''


def chain(*routes: str) -> str:
    """The review role's route chain, one "<kind> <model>" per entry, in order."""
    return "".join(f'[[roles.review.routes]]\nkind = "{kind}"\nmodel = "{model}"\n\n'
                   for kind, _, model in (route.partition(" ") for route in routes))


FALLBACK_ROUTES = chain("claude claude-a", "pi openai-codex/gpt-x")
DENIED = '''
[billing]
metered = "listed"
'''


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()


class ForwardTestCase(unittest.TestCase):
    """A coordinator here (Herdr pane w9:p1 in workspace example-repo) and the saved Herdr machine box2 (me@box)."""

    _class_tmp: tempfile.TemporaryDirectory[str]
    origin_repo: Path

    @classmethod
    def setUpClass(cls) -> None:
        super().setUpClass()
        cls._class_tmp = tempfile.TemporaryDirectory()
        base = Path(cls._class_tmp.name).resolve()
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        cls.origin_repo = base / "git-origin"
        subprocess.run(["git", "init", "-q", str(cls.origin_repo)], check=True, env=git_env)
        subprocess.run(["git", "-C", str(cls.origin_repo), "remote", "add", "origin",
                        "git@github.com:example-user/example-repo.git"], check=True, env=git_env)

    @classmethod
    def tearDownClass(cls) -> None:
        cls._class_tmp.cleanup()
        super().tearDownClass()

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.bin = self.base / "bin"
        self.bin.mkdir()
        for name, body in (("herdr", FAKE_HERDR), ("ssh", FORWARD_SSH), ("zsh", FORWARD_ZSH), ("claude", FAKE_CLAUDE_PEER),
                           ("pi", FAKE_PI), ("codex", FAKE_CODEX), ("other-lane", OTHER_INTERFACE),
                           ("old-lane", BEFORE_FORWARDING),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{TOOL}" "$@"\n')):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        self.calls = self.base / "calls.log"
        self.state = self.base / "state"
        self.lanes = self.state / "lane"
        self.peer = self.base / "peer-state/lane"
        self.peer_home = self.base / "peer-home"
        self.peer_home.mkdir()
        self.worktree = self.base / "remote worktree $HOME"
        self.worktree.mkdir()
        heavy = self.base / "heavy-status.py"
        heavy.write_text('import json\nprint(json.dumps({"max": 4, "slots": [], "cores": 16, "lane_budget": 10, '
                         '"load": [0.5, 0.5, 0.5]}))\n')
        path = os.pathsep.join([str(self.bin), *(d for d in os.environ["PATH"].split(os.pathsep)
                                                 if d and not (Path(d) / "git-ff-default").exists())])
        self.env = {**os.environ, "MUX_BACKEND": "herdr", "PATH": path, "HOME": str(self.base / "home"),
                    "XDG_STATE_HOME": str(self.state), "XDG_CONFIG_HOME": str(self.base / "config"),
                    "FAKE_LOG": str(self.calls), "FAKE_DIR": str(self.base), "FAKE_ROUTE_LOG": str(self.base / "r.log"),
                    "FAKE_PEER_STATE": str(self.peer.parent), "FAKE_PEER_HOME": str(self.peer_home),
                    "FAKE_SSH_ARGV": str(self.base / "ssh-argv.log"), "FAKE_PANE_LABEL": "coordinator",
                    "HERDR_SOCKET_PATH": str(self.base / "no.sock"), "HERDR_PANE_ID": "w9:p1",
                    **constants({"mux_lane.forwarding.MACHINE_LABEL": "mac", "mux_lane.api.HEAVY_BIN": str(heavy)})}
        for key in [key for key in self.env if key.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_",
                                                               "LANE_HEAVY_"))]:
            del self.env[key]
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CONFIG_DIR", "REX_BLOCK", "HERDR_ENV"):
            self.env.pop(key, None)

    def run_tool(self, *args: str, timeout: float = 60, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env=merged(self.env, env), capture_output=True,
                              text=True, timeout=timeout)

    def lines(self) -> list[str]:
        return self.calls.read_text().splitlines() if self.calls.exists() else []

    def peer_calls(self) -> list[str]:
        return [line for line in self.lines() if line.startswith("box2: ")]

    def ssh_argvs(self) -> list[list[str]]:
        path = self.base / "ssh-argv.log"
        return [line.rstrip("\x1f").split("\x1f") for line in path.read_text().splitlines()] if path.exists() else []

    def pointer(self, lane: str = "fix-x") -> dict:
        path = self.lanes / f"{lane}/.meta/forward.json"
        self.assertTrue(path.is_file(), f"no pointer here for {lane}")
        return json.loads(path.read_text())

    def peer_record(self, lane: str = "fix-x") -> dict:
        path = self.peer / f"{lane}/.meta/lane.json"
        self.assertTrue(path.is_file(), f"no start record of {lane} on box2")
        return json.loads(path.read_text())

    def name_result(self, lane: str, path: Path) -> Path:
        """Lane `lane`'s assignment record naming `path` as its result file, as a `send --new-result` or `--brief`
        before leaves it (#234 B9: no command names a path), on its machine (box2's for a forwarded lane, this one's
        for a lane started here): a new assignment, every caller's cursor dropped (there, and the ones kept here beside
        its pointer); the lane's next plain send keeps it. `path`."""
        local = (self.lanes / lane / ".meta" / "lane.json").exists()
        for meta in (self.peer / lane / ".meta", self.lanes / lane / ".meta"):
            for cursor in meta.glob("cursor-*"):
                cursor.unlink()
        assign(self.lanes if local else self.peer, lane, sent=time.time(), result_file=path,
               send_id=f"send-{lane}-{time.monotonic_ns()}")
        return path

    def start(self, lane: str = "fix-x", *extra: str, **env: str) -> subprocess.CompletedProcess[str]:
        started = self.run_tool("start", lane, "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                                *extra, **env)
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        return started


class ForwardedStartTests(ForwardTestCase):

    def test_start_forwards_the_coordinator_as_metadata_with_no_pane_variables_there(self) -> None:
        dump = self.base / "peer-env.txt"
        started = self.start(FAKE_PEER_ENV=str(dump))
        self.assertIn("forwarded to box2 (Herdr)", started.stdout)
        seen = dict(line.split("=", 1) for line in dump.read_text().splitlines() if "=" in line)
        for name in ("HERDR_PANE_ID", "REX_BLOCK", "LOOMATIC_LANE", "HERDR_ENV"):
            self.assertNotIn(name, seen)
        record = self.peer_record()
        # The coordinator is the caller's pane, named by the envelope, on the caller's machine (its label here).
        self.assertEqual((record["coordinator"], record["coordinator_machine"]), ("w9:p1", "mac"))
        self.assertEqual(record["cwd"], str(self.worktree))
        # It opened in box2's workspace labeled like the coordinator's (example-repo: w1), created without focus.
        self.assertEqual(record["workspace_id"], "w1")
        self.assertFalse((self.lanes / "fix-x/.meta/lane.json").exists())
        pointer = self.pointer()
        self.assertEqual((pointer["machine"], pointer["target"], pointer["pane_id"], pointer["generation"]),
                         ("box2", "me@box", record["pane_id"], record["generation"]))
        # The start is a row of the usage log of the machine it ran on (#234 B5: was this machine's .events).
        self.assertEqual([row["ev"] for row in usage_rows(self.peer, "fix-x")], ["start"])
        self.assertEqual(usage_rows(self.lanes, "fix-x"), [])

    def test_the_label_is_not_the_host_name_and_one_fixed_command_crosses_ssh(self) -> None:
        self.start(FAKE_SAVED_TARGET="me@box.example")
        argvs = self.ssh_argvs()
        self.assertEqual(len(argvs), 1, argvs)
        self.assertIn("me@box.example", argvs[0])
        self.assertNotIn("box2", argvs[0])  # the label names the host here only
        self.assertEqual(argvs[0][-1], "zsh -lc 'lane forwarded --interface 2'")
        status = self.run_tool("status")
        self.assertEqual(status.returncode, 0, status.stderr)
        self.assertIn("fix-x  w1:p2  on box2  claude", status.stdout)

    def test_spaces_and_shell_words_arrive_as_typed(self) -> None:
        self.start()
        text = "it's  `touch pwned` $(touch pwned2) & \"quoted\"; done"
        sent = self.run_tool("send", "fix-x", text, "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        prompts = [line for line in self.peer_calls() if "agent prompt" in line or "pane send" in line
                   or "agent send" in line]
        self.assertTrue(any(text in line for line in prompts), self.peer_calls())
        self.assertFalse(any(path.name.startswith("pwned") for path in self.base.rglob("pwned*")))
        self.assertEqual(self.peer_record()["cwd"], str(self.worktree))

    def test_local_files_travel_in_the_envelope_not_as_paths(self) -> None:
        self.start()
        local = self.base / "here only"
        local.mkdir()
        task = local / "task.md"
        task.write_text("# Objective\nDo it.\n\n# Acceptance\nDone.\n")
        prompt = local / "prompt.txt"
        prompt.write_text("from a local file\n")
        attachment = local / "notes.bin"
        attachment.write_bytes(b"\x00\x01binary\xff")
        briefed = self.run_tool("brief", "fix-x", "--task", str(task), "--read-only")
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        sent = self.run_tool("send", "fix-x", "--file", str(prompt), "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        put = self.run_tool("put", "fix-x", str(attachment))
        self.assertEqual(put.returncode, 0, put.stdout + put.stderr)
        self.assertEqual((self.peer / "fix-x/notes.bin").read_bytes(), b"\x00\x01binary\xff")
        record = self.peer_record()
        self.assertIn("Do it.", Path(record["brief"]).read_text())
        self.assertTrue(Path(record["brief"]).is_relative_to(self.peer))
        self.assertTrue(any("from a local file" in line for line in self.peer_calls()))
        for argv in self.ssh_argvs():
            self.assertFalse(any(str(local) in word for word in argv), argv)

    def test_a_missing_lane_there_and_an_unreachable_host_are_told_apart(self) -> None:
        missing = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine",
                                "box2", FAKE_NO_LANE="1")
        self.assertEqual(missing.returncode, 1)
        self.assertIn("no `lane` on box2's PATH", missing.stderr)
        down = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                             FAKE_SSH_DOWN="1")
        self.assertEqual(down.returncode, 1)
        self.assertIn("box2 (me@box) is not reachable over SSH", down.stderr)
        self.assertNotIn("PATH", down.stderr)
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        self.assertEqual(self.peer_calls(), [])

    def test_a_hung_target_is_a_bounded_failure(self) -> None:
        began = time.monotonic()
        try:
            hung = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                                 FAKE_HANG="1", LANE_FORWARD_TIMEOUT_S="1", timeout=30)
        except subprocess.TimeoutExpired:
            self.fail("a hung target held the start past 30 s")
        self.assertLess(time.monotonic() - began, 20)
        self.assertEqual(hung.returncode, 1)
        self.assertIn("did not finish within 1 s", hung.stderr)
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())

    def test_another_interface_there_refuses_before_anything_and_names_the_machine_to_sync(self) -> None:
        for theirs, machine in (("99", "this machine"), ("0", "box2")):
            refused = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine",
                                    "box2", FAKE_INTERFACE=theirs,
                                    **constants({"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}))
            self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
            self.assertIn(f"box2 speaks forwarding interface {theirs}, this machine 2: sync the mux component on "
                          f"{machine}", refused.stderr)
        self.assertEqual(self.peer_calls(), [])
        self.assertFalse(self.peer.exists() and any(self.peer.glob("fix-x*")))
        old = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                            **constants({"mux_lane.forwarding.REMOTE_TOOL": "old-lane"}))
        self.assertIn("the lane on box2 predates forwarding: sync the mux component there", old.stderr)

    def test_an_interface_1_machine_on_either_side_refuses_a_wait_naming_the_one_to_sync(self) -> None:
        # #234 B7 cutover: interface 1 judged a forwarded wait by the caller's send marker alone and returned no
        # cursor; a machine still on it fails closed on either side, naming the machine to sync, and nothing is armed
        # or delivered.
        self.start()
        result = self.base / "result.md"
        self.name_result("fix-x", result)
        sent = self.run_tool("send", "fix-x", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        result.write_text("findings\nRESULT: done\n")
        before = assignment(self.peer, "fix-x")  # the lane's record, there (#234 B5: was the send marker here)
        wait = ("wait", "fix-x", "--foreground", "--timeout-min", "0.2")
        there = self.run_tool(*wait, FAKE_INTERFACE="1", **constants({"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}))
        here = subprocess.run([str(self.bin / "other-lane"), *wait], env=merged(self.env, {"FAKE_INTERFACE": "1"}),
                              capture_output=True, text=True, timeout=60)
        for out, machine, numbers in ((there, "box2", "interface 1, this machine 2"),
                                      (here, "this machine", "interface 2, this machine 1")):
            shown = out.stdout + out.stderr
            self.assertEqual(out.returncode, 1, shown)
            self.assertIn(f"lane wait fix-x on box2: box2 speaks forwarding {numbers}: sync the mux component on "
                          f"{machine}", shown)
            self.assertNotIn("RESULT: done", out.stdout)
        self.assertEqual(assignment(self.peer, "fix-x"), before)
        self.assertIsNone(before["delivered"])
        self.assertEqual(list((self.lanes / "fix-x/.meta").glob("cursor-*")), [])  # no cursor kept here
        self.assertFalse((self.peer / "fix-x/.meta/remote-pid").exists())

    def test_a_refused_start_there_leaves_no_pointer_here(self) -> None:
        refused = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.base / "absent"), "--machine",
                                "box2")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("is not a directory on this machine", refused.stderr)
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        self.assertFalse(any("tab create" in line or "workspace create" in line for line in self.peer_calls()))

    def test_a_start_is_admitted_there_against_that_machines_lanes_never_its_callers_coordinator(self) -> None:
        # box2's lane-heavy budget, here's is never asked; a lane forwarded there counts as one of its lanes, and its
        # coordinator (this machine's pane w9:p1, a pane ID box2's server may know too) as nothing: the count is lanes.
        heavy = self.base / "peer-heavy.py"
        heavy.write_text("import json, os\nprint(json.dumps({'max': 4, 'slots': [], 'cores': 16, 'load': [0.5] * 3, "
                         "'lane_budget': int(os.environ['FAKE_PEER_BUDGET']) if os.environ.get('FAKE_ON_PEER') "
                         "else 0}))\n")
        there = {**constants({"mux_lane.api.HEAVY_BIN": str(heavy)}), "FAKE_PEER_ALSO": "w9:p1"}
        self.start("fix-a", FAKE_PEER_BUDGET="5", **there)
        self.assertEqual(self.peer_record("fix-a")["coordinator"], "w9:p1")
        refused = self.run_tool("start", "fix-b", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                                "--share-cwd", FAKE_PEER_BUDGET="1", **there)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("this machine is at its lane cap: 1 lane(s) reach the cap of 1", refused.stdout + refused.stderr)
        self.assertFalse((self.lanes / "fix-b/.meta/forward.json").exists())
        self.assertFalse((self.peer / "fix-b/.meta/lane.json").exists())
        admitted = self.run_tool("start", "fix-b", "--kind", "claude", "--cwd", str(self.worktree), "--machine",
                                 "box2", "--share-cwd", FAKE_PEER_BUDGET="2", **there)
        self.assertEqual(admitted.returncode, 0, admitted.stdout + admitted.stderr)
        self.assertIn("lanes on this machine: 1 (starts in flight included) of its cap 2", admitted.stdout)
        self.assertTrue((self.lanes / "fix-b/.meta/forward.json").exists())

    def test_a_forwarded_and_a_local_start_racing_for_one_slot_there_get_one(self) -> None:
        # #234: a start forwarded to box2 is counted and admitted there, against box2's own starts in flight. box2 has
        # one free slot (budget 1) and a load and CPU a load rule would refuse: of a forwarded start and one made on
        # box2 itself, each held 4 s after its admission (creating its workspace or tab), exactly one is admitted.
        heavy = self.base / "peer-heavy.py"
        heavy.write_text("import json\nprint(json.dumps({'max': 4, 'slots': [], 'cores': 16, 'load': [99.0, 40.0, "
                         "20.0], 'cpu_busy_pct': 99.0, 'cpu_sample_s': 1.0, 'cpu_max_pct': 90.0, "
                         "'load_rise_pct': 10.0, 'lane_budget': 1}))\n")
        loaded = {**constants({"mux_lane.api.HEAVY_BIN": str(heavy)}), "FAKE_CREATE_DELAY": "4"}
        on_box2 = {"XDG_STATE_HOME": str(self.peer.parent), "HOME": str(self.peer_home), "FAKE_ON_PEER": "1",
                   "HERDR_PANE_ID": ""}
        answers: dict[str, subprocess.CompletedProcess[str]] = {}
        runs = [threading.Thread(target=lambda: answers.__setitem__("forwarded", self.run_tool(
                    "start", "fix-f", "--kind", "claude", "--cwd", str(self.worktree), "--share-cwd", "--machine",
                    "box2", **loaded))),
                threading.Thread(target=lambda: answers.__setitem__("local", self.run_tool(
                    "start", "fix-l", "--kind", "claude", "--cwd", str(self.worktree), "--share-cwd", "--workspace",
                    "w1", **loaded, **on_box2)))]
        for run in runs:
            run.start()
        for run in runs:
            run.join()
        shown = {key: (answer.returncode, answer.stdout + answer.stderr) for key, answer in answers.items()}
        started = sorted(key for key, answer in answers.items() if answer.returncode == 0)
        self.assertEqual(len(started), 1, shown)
        loser = next(key for key in answers if key not in started)
        self.assertIn("this machine is at its lane cap: 1 lane(s) reach the cap of 1", shown[loser][1])
        recorded = [lane for lane in ("fix-f", "fix-l") if (self.peer / f"{lane}/.meta/lane.json").exists()]
        self.assertEqual(recorded, ["fix-f" if started == ["forwarded"] else "fix-l"], shown)
        self.assertEqual((self.lanes / "fix-f/.meta/forward.json").exists(), started == ["forwarded"], shown)
        self.assertEqual(sorted((self.peer / ".admission").glob("*.json")), [], "a start left its in-flight entry")


class ForwardedWriterTests(ForwardTestCase):
    """One writer per worktree there (#220, 12b): a start forwarded to box2 runs box2's own check (its lanes, its
    running mux-jobs of any owner, the claim on the resolved worktree), so it and a start made on box2 itself
    never both write one worktree."""

    def setUp(self) -> None:
        super().setUp()
        (self.bin / "wt").write_text(FAKE_WT)
        (self.bin / "wt").chmod(0o755)
        self.repo = git_repo(self.base / "repo", None)
        self.tree = self.base / "wt-feat-x"  # FAKE_WT's worktree of feat/x
        self.env["FAKE_WT_DIR"] = str(self.base)

    def writer(self, lane: str, *, here_on_box2: bool = False, **env: str) -> subprocess.CompletedProcess[str]:
        """A writer's start of feat/x: forwarded to box2, or (here_on_box2) made on box2 itself, with its state."""
        if here_on_box2:
            env = {"XDG_STATE_HOME": str(self.peer.parent), "HOME": str(self.peer_home), "FAKE_ON_PEER": "1", **env}
            return self.run_tool("start", lane, "--kind", "claude", "--cwd", str(self.repo), "--wt-branch", "feat/x",
                                 "--workspace", "w1", HERDR_PANE_ID="", **env)
        return self.run_tool("start", lane, "--kind", "claude", "--cwd", str(self.repo), "--wt-branch", "feat/x",
                             "--machine", "box2", **env)

    def test_a_running_job_there_keeps_its_worktree_from_a_forwarded_writer(self) -> None:
        from test_lane_close import detached_sleep, write_job
        (self.tree / "src").mkdir(parents=True)
        pid = detached_sleep()
        self.addCleanup(kill_group, pid)
        write_job(self.peer.parent, "build", "someone", "running", pid=pid, summary="pnpm test",
                  cwd=str(self.tree / "src"))
        refused = self.writer("fix-x")
        self.assertNotEqual(refused.returncode, 0, refused.stdout + refused.stderr)
        self.assertIn(f"mux-job build (herdr, running in {self.tree / 'src'}; stop: MUX_BACKEND=herdr mux-job stop "
                      f"build) already works in {self.tree}: one writer per worktree", refused.stdout + refused.stderr)
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        self.assertFalse((self.peer / "fix-x/.meta/lane.json").exists())
        self.assertFalse(any("tab create" in line or "workspace create" in line for line in self.peer_calls()))

    def test_a_local_and_a_forwarded_writer_racing_for_one_worktree_there_get_one_start(self) -> None:
        # Each start is held 4 s after its checks (creating its tab), so the two overlap: without the claim on the
        # resolved worktree both pass the check before either records its cwd.
        answers: dict[str, subprocess.CompletedProcess[str]] = {}
        runs = [threading.Thread(target=lambda: answers.__setitem__("forwarded", self.writer(
                    "fix-f", FAKE_CREATE_DELAY="4"))),
                threading.Thread(target=lambda: answers.__setitem__("local", self.writer(
                    "fix-l", here_on_box2=True, FAKE_CREATE_DELAY="4")))]
        for run in runs:
            run.start()
        for run in runs:
            run.join()
        outcomes = {key: answer.returncode == 0 for key, answer in answers.items()}
        shown = {key: answer.stdout + answer.stderr for key, answer in answers.items()}
        self.assertEqual(sorted(outcomes.values()), [False, True], shown)
        loser = next(key for key, started in outcomes.items() if not started)
        self.assertIn(f"already works in {self.tree}: one writer per worktree", shown[loser])
        # The winner's claim while it is held, or its record once released.
        self.assertRegex(shown[loser], r"(another lane start in flight|lane fix-[fl]) already works in ")
        recorded = [lane for lane in ("fix-f", "fix-l") if (self.peer / f"{lane}/.meta/lane.json").exists()]
        self.assertEqual(len(recorded), 1, recorded)
        self.assertEqual(json.loads((self.peer / f"{recorded[0]}/.meta/lane.json").read_text())["cwd"], str(self.tree))


class RemotePauseTests(ForwardTestCase):
    """`lane remote pause|resume|status` (pausing.py): while a machine's pause holds, a remote start from it is refused
    before any SSH, and one forwarded to it is refused there before anything is made; commands on lanes that exist
    and local starts are not refused; status shows it; only resume lifts it."""

    def pause(self, *reason: str, peer: bool = False, **env: str) -> subprocess.CompletedProcess[str]:
        if peer:  # box2's own state: the fake ssh runs box2's lane on FAKE_PEER_STATE
            env = merged({"XDG_STATE_HOME": str(self.peer.parent), **constants({"mux_lane.forwarding.MACHINE_LABEL": "box2"})}, env)
        paused = self.run_tool("remote", "pause", *reason, **env)
        self.assertEqual(paused.returncode, 0, paused.stdout + paused.stderr)
        self.assertTrue(((self.peer if peer else self.lanes) / ".remote-pause/pause.json").is_file(),
                        paused.stdout + paused.stderr)
        return paused

    def refused_start(self, lane: str = "fix-x") -> subprocess.CompletedProcess[str]:
        refused = self.run_tool("start", lane, "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertNotIn("Traceback", refused.stderr)
        self.assertFalse((self.lanes / f"{lane}/.meta/forward.json").exists())
        self.assertFalse((self.peer / f"{lane}/.meta/lane.json").exists())
        return refused

    def test_a_pause_here_refuses_a_start_there_before_any_ssh_until_resumed(self) -> None:
        self.pause("cutover", "to interface 2")
        marker = json.loads((self.lanes / ".remote-pause/pause.json").read_text())
        self.assertEqual({key: marker[key] for key in ("reason", "machine", "pane", "lane")},
                         {"reason": "cutover to interface 2", "machine": "mac", "pane": "w9:p1", "lane": None})
        self.assertTrue(marker["time"])
        refused = self.refused_start()
        self.assertIn("remote starts paused since", refused.stderr)
        self.assertIn("by pane w9:p1 on mac: cutover to interface 2", refused.stderr)
        self.assertIn("A pause has no expiry: it lasts until `lane remote resume`", refused.stderr)
        self.assertEqual(self.ssh_argvs(), [])  # nothing crossed SSH
        self.assertEqual(self.peer_calls(), [])
        # Still paused on a later try (no expiry), then lifted by resume alone.
        self.refused_start()
        resumed = self.run_tool("remote", "resume")
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertIn("resumed: remote starts paused", resumed.stdout)
        self.assertFalse((self.lanes / ".remote-pause/pause.json").exists())
        self.start()
        self.assertTrue((self.lanes / "fix-x/.meta/forward.json").exists())

    def test_a_pause_on_the_target_refuses_a_forwarded_start_there_before_anything_is_made(self) -> None:
        self.pause("syncing box2", peer=True)
        self.assertFalse((self.lanes / ".remote-pause").exists())  # box2's pause, not this machine's
        refused = self.refused_start()
        self.assertEqual(len(self.ssh_argvs()), 1)  # forwarded, then refused there
        self.assertIn("this machine has remote starts paused since", refused.stderr)
        self.assertIn("by pane w9:p1 on box2: syncing box2", refused.stderr)
        self.assertIn("a start forwarded from mac is refused before anything is made", refused.stderr)
        self.assertIn("no expiry", refused.stderr)
        # No login check, workspace, worktree or pane there: not one call on box2.
        self.assertEqual(self.peer_calls(), [])
        # A Pi start, whose login check logs where it ran: none there.
        pi = self.run_tool("start", "fix-p", "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd",
                           str(self.worktree), "--machine", "box2")
        self.assertEqual(pi.returncode, 1, pi.stdout + pi.stderr)
        self.assertIn("this machine has remote starts paused", pi.stderr)
        logged = (self.base / "pi.log").read_text() if (self.base / "pi.log").exists() else ""
        self.assertNotIn("box2: pi", logged)
        self.assertEqual(self.peer_calls(), [])
        resumed = self.run_tool("remote", "resume", XDG_STATE_HOME=str(self.peer.parent))
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.start()
        # Resumed, the same Pi start runs its login check there.
        pi = self.run_tool("start", "fix-p", "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd",
                           str(self.worktree), "--machine", "box2", "--share-cwd")
        self.assertEqual(pi.returncode, 0, pi.stdout + pi.stderr)
        self.assertIn("box2: pi", (self.base / "pi.log").read_text())

    def test_a_pause_never_refuses_a_lane_that_exists_or_a_local_start(self) -> None:
        self.start()
        self.pause("draining")
        self.pause("draining", peer=True)
        result = self.base / "result.md"
        result.write_text("done\nRESULT: done\n")
        for args in (("read", "fix-x"), ("result", "fix-x", "--file", str(result)), ("send", "fix-x", "go", "--no-wait"),
                     ("wait", "fix-x", "--foreground", "--timeout-min", "0.05"), ("status",)):
            done = self.run_tool(*args)
            self.assertNotIn("Traceback", done.stderr, args)
            self.assertNotIn("is refused", done.stdout + done.stderr, args)
            self.assertEqual(done.returncode, 0, (args, done.stdout + done.stderr))
        local = self.run_tool("start", "local-x", "--kind", "claude", "--cwd", str(self.worktree), "--share-cwd")
        self.assertEqual(local.returncode, 0, local.stdout + local.stderr)
        self.assertTrue((self.lanes / "local-x/.meta/lane.json").exists())
        closed = self.run_tool("close", "fix-x", "local-x", "--force")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        self.assertFalse((self.lanes / "local-x/.meta/lane.json").exists())
        self.assertTrue((self.lanes / ".remote-pause/pause.json").exists())  # still paused

    def test_status_shows_the_pause_while_it_holds(self) -> None:
        before = self.run_tool("status")
        self.assertNotIn("remote starts paused", before.stdout + before.stderr)
        self.pause("cutover")
        shown = self.run_tool("status")
        self.assertEqual(shown.returncode, 0, shown.stderr)
        notes = [line for line in shown.stdout.splitlines() if "remote starts paused" in line]
        self.assertEqual(len(notes), 1, shown.stdout)
        self.assertTrue(notes[0].startswith("note: remote starts paused since "), notes[0])
        self.assertIn("by pane w9:p1 on mac: cutover; no expiry: `lane remote resume` lifts it", notes[0])
        listed = self.run_tool("status", "--json")
        self.assertEqual(json.loads(listed.stdout), [])  # stdout stays the rows' JSON
        self.assertIn("note: remote starts paused", listed.stderr)
        own = self.run_tool("remote", "status", "--json")
        self.assertEqual(json.loads(own.stdout)["reason"], "cutover")
        self.assertEqual(self.run_tool("remote", "resume").returncode, 0)
        after = self.run_tool("status")
        self.assertNotIn("remote starts paused", after.stdout + after.stderr)
        self.assertIsNone(json.loads(self.run_tool("remote", "status", "--json").stdout))

    def test_a_worker_lane_cannot_pause_or_resume(self) -> None:
        for op in ("pause", "resume"):
            refused = self.run_tool("remote", op, LOOMATIC_LANE="worker-x")
            self.assertEqual(refused.returncode, 1, (op, refused.stdout + refused.stderr))
            self.assertIn("refused inside lane worker-x", refused.stderr, op)
        self.assertFalse((self.lanes / ".remote-pause").exists())

    def test_an_unreadable_marker_is_a_pause(self) -> None:
        (self.lanes / ".remote-pause").mkdir(parents=True)
        (self.lanes / ".remote-pause/pause.json").write_text("{not json")
        refused = self.refused_start()
        self.assertIn("an unreadable pause marker", refused.stderr)
        self.assertEqual(self.ssh_argvs(), [])

    def test_prune_never_removes_the_marker(self) -> None:
        self.pause("long cutover")
        marker = self.lanes / ".remote-pause/pause.json"
        os.utime(marker, (0, 0))
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}):
            sys.path.insert(0, str(LIB))
            try:
                from mux_lane import pruning
                pruning.prune(0)
            finally:
                sys.path.remove(str(LIB))
        self.assertTrue(marker.exists())
        self.refused_start()

    # Markers that are there but no marker `pause` writes: (name, how it is made, the problem the refusal names).
    def broken_markers(self) -> list[tuple[str, object, str]]:
        folder = self.lanes / ".remote-pause"
        marker = folder / "pause.json"

        def unsearchable() -> None:
            folder.mkdir(parents=True)
            marker.write_text('{"time": "now", "reason": "hidden"}')
            folder.chmod(0o000)

        def a_file() -> None:
            self.lanes.mkdir(parents=True, exist_ok=True)
            folder.write_text("not a directory")

        def a_loop() -> None:
            folder.mkdir(parents=True)
            marker.symlink_to(marker)

        def dangling() -> None:
            folder.mkdir(parents=True)
            marker.symlink_to(folder / "gone.json")

        def a_directory() -> None:
            (marker / "inside").mkdir(parents=True)

        def text(body: str):
            def make() -> None:
                folder.mkdir(parents=True)
                marker.write_text(body)
            return make

        return [("unsearchable directory", unsearchable, "Permission denied"),
                ("directory is a file", a_file, "Not a directory"),
                ("link loop", a_loop, "Too many levels of symbolic links"),
                ("dangling link", dangling, "a dangling link"),
                ("marker is a directory", a_directory, "Is a directory"),
                ("empty", text(""), "empty"), ("not json", text("{not json"), "not JSON"),
                ("empty object", text("{}"), "not a pause marker: no time"),
                ("a list", text("[]"), "not a pause marker: no time")]

    def clear_marker(self) -> None:
        folder = self.lanes / ".remote-pause"
        if folder.is_symlink() or folder.is_file():
            folder.unlink()
        elif folder.exists():
            folder.chmod(0o755)
            shutil.rmtree(folder)

    @contextlib.contextmanager
    def marker_made(self, make):
        """The marker `make` leaves, removed after the block whatever it asserted."""
        make()
        try:
            yield
        finally:
            self.clear_marker()

    def test_a_marker_there_that_cannot_be_read_is_a_pause_naming_the_problem(self) -> None:
        if os.geteuid() == 0:
            self.skipTest("root reads an unsearchable directory")
        self.addCleanup(self.clear_marker)
        path = self.lanes / ".remote-pause/pause.json"
        for name, make, problem in self.broken_markers():
            with self.subTest(name), self.marker_made(make):
                refused = self.refused_start()
                self.assertIn(f"an unreadable pause marker {path} ({problem})", refused.stderr)
                self.assertIn("make it readable, or remove it with `lane remote resume`", refused.stderr)
                self.assertEqual(self.ssh_argvs(), [])
                shown = self.run_tool("remote", "status")
                self.assertEqual(shown.returncode, 0, shown.stderr)
                self.assertIn(f"remote starts paused by an unknown caller: an unreadable pause marker {path} "
                              f"({problem})", shown.stdout)
                listed = json.loads(self.run_tool("remote", "status", "--json").stdout)
                self.assertEqual(listed["unreadable"], problem)
                status = self.run_tool("status")
                self.assertIn("note: remote starts paused by an unknown caller: an unreadable pause marker",
                              status.stdout)
        # Only a missing marker is no pause: no directory, or the directory without the marker.
        for make in (lambda: None, lambda: (self.lanes / ".remote-pause").mkdir(parents=True)):
            make()
            self.assertIsNone(json.loads(self.run_tool("remote", "status", "--json").stdout))
        self.start()

    def test_resume_on_an_unusable_state_directory_fails_and_never_says_not_paused(self) -> None:
        """The lane state directory itself a file: resume cannot tell whether a pause holds, so it fails (exit 1, no
        traceback) instead of answering "not paused"."""
        if self.lanes.exists():
            shutil.rmtree(self.lanes)
        self.lanes.parent.mkdir(parents=True, exist_ok=True)
        self.lanes.write_text("not a directory\n", encoding="utf-8")
        resumed = self.run_tool("remote", "resume")
        self.assertEqual(resumed.returncode, 1, resumed.stdout + resumed.stderr)
        self.assertNotIn("Traceback", resumed.stderr)
        self.assertNotIn("were not paused", resumed.stdout)
        self.assertIn(f"cannot read the lane state directory {self.lanes}", resumed.stderr)

    def test_resume_lifts_a_marker_it_can_remove_and_names_one_it_cannot(self) -> None:
        if os.geteuid() == 0:
            self.skipTest("root removes from a read-only directory")
        self.addCleanup(self.clear_marker)
        path = self.lanes / ".remote-pause/pause.json"
        cases = {name: (make, problem) for name, make, problem in self.broken_markers()}
        for name in ("empty object", "not json", "link loop", "dangling link"):
            with self.subTest(name), self.marker_made(cases[name][0]):
                resumed = self.run_tool("remote", "resume")
                self.assertEqual(resumed.returncode, 0, resumed.stdout + resumed.stderr)
                self.assertIn(f"resumed: remote starts paused by an unknown caller: an unreadable pause marker {path} "
                              f"({cases[name][1]})", resumed.stdout)
                self.assertFalse(os.path.lexists(path))
        # unlink() of a directory is EISDIR on Linux, EPERM on macOS (Darwin): the platform's own message.
        directory_unlink = os.strerror(errno.EPERM if sys.platform == "darwin" else errno.EISDIR)
        for name, problem in (("directory is a file", "Not a directory"), ("marker is a directory", directory_unlink)):
            with self.subTest(name), self.marker_made(cases[name][0]):
                failed = self.run_tool("remote", "resume")
                self.assertEqual(failed.returncode, 1, failed.stdout + failed.stderr)
                self.assertNotIn("Traceback", failed.stderr)
                self.assertIn(f"cannot remove the pause marker {path}: [Errno", failed.stderr)
                self.assertIn(f"{problem}", failed.stderr)
                self.assertIn("remove it by hand", failed.stderr)
                self.refused_start()  # still paused
        # A read-only marker directory: resume cannot remove the marker, says so, and the pause holds.
        self.pause("read-only")
        (self.lanes / ".remote-pause").chmod(0o555)
        failed = self.run_tool("remote", "resume")
        self.assertEqual(failed.returncode, 1, failed.stdout + failed.stderr)
        self.assertNotIn("Traceback", failed.stderr)
        self.assertIn(f"cannot remove the pause marker {path}: [Errno 13] Permission denied", failed.stderr)
        self.assertIn("by pane w9:p1 on mac: read-only", self.refused_start().stderr)

    def pausing(self):
        """pausing.py in this process, on this test's state (its environment while the test runs)."""
        patched = unittest.mock.patch.dict(os.environ, self.env, clear=True)
        patched.start()
        self.addCleanup(patched.stop)
        if str(LIB) not in sys.path:
            sys.path.insert(0, str(LIB))
            self.addCleanup(sys.path.remove, str(LIB))
        from mux_lane import api, pausing
        role = unittest.mock.patch.object(api, "start_role", return_value=None)  # a root
        role.start()
        self.addCleanup(role.stop)
        return pausing

    def racing(self, pausing, op: str, *words: str) -> tuple[subprocess.Popen[str], str]:
        """Run `op` here (remote_main) while `lane remote <words>` starts in another process right after `op` read
        the marker, and is given 2 s to finish before `op` goes on: what `op` prints, and the other process."""
        real, other = pausing.paused, []

        def paused_then_the_other() -> dict | None:
            found = real()
            if not other:
                other.append(subprocess.Popen([sys.executable, str(TOOL), "remote", *words], env=self.env, text=True,
                                              stdout=subprocess.PIPE, stderr=subprocess.PIPE))
                try:
                    other[0].wait(timeout=2)
                except subprocess.TimeoutExpired:
                    pass  # held off by op's lock
            return found

        shown = io.StringIO()
        with unittest.mock.patch.object(pausing, "paused", paused_then_the_other), contextlib.redirect_stdout(shown):
            self.assertEqual(pausing.remote_main([op]), 0)
        self.assertEqual(len(other), 1)
        self.addCleanup(lambda: other[0].poll() is None and other[0].kill())
        return other[0], shown.getvalue()

    def test_a_resume_never_removes_a_pause_made_while_it_runs(self) -> None:
        self.pause("older")
        other, resumed = self.racing(self.pausing(), "resume", "pause", "newer")
        out, err = other.communicate(timeout=30)
        self.assertEqual(other.returncode, 0, out + err)
        self.assertIn("by pane w9:p1 on mac: older (lifted)", resumed)
        # The pause that ran during the resume holds: it was made after the resume read, so it was never removed.
        self.assertIn("paused: ", out)
        marker = self.lanes / ".remote-pause/pause.json"
        self.assertTrue(marker.is_file(), f"the pause that said {out!r} was removed by the resume")
        self.assertEqual(json.loads(marker.read_text())["reason"], "newer")
        self.assertIn("on mac: newer", self.refused_start().stderr)

    def test_a_resume_during_a_pause_waits_for_it_and_lifts_the_pause_it_made(self) -> None:
        self.pause("older")
        other, paused = self.racing(self.pausing(), "pause", "resume")
        out, err = other.communicate(timeout=30)
        self.assertEqual(other.returncode, 0, out + err)
        self.assertIn("replaced: ", paused)
        # The resume ran once the pause was written: it lifted the pause it reports, and none holds.
        self.assertIn("resumed: remote starts paused since", out)
        self.assertIn("by pane w9:p1 on mac: no reason given (lifted)", out)
        self.assertFalse((self.lanes / ".remote-pause/pause.json").exists())
        self.start()

    def test_a_marker_removed_or_written_while_it_is_read_is_never_an_unreadable_one(self) -> None:
        pausing = self.pausing()
        self.pause("short")
        marker = self.lanes / ".remote-pause/pause.json"
        real_bytes, real_text = Path.read_bytes, Path.read_text

        def removed_first(read):
            def reading(path: Path, *args, **kwargs):
                if path == marker:
                    marker.unlink(missing_ok=True)  # a resume between the check and the read
                return read(path, *args, **kwargs)
            return reading

        with unittest.mock.patch.object(Path, "read_bytes", removed_first(real_bytes)), \
                unittest.mock.patch.object(Path, "read_text", removed_first(real_text)):
            self.assertIsNone(pausing.paused())
        written = {"reason": "just now", "time": "2026-12-16T21:00:00+01:00"}

        def written_after(read):
            def reading(path: Path, *args, **kwargs):
                if path == marker and not marker.exists():
                    marker.write_text(json.dumps(written))  # a pause right after a read found nothing
                    raise FileNotFoundError(2, "No such file or directory", str(path))
                return read(path, *args, **kwargs)
            return reading

        with unittest.mock.patch.object(Path, "read_bytes", written_after(real_bytes)), \
                unittest.mock.patch.object(Path, "read_text", written_after(real_text)):
            self.assertEqual(pausing.paused(), written)

    def role_table(self, here: str) -> None:
        for root, text in ((self.base / "config", here), (self.base / "peer-config", PEER_ROUTES)):
            (root / "mux").mkdir(parents=True, exist_ok=True)
            (root / "mux/routing.toml").write_text(text)

    def role_start(self, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.worktree), "--machine", "box2",
                             FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_PEER_LOGGED_OUT="1", **env)

    def test_a_role_start_refused_by_a_pause_never_takes_its_fallback(self) -> None:
        self.role_table(FALLBACK_ROUTES)
        for peer, ssh in ((False, 0), (True, 1)):
            with self.subTest(target_paused=peer):
                self.pause("cutover", peer=peer)
                refused = self.role_start()
                self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
                self.assertIn("this machine has remote starts paused" if peer else "remote starts paused since",
                              refused.stderr)
                self.assertNotIn("FALLBACK", refused.stdout + refused.stderr)
                self.assertEqual(len(self.ssh_argvs()), ssh)  # the primary's one call there at most, never another
                self.assertFalse((self.base / "pi.log").exists())  # the fallback (pi) is never checked
                self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
                self.assertFalse((self.peer / "fix-x/.meta/lane.json").exists())
                resumed = self.run_tool("remote", "resume", **({"XDG_STATE_HOME": str(self.peer.parent)} if peer
                                                                 else {}))
                self.assertEqual(resumed.returncode, 0, resumed.stderr)
        # Resumed on both, the same start takes its fallback after the login refused there.
        started = self.role_start()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("FALLBACK: role review", started.stdout)

    def test_a_pause_here_since_the_primarys_attempt_stops_the_fallback_before_ssh(self) -> None:
        self.role_table(FALLBACK_ROUTES)
        # box2's claude reports no login and, as it does, this machine is paused (a pause during the start).
        marker = self.lanes / ".remote-pause/pause.json"
        (self.bin / "claude").write_text(f"""#!/bin/sh
if [ -n "$FAKE_ON_PEER" ]; then
  mkdir -p '{marker.parent}'
  printf '%s' '{{"reason": "mid-start", "machine": "mac", "time": "2026-12-16T21:00:00+01:00"}}' > '{marker}'
  echo '{{"loggedIn": false}}'; exit 1
fi
echo '{{"loggedIn": true}}'
""")
        refused = self.role_start()
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("login check failed", refused.stderr)
        self.assertIn("on mac: mid-start", refused.stderr)
        self.assertIn("The fallback route was not forwarded", refused.stderr)
        self.assertEqual(len(self.ssh_argvs()), 1)  # the primary's attempt only
        self.assertFalse((self.base / "pi.log").exists())
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        self.assertFalse((self.peer / "fix-x/.meta/lane.json").exists())


class ForwardedPointerTests(ForwardTestCase):

    def test_a_reused_name_there_is_refused_and_close_drops_the_stale_pointer(self) -> None:
        self.start()
        record = self.peer_record()
        (self.peer / "fix-x/.meta").mkdir(parents=True, exist_ok=True)
        (self.peer / "fix-x/.meta/lane.json").write_text(json.dumps({**record, "pane_id": "w1:p7", "generation": "another"}))
        before = len(self.peer_calls())
        attachment = self.base / "attachment.txt"
        attachment.write_text("x\n")
        for args in (("read", "fix-x"), ("result", "fix-x"), ("put", "fix-x", str(attachment)),
                     ("send", "fix-x", "go", "--no-wait")):
            refused = self.run_tool(*args)
            self.assertNotEqual(refused.returncode, 0, args)
            self.assertIn("not the lane your pointer binds", refused.stdout + refused.stderr, args)
        self.assertEqual(len(self.peer_calls()), before)  # nothing was done there
        closed = self.run_tool("close", "fix-x")
        self.assertEqual(closed.returncode, 1)
        self.assertIn("its pointer here was stale", closed.stdout)
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        self.assertEqual(self.peer_record()["pane_id"], "w1:p7")  # the other lane is left alone

    def test_a_name_with_a_pointer_cannot_start_here_and_the_reverse(self) -> None:
        self.start()
        again = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree))
        self.assertNotEqual(again.returncode, 0)
        self.assertIn("a lane named fix-x is already recorded (pane w1:p2 on box2", again.stderr)
        local = self.run_tool("start", "here-x", "--kind", "claude", "--cwd", str(self.worktree))
        self.assertEqual(local.returncode, 0, local.stdout + local.stderr)
        before = len(self.ssh_argvs())
        forwarded = self.run_tool("start", "here-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine",
                                  "box2")
        self.assertNotEqual(forwarded.returncode, 0)
        self.assertIn("a lane named here-x is already recorded", forwarded.stderr)
        self.assertEqual(len(self.ssh_argvs()), before)  # refused here, before anything crosses SSH
        self.assertFalse((self.lanes / "here-x/.meta/forward.json").exists())
        self.assertFalse((self.peer / "here-x/.meta/lane.json").exists())


    def test_a_flat_record_of_the_previous_layout_refuses_a_forwarded_start_here_and_there(self) -> None:
        """#234 (13d): a flat <lane>.lane or <lane>.forward of the layout before one directory per lane is never read,
        and its name is refused as a local start refuses it: here before anything crosses SSH, and there (on the
        target) before anything is made, with no pointer written here."""
        self.lanes.mkdir(parents=True)
        (self.lanes / "old-x.lane").write_text(json.dumps({"pane_id": "w9:p5", "cwd": str(self.worktree)}))
        (self.lanes / "far-x.forward").write_text(json.dumps({"machine": "box2", "pane_id": "w1:p6"}))
        for name, flat in (("old-x", "old-x.lane"), ("far-x", "far-x.forward")):
            with self.subTest(here=name):
                refused = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.worktree), "--machine",
                                        "box2")
                self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
                self.assertIn(f"{name}: {flat} in {self.lanes}: a lane record of the previous layout", refused.stderr)
                self.assertEqual(self.ssh_argvs(), [])  # refused here, before anything crosses SSH
                self.assertFalse((self.lanes / name).exists())
                self.assertFalse((self.peer / name).exists())
        self.peer.mkdir(parents=True, exist_ok=True)
        (self.peer / "there-x.lane").write_text(json.dumps({"pane_id": "w1:p5", "cwd": str(self.worktree)}))
        before = len(self.peer_calls())
        there = self.run_tool("start", "there-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(there.returncode, 1, there.stdout + there.stderr)
        self.assertIn("there-x: there-x.lane in ", there.stdout + there.stderr)
        self.assertFalse(any("tab create" in line or "workspace create" in line for line in self.peer_calls()[before:]))
        self.assertFalse((self.peer / "there-x").exists())
        self.assertFalse((self.lanes / "there-x/.meta/forward.json").exists())

    def test_a_record_mirrored_before_forwarding_is_refused_by_every_lane_command(self) -> None:
        # A pre-#220 mirrored lane's start record here (it names its machine): its pane ID is box2's, which this
        # machine's own server may know too (w9:p1 here). No command may drive the local pane in its stead.
        record = self.lanes / "old-x/.meta/lane.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"pane_id": "w9:p1", "tab_id": "w9:t1", "workspace_id": "w9", "kind": "claude",
                                      "cwd": str(self.worktree), "machine": "box2", "coordinator": "w9:p1",
                                      "started": time.time(), "generation": "old-gen",
                                      "result_file": str(self.base / "old-result.md")}))
        task = self.base / "task.md"
        task.write_text("# Objective\nDo it.\n\n# Acceptance\nDone.\n")
        attachment = self.base / "attachment.txt"
        attachment.write_text("x\n")
        for args in (("read", "old-x"), ("result", "old-x"), ("put", "old-x", str(attachment)),
                     ("brief", "old-x", "--task", str(task), "--read-only"), ("send", "old-x", "go", "--no-wait"),
                     ("send", "old-x", "go", "--foreground", "--timeout-min", "0.1"),
                     ("wait", "old-x", "--foreground", "--timeout-min", "0.1")):
            before = len(self.lines())
            refused = self.run_tool(*args)
            self.assertEqual(refused.returncode, 1, (args, refused.stdout + refused.stderr))
            self.assertIn("old-x: started on box2 before remote lanes were forwarded (#220)", refused.stderr, args)
            self.assertNotIn("Traceback", refused.stderr, args)
            self.assertFalse([line for line in self.lines()[before:] if "w9:p1" in line or "old-x" in line], args)
        self.assertNotIn("brief", json.loads(record.read_text()))


class ForwardedSendFailureTests(ForwardTestCase):
    """send and wait on a forwarded lane that cannot be reached, or whose name is refused: a clear message and a
    bounded exit, never a traceback (as every other command)."""

    def test_an_unreachable_or_lane_less_machine_fails_send_and_wait_cleanly(self) -> None:
        self.start()
        cases = (({"FAKE_SSH_DOWN": "1"}, "box2 (me@box) is not reachable over SSH"),
                 ({"FAKE_NO_LANE": "1"}, "no `lane` on box2's PATH"))
        for env, said in cases:
            for args in (("send", "fix-x", "go", "--no-wait"), ("send", "fix-x", "go", "--foreground"),
                         ("send", "fix-x", "go", "--thread", "thread-1")):
                out = self.run_tool(*args, "--timeout-min", "0.2", **env) if "--no-wait" not in args \
                    else self.run_tool(*args, **env)
                self.assertEqual(out.returncode, 1, (args, env, out.stdout + out.stderr))
                self.assertNotIn("Traceback", out.stderr, (args, env))
                self.assertIn(f"lane send fix-x: {said}", out.stderr, (args, env))
            out = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.2", **env)
            self.assertEqual(out.returncode, 1, (env, out.stdout + out.stderr))
            self.assertNotIn("Traceback", out.stderr, env)
            self.assertIn(f"lane wait fix-x on box2: {said}", out.stdout + out.stderr, env)
        self.assertFalse((self.base / "codex.log").exists())  # nothing was armed

    def test_a_name_both_here_and_forwarded_fails_send_wait_and_watch_cleanly(self) -> None:
        self.start()
        started = len(self.lines())
        (self.lanes / "fix-x/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "fix-x/.meta/lane.json").write_text(json.dumps({"pane_id": "w9:p3", "kind": "claude",
                                                          "cwd": str(self.worktree)}))
        for args in (("send", "fix-x", "go", "--no-wait"), ("wait", "fix-x", "--foreground", "--timeout-min", "0.1"),
                     ("watch", "fix-x", "--foreground", "--timeout-min", "0.1")):
            out = self.run_tool(*args)
            self.assertEqual(out.returncode, 1, (args, out.stdout + out.stderr))
            self.assertNotIn("Traceback", out.stderr, args)
            self.assertIn("fix-x: both a lane here and a pointer to box2", out.stderr, args)
            self.assertFalse(any("ssh " in line for line in self.lines()[started:]), args)  # never forwarded

    def test_a_herdr_peer_that_tells_its_pane_keeps_the_record_there_and_a_second_brief_exits_2_here(self) -> None:
        # #234 B3 review: with the pane's identity there (FAKE_SHELL_PID), the start record there keeps it, the lane's
        # assignment record is kept there, and a second `send --brief` is refused there: exit 2 here, nothing sent.
        identity = {"FAKE_SHELL_PID": str(os.getpid())}
        self.start(**identity)
        record = self.peer_record()
        self.assertTrue(record.get("server") and record.get("instance"), record)
        task = self.base / "task.md"
        task.write_text("# Objective\nDo it.\n\n# Acceptance\nDone.\n")
        briefed = self.run_tool("brief", "fix-x", "--task", str(task), "--read-only", **identity)
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        result = self.peer_record()["brief_result"]
        sent = self.run_tool("send", "fix-x", "--brief", "--no-wait", **identity)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        assignment = json.loads((self.peer / "fix-x/.meta/assignment.json").read_text())
        self.assertEqual((assignment["target"], assignment["result_path"]), ("fix-x", result))
        prompts = len([line for line in self.peer_calls() if "agent prompt fix-x" in line])
        for mode in (("--no-wait",), ("--foreground", "--timeout-min", "0.2"), ("--thread", "thread-1")):
            again = self.run_tool("send", "fix-x", "--brief", *mode, **identity)
            self.assertEqual(again.returncode, 2, (mode, again.stdout + again.stderr))
            self.assertEqual(again.stderr.count("--brief: the brief was sent already"), 1, (mode, again.stderr))
            self.assertEqual(len([line for line in self.peer_calls() if "agent prompt fix-x" in line]), prompts, mode)
        self.assertEqual(json.loads((self.peer / "fix-x/.meta/assignment.json").read_text()), assignment)
        self.assertFalse((self.base / "codex.log").exists())  # nothing was armed

    def test_a_stale_pointer_refuses_a_foreground_send_with_exit_1(self) -> None:
        self.start()
        record = self.peer_record()
        (self.peer / "fix-x/.meta").mkdir(parents=True, exist_ok=True)
        (self.peer / "fix-x/.meta/lane.json").write_text(json.dumps({**record, "pane_id": "w1:p7", "generation": "another"}))
        refused = self.run_tool("send", "fix-x", "go", "--foreground", "--timeout-min", "0.1")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("not the lane your pointer binds", refused.stdout + refused.stderr)

    def test_a_send_refused_there_for_its_assignment_record_exits_1_also_with_foreground(self) -> None:
        # #234 B5 review: Herdr there cannot tell the pane's instance (no shell PID), so the send there is refused
        # before anything is typed; here it exits 1 as a local refusal does, --foreground included (a failed
        # submission keeps exit 0 with --foreground), and arms no wait.
        unkeyed = {"FAKE_SHELL_PID": ""}
        self.start(**unkeyed)
        for mode in (("--no-wait",), ("--foreground", "--timeout-min", "0.1")):
            refused = self.run_tool("send", "fix-x", "go", *mode, **unkeyed)
            self.assertEqual(refused.returncode, 1, (mode, refused.stdout + refused.stderr))
            told = refused.stdout + refused.stderr
            self.assertEqual(told.count("lane fix-x: refused: its assignment record cannot be kept"), 1, (mode, told))
            self.assertEqual([line for line in self.peer_calls() if "agent prompt fix-x" in line], [], mode)
        self.assertFalse((self.peer / "fix-x/.meta/assignment.json").exists())


class ForwardedWaitTests(ForwardTestCase):

    def forwarded_children(self) -> list[str]:
        """The `lane forwarded` processes of this test (here or "there"): their environment names its state."""
        found = subprocess.run(["ps", "-ww", "-eo", "pid=,args="], capture_output=True, text=True).stdout.splitlines()
        return [line for line in found if "forwarded --interface" in line and str(TOOL) in line
                and self.env_of(line.split()[0])]

    def env_of(self, pid: str) -> bool:
        """Whether process `pid` runs with this test's state (its environment, as ps shows it).

        BSD-style `eww` only: procps reads it as on BSD, but macOS ps refuses it mixed with `-ww` (illegal argument),
        which once made every process look foreign there. A ps that fails is an error, not a foreign process; a
        process gone meanwhile (exit 1, no output, no message, on both) is not this test's."""
        shown = subprocess.run(["ps", "eww", "-o", "args=", "-p", pid], capture_output=True, text=True)
        if shown.returncode and (shown.stdout.strip() or shown.stderr.strip() or shown.returncode != 1):
            raise AssertionError(f"ps cannot show the environment of {pid}: {shown.stderr.strip()}")
        return str(self.base) in shown.stdout

    def wait_for_result(self, result: Path, *args: str, delay: float = 1.0, **env: str) -> subprocess.CompletedProcess:
        def write() -> None:
            # After the send's record is there, a send's own snapshot (a send time other than the one before it: the
            # file as the send found it is no result of it, #234 B9 at_send; #234 B5: was the send marker here), then
            # `delay`.
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline and assignment(self.peer, "fix-x").get("sent") in (None, before):
                time.sleep(0.05)
            time.sleep(delay)
            result.write_text("findings\nRESULT: done\n")
        if assignment(self.peer, "fix-x").get("result_path") != str(result):
            self.name_result("fix-x", result)
        before = assignment(self.peer, "fix-x").get("sent") if args[0] == "send" else None
        writer = threading.Thread(target=write)
        writer.start()
        try:
            return self.run_tool(*args, **env)
        finally:
            writer.join()

    def test_a_forwarded_wait_never_advances_the_targets_cursor_and_the_callers_only_once_delivered(self) -> None:
        self.start()
        result = self.base / "result.md"
        out = self.wait_for_result(result, "send", "fix-x", "go", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertIn(f"{result} ends with 'RESULT: done'", out.stdout)
        # No wait is left armed there (its .meta/pid, a caller's wait-*.pid), and no flat file of the retired ledger
        # (.sent, .seen, .events, .announced) is written on either machine.
        meta = self.peer / "fix-x/.meta"
        self.assertFalse((meta / "pid").exists())
        self.assertEqual(sorted(meta.glob("wait-*.pid")), [])
        for root in (self.peer, self.lanes):
            for suffix in (".sent", ".seen", ".events", ".announced"):
                self.assertFalse((root / f"fix-x{suffix}").exists(), (root, suffix))
        # #234 B5 (was the send marker and .events here): the record there holds the delivered result, the caller's
        # cursor here the result it was given; the usage log there has the lane's start, send and delivery.
        sha = hashlib.sha256(result.read_bytes()).hexdigest()
        self.assertEqual(assignment(self.peer, "fix-x")["delivered"], sha)
        self.assertEqual(json.loads((self.lanes / "fix-x" / ".meta" / "cursor-w9:p1").read_text())["result"], sha)
        self.assertFalse((self.peer / "fix-x" / ".meta" / "cursor-w9:p1").exists())  # never the target's cursor
        rows = usage_rows(self.peer, "fix-x")
        self.assertEqual([row["ev"] for row in rows if row["ev"] != "arm"], ["start", "send", "deliver"])
        self.assertEqual(rows[-1]["caller"], "w9:p1")
        # Delivered here: the next wait of this caller gives it no more (#234 B5: no refusal to arm).
        again = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.05")
        self.assertNotIn("RESULT: done", again.stdout, again.stdout + again.stderr)

    def test_a_forwarded_send_drops_every_callers_cursor_kept_here(self) -> None:
        # #234 B5 review: a send there makes every caller's cursor kept here stale (a cursor is current only for the
        # record's last send), not only the sender's: laneguard here (delivered_here) never counts an earlier send's
        # result as delivered for this one. The pointer beside them stays.
        self.start()
        meta = self.lanes / "fix-x/.meta"
        for who in ("w9:p1", "default", "block:zz"):
            (meta / f"cursor-{who}").write_text(json.dumps({"send_id": "s-old", "result": "a" * 64, "sent": 1.0}))
        sent = self.run_tool("send", "fix-x", "next", "--no-wait", "--as", "other-caller")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertEqual(sorted(path.name for path in meta.glob("cursor-*")), [])
        self.assertTrue((meta / "forward.json").is_file())

    def test_a_forwarded_addendum_keeps_the_result_this_caller_was_given(self) -> None:
        """#234 B9: an addendum there (the same assignment) keeps, of each caller's cursor kept here, the result it was
        given (`answered`, no send time: no delivery of the addendum), so its next wait there does not take that
        result for the addendum's: with no file time compared, only the cursor tells it apart."""
        self.start()
        result = self.name_result("fix-x", self.base / "result.md")
        sent = self.run_tool("send", "fix-x", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        result.write_text("findings\nRESULT: done\n")
        told = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.3")
        self.assertIn("ends with 'RESULT: done'", told.stdout, told.stdout + told.stderr)
        again = self.run_tool("send", "fix-x", "also this", "--no-wait")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        kept = self.lanes / "fix-x" / ".meta" / "cursor-w9:p1"
        self.assertTrue(kept.is_file(), "the addendum dropped the result this caller was given")
        cursor = json.loads(kept.read_text())
        answered = hashlib.sha256(result.read_bytes()).hexdigest()
        self.assertEqual(cursor.get("answered"), answered, cursor)
        self.assertNotIn("sent", cursor)
        waited = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.05", FAKE_STATE="working")
        self.assertNotIn("RESULT: done", waited.stdout, waited.stdout + waited.stderr)
        self.assertIn("timed out", waited.stdout)
        # A checkpoint of the addendum delivered meanwhile (keep_cursors: the addendum's send time) keeps that result
        # `answered`: the next wait still does not end on it; the lane's rewrite is the addendum's answer.
        time.sleep(1.1)  # a checkpoint counts once recorded after the send
        with (self.peer / "fix-x" / ".meta" / "checkpoints").open("a") as log:
            log.write(json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "pane": "p", "kind": "summary",
                                  "text": "halfway there"}) + "\n")
        checked = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.1", FAKE_STATE="working")
        self.assertEqual(checked.returncode, 4, checked.stdout + checked.stderr)
        self.assertIn("halfway there", checked.stdout)
        cursor = json.loads(kept.read_text())
        self.assertEqual((cursor.get("kind"), cursor.get("answered")), ("checkpoint", answered), cursor)
        waited = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.05", FAKE_STATE="working")
        self.assertNotIn("RESULT: done", waited.stdout, waited.stdout + waited.stderr)
        result.write_text("findings, amended\nRESULT: done\n")
        answer = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.3")
        self.assertIn("ends with 'RESULT: done'", answer.stdout, answer.stdout + answer.stderr)

    def test_a_forwarded_addendum_keeps_the_cursor_when_the_start_there_recorded_no_pane_identity(self) -> None:
        """#234 B9 review (should-fix 3): a start record there with no pane server or instance (an older start, or one
        whose provider could not tell) is read with no provider call as no record; the addendum's own send there names
        its assignment in the trailer, so the result this caller was given is kept here (`answered`), never wiped."""
        self.start()
        result = self.name_result("fix-x", self.base / "result.md")
        self.assertEqual(self.run_tool("send", "fix-x", "go", "--no-wait").returncode, 0)
        result.write_text("findings\nRESULT: done\n")
        told = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.3")
        self.assertIn("ends with 'RESULT: done'", told.stdout, told.stdout + told.stderr)
        start = self.peer / "fix-x" / ".meta" / "lane.json"
        record = json.loads(start.read_text())
        start.write_text(json.dumps({key: value for key, value in record.items() if key not in ("server", "instance")}))
        again = self.run_tool("send", "fix-x", "also this", "--no-wait")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        kept = self.lanes / "fix-x" / ".meta" / "cursor-w9:p1"
        self.assertTrue(kept.is_file(), "the addendum wiped the result this caller was given")
        self.assertEqual(json.loads(kept.read_text()).get("answered"), hashlib.sha256(result.read_bytes()).hexdigest())

    def test_an_outcome_that_was_not_delivered_leaves_the_cursor_here(self) -> None:
        self.start()
        result = self.base / "result.md"
        self.name_result("fix-x", result)
        sent = self.run_tool("send", "fix-x", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        before = assignment(self.peer, "fix-x")  # the record there (#234 B5: was the send marker here)
        result.write_text("findings\nRESULT: done\n")
        wait = subprocess.Popen([sys.executable, str(TOOL), "wait", "fix-x", "--foreground", "--timeout-min", "0.3"],
                                env=self.env, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, text=True)
        assert wait.stdout is not None
        wait.stdout.close()  # nobody reads the outcome: it cannot be delivered
        wait.wait(timeout=60)
        after = assignment(self.peer, "fix-x")
        self.assertEqual(after["send_id"], before["send_id"])
        self.assertFalse((self.lanes / "fix-x" / ".meta" / "cursor-w9:p1").exists())  # never given to this caller
        again = self.run_tool("wait", "fix-x", "--foreground", "--timeout-min", "0.3")
        self.assertIn("RESULT: done", again.stdout, again.stdout + again.stderr)  # so its next wait gives it

    def test_a_watch_over_machines_rearms_every_name_without_an_outcome(self) -> None:
        """The coordinator's misses (#234 B4): a watch over a lane forwarded there and lanes here ended when the forwarded
        one settled with its result, saying "nothing left to watch" while the lanes here (stopped by that first
        outcome, never told) still worked, or naming only the forwarded lanes in its re-arm. The one re-arm line names
        every name without an outcome that ends its work."""
        self.start()
        for name in ("here-x", "here-y"):
            local = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.worktree), "--share-cwd")
            self.assertEqual(local.returncode, 0, local.stdout + local.stderr)
        result = self.base / "result.md"
        self.name_result("fix-x", result)
        sent = self.run_tool("send", "fix-x", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        out = self.wait_for_result(result, "watch", "fix-x", "here-x", "here-y", "--foreground", "--timeout-min",
                                   "0.5", FAKE_STATE="idle", delay=2.0)
        self.assertEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertIn("ends with 'RESULT: done' (lane idle)", out.stdout)
        self.assertNotIn("nothing left to watch", out.stdout)
        self.assertEqual([line for line in out.stdout.splitlines() if line.startswith("Re-arm:")],
                         ["Re-arm: lane watch here-x here-y --timeout-min 0.5"])

    def test_a_watch_over_two_machines_ends_the_other_on_the_first_outcome(self) -> None:
        self.start()
        local = self.run_tool("start", "here-x", "--kind", "claude", "--cwd", str(self.worktree))
        self.assertEqual(local.returncode, 0, local.stdout + local.stderr)
        result = self.base / "result.md"
        self.name_result("fix-x", result)
        sent = self.run_tool("send", "fix-x", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        out = self.wait_for_result(result, "watch", "fix-x", "here-x", "--foreground", "--timeout-min", "0.5",
                                   FAKE_STATE="working", delay=2.0)
        self.assertEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertIn("fix-x", out.stdout)
        self.assertIn("RESULT: done", out.stdout)
        # here-x (stopped by the first outcome, still working) has no event of its own, and the one re-arm line names
        # it beside fix-x (told while working): every name without an outcome that ends its work (#234 B4).
        events, rearm = out.stdout.rstrip("\n").rsplit("\n", 1)
        self.assertNotIn("here-x", events)
        self.assertEqual(rearm, "Re-arm: lane watch fix-x here-x --timeout-min 0.5")
        deadline = time.monotonic() + 15  # the other group (here-x, in a local child) ended with the watch
        while self.forwarded_children() and time.monotonic() < deadline:
            time.sleep(0.2)
        self.assertEqual(self.forwarded_children(), [])
        # The records (#234 B5: were the send markers here): fix-x's there delivered, here-x's never sent to.
        self.assertEqual(assignment(self.peer, "fix-x")["delivered"], hashlib.sha256(result.read_bytes()).hexdigest())
        self.assertIsNone(assignment(self.lanes, "here-x").get("delivered"))

    def test_a_local_lanes_result_delivered_by_a_watch_over_two_machines_is_seen_here(self) -> None:
        # The local group runs in a `lane forwarded` child here (its wait markers in a scratch directory): laneguard
        # here reads the lane's assignment record in this machine's state, so the delivered result must be kept there
        # (#234 B5: was <lane>.seen).
        self.start()
        local = self.run_tool("start", "here-x", "--kind", "claude", "--cwd", str(self.worktree))
        self.assertEqual(local.returncode, 0, local.stdout + local.stderr)
        result = self.base / "here-result.md"
        self.name_result("here-x", result)
        sent = self.run_tool("send", "here-x", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        time.sleep(1.1)  # the result is one written after the send
        result.write_text("findings\nRESULT: done\n")
        out = self.run_tool("watch", "fix-x", "here-x", "--foreground", "--timeout-min", "0.5", FAKE_STATE="working")
        self.assertEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertIn("here-x", out.stdout)
        self.assertIn("RESULT: done", out.stdout)
        self.assertEqual(assignment(self.lanes, "here-x")["delivered"], hashlib.sha256(result.read_bytes()).hexdigest(),
                         "the delivered local result is not kept in its record here")
        self.assertFalse((self.lanes / "fix-x" / ".meta" / "assignment.json").exists())  # a forwarded lane's is there

    def test_a_codex_thread_is_woken_here_never_there(self) -> None:
        self.start()
        result = self.base / "result.md"
        self.name_result("fix-x", result)
        armed = self.run_tool("send", "fix-x", "go", "--thread", "thread-1", "--timeout-min", "0.5")
        self.assertEqual(armed.returncode, 0, armed.stdout + armed.stderr)
        self.assertIn("wakes Codex thread thread-1", armed.stdout)
        time.sleep(1.0)
        result.write_text("findings\nRESULT: done\n")
        log = self.base / "codex.log"
        deadline = time.monotonic() + 40
        while not log.exists() and time.monotonic() < deadline:
            time.sleep(0.2)
        rows = [json.loads(line) for line in log.read_text().splitlines()]
        self.assertEqual(len(rows), 1, rows)
        self.assertFalse(rows[0]["peer"])
        self.assertEqual(rows[0]["argv"][:3], ["queue", "--thread", "thread-1"])
        self.assertIn("RESULT: done", rows[0]["argv"][-1])
        self.assertFalse(any("--thread" in line for line in self.peer_calls()))
        deadline = time.monotonic() + 30  # the detached wait here ends once its wake is queued
        while (self.lanes / "fix-x/.meta/pid").exists() and time.monotonic() < deadline:
            time.sleep(0.2)
        self.assertFalse((self.lanes / "fix-x/.meta/pid").exists())

    def test_a_held_wait_there_ends_with_its_caller(self) -> None:
        self.start()
        self.name_result("fix-x", self.base / "never.md")
        wait = subprocess.Popen([sys.executable, str(TOOL), "wait", "fix-x", "--foreground", "--timeout-min", "1"],
                                env={**self.env, "FAKE_STATE": "working"}, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, text=True, start_new_session=True)
        self.addCleanup(hygiene.end_group, wait)

        remote_waits = self.forwarded_children
        deadline = time.monotonic() + 15
        while not remote_waits() and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(remote_waits())
        # There the wait is armed where box2's laneguard and status look: <lane>.remote-pid names its process.
        marker = self.peer / "fix-x/.meta/remote-pid"
        deadline = time.monotonic() + 10
        while not marker.exists() and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(marker.is_file(), "no .remote-pid there names the held wait")
        held = json.loads(marker.read_text())
        self.assertEqual(held["lane"], "fix-x")
        self.assertIn(str(held["pid"]), [line.split()[0] for line in remote_waits()])
        os.killpg(wait.pid, signal.SIGTERM)
        wait.wait(timeout=20)
        deadline = time.monotonic() + 15
        while remote_waits() and time.monotonic() < deadline:
            time.sleep(0.2)
        self.assertEqual(remote_waits(), [])
        self.assertFalse(marker.exists())  # removed when that wait ended, with its scratch
        self.assertEqual(list((self.peer / ".forwarded").iterdir()), [])


    def test_a_held_wait_there_counts_as_armed_in_status_there_and_here(self) -> None:
        self.start()
        self.name_result("fix-x", self.base / "never.md")
        wait = subprocess.Popen([sys.executable, str(TOOL), "wait", "fix-x", "--foreground", "--timeout-min", "1"],
                                env={**self.env, "FAKE_STATE": "working"}, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, text=True, start_new_session=True)
        self.addCleanup(hygiene.end_group, wait)
        marker = self.peer / "fix-x/.meta/remote-pid"
        deadline = time.monotonic() + 15
        while not marker.exists() and time.monotonic() < deadline:
            time.sleep(0.1)
        self.assertTrue(marker.is_file(), "no .remote-pid there names the held wait")
        # On box2 itself (its own status: no pane variable, its state) and here (the fan-out to box2).
        there = self.run_tool("status", "--json", "--all", XDG_STATE_HOME=str(self.peer.parent), FAKE_ON_PEER="1",
                              FAKE_STATE="working", HERDR_PANE_ID="")
        here = self.run_tool("status", "--json", FAKE_STATE="working")
        for label, out in (("there", there), ("here", here)):
            self.assertEqual(out.returncode, 0, (label, out.stdout + out.stderr))
            row = {row["lane"]: row for row in json.loads(out.stdout)}["fix-x"]
            self.assertTrue(row["wait_armed"], (label, row))
            self.assertNotIn("NO WAIT ARMED", row["marks"], (label, row))
            self.assertFalse(any("no wait is armed" in warning for warning in row["warnings"]), (label, row))
        os.killpg(wait.pid, signal.SIGTERM)
        wait.wait(timeout=20)


class FanOutWatchTests(unittest.TestCase):
    """fan_out_watch in process over the real forwarded call, each group's child a stub (forward_argv): the order its
    groups spawn in is the test's."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.state = Path(tmp.name)
        (self.state / "lane").mkdir()
        (self.state / "lane/fix-x/.meta").mkdir(parents=True, exist_ok=True)
        (self.state / "lane/fix-x/.meta/forward.json").write_text(json.dumps({"machine": "box2", "pane_id": "w1:p2",
                                                                    "backend": "herdr", "target": "me@box"}))

    def test_a_group_spawned_after_the_first_outcome_is_ended_at_once(self) -> None:
        from unittest.mock import patch

        from mux_lane import forwarding
        from mux_lane.forwarded import TRAILER
        answered = self.state / "here-x.answered"
        # here-x: its outcome at once, with the trailer that echoes the envelope's nonce.
        local = ("import json, pathlib, sys\n"
                 "nonce = json.loads(sys.stdin.readline())['nonce']\n"
                 "print('lane watch: here-x: RESULT: done', flush=True)\n"
                 f"print({TRAILER!r} + json.dumps({{'nonce': nonce, 'code': 0, 'cursors': {{}}}}), flush=True)\n"
                 f"pathlib.Path({str(answered)!r}).touch()\n")
        remote = "import sys, time\nsys.stdin.read()\ntime.sleep(60)\n"
        spawned: list[subprocess.Popen] = []
        real_popen = subprocess.Popen

        def forward_argv(target):
            if target.local:
                return [sys.executable, "-c", local]
            deadline = time.monotonic() + 10  # box2's group spawns its child only after that outcome
            while not answered.exists() and time.monotonic() < deadline:
                time.sleep(0.02)
            time.sleep(0.5)
            return [sys.executable, "-c", remote]

        def popen(argv, **kwargs):
            proc = real_popen(argv, **kwargs)
            if argv[-1] == remote:
                spawned.append(proc)
                self.addCleanup(proc.kill)
            return proc

        began = time.monotonic()
        with patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}), \
                patch.object(forwarding, "forward_argv", forward_argv), \
                patch.object(forwarding.subprocess, "Popen", popen):
            message, code, _ = forwarding.fan_out_watch(["fix-x", "here-x"], 1.0)
        self.assertLess(time.monotonic() - began, 5, "the late group ran on until the drain deadline")
        self.assertEqual((code, message), (0, "lane watch: here-x: RESULT: done"))
        self.assertEqual(len(spawned), 1)
        self.assertIsNotNone(spawned[0].wait(timeout=5), "box2's late child still runs")


class ForwardedRouteTests(ForwardTestCase):
    """Role resolution here; billing, login and trust there, under the rules the plan names."""

    def tables(self, here: str, there: str) -> None:
        for root, text in ((self.base / "config", here), (self.base / "peer-config", there)):
            (root / "mux").mkdir(parents=True, exist_ok=True)
            (root / "mux/routing.toml").write_text(text)

    def failed_there(self, key: str, line: str) -> None:
        """The failed outcome a forwarded wait delivered, as it keeps it: the `failure` of the lane's assignment record
        on its machine (written there for the current start, its pane identity added when it has none)."""
        record = assignment(self.peer, "fix-x")
        if not record or record.get("instance") != self.peer_record().get("instance"):
            record = assign(self.peer, "fix-x", sent=time.time() - 30)
        record["failure"] = {"line": line, "quota": {"key": key, "class": "window"}, "via": "wait", "at": time.time()}
        (self.peer / "fix-x" / ".meta" / "assignment.json").write_text(json.dumps(record))

    def role_start(self) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.worktree), "--machine", "box2",
                             FAKE_PEER_CONFIG=str(self.base / "peer-config"))

    def test_billing_listed_here_but_not_there_is_refused_there_with_nothing_made(self) -> None:
        self.tables(ROUTES + LISTED, PEER_ROUTES + DENIED)
        refused = self.role_start()
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("metered route pi openrouter/vendor/model-a", refused.stderr)
        self.assertIn(str(self.base / "peer-config/mux/routing.toml"), refused.stderr)
        self.assertFalse((self.base / "pi.log").exists())  # no login check
        self.assertFalse(any("tab create" in line or "workspace create" in line for line in self.peer_calls()))
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())

    def test_billing_listed_there_but_not_here_starts_with_the_route_resolved_here(self) -> None:
        self.tables(ROUTES + DENIED, PEER_ROUTES + LISTED)
        started = self.role_start()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("billing: metered route pi openrouter/vendor/model-a", started.stdout)
        record = self.peer_record()
        # The role is resolved here: box2's own table (claude / claude-other) is never read for the route.
        self.assertEqual((record["kind"], record["model"], record["role"]), ("pi", "openrouter/vendor/model-a",
                                                                             "review"))
        self.assertEqual([line.split(":")[0] for line in (self.base / "pi.log").read_text().splitlines()], ["box2"])

    def test_a_metered_route_without_its_listed_role_is_refused_there(self) -> None:
        # Listed on both machines for role review; without --role, or with --model overriding its route, it is no
        # listed use: refused there, nothing made.
        self.tables(ROUTES + LISTED, ROUTES + LISTED)
        for extra in (("--kind", "pi", "--model", "openrouter/vendor/model-a"),
                      ("--role", "review", "--model", "openrouter/vendor/model-a")):
            refused = self.run_tool("start", "fix-x", *extra, "--cwd", str(self.worktree), "--machine", "box2",
                                    FAKE_PEER_CONFIG=str(self.base / "peer-config"))
            self.assertNotEqual(refused.returncode, 0, extra)
            self.assertIn('metered route pi openrouter/vendor/model-a', refused.stderr, extra)
            self.assertIn("it was started without --role" if "--kind" in extra
                          else "explicit --model override the role's route", refused.stderr, extra)
            self.assertIn(str(self.base / "peer-config/mux/routing.toml"), refused.stderr, extra)
        self.assertFalse((self.base / "pi.log").exists())
        self.assertFalse(any("tab create" in line or "workspace create" in line for line in self.peer_calls()))
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())

    def test_a_login_refused_there_moves_the_role_to_its_next_entry_here(self) -> None:
        self.tables(FALLBACK_ROUTES, PEER_ROUTES)
        started = self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.worktree), "--machine",
                                "box2", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_PEER_LOGGED_OUT="1")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("FALLBACK: role review: claude / claude-a -> route 2/2 pi / openai-codex/gpt-x: skipped claude / "
                      "claude-a (login check failed: box2: claude is not logged in", started.stdout)
        record = self.peer_record()
        self.assertEqual((record["kind"], record["route"]["index"], record["route"]["skipped"][0]["route"]),
                         ("pi", 2, {"kind": "claude", "model": "claude-a"}))
        self.assertEqual(self.pointer()["kind"], "pi")

    def test_a_quota_marker_here_moves_a_start_there_to_the_next_entry_never_checking_the_primary(self) -> None:
        # The markers live on the coordinator's machine (role resolution is here): box2 starts the resolved route.
        self.tables(chain("pi openai-codex/gpt-x", "claude claude-a"), PEER_ROUTES)
        marked = self.run_tool("quota", "mark", "review", "--hours", "1")
        self.assertEqual(marked.returncode, 0, marked.stderr)
        started = self.role_start()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("-> route 2/2 claude / claude-a: skipped pi / openai-codex/gpt-x (quota marker pi/openai-codex/gpt-x "
                      "until", started.stdout)
        self.assertFalse((self.base / "pi.log").exists())  # the marked primary is never checked there
        record = self.peer_record()
        self.assertEqual((record["kind"], record["model"], record["route"]["skipped"][0]["route"]["kind"]),
                         ("claude", "claude-a", "pi"))

    def markers_here(self) -> list[dict]:
        return [json.loads(path.read_text()) for path in sorted((self.lanes / ".quota").glob("*.json"))]

    def test_a_quota_banner_at_startup_there_rolls_back_there_marks_here_and_walks_on(self) -> None:
        # #221 PR3: box2's claude comes up on its usage limit before any prompt: box2 rolls the start back and sets
        # the marker in its scratch directory, which comes back here (the coordinator's); the walk goes on here.
        self.tables(FALLBACK_ROUTES, PEER_ROUTES)
        started = self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.worktree), "--machine",
                                "box2", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_RESTARTS="1",
                                FAKE_BANNER="⎿ You've hit your limit. Resets in 3h 10m", FAKE_BANNER_KIND="claude")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("FALLBACK: role review: claude / claude-a -> route 2/2 pi / openai-codex/gpt-x: skipped claude / "
                      "claude-a (startup quota error: claude/claude-a reports Claude usage limit (⎿ You've hit your "
                      "limit. Resets in 3h 10m)", started.stdout)
        self.assertIn("came up on a quota or credit error before any prompt: rolled back (no pane, no record)",
                      started.stdout + started.stderr)
        record = self.peer_record()
        self.assertEqual((record["kind"], record["route"]["index"]), ("pi", 2))
        self.assertTrue(record["route"]["skipped"][0]["reason"].startswith("startup quota error: claude/claude-a"))
        self.assertEqual(self.pointer()["kind"], "pi")
        [marker] = self.markers_here()
        self.assertEqual((marker["key"], marker["source"], marker["origin"], marker["lane"]),
                         ("claude/claude-a", "start", "screen", "fix-x"))
        self.assertAlmostEqual(marker["until"], time.time() + 3 * 3600 + 10 * 60, delta=120)
        self.assertFalse((self.peer / ".quota").exists())  # box2's own markers: untouched

    def test_a_pinned_start_there_on_a_startup_quota_banner_stops_with_the_marker_here(self) -> None:
        self.tables(FALLBACK_ROUTES, PEER_ROUTES)
        refused = self.run_tool("start", "fix-y", "--role", "review", "--route", "1", "--cwd", str(self.worktree),
                                "--machine", "box2", FAKE_PEER_CONFIG=str(self.base / "peer-config"),
                                FAKE_BANNER="⎿ Usage limit reached", FAKE_BANNER_KIND="claude")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("came up on a quota or credit error before any prompt: rolled back (no pane, no record)",
                      refused.stderr)
        self.assertFalse((self.lanes / "fix-y/.meta/forward.json").exists())
        self.assertFalse((self.peer / "fix-y/.meta/lane.json").exists())
        self.assertFalse(any("--kind pi" in line for line in self.peer_calls() if "agent start" in line))
        self.assertEqual([marker["key"] for marker in self.markers_here()], ["claude/claude-a"])

    def test_reroute_of_a_lane_there_restarts_it_there_on_the_next_route_with_its_brief(self) -> None:
        self.tables(FALLBACK_ROUTES, PEER_ROUTES)
        started = self.role_start()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        task = self.base / "task.md"
        task.write_text("# Objective\nDo it.\n\n# Acceptance\nDone.\n")
        briefed = self.run_tool("brief", "fix-x", "--task", str(task), "--writes", "src", "--branch", "feat/x")
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        there = self.peer_record()
        self.assertEqual((self.pointer().get("brief"), self.pointer().get("brief_writer")), (there["brief"], True))
        # The failed outcome a forwarded wait delivered: kept in the lane's record there, with the quota it set (#234
        # B5: was an event here), which reroute reads through a `status` there.
        self.failed_there("claude/claude-a", "⎿ Usage limit reached")
        done = self.run_tool("reroute", "fix-x", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_RESTARTS="1")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("FALLBACK: role review: claude / claude-a -> route 2/2 pi / openai-codex/gpt-x: skipped claude / "
                      "claude-a (lane reroute: fix-x failed on route 1: claude/claude-a: ⎿ Usage limit reached)",
                      done.stdout)
        self.assertTrue(any("herdr pane close" in line for line in self.peer_calls()), self.peer_calls())
        record = self.peer_record()
        self.assertEqual((record["kind"], record["route"]["index"], record["cwd"]), ("pi", 2, str(self.worktree)))
        pointer = self.pointer()
        self.assertEqual((pointer["kind"], pointer["brief"], pointer["brief_result"]),
                         ("pi", there["brief"], there["brief_result"]))
        prompts = [line for line in self.peer_calls() if "agent prompt fix-x" in line]
        self.assertTrue(prompts, self.peer_calls())
        self.assertIn(f"Read and follow {there['brief']}.", prompts[-1])
        self.assertIn("The previous lane fix-x stopped on its route's quota or credit limit", prompts[-1])
        self.assertIn("run `git status` first", prompts[-1])

    def test_a_rerouted_lane_there_keeps_its_brief_there_for_send_brief_and_a_second_reroute(self) -> None:
        # #221 review: the restart's record there carries the brief (the start envelope), not only the pointer here.
        self.tables(chain("claude claude-a", "pi openai-codex/gpt-x", "pi openai-codex/gpt-y"), PEER_ROUTES)
        started = self.role_start()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        task = self.base / "task.md"
        task.write_text("# Objective\nDo it.\n\n# Acceptance\nDone.\n")
        briefed = self.run_tool("brief", "fix-x", "--task", str(task), "--writes", "src", "--branch", "feat/x")
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        there = self.peer_record()

        fail = self.failed_there
        fail("claude/claude-a", "⎿ Usage limit reached")
        done = self.run_tool("reroute", "fix-x", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_RESTARTS="1")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        record = self.peer_record()
        self.assertEqual((record["kind"], record["model"], record["route"]["index"]), ("pi", "openai-codex/gpt-x", 2))
        self.assertEqual((record["brief"], record["brief_result"], record["brief_writer"]),
                         (there["brief"], there["brief_result"], True))
        # The reroute's kickoff sent the brief there; `send --brief` runs there, on that record: the brief was sent
        # already, so a second one is refused there (#234 B5: box2 keys its records, as a send it cannot key is
        # refused; this send used to run with no record there).
        prompts = [line for line in self.peer_calls() if "agent prompt fix-x" in line]
        self.assertIn(f"Read and follow {there['brief']}.", prompts[-1])
        resent = self.run_tool("send", "fix-x", "--brief", "--no-wait")
        self.assertEqual(resent.returncode, 2, resent.stdout + resent.stderr)
        self.assertIn("--brief: the brief was sent already", resent.stderr)
        self.assertEqual([line for line in self.peer_calls() if "agent prompt fix-x" in line], prompts)
        # A second reroute walks on to route 3, each earlier entry skipped for its own reason, and keeps the brief.
        fail("pi/openai-codex/gpt-x", "credits exhausted")
        # Its restart is a new pane instance (a new shell: this fake names one shell for every pane), so the brief the
        # first restart was sent is no longer its assignment (#234 B9: the restart's kickoff is `send --brief`).
        shell = subprocess.Popen(["sleep", "120"], start_new_session=True)
        self.addCleanup(shell.wait)
        self.addCleanup(shell.kill)
        again = self.run_tool("reroute", "fix-x", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_RESTARTS="1",
                              FAKE_SHELL_PID=str(shell.pid))
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        [line] = [line for line in again.stdout.splitlines() if line.startswith("FALLBACK")]
        self.assertIn("-> route 3/3 pi / openai-codex/gpt-y: skipped claude / claude-a (lane reroute: fix-x failed on "
                      "route 1: claude/claude-a: ⎿ Usage limit reached); pi / openai-codex/gpt-x (lane reroute: fix-x "
                      "failed on route 2: pi/openai-codex/gpt-x: credits exhausted)", line)
        record = self.peer_record()
        self.assertEqual((record["model"], record["route"]["index"]), ("openai-codex/gpt-y", 3))
        self.assertEqual((record["brief"], record["brief_result"], record["brief_writer"]),
                         (there["brief"], there["brief_result"], True))

    def test_a_listed_metered_entry_reached_over_machine_is_billed_there(self) -> None:
        # #221 with stage 12: the walk runs here, the entry it reaches is forwarded as a tuple and box2's billing
        # validates it. Not listed there: refused there, the start stops (fail closed), nothing made.
        here = LISTED + "\n" + chain("claude claude-a", "pi openrouter/vendor/model-a")
        self.tables(here, PEER_ROUTES + DENIED)
        refused = self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.worktree), "--machine",
                                "box2", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_PEER_LOGGED_OUT="1")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("role review: skipped claude / claude-a (login check failed: box2: claude is not logged in",
                      refused.stderr)
        self.assertIn("metered route pi openrouter/vendor/model-a", refused.stderr)
        self.assertIn(str(self.base / "peer-config/mux/routing.toml"), refused.stderr)
        self.assertNotIn("FALLBACK", refused.stdout)
        self.assertFalse((self.base / "pi.log").exists())  # never reached a login there
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())
        # Listed there too: started there on entry 2, reported with its billing line.
        self.tables(here, PEER_ROUTES + LISTED)
        started = self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.worktree), "--machine",
                                "box2", FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_PEER_LOGGED_OUT="1")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("FALLBACK: role review: claude / claude-a -> route 2/2 pi / openrouter/vendor/model-a: skipped",
                      started.stdout)
        self.assertIn('billing: metered route pi openrouter/vendor/model-a', started.stdout)
        record = self.peer_record()
        self.assertEqual((record["kind"], record["model"], record["route"]["index"]),
                         ("pi", "openrouter/vendor/model-a", 2))

    def test_a_missing_cwd_there_never_walks_to_the_next_entry(self) -> None:
        self.tables(FALLBACK_ROUTES, PEER_ROUTES)
        refused = self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(self.base / "nowhere"),
                                "--machine", "box2", FAKE_PEER_CONFIG=str(self.base / "peer-config"),
                                FAKE_PEER_LOGGED_OUT="1")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("is not a directory on this machine", refused.stderr)
        self.assertNotIn("FALLBACK", refused.stdout + refused.stderr)
        self.assertFalse((self.base / "pi.log").exists())
        self.assertFalse((self.lanes / "fix-x/.meta/forward.json").exists())

    def claude_trusts(self, home: Path, checkout: Path | None) -> None:
        projects = {str(checkout): {"hasTrustDialogAccepted": True}} if checkout else {}
        home.mkdir(parents=True, exist_ok=True)
        (home / ".claude.json").write_text(json.dumps({"projects": projects}))

    def trust_start(self) -> subprocess.CompletedProcess[str]:
        lane_cwd = self.base / "lane-checkout"
        if not lane_cwd.exists():
            shutil.copytree(self.origin_repo, lane_cwd)
        return self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(lane_cwd), "--machine", "box2",
                             FAKE_TRUST="1")

    def test_the_coordinators_trust_answers_the_dialog_there_though_box2_trusts_nothing(self) -> None:
        self.claude_trusts(self.base / "home", self.origin_repo)
        self.claude_trusts(self.peer_home, None)
        started = self.trust_start()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn(f"workspace trust accepted: the coordinator's Claude (on mac) trusts {self.origin_repo}",
                      started.stdout)
        self.assertTrue((self.base / "trusted").exists())

    def test_box2_trusting_the_checkout_does_not_answer_for_the_coordinator(self) -> None:
        self.claude_trusts(self.base / "home", None)
        self.claude_trusts(self.peer_home, self.origin_repo)
        refused = self.trust_start()
        self.assertEqual(refused.returncode, 3, refused.stdout + refused.stderr)
        self.assertIn("left unanswered: no checkout with origin github.com/example-user/example-repo is trusted in "
                      "the coordinator's Claude config (on mac)", refused.stderr)
        self.assertFalse((self.base / "trusted").exists())


    def test_a_fallback_from_pi_to_claude_forwards_the_coordinators_trust(self) -> None:
        # The primary (Pi: no trust dialog) is refused there for its login; the Claude fallback still gets the
        # coordinator's trust decision, never the Pi attempt's empty one.
        self.claude_trusts(self.base / "home", self.origin_repo)
        self.claude_trusts(self.peer_home, None)
        self.tables(chain("pi openai-codex/gpt-x", "claude claude-a"), PEER_ROUTES)
        lane_cwd = self.base / "lane-checkout"
        shutil.copytree(self.origin_repo, lane_cwd)
        started = self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(lane_cwd), "--machine", "box2",
                                FAKE_PEER_CONFIG=str(self.base / "peer-config"), FAKE_PEER_PI_LOGGED_OUT="1",
                                FAKE_TRUST="1")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("FALLBACK: role review: pi / openai-codex/gpt-x -> route 2/2 claude / claude-a", started.stdout)
        self.assertIn(f"workspace trust accepted: the coordinator's Claude (on mac) trusts {self.origin_repo}",
                      started.stdout)
        self.assertTrue((self.base / "trusted").exists())
        self.assertEqual(self.peer_record()["kind"], "claude")


class CraftedEnvelopeTests(ForwardTestCase):
    """A start envelope that no coordinator of this interface sends (an omitted field, a foreign role, a parent that
    is not the caller's lane, another hop) is refused there before anything is made: the target fails closed."""

    def forwarded(self, argv: list[str], start: dict, caller: dict | None = None,
                  **env: str) -> subprocess.CompletedProcess[str]:
        envelope = {"interface": 2, "nonce": "ab" * 16, "argv": argv, "backend": "herdr",
                    "caller": caller or {"machine": "mac", "pane": "w9:p1", "target": "box2"}, "files": [],
                    "cursors": {}, "expect": {}, "start": start, "held": False}
        peer_env = merged(merged(self.env, {
            "XDG_STATE_HOME": str(self.peer.parent), "XDG_CONFIG_HOME": str(self.base / "peer-config"),
            "HOME": str(self.peer_home), "FAKE_ON_PEER": "1", **constants({"mux_lane.forwarding.MACHINE_LABEL": "box2"})}), env)
        for name in ("HERDR_PANE_ID", "HERDR_SOCKET_PATH"):
            peer_env.pop(name, None)
        return subprocess.run([sys.executable, str(TOOL), "forwarded", "--interface", "2"],
                              input=json.dumps(envelope) + "\n", env=peer_env, capture_output=True, text=True,
                              timeout=60)

    def assert_nothing_started(self, out: subprocess.CompletedProcess[str], said: str) -> None:
        self.assertNotEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertIn(said, out.stderr)
        self.assertFalse((self.peer / "fix-x/.meta/lane.json").exists())
        self.assertFalse(any("tab create" in line or "workspace create" in line for line in self.peer_calls()))

    def start_argv(self, *extra: str) -> list[str]:
        """A start no billing rule refuses (a subscription harness): only the envelope check can."""
        return ["start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), *extra]

    def test_a_role_without_the_routed_field_is_an_unrouted_one_for_billing(self) -> None:
        (self.base / "peer-config/mux").mkdir(parents=True)
        (self.base / "peer-config/mux/routing.toml").write_text(PEER_ROUTES + LISTED)
        metered = ["start", "fix-x", "--kind", "pi", "--model", "openrouter/vendor/model-a", "--cwd",
                   str(self.worktree)]
        out = self.forwarded(metered, {"role": "review", "explicit": []})
        self.assert_nothing_started(out, "role review has no table route")
        self.assertFalse((self.base / "pi.log").exists())

    def test_a_role_the_coordinator_cannot_name_is_refused(self) -> None:
        out = self.forwarded(self.start_argv(), {"role": "admin", "routed": True, "explicit": []})
        self.assert_nothing_started(out, "the forwarded start names an unknown role 'admin'")

    def test_a_caller_lane_must_be_the_parent_it_names(self) -> None:
        parent = {"name": "sub", "machine": "mac", "depth": 1, "generation": "sub-gen"}
        caller = {"machine": "mac", "pane": "w9:p5", "target": "box2", "lane": "sub"}
        out = self.forwarded(self.start_argv(), {}, caller)
        self.assert_nothing_started(out, "comes from lane 'sub' but names no parent lane")
        out = self.forwarded(self.start_argv(), {"parent": parent}, {**caller, "lane": "other"})
        self.assert_nothing_started(out, "names parent lane 'sub' but comes from lane 'other'")
        out = self.forwarded(self.start_argv(), {"parent": parent}, {k: v for k, v in caller.items() if k != "lane"})
        self.assert_nothing_started(out, "names parent lane 'sub' but comes from no lane")

    def test_a_forwarded_start_is_never_forwarded_on(self) -> None:
        out = self.forwarded(self.start_argv("--machine", "box2"), {})
        self.assert_nothing_started(out, "--machine box2 is refused here")
        self.assertEqual(self.ssh_argvs(), [])


    def test_a_cascade_forwarded_here_names_the_hop_for_a_lane_forwarded_on(self) -> None:
        # box2 runs coordinator lane sub (forwarded from mac), and sub started child-y on box3 (its pointer on box2):
        # mac's `close sub --cascade` runs on box2, which never forwards a second hop.
        self.peer.mkdir(parents=True)
        (self.peer / "sub/.meta").mkdir(parents=True, exist_ok=True)
        (self.peer / "sub/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w1:p5", "tab_id": "w1:t5", "workspace_id": "w1", "kind": "claude", "cwd": str(self.worktree),
            "coordinator": "w9:p1", "coordinator_machine": "mac", "started": time.time(), "generation": "sub-gen",
            "role": "coordinator", "orchestrate": True, "depth": 1}))
        (self.peer / "child-y/.meta").mkdir(parents=True, exist_ok=True)
        (self.peer / "child-y/.meta/forward.json").write_text(json.dumps({
            "pane_id": "w3:p2", "generation": "child-gen", "machine": "box3", "backend": "herdr", "target": "me@box3",
            "coordinator": "w1:p5", "parent": "sub", "depth": 2, "forwarded": time.time()}))
        out = self.forwarded(["close", "sub", "--cascade"], {})
        self.assertNotEqual(out.returncode, 0, out.stdout + out.stderr)
        self.assertIn("child-y: runs on box3, started from box2: a forwarded close goes one hop", out.stdout)
        self.assertNotIn("before remote lanes were forwarded", out.stdout + out.stderr)
        self.assertTrue((self.peer / "child-y/.meta/forward.json").exists())
        self.assertTrue((self.peer / "sub/.meta/lane.json").exists())
        self.assertEqual(self.ssh_argvs(), [])


class TrailerTests(unittest.TestCase):
    """The trailer the caller takes is the one that echoes its call's nonce; a file name is never a directory's."""

    def test_a_trailer_like_line_without_this_calls_nonce_is_never_taken(self) -> None:
        from unittest.mock import patch

        from mux_lane import forwarding
        from mux_lane.errors import LaneError
        # A target that printed a trailer-like line (pane text, a file) and was killed before its own trailer.
        spoof = ("import sys; sys.stdin.readline(); "
                 "print('\\x1elane-forwarded {\"interface\":1,\"code\":0,\"records\":{\"fix-x\":null}}'); "
                 "print('\\x1elane-forwarded {\"interface\":1,\"code\":0,\"nonce\":\"' + 'ab' * 16 + '\"}')")
        target = forwarding.Target("box2", "herdr", "me@box")
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"XDG_STATE_HOME": tmp}), \
                patch.object(forwarding, "forward_argv", lambda _target: [sys.executable, "-c", spoof]):
            with self.assertRaises(LaneError) as raised:
                forwarding.call(target, forwarding.Command(["read", "fix-x"]), timeout=30, relay=False)
        self.assertIn("ended without an answer", str(raised.exception))

    def test_a_refusal_without_a_nonce_applies_nothing_here(self) -> None:
        from unittest.mock import patch

        from mux_lane import forwarding
        # A target killed after printing a nonce-less refusal-like line that carries records (pane text, a file).
        spoof = ("import sys; sys.stdin.readline(); "
                 "print('\\x1elane-forwarded {\"interface\":1,\"error\":\"envelope\",\"message\":\"m\",'"
                 "'\"cursors\":{\"fix-x\":{\"events\":[{\"seq\":1,\"ev\":\"sent\"}],'"
                 "'\"sent\":{\"send\":1,\"time\":\"t\"}}},\"records\":{\"fix-x\":null}}')")
        record = {"machine": "box2", "pane_id": "w1:p2", "backend": "herdr", "target": "me@box"}
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"XDG_STATE_HOME": tmp}), \
                patch.object(forwarding, "forward_argv", lambda _target: [sys.executable, "-c", spoof]):
            state = Path(tmp) / "lane"
            state.mkdir()
            (state / "fix-x/.meta").mkdir(parents=True, exist_ok=True)
            (state / "fix-x/.meta/forward.json").write_text(json.dumps(record))
            self.assertEqual(forwarding.lane_command("fix-x", record, ["read", "fix-x"]), 1)
            args = argparse.Namespace(timeout_min=1.0, wait=False, force=False, cascade=False)
            self.assertEqual(forwarding.close("fix-x", record, args), (False, None))
            self.assertEqual(sorted(path.name for path in state.iterdir()), ["fix-x"])
            self.assertEqual(sorted(path.name for path in (state / "fix-x/.meta").iterdir()), ["forward.json"])

    def test_an_envelope_without_a_nonce_is_refused_and_its_trailer_echoes_one(self) -> None:
        from mux_lane import forwarded
        line = {"interface": 2, "argv": ["status"], "backend": "herdr", "caller": {}}
        with self.assertRaisesRegex(ValueError, "no valid nonce"):
            forwarded.read_envelope((json.dumps(line) + "\n").encode())
        envelope = forwarded.read_envelope((json.dumps({**line, "nonce": "cd" * 16}) + "\n").encode())
        self.assertEqual(envelope.nonce, "cd" * 16)

    def test_a_dot_file_name_is_a_file_of_its_own(self) -> None:
        from mux_lane import forwarded
        for name in (".", "..", "../..", ""):
            envelope = forwarded.Envelope([forwarded.FILE_MARK + "0"], None, {}, [{"name": name, "text": "x"}])
            with tempfile.TemporaryDirectory() as tmp:
                path = Path(forwarded.materialize(envelope, Path(tmp))[0])
                self.assertEqual((path.name, path.read_text()), ("file0", "x"), name)



class KeptCursorTests(unittest.TestCase):
    """delivery.keep_cursors in process (#234 B7): the cursors a forwarded wait's trailer sends back, kept here."""

    def test_only_this_callers_rows_are_kept_and_never_over_a_later_sends_cursor(self) -> None:
        from unittest.mock import patch

        from mux_lane import delivery

        def row(target: str, who: str, send_id: str, sent: float, sha: str) -> dict:
            return {"target": target, "who": who, "send_id": send_id, "sent": sent, "kind": "result",
                    "fields": {"sha256": sha, "line": "RESULT: done", "state": "idle"}}

        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"XDG_STATE_HOME": tmp}):
            meta = Path(tmp) / "lane/fix-x/.meta"
            rows = [row("fix-x", "block:a", "s1", 10.0, "a" * 64), row("fix-x", "block:b", "s1", 10.0, "b" * 64),
                    row("other", "block:a", "s1", 10.0, "c" * 64)]
            self.assertEqual(delivery.keep_cursors(rows, "block:a", ["fix-x"]), 1)
            self.assertEqual(sorted(path.name for path in meta.iterdir()), ["cursor-block:a"])
            kept = json.loads((meta / "cursor-block:a").read_text())
            self.assertEqual((kept["send_id"], kept["sent"], kept["result"]), ("s1", 10.0, "a" * 64))
            self.assertEqual(delivery.keep_cursors(rows, "default", ["fix-x", "other"]), 0)  # "default" keeps none
            # A later send's cursor here: an older wait's delivery ending late never overwrites it.
            self.assertEqual(delivery.keep_cursors([row("fix-x", "block:a", "s2", 20.0, "d" * 64)], "block:a",
                                                   ["fix-x"]), 1)
            self.assertEqual(delivery.keep_cursors([row("fix-x", "block:a", "s1", 10.0, "e" * 64)], "block:a",
                                                   ["fix-x"]), 0)
            kept = json.loads((meta / "cursor-block:a").read_text())
            self.assertEqual((kept["send_id"], kept["result"]), ("s2", "d" * 64))
            delivery.drop_kept_cursors("fix-x")
            self.assertFalse(meta.parent.exists())

    def test_a_boolean_send_time_is_no_send_time(self) -> None:
        # #234 B7 review: a trailer row whose `sent` is a boolean (an int subclass) is malformed: never kept.
        from unittest.mock import patch

        from mux_lane import delivery

        row = {"target": "fix-x", "who": "block:a", "send_id": "s1", "sent": True, "kind": "result",
               "fields": {"sha256": "a" * 64, "line": "RESULT: done", "state": "idle"}}
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"XDG_STATE_HOME": tmp}):
            self.assertEqual(delivery.keep_cursors([row], "block:a", ["fix-x"]), 0)
            self.assertFalse((Path(tmp) / "lane/fix-x/.meta/cursor-block:a").exists())

    def test_kept_cursors_are_dropped_under_the_records_lock(self) -> None:
        # #234 B7 review: dropping a closed lane's kept cursors waits for the records lock keep_cursors writes under,
        # so a wait finishing meanwhile never interleaves with the removal; a lock held past its bound leaves them.
        import fcntl
        from unittest.mock import patch

        from mux_lane import delivery

        row = {"target": "fix-x", "who": "block:a", "send_id": "s1", "sent": 10.0, "kind": "result",
               "fields": {"sha256": "a" * 64, "line": "RESULT: done", "state": "idle"}}
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {"XDG_STATE_HOME": tmp}), \
                patch.object(delivery, "lock_timeout", return_value=0.1):
            self.assertEqual(delivery.keep_cursors([row], "block:a", ["fix-x"]), 1)
            cursor = Path(tmp) / "lane/fix-x/.meta/cursor-block:a"
            fd = os.open(Path(tmp) / "lane", os.O_RDONLY)  # another holder of the lock: its own descriptor
            try:
                fcntl.flock(fd, fcntl.LOCK_EX)
                delivery.drop_kept_cursors("fix-x")
                self.assertTrue(cursor.is_file(), "dropped while another process held the records lock")
            finally:
                os.close(fd)
            delivery.drop_kept_cursors("fix-x")
            self.assertFalse(cursor.parent.parent.exists())


class ParentageTestCase(ForwardTestCase):
    """A coordinator lane here (sub, depth 1, its pane w9:p5) and its lanes on box2."""

    def setUp(self) -> None:
        super().setUp()
        self.lanes.mkdir(parents=True)
        (self.lanes / "sub/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "sub/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w9:p5", "tab_id": "w9:t5", "workspace_id": "w9", "kind": "claude", "cwd": str(self.worktree),
            "coordinator": "w9:p1", "started": time.time(), "generation": "sub-gen", "role": "coordinator",
            "orchestrate": True, "depth": 1}))
        self.sub_env = {"LOOMATIC_LANE": "sub", "LOOMATIC_LANE_GENERATION": "sub-gen", "HERDR_PANE_ID": "w9:p5"}

    def child(self, name: str = "child-x", *extra: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2",
                             *extra, **{**self.sub_env, **env})


class ForwardedParentageTests(ParentageTestCase):
    """Parentage over forwarding (D3)."""

    def test_a_forwarded_child_records_its_parent_its_machine_and_its_depth_there(self) -> None:
        started = self.child()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        record = self.peer_record("child-x")
        self.assertEqual((record["parent"], record["depth"], record["coordinator"], record["parent_machine"],
                          record["parent_generation"], record["coordinator_machine"]),
                         ("sub", 2, "w9:p5", "mac", "sub-gen", "mac"))
        self.assertNotIn("orchestrate", record)
        pointer = self.pointer("child-x")
        self.assertEqual((pointer["parent"], pointer["depth"], pointer["coordinator"]), ("sub", 2, "w9:p5"))

    def test_the_targets_lane_max_depth_bounds_a_forwarded_child(self) -> None:
        refused = self.child("child-c", "--role", "coordinator", "--model", "m", "--effort", "high",
                             LANE_MAX_DEPTH="2", FAKE_PEER_LANE_MAX_DEPTH="1")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("a coordinator lane started by coordinator lane sub would be at depth 2, beyond LANE_MAX_DEPTH=1",
                      refused.stderr)
        self.assertFalse(any("tab create" in line for line in self.peer_calls()))
        self.assertFalse((self.lanes / "child-c/.meta/forward.json").exists())
        allowed = self.child("child-c", "--role", "coordinator", "--model", "m", "--effort", "high",
                             LANE_MAX_DEPTH="2", FAKE_PEER_LANE_MAX_DEPTH="2")
        self.assertEqual(allowed.returncode, 0, allowed.stdout + allowed.stderr)
        self.assertEqual((self.peer_record("child-c")["depth"], self.peer_record("child-c")["orchestrate"]), (2, True))

    def test_the_parent_sees_wakes_for_and_cascade_closes_its_forwarded_child(self) -> None:
        started = self.child()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        listed = self.run_tool("status", "--json", **self.sub_env)
        self.assertEqual(listed.returncode, 0, listed.stdout + listed.stderr)
        rows = {row["lane"]: row for row in json.loads(listed.stdout)}
        self.assertEqual((rows["child-x"]["machine"], rows["child-x"]["parent"], rows["child-x"]["depth"]),
                         ("box2", "sub", 2))
        watch = subprocess.Popen([sys.executable, str(TOOL), "watch", "child-x", "--foreground", "--timeout-min",
                                  "0.5"], env={**self.env, **self.sub_env, "FAKE_STATE": "working"},
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True)
        self.addCleanup(hygiene.end_group, watch)
        time.sleep(2.0)
        child = self.peer_record("child-x")
        asked = self.run_tool("checkpoint", "--kind", "question", "which base?", XDG_STATE_HOME=str(self.peer.parent),
                              FAKE_ON_PEER="1", LOOMATIC_LANE="child-x", LOOMATIC_LANE_GENERATION=child["generation"],
                              HERDR_PANE_ID=child["pane_id"])
        self.assertEqual(asked.returncode, 0, asked.stdout + asked.stderr)
        out, err = watch.communicate(timeout=60)
        self.assertIn("which base?", out, err)
        refused = self.run_tool("close", "sub")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("child-x", refused.stdout)
        self.assertIn("--cascade", refused.stdout)
        closed = self.run_tool("close", "sub", "--cascade")
        self.assertIn("child-x: pane w1:p2 closed and released", closed.stdout, closed.stderr)
        self.assertFalse((self.peer / "child-x/.meta/lane.json").exists())
        self.assertFalse((self.lanes / "child-x/.meta/forward.json").exists())


class RemotePauseParentageTests(ParentageTestCase):
    """A coordinator lane's child start to another machine is refused by either machine's pause, as a root's is."""

    def test_a_coordinator_lanes_remote_child_is_refused_by_a_pause_here_or_there(self) -> None:
        paused = self.run_tool("remote", "pause", "cutover", **self.sub_env)
        self.assertEqual(paused.returncode, 0, paused.stdout + paused.stderr)
        self.assertEqual(json.loads((self.lanes / ".remote-pause/pause.json").read_text())["lane"], "sub")
        refused = self.child()
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("by lane sub on mac: cutover", refused.stderr)
        self.assertEqual(self.ssh_argvs(), [])
        self.assertEqual(self.run_tool("remote", "resume", **self.sub_env).returncode, 0)
        there = self.run_tool("remote", "pause", "syncing box2", XDG_STATE_HOME=str(self.peer.parent),
                              **constants({"mux_lane.forwarding.MACHINE_LABEL": "box2"}))
        self.assertEqual(there.returncode, 0, there.stdout + there.stderr)
        refused = self.child()
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("this machine has remote starts paused", refused.stderr)
        self.assertIn("a start forwarded from mac is refused before anything is made", refused.stderr)
        self.assertEqual(len(self.ssh_argvs()), 1)
        self.assertEqual(self.peer_calls(), [])
        self.assertFalse((self.peer / "child-x/.meta/lane.json").exists())
        self.assertFalse((self.lanes / "child-x/.meta/forward.json").exists())
        resumed = self.run_tool("remote", "resume", XDG_STATE_HOME=str(self.peer.parent))
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        started = self.child()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertEqual(self.peer_record("child-x")["parent"], "sub")


class ForwardedStatusScopeTests(ParentageTestCase):
    """Which forwarded lanes `status` lists and asks for: the tree under the caller, one row per machine's answer."""

    def test_the_root_lists_its_local_sub_coordinators_forwarded_child(self) -> None:
        started = self.child()
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        listed = self.run_tool("status", "--json")  # the root (w9:p1): sub is its lane, child-x is sub's on box2
        self.assertEqual(listed.returncode, 0, listed.stdout + listed.stderr)
        rows = {row["lane"]: row for row in json.loads(listed.stdout)}
        self.assertIn("sub", rows)
        self.assertIn("child-x", rows, "the root's status omits its sub-coordinator's forwarded child")
        self.assertEqual((rows["child-x"]["machine"], rows["child-x"]["parent"]), ("box2", "sub"))

    def test_a_worker_lanes_status_never_asks_another_machine(self) -> None:
        self.start()  # the root's lane on box2
        (self.lanes / "worker/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "worker/.meta/lane.json").write_text(json.dumps({
            "pane_id": "w9:p6", "tab_id": "w9:t6", "workspace_id": "w9", "kind": "claude", "cwd": str(self.worktree),
            "coordinator": "w9:p1", "started": time.time(), "generation": "worker-gen", "role": "writer"}))
        before = len(self.ssh_argvs())
        for extra in ((), ("--all",)):
            listed = self.run_tool("status", "--json", *extra, LOOMATIC_LANE="worker",
                                   LOOMATIC_LANE_GENERATION="worker-gen", HERDR_PANE_ID="w9:p6")
            self.assertEqual(listed.returncode, 0, listed.stdout + listed.stderr)
            self.assertEqual([row["lane"] for row in json.loads(listed.stdout)], ["worker"], extra)
        self.assertEqual(len(self.ssh_argvs()), before, "a worker lane's status fanned out over SSH")

    def test_a_machine_that_answers_is_never_reported_as_not_answering(self) -> None:
        self.start()  # fix-x on box2, closed there behind this pointer's back
        (self.peer / "fix-x/.meta/lane.json").unlink()
        # A pointer to a machine that does not answer (sorted before box2): its status fails first.
        (self.lanes / "gone-x/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "gone-x/.meta/forward.json").write_text(json.dumps({**self.pointer(), "machine": "aaa-gone",
                                                                "target": "me@gone"}))
        listed = self.run_tool("status", "--json")
        self.assertEqual(listed.returncode, 0, listed.stdout + listed.stderr)
        rows = {row["lane"]: row for row in json.loads(listed.stdout)}
        self.assertEqual(rows["gone-x"]["state"], "unknown: aaa-gone not answering")
        self.assertTrue(rows["fix-x"]["state"].startswith("unknown: not listed there"), rows["fix-x"])


class ForwardedRexTests(RemoteRexTestCase):
    """A Rex host forwards as a Herdr machine does: the lane runs on the host's own Rex server, its pointer here."""

    def test_a_rex_host_lane_is_started_put_listed_read_and_closed_there(self) -> None:
        started = self.lane("start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("forwarded to box2 (Rex)", started.stdout)
        record = json.loads((self.peer_lanes / "fwd-r/.meta/lane.json").read_text())
        self.assertEqual((record["backend"], record["coordinator_machine"]), ("rex", "mac"))
        pointer = json.loads((Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta/forward.json").read_text())
        self.assertEqual((pointer["backend"], pointer["pane_id"]), ("rex", record["pane_id"]))
        attachment = self.tmp / "notes.txt"
        attachment.write_text("for the lane\n")
        put = self.lane("put", "fwd-r", str(attachment))
        self.assertEqual(put.returncode, 0, put.stdout + put.stderr)
        self.assertEqual((self.peer_lanes / "fwd-r/notes.txt").read_text(), "for the lane\n")
        status = self.lane("status", "--json")
        self.assertEqual(status.returncode, 0, status.stderr)
        rows = {row["lane"]: row for row in json.loads(status.stdout)}
        self.assertEqual((rows["fwd-r"]["machine"], rows["fwd-r"]["pane_id"]), ("box2", record["pane_id"]))
        read = self.lane("read", "fwd-r")
        self.assertEqual(read.returncode, 0, read.stdout + read.stderr)
        closed = self.lane("close", "fwd-r")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertFalse((self.peer_lanes / "fwd-r/.meta/lane.json").exists())
        self.assertFalse((Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta/forward.json").exists())

    def test_a_rex_host_lane_is_sent_to_and_waited_on_there_with_the_cursor_here(self) -> None:
        started = self.lane("start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        result = self.tmp / "rex-result.md"
        self.name_result("fwd-r", result)
        sent = self.lane("send", "fwd-r", "go with spaces", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("go with spaces", self.peer_log.read_text())
        lanes = Path(self.env()["XDG_STATE_HOME"]) / "lane"
        # The record there, none here (#234 B5: was the send marker here).
        self.assertTrue((self.peer_lanes / "fwd-r/.meta/assignment.json").is_file())
        self.assertFalse((lanes / "fwd-r/.meta/assignment.json").exists())
        time.sleep(1.1)  # a result counts once written after the send
        result.write_text("findings\nRESULT: done\n")
        waited = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        self.assertIn("RESULT: done", waited.stdout)
        sha = hashlib.sha256(result.read_bytes()).hexdigest()
        self.assertEqual(json.loads((self.peer_lanes / "fwd-r/.meta/assignment.json").read_text())["delivered"], sha)
        self.assertEqual(self.kept_cursor(lanes / "fwd-r/.meta")["result"], sha)

    def test_a_watch_over_machines_delivers_a_lane_here_by_its_assignment_record(self) -> None:
        # #234 B4 review: a watch over a lane there and one here runs this machine's lane in a local child; what it
        # tells of it is still written to that lane's assignment record and this caller's cursor once delivered, so
        # status counts it read and a later failure is kept for reroute.
        started = self.lane("start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        local = self.lane("start", "here-q", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(local.returncode, 0, local.stdout + local.stderr)
        lanes = Path(self.env()["XDG_STATE_HOME"]) / "lane"
        meta = lanes / "here-q/.meta"
        result = self.tmp / "here.md"
        self.name_result("here-q", result)
        sent = self.lane("send", "here-q", f"work:1:{result}:RESULT: done", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        watched = self.lane("watch", "fwd-r", "here-q", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(watched.returncode, 0, watched.stdout + watched.stderr)
        self.assertIn("ends with 'RESULT: done'", watched.stdout)
        record = json.loads((meta / "assignment.json").read_text())
        self.assertEqual(record["delivered"], hashlib.sha256(result.read_bytes()).hexdigest())
        cursor = json.loads((meta / f"cursor-{self.env()['REX_BLOCK']}").read_text())
        self.assertEqual((cursor["send_id"], cursor["result"]), (record["send_id"], record["delivered"]))
        status = self.lane("status", "--json")
        rows = {row["lane"]: row for row in json.loads(status.stdout)}
        self.assertNotIn("result unread", json.dumps(rows["here-q"]), rows["here-q"])
        failed = self.lane("send", "here-q", "error:the model is overloaded", "--no-wait")
        self.assertEqual(failed.returncode, 0, failed.stdout + failed.stderr)
        watched = self.lane("watch", "fwd-r", "here-q", "--foreground", "--timeout-min", "0.5")
        self.assertIn("here-q", watched.stdout, watched.stderr)
        record = json.loads((meta / "assignment.json").read_text())
        self.assertEqual((record.get("failure") or {}).get("line"), "the model is overloaded", watched.stdout)

    def test_a_send_refused_there_by_its_assignment_record_exits_2_here_as_a_local_one(self) -> None:
        # #234 B3 review: the target judges the send against its own record; its refusal (argparse's exit 2) comes
        # back with the same code and message, once, in every mode, and nothing is sent or armed.
        started = self.lane("start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        first, used = self.tmp / "first.md", self.tmp / "used.md"
        self.name_result("fwd-r", first)
        sent = self.lane("send", "fwd-r", "task one", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        record = json.loads((self.peer_lanes / "fwd-r/.meta/assignment.json").read_text())
        self.assertEqual(record["result_path"], str(first))
        used.write_text("old\nRESULT: done\n")
        # A brief there whose result file is used (#234 B9: only a brief names a path; --until-file is retired).
        brief = self.peer_lanes / "fwd-r/.meta/lane.json"
        brief.write_text(json.dumps({**json.loads(brief.read_text()), "brief": str(self.tmp / "brief.md"),
                                     "brief_result": str(used)}))
        lanes = Path(self.env()["XDG_STATE_HOME"]) / "lane"
        for mode in (("--no-wait",), ("--foreground", "--timeout-min", "0.2"), ("--thread", "thread-1")):
            refused = self.lane("send", "fwd-r", "--brief", *mode)
            self.assertEqual(refused.returncode, 2, (mode, refused.stdout + refused.stderr))
            self.assertEqual(refused.stderr.count(f"{used} is already used"), 1, (mode, refused.stderr))
            self.assertIn("send --new-result", refused.stderr, mode)
            self.assertNotIn("already used", refused.stdout, mode)
            self.assertNotIn("delegated root", self.peer_log.read_text(), mode)
            self.assertFalse((lanes / "fwd-r/.meta/assignment.json").exists(), mode)  # no record here
            self.assertEqual(json.loads((self.peer_lanes / "fwd-r/.meta/assignment.json").read_text()), record, mode)

    def kept_cursor(self, here: Path) -> dict:
        """This caller's cursor kept here, in the lane's metadata directory `here`."""
        path = here / f"cursor-{self.env()['REX_BLOCK']}"
        self.assertTrue(path.is_file(), f"no cursor of this caller kept here ({path})")
        return json.loads(path.read_text())

    def sent_result(self, name: str = "fwd-r") -> Path:
        """A lane started there and sent a task with its result file; the result written after the send."""
        started = self.lane("start", name, "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        result = self.tmp / f"{name}-result.md"
        self.name_result(name, result)
        sent = self.lane("send", name, "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        time.sleep(1.1)  # a result counts once written after the send
        result.write_text("findings\nRESULT: done\n")
        return result

    def test_a_forwarded_wait_keeps_the_cursor_on_the_callers_machine(self) -> None:
        # #234 B7 (forwarding interface 2): the lane's machine owns its assignment record and writes `delivered` once
        # the outcome was handed over; this caller's cursor is kept here, beside the pointer, never there.
        result = self.sent_result()
        waited = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        self.assertIn("RESULT: done", waited.stdout)
        digest = hashlib.sha256(result.read_bytes()).hexdigest()
        meta = self.peer_lanes / "fwd-r/.meta"
        record = json.loads((meta / "assignment.json").read_text())
        self.assertEqual(record["delivered"], digest)
        self.assertEqual(sorted(path.name for path in meta.glob("cursor-*")), [])
        here = Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta"
        cursor = self.kept_cursor(here)
        self.assertEqual((cursor["send_id"], cursor["result"], cursor["sent"]),
                         (record["send_id"], digest, record["sent"]))
        closed = self.lane("close", "fwd-r")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        # Its pointer and cursors are gone; its log here stays (#234 13d: in its lane directory, as it stayed flat before).
        self.assertEqual(sorted(path.name for path in here.glob("*") if path.name != "log"), [],
                         "the closed lane's cursor stays here")

    def test_a_rearmed_forwarded_wait_is_judged_by_the_cursor_kept_here(self) -> None:
        # #234 B7: the cursor kept here travels with the next forwarded wait of this caller and is judged there: a
        # checkpoint it was given is not given again; another caller (its own cursor, none yet) still gets it.
        started = self.lane("start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        result = self.tmp / "fwd-r-result.md"
        self.name_result("fwd-r", result)
        sent = self.lane("send", "fwd-r", "go", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        time.sleep(1.1)  # a checkpoint counts once recorded after the send
        (self.peer_lanes / "fwd-r/.meta").mkdir(parents=True, exist_ok=True)
        with (self.peer_lanes / "fwd-r/.meta/checkpoints").open("a") as log:
            log.write(json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "pane": "p", "kind": "summary",
                                  "text": "halfway there"}) + "\n")
        wait = ("wait", "fwd-r", "--foreground", "--timeout-min", "0.1")
        first = self.lane(*wait, FAKE_AGENT_MODE="working")
        self.assertEqual(first.returncode, 4, first.stdout + first.stderr)
        self.assertIn("halfway there", first.stdout)
        here = Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta"
        cursor = self.kept_cursor(here)
        self.assertEqual(cursor["kind"], "checkpoint")
        again = self.lane(*wait, FAKE_AGENT_MODE="working")
        self.assertNotIn("halfway there", again.stdout, again.stdout + again.stderr)
        other = self.lane(*wait, "--as", "reviewer", REX_BLOCK="", FAKE_AGENT_MODE="working")
        self.assertEqual(other.returncode, 4, other.stdout + other.stderr)
        self.assertIn("halfway there", other.stdout)
        self.assertTrue((here / "cursor-reviewer").is_file())

    def test_a_forwarded_watch_keeps_the_cursor_here_and_the_record_there(self) -> None:
        # #234 B7: a watch forwarded there (its own group) judges by the record there and this caller's cursor, as a
        # wait does: `delivered` there, the cursor here.
        result = self.sent_result()
        watched = self.lane("watch", "fwd-r", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(watched.returncode, 0, watched.stdout + watched.stderr)
        self.assertIn("RESULT: done", watched.stdout)
        digest = hashlib.sha256(result.read_bytes()).hexdigest()
        record = json.loads((self.peer_lanes / "fwd-r/.meta/assignment.json").read_text())
        self.assertEqual(record["delivered"], digest)
        self.assertEqual(sorted((self.peer_lanes / "fwd-r/.meta").glob("cursor-*")), [])
        here = Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta"
        cursor = self.kept_cursor(here)
        self.assertEqual((cursor["send_id"], cursor["result"]), (record["send_id"], digest))

    def test_a_forwarded_wait_writes_the_failure_in_the_record_there(self) -> None:
        # #234 B7: a failed outcome a forwarded wait handed over is written to the lane's record there (its `failure`,
        # which `status` there reads), never to this machine; the cursor of it stays here.
        started = self.lane("start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", str(self.cwd))
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        failed = self.lane("send", "fwd-r", "error:the model is overloaded", "--no-wait")
        self.assertEqual(failed.returncode, 0, failed.stdout + failed.stderr)
        waited = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.5")
        self.assertIn("the model is overloaded", waited.stdout, waited.stdout + waited.stderr)
        meta = self.peer_lanes / "fwd-r/.meta"
        record = json.loads((meta / "assignment.json").read_text())
        self.assertEqual((record.get("failure") or {}).get("line"), "the model is overloaded", waited.stdout)
        self.assertEqual(sorted(meta.glob("cursor-*")), [])
        here = Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta"
        self.assertFalse((here / "assignment.json").exists())
        self.assertEqual(self.kept_cursor(here)["send_id"], record["send_id"])

    def test_a_forwarded_wait_names_its_caller_by_as_never_by_a_pane_variable_there(self) -> None:
        # #234 B7 review: a forwarded wait's caller there is the --as this machine sent, even when the process there
        # holds a pane variable of that machine's (it would name another caller, whose cursor this one never keeps).
        self.sent_result()
        wrap_executable(self.bin, "zsh", "zsh-unleaked", LEAKY_ZSH)
        waited = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.5",
                           FAKE_PEER_REX_BLOCK="block:99-there")
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        self.assertIn("RESULT: done", waited.stdout)
        here = Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta"
        record = json.loads((self.peer_lanes / "fwd-r/.meta/assignment.json").read_text())
        self.assertEqual(self.kept_cursor(here)["send_id"], record["send_id"])
        self.assertFalse((here / "cursor-block:99-there").exists())

    def test_a_rearm_after_a_killed_ssh_connection_returns_the_result(self) -> None:
        # #234 B7: the connection drops after the lane's machine handed the outcome over (its record says delivered):
        # the outcome never reached here, so this caller's cursor never moved, and the re-armed wait returns the result
        # again (marked as given before): a duplicate at worst, never a loss.
        result = self.sent_result()
        wrap_executable(self.bin, "ssh", "ssh-uncut", CUT_SSH)
        cut = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.5",
                        FAKE_SSH_CUT="1")
        self.assertEqual(cut.returncode, 1, cut.stdout + cut.stderr)
        self.assertNotIn("RESULT: done", cut.stdout)
        self.assertIn("lane wait fwd-r on box2:", cut.stdout + cut.stderr)
        digest = hashlib.sha256(result.read_bytes()).hexdigest()
        record = json.loads((self.peer_lanes / "fwd-r/.meta/assignment.json").read_text())
        self.assertEqual(record["delivered"], digest)
        here = Path(self.env()["XDG_STATE_HOME"]) / "lane/fwd-r/.meta"
        self.assertEqual(sorted(here.glob("cursor-*")) if here.exists() else [], [])
        again = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.5")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        self.assertIn("RESULT: done", again.stdout)
        self.assertIn("already delivered before", again.stdout)
        cursor = self.kept_cursor(here)
        self.assertEqual((cursor["send_id"], cursor["result"]), (record["send_id"], digest))
        # Exactly once: the next wait of this caller carries the cursor that re-arm kept here and is silent on the
        # result (the target judges it by the cursor alone).
        third = self.lane("wait", "fwd-r", "--foreground", "--timeout-min", "0.05",
                          FAKE_AGENT_MODE="working")
        self.assertNotIn("RESULT: done", third.stdout, third.stdout + third.stderr)
        self.assertIn("timed out", third.stdout, third.stdout + third.stderr)

    def env(self, **extra: str) -> dict[str, str]:
        return merged(super().env(**constants({"mux_lane.forwarding.MACHINE_LABEL": "mac"})), extra)


if __name__ == "__main__":
    unittest.main()
