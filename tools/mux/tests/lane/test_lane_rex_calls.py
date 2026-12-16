#!/usr/bin/env python3
"""backend_rex's own rex calls, which run through mux_rex/client.py (`spawn`, `bounded_call`): the exact argv of
each (`--autostart=false`, a Rex host's `-S HOST --timeout=...` route), its environment (REX_BLOCK/REX_SESSION
stripped on an explicit block target), its stdio, its tracking in ctx.CURRENT, its bound and the error each failure
maps to (rex_run, rex_json and RexStream's `rex events`). A recording fake rex stands in; no live Rex is touched."""
from __future__ import annotations

import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[4]
LIB = str(ROOT / "tools/mux/lib")

# The fake rex: one JSON line per call in FAKE_REX_LOG (its argv, whether REX_BLOCK/REX_SESSION reached it, whether
# its stdin and stderr are /dev/null, whether SIGTERM is blocked in it, its pid), then what FAKE_REX_MODE says.
FAKE = r'''
import json, os, signal, sys, time
def null(fd):
    try:
        mine, dev = os.fstat(fd), os.stat(os.devnull)
    except OSError:
        return False
    return (mine.st_dev, mine.st_ino) == (dev.st_dev, dev.st_ino)
argv = sys.argv[1:]
with open(os.environ["FAKE_REX_LOG"], "a") as log:
    log.write(json.dumps({"argv": argv, "pid": os.getpid(), "REX_BLOCK": os.environ.get("REX_BLOCK"),
                          "REX_SESSION": os.environ.get("REX_SESSION"), "stdin_null": null(0),
                          "stderr_null": null(2),
                          "term_blocked": signal.SIGTERM in signal.pthread_sigmask(signal.SIG_BLOCK, [])}) + "\n")
mode = os.environ.get("FAKE_REX_MODE", "")
if "events" in argv:
    print(json.dumps({"type": "hello"}), flush=True)
    parent, deadline = os.getppid(), time.monotonic() + 30
    while os.getppid() == parent and time.monotonic() < deadline:
        time.sleep(0.05)
    sys.exit(0)
if mode == "hang":
    time.sleep(30)
elif mode == "term":
    os.kill(os.getpid(), signal.SIGTERM)
elif mode.startswith("exit:"):
    _, status, message = mode.split(":", 2)
    sys.stderr.write(message)
    sys.exit(int(status))
sys.stdout.write(os.environ.get("FAKE_REX_OUT", "{}"))
'''


