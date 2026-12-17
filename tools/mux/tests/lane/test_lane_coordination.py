#!/usr/bin/env python3
"""lane coordination: result, put, watch, send --no-wait/--new-result, start --wt-branch."""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import re
import signal
import subprocess
import sys
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from loomatic_testkit.constants import constants
from test_lane_core import (  # noqa: E402
    GIT_ENV, LifecycleTestCase, TOOL, assignment, cursor, git_repo, lane_module, no_auto_prune, usage_rows, watch_marker,
)


FAKE_WT = """#!/bin/sh
echo "wt $*" >> "$FAKE_LOG"
if [ -n "$FAKE_WT_GATE" ]; then  # held here (after the start's admission) until the test makes the gate file
  : > "$FAKE_WT_GATE.reached"; i=0
  while [ ! -e "$FAKE_WT_GATE" ] && [ $i -lt 400 ]; do sleep 0.05; i=$((i+1)); done
fi
branch=""; prev=""
for a; do
  case "$a" in -*) ;; *) case "$prev" in -C|--base|--format) ;; *) [ "$a" = switch ] || branch="$a" ;; esac ;; esac
  prev="$a"
done
path="$FAKE_WT_DIR/wt-$(echo "$branch" | tr / -)"
mkdir -p "$path"
case " $* " in
  *" --create "*) ;;
  *) if git -C "$2" show-ref --verify --quiet "refs/remotes/origin/$branch"; then  # wt: a local tracking branch
       git -C "$2" branch -q --track "$branch" "origin/$branch"
       printf '{"action":"created","branch":"%s","path":"%s","created_branch":false,"from_remote":"origin/%s"}\\n' \
         "$branch" "$path" "$branch"
       exit 0
     fi ;;
esac
printf '{"action":"created","branch":"%s","path":"%s","created_branch":true,"base_branch":"main"}\\n' "$branch" "$path"
"""


def kill_group(pid: int) -> None:
    with contextlib.suppress(ProcessLookupError, PermissionError):
        os.killpg(pid, signal.SIGKILL)


