"""The Go module of the port (#303, stage 0 #304): one pinned Go everywhere, the approved dependencies, offline builds.

The Go of installer/mise.toml (the installer's build toolchain) is the one CI sets up: actions/setup-go in
_go-unit.yml, pr-gate.yml, nightly.yml's verify job (linked where the installer resolves the pinned Go in its fixture
home), nightly-rerun.yml (it builds the Go nightly-rerun) and, behind their `go` input, _python-unit.yml and
_node-unit.yml names the same version, pinned by commit SHA.
go.mod's module path is the repository's, its `go` directive the pin's language version (major.minor); it requires
directly only the dependencies the owner approved (2026-12-18: BurntSushi/toml, modernc.org/sqlite, golang.org/x/sys,
golang.org/x/term), the rest marked indirect, go.sum pins every one of them, and no Loomatic Go file imports another
module. The modules are not in the repository (no vendor/, ignored: modernc.org/sqlite and its libc alone would add
~141 MB): CI downloads them into setup-go's cache keyed on go.sum (pr-gate also runs go mod verify), and every Go
command of the workflows runs with GOTOOLCHAIN=local, GOFLAGS=-mod=readonly, GOWORK=off, CGO_ENABLED=0. A merge that
changes go.mod or go.sum prints the explicit install for each machine (.agents/forge.toml [post_merge.packages]).
Every Go test package runs under the Go test kit (gokit.Main in a TestMain, or gokit.Env).
"""
from __future__ import annotations

import re
import subprocess
import tomllib
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github/workflows"
SETUP_GO = re.compile(r"^\s+(?:- )?uses: actions/setup-go@([0-9a-f]{40}) # (v\d+\.\d+\.\d+)$", re.MULTILINE)
GO_VERSION = re.compile(r'^\s+go-version: "([^"]+)" # installer/mise\.toml go$', re.MULTILINE)
GO_ENV = ("GOTOOLCHAIN: local", "GOFLAGS: -mod=readonly", 'GOWORK: "off"', 'CGO_ENABLED: "0"')
SETUP_FILES = ("_go-unit.yml", "pr-gate.yml", "nightly.yml", "_python-unit.yml", "_node-unit.yml", "nightly-rerun.yml")
# The owner's approved dependencies (principle 2): a new one is a new owner decision.
DEPENDENCIES = {"github.com/BurntSushi/toml", "modernc.org/sqlite", "golang.org/x/sys", "golang.org/x/term"}
MODULE = "github.com/whirmill/loomatic"


def pinned_go() -> str:
    return tomllib.loads((ROOT / "installer/mise.toml").read_text(encoding="utf-8"))["tools"]["go"]


def go_mod() -> str:
    return (ROOT / "go.mod").read_text(encoding="utf-8")


def requirements(text: str, *, indirect: bool | None = None) -> dict[str, str]:
    """go.mod's requirements (a `require` line or block): module -> version; indirect: only those marked `// indirect`
    (True) or not (False)."""
    found: dict[str, str] = {}
    block = False
    for raw in text.splitlines():
        line = raw.split("//", 1)[0].strip()
        if indirect is not None and line and line not in ("require (", ")") and (
                raw.split("//", 1)[1].strip() == "indirect" if "//" in raw else False) != indirect:
            continue
        if line == "require (":
            block = True
        elif block and line == ")":
            block = False
        elif block and line:
            module, version = line.split()
            found[module] = version
        elif line.startswith("require "):
            module, version = line.removeprefix("require ").split()
            found[module] = version
    return found


def test_the_pinned_go_is_an_exact_version() -> None:
    assert re.fullmatch(r"1\.\d+\.\d+", pinned_go())


@pytest.mark.parametrize("file", SETUP_FILES)
def test_ci_sets_up_the_pinned_go_by_commit_sha(file: str) -> None:
    text = (WORKFLOWS / file).read_text(encoding="utf-8")
    assert len(SETUP_GO.findall(text)) == 1, f"{file}: actions/setup-go once, pinned by commit SHA with its tag"
    assert GO_VERSION.findall(text) == [pinned_go()], f"{file}: setup-go's go-version is installer/mise.toml's go"
    # The module and build caches keyed on go.sum (the modules are downloaded, not committed).
    assert "          cache: true\n          cache-dependency-path: go.sum\n" in text
    assert "GOPROXY" not in text and "GOSUMDB" not in text and "-mod=vendor" not in text


