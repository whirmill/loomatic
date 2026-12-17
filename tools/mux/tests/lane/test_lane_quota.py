#!/usr/bin/env python3
"""Quota markers' correctness (issue #221): each harness's detector on its sample, a Claude lane's prose and tool
output setting none (and the known residual), the reset parsing, the hold per class, `lane quota`'s flags and
listing, a chain's fallback entry skipped on its own marker, and a FAILED lane's wait and close on Herdr and Rex. Fakes only (the Herdr and Rex fakes of the other lane tests); no live
multiplexer, harness, provider or user state is touched.
"""
from __future__ import annotations

import argparse
import contextlib
import io
import json
import os
import sys
import tempfile
import time
import unittest
import unittest.mock
from datetime import UTC, datetime, timedelta, timezone
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from loomatic_testkit.constants import constants  # noqa: E402
from test_lane_core import LifecycleTestCase, lane_module, no_auto_prune, usage_rows  # noqa: E402
from test_lane_fallback import FAKE_PI, REVIEW  # noqa: E402
from test_lane_rex import LaneRexTestCase  # noqa: E402

# The real texts: agy's, OpenRouter's and Google AI Ultra's as captured live on 2026-12-16; Codex 0.177.1's (with its
# typographic apostrophe) and Claude Code 2.1.341's only from the strings in their installed binaries, placed after
# the glyph of the harness's own error line (ERROR_LINE's; not observed live on these banners).
AGY = ("⚠ Individual quota reached. Please upgrade your subscription to increase your limits. "
       "Resets in 34h46m5s.")
OPENROUTER = ('Error: 402: {"message":"This request requires more credits, or fewer max_tokens. You requested up '
              'to 887258 tokens, but can only afford 883150. ...')
ULTRA = "Error: 429 You've reached your monthly Google AI Ultra allowance in third-party apps. ..."
CODEX = "■ You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits"
CLAUDE = ("⎿ You've hit your limit", "⎿ You've hit your usage limit", "⎿ Usage limit reached")
# A lane's own reply about quota (test_lane_start.py's agy reply): never an error line, never a marker.
REPLY = ("I checked the quota handling: the individual quota reached its limit in the",
         "Individual quota reached is the banner agy shows.", "The usage limit docs say 5 requests per second",
         "Processed 402 files; insufficient coverage noted.")


