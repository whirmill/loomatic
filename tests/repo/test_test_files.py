"""Where the repository's tests live and that each one runs (stage 7f: scripts/test_script_checks.py's file checks
until then, scanning the new test roots): every test file sits in its unit's test directory or under tests/ (a Go
test beside its package, in its unit, internal/ or the Go test kit), pytest
finds a test in every test_*.py (a file without one would pass silently), and no Python bytecode is tracked."""
from __future__ import annotations

import ast
import subprocess
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
# The test roots, as globs: the repository-level suites and kits (pr-gate), each unit's tests (its workflow) and the
# dotfiles' configuration tests (unit-dotfiles). The CI workflows run each of them (test_ci_paths.py).
PYTHON_TEST_ROOTS = ("tests/repo", "tests/testkit/tests", "tests/pi-testkit", "tests/dotfiles", "installer/tests",
                     "tools/*/tests", "pi-packages/*/test")
NODE_TEST_ROOTS = ("tests/pi-testkit", "pi-packages/*/test")
# Go tests sit beside their package, as Go requires (the Go port, #303): in a unit's directory, the shared packages
# (internal/), the Go test kit, or the Go repository tests (tests/repo, tests/dotfiles, tests/pi-testkit: pr-gate's
# Go step, #312).
GO_TEST_ROOTS = ("tools/*", "installer", "internal", "tests/gokit", "tests/repo", "tests/dotfiles", "tests/pi-testkit")


def repository_files(pattern: str) -> list[Path]:
    """The tracked and untracked (not ignored) files of the checkout matching a Git pathspec glob."""
    listed = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z", "--cached", "--others", "--exclude-standard",
                             "--", pattern], capture_output=True, check=True).stdout.decode()
    return sorted({ROOT / name for name in listed.split("\0") if name and (ROOT / name).is_file()})


def under(path: Path, roots: tuple[str, ...]) -> bool:
    return any(path.parent == directory or directory in path.parents
               for root in roots for directory in ROOT.glob(root))


def has_tests(path: Path) -> bool:
    """Whether pytest collects something from the file: a unittest TestCase or a top-level test_* function or
    Test* class."""
    tree = ast.parse(path.read_text(), str(path))
    for node in tree.body:
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)) and node.name.startswith("test"):
            return True
        if isinstance(node, ast.ClassDef) and (node.name.startswith("Test") or any(
                ast.unparse(base).endswith("TestCase") for base in node.bases)):
            return True
    return False


@pytest.fixture(scope="module")
def checkout() -> None:
    if not (ROOT / ".git").exists():
        pytest.skip("not a Git checkout")


def test_every_test_file_sits_in_a_test_root(checkout: None) -> None:
    python = repository_files("*test_*.py")
    assert ROOT / "tests/repo/test_test_files.py" in python
    assert [str(path.relative_to(ROOT)) for path in python if not under(path, PYTHON_TEST_ROOTS)] == []
    node = repository_files("*test_*.mjs")
    assert ROOT / "tests/pi-testkit/test_lane_markers.mjs" in node
    assert [str(path.relative_to(ROOT)) for path in node if not under(path, NODE_TEST_ROOTS)] == []
    go = [path for path in repository_files("*_test.go") if path.relative_to(ROOT).parts[0] != "vendor"]
    assert {ROOT / "tests/gokit/gokit_test.go", ROOT / "internal/cli/cli_test.go"} <= set(go)
    assert [str(path.relative_to(ROOT)) for path in go if not under(path, GO_TEST_ROOTS)] == []


def test_every_test_file_runs(checkout: None) -> None:
    """pytest finds tests in every test_*.py of the test roots."""
    files = sorted(path for root in PYTHON_TEST_ROOTS for directory in ROOT.glob(root)
                   for path in directory.rglob("test_*.py"))
    assert ROOT / "tests/repo/test_test_files.py" in files
    # A globbed root's files are found too (tools/*/tests held mux's Python suites until the loomux switchover, #310).
    assert ROOT / "pi-packages/pi-gpu/test/test_gpu_job_shell.py" in files
    assert [str(path.relative_to(ROOT)) for path in files if not has_tests(path)] == [], \
        "pytest finds no test in these files"


def test_no_tracked_bytecode(checkout: None) -> None:
    """No Python bytecode is tracked (the .gitignore negations under codex/ can re-include caches)."""
    tracked = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z"], capture_output=True, check=True).stdout
    assert [path for path in tracked.decode().split("\0")
            if "__pycache__/" in path or path.endswith((".pyc", ".pyo"))] == []
