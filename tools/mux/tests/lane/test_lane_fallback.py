#!/usr/bin/env python3
"""`lane start --role` along a role's route chain, and quota markers (issues #139, #221).

The routing table's chain, [[roles.<role>.routes]] (and the deprecated [roles.<role>.fallback], read as a chain of
two), its refusals, the route plan and its flags (--route N, --no-fallback, the retired --fallback), the walk that
skips an entry on a failed login check (here and on --machine) or an unexpired quota marker and stops on anything
else, its visibility (one FALLBACK: line, the start record's `route`, history, status, result), `lane route`, the
quota markers a wait or watch sets from Pi's structured error on Rex, the recovery they name, and `lane quota`.
Fakes only: the Herdr and Rex fakes of the other lane tests, fake harness CLIs; no live multiplexer, harness,
provider or user state is touched.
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
from test_lane_core import LifecycleTestCase, ROOT, assignment, lane_module, no_auto_prune, usage_rows  # noqa: E402
from test_lane_rex import LaneRexTestCase  # noqa: E402

# The review chain: a Pi subscription route first, Antigravity on its own subscription second.
REVIEW = """[[roles.review.routes]]
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
effort = "high"

[[roles.review.routes]]
kind = "agy"
model = "gemini-4-neon-high"
"""
# The same two routes in the deprecated shape (read for one release as a chain of two, with a warning).
LEGACY = """[roles.review]
kind = "pi"
model = "google-ai-ultra/gemini-4-neon"
effort = "high"

