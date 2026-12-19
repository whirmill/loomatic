#!/usr/bin/env python3
"""Installed-runtime check for Rex: read-only and offline; it never starts a Rex server.

It checks, in this home ($HOME):
- the `rex` command resolves (the rex component's ~/.local/bin/rex shim, or $REX_BIN_DIR/rex inside Rex)
  and `rex version --json` reports a version, the Linux pin's (installer/mise.toml's http:rex): a different one fails on
  Linux (the pinned binary drifted) and warns on macOS (Rex.app updated itself: move the pin);
- `rex <command> --help` still lists every flag the loomux helpers pass (CLI below), offline;
- the managed ~/.config/rex/init.lua passes `rex config check` (this rex binary loads the file; no server);
- ~/.local/bin/loomux (the mux component's one binary, its Rex backends included, #310) is an executable file and
  the mux component's command names (LINKS) link to it. Skipped where the home's install record lists no mux
  component (the access-only profile's manual Rex: no lane or loomux tool there, #239);
- `rex skill status --json` reports Rex's skill and hook as current for Claude Code, Codex and Pi when
  detected: a warning only, since approving Codex's hook trust is the user's.

Every rex call passes --autostart=false and a timeout, and none changes anything. A drifted shim or
init.lua (installed copy differs from the repository) is a warning: `bootstrap.py install` syncs them.
`installer/sync.py verify --changed` runs it for changes under dotfiles/rex/, tools/loomux/ and installer/lib/loomatic_installer/rex_*, and reports it as
skipped when rex is not on PATH, or when it is only the managed shim finding no Rex CLI (a Mac without Rex.app:
missing_rex_cli). Run by hand there, it still fails with that remedy.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
INIT_SOURCE = ROOT / "dotfiles/rex/.config/rex/init.lua"
SHIM_SOURCE = ROOT / "tools/helpers/bin/rex"
INIT = ".config/rex/init.lua"
INSTALL_RECORD = ".local/state/loomatic/installed.json"  # loomatic_paths.INSTALL_RECORD (this probe runs standalone)
SHIM = ".local/bin/rex"
LOOMUX = ".local/bin/loomux"
# The mux component's names of the loomux binary (installer/manifest.toml's links), each a link to it.
LINKS = ("lane", "lane-heavy", "loomux-job", "loomux-service", "mux", "mux-job", "mux-service")

def mise_pin(key: str, repo: Path = ROOT) -> str:
    """key's version in repo's installer/mise.toml: a plain "x.y.z" entry, or a table's version (a key with options,
    such as http: or github: ones), as the installer reads it (package_lists)."""
    entry = tomllib.loads((repo / "installer/mise.toml").read_text())["tools"][key]
    return str(entry["version"] if isinstance(entry, dict) else entry)


# The Linux pin: the rex component installs installer/mise.toml's http:rex there (macOS has Rex.app).
PIN = mise_pin("http:rex")
# command -> flags the loomux helpers (its Rex provider, the Rex lane backend) and rex_agents pass; each must stay in its
# --help.
CLI = {
    ("ls",): ("--json", "--short"),
    ("new",): ("--window", "-c", "--env", "--interactive", "--keep-open", "--json"),
    ("window", "new"): ("-s", "-c", "--env", "--focus", "--interactive", "--keep-open", "--json"),
    ("window", "ls"): ("-s", "--json", "--short"),
    ("block", "ls"): ("-s", "--json", "--short"),
    ("block", "inspect"): ("--json",),
    ("block", "call"): ("-b",),
    ("block", "close"): (),
    ("block", "rename"): (),
    ("capture",): ("-b", "--trim", "--unwrap"),
    ("send-key",): ("-b",),
    ("api", "call"): ("-s",),
    ("whoami",): ("--json",),
    ("hosts",): ("--json",),
    ("focus",): (),
    ("events",): ("--all", "--json"),
    ("skill", "setup"): ("--agent", "--session-naming", "--json", "--dry-run"),
}
# Harnesses the rex component runs `rex skill setup` for, and the states that need nothing.
AGENTS = ("claude", "codex", "pi")
SETTLED = {"current", "unsupported"}
TIMEOUT_S = 30
SYNC = "python3 installer/sync.py install --yes --skip-dependency-install"
# Rex.app from its Homebrew cask in installer/Brewfile, with the rex component (an app installed by hand is adopted);
# without Homebrew, by hand from https://www.superlogical.com/rex/download.
INSTALL_APP = "python3 installer/sync.py install --yes --components rex"


class CheckError(Exception):
    pass


def rex(binary: str, *args: str) -> subprocess.CompletedProcess[str]:
    """One read-only rex call that never starts a server."""
    try:
        # As rex_agents does: Rex inspects ~/.claude and ~/.codex, never a caller's override.
        env = {k: v for k, v in os.environ.items() if k not in ("CLAUDE_CONFIG_DIR", "CODEX_HOME")}
        return subprocess.run([binary, "--autostart=false", *args], capture_output=True, text=True,
                              timeout=TIMEOUT_S, stdin=subprocess.DEVNULL, env=env)
    except subprocess.TimeoutExpired:
        raise CheckError(f"rex {' '.join(args)} did not answer within {TIMEOUT_S} s") from None


def parse(result: subprocess.CompletedProcess[str], what: str) -> dict:
    try:
        value = json.loads(result.stdout)
    except ValueError:
        raise CheckError(f"{what} printed no JSON (exit {result.returncode}): "
                         f"{(result.stderr or result.stdout).strip()[:200]}") from None
    if not isinstance(value, dict):
        raise CheckError(f"{what} printed {type(value).__name__}, not an object")
    return value


def missing_rex_cli(binary: str | None = None) -> str | None:
    """Why the `rex` on PATH runs no Rex CLI, or None: the rex component's shim exits 127 when it finds none (a Mac
    without Rex.app). Read-only, never starts a server; any other outcome is check_version's to judge."""
    binary = binary or shutil.which("rex")
    if not binary:
        return "rex is not installed"
    try:
        result = rex(binary, "version", "--json")
    except (CheckError, OSError):
        return None
    if result.returncode != 127:
        return None
    return f"the rex on PATH ({binary}) finds no Rex CLI: Rex.app is not installed ({INSTALL_APP})"


