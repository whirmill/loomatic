"""Fakes shared by the lane and events suites (test_lane_*.py, test_lane_rex*.py, test_herdr_events.py) and
their process hygiene, on tools/mux/tests/fakes/fake_rex_hygiene.py.

- The fakes. FAKE_REX: a rex CLI over a JSON state file whose `window new` really runs the window's command
  (test_lane_rex.py's docstring describes it); FAKE_AGENT: a harness (claude, codex, pi, agy) that reports like the
  real ones and acts on each prompt; FAKE_SHELL: the login shell a runner execs once its harness exits;
  FAKE_HERDR_JSON: Herdr's pane list, agent get and pane close over a JSON state file (Herdr beside Rex);
  FAKE_HERDR_CLI: the herdr CLI of lane's polling path (FAKE_* variables pick its answers);
  FAKE_HERDR_SERVER: a stateful herdr (panes, tabs, agents in FAKE_STATE) for starts, closes and status;
  FAKE_HERDR_EVENTS: the herdr CLI beside test_herdr_events.py's fake event server; FAKE_CODEX: a codex CLI;
  FAKE_HERDR_PANES: a stateful herdr CLI whose tabs really run their typed line (the provider contract suite).
- The hygiene. Each suite's temporary directory carries the run's prefix (temporary_directory, or
  fake_rex_hygiene.mkdtemp), so every fake started from it carries the prefix on its command line: the suite's
  janitor (fake_rex_hygiene.install in setUpModule) kills them if the suite is SIGKILLed, and
  check_fake_rex_orphans.py fails the run that leaves one. A fake that can outlive its call also ends with the
  suite process (FAKE_REX_OWNER, owner_env): FAKE_REX's event stream (FAKE_GUARD), FAKE_AGENT (FIXTURE_GUARD),
  and the waits of FAKE_SHELL and FAKE_HERDR_CLI (SH_GUARD).
"""
from __future__ import annotations

import os
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_rex_hygiene as hygiene  # noqa: E402

GUARD_MARKER = "# @fake-mux-guard@\n"

# Pasted into a Python fake at GUARD_MARKER (after its imports, which include os and time): fixture_guard() ends
# the fake once the suite process (FAKE_REX_OWNER) is gone. A no-op without FAKE_REX_OWNER.
FIXTURE_GUARD = r'''
def fixture_guard():
    """End this fake when the suite process that owns it (FAKE_REX_OWNER) is gone."""
    import threading
    owner = int(os.environ.get("FAKE_REX_OWNER") or 0)
    if not owner:
        return

    def watch():
        while True:
            try:
                os.kill(owner, 0)
            except ProcessLookupError:
                os._exit(0)
            except PermissionError:
                pass
            time.sleep(0.5)
    threading.Thread(target=watch, daemon=True).start()
'''

# The same for a shell fake: `fixture_gone && exit 0` in each round of its wait.
SH_GUARD = 'fixture_gone() { [ -n "${FAKE_REX_OWNER:-}" ] && ! kill -0 "$FAKE_REX_OWNER" 2>/dev/null; }\n'


def guarded(script: str) -> str:
    """A Python fake with FIXTURE_GUARD pasted at its marker."""
    if GUARD_MARKER not in script:
        raise ValueError("fake without the fixture guard marker")
    return script.replace(GUARD_MARKER, FIXTURE_GUARD, 1)


def owner_env() -> dict[str, str]:
    """The suite process, for the fakes' guards (fake_rex_hygiene.env() carries it too)."""
    return {"FAKE_REX_OWNER": str(os.getpid())}


def temporary_directory(label: str, dir: str | None = None) -> tempfile.TemporaryDirectory[str]:
    """A test's temporary directory carrying this run's prefix (keep `label` short: Unix socket paths)."""
    return tempfile.TemporaryDirectory(prefix=f"{hygiene.PREFIX}{label}", dir=dir)


def write_fakes(bin_dir: Path, fakes: dict[str, str]) -> None:
    """Each fake as an executable `bin_dir/<name>`."""
    bin_dir.mkdir(parents=True, exist_ok=True)
    for name, body in fakes.items():
        path = bin_dir / name
        path.write_text(body)
        path.chmod(0o755)


