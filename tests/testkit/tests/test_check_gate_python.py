"""check_gate_python.py's reach: every test root (the test kits, tests/repo, tests/dotfiles, installer/tests, each workspace
member's tests, tools/*/tests, and each Pi package's Python-driven tests, whichever exist) and the shared helper modules
at their current paths."""
from __future__ import annotations

from pathlib import Path

from loomatic_testkit import check_gate_python

ROOT = Path(__file__).resolve().parents[3]


def test_every_member_test_root_is_scanned() -> None:
    # A member's tests are scanned once it exists: the moved helpers, gpu and discord suites were missed while the
    # roots were listed by hand (#174).
    scanned = set(check_gate_python.scanned())
    # Every tools/<unit> is Go since #310 (no tools/*/tests left): the Pi packages' Python-driven tests are the members'.
    roots = [root for root in (*sorted(ROOT.glob(check_gate_python.MEMBER_TESTS)),
                               *sorted(ROOT.glob(check_gate_python.PACKAGE_TESTS))) if any(root.rglob("test_*.py"))]
    roots.append(ROOT / "tests/repo")
    assert len(roots) > 1
    for root in roots:
        tests = set(root.rglob("test_*.py"))
        assert tests, root
        assert tests <= scanned, sorted(path.relative_to(ROOT).as_posix() for path in tests - scanned)


def test_the_moved_configuration_tests_are_scanned() -> None:
    # The zsh, config precedence and Neovim suites left scripts/ for tests/dotfiles (#174): still scanned there.
    tests = set((ROOT / "tests/dotfiles").glob("test_*.py"))
    assert ROOT / "tests/dotfiles/test_zsh_agent_shell.py" in tests
    assert tests <= set(check_gate_python.scanned()), sorted(path.name for path in tests)


def test_the_pi_packages_python_tests_are_scanned() -> None:
    # pi-gpu's job-shell and one-kit-home suites (pi-packages/pi-gpu/test, #174) start launchers and fakes too.
    tests = set(ROOT.glob("pi-packages/*/test/test_*.py"))
    assert ROOT / "pi-packages/pi-gpu/test/test_gpu_job_shell.py" in tests
    assert tests <= set(check_gate_python.scanned()), sorted(path.name for path in tests)


def test_the_moved_installer_tests_are_scanned() -> None:
    # The installer's suites left scripts/ for installer/tests (#174): still scanned there.
    tests = set((ROOT / "installer/tests").glob("test_*.py"))
    assert ROOT / "installer/tests/test_bootstrap_manifest.py" in tests
    assert tests <= set(check_gate_python.scanned()), sorted(path.name for path in tests)


def test_the_shared_helpers_are_scanned_where_they_are() -> None:
    # SHARED skips a path that does not exist: a moved helper must be listed at its new path, never dropped silently.
    missing = [name for name in check_gate_python.SHARED if not (ROOT / name).is_file()]
    assert not missing, missing
    scanned = set(check_gate_python.scanned())
    assert {ROOT / name for name in check_gate_python.SHARED} <= scanned
