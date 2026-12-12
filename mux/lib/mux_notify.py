#!/usr/bin/env python3
"""Root-session questions to ntfy (docs/notify.md): a root asks, the user's phone hears it.

    mux notify on [--server URL] [--topic NAME] [--token-env NAME] [--priority 1-5]
    mux notify off
    mux notify status [--json]
    mux notify test
    python3 mux_notify.py hook HARNESS [JSON]   what the harness hooks run (claude, codex, pi, agy)

Off by default: nothing is sent until `mux notify on` writes `enabled = true` to the machine-local
${XDG_CONFIG_HOME:-~/.config}/mux/notify.toml, with the server (any ntfy server, self-hosted or not: there is
no default) and the topic. The bearer token is never in that file: it names an environment variable
(token_env, default NTFY_TOKEN) that ~/.config/zsh/secrets.zsh exports; the value is read from the environment,
else from that file's `export NAME=...` line, and sent only as the Authorization header.

Root sessions only: a hook does nothing when LOOMATIC_LANE is set (every lane sets it), whatever the harness.
The hook reads the harness payload, keeps the question and its options (never tool output, files or the
environment), truncated, and hands the message to a detached sender (its own session, stdio closed), so the
harness never waits on the network: the hook returns in the time it takes Python to start. The sender posts once
(JSON publish, 5 s timeout); a failure goes to ${XDG_STATE_HOME:-~/.local/state}/mux-notify/errors.log, once per
distinct error until a send succeeds again, and never to the session.

The message says where the root runs: in a Herdr pane (HERDR_ENV=1 and HERDR_PANE_ID, which wins in a Herdr inside
a Rex terminal, as mux_dispatch picks the backend) `Herdr <workspace> / <pane label> on <host>`, in a Rex terminal
(REX_BLOCK) `Rex <session> / <block label> on <host>`, else `on <host>`. The retired Rex lane guard's fallback (and its
`fallback_s` setting, still read from an older notify.toml and ignored) is gone: the harness hooks notify directly.
Standard library only; installed as ~/.local/lib/mux/mux_notify.py (mux component).
"""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import shlex
import socket
import subprocess
import sys
import time
import tomllib
import urllib.error
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

PROG = "mux notify"
DEFAULT_TOKEN_ENV = "NTFY_TOKEN"
DEFAULT_PRIORITY = 4  # ntfy "high": a phone shows it at once
SEND_TIMEOUT_S = 5.0
REX_TIMEOUT_S = 3.0
MAX_TITLE = 120
MAX_BODY = 1200
MAX_LINE = 300
TOPIC = re.compile(r"[A-Za-z0-9_-]{1,64}")  # ntfy's topic rule
ENV_NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
CONTROL = re.compile(r"[\x00-\x08\x0b-\x1f\x7f-\x9f]")
HARNESSES = {"claude": "Claude Code", "codex": "Codex", "pi": "Pi", "agy": "Antigravity"}
TAIL = re.compile(r"[\s*_`)\]\"'>.:]*$")  # markdown and punctuation a question may end behind


class NotifyError(Exception):
    pass


# configuration ----------------------------------------------------------------------------------------


def config_path(env: dict[str, str] | None = None) -> Path:
    env = os.environ if env is None else env
    base = env.get("XDG_CONFIG_HOME") or str(Path(env.get("HOME") or Path.home()) / ".config")
    return Path(base) / "mux" / "notify.toml"


def state_dir(env: dict[str, str] | None = None) -> Path:
    env = os.environ if env is None else env
    base = env.get("XDG_STATE_HOME") or str(Path(env.get("HOME") or Path.home()) / ".local/state")
    return Path(base) / "mux-notify"


