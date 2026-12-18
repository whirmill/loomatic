"""The go sync root (the Go port, #303/#304): a component's Go command built with the pinned Go into the home.

A fixture repository (fixture_tree.copy_fixture_repo) gains a tiny Go `main` package (tools/hello/cmd/hello, with a
go.mod) and an opt-in component, gohello, whose `type = "go"` sync root builds it into ~/.local/bin/hello beside a
plain file root. The installs run in process against a fake mise first on PATH (every MISE_* directory temporary):
its `install --locked go` lays out a fake go under mise's installs that records its arguments, working directory and
environment and writes the "binary", or, when the machine has a Go toolchain, links the real one there so the
command is really built and run. A `go` on PATH that fails is never the one used.
"""
from __future__ import annotations

import contextlib
import io
import os
import shutil
import stat
import subprocess
import tempfile
from collections.abc import Iterator
from pathlib import Path
from unittest import mock

import pytest

import bootstrap
import go_build
import package_lists
from bootstrap import BootstrapError, load_manifest
from bootstrap_manifest import validate_manifest
from bootstrap_platforms.linux import LinuxPlatform
from fixture_tree import copy_fixture_repo
from gate_python import python_dir

GO_PIN = "1.27.5"  # installer/mise.toml's go (the fixture copies the real file)
COMPONENT = """
[components.gohello]
kind = "sync"
label = "Go hello (a test fixture)"
installed_marker = "~/.local/state/loomatic/gohello.installed"
description = "A fixture component with a Go command."
consequences = ["Builds ~/.local/bin/hello with the pinned Go."]
targets = ["~/.local/bin/hello", "~/.local/share/hello/README"]

[[components.gohello.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/hello"

[[components.gohello.sync_roots]]
type = "file"
source = "tools/hello/README"
target = "~/.local/share/hello/README"
"""
MAIN = 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println("hello from go") }\n'
# The fake go: `go mod download` records its proxy and fails offline when $FAKE_MODULES_MISSING is set; a build records
# its argv, working directory and Go environment to $FAKE_LOG, and the file after -o gets $FAKE_BUILD.
FAKE_GO = """#!/bin/sh
if [ "$1" = mod ]; then
  printf 'go-mod %s proxy=%s flags=%s\\n' "$*" "${GOPROXY-unset}" "${GOFLAGS-unset}" >> "$FAKE_LOG"
  if [ "${GOPROXY-}" = off ] && [ -n "$FAKE_MODULES_MISSING" ]; then exit 1; fi
  exit 0
fi
printf 'go-args %s\\n' "$*" >> "$FAKE_LOG"
printf 'go-cwd %s\\n' "$PWD" >> "$FAKE_LOG"
printf 'go-env %s|%s|%s|%s|%s|%s|%s|%s|%s\\n' "${GOTOOLCHAIN-unset}" "${GOFLAGS-unset}" "${GOWORK-unset}" \\
  "${CGO_ENABLED-unset}" "${GOENV-unset}" "${GOPROXY-unset}" "${GOOS-unset}" "${GOROOT-unset}" "${CGO_CFLAGS-unset}" \\
  >> "$FAKE_LOG"
printf 'go-cache %s %s\\n' "${GOCACHE-unset}" "${GOMODCACHE-unset}" >> "$FAKE_LOG"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
[ -n "$out" ] || exit 2
printf '%s\\n' "${FAKE_BUILD-fake binary}" > "$out"
"""
# The fake mise: `install --locked KEY...` lays out go under $MISE_DATA_DIR/installs (the real toolchain when
# $FAKE_GOROOT names one, else the fake go); any other call is only recorded.
FAKE_MISE = f"""#!/bin/sh
printf 'mise %s\\n' "$*" >> "$FAKE_LOG"
if [ "$1" = install ]; then
  for key in "$@"; do
    [ "$key" = go ] || continue
    dir="$MISE_DATA_DIR/installs/go/{GO_PIN}"
    mkdir -p "$MISE_DATA_DIR/installs/go"
    if [ -n "$FAKE_GOROOT" ]; then ln -s "$FAKE_GOROOT" "$dir"; continue; fi
    mkdir -p "$dir/bin" && cat "$FAKE_GO_SOURCE" > "$dir/bin/go" && chmod 755 "$dir/bin/go"
  done
fi
exit 0
"""
PATH_GO = """#!/bin/sh
printf 'path-go %s\\n' "$*" >> "$FAKE_LOG"
exit 9
"""
SYSTEM_TOOLS = ("sh", "bash", "env", "cat", "mkdir", "chmod", "ln", "git", "ls", "tr", "basename")
MISE_DIRS = ("MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR")


def linux() -> LinuxPlatform:
    platform = LinuxPlatform()
    platform.key, platform.installer_priority = "linux", ("pacman",)
    return platform


