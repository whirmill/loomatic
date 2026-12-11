"""Break-glass coordinator handoff between Rex and Herdr (`mux handoff`).

CLI-only and usable over SSH without GUI focus:
- Resolves a source coordinator block (Rex) or pane (Herdr) by ID, label/agent name, or REX_BLOCK / HERDR_PANE_ID.
- Reads Rex `program_resume_records` (requiring `chosen: true` and `trusted: true`) or Herdr `agent_session` + cwd.
- Dry run by default: prints the planned handoff with allowlisted argv flags only and NO environment variables,
  mutating nothing.
- With `--yes`: preflights the target multiplexer, stops the source gracefully, verifies the source process is gone
  and its resume/status record cleared within the grace period, starts exactly one unfocused resumed instance in the
  same cwd on the target, and (with `--adopt-lanes`) atomically updates `coordinator` on owned lanes under
  `mux_lane.state.records_locked()`.
- Refuses (non-zero exit, no mutation):
  1. inside a delegated lane (`LOOMATIC_LANE` set, or a lane started before the rename);
  2. targeting a lane block or pane;
  3. without a valid chosen+trusted resume record (Rex) or valid `agent_session` (Herdr), naming manual resume hints;
  4. while the source process is still alive (or its resume/status record has not cleared) after the grace period.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import time
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import unquote, urlsplit

import mux_shared
from mux_lane.errors import StateLockBusy
from mux_lane.sessions import RESUME_ARGS
from mux_lane.state import lane_records, lock_timeout, read_json, records_locked, state_dir, write_json
from mux_rex import client

BACKENDS = ("rex", "herdr")
SHELLS = frozenset({"sh", "bash", "zsh", "dash", "ksh", "fish", "login"})
REX_NOT_FOUND = client.NOT_FOUND
HERDR_PANE_RE = re.compile(r"w[^:\s]+:p\d+")
DEFAULT_CALL_S = 30.0
DEFAULT_GRACE_S = 10.0
DEFAULT_POLL_S = 0.2

# Harness normalization and manual resume hints (refusal #3).
HARNESS_ALIASES = {
    "claude": "claude",
    "claude-code": "claude",
    "codex": "codex",
    "pi": "pi",
    "agy": "agy",
    "antigravity": "agy",
    "antigravity-cli": "agy",
    "antigravity_cli": "agy",
}
MANUAL_HINTS = {
    "claude": "claude --resume <session-id>",
    "codex": "codex resume <session-id> (or codex resume --last)",
    "pi": "pi --session <session-id-or-path> (or pi --resume)",
    "agy": "agy --conversation <conversation-id> (or agy --continue)",
}

# Strict dry-run argv allowlist: everything outside these sets is replaced with "<redacted>".
ALLOW_BOOL_FLAGS = frozenset({
    "--continue", "--last", "--all", "--fork-session", "--no-session", "--verbose",
    "--dangerously-skip-permissions", "--dangerously-bypass-approvals-and-sandbox",
    "--dangerously-bypass-hook-trust",
})
ALLOW_VALUE_FLAGS = frozenset({
    "--resume", "-r", "--session", "--session-id", "--session-dir", "--fork",
    "--conversation", "--model", "-m", "--provider", "--thinking", "--effort",
    "--permission-mode", "--mode", "--agent", "--name", "-n", "--project", "--cwd", "-C",
})
# Program-specific short flags that carry secrets on another harness (-c on codex is --config; -p on claude is --print).
ALLOW_BOOL_BY_PROG = {
    "claude": frozenset({"-c"}),
    "pi": frozenset({"-c"}),
    "agy": frozenset({"-c"}),
}
ALLOW_VALUE_BY_PROG = {
    "codex": frozenset({"--profile", "-p"}),
}


class HandoffError(Exception):
    def __init__(self, message: str, status: int = 1) -> None:
        super().__init__(message)
        self.status = status


@dataclass(frozen=True)
class SourceSpec:
    backend: str
    id: str
    workspace_id: str | None
    workspace_label: str | None
    label: str | None
    agent_name: str | None
    program: str | None
    cwd: str
    command: list[str]
    env_vars: list[str]  # trusted record env (Rex only): NEVER printed or logged
    owner_pid: int | None
    owner_name: str | None
    agent_pids: frozenset[int]


def call_timeout(env: Mapping[str, str]) -> float:
    raw = mux_shared.call_s_env(env)  # LANE_CALL_S, MUX_CALL_S, HERDR_LANE_CALL_S, HERDR_CALL_S
    if not raw:
        return DEFAULT_CALL_S
    try:
        value = float(raw)
    except ValueError:
        return DEFAULT_CALL_S
    return value if value > 0 else DEFAULT_CALL_S


def default_grace(env: Mapping[str, str]) -> float:
    raw = env.get("MUX_HANDOFF_GRACE_S")
    if not raw:
        return DEFAULT_GRACE_S
    try:
        value = float(raw)
    except ValueError:
        return DEFAULT_GRACE_S
    return value if value >= 0 else DEFAULT_GRACE_S


def poll_interval(env: Mapping[str, str]) -> float:
    raw = env.get("MUX_HANDOFF_POLL_S")
    if not raw:
        return DEFAULT_POLL_S
    try:
        value = float(raw)
    except ValueError:
        return DEFAULT_POLL_S
    return value if value > 0 else DEFAULT_POLL_S


def normalize_harness(name: str | None) -> str | None:
    if not name or not isinstance(name, str):
        return None
    base = Path(name.strip()).name.lower()
    return HARNESS_ALIASES.get(base)


def normalize_program(name: object) -> str | None:
    if not isinstance(name, str) or not name.strip():
        return None
    base = Path(name.strip()).name.lower()
    return HARNESS_ALIASES.get(base, base)


def _norm_proc_name(name: object) -> str:
    return Path(str(name or "")).name.lstrip("-").lower()


def sanitize_label(raw: str | None, default: str = "coordinator") -> str:
    """Return a non-empty label that never starts with '-' (safe as a CLI positional or option value)."""
    text = (raw or "").strip()
    if not text:
        return default
    if text.startswith("-"):
        stripped = text.lstrip("-")
        return f"handoff-{stripped}" if stripped else default
    return text


def manual_resume_hint(harness: str | None) -> str:
    norm = normalize_harness(harness)
    if norm and norm in MANUAL_HINTS:
        return f"resume manually with `{MANUAL_HINTS[norm]}`"
    joined = "; ".join(f"`{hint}`" for hint in MANUAL_HINTS.values())
    return f"resume manually with the harness CLI ({joined})"


def redact_command(argv: list[str]) -> list[str]:
    """Keep only argv[0], allowlisted subcommands, and allowlisted flags/values; redact everything else."""
    if not argv:
        return []
    prog = Path(argv[0]).name.lower()
    bool_flags = ALLOW_BOOL_FLAGS | ALLOW_BOOL_BY_PROG.get(prog, frozenset())
    value_flags = ALLOW_VALUE_FLAGS | ALLOW_VALUE_BY_PROG.get(prog, frozenset())

    out = [argv[0]]
    i = 1
    allow_one_positional = False
    if prog == "codex" and len(argv) > 1 and argv[1] == "resume":
        out.append("resume")
        i = 2
        allow_one_positional = True

    while i < len(argv):
        tok = argv[i]
        if tok == "--":
            out.extend("<redacted>" for _ in range(i + 1, len(argv)))
            break
        if tok.startswith("-"):
            allow_one_positional = False
            if "=" in tok:
                flag, _ = tok.split("=", 1)
                out.append(tok if flag in value_flags else "<redacted>")
                i += 1
            elif tok in bool_flags:
                out.append(tok)
                i += 1
            elif tok in value_flags:
                out.append(tok)
                if i + 1 < len(argv):
                    out.append(argv[i + 1])
                    i += 2
                else:
                    i += 1
            else:
                out.append("<redacted>")
                i += 1
                if i < len(argv) and not argv[i].startswith("-"):
                    i += 1  # consume unknown flag's value so secrets never leak
        elif allow_one_positional:
            out.append(tok)
            allow_one_positional = False
            i += 1
        else:
            out.append("<redacted>")
            i += 1
    return out


def decode_pwd(raw: str | None) -> str | None:
    if not raw or not isinstance(raw, str):
        return None
    text = raw.strip()
    if text.startswith("file://"):
        parsed = urlsplit(text)
        path = unquote(parsed.path)
        return path if path.startswith("/") else None
    return text if text.startswith("/") else None


# Subprocess helpers ---------------------------------------------------------------------------------

def rex_bin(env: Mapping[str, str]) -> str:
    found = client.find_rex(("MUX_HANDOFF_REX", *mux_shared.lane_env_names("REX"), "MUX_SERVICE_REX"), env,
                            app=env.get("MUX_HANDOFF_NO_APP_FALLBACK") != "1")
    if found:
        return found
    raise HandoffError("rex not found: install Rex or set LANE_REX to its CLI (not a lane result)")


def herdr_bin(env: Mapping[str, str]) -> str:
    if env.get("MUX_HANDOFF_HERDR"):
        return env["MUX_HANDOFF_HERDR"]
    found = shutil.which("herdr", path=env.get("PATH", os.defpath))
    if found:
        return found
    raise HandoffError("herdr not found: install Herdr or put it on PATH (not a lane result)")


def rex_run(args: tuple[str, ...], env: Mapping[str, str], *, strip_scope: bool = True) -> tuple[int, str, str]:
    """Run one bounded `rex --autostart=false` command."""
    sub_env = client.unscoped(env) if strip_scope else dict(env)
    argv = client.command(rex_bin(env), *args)
    try:
        result = subprocess.run(argv, env=sub_env, capture_output=True, text=True, stdin=subprocess.DEVNULL,
                                timeout=call_timeout(env), check=False)
    except subprocess.TimeoutExpired:
        raise HandoffError(f"rex {' '.join(args[:2])} timed out (rex_unresponsive; not a lane result)") from None
    except OSError as exc:
        raise HandoffError(f"rex {' '.join(args[:2])}: {exc} (not a lane result)") from None
    return result.returncode, result.stdout, result.stderr


def rex_json(args: tuple[str, ...], env: Mapping[str, str], *, strip_scope: bool = True) -> dict:
    code, stdout, stderr = rex_run(args, env, strip_scope=strip_scope)
    if code != 0:
        detail = (stderr.strip().splitlines() or [f"exit {code}"])[0][:200]
        raise HandoffError(f"rex {' '.join(args[:2])} failed ({detail}; not a lane result)")
    try:
        data = json.loads(stdout or "{}")
    except json.JSONDecodeError:
        raise HandoffError(f"rex {' '.join(args[:2])}: invalid JSON output (not a lane result)") from None
    return data if isinstance(data, dict) else {}


def herdr_run(args: tuple[str, ...], env: Mapping[str, str]) -> tuple[int, dict, str]:
    """Run one bounded `herdr` command and parse its JSON envelope when present."""
    argv = [herdr_bin(env), *args]
    try:
        result = subprocess.run(argv, env=dict(env), capture_output=True, text=True, stdin=subprocess.DEVNULL,
                                timeout=call_timeout(env), check=False)
    except subprocess.TimeoutExpired:
        raise HandoffError(f"herdr {' '.join(args[:2])} timed out (herdr_unresponsive; not a lane result)") from None
    except OSError as exc:
        raise HandoffError(f"herdr {' '.join(args[:2])}: {exc} (not a lane result)") from None
    raw = result.stdout or result.stderr
    try:
        payload = json.loads(raw) if raw.strip() else {}
    except json.JSONDecodeError:
        payload = {}
    if not isinstance(payload, dict):
        payload = {}
    return result.returncode, payload, raw


def herdr_json(args: tuple[str, ...], env: Mapping[str, str], *, suppress_stderr: bool = False) -> dict:
    code, payload, raw = herdr_run(args, env)
    if code == 0 and isinstance(payload.get("result"), dict):
        return payload["result"]
    if suppress_stderr:
        raise HandoffError(f"herdr {' '.join(args[:2])} failed (exit {code}; not a lane result)")
    err = (payload.get("error") or {}).get("code") if isinstance(payload.get("error"), dict) else None
    detail = err or " ".join(raw.split())[-200:] or f"exit {code}"
    raise HandoffError(f"herdr {' '.join(args[:2])} failed ({detail}; not a lane result)")


def herdr_error_code(payload: dict, code: int) -> str:
    err = (payload.get("error") or {}).get("code") if isinstance(payload.get("error"), dict) else None
    return str(err or f"exit {code}")


# Backend inference & lane refusal checks ------------------------------------------------------------

def infer_backends(target: str | None, from_arg: str | None, to_arg: str | None,
                   env: Mapping[str, str]) -> tuple[str, str]:
    if from_arg:
        src = from_arg
    elif target and target.startswith("block:"):
        src = "rex"
    elif target and HERDR_PANE_RE.fullmatch(target):
        src = "herdr"
    elif to_arg:
        src = "herdr" if to_arg == "rex" else "rex"
    elif env.get("HERDR_ENV") == "1" and env.get("HERDR_PANE_ID"):
        src = "herdr"
    elif env.get("REX_BLOCK"):
        src = "rex"
    else:
        raise HandoffError(
            "cannot infer source multiplexer (no TARGET, --from, --to, REX_BLOCK or HERDR_PANE_ID); "
            "pass a block ID (block:...), pane ID (w1:p1), or --from rex|herdr (not a lane result)",
            status=2,
        )
    dst = to_arg or ("herdr" if src == "rex" else "rex")
    if src == dst:
        raise HandoffError(f"source and target multiplexer are both {src!r} (not a lane result)", status=2)
    return src, dst


def lane_for_pane(pane_id: str, agent_name: str | None = None) -> str | None:
    """Return the lane name if `pane_id` (or `agent_name`) belongs to a recorded lane, else None."""
    for suffix in (".lane", ".mirror"):
        for name, record in lane_records(suffix):
            if record.get("pane_id") == pane_id:
                return name
            if agent_name and name == agent_name and record.get("backend") in (None, "herdr"):
                return name
    return None


def rex_is_lane_runner(process: dict) -> bool:
    for key in ("child", "foreground"):
        proc = process.get(key)
        if isinstance(proc, dict) and str(proc.get("script") or "").endswith("lane_runner.py"):
            return True
    for proc in process.get("ancestors") or ():
        if isinstance(proc, dict) and str(proc.get("script") or "").endswith("lane_runner.py"):
            return True
    return False


# Source inspection ----------------------------------------------------------------------------------

def rex_sessions(env: Mapping[str, str]) -> list[dict]:
    rows = rex_json(("ls", "--json"), env).get("sessions") or []
    return [row for row in rows if isinstance(row, dict) and row.get("session_id")]


def rex_find_block(target: str | None, env: Mapping[str, str]) -> tuple[str, dict, str | None]:
    """Return (block_id, inspect_json, session_label)."""
    if not target:
        target = env.get("REX_BLOCK") or ""
        if not target:
            raise HandoffError("no source Rex block given and REX_BLOCK is unset; pass a block ID or label "
                               "from `rex block ls -A` (not a lane result)")
    sessions = rex_sessions(env)
    session_labels = {str(s["session_id"]): str(s.get("label") or "") for s in sessions}

    if target.startswith("block:"):
        info = rex_json(("block", "inspect", target, "--json"), env)
        block = info.get("block") or {}
        bid = str(block.get("block_id") or target)
        sid = info.get("session_id")
        return bid, info, session_labels.get(str(sid)) if sid else None

    all_blocks: list[dict] = []
    for session in sessions:
        sid = str(session["session_id"])
        code, stdout, _ = rex_run(("block", "ls", "-s", sid, "--json", "--short=false"), env)
        if code == REX_NOT_FOUND:
            continue
        if code != 0:
            raise HandoffError(f"rex block ls -s {sid} failed (exit {code}; not a lane result)")
        try:
            payload = json.loads(stdout or "{}")
        except json.JSONDecodeError:
            payload = {}
        for row in payload.get("blocks") or ():
            if isinstance(row, dict) and row.get("block_id"):
                all_blocks.append(row)

    exact = [b for b in all_blocks if b.get("block_id") == target]
    by_label = [b for b in all_blocks if b.get("label") == target]
    by_suffix = [b for b in all_blocks if str(b.get("block_id", "")).endswith(target)]
    matches = exact or by_label or by_suffix
    if not matches:
        raise HandoffError(f"Rex block {target!r} not found (not a lane result)")
    if len(matches) > 1:
        ids = ", ".join(str(b["block_id"]) for b in matches[:5])
        raise HandoffError(f"Rex target {target!r} is ambiguous ({ids}); pass a full block ID (not a lane result)")
    bid = str(matches[0]["block_id"])
    info = rex_json(("block", "inspect", bid, "--json"), env)
    sid = info.get("session_id")
    return bid, info, session_labels.get(str(sid)) if sid else None


def rex_guess_harness(resume_records: list[dict], process: dict, status_records: list[dict]) -> str | None:
    for rec in resume_records:
        if rec.get("chosen") and (hint := normalize_harness(rec.get("program"))):
            return hint
    for rec in status_records:
        for key in ("effective_app", "app"):
            if hint := normalize_harness(rec.get(key)):
                return hint
    for key in ("foreground", "child"):
        proc = process.get(key)
        if isinstance(proc, dict):
            for field in ("argv0", "name", "script"):
                if hint := normalize_harness(proc.get(field)):
                    return hint
    return None


def inspect_rex_source(target: str | None, env: Mapping[str, str]) -> SourceSpec:
    block_id, info, session_label = rex_find_block(target, env)
    block = info.get("block") or {}
    session_id = str(info["session_id"]) if info.get("session_id") else None
    label = str(block["label"]) if isinstance(block.get("label"), str) and block["label"] else None

    # Refusal #2: never hand off a delegated lane block.
    if lane := lane_for_pane(block_id):
        raise HandoffError(f"refused: {block_id} belongs to delegated lane {lane!r}; "
                           "a lane is never handed off as a coordinator (not a lane result)")
    process = rex_json(("block", "call", "-b", block_id, "process"), env)
    if rex_is_lane_runner(process):
        raise HandoffError(f"refused: {block_id} is running lane_runner.py (delegated lane); "
                           "a lane is never handed off as a coordinator (not a lane result)")

    resume_resp = rex_json(("block", "call", "-b", block_id, "program_resume_records"), env)
    records = [r for r in resume_resp.get("records") or () if isinstance(r, dict)]
    status_records: list[dict] = []
    with contextlib.suppress(HandoffError):
        status_resp = rex_json(("block", "call", "-b", block_id, "program_status"), env)
        status_records = [r for r in status_resp.get("records") or () if isinstance(r, dict)]

    # Refusal #3: require a chosen + trusted resume record with a non-empty command list.
    chosen = next((r for r in records if r.get("chosen") is True), None)
    if chosen is None:
        hint = manual_resume_hint(rex_guess_harness(records, process, status_records))
        raise HandoffError(f"refused: Rex block {block_id} has no chosen program_resume_records entry; "
                           f"{hint} (not a lane result)")
    if chosen.get("trusted") is not True:
        reason = chosen.get("untrusted_reason") or "not trusted"
        hint = manual_resume_hint(chosen.get("program") or rex_guess_harness(records, process, status_records))
        raise HandoffError(f"refused: Rex block {block_id}'s chosen resume record is untrusted ({reason}); "
                           f"{hint} (not a lane result)")
    raw_cmd = chosen.get("command")
    if not isinstance(raw_cmd, list) or not raw_cmd or not all(isinstance(x, str) and x for x in raw_cmd):
        hint = manual_resume_hint(chosen.get("program"))
        raise HandoffError(f"refused: Rex block {block_id}'s chosen resume record has no valid command; "
                           f"{hint} (not a lane result)")

    cwd = decode_pwd(chosen.get("cwd"))
    if not cwd:
        for key in ("foreground", "child"):
            proc = process.get(key)
            if isinstance(proc, dict) and (found := decode_pwd(proc.get("cwd"))):
                cwd = found
                break
    if not cwd:
        with contextlib.suppress(HandoffError):
            cwd = decode_pwd(rex_json(("block", "call", "-b", block_id, "pwd"), env).get("pwd"))
    if not cwd:
        hint = manual_resume_hint(chosen.get("program"))
        raise HandoffError(f"refused: Rex block {block_id} has no known working directory (cwd); "
                           f"{hint} (not a lane result)")

    raw_env = chosen.get("env")
    env_vars = [entry for entry in raw_env if isinstance(entry, str) and "=" in entry] if isinstance(raw_env, list) else []
    owner = chosen.get("owner") if isinstance(chosen.get("owner"), dict) else {}
    owner_pid = owner.get("pid") if isinstance(owner.get("pid"), int) else None
    owner_name = str(owner["name"]) if isinstance(owner.get("name"), str) and owner["name"] else None
    program = str(chosen.get("program") or Path(raw_cmd[0]).name)

    return SourceSpec(
        backend="rex", id=block_id, workspace_id=session_id, workspace_label=session_label,
        label=label, agent_name=None, program=program, cwd=cwd, command=list(raw_cmd),
        env_vars=env_vars, owner_pid=owner_pid, owner_name=owner_name, agent_pids=frozenset(),
    )


def build_herdr_resume_command(session: dict) -> tuple[str, list[str]] | None:
    """Reconstruct a resume argv from Herdr's AgentSessionInfo ({agent, kind, source, value})."""
    agent_raw = session.get("agent")
    value = session.get("value")
    kind = session.get("kind")
    if not isinstance(agent_raw, str) or not agent_raw.strip():
        return None
    if not isinstance(value, str) or not value.strip() or value.strip().startswith("-"):
        return None
    if kind not in ("id", "path"):
        return None
    harness = normalize_harness(agent_raw)
    if harness not in RESUME_ARGS:
        return None
    # The per-kind resume arguments `lane start --resume` uses too (mux_lane.sessions, the shared core).
    return harness, [harness, *RESUME_ARGS[harness], value]