def check_version(binary: str, warnings: list[str], platform: str = sys.platform) -> str:
    result = rex(binary, "version", "--json")
    if result.returncode == 127:
        raise CheckError(f"{binary} found no Rex CLI (exit 127): install Rex.app ({INSTALL_APP}); {result.stderr.strip()[:200]}")
    if result.returncode != 0:
        raise CheckError(f"rex version exited {result.returncode}: {result.stderr.strip()[:200]}")
    version = parse(result, "rex version --json").get("rex_version")
    if not isinstance(version, str) or not version:
        raise CheckError(f"rex version --json reported no rex_version: {result.stdout.strip()[:200]}")
    if version != PIN:
        if platform.startswith("linux"):
            raise CheckError(f"rex {version} is not the pinned rex {PIN}: reinstall the pin (python3 installer/sync.py "
                             "install --yes --components rex)")
        warnings.append(f"Rex.app reports rex {version}, the Linux pin is {PIN}: move the pin with it (docs/rex.md)")
    return version


def check_cli(binary: str) -> str:
    """Every flag the helpers pass is still in its command's --help (offline, no server)."""
    for command, flags in CLI.items():
        result = rex(binary, *command, "--help")
        if result.returncode != 0:
            raise CheckError(f"rex {' '.join(command)} --help exited {result.returncode}: "
                             f"{(result.stderr or result.stdout).strip()[:200]}")
        missing = [flag for flag in flags if not re.search(rf"(?<![\w-]){re.escape(flag)}(?![\w-])", result.stdout + result.stderr)]
        if missing:
            raise CheckError(f"rex {' '.join(command)} lost {', '.join(missing)}")
    return f"{len(CLI)} commands"


