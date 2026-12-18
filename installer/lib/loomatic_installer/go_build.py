"""Building Loomatic's Go commands with the pinned Go (the Go port, #303/#304): the one builder of the engine.

build_go_binary runs `go build -trimpath -buildvcs=false -o <output> ./<package>` from the checkout with the go it is
given (the installer passes installer/mise.toml's, by its path under mise's installs: BootstrapApp.mise_go), offline
and reproducible (go_environment). The modules go.mod and go.sum pin are not in the repository (modernc.org/sqlite and
its libc alone would add ~141 MB): download_go_modules fetches them once into the user's module cache (the explicit
install; the checksum database and go.sum verify them), and go_modules_cached checks offline that they are all there
(the configuration-only sync builds only from the cache). A `type = "go"` sync root uses it through BootstrapApp.install_go_binary, which also
places the result as a managed real file; a custom component kind (sync_engram, sync_worktrunk, sync_gpu_kit, the skill
selection) calls the same method for a command it installs. Commands are installed once into ~/.local/bin and run by
name, never compiled into each harness's skill tree.
"""
from __future__ import annotations

import re
import subprocess
from collections.abc import Callable, Mapping
from pathlib import Path
from typing import Any

# The environment of every Go command: the pinned toolchain only (no toolchain download), go.mod and go.sum as they are
# (-mod=readonly), no go.work, no cgo (a static binary needs no C toolchain), and no go env file of the user's
# (GOENV=off). Every other inherited GO* and CGO_* variable is dropped (a GOROOT, GOOS, GOFLAGS, GOPROXY or GOSUMDB of
# the caller's would change what is built or fetched: the checksum database stays on), except the caches: GOCACHE and
# GOMODCACHE (or GOPATH, under which Go keeps the module cache) stay the user's, warm across runs, never temporary.
GO_ENVIRONMENT = {"GOTOOLCHAIN": "local", "GOFLAGS": "-mod=readonly", "GOWORK": "off", "CGO_ENABLED": "0",
                  "GOENV": "off"}
GO_KEPT = ("GOCACHE", "GOMODCACHE", "GOPATH")
# A build and the offline check fetch nothing: every module comes from the module cache.
OFFLINE = {"GOPROXY": "off"}
GO_BUILD_FLAGS = ("-trimpath", "-buildvcs=false")
# A command package of a unit: tools/<unit>/cmd/<binary>.
GO_PACKAGE = re.compile(r"tools/[a-z0-9][a-z0-9-]*/cmd/[a-z0-9][a-z0-9-]*")


class GoBuildError(RuntimeError):
    """A Go build that did not produce its output."""


def go_environment(environ: Mapping[str, str], *, offline: bool = True) -> dict[str, str]:
    """environ without its GO* and CGO_* variables (GO_KEPT stay), with GO_ENVIRONMENT; offline: GOPROXY=off too
    (online, Go's default proxy and checksum database)."""
    env = {key: value for key, value in environ.items()
           if key in GO_KEPT or not key.startswith(("GO", "CGO_"))}
    env.update(GO_ENVIRONMENT)
    if offline:
        env.update(OFFLINE)
    return env


def download_go_modules(go: Path, repo_root: Path, environ: Mapping[str, str], *, run: Callable[..., Any]) -> None:
    """`go mod download`: every module go.mod requires, into the user's module cache, each checked against go.sum
    (online; run raises on a failure)."""
    run([str(go), "mod", "download"], cwd=repo_root, env=go_environment(environ, offline=False))


def go_modules_cached(go: Path, repo_root: Path, environ: Mapping[str, str]) -> bool:
    """Whether every module go.mod requires is in the module cache, matching go.sum: `go mod download` with
    GOPROXY=off, which fetches nothing."""
    try:
        result = subprocess.run([str(go), "mod", "download"], cwd=repo_root, env=go_environment(environ),
                                stdin=subprocess.DEVNULL, capture_output=True, timeout=300, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return False
    return result.returncode == 0


def go_build_command(go: Path, package: str, output: Path) -> list[str]:
    """The build command of package (repository-relative, tools/<unit>/cmd/<binary>) into output."""
    if not GO_PACKAGE.fullmatch(package):
        raise GoBuildError(f"not a Go command package of a unit (tools/<unit>/cmd/<binary>): {package!r}")
    return [str(go), "build", *GO_BUILD_FLAGS, "-o", str(output), f"./{package}"]


def build_go_binary(go: Path, repo_root: Path, package: str, output: Path, environ: Mapping[str, str], *,
                    run: Callable[..., Any] | None = None) -> Path:
    """Build package with go from repo_root into output (a path in a staging directory of the caller's) and return
    it. run: the caller's runner (Runner.run: it logs the command and raises on a failure; called with cwd and env),
    else subprocess.run with check. Raises GoBuildError when no file was written."""
    command = go_build_command(go, package, output)
    env = go_environment(environ)
    if run is None:
        subprocess.run(command, cwd=repo_root, env=env, check=True, stdin=subprocess.DEVNULL)
    else:
        run(command, cwd=repo_root, env=env)
    if not output.is_file():
        raise GoBuildError(f"go build wrote no {output} for ./{package}")
    return output
