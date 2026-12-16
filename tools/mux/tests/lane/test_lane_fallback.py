#!/usr/bin/env python3
"""`lane start --role` with a declared fallback route, and quota markers (issue #139).

The routing table's [roles.<role>.fallback] rules, the route plan and its flags, the switch on a failed
login check (here and on --machine) or an unexpired quota marker, its visibility (FALLBACK:, the start record,
history, status, result), the quota markers a wait or watch sets from Pi's structured error on Rex, and
`lane quota`. Fakes only: the Herdr and Rex fakes of the other lane tests, fake harness CLIs; no live
multiplexer, harness, provider or user state is touched.
"""
from __future__ import annotations

import ast
import json
import os
import shlex
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True

import fake_rex_hygiene as hygiene  # noqa: E402
import test_lane_machines as machines  # noqa: E402
from test_lane_core import LifecycleTestCase, ROOT, lane_module, no_auto_prune  # noqa: E402
from test_lane_rex import LaneRexTestCase  # noqa: E402

REVIEW = """[roles.review]
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
effort = "high"

[roles.review.fallback]
kind = "agy"
model = "gemini-4-neon-high"
"""
# Pi 1.9.1's messages (pi-ai api/google-interactions-errors.ts): the allowance with Google's own text and a
# Retry-After past 5 min, the same without Google's text, and a per-minute 429 Pi retries itself.
ALLOWANCE = ("429 You've reached your monthly Google AI Ultra allowance in third-party apps. Resets in 5h 18m. "
             "Learn more: https://ai.dev/connect")
UNEXPLAINED = ("429 Rate limit exceeded (tokens per month) Monthly Google AI Ultra allowance reached (resets in 12d "
               "4h). Use a Gemini API key until then. Learn more: https://ai.dev/connect")
# Pi 1.9.1's openai-codex usage limit (pi-ai api/openai-codex-responses.ts parseErrorResponse).
CHATGPT = "You have hit your ChatGPT usage limit (plus plan). Try again in ~42 min."
# A fake pi whose `pi auth check` answers as FAKE_PI_LOGIN says: ready (0), not_ready (1), invalid (2), gone (127),
# crash (a broken install: exit 1 without its JSON).
FAKE_PI = """#!/bin/sh
echo "pi $*" >> "$FAKE_LOG"
case "${FAKE_PI_LOGIN:-ready}" in
  ready) echo '{"status": "ready"}'; exit 0 ;;
  not_ready) echo '{"status": "not_ready"}'; exit 1 ;;
  invalid) echo '{"status": "invalid"}'; exit 2 ;;
  gone) echo 'node: not found'; exit 127 ;;
  crash) echo "Error: Cannot find module 'undici'" >&2; exit 1 ;;
esac
"""


class RoutingTableTests(unittest.TestCase):
    """[roles.<role>.fallback]: one level, a route like the primary, never the primary; a Pi one only on a
    subscription provider."""

    def setUp(self) -> None:
        self.routing = lane_module("routing")
        self.errors = sys.modules["mux_lane.errors"]
        self.tmp = tempfile.TemporaryDirectory(prefix="routing-")
        self.addCleanup(self.tmp.cleanup)
        self.tables = 0

    def table(self, text: str) -> Path:
        self.tables += 1
        path = Path(self.tmp.name) / f"routing-{self.tables}.toml"
        path.write_text(text)
        return path

    def test_a_declared_fallback_is_read_as_the_roles_second_route(self) -> None:
        route = self.routing.load_table(self.table(REVIEW))["review"]
        self.assertEqual((route.kind, route.model, route.effort), ("pi", "google-ai-ultra/gemini-4-neon", "high"))
        self.assertIsNotNone(route.fallback)
        self.assertEqual((route.fallback.kind, route.fallback.model, route.fallback.effort),
                         ("agy", "gemini-4-neon-high", None))
        self.assertIsNone(route.fallback.fallback)

    def test_fallback_refusals(self) -> None:
        primary = '[roles.review]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n'
        cases = [
            ('[roles.review.fallback]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n',
             "identical to the role's own route"),
            ('[roles.review.fallback]\nkind = "agy"\nmodel = "gemini-4-neon-high"\nfallback = "codex"\n',
             "unknown key(s) fallback"),
            ('[roles.review.fallback]\nkind = "agy"\n[roles.review.fallback.fallback]\nkind = "codex"\n',
             "unknown key(s) fallback"),
            ('[roles.review.fallback]\nkind = "agy"\nalternative = "codex"\n', "unknown key(s) alternative"),
            ('fallback = "agy"\n', "[roles.review.fallback] must be a table"),
            ('fallback = [{kind = "agy"}]\n', "[roles.review.fallback] must be a table"),
            ('[roles.review.fallback]\nmodel = "x"\n', "kind is required"),
            ('[roles.review.fallback]\nkind = "gemini"\n', "unknown kind gemini"),
            ('[roles.review.fallback]\nkind = "agy"\neffort = "max"\n', "effort max is refused"),
            ('[roles.review.fallback]\nkind = "agy"\nmodel = ["a", "b"]\n', "model must be a non-empty string"),
            ('[roles.review.fallback]\nkind = "pi"\n', "a pi route needs a model"),
        ]
        # A Pi fallback is strictly <provider>/<model>, so its provider can be checked.
        cases += [(f'[roles.review.fallback]\nkind = "pi"\nmodel = "{model}"\n', "a pi fallback is <provider>/<model>")
                  for model in ("gemini-4-neon", "/gemini-4-neon", "google-ai-ultra/", " google-ai-ultra/gemini-4-neon",
                                "google-ai-ultra/gemini 4", "google-ai-ultra /gemini-4-neon")]
        # Only a subscription provider: every other one (pay-per-use, Google's Gemini API, models.json) is refused.
        cases += [(f'[roles.review.fallback]\nkind = "pi"\nmodel = "{provider}/some-model"\n',
                   f"pi provider {provider} is no subscription")
                  for provider in ("openrouter", "anthropic", "openai", "zai", "google",
                                   "google-vertex", "amazon-bedrock", "xai", "my-proxy", "OpenRouter")]
        for text, words in cases:
            with self.subTest(words=words, text=text):
                with self.assertRaises(self.errors.LaneError) as caught:
                    self.routing.load_table(self.table(primary + text))
                self.assertIn(words, str(caught.exception))
        # A subscription Pi provider is a valid fallback (its case aside); a pay-per-use primary stays allowed.
        for model in ("openai-codex/gpt-6.1-sol", "google-ai-ultra/gemini-4-carbon", "OpenAI-Codex/gpt-6.1-sol"):
            with self.subTest(model=model):
                allowed = self.routing.load_table(self.table(
                    '[roles.review]\nkind = "pi"\nmodel = "openrouter/some-model"\n'
                    f'[roles.review.fallback]\nkind = "pi"\nmodel = "{model}"\n'))
                self.assertEqual(allowed["review"].fallback.model, model)

    def plan(self, path: Path, **flags: object):
        args = {"role": "review", "kind": None, "model": None, "effort": None, "fallback": False,
                "no_fallback": False, "resume": None, **flags}
        return self.routing.plan(unittest.mock.Mock(**args), path)

    def test_the_plan_never_changes_args_and_says_what_may_switch(self) -> None:
        path = self.table(REVIEW)
        args = unittest.mock.Mock(role="review", kind=None, model=None, effort=None, fallback=False,
                                  no_fallback=False, resume=None)
        found = self.routing.plan(args, path)
        self.assertIsNone(args.kind)  # nothing taken yet: start takes the route it decides on
        self.assertEqual((found.mode, found.off_reason), ("auto", None))
        self.assertEqual(found.line(found.primary), f"role review: pi / google-ai-ultra/gemini-4-neon / high (from {path})")
        self.assertEqual(found.line(found.fallback), f"role review fallback: agy / gemini-4-neon-high (from {path})")
        self.assertEqual(self.plan(path, fallback=True).mode, "forced")
        self.assertEqual((self.plan(path, no_fallback=True).mode, self.plan(path, no_fallback=True).off_reason),
                         ("off", "--no-fallback"))
        # Explicit --model or --effort pin the primary: no automatic switch away from an explicit choice.
        pinned = self.plan(path, effort="medium")
        self.assertEqual((pinned.mode, pinned.primary.effort), ("off", "medium"))
        self.assertIn("explicit --effort pin the primary", pinned.off_reason)
        self.assertEqual(self.plan(path, resume="sess-1").mode, "off")  # a resume keeps its harness
        bare = self.table('[roles.review]\nkind = "agy"\n')
        self.assertEqual((self.plan(bare).mode, self.plan(bare).off_reason), ("off", "none declared"))

    def test_flag_refusals(self) -> None:
        path, bare = self.table(REVIEW), self.table('[roles.review]\nkind = "agy"\n')
        cases = (
            (path, {"fallback": True, "no_fallback": True}, "exclude each other"),
            (path, {"role": None, "fallback": True}, "need --role"),
            (path, {"role": None, "no_fallback": True}, "need --role"),
            (path, {"fallback": True, "resume": "sess-1"}, "refused with --resume"),
            (path, {"no_fallback": True, "resume": "sess-1"}, "refused with --resume"),
            (bare, {"fallback": True}, "declares no [roles.review.fallback]"),
            (path, {"fallback": True, "model": "x"}, "drop --kind, --model and --effort"),
            (path, {"fallback": True, "kind": "pi"}, "drop --kind, --model and --effort"),
        )
        for path_, flags, words in cases:
            with self.subTest(flags=flags):
                with self.assertRaises(self.errors.LaneError) as caught:
                    self.plan(path_, **flags)
                self.assertIn(words, str(caught.exception))


