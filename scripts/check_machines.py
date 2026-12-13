#!/usr/bin/env python3
"""Machine report: this machine and every saved machine (Rex hosts, Herdr machines) against origin/main. Warnings only, never fails.

Each machine runs one read-only probe (python3 on stdin, over SSH BatchMode for a saved
machine, in a login zsh for its PATH). It compares, against origin/main (the local
ref, as last fetched), never against the running worktree:
- every dependency pinned there for the machine's platform and arch present there (and
  any recorded as installed; only those recorded on a machine with a pinned selection), plus the Node the managed Pi shim runs; the unpinned dependencies of
  a dependency-only opt-in component its install record lists (herdr-app: the app's cask on macOS,
  herdr-core on Linux) present there, by their detect commands and paths, never run;
- the installed commit (~/.local/state/loomatic/installed.json, written by bootstrap);
- the installed files, inventory and digests from the same reference tree: the sync roots
  of its config/bootstrap.toml for the machine's platform, plus the contracts, skills and
  agent-memory files of the components that render more (CUSTOM_ROOTS), for its default
  components (its pinned selection instead, when its install record pins one: bootstrap.py install
  --pin-selection) and the opt-in ones its install record lists. A file only at the reference is
  expected (missing until synced); one only on this checkout's HEAD is named once, not
  compared until it reaches the reference;
- the managed projection of ~/.claude/settings.json, which bootstrap merges instead of copying:
  the leaves, permission rules and hook groups the reference's claude/.claude/settings.json and
  claude/retired-settings.toml manage under claude_config's merge rules, and the retired ones
  still present. The probe compares on the machine and returns names and states, never a value;
  local additions are never named, and what a sync would not fix is a note;
- names only, never values: the exported secrets.zsh names against
  zsh/.config/zsh/secrets.zsh.example plus that machine's optional, untracked
  ~/.config/zsh/secrets.names.local (one NAME per line, # comments), the kube context names, the signing keys of the
  harnesses expected there and allowed_signers, and which harness logins exist (presence,
  never contents; on a machine with a pinned selection only the logins of the harnesses it selects);
- the components the remembered overlay's selection names ([selection] and [machines.<label>.selection] of its
  loomatic-overlay.toml there; names only) that the machine has neither as a default nor in its install record;
- symlinks in the home (depth 1) and ~/.local/bin into the recorded Loomatic checkout
  (stow-era leftovers: the bootstrap installs real files);
- names of legacy home-root bootstrap backups left in the home root (~/.dotfiles-prestow-*,
  ~/.dotfiles-backups; backups now live under ~/.local/state/loomatic/backups);
- Rex: the version its CLI and its running server (`rex server status`, never started) report, against
  the Linux rex pin: a Mac whose Rex.app moved on asks for a new pin, a Linux host whose server still
  runs another version asks for the pin there and a restart (the user's: it ends that server's sessions);
- a Rex host as its Rex lanes need it (`rex -S HOST`): a rex there, its server answering, and that server's
  API revision within the range this machine's rex speaks;
- a machine saved by both Rex and Herdr is judged by this machine's backend (machine_list.local_backend, as
  `mux backend` picks it) and the other backend's state is a note, symmetrically: on Rex, a Herdr that is not
  reachable is a note; on Herdr, the Rex checks above are notes, and a Herdr that is not reachable is a warning
  while the machine is still probed (a machine only Herdr saved is skipped then); with no backend chosen here,
  by both alike: the Rex checks and an unreachable Herdr are both warnings, and the machine is still probed;
- the machine's own backend choice (`backend` in ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml) where the mux
  commands are installed: a note when it has none, since there is no built-in backend: outside a session,
  lane start, mux-job run, mux-service start and mux-layout stop there until one is chosen (issue #142);
- the root notifier (mux notify, docs/notify.md): on or off and the server's host only, never the topic or token;
- lane-heavy slots and lane budget, this repository's and the personal store's last Engram sync, and each reverse SOCKS forward a
  local herdr-service or Rex mux-service opens to it (a forward without `-o PermitRemoteOpen=...`, or with
  `any`, reaches any host this machine reaches and is a warning too).
This machine's SSH order: each host ~/.ssh/config.local marks unattended (IdentityAgent none, such as github.com
or a saved machine) must still resolve with no agent in `ssh -G`; one an earlier Host * agent rule shadows is a
warning, as is a saved machine whose SSH goes through an agent.
Machines are also compared with each other: pinned tools present (only between machines of
the same platform and arch), kube contexts and allowed_signers. Each
problem is one WARNING line with its remedy. HERDR_CHECK_MACHINES=0 reports this machine only.
"""
from __future__ import annotations

import argparse
import fnmatch
import hashlib
import inspect
import json
import os
import re
import shlex
import socket
import subprocess
import sys
import tempfile
import tomllib
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[1]
# normalize_remote: `host/owner/repo`, the key engram_memory gives this repository's memory (mux/lib, the lane
# tooling's shared module; no __pycache__ there).
sys.path.append(str(ROOT / "mux/lib"))
sys.path.append(str(ROOT / "scripts"))
# The saved machines (Rex hosts and Herdr machines, this machine's backend first): forge-task's own list, shared by
# check_all.py --machine.
sys.path.append(str(ROOT / "skills/forge-pr-workflow/scripts"))
_bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True
from mux_shared import normalize_remote, zsh_missing, zsh_missing_message  # noqa: E402
from bootstrap_sync import is_excluded, is_transient_python_cache  # noqa: E402  the installer's own dir filters
import bootstrap_backups  # noqa: E402
from bootstrap_manifest import PINNED_COMPONENTS, pinned_components, recorded_components  # noqa: E402  which components a record shows
from harness_config import ENV_PYTHON_SHEBANG, HOOK_PYTHON  # noqa: E402  installed launchers' first line
import claude_config  # noqa: E402  the managed settings projection and its comparison, shipped to the probe
import loomatic_paths  # noqa: E402  the install record's path
import render_contracts  # noqa: E402  the root contracts render with a machine's profile
from forge import machine_list  # noqa: E402
sys.dont_write_bytecode = _bytecode
REF = os.environ.get("MACHINE_REPORT_REF") or "origin/main"
OVERLAY_MANIFEST = "loomatic-overlay.toml"  # bootstrap_app.overlay.OVERLAY_MANIFEST (that package is not imported here)
# The installed files come from the reference's own tree, never from the running worktree: the sync roots of its
# config/bootstrap.toml (kind "sync", per platform) and, for the kinds that render more than sync roots
# (CUSTOM_KINDS in scripts/bootstrap_app/core.py), the roots below, in the same shape. A "dir" root lists the
# reference's regular files under its source (`match`: a name pattern); a "selection" root lists the shared
# skills/selection.toml at the reference (skill -> files, copied verbatim under the target; an [optional.<skill>]
# skill is expected where its gating component is, the harness being a default component). A root whose source is not
# at the reference (a file only on this branch) is not expected anywhere until it is.
CUSTOM_ROOTS: dict[str, tuple[dict[str, str], ...]] = {
    "engram-memory": (
        {"source": "engram/bin/agent-memory", "target": "~/.local/bin/agent-memory", "type": "file"},
        {"source": "pi/.pi/agent/packages/engram-memory/cli/engram_memory.py",
         "target": "~/.local/share/agent-memory/engram_memory.py", "type": "file"},
        {"source": "pi/.pi/agent/packages/engram-memory/cli/engram_app",
         "target": "~/.local/share/agent-memory/engram_app", "type": "dir", "match": "*.py"},
    ),
    "claude": (
        {"source": "claude/.claude/CLAUDE.md", "target": "~/.claude/CLAUDE.md", "type": "file"},
        {"source": "skills", "target": "~/.claude/skills", "type": "selection", "selection": "skills/selection.toml"},
    ),
    "codex": ({"source": "codex/.codex/AGENTS.md", "target": "~/.codex/AGENTS.md", "type": "file"},),
    "pi": ({"source": "pi/.pi/agent/AGENTS.md", "target": "~/.pi/agent/AGENTS.md", "type": "file"},),
    "antigravity": ({"source": "antigravity/.gemini/GEMINI.md", "target": "~/.gemini/GEMINI.md", "type": "file"},),
}
REGULAR = ("100644", "100755")  # git tree modes compared; symlinks and submodules are not
LISTED = 8  # file names a warning lists before "and N more"
SECRETS_EXAMPLE = "zsh/.config/zsh/secrets.zsh.example"
SECRETS_LOCAL = "~/.config/zsh/secrets.names.local"  # machine-local extra names (never values), untracked
# Names secrets.zsh.example used to export (the removed codext tmux wrapper's toggles): a machine that still
# exports one is told to delete it, never to add it back to the example.
RETIRED_SECRETS = frozenset({"CODEX_TMUX_AGENT_PANES", "CODEX_TMUX_AGENT_TIMESTAMPS", "CODEX_TMUX_AGENT_COLOR",
                             "CODEX_TMUX_AGENT_VERBOSE", "CODEX_TMUX_AGENT_RENDERER"})
CLAUDE_BASELINE = "claude/.claude/settings.json"
CLAUDE_SYNC = "python3 scripts/bootstrap.py install --yes --skip-dependency-install --components claude"
BACKUP_ROOT = bootstrap_backups.BACKUP_ROOT
KEEP_RUNS = 10
SIGNING = ("codex", "claude", "pi", "antigravity")  # each expected where its component is
ARCH = {"x86_64": "x64", "amd64": "x64", "aarch64": "arm64", "arm64": "arm64"}
EXPORT = re.compile(r"(?m)^[ \t]*export[ \t]+([A-Za-z_][A-Za-z0-9_]*)=(.*)$")