FAKE_REX = hygiene.fake(r'''#!/usr/bin/env python3
import base64, datetime, fcntl, json, os, re, signal, subprocess, sys, time
from pathlib import Path

STATE = Path(os.environ["FAKE_REX_STATE"])
OSC = re.compile(r"\x1b\]7501;([^\x1b\x07]*)(?:\x1b\\|\x07)")
SHELLS = {"sh", "bash", "zsh", "dash", "ksh", "fish"}
EPOCH = datetime.datetime(2026, 12, 5, tzinfo=datetime.timezone.utc)
# @fake-rex-hygiene@


def load():
    return json.loads(STATE.read_text())


def locked(change):
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = load()
        result = change(state)
        # Atomically, under the lock: readers (the test, unlocked calls) never see a truncated file.
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
        return result


def option(argv, flag):
    return argv[argv.index(flag) + 1] if flag in argv else None


def missing(block):
    print(f'Error: block target "{block}" not found', file=sys.stderr)
    return 3


def reports(block):
    """Every program status report in the block's output: [{state, kind, msg}] (clear included)."""
    out = block.get("out")
    if not out or not Path(out).exists():
        return []
    found = []
    for body in OSC.findall(Path(out).read_text(errors="replace")):
        pairs = dict(pair.split("=", 1) for pair in body.split(":") if "=" in pair)
        if "msg" in pairs:
            pairs["msg"] = base64.b64decode(pairs["msg"]).decode()
        found.append(pairs)
    return found


def stamp(count, at=None):
    """updated_at as Rex writes it: RFC 3339 with an offset, monotonic in the block's report count; the wall time the
    harness made the report (`at`, its `t`), as Rex stamps it, else EPOCH plus the count (a report without one)."""
    if at:
        moment = datetime.datetime.fromtimestamp(float(at), datetime.timezone.utc)
        return (moment + datetime.timedelta(microseconds=count)).isoformat(timespec="microseconds")
    return (EPOCH + datetime.timedelta(seconds=count)).isoformat(timespec="microseconds")


def record(block):
    found = reports(block)
    if not found or found[-1].get("state") == "clear":
        return None
    last = dict(found[-1])
    last["updated_at"] = stamp(len(found), last.pop("t", None))
    last.setdefault("app", "fake")
    last["effective_app"] = last["app"]
    return last


def table():
    rows = subprocess.run(["ps", "-A", "-o", "pid=,ppid=,pgid=,comm="], capture_output=True, text=True).stdout
    procs = {}
    for line in rows.splitlines():
        parts = line.split(None, 3)
        if len(parts) == 4:
            procs[int(parts[0])] = (int(parts[1]), int(parts[2]), os.path.basename(parts[3].strip()).lstrip("-"))
    return procs


def process(block):
    if block.get("starting"):  # a block whose program is still starting: no process, no exit yet
        return {"child": None, "foreground": None, "last_exit": None}
    pid = block.get("pid")
    procs = table()
    if not pid or pid not in procs:
        return {"child": None, "foreground": None, "last_exit": {"code": 0}}
    child = {"pid": pid, "name": procs[pid][2]}
    # The terminal's foreground job: a child in its own process group (the runner's harness), else the child.
    jobs = [p for p, (parent, group, _) in procs.items() if parent == pid and group == p]
    front = {"pid": jobs[0], "name": procs[jobs[0]][2]} if jobs else child
    return {"child": child, "foreground": front, "last_exit": None}


def session_event(kind, payload):
    return json.dumps({"type": "session_event", "payload": {"session_id": "session:01-test",
                                                            "event": {"type": kind, "payload": payload}}})


def events():
    if os.environ.get("FAKE_REX_NO_EVENTS"):
        print("Error: events unavailable", file=sys.stderr)
        return 1
    hygiene_guard()  # ends with its test (state file, parent, owner) or its reader
    if os.environ.get("FAKE_REX_EVENTS_HANG"):  # connected, but nothing ever comes (until its test is gone)
        while STATE.exists():
            time.sleep(0.5)
        return 0
    print(session_event("client_connected", {"client_id": "client:x"}), flush=True)
    die = float(os.environ.get("FAKE_REX_EVENTS_DIE_AFTER") or 0)
    began = time.monotonic()
    init_blocks = load()["blocks"]
    seen = {name: len(reports(block)) for name, block in init_blocks.items()}
    fronts, known = {}, set(init_blocks)
    while True:
        if die and time.monotonic() - began > die:
            return 0  # the stream ends mid-wait (the server went away and came back)
        blocks = load()["blocks"]
        for block in sorted(known - set(blocks)):
            print(session_event("block_closed", {"block_id": block}), flush=True)
        known = set(blocks)
        for name, block in blocks.items():
            found = reports(block)
            start = seen.get(name, 0)
            for count, item in enumerate(found[start:], start + 1):
                if item.get("state") == "clear":  # the live wire: the removed ids and why
                    payload = {"block_id": name, "name": "program_status_removed",
                               "payload": {"ids": [""], "reason": "clear"}}
                else:
                    rec = {**{key: value for key, value in item.items() if key != "t"},
                           "updated_at": stamp(count, item.get("t")), "effective_app": item.get("app", "fake")}
                    payload = {"block_id": name, "name": "program_status_changed",
                               "payload": {"id": "", "record": rec, "reason": "report"}}
                print(session_event("block_event", payload), flush=True)
            seen[name] = len(found)
            front = (process(block).get("foreground") or {}).get("pid")
            if fronts.get(name, front) != front:
                print(session_event("block_event", {"block_id": name, "name": "process_changed",
                                                    "payload": {"foreground": None}}), flush=True)
            fronts[name] = front
        time.sleep(0.05)


def run(argv):
    state = load()
    with open(state["log"], "a") as log:
        log.write(json.dumps(argv) + "\n")
    blocks = state["blocks"]
    if argv[:1] == ["events"]:
        return events()
    argv, code = strict_scope(argv, blocks, state.get("session"))
    if code is not None:
        return code
    if argv[:2] == ["whoami", "--json"]:
        print(json.dumps({"session_id": state["session"], "endpoint": "unix:///fake/rex/server.sock",
                          **({} if state.get("no_host_id") else {"host_id": "fake-host-1"}),
                          "instance_id": state.get("instance_id", "fake-instance-1")}))
        return 0
    if argv[:2] == ["window", "new"] or argv[:1] == ["new"]:
        split = argv.index("--")
        options, command = argv[(1 if argv[0] == "new" else 2):split], argv[split + 1:]
        session, cwd, first = option(options, "-s"), option(options, "-c"), option(options, "--window")
        known = state.get("sessions", [{"session_id": state.get("session")}])  # as `ls` lists them
        if argv[0] == "window" and session and session not in [row["session_id"] for row in known]:
            print(f'Error: session target "{session}" not found', file=sys.stderr)
            return 3
        env = dict(os.environ)
        if HOST != "local":  # a terminal on the host: its own state directory, never the caller's
            env["XDG_STATE_HOME"] = os.environ["FAKE_PEER_XDG"]
        rest = list(options)
        while "--env" in rest:
            at = rest.index("--env")
            key, _, value = rest[at + 1].partition("=")
            env[key] = value
            del rest[at:at + 2]
        named = [w for w in rest if not w.startswith("-") and w not in (session, cwd, first)][0]
        label = first if argv[0] == "new" else named
        if cwd and not Path(cwd).is_dir():
            cwd = os.environ["HOME"]  # as Rex does: a missing -c directory starts in the home directory
        if "--interactive" in options and os.environ.get("FAKE_REX_SHELL_STARTUP_S"):
            # As Rex 1.0.1 does: the login shell reads its startup files, then execs the command (same pid).
            command = ["/bin/sh", "-c", f'sleep {os.environ["FAKE_REX_SHELL_STARTUP_S"]}; exec "$@"', "sh", *command]

        def create(state):
            nonlocal session
            state["serial"] += 1
            prefix = state.get("prefix", "")
            block, window = f"block:{prefix}{state['serial']:02d}", f"window:{prefix}{state['serial']:02d}"
            if argv[0] == "new":
                session = f"session:{prefix}{state['serial']:02d}"
                state.setdefault("sessions", []).append({"session_id": session, "label": named})
            out = Path(state["dir"]) / f"{block}.out"
            inp = Path(state["dir"]) / f"{block}.in"
            inp.touch()
            env["REX_BLOCK"] = block
            env["FAKE_INPUT"] = str(inp)
            with open(out, "ab") as handle:
                child = subprocess.Popen(command, cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=handle,
                                         stderr=subprocess.STDOUT, start_new_session=True)
            hygiene_register(f"pgid {child.pid}")
            state["blocks"][block] = {"window_id": window, "session": session, "pid": child.pid, "out": str(out),
                                      "in": str(inp), "label": "shell", "cwd": cwd or os.getcwd()}
            state["windows"].append({"window_id": window, "label": label, "session": session})
            state["pids"].append(child.pid)
            made = {"window_id": window, "block_ids": [block], "revision": state["serial"]}
            return {"session_id": session, "initial_windows": [made]} if argv[0] == "new" else made
        print(json.dumps(locked(create)))
        return 0
    if argv[:2] == ["block", "inspect"]:
        block = argv[2]
        if block not in blocks:
            return missing(block)
        row = blocks[block]
        session = row["session"]
        if block in state.get("stale_inspect", {}):  # set by a test: once, the session it had before it moved
            session = locked(lambda state: state["stale_inspect"].pop(block))
        print(json.dumps({"block": {"block_id": block, "window_id": row["window_id"], "label": row.get("label")},
                          "session_id": session}))
        return 0
    if argv[:2] == ["ls", "--json"]:
        print(json.dumps({"sessions": state.get("sessions", [{"session_id": state["session"], "label": "test"}])}))
        return 0
    if argv[:2] == ["hosts", "--json"]:  # rex 1.0.1's shape: each host nested under "host"
        hosts = json.loads(os.environ.get("FAKE_REX_HOSTS") or json.dumps(
            [{"id": "host:1", "label": "box2", "endpoints": ["ssh://me@box2.lan"]}]))
        print(json.dumps({"home": {"label": "", "endpoint": "unix:///x", "this_machine": True},
                          "hosts": [{"host": host, "from": "home", "held": False} for host in hosts]}))
        return 0
    if argv[:2] == ["window", "ls"]:  # a session's windows, each with its blocks (the provider's list_panes)
        session = option(argv, "-s")
        print(json.dumps({"windows": [{**w, "block_ids": [b for b, r in blocks.items() if r["window_id"] == w["window_id"]]}
                                      for w in state["windows"] if w["session"] == session]}))
        return 0
    if argv[:2] == ["block", "ls"]:
        session = option(argv, "-s")
        if not session:
            print("Error: rex block ls --json requires one session. Pass -s SESSION", file=sys.stderr)
            return 2
        print(json.dumps({"blocks": [{"block_id": b, "label": r.get("label")} for b, r in blocks.items()
                                     if r["session"] == session]}))
        return 0
    if argv[:2] == ["block", "rename"]:
        block, label = argv[2], argv[3]
        if block not in blocks:
            return missing(block)
        locked(lambda state: state["blocks"][block].update(label=label))
        return 0
    if argv[:2] == ["block", "call"]:
        block = option(argv, "-b")
        if block not in blocks:
            return missing(block)
        method = [w for w in argv[2:] if not w.startswith("-") and w != block][0]
        if method == "program_status":
            # Rex drops a block's reports with its process (a block it keeps open after an exit has none).
            found = record(blocks[block]) if process(blocks[block]).get("child") else None
            print(json.dumps({"records": [found] if found else []}))
        elif method == "pwd":  # its shell's directory, as Rex reports it (OSC 7: a file:// URL)
            cwd = blocks[block].get("cwd")
            print(json.dumps({"pwd": f"file://localhost{cwd}" if cwd else None}))
        elif method == "program_resume_records":  # set by a test; cleared with the harness, as Rex does
            alive = (process(blocks[block]).get("foreground") or {}).get("name") not in SHELLS | {None}
            print(json.dumps({"records": blocks[block].get("resume_records", []) if alive else []}))
        else:
            print(json.dumps(process(blocks[block])))
        return 0
    if argv[0] == "capture":
        block = option(argv, "-b")
        if block not in blocks:
            return missing(block)
        out = blocks[block].get("out")
        text = Path(out).read_text(errors="replace") if out and Path(out).exists() else ""
        print(OSC.sub("", text).rstrip("\n"))
        return 0
    if argv[:3] == ["api", "call", "block.event"]:
        request = json.loads(argv[3])
        block = request["block_id"]
        if block not in blocks:
            return missing(block)
        if request.get("session_id") and blocks[block].get("session") != request["session_id"]:
            return missing(block)
        with open(blocks[block]["in"], "a") as handle:
            handle.write(request["event"]["payload"]["text"])
        return 0
    if argv[0] == "send-key":
        block = option(argv, "-b")
        if block not in blocks:
            return missing(block)
        keys = [w for w in argv[1:] if w not in ("-b", block)]
        with open(blocks[block]["in"], "a") as handle:
            for key in keys:
                handle.write("\n" if key == "enter" else f"KEY:{key}\n")
        return 0
    if argv[:2] == ["block", "close"]:
        block = argv[2]
        if block not in blocks:
            return missing(block)
        pid = blocks[block].get("pid")
        if pid:
            try:
                os.killpg(pid, signal.SIGHUP)
            except ProcessLookupError:
                pass

        def drop(state):
            window = state["blocks"].pop(block)["window_id"]
            state["windows"] = [w for w in state["windows"] if w["window_id"] != window]
        locked(drop)
        return 0
    print(f"fake rex: unexpected {argv}", file=sys.stderr)
    return 2


if os.environ.get("FAKE_REX_RAW_LOG"):  # every call as given, --autostart=false included
    with open(os.environ["FAKE_REX_RAW_LOG"], "a") as raw:
        raw.write(json.dumps(sys.argv[1:]) + "\n")
argv = [w for w in sys.argv[1:] if w != "--autostart=false"]
# -S HOST (a Rex host: its own state file; only "box2" exists, and FAKE_REX_HOST_DOWN takes it down) and its
# --timeout; a rex run on the host itself (FAKE_ON_PEER, through the fake ssh) is that host's local server.
HOST = "box2" if os.environ.get("FAKE_ON_PEER") else "local"
if argv[:1] == ["-S"]:
    HOST, argv = argv[1], argv[2:]
    if HOST != "box2" or os.environ.get("FAKE_REX_HOST_DOWN"):
        print(f"Error: connecting to Rex server {HOST} timed out after 1s; increase --timeout", file=sys.stderr)
        sys.exit(4)
argv = [w for w in argv if not w.startswith("--timeout=")]
if HOST != "local":
    STATE = Path(os.environ["FAKE_REX_PEER_STATE"])
sys.exit(run(argv))
''')