def test_the_workflows_pin_the_same_setup_go() -> None:
    assert len({SETUP_GO.search((WORKFLOWS / file).read_text(encoding="utf-8")).groups() for file in SETUP_FILES}) == 1


@pytest.mark.parametrize("file", ["_python-unit.yml", "_node-unit.yml"])
def test_the_python_and_node_units_set_up_go_behind_their_go_input(file: str) -> None:
    # Their suites that build or run a Go command ask for it (`go: true`); the others install no Go.
    text = (WORKFLOWS / file).read_text(encoding="utf-8")
    assert re.search(r"^      go:\n        description: .+\n        required: false\n        type: boolean\n"
                     r"        default: false$", text, re.MULTILINE), file
    assert re.search(r"^      - if: \$\{\{ inputs\.go \}\}\n        uses: actions/setup-go@", text, re.MULTILINE), file


def test_the_nightly_verify_job_exposes_the_pinned_go_where_the_installer_resolves_it() -> None:
    # The configuration-only sync into its fixture home builds a default component's go sync roots: the installer
    # resolves the pinned Go at <MISE_DATA_DIR>/installs/go/<version>/bin/go (the wrapper installer/sync, to build
    # itself, and the installer's mise Go for the sync roots).
    text = (WORKFLOWS / "nightly.yml").read_text(encoding="utf-8")
    verify = text[text.index("\n  verify:\n"):]
    assert SETUP_GO.search(verify) and GO_VERSION.findall(verify) == [pinned_go()]
    home = '"$RUNNER_TEMP/fixture-home/.local/share/mise/installs/go"'
    assert f"installs={home}" in verify
    assert f'ln -s "$(go env GOROOT)" "$installs/{pinned_go()}" # installer/mise.toml go' in verify
    assert 'MISE_DATA_DIR="$home/.local/share/mise" installer/sync install --yes' in verify
    assert verify.index("Expose the pinned Go") < verify.index("Install into a fixture home")


@pytest.mark.parametrize("file", ["_go-unit.yml", "pr-gate.yml", "nightly-rerun.yml"])
def test_the_go_commands_of_ci_run_offline(file: str) -> None:
    text = (WORKFLOWS / file).read_text(encoding="utf-8")
    for setting in GO_ENV:
        assert setting in text, f"{file}: {setting}"


def test_go_mod_names_the_repository_and_the_pins_language_version() -> None:
    text = go_mod()
    assert re.search(r"^module github\.com/whirmill/loomatic$", text, re.MULTILINE)
    match = re.search(r"^go (\d+\.\d+)(?:\.(\d+))?$", text, re.MULTILINE)
    assert match, "go.mod has no go directive"
    major_minor = ".".join(pinned_go().split(".")[:2])
    assert match.group(1) == major_minor, f"go.mod's go {match.group(1)} is not the pin's language version {major_minor}"
    assert int(match.group(2) or 0) <= int(pinned_go().split(".")[2]), "go.mod needs a newer Go than the pin"
    assert not re.search(r"^toolchain ", text, re.MULTILINE), "no toolchain line: GOTOOLCHAIN=local is the pin's"


def test_go_mod_requires_only_the_approved_dependencies_and_go_sum_pins_each() -> None:
    required = requirements(go_mod())
    assert set(requirements(go_mod(), indirect=False)) == DEPENDENCIES, \
        "a new Go dependency needs the owner's decision (principle 2)"
    sums = (ROOT / "go.sum").read_text(encoding="utf-8")
    for module, version in required.items():
        assert f"{module} {version} h1:" in sums and f"{module} {version}/go.mod h1:" in sums, module


def test_no_module_is_vendored() -> None:
    # Downloaded into the module cache, never committed (#304, owner): vendor/ is ignored and never tracked.
    assert "\n/vendor/\n" in (ROOT / ".gitignore").read_text(encoding="utf-8")
    tracked = subprocess.run(["git", "-C", str(ROOT), "ls-files", "--", "vendor"], capture_output=True, text=True,
                             check=False)
    if tracked.returncode != 0:
        pytest.skip("not a Git checkout")
    assert tracked.stdout == ""


