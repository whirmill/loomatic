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
import json
import os
import shutil
import stat
import subprocess
import tempfile
import tomllib
from collections.abc import Iterator
from pathlib import Path
from unittest import mock

import pytest

import bootstrap
import package_lists
import skill_selection
from bootstrap import BootstrapError, load_manifest
from bootstrap_manifest import validate_manifest
from bootstrap_platforms.linux import LinuxPlatform
from fixture_tree import copy_fixture_repo
from gate_python import python_dir

REPO = Path(__file__).resolve().parents[2]
# installer/mise.toml's go (the fixture copies the real file); read without failing the collection where it pins none.
GO_PIN = str(tomllib.loads((REPO / "installer/mise.toml").read_text(encoding="utf-8")).get("tools", {}).get("go", ""))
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
# Added only where a test needs it (it claims the go key, as agent-shell does).
GO_KEY_COMPONENT = """
[components.gokey]
kind = "dependencies"
label = "The go key alone (a test fixture)"
installed_marker = "~/.local/state/loomatic/gokey.installed"
description = "A fixture component naming the go key, with no Go command of its own (as agent-shell)."
consequences = ["Installs the pinned Go."]
packages = { brew = ["mise"], distro = ["mise"], mise = ["go"] }
targets = ["~/.local/state/loomatic/gokey.installed"]
"""
MAIN = 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println("hello from go") }\n'
# The fake go: `go mod download` records its proxy and fails offline when $FAKE_MODULES_MISSING is set, online when
# $FAKE_DOWNLOAD_FAILS is; a build records its argv, working directory and Go environment to $FAKE_LOG, and the file
# after -o gets $FAKE_BUILD.
FAKE_GO = """#!/bin/sh
if [ "$1" = mod ]; then
  printf 'go-mod %s proxy=%s flags=%s\\n' "$*" "${GOPROXY-unset}" "${GOFLAGS-unset}" >> "$FAKE_LOG"
  if [ "${GOPROXY-}" = off ] && [ -n "$FAKE_MODULES_MISSING" ]; then exit 1; fi
  if [ "${GOPROXY-}" != off ] && [ -n "$FAKE_DOWNLOAD_FAILS" ]; then exit 1; fi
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

    def install(self, *argv: str, components: str = "gohello", **extra: str) -> tuple[int, str]:
        output = io.StringIO()
        command = ["install", "--yes", "--home", str(self.home), "--components", components, "--dependencies", "none",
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

    def add_component(self, text: str) -> None:
        with (self.repo / "installer/manifest.toml").open("a", encoding="utf-8") as handle:
            handle.write(text)

    def recorded(self) -> list[str]:
        """The components the home's install record names."""
        record = self.home / ".local/state/loomatic/installed.json"
        return json.loads(record.read_text(encoding="utf-8")).get("components", []) if record.is_file() else []

    def app(self, *, skip_dependency_install: bool) -> bootstrap.BootstrapApp:
        """A BootstrapApp on this machine's fixture repository and home (call it under self.env())."""
        app = bootstrap.BootstrapApp(repo_root=self.repo, home=self.home,
                                     manifest=load_manifest(self.repo / "installer/manifest.toml"), dry_run=False)
        app.skip_dependency_install = skip_dependency_install
        return app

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


def test_the_configuration_only_sync_without_the_pinned_go_skips_only_the_go_commands_with_one_line(
        machine: Machine) -> None:
    # Owner decision (#308): the component's other files sync, marked and recorded as otherwise; only its Go commands
    # are skipped, one line naming the explicit install, and a former command stays in place.
    machine.target.parent.mkdir(parents=True)
    machine.target.write_text("the former hello\n", encoding="utf-8")
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]  # the other skipped package steps' convention: a line, and the run goes on
    lines = [line for line in output.splitlines() if "gohello" in line and "Go" in line]
    go = machine.root / f"mise/mise_data_dir/installs/go/{GO_PIN}/bin/go"
    assert lines == [f"[bootstrap] Configuration only: gohello: its Go commands hello not built: they build with the "
                     f"pinned Go {GO_PIN} (installer/mise.toml), which is not at {go}; an explicit install puts it "
                     "there: installer/sync.py install --yes --components gohello"], output[-3000:]
    assert (machine.home / ".local/share/hello/README").read_text(encoding="utf-8") == "hello\n"
    assert (machine.home / ".local/state/loomatic/gohello.installed").is_file() and "gohello" in machine.recorded()
    assert machine.target.read_text(encoding="utf-8") == "the former hello\n" and machine.backups() == []
    # No go ran (neither mise's nor the PATH's).
    assert machine.calls("go-") == [] and machine.calls("path-go") == [] and machine.calls("mise ") == []


