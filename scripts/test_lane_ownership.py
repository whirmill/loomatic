#!/usr/bin/env python3
"""Issue #104: coordinator ownership guard on lane send, allow, brief and put.

Pins the gated guard modes (off | warn | enforce, default warn) from
${XDG_CONFIG_HOME:-~/.config}/mux/config.toml ([guards] lane_ownership) and the
per-call MUX_GUARD_LANE_OWNERSHIP override, explicit --take-over ownership transfer,
orphaned lanes, cross-backend (Rex <-> Herdr) ownership, remote lanes (--machine),
out-of-scope wait/watch, and unchanged lane close refusal behavior.
"""
from __future__ import annotations

import json
import os
import signal
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_core import TOOL, LifecycleTestCase, lane_events, no_auto_prune  # noqa: E402
from test_lane_machines import (  # noqa: E402
    FAKE_CLAUDE, FAKE_HERDR, FAKE_SSH as MACHINE_FAKE_SSH, FAKE_ZSH as MACHINE_FAKE_ZSH,
)
from test_lane_rex import CALLER, HERDR_COORDINATOR, HERDR_LANE, LaneRexTestCase  # noqa: E402
from test_lane_rex_remote import FAKE_SSH as REX_FAKE_SSH, FAKE_ZSH as REX_FAKE_ZSH  # noqa: E402

NO_AUTO_PRUNE = no_auto_prune()
OTHER_HERDR_PANE = "w1:p9"
OTHER_HERDR_SESSION = "other-session"
OTHER_REX_BLOCK = "block:77-other"
THIRD_REX_BLOCK = "block:88-third"
NORMAL_EVENTS = frozenset({"start", "send", "send-failed", "armed", "result", "checkpoint", "blocked", "gone",
                           "failed", "settled", "quiet", "job", "ended", "read", "ack", "close"})


def write_mux_config(config_root: Path, text: str) -> Path:
    path = config_root / "mux/config.toml"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    return path


def guard_events(before: list[dict], after: list[dict]) -> list[dict]:
    """New lane history entries appended since `before` that are not regular lifecycle/delivery events."""
    return [row for row in after[len(before):] if row.get("ev") not in NORMAL_EVENTS]


def non_empty_lines(result: subprocess.CompletedProcess[str]) -> list[str]:
    return [line for line in (result.stdout + "\n" + result.stderr).splitlines() if line.strip()]


class _OwnershipAssertionsMixin:
    """Shared contract assertions across Herdr, Rex, cross-backend and remote test suites."""

    def assert_refused_ownership(self, result: subprocess.CompletedProcess[str], owner: str, context: str = "") -> None:
        combined = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0, f"{context}: expected non-zero refusal, got 0:\n{combined}")
        lines = non_empty_lines(result)
        self.assertEqual(len(lines), 1, f"{context}: refusal must be one line:\n{combined}")
        self.assertIn(owner, lines[0], f"{context}: refusal must name owning coordinator {owner}:\n{combined}")
        self.assertIn("--take-over", lines[0], f"{context}: refusal must name --take-over:\n{combined}")

    def assert_refused_mirror_ownership(self, result: subprocess.CompletedProcess[str], owner: str,
                                        context: str = "") -> None:
        combined = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0, f"{context}: expected non-zero refusal, got 0:\n{combined}")
        lines = non_empty_lines(result)
        self.assertEqual(len(lines), 1, f"{context}: mirror refusal must be one line:\n{combined}")
        self.assertIn(owner, lines[0], f"{context}: mirror refusal must name remote coordinator {owner}:\n{combined}")
        self.assertRegex(lines[0], r"MUX_GUARD_LANE_OWNERSHIP=off|--take-over",
                         f"{context}: mirror refusal must name an explicit way through:\n{combined}")

    def assert_no_ownership_side_effect(self, result: subprocess.CompletedProcess[str], expected_owner: str,
                                        record: dict, before: list[dict], after: list[dict],
                                        context: str = "") -> None:
        combined = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0, f"{context}: expected invalid command to fail, got 0:\n{combined}")
        self.assertEqual(record.get("coordinator"), expected_owner,
                         f"{context}: failed command must not change coordinator from {expected_owner}: {record!r}")
        self.assertEqual(guard_events(before, after), [],
                         f"{context}: failed command must not record guard/take-over events: {after[len(before):]!r}")
        self.assertNotIn("took over", combined.lower(), f"{context}: failed command must not report take-over:\n{combined}")
        self.assertNotIn("lane_ownership", combined, f"{context}: failed command must not emit guard warning:\n{combined}")
        self.assertNotIn("MUX_GUARD_LANE_OWNERSHIP", combined,
                         f"{context}: failed command must not emit guard warning:\n{combined}")

    def assert_warned_and_recorded(self, result: subprocess.CompletedProcess[str], owner: str,
                                   before: list[dict], after: list[dict], context: str = "") -> None:
        combined = result.stdout + result.stderr
        self.assertEqual(result.returncode, 0, f"{context}: warn mode must proceed (exit 0):\n{combined}")
        warn_lines = [line for line in non_empty_lines(result)
                      if owner in line and "enforce" in line.lower()]
        self.assertEqual(len(warn_lines), 1,
                         f"{context}: warn mode must print one line naming {owner} and how to enforce:\n{combined}")
        self.assertRegex(warn_lines[0], r"lane_ownership|config\.toml|MUX_GUARD_LANE_OWNERSHIP",
                         f"{context}: warn line must say how to enforce:\n{warn_lines[0]}")
        added = guard_events(before, after)
        self.assertTrue(added, f"{context}: warn mode must record a guard event in lane history; "
                               f"before={before!r}, after={after!r}")
        serialized = json.dumps(added)
        self.assertTrue(owner in serialized or "lane_ownership" in serialized,
                        f"{context}: recorded warn event must identify the guard/owner: {added!r}")

    def assert_silent_off(self, result: subprocess.CompletedProcess[str], owner: str,
                          before: list[dict], after: list[dict], *, allow_owner_in_prompt: bool = False,
                          context: str = "") -> None:
        combined = result.stdout + result.stderr
        self.assertEqual(result.returncode, 0, f"{context}: off mode must proceed (exit 0):\n{combined}")
        self.assertNotIn("lane_ownership", combined, f"{context}: off mode must be silent:\n{combined}")
        self.assertNotIn("MUX_GUARD_LANE_OWNERSHIP", combined, f"{context}: off mode must be silent:\n{combined}")
        self.assertNotIn("--take-over", combined, f"{context}: off mode must be silent:\n{combined}")
        self.assertNotIn("enforce", combined.lower(), f"{context}: off mode must be silent:\n{combined}")
        owner_lines = [line for line in non_empty_lines(result)
                       if owner in line and not (allow_owner_in_prompt and line.startswith("prompt:"))]
        self.assertEqual(owner_lines, [], f"{context}: off mode must not warn about {owner}:\n{combined}")
        self.assertEqual(guard_events(before, after), [],
                         f"{context}: off mode must not record a guard warning event: {after[len(before):]!r}")

    def assert_took_over(self, result: subprocess.CompletedProcess[str], old_owner: str, new_owner: str,
                         record: dict, before: list[dict], after: list[dict], context: str = "") -> None:
        combined = result.stdout + result.stderr
        self.assertEqual(result.returncode, 0, f"{context}: --take-over must succeed:\n{combined}")
        self.assertEqual(record.get("coordinator"), new_owner,
                         f"{context}: --take-over must transfer recorded coordinator to {new_owner}: {record!r}")
        self.assertRegex(combined, r"(?i)take[- ]?over|took over|ownership",
                         f"{context}: --take-over must be reported in output:\n{combined}")
        self.assertTrue(new_owner in combined or old_owner in combined,
                        f"{context}: --take-over report must name the pane ({new_owner} / {old_owner}):\n{combined}")
        added = guard_events(before, after)
        self.assertTrue(added, f"{context}: --take-over must be recorded in lane history; "
                               f"before={before!r}, after={after!r}")
        serialized = json.dumps(added)
        self.assertTrue(new_owner in serialized or old_owner in serialized,
                        f"{context}: recorded take-over event must name caller/owner: {added!r}")