# Runs on the machine with the spec below it: versions, digests, names and presence as one JSON line.
# It never prints a secret value, an auth store's contents or a key.
PROBE = r'''
import hashlib, json, os, pathlib, platform, re, shlex, shutil, socket, subprocess, sys
import glob
from concurrent.futures import ThreadPoolExecutor
home = pathlib.Path.home()
def run(command, timeout=30):
    try:
        done = subprocess.run(command, capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        return done.returncode, done.stdout + done.stderr
    except Exception:
        return None, ""
def version(item):
    name, pin = item
    if pin["command"].startswith("~/"):  # a managed environment's interpreter (Posting has no --version)
        local = home / pin["command"][2:]
        exe = str(local) if local.is_file() else None
    else:
        local = home / ".local/bin" / pin["command"]
        exe = str(local) if local.is_file() else shutil.which(pin["command"])
    if not exe:
        return name, None
    code, out = run([exe, *pin["args"]])
    match = re.search(pin["regex"], out)
    return name, match.group(1) if match else "unreadable"
with ThreadPoolExecutor(8) as pool:
    versions = dict(pool.map(version, SPEC["pins"].items()))
def present(check):  # found, never run: ~/.local/bin or PATH for a command, or the path itself
    return (any((home / ".local/bin" / command).is_file() or shutil.which(command) for command in check["commands"])
            or any(os.path.exists(os.path.expanduser(path)) for path in check["paths"]))
presence = {name: present(check) for name, check in SPEC["presence"].items()}
node = {"path": None, "version": None}
try:
    line = next(l for l in (home / ".local/bin/pi").read_text().splitlines() if l.startswith("exec "))
    node["path"] = shlex.split(line)[1]
    code, out = run([node["path"], "--version"])
    node["version"] = out.strip().removeprefix("v") if code == 0 else None
except Exception:
    pass
try:  # the install record
    record_path = next((p for p in SPEC["records"] if os.path.lexists(home / p)), SPEC["records"][0])
    record = json.loads((home / record_path).read_text())
except Exception:
    record = None
checkout_links = None
try:
    repo = pathlib.Path(os.path.normpath(record["repo"]))
    roots = {repo, repo.resolve()}
    checkout_links = []
    for parent in (home, home / ".local/bin"):
        for entry in sorted(parent.iterdir()) if parent.is_dir() else ():
            if entry.is_symlink():
                target = pathlib.Path(os.path.normpath(entry.parent / os.readlink(entry)))
                if any(target == root or root in target.parents for root in roots):
                    checkout_links.append(str(entry.relative_to(home)))
except Exception:
    pass
# The remembered overlay's [selection] components for this machine (the common table and its label's): names only,
# read from that overlay's manifest; never its files.
overlay_selection = None
try:
    remembered = record.get("overlay") if isinstance(record, dict) else None
    if isinstance(remembered, dict) and remembered.get("path"):
        overlay_selection = {"error": "no tomllib (Python < 3.11)"}
        import tomllib
        overlay_selection = {"error": "not readable"}
        manifest = tomllib.loads((pathlib.Path(remembered["path"]) / SPEC["overlay_manifest"]).read_text())
        machines = manifest.get("machines") or {}
        label = remembered.get("machine")
        tables = [manifest.get("selection") or {}, ((machines.get(label) or {}).get("selection") or {}) if label else {}]
        overlay_selection = {"components": sorted({name for table in tables for name in table.get("components") or []
                                                   if isinstance(name, str)})}
except Exception:
    pass
if record is not None:
    record = {key: record.get(key) for key in SPEC["record_keys"]}
try:  # legacy bootstrap backups in the home root: names only
    legacy_backups = sorted(e.name for e in os.scandir(home) if re.match(r"\.dotfiles-(prestow-.*|backups)$", e.name))
except OSError:
    legacy_backups = None
profile = None  # the root contracts' profile (language, runtime phrases): rendered here, never printed
profile_path = None  # the path it was read from
profile_kind = None  # "other" when that path is a link or no regular file, which the bootstrap refuses
try:  # the first path that exists, even as a broken link (render_contracts.profile_path)
    profile_path = next((p for p in SPEC["profiles"] if os.path.lexists(home / p)), None)
    if profile_path is not None:
        if (home / profile_path).is_symlink() or not (home / profile_path).is_file():
            profile_kind = "other"
        else:
            profile = (home / profile_path).read_text()[:65536]
except (OSError, UnicodeDecodeError):
    profile = None
digests = {}
# A Python launcher in ~/.local/bin starts on the hooks' interpreter link where its source has the env line
# (harness_config.installed_launcher): digested as its source has it. Only this home's link path (as spelled and
# as resolved) is undone, never another prefix ending in the link's relative path.
launcher_lines = {b"#!" + os.fsencode(str(home / SPEC["hook_python"])) + b"\n"}
try:
    launcher_lines.add(b"#!" + os.fsencode(str(home.resolve() / SPEC["hook_python"])) + b"\n")
except (OSError, RuntimeError):
    pass
for path in SPEC["files"]:
    target = home / path
    data = target.read_bytes() if target.is_file() else None
    if data is not None and path.startswith(".local/bin/"):
        prefix = next((line for line in launcher_lines if data.startswith(line)), None)
        if prefix is not None:
            data = SPEC["env_shebang"].encode() + data[len(prefix):]
    digests[path] = hashlib.sha256(data).hexdigest() if data is not None else None
secrets = None
try:
    text = (home / ".config/zsh/secrets.zsh").read_text()
    secrets = sorted(set(re.findall(r"(?m)^[ \t]*export[ \t]+([A-Za-z_][A-Za-z0-9_]*)=", text)))
    del text
except Exception:
    pass
secrets_local = None  # the machine-local names overlay: names and the numbers of unreadable lines, never their text
try:
    overlay_lines = (home / ".config/zsh/secrets.names.local").read_text().splitlines()
    secrets_local = {"names": [], "invalid": []}
    for number, line in enumerate(overlay_lines, 1):
        entry = line.split("#", 1)[0].strip()
        if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", entry):
            secrets_local["names"].append(entry)
        elif entry:
            secrets_local["invalid"].append(number)
    secrets_local["names"] = sorted(set(secrets_local["names"]))
    del overlay_lines
except FileNotFoundError:
    pass
except Exception:  # present but not readable as text (mode, encoding, a directory): say so, never its bytes
    secrets_local = {"unreadable": True}
contexts = None
kubectl = home / ".local/bin/kubectl"
kubectl = str(kubectl) if kubectl.is_file() else shutil.which("kubectl")
if kubectl and ((home / ".kube/config").is_file() or os.environ.get("KUBECONFIG")):
    code, out = run([kubectl, "config", "get-contexts", "-o", "name"])
    contexts = sorted(out.split()) if code == 0 else None
signing = {h: (home / f".ssh/id_ed25519_{h}_github.pub").is_file() for h in SPEC["signing"]}
signers = home / ".config/git/allowed_signers"
allowed = hashlib.sha256(b"".join(sorted(signers.read_bytes().splitlines()))).hexdigest()[:12] if signers.is_file() else None
claude = (home / ".claude/.credentials.json").is_file()
if not claude and sys.platform == "darwin":
    claude = run(["security", "find-generic-password", "-s", "Claude Code-credentials"])[0] == 0
logins = {"claude": claude, "codex": (home / ".codex/auth.json").is_file(), "pi": (home / ".pi/agent/auth.json").is_file(),
          "gh": (home / ".config/gh/hosts.yml").is_file(), "github-auth-key": (home / ".ssh/id_ed25519_herdr_auth").is_file()}
try:
    heavy_cli = home / ".local/bin/lane-heavy"
    heavy_report = json.loads(run([str(heavy_cli) if heavy_cli.is_file() else "lane-heavy", "status", "--json"])[1] or "{}")
    heavy, budget = heavy_report.get("max"), heavy_report.get("lane_budget")
    budget_source = heavy_report.get("lane_budget_source")
except Exception:
    heavy = budget = budget_source = None
memory = pathlib.Path(os.environ.get("PI_ENGRAM_HOME") or home / ".local/share/pi-engram-memory")
sync = "off"
if (memory / "sync.json").exists():
    # agent-memory names the file by the origin's store key; older versions folded the origin into one
    # name shared by distinct origins, read only when the origin recorded in it is this one.
    origin = SPEC["origin"] or ""
    key = hashlib.sha256(("origin:" + origin).encode()).hexdigest()
    legacy = re.sub(r"[^a-z0-9._-]+", "_", origin.lower())
    for path in (memory / "sync-state" / f"{key}.json", memory / "sync-state" / f"{legacy}.json", memory / "sync-state.json"):
        if path.exists():
            try:
                sync = {k: v for k, v in json.loads(path.read_text()).items() if k in ("time", "origin", "pull", "push", "error", "last_ok")}
            except Exception:
                sync = {"time": "unreadable", "error": "unreadable sync state"}
            if path.name == f"{legacy}.json" and sync.get("origin") != origin:
                continue
            break
    else:
        sync = {}
personal_sync = "off"
if (memory / "sync.json").exists():
    path = memory / "sync-state/personal.json"
    try:
        personal_sync = {k: v for k, v in json.loads(path.read_text()).items() if k in ("time", "pull", "push", "error", "last_ok")} if path.exists() else {}
    except Exception:
        personal_sync = {"time": "unreadable", "error": "unreadable sync state"}
socks = {}
for port in SPEC["socks"]:
    try:
        with socket.create_connection(("127.0.0.1", int(port)), timeout=3) as conn:
            conn.sendall(bytes([5, 1, 0]))  # SOCKS5 greeting, no authentication
            socks[port] = "up" if conn.recv(2) == bytes([5, 0]) else "not SOCKS5"
    except OSError:
        socks[port] = "down"
claude_settings = None
if SPEC.get("claude"):
    try:  # settings_drift (claude_config, shipped above): names and states only
        claude_settings = settings_drift(home, SPEC["claude"])
    except Exception:
        claude_settings = {"file": "error"}
# Versions and API revisions only; never starts a server (--autostart=false). cli_api: the API revisions the
# CLI speaks to a server ([low, high]); api: the running server's revision; server_error: why it did not answer.
rex = {"cli": None, "server": None, "cli_api": None, "api": None, "server_error": None}
def rex_api(text):
    found = re.search(r"(?m)^api: revision ([0-9]+)(?: \(supports ([0-9]+) to ([0-9]+)\))?", text)
    return found and (int(found.group(1)), int(found.group(2) or found.group(1)), int(found.group(3) or found.group(1)))
rex_exe = home / ".local/bin/rex"
rex_exe = str(rex_exe) if rex_exe.is_file() else shutil.which("rex")
if rex_exe:
    code, out = run([rex_exe, "version"], timeout=15)
    found = re.search(r"(?m)^rex ([0-9][^\s]*)", out) if code == 0 else None
    rex["cli"] = found.group(1) if found else None
    api = rex_api(out) if code == 0 else None
    rex["cli_api"] = [api[1], api[2]] if api else None
    code, out = run([rex_exe, "--autostart=false", "--timeout=5s", "server", "status"], timeout=15)
    found = re.search(r"(?m)^version: ([0-9][^\s]*)", out) if code == 0 else None
    rex["server"] = found.group(1) if found else None
    api = rex_api(out[found.start():]) if found else None  # the server's lines follow its version
    rex["api"] = api[0] if api else None
    if code != 0:
        last = [line.strip() for line in out.splitlines() if line.strip()][-1:]
        rex["server_error"] = ((last[0][:120] if last else "")
                               + (f" (exit {code})" if code is not None else " (timed out)"))
notify = None  # the root notifier: on/off and the server's host only, never the topic or a token
try:
    notify_path = pathlib.Path(os.environ.get("XDG_CONFIG_HOME") or home / ".config") / "mux/notify.toml"
    if notify_path.is_file():
        from urllib.parse import urlsplit
        try:
            import tomllib
            notify_data = tomllib.loads(notify_path.read_text())
        except ImportError:  # Python < 3.11 (macOS /usr/bin/python3 is 3.9): read only the two top-level keys needed
            notify_data = {}
            for notify_line in notify_path.read_text().splitlines():
                found = re.match(r'\s*(enabled|server)\s*=\s*(true|false|"[^"]*")\s*(#.*)?$', notify_line)
                if not found and re.match(r"\s*(enabled|server)\s*=", notify_line):
                    raise ValueError("unreadable notify setting")  # like tomllib: an unreadable file is an error
                if found:
                    notify_data[found.group(1)] = (found.group(2) == "true" if found.group(1) == "enabled"
                                                   else found.group(2).strip('"'))
        notify = {"enabled": notify_data.get("enabled") is True,
                  "host": urlsplit(str(notify_data.get("server") or "")).hostname or ""}
        del notify_data
except Exception:
    notify = {"error": True}
mux_backend = None  # this machine's backend choice (`mux backend set`), where the mux commands are installed
if (home / ".local/bin/mux").is_file():
    mux_path = pathlib.Path(os.environ.get("XDG_CONFIG_HOME") or home / ".config") / "mux/config.toml"
    try:
        mux_shown = "~/" + str(mux_path.relative_to(home))
    except ValueError:
        mux_shown = str(mux_path)
    mux_backend = {"installed": True, "path": mux_shown, "backend": None, "error": False}
    try:
        if mux_path.is_file():
            try:
                import tomllib
                mux_value = tomllib.loads(mux_path.read_text()).get("backend")
            except ImportError:  # Python < 3.11: the one top-level key needed
                found = re.search(r'(?m)^\s*backend\s*=\s*"([a-z]+)"\s*(#.*)?$', mux_path.read_text())
                mux_value = found.group(1) if found else None
            mux_backend["backend"] = mux_value if mux_value in ("rex", "herdr") else None
    except Exception:
        mux_backend["error"] = True
sshd_clientalive = None
if (SPEC.get("probe_platform") or sys.platform).startswith("linux"):
    # Optional, report-only check. The override is used by the hermetic fake-SSH test;
    # production probes inspect the system config without elevating privileges.
    sshd_root = pathlib.Path(SPEC.get("sshd_config_root") or "/etc/ssh")
    pending, visited = [sshd_root / "sshd_config"], set()
    found, unreadable = False, False
    while pending:
        path = pending.pop(0)
        if path in visited:
            continue
        visited.add(path)
        try:
            lines = path.read_text().splitlines()
        except OSError:
            unreadable = True
            continue
        for line in lines:
            try:
                fields = shlex.split(line, comments=True)
            except ValueError:
                continue
            if not fields:
                continue
            key = fields[0].lower()
            if key == "clientaliveinterval":
                found = True
            elif key == "include":
                for pattern in fields[1:]:
                    candidate = pattern if pattern.startswith("/") else str(sshd_root / pattern)
                    matches = sorted(glob.glob(candidate))
                    if not matches and not os.access(pathlib.Path(candidate).parent, os.R_OK | os.X_OK):
                        unreadable = True
                    pending.extend(pathlib.Path(item) for item in matches)
    sshd_clientalive = "present" if found else "unreadable" if unreadable else "absent"
host = {"platform": sys.platform, "arch": platform.machine().lower()}
print(json.dumps({"notify": notify, "host": host, "rex": rex, "versions": versions, "presence": presence, "pi_node": node, "record": record, "overlay_selection": overlay_selection, "digests": digests, "profile": profile, "profile_path": profile_path, "profile_kind": profile_kind, "secrets": secrets, "secrets_local": secrets_local,
                  "contexts": contexts, "signing": signing, "allowed_signers": allowed, "logins": logins,
                  "heavy_max": heavy, "lane_budget": budget, "lane_budget_source": budget_source, "memory_sync": sync, "memory_sync_personal": personal_sync, "socks": socks, "checkout_links": checkout_links,
                  "sshd_clientalive": sshd_clientalive, "mux_backend": mux_backend,
                  "legacy_backups": legacy_backups, "claude_settings": claude_settings}))
'''


