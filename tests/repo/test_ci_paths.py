"""The per-unit CI's path filters (stage 7f, #174): each unit workflow runs exactly when a change reaches its closure.

A unit's closure comes from the manifests: its own directory; the `reads` of its [tool.loomatic] table (package.json:
"loomatic"), the trees and the docs its suites still read in place (each doc a suite reads must be declared); and the
runtime code of every member it depends on, its dev group's workspace members (a Pi package's Python-driven tests: the
root dev group's) and the `uses` CLIs, each with its own `uses` in turn; plus the files its workflow installs from
(.python-version, pyproject.toml, uv.lock; package.json, package-lock.json) and the workflow files themselves, without
a pattern another one covers.
Each unit workflow's `on.pull_request.paths` (read by a narrow reader of the one canonical block form the workflows
use, failing on any other form; no YAML dependency), that closure and the unit's [[expected_jobs]] entry of
.agents/forge.toml (forge-task finish's expected-jobs check) must be equal, and every unit workflow has an entry. The
workflows also run every test of their unit, pr-gate always runs, a change to a doc no unit reads runs no unit, and
no pull request workflow names macOS (nightly.yml runs every unit on Ubuntu and macOS, each job on both).
"""
from __future__ import annotations

import ast
import json
import os
import re
import subprocess
import sys
import tomllib
from dataclasses import dataclass, field
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github/workflows"
PYTHON_FILES = (".python-version", "pyproject.toml", "uv.lock")
NODE_FILES = ("package.json", "package-lock.json")
PYTHON_UNIT, NODE_UNIT = "_python-unit.yml", "_node-unit.yml"


@dataclass
class Unit:
    name: str
    kind: str  # "python" (_python-unit.yml) or "node" (_node-unit.yml)
    directory: str  # repository-relative
    tests: tuple[str, ...]  # the test roots its workflow must run
    deps: list[str] = field(default_factory=list)  # member short names: dev group and uses
    reads: list[str] = field(default_factory=list)


def toml(path: Path) -> dict:
    return tomllib.loads(path.read_text(encoding="utf-8"))


def python_members() -> dict[str, Path]:
    """The workspace members by short name (their directory's name: installer, mux, testkit, ...)."""
    members = toml(ROOT / "pyproject.toml")["tool"]["uv"]["workspace"]["members"]
    found = {path.parent.name: path.parent for pattern in members for path in ROOT.glob(f"{pattern}/pyproject.toml")}
    assert {"installer", "testkit", "mux"} <= set(found), found
    return found


def workspace_dev_deps(project: dict, names: dict[str, str]) -> list[str]:
    """The short names of the workspace members in a pyproject's dev group (its [tool.uv.sources] workspace ones)."""
    sources = project.get("tool", {}).get("uv", {}).get("sources", {})
    dev = project.get("dependency-groups", {}).get("dev", [])
    return [names[name] for name in dev if isinstance(name, str) and sources.get(name, {}).get("workspace")]


def units() -> dict[str, Unit]:
    members = python_members()
    names = {toml(path / "pyproject.toml")["project"]["name"]: short for short, path in members.items()}
    found: dict[str, Unit] = {}
    for short, path in members.items():
        if short == "testkit":  # a kit, run by pr-gate
            continue
        project = toml(path / "pyproject.toml")
        loomatic = project["tool"]["loomatic"]
        relative = path.relative_to(ROOT).as_posix()
        found[short] = Unit(short, "python", relative, (relative,),
                            [*workspace_dev_deps(project, names), *loomatic["uses"]], list(loomatic.get("reads", [])))
    root = toml(ROOT / "pyproject.toml")
    # Missing, the declaration fails test_the_twelve_units_and_sixteen_workflow_files rather than the collection.
    dotfiles = root["tool"].get("loomatic", {}).get("dotfiles", {})
    tests = dotfiles.get("tests", "tests/dotfiles")
    found["dotfiles"] = Unit("dotfiles", "python", tests, (tests,),
                             [*workspace_dev_deps(root, names), *dotfiles.get("uses", [])], list(dotfiles.get("reads", [])))
    for manifest in sorted(ROOT.glob("pi-packages/*/package.json")):
        loomatic = json.loads(manifest.read_text(encoding="utf-8")).get("loomatic", {})
        relative = manifest.parent.relative_to(ROOT).as_posix()
        found[manifest.parent.name] = Unit(manifest.parent.name, "node", relative, (relative,),
                                           list(loomatic.get("uses", [])), list(loomatic.get("reads", [])))
    return found