FAKE_AGENT = guarded(r'''#!/usr/bin/env python3
import base64, json, os, sys, time
from pathlib import Path
# @fake-mux-guard@

argv = sys.argv[1:]
if argv[:2] in (["auth", "status"], ["login", "status"]):
    print("Logged in")
    sys.exit(0)
if argv[:1] == ["models"]:  # agy's login check: the account's models
    print("Gemini 4 Neon (Low)")
    sys.exit(0)
if argv[:2] == ["auth", "check"]:  # Pi's login check of a model (pi auth check --model M --json --no-refresh)
    print('{"status": "ready"}')
    sys.exit(0)


def report(state, msg=None, kind=None):
    pairs = [f"state={state}", "app=" + os.path.basename(sys.argv[0]), f"t={time.time():.6f}"]  # Rex's wall time
    if kind:
        pairs.append(f"kind={kind}")
    if msg:
        pairs.append("msg=" + base64.b64encode(msg.encode()).decode())
    sys.stdout.write("\x1b]7501;" + ":".join(pairs) + "\x1b\\")
    sys.stdout.flush()


def say(text):
    print(text, flush=True)


def trusted():
    """The screen once a trust dialog is answered: the harness redraws with its model line (as Claude, agy and Codex
    do), the line `lane start` reads (and would re-read for 10 s were it missing)."""
    say("trusted")
    model = next((argv[at + 1] for at, word in enumerate(argv[:-1]) if word in ("--model", "-m")), "")
    say(f"model {model}" if model else "Opus 5.5 · Claude Max")  # without --model: a line Claude Code draws


state_dir = Path(os.environ["XDG_STATE_HOME"]) / "lane"
lane = os.environ.get("LOOMATIC_LANE", "")
seen = {key: os.environ.get(key) for key in ("LOOMATIC_LANE", "LOOMATIC_LANE_GENERATION",
                                             "ENABLE_CLAUDEAI_MCP_SERVERS", "CLAUDE_CODE_DISABLE_ARTIFACT",
                                             "LOOMATIC_LANE_SHIMS", "PATH")}
seen["git_config"] = {key: value for key, value in os.environ.items() if key.startswith("GIT_CONFIG_")}
seen["former_lane_keys"] = sorted(key for key in os.environ if key.startswith("DOTFILES_LANE"))  # none any more
seen["record_before_start"] = (state_dir / f"{lane}/.meta/lane.json").exists()
seen["argv"] = argv
(Path(os.environ["FAKE_INPUT"]).with_suffix(".env")).write_text(json.dumps(seen))
# FAKE_AGENT_MODE_<KIND> (FAKE_AGENT_MODE_PI, ...): that kind's startup, before FAKE_AGENT_MODE (a chain's entries).
mode = (os.environ.get("FAKE_AGENT_MODE_" + os.path.basename(sys.argv[0]).upper())
        or os.environ.get("FAKE_AGENT_MODE", "idle"))
inbox = Path(os.environ["FAKE_INPUT"])
fixture_guard()  # ends with the suite process, whatever its test left
with open(inbox.parent / "harness.pids", "a") as pids:  # its own process group: the test's cleanup ends it
    pids.write(f"{os.getpid()}\n")
if os.environ.get("FAKE_REX_REGISTRY"):  # and the suite's (fake_rex_hygiene: every suite using this fake)
    with open(os.environ["FAKE_REX_REGISTRY"], "a") as registry:
        registry.write(f"pgid {os.getpid()}\n")
if mode == "crash":  # an invalid flag or model: the harness exits before anything
    print("error: unknown option --bogus", flush=True)
    sys.exit(2)
offset = 0


def lines():
    global offset
    while True:
        text = inbox.read_text()
        if "\n" in text[offset:]:
            end = text.index("\n", offset)
            line, offset = text[offset:end], end + 1
            return line
        time.sleep(0.05)


def trust_dialog(cursor):
    say("Accessing workspace:")
    say(os.getcwd())
    say("Quick safety check: Is this a project you created or one you trust?")
    say(("❯ " if cursor == 0 else "  ") + "Yes, I trust this folder")
    say(("❯ " if cursor == 1 else "  ") + "No, exit")
    say("Enter to confirm · Esc to cancel")


def agy_dialog(cursor):
    say("Accessing workspace:")
    say(os.getcwd())
    say("Do you trust the contents of this project?")
    say("Antigravity CLI requires permission to read, edit, and execute files here.")
    say(("> " if cursor == 0 else "  ") + "Yes, I trust this folder")
    say(("> " if cursor == 1 else "  ") + "No, exit")
    say("  ↑/↓ Navigate · enter Confirm")


if mode in ("agy-signin", "agy-signed-out"):  # agy 1.5.25 at every start: its auth report while it signs in
    say("Welcome to the Antigravity CLI. You are currently not signed in.")
    say(" \u28f7  Signing in...")
    report("blocked", "Sign in required", "auth")
    time.sleep(float(os.environ.get("FAKE_AGY_SIGNIN_S") or 2))
    if mode == "agy-signed-out":  # no saved login: a sign-in screen, no new report
        say("Sign in to use the Antigravity CLI")
        say("> Sign in with Google")
        while inbox.exists():  # never answered; ends with its test
            time.sleep(0.5)
        sys.exit(0)
    mode = "agy-trust"  # signed in: then as agy-trust
if mode == "agy-trust":  # agy 1.5.25: trusted by --settings (this session) or settings.json, else its dialog
    saved_path = Path.home() / ".gemini/antigravity-cli/settings.json"
    saved = json.loads(saved_path.read_text()) if saved_path.exists() else {}
    session = json.loads(argv[argv.index("--settings") + 1]) if "--settings" in argv else {}
    granted = set(saved.get("trustedWorkspaces") or [])
    if not os.environ.get("FAKE_AGY_IGNORE_SETTINGS"):  # an agy that keys the session's path another way
        granted |= set(session.get("trustedWorkspaces") or [])
    if {os.getcwd(), os.path.realpath(os.getcwd())} & granted:
        say("fake agy ready")
        report("idle")
    else:
        cursor = 0
        agy_dialog(cursor)
        report("blocked", "Trust this folder?", "permission")  # as Rex reports agy's dialog
        while True:
            key = lines()
            if key in ("KEY:up", "KEY:down"):
                cursor = 0 if key == "KEY:up" else 1
                agy_dialog(cursor)
            elif key == "":
                if cursor == 1:
                    sys.exit(1)
                break
        saved = json.loads(saved_path.read_text()) if saved_path.exists() else {}  # as agy saves the answer
        saved.setdefault("trustedWorkspaces", []).append(os.path.realpath(os.getcwd()))
        saved_path.parent.mkdir(parents=True, exist_ok=True)
        saved_path.write_text(json.dumps(saved, indent=2))
        trusted()
        report("idle")
elif mode == "codex-folder":  # Codex 0.174.0: trusted by -c projects={...} (this session) or config.toml
    import re, subprocess
    config_path = Path(os.environ.get("CODEX_HOME") or Path.home() / ".codex") / "config.toml"
    saved = config_path.read_text() if config_path.exists() else ""
    granted = set(re.findall(r'^\[projects\."([^"]+)"\]\ntrust_level = "trusted"$', saved, re.M))
    overrides = [argv[at + 1] for at, word in enumerate(argv[:-1]) if word == "-c"]
    if not os.environ.get("FAKE_CODEX_IGNORE_OVERRIDE"):
        for value in overrides:
            if value.startswith("projects="):
                granted |= set(re.findall(r'"([^"]+)"=\{trust_level="trusted"\}', value))
    common = subprocess.run(["git", "rev-parse", "--path-format=absolute", "--git-common-dir"],
                            capture_output=True, text=True).stdout.strip()
    root = os.path.realpath(os.path.dirname(common) if common.endswith("/.git") else os.getcwd())
    if {os.getcwd(), os.path.realpath(os.getcwd()), root} & granted:
        say("fake codex ready")
        report("idle")
    else:
        say("Folder access")
        say(os.getcwd())
        say("Trust this folder? Codex can read, edit, and run files here, subject to your")
        say("› 1. Trust and continue")
        say("  2. Back to Agent Command Center")
        say("  enter continue · esc back · ⌃c quit")
        report("blocked", None, "permission")  # as Rex reports Codex's dialog (record id startup/trust)
        while lines() != "":
            pass
        config_path.parent.mkdir(parents=True, exist_ok=True)
        with config_path.open("a") as config:  # as Codex saves the answer: the repository root's table
            config.write(f'\n[projects."{root}"]\ntrust_level = "trusted"\n')
        trusted()
        report("idle")
elif mode == "trust":
    cursor = 1
    trust_dialog(cursor)
    report("blocked", "trust this folder", "permission")  # as Claude Code 2.1 reports its trust dialog
    while True:
        key = lines()
        if key == "KEY:up":
            cursor = 0
            trust_dialog(cursor)
        elif key == "KEY:down":
            cursor = 1
            trust_dialog(cursor)
        elif key == "":
            if cursor == 1:
                sys.exit(1)
            break
    trusted()
    report("idle")
elif mode == "codex-trust":
    say("> You are in " + os.getcwd())
    say("Do you trust the contents of this directory? Working with untrusted contents comes with higher risk.")
    say("› 1. Yes, continue")
    say("  2. No, quit")
    while inbox.exists():  # never answered; ends with its test
        time.sleep(0.5)
    sys.exit(0)
elif mode == "start-error":  # comes up on its provider's error, reported as Rex reports Pi's (FAKE_START_TEXT)
    say("fake agent ready")
    report("error", os.environ["FAKE_START_TEXT"])
elif mode == "start-banner":  # reports nothing, its first screen ending on its error line (FAKE_START_TEXT)
    say(os.environ["FAKE_START_TEXT"])
elif mode == "silent":
    say("› Ask Codex to do anything")
elif mode == "scrolled":
    say("Do you trust the contents of this directory? (an old dialog, answered long ago)")
    for number in range(30):
        say(f"output line {number}")
    say("› Ask Codex to do anything")
elif mode == "deaf":
    say("fake agent ready")
    report("idle")
    while inbox.exists():  # never reads its input; ends with its test
        time.sleep(0.5)
    sys.exit(0)
else:
    say("fake agent ready")
    report("idle")

while True:
    prompt = lines()
    if prompt.startswith("KEY:"):
        continue
    say(f"> {prompt}")
    if prompt == "exit":
        sys.exit(0)
    if prompt.startswith("block:"):
        report("working")
        report("blocked", prompt[6:], "permission")
        continue
    if prompt.startswith("banner:"):  # a harness that reports nothing: its error line on its screen, no report
        time.sleep(0.2)
        say(prompt[7:])
        continue
    report("working")
    if prompt.startswith(("work:", "at:")):
        how, seconds, path, line = prompt.split(":", 3)
        time.sleep(float(seconds) if how == "work" else max(0.0, float(seconds) - time.time()))
        with open(path, "a") as handle:
            handle.write(line + "\n")
        report("done")
        report("idle")
    elif prompt.startswith("hold:"):
        _, ready, gate, path, line = prompt.split(":", 4)
        Path(ready).write_text("working")
        while not Path(gate).exists():
            time.sleep(0.02)
        with open(path, "a") as handle:
            handle.write(line + "\n")
        report("done")
        report("idle")
    elif prompt.startswith("both:"):
        _, epoch, other, path, line = prompt.split(":", 4)
        time.sleep(max(0.0, float(epoch) - time.time()))
        with open(path, "a") as handle:
            handle.write(line + "\n")
        while not Path(other).exists():
            time.sleep(0.05)
        report("done")
        report("idle")
    elif prompt.startswith("early:"):
        _, gate_path, path, line = prompt.split(":", 3)
        with open(path, "a") as handle:
            handle.write(line + "\n")
        while not Path(gate_path).exists():
            time.sleep(0.05)
        report("done")
        report("idle")
    elif prompt.startswith("error:"):
        time.sleep(0.2)
        report("error", prompt[6:])
    elif prompt.startswith("say:"):  # a line on its screen (a harness error line, say), then idle
        time.sleep(0.2)
        say(prompt[4:])
        report("idle")
    else:
        time.sleep(0.2)
        report("idle")
''')