@dataclass
class Machine:
    label: str
    target: str | None = None  # None: this machine
    seen: dict[str, Any] | None = None
    error: str | None = None
    socks: dict[str, tuple[str, str]] = field(default_factory=dict)  # port -> local service command and name
    unbounded: set[str] = field(default_factory=set)  # ports whose forward has no PermitRemoteOpen
    herdr: bool = True  # Herdr reported it reachable (a Rex host-only machine was not pre-checked)
    rex_host: bool = False  # listed as a Rex host (Rex is this machine's backend, or only Rex saved it): judged by Rex
    herdr_state: str | None = None  # a Rex host's Herdr status when Herdr saved it too and it is not reachable
    rex_note: bool = False  # listed as a Herdr machine that Rex saved too: its Rex checks are notes


def git(*args: str, root: Path = ROOT) -> subprocess.CompletedProcess[str]:
    return subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True)


@dataclass(frozen=True)
class Host:
    """A machine's platform as the bootstrap keys it (darwin, linux) and its architecture (x64, arm64)."""
    platform: str | None = None
    arch: str | None = None

    @classmethod
    def of(cls, seen: dict[str, Any] | None) -> Host:
        host = (seen or {}).get("host") or {}
        arch = str(host.get("arch") or "").lower() or None
        return cls(host.get("platform") or None, ARCH.get(arch or "", arch))

    def __str__(self) -> str:
        return f"{self.platform or 'unknown'}-{self.arch or 'unknown'}"


@dataclass(frozen=True)
class Expected:
    """One installed file the reference expects: its component, its source and digest at the reference, and the
    platforms whose sync roots install it (None: every platform)."""
    path: str  # under the home
    component: str
    source: str
    digest: str
    platforms: frozenset[str] | None = None


