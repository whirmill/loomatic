#!/usr/bin/env python3
"""Hermetic smoke and contract tests for scripts/measure_hot_paths.py (#92).

Checks CLI contract, JSON schema, --only selection, missing-core skip handling,
git subprocess counts, and HOME/XDG/__pycache__ isolation. No timing thresholds.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any

from gate_python import system_path
from test_pi_engram_memory import FIXTURE_CORE

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / "scripts"
SCRIPT = SCRIPTS / "measure_hot_paths.py"

EXPECTED_MEASUREMENTS = (
    "git-direct",
    "git-shim-fast",
    "git-shim-guarded",
    "git-shim-refused",
    "push-direct",
    "push-lane",
    "pre-push-hook",
    "engram-interpreter",
    "engram-imports",
    "engram-git",
    "engram-core",
    "engram-cli",
    "engram-hook",
    "lane-status",
)
NEEDS_CORE = ("engram-core", "engram-cli", "engram-hook")
INTERPRETER_KEYS = {
    "executable",
    "resolved",
    "version",
    "implementation",
    "cache_tag",
    "platform",
    "dont_write_bytecode",
}
MEASUREMENT_KEYS = {
    "name",
    "description",
    "status",
    "reason",
    "runs",
    "median_ms",
    "p90_ms",
    "samples_ms",
    "git_processes",
    "git_calls",
    "details",
}


def path_with_git(base: Path) -> str:
    """Hermetic PATH built with gate_python.system_path(), ensuring git is reachable."""
    base_path = system_path()
    if shutil.which("git", path=base_path):
        return base_path
    real_git = shutil.which("git")
    if real_git is None:
        return base_path
    git_dir = base / "git-bin"
    git_dir.mkdir(exist_ok=True)
    link = git_dir / "git"
    if not link.exists():
        link.symlink_to(os.path.realpath(real_git))
    return system_path(git_dir)


def write_fixture_core(directory: Path) -> Path:
    core = directory / "fixture-engram"
    core.write_text(f"#!{sys.executable}\n" + FIXTURE_CORE, encoding="utf-8")
    core.chmod(0o700)
    return core


class MeasureHotPathsTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory(prefix="test-measure-hot-paths-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.caller_home = self.base / "caller-home"
        self.caller_home.mkdir()
        self.xdg_config = self.base / "xdg-config"
        self.xdg_data = self.base / "xdg-data"
        self.xdg_state = self.base / "xdg-state"
        self.xdg_cache = self.base / "xdg-cache"
        self.engram_home = self.base / "caller-engram"
        self.scratch_tmp = self.base / "tmp"
        self.scratch_tmp.mkdir()
        self.path = path_with_git(self.base)

    def make_env(self, *, allow_bytecode: bool = False) -> dict[str, str]:
        env = {
            "PATH": self.path,
            "HOME": str(self.caller_home),
            "XDG_CONFIG_HOME": str(self.xdg_config),
            "XDG_DATA_HOME": str(self.xdg_data),
            "XDG_STATE_HOME": str(self.xdg_state),
            "XDG_CACHE_HOME": str(self.xdg_cache),
            "PI_ENGRAM_HOME": str(self.engram_home),
            "TMPDIR": str(self.scratch_tmp),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
        }
        if not allow_bytecode:
            env["PYTHONDONTWRITEBYTECODE"] = "1"
        return env

    def run_script(
        self, *args: str, allow_bytecode: bool = False
    ) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            cwd=ROOT,
            env=self.make_env(allow_bytecode=allow_bytecode),
            capture_output=True,
            text=True,
            timeout=120,
            check=False,
        )

    def parse_report(self, proc: subprocess.CompletedProcess[str]) -> dict[str, Any]:
        self.assertEqual(proc.returncode, 0, (proc.returncode, proc.stdout, proc.stderr))
        try:
            report = json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            self.fail(f"Expected one valid JSON document on stdout, got {proc.stdout!r}: {exc}")
        self.assertIsInstance(report, dict)
        return report

    def assert_interpreter_shape(self, info: dict[str, Any]) -> None:
        self.assertTrue(INTERPRETER_KEYS <= set(info.keys()), info)
        self.assertIsInstance(info["executable"], str)
        self.assertTrue(info["executable"])
        self.assertIsInstance(info["resolved"], str)
        self.assertTrue(Path(info["resolved"]).exists(), info["resolved"])
        self.assertEqual(info["version"], sys.version.split()[0])
        self.assertEqual(info["cache_tag"], sys.implementation.cache_tag)
        self.assertIsInstance(info["implementation"], str)
        self.assertTrue(info["implementation"])
        self.assertIsInstance(info["platform"], str)
        self.assertTrue(info["platform"])
        self.assertIs(info["dont_write_bytecode"], True)

    def assert_ok_row(self, row: dict[str, Any], *, expected_runs: int) -> None:
        self.assertTrue(MEASUREMENT_KEYS <= set(row.keys()), row)
        self.assertEqual(row["status"], "ok", row)
        self.assertIsNone(row["reason"], row)
        self.assertEqual(row["runs"], expected_runs, row)
        for field in ("median_ms", "p90_ms"):
            value = row[field]
            self.assertIsInstance(value, (int, float), (field, row))
            self.assertNotIsInstance(value, bool, (field, row))
            self.assertGreaterEqual(value, 0, (field, row))
        self.assertIsInstance(row["samples_ms"], list, row)
        self.assertEqual(len(row["samples_ms"]), expected_runs, row)
        self.assertIsInstance(row["git_processes"], int, row)
        self.assertNotIsInstance(row["git_processes"], bool, row)
        self.assertGreaterEqual(row["git_processes"], 0, row)
        self.assertIsInstance(row["git_calls"], list, row)
        self.assertEqual(len(row["git_calls"]), row["git_processes"], row)
        self.assertIsInstance(row["details"], dict, row)

    def test_help_exits_zero_and_lists_all_measurements(self) -> None:
        proc = self.run_script("--help")
        self.assertEqual(proc.returncode, 0, (proc.stdout, proc.stderr))
        for name in EXPECTED_MEASUREMENTS:
            self.assertIn(name, proc.stdout)
        for flag in ("--json", "--repeat", "--warmup", "--only", "--core"):
            self.assertIn(flag, proc.stdout)

    def test_json_contract_only_selection_and_git_counts(self) -> None:
        selected = ["git-direct", "git-shim-fast", "git-shim-guarded", "engram-interpreter"]
        args = ["--json", "--repeat", "1", "--warmup", "0"]
        for name in selected:
            args.extend(["--only", name])

        report = self.parse_report(self.run_script(*args))

        self.assertEqual(report["repeat"], 1)
        self.assertEqual(report["warmup"], 0)
        self.assert_interpreter_shape(report["interpreter"])

        rows = report["measurements"]
        self.assertIsInstance(rows, list)
        self.assertEqual([row["name"] for row in rows], selected)

        by_name = {row["name"]: row for row in rows}
        for name in selected:
            self.assert_ok_row(by_name[name], expected_runs=1)

        self.assertEqual(by_name["git-direct"]["git_processes"], 1, by_name["git-direct"])
        self.assertEqual(by_name["git-shim-fast"]["git_processes"], 1, by_name["git-shim-fast"])
        self.assertGreaterEqual(by_name["git-shim-guarded"]["git_processes"], 2, by_name["git-shim-guarded"])
        self.assertEqual(by_name["engram-interpreter"]["git_processes"], 0, by_name["engram-interpreter"])

    def test_only_single_measurement_and_table_output(self) -> None:
        report = self.parse_report(
            self.run_script("--json", "--repeat", "2", "--warmup", "0", "--only", "engram-interpreter")
        )
        self.assertEqual(report["repeat"], 2)
        self.assertEqual([row["name"] for row in report["measurements"]], ["engram-interpreter"])
        self.assert_ok_row(report["measurements"][0], expected_runs=2)

        table_proc = self.run_script("--repeat", "1", "--warmup", "0", "--only", "engram-interpreter")
        self.assertEqual(table_proc.returncode, 0, (table_proc.stdout, table_proc.stderr))
        self.assertIn(sys.implementation.cache_tag, table_proc.stdout)
        self.assertIn("| engram-interpreter |", table_proc.stdout)

        bad_only = self.run_script("--only", "not-a-real-measurement")
        self.assertNotEqual(bad_only.returncode, 0)

        bad_repeat = self.run_script("--repeat", "0", "--only", "engram-interpreter")
        self.assertNotEqual(bad_repeat.returncode, 0)

    def test_missing_engram_core_marks_core_measurements_skipped_and_exits_zero(self) -> None:
        missing_core = self.base / "nonexistent-engram"
        selected = ["engram-git", *NEEDS_CORE]
        args = ["--json", "--repeat", "1", "--warmup", "0", "--core", str(missing_core)]
        for name in selected:
            args.extend(["--only", name])

        report = self.parse_report(self.run_script(*args))
        self.assertEqual([row["name"] for row in report["measurements"]], selected)
        by_name = {row["name"]: row for row in report["measurements"]}

        self.assert_ok_row(by_name["engram-git"], expected_runs=1)
        self.assertGreaterEqual(by_name["engram-git"]["git_processes"], 1, by_name["engram-git"])

        for name in NEEDS_CORE:
            row = by_name[name]
            self.assertEqual(row["status"], "skipped", row)
            self.assertIsInstance(row["reason"], str, row)
            self.assertTrue(row["reason"], row)
            self.assertIn("--core", row["reason"])
            self.assertEqual(row["runs"], 0, row)
            self.assertIsNone(row["median_ms"], row)
            self.assertIsNone(row["p90_ms"], row)
            self.assertIsNone(row["git_processes"], row)
            self.assertEqual(row["samples_ms"], [], row)

    def test_engram_core_measurements_succeed_with_fixture_core(self) -> None:
        core = write_fixture_core(self.base)
        args = [
            "--json",
            "--repeat",
            "1",
            "--warmup",
            "0",
            "--engram-notes",
            "5",
            "--core",
            str(core),
            "--only",
            "engram-core",
            "--only",
            "engram-cli",
            "--only",
            "engram-hook",
        ]
        report = self.parse_report(self.run_script(*args))
        by_name = {row["name"]: row for row in report["measurements"]}
        self.assertEqual(list(by_name), ["engram-core", "engram-cli", "engram-hook"])
        for name in NEEDS_CORE:
            self.assert_ok_row(by_name[name], expected_runs=1)
            self.assertEqual(by_name[name]["details"].get("notes"), 5, by_name[name])
        self.assertEqual(by_name["engram-core"]["git_processes"], 0, by_name["engram-core"])
        self.assertGreaterEqual(by_name["engram-cli"]["git_processes"], 1, by_name["engram-cli"])
        self.assertGreaterEqual(by_name["engram-hook"]["git_processes"], 1, by_name["engram-hook"])

    def test_isolation_never_writes_caller_home_or_scripts_pycache(self) -> None:
        pycache = SCRIPTS / "__pycache__"
        before_pycache = {path.name for path in pycache.iterdir()} if pycache.exists() else set()

        # Omit PYTHONDONTWRITEBYTECODE so measure_hot_paths.py itself must prevent __pycache__ in scripts/.
        missing_core = self.base / "nonexistent-engram"
        report = self.parse_report(
            self.run_script(
                "--json",
                "--repeat",
                "1",
                "--warmup",
                "0",
                "--core",
                str(missing_core),
                "--only",
                "git-direct",
                "--only",
                "engram-git",
                "--only",
                "lane-status",
                allow_bytecode=True,
            )
        )
        by_name = {row["name"]: row for row in report["measurements"]}
        for name in ("git-direct", "engram-git", "lane-status"):
            self.assert_ok_row(by_name[name], expected_runs=1)
        self.assertEqual(by_name["lane-status"]["git_processes"], 0, by_name["lane-status"])

        # Caller HOME, XDG dirs, and caller PI_ENGRAM_HOME remain untouched.
        self.assertEqual(list(self.caller_home.iterdir()), [])
        for directory in (self.xdg_config, self.xdg_data, self.xdg_state, self.xdg_cache, self.engram_home):
            self.assertFalse(directory.exists(), f"unexpected write to {directory}")

        # Script cleans up its temporary directory under TMPDIR.
        leftover_tmp = [path.name for path in self.scratch_tmp.iterdir() if path.name.startswith("hot-paths-")]
        self.assertEqual(leftover_tmp, [])

        # No new bytecode files created in scripts/__pycache__ (ignore conftest.* if another pytest worker writes it).
        after_pycache = {path.name for path in pycache.iterdir()} if pycache.exists() else set()
        added_pycache = sorted(name for name in (after_pycache - before_pycache) if not name.startswith("conftest."))
        self.assertEqual(added_pycache, [], f"unexpected scripts/__pycache__ entries: {added_pycache}")


if __name__ == "__main__":
    unittest.main()
