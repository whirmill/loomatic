#!/usr/bin/env python3
"""The root notifier (tools/mux/lib/mux_notify.py, docs/notify.md) against a fake ntfy server on 127.0.0.1.

`mux notify on|off|status|test` (off by default, the token never in the config or the output, refused in a lane);
the hook commands the installers write for Claude Code and Antigravity and the `notify` program of Codex's
baseline, each run as its harness runs it: a root session delivers its question, a lane (LOOMATIC_LANE) sends
nothing; the detached sender (the hook returns before the server answers); an error logged once; the text bound;
where a root runs (a Herdr pane, which wins over an inherited Rex block, or a Rex block). Pi's bridge is test_pi_root_notify.mjs. Temporary HOME and state
only: no real server, no network beyond 127.0.0.1.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[4]
import harness_config  # noqa: E402
import mux_notify  # noqa: E402
from gate_python import system_path  # noqa: E402

MUX = ROOT / "tools/mux/bin/mux"
NOTIFIER = ROOT / "tools/mux/lib/mux_notify.py"
TOKEN = "tk_test_secret_value"


class FakeNtfy:
    """An ntfy stand-in: records each publish (path, headers, JSON body); `status` and `delay` shape the answer."""

    def __init__(self) -> None:
        self.requests: list[dict] = []
        self.status = 200
        self.delay = 0.0
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:  # noqa: N802 - http.server's name
                length = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(length)
                if owner.delay:
                    time.sleep(owner.delay)
                owner.requests.append({"path": self.path, "headers": dict(self.headers),
                                       "body": json.loads(body or b"{}"), "time": time.monotonic()})
                self.send_response(owner.status)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b'{"id":"x"}')

            def log_message(self, *_: object) -> None:
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()

    def wait(self, count: int, timeout: float = 10) -> None:
        deadline = time.monotonic() + timeout
        while len(self.requests) < count and time.monotonic() < deadline:
            time.sleep(0.05)


class NotifyTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="mux-notify-"))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.home = self.tmp / "home"
        (self.home / ".local/lib/mux").mkdir(parents=True)
        shutil.copy2(NOTIFIER, self.home / harness_config.NOTIFIER)  # where the mux component installs it
        shutil.copy2(NOTIFIER.with_name("mux_shared.py"), self.home / ".local/lib/mux/mux_shared.py")  # and beside it
        # the provider interface and both providers, which name the root's terminal (describe)
        shutil.copy2(NOTIFIER.with_name("mux_provider.py"), self.home / ".local/lib/mux/mux_provider.py")
        for package in ("mux_rex", "mux_herdr"):
            shutil.copytree(NOTIFIER.with_name(package), self.home / ".local/lib/mux" / package,
                            ignore=shutil.ignore_patterns("__pycache__"))
        # The interpreter every install records: the hooks run the notifier on it, never a python3 on PATH.
        (self.home / harness_config.HOOK_PYTHON).parent.mkdir(parents=True)
        (self.home / harness_config.HOOK_PYTHON).symlink_to(sys.executable)
        self.state = self.tmp / "state"
        self.bin = self.tmp / "bin"  # a rex that knows no block: never the machine's own Rex
        self.bin.mkdir()
        (self.bin / "rex").write_text("#!/bin/sh\nexit 1\n")
        (self.bin / "rex").chmod(0o755)
        self.ntfy = FakeNtfy()
        self.addCleanup(self.ntfy.close)

    def env(self, **extra: str) -> dict[str, str]:
        env = {"HOME": str(self.home), "PATH": f"{self.bin}:{os.environ.get('PATH', system_path())}",
               "XDG_STATE_HOME": str(self.state),
               "LANG": "C.UTF-8", "MUX_NOTIFY_SYNC": "1", "MUX_BACKEND": "rex"}
        env.update(extra)
        return {key: value for key, value in env.items() if value != ""}

    def mux(self, *args: str, **extra: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(MUX), "notify", *args], env=self.env(**extra), text=True,
                              capture_output=True, timeout=30, check=False)

    def switch_on(self, **extra: str) -> None:
        done = self.mux("on", "--server", self.ntfy.url, "--topic", "loomatic-test", **extra)
        self.assertEqual(done.returncode, 0, done.stderr)

    def config_file(self) -> Path:
        return self.home / ".config/mux/notify.toml"

    def sh(self, command: str, payload: str, **extra: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(["sh", "-c", command], input=payload, env=self.env(**extra), text=True,
                              capture_output=True, timeout=30, check=False)

    # the command ------------------------------------------------------------------------------------

    def test_off_by_default_then_on_status_test_off(self) -> None:
        status = self.mux("status")
        self.assertEqual(status.returncode, 0, status.stderr)
        self.assertIn("mux notify: off (not configured", status.stdout)
        self.assertEqual(self.mux("test").returncode, 2)  # no server, no topic: nothing to try
        refused = self.mux("on")
        self.assertEqual(refused.returncode, 2)
        self.assertIn("server must be an http(s) URL", refused.stderr)
        self.assertFalse(self.config_file().exists())
        self.switch_on(NTFY_TOKEN=TOKEN)
        text = self.config_file().read_text()
        self.assertEqual(self.config_file().stat().st_mode & 0o777, 0o600)
        self.assertNotIn(TOKEN, text)
        data = tomllib.loads(text)
        self.assertEqual((data["enabled"], data["server"], data["topic"], data["token_env"]),
                         (True, self.ntfy.url, "loomatic-test", "NTFY_TOKEN"))
        report = json.loads(self.mux("status", "--json", NTFY_TOKEN=TOKEN).stdout)
        self.assertEqual((report["enabled"], report["server_host"], report["topic"], report["token"]),
                         (True, "127.0.0.1", "loo…", "found"))
        shown = self.mux("status", NTFY_TOKEN=TOKEN)
        self.assertNotIn(TOKEN, shown.stdout + shown.stderr)
        self.assertNotIn("loomatic-test", shown.stdout)
        tested = self.mux("test", NTFY_TOKEN=TOKEN)
        self.assertEqual(tested.returncode, 0, tested.stderr)
        self.assertEqual(len(self.ntfy.requests), 1)
        sent = self.ntfy.requests[0]
        self.assertEqual(sent["path"], "/")
        self.assertEqual(sent["body"]["topic"], "loomatic-test")
        self.assertEqual(sent["body"]["title"], "mux notify test")
        self.assertEqual(sent["headers"].get("Authorization"), f"Bearer {TOKEN}")
        self.assertEqual(self.mux("off").returncode, 0)
        self.assertFalse(tomllib.loads(self.config_file().read_text())["enabled"])
        self.assertIn("mux notify: off, server 127.0.0.1", self.mux("status").stdout)

    def test_token_from_secrets_zsh_never_evaluated(self) -> None:
        secrets = self.home / ".config/zsh/secrets.zsh"
        secrets.parent.mkdir(parents=True)
        secrets.write_text(f"export OTHER=1\nexport NTFY_TOKEN='{TOKEN}'\n")
        self.switch_on()
        self.assertEqual(self.mux("test").returncode, 0)
        self.assertEqual(self.ntfy.requests[-1]["headers"].get("Authorization"), f"Bearer {TOKEN}")
        secrets.write_text('export NTFY_TOKEN="$(cat /etc/hostname)"\n')  # not a literal: never run, never sent
        self.assertEqual(self.mux("test").returncode, 0)
        self.assertNotIn("Authorization", self.ntfy.requests[-1]["headers"])

    def test_the_command_refuses_in_a_lane_except_status(self) -> None:
        for name in ("LOOMATIC_LANE",):
            for action in (["on", "--server", self.ntfy.url, "--topic", "t"], ["off"], ["test"]):
                done = self.mux(*action, **{name: "lane-x"})
                self.assertEqual(done.returncode, 1, (name, action))
                self.assertIn("refused inside a lane", done.stderr)
            self.assertEqual(self.mux("status", **{name: "lane-x"}).returncode, 0)
        self.assertFalse(self.config_file().exists())
        self.assertEqual(self.ntfy.requests, [])

    def test_f13_unnamed_pre_rename_and_env_stripped_lanes_are_refused(self) -> None:
        """carbon-b F13: mux_notify.py must treat LOOMATIC_LANE_SHIMS, pre-rename DOTFILES_LANE* and an
        env-stripped lane pane (matching a local .lane record) as a lane: refuse on/off/test and silence hooks."""
        # 1. Unnamed (LOOMATIC_LANE_SHIMS) and pre-rename (DOTFILES_LANE*) env markers.
        for label, marker in (
            ("LOOMATIC_LANE_SHIMS", {"LOOMATIC_LANE_SHIMS": "/tmp/fake-shims"}),
            ("DOTFILES_LANE", {"DOTFILES_LANE": "lane-old"}),
            ("DOTFILES_LANE_SHIMS", {"DOTFILES_LANE_SHIMS": "/tmp/fake-shims"}),
        ):
            for action in (["on", "--server", self.ntfy.url, "--topic", "t"], ["off"], ["test"]):
                with self.subTest(case=label, action=action):
                    done = self.mux(*action, **marker)
                    self.assertEqual(done.returncode, 1, (label, action, done.stdout, done.stderr))
                    self.assertIn("refused inside a lane", done.stderr)
        self.assertFalse(self.config_file().exists())

        # 2. Switch on as root, then verify hooks stay silent under LOOMATIC_LANE_SHIMS and DOTFILES_LANE*.
        self.switch_on()
        cwd = str(self.tmp)
        for label, marker in (
            ("LOOMATIC_LANE_SHIMS", {"LOOMATIC_LANE_SHIMS": "/tmp/fake-shims"}),
            ("DOTFILES_LANE", {"DOTFILES_LANE": "lane-old"}),
            ("DOTFILES_LANE_SHIMS", {"DOTFILES_LANE_SHIMS": "/tmp/fake-shims"}),
        ):
            with self.subTest(hook="pi", case=label):
                before = len(self.ntfy.requests)
                done = subprocess.run([sys.executable, str(self.home / harness_config.NOTIFIER), "hook", "pi"],
                                      input=json.dumps({"input": self.ASK, "cwd": cwd}), env=self.env(**marker),
                                      text=True, capture_output=True, timeout=30, check=False)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertEqual(len(self.ntfy.requests), before, f"hook must stay silent for {label}")

        # 3. `env -u LOOMATIC_LANE mux notify off|on|test` from inside a lane's pane (no lane env vars at all,
        # only REX_BLOCK matching a local .lane record and a fake rex answering whoami).
        lanes_dir = self.state / "lane"
        lanes_dir.mkdir(parents=True, exist_ok=True)
        (lanes_dir / "lane-x/.meta").mkdir(parents=True, exist_ok=True)
        (lanes_dir / "lane-x/.meta/lane.json").write_text(json.dumps({"pane_id": "block:lane-x", "backend": "rex", "allow": []}))
        (self.bin / "rex").write_text(
            "#!/bin/sh\n"
            "for a; do case $a in whoami) "
            "printf '%s\\n' '{\"block_id\":\"block:lane-x\",\"window_id\":\"w1\",\"session_id\":\"s1\",\"label\":\"lane-x\"}'; exit 0 ;; "
            "esac; done\nexit 1\n"
        )
        (self.bin / "rex").chmod(0o755)
        for action in (["off"], ["on", "--server", self.ntfy.url, "--topic", "hijack"], ["test"]):
            with self.subTest(case="env-stripped-pane", action=action):
                before = len(self.ntfy.requests)
                done = self.mux(*action, REX_BLOCK="block:lane-x")
                self.assertEqual(done.returncode, 1, (action, done.stdout, done.stderr))
                self.assertIn("refused inside a lane", done.stderr)
                self.assertEqual(len(self.ntfy.requests), before)
        # notify.toml must remain enabled and pointing at the root's topic.
        self.assertIn('topic = "loomatic-test"', self.config_file().read_text())
        self.assertIn("enabled = true", self.config_file().read_text())

    # each harness's hook, as installed --------------------------------------------------------------

    def claude_hook(self, payload: dict, **extra: str) -> subprocess.CompletedProcess[str]:
        command = harness_config.notify_command(self.home, "claude")
        return self.sh(command, json.dumps(payload), **extra)

    def agy_hook(self, payload: dict, **extra: str) -> subprocess.CompletedProcess[str]:
        return self.sh(harness_config.notify_command(self.home, "agy"), json.dumps(payload), **extra)

    def codex_notify(self, payload: dict, **extra: str) -> subprocess.CompletedProcess[str]:
        argv = tomllib.loads((ROOT / "dotfiles/codex/.codex/config.toml").read_text())["notify"]
        return subprocess.run([*argv, json.dumps(payload)], env=self.env(**extra), text=True, capture_output=True,
                              timeout=30, check=False)

    ASK = {"questions": [{"question": "Deploy to staging now?", "header": "Deploy",
                          "options": [{"label": "Yes", "description": "SECRET-DESCRIPTION", "preview": "SECRET-PREVIEW"},
                                      {"label": "No", "description": "wait"}]}]}

    def test_each_harness_root_delivers_and_each_lane_sends_nothing(self) -> None:
        self.switch_on()
        cwd = str(self.tmp)
        runs = {
            "claude": lambda **env: self.claude_hook({"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion",
                                                      "tool_input": self.ASK, "cwd": cwd}, **env),
            "codex": lambda **env: self.codex_notify({"type": "agent-turn-complete", "cwd": cwd,
                                                      "last-assistant-message": "Done with the build.\n\n"
                                                                                "Deploy to staging now?"}, **env),
            "agy": lambda **env: self.agy_hook({"toolCall": {"id": "1", "name": "ask_question", "args": {
                "Questions": [{"Question": "Deploy to staging now?", "Options": [{"Id": "a", "Text": "Yes"},
                                                                                 {"Id": "b", "Text": "No"}]}]}},
                "workspacePaths": [cwd]}, **env),
            "pi": lambda **env: subprocess.run([sys.executable, str(self.home / harness_config.NOTIFIER), "hook", "pi"],
                                               input=json.dumps({"input": self.ASK, "cwd": cwd}), env=self.env(**env),
                                               text=True, capture_output=True, timeout=30, check=False),
        }
        labels = {"claude": "Claude Code", "codex": "Codex", "agy": "Antigravity", "pi": "Pi"}
        for harness, run in runs.items():
            # The lane name: the notifier itself refuses a lane, whatever the harness's gate checks.
            for name in ("LOOMATIC_LANE",):
                with self.subTest(harness=harness, session="lane", name=name):
                    before = len(self.ntfy.requests)
                    done = run(**{name: f"lane-{harness}"})
                    self.assertEqual(done.returncode, 0, done.stderr)
                    self.assertEqual(len(self.ntfy.requests), before, f"a {harness} lane must send nothing")
                if harness == "agy":
                    self.assertEqual(done.stdout.strip(), harness_config.AGY_PASS)
            with self.subTest(harness=harness, session="root"):
                before = len(self.ntfy.requests)
                done = run()
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertEqual(len(self.ntfy.requests), before + 1, f"a {harness} root must deliver")
                body = self.ntfy.requests[-1]["body"]
                self.assertEqual(body["topic"], "loomatic-test")
                self.assertTrue(body["title"].startswith(f"{labels[harness]} root in {self.tmp.name} asks"),
                                body["title"])
                self.assertIn("Deploy to staging now?", body["message"])
                self.assertNotIn("SECRET-", body["message"])  # descriptions and previews stay out
                if harness != "codex":
                    self.assertIn("1. Yes", body["message"])
                if harness == "agy":
                    self.assertEqual(done.stdout.strip(), harness_config.AGY_PASS)
                else:
                    self.assertEqual(done.stdout, "")

    def test_what_is_not_a_question_is_not_sent(self) -> None:
        self.switch_on()
        self.claude_hook({"hook_event_name": "Notification", "notification_type": "idle_prompt",
                          "message": "Claude is waiting for your input"})
        self.claude_hook({"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": {"command": "ls"}})
        self.codex_notify({"type": "agent-turn-complete", "last-assistant-message": "All tests pass."})
        self.agy_hook({"toolCall": {"name": "run_command", "args": {"CommandLine": "ls"}}})
        self.assertEqual(self.ntfy.requests, [])
        self.claude_hook({"hook_event_name": "Notification", "notification_type": "permission_prompt",
                          "message": "Claude needs your permission to use Bash", "cwd": str(self.tmp)})
        self.assertEqual(len(self.ntfy.requests), 1)
        self.assertIn("needs your permission", self.ntfy.requests[0]["body"]["title"])

    def test_off_hooks_send_nothing_and_agy_still_answers(self) -> None:
        payload = {"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": self.ASK}
        self.claude_hook(payload)  # no config at all
        self.switch_on()
        self.assertEqual(self.mux("off").returncode, 0)
        self.claude_hook(payload)
        self.codex_notify({"type": "agent-turn-complete", "last-assistant-message": "Go?"})
        self.assertEqual(self.agy_hook({"toolCall": {"name": "ask_question", "args": {}}}).stdout.strip(),
                         harness_config.AGY_PASS)
        self.assertEqual(self.ntfy.requests, [])

    def test_the_hook_returns_before_the_server_answers(self) -> None:
        self.switch_on()
        self.ntfy.delay = 2.0
        started = time.monotonic()
        done = self.claude_hook({"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion",
                                 "tool_input": self.ASK, "cwd": str(self.tmp)}, MUX_NOTIFY_SYNC="")
        elapsed = time.monotonic() - started
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertLess(elapsed, 1.5, "the hook waits for nobody: a detached sender posts")
        self.ntfy.wait(1)
        self.assertEqual(len(self.ntfy.requests), 1, "the detached sender delivered")

    def test_a_failure_is_logged_once_and_cleared_by_a_success(self) -> None:
        self.switch_on()
        self.ntfy.status = 500
        payload = {"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": self.ASK}
        for _ in range(3):
            done = self.claude_hook(payload)
            self.assertEqual((done.returncode, done.stdout, done.stderr), (0, "", ""))
        log = self.state / "mux-notify/errors.log"
        self.assertEqual(len(log.read_text().splitlines()), 1, log.read_text())
        self.assertIn("127.0.0.1 answered HTTP 500", log.read_text())
        self.assertNotIn("loomatic-test", log.read_text())
        self.assertIn("last error: 127.0.0.1 answered HTTP 500", self.mux("status").stdout)
        self.ntfy.status = 200
        self.claude_hook(payload)
        self.assertFalse((self.state / "mux-notify/last-error").exists())

    def test_text_is_bounded_and_names_rex_and_project(self) -> None:
        long = {"questions": [{"question": "Q" * 2000 + "?", "options": ["a", "b"]}]}
        text = mux_notify.questions_text(long)
        self.assertLessEqual(len(text), mux_notify.MAX_BODY)
        message = mux_notify.compose("Claude Code", "example-repo", "Why?", block="block:1", where=("example-repo", "root"))
        self.assertEqual(message.title, "Claude Code root in example-repo asks")
        self.assertTrue(message.body.startswith("Rex example-repo / root on "), message.body)
        waiting = mux_notify.compose("Codex", "example-repo", "", block="block:1", kind="waiting", where=("", ""))
        self.assertEqual(waiting.title, "Codex root in example-repo is waiting for you")
        self.assertEqual(mux_notify.ends_on_question("Plan:\n\n- one\n\nShall I go on? **"), "Shall I go on? **")
        self.assertEqual(mux_notify.ends_on_question("Is it fine? Yes. Done."), "")

    def fake_mux_clis(self) -> None:
        """A herdr that knows pane w1:p3 (label coord, workspace w1 labeled loomatic) and a rex that knows block:01
        (label outer in session work): each logs its calls."""
        (self.bin / "herdr").write_text("""#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$*" in
  "pane get w1:p3") echo '{"result": {"pane": {"pane_id": "w1:p3", "label": "coord", "workspace_id": "w1"}}}' ;;
  "workspace list") echo '{"result": {"workspaces": [{"workspace_id": "w1", "label": "loomatic"}]}}' ;;
  *) exit 1 ;;
