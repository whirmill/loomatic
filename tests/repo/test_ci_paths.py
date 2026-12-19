"""The per-unit CI's path filters (stage 7f, #174): each unit workflow runs exactly when a change reaches its closure.

A unit's closure comes from the manifests: its own directory; the `reads` of its [tool.loomatic] table (package.json:
"loomatic"), the trees and the docs its suites still read in place (each doc a suite reads must be declared); and the
runtime code of every member it depends on, its dev group's workspace members (a Pi package's Python-driven tests: the
root dev group's) and the `uses` CLIs, each with its own `uses` in turn; plus the files its workflow installs from
(.python-version, pyproject.toml, uv.lock; package.json, package-lock.json) and the workflow files themselves, without
a pattern another one covers. A Go unit (the Go port, #303: its kind switches from python to go in one pull request)
declares its `uses` and `reads` in tools/<unit>/unit.toml; its closure has the Go module's files (go.mod, go.sum,
the shared packages internal/, the Go test kit tests/gokit) and _go-unit.yml in place of the Python ones; a Python or
Node unit whose `uses` reach a Go unit (it runs the Go command) gets go.mod, go.sum and internal/ in its closure and
the `go` input of its workflow's jobs (the pinned Go and the modules). nightly.yml runs each Go unit on Ubuntu in a
job of its own and every Go unit on macOS in one go-units-macos job, whose timeout is the sum of its units'
(_go-unit.yml's default each), and the shared packages, the Go test kit and the Go repository tests (tests/repo,
tests/dotfiles, tests/pi-testkit, #312) on both in go-core, as pr-gate's Go step runs them.
Each unit workflow's `on.pull_request.paths` (read by a narrow reader of the one canonical block form the workflows
use, failing on any other form; no YAML dependency), that closure and the unit's [[expected_jobs]] entry of
.agents/forge.toml (forge-task finish's expected-jobs check) must be equal, and every unit workflow has an entry. The
workflows also run every test of their unit, pr-gate always runs, a change to a doc no unit reads runs no unit, and
no pull request workflow names macOS. A Go unit's workflow may shard it by Go package (loomux: its lane package in
loomux-lane, every other in loomux-tools, #310; the former mux-lane-a and mux-lane-b of stage 17, #240): together its
jobs run every package of the unit, each in one job, and nightly.yml runs the same shards (go-<job>) beside a -race job
of the lane package. nightly.yml runs every unit on Ubuntu (one job per unit, each shard its own) and on macOS (verify
as its own job, the small Python units in one job, one pytest invocation per unit, and the Node packages in one job,
each timeout the sum of its parts'); ruff on Ubuntu only.
"""
from __future__ import annotations

import ast
import json
import re
import tomllib
from dataclasses import dataclass, field
from pathlib import Path
from unittest import mock

import pytest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github/workflows"
PYTHON_FILES = (".python-version", "pyproject.toml", "uv.lock")
NODE_FILES = ("package.json", "package-lock.json")
GO_FILES = ("go.mod", "go.sum", "internal", "tests/gokit")  # the module, its shared packages, the kit
# What a Python or Node unit running a Go unit's command builds it from: the module and its shared packages.
GO_BUILD_FILES = ("go.mod", "go.sum", "internal")
# nightly's job for the shared packages, the Go test kit and the Go repository tests (#312), on Ubuntu and macOS.
GO_CORE_JOB, GO_CORE_PACKAGES = "go-core", ["./internal/...", "./tests/gokit/...", "./tests/repo/...",
                                            "./tests/dotfiles/...", "./tests/pi-testkit/..."]
PYTHON_UNIT, NODE_UNIT, GO_UNIT = "_python-unit.yml", "_node-unit.yml", "_go-unit.yml"
REUSABLE = {"python": PYTHON_UNIT, "node": NODE_UNIT, "go": GO_UNIT}
GO_UNIT_FILE = "unit.toml"  # tools/<unit>/unit.toml: a Go unit's `uses` and `reads`


@dataclass
class Unit:
    name: str
    kind: str  # "python" (_python-unit.yml), "node" (_node-unit.yml) or "go" (_go-unit.yml)
    directory: str  # repository-relative
    tests: tuple[str, ...]  # the test roots its workflow must run
    deps: list[str] = field(default_factory=list)  # member short names: dev group and uses
    reads: list[str] = field(default_factory=list)


def toml(path: Path) -> dict:
    return tomllib.loads(path.read_text(encoding="utf-8"))


def python_members(root: Path = ROOT) -> dict[str, Path]:
    """The workspace members by short name (their directory's name: installer, mux, testkit, ...)."""
    members = toml(root / "pyproject.toml")["tool"]["uv"]["workspace"]["members"]
    found = {path.parent.name: path.parent for pattern in members for path in root.glob(f"{pattern}/pyproject.toml")}
    if root == ROOT:
        assert {"testkit"} <= set(found), found
    return found


def go_units(root: Path = ROOT) -> dict[str, Path]:
    """The Go units by short name: each tools/<unit> directory with a unit.toml."""
    return {path.parent.name: path.parent for path in sorted(root.glob(f"tools/*/{GO_UNIT_FILE}"))}


def members(root: Path = ROOT) -> dict[str, Path]:
    """Every member a unit may use, by short name: the Python workspace members and the Go units. A unit is one kind
    at a time: its directory has a pyproject.toml workspace member or a unit.toml, never both."""
    python, go = python_members(root), go_units(root)
    both = sorted(set(python) & set(go))
    assert both == [], f"a unit is either a Python workspace member or a Go unit (unit.toml), not both: {both}"
    return {**python, **go}


def declaration(path: Path) -> dict:
    """A member's [tool.loomatic] table (pyproject.toml) or its unit.toml (a Go unit)."""
    if (path / GO_UNIT_FILE).is_file():
        return toml(path / GO_UNIT_FILE)
    return toml(path / "pyproject.toml").get("tool", {}).get("loomatic", {})


