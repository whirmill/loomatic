"""The command line: the parser, then each subcommand's own modules, imported when it is dispatched.

`--help`, `help` and each plain command load only what they run. send and wait run in
sending.py, which imports everything a wait and its stop handler use before any loop or handler starts.
Imports stay at dispatch, here, never inside a wait or watch loop or a signal handler (a long-lived process
must not load a module after a sync swapped the files).
"""
from __future__ import annotations

import argparse
import json
import math
import re
import sys
from pathlib import Path

from . import ctx
from .config import ACCESS, ROLES, CHECKPOINT_KINDS, CLOSE_WAIT_MIN, PRUNE_DAYS, RESULT_LINES
from .errors import LaneError, LoginFailed, StartupQuota
from .texts import COMMAND_HELP, TOPICS, USAGE, tool_words

# The commands that act for the caller rather than on one lane's record (a new lane, the caller's own pane, every
# lane and coordinator at once): with no backend chosen (ctx.LAUNCHER_BACKEND None) they exit 2 before doing
# anything. Every other command works from its lane's record, and stops the same way where it needs more.
NEEDS_LAUNCHER_BACKEND = ("start", "reroute", "whoami")
# The remote protocol number a retired `lane remote` answers with: above the last one (6), so a coordinator that still
# speaks it names its own machine as the one to sync.
RETIRED_PROTOCOL = 7
# The ops of that protocol (the last one, 6), none of them pause, resume or status (`lane remote`, pausing.py).
RETIRED_REMOTE_OPS = frozenset({"version", "preflight", "stat", "result", "watch", "heavy", "origin", "fresh",
                                "checkpoints", "record", "release", "close-mirror", "read", "seen", "dir", "put",
                                "worktree", "job", "poll", "lanes", "status-batch", "session"})
# Removed in #138, refused for one release with a pointer to what replaces them (not parser commands: `--help` omits them).
REMOVED_COMMANDS = {"inventory": "prune --dry-run", "suspend": "start --resume SESSION",
                    "resume": "start --resume SESSION", "ack": "result LANE"}


def retired_remote(rest: list[str]) -> bool:
    """Whether `remote <rest>` is a call of the retired remote protocol: every one named `--protocol` and one of its
    own ops (RETIRED_REMOTE_OPS: never pause, resume or status). Anything else is `remote pause|resume|status`
    (pausing.py), whose parser answers a wrong one with its usage."""
    return "--protocol" in rest or (bool(rest) and rest[0] in RETIRED_REMOTE_OPS)


class CommandParsers:
    """Adds each subcommand with its own text (COMMAND_HELP) as the epilog of its --help."""

    def __init__(self, subparsers: argparse._SubParsersAction) -> None:
        self.subparsers = subparsers

    def add_parser(self, name: str, **options: object) -> argparse.ArgumentParser:
        text = TOPICS["checkpoints"] if name == "checkpoint" else COMMAND_HELP.get(name)
        text = None if text is None else tool_words(text)
        return self.subparsers.add_parser(name, epilog=text, formatter_class=argparse.RawDescriptionHelpFormatter,
                                          **options)


def show_help(topic: str | None) -> int:
    """`lane help [topic]`: one shared topic, or every command's and topic's text (`all`)."""
    if topic == "all":
        print(tool_words(USAGE).strip())
        for title, text in [*((f"{ctx.TOOL} {name}", text) for name, text in COMMAND_HELP.items()), *TOPICS.items()]:
            print(f"\n== {title}\n\n{tool_words(text)}")
    elif topic:
        print(tool_words(TOPICS[topic]))
    else:
        print(f"{ctx.TOOL} help <topic>: {', '.join(TOPICS)}, all. A command's rules: {ctx.TOOL} <command> --help.")
    return 0