@dataclass
class Reference:
    ref: str
    commit: str
    manifest: dict[str, Any]
    files: list[Expected]  # the reference's installed files, every component and platform
    secrets: list[str]  # names every machine exports
    optional: list[str]  # toggles that default themselves ("${NAME:-default}"), which a machine may leave out
    origin: str | None
    root: Path = ROOT  # the repository holding commit
    claude: dict[str, Any] | None = None  # claude_config.managed_projection at the reference, if it has a baseline
    claude_error: str | None = None  # why that projection could not be made
    contracts: dict[str, str] = field(default_factory=dict)  # contracts/ at the reference: relative path -> text

    @property
    def pins(self) -> dict[str, dict[str, Any]]:
        pins = {}
        for name, config in self.manifest.get("dependencies", {}).items():
            command = config.get("version_command")
            if config.get("pinned_version") and command and config.get("version_regex"):
                pins[name] = {"command": command[0], "args": command[1:], "regex": config["version_regex"],
                              "pinned": str(config["pinned_version"])}
        return pins

    @property
    def presence(self) -> dict[str, dict[str, list[str]]]:
        """The unpinned dependencies a dependency-only component installs (no version to read: present or not),
        with what finds them: their detect commands and paths."""
        dependencies = self.manifest.get("dependencies", {})
        found = {}
        for component in self.manifest.get("components", {}).values():
            if component.get("kind") != "dependencies":
                continue
            for name in component.get("dependencies", []):
                config = dependencies.get(name, {})
                if not config.get("pinned_version"):
                    found[name] = {"commands": list(config.get("detect_commands", [])),
                                   "paths": list(config.get("detect_paths", []))}
        return found

    def missing_for(self, host: Host, components: set[str], presence: dict[str, bool]) -> dict[str, list[str]]:
        """Component -> its unpinned dependencies for host's platform that the probe did not find."""
        dependencies = self.manifest.get("dependencies", {})
        missing = {}
        for name in sorted(components):
            component = self.manifest.get("components", {}).get(name, {})
            if component.get("kind") != "dependencies":
                continue
            absent = [dep for dep in component.get("dependencies", [])
                      if presence.get(dep) is False and (host.platform is None or host.platform in
                                                         dependencies.get(dep, {}).get("platforms", [host.platform]))]
            if absent:
                missing[name] = absent
        return missing

    def pins_for(self, host: Host) -> dict[str, dict[str, Any]]:
        """The pins the manifest installs on host: a per-host download (urls, binary_paths) needs its selector."""
        if host.platform is None or host.arch is None:
            return self.pins
        arches = self.arch_names(host)
        selectors = {"default", host.platform, *arches, *(f"{host.platform}-{arch}" for arch in arches)}
        dependencies = self.manifest.get("dependencies", {})

        def applies(config: dict[str, Any]) -> bool:
            return any(all(not isinstance(installer.get(key), dict) or selectors & set(installer[key])
                           for key in ("urls", "binary_paths"))
                       for installer in (config.get("installers") or {"default": {}}).values()
                       if isinstance(installer, dict))
        return {name: pin for name, pin in self.pins.items() if applies(dependencies.get(name, {}))}

    @staticmethod
    def arch_names(host: Host) -> tuple[str, ...]:
        """The selectors downloads use for host's arch (scripts/bootstrap_app/downloads.py)."""
        return {"x64": ("x64", "amd64", "x86_64"), "arm64": ("arm64", "aarch64")}.get(host.arch or "", (host.arch,) if host.arch else ())

    @property
    def rex_pin(self) -> str | None:
        """The Linux rex pin: the version every Rex host's server and the Mac's Rex.app should run."""
        pinned = self.manifest.get("dependencies", {}).get("rex", {}).get("pinned_version")
        return str(pinned) if pinned else None

    @property
    def node_pin(self) -> str | None:
        return self.manifest.get("dependencies", {}).get("pi-coding-agent", {}).get("node_version")

    def components_for(self, host: Host, record: dict[str, Any]) -> set[str]:
        """The components a machine is expected to have: the reference's defaults for its platform (its pinned
        selection instead, when its install record pins one: bootstrap.py install --pin-selection), and the
        opt-in ones only when its install record shows them (bootstrap_manifest.recorded_components: named, by a
        former name too, or adopted from the dependencies it lists)."""
        defaults = self.manifest.get("defaults", {}).get("components", {})
        pinned = pinned_components(record)
        chosen = set(defaults.get(host.platform or "", defaults.get("default", [])) if pinned is None else pinned)
        return (chosen | recorded_components(self.manifest, record)) & set(self.manifest.get("components", {}))

    def contract_digests(self, profile: str | None, path: str | None = None) -> dict[str, str]:
        """Installed root contract path -> its digest rendered from the reference's contracts/ with a machine's
        profile (bootstrap renders them so); empty when the reference has no contracts/. A bad profile raises
        ValueError (the bootstrap refuses it too) naming `path` (the profile's path under the home)."""
        if not self.contracts:
            return {}
        values = render_contracts.parse_profile(profile or "", "~/" + (path or render_contracts.PROFILE))
        return {path: hashlib.sha256(render_contracts.render_with(self.contracts.__getitem__, harness, values)
                                     .encode()).hexdigest()
                for harness, path in render_contracts.INSTALLED.items()
                if f"{harness}.md" in self.contracts}

    def expected(self, host: Host, components: set[str]) -> dict[str, Expected]:
        """Installed path -> what the reference installs there on host for components."""
        return {item.path: item for item in self.files if item.component in components
                and (item.platforms is None or host.platform is None or host.platform in item.platforms)}


def tree(commit: str, root: Path = ROOT) -> dict[str, tuple[str, str]]:
    """path -> (mode, object) of every blob at commit."""
    listed = subprocess.run(["git", "-C", str(root), "ls-tree", "-r", "-z", "--full-tree", commit],
                            capture_output=True, check=True).stdout.decode()
    entries = {}
    for line in filter(None, listed.split("\0")):
        meta, _, path = line.partition("\t")
        mode, kind, obj = meta.split()
        if kind in ("blob", "commit"):
            entries[path] = (mode, obj)
    return entries


def blobs(objects: list[str], root: Path = ROOT) -> dict[str, bytes]:
    """Object id -> contents, in one `git cat-file --batch`."""
    if not objects:
        return {}
    out = subprocess.run(["git", "-C", str(root), "cat-file", "--batch"], input="\n".join(objects).encode() + b"\n",
                         capture_output=True, check=True).stdout
    found, index = {}, 0
    while index < len(out):
        header_end = out.index(b"\n", index)
        obj, kind, *size = out[index:header_end].decode().split()
        if kind == "missing":
            index = header_end + 1
            continue
        start = header_end + 1
        found[obj] = out[start:start + int(size[0])]
        index = start + int(size[0]) + 1
    return found


def root_platforms(root: dict[str, Any]) -> frozenset[str] | None:
    """The platforms a sync root installs on (its `platform` and `platforms` keys, as the bootstrap reads them)."""
    allowed = None
    if root.get("platform"):
        allowed = {root["platform"]}
    if root.get("platforms"):
        allowed = set(root["platforms"]) if allowed is None else allowed & set(root["platforms"])
    return None if allowed is None else frozenset(allowed)


def inventory(manifest: dict[str, Any], entries: dict[str, tuple[str, str]],
              read: Any) -> list[tuple[str, str, str, frozenset[str] | None]]:
    """(installed path, component, source, platforms) of every file the manifest's sync roots and CUSTOM_ROOTS
    install, from the tree entries of one commit; read(path) returns a file's bytes in that commit. Sources that
    are not there, not regular files, or outside the home are not expected."""
    found = []
    for name, config in manifest.get("components", {}).items():
        roots = config.get("sync_roots", []) if config.get("kind") == "sync" else CUSTOM_ROOTS.get(name, ())
        for root in roots:
            target, source = str(root.get("target", "")), str(root.get("source", "")).strip("/")
            if not target.startswith("~/") or not source:
                continue
            home_path, platforms = target[2:].rstrip("/"), root_platforms(root)
            owners: dict[str, str] = {}  # installed path -> its gating component, when not this one
            if root.get("type") == "file":
                pairs = [(home_path, source)]
            elif root.get("type") == "selection":
                try:
                    data = tomllib.loads((read(root["selection"]) or b"").decode())
                except (tomllib.TOMLDecodeError, UnicodeDecodeError):
                    data = {}
                skills = [(skill, files, None) for skill, files in dict(data.get("skills") or {}).items()]
                skills += [(skill, entry.get("files"), entry.get("component"))
                           for skill, entry in dict(data.get("optional") or {}).items() if isinstance(entry, dict)]
                pairs = []
                for skill, files, owner in skills:
                    for relative in files if isinstance(files, list) else []:
                        if isinstance(relative, str):
                            pairs.append((f"{home_path}/{skill}/{relative}", f"{source}/{skill}/{relative}"))
                            if isinstance(owner, str) and owner:
                                owners[pairs[-1][0]] = owner
            else:  # a directory, like the bootstrap's sync_directory: its exclude patterns, no Python caches
                prefix, exclude = source + "/", list(root.get("exclude", []))
                pairs = [(f"{home_path}/{path[len(prefix):]}", path) for path in sorted(entries)
                         if path.startswith(prefix) and not is_excluded(path[len(prefix):], exclude)
                         and not is_transient_python_cache(path[len(prefix):])
                         and fnmatch.fnmatch(Path(path).name, root.get("match", "*"))]
            found += [(path, owners.get(path, name), src, platforms) for path, src in pairs
                      if entries.get(src, ("",))[0] in REGULAR]
    return found


def reference(ref: str = REF, root: Path = ROOT) -> Reference:
    commit = git("rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}", root=root).stdout.strip()
    if not commit:
        raise ValueError(f"{ref} is not a commit here; fetch it first")
    entries = tree(commit, root)

    def show(path: str) -> bytes | None:
        return blobs([entries[path][1]], root).get(entries[path][1]) if path in entries else None

    manifest = tomllib.loads((show("config/bootstrap.toml") or b"").decode())
    listed = inventory(manifest, entries, show)
    contents = blobs(sorted({entries[source][1] for _, _, source, _ in listed}), root)
    files = [Expected(path, component, source, hashlib.sha256(contents[entries[source][1]]).hexdigest(), platforms)
             for path, component, source, platforms in listed if entries[source][1] in contents]
    exports = EXPORT.findall((show(SECRETS_EXAMPLE) or b"").decode())
    optional = sorted({name for name, value in exports if f"${{{name}:-" in value})
    secrets = sorted({name for name, _ in exports} - set(optional))
    origin = normalize_remote(git("config", "--get", "remote.origin.url", root=root).stdout.strip())
    claude, claude_error = claude_projection(show(CLAUDE_BASELINE), show(claude_config.RETIRED_SETTINGS))
    sources = {path: item for path, item in entries.items() if path.startswith("contracts/") and item[0] in REGULAR}
    texts = blobs(sorted({item[1] for item in sources.values()}), root)
    contracts = {path.removeprefix("contracts/"): texts[item[1]].decode() for path, item in sources.items()
                 if item[1] in texts}
    return Reference(ref, commit, manifest, files, secrets, optional, origin, root, claude, claude_error, contracts)