def workspace_dev_deps(project: dict, names: dict[str, str]) -> list[str]:
    """The short names of the workspace members in a pyproject's dev group (its [tool.uv.sources] workspace ones)."""
    sources = project.get("tool", {}).get("uv", {}).get("sources", {})
    dev = project.get("dependency-groups", {}).get("dev", [])
    return [names[name] for name in dev if isinstance(name, str) and sources.get(name, {}).get("workspace")]


def units(base: Path = ROOT) -> dict[str, Unit]:
    python = python_members(base)
    members(base)  # one kind per unit
    names = {toml(path / "pyproject.toml")["project"]["name"]: short for short, path in python.items()}
    found: dict[str, Unit] = {}
    for short, path in python.items():
        if short == "testkit":  # a kit, run by pr-gate
            continue
        project = toml(path / "pyproject.toml")
        loomatic = project["tool"]["loomatic"]
        relative = path.relative_to(base).as_posix()
        found[short] = Unit(short, "python", relative, (relative,),
                            [*workspace_dev_deps(project, names), *loomatic["uses"]], list(loomatic.get("reads", [])))
    for short, path in go_units(base).items():
        declared = toml(path / GO_UNIT_FILE)
        assert set(declared) <= {"uses", "reads"}, f"{path / GO_UNIT_FILE}: only uses and reads"
        relative = path.relative_to(base).as_posix()
        found[short] = Unit(short, "go", relative, (relative,), list(declared.get("uses", [])),
                            list(declared.get("reads", [])))
    root = toml(base / "pyproject.toml")
    # Missing, the declaration fails test_the_twelve_units_and_eighteen_workflow_files rather than the collection.
    dotfiles = root["tool"].get("loomatic", {}).get("dotfiles", {})
    tests = dotfiles.get("tests", "tests/dotfiles")
    found["dotfiles"] = Unit("dotfiles", "python", tests, (tests,),
                             [*workspace_dev_deps(root, names), *dotfiles.get("uses", [])], list(dotfiles.get("reads", [])))
    for manifest in sorted(base.glob("pi-packages/*/package.json")):
        loomatic = json.loads(manifest.read_text(encoding="utf-8")).get("loomatic", {})
        relative = manifest.parent.relative_to(base).as_posix()
        found[manifest.parent.name] = Unit(manifest.parent.name, "node", relative, (relative,),
                                           list(loomatic.get("uses", [])), list(loomatic.get("reads", [])))
    return found


def pattern(relative: str, root: Path = ROOT) -> str:
    """A repository path as a GitHub `paths` pattern: a directory with everything under it, a file as itself."""
    assert (root / relative).exists(), f"a declared path does not exist: {relative}"
    return f"{relative}/**" if (root / relative).is_dir() else relative


def runtime(short: str, found_members: dict[str, Path], seen: frozenset[str] = frozenset(),
            root: Path = ROOT) -> set[str]:
    """A member's directory and, through its `uses`, those of the CLIs it runs (a Python member's or a Go unit's)."""
    assert short in found_members, f"unknown member {short!r}"
    if short in seen:
        return set()
    path = found_members[short]
    found = {path.relative_to(root).as_posix()}
    for used in declaration(path).get("uses", []):
        found |= runtime(used, found_members, seen | {short}, root)
    return found


def reaches_go(unit: Unit, root: Path = ROOT) -> bool:
    """Whether a unit's `uses` (and their own, in turn) reach a Go unit: it runs a Go command."""
    found_members, go = members(root), {path.relative_to(root).as_posix() for path in go_units(root).values()}
    return any(runtime(dep, found_members, root=root) & go for dep in unit.deps)


def reaches_python(unit: Unit, root: Path = ROOT) -> bool:
    """Whether a unit's `uses` (and their own, in turn) reach a Python member: it runs a Python CLI."""
    found_members = members(root)
    python = {path.relative_to(root).as_posix() for path in python_members(root).values()}
    return any(runtime(dep, found_members, root=root) & python for dep in unit.deps)


def go_input_problems(unit: Unit, called: list[Job], root: Path = ROOT) -> list[str]:
    """A Python or Node unit whose `uses` reach a Go unit: every job of its workflow sets the `go` input (the pinned
    Go and the modules go.sum pins, for the Go commands its suites run)."""
    if unit.kind == "go" or not reaches_go(unit, root):
        return []
    return [f"{unit.name} {job.id}: its uses reach a Go unit, so it needs `go: true`" for job in called
            if job.inputs.get("go") != "true"]


def has_python_tests(unit: Unit) -> bool:
    return any((ROOT / unit.directory).rglob("test_*.py"))


def has_node_tests(unit: Unit) -> bool:
    return any(path for path in (ROOT / unit.directory).rglob("test_*.mjs") if "node_modules" not in path.parts)


def closure(unit: Unit, root: Path = ROOT) -> list[str]:
    found_members = members(root)
    paths = {pattern(unit.directory, root), *(pattern(read, root) for read in unit.reads)}
    for dep in unit.deps:
        paths |= {pattern(directory, root) for directory in runtime(dep, found_members, root=root)}
    if unit.kind != "go" and reaches_go(unit, root):  # the Go command it runs is built from the module
        paths |= {pattern(item, root) for item in GO_BUILD_FILES}
    if unit.kind == "python":
        paths |= {*PYTHON_FILES, f".github/workflows/{PYTHON_UNIT}"}
    elif unit.kind == "go":
        paths |= {*(pattern(item, root) for item in GO_FILES), f".github/workflows/{GO_UNIT}"}
    else:
        paths |= {*NODE_FILES, f".github/workflows/{NODE_UNIT}"}
        if reaches_python(unit, root):  # the pinned Python, as python3 for the CLIs it runs
            paths.add(".python-version")
        if has_python_tests(unit):  # and its Python-driven tests, on the locked root dev group (the test kit's plugin)
            paths |= set(PYTHON_FILES)
            for dep in root_dev_deps():
                paths |= {pattern(directory, root) for directory in runtime(dep, found_members, root=root)}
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
# A Go suite's: tests/gokit's RepoPath(t, "docs/...") (the one helper for a repository path), a Join (filepath's or
# path's) of the repository root (a name ending in root/Root, or an upper-case constant, as the Python rule) with a
# "docs" string, or a ReadFile of one; a temporary repository's (repo, dir) is not.
GO_DOC_READ = re.compile(r'(?:RepoPath\(\s*\w+\s*,\s*|Join\(\s*(?:\w*[Rr]oot|[A-Z][A-Z0-9_]*)\s*,\s*|ReadFile\(\s*)'
                         r'"(docs(?:/[^"]*)?)"')