def inspect_herdr_source(target: str | None, env: Mapping[str, str]) -> SourceSpec:
    if not target:
        target = env.get("HERDR_PANE_ID") or ""
        if not target:
            raise HandoffError("no source Herdr pane given and HERDR_PANE_ID is unset; pass a pane ID or agent name "
                               "from `herdr pane list` / `herdr agent list` (not a lane result)")

    agent: dict | None = None
    pane: dict | None = None

    code, payload, _ = herdr_run(("agent", "get", target), env)
    if code == 0 and isinstance((payload.get("result") or {}).get("agent"), dict):
        agent = payload["result"]["agent"]
        pane_id = str(agent["pane_id"])
        p_code, p_payload, _ = herdr_run(("pane", "get", pane_id), env)
        if p_code == 0 and isinstance((p_payload.get("result") or {}).get("pane"), dict):
            pane = p_payload["result"]["pane"]
    elif HERDR_PANE_RE.fullmatch(target):
        pane = herdr_json(("pane", "get", target), env).get("pane") or {}
        pane_id = str(pane.get("pane_id") or target)
    else:
        panes = [p for p in herdr_json(("pane", "list"), env).get("panes") or () if isinstance(p, dict)]
        exact = [p for p in panes if p.get("pane_id") == target]
        by_label = [p for p in panes if p.get("label") == target]
        matches = exact or by_label
        if not matches:
            raise HandoffError(f"Herdr pane or agent {target!r} not found (not a lane result)")
        if len(matches) > 1:
            ids = ", ".join(str(p.get("pane_id")) for p in matches[:5])
            raise HandoffError(f"Herdr target {target!r} is ambiguous ({ids}); pass a pane ID (not a lane result)")
        pane = matches[0]
        pane_id = str(pane["pane_id"])
        a_code, a_payload, _ = herdr_run(("agent", "get", pane_id), env)
        if a_code == 0 and isinstance((a_payload.get("result") or {}).get("agent"), dict):
            agent = a_payload["result"]["agent"]

    workspace_id = str((agent or pane or {}).get("workspace_id") or "") or None
    label = str((pane or {}).get("label") or "") or None
    agent_name = str((agent or {}).get("name") or "") or None

    # Refusal #2: never hand off a delegated lane pane.
    if lane := lane_for_pane(pane_id, agent_name):
        raise HandoffError(f"refused: {pane_id} belongs to delegated lane {lane!r}; "
                           "a lane is never handed off as a coordinator (not a lane result)")

    session = (agent or {}).get("agent_session") or (pane or {}).get("agent_session")
    guessed = ((session.get("agent") if isinstance(session, dict) else None)
               or (agent or {}).get("agent") or (pane or {}).get("agent")
               or (agent or {}).get("display_agent") or (pane or {}).get("display_agent"))

    # Refusal #3: require a valid Herdr agent_session we can turn into a resume command.
    built = build_herdr_resume_command(session) if isinstance(session, dict) else None
    if built is None:
        hint = manual_resume_hint(guessed if isinstance(guessed, str) else None)
        why = "has no agent_session record" if not isinstance(session, dict) else f"has unsupported or incomplete agent_session ({guessed or 'unknown'})"
        raise HandoffError(f"refused: Herdr pane {pane_id} {why}; {hint} (not a lane result)")
    program, command = built

    cwd = None
    for candidate in ((agent or {}).get("foreground_cwd"), (agent or {}).get("cwd"),
                      (pane or {}).get("foreground_cwd"), (pane or {}).get("cwd")):
        if found := decode_pwd(candidate):
            cwd = found
            break
    if not cwd:
        raise HandoffError(f"refused: Herdr pane {pane_id} has no known working directory (cwd); "
                           f"{manual_resume_hint(program)} (not a lane result)")

    workspace_label: str | None = None
    if workspace_id:
        with contextlib.suppress(HandoffError):
            for ws in herdr_json(("workspace", "list"), env).get("workspaces") or ():
                if isinstance(ws, dict) and ws.get("workspace_id") == workspace_id and ws.get("label"):
                    workspace_label = str(ws["label"])
                    break

    agent_pids: set[int] = set()
    with contextlib.suppress(HandoffError):
        pinfo = herdr_json(("pane", "process-info", "--pane", pane_id), env).get("process_info") or {}
        shell_pid = pinfo.get("shell_pid")
        for proc in pinfo.get("foreground_processes") or ():
            if not isinstance(proc, dict):
                continue
            pid = proc.get("pid")
            name = _norm_proc_name(proc.get("name"))
            if isinstance(pid, int) and pid != shell_pid and name not in SHELLS:
                agent_pids.add(pid)

    return SourceSpec(
        backend="herdr", id=pane_id, workspace_id=workspace_id, workspace_label=workspace_label,
        label=label, agent_name=agent_name, program=program, cwd=cwd, command=command,
        env_vars=[], owner_pid=None, owner_name=None, agent_pids=frozenset(agent_pids),
    )


