"""Fakes of lanes on other machines (forwarding, #220): a Herdr that answers as this machine or as the saved
machine box2 (FAKE_ON_PEER), an ssh that runs the command here as box2 would (its own state, config and home; none of
the caller's pane or lane variables, as sshd forwards none), its login zsh and a logged-in claude. FAKE_CREATE_DELAY:
seconds each workspace or tab creation takes (a start held after its checks, for races).

Moved from test_lane_machines.py (FAKE_HERDR, FAKE_CLAUDE) unchanged, for the suites that outlive it.
"""
from __future__ import annotations

FAKE_HERDR = r'''#!/usr/bin/env python3
import glob, json, os, subprocess, sys
from pathlib import Path
args = sys.argv[1:]
where = "box2" if os.environ.get("FAKE_ON_PEER") else "local"
saved_session = os.environ.get("FAKE_SAVED_SESSION", "default")
session = "default"
if args[:1] == ["--machine"]:
    where, args = args[1], args[2:]
    session = saved_session
elif args[:1] == ["--session"]:
    session, args = args[1], args[2:]
open(os.environ["FAKE_LOG"], "a").write(f"{where}: herdr {' '.join(args)}\n")
with open(os.environ["FAKE_ROUTE_LOG"], "a") as routes:
    routes.write(f"{where}/{session}: {' '.join(args)}\n")
def session_file(name):
    suffix = "." + session if session != "default" else ""
    return str(Path(os.environ["FAKE_DIR"]) / (name + suffix))
def out(result):
    print(json.dumps({"result": result}))
def fail(code):
    print(json.dumps({"error": {"code": code}}), file=sys.stderr); sys.exit(1)
gone = os.path.exists(session_file("gone"))
pane = os.environ.get("FAKE_PANE", "w1:p2")
cmd = " ".join(args[:2])
if cmd in ("workspace create", "tab create") and os.environ.get("FAKE_CREATE_DELAY"):
    import time; time.sleep(float(os.environ["FAKE_CREATE_DELAY"]))  # a start held after its checks
if cmd == "machine list":
    saved = {"id": "abc", "label": "box2", "target": os.environ.get("FAKE_SAVED_TARGET", "me@box"), "enabled": True}
    if not os.environ.get("FAKE_NO_SAVED_SESSION"):
        saved["session"] = saved_session
    print(json.dumps([saved, {"id": "def", "label": "off", "target": "me@off", "enabled": False, "session": "default"}]))
elif cmd == "pane list":
    if os.environ.get("FAKE_BAD_PANE_LIST") and os.environ.get("FAKE_ON_PEER"):
        out({})
    else:
        rows = [] if gone and where != "local" else [{"pane_id": pane if where != "local" else "w9:p1",
                "workspace_id": "w9", "agent_session": None, "label": os.environ.get("FAKE_PANE_LABEL")}]
        if where != "local" and os.environ.get("FAKE_PEER_ALSO"):  # another pane of box2's server
            rows.append({"pane_id": os.environ["FAKE_PEER_ALSO"], "workspace_id": "w9", "agent_session": None})
        out({"panes": rows})
elif cmd == "workspace list":
    if where == "local":
        out({"workspaces": [{"workspace_id": "w9", "label": "example-repo", "number": 3}]})
    else:
        rows = [{"workspace_id": "w2", "label": "~", "number": 1}]
        if not os.environ.get("FAKE_NO_PROJECT") or os.path.exists(os.environ["FAKE_DIR"] + "/project"):
            rows.append({"workspace_id": "w1", "label": "example-repo", "number": 2})
        out({"workspaces": rows})
elif cmd == "workspace create":
    open(os.environ["FAKE_DIR"] + "/project", "w").close()
    out({"workspace": {"workspace_id": "w1"}, "tab": {"tab_id": "w1:t1"}, "root_pane": {"pane_id": "w1:p2"}})
elif cmd == "tab rename":
    out({})
elif cmd == "tab create":
    out({"tab": {"tab_id": "w1:t2"}, "root_pane": {"pane_id": "w1:p2"}})
elif cmd == "agent get" and not (os.path.exists(session_file("started-" + args[2]))
                                 or (":" in args[2] and glob.glob(session_file("started-*")))):
    fail("agent_not_found")  # no agent of that name before `agent start`
elif cmd == "agent start" and os.environ.get("FAKE_TRUST") and not os.path.exists(os.environ["FAKE_DIR"] + "/trusted"):
    open(session_file("started-" + args[2]), "w").close()
    fail("agent_not_ready")
elif cmd == "agent read" and os.environ.get("FAKE_TRUST") == "agy" and not os.path.exists(
        os.environ["FAKE_DIR"] + "/trusted"):  # agy 1.5.25's dialog: "Yes" first and selected
    print("Accessing workspace:\n/remote/worktree\nDo you trust the contents of this project?\n"
          "> Yes, I trust this folder\n  No, exit\n↑/↓ Navigate · enter Confirm")
elif cmd == "agent read" and os.environ.get("FAKE_TRUST") and not os.path.exists(os.environ["FAKE_DIR"] + "/trusted"):
    cursor = os.path.exists(os.environ["FAKE_DIR"] + "/cursor")
    print(" Accessing workspace:\n /remote/worktree\n Quick safety check: Is this a project you created or one you "
          "trust? (Like your own code.)\n Security guide\n" + (" ❯" if not cursor else "  ") + " No, exit\n"
          + (" ❯" if cursor else "  ") + " Yes, I trust this folder\n Enter to confirm · Esc to cancel")
elif cmd == "agent send-keys":
    for key in args[3:]:
        if key == "down":
            open(os.environ["FAKE_DIR"] + "/cursor", "w").close()
        elif key == "enter" and (os.path.exists(os.environ["FAKE_DIR"] + "/cursor")
                                 or os.environ.get("FAKE_TRUST") == "agy"):
            open(os.environ["FAKE_DIR"] + "/trusted", "w").close()
    out({"type": "ok"})
elif cmd in ("pane rename", "agent start", "pane close"):
    if cmd == "agent start":
        if os.environ.get("FAKE_START_FAIL"):
            fail("agent_launch_failed")
        open(session_file("started-" + args[2]), "w").close()
    if cmd == "pane close":
        if os.environ.get("FAKE_CONTEND_DURING_CLOSE"):
            base = Path(os.environ["XDG_STATE_HOME"]) / "lane"
            current = json.loads((base / "fix-x.mirror").read_text())
            def rpc(op, *args):
                result = subprocess.run(["lane", "remote", op, "--protocol", "6", "--lane", "fix-x", *args],
                                        capture_output=True, text=True, check=True, timeout=5)
                return json.loads(result.stdout)
            release = rpc("release", "--pane", pane, "--data",
                          json.dumps({"generation": current["generation"], "session": session}))
            record = rpc("record", "--data", json.dumps({"pane_id": "w1:p8", "generation": "other"}))
            Path(os.environ["FAKE_DIR"], "contenders.json").write_text(json.dumps([release, record]))
        open(session_file("gone"), "w").close()
    out({})
elif cmd == "pane run":  # no JSON answer, like herdr 0.9.5
    pass
elif cmd == "agent read":
    print("Opus 5.5 · Claude Max")
elif cmd == "agent get":
    settled = os.path.exists(session_file("settled"))
    # FAKE_AGENT_SESSION: the session its harness hook reported to Herdr.
    reported = ({"agent_session": {"source": "herdr:claude", "agent": "claude", "kind": "id",
                                   "value": os.environ["FAKE_AGENT_SESSION"]}}
                if os.environ.get("FAKE_AGENT_SESSION") and ":" not in args[2] else {})
    fail("agent_not_found") if gone else out({"agent": {"pane_id": pane, "name": args[2] if reported else None,
        "agent_status": "idle" if settled else os.environ.get("FAKE_STATE", "idle"), **reported}})
elif cmd == "agent wait":
    if "--until" in args and args[args.index("--until") + 1] == "blocked" and args.count("--until") == 1:
        fail("timeout")
    if "--until" in args and args[args.index("--until") + 1] == "working":
        out({"agent": {"agent_status": "working"}})
    elif os.environ.get("FAKE_SETTLE_ON_CLOSE"):
        Path(session_file("settled")).touch()
        out({"agent": {"agent_status": "idle"}})
    else:
        out({"agent": {"agent_status": os.environ.get("FAKE_STATE", "idle")}})
elif cmd == "agent prompt":
    out({"agent": {"agent_status": "working"}})
elif cmd == "session list" and not os.environ.get("FAKE_NO_SESSIONS"):  # this Herdr's sockets (a route)
    print(json.dumps({"sessions": [{"name": name, "default": name == "default", "running": True,
                                    "socket_path": f"/fake/{where}/{name}.sock"} for name in ("default", "review")]}))
else:
    fail("unexpected")
'''