def test_the_configuration_only_sync_without_the_modules_in_the_cache_skips_only_the_go_commands(
        machine: Machine) -> None:
    code, output = machine.install()
    assert code == 0, output[-3000:]
    assert machine.target.is_file() and not machine.target.is_symlink(), "no command built at ~/.local/bin/hello"
    (machine.home / ".local/share/hello/README").unlink()
    code, output = machine.install("--skip-dependency-install", FAKE_MODULES_MISSING="1", FAKE_BUILD="rebuilt")
    assert code == 0, output[-3000:]
    lines = [line for line in output.splitlines() if "gohello" in line and "Go" in line]
    assert lines == ["[bootstrap] Configuration only: gohello: its Go commands hello not built: the Go modules go.sum "
                     "pins are not all in the module cache, and this sync downloads nothing; an explicit install "
                     "downloads them: installer/sync.py install --yes --components gohello"], output[-3000:]
    assert machine.calls("go-mod ")[1:] == ["go-mod mod download proxy=off flags=-mod=readonly"]
    # The former build stays; the component's file syncs again.
    assert len(machine.calls("go-args ")) == 1 and machine.target.read_text(encoding="utf-8") == "fake binary\n"
    assert (machine.home / ".local/share/hello/README").read_text(encoding="utf-8") == "hello\n"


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
    ({"type": "go", "source": "tools/hello/hello", "target": "~/.local/bin/hello"}, "dependencies"),
    ({"type": "go", "source": "tools/hello/cmd/hello", "target": "/usr/local/bin/hello"}, "sync_worktrunk"),
])
def test_the_manifest_refuses_a_go_sync_root_of_another_shape(machine: Machine, root: dict, kind: str) -> None:
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    assert validate_manifest(manifest) == []
    manifest["components"]["gohello"]["kind"] = kind
    manifest["components"]["gohello"]["sync_roots"] = [root]
    if kind == "dependencies":
        manifest["components"]["gohello"]["packages"] = {"mise": ["node"]}
    assert any("a go sync root builds source tools/<unit>/cmd/<binary>" in issue
               for issue in validate_manifest(manifest))