def pattern(relative: str) -> str:
    """A repository path as a GitHub `paths` pattern: a directory with everything under it, a file as itself."""
    assert (ROOT / relative).exists(), f"a declared path does not exist: {relative}"
    return f"{relative}/**" if (ROOT / relative).is_dir() else relative


def runtime(short: str, members: dict[str, Path], seen: frozenset[str] = frozenset()) -> set[str]:
    """A member's directory and, through its `uses`, those of the CLIs it runs."""
    assert short in members, f"unknown member {short!r}"
    if short in seen:
        return set()
    path = members[short]
    found = {path.relative_to(ROOT).as_posix()}
    for used in toml(path / "pyproject.toml").get("tool", {}).get("loomatic", {}).get("uses", []):
        found |= runtime(used, members, seen | {short})
    return found


def has_python_tests(unit: Unit) -> bool:
    return any((ROOT / unit.directory).rglob("test_*.py"))


def has_node_tests(unit: Unit) -> bool:
    return any(path for path in (ROOT / unit.directory).rglob("test_*.mjs") if "node_modules" not in path.parts)


def closure(unit: Unit) -> list[str]:
    members = python_members()
    paths = {pattern(unit.directory), *(pattern(read) for read in unit.reads)}
    for dep in unit.deps:
        paths |= {pattern(directory) for directory in runtime(dep, members)}
    if unit.kind == "python":
        paths |= {*PYTHON_FILES, f".github/workflows/{PYTHON_UNIT}"}
    else:
        paths |= {*NODE_FILES, f".github/workflows/{NODE_UNIT}"}
        if unit.deps:  # the pinned Python, as python3 for the CLIs it runs
            paths.add(".python-version")
        if has_python_tests(unit):  # and its Python-driven tests, on the locked root dev group (the test kit's plugin)
            paths |= set(PYTHON_FILES)
            for dep in root_dev_deps():
                paths |= {pattern(directory) for directory in runtime(dep, members)}
    paths.add(f".github/workflows/unit-{unit.name}.yml")
    # Without a pattern another already covers (the installer's .github/workflows/** has its own workflow files).
    return sorted(path for path in paths if not any(other != path and other.endswith("/**")
                                                    and path.startswith(other[:-2]) for other in paths))


def root_dev_deps() -> list[str]:
    """The root dev group's workspace members (the engine and the test kit): what `uv sync --locked` installs at the
    root, for the suites without a configuration of their own (tests/dotfiles, a Pi package's Python-driven tests)."""
    members = python_members()
    names = {toml(path / "pyproject.toml")["project"]["name"]: short for short, path in members.items()}
    return workspace_dev_deps(toml(ROOT / "pyproject.toml"), names)


# A unit's in-place doc reads: a Python path join of an upper-case module constant (ROOT, REPO, ...) with a "docs"
# string (a temporary repository's are lower-case names: repo, self.a), or a Node join or resolve from `root`.
NODE_DOC_READ = re.compile(r"""(?:join|resolve)\(\s*root\s*,\s*["'](docs(?:/[^"']*)?)["']""")