# The login shell the runner execs once the harness exits; named ksh, a shell name on every platform (Linux
# names a script's process after the script, macOS after its interpreter).
FAKE_SHELL = "#!/bin/sh\n" + SH_GUARD + "echo 'fake shell'\nwhile :; do sleep 1; fixture_gone && exit 0; done\n"


# The other multiplexer: Herdr's pane list, agent get and pane close over a JSON state file.
FAKE_HERDR_JSON = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

STATE = Path(os.environ["FAKE_HERDR_STATE"])


def answer(result=None, code=None):
    print(json.dumps({"result": result} if code is None else {"error": {"code": code}}))
    return 0 if code is None else 1


def run(argv):
    state = json.loads(STATE.read_text())
    with open(state["log"], "a") as log:
        log.write(json.dumps(argv) + "\n")
    if argv[:2] == ["pane", "list"]:
        return answer({"panes": state["panes"]})
    if argv[:2] == ["agent", "get"]:
        agent = next((a for a in state["agents"] if argv[2] in (a.get("name"), a["pane_id"])), None)
        return answer({"agent": agent}) if agent else answer(code="agent_not_found")
    if argv[:2] == ["pane", "close"]:
        if not any(p["pane_id"] == argv[2] for p in state["panes"]):
            return answer(code="pane_not_found")
        state["panes"] = [p for p in state["panes"] if p["pane_id"] != argv[2]]
        state["agents"] = [a for a in state["agents"] if a["pane_id"] != argv[2]]
        scratch = STATE.with_name(f"{STATE.name}.{os.getpid()}.tmp")  # atomically: readers never see it truncated
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
        return answer({})
    print(f"fake herdr: unexpected {argv}", file=sys.stderr)
    return answer(code="unexpected")


