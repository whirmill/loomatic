#!/usr/bin/env python3
"""The Rex lane runner's process group, the neutral LANE_* setting names on Rex, and its module constants."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import time
import unittest
from unittest import mock

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402
from loomatic_testkit.constants import TEST_CONSTANTS, TEST_MARKER, constants  # noqa: E402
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


class LaneRunnerMarkerTest(unittest.TestCase):
    """The runner starts a lane LOOMATIC_LANE names, and nothing without it: a start from a coordinator older than
    the rename (the former DOTFILES_LANE* only) is refused. Mutation caught: the runner keying on the former name
    again, or on no name. (The exec-time guard it set up beside the marker retired, #167.)"""

    def test_the_lane_name_is_the_runners_marker(self) -> None:
        sys.path.insert(0, str(RUNNER.parent))
        try:
            import lane_runner
        finally:
            sys.path.remove(str(RUNNER.parent))
        base = {"PATH": system_path(), "HOME": "/nonexistent", "XDG_STATE_HOME": "/nonexistent/state"}
        with mock.patch.dict(os.environ, {**base, "LOOMATIC_LANE": "lane-x"}, clear=True):
            self.assertIsNone(lane_runner.missing_marker("lane-x"))
        for environ in (base, {**base, "DOTFILES_LANE": "lane-x"}):
            with self.subTest(environ=environ), mock.patch.dict(os.environ, environ, clear=True):
                self.assertIn("no lane marker", lane_runner.missing_marker("lane-x") or "")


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
        # 300 real forks through own_group never fail. The bare kernel race (macOS, rate varying ~10x with load)
        # is not asserted: that would make the gate flaky and break it once the OS fixes the race; the
        # deterministic EPERM branch is covered by test_an_eperm_with_the_group_already_set_is_success.
        done = subprocess.run([sys.executable, "-I", "-B", "-c", GROUP_RACE, str(RUNNER.parent), "0", "300"],
                              capture_output=True, text=True, timeout=120, start_new_session=True, check=False)
        self.assertEqual(done.returncode, 0, done.stderr)
        counts = json.loads(done.stdout)
        self.assertEqual(counts["fixed"], [300, 0], counts)


class NeutralEnvNamesRexTest(LaneRexTestCase):
    """On Rex: rex_bin reads LANE_REX; backend_rex's tuning is module constants that ignore their former LANE_<X> and
    follow only the test kit's seam; the call bound (LANE_CALL_S, MUX_CALL_S) reaches `lane`."""

    PROBE = ("import json, sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
             "from mux_lane import backend_rex, config\n"
             "print(json.dumps({'REX_PASTE_SETTLE_S': backend_rex.PASTE_SETTLE_S,"
             " 'REX_QUIET_READY_S': backend_rex.QUIET_READY_S, 'REX_SUBMIT_S': backend_rex.SUBMIT_S,"
             " 'REX': backend_rex.rex_bin(), 'REX_RUNNER': str(backend_rex.runner_path()),"
             " 'CALL_S': config.CALL_S}))\n")
    NAMES = ("REX_PASTE_SETTLE_S", "REX_QUIET_READY_S", "REX_SUBMIT_S", "REX", "REX_RUNNER")
    # The probe's keys that are backend_rex's module constants, with each constant's name.
    CONSTANTS = {"REX_PASTE_SETTLE_S": "PASTE_SETTLE_S", "REX_QUIET_READY_S": "QUIET_READY_S",
                 "REX_SUBMIT_S": "SUBMIT_S", "REX_RUNNER": "RUNNER"}
    CALL_NAMES = ("LANE_CALL_S", "MUX_CALL_S")

    def bare_env(self, **extra: str) -> dict[str, str]:
        """self.env() without any of the names under test (nor the test kit's constants), plus `extra`."""
        names = {*self.CALL_NAMES, *(f"{prefix}{suffix}" for suffix in self.NAMES
                                      for prefix in ("LANE_",)), "MUX_SERVICE_REX", TEST_CONSTANTS}
        return {**{key: value for key, value in self.env().items() if key not in names}, **extra}

    def probe(self, **env: str) -> dict:
        done = subprocess.run([sys.executable, "-B", "-c", self.PROBE, str(ROOT / "tools/mux/lib")],
                              env=self.bare_env(**env), capture_output=True, text=True, timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)

    def test_backend_rex_reads_the_neutral_name_first(self) -> None:
        # rex_bin: LANE_REX, then MUX_SERVICE_REX.
        neutral = str(self.tmp / "neutral")
        self.assertEqual(self.probe(LANE_REX=neutral)["REX"], neutral)
        self.assertEqual(self.probe(MUX_SERVICE_REX="/x/service-rex")["REX"], "/x/service-rex")

    def test_backend_rex_tuning_is_module_constants_only_the_test_seam_changes(self) -> None:
        defaults = self.probe()
        for suffix, constant in self.CONSTANTS.items():
            number = suffix != "REX_RUNNER"
            value: float | str = 7.0 if number else str(self.tmp / "runner.py")
            with self.subTest(suffix=suffix):
                self.assertNotEqual(defaults[suffix], value)
                self.assertEqual(self.probe(**{f"LANE_{suffix}": str(value)})[suffix], defaults[suffix])
                self.assertEqual(self.probe(**constants({f"mux_lane.backend_rex.{constant}": value}))[suffix], value)

    def test_the_call_bound_reaches_lane_under_each_name(self) -> None:
        for name in self.CALL_NAMES:
            with self.subTest(alone=name):
                self.assertEqual(self.probe(**{name: "3"})["CALL_S"], 3.0)
        self.assertEqual(self.probe(LANE_CALL_S="1", MUX_CALL_S="2")["CALL_S"], 1.0)
        # End to end through the launcher: a wedged rex is cut off at the bound (`lane status` asks Rex about the
        # caller's block, its own pane line), whichever name sets it; the first name wins over a later one set much
        # higher.
        slow = self.tmp / "slow-bin"
        slow.mkdir()
        (slow / "rex").write_text("#!/bin/sh\nexec sleep 30\n")
        (slow / "rex").chmod(0o755)
        for env in ({"LANE_CALL_S": "0.5"}, {"MUX_CALL_S": "0.5"}, {"LANE_CALL_S": "0.5", "MUX_CALL_S": "60"}):
            with self.subTest(env=env):
                started = time.monotonic()
                done = subprocess.run([sys.executable, "-B", str(LANE), "status"], capture_output=True, text=True,
                                      timeout=60, env=self.bare_env(LANE_REX=str(slow / "rex"), MUX_BACKEND="rex",
                                                                    **env))
                self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
                own = (done.stdout.splitlines() or [""])[0]
                self.assertTrue(own.startswith("own pane: unknown ("), done.stdout + done.stderr)
                self.assertIn("rex_unresponsive", own)
                self.assertLess(time.monotonic() - started, 15)

    def test_the_runner_gets_the_test_kits_constants_for_its_start_wait(self) -> None:
        # The runner's START_READY_S is a module constant: Rex starts its window with the test kit's seam only (a
        # former LANE_START_READY_S is passed on no more).
        self.start("lane-s40", LANE_START_READY_S="40", **constants({"mux_rex.lane_runner.START_READY_S": 40}))
        new = next(call for call in self.calls() if call[:1] in (["new"], ["window"]) and "lane-s40" in call)
        self.assertEqual([word for word in new if "START_READY_S=" in word], [])
        [passed] = [word.removeprefix(f"{TEST_CONSTANTS}=") for word in new if word.startswith(f"{TEST_CONSTANTS}=")]
        self.assertEqual(json.loads(passed)["mux_rex.lane_runner.START_READY_S"], 40)
        self.assertTrue([word for word in new if word.startswith("LOOMATIC_TEST_HOME=")], new)

    def test_the_runner_gets_no_seam_unless_both_its_variables_are_set(self) -> None:
        # open_lane forwards the seam only with both variables set: never the constants without the test kit's
        # marker, nor the marker alone (a window started by hand would read neither).
        for number, dropped in enumerate(((TEST_CONSTANTS, TEST_MARKER), (TEST_MARKER,), (TEST_CONSTANTS,))):
            name = f"lane-noseam{number}"
            with self.subTest(dropped=dropped):
                env = {key: value for key, value in self.env(FAKE_AGENT_MODE="idle").items() if key not in dropped}
                env["LANE_HEAVY_LANE_BUDGET"] = "8"  # three starts in one home: never 13a's cap on a 2-core runner
                done = subprocess.run([sys.executable, str(LANE), "start", name, "--kind", "claude",
                                       "--cwd", str(self.cwd)], env=env, text=True, capture_output=True, timeout=90,
                                      check=False)
                self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence(name))
                new = next(call for call in self.calls() if call[:1] in (["new"], ["window"]) and name in call)
                self.assertEqual([word for word in new if word.startswith((f"{TEST_CONSTANTS}=", f"{TEST_MARKER}="))],
                                 [], new)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