def doc_reads(unit: Unit) -> set[str]:
    """The repository docs a unit's code and suites read in place (every .py and .mjs under its directory)."""
    found: set[str] = set()
    directory = ROOT / unit.directory
    for path in directory.rglob("*.py"):
        if "node_modules" in path.parts:
            continue
        for node in ast.walk(ast.parse(path.read_text(encoding="utf-8"), str(path))):
            if (isinstance(node, ast.BinOp) and isinstance(node.op, ast.Div) and isinstance(node.left, ast.Name)
                    and node.left.id.isupper() and isinstance(node.right, ast.Constant)
                    and isinstance(node.right.value, str) and re.match(r"docs(/|$)", node.right.value)):
                found.add(node.right.value.rstrip("/"))
    for path in directory.rglob("*.mjs"):
        if "node_modules" not in path.parts:
            found |= {match.rstrip("/") for match in NODE_DOC_READ.findall(path.read_text(encoding="utf-8"))}
    return found


# The narrow readers: the one canonical form the workflows use, anything else fails.
ITEM = re.compile(r'^      - "([^"\s]+)"$')


def pull_request_paths(text: str, name: str) -> list[str]:
    """The items of `on:` / `  pull_request:` / `    paths:`, each `      - "<pattern>"` on its own line."""
    lines = text.splitlines()
    try:
        start = lines.index("on:")
        request = lines.index("  pull_request:", start)
        header = lines.index("    paths:", request)
    except ValueError:
        raise AssertionError(f"{name}: no `on:` / `  pull_request:` / `    paths:` block in the canonical form") from None
    assert all(line.startswith("    ") for line in lines[request + 1:header]), f"{name}: paths outside pull_request"
    items = []
    for line in lines[header + 1:]:
        if not line.startswith("      ") and not line.lstrip().startswith("#") and line.strip():
            break
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        match = ITEM.match(line)
        assert match, f"{name}: a paths item not in the canonical form `      - \"<pattern>\"`: {line!r}"
        items.append(match.group(1))
    assert items, f"{name}: an empty paths block"
    assert not any(item.startswith("!") for item in items), f"{name}: negations are not part of the closure form"
    return items


@dataclass
class Job:
    id: str
    name: str = ""
    uses: str = ""
    condition: str = ""  # `    if:`
    runs_on: str = ""  # `    runs-on:`
    matrix_os: str = ""  # `    strategy:` / `      matrix:` / `        os:`
    inputs: dict[str, str] = field(default_factory=dict)


def jobs(text: str, name: str) -> list[Job]:
    """The jobs of a workflow: `  <id>:` with its `    name:`, `    uses:`, `    if:`, `    runs-on:`, the
    `        os:` of its matrix and `    with:` / `      <input>: <value>`."""
    lines = text.splitlines()
    assert "jobs:" in lines, f"{name}: no jobs"
    found: list[Job] = []
    within = False
    for line in lines[lines.index("jobs:") + 1:]:
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if match := re.match(r"^  ([\w-]+):$", line):
            found.append(Job(match.group(1)))
            within = False
        elif match := re.match(r"^    (name|uses|if|runs-on): (.+)$", line):
            key = {"if": "condition", "runs-on": "runs_on"}.get(match.group(1), match.group(1))
            setattr(found[-1], key, match.group(2).strip().strip('"'))
            within = False
        elif match := re.match(r"^        os: (.+)$", line):
            found[-1].matrix_os = match.group(1).strip()
        elif line == "    with:":
            within = True
        elif within and (match := re.match(r"^      ([\w-]+): (.+)$", line)):
            found[-1].inputs[match.group(1)] = match.group(2).strip().strip('"')
        elif not line.startswith("     "):
            within = False
    return found


def reusable_job_name(file: str) -> str:
    [job] = jobs((WORKFLOWS / file).read_text(encoding="utf-8"), file)
    return job.name


def workflow_name(text: str) -> str:
    match = re.search(r"^name: (\S+)$", text, re.MULTILINE)
    assert match, "a workflow without a one-word name"
    return match.group(1)


def expected_jobs() -> dict[str, dict]:
    entries = toml(ROOT / ".agents/forge.toml").get("expected_jobs", [])
    table = {entry["workflow"]: entry for entry in entries}
    assert len(table) == len(entries), "a workflow listed twice in [[expected_jobs]]"
    return table


def matches(path: str, patterns: list[str]) -> bool:
    return any(path.startswith(item[:-2]) if item.endswith("/**") else path == item for item in patterns)