# Target resolution & startup ------------------------------------------------------------------------

def resolve_target_workspace(target_backend: str, explicit: str | None, source: SourceSpec,
                             env: Mapping[str, str]) -> tuple[str | None, str]:
    """Preflight the target multiplexer and return (existing_workspace_id_or_None, label_to_create)."""
    raw_preferred = source.workspace_label or Path(source.cwd).name or "coordinator"
    preferred_label = sanitize_label(raw_preferred, default="coordinator")
    if target_backend == "herdr":
        rows = [w for w in herdr_json(("workspace", "list"), env).get("workspaces") or ()
                if isinstance(w, dict) and w.get("workspace_id")]
        if explicit:
            exact = [w for w in rows if w.get("workspace_id") == explicit]
            by_label = [w for w in rows if w.get("label") == explicit]
            matches = exact or by_label
            if not matches:
                raise HandoffError(f"target Herdr workspace {explicit!r} not found (not a lane result)")
            if len(matches) > 1:
                ids = ", ".join(str(w["workspace_id"]) for w in matches[:5])
                raise HandoffError(f"target Herdr workspace {explicit!r} is ambiguous ({ids}; not a lane result)")
            return str(matches[0]["workspace_id"]), sanitize_label(str(matches[0].get("label") or ""), preferred_label)
        for ws in rows:
            if ws.get("label") in (raw_preferred, preferred_label):
                return str(ws["workspace_id"]), sanitize_label(str(ws.get("label") or ""), preferred_label)
        return None, preferred_label

    rows = rex_sessions(env)
    if explicit:
        exact = [s for s in rows if s.get("session_id") == explicit]
        by_label = [s for s in rows if s.get("label") == explicit]
        matches = exact or by_label
        if not matches:
            raise HandoffError(f"target Rex session {explicit!r} not found (not a lane result)")
        if len(matches) > 1:
            ids = ", ".join(str(s["session_id"]) for s in matches[:5])
            raise HandoffError(f"target Rex session {explicit!r} is ambiguous ({ids}; not a lane result)")
        return str(matches[0]["session_id"]), sanitize_label(str(matches[0].get("label") or ""), preferred_label)
    for session in rows:
        if session.get("label") in (raw_preferred, preferred_label):
            return str(session["session_id"]), sanitize_label(str(session.get("label") or ""), preferred_label)
    return None, preferred_label