class QuotaDetectorTests(unittest.TestCase):
    """The per-harness classifier, its sources and classes, the reset parsing and the hold per class."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.env = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.tmp.name,
                                                         "XDG_CONFIG_HOME": str(Path(self.tmp.name) / "config")})
        self.env.start()
        os.environ.pop("LANE_QUOTA_HOURS", None)
        self.quota = lane_module("quota")

    def tearDown(self) -> None:
        self.env.stop()
        self.tmp.cleanup()

    def record(self, lane: str, **fields: object) -> None:
        path = Path(self.tmp.name) / "lane" / f"{lane}/.meta/lane.json"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps({"pane_id": "w1:p2", "cwd": "/w/tree", **fields}))

    def failed(self, kind: str, backend: str, line: str, model: str | None = "m-1") -> tuple[str, dict | None]:
        """A lane of this kind on this backend failed on `line`: the outcome text and its route's marker."""
        lane = f"lane-{kind}-{backend}"
        self.record(lane, kind=kind, backend=backend, model=model)
        text, _ = self.quota.on_failure(lane, line, "wait")
        return text, self.quota.active(kind, model)

    def test_every_detector_row_matches_its_real_sample(self) -> None:
        rows = [("agy", "herdr", AGY, "screen", "window", "Antigravity individual quota"),
                ("agy", "rex", AGY, "screen", "window", "Antigravity individual quota"),
                ("pi", "rex", OPENROUTER, "structured", "credit", "out of credits (402)"),
                ("pi", "rex", "402 Insufficient credits", "structured", "credit", "out of credits (402)"),
                ("pi", "rex", ULTRA, "structured", "monthly", "Google AI Ultra allowance"),
                ("codex", "herdr", CODEX, "screen", "window", "Codex usage limit"),
                *[("claude", "herdr", line, "screen", "window", "Claude usage limit") for line in CLAUDE]]
        for kind, backend, line, origin, cls, label in rows:
            with self.subTest(kind=kind, backend=backend, line=line):
                for path in (Path(self.tmp.name) / "lane/.quota").glob("*.json"):
                    path.unlink()
                text, marker = self.failed(kind, backend, line)
                self.assertIsNotNone(marker, text)
                self.assertEqual((marker.get("origin"), marker.get("cls"), marker.get("line")), (origin, cls, line))
                self.assertIn(f"reports {label}; marker set until", text)

    def test_a_banner_counts_only_for_its_own_harness_and_source(self) -> None:
        # Another harness's banner, a banner without its glyph, a text a structured error would hold on a lane
        # that has none (Pi on Herdr), and a lane's own words: no marker.
        for kind, backend, line in (("claude", "herdr", AGY), ("codex", "rex", AGY), ("agy", "herdr", CODEX),
                                    ("pi", "rex", AGY), ("agy", "herdr", AGY.removeprefix("⚠ ")),
                                    ("codex", "herdr", CODEX.removeprefix("■ ")), ("claude", "rex", OPENROUTER),
                                    ("pi", "herdr", OPENROUTER), ("pi", "rex", "Processed 402 files"),
                                    *[("agy", "herdr", line) for line in REPLY]):
            with self.subTest(kind=kind, backend=backend, line=line):
                self.assertEqual(self.failed(kind, backend, line), ("", None))
        self.assertEqual(self.quota.markers(), [])

    def test_the_reset_parsing_takes_compact_units(self) -> None:
        q = self.quota
        for text, seconds in ((AGY, 34 * 3600 + 46 * 60 + 5), ("Resets in 58h18m25s.", 58 * 3600 + 18 * 60 + 25),
                              ("Resets in 5h 18m. Learn more", 5 * 3600 + 18 * 60), ("(resets in 12d 4h)", 292 * 3600),
                              ("resets in 45s", 45), ("Resets in 2d3h", 51 * 3600),
                              ("Try again in ~42 min.", 42 * 60), ("no time here", None),
                              ("resets in 3 hours", None)):
            with self.subTest(text=text):
                self.assertEqual(q.reset_s(text), seconds)

    def test_a_parsed_reset_is_held_exactly_up_to_35_days(self) -> None:
        q, now = self.quota, 1_000_000.0
        self.assertEqual(q.expiry(AGY, now), (now + 125_165, "reset time given"))  # past the old 24 h cap
        self.assertEqual(q.expiry("Resets in 58h18m25s", now)[0], now + 209_905)
        self.assertEqual(q.expiry("Resets in 40d", now),
                         (now + 35 * 86_400, "reset time given (960 h), clamped to 840 h"))
        self.assertEqual(q.expiry("Resets in 1m", now)[0], now + 300)

    def test_without_a_reset_the_hold_is_the_class_default(self) -> None:
        soon = time.time()
        _, window = self.failed("codex", "herdr", CODEX)
        self.assertIsNotNone(window)
        assert window is not None
        self.assertAlmostEqual(window["until"], soon + 5 * 3600, delta=60)
        self.assertEqual(window["how"], "no reset time given: window default 5 h")
        _, monthly = self.failed("pi", "rex", ULTRA)
        self.assertAlmostEqual(monthly["until"], soon + 86_400, delta=60)
        self.assertEqual(monthly["how"], "no reset time given: monthly default 24 h")
        _, credit = self.failed("pi", "rex", OPENROUTER, model="openrouter/google/gemini-4-neon")
        self.assertIsNone(credit["until"])
        self.assertEqual(credit["how"], "no reset time given: credit, held until cleared")
        # LANE_QUOTA_HOURS sets only the window default.
        with unittest.mock.patch.dict(os.environ, {"LANE_QUOTA_HOURS": "3"}):
            _, window = self.failed("codex", "herdr", CODEX)
            _, monthly = self.failed("pi", "rex", ULTRA)
        self.assertAlmostEqual(window["until"], soon + 3 * 3600, delta=60)
        self.assertAlmostEqual(monthly["until"], soon + 86_400, delta=60)

    def listing(self) -> str:
        out = io.StringIO()
        args = argparse.Namespace(action="list", target=None, hours=None, until=None, until_cleared=False, json=False)
        with contextlib.redirect_stdout(out):
            self.quota.quota_main(args)
        return out.getvalue()

    def test_a_screen_banner_sets_its_marker_with_its_source_and_exact_line(self) -> None:
        q = self.quota
        self.record("rev-g", kind="agy", model="gemini-4-neon-high", backend="herdr", role="review")
        text, fields = q.on_failure("rev-g", AGY, "watch")
        marker = q.active("agy", "gemini-4-neon-high")
        self.assertIsNotNone(marker)
        self.assertEqual((marker.get("origin"), marker.get("cls"), marker["source"], marker.get("line")),
                         ("screen", "window", "watch", AGY))
        self.assertAlmostEqual(marker["until"], time.time() + 125_165, delta=60)
        self.assertIn("QUOTA: agy/gemini-4-neon-high reports Antigravity individual quota; marker set until", text)
        self.assertIn("(reset time given, from its screen error)", text)
        self.assertEqual((fields["quota"].get("class"), fields["quota"].get("origin")), ("window", "screen"))
        listed = self.listing()
        self.assertIn("agy/gemini-4-neon-high  until", listed)
        self.assertIn("set by watch on lane rev-g, from its screen error (window): reset time given", listed)
        self.assertIn(f"  line: {AGY}\n", listed)
        # A Codex lane's banner too, keyed by the kind alone without a model.
        self.record("rev-c", kind="codex", backend="rex")
        q.on_failure("rev-c", CODEX, "wait")
        self.assertEqual((q.active("codex", None) or {}).get("line"), CODEX)

    def test_a_credit_marker_holds_until_cleared(self) -> None:
        q = self.quota
        self.record("rev-o", kind="pi", model="openrouter/google/gemini-4-neon", backend="rex", role="review")
        text, fields = q.on_failure("rev-o", OPENROUTER, "wait")
        self.assertIn("QUOTA: pi/openrouter/google/gemini-4-neon reports out of credits (402); marker set until "
                      "cleared (no reset time given: credit, held until cleared, from its structured error)", text)
        self.assertIn("skips that route in its role's chain until it is cleared", text)
        self.assertIsNone(fields["quota"]["until"])
        later = time.time() + 400 * 86_400
        marker = q.active("pi", "openrouter/google/gemini-4-neon", now=later)
        self.assertIsNotNone(marker)
        self.assertIsNone(marker["until"])
        self.assertIn("pi/openrouter/google/gemini-4-neon  until cleared  set by wait", self.listing())

    def test_a_throttle_or_another_lanes_text_sets_none(self) -> None:
        q = self.quota
        self.record("rev-t", kind="pi", model="google-ai-ultra/gemini-4-neon", backend="rex")
        self.assertEqual(q.on_failure("rev-t", "429 Quota exceeded for quota metric 'requests' per minute", "wait"),
                         ("", {}))
        self.record("rev-k", kind="claude", backend="herdr")
        self.assertEqual(q.on_failure("rev-k", AGY, "wait"), ("", {}))  # agy's banner on a Claude lane
        self.assertEqual(q.on_failure("rev-k", "API Error: 529 Overloaded", "wait"), ("", {}))
        self.assertEqual(q.markers(), [])

    def screen_failure(self, lane: str, lines: list[str]) -> tuple[str, dict]:
        """A Claude lane on Herdr settled on this screen (collapsed as screen_lines reads it): what a wait does
        with it, its harness error line first (engine.harness_error), then its marker (quota.on_failure)."""
        self.record(lane, kind="claude", backend="herdr")
        detail = lane_module("engine").harness_error([" ".join(line.split()) for line in lines if line.strip()])
        self.assertIsNotNone(detail, lines)
        assert detail is not None
        return self.quota.on_failure(lane, detail, "wait")

    def test_a_claude_lanes_prose_or_tool_output_sets_no_marker(self) -> None:
        # Claude's banner texts without its glyph: the lane's own prose, an indented line of its tool's output, a
        # test's printed line. ERROR_LINE still calls such a lane FAILED (its Claude texts take the glyph as
        # optional), but none of them is Claude's quota banner, so no marker.
        input_box = ["────────", "> ", "────────", "  ? for shortcuts"]
        screens = {"prose": ["● The banner Claude Code shows reads:", "  You've hit your usage limit", *input_box],
                   "tool output": ["● Bash(pytest -q tests/test_quota.py)", "  ⎿  collected 3 items",
                                   "     You've hit your limit · resets 3pm", *input_box],
                   "test output": ["  ⎿  FAILED test_banner", "     Usage limit reached", "● Done.", *input_box[:3]]}
        for name, screen in screens.items():
            with self.subTest(screen=name):
                self.assertEqual(self.screen_failure(f"lane-{name.replace(' ', '-')}", screen), ("", {}))
        self.assertEqual(self.quota.markers(), [])

    def test_known_residual_a_claude_tool_results_first_line_after_its_glyph_sets_a_marker(self) -> None:
        # The known residual (docs/principles.md §7, quota.py): Claude Code shows a tool result's first line after
        # the same ⎿ as its banner, so a tool whose first output line starts with the banner text, on the last lines
        # of a settled screen, sets a marker. Accepted by the owner: the lane is FAILED by ERROR_LINE anyway, and a
        # marker only moves the next --role start along its declared chain, which says so; `lane quota clear`
        # lifts it. A change that closes it updates this test, the principle and the comment together.
        text, fields = self.screen_failure("lane-tool", ["● Bash(cat notes.txt)", "  ⎿  You've hit your usage limit",
                                                         "● Done.", "────────", "> ", "────────"])
        self.assertIn("QUOTA: claude reports Claude usage limit; marker set until", text)
        self.assertEqual(fields["quota"]["key"], "claude")
        self.assertEqual((self.quota.active("claude", None) or {}).get("line"), "⎿ You've hit your usage limit")

    def test_a_marker_until_that_is_not_finite_is_no_marker(self) -> None:
        q = self.quota
        q.quota_dir().mkdir(parents=True, exist_ok=True)
        for key, until in (("codex", "NaN"), ("claude", "Infinity"), ("agy", "-Infinity")):
            q.marker_path(key).write_text(f'{{"key": "{key}", "until": {until}}}')
        self.assertEqual(q.markers(), [])
        self.assertIsNone(q.active("codex", None))