FAKE_CLAUDE = '#!/bin/sh\necho \'{"loggedIn": true}\'\n'

# ssh: log the call, fail like a host that is down (FAKE_SSH_DOWN), else run the remote command as box2: its state
# (FAKE_PEER_STATE), its config (FAKE_PEER_CONFIG), home (FAKE_PEER_HOME) and LANE_MAX_DEPTH (FAKE_PEER_LANE_MAX_DEPTH)
# when given, and none of the caller's pane, lane or harness variables.
FORWARD_SSH = r"""#!/bin/sh
if [ -n "$FAKE_SSH_ARGV" ]; then printf '%s\037' "$@" >> "$FAKE_SSH_ARGV"; echo >> "$FAKE_SSH_ARGV"; fi
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box port 22: Connection refused" >&2; exit 255; fi
peer_home="${FAKE_PEER_HOME:-$HOME}"
peer_config="${FAKE_PEER_CONFIG:-$XDG_CONFIG_HOME}"
peer_depth="${FAKE_PEER_LANE_MAX_DEPTH:-${LANE_MAX_DEPTH:-}}"
exec env -u REX_BLOCK -u HERDR_PANE_ID -u HERDR_ENV -u LOOMATIC_LANE -u LOOMATIC_LANE_GENERATION \
  -u CLAUDE_CODE_SESSION_ID -u CODEX_THREAD_ID -u ANTIGRAVITY_CONVERSATION_ID -u CLAUDE_CONFIG_DIR -u LANE_MAX_DEPTH \
  ${peer_depth:+LANE_MAX_DEPTH=$peer_depth} \
  HOME="$peer_home" XDG_CONFIG_HOME="$peer_config" XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 sh -c "$last"
"""
# zsh -lc '<command>': box2's login shell. FAKE_PEER_ENV: where to dump the environment the command gets;
# FAKE_NO_LANE: no lane on its PATH; FAKE_HANG: a command that never ends.
FORWARD_ZSH = r"""#!/bin/sh
[ "$1" = "-lc" ] || exit 2
if [ -n "$FAKE_PEER_ENV" ]; then env > "$FAKE_PEER_ENV"; fi
if [ -n "$FAKE_HANG" ]; then exec sleep 60; fi
case "$2" in lane\ *) if [ -n "$FAKE_NO_LANE" ]; then echo "zsh:1: command not found: lane" >&2; exit 127; fi ;; esac
exec sh -c "$2"
"""


