#!/usr/bin/env python3
"""Bootstrap bytecode precompilation for installed Python trees (issue #95).

Hermetic: temporary homes and synthetic Git checkouts only; never touches the real $HOME or writes
bytecode into the repository checkout.
"""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Callable
from pathlib import Path

import bytecode_snapshot
from bootstrap import BootstrapApp, load_manifest
from gate_python import system_path
from harness_config import GUARD_DECIDED, GUARD_FRAMED, HOOK_PYTHON

REPO = Path(__file__).resolve().parents[1]
BOOTSTRAP = REPO / "scripts/bootstrap.py"
MANIFEST = load_manifest(REPO / "config/bootstrap.toml")
# PEP 552 checked-hash invalidation bit field (bit 0 = hash-based, bit 1 = check_source):
# 0b00 is timestamp-based, 0b01 is unchecked-hash, 0b11 is checked-hash.
CHECKED_HASH_FLAGS = 0b11
REPO_BYTECODE_ROOTS = (
    REPO / "mux/lib",
    REPO / "pi/.pi/agent/packages/engram-memory/cli",
    REPO / "engram",
    REPO / "herdr",
    REPO / "scripts",
)

# Subprocess shim that runs bootstrap.main() against a synthetic temporary checkout with -B
# (no bytecode in the real checkout) and clean environment isolation.
SYNTHETIC_BOOTSTRAP_RUNNER = """
import sys
from pathlib import Path

scripts_dir, fake_repo = sys.argv[1], sys.argv[2]
sys.path.insert(0, scripts_dir)
import bootstrap

bootstrap.__file__ = str(Path(fake_repo) / "scripts/bootstrap.py")
try:
    raise SystemExit(bootstrap.main(sys.argv[3:]))
except bootstrap.BootstrapError as error:
    print(f"bootstrap error: {error}", file=sys.stderr)
    raise SystemExit(1)
"""


def clean_env(home: Path, **extra: str) -> dict[str, str]:
    """Minimal hermetic environment: temporary HOME, gate_python PATH, no leaked PYTHON*/XDG*/LOOMATIC* vars."""
    return {"HOME": str(home), "PATH": system_path(home / ".local/bin"), **extra}


