#!/usr/bin/env python3
"""`lane` on a Rex host (`lane start --machine box2`): its block there, its records and waits over SSH, a host that is down."""
from __future__ import annotations

import json
import os
import signal
import subprocess
import sys
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
from test_herdr_lane_close import detached_sleep, write_job  # noqa: E402
from test_lane_rex import HERDR_LANE, LANE, LaneRexTestCase, ROOT, RUNNER, SESSION  # noqa: E402


# ssh <options> <target> <command> and zsh -lc <command>: run the command here, as the host (its state directory,
# FAKE_ON_PEER), or fail as an unreachable host; FAKE_PEER_OLD answers `version` as a herdr-lane that predates
# Rex mirrors, FAKE_PEER_RECORD_FAILS refuses the mirror record.
FAKE_SSH = r"""#!/bin/sh
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_SSH_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box2.lan port 22: Connection refused" >&2; exit 255; fi
exec sh -c "$last"
"""
FAKE_ZSH = r"""#!/bin/sh
[ "$1" = "-lc" ] || exit 2
command="$2"
if [ -n "$FAKE_REMOTE_PROTOCOL" ]; then echo "{\"error\": \"protocol\", \"protocol\": $FAKE_REMOTE_PROTOCOL}"; exit 0; fi
if [ -n "$FAKE_OLD" ]; then case "$command" in *"remote lanes"*)
  echo "herdr-lane remote: error: argument op: invalid choice" >&2; exit 2 ;; esac; fi
case "$command" in
  *"remote seen"*)
    if [ -n "$FAKE_SLOW_SEEN" ]; then
      python3 -c 'import json, os, pathlib, time
sent = json.loads((pathlib.Path(os.environ["FAKE_COORD_LANES"]) / "lane-r.sent").read_text())
pathlib.Path(os.environ["FAKE_SEEN_PROBE"]).write_text(json.dumps({"delivered": bool(sent.get("delivered"))}))
time.sleep(float(os.environ["FAKE_SLOW_SEEN"]))'
    fi ;;
esac
export XDG_STATE_HOME="$FAKE_PEER_XDG" FAKE_ON_PEER=1
case "$command" in
  *"remote preflight"*) if [ -n "$FAKE_PEER_OLD" ]; then  # an older preflight: no version fields
    sh -c "$command" | python3 -c 'import json, sys
answer = json.loads(sys.stdin.read().splitlines()[-1])
for key in ("protocol", "guarded_close", "guarded_close_session", "rex_mirror", "heavy", "herdr"): answer.pop(key, None)
print(json.dumps(answer))'; exit 0; fi
    # A host synced before its lane runner refused a lane without its exec-time guard: no guard_checked.
    if [ -n "$FAKE_PEER_UNCHECKED" ]; then sh -c "$command" | python3 -c 'import json, sys
answer = json.loads(sys.stdin.read().splitlines()[-1])
answer["rex"].pop("guard_checked", None)
print(json.dumps(answer))'; exit 0; fi ;;
  *"remote version"*) if [ -n "$FAKE_PEER_OLD" ]; then
    echo '{"protocol":5,"guarded_close":true,"guarded_close_session":true}'; exit 0; fi ;;
  *"remote record"*) if [ -n "$FAKE_PEER_RECORD_FAILS" ]; then
    echo '{"ok":false,"error":"peer lane name is busy"}'; exit 0; fi ;;
esac
exec sh -c "$command"
"""