# Moved unchanged from the retired test_lane_machines.py (MACHINE_SSH, MACHINE_ZSH) and test_lane_rex_remote.py
# (REX_HOST_SSH, REX_HOST_ZSH): the sub-coordinator tree's remote fixtures run the forwarded lanes through them.
MACHINE_SSH = r'''#!/bin/sh
# FAKE_SSH_ARGV: every call's whole argv, one line each, its words separated by \037.
if [ -n "$FAKE_SSH_ARGV" ]; then printf '%s\037' "$@" >> "$FAKE_SSH_ARGV"; echo >> "$FAKE_SSH_ARGV"; fi
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box port 22: Connection refused" >&2; exit 255; fi
# Without a login shell (a direct herdr call by its absolute path) the command runs as the peer at once.
case "$last" in "zsh -lc "*) ;; *) export XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 ;; esac
exec sh -c "$last"
'''


MACHINE_ZSH = r'''#!/bin/sh
# zsh -lc '<command>': run it with sh, optionally pretending the remote speaks another protocol.
[ "$1" = "-lc" ] || exit 2
command="$2"
# A lane there of another protocol answers only with its own.
if [ -n "$FAKE_REMOTE_PROTOCOL" ]; then echo "{\"error\": \"protocol\", \"protocol\": $FAKE_REMOTE_PROTOCOL}"; exit 0; fi
# An older lane there: it knows no origin, fresh, checkpoints, read, lanes or status-batch op (argparse
# refuses them).
if [ -n "$FAKE_OLD" ]; then case "$command" in *"remote origin"*|*"remote fresh"*|*"remote checkpoints"*|*"remote read"*|*"remote lanes"*|*"remote status-batch"*)
  echo "lane remote: error: argument op: invalid choice" >&2; exit 2 ;; esac; fi
# FAKE_NO_BATCH: a peer without status-batch alone (its other ops answer).
case "$command" in *"remote status-batch"*) if [ -n "$FAKE_NO_BATCH" ]; then
  echo "lane remote: error: argument op: invalid choice" >&2; exit 2; fi ;; esac
case "$command" in *"remote release"*|*"remote close-mirror"*)
  if [ -n "$FAKE_ASSERT_NAME_RESERVED" ] && [ ! -s "$XDG_STATE_HOME/lane/fix-x.lane" ]; then
    echo '{"ok":false,"released":false,"error":"coordinator lost its reservation before release"}'; exit 0
  fi
esac
export XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1
case "$command" in
  *"remote seen"*)
    if [ -n "$FAKE_SLOW_SEEN" ]; then
      python3 -c 'import json, os, pathlib, time
sent = json.loads((pathlib.Path(os.environ["FAKE_COORD_STATE"]) / "lane/fix-x.sent").read_text())
pathlib.Path(os.environ["FAKE_DIR"], "seen-saw-delivered.json").write_text(json.dumps({"delivered": bool(sent.get("delivered"))}))
time.sleep(float(os.environ["FAKE_SLOW_SEEN"]))'
    fi ;;
  *"remote preflight"*)
    # A preflight without the version fields, heavy report and herdr path (FAKE_OLD, or the FAKE_RELEASE peers
    # whose `version` answers differently): the coordinator asks `version` and `heavy` on their own.
    if [ -n "$FAKE_OLD$FAKE_BARE_PREFLIGHT" ] || [ "$FAKE_RELEASE" = old ] || [ "$FAKE_RELEASE" = unscoped ]; then
      sh -c "$command" | python3 -c 'import json, os, sys
answer = json.loads(sys.stdin.read().splitlines()[-1])
bare = os.environ.get("FAKE_OLD") or os.environ.get("FAKE_BARE_PREFLIGHT") or os.environ.get("FAKE_RELEASE") in ("old", "unscoped")
for key in ("protocol", "guarded_close", "guarded_close_session", "rex_mirror", "heavy", "herdr") if bare else (): answer.pop(key, None)
print(json.dumps(answer))'; exit 0
    fi ;;
  *"remote version"*)
    if [ "$FAKE_RELEASE" = old ]; then echo '{"protocol":6}'; exit 0; fi
    if [ "$FAKE_RELEASE" = unscoped ]; then echo '{"protocol":6,"guarded_close":true}'; exit 0; fi
    # A guarded peer from before lane jobs: it advertises no lane_jobs.
    if [ "$FAKE_RELEASE" = nojobs ]; then echo '{"protocol":6,"guarded_close":true,"guarded_close_session":true,"rex_mirror":true}'; exit 0; fi ;;
  *"remote release"*)
    if [ "$FAKE_RELEASE" = old ]; then exec python3 "$FAKE_DIR/old-release.py"; fi ;;
  *"remote close-mirror"*)
    case "$FAKE_RELEASE" in
      old) echo 'unsupported close-mirror' >&2; exit 2 ;;
      refusal) echo '{"ok":false,"closed":false,"released":true,"error":"peer refused"}'; exit 0 ;;
      wrong-generation) echo '{"ok":true,"closed":true,"pane":"w1:p2","released":true,"session":"default","generation":"wrong"}'; exit 0 ;;
      wrong-absence-generation) echo '{"ok":true,"absent":true,"closed":false,"pane":"w1:p2","released":false,"session":"default","generation":"wrong"}'; exit 0 ;;
      lost-reply) sh -c "$command" >/dev/null || exit $?; echo 'SSH connection lost after peer call' >&2; exit 255 ;;
    esac ;;
esac
exec sh -c "$command"
'''


