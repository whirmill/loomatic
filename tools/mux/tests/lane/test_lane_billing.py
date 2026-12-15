#!/usr/bin/env python3
"""lane start's billing settings (issue #160): the routing table's [billing] (`metered`, `max_effort`,
[[billing.listed]]) and the one validator every attempted route passes before its login check."""
from __future__ import annotations

import json
import subprocess
import sys
import tomllib
import unittest
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
import test_lane_machines as machines  # noqa: E402
from test_lane_core import LifecycleTestCase, ROOT, no_auto_prune  # noqa: E402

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
        self.assertFalse((Path(self.tmp.name) / f"xdg/lane/{lane}.lane").exists())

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
        record = json.loads((Path(self.tmp.name) / "xdg/lane/rev-a.lane").read_text())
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

    def test_a_declared_fallback_passes_the_same_validator(self) -> None:
        # A subscription Pi fallback whose thinking suffix is above max_effort: the table accepts it (its
        # provider is a subscription), the validator refuses the route when --fallback takes it.
        text = ('[roles.review]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n[roles.review.fallback]\n'
                'kind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon:xhigh"\n')
        self.refused(self.start("lane-z", "--role", "review", "--fallback", text=text),
                     "pi thinking suffix xhigh is above max_effort high")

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


class BillingMachineTests(unittest.TestCase):
    """A metered route on --machine is refused before the remote login (remote forwarding comes later)."""

    setUp = machines.MachineLaneTests.setUp
    tearDown = machines.MachineLaneTests.tearDown
    run_tool = machines.MachineLaneTests.run_tool
    lines = machines.MachineLaneTests.lines

    def test_a_remote_metered_start_is_refused_before_the_remote_login(self) -> None:
        config = self.base / "config"
        (config / "mux").mkdir(parents=True)
        (config / "mux/routing.toml").write_text(table("allow", LISTED))
        for flags in (["--kind", "pi", "--model", "zai/glm-5.3-flash"], ["--role", "review"]):
            with self.subTest(flags=flags):
                result = self.run_tool("start", "fix-x", *flags, "--cwd", str(self.worktree), "--machine", "box2",
                                       XDG_CONFIG_HOME=str(config))
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn("is refused with --machine box2: a metered route starts only on this machine",
                              result.stderr)
                self.assertEqual([line for line in self.lines() if "lane remote" in line], [])
                self.assertFalse((self.state / "lane/fix-x.lane").exists())


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