class PreflightTests(unittest.TestCase):
    """Only a login answer is a LoginFailed (the one preflight failure a fallback follows)."""

    def setUp(self) -> None:
        self.starting = lane_module("starting")
        self.errors = sys.modules["mux_lane.errors"]

    def outcome(self, kind: str, *, code: int = 0, out: str = "", err: str = "",
                raises: BaseException | None = None) -> str:
        done = subprocess.CompletedProcess([], code, out, err)
        effect = raises if raises is not None else None
        with unittest.mock.patch.object(self.starting.subprocess, "run", return_value=done, side_effect=effect):
            try:
                self.starting.preflight(kind, "p/m")
            except self.errors.LoginFailed:
                return "login"
            except self.errors.LaneError:
                return "other"
        return "ok"

    def test_positive_logged_out_answers(self) -> None:
        for kind, code, out, err in (
                ("pi", 1, '{"status":"not_ready","provider":"google-ai-ultra","reason":"missing_credentials"}', ""),
                ("pi", 1, 'Warning: an old setting\n{"status": "not_ready"}', ""),  # its JSON is its last line
                ("pi", 1, '{"loggedIn": false}', ""),
                ("claude", 0, '{"loggedIn": false}', ""),
                ("claude", 1, '{\n  "loggedIn": false,\n  "authMethod": "none"\n}', ""),
                ("claude", 1, "", "Not logged in. Run claude auth login."),
                ("codex", 1, "Not logged in", ""),
                ("codex", 0, "", "Not logged in"),
                ("agy", 1, "", "You are not logged into Antigravity."),
                ("agy", 0, "", "")):  # no model at all: a signed-out account
            with self.subTest(kind=kind, code=code, out=out, err=err):
                self.assertEqual(self.outcome(kind, code=code, out=out, err=err), "login")

    def test_any_other_failure_is_no_login_answer(self) -> None:
        cases = [
            ("pi", 2, '{"status": "invalid"}', ""),  # Pi's invalid model
            ("pi", 2, "", "Error: Failed to resolve credential"),
            ("pi", 1, "", "Error: Cannot find module 'undici'"),  # a broken install: no JSON
            ("pi", 1, "", "error: unknown command 'auth'"),  # an older Pi without `auth check`
            ("pi", 1, '{"status": "ready"}', ""),
            ("pi", 1, "[1, 2]", ""),
            ("claude", 1, "", "Error: unknown option '--bogus'"),
            ("claude", 1, "", "Error: getaddrinfo ENOTFOUND api.anthropic.com"),  # a network error
            ("claude", 1, '{"loggedIn": true}', "TLS handshake failed"),
            ("claude", 2, '{"loggedIn": false}', ""),  # a usage error, whatever it prints
            ("codex", 1, "", "Error loading config.toml: invalid type"),
            ("codex", 2, "", "error: unexpected argument 'status'"),
            ("codex", 2, "Not logged in", ""),
            ("agy", 2, "", "Usage: agy models [flags]"),
            ("agy", 1, "", "Error: connection refused"),
            ("agy", 2, "", ""),
            ("claude", 127, "", "claude: not found"), ("claude", 126, "", "permission denied"),  # shims
        ]
        # Signals: as the child's negative code, or a shell wrapper's 128 + N.
        cases += [(kind, code, '{"status": "not_ready"}' if kind == "pi" else "", "Not logged in")
                  for kind in ("pi", "claude", "codex", "agy") for code in (-9, -11, -15, 130, 137, 139, 143)]
        for kind, code, out, err in cases:
            with self.subTest(kind=kind, code=code, out=out, err=err):
                self.assertEqual(self.outcome(kind, code=code, out=out, err=err), "other")
        self.assertEqual(self.outcome("claude", raises=FileNotFoundError("claude")), "other")  # no CLI
        self.assertEqual(self.outcome("claude", raises=subprocess.TimeoutExpired("claude", 30)), "other")

    def test_a_usable_login(self) -> None:
        self.assertEqual(self.outcome("pi", out='{"status": "ready"}'), "ok")
        self.assertEqual(self.outcome("claude", out='{"loggedIn": true}'), "ok")
        self.assertEqual(self.outcome("codex", out="Logged in using ChatGPT"), "ok")
        self.assertEqual(self.outcome("agy", out="gemini-4-neon-high\tGemini 4 Neon"), "ok")

    def test_the_failure_says_which_it_is(self) -> None:
        done = subprocess.CompletedProcess([], 137, "", "Killed")
        with unittest.mock.patch.object(self.starting.subprocess, "run", return_value=done):
            with self.assertRaises(self.errors.LaneError) as caught:
                self.starting.preflight("codex", None)
        self.assertNotIsInstance(caught.exception, self.errors.LoginFailed)
        self.assertEqual(str(caught.exception), "codex: login check failed (exit 137, no logged-out answer): Killed")