def run_bootstrap_cli(
    home: Path,
    *args: str,
    repo: Path = REPO,
    env_extra: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    """Run the bootstrap CLI into *home* against *repo* (the real checkout or a synthetic one)."""
    env = clean_env(home, **(env_extra or {}))
    if repo == REPO:
        command = [sys.executable, str(BOOTSTRAP), *args]
    else:
        command = [sys.executable, "-B", "-c", SYNTHETIC_BOOTSTRAP_RUNNER, str(REPO / "scripts"), str(repo), *args]
    return subprocess.run(command, env=env, capture_output=True, text=True, timeout=60, check=False)


def recorded_python_info(home: Path) -> tuple[Path, str, bytes]:
    """Return (HOOK_PYTHON path, cache_tag, magic bytes) as reported by the recorded interpreter itself."""
    python = home / HOOK_PYTHON
    if not (python.is_file() and os.access(python, os.X_OK)):
        raise AssertionError(f"recorded hooks interpreter is missing or not executable: {python}")
    probe = subprocess.run(
        [
            str(python),
            "-B",
            "-c",
            "import importlib.util, json, sys; "
            "print(json.dumps({'tag': sys.implementation.cache_tag, 'magic': importlib.util.MAGIC_NUMBER.hex()}))",
        ],
        env=clean_env(home),
        capture_output=True,
        text=True,
        timeout=30,
        check=True,
    )
    info = json.loads(probe.stdout)
    tag = info["tag"]
    if not isinstance(tag, str) or not tag:
        raise AssertionError(f"recorded interpreter {python} reported no cache_tag: {info!r}")
    return python, tag, bytes.fromhex(info["magic"])


def expected_pyc(py_file: Path, cache_tag: str) -> Path:
    return py_file.parent / "__pycache__" / f"{py_file.stem}.{cache_tag}.pyc"


def installed_py_files(tree: Path) -> list[Path]:
    return sorted(path for path in tree.rglob("*.py") if path.is_file() and "__pycache__" not in path.parts)


def assert_checked_hash_pyc(py_file: Path, cache_tag: str, expected_magic: bytes) -> Path:
    """Assert *py_file* has a matching checked-hash pyc for the recorded interpreter."""
    pyc = expected_pyc(py_file, cache_tag)
    if not pyc.is_file() or pyc.is_symlink():
        raise AssertionError(f"missing compiled bytecode {pyc} for installed module {py_file}")
    data = pyc.read_bytes()
    if len(data) <= 16:
        raise AssertionError(f"pyc {pyc} is too short ({len(data)} bytes) to hold a PEP 552 header and code object")
    if data[:4] != expected_magic:
        raise AssertionError(f"pyc {pyc} magic {data[:4].hex()} != recorded interpreter magic {expected_magic.hex()}")
    (flags,) = struct.unpack("<I", data[4:8])
    if flags != CHECKED_HASH_FLAGS:
        raise AssertionError(
            f"pyc {pyc} header flags are {flags:#04b} ({flags}), expected checked-hash {CHECKED_HASH_FLAGS:#04b} "
            "(never unchecked-hash 0b01 or timestamp 0)"
        )
    if expected_magic == importlib.util.MAGIC_NUMBER:
        expected_hash = importlib.util.source_hash(py_file.read_bytes())
        if data[8:16] != expected_hash:
            raise AssertionError(
                f"pyc {pyc} source hash {data[8:16].hex()} does not match installed source {py_file} "
                f"({expected_hash.hex()})"
            )
    return pyc


def make_synthetic_repo(root: Path) -> tuple[Path, Callable[..., str]]:
    """Build a minimal synthetic Git repository holding the manifest and mux component sources."""
    repo = root / "repo"
    repo.mkdir()
    git_env = {
        "PATH": system_path(),
        "HOME": str(root / "git-home"),
        "GIT_CONFIG_GLOBAL": str(root / "gitconfig"),
        "GIT_CONFIG_NOSYSTEM": "1",
    }
    (root / "git-home").mkdir()

    def git(*args: str) -> str:
        result = subprocess.run(
            ["git", "-c", "user.name=test", "-c", "user.email=test@example.com", *args],
            cwd=repo,
            env=git_env,
            capture_output=True,
            text=True,
            timeout=30,
            check=True,
        )
        return result.stdout.strip()

    git("init", "-q", "-b", "main")
    (repo / "config").mkdir(parents=True)
    shutil.copy2(REPO / "config/bootstrap.toml", repo / "config/bootstrap.toml")
    (repo / "config/retired-paths.json").write_text("{}\n", encoding="utf-8")
    (repo / "skills").mkdir(parents=True)
    shutil.copy2(REPO / "skills/selection.toml", repo / "skills/selection.toml")
    shutil.copytree(
        REPO / "mux",
        repo / "mux",
        ignore=shutil.ignore_patterns("__pycache__", "*.pyc"),
    )
    git("add", "-A")
    git("commit", "-q", "-m", "base")
    return repo, git


class BootstrapBytecodeTests(unittest.TestCase):
    def test_install_precompiles_installed_python_trees_with_checked_hash_and_keeps_checkout_clean(self) -> None:
        """Behavior 1: fresh install compiles every installed .py under the managed Python trees as
        checked-hash pyc for the recorded interpreter's cache_tag, and writes no pyc in the repo checkout."""
        before_repo = bytecode_snapshot.snapshot(*REPO_BYTECODE_ROOTS)
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            result = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux,engram-memory,herdr",
            )
            self.assertEqual(result.returncode, 0, f"stdout:\n{result.stdout}\nstderr:\n{result.stderr}")

            _python, cache_tag, magic = recorded_python_info(home)
            mux_lib = home / ".local/lib/mux"
            engram_lib = home / ".local/share/agent-memory"
            herdr_lib = home / ".local/lib/herdr"

            self.assertTrue(mux_lib.is_dir(), f"missing installed mux tree: {mux_lib}")
            self.assertTrue(engram_lib.is_dir(), f"missing installed agent-memory tree: {engram_lib}")

            mux_files = installed_py_files(mux_lib)
            engram_files = installed_py_files(engram_lib)
            # Sanity: the installed trees contain the key top-level modules and subpackages named by #95.
            mux_rel = {path.relative_to(mux_lib).as_posix() for path in mux_files}
            for expected in (
                "lane_authority.py",
                "herdr_shared.py",
                "herdr_events.py",
                "mux_shared.py",
                "lane_auth/base.py",
                "lane_auth/cli.py",
                "mux_lane/cli.py",
                "mux_rex/client.py",
                "mux_herdr/job.py",
                "mux_dispatch/core.py",
                "mux_job/core.py",
                "mux_service/core.py",
            ):
                self.assertIn(expected, mux_rel, f"expected installed mux module missing: {expected}")
            engram_rel = {path.relative_to(engram_lib).as_posix() for path in engram_files}
            self.assertIn("engram_memory.py", engram_rel)
            self.assertIn("engram_app/__init__.py", engram_rel)

            checked_trees = [mux_lib, engram_lib]
            if herdr_lib.is_dir():
                checked_trees.append(herdr_lib)

            compiled_count = 0
            for tree in checked_trees:
                for py_file in installed_py_files(tree):
                    assert_checked_hash_pyc(py_file, cache_tag, magic)
                    compiled_count += 1
            self.assertGreater(compiled_count, 20, "expected installed Python trees to hold >20 .py modules")

        self.assertEqual(
            bytecode_snapshot.written(before_repo, *REPO_BYTECODE_ROOTS),
            [],
            "bootstrap install wrote bytecode into the repository checkout",
        )

    def test_changed_since_installed_recompiles_after_directory_swap(self) -> None:
        """Behavior 2: install --changed-since installed re-syncs a delete=true directory (dropping its
        __pycache__ in the swap) and leaves fresh checked-hash pyc in place afterwards."""
        # Confirm lane_auth is a delete=true directory sync root in the manifest.
        lane_auth_roots = [
            root for root in MANIFEST["components"]["mux"]["sync_roots"]
            if root.get("target") == "~/.local/lib/mux/lane_auth"
        ]
        self.assertEqual(len(lane_auth_roots), 1)
        self.assertTrue(lane_auth_roots[0].get("delete"), "lane_auth sync_root must be delete=true")

        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            repo, git = make_synthetic_repo(root)
            home = root / "home"
            base_commit = git("rev-parse", "HEAD")

            first = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux",
                repo=repo,
            )
            self.assertEqual(first.returncode, 0, f"stdout:\n{first.stdout}\nstderr:\n{first.stderr}")

            # Record base_commit in installed.json as a completed full install would, so --changed-since installed
            # diffs from base_commit to HEAD.
            record_path = home / ".local/state/loomatic/installed.json"
            record = json.loads(record_path.read_text(encoding="utf-8"))
            record["commit"] = base_commit
            record_path.write_text(json.dumps(record, indent=2, sort_keys=True) + "\n", encoding="utf-8")

            # Modify a module inside a delete=true directory and commit.
            marker = "# changed-since bytecode recompile check\n"
            target_src = repo / "mux/lib/lane_auth/base.py"
            target_src.write_text(target_src.read_text(encoding="utf-8") + marker, encoding="utf-8")
            git("add", "mux/lib/lane_auth/base.py")
            git("commit", "-q", "-m", "update lane_auth.base")

            second = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--changed-since",
                "installed",
                repo=repo,
            )
            self.assertEqual(second.returncode, 0, f"stdout:\n{second.stdout}\nstderr:\n{second.stderr}")

            installed_base = home / ".local/lib/mux/lane_auth/base.py"
            self.assertIn(marker, installed_base.read_text(encoding="utf-8"),
                          "--changed-since installed did not re-sync lane_auth")

            _python, cache_tag, magic = recorded_python_info(home)
            for subdir in ("lane_auth", "mux_lane"):
                pkg_files = installed_py_files(home / ".local/lib/mux" / subdir)
                self.assertTrue(pkg_files, f"no .py files under {subdir}")
                for py_file in pkg_files:
                    assert_checked_hash_pyc(py_file, cache_tag, magic)

    def test_install_cleans_stale_pyc_for_other_cache_tags_and_removed_sources(self) -> None:
        """Behavior 3: stale pyc of another cache tag or of a source no longer installed in a managed
        __pycache__ is removed by install, including in non-delete=true and file-synced directories."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            first = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux,engram-memory",
            )
            self.assertEqual(first.returncode, 0, f"stdout:\n{first.stdout}\nstderr:\n{first.stderr}")

            _python, cache_tag, magic = recorded_python_info(home)
            other_tag = "cpython-399" if cache_tag != "cpython-399" else "cpython-398"

            stale_files = [
                # File-synced top-level ~/.local/lib/mux (not wiped by delete=true directory swap)
                home / ".local/lib/mux/__pycache__" / f"mux_shared.{other_tag}.pyc",
                home / ".local/lib/mux/__pycache__" / f"removed_top_level.{cache_tag}.pyc",
                # Non-delete=true package directory under ~/.local/lib/mux
                home / ".local/lib/mux/mux_rex/__pycache__" / f"client.{other_tag}.pyc",
                home / ".local/lib/mux/mux_rex/__pycache__" / f"removed_rex_mod.{cache_tag}.pyc",
                # Custom-synced ~/.local/share/agent-memory and its engram_app package
                home / ".local/share/agent-memory/__pycache__" / f"engram_memory.{other_tag}.pyc",
                home / ".local/share/agent-memory/engram_app/__pycache__" / f"removed_engram_mod.{cache_tag}.pyc",
            ]
            for stale in stale_files:
                stale.parent.mkdir(parents=True, exist_ok=True)
                stale.write_bytes(b"stale-pyc-payload")

            second = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux,engram-memory",
            )
            self.assertEqual(second.returncode, 0, f"stdout:\n{second.stdout}\nstderr:\n{second.stderr}")

            remaining = [str(path.relative_to(home)) for path in stale_files if path.exists()]
            self.assertEqual(remaining, [], f"stale pyc files survived install: {remaining}")

            # Current valid modules in the same directories still have fresh checked-hash pyc.
            for py_file in (
                home / ".local/lib/mux/mux_shared.py",
                home / ".local/lib/mux/mux_rex/client.py",
                home / ".local/share/agent-memory/engram_memory.py",
                home / ".local/share/agent-memory/engram_app/base.py",
            ):
                assert_checked_hash_pyc(py_file, cache_tag, magic)

    def test_compile_failure_warns_and_continues_compiling_valid_files(self) -> None:
        """Behavior 4: a compile failure (invalid Python file in a synced component) logs a warning,
        does not fail the install (exit 0), and still compiles the remaining valid modules."""
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            repo, git = make_synthetic_repo(root)
            home = root / "home"

            broken_source = repo / "mux/lib/mux_rex/broken_syntax.py"
            broken_source.write_text("def broken(:\n    pass\n", encoding="utf-8")
            git("add", "mux/lib/mux_rex/broken_syntax.py")
            git("commit", "-q", "-m", "add invalid python fixture")

            result = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux",
                repo=repo,
            )
            combined = result.stdout + "\n" + result.stderr
            self.assertEqual(result.returncode, 0, f"compile failure broke the install:\n{combined}")
            self.assertIn("warn", combined.lower(), f"expected a warning on compile failure, got:\n{combined}")

            _python, cache_tag, magic = recorded_python_info(home)
            installed_broken = home / ".local/lib/mux/mux_rex/broken_syntax.py"
            self.assertTrue(installed_broken.is_file(), "source file was not synced")
            self.assertFalse(
                expected_pyc(installed_broken, cache_tag).exists(),
                "uncompilable source must not leave a pyc behind",
            )

            # Valid modules in the same package and in sibling trees are still compiled.
            for py_file in (
                home / ".local/lib/mux/mux_rex/client.py",
                home / ".local/lib/mux/mux_rex/__init__.py",
                home / ".local/lib/mux/lane_authority.py",
                home / ".local/lib/mux/mux_shared.py",
                home / ".local/lib/mux/lane_auth/base.py",
                home / ".local/lib/mux/lane_auth/cli.py",
            ):
                assert_checked_hash_pyc(py_file, cache_tag, magic)

    def test_lane_guard_falls_back_to_source_on_truncated_pyc(self) -> None:
        """Behavior 5: running the installed lane authority guard with -B still yields the exact same
        allow and refuse decisions (no traceback, never failing open or closed) when a lane_auth module's
        pyc has a valid checked-hash header followed by a truncated marshal body (EOFError)."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            install = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux",
            )
            self.assertEqual(install.returncode, 0, f"stdout:\n{install.stdout}\nstderr:\n{install.stderr}")

            python, cache_tag, _magic = recorded_python_info(home)
            mux_lib = home / ".local/lib/mux"
            guard = mux_lib / "lane_authority.py"
            lane_auth = mux_lib / "lane_auth"
            lane_env = clean_env(home, LOOMATIC_LANE="test-lane")

            allow_payload = json.dumps({"tool_input": {"command": "git status"}, "cwd": str(home)})
            deny_payload = json.dumps({"tool_input": {"command": "gh pr merge 1"}, "cwd": str(home)})

            def run_guard(flags: tuple[str, ...], *args: str, stdin: str | None = None) -> subprocess.CompletedProcess[str]:
                return subprocess.run(
                    [str(python), *flags, str(guard), *args],
                    input=stdin,
                    env=lane_env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                    check=False,
                )

            # Baseline with no bytecode cache at all.
            shutil.rmtree(lane_auth / "__pycache__", ignore_errors=True)
            base_claude_allow = run_guard(("-I", "-B"), "claude", GUARD_FRAMED, stdin=allow_payload)
            base_claude_deny = run_guard(("-I", "-B"), "claude", GUARD_FRAMED, stdin=deny_payload)
            base_check_allow = run_guard(("-I", "-B"), "check", "git status")
            base_check_deny = run_guard(("-I", "-B"), "check", "gh pr merge 1")

            self.assertEqual(base_claude_allow.returncode, 0, base_claude_allow.stderr)
            self.assertEqual(base_claude_allow.stdout.strip(), GUARD_DECIDED)
            self.assertEqual(base_claude_deny.returncode, 0, base_claude_deny.stderr)
            self.assertTrue(base_claude_deny.stdout.strip().endswith(GUARD_DECIDED))
            deny_body = json.loads(base_claude_deny.stdout.strip().removesuffix(GUARD_DECIDED))
            self.assertEqual(deny_body["hookSpecificOutput"]["permissionDecision"], "deny")
            self.assertEqual((base_check_allow.returncode, base_check_allow.stdout), (0, ""))
            self.assertEqual(base_check_deny.returncode, 1)
            self.assertIn("merge", base_check_deny.stdout)

            # Corrupt a submodule (lane_auth/guard.py) and the package entry (lane_auth/__init__.py).
            for module_name, target_rel in (("lane_auth.guard", "guard.py"), ("lane_auth", "__init__.py")):
                shutil.rmtree(lane_auth / "__pycache__", ignore_errors=True)
                # Build fresh checked-hash pyc using the recorded interpreter so this test isolates
                # the guard's fallback independently of bootstrap compilation.
                subprocess.run(
                    [
                        str(python),
                        "-B",
                        "-c",
                        "import py_compile, sys; from pathlib import Path; "
                        "[py_compile.compile(str(p), doraise=True, "
                        "invalidation_mode=py_compile.PycInvalidationMode.CHECKED_HASH) "
                        "for p in sorted(Path(sys.argv[1]).glob('*.py'))]",
                        str(lane_auth),
                    ],
                    env=clean_env(home),
                    capture_output=True,
                    text=True,
                    timeout=30,
                    check=True,
                )
                pyc = expected_pyc(lane_auth / target_rel, cache_tag)
                original = pyc.read_bytes()
                self.assertGreater(len(original), 24, f"unexpectedly small pyc: {pyc}")
                # Keep the valid 16-byte checked-hash header plus 4 bytes of marshal data so Python
                # validates the header/hash and raises EOFError: marshal data too short on load.
                pyc.write_bytes(original[:20])

                # Self-check: a plain import of this module raises EOFError: marshal data too short.
                probe = subprocess.run(
                    [str(python), "-B", "-c", f"import sys; sys.path.insert(0, {str(mux_lib)!r}); import {module_name}"],
                    env=clean_env(home),
                    capture_output=True,
                    text=True,
                    timeout=30,
                    check=False,
                )
                self.assertNotEqual(probe.returncode, 0, f"truncated {pyc} did not fail a normal import")
                self.assertIn("EOFError", probe.stderr, f"expected EOFError on truncated {pyc}, got:\n{probe.stderr}")

                before_cache = bytecode_snapshot.snapshot(mux_lib)
                for flags in (("-B",), ("-I", "-B")):
                    claude_allow = run_guard(flags, "claude", GUARD_FRAMED, stdin=allow_payload)
                    claude_deny = run_guard(flags, "claude", GUARD_FRAMED, stdin=deny_payload)
                    check_allow = run_guard(flags, "check", "git status")
                    check_deny = run_guard(flags, "check", "gh pr merge 1")

                    for label, actual, baseline in (
                        (f"[{target_rel}] {flags} claude allow", claude_allow, base_claude_allow),
                        (f"[{target_rel}] {flags} claude deny", claude_deny, base_claude_deny),
                        (f"[{target_rel}] {flags} check allow", check_allow, base_check_allow),
                        (f"[{target_rel}] {flags} check deny", check_deny, base_check_deny),
                    ):
                        self.assertNotIn("Traceback", actual.stderr, f"{label} printed a traceback:\n{actual.stderr}")
                        self.assertNotIn("EOFError", actual.stderr, f"{label} leaked EOFError:\n{actual.stderr}")
                        self.assertEqual(
                            (actual.returncode, actual.stdout),
                            (baseline.returncode, baseline.stdout),
                            f"{label} differed from clean baseline (stderr={actual.stderr!r})",
                        )
                self.assertEqual(
                    bytecode_snapshot.written(before_cache, mux_lib),
                    [],
                    f"[{target_rel}] guard run with -B wrote or rewrote bytecode during fallback",
                )

    def test_runtime_runs_with_dash_B_write_no_bytecode(self) -> None:
        """Behavior 6: running installed Python entry points with -B writes no new bytecode files,
        even on a cold cache miss (verified with bytecode_snapshot)."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            install = run_bootstrap_cli(
                home,
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                "--components",
                "mux,engram-memory",
            )
            self.assertEqual(install.returncode, 0, f"stdout:\n{install.stdout}\nstderr:\n{install.stderr}")

            python, _cache_tag, _magic = recorded_python_info(home)
            mux_lib = home / ".local/lib/mux"
            engram_lib = home / ".local/share/agent-memory"

            # Remove any compiled caches so every import is a cache miss that would write .pyc without -B.
            for tree in (mux_lib, engram_lib):
                for cache in list(tree.rglob("__pycache__")):
                    shutil.rmtree(cache)

            watched = (mux_lib, engram_lib, *REPO_BYTECODE_ROOTS)
            before = bytecode_snapshot.snapshot(*watched)

            runs = [
                ([str(python), "-I", "-B", str(mux_lib / "lane_authority.py"), "check", "git status"], 0, {"LOOMATIC_LANE": "l"}),
                ([str(python), "-I", "-B", str(mux_lib / "lane_authority.py"), "check", "gh pr merge 1"], 1, {"LOOMATIC_LANE": "l"}),
                ([str(python), "-B", str(home / ".local/bin/lane"), "--help"], 0, {}),
                ([str(python), "-B", str(engram_lib / "engram_memory.py"), "--help"], 0, {}),
            ]
            for command, expected_rc, extra in runs:
                proc = subprocess.run(
                    command,
                    env=clean_env(home, **extra),
                    capture_output=True,
                    text=True,
                    timeout=30,
                    check=False,
                )
                self.assertEqual(proc.returncode, expected_rc, f"{command} stderr:\n{proc.stderr}")

            self.assertEqual(
                bytecode_snapshot.written(before, *watched),
                [],
                "runs with -B wrote bytecode cache files",
            )

    def test_rollback_leaves_no_orphan_pycache_in_managed_trees(self) -> None:
        """Issue #95 AC6: when a later component fails and the configuration journal rolls back a fresh
        install, no orphan __pycache__ or .pyc remains under the home's managed Python trees."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
            real_sync = app.sync_component

            def fail_after_python_trees(name: str) -> None:
                if name == "git":
                    raise OSError("injected failure after mux and engram-memory synced")
                real_sync(name)

            app.sync_component = fail_after_python_trees  # type: ignore[method-assign]
            with contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(OSError, "injected failure"):
                app.apply_install(
                    components=["mux", "engram-memory", "git"],
                    dependencies=[],
                    skip_dependency_install=True,
                    deps_only=False,
                )
            if home.exists():
                self.assertEqual(list(home.rglob("__pycache__")), [], "rollback left orphan __pycache__ directories")
                self.assertEqual(list(home.rglob("*.pyc")), [], "rollback left orphan .pyc files")


if __name__ == "__main__":
    unittest.main()
