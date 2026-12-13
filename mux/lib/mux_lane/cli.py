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
from .config import ACCESS, CAPABILITIES, RESERVED_NAMES, ROLES, VENDORS, CHECKPOINT_KINDS, CHECKPOINT_PATTERN, CLOSE_WAIT_MIN, LANE_NAME, PRUNE_DAYS, RESULT_LINES
from .errors import LaneError
from .texts import COMMAND_HELP, TOPICS, USAGE, tool_words

# The commands that act for the caller rather than on one lane's record (a new lane, the caller's own pane, every
# lane and coordinator at once): with no backend chosen (ctx.LAUNCHER_BACKEND None) they exit 2 before doing
# anything. Every other command works from its lane's record, and stops the same way where it needs more.
NEEDS_LAUNCHER_BACKEND = ("start", "suspend", "resume", "whoami")
TAKE_OVER_HELP = ("make your pane this lane's coordinator first (another live coordinator's lane, which the "
                  "lane_ownership guard warns about or refuses: lane help ownership)")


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
                            "--kind, --model and --effort, all three); its declared fallback only on a failed "
                            "login check or a quota marker, always printed (FALLBACK:); test-author: the first of "
                            "its candidates of another vendor than the implementer's, printed (VENDORS:)")
    implementer = begin.add_mutually_exclusive_group()
    implementer.add_argument("--implementer", metavar="LANE",
                             help="with --role test-author: the implementer lane whose start record (else its last "
                                  "start event here) gives the vendor the test author must differ from")
    implementer.add_argument("--implementer-role", metavar="ROLE",
                             help="with --role test-author: the implementer's role, whose route in the routing "
                                  "table gives the vendor (test-first: before the implementer lane exists)")
    implementer.add_argument("--implementer-vendor", choices=VENDORS,
                             help="with --role test-author: the implementer's vendor, without a lane record (a "
                                  "coordinator's direct fix: its own vendor)")
    begin.add_argument("--same-vendor-approved", action="store_true",
                       help="with --role test-author: the owner approved a test author of the implementer's vendor "
                            "(record it in the PR); taken only when no candidate of another vendor exists. With "
                            "--wt-branch: the owner approved an implementer of the vendor of that branch's test "
                            "author (refused otherwise)")
    switch = begin.add_mutually_exclusive_group()
    switch.add_argument("--fallback", action="store_true",
                        help="with --role: start on the role's declared fallback route")
    switch.add_argument("--no-fallback", action="store_true",
                        help="with --role: never switch to the declared fallback (a failed primary stops the start)")
    begin.add_argument("--cwd", required=True, help="the lane's worktree")
    begin.add_argument("--model", help="model to pass to the CLI (Pi: also needed for the login check)")
    begin.add_argument("--effort", help="reasoning effort (Codex model_reasoning_effort, Claude and agy --effort, Pi --thinking)")
    begin.add_argument("--workspace", help="default: your own pane's workspace (with --machine: the workspace "
                                           "there labeled like yours, created without focus when missing)")
    begin.add_argument("--machine", help={"rex": "a Rex host (rex hosts): start the lane on its Rex server",
                                          None: "a Rex host (rex hosts) on Rex, a saved Herdr machine (herdr "
                                                "machine list) on Herdr: start the lane there"}.get(
                           ctx.LAUNCHER_BACKEND, "a saved Herdr machine (herdr machine list): start the lane there")
                       + "; --cwd is a path on that machine")
    begin.add_argument("--allow", default="", metavar="CAP[,CAP]",
                       help="capabilities the lane's brief grants, exported as LOOMATIC_LANE_ALLOW: "
                            + ", ".join(CAPABILITIES))
    begin.add_argument("--force", action="store_true",
                       help="start even when the target machine is over its load or lane budget (recorded in the lane "
                            "history)")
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
    end.add_argument("--wait", action="store_true", help="wait for a working lane to stop, then close it")
    end.add_argument("--timeout-min", type=float, default=CLOSE_WAIT_MIN,
                     help=f"bound for --wait (default {CLOSE_WAIT_MIN})")
    end.add_argument("--take-over", action="store_true",
                     help="close a lane another live coordinator pane started")
    end.add_argument("--stop-jobs", action="store_true",
                     help="stop the lane's running mux-jobs first (else a lane with one is refused)")
    end.add_argument("--cascade", action="store_true",
                     help="a coordinator lane: close its own lanes first (else refused while it has any), then it; "
                          "one that does not close leaves it open")
    pause = commands.add_parser("suspend", help="settle, snapshot and close lanes, then stop their coordinators, "
                                                "for maintenance (dry run without --yes)")
    pause.add_argument("names", nargs="*", metavar="NAME")
    pause.add_argument("--all", action="store_true", help="every lane recorded here")
    pause.add_argument("--yes", action="store_true", help="suspend (default: print the plan only)")
    pause.add_argument("--wait-settled", type=float, default=120, metavar="SECONDS",
                       help="bound for working lanes to settle (default 120)")
    pause.add_argument("--interrupt", action="store_true",
                       help="interrupt lanes still working after that bound (else refused)")
    pause.add_argument("--skip-unresumable", action="store_true",
                       help="suspend the rest and leave the unresumable ones (no session found) running")
    pause.add_argument("--exclude-self", action="store_true",
                       help="leave your own coordinator pane running (else refused: it would stop itself)")
    pause.add_argument("--grace", type=float, default=10, metavar="SECONDS",
                       help="bound for each coordinator to exit (default 10)")
    back = commands.add_parser("resume", help="bring back what `suspend` stopped (dry run without --yes)")
    back.add_argument("--to", choices=("rex", "herdr"), help="multiplexer (default: the one suspended from)")
    back.add_argument("--yes", action="store_true", help="resume (default: print the plan only)")
    back.add_argument("--force", action="store_true", help="start lanes even over the machine's lane budget")
    back.add_argument("--snapshot", type=Path, metavar="PATH", help=argparse.SUPPRESS)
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
    acker = commands.add_parser("ack", help="acknowledge a lane's delivered result: watch and wait arm again")
    acker.add_argument("lanes", nargs="+")
    past = commands.add_parser("history", help="print what you were told about a lane: its event log")
    past.add_argument("lane")
    past.add_argument("--all", action="store_true", help="every lane of that name, not only since its last start")
    past.add_argument("--json", action="store_true", help="print the raw events")
    past.add_argument("--lines", type=int, default=50, metavar="N", help="last N events (default 50)")
    copier = commands.add_parser("put", help="copy a local file into the lane's directory on its machine")
    copier.add_argument("lane")
    copier.add_argument("source", type=Path, help="a file on this machine")
    copier.add_argument("--name", help="file name there (default: the source's)")
    copier.add_argument("--take-over", action="store_true", help=TAKE_OVER_HELP)
    granter = commands.add_parser("allow", help="change a running lane's capabilities: +CAP or -CAP")
    granter.add_argument("lane")
    granter.add_argument("changes", nargs="+", metavar="+CAP|-CAP")
    granter.add_argument("--take-over", action="store_true", help=TAKE_OVER_HELP)
    granter = commands.add_parser("grant", help="a coordinator lane's delegated grants")
    actions = granter.add_subparsers(dest="grant_command", required=True, metavar="<action>")
    adder = actions.add_parser("add", help="record the owner's answer as a grant to a coordinator lane you started")
    adder.add_argument("sub", help="a live coordinator lane whose recorded coordinator is your pane")
    adder.add_argument("--repo", metavar="PATH|*", help="the repository it holds in (its .agents/forge.toml "
                                                        "[authority] narrows it), or '*' (narrowed where it is used)")
    adder.add_argument("--cap", action="append", metavar="CAP",
                       help="a capability it carries (repeatable): " + ", ".join(
                           cap for cap in CAPABILITIES if cap not in ("push-force", "kube-production")))
    adder.add_argument("--answers", action="append", metavar="CLASS",
                       help="a class of the owner's questions it answers (repeatable), never credentials, login, "
                            "billing, paid-usage, delete-unmerged, production-data, funds, settings-access or "
                            "principle-change")
    adder.add_argument("--expires", metavar="<N>d|YYYY-MM-DD", help="default 14d, at most 90d")
    adder.add_argument("--quote", help="the owner's verbatim answer to your question (required)")
    lister = actions.add_parser("list", help="your grants (inside a coordinator lane: its own)")
    lister.add_argument("--json", action="store_true", help="print the records as JSON")
    shower = actions.add_parser("show", help="print a grant; inside its coordinator lane, verify it (fail closed)")
    shower.add_argument("id")
    shower.add_argument("--json", action="store_true", help="print the record as JSON")
    revoker = actions.add_parser("revoke", help="revoke a grant and strip it from every lane carrying it")
    revoker.add_argument("id")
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
    briefer.add_argument("--take-over", action="store_true", help=TAKE_OVER_HELP)
    watcher = commands.add_parser("watch", help="wait on several lanes: the first fresh result, checkpoint, "
                                                "blocked lane or gone pane of any of them")
    watcher.add_argument("lanes", nargs="+")
    watcher.add_argument("--timeout-min", type=float, default=60, help="bound (default 60)")
    watcher.add_argument("--coalesce-s", type=float, metavar="N",
                         help="batch window: summary checkpoints are held up to N s (a finite number >= 0) and "
                              "reported together in one wake; any other event wakes at once "
                              "(default LANE_WATCH_COALESCE_S, else 1)")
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
    stock = commands.add_parser("inventory", help="list this machine's lane directories: sizes, and which prune "
                                                  "may remove and why (read-only)")
    stock.add_argument("--days", type=float, default=PRUNE_DAYS, metavar="N",
                       help=f"a directory with a file newer than N days is kept (default {PRUNE_DAYS:g})")
    stock.add_argument("--json", action="store_true", help="print the rows as JSON")
    pruner = commands.add_parser("prune", help="remove this machine's released lane directories (with release "
                                               "evidence, nothing newer than --days)")
    pruner.add_argument("--days", type=float, default=PRUNE_DAYS, metavar="N",
                        help=f"keep a directory with a file newer than N days (default {PRUNE_DAYS:g})")
    pruner.add_argument("--dry-run", action="store_true", help="only list what it would remove and why")
    pruner.add_argument("--json", action="store_true", help="print the rows as JSON")
    quotas = commands.add_parser("quota", help="list the quota markers that move start --role to a fallback; "
                                               "mark or clear one")
    quotas.add_argument("action", nargs="?", choices=("list", "mark", "clear"), help="default: list (read-only)")
    quotas.add_argument("target", nargs="?", metavar="ROLE|KEY",
                        help="a role (its primary route in the routing table) or a key <kind>[/<model>]; "
                             "clear without one clears every marker")
    quotas.add_argument("--hours", type=float, metavar="N", help="mark: how long (default LANE_QUOTA_HOURS, 2)")
    quotas.add_argument("--json", action="store_true", help="list: print the markers as JSON")
    topic = commands.add_parser("help", help="what several commands share, by topic")
    topic.add_argument("topic", nargs="?", choices=[*TOPICS, "all"])
    # Internal: what a coordinator runs over SSH on a lane's machine (see remote()).
    inner = commands.add_parser("remote")
    # A copy of another protocol refuses every op (remote() names the machine to sync).
    inner.add_argument("op", choices=("version", "preflight", "stat", "result", "watch", "heavy", "origin", "fresh",
                                      "checkpoints", "record", "release", "close-mirror", "read", "seen", "dir", "put", "allow",
                                      "worktree", "job", "poll", "lanes", "status-batch", "session"))
    inner.add_argument("--protocol", type=int, required=True)
    # The coordinator's backend for this lane: the launcher's backend here (a lane's record still wins).
    inner.add_argument("--backend", choices=("rex", "herdr"))
    for option in ("--file", "--marker", "--lane", "--kind", "--model", "--cwd", "--data", "--pane"):
        inner.add_argument(option)
    inner.add_argument("--text", action="store_true")
    inner.add_argument("--timeout-ms", type=int, default=0)
    inner.add_argument("--lines", type=int)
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
            command.add_argument("--take-over", action="store_true", help=TAKE_OVER_HELP)
        command.add_argument("--timeout-min", type=float, default=60, help="bound for the wait (default 60)")
        command.add_argument("--until-file", type=Path, metavar="PATH",
                             help="absolute path: end only at a final RESULT: line in PATH, at blocked or at the timeout"
                                  + (" (default: the --until-file of the wait this send replaces)" if name == "send" else ""))
        command.add_argument("--close-on-done", action="store_true",
                             help="with --until-file: close the lane after RESULT: done once it is idle, never after BLOCKED")
        command.add_argument("--checkpoint-file", type=Path, metavar="PATH",
                             help="absolute path (on the lane's machine): a line matching --checkpoint-pattern "
                                  "appended after the last send ends the wait as a checkpoint")
        command.add_argument("--checkpoint-pattern", metavar="REGEX",
                             help=f"regular expression for --checkpoint-file lines (default {CHECKPOINT_PATTERN})")
        command.add_argument("--no-checkpoints", action="store_true",
                             help="checkpoints never end this wait (the behavior before them)")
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
        if args.command in ("start", "send", "wait", "close", "watch", "allow", "put", "brief", "suspend", "resume"):
            from .api import refuse_in_lane
            from .backend import LocalPanes
            # The caller's panes, asked once for both checks: the ownership guard (ownership.judge) runs in each
            # driving command once its own arguments are valid.
            args.here = LocalPanes()
            # A coordinator lane (its record's grant) orchestrates its own lanes; suspend and resume act on every
            # lane of the machine: a root's only.
            sub = refuse_in_lane(args.command, here=args.here,
                                 coordinator_ok=args.command not in ("suspend", "resume"))
            if sub is not None:
                from .scope import check_scope, check_sub_start, check_sub_take_over
                check_sub_take_over(sub, getattr(args, "take_over", False))
                if args.command == "start":
                    check_sub_start(sub, args)
                else:
                    check_scope(sub, args.command, args.names if args.command == "close" else args.lanes
                                if args.command == "watch" else [args.lane])
        if args.command == "start":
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
            if args.name in RESERVED_NAMES:
                parser.error(f"{args.name} is reserved (the state directory's own {args.name}/)")
            if args.kind is None and args.role is None:
                parser.error("--kind or --role is required")
            # Before anything is checked or created; start takes its route (the primary or the fallback) and
            # prints it once.
            args.route_plan = route_plan(args)
            args.allow = [cap.strip() for cap in args.allow.split(",") if cap.strip()]
            unknown = [cap for cap in args.allow if cap not in CAPABILITIES]
            if unknown:
                parser.error(f"--allow: unknown capability {', '.join(unknown)} (known: {', '.join(CAPABILITIES)})")
            args.allow = sorted(set(args.allow), key=CAPABILITIES.index)
            if ctx.SUB is not None:  # delegation never broadens authority: a lane's capabilities within its sub's
                from .scope import check_sub_allow
                fields = check_sub_allow(ctx.SUB, args.name, args.allow, cwd=None if args.machine else args.cwd,
                                         remote=bool(args.machine))
                args.grant_fields = fields if args.allow else {}
            if args.resume is not None and not valid_session(args.resume):
                parser.error("--resume takes one session ID (or Pi session path): letters, digits and ._:@+=/~-, "
                             "not starting with -")
            return start(args)
        if args.command == "close":
            from .closing import close
            if args.timeout_min <= 0:
                parser.error("--timeout-min must be positive")
            return close(args)
        if args.command == "status":
            from .reporting import status
            return status(args)
        if args.command == "suspend":
            if bool(args.names) == args.all:
                parser.error("suspend takes lane names or --all, exactly one of them")
            if not math.isfinite(args.wait_settled) or args.wait_settled < 0 or not math.isfinite(args.grace) \
                    or args.grace < 0:
                parser.error("--wait-settled and --grace must be finite, not negative")
            from .suspend import suspend_main
            return suspend_main(args)
        if args.command == "resume":
            from .suspend import resume_main
            return resume_main(args)
        if args.command in ("inventory", "prune"):
            if not math.isfinite(args.days) or args.days < 0:
                parser.error("--days must be a finite number, not negative")
            if args.command == "inventory":
                from .pruning import inventory_main
                return inventory_main(args)
            from .pruning import prune_main
            if not args.dry_run:
                from .api import refuse_in_lane
                refuse_in_lane(args.command)
            return prune_main(args)
        if args.command == "quota":
            from .quota import quota_main
            return quota_main(args)
        if args.command == "read":
            if args.lines is not None and args.lines <= 0:
                parser.error("--lines must be positive")
            from .assignment import read_lane
            return read_lane(args.lane, args.lines)
        if args.command == "remote":
            from .remote_ops import REMOTE_WRITE_OPS, remote_main
            if args.op in REMOTE_WRITE_OPS:  # a coordinator's, over SSH: never a lane's (its own or another mirror)
                from .api import refuse_in_lane
                # By the lane variables alone: SSH forwards none, and a peer call asks no multiplexer for it.
                refuse_in_lane(f"remote {args.op}", env_only=True)
            return remote_main(args)
        if args.command == "result":
            if args.lines <= 0:
                parser.error("--lines must be positive")
            from .results import show_result
            return show_result(args.lane, args.file, args.lines)
        if args.command == "ack":
            from .api import refuse_in_lane
            from .results import ack_results
            # The lane's pane too, not its variables alone: `env -u LOOMATIC_LANE lane ack` from a lane's pane is
            # still that lane's (caller_lane; system review carbon-b F13).
            if (sub := refuse_in_lane("ack", coordinator_ok=True)) is not None:
                from .scope import check_scope
                check_scope(sub, "ack", args.lanes)
            bad = [lane for lane in args.lanes if not LANE_NAME.fullmatch(lane)]
            if bad:
                parser.error(f"ack takes lane names, not {', '.join(bad)}")
            return ack_results(list(dict.fromkeys(args.lanes)))
        if args.command == "put":
            from .assignment import put
            return put(args.lane, args.source, args.name, take_over=args.take_over, here=args.here)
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
        if args.command == "allow":
            from .assignment import allow
            return allow(args.lane, args.changes, take_over=args.take_over, here=args.here)
        if args.command == "grant":
            from .grants import grant_main
            return grant_main(args)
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
        return error.code
    return None


def main() -> int:
    parser = build_parser()
    argv = sys.argv[1:]
    if argv[:1] == ["allow"] and len(argv) > 2 and "--" not in argv:
        # `-CAP` is a change, not an option; --take-over stays one
        rest = [word for word in argv[2:] if word != "--take-over"]
        argv = [*argv[:2], *(["--take-over"] if len(rest) < len(argv) - 2 else []), "--", *rest]
    args = parser.parse_args(argv)
    if args.command == "help":
        return show_help(args.topic)
    code = plain_command(args, parser)
    if code is not None:
        return code
    from .sending import send_or_wait
    return send_or_wait(args, parser)
