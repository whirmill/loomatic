#!/usr/bin/env python3
"""forge-task [tests] policy, glob matching, PR record validation, file-list and mixed-commit checks,
and ready/finish enforcement (issue #28).

Hermetic only: temporary git repositories with bare remotes and the fake gh/wt of test_forge_task.py;
no GitHub network calls and no real user state.
"""
from __future__ import annotations

import contextlib
import json
import os
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

from test_forge_task import (  # noqa: E402
    CONFIG, FAKE_GH, FAKE_HERDR, FAKE_REX, FAKE_SSH, FAKE_WT, PROJECT, ROOT, TOOL, load_tool,
)

TESTS_TOML = """[tests]
policy = "required"
test_paths = ["tests/**", "scripts/test_*", "**/conftest.py"]
doc_paths = ["docs/**", "README.md"]
"""

VALID_INDEPENDENT_BODY = """## Summary

Implements feature X.

## Test authoring
- Mode: independent
- Author: tests-x (pi google-ai-ultra/gemini-4-neon high)
- Vendor: anthropic -> google
- Kill-check: uv run pytest scripts/test_x.py (fails on base by assertion, passes on head)
"""


class PolicyAndGlobTests(unittest.TestCase):
    """[tests] policy parsing, Repo.tests wiring and repository-relative glob matching."""

    def setUp(self) -> None:
        self.testing = load_tool("testing")
        self.core = load_tool("core")
        self.policy_mod = load_tool("policy")

    def test_parse_policy_valid_and_absent(self) -> None:
        self.assertIsNone(self.testing.parse_policy(None))
        parsed = self.testing.parse_policy({
            "policy": "required", "test_paths": ["scripts/test_*"], "doc_paths": ["docs/**"],
        })
        self.assertEqual(parsed, self.testing.TestPolicy(
            policy="required",
            test_paths=("scripts/test_*",),
            doc_paths=("docs/**",),
        ))
        # doc_paths is optional and defaults to empty tuple.
        no_docs = self.testing.parse_policy({"policy": "required", "test_paths": ["tests/**"]})
        self.assertEqual(no_docs.doc_paths, ())

    def test_parse_policy_refusals(self) -> None:
        cases = (
            "required",
            ["scripts/test_*"],
            {},
            {"policy": "required", "test_paths": ["tests/**"], "unknown": True},
            {"test_paths": ["tests/**"]},
            {"policy": "optional", "test_paths": ["tests/**"]},
            {"policy": 1, "test_paths": ["tests/**"]},
            {"policy": "required"},
            {"policy": "required", "test_paths": []},
            {"policy": "required", "test_paths": "tests/**"},
            {"policy": "required", "test_paths": [123]},
            {"policy": "required", "test_paths": [""]},
            {"policy": "required", "test_paths": ["   "]},
            {"policy": "required", "test_paths": ["/abs/test_*"]},
            {"policy": "required", "test_paths": ["tests/**"], "doc_paths": "docs/**"},
            {"policy": "required", "test_paths": ["tests/**"], "doc_paths": [42]},
            {"policy": "required", "test_paths": ["tests/**"], "doc_paths": [""]},
            {"policy": "required", "test_paths": ["tests/**"], "doc_paths": ["/docs/**"]},
        )
        for data in cases:
            with self.subTest(data=data):
                with self.assertRaises(self.core.Stop):
                    self.testing.parse_policy(data)

    def test_repository_forge_toml_policy_is_valid_and_matches_expected_paths(self) -> None:
        data = tomllib.loads((ROOT / ".agents/forge.toml").read_text())
        policy = self.testing.parse_policy(data.get("tests"))
        self.assertIsNotNone(policy)
        self.assertEqual(policy.policy, "required")
        for path in ("scripts/test_forge_task.py", "scripts/conftest.py", "scripts/fake_rex.py",
                     "scripts/mux_fixture.py", "scripts/fake_mux_fixtures.py"):
            self.assertTrue(self.testing.matches(path, policy.test_paths), path)
        for path in ("docs/orchestration.md", "docs/sub/guide.md", "README.md", "AGENTS.md", "THIRD_PARTY_NOTICES.md"):
            self.assertTrue(self.testing.matches(path, policy.doc_paths), path)
        for path in ("scripts/bootstrap.py", "mux/lib/mux_lane/routing.py", "skills/forge-pr-workflow/SKILL.md"):
            self.assertFalse(self.testing.matches(path, policy.test_paths), path)
            self.assertFalse(self.testing.matches(path, policy.doc_paths), path)

    def test_repository_forge_toml_matches_docs_and_test_helpers(self) -> None:
        # carbon-a #9: root/sub-directory docs and test-only helper modules are classified by [tests] patterns.
        data = tomllib.loads((ROOT / ".agents/forge.toml").read_text())
        policy = self.testing.parse_policy(data.get("tests"))
        self.assertIsNotNone(policy)
        extra_docs = [
            "CONTRIBUTING.md", "SECURITY.md", "LICENSE",
            "llm-catalog/README.md", "pi/project-resources/README.md",
            "skills/api-probes/PROVENANCE.md",
        ]
        for path in extra_docs:
            with self.subTest(doc_path=path):
                self.assertTrue(self.testing.matches(path, policy.doc_paths), f"{path} should match doc_paths")
        try:
            self.testing.check_files(policy, "docs-only", extra_docs)
        except self.core.Stop as error:
            self.fail(f"docs-only check_files rejected valid docs: {error}")

        test_helpers = [
            "scripts/lane_markers.py", "scripts/lane_markers.mjs", "scripts/bytecode_snapshot.py",
        ]
        for path in test_helpers:
            with self.subTest(test_path=path):
                self.assertTrue(self.testing.matches(path, policy.test_paths), f"{path} should match test_paths")
        try:
            self.testing.check_files(policy, "test-only", test_helpers)
        except self.core.Stop as error:
            self.fail(f"test-only check_files rejected valid test helpers: {error}")

        for prod in ("scripts/bootstrap.py", "mux/lib/mux_lane/routing.py"):
            self.assertFalse(self.testing.matches(prod, policy.doc_paths), prod)
            self.assertFalse(self.testing.matches(prod, policy.test_paths), prod)

    def test_make_repo_wires_tests_policy(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ft-repo-") as tmp:
            root = Path(tmp)
            data = tomllib.loads(CONFIG + TESTS_TOML)
            repo = self.policy_mod.make_repo(data, None, root, "refs/remotes/origin/main", "origin/main@abc")
            self.assertIsNotNone(repo.tests)
            self.assertEqual(repo.tests.policy, "required")
            plain = self.policy_mod.make_repo(tomllib.loads(CONFIG), None, root, "refs/remotes/origin/main", "defaults")
            self.assertIsNone(plain.tests)

    def test_glob_regex_and_matches_semantics(self) -> None:
        matches = self.testing.matches
        # Whole-path matching.
        self.assertTrue(matches("README.md", ("README.md",)))
        self.assertFalse(matches("sub/README.md", ("README.md",)))
        self.assertFalse(matches("README.md.bak", ("README.md",)))
        # * and ? stay within a directory.
        self.assertTrue(matches("scripts/test_a.py", ("scripts/test_*",)))
        self.assertFalse(matches("scripts/test_a/b.py", ("scripts/test_*",)))
        self.assertFalse(matches("scripts/sub/test_a.py", ("scripts/test_*",)))
        self.assertFalse(matches("scripts/sub/a.py", ("scripts/*.py",)))
        self.assertTrue(matches("a/x/c", ("a/?/c",)))
        self.assertFalse(matches("a/xy/c", ("a/?/c",)))
        self.assertFalse(matches("a///c", ("a/?/c",)))
        # **/ matches zero or more directories.
        self.assertTrue(matches("conftest.py", ("**/conftest.py",)))
        self.assertTrue(matches("scripts/conftest.py", ("**/conftest.py",)))
        self.assertTrue(matches("a/b/c/conftest.py", ("**/conftest.py",)))
        self.assertFalse(matches("myconftest.py", ("**/conftest.py",)))
        self.assertTrue(matches("a/b.py", ("a/**/b.py",)))
        self.assertTrue(matches("a/x/y/b.py", ("a/**/b.py",)))
        # ** matches anything including /.
        self.assertTrue(matches("docs/a.md", ("docs/**",)))
        self.assertTrue(matches("docs/a/b/c.md", ("docs/**",)))
        self.assertFalse(matches("other/docs/a.md", ("docs/**",)))
        # Regex metacharacters are treated literally.
        self.assertTrue(matches("a+b(1)[x].py", ("a+b(1)[x].py",)))
        self.assertFalse(matches("aab1x_py", ("a+b(1)[x].py",)))
        self.assertFalse(matches("a+b(1)[x]_py", ("a+b(1)[x].py",)))
        self.assertFalse(matches("anything", ()))


class RecordParserAndValidatorTests(unittest.TestCase):
    """record_fields(body) and check_record(fields): modes, exemptions, vendors, placeholders."""

    def setUp(self) -> None:
        self.testing = load_tool("testing")
        self.core = load_tool("core")

    def test_record_fields_parses_section_bullets_case_and_backticks(self) -> None:
        body = (
            "# Title\n\n"
            "Mode: ignored-before-section\n\n"
            "## TEST AUTHORING\n"
            "- Mode: `post-impl`\n"
            "* Author: tests-28 (`agy/gemini-4-neon-high`)\n"
            "Vendor: `Anthropic -> Google`\n"
            "Kill-check: `uv run pytest scripts/test_x.py`\n"
            "Unknown-Key: ignored\n"
            "Plain prose line without colon.\n"
            "## Notes\n"
            "Exemption: docs-only\n"
        )
        fields = self.testing.record_fields(body)
        self.assertEqual(fields, {
            "mode": "post-impl",
            "author": "tests-28 (`agy/gemini-4-neon-high`)",
            "vendor": "Anthropic -> Google",
            "kill-check": "uv run pytest scripts/test_x.py",
        })

    def test_record_fields_refuses_missing_duplicate_section_or_duplicate_key(self) -> None:
        for body in (
            "## Summary\nNo test authoring section here.\n",
            "## Test authoring\nExemption: docs-only\n## Test authoring\nExemption: docs-only\n",
            "## Test authoring\nMode: independent\nmode: post-impl\n",
        ):
            with self.subTest(body=body):
                with self.assertRaises(self.core.Stop):
                    self.testing.record_fields(body)

    def test_check_record_modes_and_vendor_rules(self) -> None:
        for mode in ("independent", "post-impl"):
            with self.subTest(mode=mode):
                result = self.testing.check_record({
                    "mode": mode,
                    "author": "tests-1 (pi google-ai-ultra/gemini-4-neon)",
                    "vendor": "Anthropic -> Google (claude -> pi)",
                    "kill-check": "uv run pytest scripts/test_x.py",
                })
                self.assertEqual(result, ("mode", mode))

        # Same vendor requires Same-vendor-approval.
        same = {
            "mode": "independent",
            "author": "tests-1 (claude)",
            "vendor": "anthropic -> anthropic",
            "kill-check": "uv run pytest scripts/test_x.py",
        }
        with self.assertRaises(self.core.Stop):
            self.testing.check_record(same)
        with self.assertRaises(self.core.Stop):
            self.testing.check_record({**same, "same-vendor-approval": "TBD"})
        self.assertEqual(
            self.testing.check_record({**same, "same-vendor-approval": "Owner approved in issue #28"}),
            ("mode", "independent"),
        )

        # Invalid modes, missing required fields, bad vendor syntax, both/neither Mode & Exemption.
        invalid = (
            {},
            {"mode": "independent", "exemption": "docs-only", "author": "a", "vendor": "anthropic -> google",
             "kill-check": "pytest"},
            {"mode": "manual", "author": "a", "vendor": "anthropic -> google", "kill-check": "pytest"},
            {"mode": "independent", "vendor": "anthropic -> google", "kill-check": "pytest"},
            {"mode": "independent", "author": "a", "kill-check": "pytest"},
            {"mode": "independent", "author": "a", "vendor": "anthropic -> google"},
            {"mode": "independent", "author": "a", "vendor": "anthropic", "kill-check": "pytest"},
            {"mode": "independent", "author": "a", "vendor": "anthropic => google", "kill-check": "pytest"},
            {"mode": "independent", "author": "a", "vendor": "claude -> gemini", "kill-check": "pytest"},
            {"mode": "independent", "author": "a", "vendor": "anthropic -> deepseek", "kill-check": "pytest"},
        )
        for fields in invalid:
            with self.subTest(fields=fields):
                with self.assertRaises(self.core.Stop):
                    self.testing.check_record(fields)

    def test_check_record_every_exemption_and_required_fields(self) -> None:
        valid = (
            ({"exemption": "docs-only"}, ("exemption", "docs-only")),
            ({"exemption": "test-only"}, ("exemption", "test-only")),
            ({"exemption": "pure-refactor", "tests": "uv run pytest scripts/test_x.py (12 passed)"},
             ("exemption", "pure-refactor")),
            ({"exemption": "config-or-pin", "reason": "Contract prose re-pin only"},
             ("exemption", "config-or-pin")),
            ({"exemption": "emergency", "reason": "Hotfix for broken CI", "follow-up": "Tracked in #99"},
             ("exemption", "emergency")),
            ({"exemption": "lone-root", "kill-check": "uv run pytest scripts/test_x.py",
              "review": "Reviewed by owner on PR #31"},
             ("exemption", "lone-root")),
        )
        for fields, expected in valid:
            with self.subTest(fields=fields):
                self.assertEqual(self.testing.check_record(fields), expected)

        invalid = (
            {"exemption": "small-change"},
            {"exemption": "pure-refactor"},
            {"exemption": "config-or-pin"},
            {"exemption": "emergency", "reason": "Hotfix"},
            {"exemption": "emergency", "follow-up": "#99"},
            {"exemption": "emergency", "reason": "Hotfix", "follow-up": "later without issue number"},
            {"exemption": "lone-root", "kill-check": "pytest"},
            {"exemption": "lone-root", "review": "owner"},
        )
        for fields in invalid:
            with self.subTest(fields=fields):
                with self.assertRaises(self.core.Stop):
                    self.testing.check_record(fields)

    def test_placeholders_are_refused_while_real_values_pass(self) -> None:
        placeholders = (
            "", "pending", "Pending CI", "TBD", "tbd later", "TODO", "todo: add",
            "n/a", "N/A", "none", "None", "-", "---", "<author>", "run <cmd> here",
        )
        for bad in placeholders:
            with self.subTest(placeholder=bad):
                with self.assertRaises(self.core.Stop):
                    self.testing.check_record({"exemption": "config-or-pin", "reason": bad})
        # Whitespace-only value parsed from a PR body becomes empty and is refused.
        fields = self.testing.record_fields("## Test authoring\nExemption: config-or-pin\nReason:    \n")
        with self.assertRaises(self.core.Stop):
            self.testing.check_record(fields)
        # Values mentioning similar words internally (not starting with them) are valid.
        self.assertEqual(
            self.testing.check_record({
                "mode": "independent",
                "author": "tests-1 (codex)",
                "vendor": "anthropic -> openai",
                "kill-check": "uv run pytest -k pending_check",
            }),
            ("mode", "independent"),
        )

    def test_backtick_wrapped_blanks_and_unicode_dashes_are_rejected(self) -> None:
        # issue #32: backtick-wrapped whitespace and Unicode dashes (—, –) are placeholders, never filled values.
        for raw in ("` `", "`   `", "`\t`", "—", "–", "——", "––", "`—`", "`–`"):
            with self.subTest(raw=raw):
                body = f"## Test authoring\nExemption: config-or-pin\nReason: {raw}\n"
                fields = self.testing.record_fields(body)
                with self.assertRaises(self.core.Stop, msg=f"expected Stop for Reason: {raw!r}"):
                    self.testing.check_record(fields)
        for direct in (" ", "   ", "\t", "—", "–", "——", "––"):
            with self.subTest(direct=direct):
                with self.assertRaises(self.core.Stop, msg=f"expected Stop for direct reason={direct!r}"):
                    self.testing.check_record({"exemption": "config-or-pin", "reason": direct})


class FileListAndGitCheckTests(unittest.TestCase):
    """check_files, mixed_commits and check_test_authoring on real temporary git repos (no GitHub calls)."""

    def setUp(self) -> None:
        self.testing = load_tool("testing")
        self.core = load_tool("core")
        self.policy_mod = load_tool("policy")
        self.tmp = tempfile.TemporaryDirectory(prefix="ft-git-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.env = {
            **os.environ,
            "HOME": str(self.base / "home"),
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "t",
            "GIT_AUTHOR_EMAIL": "t@example.invalid",
            "GIT_COMMITTER_NAME": "t",
            "GIT_COMMITTER_EMAIL": "t@example.invalid",
        }
        (self.base / "home").mkdir()
        self.policy = self.testing.TestPolicy(
            policy="required",
            test_paths=("scripts/test_*", "tests/**"),
            doc_paths=("docs/**", "README.md"),
        )

    def git(self, *args: str, cwd: Path) -> str:
        return subprocess.run(
            ["git", *args], cwd=cwd, env=self.env, capture_output=True, text=True, check=True,
        ).stdout.strip()

    def init_repo_pair(self) -> tuple[Path, Path, Path]:
        origin = self.base / "origin.git"
        work = self.base / "work"
        self.git("init", "-q", "--bare", "-b", "main", str(origin), cwd=self.base)
        self.git("clone", "-q", str(origin), str(work), cwd=self.base)
        (work / "README.md").write_text("init\n")
        self.git("add", "README.md", cwd=work)
        self.git("commit", "-qm", "init", cwd=work)
        self.git("push", "-q", "origin", "main", cwd=work)
        return origin, work, self.base

    def commit_files(self, work: Path, files: dict[str, str], message: str) -> str:
        for rel, content in files.items():
            target = work / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content)
            self.git("add", rel, cwd=work)
        self.git("commit", "-qm", message, cwd=work)
        return self.git("rev-parse", "HEAD", cwd=work)

    def test_check_files_for_docs_only_test_only_and_pure_refactor(self) -> None:
        # docs-only
        self.testing.check_files(self.policy, "docs-only", ["docs/a.md", "README.md"])
        with self.assertRaises(self.core.Stop):
            self.testing.check_files(self.policy, "docs-only", ["docs/a.md", "src/app.py"])
        no_docs = self.testing.TestPolicy(policy="required", test_paths=("tests/**",), doc_paths=())
        with self.assertRaises(self.core.Stop):
            self.testing.check_files(no_docs, "docs-only", ["README.md"])

        # test-only
        self.testing.check_files(self.policy, "test-only", ["scripts/test_a.py", "tests/unit/b.py"])
        with self.assertRaises(self.core.Stop):
            self.testing.check_files(self.policy, "test-only", ["scripts/test_a.py", "src/app.py"])

        # pure-refactor
        self.testing.check_files(self.policy, "pure-refactor", ["src/app.py", "docs/a.md"])
        with self.assertRaises(self.core.Stop):
            self.testing.check_files(self.policy, "pure-refactor", ["src/app.py", "scripts/test_a.py"])

        # Other exemptions and non-exemption modes impose no file-list restriction here.
        for exemption in (None, "config-or-pin", "emergency", "lone-root"):
            self.testing.check_files(self.policy, exemption, ["src/app.py", "scripts/test_a.py", "README.md"])

    def in_dir(self, directory: Path):
        """Context manager switching cwd and git env for forge.testing calls."""
        @contextlib.contextmanager
        def _ctx():
            prev = os.getcwd()
            os.chdir(directory)
            try:
                with unittest.mock.patch.dict(os.environ, self.env):
                    yield
            finally:
                os.chdir(prev)

        return _ctx()

    def test_mixed_commits_detects_mixed_and_renames_while_ignoring_merge_commits(self) -> None:
        _, work, _ = self.init_repo_pair()
        base_sha = self.git("rev-parse", "HEAD", cwd=work)

        # Clean branch: one test-only commit, one prod-only commit, plus a merge commit bringing in another prod commit.
        self.git("checkout", "-qb", "side", cwd=work)
        self.commit_files(work, {"src/side.py": "side\n"}, "side prod")
        self.git("checkout", "-q", "main", cwd=work)
        self.git("checkout", "-qb", "feat/clean", cwd=work)
        self.commit_files(work, {"scripts/test_clean.py": "test\n"}, "add test")
        self.commit_files(work, {"src/main.py": "prod\n"}, "add prod")
        self.git("merge", "-q", "--no-ff", "side", "-m", "merge side", cwd=work)
        with self.in_dir(work):
            self.assertEqual(self.testing.mixed_commits(self.policy, base_sha, "HEAD"), [])

        # Mixed commit touching both test and prod files is caught.
        mixed_sha = self.commit_files(work, {"scripts/test_bad.py": "t\n", "src/bad.py": "p\n"}, "mixed")
        with self.in_dir(work):
            found = self.testing.mixed_commits(self.policy, base_sha, "HEAD")
        self.assertEqual(len(found), 1)
        self.assertTrue(found[0].startswith(mixed_sha[:12]), found)

        # Moving a prod file into a test path is detected as mixed (--no-renames splits into delete + add).
        self.git("checkout", "-qb", "feat/rename", base_sha, cwd=work)
        self.commit_files(work, {"src/helper.py": "same content line 1\nsame content line 2\n"}, "add helper")
        (work / "scripts").mkdir(exist_ok=True)
        self.git("mv", "src/helper.py", "scripts/test_helper.py", cwd=work)
        self.git("commit", "-qm", "move prod to test", cwd=work)
        with self.in_dir(work):
            moved = self.testing.mixed_commits(self.policy, base_sha, "HEAD")
        self.assertEqual(len(moved), 1)

    def test_check_test_authoring_passes_and_refuses_with_stubbed_pr(self) -> None:
        origin, work, _ = self.init_repo_pair()
        # Separate checkout so head commit must be fetched from origin (tests fetch path).
        reader = self.base / "reader"
        self.git("clone", "-q", str(origin), str(reader), cwd=self.base)

        self.git("checkout", "-qb", "feat/ok", cwd=work)
        self.commit_files(work, {"scripts/test_ok.py": "t\n"}, "tests")
        head_sha = self.commit_files(work, {"src/ok.py": "p\n"}, "impl")
        self.git("push", "-q", "origin", "feat/ok", cwd=work)

        repo = self.core.Repo(slug="o/r", remote="origin", top=reader, tests=self.policy)
        pr = {"number": 31, "baseRefName": "main", "headRefName": "feat/ok", "headRefOid": head_sha,
              "body": VALID_INDEPENDENT_BODY}

        # Without [tests], returns None immediately.
        no_tests_repo = self.core.Repo(slug="o/r", remote="origin", top=reader, tests=None)
        self.assertIsNone(self.testing.check_test_authoring(no_tests_repo, pr))

        with self.in_dir(reader):
            line = self.testing.check_test_authoring(repo, pr)
        self.assertEqual(
            line,
            "Tests    mode independent: record valid; 2 changed files against main; "
            "no commit mixes test and other paths",
        )

        # Fallback fetch via refs/pull/<n>/head when headRefName is absent from remote.
        self.git("checkout", "-qb", "feat/pr-ref", "main", cwd=work)
        pr_head = self.commit_files(work, {"docs/note.md": "doc\n"}, "doc only")
        self.git("push", "-q", "origin", f"{pr_head}:refs/pull/42/head", cwd=work)
        pr_fork = {
            "number": 42, "baseRefName": "main", "headRefName": "deleted-branch", "headRefOid": pr_head,
            "body": "## Test authoring\nExemption: docs-only\n",
        }
        with self.in_dir(reader):
            fork_line = self.testing.check_test_authoring(repo, pr_fork)
        self.assertEqual(
            fork_line,
            "Tests    exemption docs-only: record valid; 1 changed files against main; "
            "no commit mixes test and other paths",
        )

        # Contradicted docs-only exemption stops.
        bad_docs = {**pr, "body": "## Test authoring\nExemption: docs-only\n"}
        with self.in_dir(reader):
            with self.assertRaises(self.core.Stop):
                self.testing.check_test_authoring(repo, bad_docs)

        # Mixed commit stops even with a valid record.
        self.git("checkout", "-qb", "feat/mixed", "main", cwd=work)
        mixed_head = self.commit_files(work, {"scripts/test_m.py": "t\n", "src/m.py": "p\n"}, "mixed")
        self.git("push", "-q", "origin", "feat/mixed", cwd=work)
        pr_mixed = {**pr, "headRefName": "feat/mixed", "headRefOid": mixed_head}
        with self.in_dir(reader):
            with self.assertRaises(self.core.Stop):
                self.testing.check_test_authoring(repo, pr_mixed)

    def test_mode_independent_and_post_impl_require_a_changed_test_file(self) -> None:
        # fable-b #9 + carbon-b F3: Mode independent/post-impl must refuse a PR with zero changed test_paths files.
        origin, work, _ = self.init_repo_pair()
        reader = self.base / "reader-notests"
        self.git("clone", "-q", str(origin), str(reader), cwd=self.base)

        self.git("checkout", "-qb", "feat/no-tests", cwd=work)
        head_sha = self.commit_files(work, {"src/only_prod.py": "x = 1\n"}, "prod only")
        self.git("push", "-q", "origin", "feat/no-tests", cwd=work)

        repo = self.core.Repo(slug="o/r", remote="origin", top=reader, tests=self.policy)
        for mode in ("independent", "post-impl"):
            with self.subTest(mode=mode):
                body = VALID_INDEPENDENT_BODY.replace("Mode: independent", f"Mode: {mode}")
                pr = {
                    "number": 50, "baseRefName": "main", "headRefName": "feat/no-tests",
                    "headRefOid": head_sha, "body": body,
                }
                with self.in_dir(reader):
                    with self.assertRaises(self.core.Stop, msg=f"Mode: {mode} without any test_paths file must stop"):
                        self.testing.check_test_authoring(repo, pr)

    def test_mixed_commits_catches_merge_commit_mixing_code_and_tests(self) -> None:
        # fable-b #9 + carbon-b F3: a merge commit whose resolution edits both test_paths and other files is mixed.
        origin, work, _ = self.init_repo_pair()
        self.commit_files(work, {"src/a.py": "v0\n", "scripts/test_a.py": "t0\n"}, "seed prod and test")
        self.git("push", "-q", "origin", "main", cwd=work)
        base_sha = self.git("rev-parse", "HEAD", cwd=work)

        self.git("checkout", "-qb", "side-prod", cwd=work)
        self.commit_files(work, {"src/a.py": "side\n"}, "side prod")
        self.git("checkout", "-q", "main", cwd=work)
        self.git("checkout", "-qb", "feat/evil-merge", cwd=work)
        self.commit_files(work, {"scripts/test_a.py": "feat test\n"}, "feat test")
        # Merge side-prod, then amend/edit BOTH prod and test files in the merge commit itself.
        self.git("merge", "-q", "--no-ff", "--no-commit", "side-prod", cwd=work)
        (work / "src/a.py").write_text("merge resolution prod\n")
        (work / "scripts/test_a.py").write_text("merge resolution test\n")
        self.git("add", "src/a.py", "scripts/test_a.py", cwd=work)
        self.git("commit", "-qm", "evil merge mixing prod and test", cwd=work)
        merge_sha = self.git("rev-parse", "HEAD", cwd=work)
        self.git("push", "-q", "origin", "feat/evil-merge", cwd=work)

        with self.in_dir(work):
            found = self.testing.mixed_commits(self.policy, base_sha, merge_sha)
        self.assertEqual(len(found), 1, f"expected evil merge commit {merge_sha[:12]} in mixed_commits, got {found}")
        self.assertTrue(found[0].startswith(merge_sha[:12]), found)

        repo = self.core.Repo(slug="o/r", remote="origin", top=work, tests=self.policy)
        pr = {
            "number": 51, "baseRefName": "main", "headRefName": "feat/evil-merge",
            "headRefOid": merge_sha, "body": VALID_INDEPENDENT_BODY,
        }
        with self.in_dir(work):
            with self.assertRaises(self.core.Stop):
                self.testing.check_test_authoring(repo, pr)