def target_label(source: SourceSpec) -> str:
    default = sanitize_label(source.program, default="coordinator")
    if source.label and source.label.lower() not in ("shell", "zsh", "bash"):
        return sanitize_label(source.label, default=default)
    if source.agent_name:
        return sanitize_label(source.agent_name, default=default)
    return default


def start_on_target(target_backend: str, workspace_id: str | None, workspace_label: str, source: SourceSpec,
                    env: Mapping[str, str]) -> tuple[str, str | None]:
    """Start EXACTLY ONE unfocused resumed instance on `target_backend` in `source.cwd`."""
    label = sanitize_label(target_label(source), default="coordinator")
    safe_ws_label = sanitize_label(workspace_label, default="coordinator")
    if target_backend == "herdr":
        env_flags = [arg for entry in source.env_vars for arg in ("--env", entry)]
        suppress_err = bool(env_flags)
        if workspace_id:
            created = herdr_json(("tab", "create", "--workspace", workspace_id, "--label", label,
                                  "--cwd", source.cwd, "--no-focus", *env_flags), env,
                                 suppress_stderr=suppress_err)
            ws_out = workspace_id
        else:
            created = herdr_json(("workspace", "create", "--label", safe_ws_label,
                                  "--cwd", source.cwd, "--no-focus", *env_flags), env,
                                 suppress_stderr=suppress_err)
            ws_out = str((created.get("workspace") or {}).get("workspace_id") or "") or None
        pane_id = str((created.get("root_pane") or {}).get("pane_id") or "")
        if not pane_id:
            raise HandoffError("Herdr returned no root_pane when creating the target tab (not a lane result)")
        with contextlib.suppress(HandoffError):
            herdr_json(("pane", "rename", pane_id, label), env)
        # Leading space avoids shell history pollution while running inside the pane's interactive shell.
        cmd_line = " " + shlex.join(source.command)
        code, payload, _ = herdr_run(("pane", "run", pane_id, cmd_line), env)
        if code != 0:
            detail = herdr_error_code(payload, code) if payload else f"exit {code}"
            raise HandoffError(f"herdr pane run {pane_id} failed ({detail}; not a lane result)")
        return pane_id, ws_out

    # Target = Rex
    if workspace_id:
        opened = rex_json(("window", "new", label, "-s", workspace_id, "-c", source.cwd,
                           "--focus=false", "--interactive", "--keep-open", "--json", "--", *source.command), env)
        block_id = str((opened.get("block_ids") or [""])[0])
        ws_out = workspace_id
    else:
        made = rex_json(("new", safe_ws_label, "--window", label, "-c", source.cwd,
                         "--interactive", "--keep-open", "--json", "--", *source.command), env)
        first = (made.get("initial_windows") or [{}])[0]
        block_id = str((first.get("block_ids") or [""])[0])
        ws_out = str(made.get("session_id") or "") or None
    if not block_id:
        raise HandoffError("Rex returned no block_id when creating the target window (not a lane result)")
    return block_id, ws_out


