#!/usr/bin/env python3
"""Hermetic smoke and contract tests for tools/engram/bench/measure_engram_recall.py (#92).

Runs the benchmark against the repository's fixture Engram core in temporary
directories (never real user state) and pins that recall passes `changed` to
engram_app.commands.locked_command. No timing thresholds.
"""
from __future__ import annotations

import argparse
import inspect
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any

import measure_engram_recall
from gate_python import system_path
from test_pi_engram_memory import FIXTURE_CORE

ROOT = Path(__file__).resolve().parents[3]
SCRIPT = ROOT / "tools/engram/bench/measure_engram_recall.py"
ROW_KEYS = {
    "store",
    "notes",
    "runs",
    "latency_ms",
    "lock_hold_ms",
    "bytes_read",
    "core_runs_per_recall",
    "database_bytes",
    "output_sha256",
    "leftover_temp_files",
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


class MeasureEngramRecallTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory(prefix="test-measure-engram-recall-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.caller_home = self.base / "caller-home"
        self.caller_home.mkdir()
        self.scratch_tmp = self.base / "tmp"
        self.scratch_tmp.mkdir()
        self.path = path_with_git(self.base)

    def make_env(self) -> dict[str, str]:
        return {
            "PATH": self.path,
            "HOME": str(self.caller_home),
            "XDG_CONFIG_HOME": str(self.base / "xdg-config"),
            "XDG_DATA_HOME": str(self.base / "xdg-data"),
            "XDG_STATE_HOME": str(self.base / "xdg-state"),
            "XDG_CACHE_HOME": str(self.base / "xdg-cache"),
            "PI_ENGRAM_HOME": str(self.base / "caller-engram"),
            "TMPDIR": str(self.scratch_tmp),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "PYTHONDONTWRITEBYTECODE": "1",
        }

    def run_script(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            cwd=ROOT,
            env=self.make_env(),
            capture_output=True,
            text=True,
            timeout=120,
            check=False,
        )

    def test_help_exits_zero(self) -> None:
        proc = self.run_script("--help")
        self.assertEqual(proc.returncode, 0, (proc.stdout, proc.stderr))
        for flag in ("--core", "--sizes", "--runs", "--compare", "--json"):
            self.assertIn(flag, proc.stdout)

    def test_missing_core_exits_two(self) -> None:
        missing = self.base / "missing-engram"
        proc = self.run_script("--core", str(missing), "--sizes", "small", "--runs", "1")
        self.assertEqual(proc.returncode, 2, (proc.stdout, proc.stderr))
        self.assertIn("--core", proc.stderr)
        self.assertNotIn("Traceback", proc.stderr)

    def test_small_store_json_and_compare_exits_zero(self) -> None:
        core = write_fixture_core(self.base)
        proc = self.run_script("--core", str(core), "--sizes", "small", "--runs", "1", "--compare", "--json")
        self.assertEqual(proc.returncode, 0, (proc.returncode, proc.stdout, proc.stderr))
        self.assertEqual(proc.stderr, "", proc.stderr)

        rows = json.loads(proc.stdout)
        self.assertIsInstance(rows, list)
        self.assertEqual(len(rows), 1)
        row = rows[0]
        self.assertIsInstance(row, dict)
        self.assertTrue(ROW_KEYS <= set(row.keys()), row)
        self.assertEqual(row["store"], "small")
        self.assertEqual(row["runs"], 1)
        self.assertEqual(row["notes"], 15, row)
        for field in ("latency_ms", "lock_hold_ms", "core_runs_per_recall"):
            value = row[field]
            self.assertIsInstance(value, (int, float), (field, row))
            self.assertNotIsInstance(value, bool, (field, row))
            self.assertGreaterEqual(value, 0, (field, row))
        self.assertIsInstance(row["database_bytes"], int)
        self.assertGreater(row["database_bytes"], 0)
        self.assertIsInstance(row["output_sha256"], str)
        self.assertEqual(len(row["output_sha256"]), 64)
        self.assertEqual(row["leftover_temp_files"], [])
        self.assertIs(row["same_as_export"], True)

        # Hermetic: caller HOME untouched and temporary working directory cleaned up.
        self.assertEqual(list(self.caller_home.iterdir()), [])
        self.assertFalse((self.base / "caller-engram").exists())
        leftover_tmp = [p.name for p in self.scratch_tmp.iterdir() if p.name.startswith("engram-recall-")]
        self.assertEqual(leftover_tmp, [])

    def test_small_store_table_output_exits_zero(self) -> None:
        core = write_fixture_core(self.base)
        proc = self.run_script("--core", str(core), "--sizes", "small", "--runs", "1")
        self.assertEqual(proc.returncode, 0, (proc.returncode, proc.stdout, proc.stderr))
        self.assertIn("| small |", proc.stdout)
        self.assertIn("output sha256: small=", proc.stdout)

    def test_recall_passes_changed_files_to_locked_command(self) -> None:
        expected_changed = ["scripts/measure_engram_recall.py", "changed.py"]
        real_signature = inspect.signature(measure_engram_recall.memory.locked_command)
        recorded: list[tuple[tuple[Any, ...], dict[str, Any]]] = []

        def fake_changed(repo: dict[str, Any]) -> list[str]:
            self.assertEqual(repo, fake_repo)
            return list(expected_changed)

        def fake_locked(*args: Any, **kwargs: Any) -> dict[str, Any]:
            recorded.append((args, kwargs))
            return {"enabled": True, "notes": 0}

        fake_root = self.base / "memory"
        fake_repo: dict[str, Any] = {"name": "bench", "branch": measure_engram_recall.BRANCH}

        with (
            measure_engram_recall.memory.patched("changed_files", fake_changed),
            measure_engram_recall.memory.patched("locked_command", fake_locked),
        ):
            result = measure_engram_recall.recall(fake_root, fake_repo)

        self.assertEqual(result, {"enabled": True, "notes": 0})
        self.assertEqual(len(recorded), 1)
        call_args, call_kwargs = recorded[0]
        try:
            bound = real_signature.bind(*call_args, **call_kwargs)
        except TypeError as exc:
            self.fail(f"recall() called locked_command with invalid signature {call_args!r}, {call_kwargs!r}: {exc}")
        self.assertIsInstance(bound.arguments["args"], argparse.Namespace)
        self.assertEqual(bound.arguments["args"].command, "recall")
        self.assertEqual(bound.arguments["root"], fake_root)
        self.assertEqual(bound.arguments["repo"], fake_repo)
        self.assertEqual(bound.arguments["changed"], expected_changed)


if __name__ == "__main__":
    unittest.main()