class QuotaCommandTests(LifecycleTestCase):
    """`lane quota mark --hours|--until|--until-cleared`, and a fallback entry skipped on its own marker."""

    def setUp(self) -> None:
        super().setUp()
        (self.bin_dir / "pi").write_text(FAKE_PI)
        self.table = self.routing(REVIEW)

    def quota(self, *args: str, **env: str):
        return self.run_tool("quota", *args, **self.table, **env)

    def test_mark_until_a_time_until_cleared_and_up_to_35_days(self) -> None:
        soon = datetime.fromtimestamp(time.time() + 3 * 3600 + 120).isoformat(timespec="seconds")
        marked = self.quota("mark", "codex", "--until", soon)
        self.assertEqual(marked.returncode, 0, marked.stderr)
        self.assertIn("(in 3h 0", marked.stdout)
        cleared = self.quota("mark", "claude", "--until-cleared")
        self.assertEqual(cleared.returncode, 0, cleared.stderr)
        self.assertIn("claude: marked out of quota until cleared", cleared.stdout)
        longest = self.quota("mark", "review", "--hours", "840")
        self.assertEqual(longest.returncode, 0, longest.stderr)
        self.assertIn("(in 840h 00m)", longest.stdout)
        rows = {row["key"]: row for row in json.loads(self.quota("list", "--json").stdout)}
        self.assertIsNone(rows["claude"]["until"])
        self.assertFalse(rows["claude"]["expired"])
        self.assertAlmostEqual(rows["codex"]["until"], time.time() + 3 * 3600 + 120, delta=5)
        self.assertEqual(rows["claude"]["how"], "until cleared, by hand")
        self.assertIn("claude  until cleared  set by mark: until cleared, by hand", self.quota().stdout)
        for args, words in ((("mark", "codex", "--hours", "2", "--until-cleared"), "not --hours and --until-cleared"),
                            (("mark", "codex", "--until", soon, "--until-cleared"), "not --until and --until-cleared"),
                            (("mark", "codex", "--until", "tomorrow"), "is no ISO time"),
                            (("mark", "codex", "--until", "2020-01-01T00:00"), "between 5 min and 35 days from now"),
                            (("mark", "codex", "--until", in_utc(240)), "between 5 min and 35 days from now"),
                            (("mark", "codex", "--until", in_offset(240, 1)), "between 5 min and 35 days from now"),
                            (("mark", "codex", "--until", datetime.fromtimestamp(time.time() + 36 * 86_400).isoformat()),
                             "between 5 min and 35 days from now"),
                            (("list", "--until-cleared"), "takes no key and no --hours, --until or --until-cleared"),
                            (("clear", "--until", soon), "quota clear takes no --hours, --until or --until-cleared")):
            with self.subTest(args=args):
                refused = self.quota(*args)
                self.assertEqual(refused.returncode, 1, refused.stdout)
                self.assertIn(words, refused.stderr)
        self.assertIn("claude: quota marker cleared", self.quota("clear", "claude").stdout)

    def test_mark_until_a_time_with_an_offset_or_z(self) -> None:
        # The same moment written with Z, with +01:00 and with -05:30 is that moment, wherever the machine is.
        for until, at in ((in_utc(3 * 3600 + 120), 3 * 3600 + 120), (in_offset(7200, 1), 7200),
                          (in_offset(400, -5.5), 400)):
            with self.subTest(until=until):
                marked = self.quota("mark", "codex", "--until", until, TZ="Pacific/Auckland")
                self.assertEqual(marked.returncode, 0, marked.stderr)
                [row] = json.loads(self.quota("list", "--json").stdout)
                self.assertAlmostEqual(row["until"], time.time() + at, delta=5)
        self.assertIn("marked out of quota until cleared: lane start --role skips that route in its role's chain "
                      "until it is cleared (lane quota clear codex)",
                      self.quota("mark", "codex", "--until-cleared").stdout)

    def test_a_fallback_entry_with_its_own_marker_is_skipped_too(self) -> None:
        self.assertEqual(self.quota("mark", "review", "--hours", "1").returncode, 0)
        self.assertEqual(self.quota("mark", "agy/gemini-4-neon-high", "--hours", "2").returncode, 0)
        start = ("start", "rev-q", "--role", "review", "--cwd", str(self.cwd))
        refused = self.run_tool(*start, **self.table)
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("role review: every route of its chain is skipped: pi / google-ai-ultra/gemini-4-neon / high "
                      "(quota marker pi/google-ai-ultra/gemini-4-neon until", refused.stderr)
        self.assertRegex(refused.stderr, r"; agy / gemini-4-neon-high \(quota marker agy/gemini-4-neon-high until "
                         r"\S+ \S+ \(in [12]h \d+m\) \(lane quota clear agy/gemini-4-neon-high lifts it\)\); nothing "
                         r"was started")
        self.assertNotIn("FALLBACK", refused.stdout)
        self.assertNotIn("agy models", self.calls.read_text() if self.calls.exists() else "")
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/rev-q/.meta/lane.json").exists())
        # --route 2 starts it anyway, and says so.
        forced = self.run_tool(*start, "--route", "2", **self.table)
        self.assertEqual(forced.returncode, 0, forced.stderr)
        self.assertIn("warning: quota marker agy/gemini-4-neon-high until ", forced.stdout)
        self.assertIn("names this route; starting it anyway (--route 2)", forced.stdout)
        # Cleared: the marked primary's next entry again.
        self.assertEqual(self.quota("clear", "agy/gemini-4-neon-high").returncode, 0)
        again = self.run_tool("start", "rev-r", "--role", "review", "--cwd", str(self.cwd), **self.table)
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "
                      "gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (quota marker", again.stdout)


