#!/usr/bin/env python3
"""The autoname Herdr plugin names unnamed agent panes after their branch or session title; fake herdr, real git."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[4]
PLUGIN = ROOT / "tools/mux/herdr-plugins/autoname"
FAKE_HERDR = """#!/usr/bin/env python3
import json, os, sys
path = os.environ["FAKE_STATE"]
state = json.load(open(path))
args = sys.argv[1:]
open(os.environ["FAKE_LOG"], "a").write(" ".join(args) + "\\n")
if args[:2] == ["pane", "get"]:
    pane = next((p for p in state["panes"] if p["pane_id"] == args[2]), None)
    print(json.dumps({"result": {"pane": pane}}) if pane else "")
elif args[:2] == ["pane", "rename"]:
    next(p for p in state["panes"] if p["pane_id"] == args[2])["label"] = args[3]
    print(json.dumps({"result": {}}))
elif args[:2] == ["tab", "list"]:
    print(json.dumps({"result": {"tabs": state["tabs"]}}))
elif args[:2] == ["tab", "rename"]:
    next(t for t in state["tabs"] if t["tab_id"] == args[2])["label"] = args[3]
    print(json.dumps({"result": {}}))
json.dump(state, open(path, "w"))
"""


class AutonameTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        base = Path(self.tmp.name).resolve()
        self.herdr = base / "herdr"
        self.herdr.write_text(FAKE_HERDR)
        self.herdr.chmod(0o755)
        self.state, self.log, self.plugin_state = base / "state.json", base / "calls.log", base / "plugin-state"
        self.repo = base / "repo"
        env = {**os.environ, "GIT_CONFIG_GLOBAL": str(base / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"}
        for args in (["init", "-q", "-b", "main", str(self.repo)], ["-C", str(self.repo), "commit", "-q", "--allow-empty",
                     "-m", "init"], ["-C", str(self.repo), "worktree", "add", "-q", "-b", "feat/fast-lanes", str(base / "wt")]):
            subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *args], check=True, env=env,
                           capture_output=True)
        self.worktree = base / "wt"

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def fire(self, pane: dict, tab_label: str = "3") -> dict:
        if not self.state.exists():
            self.state.write_text(json.dumps({"panes": [pane], "tabs": [{"tab_id": pane["tab_id"], "label": tab_label}]}))
        event = {"event": "pane_agent_status_changed", "data": {"pane_id": pane["pane_id"], "agent_status": "idle"}}
        env = {**os.environ, "HERDR_BIN_PATH": str(self.herdr), "HERDR_PLUGIN_EVENT_JSON": json.dumps(event),
               "HERDR_PLUGIN_STATE_DIR": str(self.plugin_state), "FAKE_STATE": str(self.state), "FAKE_LOG": str(self.log)}
        result = subprocess.run([sys.executable, str(PLUGIN / "autoname.py")], env=env, capture_output=True, text=True,
                                timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(self.state.read_text())

    def pane(self, **fields: object) -> dict:
        return {"pane_id": "w1:p2", "tab_id": "w1:t2", "agent": "claude", "label": None, "cwd": str(self.repo),
                "terminal_title_stripped": "Revisione test di bootstrap", **fields}

    def test_manifest_subscribes_one_event_and_runs_the_script(self) -> None:
        manifest = tomllib.loads((PLUGIN / "herdr-plugin.toml").read_text())
        self.assertEqual(manifest["id"], "loomatic.autoname")
        self.assertEqual([e["on"] for e in manifest["events"]], ["pane.agent_status_changed"])
        self.assertIn("$HERDR_PLUGIN_ROOT/autoname.py", " ".join(manifest["events"][0]["command"]))

    def test_session_title_names_pane_and_numbered_tab(self) -> None:
        state = self.fire(self.pane())
        self.assertEqual(state["panes"][0]["label"], "revisione-test-di-bootstrap")
        self.assertEqual(state["tabs"][0]["label"], "revisione-test-di-bootstrap")

    def test_a_task_branch_wins_over_the_title(self) -> None:
        state = self.fire(self.pane(cwd=str(self.worktree)))
        self.assertEqual(state["panes"][0]["label"], "feat-fast-lanes")

    def test_codex_suffix_long_titles_and_accents(self) -> None:
        state = self.fire(self.pane(agent="codex", terminal_title_stripped="Aggiornamento cache sessioni e password policy | app"))
        self.assertEqual(state["panes"][0]["label"], "aggiornamento-cache-sessioni")
        self.assertLessEqual(len(state["panes"][0]["label"]), 32)

    def test_names_set_by_others_are_kept(self) -> None:
        state = self.fire(self.pane(label="my-own-name"))
        self.assertEqual(state["panes"][0]["label"], "my-own-name")
        self.assertNotIn("rename", self.log.read_text())

    def test_a_tab_someone_named_is_kept_but_the_pane_is_named(self) -> None:
        state = self.fire(self.pane(), tab_label="team-notes")
        self.assertEqual(state["panes"][0]["label"], "revisione-test-di-bootstrap")
        self.assertEqual(state["tabs"][0]["label"], "team-notes")

    def test_its_own_name_follows_a_new_title_then_stops_when_renamed(self) -> None:
        self.fire(self.pane())
        state = json.loads(self.state.read_text())
        state["panes"][0]["terminal_title_stripped"] = "Backup CNPG pre-deploy"
        self.state.write_text(json.dumps(state))
        self.assertEqual(self.fire(self.pane())["panes"][0]["label"], "backup-cnpg-pre-deploy")
        state = json.loads(self.state.read_text())
        state["panes"][0]["label"] = "user-choice"
        self.state.write_text(json.dumps(state))
        self.assertEqual(self.fire(self.pane())["panes"][0]["label"], "user-choice")

    def test_generic_titles_shells_and_failures_do_nothing(self) -> None:
        # Antigravity's own titles are generic too (issue #141), as the other harnesses' are.
        for fields in ({"terminal_title_stripped": "repo"}, {"terminal_title_stripped": "Claude Code"},
                       {"agent": None}, {"terminal_title_stripped": ""},
                       {"agent": "agy", "terminal_title_stripped": "agy"},
                       {"agent": "agy", "terminal_title_stripped": "Antigravity"},
                       {"agent": "agy", "terminal_title_stripped": "antigravity-cli"}):
            with self.subTest(fields=fields):
                self.state.unlink(missing_ok=True)
                self.assertIsNone(self.fire(self.pane(**fields))["panes"][0]["label"])
        self.state.write_text(json.dumps({"panes": [], "tabs": []}))
        self.fire(self.pane())  # unknown pane: silent


if __name__ == "__main__":
    unittest.main()