def claude_projection(baseline: bytes | None, retired: bytes | None) -> tuple[dict[str, Any] | None, str | None]:
    """(claude_config.managed_projection of the reference's Claude baseline and retired list, None) or (None, why
    not). No baseline at the reference: nothing to compare. The baseline holds no secret (it is in the repository)."""
    if baseline is None:
        return None, None
    try:
        settings = json.loads(baseline)
        if not isinstance(settings, dict):
            raise ValueError(f"{CLAUDE_BASELINE} is not an object")
        declared = claude_config.RetiredSettings()
        if retired is not None:  # its reader takes a path
            with tempfile.TemporaryDirectory() as raw:
                path = Path(raw) / "retired-settings.toml"
                path.write_bytes(retired)
                declared = claude_config.retired_settings(path)
        return claude_config.managed_projection(settings, declared), None
    except (ValueError, UnicodeError, tomllib.TOMLDecodeError) as error:
        return None, str(error)


def branch_only(ref: Reference, head: str = "HEAD") -> list[str]:
    """Installed paths this checkout's HEAD installs that the reference does not: not compared on any machine
    until they reach it (machines install from their checkout at the reference)."""
    commit = git("rev-parse", "--verify", "--quiet", f"{head}^{{commit}}", root=ref.root).stdout.strip()
    if not commit or commit == ref.commit:
        return []
    try:
        entries = tree(commit, ref.root)

        def show(path: str) -> bytes | None:
            return blobs([entries[path][1]], ref.root).get(entries[path][1]) if path in entries else None
        manifest = tomllib.loads((show("config/bootstrap.toml") or b"").decode())
    except (subprocess.CalledProcessError, tomllib.TOMLDecodeError, UnicodeDecodeError):
        return []
    known = {item.path for item in ref.files}
    return sorted({path for path, *_ in inventory(manifest, entries, show)} - known)


def limited(command: list[str]) -> bool:
    """The ssh command limits its forwards' destinations (`-o PermitRemoteOpen=...`, not `any`)."""
    for index, arg in enumerate(command):
        option = command[index + 1] if arg == "-o" and index + 1 < len(command) else arg[2:] if arg.startswith("-o") else ""
        key, _, value = option.replace("=", " ", 1).partition(" ")
        if key.lower() == "permitremoteopen" and value.strip() and value.strip().lower() != "any":
            return True
    return False


# Where each backend's service command keeps its records, and the command that manages them.
SERVICE_RECORDS = (("herdr-service", ("herdr-service",)), ("mux-service", ("mux-service", "rex")))


def service_records() -> list[tuple[str, Path]]:
    """(managing command, record) for every local service record: herdr-service's and Rex mux-service's."""
    state = Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state")
    found = []
    for command, parts in SERVICE_RECORDS:
        directory = state.joinpath(*parts)
        found += [(command, record) for record in sorted(directory.glob("*.json"))] if directory.is_dir() else []
    return found


def socks_forwards(target: str) -> tuple[dict[str, tuple[str, str]], set[str]]:
    """Reverse SOCKS forwards to target (port -> managing command and service name), excluding intentionally
    stopped service specs, and unbounded ports. Both backends' service records count: herdr-service's and Rex
    mux-service's."""
    ports, unbounded = {}, set()
    for cli, record in service_records():
        try:
            data = json.loads(record.read_text())
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict) or data.get("stopped_at"):
            continue
        command = data.get("command") or []
        if command[:1] == ["ssh"] and command[-1:] == [target] and "-R" in command:
            match = re.fullmatch(r"(?:127\.0\.0\.1:|localhost:)?(\d+)", command[command.index("-R") + 1])
            if match:
                ports[match[1]] = (cli, record.stem)
                if not limited(command):
                    unbounded.add(match[1])
    return ports, unbounded


def ssh_agent_warning(label: str, target: str, resolved: str) -> str | None:
    """A WARNING when `ssh -G <target>` (resolved) authenticates through an SSH agent: unattended steps (lanes,
    forge-task's post-merge, respawned forwards) would wait for that agent's approval (an interactive agent such as 1Password's) while nobody looks."""
    settings = dict(line.split(" ", 1) for line in resolved.splitlines() if " " in line)
    agent = settings.get("identityagent", "").strip()
    if agent.lower() == "none":
        return None
    return (f"WARNING machine {label}: SSH to {target} authenticates through an agent ({agent or 'SSH_AUTH_SOCK'}), "
            "so unattended steps can wait for its approval. Remedy here: a Host block for it in ~/.ssh/config.local "
            "with IdentityFile ~/.ssh/id_ed25519_herdr_auth, IdentitiesOnly yes and IdentityAgent none, and that "
            "public key in its ~/.ssh/authorized_keys (docs/github-keys.md)")


def unattended_ssh_hosts(text: str) -> list[str]:
    """The literal host names of the Host blocks in an ssh config text that set IdentityAgent none (patterns with
    *, ? or ! are skipped: `ssh -G` resolves a name, not a pattern)."""
    hosts: list[str] = []
    current: list[str] = []
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        keyword, _, value = line.replace("=", " ", 1).partition(" ")
        keyword, value = keyword.lower(), value.strip()
        if keyword in ("host", "match"):
            current = [name for name in value.split() if keyword == "host" and not any(c in name for c in "*?!")]
        elif keyword == "identityagent" and value.strip('"').lower() == "none":
            hosts += [name for name in current if name not in hosts]
    return hosts


def unattended_ssh_warnings(config_local: Path, resolve: Callable[[str], str | None]) -> list[str]:
    """A WARNING for each host ~/.ssh/config.local marks unattended (IdentityAgent none) whose resolved SSH still
    goes through an agent: an earlier block (typically a Host * agent rule placed before it) set IdentityAgent
    first, and OpenSSH keeps the first value. resolve(host) is `ssh -G host`'s output, None when it failed."""
    try:
        text = config_local.read_text(encoding="utf-8")
    except (OSError, UnicodeError):
        return []
    lines = []
    for host in unattended_ssh_hosts(text):
        resolved = resolve(host)
        if resolved is None:
            continue
        settings = dict(line.split(" ", 1) for line in resolved.splitlines() if " " in line)
        agent = settings.get("identityagent", "").strip()
        if agent.lower() != "none":
            lines.append(f"WARNING ssh: {host} is marked unattended (IdentityAgent none) in ~/.ssh/config.local but "
                         f"resolves through an agent ({agent or 'SSH_AUTH_SOCK'}), so unattended steps can wait for "
                         "its approval. Remedy: move its Host block before every Host * agent rule "
                         "(docs/github-keys.md, order of ~/.ssh/config.local)")
    return lines


def resolve_ssh(host: str) -> str | None:
    try:
        resolved = subprocess.run(["ssh", "-G", host], capture_output=True, text=True, timeout=10)
    except (OSError, subprocess.SubprocessError):
        return None
    return resolved.stdout if resolved.returncode == 0 else None


def ssh_command(target: str, script: str, *options: str) -> list[str]:
    """ssh argv running `script` on a saved machine in a login zsh (its PATH), never prompting (BatchMode)."""
    return ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", *options, target, "zsh -lc " + shlex.quote(script)]


def herdr_states() -> tuple[dict[str, dict[str, Any]], str | None]:
    """`herdr machine status --json` rows by id, and why they could not be read."""
    try:
        rows = json.loads(subprocess.run(["herdr", "machine", "status", "--json"], stdin=subprocess.DEVNULL,
                                         capture_output=True, text=True, timeout=60).stdout or "[]")
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        return {}, str(error)
    return {row.get("id"): row for row in rows if isinstance(row, dict)} if isinstance(rows, list) else {}, None


def saved_machines() -> tuple[list[Machine], list[str]]:
    """Enabled, reachable saved machines to probe (this machine's backend first), and lines for the others.

    A Herdr machine must be reachable in `herdr machine status`; a Rex host has no such state and is probed
    directly (its probe failure is the warning). A machine both saved is judged by the backend that listed it
    (machine_list: this machine's), the other one's state being a note; with no backend chosen here, by both
    alike (both are warnings)."""
    listing = machine_list.saved_machines()
    lines = [f"WARNING machines: not listed ({error})" for error in listing.errors.values()]
    states: dict[str, dict[str, Any]] = {}
    if any(row.herdr_id for row in listing.machines):
        states, error = herdr_states()
        if error:
            lines.append(f"WARNING machines: herdr machine status failed ({error})")
    machines = []
    for row in listing.machines:
        label = row.name
        if not row.enabled:
            lines.append(f"machine {label}: disabled")
            continue
        if row.skipped or not row.target:
            lines.append(f"machine {label}: skipped ({row.skipped})")
            continue
        both = listing.local is None and row.also is not None  # no choice here: neither backend is the other one
        rex_host = row.source == "rex" or both
        rex_note = row.source == "herdr" and row.also == "rex" and not both
        herdr_down = None
        if row.herdr_id:
            state = states.get(row.herdr_id, {})
            if state.get("status") != "reachable":
                herdr_down = (f"{state.get('status') or 'unknown'}"
                              f"{' (' + str(state['error']) + ')' if state.get('error') else ''}")
                if rex_note:  # Herdr is this machine's backend there; Rex saved it too, so it is still probed
                    lines.append(f"WARNING machine {label}: {herdr_down}; Herdr lanes cannot run there "
                                 "(Rex saved it too: probed, its Rex checks are notes)")
                elif both:  # no backend chosen here: Herdr's state is a warning, and Rex's checks are too
                    lines.append(f"WARNING machine {label}: {herdr_down}; Herdr lanes cannot run there "
                                 "(Rex saved it too: probed, its Rex checks count)")
                elif not rex_host:  # a Rex host is still probed: its Rex lanes need only its Rex server
                    lines.append(f"WARNING machine {label}: {herdr_down}; lanes cannot run there")
                    continue
        socks, unbounded = socks_forwards(row.target)
        machines.append(Machine(label, row.target, socks=socks, unbounded=unbounded,
                                herdr=row.herdr_id is not None and herdr_down is None, rex_host=rex_host,
                                herdr_state=herdr_down if rex_host and not both else None, rex_note=rex_note))
        try:
            resolved = subprocess.run(["ssh", "-G", row.target], capture_output=True, text=True, timeout=10)
            warning = ssh_agent_warning(label, row.target, resolved.stdout) if resolved.returncode == 0 else None
        except (OSError, subprocess.SubprocessError):
            warning = None
        if warning:
            lines.append(warning)
    return machines, lines


