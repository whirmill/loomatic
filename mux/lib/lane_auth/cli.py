"""The entry points lane_authority.py runs: the hook adapters (claude, codex, agy, pi), check, exec, pre-push,
lane-env, direnv and direnv-child.
"""
from __future__ import annotations

import json
import os
import shlex
import signal
import sys

from .base import NoRealGit, PUSH_CAPABILITIES, Refusal, Uncheckable
from .git_args import SHIMMED, SHIM_NAMES
from .lanes import exec_lane, in_lane, lane_start_env
from .exec_env import GUARD_FILE, GUARD_FLAGS, lane_exec_env, lane_exec_setup
from .guard import Guard
from .reasons import EXEC_LAYER, explain, guard_failure_reason, refusal_reason

# How long a hook adapter may take inside a lane before it refuses (fail closed): below the 15 s timeout of the
# Claude Code, Codex and Antigravity hooks and of Pi's bridge, which would otherwise kill it and (Claude Code, and
# Antigravity's `ask` under --dangerously-skip-permissions) let the command run.
GUARD_DEADLINE_S = 12


# The hook commands run an adapter framed (its second argument GUARD_FRAMED): it then ends its answer with
# GUARD_DECIDED on the same line, so a hook tells a guard that decided (an allow is the token alone) from one that
# exited 0 without deciding. Keep both in step with scripts/harness_config.py. Unframed (Pi, the hooks an earlier
# sync wrote) the answer is unchanged.
GUARD_FRAMED = "--framed"
GUARD_DECIDED = "loomatic-guard-decided"


class GuardDeadline(BaseException):
    """Raised by the hook adapter's timer inside a lane when GUARD_DEADLINE_S passes. A BaseException, so no
    `except Exception` in the guard's checks can swallow it and run on past the one-shot timer: checked_reason
    catches it by name."""


def direnv_main(argv: list[str]) -> int:
    """`direnv PYTHON REAL [ARGS...]`, run by the lane's direnv shim on the lane's PYTHON. `direnv exec DIR COMMAND...` runs COMMAND in the
    environment DIR's .envrc builds, whose PATH may put its own entries before the shims; given a path that is no
    directory (`direnv exec FILE ARGS...`) it runs FILE with the .envrc of FILE's directory (the path cleaned as Go's
    filepath.Clean does, which os.path.normpath matches). Either way direnv here runs `direnv-child` instead, which
    puts the shims first again and execs the command. Any other direnv call (and one direnv itself refuses: a
    missing path or command) runs unchanged."""
    if len(argv) < 2:
        print("usage: lane_authority.py direnv PYTHON REAL [ARGS...]", file=sys.stderr)
        return 2
    python, real, args = argv[0], argv[1], argv[2:]
    if args[:1] == ["exec"] and len(args) >= 2:
        path = os.path.normpath(args[1])
        child = [python, *GUARD_FLAGS, str(GUARD_FILE), "direnv-child", python]
        if os.path.isdir(path):
            if len(args) >= 3:
                args = ["exec", args[1], *child, *args[2:]]
        elif os.path.exists(path):
            args = ["exec", os.path.dirname(path) or ".", *child, path, *args[2:]]
    try:
        os.execv(real, [real, *args])
    except OSError as error:
        print(f"direnv: cannot run {real}: {error}", file=sys.stderr)
        return 126
    return 0  # not reached


def direnv_child_main(argv: list[str]) -> int:
    """`direnv-child PYTHON COMMAND [ARGS...]`: what the lane's direnv shim has `direnv exec` run, in the environment
    the .envrc built. It puts the lane's shims first on PATH and its pre-push hook back (lane_exec_env, with the
    lane's PYTHON), then execs COMMAND found on that PATH, as direnv would have."""
    if len(argv) < 2:
        print("usage: lane_authority.py direnv-child PYTHON COMMAND [ARGS...]", file=sys.stderr)
        return 2
    python, command = argv[0], argv[1:]
    # The .envrc's exported bash functions named like a shim (`export -f gh`: BASH_FUNC_gh%%, or BASH_FUNC_gh() from
    # an older bash) would come before PATH in a bash the command starts: dropped.
    exported = {f"BASH_FUNC_{name}{suffix}" for name in SHIM_NAMES for suffix in ("%%", "()")}
    env = {key: value for key, value in os.environ.items() if key not in exported}
    env.update(lane_exec_env(env, python=python))
    try:
        os.execvpe(command[0], command, env)
    except OSError as error:
        print(f"direnv: {command[0]}: {error.strerror or error}", file=sys.stderr)
        return 126 if isinstance(error, PermissionError) else 127
    return 0  # not reached