[roles.review.fallback]
kind = "agy"
model = "gemini-4-neon-high"
"""
# A third entry: Codex on its subscription.
CODEX = """
[[roles.review.routes]]
kind = "codex"
model = "gpt-6.1-sol"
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
    """[[roles.<role>.routes]]: an ordered chain of 1..MAX_CHAIN routes, never two identical; [roles.<role>] its
    one-route sugar; the deprecated [roles.<role>.fallback] read as entry 2; a metered fallback entry only when
    listed."""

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

    def fields(self, chain) -> list[tuple]:
        return [(route.kind, route.model, route.effort) for route in chain]

    def test_a_chain_is_read_in_order_and_one_route_is_its_sugar(self) -> None:
        chain = self.routing.load_table(self.table(REVIEW + CODEX))["review"]
        self.assertEqual(self.fields(chain), [("pi", "google-ai-ultra/gemini-4-neon", "high"),
                                              ("agy", "gemini-4-neon-high", None), ("codex", "gpt-6.1-sol", None)])
        self.assertEqual(self.fields(self.routing.load_table(self.table('[roles.review]\nkind = "agy"\n'))["review"]),
                         [("agy", None, None)])
        inline = self.routing.load_table(self.table('[roles.review]\nroutes = [{kind = "agy"}, {kind = "codex"}]\n'))
        self.assertEqual(self.fields(inline["review"]), [("agy", None, None), ("codex", None, None)])

    def test_a_legacy_fallback_is_read_as_a_chain_of_two_with_a_deprecation_warning(self) -> None:
        stderr = __import__("io").StringIO()
        path = self.table(LEGACY)
        with __import__("contextlib").redirect_stderr(stderr):
            chain = self.routing.load_table(path)["review"]
            self.routing.load_table(path)  # warned once per process
        self.assertEqual(self.fields(chain), self.fields(self.routing.load_table(self.table(REVIEW))["review"]))
        self.assertEqual(stderr.getvalue().count("deprecated"), 1, stderr.getvalue())
        self.assertIn(f"warning: {path}: [roles.review]: [roles.review.fallback] is deprecated and read as a chain of "
                      "two routes for this release only: move both routes to [[roles.review.routes]]", stderr.getvalue())

    def test_a_refused_legacy_fallback_is_named_as_written_and_not_warned_about(self) -> None:
        # The deprecated shape's fallback refusals name [roles.<role>.fallback], the section the user wrote, never
        # a [[roles.<role>.routes]] entry; and a table refused for it prints no deprecation warning first.
        primary = '[roles.review]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n[roles.review.fallback]\nkind = "pi"\n'
        for model, words in (("openrouter/vendor/model-b", "[roles.review.fallback]: metered route pi openrouter/"),
                             ("gemini-4-neon", "[roles.review.fallback]: a pi fallback is <provider>/<model>")):
            with self.subTest(model=model):
                stderr = __import__("io").StringIO()
                with __import__("contextlib").redirect_stderr(stderr), self.assertRaises(
                        self.errors.LaneError) as caught:
                    self.routing.load_table(self.table(primary + f'model = "{model}"\n'))
                self.assertIn(words, str(caught.exception))
                self.assertNotIn("routes]", str(caught.exception))
                self.assertEqual(stderr.getvalue(), "")

    def test_chain_refusals(self) -> None:
        primary = '[roles.review]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\neffort = "high"\n'
        entry = '[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n'
        cases = [
            # The deprecated shape keeps its own refusals.
            (primary + '[roles.review.fallback]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\n'
                       'effort = "high"\n', "identical to the role's own route"),
            (primary + '[roles.review.fallback]\nkind = "agy"\nmodel = "gemini-4-neon-high"\nfallback = "codex"\n',
             "unknown key(s) fallback"),
            (primary + '[roles.review.fallback]\nkind = "agy"\n[roles.review.fallback.fallback]\nkind = "codex"\n',
             "unknown key(s) fallback"),
            (primary + 'fallback = "agy"\n', "[roles.review.fallback] must be a table"),
            (primary + 'fallback = [{kind = "agy"}]\n', "[roles.review.fallback] must be a table"),
            # Both shapes in one role.
            (primary + entry, "mixes [[roles.review.routes]] with effort, kind, model"),
            ('[roles.review]\nkind = "agy"\nroutes = [{kind = "codex"}]\n', "mixes [[roles.review.routes]] with kind"),
            ('[roles.review.fallback]\nkind = "agy"\n\n' + entry, "mixes [[roles.review.routes]] with fallback"),
            # The chain's own.
            ('[roles.review]\nroutes = []\n', "routes must be a non-empty array of route tables"),
            ('[roles.review]\nroutes = "agy"\n', "routes must be a non-empty array of route tables"),
            ('[roles.review]\nroutes = [["agy"]]\n', "routes must be a non-empty array of route tables"),
            ("".join(f'[[roles.review.routes]]\nkind = "agy"\nmodel = "m{n}"\n' for n in range(7)),
             "7 routes: a chain has at most 6"),
            (entry + '[[roles.review.routes]]\nkind = "codex"\n' + entry,
             "[roles.review.routes] entry 3 is identical to entry 1"),
            (entry + '[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\nfallback = "codex"\n',
             "entry 2: unknown key(s) fallback"),
            (entry + '[[roles.review.routes]]\nkind = "agy"\n[roles.review.routes.fallback]\nkind = "codex"\n',
             "entry 2: unknown key(s) fallback"),
            (entry + '[[roles.review.routes]]\nkind = "agy"\nalternative = "codex"\n', "unknown key(s) alternative"),
            (entry + '[[roles.review.routes]]\nmodel = "x"\n', "kind is required"),
            (entry + '[[roles.review.routes]]\nkind = "gemini"\n', "unknown kind gemini"),
            (entry + '[[roles.review.routes]]\nkind = "agy"\neffort = "max"\n', "effort max is refused"),
            (entry + '[[roles.review.routes]]\nkind = "agy"\nmodel = ["a", "b"]\n', "model must be a non-empty string"),
            (entry + '[[roles.review.routes]]\nkind = "pi"\n', "a pi route needs a model"),
        ]
        # A Pi fallback entry is strictly <provider>/<model>, so its billing can be checked.
        cases += [(entry + f'[[roles.review.routes]]\nkind = "pi"\nmodel = "{model}"\n',
                   "entry 2: a pi fallback is <provider>/<model>")
                  for model in ("gemini-4-neon", "/gemini-4-neon", "google-ai-ultra/", " google-ai-ultra/gemini-4-neon",
                                "google-ai-ultra/gemini 4", "google-ai-ultra /gemini-4-neon")]
        # A metered provider (pay-per-use, Google's Gemini API, models.json) only when listed for the role.
        cases += [(entry + f'[[roles.review.routes]]\nkind = "pi"\nmodel = "{provider}/some-model"\n',
                   f"entry 2: metered route pi {provider}/some-model (provider {provider} is no subscription")
                  for provider in ("openrouter", "anthropic", "openai", "zai", "google",
                                   "google-vertex", "amazon-bedrock", "xai", "my-proxy", "OpenRouter")]
        for text, words in cases:
            with self.subTest(words=words, text=text):
                with self.assertRaises(self.errors.LaneError) as caught:
                    self.routing.load_table(self.table(text))
                self.assertIn(words, str(caught.exception))
        # A subscription Pi provider is a valid fallback entry (its case aside), so is a listed metered one; a
        # pay-per-use entry 1 stays allowed here (billing checks it when a start reaches it).
        listed = '[billing]\nmetered = "listed"\n[[billing.listed]]\nrole = "review"\nprovider = "zai"\nmodel = "m"\n'
        for model, extra in (("openai-codex/gpt-6.1-sol", ""), ("google-ai-ultra/gemini-4-carbon", ""),
                             ("OpenAI-Codex/gpt-6.1-sol", ""), ("zai/m", listed), ("zai/m:high", listed)):
            with self.subTest(model=model):
                allowed = self.routing.load_table(self.table(
                    extra + '[[roles.review.routes]]\nkind = "pi"\nmodel = "openrouter/some-model"\n'
                    f'[[roles.review.routes]]\nkind = "pi"\nmodel = "{model}"\n'))
                self.assertEqual(allowed["review"][1].model, model)

    def plan(self, path: Path, **flags: object):
        args = {"role": "review", "kind": None, "model": None, "effort": None, "route": None, "fallback": False,
                "no_fallback": False, "resume": None, **flags}
        return self.routing.plan(unittest.mock.Mock(**args), path)

    def test_the_plan_never_changes_args_and_says_how_it_walks(self) -> None:
        path = self.table(REVIEW)
        args = unittest.mock.Mock(role="review", kind=None, model=None, effort=None, route=None, fallback=False,
                                  no_fallback=False, resume=None)
        found = self.routing.plan(args, path)
        self.assertIsNone(args.kind)  # nothing taken yet: start takes the route it decides on
        self.assertEqual((found.mode, found.off_reason, found.pinned), ("auto", None, 0))
        self.assertEqual(found.line(0), f"role review: pi / google-ai-ultra/gemini-4-neon / high (from {path})")
        self.assertEqual(found.line(1), f"role review route 2/2: agy / gemini-4-neon-high (from {path})")
        pinned = self.plan(path, route=2)
        self.assertEqual((pinned.mode, pinned.off_reason, pinned.pinned), ("pinned", "--route 2", 1))
        self.assertEqual((self.plan(path, route=1).mode, self.plan(path, route=1).pinned), ("pinned", 0))
        self.assertEqual((self.plan(path, no_fallback=True).mode, self.plan(path, no_fallback=True).off_reason),
                         ("off", "--no-fallback"))
        # Explicit --model or --effort pin entry 1: no walk away from an explicit choice.
        explicit = self.plan(path, effort="medium")
        self.assertEqual((explicit.mode, explicit.primary.effort, explicit.routes[1].model),
                         ("off", "medium", "gemini-4-neon-high"))
        self.assertIn("explicit --effort pin route 1", explicit.off_reason)
        self.assertEqual(self.plan(path, resume="sess-1").mode, "off")  # a resume keeps its harness
        bare = self.table('[roles.review]\nkind = "agy"\n')
        self.assertEqual((self.plan(bare).mode, self.plan(bare).off_reason), ("off", "none declared"))

    def test_flag_refusals(self) -> None:
        path, bare = self.table(REVIEW), self.table('[roles.review]\nkind = "agy"\n')
        cases = (
            (path, {"route": 2, "no_fallback": True}, "exclude each other"),
            (path, {"role": None, "route": 2}, "need --role"),
            (path, {"role": None, "no_fallback": True}, "need --role"),
            (path, {"route": 2, "resume": "sess-1"}, "refused with --resume"),
            (path, {"no_fallback": True, "resume": "sess-1"}, "refused with --resume"),
            (path, {"route": 3}, "--route 3: role review's chain in"),
            (path, {"route": 0}, "has 2 route(s) (1..2)"),
            (bare, {"route": 2}, "has 1 route(s)"),
            (path, {"route": 2, "model": "x"}, "drop --kind, --model and --effort"),
            (path, {"route": 2, "kind": "pi"}, "drop --kind, --model and --effort"),
            # Retired: named, with what replaces it, with or without --role.
            (path, {"fallback": True}, "--fallback is retired (#221)"),
            (path, {"role": None, "fallback": True}, "--route N starts its entry N as it is"),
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
        path = Path(self.tmp.name) / "lane" / f"{lane}/.meta/lane.json"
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
        self.assertIn("Recovery, never automatic: lane reroute rev-a (it closes rev-a, runs lane start rev-a --role "
                      "review --cwd /w/tree --machine box2 walking the chain from route 2 on, and resends its existing "
                      "brief (/s/rev-a/brief-1.md, result /s/rev-a/result-1.md)).", text)
        self.assertNotIn("--wt-branch", text)
        self.assertTrue(text.endswith("result /s/rev-a/result-1.md))."), text)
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
        self.assertIn("lane reroute rev-n (it closes rev-n, runs lane start rev-n --role review --cwd /w/tree walking "
                      "the chain from route 2 on, and has no brief to resend (none from lane brief): send its prompt "
                      "again yourself).", text)
        self.assertNotIn("existing brief", text)
        # A lane started on --wt-branch: the restart keeps its branch (moved from test_lane_test_author.py, #155).
        self.record("rev-b", role="review", cwd="/w/wt-feat-x", branch="feat/x")
        text, _ = quota.on_failure("rev-b", ALLOWANCE, "wait")
        self.assertIn("runs lane start rev-b --role review --cwd /w/wt-feat-x --wt-branch feat/x walking", text)
        # On its chain's last entry, as this release records it or as a record from before the chains: no
        # further route, so no restart.
        for lane, fields in (("rev-f", {"route": {"index": 2, "of": 2, "skipped": []}}),
                             ("rev-l", {"fallback": {"primary": {"kind": "pi", "model": "google-ai-ultra/gemini-4-neon"},
                                                     "reason": "x"}})):
            with self.subTest(lane=lane):
                self.record(lane, role="review", cwd="/w/tree", model="openai-codex/gpt-6.1-sol", **fields)
                text, fields_ = quota.on_failure(lane, CHATGPT, "wait")
                self.assertEqual(fields_["quota"]["key"], "pi/openai-codex/gpt-6.1-sol")
                self.assertIn(f"{lane} ran on route 2/2, the last of role review's chain: there is no further one.",
                              text)
                self.assertNotIn(f"lane start {lane}", text)
        # On entry 2 of three: entry 3 is still ahead, so the restart is named.
        self.routing_table(REVIEW + CODEX)
        text, _ = quota.on_failure("rev-f", CHATGPT, "wait")
        self.assertIn("lane reroute rev-f (it closes rev-f, runs lane start rev-f --role review --cwd /w/tree walking "
                      "the chain from route 3 on", text)
        # A role that declares one route: none to restart on.
        self.routing_table('[roles.review]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\n')
        text, _ = quota.on_failure("rev-n", ALLOWANCE, "wait")
        self.assertIn("Role review declares one route in", text)
        self.assertNotIn("lane start rev-n", text)
        # [roles.review] removed since the lane started: never "route 1/0", never a restart --role would refuse.
        self.routing_table('[roles.writer]\nkind = "codex"\n')
        text, _ = quota.on_failure("rev-n", ALLOWANCE, "wait")
        self.assertNotIn("1/0", text)
        self.assertIn("Role review has no route ([roles.review]) in", text)
        self.assertIn("explicit --kind, --model and --effort", text)
        self.assertNotIn("lane start rev-n", text)
        # The table unreadable here: a lane on its chain's last entry, as its record says, still gets no restart...
        self.routing_table("[roles.review\n")
        for lane in ("rev-f", "rev-l"):
            with self.subTest(lane=lane, table="unreadable"):
                text, _ = quota.on_failure(lane, CHATGPT, "wait")
                self.assertIn(f"{lane} ran on route 2/2, the last of role review's chain when it started (the routing "
                              "table cannot be read here): there is no further one.", text)
                self.assertNotIn(f"lane start {lane}", text)
        # ...and one on entry 1 gets the restart only behind fixing the table, named with its error.
        text, _ = quota.on_failure("rev-n", ALLOWANCE, "wait")
        self.assertIn("The routing table cannot be read here, so a restart by --role would be refused until it is "
                      "fixed (", text)
        self.assertIn("unreadable routing table", text)
        self.assertIn("lane route review checks it. Recovery, never automatic: lane reroute rev-n (", text)

    def test_recovery_does_not_suggest_fallback_for_coordinator_without_route(self) -> None:
        """Issue #130 AC5: quota.recovery() never suggests a restart for a lane whose role has no route
        (coordinator started on explicit flags, with or without routing.toml), and names what to do instead."""
        quota = self.quota
        self.record("sub-exp", role="coordinator", orchestrate=True, depth=1, effort="high", cwd="/w/tree")
        rec = json.loads((Path(self.tmp.name) / "lane/sub-exp/.meta/lane.json").read_text())

        # 1. No routing.toml at all (default setUp config dir has none).
        for label, out in (
            ("recovery-missing-table", quota.recovery("sub-exp", rec)),
            ("on_failure-missing-table", quota.on_failure("sub-exp", ALLOWANCE, "wait")[0]),
        ):
            with self.subTest(case=label):
                self.assertNotIn("lane start sub-exp", out, f"{label}: suggested a restart without a route:\n{out}")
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
                self.assertNotIn("lane start sub-exp", out,
                                 f"{label}: suggested a restart without [roles.coordinator]:\n{out}")
                self.assertRegex(out, r"(?i)\bclose\b", out)
                self.assertRegex(out, r"(?i)(another route|--kind|explicit|reset)", out)

        # 3. Positive control: when [[roles.coordinator.routes]] declares a chain, recovery names the restart.
        self.routing_table(REVIEW.replace("roles.review", "roles.coordinator"))
        routed_out = quota.recovery("sub-exp", rec)
        self.assertIn("lane reroute sub-exp (it closes sub-exp, runs lane start sub-exp --role coordinator --cwd "
                      "/w/tree", routed_out)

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
        self.assertIn("was started without --role: no route chain applies", text)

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


class ChainStartTests(LifecycleTestCase):
    """The walk at start, on Herdr's fake: what it skips, what stops it, its flags and where it shows."""

    def setUp(self) -> None:
        super().setUp()
        (self.bin_dir / "pi").write_text(FAKE_PI)
        self.table = self.routing(REVIEW)

    def start(self, name: str, *flags: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("start", name, "--role", "review", "--cwd", str(self.cwd), *flags, **{**self.table, **env})

    def lane_record(self, name: str) -> dict:
        return json.loads((self.base / f"xdg/lane/{name}/.meta/lane.json").read_text())

    def events(self, name: str) -> list[dict]:
        """The lane's rows in the usage log (#234 B5: were its .events)."""
        return usage_rows(self.base / "xdg/lane", name)

    def mark(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("quota", *args, **{**self.table, **env})

    def test_a_usable_primary_starts_with_one_route_line_and_no_fallback(self) -> None:
        result = self.start("rev-a")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.count("role review"), 1)
        self.assertIn("role review: pi / google-ai-ultra/gemini-4-neon / high", result.stdout)
        self.assertNotIn("FALLBACK", result.stdout)
        self.assertIn("--kind pi", self.calls_of("agent start")[-1])
        self.assertNotIn("route", self.lane_record("rev-a"))
        self.assertNotIn("deprecated", result.stderr)

    def test_a_failed_primary_login_walks_on_says_so_and_records_it_everywhere(self) -> None:
        result = self.start("rev-a", FAKE_PI_LOGIN="not_ready")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "
                      'gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (login check failed: pi '
                      'is not logged in: {"status": "not_ready"}', result.stdout)
        self.assertEqual(result.stdout.count("FALLBACK"), 1)
        self.assertEqual(result.stdout.count("role review route 2/2: agy / gemini-4-neon-high"), 1)
        self.assertFalse(any(line.startswith("role review: pi") for line in result.stdout.splitlines()))  # once
        self.assertIn("login ok (agy)", result.stdout)
        start = self.calls_of("agent start")[-1]
        self.assertIn("--kind agy", start)
        self.assertTrue(start.endswith("--model gemini-4-neon-high"), start)
        record = self.lane_record("rev-a")
        self.assertEqual((record["kind"], record["model"], record["role"]), ("agy", "gemini-4-neon-high", "review"))
        self.assertNotIn("effort", record)
        self.assertNotIn("fallback", record)
        self.assertEqual((record["route"]["index"], record["route"]["of"]), (2, 2))
        [skip] = record["route"]["skipped"]
        self.assertEqual(skip["route"], {"kind": "pi", "model": "google-ai-ultra/gemini-4-neon", "effort": "high"})
        self.assertIn("login check failed", skip["reason"])
        # The usage log's start row names the harness that started; the route stays in the start record (above) and
        # status (#234 B5: the per-lane history row that repeated it is gone with .events).
        [started] = [row for row in self.events("rev-a") if row["ev"] == "start"]
        self.assertEqual(started["kind"], "agy")
        shown = ("FALLBACK of role review: route 2/2, skipped pi / google-ai-ultra/gemini-4-neon / high (login check "
                 "failed")
        status = self.run_tool("status", "--all")
        self.assertIn(f"  route: {shown}", status.stdout, status.stderr)
        rows = json.loads(self.run_tool("status", "--all", "--json").stdout)
        self.assertEqual(rows[0]["route"]["index"], 2)
        result_file = self.result_file("RESULT: done\n")
        shown_result = self.run_tool("result", "rev-a", "--file", str(result_file))
        self.assertIn(f"route: {shown}", shown_result.stdout, shown_result.stderr)
        self.assertIn("on route 2/2 of role review, skipped pi/google-ai-ultra/gemini-4-neon/high",
                      (self.base / "xdg/lane/rev-a/.meta/log").read_text())

    def test_a_record_from_before_the_chains_still_shows_its_fallback(self) -> None:
        # A lane started by the former single fallback keeps `fallback` in its record: status reads it as entry 2.
        self.assertEqual(self.start("rev-o", FAKE_PI_LOGIN="not_ready").returncode, 0)
        path = self.base / "xdg/lane/rev-o/.meta/lane.json"
        record = json.loads(path.read_text())
        del record["route"]
        record["fallback"] = {"primary": {"kind": "pi", "model": "google-ai-ultra/gemini-4-neon"}, "reason": "old"}
        path.write_text(json.dumps(record))
        status = self.run_tool("status", "--all")
        self.assertIn("  route: FALLBACK of role review: route 2/2, skipped pi / google-ai-ultra/gemini-4-neon (old)",
                      status.stdout, status.stderr)

    def test_the_legacy_shape_walks_as_a_chain_of_two_with_a_warning(self) -> None:
        result = self.start("rev-l", FAKE_PI_LOGIN="not_ready", **self.routing(LEGACY))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "
                      "gemini-4-neon-high: skipped", result.stdout)
        self.assertIn("[roles.review.fallback] is deprecated", result.stderr)
        self.assertEqual(self.lane_record("rev-l")["route"]["index"], 2)

    def test_no_walk_for_a_bad_model_a_missing_cli_or_without_permission(self) -> None:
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
                self.assertFalse((self.base / "xdg/lane/rev-z/.meta/lane.json").exists())

    def test_an_error_after_a_skip_stops_the_walk_naming_both(self) -> None:
        # Entry 1 (agy) is logged out: skipped; entry 2 (pi) fails its check for another reason: the start stops
        # there, naming the skip and the failure, and never reaches entry 3.
        table = self.routing('[[roles.review.routes]]\nkind = "agy"\nmodel = "gemini-4-neon-high"\n\n'
                             '[[roles.review.routes]]\nkind = "pi"\nmodel = "google-ai-ultra/gemini-4-neon"\n' + CODEX)
        result = self.start("rev-z", FAKE_LOGIN="false", FAKE_PI_LOGIN="invalid", **table)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("role review: skipped agy / gemini-4-neon-high (login check failed: agy is not logged in",
                      result.stderr)
        self.assertIn("and route 2/3 pi / google-ai-ultra/gemini-4-neon fails: pi: login check failed (exit 2, no "
                      "logged-out answer)", result.stderr)
        self.assertNotIn("FALLBACK", result.stdout)
        self.assertNotIn("role review", result.stdout)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/rev-z/.meta/lane.json").exists())

    def test_every_entry_skipped_stops_naming_each_reason(self) -> None:
        result = self.start("rev-z", FAKE_PI_LOGIN="not_ready", FAKE_LOGIN="false")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("role review: every route of its chain is skipped: pi / google-ai-ultra/gemini-4-neon / high "
                      "(login check failed: pi is not logged in", result.stderr)
        self.assertIn("; agy / gemini-4-neon-high (login check failed: agy is not logged in", result.stderr)
        self.assertIn("nothing was started", result.stderr)
        # Never announced: FALLBACK: and its route line come only once an entry's own check passed.
        self.assertNotIn("FALLBACK", result.stdout)
        self.assertNotIn("role review", result.stdout)
        self.assertEqual(self.calls_of("tab create"), [])
        self.assertFalse((self.base / "xdg/lane/rev-z/.meta/lane.json").exists())

    def test_a_three_route_chain_skips_every_marked_entry_on_one_fallback_line(self) -> None:
        table = self.routing(REVIEW + CODEX)
        self.assertEqual(self.mark("mark", "review", "--hours", "1", **table).returncode, 0)
        self.assertEqual(self.mark("mark", "agy/gemini-4-neon-high", "--hours", "2", **table).returncode, 0)
        result = self.start("rev-c", **table)
        self.assertEqual(result.returncode, 0, result.stderr)
        [line] = [line for line in result.stdout.splitlines() if "FALLBACK" in line]
        self.assertRegex(line, r"^FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 3/3 codex "
                               r"/ gpt-6\.1-sol: skipped pi / google-ai-ultra/gemini-4-neon / high \(quota marker "
                               r"pi/google-ai-ultra/gemini-4-neon until .*\); agy / gemini-4-neon-high \(quota marker "
                               r"agy/gemini-4-neon-high until .*\)$")
        self.assertNotIn("pi auth check", self.calls.read_text())  # marked entries are not even checked
        self.assertNotIn("agy models", self.calls.read_text())
        self.assertEqual([item["route"]["kind"] for item in self.lane_record("rev-c")["route"]["skipped"]],
                         ["pi", "agy"])
        # Every entry marked: the start stops, naming each, and creates nothing.
        self.assertEqual(self.mark("mark", "codex/gpt-6.1-sol", "--hours", "1", **table).returncode, 0)
        refused = self.start("rev-d", **table)
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("every route of its chain is skipped", refused.stderr)
        self.assertEqual(refused.stderr.count("quota marker"), 3, refused.stderr)
        self.assertFalse((self.base / "xdg/lane/rev-d/.meta/lane.json").exists())

    def test_route_n_takes_that_entry_as_it_is_without_checking_the_others(self) -> None:
        result = self.start("rev-f", "--route", "2")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "
                      "gemini-4-neon-high: --route 2", result.stdout)
        self.assertNotIn("pi auth check", self.calls.read_text())
        self.assertEqual(self.lane_record("rev-f")["route"], {"index": 2, "of": 2, "skipped": [], "by": "--route 2"})
        # A marker on the pinned entry is only warned about; --route 1 is entry 1, reported as no fallback.
        self.assertEqual(self.mark("mark", "agy/gemini-4-neon-high", "--hours", "1").returncode, 0)
        marked = self.start("rev-g", "--route", "2")
        self.assertEqual(marked.returncode, 0, marked.stderr)
        self.assertIn("warning: quota marker agy/gemini-4-neon-high until ", marked.stdout)
        self.assertIn("names this route; starting it anyway (--route 2)", marked.stdout)
        first = self.start("rev-h", "--route", "1")
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertNotIn("FALLBACK", first.stdout)
        self.assertNotIn("route", self.lane_record("rev-h"))

    def test_flag_refusals_create_nothing(self) -> None:
        for flags, words in ((("--route", "2", "--no-fallback"), "not allowed with argument"),
                             (("--route", "2", "--resume", "sess-1"), "refused with --resume"),
                             (("--no-fallback", "--resume", "sess-1"), "refused with --resume"),
                             (("--route", "2", "--model", "x"), "drop --kind, --model and --effort"),
                             (("--route", "3",), "has 2 route(s)"),
                             (("--route", "two"), "invalid int value"),
                             (("--fallback",), "--fallback is retired (#221)")):
            with self.subTest(flags=flags):
                result = self.start("rev-z", *flags)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(words, result.stderr)
                self.assertEqual(self.calls_of("tab create"), [])
                self.assertFalse((self.base / "xdg/lane/rev-z/.meta/lane.json").exists())
        alone = self.run_tool("start", "rev-z", "--kind", "pi", "--model", "a/b", "--route", "2", "--cwd",
                              str(self.cwd))
        self.assertIn("need --role", alone.stderr)

    def test_a_quota_marker_skips_until_it_expires_or_is_cleared(self) -> None:
        marked = self.mark("mark", "review", "--hours", "1")
        self.assertEqual(marked.returncode, 0, marked.stderr)
        self.assertIn("pi/google-ai-ultra/gemini-4-neon: marked out of quota until", marked.stdout)
        self.assertIn("lane start --role skips that route in its role's chain until then", marked.stdout)
        listed = self.mark()
        self.assertIn("pi/google-ai-ultra/gemini-4-neon  until", listed.stdout)
        self.assertIn("set by mark", listed.stdout)
        result = self.start("rev-q")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("-> route 2/2 agy / gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (quota "
                      "marker pi/google-ai-ultra/gemini-4-neon until", result.stdout)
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
        # A role names its primary route's marker (entry 1 of its chain).
        self.assertEqual(self.mark("mark", "review", "--hours", "1").returncode, 0)
        by_role = self.mark("clear", "review")
        self.assertEqual(by_role.returncode, 0, by_role.stderr)
        self.assertIn("pi/google-ai-ultra/gemini-4-neon: quota marker cleared", by_role.stdout)
        self.assertEqual(json.loads(self.mark("list", "--json").stdout), [])

    def test_route_shows_each_chain_and_the_entry_a_start_takes_now_read_only(self) -> None:
        listed = ('[billing]\nmetered = "listed"\n[[billing.listed]]\nrole = "review"\nprovider = "openrouter-alt"\n'
                  'model = "vendor/model-a"\n\n')
        table = self.routing(listed + REVIEW + '\n[[roles.review.routes]]\nkind = "pi"\n'
                             'model = "openrouter-alt/vendor/model-a"\n\n[roles.writer]\nkind = "claude"\n'
                             '\n[roles.ops]\nkind = "pi"\nmodel = "zai/glm-5"\n')
        before = sorted(str(path) for path in self.base.rglob("*"))
        shown = self.run_tool("route", **table)
        self.assertEqual(shown.returncode, 0, shown.stderr)
        self.assertIn("role review (", shown.stdout)
        self.assertIn("  1. pi / google-ai-ultra/gemini-4-neon / high  [subscription]  eligible <- next", shown.stdout)
        self.assertIn("  3. pi / openrouter-alt/vendor/model-a  [metered, allowed]  eligible", shown.stdout)
        self.assertIn("a start --role review now takes entry 1", shown.stdout)
        self.assertIn("role writer (", shown.stdout)
        # ops' only route is metered and unlisted: a start stops on billing, which route names.
        self.assertIn("  1. pi / zai/glm-5  [metered, refused: metered route pi zai/glm-5", shown.stdout)
        self.assertIn("a start --role ops now stops: entry 1 is refused by billing", shown.stdout)
        self.assertEqual(sorted(str(path) for path in self.base.rglob("*")), before)  # nothing written
        # Entries 1 and 2 marked: entry 3, the listed metered one, is the next.
        self.assertEqual(self.mark("mark", "review", "--hours", "1", **table).returncode, 0)
        self.assertEqual(self.mark("mark", "agy/gemini-4-neon-high", "--until-cleared", **table).returncode, 0)
        [view] = json.loads(self.run_tool("route", "review", "--json", **table).stdout)
        self.assertEqual((view["role"], view["next"], view["stops"]), ("review", 3, None))
        self.assertEqual([row["eligible"] for row in view["routes"]], [False, False, True])
        self.assertEqual(view["routes"][1]["marker"]["key"], "agy/gemini-4-neon-high")
        self.assertIsNone(view["routes"][1]["marker"]["until"])
        self.assertTrue(view["routes"][1]["why"].startswith("skipped: quota marker until cleared"))
        self.assertEqual(view["routes"][2]["billing"]["verdict"], "allowed")
        self.assertTrue(view["routes"][2]["billing"]["metered"])
        missing = self.run_tool("route", "coordinator", **table)
        self.assertEqual(missing.returncode, 1)
        self.assertIn("starts on explicit --kind, --model and --effort, with no chain", missing.stderr)
        # No table at all: the error is lane route's own, never start's "--role needs a routing table".
        for role in ((), ("review",)):
            with self.subTest(role=role):
                none = self.run_tool("route", *role, **self.routing(None))
                self.assertEqual(none.returncode, 1, none.stdout)
                self.assertIn("lane route: no routing table on this machine to show: ", none.stderr)
                self.assertIn("does not exist: copy tools/mux/routing.example.toml", none.stderr)
                self.assertNotIn("--role needs", none.stderr)

    def test_a_resume_with_role_never_switches_under_a_marker_or_a_failed_login(self) -> None:
        self.assertEqual(self.mark("mark", "review", "--hours", "1").returncode, 0)
        result = self.start("rev-r", "--resume", "sess-1", FAKE_PI_LOGIN="not_ready")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("warning: quota marker pi/google-ai-ultra/gemini-4-neon until", result.stdout)
        self.assertIn("(--resume keeps its harness)", result.stdout)
        self.assertIn("pi is not logged in", result.stderr)
        self.assertNotIn("FALLBACK", result.stdout + result.stderr)
        self.assertNotIn("agy models", self.calls.read_text())
        self.assertFalse((self.base / "xdg/lane/rev-r/.meta/lane.json").exists())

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
        path = self.lanes / f"{name}/.meta/lane.json"
        record = json.loads(path.read_text())
        record.update(role="review", brief=str(self.tmp / "brief.md"), brief_result=str(self.tmp / "result.md"))
        path.write_text(json.dumps(record))
        return record

    def markers(self) -> list[dict]:
        return [json.loads(path.read_text()) for path in sorted((self.lanes / ".quota").glob("*.json"))]

    def test_a_wait_on_a_quota_error_sets_the_marker_and_the_next_role_start_skips_it(self) -> None:
        """The whole loop: wait -> marker -> the next `start --role review` skips the marked entry 1 for entry 2
        -> `quota clear` with the printed key lifts it."""
        record = self.quota_lane("rev-p")
        self.assertEqual((record["backend"], record["model"]), ("rex", "google-ai-ultra/gemini-4-neon"))
        self.name_result("rev-p", self.tmp / "result.md")
        done = self.lane("send", "rev-p", f"error:{ALLOWANCE}",
                         "--timeout-min", "1")
        self.assertIn("settled on a harness error", done.stdout, done.stderr)
        self.assertIn(f"QUOTA: {self.KEY} reports Google AI Ultra allowance; marker set until", done.stdout)
        self.assertIn(f"(lane quota clear {self.KEY} lifts it)", done.stdout)
        self.assertIn(f"Recovery, never automatic: lane reroute rev-p (it closes rev-p, runs lane start rev-p --role "
                      f"review --cwd {shlex.quote(record['cwd'])} walking the chain from route 2 on, and resends its "
                      f"existing brief ({self.tmp / 'brief.md'}, result {self.tmp / 'result.md'})).", done.stdout)
        [marker] = self.markers()
        self.assertEqual((marker["key"], marker["source"], marker["lane"]), (self.KEY, "wait", "rev-p"))
        self.assertAlmostEqual(marker["until"], time.time() + 5 * 3600 + 18 * 60, delta=120)
        # The failure in the lane's assignment record, which reroute reads (#234 B5: was a .events row).
        failure = assignment(self.lanes, "rev-p")["failure"]
        self.assertEqual(failure["quota"]["key"], self.KEY)
        self.assertEqual([row["outcome"] for row in usage_rows(self.lanes, "rev-p") if row["ev"] == "deliver"],
                         ["failed"])
        # The next start of the role skips to entry 2, without checking the marked primary.
        nxt = self.lane("start", "rev-q", "--role", "review", "--cwd", str(self.cwd), "--share-cwd",
                        FAKE_AGENT_MODE="idle")
        self.assertEqual(nxt.returncode, 0, nxt.stdout + nxt.stderr + self.start_evidence("rev-q"))
        self.assertIn(f"FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / "
                      f"gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (quota marker {self.KEY} "
                      "until", nxt.stdout)
        started = self.record("rev-q")
        self.assertEqual((started["kind"], started["model"], started["route"]["skipped"][0]["route"]["kind"]),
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
        self.name_result("rev-t", self.tmp / "result.md")
        done = self.lane("send", "rev-t", "say:API Error: 429 quota exceeded", "--timeout-min", "1")
        self.assertIn("settled on a harness error", done.stdout, done.stderr)
        self.assertIn("API Error: 429 quota exceeded", done.stdout)
        self.assertNotIn("QUOTA", done.stdout)
        self.assertEqual(self.markers(), [])

    def test_a_pi_lane_without_a_model_sets_no_dead_marker(self) -> None:
        # No --model, no route key. A pi start without one is refused since #160, so this is a lane recorded
        # without one (an older start): its record loses the model it started with.
        self.start("rev-m", kind="pi", model="google-ai-ultra/gemini-4-neon")
        path = self.lanes / "rev-m/.meta/lane.json"
        record = json.loads(path.read_text())
        del record["model"]
        path.write_text(json.dumps(record))
        self.name_result("rev-m", self.tmp / "result.md")
        done = self.lane("send", "rev-m", f"error:{ALLOWANCE}",
                         "--timeout-min", "1")
        self.assertIn("QUOTA: pi reports Google AI Ultra allowance; no marker set", done.stdout, done.stderr)
        self.assertNotIn("quota clear pi ", done.stdout)
        self.assertEqual(self.markers(), [])
        self.assertEqual(assignment(self.lanes, "rev-m")["failure"]["quota"], {"key": None, "error": "no model recorded"})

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
        quota marker on failure, and wait's recovery names no restart and says what to do instead."""
        empty_cfg = self.tmp / "empty-config"
        empty_cfg.mkdir()
        started = self.lane(
            "start", "sub-exp", "--role", "coordinator", "--kind", "pi",
            "--model", "google-ai-ultra/gemini-4-neon", "--effort", "high",
            "--cwd", str(self.cwd), FAKE_AGENT_MODE="idle", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr + self.start_evidence("sub-exp"))
        self.name_result("sub-exp", self.tmp / "sub-result.md")
        done = self.lane(
            "send", "sub-exp", f"error:{ALLOWANCE}",
            "--timeout-min", "1", XDG_CONFIG_HOME=str(empty_cfg),
        )
        self.assertIn(f"QUOTA: {self.KEY} reports Google AI Ultra allowance; marker set until",
                      done.stdout, done.stderr)
        self.assertNotIn("lane start sub-exp", done.stdout,
                         f"wait suggested a restart for an unrouted coordinator:\n{done.stdout}")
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
