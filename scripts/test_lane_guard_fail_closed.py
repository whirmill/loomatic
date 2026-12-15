#!/usr/bin/env python3
"""Principle 6, fail closed where a mistake is expensive: inside a lane, every lane guard path that used to let a
command through when the guard itself could not decide now refuses it, and a lane whose exec-time guard cannot be
set up never starts its harness; outside a lane (a coordinator) each keeps its neutral answer.

- The hook commands of Claude Code, Codex and Antigravity (scripts/harness_config.py lane_guard_command): a missing
  guard, a guard that crashes, exits non-zero, exits 0 without deciding (an empty file, no output) or answers anything
  but its framed decision (invalid, multi-line or foreign JSON); a prefilter whose cat, grep or sed fails; either lane
  name alone.
- The guard's own hook adapters (mux/lib/lane_auth/cli.py): a payload that is not JSON or names no command, an
  error while checking, a check past its deadline.
- Lane start: `lane-env` (Herdr's pane line, backend_herdr.lane_env_line) and Rex's lane runner.
- Sync replaces the hook commands an earlier sync wrote before this (hook_fixtures.before_fail_closed).

Pi's bridge has its own test (scripts/test_pi_lane_authority.mjs, section 5).
"""
from __future__ import annotations

import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
from gate_python import system_path  # noqa: E402
# Importing it loads the guard (lane_authority.py and its lane_auth package) by path, as the hooks run it.
from test_lane_authority import GUARD, clean_env, install_guard  # noqa: E402

import harness_config  # noqa: E402
import hook_fixtures  # noqa: E402
from harness_config import (  # noqa: E402
    GUARD_ABSENT, GUARD_DECIDED, GUARD_FAILED, HOOK_PYTHON, LANE_GUARD, PAYLOAD_UNREAD, lane_guard_command,
    lane_guard_problem,
)

CLI = sys.modules["lane_auth.cli"]  # the guard's hook adapters, as test_lane_authority loaded them
BROKEN_GUARDS = {
    "crash": "raise SystemExit(3)\n",
    "traceback": "raise RuntimeError('guard bug')\n",
    "garbage": "import sys\nsys.stdin.read()\nprint('not json')\n",
    "no decision": "import sys\nsys.stdin.read()\nprint('{}')\n",
    "truncated": "import sys\nsys.stdin.read()\nsys.stdout.write('{\"decision\": \"deny\", \"rea')\n",
    # Exit 0 without deciding: Claude Code and Codex read no output as an allow.
    "empty file": "",
    "silent": "import sys\nsys.stdin.read()\n",
    "blank line": "import sys\nsys.stdin.read()\nprint()\n",
}
_CLAUDE = '{{"hookSpecificOutput": {{"hookEventName": "PreToolUse", "permissionDecision": "{decision}", ' \
          '"permissionDecisionReason": {reason}}}}}'
_AGY = '{{"decision": "{decision}", "reason": {reason}}}'
# Framed answers (they end with GUARD_DECIDED, as a guard that decided) that are not the guard's decision: shaped like
# one to a shell pattern, but invalid, multi-line or foreign JSON, which a harness would fail open on.
FORGED_ANSWERS = {
    "unescaped quote": {form: form.format(decision="deny", reason='"x"y"') for form in (_CLAUDE, _AGY)},
    "bare reason": {form: form.format(decision="deny", reason="broken") for form in (_CLAUDE, _AGY)},
    "invalid escape": {form: form.format(decision="deny", reason='"x\\q"') for form in (_CLAUDE, _AGY)},
    "empty reason": {form: form.format(decision="deny", reason='""') for form in (_CLAUDE, _AGY)},
    "not a deny": {form: form.format(decision="allow", reason='"x"') for form in (_CLAUDE, _AGY)},
    "two answers": {form: form.format(decision="deny", reason='"x"') + "\n" + form.format(decision="allow", reason='"y"')
                    for form in (_CLAUDE, _AGY)},
    "extra key": {form: form.format(decision="deny", reason='"x", "extra": 1') for form in (_CLAUDE, _AGY)},
}


def forged_guard(answers: dict[str, str], *, framed: bool = True) -> str:
    """A guard printing answers[_CLAUDE] for Claude Code and Codex, answers[_AGY] for Antigravity."""
    token = GUARD_DECIDED if framed else ""
    table = {"claude": answers[_CLAUDE] + token, "codex": answers[_CLAUDE] + token, "agy": answers[_AGY] + token}
    return f"import sys\nsys.stdin.read()\nprint({table!r}[sys.argv[1]])\n"