class QuotaRulesTests(unittest.TestCase):
    """Which failure is a quota error, and for how long its marker holds."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        # A routing table only where a test writes one (never the user's own).
        self.env = unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": self.tmp.name,
                                                         "XDG_CONFIG_HOME": str(Path(self.tmp.name) / "config")})
        self.env.start()
        os.environ.pop("LANE_QUOTA_HOURS", None)
        os.environ.pop("LANE_QUOTA_HOURS", None)
        self.quota = lane_module("quota")

    def tearDown(self) -> None:
        self.env.stop()
        self.tmp.cleanup()

    def test_the_pattern_table_matches_pis_own_quota_texts_only(self) -> None:
        quota = self.quota
        for text, what in ((ALLOWANCE, "Google AI Ultra allowance"), (UNEXPLAINED, "Google AI Ultra allowance"),
                           ('{"error": {"code": "insufficient_quota"}}', "insufficient_quota"),
                           ("subscription_sharing_usage_limit_exceeded", "ChatGPT subscription usage limit"),
                           (CHATGPT, "ChatGPT subscription usage limit"),
                           ("You have hit your ChatGPT usage limit.", "ChatGPT subscription usage limit"),
                           ('{"error": {"code": "INSUFFICIENT_QUOTA"}}', "insufficient_quota"),
                           ('{"error":{"code":"1308","message":"limit"}}', "Z.ai plan usage limit (1308)"),
                           ("Quota exceeded for this project", "quota exceeded")):
            with self.subTest(text=text):
                found = quota.classify("pi", quota.STRUCTURED, text)
                self.assertIsNotNone(found)
                self.assertEqual(getattr(found, "label", None), what)
        for text in ("429 Resource has been exhausted (e.g. check quota).", "429 Too Many Requests",
                     "RESOURCE_EXHAUSTED",
                     "You've hit your usage limit",  # Claude's screen banner (ERROR_LINE), never Pi's text
                     "insufficient balance", "gemini-4-neon is not available on the Google AI Ultra plan. Choose another model.",
                     "401 Run /login to sign in again."):
            with self.subTest(text=text):
                self.assertIsNone(quota.classify("pi", quota.STRUCTURED, text))
        # A per-minute or per-second limit is a throttle Pi retries: never a marker class.
        for text in ("429 Quota exceeded for quota metric 'requests' per minute",
                     "Quota exceeded: 10 requests per second", "QuotaExceeded: GenerateRequestsPerSecond"):
            with self.subTest(text=text):
                found = quota.classify("pi", quota.STRUCTURED, text)
                self.assertTrue(found is None or found.cls == quota.THROTTLE, found)

    def test_expiry_is_the_parsed_reset_clamped_else_the_default(self) -> None:
        quota, now = self.quota, 1_000_000.0
        self.assertEqual(quota.expiry(ALLOWANCE, now)[0], now + 5 * 3600 + 18 * 60)
        # 12d 4h is held as given (#221: the cap is 35 days, no longer 24 h).
        self.assertEqual(quota.expiry(UNEXPLAINED, now), (now + 292 * 3600, "reset time given"))
        self.assertEqual(quota.expiry("insufficient_quota. Resets in 2m", now)[0], now + 300)
        self.assertEqual(quota.expiry("insufficient_quota", now)[0], now + 5 * 3600)  # the window default
        with unittest.mock.patch.dict(os.environ, {"LANE_QUOTA_HOURS": "3"}):
            self.assertEqual(quota.expiry("insufficient_quota", now)[0], now + 3 * 3600)
        # openai-codex's own reset hint, and seconds; a given 0 is due now: the 5 min floor, not the default.
        self.assertEqual(quota.expiry(CHATGPT, now), (now + 42 * 60, "reset time given"))
        self.assertEqual(quota.expiry("You have hit your ChatGPT usage limit. Try again in ~0 min.", now)[0], now + 300)
        self.assertEqual(quota.expiry("You have hit your ChatGPT usage limit. Try again in ~1500 min.", now)[0],
                         now + 1500 * 60)
        self.assertEqual(quota.reset_s("quota exceeded, resets in 45s"), 45.0)
        self.assertEqual(quota.expiry("quota exceeded, resets in 45s", now)[0], now + 300)
        self.assertEqual(quota.expiry("quota exceeded, resets in 0m", now)[0], now + 300)

    def test_the_default_expiry_is_clamped_as_any_marker(self) -> None:
        quota, now = self.quota, 1_000_000.0
        for hours, seconds in (("48", 172_800), ("0.01", 300), ("24", 86_400), ("0.5", 1800), ("-1", 18_000),
                               ("nan", 18_000), ("two", 18_000), ("1000", 35 * 86_400)):
            with self.subTest(hours=hours), unittest.mock.patch.dict(os.environ, {"LANE_QUOTA_HOURS": hours}):
                self.assertEqual(quota.default_s(), seconds)
                self.assertEqual(quota.expiry("insufficient_quota", now)[0], now + seconds)

    def test_only_a_pi_lanes_structured_error_on_rex_counts(self) -> None:
        quota = self.quota
        pi = {"kind": "pi", "backend": "rex"}
        self.assertEqual(quota.source_of(pi, ALLOWANCE), quota.STRUCTURED)
        self.assertIsNone(quota.source_of({"kind": "pi"}, ALLOWANCE))  # Herdr: no structured message
        self.assertIsNone(quota.source_of({"kind": "claude", "backend": "rex"}, ALLOWANCE))
        # A detail that is a screen error line (engine.harness_error) is pane text, never structured: a Pi lane has
        # no screen banner, so it is no quota error at all.
        for line in ("API Error: 429 quota exceeded", "■ quota exceeded"):
            with self.subTest(line=line):
                self.assertEqual(quota.source_of(pi, line), quota.SCREEN)
                self.assertIsNone(quota.classify("pi", quota.SCREEN, line))

    def record(self, lane: str, **fields: object) -> None:
        path = Path(self.tmp.name) / "lane" / f"{lane}.lane"
        fields = {"model": "google-ai-ultra/gemini-4-neon", **fields}
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps({"pane_id": "block:01", "kind": "pi", "backend": "rex", **fields}))

    def test_a_quota_failure_sets_the_marker_and_names_the_recovery(self) -> None:
        quota = self.quota
        self.record("rev-a", role="review", cwd="/w/tree", machine="box2", allow=["merge"], coordinator="block:00",
                    brief="/s/rev-a/brief-1.md", brief_result="/s/rev-a/result-1.md")
        text, fields = quota.on_failure("rev-a", ALLOWANCE, "wait")
        key = "pi/google-ai-ultra/gemini-4-neon"
        marker = quota.active("pi", "google-ai-ultra/gemini-4-neon")
        self.assertIsNotNone(marker)
        self.assertEqual((marker["key"], marker["source"], marker["lane"], marker["machine"]),
                         (key, "wait", "rev-a", "box2"))
        self.assertAlmostEqual(marker["until"], time.time() + 5 * 3600 + 18 * 60, delta=60)
        self.assertEqual(fields["quota"]["key"], key)
        self.assertIn(f"QUOTA: {key} reports Google AI Ultra allowance; marker set until", text)
        self.assertIn("1. lane close rev-a; 2. lane start rev-a --role review --fallback --cwd /w/tree "
                      "--machine box2; 3. lane send rev-a --until-file /s/rev-a/result-1.md "
                      "'You are a delegated root for coordinator pane block:00. Read and follow /s/rev-a/brief-1.md.",
                      text)
        self.assertNotIn("--wt-branch", text)
        self.assertTrue(text.endswith("(its existing brief, resent as is)."), text)
        # The marker directory is private and a dot directory (never a lane directory), even one made looser.
        directory = Path(self.tmp.name) / "lane/.quota"
        self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
        self.assertEqual(len(list(directory.glob("*.json"))), 1)
        directory.chmod(0o755)
        quota.on_failure("rev-a", CHATGPT, "watch")
        self.assertEqual(directory.stat().st_mode & 0o777, 0o700)

    def routing_table(self, text: str) -> None:
        config = Path(self.tmp.name) / "config"
        (config / "mux").mkdir(parents=True, exist_ok=True)
        (config / "mux/routing.toml").write_text(text)
        os.environ["XDG_CONFIG_HOME"] = str(config)  # self.env restores it

    def test_the_recovery_names_only_a_route_that_exists(self) -> None:
        quota = self.quota
        self.routing_table(REVIEW)
        # Without a brief: one instruction to resend its prompt, never "its existing brief" beside it.
        self.record("rev-n", role="review", cwd="/w/tree")
        text, _ = quota.on_failure("rev-n", ALLOWANCE, "wait")
        self.assertIn("2. lane start rev-n --role review --fallback --cwd /w/tree; 3. lane send rev-n "
                      "<its prompt again> (it had no brief from lane brief).", text)
        self.assertNotIn("existing brief", text)
        # A lane started on --wt-branch: the restart keeps its branch (moved from test_lane_test_author.py, #155).
        self.record("rev-b", role="review", cwd="/w/wt-feat-x", branch="feat/x")
        text, _ = quota.on_failure("rev-b", ALLOWANCE, "wait")
        self.assertIn("2. lane start rev-b --role review --fallback --cwd /w/wt-feat-x --wt-branch feat/x;", text)
        # Already on its role's fallback: no second one, so no --fallback restart.
        self.record("rev-f", role="review", cwd="/w/tree", model="openai-codex/gpt-6.1-sol",
                    fallback={"primary": {"kind": "pi", "model": "google-ai-ultra/gemini-4-neon"}, "reason": "x"})
        text, fields = quota.on_failure("rev-f", CHATGPT, "wait")
        self.assertEqual(fields["quota"]["key"], "pi/openai-codex/gpt-6.1-sol")
        self.assertIn("rev-f already ran on role review's declared fallback: there is no second one.", text)
        self.assertNotIn("--fallback", text)
        # A role that declares no fallback: none to restart on.
        self.routing_table('[roles.review]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\n')
        text, _ = quota.on_failure("rev-n", ALLOWANCE, "wait")
        self.assertIn("Role review declares no [roles.review.fallback] in", text)
        self.assertNotIn("--fallback", text)

    def test_recovery_does_not_suggest_fallback_for_coordinator_without_route(self) -> None:
        """Issue #130 AC5: quota.recovery() never suggests --fallback for a lane whose role has no route
        (coordinator started on explicit flags, with or without routing.toml), and names what to do instead."""
        quota = self.quota
        self.record("sub-exp", role="coordinator", orchestrate=True, depth=1, effort="high", cwd="/w/tree")
        rec = json.loads((Path(self.tmp.name) / "lane/sub-exp.lane").read_text())

        # 1. No routing.toml at all (default setUp config dir has none).
        for label, out in (
            ("recovery-missing-table", quota.recovery("sub-exp", rec)),
            ("on_failure-missing-table", quota.on_failure("sub-exp", ALLOWANCE, "wait")[0]),
        ):
            with self.subTest(case=label):
                self.assertNotIn("--fallback", out, f"{label}: suggested --fallback without a route:\n{out}")
                self.assertRegex(out, r"(?i)\bclose\b", f"{label}: must say what to do instead:\n{out}")
                self.assertRegex(out, r"(?i)(another route|--kind|explicit|reset)",
                                 f"{label}: must name an alternative route or waiting for reset:\n{out}")
                self.assertRegex(out, r"(?i)never.*automatic", f"{label}: must note never automatic:\n{out}")

        # 2. routing.toml exists with another role, but no [roles.coordinator].
        self.routing_table(REVIEW)
        for label, out in (
            ("recovery-no-entry", quota.recovery("sub-exp", rec)),
            ("on_failure-no-entry", quota.on_failure("sub-exp", ALLOWANCE, "wait")[0]),
        ):
            with self.subTest(case=label):
                self.assertNotIn("--fallback", out, f"{label}: suggested --fallback without [roles.coordinator]:\n{out}")
                self.assertRegex(out, r"(?i)\bclose\b", out)
                self.assertRegex(out, r"(?i)(another route|--kind|explicit|reset)", out)

        # 3. Positive control: when [roles.coordinator.fallback] IS declared, recovery still suggests --fallback.
        self.routing_table(
            '[roles.coordinator]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n'
            '[roles.coordinator.fallback]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n'
        )
        routed_out = quota.recovery("sub-exp", rec)
        self.assertIn("2. lane start sub-exp --role coordinator --fallback --cwd /w/tree", routed_out)

    def test_a_pi_lane_without_a_model_sets_no_dead_marker(self) -> None:
        quota = self.quota
        self.record("rev-m", role="review", model=None)
        text, fields = quota.on_failure("rev-m", ALLOWANCE, "wait")
        self.assertIn("QUOTA: pi reports Google AI Ultra allowance; no marker set: the lane recorded no --model", text)
        self.assertEqual(fields["quota"], {"key": None, "error": "no model recorded"})
        self.assertEqual(quota.markers(), [])
        self.assertFalse((Path(self.tmp.name) / "lane/.quota").exists())

    def test_no_marker_without_a_structured_quota_error(self) -> None:
        quota = self.quota
        self.record("rev-b", role="review")
        self.record("rev-h", backend="herdr", role="review")
        self.assertEqual(quota.on_failure("rev-b", "insufficient balance", "wait"), ("", {}))
        self.assertEqual(quota.on_failure("rev-b", "API Error: 429 quota exceeded", "watch"), ("", {}))
        self.assertEqual(quota.on_failure("rev-h", ALLOWANCE, "watch"), ("", {}))
        self.assertEqual(quota.on_failure("gone", ALLOWANCE, "wait"), ("", {}))  # no start record here
        self.assertFalse((Path(self.tmp.name) / "lane/.quota").exists())
        self.record("rev-k", role=None)
        text, _ = quota.on_failure("rev-k", ALLOWANCE, "wait")
        self.assertIn("was started without --role: no declared fallback applies", text)

    def test_only_wait_and_watch_set_markers(self) -> None:
        """status stays read-only: only waiting.py and watching.py name quota.on_failure or write_marker, as an
        attribute, a bare name or an import (a runtime check: QuotaWaitRexTests)."""
        callers = set()
        for path in (ROOT / "tools/mux/lib/mux_lane").glob("*.py"):
            if path.name == "quota.py":
                continue
            for node in ast.walk(ast.parse(path.read_text())):
                names = ([node.attr] if isinstance(node, ast.Attribute) else [node.id] if isinstance(node, ast.Name)
                         else [alias.name for alias in node.names] if isinstance(node, ast.ImportFrom) else [])
                if {"on_failure", "write_marker"} & set(names):
                    callers.add(path.name)
        self.assertEqual(callers, {"waiting.py", "watching.py"})


class FallbackStartTests(LifecycleTestCase):
    """The switch at start, on Herdr's fake: its triggers, its refusals and where it shows."""

    def setUp(self) -> None:
        super().setUp()
        (self.bin_dir / "pi").write_text(FAKE_PI)
        self.table = self.routing(REVIEW)

    def start(self, name: str, *flags: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", name, "--role", "review", "--cwd", str(self.cwd), *flags, **self.table, **env)

    def lane_record(self, name: str) -> dict:
        return json.loads((self.base / f"xdg/lane/{name}.lane").read_text())

    def events(self, name: str) -> list[dict]:
        return [json.loads(line) for line in (self.base / f"xdg/lane/{name}.events").read_text().splitlines()]

    def mark(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("quota", *args, **self.table, **env)

    def test_a_usable_primary_starts_with_one_route_line_and_no_fallback(self) -> None:
        result = self.start("rev-a")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.count("role review"), 1)
        self.assertIn("role review: pi / google-ai-ultra/gemini-4-neon / high", result.stdout)
        self.assertNotIn("FALLBACK", result.stdout)
        self.assertIn("--kind pi", self.calls_of("agent start")[-1])
        self.assertNotIn("fallback", self.lane_record("rev-a"))

    def test_a_failed_primary_login_switches_says_so_and_records_it_everywhere(self) -> None:
        result = self.start("rev-a", FAKE_PI_LOGIN="not_ready")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> agy / gemini-4-neon-high: "
                      'login check failed: pi is not logged in: {"status": "not_ready"}', result.stdout)
        self.assertEqual(result.stdout.count("role review fallback: agy / gemini-4-neon-high"), 1)
        self.assertFalse(any(line.startswith("role review: pi") for line in result.stdout.splitlines()))  # once
        self.assertIn("login ok (agy)", result.stdout)
        start = self.calls_of("agent start")[-1]
        self.assertIn("--kind agy", start)
        self.assertTrue(start.endswith("--model gemini-4-neon-high"), start)
        record = self.lane_record("rev-a")
        self.assertEqual((record["kind"], record["model"], record["role"]), ("agy", "gemini-4-neon-high", "review"))
        self.assertNotIn("effort", record)
        self.assertEqual(record["fallback"]["primary"],
                         {"kind": "pi", "model": "google-ai-ultra/gemini-4-neon", "effort": "high"})
        self.assertIn("login check failed", record["fallback"]["reason"])
        [started] = [row for row in self.events("rev-a") if row["ev"] == "start"]
        self.assertEqual((started["role"], started["fallback"]["primary"]["kind"]), ("review", "pi"))
        shown = "FALLBACK of role review (primary pi / google-ai-ultra/gemini-4-neon / high skipped: login check failed"
        self.assertIn(shown, self.run_tool("history", "rev-a").stdout)
        status = self.run_tool("status", "--all")
        self.assertIn(f"  route: {shown}", status.stdout, status.stderr)
        rows = json.loads(self.run_tool("status", "--all", "--json").stdout)
        self.assertEqual(rows[0]["fallback"]["primary"]["kind"], "pi")
        result_file = self.result_file("RESULT: done\n")
        shown_result = self.run_tool("result", "rev-a", "--file", str(result_file))
        self.assertIn(f"route: {shown}", shown_result.stdout, shown_result.stderr)
        self.assertIn("fallback from pi/google-ai-ultra/gemini-4-neon/high",
                      (self.base / "xdg/lane/rev-a.log").read_text())

    def test_no_switch_for_a_bad_model_a_missing_cli_or_without_permission(self) -> None:
        for flags, env, words in (
                ((), {"FAKE_PI_LOGIN": "invalid"}, "pi: login check failed (exit 2, no logged-out answer)"),
                ((), {"FAKE_PI_LOGIN": "gone"}, "node: not found"),
                ((), {"FAKE_PI_LOGIN": "crash"}, "pi: login check failed (exit 1, no logged-out answer): Error: "
                                                 "Cannot find module"),
                (("--no-fallback",), {"FAKE_PI_LOGIN": "not_ready"}, "pi is not logged in"),
                (("--effort", "medium"), {"FAKE_PI_LOGIN": "not_ready"}, "pi is not logged in")):
            with self.subTest(flags=flags, env=env):
                result = self.start("rev-z", *flags, **env)
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn(words, result.stderr)
                self.assertNotIn("FALLBACK", result.stdout + result.stderr)
                self.assertNotIn("agy models", self.calls.read_text())
                self.assertEqual(self.calls_of("tab create"), [])
                self.assertFalse((self.base / "xdg/lane/rev-z.lane").exists())

    def test_a_failed_fallback_stops_with_both_reasons(self) -> None:
        result = self.start("rev-z", FAKE_PI_LOGIN="not_ready", FAKE_LOGIN="false")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("role review: the primary pi / google-ai-ultra/gemini-4-neon / high was skipped (login check "
                      "failed: pi is not logged in", result.stderr)
        self.assertIn("and the fallback agy / gemini-4-neon-high fails too: agy is not logged in", result.stderr)
        # Never announced: FALLBACK: and its route line come only once the fallback's login check passed.
        self.assertNotIn("FALLBACK", result.stdout)
        self.assertNotIn("role review", result.stdout)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/rev-z.lane").exists())

    def test_fallback_forces_the_declared_route_without_checking_the_primary(self) -> None:
        result = self.start("rev-f", "--fallback")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> agy / gemini-4-neon-high: "
                      "--fallback", result.stdout)
        self.assertNotIn("pi auth check", self.calls.read_text())
        self.assertEqual(self.lane_record("rev-f")["fallback"]["reason"], "--fallback")

    def test_flag_refusals_create_nothing(self) -> None:
        for flags in (("--fallback", "--no-fallback"), ("--fallback", "--resume", "sess-1"),
                      ("--no-fallback", "--resume", "sess-1"), ("--fallback", "--model", "x")):
            with self.subTest(flags=flags):
                result = self.start("rev-z", *flags)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.calls_of("tab create"), [])
                self.assertFalse((self.base / "xdg/lane/rev-z.lane").exists())
        alone = self.run_tool("start", "rev-z", "--kind", "pi", "--model", "a/b", "--fallback", "--cwd", str(self.cwd))
        self.assertIn("need --role", alone.stderr)

    def test_a_quota_marker_switches_until_it_expires_or_is_cleared(self) -> None:
        marked = self.mark("mark", "review", "--hours", "1")
        self.assertEqual(marked.returncode, 0, marked.stderr)
        self.assertIn("pi/google-ai-ultra/gemini-4-neon: marked out of quota until", marked.stdout)
        listed = self.mark()
        self.assertIn("pi/google-ai-ultra/gemini-4-neon  until", listed.stdout)
        self.assertIn("set by mark", listed.stdout)
        result = self.start("rev-q")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("-> agy / gemini-4-neon-high: quota marker pi/google-ai-ultra/gemini-4-neon until", result.stdout)
        self.assertNotIn("pi auth check", self.calls.read_text())  # the marked primary is not even checked
        # --no-fallback starts the marked primary anyway, and says so.
        forced = self.start("rev-n", "--no-fallback")
        self.assertEqual(forced.returncode, 0, forced.stderr)
        self.assertIn("warning: quota marker pi/google-ai-ultra/gemini-4-neon until", forced.stdout)
        self.assertIn("role review: pi /", forced.stdout)
        # Expired: the primary again (the marker stays listed as expired until cleared).
        path = next((self.base / "xdg/lane/.quota").glob("*.json"))
        data = json.loads(path.read_text())
        path.write_text(json.dumps({**data, "until": time.time() - 1}))
        again = self.start("rev-e")
        self.assertNotIn("FALLBACK", again.stdout)
        self.assertIn("expired", self.mark().stdout)
        cleared = self.mark("clear", "pi/google-ai-ultra/gemini-4-neon")
        self.assertEqual(cleared.returncode, 0, cleared.stderr)
        self.assertEqual(self.mark().stdout.strip().split(" (")[0], "no quota markers")
        # A role names its primary route's marker.
        self.assertEqual(self.mark("mark", "review", "--hours", "1").returncode, 0)
        by_role = self.mark("clear", "review")
        self.assertEqual(by_role.returncode, 0, by_role.stderr)
        self.assertIn("pi/google-ai-ultra/gemini-4-neon: quota marker cleared", by_role.stdout)
        self.assertEqual(json.loads(self.mark("list", "--json").stdout), [])

    def test_a_resume_with_role_never_switches_under_a_marker_or_a_failed_login(self) -> None:
        self.assertEqual(self.mark("mark", "review", "--hours", "1").returncode, 0)
        result = self.start("rev-r", "--resume", "sess-1", FAKE_PI_LOGIN="not_ready")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("warning: quota marker pi/google-ai-ultra/gemini-4-neon until", result.stdout)
        self.assertIn("(--resume keeps its harness)", result.stdout)
        self.assertIn("pi is not logged in", result.stderr)
        self.assertNotIn("FALLBACK", result.stdout + result.stderr)
        self.assertNotIn("agy models", self.calls.read_text())
        self.assertFalse((self.base / "xdg/lane/rev-r.lane").exists())

    def test_quota_command_rules(self) -> None:
        self.assertEqual(self.mark("mark", "codex", "--hours", "2").returncode, 0)
        self.assertEqual(self.mark("mark", "pi/zai/glm-5", "--hours", "0.5").returncode, 0)
        rows = json.loads(self.mark("list", "--json").stdout)
        self.assertEqual([row["key"] for row in rows], ["codex", "pi/zai/glm-5"])
        for args, words in ((("mark", "codex", "--hours", "841"), "--hours must be between 0.08333 (5 min) and 840"),
                            (("mark", "codex", "--hours", "0.01"), "--hours must be between"),
                            (("mark",), "needs a role or a route key"), (("mark", "gemini/x"), "neither a role"),
                            (("mark", "pi"), "a pi key names its model"), (("clear", "claude"), "no quota marker"),
                            (("list", "codex"), "takes no key")):
            with self.subTest(args=args):
                refused = self.mark(*args)
                self.assertEqual(refused.returncode, 1)
                self.assertIn(words, refused.stderr)
        # A lane lists, sets and clears markers like a root (#167).
        inside = {"LOOMATIC_LANE": "rev-x"}
        self.assertEqual(self.mark(**inside).returncode, 0)
        done = self.mark("mark", "codex", **inside)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("cleared 2 quota marker(s)", self.mark("clear").stdout)
        self.assertEqual(self.mark("mark", "codex", **inside).returncode, 0)
        self.assertIn("cleared 1 quota marker(s)", self.mark("clear", **inside).stdout)
        # The printed lower bound is itself accepted; LANE_QUOTA_HOURS past 840 h (35 days) is clamped as --hours
        # would be.
        self.assertEqual(self.mark("mark", "codex", "--hours", "0.08333").returncode, 0)
        clamped = self.mark("mark", "claude", LANE_QUOTA_HOURS="1000")
        self.assertEqual(clamped.returncode, 0, clamped.stderr)
        self.assertIn("(in 840h 00m)", clamped.stdout)
        self.mark("clear")
        # The marker directory is no lane directory: prune --dry-run never lists it.
        self.mark("mark", "codex")
        dry = json.loads(self.run_tool("prune", "--dry-run", "--json").stdout)
        self.assertNotIn(".quota", json.dumps(dry))