@pytest.mark.parametrize("kind", ["dependencies", "sync_worktrunk"])
def test_a_component_of_another_kind_may_have_go_sync_roots_and_only_them(machine: Machine, kind: str) -> None:
    # The Go port's PR B (#308): a dependencies component's commands (agent-shell's focused-checks, browser-debug's
    # browser-session) and a custom kind's (worktrunk's wt-hydrate) are go sync roots; any other sync root of theirs
    # would be ignored by their sync, so the manifest refuses it.
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    component = manifest["components"]["gohello"]
    component["kind"] = kind
    component["packages"] = {"mise": ["node"]}
    component["sync_roots"] = component["sync_roots"][:1]
    assert validate_manifest(manifest) == []
    component["sync_roots"].append({"type": "file", "source": "tools/hello/README", "target": "~/README"})
    assert any(f"components.gohello.sync_roots: a {kind} component has only go sync roots" in issue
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
    # go_build.build_go_binary is the engine's one builder (custom kinds call it through install_go_binary). Imported
    # here: the module is new, and the other tests of this file must run (and fail by assertion) without it.
    import go_build
    for package in ("tools/hello", "./tools/hello/cmd/hello", "tools/hello/cmd/hello/../x", "internal/cli"):
        with pytest.raises(go_build.GoBuildError, match="not a Go command package"):
            go_build.build_go_binary(tmp_path / "go", tmp_path, package, tmp_path / "out", {})


# A go whose offline `go mod download` creates the module cache (GOENV=off: GOMODCACHE, else GOPATH's, else ~/go's),
# as the real one does before it finds a module missing, then fails; with $FAKE_CACHE_FILE it also writes that file
# under the cache.
CACHE_CREATING_GO = """#!/bin/sh
cache="${GOMODCACHE:-${GOPATH:-$HOME/go}/pkg/mod}"
mkdir -p "$cache/cache/download"
[ -z "$FAKE_CACHE_FILE" ] || : > "$cache/$FAKE_CACHE_FILE"
exit 1
"""


def test_the_offline_module_check_leaves_no_module_cache_it_created(tmp_path: Path) -> None:
    # #304 N1: on a machine without ~/go/pkg/mod (tests/repo's launcher test, a fresh home), the configuration-only
    # sync's check must not leave an empty module cache behind; a cache that was there, or one holding a file, stays.
    import go_build
    go = tmp_path / "go"
    go.write_text(CACHE_CREATING_GO, encoding="utf-8")
    go.chmod(0o755)
    home = tmp_path / "home"
    home.mkdir()
    base = {"PATH": os.environ.get("PATH", ""), "HOME": str(home)}
    for extra, created in (({}, home / "go"), ({"GOPATH": str(tmp_path / "gopath")}, tmp_path / "gopath"),
                           ({"GOMODCACHE": str(tmp_path / "a/b/mod")}, tmp_path / "a")):
        assert go_build.go_modules_cached(go, tmp_path, {**base, **extra}) is False
        assert not created.exists(), f"{created} left behind ({extra or 'the default ~/go/pkg/mod'})"
    existing = tmp_path / "existing-cache"
    existing.mkdir()
    assert go_build.go_modules_cached(go, tmp_path, {**base, "GOMODCACHE": str(existing)}) is False
    assert existing.is_dir() and (existing / "cache/download").is_dir()
    kept = tmp_path / "c/mod"
    assert go_build.go_modules_cached(go, tmp_path, {**base, "GOMODCACHE": str(kept), "FAKE_CACHE_FILE": "x"}) is False
    assert (kept / "x").is_file()


def test_an_explicit_install_naming_only_the_go_key_downloads_the_modules(machine: Machine) -> None:
    # No go sync root selected (as agent-shell, which every harness machine has): the explicit install still downloads
    # the modules go.sum pins, in its package step, right after mise installs the pinned Go.
    machine.add_component(GO_KEY_COMPONENT)
    code, output = machine.install(components="gokey")
    assert code == 0, output[-3000:]
    lines = [line for line in machine.log.read_text(encoding="utf-8").splitlines() if line.startswith(("mise ", "go-"))]
    assert lines == ["mise install --locked go", "go-mod mod download proxy=unset flags=-mod=readonly"]
    # The configuration-only sync downloads nothing.
    code, output = machine.install("--skip-dependency-install", components="gokey")
    assert code == 0, output[-3000:]
    assert len(machine.calls("go-mod ")) == 1


def test_a_failed_module_download_stops_the_explicit_install_before_any_configuration(machine: Machine) -> None:
    code, output = machine.install(FAKE_DOWNLOAD_FAILS="1")
    assert code == 1, output[-3000:]
    assert "bootstrap error: Command failed (1):" in output and " mod download" in output, output[-3000:]
    # Stopped in the package step: no configuration written (not even the hooks' Python link), nothing to roll back.
    assert "The install did not finish" not in output, output[-3000:]
    assert not (machine.home / ".local/lib/loomatic/python3").is_symlink()
    assert not machine.target.exists() and not (machine.home / ".local/share/hello").exists()
    assert machine.calls("go-args ") == [] and machine.recorded() == []


def test_a_component_that_is_only_go_commands_is_stopped_and_not_recorded_where_the_home_did_not_have_it(
        machine: Machine) -> None:
    # A component that is nothing but its Go commands (go_only, as discord) has nothing else to sync: without its Go
    # it is stopped whole, and a home that did not have it does not record it (#320).
    manifest = machine.repo / "installer/manifest.toml"
    readme = ('\n[[components.gohello.sync_roots]]\ntype = "file"\nsource = "tools/hello/README"\n'
              'target = "~/.local/share/hello/README"\n')
    assert manifest.read_text(encoding="utf-8").count(readme) == 1
    manifest.write_text(manifest.read_text(encoding="utf-8").replace(readme, ""), encoding="utf-8")
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert "Configuration only: gohello not synced: its Go commands build with the pinned Go" in output, output[-3000:]
    assert "gohello" not in machine.recorded()
    assert not (machine.home / ".local/state/loomatic/gohello.installed").exists()
    # One the home has stays recorded while a sync cannot build it (its last build stays in place).
    code, output = machine.install()
    assert code == 0, output[-3000:]
    assert "gohello" in machine.recorded()
    shutil.rmtree(machine.root / "mise/mise_data_dir/installs/go")
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert "gohello not synced" in output and "gohello" in machine.recorded()
    assert machine.target.is_file()


def test_a_custom_kinds_go_command_cannot_skip_the_readiness_check(machine: Machine) -> None:
    # install_go_binary checks go_ready itself: on the configuration-only sync, modules missing from the cache or no
    # pinned Go skip the component's Go commands with its one line (once per run), build nothing and report False;
    # the component itself is not stopped (it has other files: not go_only).
    code, output = machine.install()
    assert code == 0, output[-3000:]
    machine.target.unlink()
    builds = len(machine.calls("go-args "))

    def calls(**extra: str) -> tuple[list[bool], set[str], list[str]]:
        with mock.patch.dict(os.environ, machine.env(**extra), clear=True), \
                mock.patch("bootstrap_app.selection.detect_platform", return_value=linux()):
            app = machine.app(skip_dependency_install=True)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                results = [app.install_go_binary("gohello", "tools/hello/cmd/hello", machine.target) for _ in range(2)]
        return results, app.stopped_components, [line for line in output.getvalue().splitlines()
                                                 if "gohello" in line and "not built" in line]

    results, stopped, lines = calls(FAKE_MODULES_MISSING="1")
    assert (results, stopped) == ([False, False], set())
    assert lines == ["[bootstrap] Configuration only: gohello: its Go commands hello not built: the Go modules go.sum "
                     "pins are not all in the module cache, and this sync downloads nothing; an explicit install "
                     "downloads them: installer/sync.py install --yes --components gohello"]
    shutil.rmtree(machine.root / "mise/mise_data_dir/installs/go")
    results, stopped, lines = calls()
    assert (results, stopped) == ([False, False], set())
    assert lines == [
        f"[bootstrap] Configuration only: gohello: its Go commands hello not built: they build with the pinned Go "
        f"{GO_PIN} (installer/mise.toml), which is not at "
        f"{machine.root / f'mise/mise_data_dir/installs/go/{GO_PIN}/bin/go'}; an explicit install puts it there: "
        "installer/sync.py install --yes --components gohello"]
    assert len(machine.calls("go-args ")) == builds and machine.calls("path-go") == [] and not machine.target.exists()


def test_a_same_bytes_command_that_is_not_executable_is_replaced(machine: Machine) -> None:
    code, output = machine.install()
    assert code == 0, output[-3000:]
    machine.target.chmod(0o644)
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert f"{machine.target} is current" not in output
    assert stat.S_IMODE(machine.target.stat().st_mode) == 0o755
    assert machine.target.read_text(encoding="utf-8") == "fake binary\n"


def test_a_go_sync_root_implies_mise_from_the_platforms_system_list(machine: Machine) -> None:
    # The implied go key needs mise: the Brewfile's on macOS, linux-packages.txt's on Linux (as a component naming a
    # mise key declares it), so a fresh machine without mise gets it (or the PENDING line) instead of an error.
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    lists = package_lists.load(machine.repo)
    assert package_lists.selection(lists, manifest, ["gohello"], "linux") == {
        "brew": [], "distro": ["mise"], "mise": ["go"], "uv": []}
    assert package_lists.selection(lists, manifest, ["gohello"], "darwin") == {
        "brew": ["mise"], "distro": [], "mise": ["go"], "uv": []}
    manifest["components"]["gohello"]["sync_roots"][0]["platform"] = "darwin"
    assert package_lists.selection(lists, manifest, ["gohello"], "linux") == {
        "brew": [], "distro": [], "mise": [], "uv": []}


# A dependencies component with a go sync root (as agent-shell's focused-checks and browser-debug's browser-session).
GO_TOOL_COMPONENT = """
[components.gotool]
kind = "dependencies"
label = "A Go command of a dependencies component (a test fixture)"
installed_marker = "~/.local/state/loomatic/gotool.installed"
description = "A fixture dependencies component whose only file is a Go command."
consequences = ["Installs the pinned Go and builds ~/.local/bin/gotool."]
packages = { brew = ["mise"], distro = ["mise"], mise = ["go"] }
targets = ["~/.local/bin/gotool", "~/.local/state/loomatic/gotool.installed"]

[[components.gotool.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/gotool"
"""


def test_a_dependencies_components_go_command_is_built_on_every_sync_where_the_home_has_it(machine: Machine) -> None:
    # #308: its packages install only on the explicit install, its Go command on every sync (code arrives with every
    # merge); a home without the component gets nothing of it from a configuration-only sync, not even a line about Go.
    machine.add_component(GO_TOOL_COMPONENT)
    target, marker = machine.home / ".local/bin/gotool", machine.home / ".local/state/loomatic/gotool.installed"
    code, output = machine.install("--skip-dependency-install", components="gotool")
    assert code == 0, output[-3000:]
    assert "gotool syncs no files; its packages are skipped on a configuration-only run" in output
    assert "gotool not synced" not in output and machine.calls("go-") == []
    assert not target.exists() and not marker.exists() and "gotool" not in machine.recorded()
    code, output = machine.install(components="gotool")
    assert code == 0, output[-3000:]
    assert target.read_text(encoding="utf-8") == "fake binary\n" and marker.is_file()
    assert "gotool" in machine.recorded()
    code, output = machine.install("--skip-dependency-install", components="gotool", FAKE_BUILD="rebuilt binary")
    assert code == 0, output[-3000:]
    assert "gotool builds only its Go commands; its packages are skipped on a configuration-only run" in output
    assert target.read_text(encoding="utf-8") == "rebuilt binary\n"
    # Without the pinned Go, the home keeps its last build and the component stays marked and recorded.
    shutil.rmtree(machine.root / "mise/mise_data_dir/installs/go")
    marker.unlink()
    code, output = machine.install("--skip-dependency-install", components="gotool")
    assert code == 0, output[-3000:]
    assert "Configuration only: gotool: its Go commands gotool not built: they build with the pinned Go" in output
    assert target.read_text(encoding="utf-8") == "rebuilt binary\n" and "gotool" in machine.recorded()


def test_worktrunks_wt_hydrate_is_its_go_sync_roots_build_and_the_former_launcher_moves_to_the_backup(
        machine: Machine) -> None:
    # A custom kind's go sync root (#308): the worktrunk component syncs its managed files, then builds wt-hydrate;
    # the former Python launcher there moves to the run's backup. Without the pinned Go, its files still sync and it
    # is recorded (owner decision): only wt-hydrate is skipped, the former launcher left in place.
    hydrate, config = machine.home / ".local/bin/wt-hydrate", machine.home / ".config/worktrunk/config.toml"
    # The fake mise links no wt: the component's own package (Worktrunk) is not under test here.
    manifest = machine.repo / "installer/manifest.toml"
    packages = 'packages = { mise = ["aqua:max-sixty/worktrunk"], brew = ["mise"], distro = ["mise"] }'
    assert manifest.read_text(encoding="utf-8").count(packages) == 1
    manifest.write_text(manifest.read_text(encoding="utf-8").replace(packages, 'packages = { distro = ["mise"] }'),
                        encoding="utf-8")
    hydrate.parent.mkdir(parents=True)
    former = "#!/usr/bin/env python3\n# the former wt-hydrate launcher\n"
    hydrate.write_text(former, encoding="utf-8")
    code, output = machine.install("--skip-dependency-install", components="worktrunk")
    assert code == 0, output[-3000:]
    assert [line for line in output.splitlines() if "worktrunk" in line and "not built" in line] == [
        f"[bootstrap] Configuration only: worktrunk: its Go commands wt-hydrate not built: they build with the pinned "
        f"Go {GO_PIN} (installer/mise.toml), which is not at "
        f"{machine.root / f'mise/mise_data_dir/installs/go/{GO_PIN}/bin/go'}; an explicit install puts it there: "
        "installer/sync.py install --yes --components worktrunk"]
    assert hydrate.read_text(encoding="utf-8") == former and config.is_file() and "worktrunk" in machine.recorded()
    code, output = machine.install(components="worktrunk")
    assert code == 0, output[-3000:]
    assert hydrate.read_text(encoding="utf-8") == "fake binary\n" and not hydrate.is_symlink()
    assert stat.S_IMODE(hydrate.stat().st_mode) == 0o755 and config.is_file()
    [args] = [line for line in machine.calls("go-args ") if "wt-hydrate" in line]
    assert args.endswith(" ./tools/helpers/cmd/wt-hydrate")
    backups = [path for path in machine.home.rglob("wt-hydrate") if "backups" in str(path)]
    assert [path.read_text(encoding="utf-8") for path in backups] == [former]
    assert "worktrunk" in machine.recorded()


def test_the_git_components_forge_task_is_its_go_sync_roots_build_and_its_other_files_sync_without_go(
        machine: Machine) -> None:
    # #307: the git component builds ~/.local/bin/forge-task (the forge-pr-workflow skill's command and the remote
    # post-merge watchdog) beside git-ff-default (#310: a link to the loomux binary it builds). Without the pinned Go,
    # its configuration and scripts still sync and it is recorded (owner decision, #308): only its Go commands are
    # skipped, a former file left in place.
    forge, gitconfig = machine.home / ".local/bin/forge-task", machine.home / ".gitconfig"
    # The component's own package (git, a distro one) is not under test here: a pacman that has every package.
    (machine.bin / "pacman").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
    (machine.bin / "pacman").chmod(0o755)
    forge.parent.mkdir(parents=True)
    former = "#!/bin/sh\n# a former forge-task\n"
    forge.write_text(former, encoding="utf-8")
    code, output = machine.install("--skip-dependency-install", components="git")
    assert code == 0, output[-3000:]
    assert [line for line in output.splitlines() if "git:" in line and "not built" in line] == [
        f"[bootstrap] Configuration only: git: its Go commands loomux, git-ff-default, forge-task not built: they "
        f"build with the pinned "
        f"Go {GO_PIN} (installer/mise.toml), which is not at "
        f"{machine.root / f'mise/mise_data_dir/installs/go/{GO_PIN}/bin/go'}; an explicit install puts it there: "
        "installer/sync.py install --yes --components git"]
    assert forge.read_text(encoding="utf-8") == former and "git" in machine.recorded()
    assert gitconfig.read_bytes() == (machine.repo / "dotfiles/git/.gitconfig").read_bytes()
    assert (machine.home / ".local/bin/agent-aware-ssh-sign").is_file()
    assert not (machine.home / ".local/bin/git-ff-default").exists()  # no link without its binary
    # The explicit install brings the pinned Go (the git component's implied go key) and builds forge-task.
    code, output = machine.install(components="git")
    assert code == 0, output[-3000:]
    assert machine.calls("mise install --locked") == ["mise install --locked go"]
    assert forge.read_text(encoding="utf-8") == "fake binary\n" and not forge.is_symlink()
    assert stat.S_IMODE(forge.stat().st_mode) == 0o755
    [args] = [line for line in machine.calls("go-args ") if "forge-task" in line]
    assert args.endswith(" ./tools/forge/cmd/forge-task")
    [args] = [line for line in machine.calls("go-args ") if "/loomux " in line]
    assert args.endswith(" ./tools/loomux/cmd/loomux")
    assert os.readlink(machine.home / ".local/bin/git-ff-default") == "loomux"
    assert [path.read_text(encoding="utf-8") for path in machine.home.rglob("forge-task")
            if "backups" in str(path)] == [former]
    # Every later sync rebuilds it (code arrives with every merge).
    code, output = machine.install("--skip-dependency-install", components="git", FAKE_BUILD="rebuilt binary")
    assert code == 0, output[-3000:]
    assert forge.read_text(encoding="utf-8") == "rebuilt binary\n" and "git" in machine.recorded()


def test_the_engram_components_commands_are_its_go_sync_roots_builds_and_the_former_launchers_move_to_the_backup(
        machine: Machine) -> None:
    # #306: the engram-memory component (a custom kind) syncs its skill copies and hooks, then builds agent-memory, its
    # pi-memory alias (the same package) and agent-memory-hook. Without the pinned Go they are skipped with one line
    # and the former Python launchers stay; the explicit install brings the Go, builds them and moves those launchers
    # to the run's backup.
    bin_dir = machine.home / ".local/bin"
    bin_dir.mkdir(parents=True)
    former = {name: f"#!/bin/sh\n# the former {name} launcher\n" for name in ("agent-memory", "pi-memory")}
    for name, text in former.items():
        (bin_dir / name).write_text(text, encoding="utf-8")
    code, output = machine.install("--skip-dependency-install", components="engram-memory")
    assert code == 0, output[-3000:]
    assert [line for line in output.splitlines() if "engram-memory:" in line and "not built" in line] == [
        f"[bootstrap] Configuration only: engram-memory: its Go commands agent-memory, pi-memory, agent-memory-hook "
        f"not built: they build with the pinned Go {GO_PIN} (installer/mise.toml), which is not at "
        f"{machine.root / f'mise/mise_data_dir/installs/go/{GO_PIN}/bin/go'}; an explicit install puts it there: "
        "installer/sync.py install --yes --components engram-memory"]
    assert {name: (bin_dir / name).read_text(encoding="utf-8") for name in former} == former
    assert not (bin_dir / "agent-memory-hook").exists() and "engram-memory" in machine.recorded()
    assert (machine.home / ".claude/skills/engram-memory/SKILL.md").is_file()
    code, output = machine.install(components="engram-memory")
    assert code == 0, output[-3000:]
    assert machine.calls("mise install --locked") == ["mise install --locked go"]
    for name in ("agent-memory", "pi-memory", "agent-memory-hook"):
        assert (bin_dir / name).read_text(encoding="utf-8") == "fake binary\n" and not (bin_dir / name).is_symlink()
        assert stat.S_IMODE((bin_dir / name).stat().st_mode) == 0o755, name
    built = {line.split(" -o ")[1].split()[0].rsplit("/", 1)[1]: line.rsplit(" ", 1)[1]
             for line in machine.calls("go-args ")}
    assert built == {"agent-memory": "./tools/engram/cmd/agent-memory", "pi-memory": "./tools/engram/cmd/agent-memory",
                     "agent-memory-hook": "./tools/engram/cmd/agent-memory-hook"}
    backups = {path.name: path.read_text(encoding="utf-8") for path in machine.home.rglob("*-memory")
               if "backups" in str(path)}
    assert backups == former
    assert "engram-memory" in machine.recorded()


LINKED_COMPONENT = """
[components.golinked]
kind = "sync"
label = "Go hello under several names (a test fixture)"
installed_marker = "~/.local/state/loomatic/golinked.installed"
description = "A fixture component with a multi-call Go command."
consequences = ["Builds ~/.local/bin/hello with the pinned Go and links hi and hey to it."]
targets = ["~/.local/bin/hello", "~/.local/bin/hi", "~/.local/bin/hey"]

[[components.golinked.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/hello"
links = ["~/.local/bin/hi", "~/.local/bin/hey"]

[[components.golinked.sync_roots]]
type = "file"
source = "tools/hello/README"
target = "~/.local/share/hello/README"
"""


def test_a_go_sync_roots_links_are_managed_symlinks_made_only_once_its_binary_is_built(machine: Machine) -> None:
    # The coordinator's decision for loomux (#310): a go sync root builds one binary and links its other command names
    # to it (`links`), managed: a former launcher or another file at a link path moves to the run's backup, a correct
    # link is left alone, and without the pinned Go nothing is built or linked (the former commands stay, no link
    # ever dangles).
    machine.add_component(LINKED_COMPONENT)
    bin_dir = machine.home / ".local/bin"
    bin_dir.mkdir(parents=True)
    former = {"hi": "#!/bin/sh\n# the former hi launcher\n", "hey": "#!/bin/sh\n# the former hey launcher\n"}
    for name, text in former.items():
        (bin_dir / name).write_text(text, encoding="utf-8")
    code, output = machine.install("--skip-dependency-install", components="golinked")
    assert code == 0, output[-3000:]
    assert [line for line in output.splitlines() if "not synced" in line or "not built" in line] == [
        f"[bootstrap] Configuration only: golinked: its Go commands hello, hi, hey not built: they build with the "
        f"pinned Go {GO_PIN} (installer/mise.toml), which is not at "
        f"{machine.root / f'mise/mise_data_dir/installs/go/{GO_PIN}/bin/go'}; "
        "an explicit install puts it there: installer/sync.py install --yes --components golinked"]
    # Its other files sync (like the mux component's): only the binary and its links wait for the Go.
    assert (machine.home / ".local/share/hello/README").is_file()
    assert {name: (bin_dir / name).read_text(encoding="utf-8") for name in former} == former
    assert not any((bin_dir / name).is_symlink() for name in former) and not (bin_dir / "hello").exists()
    # The explicit install builds the binary once, then links each name to it; the former launchers go to the backup.
    code, output = machine.install(components="golinked")
    assert code == 0, output[-3000:]
    assert len(machine.calls("go-args ")) == 1
    assert (bin_dir / "hello").read_text(encoding="utf-8") == "fake binary\n" and not (bin_dir / "hello").is_symlink()
    for name in former:
        assert (bin_dir / name).is_symlink() and os.readlink(bin_dir / name) == "hello", name
        assert f"Linking {bin_dir / name} to hello" in output
    backups = {path.name: path.read_text(encoding="utf-8") for path in machine.home.rglob("h*")
               if "backups" in str(path) and path.name in former}
    assert backups == former
    # A repeat leaves the correct links alone; a link elsewhere, or a copy, is replaced and backed up as it was.
    (bin_dir / "hey").unlink()
    (bin_dir / "hey").symlink_to("/elsewhere/hey")
    code, output = machine.install("--skip-dependency-install", components="golinked")
    assert code == 0, output[-3000:]
    assert f"{bin_dir / 'hi'} is current (a link to hello)" in output
    assert f"Linking {bin_dir / 'hey'} to hello" in output and os.readlink(bin_dir / "hey") == "hello"
    assert [os.readlink(path) for path in machine.home.rglob("hey") if "backups" in str(path) and path.is_symlink()] \
        == ["/elsewhere/hey"]
    assert "golinked" in machine.recorded()


@pytest.mark.parametrize("links", [[], "~/.local/bin/hi", ["~/.local/share/hi"], ["~/.local/bin/hello"],
                                   ["~/.local/bin/hi", "~/.local/bin/hi"], ["hi"], [1]])
def test_a_go_sync_roots_links_must_be_other_names_in_its_targets_directory(links: object) -> None:
    root = {"type": "go", "source": "tools/hello/cmd/hello", "target": "~/.local/bin/hello", "links": links}
    manifest = load_manifest(REPO / "installer/manifest.toml")
    manifest["components"]["golinked"] = {"kind": "sync", "label": "x", "description": "x", "consequences": ["x"],
                                          "targets": [], "sync_roots": [root]}
    assert any("the links of the go sync root '~/.local/bin/hello'" in issue for issue in validate_manifest(manifest))


def test_the_mux_components_loomux_binary_and_its_command_names(machine: Machine) -> None:
    # #310: the mux component builds ~/.local/bin/loomux and links lane, lane-heavy, loomux-job, loomux-service and,
    # for one release, mux, mux-job and mux-service to it; the former Python launchers move to the run's backup.
    bin_dir = machine.home / ".local/bin"
    bin_dir.mkdir(parents=True)
    names = ("lane", "lane-heavy", "loomux-job", "loomux-service", "mux", "mux-job", "mux-service")
    former = {name: f"#!/usr/bin/env python3\n# the former {name} launcher\n"
              for name in ("lane", "lane-heavy", "mux", "mux-job", "mux-service")}
    for name, text in former.items():
        (bin_dir / name).write_text(text, encoding="utf-8")
    code, output = machine.install("--skip-dependency-install", components="mux")
    assert code == 0, output[-3000:]
    assert {name: (bin_dir / name).read_text(encoding="utf-8") for name in former} == former
    assert not (bin_dir / "loomux").exists() and not (bin_dir / "loomux-job").exists()
    code, output = machine.install(components="mux")
    assert code == 0, output[-3000:]
    [args] = machine.calls("go-args ")
    assert args.endswith(" ./tools/loomux/cmd/loomux") and " -o " in args
    assert (bin_dir / "loomux").read_text(encoding="utf-8") == "fake binary\n"
    assert {name: os.readlink(bin_dir / name) for name in names} == dict.fromkeys(names, "loomux")
    backups = {path.name: path.read_text(encoding="utf-8") for path in machine.home.rglob("*")
               if "backups" in str(path) and path.is_file() and path.name in former}
    assert backups == former
    assert "mux" in machine.recorded()


def test_a_runs_go_directory_the_home_has_stays_until_its_go_command_builds(machine: Machine) -> None:
    # #310 (Herdr's plugins): a dir sync root whose files run the component's Go command (runs_go) is left as the home
    # has it while a sync cannot build that command, so its former files keep working; a home without it gets it; the
    # first run that builds the command replaces it (delete = true: the former files move to the run's backup).
    machine.add_component('\n[[components.gohello.sync_roots]]\ntype = "dir"\nsource = "tools/hello/plugin"\n'
                          'target = "~/.local/share/hello/plugin"\ndelete = true\nruns_go = true\n')
    (machine.repo / "tools/hello/plugin").mkdir()
    (machine.repo / "tools/hello/plugin/plugin.toml").write_text("runs hello\n", encoding="utf-8")
    plugin = machine.home / ".local/share/hello/plugin"
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert sorted(path.name for path in plugin.iterdir()) == ["plugin.toml"], "a home without it gets it"
    (plugin / "plugin.toml").write_text("runs the former plugin.py\n", encoding="utf-8")
    (plugin / "plugin.py").write_text("# the former plugin\n", encoding="utf-8")
    code, output = machine.install("--skip-dependency-install")
    assert code == 0, output[-3000:]
    assert f"[bootstrap] {plugin} stays as it is: its files run hello, not built" in output.splitlines()
    assert {path.name: path.read_text(encoding="utf-8") for path in plugin.iterdir()} == {
        "plugin.toml": "runs the former plugin.py\n", "plugin.py": "# the former plugin\n"}
    code, output = machine.install()
    assert code == 0, output[-3000:]
    assert machine.target.read_text(encoding="utf-8") == "fake binary\n"
    assert {path.name: path.read_text(encoding="utf-8") for path in plugin.iterdir()} == {"plugin.toml": "runs hello\n"}
    assert "stays as it is" not in output


@pytest.mark.parametrize("root", [
    {"type": "file", "source": "tools/hello/README", "target": "~/.local/share/hello/README", "runs_go": True},
    {"type": "dir", "source": "tools/hello", "target": "~/.local/share/hello", "runs_go": "yes"},
])
def test_the_manifest_refuses_runs_go_elsewhere_than_a_dir_sync_root_of_a_component_with_go(
        machine: Machine, root: dict) -> None:
    manifest = load_manifest(machine.repo / "installer/manifest.toml")
    manifest["components"]["gohello"]["sync_roots"].append(root)
    assert any("runs_go = true is a dir sync root's of a component with a go sync root" in issue
               for issue in validate_manifest(manifest))
    manifest["components"]["gohello"]["sync_roots"] = [
        {"type": "dir", "source": "tools/hello", "target": "~/.local/share/hello", "runs_go": True}]
    assert any("runs_go = true is a dir sync root's of a component with a go sync root" in issue
               for issue in validate_manifest(manifest))


def add_hello_skill(machine: Machine) -> Path:
    """An optional skill, hello, bound to the gohello component (skills/selection.toml); its Claude copy's path."""
    with (machine.repo / "skills/selection.toml").open("a", encoding="utf-8") as handle:
        handle.write('\n[optional.hello]\ncomponent = "gohello"\nfiles = ["SKILL.md"]\n')
    (machine.repo / "skills/hello").mkdir()
    (machine.repo / "skills/hello/SKILL.md").write_text(
        "---\nname: hello\ndescription: A fixture skill bound to the gohello component.\n---\n\n# Hello\n",
        encoding="utf-8")
    return machine.home / ".claude/skills/hello/SKILL.md"


def put_pinned_go(machine: Machine) -> None:
    """The pinned Go under mise's installs, as an explicit install's package step puts it (the fake mise), without an
    explicit install of gohello: that one would also sync every installed harness its newly enabled skill reaches
    (skill_dependents), and the fake mise cannot install Claude's toolbelt."""
    subprocess.run([str(machine.bin / "mise"), "install", "--locked", "go"], env=machine.env(), check=True)


def test_a_component_whose_go_commands_are_skipped_brings_its_skill_only_where_the_home_had_it(
        machine: Machine) -> None:
    # Owner decision (#308): no optional skill without its command. A home that did not have the component gets its
    # files and record but not its skill while its Go commands cannot be built; once built, the skill comes, and a
    # later run that cannot build them keeps it (the home has the component, and its former command).
    skill = add_hello_skill(machine)
    code, output = machine.install("--skip-dependency-install", components="claude,gohello")
    assert code == 0, output[-3000:]
    assert "Configuration only: gohello: its Go commands hello not built" in output, output[-3000:]
    assert (machine.home / ".local/share/hello/README").is_file() and "gohello" in machine.recorded()
    assert not skill.exists() and (machine.home / ".claude/skills/implementation/SKILL.md").is_file()
    put_pinned_go(machine)
    code, output = machine.install("--skip-dependency-install", components="claude,gohello")
    assert code == 0, output[-3000:]
    assert skill.is_file() and machine.target.read_text(encoding="utf-8") == "fake binary\n"
    shutil.rmtree(machine.root / "mise/mise_data_dir/installs/go")
    code, output = machine.install("--skip-dependency-install", components="claude,gohello")
    assert code == 0, output[-3000:]
    assert "Configuration only: gohello: its Go commands hello not built" in output, output[-3000:]
    assert skill.is_file() and machine.target.read_text(encoding="utf-8") == "fake binary\n"


def go_skipped_record(machine: Machine) -> list[str]:
    """The components the home's install record lists as recorded without their Go commands."""
    record = machine.home / ".local/state/loomatic/installed.json"
    return json.loads(record.read_text(encoding="utf-8")).get("go_skipped", []) if record.is_file() else []


@pytest.mark.parametrize("components", ["claude,gohello", "gohello,claude"])
def test_a_skipped_components_skill_stays_off_in_either_order_and_on_every_run_until_its_command_is_built(
        machine: Machine, components: str) -> None:
    # Review of #322 (M2): the skill of a component whose Go commands were skipped on a home that did not have it
    # stays off whatever the order of the components (its sync marks it before a later harness syncs) and on every
    # later run that still cannot build them (the record lists it under go_skipped), the harness synced alone
    # included; the run that builds its commands brings the skill and clears the entry.
    skill = add_hello_skill(machine)
    for _ in range(2):
        code, output = machine.install("--skip-dependency-install", components=components)
        assert code == 0, output[-3000:]
        assert "Configuration only: gohello: its Go commands hello not built" in output, output[-3000:]
        assert (machine.home / ".local/state/loomatic/gohello.installed").is_file() and "gohello" in machine.recorded()
        assert not skill.exists() and not machine.target.exists(), output[-3000:]
        assert (machine.home / ".claude/skills/implementation/SKILL.md").is_file()
        assert "hello" not in skill_selection.enabled_optional(machine.repo, machine.home)
    assert go_skipped_record(machine) == ["gohello"]
    code, output = machine.install("--skip-dependency-install", components="claude")
    assert code == 0, output[-3000:]
    assert not skill.exists() and go_skipped_record(machine) == ["gohello"]
    # An explicit install of gohello alone would bring the skill: it reaches the installed Claude harness.
    with mock.patch.dict(os.environ, machine.env(), clear=True), \
            mock.patch("bootstrap_app.selection.detect_platform", return_value=linux()):
        assert machine.app(skip_dependency_install=False).skill_dependents(["gohello"], False) == ["claude"]
    put_pinned_go(machine)
    code, output = machine.install("--skip-dependency-install", components="gohello")  # builds the command
    assert code == 0, output[-3000:]
    assert machine.target.read_text(encoding="utf-8") == "fake binary\n" and go_skipped_record(machine) == []
    assert "hello" in skill_selection.enabled_optional(machine.repo, machine.home)
    code, output = machine.install("--skip-dependency-install", components="claude")
    assert code == 0, output[-3000:]
    assert skill.is_file()


@pytest.mark.parametrize("had", [False, True], ids=["fresh-home", "home-has-the-component"])
def test_an_explicit_install_without_the_pinned_go_fails_before_any_configuration(machine: Machine, had: bool) -> None:
    # Review of #322 (M1): mise is there (nothing pending) but leaves no pinned Go; the explicit install fails before
    # it writes any configuration, also on a home that already has the component (whose readiness go_unready skips).
    readme, marker = machine.home / ".local/share/hello/README", machine.home / ".local/state/loomatic/gohello.installed"
    if had:
        code, output = machine.install("--skip-dependency-install")
        assert code == 0, output[-3000:]
        assert "gohello" in machine.recorded() and marker.is_file()
        # What the explicit install would write again first (its configuration starts with the hooks' Python link).
        readme.unlink()
        (machine.home / ".local/lib/loomatic/python3").unlink()
    record = machine.home / ".local/state/loomatic/installed.json"
    before = record.read_bytes() if had else None
    (machine.bin / "mise").write_text('#!/bin/sh\nprintf \'mise %s\\n\' "$*" >> "$FAKE_LOG"\nexit 0\n',
                                      encoding="utf-8")
    code, output = machine.install()
    assert code == 1, output[-3000:]
    go = machine.root / f"mise/mise_data_dir/installs/go/{GO_PIN}/bin/go"
    assert (f"bootstrap error: gohello's Go commands need the pinned Go {GO_PIN} at {go}: installer/sync.py install "
            "--yes --components gohello installs it (mise install --locked)") in output, output[-3000:]
    assert "The install did not finish" not in output, output[-3000:]
    assert any(" install " in line and "go" in line.split() for line in machine.calls("mise ")), machine.calls("mise ")
    assert not readme.exists() and not (machine.home / ".local/lib/loomatic/python3").is_symlink()
    assert machine.calls("go-") == [] and not machine.target.exists()
    assert (record.read_bytes() if had else record.exists()) == (before if had else False)