class CoordinationTests(unittest.TestCase):
    """result, put, watch, send --no-wait/--new-result, start --wt-branch, the budget hint.
    The fake Herdr server and helpers of LifecycleTestCase (test_lane_core.py)."""
    base_setup = LifecycleTestCase.setUp
    tearDown = LifecycleTestCase.tearDown
    run_tool = LifecycleTestCase.run_tool
    calls_of = LifecycleTestCase.calls_of
    panes = LifecycleTestCase.panes

    def setUp(self) -> None:
        self.base_setup()
        self.xdg = self.base / "xdg" / "lane"

    def new_task(self, lane: str, text: str = "go") -> Path:
        """`send <lane> <text> --no-wait --new-result`: the result file the lane's assignment record names now (#234
        B9: no command names a path)."""
        self.assertEqual(self.run_tool("send", lane, text, "--no-wait", "--new-result").returncode, 0)
        return Path(assignment(self.xdg, lane)["result_path"])

    def started(self, name: str, *extra: str, **env: str) -> str:
        result = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), *extra, **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        return next(p["pane_id"] for p in self.panes() if p.get("label") == name)

    def test_send_no_wait_submits_and_arms_nothing(self) -> None:
        self.started("lane-n")
        result = self.run_tool("send", "lane-n", "go", "--no-wait")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Herdr lane lane-n: sent (--no-wait). No wait is armed: lane wait lane-n, or lane "
                      "watch.", result.stdout)
        self.assertEqual(len(self.calls_of("agent prompt lane-n go")), 1)
        self.assertEqual(self.calls_of("agent wait"), [])
        self.assertFalse((self.xdg / "lane-n/.meta/pid").exists())
        both = self.run_tool("send", "lane-n", "go", "--no-wait", "--foreground")
        self.assertEqual(both.returncode, 2)

    def test_send_new_result_allocates_names_and_records_the_file(self) -> None:
        self.started("lane-r")
        result = self.run_tool("send", "lane-r", "do task 2", "--no-wait", "--new-result")
        self.assertEqual(result.returncode, 0, result.stderr)
        path = Path(assignment(self.xdg, "lane-r")["result_path"])
        self.assertEqual(path.parent, self.xdg / "lane-r")
        self.assertTrue(path.parent.is_dir())
        self.assertRegex(path.name, r"^result-\d{8}-\d{6}-\d+\.md$")
        self.assertIn("missing (not written yet)", self.run_tool("result", "lane-r").stdout)  # reserved, not created
        prompt = self.calls.read_text()  # the prompt spans lines
        self.assertIn(f"Write your whole result to {path}, in English; its last line is `RESULT: done`", prompt)

    def test_result_shows_the_file_from_the_lanes_machine_with_its_state(self) -> None:
        self.started("lane-f")
        missing = self.run_tool("result", "lane-f")
        self.assertEqual(missing.returncode, 1)
        self.assertIn("no recorded result file", missing.stderr)
        file = self.new_task("lane-f")
        self.assertIn("missing (not written yet)", self.run_tool("result", "lane-f").stdout)
        file.write_text("working on it\n")
        self.assertIn("in progress: no final RESULT: line yet", self.run_tool("result", "lane-f").stdout)
        file.write_text("line 1\nline 2\nchanged a.py\nRESULT: done\n")
        done = self.run_tool("result", "lane-f", "--lines", "2")
        self.assertIn("complete: ends with 'RESULT: done'", done.stdout)
        self.assertIn("[... 2 earlier lines; --lines N shows more]\nchanged a.py\nRESULT: done", done.stdout)
        self.assertEqual(assignment(self.xdg, "lane-f")["delivered"], hashlib.sha256(file.read_bytes()).hexdigest())
        # The next task's own file (#234 B9: no longer the old one's line marked as from before the send).
        self.assertNotEqual(self.new_task("lane-f", "task 2"), file)
        self.assertIn("missing (not written yet)", self.run_tool("result", "lane-f").stdout)

    def brief(self, lane: str, *extra: str, task: str = "## Objective\n\nFix {x}.\n\n### Acceptance\n\nTests pass.\n",
              **env: str) -> subprocess.CompletedProcess[str]:
        file = self.base / "task.md"
        file.write_text(task)
        return self.run_tool("brief", lane, "--task", str(file), *extra, **env)

    def test_brief_wraps_the_task_in_the_lanes_fields_and_standing_rules(self) -> None:
        self.started("lane-b")
        result = self.brief("lane-b", "--writes", "src/", "--writes", "the demo database", "--branch", "fix/x",
                            "--skill", "implementation", "--check", "make test", "--service", "solver: one at a time")
        self.assertEqual(result.returncode, 0, result.stderr)
        record = json.loads((self.xdg / "lane-b/.meta/lane.json").read_text())
        path = Path(record["brief"])
        self.assertEqual(path.parent, self.xdg / "lane-b")
        self.assertIn(f"brief: {path}\nresult: {record['brief_result']}\nprompt: You are a delegated root", result.stdout)
        self.assertNotIn("result_file", record)  # the assignment record keeps the result file (#234 B9)
        text = path.read_text()
        for expected in ("- Coordinator: pane w1:p1", f"- Working directory: {self.cwd.resolve()}", "- Branch: fix/x",
                         "- Ownership: writer", "- You may write: src/; the demo database",
                         "- Forge and Git authority: commit locally only; no push, issue, PR or merge",
                         "- Load these skills: implementation",
                         "- Checks to run: make test", "solver: one at a time", "Fix {x}."):
            self.assertIn(expected, text)
        # The rules every lane gets, moved here from the skill, minus what the root contract
        # already states for a delegated root.
        rules = " ".join(text.split())
        for marker in ("Write only what is listed above, your result file and checkpoints",
                       "Paid runs, model or provider changes", "as `lane-heavy <command>`",
                       "never through your own user-question tool", "`lane checkpoint",
                       "if you cannot go on without an answer", f"whole result to {record['brief_result']}",
                       "what you rejected and why", "`RESULT: done` or `RESULT: BLOCKED <reason>`",
                       "only in your last message is not delivered"):
            self.assertIn(marker, rules)
        for contract_rule in ("is in English", "Never revert", "No `SELECT *`", "do not delegate"):
            self.assertNotIn(contract_rule, rules)

    def test_brief_refuses_an_incomplete_assignment(self) -> None:
        self.started("lane-i")
        self.assertIn("no section headed Acceptance", self.brief("lane-i", "--read-only", task="# Objective\nx\n").stderr)
        self.assertIn("pass --branch", self.brief("lane-i", "--writes", "src/").stderr)
        self.assertEqual(self.brief("lane-i").returncode, 2)  # neither --writes nor --read-only
        self.assertEqual(self.brief("lane-i", "--read-only", "--result", "rel.md").returncode, 2)
        self.assertIn("no start record", self.brief("nolane", "--read-only").stderr)
        # From inside a lane too (#167: every command but start works from any lane).
        inside = self.brief("lane-i", "--read-only", LOOMATIC_LANE="lane-r")
        self.assertEqual(inside.returncode, 0, inside.stderr)
        reader = self.brief("lane-i", "--read-only")
        self.assertEqual(reader.returncode, 0, reader.stderr)
        text = Path(json.loads((self.xdg / "lane-i/.meta/lane.json").read_text())["brief"]).read_text()
        self.assertIn("- Ownership: read-only: change nothing but your result file and checkpoints", text)
        self.assertIn("- Forge and Git authority: none: no commit", text)

    def test_send_brief_submits_the_kickoff_and_waits_on_its_result_file(self) -> None:
        self.started("lane-k")
        self.assertIn("no brief for lane-k", self.run_tool("send", "lane-k", "--brief", "--no-wait").stderr)
        self.brief("lane-k", "--read-only", "--result", str(self.base / "r.md"))
        sent = self.run_tool("send", "lane-k", "--brief", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stderr)
        record = json.loads((self.xdg / "lane-k/.meta/lane.json").read_text())
        self.assertEqual(assignment(self.xdg, "lane-k")["result_path"], str(self.base / "r.md"))
        [prompt] = self.calls_of("agent prompt lane-k")
        self.assertIn(f"coordinator pane w1:p1. Read and follow {record['brief']}. Write your whole result to "
                      f"{self.base / 'r.md'};", prompt)
        self.assertEqual(self.run_tool("send", "lane-k", "x", "--brief").returncode, 2)
        self.assertEqual(self.run_tool("send", "lane-k", "--brief", "--new-result").returncode, 2)

    def test_help_is_a_short_index_with_each_commands_rules_in_its_own_help(self) -> None:
        index = self.run_tool("--help").stdout
        self.assertLess(len(index.encode()), 4096, "keep rules in COMMAND_HELP and TOPICS")
        for command, marker in (("start", "Lane names are unique"), ("send", "--new-result` allocates"),
                                ("wait", "The wait has two phases"), ("close", "refuses a lane that"),
                                ("status", "[IDLE, NO RESULT]"), ("checkpoint", "exit 4"), ("brief", "standing rules")):
            with self.subTest(command=command):
                self.assertIn(marker, self.run_tool(command, "--help").stdout)
                self.assertNotIn(marker, index)
        everything = self.run_tool("help", "all").stdout
        for topic, marker in (("machines", "refuses before anything and names the machine to sync"), ("async", "Never `&`"),
                              ("result-file", "The assignment's result file, not the lane state"),
                              ("checkpoints", "Checkpoints hand"),
                              ("wakers", "codex queue"), ("state", "Every herdr call is bounded"),
                              ("usage-log", "evidence for counting, never authority")):
            with self.subTest(topic=topic):
                self.assertIn(topic, index)
                self.assertIn(marker, " ".join(self.run_tool("help", topic).stdout.split()))
                self.assertIn(marker.split()[0], everything)
        inside = self.run_tool("help", "wakers", LOOMATIC_LANE="lane-x")
        self.assertEqual(inside.returncode, 0, "help reads no state: a lane may use it")

    def test_lane_help_fits_in_n_lines(self) -> None:
        """#234: `lane --help` is a short index (63 lines before): one line per command, the pointers to each
        command's --help and the topics; every command's synopsis stays in `help all`."""
        index = self.run_tool("--help", COLUMNS="80")
        self.assertEqual(index.returncode, 0, index.stderr)
        self.assertLessEqual(len(index.stdout.splitlines()), 32, index.stdout)
        self.assertNotIn("lane start  <name>", index.stdout)
        self.assertIn("lane start  <name>", self.run_tool("help", "all").stdout)

    def test_each_lane_help_entry_is_small_enough_to_be_read_in_the_cli(self) -> None:
        """#139: command and topic help stays short; the longer guidance lives in the orchestration doc."""
        texts = lane_module("texts")
        for kind, entries in (("command", texts.COMMAND_HELP), ("topic", texts.TOPICS)):
            for name, text in entries.items():
                with self.subTest(kind=kind, name=name):
                    self.assertLessEqual(len(text.encode("utf-8")), 1600)

    def test_each_lane_help_topic_links_to_an_orchestration_heading(self) -> None:
        """#139: topic help points readers to a real heading in the canonical orchestration guide, and every
        orchestration link a command's help carries resolves too (headings outside fenced code only)."""
        document = (Path(__file__).parents[4] / "docs/orchestration.md").read_text()
        prose = re.sub(r"^(```|~~~).*?^\1[^\n]*$", "", document, flags=re.MULTILINE | re.DOTALL)
        anchors = {
            re.sub(r"[^a-z0-9 -]", "", heading.lower()).replace(" ", "-")
            for heading in re.findall(r"^#{1,6} +(.+?) *$", prose, re.MULTILINE)
        }
        texts = lane_module("texts")
        for name, text in texts.TOPICS.items():
            with self.subTest(topic=name):
                links = re.findall(r"docs/orchestration\.md#([a-z0-9-]+)", text)
                self.assertTrue(links, "topic help must link to docs/orchestration.md#<heading>")
                for anchor in links:
                    self.assertIn(anchor, anchors)
        for name, text in texts.COMMAND_HELP.items():
            with self.subTest(command=name):
                for anchor in re.findall(r"docs/orchestration\.md#([a-z0-9-]+)", text):
                    self.assertIn(anchor, anchors)

    def test_a_removed_command_is_argparses_invalid_choice(self) -> None:
        """#234: the commands removed in #138 (and `whoami`, folded into `status`; `history`, a jq recipe over the
        usage log now) are no commands: argparse's refusal (exit 2), no pointer of their own."""
        for command in ("inventory", "suspend", "resume", "ack", "whoami", "history"):
            with self.subTest(command=command):
                done = self.run_tool(command)
                self.assertEqual((done.returncode, done.stdout), (2, ""), done.stderr)
                self.assertIn(f"invalid choice: '{command}'", done.stderr)
                self.assertNotIn("removed in #138", done.stderr)

    def test_lane_help_is_the_texts_unchanged_under_its_own_name(self) -> None:
        """lane prints texts.py as written (`lane` renders them for itself); prog is argv[0]'s."""
        texts = lane_module("texts")
        index = self.run_tool("--help").stdout
        self.assertTrue(index.startswith("usage: lane "), index[:200])
        self.assertIn(texts.USAGE.split("\n\n")[0], index)
        self.assertTrue(self.run_tool("wait", "--help").stdout.startswith("usage: lane wait "))
        everything = self.run_tool("help", "all").stdout
        self.assertIn(texts.USAGE.strip(), everything)
        for name, text in texts.COMMAND_HELP.items():
            with self.subTest(command=name):
                self.assertIn(f"== lane {name}\n\n{text}", everything)
        for name, text in texts.TOPICS.items():
            with self.subTest(topic=name):
                self.assertIn(text, everything)
        self.assertIn("Herdr lane <lane>: CHECKPOINT <text> (still <state>); re-arm: lane wait <lane>",
                      everything)

    def test_a_launcher_without_its_package_names_the_remedy(self) -> None:
        (self.base / "lone").mkdir()
        lone = self.base / "lone/lane"
        lone.write_bytes(TOOL.read_bytes())
        result = subprocess.run([sys.executable, str(lone), "status"], capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 1)
        self.assertIn("sync the mux component", result.stderr)  # the engine is the mux component's

    def test_outcomes_say_what_the_coordinator_does_next(self) -> None:
        lane = lane_module("results")
        # The fact and the next commands; how to judge a result is the orchestration skill's.
        done = lane.result_step("lane-a", "RESULT: done")
        self.assertEqual(done, "Read it: lane result lane-a. Once accepted: lane close lane-a. "
                               "Open lanes: lane status.")
        self.assertNotIn("close lane-a", lane.result_step("lane-a", "RESULT: done", True))
        blocked = lane.result_step("lane-a", "RESULT: BLOCKED which port?")
        self.assertIn("Relay the answer: lane send lane-a", blocked)
        self.assertNotIn("close", blocked)
        for marker in ("never a blind Enter", "only within the assignment", "goes to the user with your question tool"):
            self.assertIn(marker, lane_module("texts").DIALOG_RULE)
        self.assertEqual(lane_module("texts").READ_RESULT.format(lane="lane-a"),
                         "Read its result (lane result lane-a), else its pane (lane read lane-a).")

    def test_put_copies_a_file_into_the_lane_directory(self) -> None:
        self.started("lane-p")
        brief = self.base / "brief.md"
        brief.write_text("the brief\n")
        result = self.run_tool("put", "lane-p", str(brief))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), str(self.xdg / "lane-p/brief.md"))
        self.assertEqual((self.xdg / "lane-p/brief.md").read_text(), "the brief\n")
        again = self.run_tool("put", "lane-p", str(brief), "--name", "brief-2.md")
        self.assertTrue((self.xdg / "lane-p/brief-2.md").exists(), again.stderr)
        self.assertEqual(self.run_tool("put", "lane-p", str(brief), "--name", "../x").returncode, 1)
        # The engine's own files are in .meta (#234, 13d): no put name reaches it or anything inside it.
        record = (self.xdg / "lane-p/.meta/lane.json").read_text()
        for name in (".meta", ".meta/lane.json"):
            with self.subTest(name=name):
                self.assertEqual(self.run_tool("put", "lane-p", str(brief), "--name", name).returncode, 1)
        same_name = self.run_tool("put", "lane-p", str(brief), "--name", "lane.json")
        self.assertEqual(same_name.returncode, 0, same_name.stderr)
        self.assertEqual((self.xdg / "lane-p/lane.json").read_text(), "the brief\n")
        self.assertEqual((self.xdg / "lane-p/.meta/lane.json").read_text(), record)
        self.assertEqual(self.run_tool("put", "nolane", str(brief)).returncode, 1)
        inside = self.run_tool("put", "lane-p", str(brief), "--name", "from-a-lane.md", LOOMATIC_LANE="lane-r")
        self.assertEqual(inside.returncode, 0, inside.stderr)  # from any lane (#167)
        self.assertTrue((self.xdg / "lane-p/from-a-lane.md").exists())

    def state_module(self):
        """mux_lane.state reading this test's state directory (XDG_STATE_HOME stays set while it runs)."""
        patch = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.env["XDG_STATE_HOME"]})
        patch.start()
        self.addCleanup(patch.stop)
        return lane_module("state")

    def test_brief_rereads_the_record_under_the_lock_and_keeps_a_concurrent_change(self) -> None:
        """A record change between brief's first read and its write is not overwritten."""
        self.started("lane-y")
        state, record = self.state_module(), self.xdg / "lane-y/.meta/lane.json"
        task = self.base / "task.md"
        task.write_text("## Objective\n\nx\n\n## Acceptance\n\ny\n")
        with state.records_locked():
            briefing = subprocess.Popen([sys.executable, str(TOOL), "brief", "lane-y", "--task", str(task), "--read-only"],
                                        env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.wait_until(lambda: any((self.xdg / "lane-y").glob("brief-*.md")))  # read the record, wrote the brief
            with self.assertRaises(subprocess.TimeoutExpired):
                briefing.wait(timeout=1)
            # What another writer commits while brief waits for the lock.
            state.write_json(record, {**json.loads(record.read_text()), "concurrent": "kept"})
        out, err = briefing.communicate(timeout=30)
        self.assertEqual(briefing.returncode, 0, err)
        final = json.loads(record.read_text())
        self.assertEqual(final["concurrent"], "kept")
        self.assertTrue(final["brief"].endswith(".md"))

    def wait_until(self, condition, seconds: float = 15) -> None:
        deadline = time.monotonic() + seconds
        while not condition():
            self.assertLess(time.monotonic(), deadline, "condition not met in time")
            time.sleep(0.05)

    def test_watch_returns_at_the_first_event_of_any_lane_once(self) -> None:
        self.started("lane-w")
        self.started("lane-c", "--share-cwd")
        self.started("lane-s", "--share-cwd")
        file = self.new_task("lane-w")
        self.run_tool("send", "lane-c", "go", "--no-wait")
        env = {**self.env, **constants({"mux_lane.config.WATCH_POLL_S": 0.2}), "LANE_IDLE_GRACE_S": "600"}
        # lane-c is idle after its send with no result file: settled, reported once per send.
        first = subprocess.run([sys.executable, str(TOOL), "watch", "lane-w", "lane-c", "lane-gone",
                                "--timeout-min", "0.1"], env=env, capture_output=True, text=True, timeout=30)
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertIn("Herdr lane lane-c settled: idle, with no background job of its own (no result file to check",
                      first.stdout)
        self.assertIn("lane-gone: no start record here", first.stdout)
        self.assertIn("Re-arm: lane watch lane-w --timeout-min 0.1", first.stdout)  # settled lane-c pruned
        settled = usage_rows(self.xdg, "lane-c")[-1]
        self.assertEqual((settled["ev"], settled["outcome"], settled["caller"]), ("deliver", "settled", "w9:p9"))
        self.assertEqual(cursor(self.xdg, "lane-c", "w9:p9")["reported"], ["settled"])
        watcher = subprocess.Popen([sys.executable, str(TOOL), "watch", "lane-w", "lane-c", "lane-s",
                                    "--timeout-min", "0.3"], env=env, stdout=subprocess.PIPE, text=True)
        deadline = time.monotonic() + 10
        while not watch_marker(self.xdg, "lane-w").exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertTrue(rows["lane-w"]["wait_armed"])  # the watch counts as armed
        time.sleep(0.5)
        file.write_text("done\nRESULT: done\n")
        out, _ = watcher.communicate(timeout=30)
        self.assertEqual(watcher.returncode, 0)
        self.assertIn(f"Herdr lane lane-w: {file} ends with 'RESULT: done' (lane idle). Read it: lane result "
                      "lane-w.", out)
        self.assertNotIn("lane-c settled", out)
        self.assertFalse(watch_marker(self.xdg, "lane-w").exists())
        self.assertEqual(self.run_tool("result", "lane-w").returncode, 0)
        # Delivered once: the next watch sees a checkpoint of lane-s (exit 4), not the result again. lane-s is given a
        # task first: its record holds the checkpoint baseline (none then), so this one counts (#234 B5: a lane
        # with no send kept one in its send marker, which a watch wrote).
        self.new_task("lane-s")
        (self.xdg / "lane-s/.meta").mkdir(parents=True, exist_ok=True)
        with (self.xdg / "lane-s/.meta/checkpoints").open("a") as handle:
            handle.write(json.dumps({"time": "now", "pane": "x", "text": "pick A or B"}) + "\n")
        checkpoint = subprocess.run([sys.executable, str(TOOL), "watch", "lane-w", "lane-s", "--timeout-min", "0.05"],
                                    env=env, capture_output=True, text=True, timeout=30)
        self.assertEqual(checkpoint.returncode, 4, checkpoint.stdout)
        self.assertIn("CHECKPOINT pick A or B (still idle)", checkpoint.stdout)
        (self.xdg / "lane-s/.meta").mkdir(parents=True, exist_ok=True)
        with (self.xdg / "lane-s/.meta/checkpoints").open("a") as handle:
            handle.write(json.dumps({"time": "now", "pane": "x", "text": "pick C"}) + "\n")
        checkpoint = subprocess.run([sys.executable, str(TOOL), "watch", "lane-w", "lane-s", "--timeout-min", "0.05"],
                                    env=env, capture_output=True, text=True, timeout=30)
        self.assertEqual(checkpoint.returncode, 4, checkpoint.stdout)
        self.assertIn("Herdr lane lane-s: CHECKPOINT pick C (still idle).", checkpoint.stdout)
        self.assertNotIn("RESULT: done", checkpoint.stdout)
        # One result event for lane-w (later watches stayed silent on it), one event per checkpoint of lane-s.
        # The usage log and the assignment records (#234 B5: were the lanes' .events and .sent).
        sha = hashlib.sha256(file.read_bytes()).hexdigest()
        delivered = [(row["outcome"], row.get("result_sha256")) for row in usage_rows(self.xdg, "lane-w")
                     if row["ev"] == "deliver"]
        self.assertEqual(delivered, [("result", sha), ("read", sha)])  # the watch's, then `lane result`'s
        self.assertEqual(assignment(self.xdg, "lane-w")["delivered"], sha)
        self.assertEqual([row["outcome"] for row in usage_rows(self.xdg, "lane-s") if row["ev"] == "deliver"],
                         ["checkpoint", "checkpoint"])

    def test_watch_never_calls_a_lane_with_a_delivered_result_quiet(self) -> None:
        """A result delivered before the watch (by `result`, a wait or a watch) is complete, so the
        idle lane is done, not "idle ... without a RESULT: line"."""
        self.started("lane-d")
        file = self.new_task("lane-d")
        file.write_text("RESULT: done\n")
        self.assertIn("complete", self.run_tool("result", "lane-d").stdout)  # delivered: the record has it
        quiet = subprocess.run([sys.executable, str(TOOL), "watch", "lane-d", "--timeout-min", "0.05"],
                               env={**self.env, **constants({"mux_lane.config.WATCH_POLL_S": 0.2}),
                                    "LANE_IDLE_GRACE_S": "0.3"},
                               capture_output=True, text=True, timeout=30)
        self.assertIn("no event from lane-d", quiet.stdout)
        self.assertNotIn("without a RESULT: line", quiet.stdout)
        sha = hashlib.sha256(file.read_bytes()).hexdigest()
        reads = [row for row in usage_rows(self.xdg, "lane-d") if row["ev"] == "deliver"]
        self.assertEqual([(row["outcome"], row["result_sha256"]) for row in reads], [("read", sha)])
        self.assertEqual(assignment(self.xdg, "lane-d")["delivered"], sha)
        self.assertEqual(cursor(self.xdg, "lane-d", "w9:p9")["result"], sha)

    def test_watch_reports_a_harness_error_once_per_send_like_a_wait(self) -> None:
        """The watch judges with the wait's engine, so a lane that settled on a harness error is
        "failed" (the watch had no such outcome), once per send."""
        self.started("lane-f")
        file = self.new_task("lane-f")
        env = {**self.env, **constants({"mux_lane.config.WATCH_POLL_S": 0.2}), "LANE_IDLE_GRACE_S": "600", "FAKE_SCREEN": "error"}
        first = subprocess.run([sys.executable, str(TOOL), "watch", "lane-f", "--timeout-min", "0.05"], env=env,
                               capture_output=True, text=True, timeout=30)
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertIn(f"Herdr lane lane-f settled on a harness error before {file} ended with a RESULT: line: "
                      "'■ stream error: unexpected status 401 Unauthorized'.", first.stdout)
        self.assertEqual(cursor(self.xdg, "lane-f", "w9:p9")["reported"], ["failed"])
        again = subprocess.run([sys.executable, str(TOOL), "watch", "lane-f", "--timeout-min", "0.02"], env=env,
                               capture_output=True, text=True, timeout=30)
        self.assertIn("no event from lane-f", again.stdout)
        # A wait on the lane knows it was reported too: a new send makes it news again.
        self.run_tool("send", "lane-f", "retry", "--no-wait")
        self.assertNotIn("reported", cursor(self.xdg, "lane-f", "w9:p9"))

    def test_status_shows_the_engines_situation(self) -> None:
        self.started("lane-q")
        file = self.new_task("lane-q")
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertEqual(rows["lane-q"]["situation"], "quiet")  # a snapshot: idle counts as past the grace
        self.assertIn("lane-q  ", self.run_tool("status").stdout)
        self.assertIn("idle (quiet)  wait none", self.run_tool("status").stdout)
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json", FAKE_SCREEN="error").stdout)}
        self.assertEqual(rows["lane-q"]["situation"], "failed")
        file.write_text("RESULT: done\n")
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json").stdout)}
        self.assertEqual(rows["lane-q"]["situation"], "result")

    def test_status_reads_the_process_listing_once_for_all_its_lanes(self) -> None:
        # Each idle lane's own job comes from one `ps -A` listing per status run, not one per lane.
        lanes = ("lane-p", "lane-q", "lane-s")
        for lane in lanes:
            self.started(lane)
            # Sent with the real ps: a send keys its record to the pane's shell start time (refused without it).
            sent = self.run_tool("send", lane, "go", "--no-wait")
            self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        (self.bin_dir / "ps").write_text(
            '#!/bin/sh\necho "ps $*" >> "$FAKE_LOG"\n'
            "printf '%s\\n' '  100     1  1-02:00:00 -zsh' '  200   100  1-01:59:58 claude' "
            "'  400   200    03:00:00 /bin/zsh' '  402   400    03:00:00 node'\n")
        (self.bin_dir / "ps").chmod(0o755)
        self.calls.unlink()
        result = self.run_tool("status", "--json", FAKE_SHELL_PID="100")
        self.assertEqual(result.returncode, 0, result.stderr)
        rows = {row["lane"]: row for row in json.loads(result.stdout)}
        self.assertEqual({lane: rows[lane]["own_job"] for lane in lanes}, dict.fromkeys(lanes, "pid 400 (zsh, node)"))
        ps = [line for line in self.calls.read_text().splitlines() if line.startswith("ps ")]
        self.assertEqual(ps, ["ps -A -o pid=,ppid=,etime=,comm="])
        self.assertEqual(len(self.calls_of("pane process-info")), len(lanes))
        # The text view reads it once too.
        self.calls.unlink()
        self.assertIn("own job pid 400 (zsh, node)", self.run_tool("status", FAKE_SHELL_PID="100").stdout)
        self.assertEqual([line for line in self.calls.read_text().splitlines() if line.startswith("ps ")],
                         ["ps -A -o pid=,ppid=,etime=,comm="])

    def test_start_wt_branch_creates_the_worktree_and_refuses_a_second_writer(self) -> None:
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        repo = git_repo(self.base / "repo", None)
        env = {"FAKE_WT_DIR": str(self.base)}
        first = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                              "--base", "origin/main", **env)
        self.assertEqual(first.returncode, 0, first.stderr)
        tree = self.base / "wt-feat-x"
        self.assertIn(f"worktree: created feat/x at {tree} from main", first.stdout)
        wt = [line for line in self.calls.read_text().splitlines() if line.startswith("wt ")]
        self.assertEqual(wt, [f"wt -C {repo.resolve()} switch --create feat/x --base origin/main --no-cd --no-hooks "
                              "--format json"])
        self.assertEqual(json.loads((self.xdg / "lane-t/.meta/lane.json").read_text())["cwd"], str(tree))
        self.assertTrue(any(f"--cwd {tree}" in line for line in self.calls_of("tab create")))
        # Status shows the recorded branch (text and JSON), from the record alone.
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json", **env).stdout)}
        self.assertEqual(rows["lane-t"]["branch"], "feat/x")
        self.assertIn("  branch: feat/x", self.run_tool("status", **env).stdout)
        second = self.run_tool("start", "lane-t2", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                               **env)
        self.assertEqual(second.returncode, 1)
        self.assertIn(f"lane lane-t already works in {tree}: one writer per worktree", second.stderr)
        self.assertFalse((self.xdg / "lane-t2/.meta/lane.json").exists())
        shared = self.run_tool("start", "lane-t3", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                               "--share-cwd", **env)
        self.assertEqual(shared.returncode, 0, shared.stderr)
        rows = {row["lane"]: row for row in json.loads(self.run_tool("status", "--json", **env).stdout)}
        self.assertEqual(rows["lane-t3"]["branch"], "feat/x")
        bad = self.run_tool("start", "lane-t4", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "-x", **env)
        self.assertNotEqual(bad.returncode, 0)

    def test_force_lifts_only_the_cap_never_a_taken_name_or_worktree(self) -> None:
        # #234: --force lifts the lane cap and nothing else: a recorded lane's name and the worktree another live lane
        # writes in stay refused, with nothing created, even at a cap that would admit the start.
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        repo = git_repo(self.base / "repo", None)
        env = {"FAKE_WT_DIR": str(self.base)}
        first = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x", **env)
        self.assertEqual(first.returncode, 0, first.stderr)
        tree = self.base / "wt-feat-x"
        tabs = len(self.calls_of("tab create"))
        same_name = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(self.cwd), "--force", **env)
        self.assertEqual(same_name.returncode, 1, same_name.stdout + same_name.stderr)
        self.assertIn("a lane named lane-t is already recorded", same_name.stderr)
        same_tree = self.run_tool("start", "lane-t2", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                                  "--force", **env)
        self.assertEqual(same_tree.returncode, 1, same_tree.stdout + same_tree.stderr)
        self.assertIn(f"lane lane-t already works in {tree}: one writer per worktree", same_tree.stderr)
        self.assertFalse((self.xdg / "lane-t2/.meta/lane.json").exists())
        self.assertEqual(len(self.calls_of("tab create")), tabs, "a refused start created a tab")
        # --force does lift the cap: at budget 1 (lane-t is live) a start of another name and worktree is admitted.
        other = self.run_tool("start", "lane-o", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/y",
                              "--force", FAKE_BUDGET="1", **env)
        self.assertEqual(other.returncode, 0, other.stdout + other.stderr)
        self.assertIn("at the cap, started with --force", other.stdout)

    def test_a_writer_checked_before_another_writers_pane_existed_is_refused_after_its_claim(self) -> None:
        # B passes admission (its pane listing taken then: another lane's record makes it list them) and is held in
        # `wt`; A starts in the same worktree meanwhile and releases the worktree claim once its record names it.
        # B, checking after that, must see A live on a fresh listing (never its stale admission one), and is refused;
        # once A is closed, nothing holds the worktree any more and B starts.
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        repo = git_repo(self.base / "repo", None)
        env = {"FAKE_WT_DIR": str(self.base)}
        tree = self.base / "wt-feat-x"
        self.started("lane-o")
        gate = self.base / "wt-gate"
        argv = [sys.executable, str(TOOL), "start", "lane-b", "--kind", "claude", "--cwd", str(repo), "--wt-branch",
                "feat/x"]
        held = subprocess.Popen(argv, env={**self.env, **env, "FAKE_WT_GATE": str(gate)}, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, text=True)
        self.addCleanup(lambda: held.poll() is None and held.kill())
        deadline = time.monotonic() + 20
        while not Path(f"{gate}.reached").exists() and time.monotonic() < deadline and held.poll() is None:
            time.sleep(0.05)
        self.assertTrue(Path(f"{gate}.reached").exists(), held.poll() is not None and held.communicate())
        first = self.run_tool("start", "lane-a", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x", **env)
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        gate.touch()
        out, err = held.communicate(timeout=30)
        self.assertEqual(held.returncode, 1, out + err)
        # The claim was released (not "in flight"); A's record and live pane refuse B.
        self.assertIn(f"lane lane-a already works in {tree}: one writer per worktree", err)
        self.assertFalse((self.xdg / "lane-b/.meta/lane.json").exists())
        closed = self.run_tool("close", "lane-a", "--force")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        again = self.run_tool("start", "lane-b", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x", **env)
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)

    def test_a_running_job_in_the_worktree_keeps_it_from_another_writer(self) -> None:
        # Any owner's running mux-job whose resolved cwd is the worktree or lies inside it (here a path through a
        # link): `start --wt-branch` refuses; once it ended, the writer starts.
        from test_lane_close import detached_sleep, write_job
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        repo = git_repo(self.base / "repo", None)
        env = {"FAKE_WT_DIR": str(self.base)}
        tree = self.base / "wt-feat-x"
        (tree / "src").mkdir(parents=True)
        (self.base / "link").symlink_to(tree)
        pid = detached_sleep()
        self.addCleanup(kill_group, pid)
        write_job(self.base / "xdg", "build", "some-other-lane", "running", pid=pid, summary="pnpm test",
                  cwd=str(self.base / "link/src"))
        refused = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                                **env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn(f"mux-job build (herdr, running in {self.base / 'link/src'}; stop: MUX_BACKEND=herdr mux-job "
                      f"stop build) already works in {tree}: one writer per worktree", refused.stderr)
        self.assertFalse((self.xdg / "lane-t/.meta/lane.json").exists())
        self.assertEqual(self.calls_of("tab create"), [])
        write_job(self.base / "xdg", "build", "some-other-lane", "failed", cwd=str(self.base / "link/src"))
        started = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                                **env)
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)

    def test_a_mux_job_status_that_cannot_answer_keeps_the_worktree_from_a_writer(self) -> None:
        # A job record mux-job cannot read makes `mux-job status --json` fail: no proof the worktree is free, so a
        # writer (--wt-branch) is refused and any other start only warns. With no record, mux-job is not asked.
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        repo = git_repo(self.base / "repo", None)
        env = {"FAKE_WT_DIR": str(self.base)}
        tree = self.base / "wt-feat-x"
        jobs = self.base / "xdg/mux-job/herdr"
        jobs.mkdir(parents=True)
        (jobs / "bad.json").write_text("not json")
        refused = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                                **env)
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn(f"cannot tell whether a mux-job works in {tree} (mux-job status (herdr) failed (exit 1): ",
                      refused.stderr)
        self.assertIn("one writer per worktree. Pick another --wt-branch", refused.stderr)
        self.assertNotIn("Traceback", refused.stderr)
        self.assertFalse((self.xdg / "lane-t/.meta/lane.json").exists())
        self.assertEqual(self.calls_of("tab create"), [])
        warned = self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(warned.returncode, 0, warned.stdout + warned.stderr)
        self.assertIn(f"warning: cannot tell whether a mux-job works in {self.cwd.resolve()} (", warned.stdout)
        (jobs / "bad.json").unlink()
        started = self.run_tool("start", "lane-t", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/x",
                                **env)
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)

    def test_job_rows_fails_closed_when_mux_job_cannot_answer(self) -> None:
        # In process: a backend with no record is not asked; a status that fails, cannot run or answers garbage is a
        # LaneError (the start's "cannot tell"), never an empty list.
        from unittest.mock import patch

        from mux_lane import checkouts
        from mux_lane.errors import LaneError
        jobs = self.base / "xdg/mux-job/herdr"
        jobs.mkdir(parents=True)

        def answer(code: int, stdout: str):
            return lambda *_args, **_kwargs: subprocess.CompletedProcess([], code, stdout, "boom")

        def unrunnable(*_args, **_kwargs):
            raise OSError("no such file")

        with patch.dict(os.environ, {"XDG_STATE_HOME": str(self.base / "xdg")}):
            with patch.object(checkouts.subprocess, "run", side_effect=AssertionError("asked")):
                self.assertEqual(checkouts.job_rows(), [])  # no record: nothing to ask
            (jobs / "build.json").write_text("{}")
            for run, said in ((answer(1, ""), "failed (exit 1): boom"), (answer(0, "garbage"), "failed: "),
                              (answer(0, '{"jobs": {}}'), "failed (exit 0): boom"), (unrunnable, "no such file")):
                with patch.object(checkouts.subprocess, "run", run), self.assertRaises(LaneError) as raised:
                    checkouts.job_rows()
                self.assertIn(said, str(raised.exception))
            ok = answer(0, json.dumps({"jobs": [{"name": "build", "state": "running", "cwd": "/x"}, "junk"]}))
            with patch.object(checkouts.subprocess, "run", ok):
                self.assertEqual(checkouts.job_rows(), [{"name": "build", "state": "running", "cwd": "/x",
                                                         "backend": "herdr"}])

    def test_start_wt_branch_tracks_a_branch_only_origin_has(self) -> None:
        """A --wt-branch missing locally but on origin (after a fetch) is tracked, never made from main."""
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        who = {**GIT_ENV, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t",
               "GIT_COMMITTER_EMAIL": "t@t"}
        upstream = git_repo(self.base / "upstream", None)
        subprocess.run(["git", "-C", str(upstream), "commit", "-q", "--allow-empty", "-m", "init"], check=True, env=who)
        repo = self.base / "repo"
        subprocess.run(["git", "clone", "-q", str(upstream), str(repo)], check=True, env=GIT_ENV)
        for branch in ("feat/r", "feat/s"):  # pushed after the clone: only a fetch shows them
            subprocess.run(["git", "-C", str(upstream), "branch", branch], check=True, env=GIT_ENV)
        env = {"FAKE_WT_DIR": str(self.base), "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}

        def wt_calls() -> list[str]:
            return [line for line in self.calls.read_text().splitlines() if line.startswith("wt ")]

        refused = self.run_tool("start", "lane-r0", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/r",
                                "--base", "origin/main", **env)
        self.assertEqual(refused.returncode, 1)
        self.assertIn("--wt-branch feat/r exists on origin (origin/feat/r) and --base origin/main names another base: "
                      "two candidate bases", refused.stderr)
        self.assertEqual(wt_calls(), [])
        self.assertFalse((self.xdg / "lane-r0/.meta/lane.json").exists())

        first = self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/r", **env)
        self.assertEqual(first.returncode, 0, first.stderr)
        tree = self.base / "wt-feat-r"
        self.assertIn(f"worktree: created feat/r at {tree} from origin/feat/r, tracking origin/feat/r", first.stdout)
        self.assertEqual(wt_calls(), [f"wt -C {repo.resolve()} switch feat/r --no-cd --no-hooks --format json"])

        same = self.run_tool("start", "lane-s", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/s",
                             "--base", "origin/feat/s", **env)  # the same candidate: tracked as well
        self.assertEqual(same.returncode, 0, same.stderr)
        self.assertIn("from origin/feat/s, tracking origin/feat/s", same.stdout)
        self.assertEqual(wt_calls()[-1], f"wt -C {repo.resolve()} switch feat/s --no-cd --no-hooks --format json")

        fresh = self.run_tool("start", "lane-n", "--kind", "claude", "--cwd", str(repo), "--wt-branch", "feat/new",
                              **env)  # on no remote: a new branch from the default branch, as before
        self.assertEqual(fresh.returncode, 0, fresh.stderr)
        self.assertIn(f"worktree: created feat/new at {self.base / 'wt-feat-new'} from main, no upstream", fresh.stdout)
        self.assertEqual(wt_calls()[-1], f"wt -C {repo.resolve()} switch --create feat/new --no-cd --no-hooks "
                                         "--format json")

    def test_a_start_over_the_lane_budget_names_the_idle_lanes(self) -> None:
        self.started("lane-1", FAKE_BUDGET="5")
        refused = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="1")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("Idle or done lanes there: lane-1 (idle", refused.stderr)
        self.assertIn("lane close <name>", refused.stderr)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
