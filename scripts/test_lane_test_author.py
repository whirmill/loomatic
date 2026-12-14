#!/usr/bin/env python3
"""`lane start --role test-author`: relative-vendor routing, candidate table validation, VENDORS output,
quota recovery and suspend/resume (issue #28).

Hermetic only: temporary state and config directories, fake routing tables and the Herdr fake of
test_lane_core.py; never starts a live harness or touches user state.
"""
from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_core import LifecycleTestCase, git_repo, lane_module, no_auto_prune  # noqa: E402
from test_lane_coordination import FAKE_WT  # noqa: E402
from test_lane_fallback import ALLOWANCE, FAKE_PI  # noqa: E402

CANDIDATES = """[[roles.test-author]]
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
effort = "high"
[roles.test-author.fallback]
kind = "agy"
model = "gemini-4-neon-high"

[[roles.test-author]]
kind = "claude"
effort = "high"

[[roles.test-author]]
kind = "codex"
effort = "high"
"""

SAME_VENDOR_FALLBACK = """[[roles.test-author]]
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
effort = "high"
[roles.test-author.fallback]
kind = "claude"
effort = "high"
"""

ONLY_ANTHROPIC = """[[roles.test-author]]
kind = "claude"
effort = "high"

[[roles.test-author]]
kind = "agy"
model = "claude-opus-5-5"
"""

WITH_WRITER = """[roles.writer]
kind = "claude"
model = "claude-opus-5-5"
effort = "high"

""" + CANDIDATES


class VendorDerivationTests(unittest.TestCase):
    """config constants and routing.vendor(kind, model) / Route.vendor()."""

    def setUp(self) -> None:
        self.routing = lane_module("routing")
        self.config = sys.modules["mux_lane.config"]

    def test_role_and_vendor_constants(self) -> None:
        self.assertEqual(self.config.ROLES[-1], "test-author")
        self.assertEqual(self.config.CANDIDATE_ROLES, ("test-author",))
        self.assertEqual(self.config.VENDORS, ("anthropic", "google", "openai"))

    def test_vendor_derivation_per_kind_and_model(self) -> None:
        known = (
            ("claude", None, "anthropic"),
            ("claude", "claude-opus-5-5", "anthropic"),
            ("claude", "anything", "anthropic"),
            ("codex", None, "openai"),
            ("codex", "gpt-6.1-sol", "openai"),
            ("agy", "gemini-4-neon-high", "google"),
            ("agy", "GEMINI-3.8-flash", "google"),
            ("agy", "claude-opus-5-5", "anthropic"),
            ("agy", "Claude-Sonnet-4", "anthropic"),
            ("pi", "google-ai-ultra/gemini-4-neon", "google"),
            ("pi", "Google-AI-Ultra/gemini-4-neon", "google"),
            ("pi", "openai-codex/gpt-6.1-sol", "openai"),
            ("pi", "openai/gpt-6", "openai"),
            ("pi", "anthropic/claude-opus-5-5", "anthropic"),
            ("pi", "openrouter/anthropic/claude-opus", "anthropic"),
            ("pi", "openrouter/anthropic/claude-opus-5.5", "anthropic"),
            ("pi", "openrouter/anthropic/claude-opus-5.5:batch", "anthropic"),
            ("pi", "openrouter/google/gemini-4-neon", "google"),
            ("pi", "openrouter-alt/google/gemini-4-neon:free", "google"),
            ("pi", "OpenRouter-Alt/Google/Gemini-4-Neon", "google"),
            ("pi", "  openrouter/openai/gpt-6-luna  ", "openai"),
            ("pi", "openrouter/openai/gpt-6.1-sol", "openai"),
            ("pi", "openrouter-alt/anthropic/claude-opus-5.5", "anthropic"),
            ("pi", "openrouter-alt/google/gemini-4-neon", "google"),
            ("pi", "openrouter-alt/openai/gpt-6.1-sol", "openai"),
        )
        for kind, model, expected in known:
            with self.subTest(kind=kind, model=model):
                self.assertEqual(self.routing.vendor(kind, model), expected)
                route = self.routing.Route(role="test-author", kind=kind, model=model, effort=None)
                self.assertEqual(route.vendor(), expected)

    def test_unknown_or_ambiguous_routes_return_none(self) -> None:
        unknown = (
            ("agy", None),
            ("agy", ""),
            ("agy", "gemini-"),
            ("agy", "claude-"),
            ("agy", "gpt-6.1-sol"),
            ("agy", "<model>"),
            ("pi", None),
            ("pi", ""),
            ("pi", "google-ai-ultra"),
            ("pi", "google-ai-ultra/"),
            ("pi", "/gemini-4-neon"),
            ("pi", "openrouter/google"),
            ("pi", "openrouter/google//"),
            ("pi", "openrouter-alt/google//gemini-4-neon"),
            ("pi", "openrouter/google/gemini-4-neon/"),
            ("pi", "openrouter/google/anthropic/claude-opus-5.5"),
            ("pi", "openrouter/google/:batch"),
            ("pi", "openrouter/google/gemini-4-neon:"),
            ("pi", "openrouter/google/gemini 4"),
            ("pi", "openrouter/google/ /x"),
            ("pi", "openrouter/google/gemini-4-neon::batch"),
            ("pi", "openrouter-alt"),
            ("pi", "openrouter-alt/"),
            ("pi", "openrouter-alt//gemini-4-neon"),
            ("pi", "openrouter-alt/zai/glm-5.3-flash"),
            ("pi", "openrouter-alt/radius/model"),
            ("pi", "openrouter-alt/vast/model"),
            ("pi", "openrouter-alt/azure/model"),
            ("pi", "openrouter-alt/google/"),
            ("pi", "zai/glm-5.3-flash"),
            ("pi", "google/gemini-4-neon"),
            ("pi", "google-vertex/gemini-4-neon"),
            ("pi", "<provider>/<model>"),
            ("gemini", "gemini-4-neon"),
            ("", None),
        )
        for kind, model in unknown:
            with self.subTest(kind=kind, model=model):
                self.assertIsNone(self.routing.vendor(kind, model))
                route = self.routing.Route(role="test-author", kind=kind, model=model, effort=None)
                self.assertIsNone(route.vendor())

    def test_agy_display_format_models_derive_vendor(self) -> None:
        # carbon-a #6: agy display-format models ("Gemini 4 Hydrogen (Medium)", "Claude Opus 5.5") derive vendor.
        display_known = (
            ("agy", "Gemini 4 Hydrogen (Medium)", "google"),
            ("agy", "Gemini 4 Neon (High)", "google"),
            ("agy", "gemini 4 carbon", "google"),
            ("agy", "Claude Opus 5.5", "anthropic"),
            ("agy", "claude sonnet 4", "anthropic"),
        )
        for kind, model, expected in display_known:
            with self.subTest(kind=kind, model=model):
                self.assertEqual(self.routing.vendor(kind, model), expected)
                route = self.routing.Route(role="test-author", kind=kind, model=model, effort=None)
                self.assertEqual(route.vendor(), expected)
        # Bare prefix without a model name after the space (or omitted model) stays underivable (fail closed).
        for bad in ("gemini ", "gemini   ", "claude ", "claude   ", "gemini4", None):
            with self.subTest(bad=bad):
                self.assertIsNone(self.routing.vendor("agy", bad))