def doc_reads(unit: Unit) -> set[str]:
    """The repository docs a unit's code and suites read in place (every .py, .mjs and .go under its directory)."""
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
    for path in directory.rglob("*.go"):
        found |= {match.rstrip("/") for match in GO_DOC_READ.findall(path.read_text(encoding="utf-8"))}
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
    `        os:` of its matrix and `    with:` / `      <input>: <value>`, a value on its line or a block scalar
    (`>-` folded: its lines joined by spaces, as GitHub does; `|` literal: by newlines) on the more indented lines."""
    lines = text.splitlines()
    assert "jobs:" in lines, f"{name}: no jobs"
    found: list[Job] = []
    within = False
    rest = iter(lines[lines.index("jobs:") + 1:])
    pending: str | None = None
    while (line := pending if pending is not None else next(rest, None)) is not None:
        pending = None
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
            value = match.group(2).strip()
            if value in (">-", "|"):
                block: list[str] = []
                while (pending := next(rest, None)) is not None and (pending.startswith("        ") or not pending.strip()):
                    block.append(pending.strip())
                value = (" " if value == ">-" else "\n").join(item for item in block if item)
            found[-1].inputs[match.group(1)] = value.strip('"')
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


def test_the_twelve_units_and_eighteen_workflow_files() -> None:
    assert toml(ROOT / "pyproject.toml")["tool"].get("loomatic", {}).get("dotfiles", {}).get("tests") == "tests/dotfiles"
    assert sorted(UNITS) == ["discord", "dotfiles", "engram", "forge", "gpu", "helpers", "installer", "loomux",
                             "pi-engram-memory", "pi-gpu", "pi-loomatic-core", "pi-render"]
    files = sorted(path.name for path in WORKFLOWS.iterdir())
    assert files == sorted([PYTHON_UNIT, NODE_UNIT, GO_UNIT, "pr-gate.yml", "nightly.yml", "nightly-rerun.yml",
                            *(f"unit-{name}.yml" for name in UNITS)])
    assert len(files) == 18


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
    called = reusable_job_name(REUSABLE[unit.kind])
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
        assert job.uses == f"./.github/workflows/{REUSABLE[unit.kind]}", job
        guard = "${{ github.event.pull_request.draft == false }}"
        assert job.condition == guard, f"{file} {job.id}: drafts run nothing"
    assert go_input_problems(unit, called) == [], file
    if unit.kind == "python":
        run = [path for job in called for path in job.inputs["pytest-paths"].split()]
        tests = [path for root in unit.tests for path in (ROOT / root).rglob("test_*.py")]
        assert tests
        missed = [path.relative_to(ROOT).as_posix() for path in tests
                  if not any(path.is_relative_to(ROOT / directory) for directory in run)]
        assert missed == [], f"{file} runs no pytest path over these tests"
    elif unit.kind == "go":
        shards = [job.inputs["packages"].split() for job in called]
        assert go_packages_missed(unit, [item for shard in shards for item in shard]) == [], \
            f"{file} runs no package pattern over these"
        assert go_packages_twice(unit, shards) == [], f"{file}: these packages run in two of its jobs"
    else:
        [job] = called
        assert job.inputs["package"] == unit.directory
        assert (job.inputs.get("node-tests") == "true") == has_node_tests(unit), file
        assert (job.inputs.get("python-tests") == "true") == has_python_tests(unit), file
        assert (job.inputs.get("python") == "true") == reaches_python(unit), file


def go_packages_missed(unit: Unit, packages: list[str], root: Path = ROOT) -> list[str]:
    """The Go packages of a unit (its directories holding .go files) that none of the patterns (./dir/... or ./dir)
    reaches, and any pattern outside the unit (its workflow runs its own packages)."""
    directories = sorted({path.parent for path in (root / unit.directory).rglob("*.go")
                          if "testdata" not in path.relative_to(root).parts})
    assert directories, f"{unit.name}: a Go unit without Go files"
    outside = [item for item in packages
               if not (root / item.removesuffix("/...")).resolve().is_relative_to((root / unit.directory).resolve())]
    covered = [(root / item.removesuffix("/..."), item.endswith("/...")) for item in packages]
    missed = [directory.relative_to(root).as_posix() for directory in directories
              if not any(directory == base or (recursive and directory.is_relative_to(base)) for base, recursive in covered)]
    return outside + missed


def go_packages_twice(unit: Unit, shards: list[list[str]], root: Path = ROOT) -> list[str]:
    """The Go packages of a unit that more than one shard (a job's package patterns) reaches."""
    directories = sorted({path.parent for path in (root / unit.directory).rglob("*.go")
                          if "testdata" not in path.relative_to(root).parts})

    def reaches(shard: list[str], directory: Path) -> bool:
        return any(directory == root / item.removesuffix("/...")
                   or (item.endswith("/...") and directory.is_relative_to(root / item.removesuffix("/...")))
                   for item in shard)

    return [directory.relative_to(root).as_posix() for directory in directories
            if sum(reaches(shard, directory) for shard in shards) > 1]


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
                 "uv run --locked pytest tests/repo tests/testkit tests/pi-testkit", "node --test",
                 # The Go step: the modules go.sum pins downloaded and verified, then the whole module.
                 "GOTOOLCHAIN: local", "GOFLAGS: -mod=readonly", 'GOWORK: "off"', 'CGO_ENABLED: "0"',
                 "go mod download", "go mod verify",
                 "gofmt -l", "go build ./...", "go vet ./...", f"go test -count=1 {' '.join(GO_CORE_PACKAGES)}",
                 "sudo apt-get install -y -q zsh"):
        assert step in text, step
    # The modules are not vendored (#304): nothing writes vendor/.
    steps = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))
    assert "go mod vendor" not in steps and "-mod=vendor" not in steps