UNITS = units()


def test_the_twelve_units_and_sixteen_workflow_files() -> None:
    assert toml(ROOT / "pyproject.toml")["tool"].get("loomatic", {}).get("dotfiles", {}).get("tests") == "tests/dotfiles"
    assert sorted(UNITS) == ["discord", "dotfiles", "engram", "forge", "gpu", "helpers", "installer", "mux",
                             "pi-engram-memory", "pi-gpu", "pi-loomatic-core", "pi-render"]
    files = sorted(path.name for path in WORKFLOWS.iterdir())
    assert files == sorted([PYTHON_UNIT, NODE_UNIT, "pr-gate.yml", "nightly.yml",
                            *(f"unit-{name}.yml" for name in UNITS)])
    assert len(files) == 16


@pytest.mark.parametrize("name", sorted(UNITS))
def test_the_unit_workflow_paths_the_closure_and_the_expected_jobs_are_equal(name: str) -> None:
    unit, file = UNITS[name], f"unit-{name}.yml"
    text = (WORKFLOWS / file).read_text(encoding="utf-8")
    paths = pull_request_paths(text, file)
    assert paths == sorted(paths), f"{file}: paths not sorted"
    assert paths == closure(unit), file
    entry = expected_jobs().get(f".github/workflows/{file}")
    assert entry is not None, f".agents/forge.toml has no [[expected_jobs]] entry for .github/workflows/{file}"
    assert entry["paths"] == paths
    assert workflow_name(text) == f"unit-{name}"
    called = reusable_job_name(PYTHON_UNIT if unit.kind == "python" else NODE_UNIT)
    assert entry["jobs"] == [f"{job.name} / {called}" for job in jobs(text, file)]


def test_every_expected_jobs_entry_is_a_unit_workflow() -> None:
    # forge-task's jobs.py: exactly workflow (the file under .github/workflows/), jobs and paths.
    assert all(set(entry) == {"workflow", "jobs", "paths"} for entry in expected_jobs().values())
    assert sorted(expected_jobs()) == sorted(f".github/workflows/unit-{name}.yml" for name in UNITS)


@pytest.mark.parametrize("name", sorted(UNITS))
def test_the_unit_workflow_runs_every_test_of_its_unit_on_ubuntu_for_ready_pull_requests(name: str) -> None:
    unit, file = UNITS[name], f"unit-{name}.yml"
    text = (WORKFLOWS / file).read_text(encoding="utf-8")
    assert "macos" not in text.lower(), f"{file}: a pull request workflow runs on Ubuntu only"
    assert "    types: [opened, synchronize, reopened, ready_for_review]" in text
    assert "    branches: [main]" in text
    called = jobs(text, file)
    assert called
    for job in called:
        assert job.uses == f"./.github/workflows/{PYTHON_UNIT if unit.kind == 'python' else NODE_UNIT}", job
        guard = "${{ github.event.pull_request.draft == false }}"
        assert job.condition == guard, f"{file} {job.id}: drafts run nothing"
    if unit.kind == "python":
        run = [path for job in called for path in job.inputs["pytest-paths"].split()]
        tests = [path for root in unit.tests for path in (ROOT / root).rglob("test_*.py")]
        assert tests
        missed = [path.relative_to(ROOT).as_posix() for path in tests
                  if not any(path.is_relative_to(ROOT / directory) for directory in run)]
        assert missed == [], f"{file} runs no pytest path over these tests"
    else:
        [job] = called
        assert job.inputs["package"] == unit.directory
        assert (job.inputs.get("node-tests") == "true") == has_node_tests(unit), file
        assert (job.inputs.get("python-tests") == "true") == has_python_tests(unit), file
        assert (job.inputs.get("python") == "true") == bool(unit.deps), file