class TestAuthorTableValidationTests(unittest.TestCase):
    """[[roles.test-author]] parsing and fail-closed table validation."""

    def setUp(self) -> None:
        self.routing = lane_module("routing")
        self.errors = sys.modules["mux_lane.errors"]
        self.tmp = tempfile.TemporaryDirectory(prefix="ta-table-")
        self.addCleanup(self.tmp.cleanup)
        self.tables = 0

    def table(self, text: str) -> Path:
        self.tables += 1
        path = Path(self.tmp.name) / f"routing-{self.tables}.toml"
        path.write_text(text)
        return path

    def test_valid_candidates_load_as_a_tuple_in_order(self) -> None:
        routes = self.routing.load_table(self.table(CANDIDATES))
        candidates = routes["test-author"]
        self.assertIsInstance(candidates, tuple)
        self.assertEqual(len(candidates), 3)
        self.assertEqual([(c.role, c.kind, c.model, c.effort) for c in candidates], [
            ("test-author", "pi", "google-ai-ultra/gemini-4-neon", "high"),
            ("test-author", "claude", None, "high"),
            ("test-author", "codex", None, "high"),
        ])
        self.assertIsNotNone(candidates[0].fallback)
        self.assertEqual((candidates[0].fallback.kind, candidates[0].fallback.model, candidates[0].fallback.effort),
                         ("agy", "gemini-4-neon-high", None))
        self.assertIsNone(candidates[1].fallback)
        self.assertIsNone(candidates[2].fallback)

    def test_table_structure_and_candidate_refusals(self) -> None:
        cases = (
            ('[roles.test-author]\nkind = "claude"\n', ("lists candidates in order",)),
            ('[roles]\ntest-author = []\n', ("lists candidates in order",)),
            ('[roles]\ntest-author = ["claude"]\n', ("[roles.test-author #1]",)),
            ('[[roles.test-author]]\nmodel = "x"\n', ("[roles.test-author #1]", "kind is required")),
            ('[[roles.test-author]]\nkind = "claude"\n[[roles.test-author]]\nkind = "bogus"\n',
             ("[roles.test-author #2]", "unknown kind bogus")),
            ('[[roles.test-author]]\nkind = "claude"\neffort = "max"\n',
             ("[roles.test-author #1]", "effort max is refused")),
            ('[[roles.test-author]]\nkind = "pi"\n', ("[roles.test-author #1]", "a pi route needs a model")),
            ('[[roles.test-author]]\nkind = "claude"\nextra = true\n',
             ("[roles.test-author #1]", "unknown key(s) extra")),
            # Fallback refusals on a candidate carry the candidate number in the label.
            ('[[roles.test-author]]\nkind = "claude"\n[[roles.test-author]]\nkind = "codex"\n'
             '[roles.test-author.fallback]\nkind = "codex"\n',
             ("[roles.test-author #2.fallback]", "identical")),
            ('[[roles.test-author]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n'
             '[roles.test-author.fallback]\nkind = "pi"\nmodel = "openrouter/gemini"\n',
             ("[roles.test-author #1.fallback]", "pi provider openrouter is no subscription")),
            ('[[roles.test-author]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n'
             '[roles.test-author.fallback]\nkind = "pi"\nmodel = "anthropic/claude-opus-5-5"\n',
             ("[roles.test-author #1.fallback]", "pi provider anthropic is no subscription")),
            # Underivable vendor on a candidate or its fallback refuses the table.
            ('[[roles.test-author]]\nkind = "agy"\n',
             ("[roles.test-author #1]", "cannot tell the model vendor of")),
            ('[[roles.test-author]]\nkind = "agy"\nmodel = "gemini-"\n',
             ("[roles.test-author #1]", "cannot tell the model vendor of")),
            ('[[roles.test-author]]\nkind = "pi"\nmodel = "openrouter/deepseek/v4"\n',
             ("[roles.test-author #1]", "cannot tell the model vendor of")),
            ('[[roles.test-author]]\nkind = "claude"\n[roles.test-author.fallback]\nkind = "agy"\n',
             ("[roles.test-author #1.fallback]", "cannot tell the model vendor of")),
            ('[[roles.test-author]]\nkind = "claude"\n[roles.test-author.fallback]\nkind = "agy"\nmodel = "other"\n',
             ("[roles.test-author #1.fallback]", "cannot tell the model vendor of")),
            # Non-candidate role given as array of tables is refused.
            ('[[roles.writer]]\nkind = "claude"\n', ("[roles.writer]", "must be a table")),
        )
        for text, expected_fragments in cases:
            with self.subTest(text=text):
                with self.assertRaises(self.errors.LaneError) as caught:
                    self.routing.load_table(self.table(text))
                message = str(caught.exception)
                for fragment in expected_fragments:
                    self.assertIn(fragment, message)

    def test_agy_display_format_model_accepted_in_candidate_table(self) -> None:
        # carbon-a #6: [[roles.test-author]] accepts agy candidates using agy's display-format model name.
        text = (
            '[[roles.test-author]]\nkind = "agy"\nmodel = "Gemini 4 Neon (High)"\n\n'
            '[[roles.test-author]]\nkind = "agy"\nmodel = "Claude Opus 5.5"\n'
        )
        try:
            routes = self.routing.load_table(self.table(text))
        except self.errors.LaneError as error:
            self.fail(f"agy display-format model should be accepted in candidate table: {error}")
        candidates = routes["test-author"]
        self.assertEqual([c.vendor() for c in candidates], ["google", "anthropic"])