def probe(machine: Machine, ref: Reference) -> Machine:
    spec = {"pins": ref.pins, "presence": ref.presence, "files": sorted({item.path for item in ref.files}), "profiles": [render_contracts.PROFILE],
            "records": [loomatic_paths.INSTALL_RECORD], "record_keys": ["commit", "time", "components", "dependencies", PINNED_COMPONENTS], "overlay_manifest": OVERLAY_MANIFEST, "signing": list(SIGNING), "origin": ref.origin,
            "socks": list(machine.socks), "claude": ref.claude,
            "hook_python": HOOK_PYTHON, "env_shebang": ENV_PYTHON_SHEBANG.decode(),
            "sshd_config_root": os.environ.get("MACHINE_REPORT_SSHD_CONFIG_ROOT"),
            "probe_platform": os.environ.get("MACHINE_REPORT_TEST_PLATFORM")}
    script = (f"from __future__ import annotations\nSPEC = {json.dumps(spec)!r}\nimport json as _json\n"
              f"SPEC = _json.loads(SPEC)\n{inspect.getsource(claude_config.settings_drift)}\n{PROBE}")
    if machine.target is None:
        command = [sys.executable, "-"]
    else:
        command = ssh_command(machine.target, "python3 -")
    result = None
    try:
        result = subprocess.run(command, input=script, capture_output=True, text=True, timeout=120)
        machine.seen = json.loads(result.stdout.strip().splitlines()[-1])
    except (OSError, ValueError, IndexError, subprocess.SubprocessError):
        machine.error = (zsh_missing_message(machine.label, machine.target)
                         if machine.target is not None and result is not None
                         and zsh_missing(command, result.returncode)
                         else "the local probe failed" if machine.target is None
                         else "reachable in Herdr but not over SSH (BatchMode) for the report" if machine.herdr
                         else "not reachable over SSH (BatchMode) for the report")
    return machine


def behind(commit: str, ref: Reference) -> str:
    if commit == ref.commit:
        return "current"
    count = git("rev-list", "--count", f"{commit}..{ref.commit}", root=ref.root)
    if count.returncode != 0:
        return f"at {commit[:12]}, unknown here"
    ahead = git("rev-list", "--count", f"{ref.commit}..{commit}", root=ref.root).stdout.strip()
    return f"at {commit[:12]}, {count.stdout.strip()} behind{f' and {ahead} ahead of' if ahead not in ('', '0') else ''} {ref.ref}"


def overlay_selection_lines(selection: object, ref: Reference, components: set[str], recorded: list[str],
                            there: str, checkout: str, notes: list[str]) -> list[str]:
    """The components the machine's remembered overlay selects ([selection] and its label's) that it does not have
    (a full install adds them); a name the reference renamed (renamed_from) counts as the current one, one it does
    not know is a note."""
    if not isinstance(selection, dict):
        return []
    if selection.get("error"):
        notes.append(f"overlay selection not checked {there}: the remembered overlay's {OVERLAY_MANIFEST}: "
                     f"{selection['error']}")
        return []
    known = ref.manifest.get("components", {})
    renamed = {former: name for name, config in known.items()
               for former in (config.get("renamed_from") or []) if isinstance(former, str)}
    selected = [renamed.get(name, name) for name in selection.get("components") or []]
    installed = components | {renamed.get(name, name) for name in recorded}  # a record still naming a former name
    unknown = sorted({name for name in selected if name not in known})
    if unknown:
        notes.append(f"overlay selection names components {ref.ref} does not have: {', '.join(unknown)}")
    missing = sorted({name for name in selected if name in known and name not in installed})
    if not missing:
        return []
    return [f"overlay selection not installed {there}: {', '.join(missing)}. Remedy {there}, {checkout}: "
            "python3 scripts/bootstrap.py install --yes (the remembered overlay adds them to the defaults)"]