esac
""")
        (self.bin / "rex").write_text("""#!/bin/sh
echo "rex $*" >> "$FAKE_LOG"
case "$*" in
  *"block inspect block:01 --json") echo '{"session_id": "s1", "block": {"label": "outer"}}' ;;
  *"ls --json") echo '{"sessions": [{"session_id": "s1", "label": "work"}]}' ;;
  *) exit 1 ;;
esac
""")
        for name in ("herdr", "rex"):
            (self.bin / name).chmod(0o755)

    def test_a_herdr_root_names_its_workspace_and_pane_even_inside_a_rex_terminal(self) -> None:
        """Issue #141: a root in a Herdr pane (HERDR_ENV=1, HERDR_PANE_ID) is named by Herdr; a Herdr started in a Rex
        terminal inherits REX_BLOCK, which is not where the root runs (as mux_dispatch picks the backend)."""
        self.fake_mux_clis()
        self.switch_on()
        log = self.tmp / "calls.log"
        ask = {"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": self.ASK}
        cases = (({"HERDR_ENV": "1", "HERDR_PANE_ID": "w1:p3"}, "Herdr loomatic / coord on "),
                 ({"HERDR_ENV": "1", "HERDR_PANE_ID": "w1:p3", "REX_BLOCK": "block:01"}, "Herdr loomatic / coord on "),
                 ({"HERDR_ENV": "1", "HERDR_PANE_ID": "w9:p9", "REX_BLOCK": "block:01"}, "Herdr w9:p9 on "),
                 ({"REX_BLOCK": "block:01"}, "Rex work / outer on "))
        for count, (extra, place) in enumerate(cases, 1):
            with self.subTest(extra=extra):
                done = self.claude_hook(ask, FAKE_LOG=str(log), **extra)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.ntfy.wait(count)
                body = self.ntfy.requests[-1]["body"]["message"]
                self.assertTrue(body.startswith(place), body)
                calls = log.read_text()
                self.assertEqual("rex " in calls, "HERDR_ENV" not in extra, calls)
                log.write_text("")
        self.assertFalse((self.state / "mux-notify/sent").exists(), "no stamp for the retired Rex lane guard")

    def test_an_older_config_with_the_retired_fallback_still_loads(self) -> None:
        path = self.tmp / "notify.toml"
        path.write_text('enabled = true\nserver = "https://ntfy.example.org"\ntopic = "t"\nfallback_s = 120\n')
        config = mux_notify.load_config(path)
        self.assertEqual((config.enabled, config.topic, config.problems()), (True, "t", []))
        mux_notify.save_config(config, path)
        self.assertNotIn("fallback", path.read_text())
        self.assertNotIn("--fallback-s", self.mux("on", "--help").stdout)


if __name__ == "__main__":
    unittest.main()