class RemoteLaneRexTest(LaneRexTestCase):
    """A lane on the Rex host box2: its block there (rex -S), its records and waits over SSH."""

    def setUp(self) -> None:
        super().setUp()
        for name, body in (("ssh", FAKE_SSH), ("zsh", FAKE_ZSH),
                           ("herdr-lane", f'#!/bin/sh\nexec "{sys.executable}" "{HERDR_LANE}" "$@"\n')):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        self.peer_home = self.tmp / "peer-state"
        self.peer_lanes = self.peer_home / "herdr-lane"
        self.peer_dir = self.tmp / "peer"
        self.peer_dir.mkdir()
        self.peer_state = self.tmp / "rex-peer-state.json"
        self.peer_log = self.tmp / "rex-peer-calls.jsonl"
        self.peer_log.touch()
        self.ssh_log = self.tmp / "ssh-calls.log"
        self.peer_state.write_text(json.dumps({"session": None, "sessions": [], "prefix": "p", "serial": 0,
                                               "windows": [], "pids": [], "dir": str(self.peer_dir),
                                               "log": str(self.peer_log), "blocks": {}}))

    def kill_spawned(self) -> None:
        super().kill_spawned()
        if self.peer_state.exists():
            for pid in json.loads(self.peer_state.read_text()).get("pids", []):
                try:
                    os.killpg(pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    def env(self, **extra: str) -> dict[str, str]:
        return super().env(**{"FAKE_REX_PEER_STATE": str(self.peer_state), "FAKE_PEER_XDG": str(self.peer_home),
                              "FAKE_SSH_LOG": str(self.ssh_log), **extra})

    def peer(self) -> dict:
        return json.loads(self.peer_state.read_text())

    def peer_calls(self) -> list[list[str]]:
        return [json.loads(line) for line in self.peer_log.read_text().splitlines()]

    def remote_start(self, name: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.lane("start", name, "--kind", "claude", "--cwd", str(self.cwd), "--machine", "box2",
                         FAKE_AGENT_MODE="idle", **env)

    def mirror(self, name: str) -> dict:
        return json.loads((self.peer_lanes / f"{name}.mirror").read_text())

    def test_start_send_wait_read_and_close_on_the_host(self) -> None:
        done = self.remote_start("lane-r")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("on box2", done.stdout)
        record = self.record("lane-r")
        block = record["pane_id"]
        # The host's runner sets up the exec-time guard from the guard installed beside it there.
        seen = self.agent_env_in(self.peer_dir, block)
        self.assertEqual(seen["PATH"].split(os.pathsep)[0], seen["LOOMATIC_LANE_SHIMS"])
        self.assertEqual(seen["former_lane_keys"], [])
        self.assertTrue(seen["LOOMATIC_LANE_SHIMS"].endswith("mux/lib/mux_lane/shims"), seen["LOOMATIC_LANE_SHIMS"])
        self.assertIn("hook.loomatic-lane-guard.command", seen["git_config"].values())
        self.assertEqual((record["machine"], record["target"], record["backend"]), ("box2", "me@box2.lan", "rex"))
        self.assertNotIn("session", record)  # no Herdr session route
        self.assertTrue(block.startswith("block:p"), block)
        # The block is the host's: nothing was created on this machine's Rex server.
        self.assertFalse([call for call in self.calls() if call[:1] in (["new"], ["window"])], self.calls())
        peer = self.peer()
        self.assertEqual(peer["blocks"][block]["label"], "lane-r")
        self.assertEqual(peer["sessions"], [{"session_id": record["workspace_id"], "label": "test"}])
        new = next(call for call in self.peer_calls() if call[:1] == ["new"])
        self.assertEqual(new[1:4], ["test", "--window", "lane-r"])  # the coordinator's session name, created there
        runner = new[new.index("--") + 1:]
        self.assertEqual(runner[:3], [sys.executable, "-B", str(RUNNER)])  # the host's Python and runner
        self.assertEqual(runner[3:8], ["lane-r", "--generation", record["generation"], "--cwd", str(self.cwd.resolve())])
        self.assertEqual(runner[9], str(self.bin / "claude"))  # the harness the host's preflight found
        # The host's state directory (where its herdr-lane wrote the mirror), never this machine's.
        self.assertEqual([word for word in new if word.startswith("XDG_STATE_HOME=")],
                         [f"XDG_STATE_HOME={self.peer_home}"])
        mirror = self.mirror("lane-r")
        self.assertEqual((mirror["pane_id"], mirror["generation"], mirror["backend"], mirror["machine"]),
                         (block, record["generation"], "rex", "box2"))
        seen = self.agent_env_in(self.peer_dir, block)
        self.assertEqual((seen["LOOMATIC_LANE"], seen["LOOMATIC_LANE_GENERATION"]), ("lane-r", record["generation"]))
        # A second lane reuses the host's session.
        again = self.remote_start("lane-s")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        window = next(call for call in self.peer_calls() if call[:2] == ["window", "new"])
        self.assertEqual(window[window.index("-s") + 1], record["workspace_id"])
        # send (paste and Enter through -S), then the wait runs on the host over SSH.
        result = self.tmp / "result.md"
        agent_ready, release_agent = self.tmp / "agent-ready", self.tmp / "release-agent"
        sent = self.lane("send", "lane-r", f"hold:{agent_ready}:{release_agent}:{result}:RESULT: done",
                         "--until-file", str(result), "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        # A Rex lane on a Rex host is a Rex lane in every outcome line, as one here (test_rex_paths_name_lane...).
        self.assertIn("Rex lane lane-r: sent (--no-wait).", sent.stdout)
        self.assertTrue(self.wait_until(agent_ready.exists), "the remote fake agent accepted the held task")
        waiter = subprocess.Popen([sys.executable, str(LANE), "wait", "lane-r", "--until-file", str(result),
                                    "--timeout-min", "1"], env=self.env(), text=True, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, start_new_session=True)
        self.addCleanup(hygiene.end_group, waiter)
        watch = "herdr-lane remote watch --protocol 5 --lane lane-r"
        self.assertTrue(self.wait_until(lambda: self.ssh_log.exists() and watch in self.ssh_log.read_text()),
                        "the remote wait started its SSH watch")
        release_agent.write_text("continue")
        out, err = waiter.communicate(timeout=30)
        self.assertEqual(waiter.returncode, 0, out + err)
        self.assertIn("RESULT: done", out)
        self.assertTrue(out.startswith("Rex lane lane-r: "), out)
        paste = next(call for call in self.peer_calls() if call[:3] == ["api", "call", "block.event"])
        self.assertEqual(json.loads(paste[3])["block_id"], block)
        ssh = self.ssh_log.read_text()
        self.assertIn("herdr-lane remote watch --protocol 5 --lane lane-r", ssh)
        self.assertIn("herdr-lane remote record --protocol 5 --lane lane-r", ssh)
        # read: the host's screen, through its herdr-lane (its Rex server, by the mirror's backend).
        read = self.lane("read", "lane-r")
        self.assertEqual(read.returncode, 0, read.stdout + read.stderr)
        self.assertIn("fake agent ready", read.stdout)
        self.assertIn("herdr-lane remote read --protocol 5 --lane lane-r", self.ssh_log.read_text())
        # close: the guarded close there closes the block, removes the mirror and leaves release evidence.
        closed = self.lane("close", "lane-r")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("closed and released", closed.stdout)
        for done in (sent, read, closed):
            self.assertNotRegex(done.stdout + done.stderr, r"Herdr lane|Herdr watch|(?<![\w/.-])herdr-lane(?![\w/-])")
        self.assertNotIn(block, self.peer()["blocks"])
        self.assertFalse((self.peer_lanes / "lane-r.mirror").exists())
        evidence = json.loads((self.peer_lanes / "lane-r.released").read_text())
        self.assertEqual((evidence["generation"], evidence["pane_id"], evidence["mirror"]),
                         (record["generation"], block, True))
        self.assertFalse((self.lanes / "lane-r.lane").exists())

    def test_an_agy_lane_on_the_host_is_trusted_by_the_rule_and_its_saved_trust_forgotten_there(self) -> None:
        # agy's trust on a peer: the origin is read there, the mirror notes what agy there did not trust, and the
        # guarded close there forgets what agy saved.
        subprocess.run(["git", "init", "-q", str(self.cwd)], check=True)
        subprocess.run(["git", "-C", str(self.cwd), "remote", "add", "origin", "git@github.com:o/r.git"], check=True)
        checkout = self.tmp / "trusted"
        subprocess.run(["git", "init", "-q", str(checkout)], check=True)
        subprocess.run(["git", "-C", str(checkout), "remote", "add", "origin", "https://github.com/o/r"], check=True)
        config = self.tmp / "claude"
        config.mkdir()
        (config / ".claude.json").write_text(json.dumps({"projects": {str(checkout): {"hasTrustDialogAccepted": True}}}))
        settings = self.home / ".gemini/antigravity-cli/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"trustedWorkspaces": ["/elsewhere"], "other": 1}))
        done = self.lane("start", "lane-g", "--kind", "agy", "--cwd", str(self.cwd), "--machine", "box2",
                         FAKE_AGENT_MODE="agy-trust", FAKE_AGY_IGNORE_SETTINGS="1", CLAUDE_CONFIG_DIR=str(config))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("agy workspace trusted for this session only", done.stdout)
        self.assertIn("workspace trust accepted", done.stdout)
        real = os.path.realpath(self.cwd)
        self.assertNotIn("agy_untrusted", self.record("lane-g"))
        self.assertEqual(self.mirror("lane-g")["agy_untrusted"], [real])
        argv = self.agent_env_in(self.peer_dir, self.record("lane-g")["pane_id"])["argv"]
        self.assertEqual(json.loads(argv[argv.index("--settings") + 1]),
                         {"agentMode": "", "trustedWorkspaces": [real]})
        self.assertIn(real, json.loads(settings.read_text())["trustedWorkspaces"])
        closed = self.lane("close", "lane-g")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"agy no longer trusts {real}", closed.stdout)
        self.assertEqual(json.loads(settings.read_text()), {"trustedWorkspaces": ["/elsewhere"], "other": 1})

    def test_a_role_start_on_the_host_takes_the_fallback_its_login_check_there_calls_for(self) -> None:
        """`start --role` on a Rex host: the primary's login check runs there and answers logged out, the
        fallback gets its own preflight there, and the host's runner runs the fallback's harness."""
        (self.home / ".config/mux").mkdir(parents=True)
        (self.home / ".config/mux/routing.toml").write_text(
            '[roles.review]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n\n'
            '[roles.review.fallback]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n')
        (self.bin / "pi").write_text('#!/bin/sh\necho \'{"status": "not_ready"}\'\nexit 1\n')  # its auth check
        done = self.lane("start", "lane-f", "--role", "review", "--cwd", str(self.cwd), "--machine", "box2",
                         FAKE_AGENT_MODE="idle")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> agy / gemini-4-neon-high: "
                      "login check failed: box2: pi is not logged in", done.stdout)
        self.assertIn("login ok (agy) on box2", done.stdout)
        preflights = [line for line in self.ssh_log.read_text().splitlines() if "remote preflight" in line]
        self.assertEqual(len(preflights), 2, preflights)
        self.assertIn("--kind pi --model google-ai-ultra/gemini-4-neon", preflights[0])
        self.assertIn("--kind agy --model gemini-4-neon-high", preflights[1])
        record = self.record("lane-f")
        self.assertEqual((record["kind"], record["machine"], record["fallback"]["primary"]["kind"]),
                         ("agy", "box2", "pi"))
        new = next(call for call in self.peer_calls() if call[:1] == ["new"])
        runner = new[new.index("--") + 1:]
        self.assertEqual(runner[9], str(self.bin / "agy"))  # the harness the fallback's preflight found there

    def test_a_codex_lane_on_the_host_is_trusted_by_the_rule_and_its_saved_trust_forgotten_there(self) -> None:
        # Codex's trust on a peer, as for agy: the session override from the origin read there, the mirror notes
        # what Codex there had no entry for, and the guarded close there forgets what Codex saved ("trust" note).
        subprocess.run(["git", "init", "-q", str(self.cwd)], check=True)
        subprocess.run(["git", "-C", str(self.cwd), "remote", "add", "origin", "git@github.com:o/r.git"], check=True)
        checkout = self.tmp / "trusted"
        subprocess.run(["git", "init", "-q", str(checkout)], check=True)
        subprocess.run(["git", "-C", str(checkout), "remote", "add", "origin", "https://github.com/o/r"], check=True)
        config = self.tmp / "claude"
        config.mkdir()
        (config / ".claude.json").write_text(json.dumps({"projects": {str(checkout): {"hasTrustDialogAccepted": True}}}))
        codex = self.home / ".codex/config.toml"
        codex.parent.mkdir(parents=True)
        before = 'model = "m"\n\n[projects."/elsewhere"]\ntrust_level = "trusted"\n'
        codex.write_text(before)
        done = self.lane("start", "lane-c", "--kind", "codex", "--cwd", str(self.cwd), "--machine", "box2",
                         FAKE_AGENT_MODE="codex-folder", FAKE_CODEX_IGNORE_OVERRIDE="1", CLAUDE_CONFIG_DIR=str(config))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("Codex folder trusted for this session only", done.stdout)
        self.assertIn("workspace trust accepted", done.stdout)
        real = os.path.realpath(self.cwd)
        self.assertNotIn("codex_untrusted", self.record("lane-c"))
        self.assertEqual(self.mirror("lane-c")["codex_untrusted"], [real])
        argv = self.agent_env_in(self.peer_dir, self.record("lane-c")["pane_id"])["argv"]
        self.assertIn(json.dumps(real) + '={trust_level="trusted"}', argv[argv.index("-c") + 1])
        self.assertIn(f'[projects."{real}"]', codex.read_text())
        closed = self.lane("close", "lane-c")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn(f"Codex no longer trusts {real}", closed.stdout)
        self.assertEqual(codex.read_text(), before)

    def test_a_codex_lane_on_the_host_is_suspended_by_the_session_its_hook_wrote_there(self) -> None:
        # Its lane session hook wrote <lane>.session on the host: suspend asks the host's herdr-lane for it
        # (`remote session`, against the mirror's generation and kind), as Herdr reads agent_session there.
        done = self.lane("start", "lane-c", "--kind", "codex", "--cwd", str(self.cwd), "--machine", "box2",
                         FAKE_AGENT_MODE="idle")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        none = self.lane("suspend", "lane-c", "--skip-unresumable")  # its coordinator (the caller) has no resume record
        self.assertEqual(none.returncode, 1, none.stdout + none.stderr)
        self.assertIn("its lane session hook recorded no session", none.stderr)
        generation = self.mirror("lane-c")["generation"]
        session = "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
        (self.peer_lanes / "lane-c.session").write_text(json.dumps(
            {"harness": "codex", "session": session, "generation": generation, "cwd": str(self.cwd)}))
        # another start's file: never taken
        (self.peer_lanes / "lane-c.session").write_text(json.dumps(
            {"harness": "codex", "session": "other", "generation": "other-start", "cwd": str(self.cwd)}))
        stale = self.lane("suspend", "lane-c", "--skip-unresumable")
        self.assertIn("its lane session hook recorded no session", stale.stderr)
        (self.peer_lanes / "lane-c.session").write_text(json.dumps(
            {"harness": "codex", "session": session, "generation": generation, "cwd": str(self.cwd)}))
        dry = self.lane("suspend", "lane-c", "--skip-unresumable")
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertIn("would suspend lane lane-c: codex", dry.stdout)
        self.assertNotIn(session, dry.stdout + dry.stderr)  # session IDs stay in the records
        self.assertTrue(any("herdr-lane remote session --protocol 5 --lane lane-c" in line
                            for line in self.ssh_log.read_text().splitlines()), self.ssh_log.read_text())

    def agent_env_in(self, directory: Path, block: str) -> dict:
        path = directory / f"{block}.env"
        deadline = time.monotonic() + 10
        while not path.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        return json.loads(path.read_text())

    def test_close_handles_the_lanes_jobs_on_the_host(self) -> None:
        # As test_herdr_lane_machines.py checks a lane on a Herdr machine: its Rex mux-jobs there refuse the close,
        # --stop-jobs stops them there, the finished ones are removed or moved into its directory there.
        done = self.remote_start("lane-j")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        block = self.record("lane-j")["pane_id"]
        pid = detached_sleep()
        self.addCleanup(self.kill_group, pid)
        write_job(self.peer_home, "build", "lane-j", "running", backend="rex", pid=pid, summary="pnpm test")
        write_job(self.peer_home, "ok", "lane-j", "done", backend="rex")
        write_job(self.peer_home, "lint", "lane-j", "failed", backend="rex", log=b"boom\n")
        refused = self.lane("close", "lane-j")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("lane-j: refused: it still owns 1 running mux-job: build (running ", refused.stdout)
        self.assertIn(block, self.peer()["blocks"])
        self.assertTrue((self.peer_lanes / "lane-j.mirror").exists())
        self.assertTrue((self.lanes / "lane-j.lane").exists())
        os.kill(pid, 0)
        closed = self.lane("close", "lane-j", "--stop-jobs", MUX_JOB_STOP_S="2")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("stopped 1 running mux-job (build)", closed.stdout)
        self.assertIn("mux-jobs: removed 1 done (ok); moved ", closed.stdout)
        self.assertTrue(self.wait_until(lambda: not self.alive(pid)), "the job's group outlived --stop-jobs")
        jobs = self.peer_lanes / "lane-j/jobs"  # there, in the lane's directory on the host
        self.assertIn(f"lint (failed) to {jobs / 'lint'}", closed.stdout)
        self.assertEqual((jobs / "lint/lint.log").read_bytes(), b"boom\n")
        self.assertTrue((jobs / "build/build.json").exists())
        self.assertFalse((self.peer_home / "mux-job/rex/ok.json").exists())
        self.assertFalse((self.lanes / "lane-j/jobs").exists())  # nothing here
        self.assertNotIn(block, self.peer()["blocks"])
        self.assertFalse((self.peer_lanes / "lane-j.mirror").exists())

    @staticmethod
    def kill_group(pid: int) -> None:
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
        except PermissionError:
            return True
        return True

    def test_refusals_name_the_host_and_change_nothing(self) -> None:
        unknown = self.lane("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd), "--machine", "nowhere")
        self.assertNotEqual(unknown.returncode, 0)
        self.assertIn("no Rex host 'nowhere' (rex hosts)", unknown.stderr)
        tailnet = self.remote_start("lane-x", FAKE_REX_HOSTS=json.dumps(
            [{"label": "box2", "endpoints": ["box2.tail1234.ts.net"]}]))
        self.assertIn("has no usable ssh:// endpoint (box2.tail1234.ts.net)", tailnet.stderr)
        old = self.remote_start("lane-x", FAKE_PEER_OLD="1")
        self.assertIn("box2: its lane engine predates lanes on Rex hosts", old.stderr)
        # A runner that predates the fail-closed exec-time guard would start the harness without it (fail closed).
        unchecked = self.remote_start("lane-x", FAKE_PEER_UNCHECKED="1")
        self.assertIn("box2: its lane runner predates the fail-closed exec-time guard", unchecked.stderr)
        self.assertIn("sync that machine", unchecked.stderr)
        missing = self.lane("start", "lane-x", "--kind", "claude", "--cwd", "/no/such/dir", "--machine", "box2")
        self.assertIn("box2: /no/such/dir is not a directory on this machine", missing.stderr)
        down = self.remote_start("lane-x", FAKE_SSH_DOWN="1")
        self.assertNotEqual(down.returncode, 0)
        self.assertIn("not reachable over SSH", down.stderr)
        # LANE_REMOTE_TOOL: the words that run herdr-lane there (a checkout under test on the host).
        tool = self.remote_start("lane-x", FAKE_PEER_OLD="1", LANE_REMOTE_TOOL="env LANE_PROBE=1 herdr-lane")
        self.assertIn("env LANE_PROBE=1 herdr-lane remote preflight --protocol 5", self.ssh_log.read_text())
        for result in (unknown, tailnet, old, unchecked, missing, down, tool):
            self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.peer()["blocks"], {})
        self.assertFalse((self.lanes / "lane-x.lane").exists())

    def test_a_refused_mirror_record_closes_the_block_on_the_host(self) -> None:
        done = self.remote_start("lane-m", FAKE_PEER_RECORD_FAILS="1")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("lane-m: cannot record its mirror on box2: peer lane name is busy", done.stderr)
        self.assertEqual(self.peer()["blocks"], {})  # rolled back there
        self.assertTrue(any(call[:2] == ["block", "close"] for call in self.peer_calls()))
        self.assertFalse((self.lanes / "lane-m.lane").exists())
        self.assertFalse((self.peer_lanes / "lane-m.mirror").exists())

    def test_the_hosts_load_check_reads_the_pinned_report_not_this_machines_load(self) -> None:
        # The fake host runs on this machine: its preflight must answer the test's fixed herdr-heavy report, never
        # os.getloadavg(), or a busy gate machine refuses every remote start. Figures no real machine reports.
        self.heavy.write_text("import json\nprint(json.dumps({'load': [97.5], 'cores': 3, 'lane_budget': 6, "
                              "'slots': [], 'max': 2}))\n")
        refused = self.remote_start("lane-h")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("box2 is busy: load 97.5 is above 3 cores", refused.stderr)
        self.assertEqual(self.peer()["blocks"], {})  # refused before anything was opened there
        self.assertFalse((self.lanes / "lane-h.lane").exists())
        self.heavy.write_text("import json\nprint(json.dumps({'load': [0.3], 'cores': 3, 'lane_budget': 6, "
                              "'slots': [], 'max': 2}))\n")
        started = self.remote_start("lane-h")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertIn("load on box2: 0.3 on 3 cores", started.stdout)

    def test_a_host_down_or_unreachable_is_bounded_and_keeps_the_lane(self) -> None:
        started = self.remote_start("lane-d")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        block = self.record("lane-d")["pane_id"]
        sent = self.lane("send", "lane-d", "hello", "--no-wait", FAKE_REX_HOST_DOWN="1")
        self.assertNotEqual(sent.returncode, 0)
        self.assertIn("rex_host_unreachable", sent.stdout + sent.stderr)
        self.assertNotIn("hello", (self.peer_dir / f"{block}.in").read_text())  # nothing was sent
        waited = self.lane("wait", "lane-d", "--foreground", "--timeout-min", "0.05", FAKE_SSH_DOWN="1")
        self.assertIn("not reachable over SSH", waited.stdout + waited.stderr)
        self.assertIn("check box2 (rex -S box2 whoami)", waited.stdout)  # the host's own check, never Herdr's
        rows = json.loads(self.lane("status", "--json", FAKE_REX_HOST_DOWN="1").stdout)
        self.assertEqual(rows[0]["state"], "unknown: box2 not reachable (rex -S box2 whoami)")
        closed = self.lane("close", "lane-d", FAKE_SSH_DOWN="1")
        self.assertNotEqual(closed.returncode, 0)
        self.assertTrue((self.lanes / "lane-d.lane").exists(), "an unconfirmed close released the record")
        self.assertIn(block, self.peer()["blocks"])
        closed = self.lane("close", "lane-d")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn(block, self.peer()["blocks"])

    def test_the_runner_takes_a_mirror_and_refuses_another_directory(self) -> None:
        marker = self.tmp / "ran"
        self.peer_lanes.mkdir(parents=True)
        (self.peer_lanes / "lane-q.mirror").write_text(json.dumps({"pane_id": "block:p9", "generation": "g1"}))
        # The lane's marker, as `lane start` sets it: without it the runner starts nothing (fail closed).
        env = self.env(XDG_STATE_HOME=str(self.peer_home), LANE_START_READY_S="2", REX_BLOCK="block:p9",
                       LOOMATIC_LANE="lane-q", LOOMATIC_LANE_ALLOW="")
        wrong = subprocess.run([sys.executable, str(RUNNER), "lane-q", "--generation", "g1", "--cwd", str(self.cwd),
                                "--", "touch", str(marker)], env=env, cwd=str(self.tmp), capture_output=True, text=True,
                               timeout=30)
        self.assertEqual(wrong.returncode, 1)
        self.assertIn("not the lane's", wrong.stderr)
        self.assertFalse(marker.exists())
        ran = subprocess.Popen([sys.executable, str(RUNNER), "lane-q", "--generation", "g1", "--cwd", str(self.cwd),
                                "--", "touch", str(marker)], env=env, cwd=str(self.cwd), stdout=subprocess.DEVNULL,
                               stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            deadline = time.monotonic() + 10
            while not marker.exists() and time.monotonic() < deadline:
                time.sleep(0.05)
            self.assertTrue(marker.exists(), "the runner did not take the mirror as its record")
        finally:
            os.killpg(ran.pid, signal.SIGKILL)
            ran.wait()

    def test_a_rex_mirror_never_matches_a_herdr_release(self) -> None:
        self.peer_lanes.mkdir(parents=True)
        mirror = {"pane_id": "block:p1", "generation": "g2", "backend": "rex", "machine": "box2", "lane": "lane-h"}
        (self.peer_lanes / "lane-h.mirror").write_text(json.dumps(mirror))
        env = self.env(XDG_STATE_HOME=str(self.peer_home), FAKE_ON_PEER="1")

        def release(spec: dict) -> dict:
            out = subprocess.run([sys.executable, str(HERDR_LANE), "remote", "release", "--protocol", "5", "--lane",
                                  "lane-h", "--pane", "block:p1", "--data", json.dumps(spec)], env=env,
                                 capture_output=True, text=True, timeout=60)
            return json.loads(out.stdout)
        self.assertEqual(release({"generation": "g2", "session": "default"})["released"], False)
        self.assertTrue((self.peer_lanes / "lane-h.mirror").exists())
        self.assertEqual(release({"generation": "g2", "backend": "rex"})["released"], True)
        version = subprocess.run([sys.executable, str(HERDR_LANE), "remote", "version", "--protocol", "5"], env=env,
                                 capture_output=True, text=True, timeout=30)
        self.assertIs(json.loads(version.stdout)["rex_mirror"], True)

    def test_remote_host_route_cross_session_and_moved_block(self) -> None:
        done = self.remote_start("lane-rm", REX_SESSION=SESSION)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        record = self.record("lane-rm")
        block = record["pane_id"]
        old_session = record["workspace_id"]
        new_session = "session:p99"
        # Move the lane's block to another session on the remote host box2.
        with self.edit_state(self.peer_state) as peer:
            peer["sessions"].append({"session_id": new_session, "label": "moved"})
            peer["blocks"][block]["session"] = new_session
        before = len(self.peer_calls())
        result = self.tmp / "remote-moved.md"
        sent = self.lane("send", "lane-rm", f"work:0.2:{result}:RESULT: done", "--until-file", str(result),
                         "--timeout-min", "1", REX_SESSION=SESSION)
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        self.assertIn("RESULT: done", sent.stdout)
        calls = self.peer_calls()[before:]
        pastes = [i for i, call in enumerate(calls) if call[:3] == ["api", "call", "block.event"]]
        self.assertEqual(len(pastes), 2, calls)
        self.assertEqual(json.loads(calls[pastes[0]][3])["session_id"], old_session)
        self.assertEqual(json.loads(calls[pastes[1]][3])["session_id"], new_session)
        self.assertIn(["block", "inspect", block, "--json"], calls[pastes[0] + 1:pastes[1]])
        closed = self.lane("close", "lane-rm", REX_SESSION=SESSION)
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn(block, self.peer()["blocks"])

    def test_a_remote_lanes_own_checkpoint_is_recorded_on_the_host_and_wakes_the_wait_and_watch_here(self) -> None:
        # On the host only the mirror record names the lane's block (its start record is here).
        done = self.remote_start("lane-c")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        block = self.record("lane-c")["pane_id"]
        sent = self.lane("send", "lane-c", "hello", "--no-wait")  # the baseline: checkpoints after it count
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        on_host = {"XDG_STATE_HOME": str(self.peer_home), "FAKE_ON_PEER": "1", "REX_BLOCK": block,
                   "LOOMATIC_LANE": "lane-c", "CLAUDE_CODE_SESSION_ID": "lane-session", "MUX_NOTICE_TTY": "none"}
        for tool, text in ((HERDR_LANE, "which port, 8080 or 9090?"), (LANE, "8080 is taken: using 9090")):
            noted = self.lane("checkpoint", text, tool=tool, **on_host)
            self.assertEqual(noted.returncode, 0, noted.stdout + noted.stderr)
            self.assertIn(f"checkpoint recorded for lane lane-c in {self.peer_lanes / 'lane-c.checkpoints'}", noted.stdout)
            if tool == HERDR_LANE:
                waited = self.lane("wait", "lane-c", "--foreground", "--timeout-min", "0.3")
                self.assertEqual(waited.returncode, 4, waited.stdout + waited.stderr)
                self.assertIn("CHECKPOINT which port, 8080 or 9090?", waited.stdout)
                self.assertIn("re-arm: lane wait lane-c", waited.stdout)
        watched = self.lane("watch", "lane-c", "--foreground", "--timeout-min", "0.3",
                            HERDR_LANE_WATCH_REMOTE_POLL_S="0.2", HERDR_LANE_WATCH_POLL_S="0.1")
        self.assertEqual(watched.returncode, 4, watched.stdout + watched.stderr)
        self.assertIn("8080 is taken: using 9090", watched.stdout)
        self.assertNotIn("which port", watched.stdout)  # told once by the wait
        self.assertFalse((self.lanes / "lane-c.checkpoints").exists())  # the log stays on the host

    def test_rex_remote_delivery_order_kill_before_print_slow_seen_and_old_peer_refusal(self) -> None:
        # 1) Old protocol-2 peer is refused cleanly
        old = self.remote_start("lane-old", FAKE_REMOTE_PROTOCOL="2")
        self.assertNotEqual(old.returncode, 0)
        self.assertIn("speaks protocol 2, this one 5", old.stderr)
        # 2) Start remote Rex lane and verify coordinator killed between remote answer and print leaves .seen unread
        done = self.remote_start("lane-r")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        result = self.tmp / "remote-r.md"
        sent = self.lane("send", "lane-r", f"work:0.2:{result}:RESULT: done", "--until-file", str(result), "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        deadline = time.monotonic() + 10
        while not result.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertTrue(result.exists())
        kill_script = (
            "import os, signal, sys\n"
            "sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "from mux_lane import cli, ctx, sending\n"
            "ctx.LAUNCHER_BACKEND, ctx.TOOL = 'rex', 'lane'\n"
            "real_wait_message = sending.wait_message\n"
            "def kill_before_print(*a, **kw):\n"
            "    msg = real_wait_message(*a, **kw)\n"
            "    os.kill(os.getpid(), signal.SIGKILL)\n"
            "    return msg\n"
            "sending.wait_message = kill_before_print\n"
            "sys.argv = ['lane', 'wait', 'lane-r', '--foreground', '--until-file', sys.argv[2], '--timeout-min', '0.2']\n"
            "sys.exit(cli.main())\n"
        )
        killed = subprocess.run([sys.executable, "-c", kill_script, str(ROOT / "mux/lib"), str(result)],
                                env=self.env(), capture_output=True, text=True, timeout=30)
        self.assertEqual(killed.returncode, -signal.SIGKILL)
        self.assertEqual(killed.stdout, "")
        self.assertFalse((self.peer_lanes / "lane-r.seen").exists(), "result must remain unread on peer after SIGKILL")
        # 3) Slow remote('seen') does not delay local flush (delivered is already written when remote('seen') starts)
        probe = self.tmp / "rex-seen-probe.json"
        watched = self.lane("watch", "lane-r", "--foreground", "--timeout-min", "0.3",
                            FAKE_SLOW_SEEN="0.5", FAKE_COORD_LANES=str(self.lanes), FAKE_SEEN_PROBE=str(probe),
                            HERDR_LANE_WATCH_REMOTE_POLL_S="0.2", HERDR_LANE_WATCH_POLL_S="0.1", FAKE_OLD="1")
        self.assertEqual(watched.returncode, 0, watched.stdout + watched.stderr)
        self.assertIn("RESULT: done", watched.stdout)
        self.assertTrue(json.loads(probe.read_text())["delivered"])
        self.assertTrue((self.peer_lanes / "lane-r.seen").exists())
        # 4) Remote poll with delivered.state == "working" -> yields "settled" on re-arm
        gate = self.tmp / "remote-gate"
        result2 = self.tmp / "remote-r2.md"
        sent2 = self.lane("send", "lane-r", f"early:{gate}:{result2}:RESULT: done", "--until-file", str(result2),
                          "--no-wait")
        self.assertEqual(sent2.returncode, 0, sent2.stdout + sent2.stderr)
        w_early = self.lane("watch", "lane-r", "--foreground", "--timeout-min", "0.3",
                            HERDR_LANE_WATCH_REMOTE_POLL_S="0.2", HERDR_LANE_WATCH_POLL_S="0.1", FAKE_OLD="1")
        self.assertEqual(w_early.returncode, 0, w_early.stdout + w_early.stderr)
        self.assertIn("ends with 'RESULT: done' (lane working)", w_early.stdout)
        self.assertEqual(json.loads((self.lanes / "lane-r.sent").read_text())["delivered"]["state"], "working")
        self.assertEqual(self.lane("ack", "lane-r").returncode, 0)  # the coordinator has it
        gate.write_text("go")
        w_settled = self.lane("watch", "lane-r", "--foreground", "--timeout-min", "0.3",
                              HERDR_LANE_WATCH_REMOTE_POLL_S="0.2", HERDR_LANE_WATCH_POLL_S="0.1", FAKE_OLD="1")
        self.assertEqual(w_settled.returncode, 0, w_settled.stdout + w_settled.stderr)
        self.assertIn("Rex lane lane-r on box2 settled:", w_settled.stdout)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