sys.exit(run(sys.argv[1:]))
'''


FAKE_HERDR_CLI = """#!/bin/sh
""" + SH_GUARD + """echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "agent get") echo "{\\"result\\":{\\"agent\\":{\\"name\\":\\"$3\\",\\"pane_id\\":\\"w1:p1\\",\\"agent_status\\":\\"${FAKE_STATUS:-working}\\"}}}" ;;
  "agent prompt")
    case "${FAKE_SUBMIT:-working}" in
      stalled) echo '{"error":{"code":"agent_prompt_stalled","message":"no activity"}}' >&2; exit 1 ;;
      blocked) echo '{"error":{"code":"agent_blocked","message":"dialog"}}' >&2; exit 1 ;;
      *) echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
    esac ;;
  "agent wait")
    case "$4 $5" in
      "--until working")
        case "${FAKE_RESUME:-working}" in
          timeout) echo '{"error":{"code":"timeout","message":"timed out"}}' >&2; exit 1 ;;
          missing) echo '{"error":{"code":"agent_not_found","message":"no agent"}}' >&2; exit 1 ;;
          *) echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
        esac ;;
      "--until blocked")
        case "${FAKE_BLOCKED:-timeout}" in
          blocked) echo '{"result":{"agent":{"agent_status":"blocked"}}}' ;;
          missing) echo '{"error":{"code":"agent_not_found","message":"no agent"}}' >&2; exit 1 ;;
          *)
            # The lane finishes its result file on the second poll.
            polls=$(( $(cat "$FAKE_LOG.polls" 2>/dev/null || echo 0) + 1 )); echo "$polls" > "$FAKE_LOG.polls"
            if [ -n "$FAKE_RESULT_FILE" ] && [ "$polls" -ge 2 ]; then printf '%s\n' "$FAKE_RESULT_TEXT" > "$FAKE_RESULT_FILE"; fi
            sleep 0.2; echo '{"error":{"code":"timeout","message":"timed out"}}' >&2; exit 1 ;;
        esac ;;
      *)
        # FAKE_HOLD: the lane settles only once that file exists (a wait that ends only when stopped).
        if [ -n "${FAKE_HOLD:-}" ]; then while [ ! -e "$FAKE_HOLD" ]; do fixture_gone && exit 0; sleep 0.1; done; fi
        # FAKE_STOP: this call dies of SIGTERM before its wait gets any signal. `replaced` writes the wait's
        # replacement marker first, as replace_running does; `other` a marker naming another process (this
        # call); `alone` none (someone killed only the call).
        case "${FAKE_STOP:-}" in
          replaced) printf '{"pid": %s, "by": "lane wait"}' "$PPID" > "$XDG_STATE_HOME/lane/$3/.meta/pid.replaced" ;;
          other) printf '{"pid": %s, "by": "lane wait"}' "$$" > "$XDG_STATE_HOME/lane/$3/.meta/pid.replaced" ;;
        esac
        if [ -n "${FAKE_STOP:-}" ]; then kill -TERM $$; fi
        sleep "${FAKE_DELAY:-0}"
        case "$FAKE_WAIT" in
          timeout) echo '{"error":{"code":"timeout","message":"timed out"}}' >&2; exit 1 ;;
          *) echo "{\\"result\\":{\\"agent\\":{\\"agent_status\\":\\"$FAKE_WAIT\\"}}}" ;;
        esac ;;
    esac ;;
  # The pane's identity (a send's assignment record): the shell PID FAKE_SHELL_PID names (the run's stand-in,
  # tools/mux/tests/conftest.py); without one Herdr cannot tell (a send is refused).
  "pane process-info")
    if [ -n "${FAKE_SHELL_PID:-}" ]; then echo "{\\"result\\":{\\"process_info\\":{\\"pane_id\\":\\"$4\\",\\"shell_pid\\":$FAKE_SHELL_PID}}}"
    else echo '{"error":{"code":"unexpected","message":"no shell pid"}}' >&2; exit 1; fi ;;
esac
"""


FAKE_HERDR_SERVER = """#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
state_file = os.environ["FAKE_STATE"]
state = json.load(open(state_file))
args = sys.argv[1:]
def mutate_record(point):
    phase, _, action = os.environ.get("FAKE_RECORD_HOOK", "").partition(":")
    if phase != point:
        return
    record = Path(os.environ["XDG_STATE_HOME"]) / "lane" / "lane-r/.meta/lane.json"
    if action == "empty":
        assert record.read_text() == "", "start did not reserve with an empty file"
        record.unlink()
        record.touch(exist_ok=False)
    elif action == "remove":
        record.unlink()
    elif action == "replace":
        data = json.loads(record.read_text())
        data["generation"] = "foreign-generation"
        data["coordinator"] = "someone-else"
        if point == "close":
            data["pane_id"] = "w2:p4"
            state["panes"].append({"pane_id": "w2:p4", "label": "lane-r", "agent": "lane-r", "status": "idle"})
        scratch = record.with_suffix(".test-scratch")
        scratch.write_text(json.dumps(data))
        scratch.replace(record)
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write("herdr " + " ".join(args) + "\\n")
if args[:2] == ["agent", "start"]:  # its argv whole, whatever spaces the arguments hold
    with open(os.environ["FAKE_LOG"] + ".argv", "a") as log:
        log.write(json.dumps(args) + "\\n")
def out(result):
    json.dump(state, open(state_file, "w"))
    print(json.dumps({"result": result}))
def fail(code):
    print(json.dumps({"error": {"code": code}}), file=sys.stderr)
    sys.exit(1)
group, verb = args[0], args[1]
if (group, verb) == ("pane", "list"):
    out({"panes": state["panes"]})
elif (group, verb) == ("tab", "create"):
    mutate_record("reserve")
    if os.environ.get("FAKE_RECORD_HOOK") == "reserve:empty":
        fail("tab_create_failed")
    n = len(state["panes"]) + 1
    pane = {"pane_id": f"w1:p{n}", "tab_id": f"w1:t{n}", "workspace_id": args[args.index("--workspace") + 1],
            "label": None, "agent_session": {}, **({"cwd": args[args.index("--cwd") + 1]} if "--cwd" in args else {}),
            # the environment its shell starts with (herdr 0.9.5's --env KEY=VALUE, repeatable)
            "env": dict(args[at + 1].split("=", 1) for at, word in enumerate(args[:-1]) if word == "--env")}
    state["panes"].append(pane)
    out({"tab": {"tab_id": pane["tab_id"]}, "root_pane": {"pane_id": pane["pane_id"]}})
elif (group, verb) == ("workspace", "list"):  # the state's own, else the coordinator's w1 and another, w2
    out({"workspaces": state.get("workspaces") or [{"workspace_id": "w1", "label": "project", "number": 1},
                                                   {"workspace_id": "w2", "label": "other", "number": 2}]})
elif (group, verb) == ("pane", "rename"):
    next(p for p in state["panes"] if p["pane_id"] == args[2])["label"] = args[3]
    out({"pane": {}})
elif (group, verb) == ("agent", "start") and os.environ.get("FAKE_START") == "agy-trust":
    # agy 1.5.25: trusted by its --settings (this session; unless FAKE_AGY_IGNORE_SETTINGS) or settings.json,
    # else on its trust dialog, "Yes" first and selected.
    pane = next(p for p in state["panes"] if p["pane_id"] == args[args.index("--pane") + 1])
    saved_path = Path.home() / ".gemini/antigravity-cli/settings.json"
    granted = set(json.loads(saved_path.read_text()).get("trustedWorkspaces") or []) if saved_path.exists() else set()
    if not os.environ.get("FAKE_AGY_IGNORE_SETTINGS") and "--settings" in args:
        granted |= set(json.loads(args[args.index("--settings") + 1]).get("trustedWorkspaces") or [])
    pane["agent"] = args[2]
    if {pane["cwd"], os.path.realpath(pane["cwd"])} & granted:
        pane["status"] = "idle"
        out({"agent": {"name": args[2], "pane_id": pane["pane_id"]}})
    else:
        pane.update(status="blocked", dialog=int(os.environ.get("FAKE_AGY_CURSOR", "0")), agy=True)
        json.dump(state, open(state_file, "w"))
        fail("agent_not_ready")
elif (group, verb) == ("agent", "start") and os.environ.get("FAKE_START") == "codex-trust":
    # Codex 0.174.0: trusted by -c projects={...} (this session; unless FAKE_CODEX_IGNORE_OVERRIDE) or by its
    # config.toml, else on its folder-trust dialog, "1. Trust and continue" first and selected.
    pane = next(p for p in state["panes"] if p["pane_id"] == args[args.index("--pane") + 1])
    config_path = Path.home() / ".codex/config.toml"
    lines = config_path.read_text().splitlines() if config_path.exists() else []
    granted = {line[len('[projects."'):-2] for at, line in enumerate(lines[:-1])
               if line.startswith('[projects."') and lines[at + 1] == 'trust_level = "trusted"'}
    harness = args[args.index("--") + 1:]
    if not os.environ.get("FAKE_CODEX_IGNORE_OVERRIDE"):
        for at, word in enumerate(harness[:-1]):
            if word == "-c" and harness[at + 1].startswith("projects="):
                granted |= {token for token in harness[at + 1].split('"')[1::2] if token != "trusted"}
    pane["agent"] = args[2]
    if {pane["cwd"], os.path.realpath(pane["cwd"])} & granted:
        pane["status"] = "idle"
        out({"agent": {"name": args[2], "pane_id": pane["pane_id"]}})
    else:
        pane.update(status="blocked", dialog=0, codex=True)
        json.dump(state, open(state_file, "w"))
        fail("agent_not_ready")
elif (group, verb) == ("agent", "start"):
    if os.environ.get("FAKE_START") in ("dialog", "trust"):
        # The root runs, named, on a startup dialog that Herdr does not call ready.
        pane = next(p for p in state["panes"] if p["pane_id"] == args[args.index("--pane") + 1])
        pane.update(agent=args[2], status="blocked", dialog=0)
        json.dump(state, open(state_file, "w"))
        fail("agent_not_ready")
    if os.environ.get("FAKE_START") == "broken":
        mutate_record("start")
        fail("agent_launch_failed")
    busy = state.setdefault("busy", int(os.environ.get("FAKE_BUSY", "0")))
    if busy:
        state["busy"] = busy - 1
        json.dump(state, open(state_file, "w"))
        fail("agent_pane_busy")
    pane = next(p for p in state["panes"] if p["pane_id"] == args[args.index("--pane") + 1])
    pane["agent"] = args[2]
    pane["kind"] = args[args.index("--kind") + 1]  # FAKE_BANNER_KIND: whose screen shows FAKE_BANNER
    pane["status"] = os.environ.get("FAKE_STATUS", "idle")
    out({"agent": {"name": args[2], "pane_id": pane["pane_id"]}})
elif (group, verb) == ("agent", "get"):
    # An unnamed agent (Herdr clears the name when the agent exits) is found by its pane only.
    pane = next((p for p in state["panes"] if p.get("agent") and (args[2] == p["pane_id"]
                 or (args[2] == p["agent"] and not p.get("unnamed")))), None)
    if pane is None:
        fail("agent_not_found")
    out({"agent": {"name": None if pane.get("unnamed") else pane["agent"], "pane_id": pane["pane_id"],
                   "agent_status": pane["status"]}})
elif (group, verb) == ("notification", "show"):
    out({"type": "ok"})
elif (group, verb) == ("agent", "prompt"):
    out({"agent": {"agent_status": "working"}})
elif (group, verb) == ("agent", "wait"):
    pane = next((p for p in state["panes"] if p.get("agent") and args[2] in (p["agent"], p["pane_id"])), None)
    if pane is None:
        fail("agent_not_found")
    if "working" in args:  # the resume phase sees it working
        out({"agent": {"agent_status": "working"}})
    elif "idle" not in args:  # a result-file poll: it never blocks
        if os.environ.get("FAKE_SETTLES_TO") == "unknown" and pane["status"] == "working":
            pane["status"] = "unknown"  # a silent harness: it stops, and a wait without `unknown` never ends
            json.dump(state, open(state_file, "w"))
        if os.environ.get("FAKE_RECORD_HOOK") == "file-wait:replace" and not Path(os.environ["FAKE_RESULT_PATH"]).exists():
            mutate_record("file-wait")
            Path(os.environ["FAKE_RESULT_PATH"]).write_text("RESULT: done\\n")
        fail("timeout")
    elif os.environ.get("FAKE_SETTLE") == "timeout" and pane["status"] == "working":
        fail("timeout")
    elif pane["status"] == "unknown" and "unknown" not in args:
        # A wait for a known settled state: FAKE_UNKNOWN_SETTLES names the state it reaches, else it stays unknown.
        if not os.environ.get("FAKE_UNKNOWN_SETTLES"):
            fail("timeout")
        pane["status"] = os.environ["FAKE_UNKNOWN_SETTLES"]
        out({"agent": {"agent_status": pane["status"]}})
    elif pane["status"] == "blocked" and "blocked" not in args:
        fail("timeout")
    else:
        mutate_record("wait")
        if os.environ.get("FAKE_SETTLE") == "move":
            pane["pane_id"] = "w2:p4"
        if pane["status"] == "working":  # FAKE_SETTLES_TO: the state it settles in (a silent harness: unknown)
            pane["status"] = os.environ.get("FAKE_SETTLES_TO", "idle")
        out({"agent": {"agent_status": pane["status"]}})
elif (group, verb) == ("agent", "read") and any("dialog" in p for p in state["panes"]):
    pane = next(p for p in state["panes"] if "dialog" in p)
    if pane.get("codex"):
        options = ["1. Trust and continue", "2. Back to Agent Command Center"]
        print("\\n".join(["", "  Folder access", "  " + pane["cwd"], "",
                         "  Trust this folder? Codex can read, edit, and run files here, subject to your",
                         "  decision will be saved.", "",
                         *[("› " if n == pane["dialog"] else "  ") + o for n, o in enumerate(options)], "",
                         "  enter continue · esc back · ⌃c quit"]))
    elif pane.get("agy"):
        options = ["Yes, I trust this folder", "No, exit"]
        print("\\n".join([" Accessing workspace:", " " + pane["cwd"], " Do you trust the contents of this project?",
                         " Antigravity CLI requires permission to read, edit, and execute files here.",
                         *[(" > " if n == pane["dialog"] else "   ") + o for n, o in enumerate(options)],
                         "   ↑/↓ Navigate · enter Confirm", " " * 80 + "Gemini 4 Neon · low"]))
    elif os.environ.get("FAKE_START") == "trust":
        options = ["No, exit", "Yes, I trust this folder"]
        print("\\n".join(["❯ claude --permission-mode bypassPermissions", "─" * 40, " Accessing workspace:",
                         " " + pane.get("cwd", "/somewhere"),
                         " Quick safety check: Is this a project you created or one you trust? (Like your own "
                         "code, a well-known open source project, or work from your team).",
                         " Security guide",
                         *[(" ❯ " if n == pane["dialog"] else "   ") + o + " " * 30 for n, o in enumerate(options)],
                         " Enter to confirm · Esc to cancel"]))
    else:
        print(" Do you want to use this API key?\\n ❯ 1. Yes\\n   2. No\\n Enter to confirm · Esc to cancel")
elif (group, verb) == ("agent", "send-keys"):
    pane = next(p for p in state["panes"] if p.get("agent") == args[2])
    for key in args[3:]:
        if key in ("down", "up") and not os.environ.get("FAKE_STUCK"):
            pane["dialog"] = max(0, min(1, pane["dialog"] + (1 if key == "down" else -1)))
        elif key == "enter" and pane.get("dialog") == (0 if pane.get("agy") or pane.get("codex") else 1):
            del pane["dialog"]
            pane["status"] = os.environ.get("FAKE_AFTER", "idle")
            state["trusted"] = True
            if pane.pop("codex", False):  # as Codex saves the answer: the repository root's table
                config_path = Path.home() / ".codex/config.toml"
                config_path.parent.mkdir(parents=True, exist_ok=True)
                with config_path.open("a") as config:
                    config.write('\\n[projects."' + os.path.realpath(pane["cwd"]) + '"]\\ntrust_level = "trusted"\\n')
            if pane.pop("agy", False):  # as agy saves the answer
                saved_path = Path.home() / ".gemini/antigravity-cli/settings.json"
                saved = json.loads(saved_path.read_text()) if saved_path.exists() else {}
                saved.setdefault("trustedWorkspaces", []).append(os.path.realpath(pane["cwd"]))
                saved_path.parent.mkdir(parents=True, exist_ok=True)
                saved_path.write_text(json.dumps(saved, indent=2))
    out({"type": "ok"})
elif (group, verb) == ("agent", "read") and os.environ.get("FAKE_SCREEN") == "error":
    print("● Working on it\\n■ stream error: unexpected status 401 Unauthorized\\n› Ask Codex to do anything")
elif (group, verb) == ("agent", "read") and os.environ.get("FAKE_SCREEN") == "banner" and (
        not os.environ.get("FAKE_BANNER_KIND") or os.environ["FAKE_BANNER_KIND"] == next(
            (p.get("kind") for p in state["panes"] if args[2] in (p.get("agent"), p["pane_id"])), None)):
    # FAKE_BANNER: the lines at the bottom of the screen, above the input line (with FAKE_BANNER_KIND, only on the
    # screen of an agent of that kind).
    print("● Working on it\\n" + os.environ["FAKE_BANNER"] + "\\n› Ask Codex to do anything")
elif (group, verb) == ("agent", "read"):
    print("0.0%/1.0M (auto)" + " " * 200 + "(zai) glm-5.3-flash • high" if os.environ.get("FAKE_SCREEN") == "pi"
          else "  Opus 5.5 · Claude Max")
elif (group, verb) == ("pane", "close"):
    if args[2] == "w1:p2":
        mutate_record("close")
        if os.environ.get("FAKE_CLOSE") == "fail":
            fail("refused")
    state["panes"] = [p for p in state["panes"] if p["pane_id"] != args[2]]
    out({"type": "ok"})
elif (group, verb) == ("pane", "run"):  # no JSON answer, like herdr 0.9.5
    # FAKE_SEND_FAIL refusals first, each sending nothing: herdr 0.9.5 refuses a line longer than the terminal's
    # canonical-mode limit with pane_send_failed while a new shell's line editor is not up yet.
    refusals = state.setdefault("send_refusals", int(os.environ.get("FAKE_SEND_FAIL", "0")))
    if refusals:
        state["send_refusals"] = refusals - 1
        json.dump(state, open(state_file, "w"))
        fail(os.environ.get("FAKE_SEND_CODE", "pane_send_failed"))
    pane = next(p for p in state["panes"] if p["pane_id"] == args[2])
    pane.setdefault("typed", []).append(args[3])
    # What the pane's shell had in its environment when this line reached it (the zsh direnv hook keys on it).
    pane.setdefault("marked", []).append("LOOMATIC_LANE" in (pane.get("env") or {}))
    json.dump(state, open(state_file, "w"))
elif (group, verb) == ("agent", "rename"):
    next(p for p in state["panes"] if p["pane_id"] == args[2]).pop("unnamed", None)
    out({"type": "ok"})
elif (group, verb) == ("session", "list") and not os.environ.get("FAKE_NO_SESSIONS"):  # a record's route
    print(json.dumps({"sessions": [{"name": name, "default": name == "default", "running": True,
                                    "socket_path": "/fake/" + name + ".sock"} for name in ("default", "work")]}))
elif (group, verb) == ("pane", "process-info") and os.environ.get("FAKE_SHELL_PID"):
    out({"process_info": {"shell_pid": int(os.environ["FAKE_SHELL_PID"])}})
else:
    fail("unexpected")
"""


# A stateful herdr (FAKE_HERDR_STATE: workspaces, panes, machines, notices, metadata) whose `tab create` starts a pane
# shell that waits for its typed line (`pane run`) and runs it as a shell would (exec keeps the PID); `pane send-text`
# and `pane send-keys` append to the pane's input file, `pane read` prints its output, `agent get` answers the status
# a test set on the pane (`agent`), `notification show` and `pane report-metadata` are recorded. In the state a test
# may set `aliases` (a moved pane's former ID -> its ID now, answered as Herdr 0.9.5 does), `no_pid` (process-info
# names no shell) and `refuse_run` (`pane run` fails with command_too_long).
FAKE_HERDR_PANES = r'''#!/usr/bin/env python3
import fcntl, json, os, signal, subprocess, sys
from pathlib import Path

