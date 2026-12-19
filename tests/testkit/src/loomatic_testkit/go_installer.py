"""The Go installer for the Python suites (tests/repo, tests/dotfiles; #311: the Python engine they imported is gone).

pinned_go() finds the machine's Go at installer/mise.toml's pin (the go on PATH, as setup-go puts it, else mise's
install under the user's real home: the test kit's HOME is a temporary one) with that user's module and build caches;
go_env() is the environment a go command runs in (offline from the module cache, the pinned toolchain only, the
caches kept). installer() builds tools/installer/cmd/loomatic-sync once per session and run() runs it as installer/sync
does (LOOMATIC_SYNC_ROOT, LOOMATIC_SYNC_PROG). (skills/selection.toml: tests/repo/skill_sources_test.go.) Without the pinned Go, a test that needs
the installer is skipped (never passing).
"""
from __future__ import annotations

import atexit
import functools
import json
import os
import pwd
import shutil
import subprocess
import tempfile
import tomllib
from dataclasses import dataclass
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[4]
GO_PIN = str(tomllib.loads((ROOT / "installer/mise.toml").read_text(encoding="utf-8"))["tools"]["go"])


@dataclass(frozen=True)
class Toolchain:
    go: Path
    goroot: Path
    module_cache: Path
    build_cache: Path


@functools.cache
def pinned_go() -> Toolchain | None:
    """The machine's Go of the pin and its caches, read with the user's real home; None without one."""
    real_home = Path(pwd.getpwuid(os.getuid()).pw_dir)
    candidates = [shutil.which("go"), str(real_home / f".local/share/mise/installs/go/{GO_PIN}/bin/go")]
    env = {**os.environ, "HOME": str(real_home), "GOTOOLCHAIN": "local"}
    for go in candidates:
        if not go or not os.access(go, os.X_OK):
            continue
        try:
            result = subprocess.run([go, "env", "GOROOT", "GOVERSION", "GOMODCACHE", "GOCACHE"], capture_output=True,
                                    text=True, env=env, timeout=60, check=False)
        except (OSError, subprocess.TimeoutExpired):
            continue
        lines = result.stdout.splitlines()
        if result.returncode == 0 and len(lines) == 4 and lines[1] == f"go{GO_PIN}":
            return Toolchain(Path(go), Path(lines[0]), Path(lines[2]), Path(lines[3]))
    return None


def require_go() -> Toolchain:
    toolchain = pinned_go()
    if toolchain is None:
        pytest.skip(f"no Go {GO_PIN} (installer/mise.toml) on PATH or in the user's mise installs",
                    allow_module_level=True)
    return toolchain


def go_env(toolchain: Toolchain, environ: dict[str, str] | None = None) -> dict[str, str]:
    """environ (default: this process's) for a go command: offline, the pinned toolchain, the user's caches."""
    env = {key: value for key, value in (os.environ if environ is None else environ).items()
           if not key.startswith(("GO", "CGO_"))}
    return env | {"GOTOOLCHAIN": "local", "GOFLAGS": "-mod=readonly", "GOWORK": "off", "CGO_ENABLED": "0",
                  "GOENV": "off", "GOPROXY": "off", "GOMODCACHE": str(toolchain.module_cache),
                  "GOCACHE": str(toolchain.build_cache)}


@functools.cache
def installer() -> Path:
    """tools/installer/cmd/loomatic-sync built once for the session (removed with the interpreter's temp files)."""
    toolchain = require_go()
    directory = Path(tempfile.mkdtemp(prefix="loomatic-sync-"))
    binary = directory / "loomatic-sync"
    result = subprocess.run([str(toolchain.go), "build", "-trimpath", "-buildvcs=false", "-o", str(binary),
                             "./tools/installer/cmd/loomatic-sync"], cwd=ROOT, env=go_env(toolchain),
                            capture_output=True, text=True, timeout=600, check=False)
    if result.returncode != 0:
        pytest.fail(f"the installer did not build: {result.stderr[-2000:]}", pytrace=False)
    return binary


def run(*args: str, env: dict[str, str] | None = None, root: Path = ROOT,
        check: bool = True) -> subprocess.CompletedProcess[str]:
    """The installer with args, as installer/sync runs it, on root (default: the checkout)."""
    environ = dict(os.environ if env is None else env)
    environ |= {"LOOMATIC_SYNC_ROOT": str(root), "LOOMATIC_SYNC_PROG": "sync"}
    result = subprocess.run([str(installer()), *args], cwd=root, env=environ, capture_output=True, text=True,
                            timeout=600, stdin=subprocess.DEVNULL, check=False)
    if check and result.returncode != 0:
        pytest.fail(f"installer/sync {' '.join(args)} exited {result.returncode}:\n{result.stdout[-3000:]}\n"
                    f"{result.stderr[-3000:]}", pytrace=False)
    return result


def tables(home: Path | None = None, optional: list[str] | None = None) -> dict:
    """The installer's tables (`installer/sync __tables`): harnesses, engram, antigravity, pi; with home, the Claude
    and Pi files it installs there (optional: the enabled optional skills; None: the ones the home has)."""
    args = ["__tables"]
    if home is not None:
        args += ["--home", str(home)]
        if optional is not None:
            args += ["--optional", ",".join(optional)]
    return json.loads(run(*args).stdout)


@functools.cache
def mise_data() -> Path:
    """A mise data directory whose installs hold the pinned Go (a link to its GOROOT, as CI's fixture home does), for
    the session: an install builds with mise's pinned Go only (installer/sync)."""
    toolchain = require_go()
    directory = Path(tempfile.mkdtemp(prefix="loomatic-mise-"))
    atexit.register(shutil.rmtree, directory, ignore_errors=True)
    installs = directory / "installs/go"
    installs.mkdir(parents=True)
    (installs / GO_PIN).symlink_to(toolchain.goroot, target_is_directory=True)
    return directory


def wrapper_env(env: dict[str, str]) -> dict[str, str]:
    """env for installer/sync (the checked-in wrapper) with a temporary HOME: the pinned Go first on PATH and in a
    mise data directory of the session (MISE_DATA_DIR), and the user's module and build caches, so it builds the
    installer offline into that HOME's cache."""
    toolchain = require_go()
    environ = {key: value for key, value in env.items() if not key.startswith(("GO", "CGO_"))}
    path = environ.get("PATH", "")
    return environ | {"PATH": f"{toolchain.go.parent}{os.pathsep}{path}", "GOMODCACHE": str(toolchain.module_cache),
                      "GOCACHE": str(toolchain.build_cache), "MISE_DATA_DIR": str(mise_data())}
