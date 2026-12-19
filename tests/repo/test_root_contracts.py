#!/usr/bin/env python3
"""The root contracts are rendered from contracts/ and a user profile, stay within budget and keep the authority
invariants, with and without a profile."""
from __future__ import annotations

import contextlib
import io
import os
import re
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from bootstrap import BootstrapApp, load_manifest
from runner import BootstrapError
from render_contracts import DEFAULTS, INSTALLED, PROFILE, ROOT, SOURCE, TARGETS, installed_drift, parse_profile, render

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
                                 "edit contracts/ and run python3 installer/sync.py render-contracts --write")

    def test_every_template_includes_every_shared_fragment(self) -> None:
        fragments = {f"{{{{common/{path.name}}}}}" for path in (SOURCE / "common").glob("*.md")}
        for harness in TARGETS:
            lines = set((SOURCE / f"{harness}.md").read_text().splitlines())
            self.assertEqual(fragments - lines, set(), harness)

    def test_budget_and_invariants(self) -> None:
        bilingual = parse_profile(BILINGUAL)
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
        bilingual = parse_profile(BILINGUAL)
        personal = [value for table in ("runtime",) for value in bilingual[table].values()] + ["French"]
        for harness, target in TARGETS.items():
            text = target.read_text()
            with self.subTest(harness=harness):
                self.assertEqual(text, render(harness, profile=parse_profile("")))
                for value in personal:
                    self.assertNotIn(value.split("\n")[0], text)
                self.assertNotIn("translate for the user", text)

    def test_a_long_language_name_stays_within_budget(self) -> None:
        # language.user is rendered three times: a 12-byte name must still fit every harness.
        profile = parse_profile(BILINGUAL.replace('"French"', '"Scots Gaelic"'))
        for harness in TARGETS:
            with self.subTest(harness=harness):
                text = render(harness, profile=profile)
                self.assertLess(len(text.encode()), BUDGET)
                self.assertIn("Answer the user in Scots Gaelic", flat(text))
                self.assertIn("quoted copy for Scots Gaelic readers", flat(text))

    def test_profile_defaults_partial_values_and_the_example(self) -> None:
        self.assertEqual(parse_profile(""), DEFAULTS)
        partial = parse_profile('[language]\nuser = "French"\n')
        self.assertEqual(partial["language"], {"user": "French", "lane": "English"})
        self.assertEqual(partial["runtime"], DEFAULTS["runtime"])
        self.assertIn("quoted copy for French readers", render("codex", profile=partial))
        # The documented example states exactly the defaults.
        self.assertEqual(parse_profile((ROOT / "contracts/profile.example.toml").read_text()), DEFAULTS)

    def test_a_bad_profile_is_refused(self) -> None:
        for text, words in (("[colour]\nx = 'y'\n", "unknown table [colour]"),
                            ("[language]\nuser = 'French'\nreply = 'x'\n", "unknown key language.reply"),
                            ("[language]\nuser = ''\n", "language.user must be a non-empty string"),
                            ("[runtime]\nclaude = 3\n", "runtime.claude must be a non-empty string"),
                            ("[runtime]\npi = '{{runtime.claude}}'\n", "runtime.pi must be"),
                            ("language = 'French'\n", "unknown table [language]"),
                            ("[language\n", "invalid TOML")):
            with self.subTest(text=text), self.assertRaisesRegex(ValueError, re.escape(words)):
                parse_profile(text)

    def test_an_unknown_profile_value_in_a_template_fails(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            source = Path(raw)
            (source / "x.md").write_text("# X\nreply in {{language.reply}}\n")
            with self.assertRaisesRegex(ValueError, "unknown profile value"):
                render("x", source)

    def test_bootstrap_installs_the_render_with_the_home_profile(self) -> None:
        manifest = load_manifest(ROOT / "installer/manifest.toml")
        for profile in (None, BILINGUAL):
            with self.subTest(profile=bool(profile)), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                if profile:
                    (home / PROFILE).parent.mkdir(parents=True)
                    (home / PROFILE).write_text(profile)
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
                with contextlib.redirect_stdout(io.StringIO()), mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""}):
                    app.apply_install(components=["pi", "codex", "claude", "antigravity"], dependencies=[],
                                      skip_dependency_install=True, deps_only=False)
                values = parse_profile(profile or "")
                for harness, relative in INSTALLED.items():
                    self.assertEqual((home / relative).read_text(), render(harness, profile=values), relative)
                self.assertEqual(installed_drift(home), [])
                if profile:
                    # A changed profile is drift until the next install renders it.
                    (home / PROFILE).write_text('[language]\nuser = "German"\n')
                    self.assertEqual(installed_drift(home), list(INSTALLED.values()))

    def test_a_bad_profile_stops_the_install_before_any_write(self) -> None:
        manifest = load_manifest(ROOT / "installer/manifest.toml")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            (home / PROFILE).parent.mkdir(parents=True)
            (home / PROFILE).write_text("[language]\nreply = 'x'\n")
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
            for component in ("pi", "codex", "claude", "antigravity"):
                with self.subTest(component=component), contextlib.redirect_stdout(io.StringIO()), \
                        mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""}), \
                        self.assertRaisesRegex(BootstrapError, "unknown key language.reply"):
                    app.apply_install(components=[component], dependencies=[], skip_dependency_install=True,
                                      deps_only=False)
            self.assertEqual(sorted(path.relative_to(home).as_posix() for path in home.rglob("*") if path.is_file()),
                             [PROFILE])

    def test_an_unknown_include_fails(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            source = Path(raw)
            (source / "common").mkdir()
            (source / "x.md").write_text("# X\n{{common/missing.md}}\n")
            with self.assertRaises(FileNotFoundError):
                render("x", source)


if __name__ == "__main__":
    unittest.main()
