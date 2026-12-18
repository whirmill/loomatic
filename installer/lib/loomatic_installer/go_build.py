"""Building Loomatic's Go commands with the pinned Go (the Go port, #303/#304): the one builder of the engine.

build_go_binary runs `go build -trimpath -buildvcs=false -o <output> ./<package>` from the checkout with the go it is
given (the installer passes installer/mise.toml's, by its path under mise's installs: BootstrapApp.mise_go), offline
and reproducible (go_environment). A `type = "go"` sync root uses it through BootstrapApp.install_go_binary, which also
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

# The environment of every Go build: the pinned toolchain only (no toolchain download), the committed vendor/ only and
# no module download (GOPROXY=off), no go.work, no cgo (a static binary needs no C toolchain), and no go env file of
# the user's (GOENV=off). Every other inherited GO* and CGO_* variable is dropped (a GOROOT, GOOS or GOFLAGS of the
# caller's would change what is built), except GOCACHE: the build cache stays warm across runs (the default one under
# the user's cache directory, or the caller's), never a temporary one per run.
GO_ENVIRONMENT = {"GOTOOLCHAIN": "local", "GOFLAGS": "-mod=vendor", "GOWORK": "off", "CGO_ENABLED": "0",
                  "GOENV": "off", "GOPROXY": "off"}
GO_KEPT = ("GOCACHE",)
GO_BUILD_FLAGS = ("-trimpath", "-buildvcs=false")
# A command package of a unit: tools/<unit>/cmd/<binary>.
GO_PACKAGE = re.compile(r"tools/[a-z0-9][a-z0-9-]*/cmd/[a-z0-9][a-z0-9-]*")


class GoBuildError(RuntimeError):
    """A Go build that did not produce its output."""


def go_environment(environ: Mapping[str, str]) -> dict[str, str]:
    """environ without its GO* and CGO_* variables (GO_KEPT stay), with GO_ENVIRONMENT."""
    env = {key: value for key, value in environ.items()
           if key in GO_KEPT or not key.startswith(("GO", "CGO_"))}
    env.update(GO_ENVIRONMENT)
    return env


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