def test_pr_gate_always_runs_on_ready_pull_requests_into_main() -> None:
    text = (WORKFLOWS / "pr-gate.yml").read_text(encoding="utf-8")
    assert workflow_name(text) == "pr-gate"
    assert "    paths:" not in text and "paths-ignore" not in text, "pr-gate has no path filter"
    assert "macos" not in text.lower()
    [job] = jobs(text, "pr-gate.yml")
    # The job name the main ruleset and .agents/forge.toml's required_checks require.
    assert (job.id, job.name) == ("pr-gate", "pr-gate")
    assert toml(ROOT / ".agents/forge.toml")["required_checks"] == ["pr-gate"]
    for step in ("uv run --locked ruff check", "uv lock --check", "npm ci --dry-run",
                 "uv run --locked pytest tests/repo tests/testkit tests/pi-testkit", "node --test"):
        assert step in text, step


def test_nightly_runs_every_unit_on_ubuntu_and_macos() -> None:
    text = (WORKFLOWS / "nightly.yml").read_text(encoding="utf-8")
    assert "pull_request" not in text
    called = jobs(text, "nightly.yml")
    for job in called:
        assert job.matrix_os == "[ubuntu-latest, macos-latest]", f"{job.id}: nightly runs it on Ubuntu and macOS"
        assert job.uses or job.runs_on == "${{ matrix.os }}", job.id
    python = {path for job in called for path in job.inputs.get("pytest-paths", "").split()}
    node = {job.inputs["package"] for job in called if "package" in job.inputs}
    for unit in UNITS.values():
        if unit.kind == "python":
            for root in unit.tests:
                assert any((ROOT / root).is_relative_to(ROOT / path) or (ROOT / path).is_relative_to(ROOT / root)
                           for path in python), unit.name
        else:
            assert unit.directory in node, unit.name
    assert {"tests/repo", "tests/testkit", "tests/pi-testkit"} <= python and "tests/pi-testkit" in node
    for job in called:
        assert job.uses and job.inputs.get("os") == "${{ matrix.os }}" or job.id in {"verify", "ruff"}, job.id
        if job.inputs.get("package"):  # a Node test that runs python3 gets the pinned one, not macOS's 3.9
            assert spawns_python(job.inputs["package"]) <= (job.inputs.get("python") == "true"), job.id
    assert spawns_python("tests/pi-testkit")
    assert "installer/sync.py verify" in text
    assert "uv run --locked ruff check" in text, "nightly lints as ci.yml's full-gate did"


SPAWNS_PYTHON = re.compile(r"""\b(?:execFileSync|execFile|spawnSync|spawn)\(\s*["']python3["']""")


def spawns_python(package: str) -> bool:
    """Whether a Node package's tests run python3 themselves (test_lane_markers.mjs's parity check)."""
    return any(SPAWNS_PYTHON.search(path.read_text(encoding="utf-8")) for path in (ROOT / package).rglob("test_*.mjs")
               if "node_modules" not in path.parts)


FORGE_CHECK = """
import json, sys, tomllib
from forge.jobs import matcher, matches, parse_expected_jobs
entries = parse_expected_jobs(tomllib.loads(open(".agents/forge.toml", encoding="utf-8").read()))
files = json.loads(sys.stdin.read())
print(json.dumps({e.workflow: [f for f in files if matches(matcher(e.paths), f)] for e in entries}))
"""


def test_forge_task_reads_the_table_and_matches_each_tracked_file_as_the_closures_do() -> None:
    # finish's own parser (tools/forge/lib/forge/jobs.py) accepts the table, and its GitHub `paths` matcher selects,
    # for every tracked file, exactly the units whose closure reaches it (a child interpreter: forge's lib is its own).
    listed = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z"], capture_output=True, check=True).stdout
    files = [name for name in listed.decode().split("\0") if name]
    if not files:
        pytest.skip("not a Git checkout")
    env = os.environ | {"PYTHONPATH": str(ROOT / "tools/forge/lib"), "PYTHONDONTWRITEBYTECODE": "1"}
    result = subprocess.run([sys.executable, "-B", "-c", FORGE_CHECK], cwd=ROOT, env=env, input=json.dumps(files),
                            capture_output=True, text=True, timeout=120, check=False)
    assert result.returncode == 0, result.stdout + result.stderr
    selected = json.loads(result.stdout)
    assert sorted(selected) == sorted(f".github/workflows/unit-{name}.yml" for name in UNITS)
    for name, unit in UNITS.items():
        patterns = closure(unit)
        assert selected[f".github/workflows/unit-{name}.yml"] == [f for f in files if matches(f, patterns)], name


