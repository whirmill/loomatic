#!/usr/bin/env python3
"""lane start: placement, routing and roles, login and model checks, budgets, fresh main, the exec-time guard and the start's own refusals and rollbacks."""
from __future__ import annotations

import importlib
import importlib.util
import json
import os
import subprocess
import sys
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

from engram_fixture import Memory
from gate_python import system_path
import fake_rex_hygiene as hygiene
from test_lane_core import (  # noqa: E402
    GIT_ENV, LANE_ENV_LINE, LifecycleTestCase, ROOT, TOOL, git_repo, lane_module, no_auto_prune,
)


class LifecycleStartTests(LifecycleTestCase):
    """start: placement, roles, logins, budgets and refusals."""

    def test_start_places_names_and_starts_with_full_access(self) -> None:
        # A Claude lane starts lean: never the Chrome integration.
        for kind, flags in (("claude", "--permission-mode bypassPermissions --no-chrome --autocompact 600k --model opus"),
                            ("codex", "--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust "
                                      "-m gpt-6.1-sol -c model_reasoning_effort=high")):
            with self.subTest(kind=kind):
                model = "opus" if kind == "claude" else "gpt-6.1-sol"
                effort = [] if kind == "claude" else ["--effort", "high"]
                result = self.run_tool("start", f"lane-{kind}", "--kind", kind, "--cwd", str(self.cwd), "--model", model, *effort)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("login ok", result.stdout)
                create = self.calls_of("tab create")[-1]
                self.assertIn("--workspace w1 --label lane-", create)
                self.assertTrue(create.endswith("--no-focus"))
                start = self.calls_of("agent start")[-1]
                self.assertTrue(start.endswith(f"-- {flags}"), start)
        self.assertEqual([p["label"] for p in self.panes()][1:], ["lane-claude", "lane-codex"])
        typed = {p["label"]: p["typed"] for p in self.panes()[1:]}
        # One pane run: the lane marker and the Claude lane's defaults in one export, then the exec-time guard.
        self.assertEqual(len(typed["lane-claude"]), 1)
        export, _, guard = typed["lane-claude"][0].partition(";")
        # Which start of that name it is, as on Rex: mux-job records it as its owner's generation.
        generation = {name: json.loads((self.base / f"xdg/lane/{name}.lane").read_text())["generation"]
                      for name in ("lane-claude", "lane-codex")}
        self.assertEqual(export, " export LOOMATIC_LANE=lane-claude LOOMATIC_LANE_ALLOW= "
                                 f"LOOMATIC_LANE_GENERATION={generation['lane-claude']} "
                                 "ENABLE_CLAUDEAI_MCP_SERVERS=false "
                                 "CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0")
        self.assertRegex(guard, LANE_ENV_LINE)
        self.assertEqual(len(typed["lane-codex"]), 1)
        self.assertEqual(typed["lane-codex"][0].partition(";")[0],
                         " export LOOMATIC_LANE=lane-codex LOOMATIC_LANE_ALLOW= "
                         f"LOOMATIC_LANE_GENERATION={generation['lane-codex']}")
        self.assertIn("model: Opus 5.5", self.run_tool("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd)).stdout)

    def test_opus_non_coordinator_starts_pin_autocompact_and_records_it(self) -> None:
        cases = (
            ("opus-default", "claude", "Opus 5.5", None, True),
            ("opus-explicit-role", "claude", "claude-opus-5-5", "writer", True),
            ("coordinator", "claude", "opus", "coordinator", False),
            ("sonnet", "claude", "claude-sonnet-5-5", None, False),
            ("haiku", "claude", "claude-haiku-5-5", None, False),
            ("no-model", "claude", None, None, False),
            ("codex-opus", "codex", "opus", None, False),
            ("pi-opus", "pi", "google-ai-ultra/claude-opus-5.5", None, False),  # a subscription provider: billing admits it
            ("agy-opus", "agy", "opus", None, False),
        )
        env = self.routing(self.ROUTES)
        for name, kind, model, role, expected in cases:
            with self.subTest(name=name):
                args = ["start", name, "--kind", kind, "--cwd", str(self.cwd)]
                if model is not None:
                    args.extend(("--model", model))
                if role is not None:
                    args.extend(("--role", role))
                if kind in ("codex", "pi") or role == "coordinator":
                    args.extend(("--effort", "high"))
                args.append("--force")
                result = self.run_tool(*args, **(env if role == "writer" else {}))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                start = self.calls_of("agent start")[-1]
                self.assertEqual(start.count("--autocompact"), 1 if expected else 0, start)
                if expected:
                    self.assertIn("--autocompact 600k", start)
                record = json.loads((Path(self.tmp.name) / f"xdg/lane/{name}.lane").read_text())
                self.assertEqual(record.get("autocompact"), "600k" if expected else None)

    def test_start_workspace_label_resolves_to_its_id(self) -> None:
        # `--workspace <label>`: the record keeps the workspace's ID (later calls need an ID), the tab opens there.
        lanes = Path(self.tmp.name) / "xdg/lane"
        started = self.run_tool("start", "lane-label", "--kind", "claude", "--cwd", str(self.cwd), "--workspace", "other")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertEqual(json.loads((lanes / "lane-label.lane").read_text())["workspace_id"], "w2")
        self.assertIn("--workspace w2 ", self.calls_of("tab create")[-1])

    def test_start_workspace_unknown_label_is_refused_before_anything_is_created(self) -> None:
        lanes = Path(self.tmp.name) / "xdg/lane"
        tabs = self.calls_of("tab create")
        refused = self.run_tool("start", "lane-nowhere", "--kind", "claude", "--cwd", str(self.cwd),
                                "--workspace", "nowhere")
        self.assertNotEqual(refused.returncode, 0, refused.stdout)
        self.assertIn("--workspace nowhere: no Herdr workspace has that ID or label", refused.stderr)
        self.assertEqual(self.calls_of("tab create"), tabs)
        self.assertEqual(sorted(path.name for path in lanes.glob("lane-nowhere*")), [])

    def test_a_lane_tab_shell_starts_with_the_lane_marker(self) -> None:
        # The marker is in the new tab's environment from its creation (herdr tab create --env), before its shell's
        # first prompt and before start_agent's export: the zsh direnv hook stays off, so no .envrc loads there.
        result = self.run_tool("start", "lane-m", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 0, result.stderr)
        create = self.calls_of("tab create")[-1]
        self.assertIn(f"--cwd {os.path.realpath(self.cwd)} --env LOOMATIC_LANE=lane-m "
                      "--no-focus", create)
        calls = self.calls.read_text().splitlines()
        self.assertLess(calls.index(create), min(n for n, line in enumerate(calls) if line.startswith("herdr pane run")))
        pane = next(p for p in self.panes() if p["label"] == "lane-m")
        # only the marker: the rest stays in the export
        self.assertEqual(pane["env"], {"LOOMATIC_LANE": "lane-m"})
        self.assertTrue(pane["typed"][0].startswith(" export LOOMATIC_LANE=lane-m "))
        self.assertEqual(pane["marked"], [True] * len(pane["typed"]))  # every line reached a marked shell

    def test_a_role_takes_its_route_from_the_routing_table(self) -> None:
        # --role resolves --kind, --model and --effort from the machine's table and says which route it used.
        env = self.routing(self.ROUTES)
        result = self.run_tool("start", "lane-w", "--role", "writer", "--cwd", str(self.cwd), **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"role writer: claude / claude-opus-5-5 / high (from {env['XDG_CONFIG_HOME']}/mux/routing.toml)",
                      result.stdout)
        start = self.calls_of("agent start")[-1]
        self.assertIn("--kind claude", start)
        self.assertTrue(start.endswith("--model claude-opus-5-5 --effort high"), start)
        record = json.loads((Path(self.tmp.name) / "xdg/lane/lane-w.lane").read_text())
        self.assertEqual((record["kind"], record["model"], record["effort"], record["role"]),
                         ("claude", "claude-opus-5-5", "high", "writer"))
        # An agy route without effort passes none; a pi route's model reaches the login check.
        self.assertEqual(self.run_tool("start", "lane-r", "--role", "review", "--cwd", str(self.cwd), **env).returncode, 0)
        self.assertTrue(self.calls_of("agent start")[-1].endswith("--model gemini-4-neon-high"))
        self.assertEqual(self.run_tool("start", "lane-v", "--role", "ops", "--cwd", str(self.cwd),
                                       **env).returncode, 0)
        self.assertIn("pi auth check --model openai-codex/gpt-6.1-sol --json --no-refresh",
                      self.calls.read_text())
        # A Pi lane runs Pi's regular TUI: no one-time fullscreen intro over the lane's prompt.
        self.assertTrue(self.calls_of("agent start")[-1].endswith(
            "-- --model openai-codex/gpt-6.1-sol --thinking high"))

    def test_explicit_flags_win_over_the_role(self) -> None:
        env = self.routing(self.ROUTES)
        result = self.run_tool("start", "lane-w", "--role", "writer", "--kind", "claude", "--model", "opus",
                               "--effort", "medium", "--cwd", str(self.cwd), **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("role writer: claude / opus / medium", result.stdout)
        self.assertIn("explicit --model, --effort", result.stdout)
        self.assertTrue(self.calls_of("agent start")[-1].endswith("--model opus --effort medium"))

    def test_role_refusals_create_nothing(self) -> None:
        # Unknown role, no table, no entry, xhigh/max, a fallback that is no table, a list, another kind: refused, no
        # substitute (the fallback table's own rules: test_lane_fallback.py).
        writer = '[roles.writer]\nkind = "claude"\nmodel = "claude-opus-5-5"\n'
        cases = (
            (self.ROUTES, ["--role", "reviewer"], "invalid choice: 'reviewer'"),
            (None, ["--role", "writer"], "--role needs a routing table"),
            (writer, ["--role", "ops"], "has no [roles.ops]"),
            (writer + 'effort = "xhigh"\n', ["--role", "writer"], "effort xhigh is refused"),
            (writer + 'effort = "max"\n', ["--role", "writer"], "effort max is refused"),
            (writer + 'fallback = "sonnet"\n', ["--role", "writer"], "[roles.writer.fallback] must be a table"),
            ('[[roles.writer]]\nkind = "claude"\n', ["--role", "writer"], "[roles.writer] must be a table"),
            (writer + 'alternative = "sonnet"\n', ["--role", "writer"], "unknown key(s) alternative"),
            ('[roles.writer]\nkind = "claude"\nmodel = ["claude-opus-5-5", "sonnet"]\n', ["--role", "writer"],
             "model must be a non-empty string (one value, never a list)"),
            ('[roles.writer]\nmodel = "opus"\n', ["--role", "writer"], "kind is required"),
            ('[roles.writer]\nkind = "gemini"\n', ["--role", "writer"], "unknown kind gemini"),
            ('[roles.review]\nkind = "pi"\n', ["--role", "review"], "a pi route needs a model"),
            (writer + '[roles.lead]\nkind = "claude"\n', ["--role", "writer"], "[roles.lead]: unknown role"),
            ('fallback = true\n' + writer, ["--role", "writer"], "unknown top-level key(s) fallback"),
            ("[roles.writer\n", ["--role", "writer"], "unreadable routing table"),
            (self.ROUTES, ["--role", "writer", "--kind", "codex"], "--kind codex differs from role writer's kind claude"),
            (self.ROUTES, [], "--kind or --role is required"),
        )
        for text, flags, words in cases:
            with self.subTest(flags=flags, words=words):
                result = self.run_tool("start", "lane-z", *flags, "--cwd", str(self.cwd), **self.routing(text))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(words, result.stderr)
                self.assertEqual(self.calls_of("tab create"), [])
                self.assertFalse((Path(self.tmp.name) / "xdg/lane/lane-z.lane").exists())

    def test_a_retired_role_section_is_refused_naming_it(self) -> None:
        # #155: test-author and harness-verify are retired; a table that still routes them is refused, as an
        # unknown role is, naming the retirement, and nothing is created.
        writer = '[roles.writer]\nkind = "claude"\nmodel = "claude-opus-5-5"\n'
        for role, section in (("test-author", '[roles.test-author]\nkind = "codex"\n'),
                              ("test-author", '[[roles.test-author]]\nkind = "codex"\n'),
                              ("harness-verify", '[roles.harness-verify]\nkind = "pi"\nmodel = "p/m"\n')):
            with self.subTest(section=section):
                result = self.run_tool("start", "lane-z", "--role", "writer", "--cwd", str(self.cwd),
                                       **self.routing(writer + section))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f"[roles.{role}]: role {role} is retired", result.stderr)
                self.assertEqual(self.calls_of("tab create"), [])
                self.assertFalse((Path(self.tmp.name) / "xdg/lane/lane-z.lane").exists())

    def test_the_example_routing_table_is_valid_and_neutral(self) -> None:
        routing = lane_module("routing")
        example = ROOT / "config/routing.example.toml"
        routes = routing.load_table(example)
        self.assertEqual(set(routes), set(routing.ROLES))
        flat = list(routes.values())
        self.assertTrue(all(route.effort not in routing.REFUSED_EFFORTS for route in flat))
        # No account, plan or model of anyone's: the Pi routes carry the placeholder, the others no model.
        self.assertEqual({role: route.model for role, route in routes.items()},
                         {"writer": None, "review": "<provider>/<model>", "ops": None, "coordinator": None})
        self.assertTrue(all(route.fallback is None for route in flat), "a fallback is only an example")
        settings = "\n".join(line.split("#", 1)[0] for line in example.read_text().splitlines()).lower()
        for personal in ("opus", "gpt-", "gemini", "deepseek", "openrouter", "google-ai-ultra", "openai-codex",
                         "ultra"):
            self.assertNotIn(personal, settings)
        # The commented review fallback is a valid example once uncommented.
        raw = example.read_text()
        review_block = '# [roles.review.fallback]\n# kind = "agy"\n# model = "<model>"'
        self.assertIn(review_block, raw)
        uncommented = raw.replace(review_block, '[roles.review.fallback]\nkind = "agy"\nmodel = "<model>"', 1)
        table = Path(self.tmp.name) / "routing.toml"
        table.write_text(uncommented)
        loaded = routing.load_table(table)
        fallback = loaded["review"].fallback
        self.assertEqual((fallback.kind, fallback.model, fallback.effort), ("agy", "<model>", None))
        self.assertEqual(routing.table_path({"HOME": "/h"}), Path("/h/.config/mux/routing.toml"))
        self.assertEqual(routing.table_path({"HOME": "/h", "XDG_CONFIG_HOME": "/x"}), Path("/x/mux/routing.toml"))

    def test_agy_starts_with_full_access_model_and_effort_after_its_login_check(self) -> None:
        result = self.run_tool("start", "lane-g", "--kind", "agy", "--cwd", str(self.cwd), "--model",
                               "gemini-3.8-flash-high", "--effort", "high")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("login ok (agy)", result.stdout)
        self.assertIn("agy models", self.calls.read_text())
        start = self.calls_of("agent start")[-1]
        self.assertIn("--kind agy", start)
        self.assertTrue(start.endswith("-- --dangerously-skip-permissions --settings {\"agentMode\":\"\"} "
                                       "--model gemini-3.8-flash-high --effort high"), start)
        refused = self.run_tool("start", "lane-h", "--kind", "agy", "--cwd", str(self.cwd), FAKE_LOGIN="false")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("Login belongs to the user", refused.stderr)

    def test_the_model_line_survives_terminal_padding(self) -> None:
        result = self.run_tool("start", "lane-m", "--kind", "pi", "--cwd", str(self.cwd), "--model",
                               "openai-codex/glm-5.3-flash", FAKE_SCREEN="pi")
        self.assertIn("(zai) glm-5.3-flash • high", result.stdout)

    def test_the_model_line_matches_a_claude_id_to_its_display_name(self) -> None:
        result = self.run_tool("start", "lane-n", "--kind", "claude", "--cwd", str(self.cwd), "--model", "claude-opus-5-5")
        self.assertIn("model: Opus 5.5 · Claude Max", result.stdout)

    def test_start_refuses_a_missing_login_before_creating_anything(self) -> None:
        result = self.run_tool("start", "lane-a", "--kind", "claude", "--cwd", str(self.cwd), FAKE_LOGIN="false")
        self.assertEqual(result.returncode, 1)
        self.assertIn("Login belongs to the user", result.stderr)
        self.assertEqual(self.calls_of("tab create"), [])

    def test_pi_login_check_never_refreshes(self) -> None:
        self.run_tool("start", "lane-p", "--kind", "pi", "--cwd", str(self.cwd), "--model", "openai-codex/gpt-6.1-sol")
        self.assertIn("pi auth check --model openai-codex/gpt-6.1-sol --json --no-refresh", self.calls.read_text())
        # Without <provider>/<model> Pi would pick its own default provider: refused as ambiguous, before any login
        # check or pane (#160).
        refused = self.run_tool("start", "lane-q", "--kind", "pi", "--cwd", str(self.cwd))
        self.assertEqual(refused.returncode, 1)
        self.assertIn("--model must be <provider>/<model>", refused.stderr)
        self.assertEqual(self.calls_of("tab create")[1:], [])

    def test_a_busy_new_pane_is_retried(self) -> None:
        result = self.run_tool("start", "lane-b", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUSY="2")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(self.calls_of("agent start")), 3)

    def test_a_refused_send_to_a_new_pane_is_retried(self) -> None:
        # A new tab's shell before its line editor is up: herdr refuses the long start line (pane_send_failed,
        # canonical mode) and asks to retry; the start waits and types it again, once.
        result = self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd), FAKE_SEND_FAIL="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(self.calls_of("pane run")), 2)
        typed = next(p for p in self.panes() if p["label"] == "lane-r")["typed"]
        self.assertEqual(len(typed), 1)
        self.assertTrue(typed[0].startswith(" export LOOMATIC_LANE=lane-r"), typed[0])
        self.assertEqual(len(self.calls_of("agent start")), 1)

    def test_any_other_send_failure_fails_the_start_at_once(self) -> None:
        result = self.run_tool("start", "lane-s", "--kind", "claude", "--cwd", str(self.cwd), FAKE_SEND_FAIL="1",
                               FAKE_SEND_CODE="pane_not_found")
        self.assertEqual(result.returncode, 1)
        self.assertIn("pane_not_found", result.stderr)
        self.assertEqual(len(self.calls_of("pane run")), 1)
        self.assertEqual(self.calls_of("agent start"), [])
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])

    def test_a_failed_start_closes_the_pane_it_created(self) -> None:
        result = self.run_tool("start", "lane-f", "--kind", "claude", "--cwd", str(self.cwd), FAKE_START="broken")
        self.assertEqual(result.returncode, 1)
        self.assertEqual([p["label"] for p in self.panes()], ["coordinator"])
        self.assertIn("lane-f: not started by lane start", self.run_tool("close", "lane-f").stdout)
        self.assertFalse((self.base / "xdg/lane/lane-f.released").exists())

    def test_a_failed_pane_rename_closes_the_tab_it_created(self) -> None:
        # The tab exists once `tab create` answers: a step after it that fails closes it again, as Rex's
        # open_lane closes its block when `block rename` fails.
        real = self.bin_dir / "herdr-real"
        (self.bin_dir / "herdr").rename(real)
        (self.bin_dir / "herdr").write_text(f'#!/bin/sh\nif [ "$1 $2" = "pane rename" ]; then echo \'{{"error":'
                                           f'{{"code":"refused"}}}}\' >&2; exit 1; fi\nexec "{real}" "$@"\n')
        (self.bin_dir / "herdr").chmod(0o755)
        result = self.run_tool("start", "lane-n", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 1)
        self.assertIn("refused", result.stderr)
        self.assertEqual(len(self.calls_of("tab create")), 1)
        self.assertEqual(self.calls_of("pane close"), ["herdr pane close w1:p2"])
        self.assertEqual([p["pane_id"] for p in self.panes()], ["w1:p1"])
        self.assertFalse((self.base / "xdg/lane/lane-n.lane").exists())

    def test_a_failed_screen_read_is_unreadable_and_falls_back_to_the_recorded_pane(self) -> None:
        # herdr agent read answering an error (JSON on stdout, exit 1) is no screen: as Rex's capture_lines, the
        # model line says so instead of searching the error; by name failing, the recorded pane is read.
        real = self.bin_dir / "herdr-real"
        (self.bin_dir / "herdr").rename(real)
        (self.bin_dir / "herdr").write_text(
            '#!/bin/sh\nif [ "$1 $2" = "agent read" ] && { [ -n "$FAKE_READ_FAILS" ] || [ "$3" = lane-m ]; }; then\n'
            '  echo \'{"error":{"code":"agent_not_found","message":"no agent high on Opus"}}\'; exit 1\nfi\n'
            f'exec "{real}" "$@"\n')
        (self.bin_dir / "herdr").chmod(0o755)
        failed = self.run_tool("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd), FAKE_READ_FAILS="1")
        self.assertEqual(failed.returncode, 0, failed.stderr)
        self.assertIn("model: screen not readable", failed.stdout)
        self.assertNotIn("agent_not_found", failed.stdout)
        by_pane = self.run_tool("start", "lane-m", "--kind", "claude", "--cwd", str(self.cwd), "--share-cwd")
        self.assertEqual(by_pane.returncode, 0, by_pane.stderr)
        self.assertIn("model: Opus 5.5 · Claude Max", by_pane.stdout)
        pane = self.record("lane-m")["pane_id"]
        self.assertIn(f"herdr agent read {pane} --source recent-unwrapped", self.calls.read_text().splitlines())

    def test_a_missing_cwd_is_refused_before_anything_is_created(self) -> None:
        # As the Rex runner and a remote preflight refuse it: no fresh main, trust or tab for a path that is no
        # directory here.
        missing = self.base / "missing"
        refused = self.run_tool("start", "lane-d", "--kind", "codex", "--cwd", str(missing))
        self.assertEqual(refused.returncode, 1)
        self.assertIn(f"{missing} is not a directory on this machine", refused.stderr)
        file = self.base / "a-file"
        file.write_text("")
        refused = self.run_tool("start", "lane-d", "--kind", "codex", "--cwd", str(file))
        self.assertIn("is not a directory on this machine", refused.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/lane-d.lane").exists())

    def test_the_guard_errors_go_to_the_lanes_log_and_values_are_quoted(self) -> None:
        # Rex's runner logs a guard it could not set up; the Herdr pane's shell appends the guard's errors there.
        started = self.run_tool("start", "lane-q", "--kind", "claude", "--cwd", str(self.cwd), "--allow", "merge")
        self.assertEqual(started.returncode, 0, started.stderr)
        [typed] = [p for p in self.panes() if p.get("agent") == "lane-q"][0]["typed"]
        log = self.base / "xdg/lane/lane-q.log"
        self.assertIn(f"lane-env </dev/null 2>>{log}) && ", typed)
        self.assertIn(f">>{log} 2>/dev/null; exit 1; }}; unset _le", typed)  # a refused start is logged there too
        backend = lane_module("backend_herdr")
        line = backend.lane_env_line("lane-q")
        self.assertIn("2>>", line)
        self.assertIn('/lane/lane-q.log) && [ -n "$_le" ]', line)
        self.assertIn('lane-env </dev/null 2>>/dev/null) && ', backend.lane_env_line())  # no lane name: nowhere
        # A value the shell would split is quoted (Rex passes them as argv); an empty one stays `KEY=`.
        typed_lines: list[str] = []
        with unittest.mock.patch.object(backend, "pane_run", lambda pane, command: typed_lines.append(command)), \
                unittest.mock.patch.object(backend, "herdr_json", return_value={}):
            backend.HerdrBackend().start_agent("lane-q", "claude", "w1:p2", {"LOOMATIC_LANE": "lane-q",
                                               "LOOMATIC_LANE_ALLOW": "", "EXTRA": "a b;c"}, ["claude"])
        self.assertTrue(typed_lines[0].startswith(" export LOOMATIC_LANE=lane-q LOOMATIC_LANE_ALLOW= EXTRA='a b;c'; "),
                        typed_lines[0])

    def test_start_resume_per_kind_with_flags_only_from_the_start(self) -> None:
        # The per-kind resume arguments match the Herdr backend start path.
        # given to `herdr agent start` after `--` (Herdr runs the kind's own CLI).
        expected = {
            "claude": ["--resume", "s-claude", "--permission-mode", "bypassPermissions", "--no-chrome",
                       "--model", "fable", "--effort", "high"],
            "codex": ["resume", "s-codex", "--dangerously-bypass-approvals-and-sandbox",
                      "--dangerously-bypass-hook-trust", "-m", "fable", "-c", "model_reasoning_effort=high"],
            "pi": ["--session", "s-pi", "--model", "openai-codex/fable", "--thinking", "high"],
            "agy": ["--conversation", "s-agy", "--dangerously-skip-permissions", "--settings", '{"agentMode":""}',
                    "--model", "fable", "--effort", "high"],
        }
        argv_log = Path(str(self.calls) + ".argv")
        for kind, argv in expected.items():
            name = f"lane-{kind}"
            # A resumed pi route names its <provider>/<model> (#160): a subscription provider here.
            model = "openai-codex/fable" if kind == "pi" else "fable"
            done = self.run_tool("start", name, "--kind", kind, "--cwd", str(self.cwd), "--model", model,
                                 "--effort", "high", "--resume", f"s-{kind}", "--share-cwd")
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            self.assertIn("resuming its session", done.stdout)
            self.assertNotIn(f"s-{kind}", done.stdout + done.stderr)
            started = json.loads(argv_log.read_text().splitlines()[-1])
            self.assertEqual(started[:3], ["agent", "start", name])
            self.assertEqual(started[started.index("--") + 1:], argv, kind)
            record = self.record(name)
            self.assertEqual((record["resume"], record["model"], record["effort"]), (f"s-{kind}", model, "high"))

    def test_start_rollback_cannot_delete_a_replacement_generation_or_its_pane(self) -> None:
        result = self.run_tool("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd),
                               FAKE_START="broken", FAKE_RECORD_HOOK="start:replace")
        self.assertIn("agent_launch_failed", result.stderr)
        self.assertEqual(self.record("lane-r")["generation"], "foreign-generation")
        self.assertEqual(self.calls_of("pane close"), [])
        self.assertFalse((self.base / "xdg/lane/lane-r.released").exists())

    def test_a_startup_dialog_exits_3(self) -> None:
        result = self.run_tool("start", "lane-d", "--kind", "codex", "--cwd", str(self.cwd), FAKE_START="dialog")
        self.assertEqual(result.returncode, 3)
        self.assertIn("stopped on a dialog", result.stderr)
        self.assertIn("never a blind Enter", result.stderr)

    def test_start_honors_the_lane_budget_override_of_lane_heavy(self) -> None:
        # The real lane-heavy on the test's own slot directory (LANE_HEAVY_DIR, as LifecycleTestCase sets it).
        real = {"LANE_HEAVY_BIN": str(TOOL.with_name("lane-heavy")), "LANE_HEAVY_LANE_BUDGET": "1",
                "LANE_HEAVY_DIR": self.env["LANE_HEAVY_DIR"]}
        # --force: the real load of the machine running the test must not decide it.
        first = self.run_tool("start", "lane-1", "--kind", "claude", "--cwd", str(self.cwd), "--force", **real)
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertIn("0 live lane(s) of this machine there (budget 1 from LANE_HEAVY_LANE_BUDGET)", first.stdout)
        second = self.run_tool("start", "lane-2", "--kind", "claude", "--cwd", str(self.cwd), "--force", **real)
        self.assertIn("1 lanes reach the budget of 1", second.stdout)
        third = self.run_tool("start", "lane-3", "--kind", "claude", "--cwd", str(self.cwd), "--force",
                              LANE_HEAVY_BIN=real["LANE_HEAVY_BIN"], LANE_HEAVY_LANE_BUDGET="")
        self.assertRegex(third.stdout, r"\(budget \d+\); lane-heavy slots")

    def test_start_backgrounded_with_amp_warns_that_it_arms_no_wait(self) -> None:
        command = " ".join([sys.executable, str(TOOL), "start", "lane-z", "--kind", "claude", "--cwd", str(self.cwd)])
        result = subprocess.run(["sh", "-c", f"{command} & wait $!"], env=self.env, capture_output=True, text=True,
                                timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("warning: this runs as `... &` inside a compound shell command. start arms no wait",
                      result.stderr)

    def test_start_fast_forwards_main_before_the_root_starts(self) -> None:
        missing = self.run_tool("start", "lane-m", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertIn("fresh main skipped (git-ff-default not installed)", missing.stdout)
        self.fake_ff('echo "repo: main fast-forwarded 1111111..2222222"')
        result = self.run_tool("start", "lane-f", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("fresh main: repo: main fast-forwarded 1111111..2222222", result.stdout)
        calls = self.calls.read_text().splitlines()
        ff = calls.index(f"git-ff-default {self.cwd.resolve()}")
        self.assertLess(ff, next(n for n, line in enumerate(calls) if line.startswith("herdr agent start lane-f")))

    def test_fresh_main_is_never_fatal(self) -> None:
        self.fake_ff('echo "fetch failed" >&2; exit 1')
        failed = self.run_tool("start", "lane-f", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(failed.returncode, 0, failed.stderr)
        self.assertIn("fresh main: git-ff-default exit 1: fetch failed", failed.stdout)
        self.fake_ff("sleep 30")
        started = time.monotonic()
        slow = self.run_tool("start", "lane-s", "--kind", "claude", "--cwd", str(self.cwd), LANE_FRESH_MAIN_S="1")
        self.assertEqual(slow.returncode, 0, slow.stderr)
        self.assertIn("fresh main: git-ff-default timed out after 1 s", slow.stdout)
        self.assertLess(time.monotonic() - started, 15)

    def test_fresh_main_treats_the_lanes_own_pane_as_the_caller(self) -> None:
        # A just-created project workspace's root pane sits in cwd: git-ff-default must see it as the caller.
        self.fake_ff('echo "pane=$HERDR_PANE_ID"')
        lane = lane_module("checkouts")
        with unittest.mock.patch.dict(os.environ, {"PATH": f"{self.bin_dir}{os.pathsep}{os.environ['PATH']}",
                                          "FAKE_LOG": str(self.calls), "HERDR_PANE_ID": "w1:p1"}):
            self.assertEqual(lane.fresh_main(str(self.cwd), [], "w8:p1"), "fresh main: pane=w8:p1")
            self.assertEqual(lane.fresh_main(str(self.cwd), []), "fresh main: pane=w1:p1")

    def test_origin_normalization_matches_engram_and_forge_task(self) -> None:
        # One implementation in mux_shared (lane and the machine report import it); forge-task's
        # and Engram's are mirrors, each installed on its own.
        lane_module("trust")
        lane = sys.modules["mux_shared"]
        self.assertIs(sys.modules["mux_lane.trust"].normalize_remote, lane.normalize_remote)
        spec = importlib.util.spec_from_file_location("check_machines", ROOT / "scripts/check_machines.py")
        report = importlib.util.module_from_spec(spec)
        sys.modules["check_machines"] = report  # dataclasses resolve their module there
        self.addCleanup(sys.modules.pop, "check_machines", None)
        spec.loader.exec_module(report)
        self.assertIs(report.normalize_remote, lane.normalize_remote)
        engram = Memory()
        sys.path.insert(0, str(ROOT / "skills/forge-pr-workflow/scripts"))
        self.addCleanup(sys.path.remove, str(ROOT / "skills/forge-pr-workflow/scripts"))
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        self.addCleanup(setattr, sys, "dont_write_bytecode", written)
        forge = importlib.import_module("forge.core")
        for url in ("git@github.com:Owner/Repo.git", "ssh://git@github.com:22/owner/repo", "https://github.com/owner/repo/",
                    "https://user@gitlab.example.com/group/sub/repo.git", "/local/path", "file:///x", "", None,
                    "git@github.com:a/../b.git"):
            self.assertEqual(lane.normalize_remote(url), engram.normalize_remote(url), url)
            self.assertEqual(forge.normalize_remote(url), engram.normalize_remote(url), url)

    def test_error_lines_are_harness_markers_only(self) -> None:
        lane = lane_module("config")
        for line in ("■ The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account.",
                     "■ stream error: unexpected status 401 Unauthorized", "⎿ API Error: 529 Overloaded",
                     "API Error: 400 invalid_request_error", "⎿ Claude usage limit reached. Your limit will reset at 3pm",
                     "5-hour limit reached ∙ resets 3pm", "You've hit your usage limit. Upgrade to Pro",
                     "Invalid API key · Please run /login",
                     "⎿ There's an issue with the selected model (claude-x). It may not exist"):
            self.assertTrue(lane.ERROR_LINE.match(line), line)
        for line in ("The endpoint returns 403 Forbidden for anonymous users; checking the fix.",
                     "⏺ Bash(pnpm test) running in background · quota checks", "Error: connect ECONNREFUSED 127.0.0.1:5432",
                     "⎿ Error: connect ECONNREFUSED 127.0.0.1:5432", "Error from server (Forbidden): pods is forbidden",
                     "● I'll wait for the build; the API is not available until it starts.",
                     "● The usage limit docs say 5 requests per second", "> "):
            self.assertFalse(lane.ERROR_LINE.match(line), line)

    def test_agy_quota_refusal_is_a_harness_error_and_its_replies_are_not(self) -> None:
        # Herdr reads agy's refused turn as done: only the screen's warning-signed banner says it failed.
        lane = lane_module("config")
        engine = lane_module("engine")
        quota = ("⚠ Individual quota reached. Please upgrade your subscription to increase your limits. "
                 "Resets in 58h18m25s.")
        self.assertTrue(lane.ERROR_LINE.match(quota))
        self.assertEqual(engine.harness_error(["> review the patch", quota, "Error ID: 7f3c2a", "> "]), quota)
        reply = ["> review the patch", "I checked the quota handling: the individual quota reached its limit in the",
                 "test fixture, so the refusal path is covered.", "Individual quota reached is the banner agy shows.",
                 "Error ID: is printed below it.", "RESULT: done", "> "]
        for line in reply:
            self.assertFalse(lane.ERROR_LINE.match(line), line)
        self.assertIsNone(engine.harness_error(reply))

    def test_a_wedged_herdr_is_a_bounded_error(self) -> None:
        slow = Path(self.tmp.name) / "slow"
        slow.mkdir()
        (slow / "herdr").write_text("#!/bin/sh\nsleep 20\n")
        (slow / "herdr").chmod(0o755)
        lane = lane_module("api", LANE_CALL_S="0.5")
        path = os.environ["PATH"]
        os.environ["PATH"] = f"{slow}{os.pathsep}{path}"
        try:
            started = time.monotonic()
            self.assertEqual(lane.herdr("agent", "get", "x"), (None, "herdr_unresponsive"))
            with self.assertRaises(lane.LaneError) as caught:
                lane.herdr_json("pane", "list")
            self.assertIn("herdr_unresponsive", str(caught.exception))
            self.assertLess(time.monotonic() - started, 10)
            self.assertAlmostEqual(lane.call_bound(("agent", "wait", "x", "--timeout", "20000")), 20.5)
        finally:
            os.environ["PATH"] = path

    def test_a_recorded_name_is_refused_and_its_record_kept(self) -> None:
        self.assertEqual(self.run_tool("start", "lane-u", "--kind", "claude", "--cwd", str(self.cwd)).returncode, 0)
        before = self.record("lane-u")
        again = self.run_tool("start", "lane-u", "--kind", "codex", "--cwd", str(self.cwd))
        self.assertEqual(again.returncode, 1)
        self.assertIn("a lane named lane-u is already recorded (pane w1:p2, coordinator w1:p1): pick another name",
                      again.stderr)
        self.assertEqual(self.record("lane-u"), before)
        self.assertEqual(len(self.calls_of("tab create")), 1)

    def test_a_live_agent_of_that_name_without_a_record_is_refused_and_nothing_deleted(self) -> None:
        state = json.loads(self.state.read_text())
        state["panes"].append({"pane_id": "w1:p7", "tab_id": "w1:t7", "workspace_id": "w1", "label": "x",
                               "agent": "lane-x", "status": "idle"})
        self.state.write_text(json.dumps(state))
        result = self.run_tool("start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(result.returncode, 1)
        self.assertIn("an agent named lane-x already runs (pane w1:p7", result.stderr)
        self.assertFalse((self.base / "xdg/lane/lane-x.lane").exists())
        self.assertEqual(self.calls_of("tab create"), [])

    def test_allow_is_validated_recorded_and_exported_before_the_root_starts(self) -> None:
        bad = self.run_tool("start", "lane-a", "--kind", "claude", "--cwd", str(self.cwd), "--allow", "merge,deploy")
        self.assertEqual(bad.returncode, 2)
        self.assertIn("unknown capability deploy", bad.stderr)
        result = self.run_tool("start", "lane-a", "--kind", "claude", "--cwd", str(self.cwd),
                               "--allow", "push-mirror, merge,merge")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.record("lane-a")["allow"], ["merge", "push-mirror"])
        lane = next(p for p in self.panes() if p.get("label") == "lane-a")
        # A Claude lane also starts without the claude.ai connectors, Artifact and feedback drafts.
        self.assertEqual(len(lane["typed"]), 1)
        export, _, guard = lane["typed"][0].partition(";")
        self.assertEqual(export, " export LOOMATIC_LANE=lane-a LOOMATIC_LANE_ALLOW=merge,push-mirror "
                                 f"LOOMATIC_LANE_GENERATION={self.record('lane-a')['generation']} "
                                 "ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0")
        self.assertRegex(guard, LANE_ENV_LINE)
        calls = self.calls.read_text().splitlines()
        run = next(n for n, line in enumerate(calls) if line.startswith("herdr pane run"))
        self.assertLess(run, next(n for n, line in enumerate(calls) if line.startswith("herdr agent start")))
        plain = self.run_tool("start", "lane-b", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertEqual(plain.returncode, 0, plain.stderr)
        typed = next(p for p in self.panes() if p.get("label") == "lane-b")["typed"]
        self.assertEqual(len(typed), 1)
        export, _, guard = typed[0].partition(";")
        self.assertEqual(export, " export LOOMATIC_LANE=lane-b LOOMATIC_LANE_ALLOW= "
                                 f"LOOMATIC_LANE_GENERATION={self.record('lane-b')['generation']} "
                                 "ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0")
        self.assertRegex(guard, LANE_ENV_LINE)

    def test_every_harness_kind_starts_with_the_exec_time_guard(self) -> None:
        """Each kind's pane gets the lane's shims first on PATH and its pre-push hook before the root starts;
        the typed lines, run in a shell, set them up from that shell's own environment."""
        starts = {"claude": [], "codex": [], "pi": ["--model", "openai-codex/gpt-6.1-sol"], "agy": []}
        for kind, extra in starts.items():
            with self.subTest(kind=kind):
                result = self.run_tool("start", f"guard-{kind}", "--kind", kind, "--cwd", str(self.cwd), *extra,
                                       **({"FAKE_SCREEN": "pi"} if kind == "pi" else {}))
                self.assertEqual(result.returncode, 0, result.stderr)
                typed = next(p for p in self.panes() if p.get("label") == f"guard-{kind}")["typed"]
                self.assertEqual(len(typed), 1, typed)
                self.assertTrue(typed[0].startswith(f" export LOOMATIC_LANE=guard-{kind} "),
                                typed)
                self.assertRegex(typed[0].partition(";")[2], LANE_ENV_LINE)
                calls = self.calls.read_text().splitlines()
                typed_at = max(n for n, line in enumerate(calls) if line.startswith("herdr pane run") and "lane-env" in line)
                started_at = max(n for n, line in enumerate(calls) if line.startswith("herdr agent start"))
                self.assertLess(typed_at, started_at)
                shell = {key: value for key, value in os.environ.items()
                         if not key.startswith(("LOOMATIC_LANE", "GIT_CONFIG"))}
                shell.update(PATH=system_path(), GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="user.name",
                             GIT_CONFIG_VALUE_0="kept")
                probe = subprocess.run(["/bin/sh", "-c", f"{typed[0]}\n"
                                        'printf "%s\\n" "$PATH" "$GIT_CONFIG_COUNT" "$GIT_CONFIG_KEY_0" "$GIT_CONFIG_KEY_1"'],
                                       env=shell, capture_output=True, text=True, timeout=30, check=True)
                path, count, kept, hook = probe.stdout.splitlines()
                self.assertEqual(path.split(":")[0], str(ROOT / "mux/lib/mux_lane/shims"))
                # The hook's event, command and enabled=true after the setting already there.
                self.assertEqual((count, kept, hook), ("4", "user.name", "hook.loomatic-lane-guard.event"))

    def test_a_lane_never_orchestrates(self) -> None:
        self.run_tool("start", "lane-a", "--kind", "claude", "--cwd", str(self.cwd))
        for argv in (("start", "lane-n", "--kind", "claude", "--cwd", str(self.cwd)), ("send", "lane-a", "x"),
                     ("wait", "lane-a"), ("close", "lane-a"), ("prune",)):
            with self.subTest(command=argv[0]):
                refused = self.run_tool(*argv, LOOMATIC_LANE="lane-r")
                self.assertEqual(refused.returncode, 1)
                self.assertIn(f"lane {argv[0]}: refused inside lane lane-r", refused.stderr)
        # A lane started before the rename (only its former variable): a lane whose name is gone, still refused.
        refused = self.run_tool("send", "lane-a", "x", DOTFILES_LANE="lane-s")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("refused inside lane (unnamed)", refused.stderr)
        self.assertEqual(self.run_tool("whoami", LOOMATIC_LANE="lane-a").returncode, 0)
        rows = json.loads(self.run_tool("status", "--json", LOOMATIC_LANE="lane-a").stdout)
        self.assertEqual([row["lane"] for row in rows], ["lane-a"])
        # Without the variable (a lane started before it existed): its own pane is a recorded lane.
        state = json.loads(self.state.read_text())
        lane = next(p for p in state["panes"] if p.get("label") == "lane-a")
        lane["agent_session"] = {"value": "lane-session"}
        self.state.write_text(json.dumps(state))
        refused = self.run_tool("close", "lane-a", CLAUDE_CODE_SESSION_ID="lane-session")
        self.assertIn("refused inside lane lane-a", refused.stderr)
        self.assertIn("lane-a", [p["label"] for p in self.panes()])
        refused = self.run_tool("prune", CLAUDE_CODE_SESSION_ID="lane-session")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("lane prune: refused inside lane lane-a", refused.stderr)
        self.assertEqual(self.run_tool("prune", "--dry-run", CLAUDE_CODE_SESSION_ID="lane-session").returncode, 0)

    def test_start_refuses_a_machine_over_its_load_or_lane_budget_unless_forced(self) -> None:
        busy = self.run_tool("start", "lane-l", "--kind", "claude", "--cwd", str(self.cwd), FAKE_LOAD="9.5")
        self.assertEqual(busy.returncode, 1)
        self.assertIn("this machine is busy: load 9.5 is above 8 cores", busy.stderr)
        self.assertIn("start anyway with --force", busy.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/lane-l.lane").exists())
        forced = self.run_tool("start", "lane-l", "--kind", "claude", "--cwd", str(self.cwd), "--force", FAKE_LOAD="9.5")
        self.assertEqual(forced.returncode, 0, forced.stderr)
        self.assertIn("over budget (load 9.5 is above 8 cores), started with --force", forced.stdout)
        full = self.run_tool("start", "lane-m", "--kind", "claude", "--cwd", str(self.cwd), FAKE_BUDGET="1")
        self.assertIn("1 lanes reach the budget of 1", full.stderr)
        fine = self.run_tool("start", "lane-n", "--kind", "claude", "--cwd", str(self.cwd))
        self.assertIn("load on this machine: 0.5 on 8 cores, 1 live lane(s) of this machine there (budget 5)", fine.stdout)

    def start_lane(self, name: str, *extra: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd), *extra, **env)

    def test_start_refuses_a_measured_cpu_at_or_above_the_threshold_whatever_the_load(self) -> None:
        for busy_pct in ("95", "90"):
            busy = self.start_lane(f"lane-c{busy_pct}", FAKE_CPU=busy_pct, FAKE_LOAD="0.5")
            self.assertEqual(busy.returncode, 1, busy.stdout)
            self.assertIn(f"this machine is busy: measured CPU {busy_pct}% busy is at or above 90%", busy.stderr)
            self.assertIn(f"load on this machine: CPU {busy_pct}% busy (1 s sample), load 0.5 on 8 cores", busy.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        forced = self.start_lane("lane-cf", "--force", FAKE_CPU="95", FAKE_LOAD="0.5")
        self.assertEqual(forced.returncode, 0, forced.stderr)
        self.assertIn("over budget (measured CPU 95% busy is at or above 90%), started with --force", forced.stdout)

    def test_start_refuses_a_load_above_the_cores_that_rises_over_the_five_minute_load(self) -> None:
        rising = self.start_lane("lane-r", FAKE_CPU="40", FAKE_LOAD="12", FAKE_LOAD5="8")
        self.assertEqual(rising.returncode, 1, rising.stdout)
        self.assertIn("this machine is busy: load 12.0 is above 8 cores and rising (5-min 8.0, rising)", rising.stderr)
        self.assertNotIn("measured CPU", rising.stderr)
        # The margin is the machine's setting (load_rise_pct): a 50% rise under a 60% margin is not rising.
        margin = self.start_lane("lane-s", FAKE_CPU="40", FAKE_LOAD="12", FAKE_LOAD5="8", FAKE_RISE="60")
        self.assertEqual(margin.returncode, 0, margin.stderr)
        self.assertIn("load 12.0 on 8 cores (5-min 8.0, not rising)", margin.stdout)

    def test_start_admits_a_high_flat_or_falling_load_with_the_measured_cpu_under_the_threshold(self) -> None:
        for name, five in (("lane-f", "14"), ("lane-g", "12"), ("lane-h", "11.5")):  # falling, flat, within 10%
            fine = self.start_lane(name, FAKE_CPU="40", FAKE_LOAD="12", FAKE_LOAD5=five)
            self.assertEqual(fine.returncode, 0, fine.stderr)
            self.assertIn(f"load on this machine: CPU 40% busy (1 s sample), load 12.0 on 8 cores "
                          f"(5-min {float(five):.1f}, not rising), 0 live lane(s) of this machine there", fine.stdout)
            self.assertNotIn("over budget", fine.stdout)
            self.run_tool("close", name)

    def test_start_falls_back_to_the_load_average_rule_when_the_cpu_was_not_sampled(self) -> None:
        busy = self.start_lane("lane-u", FAKE_CPU_NOTE="sampling failed: boom", FAKE_LOAD="9.5", FAKE_LOAD5="20")
        self.assertEqual(busy.returncode, 1, busy.stdout)
        self.assertIn("this machine is busy: load 9.5 is above 8 cores (", busy.stderr)  # falling, refused anyway
        self.assertIn("; CPU not sampled (sampling failed: boom): the load-average rule", busy.stderr)
        fine = self.start_lane("lane-v", FAKE_CPU_NOTE="sampling failed: boom", FAKE_LOAD="0.5")
        self.assertEqual(fine.returncode, 0, fine.stderr)
        self.assertIn("load on this machine: 0.5 on 8 cores, 0 live lane(s)", fine.stdout)
        self.assertIn("; CPU not sampled (sampling failed: boom): the load-average rule", fine.stdout)

    def test_fresh_main_is_skipped_while_a_lane_works_in_the_primary_checkout(self) -> None:
        primary = git_repo(self.base / "primary", None)
        subprocess.run(["git", "-C", str(primary), "commit", "-q", "--allow-empty", "-m", "init"], check=True,
                       env={**GIT_ENV, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t",
                            "GIT_COMMITTER_EMAIL": "t@t"})
        worktree = self.base / "primary.wt"
        subprocess.run(["git", "-C", str(primary), "worktree", "add", "-q", "--detach", str(worktree)], check=True,
                       env=GIT_ENV)
        self.fake_ff('echo "repo: main already up to date"')
        self.assertEqual(self.run_tool("start", "reader", "--kind", "claude", "--cwd", str(primary)).returncode, 0)
        result = self.run_tool("start", "writer", "--kind", "claude", "--cwd", str(worktree))
        self.assertIn(f"fresh main skipped ({primary.resolve()} is in use by lane reader)", result.stdout)
        self.assertNotIn(f"git-ff-default {worktree.resolve()}", self.calls.read_text())

    def test_a_restarted_harness_gets_the_lane_name_back(self) -> None:
        self.run_tool("start", "lane-i", "--kind", "claude", "--cwd", str(self.cwd))
        state = json.loads(self.state.read_text())
        next(p for p in state["panes"] if p.get("label") == "lane-i")["unnamed"] = True
        self.state.write_text(json.dumps(state))
        self.run_tool("wait", "lane-i", "--timeout-min", "0.02")
        self.assertIn("herdr agent rename w1:p2 lane-i", self.calls.read_text())
        self.assertFalse(any("unnamed" in p for p in self.panes()))
        self.assertIn("restored the agent name lane-i in pane w1:p2", (self.base / "xdg/lane/lane-i.log").read_text())

    def test_state_of_released_lanes_is_pruned_after_the_retention(self) -> None:
        directory = self.base / "xdg/lane"
        directory.mkdir(parents=True, exist_ok=True)
        old = time.time() - 30 * 86_400
        for name in ("gone.log", "gone.sent", "gone.events", "gone.result.md", ".coordinator-gone-w1_p1", "kept.log",
                     "fresh.log"):
            (directory / name).write_text("x")
            if name != "fresh.log":
                os.utime(directory / name, (old, old))
        (directory / "kept.lane").write_text(json.dumps({"pane_id": "w1:p1"}))
        os.utime(directory / "kept.lane", (old, old))
        self.run_tool("start", "lane-p", "--kind", "claude", "--cwd", str(self.cwd))
        left = sorted(path.name for path in directory.iterdir())
        for name in ("gone.log", "gone.sent", "gone.events", "gone.result.md", ".coordinator-gone-w1_p1"):
            self.assertNotIn(name, left)
        for name in ("kept.log", "kept.lane", "fresh.log", "lane-p.lane"):
            self.assertIn(name, left)

    def test_names_follow_herdr_rules(self) -> None:
        self.assertEqual(self.run_tool("start", "Bad Name", "--kind", "pi", "--cwd", str(self.cwd)).returncode, 2)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
