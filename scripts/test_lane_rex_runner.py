#!/usr/bin/env python3
"""The Rex lane runner's process group, and the neutral LANE_* setting names on Rex."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import unittest
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402
from test_lane_rex import LANE, LaneRexTestCase, ROOT, RUNNER  # noqa: E402


GROUP_RACE = r'''
import json, os, sys
sys.path.insert(0, sys.argv[1])
import lane_runner

def race(child, limit, stop_at_first):
    """Fork `limit` children; each runs child() while this parent sets the same group (as run_harness does)."""
    failed = runs = 0
    for _ in range(limit):
        pid = os.fork()
        if pid == 0:
            try:
                child()
            except OSError:
                os._exit(1)
            os._exit(0 if os.getpgrp() == os.getpid() else 2)
        try:
            os.setpgid(pid, pid)
        except OSError:
            pass
        _, status = os.waitpid(pid, 0)
        runs += 1
        failed += os.waitstatus_to_exitcode(status) != 0
        if failed and stop_at_first:
            break
    return runs, failed

raw = race(lambda: os.setpgid(0, 0), int(sys.argv[2]), True) if sys.argv[2] != "0" else (0, 0)
fixed = race(lane_runner.own_group, int(sys.argv[3]), False)
print(json.dumps({"raw": raw, "fixed": fixed}))
'''


class LaneRunnerGuardEnvTest(unittest.TestCase):
    """The runner sets up the exec-time guard (its markers, the lane's hook) for a lane LOOMATIC_LANE names, and starts
    nothing without it: a start from a coordinator older than the rename (the former DOTFILES_LANE* only) is refused
    (fail closed). Mutation caught: the runner keying on the former name again, or on no name."""

    def test_the_lane_name_gets_the_exec_time_guard(self) -> None:
        sys.path.insert(0, str(RUNNER.parent))
        try:
            import lane_runner
        finally:
            sys.path.remove(str(RUNNER.parent))
        base = {"PATH": system_path(), "HOME": "/nonexistent"}
        with mock.patch.dict(os.environ, {**base, "LOOMATIC_LANE": "lane-x"}, clear=True), \
                mock.patch.object(sys, "dont_write_bytecode", True):
            env = lane_runner.exec_guard_env("lane-x")
            self.assertTrue(env.get("LOOMATIC_LANE_SHIMS"), env)
            self.assertFalse([key for key in env if key.startswith("DOTFILES_LANE")], env)
            self.assertIn("hook.loomatic-lane-guard.event", env.values())
        # The runner only ever starts a lane: without its marker the environment was lost (or the start came from a
        # coordinator older than the rename), so nothing starts.
        for environ in (base, {**base, "DOTFILES_LANE": "lane-x"}):
            with self.subTest(environ=environ), mock.patch.dict(os.environ, environ, clear=True), \
                    self.assertRaisesRegex(lane_runner.GuardSetupError, "no lane marker"):
                lane_runner.exec_guard_env("lane-x")


class LaneRunnerGroupTest(unittest.TestCase):
    """The harness's own process group: macOS refuses the child's setpgid(0, 0) with EPERM now and then
    while the parent sets the same group; the runner must not report that as `cannot run <harness>`."""

    def test_an_eperm_with_the_group_already_set_is_success(self) -> None:
        sys.path.insert(0, str(RUNNER.parent))
        self.addCleanup(sys.path.remove, str(RUNNER.parent))
        import lane_runner
        refused = PermissionError(1, "Operation not permitted")
        with mock.patch.object(lane_runner.os, "setpgid", side_effect=refused), \
                mock.patch.object(lane_runner.os, "getpgrp", return_value=os.getpid()):
            lane_runner.own_group()  # the parent's setpgid won: the child leads its group
        with mock.patch.object(lane_runner.os, "setpgid", side_effect=refused), \
                mock.patch.object(lane_runner.os, "getpgrp", return_value=os.getpid() + 1), \
                self.assertRaises(PermissionError):
            lane_runner.own_group()  # still in the parent's group: a real failure
        with mock.patch.object(lane_runner.os, "setpgid", side_effect=OSError(3, "No such process")), \
                self.assertRaises(OSError):
            lane_runner.own_group()

    def test_the_parent_and_child_setpgid_race_never_fails_a_start(self) -> None:
        # 3000 real forks through own_group never fail. The bare kernel race (macOS, rate varying ~10x with load)
        # is not asserted: that would make the gate flaky and break it once the OS fixes the race; the
        # deterministic EPERM branch is covered by test_an_eperm_with_the_group_already_set_is_success.
        done = subprocess.run([sys.executable, "-I", "-B", "-c", GROUP_RACE, str(RUNNER.parent), "0", "3000"],
                              capture_output=True, text=True, timeout=240, start_new_session=True, check=False)
        self.assertEqual(done.returncode, 0, done.stderr)
        counts = json.loads(done.stdout)
        self.assertEqual(counts["fixed"], [3000, 0], counts)


class NeutralEnvNamesRexTest(LaneRexTestCase):
    """On Rex: backend_rex's settings and rex_bin read LANE_<X> first, then the permanent alias HERDR_LANE_<X>;
    the call bound (LANE_CALL_S, MUX_CALL_S, HERDR_LANE_CALL_S, HERDR_CALL_S) reaches `lane`."""

    PROBE = ("import json, sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
             "from mux_lane import backend_rex, config\n"
             "print(json.dumps({'REX_HOST_TIMEOUT_S': backend_rex.HOST_TIMEOUT_S,"
             " 'REX_PASTE_SETTLE_S': backend_rex.PASTE_SETTLE_S,"
             " 'REX_QUIET_READY_S': backend_rex.QUIET_READY_S, 'REX_SUBMIT_S': backend_rex.SUBMIT_S,"
             " 'REX': backend_rex.rex_bin(), 'REX_RUNNER': str(backend_rex.runner_path()),"
             " 'CALL_S': config.HERDR_CALL_S}))\n")
    NAMES = ("REX_HOST_TIMEOUT_S", "REX_PASTE_SETTLE_S", "REX_QUIET_READY_S", "REX_SUBMIT_S", "REX", "REX_RUNNER")
    CALL_NAMES = ("LANE_CALL_S", "MUX_CALL_S", "HERDR_LANE_CALL_S", "HERDR_CALL_S")

    def bare_env(self, **extra: str) -> dict[str, str]:
        """self.env() without any of the names under test, plus `extra`."""
        names = {*self.CALL_NAMES, *(f"{prefix}{suffix}" for suffix in self.NAMES
                                      for prefix in ("LANE_", "HERDR_LANE_")), "MUX_SERVICE_REX"}
        return {**{key: value for key, value in self.env().items() if key not in names}, **extra}

    def probe(self, **env: str) -> dict:
        done = subprocess.run([sys.executable, "-B", "-c", self.PROBE, str(ROOT / "mux/lib")],
                              env=self.bare_env(**env), capture_output=True, text=True, timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)

    def test_backend_rex_reads_the_neutral_name_first(self) -> None:
        for suffix in self.NAMES:
            number = suffix != "REX" and suffix != "REX_RUNNER"
            neutral, alias = ("7", "8") if number else (str(self.tmp / "neutral"), str(self.tmp / "alias"))
            for env, value in (({f"LANE_{suffix}": neutral}, neutral), ({f"HERDR_LANE_{suffix}": alias}, alias),
                               ({f"LANE_{suffix}": neutral, f"HERDR_LANE_{suffix}": alias}, neutral)):
                with self.subTest(suffix=suffix, env=env):
                    self.assertEqual(self.probe(**env)[suffix], float(value) if number else value)
        # rex_bin: LANE_REX, then HERDR_LANE_REX, then MUX_SERVICE_REX.
        self.assertEqual(self.probe(MUX_SERVICE_REX="/x/service-rex")["REX"], "/x/service-rex")
        self.assertEqual(self.probe(HERDR_LANE_REX="/x/alias", MUX_SERVICE_REX="/x/service-rex")["REX"], "/x/alias")

    def test_the_call_bound_reaches_lane_under_each_name(self) -> None:
        for name in self.CALL_NAMES:
            with self.subTest(alone=name):
                self.assertEqual(self.probe(**{name: "3"})["CALL_S"], 3.0)
        self.assertEqual(self.probe(LANE_CALL_S="1", MUX_CALL_S="2", HERDR_LANE_CALL_S="3", HERDR_CALL_S="4")["CALL_S"],
                         1.0)
        self.assertEqual(self.probe(MUX_CALL_S="2", HERDR_LANE_CALL_S="3", HERDR_CALL_S="4")["CALL_S"], 2.0)
        # End to end through the launcher: a wedged rex is cut off at the bound (`lane whoami` asks Rex about the
        # caller's block), whichever name sets it; the neutral one wins over an alias set much higher.
        slow = self.tmp / "slow-bin"
        slow.mkdir()
        (slow / "rex").write_text("#!/bin/sh\nexec sleep 30\n")
        (slow / "rex").chmod(0o755)
        for env in ({"LANE_CALL_S": "0.5"}, {"MUX_CALL_S": "0.5"}, {"HERDR_LANE_CALL_S": "0.5"},
                    {"HERDR_CALL_S": "0.5"}, {"LANE_CALL_S": "0.5", "HERDR_LANE_CALL_S": "60"},
                    {"MUX_CALL_S": "0.5", "HERDR_CALL_S": "60"}):
            with self.subTest(env=env):
                started = time.monotonic()
                done = subprocess.run([sys.executable, "-B", str(LANE), "whoami"], capture_output=True, text=True,
                                      timeout=60, env=self.bare_env(LANE_REX=str(slow / "rex"), MUX_BACKEND="rex",
                                                                    **env))
                self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
                self.assertIn("rex_unresponsive", done.stderr)
                self.assertLess(time.monotonic() - started, 15)

    def test_the_runner_gets_the_start_wait_under_the_neutral_name(self) -> None:
        for env, value in (({"HERDR_LANE_START_READY_S": "45"}, "45"),
                           ({"LANE_START_READY_S": "40", "HERDR_LANE_START_READY_S": "45"}, "40")):
            with self.subTest(env=env):
                name = f"lane-s{value}"
                self.start(name, **env)
                new = next(call for call in self.calls() if call[:1] in (["new"], ["window"]) and name in call)
                self.assertEqual([word for word in new if "START_READY_S=" in word], [f"LANE_START_READY_S={value}"])


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