def check_config(binary: str, home: Path, warnings: list[str]) -> str:
    init = home / INIT
    if not init.is_file():
        if sys.platform == "darwin":
            raise CheckError(f"{init} is missing: the rex component manages it on macOS ({SYNC})")
        return "not managed here"
    if init.read_bytes() != INIT_SOURCE.read_bytes():
        warnings.append(f"{init} differs from {INIT_SOURCE.relative_to(ROOT)}; sync it ({SYNC})")
    result = rex(binary, "config", "check", "--json", str(init))
    report = parse(result, "rex config check --json")
    errors = [item.get("message", item) for item in report.get("diagnostics") or []
              if not isinstance(item, dict) or item.get("severity") != "warning"]
    if result.returncode != 0 or errors or report.get("exists") is not True:
        raise CheckError(f"rex config check {init} failed (exit {result.returncode}): "
                         f"{errors or result.stderr.strip()[:200]}")
    for item in report.get("diagnostics") or []:
        warnings.append(f"rex config check: {item.get('message')}")
    return f"{report.get('bindings', 0)} bindings, {len(report.get('actions') or [])} actions"


def mux_component_absent(home: Path) -> bool:
    """Whether the home's install record exists and lists no mux component (an access-only home, whose Rex is a manual
    step): its loomux checks do not apply. No readable record: they do, as before."""
    try:
        record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False
    return isinstance(record, dict) and record.get("format") == 1 and "mux" not in (record.get("components") or [])


def check_loomux(home: Path) -> str:
    """The loomux binary is installed and the mux component's command names link to it (else fail)."""
    if mux_component_absent(home):
        return f"skipped: the install record ({INSTALL_RECORD}) lists no mux component"
    binary = home / LOOMUX
    if not (binary.is_file() and not binary.is_symlink() and os.access(binary, os.X_OK)):
        raise CheckError(f"{binary} is missing or not an executable file: install the mux component ({SYNC})")
    for name in LINKS:
        link = binary.parent / name
        if not link.is_symlink() or os.readlink(link) != binary.name:
            raise CheckError(f"{link} is not a link to {binary.name}: install the mux component ({SYNC})")
    return f"{binary} and its {len(LINKS)} command names"


def check_skill(binary: str, warnings: list[str]) -> dict[str, str]:
    result = rex(binary, "skill", "status", "--json")
    if result.returncode != 0:
        warnings.append(f"rex skill status exited {result.returncode}: {result.stderr.strip()[:200]}")
        return {}
    try:
        report = parse(result, "rex skill status --json")
    except CheckError as error:
        warnings.append(str(error))
        return {}
    states: dict[str, str] = {}
    for harness in report.get("harnesses") or []:
        name = harness.get("id")
        if name not in AGENTS:
            continue
        if not harness.get("detected"):
            states[name] = "not detected"
            continue
        items = {item.get("kind"): item.get("state") for item in harness.get("items") or []}
        states[name] = ", ".join(f"{kind} {state}" for kind, state in sorted(items.items()))
        for kind in ("skill", "hook"):
            if items.get(kind) not in SETTLED:
                warnings.append(f"rex skill status: {name} {kind} is {items.get(kind) or 'not reported'}; "
                                f"the rex component's sync runs rex skill setup (Codex's hook trust is yours)")
    return states


def main() -> int:
    home = Path(os.environ.get("HOME") or Path.home())
    binary = shutil.which("rex")
    if not binary:
        print("[check_rex_runtime] rex is not on PATH; install the rex component, its CLI shim and Rex.app from "
              "the rex-app cask (python3 installer/sync.py install --yes --components rex)", file=sys.stderr)
        return 1
    warnings: list[str] = []
    shim = home / SHIM
    # The shim is the rex component's on macOS only; on Linux ~/.local/bin/rex is the pinned binary's link.
    if sys.platform == "darwin" and shim.is_file() and shim.read_bytes() != SHIM_SOURCE.read_bytes():
        warnings.append(f"{shim} differs from tools/helpers/bin/rex; sync it ({SYNC})")  # also when Rex's own bin dir comes first
    try:
        results = {"rex": binary, "version": check_version(binary, warnings), "cli": check_cli(binary),
                   "init.lua": check_config(binary, home, warnings), "loomux": check_loomux(home),
                   "skill": check_skill(binary, warnings)}
    except CheckError as error:
        print(f"[check_rex_runtime] {error}", file=sys.stderr)
        return 1
    for warning in warnings:
        print(f"[check_rex_runtime] warning: {warning}", file=sys.stderr)
    print(json.dumps({"status": "PASS", "warnings": len(warnings), "checks": results}, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