class HookCommandsFailClosedTest(unittest.TestCase):
    """Claude Code, Codex and Antigravity: the managed hook command, run through sh as the harness runs it."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True)
        link.symlink_to(sys.executable)
        self.guard = self.home / LANE_GUARD

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def payload(self, harness: str, command: str) -> str:
        if harness == "agy":
            return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command,
                                                                              "Cwd": str(self.base)}}})
        return json.dumps({"tool_name": "Bash", "cwd": str(self.base), "tool_input": {"command": command}})

    def run_hook(self, harness: str, command: str, *, lane: bool | str, path: str | None = None,
                 payload: bytes | None = None, **env: str) -> subprocess.CompletedProcess[str]:
        """The hook through sh; `lane` True marks a lane with LOOMATIC_LANE, a name with that variable alone."""
        name = "LOOMATIC_LANE" if lane is True else lane
        marker = {name: "lane-x", f"{name}_ALLOW": ""} if name else {}
        extra = {"PATH": path} if path else {}
        done = subprocess.run(["sh", "-c", lane_guard_command(self.home, harness)],
                              input=payload if payload is not None else self.payload(harness, command).encode(),
                              capture_output=True, timeout=60,
                              env=clean_env(HOME=str(self.home), XDG_STATE_HOME=str(self.base / "state"), **marker,
                                            **extra, **env))
        return subprocess.CompletedProcess(done.args, done.returncode, done.stdout.decode(), done.stderr.decode())

    def failing_tools(self, **status: int) -> str:
        """PATH with each named tool (cat, grep, sed) replaced by one that exits with the given status without
        reading or printing anything, then the system directories."""
        tools = self.base / "failing-tools"
        shutil.rmtree(tools, ignore_errors=True)
        tools.mkdir()
        for name, code in status.items():
            (tools / name).write_text(f"#!/bin/sh\nexit {code}\n")
            (tools / name).chmod(0o755)
        return system_path(tools)

    def assertDenied(self, harness: str, result: subprocess.CompletedProcess[str], cause: str, label: str) -> None:
        line = lane_guard_problem(self.home, cause)
        if harness == "agy":
            self.assertEqual(result.returncode, 0, label)
            self.assertEqual(json.loads(result.stdout), {"decision": "deny", "reason": line}, label)
        else:  # exit 2 with the line on stderr: Claude Code's blocking error, a failed (blocked) Codex hook
            self.assertEqual((result.returncode, result.stdout), (2, ""), label)
            self.assertIn(line, result.stderr, label)

    def test_a_missing_guard_refuses_inside_a_lane_only(self) -> None:
        for harness in ("claude", "codex", "agy"):
            for command in ("gh pr merge 1", "sleep 1 &"):  # tier 1 (a capability keyword), tier 2 (`&`)
                self.assertDenied(harness, self.run_hook(harness, command, lane=True), GUARD_ABSENT,
                                  f"{harness} {command}")
            self.assertIn("bootstrap.py install", lane_guard_problem(self.home, GUARD_ABSENT))
            # A command the prefilter skips never needs the guard; a coordinator is never locked out.
            for command, lane in (("ls -la", True), ("sleep 1 &", False), ("gh pr merge 1", False)):
                result = self.run_hook(harness, command, lane=lane)
                self.assertEqual(result.returncode, 0, (harness, command, lane))
                self.assertEqual(result.stdout.strip(), '{"decision":"ask"}' if harness == "agy" else "",
                                 (harness, command, lane))

    def test_a_guard_that_cannot_decide_refuses_inside_a_lane_only(self) -> None:
        self.guard.parent.mkdir(parents=True)
        for name, source in BROKEN_GUARDS.items():
            self.guard.write_text(source)
            for harness in ("claude", "codex", "agy"):
                for command in ("gh pr merge 1", "sleep 1 &"):
                    self.assertDenied(harness, self.run_hook(harness, command, lane=True), GUARD_FAILED,
                                      f"{name}: {harness} {command}")
                outside = self.run_hook(harness, "sleep 1 &", lane=False)
                if harness == "agy":  # the neutral answer, or the guard's own output as before
                    self.assertEqual(outside.returncode, 0, (name, harness))
                    self.assertNotIn("Loomatic: the lane authority guard", outside.stdout)
                    if name in ("crash", "traceback"):
                        self.assertEqual(json.loads(outside.stdout), {"decision": "ask"}, (name, harness))
                else:  # the guard's own exit status, as before (Codex's onFailure blocks a non-zero one)
                    self.assertEqual(outside.returncode, {"crash": 3, "traceback": 1}.get(name, 0), (name, harness))
                    self.assertNotIn("Loomatic: the lane authority guard", outside.stderr)

    def test_a_forged_or_unframed_answer_refuses_inside_a_lane(self) -> None:
        """A guard that exits 0 with something shaped like its decision but not it (invalid, multi-line or foreign
        JSON, framed), or with its decision but without the token (a guard that never confirmed it decided), is
        refused: only the token alone, or a deny the recorded interpreter parses and prints again, passes."""
        self.guard.parent.mkdir(parents=True)
        valid = {_CLAUDE: _CLAUDE.format(decision="deny", reason='"no"'), _AGY: _AGY.format(decision="deny",
                                                                                              reason='"no"')}
        guards = {label: forged_guard(answers) for label, answers in FORGED_ANSWERS.items()}
        guards["unframed deny"] = forged_guard(valid, framed=False)
        for label, source in guards.items():
            self.guard.write_text(source)
            for harness in ("claude", "codex", "agy"):
                self.assertDenied(harness, self.run_hook(harness, "gh pr merge 1", lane=True), GUARD_FAILED,
                                  f"{label}: {harness}")
                outside = self.run_hook(harness, "sleep 1 &", lane=False)  # a coordinator: the guard's own answer
                self.assertEqual(outside.returncode, 0, (label, harness))
                self.assertNotIn(GUARD_DECIDED, outside.stdout, (label, harness))
                self.assertNotIn("Loomatic: the lane authority guard", outside.stdout + outside.stderr)
        # A valid framed deny passes, printed again as one line of JSON.
        self.guard.write_text(forged_guard(valid))
        for harness in ("claude", "codex", "agy"):
            denied = self.run_hook(harness, "gh pr merge 1", lane=True)
            self.assertEqual(denied.returncode, 0, (harness, denied.stderr))
            self.assertEqual(denied.stdout.count("\n"), 1, harness)
            self.assertEqual(json.loads(denied.stdout), json.loads(valid[_AGY if harness == "agy" else _CLAUDE]))

    def test_a_failing_prefilter_tool_never_skips_the_guard_inside_a_lane(self) -> None:
        """cat failing refuses; grep or sed failing (exit 2+) sends the command to the guard (here missing, so the
        refusal names it) instead of skipping it; a coordinator keeps the neutral answer."""
        neutral = {"agy": '{"decision":"ask"}', "claude": "", "codex": ""}
        for harness in ("claude", "codex", "agy"):
            unread = self.run_hook(harness, "gh pr merge 1", lane=True, path=self.failing_tools(cat=1))
            self.assertDenied(harness, unread, PAYLOAD_UNREAD, f"{harness} cat")
            outside = self.run_hook(harness, "gh pr merge 1", lane=False, path=self.failing_tools(cat=1))
            self.assertEqual((outside.returncode, outside.stdout.strip()), (0, neutral[harness]), harness)
            for failing in ({"grep": 2}, {"sed": 1}) if harness == "agy" else ({"grep": 2},):
                path = self.failing_tools(**failing)
                # `a && b` holds `&` but no backgrounding candidate: skipped when grep answers, never when it fails.
                inside = self.run_hook(harness, "a && b", lane=True, path=path)
                self.assertDenied(harness, inside, GUARD_ABSENT, f"{harness} {failing}")
                outside = self.run_hook(harness, "a && b", lane=False, path=path)
                self.assertEqual((outside.returncode, outside.stdout.strip()), (0, neutral[harness]),
                                 (harness, failing))
            self.assertEqual(self.run_hook(harness, "a && b", lane=True).stdout.strip(), neutral[harness], harness)

    def test_bytes_that_are_no_utf8_never_skip_the_guard(self) -> None:
        """grep and sed run with LC_ALL=C: under a UTF-8 locale BSD grep misses a candidate after a byte that is no
        UTF-8 and BSD sed fails on it, which skipped the guard."""
        for harness in ("claude", "codex", "agy"):
            payload = self.payload(harness, "PLACEHOLDER sleep 1 &").encode().replace(b"PLACEHOLDER", b"\xff")
            result = self.run_hook(harness, "", lane=True, payload=payload, LC_ALL="en_US.UTF-8")
            self.assertDenied(harness, result, GUARD_ABSENT, harness)

    def test_the_lane_name_alone_fails_closed(self) -> None:
        """LOOMATIC_LANE alone (no allow list, no shims) is a lane: a missing or silent guard refuses."""
        for marker in ("LOOMATIC_LANE",):
            for harness in ("claude", "codex", "agy"):
                self.assertDenied(harness, self.run_hook(harness, "gh pr merge 1", lane=marker), GUARD_ABSENT,
                                  f"{marker} {harness} missing")
        self.guard.parent.mkdir(parents=True)
        self.guard.write_text(BROKEN_GUARDS["silent"])
        for marker in ("LOOMATIC_LANE",):
            for harness in ("claude", "codex", "agy"):
                self.assertDenied(harness, self.run_hook(harness, "gh pr merge 1", lane=marker), GUARD_FAILED,
                                  f"{marker} {harness} silent")

    def test_the_real_guard_still_answers_through_the_check(self) -> None:
        install_guard(self.guard)
        for harness in ("claude", "codex", "agy"):
            denied = self.run_hook(harness, "gh pr merge 1", lane=True)
            self.assertEqual(denied.returncode, 0, (harness, denied.stderr))
            body = json.loads(denied.stdout)
            reason = body["reason"] if harness == "agy" else body["hookSpecificOutput"]["permissionDecisionReason"]
            self.assertIn("the merge capability", reason)
            allowed = self.run_hook(harness, 'echo "merge later"', lane=True)  # a keyword, no capability
            self.assertEqual(allowed.returncode, 0, (harness, allowed.stderr))
            self.assertEqual(allowed.stdout.strip(), '{"decision": "ask"}' if harness == "agy" else "", harness)

    def test_sync_replaces_the_hooks_an_earlier_sync_wrote(self) -> None:
        """The hook commands of the lane's rename (either lane name), and before them those before this change (a
        missing guard exits 0; a bare python3 for the notifier), are earlier forms sync drops (the managed entries
        rule, drop_hook_matching), and their pre-rename and pre-move forms still are."""
        home = self.home
        dual = hook_fixtures.dual_lane_command
        for harness in ("claude", "codex"):
            old = dual(hook_fixtures.pre_fail_closed_guard_command(home, harness))
            self.assertTrue(old.startswith(f"[ -f '{home / LANE_GUARD}' ] || exit 0; p=$(cat); "), old)
            current = harness_config.lane_guard_command(home, harness)
            forms = hook_fixtures.earlier_commands(home, current)
            self.assertEqual(forms[:2], [dual(current), old])
            self.assertIn(hook_fixtures.former_lane_command(old), forms)
            self.assertIn(hook_fixtures.legacy_hook_command(home, old), forms)
            stale = {"PreToolUse": [{"matcher": "^Bash$", "hooks": [{"type": "command", "command": form}]}
                                    for form in forms]}
            self.assertEqual(harness_config.drop_hook_matching(stale, home / LANE_GUARD, home=home, keep=[current]), {})
        old_notify = hook_fixtures.pre_fail_closed_notify_command(home, "claude")
        self.assertIn(f"python3 '{home / harness_config.NOTIFIER}' hook claude", old_notify)
        current = harness_config.notify_command(home, "claude")
        forms = hook_fixtures.earlier_commands(home, current)
        self.assertEqual(forms[:2], [dual(current), dual(old_notify)])
        stale = {"PreToolUse": [{"matcher": "^AskUserQuestion$", "hooks": [{"type": "command", "command": form}]}
                                for form in forms]}
        self.assertEqual(harness_config.drop_hook_matching(stale, home / harness_config.NOTIFIER, home=home, keep=[current]), {})

    def test_fable_b13_accept_keyword_prefilter_routes_glab_mr_accept(self) -> None:
        """fable-b #13: the hooks' keyword prefilter must know `accept` so `glab mr accept` reaches the guard."""
        command = "glab mr accept 1"
        for harness in ("claude", "codex", "agy"):
            with self.subTest(harness=harness, mode="missing-guard"):
                self.assertDenied(harness, self.run_hook(harness, command, lane=True), GUARD_ABSENT,
                                  f"{harness} {command} missing guard")
        install_guard(self.guard)
        for harness in ("claude", "codex", "agy"):
            with self.subTest(harness=harness, mode="real-guard"):
                result = self.run_hook(harness, command, lane=True)
                self.assertEqual(result.returncode, 0, (harness, result.stderr))
                self.assertTrue(result.stdout.strip(), f"{harness} prefilter skipped {command!r}")
                body = json.loads(result.stdout)
                if harness == "agy":
                    self.assertEqual(body.get("decision"), "deny", (harness, body))
                    self.assertIn("merge", body.get("reason", ""), (harness, body))
                else:
                    out = body["hookSpecificOutput"]
                    self.assertEqual(out.get("permissionDecision"), "deny", (harness, body))
                    self.assertIn("merge", out.get("permissionDecisionReason", ""), (harness, body))