def test_loomux_runs_sharded_by_go_package_the_same_in_nightly_with_a_race_job() -> None:
    # The lane package, the largest suite (the former mux-lane-a and mux-lane-b, stage 17, #240), runs in loomux-lane
    # and every other package in loomux-tools, listed one by one (a pattern ./tools/loomux/... there would run the lane
    # package twice; a new package must be added to it: the per-unit test above fails until it is). nightly.yml runs the
    # same shards, with the same go test timeout, and the lane package under the race detector with a longer one.
    called = jobs((WORKFLOWS / "unit-loomux.yml").read_text(encoding="utf-8"), "unit-loomux.yml")
    shards = {job.id: job.inputs["packages"].split() for job in called}
    assert sorted(shards) == ["loomux-lane", "loomux-tools"]
    assert shards["loomux-lane"] == ["./tools/loomux/internal/lane"]
    assert not [item for item in shards["loomux-tools"] if item.endswith("/...")], "loomux-tools lists its packages"
    nightly = {job.id: job for job in jobs((WORKFLOWS / "nightly.yml").read_text(encoding="utf-8"), "nightly.yml")}
    for job in called:
        twin = nightly.get(f"go-{job.id}")
        assert twin is not None and twin.inputs["packages"].split() == shards[job.id], f"nightly.yml: go-{job.id}"
        assert twin.inputs.get("test-timeout") == job.inputs.get("test-timeout"), f"nightly.yml: go-{job.id}"
    race = nightly["go-loomux-lane-race"]
    assert race.inputs["packages"].split() == shards["loomux-lane"] and race.inputs.get("race") == "true"
    assert job_oses(race) == ["ubuntu-latest"]
    assert int(race.inputs["timeout-minutes"]) > reusable_timeout(GO_UNIT)
    minutes = {job.id: int(job.inputs["test-timeout"].removesuffix("m")) for job in (race, nightly["go-loomux-lane"])}
    assert minutes["go-loomux-lane-race"] > minutes["go-loomux-lane"]
    assert minutes["go-loomux-lane-race"] < int(race.inputs["timeout-minutes"]), "go test's timeout, before the job's"
    text = (WORKFLOWS / GO_UNIT).read_text(encoding="utf-8")
    assert 'CGO_ENABLED=1 go test -race -count=1 -timeout "$TEST_TIMEOUT"' in text, "-race needs cgo on Linux"


def job_oses(job: Job) -> list[str]:
    """The runners a job runs on: its matrix's or its one `os` input or `runs-on`."""
    if job.matrix_os:
        assert job.inputs.get("os") == "${{ matrix.os }}" or job.runs_on == "${{ matrix.os }}", job.id
        return [item.strip() for item in job.matrix_os.strip("[]").split(",")]
    return [job.inputs.get("os") or job.runs_on]


def reusable_timeout(file: str) -> int:
    match = re.search(r"^      timeout-minutes:\n(?:        .+\n)*?        default: (\d+)$",
                      (WORKFLOWS / file).read_text(encoding="utf-8"), re.MULTILINE)
    assert match, f"{file}: no timeout-minutes input with a default"
    return int(match.group(1))


def node_checks(job: Job) -> dict[str, set[str]]:
    """A Node job's packages, each with the checks it runs: its line's words and the job-wide flags."""
    wide = {flag for flag in ("node-tests", "python-tests") if job.inputs.get(flag) == "true"}
    found: dict[str, set[str]] = {}
    for line in job.inputs["package"].splitlines():
        package, *words = line.split()
        assert set(words) <= {"node-tests", "python-tests"}, (job.id, line)
        found[package] = wide | set(words)
    return found