@dataclass
class Config:
    enabled: bool = False
    server: str = ""
    topic: str = ""
    token_env: str = DEFAULT_TOKEN_ENV
    priority: int = DEFAULT_PRIORITY

    def problems(self) -> list[str]:
        found = []
        parts = urlsplit(self.server)
        if parts.scheme not in ("http", "https") or not parts.hostname:
            found.append("server must be an http(s) URL with a host (`mux notify on --server URL`)")
        if not TOPIC.fullmatch(self.topic):
            found.append("topic must be 1-64 letters, digits, - or _ (`mux notify on --topic NAME`)")
        if not ENV_NAME.fullmatch(self.token_env):
            found.append("token_env must be an environment variable name")
        if not 1 <= self.priority <= 5:
            found.append("priority must be 1-5")
        return found

    @property
    def host(self) -> str:
        return urlsplit(self.server).hostname or ""


def load_config(path: Path | None = None) -> Config:
    """The machine-local config; an absent file is the default (off). NotifyError when it cannot be used."""
    path = path or config_path()
    try:
        data = tomllib.loads(path.read_text())
    except FileNotFoundError:
        return Config()
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as error:
        raise NotifyError(f"cannot read {path}: {type(error).__name__}") from None
    config = Config()
    # fallback_s (the retired Rex lane guard's fallback) may still be in an older file: ignored, dropped on save.
    for key, kind in (("enabled", bool), ("server", str), ("topic", str), ("token_env", str), ("priority", int)):
        if key in data:
            value = data[key]
            if not isinstance(value, kind) or (kind is int and isinstance(value, bool)):
                raise NotifyError(f"{path}: {key} has the wrong type")
            setattr(config, key, value)
    config.server = config.server.rstrip("/")
    return config


def toml_string(value: str) -> str:
    return json.dumps(value)  # a JSON string with ASCII escapes is a TOML basic string


def save_config(config: Config, path: Path | None = None) -> None:
    path = path or config_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    text = ("# mux notify (docs/notify.md): machine-local, never committed. The token is not here: token_env names\n"
            "# the variable ~/.config/zsh/secrets.zsh exports.\n"
            f"enabled = {'true' if config.enabled else 'false'}\n"
            f"server = {toml_string(config.server)}\n"
            f"topic = {toml_string(config.topic)}\n"
            f"token_env = {toml_string(config.token_env)}\n"
            f"priority = {config.priority}\n")
    scratch = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    scratch.write_text(text)
    os.chmod(scratch, 0o600)  # the topic is a capability on a server without access control
    os.replace(scratch, path)


def secrets_file(env: dict[str, str] | None = None) -> Path:
    env = os.environ if env is None else env
    return Path(env.get("HOME") or Path.home()) / ".config/zsh/secrets.zsh"


def token(config: Config, env: dict[str, str] | None = None) -> str | None:
    """The bearer token: the token_env variable, else its `export NAME=value` line in secrets.zsh (a literal
    value only: nothing is evaluated). None when neither has one."""
    env = os.environ if env is None else env
    value = env.get(config.token_env)
    if value:
        return value
    try:
        text = secrets_file(env).read_text()
    except (OSError, UnicodeDecodeError):
        return None
    found = None
    for match in re.finditer(rf"(?m)^[ \t]*export[ \t]+{re.escape(config.token_env)}=(.*)$", text):
        raw = match.group(1).strip()
        if "$" in raw or "`" in raw:
            continue  # a parameter or a command: not a literal this reader may use
        with contextlib.suppress(ValueError):
            words = shlex.split(raw, comments=True)
            found = words[0] if len(words) == 1 and words[0] else found
    return found


# messages ---------------------------------------------------------------------------------------------


def clean(text: object, limit: int = MAX_LINE) -> str:
    value = CONTROL.sub(" ", str(text or "")).strip()
    return value if len(value) <= limit else value[: limit - 1].rstrip() + "…"


def bounded(lines: list[str], limit: int = MAX_BODY) -> str:
    text = "\n".join(line for line in lines if line is not None).strip()
    return text if len(text) <= limit else text[: limit - 1].rstrip() + "…"


def pick(mapping: dict, *names: str) -> Any:
    """The first of these keys, matched without case (agy's arguments are PascalCase, Claude's snake_case)."""
    folded = {str(key).lower(): value for key, value in mapping.items()}
    for name in names:
        if name.lower() in folded:
            return folded[name.lower()]
    return None


def option_text(option: object) -> str:
    if isinstance(option, dict):
        return clean(pick(option, "label", "text", "title", "value"))
    return clean(option)