def test_a_merge_changing_the_go_module_prints_the_explicit_install() -> None:
    # The configuration-only post-merge builds offline from the module cache; only an explicit install downloads.
    packages = tomllib.loads((ROOT / ".agents/forge.toml").read_text(encoding="utf-8"))["post_merge"]["packages"]
    assert {"go.mod", "go.sum"} <= set(packages["paths"])
    assert packages["command"] == "installer/sync install --yes"


def go_files() -> list[Path]:
    """Loomatic's own Go files (testdata/ aside, and an untracked vendor/ of a local experiment)."""
    return sorted(path for path in ROOT.rglob("*.go") if not {"vendor", "testdata", "node_modules", ".git"}
                  & set(path.relative_to(ROOT).parts))


IMPORT_BLOCK = re.compile(r"^import \((.*?)^\)", re.MULTILINE | re.DOTALL)
IMPORT_LINE = re.compile(r'^import (?:\w+ |_ |\. )?"([^"]+)"', re.MULTILINE)


def imports(text: str) -> set[str]:
    found = set(IMPORT_LINE.findall(text))
    for block in IMPORT_BLOCK.findall(text):
        found |= set(re.findall(r'^\s*(?:\w+ |_ |\. )?"([^"]+)"', block, re.MULTILINE))
    return found


def test_loomatic_go_imports_only_the_standard_library_itself_and_the_approved_modules() -> None:
    files = go_files()
    assert ROOT / "tests/gokit/gokit.go" in files
    outside = sorted(f"{path.relative_to(ROOT)}: {name}" for path in files for name in imports(path.read_text())
                     if "." in name.split("/")[0] and not name.startswith(MODULE)
                     and not any(name == module or name.startswith(module + "/") for module in DEPENDENCIES))
    assert outside == []


def test_every_go_test_package_runs_under_the_test_kit() -> None:
    # Go has no plugin loaded for every package: each test package's TestMain calls gokit.Main (or its tests build
    # their processes' environment with gokit.Env); the kit's own calls Main.
    packages: dict[Path, list[Path]] = {}
    for path in go_files():
        if path.name.endswith("_test.go"):
            packages.setdefault(path.parent, []).append(path)
    assert ROOT / "tests/gokit" in packages and ROOT / "internal/cli" in packages
    bare = sorted(str(directory.relative_to(ROOT)) for directory, tests in packages.items()
                  if not any(re.search(r"\bgokit\.(Main|Env)\(" if directory != ROOT / "tests/gokit"
                                       else r"os\.Exit\(Main\(m\)\)", path.read_text()) for path in tests))
    assert bare == [], "these Go test packages do not use tests/gokit"


def test_the_import_reader_reads_both_forms() -> None:
    text = 'import "os"\nimport (\n\t"fmt"\n\t_ "modernc.org/sqlite"\n\tx "golang.org/x/term"\n)\n'
    assert imports(text) == {"os", "fmt", "modernc.org/sqlite", "golang.org/x/term"}


def test_the_requirements_reader_reads_both_forms() -> None:
    assert requirements("require a v1\n") == {"a": "v1"}
    assert requirements("require (\n\ta v1 // indirect\n\tb v2\n)\n") == {"a": "v1", "b": "v2"}
    assert requirements("require (\n\ta v1 // indirect\n\tb v2\n)\n", indirect=True) == {"a": "v1"}
    assert requirements("require (\n\ta v1 // indirect\n\tb v2\n)\n", indirect=False) == {"b": "v2"}


# The Python a Go unit may still track: the scripts the GPU kits push to a rented GPU machine and run there (owner,
# #309: tools/gpu/remote and the providers' remote guards stay Python); nothing of a Go unit runs Python on Loomatic's
# machines.
GO_UNIT_PYTHON = {
    "tools/gpu/providers/azure/remote/azure_guard.py",
    "tools/gpu/providers/vast/remote/guard.py",
    "tools/gpu/remote/fetch.py",
    "tools/gpu/remote/watch.py",
}


def test_a_go_unit_tracks_no_python_but_the_gpu_kits_remote_scripts() -> None:
    units = sorted(path.parent.relative_to(ROOT).as_posix() for path in (ROOT / "tools").glob("*/unit.toml"))
    assert "tools/gpu" in units, units
    tracked = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z", "--cached", "--others", "--exclude-standard",
                              "--", *units], capture_output=True, check=True).stdout.decode().split("\0")
    python = {name for name in tracked if name.endswith(".py") and (ROOT / name).exists()}
    assert python == GO_UNIT_PYTHON
