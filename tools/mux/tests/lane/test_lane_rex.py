#!/usr/bin/env python3
"""`lane` on Rex (mux_lane's Rex backend, mux_rex/lane.py and lane_runner.py) against a fake rex CLI.

The fake rex keeps sessions, windows and blocks in a JSON state file. Its `window new` really starts the
window's command (the lane runner, which starts the fake agent once the start record is there), with the
output in a file: `capture` prints it without the program status reports, `program_status` and the event
stream read the reports (OSC 7501) from it, `process` reads the real process tree. A paste and the keys go
to a file the fake agent reads. The fake agent reports like the real harnesses do and acts on each prompt:

    work:SECONDS:FILE:LINE   working, then LINE appended to FILE, then done and idle
    at:EPOCH:FILE:LINE       the same, finishing at the wall-clock time EPOCH
    both:EPOCH:OTHER:FILE:LINE   LINE appended to FILE at EPOCH, then done and idle once OTHER exists (two lanes
                             that finish together: neither settles before both results are written)
    block:TEXT               blocked (kind=permission, the dialog text), until the next prompt
    error:TEXT               working, then error with TEXT (Pi's provider error)
    banner:TEXT              TEXT on its screen and no report at all (a harness that reports nothing, on its error)
    exit                     the harness exits (the runner clears its status and execs a shell)
    anything else            working, then idle

FAKE_AGENT_MODE selects its startup: `idle` (Claude: reports idle), `silent` (a harness that reports nothing at startup),
`trust` (Claude's workspace-trust dialog first, reported as blocked "trust this folder" as Claude Code does),
`agy-trust` (agy: its trust dialog unless --settings or settings.json in HOME trusts the cwd, saving the answer
there as agy does; FAKE_AGY_IGNORE_SETTINGS ignores --settings), `agy-signin` (agy 1.5.25's start: blocked
kind=auth "Sign in required" under its "Signing in..." spinner for FAKE_AGY_SIGNIN_S, then as agy-trust),
`agy-signed-out` (the same report, then a sign-in screen and no new report), `codex-folder` (Codex 0.174's folder-trust dialog
unless `-c projects={...}` or $CODEX_HOME/config.toml trusts the cwd or its main checkout, saving the answer for the
main checkout as Codex does; FAKE_CODEX_IGNORE_OVERRIDE ignores -c), `codex-trust` (an older Codex trust dialog,
never answered), `scrolled` (silent, with a Codex dialog heading
long scrolled off the screen), `crash` (exits at once), `deaf` (reports idle, then never reads its input).

The fake rex's event stream can hang without a line (FAKE_REX_EVENTS_HANG) or end after some seconds
(FAKE_REX_EVENTS_DIE_AFTER). A fake herdr (pane list, agent get, pane close over a JSON state file) stands
for the other multiplexer, for lanes driven across backends by their records.
A lane on a Rex host (`lane start --machine box2`): the fake rex keeps a second state file for the host
`box2` (`-S box2`, or any rex run there through the fake ssh), whose terminals run with the host's own
XDG_STATE_HOME; `-S` anything else, or FAKE_REX_HOST_DOWN, is rex's exit 4. The fake ssh and zsh
(tools/mux/tests/fakes/fake_forwarding.py) run the forwarded `lane` here as the host (its state directory,
FAKE_ON_PEER), and can be down (FAKE_SSH_DOWN, exit 255).
The fakes are tools/mux/tests/fakes/fake_mux_fixtures.py's. This file holds the base (LaneRexTestCase) and the start tests; the
other test_lane_rex_*.py files hold the rest (dialogs, wait, status, close, send, lock, notice,
stream, runner). No live Rex, Herdr or agent is touched.
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import shutil
import subprocess
import sys
import time
import unittest
from collections.abc import Iterator
from pathlib import Path

sys.dont_write_bytecode = True
import fake_rex_hygiene as hygiene  # noqa: E402
from gate_python import system_path  # noqa: E402
from fake_mux_fixtures import FAKE_AGENT, FAKE_HERDR_JSON, FAKE_REX, FAKE_SHELL, write_fakes  # noqa: E402
from loomatic_testkit.constants import constants, merged  # noqa: E402
from test_lane_core import assign  # noqa: E402


ROOT = Path(__file__).resolve().parents[4]
LANE = ROOT / "tools/mux/bin/lane"
HERDR_LANE = ROOT / "tools/mux/bin/lane"
RUNNER = ROOT / "tools/mux/lib/mux_rex/lane_runner.py"
SESSION = "session:01-test"
CALLER = "block:00-caller"
HERDR_COORDINATOR = "w1:p1"


class LaneRexTestCase(unittest.TestCase):
    """The fakes and helpers; the tests are LaneRexTest below and the classes of test_lane_rex_*.py."""

    def setUp(self) -> None:
        self.tmp = hygiene.mkdtemp("lane rex ")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.addCleanup(self.kill_spawned)
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        write_fakes(self.bin, {"rex": FAKE_REX, "claude": FAKE_AGENT, "codex": FAKE_AGENT, "pi": FAKE_AGENT,
                               "agy": FAKE_AGENT, "ksh": FAKE_SHELL})
        # The start's load check reads lane-heavy's report (in-process since mux_heavy): a fixed one keeps the
        # tests off this machine's real load and slots, so a busy gate machine does not refuse their starts.
        self.heavy = self.tmp / "heavy-status.py"
        self.heavy.write_text("import json\nprint(json.dumps({'load': [0.1], 'cores': 8, 'lane_budget': 6, "
                              "'slots': [], 'max': 2}))\n")
        self.herdr_bin = self.tmp / "herdr-bin"  # on PATH only where a test runs Herdr beside Rex
        write_fakes(self.herdr_bin, {"herdr": FAKE_HERDR_JSON})
        self.herdr_state = self.tmp / "herdr-state.json"
        self.herdr_log = self.tmp / "herdr-calls.jsonl"
        self.state_home = self.tmp / "state"
        self.lanes = self.state_home / "lane"
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.cwd = self.tmp / "project"
        self.cwd.mkdir()
        self.state = self.tmp / "rex-state.json"
        self.log = self.tmp / "rex-calls.jsonl"
        self.log.touch()
        self.state.write_text(json.dumps({
            "session": SESSION, "serial": 0, "windows": [], "pids": [], "dir": str(self.tmp), "log": str(self.log),
            "blocks": {CALLER: {"window_id": "window:00", "session": SESSION, "label": "coordinator"}}}))

    def kill_spawned(self) -> None:
        """The windows' process groups, and the harnesses' own groups (the runner runs each in its own)."""
        pids = list(json.loads(self.state.read_text()).get("pids", []))
        harnesses = self.tmp / "harness.pids"
        if harnesses.exists():
            pids += [int(line) for line in harnesses.read_text().split()]
        for pid in pids:
            hygiene.kill(pid, group=True)
        hygiene.kill_registered(hygiene.registry(), self.tmp)

    def env(self, **extra: str) -> dict[str, str]:
        env = {"PATH": system_path(self.bin), "HOME": str(self.home), "XDG_STATE_HOME": str(self.state_home),
               "FAKE_REX_STATE": str(self.state), "REX_BLOCK": CALLER, "LANE_REX": str(self.bin / "rex"),
               "SHELL": str(self.bin / "ksh"), "CLAUDE_CODE_SESSION_ID": "coordinator-session",
               **constants({"mux_lane.backend_rex.QUIET_READY_S": 0.5, "mux_lane.backend_rex.PASTE_SETTLE_S": 0.05,
                            "mux_lane.api.HEAVY_BIN": str(self.heavy)}),
               "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", **hygiene.env(),
               # A Herdr pane's shell beside Rex (conftest's stand-in): a send keys its record to its start time.
               **({"FAKE_SHELL_PID": os.environ["FAKE_SHELL_PID"]} if os.environ.get("FAKE_SHELL_PID") else {})}
        return merged(env, extra)

    def lane(self, *args: str, tool: Path = LANE, timeout: float = 90, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(tool), *args], env=self.env(**env), text=True,
                              capture_output=True, timeout=timeout, check=False)

    def wait_until(self, predicate, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.02)
        return predicate()

    def rex_state(self) -> dict:
        # Safe unlocked: the fake replaces its state file atomically.
        return json.loads(self.state.read_text())

    @contextlib.contextmanager
    def edit_state(self, path: Path | None = None) -> Iterator[dict]:
        """Change a fake rex state file (the local one by default) under the fake's lock and replace it
        atomically, as the fake does: a lane's processes may be calling the fake at the same time."""
        path = path or self.state
        with path.with_suffix(".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            state = json.loads(path.read_text())
            yield state
            scratch = path.with_name(path.name + ".tmp")
            scratch.write_text(json.dumps(state))
            os.replace(scratch, path)

    def with_herdr(self, coordinator_alive: bool = True, lanes: tuple[str, ...] = ()) -> dict[str, str]:
        """A running Herdr beside Rex: its coordinator pane (when alive) and an idle agent per lane name;
        the env that puts it on PATH."""
        panes = [{"pane_id": HERDR_COORDINATOR, "label": "coordinator", "workspace_id": "w1", "tab_id": "w1:t1",
                  "agent_session": {"value": "herdr-coordinator-session"}}] if coordinator_alive else []
        agents = []
        for number, name in enumerate(lanes, 2):
            pane = f"w1:p{number}"
            panes.append({"pane_id": pane, "label": name, "workspace_id": "w1", "tab_id": f"w1:t{number}"})
            agents.append({"pane_id": pane, "name": name, "agent_status": "idle"})
        self.herdr_state.write_text(json.dumps({"panes": panes, "agents": agents, "log": str(self.herdr_log)}))
        return {"PATH": system_path(self.herdr_bin, self.bin), "FAKE_HERDR_STATE": str(self.herdr_state)}

    def herdr_backend_lane_record(self, name: str, pane: str, coordinator: str = HERDR_COORDINATOR) -> dict:
        """A Herdr lane's start record (no backend: every record before Rex), as `lane start` writes it."""
        self.lanes.mkdir(parents=True, exist_ok=True)
        record = {"pane_id": pane, "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude", "cwd": str(self.cwd),
                  "coordinator": coordinator, "coordinator_workspace": "w1", "allow": [], "started": time.time(),
                  "generation": f"gen-{name}"}
        (self.lanes / f"{name}/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / f"{name}/.meta/lane.json").write_text(json.dumps(record))
        return record

    def add_block(self, block: str, label: str = "other") -> None:
        """Another live block of the session (another coordinator's)."""
        with self.edit_state() as state:
            state["blocks"][block] = {"window_id": "window:77", "session": SESSION, "label": label}

    def calls(self) -> list[list[str]]:
        return [[w for w in json.loads(line) if w != "--autostart=false"]
                for line in self.log.read_text().splitlines()]

    def record(self, name: str) -> dict:
        return json.loads((self.lanes / f"{name}/.meta/lane.json").read_text())

    def name_result(self, name: str, path: Path) -> Path:
        """Lane `name`'s assignment record naming `path` as its result file, as a `send --new-result` or `--brief`
        before leaves it (#234 B9: no command names a path, and this fake harness takes one-line prompts, not
        --new-result's): a new assignment, every caller's cursor dropped; the lane's next plain send keeps it. `path`."""
        for cursor in (self.lanes / name / ".meta").glob("cursor-*"):
            cursor.unlink()
        assign(self.lanes, name, sent=time.time(), result_file=path, send_id=f"send-{name}-{time.monotonic_ns()}")
        return path

    def start(self, name: str, kind: str = "claude", mode: str = "idle", model: str | None = None, **env: str) -> dict:
        done = self.lane("start", name, "--kind", kind, *(["--model", model] if model else []), "--cwd", str(self.cwd),
                         FAKE_AGENT_MODE=mode, **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence(name))
        return self.record(name)

    def start_evidence(self, name: str) -> str:
        """What a failed start leaves behind (its block is closed by then): the newest block's whole screen,
        with the harness's own output and the runner's exit line, and the lane log."""
        serial = self.rex_state()["serial"]
        screen = self.tmp / f"block:{serial:02d}.out"
        log = self.lanes / f"{name}/.meta/log"
        parts = [f"\n--- block:{serial:02d} screen ---\n" + (screen.read_text(errors="replace") if screen.exists()
                                                               else "(none)")]
        parts.append("\n--- lane log ---\n" + (log.read_text() if log.exists() else "(none)"))
        return "".join(parts)

    def agent_env(self, block: str) -> dict:
        path = self.tmp / f"{block}.env"
        deadline = time.monotonic() + 10
        while not path.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        return json.loads(path.read_text())

    def screen(self, block: str) -> str:
        return (self.tmp / f"{block}.out").read_text(errors="replace")


LaneRexBase = LaneRexTestCase


class LaneRexTest(LaneRexTestCase):
    """start on Rex: the record, the runner, the lane marker, readiness and refusals (dialogs, send/wait/watch, status and close: test_lane_rex_*.py)."""
    def test_every_harness_kind_runs_with_its_lane_marker(self) -> None:
        """The runner starts every kind with the lane's marker (LOOMATIC_LANE, its generation) and nothing of the
        retired exec-time guard (#167): no shims on PATH, no pre-push hook in git's configuration."""
        for kind, mode in (("claude", "idle"), ("codex", "idle"), ("pi", "idle"), ("agy", "idle")):
            with self.subTest(kind=kind):
                # Pi on a subscription provider: a pi start without <provider>/<model> is refused (#160).
                model = ["--model", "openai-codex/gpt-6.1-sol"] if kind == "pi" else []
                done = self.lane("start", f"lane-{kind}", "--kind", kind, *model, "--cwd", str(self.cwd),
                                 "--share-cwd", FAKE_AGENT_MODE=mode)
                self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
                record = self.record(f"lane-{kind}")
                seen = self.agent_env(record["pane_id"])
                self.assertEqual((seen["LOOMATIC_LANE"], seen["LOOMATIC_LANE_GENERATION"], seen["former_lane_keys"]),
                                 (f"lane-{kind}", record["generation"], []))
                self.assertIsNone(seen["LOOMATIC_LANE_SHIMS"])
                self.assertFalse(any(value.startswith("hook.") for value in seen["git_config"].values()), seen)

    def test_opus_non_coordinator_start_passes_autocompact_and_records_it_on_rex(self) -> None:
        started = self.lane(
            "start", "opus-rex", "--kind", "claude", "--model", "claude-opus-5-5",
            "--cwd", str(self.cwd),
        )
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        record = self.record("opus-rex")
        argv = self.agent_env(record["pane_id"])["argv"]
        self.assertEqual(argv.count("--autocompact"), 1, argv)
        self.assertEqual(argv[argv.index("--autocompact") + 1], "600k")
        self.assertEqual(record.get("autocompact"), "600k")

    def test_start_workspace_label_resolves_to_its_session_id_on_rex(self) -> None:
        # `--workspace <label>` on Rex: the record keeps the session ID (send needs one), the window opens there.
        other = "session:02-other"
        with self.edit_state() as state:
            state["sessions"] = [{"session_id": SESSION, "label": "test"}, {"session_id": other, "label": "other"}]
        started = self.lane("start", "lane-label", "--kind", "claude", "--cwd", str(self.cwd), "--workspace", "other",
                            FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertEqual(self.record("lane-label")["workspace_id"], other)
        opened = [call for call in self.calls() if call[:2] == ["window", "new"] or call[:1] == ["new"]]
        self.assertEqual(opened[-1][opened[-1].index("-s") + 1], other)

    def test_start_workspace_unknown_label_is_refused_before_anything_is_created_on_rex(self) -> None:
        opened = [call for call in self.calls() if call[:2] == ["window", "new"] or call[:1] == ["new"]]
        refused = self.lane("start", "lane-nowhere", "--kind", "claude", "--cwd", str(self.cwd),
                            "--workspace", "nowhere", FAKE_AGENT_MODE="idle")
        self.assertNotEqual(refused.returncode, 0, refused.stdout)
        self.assertIn("--workspace nowhere: no Rex session has that ID or label", refused.stderr)
        self.assertEqual([call for call in self.calls() if call[:2] == ["window", "new"] or call[:1] == ["new"]],
                         opened)
        self.assertEqual(sorted(path.name for path in self.lanes.glob("lane-nowhere*")), [])

    def test_start_records_a_rex_lane_and_holds_the_harness_until_its_record(self) -> None:
        done = self.lane("start", "lane-a", "--kind", "claude", "--cwd", str(self.cwd),
                         FAKE_AGENT_MODE="idle")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("started lane-a", done.stdout)
        self.assertNotIn("the lane guard is not running on Rex", done.stdout)  # guard off, no nag
        self.assertIn("lane brief lane-a", done.stdout)
        record = self.record("lane-a")
        self.assertEqual(record["backend"], "rex")
        self.assertEqual(record["workspace_id"], SESSION)
        self.assertEqual(record["coordinator"], CALLER)
        block = record["pane_id"]
        self.assertTrue(block.startswith("block:"))
        state = self.rex_state()
        self.assertEqual(state["blocks"][block]["label"], "lane-a")
        self.assertEqual([w["label"] for w in state["windows"]], ["lane-a"])
        seen = self.agent_env(block)
        self.assertEqual(seen["LOOMATIC_LANE"], "lane-a")
        self.assertEqual(seen["LOOMATIC_LANE_GENERATION"], record["generation"])
        self.assertEqual(seen["former_lane_keys"], [])  # the former names are written no more
        self.assertEqual(seen["ENABLE_CLAUDEAI_MCP_SERVERS"], "false")  # the lean Claude lane defaults
        self.assertTrue(seen["record_before_start"], "the runner starts the harness only once the record exists")
        self.assertEqual(seen["argv"], ["--permission-mode", "bypassPermissions", "--no-chrome"])
        new = next(call for call in self.calls() if call[:2] == ["window", "new"])
        self.assertIn("--focus=false", new)
        self.assertIn("--interactive", new)
        self.assertEqual(new[new.index("-s") + 1], SESSION)

    def test_the_runner_starts_nothing_without_its_record(self) -> None:
        marker = self.tmp / "ran"
        done = subprocess.run([sys.executable, str(RUNNER), "lane-z", "--generation", "abc", "--", "touch",
                               str(marker)], env=self.env(**constants({"mux_rex.lane_runner.START_READY_S": 0.3}), REX_BLOCK="block:99"),
                              capture_output=True, text=True, timeout=30)
        self.assertEqual(done.returncode, 1)
        self.assertIn("no start record of this lane", done.stderr)
        self.assertFalse(marker.exists())
        # Another generation of that name (a replaced lane) is not this one either.
        self.lanes.mkdir(parents=True)
        (self.lanes / "lane-z/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "lane-z/.meta/lane.json").write_text(json.dumps({"generation": "other", "pane_id": "block:99"}))
        done = subprocess.run([sys.executable, str(RUNNER), "lane-z", "--generation", "abc", "--", "touch",
                               str(marker)], env=self.env(**constants({"mux_rex.lane_runner.START_READY_S": 0.3}), REX_BLOCK="block:99"),
                              capture_output=True, text=True, timeout=30)
        self.assertEqual(done.returncode, 1)
        self.assertFalse(marker.exists())
        # This generation, recorded for another block: a runner in the wrong block starts nothing either.
        (self.lanes / "lane-z/.meta").mkdir(parents=True, exist_ok=True)
        (self.lanes / "lane-z/.meta/lane.json").write_text(json.dumps({"generation": "abc", "pane_id": "block:99"}))
        done = subprocess.run([sys.executable, str(RUNNER), "lane-z", "--generation", "abc", "--", "touch",
                               str(marker)], env=self.env(**constants({"mux_rex.lane_runner.START_READY_S": 0.3}), REX_BLOCK="block:98"),
                              capture_output=True, text=True, timeout=30)
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertFalse(marker.exists())

    def test_status_shows_the_recorded_branch_with_no_extra_rex_call(self) -> None:
        # The branch a --wt-branch start recorded, read from the record, never asked of Rex.
        self.start("lane-b")
        before = len(self.calls())
        [plain] = json.loads(self.lane("status", "--json").stdout)
        plain_calls = self.calls()[before:]
        self.assertIsNone(plain["branch"])
        self.assertNotIn("  branch:", self.lane("status").stdout)
        record = self.lanes / "lane-b/.meta/lane.json"
        record.write_text(json.dumps({**self.record("lane-b"), "branch": "feat/b"}))
        before = len(self.calls())
        [row] = json.loads(self.lane("status", "--json").stdout)
        self.assertEqual(row["branch"], "feat/b")
        self.assertEqual(self.calls()[before:], plain_calls, "no new Rex call for the branch")
        self.assertIn("  branch: feat/b", self.lane("status").stdout)

    def test_a_harness_that_reports_nothing_is_ready_once_its_screen_is_still(self) -> None:
        self.start("lane-s", kind="codex", mode="silent")
        self.assertIn("Ask Codex", self.screen(self.record("lane-s")["pane_id"]))

    def test_a_harness_that_exits_at_startup_fails_the_start_at_once(self) -> None:
        began = time.monotonic()
        done = self.lane("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="crash",
                         timeout=60)
        self.assertLess(time.monotonic() - began, 30, "not the 105 s readiness timeout")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("its claude exited at startup", done.stderr, done.stdout)

    def test_a_slow_login_shell_before_the_runner_is_no_startup_exit(self) -> None:
        # Observed 2026-12-05: Rex's --interactive zsh read ~/.zshrc for over a second before it exec'd the
        # runner, and that shell in front was taken for the runner's shell after its harness exited.
        done = self.lane("start", "lane-z", "--kind", "claude", "--cwd", str(self.cwd), FAKE_REX_SHELL_STARTUP_S="2.5",
                         timeout=90)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.record("lane-z")["kind"], "claude")
        began = time.monotonic()
        done = self.lane("start", "lane-c", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="crash",
                         FAKE_REX_SHELL_STARTUP_S="2.5", timeout=90)
        self.assertLess(time.monotonic() - began, 40, "a crash after a slow shell still fails at once")
        self.assertIn("its claude exited at startup", done.stderr, done.stdout)

    def test_an_old_dialog_scrolled_off_the_screen_does_not_block(self) -> None:
        # Only the screen counts for a startup dialog, not the scrollback above it.
        self.start("lane-o", kind="codex", mode="scrolled")
        rows = json.loads(self.lane("status", "--json").stdout)
        self.assertNotEqual(rows[0]["state"], "blocked")

    def test_a_failed_block_rename_closes_the_block_it_created(self) -> None:
        # As on Herdr (test_lane_start): a window this start created is closed again when its rename fails.
        wrapper = self.bin / "rex-renames-fail"
        wrapper.write_text(f'#!/bin/sh\ncase "$*" in *"block rename"*) echo "rename refused" >&2; exit 1 ;; esac\n'
                           f'exec "{self.bin / "rex"}" "$@"\n')
        wrapper.chmod(0o755)
        done = self.lane("start", "lane-n", "--kind", "claude", "--cwd", str(self.cwd), LANE_REX=str(wrapper))
        self.assertNotEqual(done.returncode, 0)
        created = [call for call in self.calls() if call[:2] == ["window", "new"]]
        self.assertEqual(len(created), 1)
        closes = [call for call in self.calls() if call[:2] == ["block", "close"]]
        self.assertEqual(len(closes), 1, self.calls())
        self.assertEqual(set(self.rex_state()["blocks"]), {CALLER})
        self.assertFalse((self.lanes / "lane-n/.meta/lane.json").exists())

    def test_a_failed_screen_read_is_unreadable(self) -> None:
        # As on Herdr (test_lane_start): a failed capture is no screen, never searched for the model.
        wrapper = self.bin / "rex-capture-fails"
        wrapper.write_text('#!/bin/sh\ncase "$*" in *capture*) echo \'{"error":"no block high on Opus"}\'; exit 1 ;; '
                           f'esac\nexec "{self.bin / "rex"}" "$@"\n')
        wrapper.chmod(0o755)
        done = self.lane("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd), LANE_REX=str(wrapper))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("model: screen not readable", done.stdout)

    def test_a_role_and_a_wt_branch_start_on_rex(self) -> None:
        # Shared code (routing, checkouts) covered on Herdr by test_lane_start and _coordination: the same
        # route and worktree on Rex.
        from test_lane_coordination import FAKE_WT
        config = self.tmp / "config"
        (config / "mux").mkdir(parents=True)
        (config / "mux/routing.toml").write_text('[roles.writer]\nkind = "claude"\nmodel = "claude-opus-5-5"\n'
                                                 'effort = "high"\n')
        done = self.lane("start", "lane-w", "--role", "writer", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle",
                         XDG_CONFIG_HOME=str(config))
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence("lane-w"))
        self.assertIn("role writer: claude / claude-opus-5-5 / high", done.stdout)
        record = self.record("lane-w")
        self.assertEqual((record["kind"], record["model"], record["effort"], record["role"]),
                         ("claude", "claude-opus-5-5", "high", "writer"))
        self.assertEqual(self.agent_env(record["pane_id"])["argv"][-4:], ["--model", "claude-opus-5-5",
                                                                          "--effort", "high"])
        (self.bin / "wt").write_text(FAKE_WT)
        (self.bin / "wt").chmod(0o755)
        repo = self.tmp / "repo"
        subprocess.run(["git", "init", "-q", str(repo)], check=True)
        wt = {"FAKE_WT_DIR": str(self.tmp), "FAKE_LOG": str(self.tmp / "wt.log")}
        first = self.lane("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                          FAKE_AGENT_MODE="idle", **wt)
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr + self.start_evidence("lane-t"))
        tree = self.tmp / "wt-feat-x"
        self.assertIn(f"worktree: created feat/x at {tree}", first.stdout)
        self.assertEqual((self.record("lane-t")["cwd"], self.record("lane-t")["branch"]), (str(tree), "feat/x"))
        second = self.lane("start", "lane-t2", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x", **wt)
        self.assertNotEqual(second.returncode, 0)
        self.assertIn(f"lane lane-t already works in {tree}: one writer per worktree", second.stderr)
        self.assertFalse((self.lanes / "lane-t2/.meta/lane.json").exists())

    def test_option_help_names_each_launchers_own_multiplexer(self) -> None:
        # `lane` on Rex never describes --machine as a Herdr machine, nor a lane as a Herdr agent.
        rex = " ".join(self.lane("start", "--help").stdout.split())
        self.assertIn("--machine MACHINE a Rex host (rex hosts)", rex)
        self.assertNotIn("Herdr machine", rex)
        herdr = " ".join(self.lane("start", "--help", tool=HERDR_LANE, MUX_BACKEND="herdr").stdout.split())
        self.assertIn("--machine MACHINE a saved Herdr machine (herdr machine list)", herdr)
        for command in ("send", "wait"):
            shown = " ".join(self.lane(command, "--help").stdout.split())
            self.assertIn("lane lane name (or pane ID)", shown)
            self.assertNotIn("Herdr agent", shown)
        self.assertNotIn("default: Herdr's", " ".join(self.lane("read", "--help").stdout.split()))

    def test_lane_guard_is_retired_and_names_how_to_stop_a_leftover(self) -> None:
        # The Rex lane guard supervisor is removed (#141): `lane guard` says so and touches neither Rex nor a record.
        for extra in ((), ("--status",)):
            done = self.lane("guard", *extra)
            self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
            self.assertIn("`lane guard` is retired", done.stderr)
            self.assertIn("mux-service stop lane-guard", done.stderr)
            self.assertNotIn("Traceback", done.stderr)
        self.assertEqual(self.calls(), [])
        self.assertFalse((self.state_home / "lane-guard").exists())

    def test_start_refusals_on_rex(self) -> None:
        done = self.lane("start", "lane-m", "--kind", "claude", "--cwd", str(self.cwd), "--machine", "far")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("no Rex host 'far' (rex hosts)", done.stderr)  # --machine names a Rex host (RemoteLaneRexTest)
        missing = self.tmp / "missing"
        done = self.lane("start", "lane-d", "--kind", "claude", "--cwd", str(missing))
        self.assertNotEqual(done.returncode, 0)
        self.assertIn(str(missing), done.stderr)
        file = self.tmp / "a-file"
        file.write_text("")
        done = self.lane("start", "lane-f", "--kind", "claude", "--cwd", str(file))
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("not a directory", done.stderr)
        self.assertFalse(any(call[:2] == ["window", "new"] for call in self.calls()), "no window for a refused start")

    def test_rex_lane_brief_names_lane_heavy(self) -> None:
        # carbon-a #7: Rex briefs generated by `lane brief` instruct lanes to use `lane-heavy`.
        started = self.lane("start", "brief-rex", "--kind", "claude", "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr + self.start_evidence("brief-rex"))
        task = self.tmp / "task.md"
        task.write_text("## Objective\nCheck brief.\n\n## Acceptance\nDone.\n")
        briefed = self.lane("brief", "brief-rex", "--task", str(task), "--read-only")
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        brief_path = Path(self.record("brief-rex")["brief"])
        text = " ".join(brief_path.read_text().split())
        self.assertIn("as `lane-heavy <command>`", text)


def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