def build_parser() -> argparse.ArgumentParser:
    usage = tool_words(USAGE)
    parser = argparse.ArgumentParser(prog=ctx.TOOL, description=usage.split("\n\n")[0],
                                     epilog=usage.split("\n\n", 1)[1], formatter_class=argparse.RawDescriptionHelpFormatter)
    subparsers = parser.add_subparsers(dest="command", required=True, metavar="<command>")
    commands = CommandParsers(subparsers)
    begin = commands.add_parser("start", help="start a lane's root in its own tab")
    begin.add_argument("name", help="lane name: its branch slug, lowercase kebab, at most 32 characters")
    begin.add_argument("--kind", choices=sorted(ACCESS), help="the harness (required without --role)")
    begin.add_argument("--role", choices=ROLES,
                       help="take --kind, --model and --effort from this role's route in the routing table "
                            "(${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml); explicit --model/--effort win and "
                            "pin it, an explicit --kind must be the role's (coordinator without a route: explicit "
                            "--kind, --model and --effort, all three); it walks the role's route chain, skipping an "
                            "entry on a failed login check or a quota marker, always printed (FALLBACK:)")
    switch = begin.add_mutually_exclusive_group()
    switch.add_argument("--route", type=int, metavar="N",
                        help="with --role: start entry N of the role's route chain as it is (no walk)")
    switch.add_argument("--no-fallback", action="store_true",
                        help="with --role: start entry 1 only, never walk the chain (a failed entry 1 stops the "
                             "start)")
    # Retired (#221): refused naming --route (routing.plan).
    switch.add_argument("--fallback", action="store_true", help=argparse.SUPPRESS)
    begin.add_argument("--cwd", required=True, help="the lane's worktree")
    begin.add_argument("--model", help="model to pass to the CLI (Pi: also needed for the login check)")
    begin.add_argument("--effort", help="reasoning effort (Codex model_reasoning_effort, Claude and agy --effort, Pi --thinking)")
    begin.add_argument("--workspace", help="a workspace's (Rex: session's) ID or unique label, recorded as its ID; "
                                           "an unknown one is refused. Default: your own pane's workspace (with "
                                           "--machine: the workspace there labeled like yours, created without "
                                           "focus when missing)")
    begin.add_argument("--machine", help={"rex": "a Rex host (rex hosts): start the lane on its Rex server",
                                          None: "a Rex host (rex hosts) on Rex, a saved Herdr machine (herdr "
                                                "machine list) on Herdr: start the lane there"}.get(
                           ctx.LAUNCHER_BACKEND, "a saved Herdr machine (herdr machine list): start the lane there")
                       + "; --cwd is a path on that machine")
    begin.add_argument("--force", action="store_true",
                       help="start even when the target machine's lanes reach its lane cap (lane-heavy's lane budget; "
                            "recorded in the lane history); never lifts a taken name or worktree")
    begin.add_argument("--wt-branch", metavar="BRANCH",
                       help="--cwd is the repository: start in BRANCH's Worktrunk worktree there, created when "
                            "missing (wt switch [--create] --no-cd --no-hooks, on the lane's machine), tracking "
                            "origin/BRANCH when only origin has it")
    begin.add_argument("--base", metavar="REF", help="with --wt-branch: base of a new branch (default: wt's, "
                                                     "the default branch); refused when origin has the branch")
    begin.add_argument("--resume", metavar="SESSION",
                       help="resume this harness session instead of a new one (claude --resume, pi --session, "
                            "codex resume, agy --conversation); the other flags come from this start")
    begin.add_argument("--share-cwd", action="store_true",
                       help="with --wt-branch: allow another live lane in that worktree (read-only lanes; one "
                            "writer per worktree), else refused; without it a shared cwd only warns")
    end = commands.add_parser("close", help="close accepted lanes")
    end.add_argument("names", nargs="+")
    end.add_argument("--wait", action="store_true",
                     help="wait for a working lane to stop (an unknown one to reach idle, done or blocked), "
                          "then close it")
    end.add_argument("--force", action="store_true",
                     help="close a working or unknown lane too, stopping its harness (with --cascade, its "
                          "lanes too; with --wait, once the wait times out); history records it as forced")
    end.add_argument("--timeout-min", type=float, default=CLOSE_WAIT_MIN,
                     help=f"bound for --wait (default {CLOSE_WAIT_MIN})")
    end.add_argument("--cascade", action="store_true",
                     help="a coordinator lane: close its own lanes first (else refused while it has any), then it; "
                          "one that does not close leaves it open")
    again = commands.add_parser("reroute", help="restart a lane that failed on its quota on its role's next route, "
                                                "keeping its worktree, and resend its brief")
    again.add_argument("lane")
    again.add_argument("--route", type=int, metavar="N",
                       help="start entry N of its role's chain as it is (default: walk on from the entry after the "
                            "failed one)")
    again.add_argument("--reason", metavar="TEXT",
                       help="why, when its last outcome is no recorded quota or credit failure (else refused)")
    listing = commands.add_parser("status", help="list your lanes and what needs you")
    listing.add_argument("--all", action="store_true",
                         help="every recorded lane, not only yours (and your workspace's orphans)")
    listing.add_argument("--json", action="store_true", help="print the rows as JSON")
    commands.add_parser("whoami", help="print your own pane")
    reader = commands.add_parser("read", help="print the lane's recent screen, read on the lane's machine")
    reader.add_argument("lane", help="lane name (or pane ID)")
    reader.add_argument("--lines", type=int, metavar="N", help="last N lines (default: the lane's multiplexer's)")
    shown = commands.add_parser("result", help="print the lane's result file, read on the lane's machine")
    shown.add_argument("lane")
    shown.add_argument("--file", type=Path, metavar="PATH", help="another file there (default: the recorded one)")
    shown.add_argument("--lines", type=int, default=RESULT_LINES, metavar="N",
                       help=f"last N lines (default {RESULT_LINES})")
    past = commands.add_parser("history", help="print what you were told about a lane: its event log")
    past.add_argument("lane")
    past.add_argument("--all", action="store_true", help="every lane of that name, not only since its last start")
    past.add_argument("--json", action="store_true", help="print the raw events")
    past.add_argument("--lines", type=int, default=50, metavar="N", help="last N events (default 50)")
    copier = commands.add_parser("put", help="copy a local file into the lane's directory on its machine")
    copier.add_argument("lane")
    copier.add_argument("source", type=Path, help="a file on this machine")
    copier.add_argument("--name", help="file name there (default: the source's)")
    briefer = commands.add_parser("brief", help="write the lane's assignment: your task plus the standing lane rules")
    briefer.add_argument("lane")
    briefer.add_argument("--task", type=Path, required=True, metavar="FILE",
                         help="your text, with sections headed Objective and Acceptance (a path on this machine)")
    role = briefer.add_mutually_exclusive_group(required=True)
    role.add_argument("--writes", action="append", metavar="WHAT",
                      help="a path, app or system the lane may change (repeatable)")
    role.add_argument("--read-only", action="store_true", help="the lane changes nothing but its result file")
    briefer.add_argument("--branch", help="default: the --wt-branch of start, else the local cwd's branch")
    briefer.add_argument("--skill", action="append", metavar="NAME", help="a skill to load (repeatable)")
    briefer.add_argument("--check", action="append", metavar="COMMAND", help="a check to run (repeatable)")
    briefer.add_argument("--service", action="append", metavar="RULE",
                         help="a shared or rate-limited service and how this lane may use it (repeatable)")
    briefer.add_argument("--forge", metavar="TEXT", help="the Git and forge authority it carries")
    briefer.add_argument("--result", type=Path, metavar="PATH",
                         help="absolute result path on the lane's machine (default: a new one in its directory)")
    watcher = commands.add_parser("watch", help="wait on several lanes: the first fresh result, checkpoint, "
                                                "blocked lane or gone pane of any of them")
    watcher.add_argument("lanes", nargs="+")
    watcher.add_argument("--timeout-min", type=float, default=60, help="bound (default 60)")
    watcher.add_argument("--coalesce-s", type=float, metavar="N",
                         help="batch window: summary checkpoints are held up to N s (a finite number >= 0) and "
                              "reported together in one wake; any other event wakes at once "
                              "(default LANE_WATCH_COALESCE_S, else 30 over two or more lanes, 1 over one; "
                              "0 disables)")
    watch_mode = watcher.add_mutually_exclusive_group()
    watch_mode.add_argument("--foreground", action="store_true", help="wait here (implied in Claude Code)")
    watch_mode.add_argument("--thread", help="Codex thread to wake (default CODEX_THREAD_ID)")
    mark = commands.add_parser("checkpoint", help="from a lane's own pane: record a checkpoint that wakes its "
                                                  "coordinator's armed wait without settling it")
    mark.add_argument("text", nargs="?", help="what the coordinator should know or decide (or --file)")
    mark.add_argument("--file", type=Path, metavar="PATH", dest="text_file", help="take the text from this file")
    mark.add_argument("--kind", choices=CHECKPOINT_KINDS, default=CHECKPOINT_KINDS[0],
                      help="summary (default: news a watch may batch), question (the coordinator must decide; you go on) or "
                           "alert (something broke or is at risk): a question or an alert wakes every watch at once")
    pruner = commands.add_parser("prune", help="remove this machine's released lane directories (with release "
                                               "evidence, nothing newer than --days)")
    pruner.add_argument("--days", type=float, default=PRUNE_DAYS, metavar="N",
                        help=f"keep a directory with a file newer than N days (default {PRUNE_DAYS:g})")
    pruner.add_argument("--dry-run", action="store_true", help="only list what it would remove and why")
    pruner.add_argument("--json", action="store_true", help="print the rows as JSON")
    routes = commands.add_parser("route", help="show each role's route chain: billing, quota markers, eligibility "
                                               "and the entry a start would take now (read-only)")
    routes.add_argument("role", nargs="?", choices=ROLES, help="one role (default: every role in the table)")
    routes.add_argument("--json", action="store_true", help="print the chains as JSON")
    quotas = commands.add_parser("quota", help="list the quota markers that make start --role skip a route; "
                                               "mark or clear one")
    quotas.add_argument("action", nargs="?", choices=("list", "mark", "clear"), help="default: list (read-only)")
    quotas.add_argument("target", nargs="?", metavar="ROLE|KEY",
                        help="a role (its primary route in the routing table) or a key <kind>[/<model>]; "
                             "clear without one clears every marker")
    quotas.add_argument("--hours", type=float, metavar="N",
                        help="mark: how long, up to 840 (35 days; default LANE_QUOTA_HOURS, 5)")
    quotas.add_argument("--until", metavar="TIME", help="mark: until this ISO time (local without an offset)")
    quotas.add_argument("--until-cleared", action="store_true", help="mark: until quota clear lifts it")
    quotas.add_argument("--json", action="store_true", help="list: print the markers as JSON")
    topic = commands.add_parser("help", help="what several commands share, by topic")
    topic.add_argument("topic", nargs="?", choices=[*TOPICS, "all"])
    # Internal: a command another machine forwards here (forwarding.py, forwarded.py), its envelope on stdin.
    inner = commands.add_parser("forwarded")
    inner.add_argument("--interface", type=int, required=True)
    # `remote pause|resume|status` (pausing.py, its own parser). Any other `remote` call is the retired (#220) remote
    # protocol of mirrored lanes: a coordinator that still speaks it is told to sync (retired_remote).
    remote = commands.add_parser("remote", help="pause or resume new remote lanes on this machine (a cutover)")
    remote.add_argument("rest", nargs=argparse.REMAINDER, metavar="pause [REASON] | resume | status [--json]")
    for name in ("send", "wait"):
        command = commands.add_parser(name, help="submit a prompt or reply, then wait" if name == "send"
                                      else "wait for a lane to settle or to finish its result file")
        command.add_argument("lane", help="lane name (or pane ID)")
        if name == "send":
            command.add_argument("text", nargs="?", help="prompt or reply to submit (or --file)")
            command.add_argument("--file", type=Path, metavar="PATH", dest="text_file",
                                 help="submit this file's text instead (a path on this machine): no shell quoting")
            command.add_argument("--brief", action="store_true",
                                 help=f"submit the kickoff prompt of the brief `{ctx.TOOL} brief` wrote and wait on "
                                      "its result file")
            command.add_argument("--no-wait", action="store_true",
                                 help="submit only: arm no wait and leave an armed wait running")
            command.add_argument("--new-result", action="store_true",
                                 help="allocate a new result file in the lane's directory on its machine, name it "
                                      "in the prompt and wait on it (excludes --until-file)")
        command.add_argument("--timeout-min", type=float, default=60, help="bound for the wait (default 60)")
        command.add_argument("--until-file", type=Path, metavar="PATH",
                             help="absolute path: end only at a final RESULT: line in PATH, at blocked or at the timeout"
                                  + (" (default: the --until-file of the wait this send replaces)" if name == "send" else ""))
        command.add_argument("--close-on-done", action="store_true",
                             help="with --until-file: close the lane after RESULT: done once it is idle, never after BLOCKED")
        mode = command.add_mutually_exclusive_group()
        mode.add_argument("--foreground", action="store_true",
                          help="wait here and print the outcome (Pi; implied in Claude Code)")
        mode.add_argument("--thread", help="Codex thread to wake (default CODEX_THREAD_ID)")
        command.add_argument("--no-detach", action="store_true", help=argparse.SUPPRESS)
    return parser


