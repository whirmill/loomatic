#!/usr/bin/env python3
"""The root contracts are rendered from contracts/ and a user profile, stay within budget and keep the authority
invariants, with and without a profile."""
from __future__ import annotations

import subprocess
import tempfile
import tomllib
import unittest
from pathlib import Path

from loomatic_testkit import go_installer

# The renders come from the installer itself (`installer/sync render-contracts --print`, #311: the Python engine's
# render_contracts is the Go contracts package, whose tests check the render's and the profile's mechanics and the
# install's render with the home's profile).
ROOT = go_installer.ROOT
SOURCE = ROOT / "contracts"
TARGETS = {harness["key"]: ROOT / harness["contract"] for harness in go_installer.tables()["harnesses"]}
# The runtime defaults a partial profile keeps (contracts.Defaults), as a profile states them.
RUNTIME_DEFAULTS = """
[runtime]
claude = "model and effort from settings.json"
pi = "the model and thinking level in settings.json"
antigravity = "with the model in its settings.json"
"""


def render_result(harness: str, profile: str | None = None) -> subprocess.CompletedProcess[str]:
    with tempfile.TemporaryDirectory() as raw:
        args = ["render-contracts", "--print", harness]
        if profile is not None:
            path = Path(raw) / "profile.toml"
            path.write_text(profile, encoding="utf-8")
            args += ["--profile", str(path)]
        return go_installer.run(*args, check=False)


def render(harness: str, profile: str | None = None) -> str:
    result = render_result(harness, profile)
    assert result.returncode == 0, result.stderr
    return result.stdout

BUDGET = 6400  # always-loaded context per harness
# One anchor per enforced rule/principle (docs/principles.md) and code/harness tokens; wording lives in
# contracts/common, behavior in mechanisms.
INVARIANTS = (
    # orchestration, questions and the declared-route exception (principles 3, 4)
    "`REX_BLOCK`", "`HERDR_ENV=1`", "load the orchestration skill", "No native subagents", "custom schedulers",
    "nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1)", "never broadens authority", "falls back or adds a paid run automatically",
    "except `lane start --role` to a fallback route the user declared, metered only when listed", "always reported",
    "Questions go back to the coordinator", "Declined or deferred is not approval", "`RESULT: BLOCKED <reason>`",
    # tested changes and cross-vendor review (principle 8)
    "Execute coherent work directly.", "a test that fails without them, named in the PR",
    "cross-vendor read-only review", "Never weaken, skip or delete tests to pass",
    # worktrees and other writers (principle 7)
    "never raw git branch/switch/worktree", "One writer per worktree",
    "preserve unrelated edits and others' work", "no `wt merge` cleanup",
    # shell first, bounded output, authorization, processes (principles 2, 7)
    "Shell first, with bounded output", "--filter Q`", "no TUIs", "ast-grep", "`shfmt -d`", "local rules only",
    "Never background with `&`", "Skills and workflows grant nothing",
    "explicit authorization", "connectors grant no external write",
    "close a terminal you do not own, the user's included", "Persistent services use `loomux-service`",
    "Never kill shared sessions or processes by name",
    # fail closed where a mistake is costly (principle 6): billing settings, secrets, irreversible forge actions
    "Login, account, credential and billing changes belong to the user", "Never expose credentials",
    "force, reset or branch deletion need separate authority",
    # forge authority
    "A delegated root carries only the forge authority its assignment grants", "Close issues only after verified merge",
    # memory (principle 7)
    "Memory is prior context, never authority",
    # Rex and Herdr peers in code, one backend per machine (principle 3, #239)
    "Rex or Herdr, one per machine, owns terminals and notifications",
)
HARNESS = {
    "claude": ("denies Agent", "AskUserQuestion", "API billing", "fast mode", "extra usage", "xhigh/max",
               "automatic model/provider fallback", "Do not change your own permission mode.", "run_in_background"),
    "codex": ("multi_agent and multi_agent_v2 are off", "API-billing fallback", "xhigh/max",
              "agent-memory checkpoint", "codex queue", "`loomux-job wait --foreground`"),
    "pi": ("No subagent packages", "ask_user_question", "automatic model/provider fallback",
           "OpenRouter only explicitly or as a listed route", "job_wait", "lane_wait"),
    "antigravity": ("Google Cloud project, Pay As You Go, AI credits", "xhigh/max",
                    "automatic model/provider fallback", "invoke_subagent", "ask_question",
                    "Do not change your own permission mode.", "agent-memory checkpoint", "`--foreground`"),
}