def report(machine: Machine, ref: Reference, everyone: list[Machine]) -> list[str]:
    """This machine's lines: one per problem with its remedy, or one ok line."""
    name = machine.label
    if machine.error or machine.seen is None:
        return [f"WARNING machine {name}: {machine.error}"]
    seen = machine.seen
    there = "here" if machine.target is None else "there"
    checkout = f"in its Loomatic checkout at {ref.ref}"
    problems: list[str] = []
    notes: list[str] = []
    record = seen.get("record") or {}
    recorded = set(record.get("dependencies") or [])
    host = Host.of(seen)
    if host.platform == "linux" and machine.target is not None:
        sshd = seen.get("sshd_clientalive")
        if sshd == "absent":
            problems.append("sshd has no ClientAliveInterval. Remedy: docs/linux-bootstrap-runbook.md#sshd-clientalive-on-a-linux-machine")
        elif sshd == "unreadable":
            notes.append("sshd ClientAliveInterval not checked: sshd configuration files are not readable without root")
    components = ref.components_for(host, record)
    # A machine with a pinned selection (bootstrap.py install --pin-selection) is judged against that selection only:
    # its pins are those its install record lists (a pin starts the record afresh), not every tool present there.
    pinned = pinned_components(record) is not None
    # Pins the manifest installs on this platform and arch: every one present there, and any recorded as installed.
    wrong = []
    for dep, pin in ref.pins_for(host).items():
        found = (seen.get("versions") or {}).get(dep)
        if (found is None or pinned) and dep not in recorded:
            continue
        if found != pin["pinned"]:
            wrong.append((dep, f"{dep} {found or 'missing'} (pin {pin['pinned']})"))
    node = seen.get("pi_node") or {}
    if ref.node_pin and (seen.get("versions") or {}).get("pi-coding-agent") and (not pinned or "pi-coding-agent" in recorded):
        expected = f"/.nvm/versions/node/v{ref.node_pin}/bin/node"
        if node.get("version") != ref.node_pin or not str(node.get("path") or "").endswith(expected):
            wrong.append(("pi-coding-agent", f"Pi's Node {node.get('version') or 'unreadable'} at "
                                             f"{node.get('path') or 'no shim'} (pin {ref.node_pin} through nvm)"))
    problems += rex_drift(seen, ref, host, there, checkout)
    rex_notes: list[str] = []
    if machine.rex_host or machine.rex_note:
        local = next((m.seen for m in everyone if m.target is None and m.seen), None) or {}
        found = rex_host_problems(seen, local.get("rex") if isinstance(local.get("rex"), dict) else {}, host,
                                  there, checkout)
        # Symmetric with a Rex host's Herdr state: on a Herdr machine Rex saved too, Rex is the other backend.
        (problems if machine.rex_host else rex_notes).extend(found)
    problems += overlay_selection_lines(seen.get("overlay_selection"), ref, components,
                                        list(record.get("components") or []), there, checkout, notes)
    for component, absent in ref.missing_for(host, components, seen.get("presence") or {}).items():
        problems.append(f"{component} is installed but {', '.join(absent)} is missing {there}. Remedy {there}, {checkout}: "
                        f"python3 scripts/bootstrap.py install --yes --components {component} --dependencies none")
    if wrong:
        deps = ",".join(dict.fromkeys(dep for dep, _ in wrong))
        problems.append(f"pins differ from {ref.ref}: " + "; ".join(text for _, text in wrong)
                        + f". Remedy {there}, {checkout}: python3 scripts/bootstrap.py deps install --yes --dependencies {deps}")
    # Installed commit and files: what the reference installs for this platform and these components.
    commit = record.get("commit")
    digests = seen.get("digests") or {}
    try:  # the root contracts are rendered with the machine's profile, not copied
        if seen.get("profile_kind") == "other":  # the bootstrap refuses it (render_contracts.load_profile)
            raise ValueError(f"~/{seen.get('profile_path')}: the profile must be a regular file")
        rendered = ref.contract_digests(seen.get("profile"), seen.get("profile_path"))
    except (ValueError, KeyError) as error:
        rendered = {}
        problems.append(f"profile: {error}. Remedy {there}: fix ~/{seen.get('profile_path') or render_contracts.PROFILE} "
                        "(config/profile.example.toml), then sync")
    drift = {path: digests.get(path) for path, item in sorted(ref.expected(host, components).items())
             if digests.get(path) != rendered.get(path, item.digest)}
    differ = listing([f"~/{path}" for path, digest in drift.items() if digest is not None])
    unsynced = listing([f"~/{path}" for path, digest in drift.items() if digest is None])
    stale = "; ".join(filter(None, (differ and "files differ: " + differ, unsynced and "files missing: " + unsynced)))
    if not commit:
        problems.append(f"no install record (~/{loomatic_paths.INSTALL_RECORD}){'; ' + stale if stale else ''}. "
                        f"Remedy {there}, once, {checkout}: python3 scripts/bootstrap.py install --yes")
    elif commit != ref.commit:
        problems.append(f"installed commit {behind(commit, ref)}{'; ' + stale if stale else ''}. "
                        f"Remedy {there}, {checkout}: python3 scripts/bootstrap.py install --yes --changed-since installed")
    elif stale:
        problems.append(f"installed files do not match {ref.ref}: {stale}. "
                        f"Remedy {there}, {checkout}: python3 scripts/bootstrap.py install --yes --skip-dependency-install")
    # The managed projection of ~/.claude/settings.json (merged, not copied), where the claude component is.
    claude = "claude" in components and ref.claude is not None and isinstance(seen.get("claude_settings"), dict)
    if claude:
        found, claude_notes = claude_settings_lines(seen["claude_settings"], ref, there, checkout)
        problems += found
        notes += claude_notes
    links = seen.get("checkout_links") or []
    if links:
        problems.append(f"symlinks into the Loomatic checkout (stow-era leftovers; the bootstrap installs real files): "
                        f"{', '.join('~/' + link for link in links)}. Remedy {there}: remove those links "
                        f"(rm on the link; the checkout keeps its files)")
    legacy = seen.get("legacy_backups") or []
    if legacy:
        problems.append(f"old bootstrap backups in the home root ({len(legacy)}): "
                        f"{', '.join('~/' + name for name in legacy)}. Remedy {there}: review them, then delete them "
                        f"or move them out of the home root by hand (bootstrap now backs up under ~/{BACKUP_ROOT}/ "
                        f"and keeps the {KEEP_RUNS} most recent runs)")
    # Names only: secrets against the canonical example plus the machine-local names overlay.
    secrets = seen.get("secrets")
    overlay = seen.get("secrets_local") or {}
    if overlay.get("invalid"):
        bad = overlay["invalid"]
        problems.append(f"{SECRETS_LOCAL} line{'s' if len(bad) > 1 else ''} {', '.join(map(str, bad))} "
                        f"{'are not names' if len(bad) > 1 else 'is not a name'} (one NAME per line, # comments, "
                        f"never a value). Remedy {there}: fix {'those lines' if len(bad) > 1 else 'that line'}")
    if overlay.get("unreadable"):
        problems.append(f"{SECRETS_LOCAL} exists but cannot be read as UTF-8 text. Remedy {there}: check its "
                        "permissions and encoding (one NAME per line)")
    expected_names = set(ref.secrets) | set(overlay.get("names") or [])
    retired = sorted(set(secrets or []) & RETIRED_SECRETS - expected_names - set(ref.optional))
    if retired:
        problems.append(f"secrets.zsh still exports retired name{'s' if len(retired) > 1 else ''} "
                        f"{', '.join(retired)}. Remedy {there}: delete {'them' if len(retired) > 1 else 'it'} "
                        "from ~/.config/zsh/secrets.zsh")
    if secrets is None:
        problems.append(f"no ~/.config/zsh/secrets.zsh. Remedy {there}: copy {SECRETS_EXAMPLE} and fill it in")
    # The example may list only optional names ("${NAME:-}"): it still defines which names are expected.
    elif (ref.secrets or ref.optional) and (expected_names - set(secrets)
                          or set(secrets) - expected_names - set(ref.optional) - RETIRED_SECRETS):
        missing = sorted(expected_names - set(secrets))
        extra = sorted(set(secrets) - expected_names - set(ref.optional) - RETIRED_SECRETS)
        problems.append("secrets.zsh names differ from secrets.zsh.example"
                        + (f" and {SECRETS_LOCAL}" if overlay.get("names") else "") + ": "
                        + "; ".join(filter(None, (missing and "missing " + ", ".join(missing),
                                                  extra and "extra " + ", ".join(extra))))
                        + f". Remedy: add the missing names to ~/.config/zsh/secrets.zsh {there}, and new names "
                          f"(without values) to {SECRETS_EXAMPLE}, or a name only this machine needs to "
                          f"{SECRETS_LOCAL} {there}")
    # Presence: the signing key of each harness expected there (an opt-in one only where its install record lists
    # it), allowed_signers and logins.
    absent = [f"{h} signing key" for h, ok in (seen.get("signing") or {}).items() if not ok and h in components]
    # A pinned machine is asked only for the logins of the harnesses it selects.
    absent += [f"{login} login" if login != "github-auth-key" else "GitHub auth key"
               for login, ok in (seen.get("logins") or {}).items()
               if not ok and not (pinned and login in SIGNING and login not in components)]
    if not seen.get("allowed_signers"):
        absent.append("~/.config/git/allowed_signers")
    if absent:
        problems.append(f"missing {', '.join(absent)}. Remedy {there}: docs/github-keys.md for keys; logins are the user's")
    # Cross-machine: pinned tools against the first machine of the same platform and arch (what the manifest
    # installs differs across them); kube contexts and allowed_signers against this machine, on every machine.
    # A machine with a pinned selection installs other tools by design: it is neither compared nor a peer.
    peer = next((other for other in everyone if other.seen and Host.of(other.seen) == host
                 and pinned_components(other.seen.get("record") or {}) is None), None)
    if not pinned and peer is not None and peer is not machine and host.platform and host.arch:
        mine = {dep for dep, version in (seen.get("versions") or {}).items() if version}
        theirs = {dep for dep, version in (peer.seen.get("versions") or {}).items() if version}
        if mine != theirs:
            problems.append(f"pinned tools differ from {peer.label} (also {host}): "
                            + "; ".join(filter(None, (theirs - mine and "absent " + ", ".join(sorted(theirs - mine)),
                                                      mine - theirs and "extra " + ", ".join(sorted(mine - theirs)))))
                            + f". Remedy {there}, {checkout}: python3 scripts/bootstrap.py deps install --yes --dependencies "
                            + ",".join(sorted(theirs - mine) or sorted(mine - theirs)))
    first = everyone[0]  # this machine: each saved machine is compared with it
    if first is not machine and first.seen:
        if (seen.get("contexts") or []) != (first.seen.get("contexts") or []):
            a, b = set(seen.get("contexts") or []), set(first.seen.get("contexts") or [])
            problems.append(f"kube contexts differ from {first.label}: "
                            + "; ".join(filter(None, (b - a and "missing " + ", ".join(sorted(b - a)),
                                                      a - b and "extra " + ", ".join(sorted(a - b)))))
                            + f". Remedy {there}: az aks get-credentials for each missing context (the user's login)")
        if seen.get("allowed_signers") and first.seen.get("allowed_signers") and \
                seen["allowed_signers"] != first.seen["allowed_signers"]:
            problems.append(f"allowed_signers differs from {first.label}. Remedy: docs/github-keys.md, the same file on every machine")
    # Runtime: Engram sync and SOCKS forwards.
    sync, personal = seen.get("memory_sync"), seen.get("memory_sync_personal")
    sync_text = memory_sync(sync) + (f", personal {memory_sync(personal)}" if personal not in (None, "off") else "")
    # "deferred (lane)": a sync inside a delegated lane, which commits but leaves the push to one outside a lane.
    for label, state in (("Engram memory sync", sync), ("Engram personal memory sync", personal)):
        if isinstance(state, dict) and state and (state.get("error") or state.get("pull") != "ok"
                                                  or state.get("push") not in ("ok", "nothing", "deferred (lane)")):
            problems.append(f"{label} failed: {memory_sync(state)}. Remedy {there}, {checkout}: agent-memory sync")
    # A forward is the coordinator's service (herdr-service or Rex mux-service), never a sync: each remedy is
    # here, on this machine.
    for port, state in sorted((seen.get("socks") or {}).items()):
        cli, service = machine.socks.get(port, ("mux-service", "<service>"))
        if state != "up":
            problems.append(f"SOCKS forward 127.0.0.1:{port} {state}. Remedy here: {cli} restart {service}")
        if port in machine.unbounded:
            problems.append(f"SOCKS forward 127.0.0.1:{port} has no PermitRemoteOpen: every process there reaches "
                            f"any host this machine reaches. Remedy here: start {cli} {service} with "
                            "-o PermitRemoteOpen=<host:port ...> (docs/orchestration.md, Borrowed network egress)")
    notify = seen.get("notify")
    if isinstance(notify, dict) and notify.get("error"):
        problems.append(f"~/.config/mux/notify.toml cannot be read. Remedy {there}: mux notify status, then fix it "
                        "or switch off with mux notify off (docs/notify.md)")
    noted = [f"machine {name}: note: {note}" for note in notes]
    if machine.herdr_state:  # Herdr is the other backend on a Rex host: never a warning there
        noted.append(f"machine {name}: note: Herdr {machine.herdr_state}: only Herdr lanes need it, Rex lanes use "
                     "its Rex server")
    noted += [f"machine {name}: note: Rex: {note} (only Rex lanes need it, Herdr lanes use its Herdr)"
              for note in rex_notes]
    choice = seen.get("mux_backend")
    if isinstance(choice, dict) and choice.get("installed") and choice.get("backend") not in ("rex", "herdr"):
        why = "cannot be read" if choice.get("error") else "sets no backend"
        noted.append(f"machine {name}: note: no mux backend chosen ({choice.get('path')} {why}): there is no "
                     "built-in one, so outside a Rex or Herdr session lane start, mux-job run, mux-service start "
                     f"and mux-layout stop there (exit 2). Remedy {there}: mux backend set rex|herdr (or "
                     "bootstrap.py install --mux-backend rex|herdr)")
    if problems:
        on = [f"machine {name}: {notify_state(notify)}"] if isinstance(notify, dict) and notify.get("enabled") else []
        return [f"WARNING machine {name}: {problem}" for problem in problems] + noted + on
    socks = "".join(f", SOCKS forward 127.0.0.1:{port} up" for port in sorted(seen.get("socks") or {}))
    rex = seen.get("rex") if isinstance(seen.get("rex"), dict) else {}
    if machine.rex_host:
        api = f", API {rex['api']}" if rex.get("api") is not None else ""
        socks = f", Rex server {rex.get('server')}{api}{socks}"
    return [f"machine {name}: matches {ref.ref} ({ref.commit[:12]}): pins, Pi's Node, installed commit and files, "
            f"{'managed Claude settings, ' if claude and not notes else ''}names; lane-heavy {seen.get('heavy_max')} "
            f"slots, {lane_budget(seen)}, {notify_state(notify)}, memory sync {sync_text}{socks}"] + noted