def test_a_docs_only_change_runs_no_unit_workflow_unless_a_unit_reads_the_doc() -> None:
    for path in ("docs/bootstrap.md", "docs/rex.md", "README.md", "AGENTS.md", "CONTRIBUTING.md"):
        assert [name for name, unit in UNITS.items() if matches(path, closure(unit))] == [], path
    for path in ("docs/mux.md", "docs/orchestration.md", "docs/orchestration-coordination.md"):
        assert [name for name, unit in UNITS.items() if matches(path, closure(unit))] == ["mux"], path


@pytest.mark.parametrize("name", sorted(UNITS))
def test_the_docs_a_unit_reads_are_in_its_closure(name: str) -> None:
    # A doc its suites compare (docs/mux.md's capability table, docs/orchestration.md's defaults) is a test input: a
    # change to it alone runs the unit, through the `reads` of its manifest.
    patterns = closure(UNITS[name])
    missing = sorted(path for path in doc_reads(UNITS[name])
                     if not (matches(path, patterns) or f"{path}/**" in patterns))
    assert missing == [], f"{name}: declare these docs in its manifest's reads"


def test_the_doc_read_finder_sees_the_mux_suites_reads() -> None:
    assert doc_reads(UNITS["mux"]) >= {"docs/mux.md", "docs/orchestration.md", "docs/orchestration-coordination.md"}
    assert {name for name, unit in UNITS.items() if doc_reads(unit)} == {"mux"}


def test_the_closures_follow_the_declarations() -> None:
    # A shared kit or the engine reaches every unit that imports it; a used member the units that run it. The installer
    # reads no tree in place (its suites install from a fixture repository, #228): its closure has the members its
    # engine loads (the GPU kits' planner and install spec, mux), and the trees it installs from are pr-gate's (tests/repo).
    for name, unit in UNITS.items():
        if unit.kind == "python" or has_python_tests(unit):
            assert "tests/testkit/**" in closure(unit), name
    assert "tests/testkit/**" in closure(UNITS["pi-gpu"])
    assert "tools/mux/**" in closure(UNITS["forge"]) and "tools/mux/**" in closure(UNITS["pi-gpu"])
    assert "installer/**" in closure(UNITS["mux"]) and "installer/**" not in closure(UNITS["discord"])
    assert UNITS["installer"].reads == []
    assert {"tools/gpu/**", "tools/mux/**"} <= set(closure(UNITS["installer"]))
    assert not {"skills/**", "dotfiles/**", "contracts/**", "tools/**", "pi-packages/**", ".agents/forge.toml",
                ".github/workflows/**"} & set(closure(UNITS["installer"]))
    assert "tools/mux/**" not in closure(UNITS["pi-render"])


@pytest.mark.parametrize("name", sorted(UNITS))
def test_no_closure_pattern_is_covered_by_another(name: str) -> None:
    patterns = closure(UNITS[name])
    assert [path for path in patterns if matches(path.removesuffix("/**"), [other for other in patterns
                                                                            if other != path])] == [], name


@pytest.mark.parametrize("text, problem", [
    ('on:\n  pull_request:\n    paths: ["a/**"]\njobs:\n', "no `on:`"),
    ('on:\n  pull_request:\n    paths:\n      - a/**\njobs:\n', "canonical form"),
    ('on:\n  pull_request:\n    paths:\n      - "a/**"\n      - "!b/**"\njobs:\n', "negations"),
    ('on:\n  pull_request:\n    branches: [main]\njobs:\n', "no `on:`"),
])
def test_the_paths_reader_fails_on_any_other_form(text: str, problem: str) -> None:
    with pytest.raises(AssertionError, match=re.escape(problem)):
        pull_request_paths(text, "x.yml")