def questions_text(arguments: object) -> str:
    """The question(s) and their options of a question tool's arguments (Claude's AskUserQuestion, Pi's
    ask_user_question, agy's ask_question); '' when none is found. Previews and descriptions stay out."""
    if not isinstance(arguments, dict):
        return ""
    entries = pick(arguments, "questions")
    if not isinstance(entries, list):
        entries = [arguments] if pick(arguments, "question") else []
    lines: list[str] = []
    for entry in entries[:4]:
        if not isinstance(entry, dict):
            if isinstance(entry, str) and entry.strip():
                lines += ["", clean(entry)]
            continue
        question = clean(pick(entry, "question", "text", "prompt"))
        header = clean(pick(entry, "header"), 40)
        if not question:
            continue
        lines += ["", f"[{header}] {question}" if header else question]
        options = pick(entry, "options")
        if isinstance(options, list):
            lines += [f"  {index}. {text}" for index, text in
                      enumerate((option_text(option) for option in options[:6]), 1) if text]
    return bounded(lines)


def ends_on_question(message: str) -> str:
    """The last paragraph of an assistant message when the message ends on a question ('?'), else ''."""
    paragraphs = [part.strip() for part in re.split(r"\n\s*\n", message.strip()) if part.strip()]
    if not paragraphs:
        return ""
    last = paragraphs[-1]
    if not TAIL.sub("", last.splitlines()[-1]).endswith("?"):
        return ""
    return bounded([clean(line, MAX_BODY) for line in last.splitlines()])


@dataclass
class Ask:
    """What a hook found: the harness, the question text and where the session runs."""
    harness: str
    body: str
    cwd: str
    kind: str = "question"  # question | permission


def extract(harness: str, payload: object) -> Ask | None:
    """The question in a harness payload, None when the event is not one to forward."""
    if not isinstance(payload, dict):
        return None
    cwd = str(payload.get("cwd") or "")
    if harness == "claude":
        event = payload.get("hook_event_name")
        if event == "PreToolUse" and payload.get("tool_name") == "AskUserQuestion":
            body = questions_text(payload.get("tool_input"))
            return Ask(harness, body or "Claude Code asks you a question.", cwd)
        if event == "Notification":
            kind = payload.get("notification_type")
            message = clean(payload.get("message"))
            if kind == "permission_prompt" or (kind is None and "permission" in message.lower()):
                return Ask(harness, message or "Claude Code needs your permission.", cwd, "permission")
        return None
    if harness == "codex":
        # The notify program's agent-turn-complete (config.toml `notify`), or a Stop hook's payload.
        if payload.get("type") not in (None, "agent-turn-complete"):
            return None
        message = payload.get("last-assistant-message") or payload.get("last_assistant_message")
        body = ends_on_question(message) if isinstance(message, str) else ""
        return Ask(harness, body, cwd) if body else None
    if harness == "pi":
        body = questions_text(payload.get("input") if isinstance(payload.get("input"), dict) else payload)
        return Ask(harness, body or "Pi asks you a question.", cwd)
    if harness == "agy":
        call = payload.get("toolCall") if isinstance(payload.get("toolCall"), dict) else {}
        name = str(call.get("name") or "")
        if name and "question" not in name.lower() and "ask" not in name.lower():
            return None
        if not cwd:
            paths = payload.get("workspacePaths")
            cwd = str(paths[0]) if isinstance(paths, list) and paths else ""
        args = call.get("args")
        if isinstance(args, str):
            with contextlib.suppress(ValueError):
                args = json.loads(args)
        body = questions_text(args)
        return Ask(harness, body or "Antigravity asks you a question.", cwd)
    return None


def project_of(cwd: str) -> str:
    """The Git checkout's directory name (a worktree's own name), else the directory's."""
    if not cwd:
        return ""
    with contextlib.suppress(OSError, subprocess.SubprocessError):
        done = subprocess.run(["git", "-C", cwd, "rev-parse", "--show-toplevel"], capture_output=True, text=True,
                              timeout=REX_TIMEOUT_S, stdin=subprocess.DEVNULL)
        if done.returncode == 0 and done.stdout.strip():
            return Path(done.stdout.strip()).name
    return Path(cwd).name


