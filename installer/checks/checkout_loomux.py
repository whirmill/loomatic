#!/usr/bin/env python3
"""The loomux binary of this checkout, for the runtime probes that drive the real multiplexer (the loomux switchover,
#310: the Python providers they imported are gone).

build_loomux builds tools/loomux/cmd/loomux into a directory of the caller's with the real user's pinned Go
(installer/mise.toml's, under mise's installs as the installer finds them: MISE_DATA_DIR, else XDG_DATA_HOME's or
~/.local/share's mise) and module cache (as Go finds it: GOMODCACHE, else pkg/mod under GOPATH's first entry or ~/go),
both used read-only: the build is offline (GOPROXY=off, -mod=readonly) with a build cache of its own beside the binary.
Without them, LoomuxBuildError names the explicit install that puts them there. It never installs anything.
"""
from __future__ import annotations

import os
import re
import subprocess
from collections.abc import Mapping
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PACKAGE = "./tools/loomux/cmd/loomux"
EXPLICIT_INSTALL = "python3 installer/sync.py install --yes --components mux"


class LoomuxBuildError(RuntimeError):
    """The checkout's loomux could not be built: the reason and the explicit install."""


def user_go(environ: Mapping[str, str], repo: Path = ROOT) -> tuple[Path, Path]:
    """(the pinned go, the module cache) of the real user, as the installer and Go find them."""
    home = Path(environ.get("HOME") or Path.home())
    match = re.search(r'^go = "([^"]+)"$', (repo / "installer/mise.toml").read_text(encoding="utf-8"), re.MULTILINE)
    if match is None:
        raise LoomuxBuildError("installer/mise.toml pins no go")
    mise = Path(environ.get("MISE_DATA_DIR") or Path(environ.get("XDG_DATA_HOME") or home / ".local/share") / "mise")
    go = mise / "installs/go" / match.group(1) / "bin/go"
    if not (go.is_file() and os.access(go, os.X_OK)):
        raise LoomuxBuildError(f"the pinned Go {match.group(1)} is not at {go}: run {EXPLICIT_INSTALL} from the "
                               "checkout once")
    gopath = environ.get("GOPATH", "").split(os.pathsep)[0]
    cache = Path(environ.get("GOMODCACHE") or (Path(gopath) / "pkg/mod" if gopath else home / "go/pkg/mod"))
    if not cache.is_absolute() or not cache.is_dir():
        raise LoomuxBuildError(f"no Go module cache at {cache}: run {EXPLICIT_INSTALL} from the checkout once")
    return go, cache


def build_loomux(directory: Path, environ: Mapping[str, str] | None = None, repo: Path = ROOT) -> Path:
    """directory/loomux, built from repo's tools/loomux/cmd/loomux offline; LoomuxBuildError when it cannot be."""
    env_in = os.environ if environ is None else environ
    go, cache = user_go(env_in, repo)
    env = {key: value for key, value in env_in.items() if not key.startswith(("GO", "CGO_"))}
    env.update({"GOTOOLCHAIN": "local", "GOFLAGS": "-mod=readonly", "GOWORK": "off", "CGO_ENABLED": "0",
                "GOENV": "off", "GOPROXY": "off", "GOMODCACHE": str(cache), "GOCACHE": str(directory / "go-cache")})
    binary = directory / "loomux"
    done = subprocess.run([str(go), "build", "-trimpath", "-buildvcs=false", "-o", str(binary), PACKAGE], cwd=repo,
                          env=env, capture_output=True, text=True, timeout=600, stdin=subprocess.DEVNULL)
    if done.returncode != 0 or not binary.is_file():
        raise LoomuxBuildError(f"loomux did not build from the checkout offline (a module go.sum pins missing from "
                               f"{cache}?): run {EXPLICIT_INSTALL} from the checkout once\n{done.stderr.strip()[-600:]}")
    return binary


def link_names(binary: Path, *names: str) -> Path:
    """Each of names linked to binary beside it (the multi-call binary runs the command its name says); its directory."""
    for name in names:
        link = binary.parent / name
        if not link.is_symlink():
            link.symlink_to(binary.name)
    return binary.parent