class FailedCloseHerdrTests(LifecycleTestCase):
    """A lane in Herdr's `unknown` state whose screen ends on its harness's error line is FAILED, so settled."""

    def test_a_failed_unknown_lane_closes_without_force(self) -> None:
        started = self.run_tool("start", "lane-f", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="unknown")
        self.assertEqual(started.returncode, 0, started.stderr)
        closed = self.run_tool("close", "lane-f", FAKE_SCREEN="error")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-f: pane w1:p2 closed and released", closed.stdout)
        self.assertNotIn("forced", usage_rows(self.base / "xdg/lane", "lane-f")[-1])  # the usage log (#234 B5)

    def test_a_working_lane_with_an_error_line_on_screen_still_refuses_close(self) -> None:
        # Only a lane Herdr cannot read (`unknown`) is settled by its error line; one that reports working is not.
        started = self.run_tool("start", "lane-w", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="working")
        self.assertEqual(started.returncode, 0, started.stderr)
        refused = self.run_tool("close", "lane-w", FAKE_SCREEN="error")
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn("lane-w: still working", refused.stdout)
        self.assertEqual(self.calls_of("pane close"), [])

    def test_a_wait_without_a_file_fails_a_silent_lane_on_its_banner_and_sets_its_marker(self) -> None:
        # Herdr/Rex parity: a working lane goes `unknown` on its quota banner during a wait on a lane with no result file
        # (no event bus here, so herdr agent wait, which never ends on `unknown`): FAILED, with its marker.
        self.run_tool("start", "lane-q", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="working")
        waited = self.run_tool("wait", "lane-q", "--timeout-min", "2", FAKE_SETTLES_TO="unknown",
                               FAKE_SCREEN="banner", FAKE_BANNER=CODEX)
        self.assertIn("settled on a harness error", waited.stdout, waited.stderr)
        self.assertIn("QUOTA: codex reports Codex usage limit; marker set until", waited.stdout)
        [path] = (self.base / "xdg/lane/.quota").glob("*.json")
        self.assertEqual(json.loads(path.read_text()).get("line"), CODEX)

    def test_close_wait_takes_a_silent_lane_settled_on_its_error_as_settled(self) -> None:
        # Herdr/Rex parity: close --wait on a working lane that goes `unknown` on its error line closes it at once,
        # without --force (Rex's look reads it idle).
        self.run_tool("start", "lane-z", "--kind", "codex", "--cwd", str(self.cwd), FAKE_STATUS="working")
        closed = self.run_tool("close", "lane-z", "--wait", "--timeout-min", "0.05", FAKE_SETTLES_TO="unknown",
                               FAKE_SCREEN="error")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIn("lane-z: pane w1:p2 closed and released", closed.stdout)
        self.assertNotIn("(--force)", closed.stdout)