STATE = Path(os.environ["FAKE_HERDR_STATE"])
signal.signal(signal.SIGHUP, signal.SIG_IGN)
SHELL = "IFS= read -r line < \"$FAKE_FIFO\"; rm -f \"$FAKE_FIFO\"; eval \"$line\""


def fail(code):
    print(json.dumps({"error": {"code": code}}), file=sys.stderr)
    return 1


def ok(result):
    print(json.dumps({"result": result}))
    return 0


def option(argv, flag):
    return argv[argv.index(flag) + 1] if flag in argv else None


def row(pane_id, pane):
    return {"pane_id": pane_id, "tab_id": pane["tab_id"], "workspace_id": pane["workspace_id"], "label": pane["label"]}


def foreground(pid):
    """The processes of the pane's foreground job: its shell's process group (the shell, or what it exec'd, and
    the children it started)."""
    rows = subprocess.run(["ps", "-A", "-o", "pid=,pgid=,stat="], capture_output=True, text=True).stdout
    found = []
    for line in rows.splitlines():
        parts = line.split()
        if len(parts) == 3 and int(parts[1]) == pid and not parts[2].startswith("Z"):
            found.append({"pid": int(parts[0])})
    return found


def shell(state, workspace, tab, cwd):
    """A new pane's shell: it reads one typed line (pane run) and evals it."""
    state["serial"] += 1
    pane = f"{workspace}:p{state['serial'] + 1}"
    fifo = Path(state["dir"]) / f"fifo-{state['serial']}"
    os.mkfifo(fifo)
    out = Path(state["dir"]) / f"{pane.replace(':', '_')}.out"
    inp = Path(state["dir"]) / f"{pane.replace(':', '_')}.in"
    inp.touch()
    env = {**os.environ, "HERDR_PANE_ID": pane, "FAKE_FIFO": str(fifo), "FAKE_INPUT": str(inp)}
    with open(out, "ab") as handle:
        child = subprocess.Popen(["sh", "-c", SHELL], cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=handle,
                                 stderr=subprocess.STDOUT, start_new_session=True)
    state["panes"][pane] = {"tab_id": tab or f"{workspace}:t{state['serial'] + 1}", "workspace_id": workspace,
                            "label": None, "pid": child.pid, "out": str(out), "in": str(inp), "fifo": str(fifo)}
    state["pids"].append(child.pid)
    return pane