def test_nightly_runs_every_unit_on_ubuntu_one_job_each_and_on_macos_in_six_jobs() -> None:
    text = (WORKFLOWS / "nightly.yml").read_text(encoding="utf-8")
    assert "pull_request" not in text
    called = jobs(text, "nightly.yml")
    on: dict[str, list[Job]] = {"ubuntu-latest": [], "macos-latest": []}
    for job in called:
        assert job.uses or job.runs_on == "${{ matrix.os }}", job.id
        for runner in job_oses(job):
            on[runner].append(job)
    # macOS runners are scarce (stage 17, #240): verify as its own job, the rest in two (and the Go units' jobs, the Go
    # port's, #303); no ruff.
    go_units = {name: unit for name, unit in UNITS.items() if unit.kind == "go"}
    assert sorted(job.id for job in on["macos-latest"]) == sorted(
        ["verify", "python-units-macos", "node-units-macos", GO_CORE_JOB,
         *(["go-units-macos"] if go_units else [])])
    assert go_jobs_follow_the_design(go_units, on) == []
    assert [job.id for job in called if job.id == "ruff"] == ["ruff"] and job_oses(
        next(job for job in called if job.id == "ruff")) == ["ubuntu-latest"]
    roots = {name: unit.tests for name, unit in UNITS.items() if unit.kind == "python"}

    def units_of(paths: list[str]) -> set[str]:
        return {name for name, tests in roots.items() for root in tests for path in paths
                if (ROOT / root).is_relative_to(ROOT / path) or (ROOT / path).is_relative_to(ROOT / root)}

    for runner, runs in on.items():
        invocations = [line.split() for job in runs for line in job.inputs.get("pytest-paths", "").splitlines()]
        # Each invocation is one unit's (its own configuration) or the repository suites' (the root's).
        assert all(len(units_of(paths)) <= 1 for paths in invocations), runner
        for name in roots:
            assert any(units_of(paths) == {name} for paths in invocations), (runner, name)
        assert ["tests/repo", "tests/testkit", "tests/pi-testkit"] in invocations, runner
        packages = {package for job in runs if "package" in job.inputs for package in node_checks(job)}
        assert {unit.directory for unit in UNITS.values() if unit.kind == "node"} | {"tests/pi-testkit"} <= packages
        for job in runs:
            if job.inputs.get("package"):  # a Node test that runs python3 gets the pinned one, not macOS's 3.9
                assert any(spawns_python(package) for package in node_checks(job)) <= (
                    job.inputs.get("python") == "true"), job.id
    assert spawns_python("tests/pi-testkit")
    # Ubuntu: one job per unit, as the pull request workflows run them (each shard its own).
    for job in on["ubuntu-latest"]:
        if "pytest-paths" in job.inputs:
            assert "\n" not in job.inputs["pytest-paths"] and len(units_of(job.inputs["pytest-paths"].split())) <= 1
        if "package" in job.inputs:
            assert len(node_checks(job)) == 1, job.id
    # macOS: the same checks per package as its Ubuntu job, and the job's timeout the sum of its parts'.
    ubuntu_checks = {package: checks for job in on["ubuntu-latest"] if "package" in job.inputs
                     for package, checks in node_checks(job).items()}
    [python_group] = [job for job in on["macos-latest"] if job.id == "python-units-macos"]
    [node_group] = [job for job in on["macos-latest"] if job.id == "node-units-macos"]
    assert node_checks(node_group) == ubuntu_checks
    assert any(job.inputs.get("python") == "true" for job in on["ubuntu-latest"] if "package" in job.inputs) <= (
        node_group.inputs.get("python") == "true")
    lines = python_group.inputs["pytest-paths"].splitlines()
    assert int(python_group.inputs["timeout-minutes"]) == len(lines) * reusable_timeout(PYTHON_UNIT)
    assert int(node_group.inputs["timeout-minutes"]) == len(node_checks(node_group)) * reusable_timeout(NODE_UNIT)
    assert python_group.inputs.get("zsh") == "true"
    steps = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))  # not the comments
    assert "installer/sync verify" in steps and "sync.py" not in steps
    assert "uv run --locked ruff check" in steps, "nightly lints as ci.yml's full-gate did"


def go_jobs_follow_the_design(go_units: dict[str, Unit], on: dict[str, list[Job]], root: Path = ROOT) -> list[str]:
    """What breaks nightly's Go design: on Ubuntu the _go-unit.yml jobs of each Go unit (id go-<unit>, or go-<unit>-<shard>
    for a sharded one) run exactly its packages, each in one job, beside its -race jobs (race: true, inside the unit);
    on macOS one go-units-macos job running every Go unit's packages, its timeout the sum of its units' (_go-unit.yml's
    default each); on both, the go-core job running the shared packages and the Go test kit (GO_CORE_PACKAGES); no
    other job calling _go-unit.yml."""
    problems: list[str] = []
    called = f"./.github/workflows/{GO_UNIT}"
    for runner in ("ubuntu-latest", "macos-latest"):
        core = [job for job in on[runner] if job.id == GO_CORE_JOB and job.uses == called]
        if [job.inputs.get("packages", "").split() for job in core] != [GO_CORE_PACKAGES]:
            problems.append(f"{GO_CORE_JOB}: one job on {runner} running {' '.join(GO_CORE_PACKAGES)}")
    macos = {job.id: job for job in on["macos-latest"] if job.uses == called and job.id != GO_CORE_JOB}
    owned: dict[str, list[Job]] = {name: [] for name in go_units}
    for job in on["ubuntu-latest"]:
        if job.uses != called or job.id == GO_CORE_JOB:
            continue
        names = [name for name in go_units if job.id == f"go-{name}" or job.id.startswith(f"go-{name}-")]
        if len(names) != 1:
            problems.append(f"Ubuntu: {job.id} is no go-<unit> job")
            continue
        owned[names[0]].append(job)
    for name, unit in go_units.items():
        plain = [job.inputs.get("packages", "").split() for job in owned[name] if job.inputs.get("race") != "true"]
        race = [job.inputs.get("packages", "").split() for job in owned[name] if job.inputs.get("race") == "true"]
        if not plain:
            problems.append(f"Ubuntu: no go-{name} job")
        elif go_packages_missed(unit, [item for shard in plain for item in shard], root) or go_packages_twice(
                unit, plain, root):
            problems.append(f"go-{name}: its packages are not exactly the unit's")
        for shard in race:
            if not shard or [item for item in shard if not (root / item.removesuffix("/...")).resolve().is_relative_to(
                    (root / unit.directory).resolve())]:
                problems.append(f"go-{name}: a -race job runs packages outside the unit")
    if sorted(macos) != (["go-units-macos"] if go_units else []):
        problems.append(f"macOS: every Go unit in one go-units-macos job, not {sorted(macos)}")
    elif go_units:
        group = macos["go-units-macos"]
        patterns = group.inputs.get("packages", "").split()
        for name, unit in go_units.items():
            inside = [item for item in patterns if (root / item.removesuffix("/...")).resolve().is_relative_to(
                (root / unit.directory).resolve())]
            if not inside or go_packages_missed(unit, inside, root):
                problems.append(f"go-units-macos: {name}'s packages are not all run")
        if int(group.inputs.get("timeout-minutes", 0)) != len(go_units) * reusable_timeout(GO_UNIT):
            problems.append("go-units-macos: its timeout is not the sum of its units'")
    return problems