def rex_where(block: str) -> tuple[str, str]:
    """(session label, block label) of a Rex block, ('', '') when Rex cannot say within REX_TIMEOUT_S."""
    def call(*args: str) -> dict:
        try:
            done = subprocess.run(["rex", "--autostart=false", f"--timeout={REX_TIMEOUT_S:g}s", *args],
                                  capture_output=True, text=True, timeout=REX_TIMEOUT_S + 1, stdin=subprocess.DEVNULL)
            data = json.loads(done.stdout) if done.returncode == 0 else {}
        except (OSError, ValueError, subprocess.SubprocessError):
            return {}
        return data if isinstance(data, dict) else {}
    info = call("block", "inspect", block, "--json")
    label = str((info.get("block") or {}).get("label") or "")
    session = str(info.get("session_id") or "")
    name = ""
    if session:
        rows = call("ls", "--json").get("sessions") or []
        name = next((str(row.get("label") or "") for row in rows
                     if isinstance(row, dict) and row.get("session_id") == session), "")
    return clean(name, 60), clean(label, 60)


def herdr_where(pane: str) -> tuple[str, str]:
    """(workspace label, pane label) of a Herdr pane, ('', '') when Herdr cannot say within REX_TIMEOUT_S."""
    def call(*args: str) -> dict:
        try:
            done = subprocess.run([os.environ.get("HERDR_BIN_PATH") or "herdr", *args], capture_output=True, text=True,
                                  timeout=REX_TIMEOUT_S, stdin=subprocess.DEVNULL)
            data = json.loads(done.stdout) if done.returncode == 0 else {}
        except (OSError, ValueError, subprocess.SubprocessError):
            return {}
        result = data.get("result") if isinstance(data, dict) else None
        return result if isinstance(result, dict) else {}
    info = call("pane", "get", pane).get("pane") or {}
    label = str(info.get("label") or "") if isinstance(info, dict) else ""
    workspace = str(info.get("workspace_id") or "") if isinstance(info, dict) else ""
    name = ""
    if workspace:
        rows = call("workspace", "list").get("workspaces") or []
        name = next((str(row.get("label") or "") for row in rows
                     if isinstance(row, dict) and row.get("workspace_id") == workspace), "")
    return clean(name, 60), clean(label, 60)


@dataclass
class Message:
    title: str
    body: str
    tags: list[str]
    priority: int | None = None


def compose(harness_label: str, project: str, body: str, *, block: str = "", kind: str = "question",
            where: tuple[str, str] | None = None, herdr_pane: str = "") -> Message:
    """Title: harness and project. Body: where it runs (the Herdr workspace and pane label, or the Rex session and
    block label; the host), then the question."""
    host = socket.gethostname().split(".")[0]
    terminal, handle = ("Herdr", herdr_pane) if herdr_pane else ("Rex", block)
    finder = herdr_where if herdr_pane else rex_where
    session, label = where if where is not None else (finder(handle) if handle else ("", ""))
    if session or label:
        place = f"{terminal} {' / '.join(part for part in (session, label) if part)} on {host}"
    elif handle:
        place = f"{terminal} {handle} on {host}"
    else:
        place = f"on {host}"
    verb = "needs your permission" if kind == "permission" else ("is waiting for you" if kind == "waiting"
                                                                  else "asks")
    title = clean(f"{harness_label} root{' in ' + project if project else ''} {verb}", MAX_TITLE)
    return Message(title, bounded([place, "", body] if body else [place]), ["question" if kind != "waiting"
                                                                           else "hourglass"])


# sending ----------------------------------------------------------------------------------------------