def run(state, argv):
    panes = state["panes"]
    alias = state.get("aliases", {})  # a moved pane's former ID, still answered (Herdr 0.9.5) with the pane as it is now
    if argv[:2] in (["pane", "get"], ["pane", "close"], ["pane", "rename"], ["pane", "run"],
                    ["pane", "report-metadata"]) and len(argv) > 2 and argv[2] in alias:
        argv = [*argv[:2], alias[argv[2]], *argv[3:]]
    if argv[:2] == ["pane", "process-info"] and option(argv, "--pane") in alias:
        argv = ["pane", "process-info", "--pane", alias[option(argv, "--pane")]]
    if argv[:2] == ["machine", "list"]:
        print(json.dumps(state.get("machines", [])))
        return 0
    if argv[:2] == ["workspace", "list"]:
        return ok({"workspaces": state["workspaces"]})
    if argv[:2] == ["workspace", "create"]:  # a new workspace, with its first tab's idle shell pane
        label, cwd = option(argv, "--label"), option(argv, "--cwd")
        workspace = f"w{len(state['workspaces']) + 1}"
        while workspace in [item["workspace_id"] for item in state["workspaces"]]:
            workspace += "x"
        state["workspaces"].append({"workspace_id": workspace, **({"label": label} if label else {})})
        idle = shell(state, workspace, None, cwd)
        return ok({"workspace": {"workspace_id": workspace, "label": label}, "tab": {"tab_id": panes[idle]["tab_id"]},
                   "root_pane": {"pane_id": idle}})
    if argv[:2] == ["pane", "list"]:
        return ok({"panes": [row(key, value) for key, value in panes.items()]})
    if argv[:2] == ["tab", "create"]:
        workspace, label, cwd = option(argv, "--workspace"), option(argv, "--label"), option(argv, "--cwd")
        if workspace not in [item["workspace_id"] for item in state["workspaces"]]:
            return fail("workspace_not_found")
        if os.environ.get("FAKE_TAB_CREATE_FAILS"):
            return fail("injected_failure")
        pane = shell(state, workspace, None, cwd)
        tab = panes[pane]["tab_id"]
        return ok({"tab": {"tab_id": tab, "label": label}, "root_pane": {"pane_id": pane, "tab_id": tab}})
    pane = option(argv, "--pane") if argv[:2] == ["pane", "process-info"] else (argv[2] if len(argv) > 2 else None)
    if argv[:2] == ["agent", "get"] and pane not in panes:  # `agent get` takes an agent's name too
        pane = next((key for key, value in panes.items() if value.get("agent") and value.get("agent_name") == pane), pane)
    if argv[:2] in (["pane", "get"], ["pane", "rename"], ["pane", "process-info"], ["pane", "run"], ["pane", "close"],
                    ["pane", "send-text"], ["pane", "send-keys"], ["pane", "read"], ["pane", "report-metadata"],
                    ["agent", "get"]) and pane not in panes:
        return fail("agent_not_found" if argv[0] == "agent" else "pane_not_found")
    if argv[:2] == ["pane", "get"]:
        return ok({"pane": row(pane, panes[pane])})
    if argv[:2] == ["pane", "rename"]:
        panes[pane]["label"] = argv[3]
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "process-info"]:
        if state.get("no_pid"):  # a pane whose shell Herdr cannot name
            return ok({"process_info": {"pane_id": pane}})
        return ok({"process_info": {"pane_id": pane, "shell_pid": panes[pane]["pid"],
                                    "foreground_processes": foreground(panes[pane]["pid"])}})
    if argv[:2] == ["pane", "run"] and state.get("refuse_run"):
        return fail("command_too_long")
    if argv[:2] == ["pane", "run"]:
        with open(panes[pane]["fifo"], "w") as fifo:
            fifo.write(argv[3] + "\n")
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "close"]:
        try:
            os.killpg(panes[pane]["pid"], signal.SIGHUP)
        except ProcessLookupError:
            pass
        del panes[pane]
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "send-text"]:
        with open(panes[pane]["in"], "a") as handle:
            handle.write(argv[3])
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "send-keys"]:
        with open(panes[pane]["in"], "a") as handle:
            for key in argv[3:]:
                handle.write("\n" if key == "enter" else f"KEY:{key}\n")
        if "ctrl+c" in argv[3:]:  # what the terminal does: SIGINT to its foreground job
            try:
                os.killpg(panes[pane]["pid"], signal.SIGINT)
            except (ProcessLookupError, PermissionError):
                pass
        return ok({"type": "ok"})
    if argv[:2] == ["pane", "read"]:
        text = Path(panes[pane]["out"]).read_text(errors="replace")
        lines = int(option(argv, "--lines") or 0)
        print("\n".join(text.splitlines()[-lines:]) if lines else text, end="")
        return 0
    if argv[:2] == ["agent", "get"]:
        if not panes[pane].get("agent"):
            return fail("agent_not_found")
        return ok({"agent": {"pane_id": pane, "agent_status": panes[pane]["agent"]}})
    if argv[:2] == ["pane", "report-metadata"]:
        state.setdefault("metadata", []).append(argv[2:])
        return ok({"type": "ok"})
    if argv[:2] == ["notification", "show"]:
        state.setdefault("notices", []).append([argv[2], option(argv, "--body"), option(argv, "--sound")])
        return ok({"type": "ok"})
    print(f"fake herdr: unexpected {argv}", file=sys.stderr)
    return 2