class FailedCloseRexTests(LaneRexTestCase):
    """A Rex lane whose harness reports nothing and whose screen ends on its quota banner: the wait judges it
    FAILED and sets its marker from that line, and a close takes it as settled."""

    def test_a_silent_harness_on_its_banner_fails_sets_its_marker_and_closes_without_force(self) -> None:
        record = self.start("lane-c", kind="codex", mode="silent")
        result = self.tmp / "result.md"
        self.name_result("lane-c", result)
        done = self.lane("send", "lane-c", f"banner:{CODEX}", "--timeout-min", "1",
                         **constants({"mux_lane.backend_rex.SUBMIT_S": 1}))
        self.assertIn("settled on a harness error", done.stdout, done.stderr)
        self.assertIn("QUOTA: codex reports Codex usage limit; marker set until", done.stdout)
        [path] = (self.lanes / ".quota").glob("*.json")
        marker = json.loads(path.read_text())
        self.assertEqual((marker["key"], marker.get("origin"), marker.get("line")), ("codex", "screen", CODEX))
        closed = self.lane("close", "lane-c")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertNotIn("(--force)", closed.stdout)
        self.assertNotIn(record["pane_id"], self.rex_state()["blocks"])


def in_utc(seconds: float) -> str:
    """`seconds` from now as an ISO time in UTC, written with Z."""
    return (datetime.now(UTC) + timedelta(seconds=seconds)).isoformat(timespec="seconds").replace("+00:00", "Z")


def in_offset(seconds: float, hours: float) -> str:
    """`seconds` from now as an ISO time at a UTC offset of `hours` (+01:00, -05:30)."""
    return (datetime.now(timezone(timedelta(hours=hours))) + timedelta(seconds=seconds)).isoformat(timespec="seconds")


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
