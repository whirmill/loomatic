#!/usr/bin/env python3
"""Fail when a test builds a PATH whose `python3` can be the system's instead of the gate's interpreter.

A test that spells a system directory itself (`f"{bin}:/usr/bin:/bin"`, `Path("/usr/bin")`) lets every
`#!/usr/bin/env python3` fake, launcher or hook it starts run on /usr/bin/python3: on macOS the Command Line Tools'
Python 3.9, which can crash at start on a busy gate machine and show a "Python quit unexpectedly" dialog. Such a
PATH comes from gate_python.system_path(), which puts the gate's interpreter ahead of the system directories.

Scanned: every test_*.py of the test roots (TEST_ROOTS, every workspace member's tests, MEMBER_TESTS, and every Pi
package's Python-driven tests, PACKAGE_TESTS), and the helper modules the suites share (SHARED, by repository path; history_fixtures.py is the test
kit's). Flagged: a string literal, or a
literal part of an f-string, holding /usr/bin as a whole directory (not a file under it such as /usr/bin/true). A
line of the literal carrying `# gate-python: <reason>` exempts it: a string that is never a PATH (a command line
under test) or a directory whose python3 the test replaces itself.

It proves its own reach on every run: a probe source with one flagged literal of each kind and an exempt one must
give exactly the flagged ones.
"""
from __future__ import annotations

import ast
import re
import sys
from pathlib import Path

# tests/testkit/src/loomatic_testkit/: the editable test kit runs from the repository.
ROOT = Path(__file__).resolve().parents[4]
TEST_ROOTS = ("tests/testkit", "tests/pi-testkit", "tests/repo", "tests/dotfiles", "installer/tests")
MEMBER_TESTS = "tools/*/tests"  # each member's, as it moves in (#174)
PACKAGE_TESTS = "pi-packages/*/test"  # pi-gpu's job-shell and one-kit-home suites
SHARED = ("tools/mux/tests/fakes/fake_rex_hygiene.py", "tools/mux/tests/fakes/fake_mux_fixtures.py",
          "tools/engram/tests/engram_fixture.py", "tests/testkit/src/history_fixtures.py")
SYSTEM_DIR = re.compile(r"/usr/bin(?![\w./-])")
EXEMPT = re.compile(r"#\s*gate-python:\s*\S")
PROBE = '''import os
from pathlib import Path
a = {"PATH": f"{bin}:/usr/bin:/bin"}
b = "/usr/bin:/bin"
c = f"{x}{os.pathsep}/usr/bin{os.pathsep}/bin"
d = Path("/usr/bin")
e = "/usr/bin/true"
f = "env -P /usr/bin:/bin zsh -c true"  # gate-python: a command line under test, never a PATH
'''
PROBE_FLAGGED = {3, 4, 5, 6}


def findings(source: str, name: str) -> list[tuple[int, str]]:
    """(line, literal) of each flagged string literal of a Python source."""
    lines = source.splitlines()
    found = []
    for node in ast.walk(ast.parse(source, filename=name)):
        if not (isinstance(node, ast.Constant) and isinstance(node.value, str)):
            continue
        if not SYSTEM_DIR.search(node.value):
            continue
        span = lines[node.lineno - 1:(node.end_lineno or node.lineno)]
        if any(EXEMPT.search(line) for line in span):
            continue
        found.append((node.lineno, node.value))
    return sorted(set(found))


def scanned() -> list[Path]:
    roots = [*(ROOT / root for root in TEST_ROOTS), *sorted(ROOT.glob(MEMBER_TESTS)), *sorted(ROOT.glob(PACKAGE_TESTS))]
    tests = [path for root in roots for path in root.rglob("test_*.py")]
    return sorted(tests) + [ROOT / name for name in SHARED if (ROOT / name).exists()]


def main() -> int:
    probe = {line for line, _ in findings(PROBE, "<probe>")}
    if probe != PROBE_FLAGGED:
        print(f"[check_gate_python] FAILED: the probe flagged lines {sorted(probe)}, not {sorted(PROBE_FLAGGED)}")
        return 1
    problems = []
    files = scanned()
    for path in files:
        for line, literal in findings(path.read_text(encoding="utf-8"), str(path)):
            problems.append(f"{path.relative_to(ROOT)}:{line}: {literal!r} puts /usr/bin on a PATH without the "
                            "gate's python3: use gate_python.system_path() (or mark `# gate-python: <reason>`)")
    for problem in problems:
        print(problem)
    if problems:
        print(f"[check_gate_python] FAILED: {len(problems)} PATH literal(s) can run the system's python3")
        return 1
    print(f"[check_gate_python] OK: {len(files)} files, no PATH that reaches the system's python3 first")
    return 0


if __name__ == "__main__":
    sys.exit(main())