def main(argv):
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(STATE.read_text())
        with open(state["log"], "a") as log:
            log.write(json.dumps(argv) + "\n")
        code = run(state, argv)
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
    return code


sys.exit(main(sys.argv[1:]))
'''


FAKE_CODEX = """#!/bin/sh
echo "codex $*" >> "$FAKE_LOG"
if [ -n "${FAKE_CODEX_SLEEP:-}" ]; then sleep "$FAKE_CODEX_SLEEP"; fi
exit "${FAKE_CODEX_EXIT:-0}"
"""


FAKE_HERDR_EVENTS = """#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "agent get")
    if [ -e "$FAKE_DIR/gone" ] || [ -e "$FAKE_DIR/gone-$3" ]; then echo '{"error":{"code":"agent_not_found"}}' >&2; exit 1; fi
    pane=$(cat "$FAKE_DIR/pane-$3" 2>/dev/null || cat "$FAKE_DIR/pane" 2>/dev/null || echo w1:p1)
    status=$(cat "$FAKE_DIR/status-$3" 2>/dev/null || echo "${FAKE_AGENT_STATUS:-working}")
    echo "{\\"result\\":{\\"agent\\":{\\"pane_id\\":\\"$pane\\",\\"agent_status\\":\\"$status\\"}}}" ;;
  "agent read") cat "$FAKE_DIR/screen" 2>/dev/null ;;
  "pane process-info")
    [ -e "$FAKE_DIR/shell_pid" ] || { echo '{"error":{"code":"pane_not_found"}}' >&2; exit 1; }
    echo "{\\"result\\":{\\"process_info\\":{\\"pane_id\\":\\"$3\\",\\"shell_pid\\":$(cat "$FAKE_DIR/shell_pid")}}}" ;;
  "agent wait")
    case "$4 $5" in
      "--until working")
        if [ "$FAKE_RESUME" = timeout ]; then echo '{"error":{"code":"timeout"}}' >&2; exit 1; fi
        echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
      "--until blocked") sleep 0.2; echo '{"error":{"code":"timeout"}}' >&2; exit 1 ;;
      *) echo '{"result":{"agent":{"agent_status":"'"${FAKE_WAIT:-done}"'"}}}' ;;
    esac ;;
esac
"""


# The repository's mux launchers (tools/mux/bin). The Herdr commands moved beside them (#174), as they are installed
# side by side in ~/.local/bin, and a launcher prefers the Herdr command next to itself (mux_dispatch.herdr_tool).
MUX_BIN = Path(__file__).resolve().parents[2] / "bin"
MUX_LAUNCHERS = ("lane", "lane-heavy", "mux-service", "mux-job", "mux")


def mux_launchers(directory: Path) -> Path:
    """DIRECTORY with a link to each of the repository's five mux launchers and nothing else, so a launcher run from
    there has no herdr-* beside it: the test's fake on PATH, or none, is the Herdr command it runs. A link resolves to
    tools/mux/bin, so the launcher still imports the repository's lib/."""
    directory.mkdir(parents=True, exist_ok=True)
    for name in MUX_LAUNCHERS:
        (directory / name).symlink_to(MUX_BIN / name)
    return directory
