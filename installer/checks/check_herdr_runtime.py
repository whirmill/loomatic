#!/usr/bin/env python3
"""Installed-runtime check for the Herdr helpers (the lane engine's Herdr backend, herdr-service, herdr-job, the autoname and laneguard plugins, herdr-layout).

Run it after every Herdr bump: the helpers call only the CLI commands, flags and
JSON fields listed here (git-ff-default reads pane list's cwds too), herdr-layout
the socket methods below, and lane, herdr-service and herdr-job the event
subscriptions below (herdr_events). It reads `--help`, then makes read-only calls
and opens one event subscription on the Herdr server: inside Herdr its own (the
current pane), outside Herdr (a Rex pane, a plain terminal) the one `herdr status
server --json` finds running (HERDR_SOCKET_PATH, else ~/.config/herdr/herdr.sock;
its first pane). With no server running outside Herdr, the expected state on a
Rex-only machine, it checks the CLI help only and says so in its line. It starts,
prompts, moves or closes nothing, a server included.

Offline, in this home ($HOME), as check_rex_runtime.py does for Rex: `herdr config check` passes on the managed
~/.config/herdr/config.toml (a copy that differs from the repository's is a warning: bootstrap.py install syncs it);
~/.local/lib/mux/mux_herdr (the Herdr backends), mux_job (mux-job's core) and the Herdr library (herdr_shared.py
and herdr_events.py, beside them) are installed and match the repository; the other shared tools/mux/lib modules
(mux_service, mux_lane, mux_dispatch, ...) are a warning when missing or different (check_rex_runtime.py judges mux_rex).
"""
from __future__ import annotations

import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def mise_pin(key: str, repo: Path = ROOT) -> str:
    """key's version in repo's installer/mise.toml: a plain "x.y.z" entry, or a table's version (a key with options,
    such as http: or github: ones), as the installer reads it (package_lists)."""
    entry = tomllib.loads((repo / "installer/mise.toml").read_text())["tools"][key]
    return str(entry["version"] if isinstance(entry, dict) else entry)


# The herdr pin: the herdr component installs installer/mise.toml's github:herdrdev/herdr.
PINNED = mise_pin("github:herdrdev/herdr")

# command -> flags the helpers pass
CLI = {
    ("agent", "prompt"): ("--wait", "--until", "--timeout"),
    ("agent", "wait"): ("--until", "--timeout"),
    ("agent", "start"): ("--kind", "--pane", "--timeout"),
    ("agent", "get"): (),
    ("agent", "read"): ("--source",),
    ("agent", "rename"): (),
    ("agent", "send-keys"): (),
    ("workspace", "create"): ("--label", "--cwd", "--env", "--no-focus"),
    ("workspace", "list"): (),
    ("tab", "create"): ("--workspace", "--label", "--cwd", "--env", "--no-focus"),
    ("tab", "list"): ("--workspace",),
    ("tab", "rename"): (),
    ("tab", "focus"): (),
    ("pane", "list"): ("--workspace",),
    ("pane", "rename"): (),
    ("pane", "close"): (),
    ("pane", "current"): ("--current",),
    ("pane", "get"): (),
    ("pane", "run"): (),
    ("pane", "wait-output"): ("--regex", "--source", "--timeout"),
    ("pane", "process-info"): ("--pane",),
    ("pane", "send-keys"): (),
    ("pane", "read"): ("--source", "--lines"),
    ("plugin", "link"): (),
    ("plugin", "unlink"): (),
    ("plugin", "list"): ("--json",),
    ("notification", "show"): ("--body", "--sound"),
    ("machine", "list"): ("--json",),
    ("machine", "status"): ("--json",),
    ("status", "server"): ("--json",),
    ("session", "list"): ("--json",),
    ("config", "check"): (),
    ("pane", "report-metadata"): ("--source", "--title", "--state-label", "--clear-title", "--clear-state-labels"),
}
VALUES = {("agent", "wait", "--until"): ("idle", "working", "blocked", "done", "unknown"),
          ("agent", "read", "--source"): ("recent-unwrapped",),
          ("agent", "start", "--kind"): ("claude", "codex", "pi", "agy")}