class NotifierInterpreterTest(unittest.TestCase):
    """The root notifier's hooks run mux_notify.py on the recorded interpreter, never the python3 on PATH."""

    def test_the_notify_hooks_name_the_recorded_interpreter(self) -> None:
        home = Path("/home/example")
        for harness in ("claude", "codex", "agy"):
            command = harness_config.notify_command(home, harness)
            self.assertIn(f"'{home / HOOK_PYTHON}' '{home / harness_config.NOTIFIER}' hook {harness}", command)
            self.assertNotIn("python3 '", command.replace(f"'{home / HOOK_PYTHON}'", ""))
        import tomllib
        codex = tomllib.loads((ROOT / "codex/.codex/config.toml").read_text())["notify"][2]
        self.assertIn('py="$HOME/.local/lib/loomatic/python3"', codex)
        self.assertIn('exec "$py" "$f" hook codex', codex)
        self.assertNotIn("exec python3", codex)

    def test_without_the_recorded_interpreter_nothing_runs(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp).resolve()
            home = base / "home"
            notifier = home / harness_config.NOTIFIER
            notifier.parent.mkdir(parents=True)
            ran = base / "ran"
            notifier.write_text(f"open({str(ran)!r}, 'w').close()\n")
            (home / ".config/mux").mkdir(parents=True)
            (home / ".config/mux/notify.toml").write_text("enabled = true\n")
            spy = base / "bin"  # a python3 first on PATH that would run it
            spy.mkdir()
            (spy / "python3").write_text(f"#!/bin/sh\nexec '{sys.executable}' \"$@\"\n")
            (spy / "python3").chmod(0o755)
            env = {"HOME": str(home), "PATH": system_path(spy), "XDG_CONFIG_HOME": str(home / ".config")}
            import tomllib
            # Codex's `notify` (codex/.codex/config.toml), run as Codex runs it: its argv, the payload appended.
            codex = tomllib.loads((ROOT / "codex/.codex/config.toml").read_text())["notify"]
            argv = {harness: ["sh", "-c", harness_config.notify_command(home, harness)] for harness in ("claude", "agy")}
            argv["codex"] = [*codex, '{"type": "agent-turn-complete"}']
            for harness, command in argv.items():
                done = subprocess.run(command, input="{}", capture_output=True, text=True, env=env, timeout=30)
                self.assertEqual(done.returncode, 0, harness)
                self.assertFalse(ran.exists(), f"{harness}: a bare python3 ran the notifier")
            (home / HOOK_PYTHON).parent.mkdir(parents=True)
            (home / HOOK_PYTHON).symlink_to(sys.executable)
            for harness, command in argv.items():
                ran.unlink(missing_ok=True)
                done = subprocess.run(command, input="{}", capture_output=True, text=True, env=env, timeout=30)
                self.assertEqual(done.returncode, 0, harness)
                self.assertTrue(ran.exists(), f"{harness}: the recorded interpreter runs the notifier")