class ForgeTaskReadyFinishIntegrationTests(unittest.TestCase):
    """forge_task.py ready and finish end-to-end with [tests] policy and fake gh/wt."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="ft-int-")
        self.addCleanup(self.tmp.cleanup)
        base = Path(self.tmp.name).resolve()
        bin_dir = base / "bin"
        bin_dir.mkdir()
        for name, body in (("gh", FAKE_GH), ("wt", FAKE_WT), ("herdr", FAKE_HERDR), ("rex", FAKE_REX), ("ssh", FAKE_SSH)):
            (bin_dir / name).write_text(body.replace("/usr/bin/env python3", sys.executable, 1))
            (bin_dir / name).chmod(0o755)
        self.log, self.state_path = base / "calls.log", base / "state.json"
        self.env = {
            "PATH": f"{bin_dir}:{os.environ['PATH']}", "HOME": str(base), "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
            "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
            "FAKE_LOG": str(self.log), "FAKE_STATE": str(self.state_path), "FORGE_TASK_POLL_SECONDS": "0",
            "FAKE_MACHINES": str(base / "machines.json"), "FAKE_REX_HOSTS": str(base / "rex-hosts.json"),
            "FAKE_SSH_HOSTS": str(base / "ssh-hosts.json"), "MUX_BACKEND": "herdr",
        }
        self.origin = base / "origin.git"
        self.main, self.feat = base / "main", base / "feat"
        self.git("init", "-q", "--bare", "-b", "main", str(self.origin), cwd=base)
        self.git("clone", "-q", str(self.origin), str(self.main), cwd=base)
        (self.main / ".agents").mkdir()
        (self.main / ".agents/forge.toml").write_text(CONFIG + TESTS_TOML)
        self.git("add", ".")
        self.git("commit", "-qm", "init")
        self.git("push", "-q", "origin", "main")
        self.git("worktree", "add", "-q", "-b", "feat/x", str(self.feat))
        (self.feat / "scripts").mkdir()
        (self.feat / "scripts/test_x.py").write_text("assert True\n")
        self.git("add", "scripts/test_x.py", cwd=self.feat)
        self.git("commit", "-qm", "test(x): add tests", cwd=self.feat)
        (self.feat / "change.txt").write_text("change\n")
        self.git("add", "change.txt", cwd=self.feat)
        self.git("commit", "-qm", "feat(x): implement", cwd=self.feat)
        self.git("push", "-q", "origin", "feat/x", cwd=self.feat)
        self.head = self.git("rev-parse", "HEAD", cwd=self.feat)
        self.save({
            "repo": {"defaultBranchRef": {"name": "main"}, "deleteBranchOnMerge": False, "mergeCommitAllowed": True,
                     "squashMergeAllowed": True, "rebaseMergeAllowed": True},
            "projects": [PROJECT], "status": {}, "comments": [], "next": 20, "bare": str(self.origin),
            "autoclose": True, "merge_result": "MERGED",
            "checks": [{"name": "gate", "state": "SUCCESS", "bucket": "pass"}],
            "issues": {"7": {"id": "I_7", "number": 7, "title": "Task", "url": "https://github.com/o/r/issues/7",
                             "state": "OPEN", "body": "## Acceptance\n\n- [x] done\n"}},
            "prs": {"9": {"number": 9, "url": "https://github.com/o/r/pull/9", "state": "OPEN", "isDraft": True,
                          "headRefOid": self.head, "headRefName": "feat/x", "baseRefName": "main",
                          "body": VALID_INDEPENDENT_BODY, "mergeCommit": None,
                          "closingIssuesReferences": [{"id": "I_7", "number": 7, "repository": {"name": "r", "owner": {"login": "o"}}}],
                          "reviewDecision": "", "mergeable": "MERGEABLE"}},
        })

    def git(self, *args: str, cwd: Path | None = None) -> str:
        return subprocess.run(
            ["git", *args], cwd=cwd or self.main, env=self.env, capture_output=True, text=True, check=True,
        ).stdout.strip()

    def save(self, state: dict) -> None:
        self.state_path.write_text(json.dumps(state))

    def state(self) -> dict:
        return json.loads(self.state_path.read_text())

    def set_pr(self, **changes: object) -> None:
        st = self.state()
        st["prs"]["9"].update(changes)
        self.save(st)

    def run_tool(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(TOOL), *args], cwd=self.feat, env=self.env,
            capture_output=True, text=True, timeout=60,
        )

    def calls(self) -> list[list[str]]:
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []

    def called(self, *prefix: str) -> bool:
        return any(call[:len(prefix)] == list(prefix) for call in self.calls())

    def test_ready_checks_test_authoring_before_marking_ready(self) -> None:
        # Missing record stops before gh pr ready.
        self.set_pr(body="## Summary\nMissing record.\n")
        blocked = self.run_tool("ready", "9")
        self.assertEqual(blocked.returncode, 1)
        self.assertIn("needs a human", blocked.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertTrue(self.state()["prs"]["9"]["isDraft"])

        # Valid record passes and marks ready.
        self.set_pr(body=VALID_INDEPENDENT_BODY)
        ok = self.run_tool("ready", "9")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIn("Tests    mode independent: record valid; 2 changed files against main; "
                      "no commit mixes test and other paths", ok.stdout)
        self.assertTrue(self.called("pr", "ready"))
        self.assertFalse(self.state()["prs"]["9"]["isDraft"])

    def test_finish_enforces_test_authoring_before_ready_and_merge(self) -> None:
        self.set_pr(body="## Test authoring\nExemption: docs-only\n")
        blocked = self.run_tool("finish", "9", "--head", self.head)
        self.assertEqual(blocked.returncode, 1)
        self.assertIn("needs a human", blocked.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))

        # Review/conflict check stops before test-authoring check.
        self.set_pr(body="no record", reviewDecision="CHANGES_REQUESTED")
        review_stop = self.run_tool("finish", "9", "--head", self.head)
        self.assertEqual(review_stop.returncode, 1)
        self.assertIn("changes_requested", review_stop.stderr.lower())
        self.assertNotIn("Test authoring", review_stop.stderr)

        # Valid record passes ready + merge.
        self.set_pr(body=VALID_INDEPENDENT_BODY, reviewDecision="")
        ok = self.run_tool("finish", "9", "--head", self.head)
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIn("Tests    mode independent: record valid; 2 changed files against main;", ok.stdout)
        self.assertEqual(self.state()["prs"]["9"]["state"], "MERGED")

    def test_finish_skips_test_authoring_when_resuming_already_merged_pr(self) -> None:
        # Simulate an already-merged PR whose body lacks a Test authoring section: resume at step 5 skips [tests].
        self.git("merge", "-q", "--no-ff", "feat/x", "-m", "Merge", cwd=self.main)
        merge_sha = self.git("rev-parse", "HEAD", cwd=self.main)
        self.git("push", "-q", "origin", "main", cwd=self.main)
        self.set_pr(body="legacy PR without section", state="MERGED", isDraft=False, mergeCommit={"oid": merge_sha})
        resumed = self.run_tool("finish", "9", "--head", self.head)
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertNotIn("Tests   ", resumed.stdout)

    def test_finish_config_from_head_enforces_newly_introduced_tests_policy(self) -> None:
        # Remove [tests] from main; add a changed [tests] on PR head with invalid record -> --config-from-head refuses.
        (self.main / ".agents/forge.toml").write_text(CONFIG)
        self.git("add", ".agents/forge.toml")
        self.git("commit", "-qm", "drop tests policy on main")
        self.git("push", "-q", "origin", "main")
        (self.feat / ".agents/forge.toml").write_text(
            CONFIG + '[tests]\npolicy = "required"\ntest_paths = ["scripts/test_*"]\n'
        )
        self.git("add", ".agents/forge.toml", cwd=self.feat)
        self.git("commit", "-qm", "enable tests policy", cwd=self.feat)
        self.git("push", "-q", "origin", "feat/x", cwd=self.feat)
        new_head = self.git("rev-parse", "HEAD", cwd=self.feat)
        self.set_pr(headRefOid=new_head, body="missing test authoring section")

        blocked = self.run_tool("finish", "9", "--head", new_head, "--config-from-head")
        self.assertEqual(blocked.returncode, 1)
        self.assertIn("Test authoring", blocked.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_config_from_head_cannot_drop_base_tests_policy(self) -> None:
        # fable-b #9: when main declares [tests], a PR dropping [tests] under --config-from-head still enforces it.
        (self.feat / ".agents/forge.toml").write_text(CONFIG)
        self.git("add", ".agents/forge.toml", cwd=self.feat)
        self.git("commit", "-qm", "drop tests policy on branch", cwd=self.feat)
        self.git("push", "-q", "origin", "feat/x", cwd=self.feat)
        new_head = self.git("rev-parse", "HEAD", cwd=self.feat)
        self.set_pr(headRefOid=new_head, body="missing test authoring section")

        blocked = self.run_tool("finish", "9", "--head", new_head, "--config-from-head")
        self.assertEqual(blocked.returncode, 1, f"expected refusal, stdout={blocked.stdout!r} stderr={blocked.stderr!r}")
        self.assertIn("Test authoring", blocked.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_help_has_no_stray_trailing_quote(self) -> None:
        # issue #32: forge-task finish --help [tests] paragraph must not end with a stray quote.
        result = self.run_tool("finish", "--help")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("diff check.", result.stdout)
        self.assertNotIn('diff check."', result.stdout)


if __name__ == "__main__":
    unittest.main()