def post(config: Config, message: Message, env: dict[str, str] | None = None) -> None:
    """Publish once (ntfy's JSON publishing: POST to the server root); NotifyError on any failure."""
    payload = {"topic": config.topic, "title": message.title, "message": message.body, "tags": message.tags,
               "priority": message.priority or config.priority}
    request = urllib.request.Request(config.server + "/", data=json.dumps(payload).encode(), method="POST",
                                     headers={"Content-Type": "application/json", "User-Agent": "mux-notify"})
    secret = token(config, env)
    if secret:
        request.add_header("Authorization", f"Bearer {secret}")
    try:
        with urllib.request.urlopen(request, timeout=SEND_TIMEOUT_S) as answer:
            answer.read(4096)
    except urllib.error.HTTPError as error:
        raise NotifyError(f"{config.host} answered HTTP {error.code}") from None
    except (urllib.error.URLError, OSError, ValueError) as error:
        reason = getattr(error, "reason", error)
        raise NotifyError(f"{config.host} unreachable: {type(reason).__name__}") from None


def log_error(text: str) -> None:
    """Log an error once: a line in errors.log only when it differs from the last one logged."""
    with contextlib.suppress(OSError):
        directory = state_dir()
        directory.mkdir(parents=True, exist_ok=True)
        last = directory / "last-error"
        with contextlib.suppress(OSError):
            if last.read_text() == text:
                return
        with (directory / "errors.log").open("a") as handle:
            handle.write(f"{time.strftime('%Y-%m-%dT%H:%M:%S%z')} {text}\n")
        last.write_text(text)


def deliver(job: dict) -> int:
    """The sender's work: compose, post, log a failure once. Never raises."""
    try:
        config = load_config()
        if not config.enabled or config.problems():
            return 0
        harness = str(job.get("harness_label") or HARNESSES.get(str(job.get("harness")), job.get("harness") or "?"))
        project = str(job.get("project") or "") or project_of(str(job.get("cwd") or ""))
        where = job.get("where")
        message = compose(harness, project, str(job.get("body") or ""), block=str(job.get("block") or ""),
                          kind=str(job.get("kind") or "question"), herdr_pane=str(job.get("herdr_pane") or ""),
                          where=(str(where[0]), str(where[1])) if isinstance(where, list) and len(where) == 2 else None)
        post(config, message)
    except NotifyError as error:
        log_error(str(error))
        return 1
    except Exception as error:  # noqa: BLE001 - a detached sender reports to its log, never to a session
        log_error(f"{type(error).__name__}")
        return 1
    with contextlib.suppress(OSError):
        (state_dir() / "last-error").unlink()
    return 0


def dispatch(job: dict) -> None:
    """Hand the job to a detached sender (own session, stdio closed) and return at once; MUX_NOTIFY_SYNC=1 sends
    in this process instead (tests)."""
    if os.environ.get("MUX_NOTIFY_SYNC") == "1":
        deliver(job)
        return
    try:
        child = subprocess.Popen([sys.executable, "-B", str(Path(__file__).resolve()), "send"],
                                 stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                 start_new_session=True, close_fds=True)
        assert child.stdin is not None
        child.stdin.write(json.dumps(job).encode())  # bounded text: well under a pipe's buffer
        child.stdin.close()
    except (OSError, ValueError) as error:
        log_error(f"cannot start the sender: {type(error).__name__}")


# What only lane start (and the lane's exec-time guard, service or job after it) sets: a lane's variables, current
# (LOOMATIC_LANE*) or of a lane started before the rename (DOTFILES_LANE*), and its pre-push hook's keys. Keep in step
# with mux_shared.lane_caller: this file also runs alone (the hooks' copy in ~/.local/lib/mux), so it imports nothing.
LANE_MARKERS = ("LOOMATIC_LANE", "LOOMATIC_LANE_SHIMS", "LOOMATIC_LANE_PYTHON", "LOOMATIC_LANE_GENERATION",
                "LOOMATIC_LANE_SERVICE")
FORMER_LANE_VAR = "DOTFILES_LANE"
LANE_HOOK_KEYS = ("hook.loomatic-lane-guard.", "hook.dotfiles-lane-guard.")