def test_nightly_sets_up_what_each_unit_workflow_sets_up() -> None:
    # nightly runs each unit's suites as its pull request workflow does (#310): the pinned Go and its modules (`go`)
    # wherever that workflow's job has them, for a Python or Node unit's Ubuntu twin (the job running the same
    # pytest-paths or package); the pinned Node (`node`) wherever a Go unit's shard has it, for its go-<shard> twin and
    # macOS's go-units job.
    nightly = jobs((WORKFLOWS / "nightly.yml").read_text(encoding="utf-8"), "nightly.yml")
    ubuntu = [job for job in nightly if "ubuntu-latest" in job_oses(job)]
    for name, unit in UNITS.items():
        for job in jobs((WORKFLOWS / f"unit-{name}.yml").read_text(encoding="utf-8"), f"unit-{name}.yml"):
            if unit.kind == "go":
                twin = next(other for other in nightly if other.id == f"go-{job.id}")
                assert twin.inputs.get("node") == job.inputs.get("node"), f"nightly.yml go-{job.id}: node"
                if job.inputs.get("node") == "true":
                    macos = next(other for other in nightly if other.id == "go-units-macos")
                    assert macos.inputs.get("node") == "true", f"nightly.yml go-units-macos: node ({name})"
                continue
            key = "pytest-paths" if unit.kind == "python" else "package"
            twins = [other for other in ubuntu if other.inputs.get(key) == job.inputs[key]]
            assert twins, f"nightly.yml: no Ubuntu job runs {job.inputs[key]!r}"
            for twin in twins:
                assert twin.inputs.get("go") == job.inputs.get("go"), f"nightly.yml {twin.id}: go as unit-{name}.yml"


def test_the_nightly_go_design_on_a_synthetic_unit(tmp_path: Path) -> None:
    # The rule every Go unit follows (discord the first, #305), checked on the synthetic two.
    root = synthetic_repo(tmp_path)
    found = units(root)
    go_units = {name: unit for name, unit in found.items() if unit.kind == "go"}
    timeout = reusable_timeout(GO_UNIT)

    def job(job_id: str, packages: str, minutes: int | None = None, os: str = "ubuntu-latest") -> Job:
        inputs = {"packages": packages, "os": os, **({"timeout-minutes": str(minutes)} if minutes else {})}
        return Job(job_id, uses=f"./.github/workflows/{GO_UNIT}", inputs=inputs)

    core = " ".join(GO_CORE_PACKAGES)
    ubuntu = [job("go-demo", "./tools/demo/..."), job("go-other", "./tools/other/..."), job(GO_CORE_JOB, core)]
    macos = [job("go-units-macos", "./tools/demo/... ./tools/other/...", 2 * timeout, "macos-latest"),
             job(GO_CORE_JOB, core, os="macos-latest")]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": ubuntu, "macos-latest": macos}, root) == []
    short = [job("go-units-macos", "./tools/demo/... ./tools/other/...", timeout, "macos-latest"), macos[1]]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": ubuntu, "macos-latest": short}, root) == [
        "go-units-macos: its timeout is not the sum of its units'"]
    partial = [job("go-units-macos", "./tools/demo/...", 2 * timeout, "macos-latest"), macos[1]]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": ubuntu, "macos-latest": partial}, root) == [
        "go-units-macos: other's packages are not all run"]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": [ubuntu[0], ubuntu[2]], "macos-latest": macos},
                                     root) == ["Ubuntu: no go-other job"]
    # A sharded unit: its shards together run its packages, each once, beside a -race job of one package.
    (root / "tools/demo/internal/extra").mkdir(parents=True)
    (root / "tools/demo/internal/extra/extra.go").write_text("package extra\n", encoding="utf-8")
    shards = [job("go-demo-core", "./tools/demo/internal/core"),
              job("go-demo-rest", "./tools/demo/cmd/demo ./tools/demo/internal/extra")]
    race = job("go-demo-core-race", "./tools/demo/internal/core")
    race.inputs["race"] = "true"
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": [*shards, race, *ubuntu[1:]],
                                                "macos-latest": macos}, root) == []
    twice = [shards[0], job("go-demo-rest", "./tools/demo/...")]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": [*twice, *ubuntu[1:]], "macos-latest": macos},
                                     root) == ["go-demo: its packages are not exactly the unit's"]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": [shards[0], *ubuntu[1:]], "macos-latest": macos},
                                     root) == ["go-demo: its packages are not exactly the unit's"]
    outside = job("go-demo-race", "./tools/other/...")
    outside.inputs["race"] = "true"
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": [*shards, outside, *ubuntu[1:]],
                                                "macos-latest": macos}, root) == [
        "go-demo: a -race job runs packages outside the unit"]


def test_nightly_runs_the_shared_go_packages_and_the_test_kit_on_ubuntu_and_macos(tmp_path: Path) -> None:
    # pr-gate runs internal/ and tests/gokit on Ubuntu only: nightly's go-core runs them on both, with or without Go
    # units (the repository's, and the synthetic two).
    text = (WORKFLOWS / "nightly.yml").read_text(encoding="utf-8")
    on: dict[str, list[Job]] = {"ubuntu-latest": [], "macos-latest": []}
    for job in jobs(text, "nightly.yml"):
        for runner in job_oses(job):
            on[runner].append(job)
    assert [job.inputs["packages"].split() for job in on["macos-latest"] if job.id == GO_CORE_JOB] == [GO_CORE_PACKAGES]
    assert go_jobs_follow_the_design({name: unit for name, unit in UNITS.items() if unit.kind == "go"}, on) == []
    root = synthetic_repo(tmp_path)
    go_units = {name: unit for name, unit in units(root).items() if unit.kind == "go"}
    called = f"./.github/workflows/{GO_UNIT}"
    timeout = reusable_timeout(GO_UNIT)
    ubuntu = [Job("go-demo", uses=called, inputs={"packages": "./tools/demo/..."}),
              Job("go-other", uses=called, inputs={"packages": "./tools/other/..."})]
    macos = [Job("go-units-macos", uses=called, inputs={"packages": "./tools/demo/... ./tools/other/...",
                                                        "timeout-minutes": str(2 * timeout)})]
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": ubuntu, "macos-latest": macos}, root) == [
        f"go-core: one job on ubuntu-latest running {' '.join(GO_CORE_PACKAGES)}",
        f"go-core: one job on macos-latest running {' '.join(GO_CORE_PACKAGES)}"]
    partial = Job(GO_CORE_JOB, uses=called, inputs={"packages": "./internal/..."})
    assert go_jobs_follow_the_design(go_units, {"ubuntu-latest": [*ubuntu, partial], "macos-latest": [*macos, partial]},
                                     root) == [
        f"go-core: one job on ubuntu-latest running {' '.join(GO_CORE_PACKAGES)}",
        f"go-core: one job on macos-latest running {' '.join(GO_CORE_PACKAGES)}"]