# Graceful stop & verification -----------------------------------------------------------------------

def _rex_process_state(process: dict, source: SourceSpec) -> tuple[bool, bool]:
    """Return (source_running, process_stopped) from a Rex `block call process` payload."""
    child = process.get("child") or {}
    front = process.get("foreground") or {}
    ancestors = [a for a in process.get("ancestors") or () if isinstance(a, dict)]
    active_pids = {p.get("pid") for p in (child, front, *ancestors) if isinstance(p, dict) and isinstance(p.get("pid"), int)}

    if source.owner_pid is not None and source.owner_pid in active_pids:
        return True, False

    exited_cleanly = (not child.get("pid") and process.get("last_exit") is not None)
    front_pid = front.get("pid")
    front_name = _norm_proc_name(front.get("name"))
    parent_pids = {p.get("pid") for p in (child, *ancestors) if isinstance(p, dict) and isinstance(p.get("pid"), int)}
    front_is_shell = (
        (not front_pid)
        or (front_name in SHELLS)
        or (source.owner_pid is not None and isinstance(front_pid, int) and front_pid in parent_pids)
    )
    if exited_cleanly or front_is_shell:
        return False, True
    return (source.owner_pid is None), False


def rex_source_process_running(source: SourceSpec, env: Mapping[str, str]) -> bool:
    """True only when the Rex source process is confirmed still running in the block."""
    code, stdout, _ = rex_run(("block", "call", "-b", source.id, "process"), env)
    if code != 0:
        return False
    try:
        process = json.loads(stdout or "{}")
    except json.JSONDecodeError:
        return False
    running, _ = _rex_process_state(process, source)
    return running