class Machine:
    """A fixture repository with the gohello component, a temporary home and the fakes."""

    def __init__(self, root: Path) -> None:
        self.root = root
        self.repo = copy_fixture_repo(root / "repo")
        with (self.repo / "installer/manifest.toml").open("a", encoding="utf-8") as handle:
            handle.write(COMPONENT)
        (self.repo / "go.mod").write_text("module github.com/whirmill/loomatic\n\ngo 1.21\n", encoding="utf-8")
        package = self.repo / "tools/hello/cmd/hello"
        package.mkdir(parents=True)
        (package / "main.go").write_text(MAIN, encoding="utf-8")
        (self.repo / "tools/hello/README").write_text("hello\n", encoding="utf-8")
        self.home, self.bin, self.log = root / "home", root / "bin", root / "calls.log"
        self.home.mkdir()
        self.bin.mkdir()
        self.log.touch()
        tools = root / "tools"
        tools.mkdir()
        for tool in SYSTEM_TOOLS:
            found = shutil.which(tool)
            assert found is not None, f"{tool} is not on PATH: these tests need it"
            (tools / tool).symlink_to(found)
        self.fake_go = root / "fake-go"
        self.fake_go.write_text(FAKE_GO, encoding="utf-8")
        for name, body in (("mise", FAKE_MISE), ("go", PATH_GO)):
            (self.bin / name).write_text(body, encoding="utf-8")
            (self.bin / name).chmod(0o755)
        self.path = os.pathsep.join((str(self.bin), str(tools), str(python_dir())))
        self.goroot = ""

    @property
    def target(self) -> Path:
        return self.home / ".local/bin/hello"

    def env(self, **extra: str) -> dict[str, str]:
        # The build and module caches isolated per test (production keeps the user's warm ones: passed through).
        return {"PATH": self.path, "HOME": str(self.home), "FAKE_LOG": str(self.log),
                "GOCACHE": str(self.root / "go-build-cache"), "GOMODCACHE": str(self.root / "go-mod-cache"),
                "FAKE_GO_SOURCE": str(self.fake_go), "FAKE_GOROOT": self.goroot,
                **{name: str(self.root / "mise" / name.lower()) for name in MISE_DIRS}, **extra}

    def install(self, *argv: str, **extra: str) -> tuple[int, str]:
        output = io.StringIO()
        command = ["install", "--yes", "--home", str(self.home), "--components", "gohello", "--dependencies", "none",
                   *argv]
        with mock.patch.dict(os.environ, self.env(**extra), clear=True), \
                mock.patch("bootstrap_app.selection.detect_platform", return_value=linux()), \
                mock.patch.object(bootstrap, "REPO_ROOT", self.repo), contextlib.redirect_stdout(output):
            try:
                code = bootstrap.main(command)
            except (BootstrapError, OSError) as error:  # exit 1, as installer/sync.py reports it
                code = 1
                print(f"bootstrap error: {error}")
        return code, output.getvalue()

    def calls(self, prefix: str) -> list[str]:
        return [line for line in self.log.read_text(encoding="utf-8").splitlines() if line.startswith(prefix)]

    def backups(self) -> list[Path]:
        """The files named hello this home's run backups hold."""
        return sorted(path for path in self.home.rglob("hello") if path != self.target and path.is_file()
                      and "backups" in str(path))


@pytest.fixture
def machine() -> Iterator[Machine]:
    with tempfile.TemporaryDirectory(prefix="go-sync-root-") as directory:
        yield Machine(Path(directory).resolve())


def test_an_explicit_install_builds_the_command_with_the_pinned_go_into_the_home(machine: Machine) -> None:
    # A caller's Go settings must not change what is built or fetched: they are dropped, and the build's own are set;
    # the build and module caches are the caller's (kept warm across runs).
    code, output = machine.install(GOOS="plan9", GOROOT="/nonexistent", GOFLAGS="-mod=mod", CGO_CFLAGS="-O0",
                                   GOPROXY="https://example.invalid", GOSUMDB="off")
    assert code == 0, output[-3000:]
    # The go sync root implies the go key: mise installs it, and it is not linked into ~/.local/bin.
    assert machine.calls("mise ") == ["mise install --locked go"]
    assert not (machine.home / ".local/bin/go").exists()
    assert "go: the pinned Go builds the selected Go commands; not linked into" in output
    # The pinned go under mise's installs, never the go on PATH. The explicit install downloads the modules go.sum
    # pins first, online through Go's own proxy and checksum database (the caller's GOPROXY and GOSUMDB dropped).
    assert machine.calls("path-go") == []
    assert machine.calls("go-mod ") == ["go-mod mod download proxy=unset flags=-mod=readonly"]
    [args] = machine.calls("go-args ")
    words = args.split()[1:]
    assert words[:4] == ["build", "-trimpath", "-buildvcs=false", "-o"] and words[5:] == ["./tools/hello/cmd/hello"]
    staging = Path(words[4])
    assert staging.name == "hello" and not staging.is_relative_to(machine.home) and not staging.exists()
    assert machine.calls("go-cwd ") == [f"go-cwd {machine.repo}"]
    assert machine.calls("go-env ") == ["go-env local|-mod=readonly|off|0|off|off|unset|unset|unset"]
    assert machine.calls("go-cache ") == [f"go-cache {machine.root / 'go-build-cache'} {machine.root / 'go-mod-cache'}"]
    # A managed real file, executable, with what go built.
    assert machine.target.is_file() and not machine.target.is_symlink()
    assert stat.S_IMODE(machine.target.stat().st_mode) == 0o755
    assert machine.target.read_text(encoding="utf-8") == "fake binary\n"
    assert (machine.home / ".local/share/hello/README").read_text(encoding="utf-8") == "hello\n"
    assert (machine.home / ".local/state/loomatic/gohello.installed").is_file()