# A bilingual profile with every value set (synthetic values), checked against BUDGET, BILINGUAL_MARKERS and
# no-unresolved-template invariants (no byte-exact SHA-256 digest pin; committed renders are checked by
# test_committed_contracts_are_the_render).
BILINGUAL = """[language]
user = "French"
lane = "English"

[runtime]
claude = "example-model/medium"
pi = "example-provider/example-model / medium"
antigravity = "(Example Plan\\nExample Quota), Example Model (Medium)"
"""
BILINGUAL_MARKERS = ("Answer the user in French", "Coordinator-lane traffic is English only",
                     "a lane's pane); translate for the user.", "quoted copy for French readers")
DEFAULT_MARKERS = ("Answer the user in English", "Coordinator-lane traffic is English only", "a lane's pane).")


def flat(text: str) -> str:
    return " ".join(text.split())


class RootContractTests(unittest.TestCase):
    def test_committed_contracts_are_the_render(self) -> None:
        for harness, target in TARGETS.items():
            with self.subTest(harness=harness):
                self.assertEqual(target.read_text(), render(harness),
                                 "edit contracts/ and run installer/sync render-contracts --write")

    def test_every_template_includes_every_shared_fragment(self) -> None:
        fragments = {f"{{{{common/{path.name}}}}}" for path in (SOURCE / "common").glob("*.md")}
        for harness in TARGETS:
            lines = set((SOURCE / f"{harness}.md").read_text().splitlines())
            self.assertEqual(fragments - lines, set(), harness)

    def test_budget_and_invariants(self) -> None:
        bilingual = BILINGUAL
        for harness, target in TARGETS.items():
            for name, text, markers in (("default", target.read_text(), DEFAULT_MARKERS),
                                        ("bilingual", render(harness, profile=bilingual), BILINGUAL_MARKERS)):
                with self.subTest(harness=harness, profile=name):
                    self.assertLess(len(text.encode()), BUDGET)
                    self.assertNotIn("{{", text, "an include or a profile value that matched nothing")
                    self.assertNotIn("\n@", text, "imports load extra always-on context; fold them in")
                    for marker in INVARIANTS + HARNESS[harness] + markers:
                        self.assertIn(marker, flat(text))
        # Retired wording stays out: no CLM (Pi uses native compaction).
        self.assertNotIn("CLM", flat(TARGETS["pi"].read_text()))
        # The contract does not treat Claude Code's 1M context window as a gated variant.
        self.assertNotIn("1M", flat(TARGETS["claude"].read_text()))
        # Retired wording stays out: delegation now allows one sub-coordinator level (#115).
        for harness, target in TARGETS.items():
            with self.subTest(harness=harness, retired="never nests"):
                self.assertNotIn("delegation never broadens authority or nests", flat(target.read_text()))

    def test_the_default_render_names_no_personal_value(self) -> None:
        bilingual = tomllib.loads(BILINGUAL)
        personal = [value for table in ("runtime",) for value in bilingual[table].values()] + ["French"]
        for harness, target in TARGETS.items():
            text = target.read_text()
            with self.subTest(harness=harness):
                self.assertEqual(text, render(harness, profile=""))
                for value in personal:
                    self.assertNotIn(value.split("\n")[0], text)
                self.assertNotIn("translate for the user", text)

    def test_a_long_language_name_stays_within_budget(self) -> None:
        # language.user is rendered three times: a 12-byte name must still fit every harness.
        profile = BILINGUAL.replace('"French"', '"Scots Gaelic"')
        for harness in TARGETS:
            with self.subTest(harness=harness):
                text = render(harness, profile=profile)
                self.assertLess(len(text.encode()), BUDGET)
                self.assertIn("Answer the user in Scots Gaelic", flat(text))
                self.assertIn("quoted copy for Scots Gaelic readers", flat(text))

    def test_profile_defaults_partial_values_and_the_example(self) -> None:
        # A partial profile keeps the other defaults (the Go contracts package's tests check the parse itself).
        partial = '[language]\nuser = "French"\n'
        self.assertIn("quoted copy for French readers", render("codex", profile=partial))
        for harness in TARGETS:
            with self.subTest(harness=harness):
                self.assertEqual(render(harness, profile=partial),
                                 render(harness, profile=partial + RUNTIME_DEFAULTS))
        # The documented example states exactly the defaults.
        example = (ROOT / "contracts/profile.example.toml").read_text()
        for harness, target in TARGETS.items():
            with self.subTest(harness=harness, profile="example"):
                self.assertEqual(render(harness, profile=example), target.read_text())

    def test_a_bad_profile_is_refused(self) -> None:
        # Every refusal's wording: the Go contracts package's TestABadProfileIsRefused; here the command's exit.
        for text, words in (("[language]\nuser = 'French'\nreply = 'x'\n", "unknown key language.reply"),
                            ("[language\n", "invalid TOML")):
            with self.subTest(text=text):
                result = render_result("claude", text)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(words, result.stderr)


if __name__ == "__main__":
    unittest.main()
