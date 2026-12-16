#!/usr/bin/env python3
"""The fake-rex hygiene (tools/mux/tests/fakes/fake_rex_hygiene.py) and the post-suite orphan check (check_fake_rex_orphans.py):
the guard of a long-lived fake (`rex events`), the strict session scoping flag in the fake rex, the janitor
after a SIGKILLed suite, and an orphan check that sees only its run's prefix. Every process here is started by
the test and ended by it."""
from __future__ import annotations

import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
SCRIPTS = Path(__file__).resolve().parents[1] / "fakes"
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402

ORPHANS = SCRIPTS / "check_fake_rex_orphans.py"
SESSION, OTHER, CALLER = "session:01-test", "session:02-other", "block:00-caller"

# A long-lived fake: guarded, then printing a line every 50 ms (or nothing, with QUIET set).
FOLLOWER = hygiene.fake(r'''#!/usr/bin/env python3
import json, os, signal, sys, time
from pathlib import Path
# @fake-rex-hygiene@
hygiene_guard()
print("ready", flush=True)
while True:
    if not os.environ.get("QUIET"):
        print("event", flush=True)
    time.sleep(0.05)
''')
# Start the command, print its pid, then wait to be killed (a parent that dies under its fake).
PARENT = "import subprocess, sys, time; p = subprocess.Popen(sys.argv[1:]); print(p.pid, flush=True); time.sleep(120)"


def alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return bool(state) and not state.startswith("Z")


class HygieneTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = hygiene.mkdtemp("hygiene ")
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(self.tmp)], check=False))
        self.started: list[int] = []
        self.addCleanup(self.kill_started)
        self.state = self.tmp / "rex-state.json"
        self.state.write_text("{}")
        self.registry = self.tmp / "registry"
        self.registry.touch()
        self.fake = self.tmp / "bin/rex"
        self.fake.parent.mkdir()
        self.fake.write_text(FOLLOWER)
        self.fake.chmod(0o755)

    def kill_started(self) -> None:
        for pid in self.started:
            hygiene.kill(pid, group=True)
            hygiene.kill(pid)
        hygiene.kill_registered(self.registry, self.tmp)

    def env(self, **extra: str) -> dict[str, str]:
        return {"PATH": system_path(), "FAKE_REX_STATE": str(self.state), "FAKE_REX_REGISTRY": str(self.registry),
                **extra}

    def until(self, check, what: str, timeout: float = 5.0) -> None:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if check():
                return
            time.sleep(0.05)
        self.fail(f"timed out after {timeout:g} s waiting for {what}")

    def follower(self, **env: str) -> subprocess.Popen[str]:
        proc = subprocess.Popen([str(self.fake)], env=self.env(**env), stdout=subprocess.PIPE, text=True,
                                start_new_session=True)
        self.started.append(proc.pid)
        self.addCleanup(proc.wait)
        self.assertEqual(proc.stdout.readline().strip(), "ready")
        return proc

    # the guard ------------------------------------------------------------------------------------

    def test_the_fake_registers_its_pid_and_ends_with_its_state_file(self) -> None:
        proc = self.follower()
        self.assertIn(f"pid {proc.pid}", self.registry.read_text().splitlines())
        self.state.unlink()
        self.until(lambda: proc.poll() is not None, "the fake to end without its state file")
        proc.stdout.close()

    def test_the_fake_ends_when_its_parent_dies(self) -> None:
        parent = subprocess.Popen([sys.executable, "-c", PARENT, str(self.fake)], env=self.env(QUIET="1"),
                                  stdout=subprocess.PIPE, text=True, start_new_session=True)
        self.started.append(parent.pid)
        child = int(parent.stdout.readline())
        self.started.append(child)
        self.until(lambda: f"pid {child}" in self.registry.read_text(), "the fake to register")
        os.kill(parent.pid, signal.SIGKILL)  # the parent only: the fake is reparented
        parent.wait()
        parent.stdout.close()
        self.until(lambda: not alive(child), "the reparented fake to end")

    def test_the_fake_ends_when_its_owner_dies(self) -> None:
        owner = subprocess.Popen(["sleep", "120"], start_new_session=True)
        self.started.append(owner.pid)
        proc = self.follower(QUIET="1", FAKE_REX_OWNER=str(owner.pid))
        time.sleep(0.5)
        self.assertIsNone(proc.poll())
        owner.kill()
        owner.wait()
        self.until(lambda: proc.poll() is not None, "the fake to end with its owner")
        proc.stdout.close()

    def test_the_fake_ends_on_epipe(self) -> None:
        proc = self.follower()
        proc.stdout.close()  # its reader is gone: the next line is EPIPE
        self.until(lambda: proc.poll() is not None, "the fake to end on EPIPE")
        self.assertEqual(proc.returncode, -signal.SIGPIPE)

    # strict session scoping -----------------------------------------------------------------------

    def scope(self, argv: list[str], **env: str) -> tuple[list[str], int | None]:
        space: dict = {}
        exec(hygiene.FAKE_GUARD, {"os": os, "sys": sys, "json": json, "Path": Path, "signal": signal,
                                  "time": time}, space)
        blocks = {CALLER: {"session": SESSION}, "block:01": {"session": SESSION}, "block:09": {"session": OTHER}}
        with mock.patch.dict(os.environ, {"REX_BLOCK": CALLER, **env}), \
                mock.patch("sys.stderr", new=open(os.devnull, "w")) as quiet:
            self.addCleanup(quiet.close)
            for key in ("REX_BLOCK", "REX_SESSION", "FAKE_REX_STRICT_SESSION"):
                if key in env and not env[key]:
                    os.environ.pop(key, None)
            return space["strict_scope"](argv, blocks, SESSION)

    def test_strict_scoping_is_on_by_default_and_can_be_disabled(self) -> None:
        self.assertEqual(self.scope(["block", "inspect", "block:09"], FAKE_REX_STRICT_SESSION="")[1], 3)
        for argv in (["block", "inspect", "block:09"], ["-s", "block:09", "block", "inspect", "block:09"]):
            self.assertEqual(self.scope(argv, FAKE_REX_STRICT_SESSION="0"), (argv, None))

    def test_strict_scoping_refuses_another_session_without_s(self) -> None:
        on = {"FAKE_REX_STRICT_SESSION": "1"}
        self.assertEqual(self.scope(["block", "inspect", "block:09"], **on)[1], 3)
        self.assertEqual(self.scope(["block", "inspect", "--json", "block:09"], **on)[1], 3)
        self.assertEqual(self.scope(["-s", "block:09", "block", "inspect", "--json", "block:09"], **on),
                         (["block", "inspect", "--json", "block:09"], None))
        self.assertEqual(self.scope(["block", "call", "-b", "block:09", "process"], **on)[1], 3)
        self.assertEqual(self.scope(["capture", "-b", "block:09"], **on)[1], 3)
        self.assertEqual(self.scope(["api", "call", "block.event", json.dumps({"block_id": "block:09"})], **on)[1], 3)
        self.assertEqual(self.scope(["block", "inspect", "block:01"], **on), (["block", "inspect", "block:01"], None))
        # -s <block> or -s <session>, before the command or in it, scopes the call (and is dropped).
        self.assertEqual(self.scope(["-s", "block:09", "block", "inspect", "block:09"], **on),
                         (["block", "inspect", "block:09"], None))
        self.assertEqual(self.scope(["block", "close", "-s", OTHER, "block:09"], **on),
                         (["block", "close", "block:09"], None))
        self.assertEqual(self.scope(["-s", "block:01", "block", "inspect", "block:09"], **on)[1], 3)
        self.assertEqual(self.scope(["-s", "block:77", "block", "inspect", "block:09"], **on)[1], 3)
        # REX_SESSION also scopes when REX_BLOCK is unset; stripping both lets explicit targets resolve.
        self.assertEqual(self.scope(["block", "inspect", "block:09"], REX_BLOCK="", REX_SESSION=SESSION, **on)[1], 3)
        self.assertEqual(self.scope(["block", "inspect", "block:09"], REX_BLOCK="", REX_SESSION=OTHER, **on),
                         (["block", "inspect", "block:09"], None))
        # Not a block command, or no REX_BLOCK/REX_SESSION to scope by: as is.
        self.assertEqual(self.scope(["window", "ls", "-s", OTHER], **on), (["window", "ls", "-s", OTHER], None))
        self.assertEqual(self.scope(["block", "inspect", "block:09"], REX_BLOCK="", REX_SESSION="", **on)[1], None)

    def test_the_fake_rex_scopes_strictly_by_default(self) -> None:
        """The one fake rex left (fake_mux_fixtures.FAKE_REX: the lane suites' and the provider contract suite's; the
        job, service and layout suites' own fakes retired with their suites, #211)."""
        import fake_mux_fixtures
        log = self.tmp / "calls.jsonl"
        log.touch()
        for name, script in (("provider", fake_mux_fixtures.FAKE_REX),):
            with self.subTest(fake=name):
                fake = self.tmp / f"bin/rex-{name}"
                fake.write_text(script)
                fake.chmod(0o755)
                blocks = {"block:09": {"window_id": "window:09", "session": OTHER, "label": "x"}}
                self.state.write_text(json.dumps({"session": SESSION, "serial": 0, "windows": [], "pids": [],
                                                  "dir": str(self.tmp), "log": str(log), "blocks": blocks}))

                def inspect(*argv: str, **env: str) -> int:
                    run_env = self.env(**{"REX_BLOCK": CALLER, **env})
                    for key in ("REX_BLOCK", "REX_SESSION"):
                        if key in env and not env[key]:
                            run_env.pop(key, None)
                    return subprocess.run([str(fake), *argv], env=run_env,
                                          capture_output=True, text=True, timeout=30).returncode
                self.assertEqual(inspect("block", "inspect", "block:09"), 3)
                self.assertEqual(inspect("block", "inspect", "block:09", FAKE_REX_STRICT_SESSION="0"), 0)
                self.assertEqual(inspect("-s", "block:09", "block", "inspect", "block:09"), 0)
                self.assertEqual(inspect("block", "inspect", "block:09", REX_BLOCK="", REX_SESSION=""), 0)

    # the janitor and the orphan check -------------------------------------------------------------

    def suite(self, run: str, finish: bool) -> tuple[subprocess.Popen[str], list[int]]:
        """A stand-in suite of run `run`: its janitor, a process carrying its prefix in its own session and a
        registered process group without it; it prints their pids, then exits (finish) or waits to be killed."""
        code = (f"import os, subprocess, sys, time; sys.path.insert(0, {str(SCRIPTS)!r}); "
                "import fake_rex_hygiene as h; h.install(); d = h.mkdtemp('stand-in-'); "
                "q = dict(stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, "
                "start_new_session=True); "
                "a = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(120)', str(d)], **q); "
                "b = subprocess.Popen(['sleep', '121'], **q); h.register_group(b.pid); "
                "print(a.pid, b.pid, d, flush=True); "
                + ("h.finish()" if finish else "time.sleep(120)"))
        proc = subprocess.Popen([sys.executable, "-c", code], env={**os.environ, "FAKE_REX_RUN": run},
                                stdout=subprocess.PIPE, text=True)
        self.addCleanup(proc.stdout.close)
        self.addCleanup(lambda: (proc.poll() is None and proc.kill(), proc.wait()))
        *pids, directory = proc.stdout.readline().split()
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", directory], check=False))
        self.started += [int(pid) for pid in pids]
        return proc, [int(pid) for pid in pids]

    def orphans(self, run: str, grace: str = "0.5") -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(ORPHANS), "--run", run, "--grace", grace], capture_output=True,
                              text=True, timeout=60)

    def test_a_killed_suite_leaves_nothing_after_5_s(self) -> None:
        run = f"hyg{os.getpid()}k"
        proc, (carrier, group) = self.suite(run, finish=False)
        self.assertTrue(alive(carrier) and alive(group))
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait()
        proc.stdout.close()
        self.until(lambda: not alive(carrier) and not alive(group), "the janitor to sweep", timeout=5)
        self.assertEqual(self.orphans(run).returncode, 0)
        self.until(lambda: not list(Path(tempfile.gettempdir()).glob(f"fakerex-{run}-*")),
                   "the janitor to remove the suite's temporary directories")

    def test_a_clean_exit_leaves_the_leftovers_to_the_orphan_check(self) -> None:
        run, other = f"hyg{os.getpid()}c", f"hyg{os.getpid()}o"
        proc, (carrier, group) = self.suite(run, finish=True)
        self.assertEqual(proc.wait(timeout=30), 0)
        proc.stdout.close()
        _, (outside, outside_group) = self.suite(other, finish=True)  # another run's: never counted
        time.sleep(0.5)
        self.assertTrue(alive(carrier), "a clean exit must not hide a leak")
        found = self.orphans(run)
        self.assertEqual(found.returncode, 1, found.stdout + found.stderr)
        self.assertIn(f"  {carrier} ", found.stdout)
        self.assertNotIn(str(outside), found.stdout)
        self.assertIn("1 process(es)", found.stdout)
        hygiene.kill(carrier, group=True)
        self.until(lambda: not alive(carrier), "the leftover to end")
        clean = self.orphans(run)
        self.assertEqual(clean.returncode, 0, clean.stdout)
        self.assertIn(f"no process of run {run} left", clean.stdout)
        self.assertTrue(alive(outside), "the check never touches what is outside its prefix")

    def test_the_orphan_check_needs_a_run(self) -> None:
        done = subprocess.run([sys.executable, str(ORPHANS)], env={"PATH": system_path()}, capture_output=True,
                              text=True, timeout=60)
        self.assertEqual(done.returncode, 2)
        self.assertIn("no run id", done.stderr)

    def test_sweep_verifies_pgid_identity_before_killing(self) -> None:
        wrong_lstart = subprocess.Popen(["sleep", "120"], start_new_session=True)
        no_lstart = subprocess.Popen(["sleep", "120"], start_new_session=True)
        spared = subprocess.Popen(["sleep", "120"], start_new_session=True)
        verified = subprocess.Popen(["sleep", "120"], start_new_session=True)
        for proc in (wrong_lstart, no_lstart, spared, verified):
            self.addCleanup(hygiene.end_group, proc)
        spared_started = hygiene.lstart(spared.pid)
        verified_started = hygiene.lstart(verified.pid)
        self.assertTrue(spared_started and verified_started)
        reg = self.tmp / "sweep-registry"
        reg.write_text("\n".join([
            f"pgid {wrong_lstart.pid} Thu Jan  1 00:00:00 1970",
            f"pgid {no_lstart.pid}",
            f"pgid {spared.pid} {spared_started}",
            f"pgid {verified.pid} {verified_started}",
        ]) + "\n")
        sweep_prefix = f"fakerex-sweep-{os.getpid()}-"
        found = hygiene.sweep(sweep_prefix, reg, {os.getpgrp(), spared.pid})
        self.assertGreaterEqual(found, 1)
        verified.wait(timeout=5)
        self.assertFalse(alive(verified.pid))
        self.assertTrue(alive(wrong_lstart.pid), "mismatched lstart must not be killed")
        self.assertTrue(alive(no_lstart.pid), "bare pgid without prefix must not be killed")
        self.assertTrue(alive(spared.pid), "spared pgid must not be killed")
        # register_group and FAKE_GUARD's hygiene_register both record pgid with its lstart timestamp.
        expected = f"pgid {no_lstart.pid} {hygiene.lstart(no_lstart.pid)}"
        hygiene.register_group(no_lstart.pid)
        self.assertIn(expected, hygiene.registry().read_text().splitlines())
        space: dict = {}
        exec(hygiene.FAKE_GUARD, {"os": os, "sys": sys, "json": json, "Path": Path, "signal": signal,
                                  "time": time}, space)
        with mock.patch.dict(os.environ, {"FAKE_REX_REGISTRY": str(self.registry)}):
            space["hygiene_register"](f"pgid {no_lstart.pid}")
        self.assertIn(expected, self.registry.read_text().splitlines())

    def test_end_group_verifies_reaped_proc_before_signalling(self) -> None:
        unrelated = subprocess.Popen(["sleep", "120"], start_new_session=True)
        self.addCleanup(hygiene.end_group, unrelated)
        reaped = mock.Mock(pid=unrelated.pid, returncode=0)
        with mock.patch.object(hygiene, "kill", wraps=hygiene.kill) as spy:
            hygiene.end_group(reaped)
        spy.assert_not_called()
        self.assertTrue(alive(unrelated.pid))

        spawn = ("import subprocess, sys; "
                 "p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(120)', sys.argv[1]], "
                 "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL); "
                 "print(p.pid, flush=True)")
        leader = subprocess.Popen([sys.executable, "-c", spawn, str(self.tmp)], stdout=subprocess.PIPE, text=True,
                                  start_new_session=True)
        self.started.append(leader.pid)
        child_pid = int(leader.stdout.readline())
        self.started.append(child_pid)
        leader.wait(timeout=5)
        leader.stdout.close()
        self.assertIsNotNone(leader.returncode)
        self.assertTrue(alive(child_pid))
        hygiene.end_group(leader)
        self.until(lambda: not alive(child_pid), "end_group to kill lingering prefixed process group")

        unreaped = subprocess.Popen(["sleep", "120"], start_new_session=True)
        self.addCleanup(hygiene.end_group, unreaped)
        self.assertIsNone(unreaped.returncode)
        hygiene.end_group(unreaped)
        self.assertIsNotNone(unreaped.returncode)
        self.assertFalse(alive(unreaped.pid))


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
