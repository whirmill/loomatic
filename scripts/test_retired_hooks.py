#!/usr/bin/env python3
"""Retired hook scripts leave the harness settings (#159): the foreground advice (mux/lib/foreground_advice.py), as
Claude Code's and Codex's syncs remove it (harness_config.drop_hook_matching, the merger's managed entries rule).

Each test drives a real sync plan (claude_config.plan, orchestration_config.plan) over a temporary home: the managed
invocations of the retired script go, in every form a sync wrote, unrelated hooks, matchers, keys and order stay,
emptied groups and events go, and an invocation the user edited stays and is reported."""
from __future__ import annotations

import contextlib
import io
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import claude_config
import orchestration_config

ROOT = Path(__file__).resolve().parents[1]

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
        """`groups` without the groups the sync manages (the lane guard's, the notifier's, the lane session's)."""
        managed = ("lane_authority.py", "mux_notify.py", "lane_session.py")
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
        for the retired script and for a kept managed one (the lane guard) alike."""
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


if __name__ == "__main__":
    unittest.main()
