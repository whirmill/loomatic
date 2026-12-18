"""The Go module of the port (#303, stage 0 #304): one pinned Go everywhere, one third-party dependency, offline builds.

The Go of installer/mise.toml (the installer's build toolchain) is the one CI sets up: actions/setup-go in _go-unit.yml
and pr-gate.yml names the same version, pinned by commit SHA. go.mod's module path is the repository's, its `go`
directive the pin's language version (major.minor), and it requires only github.com/BurntSushi/toml (the owner's one
allowed dependency), which vendor/ holds. Every Go command of the workflows runs offline: GOTOOLCHAIN=local,
GOFLAGS=-mod=vendor, GOWORK=off, CGO_ENABLED=0.
"""
from __future__ import annotations

import re
import tomllib
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github/workflows"
SETUP_GO = re.compile(r"^\s+- uses: actions/setup-go@([0-9a-f]{40}) # (v\d+\.\d+\.\d+)$", re.MULTILINE)
GO_VERSION = re.compile(r'^\s+go-version: "([^"]+)" # installer/mise\.toml go$', re.MULTILINE)
GO_ENV = ("GOTOOLCHAIN: local", "GOFLAGS: -mod=vendor", 'GOWORK: "off"', 'CGO_ENABLED: "0"')
DEPENDENCIES = {"github.com/BurntSushi/toml"}


def pinned_go() -> str:
    return tomllib.loads((ROOT / "installer/mise.toml").read_text(encoding="utf-8"))["tools"]["go"]


def go_mod() -> str:
    return (ROOT / "go.mod").read_text(encoding="utf-8")


def requirements(text: str) -> dict[str, str]:
    """go.mod's requirements (a `require` line or block): module -> version."""
    found: dict[str, str] = {}
    block = False
    for line in text.splitlines():
        line = line.split("//", 1)[0].strip()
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


@pytest.mark.parametrize("file", ["_go-unit.yml", "pr-gate.yml"])
def test_ci_sets_up_the_pinned_go_by_commit_sha(file: str) -> None:
    text = (WORKFLOWS / file).read_text(encoding="utf-8")
    assert len(SETUP_GO.findall(text)) == 1, f"{file}: actions/setup-go once, pinned by commit SHA with its tag"
    assert GO_VERSION.findall(text) == [pinned_go()], f"{file}: setup-go's go-version is installer/mise.toml's go"
    assert "cache: false" in text


def test_the_workflows_pin_the_same_setup_go() -> None:
    assert len({SETUP_GO.search((WORKFLOWS / file).read_text(encoding="utf-8")).groups()
                for file in ("_go-unit.yml", "pr-gate.yml")}) == 1


@pytest.mark.parametrize("file", ["_go-unit.yml", "pr-gate.yml"])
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


def test_go_mod_requires_only_the_allowed_dependency_and_vendor_holds_it() -> None:
    required = requirements(go_mod())
    assert set(required) == DEPENDENCIES, "a new Go dependency needs the owner's decision (principle 2)"
    modules = (ROOT / "vendor/modules.txt").read_text(encoding="utf-8")
    vendored = dict(re.findall(r"^# (\S+) (v\S+)$", modules, re.MULTILINE))
    assert vendored == required
    sums = (ROOT / "go.sum").read_text(encoding="utf-8")
    for module, version in required.items():
        assert f"{module} {version} h1:" in sums and f"{module} {version}/go.mod h1:" in sums, module
        assert (ROOT / "vendor" / module).is_dir(), module


def test_the_requirements_reader_reads_both_forms() -> None:
    assert requirements("require a v1\n") == {"a": "v1"}
    assert requirements("require (\n\ta v1 // indirect\n\tb v2\n)\n") == {"a": "v1", "b": "v2"}