def exec_check(name: str, real: str, args: list[str], allowed: set[str],
               scope: tuple[str, ...] | None = None) -> Refusal | None:
    """The exec-time guard's refusal of one shimmed argv for a lane holding `allowed` (where `scope` lets it)."""
    try:
        # git: the real git the shim found; any other name: the guard resolves its own outside the shims.
        guard = Guard(os.getcwd(), dict(os.environ), allowed=allowed, git_program=real if name == "git" else None,
                      scope=scope)
        if name == "git":
            return guard.exec_git(args)
        if name == "gh":
            guard.gh_program = real
            return guard.exec_gh(args)
        if name == "glab":
            guard.glab_program = real
            return guard.exec_glab(args)
        return guard.kube(name, args, {})
    except (Uncheckable, NoRealGit) as error:  # fail closed, as the text guard does
        return Refusal(None, error.what)
    except Exception:  # noqa: BLE001 - fail closed
        return Refusal(None, "an internal error of the exec-time guard")


def exec_main(argv: list[str]) -> int:
    """`exec NAME REAL [ARGS...]`, run by a lane shim: check the real argv, then exec REAL (exit 1 refused). A
    shim is on PATH only inside a lane, so this always checks (exec_lane). A command no capability is needed for
    runs without looking up the lane (no multiplexer call); otherwise the lane's own capabilities decide."""
    if len(argv) < 2 or argv[0] not in SHIMMED:
        print(f"usage: lane_authority.py exec {'|'.join(SHIMMED)} REAL [ARGS...]", file=sys.stderr)
        return 2
    name, real, args = argv[0], argv[1], argv[2:]
    refusal = exec_check(name, real, args, set())
    if refusal:
        lane, allowed = exec_lane(dict(os.environ))
        if allowed:  # where they hold: a delegated grant's scope (lanes.Capabilities)
            refusal = exec_check(name, real, args, allowed, getattr(allowed, "scope", None))
        if refusal and (message := explain(lane, allowed, refusal, layer=EXEC_LAYER)):
            print(f"{name}: {message}", file=sys.stderr)
            return 1
    try:
        os.execv(real, [real, *args])
    except OSError as error:
        print(f"{name}: cannot run {real}: {error}", file=sys.stderr)
        return 126
    return 0  # not reached


def pre_push_main(argv: list[str]) -> int:
    """`pre-push REMOTE URL`, the lane's config-based pre-push hook: git's ref updates on stdin. The hook is set
    only inside a lane, so this always checks (exec_lane, looked up only when a push needs a capability)."""
    updates = []
    for line in sys.stdin.read().splitlines():
        parts = line.split()
        if len(parts) == 4:
            updates.append((parts[0], parts[1], parts[2], parts[3]))
    if len(argv) < 1:
        return 0

    def check(allowed: set[str], scope: tuple[str, ...] | None = None) -> Refusal | None:
        try:
            return Guard(os.getcwd(), dict(os.environ), allowed=allowed, scope=scope).pre_push(
                os.getcwd(), argv[0], updates, argv[1] if len(argv) > 1 else None)
        except NoRealGit as error:  # fail closed
            return Refusal(None, error.what)
        except Exception:  # noqa: BLE001 - fail closed
            return Refusal(None, "an internal error of the lane's pre-push check")

    refusal = check(set())
    if refusal:
        lane, allowed = exec_lane(dict(os.environ))
        scope = getattr(allowed, "scope", None)  # where they hold: a delegated grant's (lanes.Capabilities)
        if allowed:
            # A refusal no capability satisfies (no real git, an internal error) stands, as in exec_main; a lane with
            # every push capability skips the check unless a delegated grant narrows where they hold.
            if refusal.capability is not None:
                refusal = None if set(PUSH_CAPABILITIES) <= allowed and scope is None else check(allowed, scope)
        if refusal and (message := explain(lane, allowed, refusal, layer=EXEC_LAYER)):
            print(f"pre-push: {message}", file=sys.stderr)
            return 1
    return 0


LANE_ENV_FAILED = ("lane-env: cannot set up the lane's exec-time guard ({error}), so the lane's harness must not "
                   "start (fail closed): rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install "
                   "from the Loomatic checkout on this machine (mux component), then start the lane again")


def lane_env_main() -> int:
    """`lane-env`: export lines of lane_exec_env for a lane's shell (Herdr lane start); nothing outside a lane.
    Inside a lane, a guard that cannot be set up here (lane_exec_setup) or an error computing it prints
    LANE_ENV_FAILED on stderr, nothing on stdout, and exits 1: the pane's start line then refuses to start the
    harness (backend_herdr.lane_env_line)."""
    environ = dict(os.environ)
    if not lane_start_env(environ):
        return 0
    try:
        exports = lane_exec_setup(environ)
    except Exception as error:  # noqa: BLE001 - fail closed: the lane never starts without its exec-time guard
        print(LANE_ENV_FAILED.format(error=error), file=sys.stderr)
        return 1
    for key, value in exports.items():
        print(f"export {key}={shlex.quote(value)}")
    return 0


def find_key(value: object, names: set[str]) -> str | None:
    """The first string under a key whose lowercased name is in names, searched depth first."""
    if isinstance(value, dict):
        for key, item in value.items():
            if isinstance(key, str) and key.lower() in names and isinstance(item, str):
                return item
        for item in value.values():
            found = find_key(item, names)
            if found is not None:
                return found
    elif isinstance(value, list):
        for item in value:
            found = find_key(item, names)
            if found is not None:
                return found
    return None


