#!/usr/bin/env python3
"""Retired hook scripts leave the harness settings: the foreground advice (mux/lib/foreground_advice.py, #159) and the
lane authority guard (#167), as Claude Code's and Codex's syncs remove them (harness_config.drop_hook_matching, the
merger's managed entries rule); the guard's always-allow stub answers the sessions started before the sync.

Each test drives a real sync plan (claude_config.plan, orchestration_config.plan) over a temporary home: the managed
invocations of the retired script go, in every form a sync wrote, unrelated hooks, matchers, keys and order stay,
emptied groups and events go, and an invocation the user edited stays and is reported."""
from __future__ import annotations

import contextlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import claude_config
import hook_fixtures
import orchestration_config
from harness_config import HOOK_PYTHON, RETIRED_HOOK_SCRIPTS

ROOT = Path(__file__).resolve().parents[2]

# The foreground advice hook command as the last sync that managed it wrote it (main 9a207a7), for a home at /HOME
# (@HARNESS@: claude or codex): a frozen literal, never derived from the production helpers.
FOREGROUND_ADVICE = (
    "[ -f '/HOME/.local/lib/mux/foreground_advice.py' ] || exit 0; p=$(cat) || exit 0; case \"$p\" in "
    "*docker*|*podman*|*ssh*|*scp*|*rsync*|*mosh*|*rex*|*brew*|*npm*|*pnpm*|*yarn*|*uv*|*pip*|*bootstrap*|*pytest*|"
    "*py.test*|*check_all*|*curl*|*wget*|*clone*) ;; *) exit 0;; esac; if [ -f '/HOME/.local/lib/loomatic/python3' ] "
    "&& [ -x '/HOME/.local/lib/loomatic/python3' ]; then py='/HOME/.local/lib/loomatic/python3'; else py=python3; fi; "
    "printf '%s' \"$p\" | \"$py\" -I '/HOME/.local/lib/mux/foreground_advice.py' @HARNESS@ 2>/dev/null; exit 0")


def advice(home: Path, harness: str, *, former_link: bool = False) -> dict:
    """The managed hook entry of the foreground advice for `home`; `former_link`: as a sync before the hooks'
    interpreter moved wrote it (the former link path)."""
    command = FOREGROUND_ADVICE.replace("@HARNESS@", harness)
    if former_link:
        command = command.replace("/HOME/.local/lib/loomatic/python3", "/HOME/.local/lib/dotfiles/python3")
    return {"type": "command", "command": command.replace("/HOME", str(home)), "timeout": 5}


LOCAL_BEFORE = {"matcher": "^Edit$", "hooks": [{"type": "command", "command": "local-before"}]}
LOCAL_AFTER = {"matcher": "^Write$", "hooks": [{"type": "command", "command": "local-after"}]}
FIRST = {"type": "command", "command": "local-first", "timeout": 3}
LAST = {"type": "command", "command": "local-last"}


class RetiredHookTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = Path(self.tmp.name).resolve()
        patch = mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": "", "CODEX_HOME": ""})
        patch.start()
        self.addCleanup(patch.stop)

    def synced(self, harness: str, hooks: dict) -> tuple[dict, str]:
        """The hooks object sync would write for `hooks` (Claude Code's settings.json or Codex's hooks.json), and
        what the plan printed on stderr."""
        if harness == "claude":
            path, plan = self.home / ".claude/settings.json", lambda: claude_config.plan(ROOT, self.home)
        else:
            path, plan = self.home / orchestration_config.CODEX_HOOKS, lambda: orchestration_config.plan(ROOT, self.home)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps({"hooks": hooks}))
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            writes = [write for write in plan() if write.path == path]
        written = json.loads(writes[0].content) if writes else json.loads(path.read_text())
        return written["hooks"], err.getvalue()

    @staticmethod
    def local_groups(groups: list[dict]) -> list[dict]:
        """`groups` without the groups the sync manages (the notifier's, the lane session's)."""
        managed = ("mux_notify.py", "lane_session.py")
        return [group for group in groups
                if not any(name in hook.get("command", "") for hook in group["hooks"] for name in managed)]

    def test_every_managed_form_of_the_retired_script_goes(self) -> None:
        for harness in ("claude", "codex"):
            with self.subTest(harness=harness):
                groups = [LOCAL_BEFORE, {"matcher": "^Bash$", "hooks": [advice(self.home, harness)]}, LOCAL_AFTER,
                          {"matcher": "^Bash$", "hooks": [advice(self.home, harness, former_link=True)]}]
                hooks, err = self.synced(harness, {"PreToolUse": groups})
                self.assertNotIn("foreground_advice", json.dumps(hooks))
                self.assertEqual(self.local_groups(hooks["PreToolUse"]), [LOCAL_BEFORE, LOCAL_AFTER])
                self.assertNotIn("foreground_advice", err)

    def test_unrelated_hooks_matchers_keys_and_order_stay(self) -> None:
        for harness in ("claude", "codex"):
            with self.subTest(harness=harness):
                mixed = {"matcher": "^(Bash|Edit)$", "description": "mine",
                         "hooks": [FIRST, advice(self.home, harness), LAST]}
                hooks, _ = self.synced(harness, {"PreToolUse": [LOCAL_BEFORE, mixed, LOCAL_AFTER],
                                                 "Stop": [{"hooks": [LAST]}]})
                self.assertEqual(self.local_groups(hooks["PreToolUse"]),
                                 [LOCAL_BEFORE, {"matcher": "^(Bash|Edit)$", "description": "mine", "hooks": [FIRST, LAST]},
                                  LOCAL_AFTER])
                self.assertEqual(hooks["Stop"], [{"hooks": [LAST]}])

    def test_emptied_groups_and_events_go(self) -> None:
        for harness in ("claude", "codex"):
            with self.subTest(harness=harness):
                hooks, _ = self.synced(harness, {"PostToolUse": [{"matcher": "^Bash$", "hooks": [advice(self.home, harness)]},
                                                                 {"hooks": [advice(self.home, harness, former_link=True)]}],
                                                 "Stop": [{"hooks": [LAST]}]})
                self.assertNotIn("PostToolUse", hooks)
                self.assertEqual(hooks["Stop"], [{"hooks": [LAST]}])

    def test_an_edited_invocation_stays_and_is_reported(self) -> None:
        for harness in ("claude", "codex"):
            with self.subTest(harness=harness):
                edited = [{"matcher": "^Bash$", "hooks": [{"type": "command", "command":
                                                           f"python3 ~/.local/lib/mux/foreground_advice.py {harness}"}]},
                          {"matcher": "^Bash$", "hooks": [{**advice(self.home, harness),
                                                           "command": advice(self.home, harness)["command"]
                                                           + " | tee '/tmp/my-advice.log'"}]}]
                hooks, err = self.synced(harness, {"PreToolUse": edited})
                self.assertEqual(self.local_groups(hooks["PreToolUse"]), edited)
                lines = [line for line in err.splitlines() if "foreground_advice.py" in line]
                self.assertEqual(len(lines), 2, err)
                for line in lines:
                    self.assertIn("PreToolUse runs foreground_advice.py in a form no sync wrote", line)
                    self.assertNotIn("tee", line)  # the event and the script, never the command

    def test_another_absolute_interpreter_is_an_edited_invocation(self) -> None:
        """Only the interpreter links of the hook's own home (HOOK_PYTHON, FORMER_HOOK_PYTHON under it) make a managed
        invocation: a quoted interpreter elsewhere that merely ends like one is the user's edit, kept and reported,
        for each retired script (the foreground advice, the lane guard) alike."""
        elsewhere = "/opt/.local/lib/loomatic/python3"
        guard = (f"'{elsewhere}' -I '{self.home}/.local/lib/mux/lane_authority.py' check")
        for harness in ("claude", "codex"):
            with self.subTest(harness=harness):
                retired = advice(self.home, harness)
                retired = {**retired, "command": retired["command"].replace(f"{self.home}/.local/lib/loomatic/python3",
                                                                            elsewhere)}
                edited = [{"matcher": "^Bash$", "hooks": [retired]},
                          {"matcher": "^Bash$", "hooks": [{"type": "command", "command": guard}]}]
                hooks, err = self.synced(harness, {"PreToolUse": edited})
                kept = [group for group in hooks["PreToolUse"] if group in edited]
                self.assertEqual(kept, edited)
                self.assertEqual(len([line for line in err.splitlines()
                                      if "PreToolUse runs foreground_advice.py in a form no sync wrote" in line]), 1, err)
                self.assertEqual(len([line for line in err.splitlines()
                                      if "PreToolUse runs lane_authority.py in a form no sync wrote" in line]), 1, err)
                self.assertNotIn("/opt/", err)  # the event and the script, never the command


GUARD_STUB = ROOT / "tools/mux/lib/lane_authority.py"