def plain_command(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int | None:
    """Every command but send and wait: its exit code; None for those two. Each command imports its modules
    here, as it is dispatched (a module's own imports then load at its import, before the command runs)."""
    try:
        if ctx.LAUNCHER_BACKEND is None and args.command in NEEDS_LAUNCHER_BACKEND:
            from .backend import no_choice
            raise LaneError(no_choice(), 2)
        if args.command == "start":
            return start_main(args, parser)
        if args.command == "reroute":
            from .rerouting import reroute
            return reroute(args, parser)
        if args.command == "forwarded":
            from .forwarded import forwarded_main
            return forwarded_main(args.interface, run_argv)
        if args.command == "remote":
            if not retired_remote(args.rest):
                from .pausing import remote_main
                return remote_main(args.rest)
            # A mirrored lane's coordinator (protocol 6): its next protocol is forwarding, which it does not speak.
            print(json.dumps({"error": "protocol", "protocol": RETIRED_PROTOCOL}), flush=True)
            return 0
        if args.command in ("read", "result", "put", "brief") and ctx.FORWARDED is None:
            from .forwarding import checked_lane
            if (record := checked_lane(args.lane)) is not None:  # a lane on another machine: forwarded at entry
                return forward_lane_command(args, parser, record)
        if args.command == "close":
            from .closing import close
            if args.timeout_min <= 0:
                parser.error("--timeout-min must be positive")
            return close(args)
        if args.command == "status":
            from .reporting import status
            return status(args)
        if args.command == "prune":
            if not math.isfinite(args.days) or args.days < 0:
                parser.error("--days must be a finite number, not negative")
            from .pruning import prune_main
            return prune_main(args)
        if args.command == "quota":
            from .quota import quota_main
            return quota_main(args)
        if args.command == "route":
            from .routing import route_main
            return route_main(args)
        if args.command == "read":
            if args.lines is not None and args.lines <= 0:
                parser.error("--lines must be positive")
            from .assignment import read_lane
            return read_lane(args.lane, args.lines)
        if args.command == "result":
            if args.lines <= 0:
                parser.error("--lines must be positive")
            from .results import show_result
            return show_result(args.lane, args.file, args.lines)
        if args.command == "put":
            from .assignment import put
            return put(args.lane, args.source, args.name)
        if args.command == "history":
            if args.lines <= 0:
                parser.error("--lines must be positive")
            from .reporting import history
            return history(args.lane, args.all, args.json, args.lines)
        if args.command == "brief":
            if args.result and not args.result.is_absolute():
                parser.error("--result must be an absolute path on the lane's machine")
            from .assignment import brief
            return brief(args)
        if args.command == "watch":
            from .watching import watch_main
            return watch_main(args, parser)
        if args.command == "checkpoint":
            if (args.text is None) == (args.text_file is None):
                parser.error("checkpoint takes the text or --file PATH, exactly one of them")
            text = args.text
            if args.text_file is not None:
                try:
                    text = args.text_file.expanduser().read_text(encoding="utf-8-sig").rstrip()
                except (OSError, UnicodeDecodeError) as error:
                    parser.error(f"--file {args.text_file}: {error}")
            if not text.strip():
                parser.error("the checkpoint text is empty")
            from .checkpoints import checkpoint
            return checkpoint(text.strip(), args.kind)
        if args.command == "whoami":
            from .api import own_pane
            pane = own_pane()
            print(json.dumps({key: pane.get(key) for key in ("pane_id", "tab_id", "workspace_id", "label")}))
            return 0
    except LaneError as error:
        print(f"{ctx.TOOL} {args.command}: {error}", file=sys.stderr)
        if ctx.FORWARD_RESULT is not None and isinstance(error, LoginFailed):
            ctx.FORWARD_RESULT["login_failed"] = True  # the coordinator may walk on to the chain's next entry
        if ctx.FORWARD_RESULT is not None and isinstance(error, StartupQuota):
            ctx.FORWARD_RESULT["startup_quota"] = error.reason  # rolled back here: the walk may go on there
        return error.code
    return None


def start_main(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """`start` (and the start `reroute` runs, rerouting.py): the remote pause, who may start lanes and how deep, the
    name and flags, the route plan, then the start here or forwarded to --machine."""
    from .forwarded import forwarded, forwarded_route
    if args.machine or forwarded() is not None:
        # A remote start while this machine's remote pause holds (pausing.py): refused here, before any SSH
        # (start --machine), or there, before any login, worktree or pane (a start forwarded here).
        from .pausing import start_refusal
        envelope = forwarded()
        if reason := start_refusal(envelope.machine if envelope is not None else None):
            raise LaneError(reason)
    from .api import start_role
    # Only the root and coordinator lanes start lanes (their record's role), then the one depth check
    # (LANE_MAX_DEPTH), before anything is created. Every other command works from any lane.
    start_role()
    if (envelope := forwarded()) is not None:
        if args.machine:  # one hop: a start forwarded here runs here, never forwarded on
            raise LaneError(f"a start forwarded from {envelope.machine} runs on this machine: --machine "
                            f"{args.machine} is refused here; nothing was started")
        # A start forwarded here: the route and role label the coordinator resolved (never resolved here)
        # and the parent lane it runs for (ctx.SUB), before the depth check, which applies here too.
        forwarded_route(args, envelope)
    from .starting import depth_refusal
    if reason := depth_refusal(args.name, getattr(args, "role", None)):
        raise LaneError(reason)
    from .processes import async_list
    from .routing import plan as route_plan
    from .sessions import valid_session
    from .starting import start
    if async_list():
        print(f"{ctx.TOOL} start: warning: this runs as `... &` inside a compound shell command. start "
              f"arms no wait: once {args.name} is up, send its prompt with {ctx.TOOL} send as its own "
              "command (Claude Code: one run_in_background command per lane), never `... &`.",
              file=sys.stderr, flush=True)
    if not re.fullmatch(r"[a-z][a-z0-9_-]{0,31}", args.name):
        parser.error("the name must match [a-z][a-z0-9_-]{0,31}")
    if args.kind is None and args.role is None:
        parser.error("--kind or --role is required")
    # Before anything is checked or created; start takes its route (an entry of the role's chain) and
    # prints it once.
    args.route_plan = None if forwarded() is not None else route_plan(args)
    if args.resume is not None and not valid_session(args.resume):
        parser.error("--resume takes one session ID (or Pi session path): letters, digits and ._:@+=/~-, "
                     "not starting with -")
    if args.machine:  # forwarded at entry: the lane runs there (forwarding.py)
        from .starting import forward_start
        return forward_start(args)
    return start(args)


def send_or_wait(args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
    """send and wait (sending.py): a refusal before anything is armed (a forwarded lane's machine unreachable, its
    `lane` missing or of another interface, a name both here and forwarded, no backend chosen) is told and exits 1,
    as a forwarded wait that fails does, never a traceback. Never the error's own code: a wait's exit codes have
    meanings of their own (2: not armed over an unacknowledged result, 4: a checkpoint)."""
    from .sending import send_or_wait as run
    try:
        return run(args, parser)
    except LaneError as error:
        print(f"{ctx.TOOL} {args.command} {args.lane}: {error}", file=sys.stderr, flush=True)
        return 1


def run_argv(argv: list[str]) -> int:
    """A command forwarded here (forwarded.py): parsed and run as `lane <argv>`, its exit code."""
    parser = build_parser()
    try:
        args = parser.parse_args(argv)
        code = plain_command(args, parser)
        if code is None:
            code = send_or_wait(args, parser)
    except SystemExit as stop:
        code = stop.code if isinstance(stop.code, int) else 1
    sys.stdout.flush()
    return code


def forward_lane_command(args: argparse.Namespace, parser: argparse.ArgumentParser, record: dict) -> int:
    """read, result, put or brief of a lane another machine runs: the same checks as here, then forwarded."""
    from .forwarding import brief, put, read, result
    if args.command == "read":
        if args.lines is not None and args.lines <= 0:
            parser.error("--lines must be positive")
        return read(args.lane, record, args.lines)
    if args.command == "result":
        if args.lines <= 0:
            parser.error("--lines must be positive")
        return result(args.lane, record, args.file, args.lines)
    if args.command == "put":
        return put(args.lane, record, args.source, args.name)
    if args.result and not args.result.is_absolute():
        parser.error("--result must be an absolute path on the lane's machine")
    return brief(args, record)


def main() -> int:
    parser = build_parser()
    argv = sys.argv[1:]
    if argv[:1] and argv[0] in REMOVED_COMMANDS:
        print(f"{ctx.TOOL} {argv[0]}: removed in #138; use `{ctx.TOOL} {REMOVED_COMMANDS[argv[0]]}`.", file=sys.stderr)
        return 2
    if argv[:1] == ["allow"]:
        print(f"{ctx.TOOL} allow: retired with the lane authority guard (#167): lanes hold no capabilities.",
              file=sys.stderr)
        return 2
    args = parser.parse_args(argv)
    if args.command == "help":
        return show_help(args.topic)
    code = plain_command(args, parser)
    if code is not None:
        return code
    return send_or_wait(args, parser)