def rex_source_stopped(source: SourceSpec, env: Mapping[str, str]) -> bool:
    """True only when the Rex source process is gone AND its resume/status records are cleared."""
    code, stdout, _ = rex_run(("block", "call", "-b", source.id, "process"), env)
    if code == REX_NOT_FOUND:
        return True  # block closed: process and records are gone
    if code != 0:
        return False
    try:
        process = json.loads(stdout or "{}")
    except json.JSONDecodeError:
        return False

    _, process_stopped = _rex_process_state(process, source)
    if not process_stopped:
        return False

    # Verify resume record cleared.
    r_code, r_out, _ = rex_run(("block", "call", "-b", source.id, "program_resume_records"), env)
    if r_code == REX_NOT_FOUND:
        return True
    if r_code != 0:
        return False
    try:
        resume_records = [r for r in (json.loads(r_out or "{}").get("records") or ()) if isinstance(r, dict)]
    except json.JSONDecodeError:
        return False
    for rec in resume_records:
        owner_pid = (rec.get("owner") or {}).get("pid") if isinstance(rec.get("owner"), dict) else None
        if rec.get("chosen") is True or (source.owner_pid is not None and owner_pid == source.owner_pid):
            return False

    # Verify program status record cleared (ignore unrelated root records with different owner AND app).
    s_code, s_out, _ = rex_run(("block", "call", "-b", source.id, "program_status"), env)
    if s_code == REX_NOT_FOUND:
        return True
    if s_code != 0:
        return False
    try:
        status_records = [r for r in (json.loads(s_out or "{}").get("records") or ()) if isinstance(r, dict)]
    except json.JSONDecodeError:
        return False
    src_program = normalize_program(source.program)
    for rec in status_records:
        owner_pid = (rec.get("owner") or {}).get("pid") if isinstance(rec.get("owner"), dict) else None
        if source.owner_pid is not None and owner_pid == source.owner_pid:
            return False
        if not rec.get("id") and src_program is not None:
            rec_apps = (normalize_program(rec.get("app")), normalize_program(rec.get("effective_app")))
            if src_program in rec_apps:
                return False
    return True