def lane_pane(env: dict[str, str]) -> bool:
    """Whether a lane's record on this machine (a local lane's start record or the mirror of one started elsewhere,
    in ${XDG_STATE_HOME:-~/.local/state}/lane) names the caller's pane (HERDR_PANE_ID, REX_BLOCK)."""
    panes = {env.get("HERDR_PANE_ID"), env.get("REX_BLOCK")} - {None, ""}
    if not panes:
        return False
    state = Path(env.get("XDG_STATE_HOME") or Path(env.get("HOME") or Path.home()) / ".local/state") / "lane"
    # (mux_shared.lane_state_dir's directory: mux notify imports nothing of mux_shared)
    try:
        paths = sorted(state.glob("*.lane")) + sorted(state.glob("*.mirror"))
    except OSError:
        return False
    for path in paths:
        try:
            data = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict) or (path.suffix == ".lane" and data.get("machine")):
            continue  # unreadable, or a remote lane's start record (its pane lives on another machine)
        if data.get("pane_id") in panes:
            return True
    return False


def in_lane(env: dict[str, str] | None = None) -> bool:
    """Whether this process runs in a delegated lane, as mux_shared.lane_caller counts one: a lane variable
    (LOOMATIC_LANE and the variables lane start sets beside it, or a lane's from before the rename), a PATH entry
    holding the lane's shims, a key of its pre-push hook, or a lane record here naming the caller's pane (a lane
    whose LOOMATIC_LANE was unset: system review carbon-b F13)."""
    source = dict(os.environ if env is None else env)
    if any(source.get(key) for key in LANE_MARKERS) or any(
            value for key, value in source.items() if key == FORMER_LANE_VAR or key.startswith(FORMER_LANE_VAR + "_")):
        return True
    if any(entry and os.path.isfile(os.path.join(entry, "lane-shim.sh"))
           for entry in (source.get("PATH") or "").split(os.pathsep)):
        return True
    if any(key.startswith("GIT_CONFIG_KEY_") and value.lower().startswith(LANE_HOOK_KEYS)
           for key, value in source.items()):
        return True
    return lane_pane(source)


def hook(harness: str, raw: str) -> int:
    """A harness hook: forward a root's question, never a lane's. Always exits 0 and prints nothing."""
    if in_lane():
        return 0
    try:
        config = load_config()
    except NotifyError as error:
        log_error(str(error))
        return 0
    if not config.enabled:
        return 0
    if config.problems():
        log_error("notify is on but its config is incomplete: mux notify status")
        return 0
    try:
        payload = json.loads(raw) if raw.strip() else {}
    except ValueError:
        return 0
    ask = extract(harness, payload)
    if ask is None:
        return 0
    # A Herdr pane wins over a Rex terminal (mux_dispatch.core.select_backend): Herdr started in a Rex terminal
    # inherits its REX_BLOCK, which is not where this root runs.
    herdr_pane = os.environ.get("HERDR_PANE_ID") or "" if os.environ.get("HERDR_ENV") == "1" else ""
    block = "" if herdr_pane else os.environ.get("REX_BLOCK") or ""
    dispatch({"harness": ask.harness, "body": ask.body, "cwd": ask.cwd or os.getcwd(), "kind": ask.kind,
              "block": block, "herdr_pane": herdr_pane})
    return 0


# the command ------------------------------------------------------------------------------------------


def masked(topic: str) -> str:
    return topic[:3] + "…" if len(topic) > 3 else "…"


def status_report(config: Config) -> dict:
    secret = token(config) if config.token_env else None
    report = {"enabled": config.enabled, "config": str(config_path()), "server_host": config.host,
              "topic": masked(config.topic) if config.topic else "", "token_env": config.token_env,
              "token": "found" if secret else "not found", "priority": config.priority, "problems": config.problems() if config.enabled or config.server
              else []}
    with contextlib.suppress(OSError):
        report["last_error"] = (state_dir() / "last-error").read_text().strip()
    return report