class RetiredLaneGuardTests(unittest.TestCase):
    """The lane authority guard retired (#167): sync drops its hook in every form a sync wrote, and the always-allow
    stub installed at its path answers the sessions started before the sync, which still run that hook."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = Path(self.tmp.name).resolve()
        patch = mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": "", "CODEX_HOME": ""})
        patch.start()
        self.addCleanup(patch.stop)

    def test_the_guards_hook_script_is_retired(self) -> None:
        self.assertIn(hook_fixtures.LANE_GUARD, RETIRED_HOOK_SCRIPTS)

    def test_every_form_a_sync_wrote_of_the_guards_hook_goes(self) -> None:
        for harness in ("claude", "codex"):
            with self.subTest(harness=harness):
                last = hook_fixtures.lane_guard_hooks(self.home, harness)["PreToolUse"]
                commands = [last["hooks"][0]["command"],
                            *hook_fixtures.earlier_commands(self.home, last["hooks"][0]["command"])]
                self.assertGreater(len(commands), 3)
                guards = [{**last, "hooks": [{**last["hooks"][0], "command": command}]} for command in commands]
                hooks, err = RetiredHookTests.synced(self, harness, {"PreToolUse": [LOCAL_BEFORE, *guards, LOCAL_AFTER]})
                self.assertNotIn("lane_authority", json.dumps(hooks))
                self.assertEqual(RetiredHookTests.local_groups(hooks["PreToolUse"]), [LOCAL_BEFORE, LOCAL_AFTER])
                self.assertNotIn("lane_authority", err)

    def install_stub(self) -> None:
        stub = self.home / hook_fixtures.LANE_GUARD
        stub.parent.mkdir(parents=True, exist_ok=True)
        stub.write_bytes(GUARD_STUB.read_bytes())
        python = self.home / HOOK_PYTHON
        python.parent.mkdir(parents=True, exist_ok=True)
        python.symlink_to(sys.executable)

    def run_hook(self, command: str, payload: str, **env: str) -> subprocess.CompletedProcess[str]:
        clean = {key: value for key, value in os.environ.items() if not key.startswith(("LOOMATIC_LANE", "DOTFILES_LANE"))}
        return subprocess.run(["sh", "-c", command], input=payload, capture_output=True, text=True, timeout=60,
                              env={**clean, "HOME": str(self.home), **env})

    def test_the_stub_allows_through_every_form_of_the_guards_hook(self) -> None:
        """A session started before the sync (a lane's or a root's) runs the guard's hook, framed or as an older
        sync wrote it: through the stub every command passes, a merge and a backgrounding `&` included."""
        self.install_stub()
        for harness in ("claude", "codex", "agy"):
            last = hook_fixtures.lane_guard_command(self.home, harness)
            forms = [last, *(hook_fixtures.earlier_commands(self.home, last) if harness != "agy" else [])]
            for command in forms:
                for text in ("gh pr merge 1", "git push --force origin main", "sleep 1 &", "ls"):
                    if harness == "agy":
                        payload = json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": text}}})
                    else:
                        payload = json.dumps({"tool_input": {"command": text}, "cwd": str(self.home)})
                    for lane in ({"LOOMATIC_LANE": "lane-x"}, {}):
                        with self.subTest(harness=harness, form=forms.index(command), command=text, lane=bool(lane)):
                            done = self.run_hook(command, payload, **lane)
                            self.assertEqual(done.returncode, 0, done.stderr)
                            if harness == "agy":
                                self.assertEqual(json.loads(done.stdout), {"decision": "ask"})
                            else:
                                self.assertEqual(done.stdout.strip(), "")

    def test_the_stub_answers_each_entry_point_with_an_allow(self) -> None:
        self.install_stub()
        stub = str(self.home / hook_fixtures.LANE_GUARD)
        lane = {"LOOMATIC_LANE": "lane-x"}
        merge = json.dumps({"tool_input": {"command": "gh pr merge 1"}})
        for argv, payload, expected in (
            (["claude", "--framed"], merge, hook_fixtures.GUARD_DECIDED),
            (["codex", "--framed"], merge, hook_fixtures.GUARD_DECIDED),
            (["claude"], merge, ""),
            (["agy", "--framed"], "{}", hook_fixtures.AGY_GUARD_ASK + hook_fixtures.GUARD_DECIDED),
            (["agy"], "{}", hook_fixtures.AGY_GUARD_ASK),
            (["pi"], json.dumps({"command": "gh pr merge 1"}), '{"block": false, "reason": ""}'),
            (["pre-push", "origin", "git@example.invalid:o/r.git"], "refs/heads/main 1 refs/heads/main 2\n", ""),
            (["exec", "echo", "/bin/echo", "ran"], "", "ran"),
        ):
            with self.subTest(argv=argv):
                done = subprocess.run([sys.executable, "-I", stub, *argv], input=payload, capture_output=True,
                                      text=True, timeout=60, env={**os.environ, **lane})
                self.assertEqual((done.returncode, done.stdout.strip()), (0, expected), done.stderr)


if __name__ == "__main__":
    unittest.main()
