#!/usr/bin/env python3
"""lane start's billing settings (issue #160): the routing table's [billing] (`metered`, `max_effort`,
[[billing.listed]]) and the one validator every attempted route passes before its login check."""
from __future__ import annotations

import argparse
import contextlib
import io
import json
import subprocess
import sys
import tomllib
import unittest
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_core import LifecycleTestCase, ROOT, lane_module, no_auto_prune  # noqa: E402

# A metered review route (an aggregator: billed per use) and a subscription ops route on Pi.
LISTED = """
[[billing.listed]]
role = "review"
provider = "openrouter-alt"
model = "vendor/model-a"
"""
ROUTES = """[roles.review]
kind = "pi"
model = "openrouter-alt/vendor/model-a"
effort = "high"

[roles.ops]
kind = "pi"
model = "openai-codex/gpt-6.1-sol"
effort = "medium"

[roles.writer]
kind = "claude"
effort = "high"
"""


def table(metered: str | None = None, extra: str = "", routes: str = ROUTES) -> str:
    billing = f'[billing]\nmetered = "{metered}"\n' if metered else ""
    return billing + extra + "\n" + routes


class BillingStartTests(LifecycleTestCase):
    """metered = deny | listed | allow, the listed review route, max_effort: refusals create nothing."""

    def refused(self, result: subprocess.CompletedProcess[str], words: str, lane: str = "lane-z") -> None:
        """Refused before any login check, pane or record."""
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn(words, result.stderr)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertNotIn("pi auth check", self.calls.read_text() if self.calls.exists() else "")
        self.assertFalse((Path(self.tmp.name) / f"xdg/lane/{lane}/.meta/lane.json").exists())

    def start(self, name: str, *flags: str, text: str | None = None) -> subprocess.CompletedProcess[str]:
        """One start, its calls alone in the call log."""
        self.calls.unlink(missing_ok=True)
        return self.run_tool("start", name, *flags, "--cwd", str(self.cwd), "--share-cwd", FAKE_BUDGET="50",
                             **self.routing(text))

    def test_each_metered_mode_on_an_approved_and_an_unapproved_route(self) -> None:
        # Three routes per mode: a subscription Pi provider (never metered), the listed review route and an
        # unlisted metered one (an explicit start on another provider).
        subscription = ("--role", "ops")
        listed = ("--role", "review")
        unlisted = ("--kind", "pi", "--model", "zai/glm-5.3-flash", "--effort", "high")
        expected = {"deny": (True, False, False), "listed": (True, True, False), "allow": (True, True, True)}
        for mode, outcomes in expected.items():
            for flags, allowed in zip((subscription, listed, unlisted), outcomes):
                with self.subTest(mode=mode, flags=flags):
                    name = f"lane-{mode}-{len(flags)}-{flags[1][:3]}"
                    result = self.start(name, *flags, text=table(mode, LISTED))
                    if allowed:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("pi auth check", self.calls.read_text())
                        if flags is not subscription:
                            self.assertIn(f'allowed (metered = "{mode}"', result.stdout)
                        else:
                            self.assertNotIn("billing:", result.stdout)
                    else:
                        self.refused(result, f'is refused: metered = "{mode}"', lane=name)
        # No table at all: the default is deny.
        self.refused(self.start("lane-z", *unlisted, text=None), 'metered = "deny" (the default billing settings')

    def test_the_listed_review_route_passes_and_its_variants_are_refused(self) -> None:
        listed = table("listed", LISTED, ROUTES + '\n[roles.coordinator]\nkind = "pi"\n'
                                                  'model = "openrouter-alt/vendor/model-a"\n')
        result = self.start("rev-a", "--role", "review", text=listed)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("pi auth check --model openrouter-alt/vendor/model-a --json --no-refresh", self.calls.read_text())
        record = json.loads((Path(self.tmp.name) / "xdg/lane/rev-a/.meta/lane.json").read_text())
        self.assertEqual((record["kind"], record["model"], record["role"]),
                         ("pi", "openrouter-alt/vendor/model-a", "review"))
        cases = (
            # The same provider and model under another role.
            (["--role", "coordinator"], "no [[billing.listed]] has role coordinator"),
            # Another model of the same provider.
            (["--role", "review", "--model", "openrouter-alt/vendor/model-b"], "explicit --model override"),
            # An explicit override of the listed route, even naming its own model or only its effort.
            (["--role", "review", "--model", "openrouter-alt/vendor/model-a"], "explicit --model override"),
            (["--role", "review", "--effort", "medium"], "explicit --effort override"),
            # The same route without --role.
            (["--kind", "pi", "--model", "openrouter-alt/vendor/model-a"], "started without --role"),
            # A resumed session on the listed route.
            (["--role", "review", "--resume", "s-1"], "--resume is never a listed route"),
        )
        for flags, words in cases:
            with self.subTest(flags=flags):
                self.refused(self.start("lane-z", *flags, text=listed), words)

    def test_max_effort_defaults_to_high_and_a_raised_value_allows_more(self) -> None:
        for flags, words in (
                (["--kind", "claude", "--effort", "xhigh"], "effort xhigh is above max_effort high"),
                (["--kind", "codex", "--effort", "max"], "effort max is above max_effort high"),
                (["--kind", "pi", "--model", "openai-codex/gpt-6.1-sol:xhigh"],
                 "pi thinking suffix xhigh is above max_effort high"),
                (["--kind", "pi", "--model", "openai-codex/gpt-6.1-sol", "--effort", "xhigh"],
                 "effort xhigh is above max_effort high"),
                (["--kind", "claude", "--effort", "ultra"], "unknown effort ultra")):
            with self.subTest(flags=flags):
                # No table: the default; a table without [billing]: the same default.
                self.refused(self.start("lane-z", *flags, text=None), words)
                self.refused(self.start("lane-z", *flags, text=ROUTES), words)
        raised = '[billing]\nmax_effort = "xhigh"\n' + ROUTES + '\n[roles.coordinator]\nkind = "claude"\neffort = "xhigh"\n'
        for name, flags in (("lane-x", ["--kind", "claude", "--effort", "xhigh"]),
                            ("lane-y", ["--kind", "pi", "--model", "openai-codex/gpt-6.1-sol:xhigh"]),
                            ("lane-c", ["--role", "coordinator"])):
            with self.subTest(raised=flags):
                result = self.start(name, *flags, text=raised)
                self.assertEqual(result.returncode, 0, result.stderr)
        self.refused(self.start("lane-z", "--kind", "claude", "--effort", "max", text=raised),
                     "effort max is above max_effort xhigh")
        # A table route above max_effort refuses the table (here the default high).
        self.refused(self.start("lane-z", "--role", "writer",
                                text='[roles.writer]\nkind = "claude"\neffort = "xhigh"\n'),
                     "effort xhigh is refused: above max_effort high")

    def test_an_ambiguous_or_unresolvable_pi_route_is_always_refused(self) -> None:
        for flags, words in ((["--kind", "pi"], "--model must be <provider>/<model>"),
                             (["--kind", "pi", "--model", "glm-5.3-flash"], "--model must be <provider>/<model>"),
                             (["--kind", "pi", "--resume", "s-1"], "an unresolvable resumed route is refused")):
            with self.subTest(flags=flags):
                self.refused(self.start("lane-z", *flags, text=table("allow")), words)

    def test_a_chain_entry_passes_the_same_validator(self) -> None:
        # A subscription Pi entry 2 whose thinking suffix is above max_effort: the table accepts it (its provider is
        # a subscription), the validator refuses the route when --route 2 takes it, and when the walk reaches it
        # (fail closed: never skipped). The deprecated single fallback is read as the same entry 2.
        chain = ('[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n[[roles.review.routes]]\n'
                 'kind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon:xhigh"\n')
        legacy = ('[roles.review]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n[roles.review.fallback]\n'
                  'kind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon:xhigh"\n')
        for text in (chain, legacy):
            with self.subTest(text=text):
                self.refused(self.start("lane-z", "--role", "review", "--route", "2", text=text),
                             "pi thinking suffix xhigh is above max_effort high")
        marked = self.run_tool("quota", "mark", "agy/gemini-4-neon-high", "--hours", "1", **self.routing(chain))
        self.assertEqual(marked.returncode, 0, marked.stderr)
        self.refused(self.start("lane-z", "--role", "review", text=chain),
                     "pi thinking suffix xhigh is above max_effort high")

    def chain(self, mode: str, *entries: str, listed: str = LISTED) -> str:
        """A table whose review role is a chain of `entries` (kind/model pairs), the ops route beside it."""
        routes = "".join(f'[[roles.review.routes]]\nkind = "{kind}"\nmodel = "{model}"\n\n'
                         for kind, _, model in (entry.partition(" ") for entry in entries))
        return (f'[billing]\nmetered = "{mode}"\n' + listed + "\n" + routes
                + '[roles.ops]\nkind = "pi"\nmodel = "openai-codex/gpt-6.1-sol"\neffort = "medium"\n')

    def test_a_listed_metered_entry_is_taken_by_the_walk_and_reported_with_its_billing(self) -> None:
        # #221: a metered route may be a fallback entry once listed; the walk takes it by itself when the entries
        # before it are skipped, and says so on one FALLBACK: line followed by its billing: line.
        text = self.chain("listed", "agy gemini-4-neon-high", "pi openrouter-alt/vendor/model-a")
        marked = self.run_tool("quota", "mark", "review", "--hours", "1", **self.routing(text))
        self.assertEqual(marked.returncode, 0, marked.stderr)
        result = self.start("rev-m", "--role", "review", text=text)
        self.assertEqual(result.returncode, 0, result.stderr)
        lines = result.stdout.splitlines()
        [at] = [number for number, line in enumerate(lines) if line.startswith("FALLBACK:")]
        self.assertIn("FALLBACK: role review: agy / gemini-4-neon-high -> route 2/2 pi / "
                      "openrouter-alt/vendor/model-a: skipped agy / gemini-4-neon-high (quota marker "
                      "agy/gemini-4-neon-high until", lines[at])
        self.assertTrue(lines[at + 1].startswith("billing: metered route pi openrouter-alt/vendor/model-a "), lines)
        self.assertIn('allowed (metered = "listed"', lines[at + 1])
        self.assertTrue(lines[at + 2].startswith("role review route 2/2: pi / openrouter-alt/vendor/model-a"), lines)
        record = json.loads((Path(self.tmp.name) / "xdg/lane/rev-m/.meta/lane.json").read_text())
        self.assertEqual((record["kind"], record["model"]), ("pi", "openrouter-alt/vendor/model-a"))
        self.assertEqual((record["route"]["index"], record["route"]["of"]), (2, 2))
        self.assertEqual([item["route"] for item in record["route"]["skipped"]],
                         [{"kind": "agy", "model": "gemini-4-neon-high"}])

    def test_an_unlisted_metered_fallback_entry_refuses_the_table_in_every_mode(self) -> None:
        # #221: the listing is the consent for a route a start takes by itself, whatever `metered` says; the table
        # is refused when it loads, so even another role's start stops. The deprecated single fallback too: no
        # longer refused for its provider (PI_SUBSCRIPTIONS' ban is gone), only when unlisted.
        words = ("needs a [[billing.listed]] with role review, provider openrouter, model vendor/model-b")
        legacy = ('[roles.review]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n[roles.review.fallback]\n'
                  'kind = "pi"\nmodel = "openrouter/vendor/model-b"\n')
        for mode in ("deny", "listed", "allow"):
            for text in (self.chain(mode, "agy gemini-4-neon-high", "pi openrouter/vendor/model-b"),
                         self.chain(mode, "agy gemini-4-neon-high", "pi openrouter-alt/vendor/model-a",
                                    "pi openrouter/vendor/model-b"),
                         f'[billing]\nmetered = "{mode}"\n' + LISTED + "\n" + legacy):
                with self.subTest(mode=mode, text=text):
                    self.refused(self.start("lane-z", "--role", "ops", text=text), words)
        # Listed, the same routes load: the legacy fallback included (a warning names its deprecation).
        listed = LISTED + LISTED.replace("openrouter-alt", "openrouter").replace("model-a", "model-b")
        for text in (self.chain("listed", "agy gemini-4-neon-high", "pi openrouter/vendor/model-b", listed=listed),
                     '[billing]\nmetered = "listed"\n' + listed + "\n" + legacy
                     + '[roles.ops]\nkind = "pi"\nmodel = "openai-codex/gpt-6.1-sol"\n'):
            with self.subTest(listed=text):
                result = self.start("lane-ok", "--role", "ops", text=text)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.run_tool("close", "lane-ok", "--force")
        self.assertIn("[roles.review.fallback] is deprecated", result.stderr)

    def test_deny_still_stops_a_walk_that_reaches_a_listed_metered_entry(self) -> None:
        # metered = "deny" stays the kill switch: the listed entry loads, other roles start, and a walk that reaches
        # it stops with the refusal (fail closed), never skipping to the subscription entry after it.
        text = self.chain("deny", "agy gemini-4-neon-high", "pi openrouter-alt/vendor/model-a",
                          "pi openai-codex/gpt-6.1-sol")
        ops = self.start("lane-o", "--role", "ops", text=text)
        self.assertEqual(ops.returncode, 0, ops.stderr)
        self.assertEqual(self.run_tool("quota", "mark", "review", "--hours", "1", **self.routing(text)).returncode, 0)
        result = self.start("lane-z", "--role", "review", text=text)
        self.refused(result, 'metered route pi openrouter-alt/vendor/model-a (provider openrouter-alt is no '
                             'subscription: billed per use) is refused: metered = "deny"')
        self.assertIn("role review: skipped agy / gemini-4-neon-high (quota marker", result.stderr)
        self.assertNotIn("FALLBACK", result.stdout)

    def test_no_marker_state_reaches_an_unlisted_metered_route(self) -> None:
        # Principle 7, as a property: over every order of a chain of two subscriptions, a listed and an unlisted
        # metered route, and every set of marked entries, a start either is refused (the table, or billing when
        # the walk reaches the unlisted route as entry 1) or takes a route that is never the unlisted one.
        import itertools
        import unittest.mock
        routing = lane_module("routing")
        starting = sys.modules.get("mux_lane.starting") or __import__("mux_lane.starting").starting
        errors = sys.modules["mux_lane.errors"]
        routes = {"sub-a": ("agy", "gemini-4-neon-high"), "sub-b": ("pi", "openai-codex/gpt-6.1-sol"),
                  "listed": ("pi", "openrouter-alt/vendor/model-a"), "unlisted": ("pi", "openrouter/vendor/model-b")}
        table = Path(self.tmp.name) / "property.toml"
        outcomes = {"table": 0, "billing": 0, "taken": 0, "skipped": 0}
        for order in itertools.permutations(routes):
            table.write_text(self.chain("listed", *(" ".join(routes[name]) for name in order)))
            for marked in itertools.chain.from_iterable(itertools.combinations(order, n) for n in range(5)):
                with self.subTest(order=order, marked=marked):
                    args = argparse.Namespace(role="review", kind=None, model=None, effort=None, route=None,
                                              no_fallback=False, resume=None, cwd=str(self.cwd))
                    try:
                        args.route_plan = routing.plan(args, table)
                    except errors.LaneError as error:
                        self.assertIn("needs a [[billing.listed]]", str(error))
                        self.assertNotEqual(order[0], "unlisted")
                        outcomes["table"] += 1
                        continue
                    held = {routes[name] for name in marked}
                    active = (lambda kind, model, now=None: {"key": f"{kind}/{model}", "until": None}
                              if (kind, model) in held else None)

                    def check(args: argparse.Namespace) -> dict:
                        return {"login": "ok", "cwd": args.cwd, "billing": routing.check_billing(args)}

                    with unittest.mock.patch.object(starting.quota, "active", active), \
                            contextlib.redirect_stdout(io.StringIO()):
                        try:
                            starting.routed_check(args, check=check)
                        except errors.LaneError as error:
                            words = "is refused" if "metered" in str(error) else "every route of its chain is skipped"
                            self.assertIn(words, str(error))
                            outcomes["billing" if words == "is refused" else "skipped"] += 1
                            continue
                    self.assertNotEqual((args.kind, args.model), routes["unlisted"])
                    outcomes["taken"] += 1
        self.assertTrue(all(outcomes.values()), outcomes)  # every branch ran

    def test_a_bad_billing_table_is_refused(self) -> None:
        for extra, words in (
                ('[billing]\nmetered = "maybe"\n', "metered must be one of deny, listed, allow"),
                ('[billing]\nmetered = "allow"\ncap = 3\n', "[billing]: unknown key(s) cap"),
                ('[billing]\nmax_effort = "huge"\n', "max_effort must be one of"),
                ('[[billing.listed]]\nrole = "review"\nprovider = "openrouter-alt"\n',
                 "each [[billing.listed]] has exactly role, provider and model"),
                ('[[billing.listed]]\nrole = "lead"\nprovider = "p"\nmodel = "m"\n', "listed role lead is unknown"),
                ('billing = "allow"\n', "[billing] must be a table")):
            with self.subTest(extra=extra):
                self.refused(self.start("lane-z", "--role", "ops", text=extra + ROUTES), words)

    def test_the_example_table_ships_the_prudent_defaults(self) -> None:
        data = tomllib.loads((ROOT / "tools/mux/routing.example.toml").read_text())
        self.assertEqual(data.get("billing"), {"metered": "deny", "max_effort": "high"})


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
