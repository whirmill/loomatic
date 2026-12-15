"""The shim that runs what pytest does not collect itself, one subprocess each (script_checks.py), and the
gate's repository-level checks: what the test files must look like, no tracked bytecode, the bootstrap dry run.
Hermetic: the conftest environment, temporary homes."""
from __future__ import annotations

import ast
import os
import tomllib
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import pytest

from script_checks import GATE_SCRIPTS, ROOT, SCRIPTS, node_tests

TIMEOUT = 900


def run(command: list[str], env: dict[str, str] | None = None) -> None:
    result = subprocess.run(command, cwd=ROOT, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, text=True, errors="replace", timeout=TIMEOUT, check=False)
    if result.returncode:
        pytest.fail(f"{' '.join(command)} exited {result.returncode}:\n{result.stdout}", pytrace=False)


@pytest.mark.parametrize("script", node_tests())
def test_node(script: str) -> None:
    if not shutil.which("node"):
        pytest.fail("node is not on PATH: the Node tests need Node >= 23.6", pytrace=False)
    run(["node", str(ROOT / script)])


@pytest.mark.parametrize("command", GATE_SCRIPTS, ids=lambda command: Path(command[0]).name)
def test_gate_script(command: tuple[str, ...]) -> None:
    run([sys.executable, str(ROOT / command[0]), *command[1:]])


def test_bootstrap_dry_run() -> None:
    with tempfile.TemporaryDirectory(prefix="loomatic-check-all-") as raw:
        home = Path(raw) / "home"
        run([sys.executable, str(ROOT / "installer/sync.py"), "install", "--yes", "--skip-dependency-install",
             "--dry-run", "--home", str(home)], env=os.environ | {"HOME": str(home)})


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


def test_every_test_file_runs() -> None:
    """pytest finds tests in every test_*.py of its testpaths (a file without one would pass silently)."""
    testpaths = tomllib.loads((ROOT / "pyproject.toml").read_text())["tool"]["pytest"]["ini_options"]["testpaths"]
    files = sorted(path for directory in testpaths for path in (ROOT / directory).rglob("test_*.py"))
    assert SCRIPTS / "test_script_checks.py" in files
    assert [str(path.relative_to(ROOT)) for path in files if not has_tests(path)] == [], \
        "pytest finds no test in these files"


def test_no_tracked_bytecode() -> None:
    """No Python bytecode is tracked (the .gitignore negations under codex/ can re-include caches)."""
    if not (ROOT / ".git").exists():
        pytest.skip("not a Git checkout")
    tracked = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z"], capture_output=True, check=True).stdout
    assert [path for path in tracked.decode().split("\0")
            if "__pycache__/" in path or path.endswith((".pyc", ".pyo"))] == []