class RexCallsTest(unittest.TestCase):
    """rex_run / rex_json / RexStream against the recording fake rex."""

    def setUp(self) -> None:
        if LIB not in sys.path:
            sys.path.insert(0, LIB)
        from mux_lane import backend_rex, ctx
        from mux_lane.errors import LaneError
        from mux_lane.events import EventsUnavailable
        self.rex, self.ctx, self.LaneError, self.EventsUnavailable = backend_rex, ctx, LaneError, EventsUnavailable
        self.tmp = Path(tempfile.mkdtemp(prefix="rex-calls-"))
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(self.tmp)], check=False))
        self.binary = self.tmp / "rex"
        self.binary.write_text(f"#!{sys.executable}\n{FAKE}")
        self.binary.chmod(0o755)
        self.log = self.tmp / "calls.jsonl"
        env = mock.patch.dict(os.environ, {"LANE_REX": str(self.binary), "FAKE_REX_LOG": str(self.log),
                                           "REX_BLOCK": "block:01-caller", "REX_SESSION": "session:01"})
        env.start()
        self.addCleanup(env.stop)
        for name in ("FAKE_REX_MODE", "FAKE_REX_OUT", "MUX_SERVICE_REX"):
            os.environ.pop(name, None)
        # This process's stdin is a pipe (pytest's may already be /dev/null): a call that inherited it would show.
        read, write = os.pipe()
        saved = os.dup(0)
        os.dup2(read, 0)
        os.close(read)
        self.addCleanup(os.close, write)
        self.addCleanup(os.close, saved)
        self.addCleanup(os.dup2, saved, 0)
        machine, self.ctx.MACHINE = self.ctx.MACHINE, None
        self.addCleanup(setattr, self.ctx, "MACHINE", machine)
        self.assertEqual(self.ctx.CURRENT, [])

    def calls(self) -> list[dict]:
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []

    def mode(self, mode: str) -> None:
        os.environ["FAKE_REX_MODE"] = mode

    def on_host(self) -> None:
        self.ctx.MACHINE = {"label": "box2", "target": "me@box2"}

    # argv, environment and stdio ------------------------------------------------------------------

    def test_a_call_naming_its_block_runs_without_the_callers_scope(self) -> None:
        self.assertEqual(self.rex.rex_json("block", "inspect", "block:02-lane", "--json"), {})
        (call,) = self.calls()
        self.assertEqual(call["argv"], ["--autostart=false", "block", "inspect", "block:02-lane", "--json"])
        self.assertEqual((call["REX_BLOCK"], call["REX_SESSION"]), (None, None))
        self.assertTrue(call["stdin_null"], "a rex call reads no stdin (a remote op's stdin is its SSH session)")
        self.assertFalse(call["stderr_null"], "its stderr is read for the error")
        self.assertEqual(self.ctx.CURRENT, [])

    def test_a_call_about_the_caller_keeps_its_scope(self) -> None:
        # keep_scope=True keeps the scope even on a call naming its block (own_pane's `block inspect` of itself),
        # which would otherwise run without it.
        self.rex.rex_run("block", "inspect", "block:01-caller", "--json", keep_scope=True)
        self.rex.rex_run("whoami", "--json", keep_scope=True)
        self.rex.rex_run("ls", "--json")  # no explicit block: inherited
        self.assertEqual([(call["argv"], call["REX_BLOCK"], call["REX_SESSION"]) for call in self.calls()],
                         [(["--autostart=false", "block", "inspect", "block:01-caller", "--json"], "block:01-caller",
                           "session:01"),
                          (["--autostart=false", "whoami", "--json"], "block:01-caller", "session:01"),
                          (["--autostart=false", "ls", "--json"], "block:01-caller", "session:01")])

    def test_a_lane_on_a_rex_host_routes_its_calls_there_unless_local(self) -> None:
        self.on_host()
        self.rex.rex_run("block", "call", "-b", "block:02-lane", "capture")
        self.rex.rex_run("hosts", "--json", local=True)
        self.assertEqual([call["argv"] for call in self.calls()],
                         [["--autostart=false", "-S", "box2", f"--timeout={self.rex.HOST_TIMEOUT_S:g}s", "block",
                           "call", "-b", "block:02-lane", "capture"],
                          ["--autostart=false", "hosts", "--json"]])
        self.assertIsNone(self.calls()[0]["REX_BLOCK"])

    def test_rex_json_reads_an_object_and_names_output_that_is_not_json(self) -> None:
        for out, expected in (('{"a": 1}', {"a": 1}), ("", {}), ("[1]", {})):
            os.environ["FAKE_REX_OUT"] = out
            with self.subTest(out=out):
                self.assertEqual(self.rex.rex_json("ls", "--json"), expected)
        os.environ["FAKE_REX_OUT"] = "not json"
        with self.assertRaises(self.rex.RexError) as raised:
            self.rex.rex_json("block", "ls", "--json")
        self.assertEqual((str(raised.exception), raised.exception.status, raised.exception.code),
                         ("rex block ls: output is not JSON", 1, "bad_json"))

    # errors ---------------------------------------------------------------------------------------

    def failure(self, *args: str) -> tuple[str, int, str]:
        with self.assertRaises(self.rex.RexError) as raised:
            self.rex.rex_run(*args)
        return str(raised.exception), raised.exception.status, raised.exception.code

    def test_each_exit_status_maps_to_its_error(self) -> None:
        self.mode("exit:3:error: block not found\nmore\n")
        self.assertEqual(self.failure("block", "inspect", "block:09", "--json"),
                         ("rex block inspect failed (agent_not_found)", 3, "agent_not_found"))
        self.mode("exit:2:")
        self.assertEqual(self.failure("block", "close", "block:09"), ("rex block close failed (exit 2)", 2, "exit 2"))
        long = "x" * 300
        self.mode(f"exit:1:{long}\n")
        self.assertEqual(self.failure("capture", "-b", "block:09"), (f"rex capture -b failed ({long[:200]})", 1,
                                                                     long[:200]))
        # Exit 4 is an unreachable host only on a route; on this machine's server it is its first line, as any.
        self.mode("exit:4:error: connection refused\n")
        self.assertEqual(self.failure("ls", "--json"), ("rex ls --json failed (error: connection refused)", 4,
                                                        "error: connection refused"))
        self.on_host()
        self.assertEqual(self.failure("block", "inspect", "block:09", "--json"),
                         ("rex block inspect on box2 failed (rex_host_unreachable: error: connection refused)", 4,
                          "rex_host_unreachable"))
        self.assertEqual(self.ctx.CURRENT, [])

    def test_a_call_past_its_bound_is_killed_reaped_and_unresponsive(self) -> None:
        self.mode("hang")
        outcome: list[BaseException] = []

        def call() -> None:
            try:
                self.rex.rex_run("block", "inspect", "block:09", "--json", timeout=1.5)
            except BaseException as error:  # noqa: BLE001 - handed to the test thread
                outcome.append(error)
        worker = threading.Thread(target=call)
        started = time.monotonic()
        worker.start()
        while not self.calls() and time.monotonic() - started < 10:
            time.sleep(0.02)
        seen = [list(proc.args) for proc in self.ctx.CURRENT]
        worker.join(20)
        self.assertLess(time.monotonic() - started, 10)
        self.assertEqual(seen, [[str(self.binary), "--autostart=false", "block", "inspect", "block:09", "--json"]],
                         "the running call is in ctx.CURRENT")
        self.assertEqual(self.ctx.CURRENT, [])
        (error,) = outcome
        self.assertIsInstance(error, self.rex.RexError)
        self.assertEqual((str(error), error.status, error.code),
                         ("rex block inspect failed (rex_unresponsive)", 1, "rex_unresponsive"))
        with self.assertRaises(ProcessLookupError):  # killed and reaped
            os.kill(self.calls()[0]["pid"], 0)

    def test_a_call_that_cannot_start_and_a_missing_rex(self) -> None:
        os.environ["LANE_REX"] = str(self.tmp / "absent")
        name, status, code = self.failure("ls", "--json")
        self.assertEqual(status, 1)
        self.assertTrue(name.startswith("rex ls --json: ") and code and code in name, (name, code))
        os.environ.pop("LANE_REX")
        with mock.patch.dict(os.environ, {"PATH": str(self.tmp / "empty"), "HOME": str(self.tmp)}):
            with self.assertRaises(self.LaneError) as raised:
                self.rex.rex_run("ls", "--json")
        self.assertNotIsInstance(raised.exception, self.rex.RexError)
        self.assertEqual(str(raised.exception), "rex not found: install Rex, or set LANE_REX to its CLI")

    def test_a_finished_call_goes_through_stopped_with(self) -> None:
        self.mode("term")
        with mock.patch.object(self.rex, "stopped_with") as stopped:
            self.assertEqual(self.failure("ls", "--json"), ("rex ls --json failed (exit -15)", -15, "exit -15"))
        ((call,), _), = stopped.call_args_list
        self.assertEqual(call.returncode, -signal.SIGTERM)

    # the event stream -----------------------------------------------------------------------------

    def test_the_event_stream_runs_through_the_client(self) -> None:
        for host in (False, True):
            with self.subTest(host=host):
                self.log.unlink(missing_ok=True)
                route = []
                if host:
                    self.on_host()
                    route = ["-S", "box2", f"--timeout={self.rex.HOST_TIMEOUT_S:g}s"]
                with self.rex.RexStream(["block:02-lane"]) as stream:
                    self.assertEqual(self.ctx.CURRENT, [stream.proc])
                    proc = stream.proc
                    assert proc is not None
                events = next(call for call in self.calls() if "events" in call["argv"])
                self.assertEqual(events["argv"], ["--autostart=false", *route, "events", "--all", "--json"])
                self.assertEqual((events["REX_BLOCK"], events["REX_SESSION"]), ("block:01-caller", "session:01"))
                self.assertTrue(events["stdin_null"])
                self.assertTrue(events["stderr_null"])
                self.assertFalse(events["term_blocked"], "the stream's child gets the caller's signal mask back")
                self.assertEqual(self.ctx.CURRENT, [])
                self.assertIsNotNone(proc.poll())

    def test_an_event_stream_that_cannot_start_is_unavailable(self) -> None:
        def fds() -> set[str]:
            return set(os.listdir("/dev/fd"))
        absent = str(self.tmp / "absent")
        missing = {"PATH": str(self.tmp / "empty"), "HOME": str(self.tmp)}
        for case, env, drop in (("cannot start", {"LANE_REX": absent}, ()), ("no rex", missing, ("LANE_REX",))):
            with self.subTest(case=case), mock.patch.dict(os.environ, env):
                for name in drop:
                    os.environ.pop(name)
                before = fds()
                try:
                    self.rex.RexStream(["block:02-lane"])
                except BaseException as error:  # noqa: BLE001 - its type is the assertion
                    raised: BaseException | None = error
                else:
                    raised = None
                self.assertIsInstance(raised, self.EventsUnavailable)
                self.assertTrue(str(raised).startswith("rex events: "), str(raised))
                if case == "cannot start":
                    self.assertIn(absent, str(raised))
                else:
                    self.assertEqual(str(raised), "rex events: rex not found: install Rex, or set LANE_REX to its CLI")
                self.assertEqual(fds(), before, "the stream's pipe is closed")
                self.assertEqual(self.ctx.CURRENT, [])
                self.assertEqual(self.calls(), [])