def test_the_doc_read_finder_sees_a_go_suites_reads(tmp_path: Path) -> None:
    root = synthetic_repo(tmp_path)
    (root / "tools/demo/internal/core/core_test.go").write_text(
        'package core\n\nvar a = filepath.Join(root, "docs/mux.md")\nvar b, _ = os.ReadFile("docs/orchestration.md")\n'
        'var c = filepath.Join(home, ".config", "docs")\nvar d = filepath.Join(repo, "docs/beta.md")\n'
        'var e = filepath.Join(repoRoot, "docs/bootstrap.md")\nvar f = filepath.Join(ROOT, "docs/rex.md")\n'
        'var g = gokit.RepoPath(t, "docs/lanes.md")\nvar h = filepath.Join(REPO_ROOT, "docs/github-keys.md")\n'
        'var i = gokit.RepoPath(t, "docsx/x.md")\n', encoding="utf-8")
    unit = units(root)["demo"]
    with mock.patch(f"{__name__}.ROOT", root):
        assert doc_reads(unit) == {"docs/mux.md", "docs/orchestration.md", "docs/bootstrap.md", "docs/rex.md",
                                   "docs/lanes.md", "docs/github-keys.md"}


def test_the_jobs_reader_reads_block_scalar_inputs() -> None:
    text = ("jobs:\n  a:\n    uses: x\n    with:\n      paths: >-\n        one\n        two\n      list: |\n"
            "        p q\n\n        r\n      flag: true\n  b:\n    uses: y\n")
    first, second = jobs(text, "x.yml")
    assert first.inputs == {"paths": "one two", "list": "p q\nr", "flag": "true"}
    assert (second.id, second.uses) == ("b", "y")


SPAWNS_PYTHON = re.compile(r"""\b(?:execFileSync|execFile|spawnSync|spawn)\(\s*["']python3["']""")


def spawns_python(package: str) -> bool:
    """Whether a Node package's tests run python3 themselves (test_lane_markers.mjs's parity check)."""
    return any(SPAWNS_PYTHON.search(path.read_text(encoding="utf-8")) for path in (ROOT / package).rglob("test_*.mjs")
               if "node_modules" not in path.parts)


def test_a_docs_only_change_runs_no_unit_workflow_unless_a_unit_reads_the_doc() -> None:
    for path in ("docs/bootstrap.md", "docs/rex.md", "README.md", "AGENTS.md", "CONTRIBUTING.md"):
        assert [name for name, unit in UNITS.items() if matches(path, closure(unit))] == [], path
    for path in ("docs/loomux.md", "docs/orchestration.md"):
        assert [name for name, unit in UNITS.items() if matches(path, closure(unit))] == ["loomux"], path


@pytest.mark.parametrize("name", sorted(UNITS))
def test_the_docs_a_unit_reads_are_in_its_closure(name: str) -> None:
    # A doc its suites compare (docs/loomux.md's capability table, docs/orchestration.md's defaults) is a test input: a
    # change to it alone runs the unit, through the `reads` of its manifest.
    patterns = closure(UNITS[name])
    missing = sorted(path for path in doc_reads(UNITS[name])
                     if not (matches(path, patterns) or f"{path}/**" in patterns))
    assert missing == [], f"{name}: declare these docs in its manifest's reads"


def test_the_doc_read_finder_sees_the_loomux_suites_reads() -> None:
    assert doc_reads(UNITS["loomux"]) >= {"docs/loomux.md", "docs/orchestration.md"}
    assert {name for name, unit in UNITS.items() if doc_reads(unit)} == {"loomux"}


def test_the_closures_follow_the_declarations() -> None:
    # A shared kit reaches every unit that imports it; a used member the units that run it. The installer (a Go unit
    # since #311) reads installer/ in place (its fixture repository copies it whole) and installs from a fixture
    # repository's trees (#228): its closure has installer/ and the members it runs (the GPU kits' install spec and
    # commands, loomux), and the trees it installs from are pr-gate's (tests/repo).
    for name, unit in UNITS.items():
        if unit.kind == "python" or has_python_tests(unit):
            assert "tests/testkit/**" in closure(unit), name
        if unit.kind == "go":
            assert {"go.mod", "go.sum", "internal/**", "tests/gokit/**"} <= set(closure(unit)), name
    assert "tests/testkit/**" in closure(UNITS["pi-gpu"])
    assert "tools/loomux/**" in closure(UNITS["forge"]) and "tools/loomux/**" in closure(UNITS["pi-gpu"])
    # loomux reads the installer manifest in place (its Herdr plugin and command-name tests), not the engine.
    assert "installer/manifest.toml" in closure(UNITS["loomux"]) and "installer/**" not in closure(UNITS["loomux"])
    assert "installer/**" not in closure(UNITS["discord"])
    # dotfiles/nvim: the setup-nvim tests compare its toolchain minimums with the health check's.
    assert UNITS["installer"].kind == "go" and UNITS["installer"].reads == ["dotfiles/nvim", "installer"]
    assert {"tools/gpu/**", "tools/loomux/**"} <= set(closure(UNITS["installer"]))
    assert not {"skills/**", "dotfiles/**", "contracts/**", "tools/**", "pi-packages/**", ".agents/forge.toml",
                ".github/workflows/**"} & set(closure(UNITS["installer"]))
    assert "tools/loomux/**" not in closure(UNITS["pi-render"])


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