# ssh <options> <target> <command> and zsh -lc <command>: run the command here, as the host (its state directory,
# FAKE_ON_PEER), or fail as an unreachable host; FAKE_PEER_OLD answers `version` as a lane that predates
# Rex mirrors, FAKE_PEER_RECORD_FAILS refuses the mirror record.
REX_HOST_SSH = r"""#!/bin/sh
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_SSH_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box2.lan port 22: Connection refused" >&2; exit 255; fi
exec sh -c "$last"
"""


REX_HOST_ZSH = r"""#!/bin/sh
[ "$1" = "-lc" ] || exit 2
command="$2"
if [ -n "$FAKE_REMOTE_PROTOCOL" ]; then echo "{\"error\": \"protocol\", \"protocol\": $FAKE_REMOTE_PROTOCOL}"; exit 0; fi
case "$command" in
  *"remote seen"*)
    if [ -n "$FAKE_SLOW_SEEN" ]; then
      python3 -c 'import json, os, pathlib, time
sent = json.loads((pathlib.Path(os.environ["FAKE_COORD_LANES"]) / "lane-r.sent").read_text())
pathlib.Path(os.environ["FAKE_SEEN_PROBE"]).write_text(json.dumps({"delivered": bool(sent.get("delivered"))}))
time.sleep(float(os.environ["FAKE_SLOW_SEEN"]))'
    fi ;;
esac
export XDG_STATE_HOME="$FAKE_PEER_XDG" FAKE_ON_PEER=1
case "$command" in
  *"remote preflight"*) if [ -n "$FAKE_PEER_OLD" ]; then  # an older preflight: no version fields
    sh -c "$command" | python3 -c 'import json, sys
answer = json.loads(sys.stdin.read().splitlines()[-1])
for key in ("protocol", "guarded_close", "guarded_close_session", "rex_mirror", "heavy", "herdr"): answer.pop(key, None)
print(json.dumps(answer))'; exit 0; fi
    ;;
  *"remote version"*) if [ -n "$FAKE_PEER_OLD" ]; then
    echo '{"protocol":6,"guarded_close":true,"guarded_close_session":true}'; exit 0; fi ;;
  *"remote record"*) if [ -n "$FAKE_PEER_RECORD_FAILS" ]; then
    echo '{"ok":false,"error":"peer lane name is busy"}'; exit 0; fi ;;
esac
exec sh -c "$command"
"""