class TestAuthorPlanTests(unittest.TestCase):
    """routing.plan() for --role test-author: vendor pick, --implementer, same-vendor and fallback rules."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="ta-plan-")
        self.addCleanup(self.tmp.cleanup)
        self.state_home = Path(self.tmp.name) / "state"
        self.env = unittest.mock.patch.dict(os.environ, {
            "XDG_STATE_HOME": str(self.state_home),
            "XDG_CONFIG_HOME": str(Path(self.tmp.name) / "config"),
        })
        self.env.start()
        self.addCleanup(self.env.stop)
        self.routing = lane_module("routing")
        self.errors = sys.modules["mux_lane.errors"]
        self.tables = 0

    def table(self, text: str) -> Path:
        self.tables += 1
        path = Path(self.tmp.name) / f"routing-{self.tables}.toml"
        path.write_text(text)
        return path

    def lane_dir(self) -> Path:
        directory = self.state_home / "lane"
        directory.mkdir(parents=True, exist_ok=True)
        return directory

    def write_start_record(self, lane: str, **fields: object) -> None:
        (self.lane_dir() / f"{lane}.lane").write_text(json.dumps(fields))

    def write_events(self, lane: str, rows: list[dict]) -> None:
        numbered = [{"seq": i, **row} for i, row in enumerate(rows, 1)]
        (self.lane_dir() / f"{lane}.events").write_text("\n".join(json.dumps(r) for r in numbered) + "\n")

    def plan(self, path: Path, **flags: object):
        defaults = {
            "role": "test-author",
            "kind": None,
            "model": None,
            "effort": None,
            "fallback": False,
            "no_fallback": False,
            "resume": None,
            "implementer": None,
            "implementer_vendor": None,
            "implementer_role": None,
            "same_vendor_approved": False,
        }
        return self.routing.plan(unittest.mock.Mock(**{**defaults, **flags}), path)

    def test_picks_first_candidate_of_another_vendor(self) -> None:
        path = self.table(CANDIDATES)
        for impl_vendor, expected_kind, expected_author in (
            ("anthropic", "pi", "google"),
            ("google", "claude", "anthropic"),
            ("openai", "pi", "google"),
        ):
            with self.subTest(impl_vendor=impl_vendor):
                found = self.plan(path, implementer_vendor=impl_vendor)
                self.assertEqual(found.primary.kind, expected_kind)
                self.assertEqual(found.primary.vendor(), expected_author)
                self.assertIsNotNone(found.vendors)
                self.assertEqual(found.vendors.implementer, impl_vendor)
                self.assertEqual(found.vendors.source, "--implementer-vendor")
                self.assertFalse(found.vendors.approved)
                self.assertEqual(
                    found.vendors.line("test-author", found.primary),
                    f"VENDORS: role test-author: implementer {impl_vendor} (--implementer-vendor) -> "
                    f"test-author {expected_author}",
                )
                self.assertEqual(
                    found.vendors.record(found.primary),
                    {"implementer": impl_vendor, "author": expected_author, "source": "--implementer-vendor"},
                )
        # Candidate 0's google fallback stays active when implementer is anthropic.
        found = self.plan(path, implementer_vendor="anthropic")
        self.assertEqual((found.mode, found.off_reason), ("auto", None))
        self.assertEqual((found.fallback.kind, found.fallback.model), ("agy", "gemini-4-neon-high"))

    def test_implementer_reads_start_record_then_falls_back_to_last_start_event(self) -> None:
        path = self.table(CANDIDATES)
        # Active start record (claude with model).
        self.write_start_record("impl-live", kind="claude", model="claude-opus-5-5")
        found = self.plan(path, implementer="impl-live")
        self.assertEqual((found.primary.kind, found.vendors.implementer), ("pi", "anthropic"))
        self.assertEqual(found.vendors.source, "lane impl-live: claude / claude-opus-5-5")

        # Closed lane: no .lane record, only .events ledger — last ev == "start" wins.
        self.write_events("impl-closed", [
            {"ev": "start", "kind": "claude", "model": "claude-opus-5-5"},
            {"ev": "close"},
            {"ev": "start", "kind": "agy", "model": "gemini-4-neon-high"},
            {"ev": "close"},
        ])
        found_closed = self.plan(path, implementer="impl-closed")
        self.assertEqual((found_closed.primary.kind, found_closed.vendors.implementer), ("claude", "google"))
        self.assertEqual(found_closed.vendors.source, "lane impl-closed: agy / gemini-4-neon-high")

        # Start record without a model names just the kind.
        self.write_start_record("impl-nomodel", kind="codex")
        found_nomodel = self.plan(path, implementer="impl-nomodel")
        self.assertEqual((found_nomodel.primary.kind, found_nomodel.vendors.implementer), ("pi", "openai"))
        self.assertEqual(found_nomodel.vendors.source, "lane impl-nomodel: codex")

        # Start record wins over older ledger events if both exist.
        self.write_events("impl-both", [{"ev": "start", "kind": "claude"}])
        self.write_start_record("impl-both", kind="pi", model="google-ai-ultra/gemini-4-neon")
        found_both = self.plan(path, implementer="impl-both")
        self.assertEqual((found_both.primary.kind, found_both.vendors.implementer), ("claude", "google"))

    def test_implementer_refusals(self) -> None:
        path = self.table(CANDIDATES)
        # Invalid lane name.
        for bad in ("../escape", "UPPER", "bad name"):
            with self.subTest(bad=bad):
                with self.assertRaises(self.errors.LaneError) as caught:
                    self.plan(path, implementer=bad)
                self.assertIn("is no lane name", str(caught.exception))
        # Missing start record and ledger.
        with self.assertRaises(self.errors.LaneError) as caught:
            self.plan(path, implementer="ghost-lane")
        self.assertIn("no start record or start event", str(caught.exception))
        self.assertIn("pass --implementer-vendor", str(caught.exception))
        # Ledger with non-start events only.
        self.write_events("no-start", [{"ev": "close"}])
        with self.assertRaises(self.errors.LaneError) as caught:
            self.plan(path, implementer="no-start")
        self.assertIn("no start record or start event", str(caught.exception))
        # Underivable vendor on the implementer's route.
        self.write_start_record("impl-unknown", kind="pi", model="openrouter/deepseek/v4")
        with self.assertRaises(self.errors.LaneError) as caught:
            self.plan(path, implementer="impl-unknown")
        self.assertIn("cannot tell the vendor of its route", str(caught.exception))

    def test_same_vendor_refused_unless_approved(self) -> None:
        path = self.table(ONLY_ANTHROPIC)
        with self.assertRaises(self.errors.LaneError) as caught:
            self.plan(path, implementer_vendor="anthropic")
        self.assertIn("every [[roles.test-author]] candidate", str(caught.exception))
        self.assertIn("is of the implementer's vendor", str(caught.exception))

        # Owner approval selects candidates[0] and flags SAME VENDOR in line and record.
        approved = self.plan(path, implementer_vendor="anthropic", same_vendor_approved=True)
        self.assertEqual((approved.primary.kind, approved.primary.effort), ("claude", "high"))
        self.assertTrue(approved.vendors.approved)
        line = approved.vendors.line("test-author", approved.primary)
        self.assertIn("SAME VENDOR, owner-approved (--same-vendor-approved): record the approval in the PR", line)
        self.assertEqual(
            approved.vendors.record(approved.primary),
            {
                "implementer": "anthropic",
                "author": "anthropic",
                "source": "--implementer-vendor",
                "same_vendor_approved": True,
            },
        )

        # When another vendor IS available, --same-vendor-approved still picks the other vendor and does not set the flag in record().
        other = self.plan(self.table(CANDIDATES), implementer_vendor="anthropic", same_vendor_approved=True)
        self.assertEqual(other.primary.vendor(), "google")
        self.assertNotIn("same_vendor_approved", other.vendors.record(other.primary))
        self.assertNotIn("SAME VENDOR", other.vendors.line("test-author", other.primary))

    def test_same_vendor_fallback_is_dropped_unless_approved(self) -> None:
        path = self.table(SAME_VENDOR_FALLBACK)
        # Candidate is google, fallback is anthropic; implementer is anthropic -> fallback dropped.
        found = self.plan(path, implementer_vendor="anthropic")
        self.assertEqual(found.primary.vendor(), "google")
        self.assertIsNone(found.fallback)
        self.assertEqual(found.mode, "off")
        self.assertIn("is of the implementer's vendor", found.off_reason)

        # --fallback refuses when the candidate's fallback was dropped.
        with self.assertRaises(self.errors.LaneError) as caught:
            self.plan(path, implementer_vendor="anthropic", fallback=True)
        self.assertIn("declares no [roles.test-author.fallback] for the candidate", str(caught.exception))
        self.assertIn("usable here", str(caught.exception))

        # With --same-vendor-approved, the same-vendor fallback is kept and usable.
        approved = self.plan(path, implementer_vendor="anthropic", same_vendor_approved=True)
        self.assertIsNotNone(approved.fallback)
        self.assertEqual((approved.fallback.kind, approved.mode), ("claude", "auto"))
        forced = self.plan(path, implementer_vendor="anthropic", same_vendor_approved=True, fallback=True)
        self.assertEqual(forced.mode, "forced")

    def test_flag_refusals_and_effort_pinning(self) -> None:
        path = self.table(WITH_WRITER)
        # Missing implementer/implementer-vendor.
        with self.assertRaises(self.errors.LaneError) as caught:
            self.plan(path)
        self.assertIn("--role test-author needs the implementer's vendor", str(caught.exception))

        # --kind and --model refused with --role test-author.
        for bad_flags in ({"kind": "claude"}, {"model": "claude-opus-5-5"}):
            with self.subTest(bad_flags=bad_flags):
                with self.assertRaises(self.errors.LaneError) as caught:
                    self.plan(path, implementer_vendor="google", **bad_flags)
                self.assertIn("picks its candidate by vendor: drop --kind and --model", str(caught.exception))

        # --effort pins the chosen candidate and disables automatic fallback.
        pinned = self.plan(path, implementer_vendor="anthropic", effort="medium")
        self.assertEqual((pinned.primary.kind, pinned.primary.effort, pinned.mode), ("pi", "medium", "off"))

        # Test-author flags refused without --role test-author.
        for role in (None, "writer"):
            for flag in ({"implementer": "impl-1"}, {"implementer_vendor": "anthropic"}, {"same_vendor_approved": True}):
                with self.subTest(role=role, flag=flag):
                    with self.assertRaises(self.errors.LaneError) as caught:
                        self.plan(path, role=role, **flag)
                    self.assertIn("--implementer, --implementer-vendor, --same-vendor-approved need --role test-author",
                                  str(caught.exception))

    def test_implementer_with_agy_display_format_model_derives_vendor(self) -> None:
        # carbon-a #6: an agy implementer lane recording a display-format model resolves its vendor.
        path = self.table(CANDIDATES)
        self.write_start_record("impl-agy", kind="agy", model="Gemini 4 Hydrogen (Medium)")
        try:
            found = self.plan(path, implementer="impl-agy")
        except self.errors.LaneError as error:
            self.fail(f"--implementer with agy display-format model should resolve vendor: {error}")
        self.assertEqual(found.vendors.implementer, "google")
        self.assertEqual(found.primary.kind, "claude")

    def test_implementer_role_takes_vendor_from_routing_table_and_fails_closed(self) -> None:
        # fable-a #1 + carbon-a #2: --implementer-role <role> resolves the vendor of that role's table entry.
        table_text = (
            '[roles.writer]\nkind = "claude"\nmodel = "claude-opus-5-5"\neffort = "high"\n\n'
            '[roles.ops]\nkind = "codex"\neffort = "medium"\n\n'
            + CANDIDATES
        )
        path = self.table(table_text)
        try:
            found_writer = self.plan(path, implementer_role="writer")
        except self.errors.LaneError as error:
            self.fail(f"--implementer-role writer should resolve [roles.writer] vendor: {error}")
        self.assertEqual(found_writer.vendors.implementer, "anthropic")
        self.assertEqual(found_writer.primary.vendor(), "google")
        self.assertEqual(found_writer.primary.kind, "pi")

        try:
            found_ops = self.plan(path, implementer_role="ops")
        except self.errors.LaneError as error:
            self.fail(f"--implementer-role ops should resolve [roles.ops] vendor: {error}")
        self.assertEqual(found_ops.vendors.implementer, "openai")
        self.assertEqual(found_ops.primary.vendor(), "google")

        # Fail closed when the named role is missing from the routing table.
        missing_ops = self.table(WITH_WRITER)
        with self.assertRaises(self.errors.LaneError):
            self.plan(missing_ops, implementer_role="ops")

        # Fail closed when the named role's route has an underivable vendor (agy without model, openrouter pi).
        for writer_route in ('[roles.writer]\nkind = "agy"\n\n',
                             '[roles.writer]\nkind = "pi"\nmodel = "openrouter/deepseek/v4"\n\n'):
            with self.subTest(writer_route=writer_route):
                bad_path = self.table(writer_route + CANDIDATES)
                with self.assertRaises(self.errors.LaneError):
                    self.plan(bad_path, implementer_role="writer")

        # Fail closed on candidate/unknown roles, non-test-author --role, or mutual exclusion with other --implementer*.
        for bad in (
            {"implementer_role": "test-author"},
            {"implementer_role": "bogus"},
            {"role": "writer", "implementer_role": "writer"},
            {"role": None, "implementer_role": "writer"},
            {"implementer_role": "writer", "implementer": "impl-1"},
            {"implementer_role": "writer", "implementer_vendor": "anthropic"},
        ):
            with self.subTest(bad=bad):
                with self.assertRaises(self.errors.LaneError):
                    self.plan(path, **bad)


class TestAuthorStartQuotaSuspendTests(LifecycleTestCase):
    """End-to-end start (VENDORS line, records, ledger, fallback), help text, quota and suspend/resume."""

    def setUp(self) -> None:
        super().setUp()
        (self.bin_dir / "pi").write_text(FAKE_PI)
        (self.bin_dir / "pi").chmod(0o755)
        self.table = self.routing(WITH_WRITER)

    def lane_record(self, name: str) -> dict:
        return json.loads((self.base / f"xdg/lane/{name}.lane").read_text())

    def events(self, name: str) -> list[dict]:
        return [json.loads(line) for line in (self.base / f"xdg/lane/{name}.events").read_text().splitlines()]

    def test_start_prints_vendors_and_records_vendors_and_model(self) -> None:
        result = self.run_tool("start", "tests-a", "--role", "test-author", "--implementer-vendor", "anthropic",
                               "--cwd", str(self.cwd), **self.table)
        self.assertEqual(result.returncode, 0, result.stderr)
        route_pos = result.stdout.index("role test-author:")
        vendors_line = "VENDORS: role test-author: implementer anthropic (--implementer-vendor) -> test-author google"
        self.assertIn(vendors_line, result.stdout)
        self.assertLess(route_pos, result.stdout.index(vendors_line))

        record = self.lane_record("tests-a")
        self.assertEqual(record["kind"], "pi")
        self.assertEqual(record["vendors"], {
            "implementer": "anthropic",
            "author": "google",
            "source": "--implementer-vendor",
        })
        [start_ev] = [row for row in self.events("tests-a") if row["ev"] == "start"]
        self.assertEqual(start_ev["model"], "google-ai-ultra/gemini-4-neon")
        self.assertEqual(start_ev["vendors"], record["vendors"])

    def test_openrouter_alt_vendor_routes_are_used_by_start(self) -> None:
        google = (
            '[[roles.test-author]]\nkind = "pi"\nmodel = "openrouter-alt/google/gemini-4-neon"\n'
            'effort = "high"\n'
        )
        accepted = self.run_tool(
            "start", "tests-openrouter-google", "--role", "test-author", "--implementer-vendor", "anthropic",
            "--cwd", str(self.cwd), **self.routing(google),
        )
        self.assertEqual(accepted.returncode, 0, accepted.stderr)
        self.assertIn("-> test-author google", accepted.stdout)
        self.assertEqual(self.lane_record("tests-openrouter-google")["model"], "openrouter-alt/google/gemini-4-neon")

        anthropic = (
            '[[roles.test-author]]\nkind = "pi"\nmodel = "openrouter-alt/anthropic/claude-opus-5.5"\n'
            'effort = "high"\n'
        )
        refused = self.run_tool(
            "start", "tests-openrouter-anthropic", "--role", "test-author", "--implementer-vendor", "anthropic",
            "--cwd", str(self.cwd), **self.routing(anthropic),
        )
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("every [[roles.test-author]] candidate", refused.stderr)
        self.assertIn("implementer's vendor anthropic", refused.stderr)
        self.assertFalse((self.base / "xdg/lane/tests-openrouter-anthropic.lane").exists())

    def test_closed_implementer_lane_supplies_vendor_via_ledger_start_event(self) -> None:
        impl = self.run_tool("start", "impl-x", "--role", "writer", "--cwd", str(self.cwd), **self.table)
        self.assertEqual(impl.returncode, 0, impl.stderr)
        [impl_start] = [row for row in self.events("impl-x") if row["ev"] == "start"]
        self.assertEqual(impl_start["model"], "claude-opus-5-5")
        closed = self.run_tool("close", "impl-x", **self.table)
        self.assertEqual(closed.returncode, 0, closed.stderr)
        self.assertFalse((self.base / "xdg/lane/impl-x.lane").exists())

        tests = self.run_tool("start", "tests-x", "--role", "test-author", "--implementer", "impl-x",
                              "--cwd", str(self.cwd), **self.table)
        self.assertEqual(tests.returncode, 0, tests.stderr)
        self.assertIn(
            "VENDORS: role test-author: implementer anthropic (lane impl-x: claude / claude-opus-5-5) -> "
            "test-author google",
            tests.stdout,
        )

    def test_fallback_prints_before_vendors_and_dropped_same_vendor_fallback_never_runs(self) -> None:
        switched = self.run_tool("start", "tests-fb", "--role", "test-author", "--implementer-vendor", "anthropic",
                                 "--cwd", str(self.cwd), FAKE_PI_LOGIN="not_ready", **self.table)
        self.assertEqual(switched.returncode, 0, switched.stderr)
        fb_pos = switched.stdout.index("FALLBACK: role test-author:")
        vendors_pos = switched.stdout.index("VENDORS: role test-author:")
        self.assertLess(fb_pos, vendors_pos)
        self.assertIn("-> test-author google", switched.stdout)
        self.assertEqual(self.lane_record("tests-fb")["kind"], "agy")

        # When the candidate's fallback is of the implementer's vendor, a login failure stops instead of switching.
        dropped = self.run_tool("start", "tests-drop", "--role", "test-author", "--implementer-vendor", "anthropic",
                                "--cwd", str(self.cwd), FAKE_PI_LOGIN="not_ready", **self.routing(SAME_VENDOR_FALLBACK))
        self.assertNotEqual(dropped.returncode, 0)
        self.assertNotIn("FALLBACK:", dropped.stdout)
        self.assertFalse((self.base / "xdg/lane/tests-drop.lane").exists())

    def test_failed_candidate_never_falls_through_to_next_candidate_and_same_vendor_cli(self) -> None:
        # Candidate 1 (google pi, no fallback) fails login; candidate 2 (openai codex) must NOT be tried.
        no_fb = (
            '[[roles.test-author]]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n\n'
            '[[roles.test-author]]\nkind = "codex"\neffort = "high"\n'
        )
        failed = self.run_tool("start", "tests-nofb", "--role", "test-author", "--implementer-vendor", "anthropic",
                               "--cwd", str(self.cwd), FAKE_PI_LOGIN="not_ready", **self.routing(no_fb))
        self.assertNotEqual(failed.returncode, 0)
        self.assertNotIn("codex", failed.stdout)
        self.assertFalse((self.base / "xdg/lane/tests-nofb.lane").exists())

        # End-to-end --same-vendor-approved prints SAME VENDOR and records same_vendor_approved=True.
        approved = self.run_tool("start", "tests-sv-cli", "--role", "test-author", "--implementer-vendor", "anthropic",
                                 "--same-vendor-approved", "--cwd", str(self.cwd), **self.routing(ONLY_ANTHROPIC))
        self.assertEqual(approved.returncode, 0, approved.stderr)
        self.assertIn("SAME VENDOR, owner-approved (--same-vendor-approved): record the approval in the PR",
                      approved.stdout)
        self.assertTrue(self.lane_record("tests-sv-cli")["vendors"]["same_vendor_approved"])

    def test_cli_mutual_exclusion_and_help_text(self) -> None:
        both = self.run_tool("start", "tests-m", "--role", "test-author", "--implementer", "impl-1",
                             "--implementer-vendor", "anthropic", "--cwd", str(self.cwd), **self.table)
        self.assertNotEqual(both.returncode, 0)
        self.assertIn("not allowed with argument", both.stderr)

        help_out = self.run_tool("start", "--help")
        self.assertEqual(help_out.returncode, 0, help_out.stderr)
        for token in ("test-author", "--implementer", "--implementer-vendor", "--same-vendor-approved", "VENDORS:"):
            self.assertIn(token, help_out.stdout)

    def test_quota_target_key_refuses_test_author_and_recovery_carries_vendor_flags(self) -> None:
        for action in ("mark", "clear"):
            with self.subTest(action=action):
                refused = self.run_tool("quota", action, "test-author", **self.table)
                self.assertEqual(refused.returncode, 1)
                self.assertIn("lists candidates", refused.stderr)
                self.assertIn("name the route key", refused.stderr)

        # Unit check on quota.declared_fallback and quota.on_failure recovery line with temporary state.
        with unittest.mock.patch.dict(os.environ, {
            "XDG_STATE_HOME": str(self.base / "xdg"),
            "XDG_CONFIG_HOME": self.table["XDG_CONFIG_HOME"],
        }):
            quota = lane_module("quota")
            self.assertIs(quota.declared_fallback("test-author", {"kind": "pi", "model": "google-ai-ultra/gemini-4-neon"}), True)
            self.assertIs(quota.declared_fallback("test-author", {"kind": "claude", "model": None}), False)
            self.assertIs(quota.declared_fallback("test-author", None), False)

            lanes = self.base / "xdg/lane"
            lanes.mkdir(parents=True, exist_ok=True)
            (lanes / "tests-q.lane").write_text(json.dumps({
                "pane_id": "block:01", "kind": "pi", "backend": "rex", "role": "test-author",
                "model": "google-ai-ultra/gemini-4-neon", "cwd": "/w/tree",
                "vendors": {"implementer": "anthropic", "author": "google", "source": "--implementer-vendor"},
            }))
            text, _ = quota.on_failure("tests-q", ALLOWANCE, "wait")
            self.assertIn("--role test-author --fallback --cwd /w/tree --implementer-vendor anthropic", text)
            self.assertNotIn("--same-vendor-approved", text)

            (lanes / "tests-sv.lane").write_text(json.dumps({
                "pane_id": "block:02", "kind": "pi", "backend": "rex", "role": "test-author",
                "model": "google-ai-ultra/gemini-4-neon", "cwd": "/w/tree",
                "vendors": {
                    "implementer": "google", "author": "google", "source": "--implementer-vendor",
                    "same_vendor_approved": True,
                },
            }))
            text_sv, _ = quota.on_failure("tests-sv", ALLOWANCE, "wait")
            self.assertIn("--implementer-vendor google --same-vendor-approved", text_sv)

    def test_suspend_preserves_vendors_for_resume(self) -> None:
        suspend = lane_module("suspend")
        self.assertIn("vendors", suspend.LANE_FIELDS)
        vendors = {"implementer": "anthropic", "author": "google", "source": "--implementer-vendor"}
        args = suspend.lane_args({
            "name": "tests-r", "kind": "pi", "cwd": "/w", "session": "s-1",
            "role": "test-author", "vendors": vendors,
        }, "herdr", "w1", None, False)
        self.assertEqual(args.vendor_pair, vendors)

    def test_quota_declared_fallback_and_recovery_respect_same_vendor_drop(self) -> None:
        # carbon-b F11: a test-author candidate whose fallback matches the implementer's vendor has no usable fallback.
        same_fb_env = self.routing(SAME_VENDOR_FALLBACK)
        with unittest.mock.patch.dict(os.environ, {
            "XDG_STATE_HOME": str(self.base / "xdg"),
            "XDG_CONFIG_HOME": same_fb_env["XDG_CONFIG_HOME"],
        }):
            quota = lane_module("quota")
            dropped_record = {
                "pane_id": "block:10", "kind": "pi", "backend": "rex", "role": "test-author",
                "model": "google-ai-ultra/gemini-4-neon", "cwd": "/w/tree",
                "vendors": {"implementer": "anthropic", "author": "google", "source": "--implementer-vendor"},
            }
            self.assertIs(quota.declared_fallback("test-author", dropped_record), False)
            lanes = self.base / "xdg/lane"
            lanes.mkdir(parents=True, exist_ok=True)
            (lanes / "tests-same-fb.lane").write_text(json.dumps(dropped_record))
            text, _ = quota.on_failure("tests-same-fb", ALLOWANCE, "wait")
            self.assertNotIn("--fallback", text, f"recovery must not suggest a dropped same-vendor fallback: {text}")

            # With same_vendor_approved=True, the fallback stays usable.
            approved_record = {
                **dropped_record,
                "vendors": {
                    "implementer": "anthropic", "author": "google", "source": "--implementer-vendor",
                    "same_vendor_approved": True,
                },
            }
            self.assertIs(quota.declared_fallback("test-author", approved_record), True)
            (lanes / "tests-same-fb-ok.lane").write_text(json.dumps(approved_record))
            text_ok, _ = quota.on_failure("tests-same-fb-ok", ALLOWANCE, "wait")
            self.assertIn("--fallback", text_ok)
            self.assertIn("--same-vendor-approved", text_ok)

            # When implementer is openai, fallback claude (anthropic) is another vendor -> usable.
            other_impl = {
                **dropped_record,
                "vendors": {"implementer": "openai", "author": "google", "source": "--implementer-vendor"},
            }
            self.assertIs(quota.declared_fallback("test-author", other_impl), True)

    def test_quota_recovery_preserves_wt_branch(self) -> None:
        # carbon-b F11: quota.recovery must preserve --wt-branch when the failed lane record carries a branch.
        with unittest.mock.patch.dict(os.environ, {
            "XDG_STATE_HOME": str(self.base / "xdg"),
            "XDG_CONFIG_HOME": self.table["XDG_CONFIG_HOME"],
        }):
            quota = lane_module("quota")
            lanes = self.base / "xdg/lane"
            lanes.mkdir(parents=True, exist_ok=True)
            (lanes / "tests-branch.lane").write_text(json.dumps({
                "pane_id": "block:11", "kind": "pi", "backend": "rex", "role": "test-author",
                "model": "google-ai-ultra/gemini-4-neon", "cwd": "/w/wt-feat-x", "branch": "feat/x",
                "vendors": {"implementer": "anthropic", "author": "google", "source": "--implementer-vendor"},
            }))
            text, _ = quota.on_failure("tests-branch", ALLOWANCE, "wait")
            self.assertIn("--wt-branch feat/x", text)

    def test_cli_implementer_role_starts_before_implementer(self) -> None:
        # fable-a #1 + carbon-a #2: test-first start uses --implementer-role <role> before any implementer exists.
        help_out = self.run_tool("start", "--help")
        self.assertEqual(help_out.returncode, 0, help_out.stderr)
        self.assertIn("--implementer-role", help_out.stdout)

        started = self.run_tool(
            "start", "tests-role", "--role", "test-author", "--implementer-role", "writer",
            "--cwd", str(self.cwd), **self.table,
        )
        self.assertEqual(started.returncode, 0, started.stderr)
        self.assertIn("VENDORS: role test-author: implementer anthropic", started.stdout)
        self.assertIn("-> test-author google", started.stdout)
        record = self.lane_record("tests-role")
        self.assertEqual(record["vendors"]["implementer"], "anthropic")
        self.assertEqual(record["vendors"]["author"], "google")

        # Mutually exclusive with --implementer-vendor on the CLI.
        both = self.run_tool(
            "start", "tests-role-x", "--role", "test-author", "--implementer-role", "writer",
            "--implementer-vendor", "anthropic", "--cwd", str(self.cwd), **self.table,
        )
        self.assertNotEqual(both.returncode, 0)

    def test_wt_branch_refuses_implementer_matching_test_author_vendor_unless_approved(self) -> None:
        # fable-a #1 + carbon-a #2: starting a lane with --wt-branch on a branch whose recorded test-author start
        # has vendors.author equal to the new lane's vendor must be refused unless --same-vendor-approved.
        (self.bin_dir / "wt").write_text(FAKE_WT)
        (self.bin_dir / "wt").chmod(0o755)
        repo = git_repo(self.base / "repo-tf", None)
        writer_with_google_fb = (
            '[roles.writer]\nkind = "claude"\nmodel = "claude-opus-5-5"\neffort = "high"\n'
            '[roles.writer.fallback]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n\n'
            + CANDIDATES
        )
        env = {**self.routing(writer_with_google_fb), "FAKE_WT_DIR": str(self.base)}

        # 1. Start test-author on --wt-branch feat/tf (picks google), then close it (one writer at a time).
        ta = self.run_tool(
            "start", "tests-tf", "--role", "test-author", "--implementer-vendor", "anthropic",
            "--wt-branch", "feat/tf", "--cwd", str(repo), **env,
        )
        self.assertEqual(ta.returncode, 0, ta.stderr)
        self.assertEqual(self.lane_record("tests-tf")["vendors"]["author"], "google")
        self.assertEqual(self.lane_record("tests-tf")["branch"], "feat/tf")
        closed = self.run_tool("close", "tests-tf", **env)
        self.assertEqual(closed.returncode, 0, closed.stderr)

        # 2. Explicit same-vendor implementer (google agy) on --wt-branch feat/tf is refused.
        refused_explicit = self.run_tool(
            "start", "impl-same", "--kind", "agy", "--model", "gemini-4-neon-high",
            "--wt-branch", "feat/tf", "--cwd", str(repo), **env,
        )
        self.assertNotEqual(refused_explicit.returncode, 0,
                            f"expected same-vendor refusal, stdout={refused_explicit.stdout!r}")
        self.assertFalse((self.base / "xdg/lane/impl-same.lane").exists())

        # 3. Writer whose fallback resolves to google on --wt-branch feat/tf is also refused.
        refused_fb = self.run_tool(
            "start", "impl-fb-same", "--role", "writer", "--wt-branch", "feat/tf",
            "--cwd", str(repo), FAKE_LOGIN="false", **env,
        )
        self.assertNotEqual(refused_fb.returncode, 0,
                            f"expected same-vendor fallback refusal, stdout={refused_fb.stdout!r}")
        self.assertFalse((self.base / "xdg/lane/impl-fb-same.lane").exists())

        # 4. Different branch is unaffected.
        other_branch = self.run_tool(
            "start", "impl-other-br", "--kind", "agy", "--model", "gemini-4-neon-high",
            "--wt-branch", "feat/other", "--cwd", str(repo), **env,
        )
        self.assertEqual(other_branch.returncode, 0, other_branch.stderr)
        self.assertEqual(self.run_tool("close", "impl-other-br", **env).returncode, 0)

        # 5. Different vendor (anthropic claude) on --wt-branch feat/tf succeeds.
        diff_vendor = self.run_tool(
            "start", "impl-ok", "--role", "writer", "--wt-branch", "feat/tf", "--cwd", str(repo), **env,
        )
        self.assertEqual(diff_vendor.returncode, 0, diff_vendor.stderr)
        self.assertEqual(self.run_tool("close", "impl-ok", **env).returncode, 0)

        # 6. Same vendor with --same-vendor-approved on --wt-branch feat/tf succeeds.
        approved = self.run_tool(
            "start", "impl-approved", "--kind", "agy", "--model", "gemini-4-neon-high",
            "--wt-branch", "feat/tf", "--same-vendor-approved", "--cwd", str(repo), **env,
        )
        self.assertEqual(approved.returncode, 0, approved.stderr)


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
