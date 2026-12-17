#!/usr/bin/env python3
"""The implementation skill's focused_checks.py picks checks by file and never counts a check it did not run as passing."""
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
TOOL = ROOT / "skills/implementation/scripts/focused_checks.py"
FAKE = """#!/bin/sh
[ "$1" = --version ] && echo "yq (https://github.com/mikefarah/yq/) version v4" && exit 0
echo "$(basename "$0") $*" >> "$FAKE_LOG"
case "$*" in *bad*) echo "$(basename "$0"): defect"; exit 1 ;; esac
"""


class FocusedChecksTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        base = Path(self.tmp.name).resolve()
        self.bin, self.repo, self.log = base / "bin", base / "repo", base / "calls.log"
        self.bin.mkdir()
        (base / "home").mkdir()
        for tool in ("git", "sh", "basename"):
            found = subprocess.run(["/bin/sh", "-c", f"command -v {tool}"], capture_output=True, text=True).stdout.strip()
            (self.bin / tool).symlink_to(found)
        self.env = {"PATH": str(self.bin), "HOME": str(base / "home"), "FAKE_LOG": str(self.log),
                    "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        subprocess.run(["git", "init", "-q", "-b", "main", str(self.repo)], check=True, env=self.env)
        self.write("old.sh", "#!/bin/sh\n")
        self.git("add", ".")
        self.git("-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
                 "commit", "-qm", "base")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

    def git(self, *args: str) -> None:
        subprocess.run(["git", "-C", str(self.repo), *args], check=True, env=self.env)

    def write(self, name: str, text: str) -> Path:
        path = self.repo / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        return path

    def fake(self, *names: str) -> None:
        for name in names:
            (self.bin / name).write_text(FAKE)
            (self.bin / name).chmod(0o755)

    def run_tool(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], cwd=self.repo, env=self.env, capture_output=True,
                              text=True, timeout=60)

    def calls(self) -> str:
        return self.log.read_text() if self.log.exists() else ""

    def test_changed_files_select_their_checks(self) -> None:
        self.fake("shellcheck", "shfmt", "yq", "yamllint", "actionlint")
        self.write("tool", "#!/usr/bin/env bash\n")
        self.write("a.yaml", "a: 1\n")
        self.write(".github/workflows/ci.yml", "on: push\n")
        self.write("chart/templates/x.yaml", "a: {{ .b }}\n")
        self.write("c.toml", "a = 1\n")
        self.write("x.py", "pass\n")
        result = self.run_tool()
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        calls = self.calls()
        self.assertIn("shellcheck --format=gcc --exclude=SC1091 -- tool", calls)
        self.assertNotIn("old.sh", calls, "unchanged")
        self.assertNotIn("shfmt", calls, "the project does not use it")
        self.assertIn("yamllint -f parsable -d relaxed --no-warnings -- a.yaml", calls)
        self.assertEqual(calls.count("actionlint"), 1)
        self.assertIn("passed   tomllib    c.toml", result.stdout)
        self.assertIn("not run  yaml       chart/templates/x.yaml: a Go template", result.stdout)
        self.assertIn("6 file(s): 7 passed, 0 failed, 1 not run; 1 without a generic check", result.stdout)
        self.assertIn("no generic check (use the project's own): x.py", result.stdout)

    def test_failures_fail_with_their_diagnostics(self) -> None:
        self.fake("shellcheck", "yq", "yamllint")
        self.write("bad.sh", "#!/bin/sh\n")
        self.write("broken.toml", "a = \n")
        result = self.run_tool()
        self.assertEqual(result.returncode, 1)
        self.assertIn("failed   shellcheck bad.sh\n    shellcheck: defect", result.stdout)
        self.assertIn("failed   tomllib    broken.toml", result.stdout)
        self.assertIn("0 passed, 2 failed, 0 not run", result.stdout)

    def test_a_missing_tool_or_unsupported_shell_is_not_run_never_passed(self) -> None:
        self.write("a.sh", "#!/bin/sh\n")
        self.write("a.zsh", "echo\n")
        self.write("a.yml", "a: 1\n")
        result = self.run_tool()
        self.assertEqual(result.returncode, 0)
        self.assertIn("not run  shellcheck a.sh: shellcheck is not installed", result.stdout)
        self.assertIn("not run  shellcheck a.zsh: zsh is not supported", result.stdout)
        self.assertIn("not run  yq         a.yml: mikefarah/yq is not installed", result.stdout)
        self.assertIn("0 passed, 0 failed, 4 not run", result.stdout)

    def test_shfmt_follows_the_project_and_the_flags(self) -> None:
        self.fake("shellcheck", "shfmt")
        self.write("Makefile", "fmt:\n\tshfmt -d .\n")
        self.git("add", "Makefile")
        self.write("a.sh", "#!/bin/sh\n")
        self.assertIn("passed   shfmt", self.run_tool().stdout)
        self.assertNotIn("shfmt", self.run_tool("--no-shfmt", "a.sh").stdout)
        self.git("rm", "-qf", "Makefile")
        self.assertNotIn("shfmt", self.run_tool("a.sh").stdout)
        self.assertIn("passed   shfmt", self.run_tool("--shfmt", "a.sh").stdout)

    def test_dockerfiles_get_hadolint_and_lookalikes_do_not(self) -> None:
        self.fake("hadolint")
        self.write("Dockerfile", "FROM alpine:3\n")
        self.write("Containerfile", "FROM alpine:3\n")
        self.write("build/app.Dockerfile", "FROM alpine:3\n")
        self.write("Dockerfile.dev", "# syntax=docker/dockerfile:1\n\nARG BASE=alpine:3\nFROM $BASE\n")
        self.write("Dockerfile.md", "# Notes\n\nFROM here on, prose.\n")
        self.write("dockerfile.py", "import os\n")
        self.write("Dockerfile.dev.md", "FROM alpine:3 is the base image.\n")
        result = self.run_tool()
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        calls = self.calls()
        for path in ("Dockerfile", "Containerfile", "build/app.Dockerfile", "Dockerfile.dev"):
            self.assertIn(f"hadolint --no-color -- {path}\n", calls)
        self.assertEqual(calls.count("hadolint"), 4, calls)
        self.assertIn("no generic check (use the project's own): Dockerfile.dev.md, Dockerfile.md, dockerfile.py",
                      result.stdout)
        self.write("bad.Dockerfile", "FROM alpine:3\n")
        failed = self.run_tool("bad.Dockerfile")
        self.assertEqual(failed.returncode, 1)
        self.assertIn("failed   hadolint   bad.Dockerfile\n    hadolint: defect", failed.stdout)
        (self.bin / "hadolint").unlink()
        self.assertIn("not run  hadolint   Dockerfile: hadolint is not installed", self.run_tool("Dockerfile").stdout)

    def test_project_semgrep_rules_scan_the_changed_files_once(self) -> None:
        self.fake("semgrep", "shellcheck")
        self.write("a.py", "pass\n")
        self.write("b.sh", "#!/bin/sh\n")
        self.run_tool()
        self.assertNotIn("semgrep", self.calls(), "the project ships no .semgrep/ rules")
        self.write(".semgrep/rules.yml", "rules: []\n")
        self.write(".semgrep/rules.py", "import os\n")
        result = self.run_tool()
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        calls = self.calls()
        self.assertEqual(calls.count("semgrep scan"), 1, calls)
        self.assertIn("semgrep scan --config .semgrep --error --metrics off --disable-version-check --quiet --emacs"
                      " -- a.py b.sh\n", calls)
        self.assertIn("passed   semgrep    .semgrep/ rules on 2 file(s)", result.stdout)
        self.write("bad.py", "pass\n")
        failed = self.run_tool("bad.py")
        self.assertEqual(failed.returncode, 1)
        self.assertIn("failed   semgrep    .semgrep/ rules on 1 file(s)\n    semgrep: defect", failed.stdout)
        (self.bin / "semgrep").unlink()
        self.assertIn("not run  semgrep    .semgrep/ rules on 1 file(s): semgrep is not installed",
                      self.run_tool("a.py").stdout)

    def test_paths_base_and_git_errors(self) -> None:
        self.fake("shellcheck")
        self.assertIn("0 file(s)", self.run_tool().stdout)
        self.assertIn("1 passed", self.run_tool("old.sh").stdout)
        self.assertEqual(self.run_tool("missing.sh").returncode, 2)
        self.assertEqual(self.run_tool("--base", "nope").returncode, 2)
        self.assertEqual(self.run_tool("--base", "main", "old.sh").returncode, 2)
        self.git("update-ref", "-d", "refs/remotes/origin/main")
        self.assertIn("pass --base REF or the paths", self.run_tool().stderr)


if __name__ == "__main__":
    unittest.main()
