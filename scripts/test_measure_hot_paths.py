#!/usr/bin/env python3
"""Hermetic smoke and contract tests for scripts/measure_hot_paths.py (#92).

Checks CLI contract, JSON schema, --only selection, missing-core skip handling,
git subprocess counts, and HOME/XDG/__pycache__ isolation. No timing thresholds.
"""
from __future__ import annotations

import argparse
import inspect
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest import mock

sys.dont_write_bytecode = True

import measure_engram_recall
import measure_hot_paths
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


OID_RE = re.compile(r"^[0-9a-f]{40,64}$")


def find_real_git() -> str:
    """Locate a real git binary, never a lane shim."""
    candidate = shutil.which("git", path=system_path())
    if candidate:
        return os.path.realpath(candidate)
    unshimmed = os.pathsep.join(
        entry
        for entry in os.environ.get("PATH", "").split(os.pathsep)
        if entry and not (Path(entry) / "lane-shim.sh").exists()
    )
    candidate = shutil.which("git", path=unshimmed)
    assert candidate is not None, "git is required"
    return os.path.realpath(candidate)


def path_with_git(base: Path) -> str:
    """Hermetic PATH built with gate_python.system_path(), ensuring git is reachable."""
    base_path = system_path()
    if shutil.which("git", path=base_path):
        return base_path
    real_git = find_real_git()
    git_dir = base / "git-bin"
    git_dir.mkdir(exist_ok=True)
    link = git_dir / "git"
    if not link.exists():
        link.symlink_to(real_git)
    return system_path(git_dir)


def write_fixture_core(directory: Path) -> Path:
    core = directory / "fixture-engram"
    core.write_text(f"#!{sys.executable}\n" + FIXTURE_CORE, encoding="utf-8")
    core.chmod(0o700)
    return core


def build_isolated_env(
    base: Path,
    *,
    path: str,
    allow_bytecode: bool = False,
    extra_env: dict[str, str] | None = None,
) -> dict[str, str]:
    caller_home = base / "caller-home"
    caller_home.mkdir(exist_ok=True)
    scratch_tmp = base / "tmp"
    scratch_tmp.mkdir(exist_ok=True)
    env = {
        "PATH": path,
        "HOME": str(caller_home),
        "XDG_CONFIG_HOME": str(base / "xdg-config"),
        "XDG_DATA_HOME": str(base / "xdg-data"),
        "XDG_STATE_HOME": str(base / "xdg-state"),
        "XDG_CACHE_HOME": str(base / "xdg-cache"),
        "PI_ENGRAM_HOME": str(base / "caller-engram"),
        "TMPDIR": str(scratch_tmp),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": os.devnull,
    }
    if not allow_bytecode:
        env["PYTHONDONTWRITEBYTECODE"] = "1"
    if extra_env:
        env.update(extra_env)
    return env


def run_measure_script(env: dict[str, str], *args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT), *args],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
        check=False,
    )


class _ReportAssertions(unittest.TestCase):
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