def herdr_source_process_running(source: SourceSpec, env: Mapping[str, str]) -> bool:
    """True only when the Herdr source process is confirmed still running in the foreground."""
    pi_code, pi_payload, _ = herdr_run(("pane", "process-info", "--pane", source.id), env)
    if pi_code != 0:
        return False
    pinfo = (pi_payload.get("result") or {}).get("process_info") or {}
    shell_pid = pinfo.get("shell_pid")
    fg = [p for p in pinfo.get("foreground_processes") or () if isinstance(p, dict)]
    if source.agent_pids:
        return any(isinstance(p.get("pid"), int) and p["pid"] in source.agent_pids for p in fg)
    for proc in fg:
        pid = proc.get("pid")
        name = _norm_proc_name(proc.get("name"))
        if pid != shell_pid and name not in SHELLS:
            return True
    return False


def herdr_source_stopped(source: SourceSpec, env: Mapping[str, str]) -> bool:
    """True only when the Herdr source process is gone AND its agent_session / agent identity is cleared."""
    p_code, p_payload, _ = herdr_run(("pane", "get", source.id), env)
    if p_code != 0:
        return herdr_error_code(p_payload, p_code) == "pane_not_found"
    pane = (p_payload.get("result") or {}).get("pane") or {}
    if pane.get("agent_session"):
        return False

    a_code, a_payload, _ = herdr_run(("agent", "get", source.id), env)
    if a_code == 0:
        agent = (a_payload.get("result") or {}).get("agent") or {}
        if agent.get("agent_session") or agent.get("agent"):
            return False
    elif herdr_error_code(a_payload, a_code) not in ("agent_not_found", "pane_not_found"):
        return False

    pi_code, pi_payload, _ = herdr_run(("pane", "process-info", "--pane", source.id), env)
    if pi_code != 0:
        return herdr_error_code(pi_payload, pi_code) == "pane_not_found"
    pinfo = (pi_payload.get("result") or {}).get("process_info") or {}
    shell_pid = pinfo.get("shell_pid")
    for proc in pinfo.get("foreground_processes") or ():
        if not isinstance(proc, dict):
            continue
        pid = proc.get("pid")
        name = _norm_proc_name(proc.get("name"))
        if isinstance(pid, int) and pid in source.agent_pids:
            return False
        if pid != shell_pid and name not in SHELLS:
            return False
    return True


def stop_source_and_verify(source: SourceSpec, grace: float, env: Mapping[str, str]) -> None:
    """Send graceful stop to source and wait until process is gone and records cleared, else refuse."""
    poll = poll_interval(env)
    start = time.monotonic()
    deadline = start + grace

    def send_key(key: str) -> None:
        if source.backend == "rex":
            code, _, stderr = rex_run(("send-key", "-b", source.id, key), env)
            if code not in (0, REX_NOT_FOUND):
                detail = (stderr.strip().splitlines() or [f"exit {code}"])[0][:200]
                raise HandoffError(f"failed to send {key} to Rex block {source.id} ({detail}; not a lane result)")
        else:
            code, payload, _ = herdr_run(("pane", "send-keys", source.id, key), env)
            if code != 0 and herdr_error_code(payload, code) != "pane_not_found":
                raise HandoffError(f"failed to send {key} to Herdr pane {source.id} "
                                   f"({herdr_error_code(payload, code)}; not a lane result)")

    is_stopped = rex_source_stopped if source.backend == "rex" else herdr_source_stopped
    is_running = rex_source_process_running if source.backend == "rex" else herdr_source_process_running

    send_key("ctrl+c")
    first_wait = min(poll, grace / 4) if grace > 0 else 0.0
    if first_wait > 0:
        time.sleep(first_wait)
    if is_stopped(source, env):
        return

    # Send a second ctrl+c only while the source process is still running, then poll briefly
    # before ever sending ctrl+d (never send EOF to an idle shell).
    if is_running(source, env):
        send_key("ctrl+c")
        ctrl_d_wait = min(0.4, grace / 3) if grace > 0 else 0.0
        ctrl_d_after = min(deadline, time.monotonic() + ctrl_d_wait)
        while True:
            if is_stopped(source, env):
                return
            if not is_running(source, env):
                break
            left = ctrl_d_after - time.monotonic()
            if left <= 0:
                break
            time.sleep(min(poll, left))
        if not is_stopped(source, env) and is_running(source, env):
            send_key("ctrl+d")

    while True:
        if is_stopped(source, env):
            return
        left = deadline - time.monotonic()
        if left <= 0:
            break
        time.sleep(min(poll, left))

    if is_stopped(source, env):
        return
    raise HandoffError(
        f"refused: source {source.backend} {source.id} is still alive or its resume/status record did not clear "
        f"after {grace:g} s; no target instance was started (not a lane result)"
    )


# Lane adoption --------------------------------------------------------------------------------------

def owned_lanes(source_id: str) -> list[str]:
    """Read-only preview of lanes whose `coordinator` matches `source_id`."""
    return [name for name, data in lane_records(".lane") if data.get("coordinator") == source_id]


def adopt_lanes(source_id: str, target_id: str, target_workspace: str | None) -> list[str]:
    """Atomically update `coordinator` (and `coordinator_workspace`) on lanes owned by `source_id`."""
    try:
        with records_locked(timeout=lock_timeout(), create=False):
            adopted: list[str] = []
            for path in sorted(state_dir().glob("*.lane")):
                data = read_json(path)
                if data is None or data.get("coordinator") != source_id:
                    continue
                data["coordinator"] = target_id
                if target_workspace:
                    data["coordinator_workspace"] = target_workspace
                write_json(path, data)
                adopted.append(path.name.removesuffix(".lane"))
            return adopted
    except FileNotFoundError:
        return []
    except StateLockBusy as exc:
        raise HandoffError(f"started target {target_id}, but cannot adopt lanes: {exc}") from None