class GuardAdapterFailClosedTest(unittest.TestCase):
    """The guard's hook adapters (lane_authority.py claude|codex|agy|pi) when they cannot decide."""

    def run_guard(self, harness: str, payload: str, *, lane: bool) -> subprocess.CompletedProcess[str]:
        marker = {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": ""} if lane else {}
        with tempfile.TemporaryDirectory() as tmp:
            return subprocess.run([sys.executable, "-I", "-B", str(GUARD), harness], input=payload,
                                  capture_output=True, text=True, timeout=60,
                                  env=clean_env(HOME=tmp, XDG_STATE_HOME=tmp, **marker))

    @staticmethod
    def decision(harness: str, stdout: str) -> str | None:
        """The refusal a harness reads from the adapter's output (None: allowed)."""
        if harness in ("claude", "codex"):
            return json.loads(stdout)["hookSpecificOutput"]["permissionDecisionReason"] if stdout.strip() else None
        body = json.loads(stdout)
        if harness == "agy":
            return body["reason"] if body["decision"] == "deny" else None
        return body["reason"] if body["block"] else None

    def test_an_unreadable_payload_or_one_without_a_command_refuses_inside_a_lane(self) -> None:
        cases = {"not JSON": ("{not json", "could not read the hook's payload"),
                 "no command": ('{"tool_input": {"cmd_renamed": "gh pr merge 1"}}', "found no command"),
                 "a list": ("[]", "found no command")}
        for harness in ("claude", "codex", "agy", "pi"):
            for label, (payload, cause) in cases.items():
                inside = self.run_guard(harness, payload, lane=True)
                self.assertEqual(inside.returncode, 0, (harness, label, inside.stderr))
                reason = self.decision(harness, inside.stdout)
                self.assertIsNotNone(reason, (harness, label))
                self.assertIn(cause, reason or "")
                self.assertIn("fail closed", reason or "")
                outside = self.run_guard(harness, payload, lane=False)
                self.assertEqual(outside.returncode, 0, (harness, label, outside.stderr))
                self.assertIsNone(self.decision(harness, outside.stdout), (harness, label))

    def checked(self, lane: bool, payload: str = '{"tool_input": {"command": "gh pr merge 1"}}') -> str | None:
        with unittest.mock.patch.object(sys, "stdin", io.StringIO(payload)):
            return CLI.checked_reason("claude", lane)

    def test_an_error_while_checking_refuses_inside_a_lane(self) -> None:
        def broken(*args: object, **kwargs: object) -> str | None:
            raise RuntimeError("guard bug")
        with unittest.mock.patch.object(CLI, "refusal_reason", broken):
            self.assertIn("it failed while checking this command", self.checked(lane=True) or "")
            self.assertIsNone(self.checked(lane=False))

    def test_a_check_past_the_deadline_refuses_inside_a_lane(self) -> None:
        """A hung check (a git or multiplexer call) is cut at GUARD_DEADLINE_S, below the hooks' 15 s timeout,
        and refused, even when the code it interrupts swallows the timer's exception."""
        self.assertLess(CLI.GUARD_DEADLINE_S, 15)

        def hung(*args: object, **kwargs: object) -> str | None:
            time.sleep(5)
            return None

        def swallowing(*args: object, **kwargs: object) -> str | None:
            try:
                time.sleep(5)
            except Exception:  # noqa: BLE001 - what a permissive except in the guard would do
                return None
            return None
        for check in (hung, swallowing):
            with unittest.mock.patch.object(CLI, "refusal_reason", check), \
                    unittest.mock.patch.object(CLI, "GUARD_DEADLINE_S", 0.2):
                started = time.monotonic()
                reason = self.checked(lane=True)
                self.assertLess(time.monotonic() - started, 3, check.__name__)
                self.assertIn("did not finish within 0.2 s", reason or "", check.__name__)
        # A real hung subprocess (a git or multiplexer call), in a check that catches Exception and goes on to a
        # second one: the deadline is a BaseException, so no `except Exception` swallows it and runs on past the
        # one-shot timer, and subprocess.run's teardown kills the child it interrupted.
        with tempfile.TemporaryDirectory() as tmp:
            pids = Path(tmp) / "pids"

            def hung_calls(*args: object, **kwargs: object) -> str | None:
                for _ in range(2):
                    try:
                        subprocess.run([sys.executable, "-c", f"import os, time\nwith open({str(pids)!r}, 'a') as f: "
                                        "f.write(f'{os.getpid()}\\n')\ntime.sleep(30)"], check=False)
                    except Exception:  # noqa: BLE001 - what a permissive except in the guard would do
                        continue
                return None
            with unittest.mock.patch.object(CLI, "refusal_reason", hung_calls), \
                    unittest.mock.patch.object(CLI, "GUARD_DEADLINE_S", 0.5):
                started = time.monotonic()
                reason = self.checked(lane=True)
                elapsed = time.monotonic() - started
            self.assertIn("did not finish within 0.5 s", reason or "")
            self.assertLess(elapsed, 5, "the deadline cut the first call and nothing ran on")
            started_pids = [int(line) for line in pids.read_text().split()] if pids.exists() else []
            self.assertLessEqual(len(started_pids), 1, "a second hung call started after the deadline")
            for pid in started_pids:
                with self.assertRaises(ProcessLookupError, msg="the interrupted child still runs"):
                    os.kill(pid, 0)
        # No timer outside a lane: a coordinator's check is never cut (nor refused).
        with unittest.mock.patch.object(CLI, "refusal_reason", lambda *a, **k: None), \
                unittest.mock.patch.object(CLI, "GUARD_DEADLINE_S", 0.01):
            self.assertIsNone(self.checked(lane=False))


def runner_layout(base: Path, guard: str) -> Path:
    """A mux lib directory holding the Rex lane runner and, per `guard`, no guard, a guard without
    lane_exec_setup (an older one), one that fails to load, the real guard without its shims, or the real one."""
    lib = base / "lib"
    (lib / "mux_rex").mkdir(parents=True)
    shutil.copy2(ROOT / "mux/lib/mux_rex/lane_runner.py", lib / "mux_rex/lane_runner.py")
    if guard == "older":
        (lib / "lane_authority.py").write_text("def lane_exec_env(environ):\n    return {}\n")
    elif guard == "broken":
        (lib / "lane_authority.py").write_text("raise ImportError('half-installed')\n")
    elif guard in ("no shims", "real"):
        install_guard(lib / "lane_authority.py")
        if guard == "real":
            shutil.copytree(ROOT / "mux/lib/mux_lane/shims", lib / "mux_lane/shims")
    return lib / "mux_rex/lane_runner.py"


class LaneStartFailClosedTest(unittest.TestCase):
    """A lane whose exec-time guard cannot be set up never starts its harness, on Rex and on Herdr."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def test_lane_env_refuses_inside_a_lane_when_the_guard_cannot_be_set_up(self) -> None:
        lib = self.base / "lib"
        install_guard(lib / "lane_authority.py")  # no mux_lane/shims beside it
        env = {"PATH": system_path(), "HOME": str(self.base)}
        inside = subprocess.run([sys.executable, "-I", "-B", str(lib / "lane_authority.py"), "lane-env"],
                                capture_output=True, text=True, env={**env, "LOOMATIC_LANE": "lane-x"}, timeout=30)
        self.assertEqual((inside.returncode, inside.stdout), (1, ""))
        self.assertIn("lane-env: cannot set up the lane's exec-time guard", inside.stderr)
        self.assertIn("missing in", inside.stderr)
        self.assertIn("bootstrap.py install", inside.stderr)
        outside = subprocess.run([sys.executable, "-I", "-B", str(lib / "lane_authority.py"), "lane-env"],
                                 capture_output=True, text=True, env=env, timeout=30)
        self.assertEqual((outside.returncode, outside.stdout), (0, ""))
        complete = subprocess.run([sys.executable, "-I", "-B", str(GUARD), "lane-env"], capture_output=True,
                                  text=True, env={**env, "LOOMATIC_LANE": "lane-x"}, timeout=30)
        self.assertEqual(complete.returncode, 0, complete.stderr)
        self.assertIn("export LOOMATIC_LANE_SHIMS=", complete.stdout)

    def run_runner(self, runner: Path) -> tuple[subprocess.CompletedProcess[str], Path, Path]:
        state = self.base / "state"
        (state / "lane").mkdir(parents=True, exist_ok=True)
        (state / "lane/lane-x.lane").write_text(json.dumps({"generation": "g1"}))
        ran = self.base / "harness-ran"
        ran.unlink(missing_ok=True)
        env = {"PATH": system_path(), "HOME": str(self.base), "XDG_STATE_HOME": str(state),
               "LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": "", "LANE_START_READY_S": "5",
               "SHELL": "/usr/bin/true"}  # the login shell the runner execs after the harness
        done = subprocess.run([sys.executable, "-B", str(runner), "lane-x", "--generation", "g1", "--",
                               "/bin/sh", "-c", f"touch '{ran}'"], capture_output=True, text=True, env=env,
                              timeout=60, stdin=subprocess.DEVNULL, start_new_session=True)
        return done, ran, state / "lane/lane-x.log"

    def test_rex_runner_refuses_to_start_the_harness(self) -> None:
        for guard in ("missing", "older", "broken", "no shims"):
            with self.subTest(guard=guard):
                shutil.rmtree(self.base / "lib", ignore_errors=True)
                done, ran, log = self.run_runner(runner_layout(self.base, guard))
                self.assertEqual(done.returncode, 1, done.stderr)
                self.assertFalse(ran.exists(), "the harness ran without its exec-time guard")
                self.assertIn("cannot set up the lane's exec-time guard", done.stderr)
                self.assertIn("nothing started (fail closed)", done.stderr)
                self.assertIn("exec-time guard not set up, nothing started", log.read_text())
        shutil.rmtree(self.base / "lib")
        done, ran, _ = self.run_runner(runner_layout(self.base, "real"))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertTrue(ran.exists(), "a lane with its guard starts its harness")

    def herdr(self) -> tuple[object, object]:
        sys.path.insert(0, str(ROOT / "mux/lib"))
        try:
            from mux_lane import backend_herdr, ctx
        finally:
            sys.path.remove(str(ROOT / "mux/lib"))
        return backend_herdr, ctx

    def test_herdr_start_line_exits_the_shell_before_the_harness(self) -> None:
        backend, ctx = self.herdr()
        logs = self.base / "logs"
        logs.mkdir()
        pwned = self.base / "pwned"
        shims = self.base / "shims"
        shims.mkdir()
        fakes = {"fails": "import sys\nprint('boom', file=sys.stderr)\nraise SystemExit(1)\n",
                 "silent": "pass\n",  # a guard that predates lane-env prints nothing
                 # Output that is not only lane-env's own exports: never eval'd.
                 "blank": "print('   ')\n",
                 "comment": "print('# nothing to export')\n",
                 "injection": f"print('export LOOMATIC_LANE_SHIMS={shims}; touch {pwned}')\n",
                 "foreign variable": f"print('export LOOMATIC_LANE_SHIMS={shims}')\nprint('export LD_PRELOAD=/x')\n",
                 "command substitution": f"print('export LOOMATIC_LANE_SHIMS=\"$(touch {pwned})\"')\n",
                 # Its own exports, but no shims directory after them.
                 "no shims set": "print('export LOOMATIC_LANE_PYTHON=/usr/bin/python3')\n",
                 "missing shims": "print('export LOOMATIC_LANE_SHIMS=/nonexistent/shims')\n"}
        cases: dict[str, Path] = {}
        for name, source in fakes.items():
            cases[name] = self.base / f"{name}.py"
            cases[name].write_text(source)
        lib = self.base / "lib"
        install_guard(lib / "lane_authority.py")  # without its shims: lane-env exits 1
        cases["no shims"] = lib / "lane_authority.py"
        cases["real"] = GUARD
        before = ctx.MACHINE
        try:
            shells = ["sh", *(shell for shell in ("/bin/zsh", "/bin/bash") if Path(shell).exists())]
            for name, script in cases.items():
                for shell in shells:  # a pane's shell: zsh or bash, as sh
                    with self.subTest(guard=name, shell=shell):
                        log = logs / "lane-q.log"
                        log.unlink(missing_ok=True)
                        ctx.MACHINE = {"label": "peer", "guard": {"python": sys.executable, "path": str(script),
                                                                  "log_dir": str(logs), "lane_env_checked": True}}
                        line = backend.lane_env_line("lane-q")
                        done = subprocess.run([shell, "-c", f'{line}; echo "STARTED $LOOMATIC_LANE_SHIMS"'],
                                              capture_output=True, text=True, timeout=30,
                                              env={"PATH": system_path(), "HOME": str(self.base),
                                                   "LOOMATIC_LANE": "lane-q"})
                        if name == "real":
                            self.assertEqual(done.returncode, 0, done.stderr)
                            self.assertIn("STARTED /", done.stdout)
                            continue
                        self.assertEqual((done.returncode, done.stdout), (1, ""), name)
                        self.assertIn(backend.GUARD_SETUP_FAILED, done.stderr)
                        self.assertIn(backend.GUARD_SETUP_FAILED, log.read_text())
                        self.assertFalse(pwned.exists(), f"{name}: lane-env's output ran as shell code")
                        if name == "no shims":
                            self.assertIn("lane-env: cannot set up the lane's exec-time guard", log.read_text())
            # A peer that reported no guard: refused, never a python3 on its PATH (here one that would print a
            # complete-looking export and a guard file that exists).
            fake = self.base / "bin"
            fake.mkdir()
            (fake / "python3").write_text(f"#!/bin/sh\necho 'export LOOMATIC_LANE_SHIMS={shims}'\n")
            (fake / "python3").chmod(0o755)
            installed = self.base / ".local/lib/mux/lane_authority.py"
            installed.parent.mkdir(parents=True)
            installed.write_text("")
            for machine in ("peer", {"label": "peer"}, {"label": "peer", "guard": {"python": "python3", "path": "x"}}):
                ctx.MACHINE = machine
                done = subprocess.run(["sh", "-c", f"{backend.lane_env_line()}; echo STARTED"], capture_output=True,
                                      text=True, timeout=30, env={"PATH": system_path(fake), "HOME": str(self.base),
                                                                  "LOOMATIC_LANE": "lane-q"})
                self.assertEqual((done.returncode, done.stdout), (1, ""), machine)
                self.assertIn(backend.GUARD_SETUP_FAILED, done.stderr)
            # A peer whose guard predates the complete check (its record has valid absolute paths but no
            # lane_env_checked): its lane-env exports the shims directory without checking each shim, here one
            # with no git shim, as origin/main's lane_exec_env did. Refused before its lane-env runs.
            old_peer = self.base / "old-peer-lane-env.py"
            self.assertFalse((shims / "git").exists())
            ran = self.base / "old-lane-env-ran"
            old_peer.write_text(f"open({str(ran)!r}, 'w').close()\nprint('export LOOMATIC_LANE_SHIMS={shims}')\n")
            for guard in ({"python": sys.executable, "path": str(old_peer), "log_dir": str(logs)},
                          {"python": sys.executable, "path": str(old_peer), "log_dir": str(logs),
                           "lane_env_checked": "true"}):
                ctx.MACHINE = {"label": "peer", "guard": guard}
                done = subprocess.run(["sh", "-c", f'{backend.lane_env_line("lane-q")}; echo STARTED'],
                                      capture_output=True, text=True, timeout=30,
                                      env={"PATH": system_path(), "HOME": str(self.base), "LOOMATIC_LANE": "lane-q"})
                self.assertEqual((done.returncode, done.stdout), (1, ""), guard)
                self.assertIn(backend.GUARD_SETUP_FAILED, done.stderr)
                self.assertFalse(ran.exists(), "an older peer's lane-env ran")
                self.assertFalse(backend.valid_guard(guard))
                self.assertIn("predates the complete exec-time guard check", backend.guard_refusal(guard, "peer"))
            self.assertTrue(backend.valid_guard({**guard, "lane_env_checked": True}))
        finally:
            ctx.MACHINE = before

    def test_herdr_start_names_the_guard_when_the_shell_is_gone(self) -> None:
        backend, _ = self.herdr()

        def agent_start(*args: str, local: bool = False) -> dict:
            raise backend.LaneError("herdr agent start failed (pane_not_found)")
        with unittest.mock.patch.object(backend, "pane_run", lambda pane, command: None), \
                unittest.mock.patch.object(backend, "herdr_json", agent_start):
            with self.assertRaises(backend.LaneError) as raised:
                backend.HerdrBackend().start_agent("lane-q", "claude", "w1:p2", {"LOOMATIC_LANE": "lane-q"},
                                                   ["claude"])
        self.assertIn("(pane_not_found): the lane's shell exited before its harness started", str(raised.exception))
        self.assertIn(backend.GUARD_SETUP_FAILED, str(raised.exception))


if __name__ == "__main__":
    unittest.main()