class HerdrLaneOwnershipTests(_OwnershipAssertionsMixin, LifecycleTestCase):
    """Ownership guard on local Herdr lanes: modes, env override, --take-over, orphans, wait/watch and close."""

    def setUp(self) -> None:
        super().setUp()
        self.config_home = self.base / "config"
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        self.env.pop("MUX_GUARD_LANE_OWNERSHIP", None)
        state = json.loads(self.state.read_text())
        state["panes"].append({
            "pane_id": OTHER_HERDR_PANE, "tab_id": "w1:t9", "workspace_id": "w1",
            "label": "other", "agent_session": {"value": OTHER_HERDR_SESSION},
        })
        self.state.write_text(json.dumps(state))
        self.task = self.base / "task.md"
        self.task.write_text("## Objective\nCheck ownership.\n\n## Acceptance\nDone.\n")
        self.payload = self.base / "note.txt"
        self.payload.write_text("payload data\n")

    def start_as_other(self, name: str) -> dict:
        started = self.run_tool("start", name, "--kind", "claude", "--cwd", str(self.cwd),
                                CLAUDE_CODE_SESSION_ID=OTHER_HERDR_SESSION, HERDR_PANE_ID=OTHER_HERDR_PANE)
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        return self.record(name)

    def history(self, lane: str) -> list[dict]:
        shown = self.run_tool("history", lane, "--json")
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return json.loads(shown.stdout)

    def test_enforce_refuses_send_allow_brief_put_without_side_effects_and_allows_owner(self) -> None:
        write_mux_config(self.config_home, 'backend = "herdr"\n\n[guards]\nlane_ownership = "enforce"\n')
        record = self.start_as_other("lane-o")
        self.calls.unlink(missing_ok=True)
        lane_dir = self.base / "xdg/lane/lane-o"

        # Another live coordinator (w1:p1) is refused on all four commands, with zero side effects.
        self.assert_refused_ownership(self.run_tool("send", "lane-o", "hello", "--no-wait"),
                                      OTHER_HERDR_PANE, "herdr enforce send")
        self.assertEqual(self.calls_of("agent prompt"), [])
        self.assertFalse((self.base / "xdg/lane/lane-o.sent").exists())

        # Addressing the lane by its pane ID must not bypass ownership enforcement.
        self.assert_refused_ownership(self.run_tool("send", record["pane_id"], "hello", "--no-wait"),
                                      OTHER_HERDR_PANE, "herdr enforce send by pane id")
        self.assertEqual(self.calls_of("agent prompt"), [])

        self.assert_refused_ownership(self.run_tool("allow", "lane-o", "+merge"),
                                      OTHER_HERDR_PANE, "herdr enforce allow")
        self.assertEqual(self.record("lane-o")["allow"], [])

        self.assert_refused_ownership(self.run_tool("brief", "lane-o", "--task", str(self.task), "--read-only"),
                                      OTHER_HERDR_PANE, "herdr enforce brief")
        self.assertNotIn("brief", self.record("lane-o"))
        self.assertFalse(any(lane_dir.glob("brief-*.md")) if lane_dir.exists() else False)

        self.assert_refused_ownership(self.run_tool("put", "lane-o", str(self.payload), "--name", "data.txt"),
                                      OTHER_HERDR_PANE, "herdr enforce put")
        self.assertFalse((lane_dir / "data.txt").exists())

        # The lane's own coordinator (w1:p9) keeps driving all four commands cleanly in enforce mode.
        owner_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        before = self.history("lane-o")
        for label, argv in (
            ("owner put", ("put", "lane-o", str(self.payload), "--name", "owner.txt")),
            ("owner allow", ("allow", "lane-o", "+merge")),
            ("owner brief", ("brief", "lane-o", "--task", str(self.task), "--read-only")),
            ("owner send", ("send", "lane-o", "go", "--no-wait")),
        ):
            res = self.run_tool(*argv, **owner_env)
            self.assertEqual(res.returncode, 0, f"{label}:\n{res.stdout}{res.stderr}")
            self.assertNotIn("lane_ownership", res.stdout + res.stderr, label)
            self.assertNotIn("--take-over", res.stdout + res.stderr, label)
        self.assertEqual(guard_events(before, self.history("lane-o")), [])
        self.assertTrue((lane_dir / "owner.txt").exists())
        self.assertEqual(self.record("lane-o")["allow"], ["merge"])
        self.assertIn("brief", self.record("lane-o"))
        self.assertEqual(len(self.calls_of("agent prompt")), 1)

    def test_default_warn_mode_proceeds_prints_one_line_and_records_history(self) -> None:
        # No config.toml and no env override -> default warn.
        self.start_as_other("lane-w")
        lane_dir = self.base / "xdg/lane/lane-w"

        for label, argv, verify in (
            ("warn put", ("put", "lane-w", str(self.payload), "--name", "w.txt"),
             lambda: self.assertTrue((lane_dir / "w.txt").exists())),
            ("warn allow", ("allow", "lane-w", "+merge"),
             lambda: self.assertEqual(self.record("lane-w")["allow"], ["merge"])),
            ("warn brief", ("brief", "lane-w", "--task", str(self.task), "--read-only"),
             lambda: self.assertIn("brief", self.record("lane-w"))),
            ("warn send", ("send", "lane-w", "hello", "--no-wait"),
             lambda: self.assertTrue((self.base / "xdg/lane/lane-w.sent").exists())),
        ):
            before = self.history("lane-w")
            res = self.run_tool(*argv)
            after = self.history("lane-w")
            verify()
            self.assert_warned_and_recorded(res, OTHER_HERDR_PANE, before, after, label)

        # A config.toml without [guards] (e.g. backend only) still defaults to warn.
        write_mux_config(self.config_home, 'backend = "herdr"\n')
        before = self.history("lane-w")
        res = self.run_tool("put", "lane-w", str(self.payload), "--name", "w2.txt")
        self.assert_warned_and_recorded(res, OTHER_HERDR_PANE, before, self.history("lane-w"),
                                        "config without [guards] defaults to warn")
        # Human-readable history prints cleanly.
        human = self.run_tool("history", "lane-w")
        self.assertEqual(human.returncode, 0, human.stdout + human.stderr)

    def test_off_mode_home_config_and_env_override_precedence(self) -> None:
        self.start_as_other("lane-m")
        lane_dir = self.base / "xdg/lane/lane-m"

        # ~/.config/mux/config.toml (via HOME when XDG_CONFIG_HOME is unset) is honored.
        home_cfg_root = Path(self.env["HOME"]) / ".config"
        write_mux_config(home_cfg_root, '[guards]\nlane_ownership = "enforce"\n')
        self.assert_refused_ownership(
            self.run_tool("put", "lane-m", str(self.payload), "--name", "nope.txt", XDG_CONFIG_HOME=""),
            OTHER_HERDR_PANE, "HOME ~/.config/mux/config.toml enforce",
        )
        self.assertFalse((lane_dir / "nope.txt").exists())

        # Config off: all four commands proceed silently with no guard event in history.
        write_mux_config(self.config_home, '[guards]\nlane_ownership = "off"\n')
        for label, argv, allow_prompt in (
            ("off put", ("put", "lane-m", str(self.payload), "--name", "off.txt"), False),
            ("off allow", ("allow", "lane-m", "+merge"), False),
            ("off brief", ("brief", "lane-m", "--task", str(self.task), "--read-only"), True),
            ("off send", ("send", "lane-m", "hi", "--no-wait"), False),
        ):
            before = self.history("lane-m")
            res = self.run_tool(*argv)
            self.assert_silent_off(res, OTHER_HERDR_PANE, before, self.history("lane-m"),
                                   allow_owner_in_prompt=allow_prompt, context=label)

        # Env override: config=off + env=enforce -> refuses.
        self.assert_refused_ownership(
            self.run_tool("put", "lane-m", str(self.payload), "--name", "env-refused.txt",
                          MUX_GUARD_LANE_OWNERSHIP="enforce"),
            OTHER_HERDR_PANE, "env enforce overrides config off",
        )
        self.assertFalse((lane_dir / "env-refused.txt").exists())

        # Env override: config=enforce + env=off -> silent proceed.
        write_mux_config(self.config_home, '[guards]\nlane_ownership = "enforce"\n')
        before = self.history("lane-m")
        off_res = self.run_tool("put", "lane-m", str(self.payload), "--name", "env-off.txt",
                                MUX_GUARD_LANE_OWNERSHIP="off")
        self.assertTrue((lane_dir / "env-off.txt").exists())
        self.assert_silent_off(off_res, OTHER_HERDR_PANE, before, self.history("lane-m"),
                               context="env off overrides config enforce")

        # Env override: config=enforce + env=warn -> proceeds, warns, records.
        before = self.history("lane-m")
        warn_res = self.run_tool("put", "lane-m", str(self.payload), "--name", "env-warn.txt",
                                 MUX_GUARD_LANE_OWNERSHIP="warn")
        self.assertTrue((lane_dir / "env-warn.txt").exists())
        self.assert_warned_and_recorded(warn_res, OTHER_HERDR_PANE, before, self.history("lane-m"),
                                        "env warn overrides config enforce")

    def _check_take_over(self, name: str, argv: tuple[str, ...]) -> None:
        write_mux_config(self.config_home, '[guards]\nlane_ownership = "enforce"\n')
        self.start_as_other(name)
        before = self.history(name)
        taken = self.run_tool(*argv)
        rec = self.record(name)
        self.assert_took_over(taken, OTHER_HERDR_PANE, "w1:p1", rec, before, self.history(name),
                              f"herdr --take-over on {argv[0]}")
        if argv[0] == "brief":
            brief_text = Path(rec["brief"]).read_text()
            self.assertIn("pane w1:p1", brief_text)

        # New owner (w1:p1) now drives freely without --take-over in enforce mode.
        follow_up = self.run_tool("put", name, str(self.payload), "--name", "after.txt")
        self.assertEqual(follow_up.returncode, 0, follow_up.stdout + follow_up.stderr)
        self.assertNotIn("lane_ownership", follow_up.stdout + follow_up.stderr)

        # Old live owner (w1:p9) is now refused in enforce mode, naming the new owner w1:p1.
        old_refused = self.run_tool("put", name, str(self.payload), "--name", "old.txt",
                                    CLAUDE_CODE_SESSION_ID=OTHER_HERDR_SESSION, HERDR_PANE_ID=OTHER_HERDR_PANE)
        self.assert_refused_ownership(old_refused, "w1:p1", f"old owner refused after {argv[0]} --take-over")

    def test_take_over_on_send_transfers_ownership_reports_and_records(self) -> None:
        self._check_take_over("lane-ts", ("send", "lane-ts", "takeover prompt", "--no-wait", "--take-over"))

    def test_take_over_on_allow_transfers_ownership_reports_and_records(self) -> None:
        self._check_take_over("lane-ta", ("allow", "lane-ta", "+merge", "--take-over"))

    def test_take_over_on_brief_transfers_ownership_reports_and_records(self) -> None:
        self._check_take_over("lane-tb", ("brief", "lane-tb", "--task", str(self.task), "--read-only", "--take-over"))

    def test_take_over_on_put_transfers_ownership_reports_and_records(self) -> None:
        self._check_take_over("lane-tp", ("put", "lane-tp", str(self.payload), "--name", "taken.txt", "--take-over"))

    def test_orphan_out_of_scope_wait_watch_and_existing_close_guard_preserved(self) -> None:
        write_mux_config(self.config_home, '[guards]\nlane_ownership = "enforce"\n')
        self.start_as_other("lane-o")

        # Out-of-scope: watch and wait re-arms from another coordinator still work in enforce mode.
        watched = self.run_tool("watch", "lane-o", "--timeout-min", "0.02", "--foreground")
        self.assertEqual(watched.returncode, 0, watched.stdout + watched.stderr)
        self.assertNotIn("--take-over", watched.stdout + watched.stderr)

        done_file = self.result_file("RESULT: done\n")
        waited = self.run_tool("wait", "lane-o", "--until-file", str(done_file), "--foreground")
        self.assertEqual(waited.returncode, 0, waited.stdout + waited.stderr)
        self.assertIn("RESULT: done", waited.stdout)

        # Sanity: send is refused in enforce mode while w1:p9 lives.
        self.assert_refused_ownership(self.run_tool("send", "lane-o", "nope", "--no-wait"),
                                      OTHER_HERDR_PANE, "enforce active before close check")

        # Existing lane close guard keeps its behavior even when lane_ownership is off (config + env).
        write_mux_config(self.config_home, '[guards]\nlane_ownership = "off"\n')
        closed_refused = self.run_tool("close", "lane-o", MUX_GUARD_LANE_OWNERSHIP="off")
        self.assertNotEqual(closed_refused.returncode, 0, closed_refused.stdout + closed_refused.stderr)
        self.assertIn(OTHER_HERDR_PANE, closed_refused.stdout + closed_refused.stderr)
        self.assertIn("--take-over", closed_refused.stdout + closed_refused.stderr)
        # Documented out-of-quota adoption still works.
        closed_ok = self.run_tool("close", "lane-o", "--take-over", MUX_GUARD_LANE_OWNERSHIP="off")
        self.assertEqual(closed_ok.returncode, 0, closed_ok.stdout + closed_ok.stderr)

        # Orphaned lane (its coordinator pane gone): driven freely even in enforce mode without --take-over.
        write_mux_config(self.config_home, '[guards]\nlane_ownership = "enforce"\n')
        self.start_as_other("lane-orp")
        state = json.loads(self.state.read_text())
        state["panes"] = [p for p in state["panes"] if p["pane_id"] != OTHER_HERDR_PANE]
        self.state.write_text(json.dumps(state))
        before = self.history("lane-orp")
        for label, argv in (
            ("orphan put", ("put", "lane-orp", str(self.payload), "--name", "orp.txt")),
            ("orphan allow", ("allow", "lane-orp", "+merge")),
            ("orphan brief", ("brief", "lane-orp", "--task", str(self.task), "--read-only")),
            ("orphan send", ("send", "lane-orp", "orphan go", "--no-wait")),
        ):
            res = self.run_tool(*argv)
            self.assertEqual(res.returncode, 0, f"{label}:\n{res.stdout}{res.stderr}")
            self.assertNotIn("--take-over", res.stdout + res.stderr, label)
            self.assertNotIn("enforce", (res.stdout + res.stderr).lower(), label)
        self.assertEqual(guard_events(before, self.history("lane-orp")), [])

    def test_invalid_invocations_do_not_mutate_ownership_or_record_guard_events(self) -> None:
        self.start_as_other("lane-inv")
        bad_task = self.base / "bad-task.md"
        bad_task.write_text("Notes without required sections.\n")
        missing_file = self.base / "no-such-file.txt"

        cases: list[tuple[str, tuple[str, ...], dict[str, str]]] = [
            ("send missing prompt", ("send", "lane-inv"), {}),
            ("send missing wait mode", ("send", "lane-inv", "hello"),
             {"CLAUDE_CODE_SESSION_ID": "", "CODEX_THREAD_ID": "", "HERDR_PANE_ID": "w1:p1"}),
            ("allow invalid capability", ("allow", "lane-inv", "+bogus"), {}),
            ("put unreadable file", ("put", "lane-inv", str(missing_file)), {}),
            ("brief missing task sections", ("brief", "lane-inv", "--task", str(bad_task), "--read-only"), {}),
            ("brief relative result path",
             ("brief", "lane-inv", "--task", str(self.task), "--read-only", "--result", "relative.md"), {}),
        ]
        # Default warn mode: invalid invocations record no guard event and print no ownership warning.
        for label, argv, extra in cases:
            before = self.history("lane-inv")
            res = self.run_tool(*argv, **extra)
            self.assert_no_ownership_side_effect(
                res, OTHER_HERDR_PANE, self.record("lane-inv"), before, self.history("lane-inv"),
                f"herdr warn {label}",
            )
        # With --take-over (enforce and warn): invalid invocations never transfer ownership or log take-over.
        for mode in ("warn", "enforce"):
            for label, argv, extra in cases:
                before = self.history("lane-inv")
                res = self.run_tool(*argv, "--take-over", MUX_GUARD_LANE_OWNERSHIP=mode, **extra)
                self.assert_no_ownership_side_effect(
                    res, OTHER_HERDR_PANE, self.record("lane-inv"), before, self.history("lane-inv"),
                    f"herdr {mode} --take-over {label}",
                )

    def test_pane_id_resolved_only_by_send_not_allow_brief_or_put(self) -> None:
        record = self.start_as_other("lane-pid")
        pane_id = record["pane_id"]

        for label, argv in (
            ("allow by pane id", ("allow", pane_id, "+merge")),
            ("brief by pane id", ("brief", pane_id, "--task", str(self.task), "--read-only")),
            ("put by pane id", ("put", pane_id, str(self.payload), "--name", "by-id.txt")),
        ):
            for extra_args, tag in (((), "warn"), (("--take-over",), "take-over")):
                before = self.history("lane-pid")
                res = self.run_tool(*argv, *extra_args)
                self.assert_no_ownership_side_effect(
                    res, OTHER_HERDR_PANE, self.record("lane-pid"), before, self.history("lane-pid"),
                    f"herdr {tag} {label}",
                )

        # send still resolves a pane ID to its lane in warn mode (as well as enforce).
        before = self.history("lane-pid")
        warned = self.run_tool("send", pane_id, "hello-by-id", "--no-wait")
        self.assert_warned_and_recorded(warned, OTHER_HERDR_PANE, before, self.history("lane-pid"),
                                        "herdr warn send by pane id")

    def test_send_brief_take_over_validates_brief_first_and_names_new_coordinator(self) -> None:
        self.start_as_other("lane-sb")
        # Before any brief exists, send --brief fails validation with no ownership mutation or guard event.
        for extra_args, tag in (((), "warn"), (("--take-over",), "take-over")):
            before = self.history("lane-sb")
            res = self.run_tool("send", "lane-sb", "--brief", "--no-wait", *extra_args)
            self.assert_no_ownership_side_effect(
                res, OTHER_HERDR_PANE, self.record("lane-sb"), before, self.history("lane-sb"),
                f"herdr send --brief without brief ({tag})",
            )

        # Once a brief exists, send --brief --take-over transfers ownership and names the new coordinator in kickoff.
        owner_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        briefed = self.run_tool("brief", "lane-sb", "--task", str(self.task), "--read-only", **owner_env)
        self.assertEqual(briefed.returncode, 0, briefed.stdout + briefed.stderr)
        self.calls.unlink(missing_ok=True)

        before = self.history("lane-sb")
        sent = self.run_tool("send", "lane-sb", "--brief", "--no-wait", "--take-over",
                             MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assert_took_over(sent, OTHER_HERDR_PANE, "w1:p1", self.record("lane-sb"),
                              before, self.history("lane-sb"), "herdr send --brief --take-over")
        prompts = self.calls_of("agent prompt")
        self.assertEqual(len(prompts), 1, prompts)
        self.assertIn("coordinator pane w1:p1", prompts[0],
                      f"kickoff prompt after --take-over must name new coordinator w1:p1:\n{prompts[0]}")
        self.assertNotIn(OTHER_HERDR_PANE, prompts[0],
                         f"kickoff prompt after --take-over must not name old coordinator:\n{prompts[0]}")

    def test_take_over_clears_stale_coordinator_workspace_when_caller_has_none(self) -> None:
        state = json.loads(self.state.read_text())
        state["panes"].append({
            "pane_id": "w1:p8", "tab_id": "w1:t8", "workspace_id": None,
            "label": "no-ws", "agent_session": {"value": "no-ws-session"},
        })
        self.state.write_text(json.dumps(state))
        rec = self.start_as_other("lane-ws")
        self.assertEqual(rec.get("coordinator_workspace"), "w1")

        before = self.history("lane-ws")
        taken = self.run_tool("put", "lane-ws", str(self.payload), "--name", "taken.txt", "--take-over",
                              CLAUDE_CODE_SESSION_ID="no-ws-session", HERDR_PANE_ID="w1:p8",
                              MUX_GUARD_LANE_OWNERSHIP="enforce")
        updated = self.record("lane-ws")
        self.assert_took_over(taken, OTHER_HERDR_PANE, "w1:p8", updated, before, self.history("lane-ws"),
                              "take-over by caller without workspace_id")
        self.assertFalse(updated.get("coordinator_workspace"),
                         f"stale coordinator_workspace must be cleared when new coordinator has none: {updated!r}")

    def test_warn_guard_event_records_resolved_caller_not_stale_herdr_pane_id(self) -> None:
        self.start_as_other("lane-by")
        before = self.history("lane-by")
        # Caller is w1:p1 (via CLAUDE_CODE_SESSION_ID="own-session"), inheriting stale HERDR_PANE_ID=w1:p9 (owner).
        warned = self.run_tool("put", "lane-by", str(self.payload), "--name", "stale-env.txt",
                               HERDR_PANE_ID=OTHER_HERDR_PANE)
        after = self.history("lane-by")
        self.assert_warned_and_recorded(warned, OTHER_HERDR_PANE, before, after,
                                        "herdr warn with inherited stale HERDR_PANE_ID")
        added = guard_events(before, after)
        self.assertEqual(added[-1].get("by"), "w1:p1",
                         f"guard event must record resolved caller w1:p1, not stale HERDR_PANE_ID: {added!r}")

    def test_moved_pane_id_still_judged_on_send(self) -> None:
        record = self.start_as_other("lane-mv")
        old_pane = record["pane_id"]
        moved_pane = "w2:p5"
        state = json.loads(self.state.read_text())
        for pane in state["panes"]:
            if pane["pane_id"] == old_pane:
                pane["pane_id"] = moved_pane
        self.state.write_text(json.dumps(state))
        self.calls.unlink(missing_ok=True)

        self.assert_refused_ownership(
            self.run_tool("send", moved_pane, "blocked-moved", "--no-wait", MUX_GUARD_LANE_OWNERSHIP="enforce"),
            OTHER_HERDR_PANE, "herdr enforce send to moved pane id",
        )
        self.assertEqual(self.calls_of("agent prompt"), [])

        before = self.history("lane-mv")
        warned = self.run_tool("send", moved_pane, "warn-moved", "--no-wait")
        self.assert_warned_and_recorded(warned, OTHER_HERDR_PANE, before, self.history("lane-mv"),
                                        "herdr warn send to moved pane id")


class RexLaneOwnershipTests(_OwnershipAssertionsMixin, LaneRexTestCase):
    """Ownership guard on local Rex lanes and cross-backend (Rex <-> Herdr)."""

    def setUp(self) -> None:
        super().setUp()
        self.add_block(OTHER_REX_BLOCK)
        self.task = self.tmp / "task.md"
        self.task.write_text("## Objective\nCheck Rex ownership.\n\n## Acceptance\nDone.\n")
        self.payload = self.tmp / "note.txt"
        self.payload.write_text("rex payload\n")

    def history(self, lane: str) -> list[dict]:
        shown = self.lane("history", lane, "--json")
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return json.loads(shown.stdout)

    def test_rex_modes_enforce_warn_off_and_env_override(self) -> None:
        record = self.start("lane-o")
        lane_dir = self.lanes / "lane-o"

        # Default (no config.toml, no env): warn mode proceeds, warns, records.
        for label, argv in (
            ("rex warn put", ("put", "lane-o", str(self.payload), "--name", "w.txt")),
            ("rex warn allow", ("allow", "lane-o", "-merge")),
            ("rex warn brief", ("brief", "lane-o", "--task", str(self.task), "--read-only")),
            ("rex warn send", ("send", "lane-o", "hello", "--no-wait")),
        ):
            before = self.history("lane-o")
            res = self.lane(*argv, REX_BLOCK=OTHER_REX_BLOCK)
            self.assert_warned_and_recorded(res, CALLER, before, self.history("lane-o"), label)

        # ~/.config/mux/config.toml enforce: refuses all four + send by block ID, with no side effects.
        write_mux_config(self.home / ".config", 'backend = "rex"\n\n[guards]\nlane_ownership = "enforce"\n')
        before_calls = len(self.calls())
        self.assert_refused_ownership(
            self.lane("send", "lane-o", "blocked", "--no-wait", REX_BLOCK=OTHER_REX_BLOCK),
            CALLER, "rex enforce send",
        )
        self.assert_refused_ownership(
            self.lane("send", record["pane_id"], "blocked", "--no-wait", REX_BLOCK=OTHER_REX_BLOCK),
            CALLER, "rex enforce send by block id",
        )
        self.assertFalse([c for c in self.calls()[before_calls:] if c[:3] == ["api", "call", "block.event"]])

        self.assert_refused_ownership(
            self.lane("allow", "lane-o", "+merge", REX_BLOCK=OTHER_REX_BLOCK),
            CALLER, "rex enforce allow",
        )
        self.assertEqual(self.record("lane-o")["allow"], [])

        prev_brief = self.record("lane-o").get("brief")
        self.assert_refused_ownership(
            self.lane("brief", "lane-o", "--task", str(self.task), "--read-only", REX_BLOCK=OTHER_REX_BLOCK),
            CALLER, "rex enforce brief",
        )
        self.assertEqual(self.record("lane-o").get("brief"), prev_brief)

        self.assert_refused_ownership(
            self.lane("put", "lane-o", str(self.payload), "--name", "blocked.txt", REX_BLOCK=OTHER_REX_BLOCK),
            CALLER, "rex enforce put",
        )
        self.assertFalse((lane_dir / "blocked.txt").exists())

        # Env override: config=enforce + MUX_GUARD_LANE_OWNERSHIP=off -> silent proceed.
        before = self.history("lane-o")
        off_res = self.lane("put", "lane-o", str(self.payload), "--name", "off.txt",
                            REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="off")
        self.assertTrue((lane_dir / "off.txt").exists())
        self.assert_silent_off(off_res, CALLER, before, self.history("lane-o"),
                               context="rex env off overrides config enforce")

        # Env override: config=off + MUX_GUARD_LANE_OWNERSHIP=enforce -> refuses.
        write_mux_config(self.home / ".config", '[guards]\nlane_ownership = "off"\n')
        self.assert_refused_ownership(
            self.lane("put", "lane-o", str(self.payload), "--name", "env-enf.txt",
                      REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce"),
            CALLER, "rex env enforce overrides config off",
        )
        self.assertFalse((lane_dir / "env-enf.txt").exists())

        # Owner CALLER drives all four cleanly in enforce mode.
        for label, argv in (
            ("rex owner put", ("put", "lane-o", str(self.payload), "--name", "own.txt")),
            ("rex owner allow", ("allow", "lane-o", "+merge")),
            ("rex owner brief", ("brief", "lane-o", "--task", str(self.task), "--read-only")),
            ("rex owner send", ("send", "lane-o", "owner ok", "--no-wait")),
        ):
            res = self.lane(*argv, MUX_GUARD_LANE_OWNERSHIP="enforce")
            self.assertEqual(res.returncode, 0, f"{label}:\n{res.stdout}{res.stderr}")
            self.assertNotIn("lane_ownership", res.stdout + res.stderr, label)

    def test_rex_take_over_orphan_and_existing_close_guard(self) -> None:
        self.start("lane-t")
        # Existing lane close guard still refuses even with MUX_GUARD_LANE_OWNERSHIP=off.
        close_refused = self.lane("close", "lane-t", REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="off")
        self.assertNotEqual(close_refused.returncode, 0)
        self.assertIn(CALLER, close_refused.stdout + close_refused.stderr)
        self.assertIn("--take-over", close_refused.stdout + close_refused.stderr)

        # --take-over on send transfers ownership from CALLER -> OTHER_REX_BLOCK.
        before = self.history("lane-t")
        taken = self.lane("send", "lane-t", "taken", "--no-wait", "--take-over",
                          REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assert_took_over(taken, CALLER, OTHER_REX_BLOCK, self.record("lane-t"),
                              before, self.history("lane-t"), "rex send --take-over")

        # New owner drives without --take-over; old live owner CALLER is now refused.
        ok = self.lane("put", "lane-t", str(self.payload), "--name", "new-own.txt",
                       REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assert_refused_ownership(
            self.lane("allow", "lane-t", "-merge", MUX_GUARD_LANE_OWNERSHIP="enforce"),
            OTHER_REX_BLOCK, "old rex owner refused after take-over",
        )

        # --take-over on allow, brief, put transfers ownership back and forth.
        for label, argv, caller, prev in (
            ("rex allow --take-over", ("allow", "lane-t", "-merge", "--take-over"), CALLER, OTHER_REX_BLOCK),
            ("rex brief --take-over", ("brief", "lane-t", "--task", str(self.task), "--read-only", "--take-over"),
             OTHER_REX_BLOCK, CALLER),
            ("rex put --take-over", ("put", "lane-t", str(self.payload), "--name", "p.txt", "--take-over"),
             CALLER, OTHER_REX_BLOCK),
        ):
            before = self.history("lane-t")
            res = self.lane(*argv, REX_BLOCK=caller, MUX_GUARD_LANE_OWNERSHIP="enforce")
            self.assert_took_over(res, prev, caller, self.record("lane-t"),
                                  before, self.history("lane-t"), label)

        # Orphaned lane: remove CALLER block -> OTHER_REX_BLOCK drives freely in enforce mode.
        with self.edit_state() as state:
            del state["blocks"][CALLER]
        for label, argv in (
            ("rex orphan put", ("put", "lane-t", str(self.payload), "--name", "orp.txt")),
            ("rex orphan allow", ("allow", "lane-t", "+merge")),
            ("rex orphan brief", ("brief", "lane-t", "--task", str(self.task), "--read-only")),
            ("rex orphan send", ("send", "lane-t", "orphan go", "--no-wait")),
        ):
            res = self.lane(*argv, REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce")
            self.assertEqual(res.returncode, 0, f"{label}:\n{res.stdout}{res.stderr}")
            self.assertNotIn("--take-over", res.stdout + res.stderr, label)

    def test_cross_backend_ownership_between_rex_and_herdr(self) -> None:
        # 1. Herdr-started lane (live Herdr coordinator w1:p1) driven from Rex (block:00-caller).
        self.herdr_backend_lane_record("herdr-l", "w1:p2", coordinator=HERDR_COORDINATOR)
        herdr = self.with_herdr(coordinator_alive=True, lanes=("herdr-l",))

        self.assert_refused_ownership(
            self.lane("allow", "herdr-l", "+merge", MUX_GUARD_LANE_OWNERSHIP="enforce", **herdr),
            HERDR_COORDINATOR, "rex caller refused on live herdr coordinator's lane",
        )
        before = self.history("herdr-l")
        warned = self.lane("put", "herdr-l", str(self.payload), "--name", "cross.txt", **herdr)
        self.assert_warned_and_recorded(warned, HERDR_COORDINATOR, before, self.history("herdr-l"),
                                        "rex caller warned on live herdr coordinator's lane")

        before = self.history("herdr-l")
        taken = self.lane("allow", "herdr-l", "+merge", "--take-over", MUX_GUARD_LANE_OWNERSHIP="enforce", **herdr)
        self.assert_took_over(taken, HERDR_COORDINATOR, CALLER, self.record("herdr-l"),
                              before, self.history("herdr-l"), "rex --take-over of herdr lane")

        # Orphaned Herdr lane (w1:p1 gone): Rex caller drives freely in enforce mode.
        self.herdr_backend_lane_record("herdr-orp", "w1:p2", coordinator=HERDR_COORDINATOR)
        herdr_gone = self.with_herdr(coordinator_alive=False, lanes=("herdr-orp",))
        orp_ok = self.lane("put", "herdr-orp", str(self.payload), "--name", "free.txt",
                           MUX_GUARD_LANE_OWNERSHIP="enforce", **herdr_gone)
        self.assertEqual(orp_ok.returncode, 0, orp_ok.stdout + orp_ok.stderr)

        # 2. Rex-started lane (live Rex coordinator CALLER) driven from Herdr (w1:p1).
        self.start("rex-l")
        herdr_alive = self.with_herdr(coordinator_alive=True)
        herdr_caller = {
            **herdr_alive, "MUX_BACKEND": "herdr", "REX_BLOCK": "", "HERDR_ENV": "1",
            "HERDR_PANE_ID": HERDR_COORDINATOR, "CLAUDE_CODE_SESSION_ID": "herdr-coordinator-session",
        }
        self.assert_refused_ownership(
            self.lane("send", "rex-l", "nope", "--no-wait", tool=HERDR_LANE,
                      MUX_GUARD_LANE_OWNERSHIP="enforce", **herdr_caller),
            CALLER, "herdr caller refused on live rex coordinator's lane",
        )
        before = self.history("rex-l")
        taken_h = self.lane("put", "rex-l", str(self.payload), "--name", "from-herdr.txt", "--take-over",
                            tool=HERDR_LANE, MUX_GUARD_LANE_OWNERSHIP="enforce", **herdr_caller)
        self.assert_took_over(taken_h, CALLER, HERDR_COORDINATOR, self.record("rex-l"),
                              before, self.history("rex-l"), "herdr --take-over of rex lane")

    def test_rex_invalid_invocations_and_block_id_on_allow_brief_put_make_no_change(self) -> None:
        record = self.start("lane-inv")
        block_id = record["pane_id"]
        bad_task = self.tmp / "bad-rex-task.md"
        bad_task.write_text("No required headings here.\n")
        missing_file = self.tmp / "no-such-rex-file.txt"

        cases = (
            ("send missing prompt", ("send", "lane-inv")),
            ("allow invalid capability", ("allow", "lane-inv", "+bogus")),
            ("put unreadable file", ("put", "lane-inv", str(missing_file))),
            ("brief missing task sections", ("brief", "lane-inv", "--task", str(bad_task), "--read-only")),
            ("allow by block id", ("allow", block_id, "+merge")),
            ("brief by block id", ("brief", block_id, "--task", str(self.task), "--read-only")),
            ("put by block id", ("put", block_id, str(self.payload), "--name", "by-id.txt")),
        )
        for label, argv in cases:
            for extra_args, tag in (((), "warn"), (("--take-over",), "take-over")):
                before = self.history("lane-inv")
                res = self.lane(*argv, *extra_args, REX_BLOCK=OTHER_REX_BLOCK)
                self.assert_no_ownership_side_effect(
                    res, CALLER, self.record("lane-inv"), before, self.history("lane-inv"),
                    f"rex {tag} {label}",
                )

        # send still resolves a block ID to its lane in warn mode.
        before = self.history("lane-inv")
        warned = self.lane("send", block_id, "hello-by-block", "--no-wait", REX_BLOCK=OTHER_REX_BLOCK)
        self.assert_warned_and_recorded(warned, CALLER, before, self.history("lane-inv"),
                                        "rex warn send by block id")

    def test_herdr_caller_with_inherited_rex_block_still_judged_on_rex_lane(self) -> None:
        self.start("rex-inh")
        herdr_alive = self.with_herdr(coordinator_alive=True)
        # Herdr launched from Rex inherits the parent Rex coordinator's REX_BLOCK alongside HERDR_ENV=1.
        inherited = {
            **herdr_alive, "MUX_BACKEND": "herdr", "HERDR_ENV": "1", "REX_BLOCK": CALLER,
            "HERDR_PANE_ID": HERDR_COORDINATOR, "CLAUDE_CODE_SESSION_ID": "herdr-coordinator-session",
        }
        self.assert_refused_ownership(
            self.lane("send", "rex-inh", "nope", "--no-wait", tool=HERDR_LANE,
                      MUX_GUARD_LANE_OWNERSHIP="enforce", **inherited),
            CALLER, "herdr caller with inherited REX_BLOCK must not bypass rex lane ownership",
        )


class RemoteRexLaneOwnershipTests(_OwnershipAssertionsMixin, LaneRexTestCase):
    """Remote Rex lanes (--machine box2): ownership judged on the coordinator's machine."""

    def setUp(self) -> None:
        super().setUp()
        for name, body in (("ssh", REX_FAKE_SSH), ("zsh", REX_FAKE_ZSH),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{HERDR_LANE}" "$@"\n')):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        self.peer_home = self.tmp / "peer-state"
        self.peer_lanes = self.peer_home / "lane"
        self.peer_dir = self.tmp / "peer"
        self.peer_dir.mkdir()
        self.peer_state = self.tmp / "rex-peer-state.json"
        self.peer_log = self.tmp / "rex-peer-calls.jsonl"
        self.peer_log.touch()
        self.ssh_log = self.tmp / "ssh-calls.log"
        self.peer_state.write_text(json.dumps({
            "session": None, "sessions": [], "prefix": "p", "serial": 0, "windows": [], "pids": [],
            "dir": str(self.peer_dir), "log": str(self.peer_log), "blocks": {},
        }))
        self.add_block(OTHER_REX_BLOCK)
        self.add_block(THIRD_REX_BLOCK)
        self.task = self.tmp / "task.md"
        self.task.write_text("## Objective\nRemote Rex ownership.\n\n## Acceptance\nDone.\n")
        self.payload = self.tmp / "remote.txt"
        self.payload.write_text("remote rex payload\n")

    def kill_spawned(self) -> None:
        super().kill_spawned()
        if self.peer_state.exists():
            for pid in json.loads(self.peer_state.read_text()).get("pids", []):
                try:
                    os.killpg(pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    def env(self, **extra: str) -> dict[str, str]:
        return super().env(**{
            "FAKE_REX_PEER_STATE": str(self.peer_state),
            "FAKE_PEER_XDG": str(self.peer_home),
            "FAKE_SSH_LOG": str(self.ssh_log),
            **extra,
        })

    def mirror(self, name: str) -> dict:
        return json.loads((self.peer_lanes / f"{name}.mirror").read_text())

    def history(self, lane: str) -> list[dict]:
        shown = self.lane("history", lane, "--json")
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return json.loads(shown.stdout)

    def peer_calls(self) -> list[list[str]]:
        return [[w for w in json.loads(line) if w != "--autostart=false"]
                for line in self.peer_log.read_text().splitlines()]

    def test_remote_rex_unreachable_allow_take_over_makes_no_change(self) -> None:
        started = self.lane("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd),
                            "--machine", "box2", FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)

        before = self.history("lane-r")
        down = self.lane("allow", "lane-r", "+merge", "--take-over",
                         REX_BLOCK=OTHER_REX_BLOCK, FAKE_SSH_DOWN="1", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assert_no_ownership_side_effect(down, CALLER, self.record("lane-r"), before, self.history("lane-r"),
                                             "remote rex allow --take-over when peer is unreachable")
        self.assertEqual(self.record("lane-r")["allow"], [])

    def test_peer_machine_judges_mirrored_rex_lane_on_send(self) -> None:
        started = self.lane("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd),
                            "--machine", "box2", FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        mirror = self.mirror("lane-r")
        peer_block = mirror["pane_id"]
        peer_data = json.loads(self.peer_state.read_text())
        peer_session = peer_data["sessions"][0]["session_id"]
        peer_data["blocks"]["block:p99"] = {"window_id": "window:p99", "session": peer_session, "label": "peer-root"}
        # Also test a peer block whose ID collides with the remote coordinator's block ID.
        peer_data["blocks"][CALLER] = {"window_id": "window:p98", "session": peer_session, "label": "peer-collide"}
        self.peer_state.write_text(json.dumps(peer_data))

        peer_config = self.tmp / "peer-config"
        peer_env = {
            "FAKE_REX_STATE": str(self.peer_state),
            "XDG_STATE_HOME": str(self.peer_home),
            "XDG_CONFIG_HOME": str(peer_config),
            "REX_BLOCK": "block:p99",
        }

        # Enforce mode refuses send by lane name, by block ID, and even with a colliding local block ID.
        before_calls = len(self.peer_calls())
        for label, target, block in (
            ("peer rex enforce send by name", "lane-r", "block:p99"),
            ("peer rex enforce send by block id", peer_block, "block:p99"),
            ("peer rex enforce send with colliding block id", "lane-r", CALLER),
        ):
            self.assert_refused_mirror_ownership(
                self.lane("send", target, "hijack", "--no-wait",
                          MUX_GUARD_LANE_OWNERSHIP="enforce", **{**peer_env, "REX_BLOCK": block}),
                CALLER, label,
            )
        self.assertFalse([c for c in self.peer_calls()[before_calls:] if c[:3] == ["api", "call", "block.event"]])
        self.assertFalse((self.peer_lanes / "lane-r.sent").exists())

        # --take-over cannot mutate a peer mirror record.
        before_events = lane_events(self.peer_lanes, "lane-r")
        refused_to = self.lane("send", "lane-r", "takeover", "--no-wait", "--take-over",
                               MUX_GUARD_LANE_OWNERSHIP="enforce", **peer_env)
        self.assertNotEqual(refused_to.returncode, 0, refused_to.stdout + refused_to.stderr)
        self.assertEqual(self.mirror("lane-r").get("coordinator"), CALLER)
        self.assertEqual(guard_events(before_events, lane_events(self.peer_lanes, "lane-r")), [])
        self.assertFalse([c for c in self.peer_calls()[before_calls:] if c[:3] == ["api", "call", "block.event"]])

        # Default warn mode proceeds, prints one warn line, and records a guard event on both name and block ID.
        for label, target in (
            ("peer rex warn send by name", "lane-r"),
            ("peer rex warn send by block id", peer_block),
        ):
            before_events = lane_events(self.peer_lanes, "lane-r")
            warned = self.lane("send", target, f"warn-{target}", "--no-wait", **peer_env)
            self.assert_warned_and_recorded(warned, CALLER, before_events,
                                            lane_events(self.peer_lanes, "lane-r"), label)

        # Off mode proceeds silently without recording a guard event.
        before_events = lane_events(self.peer_lanes, "lane-r")
        off = self.lane("send", "lane-r", "peer-off", "--no-wait", MUX_GUARD_LANE_OWNERSHIP="off", **peer_env)
        self.assert_silent_off(off, CALLER, before_events, lane_events(self.peer_lanes, "lane-r"),
                               context="peer rex off send")

    def test_remote_rex_lane_ownership_enforce_warn_take_over_and_orphan(self) -> None:
        started = self.lane("start", "lane-r", "--kind", "claude", "--cwd", str(self.cwd),
                            "--machine", "box2", FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        ssh_before = self.ssh_log.read_text() if self.ssh_log.exists() else ""

        # Enforce mode refuses all four on the coordinator's machine without touching box2 over SSH.
        for label, argv in (
            ("remote rex enforce send", ("send", "lane-r", "nope", "--no-wait")),
            ("remote rex enforce allow", ("allow", "lane-r", "+merge")),
            ("remote rex enforce brief", ("brief", "lane-r", "--task", str(self.task), "--read-only")),
            ("remote rex enforce put", ("put", "lane-r", str(self.payload), "--name", "nope.txt")),
        ):
            self.assert_refused_ownership(
                self.lane(*argv, REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce"),
                CALLER, label,
            )
        self.assertEqual(self.ssh_log.read_text() if self.ssh_log.exists() else "", ssh_before,
                         "enforced ownership refusal must stop before SSHing to the remote machine")
        self.assertEqual(self.mirror("lane-r").get("allow") or [], [])

        # Default warn mode proceeds to box2, warns and records in coordinator's lane history.
        before = self.history("lane-r")
        warned = self.lane("put", "lane-r", str(self.payload), "--name", "warn.txt", REX_BLOCK=OTHER_REX_BLOCK)
        self.assert_warned_and_recorded(warned, CALLER, before, self.history("lane-r"), "remote rex warn put")
        self.assertTrue((self.peer_lanes / "lane-r/warn.txt").exists())

        # --take-over transfers local recorded coordinator and applies the remote change.
        before = self.history("lane-r")
        taken = self.lane("allow", "lane-r", "+merge", "--take-over",
                          REX_BLOCK=OTHER_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assert_took_over(taken, CALLER, OTHER_REX_BLOCK, self.record("lane-r"),
                              before, self.history("lane-r"), "remote rex allow --take-over")
        self.assertEqual(self.mirror("lane-r")["allow"], ["merge"])

        # Orphaned remote lane (OTHER_REX_BLOCK closed): THIRD_REX_BLOCK drives freely in enforce mode.
        with self.edit_state() as state:
            del state["blocks"][OTHER_REX_BLOCK]
        orp = self.lane("put", "lane-r", str(self.payload), "--name", "orp.txt",
                        REX_BLOCK=THIRD_REX_BLOCK, MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(orp.returncode, 0, orp.stdout + orp.stderr)
        self.assertTrue((self.peer_lanes / "lane-r/orp.txt").exists())


class RemoteHerdrLaneOwnershipTests(_OwnershipAssertionsMixin, unittest.TestCase):
    """Remote Herdr lanes (--machine box2): ownership judged on the coordinator's machine."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.bin_dir = self.base / "bin"
        self.bin_dir.mkdir()
        patched_herdr = FAKE_HERDR.replace(
            'out({"panes": [] if gone and where != "local" else [{"pane_id": pane if where != "local" else "w9:p1",\n'
            '             "workspace_id": "w9", "agent_session": None, "label": os.environ.get("FAKE_PANE_LABEL")}]})',
            'if where == "local" and os.environ.get("FAKE_LOCAL_PANES"):\n'
            '            out({"panes": json.loads(Path(os.environ["FAKE_LOCAL_PANES"]).read_text())})\n'
            '        else:\n'
            '            out({"panes": [] if gone and where != "local" else [{"pane_id": pane if where != "local" else "w9:p1",\n'
            '                 "workspace_id": "w9", "agent_session": None, "label": os.environ.get("FAKE_PANE_LABEL")}]})',
        )
        self.assertNotEqual(patched_herdr, FAKE_HERDR, "FAKE_HERDR local pane list seam moved")
        for name, body in (("herdr", patched_herdr), ("ssh", MACHINE_FAKE_SSH), ("zsh", MACHINE_FAKE_ZSH),
                           ("claude", FAKE_CLAUDE),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{TOOL}" "$@"\n')):
            (self.bin_dir / name).write_text(body)
            (self.bin_dir / name).chmod(0o755)
        self.calls = self.base / "calls.log"
        self.routes = self.base / "routes.log"
        self.state = self.base / "state"
        self.peer = self.base / "peer-state/lane"
        self.worktree = self.base / "remote-worktree"
        self.worktree.mkdir()
        self.config_home = self.base / "config"
        self.local_panes = self.base / "local-panes.json"
        self.local_panes.write_text(json.dumps([
            {"pane_id": "w9:p1", "workspace_id": "w9", "agent_session": None, "label": "coord-1"},
            {"pane_id": "w9:p2", "workspace_id": "w9", "agent_session": None, "label": "coord-2"},
            {"pane_id": "w9:p3", "workspace_id": "w9", "agent_session": None, "label": "coord-3"},
        ]))
        heavy = self.base / "heavy-status.py"
        heavy.write_text('import json, os\nprint(json.dumps({"max": 4, "slots": [], "cores": 16, "lane_budget": 10, '
                         '"load": [float(os.environ.get("FAKE_LOAD", "0.5"))] * 3}))\n')
        path = os.pathsep.join([str(self.bin_dir), *(d for d in os.environ["PATH"].split(os.pathsep)
                                                     if d and not (Path(d) / "git-ff-default").exists())])
        self.env = {
            **os.environ, "MUX_BACKEND": "herdr", "PATH": path, "HOME": str(self.base / "home"),
            "XDG_CONFIG_HOME": str(self.config_home), "XDG_STATE_HOME": str(self.state),
            "FAKE_LOG": str(self.calls), "FAKE_DIR": str(self.base), "FAKE_PEER_STATE": str(self.peer.parent),
            "FAKE_COORD_STATE": str(self.state), "FAKE_ROUTE_LOG": str(self.routes),
            "FAKE_LOCAL_PANES": str(self.local_panes), "HERDR_SOCKET_PATH": str(self.base / "no.sock"),
            "HERDR_PANE_ID": "w9:p1", "LANE_HEAVY_BIN": str(heavy),
        }
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "FAKE_SSH_DOWN", "FAKE_REMOTE_PROTOCOL",
                    "CLAUDE_CONFIG_DIR", "LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW", "MUX_GUARD_LANE_OWNERSHIP"):
            self.env.pop(key, None)
        for key in [k for k in self.env if k.startswith("LANE_HEAVY_") and k != "LANE_HEAVY_BIN"]:
            del self.env[key]
        self.task = self.base / "task.md"
        self.task.write_text("## Objective\nRemote Herdr ownership.\n\n## Acceptance\nDone.\n")
        self.payload = self.base / "remote.txt"
        self.payload.write_text("remote herdr payload\n")

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def record(self, name: str) -> dict:
        return json.loads((self.state / f"lane/{name}.lane").read_text())

    def history(self, lane: str) -> list[dict]:
        shown = self.run_tool("history", lane, "--json")
        self.assertEqual(shown.returncode, 0, shown.stdout + shown.stderr)
        return json.loads(shown.stdout)

    def test_remote_lane_ownership_on_herdr_enforce_warn_take_over_and_orphan(self) -> None:
        started = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertEqual(self.record("fix-x")["coordinator"], "w9:p1")
        calls_before = self.calls.read_text()

        # Enforce mode refuses w9:p2 on all four commands without touching box2.
        for label, argv in (
            ("remote herdr enforce send", ("send", "fix-x", "nope", "--no-wait")),
            ("remote herdr enforce allow", ("allow", "fix-x", "+merge")),
            ("remote herdr enforce brief", ("brief", "fix-x", "--task", str(self.task), "--read-only")),
            ("remote herdr enforce put", ("put", "fix-x", str(self.payload), "--name", "nope.txt")),
        ):
            self.assert_refused_ownership(
                self.run_tool(*argv, HERDR_PANE_ID="w9:p2", MUX_GUARD_LANE_OWNERSHIP="enforce"),
                "w9:p1", label,
            )
        new_calls = self.calls.read_text()[len(calls_before):]
        self.assertFalse(any(line.startswith(("ssh ", "box2:")) for line in new_calls.splitlines()),
                         f"enforced ownership refusal must not touch remote machine:\n{new_calls}")

        # Default warn mode proceeds to box2, warns and records in history.
        before = self.history("fix-x")
        warned = self.run_tool("put", "fix-x", str(self.payload), "--name", "warn.txt", HERDR_PANE_ID="w9:p2")
        self.assert_warned_and_recorded(warned, "w9:p1", before, self.history("fix-x"), "remote herdr warn put")
        self.assertTrue((self.peer / "fix-x/warn.txt").exists())

        # --take-over transfers ownership to w9:p2 and updates the remote mirror.
        before = self.history("fix-x")
        taken = self.run_tool("allow", "fix-x", "+merge", "--take-over",
                              HERDR_PANE_ID="w9:p2", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assert_took_over(taken, "w9:p1", "w9:p2", self.record("fix-x"),
                              before, self.history("fix-x"), "remote herdr allow --take-over")
        self.assertEqual(json.loads((self.peer / "fix-x.mirror").read_text())["allow"], ["merge"])

        # Orphaned remote lane (w9:p2 gone): w9:p3 drives freely in enforce mode.
        panes = [p for p in json.loads(self.local_panes.read_text()) if p["pane_id"] != "w9:p2"]
        self.local_panes.write_text(json.dumps(panes))
        orp = self.run_tool("put", "fix-x", str(self.payload), "--name", "orp.txt",
                            HERDR_PANE_ID="w9:p3", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assertEqual(orp.returncode, 0, orp.stdout + orp.stderr)
        self.assertTrue((self.peer / "fix-x/orp.txt").exists())

    def test_remote_unreachable_allow_take_over_on_herdr_makes_no_change(self) -> None:
        started = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)

        before = self.history("fix-x")
        down = self.run_tool("allow", "fix-x", "+merge", "--take-over",
                             HERDR_PANE_ID="w9:p2", FAKE_SSH_DOWN="1", MUX_GUARD_LANE_OWNERSHIP="enforce")
        self.assert_no_ownership_side_effect(down, "w9:p1", self.record("fix-x"), before, self.history("fix-x"),
                                             "remote herdr allow --take-over when peer is unreachable")
        self.assertEqual(self.record("fix-x")["allow"], [])

    def test_peer_machine_judges_mirrored_lane_on_herdr_send(self) -> None:
        started = self.run_tool("start", "fix-x", "--kind", "claude", "--cwd", str(self.worktree), "--machine", "box2")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        mirror = json.loads((self.peer / "fix-x.mirror").read_text())
        peer_pane = mirror["pane_id"]
        peer_panes = self.base / "peer-panes.json"
        peer_panes.write_text(json.dumps([
            {"pane_id": peer_pane, "workspace_id": "w1", "agent_session": None, "label": "fix-x"},
            {"pane_id": "w1:p9", "workspace_id": "w1", "agent_session": None, "label": "peer-root"},
            {"pane_id": "w9:p1", "workspace_id": "w9", "agent_session": None, "label": "peer-collide"},
        ]))
        peer_env = {
            "XDG_STATE_HOME": str(self.peer.parent),
            "XDG_CONFIG_HOME": str(self.base / "peer-config"),
            "FAKE_LOCAL_PANES": str(peer_panes),
            "HERDR_ENV": "1",
            "REX_BLOCK": "",
        }
        calls_before = self.calls.read_text()

        # Enforce mode refuses send by lane name, by pane ID, and even with a colliding local pane ID.
        for label, target, pane in (
            ("peer herdr enforce send by name", "fix-x", "w1:p9"),
            ("peer herdr enforce send by pane id", peer_pane, "w1:p9"),
            ("peer herdr enforce send with colliding pane id", "fix-x", "w9:p1"),
        ):
            self.assert_refused_mirror_ownership(
                self.run_tool("send", target, "hijack", "--no-wait",
                              HERDR_PANE_ID=pane, MUX_GUARD_LANE_OWNERSHIP="enforce", **peer_env),
                "w9:p1", label,
            )
        new_calls = self.calls.read_text()[len(calls_before):]
        self.assertNotIn("agent prompt", new_calls, f"enforced mirror refusal must not submit:\n{new_calls}")
        self.assertFalse((self.peer / "fix-x.sent").exists())

        # --take-over cannot mutate a peer mirror record.
        before_events = lane_events(self.peer, "fix-x")
        refused_to = self.run_tool("send", "fix-x", "takeover", "--no-wait", "--take-over",
                                   HERDR_PANE_ID="w1:p9", MUX_GUARD_LANE_OWNERSHIP="enforce", **peer_env)
        self.assertNotEqual(refused_to.returncode, 0, refused_to.stdout + refused_to.stderr)
        self.assertEqual(json.loads((self.peer / "fix-x.mirror").read_text()).get("coordinator"), "w9:p1")
        self.assertEqual(guard_events(before_events, lane_events(self.peer, "fix-x")), [])
        self.assertNotIn("agent prompt", self.calls.read_text()[len(calls_before):])

        # Default warn mode proceeds, prints one warn line, and records a guard event on both name and pane ID.
        for label, target in (
            ("peer herdr warn send by name", "fix-x"),
            ("peer herdr warn send by pane id", peer_pane),
        ):
            before_events = lane_events(self.peer, "fix-x")
            warned = self.run_tool("send", target, f"warn-{target}", "--no-wait",
                                   HERDR_PANE_ID="w1:p9", **peer_env)
            self.assert_warned_and_recorded(warned, "w9:p1", before_events,
                                            lane_events(self.peer, "fix-x"), label)

        # Off mode proceeds silently without recording a guard event.
        before_events = lane_events(self.peer, "fix-x")
        off = self.run_tool("send", "fix-x", "peer-off", "--no-wait",
                            HERDR_PANE_ID="w1:p9", MUX_GUARD_LANE_OWNERSHIP="off", **peer_env)
        self.assert_silent_off(off, "w9:p1", before_events, lane_events(self.peer, "fix-x"),
                               context="peer herdr off send")


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