class FallbackMachineTests(unittest.TestCase):
    """On --machine the login checks run there: the fallback gets its own remote preflight."""

    setUp = machines.MachineLaneTests.setUp
    tearDown = machines.MachineLaneTests.tearDown
    run_tool = machines.MachineLaneTests.run_tool
    lines = machines.MachineLaneTests.lines
    record = machines.MachineLaneTests.record

    def config(self) -> dict[str, str]:
        for name, body in (("pi", FAKE_PI), ("agy", '#!/bin/sh\nprintf "gemini-4-neon-high\\tGemini 4 Neon\\n"\n')):
            (self.bin_dir / name).write_text(body)
            (self.bin_dir / name).chmod(0o755)
        config = self.base / "config"
        (config / "mux").mkdir(parents=True, exist_ok=True)
        (config / "mux/routing.toml").write_text(REVIEW)
        return {"XDG_CONFIG_HOME": str(config)}

    def routed(self, cwd: Path, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", "fix-x", "--role", "review", "--cwd", str(cwd), "--machine", "box2",
                             **self.config(), **env)

    def test_a_coordinator_marker_holds_for_a_start_on_another_machine(self) -> None:
        """The marker lives on the coordinator's machine and moves a --machine start too: the marked primary is
        never checked there, the fallback gets the one remote preflight."""
        marked = self.run_tool("quota", "mark", "review", "--hours", "1", **self.config())
        self.assertEqual(marked.returncode, 0, marked.stderr)
        result = self.routed(self.worktree)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("-> agy / gemini-4-neon-high: quota marker pi/google-ai-ultra/gemini-4-neon until", result.stdout)
        preflights = [line for line in self.lines() if "lane remote preflight" in line]
        self.assertEqual(len(preflights), 1, preflights)
        self.assertIn("--kind agy --model gemini-4-neon-high", preflights[0])
        self.assertEqual((self.record()["kind"], self.record()["machine"]), ("agy", "box2"))

    def test_a_remote_login_failure_checks_the_fallback_there(self) -> None:
        result = self.routed(self.worktree, FAKE_PI_LOGIN="not_ready")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> agy / gemini-4-neon-high: "
                      "login check failed: box2: pi is not logged in", result.stdout)
        self.assertIn("login ok (agy) on box2", result.stdout)
        preflights = [line for line in self.lines() if "lane remote preflight" in line]
        self.assertEqual(len(preflights), 2, preflights)
        self.assertIn("--kind pi --model google-ai-ultra/gemini-4-neon", preflights[0])
        self.assertIn("--kind agy --model gemini-4-neon-high", preflights[1])
        record = self.record()
        self.assertEqual((record["kind"], record["machine"], record["fallback"]["primary"]["kind"]),
                         ("agy", "box2", "pi"))

    def test_a_missing_cwd_there_never_switches(self) -> None:
        result = self.routed(self.base / "nowhere", FAKE_PI_LOGIN="not_ready")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("is not a directory on this machine", result.stderr)
        self.assertNotIn("FALLBACK", result.stdout + result.stderr)
        self.assertEqual(len([line for line in self.lines() if "lane remote preflight" in line]), 1)