# Read-only socket methods herdr-layout uses; pane.move, pane.zoom, pane.focus,
# layout.set_split_ratio and its presets' tab.create, pane.split, pane.rename and
# pane.send_input mutate and are covered by its fake-server tests.
READ_METHODS = ("pane.layout", "layout.export", "tab.list", "pane.list")
# events.subscribe subscriptions lane and herdr-service open (pane-scoped ones take the current pane).
SUBSCRIPTIONS = ("pane.agent_status_changed", "pane.exited", "pane.closed", "pane.moved", "pane.updated",
                 "pane.output_matched")
PLUGINS = ("loomatic.autoname", "loomatic.laneguard")
# Their ids before the project was renamed from dotfiles (earlier syncs unlinked them): one still linked runs each
# event twice, so the check fails on it.
LEGACY_PLUGINS = ("dotfiles.autoname", "dotfiles.laneguard")
# JSON fields a row carries only when set (an agent's session, a name): outside Herdr no row may have one.
OPTIONAL = ("label", "agent_session")
SYNC = "python3 installer/sync.py install --yes --skip-dependency-install"
CONFIG = ".config/herdr/config.toml"
CONFIG_SOURCE = ROOT / "dotfiles/herdr/.config/herdr/config.toml"
MUX_LIB_SOURCE = ROOT / "tools/mux/lib"
# Installed (home-relative) -> repository source this check fails on when missing or stale: the Herdr backends, the
# mux-job core they import and the Herdr helpers' own library. Every other tools/mux/lib entry but the other
# backend's is shared, and a stale one is a warning.
OWN = {".local/lib/mux/mux_herdr": "tools/mux/lib/mux_herdr", ".local/lib/mux/mux_job": "tools/mux/lib/mux_job",
       ".local/lib/mux/herdr_shared.py": "tools/mux/lib/herdr_shared.py",
       ".local/lib/mux/herdr_events.py": "tools/mux/lib/herdr_events.py"}
OTHER_BACKEND = ("mux_rex",)


def fail(message: str) -> None:
    print(f"[check_herdr_runtime] {message}", file=sys.stderr)
    raise SystemExit(1)