class MeasureHotPathsTests(_ReportAssertions):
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

    def make_env(
        self,
        *,
        allow_bytecode: bool = False,
        extra_env: dict[str, str] | None = None,
    ) -> dict[str, str]:
        return build_isolated_env(
            self.base,
            path=self.path,
            allow_bytecode=allow_bytecode,
            extra_env=extra_env,
        )

    def run_script(
        self,
        *args: str,
        allow_bytecode: bool = False,
        extra_env: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return run_measure_script(
            self.make_env(allow_bytecode=allow_bytecode, extra_env=extra_env),
            *args,
        )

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

    def test_git_shim_fast_ignores_caller_editor_pager_and_askpass(self) -> None:
        caller_env = {
            "PAGER": "less -FRX",
            "EDITOR": "code --wait",
            "VISUAL": "hx",
            "SSH_ASKPASS": "/tmp/x askpass",
        }
        report = self.parse_report(
            self.run_script(
                "--json",
                "--repeat",
                "1",
                "--warmup",
                "0",
                "--only",
                "git-shim-fast",
                extra_env=caller_env,
            )
        )
        rows = report["measurements"]
        self.assertEqual([row["name"] for row in rows], ["git-shim-fast"])
        row = rows[0]
        self.assert_ok_row(row, expected_runs=1)
        self.assertEqual(row["git_processes"], 1, row)

    def test_pre_push_hook_checks_pending_update_after_pushes(self) -> None:
        real_git = find_real_git()
        spy_dir = self.base / "spy-git"
        spy_dir.mkdir()
        spy_log = self.base / "merge-base.log"
        spy_git = spy_dir / "git"
        spy_git.write_text(
            "#!/bin/sh\n"
            "_prev=\n"
            "_cap=0\n"
            'for _arg in "$@"; do\n'
            '  if [ "$_cap" = 1 ]; then\n'
            f'    printf \'%s \' "$_arg" >> {shlex.quote(str(spy_log))}\n'
            '  elif [ "$_prev" = merge-base ] && [ "$_arg" = --is-ancestor ]; then\n'
            "    _cap=1\n"
            "  fi\n"
            "  _prev=$_arg\n"
            "done\n"
            f'[ "$_cap" = 1 ] && printf \'\\n\' >> {shlex.quote(str(spy_log))}\n'
            f'exec {shlex.quote(real_git)} "$@"\n',
            encoding="utf-8",
        )
        spy_git.chmod(0o755)

        report = self.parse_report(
            self.run_script(
                "--json",
                "--repeat",
                "1",
                "--warmup",
                "0",
                "--only",
                "push-direct",
                "--only",
                "push-lane",
                "--only",
                "pre-push-hook",
                extra_env={"PATH": system_path(spy_dir)},
            )
        )
        by_name = {row["name"]: row for row in report["measurements"]}
        self.assertEqual(list(by_name), ["push-direct", "push-lane", "pre-push-hook"])
        for name in ("push-direct", "push-lane", "pre-push-hook"):
            self.assert_ok_row(by_name[name], expected_runs=1)
        self.assertIn("merge-base --is-ancestor", by_name["pre-push-hook"]["git_calls"], by_name["pre-push-hook"])

        self.assertTrue(spy_log.exists(), "expected spy git to record merge-base --is-ancestor calls")
        lines = [line.strip() for line in spy_log.read_text(encoding="utf-8").splitlines() if line.strip()]
        self.assertGreaterEqual(len(lines), 2, lines)
        for line in lines:
            tokens = [tok for tok in line.split() if tok != "--"]
            self.assertEqual(len(tokens), 2, f"unexpected merge-base --is-ancestor args: {line!r}")
            old, local = tokens
            self.assertRegex(old, OID_RE, line)
            self.assertRegex(local, OID_RE, line)
            self.assertNotEqual(old, "0" * len(old), line)
            self.assertNotEqual(local, "0" * len(local), line)
            self.assertNotEqual(
                old,
                local,
                f"pre-push-hook received a no-op update (local == remote == {old}) after push-direct/push-lane",
            )

    def test_engram_git_phase_matches_cli_recall_repository_path(self) -> None:
        memory = measure_engram_recall.memory
        work = self.base / "engram-group"
        work.mkdir()
        core = write_fixture_core(self.base)
        results = {
            "engram-git": measure_hot_paths.Result("engram-git", measure_hot_paths.MEASUREMENTS["engram-git"][1])
        }

        active_log: list[tuple[str, dict[str, Any], Any]] | None = None
        capture_env = False
        measured_runs: list[list[tuple[str, dict[str, Any], Any]]] = []
        measured_env: dict[str, str] | None = None

        def wrap_memory_call(name: str) -> Any:
            original = getattr(memory, name)
            signature = inspect.signature(original)

            def spy(*args: Any, **kwargs: Any) -> Any:
                nonlocal measured_env
                bound = signature.bind(*args, **kwargs)
                bound.apply_defaults()
                if capture_env and measured_env is None:
                    measured_env = dict(os.environ)
                outcome = original(*args, **kwargs)
                if active_log is not None:
                    active_log.append((name, dict(bound.arguments), outcome))
                return outcome

            return spy

        original_measure_one = measure_hot_paths.measure_one

        def spy_measure_one(
            result: measure_hot_paths.Result,
            counter: measure_hot_paths.GitCounter | None,
            run: Any,
            warmup: int,
            repeat: int,
            before: Any = None,
            after: Any = None,
        ) -> None:
            def traced_run(counted: dict[str, str] | None) -> None:
                nonlocal active_log, capture_env
                batch: list[tuple[str, dict[str, Any], Any]] = []
                active_log = batch
                capture_env = counted is None
                try:
                    run(counted)
                finally:
                    active_log = None
                    capture_env = False
                    measured_runs.append(batch)

            original_measure_one(result, counter, traced_run, warmup, repeat, before, after)

        with (
            memory.patched("repository", wrap_memory_call("repository")),
            memory.patched("check_root", wrap_memory_call("check_root")),
            memory.patched("changed_files", wrap_memory_call("changed_files")),
            mock.patch.object(measure_hot_paths, "measure_one", spy_measure_one),
            mock.patch.dict(os.environ, self.make_env(), clear=True),
        ):
            measure_hot_paths.engram_group(
                ["engram-git"], work, warmup=0, repeat=1, results=results, core=core, notes=5
            )

            engram_git = results["engram-git"]
            self.assertEqual(engram_git.status, "ok", engram_git)
            self.assertEqual(len(measured_runs), 2, measured_runs)
            self.assertEqual(measured_runs[0], measured_runs[1], measured_runs)
            measured_calls = measured_runs[0]
            self.assertEqual([name for name, _, _ in measured_calls], ["repository", "check_root", "changed_files"])
            self.assertIsNotNone(measured_env)
            assert measured_env is not None

            checkout = Path(measured_calls[0][1]["cwd"])
            root = Path(measured_env["PI_ENGRAM_HOME"])
            self.assertTrue(checkout.is_dir(), checkout)
            self.assertTrue(checkout.is_relative_to(work), checkout)
            self.assertTrue(root.is_dir(), root)
            self.assertTrue(root.is_relative_to(work), root)

            cli_calls: list[tuple[str, dict[str, Any], Any]] = []
            cli_env = {**measured_env, "PI_ENGRAM_SYNC": "manual"}
            active_log = cli_calls
            try:
                with mock.patch.dict(os.environ, cli_env, clear=True):
                    cli_result = memory.execute(argparse.Namespace(command="recall", source="startup"), checkout)
            finally:
                active_log = None

        self.assertIsInstance(cli_result, dict, cli_result)
        self.assertIs(cli_result.get("enabled"), True, cli_result)

        measured_invocations = [(name, kwargs) for name, kwargs, _ in measured_calls]
        cli_invocations = [(name, kwargs) for name, kwargs, _ in cli_calls]
        self.assertEqual(measured_invocations, cli_invocations)

        repo_kwargs, repo_value = measured_calls[0][1], measured_calls[0][2]
        self.assertIs(repo_kwargs.get("recall"), True, repo_kwargs)
        self.assertEqual(repo_value, cli_calls[0][2])

        self.assertEqual(measured_calls[1][1].get("repo"), repo_value)
        self.assertEqual(measured_calls[2][1].get("repo"), repo_value)
        self.assertTrue(measured_calls[2][2], measured_calls[2])
        self.assertEqual(measured_calls[2][2], cli_calls[2][2])
        self.assertEqual(engram_git.details.get("changed_files"), len(measured_calls[2][2]))


class FullRunMeasureHotPathsTests(_ReportAssertions):
    """One shared full run (all 14 measurements, no --only) covering full-run status and count invariants."""

    temp: tempfile.TemporaryDirectory[str]
    report: dict[str, Any]
    by_name: dict[str, dict[str, Any]]

    @classmethod
    def setUpClass(cls) -> None:
        super().setUpClass()
        cls.temp = tempfile.TemporaryDirectory(prefix="test-measure-hot-paths-full-")
        cls.addClassCleanup(cls.temp.cleanup)
        base = Path(cls.temp.name).resolve()
        core = write_fixture_core(base)
        env = build_isolated_env(base, path=path_with_git(base))
        proc = run_measure_script(
            env,
            "--json",
            "--repeat",
            "1",
            "--warmup",
            "0",
            "--engram-notes",
            "5",
            "--core",
            str(core),
        )
        if proc.returncode != 0:
            raise AssertionError(f"Full run failed: rc={proc.returncode}\nstdout={proc.stdout}\nstderr={proc.stderr}")
        cls.report = json.loads(proc.stdout)
        cls.by_name = {row["name"]: row for row in cls.report["measurements"]}

    def test_full_run_all_measurements_ok_and_git_counts(self) -> None:
        self.assertEqual(self.report["repeat"], 1)
        self.assertEqual(self.report["warmup"], 0)
        self.assert_interpreter_shape(self.report["interpreter"])

        rows = self.report["measurements"]
        self.assertIsInstance(rows, list)
        self.assertEqual([row["name"] for row in rows], list(EXPECTED_MEASUREMENTS))
        for row in rows:
            self.assert_ok_row(row, expected_runs=1)

        self.assertEqual(self.by_name["git-direct"]["git_processes"], 1, self.by_name["git-direct"])
        self.assertEqual(self.by_name["git-shim-fast"]["git_processes"], 1, self.by_name["git-shim-fast"])
        self.assertGreaterEqual(self.by_name["git-shim-guarded"]["git_processes"], 2, self.by_name["git-shim-guarded"])
        self.assertGreaterEqual(self.by_name["git-shim-refused"]["git_processes"], 1, self.by_name["git-shim-refused"])
        self.assertEqual(self.by_name["push-direct"]["git_processes"], 1, self.by_name["push-direct"])
        self.assertGreaterEqual(self.by_name["push-lane"]["git_processes"], 1, self.by_name["push-lane"])
        self.assertGreaterEqual(self.by_name["pre-push-hook"]["git_processes"], 1, self.by_name["pre-push-hook"])
        self.assertEqual(self.by_name["engram-interpreter"]["git_processes"], 0, self.by_name["engram-interpreter"])

        engram_imports = self.by_name["engram-imports"]
        self.assertEqual(engram_imports["git_processes"], 0, engram_imports)
        self.assertIn("imports_only_median_ms", engram_imports["details"], engram_imports)
        imports_only = engram_imports["details"]["imports_only_median_ms"]
        self.assertIsInstance(imports_only, (int, float), engram_imports)
        self.assertNotIsInstance(imports_only, bool, engram_imports)

        self.assertGreaterEqual(self.by_name["engram-git"]["git_processes"], 1, self.by_name["engram-git"])
        self.assertEqual(self.by_name["engram-core"]["git_processes"], 0, self.by_name["engram-core"])
        self.assertGreaterEqual(self.by_name["engram-cli"]["git_processes"], 1, self.by_name["engram-cli"])
        self.assertGreaterEqual(self.by_name["engram-hook"]["git_processes"], 1, self.by_name["engram-hook"])
        self.assertEqual(self.by_name["lane-status"]["git_processes"], 0, self.by_name["lane-status"])

    def test_push_lane_counts_pre_push_hook_git_processes(self) -> None:
        push_lane = self.by_name["push-lane"]
        pre_push = self.by_name["pre-push-hook"]
        self.assertGreaterEqual(
            push_lane["git_processes"],
            pre_push["git_processes"] + 2,
            (push_lane, pre_push),
        )

    def test_engram_git_matches_engram_cli_git_count(self) -> None:
        engram_git = self.by_name["engram-git"]
        engram_cli = self.by_name["engram-cli"]
        self.assertEqual(
            engram_git["git_processes"],
            engram_cli["git_processes"],
            (engram_git, engram_cli),
        )

    def test_engram_git_matches_cli_and_hook_recall_git_calls(self) -> None:
        engram_git = self.by_name["engram-git"]
        engram_cli = self.by_name["engram-cli"]
        engram_hook = self.by_name["engram-hook"]

        self.assertTrue(engram_git["git_calls"], engram_git)
        self.assertEqual(engram_git["git_calls"], engram_cli["git_calls"], (engram_git, engram_cli))
        self.assertEqual(engram_git["git_calls"], engram_hook["git_calls"], (engram_git, engram_hook))


if __name__ == "__main__":
    unittest.main()
