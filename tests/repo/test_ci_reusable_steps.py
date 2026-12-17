"""The reusable unit workflows' multi-unit steps (stage 17, #240): the macOS nightly runs several units in one job.

_python-unit.yml's Tests step runs one pytest invocation per line of `pytest-paths` (a unit keeps its own
configuration; a folded one-line value stays one invocation); _node-unit.yml's Manifest, Node tests and Python tests
steps take one package per line of `package`, with its own `node-tests`/`python-tests` words. Every line runs even when
an earlier one failed, and the step fails if any did. Each step's `run:` script is run as GitHub runs it (`bash
--noprofile --norc -eo pipefail`) against fake `uv`, `node` and `npm` that log their arguments and fail for a path
named `broken`. On macOS the PATH's /bin/bash is the system 3.2 the steps must stay portable to.
"""
from __future__ import annotations

import re
import subprocess
import textwrap
from pathlib import Path

from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github/workflows"
FAKE = """#!/bin/sh
echo "$(basename "$0") $*" >> "$FAKE_LOG"
case "$*" in *broken*) exit 3 ;; esac
exit 0
"""


def step_script(file: str, step: str) -> str:
    """The `run:` script (a `|` block or one line) of the step named `step` of a reusable workflow."""
    lines = (WORKFLOWS / file).read_text(encoding="utf-8").splitlines()
    start = lines.index(f"      - name: {step}")
    run = next((index for index in range(start + 1, len(lines)) if lines[index].startswith("        run: ")), None)
    assert run is not None, f"{file}: {step} has no run"
    assert all(not line.startswith("      - ") for line in lines[start + 1:run]), f"{file}: {step} has no run"
    if lines[run] != "        run: |":
        return lines[run].removeprefix("        run: ") + "\n"
    block = []
    for line in lines[run + 1:]:
        if line.strip() and not line.startswith("          "):
            break
        block.append(line)
    return textwrap.dedent("\n".join(block)) + "\n"


def run_step(tmp_path: Path, file: str, step: str, env: dict[str, str]) -> tuple[int, list[str], str]:
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir(exist_ok=True)
    for name in ("uv", "node", "npm"):
        (bin_dir / name).write_text(FAKE, encoding="utf-8")
        (bin_dir / name).chmod(0o755)
    log = tmp_path / "calls.log"
    log.write_text("", encoding="utf-8")
    script = tmp_path / "step.sh"
    script.write_text(step_script(file, step), encoding="utf-8")
    (tmp_path / "runner-temp").mkdir(exist_ok=True)
    done = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", str(script)], cwd=tmp_path,
                          env={"PATH": system_path(bin_dir), "HOME": str(tmp_path), "FAKE_LOG": str(log),
                               "RUNNER_TEMP": str(tmp_path / "runner-temp"), **env},
                          capture_output=True, text=True, timeout=60, check=False)
    return done.returncode, log.read_text(encoding="utf-8").splitlines(), done.stdout + done.stderr


def test_python_tests_run_one_invocation_per_line_and_fail_if_any_did(tmp_path: Path) -> None:
    lines = "tools/engram\ntools/broken\n\ntests/repo tests/testkit tests/pi-testkit\n"
    code, calls, output = run_step(tmp_path, "_python-unit.yml", "Tests", {"PYTEST_PATHS": lines})
    flags = "-n auto --dist=worksteal -ra"
    assert calls == [f"uv run --locked pytest tools/engram {flags}", f"uv run --locked pytest tools/broken {flags}",
                     f"uv run --locked pytest tests/repo tests/testkit tests/pi-testkit {flags}"], output
    assert code == 1
    assert "::error title=pytest failed (exit 3)::tools/broken" in output


def test_python_tests_keep_a_one_line_value_one_invocation(tmp_path: Path) -> None:
    # The pull request workflows' values and a folded (>-) shard list: one line, one invocation.
    paths = "tools/mux/tests/lane/test_lane_close.py tools/mux/tests/lane/test_lane_watch.py"
    code, calls, output = run_step(tmp_path, "_python-unit.yml", "Tests", {"PYTEST_PATHS": paths})
    assert (code, calls) == (0, [f"uv run --locked pytest {paths} -n auto --dist=worksteal -ra"]), output


PACKAGES = "pi-packages/broken node-tests\npi-packages/plain\npi-packages/kit python-tests\ntests/kit node-tests\n"