def run(*args: str) -> str:
    result = subprocess.run(["herdr", *args], capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        fail(f"herdr {' '.join(args)} exited {result.returncode}: {(result.stderr or result.stdout)[:200]}")
    return result.stdout


def rpc(path: str, method: str, **params: object) -> dict:
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(10)
        client.connect(path)
        client.sendall((json.dumps({"id": "check", "method": method, "params": params}) + "\n").encode())
        buffer = b""
        while not buffer.endswith(b"\n"):
            chunk = client.recv(65536)
            if not chunk:
                break
            buffer += chunk
    response = json.loads(buffer or b"{}")
    if "result" not in response:
        fail(f"socket method {method} failed: {response.get('error')}")
    return response["result"]


def subscribe(path: str, pane: str) -> None:
    """Open (and close) one subscription with every event the helpers use: the server accepts or names the bad one."""
    pane_scoped = {"pane.agent_status_changed": {"pane_id": pane},
                   "pane.output_matched": {"pane_id": pane, "source": "recent",
                                           "match": {"type": "regex", "value": "check_herdr_runtime-never-printed"}}}
    subscriptions = [{"type": name, **pane_scoped.get(name, {})} for name in SUBSCRIPTIONS]
    answer = rpc(path, "events.subscribe", subscriptions=subscriptions)
    if answer.get("type") != "subscription_started":
        fail(f"events.subscribe answered {answer}")


def files(path: Path) -> dict[str, bytes] | None:
    """A package's files by relative path (no bytecode caches), a module's under ""; None when it is missing."""
    if path.is_dir():
        return {item.relative_to(path).as_posix(): item.read_bytes() for item in sorted(path.rglob("*"))
                if item.is_file() and "__pycache__" not in item.parts and item.suffix != ".pyc"}
    return {"": path.read_bytes()} if path.is_file() else None


def differing(installed: dict[str, bytes], source: dict[str, bytes], name: str) -> list[str]:
    return sorted(item or name for item in installed.keys() | source.keys() if installed.get(item) != source.get(item))


def check_installed(home: Path, warnings: list[str]) -> str:
    """The Herdr helpers' installed copies: the own ones must match (else fail), the shared ones should (warning)."""
    for target, source in OWN.items():
        installed, expected = files(home / target), files(ROOT / source) or {}
        if installed is None:
            fail(f"{home / target} is missing: install the mux and herdr components ({SYNC})")
        if installed != expected:
            fail(f"{home / target} differs from {source} in {', '.join(differing(installed, expected, Path(source).name))}; "
                 f"sync it ({SYNC})")
    matched = 0
    for source in sorted(MUX_LIB_SOURCE.iterdir()):
        target = home / ".local/lib/mux" / source.name
        if (f".local/lib/mux/{source.name}" in OWN or source.name in (*OTHER_BACKEND, "__pycache__")
                or not (source.is_dir() or source.suffix == ".py")):
            continue
        installed, expected = files(target), files(source) or {}
        if installed is None:
            warnings.append(f"{target} is missing: install the mux component ({SYNC})")
        elif installed != expected:
            warnings.append(f"{target} differs from tools/mux/lib/{source.name} in "
                            f"{', '.join(differing(installed, expected, source.name))}; sync it ({SYNC})")
        else:
            matched += 1
    return f"installed helpers match ({len(OWN)} own, {matched} shared tools/mux/lib entries)"


def check_config(home: Path, warnings: list[str]) -> str:
    """`herdr config check` on the managed config.toml (offline); a copy that differs from the repository warns."""
    config = home / CONFIG
    if not config.is_file():
        return "config.toml not managed here"
    if config.read_bytes() != CONFIG_SOURCE.read_bytes():
        warnings.append(f"{config} differs from dotfiles/herdr/.config/herdr/config.toml; sync it ({SYNC})")
    result = subprocess.run(["herdr", "config", "check"], capture_output=True, text=True, timeout=30,
                            stdin=subprocess.DEVNULL)
    if result.returncode != 0:
        output = re.sub(r"\s+", " ", (result.stdout + result.stderr).strip())
        fail(f"herdr config check {config} failed (exit {result.returncode}): {output[:300]}")
    return "herdr config check"


def main() -> int:
    if not shutil.which("herdr"):
        fail("herdr is not on PATH; install the herdr component first (python3 installer/sync.py install --yes --components herdr)")
    pinned = PINNED
    version = run("--version").strip()
    if version != f"herdr {pinned}":
        fail(f"installed {version!r} differs from the pinned herdr {pinned}; update the pin and this check together")
    for command, flags in CLI.items():
        text = run(*command, "--help")
        missing = [flag for flag in flags if flag not in text]
        if missing:
            fail(f"herdr {' '.join(command)} lost {', '.join(missing)}")
    for (group, verb, flag), values in VALUES.items():
        text = run(group, verb, "--help")
        section = text[text.index(flag):]
        missing = [value for value in values if value not in section[:section.find("\n\n", section.find("possible values"))]]
        if missing:
            fail(f"herdr {group} {verb} {flag} no longer accepts {', '.join(missing)}")
    checked = ["CLI help"]
    inside = os.environ.get("HERDR_ENV") == "1"
    socket_path = os.environ.get("HERDR_SOCKET_PATH")
    server = inside
    if not inside:
        try:
            status = json.loads(run("status", "server", "--json") or "{}")
        except ValueError:
            fail("herdr status server --json printed no JSON")
        if not status.get("running"):
            checked.append(f"outside Herdr, no Herdr server running at {status.get('socket') or 'its socket'}: JSON "
                           "and socket skipped (the expected state on a Rex-only machine; start Herdr to check them)")
        elif status.get("compatible") is False or status.get("endpoint_compatible") is False:
            fail(f"the running Herdr server ({status.get('version')}) is not compatible with herdr {pinned}: restart "
                 "it when none of its panes is needed (herdr server stop), then run this check again")
        else:
            socket_path, server = socket_path or status.get("socket"), True
            checked.append(f"outside Herdr, through the running server ({status.get('version')})")
    if server:
        panes = json.loads(run("pane", "list"))["result"]["panes"]
        tabs = json.loads(run("tab", "list"))["result"]["tabs"]
        if inside:
            current = json.loads(run("pane", "current", "--current"))["result"]["pane"]
        elif panes:
            current = panes[0]  # outside Herdr no pane is this process's: any pane serves the read-only calls
        else:
            fail("herdr pane list is empty on the running server: no pane for the read-only calls")
        pane_fields = ("pane_id", "tab_id", "workspace_id", "label", "agent_session", "cwd", "foreground_cwd")
        unset: list[str] = []
        for name, rows, fields in (("pane list", panes, pane_fields),
                                   ("tab list", tabs, ("tab_id", "label"))):
            # A pane without an agent has no agent_session, one never named no label: each field must appear in
            # some row. Inside Herdr this root's own pane has both; a server seen from outside may have neither.
            lost = [field for field in fields if all(field not in row for row in rows)]
            if not inside:
                unset += [f"{name} {field}" for field in lost if field in OPTIONAL]
                lost = [field for field in lost if field not in OPTIONAL]
            if not rows or lost:
                fail(f"herdr {name} JSON lost one of {', '.join(fields)}")
        if unset:
            checked.append(f"{', '.join(unset)} not checked (no row has one)")
        if socket_path:
            layout = rpc(socket_path, "pane.layout", pane_id=current["pane_id"])["layout"]
            rpc(socket_path, "layout.export", tab_id=layout["tab_id"])
            rpc(socket_path, "tab.list", workspace_id=layout["workspace_id"])
            rpc(socket_path, "pane.list", workspace_id=layout["workspace_id"])
            checked.append("socket " + ", ".join(READ_METHODS))
            subscribe(socket_path, current["pane_id"])
            checked.append("events.subscribe " + ", ".join(SUBSCRIPTIONS))
        checked.append("read-only JSON")
        # A linked plugin reports events this Herdr no longer knows as warnings.
        plugins = json.loads(run("plugin", "list", "--json") or "[]")
        plugins = plugins.get("result", {}).get("plugins", plugins) if isinstance(plugins, dict) else plugins
        linked = {plugin.get("plugin_id") for plugin in plugins if isinstance(plugin, dict)}
        for plugin_id in LEGACY_PLUGINS:
            if plugin_id in linked:
                fail(f"former plugin id {plugin_id} still linked; unlink it: herdr plugin unlink {plugin_id}")
        for plugin_id in PLUGINS:
            name = plugin_id.removeprefix("loomatic.")
            found = next((p for p in plugins if isinstance(p, dict) and p.get("plugin_id") == plugin_id), None)
            if found is None:
                checked.append(f"{name} plugin not linked")
            elif found.get("warnings") or not found.get("enabled", True):
                fail(f"{name} plugin: {found.get('warnings') or 'disabled'}")
            else:
                checked.append(f"{name} plugin linked without warnings")
    home = Path(os.environ.get("HOME") or Path.home())
    warnings: list[str] = []
    checked += [check_config(home, warnings), check_installed(home, warnings)]
    for warning in warnings:
        print(f"[check_herdr_runtime] warning: {warning}", file=sys.stderr)
    print(f"[check_herdr_runtime] herdr {pinned}: {'; '.join(checked)} passed"
          + (f" with {len(warnings)} warning{'s' if len(warnings) != 1 else ''}" if warnings else ""))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