def hook_command(harness: str, payload: object) -> tuple[str | None, str | None]:
    """(command, cwd) of one hook payload as `harness` sends it; command None when the payload names none."""
    if harness in ("claude", "codex"):
        tool_input = payload.get("tool_input") if isinstance(payload, dict) else None
        command = tool_input.get("command") if isinstance(tool_input, dict) else None
        if isinstance(command, list):
            command = " ".join(str(part) for part in command)
        cwd = payload.get("cwd") if isinstance(payload, dict) and isinstance(payload.get("cwd"), str) else None
        return (command if isinstance(command, str) else None), cwd
    if harness == "agy":
        command = find_key(payload, {"commandline", "command_line", "command", "cmd"})
        cwd = find_key(payload, {"cwd", "workingdirectory", "working_directory"})
        if cwd is None and isinstance(payload, dict) and isinstance(payload.get("workspacePaths"), list):
            first = payload["workspacePaths"][:1]
            cwd = first[0] if first and isinstance(first[0], str) else None
        return command or None, cwd
    if harness == "pi":
        command = payload.get("command") if isinstance(payload, dict) else None
        cwd = payload.get("cwd") if isinstance(payload, dict) else None
        return (command if isinstance(command, str) else None), (cwd if isinstance(cwd, str) else None)
    return None, None


def checked_reason(harness: str, lane: bool) -> str | None:
    """The hook adapter's decision on the payload on stdin. Inside a lane it fails closed (principle 6): a payload
    it cannot read or that names no command (the hooks run on the shell tool alone, so a harness that renamed its
    field would otherwise pass every command), an error while checking it, or a check past GUARD_DEADLINE_S (a
    timer, so a hung git or multiplexer call cannot outlast the hook's own timeout) is refused with
    guard_failure_reason. Outside a lane (a coordinator) each of these allows, as before: a guard bug never blocks
    a root session."""
    timed_out = False

    def expire(signum: int, frame: object) -> None:
        nonlocal timed_out
        timed_out = True
        raise GuardDeadline(f"the guard did not finish within {GUARD_DEADLINE_S} s")

    timer = lane and hasattr(signal, "setitimer")
    previous = signal.signal(signal.SIGALRM, expire) if timer else None
    if timer:
        signal.setitimer(signal.ITIMER_REAL, GUARD_DEADLINE_S)
    try:
        try:
            payload = json.load(sys.stdin)
        except (json.JSONDecodeError, UnicodeDecodeError):
            if lane:
                return guard_failure_reason("it could not read the hook's payload")
            payload = {}
        command, cwd = hook_command(harness, payload)
        if command is None:  # the hooks run only on the shell tool: a payload naming no command is unreadable
            return guard_failure_reason("it found no command in the hook's payload") if lane else None
        reason = refusal_reason(command, cwd, harness=harness)
    except (GuardDeadline, Exception):  # noqa: BLE001 - fail closed in a lane; a guard bug never blocks a coordinator
        reason = guard_failure_reason("it failed while checking this command") if lane else None
    finally:
        if timer:
            signal.setitimer(signal.ITIMER_REAL, 0)
            signal.signal(signal.SIGALRM, signal.SIG_DFL if previous is None else previous)
    if timed_out:  # whatever the check did with the timer's exception, it never finished
        return guard_failure_reason(f"it did not finish within {GUARD_DEADLINE_S} s")
    return reason


def main() -> int:
    harness = sys.argv[1] if len(sys.argv) > 1 else "claude"
    if harness == "exec":
        return exec_main(sys.argv[2:])
    if harness == "pre-push":
        return pre_push_main(sys.argv[2:])
    if harness == "lane-env":
        return lane_env_main()
    if harness == "direnv":
        return direnv_main(sys.argv[2:])
    if harness == "direnv-child":
        return direnv_child_main(sys.argv[2:])
    if harness == "check":
        reason = refusal_reason(" ".join(sys.argv[2:]), os.getcwd())
        if reason:
            print(reason)
            return 1
        return 0
    reason = checked_reason(harness, in_lane(dict(os.environ)))
    answer = hook_answer(harness, reason)
    if sys.argv[2:3] == [GUARD_FRAMED]:  # the token ends the one line the decision is printed in, nothing apart
        print(f"{answer or ''}{GUARD_DECIDED}")
    elif answer is not None:
        print(answer)
    return 0


def hook_answer(harness: str, reason: str | None) -> str | None:
    """What adapter `harness` prints for `reason` (None: allowed): Claude Code and Codex a deny decision or nothing,
    Antigravity always a decision (`deny` or `ask`), Pi {block, reason}."""
    if harness in ("claude", "codex"):
        return json.dumps({"hookSpecificOutput": {"hookEventName": "PreToolUse", "permissionDecision": "deny",
                                                  "permissionDecisionReason": reason}}) if reason else None
    if harness == "agy":
        return json.dumps({"decision": "deny", "reason": reason} if reason else {"decision": "ask"})
    if harness == "pi":
        return json.dumps({"block": bool(reason), "reason": reason or ""})
    return None