class ClientBoundedCallTest(unittest.TestCase):
    """mux_rex.client.bounded_call without a tracking list: the finished process and both outputs, whatever its
    exit status; TimeoutExpired past the bound, the process killed and reaped."""

    def setUp(self) -> None:
        if LIB not in sys.path:
            sys.path.insert(0, LIB)
        from mux_rex import client
        self.client = client

    def test_bounded_call(self) -> None:
        with tempfile.TemporaryDirectory(prefix="rex-client-") as tmp:
            fake = Path(tmp) / "rex"
            fake.write_text("#!/bin/sh\necho \"$*\"; echo oops >&2; echo $$ > \"$0.pid\"\n"
                            "[ \"$2\" = hang ] && exec sleep 30; exit 5\n")
            fake.chmod(0o755)
            call, out, err = self.client.bounded_call(str(fake), "x", "y", timeout=10, route=["-S", "h"])
            self.assertEqual((call.returncode, out, err), (5, "--autostart=false -S h x y\n", "oops\n"))
            started = time.monotonic()
            with self.assertRaises(subprocess.TimeoutExpired):
                self.client.bounded_call(str(fake), "hang", timeout=0.5)
            self.assertLess(time.monotonic() - started, 10, "killed at its bound, not left to run")
            pid = int(Path(f"{fake}.pid").read_text())
            with self.assertRaises(ProcessLookupError):  # killed and reaped: not even a zombie is left
                os.kill(pid, 0)


if __name__ == "__main__":
    unittest.main()