def test_an_unchanged_command_is_left_as_it_is_and_another_file_there_moves_to_the_backup(machine: Machine) -> None:
    code, output = machine.install()
    assert code == 0, output[-3000:]
    before = machine.target.stat()
    # The configuration-only sync builds it too (code arrives with every merge); the same bytes are not rewritten.
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert len(machine.calls("go-args ")) == 2
    # It downloads nothing: it only checks, offline, that the modules are in the cache.
    assert machine.calls("go-mod ")[1:] == ["go-mod mod download proxy=off flags=-mod=readonly"]
    assert f"{machine.target} is current (built from ./tools/hello/cmd/hello)" in output
    after = machine.target.stat()
    assert (after.st_ino, after.st_mtime_ns) == (before.st_ino, before.st_mtime_ns)
    assert machine.backups() == []
    # A copy of the user's there: kept in the run's backup, the new build in its place.
    machine.target.write_text("the user's own hello\n", encoding="utf-8")
    code, output = machine.install("--skip-dependency-install", FAKE_BUILD="rebuilt binary")
    assert code == 0, output[-3000:]
    assert machine.target.read_text(encoding="utf-8") == "rebuilt binary\n"
    assert [path.read_text(encoding="utf-8") for path in machine.backups()] == ["the user's own hello\n"]


def test_the_configuration_only_sync_without_the_pinned_go_stops_the_component_with_one_line(machine: Machine) -> None:
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]  # the other skipped package steps' convention: a line, and the run goes on
    lines = [line for line in output.splitlines() if "gohello not synced" in line]
    go = machine.root / f"mise/mise_data_dir/installs/go/{GO_PIN}/bin/go"
    assert lines == [f"[bootstrap] Configuration only: gohello not synced: its Go commands build with the pinned Go "
                     f"{GO_PIN} (installer/mise.toml), which is not at {go}; an explicit install puts it there: "
                     "installer/sync.py install --yes --components gohello"], output[-3000:]
    # Nothing of the component is synced or marked, and no go ran (neither mise's nor the PATH's).
    assert not machine.target.exists() and not (machine.home / ".local/share/hello").exists()
    assert not (machine.home / ".local/state/loomatic/gohello.installed").exists()
    assert machine.calls("go-") == [] and machine.calls("path-go") == [] and machine.calls("mise ") == []


def test_the_configuration_only_sync_without_the_modules_in_the_cache_stops_the_component(machine: Machine) -> None:
    code, output = machine.install()
    assert code == 0, output[-3000:]
    assert machine.target.is_file() and not machine.target.is_symlink(), "no command built at ~/.local/bin/hello"
    machine.target.unlink()
    code, output = machine.install("--skip-dependency-install", FAKE_MODULES_MISSING="1")
    assert code == 0, output[-3000:]
    lines = [line for line in output.splitlines() if "gohello not synced" in line]
    assert lines == ["[bootstrap] Configuration only: gohello not synced: the Go modules go.sum pins are not all in "
                     "the module cache, and this sync downloads nothing; an explicit install downloads them: "
                     "installer/sync.py install --yes --components gohello"], output[-3000:]
    assert machine.calls("go-mod ")[1:] == ["go-mod mod download proxy=off flags=-mod=readonly"]
    assert len(machine.calls("go-args ")) == 1 and not machine.target.exists()


def test_a_dry_run_builds_nothing(machine: Machine) -> None:
    code, output = machine.install("--dry-run")
    assert code == 0, output[-3000:]
    assert f"Would build {machine.target} from ./tools/hello/cmd/hello with the pinned Go" in output
    assert machine.calls("go-") == [] and not machine.target.exists()