class QuotaWaitRexTests(LaneRexTestCase):
    """A Pi lane on Rex that fails on its provider's quota: the wait or watch sets the marker here and names
    the recovery; any other failure sets none."""

    KEY = "pi/google-ai-ultra/gemini-4-neon"

    def setUp(self) -> None:
        super().setUp()
        (self.home / ".config/mux").mkdir(parents=True)
        (self.home / ".config/mux/routing.toml").write_text(REVIEW)  # the coordinator's table, in its test HOME

    def quota_lane(self, name: str) -> dict:
        """A Pi lane on Rex on review's primary route, as `start --role review` records it."""
        done = self.lane("start", name, "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd",
                         str(self.cwd), "--share-cwd", FAKE_AGENT_MODE="idle")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr + self.start_evidence(name))
        path = self.lanes / f"{name}.lane"
        record = json.loads(path.read_text())
        record.update(role="review", brief=str(self.tmp / "brief.md"), brief_result=str(self.tmp / "result.md"))
        path.write_text(json.dumps(record))
        return record

    def markers(self) -> list[dict]:
        return [json.loads(path.read_text()) for path in sorted((self.lanes / ".quota").glob("*.json"))]

    def test_a_wait_on_a_quota_error_sets_the_marker_and_the_next_role_start_takes_the_fallback(self) -> None:
        """The whole chain: wait -> marker -> the next `start --role review` takes the declared fallback ->
        `quota clear` with the printed key lifts it."""
        record = self.quota_lane("rev-p")
        self.assertEqual((record["backend"], record["model"]), ("rex", "google-ai-ultra/gemini-4-neon"))
        done = self.lane("send", "rev-p", f"error:{ALLOWANCE}", "--until-file", str(self.tmp / "result.md"),
                         "--timeout-min", "1")
        self.assertIn("settled on a harness error", done.stdout, done.stderr)
        self.assertIn(f"QUOTA: {self.KEY} reports Google AI Ultra allowance; marker set until", done.stdout)
        self.assertIn(f"(lane quota clear {self.KEY} lifts it)", done.stdout)
        self.assertIn(f"1. lane close rev-p; 2. lane start rev-p --role review --fallback --cwd {shlex.quote(record['cwd'])}"
                      f"; 3. lane send rev-p --until-file {shlex.quote(str(self.tmp / 'result.md'))} "
                      f"'You are a delegated root", done.stdout)
        [marker] = self.markers()
        self.assertEqual((marker["key"], marker["source"], marker["lane"]), (self.KEY, "wait", "rev-p"))
        self.assertAlmostEqual(marker["until"], time.time() + 5 * 3600 + 18 * 60, delta=120)
        events = [json.loads(line) for line in (self.lanes / "rev-p.events").read_text().splitlines()]
        [failed] = [row for row in events if row["ev"] == "failed"]
        self.assertEqual(failed["quota"]["key"], self.KEY)
        self.assertIn(f"QUOTA marker {self.KEY}", self.lane("history", "rev-p").stdout)
        # The next start of the role takes its fallback, without checking the marked primary.
        nxt = self.lane("start", "rev-q", "--role", "review", "--cwd", str(self.cwd), "--share-cwd",
                        FAKE_AGENT_MODE="idle")
        self.assertEqual(nxt.returncode, 0, nxt.stdout + nxt.stderr + self.start_evidence("rev-q"))
        self.assertIn(f"FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> agy / gemini-4-neon-high: "
                      f"quota marker {self.KEY} until", nxt.stdout)
        started = self.record("rev-q")
        self.assertEqual((started["kind"], started["model"], started["fallback"]["primary"]["kind"]),
                         ("agy", "gemini-4-neon-high", "pi"))
        # The printed clear command works.
        cleared = self.lane("quota", "clear", self.KEY)
        self.assertEqual(cleared.returncode, 0, cleared.stderr)
        self.assertEqual(self.markers(), [])

    def test_status_on_a_quota_failed_lane_writes_no_marker(self) -> None:
        """status is read-only at runtime too: it shows the failed lane and sets nothing."""
        self.quota_lane("rev-s")
        sent = self.lane("send", "rev-s", f"error:{ALLOWANCE}", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        shown = {}

        def failed() -> bool:
            shown["status"] = self.lane("status", "--all")
            return "idle (failed)" in shown["status"].stdout
        self.assertTrue(self.wait_until(failed, timeout=20), shown["status"].stdout + shown["status"].stderr)
        self.assertEqual(self.lane("status", "--all", "--json").returncode, 0)
        self.assertEqual(self.markers(), [])
        self.assertFalse((self.lanes / ".quota").exists())

    def test_a_quota_error_line_on_the_screen_sets_no_marker(self) -> None:
        """Pane text never sets a marker, even a harness error line about quota on a Pi lane on Rex."""
        self.quota_lane("rev-t")
        done = self.lane("send", "rev-t", "say:API Error: 429 quota exceeded", "--until-file",
                         str(self.tmp / "result.md"), "--timeout-min", "1")
        self.assertIn("settled on a harness error", done.stdout, done.stderr)
        self.assertIn("API Error: 429 quota exceeded", done.stdout)
        self.assertNotIn("QUOTA", done.stdout)
        self.assertEqual(self.markers(), [])

    def test_a_pi_lane_without_a_model_sets_no_dead_marker(self) -> None:
        # No --model, no route key. A pi start without one is refused since #160, so this is a lane recorded
        # without one (an older start): its record loses the model it started with.
        self.start("rev-m", kind="pi", model="google-ai-ultra/gemini-4-neon")
        path = self.lanes / "rev-m.lane"
        record = json.loads(path.read_text())
        del record["model"]
        path.write_text(json.dumps(record))
        done = self.lane("send", "rev-m", f"error:{ALLOWANCE}", "--until-file", str(self.tmp / "result.md"),
                         "--timeout-min", "1")
        self.assertIn("QUOTA: pi reports Google AI Ultra allowance; no marker set", done.stdout, done.stderr)
        self.assertNotIn("quota clear pi ", done.stdout)
        self.assertEqual(self.markers(), [])
        self.assertIn("QUOTA, no marker (no model recorded)", self.lane("history", "rev-m").stdout)

    def test_a_watch_on_a_quota_error_sets_the_marker_and_another_error_none(self) -> None:
        self.quota_lane("rev-w")
        sent = self.lane("send", "rev-w", "error:insufficient balance", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        plain = self.lane("watch", "rev-w", "--timeout-min", "1", "--foreground")
        self.assertIn("settled on a harness error", plain.stdout, plain.stderr)
        self.assertNotIn("QUOTA", plain.stdout)
        self.assertEqual(self.markers(), [])
        sent = self.lane("send", "rev-w", f"error:{UNEXPLAINED}", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)
        done = self.lane("watch", "rev-w", "--timeout-min", "1", "--foreground")
        self.assertIn(f"QUOTA: {self.KEY} reports Google AI Ultra allowance", done.stdout, done.stderr)
        [marker] = self.markers()
        self.assertEqual(marker["source"], "watch")
        self.assertAlmostEqual(marker["until"], time.time() + 292 * 3600, delta=120)  # 12d 4h, held as given

    def test_explicit_flag_coordinator_quota_failure_recovery_omits_fallback(self) -> None:
        """Issue #130 AC5 (end-to-end Rex): a coordinator started on explicit flags without routing.toml gets a
        quota marker on failure, and wait's recovery omits --fallback and names what to do instead."""
        empty_cfg = self.tmp / "empty-config"
        empty_cfg.mkdir()
        started = self.lane(
            "start", "sub-exp", "--role", "coordinator", "--kind", "pi",
            "--model", "google-ai-ultra/gemini-4-neon", "--effort", "high",
            "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr + self.start_evidence("sub-exp"))
        done = self.lane(
            "send", "sub-exp", f"error:{ALLOWANCE}", "--until-file", str(self.tmp / "sub-result.md"),
            "--timeout-min", "1", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertIn(f"QUOTA: {self.KEY} reports Google AI Ultra allowance; marker set until",
                      done.stdout, done.stderr)
        self.assertNotIn("--fallback", done.stdout, f"wait suggested --fallback for unrouted coordinator:\n{done.stdout}")
        self.assertRegex(done.stdout, r"(?i)\bclose\b")
        self.assertRegex(done.stdout, r"(?i)(another route|--kind|explicit|reset)")
        self.assertRegex(done.stdout, r"(?i)never.*automatic")
        [marker] = self.markers()
        self.assertEqual((marker["key"], marker["lane"]), (self.KEY, "sub-exp"))


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