def synthetic_repo(root: Path) -> Path:
    """A repository with one Go unit (demo) using a Go unit (other) that uses a Python member (mux), beside a Python
    unit (forge) using mux: the go kind's closure, tested before any unit is ported (#304)."""
    files = {
        "pyproject.toml": '[tool.uv.workspace]\nmembers = ["tools/mux", "tools/forge"]\n',
        "tools/mux/pyproject.toml": '[project]\nname = "loomatic-mux"\n[tool.loomatic]\nuses = []\n',
        "tools/forge/pyproject.toml": '[project]\nname = "loomatic-forge"\n[tool.loomatic]\nuses = ["mux"]\n',
        "tools/demo/unit.toml": 'uses = ["other"]\nreads = ["docs/demo.md"]\n',
        "tools/demo/cmd/demo/main.go": "package main\n\nfunc main() {}\n",
        "tools/demo/internal/core/core_test.go": "package core\n",
        "tools/other/unit.toml": 'uses = ["mux"]\nreads = []\n',
        "tools/other/cmd/other/main.go": "package main\n\nfunc main() {}\n",
        "docs/demo.md": "demo\n",
        "go.mod": "module example.com/x\n\ngo 1.27\n",
        "go.sum": "",
        "tests/gokit/gokit.go": "package gokit\n",
        "internal/cli/cli.go": "package cli\n",
    }
    for relative, content in files.items():
        (root / relative).parent.mkdir(parents=True, exist_ok=True)
        (root / relative).write_text(content, encoding="utf-8")
    return root


def test_a_go_unit_declares_its_closure_in_unit_toml(tmp_path: Path) -> None:
    root = synthetic_repo(tmp_path)
    found = units(root)
    assert found["demo"] == Unit("demo", "go", "tools/demo", ("tools/demo",), ["other"], ["docs/demo.md"])
    assert closure(found["demo"], root) == [
        ".github/workflows/_go-unit.yml", ".github/workflows/unit-demo.yml", "docs/demo.md", "go.mod", "go.sum",
        "internal/**", "tests/gokit/**", "tools/demo/**", "tools/mux/**", "tools/other/**"]
    # A Python unit using a member keeps the Python closure, without the Go module's files.
    assert found["forge"].kind == "python"
    assert closure(found["forge"], root) == [
        ".github/workflows/_python-unit.yml", ".github/workflows/unit-forge.yml", ".python-version", "pyproject.toml",
        "tools/forge/**", "tools/mux/**", "uv.lock"]


def test_a_python_unit_using_a_go_unit_reaches_its_directory(tmp_path: Path) -> None:
    # A unit switched to go stays a member the others' `uses` name: its directory is in their closures.
    root = synthetic_repo(tmp_path)
    (root / "tools/forge/pyproject.toml").write_text(
        '[project]\nname = "loomatic-forge"\n[tool.loomatic]\nuses = ["demo"]\n', encoding="utf-8")
    assert {"tools/demo/**", "tools/other/**", "tools/mux/**"} <= set(closure(units(root)["forge"], root))


def test_a_python_or_node_unit_using_a_go_unit_builds_from_the_go_module(tmp_path: Path) -> None:
    # It runs the Go command, which is built from go.mod, go.sum and the shared packages: a change to them runs its
    # workflow, whose jobs set up the pinned Go and the modules (the `go` input).
    root = synthetic_repo(tmp_path)
    (root / "tools/forge/pyproject.toml").write_text(
        '[project]\nname = "loomatic-forge"\n[tool.loomatic]\nuses = ["demo"]\n', encoding="utf-8")
    (root / "pi-packages/pi-demo").mkdir(parents=True)
    (root / "pi-packages/pi-demo/package.json").write_text('{"loomatic": {"uses": ["other"]}}\n', encoding="utf-8")
    found = units(root)
    forge, node = found["forge"], found["pi-demo"]
    assert {"go.mod", "go.sum", "internal/**"} <= set(closure(forge, root))
    assert "tests/gokit/**" not in closure(forge, root)
    assert {"go.mod", "go.sum", "internal/**", ".python-version"} <= set(closure(node, root))  # other uses mux
    assert reaches_go(forge, root) and reaches_go(node, root) and not reaches_go(found["mux"], root)
    called = f"./.github/workflows/{PYTHON_UNIT}"
    assert go_input_problems(forge, [Job("forge", uses=called, inputs={"go": "true"})], root) == []
    assert go_input_problems(forge, [Job("forge", uses=called, inputs={})], root) == [
        "forge forge: its uses reach a Go unit, so it needs `go: true`"]
    # A unit using only Python members keeps its closure and needs no go input.
    assert not {"go.mod", "go.sum", "internal/**"} & set(closure(found["mux"], root))
    assert go_input_problems(found["mux"], [Job("mux", uses=called, inputs={})], root) == []


def test_a_unit_is_python_or_go_never_both(tmp_path: Path) -> None:
    root = synthetic_repo(tmp_path)
    (root / "tools/mux/unit.toml").write_text("uses = []\n", encoding="utf-8")
    with pytest.raises(AssertionError, match="not both"):
        units(root)


def test_a_go_unit_declares_only_uses_and_reads(tmp_path: Path) -> None:
    root = synthetic_repo(tmp_path)
    (root / "tools/demo/unit.toml").write_text('uses = []\nreads = []\ntests = ["x"]\n', encoding="utf-8")
    with pytest.raises(AssertionError, match="only uses and reads"):
        units(root)


@pytest.mark.parametrize("packages, missed", [
    (["./tools/demo/..."], []),
    (["./tools/demo/cmd/demo", "./tools/demo/internal/..."], []),
    (["./tools/demo/cmd/..."], ["tools/demo/internal/core"]),
    (["./tools/demo/...", "./tools/other/..."], ["./tools/other/..."]),
])
def test_a_go_unit_workflow_runs_every_package_of_its_unit(tmp_path: Path, packages: list[str],
                                                           missed: list[str]) -> None:
    root = synthetic_repo(tmp_path)
    assert go_packages_missed(units(root)["demo"], packages, root) == missed