def packages(tmp_path: Path) -> None:
    for name, test in (("pi-packages/broken", "test_a.mjs"), ("pi-packages/plain", "test_b.mjs"),
                       ("tests/kit", "test_c.mjs"), ("pi-packages/kit/test", "test_d.py")):
        (tmp_path / name).mkdir(parents=True, exist_ok=True)
        (tmp_path / name / test).write_text("", encoding="utf-8")


def test_node_tests_run_each_package_its_line_names_and_fail_if_any_did(tmp_path: Path) -> None:
    packages(tmp_path)
    code, calls, output = run_step(tmp_path, "_node-unit.yml", "Node tests",
                                   {"PACKAGES": PACKAGES, "NODE_TESTS": "false"})
    # pi-packages/plain has tests but no node-tests word, pi-packages/kit only python-tests.
    assert calls == ["node --test pi-packages/broken/test_a.mjs", "node --test tests/kit/test_c.mjs"], output
    assert code == 1
    # xargs reports the command's failure with its own status (GNU: 123).
    assert re.search(r"^::error title=node tests failed \(exit \d+\)::pi-packages/broken$", output, re.MULTILINE)


def test_node_tests_fail_on_a_named_package_without_tests(tmp_path: Path) -> None:
    # No empty node --test: the job-wide flag names every package, and pi-packages/kit has no test_*.mjs.
    packages(tmp_path)
    code, calls, output = run_step(tmp_path, "_node-unit.yml", "Node tests",
                                   {"PACKAGES": "pi-packages/kit\npi-packages/plain\n", "NODE_TESTS": "true"})
    assert calls == ["node --test pi-packages/plain/test_b.mjs"], output
    assert code == 1 and "no test_*.mjs under pi-packages/kit" in output


def test_python_tests_and_manifests_run_per_package_line(tmp_path: Path) -> None:
    packages(tmp_path)
    code, calls, output = run_step(tmp_path, "_node-unit.yml", "Python tests",
                                   {"PACKAGES": PACKAGES, "PYTHON_TESTS": "false"})
    assert (code, calls) == (0, ["uv run --locked pytest pi-packages/kit -n auto -ra"]), output
    # A failing package does not stop the next one, and the step fails.
    code, calls, output = run_step(tmp_path, "_node-unit.yml", "Python tests",
                                   {"PACKAGES": "pi-packages/broken python-tests\n" + PACKAGES, "PYTHON_TESTS": "false"})
    assert calls == [f"uv run --locked pytest pi-packages/{name} -n auto -ra" for name in ("broken", "kit")], output
    assert code == 1
    assert "::error title=python tests failed (exit 3)::pi-packages/broken" in output
    code, calls, output = run_step(tmp_path, "_node-unit.yml", "Manifest", {"PACKAGES": PACKAGES})
    assert calls == [f"npm pack --dry-run --workspace pi-packages/{name}" for name in ("broken", "plain", "kit")]
    assert code == 1, output


def steps(file: str) -> list[dict[str, str]]:
    """A reusable workflow's steps: each one's `id` and `if` (empty when it has none) and its first line."""
    found: list[dict[str, str]] = []
    for line in (WORKFLOWS / file).read_text(encoding="utf-8").splitlines():
        if line.startswith("      - "):
            found.append({"line": line.strip(), "id": "", "if": ""})
        elif found and line.startswith(("        id: ", "        if: ")):
            key, _, value = line.strip().partition(": ")
            found[-1][key] = value
    return found


def test_a_step_that_runs_after_a_failure_still_needs_the_setup() -> None:
    # `!cancelled()` replaces the implicit success(), so such a step also runs after a setup step failed (checkout,
    # setup-node, the pinned Python, Homebrew, npm ci): it must require the workspace step's success (npm ci runs only
    # when every earlier step succeeded) or that of a step which does, as Node tests and Python tests do.
    reusable = sorted(path.name for path in WORKFLOWS.glob("_*.yml"))
    assert "_node-unit.yml" in reusable
    checked = []
    for file in reusable:
        gated = {"workspace"} if file == "_node-unit.yml" else set()
        for step in steps(file):
            if "!cancelled()" not in step["if"]:
                continue
            needs = set(re.findall(r"steps\.([\w-]+)\.outcome == 'success'", step["if"]))
            assert needs & gated, f"{file}: {step['line']} runs without its setup: {step['if']}"
            checked.append((file, step["line"]))
            if step["id"]:
                gated.add(step["id"])
    assert ("_node-unit.yml", "- name: Install the dev group") in checked