def command(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog=PROG, description="Forward root-session questions to ntfy (docs/notify.md).")
    sub = parser.add_subparsers(dest="action", required=True)
    on = sub.add_parser("on", help="switch forwarding on (and set the server, topic or token variable)")
    on.add_argument("--server", help="the ntfy server's URL, e.g. https://ntfy.example.org")
    on.add_argument("--topic", help="the topic to publish to (letters, digits, - and _)")
    on.add_argument("--token-env", help=f"the variable secrets.zsh exports the token in (default {DEFAULT_TOKEN_ENV})")
    on.add_argument("--priority", type=int, help=f"ntfy priority 1-5 (default {DEFAULT_PRIORITY})")
    sub.add_parser("off", help="switch forwarding off (the settings stay)")
    status = sub.add_parser("status", help="show the state (server host only, topic masked, token found or not)")
    status.add_argument("--json", action="store_true")
    sub.add_parser("test", help="send one test message now and wait for the server's answer")
    args = parser.parse_args(argv)
    if args.action != "status" and in_lane():
        print(f"{PROG}: refused inside a lane: notifications are the root sessions'; "
              "ask the coordinator", file=sys.stderr)
        return 1
    try:
        config = load_config()
    except NotifyError as error:
        print(f"{PROG}: {error}", file=sys.stderr)
        return 1
    if args.action == "on":
        for name in ("server", "topic", "token_env", "priority"):
            value = getattr(args, name)
            if value is not None:
                setattr(config, name, value.rstrip("/") if name == "server" else value)
        config.enabled = True
        problems = config.problems()
        if problems:
            print(f"{PROG}: not switched on: " + "; ".join(problems), file=sys.stderr)
            return 2
        save_config(config)
        parts = urlsplit(config.server)
        if parts.scheme == "http" and parts.hostname not in ("127.0.0.1", "localhost", "::1"):
            print(f"{PROG}: warning: {config.host} is plain http: the token and questions travel unencrypted",
                  file=sys.stderr)
        print(f"{PROG}: on, server {config.host}, token {'found' if token(config) else 'not found'} "
              f"({config.token_env}); root sessions forward their questions (lanes never)")
        return 0
    if args.action == "off":
        if not config_path().exists():
            print(f"{PROG}: off (no config)")
            return 0
        config.enabled = False
        save_config(config)
        print(f"{PROG}: off")
        return 0
    if args.action == "status":
        report = status_report(config)
        if args.json:
            print(json.dumps(report))
            return 0
        state = "on" if config.enabled else "off"
        print(f"{PROG}: {state}" + (f", server {report['server_host']}, topic {report['topic']}, token "
                                    f"{report['token']} ({config.token_env}), priority {config.priority}"
                                    if config.server else " (not configured: mux notify on --server URL --topic NAME)"))
        for problem in report["problems"]:
            print(f"{PROG}: problem: {problem}")
        if report.get("last_error"):
            print(f"{PROG}: last error: {report['last_error']} (log: {state_dir() / 'errors.log'})")
        return 0
    # test: sent even while off (that is how a new server is tried), never from a lane
    problems = config.problems()
    if problems:
        print(f"{PROG}: cannot test: " + "; ".join(problems), file=sys.stderr)
        return 2
    host = socket.gethostname().split(".")[0]
    try:
        post(config, Message("mux notify test", f"Test from {host}: root-session questions reach this topic.",
                             ["white_check_mark"], 3))
    except NotifyError as error:
        print(f"{PROG}: test failed: {error}", file=sys.stderr)
        return 1
    print(f"{PROG}: test message sent to {config.host}")
    return 0


def main(argv: list[str] | None = None) -> int:
    argv = sys.argv[1:] if argv is None else argv
    if argv[:1] == ["hook"]:
        harness = argv[1] if len(argv) > 1 else ""
        if harness not in HARNESSES:
            return 0
        raw = argv[2] if len(argv) > 2 else (sys.stdin.read() if not sys.stdin.isatty() else "")
        try:
            return hook(harness, raw)
        except Exception as error:  # noqa: BLE001 - a hook must never fail the harness
            log_error(f"hook {harness}: {type(error).__name__}")
            return 0
    if argv[:1] == ["send"]:
        try:
            job = json.loads(sys.stdin.read() or "{}")
        except ValueError:
            return 1
        return deliver(job if isinstance(job, dict) else {})
    return command(argv)


if __name__ == "__main__":
    sys.dont_write_bytecode = True
    sys.exit(main())