def rex_drift(seen: dict[str, Any], ref: Reference, host: Host, there: str, checkout: str) -> list[str]:
    """Rex against the Linux pin: the Mac's Rex.app (it updates itself: the pin follows it) and each Linux host's
    running server (it keeps its version until it restarts). Nothing without a pin or a Rex there."""
    pin = ref.rex_pin
    rex = seen.get("rex") if isinstance(seen.get("rex"), dict) else {}
    running = rex.get("server") or (rex.get("cli") if host.platform == "darwin" else None)
    if not pin or not running or running == pin:
        return []
    if host.platform == "darwin":
        return [f"Rex.app runs Rex {running}, the Linux rex pin is {pin}: Rex hosts lag this Mac. Remedy: move "
                f"[dependencies.rex] in config/bootstrap.toml to {running} (version, release_commit, URLs and SHA-256 "
                "from https://blob.superlogical.com/api/releases/rex/stable), then sync each Linux Rex host"]
    return [f"the Rex server runs {running}, the pin is {pin}. Remedy {there}, {checkout}: python3 scripts/bootstrap.py "
            "deps install --yes --dependencies rex, then, when none of its sessions is needed, systemctl --user restart "
            "rex.service (ends that server's sessions; the user's call)"]


def rex_host_problems(seen: dict[str, Any], local: dict[str, Any], host: Host, there: str, checkout: str) -> list[str]:
    """A Rex host as Rex lanes need it (`rex -S HOST`, never starting a server): a rex there, its server answering,
    and that server's API revision within the range this machine's rex speaks. Its version is rex_drift's."""
    rex = seen.get("rex") if isinstance(seen.get("rex"), dict) else {}
    darwin = host.platform == "darwin"
    if not rex.get("cli"):
        install = (f", {checkout}: python3 scripts/bootstrap.py deps install --yes --dependencies rex-app (Rex.app "
                   "from its cask; without Homebrew from https://www.superlogical.com/rex/download)" if darwin else
                   f", {checkout}: python3 scripts/bootstrap.py deps install --yes --dependencies rex")
        start = ("open Rex.app" if darwin
                 else "start its Rex server (docs/linux-bootstrap-runbook.md#rex-server-linux-only)")
        return [f"no rex there: Rex lanes cannot run there. Remedy {there}{install}, then {start}"]
    if not rex.get("server"):
        start = ("open Rex.app" if darwin
                 else "systemctl --user start rex.service (docs/linux-bootstrap-runbook.md#rex-server-linux-only)")
        why = f" ({rex['server_error']})" if rex.get("server_error") else ""
        return [f"its Rex server does not answer rex server status{why}: Rex lanes cannot run there. "
                f"Remedy {there}: {start}"]
    span, api = local.get("cli_api"), rex.get("api")
    if isinstance(span, list) and len(span) == 2 and isinstance(api, int) and not span[0] <= api <= span[1]:
        return [f"its Rex server speaks API revision {api}, this machine's rex {local.get('cli')} speaks {span[0]} "
                f"to {span[1]}: Rex lanes from here cannot drive it. Remedy: bring both to the rex pin "
                "(config/bootstrap.toml [dependencies.rex]; Rex.app on a Mac updates itself)"]
    return []


def claude_settings_lines(state: dict[str, Any], ref: Reference, there: str, checkout: str) -> tuple[list[str], list[str]]:
    """(warnings, notes) for one machine's ~/.claude/settings.json from claude_config.settings_drift's names and
    states: a warning per kind of drift a Claude sync fixes (managed leaves and rules, managed hooks, retired
    settings), and one note when a sync would refuse the file, so would fix none of it."""
    sync = f"Remedy {there}, {checkout}: {CLAUDE_SYNC}"
    target = "~/.claude/settings.json"
    if state.get("file") == "error":
        return [], [f"managed {target} not compared: the comparison failed on the machine"]
    if state.get("file") in ("unreadable", "not an object"):
        return [], [f"{target} is {'not valid JSON' if state['file'] == 'unreadable' else 'not a JSON object'}, "
                    f"so a sync refuses it. Remedy {there}: repair it by hand, then {CLAUDE_SYNC}"]
    found = []
    if state.get("file") == "absent":
        found.append(f"{target} missing")
    leaves = [f"{path} {how}" for path, how in sorted((state.get("leaves") or {}).items())]
    leaves += [f"permissions.{field} missing {', '.join(rules)}" for field, rules in sorted((state.get("rules") or {}).items())]
    if leaves:
        found.append(f"managed settings in {target} differ from {ref.ref}: {listing(leaves)}")
    hooks = [f"{event} lane guard group {how}" for event, how in sorted((state.get("hooks") or {}).items())]
    if hooks:
        found.append(f"managed hooks in {target} differ from {ref.ref}: {listing(hooks)}")
    retired = list(state.get("retired") or [])
    if retired:
        found.append(f"retired settings still in {target}: {listing(retired)}")
    blockers = state.get("blockers") or []
    if blockers:
        drift = f"; it leaves as they are: {'; '.join(found)}" if found else ""
        return [], [f"a Claude sync refuses {target} ({', '.join(blockers)}){drift}. Remedy {there}: resolve that by "
                    f"hand (an apiKeyHelper goes before subscription use), then {CLAUDE_SYNC}"]
    return [f"{item}. {sync}" for item in found], []


def listing(items: list[str]) -> str:
    """Up to LISTED items, then how many more."""
    more = f" and {len(items) - LISTED} more" if len(items) > LISTED else ""
    return ", ".join(items[:LISTED]) + more


def lane_budget(seen: dict) -> str:
    """The machine's lane budget, from its lane-heavy (LANE_HEAVY_LANE_BUDGET, else
    cores / 1.5)."""
    if seen.get("lane_budget") is None:
        return "lane budget unknown"
    source = seen.get("lane_budget_source")
    override = f" ({source})" if source == "LANE_HEAVY_LANE_BUDGET" else ""
    return f"lane budget {seen['lane_budget']}{override}"


def notify_state(state: object) -> str:
    """The root notifier's state in a few words: on with the server's host, or off (never the topic or a token)."""
    if not isinstance(state, dict) or state.get("error") or not state.get("enabled"):
        return "notify off" if not (isinstance(state, dict) and state.get("error")) else "notify unreadable"
    return f"notify on ({state.get('host') or 'no server'})"


def memory_sync(state: object) -> str:
    """The machine's last Engram sync for this repository (or of its personal store), in a few words."""
    if state in (None, "off"):
        return "off"
    if not isinstance(state, dict) or not (state.get("pull") or state.get("error")):
        return "set up, not run yet"
    text = f"{state.get('time')} pull {state.get('pull')} push {state.get('push')}"
    return text + (f" ({state['error']})" if state.get("error") else "")


def machine_lines(ref: Reference | None = None, *, remote: bool = True) -> list[str]:
    try:
        ref = ref or reference()
    except (ValueError, tomllib.TOMLDecodeError, subprocess.CalledProcessError) as error:
        return [f"WARNING machines: no reference ({error})"]
    machines = [Machine(f"{socket.gethostname().split('.')[0]} (this machine)")]
    lines: list[str] = []
    if remote:
        saved, lines = saved_machines()
        machines += saved
    with ThreadPoolExecutor(max_workers=min(8, len(machines))) as pool:
        list(pool.map(lambda m: probe(m, ref), machines))
    out = []
    for machine in machines:
        out += report(machine, ref, machines)
    lines += unattended_ssh_warnings(Path.home() / ".ssh/config.local", resolve_ssh)
    if ref.claude_error:
        lines.append(f"WARNING machines: managed Claude settings not compared, {ref.ref}'s {CLAUDE_BASELINE} or "
                     f"{claude_config.RETIRED_SETTINGS} is unusable ({ref.claude_error}). Remedy: fix them on {ref.ref}")
    pending = branch_only(ref)
    if pending:  # not a machine's drift: a sync at the reference would not bring them
        lines.append(f"machines: not compared until on {ref.ref} (only on this checkout's HEAD): "
                     + listing([f"~/{path}" for path in pending]))
    return out + lines


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--ref", default=REF, help=f"the reference commit (default {REF})")
    args = parser.parse_args()
    try:
        ref = reference(args.ref)
    except (ValueError, tomllib.TOMLDecodeError, subprocess.CalledProcessError) as error:
        print(f"[check_machines] WARNING no reference: {error}")
        return 0
    for line in machine_lines(ref, remote=os.environ.get("HERDR_CHECK_MACHINES") != "0"):
        print(f"[check_machines] {line}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