def go_toolchain() -> str | None:
    """The GOROOT of the machine's go (on PATH) when it builds the fixture's go 1.21 module, else None."""
    go = shutil.which("go")
    if go is None:
        return None
    env = {"PATH": os.environ.get("PATH", ""), "HOME": os.environ.get("HOME", ""), "GOTOOLCHAIN": "local",
           "GOENV": "off"}
    try:
        result = subprocess.run([go, "env", "GOROOT", "GOVERSION"], capture_output=True, text=True, env=env,
                                timeout=60, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return None
    lines = result.stdout.split()
    if result.returncode != 0 or len(lines) != 2 or not (Path(lines[0]) / "bin/go").is_file():
        return None
    parts = lines[1].removeprefix("go").split(".")
    return lines[0] if len(parts) >= 2 and parts[0] == "1" and parts[1].isdigit() and int(parts[1]) >= 21 else None


def test_the_command_is_really_built_and_runs(machine: Machine) -> None:
    goroot = go_toolchain()
    if goroot is None:
        pytest.skip("no Go 1.21+ toolchain on this machine to stand in for the pinned one")
    machine.goroot = goroot
    code, output = machine.install()
    assert code == 0, output[-3000:]
    assert machine.calls("path-go") == []
    assert machine.target.is_file() and not machine.target.is_symlink(), "no command built at ~/.local/bin/hello"
    run = subprocess.run([str(machine.target)], capture_output=True, text=True, timeout=60, check=False)
    assert (run.returncode, run.stdout) == (0, "hello from go\n")
    # -trimpath and -buildvcs=false: the same build twice is byte for byte the same file, left as it is.
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert f"{machine.target} is current (built from ./tools/hello/cmd/hello)" in output


@pytest.mark.parametrize("root, kind", [
    ({"type": "go", "source": "tools/hello/hello", "target": "~/.local/bin/hello"}, "sync"),
    ({"type": "go", "source": "tools/hello/cmd/hello", "target": "/usr/local/bin/hello"}, "sync"),
    ({"type": "go", "source": "tools/hello/cmd/hello", "target": "~/../hello"}, "sync"),
    ({"type": "go", "source": "tools/hello/cmd/hello", "target": "~/.local/bin/hello", "backup": True}, "sync"),
    ({"type": "go", "source": "tools/hello/cmd/hello", "target": "~/.local/bin/hello"}, "dependencies"),
])
def test_the_manifest_refuses_a_go_sync_root_of_another_shape(machine: Machine, root: dict, kind: str) -> None:
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    assert validate_manifest(manifest) == []
    manifest["components"]["gohello"]["kind"] = kind
    manifest["components"]["gohello"]["sync_roots"][0] = root
    if kind == "dependencies":
        manifest["components"]["gohello"]["packages"] = {"mise": ["node"]}
    assert any("a go sync root of a sync component builds source tools/<unit>/cmd/<binary>" in issue
               for issue in validate_manifest(manifest))


def test_a_go_sync_root_implies_the_go_key_only_where_it_applies(machine: Machine) -> None:
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    lists = package_lists.load(machine.repo)
    assert package_lists.problems(lists, manifest) == []
    assert package_lists.selection(lists, manifest, ["gohello"], "linux")["mise"] == ["go"]
    manifest["components"]["gohello"]["sync_roots"][0]["platform"] = "darwin"
    assert package_lists.selection(lists, manifest, ["gohello"], "linux")["mise"] == []
    assert package_lists.selection(lists, manifest, ["gohello"], "darwin")["mise"] == ["go"]


def test_go_is_claimed_by_the_toolbelt_and_by_whoever_names_a_go_key(machine: Machine) -> None:
    # The pinned Go reaches every harness machine (agent-shell) and builds gopls (lsp-extra): a component naming a go:
    # key names go too, as one naming an npm: key names node.
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    lists = package_lists.load(machine.repo)
    assert "go" in package_lists.CORE_TOOLS
    for name in ("agent-shell", "lsp-extra"):
        assert "go" in manifest["components"][name]["packages"]["mise"], name
    manifest["components"]["lsp-extra"]["packages"]["mise"].remove("go")
    assert ("components.lsp-extra.packages.mise names go: keys without go, which builds them and mise installs first"
            in package_lists.problems(lists, manifest))
    manifest["components"]["agent-shell"]["packages"]["mise"].remove("go")
    assert "mise list entry go belongs to no component's packages" in package_lists.problems(lists, manifest)


def test_the_builder_refuses_a_package_that_is_no_units_command(tmp_path: Path) -> None:
    # go_build.build_go_binary is the engine's one builder (custom kinds call it through install_go_binary).
    for package in ("tools/hello", "./tools/hello/cmd/hello", "tools/hello/cmd/hello/../x", "internal/cli"):
        with pytest.raises(go_build.GoBuildError, match="not a Go command package"):
            go_build.build_go_binary(tmp_path / "go", tmp_path, package, tmp_path / "out", {})
