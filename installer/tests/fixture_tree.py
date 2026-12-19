"""The fixture repository the installer suites install from (#228, stage 17): never the checkout's own trees.

A fixture repository holds the unit itself (installer/: the engine, manifest, profiles, probes and package lists,
without its tests), the runtime code the engine loads from the members its manifest `uses` (installer/pyproject.toml:
the GPU kits' install spec and kit files its kit planner reads (tools/gpu), the mux sources its mux component installs and `mux backend set`'s editor it
loads), the minimal copy of the trees it installs from under fixtures/tree (dotfiles, skills, contracts, tools,
pi-packages: small stand-ins with the shape the engine reads) and, for every other source the manifest names, a stub
of its type. So a change to dotfiles, skills, contracts, pi-packages or the other tools runs pr-gate's checks of the
real trees (tests/repo) and not the installer's unit.

fixture_repo() is one shared, read-only tree per test process; copy_fixture_repo(destination) a writable one. With
LOOMATIC_INSTALLER_TREES=checkout, fixture_repo() is the checkout itself: pr-gate reruns the suites whose assertions
hold for the real trees too (tests/repo/test_installer_real_trees.py), so their checks of the real baselines (models,
billing settings, skill selection, ...) stay in CI. A fixture file such a suite asserts on keeps those values.
"""
from __future__ import annotations

import atexit
import os
import shutil
import subprocess
import tempfile
import tomllib
from pathlib import Path
from typing import Any

TESTS = Path(__file__).resolve().parent
INSTALLER = TESTS.parent
CHECKOUT = INSTALLER.parent
TREE = TESTS / "fixtures/tree"
# The members' runtime code the engine loads (installer/pyproject.toml's uses): imported, run by the probes or
# installed as is. Everything else outside installer/ comes from TREE or a stub.
USES = ("tools/gpu", "tools/mux/bin", "tools/mux/lib", "tools/mux/herdr-plugins")
# The rest of its closure the engine reads (tests/repo/test_ci_paths.py): the Python pin it installs, and the test kit
# whose lane markers its probes import.
CLOSURE = (".python-version", "tests/testkit/src")
IGNORE = shutil.ignore_patterns("tests", "__pycache__", ".pytest_cache", "node_modules", "*.pyc")
STUB = "# A fixture stub (installer/tests/fixture_tree.py): the installer copies it, nothing runs it.\n"
# An executable's stub keeps an interpreter line, as every real one has (#244): without it, running the installed
# copy fails with ENOEXEC (Exec format error) in place of the stub's own exit, and only on the platform whose
# sync roots install it.
EXECUTABLE_STUB = f"#!/bin/sh\n{STUB}echo \"fixture stub $0: nothing runs it\" >&2\nexit 1\n"
# A go sync root's source (a command package, the Go port's, #303) stubs as a main package of its own, in the fixture's
# Go module (a go.mod written once): a Go build of it succeeds, and the built command fails like an executable stub.
GO_STUB = ('// A fixture stub (installer/tests/fixture_tree.py): the installer builds it, nothing runs it.\npackage main\n\n'
           'import "os"\n\nfunc main() {\n\tos.Stderr.WriteString("fixture stub: nothing runs it\\n")\n\tos.Exit(1)\n}\n')
GO_MOD_STUB = "module github.com/whirmill/loomatic\n\ngo 1.21\n"

# The switch to the checkout's own trees (tests/repo/test_installer_real_trees.py).
TREES = "LOOMATIC_INSTALLER_TREES"
_shared: Path | None = None


def sources(repo: Path) -> list[tuple[Path, str, bool]]:
    """Every source the installer reads from repo, as (path, "file" or "dir", executable): the manifest's sync roots
    and the files the engine's own tables name (the Pi whitelist and packages, the memory CLI and its skill, the
    orchestration skill: generated, so the checkout keeps one copy of each skill)."""
    import engram_config
    import orchestration_config
    import pi_config
    import skill_selection

    manifest = tomllib.loads((repo / "installer/manifest.toml").read_text(encoding="utf-8"))
    found = [(repo / root["source"], root.get("type", "file"), root["target"].startswith("~/.local/bin/"))
             for component in manifest.get("components", {}).values() for root in component.get("sync_roots", [])]
    optional = tuple(skill_selection.load(repo).optional)
    found += [(source, "file", target.parent.name == "bin")
              for source, target, _ in pi_config.source_roots(repo, repo / "home", optional)]
    found += [(repo / source, "file", bool(mode & 0o111)) for source, _, mode in engram_config.FILES]
    found += [(repo / orchestration_config.SKILL, "file", False), (repo / engram_config.SKILL_SOURCE, "file", False)]
    return found


