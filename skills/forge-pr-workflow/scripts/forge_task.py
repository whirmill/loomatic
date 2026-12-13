#!/usr/bin/env python3
"""Mechanical GitHub task steps: issue and Project status, draft PR, verified finish.

  forge-task start  [--issue N | --title T --body-file F]
  forge-task track  [--issue N | --title T --body-file F] [--milestone M]
  forge-task status <issue> <step> [--comment TEXT]
  forge-task open   --issue N --title T --body-file F [--closes]
  forge-task ready  <pr>
  forge-task finish <pr> --head <sha> [--delete-branches] [--allow-no-checks] [--config-from-head]

Every command first prints `Config <remote>/<branch>@<sha12>`: the policy read
from the owning remote's default branch, never from the current worktree.
Exit 0 when done; 1 with a "needs a human" message on stderr; 2 on bad usage.
It never forces, resets, rebases or changes repository settings.

Inside a delegated lane (LOOMATIC_LANE, set by lane start),
`ready` and `finish` refuse unless the lane holds `forge-ready` or `forge-finish`
(LOOMATIC_LANE_ALLOW, or the lane record's `allow` once `lane allow` changed it):
the coordinator runs them or grants them. A lane record that names a delegated grant or an expiry holds its
capabilities only while that grant stands and that expiry is ahead (forge/lanes.py record_allow).
"""
from __future__ import annotations

import argparse
import os
import sys
from pathlib import Path

sys.dont_write_bytecode = True  # no __pycache__ in the repository or the installed skills

from forge.core import CONFIG, Stop  # noqa: E402
from forge.finishing import finish  # noqa: E402
from forge.issues import move_status, open_pr, start, track  # noqa: E402
from forge.lanes import lane_refusal  # noqa: E402
from forge.policy import announce, load_repo  # noqa: E402
from forge.pulls import ready  # noqa: E402
from forge.texts import HELP  # noqa: E402


def early_step(argv: list[str]) -> str | None:
    """The step a lane must hold a capability for, read before argparse checks the step's own arguments (a lane
    without the capability is refused first, whatever else is wrong): the first word after forge-task's own
    options (-R/--repo VALUE), None with -h/--help after it (argparse prints help and runs nothing)."""
    index = 0
    while index < len(argv) and argv[index].startswith("-"):
        index += 2 if argv[index] in ("-R", "--repo") else 1
    step = argv[index] if index < len(argv) else None
    rest = argv[index + 1:]
    head = rest[:rest.index("--")] if "--" in rest else rest
    return None if "-h" in head or "--help" in head else step


def early_repo(argv: list[str]) -> str | None:
    """The -R/--repo value among forge-task's own options (before its step), as early_step reads them; "" when
    given more than once with different values."""
    values: list[str] = []
    index = 0
    while index < len(argv) and argv[index].startswith("-"):
        word = argv[index]
        if word in ("-R", "--repo"):
            if index + 1 < len(argv):
                values.append(argv[index + 1])
            index += 2
            continue
        if word.startswith("--repo="):
            values.append(word[len("--repo="):])
        elif word.startswith("-R") and len(word) > 2:
            values.append(word[2:].removeprefix("="))
        index += 1
    if not values:
        return None
    return values[0] if len(set(values)) == 1 else ""


def main() -> int:
    step = early_step(sys.argv[1:])
    if step and (refusal := lane_refusal(step, dict(os.environ), repo=early_repo(sys.argv[1:]))):
        print(f"forge-task {step}: needs a human: {refusal}", file=sys.stderr)
        return 1
    raw = argparse.RawDescriptionHelpFormatter
    parser = argparse.ArgumentParser(prog="forge-task", formatter_class=raw,
                                     description="\n\n".join([__doc__.strip(), *HELP.values()]))
    parser.add_argument("-R", "--repo", help="owner/name of the owning GitHub repository")
    sub = parser.add_subparsers(dest="command", required=True)

    def command(name: str, summary: str) -> argparse.ArgumentParser:
        return sub.add_parser(name, help=summary, formatter_class=raw,
                              description=f"{HELP[name]}\n\n{HELP['config']}")

    p = command("start", "create or reuse the issue; Project status `start`")
    p.add_argument("--issue", type=int)
    p.add_argument("--title")
    p.add_argument("--body-file", type=Path)
    p = command("track", "create or reuse an issue for later; Project status `planned`, never `start`")
    p.add_argument("--issue", type=int)
    p.add_argument("--title")
    p.add_argument("--body-file", type=Path)
    p.add_argument("--milestone", help="an open milestone of the repository, by title")
    p = command("status", "move an issue to the Project status of a configured step (never `done`)")
    p.add_argument("issue", type=int)
    p.add_argument("step", help="a key of [status] in the config: planned, start, ready, merged or another")
    p.add_argument("--comment", metavar="TEXT", help="also comment TEXT on the issue (only when the status changes)")
    p = command("open", "open a draft PR for the current branch, linked both ways")
    p.add_argument("--issue", type=int, required=True)
    p.add_argument("--title", required=True)
    p.add_argument("--body-file", type=Path, required=True)
    p.add_argument("--closes", action="store_true", help="Closes #N instead of Refs #N")
    p = command("ready", "mark the PR ready; its issues to the `ready` status, with a comment")
    p.add_argument("pr", type=int)
    p = command("finish", "verified merge, issue `merged` status, fast-forward here and on the saved machines, "
                          "worktree removal")
    p.add_argument("pr", type=int)
    p.add_argument("--head", required=True, help="the reviewed head commit SHA")
    p.add_argument("--delete-branches", action="store_true")
    p.add_argument("--allow-no-checks", action="store_true", help="the user accepted a PR without any checks (ignored with required_checks)")
    p.add_argument("--config-from-head", action="store_true",
                   help=f"only for a PR that changes {CONFIG}: use the policy at --head, not the default branch's")
    args = parser.parse_args()
    refusal = lane_refusal(args.command, dict(os.environ), repo=args.repo)
    if refusal:
        print(f"forge-task {args.command}: needs a human: {refusal}", file=sys.stderr)
        return 1
    try:
        repo = load_repo(args.repo)
        if not getattr(args, "config_from_head", False):
            announce(repo, args.command)
        lines = {"start": start, "track": track, "status": move_status, "open": open_pr, "ready": ready,
                 "finish": finish}[args.command](repo, args)
    except Stop as stop:
        print(f"forge-task {args.command}: needs a human: {stop}", file=sys.stderr)
        return 1
    print("\n".join(lines))
    return 0


if __name__ == "__main__":
    sys.exit(main())
