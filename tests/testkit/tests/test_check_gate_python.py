"""check_gate_python.py's reach: every test root (the test kits, tests/repo, tests/dotfiles, each workspace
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
    # The Python test roots left since tests/repo's, tests/dotfiles', tests/pi-testkit's and pi-gpu's suites became Go
    # (#312): tests/repo's and the test kit's own.
    roots += [ROOT / "tests/repo", ROOT / "tests/testkit/tests"]
    for root in roots:
        tests = set(root.rglob("test_*.py"))
        assert tests, root
        assert tests <= scanned, sorted(path.relative_to(ROOT).as_posix() for path in tests - scanned)


def test_the_shared_helpers_are_scanned_where_they_are() -> None:
    # SHARED skips a path that does not exist: a moved helper must be listed at its new path, never dropped silently.
    missing = [name for name in check_gate_python.SHARED if not (ROOT / name).is_file()]
    assert not missing, missing
    scanned = set(check_gate_python.scanned())
    assert {ROOT / name for name in check_gate_python.SHARED} <= scanned