def copy_fixture_repo(destination: Path) -> Path:
    """Build a fixture repository at destination (created; its parent must exist) and return it."""
    destination.mkdir()
    shutil.copytree(INSTALLER, destination / "installer",
                    ignore=shutil.ignore_patterns("tests", "__pycache__", ".pytest_cache", "*.pyc"))
    for relative in USES:
        shutil.copytree(CHECKOUT / relative, destination / relative, ignore=IGNORE, symlinks=True)
    for relative in CLOSURE:
        if (CHECKOUT / relative).is_dir():
            shutil.copytree(CHECKOUT / relative, destination / relative, ignore=IGNORE)
        else:
            shutil.copy2(CHECKOUT / relative, destination / relative)
    shutil.copytree(TREE, destination, dirs_exist_ok=True, symlinks=True)
    import render_contracts

    # The committed renders of the contracts (render-contracts --write), from the fixture's contracts/.
    for harness, target in render_contracts.TARGETS.items():
        rendered = destination / target.relative_to(render_contracts.ROOT)
        rendered.parent.mkdir(parents=True, exist_ok=True)
        rendered.write_text(render_contracts.render(harness, destination / "contracts"), encoding="utf-8")
    for source, kind, executable in sources(destination):
        write_stub(destination, source, kind, executable)
    # A Git checkout of one commit, as the real one is: a test reads its HEAD or checks that an install leaves its
    # status unchanged.
    git = ["git", "-C", str(destination), "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid",
           "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"]
    for command in (["init", "-q", "-b", "main"], ["add", "-A"], ["commit", "-q", "-m", "fixture"]):
        subprocess.run([*git, *command], check=True, capture_output=True)
    return destination


def write_stub(repo: Path, source: Path, kind: str, executable: bool) -> None:
    """The stub of a source the installer reads, of its type, unless something is there: a directory with a README, a
    Go command package (go: GO_STUB, with the fixture's go.mod), or a file (an executable keeps an interpreter line)."""
    if source.exists() or source.is_symlink():
        return
    if kind == "dir":
        source.mkdir(parents=True)
        (source / "README").write_text(STUB, encoding="utf-8")
    elif kind == "go":
        source.mkdir(parents=True)
        (source / "main.go").write_text(GO_STUB, encoding="utf-8")
        if not (repo / "go.mod").exists():
            (repo / "go.mod").write_text(GO_MOD_STUB, encoding="utf-8")
    else:
        source.parent.mkdir(parents=True, exist_ok=True)
        source.write_text(EXECUTABLE_STUB if executable else STUB, encoding="utf-8")
        if executable:
            source.chmod(0o755)


def fixture_repo() -> Path:
    """The shared fixture repository of this test process, built once: never write into it. The checkout itself
    when TREES is "checkout"; any other value of it is refused (fails closed: a typo never runs the fixture in place
    of the real trees)."""
    global _shared
    trees = os.environ.get(TREES, "")
    if trees == "checkout":
        return CHECKOUT
    if trees:
        raise ValueError(f"{TREES}={trees!r}: unset it (the fixture repository) or set it to 'checkout'")
    if _shared is None:
        holder = Path(tempfile.mkdtemp(prefix="installer-fixture-repo-")).resolve()
        atexit.register(shutil.rmtree, holder, True)
        _shared = copy_fixture_repo(holder / "repo")
    return _shared


# A stand-in for the pinned Go of a test home (provide_fake_go): `go mod download` succeeds (every module "cached")
# and `go build ... -o OUT PACKAGE` writes OUT; nothing is compiled. The GPU kits' gpu-provider (#309) is a script whose
# `pi-models KIT REPO HOME PORT` prints a fixture provider (FIXTURE_PI_MODELS_REFUSAL: its refusal), so a kit syncs. For the suites that install a component with a go
# sync root (discord) for something else than its build (its skill, its marker); test_go_sync_root.py tests the build.
FAKE_PINNED_GO = """#!/bin/sh
[ "$1" = mod ] && exit 0
out=""
for arg in "$@"; do package="$arg"; done
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
[ -n "$out" ] || exit 2
case "$package" in
  */gpu-provider) cat > "$out" <<'PROVIDER'
#!/bin/sh
# The fixture gpu-provider: pi-models KIT REPO HOME PORT prints a provider (FIXTURE_PI_MODELS_REFUSAL: refused).
[ "$1" = pi-models ] || { echo "fixture gpu-provider: $*" >&2; exit 2; }
if [ -n "${FIXTURE_PI_MODELS_REFUSAL:-}" ]; then echo "ValueError: $FIXTURE_PI_MODELS_REFUSAL" >&2; exit 1; fi
printf '{"baseUrl": "http://127.0.0.1:%s/v1", "api": "openai-completions", "apiKey": "%s", "models": [{"id": "fixture-%s", "contextWindow": 4096}]}\\n' "$5" "$2" "$2"
PROVIDER
  ;;
  *) printf 'fixture go build\\n' > "$out" ;;
esac
"""


def provide_fake_go(home: Path, repo: Path) -> Path:
    """FAKE_PINNED_GO where the installer resolves repo's pinned Go (installer/mise.toml) for home, a --home other than
    the user's (<home>/.local/share/mise/installs/go/<pin>/bin/go), and return it."""
    pin = tomllib.loads((repo / "installer/mise.toml").read_text(encoding="utf-8"))["tools"]["go"]
    go = home / ".local/share/mise/installs/go" / str(pin) / "bin/go"
    go.parent.mkdir(parents=True, exist_ok=True)
    go.write_text(FAKE_PINNED_GO, encoding="utf-8")
    go.chmod(0o755)
    return go


def runs_go(command: list[str], **kwargs: Any) -> bool:
    """For a test that replaces the runner's run with a recorder: run command for real when it is a go one (the stand-in
    of provide_fake_go, building a go sync root's command: its file must exist) and say so; any other is left to the
    recorder. kwargs: Runner.run's (cwd, env)."""
    if Path(str(command[0])).name != "go":
        return False
    subprocess.run(command, cwd=kwargs.get("cwd"), env=kwargs.get("env"), check=True, stdin=subprocess.DEVNULL,
                   capture_output=True)
    return True