# CLI ------------------------------------------------------------------------------------------------

def build_parser(env: Mapping[str, str]) -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="mux handoff",
        description="Break-glass handoff of a coordinator session between Rex and Herdr (dry run by default).",
    )
    parser.add_argument("target", nargs="?", help="Source block ID (block:...), pane ID (w1:p1), or label/agent name; "
                        "defaults to REX_BLOCK or HERDR_PANE_ID.")
    parser.add_argument("--from", dest="source_backend", choices=BACKENDS,
                        help="Source multiplexer (inferred from TARGET or environment).")
    parser.add_argument("--to", dest="target_backend", choices=BACKENDS,
                        help="Target multiplexer (defaults to the other multiplexer).")
    parser.add_argument("--workspace", help="Target Rex session or Herdr workspace (ID or label).")
    parser.add_argument("--yes", action="store_true",
                        help="Execute the handoff (default is dry run: mutates nothing).")
    parser.add_argument("--adopt-lanes", action="store_true",
                        help="Atomically update `coordinator` on lanes owned by the source coordinator.")
    parser.add_argument("--grace", type=float, default=default_grace(env),
                        help="Seconds to wait for the source process to exit and its record to clear (default: 10).")
    parser.add_argument("--json", action="store_true", help="Emit JSON output (redacted command only; never env).")
    return parser


def format_report(payload: dict) -> str:
    mode = "Dry run (pass --yes to execute)" if payload["dry_run"] else "Handoff complete"
    src = payload["source"]
    dst = payload["target"]
    lines = [
        f"{mode}:",
        f"  from:    {src['backend']} {src['id']}" + (f" (workspace {src['workspace_id']})" if src.get("workspace_id") else ""),
        f"  to:      {dst['backend']}"
        + (f" {dst['id']}" if dst.get("id") else "")
        + (f" (workspace {dst['workspace_id']})" if dst.get("workspace_id") else
           (f" (new workspace {dst['workspace_label']})" if dst.get("workspace_label") else "")),
        f"  cwd:     {payload['cwd']}",
        f"  command: {shlex.join(payload['command'])}",
    ]
    if payload["adopt_lanes"]:
        lanes = payload["lanes"]
        verb = "would adopt lanes" if payload["dry_run"] else "adopted lanes"
        lines.append(f"  {verb}: {', '.join(lanes) if lanes else '(none)'}")
    return "\n".join(lines)


def main(argv: list[str], env: Mapping[str, str] | None = None) -> int:
    env = os.environ if env is None else env
    parser = build_parser(env)
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:
        return int(exc.code) if isinstance(exc.code, int) else 2

    if args.grace < 0:
        print("mux handoff: --grace must be >= 0 (not a lane result)", file=sys.stderr)
        return 2

    try:
        # Refusal #1: never run inside a delegated lane.
        if (lane := env.get(mux_shared.LANE_VAR, "").strip()) or mux_shared.former_lane_env(env):
            marker = (f"{mux_shared.LANE_VAR} is set" if lane
                      else f"{mux_shared.FORMER_LANE_VAR}* of a lane started before the rename is set")
            raise HandoffError(f"refused: mux handoff cannot run inside delegated lane "
                               f"{lane or mux_shared.UNNAMED_LANE!r} ({marker}); run it outside every lane (not a "
                               "lane result)")

        src_backend, dst_backend = infer_backends(args.target, args.source_backend, args.target_backend, env)
        source = (inspect_rex_source(args.target, env) if src_backend == "rex"
                  else inspect_herdr_source(args.target, env))
        redacted = redact_command(source.command)

        if not args.yes:
            # Dry run: read-only preview, mutates nothing, allowlisted argv flags only, NO env printed.
            lanes = owned_lanes(source.id) if args.adopt_lanes else []
            dst_ws_id: str | None = None
            dst_ws_label: str | None = sanitize_label(args.workspace or source.workspace_label or Path(source.cwd).name)
            with contextlib.suppress(HandoffError):
                dst_ws_id, dst_ws_label = resolve_target_workspace(dst_backend, args.workspace, source, env)
            payload = {
                "dry_run": True,
                "source": {"backend": source.backend, "id": source.id,
                           "workspace_id": source.workspace_id, "label": source.label},
                "target": {"backend": dst_backend, "id": None,
                           "workspace_id": dst_ws_id, "workspace_label": dst_ws_label},
                "cwd": source.cwd,
                "command": redacted,
                "adopt_lanes": bool(args.adopt_lanes),
                "lanes": lanes,
            }
            print(json.dumps(payload) if args.json else format_report(payload))
            return 0

        # Execution preflight (before stopping the source!).
        if not Path(source.cwd).is_dir():
            raise HandoffError(f"refused: source working directory {source.cwd!r} does not exist on this machine "
                               "(not a lane result)")
        dst_ws_id, dst_ws_label = resolve_target_workspace(dst_backend, args.workspace, source, env)

        # Refusal #4: stop source gracefully and verify process gone + record cleared within grace period.
        stop_source_and_verify(source, args.grace, env)

        # Start exactly one unfocused resumed instance on the target multiplexer.
        target_id, final_ws = start_on_target(dst_backend, dst_ws_id, dst_ws_label, source, env)

        # Optional atomic lane adoption under records_locked().
        adopted = adopt_lanes(source.id, target_id, final_ws) if args.adopt_lanes else []

        payload = {
            "dry_run": False,
            "source": {"backend": source.backend, "id": source.id,
                       "workspace_id": source.workspace_id, "label": source.label},
            "target": {"backend": dst_backend, "id": target_id,
                       "workspace_id": final_ws, "workspace_label": dst_ws_label},
            "cwd": source.cwd,
            "command": redacted,
            "adopt_lanes": bool(args.adopt_lanes),
            "lanes": adopted,
        }
        print(json.dumps(payload) if args.json else format_report(payload))
        return 0
    except HandoffError as exc:
        print(f"mux handoff: {exc}", file=sys.stderr)
        return exc.status
